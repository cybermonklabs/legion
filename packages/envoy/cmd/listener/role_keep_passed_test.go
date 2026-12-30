package main

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	passedHolder = "ses_passed_holder"
	passedNext   = "ses_passed_next"
)

type passedLane struct {
	harness listenerDeliveryHarness
	cfg     listenerDeliveryHandlerConfig
	lane    keptLane

	mu       sync.Mutex
	refused  map[string]bool
	silent   bool
	omits    bool
	asked    []string
	answered func(key string)
	forwards []string
	ended    []string
}

func passedEntry() session.SessionEntry {
	return session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, AdmissionToken: id.New(), Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli(),
		Receiving: &session.ReceivingCredential{Credential: listenerwire.SessionCredential{Person: "holder@example.com", Projects: []string{"INFRA"}, Broker: true}}}
}

func newPassedLane(t *testing.T, role string) *passedLane {
	t.Helper()
	harness := newListenerDeliveryHarness(t)
	claimRoleWith(t, harness, passedHolder, role, passedEntry())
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
		return bus.DispatchSessionAccessAnswer{Allowed: !p.refused[request.Item.DedupeKey], OmitInReplyTo: p.omits}, nil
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
	return p.keepFrom(t, "", source, key)
}

func (p *passedLane) keepFrom(t *testing.T, origin, source, key string) keptRoleCopy {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+p.lane.role, key)
	item.Source, item.SourceEventID = source, key
	item.Payload = payloadJSON(t, issueEvent("INFRA", "issue.updated", map[string]string{"title": key}))
	kept, err := keepRoleMessage(p.cfg, p.lane.role, item, bus.ForwardKeep(origin, bus.Keep{}))
	if err != nil {
		t.Fatalf("keep %s: %v", key, err)
	}
	return kept
}

func (p *passedLane) register(t *testing.T, sessionID string, entry session.SessionEntry) {
	t.Helper()
	if _, _, err := p.harness.sessions.PutWithin(testwait.Context(t), sessionID, entry, nil); err != nil {
		t.Errorf("register %s: %v", sessionID, err)
	}
}

func (p *passedLane) moveRole(t *testing.T) {
	t.Helper()
	claim := store.RoleClaimRequest{SessionID: passedNext, MachineID: "test-machine", Role: p.lane.role}
	if _, _, err := p.harness.registry.SetRoleWithPrevious(testwait.Context(t), claim); err != nil {
		t.Errorf("claim %s for %s: %v", p.lane.role, passedNext, err)
	}
}

func (p *passedLane) walk(t *testing.T, holder string, entry session.SessionEntry, now func() time.Time) (roleKeepDrainResult, error) {
	t.Helper()
	head, err := readKeptLaneHead(testwait.Context(t), p.harness.client, p.lane)
	if err != nil || !head.left {
		t.Fatalf("the lane's head is %+v, %v; want a copy left", head, err)
	}
	return walkKeptRole(testwait.Context(t), p.cfg, p.lane, holder, entry, head, now, reportsInline)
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

func (p *passedLane) cursorBytes(t *testing.T) string {
	t.Helper()
	stored, err := p.harness.client.LastStoredMessage(testwait.Context(t), p.lane.cursorSubject())
	if err != nil {
		t.Fatalf("read the lane's stored cursor: %v", err)
	}
	return string(stored.Data)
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

func TestAWalkForwardsListsOrStopsByWhatItKnowsOfTheHolder(t *testing.T) {
	t.Parallel()
	const (
		open, restricted, unread = bus.PrivacyAnswerOpen, bus.PrivacyAnswerRestricted, ""
		inPrivate                = contracts.RoleTopicPrefix + "PRIV.judged"
	)
	private, unlisted := lastingCopy("PRIV"), newPrivateProjects(nil, logging.New("test"))
	refused := func(_ *testing.T, p *passedLane) { p.refuse("judged") }
	during := func(change func(*testing.T, *passedLane)) func(*testing.T, *passedLane) {
		return func(t *testing.T, p *passedLane) {
			p.register(t, passedNext, passedEntry())
			p.answers(func() { p.answered = func(string) { change(t, p) } })
		}
	}
	for _, row := range []struct {
		name    string
		answers []string
		list    *privateProjects
		origin  string
		source  string
		arrange func(*testing.T, *passedLane)
		want    keptCopyLeft
		moves   bool
		warns   int
	}{
		{name: "may have it, no older listener can run", answers: []string{restricted}, list: private, want: keptCopyGone},
		{name: "may have it, one can", answers: []string{open}, list: private, want: keptCopyGone},
		{name: "may have it by the open answer, with no list", answers: []string{open}, origin: inPrivate, want: keptCopyGone},
		{name: "names only the holder's projects, the list unreadable", answers: []string{restricted}, list: unlisted, want: keptCopyGone},
		{name: "an agent's message, the answer unreadable", answers: []string{restricted, unread}, list: private, source: "agent", want: keptCopyGone},

		{name: "may not have it by Dispatch, no older listener can run", answers: []string{restricted}, list: private, arrange: refused, want: keptCopyPassed},
		{name: "may not have it by the list, one can", answers: []string{open}, list: private, origin: inPrivate, want: keptCopyPassed},

		{name: "no answer from Dispatch, no older listener can run", answers: []string{restricted}, list: private, want: keptCopyPassed, warns: 1,
			arrange: func(_ *testing.T, p *passedLane) { p.answers(func() { p.silent = true }) }},
		{name: "restricted before the answer was unreadable", answers: []string{open, restricted, unread}, list: private, want: keptCopyPassed, warns: 1},
		{name: "the list unreadable, no older listener can run", answers: []string{restricted}, list: unlisted, origin: inPrivate, want: keptCopyPassed, warns: 1},
		{name: "no list, no older listener can run", answers: []string{restricted}, origin: inPrivate, want: keptCopyPassed},
		{name: "no recorded credential, no older listener can run", answers: []string{restricted}, list: private, want: keptCopyPassed,
			arrange: func(t *testing.T, p *passedLane) { p.register(t, passedHolder, liveRoleActEntry) }},
		{name: "registered again during the question, no older listener can run", answers: []string{restricted}, list: private, want: keptCopyPassed,
			arrange: during(func(t *testing.T, p *passedLane) { p.register(t, passedHolder, passedEntry()) })},
		{name: "the role moved during the question, no older listener can run", answers: []string{restricted}, list: private, want: keptCopyPassed, moves: true,
			arrange: during(func(t *testing.T, p *passedLane) { p.moveRole(t) })},

		{name: "no answer read yet", list: private, want: keptCopyStays, warns: 1},
		{name: "open before the answer was unreadable", answers: []string{restricted, open, unread}, list: private, want: keptCopyStays, warns: 1},
		{name: "the list unreadable, an older listener can run", answers: []string{open}, list: unlisted, origin: inPrivate, want: keptCopyStays, warns: 1},
		{name: "no list and the answer unreadable, an older listener can run", answers: []string{open, unread}, origin: inPrivate, source: "agent", want: keptCopyStays},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := newPassedLane(t, "judged-holder")
			p.keep(t, "agent", "before")
			p.drain(t, time.Now)
			judged, behind := p.keepFrom(t, row.origin, cmp.Or(row.source, "dispatch"), "judged"), p.keep(t, "agent", "behind")
			delivered := fmt.Sprintf(`{"kept":%d,"claiming":0}`, behind.sequence)
			before := p.cursorBytes(t)
			p.cfg.privacy, p.cfg.private = readAnswers(t, row.answers...), row.list
			if row.arrange != nil {
				row.arrange(t, p)
			}

			p.answers(func() { p.forwards = nil })
			result, err := p.walk(t, passedHolder, liveRoleActEntry, time.Now)
			if err != nil {
				t.Fatalf("the walk failed: %v", err)
			}
			var left []string
			switch row.want {
			case keptCopyGone:
				p.require(t, "the copy may be had", p.cursor(t), bus.KeptRoleCursor{Kept: behind.sequence}, "judged", "behind")
			case keptCopyPassed:
				at, handed := behind, []string{"behind"}
				left = []string{"judged"}
				if row.moves {
					at, handed, left = judged, nil, []string{"judged", "behind"}
				}
				p.require(t, "the copy goes on the list", p.cursor(t), bus.KeptRoleCursor{Kept: at.sequence, Passed: passedCopies(judged)}, handed...)
			case keptCopyStays:
				left = []string{"judged", "behind"}
				if after := p.cursorBytes(t); after != before || len(p.forwards) != 0 || result.end != roleKeepCopyWaits || result.waiting != judged.sequence {
					t.Fatalf("the walk ended %+v with the cursor %s and handed over %v; want it stopped at %d with the cursor %s as it was", result, after, p.forwards, judged.sequence, before)
				}
			}
			if warned := linesIn(p.harness.logs.String(), "listener could not read whether the role's holder may take the message", map[string]any{"level": "WARN"}); len(warned) != row.warns {
				t.Errorf("the walk warned %d times of a check that failed, want %d: %v", len(warned), row.warns, warned)
			}

			p.cfg.privacy, p.cfg.private = readAnswers(t, open), lastingCopy()
			p.drain(t, time.Now)
			if after := p.cursorBytes(t); after != delivered || !slices.Equal(p.forwards, left) {
				t.Fatalf("once everything can be read and is public, the holder was handed %v and the cursor is %s; want %v and %s", p.forwards, after, left, delivered)
			}
		})
	}
}

func TestAListedCopyStaysListedWhileNobodyCanDecideAndTheWalkGoesOn(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "passed-undecided")
	listed := p.keep(t, "dispatch", "listed")
	p.refuse("listed")
	p.require(t, "refused", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: listed.sequence, Passed: passedCopies(listed)})

	later := p.keep(t, "agent", "later")
	p.cfg.privacy = readAnswers(t, bus.PrivacyAnswerOpen, "")
	p.require(t, "undecided while an older listener can run", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: later.sequence, Passed: passedCopies(listed)}, "later")
}

func TestAKeptCopyWhoseRoleMovesDuringItsForwardReachesOneSession(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "passed-role-moves")
	p.register(t, passedNext, passedEntry())
	kept := p.keep(t, "dispatch", "moving")
	forward := p.cfg.forwardRole
	p.cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		p.moveRole(t)
		return forward(ctx, subject, item, msgID, timeout, keep)
	}

	p.require(t, "the role moved while the forward was stored", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: kept.sequence}, "moving")
	p.require(t, "the next holder's drain", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: kept.sequence})
}

func afterTheClaim() time.Time { return time.Now().Add(bus.KeptRoleClaimWindow + time.Second) }

func (p *passedLane) keepSteering(t *testing.T) (steering keptRoleCopy, takes session.SessionEntry) {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+p.lane.role, "steering")
	item.Source, item.Payload = "dispatch", `{"delivery":{"mode":"steer"}}`
	steering, err := keepRoleMessage(p.cfg, p.lane.role, item, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	takes = passedEntry()
	takes.Capabilities = []string{"steer"}
	return steering, takes
}

func (p *passedLane) loseTheEndsAnswer(t *testing.T, takes session.SessionEntry) {
	t.Helper()
	tell := p.cfg.publishExpiryNotice
	p.cfg.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
		return errors.Join(tell(ctx, notice), context.DeadlineExceeded)
	}
	if _, err := p.walk(t, passedHolder, passedEntry(), time.Now); err == nil || len(p.ended) != 1 {
		t.Fatalf("the walk told Dispatch of %v and ended with %v, want one notice whose answer was lost", p.ended, err)
	}
	unsent := unsentRequest(t, testnats.URL(t))
	p.cfg.publishExpiryNotice = func(context.Context, bus.KeptCopyExpiry) error { return unsent }
	if _, err := p.walk(t, passedHolder, takes, afterTheClaim); !errors.Is(err, unsent) {
		t.Fatalf("the walk that could not send the second notice ended with %v, want %v", err, unsent)
	}
	p.cfg.publishExpiryNotice = tell
}

func TestALanesOwnCopyWhoseEndBeganIsEndedAndNeverForwarded(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "own-end-began")
	_, takes := p.keepSteering(t)
	p.loseTheEndsAnswer(t, takes)

	behind := p.keep(t, "agent", "behind")
	if _, err := p.walk(t, passedHolder, takes, afterTheClaim); err != nil {
		t.Fatal(err)
	}
	p.require(t, "a holder that could take the copy", p.cursor(t), bus.KeptRoleCursor{Kept: behind.sequence}, "behind")
	if !slices.Equal(p.ended, []string{"steering", "steering"}) {
		t.Fatalf("Dispatch was told of the ends of %v, want the copy's told again", p.ended)
	}
}

func TestAPassedCopyWhoseEndBeganIsEndedAndNeverForwarded(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "passed-end-began")
	steering, takes := p.keepSteering(t)
	p.refuse("steering")
	if _, err := p.walk(t, passedHolder, takes, time.Now); err != nil {
		t.Fatal(err)
	}
	p.require(t, "refused by Dispatch", p.cursor(t), bus.KeptRoleCursor{Kept: steering.sequence, Passed: passedCopies(steering)})

	p.loseTheEndsAnswer(t, takes)
	began := bus.PassedKeptCopy{Sequence: steering.sequence, DeadLetter: "delivery_mode"}
	p.require(t, "the second notice was never sent", p.cursor(t),
		bus.KeptRoleCursor{Kept: steering.sequence, Claiming: steering.sequence, Passed: []bus.PassedKeptCopy{began}})

	behind := p.keep(t, "agent", "behind")
	reachable := p.cfg.client
	relay := testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+bus.Stream, func(request []byte) ([]byte, error) {
		if string(request) == fmt.Sprintf(`{"seq":%d}`, steering.sequence) {
			return []byte(`{"seq":4611686018427387904}`), nil
		}
		return request, nil
	})
	p.cfg.client = setupPublishTestClientOn(t, relay.URL())
	if _, err := p.walk(t, passedHolder, takes, afterTheClaim); err != nil {
		t.Fatal(err)
	}
	p.require(t, "the listed copy could not be read", p.cursor(t), bus.KeptRoleCursor{Kept: behind.sequence, Passed: []bus.PassedKeptCopy{began}}, "behind")

	p.cfg.client = reachable
	p.refuse()
	if _, err := p.walk(t, passedHolder, takes, afterTheClaim); err != nil {
		t.Fatal(err)
	}
	p.require(t, "the copy can be read and its holder may have it", p.cursor(t), bus.KeptRoleCursor{Kept: behind.sequence}, "behind")
	if !slices.Equal(p.ended, []string{"steering", "steering"}) {
		t.Fatalf("Dispatch was told of the ends of %v, want the listed copy's told again", p.ended)
	}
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

func TestAWalkThatCannotTakeAReplyOutOfAMessageLogsNoneOfItsText(t *testing.T) {
	t.Parallel()
	p := newPassedLane(t, "passed-no-json")
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+p.lane.role, "no-json")
	item.Source, item.Payload = "dispatch", logTextRune
	kept, err := keepRoleMessage(p.cfg, p.lane.role, item, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	p.answers(func() { p.omits = true })
	p.require(t, "a payload that is no JSON", p.drain(t, time.Now), bus.KeptRoleCursor{Kept: kept.sequence, Passed: passedCopies(kept)})
	warned := linesIn(p.harness.logs.String(), "listener could not read whether the role's holder may take the message", map[string]any{"error": "the JSON is malformed at byte 2"})
	if len(warned) != 1 {
		t.Errorf("the walk gave the place where the payload stops being JSON %d times, want once:\n%s", len(warned), p.harness.logs)
	}
	requireNoLogText(t, map[string]string{"own logger": p.harness.logs.String()})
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
				result, err := p.walk(t, row.holder, liveRoleActEntry, now)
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
	want := []string{"passed-1", "passed-2", "passed-3", "allowed", "passed-4", "passed-5"}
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
	ending := bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5, DeadLetter: "delivery_mode"}}}
	letter := bus.NoticeIdentity{Nonce: "n", EventID: "e", DedupeKey: "d"}
	for _, row := range []struct {
		name string
		at   bus.KeptRoleCursor
		next func(*roleKeepLaneCursor) bus.KeptRoleCursor
		want string
	}{
		{"a forward's claim, no copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.claiming(5, "", bus.NoticeIdentity{}) }, `{"kept":4,"claiming":5}`},
		{"a claim that ends the next copy with a letter", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.claiming(5, "expired", letter) },
			`{"kept":4,"claiming":5,"dead_letter":"expired","notice":{"nonce":"n","event_id":"e","dedupe_key":"d"}}`},
		{"a delivery, no copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.settled(5) }, `{"kept":5,"claiming":0}`},
		{"a release, no copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.released(5, false) }, `{"kept":4,"claiming":0}`},
		{"a release after a forward, no copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.released(5, true) }, `{"kept":4,"claiming":0,"forward_unconfirmed":5}`},
		{"the first copy passed", public, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.passed(5, false) }, `{"kept":5,"claiming":0,"passed":[{"seq":5}]}`},
		{"a claim that ends a passed copy", listed, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.claiming(5, "expired", letter) },
			`{"kept":9,"claiming":5,"forward_unconfirmed":10,"passed":[{"seq":5,"dead_letter":"expired","notice":{"nonce":"n","event_id":"e","dedupe_key":"d"}},{"seq":7,"forward_unconfirmed":true}]}`},
		{"a delivery after a passed copy whose end began", ending, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.settled(10) },
			`{"kept":10,"claiming":0,"passed":[{"seq":5,"dead_letter":"delivery_mode"}]}`},
		{"a release of a passed copy whose end began", ending, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.released(5, true) },
			`{"kept":9,"claiming":0,"passed":[{"seq":5,"forward_unconfirmed":true,"dead_letter":"delivery_mode"}]}`},
		{"that copy ended", ending, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.settled(5) }, `{"kept":9,"claiming":0}`},
		{"a claim of the copy after them", listed, func(c *roleKeepLaneCursor) bus.KeptRoleCursor { return c.claiming(10, "", bus.NoticeIdentity{}) },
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
		{"the end of a passed copy that was never forwarded", bus.KeptRoleCursor{Kept: 9, Claiming: 7, Passed: []bus.PassedKeptCopy{{Sequence: 5}, {Sequence: 7, DeadLetter: "expired"}}},
			bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5}, {Sequence: 7, DeadLetter: "expired"}}},
			map[uint64]keptCopyClaim{5: {}, 7: {kind: keptCopyExpiryClaimed}, 10: {}}},
		{"the end of a passed copy after a forward", bus.KeptRoleCursor{Kept: 9, Claiming: 7, Passed: []bus.PassedKeptCopy{{Sequence: 5}, {Sequence: 7, DeadLetter: "expired_unconfirmed"}}},
			bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5}, {Sequence: 7, ForwardUnconfirmed: true, DeadLetter: "expired_unconfirmed"}}},
			map[uint64]keptCopyClaim{7: {kind: keptCopyExpiryClaimed, unconfirmed: true}}},
		{"no claim, a passed copy's forward unconfirmed", bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5, ForwardUnconfirmed: true}}},
			bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5, ForwardUnconfirmed: true}}},
			map[uint64]keptCopyClaim{5: {kind: keptCopyForwardClaimed}, 10: {}}},
		{"no claim, the end of a passed copy began", bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5, DeadLetter: "delivery_mode"}}},
			bus.KeptRoleCursor{Kept: 9, Passed: []bus.PassedKeptCopy{{Sequence: 5, DeadLetter: "delivery_mode"}}},
			map[uint64]keptCopyClaim{5: {kind: keptCopyModeClaimed}, 10: {}}},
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
		name         string
		private      bool
		noListAnswer string
	}{
		{"the origin's project is private", true, ""},
		{"no project is private (control)", false, ""},
		{"the first walk is by a listener without a list, and the stored answer is restricted", true, bus.PrivacyAnswerRestricted},
		{"the only walk is by a listener without a list, and the stored answer is open", false, bus.PrivacyAnswerOpen},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			without, with := startSessionStandIn(t, rig.url, privIntruder, answerDone), startSessionStandIn(t, rig.url, privOwner, answerDone)
			withoutToken, withToken := rig.personToken(privIntruder, "INFRA"), rig.personToken(privOwner, "INFRA", "PRIV")
			requireStatus(t, rig.subscribe(t, withoutToken, privIntruder, infraEvent), http.StatusOK, "the registration without the project")
			requireStatus(t, rig.subscribe(t, withToken, privOwner, infraEvent), http.StatusOK, "the registration with the project")
			cfg := *rig.deps.delivery
			requireStatus(t, rig.claimAs(t, withoutToken, privIntruder, role), http.StatusOK, "the first holder's claim")
			awaitKeptHandoversIdle(t, &cfg, role)
			if row.private {
				rig.makePrivate(t, "PRIV")
			}
			item := listenerCopy(role, "ses_priv_role_sender", "a message for the role")
			kept, err := keepRoleMessage(cfg, role, item, bus.ForwardKeep(contracts.RoleTopicPrefix+"PRIV."+role, bus.Keep{}))
			if err != nil {
				t.Fatal(err)
			}
			first := cfg
			if row.noListAnswer != "" {
				first.private, first.privacy = nil, readAnswers(t, row.noListAnswer)
			}
			drain := func(by listenerDeliveryHandlerConfig) bus.KeptRoleCursor {
				t.Helper()
				if err := drainKeptRole(testwait.Context(t), by, role, time.Now); err != nil {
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

			cursor := drain(first)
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
			if cursor := drain(cfg); !cursor.Settled(kept.sequence) {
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
