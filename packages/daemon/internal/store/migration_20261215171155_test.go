package store

import (
	"context"
	"reflect"
	"testing"
)

// claimSuspensionRemovedVersion is 20261215171155_claim_suspension_removed.
const claimSuspensionRemovedVersion = 20261215171155

// Each suspended claim, whatever recorded it, is queued after the upgrade with its session kept,
// and the claims table holds neither who suspended a claim nor whether a step's preparation did.
// Each old row is seeded in its own shape: the daemon's suspension of a step's other agent
// (suspended_by daemon, step_suspended), a root's exit, and a claim suspended before its source
// was recorded. A ready claim is the control: the upgrade leaves it as it was. The upgraded schema
// refuses the state `suspended`. A pending supervise row of the op `suspend` is renamed
// `end_session`, the one name the daemon reads; a start row beside it is left as it was.
func TestTheUpgradeQueuesEverySuspendedClaimWithItsSession(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, claimSuspensionRemovedVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, suspended_by, step_suspended,
		session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', issue, issue, role, 1, state, source, step, session, session || '.jsonl', 0, 0, 0, 0
		from (values ('step', 'LEGION-1', 'implementer', 'suspended', 'daemon', true, 'ses_step'),
			('root', 'LEGION-2', 'architect', 'suspended', 'exit', false, 'ses_root'),
			('older', 'LEGION-3', 'tester', 'suspended', 'unknown', false, 'ses_older'),
			('ready', 'LEGION-4', 'reviewer', 'ready', '', false, 'ses_ready')) seed(token, issue, role, state, source, step, session)`)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('supervise', 'LEGION-1', '{"op":"suspend","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), ''),
		('supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), '')`)

	migrateThrough(t, st, claimSuspensionRemovedVersion)

	const claims = `select token || ' ' || state || ' ' || session || ' ' || session_file from claims order by token`
	if got, want := rowsAsText(t, st, claims), []string{
		"older queued ses_older ses_older.jsonl",
		"ready ready ses_ready ses_ready.jsonl",
		"root queued ses_root ses_root.jsonl",
		"step queued ses_step ses_step.jsonl",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the claims are %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select payload->>'op' from outbox order by id`), []string{"end_session", "start"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the supervise rows' ops are %q, want %q", got, want)
	}
	const columns = `select column_name::text from information_schema.columns
		where table_name = 'claims' and column_name in ('suspended_by', 'step_suspended') order by column_name`
	if left := rowsAsText(t, st, columns); len(left) != 0 {
		t.Fatalf("after the upgrade the claims table still has the columns %q", left)
	}
	if _, err := st.Pool().Exec(context.Background(), `update claims set state = 'suspended' where token = 'ready'`); err == nil {
		t.Error("the upgraded schema accepted the claim state suspended")
	}
}
