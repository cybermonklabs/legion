package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestARunOutWorkerTellsItsArchitectAndAFailingRootArchitectTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	listener := newNoticeListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	cfg := workflowConfigOn(t, workflowNATS(t), runOutDispatch)
	cfg.EnvoyURL = server.URL
	cfg.LaunchFailureLimit = 1
	cfg.ControllerWakeInterval = time.Hour
	rt := fake.NewRuntime()
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = time.Hour
	var passes *owedPassTimer
	o.owedPasses = func(timer *owedPassTimer) { passes = timer }
	d := startDaemon(t, cfg, o)

	token, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	controllerTopic := notify.RoleTopicPrefix + string(claim.ControllerToken(token))
	named := func(published []listenerPublish, messages ...string) []listenerPublish {
		var matched []listenerPublish
		for _, p := range published {
			if slices.Contains(messages, p.Message) {
				matched = append(matched, p)
			}
		}
		return matched
	}
	architectTopic := func(issue string) string {
		t.Helper()
		architect, err := claim.NewToken(token, issue, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		return notify.RoleTopicPrefix + string(architect)
	}
	raw, err := pgxpool.New(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
	runningTree := func(issue string, authority treelifecycle.Authority) {
		t.Helper()
		if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{
				Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: issue, Project: cfg.Project, Title: "held", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U",
				LastDispatchSeq: 1,
			}, phase.Planning); err != nil {
				return err
			}
			taken, err := records.Slots(context.Background(), tx)
			if err != nil {
				return err
			}
			index := 0
			for _, slot := range taken {
				index = max(index, slot.Index+1)
			}
			if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: issue, Index: index, AdmittedAt: time.Now()}); err != nil {
				return err
			}
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			_, err = records.OpenTreeLifecycle(ctx, tx, token, issue, authority)
			return err
		}); err != nil {
			t.Fatalf("record the running tree %s: %v", issue, err)
		}
		hostWorkspace(t, cfg.StateDir, "acme/widgets", issue)
	}
	noticeRowsOf := func(issue string) int {
		t.Helper()
		var rows int
		if err := pool.QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind in ($2, $3)", issue,
			string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice)).Scan(&rows); err != nil {
			t.Fatalf("count the notice rows of %s: %v", issue, err)
		}
		return rows
	}

	held := cfg.Project + "-1"
	runningTree(held, treelifecycle.AuthorityWorkflow)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: held, Issue: held, Role: claim.RolePlanner, OldPrompt: "Plan it."}, true); status != http.StatusInternalServerError || !strings.Contains(string(body), "pane launch failed") {
		t.Fatalf("spawn the planner = %d %s, want its one launch refused", status, body)
	}
	testwait.Eventually(t, "every notice row of the failure finished and its architect told", func() bool {
		return noticeRowsOf(held) == 0 && len(listener.acceptedOn(architectTopic(held))) >= 1
	})
	onArchitect := listener.acceptedOn(architectTopic(held))
	if len(onArchitect) != 1 || onArchitect[0].Message != "worker-died on "+held {
		t.Fatalf("the architect's role topic took %+v, want the worker-died once and no held notice: a failed claim holds nothing", onArchitect)
	}
	heldNotices := []string{"held on " + held, "worker-died on " + held, "worker-restarts-stopped on " + held}
	if told, tried := named(listener.acceptedOn(controllerTopic), heldNotices...), named(listener.refusedOn(controllerTopic), heldNotices...); len(told) != 0 || len(tried) != 0 {
		t.Fatalf("the controller's role topic took %+v and refused %+v, want nothing of %s published to it: a failure its architect has not escalated is the architect's", told, tried, held)
	}
	var payload record.Notice
	if err := json.Unmarshal([]byte(onArchitect[0].Payload), &payload); err != nil {
		t.Fatalf("decode the architect's payload %q: %v", onArchitect[0].Payload, err)
	}
	limit := supervise.Limits{LaunchFailures: cfg.LaunchFailureLimit,
		PromptFailures: cfg.PromptFailureLimit, PromptRetires: cfg.PromptRetireLimit}
	want := record.Notice{Kind: "worker-died", Role: claim.RolePlanner, Phase: phase.Planning, Failure: &record.NoticeFailure{
		Cause:          string(supervise.CauseLaunchRefused),
		Detail:         "launch failures ran out: pane launch failed",
		LaunchFailures: record.FailureBudget{Count: limit.LaunchFailures, Limit: limit.LaunchFailures},
		Deaths:         record.FailureBudget{Limit: limit.LaunchFailures},
		PromptFailures: record.FailureBudget{Limit: limit.PromptFailures},
		PromptRetires:  record.FailureBudget{Limit: limit.PromptRetires},
		StartFailure:   "pane launch failed",
	}}
	if !reflect.DeepEqual(payload, want) {
		t.Fatalf("the architect's payload = %+v with failure %+v, want %+v with failure %+v",
			payload, payload.Failure, want, want.Failure)
	}

	var plannerState string
	var plannerExhausted bool
	if err := pool.QueryRow(context.Background(), "select state, exhausted_at is not null from claims where issue = $1 and role = $2",
		held, string(claim.RolePlanner)).Scan(&plannerState, &plannerExhausted); err != nil {
		t.Fatalf("read the planner's claim row: %v", err)
	}
	if plannerState != string(supervise.StateFailed) || !plannerExhausted {
		t.Fatalf("the planner's claim row = state %q, exhausted_at set %v; want state failed, the state a daemon of the previous release reads, with exhausted_at set",
			plannerState, plannerExhausted)
	}

	failing := cfg.Project + "-2"
	owedAndPaid := func() (owed, paid uint64) {
		passes.mu.Lock()
		defer passes.mu.Unlock()
		return passes.owed, passes.paid
	}
	_, paidBefore := owedAndPaid()
	settled(t, d, "answer every delivery rank read it asked for and pay every admission pass it owes", func(s api.State) bool {
		owed, paid := owedAndPaid()
		quiet := paid == paidBefore && owed <= paid && s.Admission.Rank != nil && s.Admission.Rank.Unread == nil
		paidBefore = paid
		return quiet
	})
	runningTree(failing, treelifecycle.AuthorityOperator)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: failing, Issue: failing, Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."}, true); status != http.StatusInternalServerError || !strings.Contains(string(body), "pane launch failed") {
		t.Fatalf("spawn the architect = %d %s, want its one launch refused", status, body)
	}
	var queued string
	if err := pool.QueryRow(t.Context(), "select payload::text from outbox where issue = $1 and kind = $2",
		failing, string(record.OutboxKindNotice)).Scan(&queued); err != nil {
		t.Fatalf("read the architect's failure notice after the refused launch committed: %v", err)
	}
	payload = record.Notice{}
	if err := json.Unmarshal([]byte(queued), &payload); err != nil {
		t.Fatalf("decode the queued notice %q: %v", queued, err)
	}
	if payload.Kind != "worker-died" || payload.Role != claim.RoleArchitect || payload.Failure == nil ||
		payload.Failure.LaunchFailures != (record.FailureBudget{Count: 1, Limit: 1}) || payload.Failure.StartFailure != "pane launch failed" {
		t.Fatalf("the queued notice = %+v with failure %+v, want the architect's worker-died with its one failed launch of a limit of 1", payload, payload.Failure)
	}
	var architectState string
	var architectExhausted bool
	if err := pool.QueryRow(context.Background(), "select state, exhausted_at is not null from claims where issue = $1 and role = $2",
		failing, string(claim.RoleArchitect)).Scan(&architectState, &architectExhausted); err != nil {
		t.Fatalf("read the architect's claim row: %v", err)
	}
	if supervise.IsGone(supervise.ClaimState(architectState)) || architectExhausted {
		t.Fatalf("the architect's claim row = state %q, exhausted_at set %v; want it still launching: an architect has no launch budget", architectState, architectExhausted)
	}
	died := "worker-died on " + failing
	if rows := noticeRowsOf(failing); rows != 2 {
		t.Fatalf("%s has %d notice rows while the controller is vacant, want one for each role", failing, rows)
	}
	if told := named(listener.acceptedOn(controllerTopic), died); len(told) != 0 {
		t.Fatalf("the vacant controller received %+v", told)
	}
	d.stop()
	rebindHeldPorts(t, &cfg)
	startDaemon(t, cfg, o)
	if got := controllerNoticesOf(t, pool, failing); got != 1 {
		t.Fatalf("the restarted daemon sees %d start-failure notices for the vacant controller, want one", got)
	}
	registerProjectControllerAs(t, cfg.PostgresDSN, token, "ses-controller")
	listener.holds(string(claim.ControllerToken(token)), "ses-controller")
	testwait.Eventually(t, "the controller's notice to reach its next holder", func() bool {
		return controllerNoticesOf(t, pool, failing) == 0 && len(named(listener.acceptedOn(controllerTopic), died)) >= 1
	})
	told := named(listener.acceptedOn(controllerTopic), died)
	if len(told) != 1 {
		t.Fatalf("the controller received %d start-failure notices, want one", len(told))
	}
	var controller record.ControllerNotice
	if err := json.Unmarshal([]byte(told[0].Payload), &controller); err != nil {
		t.Fatalf("decode the controller's payload %q: %v", told[0].Payload, err)
	}
	if controller.Kind != "worker-died" || controller.Role != claim.RoleArchitect || controller.Failure != nil {
		t.Fatalf("the controller received %+v, want an architect start alert without the issue's failure payload", controller)
	}
	for _, want := range []string{failing, "architect", "its last start failed", "pane launch failed", "tell the people of the issue", "`legion controller retry --claim "} {
		if !strings.Contains(controller.Reason, want) {
			t.Errorf("the controller's notice %q does not say %q", controller.Reason, want)
		}
	}
	testwait.Eventually(t, "the issue's notice to wait for its architect in the outbox or Envoy", func() bool {
		return noticeRowsOf(failing) == 1 || len(named(listener.acceptedOn(architectTopic(failing)), died)) == 1
	})
}

func runOutDispatch(t *testing.T, project string) string {
	t.Helper()
	held, failed := project+"-1", project+"-2"
	return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		issuePath, isIssue := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		issue, isWorkflow := strings.CutSuffix(issuePath, "/workflow")
		stepIssue, stepID, isStep := strings.Cut(issuePath, "/steps/")
		switch {
		case servedBootCall(t, w, r, project):
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(dispatchtest.Page(r.URL.Query(), []any{})); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		case r.Method == http.MethodGet && isIssue && isWorkflow && (issue == held || issue == failed):
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"issue": issue, "project": project, "revision": 1, "open": true, "labeled": false, "status": "in_progress",
				"admission": map[string]any{"eligible": false, "rank": "U", "blocked_by": []string{}},
			}); err != nil {
				t.Errorf("write Dispatch workflow for %s: %v", issue, err)
			}
		case r.Method == http.MethodGet && isIssue && (issuePath == held || issuePath == failed) && r.URL.RawQuery == "exclude=artifacts":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"key": issuePath, "project": project, "title": "held", "status": "in_progress", "rank": "U",
				"last_seq": 1, "resolved_repo": "acme/widgets", "claim": nil,
			}); err != nil {
				t.Errorf("write Dispatch issue %s: %v", issuePath, err)
			}
		case r.Method == http.MethodPut && isIssue && isStep && stepIssue == failed && stepID != "" && !strings.Contains(stepID, "/"):
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{"id": stepID}); err != nil {
				t.Errorf("write the step record reply for %s: %v", failed, err)
			}
		default:
			t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
		}
	})
}

type noticeListener struct {
	mu           sync.Mutex
	refuse       map[string]int
	holders      map[string]string
	refuseOnly   map[string]string
	lapse        map[string]lapsedHolder
	refuseUnheld bool
	accepted     []listenerPublish
	refused      []listenerPublish
}

type listenerPublish struct {
	Topic     string `json:"topic"`
	Message   string `json:"message"`
	Payload   string `json:"payload"`
	DedupeKey string `json:"dedupe_key"`
}

func newNoticeListener() *noticeListener {
	return &noticeListener{refuse: map[string]int{}, holders: map[string]string{}, refuseOnly: map[string]string{}, lapse: map[string]lapsedHolder{}}
}

func (l *noticeListener) holds(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = session
}

func (l *noticeListener) refuseUnheldRoles() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refuseUnheld = true
}

func (l *noticeListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
		holder, held := l.holders[role]
		if !held {
			writeUnclaimed(w, "role "+role+" is unclaimed")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": holder, "holder_state": notify.StateLive,
			"last_seen": time.Now().UnixMilli(), "capabilities": []string{}})
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		return
	}
	var request struct {
		listenerPublish
		Keep *bool `json:"keep"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	published := request.listenerPublish
	if lapsed, ok := l.lapse[published.Topic]; ok && lapsed.covers(published) {
		// The answer of a listener whose role holder stopped answering: it keeps the holder's claim
		// and calls the holder unresponsive. The body has the shape a real listener answered with
		// (internal/notify/testdata/publish/404-lapsed-unresponsive.json).
		l.refused = append(l.refused, published)
		role, seen := strings.TrimPrefix(published.Topic, notify.RoleTopicPrefix), time.Now().UnixMilli()
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":  fmt.Sprintf("role %s holder ses_lapsed lapsed; claim retained (last seen %d)", role, seen),
			"reason": "holder_lapsed", "holder": "ses_lapsed", "holder_epoch": seen * 1000, "holder_state": "unresponsive",
			"claim_revision": 1, "claimed_at": seen, "last_seen": seen, "claim_released": false,
		})
		return
	}
	if l.refuse[published.Topic] > 0 && l.refuseOnly[published.Topic] == published.Message {
		l.refuse[published.Topic]--
		l.refused = append(l.refused, published)
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "nats: no response from stream"})
		return
	}
	role, onRole := strings.CutPrefix(published.Topic, notify.RoleTopicPrefix)
	holder, held := l.holders[role]
	if onRole && !held && l.refuseUnheld && request.Keep != nil && !*request.Keep {
		l.refused = append(l.refused, published)
		writeUnclaimed(w, "no holder for role "+role)
		return
	}
	l.accepted = append(l.accepted, published)
	if onRole && held {
		_ = json.NewEncoder(w).Encode(map[string]string{"holder": holder, "holder_state": notify.StateLive})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{})
}

func writeUnclaimed(w http.ResponseWriter, message string) {
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message, "reason": roleholder.Unclaimed})
}

func (l *noticeListener) refuseFirstOf(topic, message string, n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refuse[topic], l.refuseOnly[topic] = n, message
}

// lapseHolderOf answers each publish of message on topic, from now on, as a listener answers a
// publish to a role whose holder has stopped answering: 404, the holder unresponsive, its claim
// kept. Each such publish is recorded as refused.
func (l *noticeListener) lapseHolderOf(topic, message string) {
	l.lapseHolderOfTask(topic, message, "")
}

// lapseHolderOfTask is lapseHolderOf for the task-finished notices of task alone, where task is not
// empty: the listener takes every other publish as before.
func (l *noticeListener) lapseHolderOfTask(topic, message, task string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lapse[topic] = lapsedHolder{message: message, task: task}
}

// lapsedHolder is the publish a listener answers as one to a role whose holder has stopped
// answering: each publish of message, or, where task is not empty, each such publish of an end of
// task.
type lapsedHolder struct{ message, task string }

func (h lapsedHolder) covers(published listenerPublish) bool {
	if published.Message != h.message {
		return false
	}
	if h.task == "" {
		return true
	}
	var notice taskFinishedPayload
	return json.Unmarshal([]byte(published.Payload), &notice) == nil && notice.End.Task == h.task
}

func (l *noticeListener) acceptedOn(topic string) []listenerPublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return onTopic(l.accepted, topic)
}

func (l *noticeListener) refusedOn(topic string) []listenerPublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return onTopic(l.refused, topic)
}

func onTopic(published []listenerPublish, topic string) []listenerPublish {
	var matched []listenerPublish
	for _, p := range published {
		if p.Topic == topic {
			matched = append(matched, p)
		}
	}
	return matched
}
