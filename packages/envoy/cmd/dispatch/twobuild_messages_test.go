//go:build twobuild

// The bus half of the two-build suite: the messages and subscription settings the two builds pass
// and reconcile while both serve one NATS (twobuild_harness_test.go holds the harness both halves
// start their builds with).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── messages and subscription settings ───────────────────────────────────

// settingsPollsAfter is how many settings polls of durable p logged after the byte cursor. A
// standby of a build before holds compares the durable's settings with its own and updates them in
// place under the durable's consumer lease, at most every 30 s (consumerReconcileInterval in those
// builds), and logs each pass. A build whose intake holds the hold, legion-envoy-v30.21.0 on,
// stands by without touching the durable.
func settingsPollsAfter(p *dispatchProcess, cursor int, durable string) int {
	polls := 0
	for line := range strings.Lines(p.Output.String()[cursor:]) {
		line = strings.TrimRight(line, "\n")
		message, _ := horizontest.Field(line, "msg")
		lease, _ := horizontest.Field(line, "lease")
		if message == "dispatch duty: leased pass ran" && lease == "delivery-consumer-"+durable {
			polls++
		}
	}
	return polls
}

// previousBuildPollsSettings reports whether the previous build is a build before holds: its
// server_processes row is at the defaults of the fleet columns (schema_version 0), which
// legion-envoy-v30.21.0 is the first release to write (firstRolloutRelease). It first waits for
// both builds' processes to be registered.
func previousBuildPollsSettings(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	reading := testwait.ReadingContext(t)
	type registry struct{ processes, beforeHolds int }
	var read registry
	testwait.Until(t, "both builds' processes registered in server_processes", func() (string, bool) {
		if err := builds.database.Pool.QueryRow(reading, `
			select count(*), count(*) filter (where schema_version = 0) from server_processes
		`).Scan(&read.processes, &read.beforeHolds); err != nil {
			return fmt.Sprintf("read the registered server processes: %v", err), false
		}
		return fmt.Sprintf("%+v", read), read.processes >= 2
	})
	return read.beforeHolds > 0
}

// consumerGenerationKey is the consumer metadata key this tree stamps its generation under
// (delivery.consumerGenerationKey, unexported).
const consumerGenerationKey = "dispatch.consumer-generation"

// consumerSettings is what a delivery durable's settings must keep while two builds run.
type consumerSettings struct {
	FilterSubject string
	AckWait       time.Duration
	MaxAckPending int
	Generation    string
}

// streamSettings is what the notification stream's settings must keep while two builds run.
type streamSettings struct {
	MaxAge     time.Duration
	Duplicates time.Duration
	Subjects   []string
	Replicas   int
}

type busSettings struct {
	Consumers map[string]consumerSettings
	Stream    streamSettings
}

func readBusSettings(t *testing.T, js natsgo.JetStreamContext) busSettings {
	t.Helper()
	settings := busSettings{Consumers: map[string]consumerSettings{}}
	for _, durable := range deliveryDurables {
		info, err := js.ConsumerInfo(bus.Stream, durable)
		if err != nil {
			t.Fatalf("read the durable %s: %v", durable, err)
		}
		settings.Consumers[durable] = consumerSettings{
			FilterSubject: info.Config.FilterSubject,
			AckWait:       info.Config.AckWait,
			MaxAckPending: info.Config.MaxAckPending,
			Generation:    info.Config.Metadata[consumerGenerationKey],
		}
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	settings.Stream = streamSettings{
		MaxAge:     info.Config.MaxAge,
		Duplicates: info.Config.Duplicates,
		Subjects:   slices.Clone(info.Config.Subjects),
		Replicas:   info.Config.Replicas,
	}
	return settings
}

func requireBusSettings(t *testing.T, js natsgo.JetStreamContext, want busSettings, when string) {
	t.Helper()
	if got := readBusSettings(t, js); fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("%s, the bus settings are\n%+v\nwant them unchanged from\n%+v", when, got, want)
	}
}

// pullRequestFake is the loopback GitHub both builds' intakes call while they handle a merged pull
// request: the App's installation and token, the pull request, and its first commit. It is one
// state served by one server per build (serve), so each handling is recorded with the build that
// did it.
//
// A handling is one delivery.FetchPullRequest, the read of a merged pull request the delivery
// timeline handles: the intake's, or the reconcile's completion of one the intake left partial.
// It is counted at the one call only FetchPullRequest makes, its read of the first commit,
// GET /repos/{owner}/{repo}/pulls/{number}/commits?per_page=1 (delivery/github_prs.go), which it
// makes exactly once however the handling then ends. The pull request's own fetch,
// GET /repos/{owner}/{repo}/pulls/{number}, counts nothing, since a read that handles no message
// makes it too: the reconcile's refresh of a head row (delivery.Attributor.RefreshPullRequestHead)
// reads it for every merged row stored under an older delivery.AttributionRuleVersion
// (ListStalePullRequestHeads), so a build whose rule is above the other build's reads again each
// merged row the other build wrote. That is a backfill of the row under the newer rule, not a
// second handling of its message. The other listings of the commits -- the head write's, which
// attributes the row, and the completion's, which reads its session trailers -- ask for 100 a
// page, and count nothing either.
//
// The fake takes delay to answer each listing of the commits, which spreads the messages'
// handling over a stop, and a listing whose process went away while it waited (the request's
// context ended) is counted as abandoned. A handling counted is therefore not a handling
// finished: one a stop gave up at its read of the first commit is counted all the same, and NATS
// delivers that message again, which is one of the repeats a hand-over's in-flight window bounds.
// Anything else is answered with an empty list.
type pullRequestFake struct {
	delay time.Duration

	mu        sync.Mutex
	done      map[int][]handling
	abandoned map[int]int
}

// handling is one done handling of a pull request: the build whose server answered it, and when.
type handling struct {
	build string
	at    time.Time
}

func (h handling) String() string { return h.build + " at " + h.at.Format("15:04:05.000") }

func startPullRequestFake(delay time.Duration) *pullRequestFake {
	return &pullRequestFake{delay: delay, done: map[int][]handling{}, abandoned: map[int]int{}}
}

// serve starts a server on the fake's state whose done handlings are build's, and returns its URL:
// the DISPATCH_GITHUB_API_BASE of build's processes.
func (f *pullRequestFake) serve(t *testing.T, build string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"app_slug":"twobuild","permissions":{"contents":"read","actions":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_twobuild","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"number":%d,"title":"A pull request","user":{"login":"octocat"},"labels":[],"merged_at":"2026-10-27T00:00:00Z","additions":1,"deletions":1}`, number)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("per_page") == "1" {
			f.mu.Lock()
			f.done[number] = append(f.done[number], handling{build: build, at: time.Now()})
			f.mu.Unlock()
		}
		select {
		case <-time.After(f.delay):
		case <-r.Context().Done():
			f.mu.Lock()
			f.abandoned[number]++
			f.mu.Unlock()
			return
		}
		_, _ = io.WriteString(w, `[{"sha":"0000000000000000000000000000000000000001","commit":{"message":"A change.","author":{"date":"2026-10-26T00:00:00Z"},"committer":{"date":"2026-10-26T00:00:00Z"}}}]`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

// requireNoEligiblePartialPullRequests requires that the reconcile's counted FetchPullRequest
// producer has no work. The fake lists no App installations, so the reconcile's merged-PR search
// has none to search, and the unlabelled deploy pull requests fail classification before the
// intake writes a row.
func requireNoEligiblePartialPullRequests(t *testing.T, pool *store.Pool, when string) {
	t.Helper()
	partials, err := delivery.ListPartialPullRequests(testwait.Context(t), pool)
	if err != nil {
		t.Fatalf("%s, read eligible partial pull requests: %v", when, err)
	}
	if len(partials) > 0 {
		t.Fatalf("%s, %d eligible partial pull requests leave the reconcile's counted handling producer active, so no handling snapshot can be taken", when, len(partials))
	}
}

// handled is each pull request's done handlings, by number, in the order they were done, and how
// many times a stopping process abandoned it.
func (f *pullRequestFake) handled() (done map[int][]handling, abandoned map[int]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	done = make(map[int][]handling, len(f.done))
	for number, handlings := range f.done {
		done[number] = slices.Clone(handlings)
	}
	return done, maps.Clone(f.abandoned)
}

// seedPullRequestSettings writes the delivery settings the intakes route by: acme/deploy as the
// deploy repository and octocat as the one author whose merged pull requests are read.
func seedPullRequestSettings(t *testing.T, builds *twoBuilds) {
	t.Helper()
	if _, err := delivery.PutSettings(context.Background(), builds.database.Pool, delivery.DeliverySettings{
		DeployRepo:           "acme/deploy",
		DeployWorkflowPath:   ".github/workflows/deploy.yaml",
		PRChecksWorkflowPath: ".github/workflows/pr.yaml",
		ProductionJobNames:   []string{"production"},
		PopulationAuthors:    []string{"octocat"},
	}, model.Actor{Kind: "user", ID: dispatchTestLogin}); err != nil {
		t.Fatalf("seed the delivery settings: %v", err)
	}
}

// publishMergedPullRequest publishes a GitHub-shaped message, a merge of pull request number of
// acme/deploy by octocat, on notifications.github.acme.deploy.pr.<number>, with delivery as its
// message id, and answers the sequence the stream stored it at.
//
// The payload names the head -- its repository, its branch and its commit -- as
// publishMergedPullRequests does in multiprocess_test.go, so that handling it once settles the
// pull request's head row for good. An envelope naming no head repository attributes nobody, and
// the reconcile's merged arm then re-reads the row (ListStalePullRequestHeads), as it re-reads
// every merged row stored under an older rule. That re-read is the reconcile's refresh, which
// makes no read of the first commit, so pullRequestFake counts no handling for it, and the one
// repeat the row can see is a NATS redelivery.
func publishMergedPullRequest(t *testing.T, js natsgo.JetStreamContext, number int, delivery string) uint64 {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true",
		"repo": "acme/deploy", "number": strconv.Itoa(number), "author": "octocat",
		"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", number),
	})
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	envelope := contracts.Envelope{
		EventID:       delivery,
		Source:        "github",
		SourceEventID: delivery,
		Topic:         contracts.GithubResourceSubject("acme", "deploy", "pr", strconv.Itoa(number)),
		DedupeKey:     delivery,
		IssuedAt:      time.Now().Unix(),
		Payload:       string(payload),
		TraceID:       delivery,
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	// Under the test's give-up, not nats.go's 5 s MaxWait, which a loaded machine's acknowledgement
	// can pass (connectEventPublisher).
	ack, err := js.Publish(envelope.Topic, data, natsgo.MsgId(delivery), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("publish %s: %v", envelope.Topic, err)
	}
	return ack.Sequence
}

// boundLines is how many times p has logged that it bound durable.
func boundLines(p *dispatchProcess, durable string) int {
	return len(p.logLines(`msg="dispatch delivery: NATS consumer bound"`, "name="+durable))
}

// waitForBound waits, through the shared wait, for p to have logged that it bound durable more
// than before times.
func waitForBound(t *testing.T, p *dispatchProcess, name, durable string, before int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the %s to bind %s, bound %d times before", name, durable, before), func() (withOutput[int], bool) {
		bound := boundLines(p, durable)
		return readWith(bound, p.Output), bound > before
	})
}

// intakeHoldTTL is the production hold's TTL (delivery.intakeHoldTTL). The observation waits for
// the database to record a renewal beyond the first expiry plus this TTL, not for a quiet span.
const intakeHoldTTL = 15 * time.Second

// bindingCheckEvery is how often a wait reads whether the restarted current build changed the
// durable's binding: each read copies and scans the process's output and asks NATS for the
// consumer, so a wait makes it at this pace rather than at testwait's.
const bindingCheckEvery = 200 * time.Millisecond

// readIntakeDecision reports whether p logged a terminal events-intake decision in a complete line
// after the byte cursor. It advances the cursor past each complete line and leaves an unfinished
// line for the next read. A cursor inside a line skips that line even once it is finished: it did
// not begin after the observation boundary.
func readIntakeDecision(p *dispatchProcess, cursor *int) bool {
	output := p.Output.String()
	for *cursor < len(output) {
		end := strings.IndexByte(output[*cursor:], '\n')
		if end < 0 {
			break
		}
		start := *cursor
		*cursor += end + 1
		if start > 0 && output[start-1] != '\n' {
			continue
		}
		line := output[start : *cursor-1]
		if name, _ := horizontest.Field(line, "name"); name != bus.DispatchDeliveryDurable {
			continue
		}
		switch message, _ := horizontest.Field(line, "msg"); message {
		case "dispatch delivery: NATS consumer held by another process; standing by",
			"dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go",
			"dispatch delivery: NATS consumer bound":
			return true
		}
	}
	return false
}

// waitForIntakeDecision waits for this process's next terminal events-intake decision, a forbidden
// bind among them, so the caller's ownership assertion judges it. A changed binding, read every
// bindingCheckEvery, also ends the wait rather than hiding a failed ownership assertion behind the
// missing next refusal; a check that fails to read is tried again at the next, and the give-up
// prints its error, while NATS's answer that the durable or its stream is not there fails the test
// at once (failOnAnswer).
func waitForIntakeDecision(t *testing.T, p *dispatchProcess, cursor int, when string, bindingChanged func(context.Context) (bool, error)) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	var lastBindingCheck time.Time
	var bindingRead string
	testwait.Until(t, fmt.Sprintf("a terminal %s intake decision %s", bus.DispatchDeliveryDurable, when), func() (withOutput[string], bool) {
		if readIntakeDecision(p, &cursor) {
			return withOutput[string]{}, true
		}
		if bindingChanged != nil && time.Since(lastBindingCheck) >= bindingCheckEvery {
			lastBindingCheck = time.Now()
			changed, err := bindingChanged(reading)
			if changed {
				return withOutput[string]{}, true
			}
			failOnAnswer(t, err)
			bindingRead = failedBindingCheck(err)
		}
		return readWith("no terminal decision yet"+bindingRead, p.Output), false
	})
}

// failedBindingCheck is what a wait's reading adds of a check of the durable's binding that
// answered err: nothing when it read.
func failedBindingCheck(err error) string {
	if err == nil {
		return ""
	}
	return "; the last check of the durable's binding failed: " + err.Error()
}

// waitForIntakeHoldRenewal observes one holder/token until its expiry advances a whole TTL.
// Ownership changes return to the caller's original assertion first; a vanished or replaced hold
// that assertion cannot explain is an error, never an observation of renewal. A read of the hold
// that fails inside the wait, or a check of the binding that fails to read, is tried again, and the
// give-up prints its error; NATS's answer that the durable or its stream is not there fails the
// test at once (failOnAnswer).
func waitForIntakeHoldRenewal(t *testing.T, pool *store.Pool, bindingChanged func(context.Context) (bool, error)) error {
	t.Helper()
	read := func(ctx context.Context) (holder, token string, expiresAt time.Time, err error) {
		err = pool.QueryRow(ctx, `
			select holder::text, token, expires_at from duty_holds where name = $1
		`, "delivery-intake-"+bus.DispatchDeliveryDurable).Scan(&holder, &token, &expiresAt)
		return
	}
	holder, token, expiry, err := read(testwait.Context(t))
	if err != nil {
		return fmt.Errorf("read the events intake's hold before its renewal: %w", err)
	}
	reading := testwait.ReadingContext(t)
	var observationErr error
	var lastBindingCheck time.Time
	var bindingRead string
	previousExpiry := expiry
	renewedPast := expiry.Add(intakeHoldTTL)
	testwait.Until(t, "the same events intake hold renewed beyond its first expiry plus its TTL", func() (string, bool) {
		nowHolder, nowToken, expiresAt, err := read(reading)
		now := time.Now()
		if lastBindingCheck.IsZero() || !expiresAt.Equal(previousExpiry) || now.Sub(lastBindingCheck) >= bindingCheckEvery {
			lastBindingCheck = now
			changed, checkErr := bindingChanged(reading)
			if changed {
				return "", true
			}
			failOnAnswer(t, checkErr)
			bindingRead = failedBindingCheck(checkErr)
		}
		previousExpiry = expiresAt
		if errors.Is(err, pgx.ErrNoRows) {
			observationErr = fmt.Errorf("the events intake's hold of holder %s token %q vanished before its renewal: %w", holder, token, err)
			return "", true
		}
		if err != nil {
			return fmt.Sprintf("read the events intake's hold during its renewal: %v%s", err, bindingRead), false
		}
		if nowHolder != holder || nowToken != token {
			observationErr = fmt.Errorf("the events intake's hold changed from holder %s token %q to holder %s token %q before its renewal", holder, token, nowHolder, nowToken)
			return "", true
		}
		return fmt.Sprintf("the hold expires at %s%s", expiresAt.Format(time.RFC3339Nano), bindingRead), !expiresAt.Before(renewedPast)
	})
	return observationErr
}

func twoBuildsBuffers(builds *twoBuilds) func() string {
	return func() string {
		return fmt.Sprintf("the %s:\n%s\nthe %s:\n%s",
			builds.previousName(), builds.previous().Output.String(), builds.currentName(), builds.current().Output.String())
	}
}

// consumerBinding is where the durable delivers and whether a subscriber is bound there, read on
// ctx: a wait's reading context, or testnats.Context outside every wait.
func consumerBinding(ctx context.Context, js natsgo.JetStreamContext, durable string) (string, error) {
	info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
	if err != nil {
		return "", fmt.Errorf("read the durable %s: %w", durable, err)
	}
	return fmt.Sprintf("delivering to %s (bound %t)", info.Config.DeliverSubject, info.PushBound), nil
}

// pullRequestMessages is how many GitHub-shaped messages the row publishes: half across a stop of
// each build while it holds the intake.
const pullRequestMessages = 50

// messagesRow is what TestTwoBuildsPassMessagesBothWays keeps across its hand-overs: its builds,
// the JetStream context it publishes and reads the durables on, the fake its builds call, and the
// stream sequence of each message it published, whichever half published it. It also keeps what
// a failure of the row logs (logOnFailure): the events durable's whole consumer info as read at
// each bind of it and just before each stop of its holder (readEventsDurable), and every process
// the row started, since builds.a and builds.b name only the latest process of each build.
type messagesRow struct {
	builds    *twoBuilds
	js        natsgo.JetStreamContext
	fake      *pullRequestFake
	sequences map[int]uint64

	durableReads []string
	processes    []startedProcess
}

// startedProcess is a process the row started, and what the failure's log calls it.
type startedProcess struct {
	name    string
	process *dispatchProcess
}

// started keeps p, a process of build the row has just started, for the failure's log, and
// returns it.
func (r *messagesRow) started(build string, p *dispatchProcess) *dispatchProcess {
	r.processes = append(r.processes, startedProcess{
		name:    fmt.Sprintf("process %d the row started, of the %s", len(r.processes)+1, build),
		process: p,
	})
	return p
}

// readEventsDurable keeps the events durable's whole consumer info as it reads now, as JSON, for
// the failure's log, under when: the bind or the stop it is read at, and returns it, or the read's
// error. A read that fails is kept as its error. An encoding that fails is kept as its error too,
// and is no error of the read, which still returns the info it read.
func (r *messagesRow) readEventsDurable(when string) (*natsgo.ConsumerInfo, error) {
	read := when + " (" + time.Now().Format("15:04:05.000") + "): "
	info, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		r.durableReads = append(r.durableReads, read+"the read failed: "+err.Error())
		return nil, err
	}
	encoded, err := json.Marshal(info)
	if err != nil {
		r.durableReads = append(r.durableReads, read+"the encoding failed: "+err.Error())
		return info, nil
	}
	r.durableReads = append(r.durableReads, read+string(encoded))
	return info, nil
}

// waitForBinds waits for p, which a failure calls name, to have bound each delivery durable more
// times than before says, and reads the events durable once p has bound it (readEventsDurable).
// That read serves only the failure's log, so one that fails is kept there and fails nothing.
func (r *messagesRow) waitForBinds(t *testing.T, p *dispatchProcess, name string, before map[string]int) {
	t.Helper()
	for _, durable := range deliveryDurables {
		waitForBound(t, p, name, durable, before[durable])
		if durable == bus.DispatchDeliveryDurable {
			r.readEventsDurable("once the " + name + " bound it")
		}
	}
}

// logOnFailure has the row, once it has failed, log the events durable's consumer info as it read
// it and the `dispatch delivery:` lines of every process it started, in the order it started them.
func (r *messagesRow) logOnFailure(t *testing.T) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		t.Logf("the %s durable's consumer info, as read at each bind of it and just before each stop of its holder:\n%s",
			bus.DispatchDeliveryDurable, strings.Join(r.durableReads, "\n"))
		for _, started := range r.processes {
			t.Logf("the `dispatch delivery:` lines of %s:\n%s", started.name,
				strings.Join(started.process.logLines("dispatch delivery:"), "\n"))
		}
	})
}

// handOver is one stop of the process holding the events durable and the take-over that follows
// it: which build stopped and which took over, when the stop began (stopBegan) and when the
// stopping process had exited (exited), the durable's ack floor just before the stop (floor, when
// floorRead says its read did not fail), the lowest sequence the taking build handled after the
// stop began (start, deliveredFrom), the messages the stopping process logged handing back, and
// the durable's in-flight window, the most repeats the row allows the hand-over.
//
// A message at or below the floor read just before the stop was acknowledged before the stop
// began: a repeat of one that the hand-over delivered fails the row. A failed read before the
// stop fails the row as well (publishAcrossStop), and leaves the hand-over no floor to check its
// repeats against, while every other check of them still runs.
//
// start is read off the handlings, never off the durable's config: a kept durable keeps the
// OptStartSeq it was created with, which says nothing of where it delivers from after the
// hand-over.
type handOver struct {
	stopping, taking  string
	stopBegan, exited time.Time
	floor             uint64
	floorRead         bool
	start             uint64
	handedBack        map[int]bool
	window            int
}

// floorText is what a report says of the durable's ack floor just before the stop.
func (h handOver) floorText() string {
	if !h.floorRead {
		return "no ack floor, since its read just before the stop failed, which fails the row, so no repeat was checked against one"
	}
	return "ack floor " + strconv.FormatUint(h.floor, 10)
}

// delivered is what a report says of start (deliveredFrom).
func (h handOver) delivered() string {
	if h.start == math.MaxUint64 {
		return "none of the row's messages"
	}
	return "from sequence " + strconv.FormatUint(h.start, 10)
}

// deliveredFrom is the lowest stream sequence among the messages done records over's taking
// build handling after over's stop began (stopBegan), or past every sequence when that build
// handled none of them.
func deliveredFrom(over handOver, done map[int][]handling, sequences map[int]uint64) uint64 {
	start := uint64(math.MaxUint64)
	for number, handlings := range done {
		for _, handled := range handlings {
			if handled.build == over.taking && handled.at.After(over.stopBegan) {
				start = min(start, sequences[number])
			}
		}
	}
	return start
}

// deliveredAgainBy is the index in overs of the hand-over that delivered a message handled twice,
// as handlings, a second time, whichever half published it: the one whose stopping build did the
// first handling before its process had exited (exited) and whose taking build did the second
// after its stop began (stopBegan). Both handlings can lie between those two times, since the
// taking build can take the durable over before the stopping process has exited. It answers false
// for any other handlings.
func deliveredAgainBy(overs []handOver, handlings []handling) (int, bool) {
	if len(handlings) != 2 {
		return 0, false
	}
	first, second := handlings[0], handlings[1]
	for index, over := range overs {
		if first.build == over.stopping && first.at.Before(over.exited) &&
			second.build == over.taking && second.at.After(over.stopBegan) {
			return index, true
		}
	}
	return 0, false
}

// publishAcrossStop publishes a merged pull request for each of numbers while holder delivers from
// the events durable, keeping each one's stream sequence in r.sequences, stops holder gracefully
// once ten of them are handled, and waits for standby to take both delivery durables over and for
// every one of numbers to be handled. It returns that hand-over, whose start deliveredFrom reads
// once every message of the row is handled. Its stopBegan is read just before holder is signalled,
// so every handling standby does after the hand-over comes after it, those before holder's
// process exited included; its exited is read once holder's process has exited, so every handling
// holder did comes before it.
//
// Nothing reads a durable from holder's stop until standby has bound it. A take-over of this
// tree's that creates the durable again deletes it first (delivery.heldDurable.finishTakeOver), so
// between those two calls the durable does not exist, and standby can be in that gap as holder's
// process exits. The window, and the consumer info that gives the hand-over its ack floor and the
// failure's log its read (readEventsDurable), are therefore read while holder still delivers, and
// the consumer info again once standby has bound the durable.
// A failed read just before the stop fails the row, naming its error, and leaves the hand-over no
// ack floor; the row goes on, so its failure still reports every other finding.
func (r *messagesRow) publishAcrossStop(t *testing.T, numbers []int, holder, standby *dispatchProcess) handOver {
	t.Helper()
	handledOf := func() int {
		done, _ := r.fake.handled()
		count := 0
		for _, number := range numbers {
			if len(done[number]) > 0 {
				count++
			}
		}
		return count
	}
	for _, number := range numbers {
		r.sequences[number] = publishMergedPullRequest(t, r.js, number, fmt.Sprintf("twobuild-delivery-%d-%s", number, strings.ToLower(uniqueProjectKey(t, ""))))
	}
	// The holder stops with the messages part handled: past the first ten, well before the last,
	// at 300 ms a message.
	testwait.Until(t, fmt.Sprintf("the %s to handle ten of the %d pull requests", r.builds.buildName(holder), len(numbers)), func() (withOutput[int], bool) {
		handled := handledOf()
		return readWith(handled, holder.Output), handled >= 10
	})
	standbyBound := make(map[string]int, len(deliveryDurables))
	for _, durable := range deliveryDurables {
		standbyBound[durable] = boundLines(standby, durable)
	}
	over := handOver{
		stopping: r.builds.buildName(holder), taking: r.builds.buildName(standby),
		window: readBusSettings(t, r.js).Consumers[bus.DispatchDeliveryDurable].MaxAckPending,
	}
	info, err := r.readEventsDurable("just before the " + over.stopping + "'s stop")
	if err != nil {
		t.Errorf("the read of the %s durable just before the %s's stop failed, so the hand-over from the %s to the %s has no ack floor to check its repeats against: %v",
			bus.DispatchDeliveryDurable, over.stopping, over.stopping, over.taking, err)
	} else {
		over.floor, over.floorRead = info.AckFloor.Stream, true
	}
	over.stopBegan = time.Now()
	stop(t, holder)
	over.exited = time.Now()
	t.Logf("stopped the %s with %d of %d pull requests handled", over.stopping, handledOf(), len(numbers))
	r.waitForBinds(t, standby, over.taking, standbyBound)
	over.handedBack = handedBackNumbers(holder)
	t.Logf("the %s took the durables over; the %s had logged handing back %v",
		over.taking, over.stopping, slices.Sorted(maps.Keys(over.handedBack)))
	testwait.Until(t, fmt.Sprintf("all %d pull requests to be handled after the %s's stop", len(numbers), over.stopping), func() (withOutput[int], bool) {
		handled := handledOf()
		return readWith(handled, standby.Output), handled >= len(numbers)
	})
	return over
}

// acknowledgeCall is what intakeDelivery.acknowledge (delivery/intake_delivery.go) names its call
// to callNATS, callNATS(d.tuning, "acknowledge message", ...), which builds each line it logs when
// that call fails from "dispatch delivery: " and that name (handBackMessages).
const acknowledgeCall = "acknowledge message"

// handBackMessages is the lines of the events intake that the row counts as a hand-back, each
// logged with the message's subject:
//
//   - a handler its stop gave up: Intake.deliver's line (delivery/intake.go), before it calls
//     intakeDelivery.handBack;
//   - an envelope whose pull request's head row was not stored: Intake.deliver's line
//     (delivery/intake.go), before it hands the envelope back with a delay;
//   - an acknowledgement NATS refused, which intakeDelivery.acknowledge hands back when the refusal
//     comes in time: callNATS's line for acknowledgeCall (delivery/intake_delivery.go), "dispatch
//     delivery: "+what for any error but two, and that followed by ": the connection had closed"
//     or ": the connection is reconnecting, so the message is left with the durable for its ack
//     wait" for those two.
//
// The job intake's line for a message it hands back (delivery/jobs.go) names a job event's
// subject, never a pull request's, so it is not one of them.
var handBackMessages = []string{
	"dispatch delivery: the intake stopped before the event's handling finished; handing it back",
	"dispatch delivery: a pull request's head row was not stored; handing the envelope back",
	"dispatch delivery: " + acknowledgeCall,
	"dispatch delivery: " + acknowledgeCall + ": the connection had closed",
	"dispatch delivery: " + acknowledgeCall + ": the connection is reconnecting, so the message is left with the durable for its ack wait",
}

// handedBackNumbers is every pull request p logged handing back rather than acknowledging, by
// handBackMessages. Each line names the message's subject, whose last token is the pull request
// number.
func handedBackNumbers(p *dispatchProcess) map[int]bool {
	numbers := map[int]bool{}
	for _, message := range handBackMessages {
		for _, line := range p.logLines(`msg="` + message + `"`) {
			_, after, found := strings.Cut(line, "subject=notifications.github.acme.deploy.pr.")
			if !found {
				continue
			}
			digits := after
			if end := strings.IndexAny(digits, " \t\""); end >= 0 {
				digits = digits[:end]
			}
			if number, err := strconv.Atoi(digits); err == nil {
				numbers[number] = true
			}
		}
	}
	return numbers
}

// pullRequestNumbers is count pull request numbers from first.
func pullRequestNumbers(first, count int) []int {
	numbers := make([]int, count)
	for index := range numbers {
		numbers[index] = first + index
	}
	return numbers
}

// Messages and subscription settings pass between the two builds with none skipped, and no
// message handled twice but where at-least-once delivery makes it so. Issues created on either
// build produce outbox events whose ids are exactly the ids the stream holds, the events the
// database held once both builds of the row had started left out: the lane's earlier builds wrote
// some, the earlier one's seeded rows among them, and published them on a NATS server of their own
// (laneDatabase), and the row's builds wrote others as they started, such as the delivery-rank
// cutover's project.updated. GitHub-shaped messages are each handled, the set of their delivery ids
// the set handled, across a graceful stop of the build that holds the intake: this tree first,
// then the previous build.
//
// Four handlers run at once (the durable's MaxAckPending), each finishing in its own time, so when
// a holder's process exits it may not have had every message it was delivered acknowledged, and a
// take-over delivers some of them again (takeOverStart's doc states how many a take-over of this
// tree's does). Each message delivered again may be handled a second time, by the build that took
// the durable over, even before the stopping process has exited (deliveredAgainBy).
//
// So a repeat is allowed only where the row can show it came from a hand-over: its first handling
// is the stopping build's before that process exited, its second the taking build's after that
// stop began (deliveredAgainBy), whichever half published the message, its stream sequence is
// above the ack floor the durable had just before that stop (handOver.floor), and there are no
// more of them at one hand-over than the durable's in-flight window. Every other repeat fails the
// row -- a message handled twice by one build, a third handling, two handlings no hand-over
// accounts for, and above all a repeat of a message at or below that floor, which was
// acknowledged before the stop began. A failed read of the durable before a stop fails the row as
// well, and leaves that hand-over no floor to check its repeats against, while every other check
// of the row still runs. A message no build handled fails the row too. A failure of the row also
// logs the events durable's consumer info as read at each bind of it and just before each stop of
// its holder, and the `dispatch delivery:` lines of every process the row started
// (messagesRow.logOnFailure).
//
// The delivery durables' filter, ack wait, ack bound and generation, and the stream's age,
// duplicate window, subjects and replicas, stay as they are with both builds running, and across a
// restart of each build in turn. A previous build before holds, such as the first-rollout build,
// polls the durables' settings while it stands by, and the settings are read after two of its
// polls of each durable; a build that holds the hold polls nothing, so there is nothing to wait for.
// While a process of the previous build delivers from the durable, a restarted process of this
// tree stands by rather than take the durable from it. From legion-envoy-v30.21.0 on, the previous
// build holds the durable's hold, and the restarted process stands by because takeHold refuses a
// live hold. A build before holds delivers under no hold, and the restarted process stands by
// because it finds the durable bound to a subject no hold recorded (boundElsewhere).
//
// Reconcile stays enabled, with no eligible partial rows after both builds boot or after either
// hand-over drains. The final handling snapshot follows the drained durable and the restarted
// previous process's terminal events-intake decision.
//
// The restarted current process must stand by on its first terminal decision and on a fresh one
// after the same holder/token's expiry advances by a full 15-second hold TTL. These checks cover
// the observed attempts and published work, not every future poll of a running process.
func TestTwoBuildsPassMessagesBothWays(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	seedPullRequestSettings(t, builds)
	// One App key for both builds; each build calls its own server of the one fake, so each
	// handling is recorded with the build that did it.
	fake := startPullRequestFake(300 * time.Millisecond)
	app := githubAppEnv(t, "")
	previousEnv, currentEnv := maps.Clone(app), maps.Clone(app)
	previousEnv["DISPATCH_GITHUB_API_BASE"] = fake.serve(t, builds.previousName())
	currentEnv["DISPATCH_GITHUB_API_BASE"] = fake.serve(t, builds.currentName())
	js, err := testnats.Connect(t, builds.nats).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	row := &messagesRow{builds: builds, js: js, fake: fake, sequences: map[int]uint64{}}
	row.logOnFailure(t)

	// This tree creates the durables, stamped with its generation, and holds them; the previous
	// build starts beside it as a standby, which is a rolling release's first moment.
	row.started(builds.currentName(), builds.startCurrent(t, currentEnv))
	row.waitForBinds(t, builds.current(), builds.currentName(), nil)
	row.started(builds.previousName(), builds.startPrevious(t, previousEnv))

	head := streamHead(t, js)
	// The events the database holds once both builds run are not the row's: the lane's earlier
	// rows', and what a build wrote as it started, such as the delivery-rank cutover's
	// project.updated of each project when the fleet first agrees on this tree
	// (api.DeliveryRankCutover). Read after the stream's head, an event written before this read
	// is left out of both sides below, and one written after it is published past the head.
	lane := map[string]bool{}
	for _, id := range queryRows(t, builds, "read the events the database holds before the row writes any", `select id::text from events`) {
		lane[id] = true
	}
	settingsCursor := builds.previous().Output.Len()
	baseline := readBusSettings(t, js)
	requireNoEligiblePartialPullRequests(t, builds.database.Pool, "before publishing")
	t.Logf("bus settings with both builds running: %+v", baseline)

	t.Run("outbox events", func(t *testing.T) {
		project := uniqueProjectKey(t, "OBX")
		builds.current().createProject(t, project, "Two builds")
		for _, writer := range []*dispatchProcess{builds.previous(), builds.current(), builds.previous(), builds.current()} {
			key, _ := createDocument(t, writer, project, "Created on the "+builds.buildName(writer), "spec")
			writer.call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", `{"body":"A comment."}`, http.StatusCreated)
		}
		waitForEveryEventPublished(t, builds.database)
		events := publishedEventIDs(t, builds)
		maps.DeleteFunc(events, func(id string, _ bool) bool { return lane[id] })
		streamed := map[string]bool{}
		for _, item := range readStreamFrom(t, js, head) {
			if item.Source == "dispatch" && !lane[item.SourceEventID] {
				streamed[item.SourceEventID] = true
			}
		}
		if got, want := slices.Sorted(maps.Keys(streamed)), slices.Sorted(maps.Keys(events)); !slices.Equal(got, want) {
			t.Errorf("the stream holds the events\n%v\nwant exactly the events both builds wrote\n%v", got, want)
		}
	})

	if previousBuildPollsSettings(t, builds) {
		for _, durable := range deliveryDurables {
			testwait.Until(t, fmt.Sprintf("two settings polls of %s by the %s", durable, builds.previousName()), func() (int, bool) {
				polls := settingsPollsAfter(builds.previous(), settingsCursor, durable)
				return polls, polls >= 2
			})
		}
		requireBusSettings(t, js, baseline, "after two settings polls of each durable by the previous build")
	} else {
		t.Logf("the %s holds the intake's hold, so its standby polls no durable's settings", builds.previousName())
	}

	if boundLines(builds.previous(), bus.DispatchDeliveryDurable) != 0 {
		t.Fatalf("the %s bound %s while the %s held it:\n%s", builds.previousName(), bus.DispatchDeliveryDurable,
			builds.currentName(), builds.previous().Output.String())
	}
	half := pullRequestMessages / 2
	currentHandOver := row.publishAcrossStop(t, pullRequestNumbers(1001, half), builds.current(), builds.previous())
	waitForDurableDrained(t, twoBuildsBuffers(builds), js, bus.DispatchDeliveryDurable, "after the first hand-over")
	requireNoEligiblePartialPullRequests(t, builds.database.Pool, "after the first hand-over")

	// This tree, stopped above, comes back while the previous build delivers from the durable: it
	// stands by and never takes the binding from it. A previous build from legion-envoy-v30.21.0 on
	// holds the durable's hold, which takeHold refuses while it is live; a build before holds
	// delivers under no hold, and the restarted build finds the durable bound elsewhere.
	binding, err := consumerBinding(testnats.Context(t), js, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatal(err)
	}
	row.started(builds.currentName(), builds.startCurrent(t, currentEnv))
	waitForIntakeDecision(t, builds.current(), 0, "after the current build restarted", nil)
	bindingChanged := func(ctx context.Context) (bool, error) {
		if boundLines(builds.current(), bus.DispatchDeliveryDurable) > 0 {
			return true, nil
		}
		now, err := consumerBinding(ctx, js, bus.DispatchDeliveryDurable)
		return err == nil && now != binding, err
	}
	requireStandby := func() {
		t.Helper()
		bound := boundLines(builds.current(), bus.DispatchDeliveryDurable)
		now, err := consumerBinding(testnats.Context(t), js, bus.DispatchDeliveryDurable)
		if err != nil {
			t.Fatal(err)
		}
		if bound > 0 || now != binding {
			t.Fatalf("the restarted %s took %s from the %s, which delivers from it under no hold: the durable was %s and is %s, and the restarted build logged %d binds:\n%s",
				builds.currentName(), bus.DispatchDeliveryDurable, builds.previousName(), binding, now, bound, builds.current().Output.String())
		}
	}
	requireStandby()
	renewalErr := waitForIntakeHoldRenewal(t, builds.database.Pool, bindingChanged)
	requireStandby()
	if renewalErr != nil {
		t.Fatal(renewalErr)
	}
	cursor := builds.current().Output.Len()
	waitForIntakeDecision(t, builds.current(), cursor, "after the events intake's hold renewed past its original expiry", bindingChanged)
	requireStandby()
	requireBusSettings(t, js, baseline, "after the current build restarted")

	// The previous build, now the holder, stops with the second half part handled; this tree
	// takes the durables over, and the previous build comes back.
	previousHandOver := row.publishAcrossStop(t, pullRequestNumbers(1001+half, pullRequestMessages-half), builds.previous(), builds.current())
	row.started(builds.previousName(), builds.startPrevious(t, previousEnv))
	requireBusSettings(t, js, baseline, "after the previous build restarted")

	// Read last, after both restarts, so a message either hand-over delivered again and had
	// handled again is counted. A handling a stopping process abandoned is one of them: it is
	// counted at its read of the first commit, which it made, and NATS delivers that message again,
	// so the build that took the durable over handles it once more.
	waitForIntakeDecision(t, builds.previous(), 0, "after the previous build restarted", nil)
	waitForDurableDrained(t, twoBuildsBuffers(builds), js, bus.DispatchDeliveryDurable, "after the second hand-over")
	requireNoEligiblePartialPullRequests(t, builds.database.Pool, "before the handling snapshot")
	done, abandoned := fake.handled()
	handOvers := []handOver{currentHandOver, previousHandOver}
	for index := range handOvers {
		handOvers[index].start = deliveredFrom(handOvers[index], done, row.sequences)
	}
	var twice, unhandled []string
	again := make([][]string, len(handOvers))
	for number, handlings := range done {
		if len(handlings) == 1 {
			continue
		}
		described := fmt.Sprintf("#%d seq %d %d time(s) %v", number, row.sequences[number], len(handlings), handlings)
		index, found := deliveredAgainBy(handOvers, handlings)
		switch {
		case !found:
			twice = append(twice, described)
		case handOvers[index].floorRead && row.sequences[number] <= handOvers[index].floor:
			over := handOvers[index]
			twice = append(twice, fmt.Sprintf("%s, at or below the ack floor %d the durable had just before the %s's stop, delivered again by the hand-over to the %s",
				described, over.floor, over.stopping, over.taking))
		default:
			again[index] = append(again[index], described)
		}
	}
	for _, number := range pullRequestNumbers(1001, pullRequestMessages) {
		if len(done[number]) == 0 {
			unhandled = append(unhandled, "#"+strconv.Itoa(number))
		}
	}
	if len(done) != pullRequestMessages || len(twice) > 0 || len(unhandled) > 0 {
		slices.Sort(twice)
		t.Errorf("the %d GitHub messages were handled as %d distinct pull requests; handled more than once other than once by a hand-over's stopping build before its process exited and once by its taking build after its stop began, or delivered again by a hand-over at or below the ack floor the durable had just before its stop: %v; never handled: %v",
			pullRequestMessages, len(done), twice, unhandled)
	}
	for index, over := range handOvers {
		slices.Sort(again[index])
		t.Logf("the hand-over from the %s to the %s, its stop begun at %s and the %s's process exited at %s: the durable had %s just before the stop; handled %s by the %s after the stop began; the %s logged handing back %v; handled again by the %s, against an in-flight window of %d: %v",
			over.stopping, over.taking, over.stopBegan.Format("15:04:05.000"), over.stopping, over.exited.Format("15:04:05.000"), over.floorText(), over.delivered(), over.taking,
			over.stopping, slices.Sorted(maps.Keys(over.handedBack)), over.taking, over.window, again[index])
		if len(again[index]) > over.window {
			t.Errorf("the hand-over from the %s had %d message(s) handled again, more than the durable's in-flight window of %d: the take-over delivered again more than the stopping process can have had unacknowledged (handled %s by the %s after it)",
				over.stopping, len(again[index]), over.window, over.delivered(), over.taking)
		}
	}
	if len(abandoned) > 0 {
		t.Logf("handlings a stopping process abandoned unfinished, each handled again after: %v", abandoned)
	}
}

// publishedEventIDs is the id of every event the outbox has published, as the stream's envelopes
// carry it (source_event_id).
func publishedEventIDs(t *testing.T, builds *twoBuilds) map[string]bool {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), `select id::text from events where published_at is not null`)
	if err != nil {
		t.Fatalf("read the published events: %v", err)
	}
	defer rows.Close()
	published, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the published events: %v", err)
	}
	ids := make(map[string]bool, len(published))
	for _, id := range published {
		ids[id] = true
	}
	return ids
}
