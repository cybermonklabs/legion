package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func seedMirror(t *testing.T, pool *pgxpool.Pool, key, status string, waits ...string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: 1,
			Status: record.Carry(status), Parent: record.Carry(""), Blockers: record.Carry(waits)})
	})
}

func applyMirrored(t *testing.T, pool *pgxpool.Pool, engine *Engine, eventID string, fact intake.Fact) {
	t.Helper()
	mirror := blockers.NewMirror(record.NewStore(), "LEGION")
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "dispatch", eventID, fact, mirror, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

func startUnblockedChildren(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	admissionPass(t, pool, engine)
}

func seedTreeLifecycle(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		_, err = record.NewStore().OpenTreeLifecycle(testpg.Held(t, t.Context()), tx, project, key, treelifecycle.AuthorityWorkflow)
		return err
	})
}

func seedHeldTree(t *testing.T, pool *pgxpool.Pool, gate record.DesignGate) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, gate)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
}

func seedAdmittedChild(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: key, Parent: new("LEGION-208"), Phase: phase.Admitted,
		Generation: 4, Status: "todo", Rank: "V", LastDispatchSeq: 1})
}

func TestAChildReleasedWhileABlockerIsUnfinishedStaysAdmitted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedMirror(t, pool, "LEGION-300", "in_progress")
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyMirrored(t, pool, engine, "child-blocked", intake.DispatchIssue{
		Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: "a blocked child", Parent: "LEGION-208", Rank: "V", Blockers: []string{"LEGION-300"}})

	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the blocked child = %s, want it left at admitted", got)
	}
	assertOutboxKinds(t, pool, []string{})

	applyMirrored(t, pool, engine, "child-free", intake.DispatchIssue{
		Key: "LEGION-210", ResolvedRepo: "sjawhar/legion", Seq: 3, Type: "issue.updated", Status: "todo",
		Title: "a child that waits on nothing", Parent: "LEGION-208", Rank: "W"})
	if got := phaseOf(t, pool, "LEGION-210"); got != phase.Admitted {
		t.Fatalf("the unblocked child = %s at its release, want it left at admitted until it has a slot", got)
	}
	assertOutboxKinds(t, pool, []string{})

	startUnblockedChildren(t, pool, engine)
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the blocked child = %s after the line's pass, want it left at admitted", got)
	}
	if got := phaseOf(t, pool, "LEGION-210"); got != phase.Planning {
		t.Fatalf("the unblocked child = %s once the line reached it, want planning", got)
	}
	assertOutboxKinds(t, pool, []string{"issue_branch", "supervise", "dispatch_status", "plan_record", "notice", "supervise"})
}

func TestAHeldChildStartsWhenItsLastBlockerCloses(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedAdmittedChild(t, pool, "LEGION-209")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300", "LEGION-301")
	seedMirror(t, pool, "LEGION-300", "done")
	seedMirror(t, pool, "LEGION-301", "in_progress")
	engine := testEngine(config.DesignGateRootIssues, nil)

	startUnblockedChildren(t, pool, engine)
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s while one issue it waits on is unfinished, want admitted", got)
	}
	assertOutboxKinds(t, pool, []string{})

	applyMirrored(t, pool, engine, "blocker-done", intake.DispatchIssue{
		Key: "LEGION-301", ResolvedRepo: "sjawhar/legion", Seq: 4, Type: "issue.updated", Status: "done", Title: "the last blocker"})
	startUnblockedChildren(t, pool, engine)

	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
		t.Fatalf("the child = %s once every issue it waited on is done, want planning", got)
	}
	assertOutboxKinds(t, pool, []string{"issue_branch", "supervise", "dispatch_status", "plan_record", "notice", "supervise"})
	assertBranchRow(t, pool, "LEGION-209", 4)
	assertPlannerStart(t, pool, "LEGION-209")
	want := "LEGION-209 starts planning under LEGION-208: it no longer waits on LEGION-300, LEGION-301: " +
		"each is done or has its required merges on the default branch" + childStartedOwnership
	if got := childStatusNotices(t, pool); len(got) != 1 || got[0] != want {
		t.Fatalf("child-status notices = %#v, want one reading %q", got, want)
	}
}

func TestAHeldChildWhoseLinksAreTakenOffStarts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedAdmittedChild(t, pool, "LEGION-209")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "in_progress")
	engine := testEngine(config.DesignGateRootIssues, nil)

	startUnblockedChildren(t, pool, engine)
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s while the issue it waits on is unfinished, want admitted", got)
	}

	applyMirrored(t, pool, engine, "links-taken-off", intake.DispatchIssue{
		Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: "LEGION-209", Parent: "LEGION-208", Rank: "V"})
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s on the edit itself, want it still admitted: the event changes no status", got)
	}
	if got := blockedNow(t, pool); len(got) != 0 {
		t.Fatalf("blocked = %#v once the child names no blocker, want nothing", got)
	}
	startUnblockedChildren(t, pool, engine)

	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
		t.Fatalf("the child = %s once it names no blocker, want planning", got)
	}
	assertBranchRow(t, pool, "LEGION-209", 4)
	assertPlannerStart(t, pool, "LEGION-209")
	want := "LEGION-209 starts planning under LEGION-208: it reached the front of the waiting line and took an admission slot" + childStartedOwnership
	if got := childStatusNotices(t, pool); len(got) != 1 || got[0] != want {
		t.Fatalf("child-status notices = %#v, want one reading %q", got, want)
	}
}

func blockedNow(t *testing.T, pool *pgxpool.Pool) []record.BlockedIssue {
	t.Helper()
	var blocked []record.BlockedIssue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		issues, err := store.Issues(t.Context(), tx)
		if err != nil {
			return err
		}
		mirrored, err := store.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil {
			return err
		}
		blocked = blockers.Blocked(blockers.Rows(mirrored), issues, nil, record.LineFacts{})
		return nil
	})
	return blocked
}

func TestTheGateOpeningDoesNotStartAHeldChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	seedAdmittedChild(t, pool, "LEGION-209")
	seedAdmittedChild(t, pool, "LEGION-210")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "backlog")
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyMirrored(t, pool, engine, "approved", intake.DispatchArtifact{
		Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Actor: askPerson})
	startUnblockedChildren(t, pool, engine)

	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the blocked child = %s when the tree's gate opened, want it left at admitted", got)
	}
	if got := phaseOf(t, pool, "LEGION-210"); got != phase.Planning {
		t.Fatalf("the child that waits on nothing = %s once the line reached it, want planning", got)
	}
	assertOutboxKinds(t, pool, []string{"design_changes", "role_message", "design_gates_publish", "design_gates_publish", "design_gates_publish", "notice", "issue_branch", "supervise", "dispatch_status", "plan_record", "notice", "supervise"})
}

func TestAnUnblockedChildWaitsForItsTreesGate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	seedAdmittedChild(t, pool, "LEGION-209")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "done")

	startUnblockedChildren(t, pool, testEngine(config.DesignGateRootIssues, nil))

	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s while its tree's gate is closed, want admitted", got)
	}
	assertOutboxKinds(t, pool, []string{})
}

func TestTheGateOpeningLeavesARootWaitingOnItsBlockerWithItsSlotGivenBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		takenBack bool
	}{
		{name: "a root that took its slot before a blocker was added"},
		{name: "a tree taken back after it finished and lingered", takenBack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 4, Status: "in_progress", Rank: "U",
				HandedOver: true, TakenBack: tc.takenBack, LastDispatchSeq: 1})
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
			seedTreeLifecycle(t, pool, "LEGION-208")
			seedMirror(t, pool, "LEGION-208", "in_progress", "LEGION-300")
			seedMirror(t, pool, "LEGION-300", "backlog")
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 11, 13, 7, 0, 0, 0, time.UTC)})

			engine := testEngine(config.DesignGateRootIssues, nil)
			applyMirrored(t, pool, engine, "approved", intake.DispatchArtifact{
				Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Actor: askPerson})
			startUnblockedChildren(t, pool, engine)

			if got := phaseOf(t, pool, "LEGION-208"); got != phase.Admitted {
				t.Fatalf("the admitted root = %s when its tree's gate opened, want admitted: its first phase waits on its unfinished blocker", got)
			}
			var slotted int
			if err := pool.QueryRow(t.Context(), "select count(*) from slots where issue = 'LEGION-208'").Scan(&slotted); err != nil {
				t.Fatalf("count the root's slot rows: %v", err)
			}
			if slotted != 0 {
				t.Fatalf("the root holds %d slot rows once its gate opened, want none: it gave its row back for the wait", slotted)
			}
			if got := issueRecord(t, pool, "LEGION-208"); got == nil || got.ReleasedForWaitAt == nil {
				t.Fatalf("the root = %+v, want it marked released for a wait", got)
			}
			var started int
			if err := pool.QueryRow(t.Context(), "select count(*) from outbox where kind = 'supervise' and issue = 'LEGION-208' and payload->>'role' = 'planner'").Scan(&started); err != nil {
				t.Fatalf("count the planner starts: %v", err)
			}
			if started != 0 {
				t.Fatalf("the root's planner was started %d times, want never while its blocker is open", started)
			}
		})
	}
}

func TestThePhaseFinishedNoticeOutOfAdmittedCarriesNoRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 4, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1})
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedMirror(t, pool, "LEGION-208", "in_progress")

	engine := testEngine(config.DesignGateRootIssues, nil)
	applyMirrored(t, pool, engine, "approved", intake.DispatchArtifact{
		Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Actor: askPerson})
	startUnblockedChildren(t, pool, engine)

	if got := phaseOf(t, pool, "LEGION-208"); got != phase.Planning {
		t.Fatalf("the admitted root = %s when its tree's gate opened, want planning", got)
	}
	var kind, role, from string
	if err := pool.QueryRow(t.Context(),
		`select payload->>'kind', coalesce(payload->>'role', ''), payload->>'phase' from outbox
		where kind = 'notice' and payload->>'kind' = 'phase-finished'`).Scan(&kind, &role, &from); err != nil {
		t.Fatalf("read the phase-finished notice of the gate's opening: %v", err)
	}
	if kind != "phase-finished" || role != "" || from != string(phase.Admitted) {
		t.Fatalf("notice = %s role %q phase %s, want a phase-finished for admitted carrying no role", kind, role, from)
	}
}

func TestALingerHandsOverTheAdmittedChildThatStillWaits(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	until := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a finished root", Phase: phase.Done, Generation: 4, Status: "done", Rank: "U", LingerUntil: &until}, phase.Done)
	seedAdmittedChild(t, pool, "LEGION-209")
	seedAdmittedChild(t, pool, "LEGION-210")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-210", "todo", "LEGION-301")
	seedMirror(t, pool, "LEGION-300", "in_progress")
	seedMirror(t, pool, "LEGION-301", "done")

	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "timer", "linger:LEGION-208:4",
		intake.LingerExpired{Issue: "LEGION-208", Generation: 4}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the linger's expiry: %v", err)
	}

	if got := handoverFences(t, pool); len(got) != 2 || got[0] != "LEGION-209" || got[1] != "LEGION-210" {
		t.Fatalf("hand-over fences = %v, want both admitted children's: neither would ever start where it stands", got)
	}
	for _, child := range []string{"LEGION-209", "LEGION-210"} {
		var writes int
		if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1
			and payload->>'status' = 'todo' and payload->>'observedStatus' = 'todo' and payload->>'kind' = 'hand-over'
			and payload->>'handOverTree' = 'LEGION-208' and payload->>'handOverLinger' = '4'`, child).Scan(&writes); err != nil || writes != 1 {
			t.Fatalf("%s's hand-over writes = %d, %v; want one fenced on LEGION-208's linger 4", child, writes, err)
		}
	}
	var others int
	if err := pool.QueryRow(t.Context(),
		`select count(*) from outbox where kind = 'dispatch_status' and issue not in ('LEGION-209', 'LEGION-210')`).Scan(&others); err != nil || others != 0 {
		t.Fatalf("status writes for another member = %d, %v; want none: the tree holds nobody else in the workflow", others, err)
	}
}

func TestTheRunMarkIsWrittenAsAPhaseStartsAndBelongsToThatRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 4, Status: "in_progress", Rank: "U",
		HandedOver: true, LastDispatchSeq: 1})
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedAdmittedChild(t, pool, "LEGION-209")
	seedAdmittedChild(t, pool, "LEGION-210")
	seedMirror(t, pool, "LEGION-210", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "in_progress")
	engine := testEngine(config.DesignGateRootIssues, nil)
	marked := func(key string) bool {
		t.Helper()
		var got bool
		if err := pool.QueryRow(t.Context(), "select taken_back from issues where key = $1", key).Scan(&got); err != nil {
			t.Fatalf("read the mark of %s: %v", key, err)
		}
		return got
	}
	for _, key := range []string{"LEGION-208", "LEGION-209", "LEGION-210"} {
		if marked(key) {
			t.Fatalf("%s is marked before any phase of it started", key)
		}
	}

	applyMirrored(t, pool, engine, "approved", intake.DispatchArtifact{
		Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Actor: askPerson})
	startUnblockedChildren(t, pool, engine)
	for key, want := range map[string]struct {
		at     phase.Phase
		marked bool
	}{
		"LEGION-208": {phase.Planning, true}, "LEGION-209": {phase.Planning, true}, "LEGION-210": {phase.Admitted, false},
	} {
		if got := phaseOf(t, pool, key); got != want.at || marked(key) != want.marked {
			t.Fatalf("%s = %s marked %t once the gate opened, want %s marked %t", key, got, marked(key), want.at, want.marked)
		}
	}

	if _, err := pool.Exec(t.Context(), "update issues set status = 'in_progress', dispatch_status = 'in_progress' where key = 'LEGION-209'"); err != nil {
		t.Fatalf("record the running child in_progress: %v", err)
	}
	seedMirror(t, pool, "LEGION-301", "in_progress")
	applyMirrored(t, pool, engine, "child-set-back", intake.DispatchIssue{
		Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: "LEGION-209", Parent: "LEGION-208", Rank: "V", Blockers: []string{"LEGION-301"}})
	var generation int
	if err := pool.QueryRow(t.Context(), "select generation from issues where key = 'LEGION-209'").Scan(&generation); err != nil {
		t.Fatalf("read the re-entered child's generation: %v", err)
	}
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted || generation != 5 || marked("LEGION-209") {
		t.Fatalf("the re-entered child = %s at generation %d marked %t, want held at admitted in generation 5 and unmarked: its new run has not run",
			got, generation, marked("LEGION-209"))
	}

	applyMirrored(t, pool, engine, "root-backlog", intake.DispatchIssue{
		Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 3, Type: "issue.updated", Status: "backlog",
		Title: "root", Rank: "U", HandedOver: true})
	var root *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		root, err = record.NewStore().Issue(t.Context(), tx, "LEGION-208")
		return err
	})
	if root.Phase != phase.Done || !root.Lingers() || !root.TakenBack {
		t.Fatalf("the root that left = %#v, want it done, lingering and still marked", *root)
	}
	taken := *root
	taken.Phase, taken.Generation, taken.LingerUntil = phase.Admitted, root.Generation+1, nil
	if taken.CarriesRun() || !blockers.Exempt(taken) {
		t.Fatalf("the root taken back = %#v, want it exempt by its mark alone", taken)
	}
	if waits := blockers.WaitsOn(map[string]blockers.Row{"LEGION-208": {Status: "todo", Blockers: []string{"LEGION-300"}}}, taken); len(waits) != 0 {
		t.Fatalf("the root taken back waits on %v, want nothing: it ran", waits)
	}
}

func handoverFences(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select issue from handovers order by issue")
	if err != nil {
		t.Fatalf("read the hand-over fences: %v", err)
	}
	defer rows.Close()
	var issues []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			t.Fatalf("scan a hand-over fence: %v", err)
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the hand-over fences: %v", err)
	}
	return issues
}

func phaseOf(t *testing.T, pool *pgxpool.Pool, key string) phase.Phase {
	t.Helper()
	var got string
	if err := pool.QueryRow(t.Context(), "select phase from issues where key = $1", key).Scan(&got); err != nil {
		t.Fatalf("read the phase of %s: %v", key, err)
	}
	return phase.Phase(got)
}

func assertBranchRow(t *testing.T, pool *pgxpool.Pool, issue string, generation int) {
	t.Helper()
	var gotIssue string
	var gotGeneration int
	if err := pool.QueryRow(t.Context(), "select issue, (payload->>'generation')::int from outbox where kind = 'issue_branch'").Scan(&gotIssue, &gotGeneration); err != nil {
		t.Fatalf("read the branch row: %v", err)
	}
	if gotIssue != issue || gotGeneration != generation {
		t.Fatalf("branch row = %s at generation %d, want %s at %d", gotIssue, gotGeneration, issue, generation)
	}
}

func assertPlannerStart(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	var gotIssue, op, role string
	if err := pool.QueryRow(t.Context(), "select issue, payload->>'op', payload->>'role' from outbox where kind = 'supervise' and coalesce(payload->>'task', '') <> ''").Scan(&gotIssue, &op, &role); err != nil {
		t.Fatalf("read the supervise row: %v", err)
	}
	if gotIssue != issue || op != "start" || role != "planner" {
		t.Fatalf("supervise row = %s %s %s, want a planner start for %s", gotIssue, op, role, issue)
	}
}

const childStartedOwnership = ". Its own architect starts with it and owns it while that architect holds its role: its " +
	"decomposition, its children and its acceptance. You hear its child-status and child-closed notices, a worker-died or " +
	"worker-stalled of its architect, and its other notices while its architect does not hold its role, which the daemon's " +
	"holdsRole decides"

func childStatusNotices(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'reason' from outbox where kind = 'notice' and payload->>'kind' = 'child-status' order by id")
	if err != nil {
		t.Fatalf("read the child-status notices: %v", err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatalf("scan a child-status notice: %v", err)
		}
		reasons = append(reasons, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the child-status notices: %v", err)
	}
	return reasons
}
