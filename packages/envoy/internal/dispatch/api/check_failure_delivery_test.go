package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestACIFailureReachesTheAssignedTesterAndTheHandleInputs(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	const firstLog = "https://github.com/" + ciJobRepository + "/runs/501"
	sends := make(chan listenerwire.SendRequest, 2)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/registry/assigned-tester":
			_, _ = w.Write([]byte(`{"session_id":"assigned-tester","title":"Assigned tester","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["steer"],"last_seen":42}`))
		case "/v1/messages/send":
			var send listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&send); err != nil {
				http.Error(w, "cannot decode send", http.StatusBadRequest)
				return
			}
			select {
			case sends <- send:
			default:
				t.Error("unexpected extra Envoy send")
			}
			_, _ = w.Write([]byte(`{"event_id":"ci-failure-taken","recipient":"assigned-tester"}`))
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(listener.Close)
	rig.settler.messages.deps.Envoy = envoy.New(listener.URL, envoy.WithAccountTokenFile(testEnvoyAccountTokenFile(t, listener.URL)))
	runRelayBeside(t, rig.settler.messages)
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
	observe := func(head string, id uint64, status, conclusion string) []checkStatesEvent {
		t.Helper()
		rig.ci.webhook(owner, name, 70, head, checkStatesJob, id, status, conclusion, time.Now().UTC().Format(time.RFC3339Nano))
		if status == "completed" {
			rig.ci.settleRecord(owner, name, 70, head)
		}
		execute(`insert into check_states_owed (issue_key) values ($1)`, rig.issue)
		return settleOwed(t, rig)
	}
	record := func(head string, id uint64) []checkStatesEvent {
		t.Helper()
		return observe(head, id, "completed", "failure")
	}
	handleInputs := func() []string {
		t.Helper()
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, failed, err := readRuntimeHandle(ctx, tx, ciJobProject, handle)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatal(err)
		}
		inputs, err := rig.served.ciFailureInputs(ctx, failed)
		if err != nil {
			t.Fatal(err)
		}
		read := make([]string, 0, len(inputs))
		for _, input := range inputs {
			read = append(read, string(input))
		}
		return read
	}
	repeats := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from work_obligations where addressed_issue=$1
			and kind='check_state' and source_id=$2`, rig.issue, repo+":"+first+":k3:1").Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	settled := record(first, 501)
	wantEvents(t, "CI job failed at the current head", eventsOfCheck(settled, "k3", first), stateWant{"k3", first, "no", "fail"})
	testwait.Until(t, "the CI failure listener receipt to be persisted", func() (int, bool) {
		var sent int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from message_deliveries d join messages m on m.id=d.message_id
			where m.target='session:assigned-tester' and position($1 in m.body)>0
			and d.envelope_id='ci-failure-taken' and d.session_id='assigned-tester'`, firstLog).Scan(&sent); err != nil {
			t.Fatal(err)
		}
		return sent, sent == 1
	})
	select {
	case sent := <-sends:
		if sent.TargetSession != "assigned-tester" || !strings.Contains(sent.Message, firstLog) {
			t.Fatalf("Envoy got the wrong tester notice: %+v", sent)
		}
	default:
		t.Fatal("the committed CI failure never reached Envoy")
	}
	var notes, architect int
	if err := rig.database.Pool.QueryRow(ctx, `select
		(select count(*) from messages where target='session:assigned-tester' and position($1 in body)>0),
		(select count(*) from work_obligations where addressed_issue=$2 and kind='check_state')`, firstLog, rig.issue).Scan(&notes, &architect); err != nil || notes != 1 || architect != 0 {
		t.Fatalf("current CI failure: tester messages=%d architect obligations=%d (%v)", notes, architect, err)
	}
	if inputs := handleInputs(); len(inputs) != 1 || !strings.Contains(inputs[0], firstLog) {
		t.Fatalf("the tester handle lacks the failing job: %s", inputs)
	}
	observe(first, 503, "in_progress", "")
	if inputs := handleInputs(); len(inputs) != 0 {
		t.Fatalf("a rerun in progress still lists a failure: %s", inputs)
	}
	record(first, 503)
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from messages where target='session:assigned-tester'`).Scan(&notes); err != nil || notes != 1 {
		t.Errorf("a rerun of the current job produced another failure message: %d (%v)", notes, err)
	}
	if got := repeats(); got != 1 {
		t.Errorf("a later failure of the same check at the same revision opened %d architect obligations, want 1", got)
	}
	if inputs := handleInputs(); len(inputs) != 1 || !strings.Contains(inputs[0], "/runs/503") {
		t.Fatalf("the tester handle does not link the rerun's failing job: %s", inputs)
	}
	record(first, 506)
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from messages where target='session:assigned-tester'`).Scan(&notes); err != nil || notes != 1 {
		t.Errorf("a second rerun of the current job produced another failure message: %d (%v)", notes, err)
	}
	if got := repeats(); got != 1 {
		t.Errorf("the architect got the same check and revision %d times, want once", got)
	}
	pushHead(t, rig.database, repo, 70, first, second, rig.issue, time.Now())
	record(first, 504)
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from messages where target='session:assigned-tester'`).Scan(&notes); err != nil || notes != 1 {
		t.Fatalf("a superseded head generated an extra notification: %d (%v)", notes, err)
	}
	select {
	case sent := <-sends:
		t.Fatalf("a superseded head reached Envoy: %+v", sent)
	default:
	}
	execute(`update work_session_requests set state='reported' where request_id=$1`, request)
	record(second, 505)
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from work_obligations where addressed_issue=$1
		and kind='check_state' and source_id=$2`, rig.issue, repo+":"+second+":k3:1").Scan(&architect); err != nil || architect != 1 {
		t.Errorf("failed CI with no assigned tester should open one architect obligation: %d (%v)", architect, err)
	}
}
