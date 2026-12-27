package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRelayCarriesBothWaysAndHalfCloses(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "acp.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	served := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			served <- err.Error()
			return
		}
		defer c.Close()
		// The service reads every request to the end of input, then answers: a relay that closed
		// the whole connection at stdin's end would lose the answer.
		got, err := io.ReadAll(c)
		if err != nil {
			served <- err.Error()
			return
		}
		served <- string(got)
		_, _ = c.Write([]byte("answer to " + string(got)))
	}()
	conn, err := dialHostService(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := relay(conn, strings.NewReader("request\n"), &out); err != nil {
		t.Fatal(err)
	}
	if got := <-served; got != "request\n" {
		t.Fatalf("the service read %q", got)
	}
	if out.String() != "answer to request\n" {
		t.Fatalf("the relay printed %q", out.String())
	}
}

func TestRelayWithoutAServiceNamesTheSetup(t *testing.T) {
	t.Parallel()
	_, err := dialHostService(context.Background(), filepath.Join(t.TempDir(), "acp.sock"))
	if err == nil || !strings.Contains(err.Error(), "sudo legion-harness setup-host") {
		t.Fatalf("no service = %v; want the setup command", err)
	}
}

func TestRelayOnlyWithoutConfigurationOrDatabase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stdio           bool
		dsnFile, config string
		want            bool
	}{
		{true, "", "", true},
		{true, "/home/alice/dsn", "", false},
		{true, "", "/home/alice/harness.yaml", false},
		{false, "", "", false},
	} {
		if got := relaysToHost(tc.stdio, tc.dsnFile, tc.config); got != tc.want {
			t.Errorf("relaysToHost(%v, %q, %q) = %v, want %v", tc.stdio, tc.dsnFile, tc.config, got, tc.want)
		}
	}
}

// A relay that may be traced would let a tool of the same person speak with the person's
// authority (D31). The test process sets the flag, reads it back, and puts it back.
func TestRelayIsNotDumpable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acp.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			_, _ = bufio.NewReader(c).ReadString('\n')
			_ = c.Close()
		}
	}()
	defer func() {
		if err := unix.Prctl(unix.PR_SET_DUMPABLE, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
	}()
	if err := runRelay(context.Background(), path, strings.NewReader("x\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	if err != nil || dumpable != 0 {
		t.Fatalf("after the relay ran, dumpable = %d, %v; want 0", dumpable, err)
	}
}
