package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release before left task a at its review, step 2, with the reviewer's session launching and no
// step_starts row: it counted no start there. The upgrade's first boot opens that run at the count 0,
// which is the identity the boot of the release that counted starts gave it (workflow's
// OpenUncountedRuns). The boot's first task roster pass imports it as the reviewer's current attempt,
// keeps the recorded session as its launch, and writes its step_starts row. The reviewer resumes in the
// recorded session, and no legacy start of the reviewer's claim is ever queued. The test records
// the run at the import's commit, before a relaunch on another role profile can split it. The
// roster pass's processed event still marks when each issue the pass offered has had its reconcile.
func TestAnUpgradeKeepsTheUncountedRunOfTheReleaseBeforeAndGivesItsSessionTheTask(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInReviewing)
	pool := r.st.Pool()
	for _, statement := range []string{
		`create table boot_upgrade_outbox (id bigserial primary key, issue text, kind text not null, op text, role text, claim text, news text)`,
		`create function boot_upgrade_outbox_row() returns trigger language plpgsql as $$
			begin insert into boot_upgrade_outbox (issue, kind, op, role, claim, news)
			values (new.issue, new.kind, new.payload->>'op', new.payload->>'role', new.payload->>'claim', new.payload->>'news');
			return new; end $$`,
		`create trigger boot_upgrade_outbox_row after insert on outbox for each row execute function boot_upgrade_outbox_row()`,
		`create table boot_upgrade_import_runs as table step_starts with no data`,
		`create function boot_upgrade_capture_import_runs() returns trigger language plpgsql as $$
			begin
				insert into boot_upgrade_import_runs select * from step_starts where issue = new.issue;
				return new;
			end $$`,
		`create constraint trigger boot_upgrade_capture_import_runs after update on task_workflow_imports
			deferrable initially deferred for each row when (old.imported_at is null and new.imported_at is not null)
			execute function boot_upgrade_capture_import_runs()`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("install the boot's run and outbox observers: %v", err)
		}
	}
	if runs := textRows(t, pool, `select concat_ws(' ', task, (attempt).starts::text, run) from step_starts where issue = $1`, r.key); len(runs) != 0 {
		t.Fatalf("the store the release before left holds the runs %q of %s, want none: the case is a step whose start no release counted", runs, r.key)
	}
	token, recorded := r.token(claim.RoleReviewer), r.sessions[claim.RoleReviewer]
	want := workflow.StepID(r.key, 1, record.StepPlace{Task: r.left.task, Kind: "step", Place: r.left.place}, 0)

	r.boot()

	var mark string
	testwait.Eventually(t, "the boot's first task roster pass to mark its end", func() bool {
		var boot int64
		if err := pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from daemon_boot where project = $1`, r.cfg.Project).Scan(&boot); err != nil {
			t.Fatalf("read the boot's ID: %v", err)
		}
		mark = bootPassEvent(r.cfg.Project, boot)
		return boot != 0 && len(textRows(t, pool, `select event_id from processed_events where source = 'daemon' and event_id = $1`, mark)) == 1
	})
	if got := textRows(t, pool, `select a->>'id' from task_workflow_imports i, jsonb_array_elements(i.payload->'attempts') a
		where i.issue = $1 and i.imported_at is not null and (a->>'current')::boolean and a->>'role' = 'reviewer'`, r.key); !slices.Equal(got, []string{want}) {
		t.Fatalf("at %s the import of %s holds the current reviewer attempts %q, want the run the uncounted start opened, %s", mark, r.key, got, want)
	}
	if got := textRows(t, pool, `select concat_ws(' ', attempt::text, session, process_generation::text) from task_agent_launches
		where issue = $1 and claim_token = $2`, r.key, string(token)); !slices.Equal(got, []string{want + " " + recorded + " 1"}) {
		t.Fatalf("at %s the task custody of %s is %q, want attempt %s in the recorded session %s at generation 1", mark, token, got, want, recorded)
	}
	r.meet(claim.RoleReviewer)
	restarted := workflow.StepID(r.key, 1, record.StepPlace{Task: r.left.task, Kind: "step", Place: r.left.place}, 1)
	split := testwait.Until(t, "the reviewer relaunch to end the imported run and open its successor", func() ([]string, bool) {
		runs := textRows(t, pool, `select concat_ws(' ', (attempt).starts::text, run, record->>'id') from step_starts
			where issue = $1 and task = $2 and kind = 'step' and (attempt).place = $3 order by (attempt).starts`,
			r.key, r.left.task, r.left.place)
		return runs, slices.Equal(runs, []string{"0 ended " + want, "1 open " + restarted})
	})
	t.Logf("the reviewer relaunch ended the imported run before the assertion: %q", split)

	if got := textRows(t, pool, `select concat_ws(' ', (attempt).starts::text, run, claim, record->>'id', entry::text) from boot_upgrade_import_runs
		where issue = $1 and task = $2 and kind = 'step' and (attempt).place = $3`, r.key, r.left.task, r.left.place); !slices.Equal(got, []string{
		"0 open " + string(token) + " " + want + " 1"}) {
		t.Fatalf("when the boot imported %s, the runs at task %s, step %d, were %q, want the one open run at the count 0 with record %s and entry 1",
			r.key, r.left.task, r.left.place, got, want)
	}

	r.meet(claim.RoleReviewer)
	r.resumedInItsSession(claim.RoleReviewer)

	// The outbox names a claim of its role's default slot by no claim, so the starts are read by role.
	if starts := textRows(t, pool, `select concat_ws(' ', id::text, op, role, coalesce(claim, 'default'), coalesce(news, 'false'))
		from boot_upgrade_outbox where issue = $1 and kind = 'supervise' and op = 'start' and role = $2`, r.key, string(claim.RoleReviewer)); len(starts) != 0 {
		t.Fatalf("the boot queued the legacy starts %q of %s's reviewer, want none: the task path owns the reviewer's step and resumed %s", starts, r.key, token)
	}
}
