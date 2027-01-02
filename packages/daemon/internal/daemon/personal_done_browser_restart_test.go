package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPersonalDoneBrowserDaemon(t *testing.T) {
	stage := os.Getenv("PERSONAL_DONE_STAGE")
	if stage == "" {
		t.Skip("the real Chromium Personal Done row invokes this test before and after its close")
	}
	if stage != "prepare" && stage != "replay" && stage != "late" && stage != "defect" {
		t.Fatalf("unknown Personal Done fixture stage %q", stage)
	}
	ctx := t.Context()
	personalDoneProject := os.Getenv("PERSONAL_DONE_PROJECT")
	personalDoneIssue := os.Getenv("PERSONAL_DONE_ISSUE")
	personalDoneRepo := os.Getenv("PERSONAL_DONE_REPO")
	repair := os.Getenv("PERSONAL_DONE_REPAIR")
	boardDSN := personalDoneFixtureDSN(t, "PERSONAL_DONE_DISPATCH_DB", "/dispatch_e2e")
	daemonDSN := personalDoneFixtureDSN(t, "PERSONAL_DONE_DAEMON_DB", "/personal_done_"+strings.ToLower(personalDoneProject))
	root, binary := os.Getenv("PERSONAL_DONE_ROOT"), os.Getenv("PERSONAL_DONE_DISPATCH_BIN")
	if !filepath.IsAbs(root) || !filepath.IsAbs(binary) {
		t.Fatal("the Chromium harness must give the repository root and its built Dispatch executable")
	}
	webDist := os.Getenv("DISPATCH_E2E_WEB_DIST")
	if !filepath.IsAbs(webDist) {
		t.Fatal("the Chromium harness must give its built web directory")
	}
	githubPort, err := strconv.ParseUint(os.Getenv("PERSONAL_DONE_GITHUB_PORT"), 10, 16)
	if err != nil || githubPort == 0 {
		t.Fatal("the Chromium harness must give its GitHub fixture's loopback port")
	}
	var failure uuid.UUID
	if raw := os.Getenv("PERSONAL_DONE_FAILURE"); raw != "" {
		failure, err = uuid.Parse(raw)
		if err != nil || failure == uuid.Nil {
			t.Fatal("the Chromium fixture did not pass a valid recorded check failure ID")
		}
	}
	var late uuid.UUID
	if stage == "late" {
		late, err = uuid.Parse(os.Getenv("PERSONAL_DONE_LATE_FAILURE"))
		if err != nil || late == uuid.Nil || late == failure {
			t.Fatal("the Chromium fixture did not pass the new post-close failure ID")
		}
	}
	_, bus := testnats.StartInProcess(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		binary: binary, database: boardDSN, root: root, natsURL: bus,
		github: "http://127.0.0.1:" + strconv.FormatUint(githubPort, 10),
		env:    []string{"DISPATCH_WEB_DIST=" + webDist},
	})
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, personalDoneProject, nil))
	initial, err := client.WorkflowSnapshot(ctx, personalDoneIssue)
	if err != nil || initial.Project != personalDoneProject || initial.Repository == nil || *initial.Repository != personalDoneRepo {
		t.Fatalf("read the browser's exact stored issue: %+v, %v", initial, err)
	}
	db, err := pgx.Connect(ctx, boardDSN)
	if err != nil {
		t.Fatal("open the same disposable Dispatch database as the Chromium row")
	}
	defer db.Close(ctx)
	if stage == "defect" {
		if !initial.Open || failure == uuid.Nil {
			t.Fatal("the unresolved-defect case needs an open issue and a recorded failure")
		}
		personalDoneRecordDelivery(t, client, db, personalDoneProject, personalDoneIssue, failure, false)
		return
	}
	cfg := testConfigOn(t, daemonDSN)
	cfg.Project, cfg.DispatchURL, cfg.DispatchTokenBroker = personalDoneProject, board.base, true
	cfg.Projects = map[string]config.Project{personalDoneProject: {}}
	cfg.NatsURLs = []string{bus}
	cfg.EnvoyURL = board.base
	cfg.ControllerWakeInterval = time.Hour
	st, err := testpg.OpenStore(ctx, daemonDSN)
	if err != nil {
		t.Fatal("open the Chromium fixture's disposable Legion database")
	}
	defer st.Close()
	migrateTestStore(t, ctx, daemonDSN, st)
	records := record.NewStore()
	project := claimProjectOf(t, cfg)
	if stage == "prepare" {
		if !initial.Open || initial.Status != "in_progress" {
			t.Fatalf("prepare saw no open issue awaiting the browser's close: %+v", initial)
		}
		if failure != uuid.Nil {
			personalDoneRecordDelivery(t, client, db, personalDoneProject, personalDoneIssue, failure, true)
			initial, err = client.WorkflowSnapshot(ctx, personalDoneIssue)
			if err != nil || len(initial.Attempts) != 2 || !initial.Attempts[0].Delivered || !initial.Attempts[1].Delivered {
				t.Fatalf("the recorded fix is not delivered: %+v, %v", initial.Attempts, err)
			}
		}
		seedWorkflowTreeIn(t, st, project, record.Issue{
			Key: personalDoneIssue, Tree: personalDoneIssue, Project: personalDoneProject, Title: "Ship the deployed changes",
			Status: initial.Status, DispatchStatus: initial.Status, Phase: phase.Verifying, Generation: 1,
			HandedOver: true, Rank: "U", Repo: personalDoneRepo, GitHubRepo: personalDoneRepo, DefaultBranch: "main",
			LastDispatchSeq: initial.Revision,
		})
	} else if initial.Open || initial.Status != record.DoneStatus {
		t.Fatalf("restart did not read the committed ordinary Done on the browser's issue: %+v", initial)
	}

	rt := fake.NewRuntime()
	opts := fakeRuntime(rt, &built{})
	opts.controllerFirstWake = time.Hour
	d := startDaemon(t, cfg, opts)
	if stage == "prepare" {
		local := recordOf(t, st.Pool(), records, personalDoneIssue)
		if local.Status != "in_progress" || local.ClosedOnChecksAt != nil {
			t.Fatalf("the first daemon did not leave the browser's issue open: %+v", local)
		}
		d.stop()
		t.Logf("stopped the first daemon before the browser close of %s", personalDoneIssue)
		return
	}

	boots := 2
	if stage == "late" {
		boots++
	}
	if count, _, err := st.Boots(ctx, cfg.Project); err != nil || count != boots {
		t.Fatalf("the persisted Legion database records %d boots, want %d: %v", count, boots, err)
	}
	closed, err := client.ReadCloseState(ctx, personalDoneIssue)
	if err != nil || closed.State != "closed" || closed.Disposition != "ordinary" ||
		closed.Request == nil || closed.Request.Code != "CLOSE_CHECK_PENDING" {
		t.Fatalf("ordinary Done did not preserve the refused verified-close request: %+v, %v", closed, err)
	}
	var closeID, closeSeq int64
	if err := db.QueryRow(ctx, `select id, seq from events where issue_key = $1 and type = 'issue.closed'
		and payload->'close'->>'disposition' = 'ordinary' and payload->>'closed_by_person' = 'true'
		order by seq desc limit 1`, personalDoneIssue).Scan(&closeID, &closeSeq); err != nil {
		t.Fatalf("find the browser's committed personal close: %v", err)
	}
	var failureID, repairPassID int64
	if failure != uuid.Nil {
		if err := db.QueryRow(ctx, `select failed_event.id, passed_event.id
			from check_results failed
			join events failed_event on failed_event.issue_key = failed.check_issue_key
				and failed_event.seq = failed.event_seq and failed_event.type = 'result.recorded'
			join check_results passed on passed.check_issue_key = failed.check_issue_key
				and passed.check_block_id = failed.check_block_id and passed.verdict = 'pass'
			join events passed_event on passed_event.issue_key = passed.check_issue_key
				and passed_event.seq = passed.event_seq and passed_event.type = 'result.recorded'
			where failed.check_issue_key = $1 and failed.id = $2 and failed.verdict = 'fail'
				and passed.commit_sha = $4 and passed.commit_sha <> failed.commit_sha
				and failed.event_seq < passed.event_seq and passed.event_seq < $3
			order by passed.event_seq desc limit 1`, personalDoneIssue, failure, closeSeq, repair).Scan(&failureID, &repairPassID); err != nil {
			t.Fatalf("find the original defect and the passing production result of its repair: %v", err)
		}
	}
	var lateID int64
	if late != uuid.Nil {
		if err := db.QueryRow(ctx, `select recorded.id from check_results result
			join events recorded on recorded.issue_key = result.check_issue_key and recorded.seq = result.event_seq
			where result.check_issue_key = $1 and result.id = $2 and result.verdict = 'fail'
				and recorded.type = 'result.recorded' and recorded.seq > $3`, personalDoneIssue, late, closeSeq).Scan(&lateID); err != nil {
			t.Fatalf("find the failure Dispatch recorded after ordinary Done: %v", err)
		}
	}
	beforeEvents, err := client.EventsAfter(ctx, personalDoneIssue, 0)
	if err != nil {
		t.Fatal(err)
	}
	if failure == uuid.Nil {
		if len(initial.Attempts) != 0 || initial.Plan != nil {
			t.Fatalf("the issue without defect history held a repair: %+v", initial)
		}
	} else if len(initial.Attempts) != 2 || !initial.Attempts[0].Delivered || !initial.Attempts[1].Delivered || initial.Plan == nil ||
		!slices.ContainsFunc(initial.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == "repair" && task.FixesDefect == failure.String()
		}) {
		t.Fatalf("the ordinary close did not retain the recorded failed check and its delivered fix: %+v", initial)
	}
	conn, err := nats.Connect(bus)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", "legion-go-"+personalDoneProject+"-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	var lastReplay uint64
	replay := func(id int64, kind string) {
		t.Helper()
		raw, found, err := client.IssueEvent(ctx, personalDoneIssue, id)
		if err != nil || !found {
			t.Fatalf("read the stored %s event %d: found=%t, %v", kind, id, found, err)
		}
		subject := "notifications.dispatch.issue." + personalDoneProject + "." + personalDoneIssue + "." + kind
		eventID := strconv.FormatInt(id, 10)
		if err := putEnvelopeOn(js, subject, "dispatch", eventID, string(raw)); err != nil {
			t.Fatal(err)
		}
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			SourceEventID string `json:"source_event_id"`
			Payload       string `json:"payload"`
		}
		if err := json.Unmarshal(message.Data, &envelope); err != nil || message.Sequence <= lastReplay ||
			envelope.SourceEventID != eventID || !bytes.Equal([]byte(envelope.Payload), raw) {
			t.Fatalf("the stream did not store the exact %s replay of event %d at a new sequence", kind, id)
		}
		lastReplay = message.Sequence
		testwait.Eventually(t, "the restarted daemon acknowledges the stored "+kind, func() bool {
			info, err := consumer.Info(ctx)
			return err == nil && info.AckFloor.Stream >= message.Sequence
		})
		if kind == "result.recorded" {
			local := recordOf(t, st.Pool(), records, personalDoneIssue)
			if local.Status != record.DoneStatus || local.DispatchStatus != record.DoneStatus {
				t.Fatalf("replaying %s changed the close or verified-close request in the daemon: %+v", kind, local)
			}
		}
		state, err := client.ReadCloseState(ctx, personalDoneIssue)
		if err != nil || !reflect.DeepEqual(state, closed) {
			t.Fatalf("replaying %s changed the close or verified-close request: %+v, %v", kind, state, err)
		}
		snapshot, err := client.WorkflowSnapshot(ctx, personalDoneIssue)
		if err != nil || snapshot.Open || snapshot.Revision != initial.Revision ||
			!reflect.DeepEqual(snapshot.Checks, initial.Checks) || !reflect.DeepEqual(snapshot.Plan, initial.Plan) {
			t.Fatalf("replaying %s changed either check or the delivered repair: %+v, %v", kind, snapshot, err)
		}
	}
	replay(closeID, "issue.closed")
	testwait.Eventually(t, "the daemon applies the browser's close", func() bool {
		local := recordOf(t, st.Pool(), records, personalDoneIssue)
		return local.Status == record.DoneStatus && local.DispatchStatus == record.DoneStatus && local.LastDispatchSeq == closeSeq
	})
	replay(closeID, "issue.closed")
	if failure != uuid.Nil {
		replay(failureID, "result.recorded")
		replay(repairPassID, "result.recorded")
	}
	if lateID != 0 {
		replay(lateID, "result.recorded")
	}
	d.stop()

	local := recordOf(t, st.Pool(), records, personalDoneIssue)
	if local.Status != record.DoneStatus || local.DispatchStatus != record.DoneStatus || local.Phase != phase.Done ||
		local.ClosedOnChecksAt != nil || local.Generation != 1 || local.LastDispatchSeq != closeSeq {
		t.Fatalf("replay changed the browser's ordinary Done: %+v", local)
	}
	var launches int
	if err := st.Pool().QueryRow(ctx, `select count(*) from task_agent_launches where issue = $1`, personalDoneIssue).Scan(&launches); err != nil || launches != 0 {
		t.Fatalf("ordinary close replay recorded %d new task launches: %v", launches, err)
	}
	var defects []record.Defect
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		defects, err = records.Defects(ctx, tx, personalDoneIssue)
		return err
	}); err != nil || len(defects) != 0 {
		t.Fatalf("ordinary close replay created local defects: %+v, %v", defects, err)
	}
	after, err := client.WorkflowSnapshot(ctx, personalDoneIssue)
	if err != nil || after.Open || after.Status != record.DoneStatus || after.Revision != initial.Revision ||
		!reflect.DeepEqual(after.Attempts, initial.Attempts) {
		t.Fatalf("ordinary close replay changed Dispatch's stored issue or repair: %+v, %v", after, err)
	}
	afterEvents, err := client.EventsAfter(ctx, personalDoneIssue, 0)
	if err != nil || !slices.EqualFunc(beforeEvents, afterEvents, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
		t.Fatalf("ordinary close replay changed the stored issue history: before %d, after %d, %v", len(beforeEvents), len(afterEvents), err)
	}
	t.Logf("restarted daemon acknowledged the duplicate close for %s; prior defect and repair replayed=%t", personalDoneIssue, failure != uuid.Nil)
}

func personalDoneFixtureDSN(t *testing.T, name, database string) string {
	t.Helper()
	raw := os.Getenv(name)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "" || u.Path != database {
		t.Fatalf("%s must name the browser harness's private socket %s database", name, database)
	}
	host := u.Query().Get("host")
	if !filepath.IsAbs(host) || strings.Contains(host, ",") || !strings.Contains(host, "/dispatch-e2e-run-") {
		t.Fatalf("%s must use the browser harness's own PostgreSQL socket", name)
	}
	return raw
}

func personalDoneRecordDelivery(t *testing.T, client *dispatch.HTTPClient, db *pgx.Conn, personalDoneProject, personalDoneIssue string, failure uuid.UUID, repair bool) {
	t.Helper()
	ctx := t.Context()
	const work, fix = "work", "repair"
	write := dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{{
			ID: work, Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(true),
		}},
	}
	plan, err := client.PutTaskPlan(ctx, personalDoneIssue, uuid.NewString(), write)
	if err != nil {
		t.Fatalf("register the open task on which Dispatch can recognize a check defect: %v", err)
	}
	personalDoneDeliveryAttempt(t, client, db, personalDoneProject, personalDoneIssue, plan.ID, plan.Version, work, 31)
	open, err := client.ReadCloseState(ctx, personalDoneIssue)
	if err != nil || !slices.ContainsFunc(open.Blockers, func(block dispatch.CloseBlocker) bool { return block.Rule == "CLOSE_DEFECT_OPEN" }) {
		t.Fatalf("the check failure did not stand as an open defect before the repair: %+v, %v", open.Blockers, err)
	}
	if !repair {
		return
	}
	write.Tasks = append(write.Tasks, dispatch.WorkflowTask{
		ID: fix, Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{},
		Merges: new(true), FixesDefect: failure.String(),
	})
	plan, err = client.PutTaskPlan(ctx, personalDoneIssue, uuid.NewString(), write)
	if err != nil {
		t.Fatalf("register the task fixing the recorded failure: %v", err)
	}
	personalDoneDeliveryAttempt(t, client, db, personalDoneProject, personalDoneIssue, plan.ID, plan.Version, fix, 32)
}

func personalDoneDeliveryAttempt(t *testing.T, client *dispatch.HTTPClient, db *pgx.Conn, project, issue, plan string, version *int, id string, pull int) {
	t.Helper()
	ctx := t.Context()
	snapshot, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		t.Fatalf("read the delivery task %s: %v", id, err)
	}
	at := slices.IndexFunc(snapshot.Tasks, func(task dispatch.WorkflowTaskSlot) bool { return task.ID == id })
	if at < 0 {
		t.Fatalf("the plan has no task %s: %+v", id, snapshot.Tasks)
	}
	slot := snapshot.Tasks[at].Key
	planVersion := 0
	if version != nil {
		planVersion = *version
	}
	attempt, receipt := uuid.NewString(), uuid.NewString()
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, $4, gen_random_uuid(), $5, $6, $7, jsonb_build_object('id', $4::text, 'role', 'implementer'))`,
			issue, attempt, slot, id, project, plan, planVersion)
		batch.Queue(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2, 1, $2::uuid::text, 'task', 0, 1, $3, gen_random_uuid())`, issue, attempt, "personal-done-"+id)
		batch.Queue(`insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			select $1, issue_key, $2, 1, 'Delivered the planned change.', 'pass', head_sha, '{}',
			       jsonb_build_object('repository', repo, 'number', number), pull_repository_id, pull_request_id
			from pull_request_heads where issue_key = $3 and number = $4`, receipt, attempt, issue, pull)
		batch.Queue(`insert into workflow_task_pull_requests
			(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
			select repo, number, issue_key, $1, head_ref, pull_repository_id, pull_request_id
			from pull_request_heads where issue_key = $2 and number = $3`, slot, issue, pull)
		batch.Queue(`update workflow_task_slots set attempt = $1 where issue_key = $2 and task_key = $3`, attempt, issue, slot)
		return tx.SendBatch(ctx, batch).Close()
	}); err != nil {
		t.Fatalf("record task %s's accepted report for protected pull %d: %v", id, pull, err)
	}
}
