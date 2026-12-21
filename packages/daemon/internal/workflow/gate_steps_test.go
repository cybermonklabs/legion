package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The documents of the steps these tests gate. gateDoc is the root's primary document, which the
// spec step binds to, and criteriaDoc is its Verification document. register_gate carries no step
// of its own yet, so a registration writes the row the document it names already holds and
// records the spec step for a document no row holds: a step other than spec is given its row once
// with PutGate, to bind the document to the step, and every fact after that is the engine's own.
const criteriaDoc = "artifact-criteria"

// gatedRoot is the root whose tree these tests gate.
const gatedRoot = "LEGION-208"

// stepsEngine is the workflow engine of a deployment that gates steps, in the order it names
// them. testEngine builds the two policies a configuration file can name today; a list of its own
// is what every reader of the step set takes.
func stepsEngine(steps []record.DesignStep, log *slog.Logger) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: steps, Linger: time.Hour, ReviewAppLogin: testReviewApp,
		Repositories: testRepositories, Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, log, testCore)
}

// twoSteps is the list these tests gate: the Verification document before the primary one, so the
// step the work stands on is the first of the two that is closed.
func twoSteps() []record.DesignStep {
	return []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}
}

// bindStep records the row that binds document to step at version 1, unapproved: the registration
// that follows finds the row by its document and so writes that step's row rather than the spec's.
// Nothing is asserted of this row; the registration rewrites it at its own version.
func bindStep(t *testing.T, pool *pgxpool.Pool, step record.DesignStep, document string) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: step, ArtifactID: document, LatestVersion: 1})
}

// seedGatedTree records the root admitted in the one admission slot, carrying the legion label
// that hands it to Legion, with its architect running a turn it has taken: a root without both
// could not hand work to a person and wait on them (workflow's Unresumable and owed).
func seedGatedTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U",
		HandedOver: true, LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	// The lifecycle, not the slot, is what says the tree runs: a slot counts one issue at work
	// (record.TreeLive), so the waiting line reads nothing of this tree without it.
	seedTreeLifecycle(t, pool, gatedRoot)
	seedArchitectClaim(t, pool, gatedRoot)
}

// seedArchitectClaim records root's architect as a live session that owes nothing (workflow's
// owed), so an admission pass may decide the root waits on a person.
func seedArchitectClaim(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("architect token of %s: %v", root, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $2, 'architect', 1, 'session-architect', '', 'working', 0, 0, 0, 0)`, string(token), root); err != nil {
		t.Fatalf("seed the architect claim of %s: %v", root, err)
	}
}

// stepApproval is a person's approval of version of document, keyed by the issue that owns it.
func stepApproval(key, document string, version int, mark record.EventMark) intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: key, ArtifactID: document, Kind: intake.DispatchArtifactApproved, Version: version,
		Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: mark}
}

// noticesOfKind is every notice of that kind the outbox holds for issue, in order.
func noticesOfKind(t *testing.T, pool *pgxpool.Pool, issue string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = 'notice' and issue = $1
		and payload->>'kind' = $2 order by id`, issue, string(kind))
	if err != nil {
		t.Fatalf("read the %s notices of %s: %v", kind, issue, err)
	}
	defer rows.Close()
	notices := []record.Notice{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a %s notice of %s: %v", kind, issue, err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			t.Fatalf("decode a %s notice of %s: %v", kind, issue, err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the %s notices of %s: %v", kind, issue, err)
	}
	return notices
}

// controllerNoticesOn is the kind of every controller notice the outbox holds for issue, in the
// order the outbox wrote them.
func controllerNoticesOn(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	return outboxStrings(t, pool, `select payload->>'kind' from outbox where kind = 'controller_notice' and issue = $1 order by id`, issue)
}

// reconcileAwaiting runs one admission pass of engine over the project's records as they stand,
// and answers the roots that entered the wait, whose slots admission releases
// (admit.operation.promoteHolds).
func reconcileAwaiting(t *testing.T, pool *pgxpool.Pool, engine *Engine) []string {
	t.Helper()
	entered := []string{}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := record.NewStore().Issues(ctx, tx)
		if err != nil {
			return err
		}
		entered, _, err = engine.ReconcileAwaiting(ctx, tx, "LEGION", issues, nil)
		return err
	}); err != nil {
		t.Fatalf("reconcile the roots that wait: %v", err)
	}
	return entered
}

// admissionPass runs what admission's pass over a project's live records runs of the engine, in
// its order (admit.operation.promoteHolds): the waiting line's first-phase starts. It holds no root
// back.
func admissionPass(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	admissionPassHolding(t, pool, engine, nil)
}

// admissionPassHolding is admissionPass with the pass's own held predicate, the one a boot gives
// it for every root whose catch-up has not applied Dispatch's window yet: the pass stops at the
// first candidate the predicate names, as the real cap loop does, and decides no tree whose root
// it holds, so the pass after the catch-up's release decides that tree on the record as it
// stands then. A nil predicate holds none.
//
// It is the engine's half of admit's promoteHolds, read through the statements that pass reads,
// in its order: every issue that no longer needs its slot gives it back (releaseSlots, judged by
// record.NeedsSlot); blockers.JudgeLine then judges what each started issue waits on, and every
// one that waits gives its row back too (releaseSlotsForWaits, record.Store.ReleaseSlotForWait);
// and the line judged again after both releases (record.Waiting) says which issues' first phase
// starts, which Engine.StartFirstPhase starts — a root a shorter step list left at admitted
// among them. It leaves out what the cap decides: it promotes every candidate it reaches,
// grants no slot, starts no root's architect (a child's own architect is started by
// Engine.StartFirstPhase, so the pass queues that start) and resumes no returning issue, so an
// issue that gave its row back for a wait stands in the line (record.LineWaitingOnIssue) and is
// started by nothing here. It leaves out these steps of the real pass too: ReconcileAwaiting (run
// first there), adoptQueuedRoots, finishFencedStarts, releaseUnslotted, tellChildrenFirst, the
// second loop of releaseSlots (which clears record.Issue.ReleasedForWaitAt) and the re-read
// rounds, so it cannot prove what any of them does. internal/admit's own tests run the real pass
// with its cap.
func admissionPassHolding(t *testing.T, pool *pgxpool.Pool, engine *Engine, held func(string) bool) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), countedFixturePool(pool), func(scoped context.Context, tx pgx.Tx) error {
		scoped = engine.OpenFact(scoped)
		store := record.NewStore()
		read := func() ([]record.Issue, []record.Slot, record.LineFacts) {
			issues, err := store.Issues(scoped, tx)
			if err != nil {
				t.Fatalf("list issues: %v", err)
			}
			facts, err := record.ReadLineFacts(scoped, tx, store, "LEGION", issues, engine.cfg.Steps)
			if err != nil {
				t.Fatalf("read the line facts: %v", err)
			}
			slots, err := store.Slots(scoped, tx)
			if err != nil {
				t.Fatalf("list slots: %v", err)
			}
			return issues, slots, facts
		}
		issues, slots, facts := read()
		// Every issue that no longer needs its slot gives it back before the line is read, as the
		// real pass does (admit's releaseSlots): a root whose gate has opened holds the slot its
		// architect wrote the design in, and the line offers a slot to no issue already holding one.
		byKey := make(map[string]record.Issue, len(issues))
		for _, issue := range issues {
			byKey[issue.Key] = issue
		}
		live := record.LiveRoots(issues, facts)
		for _, slot := range slots {
			issue, recorded := byKey[slot.Issue]
			_, running := live[issue.Tree]
			if recorded && record.NeedsSlot(issue, byKey[issue.Tree], running) {
				continue
			}
			if err := store.ReleaseSlot(scoped, tx, slot.Issue); err != nil {
				t.Fatalf("release the slot of %s: %v", slot.Issue, err)
			}
		}
		issues, slots, facts = read()
		mirrored, err := store.DispatchIssues(scoped, tx, "LEGION")
		if err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
		rows := blockers.Rows(mirrored)
		// Every started issue that waits on another issue gives its row back, as the real pass does
		// after its judgement (admit's releaseSlotsForWaits), and the line is judged again on the
		// state that release leaves.
		rows, facts, _, _, err = blockers.JudgeLine(scoped, tx, store, "LEGION", issues, slots, facts, rows, time.Now())
		if err != nil {
			t.Fatalf("judge the line: %v", err)
		}
		for _, slot := range slots {
			if _, waits := facts.Waits[slot.Issue]; !waits {
				continue
			}
			if err := store.ReleaseSlotForWait(scoped, tx, slot.Issue, time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)); err != nil {
				t.Fatalf("release the slot of %s for what it waits on: %v", slot.Issue, err)
			}
		}
		issues, slots, facts = read()
		rows, _, line, _, err := blockers.JudgeLine(scoped, tx, store, "LEGION", issues, slots, facts, rows, time.Now())
		if err != nil {
			t.Fatalf("judge the line again: %v", err)
		}
		for _, entry := range line {
			// The real pass stops at the first candidate a hold holds, because the cap counts
			// issues and everything behind it competes for the same slots.
			if held != nil && held(entry.Issue.Key) {
				break
			}
			if entry.Kind != record.LineFirstPhase || len(blockers.Holds(rows, entry.Issue)) > 0 {
				continue
			}
			if err := engine.StartFirstPhase(scoped, tx, entry.Issue, rows[entry.Issue.Key].Blockers); err != nil {
				t.Fatalf("StartFirstPhase %s: %v", entry.Issue.Key, err)
			}
		}
		if err := engine.SettleFact(scoped, tx); err != nil {
			return fmt.Errorf("settle: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Under two gated steps every one of them holds the tree's work. With the Verification document
// and the primary document both registered and only one approved, the root starts no phase and a
// child released into its tree is recorded and left where it stands. The approval of that step
// starts the child the gate held, and the root's own first phase then waits for that open child
// (children-first), its row given back for the wait. Both approval orders are
// driven, because the step the work stands on is the first of the configured list that is closed,
// whichever a person approved first.
func TestGatedStepsHoldEveryPhaseUntilEveryStepIsApproved(t *testing.T) {
	t.Parallel()
	orders := []struct {
		name                   string
		approvedDoc, closedDoc string
		approvedVersion        int
		closed                 record.DesignStep
		closedVersion          int
	}{
		{name: "the Verification document approved first", approvedDoc: criteriaDoc, approvedVersion: 2,
			closed: record.DesignStepSpec, closedDoc: gateDoc, closedVersion: 4},
		{name: "the primary document approved first", approvedDoc: gateDoc, approvedVersion: 4,
			closed: record.DesignStepCriteria, closedDoc: criteriaDoc, closedVersion: 2},
	}
	for _, tc := range orders {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepsEngine(twoSteps(), nil)
			apply := applyFacts(t, pool, engine)
			seedGatedTree(t, pool)
			bindStep(t, pool, record.DesignStepCriteria, criteriaDoc)

			apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 2})
			apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
			applyMirrored(t, pool, engine, "child-todo", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion",
				Seq: 2, Type: "issue.updated", Status: "todo", Title: "child", Parent: gatedRoot, Rank: "V"})

			apply("approve-one-step", stepApproval(gatedRoot, tc.approvedDoc, tc.approvedVersion, record.EventMark{Seq: 7}))
			if got := phaseOf(t, pool, gatedRoot); got != phase.Admitted {
				t.Fatalf("the root = %s with the %s step closed, want it admitted: every gated step holds its first phase", got, tc.closed)
			}
			if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
				t.Fatalf("the released child = %s with the %s step closed, want it admitted", got, tc.closed)
			}
			if started := superviseRequests(t, pool, "start"); len(started) != 0 {
				t.Fatalf("the tree started %v with the %s step closed, want nobody started", started, tc.closed)
			}

			apply("approve-the-closed-step", stepApproval(gatedRoot, tc.closedDoc, tc.closedVersion, record.EventMark{Seq: 8}))
			// The opening starts no phase itself: admission's pass gives each issue whose first
			// phase can start the slot it needs (record.Waiting's LineFirstPhase). The child
			// starts. The root's own first phase waits for that open child (children-first,
			// record.LineFacts.ChildWaits), so it stays at admitted and gives its row back for the
			// wait (blockers.waitsOf): the gate's opening is what lets the wait take the row.
			admissionPass(t, pool, engine)
			if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
				t.Fatalf("the released child = %s once every step is approved, want planning", got)
			}
			assertRootWaitsOnItsChild(t, pool, gatedRoot)
		})
	}

	// The step the root hands to a person is the first gated step that is closed, and it moves on
	// as each step is approved: with one step approved and the other's approval request still with
	// the person, the root enters the wait once, keeping the row it took at its admission, and
	// the pass after it finds nothing more to do. The wait wakes no controller, at either pass. No
	// member of this tree is in a phase, because a member that is keeps the root where it stands.
	for _, tc := range orders {
		t.Run(tc.name+", the wait on the person", func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepsEngine(twoSteps(), nil)
			apply := applyFacts(t, pool, engine)
			seedGatedTree(t, pool)
			bindStep(t, pool, record.DesignStepCriteria, criteriaDoc)

			// Each registration reads an approval request of its own document open on the person's
			// turn, so each hands that document to the person.
			apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 2,
				RequestAsk: "ask-criteria", Since: record.EventMark{Seq: 5}})
			apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4,
				RequestAsk: "ask-spec", Since: record.EventMark{Seq: 6}})
			apply("approve-one-step", stepApproval(gatedRoot, tc.approvedDoc, tc.approvedVersion, record.EventMark{Seq: 7}))

			if entered := reconcileAwaiting(t, pool, engine); len(entered) != 1 || entered[0] != gatedRoot {
				t.Fatalf("the pass returned %v, want the root alone, which hands its work to the person", entered)
			}
			waiting := recordedRoot(t, pool)
			if waiting.Phase != phase.AwaitingPerson || waiting.Awaiting == nil || waiting.Awaiting.Artifact != tc.closedDoc ||
				waiting.Awaiting.GateVersion != tc.closedVersion || waiting.Answered() {
				t.Fatalf("the root = %#v, want it waiting unanswered on %s version %d", waiting.Awaiting, tc.closedDoc, tc.closedVersion)
			}
			if told := controllerNoticesOn(t, pool, gatedRoot); len(told) != 0 {
				t.Fatalf("the controller was told %q of the root's wait, want nothing: its skill does nothing for a root that waits on a person", told)
			}

			if entered := reconcileAwaiting(t, pool, engine); len(entered) != 0 {
				t.Fatalf("a second pass returned %v, want nothing: the root waits once", entered)
			}
			if told := controllerNoticesOn(t, pool, gatedRoot); len(told) != 0 {
				t.Fatalf("the controller was told %q after a second pass, want still nothing", told)
			}
		})
	}
}

// Under a deployment that gates [criteria, spec] the step a resume speaks of (stepInQuestion) need
// not be the step whose document the act that answered the wait was of: an approval that opens the
// last closed step leaves every step open, and the resume then speaks of the first required step
// (criteria); a registration of the other step's document moves a gate wait to that document,
// whose review answers it while the step in question stays closed; a wait on a question is
// answered by a review of either document; and the step in question moves when a review of the
// other document lands after the answer. The answer records the document it was of, the step
// whose row held it and the version reviewed (record.AnsweredDocument), so the resume names that
// document and asks the predicate of that step's gate whether the person's review is still their
// word (SupersedingApproval): it never says an approval the predicate holds standing no longer
// stands, and never says a changes request the predicate holds standing asks for no revision. What
// it says of the gate of the step in question is what that gate holds. Both orders of the two
// steps are driven for an approval. (INFRA-3136 R2, the doubt left by review round 16.) A document
// registered on the step after the answer, in place of the one reviewed, is named as what that
// step holds now, the step in question or not: no changes request cleared the approval it took the
// place of, and the changes request of the document before it still stands (INFRA-3136 R29).
func TestUnderTwoGatedStepsTheResumeAsksTheReviewOfTheDocumentItWasOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// question says the root waits on a question of its architect's, ask-q: the registrations
		// hand no approval request to the person, and the question is opened after before.
		question bool
		// before is applied after the two registrations and before the pass that starts the wait.
		before []intake.Fact
		// waitDoc is the document the wait the pass starts is on, "" for the question.
		waitDoc string
		answer  intake.Fact
		// after is applied once the wait is answered, before the resume is rendered.
		after []intake.Fact
		by    record.Answer
		// reviewed is the step whose document the answering act was of, at version reviewedAt (0
		// for a newer version, which is no review).
		reviewed    record.DesignStep
		reviewedDoc string
		reviewedAt  int
		// superseded says the predicate holds the person's answering review superseded: the step
		// holds another document than the one approved.
		superseded bool
		want, not  []string
	}{
		{
			name:    "the Verification document approved first, the primary document's approval opens the last closed step",
			before:  []intake.Fact{stepApproval(gatedRoot, criteriaDoc, 5, record.EventMark{Seq: 7})},
			waitDoc: gateDoc,
			answer:  stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 8}),
			by:      record.AnsweredByApproval, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc, reviewedAt: 4,
			want: []string{"Your primary document version 4 on LEGION-208 was approved.",
				"Your Verification document is approved at version 5 and the design gate is open", DesignApprovedWake},
			not: []string{"no longer stands", "Verification document version 4"},
		},
		{
			name:    "the primary document approved first, the Verification document's approval opens the last closed step",
			before:  []intake.Fact{stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7})},
			waitDoc: criteriaDoc,
			answer:  stepApproval(gatedRoot, criteriaDoc, 5, record.EventMark{Seq: 8}),
			by:      record.AnsweredByApproval, reviewed: record.DesignStepCriteria, reviewedDoc: criteriaDoc, reviewedAt: 5,
			want: []string{"Your Verification document version 5 on LEGION-208 was approved.",
				"Your Verification document is approved at version 5 and the design gate is open", DesignApprovedWake},
			not: []string{"no longer stands"},
		},
		{
			name:    "a wait on the Verification document, answered by the primary document's approval a registration carries",
			waitDoc: criteriaDoc,
			answer: intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4, ApprovedVersion: 4,
				ApprovedMark: record.EventMark{Seq: 9}, Since: record.EventMark{Seq: 9}},
			by: record.AnsweredByApproval, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc, reviewedAt: 4,
			want: []string{"Your primary document version 4 on LEGION-208 was approved.", "Your Verification document is not approved at version 5"},
			not:  []string{"no longer stands", "Verification document version 4", DesignApprovedWake},
		},
		{
			// The criteria step is still closed, so it is the step in question, and the registration
			// of another document on the spec step after the answer leaves no row holding the
			// primary document approved. The answer records the spec step it was of
			// (record.AnsweredDocument.Step), so the resume names the primary document and the
			// document the spec step holds now, not the Verification document (INFRA-3136 R29).
			name:    "a wait on the Verification document, answered by the primary document's approval, another primary document registered after it",
			waitDoc: criteriaDoc,
			answer: intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4, ApprovedVersion: 4,
				ApprovedMark: record.EventMark{Seq: 9}, Since: record.EventMark{Seq: 9}},
			after: []intake.Fact{intake.GateRegistered{Issue: gatedRoot, ArtifactID: "artifact-other", Version: 1, Since: record.EventMark{Seq: 10}}},
			by:    record.AnsweredByApproval, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc, reviewedAt: 4, superseded: true,
			want: []string{"Your primary document version 4 on LEGION-208 was approved. That approval no longer stands: " +
				"another document, artifact-other, is now registered as your primary document.", "Your Verification document is not approved at version 5"},
			not: []string{"Your Verification document version 4", "artifact-criteria", "a later changes request", DesignApprovedWake},
		},
		{
			name:    "a wait on the primary document, answered by the Verification document's approval a registration carries",
			before:  []intake.Fact{stepApproval(gatedRoot, criteriaDoc, 5, record.EventMark{Seq: 7})},
			waitDoc: gateDoc,
			answer: intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 6,
				ApprovedVersion: 6, ApprovedMark: record.EventMark{Seq: 9}, Since: record.EventMark{Seq: 9}},
			by: record.AnsweredByApproval, reviewed: record.DesignStepCriteria, reviewedDoc: criteriaDoc, reviewedAt: 6,
			want: []string{"Your Verification document version 6 on LEGION-208 was approved.", "Your primary document is not approved at version 4"},
			not:  []string{"no longer stands", "primary document version 6", DesignApprovedWake},
		},
		{
			// The Verification document's approval of version 5 stands below its version 6, so the
			// step in question is criteria; the person's changes request of the primary document's
			// version 4 is no review of that document, and an approval of version 5 of another
			// document is nothing after it.
			name: "a wait on the Verification document, answered by the primary document's changes request a registration carries",
			before: []intake.Fact{stepApproval(gatedRoot, criteriaDoc, 5, record.EventMark{Seq: 7}),
				intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 6,
					RequestAsk: "ask-criteria", Since: record.EventMark{Seq: 8}}},
			waitDoc: criteriaDoc,
			answer: intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4, ChangesRequestedVersion: 4,
				ChangesReason: "name the rollback path", ChangesRequestedMark: record.EventMark{Seq: 10}, Since: record.EventMark{Seq: 10}},
			by: record.AnsweredByChanges, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc, reviewedAt: 4,
			want: []string{`A person requested changes to your primary document on LEGION-208 at version 4: "name the rollback path"`,
				"revise the primary document as they ask", "Your Verification document is not approved at version 6"},
			not: []string{"asks for no revision now", "changes to your Verification document"},
		},
		{
			// Both steps are closed, so the step in question is criteria; the person's approval of
			// the primary document answers the question wait and stands.
			name:     "a question wait, answered by the primary document's approval while the Verification document is closed",
			question: true,
			answer:   stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 10}),
			by:       record.AnsweredByApproval, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc, reviewedAt: 4,
			want: []string{"Your primary document version 4 on LEGION-208 was approved.", "Your Verification document is not approved at version 5"},
			not:  []string{"no longer stands", "Verification document version 4", DesignApprovedWake},
		},
		{
			// The Verification document's approval of version 5 stands below its version 6, so the
			// step in question is criteria, and the changes request is of the primary document.
			name:     "a question wait, answered by the primary document's changes request below the Verification document's approval",
			question: true,
			before: []intake.Fact{stepApproval(gatedRoot, criteriaDoc, 5, record.EventMark{Seq: 7}),
				intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 6, Since: record.EventMark{Seq: 8}}},
			answer: intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactChangesRequested, Version: 4,
				Reason: "name the rollback path", Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: record.EventMark{Seq: 10}},
			by: record.AnsweredByChanges, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc, reviewedAt: 4,
			want: []string{`A person requested changes to your primary document on LEGION-208 at version 4: "name the rollback path"`,
				"revise the primary document as they ask", "Your Verification document is not approved at version 6"},
			not: []string{"asks for no revision now", "changes to your Verification document"},
		},
		{
			// A newer version of the primary document answers the wait on it; the person's changes
			// request of the Verification document after the answer closes the criteria step, which
			// is then the step in question.
			name:    "a wait on the primary document, answered by its newer version, the Verification document closed after it",
			before:  []intake.Fact{stepApproval(gatedRoot, criteriaDoc, 5, record.EventMark{Seq: 7})},
			waitDoc: gateDoc,
			answer: intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactVersion, Version: 5,
				RequestWaitsOnAgent: true, Mark: record.EventMark{Seq: 8}},
			after: []intake.Fact{intake.DispatchArtifact{Key: gatedRoot, ArtifactID: criteriaDoc, Kind: intake.DispatchArtifactChangesRequested,
				Version: 5, Reason: "tighten the checks", Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: record.EventMark{Seq: 9}}},
			by: record.AnsweredByVersion, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc,
			want: []string{"A newer version of your primary document on LEGION-208, version 5, handed the approval request back to you.",
				"Your Verification document is not approved at version 5"},
			not: []string{"newer version of your Verification document", DesignApprovedWake},
		},
		{
			// INFRA-3136 R29: the architect registers another document on the spec step after the
			// approval of the primary document answered the wait, which starts a fresh row with no
			// approval (gateRegistered). No changes request cleared the approval: the step holds
			// another document, and the resume names it.
			name:    "a wait on the primary document, answered by its approval, another document registered on the step after it",
			before:  []intake.Fact{stepApproval(gatedRoot, criteriaDoc, 5, record.EventMark{Seq: 7})},
			waitDoc: gateDoc,
			answer:  stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 8}),
			after:   []intake.Fact{intake.GateRegistered{Issue: gatedRoot, ArtifactID: "artifact-other", Version: 1, Since: record.EventMark{Seq: 9}}},
			by:      record.AnsweredByApproval, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc, reviewedAt: 4, superseded: true,
			want: []string{"Your primary document version 4 on LEGION-208 was approved. That approval no longer stands: " +
				"another document, artifact-other, is now registered as your primary document.", "Your primary document is not approved at version 1"},
			not: []string{"a later changes request", "a later approval", DesignApprovedWake},
		},
		{
			// INFRA-3136 R29: the same registration after the person's changes request of the
			// primary document answered the wait. The review stands, and the resume says that the
			// step holds another document now.
			name:    "a wait on the primary document, answered by its changes request, another document registered on the step after it",
			before:  []intake.Fact{stepApproval(gatedRoot, criteriaDoc, 5, record.EventMark{Seq: 7})},
			waitDoc: gateDoc,
			answer: intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactChangesRequested, Version: 4,
				Reason: "name the rollback path", Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: record.EventMark{Seq: 8}},
			after: []intake.Fact{intake.GateRegistered{Issue: gatedRoot, ArtifactID: "artifact-other", Version: 1, Since: record.EventMark{Seq: 9}}},
			by:    record.AnsweredByChanges, reviewed: record.DesignStepSpec, reviewedDoc: gateDoc, reviewedAt: 4,
			want: []string{`A person requested changes to your primary document on LEGION-208 at version 4: "name the rollback path"`,
				"The review was of a document since replaced: another document, artifact-other, is now registered as your primary document.",
				"Your primary document is not approved at version 1"},
			not: []string{"asks for no revision now"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepsEngine(twoSteps(), nil)
			apply := applyFacts(t, pool, engine)
			seedGatedTree(t, pool)
			bindStep(t, pool, record.DesignStepCriteria, criteriaDoc)
			// A registration hands its document's approval request to the person, except where the
			// root waits on a question, whose wait an approval request with the person would take.
			request := func(ask string) string {
				if tc.question {
					return ""
				}
				return ask
			}
			apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 5,
				RequestAsk: request("ask-criteria"), Since: record.EventMark{Seq: 5}})
			apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4,
				RequestAsk: request("ask-spec"), Since: record.EventMark{Seq: 6}})
			for i, fact := range tc.before {
				apply(fmt.Sprintf("before-%d", i), fact)
			}
			if tc.question {
				apply("question", intake.DispatchAskOpened{Key: gatedRoot, Ask: "ask-q", Kind: record.AskQuestion, AuthorSession: askArchitect.ID,
					Mark: record.EventMark{Seq: 9}})
			}
			if entered := reconcileAwaiting(t, pool, engine); len(entered) != 1 || entered[0] != gatedRoot {
				t.Fatalf("the pass returned %v, want the root, which hands its work to the person", entered)
			}
			if waiting := recordedRoot(t, pool).Awaiting; waiting == nil || waiting.Artifact != tc.waitDoc || tc.question != (waiting.Ask == "ask-q") {
				t.Fatalf("the wait = %+v, want it on %q (the question: %t)", waiting, tc.waitDoc, tc.question)
			}

			apply("answer", tc.answer)
			answered := recordedRoot(t, pool).Awaiting
			var recorded record.AnsweredDocument
			if answered != nil && answered.AnsweredDocument != nil {
				recorded = *answered.AnsweredDocument
			}
			if want := (record.AnsweredDocument{Version: tc.reviewedAt, Artifact: tc.reviewedDoc, Step: tc.reviewed}); answered == nil ||
				answered.AnsweredAt == nil || answered.AnsweredBy != tc.by || recorded != want {
				t.Fatalf("the wait = %+v, want it answered by %s of %s on the %s step, version %d", answered, tc.by, tc.reviewedDoc, tc.reviewed,
					tc.reviewedAt)
			}
			for i, fact := range tc.after {
				apply(fmt.Sprintf("after-%d", i), fact)
			}
			var gates map[record.DesignStep]record.DesignGate
			var task string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var err error
				if gates, err = record.NewStore().GatesOf(t.Context(), tx, gatedRoot); err != nil {
					return err
				}
				task, err = ResumeAwaitedRootTask(t.Context(), tx, record.NewStore(), gatedRoot, *answered, twoSteps())
				return err
			})
			// The predicate's answer for the person's answering review is the resume's to say: it
			// may not say a review the predicate holds standing no longer stands, or the other way
			// round.
			if tc.by != record.AnsweredByVersion {
				review := Decision{Kind: record.DecisionDesignApproved, Step: tc.reviewed, Artifact: tc.reviewedDoc, Version: tc.reviewedAt}
				if tc.by == record.AnsweredByChanges {
					review.Kind, review.Mark = record.DecisionDesignChangesRequested, answered.Since
				}
				if superseded := SupersedingApproval(gateOf(gates, tc.reviewed), true, review); (superseded != nil) != tc.superseded {
					t.Fatalf("SupersedingApproval(the %s gate, %+v) = %+v, want it superseded: %t", tc.reviewed, review, superseded, tc.superseded)
				}
			}
			for _, want := range tc.want {
				if !strings.Contains(task, want) {
					t.Errorf("resume task %q, want it to name %q", task, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(task, not) {
					t.Errorf("resume task %q, want no %q", task, not)
				}
			}
		})
	}
}

// A person's changes request reaches the step whose document they reviewed and no other. With
// both steps open, a changes request on the Verification document closes the criteria step,
// leaves the spec step open, and tells the architect once with the reason the person gave.
func TestGatedStepsAChangesRequestOnOneStepLeavesTheOtherOpen(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepsEngine(twoSteps(), nil)
	apply := applyFacts(t, pool, engine)
	seedGatedTree(t, pool)
	bindStep(t, pool, record.DesignStepCriteria, criteriaDoc)

	// Each registration carries the approval its read of Dispatch found, so both steps open.
	reviewer := dispatch.Actor{Kind: "user", ID: "alice"}
	apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 2, ApprovedVersion: 2, ReviewedBy: reviewer})
	apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4, ApprovedVersion: 4, ReviewedBy: reviewer})
	// The opening starts no phase itself: admission's pass gives each issue whose first phase
	// can start the slot it needs (record.Waiting's LineFirstPhase).
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("the root = %s with both steps approved, want planning", got)
	}

	apply("changes-on-the-verification-document", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: criteriaDoc,
		Kind: intake.DispatchArtifactChangesRequested, Version: 2, Reason: "tighten the criteria", Actor: reviewer,
		Mark: record.EventMark{Seq: 9}})

	gates := gatesOf(t, pool, gatedRoot)
	criteria, spec := gates[record.DesignStepCriteria], gates[record.DesignStepSpec]
	if criteria.ApprovedVersion != nil {
		t.Fatalf("the criteria step keeps approved version %v, want the changes request to close it", criteria.ApprovedVersion)
	}
	if spec.ApprovedVersion == nil || *spec.ApprovedVersion != 4 {
		t.Fatalf("the spec step = approved %v at version %d, want it left open at 4: the person reviewed another document",
			spec.ApprovedVersion, spec.LatestVersion)
	}
	// The notice carries the version and the reason of the review, which is what tells the
	// criteria step's review from the spec step's: the two documents stand at versions of their
	// own. Its reference is the issue's primary document whatever step was reviewed, so the
	// version is the only part of it that names the document the person read.
	told := noticesOfKind(t, pool, gatedRoot, "design-changes-requested")
	if len(told) != 1 || told[0].Version != 2 || told[0].Reason != "tighten the criteria" {
		t.Fatalf("design-changes-requested notices = %#v, want one of version 2 with the person's reason", told)
	}
}

// gatesOf is every design gate issue holds, by step.
func gatesOf(t *testing.T, pool *pgxpool.Pool, issue string) map[record.DesignStep]record.DesignGate {
	t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		gates, err = record.NewStore().GatesOf(t.Context(), tx, issue)
		return err
	})
	return gates
}

// A hand-over carries a copy of every step of its old root's gate, and each copy holds the new
// root's work until it is open. The carry itself is admission's (internal/admit's test of this
// name drives it); here the new root holds the two copies the carry left, its architect's
// catch-up says the gate was carried and names both steps, and the approval of the old root's
// Verification document opens the copy that was closed, which starts the new root's first phase.
func TestGatedStepsCarryEveryStepToAHandedOverChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepsEngine(twoSteps(), nil)
	apply := applyFacts(t, pool, engine)
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "the old root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U"}, phase.Done)
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-209", Project: "LEGION", Title: "the carried root", Parent: new(gatedRoot), Phase: phase.Admitted, Generation: 2,
		Status: "in_progress", Rank: "V", HandedOver: true, HandedOverFrom: gatedRoot, LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	seedTreeLifecycle(t, pool, "LEGION-209")
	// The old root's own rows, and the copies the hand-over left on the new root: the Verification
	// document took a new version while the old tree lingered, so that step's copy is closed.
	for _, issue := range []string{gatedRoot, "LEGION-209"} {
		seedGate(t, pool, record.DesignGate{Issue: issue, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, LatestVersion: 2, ApprovedVersion: new(1)})
		seedGate(t, pool, record.DesignGate{Issue: issue, Step: record.DesignStepSpec, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4)})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutHandedOverRoot(t.Context(), tx, record.HandedOverRoot{Issue: "LEGION-209", Generation: 2, GateCarried: true})
	})

	claimReady(t, pool, engine, "LEGION-209", claim.RoleArchitect, 1)
	caught := lastCatchUp(t, pool)
	if !caught.HandedOver || !caught.Carried {
		t.Fatalf("the catch-up says handed over %t, carried %t; want both of a root whose gate came with it", caught.HandedOver, caught.Carried)
	}
	want := []record.CatchUpGate{
		{Step: record.DesignStepCriteria, Gated: true, Artifact: criteriaDoc, Version: 2, Approved: 1},
		{Step: record.DesignStepSpec, Gated: true, Artifact: gateDoc, Version: 4, Approved: 4, Open: true},
	}
	if fmt.Sprint(caught.Gates) != fmt.Sprint(want) {
		t.Fatalf("the catch-up states %#v, want one entry for each carried step: %#v", caught.Gates, want)
	}
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the carried root = %s while a carried step is closed, want it admitted", got)
	}

	apply("approve-the-old-document", stepApproval(gatedRoot, criteriaDoc, 2, record.EventMark{Seq: 9}))
	// The opening starts no phase itself: admission's pass gives the carried root the slot its
	// first phase needs (record.Waiting's LineFirstPhase).
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
		t.Fatalf("the carried root = %s once every carried step is open, want planning", got)
	}
	opened := noticesOfKind(t, pool, "LEGION-209", "carried-gate-opened")
	if len(opened) != 1 || opened[0].Version != 2 {
		t.Fatalf("the carried root's notices = %#v, want one carried-gate-opened of version 2", opened)
	}
}

// Every design decision a notice carries names the document the person reviewed, because a
// decision nobody in its tree hears is kept and relayed under that reference, newest per
// reference (the outbox's parkDecision, record.Store.AddParkedDecision): two steps of one root
// that answered to one reference would replace each other's decision. The spec step keeps the
// reference it has always had, so a one-step deployment's decisions are keyed as before.
func TestGatedStepsNameEachStepsOwnDocumentOnItsDecision(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepsEngine(twoSteps(), nil)
	apply := applyFacts(t, pool, engine)
	seedGatedTree(t, pool)
	bindStep(t, pool, record.DesignStepCriteria, criteriaDoc)

	apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 3})
	apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
	apply("approve-criteria", stepApproval(gatedRoot, criteriaDoc, 3, record.EventMark{Seq: 7}))
	apply("changes-on-the-spec", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactChangesRequested,
		Version: 4, Reason: "say what it does not do", Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: record.EventMark{Seq: 8}})

	approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
	if len(approved) != 1 || approved[0].Ref != "dispatch://"+gatedRoot+"/artifact/verification-md" {
		t.Fatalf("design-approved notices = %#v, want one naming the Verification document", approved)
	}
	changes := noticesOfKind(t, pool, gatedRoot, "design-changes-requested")
	if len(changes) != 1 || changes[0].Ref != "dispatch://"+gatedRoot+"/spec" {
		t.Fatalf("design-changes-requested notices = %#v, want one naming the spec, the reference that document has always had", changes)
	}
}

// A step the deployment gates that nobody has registered holds the tree's work and asks nobody:
// the root starts no phase and does not enter the wait on a person, because the record knows no
// document to ask a person about. The same root with that step registered and closed does wait,
// which is what tells the two apart, and it starts once that step is registered and approved.
// Neither root tells the controller anything.
func TestUnregisteredStepHoldsTheWorkAndRaisesNoWait(t *testing.T) {
	t.Parallel()
	steps := twoSteps()
	t.Run("the step nobody registered", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepsEngine(steps, nil)
		apply := applyFacts(t, pool, engine)
		seedGatedTree(t, pool)

		// The spec step alone is registered and approved, each through its own fact; the
		// criteria step has no row at all.
		apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4,
			RequestAsk: "ask-spec", Since: record.EventMark{Seq: 5}})
		apply("approve-spec", stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 6}))
		if got := phaseOf(t, pool, gatedRoot); got != phase.Admitted {
			t.Fatalf("the root = %s with the criteria step unregistered, want it admitted", got)
		}

		reconcileAwaiting(t, pool, engine)
		if got := recordedRoot(t, pool).Phase; got != phase.Admitted {
			t.Fatalf("the root = %s after an admission pass, want it admitted: an unregistered step asks nobody", got)
		}
		if told := controllerNoticesOn(t, pool, gatedRoot); len(told) != 0 {
			t.Fatalf("the controller was told %q, want nothing for a step nobody registered", told)
		}

		bindStep(t, pool, record.DesignStepCriteria, criteriaDoc)
		apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 3})
		if got := phaseOf(t, pool, gatedRoot); got != phase.Admitted {
			t.Fatalf("the root = %s with the criteria step registered and closed, want it admitted", got)
		}
		apply("approve-criteria", stepApproval(gatedRoot, criteriaDoc, 3, record.EventMark{Seq: 8}))
		admissionPass(t, pool, engine)
		if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
			t.Fatalf("the root = %s once the criteria step is registered and approved, want planning", got)
		}
	})

	t.Run("the step registered and unapproved", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepsEngine(steps, nil)
		apply := applyFacts(t, pool, engine)
		seedGatedTree(t, pool)
		bindStep(t, pool, record.DesignStepCriteria, criteriaDoc)

		apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4,
			RequestAsk: "ask-spec", Since: record.EventMark{Seq: 5}})
		apply("approve-spec", stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 6}))
		apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 3,
			RequestAsk: "ask-criteria", Since: record.EventMark{Seq: 7}})

		if entered := reconcileAwaiting(t, pool, engine); len(entered) != 1 || entered[0] != gatedRoot {
			t.Fatalf("the pass returned %v, want the root, which handed its Verification document to a person", entered)
		}
		waiting := recordedRoot(t, pool)
		if waiting.Phase != phase.AwaitingPerson || waiting.Awaiting == nil || waiting.Awaiting.Artifact != criteriaDoc {
			t.Fatalf("the root = %#v, want it waiting on the Verification document", waiting.Awaiting)
		}
		if told := controllerNoticesOn(t, pool, gatedRoot); len(told) != 0 {
			t.Fatalf("the controller was told %q of the wait a registered closed step raises, want nothing", told)
		}
	})
}

// A step nobody has registered holds the work, and that is all it does: the wait a registered
// step after it raised still reaches the person. Under the criteria step and the spec, with the
// criteria step unregistered and the spec registered, unapproved and its approval request with
// the person, the root enters the wait on its primary document, and the controller is told
// nothing of it. Reading the unregistered step as the step the person has would leave the root
// with nothing to answer the wait that never began, while the person holds its request.
func TestUnregisteredStepDoesNotHideTheWaitARegisteredStepRaises(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepsEngine(twoSteps(), nil)
	apply := applyFacts(t, pool, engine)
	seedGatedTree(t, pool)

	apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4,
		RequestAsk: "ask-spec", Since: record.EventMark{Seq: 5}})

	if entered := reconcileAwaiting(t, pool, engine); len(entered) != 1 || entered[0] != gatedRoot {
		t.Fatalf("the pass returned %v, want the root, whose primary document is with a person", entered)
	}
	waiting := recordedRoot(t, pool)
	if waiting.Phase != phase.AwaitingPerson || waiting.Awaiting == nil || waiting.Awaiting.Artifact != gateDoc ||
		waiting.Awaiting.GateVersion != 4 {
		t.Fatalf("the root = %#v, want it waiting on the primary document at version 4", waiting.Awaiting)
	}
	if told := controllerNoticesOn(t, pool, gatedRoot); len(told) != 0 {
		t.Fatalf("the controller was told %q of the wait, want nothing", told)
	}
}

// The step list is read at every boot and nothing of it is stored for a tree, so a tree admitted
// under one list is held by a step a longer list adds: the approval that would have started it
// leaves its root and the child released into it where they stand. The boot that drops that step
// starts the child, whose open run then holds the root's own first phase (children-first), and
// nothing else could: no fact about a gate is coming, since an approval of a
// document the deployment no longer gates is ignored. Both directions are driven from the one
// stored tree.
func TestChangedStepListTakesHoldAtTheNextBoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	spec := stepsEngine([]record.DesignStep{record.DesignStepSpec}, nil)
	seedGatedTree(t, pool)
	applyFacts(t, pool, spec)("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
	if got := phaseOf(t, pool, gatedRoot); got != phase.Admitted {
		t.Fatalf("the root = %s under the one step it holds unapproved, want it admitted", got)
	}

	// The next boot gates the criteria step as well, which this tree has never registered.
	longer := stepsEngine(twoSteps(), nil)
	applyMirrored(t, pool, longer, "child-todo", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: "child", Parent: gatedRoot, Rank: "V"})
	applyFacts(t, pool, longer)("approve-spec", stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7}))
	for _, held := range []string{gatedRoot, "LEGION-209"} {
		if got := phaseOf(t, pool, held); got != phase.Admitted {
			t.Fatalf("%s after the approval of the spec = %s, want it admitted: the added step holds it", held, got)
		}
	}

	// A boot reads its list before the catch-up applies what Dispatch recorded while the daemon
	// was down, so the pass decides no tree whose root the catch-up still holds: a spec version
	// written during the outage would close the gate this pass reads as open, and nothing moves a
	// phase back once it has started.
	off := stepsEngine(config.DesignGateOff.Steps(), nil)
	admissionPassHolding(t, pool, off, func(key string) bool { return key == gatedRoot })
	if got := phaseOf(t, pool, gatedRoot); got != phase.Admitted {
		t.Fatalf("the root after a boot that gates no step while its catch-up holds it = %s, want it admitted", got)
	}

	// The pass after the catch-up's release decides the tree on the record as it stands: the spec
	// row it holds is open, so it starts the child the added step held, and the root's own first
	// phase waits for that open child (children-first), with its row given back for the wait.
	admissionPass(t, pool, off)
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
		t.Fatalf("LEGION-209 after a boot that gates no step = %s, want planning", got)
	}
	assertRootWaitsOnItsChild(t, pool, gatedRoot)
}

// assertRootWaitsOnItsChild is the state the release for a wait leaves a root in once its gate
// is open and an open child under it holds its first phase: the root stays at admitted, holds no
// slot row and carries the mark of that release (record.Issue.ReleasedForWaitAt).
func assertRootWaitsOnItsChild(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	if got := phaseOf(t, pool, root); got != phase.Admitted {
		t.Fatalf("the root = %s, want admitted: its first phase waits for its open child", got)
	}
	var slotted int
	if err := pool.QueryRow(t.Context(), "select count(*) from slots where issue = $1", root).Scan(&slotted); err != nil {
		t.Fatalf("count the slot rows of %s: %v", root, err)
	}
	if slotted != 0 {
		t.Fatalf("%s holds %d slot rows, want none: it gave its row back for the wait on its child", root, slotted)
	}
	if got := issueRecord(t, pool, root); got == nil || got.ReleasedForWaitAt == nil {
		t.Fatalf("%s = %+v, want it marked released for a wait", root, got)
	}
}

// `gates.design: root-issues` resolves to the one step spec and behaves as it did before a
// deployment could name a list: the registration records that one step, an approval opens it and
// is told once, a changes request is told once with the person's reason, and a carried copy opens
// on an approval of the old root's document.
func TestLegacyPolicyRootIssuesBehavesAsItDoesToday(t *testing.T) {
	t.Parallel()
	alice := dispatch.Actor{Kind: "user", ID: "alice"}
	t.Run("the registration opens the one step and tells the architect once", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		seedGatedTree(t, pool)

		apply("register", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4, ApprovedVersion: 4, ReviewedBy: alice})
		admissionPass(t, pool, engine)
		gates := gatesOf(t, pool, gatedRoot)
		if len(gates) != 1 || gates[record.DesignStepSpec].ApprovedVersion == nil || *gates[record.DesignStepSpec].ApprovedVersion != 4 {
			t.Fatalf("the gates = %#v, want the one spec step open at version 4", gates)
		}
		if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
			t.Fatalf("the root = %s under root-issues with its spec approved, want planning", got)
		}
		if told := noticesOfKind(t, pool, gatedRoot, "design-approved"); len(told) != 1 || told[0].Version != 4 || told[0].Actor != "user:alice" {
			t.Fatalf("design-approved notices = %#v, want one of version 4 naming the person", told)
		}

		apply("new-version", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactVersion, Version: 5,
			Mark: record.EventMark{Seq: 9}})
		apply("changes", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactChangesRequested,
			Version: 5, Reason: "say what it does not do", Actor: alice, Mark: record.EventMark{Seq: 10}})
		told := noticesOfKind(t, pool, gatedRoot, "design-changes-requested")
		if len(told) != 1 || told[0].Version != 5 || told[0].Reason != "say what it does not do" {
			t.Fatalf("design-changes-requested notices = %#v, want one of version 5 with the person's reason", told)
		}
	})

	t.Run("a carried gate opens on an approval of the old root's document", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: gatedRoot, Project: "LEGION", Title: "the old root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U"}, phase.Done)
		seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-209", Project: "LEGION", Title: "the carried root", Parent: new(gatedRoot), Phase: phase.Admitted,
			Generation: 2, Status: "in_progress", Rank: "V", HandedOver: true, HandedOverFrom: gatedRoot, LastDispatchSeq: 1})
		seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
		seedTreeLifecycle(t, pool, "LEGION-209")
		for _, issue := range []string{gatedRoot, "LEGION-209"} {
			seedGate(t, pool, record.DesignGate{Issue: issue, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(3)})
		}

		apply("approve-the-old-document", stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 9}))
		admissionPass(t, pool, engine)
		if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
			t.Fatalf("the carried root = %s after the old document's approval, want planning", got)
		}
		if opened := noticesOfKind(t, pool, "LEGION-209", "carried-gate-opened"); len(opened) != 1 {
			t.Fatalf("the carried root's notices = %#v, want one carried-gate-opened", opened)
		}
	})
}

// `gates.design: off` resolves to the empty list and behaves as it did before: the registration
// records the spec step and opens it at once, with no person asked, and the root's first phase
// starts at the admission pass after it.
func TestLegacyPolicyOffBehavesAsItDoesToday(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateOff, nil)
	apply := applyFacts(t, pool, engine)
	seedGatedTree(t, pool)

	apply("register", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
	gates := gatesOf(t, pool, gatedRoot)
	spec := gates[record.DesignStepSpec]
	if len(gates) != 1 || spec.ApprovedVersion == nil || *spec.ApprovedVersion != 4 {
		t.Fatalf("the gates = %#v, want the spec step recorded and open at once, with no person asked", gates)
	}
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("the root = %s under the empty list once its spec is registered, want planning", got)
	}
}

// Under `root-issues` the spec is the one step every root must register, and a root that also
// registers its Verification document as criteria is held on it too (record.TreeSteps). Nothing
// binds that document to the step before: the registration writes the criteria row itself, and
// writes it closed, since a person has still to approve the document. So one approval of both
// documents, which Dispatch records as one artifact.approved for each, opens the tree only at
// the second of them, whichever comes first; the child released into the tree waits with it. The
// second approval starts the child, and the root's own first phase then waits for that open child
// (children-first), its row given back for the wait.
func TestARegisteredVerificationDocumentHoldsTheTreeUntilItsOwnApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		first, second intake.DispatchArtifact
	}{
		{name: "the spec approved first",
			first:  stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7}),
			second: stepApproval(gatedRoot, criteriaDoc, 2, record.EventMark{Seq: 8})},
		{name: "the Verification document approved first",
			first:  stepApproval(gatedRoot, criteriaDoc, 2, record.EventMark{Seq: 7}),
			second: stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 8})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			seedGatedTree(t, pool)

			apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 2})
			apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
			applyMirrored(t, pool, engine, "child-todo", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion",
				Seq: 2, Type: "issue.updated", Status: "todo", Title: "child", Parent: gatedRoot, Rank: "V"})
			if criteria := gatesOf(t, pool, gatedRoot)[record.DesignStepCriteria]; criteria.LatestVersion != 2 || criteria.ApprovedVersion != nil {
				t.Fatalf("the criteria row = %#v, want it registered at version 2 and closed: a person has still to approve it", criteria)
			}

			apply("approve-first", tc.first)
			admissionPass(t, pool, engine)
			for _, held := range []string{gatedRoot, "LEGION-209"} {
				if got := phaseOf(t, pool, held); got != phase.Admitted {
					t.Fatalf("%s after the first approval = %s, want it admitted: the other document is not approved", held, got)
				}
			}
			if _, held := classify.StandingGate(engine.cfg.Steps, gatesOf(t, pool, gatedRoot)); !held {
				t.Fatal("the standing gate is open after the first approval, want it closed until the second")
			}

			apply("approve-second", tc.second)
			admissionPass(t, pool, engine)
			if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
				t.Fatalf("LEGION-209 once both documents are approved = %s, want planning", got)
			}
			assertRootWaitsOnItsChild(t, pool, gatedRoot)
			if _, held := classify.StandingGate(engine.cfg.Steps, gatesOf(t, pool, gatedRoot)); held {
				t.Fatal("the standing gate is closed once both documents are approved, want it open")
			}
		})
	}
}

// A new version of a registered Verification document closes the standing gate under the workers
// already running, as a new spec version does: the merger and the root architect are told it
// closed, and the predicate the merger's start hold reads (classify.StandingGate, which the
// outbox's readGateSnapshot asks) holds the start of a merger that has not started until a person
// approves that version. The merger here is at work, so it is told that its phase goes on and no
// row stops it, and the architect is told that a merger that has not started waits. The approval
// opens the gate, and they are told that too: each took the version before, so each is owed the
// new one's news, and the task that carries it leads with the opening, its told row recording the
// opening as owed in place of the opened message (openingDelivery).
func TestANewVerificationVersionClosesTheGateAndHoldsAMergerThatHasNotStarted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergingRoot(t, pool)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc,
		LatestVersion: 1, ApprovedVersion: new(1)})
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: gateDoc,
		LatestVersion: 3, ApprovedVersion: new(3)})
	seedTreeLifecycle(t, pool, gatedRoot)
	took := map[record.DesignStep]int{record.DesignStepCriteria: 1, record.DesignStepSpec: 3}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took)
	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, held := classify.StandingGate(engine.cfg.Steps, gatesOf(t, pool, gatedRoot)); held {
		t.Fatal("the standing gate is closed with both documents approved, want it open")
	}

	applyMirrored(t, pool, engine, "criteria-2", intake.DispatchArtifact{
		Key: gatedRoot, ArtifactID: criteriaDoc, Kind: intake.DispatchArtifactVersion, Version: 2})
	closed := gateMovedBody(record.DesignStepCriteria, criteriaDoc, 2, false)
	assertCloseLetsTheMergerGoOn(t, pool, closed)
	if suspends := superviseRowsOf(t, pool, gatedRoot, "suspend"); len(suspends) != 0 {
		t.Fatalf("the close wrote the suspends %+v, want none: a merger at work goes on", suspends)
	}
	if _, held := classify.StandingGate(engine.cfg.Steps, gatesOf(t, pool, gatedRoot)); !held {
		t.Fatal("the standing gate is open under a new Verification version nobody approved, want it closed: a merger that has not started waits")
	}

	applyMirrored(t, pool, engine, "criteria-approved-2", stepApproval(gatedRoot, criteriaDoc, 2, record.EventMark{Seq: 11}))
	assertCloseLetsTheMergerGoOn(t, pool, closed)
	assertOpeningsOwed(t, pool, gatedRoot, gatedRoot+"/architect", gatedRoot+"/holder")
	if _, held := classify.StandingGate(engine.cfg.Steps, gatesOf(t, pool, gatedRoot)); held {
		t.Fatal("the standing gate is closed once the new Verification version is approved, want it open")
	}
}

// A tree whose root registered no Verification document is gated on the spec alone, as every
// gate registered before register_gate took criteria is: a version of that document reaches no
// row, and the spec's approval opens the tree.
func TestATreeWithNoCriteriaRowIsGatedOnTheSpecAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	seedGatedTree(t, pool)

	apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
	apply("criteria-version", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: criteriaDoc, Kind: intake.DispatchArtifactVersion,
		Version: 3, Mark: record.EventMark{Seq: 6}})
	apply("approve-spec", stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7}))
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("the root = %s with its spec approved and no Verification document registered, want planning", got)
	}
	if gates := gatesOf(t, pool, gatedRoot); len(gates) != 1 {
		t.Fatalf("the gates = %#v, want the spec row alone: nothing but the registration writes a criteria row", gates)
	}
}

// Under `gates.design: off` no step holds a tree, a criteria row among them. register_gate
// records a Verification document as the spec step there (internal/api's
// TestRegisterGateStepRefusals), and a criteria row a tree kept from a deployment that gated spec
// holds nothing, closed as it stands: the spec's registration opens the tree at once, and a new
// version of the kept document moves no row and tells nobody.
func TestUnderOffAKeptCriteriaRowGatesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateOff, nil)
	apply := applyFacts(t, pool, engine)
	seedGatedTree(t, pool)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, LatestVersion: 2})

	apply("register", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("the root = %s under off with a closed criteria row kept, want planning", got)
	}
	apply("criteria-3", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: criteriaDoc, Kind: intake.DispatchArtifactVersion,
		Version: 3, Mark: record.EventMark{Seq: 8}})
	if criteria := gatesOf(t, pool, gatedRoot)[record.DesignStepCriteria]; criteria.LatestVersion != 2 {
		t.Fatalf("the kept criteria row = %#v after a new version of its document, want it left at version 2", criteria)
	}
	assertOutboxCount(t, pool, "role_message", 0)
}

// "Ever opened" is whether the tree's work was ever released, and a Verification document
// registered as criteria reads right in both orders. Registered before the first opening, with
// the spec approved first, it holds that release: the tree reads never opened and closed, so the
// root still has its design to finish at admitted and waits on the person for that document.
// Registered after the gate already opened, it joins a tree its gate released: the row is
// written as ever opened, and the tree reads opened once and closed.
func TestAVerificationDocumentReadsEverOpenedByWhenItWasRegistered(t *testing.T) {
	t.Parallel()
	t.Run("registered before the first opening", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		seedGatedTree(t, pool)

		apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
		// The registration reads an approval request of the Verification document open on the
		// person's turn, so it hands that document to the person.
		apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 2,
			RequestAsk: "ask-criteria", Since: record.EventMark{Seq: 6}})
		apply("approve-spec", stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7}))

		gate := record.TreeGate{Steps: engine.cfg.Steps, Rows: gatesOf(t, pool, gatedRoot)}
		if gate.EverOpened() || gate.Open() {
			t.Fatalf("the tree reads ever opened %t, open %t; want neither until the Verification document is approved", gate.EverOpened(), gate.Open())
		}
		if entered := reconcileAwaiting(t, pool, engine); len(entered) != 1 || entered[0] != gatedRoot {
			t.Fatalf("the pass returned %v, want the root, which handed its Verification document to the person", entered)
		}
		if waiting := recordedRoot(t, pool); waiting.Awaiting == nil || waiting.Awaiting.Artifact != criteriaDoc || waiting.Awaiting.GateVersion != 2 {
			t.Fatalf("the root waits on %#v, want the Verification document at version 2", waiting.Awaiting)
		}
	})

	t.Run("registered after the gate opened", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		seedGatedTree(t, pool)

		apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4, ApprovedVersion: 4,
			ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}})
		admissionPass(t, pool, engine)
		if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
			t.Fatalf("the root = %s once its spec is approved, want planning", got)
		}
		apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 2})

		gates := gatesOf(t, pool, gatedRoot)
		if criteria := gates[record.DesignStepCriteria]; !criteria.EverOpened || criteria.ApprovedVersion != nil {
			t.Fatalf("the criteria row = %#v, want it closed and written as ever opened: it joined a released tree", criteria)
		}
		gate := record.TreeGate{Steps: engine.cfg.Steps, Rows: gates}
		if !gate.EverOpened() || gate.Open() {
			t.Fatalf("the tree reads ever opened %t, open %t; want it opened once and closed now", gate.EverOpened(), gate.Open())
		}
	})
}

func TestVerificationApprovalsTellEachNonMergingCheckBranchOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})

	putPlan := func(version int, needs ...string) {
		t.Helper()
		v := record.PlanVersion{Issue: gatedRoot, Generation: 1, Version: version, ArtifactID: "plan-md", Source: record.PlanSourceOwner,
			GivenBy: claim.Token("legion-legion-legion-208-architect"), GivenAt: engine.cfg.Clock()}
		tasks := []record.PlanTask{
			{Issue: gatedRoot, Generation: 1, Task: "b", PlanVersion: version, Needs: needs, State: record.TaskWaiting},
		}
		for _, task := range needs {
			tasks = append(tasks, record.PlanTask{Issue: gatedRoot, Generation: 1, Task: task, PlanVersion: version, State: record.TaskWaiting})
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			if err := record.NewStore().PutPlan(t.Context(), tx, v, tasks, nil); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `update plan_tasks set branch = case task when 't' then 'x' when 'x:t' then 'prep' end
				where issue = $1 and generation = 1 and task = any($2)`, gatedRoot, needs)
			return err
		})
	}
	approve := func(event string, version int, checks ...plan.CheckBranches) {
		t.Helper()
		fact := stepApproval(gatedRoot, criteriaDoc, version, record.EventMark{Seq: int64(version)})
		fact.VerificationBranches = checks
		applyMirrored(t, pool, engine, event, fact)
	}
	noticeAfter := func(event string, count int, entries ...string) string {
		t.Helper()
		notices := noticesOf(t, pool, gatedRoot, record.VerificationBranchEntryNotice)
		if len(notices) != count {
			t.Fatalf("%s: got %d branch entry notices, want %d", event, len(notices), count)
		}
		notice := notices[count-1]
		if notice.Role != claim.RoleArchitect {
			t.Fatalf("%s: notice role = %q, want architect", event, notice.Role)
		}
		for _, entry := range entries {
			if !strings.Contains(notice.Reason, entry) {
				t.Errorf("%s: notice reason %q does not name %q", event, notice.Reason, entry)
			}
		}
		return notice.Reason
	}

	putPlan(1, "t")
	checks := []plan.CheckBranches{{Check: "C1", Branches: "SJAwHAR/legion:x"}, {Check: "C2", Branches: "x"}}
	approve("first approval", 1, checks...)
	noticeAfter("first approval", 1, "C1 names branch SJAwHAR/legion:x, but task t ", "C2 names branch x, but task t ")

	approve("replayed approval", 1, checks...)
	noticeAfter("replayed approval", 1)

	approve("later approval", 2, append(checks, plan.CheckBranches{Check: "C3", Branches: "x"})...)
	reason := noticeAfter("later approval", 2, "C3 names branch x, but task t ")
	if strings.Contains(reason, "C1") || strings.Contains(reason, "C2") {
		t.Errorf("later approval repeats an already reported check: %q", reason)
	}

	// Seed the colon-bearing task as a stored row so both tuples can reach the notice
	// writer. Joining ("c", "prep", "x:t") and ("c:prep", "x", "t") yields c:prep:x:t for both.
	putPlan(2, "t", "x:t")
	approve("first colliding approval", 3, plan.CheckBranches{Check: "c", Branches: "prep"})
	noticeAfter("first colliding approval", 3, "c names branch prep, but task x:t ")
	approve("second colliding approval", 4, plan.CheckBranches{Check: "c:prep", Branches: "x"})
	noticeAfter("second colliding approval", 4, "c:prep names branch x, but task t ")

	for i, branches := range []string{"sjawhar/legion:x", "x"} {
		before := len(noticesOf(t, pool, gatedRoot, record.VerificationBranchEntryNotice))
		approve("later approval "+branches, 5+i, plan.CheckBranches{Check: "C1", Branches: branches})
		if after := len(noticesOf(t, pool, gatedRoot, record.VerificationBranchEntryNotice)); after != before {
			t.Errorf("later approval with branch %q sent %d new notices, want none", branches, after-before)
		}
	}
}
