package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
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

type personDoneCopy struct {
	Key     string `json:"key"`
	Pull    int    `json:"pull"`
	Failure string `json:"failure,omitempty"`
}

type personDoneFixture struct {
	Project string           `json:"project"`
	Repo    string           `json:"repo"`
	Title   string           `json:"title"`
	Checks  []string         `json:"checks"`
	Copies  []personDoneCopy `json:"copies"`
}

type personDoneCheckRead struct {
	BlockID    string `json:"block_id"`
	PassStands struct {
		Answer string `json:"answer"`
		Reason string `json:"reason"`
		Deploy *struct {
			Commit string `json:"commit"`
		} `json:"deploy"`
	} `json:"pass_stands"`
	Results []struct {
		ID      string `json:"id"`
		Verdict string `json:"verdict"`
	} `json:"results"`
}

func TestPersonDoneAfterDeployDaemon(t *testing.T) {
	stage := os.Getenv("PERSONAL_DONE_STAGE")
	if stage == "" {
		t.Skip("the Chromium person-done-after-deploy spec runs this test before and after the person's close")
	}
	if stage != "prepare" && stage != "replay" {
		t.Fatalf("unknown stage %q", stage)
	}
	var fixture personDoneFixture
	if err := json.Unmarshal([]byte(os.Getenv("PERSON_DONE_FIXTURE")), &fixture); err != nil || fixture.Project == "" ||
		fixture.Repo == "" || len(fixture.Copies) != 2 || len(fixture.Checks) == 0 {
		t.Fatalf("the spec must name its project, repository, checks and two copies: %v", err)
	}
	signing := os.Getenv("PERSON_DONE_SIGNING_KEY")
	if signing == "" {
		t.Fatal("the spec must give the harness server's cookie key so both Dispatch processes share it")
	}
	ctx := t.Context()
	boardDSN := personalDoneFixtureDSN(t, "PERSONAL_DONE_DISPATCH_DB", "/dispatch_e2e")
	daemonDSN := personalDoneFixtureDSN(t, "PERSONAL_DONE_DAEMON_DB", "/person_done_after_deploy")
	root, binary, webDist := os.Getenv("PERSONAL_DONE_ROOT"), os.Getenv("PERSONAL_DONE_DISPATCH_BIN"), os.Getenv("DISPATCH_E2E_WEB_DIST")
	if !filepath.IsAbs(root) || !filepath.IsAbs(binary) || !filepath.IsAbs(webDist) {
		t.Fatal("the spec must give the repository root, the built Dispatch executable and the built web directory")
	}
	githubPort, err := strconv.ParseUint(os.Getenv("PERSONAL_DONE_GITHUB_PORT"), 10, 16)
	if err != nil || githubPort == 0 {
		t.Fatal("the spec must give the GitHub fixture's loopback port")
	}
	_, bus := testnats.StartInProcess(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		binary: binary, database: boardDSN, root: root, natsURL: bus,
		github: "http://127.0.0.1:" + strconv.FormatUint(githubPort, 10),
		env:    []string{"DISPATCH_WEB_DIST=" + webDist, "DISPATCH_SIGNING_KEY=" + signing},
	})
	transport := signedScratchDaemonTransport(t, fixture.Project, nil)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), transport)
	db, err := pgx.Connect(ctx, boardDSN)
	if err != nil {
		t.Fatal("open the spec's Dispatch database")
	}
	defer db.Close(ctx)
	cfg := testConfigOn(t, daemonDSN)
	cfg.Project, cfg.DispatchURL, cfg.DispatchTokenBroker = fixture.Project, board.base, true
	if cfg.DispatchTokenFile == "" {
		cfg.DispatchTokenFile = filepath.Join(t.TempDir(), "dispatch-token")
	}
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	cfg.Projects = map[string]config.Project{fixture.Project: {}}
	cfg.NatsURLs = []string{bus}
	cfg.EnvoyURL = board.base
	cfg.ControllerWakeInterval = time.Hour
	st, err := testpg.OpenStore(ctx, daemonDSN)
	if err != nil {
		t.Fatal("open the spec's Legion database")
	}
	defer st.Close()
	migrateTestStore(t, ctx, daemonDSN, st)
	records := record.NewStore()
	project := claimProjectOf(t, cfg)

	snapshots := map[string]dispatch.WorkflowSnapshot{}
	for _, copy := range fixture.Copies {
		snapshot, err := client.WorkflowSnapshot(ctx, copy.Key)
		if err != nil || snapshot.Project != fixture.Project || snapshot.Repository == nil || *snapshot.Repository != fixture.Repo {
			t.Fatalf("read the spec's stored copy %s: %+v, %v", copy.Key, snapshot, err)
		}
		if stage == "prepare" {
			if !snapshot.Open || snapshot.Status != "in_progress" {
				t.Fatalf("prepare found copy %s not open for the person's close: %+v", copy.Key, snapshot)
			}
			if copy.Failure != "" {
				failure, err := uuid.Parse(copy.Failure)
				if err != nil {
					t.Fatalf("copy %s names no failure ID: %v", copy.Key, err)
				}
				personDoneRecordRepair(t, client, db, fixture.Project, copy, failure)
				snapshot, err = client.WorkflowSnapshot(ctx, copy.Key)
				if err != nil || len(snapshot.Attempts) != 1 || !snapshot.Attempts[0].Delivered {
					t.Fatalf("the repair of copy %s is not delivered: %+v, %v", copy.Key, snapshot.Attempts, err)
				}
			}
			seedWorkflowTreeIn(t, st, project, record.Issue{
				Key: copy.Key, Tree: copy.Key, Project: fixture.Project, Title: fixture.Title,
				Status: snapshot.Status, DispatchStatus: snapshot.Status, Phase: phase.Verifying, Generation: 1,
				HandedOver: true, Rank: "U", Repo: fixture.Repo, GitHubRepo: fixture.Repo, DefaultBranch: "main",
				LastDispatchSeq: snapshot.Revision,
			})
		} else if snapshot.Open || snapshot.Status != record.DoneStatus {
			t.Fatalf("the restarted daemon's Dispatch does not hold copy %s Done: %+v", copy.Key, snapshot)
		}
		snapshots[copy.Key] = snapshot
	}

	rt := fake.NewRuntime()
	opts := fakeRuntime(rt, &built{})
	opts.controllerFirstWake = time.Hour
	opts.workflowTokens = &workflowTokenRecorder{}
	d := startDaemon(t, cfg, opts)
	if stage == "prepare" {
		for _, copy := range fixture.Copies {
			local := recordOf(t, st.Pool(), records, copy.Key)
			if local.Status != "in_progress" || local.ClosedOnChecksAt != nil {
				t.Fatalf("the first daemon did not leave copy %s open: %+v", copy.Key, local)
			}
		}
		d.stop()
		t.Logf("prepared the repair and stopped the first daemon")
		return
	}

	if count, _, err := st.Boots(ctx, cfg.Project); err != nil || count != 2 {
		t.Fatalf("the Legion database records %d boots, want 2: %v", count, err)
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
	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", "legion-go-"+fixture.Project+"-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	reader := &http.Client{Transport: transport}
	var lastReplay uint64
	for _, copy := range fixture.Copies {
		closed, err := client.ReadCloseState(ctx, copy.Key)
		if err != nil || closed.State != "closed" || closed.Disposition != "ordinary" ||
			(closed.Request != nil && closed.Request.Outcome != "refused") {
			t.Fatalf("copy %s holds no ordinary close: %+v, %v", copy.Key, closed, err)
		}
		var closeID int64
		if err := db.QueryRow(ctx, `select id from events where issue_key = $1 and type = 'issue.closed' and seq = $2
			and payload->'close'->>'disposition' = 'ordinary' and payload->>'closed_by_person' = 'true'`, copy.Key, closed.Revision).Scan(&closeID); err != nil {
			t.Fatalf("find the person's close of copy %s at revision %d: %v", copy.Key, closed.Revision, err)
		}
		prefix := "notifications.dispatch.issue." + fixture.Project + "." + copy.Key + "."
		notices := personDoneStoredNotices(t, stream, prefix)
		closeEvent := strconv.FormatInt(closeID, 10)
		closeAt := slices.IndexFunc(notices, func(n personDoneNotice) bool { return n.Kind == "issue.closed" && n.EventID == closeEvent })
		if closeAt < 0 {
			t.Fatalf("the stream holds no notice of the person's close %d of copy %s: %v", closeID, copy.Key, personDoneKinds(notices))
		}
		replays := []personDoneNotice{notices[closeAt], notices[closeAt]}
		if copy.Failure != "" {
			kept := snapshots[copy.Key]
			if kept.Plan == nil || len(kept.Plan.Tasks) != 1 || kept.Plan.Tasks[0].FixesDefect != copy.Failure ||
				len(kept.Attempts) != 1 || !kept.Attempts[0].Delivered {
				t.Fatalf("copy %s no longer holds its failure's delivered repair: %+v", copy.Key, kept)
			}
			var failed, repaired []personDoneNotice
			for _, n := range notices {
				switch {
				case n.Kind == "issue.closed":
				case n.Kind == "result.recorded" && strings.Contains(n.Payload, copy.Failure):
					failed = append(failed, n)
				case strings.Contains(n.Payload, kept.Plan.ID) || strings.Contains(n.Payload, kept.Attempts[0].ID):
					repaired = append(repaired, n)
				}
			}
			if len(failed) != 1 || len(repaired) == 0 {
				t.Fatalf("copy %s holds notices %v; want its one failed result and the notices of its repair, got %v and %v",
					copy.Key, personDoneKinds(notices), personDoneKinds(failed), personDoneKinds(repaired))
			}
			t.Logf("copy %s replays its failure %v and its repair %v", copy.Key, personDoneKinds(failed), personDoneKinds(repaired))
			replays = slices.Concat(replays, failed, repaired)
		}
		before := snapshots[copy.Key]
		beforeEvents, err := client.EventsAfter(ctx, copy.Key, 0)
		if err != nil {
			t.Fatal(err)
		}
		beforeChecks := personDoneChecks(t, reader, board.base, copy.Key, fixture.Checks)
		for index, r := range replays {
			if err := putEnvelopeOn(js, r.Subject, "dispatch", r.EventID, r.Payload); err != nil {
				t.Fatal(err)
			}
			message, err := stream.GetLastMsgForSubject(ctx, r.Subject)
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				SourceEventID string `json:"source_event_id"`
				Payload       string `json:"payload"`
			}
			if err := json.Unmarshal(message.Data, &envelope); err != nil || message.Sequence <= lastReplay ||
				envelope.SourceEventID != r.EventID || envelope.Payload != r.Payload {
				t.Fatalf("the stream did not store the exact replay of %s %s", r.Kind, r.EventID)
			}
			lastReplay = message.Sequence
			testwait.Eventually(t, "the restarted daemon acknowledges "+r.Kind, func() bool {
				info, err := consumer.Info(ctx)
				return err == nil && info.AckFloor.Stream >= message.Sequence
			})
			if index == 0 {
				testwait.Eventually(t, "the daemon applies the person's close of "+copy.Key, func() bool {
					local := recordOf(t, st.Pool(), records, copy.Key)
					return local.Status == record.DoneStatus && local.DispatchStatus == record.DoneStatus && local.LastDispatchSeq == closed.Revision
				})
			}
			after, err := client.WorkflowSnapshot(ctx, copy.Key)
			if err != nil || !reflect.DeepEqual(personDoneIssueOnly(before), personDoneIssueOnly(after)) {
				t.Fatalf("replay %d (%s) changed copy %s:\nbefore %+v\nafter  %+v\n%v", index, r.Kind, copy.Key, before, after, err)
			}
			if got := personDoneChecks(t, reader, board.base, copy.Key, fixture.Checks); !reflect.DeepEqual(beforeChecks, got) {
				t.Fatalf("replay %d (%s) changed the checks of %s: before %+v, after %+v", index, r.Kind, copy.Key, beforeChecks, got)
			}
			afterEvents, err := client.EventsAfter(ctx, copy.Key, 0)
			if err != nil || !slices.EqualFunc(beforeEvents, afterEvents, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
				t.Fatalf("replay %d (%s) changed the history of %s: %d events before, %d after, %v", index, r.Kind, copy.Key, len(beforeEvents), len(afterEvents), err)
			}
			state, err := client.ReadCloseState(ctx, copy.Key)
			if err != nil || state.State != "closed" || state.Disposition != "ordinary" || !reflect.DeepEqual(state.Request, closed.Request) || state.Revision != closed.Revision {
				t.Fatalf("replay %d (%s) changed the close of %s: %+v (request %+v), %v", index, r.Kind, copy.Key, state, state.Request, err)
			}
			local := recordOf(t, st.Pool(), records, copy.Key)
			if local.Status != record.DoneStatus || local.DispatchStatus != record.DoneStatus || local.Phase != phase.Done ||
				local.ClosedOnChecksAt != nil || local.LastDispatchSeq != closed.Revision {
				t.Fatalf("replay %d (%s) changed the daemon's record of %s: %+v", index, r.Kind, copy.Key, local)
			}
		}
		for _, check := range beforeChecks {
			if check.PassStands.Answer != "unknown" || check.PassStands.Reason != "no_result_from_deploy" {
				t.Fatalf("copy %s check %s stands %+v after the person's close, want unknown with no result from the deploy", copy.Key, check.BlockID, check.PassStands)
			}
		}
	}
	d.stop()
	for _, copy := range fixture.Copies {
		var launches int
		if err := st.Pool().QueryRow(ctx, `select count(*) from task_agent_launches where issue = $1`, copy.Key).Scan(&launches); err != nil || launches != 0 {
			t.Fatalf("the replays of %s launched %d tasks: %v", copy.Key, launches, err)
		}
		var defects []record.Defect
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			defects, err = records.Defects(ctx, tx, copy.Key)
			return err
		}); err != nil || len(defects) != 0 {
			t.Fatalf("the replays of %s made local defects: %+v, %v", copy.Key, defects, err)
		}
	}
	t.Logf("the restarted daemon took each replay and left both copies Done")
}

func personDoneChecks(t *testing.T, reader *http.Client, base, key string, ids []string) []personDoneCheckRead {
	t.Helper()
	response, err := reader.Get(base + "/api/v1/issues/" + key + "/results")
	if err != nil {
		t.Fatalf("read the results of %s: %v", key, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("read the results of %s: %d %s %v", key, response.StatusCode, body, err)
	}
	var read struct {
		Checks []personDoneCheckRead `json:"checks"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode the results of %s: %v", key, err)
	}
	checks := make([]personDoneCheckRead, 0, len(ids))
	for _, id := range ids {
		at := slices.IndexFunc(read.Checks, func(check personDoneCheckRead) bool { return check.BlockID == id })
		if at < 0 {
			t.Fatalf("the results of %s name no check %s", key, id)
		}
		checks = append(checks, read.Checks[at])
	}
	return checks
}

func personDoneRecordRepair(t *testing.T, client *dispatch.HTTPClient, db *pgx.Conn, project string, copy personDoneCopy, failure uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	const fix = "repair"
	write := dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{{
			ID: fix, Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(true),
		}},
	}
	if _, err := client.PutTaskPlan(ctx, copy.Key, uuid.NewString(), write); err != nil {
		t.Fatalf("register the task on which Dispatch can see the check's defect: %v", err)
	}
	open, err := client.ReadCloseState(ctx, copy.Key)
	if err != nil || !slices.ContainsFunc(open.Blockers, func(block dispatch.CloseBlocker) bool { return block.Rule == "CLOSE_DEFECT_OPEN" }) {
		t.Fatalf("the failed production result does not stand as an open defect before its repair: %+v, %v", open.Blockers, err)
	}
	write.Tasks[0].FixesDefect = failure.String()
	plan, err := client.PutTaskPlan(ctx, copy.Key, uuid.NewString(), write)
	if err != nil {
		t.Fatalf("register the task that repairs the failure: %v", err)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, copy.Key)
	if err != nil || len(snapshot.Tasks) != 1 || snapshot.Tasks[0].ID != fix {
		t.Fatalf("read the repair's slot: %+v, %v", snapshot.Tasks, err)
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
			copy.Key, attempt, slot, fix, project, plan.ID, version)
		batch.Queue(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2, 1, $2::uuid::text, 'task', 0, 1, 'person-done-repair', gen_random_uuid())`, copy.Key, attempt)
		batch.Queue(`insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			select $1, issue_key, $2, 1, 'Repaired the production check.', 'pass', head_sha, '{}',
			       jsonb_build_object('repository', repo, 'number', number), pull_repository_id, pull_request_id
			from pull_request_heads where issue_key = $3 and number = $4`, receipt, attempt, copy.Key, copy.Pull)
		batch.Queue(`insert into workflow_task_pull_requests
			(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
			select repo, number, issue_key, $1, head_ref, pull_repository_id, pull_request_id
			from pull_request_heads where issue_key = $2 and number = $3`, slot, copy.Key, copy.Pull)
		batch.Queue(`update workflow_task_slots set attempt = $1 where issue_key = $2 and task_key = $3`, attempt, copy.Key, slot)
		return tx.SendBatch(ctx, batch).Close()
	}); err != nil {
		t.Fatalf("seed the repair's accepted report at its protected merge: %v", err)
	}
}

func personDoneIssueOnly(snapshot dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	snapshot.Approval = dispatch.WorkflowApprovalBasis{}
	return snapshot
}

type personDoneNotice struct {
	Subject, Kind, EventID, Payload string
}

func personDoneKinds(notices []personDoneNotice) []string {
	kinds := make([]string, 0, len(notices))
	for _, n := range notices {
		kinds = append(kinds, n.Kind+"#"+n.EventID)
	}
	return kinds
}

func personDoneStoredNotices(t *testing.T, stream jetstream.Stream, prefix string) []personDoneNotice {
	t.Helper()
	ctx := t.Context()
	reader, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		FilterSubjects: []string{prefix + ">"}, AckPolicy: jetstream.AckNonePolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy, InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.DeleteConsumer(context.WithoutCancel(ctx), reader.CachedInfo().Name) }()
	info, err := reader.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pending := int(info.NumPending)
	seen := map[string]bool{}
	var notices []personDoneNotice
	for read := 0; read < pending; {
		batch, err := reader.Fetch(pending-read, jetstream.FetchMaxWait(5*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		got := 0
		for message := range batch.Messages() {
			got++
			var envelope struct {
				SourceEventID string `json:"source_event_id"`
				Payload       string `json:"payload"`
			}
			if err := json.Unmarshal(message.Data(), &envelope); err != nil {
				t.Fatalf("read the stored notice on %s: %v", message.Subject(), err)
			}
			kind := strings.TrimPrefix(message.Subject(), prefix)
			if seen[kind+"#"+envelope.SourceEventID] {
				continue
			}
			seen[kind+"#"+envelope.SourceEventID] = true
			notices = append(notices, personDoneNotice{message.Subject(), kind, envelope.SourceEventID, envelope.Payload})
		}
		if err := batch.Error(); err != nil {
			t.Fatal(err)
		}
		if got == 0 {
			t.Fatalf("read %d of the %d notices the stream holds under %s", read, pending, prefix)
		}
		read += got
	}
	return notices
}
