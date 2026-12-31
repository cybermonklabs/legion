package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const failingCopy = "ENVOY_ROLE_SERVICE_TEST_FAILING_COPY"

// TestTheCopyWhoseAddressFails is the program in a process of its own. Its standard error takes nothing, so its
// event log has a line to write until its time is over. Its address serves nobody once its standard input ends.
//
//nolint:paralleltest // it replaces the standard error of its process, and exits it.
func TestTheCopyWhoseAddressFails(t *testing.T) {
	if os.Getenv(failingCopy) == "" {
		t.Skip("it is the copy that another test starts")
	}
	unread, full, err := eventlinetest.FullPipe()
	require.NoError(t, err)
	os.Stderr = full
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		for fd := range 1024 {
			if listens, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN); err == nil && listens == 1 {
				_ = syscall.Shutdown(fd, syscall.SHUT_RDWR)
			}
		}
	}()
	code := run(t.Context(), nil, os.Environ(), io.Discard, os.Stdout)
	runtime.KeepAlive(unread)
	os.Exit(code)
}

// The five seconds that the event log has after a failure begin with the failure. A drain that takes longer leaves
// none of them.
func TestTheProgramEndsWithItsDrainWhereItsAddressFailedLongBefore(t *testing.T) {
	t.Parallel()
	const drain, late = 6 * time.Second, 3 * time.Second
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("a token"), 0o600))
	host, ports, err := testport.LoopbackPorts(2)
	require.NoError(t, err)
	address := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	self, err := os.Executable()
	require.NoError(t, err)
	command := exec.Command(self, "-test.run=^TestTheCopyWhoseAddressFails$")
	command.Env = []string{failingCopy + "=1", "NATS_URLS=nats://" + net.JoinHostPort(host, strconv.Itoa(ports[1])), "NATS_SERVICE_TOKEN_FILE=" + token, "ENVOY_ROLE_LISTEN_ADDR=" + address}
	input, err := command.StdinPipe()
	require.NoError(t, err)
	process := cmdtest.Start(t, name, command)
	caller := testwait.Until(t, "the program to serve", func() (net.Conn, bool) {
		conn, err := net.Dial("tcp", address)
		return conn, err == nil
	})
	defer caller.Close()
	const request = "GET /healthz HTTP/1.1\r\nHost: role-service\r\n"
	_, err = io.WriteString(caller, request+"\r\n"+request+"Content-Length: 1\r\n\r\n")
	require.NoError(t, err)
	answers := bufio.NewReader(caller)
	answer, err := http.ReadResponse(answers, nil)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, answer.Body)
	require.NoError(t, err)
	require.NoError(t, answer.Body.Close())

	require.NoError(t, input.Close())
	testwait.Until(t, "the address to serve nobody", func() (error, bool) {
		conn, err := net.Dial("tcp", address)
		if err == nil {
			_ = conn.Close()
		}
		return err, err != nil
	})
	testwait.Span(t, drain, "the request without its body holds the drain for longer than the event log has after a failure")
	select {
	case <-process.Exited:
		t.Fatalf("the program ended while a request ran: %s", process.Output.String())
	default:
	}
	released := time.Now()
	_, err = io.WriteString(caller, "x")
	require.NoError(t, err)
	process.WaitExit(t, "the failure of its address")
	if took := time.Since(released); took >= late {
		t.Errorf("the program ended %s after its drain, want less than %s: %s", took, late, process.Output.String())
	}
	require.Equal(t, 1, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Contains(t, process.Output.String(), "role service failed")
}
