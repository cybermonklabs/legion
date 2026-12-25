package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const membersOwedVersion = 20261123224717

var beforeSeedVersions = []int{20261124060500, 20261125181828, observedStepRoleVersion, doneByChecksVersion, stepWaitVersion,
	claimLaunchFailureTimesVersion, nextChangeFollowsRepoVersion}

const membersOwedRelease = "the release that brings a re-admitted tree's members back the first time the tree runs"

func TestTheMembersOwedMarkComesOnlyOnRootsWhoseReadmissionHasStillToRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, membersOwedVersion-1)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if !slices.Contains(beforeSeedVersions, migration.Version) {
			continue
		}
		if _, err := store.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	records := record.NewStore()
	root := func(key, status string, generation uint64, at phase.Phase, linger *time.Time) record.Issue {
		return record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: at, Generation: generation, Status: status,
			DispatchStatus: status, Rank: "A", HandedOver: true, LingerUntil: linger, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets"}
	}
	parent := "LEGION-1"
	lingers := time.Date(2026, 11, 23, 18, 0, 0, 0, time.UTC)
	seed := []record.Issue{
		root("LEGION-1", "todo", 2, phase.Admitted, nil),
		root("LEGION-2", "in_progress", 2, phase.Admitted, nil),
		root("LEGION-3", "todo", 2, phase.Admitted, nil),
		root("LEGION-31", "todo", 2, phase.Admitted, nil),
		root("LEGION-4", "todo", 2, phase.Admitted, nil),
		root("LEGION-5", "todo", 1, phase.Admitted, nil),
		root("LEGION-6", "todo", 2, phase.Admitted, nil),
		root("LEGION-62", "todo", 2, phase.Admitted, nil),
		root("LEGION-7", "backlog", 2, phase.Admitted, &lingers),
		root("LEGION-8", "todo", 2, phase.Planning, nil),
		{Key: "LEGION-9", Tree: "LEGION-1", Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Admitted, Generation: 1,
			Status: "todo", DispatchStatus: "todo", Rank: "B", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
	}
	if err := Transact(pg.InClass(ctx, pg.ClassFacts), store.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range seed {
			if _, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, parent, phase, generation, status, dispatch_status, rank,
				handed_over, linger_until, last_dispatch_seq, repo, default_branch, github_repo)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 1, $13, $14, $15)`,
				issue.Key, issue.Tree, issue.Project, issue.Title, issue.Parent, string(issue.Phase), int64(issue.Generation), issue.Status,
				issue.DispatchStatus, issue.Rank, issue.HandedOver, issue.LingerUntil, issue.Repo, issue.DefaultBranch, issue.GitHubRepo); err != nil {
				return err
			}
		}
		for _, key := range []string{"LEGION-2", "LEGION-3", "LEGION-31", "LEGION-4", "LEGION-6"} {
			if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, $3)`,
				"legion", key, string(treelifecycle.AuthorityWorkflow)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update tree_lifecycles set cleanup_started = true, updated_at = now() where project = $1 and tree = $2`,
			"legion", "LEGION-4"); err != nil {
			return err
		}
		for _, key := range []string{"LEGION-2", "LEGION-6"} {
			slots, err := records.Slots(ctx, tx)
			if err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: len(slots), AdmittedAt: lingers}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update issues set released_for_wait_at = $2 where key = $1`, "LEGION-62", lingers); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the release before's records: %v", err)
	}
	for _, row := range []struct {
		issue, step, artifact string
		latest                int
		approved              *int
		opened                bool
	}{
		{"LEGION-3", "spec", "artifact-LEGION-3", 3, new(3), true},
		{"LEGION-31", "spec", "artifact-LEGION-31", 3, new(3), true},
		{"LEGION-4", "spec", "artifact-LEGION-4", 3, new(3), true},
		{"LEGION-31", "criteria", "criteria-LEGION-31", 1, nil, false},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened)
			values ($1, $2, $3, $4, $5, $6)`, row.issue, row.step, row.artifact, row.latest, row.approved, row.opened); err != nil {
			t.Fatalf("write the %s gate of %s as the release before writes it: %v", row.step, row.issue, err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the members' mark: %v", err)
	}
	const owed = `select key || ' ' || members_owed::text from issues order by key`
	want := []string{"LEGION-1 true", "LEGION-2 false", "LEGION-3 true", "LEGION-31 true", "LEGION-4 true", "LEGION-5 false",
		"LEGION-6 false", "LEGION-62 false", "LEGION-7 false", "LEGION-8 false", "LEGION-9 false"}
	if got := rowsAsText(t, store, owed); !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the migration = %v, want %v", got, want)
	}

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, membersOwedVersion, membersOwedRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	const column = `select count(*)::text from information_schema.columns where table_name = 'issues' and column_name = 'members_owed'`
	const version = `select count(*)::text from schema_version where version = 20261123224717`
	if got := append(rowsAsText(t, store, column), rowsAsText(t, store, version)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("after the way back the column and the version row = %v, want neither", got)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, store, owed); !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the roll-forward = %v, want %v", got, want)
	}
}
