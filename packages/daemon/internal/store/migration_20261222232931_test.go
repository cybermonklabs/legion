package store

import (
	"reflect"
	"testing"
)

// claimsReleaseStoppedVersion is 20261222232931_claims_release_stopped.
const claimsReleaseStoppedVersion = 20261222232931

// A database the release with the project release (20261221094715_project_release) migrated can
// hold a claim that release stopped: suspended by `project_release`, its session kept for the
// next boot, which starts it again. The upgrade queues it with its session kept and marks it
// release_stopped, which the boot reads, and drops the table that carried its token across the
// drop of suspended_by (20261222232925_claim_suspension_removed). A claim the daemon suspended and
// a ready claim are the controls: the first is queued with no mark, the second is left as it was.
//
// The ways back of this release, newest first as a rollback runs them, suspend that claim by
// `project_release` again, which the release before's boot starts, and leave the daemon's own
// suspension queued, as 20261222232925's way back says. Between the two, a claim write records the
// mark and the store's read gives it back, set and then cleared.
func TestTheUpgradeMarksAClaimAProjectReleaseStoppedAndTheWayBackSuspendsItAgain(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, suspended_by,
		session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', issue, issue, role, 1, state, source, session, '', 0, 0, 0, 0
		from (values ('stopped', 'LEGION-1', 'implementer', 'suspended', 'project_release', 'ses_stopped'),
			('daemon', 'LEGION-2', 'tester', 'suspended', 'daemon', 'ses_daemon'),
			('ready', 'LEGION-3', 'reviewer', 'ready', '', 'ses_ready')) seed(token, issue, role, state, source, session)`)

	migrateThrough(t, st, claimsReleaseStoppedVersion)

	const claims = `select token || ':' || state || ':' || session || ':' || release_stopped::text from claims order by token`
	if got, want := rowsAsText(t, st, claims), []string{
		"daemon:queued:ses_daemon:false",
		"ready:ready:ses_ready:false",
		"stopped:queued:ses_stopped:true",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the claims are %q, want %q", got, want)
	}
	const carrier = `select coalesce(to_regclass('claims_release_stopped_from_suspension')::text, 'none')`
	if got := rowsAsText(t, st, carrier); !reflect.DeepEqual(got, []string{"none"}) {
		t.Fatalf("after the upgrade the table that carried the tokens is %q, want none", got)
	}

	// The store's read of a claim names the delivery's plugin_contract_floor, which the migration
	// after this one adds; the ways back below run from it.
	applyVersion(t, st, deliveryPluginContractFloorVersion)
	c := tmuxClaim("legion-LEGION-209-implementer")
	for _, stopped := range []bool{true, false} {
		c.ProjectReleaseStopped = stopped
		if _, err := st.PutClaim(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		got, found, err := st.ReadClaim(t.Context(), c.Token)
		if err != nil || !found || got.ProjectReleaseStopped != stopped {
			t.Fatalf("the claim written with ProjectReleaseStopped %t reads %t (found %t, error %v)", stopped, got.ProjectReleaseStopped, found, err)
		}
	}

	runTheWaysBack(t, openWayBackConn(t, st), idleReleaseRemovedVersion-1, deliveryPluginContractFloorVersion, "LEGION")

	const back = `select token || ':' || state || ':' || session || ':' || suspended_by from claims
		where token in ('daemon', 'ready', 'stopped') order by token`
	if got, want := rowsAsText(t, st, back), []string{
		"daemon:queued:ses_daemon:",
		"ready:ready:ses_ready:",
		"stopped:suspended:ses_stopped:project_release",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the ways back the claims are %q, want %q", got, want)
	}
	if got := rowsAsText(t, st, carrier); !reflect.DeepEqual(got, []string{"none"}) {
		t.Fatalf("after the ways back the table that carried the tokens is %q, want none", got)
	}
}
