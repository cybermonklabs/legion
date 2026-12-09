package requests

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// slowAccess answers each question takes later on clock, the fake that time passes on, as a
// Dispatch that is slow to answer does: each question moves clock takes forward and is answered
// its context's error where that move ended the context, and inner's answer otherwise, so the
// questions take no time of the wall clock. asked, when set, counts the questions it was asked.
type slowAccess struct {
	inner projectaccess.Access
	takes time.Duration
	asked *atomic.Int32
	clock *clocktest.Fake
}

func (s slowAccess) wait(ctx context.Context) error {
	if s.asked != nil {
		s.asked.Add(1)
	}
	s.clock.Advance(s.takes)
	return ctx.Err()
}

func (s slowAccess) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if err := s.wait(ctx); err != nil {
		return projectaccess.Answer{}, err
	}
	return s.inner.Access(ctx, project, person)
}

func (s slowAccess) MemberKind(ctx context.Context, person string) (string, error) {
	if err := s.wait(ctx); err != nil {
		return "", err
	}
	return s.inner.MemberKind(ctx, person)
}

func (s slowAccess) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	if err := s.wait(ctx); err != nil {
		return nil, err
	}
	return s.inner.States(ctx, projects)
}

// judgeRun is a judge run of length run whose end is its context's deadline, which is where
// production reads a run's end: a deadline an hour ahead on the wall clock, so the wall clock never
// ends the run, with fake set run before it, the clock the machine's bounds arm on and the test
// moves. The context ends with the test.
func judgeRun(t *testing.T, run time.Duration) (*clocktest.Fake, context.Context) {
	t.Helper()
	end := time.Now().Add(time.Hour)
	ctx, cancel := context.WithDeadline(t.Context(), end)
	t.Cleanup(cancel)
	return clocktest.New(end.Add(-run)), ctx
}

// onTheRunsClock sets fake as m's clock, as judgeRun's machine reads it, and gives m a policy on
// the same clock, as cmd/cipherd gives the machine and its Current one clock: an approval's age
// bound (PolicyAgeLimit) reads the policy's full-validation time on m's clock, and the fake stands
// nearly an hour ahead of the wall clock the fixture's first policy loaded on. The new policy's
// first load finds the fixture's revision unchanged and only validates it, at fake's time.
func onTheRunsClock(t *testing.T, m *Machine, fake *clocktest.Fake) {
	t.Helper()
	m.Clock = fake
	m.Policy = policytest.Bound(t, policytest.Loader(fixtureStore(m), fixtureService), m.Store, fake)
}

// TestTheJudgedRowIsWrittenWhenTheDecisionsDispatchReadIsSlow: the judge's approval asks Dispatch
// again before its transaction, and the judge writes its request.judged row on what is left of its
// run when that approval fails. The run is 2 seconds long (judgeRun): its end is its context's
// deadline, an hour ahead on the wall clock, and the machine's clock is a clocktest.Fake set the
// run's length before it. The approval's first read is the session's person's member kind
// (restrictedOperator, asked before the project facts so they stay the last read before the
// transaction), and Dispatch never answers it: the approval's bound on Dispatch (judgeDispatch) is
// armed at exactly JudgeRowReserve before the run's end, the move to that moment ends the read,
// and the approval answers a *projectaccess.MemberKindUncheckable whose failure is the bound's
// deadline. LogJudged then writes the row on the run's context. The control is a Dispatch that
// answers at once, on the same run: the approval is granted, writing its own row, and the second
// row is the one written after it.
func TestTheJudgedRowIsWrittenWhenTheDecisionsDispatchReadIsSlow(t *testing.T) {
	t.Parallel()
	const run = 2 * time.Second
	for _, c := range []struct {
		name    string
		stalled bool
		granted bool
		rows    int
	}{
		{"a Dispatch slower than the run", true, false, 1},
		{"a Dispatch that answers at once", false, true, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newJudgeFixture(t)
			answerFrom(t, m, judgeRows(publicTeam))
			const reason = "TEAM-7: rotate the deploy key"
			req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
			fake, ctx := judgeRun(t, run)
			onTheRunsClock(t, m, fake)
			if private, err := m.JudgeProject(t.Context(), enr, "DEEL_API_KEY", reason); err != nil || private {
				t.Fatalf("JudgeProject = %v, %v; want false: the run's own check passed", private, err)
			}
			approve := func() (Decision, error) {
				return m.ApplyJudgeDecision(ctx, *req.RecordID, judgeModel, audit.Judged{Verdict: "approve"}, m.scopeForDecision(ctx, *req.RecordID))
			}

			var approval callAnswer[Decision]
			if c.stalled {
				stalled := &stalledKind{projects: m.Projects, arrived: make(chan struct{}, 1)}
				m.Projects = stalled
				answered := onItsOwn(approve)
				testwait.Receive(t, "the approval's member-kind read to reach Dispatch", stalled.arrived)
				end, _ := ctx.Deadline()
				approval = passBound(t, fake, "the approval's bound on Dispatch (JudgeRowReserve before the run's end)", end.Add(-JudgeRowReserve), answered)
			} else {
				approval = testwait.Receive(t, "the judge's approval", onItsOwn(approve))
			}
			dec, err := approval.value, approval.err
			if granted := err == nil && dec.State == "granted"; granted != c.granted {
				t.Fatalf("the judge's approval = %+v, %v; want granted %v", dec, err, c.granted)
			}
			var uncheckable *projectaccess.MemberKindUncheckable
			if !c.granted && (!errors.As(err, &uncheckable) || !errors.Is(err, context.DeadlineExceeded)) {
				t.Errorf("the judge's approval failed with %v; want a *projectaccess.MemberKindUncheckable cut short by the bound's deadline: its first Dispatch read was cut short", err)
			}
			// The slow case writes the costliest row LogJudged writes, one whose applied is
			// unknown, so the row is written through the read that resolves it too, on what the
			// approval left of the run. The fast case writes a referral's row, beside the
			// approval's own.
			row := audit.Judged{Verdict: "approve"}
			if !c.granted {
				row = audit.Judged{Verdict: "approve", Applied: audit.AppliedUnknown, NotApplied: new(err.Error())}
			}
			logged := testwait.Receive(t, "LogJudged's answer on the run's context", onItsOwn(func() (JudgedLog, error) {
				return m.LogJudged(ctx, *req.RecordID, judgeModel, row)
			}))
			if logged.err != nil {
				t.Errorf("LogJudged on the run's context = %v; want the row written in the time the approval left it", logged.err)
			}
			if judged := readJudged(t, m, *req.RecordID); len(judged) != c.rows {
				t.Errorf("request.judged rows = %+v; want %d", judged, c.rows)
			}
		})
	}
}

// boundLog is askLog for the judge's path: every question asked of Dispatch, under which of the
// machine's judge methods, whether it was asked under the judge's bound on Dispatch
// (UnderJudgeDispatch), and that bound's deadline, so two reads under one bound show the same
// deadline.
type boundLog struct {
	inner projectaccess.Access
	mu    sync.Mutex
	by    string
	asked []boundQuestion
}

type boundQuestion struct {
	by, question string
	bounded      bool
	deadline     time.Time
}

func (b *boundLog) during(by string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.by = by
}

func (b *boundLog) note(ctx context.Context, question string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	deadline, _ := ctx.Deadline()
	b.asked = append(b.asked, boundQuestion{by: b.by, question: question, bounded: UnderJudgeDispatch(ctx), deadline: deadline})
}

func (b *boundLog) questions() []boundQuestion {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]boundQuestion(nil), b.asked...)
}

func (b *boundLog) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	b.note(ctx, "access "+project)
	return b.inner.Access(ctx, project, person)
}

func (b *boundLog) MemberKind(ctx context.Context, person string) (string, error) {
	b.note(ctx, "member kind of "+person)
	return b.inner.MemberKind(ctx, person)
}

func (b *boundLog) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	b.note(ctx, "states of "+strings.Join(projects, " "))
	return b.inner.States(ctx, projects)
}

// teamJudgeReason is the reason of judgeHeldTeamRequest's request, naming TEAM's issue.
const teamJudgeReason = "TEAM-7: rotate the deploy key"

// judgeHeldTeamRequest is a machine that runs a model judge, its fixture operator's session, and
// that session's pending request for TEAM_HUMAN, a human-tier secret tagged TEAM that the judge
// may decide, for teamJudgeReason: a request each of the judge's methods asks Dispatch about. A
// broker that runs a judge holds a judge key's request for it (judge_until), and only a request
// the judge holds takes its approval. TEAM_HUMAN is behind the example kind by a profile of its
// own name, which declares its target kind, as a judge-tier profile does (judgedProxied).
func judgeHeldTeamRequest(t *testing.T) (m *Machine, enrollmentID string, req Request) {
	t.Helper()
	m, enrollmentID, key, _ := newProfiledProjectFixture(t, judgedProxied("example", "TEAM_HUMAN"), publicTeam)
	retag(t, m, policytest.Judged(taggedSecret("TEAM_HUMAN", fixtureOperator, policy.TierHuman, teamProject, "team-human-v1"), 900, ""))
	m.JudgeRemote = true
	return m, enrollmentID, pendingJudgeable(t, m, enrollmentID, key, teamJudgeReason, 600, "TEAM_HUMAN")
}

// TestNoDispatchReadOnTheJudgesPathSkipsItsBound: every question the machine asks Dispatch for the
// model judge — its policy check (JudgePolicy), its project check (JudgeProject) and its approval's
// checks before the transaction (ApplyJudgeDecision) — is asked under the judge's bound on
// Dispatch (Machine.judgeDispatch), whatever context the caller passed, so no read of a judge's
// run can spend the time its row needs. The request is one each of them asks Dispatch about: a
// human-tier secret tagged TEAM, whose reason names TEAM's issue. The test lists each question,
// and a method that asked Dispatch nothing at all is a failure too, since a list without it cannot
// say whether its reads are bounded.
func TestNoDispatchReadOnTheJudgesPathSkipsItsBound(t *testing.T) {
	t.Parallel()
	m, enr, req := judgeHeldTeamRequest(t)
	log := &boundLog{inner: m.Projects}
	m.Projects = log

	log.during("JudgePolicy")
	if decision, _, _, err := m.JudgePolicy(t.Context(), enr, "TEAM_HUMAN"); err != nil || decision.Outcome != policy.Approval {
		t.Fatalf("JudgePolicy = %+v, %v; want an approval", decision, err)
	}
	log.during("JudgeProject")
	if private, err := m.JudgeProject(t.Context(), enr, "TEAM_HUMAN", teamJudgeReason); err != nil || private {
		t.Fatalf("JudgeProject = %v, %v; want false: TEAM is public", private, err)
	}
	log.during("JudgeRequestState")
	if state, err := m.JudgeRequestState(t.Context(), *req.RecordID); err != nil || state != "pending" {
		t.Fatalf("JudgeRequestState = %q, %v; want pending", state, err)
	}
	log.during("ApplyJudgeDecision")
	if dec, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, audit.Judged{Verdict: "approve"}, m.scopeForDecision(t.Context(), *req.RecordID)); err != nil || dec.State != "granted" {
		t.Fatalf("ApplyJudgeDecision = %+v, %v; want granted", dec, err)
	}

	asked := log.questions()
	t.Logf("the judge's path asked Dispatch: %+v", asked)
	for _, by := range []string{"JudgePolicy", "JudgeProject", "ApplyJudgeDecision"} {
		if !slices.ContainsFunc(asked, func(q boundQuestion) bool { return q.by == by }) {
			t.Errorf("%s asked Dispatch nothing; want at least one question, or this test cannot say its reads are bounded", by)
		}
	}
	for _, q := range asked {
		if !q.bounded {
			t.Errorf("%s asked %q outside the judge's bound on Dispatch", q.by, q.question)
		}
	}
}

// TestAnApprovalAsksTheMemberKindFirstUnderTheDecisionsOneBound: an approval's member-kind read
// (restrictedOperator) is asked before the project facts the decision rests on, so the facts'
// atDecision read is the last read of Dispatch before the transaction and the facts are under
// projectaccess.CacheTTL old when the decision is made; and for the model judge every read of its
// approval shares one bound on Dispatch (Machine.judgeDispatch), the same deadline, never one
// bound after another.
func TestAnApprovalAsksTheMemberKindFirstUnderTheDecisionsOneBound(t *testing.T) {
	t.Parallel()
	m, _, req := judgeHeldTeamRequest(t)
	log := &boundLog{inner: m.Projects}
	m.Projects = log
	log.during("ApplyJudgeDecision")
	if dec, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, audit.Judged{Verdict: "approve"}, m.scopeForDecision(t.Context(), *req.RecordID)); err != nil || dec.State != "granted" {
		t.Fatalf("ApplyJudgeDecision = %+v, %v; want granted", dec, err)
	}
	asked := log.questions()
	if len(asked) < 2 {
		t.Fatalf("the judge's approval asked Dispatch %+v; want the member kind and the project facts", asked)
	}
	if !strings.HasPrefix(asked[0].question, "member kind of ") {
		t.Errorf("the judge's approval asked Dispatch %+v; want the member kind first, so the project facts are the last read before the transaction", asked)
	}
	for _, q := range asked[1:] {
		if strings.HasPrefix(q.question, "member kind of ") {
			t.Errorf("the judge's approval asked the member kind again after the project facts (%+v)", asked)
		}
	}
	for _, q := range asked {
		if q.deadline.IsZero() || !q.deadline.Equal(asked[0].deadline) {
			t.Errorf("the judge's approval asked %q under the deadline %v, the first under %v; want one bound on Dispatch for all its reads", q.question, q.deadline, asked[0].deadline)
		}
	}
}
