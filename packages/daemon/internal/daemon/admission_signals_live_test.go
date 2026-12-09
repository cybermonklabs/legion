//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	admissionSignalsCap       = 1
	admissionSignalsQueueRepo = "cybermonklabs/legion"
	admissionSignalsQueuePull = 4910
	admissionSignalsTimeline  = "timeline-4910.json"
	admissionSignalsQueueWait = (5*time.Hour + 47*time.Minute + 55*time.Second + time.Hour + 7*time.Minute + 32*time.Second) / 2
	admissionSignalsLastEvent = 20 * time.Minute
	admissionSignalsKeptSince = 8 * time.Hour
	queueLimitLow             = 1.0
	queueLimitLower           = 2.0
	queueLimitRaised          = 4.0
	queueLimitRefused         = 200.0
	killsLimit                = 5.0
	killsLimitRefused         = 2.5
	refusalsLimitRefused      = 3.0
)

// The real broker supplies both Force authorization and the own-project daemon identity that
// publishes decisions. The shared admission rig supplies lifecycle operations and actual
// shimwire claimants, but not its controlled signal callback. GitHub's recorded timeline is
// the input to the production queue collector, LiveSignals, settings API and change record.
type admissionSignalsLive struct {
	*admissionProject
	broker                     *dispatchBrokerRig
	rank                       *rankBoardRig
	proxy                      *rankProxy
	legion, evidence, queueAPI string
	forceToken, ordinaryToken  string
	states                     int
	reopenMark                 int
	created                    map[string]scratchIssue
	// ended is each claimant whose issue a person ended (endByPerson), its connection closed and
	// its session kept: a re-admitted run's launch resumes that session (readmittedArchitect).
	ended                      map[claim.Token]*stepClaimant
	promptMu                   sync.Mutex
	prompts                    map[claim.Token][]shimwire.Prompt
	pods                       *signalsPodRuntime
	idleIssue                  string
	returning, holder, forced  scratchIssue
	ordinary, urgent, reopened scratchIssue
	unfinishedDependency       scratchIssue
	prerequisite               scratchIssue
	architectClaim, planner    *stepClaimant
	implementer                *stepClaimant
	returnPermit               record.RunPermit
}

// The shared release runtime models clean issue pods. Assign each simulated launch its own
// claim's Sandbox locator under one lock; a global FIFO script would race concurrent roles.
type signalsPodRuntime struct {
	*releaseRuntime
	launches sync.Mutex
}

func (r *signalsPodRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.launches.Lock()
	defer r.launches.Unlock()
	r.ScriptPodRepository(spec.Claim, spec.Repository.String())
	r.ScriptSpawn(fake.SpawnResult{Locator: admissionPodLocator(spec.Claim, sandbox.SandboxName(spec.Claim), spec.Generation)})
	return r.Runtime.Spawn(ctx, spec)
}

func (r *signalsPodRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.launches.Lock()
	defer r.launches.Unlock()
	r.ScriptPodRepository(spec.Claim, spec.Repository.String())
	r.ScriptResume(fake.SpawnResult{Locator: admissionPodLocator(spec.Claim, sandbox.SandboxName(spec.Claim), spec.Generation)})
	return r.Runtime.Resume(ctx, previous, spec)
}

func TestAdmissionSignalsLive(t *testing.T) {
	// Not parallel: the script supplies one private broker and one evidence directory.
	r := newAdmissionSignalsLive(t)
	for _, row := range []struct {
		name string
		run  func()
	}{
		{"new-rank", r.newRank},
		{"limit-breach", r.limitBreach},
		{"return-after-restart", r.returnAfterRestart},
		{"continued-transition", r.continuedTransition},
		{"architect-reopen", r.architectReopen},
		{"force-scope", r.forceScope},
		{"force-ineligible", r.forceIneligible},
		{"rank-current", r.rankIsCurrent},
		{"settings", r.settings},
	} {
		if !t.Run(row.name, func(t *testing.T) {
			// The running stack belongs to the parent test; assertions belong to this row.
			before := r.t
			r.t = t
			defer func() { r.t = before }()
			r.step(row.name, row.run)
		}) {
			t.Fatalf("FAIL %s: see the row's task, state and Dispatch evidence", row.name)
		}
	}
}

func newAdmissionSignalsLive(t *testing.T) *admissionSignalsLive {
	t.Helper()
	for _, name := range []string{liveNATSURLEnv, testbuild.RootEnv, admissionDispatchBinaryEnv, "LEGION_TEST_PG_DSN", "BROKER_TEST_DATABASE_URL"} {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is required; invoke scripts/e2e/admission-signals.sh", name)
		}
	}
	brokerURL := os.Getenv(liveNATSURLEnv)
	trace := admissionTrace(t, "signals")
	b := newDispatchBrokerRigWithSettings(t, time.Hour, brokerURL, true)
	b.call(http.MethodPut, "/api/v1/projects/"+rigP+"/default-repository", true, map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	h := existingProjectRigOn(t, b.dispatch, brokerURL, rigP, admissionSignalsCap)
	h.cfg.DispatchURL, h.cfg.DispatchTokenFile, h.cfg.DispatchTokenBroker = b.url, "", true
	h.cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	h.cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 24 * 60}
	r := &admissionSignalsLive{admissionProject: admissionProjectOn(t, b.dispatch, brokerURL, trace, h), broker: b, created: map[string]scratchIssue{},
		ended: map[claim.Token]*stepClaimant{}}
	// Each row runs as a subtest of t: the daemon a row restarts and each pane a row dials, the
	// planner's turn open across rows among them, stay up until t ends (stackTest).
	r.root = t
	r.prompts = map[claim.Token][]shimwire.Prompt{}
	observePrompt := r.promptRead
	r.promptRead = func(token claim.Token, prompt shimwire.Prompt) {
		observePrompt(token, prompt)
		r.promptMu.Lock()
		r.prompts[token] = append(r.prompts[token], prompt)
		r.promptMu.Unlock()
	}
	r.evidence = os.Getenv(admissionEvidenceEnv)
	r.legion = os.Getenv(admissionCurrentBinaryEnv)
	if r.legion == "" {
		r.legion = buildProofLegion(t, os.Getenv(testbuild.RootEnv), t.TempDir())
	}
	p := &deliveryRankProof{liveProof: liveProof{t: t}, root: os.Getenv(testbuild.RootEnv), broker: brokerURL}
	r.rank = p.withBoard(b.dispatch)
	r.proxy = newRankProxy(t, b.url, nil)
	// A transparent rank-answer hold is also a real origin of this isolated Dispatch. No
	// reply is replaced; DPoP still proves the daemon credential and the actual caller origin.
	b.dispatch.stop()
	b.dispatch.env = append(b.dispatch.env, "DISPATCH_PROOF_ORIGINS="+r.proxy.url)
	b.dispatch.start()
	r.cfg.DispatchURL = r.proxy.url
	if _, err := r.rank.pool.Exec(t.Context(), `insert into project_rank_orders(project_key, rank_order) values ($1, $2)
		on conflict(project_key) do update set rank_order = excluded.rank_order`, rigP, rankBoard); err != nil {
		t.Fatal(err)
	}
	r.seedQueue()
	subject, _ := b.daemonSubject()
	environ := append(os.Environ(), cipherclient.BrokerURLVar+"="+b.broker.URL,
		cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar+"="+subject)
	base := r.tune
	r.tune = func(o *overrides) {
		base(o)
		o.environ = environ
		o.githubAPI = r.queueAPI
		r.pods = &signalsPodRuntime{releaseRuntime: &releaseRuntime{Runtime: r.rt, image: runtime.PodImageConfigured}}
		if r.idleIssue != "" {
			r.pods.sandboxName = sandbox.SandboxName(r.tokenOf(r.idleIssue, claim.RoleArchitect))
			r.rt.ScriptIssuePod(r.idleIssue, "signals-pod")
			for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
				r.rt.ScriptPodRepository(r.tokenOf(r.idleIssue, role), liveRepo)
			}
		}
		o.runtime = fakeRuntime(r.pods, r.built).runtime
		o.clock = supervise.RealClock{}
		o.idleTick, o.outboxSweep = 100*time.Millisecond, 100*time.Millisecond
	}
	r.bootProof()
	t.Cleanup(func() { r.d.stop() })
	b.call(http.MethodPut, "/api/v2/projects/"+rigP+"/legion/daemon", true, map[string]any{"state_url": r.d.base}, http.StatusOK, nil)
	// Mint through the real permission-delegation route, not a seeded accepted request.
	for _, credential := range []struct {
		name   string
		scopes []string
		into   *string
	}{{"signals-force", []string{"force-start"}, &r.forceToken}, {"signals-ordinary", []string{"person"}, &r.ordinaryToken}} {
		var minted struct {
			Token string `json:"token"`
		}
		b.call(http.MethodPost, "/api/v1/me/agent-tokens", true, map[string]any{"name": credential.name, "scopes": credential.scopes}, http.StatusCreated, &minted)
		if minted.Token == "" {
			t.Fatal("Dispatch minted no private credential")
		}
		*credential.into = minted.Token
	}
	return r
}

func (r *admissionSignalsLive) seedQueue() {
	t := r.t
	recorded, err := os.ReadFile(filepath.Join(os.Getenv(testbuild.RootEnv), "packages/daemon/internal/daemon/testdata/queue", admissionSignalsTimeline))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	timeline := shiftTimeline(t, recorded, now.Add(-admissionSignalsLastEvent))
	var items []json.RawMessage
	if err := json.Unmarshal(timeline, &items); err != nil {
		t.Fatal(err)
	}
	events, err := parseQueueTimeline(admissionSignalsQueuePull, items)
	if err != nil || len(events) == 0 {
		t.Fatalf("recorded queue events: %v %v", events, err)
	}
	r.trace.put("github-queue-source", map[string]any{"fixture": admissionSignalsTimeline, "events": events})
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.BeginSignalInput(ctx, tx, r.cfg.Project, signals.Queue, now.Add(-admissionSignalsKeptSince)); err != nil {
			return err
		}
		return r.records.KeepQueueEvents(ctx, tx, r.cfg.Project, events[:1], now)
	}); err != nil {
		t.Fatal(err)
	}
	r.queueAPI = admissionSignalsGitHub(t, timeline, r.github.url)
}

// shiftTimeline moves only the clock, preserving the recording's identities, order and waits.
func shiftTimeline(t *testing.T, recorded []byte, last time.Time) []byte {
	t.Helper()
	var items []map[string]any
	if err := json.Unmarshal(recorded, &items); err != nil {
		t.Fatal(err)
	}
	var latest time.Time
	for _, item := range items {
		if created, ok := item["created_at"].(string); ok {
			at, err := time.Parse(time.RFC3339, created)
			if err != nil {
				t.Fatal(err)
			}
			if at.After(latest) {
				latest = at
			}
		}
	}
	offset := last.Sub(latest)
	for _, item := range items {
		if created, ok := item["created_at"].(string); ok {
			at, _ := time.Parse(time.RFC3339, created)
			item["created_at"] = at.Add(offset).UTC().Format(time.RFC3339)
		}
	}
	moved, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	return moved
}

// Queue reads use the recorded source. Every other GitHub call goes to the shared lifecycle
// fixture, including real phase transitions' pull-request reads. Nothing reaches github.com.
func admissionSignalsGitHub(t *testing.T, timeline []byte, fallback string) string {
	t.Helper()
	upstream, err := url.Parse(fallback)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == fmt.Sprintf("/repos/%s/issues/%d/timeline", admissionSignalsQueueRepo, admissionSignalsQueuePull) {
			_, _ = w.Write(timeline)
			return
		}
		if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if bytes.Contains(body, []byte("mergeQueue")) {
				_, _ = io.WriteString(w, `{"data":{"repository":{"mergeQueue":null}}}`)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		proxy.ServeHTTP(w, req)
	}})
}

func (r *admissionSignalsLive) file(title, parent string) scratchIssue {
	issue := r.admissionProject.file(title, parent)
	r.created[issue.Key] = issue
	return issue
}

func (r *admissionSignalsLive) state(label string, want func(api.State) bool) api.State {
	r.t.Helper()
	admissionWait(r.t, label, func() bool { return want(r.d.state()) })
	stdout, stderr, err := r.run("state", "--json")
	if err != nil {
		r.t.Fatalf("legion state: %v %s", err, stderr)
	}
	var state api.State
	if err := json.Unmarshal([]byte(stdout), &state); err != nil {
		r.t.Fatal(err)
	}
	if !want(state) {
		r.t.Fatalf("CLI state changed before %s: active=%v rank=%+v", label, state.Admission.Active, state.Admission.Rank)
	}
	r.states++
	if r.evidence != "" {
		if err := os.WriteFile(filepath.Join(r.evidence, fmt.Sprintf("state-%02d.json", r.states)), []byte(stdout+"\n"), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	r.trace.put("consumer-state", map[string]any{"label": label, "state": state})
	return state
}

func (r *admissionSignalsLive) run(args ...string) (string, string, error) {
	r.t.Helper()
	cmd := exec.Command(r.legion, append(args, "--port", strconv.Itoa(r.cfg.Port))...)
	cmd.Dir = r.t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.t.TempDir()}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()), err
}

func (r *admissionSignalsLive) signals(action string, flags ...string) (string, error) {
	args := append([]string{"project", "signals", action, "--operator-token-file", r.cfg.OperatorTokenFile}, flags...)
	out, stderr, err := r.run(args...)
	answer := strings.TrimSpace(out + "\n" + stderr)
	r.note("legion project signals %s %v: %s", action, flags, answer)
	return answer, err
}

func (r *admissionSignalsLive) mustSignals(action string, flags ...string) {
	r.t.Helper()
	if out, err := r.signals(action, flags...); err != nil {
		r.t.Fatalf("signals %s: %v %s", action, err, out)
	}
}

func (r *admissionSignalsLive) limit(value float64, reason string) {
	r.mustSignals("set-limit", "--signal", signals.Queue, "--limit", strconv.FormatFloat(value, 'g', -1, 64), "--reason", reason)
	r.state(reason, func(s api.State) bool {
		q := seriesOf(r.t, s, signals.Queue, "")
		return q.Limit != nil && *q.Limit == value && q.Holds == (s.Admission.Signals.On && value <= admissionSignalsQueueWait.Hours())
	})
}

func seriesOf(t *testing.T, state api.State, signal, part string) store.SignalSeriesReading {
	t.Helper()
	if state.Admission.Signals != nil {
		for _, series := range state.Admission.Signals.Series {
			if series.Signal == signal && (series.Part == nil && part == "" || series.Part != nil && *series.Part == part) {
				return series
			}
		}
	}
	t.Fatalf("state has no signal series %s/%s", signal, part)
	return store.SignalSeriesReading{}
}

func changesOf(state api.State, what store.SignalChangeKind, signal string) []store.SignalChange {
	var entries []store.SignalChange
	for _, entry := range slices.Backward(state.Admission.SignalChanges) {
		if entry.What == what && (entry.Signal == nil && signal == "" || entry.Signal != nil && *entry.Signal == signal) {
			entries = append(entries, entry)
		}
	}
	return entries
}

func (r *admissionSignalsLive) queueReads(q store.SignalSeriesReading) bool {
	return q.Value != nil && math.Abs(*q.Value-admissionSignalsQueueWait.Hours()) < 1e-9
}

func (r *admissionSignalsLive) current(label string) api.State {
	return r.state(label, func(s api.State) bool {
		return s.Admission.Rank != nil && s.Admission.Rank.ReadAt != nil && s.Admission.Rank.Unread == nil
	})
}

func (r *admissionSignalsLive) decision(label string) record.RankDecision {
	r.t.Helper()
	s := r.current(label)
	got, err := store.ReadOnly(r.t.Context(), r.st.Pool(), "read actual stored Dispatch rank", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return r.records.RankState(ctx, tx, r.cfg.Project)
	})
	if err != nil || got.Decision == nil || got.Unread != nil || !got.Decision.ReadAt.Equal(*s.Admission.Rank.ReadAt) {
		r.t.Fatalf("stored current decision: %+v %v", got, err)
	}
	// Compare the persisted bands with the unmodified real server response, not a second ranker.
	found := false
	for _, exchange := range r.proxy.exchanges() {
		var wire record.RankDecision
		if exchange.status == http.StatusOK && json.Unmarshal(exchange.body, &wire) == nil && wire.ReadAt.Equal(got.Decision.ReadAt) {
			if !reflect.DeepEqual(wire.Bands, got.Decision.Bands) {
				r.t.Fatal("stored rank differs from Dispatch's actual answer")
			}
			found = true
		}
	}
	if !found {
		r.t.Fatal("stored rank has no actual Dispatch response")
	}
	r.trace.put("dispatch-rank-decision", got.Decision)
	return *got.Decision
}

func (r *admissionSignalsLive) start(issue scratchIssue) *stepClaimant {
	r.todo(issue)
	c := r.architect(issue)
	r.delivered(c)
	return c
}

// delivered correlates the protocol observation with the durable phase entry and the run and
// entry the claim's stored row serves, read as production reads them (Store.ReadClaim,
// supervise.Claim.ServingAt at the issue's run and phase). That answer counts only where the store
// holds the confirmation it rests on: the pending delivery a turn confirmed, which must be the
// prompt's own delivery, or the run and entry the end of a confirmed turn retired onto the claim.
// ServingAt's fallback to a held task no turn confirmed never counts. The shared claimant waits
// for taskConfirmedApplied, not just an outbox enqueue.
func (r *admissionSignalsLive) delivered(c *stepClaimant) {
	r.t.Helper()
	var issue record.Issue
	var held supervise.Claim
	var run uint64
	var entry int64
	var task, source string
	var applied int
	var delivered shimwire.Prompt
	admissionWait(r.t, "confirmed phase entry delivery to "+string(c.token), func() bool {
		issue = recordOf(r.t, r.st.Pool(), r.records, c.issue)
		if !record.Continues(issue) {
			r.t.Fatalf("%s holds no live permit: %+v", c.issue, issue.RunPermit)
		}
		var found bool
		var err error
		if held, found, err = r.st.ReadClaim(r.t.Context(), c.token); err != nil || !found {
			return false
		}
		run, entry = held.ServingAt(issue.Generation, issue.Phase)
		if run != issue.RunPermit.Generation || entry <= 0 {
			return false
		}
		p := held.Pending
		current := p != nil && !p.ConfirmedAt.IsZero() && p.Generation == run && p.Entry == entry
		retired := held.ServingGeneration == run && held.ServedEntry == entry
		if !current && !retired {
			return false
		}
		if err := r.st.Pool().QueryRow(r.t.Context(), `select entry_task from phases where issue = $1 and role = $2 and entry = $3`,
			c.issue, c.role, entry).Scan(&task); err != nil || task == "" {
			return false
		}
		r.promptMu.Lock()
		defer r.promptMu.Unlock()
		for _, prompt := range slices.Backward(r.prompts[c.token]) {
			ownDelivery := current && prompt.DeliveryID == p.ID
			if prompt.DeliveryID == "" || !strings.Contains(prompt.Message, task) || !(ownDelivery || retired) {
				continue
			}
			if n, failed := r.confirmations.read(c.token, prompt.DeliveryID); n > 0 && failed == nil {
				delivered, applied, source = prompt, n, "retired"
				if ownDelivery {
					source = "pending"
				}
				return true
			}
		}
		return false
	})
	var pending map[string]any
	if p := held.Pending; p != nil {
		pending = map[string]any{"delivery": p.ID, "generation": p.Generation, "entry": p.Entry, "confirmed": p.ConfirmedAt}
	}
	r.trace.put("delivered-task-entry", map[string]any{"issue": c.issue, "claim": c.token, "role": c.role, "phase": issue.Phase,
		"entry": entry, "task": task, "permit": r.permit(c.issue), "run": run, "source": source, "applied": applied,
		"pending": pending, "retired": map[string]any{"generation": held.ServingGeneration, "entry": held.ServedEntry},
		"delivery": delivered.DeliveryID, "prompt": delivered.Message})
}

func (r *admissionSignalsLive) takeTask(role claim.Role) *stepClaimant {
	c := r.take(role)
	r.delivered(c)
	return c
}

func (r *admissionSignalsLive) endByPerson(issue scratchIssue) {
	r.admissionProject.endByPerson(issue)
	for token, c := range r.claims {
		if c.issue == issue.Key {
			c.closeConn()
			delete(r.claims, token)
			r.ended[token] = c
		}
	}
}

// readmittedArchitect is issue's architect once admission starts the issue again after a person
// ended it (endByPerson): the daemon's launch resumes the session that architect ran in, so the
// pane of that session comes up on it (attach) and works the new start's task alone. A pane of a
// new session is refused (Worker respawn must resume the same agent session). An issue nobody
// ended has no such pane, and its architect comes up as any first one does (architect).
func (r *admissionSignalsLive) readmittedArchitect(issue scratchIssue) *stepClaimant {
	r.t.Helper()
	token := r.tokenOf(issue.Key, claim.RoleArchitect)
	c, ok := r.ended[token]
	if !ok {
		return r.architect(issue)
	}
	r.on(issue.Key)
	delete(r.ended, token)
	before := c.workedAlone()
	c.attach(lastLaunch(r.t, r.rt, token))
	r.claims[token] = c
	c.awaitAlone(before + 1)
	return c
}

// launchChanged says whether the daemon's latest launch of c's claim carries a boot token c's pane
// does not: a launch since the pane last came up (attach).
func (r *admissionSignalsLive) launchChanged(c *stepClaimant) bool {
	calls := r.rt.Calls()
	for i := len(calls) - 1; i >= 0; i-- {
		if call := calls[i]; (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == c.token {
			return call.Spec.BootToken != c.bootToken
		}
	}
	return false
}

func (r *admissionSignalsLive) restartReal() {
	r.d.stop()
	rebindHeldPorts(r.stackTest(), &r.cfg)
	r.bootProof()
	for token, c := range r.claims {
		state := r.d.claim(token)
		if state.State == string(supervise.StateSuspended) || state.State == string(supervise.StateRetired) {
			continue
		}
		c.reconnect()
	}
	r.broker.call(http.MethodPut, "/api/v2/projects/"+rigP+"/legion/daemon", true, map[string]any{"state_url": r.d.base}, http.StatusOK, nil)
}

func (r *admissionSignalsLive) idleRelease(c *stepClaimant) {
	r.t.Helper()
	r.idleIssue = c.issue
	r.pods.mu.Lock()
	r.pods.sandboxName = sandbox.SandboxName(c.token)
	r.pods.mu.Unlock()
	before := len(r.pods.teardownsAsked())
	admissionWait(r.t, "the real idle producer releases "+c.issue, func() bool {
		_, err := r.st.Pool().Exec(r.t.Context(), `update claims set updated_at = now() - interval '30 minutes',
			activity_at = now() - interval '25 minutes', activity_background = false, activity_kinds = '',
			activity_next_reminder_at = null where issue = $1`, c.issue)
		if err != nil {
			r.t.Fatal(err)
		}
		_, err = r.st.Pool().Exec(r.t.Context(), `insert into listener_reports(project, ready_at) values ($1, now())
			on conflict(project) do update set ready_at = excluded.ready_at`, r.project)
		if err != nil {
			r.t.Fatal(err)
		}
		state := r.d.claim(c.token)
		var marked bool
		if err := r.st.Pool().QueryRow(r.t.Context(), `select exists(select 1 from issue_releases where issue = $1)`, c.issue).Scan(&marked); err != nil {
			r.t.Fatal(err)
		}
		return state.State == string(supervise.StateSuspended) && state.SuspendedBy == string(supervise.SuspendedByReleased) && !marked
	})
	if !slices.Contains(r.pods.teardownsAsked()[before:], "ReleaseIssue") {
		r.t.Fatal("idle release never reached the runtime teardown")
	}
	r.trace.put("idle-released", map[string]any{"issue": c.issue, "claim": c.token, "permit": r.permit(c.issue)})
}

func (r *admissionSignalsLive) resumeReleased(c *stepClaimant) {
	state := r.d.claim(c.token)
	if state.State == string(supervise.StateSuspended) && state.SuspendedBy == string(supervise.SuspendedByReleased) {
		code, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(c.token)+"/resume", nil, true)
		if code != http.StatusOK && code != http.StatusAccepted {
			r.t.Fatalf("resume released claim: %d %s", code, body)
		}
		admissionWait(r.t, "a new runtime launch for "+string(c.token), func() bool {
			r.panesComeUp(c.issue, c.token)
			return r.launchChanged(c)
		})
	}
	if r.launchChanged(c) {
		c.attach(lastLaunch(r.t, r.rt, c.token))
	}
}

// panesComeUp is each pane of issue the rig holds, but except's, coming up on the daemon's own
// relaunch of it, as the process a real issue pod starts registers at once. The daemon resumes a
// role an idle release suspended by rule once it owes that role a delivery, as an implementer's
// completion owes its architect a notice, and the pod starts no other role until the one it
// started last has loaded (supervise's pod-start gate: podLoadSettle after its registration,
// podLoadBound without one). So every wait for a launch in the pod brings such panes up, whichever
// role the pod starts first.
func (r *admissionSignalsLive) panesComeUp(issue string, except claim.Token) {
	r.t.Helper()
	for token, c := range r.claims {
		if c.issue == issue && token != except && r.launchChanged(c) {
			c.attach(lastLaunch(r.t, r.rt, token))
		}
	}
}

// launchedBeside waits for the daemon's launch of role's claim on the walk's issue while the
// issue's other panes come up (panesComeUp).
func (r *admissionSignalsLive) launchedBeside(role claim.Role) {
	r.t.Helper()
	token := r.tokenOf(r.key, role)
	admissionWait(r.t, "the daemon's launch of "+string(token), func() bool {
		r.panesComeUp(r.key, token)
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
	})
}

// cameBack waits until c's pane is up on the daemon's own latest launch of it (panesComeUp).
func (r *admissionSignalsLive) cameBack(c *stepClaimant) {
	r.t.Helper()
	admissionWait(r.t, "the daemon's own relaunch of "+string(c.token)+" up", func() bool {
		r.panesComeUp(c.issue, "")
		return !r.launchChanged(c) && supervise.SaidReady(supervise.ClaimState(r.d.claim(c.token).State))
	})
}

func (r *admissionSignalsLive) assertHeld(keys ...string) {
	r.t.Helper()
	until := time.Now().Add(liveSettle)
	for {
		r.forbidden(keys...)
		if !time.Now().Before(until) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (r *admissionSignalsLive) newRank() {
	s := r.state("recorded queue, fresh settings", func(s api.State) bool {
		return s.Admission.Signals != nil && r.queueReads(seriesOf(r.t, s, signals.Queue, ""))
	})
	if s.Admission.Signals.On || s.Admission.Signals.Switch != nil || len(s.Admission.Active) != 0 || len(s.Admission.Signals.Series) != len(signals.Names()) {
		r.t.Fatal("fresh settings are not off, empty and complete")
	}
	for _, series := range s.Admission.Signals.Series {
		if series.Limit != nil || series.LimitSet != nil || series.Holds {
			r.t.Fatalf("fresh series has settings: %+v", series)
		}
	}
	occupant := r.file("Atlas occupancy", "")
	r.start(occupant)
	borrower := r.file("Birch prerequisite", "")
	lender := r.file("Cedar dependent", "")
	middle := r.file("Dogwood independent", "")
	urgent := r.file("Elm numeric classification", "")
	r.patch(borrower.Key, map[string]any{"priority": 3})
	r.patch(urgent.Key, map[string]any{"priority": 0})
	r.patch(lender.Key, map[string]any{"blocked_by": []string{borrower.Key}, "rank": map[string]string{"before": borrower.Key}})
	r.patch(middle.Key, map[string]any{"rank": map[string]string{"before": borrower.Key}})
	r.patch(urgent.Key, map[string]any{"rank": map[string]string{"before": borrower.Key}})
	for _, issue := range []scratchIssue{lender, borrower, middle, urgent} {
		r.todo(issue)
	}
	r.state("all rank contenders wait", func(s api.State) bool {
		return len(s.Admission.Waiting) == 4 && slices.Equal(blockedBy(s, lender.Key), []string{borrower.Key})
	})
	d := r.decision("inherited effective rank")
	if d.Setting != record.BoardRankAlone || d.First != borrower.Key {
		r.t.Fatalf("actual Dispatch first = %s, want inherited prerequisite %s: %+v", d.First, borrower.Key, d)
	}
	s = r.d.state()
	if !(s.Issues[urgent.Key].Rank < s.Issues[borrower.Key].Rank) || s.Issues[borrower.Key].Priority == nil || record.Priority(*s.Issues[borrower.Key].Priority) != record.P3 || s.Issues[urgent.Key].Priority == nil || record.Priority(*s.Issues[urgent.Key].Priority) != record.P0 {
		r.t.Fatal("numeric/own-rank disagreement was not constructed")
	}
	r.assertHeld(borrower.Key, lender.Key, middle.Key, urgent.Key)
	r.endByPerson(occupant)
	// Each release gives the next ranked ordinary run its actual architect task. The P0
	// contender is last, despite its numeric classification and better own rank than Birch.
	for _, issue := range []scratchIssue{borrower, lender, middle, urgent} {
		r.architect(issue)
		r.delivered(r.worker(claim.RoleArchitect))
		r.snapshot("ordinary rank winner "+issue.Key, issue.Key)
		if issue.Key != urgent.Key {
			r.endByPerson(issue)
		}
	}
	r.returning = urgent
	r.architectClaim = r.worker(claim.RoleArchitect)
	r.gate(urgent, r.architectClaim, false)
	// The planner's turn stays open, as a real agent's does, while its run waits on the
	// prerequisite limitBreach gives it; it completes inside this turn in returnAfterRestart.
	r.planner = r.takeTask(claim.RolePlanner)
	r.returnPermit = r.permit(urgent.Key)
}

func (r *admissionSignalsLive) limitBreach() {
	r.limit(queueLimitLow, "recorded queue limit")
	r.mustSignals("on", "--reason", "bind ordinary new runs to recorded queue waits")
	r.state("binding queue", func(s api.State) bool {
		q := seriesOf(r.t, s, signals.Queue, "")
		return q.Holds && q.Since != nil && r.queueReads(q)
	})
	r.ordinary, r.urgent = r.file("Fir ordinary candidate", ""), r.file("Ginkgo P0 candidate", "")
	r.patch(r.urgent.Key, map[string]any{"priority": 0})
	r.todo(r.ordinary)
	r.todo(r.urgent)
	// A real unfinished Dispatch prerequisite of the started run gives back the only active row
	// (blockers.waitsOf), so capacity cannot mask a P0 bypass.
	r.prerequisite = r.board.create(asPerson, "Hazel external obligation", map[string]any{"force": true})
	r.patch(r.prerequisite.Key, map[string]any{"status": "in_progress"})
	r.patch(r.returning.Key, map[string]any{"blocked_by": []string{r.prerequisite.Key}})
	r.snapshot("signal holds with genuinely free capacity")
	for _, limit := range []float64{queueLimitLow, queueLimitLower, admissionSignalsQueueWait.Hours()} {
		r.limit(limit, "binding queue boundary "+strconv.FormatFloat(limit, 'g', -1, 64))
		for _, issue := range []scratchIssue{r.ordinary, r.urgent} {
			r.awaitHeldLog(issue.Key, limit)
		}
		r.assertHeld(r.ordinary.Key, r.urgent.Key)
	}
	text, stderr, err := r.run("state")
	if err != nil || !strings.Contains(text, "queue") {
		r.t.Fatalf("text state omits queue: %v %s %s", err, text, stderr)
	}
	r.limit(queueLimitLow, "keep queue binding through continuations")
}

func (r *admissionSignalsLive) awaitHeldLog(issue string, limit float64) {
	r.t.Helper()
	admissionWait(r.t, "signal/value/limit log for "+issue, func() bool {
		for line := range strings.Lines(r.logs.String()) {
			var row map[string]any
			if json.Unmarshal([]byte(line), &row) == nil && row["msg"] == admit.SignalHeldStartLine && row["issue"] == issue && row["signal"] == signals.Queue && row["limit"] == limit {
				value, ok := row["value"].(float64)
				if !ok || math.Abs(value-admissionSignalsQueueWait.Hours()) > 1e-9 {
					r.t.Fatalf("held-start log has wrong recorded queue value: %v", row)
				}
				r.trace.put("signal-held-start", row)
				return true
			}
		}
		return false
	})
}

func (r *admissionSignalsLive) returnAfterRestart() {
	// The planner completes while its run waits. The implementer start that completion owes
	// waits for the run's slot and holds no pod (store's slotWaitingStart).
	r.on(r.returning.Key)
	r.finish(r.planner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	r.snapshot("unfinished prerequisite still reserves no capacity")
	r.keepsPermit(r.returning.Key, r.returnPermit)
	r.idleRelease(r.planner)
	r.restartReal()
	r.state("restarted while prerequisite remains unresolved", func(s api.State) bool {
		return s.Issues[r.returning.Key].Slot == nil && slices.Equal(blockedBy(s, r.returning.Key), []string{r.prerequisite.Key}) && seriesOf(r.t, s, signals.Queue, "").Holds
	})
	r.keepsPermit(r.returning.Key, r.returnPermit)
	r.holder = r.file("Ivy full ceiling", "")
	r.todo(r.holder)
	r.force(r.holder, "started", "")
	r.architect(r.holder)
	r.delivered(r.worker(claim.RoleArchitect))
	r.snapshot("ceiling full before prerequisite resolution", r.holder.Key)
	mark := len(r.rt.Calls())
	done := r.patch(r.prerequisite.Key, map[string]any{"status": "done"})
	r.snapshot("prerequisite resolution returns above ceiling", r.returning.Key, r.holder.Key)
	r.samePass(r.returning.Key, r.applied(r.prerequisite.Key, done.LastSeq))
	// The return delivers the implementer task the completion owed, so that claim's launch must
	// follow the resolution; the shared launch wait (awaitLaunch) accepts a launch of any time.
	token := r.tokenOf(r.returning.Key, claim.RoleImplementer)
	admissionWait(r.t, "the returning task launches "+string(token), func() bool {
		return slices.ContainsFunc(r.rt.Calls()[mark:], func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
	})
	r.on(r.returning.Key)
	r.implementer = r.takeTask(claim.RoleImplementer)
	r.keepsPermit(r.returning.Key, r.returnPermit)
	r.assertHeld(r.ordinary.Key, r.urgent.Key)
}

func (r *admissionSignalsLive) continuedTransition() {
	r.on(r.returning.Key)
	imp := r.implementer
	r.keepsPermit(r.returning.Key, r.returnPermit)
	r.github.open(claim.IssueBranch(r.returning.Key), r.number)
	r.finish(imp, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	r.launchedBeside(claim.RoleTester)
	tester := r.takeTask(claim.RoleTester)
	r.finish(tester, "test", testCompletion, phase.Reviewing)
	r.launchedBeside(claim.RoleReviewer)
	reviewer := r.takeTask(claim.RoleReviewer)
	reviewer.endTurn()
	r.approve(reviewer, r.number)
	r.waitPhase(phase.Accepting)
	// The idle release suspended the architect too, and the implementer's completion owed it a
	// notice, so the daemon resumed it by rule; its API act waits for its pane on that launch.
	r.cameBack(r.architectClaim)
	code, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{GrantID: r.architectClaim.grant(), Issue: r.returning.Key, To: phase.Implementing, Reason: "Acceptance requires a second invariant."}, false)
	if code != http.StatusOK {
		r.t.Fatalf("send-back: %d %s", code, body)
	}
	r.waitPhase(phase.Implementing)
	imp = r.takeTask(claim.RoleImplementer)
	imp.endTurn()
	r.keepsPermit(r.returning.Key, r.returnPermit)
	r.idleRelease(imp)
	r.resumeReleased(imp)
	imp = r.takeTask(claim.RoleImplementer)
	imp.endTurn()
	r.keepsPermit(r.returning.Key, r.returnPermit)
	r.snapshot("send-back, next phase and recreated claim keep one permit", r.returning.Key, r.holder.Key)
	r.assertHeld(r.ordinary.Key, r.urgent.Key)
}

func (r *admissionSignalsLive) architectReopen() {
	r.reopened = r.file("Juniper design only", "")
	r.todo(r.reopened)
	r.force(r.reopened, "started", "")
	arch := r.architect(r.reopened)
	r.delivered(arch)
	permit := r.permit(r.reopened.Key)
	var phaseWorkers int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from phases where issue = $1 and role <> 'architect' and entry > 0`, r.reopened.Key).Scan(&phaseWorkers); err != nil || phaseWorkers != 0 {
		r.t.Fatalf("architect-only premise: %d phase tasks, %v", phaseWorkers, err)
	}
	ask := r.question(arch, r.reopened.Key)
	r.waitingForPerson(r.reopened.Key)
	r.snapshot("architect wait releases only its own capacity", r.returning.Key, r.holder.Key)
	before := arch.workedAlone()
	dispatchCall(r.t, r.broker.dispatch.base, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Use the approved region.", "expected_edited_at": nil}, nil)
	r.board.quiet(r.reopened.Key)
	arch.awaitAlone(before + 1)
	r.delivered(arch)
	r.keepsPermit(r.reopened.Key, permit)
	r.snapshot("architect design returns above ceiling", r.returning.Key, r.holder.Key, r.reopened.Key)
	r.endByPerson(r.reopened)
	r.reopenMark = len(r.rt.Calls())
	r.todo(r.reopened)
	r.state("reopened generation needs fresh admission", func(s api.State) bool {
		return s.Issues[r.reopened.Key].Generation > permit.Generation && slices.Contains(s.Admission.Waiting, r.reopened.Key)
	})
	until := time.Now().Add(liveSettle)
	for {
		r.noReopenedStart(r.reopenMark)
		if !time.Now().Before(until) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (r *admissionSignalsLive) noReopenedStart(mark int) {
	r.t.Helper()
	issue := recordOf(r.t, r.st.Pool(), r.records, r.reopened.Key)
	if record.Continues(issue) || issue.RunPermit != nil || r.d.state().Issues[issue.Key].Slot != nil {
		r.t.Fatalf("reopened run inherited permission: %+v", issue.RunPermit)
	}
	for _, call := range r.rt.Calls()[mark:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue.Key {
			r.t.Fatal("reopened run received a runtime task without fresh admission")
		}
	}
}

func (r *admissionSignalsLive) forceAnswer(issue scratchIssue, credential string) (int, []byte) {
	r.t.Helper()
	request, err := http.NewRequestWithContext(r.t.Context(), http.MethodPost, r.broker.dispatch.base+forceStackPath(issue.Key), strings.NewReader("{}"))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+credential)
	request.Header.Set("Idempotency-Key", uuid.NewString())
	response, err := (&http.Client{Timeout: 75 * time.Second}).Do(request)
	if err != nil {
		r.t.Fatal("real Force start request failed (credential withheld)")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return response.StatusCode, body
}

func (r *admissionSignalsLive) force(issue scratchIssue, state, code string) dispatch.ForceStartResult {
	r.t.Helper()
	status, body := r.forceAnswer(issue, r.forceToken)
	var result dispatch.ForceStartResult
	if err := json.Unmarshal(body, &result); err != nil || status != http.StatusCreated || result.State != state || result.Code != code || result.RequestID == "" {
		r.t.Fatalf("real Force start answer: HTTP %d %s (%v), want %s %s", status, body, err, state, code)
	}
	decision, err := store.ReadOnly(r.t.Context(), r.st.Pool(), "read real Force decision", func(ctx context.Context, tx pgx.Tx) (*record.ForceStartDecision, error) {
		return r.records.ForceStartDecision(ctx, tx, result.RequestID)
	})
	if err != nil || decision == nil || !reflect.DeepEqual(decision.Result, result) || decision.Request.CredentialKind != "personal_token" || decision.Request.Actor.ID != r.broker.broker.Operator {
		r.t.Fatalf("Force request/decision correlation: %+v %v", decision, err)
	}
	var stored bool
	if err := r.rank.pool.QueryRow(r.t.Context(), `select exists(select 1 from force_start_requests where request_id = $1 and issue_key = $2)`, result.RequestID, issue.Key).Scan(&stored); err != nil || !stored {
		r.t.Fatalf("Dispatch lost Force request correlation: %t %v", stored, err)
	}
	r.trace.put("real-force-decision", decision)
	if state == "started" {
		permit := r.permit(issue.Key)
		if permit.Source != record.RunPermitForce || permit.Owner != r.broker.broker.Operator || result.Generation == nil || permit.Generation != *result.Generation {
			r.t.Fatalf("Force permit attribution: %+v result %+v", permit, result)
		}
	} else {
		if result.Message == "" {
			r.t.Fatal("Force refusal names no prerequisite")
		}
		r.assertHeld(issue.Key)
	}
	return result
}

func (r *admissionSignalsLive) forceScope() {
	unscoped := r.file("Katsura unscoped request", "")
	r.todo(unscoped)
	status, body := r.forceAnswer(unscoped, r.ordinaryToken)
	if status != http.StatusForbidden || !strings.Contains(string(body), "OAUTH_SCOPE_REQUIRED") {
		r.t.Fatalf("unscoped actual request: %d %s", status, body)
	}
	var requests int
	if err := r.rank.pool.QueryRow(r.t.Context(), `select count(*) from force_start_requests where issue_key = $1`, unscoped.Key).Scan(&requests); err != nil || requests != 0 {
		r.t.Fatalf("unscoped request wrote authorization: %d %v", requests, err)
	}
	r.trace.put("real-force-scope-refusal", jsonAnswer(status, body))
	r.assertHeld(unscoped.Key)
	r.forced = r.file("Larch scoped request", "")
	r.todo(r.forced)
	before := len(r.d.state().Admission.Active)
	r.force(r.forced, "started", "")
	arch := r.architect(r.forced)
	r.delivered(arch)
	s := r.state("authorized Force delivered above ceiling and binding queue", func(s api.State) bool {
		return len(s.Admission.Active) == before+1 && seriesOf(r.t, s, signals.Queue, "").Holds
	})
	if len(s.Admission.Active) <= s.Admission.Cap {
		r.t.Fatal("Force test never exceeded the full ceiling")
	}
	r.assertHeld(r.ordinary.Key, r.urgent.Key)
	r.endByPerson(unscoped)
}

func (r *admissionSignalsLive) forceIneligible() {
	dependency := r.board.create(asPerson, "Maple unresolved obligation", map[string]any{"force": true})
	blocked := r.file("Nettle dependent request", "")
	r.patch(blocked.Key, map[string]any{"blocked_by": []string{dependency.Key}})
	r.todo(blocked)
	// Register the actual, unapproved document through its running architect's grant.
	r.on(r.forced.Key)
	arch := r.worker(claim.RoleArchitect)
	r.board.registerGate(r.forced.Key, r.forced.PrimaryArtifactID, arch.grant)
	child := r.file("Oak closed design request", r.forced.Key)
	r.todo(child)
	r.state("dependency and design gate are recorded", func(s api.State) bool {
		return slices.Contains(blockedBy(s, blocked.Key), dependency.Key) && s.Issues[child.Key].Tree == r.forced.Key
	})
	r.force(blocked, "refused", "FORCE_START_DISPATCH_BLOCKER")
	r.force(child, "refused", "FORCE_START_DESIGN_GATE")
	// The child served only that refusal, and a person ends it: the forced root's end in
	// rank-current would otherwise close a tree that hands its unfinished child to Legion as a root
	// of its own (workflow's linger, admit's readmit), a change of the ranked line's membership
	// landing after that row's ends returned and before its first decision is read.
	r.endByPerson(child)
	r.unfinishedDependency = blocked
}

func (r *admissionSignalsLive) rankIsCurrent() {
	for _, issue := range []scratchIssue{r.returning, r.holder, r.forced} {
		r.endByPerson(issue)
	}
	r.snapshot("capacity restored but queue still binds")
	r.decision("rank before membership changes")
	held := r.proxy.hold(r.t)
	candidate := r.file("Pine new membership", "")
	r.todo(candidate)
	answer := testwait.Receive(r.t, "real Dispatch answer held after membership changed", held.arrived)
	if answer.status != http.StatusOK {
		r.t.Fatalf("real held rank HTTP %d %s", answer.status, answer.body)
	}
	r.trace.put("held-real-rank-answer", json.RawMessage(answer.body))
	r.state("stored decision is not current for new membership", func(s api.State) bool {
		return len(s.Admission.Active) == 0 && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil
	})
	r.limit(queueLimitRaised, "rank alone must hold ordinary admission")
	r.assertHeld(r.ordinary.Key, r.urgent.Key, candidate.Key)
	r.noReopenedStart(r.reopenMark)
	held.open()
	s := r.state("real current answer restores ordinary admission", func(s api.State) bool {
		return len(s.Admission.Active) == 1 && s.Admission.Rank != nil && s.Admission.Rank.Unread == nil
	})
	winner := r.created[s.Admission.Active[0]]
	if winner.Key == "" {
		r.t.Fatal("rank admitted no known ordinary candidate")
	}
	r.architect(winner)
	r.delivered(r.worker(claim.RoleArchitect))
	r.limit(queueLimitLow, "bind queue before restoring settings room")
	r.endByPerson(winner)
	r.snapshot("settings row begins with ceiling room and binding queue")
}

func (r *admissionSignalsLive) signalRecordThrough(id int64) string {
	r.t.Helper()
	var kept string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select coalesce(jsonb_agg(to_jsonb(c) order by id), '[]')::text
		from signal_changes c where project = $1 and id <= $2`, r.cfg.Project, id).Scan(&kept); err != nil {
		r.t.Fatal(err)
	}
	return kept
}

func (r *admissionSignalsLive) settings() {
	before := r.current("ranked ordinary work before limit change")
	decision := r.decision("settings admission order")
	if decision.First == "" {
		r.t.Fatal("settings row has no eligible ordinary work")
	}
	r.limit(queueLimitRaised, "raise queue limit without restart")
	winner := r.created[decision.First]
	r.architect(winner)
	r.delivered(r.worker(claim.RoleArchitect))
	s := r.state("raised limit starts the ranked ordinary winner", func(s api.State) bool { return slices.Equal(s.Admission.Active, []string{winner.Key}) })
	if s.Daemon.Boots != before.Daemon.Boots {
		r.t.Fatal("limit change needed a daemon restart")
	}
	lastEntry := s.Admission.SignalChanges[0].ID
	persisted := r.signalRecordThrough(lastEntry)
	r.restartReal()
	after := r.state("settings survive restart", func(s api.State) bool { return s.Daemon.Boots == before.Daemon.Boots+1 && s.Admission.Signals != nil })
	if !reflect.DeepEqual(s.Admission.Signals.Switch, after.Admission.Signals.Switch) {
		r.t.Fatal("restart changed switch attribution/time")
	}
	for _, name := range signals.Names() {
		part := ""
		if name == signals.Provider {
			part = store.PartHeadroom
		}
		was, now := seriesOf(r.t, s, name, part), seriesOf(r.t, after, name, part)
		if !reflect.DeepEqual(was.Limit, now.Limit) || !reflect.DeepEqual(was.LimitSet, now.LimitSet) {
			r.t.Fatalf("restart changed %s settings", name)
		}
	}
	for _, entry := range s.Admission.SignalChanges {
		i := slices.IndexFunc(after.Admission.SignalChanges, func(e store.SignalChange) bool { return e.ID == entry.ID })
		if i >= 0 && !reflect.DeepEqual(entry, after.Admission.SignalChanges[i]) {
			r.t.Fatalf("restart changed consumer-visible record entry %d", entry.ID)
		}
	}
	// The CLI serves a bounded tail. Check the entire earlier prefix in storage too, so a
	// legitimate new entry cannot hide a lost old entry by pushing it outside that tail.
	if r.signalRecordThrough(lastEntry) != persisted {
		r.t.Fatal("restart changed persisted signal record")
	}
	r.trace.put("persisted-signal-record", json.RawMessage(persisted))
	for _, entry := range after.Admission.SignalChanges {
		if entry.What == store.SignalChangeLimit || entry.What == store.SignalChangeSwitch {
			if entry.SetBy == nil || entry.SetBy.Kind != store.PauseByOperator || entry.At.IsZero() || entry.Reason == nil || *entry.Reason == "" {
				r.t.Fatalf("setting lacks actor/time/reason: %+v", entry)
			}
		}
	}
	r.refuseInvalidLimits()
	r.limit(queueLimitLow, "queue still binds after clearing another limit")
	r.mustSignals("set-limit", "--signal", signals.Kills, "--limit", "5", "--reason", "set memory kill limit")
	r.mustSignals("clear-limit", "--signal", signals.Kills, "--reason", "clear memory kill limit only")
	cleared := r.state("only kill limit cleared", func(s api.State) bool {
		return seriesOf(r.t, s, signals.Kills, "").Limit == nil && seriesOf(r.t, s, signals.Queue, "").Holds
	})
	entries := changesOf(cleared, store.SignalChangeLimit, signals.Kills)
	if len(entries) != 2 || entries[0].Value == nil || *entries[0].Value != killsLimit || entries[1].Value != nil || entries[1].Reason == nil || *entries[1].Reason != "clear memory kill limit only" {
		r.t.Fatalf("clear-limit record: %+v", entries)
	}
	r.mustSignals("off", "--reason", "disable only the measured signal restriction")
	off := r.state("signals off leaves full ceiling intact", func(s api.State) bool {
		return !s.Admission.Signals.On && slices.Equal(s.Admission.Active, []string{winner.Key})
	})
	q := seriesOf(r.t, off, signals.Queue, "")
	if q.Holds || !r.queueReads(q) || q.Limit == nil || *q.Limit > *q.Value {
		r.t.Fatalf("off changed the measured input or its limit: %+v", q)
	}
	// A fresh candidate cannot exploit switch-off to skip the ceiling. A held real rank
	// answer then proves switch-off cannot skip the current-decision barrier either.
	last := r.file("Quince disabled signal", "")
	r.todo(last)
	status, body := r.forceAnswer(last, r.ordinaryToken)
	if status != http.StatusForbidden || !strings.Contains(string(body), "OAUTH_SCOPE_REQUIRED") {
		r.t.Fatalf("signals off removed Force authorization: %d %s", status, body)
	}
	r.force(r.unfinishedDependency, "refused", "FORCE_START_DISPATCH_BLOCKER")
	design := r.file("Redwood disabled-signal design", "")
	r.todo(design)
	r.force(design, "started", "")
	arch := r.architect(design)
	r.delivered(arch)
	r.board.registerGate(design.Key, design.PrimaryArtifactID, arch.grant)
	child := r.file("Spruce disabled-signal gate", design.Key)
	r.todo(child)
	r.force(child, "refused", "FORCE_START_DESIGN_GATE")
	// As in force-ineligible, a person ends the child once its refusal is shown, so the design
	// root's end hands no unfinished child to Legion while the next decision is read.
	r.endByPerson(child)
	r.endByPerson(design)
	r.assertHeld(last.Key)
	r.decision("rank with signals off and ceiling full")
	held := r.proxy.hold(r.t)
	r.endByPerson(winner)
	answer := testwait.Receive(r.t, "real rank after freeing ceiling with signals off", held.arrived)
	if answer.status != http.StatusOK {
		r.t.Fatalf("real rank answer: %d", answer.status)
	}
	r.assertHeld(last.Key)
	r.state("signals off still waits for current rank", func(s api.State) bool {
		return len(s.Admission.Active) == 0 && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil
	})
	mark := len(r.rt.Calls())
	held.open()
	started := r.state("ranked ordinary start with only signals disabled", func(s api.State) bool { return len(s.Admission.Active) == 1 && !s.Admission.Signals.On })
	actual := r.created[started.Admission.Active[0]]
	// r.rt outlives restarts, and the shared launch wait (awaitLaunch) takes any launch of the
	// token: a reopened issue's launch of its earlier generation would pass it before this one.
	token := r.tokenOf(actual.Key, claim.RoleArchitect)
	admissionWait(r.t, "the admitted start launches "+string(token), func() bool {
		return slices.ContainsFunc(r.rt.Calls()[mark:], func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
	})
	r.readmittedArchitect(actual)
	r.delivered(r.worker(claim.RoleArchitect))
	for i := 1; i < len(started.Admission.SignalChanges); i++ {
		if started.Admission.SignalChanges[i-1].ID != started.Admission.SignalChanges[i].ID+1 {
			r.t.Fatal("signal record has a gap")
		}
	}
}

func (r *admissionSignalsLive) refuseInvalidLimits() {
	before := r.state("before invalid limits", func(s api.State) bool { return s.Admission.Signals != nil })
	for _, refused := range []struct{ signal, part, why, limit string }{
		{signals.Queue, "", "which is not above 0 and at most 168", strconv.FormatFloat(queueLimitRefused, 'g', -1, 64)},
		{signals.Kills, "", "which is no whole number from 1 to 1000000", strconv.FormatFloat(killsLimitRefused, 'g', -1, 64)},
		{signals.Provider, "refusals", "provider (part headroom)", strconv.FormatFloat(refusalsLimitRefused, 'g', -1, 64)},
	} {
		flags := []string{"--signal", refused.signal, "--limit", refused.limit, "--reason", "reject invalid limit"}
		if refused.part != "" {
			flags = append(flags, "--part", refused.part)
		}
		out, err := r.signals("set-limit", flags...)
		if err == nil || !strings.Contains(out, refused.why) || !strings.Contains(out, "nothing changed") {
			r.t.Fatalf("invalid limit was not refused with reason: %v %s", err, out)
		}
	}
	after := r.state("after invalid limits", func(s api.State) bool { return s.Admission.Signals != nil })
	if !reflect.DeepEqual(before.Admission.Signals.Switch, after.Admission.Signals.Switch) {
		r.t.Fatal("invalid limit changed switch")
	}
	for _, was := range before.Admission.Signals.Series {
		part := ""
		if was.Part != nil {
			part = *was.Part
		}
		now := seriesOf(r.t, after, was.Signal, part)
		if !reflect.DeepEqual(was.Limit, now.Limit) || !reflect.DeepEqual(was.LimitSet, now.LimitSet) {
			r.t.Fatalf("invalid limit changed %s", was.Signal)
		}
	}
	for _, entry := range after.Admission.SignalChanges {
		if entry.ID > before.Admission.SignalChanges[0].ID && (entry.What == store.SignalChangeLimit || entry.What == store.SignalChangeSwitch) {
			r.t.Fatalf("invalid limit added a settings record: %+v", entry)
		}
		if entry.Signal != nil && *entry.Signal == signals.Provider && (entry.Part == nil || *entry.Part != store.PartHeadroom) {
			r.t.Fatal("record invented provider refusals series")
		}
	}
	for _, series := range after.Admission.Signals.Series {
		if series.Signal == signals.Provider && (series.Part == nil || *series.Part != store.PartHeadroom) {
			r.t.Fatal("state invented provider refusals series")
		}
	}
}
