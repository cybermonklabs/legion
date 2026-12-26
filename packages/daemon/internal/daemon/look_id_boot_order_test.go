package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	bootRepairLine  = "gave open production check looks a look id and a new task, and open checks the generation they opened at"
	runLeftLineText = "workflow: production check of a run that left with no merge closes as not run"
)

func TestTheBootGivesTheChecksTheirGenerationsBeforeTheListingsLeaves(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	cfg := workflowConfig(t, natsURL)
	project := cfg.Project
	root, child, readmitted := project+"-1", project+"-2", project+"-3"
	board := newLiveDispatch(t, project)
	cfg.DispatchURL = board.url
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	opened, lingers, wake := now.Add(-72*time.Hour), now.Add(24*time.Hour), now.Add(24*time.Hour)
	issue := func(key, tree string, parent *string, at phase.Phase, generation uint64, status, rank string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: project, Tree: tree, Parent: parent,
			Title: key, Phase: at, Generation: generation, Status: status, DispatchStatus: status, HandedOver: parent == nil, Rank: rank, LastDispatchSeq: 2}
	}
	olderCheck := func(key, tree string, number int) record.ProductionCheck {
		return record.ProductionCheck{Issue: key, Project: project, Tree: tree, Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key,
			Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 1, LookWakeAt: &opened, WakeAt: &wake,
			LastWakeKind: "merge", LastWakeDetail: "merge-" + key, LastWakeAt: &opened}
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		closed := issue(root, root, nil, phase.Done, 1, "done", "U")
		closed.LingerUntil = &lingers
		parent := root
		for _, write := range []record.Issue{closed, issue(child, root, &parent, phase.Done, 3, "done", "V"), issue(readmitted, readmitted, nil, phase.Admitted, 8, "todo", "W")} {
			if _, err := seedIssueAt(ctx, tx, records, write, write.Phase); err != nil {
				return err
			}
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: readmitted, Index: 0, AdmittedAt: now}); err != nil {
			return err
		}
		for _, check := range []record.ProductionCheck{olderCheck(child, root, 42), olderCheck(readmitted, readmitted, 43)} {
			if err := records.PutProductionCheck(ctx, tx, check); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the issues and the checks as an older binary left them: %v", err)
	}
	for _, tree := range []string{root, readmitted} {
		if _, err := st.OpenTreeLifecycle(ctx, token, tree, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", tree, err)
		}
	}
	check := func(key string) record.ProductionCheck { return readProductionCheck(t, st.Pool(), records, key) }
	if childCheck, rootCheck := check(child), check(readmitted); !childCheck.Open() || !rootCheck.Open() ||
		childCheck.OpenedGeneration != 0 || rootCheck.OpenedGeneration != 0 {
		t.Fatalf("before accounting for the listing's events: child check %+v and re-admitted root check %+v, want both open without a generation",
			childCheck, rootCheck)
	}
	const applied, listed = 2, 3
	var updates []json.RawMessage
	for _, row := range []struct {
		key, status, parent, changed string
		labelled                     bool
	}{
		{root, "done", "", "rank", true},
		{child, "backlog", root, "status", false},
		{readmitted, "backlog", "", "status", true},
	} {
		seedBootDispatchWatermark(t, st.Pool(), row.key, applied)
		board.place(row.key, row.status, row.parent, row.labelled)
		board.sequence(row.key, "a0", listed)
		board.block(row.key, []string{})
		board.feed(row.key, listed)
		board.mu.Lock()
		payload := board.issueBody(row.key)
		board.mu.Unlock()
		payload["changed"] = []string{row.changed}
		raw, _ := board.storeNext(map[string]any{
			"issue_key": row.key, "project": project, "seq": listed, "type": "issue.updated", "notify": true,
			"actor": map[string]string{"kind": "user", "id": "operator"}, "created_at": now.Format(time.RFC3339Nano), "payload": payload,
		})
		updates = append(updates, raw)
	}
	board.listing()
	js := workflowJetStream(t, natsURL)
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)
	consumers, err := intake.OpenConsumers(t.Context(), js, st.Pool(), intake.ConsumerSpec{
		Project: project, AckWait: cfg.WorkerRPCTimeout, Logger: quietLogger(),
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
	})
	if err != nil {
		t.Fatalf("open the test daemon's intake consumers before boot: %v", err)
	}
	t.Cleanup(consumers.Close)
	giveUpBootDispatchUpdates(t, js, st.Pool(), board, updates...)

	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	logs := &syncBuffer{}
	startDaemonLogging(t, cfg, o, jsonLogger(logs))

	testwait.Eventually(t, "the listing's parks of "+child+" and "+readmitted+" applied", func() bool {
		return readIssue(t, st.Pool(), child).Status == "backlog" && !check(readmitted).Open()
	})
	if got := check(readmitted); got.Outcome != record.CheckNotRun || got.OpenedGeneration != 7 {
		t.Fatalf("the re-admitted root's check after the boot = %+v, want it given generation 7 and closed as not run", got)
	}
	if got := check(child); !got.Open() || got.OpenedGeneration != 3 {
		t.Fatalf("the done child's check after the boot = %+v, want it given generation 3 and open", got)
	}
	repaired, left := -1, -1
	for i, line := range strings.Split(logs.String(), "\n") {
		switch {
		case repaired < 0 && strings.Contains(line, `"msg":"`+bootRepairLine+`"`):
			repaired = i
			if !strings.Contains(line, `"generations":2`) || !strings.Contains(line, `"looks":0`) {
				t.Fatalf("the repair's line = %s, want two checks given a generation and no look an id", line)
			}
		case left < 0 && strings.Contains(line, `"msg":"`+runLeftLineText+`"`) && strings.Contains(line, `"issue":"`+readmitted+`"`):
			left = i
		}
	}
	if repaired < 0 || left < 0 || repaired > left {
		t.Fatalf("the repair's line is line %d and the close's line %d, want the repair first\nlog:\n%s", repaired, left, logs.String())
	}
}

func seedBootDispatchWatermark(t *testing.T, pool *store.Pool, key string, revision int64) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil || issue.LastDispatchSeq != revision {
			return fmt.Errorf("expected the fixture's committed issue at %d, got %+v", revision, issue)
		}
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{
			Key: key, Project: issue.Project, Seq: revision, Status: record.Carry(issue.DispatchStatus), Applied: true,
		})
	}); err != nil {
		t.Fatalf("seed the previously applied Dispatch revision of %s: %v", key, err)
	}
}

func giveUpBootDispatchUpdates(t *testing.T, js jetstream.JetStream, pool *store.Pool, board *liveDispatch, updates ...json.RawMessage) {
	t.Helper()
	if len(updates) == 0 {
		t.Fatal("boot evidence requires at least one retained issue update")
	}
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream for boot evidence: %v", err)
	}
	name := "legion-go-" + board.project + "-dispatch"
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatalf("open the boot evidence consumer %s: %v", name, err)
	}
	records := record.NewStore()
	for _, raw := range updates {
		var event struct {
			ID      int64  `json:"id"`
			Key     string `json:"issue_key"`
			Project string `json:"project"`
			Kind    string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil || event.ID <= 0 || event.Key == "" || event.Project != board.project || event.Kind != "issue.updated" {
			t.Fatalf("read the retained issue update for boot evidence: %s, %v", raw, err)
		}
		fact, unread, err := intake.DecodeDispatchEvent(event.Project, event.Key, raw)
		if _, ok := fact.(intake.DispatchIssue); !ok || len(unread) != 0 || err != nil {
			t.Fatalf("decode the retained update of %s with event ID %d: fact %T, unread %v, error %v", event.Key, event.ID, fact, unread, err)
		}
		board.storeEvent(event.Key, event.ID, raw)
		id := intake.DispatchEventID(event.ID)
		subject := subjectforms.IssueTopicPrefix + board.project + "." + event.Key + "." + event.Kind
		publishEnvelopeOn(t, js, subject, "dispatch", id, string(raw))
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.Remaining(t)))
		if err != nil {
			t.Fatalf("fetch %s from %s: %v", id, name, err)
		}
		msg, ok := <-batch.Messages()
		if !ok {
			t.Fatalf("no delivery of %s from %s: %v", id, name, batch.Error())
		}
		var envelope struct {
			ID      string `json:"event_id"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(msg.Data(), &envelope); err != nil || msg.Subject() != subject || envelope.ID != id || envelope.Payload != string(raw) {
			t.Fatalf("%s delivered %s, event %s, %v, want %s on %s with its retained payload", name, msg.Subject(), envelope.ID, err, id, subject)
		}
		metadata, err := msg.Metadata()
		if err != nil {
			t.Fatalf("read the delivered stream position of %s: %v", id, err)
		}
		message := record.IntakeMessage{
			Project: board.project, Consumer: name, Subject: subject, StreamCreated: stream.CachedInfo().Created,
			StreamSeq: metadata.Sequence.Stream, StoredAt: metadata.Timestamp, Headers: record.IntakeHeaders(msg.Headers()),
			Payload: msg.Data(), EventSource: "dispatch", EventID: id,
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			now := time.Now()
			const failure = "the update could not be applied before boot"
			noted, err := records.NoteFailure(ctx, tx, message, 3, failure, now)
			if err != nil {
				return err
			}
			if _, given, err := records.GiveUpIntakeMessage(ctx, tx, message.Project, noted.ID, record.GiveUpBound, failure, now); err != nil {
				return err
			} else if !given {
				return fmt.Errorf("intake failure %d was not given up", noted.ID)
			}
			return nil
		}); err != nil {
			t.Fatalf("commit the give-up for %s: %v", id, err)
		}
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge %s on %s after its give-up: %v", id, name, err)
		}
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		t.Fatalf("read the boot evidence consumer's acknowledgement floor: %v", err)
	}
	streamInfo, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("read the boot evidence stream's last sequence: %v", err)
	}
	if info.AckFloor.Stream < streamInfo.State.LastSeq || info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("%s before boot: acknowledgement floor %d, stream ends at %d, pending %d, awaiting acknowledgement %d",
			name, info.AckFloor.Stream, streamInfo.State.LastSeq, info.NumPending, info.NumAckPending)
	}
}
