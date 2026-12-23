package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	claimsProject       = "legion"
	claimsOperatorToken = "operator-bearer-for-claims-tests"
	architectClaim      = legionclaim.Token("legion-legion-legion-208-architect")
	operatorRoutes      = "/legion/v1/operator/"
)

// stillTime never moves: a machine's timers are armed and never fire, so a test sees only what
// its own requests did.
type stillTime struct{}

func (stillTime) Now() time.Time { return time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC) }

func (stillTime) AfterFunc(time.Duration, func()) supervise.Cancel { return neverFires{} }

func (stillTime) At(time.Time, func()) supervise.Cancel { return neverFires{} }

func (stillTime) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type neverFires struct{}

func (neverFires) Stop() bool { return true }

// anyLaunch is a launch the fake runtime accepts: the machine fills in who it is for.
type anyLaunch struct{}

func (anyLaunch) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{"/dev/null"}}}, nil
}

// memoryClaims is the daemon's claims as the routes reach them: real machines, over a store kept
// in memory — persistence is not what `legion claims` is held to. It is the routes' Supervisor
// and tree barrier, the machines' Store, and the boot tokens' store at once.
type memoryClaims struct {
	ctx  context.Context
	deps supervise.Deps

	mu       sync.Mutex
	machines map[legionclaim.Token]*supervise.Machine

	rowsMu sync.Mutex
	rows   map[legionclaim.Token]supervise.Claim
	// Holds holds each session name for the first claim that records it, as the store's
	// claim_sessions table does (supervise.Store.HoldSessions).
	supervisetest.Holds
}

func (s *memoryClaims) Machine(token legionclaim.Token) (*supervise.Machine, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.machines[token]
	return m, ok
}

func (s *memoryClaims) MachineOf(_ context.Context, token legionclaim.Token) (*supervise.Machine, func(), bool, error) {
	m, ok := s.Machine(token)
	if !ok {
		return nil, nil, false, nil
	}
	return m, func() {}, true, nil
}

func (s *memoryClaims) Create(ctx context.Context, c supervise.Claim, _ string) (*supervise.Machine, func(), bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.machines[c.Token]; ok {
		return m, func() {}, false, nil
	}
	if err := s.deps.Store.PutClaim(ctx, c); err != nil {
		return nil, nil, false, err
	}
	m, err := supervise.NewMachine(s.ctx, s.deps, c)
	if err != nil {
		return nil, nil, false, err
	}
	s.machines[c.Token] = m
	return m, func() {}, true, nil
}

// supervised is every claim the machines hold, in token order: the daemon's whole list, which each
// keyed read below filters as the store's own read would.
func (s *memoryClaims) supervised() []supervise.Claim {
	s.mu.Lock()
	defer s.mu.Unlock()
	claims := make([]supervise.Claim, 0, len(s.machines))
	for _, m := range s.machines {
		claims = append(claims, m.Claim())
	}
	slices.SortFunc(claims, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return claims
}

// supervisedWhere is the claims of supervised that keep answers true for.
func (s *memoryClaims) supervisedWhere(keep func(supervise.Claim) bool) []supervise.Claim {
	var kept []supervise.Claim
	for _, c := range s.supervised() {
		if keep(c) {
			kept = append(kept, c)
		}
	}
	return kept
}

// firstSupervisedWhere is the first claim of supervised that keep answers true for, and false
// where none does: a keyed read of one claim.
func (s *memoryClaims) firstSupervisedWhere(keep func(supervise.Claim) bool) (supervise.Claim, bool, error) {
	claims := s.supervised()
	if at := slices.IndexFunc(claims, keep); at >= 0 {
		return claims[at], true, nil
	}
	return supervise.Claim{}, false, nil
}

func (s *memoryClaims) ShownClaims(context.Context) ([]supervise.Claim, error) {
	return s.supervised(), nil
}

func (s *memoryClaims) ShownClaimsPage(_ context.Context, after legionclaim.Token, limit int) ([]supervise.Claim, bool, error) {
	page := s.supervisedWhere(func(c supervise.Claim) bool { return c.Token > after })
	if len(page) > limit {
		return page[:limit], true, nil
	}
	return page, false, nil
}

func (s *memoryClaims) ClaimOfProject(_ context.Context, token legionclaim.Token) (supervise.Claim, bool, error) {
	return s.firstSupervisedWhere(func(c supervise.Claim) bool { return c.Token == token })
}

func (s *memoryClaims) IssueClaims(_ context.Context, issue string) ([]supervise.Claim, error) {
	return s.supervisedWhere(func(c supervise.Claim) bool { return c.Issue == issue }), nil
}

func (s *memoryClaims) TreeLiveClaims(_ context.Context, tree string) ([]supervise.Claim, error) {
	return s.supervisedWhere(func(c supervise.Claim) bool { return c.Tree == tree && c.State != supervise.StateRetired }), nil
}

func (s *memoryClaims) GrantClaim(_ context.Context, issue, tree, session string) (supervise.Claim, bool, error) {
	return s.firstSupervisedWhere(func(c supervise.Claim) bool { return c.Issue == issue && c.Tree == tree && c.HoldsSession(session) })
}

// Step is the step record the rows hold, as the store's own narrow read answers it
// (store.Store.ClaimStep): what the operator routes serve for one claim.
func (s *memoryClaims) Step(_ context.Context, token legionclaim.Token) (supervise.StepRecord, error) {
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	return s.rows[token].Step, nil
}

func (s *memoryClaims) PutClaim(_ context.Context, c supervise.Claim) error {
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	held := s.rows[c.Token].PodReplacement
	c.PodReplacement = supervise.PodReplacementHold{}
	if held.Matches(c.Locator) {
		c.PodReplacement = held
	}
	c.BootTokenHash = slices.Clone(c.BootTokenHash)
	s.rows[c.Token] = c
	return nil
}

func (s *memoryClaims) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, error) {
	return s.Holds.ReleaseWith(ctx, s.PutClaim, c, holds)
}

func (s *memoryClaims) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	return c, s.PutClaim(ctx, c)
}

func (s *memoryClaims) CheckLaunch(context.Context, supervise.Claim) error { return nil }

func (s *memoryClaims) HoldPodReplacement(_ context.Context, token legionclaim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	c, found := s.rows[token]
	if !found || !hold.Matches(c.Locator) ||
		(!opened.IsZero() && (c.UpdateRound != round || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(opened))) ||
		(c.PodReplacement != (supervise.PodReplacementHold{}) && c.PodReplacement != hold) {
		return false, nil
	}
	c.PodReplacement = hold
	s.rows[token] = c
	return true, nil
}

func (s *memoryClaims) ReleasePodReplacement(_ context.Context, token legionclaim.Token, hold supervise.PodReplacementHold) error {
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	c := s.rows[token]
	if c.PodReplacement == hold && hold.Matches(c.Locator) {
		c.PodReplacement = supervise.PodReplacementHold{}
		s.rows[token] = c
	}
	return nil
}

func (s *memoryClaims) PutDelivery(context.Context, legionclaim.Token, supervise.Delivery) error {
	return nil
}

func (s *memoryClaims) PutClaimAndDelivery(context.Context, supervise.Claim, supervise.Delivery) error {
	return nil
}

func (s *memoryClaims) RetireDelivery(context.Context, supervise.Claim, string) error { return nil }

// MarkDeliveryRan marks nothing: these rows keep no delivery.
func (s *memoryClaims) MarkDeliveryRan(context.Context, legionclaim.Token, string) error { return nil }

// PutClaimStep records the step columns on the row alone, as the store's own narrow write does;
// these tests read none of them.
func (s *memoryClaims) PutClaimStep(_ context.Context, token legionclaim.Token, step supervise.StepRecord) (bool, error) {
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	row, known := s.rows[token]
	if !known {
		return false, nil
	}
	row.Step = step
	s.rows[token] = row
	return true, nil
}

func (s *memoryClaims) ClaimByBootTokenHash(_ context.Context, hash []byte) (supervise.Claim, bool, error) {
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	for _, row := range s.rows {
		if bytes.Equal(row.BootTokenHash, hash) {
			return row, true, nil
		}
	}
	return supervise.Claim{}, false, nil
}

// ReadClaim is the row of token, as the store's own read answers it; these rows keep no delivery.
func (s *memoryClaims) ReadClaim(_ context.Context, token legionclaim.Token) (supervise.Claim, bool, error) {
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	row, known := s.rows[token]
	return row, known, nil
}

// The tree barrier is the store's, held to its own tests: here every tree is open at epoch 1, and
// a close's cleanup releases the tree through the runtime at once. No tree is ever created here
// (treelifecycle.Lifecycle.Created), so the open runs its created for none of them: this fake
// holds no transaction for one to write in.
func (s *memoryClaims) OpenOperatorTreeLifecycle(_ context.Context, project, tree string,
	_ func(context.Context, pgx.Tx) error) (treelifecycle.Lifecycle, error) {
	return treelifecycle.Lifecycle{Project: project, Tree: tree, Epoch: 1, Authority: treelifecycle.AuthorityOperator}, nil
}

func (s *memoryClaims) ReserveOperatorTreeCleanup(_ context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error) {
	return treelifecycle.Lifecycle{Project: project, Tree: tree, Epoch: 1, Authority: treelifecycle.AuthorityOperator, CleanupStarted: true}, true, nil
}

func (s *memoryClaims) CleanupReservedTree(ctx context.Context, _, tree string, _ uint64, releaser store.TreeReleaser) error {
	return releaser.CleanupTree(ctx, tree)
}

// seenRequest is one request that reached the daemon, and what the daemon answered it.
type seenRequest struct {
	method, path, query, authorization, contentType string
	body                                            []byte
	status                                          int
	answer                                          []byte
}

// recordingDaemon is a daemon's HTTP handler served on a loopback port, with every request that
// reached it recorded beside what the handler answered (serveRecorded).
type recordingDaemon struct {
	url  string
	port int

	mu   sync.Mutex
	seen []seenRequest
}

// serveRecorded serves handler on a loopback port until the test ends, recording each request
// and the handler's answer before the answer is written back.
func serveRecorded(t *testing.T, handler http.Handler) *recordingDaemon {
	t.Helper()
	d := &recordingDaemon{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request body: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		d.mu.Lock()
		d.seen = append(d.seen, seenRequest{
			method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, authorization: r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"), body: body, status: recorder.Code, answer: recorder.Body.Bytes(),
		})
		d.mu.Unlock()
		for name, values := range recorder.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	d.url = server.URL
	d.port = server.Listener.Addr().(*net.TCPAddr).Port
	return d
}

// requests is every request that reached the daemon, in order.
func (d *recordingDaemon) requests() []seenRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.seen)
}

// operatorDaemon is the daemon's HTTP surface as `legion claims` reaches it: the real
// api.NewServer over real claim machines and a fake runtime, on a loopback port, with every
// request that reached it recorded.
type operatorDaemon struct {
	*recordingDaemon
	t               *testing.T
	runtime         *fake.Runtime
	conns           *fake.Conns
	claimSupervisor *memoryClaims
	tokenFile       string
}

func newOperatorDaemon(t *testing.T, options ...func(*api.Options)) *operatorDaemon {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rt, conns := fake.NewRuntime(), fake.NewConns()
	claims := &memoryClaims{ctx: ctx, machines: map[legionclaim.Token]*supervise.Machine{}, rows: map[legionclaim.Token]supervise.Claim{}}
	tokens := api.NewBootTokens(claims)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	claims.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: tokens.Recording(claims), Specs: anyLaunch{}, Clock: stillTime{}, Log: quiet,
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2},
		Timeouts: supervise.Timeouts{
			Boot: time.Minute, RegistrationIntervals: 3, RPC: 5 * time.Second, Probe: 30 * time.Second, Stop: 10 * time.Second, LaunchBackoff: time.Millisecond,
		},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	// The server reads a record of its own: the operator's spawn reads the claim of the agent on the
	// role's step (api's workerToken) before it reaches a claim machine.
	records := testpg.CloneStore(t, "legion_cmd_claims")
	opts := api.Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: claims, Trees: claims, Releaser: rt, BootTokens: tokens, Project: claimsProject, OperatorToken: claimsOperatorToken, Log: quiet,
		Pool: records.Pool(), Record: record.NewStore(),
	}
	for _, option := range options {
		option(&opts)
	}
	handler := api.NewServer("127.0.0.1", 0, opts).Handler

	d := &operatorDaemon{t: t, runtime: rt, conns: conns, claimSupervisor: claims, tokenFile: writeFile(t, "operator-token", claimsOperatorToken+"\n")}
	d.recordingDaemon = serveRecorded(t, handler)
	return d
}

// A refusal must reach no endpoint. Record any request without provisioning a store or claims.
func newClaimsRefusalDaemon(t *testing.T) *operatorDaemon {
	t.Helper()
	return &operatorDaemon{t: t, recordingDaemon: serveRecorded(t, http.NotFoundHandler())}
}

// writeFile is a 0600 file of the test's own holding contents.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// reach is where the daemon is and the bearer's file: the flags every subcommand takes.
func (d *operatorDaemon) reach() []string {
	return []string{"--port", strconv.Itoa(d.port), "--operator-token-file", d.tokenFile}
}

// claims runs `legion claims <args>` and holds its output to the one rule every run keeps: the
// operator token is in neither stream, whatever happened.
func (d *operatorDaemon) claims(args ...string) (int, string, string) {
	d.t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"legion", "claims"}, args...), &out, &errb)
	for name, stream := range map[string]string{"stdout": out.String(), "stderr": errb.String()} {
		if strings.Contains(stream, claimsOperatorToken) {
			d.t.Fatalf("legion claims %v printed the operator token on %s: %q", args, name, stream)
		}
	}
	return code, out.String(), errb.String()
}

// succeed runs `legion claims <args>` and requires it to exit 0 having said nothing on stderr.
func (d *operatorDaemon) succeed(args ...string) string {
	d.t.Helper()
	code, out, errb := d.claims(args...)
	if code != 0 || errb != "" {
		d.t.Fatalf("legion claims %v = %d, stderr %q; want 0 and no stderr", args, code, errb)
	}
	return out
}

// operatorRequests is every operator request that reached the daemon, in order.
func (d *operatorDaemon) operatorRequests() []seenRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	var requests []seenRequest
	for _, seen := range d.seen {
		if strings.HasPrefix(seen.path, operatorRoutes) {
			requests = append(requests, seen)
		}
	}
	return requests
}

// lastOperatorRequest is the one operator request the latest command made.
func (d *operatorDaemon) lastOperatorRequest() seenRequest {
	d.t.Helper()
	requests := d.operatorRequests()
	if len(requests) == 0 {
		d.t.Fatal("no operator request reached the daemon")
	}
	return requests[len(requests)-1]
}

// wantNothingReached holds the daemon to having answered nothing at all.
func (d *operatorDaemon) wantNothingReached() {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.seen) != 0 {
		d.t.Fatalf("%d requests reached the daemon, want none: first %s %s", len(d.seen), d.seen[0].method, d.seen[0].path)
	}
}

// post sends body to one of the agent's claim routes, as the plugin would.
func (d *operatorDaemon) post(path string, body any, into any) {
	d.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		d.t.Fatalf("encode %s: %v", path, err)
	}
	response, err := http.Post(d.url+path, "application/json", bytes.NewReader(encoded))
	if err != nil {
		d.t.Fatalf("POST %s: %v", path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		d.t.Fatalf("read %s's answer: %v", path, err)
	}
	if response.StatusCode/100 != 2 {
		d.t.Fatalf("POST %s = %d %s", path, response.StatusCode, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			d.t.Fatalf("decode %s's answer %s: %v", path, answer, err)
		}
	}
}

// runtimeCallsOf waits until rt has seen at least n calls of method, and returns every call of it
// then. A route that can start a claim (a resume, a retry) answers once the start is under way,
// before the start reaches the runtime (api's startUnderWay), so a row reads the runtime's calls
// only once they have come, and holds the count it reads to what it wants.
func runtimeCallsOf(t *testing.T, rt *fake.Runtime, method string, n int) []fake.Call {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the runtime to see %d %s calls", n, method), func() ([]fake.Call, bool) {
		calls := rt.CallsOf(method)
		return calls, len(calls) >= n
	})
}

// ready has the claim's agent register and declare itself ready, as the plugin does at boot.
func (d *operatorDaemon) ready(token legionclaim.Token) {
	d.t.Helper()
	var bootToken string
	for _, call := range d.runtime.CallsOf("Spawn") {
		if call.Spec.Claim == token {
			bootToken = call.Spec.BootToken
		}
	}
	if bootToken == "" {
		d.t.Fatalf("no launch of %s was made", token)
	}
	var registered legionclaim.RegisterResponse
	d.post("/legion/v1/claims/register", legionclaim.RegisterRequest{
		BootToken: bootToken, SessionID: "ses_" + string(token), OmpSessionFile: "/sessions/" + string(token) + ".jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, &registered)
	d.post("/legion/v1/claims/ready", legionclaim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_" + string(token), Secret: registered.Secret, Generation: registered.Generation,
	}, nil)
}

// spawnArgs is a valid spawn of the root architect of LEGION-208.
func (d *operatorDaemon) spawnArgs(extra ...string) []string {
	args := append([]string{"spawn"}, d.reach()...)
	args = append(args, "--tree", "LEGION-208", "--issue", "LEGION-208", "--role", "architect",
		"--prompt-file", writeFile(d.t, "architect.md", "Reply ready and wait.\n"))
	return append(args, extra...)
}

// decodeStrict decodes body into into, refusing a member into does not have.
func decodeStrict(t *testing.T, body []byte, into any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
}

// wantOperatorRequest holds a request to the route, the operator's bearer, and — when it carries
// one — a JSON body.
func wantOperatorRequest(t *testing.T, seen seenRequest, method, path string) {
	t.Helper()
	if seen.method != method || seen.path != path {
		t.Fatalf("request = %s %s, want %s %s", seen.method, seen.path, method, path)
	}
	if seen.authorization != "Bearer "+claimsOperatorToken {
		t.Fatalf("request %s carried Authorization %q, want the operator's bearer", path, seen.authorization)
	}
	if len(seen.body) > 0 && seen.contentType != "application/json" {
		t.Fatalf("request %s carried a body as %q, want application/json", path, seen.contentType)
	}
}

// The spawn: the claim named by its tree, issue, and role, the role prompt read from its file and
// sent as it is, the first task with it, the operator's bearer on the request — and the claim the
// daemon answered, printed on one line.
func TestClaimsSpawnPostsTheClaimWithTheOperatorBearer(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)

	out := d.succeed(d.spawnArgs("--task", "Say hello.")...)

	seen := d.lastOperatorRequest()
	wantOperatorRequest(t, seen, http.MethodPost, "/legion/v1/operator/claims")
	var sent api.SpawnRequest
	decodeStrict(t, seen.body, &sent)
	want := api.SpawnRequest{
		Tree: "LEGION-208", Issue: "LEGION-208", Role: legionclaim.RoleArchitect, Prompt: "Reply ready and wait.\n", Task: "Say hello.",
	}
	if sent != want {
		t.Fatalf("spawn sent %+v, want %+v", sent, want)
	}
	if seen.status != http.StatusCreated {
		t.Fatalf("the daemon answered the spawn %d %s, want 201", seen.status, seen.answer)
	}
	if spawns := d.runtime.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.Claim != architectClaim {
		t.Fatalf("spawns = %+v, want one launch of %s", spawns, architectClaim)
	}
	if want := "legion-legion-legion-208-architect architect LEGION-208 launching - 1 0 - - - -\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
}

// Omitting --prompt-file selects the daemon-composed role prompt. A caller must not send an empty
// prompt override, because an absent override is what lets a resumed claim use the same composed
// role parts.
func TestClaimsSpawnWithoutPromptFileUsesTheDaemonRolePrompt(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)

	args := append([]string{"spawn"}, d.reach()...)
	args = append(args, "--tree", "LEGION-208", "--issue", "LEGION-208", "--role", "architect")
	d.succeed(args...)

	var sent map[string]any
	decodeStrict(t, d.lastOperatorRequest().body, &sent)
	if _, ok := sent["prompt"]; ok {
		t.Fatalf("spawn sent prompt override %q, want no prompt member", sent["prompt"])
	}
}

// A spawn without --task sends no task: the claim launches with nothing queued.
func TestClaimsSpawnWithoutATaskSendsNone(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)

	d.succeed(d.spawnArgs()...)

	var sent map[string]any
	decodeStrict(t, d.lastOperatorRequest().body, &sent)
	if _, ok := sent["task"]; ok {
		t.Fatalf("spawn sent %v, want no task member", sent)
	}
}

func TestClaimsDeliverPostsTheTask(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	d.succeed(d.spawnArgs()...)

	out := d.succeed(append(append([]string{"deliver"}, d.reach()...), "--claim", string(architectClaim), "--task", "Review the plan.")...)

	seen := d.lastOperatorRequest()
	wantOperatorRequest(t, seen, http.MethodPost, "/legion/v1/operator/claims/"+string(architectClaim)+"/deliver")
	var sent api.DeliverRequest
	decodeStrict(t, seen.body, &sent)
	if sent != (api.DeliverRequest{Task: "Review the plan."}) {
		t.Fatalf("deliver sent %+v, want the task", sent)
	}
	var answered api.OperatorClaim
	decodeStrict(t, seen.answer, &answered)
	if answered.Pending == nil || answered.Pending.Task != "Review the plan." {
		t.Fatalf("the daemon answered pending %+v, want the task queued", answered.Pending)
	}
	if want := "legion-legion-legion-208-architect architect LEGION-208 launching - 1 0 - - - -\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
}

// suspend, resume, and stop each post their request, with no body, to the claim's route, and
// print the claim as the request left it. The stop is a worker's: the tree's root claim ends only
// when its tree closes, and the daemon refuses the operator's stop of it.
func TestClaimsSuspendResumeAndStopDriveTheClaim(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	d.succeed(d.spawnArgs()...)
	d.ready(architectClaim)
	d.succeed(append(append([]string{"spawn"}, d.reach()...), "--tree", "LEGION-208", "--issue", "LEGION-209",
		"--role", "implementer", "--prompt-file", writeFile(t, "implementer.md", "Implement."))...)
	const workerClaim = legionclaim.Token("legion-legion-legion-209-implementer")

	for _, step := range []struct {
		action, method, want string
		claim                legionclaim.Token
	}{
		{"suspend", "Suspend", "legion-legion-legion-208-architect architect LEGION-208 suspended - 1 " + thisBinarysContract + " - - - -\n", architectClaim},
		{"resume", "Resume", "legion-legion-legion-208-architect architect LEGION-208 launching - 2 " + thisBinarysContract + " - - - -\n", architectClaim},
		{"stop", "Release", "legion-legion-legion-209-implementer implementer LEGION-209 retired - 1 0 - - - -\n", workerClaim},
	} {
		out := d.succeed(append(append([]string{step.action}, d.reach()...), "--claim", string(step.claim))...)

		seen := d.lastOperatorRequest()
		wantOperatorRequest(t, seen, http.MethodPost, "/legion/v1/operator/claims/"+string(step.claim)+"/"+step.action)
		if len(seen.body) != 0 {
			t.Fatalf("%s sent a body %q, want none", step.action, seen.body)
		}
		if out != step.want {
			t.Fatalf("%s stdout = %q, want %q", step.action, out, step.want)
		}
		if calls := runtimeCallsOf(t, d.runtime, step.method, 1); len(calls) != 1 {
			t.Fatalf("after %s the runtime saw %v, want one %s", step.action, d.runtime.Methods(), step.method)
		}
	}
}

// close posts to the root claim's close route, with no body: the operator's close of a tree no
// workflow issue backs, which the daemon decides (internal/api/operator.go).
func TestClaimsClosePostsToTheClaimsCloseRoute(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	d.succeed(d.spawnArgs()...)

	d.claims(append(append([]string{"close"}, d.reach()...), "--claim", string(architectClaim))...)

	seen := d.lastOperatorRequest()
	wantOperatorRequest(t, seen, http.MethodPost, "/legion/v1/operator/claims/"+string(architectClaim)+"/close")
	if len(seen.body) != 0 {
		t.Fatalf("close sent a body %q, want none", seen.body)
	}
}

// retry posts to the claim's retry route, with no body, and prints the claim as the retry left it:
// a claim whose launches the runtime refused until its budget ran out launches again. A retry of a
// claim that has not failed is the daemon's refusal, naming its state.
func TestClaimsRetryPostsToTheClaimsRetryRoute(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	d.runtime.ScriptSpawn(refused, refused, refused)
	if code, _, _ := d.claims(d.spawnArgs()...); code != 1 {
		t.Fatalf("spawn whose every launch the runtime refused exited %d, want 1", code)
	}
	retry := append(append([]string{"retry"}, d.reach()...), "--claim", string(architectClaim))

	out := d.succeed(retry...)

	seen := d.lastOperatorRequest()
	wantOperatorRequest(t, seen, http.MethodPost, "/legion/v1/operator/claims/"+string(architectClaim)+"/retry")
	if len(seen.body) != 0 {
		t.Fatalf("retry sent a body %q, want none", seen.body)
	}
	if want := "legion-legion-legion-208-architect architect LEGION-208 launching - 4 0 - - - -\n"; out != want {
		t.Fatalf("retry stdout = %q, want %q", out, want)
	}
	if spawns := runtimeCallsOf(t, d.runtime, "Spawn", 4); len(spawns) != 4 {
		t.Fatalf("the runtime saw %d spawns, want the retry's launch after the three refused", len(spawns))
	}

	code, out, errb := d.claims(retry...)

	if want := "the daemon answered 409 Conflict: retry refused: the claim is launching (the claim has not failed)"; code != 1 || out != "" || !strings.Contains(errb, want) {
		t.Fatalf("retry of the launching claim: exit %d, stdout %q, stderr %q; want 1 naming %q", code, out, errb, want)
	}
}

// forget-session posts the exact session the operator is abandoning and prints the failed claim as
// the daemon left it.
func TestClaimsForgetSessionPostsToTheClaimRoute(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	d.succeed(d.spawnArgs()...)
	d.ready(architectClaim)
	refused := fake.SpawnResult{Err: errors.New("the session table holds no such session")}
	d.runtime.ScriptResume(refused, refused)
	machine, _ := d.claimSupervisor.Machine(architectClaim)
	if err := machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone,
	}}); err == nil {
		t.Fatal("the missing-session relaunches answered no error")
	}

	session := machine.Claim().Session
	out := d.succeed(append(append([]string{"forget-session"}, d.reach()...), "--claim", string(architectClaim), "--session", session)...)

	seen := d.lastOperatorRequest()
	wantOperatorRequest(t, seen, http.MethodPost, "/legion/v1/operator/claims/"+string(architectClaim)+"/forget-session")
	var sent api.ForgetSessionRequest
	decodeStrict(t, seen.body, &sent)
	if sent.Session != session {
		t.Fatalf("forget-session sent %+v, want %s", sent, session)
	}
	// The claim carries why it failed: its process was found gone and the relaunches the runtime
	// refused spent the launch budget, which fails it under the death rather than under the
	// refusals (supervise.Claim.PendingCause).
	if want := "legion-legion-legion-208-architect architect LEGION-208 failed died 3 " + thisBinarysContract + " - - - -\n"; out != want {
		t.Fatalf("forget-session stdout = %q, want %q", out, want)
	}
}

// release-names posts to the claim's release route with no body and prints the release as one
// line: how many names it freed and how it knew no grant follows one. The ready claim holds only
// the names of the session it records, which the release keeps, so it frees none and says it
// asked no broker.
func TestClaimsReleaseNamesPostsToTheClaimRoute(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	d.succeed(d.spawnArgs()...)
	d.ready(architectClaim)

	out := d.succeed(append(append([]string{"release-names"}, d.reach()...), "--claim", string(architectClaim))...)

	seen := d.lastOperatorRequest()
	wantOperatorRequest(t, seen, http.MethodPost, "/legion/v1/operator/claims/"+string(architectClaim)+"/release-names")
	if len(seen.body) != 0 {
		t.Fatalf("release-names sent the body %q, want none", seen.body)
	}
	if want := string(architectClaim) + ": freed 0 names of its other sessions; " + supervise.CheckedNothing + "\n"; out != want {
		t.Fatalf("release-names stdout = %q, want %q", out, want)
	}
}

// retry --failed lists the claims and retries every one the daemon holds failed, in its token
// order, printing each retried claim as --claim prints it, and asks nothing of a claim that has not
// failed; with none failed it retries nothing and exits 0. --claim and --failed name what to retry,
// so the command takes exactly one of them.
func TestClaimsRetryFailedRetriesEveryFailedClaim(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	d.runtime.ScriptSpawn(refused, refused, refused)
	if code, _, _ := d.claims(d.spawnArgs()...); code != 1 {
		t.Fatalf("spawn whose every launch the runtime refused exited %d, want 1", code)
	}
	worker := append(append([]string{"spawn"}, d.reach()...), "--tree", "LEGION-208", "--issue", "LEGION-209",
		"--role", "implementer", "--prompt-file", writeFile(t, "implementer.md", "Implement."))
	d.succeed(worker...)
	before := len(d.operatorRequests())

	out := d.succeed(append(append([]string{"retry"}, d.reach()...), "--failed")...)

	var asked []string
	for _, seen := range d.operatorRequests()[before:] {
		asked = append(asked, seen.method+" "+seen.path)
	}
	if want := []string{"GET /legion/v1/operator/claims", "POST /legion/v1/operator/claims/" + string(architectClaim) + "/retry"}; !slices.Equal(asked, want) {
		t.Fatalf("retry --failed asked %q, want %q", asked, want)
	}
	if want := "legion-legion-legion-208-architect architect LEGION-208 launching - 4 0 - - - -\n"; out != want {
		t.Fatalf("retry --failed stdout = %q, want %q", out, want)
	}

	before = len(d.operatorRequests())
	if out := d.succeed(append(append([]string{"retry"}, d.reach()...), "--failed")...); out != "" {
		t.Fatalf("retry --failed with nothing failed printed %q, want nothing", out)
	}
	if asked := d.operatorRequests()[before:]; len(asked) != 1 || asked[0].method != http.MethodGet {
		t.Fatalf("retry --failed with nothing failed asked %v, want the list alone", asked)
	}

	for _, args := range [][]string{{"--failed", "--claim", string(architectClaim)}, {}} {
		code, out, errb := d.claims(append(append([]string{"retry"}, d.reach()...), args...)...)
		if code != 2 || out != "" || !strings.Contains(errb, "--claim") {
			t.Errorf("retry %q: exit %d, stdout %q, stderr %q; want 2 naming --claim", args, code, out, errb)
		}
	}
}

// podUpdateNotSwept is the pod-update line of a daemon whose first sweep has not run, which every
// listing these tests take from a daemon that sweeps nothing ends with.
const podUpdateNotSwept = "pod update rounds: the daemon has not swept yet"

// list prints one line per claim — token, role, issue, state, why it failed, generation, plugin
// contract, the update round the claim is in and the head its worker reported when it answered,
// each `-` when there is none — in the daemon's token order, then the one line of what the last
// pod-update sweep decided, and --json prints the daemon's answer byte for byte.
func TestClaimsListPrintsOneLinePerClaim(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	d.succeed(d.spawnArgs()...)
	worker := append(append([]string{"spawn"}, d.reach()...), "--tree", "LEGION-208", "--issue", "LEGION-209",
		"--role", "implementer", "--prompt-file", writeFile(t, "implementer.md", "Implement."))
	d.succeed(worker...)
	d.ready(architectClaim)

	out := d.succeed(append([]string{"list"}, d.reach()...)...)

	wantOperatorRequest(t, d.lastOperatorRequest(), http.MethodGet, "/legion/v1/operator/claims")
	want := "legion-legion-legion-208-architect architect LEGION-208 ready - 1 " + thisBinarysContract + " - - - -\n" +
		"legion-legion-legion-209-implementer implementer LEGION-209 launching - 1 0 - - - -\n" +
		podUpdateNotSwept + "\n"
	if out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}

	out = d.succeed(append([]string{"list", "--json"}, d.reach()...)...)
	if answer := d.lastOperatorRequest().answer; out != string(answer) {
		t.Fatalf("list --json printed %q, want the daemon's answer %q verbatim", out, answer)
	}
}

func TestClaimsListFiltersByIssue(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	d.succeed(d.spawnArgs()...)
	worker := append(append([]string{"spawn"}, d.reach()...), "--tree", "LEGION-208", "--issue", "LEGION-209",
		"--role", "implementer", "--prompt-file", writeFile(t, "implementer.md", "Implement."))
	d.succeed(worker...)
	out := d.succeed(append([]string{"list", "--json", "--issue", "LEGION-209"}, d.reach()...)...)
	seen := d.lastOperatorRequest()
	wantOperatorRequest(t, seen, http.MethodGet, "/legion/v1/operator/claims")
	if seen.query != "issue=LEGION-209" {
		t.Fatalf("query = %q, want issue=LEGION-209", seen.query)
	}
	var answer api.OperatorClaims
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Claims) != 1 || answer.Claims[0].Issue != "LEGION-209" {
		t.Fatalf("claims = %+v, want only LEGION-209", answer.Claims)
	}
}

// The listing ends with one line for what the daemon's last pod-update sweep decided
// (api.PodUpdateRounds): the project's two limits, the issues holding a round under them, and the
// issues each limit held back. No claim row says either half — an issue a limit held back is
// drifted and was posted nothing at all, so nothing of it is in the listing above — and this line
// is what tells the operator whether a fleet-wide roll is being paced or is stuck.
//
// A limit the file does not set prints `no limit` rather than a number, since 0 would read as a
// project that opens no round at all. A fleet-wide roll leaves a fleet's worth of issues waiting,
// so a list is cut to its first twenty keys with the count of the rest: the whole count is in
// front of them either way, and the claims themselves stay on the operator's screen. A daemon
// whose first sweep has not run says so, where every list empty would read as a sweep that found
// nothing to do.
//
// A daemon of a release before this record serves a body with no `pod_update_rounds` member at
// all. decodeAnswer takes such a body — it refuses a member this binary does not know, never a
// member it does not find — so the line says what that daemon is rather than printing the
// not-swept sentence, which would be false of a daemon sweeping every minute.
func TestClaimsListPodUpdateLine(t *testing.T) {
	t.Parallel()
	waiting := make([]string, 25)
	for i := range waiting {
		waiting[i] = fmt.Sprintf("INFRA-%d", 100+i)
	}
	for _, testCase := range []struct {
		name string
		// rounds is the record the daemon's answer carries; nil is an answer that carries no
		// `pod_update_rounds` member at all.
		rounds *api.PodUpdateRounds
		want   string
	}{
		{
			name: "both limits set",
			rounds: &api.PodUpdateRounds{
				Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
				InRound: []string{"INFRA-10", "INFRA-1000"}, WaitingOnMaxOpenRounds: []string{"INFRA-2"},
			},
			want: "pod update rounds: max open 2, 1 a minute; in a round: 2 — INFRA-10, INFRA-1000; " +
				"waiting on the open-round limit: 1 — INFRA-2; waiting on the limit a minute: none",
		},
		{
			name:   "neither key set",
			rounds: &api.PodUpdateRounds{Swept: true, InRound: []string{"INFRA-10"}},
			want: "pod update rounds: max open no limit, no limit a minute; in a round: 1 — INFRA-10; " +
				"waiting on the open-round limit: none; waiting on the limit a minute: none",
		},
		{
			name: "more issues waiting than the line names",
			rounds: &api.PodUpdateRounds{
				Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
				InRound: []string{"INFRA-10", "INFRA-1000"}, WaitingOnMaxOpenRounds: waiting,
			},
			want: "pod update rounds: max open 2, 1 a minute; in a round: 2 — INFRA-10, INFRA-1000; " +
				"waiting on the open-round limit: 25 — " + strings.Join(waiting[:20], ", ") + ", and 5 more; " +
				"waiting on the limit a minute: none",
		},
		{
			name:   "a daemon that has not swept",
			rounds: &api.PodUpdateRounds{},
			want:   podUpdateNotSwept,
		},
		{
			name:   "a daemon that does not report the rounds",
			rounds: nil,
			want:   "pod update rounds: this daemon does not report them; it is older than this binary",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			answer := []byte(`{"claims":[]}`)
			if testCase.rounds != nil {
				encoded, err := json.Marshal(api.OperatorClaims{PodUpdateRounds: testCase.rounds})
				if err != nil {
					t.Fatalf("encode the daemon's answer: %v", err)
				}
				answer = encoded
			}
			if listing := listingOf(t, answer); listing != testCase.want+"\n" {
				t.Fatalf("the listing is %q, want %q", listing, testCase.want+"\n")
			}
		})
	}
}

// listingOf is what `legion claims list` prints for answer, a page that holds every claim: decoded
// as the command decodes each page (decodeAnswer), then written as one listing (writeClaims).
func listingOf(t *testing.T, answer []byte) string {
	t.Helper()
	var list api.OperatorClaims
	if err := decodeAnswer(answer, &list); err != nil {
		t.Fatalf("decode the daemon's answer: %v", err)
	}
	var out bytes.Buffer
	writeClaims(&out, list)
	return out.String()
}

// The head a worker reports when it answers an update round is an agent's own string, which
// nothing verifies (api.OperatorClaim.UpdateHead), and two listings print it: one row per claim in
// `legion claims list`, and the open-rounds line of `legion state`. A newline in it would forge a
// row of either — a claim that is not there, a round nobody opened — so each prints it quoted.
func TestAWorkerReportedHeadIsPrintedQuoted(t *testing.T) {
	t.Parallel()
	const forged = "c0ffee\nlegion-legion-legion-299-tester tester LEGION-299 ready - 1 0 - - -"
	const round = "pod:0f3c8d21-5b47-4e90-9a16-2c7d5e8b40af"

	var line bytes.Buffer
	writeClaimLine(&line, api.OperatorClaim{
		Token: architectClaim, Tree: "LEGION-208", Issue: "LEGION-208", Role: "architect",
		Generation: 1, State: "ready", UpdateRound: round, UpdateHead: forged,
	})
	if rows := strings.Count(line.String(), "\n"); rows != 1 {
		t.Errorf("one claim printed %d rows: %q", rows, line.String())
	}
	if !strings.Contains(line.String(), strconv.Quote(forged)) {
		t.Errorf("the claim line is %q, want the head quoted as %s", line.String(), strconv.Quote(forged))
	}

	summary := roundsSummary(map[string]api.Issue{"LEGION-208": {
		Key:       "LEGION-208",
		Architect: &api.ClaimView{State: "ready", UpdateRound: round, UpdateHead: forged},
	}})
	if strings.Contains(summary, "\n") {
		t.Errorf("the open-rounds line is %q, want one line", summary)
	}
	if !strings.Contains(summary, strconv.Quote(forged)) {
		t.Errorf("the open-rounds line is %q, want the head quoted as %s", summary, strconv.Quote(forged))
	}
}

func TestStateSummariesNameEveryClaimOfARole(t *testing.T) {
	t.Parallel()
	const first = "legion-legion-legion-209-implementer"
	const second = "legion-legion-legion-209-implementer-2"
	var issue api.Issue
	err := json.Unmarshal([]byte(`{
		"key":"LEGION-209",
		"claims":{
			"`+first+`":{"role":"implementer","claim":{"state":"working","updateRound":"pod:round","step":{"tool":"bash","callId":"one","startedAt":"2026-12-01T00:00:00Z"}}},
			"`+second+`":{"role":"implementer","claim":{"state":"working","updateRound":"pod:round","step":{"tool":"bash","callId":"two","startedAt":"2026-12-01T00:00:00Z"}}}
		}
	}`), &issue)
	if err != nil {
		t.Fatal(err)
	}
	issues := map[string]api.Issue{"LEGION-209": issue}
	wantRounds := "open update rounds: 1 — LEGION-209 on pod:round: implementer " + first + ", implementer " + second
	wantCalls := "agents in a tool call: 2 — LEGION-209 implementer " + first +
		` "bash one since 2026-12-01T00:00:00Z"; LEGION-209 implementer ` + second +
		` "bash two since 2026-12-01T00:00:00Z"`
	if got := roundsSummary(issues); got != wantRounds {
		t.Errorf("round summary = %q, want %q", got, wantRounds)
	}
	if got := openCallsSummary(issues); got != wantCalls {
		t.Errorf("call summary = %q, want %q", got, wantCalls)
	}
	delete(issue.Claims, legionclaim.Token(first))
	issues["LEGION-209"] = issue
	if roundsSummary(issues) == wantRounds || openCallsSummary(issues) == wantCalls {
		t.Error("the second-only summary matched both claims")
	}
}

func TestStateSummariesUseLegacyClaimsOnlyWithoutTokenEntries(t *testing.T) {
	t.Parallel()
	var issues map[string]api.Issue
	err := json.Unmarshal([]byte(`{
		"LEGION-208": {
			"claims": {},
			"workers": {"tester":{"claim":{"state":"working","updateRound":"pod:legacy","step":{"tool":"bash","callId":"legacy","startedAt":"2026-12-01T00:00:00Z"}}}}
		},
		"LEGION-209": {
			"claims": {"legion-legion-legion-209-implementer":{"role":"implementer","claim":{"state":"working","updateRound":"pod:current","step":{"tool":"bash","callId":"current","startedAt":"2026-12-01T00:00:00Z"}}}},
			"workers": {"implementer":{"claim":{"state":"working","updateRound":"pod:current","step":{"tool":"bash","callId":"current","startedAt":"2026-12-01T00:00:00Z"}}}}
		}
	}`), &issues)
	if err != nil {
		t.Fatal(err)
	}
	if issues["LEGION-208"].Claims == nil {
		t.Fatal("the fixture must decode an empty, non-nil claim map")
	}
	if worker := issues["LEGION-209"].Workers[legionclaim.RoleImplementer].Claim; worker.UpdateRound == "" || worker.Step == nil {
		t.Fatal("the fixture must decode the duplicate legacy claim's round and call")
	}
	wantRounds := "open update rounds: 2 — LEGION-208 on pod:legacy: tester; LEGION-209 on pod:current: implementer legion-legion-legion-209-implementer"
	if got := roundsSummary(issues); got != wantRounds {
		t.Errorf("round summary = %q, want %q", got, wantRounds)
	}
	wantCalls := `agents in a tool call: 2 — LEGION-208 tester "bash legacy since 2026-12-01T00:00:00Z"; LEGION-209 implementer legion-legion-legion-209-implementer "bash current since 2026-12-01T00:00:00Z"`
	if got := openCallsSummary(issues); got != wantCalls {
		t.Errorf("call summary = %q, want %q", got, wantCalls)
	}
}

// A daemon that supervises no claim prints the pod-update line and nothing else: what the sweep
// decided is a fact of the project rather than of any claim, and an operator served no line at all
// could not tell a daemon that holds no issue back from a binary too old to know the limits.
// --json stays the daemon's own answer, the empty claim list with that record beside it.
func TestClaimsListOfNoClaimsPrintsThePodUpdateLineAlone(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)

	if out := d.succeed(append([]string{"list"}, d.reach()...)...); out != podUpdateNotSwept+"\n" {
		t.Fatalf("stdout = %q, want %q", out, podUpdateNotSwept+"\n")
	}
	const empty = `{"claims":[],"pod_update_rounds":{"swept":false,"max_open_rounds":null,` +
		`"rounds_per_minute":null,"in_round":[],"waiting_on_max_open_rounds":[],"waiting_on_rounds_per_minute":[]}}` + "\n"
	if out := d.succeed(append([]string{"list", "--json"}, d.reach()...)...); out != empty {
		t.Fatalf("list --json = %q, want the daemon's empty list %q", out, empty)
	}
}

// Every answer that is not a 2xx is the daemon's refusal: printed with its status and sentence on
// stderr, nothing on stdout, and the command fails — under --json too.
func TestClaimsPrintsTheDaemonsRefusalAndFails(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name string
		// args builds the command against a daemon that holds a launched, not yet ready architect.
		args func(d *operatorDaemon) []string
		want string
	}{
		{
			// A suspend of a launching claim is held until the agent is ready, so a resume, which a
			// claim that is not suspended refuses, is the request its state refuses.
			name: "a request the claim's state refuses",
			args: func(d *operatorDaemon) []string {
				return append(append([]string{"resume"}, d.reach()...), "--claim", string(architectClaim))
			},
			want: "the daemon answered 409 Conflict: resume refused: the claim is launching",
		},
		{
			name: "the same refusal under --json",
			args: func(d *operatorDaemon) []string {
				return append(append([]string{"resume", "--json"}, d.reach()...), "--claim", string(architectClaim))
			},
			want: "the daemon answered 409 Conflict: resume refused: the claim is launching",
		},
		{
			name: "a claim the daemon does not hold",
			args: func(d *operatorDaemon) []string {
				return append(append([]string{"stop"}, d.reach()...), "--claim", "legion-legion-legion-1-tester")
			},
			want: "the daemon answered 404 Not Found: no claim legion-legion-legion-1-tester",
		},
		{
			name: "the operator's stop of the tree's root claim",
			args: func(d *operatorDaemon) []string {
				return append(append([]string{"stop"}, d.reach()...), "--claim", string(architectClaim))
			},
			want: "the daemon answered 409 Conflict: stop refused: the tree's root claim ends only when its tree closes; suspend it to stop its process once its agent has registered; no workflow issue backs its tree, so legion claims close ends it",
		},
		{
			name: "a spawn the daemon cannot name",
			args: func(d *operatorDaemon) []string {
				args := append([]string{"spawn"}, d.reach()...)
				return append(args, "--tree", "LEGION-208", "--issue", "LEGION-210", "--role", "controller",
					"--prompt-file", writeFile(d.t, "controller.md", "Control."))
			},
			want: `the daemon answered 400 Bad Request: role "controller" is not one the operator spawns (architect, planner, implementer, tester, reviewer, merger)`,
		},
		{
			name: "a bearer the daemon does not hold",
			args: func(d *operatorDaemon) []string {
				return []string{"list", "--port", strconv.Itoa(d.port), "--operator-token-file", writeFile(d.t, "wrong", "not-the-operator-bearer\n")}
			},
			want: "the daemon answered 403 Forbidden: Invalid operator token",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			d := newOperatorDaemon(t)
			d.succeed(d.spawnArgs()...)
			args := testCase.args(d)

			code, out, errb := d.claims(args...)

			if code != 1 {
				t.Fatalf("exit = %d, want 1; stderr %q", code, errb)
			}
			if out != "" {
				t.Fatalf("stdout = %q, want nothing", out)
			}
			if !strings.HasPrefix(errb, "legion claims "+args[0]+": ") || !strings.Contains(errb, testCase.want) {
				t.Fatalf("stderr = %q, want it to name the command and carry %q", errb, testCase.want)
			}
			if strings.Contains(errb, "not-the-operator-bearer") {
				t.Fatalf("stderr = %q names the bearer the command sent", errb)
			}
		})
	}
}

// A daemon that does not answer at all fails the command, naming where it looked: a port the test
// holds and nothing listens on, so every dial to it is refused.
func TestClaimsFailsWhenNoDaemonAnswers(t *testing.T) {
	t.Parallel()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	d := &operatorDaemon{t: t, tokenFile: writeFile(t, "operator-token", claimsOperatorToken)}

	code, out, errb := d.claims("list", "--port", port, "--operator-token-file", d.tokenFile)

	if code != 1 || out != "" || !strings.Contains(errb, "127.0.0.1:"+port) {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1 naming 127.0.0.1:%s", code, out, errb, port)
	}
}

// Without --port, the daemon is found the way `legion state` finds it: the configuration's bind
// and port.
func TestClaimsFindsTheDaemonFromTheConfiguration(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	dir := t.TempDir()
	config := filepath.Join(dir, "legion.yaml")
	body := fmt.Sprintf("project: DEMO\nbind: 127.0.0.1\nport: %d\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\nstate_dir: %s\n", d.port, dir)
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatalf("write the config: %v", err)
	}

	d.succeed("list", "--config", config, "--operator-token-file", d.tokenFile)

	wantOperatorRequest(t, d.lastOperatorRequest(), http.MethodGet, "/legion/v1/operator/claims")
}

// These commands must exercise their refusal even on a machine with no PostgreSQL.
//
//nolint:paralleltest // it sets a Bazel filter in the parent's environment.
func TestClaimsRefusalCasesRunWithoutPostgres(t *testing.T) {
	const filteredCase = "TestClaimsRefusesAMissingFlagBeforeReachingTheDaemon/list/operator-token-file/empty"
	const filter = "TESTBRIDGE_TEST_ONLY=-" + filteredCase
	t.Setenv("TESTBRIDGE_TEST_ONLY", "-"+filteredCase)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cases := []string{
		"TestClaimsRefusesAMissingFlagBeforeReachingTheDaemon",
		"TestClaimsRefusesAnOperatorTokenFileItCannotRead",
	}
	child := exec.CommandContext(testwait.Context(t), binary, "-test.v", "-test.run=^("+strings.Join(cases, "|")+")$")
	// In CI, reaching a database fixture without a server fails rather than skipping the case.
	// Run the whole child suite irrespective of the parent shard or filter, without
	// writing to the parent's test report.
	child.Env = append(os.Environ(), "LEGION_TEST_PG_DSN=", "GITHUB_ACTIONS=true", "TEST_TOTAL_SHARDS=0", "GO_TEST_WRAP=0", "TESTBRIDGE_TEST_ONLY=")
	if slices.Contains(child.Environ(), filter) {
		t.Fatal("the child inherited a Bazel filter that skips " + filteredCase)
	}
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("claims refusals with PostgreSQL unavailable: %v\n%s", err, out)
	}
	for _, name := range cases {
		if !bytes.Contains(out, []byte("--- PASS: "+name+" (")) {
			t.Fatalf("claims refusals with PostgreSQL unavailable: %s did not pass\n%s", name, out)
		}
	}
	if !bytes.Contains(out, []byte("--- PASS: "+filteredCase+" (")) {
		t.Fatalf("the child did not run %s with the Bazel filter set in the parent\n%s", filteredCase, out)
	}
}

// A required flag left out — or given empty — is a usage error named by the flag, and nothing is
// sent.
func TestClaimsRefusesAMissingFlagBeforeReachingTheDaemon(t *testing.T) {
	t.Parallel()
	token := writeFile(t, "operator-token", claimsOperatorToken)
	for _, sub := range []struct {
		name  string
		flags [][2]string
	}{
		{"spawn", [][2]string{{"operator-token-file", token}, {"tree", "LEGION-208"}, {"issue", "LEGION-208"}, {"role", "architect"}}},
		{"deliver", [][2]string{{"operator-token-file", token}, {"claim", string(architectClaim)}, {"task", "Review the plan."}}},
		{"suspend", [][2]string{{"operator-token-file", token}, {"claim", string(architectClaim)}}},
		{"resume", [][2]string{{"operator-token-file", token}, {"claim", string(architectClaim)}}},
		{"stop", [][2]string{{"operator-token-file", token}, {"claim", string(architectClaim)}}},
		{"retry", [][2]string{{"operator-token-file", token}, {"claim", string(architectClaim)}}},
		{"close", [][2]string{{"operator-token-file", token}, {"claim", string(architectClaim)}}},
		{"list", [][2]string{{"operator-token-file", token}}},
	} {
		for _, missing := range sub.flags {
			for _, form := range []string{"absent", "empty"} {
				t.Run(sub.name+"/"+missing[0]+"/"+form, func(t *testing.T) {
					d := newClaimsRefusalDaemon(t)
					args := []string{sub.name, "--port", strconv.Itoa(d.port)}
					for _, flag := range sub.flags {
						switch {
						case flag[0] != missing[0]:
							args = append(args, "--"+flag[0], flag[1])
						case form == "empty":
							args = append(args, "--"+flag[0], "")
						}
					}

					code, out, errb := d.claims(args...)

					if code != 2 || out != "" {
						t.Fatalf("exit %d, stdout %q; want 2 and nothing on stdout", code, out)
					}
					if want := "legion claims " + sub.name + ": --" + missing[0] + " is required"; !strings.Contains(errb, want) {
						t.Fatalf("stderr = %q, want %q", errb, want)
					}
					d.wantNothingReached()
				})
			}
		}
	}
}

// The bearer is read by config.ReadPrivateSecretPointer's rules: a token file that cannot be read,
// holds nothing but whitespace, is not a regular file, or that its group or others can read fails
// the command, and nothing is sent. A file that was opened is named by its path; one that could not
// be read by the flag and the system's reason alone, since the flag is where a person who pasted
// the token itself puts it.
func TestClaimsRefusesAnOperatorTokenFileItCannotRead(t *testing.T) {
	t.Parallel()
	files := map[string]func(t *testing.T) string{
		"absent": func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent") },
		"empty":  func(t *testing.T) string { return writeFile(t, "operator-token", "") },
		"blank":  func(t *testing.T) string { return writeFile(t, "operator-token", " \n\t\n") },
		"a directory": func(t *testing.T) string {
			return t.TempDir()
		},
		"unreadable": func(t *testing.T) string {
			if os.Geteuid() == 0 {
				t.Skip("root reads a 0000 file")
			}
			path := writeFile(t, "operator-token", claimsOperatorToken)
			if err := os.Chmod(path, 0); err != nil {
				t.Fatalf("chmod %s: %v", path, err)
			}
			return path
		},
		"group-readable": func(t *testing.T) string {
			path := writeFile(t, "operator-token", claimsOperatorToken)
			if err := os.Chmod(path, 0o640); err != nil {
				t.Fatalf("chmod %s: %v", path, err)
			}
			return path
		},
	}
	d := newClaimsRefusalDaemon(t)
	prompt := writeFile(t, "prompt.md", "Reply ready and wait.")
	for _, sub := range [][]string{
		{"spawn", "--tree", "LEGION-208", "--issue", "LEGION-208", "--role", "architect", "--prompt-file", prompt},
		{"deliver", "--claim", string(architectClaim), "--task", "Review the plan."},
		{"suspend", "--claim", string(architectClaim)},
		{"resume", "--claim", string(architectClaim)},
		{"stop", "--claim", string(architectClaim)},
		{"retry", "--claim", string(architectClaim)},
		{"close", "--claim", string(architectClaim)},
		{"list"},
	} {
		for name, file := range files {
			t.Run(sub[0]+"/"+name, func(t *testing.T) {
				path := file(t)
				args := append(append([]string{"legion", "claims"}, sub...), "--port", strconv.Itoa(d.port), "--operator-token-file", path)

				var stdout, stderr bytes.Buffer
				code := run(context.Background(), args, &stdout, &stderr)
				out, errb := stdout.String(), stderr.String()

				if strings.Contains(out+errb, claimsOperatorToken) {
					t.Fatalf("legion claims %v printed the operator token: stdout %q, stderr %q", args, out, errb)
				}

				if code != 1 || out != "" {
					t.Fatalf("exit %d, stdout %q; want 1 and nothing on stdout", code, out)
				}
				want := "legion claims " + sub[0] + ": --operator-token-file "
				if !strings.HasPrefix(errb, want+"names "+path+", which ") &&
					!strings.HasPrefix(errb, want+path+" is readable by its group or others (mode 0640); chmod 0600 it") &&
					!strings.HasPrefix(errb, want+"names a file that could not be read: ") {
					t.Fatalf("stderr = %q, want it to start %q and name the path or the reason", errb, want)
				}
				if strings.Contains(errb, "could not be read") && strings.Contains(errb, path) {
					t.Fatalf("stderr = %q names the path of a file that could not be read", errb)
				}
			})
		}
	}
	d.wantNothingReached()
}

// The role prompt is a file too: one that cannot be read fails the spawn naming the path.
func TestClaimsSpawnRefusesAPromptFileItCannotRead(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	absent := filepath.Join(t.TempDir(), "absent.md")
	args := append(append([]string{"spawn"}, d.reach()...),
		"--tree", "LEGION-208", "--issue", "LEGION-208", "--role", "architect", "--prompt-file", absent)

	code, out, errb := d.claims(args...)

	if code != 1 || out != "" || !strings.HasPrefix(errb, "legion claims spawn: ") || !strings.Contains(errb, absent) {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1 naming %s", code, out, errb, absent)
	}
	d.wantNothingReached()
}

func TestClaimsWithoutAKnownSubcommandIsAUsageError(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		args []string
		want string
	}{
		{nil, "legion claims [command]"},
		{[]string{"frobnicate"}, `legion claims: unknown command "frobnicate" for "legion claims"`},
	} {
		var out, errb bytes.Buffer
		code := run(context.Background(), append([]string{"legion", "claims"}, testCase.args...), &out, &errb)
		if code != 2 || !strings.Contains(errb.String(), testCase.want) {
			t.Fatalf("claims %v = %d, stderr %q; want 2 and %q", testCase.args, code, errb.String(), testCase.want)
		}
	}
}

// A word after the flags is not a flag the command reads: refused, so `claims stop <token>` is
// never read as a stop of no claim.
func TestClaimsRefusesAPositionalArgument(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)

	code, _, errb := d.claims(append(append([]string{"stop"}, d.reach()...), string(architectClaim))...)

	if code != 2 || !strings.Contains(errb, `legion claims stop: unexpected argument "`+string(architectClaim)+`"`) {
		t.Fatalf("exit %d, stderr %q; want 2 naming the argument", code, errb)
	}
	d.wantNothingReached()
}

func TestClaimsForgetSessionRequiresTheRecordedSession(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)

	code, out, errb := d.claims(append(append([]string{"forget-session"}, d.reach()...), "--claim", string(architectClaim))...)

	if code != 2 || out != "" || !strings.Contains(errb, "legion claims forget-session: --session is required") {
		t.Fatalf("forget-session without --session: exit %d, stdout %q, stderr %q; want usage failure naming --session", code, out, errb)
	}
	d.wantNothingReached()
}

// The one line a claim prints as says when the claim's idle pod was released, so an operator
// reading `legion claims list` does not read it as a suspension someone must lift, and says the
// same of a claim the project release stopped, which the daemon's next boot starts. A claim of an
// agent the project's controller suspended says so too, so the operator tells that suspension from
// its own: the controller's resume_agent lifts the controller's suspension, where the operator's
// own is the operator's alone to lift. Every other claim prints the state it is in, suspended by
// an operator among them. None of them is in an update round, in a tool call or refused by the
// leak check, so each line ends in the round, head, call and leak-check cause columns' `-`, and
// none carries a failure record — the failed one is a claim served by a daemon older than that
// record — so each prints `-` for the cause beside its state as well
// (TestTheClaimsListPrintsTheCause reads a line that carries one).
func TestClaimLineNamesAReleasedClaimApartFromASuspendedAndAFailedOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		claim api.OperatorClaim
		want  string
	}{
		{
			name: "released",
			claim: api.OperatorClaim{Token: "legion-legion-legion-208-implementer", Role: "implementer", Issue: "LEGION-208",
				State: "suspended", SuspendedBy: "released", Generation: 3, PluginContract: api.DaemonAPIVersion()},
			want: "legion-legion-legion-208-implementer implementer LEGION-208 suspended:released - 3 " + thisBinarysContract + " - - - -\n",
		},
		{
			name: "stopped by the project release",
			claim: api.OperatorClaim{Token: "legion-legion-legion-211-architect", Role: "architect", Issue: "LEGION-211",
				State: "suspended", SuspendedBy: "project_release", Generation: 4, PluginContract: api.DaemonAPIVersion()},
			want: "legion-legion-legion-211-architect architect LEGION-211 suspended:project_release - 4 " + thisBinarysContract + " - - - -\n",
		},
		{
			name: "suspended by the operator",
			claim: api.OperatorClaim{Token: "legion-legion-legion-209-tester", Role: "tester", Issue: "LEGION-209",
				State: "suspended", SuspendedBy: "operator", Generation: 1, PluginContract: api.DaemonAPIVersion()},
			want: "legion-legion-legion-209-tester tester LEGION-209 suspended - 1 " + thisBinarysContract + " - - - -\n",
		},
		{
			name: "suspended by the controller",
			claim: api.OperatorClaim{Token: "legion-legion-legion-211-merger", Role: "merger", Issue: "LEGION-211",
				State: "suspended", SuspendedBy: "controller", Generation: 4, PluginContract: api.DaemonAPIVersion()},
			want: "legion-legion-legion-211-merger merger LEGION-211 suspended:controller - 4 " + thisBinarysContract + " - - - -\n",
		},
		{
			name: "failed",
			claim: api.OperatorClaim{Token: "legion-legion-legion-210-reviewer", Role: "reviewer", Issue: "LEGION-210",
				State: "failed", Generation: 2, PluginContract: api.DaemonAPIVersion()},
			want: "legion-legion-legion-210-reviewer reviewer LEGION-210 failed - 2 " + thisBinarysContract + " - - - -\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			writeClaimLine(&out, tc.claim)
			if out.String() != tc.want {
				t.Fatalf("claim line = %q, want %q", out.String(), tc.want)
			}
		})
	}
}

// dispatch://INFRA-1274: the claim line's call column names the tool call the claim's agent is
// in — the tool, the call id its stream's frames pair by, and when the daemon received the start
// — so an operator reading `legion claims list` sees what a worker that has shown as working for
// hours is stuck in. This is the only listing that carries a controller's, since the state puts
// the controller's claim on no issue. A call whose end the daemon received is over and the claim
// is in none, which the column prints as `-`; the arguments are in no column at all, because a
// shell command routinely holds a credential.
func TestClaimLineNamesTheCallAClaimIsIn(t *testing.T) {
	t.Parallel()
	startedAt := time.Date(2026, 11, 7, 4, 15, 9, 0, time.UTC)
	endedAt := startedAt.Add(3 * time.Second)
	controller := api.OperatorClaim{
		Token: "legion-legion-controller", Role: "controller", Issue: "", State: "working", Generation: 2,
		Step: &api.StepView{
			At: &startedAt, TurnStartedAt: &startedAt, Tool: "bash", CallID: "toolu_ctl_4",
			ArgsBytes: 64, ArgsHash: "1f05c8a3b6e2497d", StartedAt: &startedAt,
		},
	}

	var out bytes.Buffer
	writeClaimLine(&out, controller)
	want := "legion-legion-controller controller  working - 2 0 - - \"bash toolu_ctl_4 since 2026-11-07T04:15:09Z\" -\n"
	if out.String() != want {
		t.Fatalf("claim line = %q, want %q", out.String(), want)
	}

	ended := controller
	step := *controller.Step
	step.EndedAt = &endedAt
	ended.Step = &step
	out.Reset()
	writeClaimLine(&out, ended)
	if !strings.HasSuffix(out.String(), " - - - -\n") {
		t.Fatalf("claim line of a claim whose call ended = %q, want the call column `-`", out.String())
	}

	// The tool and the call id are the agent's own word, as the head a worker reports is: a
	// newline in either would forge a row of this listing, so the column is Go-quoted.
	forged := controller
	forgedStep := *controller.Step
	forgedStep.Tool = "bash\nlegion-legion-legion-299-tester tester LEGION-299 ready - 1 0 - - -"
	forged.Step = &forgedStep
	out.Reset()
	writeClaimLine(&out, forged)
	if rows := strings.Count(out.String(), "\n"); rows != 1 {
		t.Fatalf("one claim printed %d rows: %q", rows, out.String())
	}
}

// dispatch://INFRA-3083 R6: the claim line says why a claim failed, in the column beside the
// state word, so an operator reading `legion claims list` reads the cause there rather than
// opening each failed claim with --json. The column is the one word the site that failed the
// claim chose (api.ClaimFailureView.Cause); the sentence it wrote, the moment and the counts
// are in the --json answer, which is where a line of one row per claim cannot carry them. A
// claim the daemon holds no cause for prints `-`, as every other absent value of the line does.
func TestTheClaimsListPrintsTheCause(t *testing.T) {
	t.Parallel()
	failedAt := time.Date(2026, 11, 11, 18, 22, 14, 0, time.UTC)
	list := api.OperatorClaims{Claims: []api.OperatorClaim{
		{
			Token: "legion-legion-legion-208-implementer", Role: "implementer", Issue: "LEGION-208",
			State: "failed", Generation: 4, PluginContract: api.DaemonAPIVersion(),
			Budgets: api.BudgetsView{LaunchFailures: 4, Deaths: 1},
			Failure: &api.ClaimFailureView{
				Cause: supervise.CauseDied, Detail: "launch failures ran out", At: &failedAt,
				Attempts: api.BudgetsView{LaunchFailures: 4, Deaths: 1},
			},
		},
		{
			Token: "legion-legion-legion-209-tester", Role: "tester", Issue: "LEGION-209",
			State: "working", Generation: 1, PluginContract: api.DaemonAPIVersion(),
		},
	}}
	answer, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("encode the daemon's answer: %v", err)
	}

	listing := listingOf(t, answer)

	want := "legion-legion-legion-208-implementer implementer LEGION-208 failed died 4 " + thisBinarysContract + " - - - -\n" +
		"legion-legion-legion-209-tester tester LEGION-209 working - 1 " + thisBinarysContract + " - - - -\n" +
		podUpdateNotSwept + "\n"
	if listing != want {
		t.Fatalf("the listing is %q, want %q", listing, want)
	}
}

// dispatch://INFRA-3219 R3: the claim line's last column is the sentence the claim's latest
// launch try was refused with because the shared public leak check could not be installed in
// its pod, so an operator reading `legion claims list` reads what to fix beside the cause word,
// for the controller too, whose claim is on no claim view of the state. The sentence is
// Go-quoted, as the head and the call are: it carries spaces and the pod's own words, and a
// newline in it would forge a row of this listing.
func TestTheClaimsListPrintsTheLeakCheckCause(t *testing.T) {
	t.Parallel()
	const sentence = "the shared public leak check could not be installed: the pod's launcher did not answer the install of leak-check-v3 within 2m0s"
	failedAt := time.Date(2026, 11, 12, 18, 5, 48, 0, time.UTC)
	list := api.OperatorClaims{Claims: []api.OperatorClaim{
		{
			Token: "legion-legion-controller", Role: "controller", State: "launching", Generation: 2,
			Budgets:        api.BudgetsView{LaunchFailures: 1},
			LeakCheckCause: sentence,
		},
		{
			Token: "legion-legion-legion-209-tester", Role: "tester", Issue: "LEGION-209",
			State: "failed", Generation: 3, PluginContract: api.DaemonAPIVersion(),
			Budgets: api.BudgetsView{LaunchFailures: 3},
			Failure: &api.ClaimFailureView{
				Cause:  supervise.CauseLaunchRefused,
				Detail: "launch failures ran out: launch legion-legion-legion-209-tester: start through its authenticated launcher: " + sentence,
				At:     &failedAt, Attempts: api.BudgetsView{LaunchFailures: 3},
			},
			LeakCheckCause: sentence,
		},
	}}
	answer, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("encode the daemon's answer: %v", err)
	}

	listing := listingOf(t, answer)

	quoted := strconv.Quote(sentence)
	want := "legion-legion-controller controller  launching - 2 0 - - - " + quoted + "\n" +
		"legion-legion-legion-209-tester tester LEGION-209 failed launch_refused 3 " + thisBinarysContract + " - - - " + quoted + "\n" +
		podUpdateNotSwept + "\n"
	if listing != want {
		t.Fatalf("the listing is %q, want %q", listing, want)
	}

	forged := list.Claims[0]
	forged.LeakCheckCause = sentence + "\nlegion-legion-legion-299-tester tester LEGION-299 ready - 1 0 - - - -"
	var out bytes.Buffer
	writeClaimLine(&out, forged)
	if rows := strings.Count(out.String(), "\n"); rows != 1 {
		t.Fatalf("one claim printed %d rows: %q", rows, out.String())
	}
}
