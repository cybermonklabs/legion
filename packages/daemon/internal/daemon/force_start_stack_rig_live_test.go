//go:build e2e

package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The signal source is deliberately test-owned. This candidate exposes UseSignals,
// not a production collector. An atomic snapshot controls the same real admission reader.
type forceStackSignals struct {
	blocked atomic.Bool
	samples atomic.Int64
}

func (s *forceStackSignals) read(at time.Time) (signals.Snapshot, bool, error) {
	s.samples.Add(1)
	value := 0.0
	if s.blocked.Load() {
		value = 1
	}
	return signals.Snapshot{Mode: signals.Ceiling, At: at, Readings: map[string]signals.Reading{
		signals.Kills: {Value: signals.Value{Recorded: true, Value: value}, Limit: new(1.0)},
	}}, true, nil
}

type forceStackRig struct {
	t               *testing.T
	broker          *dispatchBrokerRig
	daemon          *idleWakeRig
	board           *pgxpool.Pool
	js              jetstream.JetStream
	signals         forceStackSignals
	holdPublication atomic.Bool
	out             string
	private         string
	input           io.WriteCloser
	lines           *bufio.Scanner
	process         *exec.Cmd
	driverLog       *syncBuffer
	handed          []string
	sequence        int
	actors          map[string]dispatch.ForceStartActor
	// startsMu guards starts, every start's task hand-over (overrides.beforeStartTask): the
	// outbox lanes append to it and firstPrompt reads it.
	startsMu sync.Mutex
	starts   []forceStackStart
}

type forceStackReply struct {
	Status  int             `json:"status"`
	Body    json.RawMessage `json:"body"`
	Code    int             `json:"code"`
	Stdout  string          `json:"stdout"`
	Stderr  string          `json:"stderr"`
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Owner   string          `json:"owner"`
	Session string          `json:"session"`
}

func newForceStackRig(t *testing.T) *forceStackRig {
	t.Helper()
	for _, name := range []string{"LEGION_TEST_PG_DSN", "BROKER_TEST_DATABASE_URL", "LEGION_TEST_NATS_URL", "LEGION_TEST_NATS_MONITOR_URL", "LEGION_E2E_FORCE_START_OUT", "LEGION_E2E_FORCE_START_BROWSER", "LEGION_E2E_FORCE_START_LEGION", "LEGION_E2E_FORCE_START_NATS_RESTART"} {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is required for the running-stack proof; it never skips a missing component", name)
		}
	}
	url := testnats.URL(t)
	r := &forceStackRig{t: t, out: os.Getenv("LEGION_E2E_FORCE_START_OUT"), private: t.TempDir(), actors: map[string]dispatch.ForceStartActor{}}
	if err := os.MkdirAll(r.out, 0o755); err != nil {
		t.Fatal(err)
	}
	r.broker = newDispatchBrokerRigConfigured(t, 45*time.Minute, url, false, true)
	pool, err := pgxpool.New(t.Context(), r.broker.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	r.board = pool
	t.Cleanup(pool.Close)
	r.proveOwnerBoots()
	r.startDriver()
	r.signals.blocked.Store(true)
	subject, _ := r.broker.daemonSubject()
	// The daemon's own pod identity, as a daemon pod's environment names it (podIdentity): boot
	// trades it at the broker for its Dispatch and listener credential (settleCredentials reads
	// overrides.environ, never overrides.getenv), as daemonClient's settledDispatch does.
	environ := append(os.Environ(),
		cipherclient.BrokerURLVar+"="+r.broker.broker.URL,
		cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+subject,
	)
	// Keep launchers on one worker-stream address across daemon boots, as the
	// controller sandbox rig does. Existing pods must redial the same listener.
	streamSocket, streamPort := heldSocket(t)
	r.daemon = newIdleWakeRigWith(t, idleRigOptions{NATSURL: url,
		Configure: func(d *idleWakeRig) {
			d.cfg.Project = rigP
			d.project, err = claim.ProjectToken(rigP)
			if err != nil {
				t.Fatal(err)
			}
			d.cfg.Projects = map[string]config.Project{rigP: {}}
			d.cfg.DispatchURL, d.cfg.DispatchTokenFile, d.cfg.DispatchTokenBroker = r.broker.url, "", true
			d.cfg.AdmissionCap = 1
			d.cfg.WorkerStreamPort = streamPort
			// Pause requires live wake pacing. Its burst covers the four runs
			// started before the prerequisite cases, without a timer stand-in.
			d.cfg.WorkerWakesPerMinute, d.cfg.WorkerWakeBurst = 8, 8
			d.cfg.ControllerWakeInterval = time.Hour
			d.cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{
				URL: r.broker.broker.URL, TokenFile: r.broker.registrar,
				Audience: "legion-broker-pod", ExchangeAudience: "legion-broker-exchange", TokenExpirySeconds: 3600,
			}
			// This listener keeps the sandbox fixture's loopback API for scripted
			// roles, but verifies the full daemon's actual broker credential.
			d.listener.stop()
			d.listenerEnv = []string{
				"ENVOY_AGENT_SECRETS_URL=" + r.broker.broker.URL,
				"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + r.broker.file("listener-account-token", r.broker.broker.ListenerToken),
				"ENVOY_PUBLIC_URL=" + d.listener.url,
			}
			d.listener = startIdleRigListenerOn(t, url, "idlerig", d.listener.socket, d.listener.port, d.listenerEnv...)
			r.broker.dispatch.stop()
			r.broker.dispatch.env = append(r.broker.dispatch.env, "ENVOY_URL="+d.listener.url)
			r.broker.dispatch.start()
			r.broker.call(http.MethodPut, "/api/v1/projects/"+rigP+"/default-repository", true, map[string]any{"repo": "acme/widgets"}, http.StatusOK, nil)
		},
		Tune: func(o *overrides) {
			o.environ = environ
			// The real wake pacer must release starts beyond its initial burst.
			o.clock = nil
			o.streamListen = heldSocketListen(streamSocket, streamPort)
			o.admissionSignals = r.signals.read
			o.controllerFirstWake = time.Hour
			o.holdOutbox = func(row record.OutboxRow) bool {
				return row.Kind == record.OutboxKindForceStartPublish && r.holdPublication.Load()
			}
			o.beforeStartTask = func(_ context.Context, row record.OutboxRow, payload record.SuperviseRequest) {
				r.startsMu.Lock()
				defer r.startsMu.Unlock()
				r.starts = append(r.starts, forceStackStart{row: row.ID, issue: row.Issue, role: payload.Role, named: payload.Claim, generation: payload.Generation, entry: payload.Entry})
			}
		},
	}, nil)
	// Dispatch records a Force start request only for a project that names its daemon
	// (legion.GetSettings), so the rig names this daemon's API as a deployment does.
	r.broker.call(http.MethodPut, "/api/v2/projects/"+rigP+"/legion/daemon", true, map[string]any{"state_url": r.daemon.api.base}, http.StatusOK, nil)
	r.js = workflowJetStream(t, url)
	t.Cleanup(func() {
		defer func() {
			r.save("daemon-trace.jsonl", r.daemon.logs.String())
			r.save("pods-trace.log", r.daemon.pods.log())
			r.save("signal-source.json", map[string]any{"source": "forceStackSignals.read -> Admission.UseSignals", "signal": signals.Kills, "limit": 1, "samples": r.signals.samples.Load(), "production_collector": false})
			// A projection, not proxyRecord: that older fixture's Token field is a hash.
			var trace []map[string]any
			for _, p := range r.broker.proxy.since(t, 0) {
				trace = append(trace, map[string]any{"at": p.At, "method": p.Method, "route": p.Route, "scheme": p.Scheme, "status": p.Status, "code": p.Code})
			}
			r.save("stack-http.json", trace)
		}()
		r.daemon.stopDaemon()
	})
	return r
}

func (r *forceStackRig) save(name string, value any) {
	r.t.Helper()
	var body []byte
	var err error
	if text, ok := value.(string); ok {
		body = []byte(text)
	} else {
		body, err = json.MarshalIndent(value, "", "  ")
	}
	if err != nil {
		r.t.Fatal(err)
	}
	for _, secret := range []string{r.broker.dispatch.token, r.broker.broker.UIToken, r.broker.broker.ListenerToken, r.broker.cookie.Value} {
		if secret != "" && strings.Contains(string(body), secret) {
			r.t.Fatal("credential in acceptance evidence; artifact withheld")
		}
	}
	if strings.Contains(string(body), "token_hash") || strings.Contains(string(body), "PRIVATE KEY-----") {
		r.t.Fatal("secret field in acceptance evidence; artifact withheld")
	}
	if err := os.WriteFile(filepath.Join(r.out, name), body, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *forceStackRig) proveOwnerBoots() {
	r.t.Helper()
	grantState := func() string {
		var value string
		if err := r.board.QueryRow(r.t.Context(), `select coalesce(jsonb_agg(jsonb_build_array(person, token_id, scope, granted_by, granted_at) order by person, token_id)::text, '[]') from explicit_scope_grants`).Scan(&value); err != nil {
			r.t.Fatal(err)
		}
		return value
	}
	if grantState() != "[]" || !strings.Contains(r.broker.dispatch.output.String(), "no force-start grant seeded") {
		r.t.Fatal("unset-boot: fresh Dispatch seeded a holder or failed to log that nobody was seeded")
	}
	r.save("owner-unset.log", r.broker.dispatch.output.String())
	boot := func(owner string, message string) {
		before := grantState()
		r.broker.dispatch.stop()
		r.broker.dispatch.env = append(r.broker.dispatch.env, "DISPATCH_FORCE_START_OWNER="+owner)
		r.broker.dispatch.start()
		if message == "owner grant already present" && grantState() != before {
			r.t.Fatal("repeated-boot changed the owner's one grant or timestamp")
		}
		if !strings.Contains(r.broker.dispatch.output.String(), message) {
			r.t.Fatal("owner seed boot did not report its actual outcome")
		}
	}
	boot(r.broker.broker.Operator, "owner grant written")
	first := grantState()
	if first == "[]" {
		r.t.Fatal("configured-owner usable-grant is missing")
	}
	var seeded []string
	if err := r.board.QueryRow(r.t.Context(), `select array_agg(person order by person) from explicit_scope_grants`).Scan(&seeded); err != nil {
		r.t.Fatal(err)
	}
	if !slices.Equal(seeded, []string{r.broker.broker.Operator}) {
		r.t.Fatal("configured-owner boot seeded an unrelated holder")
	}
	r.save("owner-a-written.log", r.broker.dispatch.output.String())
	boot(r.broker.broker.Operator, "owner grant already present")
	if grantState() != first {
		r.t.Fatal("repeated-boot changed the owner's one grant or timestamp")
	}
	r.save("owner-a-present.log", r.broker.dispatch.output.String())
	boot("second-owner@example.com", "owner grant written")
	var retained int
	if err := r.board.QueryRow(r.t.Context(), `select count(*) from explicit_scope_grants where person = any($1) and granted_by = 'deployment-configuration'`, []string{r.broker.broker.Operator, "second-owner@example.com"}).Scan(&retained); err != nil {
		r.t.Fatal(err)
	}
	if retained != 2 {
		r.t.Fatal("owner-change revoked A or failed to seed B")
	}
	var preserved string
	if err := r.board.QueryRow(r.t.Context(), `select coalesce(jsonb_agg(jsonb_build_array(person, token_id, scope, granted_by, granted_at) order by person, token_id)::text, '[]') from explicit_scope_grants where person = $1`, r.broker.broker.Operator).Scan(&preserved); err != nil {
		r.t.Fatal(err)
	}
	if preserved != first {
		r.t.Fatal("owner-change replaced A's original grant source or timestamp")
	}
	r.save("owner-b-written.log", r.broker.dispatch.output.String())
}

func (r *forceStackRig) startDriver() {
	r.t.Helper()
	podToken := r.broker.broker.MintAccountPodToken(r.t, ciphertest.DaemonAccount, "force-start-acceptance-pod", time.Hour)
	r.handed = append(r.handed, r.broker.dispatch.token, podToken)
	shared := r.broker.file("stack-shared", r.broker.dispatch.token)
	pod := r.broker.file("stack-pod", podToken)
	config := map[string]string{"url": r.broker.url, "broker": r.broker.broker.URL, "owner": r.broker.broker.Operator, "private": r.private, "out": r.out, "root": r.broker.root, "legion": os.Getenv("LEGION_E2E_FORCE_START_LEGION"), "browser": os.Getenv("LEGION_E2E_FORCE_START_BROWSER"), "sharedFile": shared, "podFile": pod}
	body, err := json.Marshal(config)
	if err != nil {
		r.t.Fatal(err)
	}
	path := filepath.Join(r.private, "driver.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		r.t.Fatal(err)
	}
	// The driver lives in the @legion/dispatch-e2e workspace, where @playwright/test resolves.
	r.process = exec.Command("bun", filepath.Join(r.broker.root, "packages/dispatch/e2e/force-start-driver.ts"), path)
	r.process.Dir = r.broker.root
	// No ambient Dispatch, broker or session configuration reaches the driver.
	r.process.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.private, "TMPDIR=" + testtmp.Dir(r.t, "")}
	r.input, err = r.process.StdinPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	output, err := r.process.StdoutPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	r.lines = bufio.NewScanner(output)
	r.lines.Buffer(make([]byte, 4096), 4<<20)
	r.driverLog = &syncBuffer{}
	r.process.Stderr = r.driverLog
	if err := r.process.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() {
		_ = r.input.Close()
		_ = r.process.Process.Kill()
		// Wait only after the protocol reader has consumed the final reply.
		_ = r.process.Wait()
	})
	var ready struct {
		Ready bool   `json:"ready"`
		Error string `json:"error"`
	}
	if !r.lines.Scan() {
		r.t.Fatalf("standalone browser driver did not start; its stderr:\n%s", r.driverStopped())
	}
	if err := json.Unmarshal(r.lines.Bytes(), &ready); err != nil || !ready.Ready {
		reason := ready.Error
		if reason == "" {
			reason = r.lines.Text()
		}
		r.t.Fatalf("standalone browser driver did not start: %s\nits stderr:\n%s", r.withhold(reason), r.driverStopped())
	}
}

// withhold is text with each token the rig handed the driver replaced. The driver already
// withholds every credential it holds; this covers a token it had not read yet.
func (r *forceStackRig) withhold(text string) string {
	for _, secret := range r.handed {
		text = strings.ReplaceAll(text, secret, "[withheld]")
	}
	return text
}

// driverStopped ends the driver's orders, waits for it to exit and answers its stderr. The driver
// writes there only an error no order caught, with every credential it holds withheld, and Bun's
// own refusal to load it, which comes before the driver reads any credential.
func (r *forceStackRig) driverStopped() string {
	_ = r.input.Close()
	exited := make(chan struct{})
	go func() {
		_ = r.process.Wait()
		close(exited)
	}()
	select {
	case <-exited:
	case <-time.After(30 * time.Second):
		_ = r.process.Process.Kill()
		<-exited
	}
	return r.withhold(strings.TrimSpace(r.driverLog.String()))
}

func (r *forceStackRig) drive(order map[string]any) forceStackReply {
	r.t.Helper()
	body, err := json.Marshal(order)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := fmt.Fprintf(r.input, "%s\n", body); err != nil {
		r.t.Fatal(err)
	}
	if !r.lines.Scan() {
		r.t.Fatalf("standalone driver ended without its case result; its stderr:\n%s", r.driverStopped())
	}
	var answer struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
		Detail string          `json:"detail"`
	}
	if err := json.Unmarshal(r.lines.Bytes(), &answer); err != nil {
		r.t.Fatal(err)
	}
	if !answer.OK {
		r.t.Fatalf("%v: %s\n%s", order["op"], answer.Error, r.withhold(answer.Detail))
	}
	var reply forceStackReply
	if err := json.Unmarshal(answer.Result, &reply); err != nil {
		r.t.Fatal(err)
	}
	return reply
}

func (r *forceStackRig) call(as, method, path string, body any) forceStackReply {
	r.t.Helper()
	order := map[string]any{"op": "request", "as": as, "method": method, "path": path}
	if body != nil {
		order["body"] = body
	}
	return r.drive(order)
}

func (r *forceStackRig) eligible(title string) string {
	r.t.Helper()
	r.sequence++
	key := r.broker.createIssue(rigP, fmt.Sprintf("%s %s", title, uuid.NewString()), "")
	r.broker.call(http.MethodPatch, "/api/v1/issues/"+key, true, map[string]any{"status": "todo", "labels_add": []string{"legion"}, "priority": 2}, http.StatusOK, nil)
	testwait.Eventually(r.t, "ordinary admission records the target without starting it", func() bool {
		var recorded bool
		err := r.daemon.pool.QueryRow(r.t.Context(), `select exists(select 1 from issues where key = $1 and phase = 'admitted' and run_permit_generation is null)`, key).Scan(&recorded)
		return err == nil && recorded
	})
	return key
}

func (r *forceStackRig) result(reply forceStackReply, state, code string) dispatch.ForceStartResult {
	r.t.Helper()
	var got dispatch.ForceStartResult
	if err := json.Unmarshal(reply.Body, &got); err != nil {
		r.t.Fatal(err)
	}
	if reply.Status != http.StatusCreated || got.State != state || got.Code != code || got.RequestID == "" || (state == "refused" && got.Message == "") {
		r.t.Fatalf("consumer-visible result = HTTP %d %s; want 201 %s %s", reply.Status, reply.Body, state, code)
	}
	var stored bool
	if err := r.board.QueryRow(r.t.Context(), `select exists(select 1 from force_start_requests where request_id = $1 and issue_key = $2)`, got.RequestID, got.Issue).Scan(&stored); err != nil {
		r.t.Fatal(err)
	}
	if !stored {
		r.t.Fatal("consumer-visible response lost its stored request correlation")
	}
	return got
}

func (r *forceStackRig) issue(key string) *record.Issue {
	r.t.Helper()
	got, err := store.ReadOnly(r.t.Context(), r.daemon.pool, "read Force stack issue", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, key)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *forceStackRig) noStart(key string) {
	r.t.Helper()
	if got := r.issue(key); got != nil && (got.RunPermit != nil || len(got.Running) != 0 || got.CarriesRun()) {
		r.t.Fatalf("refused/ordinary issue %s started: %+v", key, got)
	}
	var starts int
	if err := r.daemon.pool.QueryRow(r.t.Context(), `select count(*) from phases where issue = $1 and entry > 0`, key).Scan(&starts); err != nil {
		r.t.Fatal(err)
	}
	if starts != 0 {
		r.t.Fatalf("refused/ordinary issue %s has a first-task entry", key)
	}
}

func (r *forceStackRig) decision(id string) record.ForceStartDecision {
	r.t.Helper()
	got := testwait.Until(r.t, "the immutable daemon decision", func() (*record.ForceStartDecision, bool) {
		decision, err := store.ReadOnly(r.t.Context(), r.daemon.pool, "read Force stack decision", func(ctx context.Context, tx pgx.Tx) (*record.ForceStartDecision, error) {
			return record.NewStore().ForceStartDecision(ctx, tx, id)
		})
		return decision, err == nil && decision != nil
	})
	return *got
}

// forceStackStart is a start row at the hand-over of its task to the claim. The outbox mints that
// task's delivery id from the row (outboxDeliveryPrefix and the row id), so the row is the
// structured record a worker frame's delivery id is matched to.
type forceStackStart struct {
	row        int64
	issue      string
	role       claim.Role
	named      claim.Token
	generation uint64
	entry      int64
}

// startDelivery is the delivery id of the first start handed to token's claim at generation and
// entry, and false while no such start has reached its hand-over.
func (r *forceStackRig) startDelivery(token claim.Token, generation uint64, entry int64) (string, bool) {
	r.t.Helper()
	r.startsMu.Lock()
	defer r.startsMu.Unlock()
	for _, start := range r.starts {
		owner, err := record.ClaimOrOwn(r.daemon.project, start.issue, start.role, start.named)
		if err != nil {
			r.t.Fatal(err)
		}
		if owner == token && start.generation == generation && start.entry == entry {
			return fmt.Sprintf("%s%d", outboxDeliveryPrefix, start.row), true
		}
	}
	return "", false
}

func (r *forceStackRig) firstPrompt(result dispatch.ForceStartResult, expected dispatch.ForceStartActor, kind string) {
	r.t.Helper()
	decision := r.decision(result.RequestID)
	if decision.Action != "force-start" || !reflect.DeepEqual(decision.Result, result) || decision.Request.CredentialKind != kind || !reflect.DeepEqual(decision.Request.Actor, expected) {
		r.t.Fatalf("canonical act/decision attribution differs: %+v; expected actor %+v kind %s", decision, expected, kind)
	}
	got := r.issue(result.Issue)
	permitSession := ""
	if expected.Act != nil && expected.Act.SessionProven {
		permitSession = expected.Act.Session
	}
	if got == nil || got.RunPermit == nil || got.RunPermit.Source != record.RunPermitForce || got.RunPermit.Owner != expected.ID || got.RunPermit.Session != permitSession || result.Generation == nil || got.RunPermit.Generation != *result.Generation {
		r.t.Fatalf("force permit attribution lost the real credential: %+v", got)
	}
	type initial struct {
		Claim, Role, Task string
		Entry             int64
	}
	entry := testwait.Until(r.t, "persistent initial task and entry", func() (initial, bool) {
		var got initial
		err := r.daemon.pool.QueryRow(r.t.Context(), `select claim, role, entry_task, entry from phases where issue = $1 and entry > 0 order by entry limit 1`, result.Issue).Scan(&got.Claim, &got.Role, &got.Task, &got.Entry)
		return got, err == nil && got.Task != ""
	})
	if entry.Claim == "" {
		token, err := claim.NewToken(r.daemon.project, result.Issue, claim.Role(entry.Role))
		if err != nil {
			r.t.Fatal(err)
		}
		entry.Claim = string(token)
	}
	pod := sandbox.SandboxName(claim.Token(entry.Claim))
	defer func() {
		if !r.t.Failed() {
			return
		}
		podsLog := r.daemon.pods.log()
		if len(podsLog) > 16384 {
			podsLog = podsLog[len(podsLog)-16384:]
		}
		r.t.Logf("firstPrompt diagnostics: issue=%s role=%s claim=%s entry=%d pod=%s sandboxMode=%q sandboxLabel=%q podPresent=%v launcherStarts=%d promptsByIssue=%d promptsByPod=%d",
			result.Issue, entry.Role, entry.Claim, entry.Entry, pod,
			r.daemon.kube.mode(pod), r.daemon.kube.label(pod, "legion.dev/issue"),
			r.daemon.kube.pod(pod), r.daemon.pods.starts(pod),
			len(r.daemon.agents.prompts(result.Issue, entry.Role)), len(r.daemon.agents.prompts(pod, entry.Role)))
		if podsLog != "" {
			r.t.Logf("firstPrompt launcher/agent log tail:\n%s", podsLog)
		}
	}()
	// The worker's first prompt is the frame that carries the delivery id of the first start
	// handed to this claim at this generation and entry, never a frame read by its words.
	delivery := testwait.Until(r.t, "the first start handed to the claim at its generation and entry", func() (string, bool) {
		return r.startDelivery(claim.Token(entry.Claim), *result.Generation, entry.Entry)
	})
	prompt := testwait.Until(r.t, "actual initial shimwire prompt delivery", func() (idleRigMessage, bool) {
		for _, prompt := range r.daemon.agents.prompts(result.Issue, entry.Role) {
			if prompt.Delivery == delivery {
				return prompt, true
			}
		}
		return idleRigMessage{}, false
	})
	testwait.Eventually(r.t, "the actual prompt's task and entry to remain correlated in the claim", func() bool {
		var generation uint64
		var served int64
		err := r.daemon.pool.QueryRow(r.t.Context(), `select serving_generation, served_entry from claims where token = $1`, entry.Claim).Scan(&generation, &served)
		return err == nil && generation == *result.Generation && served == entry.Entry
	})
	if prompt.At.Before(decision.Request.CreatedAt) {
		r.t.Fatal("first prompt preceded the explicit action")
	}
	var decisions, slots int
	if err := r.daemon.pool.QueryRow(r.t.Context(), `select (select count(*) from force_start_decisions where request_id = $1), (select count(*) from slots where issue = $2)`, result.RequestID, result.Issue).Scan(&decisions, &slots); err != nil {
		r.t.Fatal(err)
	}
	if decisions != 1 || slots != 1 {
		r.t.Fatal("the forced run is not counted exactly once")
	}
	var canonical []byte
	var credentialKind string
	if err := r.board.QueryRow(r.t.Context(), `select actor, credential_kind from force_start_requests where request_id = $1`, result.RequestID).Scan(&canonical, &credentialKind); err != nil {
		r.t.Fatal(err)
	}
	var actor dispatch.ForceStartActor
	if err := json.Unmarshal(canonical, &actor); err != nil {
		r.t.Fatal(err)
	}
	if credentialKind != kind || !reflect.DeepEqual(actor, expected) {
		r.t.Fatal("Dispatch stored a shell cookie or caller-asserted authority instead of the tested credential")
	}
	r.save("first-prompt-"+result.Issue+".json", map[string]any{"request": decision.Request, "decision": decision, "permit": got.RunPermit, "task": entry.Task, "entry": entry.Entry, "claim": entry.Claim, "prompt": prompt})
}

func (r *forceStackRig) pauseIntake(paused bool) {
	r.t.Helper()
	r.sequence++
	until := time.Time{}
	if paused {
		until = time.Now().Add(30 * time.Minute)
	}
	_, err := r.js.PauseConsumer(r.t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+rigP+"-dispatch", until)
	if err != nil {
		r.t.Fatal(err)
	}
	r.save(fmt.Sprintf("%03d-intake-pause.json", r.sequence), map[string]any{"paused": paused, "until": until, "mechanism": "JetStream PauseConsumer; no event is acknowledged or dropped"})
}

// useTest keeps case assertions on their subtest, while the daemon's own boot and
// teardown remain registered on the top-level test that owns the running stack.
func (r *forceStackRig) useTest(t *testing.T) func() {
	parent, brokerParent := r.t, r.broker.t
	r.t, r.broker.t = t, t
	return func() { r.t, r.broker.t = parent, brokerParent }
}

func (r *forceStackRig) requestID(issue string) string {
	r.t.Helper()
	return testwait.Until(r.t, "Dispatch's durable authorization", func() (string, bool) {
		var id string
		err := r.board.QueryRow(r.t.Context(), `select request_id::text from force_start_requests where issue_key = $1 order by created_at desc limit 1`, issue).Scan(&id)
		return id, err == nil
	})
}

func (r *forceStackRig) begin(issue, name string) string {
	r.t.Helper()
	r.drive(map[string]any{"op": "begin", "name": name, "as": "owner", "method": "POST", "path": "/api/v2/issues/" + issue + "/force-start-requests", "body": map[string]any{}, "key": name})
	return r.requestID(issue)
}

func (r *forceStackRig) pending(issue, id string) {
	r.t.Helper()
	answer := r.call("owner", "GET", "/api/v2/issues/"+issue+"/force-start-requests/"+id, nil)
	var got dispatch.ForceStartRequestState
	if err := json.Unmarshal(answer.Body, &got); err != nil {
		r.t.Fatal(err)
	}
	if answer.Status != 200 || got.Result != nil {
		r.t.Fatalf("storage acknowledgement invented a terminal outcome: %d %s", answer.Status, answer.Body)
	}
	r.noStart(issue)
}

func (r *forceStackRig) recovered(issue, id string, want dispatch.ForceStartResult) {
	r.t.Helper()
	answer := r.call("owner", "GET", "/api/v2/issues/"+issue+"/force-start-requests/"+id, nil)
	var got dispatch.ForceStartRequestState
	if err := json.Unmarshal(answer.Body, &got); err != nil {
		r.t.Fatal(err)
	}
	if answer.Status != 200 || got.Result == nil || !reflect.DeepEqual(*got.Result, want) {
		r.t.Fatalf("recovery lost/replaced the original correlated result: %d %s", answer.Status, answer.Body)
	}
}

func forceStackActor(owner, tokenID, tokenName, session string, proven bool, scopes ...string) dispatch.ForceStartActor {
	actor := dispatch.ForceStartActor{Kind: "user", ID: owner, Proven: true}
	if tokenID != "" || session != "" {
		actor.Act = &dispatch.ForceStartAct{TokenID: tokenID, TokenName: tokenName, Session: session, SessionProven: proven, Scopes: scopes}
	}
	return actor
}

func (r *forceStackRig) expected(as, session string) dispatch.ForceStartActor {
	actor := r.actors[as]
	if actor.Act != nil {
		copy := *actor.Act
		actor.Act = &copy
	}
	if session != "" {
		actor.Act.Session = session
	}
	return actor
}

func (r *forceStackRig) grantsSnapshot() string {
	r.t.Helper()
	var state string
	if err := r.board.QueryRow(r.t.Context(), `select jsonb_build_array(
		(select jsonb_agg(jsonb_build_array(person,token_id,scope,granted_by,granted_at) order by person,token_id) from explicit_scope_grants),
		(select jsonb_agg(jsonb_build_array(id,owner,scopes) order by id) from agent_tokens),
		(select jsonb_agg(jsonb_build_array(id,owner,scopes) order by id) from agent_read_tokens))::text`).Scan(&state); err != nil {
		r.t.Fatal(err)
	}
	return state
}

func forceStackFields(t *testing.T, value map[string]json.RawMessage, fields ...string) {
	t.Helper()
	var got []string
	for name := range value {
		got = append(got, name)
	}
	slices.Sort(got)
	slices.Sort(fields)
	if !slices.Equal(got, fields) {
		t.Fatalf("grant read fields = %v, want %v (no secret or hash field)", got, fields)
	}
}

var forceStackUnscopedCredentials = []string{
	"nonholder", "nonholder-token", "ordinary", "p0", "defaults", "reader",
	"broker-unscoped", "ordinary-broker", "broker-reader", "shared", "pod",
}

func (r *forceStackRig) requireUnscopedCredential(as string) {
	r.t.Helper()
	resolved := r.call(as, "GET", "/api/v1/whoami", nil)
	var identity struct {
		Kind    string   `json:"kind"`
		Owner   *string  `json:"owner"`
		Service *string  `json:"service"`
		Scopes  []string `json:"scopes"`
	}
	if err := json.Unmarshal(resolved.Body, &identity); err != nil {
		r.t.Fatal(err)
	}
	if resolved.Status != 200 || slices.Contains(identity.Scopes, "force-start") {
		r.t.Fatalf("absent-grant credential %s did not resolve without force-start: HTTP %d", as, resolved.Status)
	}
	if (as == "reader" || as == "broker-reader") && !slices.Contains(identity.Scopes, "read") {
		r.t.Fatalf("read-only credential %s did not resolve with its read marker: HTTP %d", as, resolved.Status)
	}
	if as == "pod" && (identity.Kind != "agent" || identity.Owner != nil || identity.Service == nil || *identity.Service != ciphertest.DaemonAccount) {
		r.t.Fatal("pod credential was not resolved as its verified ServiceAccount subject")
	}
	r.save("credential-"+as+".json", json.RawMessage(resolved.Body))
}
