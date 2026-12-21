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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const criteriaDoc = "artifact-criteria"
const gatedRoot = "LEGION-208"

func stepsEngine(steps []record.DesignStep, log *slog.Logger) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: steps, Linger: time.Hour, ReviewAppLogin: testReviewApp,
		Repositories: testRepositories, Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, log, testCore)
}

func twoSteps() []record.DesignStep {
	return []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}
}

func seedGatedTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U",
		HandedOver: true, LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	seedTreeLifecycle(t, pool, gatedRoot)
	seedArchitectClaim(t, pool, gatedRoot)
}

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

func stepApproval(key, document string, version int, mark record.EventMark) intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: key, ArtifactID: document, Kind: intake.DispatchArtifactApproved, Version: version,
		Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: mark}
}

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

func controllerNoticesOn(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	return outboxStrings(t, pool, `select payload->>'kind' from outbox where kind = 'controller_notice' and issue = $1 order by id`, issue)
}

func admissionPass(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	admissionPassHolding(t, pool, engine, nil)
}

// This harness starts first phases and releases slots. It does not grant slots,
// prepare child designs, start root architects, or resume returning issues.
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
			if held != nil && held(entry.Issue.Key) {
				break
			}
			if entry.Kind != record.LineFirstPhase || len(blockers.Holds(rows, entry.Issue)) > 0 {
				continue
			}
			if err := engine.StartFirstPhase(scoped, tx, entry.Issue, rows[entry.Issue.Key].Blockers); err != nil {
				return fmt.Errorf("start first phase of %s: %w", entry.Issue.Key, err)
			}
		}
		return engine.SettleFact(scoped, tx)
	}); err != nil {
		t.Fatal(err)
	}
}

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
