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

// fakeClock is time that moves only when the test says so. Advance fires every timer that falls
// due, in deadline order, synchronously and outside the clock's lock — a timer's callback is a
// machine's Handle, which may arm the next timer.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
	armed  int
	// slept is every wait a machine asked to Sleep, in order.
	slept []time.Duration
	// advancing is how many Advance calls are moving the clock now, and stood is signalled each
	// time one ends and each time a posted function returns; posted is how many functions
	// whenStill posted that have not returned yet, whether they wait for the clock to stand still
	// or run; settling is how many moves wait for them (settlePosts).
	advancing int
	stood     *sync.Cond
	posted    int
	settling  int
}

// Sleep records d and returns at once, with ctx's error when it has ended: a machine's wait costs
// the test nothing, and the test reads what it waited.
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

// setNow moves the clock forward to at without firing unrelated machine timers. Hand-fired
// registration timers use this so the client's limiter sees the timer's elapsed wait.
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

// armLocked arms f for at, or for the clock's own time when at has passed: Advance sets the clock
// to each timer's moment as it fires it, so a timer left at a passed moment would move the clock
// back. The caller holds mu.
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

// postsSettleBound is the most of the wall clock a move waits for the functions whenStill posted
// to return (settlePosts). A posted decision that waits for something the test gives only after
// the move would wait for ever; past this bound the move panics, naming the count, rather than
// hang the test binary.
const postsSettleBound = 30 * time.Second

// Advance moves time forward by d, firing what falls due on the way. A move that begins with the
// clock standing still first lets every function whenStill posted run to its end (settlePosts), so
// what a grant's decision arms is armed before the clock moves, and the move fires it exactly
// when it is due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.settlePosts()
	until := c.now.Add(d)
	c.advancing++
	c.mu.Unlock()
	// A callback that ends its goroutine (t.Fatal) still leaves the clock standing.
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

// settlePosts waits, where no Advance moves the clock, until every function whenStill posted has
// returned: a grant the gate made before this move reaches its machine, and the decision it
// starts ends, before the clock moves. A move begun while another runs, on any goroutine, waits
// for none: what it would wait for waits for the running move to end. So a posted function must
// not move the clock itself; the bound below turns one that does into a panic. Called with mu
// held.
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

// whenStill runs f on a goroutine of its own once no Advance is moving the clock: podHarness's
// post of the gate's grants (PodStarts.post). The next move waits for f to return (settlePosts).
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
		// Lowered however f ends, its goroutine's end (t.Fatal off the test goroutine) included,
		// so the next move does not wait the bound for a function that will never return.
		defer func() {
			c.mu.Lock()
			c.posted--
			c.stood.Broadcast()
			c.mu.Unlock()
		}()
		f()
	}()
}

// waitingPosts is how many functions whenStill posted have not returned yet.
func (c *fakeClock) waitingPosts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.posted
}

// dropAll is every armed timer dying with the process that armed it.
func (c *fakeClock) dropAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, timer := range c.timers {
		timer.stopped = true
	}
}

// Live is how many timers are armed and neither fired nor stopped.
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

// memStore is the store as a double: what was written, in order, and a way to fail a write.
type memStore struct {
	mu         sync.Mutex
	claims     map[claim.Token]Claim
	deliveries map[claim.Token]Delivery
	// confirmed is the last write of each claim's delivery that held a confirmation, kept after the
	// delivery's retirement so a test can read what that confirmation credited (lastConfirmed).
	confirmed map[claim.Token]Delivery
	puts      []Claim
	// writes is each write, mark and retirement of a pending delivery, in order (deliveryLog).
	writes   []string
	failures map[string]error
	// onPut, when set, runs on every PutClaim before it is recorded.
	onPut func(Claim)
	// holds is the claim each name of a session is held for, as the store's claim_sessions table
	// keeps it (HoldSessions); every claim of a harness is of one project.
	holds map[Hold]claim.Token
	// issueStatus is the status each issue's record holds (the issues table's status), by issue
	// key; an issue it holds none of has no record.
	issueStatus map[string]string
	// backlogged is each issue Dispatch backlog stops (TryFacts.Backlogged), by issue key.
	backlogged map[string]bool
	tryToken   claim.Token
	tryFacts   TryFacts
	// left is each issue a test moved out of the workflow for good (leaveWorkflow), true, or back
	// into it (returnToWorkflow), false: the status the store's claims_over reads of the issue. A
	// claim write of such an issue leaves the row's over mark as the store's trigger computes it,
	// queued with its issue out (claims_over_follows_state). A write of a claim of any other issue
	// keeps the mark the claim carries. Each claim write answers the mark it left on the row, as the
	// store's putClaim does.
	left map[string]bool
}

func newMemStore() *memStore {
	return &memStore{
		claims:      map[claim.Token]Claim{},
		deliveries:  map[claim.Token]Delivery{},
		confirmed:   map[claim.Token]Delivery{},
		failures:    map[string]error{},
		holds:       map[Hold]claim.Token{},
		issueStatus: map[string]string{},
		backlogged:  map[string]bool{},
		left:        map[string]bool{},
	}
}

// setIssueStatus writes status as issue's record's status, as a person's move of the issue in
// Dispatch reaches the record.
func (s *memStore) setIssueStatus(issue, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issueStatus[issue] = status
}

// setIssueBacklogged has Dispatch backlog stop issue, as a person's move of it into backlog
// reaches the record: its status stays as it was.
func (s *memStore) setIssueBacklogged(issue string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backlogged[issue] = true
}

// AdmitTry answers the row held for token and the status and backlog of that row's issue, or the
// error a test injected (fail("AdmitTry")).
func (s *memStore) AdmitTry(_ context.Context, token claim.Token) (TryFacts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["AdmitTry"]; err != nil {
		return TryFacts{}, err
	}
	row := s.claims[token]
	facts := TryFactsOf(row)
	facts.IssueStatus, facts.Backlogged = s.issueStatus[row.Issue], s.backlogged[row.Issue]
	s.tryToken, s.tryFacts = token, facts
	return facts, nil
}

func (s *memStore) lastTry(token claim.Token) (TryFacts, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tryFacts, s.tryToken == token
}

// leftWorkflow is the harness's Deps.LeftWorkflow: the four statuses that take an issue out of
// the workflow (record.OutOfWorkflowStatuses, which this package does not import).
func leftWorkflow(status string) bool {
	return slices.Contains([]string{"triage", "icebox", "backlog", "done"}, status)
}

// HoldSessions is the store's: the first claim to record a name holds it, all of one call's names
// or none, a call whose new names take the claim past MaxHeldNamesPerClaim records none, and the
// answer about a name never changes after. Every claim of a harness is of one project. A call on a
// context already cancelled answers its error and holds nothing, as a query of Postgres does.
func (s *memStore) HoldSessions(ctx context.Context, _ string, token claim.Token, holds []Hold) ([]claim.Token, error) {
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

// ClaimHolds is the store's.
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

// ReleaseHolds is the store's one transaction: it writes c and deletes every one of holds held
// for c's claim, and answers the names it deleted, in kind and then name order, and the over mark
// the claim write left. A claim write the store refuses (fail("PutClaim")) frees nothing, as the
// store's rollback does.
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

// fillHolds holds n session ids of earlier sessions for token, to bring it toward the cap.
func (s *memStore) fillHolds(token claim.Token, n int) {
	for i := range n {
		s.setHold(sessionID(fmt.Sprintf("ses_earlier_%d", i)), token)
	}
}

// heldBy is how many names the store holds for token.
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

// setHold records holder as h's, as an operator settling a held-for-none name or a migration
// does, under the store's lock so it may run while a machine does.
func (s *memStore) setHold(h Hold, holder claim.Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holds[h] = holder
}

// holdOf is the claim h is held for, and whether any is.
func (s *memStore) holdOf(h Hold) (claim.Token, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	holder, held := s.holds[h]
	return holder, held
}

// sessionID is the hold of a session id.
func sessionID(id string) Hold { return Hold{Kind: HoldSessionID, Name: id} }

func (s *memStore) PutClaim(_ context.Context, c Claim) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["PutClaim"]; err != nil {
		return false, err
	}
	if s.onPut != nil {
		s.onPut(c)
	}
	c = copyClaim(c)
	c.Pending = nil
	// The step columns are PutClaimStep's alone, as they are in the store (store's putClaim): a
	// machine's write carries whatever its in-memory claim last read, and a step recorded since
	// that read must survive it.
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
	// So are the five activity columns PutClaimActivity's (reportActivity), with the store's one
	// exception: a write that moves the generation is a launch, and it clears them, as an insert
	// leaves them at their defaults.
	c.ActivityAt, c.ActivityBackground, c.ActivityKinds, c.ActivityNextReminderAt = time.Time{}, false, nil, time.Time{}
	c.ActivityBackgroundSince = time.Time{}
	if stored && held.Generation == c.Generation {
		c.ActivityAt, c.ActivityBackground = held.ActivityAt, held.ActivityBackground
		c.ActivityKinds, c.ActivityNextReminderAt = slices.Clone(held.ActivityKinds), held.ActivityNextReminderAt
		c.ActivityBackgroundSince = held.ActivityBackgroundSince
	}
	// So is the message mark the store's own (markMessage), which a write never sets, as the store's
	// putClaim keeps it, but for the move into queued from another state, which clears it: the
	// claim's session ended (store.PutClaim's message_mark_at).
	c.MessageMarkAt = time.Time{}
	if stored && (c.State != StateQueued || held.State == StateQueued) {
		c.MessageMarkAt = held.MessageMarkAt
	}
	if left, moved := s.left[c.Issue]; moved {
		c.Over = c.State == StateQueued && left
	}
	s.claims[c.Token] = c
	s.puts = append(s.puts, c)
	return c.Over, nil
}

// markMessage is the store's mark of token's claim for a message that has waited since at, by the
// rule store.MarkClaimMessageTx keeps, and the mark it answers: the mark it wrote, or else the mark
// that stands. A token of no claim takes none, and at replaces a mark the role
// has worked past and never an earlier one that stands.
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

// markMessage is the daemon's mark of m's claim for a message that has waited since at: the store's
// write of the mark (store.MarkClaimMessage), then, where the store answers a mark, the
// MessageMarked the daemon posts with that answer once the write has committed.
func (h *harness) markMessage(m *Machine, at time.Time) {
	h.t.Helper()
	token := m.Claim().Token
	if mark := h.store.markMessage(token, at); !mark.IsZero() {
		h.mustPostTo(m, MessageMarked{Claim: token, At: mark})
	}
}

// AdmitClaim is the store's admission (Store.AdmitClaim): the claim written as PutClaim writes it,
// answered with the over mark the write left on its row and the message mark its row holds after
// the write, as the store answers them: the write keeps or ends the row's mark by its own rule
// (PutClaim) and never sets it from c.
func (s *memStore) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	s.mu.Lock()
	err := s.failures["AdmitClaim"]
	s.mu.Unlock()
	if err != nil {
		return Claim{}, err
	}
	over, err := s.PutClaim(ctx, c)
	if err != nil {
		return Claim{}, err
	}
	c.Over, c.MessageMarkAt = over, s.load(c.Token).MessageMarkAt
	return c, nil
}

// leaveWorkflow moves issue out of the workflow for good, as a write of its status done, triage or
// icebox does, and returnToWorkflow moves it back in. The store's trigger moves the over mark of
// each stored claim of the issue in that same write (issues_status_moves_claims_over), and each
// later claim write of it leaves the mark claims_over computes (PutClaim). Neither tells a
// machine: the daemon's OverMoved does.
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

func (s *memStore) CheckLaunch(context.Context, Claim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failures["CheckLaunch"]
}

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
	s.deliveries[token] = d
	if !d.ConfirmedAt.IsZero() {
		s.confirmed[token] = d
	}
	s.writes = append(s.writes, "put "+d.ID)
	return nil
}

// PutClaimAndDelivery is the store's one transaction: a failure injected on either write leaves
// both unwritten, which is what the machine relies on. It answers the over mark the claim write
// left.
func (s *memStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) (bool, error) {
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
	// The real store tells the two refusals of a delete that removed no row apart, because its
	// table is keyed on the claim: nothing stored under the claim is the retirement it has
	// already made, and a delivery stored under another id is a write of another delivery that
	// committed after its answer was lost.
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
	// The store writes the claim and the delete together; a failure injected on either leaves
	// both unwritten, as one transaction does.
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

// MarkDeliveryRan is the store's fenced mark of a prompt's clean result (Store.MarkDeliveryRan):
// it sets Ran on the delivery the claim's row holds under deliveryID and writes nothing else,
// refused ErrNoSuchDelivery where the row holds no delivery and ErrOtherDelivery where it holds one
// under another id, as the retirement is. A failure injected on the delivery's own write
// (fail("PutDelivery")) fails it too, as the one table both write.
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

// PutClaimStep is the store's narrow write of the step columns, with the rules the real one
// holds to (store.Store.PutClaimStep): a zero At records the call without moving the claim's
// last-step time, a zero TurnStartedAt leaves the stored turn start alone, an empty CallID
// carries no call and leaves the six call columns as they stand, and a step older than the one
// recorded is dropped whole. It writes nothing else of the claim, which is the property the
// machine relies on.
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

// reportActivity is a session's activity report reaching the store, with the rules the real one
// holds to (store.Store.PutClaimActivity): it is written onto the launch it names alone, so a
// report of a launch the claim has moved past is refused, and one older than the report recorded
// is dropped. A report of running work keeps the start of the stretch the recorded report is in,
// or starts one where the recorded report said nothing runs. A dropped report that says nothing
// runs, from inside the recorded stretch, moves the stretch's start to the recorded report's
// moment and nothing else. It answers whether the store holds the claim at that launch.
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

// ClaimActivity is the store's read of one launch's activity report (store.Store.ClaimActivity):
// the report of the launch the row records, and no report for any other launch or for a launch
// that has reported nothing.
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

// step is the record the store holds for token, as a claim read carries it back.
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

// load is the claim as a daemon start would read it back after a restart: the row and its delivery.
func (s *memStore) load(token claim.Token) Claim {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(token)
}

// loadLocked is load for a caller that holds mu.
func (s *memStore) loadLocked(token claim.Token) Claim {
	c := copyClaim(s.claims[token])
	if d, ok := s.deliveries[token]; ok {
		c.Pending = &d
	}
	return c
}

// ReadClaim is the store's read of one claim (Store.ReadClaim): the row and its delivery, as load
// reads them, false for a token no row holds, and the error a test injected (fail("ReadClaim")).
func (s *memStore) ReadClaim(_ context.Context, token claim.Token) (Claim, bool, error) {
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

// lastConfirmed is the last write of token's delivery that held a confirmation, kept after the
// delivery's retirement, and false where no such write was made.
func (s *memStore) lastConfirmed(token claim.Token) (Delivery, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.confirmed[token]
	return d, ok
}

// deliveryLog is every write, mark and retirement of a pending delivery, in order, as "put <id>",
// "ran <id>" and "retire <id>". A case reads it to see how a delivery ended: the real store
// releases what a delivery holds of a person's decisions in the delete alone (its
// releaseKeptDecisions), so a row overwritten in place by the next delivery leaves those rows held
// by an id that is gone, and a write under an id after its retirement is that fault.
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

// testSpecs answers every launch with the same environment, or with the error it was told to,
// names the repository it was told every launch works (none, until names), gives a reviewer the
// head it was told (runtime.SpawnSpec.ReviewHead, none until setReviewHead), and records the claim
// each launch was built for.
type testSpecs struct {
	err        error
	mu         sync.Mutex
	claims     []Claim
	repository ghrepo.Repository
	reviewHead string
}

func (s *testSpecs) SpawnSpec(_ context.Context, c Claim) (runtime.SpawnSpec, error) {
	s.mu.Lock()
	s.claims = append(s.claims, copyClaim(c))
	repository, head := s.repository, s.reviewHead
	s.mu.Unlock()
	if s.err != nil {
		return runtime.SpawnSpec{}, s.err
	}
	return runtime.SpawnSpec{
		Env:        map[string]string{"LEGION_ISSUE": c.Issue},
		Repository: repository,
		ReviewHead: head,
	}, nil
}

// names is a correction of the issue's repository: every launch built from here on names
// repository, as the daemon's own spec builder names the repository the issue's record holds at
// that launch.
func (s *testSpecs) names(repository ghrepo.Repository) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repository = repository
}

// setReviewHead is the head every launch built from here on gives a reviewer, as the daemon's own
// spec builder gives it the head the record holds for the issue's pull request at that launch.
func (s *testSpecs) setReviewHead(head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reviewHead = head
}

// last is the claim the latest launch was built for.
func (s *testSpecs) last(t *testing.T) Claim {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.claims) == 0 {
		t.Fatal("no launch was built")
	}
	return s.claims[len(s.claims)-1]
}

// logBuffer is a log handler's destination that tests read from.
type logBuffer struct {
	testlog.Buffer
}

// lines is every log line containing all of the fragments.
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

// loggedRecord is one record the recorder kept: what a reader of the log sees of it, with the
// attributes the logger itself carries folded in beside the ones the call site passed. A test
// reads a record rather than the text buffer where what it holds is the attribute's own value —
// a generation, a delivery, a level — rather than the shape the text handler renders it in.
type loggedRecord struct {
	level   slog.Level
	message string
	attrs   []slog.Attr
}

// attr is the value of one attribute by key, and whether the record carries that key at all. The
// second answer is what a test holds a line writing no key by means of, as a turn that is no
// task's writes no delivery.
func (r loggedRecord) attr(key string) (slog.Value, bool) {
	for _, a := range r.attrs {
		if a.Key == key {
			return a.Value, true
		}
	}
	return slog.Value{}, false
}

// logRecords is every record the machine's logger wrote, in order. It is the handler's
// destination, as logBuffer is the text handler's, and the two run side by side over the same
// logger: a test reads whichever answers its question.
type logRecords struct {
	mu   sync.Mutex
	kept []loggedRecord
}

// of is every record whose message is exactly message, in the order they were written. The match
// is the whole message, never a fragment, because the two turn lines and the two owed-write lines
// are pinned constants an operator and a production check read whole.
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

func (l *logRecords) add(r loggedRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kept = append(l.kept, r)
}

// logRecorder is the handler that keeps those records, wrapped around the text handler the tests
// that read lines use, so one logger feeds both and no test has to choose. It keeps what
// WithAttrs and WithGroup give it rather than dropping them, which is the whole reason it exists:
// the claim a machine's own logger carries (NewMachine) is an attribute of the logger, not of the
// call site, and a handler that forgot it would answer "which claim" with nothing.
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

// qualify is an attribute's key as the groups open around it name it, so an attribute written
// inside a group is read by the key the text handler printed it under rather than shadowing a
// bare one of the same name.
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
	// pace is the wake pacing the harness's machines are built with (pacedHarness), which a
	// restart builds afresh, as a restarted daemon builds its pacer anew (restart); nil for a
	// harness that set none, or set its own.
	pace func(*Deps)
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

// testerToken and testerClaim name the tester of the implementer's issue (queuedClaim).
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

// controllerClaim is the project controller's claim, queued: the controller role, its token, and no
// issue and no tree.
func controllerClaim() Claim {
	return Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
}

// rootClaim is the tree's root claim: the architect of the issue the tree is named for.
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

// newHarness is a machine over a queued claim the store already holds, as the spawn route would
// leave it.
func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessOf(t, queuedClaim())
}

// newHarnessOf is newHarness over the queued claim c; the walks drive c's token.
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
		Runtime: h.rt,
		Conns:   h.conns,
		Store:   h.store,
		// The store's read of a launch's activity report, which a let-go records the background
		// work it ended from (recordEnd); a test reports into it through reportActivity.
		ClaimActivity: h.store.ClaimActivity,
		Specs:         h.specs,
		Clock:         h.clock,
		// Both handlers over the one logger: the text buffer every test that reads lines uses,
		// and the recorder a test that reads an attribute's own value asks (logRecords.of).
		Log: slog.New(logRecorder{
			Handler: slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}),
			records: h.records,
		}),
		Limits:   testLimits(),
		Timeouts: testTimeouts(),
		// PluginContract matches the real daemon's (api.DaemonAPIVersion), which the register()
		// helper below records for every claim it brings up: a test exercising plugin staleness
		// overrides it (or posts a RequestRegister naming a different one) itself.
		PluginContract: 24,
		// The gate of a daemon that paces nothing, which grants every refresh: every Deps carries
		// one and none is nil, and a test that wants the lane bounded builds its own
		// (NewRefreshGate, gatedHarness).
		RefreshGate: NewRefreshGate(0),
		// The launch gate reads the issue's status through it (admitTry).
		LeftWorkflow: leftWorkflow,
	}
	return h
}

// shutdown cancels the machine's own context, as a stopping daemon does: every internally-armed
// timer's callback (arm, machine.go) calls Handle with this same context (NewMachine stores it as
// m.ctx), so a timer that fires after shutdown sees it already canceled, exactly as the real
// daemon's stop does.
func (h *harness) shutdown() { h.cancel() }

// start builds the machine over c, as a daemon does for a claim it created or loaded.
func (h *harness) start(c Claim) {
	h.t.Helper()
	m, err := NewMachine(h.ctx, h.deps, c)
	if err != nil {
		h.t.Fatalf("new machine: %v", err)
	}
	h.m = m
}

// restart is a daemon restart: the machine is dropped with whatever it held in memory — its
// timers die with it — and a new one is built from what the store read back. The wake pacer's
// own timer dies with them, so the pacing the harness was built with is built anew (pace), as a
// restarted daemon builds its own: the old pacer, its pending turn gone, lets nothing more out,
// and no place a dropped machine held is ever let out to it.
func (h *harness) restart() {
	h.t.Helper()
	h.settle(h.m)
	h.clock.dropAll()
	if h.pace != nil {
		h.pace(&h.deps)
	}
	h.start(h.store.load(h.token))
}

// handle posts one event and waits for the decision it starts, with the agent answering a turn's
// end as Oh My Pi does: the prompt_result of the prompt whose turn it was, written right behind
// that agent_end (resultAfterTurn).
func (h *harness) handle(ev Event) error {
	return h.post(ev, true)
}

// handleQuiet is handle for a turn that was not the pending prompt's — a role's own background
// result waking a settled session — whose end no prompt_result follows.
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
		// Oh My Pi writes the prompt's result right behind the agent_end of the turn that ran it.
		err = errors.Join(err, h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: ran, AgentInvoked: true}))
		h.settle(h.m)
	}
	return err
}

// helperBound is the real time each wait of the harness's helpers is given: settle, claimOf, and
// the pod gate's waits (wantWaitsForPod, wantGrantedStart, wantStartOrder, postsReturned,
// podDoor.at, receive). Every decision a harness waits on runs over its fake clock and its fake
// runtime and ends in milliseconds, so a wait that has not ended in this much real time never will:
// the test fails there, naming what it waited for, rather than holding the test binary to its
// deadline, where every later wait of the binary would fail for that one.
const helperBound = 30 * time.Second

// helperWait is helperBound, or what is left of the test binary's deadline less a second where
// that is sooner (testwait.Bounded), so a short -timeout still reports the wait.
func helperWait(t *testing.T) time.Duration {
	return testwait.Bounded(t, helperBound, time.Second)
}

// settle waits within helperWait for every decision of m in flight to end (Machine.Wait).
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

// claimOf is m's claim as Machine.Claim reads it, which waits for the decision in flight, within
// helperWait.
func (h *harness) claimOf(m *Machine) Claim {
	h.t.Helper()
	read := make(chan Claim, 1)
	go func() { read <- m.Claim() }()
	return testwait.ReceiveWithin(h.t, helperWait(h.t), string(m.View().Claim.Token)+"'s claim, read through its machine's lock",
		"a decision of the machine has not ended", read)
}

// promptInTurn is the delivery of the prompt the agent took and has not reported the end of: the
// one whose work the turn now ending did. It is read before the end reaches the machine, so a
// task that end re-sends is the next turn's prompt rather than this one's. A prompt the
// connection refused reports nothing, and neither does one the agent has already answered with
// no turn, a busy answer or a late refusal: Oh My Pi answers a prompt once, a failure or a result,
// and the machine stops waiting for that prompt's result at exactly the moment it takes that
// answer (Machine.outstanding). A prompt whose wait for its turn ran out is still outstanding, and
// its turn, starting late, reports it only while it is the last prompt the connection accepted:
// the fake connection keeps that one alone (fake.Conn's TakePromptResult), so a test whose task
// was sent again since posts the first prompt's result itself.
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

// outstanding is the prompt of the pending task the machine waits on a result for
// (Machine.outstanding), as its one id or none, read under the machine's lock, since a send's
// goroutine may be handling its acknowledgement.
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

// mustQuiet is must for a turn whose end no prompt_result follows (handleQuiet).
func (h *harness) mustQuiet(ev Event) {
	h.t.Helper()
	if err := h.handleQuiet(ev); err != nil {
		h.t.Fatalf("handle %T: %v", ev, err)
	}
}

// handleWithoutPanic is handle, failing the test where ev panics the machine instead of ending the
// whole run.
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

// wantFailure is the whole record a failure leaves on the claim: the cause word the site that
// failed it chose, the sentence that site wrote for a person to read — matched on a fragment,
// since several of them carry the error the runtime or the provider answered with — and the
// moment of the failure, which lies between the clock reading the caller took before the step
// that failed the claim and the clock now. It says nothing of the claim's state: a claim an
// operator retired after it failed carries the same record.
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

// wantNoFailure is a claim that carries no failure record at all, which is every claim but one
// the daemon has failed and not launched again.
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

// launch spawns the queued claim.
func (h *harness) launch() {
	h.t.Helper()
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	h.wantState(StateLaunching)
}

// connect is the shim's hello, with its connection in the directory.
func (h *harness) connect() {
	h.t.Helper()
	h.conns.Register(h.token, h.conn)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
}

// register posts a registration naming the harness's own plugin contract, so every claim it brings
// up is current from the start; a test of plugin staleness posts its own RequestRegister naming a
// different one instead.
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

// relaunched walks a claim the machine has just relaunched back to ready.
func (h *harness) relaunched() {
	h.t.Helper()
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	h.ready()
}

// reach walks the claim from where it is to state through the events that lead there. Working
// and idle are reached through a delivered task, so they carry one: working holds it confirmed,
// idle has retired it. A queued claim reaches queued by no step.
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

// ended walks the claim to idle and has the daemon end its session (RequestEnd), which leaves it
// queued with its session kept.
func (h *harness) ended() {
	h.t.Helper()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)
}

// gatedConn holds every prompt at the door until the test lets it through, so a test can land a
// stream event while a send is still in flight.
type gatedConn struct {
	*fake.Conn
	entered chan string
	release chan struct{}
}

func newGatedConn() *gatedConn {
	return &gatedConn{Conn: fake.NewConn(), entered: make(chan string, 8), release: make(chan struct{}, 8)}
}

func (g *gatedConn) Prompt(ctx context.Context, deliveryID, message string) (string, error) {
	g.entered <- deliveryID
	select {
	case <-g.release:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return g.Conn.Prompt(ctx, deliveryID, message)
}

// gatedRuntime holds Stop until the test lets it through.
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

// gatedResume holds Resume until the test lets it through, as a Sandbox relaunch waits on the
// cluster for its pods.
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

// gatedSpawn holds Spawn until the test lets it through or its context ends, as a Sandbox launch
// waits on the cluster for its pod; a context that ends first is answered with its error, as the
// runtime's waits answer.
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

// promptRefusal is the agent answering a prompt `success: false`, as that answer reaches the
// machine from the stream: an error that is runtime.ErrPromptRefused (stream.RefusedError.Is) and
// carries the agent's own words, which the refusal's log line names. The sentinel is passed in
// from here rather than scripted on the connection double, so what a test drives is the error the
// connection really returns.
func promptRefusal(reason string) error {
	return fmt.Errorf("worker-stream: %s refused prompt: %s: %w", testToken, reason, runtime.ErrPromptRefused)
}

// providerRefusal is what the agent answers a prompt with when its model provider refused the
// request: the far side's own words.
const providerRefusal = "the model provider refused the request: the organization's rate limit was " +
	"exceeded after 31m of retries"

// readyPhaseHarness is a machine at ready with nothing pending.
func readyPhaseHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	return h
}

// fakeEnroller is the broker as the machine sees it: it records every enrollment and revocation,
// mints ids, and fails what the test told it to. It verifies the pod token's expiry against now
// as the broker does (enroll.Service.Create): an expired token is refused POD_TOKEN_EXPIRED and
// one whose expiry cannot be read POD_IDENTITY_MISMATCH. carried is what Carried answers for each
// session id it is asked (the broker's POST /v1/enrollments/carried), and asked every list of ids
// it was asked, in order.
type fakeEnroller struct {
	mu          sync.Mutex
	enrollments []PodEnrollment
	revoked     []string
	enrollErr   error
	revokeErr   error
	revokeFails int // Revoke fails this many times, then succeeds
	calls       int // every Revoke call, failed or not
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

// carry makes Carried answer c for its session id.
func (f *fakeEnroller) carry(c CarriedEnrollment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.carried == nil {
		f.carried = map[string][]CarriedEnrollment{}
	}
	f.carried[c.SessionID] = append(f.carried[c.SessionID], c)
}

// endCarry makes Carried answer nothing for sessionID, as once its carry ends.
func (f *fakeEnroller) endCarry(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.carried, sessionID)
}

// askedCarried is every list of session ids Carried was asked, in order.
func (f *fakeEnroller) askedCarried() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func (f *fakeEnroller) Enroll(_ context.Context, e PodEnrollment) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enrollErr != nil {
		return "", f.enrollErr
	}
	expires, ok := tokenExpiry(e.PodToken)
	switch {
	case !ok:
		return "", permanentErr{"broker answered 403 POD_IDENTITY_MISMATCH: the projected token does not identify this pod"}
	case !expires.After(f.now()):
		return "", expiredTokenErr{"broker answered 403 POD_TOKEN_EXPIRED: the projected token has expired (oidc: token expired at " + expires.UTC().Format(time.RFC3339) + ")"}
	}
	f.enrollments = append(f.enrollments, e)
	f.next++
	return fmt.Sprintf("enr-%d", f.next), nil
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

// podToken is a projected service-account token as the shim reads it from its mount, expiring at
// expires: the broker verifies all of it, and nothing on the daemon's side reads more than its exp.
func podToken(expires time.Time) string {
	payload, err := json.Marshal(struct {
		Exp int64 `json:"exp"`
	}{expires.Unix()})
	if err != nil {
		panic(err)
	}
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

// tokenExpiry is the exp claim of a token podToken made, as the broker reads it once verified.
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

// testIdentity is a hello's identity whose token outlives every test that does not move the clock
// an hour.
var testIdentity = &AgentSecretsIdentity{Thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs", PodToken: podToken(epoch.Add(time.Hour))}

// withSecrets gives the harness a broker; hello sends the identity with every hello from then on.
func (h *harness) withSecrets() *fakeEnroller {
	h.t.Helper()
	f := &fakeEnroller{now: h.clock.Now}
	h.deps.Secrets = f
	h.start(h.store.load(h.token))
	return f
}

// helloWithIdentity is the shim's hello2 carrying the pod's identity at the claim's generation,
// with its connection in the directory, as connect (`:501`) registers it.
func (h *harness) helloWithIdentity() {
	h.t.Helper()
	h.helloWithToken(testIdentity.PodToken)
}

// helloWithToken is helloWithIdentity with the projected token the shim read at this hello.
func (h *harness) helloWithToken(token string) {
	h.t.Helper()
	h.conns.Register(h.token, h.conn)
	h.must(StreamHello{Claim: h.token, Generation: h.generation(), AgentSecrets: &AgentSecretsIdentity{Thumbprint: testIdentity.Thumbprint, PodToken: token}})
}

// exit is the agent reporting its own end, fenced on the claim's generation and session.
func (h *harness) exit() {
	h.t.Helper()
	h.must(RequestExit{Claim: h.token, Generation: h.generation(), Session: session, Reason: "done"})
}
