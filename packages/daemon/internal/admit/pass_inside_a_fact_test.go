package admit

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

type passInsideAFact struct {
	record.Store
	issue   string
	after   int
	reads   int
	written bool
	pass    func()
}

func (p *passInsideAFact) read() {
	if p.written {
		return
	}
	p.reads++
	if pass := p.pass; p.reads == p.after && pass != nil {
		p.pass = nil
		pass()
	}
}

func (p *passInsideAFact) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := p.Store.Issue(ctx, tx, key)
	if key == p.issue {
		p.read()
	}
	return issue, err
}

func (p *passInsideAFact) Slots(ctx context.Context, tx pgx.Tx) ([]record.Slot, error) {
	slots, err := p.Store.Slots(ctx, tx)
	p.read()
	return slots, err
}

func (p *passInsideAFact) MarkIssueMoved(ctx context.Context, tx pgx.Tx, key string, at time.Time) error {
	err := p.Store.MarkIssueMoved(ctx, tx, key, at)
	if key == p.issue {
		p.read()
	}
	return err
}

func (p *passInsideAFact) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, stands record.PhaseCopy) error {
	p.written = p.written || issue.Key == p.issue
	return p.Store.PutStanding(ctx, tx, issue, stands)
}

type admissionPass func(context.Context, pgx.Tx, *Admission) error

type besideAPass struct {
	pool      *pgxpool.Pool
	admission *Admission
	records   *passInsideAFact
	ran       *watchedPass
	fact      func()
	pass      func()
}

type watchedPass struct {
	record.Store
	issue         string
	before, after func()
	started       string
	left          bool
}

func (p *watchedPass) LockCurrentIssue(ctx context.Context, tx pgx.Tx, copied record.Issue) (bool, error) {
	if copied.Key != p.issue || !store.InAdmission(ctx) {
		return p.Store.LockCurrentIssue(ctx, tx, copied)
	}
	p.run(&p.before)
	locked, err := p.Store.LockCurrentIssue(ctx, tx, copied)
	p.left = p.left || !locked
	p.run(&p.after)
	return locked, err
}

func (p *watchedPass) run(fact *func()) {
	if applies := *fact; applies != nil {
		*fact = nil
		applies()
	}
}

func newBesideAPass(t *testing.T, key string, after int, fact func(*testing.T, *pgxpool.Pool) intake.Fact, pass admissionPass) besideAPass {
	t.Helper()
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	records := &passInsideAFact{Store: record.NewStore(), issue: key, after: after}
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: admission.now}, admission.log, workflowtest.Core)
	ran := &watchedPass{Store: admission.store, issue: key}
	admission.store = ran
	return besideAPass{pool: pool, admission: admission, records: records, ran: ran,
		fact: func() {
			scoped := testpg.ForProject(pool)
			applied, handlers := asTheDaemonOn(t, context.Background(), scoped, records, "fact", fact(t, pool), Handlers(record.NewStore(), testProject, engine, admission))
			result, err := intake.ApplyFact(context.Background(), scoped, "test", "fact", applied, handlers...)
			if err != nil || result.Refusal != nil {
				t.Errorf("apply %T: %v, refusal %+v", applied, err, result.Refusal)
			}
		},
		pass: func() {
			ran.left = false
			runPass(t, pool, admission, pass)
			ran.started = lastArchitectTask(t, pool, key)
		}}
}

func (b besideAPass) settle(t *testing.T) {
	t.Helper()
	if b.ran.left {
		b.pass()
		if b.ran.left {
			t.Error("the pass left the issue once more, with no fact beside it")
		}
	}
	settleOwedPasses(t, b.pool, b.admission)
	runPass(t, b.pool, b.admission, aTick)
	if b.ran.started == "" {
		b.ran.started = lastArchitectTask(t, b.pool, b.records.issue)
	}
}

func aTick(ctx context.Context, tx pgx.Tx, admission *Admission) error {
	_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
	return err
}

func given(fact intake.Fact) func(*testing.T, *pgxpool.Pool) intake.Fact {
	return func(*testing.T, *pgxpool.Pool) intake.Fact { return fact }
}

func runPass(t *testing.T, pool *pgxpool.Pool, admission *Admission, pass admissionPass) {
	t.Helper()
	if err := store.TransactAdmission(context.Background(), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		return pass(ctx, tx, admission)
	}); err != nil {
		t.Errorf("the pass of admission: %v", err)
	}
}

func (b besideAPass) passInside(t *testing.T) {
	t.Helper()
	ended := make(chan struct{})
	b.records.pass = func() {
		go func() { defer close(ended); b.pass() }()
		b.endsOrWaits(t, "the pass to commit or to wait for the fact", ended)
	}
	b.fact()
	if b.records.pass != nil {
		t.Fatal("the fact ended before the point where the pass runs")
	}
	testwait.Receive(t, "the pass to end", ended)
}

func (b besideAPass) factInside(t *testing.T, at *func()) {
	t.Helper()
	ended := make(chan struct{})
	*at = func() {
		go func() { defer close(ended); b.fact() }()
		b.endsOrWaits(t, "the fact to commit or to wait for the pass", ended)
	}
	b.pass()
	if *at != nil {
		t.Fatal("the pass locked no row of the issue")
	}
	testwait.Receive(t, "the fact to end", ended)
}

func (b besideAPass) endsOrWaits(t *testing.T, what string, ended <-chan struct{}) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		select {
		case <-ended:
			return true
		default:
		}
		var waiting int
		err := b.pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&waiting)
		return err == nil && waiting == 1
	})
}

func expectOneOrder[L comparable](t *testing.T, begin func(after int) besideAPass, left func(besideAPass) L) {
	t.Helper()
	factFirst, passFirst := begin(0), begin(0)
	factFirst.fact()
	factFirst.pass()
	passFirst.pass()
	passFirst.fact()
	first, second := left(factFirst), left(passFirst)
	t.Logf("the fact first %+v, the pass first %+v, %d reads", first, second, factFirst.records.reads)
	if factFirst.records.reads == 0 {
		t.Fatalf("the fact reads no %s", factFirst.records.issue)
	}
	for read := range factFirst.records.reads {
		inside := begin(read + 1)
		inside.passInside(t)
		if got := left(inside); got != first && got != second {
			t.Errorf("a pass that committed inside the fact, after read %d of %d, left %+v, want what one order leaves: the fact first %+v, the pass first %+v",
				read+1, factFirst.records.reads, got, first, second)
		}
	}
	for _, afterTheLock := range []bool{false, true} {
		inside := begin(0)
		at := &inside.ran.before
		if afterTheLock {
			at = &inside.ran.after
		}
		inside.factInside(t, at)
		if got := left(inside); got != first && got != second {
			t.Errorf("a fact that came inside the pass, after it locked the row %t, left %+v, want what one order leaves: the fact first %+v, the pass first %+v",
				afterTheLock, got, first, second)
		}
	}
}

type issueAfterAPass struct {
	Status          string
	Phase           phase.Phase
	Waits, Slot     bool
	StoppedBy, View string
	Title           string
	Starts          int
	Kept, Told      int
}

func startCount(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	starts := 0
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == key && request.Op == "start" {
			starts++
		}
	}
	return starts
}

func keptDecisions(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var kept int
	if err := pool.QueryRow(t.Context(), "select count(*) from parked_decisions").Scan(&kept); err != nil {
		t.Fatalf("count the kept decisions: %v", err)
	}
	return kept
}

// A fact decides on an issue from a copy of its row that it read. Each case has a pass of admission commit after each read
// that comes before the fact's first write of that row, and the fact come before and after the pass locks the row. It expects
// what the two leave when one of them runs after the other. A pass that finds the row held or changed leaves the issue for a later one.
// An architect takes its start as soon as the pass has queued it.
func TestAPassInsideAFactLosesNothing(t *testing.T) {
	t.Parallel()
	const queued, answered, tree, child, ended, carried = "LEGION-168", "LEGION-100", "LEGION-200", "LEGION-201", "LEGION-700", "LEGION-301"
	const askOfQueued = "dispatch://" + queued + "/ask/ask-old"
	seedQueued := func(t *testing.T, pool *pgxpool.Pool) { putIssue(t, pool, queuedRoot(queued, "", "A", 1)) }
	pendingBasis := &record.GateBasis{Issue: pendingAncestor, ArtifactID: pendingAncestorDoc, Version: 4, Session: treeArchitect.ID, RegisteredAt: fixedNow,
		Pending: &record.PendingBasis{Ask: pendingAsk}}
	seedAnsweredGate := func(gate *record.DesignGate) func(*testing.T, *pgxpool.Pool) {
		return func(t *testing.T, pool *pgxpool.Pool) {
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-old", Since: seqMark(10), AnsweredAt: new(fixedNow), AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-old"})
			if gate != nil {
				seedGate(t, pool, *gate)
			}
		}
	}
	seedAnswered := seedAnsweredGate(&record.DesignGate{Issue: answered, ArtifactID: "artifact-root", LatestVersion: 3, Basis: pendingBasis})
	seedOpenedBefore := func(gate record.DesignGate) func(*testing.T, *pgxpool.Pool) {
		gate.Issue, gate.ArtifactID, gate.LatestVersion, gate.EverOpened = answered, "artifact-root", 3, true
		return func(t *testing.T, pool *pgxpool.Pool) {
			seedAnsweredGate(&gate)(t, pool)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().BaselineTold(context.Background(), tx, answered, answered, fixedNow); err != nil {
					t.Fatalf("record what the first opening told: %v", err)
				}
			})
		}
	}
	seedChild := func(t *testing.T, pool *pgxpool.Pool) {
		p0Tree(t, pool, tree, "B", record.P1, true)
		matrixMember(t, pool, tree, child, "B1", phase.Admitted, "todo", func(member *record.Issue) { member.HandedOver = true })
	}
	seedCarried := func(t *testing.T, pool *pgxpool.Pool) {
		until := fixedNow.Add(-time.Minute)
		seedSlotted(t, pool, queued, "A")
		putIssue(t, pool, record.Issue{Key: ended, Tree: ended, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: ended, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until})
		putIssue(t, pool, record.Issue{Key: carried, Tree: ended, Parent: new(ended), Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Project: testProject, Title: carried, Phase: phase.Testing, Generation: 1, Status: "in_progress",
			Rank: "B", LastDispatchSeq: 1})
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutHandover(context.Background(), tx, record.Handover{Issue: carried, Tree: ended, Generation: 1}); err != nil {
				t.Fatalf("fence the hand-over of %s: %v", carried, err)
			}
		})
		full := quiet(t, 1)
		apply(t, pool, full, "handover", intake.DispatchIssue{Key: carried, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: carried, Parent: ended, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, full.engine)
		if stands := issue(t, pool, carried); stands.Tree != carried || stands.Status != "todo" || stands.Phase != phase.Testing {
			t.Fatalf("the carried child = %#v, want a queued root whose task stands at testing", stands)
		}
	}
	seedWaiting := func(ask *record.RootAsk, gate *record.DesignGate) func(*testing.T, *pgxpool.Pool) {
		return func(t *testing.T, pool *pgxpool.Pool) {
			waiting := queuedRoot(queued, "", "A", 1)
			waiting.Phase, waiting.Awaiting = phase.AwaitingPerson, &record.Awaiting{Ask: "ask-old", Since: seqMark(10)}
			putIssue(t, pool, waiting)
			if ask != nil {
				mirrorAsk(t, pool, *ask)
			}
			if gate != nil {
				seedGate(t, pool, *gate)
			}
		}
	}
	retitled := func(shown intake.DispatchIssue) admissionPass {
		shown.ResolvedRepo, shown.Seq, shown.Listed, shown.Title, shown.HandedOver = "acme/widgets", 3, true, "a new title", true
		return func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
			stored, err := record.NewStore().Issue(ctx, tx, shown.Key)
			if err != nil {
				return err
			}
			listed := shown
			listed.Status = stored.Status
			_, err = admission.Recover(ctx, tx, []intake.DispatchIssue{listed}, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true})
			return err
		}
	}
	retitleWaiting := retitled(intake.DispatchIssue{Key: queued, Rank: "A", TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 3}})
	retitle := retitled(intake.DispatchIssue{Key: carried, Parent: ended, Rank: "B"})
	question := &record.RootAsk{Issue: queued, Ask: "ask-old", Kind: record.AskQuestion, Open: true, Seq: 10, WaitingOn: "human", WaitingOnSeq: 10, ByTree: true}
	pending := record.DesignGate{Issue: queued, Step: record.DesignStepSpec, ArtifactID: "artifact-root", LatestVersion: 3, Basis: &record.GateBasis{Issue: pendingAncestor,
		ArtifactID: pendingAncestorDoc, Version: 4, Session: treeArchitect.ID, RegisteredAt: fixedNow, Pending: &record.PendingBasis{Ask: pendingAsk}}}
	completes := func(key string, role claim.Role, done intake.HandoffComplete) func(*testing.T, *pgxpool.Pool) intake.Fact {
		return func(t *testing.T, pool *pgxpool.Pool) intake.Fact {
			done.Issue, done.Role, done.Claim, done.Generation = key, role, roleToken(t, key, role), issue(t, pool, key).Generation
			return done
		}
	}
	seedBasisOf := func(seedAncestor func(*testing.T, *pgxpool.Pool)) func(*testing.T, *pgxpool.Pool) {
		return func(t *testing.T, pool *pgxpool.Pool) {
			seedAncestor(t, pool)
			seedWaiting(nil, &pending)(t, pool)
		}
	}
	for _, tc := range []struct {
		name, issue string
		seed        func(*testing.T, *pgxpool.Pool)
		fact        func(*testing.T, *pgxpool.Pool) intake.Fact
		pass        admissionPass
		told        string
		notice      record.NoticeKind
	}{
		{
			name: "another project's stop of a queued root", issue: queued, seed: seedQueued, pass: aTick,
			fact: given(intake.StopReached{Issue: queued, By: "OTHER-1", Cause: record.StopBacklog, BySeq: 1}),
		},
		{
			name: "the stop of the task of a child that waits for its first phase", issue: child, seed: seedChild, pass: aTick,
			fact: given(intake.TaskStopped{Issue: child, Task: plan.DefaultTask, By: ownersArchitect(t, tree), Generation: 1}),
		},
		{
			name: "a tester's move back of a carried child that waits as a root", issue: carried, seed: seedCarried, pass: retitle,
			fact: given(intake.BackwardMove{Issue: carried, Requester: claim.RoleTester, To: phase.Implementing, Reason: "the change drops a line"}),
		},
		{
			name: "a registration that makes an answered root's spec a view", issue: answered, seed: seedAnswered, pass: aTick,
			fact: given(intake.GateRegistered{Issue: answered, Step: record.DesignStepSpec, ArtifactID: "artifact-root", Version: 3, DispatchVersion: 3,
				ViewOf: pendingAncestor, Generation: 1}),
		},
		{
			name: "a review of an answered root's own document that ends its step's wait on an ancestor", issue: answered, seed: seedAnswered, pass: aTick,
			fact: given(intake.DispatchArtifact{Key: answered, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 3, Latest: 3,
				Reason: "name the rollback path", Actor: alice, Mark: seqMark(20)}),
		},
		{
			name: "a person's answer to a queued root", issue: queued, seed: seedWaiting(question, nil), pass: retitleWaiting,
			fact: given(intake.DispatchAskClosed{Key: queued, Ask: "ask-old", Kind: record.AskQuestion, State: "answered", Actor: alice, Mark: seqMark(20)}),
		},
		{
			name: "a person's reply to a queued root", issue: queued, seed: seedWaiting(question, nil), pass: retitleWaiting,
			fact: given(intake.DispatchAskReply{Key: queued, Ask: "ask-old", Kind: record.AskQuestion, WaitingOn: "agent", Actor: alice, Mark: seqMark(20)}),
		},
		{
			name: "the end of a question of a queued root by Dispatch", issue: queued, seed: seedWaiting(question, nil), pass: retitleWaiting,
			fact: given(intake.DispatchAskRestored{Key: queued, Ask: "ask-old", Kind: record.AskQuestion, Mark: seqMark(20)}),
		},
		{
			name: "a read that ends the step of a queued root on an ancestor's request", issue: queued, seed: seedWaiting(nil, &pending), pass: retitleWaiting,
			fact: given(intake.PendingBasisRead{Issue: queued, Step: record.DesignStepSpec, Generation: 1, ArtifactID: "artifact-root", BasisArtifactID: pendingAncestorDoc,
				BasisVersion: 4, Ask: pendingAsk, RegisteredAt: fixedNow, Read: intake.BasisRead{Approval: dispatch.Approval{IssueKey: pendingAncestor, LatestVersion: 5},
					Ancestor: intake.AncestorRead{Status: "in_progress", HandedOver: true}}}),
		},
		{
			name: "a review read for a gate of a queued root above the version that Dispatch holds", issue: queued,
			seed: seedWaiting(nil, &record.DesignGate{Issue: queued, ArtifactID: "artifact-root", LatestVersion: 4}), pass: retitleWaiting,
			fact: given(intake.GateAboveDispatch{Generation: 1, Above: 4, Read: intake.DispatchArtifact{Key: queued, ArtifactID: "artifact-root",
				Kind: intake.DispatchArtifactChangesRequested, Version: 3, Latest: 3, Reason: "name the rollback path", Actor: alice, Mark: seqMark(20)}}),
		},
		{
			name: "a person's answer that a queued root keeps for its start", issue: queued, pass: aTick, told: askOfQueued,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedQueued(t, pool)
				mirrorAsk(t, pool, *question)
			},
			fact: given(intake.DispatchAskClosed{Key: queued, Ask: "ask-old", Kind: record.AskQuestion, State: "answered", Actor: alice, Mark: seqMark(20)}),
		},
		{
			name: "the approval of an answered root's document", issue: answered, pass: aTick, told: workflow.DesignApprovedWake, notice: "design-approved",
			seed: seedAnsweredGate(&record.DesignGate{Issue: answered, ArtifactID: "artifact-root", LatestVersion: 3}),
			fact: given(intake.DispatchArtifact{Key: answered, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 3, Latest: 3,
				Actor: alice, Mark: seqMark(20)}),
		},
		{
			name: "the approval that opens an answered root's gate again", issue: answered, pass: aTick, told: workflow.DesignApprovedWake, notice: "design-approved",
			seed: seedOpenedBefore(record.DesignGate{ApprovedVersion: new(2), ApprovedMark: seqMark(5)}),
			fact: given(intake.DispatchArtifact{Key: answered, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 3, Latest: 3,
				Actor: alice, Mark: seqMark(20)}),
		},
		{
			name: "an ancestor's approval that opens an answered root's gate again", issue: answered, pass: aTick, told: workflow.DesignApprovedWake, notice: "design-approved",
			seed: seedOpenedBefore(record.DesignGate{Basis: pendingBasis}),
			fact: given(intake.PendingBasisRead{Issue: answered, Step: record.DesignStepSpec, Generation: 1, ArtifactID: "artifact-root", BasisArtifactID: pendingAncestorDoc,
				BasisVersion: 4, Ask: pendingAsk, RegisteredAt: fixedNow, Read: intake.BasisRead{Approval: dispatch.Approval{IssueKey: pendingAncestor,
					State: string(intake.DispatchArtifactApproved), LatestVersion: 4, Version: new(4), At: fixedNow, Seq: 20, By: alice},
					Ancestor: intake.AncestorRead{Status: "in_progress", HandedOver: true}}}),
		},
		{
			name: "a review of an answered root's document", issue: answered, pass: aTick, told: "requested changes", notice: "design-changes-requested",
			seed: seedAnsweredGate(&record.DesignGate{Issue: answered, ArtifactID: "artifact-root", LatestVersion: 3}),
			fact: given(intake.DispatchArtifact{Key: answered, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 3, Latest: 3,
				Reason: "name the rollback path", Actor: alice, Mark: seqMark(20)}),
		},
		{
			name: "the registration of an answered root's approved document", issue: answered, pass: aTick, told: workflow.DesignApprovedWake, notice: "design-approved",
			seed: seedAnsweredGate(nil),
			fact: given(intake.GateRegistered{Issue: answered, Step: record.DesignStepSpec, ArtifactID: "artifact-root", Version: 3, DispatchVersion: 3,
				ApprovedVersion: 3, ApprovedMark: seqMark(20), ReviewedBy: alice, Generation: 1}),
		},
		{
			name: "a tester's pass of a carried child that waits as a root", issue: carried, seed: seedCarried, pass: retitle,
			fact: completes(carried, claim.RoleTester, intake.HandoffComplete{Verdict: "pass", HandoffRecord: "handoff-test"}),
		},
		{
			name: "a tester's fail of a carried child that waits as a root", issue: carried, seed: seedCarried, pass: retitle,
			fact: completes(carried, claim.RoleTester, intake.HandoffComplete{Verdict: "fail", HandoffRecord: "handoff-test"}),
		},
		{
			name: "the last step of the ancestor whose approval a queued root waits for", issue: queued, pass: retitleWaiting,
			seed: seedBasisOf(func(t *testing.T, pool *pgxpool.Pool) {
				seedSlottedInPhase(t, pool, testProject, pendingAncestor, "B", phase.Testing, nil)
				planByOwner(t, pool, pendingAncestor, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
			}),
			fact: completes(pendingAncestor, claim.RoleTester, intake.HandoffComplete{Verdict: "pass", HandoffRecord: "handoff-test"}),
		},
		{
			name: "the retro of the ancestor whose approval a queued root waits for", issue: queued, pass: retitleWaiting,
			seed: seedBasisOf(func(t *testing.T, pool *pgxpool.Pool) {
				seedSlottedInPhase(t, pool, testProject, pendingAncestor, "B", phase.Retro, nil)
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: pendingAncestor, Role: claim.RoleImplementer,
						Claim: roleToken(t, pendingAncestor, claim.RoleImplementer)}); err != nil {
						t.Fatalf("record the implementer of %s: %v", pendingAncestor, err)
					}
				})
			}),
			fact: completes(pendingAncestor, claim.RoleImplementer, intake.HandoffComplete{Commit: "retro"}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			expectOneOrder(t, func(after int) besideAPass {
				b := newBesideAPass(t, tc.issue, after, tc.fact, tc.pass)
				tc.seed(t, b.pool)
				return b
			}, func(b besideAPass) issueAfterAPass {
				b.settle(t)
				stored := issue(t, b.pool, tc.issue)
				left := issueAfterAPass{Status: stored.Status, Phase: stored.Phase, Waits: stored.Awaiting != nil, Slot: holdsSlot(t, b.pool, tc.issue),
					StoppedBy: stored.StoppedBy, View: stored.ViewOf, Title: stored.Title, Starts: startCount(t, b.pool, tc.issue), Kept: keptDecisions(t, b.pool)}
				if tc.told != "" {
					left.Told = timesNamed([]string{b.ran.started}, tc.told)
				}
				if tc.notice != "" {
					left.Told += len(gateNotices(t, b.pool, tc.issue, tc.notice))
				}
				return left
			})
		})
	}
}

// A pass holds the lock of admission. A fact that writes one issue takes that lock only where it asks for admission, so it does
// not wait for a pass that writes other issues.
func TestAFactThatAsksForNoAdmissionDoesNotWaitForAPass(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	for name, tc := range map[string]struct {
		at   phase.Phase
		fact func(*testing.T) intake.Fact
	}{
		"a new version of the document of a root's gate": {at: phase.Admitted, fact: func(*testing.T) intake.Fact {
			return intake.DispatchArtifact{Key: root, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactVersion, Version: 4, Latest: 4, Actor: treeArchitect, Mark: seqMark(20)}
		}},
		"a tester's pass": {at: phase.Testing, fact: func(t *testing.T) intake.Fact {
			return intake.HandoffComplete{Issue: root, Role: claim.RoleTester, Claim: roleToken(t, root, claim.RoleTester), Generation: 1, Verdict: "pass", HandoffRecord: "handoff-test"}
		}},
		"a tester's move back": {at: phase.Testing, fact: func(*testing.T) intake.Fact {
			return intake.BackwardMove{Issue: root, Requester: claim.RoleTester, To: phase.Implementing, Reason: "the change drops a line"}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmissionWithGate(t, 1, config.DesignGateRootIssues, silent())
			seedSlottedInPhase(t, pool, testProject, root, "A", tc.at, nil)
			seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-root", LatestVersion: 3})
			scoped := testpg.ForProject(pool)
			fact, handlers := asTheDaemon(t, context.Background(), scoped, "fact", tc.fact(t), Handlers(record.NewStore(), testProject, admission.engine, admission))
			ended := make(chan error, 1)
			if err := store.TransactAdmission(t.Context(), scoped, func(context.Context, pgx.Tx) error {
				go func() {
					result, err := intake.ApplyFact(context.Background(), scoped, "dispatch", "fact", fact, handlers...)
					if err == nil && result.Refusal != nil {
						err = errors.New(result.Refusal.Message)
					}
					ended <- err
				}()
				return testwait.Receive(t, "the fact to commit while a pass holds the lock of admission", ended)
			}); err != nil {
				t.Fatalf("apply %T beside a pass: %v", fact, err)
			}
		})
	}
}
