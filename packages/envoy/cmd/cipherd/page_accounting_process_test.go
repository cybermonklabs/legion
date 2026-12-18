//go:build hotreadsprocess

package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// Build mode is the only path that invokes a compiler. Each run owns its stack,
// databases and mutations; no control can corrupt another run's evidence.
func TestCipherdPageAccountingProcess(t *testing.T) {
	// Not parallel: build mode and the supplied-binary stack change process environment;
	// HTTP calls are also measured against the real route deadline.
	root, out := os.Getenv("PAGE_ACCOUNTING_SOURCE_ROOT"), os.Getenv("PAGE_ACCOUNTING_CAPTURE")
	for _, p := range []string{root, out, os.Getenv("TMPDIR")} {
		if !filepath.IsAbs(p) {
			t.Fatal("PAGE_ACCOUNTING_SOURCE_ROOT, PAGE_ACCOUNTING_CAPTURE and TMPDIR must be absolute")
		}
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PAGE_ACCOUNTING_ACTION") == "build" {
		pageAccountingBuild(t, root, out)
		return
	}
	if os.Getenv("PAGE_ACCOUNTING_ACTION") != "run" {
		t.Fatal("PAGE_ACCOUNTING_ACTION must be build or run")
	}
	inputs, label := os.Getenv("PAGE_ACCOUNTING_INPUTS"), os.Getenv("PAGE_ACCOUNTING_LABEL")
	if !filepath.IsAbs(inputs) {
		t.Fatal("PAGE_ACCOUNTING_INPUTS must name retained inputs")
	}
	manifest := pageAccountingLoad(t, root, inputs, label)
	f, err := os.OpenFile(filepath.Join(out, "evidence.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	e := &pageAccountingEvidence{file: f, label: label, manifest: manifest, failed: map[string]bool{}, rows: map[string]bool{}, smoke: os.Getenv("PAGE_ACCOUNTING_SCALE") == "smoke"}
	t.Cleanup(func() { e.finish(t) })
	if scale := os.Getenv("PAGE_ACCOUNTING_SCALE"); scale != "" && scale != "full" && scale != "smoke" {
		t.Fatal("PAGE_ACCOUNTING_SCALE must be full or smoke; full runs both 1x and 10x")
	}
	e.write(t, map[string]any{"kind": "identity", "manifest": manifest, "command": os.Args, "smoke": e.smoke, "contract": map[string]any{"selection_strict_ceiling": 457, "loading_per_distinct_candidate": 44, "maximum_candidates": 101, "maximum_total": 4900}})
	admin := os.Getenv("PAGE_ACCOUNTING_POSTGRES_URL")
	if admin == "" {
		admin = os.Getenv("LEGION_TEST_PG_DSN")
	}
	if admin == "" {
		t.Fatal("PAGE_ACCOUNTING_POSTGRES_URL or LEGION_TEST_PG_DSN must name a disposable PostgreSQL server")
	}
	if label == "head" {
		pageAccountingEpochPreflight(t, e, inputs, out, admin)
	}
	t.Setenv("PENDING_POSTGRES_URL", admin)
	unjudged := false
	front := pendingNewFront(t)
	stack := pendingStartStack(t, root, inputs, front, &unjudged)
	e.write(t, map[string]any{"kind": "stack", "broker_pid": stack.exports["DEV_STACK_BROKER_PID"], "dispatch_pid": stack.exports["DEV_STACK_DISPATCH_PID"], "dispatch_url": stack.exports["DISPATCH_URL"], "issuer": stack.exports["DEV_STACK_ISSUER_URL"]})
	seedEvidence := &pendingEvidence{file: f, seen: map[string]string{}}
	pods, pod := pendingSeedPod(t, stack, seedEvidence, "page-seed", "legion-daemon", "system:serviceaccount:example-ns:example-daemon", "page-accounting-pod")
	pid, err := strconv.Atoi(stack.exports["DEV_STACK_BROKER_PID"])
	if err != nil {
		t.Fatal(err)
	}
	// The stack's original broker has finished its real boot and enrollment. The
	// measured peer uses the same schema, credentials, issuer and public audience.
	// Pause the original's autonomous sweeps while explicit writer rows own time.
	original, err := os.FindProcess(pid)
	if err != nil || original.Signal(syscall.SIGSTOP) != nil {
		t.Fatal("cannot pause owned source broker")
	}
	t.Cleanup(func() { _ = original.Signal(syscall.SIGCONT) })
	dsn := pageAccountingDSN(t, stack.brokerEnv["BROKER_DATABASE_URL"], "")
	db := membershipConnect(t, dsn)
	var version string
	if db.QueryRow(t.Context(), "show server_version").Scan(&version) != nil || !strings.HasPrefix(version, "18.") {
		t.Fatal("page accounting requires PostgreSQL 18")
	}
	e.write(t, map[string]any{"kind": "postgres", "version": version})
	access := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"PRIV": {Visibility: "private", Owner: "carol@example.com"}}, map[string]string{"alice@example.com": "full", "ada@example.com": "full", "carol@example.com": "full", "hidden-viewer@example.com": "full", "boundary-viewer@example.com": "full", "terminal-viewer@example.com": "full", "queue-viewer@example.com": "full", "restricted-viewer@example.com": "restricted", wiredMember: "full", wiredOutsider: "full"})
	s := &pageAccountingSuite{e: e, stack: stack, db: db, inputs: inputs, out: out, access: access, pods: pods, pod: pod, public: stack.exports["AGENT_SECRETS_URL"], dsn: dsn}
	s.sourcePID = pid
	s.configure(t)
	s.source(t)
	s.corpus(t)
	s.stop(t)
	s.history(t, 1)
	s.migrate(t)
	s.measureScale(t, "one_times")
	if !e.smoke && (label == "head" || label == "changed_tenfold_stream" || label == "dropped_membership_indexes") {
		s.history(t, 10)
		s.migrate(t)
		s.measureScale(t, "tenfold")
	}
	if label == "head" || slices.Contains([]string{"delete_overdue_membership_on_dismiss", "delay_interval_until_sweep", "disable_old_writer_trigger", "stale_backfill_resurrect"}, label) {
		s.writers(t)
	}
	s.stop(t)
	if label == "head" {
		s.membershipReference(t)
		e.require(t, "latency", len(e.latencies) > 0)
		e.write(t, map[string]any{"kind": "latency", "quantiles": pageAccountingQuantiles(e.latencies), "tenfold_quantiles": pageAccountingQuantiles(e.tenfold), "tenfold_p99_target_seconds": 2, "relayed_deadline_seconds": wire.RelayedDeadline.Seconds()})
		if !e.smoke && pageAccountingQuantile(e.tenfold, 99) > 2 {
			e.fail(t, "tenfold_p99", "response-time distribution exceeds 2 seconds")
		}
	}
	if unjudged {
		t.Fatal("owned process teardown was not judged")
	}
	e.completed = true
}

type pageAccountingEvidence struct {
	file               *os.File
	label              string
	manifest           pageAccountingInput
	failed, rows       map[string]bool
	completed, smoke   bool
	latencies, tenfold []float64
	calls              int
	causes             map[string]bool
}

func (e *pageAccountingEvidence) write(t testing.TB, v any) {
	t.Helper()
	if err := json.NewEncoder(e.file).Encode(v); err != nil {
		t.Fatal(err)
	}
	if err := e.file.Sync(); err != nil {
		t.Fatal(err)
	}
}
func (e *pageAccountingEvidence) fail(t testing.TB, reason, detail string) {
	t.Helper()
	e.failed[reason] = true
	e.write(t, map[string]any{"kind": "failure", "reason": reason, "detail": detail})
}
func (e *pageAccountingEvidence) check(t testing.TB, err error) bool {
	t.Helper()
	if err == nil {
		return true
	}
	var failure *pageAccountingFailure
	if !errors.As(err, &failure) {
		t.Fatal(err)
	}
	e.fail(t, failure.Reason, failure.Detail)
	return false
}
func (e *pageAccountingEvidence) require(t testing.TB, row string, ok bool) {
	t.Helper()
	e.rows[row] = ok
	e.write(t, map[string]any{"row": row, "passed": ok})
	if !ok {
		e.fail(t, row, "required assertion failed")
	}
}
func (e *pageAccountingEvidence) finish(t *testing.T) {
	defer e.file.Close()
	verdict, control := "PASS", "not-a-control"
	if len(e.failed) > 0 {
		verdict = "FAIL"
	}
	if !e.completed || t.Failed() {
		verdict = "UNKNOWN"
	}
	if e.label != "head" {
		control = "UNJUDGED"
		if verdict == "FAIL" && e.controlCaught() {
			control = "CAUGHT"
		} else {
			verdict = "UNKNOWN"
		}
	}
	if e.smoke && verdict == "PASS" {
		verdict = "SMOKE_PASS"
	}
	e.write(t, map[string]any{"row": "summary", "verdict": verdict, "control": control, "failed": e.failed, "rows": e.rows, "causes": e.causes, "calls": e.calls, "candidate_sha256": e.manifest.Candidate, "source_parent_commit": e.manifest.Parent, "smoke": e.smoke})
	t.Logf("page-accounting verdict=%s control=%s calls=%d evidence=%s", verdict, control, e.calls, e.file.Name())
	if verdict != "PASS" && verdict != "SMOKE_PASS" {
		t.Errorf("page-accounting %s control=%s", verdict, control)
	}
}
func (e *pageAccountingEvidence) cause(t testing.TB, name string, observed bool) {
	t.Helper()
	if e.causes == nil {
		e.causes = map[string]bool{}
	}
	if _, exists := e.causes[name]; exists {
		t.Fatal("duplicate page-accounting control cause: ", name)
	}
	e.causes[name] = observed
	e.write(t, map[string]any{"kind": "control-cause", "cause": name, "observed": observed})
}

func (e *pageAccountingEvidence) controlCaught() bool {
	if len(e.failed) != 1 || !e.failed[e.manifest.MustFail] {
		return false
	}
	var required []string
	switch e.label {
	case "changed_tenfold_stream":
		required = []string{"changed_record/eligible", "changed_record/oracle_mismatch", "cross_scale/primary", "cross_scale/anyone_queue"}
	case "dropped_membership_indexes":
		for _, scale := range []string{"one_times", "tenfold"} {
			required = append(required, "indexes_dropped/"+scale)
			for _, phase := range []string{"post_write_pre_vacuum", "post_vacuum"} {
				required = append(required, "page/"+scale+"/"+phase)
				for _, mode := range []struct {
					name    string
					warmups int
				}{{"force_custom_plan", 0}, {"force_generic_plan", 0}, {"auto", 0}, {"auto", 5}} {
					required = append(required, fmt.Sprintf("budget/%s/%s/%s/%d", scale, phase, mode.name, mode.warmups))
				}
			}
		}
	default:
		return true
	}
	if e.smoke || len(e.causes) != len(required) {
		return false
	}
	for _, name := range required {
		if !e.causes[name] {
			return false
		}
	}
	return true
}

func pageAccountingQuantile(values []float64, n int) float64 {
	if len(values) == 0 {
		return 0
	}
	v := slices.Clone(values)
	slices.Sort(v)
	return v[max(0, (len(v)*n+99)/100-1)]
}
func pageAccountingQuantiles(values []float64) map[string]float64 {
	return map[string]float64{"p50_seconds": pageAccountingQuantile(values, 50), "p95_seconds": pageAccountingQuantile(values, 95), "p99_seconds": pageAccountingQuantile(values, 99)}
}

type pageAccountingSuite struct {
	e                                                                               *pageAccountingEvidence
	stack                                                                           *pendingStack
	db                                                                              *pgx.Conn
	inputs, out, public, dsn, base, scale, physical, secrets, profiles, accessToken string
	access                                                                          *projectaccesstest.Server
	pods                                                                            podclient.Pods
	pod                                                                             podclient.Pod
	broker                                                                          *brokerProcess
	relay                                                                           *pgrelay.Relay
	nonce                                                                           *pgx.Conn
	visible, hidden, bodyIDs, anyoneIDs                                             []string
	writerID, writerRequest                                                         string
	accessURL                                                                       string
	visibilityActive                                                                atomic.Bool
	visibilityOpen                                                                  atomic.Bool
	peerStarted                                                                     time.Time
	epoch                                                                           *pageAccountingEpoch
	guard                                                                           *pageAccountingGuard
	configuration                                                                   string
	sourcePID                                                                       int
	visibilityChecks                                                                atomic.Int64
	setupM2                                                                         uint64
	fixedLists                                                                      map[string]map[string]pageAccountingOracle
	changedRecord                                                                   string
	// complete is the in-process complete reader of the measured broker (completeReader), built
	// from completeEnv, closeComplete releases it, and approveURL is the approve_url that broker
	// gives a record.
	complete      *requests.Machine
	completeEnv   map[string]string
	closeComplete func()
	approveURL    func(recordID string) string
}

// brokerEnv is the environment start gives the measured broker over pendingEnv: the stack
// broker's own, with dsn as its database, and this suite's listeners, public URL, secrets,
// profiles, project access and sweep interval.
func (s *pageAccountingSuite) brokerEnv(dsn string) map[string]string {
	env := map[string]string{}
	for k, v := range s.stack.brokerEnv {
		env[k] = v
	}
	for k, v := range map[string]string{"BROKER_DATABASE_URL": dsn, "BROKER_LISTEN_ADDR": "127.0.0.1:0", "BROKER_METRICS_LISTEN_ADDR": "127.0.0.1:0", "BROKER_PUBLIC_URL": s.public, "BROKER_MEMORY_SECRETS_FILE": s.secrets, "BROKER_PROFILES_FILE": s.profiles, "BROKER_PROJECT_ACCESS_URL": s.accessURL, "BROKER_PROJECT_ACCESS_TOKEN_FILE": s.accessToken, "BROKER_SWEEP_SECONDS": "60"} {
		env[k] = v
	}
	return env
}

func (s *pageAccountingSuite) start(t *testing.T, dsn string) {
	t.Helper()
	env := s.brokerEnv(pageAccountingDSN(t, dsn, "page-accounting-reader"))
	cmd := exec.Command(filepath.Join(s.inputs, "bin/broker"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = pendingEnv(t)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if err := s.db.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&s.peerStarted); err != nil {
		t.Fatal(err)
	}
	s.broker = &brokerProcess{Process: cmdtest.Start(t, "page-accounting actual broker", cmd)}
	s.e.write(t, map[string]any{"kind": "peer-process-started", "driver": pageAccountingProcessIdentity(t, os.Getpid()), "peer": pageAccountingProcessIdentity(t, s.broker.Cmd.Process.Pid)})
	p := s.broker
	t.Cleanup(func() {
		select {
		case <-p.Exited:
			return
		default:
		}
		_ = p.Cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.Exited:
		case <-time.After(stopWait(t)):
			t.Error("page-accounting broker did not stop")
		}
	})
	s.broker.AwaitListening(t)
	s.base = "http://" + s.broker.Addr
	// Capture all of the real Dispatch relay's subsequent requests at this peer.
	s.stack.front.mu.Lock()
	s.stack.front.head = s.base
	s.stack.front.mu.Unlock()
	s.completeReader(t, env)
}

// completeReader makes s.complete the in-process complete reader (brokerOracleMachine) of a broker
// started with env. The reader takes env as it is, except that it reads s.dsn, the database that
// env's URL reaches (through s.relay when start was given the relay's URL), over a direct
// connection named page-accounting-oracle; the visibility stand counts only the open transactions
// of page-accounting-reader. Its audience, public URL and approval page are env's, so a record
// that the broker verifies verifies for it, and its approveURL is the broker's (server.approveURL):
// the public URL's page of the record when sign-in is on (the only case where the broker builds
// that page), and "" otherwise. A start whose env equals the last one keeps the reader; a changed
// env (writers' fixture, boundaries' clock) releases the old reader before building a new one. The
// reader's cleanup belongs to t, so start must get the test's own t.
func (s *pageAccountingSuite) completeReader(t *testing.T, env map[string]string) {
	t.Helper()
	dsn := pageAccountingDSN(t, s.dsn, "page-accounting-oracle")
	env = maps.Clone(env)
	env["BROKER_DATABASE_URL"] = dsn
	if s.complete != nil && maps.Equal(env, s.completeEnv) {
		return
	}
	if s.closeComplete != nil {
		s.closeComplete()
		s.complete, s.completeEnv, s.closeComplete = nil, nil, nil
	}
	m, cfg, closeComplete := brokerOracleMachine(t, env, dsn)
	s.complete, s.completeEnv, s.closeComplete = m, env, closeComplete
	s.approveURL = func(recordID string) string {
		if cfg.SignInOff {
			return ""
		}
		return cfg.PublicURL + "/approve/" + recordID
	}
}
func (s *pageAccountingSuite) stop(t *testing.T) {
	t.Helper()
	s.releaseGuard(t)
	if s.broker != nil {
		driver := pageAccountingProcessIdentity(t, os.Getpid())
		peer := pageAccountingProcessIdentity(t, s.broker.Cmd.Process.Pid)
		s.e.write(t, map[string]any{"kind": "peer-process-stopping", "driver": driver, "parent": pageAccountingProcessIdentity(t, os.Getppid()), "peer": peer})
		if peer["pgid"] != strconv.Itoa(s.broker.Cmd.Process.Pid) || peer["pgid"] == driver["pgid"] {
			t.Fatal("owned peer must have a process group separate from the driver")
		}
		membershipStopBroker(t, s.broker)
		s.e.write(t, map[string]any{"kind": "peer-process-stopped", "pid": s.broker.Cmd.Process.Pid, "native_exit": s.broker.Cmd.ProcessState.ExitCode(), "output": s.broker.Log()})
		s.broker = nil
	}
	if s.nonce != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), stopWait(t))
		defer cancel()
		_ = s.nonce.Close(ctx)
		s.nonce = nil
	}
}
func (s *pageAccountingSuite) source(t *testing.T) { s.start(t, s.dsn) }
func (s *pageAccountingSuite) migrate(t *testing.T) {
	t.Helper()
	cmd := exec.Command(filepath.Join(s.inputs, "bin/broker"), "migrate")
	cmd.Env = append(pendingEnv(t), "BROKER_DATABASE_URL="+s.dsn)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal("actual page-accounting cipherd migrate failed")
	}
	progress := membershipRead(t, s.db)
	s.e.write(t, map[string]any{"kind": "migrate", "command": []string{cmd.Path, "migrate"}, "exit_code": 0, "readback": string(raw), "progress": progress, "valid_indexes": membershipIndexValidity(t, s.db)})
	if !progress.complete() || !membershipIndexValidity(t, s.db) {
		t.Fatal("actual migrate did not activate complete indexed generation")
	}
}
func (s *pageAccountingSuite) measureScale(t *testing.T, scale string) {
	t.Helper()
	s.scale = scale
	// Each peer may commit real expiry work after its guard is released. Never
	// restore that polluted database for another configuration or scale.
	template := s.copySource(t)
	sourceDSN, sourceDB := s.dsn, s.db
	for _, configuration := range []string{"primary", "anyone_queue"} {
		s.configuration = configuration
		s.dsn = testdb.DatabaseOn(t, sourceDSN, template, "page_accounting_epoch")
		s.db = membershipConnect(t, s.dsn)
		// The boot sweep must finish successfully, not roll back on the obsolete
		// cancellation events that staging will narrowly normalize.
		membershipSQL(t, s.db, `update requests r set state='cancelled',decided_at=coalesce(r.decided_at,clock_timestamp()) from page_accounting_source_checkpoint c where r.id=c.id and r.state='pending'`)
		s.reader(t)
		s.stageEpoch(t)
		s.physical = "post_write_pre_vacuum"
		if s.e.label == "changed_tenfold_stream" {
			s.compareScaleLists(t)
		}
		if configuration == "primary" && s.e.label == "dropped_membership_indexes" {
			s.dropMembershipIndexes(t)
		}
		for _, phase := range []string{"post_write_pre_vacuum", "post_vacuum"} {
			s.physical = phase
			if phase == "post_vacuum" {
				s.vacuum(t)
			}
			if s.e.label == "head" {
				s.matrix(t)
			} else if configuration == "primary" && !slices.Contains([]string{"changed_tenfold_stream", "delete_overdue_membership_on_dismiss", "delay_interval_until_sweep", "disable_old_writer_trigger", "stale_backfill_resurrect"}, s.e.label) {
				s.controlPage(t)
			}
		}
		s.releaseGuard(t)
		s.epoch = nil
		s.stop(t)
		ctx, cancel := testdb.DropContext(t)
		if err := s.db.Close(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
	}
	s.dsn, s.db, s.configuration = sourceDSN, sourceDB, ""
}

func (s *pageAccountingSuite) call(t *testing.T, scenario, login string, states []string, after string, limit int) (wire.PendingResponse, pageAccountingBatch, float64, bool) {
	t.Helper()
	s.e.calls++
	witnessBefore, witnessOK := s.observeEpoch(t, "before")
	if !witnessOK {
		return wire.PendingResponse{}, pageAccountingBatch{}, 0, false
	}
	physicalBefore := s.physicalState(t)
	query := pendingQuery(login, states, strconv.Itoa(limit))
	if after != "" {
		query += "&after=" + url.QueryEscape(after)
	}
	client, target, token := http.DefaultClient, s.base+"/v1/pending?"+query, pendingToken(t, s.stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"])
	relayed := scenario == "real_dispatch_empty"
	if relayed {
		client = pendingSignIn(t, s.stack.exports["DISPATCH_URL"], login)
		target = s.stack.exports["DISPATCH_URL"] + "/api/v1/credential-requests"
		token = ""
	}
	begin, end := "select 'page-begin-"+rand.Text()+"'", "select 'page-end-"+rand.Text()+"'"
	if _, err := s.nonce.Exec(t.Context(), begin); err != nil {
		t.Fatal(err)
	}
	s.visibilityChecks.Store(0)
	s.visibilityOpen.Store(false)
	s.visibilityActive.Store(true)
	start := time.Now()
	status, raw, fetchErr := pendingFetch(t.Context(), client, "GET", target, token, nil)
	elapsed := time.Since(start).Seconds()
	s.visibilityActive.Store(false)
	if _, err := s.nonce.Exec(t.Context(), end); err != nil {
		t.Fatal(err)
	}
	witnessAfter, witnessOK := s.observeEpoch(t, "after")
	capture, err := s.relay.Snapshot().Window(begin, end)
	if err != nil {
		t.Fatal("incomplete nonce-bounded capture: ", err)
	}
	packet := fmt.Sprintf("call-%05d", s.e.calls)
	pendingJSON(t, filepath.Join(s.out, packet+"-wire.json"), capture)
	var answer wire.PendingResponse
	decoded := json.Unmarshal(raw, &answer) == nil
	s.e.latencies = append(s.e.latencies, elapsed)
	if s.scale == "tenfold" {
		s.e.tenfold = append(s.e.tenfold, elapsed)
	}
	if elapsed >= wire.RelayedDeadline.Seconds() {
		s.e.fail(t, "relayed_deadline", fmt.Sprintf("call %d took %g seconds", s.e.calls, elapsed))
	}
	batch, traceErr := pageAccountingTrace(capture, limit)
	ok := s.e.check(t, traceErr) && witnessOK
	if s.visibilityOpen.Load() {
		s.e.fail(t, "visibility_snapshot", "a visibility RPC overlapped an open broker transaction")
		ok = false
	}
	s.e.write(t, map[string]any{"kind": "visibility-transaction-boundary", "call": s.e.calls, "external_questions": s.visibilityChecks.Load(), "transaction_closed": !s.visibilityOpen.Load()})
	s.e.write(t, map[string]any{"kind": "http-page", "call": s.e.calls, "scenario": scenario, "scale": s.scale, "configuration": s.configuration, "physical": s.physical, "physical_before": physicalBefore, "physical_after": s.physicalState(t), "witness_before": witnessBefore, "witness_after": witnessAfter, "query": query, "status": status, "transport_failed": fetchErr != nil, "response": json.RawMessage(raw), "response_seconds": elapsed, "wire_file": packet + "-wire.json", "batch": batch})
	if fetchErr != nil || status != 200 || !decoded || !relayed && answer.NextAfter == nil || relayed && answer.NextAfter != nil {
		s.e.fail(t, "http_page", "actual explicit page did not return a complete successful envelope")
		ok = false
	}
	if traceErr != nil {
		return answer, batch, 0, false
	}
	var reportedTotal float64
	for _, mode := range []struct {
		name    string
		warmups int
	}{{"force_custom_plan", 0}, {"force_generic_plan", 0}, {"auto", 0}, {"auto", 5}} {
		counts := pageAccountingReplay(t, s.db, batch, mode.name, mode.warmups)
		if s.e.label == "drop_loading_from_total" {
			counts.T = counts.S
		}
		if s.e.label == "multiply_denominator" {
			counts.Denominator = counts.C * 8
		}
		validationErr := pageAccountingValidate(counts)
		if !s.e.check(t, validationErr) {
			ok = false
		}
		if s.e.label == "dropped_membership_indexes" {
			var failure *pageAccountingFailure
			caught := errors.As(validationErr, &failure) && failure.Reason == "selection_budget" && counts.H <= 44*float64(counts.C)
			s.e.cause(t, fmt.Sprintf("budget/%s/%s/%s/%d", s.scale, s.physical, mode.name, mode.warmups), caught)
		}
		s.e.write(t, map[string]any{"kind": "page-accounting", "call": s.e.calls, "scenario": scenario, "scale": s.scale, "physical": s.physical, "mode": mode.name, "warmups": mode.warmups, "approver_fanout": len(batch.Approvers), "group_fanout": max(0, len(batch.Approvers)-2), "response_seconds": elapsed, "counts": counts})
		reportedTotal = max(reportedTotal, counts.T)
	}
	_, finalWitnessOK := s.observeEpoch(t, "after-accounting-replay")
	ok = finalWitnessOK && ok
	return answer, batch, reportedTotal, ok
}

func pageAccountingDecodeCursor(raw string) (membershipListKey, error) {
	var cursor struct {
		Key membershipListKey `json:"key"`
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err == nil {
		err = json.Unmarshal(decoded, &cursor)
	}
	if err == nil && (cursor.Key.ID == "" || cursor.Key.CreatedAt.IsZero()) {
		err = fmt.Errorf("empty cursor key")
	}
	return cursor.Key, err
}
