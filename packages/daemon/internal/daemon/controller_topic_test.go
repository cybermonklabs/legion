package daemon

import (
	"bytes"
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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

func TestARunOutHoldReachesTheArchitectAloneAndAControllerCopysRetriesNeverResendTheArchitects(t *testing.T) {
	t.Parallel()
	listener := newNoticeListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	var board runOutNoticeBoard
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		return runOutDispatch(t, project, &board)
	})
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
	alerts := &pubsubStandin{}
	o.noticeAlerts = alertRouteTo(t, &bytes.Buffer{}, alerts)
	var sup *supervisor
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	supervisionReady := make(chan struct{})
	o.supervising = func(s *supervisor, f func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		sup, apply = s, f
		close(supervisionReady)
	}
	d := startDaemon(t, cfg, o)
	<-supervisionReady

	token, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	controllerTopic := notify.RoleTopicPrefix + string(claim.ControllerToken(token))
	registerProjectControllerAs(t, cfg.PostgresDSN, token, "ses-controller")
	listener.holds(string(claim.ControllerToken(token)), "ses-controller")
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
	take := func(sent listenerPublish, role, session string) {
		t.Helper()
		id, createdAt, ok := record.ParseOutboxKey(sent.DedupeKey)
		if !ok || createdAt.IsZero() || sent.Topic != notify.RoleTopicPrefix+role {
			t.Fatalf("cannot take %+v as %s in %s", sent, role, session)
		}
		if wantAt := rowCreatedAt(t, pool, id); !createdAt.Equal(wantAt) {
			t.Fatalf("the publish on %s has key %q, want row %d's creation time %s", sent.Topic, sent.DedupeKey, id, wantAt)
		}
		report := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: role, Session: session,
			Key: sent.DedupeKey, At: time.Now().UTC(), Report: "run-out-take/" + sent.DedupeKey}
		result, err := apply(t.Context(), "envoy-report", report.Report, report)
		if err != nil || result.Refusal != nil || result.Unspent {
			t.Fatalf("take of %s by %s: %+v, %v", sent.DedupeKey, session, result, err)
		}
	}
	rowsOf := func(issue string) int {
		t.Helper()
		var rows int
		if err := pool.QueryRow(context.Background(), "select count(*) from outbox where issue = $1", issue).Scan(&rows); err != nil {
			t.Fatalf("count the outbox rows of %s: %v", issue, err)
		}
		return rows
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
	heldArchitect, err := claim.NewToken(token, held, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	const architectSession = "ses-run-out-architect"
	if _, created, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: heldArchitect, Project: token, Tree: held, Issue: held,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle, Session: architectSession}, ""); err != nil || !created {
		t.Fatalf("supply a new working architect of %s: created %t, error %v", held, created, err)
	}
	listener.holds(string(heldArchitect), architectSession)
	heldAlertRequests, heldAlerts := alerts.state()
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: held, Issue: held, Role: claim.RolePlanner, Prompt: "Plan it."}, true); status != http.StatusInternalServerError || !strings.Contains(string(body), "pane launch failed") {
		t.Fatalf("spawn the planner = %d %s, want its one launch refused", status, body)
	}
	testwait.Eventually(t, "Envoy to store the failure's notice for the working architect", func() bool {
		return len(listener.acceptedOn(architectTopic(held))) >= 1 || len(board.postsOn(held)) != 0
	})
	onArchitect := listener.acceptedOn(architectTopic(held))
	if len(onArchitect) != 1 || onArchitect[0].Message != "worker-died on "+held {
		t.Fatalf("the architect's role topic took %+v, want the worker-died once and no held notice: a failed claim holds nothing", onArchitect)
	}
	for _, sent := range onArchitect {
		take(sent, string(heldArchitect), architectSession)
	}
	testwait.Eventually(t, "the failure's notice rows to finish after the take", func() bool {
		return noticeRowsOf(held) == 0
	})
	if told := listener.acceptedOn(architectTopic(held)); len(told) != 1 {
		t.Fatalf("the architect's role topic took %+v once every notice row of the failure finished, want the worker-died alone: a failed claim holds nothing", told)
	}
	if len(board.postsOn(held)) != 0 {
		t.Fatal("the live architect's notice also went to the issue")
	}
	if requests, sent := alerts.state(); requests != heldAlertRequests || len(sent) != len(heldAlerts) {
		t.Fatalf("the live architect's notice sent %d operator alert requests and %d accepted alerts, want neither",
			requests-heldAlertRequests, len(sent)-len(heldAlerts))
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

	failed := cfg.Project + "-2"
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
	runningTree(failed, treelifecycle.AuthorityOperator)
	died := "worker-died on " + failed
	alertRequestsBefore, alertsBefore := alerts.state()
	listener.refuseFirstOf(controllerTopic, died, 2)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: failed, Issue: failed, Role: claim.RoleArchitect, Prompt: "Reply ready and wait."}, true); status != http.StatusInternalServerError || !strings.Contains(string(body), "pane launch failed") {
		t.Fatalf("spawn the architect = %d %s, want its one launch refused", status, body)
	}
	testwait.Eventually(t, "Envoy to store the explicit controller report", func() bool {
		return len(named(listener.acceptedOn(controllerTopic), died)) == 1
	})
	refused, taken := named(listener.refusedOn(controllerTopic), died), named(listener.acceptedOn(controllerTopic), died)[0]
	take(taken, string(claim.ControllerToken(token)), "ses-controller")
	testwait.Eventually(t, "the controller's report and failed architect's fallback to finish", func() bool {
		return rowsOf(failed) == 0
	})
	if onArchitect := listener.acceptedOn(architectTopic(failed)); len(onArchitect) != 0 {
		t.Fatalf("the failed architect received %+v, want no publish to its role", onArchitect)
	}
	posts := board.postsOn(failed)
	if len(posts) != 1 || !strings.Contains(posts[0].body, "worker-died") || !strings.Contains(posts[0].body, "launch failures ran out") {
		t.Fatalf("Dispatch posts on %s = %+v, want the failed architect's original notice once", failed, posts)
	}
	controllerID, _ := record.NoticeRowOfKey(taken.DedupeKey)
	var fallbackID int64
	if _, err := fmt.Sscanf(posts[0].key, "legion-"+cfg.Project+"-outbox-%d", &fallbackID); err != nil || fallbackID <= 0 ||
		fallbackID == controllerID || !strings.Contains(posts[0].body, record.MessageMarker(fallbackID)) {
		t.Fatalf("the failed architect's fallback %+v does not identify its own original row", posts[0])
	}
	if requests, sent := alerts.state(); requests != alertRequestsBefore || len(sent) != len(alertsBefore) {
		t.Fatalf("the failed architect's fallback sent %d operator alert requests and %d accepted alerts, want neither",
			requests-alertRequestsBefore, len(sent)-len(alertsBefore))
	}
	if len(named(listener.acceptedOn(controllerTopic), died)) != 1 {
		t.Fatal("the controller's retries generated another controller copy")
	}
	if len(refused) != 2 {
		t.Fatalf("the controller's topic refused %d publishes, want the 2 it was set to refuse", len(refused))
	}
	for _, try := range refused {
		if try.DedupeKey != taken.DedupeKey {
			t.Fatalf("a refused try carried key %q and the taken one %q, want one key across the row's tries", try.DedupeKey, taken.DedupeKey)
		}
	}
	if taken.Message != "worker-died on "+failed {
		t.Fatalf("the controller took %+v, want worker-died on %s", taken, failed)
	}
	payload = record.Notice{}
	if err := json.Unmarshal([]byte(taken.Payload), &payload); err != nil {
		t.Fatalf("decode the controller's payload %q: %v", taken.Payload, err)
	}
	wantController := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Planning, Failure: want.Failure}
	if !reflect.DeepEqual(payload, wantController) {
		t.Fatalf("the controller's payload = %+v with failure %+v, want %+v with failure %+v",
			payload, payload.Failure, wantController, wantController.Failure)
	}
}

type runOutNoticePost struct{ issue, body, key string }

type runOutNoticeBoard struct {
	mu    sync.Mutex
	posts []runOutNoticePost
}

func (b *runOutNoticeBoard) postsOn(issue string) []runOutNoticePost {
	b.mu.Lock()
	defer b.mu.Unlock()
	var posts []runOutNoticePost
	for _, p := range b.posts {
		if p.issue == issue {
			posts = append(posts, p)
		}
	}
	return posts
}

func runOutDispatch(t *testing.T, project string, board *runOutNoticeBoard) string {
	t.Helper()
	failed := project + "-2"
	held := project + "-1"
	firstIssue, secondIssue := "/api/v1/issues/"+held, "/api/v1/issues/"+failed
	return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case servedBootCall(t, w, r, project):
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]any{}); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+failed && r.URL.RawQuery == "exclude=artifacts":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"key": failed, "project": project, "title": "held", "status": "in_progress", "rank": "U",
				"last_seq": 1, "resolved_repo": "acme/widgets", "claim": nil,
			}); err != nil {
				t.Errorf("write Dispatch issue %s: %v", failed, err)
			}
		case r.Method == http.MethodGet && (r.URL.Path == firstIssue+"/events" || r.URL.Path == secondIssue+"/events"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		case r.Method == http.MethodPost && (r.URL.Path == firstIssue+"/messages" || r.URL.Path == secondIssue+"/messages"):
			var body struct {
				Body string `json:"body"`
			}
			key := r.Header.Get(dispatch.IdempotencyKeyHeader)
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Body == "" || key == "" {
				t.Errorf("invalid fallback post: %q, key %q: %v", body.Body, key, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			board.mu.Lock()
			issue := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/issues/"), "/messages")
			board.posts = append(board.posts, runOutNoticePost{issue, body.Body, key})
			board.mu.Unlock()
			w.Header().Set(dispatch.IdempotencyKeyHeader, key)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/projects/"+project+"/legion-outages":
			key := r.Header.Get(dispatch.IdempotencyKeyHeader)
			if key == "" {
				t.Errorf("the outage write has no idempotency key")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set(dispatch.IdempotencyKeyHeader, key)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"issue": project + "-3"})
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
	return &noticeListener{refuse: map[string]int{}, holders: map[string]string{}, refuseOnly: map[string]string{}}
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
