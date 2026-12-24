package daemon

import (
	"context"
	"encoding/json"
	"errors"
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

func TestARunOutFailureAndARootArchitectFailureReachOnlyTheArchitect(t *testing.T) {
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
	builtRuntime := &built{}
	o := fakeRuntime(rt, builtRuntime)
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = time.Hour
	o.entrySweep = time.Hour
	booted := make(chan *supervisor, 1)
	o.bootSupervisor = func(s *supervisor) { booted <- s }
	var passes *owedPassTimer
	o.owedPasses = func(timer *owedPassTimer) { passes = timer }
	d := startDaemon(t, cfg, o)
	sup := testwait.Receive(t, "the daemon's supervisor to boot", booted)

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
	runningTree := func(issue string) {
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
			_, err = records.OpenTreeLifecycle(ctx, tx, token, issue, treelifecycle.AuthorityWorkflow)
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
	runningTree(held)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: held, Issue: held, Role: claim.RolePlanner, Prompt: "Plan it."}, true); status != http.StatusInternalServerError || !strings.Contains(string(body), "pane launch failed") {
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
	runningTree(failed)
	listener.refuseUnheldRoles()
	died := "worker-died on " + failed
	architectToken, err := claim.NewToken(token, failed, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: architectToken, Project: token, Tree: failed, Issue: failed, Role: claim.RoleArchitect,
		State: supervise.StateQueued,
	}, "Reply ready and wait.")
	if err != nil {
		t.Fatalf("create the root architect: %v", err)
	}
	if err := machine.Handle(t.Context(), supervise.RequestSpawn{Claim: architectToken}); err == nil || !strings.Contains(err.Error(), "pane launch failed") {
		t.Fatalf("launch the root architect = %v, want its one launch refused", err)
	}
	failedClaim := machine.Claim()
	if failedClaim.State != supervise.StateFailed || failedClaim.FailureCause != supervise.CauseLaunchRefused {
		t.Fatalf("the root architect stands at %s with cause %s, want a terminal launch refusal", failedClaim.State, failedClaim.FailureCause)
	}
	failedLaunch := failedClaim.Generation
	deathRow := func() (lastError string, present bool) {
		t.Helper()
		err := pool.QueryRow(t.Context(), `select last_error from outbox
			where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'
			and payload->>'role' = 'architect'`, failed).Scan(&lastError)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false
		}
		if err != nil {
			t.Fatalf("read the architect's death row: %v", err)
		}
		return lastError, true
	}
	testwait.WithinPolling(t, 30*time.Second, 25*time.Millisecond, "the death notice to wait for the unregistered architect", func() bool {
		lastError, present := deathRow()
		return present && strings.Contains(lastError, "waits for its architect's recovery")
	})
	architect := architectTopic(failed)
	if told, tried := named(listener.acceptedOn(architect), died), named(listener.refusedOn(architect), died); len(told)+len(tried) != 0 {
		t.Fatalf("the death notice was accepted %+v and refused %+v before recovery; want no publish attempt", told, tried)
	}
	listener.refuseFirstOf(architect, died, 2)

	if d.claim(architectToken).State == string(supervise.StateFailed) {
		status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/retry", nil, true)
		if status/100 != 2 && d.claim(architectToken).Generation <= failedLaunch {
			t.Fatalf("retry the failed architect = %d %s, want a new launch", status, body)
		}
	}
	testwait.WithinPolling(t, 30*time.Second, 25*time.Millisecond, "the architect to start on a new launch", func() bool {
		return lastLaunch(t, rt, architectToken).Generation > failedLaunch
	})
	relaunch := lastLaunch(t, rt, architectToken)
	builtRuntime.mu.Lock()
	workerAddress := builtRuntime.address
	builtRuntime.mu.Unlock()
	dialShim(t, workerAddress, relaunch.BootToken)
	session, secret := registerLaunch(t, d, relaunch)
	listener.holds(string(architectToken), session)
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: architectToken, SessionID: session, Secret: secret, Generation: relaunch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready recovered architect = %d %s, want 204", status, body)
	}
	testwait.WithinPolling(t, 30*time.Second, 25*time.Millisecond, "the recovered architect to take its failure and finish the death row", func() bool {
		_, present := deathRow()
		return !present && len(named(listener.acceptedOn(architect), died)) == 1
	})
	attempts := append(named(listener.refusedOn(controllerTopic), died), named(listener.acceptedOn(controllerTopic), died)...)
	if len(attempts) != 0 {
		t.Fatalf("the controller received attempts for %s: %+v", died, attempts)
	}
	taken := named(listener.acceptedOn(architect), died)[0]
	if taken.DedupeKey == "" {
		t.Fatal("the accepted death notice carried no deduplication key")
	}
	refused := named(listener.refusedOn(architect), died)
	listener.mu.Lock()
	unusedRefusals := listener.refuse[architect]
	listener.mu.Unlock()
	if unusedRefusals != 0 || len(refused) < 2 {
		t.Fatalf("the architect's topic refused %d publishes with %d scripted refusals unused; want both scripted refusals exercised", len(refused), unusedRefusals)
	}
	for _, try := range refused {
		if try.DedupeKey != taken.DedupeKey {
			t.Fatalf("a refused try carried key %q and the taken one %q, want one key across the row's tries", try.DedupeKey, taken.DedupeKey)
		}
	}
	payload = record.Notice{}
	if err := json.Unmarshal([]byte(taken.Payload), &payload); err != nil {
		t.Fatalf("decode the root architect's payload %q: %v", taken.Payload, err)
	}
	wantDeath := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Planning, Failure: want.Failure}
	if !reflect.DeepEqual(payload, wantDeath) {
		t.Fatalf("the root architect's payload = %+v with failure %+v, want %+v with failure %+v",
			payload, payload.Failure, wantDeath, wantDeath.Failure)
	}
}

func runOutDispatch(t *testing.T, project string) string {
	t.Helper()
	failed := project + "-2"
	return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case servedBootCall(t, w, r, project):
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]any{}); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues/"+failed+"/events":
			if err := json.NewEncoder(w).Encode([]any{}); err != nil {
				t.Errorf("write Dispatch events for %s: %v", failed, err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+failed:
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"key": failed, "project": project, "title": "held", "status": "in_progress", "rank": "U",
				"last_seq": 1, "resolved_repo": "acme/widgets", "claim": nil,
			}); err != nil {
				t.Errorf("write Dispatch issue %s: %v", failed, err)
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
