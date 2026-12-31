package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release before left task a at its review, step 2, with the reviewer's session launching and no
// step_starts row there: it counted no start of the review. It counted the implementation's start and
// queued its result, which the reviewer's launch takes as its input. The upgrade's first boot opens
// the review's run at the count 0, which is the identity the boot of the release that counted starts
// gave it (workflow's OpenUncountedRuns). The boot's first task roster pass imports it as the
// reviewer's current attempt, keeps the recorded session as its launch, and writes its step_starts
// row. The reviewer resumes in the recorded session and owes that task, and no legacy start of the
// reviewer's claim is ever queued. The pass marks its end in processed_events once each issue it
// offered has had its reconcile, so each of these rows stands at the mark.
func TestAnUpgradeKeepsTheUncountedRunOfTheReleaseBeforeAndGivesItsSessionTheTask(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInReviewing,
		(*leftIssueRig).seedUncountedReview)
	pool := r.st.Pool()
	for _, statement := range []string{
		`create table boot_upgrade_outbox (id bigserial primary key, issue text, kind text not null, op text, role text, claim text, news text)`,
		`create function boot_upgrade_outbox_row() returns trigger language plpgsql as $$
			begin insert into boot_upgrade_outbox (issue, kind, op, role, claim, news)
			values (new.issue, new.kind, new.payload->>'op', new.payload->>'role', new.payload->>'claim', new.payload->>'news');
			return new; end $$`,
		`create trigger boot_upgrade_outbox_row after insert on outbox for each row execute function boot_upgrade_outbox_row()`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("watch the outbox's supervise rows: %v", err)
		}
	}
	if runs := textRows(t, pool, `select concat_ws(' ', task, (attempt).starts::text, run) from step_starts where issue = $1 and task = $2
		and (attempt).place = $3`, r.key, r.left.task, r.left.place); len(runs) != 0 {
		t.Fatalf("the store the release before left holds the runs %q of %s's review, want none: the case is a step whose start no release counted", runs, r.key)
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
	if got := textRows(t, pool, `select concat_ws(' ', attempt::text, session, launch::text) from task_agent_launches
		where issue = $1 and claim_token = $2`, r.key, string(token)); !slices.Equal(got, []string{want + " " + recorded + " 1"}) {
		t.Fatalf("at %s the task custody of %s is %q, want attempt %s with launch 1 in session %s", mark, token, got, want, recorded)
	}
	if got := textRows(t, pool, `select concat_ws(' ', (attempt).starts::text, run, claim, record->>'id', entry::text) from step_starts
		where issue = $1 and task = $2 and kind = 'step' and (attempt).place = $3`, r.key, r.left.task, r.left.place); !slices.Equal(got, []string{
		"0 open " + string(token) + " " + want + " 1"}) {
		t.Fatalf("at %s the runs of %s at task %s, step %d, are %q, want the one open run at the count 0 with record %s and entry 1",
			mark, r.key, r.left.task, r.left.place, got, want)
	}

	worker := r.meet(claim.RoleReviewer)
	r.resumedInItsSession(claim.RoleReviewer)
	launches, err := r.st.TaskClaimLaunches(t.Context(), token)
	if err != nil || len(launches) != 1 {
		t.Fatalf("the task launches of %s are %+v (%v), want the imported launch alone", token, launches, err)
	}
	owed := fmt.Sprintf("task:%s:%s:1:%d:%s", r.key, want, r.d.claim(token).Generation, launches[0].Task)
	request := api.OwedRequest{ClaimToken: token, SessionID: worker.session, Secret: worker.secret}
	var got api.OwedResponse
	var status int
	if !testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		var body []byte
		status, body = r.d.request(http.MethodPost, "/legion/v1/claims/owed", request, false)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("read the reviewer's owed work: status %d, body %q, %v", status, body, err)
		}
		return status == http.StatusOK && got.Owes && got.WorkID == owed
	}) {
		launches, err := r.st.TaskClaimLaunches(t.Context(), token)
		t.Fatalf("the resumed reviewer's owed work = %d %+v, want %s. Saved launches: %+v (%v)", status, got, owed, launches, err)
	}

	// The outbox names a claim of its role's default slot by no claim, so the starts are read by role.
	if starts := textRows(t, pool, `select concat_ws(' ', id::text, op, role, coalesce(claim, 'default'), coalesce(news, 'false'))
		from boot_upgrade_outbox where issue = $1 and kind = 'supervise' and op = 'start' and role = $2`, r.key, string(claim.RoleReviewer)); len(starts) != 0 {
		t.Fatalf("the boot queued the legacy starts %q of %s's reviewer, want none: the task path owns the reviewer's step and resumed %s", starts, r.key, token)
	}
}

func TestAWorkerResumedDuringUpgradeStillOwesItsImportedTask(t *testing.T) {
	t.Parallel()
	checkResumedWorkerOwesImportedTask(t, false)
}

func TestAWorkerResumesItsTaskAfterAnEarlierBootImportedIt(t *testing.T) {
	t.Parallel()
	checkResumedWorkerOwesImportedTask(t, true)
}

func checkResumedWorkerOwesImportedTask(t *testing.T, importBeforeBoot bool) {
	t.Helper()
	left := leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 1}
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	ctx, pool := t.Context(), r.st.Pool()
	role := claim.RoleImplementer
	token := r.token(role)
	if _, err := pool.Exec(ctx, `insert into claim_launches (claim, generation, role_profile)
		values ($1, 1, $2)`, token, runtime.RebuiltRoleProfile); err != nil {
		t.Fatalf("record the predecessor's role profile: %v", err)
	}
	attempt := workflow.StepID(r.key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, 0)

	if importBeforeBoot {
		w := &workflowRuntime{pool: pool, bootStore: r.st, dispatch: typedPlanDispatchClient(t, r.cfg), outbox: &outbox{},
			engine: new(workflow.Engine), dispatchProject: r.cfg.Project, log: quietLogger()}
		if err := w.prepareTaskWorkflow(ctx, r.key); err != nil {
			t.Fatalf("commit the workflow import before a restart: %v", err)
		}
	}
	r.boot()
	worker := r.meet(role)
	r.resumedInItsSession(role)
	current := r.d.claim(token)
	if current.Generation != 2 {
		t.Fatalf("the resumed worker has process generation %d, want 2 after the interrupted launch at generation 1", current.Generation)
	}
	request := api.OwedRequest{ClaimToken: token, SessionID: worker.session, Secret: worker.secret}
	want := fmt.Sprintf("task:%s:%s:1:2:default/a", r.key, attempt)
	var got api.OwedResponse
	var status int
	if !testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		var body []byte
		status, body = r.d.request(http.MethodPost, "/legion/v1/claims/owed", request, false)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("read owed work: status %d, body %q, %v", status, body, err)
		}
		return status == http.StatusOK && got.Owes && got.WorkID == want
	}) {
		launches, err := r.st.TaskClaimLaunches(ctx, token)
		t.Fatalf("the resumed worker's owed work = %d %+v, want %s. Saved launches: %+v (%v)", status, got, want, launches, err)
	}
	t.Logf("the resumed worker owes %s", got.WorkID)

	previous, err := store.TaskWaitLaunches(ctx, pool, token, 1, worker.session)
	if err != nil || len(previous) != 0 {
		t.Fatalf("the predecessor process can still read task custody after the resume: %+v, %v", previous, err)
	}
	t.Log("the predecessor process generation holds no task custody")
}
