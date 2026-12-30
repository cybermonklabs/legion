package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/config"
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

type passPoint int

const (
	beforeTheWrite passPoint = iota
	afterTheRead
	afterTheBasisGates
)

type passInsideAFact struct {
	record.Store
	issue string
	at    passPoint
	pass  func()
}

func (p *passInsideAFact) reach(at passPoint) {
	if pass := p.pass; at == p.at && pass != nil {
		p.pass = nil
		pass()
	}
}

func (p *passInsideAFact) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := p.Store.Issue(ctx, tx, key)
	if key == p.issue {
		p.reach(afterTheRead)
	}
	return issue, err
}

func (p *passInsideAFact) GatesForBasisArtifact(ctx context.Context, tx pgx.Tx, artifact string) ([]record.DesignGate, error) {
	gates, err := p.Store.GatesForBasisArtifact(ctx, tx, artifact)
	p.reach(afterTheBasisGates)
	return gates, err
}

func (p *passInsideAFact) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, stands record.PhaseCopy) error {
	if issue.Key == p.issue {
		p.reach(beforeTheWrite)
	}
	return p.Store.PutStanding(ctx, tx, issue, stands)
}

type besideAPass struct {
	pool      *pgxpool.Pool
	admission *Admission
	records   *passInsideAFact
	fact      func()
	pass      func()
}

func newBesideAPass(t *testing.T, key string, at passPoint, fact intake.Fact, pass func(context.Context, pgx.Tx, *Admission) error) besideAPass {
	t.Helper()
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	records := &passInsideAFact{Store: record.NewStore(), issue: key, at: at}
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
		pass: func() {
			if err := store.TransactAdmission(context.Background(), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
				return pass(ctx, tx, admission)
			}); err != nil {
				t.Errorf("the pass of admission: %v", err)
			}
		}}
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

func expectOneOrder[L comparable](t *testing.T, begin func() besideAPass, left func(besideAPass) L) {
	t.Helper()
	factFirst, passFirst, inside := begin(), begin(), begin()
	factFirst.fact()
	factFirst.pass()
	passFirst.pass()
	passFirst.fact()
	inside.passInside(t)
	first, second, got := left(factFirst), left(passFirst), left(inside)
	t.Logf("the fact first %+v, the pass first %+v, the pass inside %+v", first, second, got)
	if got != first && got != second {
		t.Errorf("a pass that committed inside the fact left %+v, want what one order leaves: the fact first %+v, the pass first %+v", got, first, second)
	}
}

type issueAfterAPass struct {
	Status          string
	Phase           phase.Phase
	Waits, Slot     bool
	StoppedBy, View string
	Starts          int
}

// A fact writes an issue's whole row from the copy that it read. Each case has a pass of admission commit between that read
// and that write, and expects what the fact and the pass leave when one of them runs after the other. The stop of a root
// locks its lifecycle, and the stop of a task writes the plan, before the issue's row, so their passes run right after the read.
func TestAPassInsideAFactLosesNothing(t *testing.T) {
	t.Parallel()
	const queued, answered, tree, child = "LEGION-168", "LEGION-100", "LEGION-200", "LEGION-201"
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
	tick := func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
		_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
		return err
	}
	for _, tc := range []struct {
		name, issue string
		seed        func(*testing.T, *pgxpool.Pool)
		at          passPoint
		fact        intake.Fact
	}{
		{
			name: "another project's stop of a queued root", issue: queued, seed: seedQueued, at: afterTheRead,
			fact: intake.StopReached{Issue: queued, By: "OTHER-1", Cause: record.StopBacklog, BySeq: 1},
		},
		{
			name: "the stop of the task of a child that waits for its first phase", issue: child, seed: seedChild, at: afterTheRead,
			fact: intake.TaskStopped{Issue: child, Task: plan.DefaultTask, By: ownersArchitect(t, tree), Generation: 1},
		},
		{
			name: "a registration that makes an answered root's spec a view", issue: answered, seed: seedAnswered,
			fact: intake.GateRegistered{Issue: answered, Step: record.DesignStepSpec, ArtifactID: "artifact-root", Version: 3, DispatchVersion: 3,
				ViewOf: pendingAncestor, Generation: 1},
		},
		{
			name: "a review of an answered root's own document that ends its step's wait on an ancestor", issue: answered, seed: seedAnswered,
			fact: intake.DispatchArtifact{Key: answered, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 3, Latest: 3,
				Reason: "name the rollback path", Actor: alice, Mark: seqMark(20)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			expectOneOrder(t, func() besideAPass {
				b := newBesideAPass(t, tc.issue, tc.at, tc.fact, tick)
				tc.seed(t, b.pool)
				return b
			}, func(b besideAPass) issueAfterAPass {
				settleOwedPasses(t, b.pool, b.admission)
				b.pass()
				stored := issue(t, b.pool, tc.issue)
				return issueAfterAPass{Status: stored.Status, Phase: stored.Phase, Waits: stored.Awaiting != nil, Slot: holdsSlot(t, b.pool, tc.issue),
					StoppedBy: stored.StoppedBy, View: stored.ViewOf, Starts: architectStarts(t, b.pool, tc.issue)}
			})
		})
	}
}

type gatesAfterAPass struct {
	Readmitted          bool
	RootOpen, ChildOpen bool
}

// A listing pass re-admits a child of an ended tree as a root and copies the old root's gate to it. Here the pass commits
// after the end of an ancestor's approval listed the gates that rest on it, and before that end closes them. The record has
// the child at todo without its label, and the listing shows the label alone as new: a listing that also moves the child is
// settled under the project barrier (NeedsRetainedListing), where the two cannot meet.
func TestTheEndOfAnApprovalClosesTheGateThatAPassCopies(t *testing.T) {
	t.Parallel()
	end := intake.DispatchArtifact{Key: carryAncestor, ArtifactID: carryBasisDoc, Kind: intake.DispatchArtifactDigest, Version: 4, Latest: 4,
		Verdict: new(false), Mark: seqMark(50)}
	listed := intake.DispatchIssue{Key: carryChild, ResolvedRepo: "acme/widgets", Seq: 2, Listed: true, Status: "todo",
		Title: carryChild, Parent: carryRoot, Rank: "B", HandedOver: true}
	expectOneOrder(t, func() besideAPass {
		b := newBesideAPass(t, carryRoot, afterTheBasisGates, end, func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
			_, err := admission.Recover(ctx, tx, []intake.DispatchIssue{listed}, 0, intake.DispatchConsumerPosition{Idle: true})
			return err
		})
		seedCarry(t, b.pool, nil, carriedOnBasis())
		child := issue(t, b.pool, carryChild)
		child.Status, child.DispatchStatus, child.TodoMoveSeq, child.HandedOver = "todo", "todo", 1, false
		putIssue(t, b.pool, child)
		return b
	}, func(b besideAPass) gatesAfterAPass {
		left := gatesAfterAPass{Readmitted: issue(t, b.pool, carryChild).Tree == carryChild,
			RootOpen: record.GateOpen(*storedGate(t, b.pool, carryRoot)), ChildOpen: record.GateOpen(childGates(t, b.pool)[record.DesignStepSpec])}
		if !left.Readmitted {
			t.Errorf("%s stands in the tree of %s, want the pass to have made it a root", carryChild, carryRoot)
		}
		return left
	})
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
