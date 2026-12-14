package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The real HTTP publisher posts to a listener stand-in which forwards each payload
// to the requested NATS topic. A control follows each case on that same topic: a
// missing or misrouted subscription cannot make a suppressed notice look absent.
func TestNoNoticeGivesNoAct(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartInProcess(t)
	conn := testnats.Connect(t, url)
	topic := architectTopic(t, "LEGION-1")
	sub, err := conn.SubscribeSync(topic)
	if err != nil {
		t.Fatal(err)
	}
	controllerSub, err := conn.SubscribeSync(controllerRoleTopic)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/roles/"+legionController {
			_, _ = w.Write([]byte(`{"holder":"test-session","holder_state":"live"}`))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		var request struct {
			Topic   string  `json:"topic"`
			Payload *string `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Payload == nil {
			http.Error(w, "invalid publish", http.StatusBadRequest)
			return
		}
		if err := conn.Publish(request.Topic, []byte(*request.Payload)); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"holder":"test-session"}`))
	}))
	t.Cleanup(listener.Close)
	publisher := notify.New(listener.URL, "")
	finish := func(t *testing.T, runner *outbox, row record.OutboxRow) {
		t.Helper()
		if err := runner.finish(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		var exists bool
		if err := runner.pool.QueryRow(context.Background(), "select exists(select 1 from outbox where id = $1)", row.ID).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Fatalf("notice row %d remains after finish", row.ID)
		}
	}
	deliverArchitectRows := func(t *testing.T, runner *outbox, issue string) {
		t.Helper()
		ctx := context.Background()
		rows, err := runner.pool.Query(ctx, `select id, payload from outbox where issue = $1 and kind = $2 order by id`,
			issue, string(record.OutboxKindNotice))
		if err != nil {
			t.Fatal(err)
		}
		var queued []record.OutboxRow
		for rows.Next() {
			row := record.OutboxRow{Kind: record.OutboxKindNotice, Issue: issue}
			if err := rows.Scan(&row.ID, &row.Payload); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			queued = append(queued, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		rows.Close()
		for _, row := range queued {
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			notice, ok := payload.(record.Notice)
			if !ok {
				t.Fatalf("notice row decoded as %T", payload)
			}
			row.LeaseToken = leaseOutboxRow(t, runner.pool, row.ID)
			if err := runner.notice(ctx, row, notice); err != nil {
				t.Fatal(err)
			}
			finish(t, runner, row)
		}
	}
	readArchitect := func(t *testing.T, key string) []record.Notice {
		t.Helper()
		control := record.Notice{Kind: "child-status", Reason: "control " + key}
		if _, err := publisher.Publish(context.Background(), topic, "control", control, "control-"+key); err != nil {
			t.Fatal(err)
		}
		var got []record.Notice
		for {
			msg, err := sub.NextMsg(5 * time.Second)
			if err != nil {
				t.Fatalf("reading %s control on %s: %v", key, topic, err)
			}
			var notice record.Notice
			if err := json.Unmarshal(msg.Data, &notice); err != nil {
				t.Fatal(err)
			}
			if notice.Reason == control.Reason {
				return got
			}
			got = append(got, notice)
		}
	}
	for _, tc := range []struct {
		name    string
		notice  record.Notice
		want    int
		suspend bool
	}{
		{"testing", record.Notice{Kind: "checks-red", Phase: phase.Testing}, 0, false},
		{"reviewing", record.Notice{Kind: "checks-red", Phase: phase.Reviewing}, 0, false},
		{"merging", record.Notice{Kind: "checks-red", Phase: phase.Merging}, 0, false},
		{"carried gate", record.Notice{Kind: "carried-gate-opened", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-9/spec"}, 0, false},
		{"silent worker", record.Notice{Kind: "worker-silent", Role: claim.RoleImplementer, Phase: phase.Implementing}, 0, false},
		{"suspended worker", record.Notice{Kind: "worker-silent", Role: claim.RoleImplementer, Phase: phase.Implementing}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			if tc.suspend {
				token := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
				if _, _, err := sup.Create(context.Background(), supervise.Claim{
					Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
					State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator,
				}, ""); err != nil {
					t.Fatal(err)
				}
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", tc.notice, time.Now()))
			if err := runner.notice(context.Background(), row, tc.notice); err != nil {
				t.Fatal(err)
			}
			finish(t, runner, row)
			control := record.Notice{Kind: "child-status", Reason: "subscription control"}
			if _, err := publisher.Publish(context.Background(), topic, "control", control, fmt.Sprintf("control-%s", tc.name)); err != nil {
				t.Fatal(err)
			}
			var delivered []record.Notice
			for {
				msg, err := sub.NextMsg(5 * time.Second)
				if err != nil {
					t.Fatalf("reading control on %s: %v", topic, err)
				}
				var notice record.Notice
				if err := json.Unmarshal(msg.Data, &notice); err != nil {
					t.Fatal(err)
				}
				if notice.Reason == control.Reason {
					break
				}
				delivered = append(delivered, notice)
			}
			if len(delivered) != tc.want || tc.want == 1 && delivered[0].Kind != tc.notice.Kind {
				t.Fatalf("delivered %+v, want %d notices of kind %s", delivered, tc.want, tc.notice.Kind)
			}
		})
	}
	for _, tc := range []struct {
		name string
		role claim.Role
		want phase.Phase
		kept bool
	}{
		{"phase worker failure", claim.RoleTester, phase.Held, true},
		{"finished worker failure", claim.RoleReviewer, phase.Testing, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			const issue = "LEGION-1"
			putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
				DefaultBranch: "main", Tree: issue, Project: "LEGION", Title: "root", Phase: phase.Testing,
				Generation: 1, Status: "testing", Rank: "U"})
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
				Repositories: testRepositories, Linger: time.Hour}, quietLogger())
			failure := intake.ClaimFailed{Issue: issue, Role: tc.role, Cause: supervise.CauseDied, Reason: "the process died",
				Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2}}
			result, err := intake.ApplyFact(ctx, pool, "supervise", "failed", failure, engine)
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply failure = %+v, %v", result.Refusal, err)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				got, err := records.Issue(ctx, tx, issue)
				if err != nil {
					return err
				}
				if got == nil || got.Phase != tc.want {
					return fmt.Errorf("issue after failure = %+v, want phase %s", got, tc.want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, issue, supervise.StateWorking)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
				notices: publisher, supervisor: sup, project: "legion", now: time.Now}
			deliverArchitectRows(t, runner, issue)
			got := readArchitect(t, tc.name)
			if tc.kept {
				if len(got) != 1 || got[0].Kind != "worker-died" {
					t.Fatalf("architect received %+v, want one worker-died and no held", got)
				}
			} else if len(got) != 0 {
				t.Fatalf("architect received %+v, want no finished-worker notice", got)
			}
		})
	}
	t.Run("early merge sends no notice", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		const issue = "LEGION-1"
		putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
			DefaultBranch: "main", Tree: issue, Project: "LEGION", Title: "root",
			Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"})
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue,
				Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-1", HeadSHA: "head",
				Failing: []string{}, CheckRuns: []record.AttemptRun{}})
		}); err != nil {
			t.Fatal(err)
		}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
			Repositories: testRepositories, Linger: time.Hour}, quietLogger())
		result, err := intake.ApplyFact(ctx, pool, "github", "merged", intake.PullRequestMerged{
			Repo: "acme/widgets", Number: 42, MergeSHA: "merge"}, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply merge = %+v, %v", result.Refusal, err)
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := records.PullRequest(ctx, tx, issue)
			if err != nil {
				return err
			}
			if pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge" {
				return fmt.Errorf("merge was not recorded: %+v", pr)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
			issue, string(record.OutboxKindNotice)).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 1 {
			t.Fatalf("got %d architect rows after the merge, want at most one to deliver", count)
		}
		if count == 1 {
			row := record.OutboxRow{Kind: record.OutboxKindNotice, Issue: issue}
			if err := pool.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = $2`,
				issue, string(record.OutboxKindNotice)).Scan(&row.ID, &row.Payload); err != nil {
				t.Fatal(err)
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			notice, ok := payload.(record.Notice)
			if !ok {
				t.Fatalf("notice payload has type %T", payload)
			}
			row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, issue, supervise.StateWorking)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
				notices: publisher, supervisor: sup, project: "legion", now: time.Now}
			if err := runner.notice(ctx, row, notice); err != nil {
				t.Fatal(err)
			}
			finish(t, runner, row)
		}
		control := record.Notice{Kind: "child-status", Reason: "merge control"}
		if _, err := publisher.Publish(ctx, topic, "control", control, "control-merge"); err != nil {
			t.Fatal(err)
		}
		msg, err := sub.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("reading merge control: %v", err)
		}
		var got record.Notice
		if err := json.Unmarshal(msg.Data, &got); err != nil || got.Reason != control.Reason {
			t.Fatalf("architect delivery before merge control = %+v, %v; want no notice", got, err)
		}
	})
	t.Run("escalation reaches only the controller", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		const issue = "LEGION-1"
		putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
			DefaultBranch: "main", Tree: issue, Project: "LEGION", Title: "root", Phase: phase.Held,
			Hold: &record.Hold{From: phase.Testing}, Generation: 1, Status: "testing", Rank: "U"})
		registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "test-session")
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
			Repositories: testRepositories, Linger: time.Hour}, quietLogger())
		result, err := intake.ApplyFact(ctx, pool, "architect", "escalate", intake.RetryOrEscalate{
			Issue: issue, Decision: intake.EscalateDecision, Reason: "the environment needs repair"}, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply escalation = %+v, %v", result.Refusal, err)
		}
		var row record.OutboxRow
		row.Kind, row.Issue = record.OutboxKindControllerNotice, issue
		if err := pool.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'held'`,
			issue, string(record.OutboxKindControllerNotice)).Scan(&row.ID, &row.Payload); err != nil {
			t.Fatalf("read the controller's held row: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		notice, ok := payload.(record.ControllerNotice)
		if !ok || notice.Reason != "escalated" {
			t.Fatalf("controller payload = %+v, want escalated held", payload)
		}
		row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, issue, supervise.StateWorking)
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
			notices: publisher, supervisor: sup, project: "legion", now: time.Now}
		if err := runner.controllerNotice(ctx, row, notice); err != nil {
			t.Fatal(err)
		}
		finish(t, runner, row)
		var architectRows int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'held'`,
			issue, string(record.OutboxKindNotice)).Scan(&architectRows); err != nil {
			t.Fatal(err)
		}
		if architectRows > 1 {
			t.Fatalf("got %d architect held rows, want at most one to deliver", architectRows)
		}
		if architectRows == 1 {
			architectRow := record.OutboxRow{Kind: record.OutboxKindNotice, Issue: issue}
			if err := pool.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'held'`,
				issue, string(record.OutboxKindNotice)).Scan(&architectRow.ID, &architectRow.Payload); err != nil {
				t.Fatal(err)
			}
			decoded, err := record.DecodeOutboxPayload(architectRow)
			if err != nil {
				t.Fatal(err)
			}
			architectNotice, ok := decoded.(record.Notice)
			if !ok {
				t.Fatalf("architect row decoded as %T", decoded)
			}
			architectRow.LeaseToken = leaseOutboxRow(t, pool, architectRow.ID)
			if err := runner.notice(ctx, architectRow, architectNotice); err != nil {
				t.Fatal(err)
			}
			finish(t, runner, architectRow)
		}
		msg, err := controllerSub.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("reading controller notice: %v", err)
		}
		var got record.Notice
		if err := json.Unmarshal(msg.Data, &got); err != nil || got.Kind != "held" || got.Reason != "escalated" {
			t.Fatalf("controller delivery = %+v, %v; want escalated held", got, err)
		}
		control := record.Notice{Kind: "child-status", Reason: "escalation control"}
		if _, err := publisher.Publish(ctx, topic, "control", control, "control-escalation"); err != nil {
			t.Fatal(err)
		}
		msg, err = sub.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("reading escalation control: %v", err)
		}
		if err := json.Unmarshal(msg.Data, &got); err != nil || got.Reason != control.Reason {
			t.Fatalf("architect delivery before control = %+v, %v; want no escalation notice", got, err)
		}
	})
	t.Run("accepting fact reaches the architect", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		const issue, head = "LEGION-1", "1111111111111111111111111111111111111111"
		putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
			DefaultBranch: "main", Tree: issue, Project: "LEGION", Title: "root",
			Phase: phase.Accepting, Generation: 1, Status: "needs_review", Rank: "U"})
		now := time.Now().UTC()
		roles := plan.BuiltinRoles()
		steps := []record.PlanStep{
			{Issue: issue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: roles["implementer"].Type},
			{Issue: issue, Generation: 1, Task: "a", Position: 2, Role: "acceptance", AgentKey: "owner", Type: roles["acceptance"].Type},
			{Issue: issue, Generation: 1, Task: "a", Position: 3, Role: "tester", Type: roles["tester"].Type},
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue,
				Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-1", Base: "main", HeadSHA: head,
				CheckedHead: head, MergeState: record.MergeStateClean, Failing: []string{}, Cancelled: []string{},
				CheckRuns: []record.AttemptRun{{Name: "lint", ID: 1, Head: head, Conclusion: record.RunSucceeded}}}); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue, Role: claim.RoleImplementer,
				Claim: mustClaimToken(t, issue, claim.RoleImplementer), Entry: 1}); err != nil {
				return err
			}
			version := record.PlanVersion{Issue: issue, Generation: 1, Version: 2, ArtifactID: "plan-artifact",
				Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue, claim.RoleArchitect), GivenAt: now}
			task := record.PlanTask{Issue: issue, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
			if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
				return err
			}
			return records.MoveTask(ctx, tx, issue, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
		}); err != nil {
			t.Fatal(err)
		}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
			Repositories: testRepositories, Linger: time.Hour, Clock: func() time.Time { return now }}, quietLogger())
		fact := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: head,
			Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
			HeadChecks: record.HeadChecksConcluded, Rules: &record.BaseRules{Required: []string{"ci"}, Strict: true}}
		for _, id := range []string{"first-read", "confirmed-read"} {
			result, err := intake.ApplyFact(ctx, pool, "github", id, fact, engine)
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply %s = %+v, %v", id, result.Refusal, err)
			}
			now = now.Add(time.Minute)
		}
		var row record.OutboxRow
		row.Kind, row.Issue = record.OutboxKindNotice, issue
		if err := pool.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'checks-red'`,
			issue, string(record.OutboxKindNotice)).Scan(&row.ID, &row.Payload); err != nil {
			t.Fatalf("read the acceptance notice: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		notice, ok := payload.(record.Notice)
		if !ok || notice.Phase != phase.Accepting {
			t.Fatalf("acceptance payload = %+v, want checks-red in accepting", payload)
		}
		row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, issue, supervise.StateWorking)
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
			notices: publisher, supervisor: sup, project: "legion", now: time.Now}
		if err := runner.notice(ctx, row, notice); err != nil {
			t.Fatal(err)
		}
		finish(t, runner, row)
		msg, err := sub.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("reading acceptance notice on %s: %v", topic, err)
		}
		var got record.Notice
		if err := json.Unmarshal(msg.Data, &got); err != nil || got.Kind != "checks-red" || got.Phase != phase.Accepting {
			t.Fatalf("acceptance delivery = %+v, %v; want checks-red in accepting", got, err)
		}
	})
	t.Run("carried gate of stopped tree", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, true)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", supervise.StateSuspended)
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}
		notice := record.Notice{Kind: "carried-gate-opened", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-9/spec", Reason: "the carried gate opened"}
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", notice, time.Now()))
		if err := runner.notice(context.Background(), row, notice); err != nil {
			t.Fatal(err)
		}
		finish(t, runner, row)
		if got := parkedDecisions(t, pool); len(got) != 1 || got[0].Ref != notice.Ref {
			t.Fatalf("parked decisions = %+v, want one of %s", got, notice.Ref)
		}
		control := record.Notice{Kind: "child-status", Reason: "stopped-tree control"}
		if _, err := publisher.Publish(context.Background(), topic, "control", control, "control-stopped-tree"); err != nil {
			t.Fatal(err)
		}
		msg, err := sub.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("reading stopped-tree control: %v", err)
		}
		var got record.Notice
		if err := json.Unmarshal(msg.Data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Reason != control.Reason {
			t.Fatalf("architect received %+v before control, want no carried-gate notice", got)
		}
	})
}
