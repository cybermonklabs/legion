package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Each open step settles the opening of its own agent. LEGION-208, the root of its tree, runs task
// a at the implementer's step 1, worked by implementer-a, and task b at the reviewer's step 2,
// worked by reviewer-b (twoRunningTasks). The issue's own record took version 2 of the spec, each
// agent's entry wrote its own record from it, and reviewer-b's record has since taken version 3,
// which the gate stands approved at. The gate's opening of version 3 reaches each open step's agent
// on that agent's own record (tellGateMoved): implementer-a, owed 2 to 3, is told the opening by the
// task that carries that news, so its record owes the opening and it is sent no role message;
// reviewer-b, owed nothing, is sent the opened message, and its record owes none. Each record takes
// the next opening number of its own and keeps its own versions. With one record for the issue,
// both settlements land on one row the two agents read alike, and the implementer's record could
// not owe the opening while the reviewer's owes none.
func TestEachOpenStepSettlesTheOpeningOfItsOwnAgent(t *testing.T) {
	t.Parallel()
	const implementer, reviewer = claim.Agent("implementer-a"), claim.Agent("reviewer-b")
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U"})
	twoRunningTasks(t, pool, gatedRoot, 4)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 3,
		ApprovedVersion: new(3), EverOpened: true})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	took2 := map[record.DesignStep]int{record.DesignStepSpec: 2}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took2)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took2)
	at := time.Date(2026, 9, 22, 1, 0, 0, 0, time.UTC)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, agent := range []claim.Agent{implementer, reviewer} {
			if err := records.BaselineAgentTold(t.Context(), tx, gatedRoot, record.ToldAgent{Name: agent}, gatedRoot, at); err != nil {
				return err
			}
		}
		return records.RaiseTold(t.Context(), tx, gatedRoot, record.AudienceHolder, reviewer,
			[]record.NewsItem{{Step: record.DesignStepSpec, ArtifactID: "artifact-208", From: new(2), To: 3}}, at)
	})
	engine := testEngine(config.DesignGateRootIssues, nil)

	if err := store.Transact(engine.OpenFact(t.Context()), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.tellGateMoved(ctx, tx, gatedRoot, record.DesignStepSpec, "artifact-208", 3, 3, true, nil, nil)
	}); err != nil {
		t.Fatalf("tell the opening of version 3: %v", err)
	}

	var rows []record.DesignTold
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().TreeTold(t.Context(), tx, gatedRoot)
		return err
	})
	for _, want := range []struct {
		agent claim.Agent
		took  int
		owed  bool
	}{{implementer, 2, true}, {reviewer, 3, false}} {
		told := record.ToldRow(rows, gatedRoot, record.AudienceHolder, want.agent)
		if took, _ := told.Took(record.DesignStepSpec); told.Agent != want.agent || took != want.took || told.OpeningOwed != want.owed || told.Opening != 1 {
			t.Fatalf("the record %s reads after the opening is %+v, want its own at version %d, owing the opening %t under its first number",
				want.agent, told, want.took, want.owed)
		}
	}
	var told []string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		messages, err := tx.Query(t.Context(), "select payload->>'role' from outbox where kind = 'role_message' and issue = $1 order by id", gatedRoot)
		if err != nil {
			return err
		}
		defer messages.Close()
		for messages.Next() {
			var role string
			if err := messages.Scan(&role); err != nil {
				return err
			}
			told = append(told, role)
		}
		return messages.Err()
	})
	if want := []string{treeRoleToken(t, gatedRoot, claim.RoleReviewer)}; !slices.Equal(told, want) {
		t.Fatalf("the role messages of the opening go to %v, want %v alone: the implementer and the architect are told by the task of their news", told, want)
	}
}
