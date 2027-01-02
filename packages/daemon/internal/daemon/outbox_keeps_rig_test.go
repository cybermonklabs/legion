package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// keepsHead is the default branch head that the GitHub stand-in answers.
const keepsHead = "c0ffee0123456789abcdef0123456789abcdef02"

// keepsRig is one daemon against a real Dispatch and a real PostgreSQL with the fake runtime. An
// Envoy stand-in records each message that the daemon sends, and a GitHub stand-in records each
// request with the sender that sent it: the daemon process reaches GitHub only through the
// address of o.githubAPI, Dispatch through its own, and each agent through one of its own.
type keepsRig struct {
	t      *testing.T
	cfg    config.Config
	o      overrides
	board  *scratchDispatch
	client *dispatch.HTTPClient
	rt     *fake.Runtime
	built  *built
	d      *daemon
	sent   *keepsSends
	github *keepsGitHub
	listen *noticeListener
	pool   *pgxpool.Pool
}

func newKeepsRig(t *testing.T, project string) *keepsRig {
	t.Helper()
	natsURL := testnats.URL(t)
	github := newKeepsGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github.address(t, "dispatch")})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 2
	cfg.Gates.Design = config.DesignGateOff.Steps()
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &keepsRig{t: t, cfg: cfg, board: board, sent: &keepsSends{}, github: github, listen: newNoticeListener()}
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send" {
			var message listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.sent.add(message)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		r.listen.ServeHTTP(w, req)
	}))
	t.Cleanup(envoy.Close)
	r.cfg.EnvoyURL = envoy.URL
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": project}, nil)
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+cfg.Project, map[string]string{"default_repository": liveRepo}, nil)
	r.client = typedPlanDispatchClient(t, r.cfg)
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	r.built = &built{}
	r.o = fakeRuntime(r.rt, r.built)
	r.o.githubAPI, r.o.workflowTokens = github.address(t, "daemon"), &workflowTokenRecorder{}
	r.o.outboxSweep = 100 * time.Millisecond
	return r
}

func (r *keepsRig) boot() {
	r.t.Helper()
	r.d = startDaemon(r.t, r.cfg, r.o)
}

// restart stops the daemon, runs between before it boots again, and boots it on the same
// database, Dispatch and runtime.
func (r *keepsRig) restart(between func()) {
	r.t.Helper()
	r.d.stop()
	if between != nil {
		between()
	}
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
}

// sql runs one statement on the daemon's database over a pool of the test's own, which also
// works while the daemon is down.
func (r *keepsRig) sql(query string, into []any, args ...any) {
	r.t.Helper()
	ctx := context.Background()
	if r.pool == nil {
		pool, err := pgxpool.New(ctx, r.cfg.PostgresDSN)
		if err != nil {
			r.t.Fatalf("connect to the daemon's database: %v", err)
		}
		r.t.Cleanup(pool.Close)
		r.pool = pool
	}
	if into == nil {
		if _, err := r.pool.Exec(ctx, query, args...); err != nil {
			r.t.Fatalf("%s: %v", query, err)
		}
		return
	}
	if err := r.pool.QueryRow(ctx, query, args...).Scan(into...); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
}

func (r *keepsRig) issue(title string) string {
	r.t.Helper()
	return createBlockersIssue(r.t, r.board.base, r.cfg.Project, title, "", nil)
}

func (r *keepsRig) status(key, status string) {
	r.t.Helper()
	setDispatchStatus(r.t, r.board.base, key, status)
}

func (r *keepsRig) plan(issue string, tasks ...dispatch.WorkflowTask) {
	r.t.Helper()
	if _, err := r.client.PutTaskPlan(r.t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		r.t.Fatalf("select the plan of %s: %v", issue, err)
	}
}

// keepsAgent is an agent that the daemon launched: its claim, its session and its launch.
type keepsAgent struct {
	r          *keepsRig
	token      claim.Token
	session    string
	generation uint64
	launch     store.SavedTaskLaunch
}

func (r *keepsRig) answerArchitect(issue string) *keepsAgent {
	r.t.Helper()
	call := testwait.Until(r.t, "the architect spawn of "+issue, func() (fake.Call, bool) {
		for _, call := range r.rt.CallsOf("Spawn") {
			if call.Spec.Issue == issue && call.Spec.Role == claim.RoleArchitect {
				return call, true
			}
		}
		return fake.Call{}, false
	})
	a := r.attach(call.Spec.Claim)
	a.turn(false)
	return a
}

func (r *keepsRig) attach(token claim.Token) *keepsAgent {
	r.t.Helper()
	launch := lastLaunch(r.t, r.rt, token)
	session := "ses_" + string(token)
	r.d.answers(token, launch.Generation, session)
	a := &keepsAgent{r: r, token: token, session: session, generation: launch.Generation}
	a.turn(true)
	return a
}

// turn says for the agent's launcher that the agent started or ended a turn.
func (a *keepsAgent) turn(starts bool) {
	a.r.t.Helper()
	taskTurn(a.r.d, store.SavedTaskLaunch{Claim: a.token, ProcessGeneration: a.generation}, starts)
}

func (r *keepsRig) taskLaunch(issue, id string) store.SavedTaskLaunch {
	r.t.Helper()
	var saved store.SavedTaskLaunch
	testwait.Eventually(r.t, "the daemon to launch task "+id+" of "+issue, func() bool {
		slot := typedPlanSlot(r.t, readTypedPlan(r.t, r.client, issue), id)
		if slot.Attempt == "" {
			return false
		}
		launch, found, err := r.built.store.LatestTaskLaunch(r.t.Context(), issue, slot.Key, slot.Attempt)
		if err != nil {
			r.t.Fatal(err)
		}
		saved = launch
		return found && launch.ProcessGeneration != 0
	})
	return saved
}

// startTask answers the launch of a task of the issue as its agent and starts its first turn.
func (r *keepsRig) startTask(issue, id string) *keepsAgent {
	r.t.Helper()
	saved := r.taskLaunch(issue, id)
	testwait.Eventually(r.t, "the spawn of task "+id+" of "+issue, func() bool {
		return slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == saved.Claim })
	})
	a := r.attach(saved.Claim)
	r.claimIn(saved.Claim, supervise.StateWorking, "task "+id+" of "+issue+" working")
	saved.Session = a.session
	a.launch = saved
	return a
}

// reconnect has the launcher of the agent, which kept running, reach the restarted daemon again.
func (a *keepsAgent) reconnect() {
	a.r.t.Helper()
	a.r.d.tells(a.token, supervise.StreamHello{Claim: a.token, Generation: a.generation})
}

func (r *keepsRig) claimIn(token claim.Token, state supervise.ClaimState, what string) {
	r.t.Helper()
	testwait.Eventually(r.t, what, func() bool {
		c, found, err := r.built.store.ReadClaim(r.t.Context(), token)
		if err != nil {
			r.t.Fatal(err)
		}
		return found && c.State == state
	})
}

// declareWait has the agent declare a wait of its own task at Dispatch and returns its id.
func (a *keepsAgent) declareWait(waitingOn string, wakeAt time.Time) string {
	a.r.t.Helper()
	wait := declareTaskWait(a.r.t, a.r.client, a.launch, waitingOn, wakeAt)
	if wait.Attempt != a.launch.Attempt || wait.Launch != a.launch.Launch || !wait.WakeAt.Equal(wakeAt) {
		a.r.t.Fatalf("Dispatch declared %+v for %s, want attempt %s launch %d at %s", wait, a.token, a.launch.Attempt, a.launch.Launch, wakeAt)
	}
	return wait.ID
}

type keepsSend struct {
	request listenerwire.SendRequest
	at      time.Time
}

type keepsSends struct {
	mu   sync.Mutex
	sent []keepsSend
}

func (s *keepsSends) add(message listenerwire.SendRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, keepsSend{request: message, at: time.Now()})
}

func (s *keepsSends) naming(text string) []keepsSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []keepsSend
	for _, sent := range s.sent {
		if strings.Contains(sent.request.Message, text) {
			found = append(found, sent)
		}
	}
	return found
}

// keepsRequest is one request that reached the GitHub stand-in: who sent it, as the address it
// came to says, and what it asked.
type keepsRequest struct {
	sender, method, path, token string
}

func (q keepsRequest) write() bool { return q.method != http.MethodGet && q.method != http.MethodHead }

func (q keepsRequest) String() string {
	return q.sender + ": " + q.method + " " + q.path + " (" + q.token + ")"
}

// keepsGitHub is one GitHub with an address for each sender. Every request is recorded with the
// sender of the address that took it, whatever credential it carries.
type keepsGitHub struct {
	mu       sync.Mutex
	requests []keepsRequest
	reviews  map[string][]map[string]any
	extra    func(w http.ResponseWriter, r *http.Request, sender, owner, name, tail string) bool
}

func newKeepsGitHub(t *testing.T) *keepsGitHub {
	t.Helper()
	return &keepsGitHub{reviews: map[string][]map[string]any{}}
}

func (g *keepsGitHub) address(t *testing.T, sender string) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.requests = append(g.requests, keepsRequest{sender: sender, method: r.Method, path: r.URL.Path,
				token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
		},
		Handle: func(w http.ResponseWriter, r *http.Request) { g.serve(t, sender, w, r) },
	})
}

func (g *keepsGitHub) sentBy(sender string) []keepsRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	var found []keepsRequest
	for _, request := range g.requests {
		if request.sender == sender {
			found = append(found, request)
		}
	}
	return found
}

func (g *keepsGitHub) serve(t *testing.T, sender string, w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/app/installations/1":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": keepsReads})
		return
	case "/app":
		_, _ = io.WriteString(w, `{"id":1,"slug":"outbox-keeps-app"}`)
		return
	case "/app/hook/deliveries":
		_, _ = io.WriteString(w, `[]`)
		return
	case "/app/installations":
		_, _ = io.WriteString(w, `[{"id":1,"account":{"login":"acme"}}]`)
		return
	case "/installation/repositories":
		_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"full_name":"`+liveRepo+`"}]}`)
		return
	case "/app/installations/1/access_tokens":
		w.WriteHeader(http.StatusCreated)
		mintedToken(w, "outbox-keeps-app-token", keepsReads)
		return
	}
	rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
	parts := strings.SplitN(rest, "/", 3)
	if !isRepository || len(parts) < 2 {
		t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	owner, name := parts[0], parts[1]
	tail := ""
	if len(parts) == 3 {
		tail = parts[2]
	}
	g.mu.Lock()
	extra := g.extra
	g.mu.Unlock()
	if extra != nil && extra(w, r, sender, owner, name, tail) {
		return
	}
	switch {
	case r.Method == http.MethodGet && tail == "installation":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": owner}, "permissions": keepsReads})
	case r.Method == http.MethodGet && tail == "branches/main":
		_, _ = io.WriteString(w, `{"name":"main","commit":{"sha":"`+keepsHead+`"}}`)
	case r.Method == http.MethodGet && tail == "":
		_, _ = io.WriteString(w, `{"full_name":"`+owner+"/"+name+`","default_branch":"main"}`)
	case r.Method == http.MethodGet && tail == "git/ref/heads/main":
		_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+keepsHead+`","type":"commit"}}`)
	case r.Method == http.MethodGet && tail == "git/trees/"+keepsHead:
		_, _ = io.WriteString(w, `{"sha":"`+keepsHead+`","tree":[],"truncated":false}`)
	case r.Method == http.MethodGet && (tail == "commits/"+keepsHead || tail == "commits/main"):
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			_, _ = io.WriteString(w, keepsHead)
			return
		}
		_, _ = io.WriteString(w, `{"sha":"`+keepsHead+`"}`)
	case r.Method == http.MethodGet && tail == "commits/"+keepsHead+"/pulls":
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodGet && strings.HasPrefix(tail, "compare/"):
		_, _ = io.WriteString(w, `{"status":"identical","ahead_by":0,"behind_by":0,"total_commits":0,"commits":[],`+
			`"base_commit":{"sha":"`+keepsHead+`"},"merge_base_commit":{"sha":"`+keepsHead+`"}}`)
	default:
		t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

var keepsReads = map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "read"}
