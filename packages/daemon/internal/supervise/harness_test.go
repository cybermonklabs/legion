package supervise

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	testToken   claim.Token = "legion-legion-legion-209-implementer"
	rootToken   claim.Token = "legion-legion-legion-208-architect"
	testBoot                = 120 * time.Second
	testRPC                 = 5 * time.Second
	testProbe               = 30 * time.Second
	testStop                = 10 * time.Second
	intervals               = 3
	deadline                = testBoot * intervals
	session                 = "ses_implementer"
	sessionFile             = "/state/sessions/implementer.jsonl"
)

var epoch = time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu        sync.Mutex
	now       time.Time
	timers    []*fakeTimer
	armed     int
	slept     []time.Duration
	advancing int
	stood     *sync.Cond
	posted    int
	settling  int
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.slept = append(c.slept, d)
	c.mu.Unlock()
	return ctx.Err()
}

type fakeTimer struct {
	clock   *fakeClock
	at      time.Time
	order   int
	f       func()
	stopped bool
	fired   bool
}

func newFakeClock() *fakeClock {
	c := &fakeClock{now: epoch}
	c.stood = sync.NewCond(&c.mu)
	return c
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) setNow(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if at.After(c.now) {
		c.now = at
	}
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.armLocked(c.now.Add(d), f)
}

func (c *fakeClock) At(at time.Time, f func()) Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.armLocked(at, f)
}

func (c *fakeClock) armLocked(at time.Time, f func()) Cancel {
	if at.Before(c.now) {
		at = c.now
	}
	c.armed++
	timer := &fakeTimer{clock: c, at: at, order: c.armed, f: f}
	c.timers = append(c.timers, timer)
	return timer
}

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.stopped || t.fired {
		return false
	}
	t.stopped = true
	return true
}

const postsSettleBound = 30 * time.Second

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.settlePosts()
	until := c.now.Add(d)
	c.advancing++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.advancing--
		c.stood.Broadcast()
		c.mu.Unlock()
	}()
	for {
		c.mu.Lock()
		var next *fakeTimer
		for _, timer := range c.timers {
			if timer.stopped || timer.fired || timer.at.After(until) {
				continue
			}
			if next == nil || timer.at.Before(next.at) || (timer.at.Equal(next.at) && timer.order < next.order) {
				next = timer
			}
		}
		if next == nil {
			c.now = until
			c.mu.Unlock()
			return
		}
		next.fired = true
		c.now = next.at
		c.mu.Unlock()
		next.f()
	}
}

func (c *fakeClock) settlePosts() {
	if c.advancing > 0 || c.posted == 0 {
		return
	}
	c.settling++
	defer func() { c.settling-- }()
	timedOut := false
	bound := time.AfterFunc(postsSettleBound, func() {
		c.mu.Lock()
		timedOut = true
		c.stood.Broadcast()
		c.mu.Unlock()
	})
	defer bound.Stop()
	for c.posted > 0 && !timedOut {
		c.stood.Wait()
	}
	if c.posted > 0 {
		panic(fmt.Sprintf("fakeClock.Advance: %d functions whenStill posted have not returned after %s of the wall clock; a posted grant's decision waits for something the test does only after this move",
			c.posted, postsSettleBound))
	}
}

func (c *fakeClock) whenStill(f func()) {
	c.mu.Lock()
	c.posted++
	c.mu.Unlock()
	go func() {
		c.mu.Lock()
		for c.advancing > 0 {
			c.stood.Wait()
		}
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			c.posted--
			c.stood.Broadcast()
			c.mu.Unlock()
		}()
		f()
	}()
}

func (c *fakeClock) waitingPosts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.posted
}

func (c *fakeClock) dropAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, timer := range c.timers {
		timer.stopped = true
	}
}

func (c *fakeClock) Live() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	live := 0
	for _, timer := range c.timers {
		if !timer.stopped && !timer.fired {
			live++
		}
	}
	return live
}

type memStore struct {
	mu         sync.Mutex
	claims     map[claim.Token]Claim
	deliveries map[claim.Token]Delivery
	confirmed  map[claim.Token]Delivery
	puts       []Claim
	writes     []string
	failures   map[string]error
	onPut      func(Claim)
	lostAnswer error
	holds      map[Hold]claim.Token
	left       map[string]bool
	stopIn     string
	loseTold   bool
	stop       func()
	epochs     map[string]uint64
	epochRead  func()
}

func (s *memStore) stopIfNamed(ctx context.Context, method string) error {
	s.mu.Lock()
	cut, stop := s.stopIn != "" && s.stopIn == method, s.stop
	if cut {
		s.stopIn = ""
	}
	s.mu.Unlock()
	if !cut {
		return nil
	}
	stop()
	return ctx.Err()
}

func newMemStore() *memStore {
	return &memStore{
		claims:     map[claim.Token]Claim{},
		deliveries: map[claim.Token]Delivery{},
		confirmed:  map[claim.Token]Delivery{},
		failures:   map[string]error{},
		holds:      map[Hold]claim.Token{},
		left:       map[string]bool{},
		epochs:     map[string]uint64{},
	}
}

func (s *memStore) HighestRoleEpoch(_ context.Context, role string) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.epochRead != nil {
		defer s.epochRead()
	}
	return s.epochs[role], s.failures["HighestRoleEpoch"]
}

func (s *memStore) seenEpoch(role string, epoch uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epochs[role] = epoch
}

func (s *memStore) HoldSessions(ctx context.Context, _ string, token claim.Token, holds []Hold) ([]claim.Token, error) {
	if err := s.stopIfNamed(ctx, "HoldSessions"); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["HoldSessions"]; err != nil {
		return nil, err
	}
	holders := make([]claim.Token, len(holds))
	mine, added := true, map[Hold]bool{}
	for i, h := range holds {
		if h.Name == "" {
			return nil, errors.New("hold session: an empty name")
		}
		holder, held := s.holds[h]
		if !held {
			holder = token
			added[h] = true
		}
		holders[i] = holder
		mine = mine && holder == token
	}
	if !mine {
		return holders, nil
	}
	if len(added) > 0 {
		held := len(added)
		for _, holder := range s.holds {
			if holder == token {
				held++
			}
		}
		if held > MaxHeldNamesPerClaim {
			return nil, fmt.Errorf("%d names held with this call's %d new ones: %w", held, len(added), ErrHeldNamesCap)
		}
	}
	for _, h := range holds {
		s.holds[h] = token
	}
	return holders, nil
}

func (s *memStore) ClaimHolds(_ context.Context, _ string, token claim.Token) ([]Hold, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var holds []Hold
	for h, holder := range s.holds {
		if holder == token {
			holds = append(holds, h)
		}
	}
	slices.SortFunc(holds, CompareHolds)
	return holds, nil
}

func (s *memStore) ReleaseHolds(ctx context.Context, c Claim, holds []Hold) ([]Hold, bool, error) {
	over, err := s.PutClaim(ctx, c)
	if err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var freed []Hold
	for _, h := range holds {
		if s.holds[h] == c.Token {
			delete(s.holds, h)
			freed = append(freed, h)
		}
	}
	slices.SortFunc(freed, CompareHolds)
	return freed, over, nil
}

func (s *memStore) fillHolds(token claim.Token, n int) {
	for i := range n {
		s.setHold(sessionID(fmt.Sprintf("ses_earlier_%d", i)), token)
	}
}

func (s *memStore) heldBy(token claim.Token) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, holder := range s.holds {
		if holder == token {
			n++
		}
	}
	return n
}

func (s *memStore) setHold(h Hold, holder claim.Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holds[h] = holder
}

func (s *memStore) holdOf(h Hold) (claim.Token, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	holder, held := s.holds[h]
	return holder, held
}

func sessionID(id string) Hold { return Hold{Kind: HoldSessionID, Name: id} }

func (s *memStore) recordEnrollment(ctx context.Context, receipt EnrollmentReceipt, revoke func(context.Context, string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.claims[receipt.Claim]
	next, err := receipt.Next(ctx, c, revoke)
	if err != nil {
		return err
	}
	c.PendingEnrollment = next
	s.claims[receipt.Claim] = c
	return nil
}

func (s *memStore) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if err := s.stopIfNamed(ctx, "PutClaim"); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["PutClaim"]; err != nil {
		return false, err
	}
	if role := string(c.Token); c.ClearedAtEpoch != 0 {
		if highest := s.epochs[role]; c.ClearedAtEpoch < highest {
			return false, &RowRefusedError{Rule: RuleSuperseded, Err: &SupersededError{Role: role, Epoch: c.ClearedAtEpoch, Highest: highest}}
		}
		s.epochs[role] = c.ClearedAtEpoch
	}
	if s.onPut != nil {
		s.onPut(c)
	}
	c = copyClaim(c)
	c.Pending, c.ClearedAtEpoch = nil, 0
	proposedRevision := c.WorkRevision
	held, stored := s.claims[c.Token]
	if stored {
		c.CompletedPhase, c.WorkRevision, c.WorkRevisionOp = held.CompletedPhase, held.WorkRevision, held.WorkRevisionOp
	} else {
		c.CompletedPhase, c.WorkRevision, c.WorkRevisionOp = PhaseCompletion{}, 0, ""
	}
	c.PodReplacement = PodReplacementHold{}
	if stored && held.PodReplacement.Matches(c.Locator) {
		c.PodReplacement = held.PodReplacement
	}
	if len(c.WorkAdvance.IDs) > 0 {
		next, operation, changed, err := c.WorkAdvance.Apply(c.WorkRevision, c.WorkRevisionOp, proposedRevision)
		if err != nil {
			rule := RuleWorkRevision
			if err == ErrWorkAdvanceTooLarge {
				rule = RuleBigintFit
			}
			return false, &RowRefusedError{Rule: rule, Err: err}
		}
		if changed {
			c.WorkRevision, c.WorkRevisionOp = next, operation
			c.CompletedPhase = PhaseCompletion{}
		}
	}
	c.WorkAdvance = WorkAdvance{}
	c.CompletionWrite = PhaseCompletion{}
	c.Step = held.Step
	c.ActivityAt, c.ActivityBackground, c.ActivityKinds, c.ActivityNextReminderAt = time.Time{}, false, nil, time.Time{}
	c.ActivityBackgroundSince = time.Time{}
	if stored && held.Generation == c.Generation {
		c.ActivityAt, c.ActivityBackground = held.ActivityAt, held.ActivityBackground
		c.ActivityKinds, c.ActivityNextReminderAt = slices.Clone(held.ActivityKinds), held.ActivityNextReminderAt
		c.ActivityBackgroundSince = held.ActivityBackgroundSince
	}
	c.MessageMarkAt = time.Time{}
	if stored && (c.State != StateQueued || held.State == StateQueued) {
		c.MessageMarkAt = held.MessageMarkAt
	}
	if left, moved := s.left[c.Issue]; moved {
		c.Over = c.State == StateQueued && left
	}
	s.claims[c.Token] = c
	s.puts = append(s.puts, c)
	return c.Over, s.lostAnswer
}

func (s *memStore) markMessage(token claim.Token, at time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.claims[token]
	if !ok {
		return time.Time{}
	}
	if c.MessageMarked() && !(at.Before(c.MessageMarkAt) && at.After(c.LastTurnStart)) {
		return c.MessageMarkAt
	}
	c.MessageMarkAt = at
	s.claims[token] = c
	return at
}

func (h *harness) markMessage(m *Machine, at time.Time) {
	h.t.Helper()
	token := m.Claim().Token
	if mark := h.store.markMessage(token, at); !mark.IsZero() {
		h.mustPostTo(m, MessageMarked{Claim: token, At: mark})
	}
}

func (s *memStore) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	over, err := s.PutClaim(ctx, c)
	if err != nil {
		return c, err
	}
	c.Over = over
	return c, nil
}

func (s *memStore) leaveWorkflow(issue string) { s.moveIssue(issue, true) }

func (s *memStore) returnToWorkflow(issue string) { s.moveIssue(issue, false) }

func (s *memStore) moveIssue(issue string, left bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.left[issue] = left
	for token, c := range s.claims {
		if c.Issue == issue {
			c.Over = c.State == StateQueued && left
			s.claims[token] = c
		}
	}
}

func (s *memStore) CheckLaunch(context.Context, Claim) error { return nil }

func (s *memStore) HoldPodReplacement(_ context.Context, token claim.Token, round string, opened time.Time, hold PodReplacementHold) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["HoldPodReplacement"]; err != nil {
		return false, err
	}
	c, found := s.claims[token]
	if !found || !hold.Matches(c.Locator) ||
		(!opened.IsZero() && (c.UpdateRound != round || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(opened))) ||
		(c.PodReplacement != (PodReplacementHold{}) && c.PodReplacement != hold) {
		return false, nil
	}
	c.PodReplacement = hold
	s.claims[token] = c
	return true, nil
}

func (s *memStore) ReleasePodReplacement(_ context.Context, token claim.Token, hold PodReplacementHold) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["ReleasePodReplacement"]; err != nil {
		return err
	}
	c := s.claims[token]
	if c.PodReplacement == hold && hold.Matches(c.Locator) {
		c.PodReplacement = PodReplacementHold{}
		s.claims[token] = c
	}
	return nil
}

func (s *memStore) PutDelivery(_ context.Context, token claim.Token, d Delivery) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["PutDelivery"]; err != nil {
		return err
	}
	if _, ok := s.claims[token]; !ok {
		return fmt.Errorf("put delivery %s: no claim %s", d.ID, token)
	}
	if held, ok := s.deliveries[token]; ok && held.ID == d.ID && held.AnsweredTold {
		d.AnsweredTold = true
	}
	s.deliveries[token] = d
	if !d.ConfirmedAt.IsZero() {
		s.confirmed[token] = d
	}
	s.writes = append(s.writes, "put "+d.ID)
	return nil
}

func (s *memStore) TellAnsweredFailures(ctx context.Context, token claim.Token, d Delivery, tell func(context.Context) error) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held, ok := s.deliveries[token]
	switch {
	case !ok:
		return false, fmt.Errorf("mark delivery %s told on %s: %w", d.ID, token, ErrNoSuchDelivery)
	case held.ID != d.ID:
		return false, fmt.Errorf("mark delivery %s told on %s: the row holds delivery %s: %w", d.ID, token, held.ID, ErrOtherDelivery)
	case held.AnsweredTold:
		return false, nil
	}
	if err := tell(ctx); err != nil {
		return false, err
	}
	held.AnsweredFailures, held.AnsweredTold, held.IssuedSends = d.AnsweredFailures, true, d.IssuedSends
	s.deliveries[token] = held
	if s.loseTold {
		s.loseTold = false
		return false, errAnswerLost
	}
	return true, nil
}

func (s *memStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) (bool, error) {
	if err := s.stopIfNamed(ctx, "PutClaim"); err != nil {
		return false, err
	}
	s.mu.Lock()
	for _, method := range []string{"PutClaim", "PutDelivery"} {
		if err := s.failures[method]; err != nil {
			s.mu.Unlock()
			return false, err
		}
	}
	s.mu.Unlock()
	over, err := s.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	if err := s.PutDelivery(ctx, c.Token, d); err != nil {
		return false, err
	}
	return over, nil
}

func (s *memStore) RetireDelivery(ctx context.Context, c Claim, deliveryID string) (bool, error) {
	s.mu.Lock()
	if err := s.failures["RetireDelivery"]; err != nil {
		s.mu.Unlock()
		return false, err
	}
	held, ok := s.deliveries[c.Token]
	switch {
	case !ok:
		s.mu.Unlock()
		return false, fmt.Errorf("retire delivery %s on %s: %w", deliveryID, c.Token, ErrNoSuchDelivery)
	case held.ID != deliveryID:
		s.mu.Unlock()
		return false, fmt.Errorf("retire delivery %s on %s: the row holds delivery %s: %w",
			deliveryID, c.Token, held.ID, ErrOtherDelivery)
	}
	storedClaim := s.claims[c.Token]
	revision := storedClaim.WorkRevision
	if len(c.WorkAdvance.IDs) > 0 {
		revision = c.WorkAdvance.Base + WorkRevision(len(c.WorkAdvance.IDs))
	}
	if c.CompletionWrite.Revision != 0 &&
		(c.CompletionWrite.Session == "" || c.CompletionWrite.Session != c.Session ||
			c.CompletionWrite.Session != storedClaim.Session ||
			c.CompletionWrite.Revision != storedClaim.WorkRevision || c.CompletionWrite.Revision != revision ||
			!held.PhaseAssignment || held.PhaseAssignmentRevision != c.CompletionWrite.Revision ||
			held.Generation != c.CompletionWrite.Generation || held.Phase != c.CompletionWrite.Phase ||
			held.PlanTask != c.CompletionWrite.PlanTask || held.PhaseAssignmentEntry != c.CompletionWrite.Entry) {
		c.CompletionWrite = PhaseCompletion{}
	}
	s.mu.Unlock()
	over, err := s.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.CompletionWrite.Revision != 0 {
		stored := s.claims[c.Token]
		stored.CompletedPhase = c.CompletionWrite
		s.claims[c.Token] = stored
	}
	delete(s.deliveries, c.Token)
	s.writes = append(s.writes, "retire "+deliveryID)
	return over, nil
}

func (s *memStore) MarkDeliveryRan(_ context.Context, token claim.Token, deliveryID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, method := range []string{"MarkDeliveryRan", "PutDelivery"} {
		if err := s.failures[method]; err != nil {
			return err
		}
	}
	held, ok := s.deliveries[token]
	switch {
	case !ok:
		return fmt.Errorf("mark delivery %s ran on %s: %w", deliveryID, token, ErrNoSuchDelivery)
	case held.ID != deliveryID:
		return fmt.Errorf("mark delivery %s ran on %s: the row holds delivery %s: %w", deliveryID, token, held.ID, ErrOtherDelivery)
	}
	held.Ran = true
	s.deliveries[token] = held
	s.writes = append(s.writes, "ran "+deliveryID)
	return nil
}

func (s *memStore) PutClaimStep(_ context.Context, token claim.Token, step StepRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["PutClaimStep"]; err != nil {
		return false, err
	}
	c, known := s.claims[token]
	if !known {
		return false, nil
	}
	held := c.Step
	if !step.At.IsZero() && !held.At.IsZero() && step.At.Before(held.At) {
		return true, nil
	}
	if !step.At.IsZero() {
		held.At = step.At
	}
	if !step.TurnStartedAt.IsZero() {
		held.TurnStartedAt = step.TurnStartedAt
	}
	if step.CallID != "" {
		held.Tool, held.CallID = step.Tool, step.CallID
		held.ArgsBytes, held.ArgsHash = step.ArgsBytes, step.ArgsHash
		held.StartedAt, held.EndedAt = step.StartedAt, step.EndedAt
	}
	c.Step = held
	s.claims[token] = c
	return true, nil
}

func (s *memStore) reportActivity(token claim.Token, generation uint64, report ActivityReport) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, known := s.claims[token]
	if !known || c.Generation != generation {
		return false
	}
	if !c.ActivityAt.IsZero() && report.At.Before(c.ActivityAt) {
		if !report.Background && c.ActivityBackground && !c.ActivityBackgroundSince.IsZero() &&
			!c.ActivityBackgroundSince.After(report.At) {
			c.ActivityBackgroundSince = c.ActivityAt
			s.claims[token] = c
		}
		return true
	}
	since := time.Time{}
	if report.Background {
		since = report.At
		if c.ActivityBackground && !c.ActivityBackgroundSince.IsZero() {
			since = c.ActivityBackgroundSince
		} else if c.ActivityBackground {
			since = c.ActivityAt
		}
	}
	c.ActivityAt, c.ActivityBackground, c.ActivityKinds = report.At, report.Background, slices.Clone(report.Kinds)
	c.ActivityBackgroundSince = since
	s.claims[token] = c
	return true
}

func (s *memStore) ClaimActivity(_ context.Context, token claim.Token, generation uint64) (ActivityReport, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["ClaimActivity"]; err != nil {
		return ActivityReport{}, false, err
	}
	c, known := s.claims[token]
	if !known || c.Generation != generation || c.ActivityAt.IsZero() {
		return ActivityReport{}, false, nil
	}
	return ActivityReport{At: c.ActivityAt, Background: c.ActivityBackground, BackgroundSince: c.ActivityBackgroundSince,
		Kinds: slices.Clone(c.ActivityKinds)}, true, nil
}

func (s *memStore) step(token claim.Token) StepRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claims[token].Step
}

func (s *memStore) fail(method string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[method] = err
}

func (s *memStore) load(token claim.Token) Claim {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(token)
}

func (s *memStore) loadLocked(token claim.Token) Claim {
	c := copyClaim(s.claims[token])
	if d, ok := s.deliveries[token]; ok {
		c.Pending = &d
	}
	return c
}

func (s *memStore) ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error) {
	if err := s.stopIfNamed(ctx, "ReadClaim"); err != nil {
		return Claim{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["ReadClaim"]; err != nil {
		return Claim{}, false, err
	}
	if _, held := s.claims[token]; !held {
		return Claim{}, false, nil
	}
	return s.loadLocked(token), true, nil
}

func (s *memStore) delivery(token claim.Token) (Delivery, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.deliveries[token]
	return d, ok
}

func (s *memStore) lastConfirmed(token claim.Token) (Delivery, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.confirmed[token]
	return d, ok
}

func (s *memStore) deliveryLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.writes...)
}

func (s *memStore) history() []Claim {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Claim(nil), s.puts...)
}

type testSpecs struct {
	err        error
	mu         sync.Mutex
	claims     []Claim
	repository ghrepo.Repository
	reviewHead string
	model      string
	planRole   bool
}

func (s *testSpecs) SpawnSpec(_ context.Context, c Claim) (runtime.SpawnSpec, error) {
	s.mu.Lock()
	s.claims = append(s.claims, copyClaim(c))
	repository, head, model, planRole := s.repository, s.reviewHead, s.model, s.planRole
	s.mu.Unlock()
	if s.err != nil {
		return runtime.SpawnSpec{}, s.err
	}
	return runtime.SpawnSpec{
		Env:        map[string]string{"LEGION_ISSUE": c.Issue},
		Repository: repository,
		ReviewHead: head,
		Model:      model,
		PlanRole:   planRole,
	}, nil
}

func (s *testSpecs) runsPlanRole(model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.model, s.planRole = model, true
}

func (s *testSpecs) names(repository ghrepo.Repository) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repository = repository
}

func (s *testSpecs) setReviewHead(head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reviewHead = head
}

func (s *testSpecs) last(t *testing.T) Claim {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.claims) == 0 {
		t.Fatal("no launch was built")
	}
	return s.claims[len(s.claims)-1]
}

type logBuffer struct {
	testlog.Buffer
}

func (b *logBuffer) lines(fragments ...string) []string {
	var matched []string
	for _, line := range strings.Split(b.String(), "\n") {
		all := line != ""
		for _, fragment := range fragments {
			all = all && strings.Contains(line, fragment)
		}
		if all {
			matched = append(matched, line)
		}
	}
	return matched
}

type loggedRecord struct {
	level   slog.Level
	message string
	attrs   []slog.Attr
}

func (r loggedRecord) attr(key string) (slog.Value, bool) {
	for _, a := range r.attrs {
		if a.Key == key {
			return a.Value, true
		}
	}
	return slog.Value{}, false
}

type logRecords struct {
	mu   sync.Mutex
	kept []loggedRecord
}

func (l *logRecords) of(message string) []loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var matched []loggedRecord
	for _, r := range l.kept {
		if r.message == message {
			matched = append(matched, r)
		}
	}
	return matched
}

func (l *logRecords) since(from int) []loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.kept[from:])
}

func (l *logRecords) levels(message string) []slog.Level {
	var got []slog.Level
	for _, r := range l.of(message) {
		got = append(got, r.level)
	}
	return got
}

func (l *logRecords) add(r loggedRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kept = append(l.kept, r)
}

type logRecorder struct {
	slog.Handler
	records *logRecords
	attrs   []slog.Attr
	groups  []string
}

func (h logRecorder) Handle(ctx context.Context, r slog.Record) error {
	attrs := slices.Clone(h.attrs)
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, qualify(h.groups, a))
		return true
	})
	h.records.add(loggedRecord{level: r.Level, message: r.Message, attrs: attrs})
	return h.Handler.Handle(ctx, r)
}

func (h logRecorder) WithAttrs(attrs []slog.Attr) slog.Handler {
	kept := slices.Clone(h.attrs)
	for _, a := range attrs {
		kept = append(kept, qualify(h.groups, a))
	}
	h.attrs, h.Handler = kept, h.Handler.WithAttrs(attrs)
	return h
}

func (h logRecorder) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	h.groups, h.Handler = append(slices.Clone(h.groups), name), h.Handler.WithGroup(name)
	return h
}

func qualify(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		return a
	}
	a.Key = strings.Join(append(slices.Clone(groups), a.Key), ".")
	return a
}

type harness struct {
	t       *testing.T
	ctx     context.Context
	cancel  context.CancelFunc
	token   claim.Token
	rt      *fake.Runtime
	conns   *fake.Conns
	conn    *fake.Conn
	store   *memStore
	clock   *fakeClock
	specs   *testSpecs
	logs    *logBuffer
	records *logRecords
	deps    Deps
	m       *Machine
	pace    func(*Deps)
}

func testLimits() Limits { return Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2} }

func testTimeouts() Timeouts {
	return Timeouts{
		Boot:                  testBoot,
		RegistrationIntervals: intervals,
		RPC:                   testRPC,
		Probe:                 testProbe,
		Stop:                  testStop,
		LaunchBackoff:         testLaunchBackoff,
	}
}

func queuedClaim() Claim {
	return Claim{
		Token:   testToken,
		Project: "legion",
		Tree:    "LEGION-208",
		Issue:   "LEGION-209",
		Role:    claim.RoleImplementer,
		State:   StateQueued,
	}
}

const testerToken claim.Token = "legion-LEGION-209-tester"

func testerClaim() Claim {
	return Claim{
		Token:   testerToken,
		Project: "legion",
		Tree:    "LEGION-208",
		Issue:   "LEGION-209",
		Role:    claim.RoleTester,
		State:   StateQueued,
	}
}

func controllerClaim() Claim {
	return Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
}

func rootClaim() Claim {
	return Claim{
		Token:   rootToken,
		Project: "legion",
		Tree:    "LEGION-208",
		Issue:   "LEGION-208",
		Role:    claim.RoleArchitect,
		State:   StateQueued,
	}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessOf(t, queuedClaim())
}

func newHarnessOf(t *testing.T, c Claim) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func newBareHarness(t *testing.T) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h := &harness{
		t:       t,
		ctx:     ctx,
		cancel:  cancel,
		token:   testToken,
		rt:      fake.NewRuntime(),
		conns:   fake.NewConns(),
		conn:    fake.NewConn(),
		store:   newMemStore(),
		clock:   newFakeClock(),
		specs:   &testSpecs{},
		logs:    &logBuffer{},
		records: &logRecords{},
	}
	h.rt.Now = h.clock.Now
	h.deps = Deps{
		Runtime:       h.rt,
		Conns:         h.conns,
		Store:         h.store,
		ClaimActivity: h.store.ClaimActivity,
		Specs:         h.specs,
		Clock:         h.clock,
		Log: slog.New(logRecorder{
			Handler: slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}),
			records: h.records,
		}),
		Limits:         testLimits(),
		Timeouts:       testTimeouts(),
		PluginContract: 24,
		RefreshGate:    NewRefreshGate(0),
	}
	return h
}

func (h *harness) shutdown() { h.cancel() }

func (h *harness) stopIn(method string) {
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	h.store.stopIn, h.store.stop = method, h.shutdown
}

func wantStoreFailureLine(t *testing.T, h *harness, lines storeFailureLines, level slog.Level, stopped bool) {
	t.Helper()
	want, other := lines.failed, lines.stopped
	if stopped {
		want, other, level = lines.stopped, lines.failed, slog.LevelInfo
	}
	if got := h.records.of(want); len(got) != 1 || got[0].level != level {
		t.Fatalf("lines %q = %+v, want one at %s; log:\n%s", want, got, level, h.logs.String())
	}
	if other != want {
		if got := h.records.of(other); len(got) != 0 {
			t.Fatalf("the failure was also logged under %q: %+v", other, got)
		}
	}
}

func (h *harness) start(c Claim) {
	h.t.Helper()
	m, err := NewMachine(h.ctx, h.deps, c)
	if err != nil {
		h.t.Fatalf("new machine: %v", err)
	}
	h.m = m
}

func (h *harness) restart() {
	h.t.Helper()
	h.settle(h.m)
	h.clock.dropAll()
	if h.pace != nil {
		h.pace(&h.deps)
	}
	h.start(h.store.load(h.token))
}

func (h *harness) handle(ev Event) error {
	return h.post(ev, true)
}

func (h *harness) handleQuiet(ev Event) error {
	return h.post(ev, false)
}

func (h *harness) post(ev Event, result bool) error {
	ran := ""
	if _, ending := ev.(StreamTurnEnd); ending && result {
		ran = h.promptInTurn()
	}
	err := h.m.Handle(h.ctx, ev)
	h.settle(h.m)
	if ran != "" {
		err = errors.Join(err, h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: ran, AgentInvoked: true}))
		h.settle(h.m)
	}
	return err
}

const helperBound = 30 * time.Second

func helperWait(t *testing.T) time.Duration {
	return testwait.Bounded(t, helperBound, time.Second)
}

func (h *harness) settle(m *Machine) {
	h.t.Helper()
	done := make(chan struct{})
	go func() {
		m.Wait()
		close(done)
	}()
	testwait.ReceiveWithin(h.t, helperWait(h.t), "the end of the decisions of "+string(m.View().Claim.Token),
		"a decision of the machine has not ended", done)
}

func (h *harness) claimOf(m *Machine) Claim {
	h.t.Helper()
	read := make(chan Claim, 1)
	go func() { read <- m.Claim() }()
	return testwait.ReceiveWithin(h.t, helperWait(h.t), string(m.View().Claim.Token)+"'s claim, read through its machine's lock",
		"a decision of the machine has not ended", read)
}

func (h *harness) promptInTurn() string {
	conn, ok := h.conns.Conn(h.token)
	if !ok {
		return ""
	}
	reporter, ok := conn.(interface{ TakePromptResult() (string, bool) })
	if !ok {
		return ""
	}
	delivery, _ := reporter.TakePromptResult()
	h.m.mu.Lock()
	held := h.m.outstandingPrompt(delivery)
	h.m.mu.Unlock()
	if !held {
		return ""
	}
	return delivery
}

func (h *harness) outstanding() []string {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if o := h.m.outstanding; o != nil {
		return []string{o.id}
	}
	return nil
}

func (h *harness) must(ev Event) {
	h.t.Helper()
	if err := h.handle(ev); err != nil {
		h.t.Fatalf("handle %T: %v", ev, err)
	}
}

func (h *harness) mustQuiet(ev Event) {
	h.t.Helper()
	if err := h.handleQuiet(ev); err != nil {
		h.t.Fatalf("handle %T: %v", ev, err)
	}
}

func (h *harness) handleWithoutPanic(ev Event) error {
	h.t.Helper()
	defer func() {
		if r := recover(); r != nil {
			h.t.Fatalf("%T panicked the machine: %v", ev, r)
		}
	}()
	return h.handle(ev)
}

func (h *harness) advance(d time.Duration) {
	h.t.Helper()
	h.clock.Advance(d)
	h.settle(h.m)
}

func (h *harness) claim() Claim {
	h.t.Helper()
	return h.claimOf(h.m)
}

func (h *harness) state() ClaimState {
	h.t.Helper()
	return h.claimOf(h.m).State
}

func (h *harness) wantState(want ClaimState) {
	h.t.Helper()
	if got := h.state(); got != want {
		h.t.Fatalf("state = %s, want %s", got, want)
	}
}

func (h *harness) locator() runtime.Locator {
	h.t.Helper()
	loc := h.claim().Locator
	if loc == nil {
		h.t.Fatal("the claim has no locator")
	}
	return *loc
}

func (h *harness) generation() uint64 { return h.claim().Generation }

func (h *harness) observe(kind runtime.ObservationKind) {
	h.t.Helper()
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: kind, At: h.clock.Now()}})
}

func (h *harness) prompts() []fake.Prompt { return h.conn.Prompts() }

func (h *harness) wantPrompts(n int) []fake.Prompt {
	h.t.Helper()
	prompts := h.prompts()
	if len(prompts) != n {
		h.t.Fatalf("prompts sent = %d (%+v), want %d", len(prompts), prompts, n)
	}
	return prompts
}

func (h *harness) pending() Delivery {
	h.t.Helper()
	p := h.claim().Pending
	if p == nil {
		h.t.Fatal("the claim has no pending delivery")
	}
	return *p
}

func (h *harness) budgets() Budgets { return h.claim().Budgets }

func (h *harness) wantBudgets(want Budgets) {
	h.t.Helper()
	if got := h.budgets(); got != want {
		h.t.Fatalf("budgets = %+v, want %+v", got, want)
	}
}

func (h *harness) wantFailure(cause FailureCause, detail string, since time.Time) {
	h.t.Helper()
	got := h.claim()
	if got.FailureCause == cause && strings.Contains(got.Failure, detail) &&
		!got.FailedAt.Before(since) && !got.FailedAt.After(h.clock.Now()) {
		return
	}
	h.t.Fatalf("the claim carries cause %q, failure %q and failed at %s; want cause %q, a failure naming %q, and a failure between %s and %s",
		got.FailureCause, got.Failure, got.FailedAt, cause, detail, since, h.clock.Now())
}

func (h *harness) wantNoFailure() {
	h.t.Helper()
	if got := h.claim(); got.FailureCause != "" || got.Failure != "" || !got.FailedAt.IsZero() {
		h.t.Fatalf("the claim carries cause %q, failure %q and failed at %s, want no record of a failure",
			got.FailureCause, got.Failure, got.FailedAt)
	}
}

func (h *harness) calls(method string) []fake.Call { return h.rt.CallsOf(method) }

func (h *harness) wantCalls(method string, n int) []fake.Call {
	h.t.Helper()
	calls := h.calls(method)
	if len(calls) != n {
		h.t.Fatalf("%s calls = %d, want %d (all calls: %v)", method, len(calls), n, h.rt.Methods())
	}
	return calls
}

func (h *harness) launch() {
	h.t.Helper()
	h.must(RequestSpawn{Claim: h.token})
	h.wantState(StateLaunching)
}

// connect registers the claim's connection and sends the shim's hello. The harness's shim numbers
// its turn ends, as this release's shim does; a test of a shim from before numbered turn ends
// sends its own hello.
func (h *harness) connect() {
	h.t.Helper()
	h.conns.Register(h.token, h.conn)
	h.must(StreamHello{Claim: h.token, Generation: h.generation(), TurnEnds: true})
}

func (h *harness) register() {
	h.t.Helper()
	h.must(RequestRegister{
		Claim:          h.token,
		Generation:     h.generation(),
		Session:        session,
		SessionFile:    sessionFile,
		CapabilityHash: []byte("capability"),
		PluginContract: h.deps.PluginContract,
	})
}

func (h *harness) ready() {
	h.t.Helper()
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
}

func (h *harness) relaunched() {
	h.t.Helper()
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	h.ready()
}

func (h *harness) reach(state ClaimState) {
	h.t.Helper()
	steps := []ClaimState{StateQueued, StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle}
	from, target := slices.Index(steps, h.state()), slices.Index(steps, state)
	if from < 0 || target < from {
		h.t.Fatalf("reach: no walk from %s to %s", h.state(), state)
	}
	for _, step := range steps[from+1 : target+1] {
		switch step {
		case StateLaunching:
			h.launch()
		case StateShimConnected:
			h.connect()
		case StateRegistered:
			h.register()
		case StateReady:
			h.ready()
		case StateWorking:
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
			h.must(StreamTurnStart{Claim: h.token})
		case StateIdle:
			h.must(StreamTurnEnd{Claim: h.token})
		}
		h.wantState(step)
	}
}

func (h *harness) ended() {
	h.t.Helper()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)
}

type gatedConn struct {
	*fake.Conn
	entered chan string
	release chan struct{}
	mu      sync.Mutex
	sends   []runtime.Send
}

func newGatedConn() *gatedConn {
	return &gatedConn{Conn: fake.NewConn(), entered: make(chan string, 8), release: make(chan struct{}, 8)}
}

func (g *gatedConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	g.mu.Lock()
	g.sends = append(g.sends, send)
	g.mu.Unlock()
	g.entered <- send.Delivery
	select {
	case <-g.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return g.Conn.Prompt(ctx, send, message)
}

func (g *gatedConn) lastSend() runtime.Send {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sends[len(g.sends)-1]
}

func (h *harness) sweepEvent() RuntimeObservation {
	return RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}
}

func (h *harness) sendGated(start Event) (gated *gatedConn, delivery, send string) {
	h.t.Helper()
	gated = newGatedConn()
	h.conns.Register(h.token, gated)
	if err := h.m.Handle(h.ctx, start); err != nil {
		h.t.Fatalf("handle %T: %v", start, err)
	}
	delivery = waitFor(h.t, "the send", gated.entered)
	return gated, delivery, gated.lastSend().ID
}

func (h *harness) releaseSend(gated *gatedConn) {
	h.t.Helper()
	gated.release <- struct{}{}
	testwait.Returns(h.t, "the machine's decisions in flight to end", h.m.Wait)
}

type gatedRuntime struct {
	*fake.Runtime
	entered chan struct{}
	release chan struct{}
}

func (g *gatedRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	g.entered <- struct{}{}
	<-g.release
	return g.Runtime.Stop(ctx, loc)
}

type gatedResume struct {
	*fake.Runtime
	entered chan struct{}
	release chan struct{}
}

func (g *gatedResume) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	g.entered <- struct{}{}
	<-g.release
	return g.Runtime.Resume(ctx, prev, spec)
}

type gatedSpawn struct {
	*fake.Runtime
	entered chan struct{}
	release chan struct{}
}

func (g *gatedSpawn) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	g.entered <- struct{}{}
	select {
	case <-g.release:
	case <-ctx.Done():
		return runtime.Locator{}, ctx.Err()
	}
	return g.Runtime.Spawn(ctx, spec)
}

func waitFor(t *testing.T, what string, ch <-chan string) string {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return ""
	}
}

var errBoom = errors.New("boom")

func promptRefusal(reason string) error {
	return fmt.Errorf("worker-stream: %s refused prompt: %s: %w", testToken, reason, runtime.ErrPromptRefused)
}

const providerRefusal = "the model provider refused the request: the organization's rate limit was " +
	"exceeded after 31m of retries"

func readyPhaseHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	return h
}

type fakeEnroller struct {
	mu          sync.Mutex
	enrollments []PodEnrollment
	revoked     []string
	enrollErr   error
	revokeErr   error
	revokeFails int
	calls       int
	next        int
	now         func() time.Time
	carried     map[string][]CarriedEnrollment
	carriedErr  error
	asked       [][]string
}

func (f *fakeEnroller) Carried(_ context.Context, sessionIDs []string) ([]CarriedEnrollment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, slices.Clone(sessionIDs))
	if f.carriedErr != nil {
		return nil, f.carriedErr
	}
	answer := []CarriedEnrollment{}
	for _, id := range sessionIDs {
		answer = append(answer, f.carried[id]...)
	}
	return answer, nil
}

func (f *fakeEnroller) carry(c CarriedEnrollment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.carried == nil {
		f.carried = map[string][]CarriedEnrollment{}
	}
	f.carried[c.SessionID] = append(f.carried[c.SessionID], c)
}

func (f *fakeEnroller) endCarry(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.carried, sessionID)
}

func (f *fakeEnroller) askedCarried() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func (f *fakeEnroller) Enroll(_ context.Context, e PodEnrollment) (EnrollmentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enrollErr != nil {
		return EnrollmentResult{Refused: true}, f.enrollErr
	}
	expires, ok := tokenExpiry(e.PodToken)
	switch {
	case !ok:
		return EnrollmentResult{Refused: true}, permanentErr{"broker answered 403 POD_IDENTITY_MISMATCH: the projected token does not identify this pod"}
	case !expires.After(f.now()):
		return EnrollmentResult{Refused: true}, expiredTokenErr{"broker answered 403 POD_TOKEN_EXPIRED: the projected token has expired (oidc: token expired at " + expires.UTC().Format(time.RFC3339) + ")"}
	}
	f.enrollments = append(f.enrollments, e)
	f.next++
	return EnrollmentResult{ID: fmt.Sprintf("enr-%d", f.next), Created: true}, nil
}

func (f *fakeEnroller) Revoke(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.revokeFails > 0 {
		f.revokeFails--
		return errors.New("broker unreachable")
	}
	if f.revokeErr != nil {
		return f.revokeErr
	}
	f.revoked = append(f.revoked, id)
	return nil
}

func (f *fakeEnroller) enrolled() []PodEnrollment {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.enrollments)
}

func (f *fakeEnroller) revocations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.revoked)
}

func (f *fakeEnroller) revokeCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type permanentErr struct{ msg string }

func (e permanentErr) Error() string   { return e.msg }
func (e permanentErr) Permanent() bool { return true }

func podToken(expires time.Time) string {
	payload, err := json.Marshal(struct {
		Exp int64 `json:"exp"`
	}{expires.Unix()})
	if err != nil {
		panic(err)
	}
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func tokenExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp == 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}

var testIdentity = &AgentSecretsIdentity{Thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs", PodToken: podToken(epoch.Add(time.Hour))}

func (h *harness) withSecrets() *fakeEnroller {
	h.t.Helper()
	f := &fakeEnroller{now: h.clock.Now}
	h.deps.Secrets = f
	h.deps.EnrollmentReceipt = h.store.recordEnrollment
	h.start(h.store.load(h.token))
	return f
}

func (h *harness) helloWithIdentity() {
	h.t.Helper()
	h.helloWithToken(testIdentity.PodToken)
}

func (h *harness) helloWithToken(token string) {
	h.t.Helper()
	h.conns.Register(h.token, h.conn)
	h.must(StreamHello{Claim: h.token, Generation: h.generation(), AgentSecrets: &AgentSecretsIdentity{Thumbprint: testIdentity.Thumbprint, PodToken: token}})
}

func (h *harness) exit() {
	h.t.Helper()
	h.must(RequestExit{Claim: h.token, Generation: h.generation(), Session: session, Reason: "done"})
}
