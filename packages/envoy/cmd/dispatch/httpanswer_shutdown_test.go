//go:build linux

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // the real process must drain within the one-second answer bound plus one second.
func TestSIGTERMWithBlockedWholeAnswerDrainsBeforeStopGrace(t *testing.T) {
	testnats.RequireSocketQueues(t)
	const wholeBound = time.Second
	database := storetest.Open(t)
	web := t.TempDir()
	page := append([]byte("<!doctype html><html><head></head><body>"), bytes.Repeat([]byte("x"), 32<<20)...)
	page = append(page, []byte("</body></html>")...)
	if err := os.WriteFile(filepath.Join(web, "blocked.html"), page, 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := listener.SyscallConn()
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		socketErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, 4096)
	}); err != nil || socketErr != nil {
		_ = listener.Close()
		t.Fatalf("bound the server's send buffer: %v, %v", err, socketErr)
	}
	file, err := listener.File()
	_ = listener.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		BindPort:   port,
		ListenFile: file,
		WebDist:    web,
		Env: map[string]string{
			"DISPATCH_TEST_HTTP_DRAIN":              "20ms",
			"DISPATCH_TEST_HTTP_WHOLE_ANSWER_BOUND": wholeBound.String(),
		},
	})
	process.waitHealthy(t)
	_, artifactID := process.createIssue(t)
	process.editOwingSettlement(t, database, artifactID)
	client, err := net.DialTCP("tcp", nil, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(client, "GET /blocked.html HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReaderSize(client, 1024), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.ContentLength != int64(len(page)) {
		t.Fatalf("dashboard answer = %s, %d bytes; want 200 and %d", response.Status, response.ContentLength, len(page))
	}
	headerAt := time.Now()
	queued := testwait.Until(t, "the real Dispatch socket to hold an unsent dashboard body", func() (int64, bool) {
		body, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/tcp", process.Cmd.Process.Pid))
		if err != nil {
			t.Fatalf("read Dispatch's TCP send queue: %v", err)
		}
		for _, line := range strings.Split(string(body), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 5 || !strings.HasSuffix(fields[1], fmt.Sprintf(":%04X", port)) ||
				!strings.HasSuffix(fields[2], fmt.Sprintf(":%04X", client.LocalAddr().(*net.TCPAddr).Port)) {
				continue
			}
			tx, _, _ := strings.Cut(fields[4], ":")
			pending, err := strconv.ParseInt(tx, 16, 64)
			if err != nil {
				t.Fatal(err)
			}
			return pending, pending > 4096
		}
		return 0, false
	})
	signalled := process.Terminate(t)
	bound := time.NewTimer(max(0, time.Until(headerAt.Add(wholeBound+time.Second))))
	defer bound.Stop()
	late := false
	select {
	case <-process.Exited:
	case <-bound.C:
		late = true
		kill := time.NewTimer(max(0, time.Until(signalled.Add(stopGrace))))
		defer kill.Stop()
		select {
		case <-process.Exited:
		case <-kill.C:
			_ = process.Cmd.Process.Kill()
			process.WaitExit(t, "the stop-grace kill of a stalled whole answer")
			t.Fatalf("stalled whole answer required a kill at stopGrace=%s; unsent socket queue=%d, header-to-exit=%s\n%s", stopGrace, queued, time.Since(headerAt), process.Output.String())
		}
	}
	if late {
		t.Errorf("HTTP drain held the process %s after the header; want at most %s", time.Since(headerAt), wholeBound+time.Second)
	}
	if elapsed := time.Since(signalled); elapsed >= stopGrace {
		t.Errorf("process exit after SIGTERM = %s, want less than %s", elapsed, stopGrace)
	}
	process.checkSettledAtShutdown(t, database, artifactID)
	if !process.loggedLine(logLine("dispatch: settle documents with requests still in flight")) {
		t.Error("document settlement did not begin while the whole answer held HTTP drain")
	}
	t.Logf("whole-answer bound=%s, unsent socket queue=%d bytes, header-to-exit=%s, SIGTERM-to-exit=%s, exit=%d", wholeBound, queued, time.Since(headerAt), time.Since(signalled), process.Cmd.ProcessState.ExitCode())
}
