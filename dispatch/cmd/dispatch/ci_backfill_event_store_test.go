package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/dispatch/internal/cievents"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/dispatch/internal/lanerepair"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
)

// fakeEventStore reads the stream only when a test tells it to.
type fakeEventStore struct {
	t   *testing.T
	js  nats.JetStreamContext
	sub *nats.Subscription

	mu   sync.Mutex
	open []*nats.Msg
}

func startFakeEventStore(t *testing.T, js nats.JetStreamContext) *fakeEventStore {
	t.Helper()
	durable := envoybustest.ClickHouseDurableConfig()
	if _, err := js.AddConsumer(lanerepair.AnswersStream, &durable); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", durable.Durable, nats.Bind(lanerepair.AnswersStream, durable.Durable))
	if err != nil {
		t.Fatal(err)
	}
	return &fakeEventStore{t: t, js: js, sub: sub}
}

func (s *fakeEventStore) publish(messages int) {
	for range messages {
		if _, err := s.js.Publish("notifications.github.acme.widgets.pull_request.opened", []byte("{}")); err != nil {
			s.t.Errorf("publish a message for the event store: %v", err)
		}
	}
	s.awaitCounted()
}

// awaitCounted returns once the hub counts each stored message for the event store: it does so a moment
// after it has acknowledged the message, and a reading in that moment is too low.
func (s *fakeEventStore) awaitCounted() {
	s.t.Helper()
	var counted, stored uint64
	var err error
	if !testwait.HeldBeforeGiveUp(s.t, func() bool {
		var stream *nats.StreamInfo
		if stream, err = s.js.StreamInfo(lanerepair.AnswersStream, &nats.StreamInfoRequest{SubjectsFilter: "notifications.github.>"}); err != nil {
			return false
		}
		stored = 0
		for _, messages := range stream.State.Subjects {
			stored += messages
		}
		var reader *nats.ConsumerInfo
		if reader, err = s.sub.ConsumerInfo(); err != nil {
			return false
		}
		counted = reader.Delivered.Consumer + reader.NumPending
		return counted >= stored
	}) {
		s.t.Errorf("the hub counts %d of %d messages for the event store: %v", counted, stored, err)
	}
}

func (s *fakeEventStore) waiting() int {
	s.awaitCounted()
	info, err := s.sub.ConsumerInfo()
	if err != nil {
		s.t.Errorf("read the event store's consumer: %v", err)
		return 0
	}
	return int(info.NumPending)
}

func (s *fakeEventStore) behind() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waiting() + len(s.open)
}

func (s *fakeEventStore) take() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.takeLocked()
}

func (s *fakeEventStore) takeLocked() {
	if waiting := s.waiting(); waiting > 0 {
		fetched, err := s.sub.Fetch(waiting)
		if err != nil || len(fetched) != waiting {
			s.t.Errorf("the event store took %d of %d messages: %v", len(fetched), waiting, err)
		}
		s.open = append(s.open, fetched...)
	}
}

func (s *fakeEventStore) catchUp() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.takeLocked()
	for _, msg := range s.open {
		if err := msg.AckSync(); err != nil {
			s.t.Errorf("acknowledge a message: %v", err)
		}
	}
	s.open = nil
}

type backfillLines struct {
	all  bytes.Buffer
	each func(line string)
}

func (l *backfillLines) Write(line []byte) (int, error) {
	l.all.Write(line)
	l.each(string(line))
	return len(line), nil
}

func (r *backfillRig) runWith(ctx context.Context, each func(line string), args ...string) (int, string) {
	out := &backfillLines{each: each}
	code := runCIBackfill(ctx, args, envGetter(r.env), out, out, r.clock, r.network, r.natsLog)
	return code, out.all.String()
}

func TestOnlyALongRunWaitsForAnEventStoreThatIsBehind(t *testing.T) {
	sha := backfillSHA(1)
	open := func(r *backfillRig) { r.openPR(1, sha) }
	for name, form := range map[string]struct {
		args  []string
		head  func(*backfillRig)
		waits bool
	}{
		"the full run": {nil, open, true},
		"--needed=all": {[]string{"--needed=all"}, func(r *backfillRig) { r.mergedFor(1, sha) }, true},
		"--statuses-only": {[]string{"--statuses-only"}, func(r *backfillRig) {
			open(r)
			r.storeStatus(sha, "lint", "success")
			r.recordGap()
		}, true},
		"--needed":                      {[]string{"--needed"}, func(r *backfillRig) { r.mergedFor(1, sha) }, false},
		"--head":                        {[]string{"--head", backfillRepo + "@" + sha}, open, false},
		"the full run --no-event-store": {[]string{"--no-event-store"}, open, false},
		"--needed=all --no-event-store": {[]string{"--needed=all", "--no-event-store"}, func(r *backfillRig) { r.mergedFor(1, sha) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			rig.openIssues(1)
			form.head(rig)
			head := passedHead(sha, 101)
			head.statuses = []map[string]any{fakeStatus(1, "lint", "success", 0, "ci", 1)}
			rig.github.head(sha, head)
			rig.serve(true)
			events := startFakeEventStore(t, rig.js)
			events.publish(eventStorePausedAt)
			var paused, goesOn int
			var caughtUp time.Time

			code, out := rig.runWith(t.Context(), func(line string) {
				switch {
				case strings.Contains(line, ": paused: "):
					paused++
					if asked := headRequests(rig.github.seen(), sha); len(asked) != 0 {
						t.Errorf("the run paused after the requests %v, want none before the event store has caught up", asked)
					}
					events.catchUp()
					caughtUp = rig.clock.Now()
				case strings.Contains(line, ": goes on: "):
					goesOn++
				}
			}, form.args...)

			asked := headRequests(rig.github.seen(), sha)
			if code != 0 || len(asked) == 0 {
				t.Fatalf("the run exited %d after the requests %v, want 0 and the commit read:\n%s", code, asked, out)
			}
			if !form.waits {
				if paused+goesOn != 0 || events.waiting() < eventStorePausedAt {
					t.Errorf("the run wrote %d lines of a pause while %d messages wait, want none:\n%s", paused+goesOn, events.waiting(), out)
				}
				return
			}
			if paused != 1 || goesOn != 1 {
				t.Errorf("the run wrote %d lines at a pause and %d at going on, want one each:\n%s", paused, goesOn, out)
			}
			if late := asked[0].at.Sub(caughtUp); late > eventStoreReadEvery {
				t.Errorf("the run went on %s after the event store had caught up, want at most %s", late, eventStoreReadEvery)
			}
		})
	}
}

func TestTheLimitsOfThePauseComeFromTheFlags(t *testing.T) {
	head := "--head=" + backfillRepo + "@" + backfillSHA(1)
	for _, test := range []struct {
		args string
		code int
		says string
	}{
		{"", 0, "pauses at 300 messages that the event store has not acknowledged, or when the oldest may be 30s old, and goes on below 150 and 15s\n"},
		{"--pause-at=40 --resume-below=10", 0, "pauses at 40 messages that the event store has not acknowledged, or when the oldest may be 30s old, and goes on below 10 and 15s\n"},
		{"--needed=all --pause-at=600", 0, "pauses at 600 messages that the event store has not acknowledged, or when the oldest may be 30s old, and goes on below 150 and 15s\n"},
		{"--statuses-only --resume-below=10", 0, "and goes on below 10 and 15s\n"},
		{"--pause-at=0", 2, "--resume-below is 150 and --pause-at is 0"},
		{"--resume-below=9", 2, "--resume-below is 9 and --pause-at is 300"},
		{"--pause-at=-1", 2, "-pause-at"},
		{"--pause-at=150", 2, "--resume-below is 150 and --pause-at is 150"},
		{"--resume-below=301", 2, "--resume-below is 301 and --pause-at is 300"},
		{"--no-event-store --pause-at=40", 2, "switches the pause off"},
		{"--needed=all --no-event-store --resume-below=10", 2, "switches the pause off"},
		{"--needed --pause-at=40", 2, "each take no other flag"},
		{head + " --resume-below=10", 2, "each take no other flag"},
		{"--compare --pause-at=40", 2, "each take no other flag"},
	} {
		t.Run(test.args, func(t *testing.T) {
			t.Parallel()
			rig := newBackfillRig(t, backfillStart)
			rig.recordGap()
			rig.serve(true)
			startFakeEventStore(t, rig.js)

			code, out := rig.runWith(t.Context(), func(string) {}, strings.Fields(test.args)...)

			if code != test.code || !strings.Contains(out, test.says) || len(rig.github.seen()) != 0 {
				t.Errorf("the run exited %d after %d requests, want %d, none and %q:\n%s", code, len(rig.github.seen()), test.code, test.says, out)
			}
		})
	}
}

// Beta's answer is on its way while acme finds the event store behind, in the middle of a listing of two
// pages.
func TestAPausedRunAsksForNothingAndPublishesNothing(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.github.installation("beta", 8, 15000)
	acme, beta := backfillSHA(1), backfillSHA(2)
	rig.openPR(1, acme)
	rig.openPRIn("beta/gadgets", 2, beta)
	rig.github.head(acme, twoPagesHead(acme))
	onTheWay := passedHead(beta, 201)
	onTheWay.runs = append(onTheWay.runs, fakeCheckRun(202, 201, beta, "lint", "completed", "success"))
	onTheWay.suites[0]["latest_check_runs_count"] = 2
	rig.github.head(beta, onTheWay)
	events := startFakeEventStore(t, rig.js)
	paused, betaAsked := make(chan struct{}), make(chan struct{})
	betaAsks := sync.OnceFunc(func() { close(betaAsked) })
	var once bool
	rig.github.onRequest = func(request backfillRequest) {
		switch {
		case strings.HasSuffix(request.path, beta+"/check-runs"):
			betaAsks()
			<-paused
		case strings.HasSuffix(request.path, "/check-suites/11/check-runs") && !once:
			once = true
			if _, asked := testwait.Received(t, betaAsked); !asked {
				t.Error("beta never asked for its check runs")
			}
			events.publish(eventStorePausedAt)
		}
	}
	answers := func(owner, name string) int {
		subject := contracts.GithubCIRepairSubject(owner, name)
		info, err := rig.js.StreamInfo(lanerepair.AnswersStream, &nats.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatal(err)
		}
		return int(info.State.Subjects[subject])
	}
	var code int
	var out string
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		first := true
		code, out = rig.runWith(t.Context(), func(line string) {
			switch {
			case !strings.Contains(line, ": paused: "):
			case first:
				first = false
				close(paused)
			default:
				events.catchUp()
			}
		})
	}()

	testwait.Receive(t, "the run to pause", paused)
	requests, published := len(rig.github.seen()), answers("acme", "widgets")
	since := rig.clock.Now()
	testwait.Until(t, "the run to read the event store's state ten more times", func() (string, bool) {
		waited := rig.clock.Now().Sub(since)
		return waited.String(), waited >= 10*eventStoreReadEvery
	})
	if now := len(rig.github.seen()); now != requests {
		t.Errorf("the paused run sent the requests %v, want none", rig.github.seen()[requests:])
	}
	if acmes, betas := answers("acme", "widgets"), answers("beta", "gadgets"); acmes != published || betas != 0 {
		t.Errorf("the paused run published %d answers for acme and %d for beta, want none", acmes-published, betas)
	}
	events.catchUp()
	testwait.Receive(t, "the backfill to end", ended)

	betas, err := cievents.Read(t.Context(), rig.db.Pool, "beta/gadgets", beta)
	if code != 0 || err != nil || !rig.whole(acme) || !betas.Known || !betas.Whole() {
		t.Errorf("the run exited %d and left the commits whole %t and %t (%v), want 0 and true for both:\n%s", code, rig.whole(acme), betas.Whole(), err, out)
	}
}

// twoPagesHead is a commit whose suite was started again and lists its newest runs in two pages.
func twoPagesHead(sha string) *fakeHead {
	head := startedAgainHead(sha)
	const runs = 101
	for id := int64(1000); id < 1000+runs-1; id++ {
		run := fakeCheckRun(id, 11, sha, fmt.Sprintf("build-%d", id), "completed", "success")
		head.runs = append(head.runs, run)
		head.newestRuns[11] = append(head.newestRuns[11], run)
	}
	head.suites[0]["latest_check_runs_count"] = runs
	return head
}

// GitHub takes a token for an hour, and a run can wait that long between two pages of one list. Another
// process of the App can record a hold of the installation in that time.
func TestThePageAfterALongWaitIsAskedForWithANewToken(t *testing.T) {
	for name, test := range map[string]struct {
		held        bool
		code, pages int
	}{
		"an installation that may ask": {code: 0, pages: 2},
		"an installation that is held": {held: true, code: 1, pages: 1},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.activatedElevenMinutesAgo()
			rig.startIntake()
			acme := rig.github.installation("acme", 7, 15000)
			acme.tokensExpireAtOnce = true
			sha := backfillSHA(1)
			rig.openPR(1, sha)
			rig.github.head(sha, twoPagesHead(sha))
			pages := 0
			rig.github.onRequest = func(request backfillRequest) {
				if !strings.HasSuffix(request.path, "/check-suites/11/check-runs") {
					return
				}
				if pages++; pages > 1 {
					return
				}
				rig.github.expireTokens("acme")
				if test.held {
					if _, err := ratelimit.New(rig.db.Pool).Record(t.Context(), githubapp.InstallationScope(7), time.Hour, githubrate.CausePrimaryLimit); err != nil {
						t.Errorf("record a hold of the installation: %v", err)
					}
				}
			}

			code, out := rig.run()

			if whole := rig.whole(sha); code != test.code || pages != test.pages || whole == test.held {
				t.Errorf("the run exited %d after %d pages and left the commit whole %t, want %d, %d and %t:\n%s", code, pages, whole, test.code, test.pages, !test.held, out)
			}
		})
	}
}

func TestALongRunPausesForAnOldBatch(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	for n := 1; n <= 10; n++ {
		rig.openPR(n, backfillSHA(n))
	}
	events := startFakeEventStore(t, rig.js)
	var stuck time.Time
	rig.github.onRequest = func(request backfillRequest) {
		if stuck.IsZero() && request.n > 0 {
			stuck = rig.clock.Now()
			events.publish(200)
			events.take()
		}
	}
	var pauses []time.Duration

	code, out := rig.runWith(t.Context(), func(line string) {
		if strings.Contains(line, ": paused: ") {
			pauses = append(pauses, rig.clock.Now().Sub(stuck))
			if behind := events.behind(); behind >= eventStorePausedAt {
				t.Errorf("the run paused at %d messages, want a pause for the age alone", behind)
			}
			events.catchUp()
		}
	})

	if code != 0 || len(pauses) != 1 || pauses[0] > eventStorePausedAtAge || pauses[0] < eventStoreGoesOnBefore {
		t.Errorf("the run exited %d and paused at %v after the batch, want 0 and one pause within %s:\n%s", code, pauses, eventStorePausedAtAge, out)
	}
}

func TestAStopEndsAPausedRun(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))
	startFakeEventStore(t, rig.js).publish(eventStorePausedAt)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	code, out := rig.runWith(ctx, func(line string) {
		if strings.Contains(line, ": paused: ") {
			stop()
		}
	})

	if sent := headRequests(rig.github.seen(), backfillSHA(1)); code != 1 || len(sent) != 0 || strings.Count(out, ": paused: ") != 1 {
		t.Errorf("the stopped run exited %d after the requests %v, want 1, none and one line of a pause:\n%s", code, sent, out)
	}
}

var usualLimits = eventStoreLimits{pausedAt: eventStorePausedAt, goesOnUnder: eventStoreGoesOnUnder}

func pausingRun(t *testing.T, state func() (bus.CIConsumerState, error)) (run *ciBackfillRun, out *bytes.Buffer, clk *clocktest.Fake) {
	out, clk = &bytes.Buffer{}, clocktest.New(backfillStart)
	clk.MoveAtEachArm(t)
	return &ciBackfillRun{pace: &backfillPace{clock: clk}, out: out, err: out, gate: eventStoreGate{limits: usualLimits}, lane: backfillLane{
		stream: func(context.Context) (bus.NotificationStreamState, error) {
			return bus.NotificationStreamState{Epoch: 1, LastSeq: 1000, FromLeader: true}, nil
		},
		eventStore: func(context.Context) (bus.CIConsumerState, error) { return state() },
	}}, out, clk
}

func TestTheExactBoundsOfThePause(t *testing.T) {
	const second = time.Second
	for _, test := range []struct {
		running  bool
		messages uint64
		more     uint64
		age      time.Duration
		unaged   bool
		want     bool
	}{
		{running: true, messages: 299, age: 30*second - 1, want: true},
		{running: true, messages: 300},
		{running: true, messages: 298, more: 1, want: true},
		{running: true, messages: 299, more: 1},
		{running: true, messages: 200, age: 30 * second},
		{running: true, messages: 1, unaged: true},
		{messages: 150},
		{messages: 149, more: 1},
		{messages: 149, age: 15*second - 1, want: true},
		{messages: 90, age: 3 * second, want: true},
		{messages: 1, age: 15 * second},
		{messages: 1, unaged: true},
	} {
		lag := eventStoreLag{messages: test.messages, since: backfillStart.Add(-test.age)}
		if test.unaged {
			lag.since = time.Time{}
		}
		if got := lag.allows(usualLimits, test.running, test.more, backfillStart); got != test.want {
			t.Errorf("a run that runs %t, finds %q and has %d more messages runs %t, want %t", test.running, lag.at(backfillStart), test.more, got, test.want)
		}
	}
	least := eventStoreLimits{pausedAt: eventStoreGoesOnUnderAtLeast + 1, goesOnUnder: eventStoreGoesOnUnderAtLeast}
	if given := (eventStoreLag{messages: 8, since: backfillStart}); !given.allows(least, false, 1, backfillStart) {
		t.Error("with the least limits and eight messages given up, a paused run never publishes its next message")
	}
}

func TestAStateThatCannotBeReadPausesTheRunAndEndsItAfterTenMinutes(t *testing.T) {
	for name, test := range map[string]struct {
		state    bus.CIConsumerState
		err      error
		took     time.Duration
		follower bool
		want     string
	}{
		"no answer":                     {err: errors.New("no answer"), want: "cannot be read: no answer"},
		"no consumer":                   {want: "--no-event-store"},
		"an answer after a second":      {state: bus.CIConsumerState{Exists: true}, took: time.Second, want: "the reading took 1s"},
		"an answer after half a minute": {state: bus.CIConsumerState{Exists: true}, took: 29999 * time.Millisecond, want: "the reading took 29.999s"},
		"an answer of a follower":       {state: bus.CIConsumerState{Exists: true}, follower: true, want: "does not lead it"},
	} {
		t.Run(name, func(t *testing.T) {
			failures, waiting, failing := 3, uint64(200), false
			run, out, clk := pausingRun(t, func() (bus.CIConsumerState, error) {
				if failing {
					return test.state, test.err
				}
				defer func() { waiting = 0 }()
				return bus.CIConsumerState{Exists: true, NumPending: waiting}, nil
			})
			run.lane.stream = func(context.Context) (bus.NotificationStreamState, error) {
				if failing = failures > 0; failing {
					failures--
					clk.Advance(test.took)
				}
				return bus.NotificationStreamState{Epoch: 1, LastSeq: 1000, FromLeader: !failing || !test.follower}, nil
			}
			inst := &backfillInstallation{owner: "acme"}

			paused, err := run.streamRoom(t.Context(), inst)

			if lines := strings.Count(out.String(), "\n"); err != nil || !paused || lines != 3 || !strings.Contains(out.String(), test.want) ||
				!strings.Contains(out.String(), "not acknowledged 200 messages") {
				t.Errorf("after three failures and a reading of 200 messages the run paused %t (%v) and wrote %d lines, want true, one line with %q, one with the messages and one at going on:\n%s",
					paused, err, lines, test.want, out)
			}

			failures = 1 << 20
			if err := clk.Sleep(t.Context(), eventStoreReadEvery); err != nil {
				t.Fatal(err)
			}
			before := clk.Now()
			_, err = run.streamRoom(t.Context(), inst)
			waited := clk.Now().Sub(before)
			if err == nil || inst.stopped() == nil || waited < eventStoreUnreadAtMost || waited > eventStoreUnreadAtMost+eventStoreReadEvery+test.took {
				t.Errorf("a state that stays unread ended the installation after %s with %v, want after %s:\n%s", waited, err, eventStoreUnreadAtMost, out)
			}
		})
	}
}

type notedClock struct {
	clock.Clock
	read chan struct{}
}

func (c notedClock) Now() time.Time {
	now := c.Clock.Now()
	select {
	case c.read <- struct{}{}:
	default:
	}
	return now
}

// The window of --hours can have closed in that time.
func TestARequestThatWaitedForAnotherInstallationsPauseAsksTheWindowAgain(t *testing.T) {
	run, _, clk := pausingRun(t, func() (bus.CIConsumerState, error) { return bus.CIConsumerState{Exists: true}, nil })
	read := make(chan struct{}, 1)
	run.pace.clock = notedClock{clk, read}
	run.gate.mu.Lock()
	var waited bool
	var err error
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		waited, err = run.streamRoom(t.Context(), &backfillInstallation{owner: "beta"})
	}()
	testwait.Receive(t, "the request to ask for room", read)
	clk.Advance(time.Hour)
	run.gate.mu.Unlock()
	testwait.Receive(t, "the request to have room", ended)

	if err != nil || !waited {
		t.Errorf("a request that waited an hour for the gate has room, and says that it waited %t (%v), want true", waited, err)
	}
}

func TestAFormThatDoesNotPauseAsksASlowStreamOnce(t *testing.T) {
	run, out, clk := pausingRun(t, func() (bus.CIConsumerState, error) {
		return bus.CIConsumerState{}, errors.New("the form asked for the event store's state")
	})
	run.noEventStore = true
	reads := 0
	run.lane.stream = func(context.Context) (bus.NotificationStreamState, error) {
		reads++
		clk.Advance(eventStoreReadEvery)
		if !run.gate.mu.TryLock() {
			t.Error("the other installations wait while this one reads the stream")
			return bus.NotificationStreamState{}, nil
		}
		run.gate.mu.Unlock()
		return bus.NotificationStreamState{}, nil
	}

	waited, err := run.streamRoom(t.Context(), &backfillInstallation{owner: "acme"})

	if err != nil || waited || reads != 1 || out.Len() != 0 {
		t.Errorf("the request has room after %d reads of a second and says that it waited %t (%v), want one, false and no line:\n%s", reads, waited, err, out)
	}
}

// pausedHub is a run's gate and publisher on a hub of its own. At each pause it lets the run read the
// state ten more times before the event store catches up, and keeps the most messages that the event store
// had not acknowledged then, and the most that came in after the decision.
type pausedHub struct {
	t      *testing.T
	js     nats.JetStreamContext
	clock  *clocktest.Fake
	run    *ciBackfillRun
	events *fakeEventStore

	decided              chan uint64
	pauses, behind, late int
}

func startPausedHub(t *testing.T, options ...envoybustest.ConnectOption) *pausedHub {
	t.Helper()
	js, url, _ := startBackfillHub(t)
	options = append(options, envoybustest.WithName("backfill"), envoybustest.WithLogger(envoybustest.Logger(t)))
	client, err := envoybustest.Connect([]string{url}, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	h := &pausedHub{t: t, js: js, clock: clocktest.New(backfillStart), events: startFakeEventStore(t, js), decided: make(chan uint64)}
	h.clock.MoveAtEachArm(t)
	h.run = &ciBackfillRun{pace: &backfillPace{clock: h.clock}, out: h, err: h, gate: eventStoreGate{limits: usualLimits}, lane: newBackfillLane(client)}
	read := h.run.lane.eventStore
	h.run.lane.eventStore = func(ctx context.Context) (bus.CIConsumerState, error) {
		h.events.awaitCounted()
		return read(ctx)
	}
	return h
}

func (h *pausedHub) Write(line []byte) (int, error) {
	if bytes.Contains(line, []byte(": paused: ")) {
		h.decided <- h.lastSeq()
	}
	return len(line), nil
}

func (h *pausedHub) lastSeq() uint64 {
	info, err := h.js.StreamInfo(lanerepair.AnswersStream)
	if err != nil {
		h.t.Errorf("read the stream: %v", err)
		return 0
	}
	return info.State.LastSeq
}

func (h *pausedHub) follow(publish func(context.Context)) {
	h.t.Helper()
	ctx, ended := testwait.Context(h.t), make(chan struct{})
	go func() {
		defer close(ended)
		publish(ctx)
	}()
	for {
		select {
		case <-ended:
			return
		case decided := <-h.decided:
			since := h.clock.Now()
			h.pauses++
			h.behind = max(h.behind, h.events.behind())
			testwait.Until(h.t, "the run to read the event store's state ten more times", func() (string, bool) {
				waited := h.clock.Now().Sub(since)
				return waited.String(), waited >= 10*eventStoreReadEvery
			})
			h.late = max(h.late, int(h.lastSeq()-decided))
			h.events.catchUp()
		}
	}
}

func (h *pausedHub) aroundEachAttempt(around func(subject string, room backfillRoom) backfillRoom) {
	publish := h.run.lane.publish
	h.run.lane.publish = func(ctx context.Context, room backfillRoom, subject string, r lanerepair.Read, f lanerepair.Fields) (uint64, []string, error) {
		return publish(ctx, around(subject, room), subject, r, f)
	}
}

func (h *pausedHub) limit(change func(*nats.StreamConfig)) {
	info, err := h.js.StreamInfo(lanerepair.AnswersStream)
	if err == nil {
		change(&info.Config)
		_, err = h.js.UpdateStream(&info.Config)
	}
	if err != nil {
		h.t.Errorf("change the stream's configuration: %v", err)
	}
}

func (h *pausedHub) publish(ctx context.Context, inst *backfillInstallation, answers int) error {
	repo, sha := inst.owner+"/widgets", backfillSHA(1)
	read := lanerepair.Read{Object: lanerepair.Object{Kind: lanerepair.SuiteRuns, Repo: repo, HeadSHA: sha, ID: 11}, Boundary: 1, BoundaryEpoch: 1, ReadAt: backfillStart}
	for id := int64(1); id <= int64(answers); id++ {
		body, err := json.Marshal(fakeCheckRun(id, 11, sha, fmt.Sprintf("build-%d", id), "completed", "success"))
		if err != nil {
			return err
		}
		read.Answers = append(read.Answers, lanerepair.Answer{Kind: contracts.GithubCheckRun, ID: id, Status: http.StatusOK, Body: body})
	}
	_, ids, err := h.run.publish(ctx, inst, contracts.GithubCIRepairSubject(inst.owner, "widgets"), read)
	if err == nil && len(ids) != answers {
		err = fmt.Errorf("published %d of %d answers", len(ids), answers)
	}
	return err
}

func (h *pausedHub) publishAll(ctx context.Context, owner string, answers int) {
	if err := h.publish(ctx, &backfillInstallation{owner: owner}, answers); err != nil {
		h.t.Errorf("publish %s's answers: %v", owner, err)
	}
}

func TestNoAnswerFollowsTheDecisionToPause(t *testing.T) {
	for name, test := range map[string]struct {
		lists  map[string]int
		limits eventStoreLimits
	}{
		"five installations that ask for the last places at once": {map[string]int{"acme": 100, "beta": 100, "gamma": 100, "delta": 100, "omega": 100}, usualLimits},
		"a list of 3,000 that is read whole":                      {map[string]int{"acme": 3000}, usualLimits},
		"a list of 200 with the smallest --resume-below":          {map[string]int{"acme": 200}, eventStoreLimits{pausedAt: 40, goesOnUnder: eventStoreGoesOnUnderAtLeast}},
	} {
		t.Run(name, func(t *testing.T) {
			hub := startPausedHub(t)
			hub.run.gate.limits = test.limits
			want, pausedAt := 0, int(test.limits.pausedAt)
			hub.follow(func(ctx context.Context) {
				var publishers sync.WaitGroup
				for owner, answers := range test.lists {
					want += answers
					publishers.Go(func() { hub.publishAll(ctx, owner, answers) })
				}
				publishers.Wait()
			})

			t.Logf("%d pauses, at most %d messages behind, at most %d after a decision", hub.pauses, hub.behind, hub.late)
			if hub.late != 0 {
				t.Errorf("%d messages came in after a decision to pause, want none", hub.late)
			}
			if hub.pauses < want/pausedAt || hub.behind != pausedAt-1 {
				t.Errorf("the run paused %d times with at most %d messages behind, want at least %d pauses and %d messages",
					hub.pauses, hub.behind, want/pausedAt, pausedAt-1)
			}
			if stored := int(hub.lastSeq()); stored != want {
				t.Errorf("the stream holds %d messages, want each of the %d answers once", stored, want)
			}
		})
	}
}

func TestAFailedPublishIsRepeatedOnlyOnceThePausedRunGoesOn(t *testing.T) {
	const answers = 3
	hub := startPausedHub(t)
	hub.events.publish(1)
	hub.events.catchUp()
	var before nats.StreamConfig
	hub.limit(func(c *nats.StreamConfig) {
		before = *c
		c.Discard, c.MaxMsgs = nats.DiscardNew, 1
	})
	attempts := 0
	hub.aroundEachAttempt(func(_ string, room backfillRoom) backfillRoom {
		return func(ctx context.Context) (func(error), error) {
			if attempts++; attempts == 2 {
				hub.limit(func(c *nats.StreamConfig) { *c = before })
				hub.events.publish(eventStorePausedAt)
			}
			return room(ctx)
		}
	})
	hub.follow(func(ctx context.Context) { hub.publishAll(ctx, "acme", answers) })

	stored := hub.lastSeq()
	if want := uint64(1 + eventStorePausedAt + answers); attempts != answers+1 || hub.pauses != 1 || hub.late != 0 || stored != want {
		t.Errorf("after %d attempts and %d pauses the stream holds %d messages, %d of them from a pause, want %d attempts, 1 pause, %d messages and none",
			attempts, hub.pauses, stored, hub.late, answers+1, want)
	}
	hub.follow(func(ctx context.Context) { hub.publishAll(ctx, "acme", answers) })
	if again := hub.lastSeq(); again != stored {
		t.Errorf("the same answers published again added %d messages, want none", again-stored)
	}
}

// lostAcknowledgements ends the wait for an acknowledgement after a fifth of the time while the stream
// gives none, and lets a slow machine take as long as the test may for each other one.
type lostAcknowledgements struct {
	clock.Clock
	lost atomic.Bool
}

func (c *lostAcknowledgements) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	if c.lost.Load() {
		return context.WithTimeout(ctx, bound/5)
	}
	return c.Clock.WithTimeout(ctx, bound)
}

// The stream stores acme's answer at its first attempt and acknowledges none of the lost ones.
func TestNoAnswerGoesOutWhileAnotherIsUnacknowledged(t *testing.T) {
	const betas = 5
	for name, test := range map[string]struct {
		lost int
		ends bool
	}{
		"the first acknowledgement is lost": {lost: 1},
		"every acknowledgement is lost":     {lost: 4, ends: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acknowledgements := &lostAcknowledgements{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())}
			hub := startPausedHub(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
			hub.limit(func(c *nats.StreamConfig) { c.NoAck = true })
			acknowledgements.lost.Store(true)
			acme, sent := &backfillInstallation{owner: "acme"}, make(chan struct{})
			attempts, stored := 0, uint64(0)
			var first time.Time
			var open time.Duration
			hub.aroundEachAttempt(func(subject string, room backfillRoom) backfillRoom {
				if subject != contracts.GithubCIRepairSubject("acme", "widgets") {
					return room
				}
				return func(ctx context.Context) (func(error), error) {
					ended, err := room(ctx)
					if attempts++; attempts == 1 {
						first = time.Now()
						close(sent)
					}
					return func(err error) {
						open, stored = time.Since(first), max(stored, hub.lastSeq())
						if attempts == test.lost {
							hub.limit(func(c *nats.StreamConfig) { c.NoAck = false })
							acknowledgements.lost.Store(false)
						}
						ended(err)
					}, err
				}
			})
			var err error
			hub.follow(func(ctx context.Context) {
				var others sync.WaitGroup
				others.Go(func() {
					<-sent
					hub.publishAll(ctx, "beta", betas)
				})
				err = hub.publish(ctx, acme, 1)
				others.Wait()
			})

			t.Logf("%d attempts, at most %d messages stored before the answer was settled, which took %s", attempts, stored, open.Round(time.Millisecond))
			if stored != 1 {
				t.Errorf("the stream held %d messages while acme's answer had no acknowledgement, want that one alone", stored)
			}
			if ended := acme.stopped() != nil; ended != test.ends || (err != nil) != test.ends {
				t.Errorf("after %d lost acknowledgements acme's installation ended %t (%v), want %t", test.lost, ended, err, test.ends)
			}
			if want := min(test.lost+1, 4); attempts != want || hub.lastSeq() != 1+betas {
				t.Errorf("after %d attempts the stream holds %d messages, want %d attempts and each of the %d answers once", attempts, hub.lastSeq(), want, 1+betas)
			}
		})
	}
}

func TestAnAnswerGivenUpCountsUntilTheRunEnds(t *testing.T) {
	readings, waiting := 0, uint64(0)
	run, out, _ := pausingRun(t, func() (bus.CIConsumerState, error) {
		if readings++; readings == 3 {
			waiting = 0
		}
		return bus.CIConsumerState{Exists: true, NumPending: waiting}, nil
	})
	attempt := func(owner string, err error) {
		t.Helper()
		turn := &eventStoreTurn{run: run, inst: &backfillInstallation{owner: owner}}
		ended, roomErr := turn.room(t.Context())
		if roomErr != nil {
			t.Fatal(roomErr)
		}
		ended(err)
		turn.end(err)
	}
	attempt("acme", errors.New("no acknowledgement"))
	waiting = eventStorePausedAt - 2

	attempt("beta", nil)

	if readings != 3 || strings.Count(out.String(), ": paused: ") != 1 {
		t.Errorf("with %d messages and one given up the next answer went out after %d readings, want a pause and the third:\n%s", eventStorePausedAt-2, readings, out)
	}
}

func TestTheAgeOfTheOldestMessageIsNeverTooLow(t *testing.T) {
	type state struct {
		at             int
		epoch, reader  int64
		lastSeq, floor uint64
		open           int
	}
	const unknown = -1
	for name, test := range map[string]struct {
		states []state
		want   int
	}{
		"a first reading bounds nothing":                       {[]state{{0, 1, 1, 100, 90, 5}}, unknown},
		"the floor has passed the first reading":               {[]state{{0, 1, 1, 100, 90, 5}, {3, 1, 1, 120, 100, 5}}, 3},
		"the newest reading that the floor has passed counts":  {[]state{{0, 1, 1, 100, 90, 5}, {3, 1, 1, 120, 100, 5}, {5, 1, 1, 130, 125, 5}}, 2},
		"a floor that stands still":                            {[]state{{0, 1, 1, 100, 90, 5}, {3, 1, 1, 120, 100, 5}, {40, 1, 1, 130, 100, 5}}, 40},
		"nothing to take":                                      {[]state{{0, 1, 1, 100, 90, 0}}, 0},
		"a message after a reading that found nothing to take": {[]state{{0, 1, 1, 100, 90, 0}, {4, 1, 1, 120, 90, 1}}, 4},
		"a new stream":                                         {[]state{{0, 1, 1, 100, 90, 0}, {4, 2, 1, 120, 90, 1}}, unknown},
		"a new reader":                                         {[]state{{0, 1, 1, 100, 90, 0}, {4, 1, 2, 120, 90, 1}}, unknown},
		"a last message before the one of the reading before":  {[]state{{0, 1, 1, 100, 90, 0}, {4, 1, 1, 99, 90, 1}}, unknown},
		"a floor below the one of the reading before":          {[]state{{0, 1, 1, 100, 90, 0}, {4, 1, 1, 120, 89, 1}}, unknown},
	} {
		t.Run(name, func(t *testing.T) {
			var readings eventStoreReadings
			var lag eventStoreLag
			for _, s := range test.states {
				at := backfillStart.Add(time.Duration(s.at) * time.Second)
				lag = readings.add(at, bus.NotificationStreamState{Epoch: s.epoch, LastSeq: s.lastSeq},
					bus.CIConsumerState{Exists: true, Created: s.reader, AckFloorStreamSeq: s.floor, NumAckPending: s.open})
			}
			now := backfillStart.Add(time.Duration(test.states[len(test.states)-1].at) * time.Second)
			if got := lag.since.IsZero(); got != (test.want == unknown) || !got && now.Sub(lag.since) != time.Duration(test.want)*time.Second {
				t.Errorf("the readings answer %q, want %d seconds (%d is an unknown age)", lag.at(now), test.want, unknown)
			}
		})
	}
}
