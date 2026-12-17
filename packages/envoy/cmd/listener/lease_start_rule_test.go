package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// An account at its JetStream stream limit (max_streams) refuses the create of the listener state
// bucket, here with two slots left, which the notification stream and the spent-proof bucket take
// (JetStream code 10027). The limit is the account's state, which no setting of the listener
// changes, so the start rule keeps the pod up and not ready, /livez 204 and /healthz 503, logging
// listenerStateAccountStateLine at ERROR with the bucket, the code and the server's text at each
// try, 1 s and then 2 s apart (bus.AccountStateAnswer, openDeliveryLease), as the stream's and the
// other buckets' opens do. Once slots are freed the pod serves. Before, the refusal was logged as a
// connection that failed, a WARN every 2 s with no backoff.
func TestAListenerWhoseAccountIsAtItsStreamLimitWaitsForASlotForTheListenerStateBucketThenServes(t *testing.T) {
	t.Parallel()
	uri, js, fillers := accountAtItsStreamLimit(t, accountStreamLimit-2)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "lease-account-limit")
	awaitAccountRefusals(t, listener, listenerStateAccountStateLine, map[string]any{"bucket": bus.ListenerStateBucket},
		"its account's stream limit refused the listener state bucket")
	freeStreams(t, js, fillers)
	listener.waitHealthy(t)
}

// leaseStartChildEnv has a row below run its open of the delivery lease as a child process of the
// test binary, so the start's exit ends the child alone; its value is the row's NATS URL.
const leaseStartChildEnv = "LISTENER_LEASE_START_CHILD_URL"

// leaseStartChild runs the open of the delivery lease (openDeliveryLease) as main's start runs it,
// on the URL leaseStartChildEnv holds, with a start that waits out a refusal of the credential for
// wait, logging to stderr, and prints "lease opened" once it returns. It reports whether this
// process is such a child, which then has nothing more to do.
func leaseStartChild(t *testing.T, wait time.Duration) bool {
	t.Helper()
	uri := os.Getenv(leaseStartChildEnv)
	if uri == "" {
		return false
	}
	logger := logging.NewWithWriter(leaseTestMachine, os.Stderr)
	if l := openDeliveryLease(context.Background(), []string{uri}, 1, leaseTestMachine, "pod-child", logger, newNATSStart(wait)); l != nil {
		fmt.Println("lease opened")
	}
	return true
}

// runLeaseStartChild runs t's row again as a child process with leaseStartChildEnv set to uri and
// env beside it, and answers what it printed and logged, how long it ran and how it exited. A child
// still running at within is killed, and answered as such.
func runLeaseStartChild(t *testing.T, uri string, within time.Duration, env ...string) (string, time.Duration, error) {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run", "^"+t.Name()+"$", "-test.count=1", "-test.v")
	child.Env = append(append(os.Environ(), leaseStartChildEnv+"="+uri), env...)
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	began := time.Now()
	if err := child.Start(); err != nil {
		t.Fatalf("start the child: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	select {
	case err := <-exited:
		return output.String(), time.Since(began), err
	case <-time.After(within):
		_ = child.Process.Kill()
		<-exited
		return output.String(), time.Since(began), fmt.Errorf("still running after %s", within)
	}
}

// A setting that refuses the lease's connection before it dials is the listener's own
// configuration, which no try gets past, so it ends the start: one ERROR naming it, then exit 1, as
// the store buckets' and the spent-proof bucket's opens end it. A NATS server that is not this
// machine's, without ENVOY_ALLOW_REMOTE_NATS, is such a setting (bus.Dial). Before, the start tried
// it again every 2 s for as long as the pod ran, live and never ready.
func TestAListenerStateBucketOpenTheListenersSettingsRefuseEndsTheStart(t *testing.T) {
	t.Parallel()
	if leaseStartChild(t, time.Minute) {
		return
	}
	output, took, err := runLeaseStartChild(t, "nats://192.0.2.1:4222", 20*time.Second, bus.AllowRemoteEnvVar+"=")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the start whose NATS URL is not this machine's ended %v after %s, want exit 1:\n%s", err, took, output)
	}
	if lines := linesIn(output, "listener state bucket open failed", map[string]any{"level": "ERROR", "bucket": bus.ListenerStateBucket}); len(lines) != 1 ||
		!strings.Contains(fmt.Sprint(lines[0]["error"]), "names another machine") {
		t.Fatalf("the start logged %v, want one ERROR naming the remote server it refused:\n%s", lines, output)
	}
}

// A NATS credential the server refuses at the lease's connection is the listener's own setting, but
// a hub whose servers reload a new nkey one at a time refuses it until each has reloaded, while the
// main client got in through one that had. So the open waits it out under the start's bound, as the
// start's other connects do (natsStart): each refusal is logged at WARN with the wait before the
// next try, and /healthz names it meanwhile; one that outlasts the bound ends the start, its ERROR
// naming the credential, exit 1. Each dial tries ten times a second apart (bus.Dial), so the row's
// bound of 12 s lets one refused dial end inside it and the next end past it. Before, a refused
// credential was tried again every 2 s for as long as the pod ran.
func TestAListenerStateBucketConnectionWhoseCredentialIsRefusedWaitsItOutThenEndsTheStart(t *testing.T) {
	t.Parallel()
	const bound = 12 * time.Second
	if leaseStartChild(t, bound) {
		return
	}
	seed, _ := testnats.User(t)
	_, admitted := testnats.User(t)
	uri := testnats.StartNkeyAuthorized(t, admitted)
	output, took, err := runLeaseStartChild(t, uri, 90*time.Second, "NATS_NKEY_SEED="+seed)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the start whose credential the server refuses ended %v after %s, want exit 1:\n%s", err, took, output)
	}
	if took < bound {
		t.Fatalf("the start whose credential the server refuses ended after %s, inside its %s bound:\n%s", took, bound, output)
	}
	if waits := linesIn(output, listenerStateCredentialRefusedLine, map[string]any{"level": "WARN"}); len(waits) == 0 {
		t.Fatalf("the start ended with no refusal waited out at WARN:\n%s", output)
	}
	if ended := linesIn(output, "listener state bucket connection failed", map[string]any{"level": "ERROR"}); len(ended) != 1 || ended[0]["nats_credential"] == nil {
		t.Fatalf("the start ended with %v, want one ERROR naming the refused credential:\n%s", ended, output)
	}
}
