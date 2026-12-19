package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heldSeedDescription(t *testing.T) (string, <-chan struct{}, <-chan struct{}) {
	t.Helper()
	arrived, ended := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if target := r.Header.Get("X-Amz-Target"); target != "secretsmanager.DescribeSecret" {
			t.Errorf("before the secret description answered, the command called %q", target)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		close(arrived)
		<-r.Context().Done()
		close(ended)
	}))
	t.Cleanup(server.Close)
	return server.URL, arrived, ended
}

func startInfraBeforeItsWrite(t *testing.T, stderr io.Writer) (*os.Process, chan error, <-chan struct{}, <-chan struct{}) {
	t.Helper()
	endpoint, arrived, ended := heldSeedDescription(t)
	cmd := exec.Command(buildCLI(t, "envoy-infra"), "seed", "generate", "--store", "aws-secrets-manager", "--name", "example/envoy/boot-seed", "--region", "us-east-1")
	cmd.Env = awsEnv(t, endpoint)
	cmd.Stdout, cmd.Stderr = io.Discard, stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start envoy-infra: %v", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		testwait.Returns(t, "envoy-infra to be reaped", func() { <-waited })
	})
	return cmd.Process, waited, arrived, ended
}

func TestASignalBeforeTheInfraWriteCancelsItsBootRead(t *testing.T) {
	t.Parallel()
	for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(signal.String(), func(t *testing.T) {
			var stderr bytes.Buffer
			process, waited, arrived, ended := startInfraBeforeItsWrite(t, &stderr)
			testwait.Receive(t, "envoy-infra to read the secret before writing", arrived)
			if err := process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the first signal to cancel the boot read", ended)
			err := testwait.Receive(t, "envoy-infra to report the cancelled boot read", waited)
			waited <- err
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(stderr.String(), "canceled") {
				t.Fatalf("after %v envoy-infra ended with %v and stderr %q; want exit 2 reporting the cancelled boot read before any write", signal, err, stderr.String())
			}
		})
	}
}

func TestASecondSignalBeforeTheInfraWriteEndsTheCommandAtOnce(t *testing.T) {
	t.Parallel()
	for _, signals := range [][2]syscall.Signal{
		{syscall.SIGINT, syscall.SIGTERM},
		{syscall.SIGTERM, syscall.SIGINT},
	} {
		t.Run(signals[0].String()+" then "+signals[1].String(), func(t *testing.T) {
			// Holding the error report keeps the real command alive after cancellation.
			_, stderr := cmdtest.FullPipe(t)
			process, waited, arrived, ended := startInfraBeforeItsWrite(t, stderr)
			testwait.Receive(t, "envoy-infra to read the secret before writing", arrived)
			if err := process.Signal(signals[0]); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the first signal to cancel the boot read", ended)
			sent := time.Now()
			if err := process.Signal(signals[1]); err != nil {
				t.Fatal(err)
			}
			err := testwait.Receive(t, "the second signal to end envoy-infra", waited)
			waited <- err
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("after the second signal envoy-infra ended with %v; want it ended by %v", err, signals[1])
			}
			if status, took := exit.Sys().(syscall.WaitStatus), time.Since(sent); !status.Signaled() || status.Signal() != signals[1] || took > time.Second {
				t.Fatalf("after the second signal envoy-infra ended with %v after %s; want it ended by %v within 1s", err, took, signals[1])
			}
		})
	}
}
