//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type githubFake struct {
	server  *httptest.Server
	release chan struct{}
	once    sync.Once

	mu     sync.Mutex
	listed int
}

func startGitHubFake(t *testing.T) *githubFake {
	t.Helper()
	fake := &githubFake{release: make(chan struct{})}
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/hook/deliveries") {
			fake.countDeliveryListing()
			fake.holdFirstDeliveryListing(r.Context())
		}
		status, body := githubFakeAnswer(r)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}})
	t.Cleanup(fake.Release)
	return fake
}

const githubFakeInstallation = `{"id":1,"app_slug":"multiprocess","account":{"login":"acme"},` +
	`"permissions":{"actions":"read","pull_requests":"read","contents":"read","metadata":"read"}}`

func githubFakeAnswer(r *http.Request) (int, string) {
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/app/hook/deliveries"):
		return http.StatusOK, "[]"
	case path == "/app/installations":
		return http.StatusOK, "[" + githubFakeInstallation + "]"
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		return http.StatusCreated, fmt.Sprintf(`{"token":"ghs_multiprocess","expires_at":%q}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/installation"):
		return http.StatusOK, githubFakeInstallation
	case path == "/installation/repositories":
		return http.StatusOK, `{"total_count":1,"repositories":[{"id":1,"name":"deploy","full_name":"acme/deploy","private":true,"owner":{"login":"acme"}}]}`
	case r.Method == http.MethodPost && path == "/graphql":
		return http.StatusOK, `{"data":{"search":{"issueCount":0,"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}}`
	case strings.Contains(path, "/actions/workflows/") && strings.HasSuffix(path, "/runs"):
		return http.StatusOK, `{"total_count":0,"workflow_runs":[]}`
	case strings.Contains(path, "/actions/runs/") && strings.HasSuffix(path, "/jobs"):
		return http.StatusOK, `{"total_count":0,"jobs":[]}`
	}
	return http.StatusNotFound, `{"message":"Not Found","documentation_url":"https://docs.github.com/rest"}`
}

func (f *githubFake) holdFirstDeliveryListing(ctx context.Context) {
	select {
	case <-f.release:
		return
	default:
	}
	select {
	case <-f.release:
	case <-ctx.Done():
	case <-time.After(githubHoldCap):
	}
}

func (f *githubFake) countDeliveryListing() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed++
}

func (f *githubFake) deliveryListings() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listed
}

const githubHoldCap = 10 * time.Second

func (f *githubFake) Release() { f.once.Do(func() { close(f.release) }) }

func (f *githubFake) URL() string { return f.server.URL }

// If this test fails because it is brittle, delete it.
func TestOneProcessBindsEachDeliveryDurableAndTheOtherStandsBy(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	seedDeliverySettings(t, pair.database)
	fake := startGitHubFake(t)
	fake.Release()
	env := githubAppEnv(t, fake.URL())
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	env["DISPATCH_TEST_DELIVERY_STANDBY_REPORTS"] = "1"
	takeTriesEndAtTheGiveUp(t, env)
	pair.start(t, env)

	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}

	holders := map[string]*dispatchProcess{}
	bindings := map[string]durableBinding{}
	for _, durable := range deliveryDurables {
		binding, holder := waitForDurableBinder(t, pair, js, durable)
		holders[durable], bindings[durable] = holder, binding
		t.Logf("%s delivers from %s: %s", pair.name(holder), durable, binding)

		for _, process := range []*dispatchProcess{pair.a, pair.b} {
			if errorLines := deliveryOutcomeFor(process, durable).errors; len(errorLines) > 0 {
				t.Errorf("%s logged a delivery error for %s; binding the durable and standing by for it are both ordinary:\n%s\n%s",
					pair.name(process), durable, strings.Join(errorLines, "\n"), pair.buffers())
			}
		}
	}
	requireOneBinderThroughout(t, pair, js, bindings, holders)

	waitForLease(t, pair, leaseRan, "delivery-reconcile")
	pair.awaitLinesQueuedSoFar(t)
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		if errorLines := process.linesMatching(logLineStarting("dispatch delivery:").at("ERROR")); len(errorLines) > 0 {
			t.Errorf("%s logged a delivery error while the reconcile read GitHub:\n%s",
				pair.name(process), rawLines(errorLines))
		}
	}

	dying := holders["delivery-events"]
	survivor := pair.other(dying)
	dying.kill(t)
	handedOver := time.Now()
	reading := testwait.Context(t)
	for _, durable := range deliveryDurables {
		if holders[durable] == dying {
			expireDeliveryFixtureHold(t, pair.database, bindings[durable].hold)
		}
	}
	for _, durable := range deliveryDurables {
		if holders[durable] != dying {
			continue
		}
		survivor.awaitLoggedLine(t, logLine("dispatch delivery: NATS consumer bound", "name", durable))
		binding := readDurableBinding(reading, pair, js, durable)
		if binding.err != nil {
			t.Fatal(binding.err)
		}
		if !binding.bound() || binding.subject == bindings[durable].subject {
			t.Errorf("%s logged a bind of %s after %s died, and NATS has it %s, want it delivering to a fresh subject of the survivor's under a live hold recording that subject, and not the dead holder's %s.\n%s",
				pair.name(survivor), durable, pair.name(dying), binding, bindings[durable].subject, pair.buffers())
		}
	}
	t.Logf("the standby bound the dead holder's durables %v after it died", time.Since(handedOver))
}

// If this test fails because it is brittle, delete it.
func TestAProcessStoppedWhileWaitingForAdmissionReleasesItsDurables(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	seedDeliverySettings(t, pair.database)
	fake := startGitHubFake(t)
	fake.Release()
	app := githubAppEnv(t, fake.URL())
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	peer := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: binary})
	peer.waitHealthy(t)

	waiting := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: "a-key-the-peer-does-not-share", Env: app, Binary: binary})
	waiting.waitForLoggedLine(t, 30*time.Second, registryRefusalLine)
	for _, durable := range deliveryDurables {
		waiting.waitForLoggedLine(t, 10*time.Second, logLine("dispatch delivery: NATS consumer bound", "name", durable))
	}
	standby := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: app, Binary: binary})
	for _, durable := range deliveryDurables {
		standby.waitForLoggedLine(t, 10*time.Second, logLine("dispatch delivery: NATS consumer held by another process; standing by", "name", durable))
	}

	standby.signal(t, syscall.SIGSTOP)
	resumed := false
	defer func() {
		if !resumed {
			_ = standby.Cmd.Process.Signal(syscall.SIGCONT)
		}
	}()
	waitFrozen(t, standby, 10*time.Second)

	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	reading := testwait.Context(t)
	subjects := map[string]string{}
	for _, durable := range deliveryDurables {
		binding := readDurableBinding(reading, pair, js, durable)
		if binding.err != nil {
			t.Fatal(binding.err)
		}
		if !binding.bound() {
			t.Fatalf("%s does not have a live hold and binding before the stop: %s", durable, binding)
		}
		subjects[durable] = binding.subject
	}
	select {
	case <-waiting.Exited:
		t.Fatalf("the process refused admission %s before the row stopped it, having outlasted the %v its admission wait is given:\n%s",
			waiting.Cmd.ProcessState, processes.LiveWindow+processes.HeartbeatInterval, waiting.Output.String())
	default:
	}

	waiting.Terminate(t)
	waiting.WaitExit(t, "SIGTERM")
	stopped := time.Now()
	if code := waiting.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("a process stopped while waiting for admission exited %d, want 0:\n%s", code, waiting.Output.String())
	}
	if waiting.loggedLine(logLine(listeningMessage)) {
		t.Fatalf("the process refused admission served before its stop; the row needs it still waiting:\n%s", waiting.Output.String())
	}
	for _, durable := range deliveryDurables {
		hold, err := readDurableHold(reading, pair.database, durable)
		if err != nil {
			t.Fatal(err)
		}
		if hold.live {
			t.Fatalf("the stopped process left its hold of %s live: %s", durable, hold)
		}
	}
	standby.signal(t, syscall.SIGCONT)
	resumed = true
	for _, durable := range deliveryDurables {
		standby.awaitLoggedLine(t, logLine("dispatch delivery: NATS consumer bound", "name", durable))
		binding := readDurableBinding(reading, pair, js, durable)
		if binding.err != nil {
			t.Fatal(binding.err)
		}
		if !binding.bound() || binding.subject == subjects[durable] {
			t.Errorf("the standby logged a bind for %s, but NATS and PostgreSQL report %s; want a live binding on a fresh subject, not %s",
				durable, binding, subjects[durable])
		}
	}
	t.Logf("the standby bound the delivery durable %v after the stop", time.Since(stopped))
}

const frozenHolderTakeOverWithin = 15*time.Second + 2*time.Second + 8*time.Second

const frozenHolderResumedWindow = 3 * delivery.ShortTestIntakeRenewal

const frozenHolderLossReportWithin = 15 * time.Second

const frozenHolderHandledWithin = 60 * time.Second

// If this test fails because it is brittle, delete it.
func TestAFrozenHolderIsTakenOverAndHandlesNothingOnceResumed(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	seedMergedPullRequestSettings(t, pair.database)
	fake := newMergedPullRequestFake()
	envFor := func(process string) map[string]string {
		env := githubAppEnv(t, fake.serve(t, process))
		env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = (10 * time.Second).String()
		env["DISPATCH_TEST_DELIVERY_SHORT_HOLDS"] = "1"
		return env
	}
	pair.startEach(t, envFor("A"), envFor("B"))

	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}

	holders := map[string]*dispatchProcess{}
	bindings := map[string]durableBinding{}
	for _, durable := range deliveryDurables {
		binding, holder := waitForDurableBinder(t, pair, js, durable)
		holders[durable], bindings[durable] = holder, binding
		t.Logf("%s delivers from %s: %s", pair.name(holder), durable, binding)
	}
	requireOneHoldPerDurable(t, pair)

	frozen := holders[consumernames.DispatchDeliveryDurable]
	standby := pair.other(frozen)
	run := strings.ToLower(uniqueProjectKey(t, ""))
	before := publishMergedPullRequests(t, js, run, 1, 2, 0)
	waitForHandled(t, pair, fake, before, frozenHolderHandledWithin)
	requireHandledBy(t, pair, fake, before, frozen, "before the freeze")
	waitForDurableDrained(t, pair.buffers, js, consumernames.DispatchDeliveryDurable, "before the freeze")
	reconciledBefore := countLease(pair.a, leaseRan, "delivery-reconcile") + countLease(pair.b, leaseRan, "delivery-reconcile")

	boundBeforeFreeze, standbyBoundBeforeFreeze := map[string]int{}, map[string]int{}
	subjectsBeforeFreeze := map[string]string{}
	for _, durable := range deliveryDurables {
		boundBeforeFreeze[durable] = len(deliveryOutcomeFor(frozen, durable).bound)
		standbyBoundBeforeFreeze[durable] = len(deliveryOutcomeFor(standby, durable).bound)
		if holders[durable] == frozen {
			subjectsBeforeFreeze[durable] = bindings[durable].subject
		}
	}
	frozenAt := frozen.signal(t, syscall.SIGSTOP)
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			_ = frozen.Cmd.Process.Signal(syscall.SIGCONT)
		}
	})
	waitFrozen(t, frozen, 10*time.Second)

	whileFrozen := publishMergedPullRequests(t, js, run, 3, 3, 0)
	durable := consumernames.DispatchDeliveryDurable
	waitUntil(t, frozenHolderTakeOverWithin-time.Since(frozenAt), "the frozen holder's deliveries to be pending", func() bool {
		info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, durable, natsgo.Context(testwait.Context(t)))
		return err == nil && info.Config.DeliverSubject == bindings[durable].subject && info.NumAckPending >= len(whileFrozen)
	})
	for _, durable := range deliveryDurables {
		if holders[durable] != frozen {
			continue
		}
		bindings[durable] = waitForTakeOver(t, pair, js, durable, bindings[durable], standby,
			standbyBoundBeforeFreeze[durable], frozenHolderTakeOverWithin-time.Since(frozenAt))
		t.Logf("%s took %s over %v after %s was frozen: %s", pair.name(standby), durable,
			time.Since(frozenAt).Round(time.Millisecond), pair.name(frozen), bindings[durable])
	}
	requireOneHoldPerDurable(t, pair)
	waitForHandled(t, pair, fake, whileFrozen, frozenHolderHandledWithin)
	afterTakeOver := publishMergedPullRequests(t, js, run, 6, 3, 0)
	waitForHandled(t, pair, fake, afterTakeOver, frozenHolderHandledWithin)
	requireHandledBy(t, pair, fake, slices.Concat(whileFrozen, afterTakeOver), standby, "while the holder was frozen")

	resumedAt := frozen.signal(t, syscall.SIGCONT)
	resumed = true
	frozen.waitForLoggedLine(t, frozenHolderLossReportWithin,
		logLine("dispatch delivery: the intake's hold is lost; it stops delivering", "name", consumernames.DispatchDeliveryDurable))
	t.Logf("the resumed process reported its hold of %s lost %v after it resumed", consumernames.DispatchDeliveryDurable,
		time.Since(resumedAt).Round(time.Millisecond))
	afterResume := publishMergedPullRequests(t, js, run, 9, 6, frozenHolderResumedWindow/6)
	waitForHandled(t, pair, fake, afterResume, frozenHolderHandledWithin)
	requireHandledBy(t, pair, fake, afterResume, standby, "after the frozen process resumed")
	waitUntil(t, 30*time.Second, "a delivery reconcile pass with the row's pull requests stored", func() bool {
		return countLease(pair.a, leaseRan, "delivery-reconcile")+countLease(pair.b, leaseRan, "delivery-reconcile") > reconciledBefore
	})

	published := slices.Concat(before, whileFrozen, afterTakeOver, afterResume)
	handled := fake.handled()
	for _, number := range published {
		if handlings := handled[number]; len(handlings) != 1 {
			t.Errorf("pull request %d was handled %d times (%v), want exactly once across the two processes: every message the standby took over is one the frozen process never handled, and the standby handles each once.\n%s",
				number, len(handlings), handlings, pair.buffers())
		}
	}
	for number, handlings := range handled {
		for _, handling := range handlings {
			if handling.process == pair.name(frozen) && !handling.at.Before(frozenAt) {
				t.Errorf("the frozen process handled pull request %d at %s, %v after it was frozen and %v after it resumed, holding no hold of %s by then.\n%s",
					number, handling.at.Format("15:04:05.000"), handling.at.Sub(frozenAt).Round(time.Millisecond),
					handling.at.Sub(resumedAt).Round(time.Millisecond), consumernames.DispatchDeliveryDurable, pair.buffers())
			}
		}
	}
	reading := testwait.Context(t)
	frozen.awaitLinesQueuedSoFar(t)
	for _, durable := range deliveryDurables {
		if bound := deliveryOutcomeFor(frozen, durable).bound; len(bound) > boundBeforeFreeze[durable] {
			t.Errorf("the resumed process logged a bind of %s it had not logged before it was frozen, when the durable is the other process's under its hold:\n%s\n%s",
				durable, strings.Join(bound[boundBeforeFreeze[durable]:], "\n"), pair.buffers())
		}
		if subject, held := subjectsBeforeFreeze[durable]; held {
			subscribers, err := natsSubscribers(reading, pair.natsServer, subject)
			if err != nil {
				t.Fatal(err)
			}
			if len(subscribers) > 0 {
				t.Errorf("the deliver subject %s the frozen process had %s bound to is still subscribed by [%s] %v after it resumed; an intake that finds its hold lost drains its subscription (delivery.heldDurable.StopDelivering).\n%s",
					subject, durable, strings.Join(subscribers, ", "), time.Since(resumedAt).Round(time.Millisecond), pair.buffers())
			}
		}
	}
	for _, durable := range deliveryDurables {
		binding := readDurableBinding(reading, pair, js, durable)
		if binding.err != nil {
			t.Fatal(binding.err)
		}
		if !binding.bound() || !binding.sameBinderAs(bindings[durable]) {
			t.Errorf("%s was %s once the take-over had settled and is %s now the frozen process has resumed, %v after it did: a process that resumed holding nothing takes no durable over.\n%s",
				durable, bindings[durable], binding, time.Since(resumedAt).Round(time.Millisecond), pair.buffers())
		}
	}
	waitForDurableDrained(t, pair.buffers, js, consumernames.DispatchDeliveryDurable, "once every published pull request was handled")
	requireOneHoldPerDurable(t, pair)
	pair.requireRunning(t)
}

type deliveryOutcome struct {
	bound  []string
	errors []string
}

const standbyTriesWatched = 3

func standbyTries(standby *dispatchProcess, durable string) int {
	return len(standby.linesMatching(logLine("dispatch delivery: NATS consumer held by another process; standing by", "name", durable)))
}

const oneBinderSampleEvery = 500 * time.Millisecond

type durableBinding struct {
	exists      bool
	subject     string
	pushBound   bool
	subscribers []string
	err         error
	hold        durableHold
}

func (b durableBinding) bound() bool {
	return b.err == nil && b.exists && b.pushBound && len(b.subscribers) == 1 &&
		b.hold.found && b.hold.live && b.hold.subject == b.subject
}

func (b durableBinding) sameBinderAs(other durableBinding) bool {
	return b.subject == other.subject && b.hold.holder == other.hold.holder && slices.Equal(b.subscribers, other.subscribers)
}

func (b durableBinding) String() string {
	if b.err != nil {
		return fmt.Sprintf("not read whole (%v): consumer found %t, deliver subject %q (push-bound %t), subscribed by [%s], held by %s",
			b.err, b.exists, b.subject, b.pushBound, strings.Join(b.subscribers, ", "), b.hold)
	}
	if !b.exists {
		return "no consumer of that name on the stream, held by " + b.hold.String()
	}
	return fmt.Sprintf("deliver subject %s (push-bound %t), subscribed by [%s], held by %s",
		b.subject, b.pushBound, strings.Join(b.subscribers, ", "), b.hold)
}

type durableHold struct {
	name    string
	found   bool
	holder  string
	token   string
	subject string
	start   uint64
	live    bool
	expires time.Time
}

func (h durableHold) String() string {
	if !h.found {
		return "nobody: duty_holds holds no row named " + h.name
	}
	return fmt.Sprintf("%s (live %t, token %q)", h.holder, h.live, h.token)
}

func requireOneBinderThroughout(t *testing.T, pair *dispatchPair, js natsgo.JetStreamContext,
	first map[string]durableBinding, holders map[string]*dispatchProcess,
) {
	t.Helper()
	requireOneHoldPerDurable(t, pair)
	publishEnvelope(t, js, "github", contracts.GithubJobSubject("acme", "deploy", "500", "completed"), "one-binder-job",
		`{"kind":"job","repo":"acme/deploy","run_id":"500","job_id":"9001","name":"production","status":"completed","conclusion":"success"}`)
	reading := testwait.ReadingContext(t)
	started := time.Now()
	triesBefore := map[string]int{}
	pair.awaitLinesQueuedSoFar(t)
	for _, durable := range deliveryDurables {
		triesBefore[durable] = standbyTries(pair.other(holders[durable]), durable)
	}
	last := testwait.UntilPolling(t, oneBinderSampleEvery, fmt.Sprintf("the standby of each of %v to try %d more times to take it and its saved start to advance under one binder", deliveryDurables, standbyTriesWatched), func() (withOutput[map[string]durableBinding], bool) {
		bindings, advanced, tried := map[string]durableBinding{}, true, true
		for _, durable := range deliveryDurables {
			holder := holders[durable]
			binding := readDurableBinding(reading, pair, js, durable)
			if binding.err != nil {
				t.Fatal(binding.err)
			}
			if !binding.bound() || !binding.sameBinderAs(first[durable]) {
				t.Fatalf("%s was %s and is %s %v later, while %s holds it: nothing takes a durable over from the process holding its hold.\n%s",
					durable, first[durable], binding, time.Since(started).Round(time.Millisecond), pair.name(holder), pair.buffers())
			}
			standby := pair.other(holder)
			if bound := deliveryOutcomeFor(standby, durable).bound; len(bound) > 0 {
				t.Fatalf("%s bound %s %v after %s was already delivering from it under the durable's hold:\n%s\n%s",
					pair.name(standby), durable, time.Since(started).Round(time.Millisecond), pair.name(holder),
					strings.Join(bound, "\n"), pair.buffers())
			}
			bindings[durable] = binding
			advanced = advanced && binding.hold.start > first[durable].hold.start
			tried = tried && standbyTries(standby, durable)-triesBefore[durable] >= standbyTriesWatched
		}
		return readWith(bindings, lazyText(pair.buffers)), advanced && tried
	}).read
	pair.awaitLinesQueuedSoFar(t)
	for _, durable := range deliveryDurables {
		if standby := pair.other(holders[durable]); len(deliveryOutcomeFor(standby, durable).bound) > 0 {
			t.Errorf("%s bound %s while %s delivered from it under the durable's hold:\n%s",
				pair.name(standby), durable, pair.name(holders[durable]), pair.buffers())
		}
		t.Logf("%s's saved start went from %d to %d under one binder: %s", durable,
			first[durable].hold.start, last[durable].hold.start, last[durable])
	}
}

func TestAnAdvancedSavedStartKeepsTheBinderButANewSubjectHolderOrSubscriberDoesNot(t *testing.T) {
	t.Parallel()
	first := durableBinding{
		exists: true, subject: "_INBOX.held", pushBound: true, subscribers: []string{"dispatch (cid 7, sid 2)"},
		hold: durableHold{found: true, holder: "first", token: "_INBOX.held start=10", live: true},
	}
	for _, row := range []struct {
		name   string
		change func(*durableBinding)
		same   bool
	}{
		{name: "the same binder", change: func(*durableBinding) {}, same: true},
		{name: "another subject", change: func(b *durableBinding) {
			b.subject, b.hold.token = "_INBOX.other", "_INBOX.other start=20"
		}},
		{name: "another holder", change: func(b *durableBinding) { b.hold.holder = "second" }},
		{name: "another subscriber", change: func(b *durableBinding) { b.subscribers = []string{"dispatch (cid 8, sid 2)"} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			binding := first
			binding.hold.token = "_INBOX.held start=20"
			row.change(&binding)
			var err error
			if binding.hold.subject, binding.hold.start, err = parseIntakeHoldToken(binding.hold.token); err != nil {
				t.Fatal(err)
			}
			if !binding.bound() {
				t.Fatalf("%s is not bound, so bound and not the comparison would refuse it", binding)
			}
			if same := binding.sameBinderAs(first); same != row.same {
				t.Errorf("%s after %s: the same binder %t, want %t", binding, first, same, row.same)
			}
		})
	}
}

func requireOneHoldPerDurable(t *testing.T, pair *dispatchPair) {
	t.Helper()
	want := make([]string, 0, len(deliveryDurables)+4)
	for _, durable := range deliveryDurables {
		want = append(want, "delivery-intake-"+durable)
	}
	for _, durable := range []string{envoybustest.DispatchCICopiesPosition, cievidence.ReceiptsDurable, cievidence.NotificationsDurable, envoybustest.DispatchLegionStateDurable} {
		want = append(want, "delivery-intake-"+durable)
	}
	slices.Sort(want)
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("one hold for each durable %v", want), func() (withOutput[string], bool) {
		rows, err := pair.database.Pool.Query(reading,
			`select name from duty_holds where name like 'delivery-intake-%' and expires_at > now() order by name`)
		var held []string
		if err == nil {
			held, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			return readWith(fmt.Sprintf("read the intakes' holds: %v", err), lazyText(pair.buffers)), false
		}
		return readWith(fmt.Sprintf("held %v", held), lazyText(pair.buffers)), slices.Equal(held, want)
	})
}

func readDurableBinding(ctx context.Context, pair *dispatchPair, js natsgo.JetStreamContext, durable string) durableBinding {
	var binding durableBinding
	info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, durable, natsgo.Context(ctx))
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
	case err != nil:
		binding.err = fmt.Errorf("read %s: %w", durable, err)
	default:
		binding.exists, binding.subject, binding.pushBound = true, info.Config.DeliverSubject, info.PushBound
		binding.subscribers, binding.err = natsSubscribers(ctx, pair.natsServer, info.Config.DeliverSubject)
	}
	hold, err := readDurableHold(ctx, pair.database, durable)
	binding.hold, binding.err = hold, errors.Join(binding.err, err)
	return binding
}

func natsSubscribers(ctx context.Context, server *testnats.Server, subject string) ([]string, error) {
	endpoint := server.MonitorURL() + "/connz?subs=detail&limit=4096"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", endpoint, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", endpoint, err)
	}
	defer response.Body.Close()
	var listing struct {
		Connections []struct {
			Cid           uint64 `json:"cid"`
			Name          string `json:"name"`
			Subscriptions []struct {
				Subject string `json:"subject"`
				Sid     string `json:"sid"`
			} `json:"subscriptions_list_detail"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listing); err != nil {
		return nil, fmt.Errorf("decode %s: %w", endpoint, err)
	}
	var subscribers []string
	for _, connection := range listing.Connections {
		for _, subscription := range connection.Subscriptions {
			if subscription.Subject == subject {
				subscribers = append(subscribers, fmt.Sprintf("%s (cid %d, sid %s)", connection.Name, connection.Cid, subscription.Sid))
			}
		}
	}
	return subscribers, nil
}

func readDurableHold(ctx context.Context, database *store.Store, durable string) (durableHold, error) {
	hold := durableHold{name: "delivery-intake-" + durable}
	err := database.Pool.QueryRow(ctx,
		`select holder::text, token, expires_at > now(), expires_at from duty_holds where name = $1`,
		hold.name).Scan(&hold.holder, &hold.token, &hold.live, &hold.expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return hold, nil
	}
	if err != nil {
		return hold, fmt.Errorf("read the hold of %s: %w", durable, err)
	}
	hold.found = true
	if hold.subject, hold.start, err = parseIntakeHoldToken(hold.token); err != nil {
		return hold, answerError{fmt.Errorf("read the hold of %s: %w", durable, err)}
	}
	return hold, nil
}

func expireDeliveryFixtureHold(t *testing.T, database *store.Store, hold durableHold) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update duty_holds set expires_at = now()
		where name = $1 and holder::text = $2 and expires_at > now()`, hold.name, hold.holder); err != nil {
		t.Fatalf("expire the stopped holder's %s: %v", hold.name, err)
	}
}

func deliveryOutcomeFor(process *dispatchProcess, durable string) deliveryOutcome {
	var outcome deliveryOutcome
	for _, line := range process.linesMatching(logLineStarting("dispatch delivery:", "name", durable)) {
		switch {
		case line.Level == "ERROR":
			outcome.errors = append(outcome.errors, line.Raw)
		case line.Message == "dispatch delivery: NATS consumer bound":
			outcome.bound = append(outcome.bound, line.Raw)
		}
	}
	return outcome
}

func boundBy(pair *dispatchPair, durable string) []*dispatchProcess {
	var bound []*dispatchProcess
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		if len(deliveryOutcomeFor(process, durable).bound) > 0 {
			bound = append(bound, process)
		}
	}
	return bound
}

func waitForDurableBinder(t *testing.T, pair *dispatchPair, js natsgo.JetStreamContext, durable string) (durableBinding, *dispatchProcess) {
	t.Helper()
	var binding durableBinding
	var holder *dispatchProcess
	reading := testwait.ReadingContext(t)
	testwait.Until(t, durable+" to be one process's to deliver from", func() (withOutput[string], bool) {
		var gone []*dispatchProcess
		for _, process := range []*dispatchProcess{pair.a, pair.b} {
			if hasExited(process) {
				gone = append(gone, process)
			}
		}
		read := readDurableBinding(reading, pair, js, durable)
		failOnAnswer(t, read.err)
		bound := boundBy(pair, durable)
		if read.bound() && len(bound) == 1 {
			binding, holder = read, bound[0]
			return withOutput[string]{}, true
		}
		if len(gone) > 0 {
			t.Fatalf("%s exited before %s was one process's to deliver from: NATS has it %s, and %s logged a bind of it.\n%s",
				processNames(pair, gone), durable, read, processNames(pair, bound), pair.buffers())
		}
		return readWith(fmt.Sprintf("NATS has it %s, and %s logged a bind of it", read, processNames(pair, bound)),
			outputs{{"A", pair.a}, {"B", pair.b}}), false
	})
	return binding, holder
}
