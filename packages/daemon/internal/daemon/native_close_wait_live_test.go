//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed driver owns the provider, daemons, and bus.
func TestComposedNativeCloseWaitHeadChange(t *testing.T) {
	const task = "build"
	ctx := t.Context()
	var pullLookups atomic.Int64
	f := newComposedOutsideWithGitHub(t, "native-close-wait", func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"+composedSourceRepo+"/pulls/") {
			pullLookups.Add(1)
		}
		return false
	})
	issue := f.issue(f.home, "The current implementation has an open pull request", "backlog", "")
	conn, err := pgx.Connect(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	f.gitHome.Identify(81)
	if _, err := conn.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		values ($1, $2, $3) on conflict (project, repo) do update set repository_id = excluded.repository_id`,
		f.home.cfg.Project, composedSourceRepo, 81); err != nil {
		t.Fatalf("register the GitHub fixture's immutable repository ID: %v", err)
	}
	var watched bool
	if err := conn.QueryRow(ctx, `select exists (select from workflow_task_readiness_repositories where repo = $1)
		or exists (select from merge_window_repositories where repo = $1)`, composedSourceRepo).Scan(&watched); err != nil || watched {
		t.Fatalf("the repository must be unwatched, got watched=%t (%v)", watched, err)
	}
	listener := startStatesListener(t, f.board.natsURL, t.TempDir())
	pull := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	testwait.Eventually(t, "Dispatch to store the attributed open pull request", func() bool {
		var held bool
		if err := conn.QueryRow(ctx, `select exists (select from pull_request_heads
			where repo = $1 and number = $2 and issue_key = $3 and head_sha = $4 and state = 'open' and attribution_complete
				and pull_repository_id > 0 and pull_request_id > 0)`, composedSourceRepo, pull.number, issue.Key, pull.head).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	})
	definition := composedOutsideTask(task)
	definition["merges"], definition["repository"], definition["pull_request"] = true, composedSourceRepo, pull.number
	f.ownerPlan("selected-plan", issue.Key, f.document(issue.Key, task), 1, definition)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	worker := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(worker, issue.Key, f.workflow("started", issue.Key).slot(t, task))
	receipt := f.report(worker, report.Facts{Summary: "The original implementation is ready", Body: `{}`, Commit: pull.head, PullRequest: pull.result()})
	f.completed("accepted-report", issue.Key, worker, receipt)

	readWorkflow := func(label string) dispatch.WorkflowSnapshot {
		t.Helper()
		var snapshot dispatch.WorkflowSnapshot
		raw := f.call(label, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
		if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Issue != issue.Key || !snapshot.Open {
			t.Fatalf("workflow of the open issue %s = %s (%v)", issue.Key, raw, err)
		}
		return snapshot
	}
	initial := readWorkflow("initial-dispatch-hold")
	if initial.CloseWait == nil || len(initial.CloseWait.InFlight) != 1 {
		t.Fatalf("Dispatch closeWait = %+v, want its accepted result %s at %s", initial.CloseWait, receipt.ID, pull.head)
	}
	want := initial.CloseWait.InFlight[0]
	if want.Task != task || want.Head != pull.head || want.Since.IsZero() {
		t.Fatalf("Dispatch close wait = %+v, want task %s at head %s with a recorded timestamp", want, task, pull.head)
	}
	readDaemon := func(path string, answer any) bool {
		t.Helper()
		status, raw := f.home.d.request(http.MethodGet, path, nil, true)
		if status == http.StatusServiceUnavailable && strings.Contains(string(raw), "state changed while reading") {
			return false
		}
		if err := json.Unmarshal(raw, answer); err != nil || status != http.StatusOK {
			t.Fatalf("GET %s = %d %s (%v)", path, status, raw, err)
		}
		return true
	}
	recordPath := "/legion/v1/issues/" + issue.Key + "/record"
	matches := func(issue api.Issue) bool {
		if issue.CloseWait == nil || len(issue.CloseWait.InFlight) != 1 {
			return false
		}
		hold := issue.CloseWait.InFlight[0]
		return hold.Task == want.Task && hold.Head == want.Head && hold.Since.Equal(want.Since)
	}
	testwait.Eventually(t, "both mounted daemon routes to show Dispatch's original hold", func() bool {
		var state api.State
		var entry api.Issue
		return readDaemon("/legion/v1/state", &state) && readDaemon(recordPath, &entry) && matches(state.Issues[issue.Key]) && matches(entry)
	})
	beforeControl := pullLookups.Load()
	if status, _ := dispatchAnswerWith(t, f.home.github, http.MethodGet, pull.path(), nil, func(*http.Request) {}); status != http.StatusOK || pullLookups.Load() <= beforeControl {
		t.Fatalf("the provider counter did not see GET %s, status %d", pull.path(), status)
	}
	previousLookups := pullLookups.Load()
	moved := f.gitHome.Commit(t, pull.branch, map[string]string{"close-wait.txt": "A new head\n"}, "Move the original pull request's head")
	object := maps.Clone(pull.object)
	head, ok := object["head"].(map[string]any)
	if !ok || head["sha"] != pull.head || moved == pull.head {
		t.Fatalf("the provider fixture did not move the original head %s: %+v -> %s", pull.head, object["head"], moved)
	}
	movedHead := maps.Clone(head)
	movedHead["sha"] = moved
	object["head"], object["updated_at"] = movedHead, time.Now().UTC().Format(time.RFC3339Nano)
	f.deliveryObservation(listener, "synchronize", pull, object)

	var wakeID int64
	testwait.Eventually(t, "the Dispatch head writer to store and wake the exact changed hold", func() bool {
		var wake report.TaskGitHubReadinessWake
		err := conn.QueryRow(ctx, `select e.id, e.payload from events e join pull_request_heads h
			on h.issue_key = e.issue_key and h.repo = $1 and h.number = $2 and h.head_sha = $3 and h.state = 'open'
			where e.issue_key = $4 and e.type = $5 and e.payload->>'head' = $3 order by e.id desc limit 1`,
			composedSourceRepo, pull.number, moved, issue.Key, report.TaskGitHubReadinessChangedEvent).Scan(&wakeID, &wake)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil || wake != (report.TaskGitHubReadinessWake{Repository: composedSourceRepo, Number: pull.number, Head: moved}) || wakeID <= 0 {
			t.Fatalf("stored wake %d = %+v (%v)", wakeID, wake, err)
		}
		return true
	})
	js, err := jetstream.New(testnats.Connect(t, f.board.natsURL))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	var notice *jetstream.RawStreamMsg
	subject := "notifications.dispatch.issue." + issue.Key + "." + report.TaskGitHubReadinessChangedEvent
	testwait.Eventually(t, "the Dispatch outbox to publish the head change", func() bool {
		msg, err := stream.GetLastMsgForSubject(ctx, subject)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.EventID != fmt.Sprintf("dispatch-%d", wakeID) {
			return false
		}
		notice = msg
		return true
	})
	dispatchHandled(t, js, f.home.cfg.Project, notice.Sequence)
	if snapshot := readWorkflow("moved-dispatch-head"); snapshot.CloseWait != nil && len(snapshot.CloseWait.InFlight) != 0 {
		t.Fatalf("Dispatch still served the old hold after event %d: %+v", wakeID, snapshot.CloseWait)
	}
	testwait.Eventually(t, "both mounted daemon routes to clear the original hold", func() bool {
		var state api.State
		var entry api.Issue
		if !readDaemon("/legion/v1/state", &state) || !readDaemon(recordPath, &entry) {
			return false
		}
		cleared := func(view api.Issue) bool {
			return view.Key == issue.Key && (view.CloseWait == nil || len(view.CloseWait.InFlight) == 0)
		}
		return cleared(state.Issues[issue.Key]) && cleared(entry)
	})
	if after := pullLookups.Load(); after != previousLookups {
		t.Errorf("moving, reconciling, and reading the hold made %d additional GitHub pull request reads", after-previousLookups)
	}
	t.Logf("Dispatch event %d moved %s#%d to %s, and both daemon reads cleared the hold for %s", wakeID, composedSourceRepo, pull.number, moved, pull.head)
}
