package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An account at its JetStream stream limit (max_streams) refuses the create of the listener state
// bucket, here with two slots left, which the notification stream and the spent-proof bucket take
// (JetStream code 10027). The limit is the account's state, which no setting of the listener
// changes, so the start rule keeps the pod up and not ready, /livez 204 and /healthz 503, logging
// listenerStateAccountStateLine at ERROR with the bucket, the code and the server's text at each
// try, 1 s and then 2 s apart (bus.BucketAccountStateAnswer, openDeliveryLease), as the stream's
// and the other buckets' opens do. Once slots are freed the pod serves. Before, the refusal was
// logged as a connection that failed, a WARN every 2 s with no backoff.
func TestAListenerWhoseAccountIsAtItsStreamLimitWaitsForASlotForTheListenerStateBucketThenServes(t *testing.T) {
	t.Parallel()
	uri, js, fillers := accountAtItsStreamLimit(t, accountStreamLimit-2)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "lease-account-limit")
	awaitAccountRefusals(t, listener, listenerStateAccountStateLine, map[string]any{"bucket": bus.ListenerStateBucket},
		"its account's stream limit refused the listener state bucket")
	freeStreams(t, js, fillers)
	listener.waitHealthy(t)
}

const leaseStartChildEnv = "LISTENER_LEASE_START_CHILD_URL"

const leaseStartChildSeedEnv = "LISTENER_LEASE_START_CHILD_SEED"

func leaseStartChild(t *testing.T, wait time.Duration) bool {
	t.Helper()
	uri := os.Getenv(leaseStartChildEnv)
	if uri == "" {
		return false
	}
	if seed := os.Getenv(leaseStartChildSeedEnv); seed != "" {
		if err := os.Setenv(bus.NkeySeedEnvVar, seed); err != nil {
			t.Fatalf("set the child's nkey seed: %v", err)
		}
	}
	logger := logging.NewWithWriter(leaseTestMachine, os.Stderr)
	start := newNATSStart(wait)
	if l := openDeliveryLease(context.Background(), []string{uri}, 1, leaseTestMachine, "pod-child", logger, start); l != nil {
		fmt.Printf("lease opened, credential still refused: %t\n", start.refusal.Load() != nil)
	}
	return true
}

type leaseStartChildRun struct {
	child  *exec.Cmd
	output *lockedBuffer
	began  time.Time
	exited chan error
}

func startLeaseStartChild(t *testing.T, uri string, env ...string) *leaseStartChildRun {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run", "^"+t.Name()+"$", "-test.count=1", "-test.v")
	child.Env = append(append(os.Environ(), leaseStartChildEnv+"="+uri), env...)
	run := &leaseStartChildRun{child: child, output: &lockedBuffer{}, exited: make(chan error, 1)}
	child.Stdout, child.Stderr = run.output, run.output
	run.began = time.Now()
	if err := child.Start(); err != nil {
		t.Fatalf("start the child: %v", err)
	}
	go func() { run.exited <- child.Wait() }()
	t.Cleanup(func() { _ = child.Process.Kill() })
	return run
}

func (r *leaseStartChildRun) await(t *testing.T, within time.Duration, what string, cond func(output string) bool) {
	t.Helper()
	if !testwait.Holds(within, 50*time.Millisecond, func() bool {
		if cond(r.output.String()) {
			return true
		}
		select {
		case err := <-r.exited:
			r.exited <- err
			if cond(r.output.String()) {
				return true
			}
			t.Fatalf("%s: the child exited %v first:\n%s", what, err, r.output.String())
		default:
		}
		return false
	}) {
		t.Fatalf("%s: not within %s:\n%s", what, within, r.output.String())
	}
}

func (r *leaseStartChildRun) wait(within time.Duration) (string, time.Duration, error) {
	select {
	case err := <-r.exited:
		return r.output.String(), time.Since(r.began), err
	case <-time.After(within):
		_ = r.child.Process.Kill()
		<-r.exited
		return r.output.String(), time.Since(r.began), fmt.Errorf("still running after %s", within)
	}
}

func runLeaseStartChild(t *testing.T, uri string, within time.Duration, env ...string) (string, time.Duration, error) {
	t.Helper()
	return startLeaseStartChild(t, uri, env...).wait(within)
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
	setup := time.Now()
	seed, _ := testnats.User(t)
	_, admitted := testnats.User(t)
	uri := testnats.StartNkeyAuthorized(t, admitted)
	starting := time.Now()
	output, took, err := runLeaseStartChild(t, uri, 90*time.Second, leaseStartChildSeedEnv+"="+seed)
	t.Logf("state bucket refusal phases: setup %s, child %s, child started %s, child returned %s",
		starting.Sub(setup), took, starting.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
	for _, retry := range linesIn(output, listenerStateCredentialRefusedLine, map[string]any{"level": "WARN"}) {
		t.Logf("state bucket refusal retry: time %v, wait %v", retry["time"], retry["retry_in"])
	}
	for _, ended := range linesIn(output, listenerStateEndedLine, map[string]any{"level": "ERROR"}) {
		t.Logf("state bucket refusal end: time %v", ended["time"])
	}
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

func leaseAccountConfig(users ...string) string {
	entries := make([]string, len(users))
	for i, user := range users {
		entries[i] = fmt.Sprintf("{ nkey: %q }", user)
	}
	return fmt.Sprintf("jetstream {}\naccounts {\n  LISTENER: {\n    jetstream: { max_streams: 1 }\n    users: [ %s ]\n  }\n}\n", strings.Join(entries, ", "))
}

type refusedMeanwhile struct {
	child  *leaseStartChildRun
	server *testnats.Server
	admit  string
	filler natsgo.JetStreamContext
}

func leaseCredentialRefusedMeanwhile(t *testing.T) refusedMeanwhile {
	t.Helper()
	seed, user := testnats.User(t)
	adminSeed, admin := testnats.User(t)
	_, rotated := testnats.User(t)
	server, uri := testnats.StartConfig(t, leaseAccountConfig(user, admin), []string{"-js"}, false)
	adminConn, err := testnats.ConnectSeed(t, uri, adminSeed)
	if err != nil {
		t.Fatalf("connect as the account's admin: %v", err)
	}
	t.Cleanup(adminConn.Close)
	js, err := adminConn.JetStream()
	if err != nil {
		t.Fatalf("JetStream in the account: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "FILLER", Subjects: []string{"filler"}}); err != nil {
		t.Fatalf("take the account's one stream slot: %v", err)
	}
	child := startLeaseStartChild(t, uri, leaseStartChildSeedEnv+"="+seed)
	child.await(t, 30*time.Second, "the open to wait out the account's stream limit", func(output string) bool {
		return len(linesIn(output, listenerStateAccountStateLine, map[string]any{"level": "ERROR"})) > 0
	})
	if err := server.Reload(t, leaseAccountConfig(rotated, admin)); err != nil {
		t.Fatalf("stop admitting the lease's nkey: %v", err)
	}
	child.await(t, time.Minute, "the start to wait out the refusal of its nkey", func(output string) bool {
		return len(linesIn(output, listenerStateCredentialRefusedLine, map[string]any{"level": "WARN"})) > 0
	})
	return refusedMeanwhile{child: child, server: server, admit: leaseAccountConfig(user, admin), filler: js}
}

func TestAListenerStateBucketOpenWaitsOutACredentialRefusedMeanwhile(t *testing.T) {
	t.Parallel()
	if leaseStartChild(t, 10*time.Minute) {
		return
	}
	refused := leaseCredentialRefusedMeanwhile(t)
	if err := refused.filler.DeleteStream("FILLER"); err != nil {
		t.Fatalf("free the account's stream slot: %v", err)
	}
	if err := refused.server.Reload(t, refused.admit); err != nil {
		t.Fatalf("admit the lease's nkey again: %v", err)
	}
	output, took, err := refused.child.wait(90 * time.Second)
	if err != nil || !strings.Contains(output, "lease opened, credential still refused: false") {
		t.Fatalf("the start ended %v after %s, want the lease opened and no refusal named once the server admitted its nkey again:\n%s", err, took, output)
	}
}

func TestAListenerStateBucketOpenWhoseCredentialStaysRefusedEndsTheStart(t *testing.T) {
	t.Parallel()
	const bound = 12 * time.Second
	if leaseStartChild(t, bound) {
		return
	}
	refused := leaseCredentialRefusedMeanwhile(t)
	began := time.Now()
	output, _, err := refused.child.wait(90 * time.Second)
	took := time.Since(began)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the start whose credential stays refused ended %v %s after the first refusal, want exit 1:\n%s", err, took, output)
	}
	if took < bound-5*time.Second {
		t.Fatalf("the start whose credential stays refused ended %s after the first refusal, inside its %s bound:\n%s", took, bound, output)
	}
	if ended := linesIn(output, listenerStateEndedLine, map[string]any{"level": "ERROR"}); len(ended) != 1 || ended[0]["nats_credential"] == nil {
		t.Fatalf("the start ended with %v, want one ERROR naming the refused credential:\n%s", ended, output)
	}
}
