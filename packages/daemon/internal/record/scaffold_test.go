package record

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

func emptyStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), testdb.Database(t, "legion_record_test"))
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

func migratedStore(t *testing.T) *store.Store {
	t.Helper()
	return testpg.CloneStore(t, "legion_record_test")
}

func inTx(t *testing.T, st *store.Store, fn func(pgx.Tx)) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		fn(tx)
		return nil
	}); err != nil {
		t.Fatalf("transaction: %v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func claimWritten(_ bool, err error) error { return err }

func issueFixture(key string) Issue {
	parent := "LEGION-200"
	return Issue{
		Key:             key,
		Tree:            key,
		Project:         "LEGION",
		Title:           "Persist every workflow fact",
		Parent:          &parent,
		Phase:           phase.Implementing,
		Generation:      3,
		Status:          "in_progress",
		Rank:            "00042U",
		HandedOver:      true,
		LastDispatchSeq: 41,
		Repo:            "acme/widgets",
		DefaultBranch:   "release/v7.1",
		GitHubRepo:      "Acme/Widgets",
	}
}

func readIssue(t *testing.T, st *store.Store, records *Postgres, key string) *Issue {
	t.Helper()
	var got *Issue
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		got, err = records.Issue(context.Background(), tx, key)
		must(t, err)
	})
	if got == nil {
		t.Fatalf("issue %s has no record", key)
	}
	return got
}

func written(t *testing.T, got *Issue) *Issue {
	t.Helper()
	if got == nil {
		return nil
	}
	if got.MovedAt.IsZero() {
		t.Fatalf("issue %s reads back carrying no movement: moved_at is not null and every row is stamped when it is written", got.Key)
	}
	if got.Merge.Merged() {
		t.Fatalf("issue %s reads back with the merge %+v, want none: PutStanding writes none", got.Key, got.Merge)
	}
	bare := *got
	bare.MovedAt, bare.TreeGeneration, bare.RowVersion = time.Time{}, 0, 0
	bare.CloseWait = nil
	return &bare
}

func writtenAll(t *testing.T, got []Issue) []Issue {
	t.Helper()
	bare := make([]Issue, 0, len(got))
	for _, issue := range got {
		bare = append(bare, *written(t, &issue))
	}
	return bare
}

func sameInstant(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.Equal(*want)
}

const unrecorded = "LEGION-999"

func sameProductionCheck(got *ProductionCheck, want ProductionCheck) bool {
	return got != nil && got.Issue == want.Issue && got.Project == want.Project && got.Tree == want.Tree && got.Repo == want.Repo &&
		got.Number == want.Number && got.MergeSHA == want.MergeSHA && got.OpenedAt.Equal(want.OpenedAt) && got.BoundAt.Equal(want.BoundAt) &&
		got.Role == want.Role && got.Looks == want.Looks && got.LookOpen == want.LookOpen && sameInstant(got.LookWakeAt, want.LookWakeAt) &&
		got.LastWakeKind == want.LastWakeKind && got.LastWakeDetail == want.LastWakeDetail && sameInstant(got.LastWakeAt, want.LastWakeAt) &&
		sameInstant(got.WakeAt, want.WakeAt) && got.Last == want.Last &&
		sameInstant(got.ClosedAt, want.ClosedAt) && got.Outcome == want.Outcome && got.FailedLooks == want.FailedLooks &&
		got.LookID == want.LookID && got.LookIDLook == want.LookIDLook && got.LookIDOpenedAt.Equal(want.LookIDOpenedAt) &&
		got.OpenedGeneration == want.OpenedGeneration && got.RelookSeq == want.RelookSeq && got.ResultFloor == want.ResultFloor &&
		got.Generation == want.Generation && got.Task == want.Task &&
		slices.EqualFunc(got.OwedCloses, want.OwedCloses, func(got, want OwedClose) bool {
			return got.ClosedAt.Equal(want.ClosedAt) && got.Outcome == want.Outcome && got.Generation == want.Generation &&
				got.MergeSHA == want.MergeSHA && got.Entered.Equal(want.Entered)
		})
}

func closedIssueFixture(key string, generation uint64) Issue {
	issue := issueFixture(key)
	issue.Project, issue.Tree, issue.Parent = "ACME", key, nil
	issue.Phase, issue.Status, issue.DispatchStatus, issue.Generation = phase.Done, "done", "done", generation
	issue.Repo, issue.GitHubRepo = "acme/widgets", "acme/widgets"
	return issue
}

var forgetNothing KeptForget = func(context.Context, pgx.Tx, string, KeptDecisions, []QueuedChanges) error { return nil }

func outboxKeys(rows []OutboxRow) []string {
	keys := []string{}
	for _, row := range rows {
		key := string(row.Kind) + ":" + row.Issue
		var payload struct {
			Op     string `json:"op"`
			Status string `json:"status"`
		}
		if json.Unmarshal(row.Payload, &payload) == nil {
			switch row.Kind {
			case OutboxKindSupervise:
				key += ":" + payload.Op
			case OutboxKindDispatchStatus:
				key += ":" + payload.Status
			}
		}
		keys = append(keys, key)
	}
	return keys
}

func rowsText(t *testing.T, tx pgx.Tx, query string, args ...any) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), query, args...)
	must(t, err)
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	must(t, err)
	return all
}
