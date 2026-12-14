package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// criteriaDoc is the Verification document of gatedRoot, the document of the criteria step; its
// primary document, of the spec step, is gateDoc.
const criteriaDoc = "artifact-criteria"

// gatedRoot is the root of the tree these tests give design documents.
const gatedRoot = "LEGION-208"

// stepsEngine is the workflow engine of a project that requires a person's approval of steps, in
// the order it names them. testEngine builds the two policies a configuration file can name by a
// word; a list of its own is what every reader of the step set takes.
func stepsEngine(steps []record.DesignStep, log *slog.Logger) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: steps, ReviewRoundCap: 3, Linger: time.Hour, ReviewAppLogin: testReviewApp,
		Repositories: testRepositories, Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, log)
}

// twoSteps is the list of both design documents: the Verification document before the primary one.
func twoSteps() []record.DesignStep {
	return []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}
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

// seedDocument writes the cache row of key's design document of step, artifact, with no version a
// person approved: the row an approval seed's read leaves for a document nobody has approved yet.
func seedDocument(t *testing.T, pool *pgxpool.Pool, key string, step record.DesignStep, artifact string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutApproval(t.Context(), tx, record.DesignApproval{Issue: key, Step: step, ArtifactID: artifact})
	})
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

// assertNoticeCount holds the outbox's notices of kind, for every issue, to want.
func assertNoticeCount(t *testing.T, pool *pgxpool.Pool, kind record.NoticeKind, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'notice' and payload->>'kind' = $1`, string(kind)).Scan(&got); err != nil {
		t.Fatalf("count %s notices: %v", kind, err)
	}
	if got != want {
		t.Fatalf("%s notices = %d, want %d", kind, got, want)
	}
}

// controllerNoticesOn is the kind of every controller notice the outbox holds for issue, in the
// order the outbox wrote them.
func controllerNoticesOn(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	return outboxStrings(t, pool, `select payload->>'kind' from outbox where kind = 'controller_notice' and issue = $1 order by id`, issue)
}

// admissionPass runs what admission's pass over a project's live records runs of the engine, in
// its order (admit.operation.promoteHolds): the waiting line's first-phase starts. It holds no root
// back.
//
// It is the engine's half of admit's promoteHolds, read through the statements that pass reads,
// in its order: every issue that no longer needs its slot gives it back (releaseSlots, judged by
// record.NeedsSlot); blockers.JudgeLine then judges what each started issue waits on, and every
// one that waits gives its row back too (releaseSlotsForWaits, record.Store.ReleaseSlotForWait);
// and the line judged again after both releases (record.Waiting) says which issues' first phase
// starts, which Engine.StartFirstPhase starts. It leaves out what the cap decides: it promotes
// every candidate it reaches, grants no slot, starts no root's architect (a child's own architect
// is started by Engine.StartFirstPhase, so the pass queues that start) and resumes no returning
// issue, so an issue that gave its row back for a wait stands in the line
// (record.LineWaitingOnIssue) and is started by nothing here. It leaves out these steps of the
// real pass too: ReconcileAwaiting (run first there), adoptQueuedRoots, finishFencedStarts,
// releaseUnslotted, tellChildrenFirst, the second loop of releaseSlots (which clears
// record.Issue.ReleasedForWaitAt) and the re-read rounds, so it cannot prove what any of them
// does. internal/admit's own tests run the real pass with its cap.
func admissionPass(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(scoped context.Context, tx pgx.Tx) error {
		scoped = engine.OpenFact(scoped)
		store := record.NewStore()
		read := func() ([]record.Issue, []record.Slot, record.LineFacts) {
			issues, err := store.Issues(scoped, tx)
			if err != nil {
				t.Fatalf("list issues: %v", err)
			}
			facts, err := record.ReadLineFacts(scoped, tx, store, "LEGION", issues)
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
		// real pass does (admit's releaseSlots): a root whose design is complete holds the slot its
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

// assertRootWaitsOnItsChild is the state the release for a wait leaves a root in once its design
// is complete and an open child under it holds its first phase: the root stays at admitted, holds
// no slot row and carries the mark of that release (record.Issue.ReleasedForWaitAt).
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

// seedMergingRoot records the tree's root in merging, where its merger holds the phase: a merger
// at work, which merges a head while a new version of the design is with its reviewer.
func seedMergingRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 4, Status: "retro", Rank: "U"}, phase.Merging)
}

// treeRoleToken is the Envoy role token of one issue's role, the address a role message carries.
func treeRoleToken(t *testing.T, issue string, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatalf("role token of %s's %s: %v", issue, role, err)
	}
	return string(token)
}

// seedTold records what issue's audience took of its tree's approved design: each step of versions
// raised to its version from whatever the row took. For the holder audience the row is the issue's
// own record (agent ""), which an agent with no record of its own reads.
func seedTold(t *testing.T, pool *pgxpool.Pool, issue string, audience record.DesignAudience, versions map[record.DesignStep]int) {
	t.Helper()
	seedAgentTold(t, pool, issue, audience, "", versions)
}

// seedAgentTold is seedTold on the record of agent (record.Store.RaiseTold): the agent's own
// record where it has one, and the issue's own where it has none (design_news_recipient).
func seedAgentTold(t *testing.T, pool *pgxpool.Pool, issue string, audience record.DesignAudience, agent claim.Agent,
	versions map[record.DesignStep]int) {
	t.Helper()
	items := make([]record.NewsItem, 0, len(versions))
	for step, version := range versions {
		items = append(items, record.NewsItem{Step: step, To: version})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().RaiseTold(t.Context(), tx, issue, audience, agent, items, time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC))
	})
}

// LEGION-100, an issue above gatedRoot that runs as a tree of its own, its primary document, and
// Dispatch's time of a person's approval of its version 3.
const (
	basisAncestor = "LEGION-100"
	basisDoc      = "artifact-100"
)

var basisApprovedAt = time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC)

// basisEngineNow is the clock of testEngine.
var basisEngineNow = time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)

// basisPerson is the person whose acts on LEGION-100's document these tests apply.
var basisPerson = dispatch.Actor{Kind: "user", ID: "alice"}

// ancestorReview is an event of version of LEGION-100's primary document: a person's review of
// kind, or a version event, at seq in LEGION-100's event log.
func ancestorReview(kind intake.DispatchArtifactKind, version int, seq int64, reason string) intake.DispatchArtifact {
	fact := intake.DispatchArtifact{Key: basisAncestor, ArtifactID: basisDoc, Kind: kind, Version: version, Reason: reason,
		Mark: record.EventMark{Seq: seq, At: basisApprovedAt.Add(time.Duration(seq) * time.Minute)}}
	if kind != intake.DispatchArtifactVersion {
		fact.Actor = basisPerson
	}
	return fact
}

// requestOpen is Dispatch's approval of LEGION-100's document while ask-100 asks the person to
// approve version 4 and nobody has reviewed that version.
func requestOpen() dispatch.Approval {
	return dispatch.Approval{IssueKey: basisAncestor, State: "awaiting", LatestVersion: 4, AskID: "ask-100", WaitingOn: "human"}
}

// seedLiveAncestor records LEGION-100 as the root of a tree of its own that runs, so a notice keyed
// by it reaches its architect.
func seedLiveAncestor(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1}, phase.Planning)
	seedTreeLifecycle(t, pool, basisAncestor)
}
