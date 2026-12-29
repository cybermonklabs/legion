package store

import (
	"context"
	"reflect"
	"testing"
)

const claimSuspensionRemovedVersion = 20261225235301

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

func TestTheUpgradeReleasesEverySuspendedRootArchitect(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, suspended_by, step_suspended,
		session, session_file, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', issue, issue, 'architect', 1, state, source, false, 'ses_' || token, 'ses_' || token || '.jsonl',
			jsonb_build_object('runtime', 'tmux', 'claim', token), 0, 0, 0, 0
		from (values ('by-operator', 'LEGION-1', 'suspended', 'operator'),
			('by-controller', 'LEGION-2', 'suspended', 'controller'),
			('by-release', 'LEGION-3', 'suspended', 'released'),
			('by-daemon', 'LEGION-4', 'suspended', 'daemon'),
			('by-exit', 'LEGION-5', 'suspended', 'exit'),
			('by-unknown', 'LEGION-6', 'suspended', 'unknown'),
			('running', 'LEGION-7', 'ready', '')) seed(token, issue, state, source)`)

	assertAutomaticReleaseRefusal(t, st, "20261225235258")
	applyHistoricalReleaseSQL(t, st, idleReleaseRemovedVersion)
	migrateThrough(t, st, claimSuspensionRemovedVersion)

	const claims = `select token || ' ' || state || ' ' || (case when locator is null then 'no-process' else 'process' end) ||
		' ' || session from claims order by token`
	if got, want := rowsAsText(t, st, claims), []string{
		"by-controller queued no-process ses_by-controller",
		"by-daemon queued no-process ses_by-daemon",
		"by-exit queued no-process ses_by-exit",
		"by-operator queued no-process ses_by-operator",
		"by-release queued no-process ses_by-release",
		"by-unknown queued no-process ses_by-unknown",
		"running ready process ses_running",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the root architects are %q, want %q", got, want)
	}
}

func TestTheUpgradeTakesTheExitWakeMarkOffAQueuedStartAndKeepsTheStart(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	const wake = `{"op":"start","tree":"LEGION-208","role":"architect","generation":1,` +
		`"task":"Your own exit stopped your session, and this message starts it again.",` +
		`"wakeKind":"role_message","wakeDetail":"legion.legion.LEGION-208.architect"`
	const plain = `{"op":"start","tree":"LEGION-209","role":"architect","generation":1}`
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('supervise', 'LEGION-208', '`+wake+`,"exitWake":true}', 3, now(), 'refused'),
		('supervise', 'LEGION-209', '`+plain+`', 0, now(), '')`)

	migrateThrough(t, st, endKeptTaskVersion)

	if marked := rowsAsText(t, st, `select issue from outbox where payload ? 'exitWake'`); len(marked) != 0 {
		t.Fatalf("after the upgrade the starts of %q still carry exitWake", marked)
	}
	kept := `select issue from outbox where kind = 'supervise' and (payload = '` + wake + `}'::jsonb or payload = '` + plain + `'::jsonb) order by issue`
	if got, want := rowsAsText(t, st, kept), []string{"LEGION-208", "LEGION-209"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the starts kept as they were, the mark aside, are of %q, want %q", got, want)
	}
}
