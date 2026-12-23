package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
)

const podResumeClaimVersion = 20261203182604

const podResumeClaimRelease = "the release that keys a pod resume by its claim"

// 20261203182604 adds pod_resumes.claim, the token of the claim a wake brought back, and fills it on
// every row the table holds from the role's own token ('legion-' || project || '-' || lower(issue)
// || '-' || role), since the release before took every wake for the worker of a role, the role's own
// claim. It drops the one-open-resume-per-role index and makes one of one open resume per claim, so a
// second claim of one role takes a wake of its own. The way back, the last
// paragraph of the migration's header (migrations.WayBack), closes every open resume of a role but
// the newest, puts the one-open-per-role index back, drops the per-claim index and the column and
// deletes the version row. The negative control is the store before the migration, whose resumes
// hold no claim column.
func TestThePodResumeClaimBackfillsFromTheRoleAndTheWayBackClosesTheOlderOpenResumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, podResumeClaimVersion-1)
	const columns = `select column_name::text from information_schema.columns where table_name = 'pod_resumes' order by column_name`
	if before := rowsAsText(t, store, columns); slices.Contains(before, "claim") {
		t.Fatalf("the pod_resumes before the migration have the column claim, want none: %v", before)
	}
	for _, role := range []string{"implementer", "tester"} {
		if _, err := store.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, kind, at)
			values (0, 'legion', 'LEGION-208', $1, 'backstop', now())`, role); err != nil {
			t.Fatalf("seed the open resume of %s: %v", role, err)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the pod resume claim: %v", err)
	}
	if migrated := rowsAsText(t, store, columns); !slices.Contains(migrated, "claim") {
		t.Fatalf("the pod_resumes after the migration have no column claim: %v", migrated)
	}
	const byRole = `select claim from pod_resumes order by role`
	if got, want := rowsAsText(t, store, byRole), []string{
		"legion-legion-legion-208-implementer", "legion-legion-legion-208-tester",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the backfilled claims = %v, want the role's own token for each resume", got)
	}

	const second = "legion-legion-legion-208-implementer-2"
	if _, err := store.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at)
		values (0, 'legion', 'LEGION-208', 'implementer', $1, 'backstop', now())`, second); err != nil {
		t.Fatalf("seed the second open resume of the implementer role: %v", err)
	}

	block := wayBackOf(t, podResumeClaimVersion, podResumeClaimRelease)
	if _, err := store.Pool().Exec(ctx, block); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := rowsAsText(t, store, columns); slices.Contains(got, "claim") {
		t.Fatalf("the pod_resumes after the way back still have the column claim: %v", got)
	}
	const open = `select role || ' ' || (closed_at is null)::text from pod_resumes order by id`
	if got, want := rowsAsText(t, store, open), []string{
		"implementer false", "tester true", "implementer true",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the open resumes after the way back = %v, want the older implementer resume closed and the newest kept", got)
	}
	const version = `select count(*)::text from schema_version where version = 20261203182604`
	if got := rowsAsText(t, store, version); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the migration's version rows after the way back = %v, want none", got)
	}
}
