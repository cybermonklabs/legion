package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type passInsideAFact struct {
	record.Store
	issue   string
	after   int
	reads   int
	written bool
	pass    func()
}

func (p *passInsideAFact) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := p.Store.Issue(ctx, tx, key)
	if key == p.issue && !p.written {
		p.reads++
		if pass := p.pass; p.reads == p.after && pass != nil {
			p.pass = nil
			pass()
		}
	}
	return issue, err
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
	fact      func()
	pass      func()
}

func newBesideAPass(t *testing.T, key string, after int, fact intake.Fact, pass admissionPass) besideAPass {
	t.Helper()
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	records := &passInsideAFact{Store: record.NewStore(), issue: key, after: after}
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: admission.now}, admission.log, workflowtest.Core)
	return besideAPass{pool: pool, admission: admission, records: records,
		fact: func() {
			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "test", "fact", fact,
				Handlers(record.NewStore(), testProject, engine, admission)...)
			if err != nil || result.Refusal != nil {
				t.Errorf("apply %T: %v, refusal %+v", fact, err, result.Refusal)
			}
		},
		pass: func() { runPass(t, pool, admission, pass) }}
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
		testwait.Eventually(t, "the pass to commit or to wait for the fact", func() bool {
			select {
			case <-ended:
				return true
			default:
			}
			var waits int
			err := b.pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&waits)
			return err == nil && waits == 1
		})
	}
	b.fact()
	if b.records.pass != nil {
		t.Fatal("the fact ended before the point where the pass runs")
	}
	testwait.Receive(t, "the pass to end", ended)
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
}

type issueAfterAPass struct {
	Status          string
	Phase           phase.Phase
	Waits, Slot     bool
	StoppedBy, View string
	Title           string
	Starts          int
}

// A fact writes an issue's whole row from a copy that it read. Each case has a pass of admission commit after each read of
// the issue that comes before that write, and expects what the fact and the pass leave when one of them runs after the other.
func TestAPassInsideAFactLosesNothing(t *testing.T) {
	t.Parallel()
	const queued, answered, tree, child, ended, carried = "LEGION-168", "LEGION-100", "LEGION-200", "LEGION-201", "LEGION-700", "LEGION-301"
	seedQueued := func(t *testing.T, pool *pgxpool.Pool) { putIssue(t, pool, queuedRoot(queued, "", "A", 1)) }
	seedAnswered := func(t *testing.T, pool *pgxpool.Pool) {
		awaitingRoot(t, pool, record.Awaiting{Ask: "ask-old", Since: seqMark(10), AnsweredAt: new(fixedNow), AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-old"})
		seedGate(t, pool, record.DesignGate{Issue: answered, ArtifactID: "artifact-root", LatestVersion: 3, Basis: &record.GateBasis{Issue: pendingAncestor,
			ArtifactID: pendingAncestorDoc, Version: 4, Session: treeArchitect.ID, RegisteredAt: fixedNow, Pending: &record.PendingBasis{Ask: pendingAsk}}})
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
	tick := func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
		_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
		return err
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
	retitleWaiting := func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
		_, err := admission.Recover(ctx, tx, []intake.DispatchIssue{{Key: queued, ResolvedRepo: "acme/widgets", Seq: 3, Listed: true, Status: "todo",
			Title: "a new title", Rank: "A", HandedOver: true, TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 3}}}, 0, intake.DispatchConsumerPosition{Idle: true})
		return err
	}
	question := &record.RootAsk{Issue: queued, Ask: "ask-old", Kind: record.AskQuestion, Open: true, Seq: 10, WaitingOn: "human", WaitingOnSeq: 10, ByTree: true}
	pending := record.DesignGate{Issue: queued, Step: record.DesignStepSpec, ArtifactID: "artifact-root", LatestVersion: 3, Basis: &record.GateBasis{Issue: pendingAncestor,
		ArtifactID: pendingAncestorDoc, Version: 4, Session: treeArchitect.ID, RegisteredAt: fixedNow, Pending: &record.PendingBasis{Ask: pendingAsk}}}
	retitle := func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
		stored, err := record.NewStore().Issue(ctx, tx, carried)
		if err != nil {
			return err
		}
		_, err = admission.Recover(ctx, tx, []intake.DispatchIssue{{Key: carried, ResolvedRepo: "acme/widgets", Seq: 3, Listed: true,
			Status: stored.Status, Title: "a new title", Parent: ended, Rank: "B", HandedOver: true}}, 0, intake.DispatchConsumerPosition{Idle: true})
		return err
	}
	for _, tc := range []struct {
		name, issue string
		seed        func(*testing.T, *pgxpool.Pool)
		fact        intake.Fact
		pass        admissionPass
	}{
		{
			name: "another project's stop of a queued root", issue: queued, seed: seedQueued, pass: tick,
			fact: intake.StopReached{Issue: queued, By: "OTHER-1", Cause: record.StopBacklog, BySeq: 1},
		},
		{
			name: "the stop of the task of a child that waits for its first phase", issue: child, seed: seedChild, pass: tick,
			fact: intake.TaskStopped{Issue: child, Task: plan.DefaultTask, By: ownersArchitect(t, tree), Generation: 1},
		},
		{
			name: "a tester's move back of a carried child that waits as a root", issue: carried, seed: seedCarried, pass: retitle,
			fact: intake.BackwardMove{Issue: carried, Requester: claim.RoleTester, To: phase.Implementing, Reason: "the change drops a line"},
		},
		{
			name: "a registration that makes an answered root's spec a view", issue: answered, seed: seedAnswered, pass: tick,
			fact: intake.GateRegistered{Issue: answered, Step: record.DesignStepSpec, ArtifactID: "artifact-root", Version: 3, DispatchVersion: 3,
				ViewOf: pendingAncestor, Generation: 1},
		},
		{
			name: "a review of an answered root's own document that ends its step's wait on an ancestor", issue: answered, seed: seedAnswered, pass: tick,
			fact: intake.DispatchArtifact{Key: answered, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 3, Latest: 3,
				Reason: "name the rollback path", Actor: alice, Mark: seqMark(20)},
		},
		{
			name: "a person's answer to a queued root", issue: queued, seed: seedWaiting(question, nil), pass: retitleWaiting,
			fact: intake.DispatchAskClosed{Key: queued, Ask: "ask-old", Kind: record.AskQuestion, State: "answered", Actor: alice, Mark: seqMark(20)},
		},
		{
			name: "a person's reply to a queued root", issue: queued, seed: seedWaiting(question, nil), pass: retitleWaiting,
			fact: intake.DispatchAskReply{Key: queued, Ask: "ask-old", Kind: record.AskQuestion, WaitingOn: "agent", Actor: alice, Mark: seqMark(20)},
		},
		{
			name: "the end of a question of a queued root by Dispatch", issue: queued, seed: seedWaiting(question, nil), pass: retitleWaiting,
			fact: intake.DispatchAskRestored{Key: queued, Ask: "ask-old", Kind: record.AskQuestion, Mark: seqMark(20)},
		},
		{
			name: "a read that ends the step of a queued root on an ancestor's request", issue: queued, seed: seedWaiting(nil, &pending), pass: retitleWaiting,
			fact: intake.PendingBasisRead{Issue: queued, Step: record.DesignStepSpec, Generation: 1, ArtifactID: "artifact-root", BasisArtifactID: pendingAncestorDoc,
				BasisVersion: 4, Ask: pendingAsk, RegisteredAt: fixedNow, Read: intake.BasisRead{Approval: dispatch.Approval{IssueKey: pendingAncestor, LatestVersion: 5},
					Ancestor: intake.AncestorRead{Status: "in_progress", HandedOver: true}}},
		},
		{
			name: "a review read for a gate of a queued root above the version that Dispatch holds", issue: queued,
			seed: seedWaiting(nil, &record.DesignGate{Issue: queued, ArtifactID: "artifact-root", LatestVersion: 4}), pass: retitleWaiting,
			fact: intake.GateAboveDispatch{Generation: 1, Above: 4, Read: intake.DispatchArtifact{Key: queued, ArtifactID: "artifact-root",
				Kind: intake.DispatchArtifactChangesRequested, Version: 3, Latest: 3, Reason: "name the rollback path", Actor: alice, Mark: seqMark(20)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			expectOneOrder(t, func(after int) besideAPass {
				b := newBesideAPass(t, tc.issue, after, tc.fact, tc.pass)
				tc.seed(t, b.pool)
				return b
			}, func(b besideAPass) issueAfterAPass {
				settleOwedPasses(t, b.pool, b.admission)
				runPass(t, b.pool, b.admission, tick)
				stored := issue(t, b.pool, tc.issue)
				return issueAfterAPass{Status: stored.Status, Phase: stored.Phase, Waits: stored.Awaiting != nil, Slot: holdsSlot(t, b.pool, tc.issue),
					StoppedBy: stored.StoppedBy, View: stored.ViewOf, Title: stored.Title, Starts: architectStarts(t, b.pool, tc.issue)}
			})
		})
	}
}

// An event of a document writes no root and no gate unless a gate names the document. Most versions are of plans and notes,
// and one of those does not wait while a pass of admission holds the lock of admission.
func TestOnlyAnEventOfAGatedDocumentWaitsForAPass(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		artifact string
		waits    bool
	}{
		"a document that no gate names": {artifact: "artifact-notes"},
		"the document of a root's gate": {artifact: "artifact-root", waits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmissionWithGate(t, 1, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedSlotted(t, pool, "LEGION-100", "A")
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 3})
			event := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: tc.artifact, Kind: intake.DispatchArtifactVersion, Version: 4, Latest: 4,
				Actor: treeArchitect, Mark: seqMark(20)}
			ended := make(chan error, 1)
			waited := false
			if err := store.TransactAdmission(t.Context(), testpg.ForProject(pool), func(context.Context, pgx.Tx) error {
				applied := applying(pool, "dispatch", "version", event, Handlers(record.NewStore(), testProject, admission.engine, admission)...)
				testwait.Eventually(t, "the event to commit or to wait for the pass", func() bool {
					select {
					case err := <-applied:
						ended <- err
						return true
					default:
					}
					var blocked int
					err := pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&blocked)
					waited = err == nil && blocked == 1
					return waited
				})
				if waited {
					go func() { ended <- <-applied }()
				}
				return nil
			}); err != nil {
				t.Fatalf("hold the lock of admission: %v", err)
			}
			if err := testwait.Receive(t, "the event to end", ended); err != nil {
				t.Fatalf("apply the version: %v", err)
			}
			if waited != tc.waits {
				t.Errorf("the version of %s waited for the pass: %t, want %t", tc.artifact, waited, tc.waits)
			}
		})
	}
}
