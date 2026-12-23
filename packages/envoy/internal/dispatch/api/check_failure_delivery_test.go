package api

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestACIFailureReachesTheAssignedTesterAndTheHandleInputs(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	ctx := t.Context()
	repo := ciJobRepository
	owner, name, _ := strings.Cut(repo, "/")
	first, second := eachHeadH1, eachHeadH2
	request := uuid.NewString()
	handle := "rh_" + uuid.NewString()
	var execute = func(sql string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	execute(`update issues set mode='a2',status='in_progress' where key=$1`, rig.issue)
	execute(`insert into work_records(issue_key,record_revision) values ($1,1)`, rig.issue)
	execute(`insert into work_tasks(issue_key,task_id) values ($1,'subject')`, rig.issue)
	execute(`insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue) values ($2,70,$1,'subject',$1)`, rig.issue, repo)
	execute(`insert into work_session_requests(request_id,issue_key,task_id,role,session_id,runtime_handle,brief,checkout,inputs)
		values ($2,$1,'subject','tester','assigned-tester',$3,'Test the current work','{}','[]')`, rig.issue, request, handle)
	pushHead(t, rig.database, repo, 70, "", first, rig.issue, time.Now())
	const firstLog = "https://github.com/" + ciJobRepository + "/runs/501"
	record := func(head string, id uint64) []checkStatesEvent {
		t.Helper()
		rig.ci.webhook(owner, name, 70, head, checkStatesJob, id, "completed", "failure", time.Now().UTC().Format(time.RFC3339Nano))
		rig.ci.settleRecord(owner, name, 70, head)
		execute(`insert into check_states_owed (issue_key) values ($1)`, rig.issue)
		return settleOwed(t, rig)
	}
	settled := record(first, 501)
	wantEvents(t, "CI job failed at the current head", eventsOfCheck(settled, "k3", first), stateWant{"k3", first, "no", "fail"})
	var notes, architect int
	if err := rig.database.Pool.QueryRow(ctx, `select
		(select count(*) from messages where target='session:assigned-tester' and position($1 in body)>0),
		(select count(*) from work_obligations where addressed_issue=$2 and kind='check_state')`, firstLog, rig.issue).Scan(&notes, &architect); err != nil || notes != 1 || architect != 0 {
		t.Fatalf("current CI failure: tester messages=%d architect obligations=%d (%v)", notes, architect, err)
	}
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := readRuntimeHandle(ctx, tx, ciJobProject, handle)
	_ = tx.Rollback(ctx)
	if err != nil || len(resolved.Inputs) != 1 || !strings.Contains(string(resolved.Inputs[0]), firstLog) {
		t.Fatalf("the tester handle lacks the failing job: %s (%v)", resolved.Inputs, err)
	}
	pushHead(t, rig.database, repo, 70, first, second, rig.issue, time.Now())
	record(first, 502)
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from messages where target='session:assigned-tester'`).Scan(&notes); err != nil || notes != 1 {
		t.Fatalf("a superseded head generated an extra notification: %d (%v)", notes, err)
	}
}
