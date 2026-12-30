package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const passedHolder = "ses_passed_holder"

type passedLane struct {
	harness listenerDeliveryHarness
	cfg     listenerDeliveryHandlerConfig
	lane    keptLane

	mu       sync.Mutex
	refused  map[string]bool
	silent   bool
	asked    []string
	answered func(key string)
	forwards []string
	ended    []string
}

func newPassedLane(t *testing.T, role string) *passedLane {
	t.Helper()
	harness := newListenerDeliveryHarness(t)
	claimRoleWith(t, harness, passedHolder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true,
		Receiving: &session.ReceivingCredential{Credential: listenerwire.SessionCredential{Person: "holder@example.com", Projects: []string{"INFRA"}, Broker: true}}})
	p := &passedLane{harness: harness, lane: keptLane{role: role}, refused: make(map[string]bool)}
	service := setupPublishTestClientOn(t, testnats.URL(t))
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.asked = append(p.asked, request.Item.DedupeKey)
		if p.answered != nil {
			p.answered(request.Item.DedupeKey)
		}
		if p.silent {
			return bus.DispatchSessionAccessAnswer{}, errors.New("no answer")
		}
		return bus.DispatchSessionAccessAnswer{Allowed: !p.refused[request.Item.DedupeKey]}, nil
	})
	if err != nil {
		t.Fatalf("serve the recipient answers: %v", err)
	}
	t.Cleanup(stop)
	if err := service.Connection().Flush(); err != nil {
		t.Fatalf("flush the recipient answers' subscription: %v", err)
	}
	p.cfg = harness.config
	p.cfg.sessionAccess = bus.NewDispatchSessionAccess(p.cfg.client)
	p.cfg.privacy = listenerPrivacyAnswer(t, p.cfg.client, bus.PrivacyAnswerRestricted)
	pollPrivacyAnswer(t, p.cfg.privacy)
	p.cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.forwards = append(p.forwards, strings.TrimPrefix(item.DedupeKey, roleForwardDedupePrefix))
		return nil
	})
	p.cfg.publishExpiryNotice = func(_ context.Context, notice bus.KeptCopyExpiry) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.ended = append(p.ended, notice.DedupeKey)
		return nil
	}
	return p
}

func (p *passedLane) keep(t *testing.T, source, key string) keptRoleCopy {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+p.lane.role, key)
	item.Source, item.SourceEventID = source, key
	kept, err := keepRoleMessage(p.cfg, p.lane.role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep %s: %v", key, err)
	}
	return kept
}

func (p *passedLane) answers(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

func (p *passedLane) refuse(keys ...string) {
	p.answers(func() {
		clear(p.refused)
		for _, key := range keys {
			p.refused[key] = true
		}
	})
}

func (p *passedLane) questions() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

func (p *passedLane) drain(t *testing.T, now func() time.Time) bus.KeptRoleCursor {
	t.Helper()
	p.mu.Lock()
	p.asked, p.forwards, p.ended = nil, nil, nil
	p.mu.Unlock()
	if err := drainKeptRole(testwait.Context(t), p.cfg, p.lane.role, now); err != nil {
		t.Fatalf("drain the lane: %v", err)
	}
	return p.cursor(t)
}

func (p *passedLane) cursor(t *testing.T) bus.KeptRoleCursor {
	t.Helper()
	stored, err := p.harness.client.ReadKeptRoleCursor(testwait.Context(t), p.lane.role)
	if err != nil {
		t.Fatalf("read the lane's cursor: %v", err)
	}
	return stored.Cursor
}

func (p *passedLane) require(t *testing.T, what string, cursor, want bus.KeptRoleCursor, forwards ...string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !cursor.Equal(want) || !slices.Equal(p.forwards, forwards) {
		t.Fatalf("%s: the cursor is %+v and the holder was handed %v; want %+v and %v", what, cursor, p.forwards, want, forwards)
	}
}

func passedCopies(copies ...keptRoleCopy) []bus.PassedKeptCopy {
	passed := make([]bus.PassedKeptCopy, len(copies))
	for i, kept := range copies {
		passed[i].Sequence = kept.sequence
	}
	return passed
}

func TestALaneGoesOnPastACopyThatItsHolderCannotBeGiven(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "passed-refused")
	refused, allowed := p.keep(t, "dispatch", "refused"), p.keep(t, "dispatch", "allowed")
	p.refuse("refused")

	p.require(t, "one copy refused", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: allowed.sequence, Passed: passedCopies(refused)}, "allowed")
	if again := p.keep(t, "dispatch", "refused"); !again.repeat || again.sequence != refused.sequence {
		t.Fatalf("the passed copy's message stored again is %+v, want the copy at %d", again, refused.sequence)
	}
	p.require(t, "still refused", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: allowed.sequence, Passed: passedCopies(refused)})

	p.refuse()
	p.cfg.roleKeepDrains = newRoleKeepGuards()
	p.require(t, "no longer refused, on another listener", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: allowed.sequence}, "refused")
	p.require(t, "nothing left", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: allowed.sequence})
}

func TestASilentDispatchHoldsBackOnlyTheCopiesThatNeedItsAnswer(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "passed-silent")
	first, _, second, last := p.keep(t, "dispatch", "first"), p.keep(t, "agent", "from an agent"), p.keep(t, "dispatch", "second"), p.keep(t, "agent", "from another")
	p.answers(func() { p.silent = true })

	p.require(t, "no answer", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: last.sequence, Passed: passedCopies(first, second)}, "from an agent", "from another")
	if asked := p.questions(); !slices.Equal(asked, []string{"first"}) {
		t.Fatalf("the walk asked about %v, want one question and none after the missing answer", asked)
	}
	p.answers(func() { p.silent = false })
	p.require(t, "answers again", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: last.sequence}, "first", "second")
}

func TestAPassedCopyThatIsItsLanesLastEndsAtItsHour(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, role, holder string }{
		{"under its holder", "passed-expires", passedHolder},
		{"with no holder", "passed-expires-unheld", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := newPassedLane(t, row.role)
			passed := p.keep(t, "dispatch", "passed")
			p.refuse("passed")
			want := bus.KeptRoleCursor{Kept: passed.sequence, Passed: passedCopies(passed)}
			p.require(t, "refused", p.drain(t, time.Now), want)

			walk := func(now func() time.Time) roleKeepDrainResult {
				t.Helper()
				head, err := readKeptLaneHead(testwait.Context(t), p.harness.client, p.lane)
				if err != nil || !head.left {
					t.Fatalf("the lane's head is %+v, %v; want its passed copy left", head, err)
				}
				result, err := walkKeptRole(testwait.Context(t), p.cfg, p.lane, row.holder, liveRoleActEntry, head, now, reportsInline)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			if result := walk(time.Now); result.end != roleKeepCopyWaits || !slices.Equal(result.passed, []uint64{passed.sequence}) {
				t.Fatalf("inside its hour the walk ended %+v, want the copy still listed", result)
			}
			if result := walk(func() time.Time { return time.Now().Add(listenerRoleKeepWindow + time.Minute) }); result.end != roleKeepLaneDrained || result.ended != 1 {
				t.Fatalf("past its hour the walk ended %+v, want one ended copy and nothing left", result)
			}
			if !slices.Equal(p.ended, []string{"passed"}) {
				t.Fatalf("the notices name %v, want one for the passed copy", p.ended)
			}
			if head, err := readKeptLaneHead(testwait.Context(t), p.harness.client, p.lane); err != nil || head.left || !head.cursor.Settled(passed.sequence) {
				t.Fatalf("the lane's head is %+v, %v; want nothing left", head, err)
			}
		})
	}
}

func TestAFullListOfPassedCopiesStopsItsLaneUntilOneIsSettled(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "passed-full")
	copies, keys := make([]keptRoleCopy, roleKeepPassedMax+1), make([]string, roleKeepPassedMax+1)
	for i := range copies {
		keys[i] = fmt.Sprintf("refused-%03d", i)
		copies[i] = p.keep(t, "dispatch", keys[i])
	}
	last := p.keep(t, "agent", "after them")
	p.refuse(keys...)

	p.require(t, "every place taken", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: copies[roleKeepPassedMax-1].sequence, Passed: passedCopies(copies[:roleKeepPassedMax]...)})
	if full := linesIn(p.harness.logs.String(), "listener kept role drain stopped at a copy its holder cannot be given: the lane's list of passed copies is full",
		map[string]any{"level": "WARN", "role": p.lane.role, "sequence": float64(copies[roleKeepPassedMax].sequence)}); len(full) == 0 {
		t.Fatalf("no line names the copy at %d that found the list full:\n%s", copies[roleKeepPassedMax].sequence, p.harness.logs.String())
	}
	p.refuse(keys[1:]...)
	p.require(t, "one place free", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: last.sequence, Passed: passedCopies(copies[1:]...)}, keys[0], "after them")
}

func TestSlowAnswersAboutPassedCopiesLeaveTheLaneItsTurn(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "passed-slow")
	keys := []string{"passed-1", "passed-2", "passed-3", "passed-4", "passed-5"}
	for _, key := range keys {
		p.keep(t, "dispatch", key)
	}
	p.refuse(keys...)
	p.drain(t, time.Now)
	p.keep(t, "dispatch", "allowed")
	held := p.harness.clock
	p.answers(func() {
		p.answered = func(key string) {
			if slices.Contains(keys, key) {
				held.Advance(roleKeepPassedWindow/3 + time.Second)
			}
		}
	})
	p.drain(t, time.Now)
	want := []string{"passed-1", "passed-2", "passed-3", "allowed", "allowed", "passed-4", "passed-5"}
	if asked := p.questions(); !slices.Equal(asked, want) || !slices.Equal(p.forwards, []string{"allowed"}) {
		t.Fatalf("the hand-over asked about %v and handed over %v, want %v with the lane's own copy before the last passed ones", asked, p.forwards, want)
	}
}

func TestAPassedCopyHoldsTheSweepAndWakesItsRole(t *testing.T) {
	t.Parallel()
	const role = "passed-sweep"
	for _, row := range []struct {
		name   string
		passed bool
	}{
		{"its first copy is passed", true},
		{"both copies are settled (control)", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			lane := keptLane{role: role}
			var walked []walkedKeptCopy
			var copies []keptRoleCopy
			for _, key := range []string{"first", "second"} {
				kept, err := keepRoleMessage(harness.config, role, listenerCopy(role, "ses_passed_sender", key), bus.Keep{})
				if err != nil {
					t.Fatal(err)
				}
				copies = append(copies, kept)
				walked = append(walked, walkedKeptCopy{KeptPosition: bus.KeptPosition{Sequence: kept.sequence, Stored: time.Now()}, window: roleKeepWindow})
			}
			cursor := bus.KeptRoleCursor{Kept: copies[1].sequence}
			var left []uint64
			if row.passed {
				cursor.Passed, left = passedCopies(copies[0]), []uint64{copies[0].sequence}
			}
			writeCursor(t, harness.client, role, cursor, 0)

			var hold keptSweepHold
			if got := laneHasCopiesLeft(testwait.Context(t), harness.config, lane, walked, &hold); got != row.passed {
				t.Fatalf("the sweep finds copies left: %t, want %t", got, row.passed)
			}
			var held []uint64
			for _, heldLane := range hold.lanes {
				for _, kept := range heldLane.copies {
					held = append(held, kept.Sequence)
				}
			}
			if !slices.Equal(held, left) {
				t.Fatalf("the sweep holds its next walk for the copies at %v, want %v", held, left)
			}
			outcomes, err := handOverKeptLanes(testwait.Context(t), harness.config, []keptLane{lane}, time.Now, heldKeptRoleGuard(t, harness.config.roleKeepDrains, role))
			if err != nil || len(outcomes) != 1 || !slices.Equal(outcomes[0].handover.passed, left) || row.passed && outcomes[0].handover.resolved != roles.Unclaimed {
				t.Fatalf("the hand-over with no holder ended %+v, %v; want the copies at %v still listed", outcomes, err, left)
			}
			wait := keptLaneWait{lane: lane, from: outcomes[0].handover.waiting, passed: outcomes[0].handover.passed}
			if wakes, err := wait.wakes(testwait.Context(t), harness.config, time.Now()); err != nil || wakes != row.passed {
				t.Fatalf("the lane wakes its role: %t, %v; want %t", wakes, err, row.passed)
			}
			if wakes, err := wait.wakes(testwait.Context(t), harness.config, time.Now().Add(roleKeepWindow)); err != nil || wakes {
				t.Fatalf("a passed copy at the end of its hour wakes its role: %t, %v", wakes, err)
			}
		})
	}
}

func TestEachCursorAWalkWritesKeepsTheCopiesPassedBefore(t *testing.T) {
	t.Parallel()
	public := bus.KeptRoleCursor{Kept: 4, ForwardUnconfirmed: 5}
	listed := bus.KeptRoleCursor{Kept: 9, ForwardUnconfirmed: 10, Passed: []bus.PassedKeptCopy{{Sequence: 5}, {Sequence: 7, ForwardUnconfirmed: true}}}
	for _, row := range []struct {
		name string
		at   bus.KeptRoleCursor
		next func(*roleKeepLaneCursor) bus.KeptRoleCursor
		want string
	}{
		{"a forward's claim, no copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.claiming(5, "") }, `{"kept":4,"claiming":5}`},
		{"a delivery, no copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.settled(5) }, `{"kept":5,"claiming":0}`},
		{"a release, no copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.released(5, false) }, `{"kept":4,"claiming":0}`},
		{"a release after a forward, no copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.released(5, true) }, `{"kept":4,"claiming":0,"forward_unconfirmed":5}`},
		{"the first copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.passed(5, false) }, `{"kept":5,"claiming":0,"passed":[{"seq":5}]}`},
		{"a claim of a passed copy", listed, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.claiming(5, "expired") },
			`{"kept":9,"claiming":5,"dead_letter":"expired","forward_unconfirmed":10,"passed":[{"seq":5},{"seq":7,"forward_unconfirmed":true}]}`},
		{"a claim of the copy after them", listed, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.claiming(10, "") },
			`{"kept":9,"claiming":10,"passed":[{"seq":5},{"seq":7,"forward_unconfirmed":true}]}`},
		{"a passed copy delivered", listed, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.settled(7) },
			`{"kept":9,"claiming":0,"forward_unconfirmed":10,"passed":[{"seq":5}]}`},
		{"a release of a passed copy after a forward", listed, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.released(5, true) },
			`{"kept":9,"claiming":0,"forward_unconfirmed":10,"passed":[{"seq":5,"forward_unconfirmed":true},{"seq":7,"forward_unconfirmed":true}]}`},
		{"the copy after them passed", listed, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.passed(10, true) },
			`{"kept":10,"claiming":0,"passed":[{"seq":5},{"seq":7,"forward_unconfirmed":true},{"seq":10,"forward_unconfirmed":true}]}`},
	} {
		cursor := &roleKeepLaneCursor{at: row.at}
		before := row.at
		before.Passed = slices.Clone(row.at.Passed)
		next, err := json.Marshal(row.next(cursor))
		if err != nil || string(next) != row.want {
			t.Errorf("%s: the next cursor is %s, %v; want %s", row.name, next, err, row.want)
		}
		if !cursor.at.Equal(before) {
			t.Errorf("%s: building the next cursor changed the one in force to %+v from %+v", row.name, cursor.at, before)
		}
	}
}

func TestAStoppedWalksClaimIsKnownBesideThePassedCopies(t *testing.T) {
	t.Parallel()
	passed := []bus.PassedKeptCopy{{Sequence: 5}, {Sequence: 7}}
	for _, row := range []struct {
		name   string
		cursor bus.KeptRoleCursor
		at     bus.KeptRoleCursor
		claims map[uint64]keptCopyClaim
	}{
		{"a forward of the next copy", bus.KeptRoleCursor{Kept: 9, Claiming: 10, Passed: passed},
			bus.KeptRoleCursor{Kept: 9, ForwardUnconfirmed: 10, Passed: passed},
			map[uint64]keptCopyClaim{5: {}, 10: {kind: keptCopyForwardClaimed}}},
		{"a forward of a passed copy", bus.KeptRoleCursor{Kept: 9, Claiming: 5, ForwardUnconfirmed: 10, Passed: passed},
			bus.KeptRoleCursor{Kept: 9, ForwardUnconfirmed: 10, Passed: []bus.PassedKeptCopy{{Sequence: 5, ForwardUnconfirmed: true}, {Sequence: 7}}},
			map[uint64]keptCopyClaim{5: {kind: keptCopyForwardClaimed}, 7: {}, 10: {kind: keptCopyForwardClaimed}}},
		{"the end of a passed copy that was never forwarded", bus.KeptRoleCursor{Kept: 9, Claiming: 7, DeadLetter: "expired", Passed: passed},
			bus.KeptRoleCursor{Kept: 9, Passed: passed},
			map[uint64]keptCopyClaim{5: {}, 7: {kind: keptCopyExpiryClaimed}, 10: {}}},
		{"the end of a passed copy after a forward", bus.KeptRoleCursor{Kept: 9, Claiming: 7, DeadLetter: "expired_unconfirmed", Passed: passed},
			bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5}, {Sequence: 7, ForwardUnconfirmed: true}}},
			map[uint64]keptCopyClaim{7: {kind: keptCopyExpiryClaimed, unconfirmed: true}}},
		{"no claim, a passed copy's forward unconfirmed", bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5, ForwardUnconfirmed: true}}},
			bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5, ForwardUnconfirmed: true}}},
			map[uint64]keptCopyClaim{5: {kind: keptCopyForwardClaimed}, 10: {}}},
	} {
		if at := newRoleKeepLaneCursor(listenerDeliveryHandlerConfig{}, keptLane{role: "claimed"}, "", keptLaneHead{cursor: row.cursor}).at; !at.Equal(row.at) {
			t.Errorf("%s: the walk goes on from %+v, want %+v", row.name, at, row.at)
		}
		for seq, want := range row.claims {
			if got := keptCopyClaimOf(row.cursor, seq); got != want {
				t.Errorf("%s: the claim of the copy at %d is %+v, want %+v", row.name, seq, got, want)
			}
		}
	}
}

func TestAStoredCursorReachesAWrittenOneOnlyWithItsCopySettled(t *testing.T) {
	t.Parallel()
	list := func(seqs ...uint64) []bus.PassedKeptCopy {
		var passed []bus.PassedKeptCopy
		for _, seq := range seqs {
			passed = append(passed, bus.PassedKeptCopy{Sequence: seq})
		}
		return passed
	}
	settledFive := bus.KeptRoleCursor{Kept: 9, Passed: list(7)}
	for _, row := range []struct {
		name            string
		stored, written bus.KeptRoleCursor
		want            bool
	}{
		{"the claim before it", bus.KeptRoleCursor{Kept: 9, Claiming: 5, Passed: list(5, 7)}, settledFive, false},
		{"itself", settledFive, settledFive, true},
		{"a later walk's", bus.KeptRoleCursor{Kept: 12, Claiming: 13, Passed: list(7, 11)}, settledFive, true},
		{"a later walk's that still lists the copy", bus.KeptRoleCursor{Kept: 12, Passed: list(5, 7)}, settledFive, false},
		{"the cursor before a delivery off the lane's front", bus.KeptRoleCursor{Kept: 9, Claiming: 10, Passed: list(7)}, bus.KeptRoleCursor{Kept: 10, Passed: list(7)}, false},
	} {
		if got := cursorReaches(row.stored, row.written); got != row.want {
			t.Errorf("%s: %+v reaches %+v: %t, want %t", row.name, row.stored, row.written, got, row.want)
		}
	}
}

func TestAKeptRoleCopyWhoseOriginAloneNamesAPrivateProjectWaitsForAHolderWithThatProject(t *testing.T) {
	t.Parallel()
	const role = "kept-origin"
	for _, row := range []struct {
		name    string
		private bool
	}{
		{"the origin's project is private", true},
		{"no project is private (control)", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			without, with := startSessionStandIn(t, rig.url, privIntruder, answerDone), startSessionStandIn(t, rig.url, privOwner, answerDone)
			withoutToken, withToken := rig.personToken(privIntruder, "INFRA"), rig.personToken(privOwner, "INFRA", "PRIV")
			requireStatus(t, rig.subscribe(t, withoutToken, privIntruder, infraEvent), http.StatusOK, "the registration without the project")
			requireStatus(t, rig.subscribe(t, withToken, privOwner, infraEvent), http.StatusOK, "the registration with the project")
			requireStatus(t, rig.claimAs(t, withoutToken, privIntruder, role), http.StatusOK, "the first holder's claim")
			if row.private {
				rig.makePrivate(t, "PRIV")
			}
			cfg := *rig.deps.delivery
			item := listenerCopy(role, "ses_priv_role_sender", "a message for the role")
			kept, err := keepRoleMessage(cfg, role, item, bus.ForwardKeep(contracts.RoleTopicPrefix+"PRIV."+role, bus.Keep{}))
			if err != nil {
				t.Fatal(err)
			}
			drain := func() bus.KeptRoleCursor {
				t.Helper()
				if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
					t.Fatal(err)
				}
				stored, err := rig.harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
				if err != nil {
					t.Fatal(err)
				}
				return stored.Cursor
			}
			requireReceivedOnce := func(standIn *sessionStandIn, session string) {
				t.Helper()
				if got := receiveFrames(t, standIn, 1)[0].item.EventID; got != item.EventID {
					t.Fatalf("%s received %s, want the kept copy %s", session, got, item.EventID)
				}
				if count := storedForwards(t, rig.harness.client, contracts.LegacyAgentSubject(session)); count != 1 {
					t.Errorf("%s's agent subject holds %d forwards, want 1", session, count)
				}
			}
			requireNothingElse := func() {
				t.Helper()
				marker, _ := rig.storeEvent(t, infraEvent)
				without.noneBefore(t, marker)
				with.noneBefore(t, marker)
			}

			cursor := drain()
			if !row.private {
				if !cursor.Settled(kept.sequence) {
					t.Errorf("the kept lane's cursor is %+v after the forward, want the copy at %d settled", cursor, kept.sequence)
				}
				requireReceivedOnce(without, privIntruder)
				requireNothingElse()
				return
			}
			if cursor.Settled(kept.sequence) || cursor.Claiming != 0 {
				t.Fatalf("the kept lane's cursor is %+v, want the copy at %d neither settled nor claimed", cursor, kept.sequence)
			}
			if count := storedForwards(t, rig.harness.client, contracts.LegacyAgentSubject(privIntruder)); count != 0 {
				t.Errorf("%s's agent subject holds %d forwards, want none", privIntruder, count)
			}
			requireNothingElse()

			requireStatus(t, rig.claimAs(t, withToken, privOwner, role), http.StatusOK, "the next holder's claim")
			if cursor := drain(); !cursor.Settled(kept.sequence) {
				t.Errorf("the kept lane's cursor is %+v after the next holder's drain, want the copy at %d settled", cursor, kept.sequence)
			}
			requireReceivedOnce(with, privOwner)
			requireNothingElse()
		})
	}
}

func TestAKeptRoleCopyReachesOnlyAHolderThatSeesItsProject(t *testing.T) {
	t.Parallel()
	const role = "kept-privacy"
	rig := newPrivateRig(t)
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the receiving registration")
	requireStatus(t, rig.claimAs(t, token, privIntruder, role), http.StatusOK, "the role claim")
	rig.makePrivate(t, "PRIV")
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-private-project")
	item.Source = "dispatch"
	payload := issueEvent("PRIV", "comment.created", comment("PRIV-1", "private"))
	var routedItem contracts.Envelope
	if err := json.Unmarshal(routed(t, payload, item.Topic, ""), &routedItem); err != nil {
		t.Fatal(err)
	}
	item.Payload = routedItem.Payload
	cfg := *rig.deps.delivery
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	receiver.noneBefore(t, marker)
	cursor, err := rig.harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Cursor.Settled(kept.sequence) || cursor.Cursor.Claiming != 0 {
		t.Fatalf("the hidden copy was consumed or claimed: %+v, copy sequence %d", cursor.Cursor, kept.sequence)
	}
	if count := storedForwards(t, rig.harness.client, contracts.LegacyAgentSubject(privIntruder)); count != 0 {
		t.Fatalf("the hidden holder's private lane holds %d forwards, want none", count)
	}
	next := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, next, privIntruder, infraEvent), http.StatusOK, "the now eligible credential")
	if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != item.EventID {
		t.Fatalf("the eligible holder received %s, want the retained copy %s", got, item.EventID)
	}
}
