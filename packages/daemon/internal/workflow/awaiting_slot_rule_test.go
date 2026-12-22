package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The spec's rule, restored: a root enters awaiting_person only while it holds an admission
// row, so only a root whose design gate has never opened, whose architect is writing the spec
// and holds the whole of the tree's work (dispatch://INFRA-980, "Which issue needs a slot",
// line 65).
//
// A root whose gate has opened waits for its children instead. While it holds its row, the row
// alone cannot tell the two apart: rule 0 reads the row to say the daemon has started this root
// at all, and AtWork is what says its architect still has work of its own to hand over. (Such a
// root gives its row back while an open child holds its first phase, as any started issue that
// waits on another issue does, blockers.waitsOf; this test reads the decision with the row held.)
// Sending such a root into
// awaiting_person takes every first-phase member of its tree out of the waiting line
// (record.Waiting drops the members of a root waiting on a person), so the children it is
// waiting for can never start; the controller is told of a wait the root has no work for; and
// the next pass answers the wait as an approval, because the gate is open, which clears what
// the architect handed to the person.
func TestARootWhoseGateHasOpenedEntersNoWaitOnAPerson(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Phase: phase.Admitted,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, DeclaredSeq: 9}
	approved := 1
	opened := record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}
	rows := map[record.DesignStep]record.DesignGate{record.DesignStepSpec: opened}

	decision := decideAwait(awaitView{Root: root, Slotted: true, Gates: rows})
	if decision.Act != actStay {
		t.Fatalf("the decision for a root whose gate has opened = %+v, want it left where it stands: its architect has no work of its own to hand over, and its children are waiting for their rows", decision)
	}

	// The control: the same root before its gate ever opened, where the architect is writing the
	// spec, is not stopped by this rule — whatever the rest of the rules then decide, rule 0 is
	// not what answers it.
	writing := opened
	writing.ApprovedVersion, writing.EverOpened = nil, false
	if decision := decideAwait(awaitView{Root: root, Slotted: true, Gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: writing}}); decision.Why == neverStarted {
		t.Fatalf("a root whose gate has never opened and holds its row is stopped by the row rule: that root is the one the wait is for")
	}
}

// neverStarted is rule 0's answer for a root the daemon has not started, word for word as
// workflow's decideAwait writes it (awaiting_reconcile.go). Two facts say the daemon started a
// root: the row it holds, and the mark of a row a pass took back for a wait on another issue
// (record.Issue.ReleasedForWaitAt, blockers.waitsOf). The row says the daemon started the issue
// rather than that a worker of it has work, since an issue keeps its row while it waits on a
// person as well, and while it waits on its review (record.KeepsSlot).
const neverStarted = "the daemon has not started it, so it holds no admission slot"

// A root that gave its row back to wait on its open child was started, though it holds no row:
// rule 0 keeps it out of a wait on a person because its gate has opened, and says so, never
// that the daemon has not started it. The debug log of ReconcileAwaiting prints this reason.
func TestARootReleasedForAWaitIsNotReadAsNeverStarted(t *testing.T) {
	t.Parallel()
	view := awaitRootView()
	released := time.Date(2026, 9, 22, 22, 0, 0, 0, time.UTC)
	view.Root.Phase, view.Root.ReleasedForWaitAt = phase.Admitted, &released
	view.Slotted = false
	view.Gates = specGates(record.DesignGate{Issue: view.Root.Key, Step: record.DesignStepSpec, ArtifactID: "spec",
		LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	decision := decideAwait(view)
	const opened = "it is not an admitted root of a tree in the workflow whose spec its architect is still writing"
	if decision.Act != actStay || decision.Why != opened {
		t.Fatalf("the decision for a root released for a wait on its child = %+v, want it left where it stands for %q: the daemon started it", decision, opened)
	}
}

// A root re-admitted and still waiting in line for its row holds none, so it enters no wait on
// a person however its hand-back stands. Re-admission clears the mark (record.Store.StartHandout),
// but the architect of the generation before is live until the linger's queued suspend runs, and
// a declaration of its makes the mark non-zero again, so rule 1 does not keep such a root out.
// Rule 0 does, and only because it reads the root's own row: the row says the daemon started
// this root, and one that was never promoted holds none. Were it to enter the wait, the next
// pass would promote it as an answered root rather than through its admission — no lifecycle
// opened, no issue branch written — and the pass after that would read an in_progress root of
// no running tree and let it linger (admit's releaseUnslotted). (Round 4, the reviewer's
// medium finding on rule 0.)
func TestAQueuedRootWithAHandBackEntersNoWaitOnAPerson(t *testing.T) {
	t.Parallel()
	view := awaitRootView()
	view.Root.Generation, view.Root.Status, view.Root.DispatchStatus = 2, "todo", "todo"
	view.Slotted = false
	if decision := decideAwait(view); decision.Act != actStay || decision.Why != neverStarted {
		t.Fatalf("the decision for a re-admitted root still waiting in line = %+v, want it left where it stands: the daemon never started it", decision)
	}

	// The control: the same root once admission promoted it and gave it its row enters the wait.
	view.Slotted = true
	if decision := decideAwait(view); decision.Act != actEnter {
		t.Fatalf("the decision for the same root holding its row = %+v, want it to enter the wait", decision)
	}
}

// ReconcileAwaiting reads the admission rows of the record, so the rule above holds of the pass
// and not only of its decision: over one record holding two roots that have each handed a
// question to a person, it moves the one the daemon started, which holds a row, and leaves the
// one still waiting in line, which holds none.
func TestReconcileAwaitingMovesOnlyTheRootHoldingItsSlot(t *testing.T) {
	t.Parallel()
	const slottedKey, queuedKey = "LEGION-208", "LEGION-300"
	pool := migratedPool(t)
	slotted := askRoot()
	slotted.HandedOver = true
	queued := record.Issue{Key: queuedKey, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: queuedKey,
		Project: "LEGION", Title: "a root waiting in line", Phase: phase.Admitted, Generation: 2, Status: "todo", DispatchStatus: "todo",
		Rank: "V", HandedOver: true, LastDispatchSeq: 1}
	handedBack := record.EventMark{Seq: 5, At: time.Date(2026, 9, 22, 23, 0, 0, 0, time.UTC)}
	for _, root := range []record.Issue{slotted, queued} {
		seedIssue(t, pool, root)
		seedArchitectWorking(t, pool, root)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			store := record.NewStore()
			if err := store.PutRootAsk(context.Background(), tx, record.RootAsk{Issue: root.Key, Ask: "ask-" + root.Key,
				Kind: record.AskQuestion, Open: true, Seq: 5, WaitingOn: "human", WaitingOnSeq: 5, ByTree: true}); err != nil {
				return err
			}
			return store.Declare(context.Background(), tx, root.Key, handedBack)
		})
	}
	seedSlot(t, pool, record.Slot{Issue: slottedKey, Index: 0, AdmittedAt: time.Date(2026, 9, 22, 22, 0, 0, 0, time.UTC)})

	entered := reconcileRoots(t, pool, slottedKey, queuedKey)
	if len(entered) != 1 || entered[0] != slottedKey {
		t.Fatalf("the roots that entered the wait = %v, want only the one the daemon started, which holds a row", entered)
	}
	if got := phaseOf(t, pool, queuedKey); got != phase.Admitted {
		t.Fatalf("the root still waiting in line = %s, want it left admitted: the daemon never started it, so it holds no row", got)
	}
	if got := phaseOf(t, pool, slottedKey); got != phase.AwaitingPerson {
		t.Fatalf("the root holding its row = %s, want it waiting on its person", got)
	}
}

func seedWaitManager(t *testing.T, pool *pgxpool.Pool, key, tree string, moved bool) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutIssueManager(t.Context(), tx, key, record.Manager{
			Tree: tree, ManagedAway: moved, Operation: "53d3c7f4-fce4-45e6-8e68-9700f4aeb03d",
		})
	})
}

func TestReconcileAwaitingUsesLifecycleMembershipBeforeEnvironmentJoin(t *testing.T) {
	t.Parallel()
	const other, work = "LEGION-210", "LEGION-211"
	for _, tc := range []struct {
		name, environment, parent, manager string
		moved                              bool
		want                               phase.Phase
	}{
		{"incoming work inhibits the wait", other, "LEGION-208", "LEGION-208", true, phase.Admitted},
		{"outgoing work does not inhibit the wait", "LEGION-208", other, other, true, phase.AwaitingPerson},
		{"ordinary work inhibits the wait", "LEGION-208", "LEGION-208", "", false, phase.Admitted},
		{"kept parent still inhibits the wait", "LEGION-208", "LEGION-208", other, false, phase.Admitted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := askRoot()
			root.HandedOver = true
			seedIssue(t, pool, root)
			seedArchitectWorking(t, pool, root)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: cwAt})
			seedQuestion(t, pool, "ask-q", 5)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().Declare(t.Context(), tx, root.Key, record.EventMark{Seq: 5, At: cwAt})
			})
			otherRoot := askRoot()
			otherRoot.Key, otherRoot.Tree = other, other
			seedIssue(t, pool, otherRoot)
			member := root
			member.Key, member.Tree, member.Parent = work, tc.environment, &tc.parent
			seedAt(t, pool, member, phase.Implementing)
			if tc.manager != "" {
				seedWaitManager(t, pool, work, tc.manager, tc.moved)
			}

			entered := reconcileRoots(t, pool, root.Key, other, work)
			got := recordedRoot(t, pool)
			if got.Phase != tc.want {
				t.Fatalf("root phase = %s, want %s (roots entering a wait: %v)", got.Phase, tc.want, entered)
			}
			if tc.want == phase.AwaitingPerson && (len(entered) != 1 || entered[0] != root.Key ||
				got.Awaiting == nil || got.Awaiting.Ask != "ask-q" || got.Awaiting.Since.Seq != 5) {
				t.Fatalf("entered = %v, wait = %+v; want only %s on ask-q from sequence 5", entered, got.Awaiting, root.Key)
			}
			if got := storedIssue(t, pool, work); got.Tree != tc.environment || got.Phase != phase.Implementing {
				t.Fatalf("running work moved to %s in %s, want %s in implementing", got.Tree, got.Phase, tc.environment)
			}
		})
	}
}

func TestReconcileAwaitingAnswersOnlyTheLifecycleRootsRegisteredGate(t *testing.T) {
	t.Parallel()
	const receiver, document = "LEGION-210", "artifact-208"
	for _, tc := range []struct {
		name, approvedDocument string
		moved, wantAnswered    bool
	}{
		{"open gate of a former root does not answer its old wait", document, true, false},
		{"open gate on a different document does not answer the wait", "replacement-document", false, false},
		{"open gate on the registered document answers the wait", document, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := askRoot()
			root.Awaiting = &record.Awaiting{Artifact: document, GateVersion: 3, Since: record.EventMark{Seq: 5}}
			if tc.moved {
				governor := askRoot()
				governor.Key, governor.Tree = receiver, receiver
				seedIssue(t, pool, governor)
				root.Parent = new(receiver)
			}
			seedAt(t, pool, root, phase.AwaitingPerson)
			if tc.moved {
				seedWaitManager(t, pool, root.Key, receiver, true)
			}
			seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: tc.approvedDocument, LatestVersion: 3, ApprovedVersion: new(3)})

			if entered := reconcileRoots(t, pool, root.Key); len(entered) != 0 {
				t.Fatalf("roots entering a new wait = %v, want none", entered)
			}
			got := recordedRoot(t, pool)
			if got.Awaiting == nil || got.Awaiting.Artifact != document || got.Awaiting.GateVersion != 3 ||
				got.Awaiting.Since.Seq != 5 || got.Answered() != tc.wantAnswered {
				t.Fatalf("gate wait = %+v, want original document %s at version 3 from sequence 5, answered = %t", got.Awaiting, document, tc.wantAnswered)
			}
			want := record.AnsweredDocument{Artifact: document, Step: record.DesignStepSpec, Version: 3}
			if tc.wantAnswered && (got.Awaiting.AnsweredBy != record.AnsweredByApproval ||
				got.Awaiting.AnsweredDocument == nil || *got.Awaiting.AnsweredDocument != want) {
				t.Fatalf("gate wait = %+v, want approval of %+v", got.Awaiting, want)
			}
			if rows := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindSupervise)); len(rows) != 0 {
				t.Fatalf("gate reconciliation queued a start or stop for %s: %+v", root.Key, rows)
			}
		})
	}
}

func TestRegistrationAnswersOnlyTheLifecycleRootsWaitOnItsRegisteredDocument(t *testing.T) {
	t.Parallel()
	const receiver, previous, registered = "LEGION-210", "artifact-208", "replacement-document"
	for _, tc := range []struct {
		name  string
		moved bool
	}{
		{"current root", false},
		{"former root before its environment joins", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := askRig(t)
			root := askRoot()
			root.Awaiting = &record.Awaiting{Artifact: previous, GateVersion: 3, Since: askSeq(5)}
			if tc.moved {
				governor := askRoot()
				governor.Key, governor.Tree = receiver, receiver
				seedIssue(t, pool, governor)
				root.Parent = new(receiver)
			}
			seedAt(t, pool, root, phase.AwaitingPerson)
			seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: previous, LatestVersion: 3})
			if tc.moved {
				seedWaitManager(t, pool, root.Key, receiver, true)
			}

			apply("registered", intake.GateRegistered{Issue: root.Key, ArtifactID: registered, Version: 4, DispatchVersion: 4,
				ApprovedVersion: 4, ApprovedMark: askSeq(8), Since: askSeq(9), ReviewedBy: askPerson})
			gate := recordedGate(t, pool)
			if gate == nil || gate.ArtifactID != registered || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 4 {
				t.Fatalf("registered gate = %+v, want version 4 of %s approved on its own issue", gate, registered)
			}
			got := recordedRoot(t, pool).Awaiting
			if tc.moved {
				if got == nil || got.Artifact != previous || got.GateVersion != 3 || got.Since.Seq != 5 || got.AnsweredAt != nil {
					t.Fatalf("former root's wait = %+v; want original unanswered wait on %s version 3", got, previous)
				}
				return
			}
			want := record.AnsweredDocument{Artifact: registered, Step: record.DesignStepSpec, Version: 4}
			if got == nil || got.Artifact != registered || got.GateVersion != 4 || got.AnsweredAt == nil ||
				got.AnsweredBy != record.AnsweredByApproval || got.AnsweredDocument == nil || *got.AnsweredDocument != want {
				t.Fatalf("root's wait = %+v, want approval of the newly registered document %+v", got, want)
			}
		})
	}
}

func TestArtifactApprovalSettlesOnlyTheLifecycleRootsWaitOnThatDocument(t *testing.T) {
	t.Parallel()
	const receiver, document = "LEGION-210", "artifact-208"
	for _, tc := range []struct {
		name, waited        string
		moved, wantAnswered bool
	}{
		{"current root waiting on the same document", document, false, true},
		{"current root waiting on another document", "another-document", false, false},
		{"former root before its environment joins", document, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := askRig(t)
			root := askRoot()
			root.Awaiting = &record.Awaiting{Artifact: tc.waited, GateVersion: 3, Since: askSeq(5)}
			if tc.moved {
				governor := askRoot()
				governor.Key, governor.Tree = receiver, receiver
				seedIssue(t, pool, governor)
				root.Parent = new(receiver)
			}
			seedAt(t, pool, root, phase.AwaitingPerson)
			seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: document, LatestVersion: 3})
			if tc.moved {
				seedWaitManager(t, pool, root.Key, receiver, true)
			}

			apply("approved", intake.DispatchArtifact{Key: root.Key, ArtifactID: document, Kind: intake.DispatchArtifactApproved,
				Version: 3, Actor: askPerson, Mark: askSeq(8)})
			gate := recordedGate(t, pool)
			if gate == nil || gate.ArtifactID != document || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 3 {
				t.Fatalf("document gate = %+v, want its own approval at version 3", gate)
			}
			got := recordedRoot(t, pool).Awaiting
			if got == nil || got.Artifact != tc.waited || got.Since.Seq != 5 || (got.AnsweredAt != nil) != tc.wantAnswered {
				t.Fatalf("gate wait = %+v, want the wait on %s from sequence 5 with answered = %t", got, tc.waited, tc.wantAnswered)
			}
			want := record.AnsweredDocument{Artifact: document, Step: record.DesignStepSpec, Version: 3}
			if tc.wantAnswered && (got.AnsweredBy != record.AnsweredByApproval || got.AnsweredDocument == nil || *got.AnsweredDocument != want) {
				t.Fatalf("gate wait = %+v, want approval of %+v", got, want)
			}
		})
	}
}

// reconcileRoots runs one ReconcileAwaiting pass over keys, read from the record as they stand,
// under the root-issues design gate, and returns the roots that entered the wait.
func reconcileRoots(t *testing.T, pool *pgxpool.Pool, keys ...string) []string {
	t.Helper()
	var entered []string
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issues := make([]record.Issue, 0, len(keys))
		for _, key := range keys {
			issue, err := records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			issues = append(issues, *issue)
		}
		var err error
		entered, _, err = testEngine(config.DesignGateRootIssues, nil).ReconcileAwaiting(ctx, tx, "LEGION", issues, nil)
		return err
	}); err != nil {
		t.Fatalf("reconcile the roots that wait: %v", err)
	}
	return entered
}

// seedArchitectWorking records root's architect claim working a task it took, so the root's
// architect owes nothing (decideAwait's rule 5) and the wait may begin.
func seedArchitectWorking(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("architect token: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, 'architect', $5, 'session-architect', '', 'working', 0, 0, 0, 0)`,
		string(token), root.Project, root.Tree, root.Key, int64(root.Generation)); err != nil {
		t.Fatalf("seed the architect's claim: %v", err)
	}
}
