package store

import (
	"context"
	"reflect"
	"testing"
)

const claimsOverVersion = 20261223203748

func TestTheUpgradeQueuesEveryRetiredClaimAndLaunchesEveryUncertainOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, claimsOverVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'a closed root', 'done', 1, 'done', 'A', 1),
		('LEGION-2', 'LEGION-2', 'LEGION', 'a root at work', 'implementing', 1, 'in_progress', 'B', 1)`)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file, locator,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', issue, issue, role, 1, state, 'ses_' || token, 'ses_' || token || '.jsonl',
			case when state = 'retired' then null else jsonb_build_object('runtime', 'tmux', 'claim', token, 'incarnation', '31001:900001',
				'tmux', jsonb_build_object('window', '@3', 'pane', '%41')) end, 0, 0, 0, 0
		from (values ('legion-legion-legion-1-architect', 'LEGION-1', 'architect', 'retired'),
			('legion-legion-legion-2-architect', 'LEGION-2', 'architect', 'retired'),
			('legion-legion-legion-2-implementer', 'LEGION-2', 'implementer', 'launch_uncertain'),
			('legion-legion-legion-2-tester', 'LEGION-2', 'tester', 'ready')) seed(token, issue, role, state)`)

	migrateThrough(t, st, claimsOverVersion)

	const claims = `select token || ' ' || state || ' ' || (case when locator is null then 'no-process' else 'process' end) ||
		' ' || session || ' ' || (case when over then 'over' else 'live' end) from claims order by token`
	if got, want := rowsAsText(t, st, claims), []string{
		"legion-legion-legion-1-architect queued no-process ses_legion-legion-legion-1-architect over",
		"legion-legion-legion-2-architect queued no-process ses_legion-legion-legion-2-architect live",
		"legion-legion-legion-2-implementer launching process ses_legion-legion-legion-2-implementer live",
		"legion-legion-legion-2-tester ready process ses_legion-legion-legion-2-tester live",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the claims are %q, want %q", got, want)
	}
	for _, state := range []string{"retired", "launch_uncertain"} {
		if _, err := st.Pool().Exec(ctx, `update claims set state = $1 where token = 'legion-legion-legion-2-tester'`, state); err == nil {
			t.Errorf("the upgraded schema accepted the claim state %s", state)
		}
	}
	if left := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_name = 'claims' and column_name = 'retired'`); len(left) != 0 {
		t.Fatalf("after the upgrade the claims table still has the column %q", left)
	}
	if got, want := rowsAsText(t, st, `select pg_get_indexdef('claims_live'::regclass)`),
		[]string{"CREATE INDEX claims_live ON public.claims USING btree (project, tree) WITH (deduplicate_items=off) WHERE (NOT over)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade claims_live is %q, want %q", got, want)
	}
	applyVersion(t, st, endKeptTaskVersion)
	applyVersion(t, st, claimsReleaseStoppedVersion)
	applyVersion(t, st, deliveryPluginContractFloorVersion)
	live, err := st.LiveClaims(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	var tokens []string
	for _, c := range live {
		tokens = append(tokens, string(c.Token))
	}
	if want := []string{"legion-legion-legion-2-architect", "legion-legion-legion-2-implementer", "legion-legion-legion-2-tester"}; !reflect.DeepEqual(tokens, want) {
		t.Fatalf("after the upgrade the live claims are %q, want %q: the closed root's queued architect is over", tokens, want)
	}

	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-2-reviewer', 'legion', 'LEGION-2', 'LEGION-2', 'reviewer', 1, 'queued', 'ses_reviewer', '', 0, 0, 0, 0)`)
	if err := runWayBack(t, st, wayBackOf(t, deliveryPluginContractFloorVersion, deliveryPluginContractFloorRelease)); err != nil {
		t.Fatalf("run the way back of %d: %v", deliveryPluginContractFloorVersion, err)
	}
	if err := runWayBack(t, st, wayBackOf(t, claimsReleaseStoppedVersion, "the project release's stop mark")); err != nil {
		t.Fatalf("run the way back of %d: %v", claimsReleaseStoppedVersion, err)
	}
	if err := runWayBack(t, st, wayBackOf(t, endKeptTaskVersion, "the end's kept task")); err != nil {
		t.Fatalf("run the way back of %d: %v", endKeptTaskVersion, err)
	}
	if err := runWayBack(t, st, wayBackOf(t, claimsOverVersion, "the over mark")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got, want := rowsAsText(t, st, `select token || ' ' || state from claims order by token`), []string{
		"legion-legion-legion-1-architect retired",
		"legion-legion-legion-2-architect retired",
		"legion-legion-legion-2-implementer launching",
		"legion-legion-legion-2-reviewer queued",
		"legion-legion-legion-2-tester ready",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back the claims are %q, want %q", got, want)
	}
}
