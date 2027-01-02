package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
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
	"github.com/sjawhar/legion/daemon/internal/claim"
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

const personalDoneProject, personalDoneIssue = "LIVEDONE", "LIVEDONE-1"
const personalDoneRepo = "acme/personal-done"

func TestPersonalDoneBrowserDaemon(t *testing.T) {
	stage := os.Getenv("PERSONAL_DONE_STAGE")
	if stage == "" {
		t.Skip("the real Chromium Personal Done row invokes this test before and after its close")
	}
	if stage != "prepare" && stage != "replay" {
		t.Fatalf("unknown Personal Done fixture stage %q", stage)
	}
	ctx := t.Context()
	boardDSN := personalDoneFixtureDSN(t, "PERSONAL_DONE_DISPATCH_DB", "/dispatch_e2e")
	daemonDSN := personalDoneFixtureDSN(t, "PERSONAL_DONE_DAEMON_DB", "/personal_done_daemon")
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
	failure, err := uuid.Parse(os.Getenv("PERSONAL_DONE_FAILURE"))
	if err != nil {
		t.Fatal("the Chromium fixture did not pass the recorded check failure ID")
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
		personalDoneRecordRepair(t, client, db, failure)
		initial, err = client.WorkflowSnapshot(ctx, personalDoneIssue)
		if err != nil || len(initial.Attempts) != 1 || !initial.Attempts[0].Delivered {
			t.Fatalf("the recorded fix is not delivered: %+v, %v", initial.Attempts, err)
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
		t.Logf("prepared delivered fix and stopped first daemon for %s", personalDoneIssue)
		return
	}

	if count, _, err := st.Boots(ctx, cfg.Project); err != nil || count != 2 {
		t.Fatalf("the persisted Legion database records %d boots, want 2: %v", count, err)
	}
	closed, err := client.ReadCloseState(ctx, personalDoneIssue)
	if err != nil || closed.State != "closed" || closed.Disposition != "ordinary" || closed.Request != nil {
		t.Fatalf("Dispatch's committed close is not ordinary: %+v, %v", closed, err)
	}
	var closeID, failureID int64
	if err := db.QueryRow(ctx, `select id from events where issue_key = $1 and type = 'issue.closed' and seq = $2
		and payload->'close'->>'disposition' = 'ordinary' and payload->>'closed_by_person' = 'true'`, personalDoneIssue, closed.Revision).Scan(&closeID); err != nil {
		t.Fatalf("find the browser's committed personal close at revision %d: %v", closed.Revision, err)
	}
	if err := db.QueryRow(ctx, `select e.id from events e join check_results r on r.check_issue_key = e.issue_key and r.event_seq = e.seq
		where e.issue_key = $1 and e.type = 'result.recorded' and r.id = $2 and r.verdict = 'fail' and e.seq < $3`, personalDoneIssue, failure, closed.Revision).Scan(&failureID); err != nil {
		t.Fatalf("find the older recorded result of the repaired defect: %v", err)
	}
	beforeEvents, err := client.EventsAfter(ctx, personalDoneIssue, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(initial.Attempts) != 1 || !initial.Attempts[0].Delivered || initial.Plan == nil || len(initial.Plan.Tasks) != 1 || initial.Plan.Tasks[0].FixesDefect != failure.String() {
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
	}
	replay(closeID, "issue.closed")
	testwait.Eventually(t, "the daemon applies the browser's close", func() bool {
		local := recordOf(t, st.Pool(), records, personalDoneIssue)
		return local.Status == record.DoneStatus && local.DispatchStatus == record.DoneStatus && local.LastDispatchSeq == closed.Revision
	})
	replay(closeID, "issue.closed")
	replay(failureID, "result.recorded")
	d.stop()

	local := recordOf(t, st.Pool(), records, personalDoneIssue)
	if local.Status != record.DoneStatus || local.DispatchStatus != record.DoneStatus || local.Phase != phase.Done ||
		local.ClosedOnChecksAt != nil || local.Generation != 1 || local.LastDispatchSeq != closed.Revision {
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
	if err != nil || after.Open || after.Status != record.DoneStatus || after.Revision != initial.Revision || len(after.Attempts) != 1 || after.Attempts[0].ID != initial.Attempts[0].ID || !after.Attempts[0].Delivered {
		t.Fatalf("ordinary close replay changed Dispatch's stored issue or repair: %+v, %v", after, err)
	}
	afterEvents, err := client.EventsAfter(ctx, personalDoneIssue, 0)
	if err != nil || !slices.EqualFunc(beforeEvents, afterEvents, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
		t.Fatalf("ordinary close replay changed the stored issue history: before %d, after %d, %v", len(beforeEvents), len(afterEvents), err)
	}
	t.Logf("restarted daemon acknowledged duplicate close and older failure for %s; no task, reopen or verified close", personalDoneIssue)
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

func personalDoneRecordRepair(t *testing.T, client *dispatch.HTTPClient, db *pgx.Conn, failure uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	const fix = "repair"
	write := dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{{
			ID: fix, Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(true),
		}},
	}
	if _, err := client.PutTaskPlan(ctx, personalDoneIssue, uuid.NewString(), write); err != nil {
		t.Fatalf("register the open task on which Dispatch can recognize a check defect: %v", err)
	}
	open, err := client.ReadCloseState(ctx, personalDoneIssue)
	if err != nil || !slices.ContainsFunc(open.Blockers, func(block dispatch.CloseBlocker) bool { return block.Rule == "CLOSE_DEFECT_OPEN" }) {
		t.Fatalf("the check failure did not stand as an open defect before the repair: %+v, %v", open.Blockers, err)
	}
	write.Tasks[0].FixesDefect = failure.String()
	plan, err := client.PutTaskPlan(ctx, personalDoneIssue, uuid.NewString(), write)
	if err != nil {
		t.Fatalf("register the task fixing the recorded failure: %v", err)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, personalDoneIssue)
	if err != nil || len(snapshot.Tasks) != 1 || snapshot.Tasks[0].ID != fix {
		t.Fatalf("read the recorded repair slot: %+v, %v", snapshot.Tasks, err)
	}
	slot := snapshot.Tasks[0].Key
	version := 0
	if plan.Version != nil {
		version = *plan.Version
	}
	attempt, receipt := uuid.NewString(), uuid.NewString()
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, $4, gen_random_uuid(), $5, $6, $7, jsonb_build_object('id', $4::text, 'role', 'implementer'))`,
			personalDoneIssue, attempt, slot, fix, personalDoneProject, plan.ID, version)
		batch.Queue(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2, 1, $2::uuid::text, 'task', 0, 1, 'personal-done-repair', gen_random_uuid())`, personalDoneIssue, attempt)
		batch.Queue(`insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			select $1, issue_key, $2, 1, 'Repaired the deployed check.', 'pass', head_sha, '{}',
			       jsonb_build_object('repository', repo, 'number', number), pull_repository_id, pull_request_id
			from pull_request_heads where issue_key = $3 and number = 31`, receipt, attempt, personalDoneIssue)
		batch.Queue(`insert into workflow_task_pull_requests
			(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
			select repo, number, issue_key, $1, head_ref, pull_repository_id, pull_request_id
			from pull_request_heads where issue_key = $2 and number = 31`, slot, personalDoneIssue)
		batch.Queue(`update workflow_task_slots set attempt = $1 where issue_key = $2 and task_key = $3`, attempt, personalDoneIssue, slot)
		return tx.SendBatch(ctx, batch).Close()
	}); err != nil {
		t.Fatalf("seed the repair's existing accepted report at its protected merge: %v", err)
	}
}
