//go:build multiprocess

package main

// Writer input contract (test-only): AUDIT_SOURCE_ROOT is the manifest's tested source tree.
// AUDIT_SOURCE_CHECK is the prebuilt store test binary that holds the canonical source invariant.
// AUDIT_WRITER_CATALOG is the head's store/audit_writer_test.go, shared by all three releases.
// AUDIT_CAPTURE_BASELINE names an output directory for capture-only, and AUDIT_RELEASE_INVENTORY
// then holds the build's record of the inventory files that release may be held to, its own and
// the stand-ins after it, of which the driver takes the first that declares everyAuditRow
// (writerReleaseInventory). Otherwise AUDIT_COMPAT_BASE and AUDIT_COMPAT_PREVIOUS name real
// corpus.json captures. AUDIT_SOURCE_ID identifies the tested commit or pinned image digest, and
// AUDIT_CAPTURE_COMMAND, when set, the capture's recorded command. AUDIT_SEED names the
// writer-missing-held-case seed, which compares the head with a private copy of the base capture
// that lacks one case the base holds. No capture is embedded or invented here.
// The parent entry remains runAuditScenario(t, "writer"), and all binaries come from childInputs.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	writerCompatibility   auditProperty = "writer-compatibility"
	writerCatalogComplete auditProperty = "writer-catalog"
	writerSourceOne       auditProperty = "source-one-writer"
	writerDecisionAtomic  auditProperty = "decision-atomic"
	writerReleaseSession  auditProperty = "release-no-value-session"
	writerReleaseAirlock  auditProperty = "release-no-value-airlock"
	writerAirlockLine     auditProperty = "airlock-call-line"
	writerAirlockNoRow    auditProperty = "airlock-call-no-row"
	writerService                       = "audit-writer"
	writerAccount                       = "system:serviceaccount:example:audit-writer"
	writerLoginAccount                  = "system:serviceaccount:example:audit-writer-login"
	writerPersonAccount                 = "system:serviceaccount:example:audit-person"
	writerVMAccount                     = "audit-writer@example-project.iam.gserviceaccount.com"
	// writerMissingHeldCaseSeed and writerSpecReadRefusedSeed are the writer scenario's seeded
	// controls (scripts/testdata/audit-seeds/writer-missing-held-case.seed and
	// writer-spec-read-refused.seed).
	writerMissingHeldCaseSeed = "writer-missing-held-case"
	writerSpecReadRefusedSeed = "writer-spec-read-refused"

	// writerModelCall is each judged request, of a flow that means it to reach the judge's model,
	// reaching it: the model stand answered a call of that request's own key (writerRig.modelCalled).
	writerModelCall auditProperty = "judged-model-call"
	// writerComparisonControls judges the approved exception's named comparator controls
	// (writerExemptControlResults). No patch or seed declares it, so a comparator control that
	// fails leaves each of their verdicts UNKNOWN: it never stands in for a declared
	// writer-compatibility failure.
	writerComparisonControls auditProperty = "writer-comparison-controls"
)

type writerRun struct {
	in          auditInputs
	evidence    *auditEvidence
	corpus      writerCorpus
	catalog     []writerCatalogRow
	covered     map[writerCatalogRow][]string
	rules       map[string]string
	capture     bool
	interrupted bool
	rigReady    func(*writerRig)
	rigDone     func(*writerRig)
	afterStep   func(*writerRig, writerCaptureCase)
	selected    map[string]bool
	// failed is set when a capture's flow did not pass (captureFlow): the capture is incomplete.
	failed bool
	// flow is the flow (run) whose steps are running, which each step records as its case's Run.
	flow string
	// seed is AUDIT_SEED: "" for the head and a capture, or one of the writer's seeds.
	seed string
	// specReadsRefused counts the judge's spec reads writerSpecReadRefusedSeed's Dispatch refused.
	specReadsRefused atomic.Int64
	// forms is what each tested release's binaries take, read once for each (releaseForms).
	forms map[auditInputs]writerForms
	// judgeTags is the judge tags each tested release's policy load takes, read once for each
	// (judgeTagsOf).
	judgeTags map[auditInputs]writerJudgeTags
	// judge is how the tested release's model judge runs, as its boot line names it (judgeOf).
	judge writerJudge
}

func TestAuditRuntimeWriter(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "writer")
		return
	}
	in := childInputs(t)
	w := &writerRun{in: in, evidence: openAuditEvidence(t, in), covered: map[writerCatalogRow][]string{}, rules: map[string]string{}, capture: os.Getenv("AUDIT_CAPTURE_BASELINE") != "", seed: os.Getenv("AUDIT_SEED")}
	w.selected = runtimeProperties(t, string(writerCompatibility), string(writerComparisonControls), string(writerCatalogComplete), string(writerSourceOne), string(writerDecisionAtomic), string(writerReleaseSession), string(writerReleaseAirlock), string(writerAirlockLine), string(writerAirlockNoRow), string(writerModelCall), auditSeedFaultObserved)
	// The missing-held-case seed judges the head's comparison with the base capture. The
	// spec-read seed judges model reach on the head or in a release capture. Each selects its
	// own property and seed-fault-observed.
	switch {
	case w.seed != "" && w.seed != writerMissingHeldCaseSeed && w.seed != writerSpecReadRefusedSeed:
		t.Fatalf("AUDIT_SEED=%q is no seed of the writer scenario (%s, %s)", w.seed, writerMissingHeldCaseSeed, writerSpecReadRefusedSeed)
	case (w.seed != "") != w.selected[auditSeedFaultObserved]:
		t.Fatalf("%s is selected exactly in a seeded run: AUDIT_SEED=%q", auditSeedFaultObserved, w.seed)
	case w.seed == writerMissingHeldCaseSeed && (w.capture || !w.selected[string(writerCompatibility)]):
		t.Fatalf("the %s seed judges %s on the head and captures no release", w.seed, writerCompatibility)
	case w.seed == writerSpecReadRefusedSeed && !w.selected[string(writerModelCall)]:
		t.Fatalf("the %s seed must select %s", w.seed, writerModelCall)
	}
	finished := false
	t.Cleanup(func() {
		if !finished {
			w.evidence.record(writerCatalogComplete, "scenario-interrupted", auditUnknown, "all real catalog flows finish", "a fatal setup or observation stopped the scenario")
		}
	})
	catalogPath := os.Getenv("AUDIT_WRITER_CATALOG")
	if !filepath.IsAbs(catalogPath) {
		w.evidence.unknown(writerCatalogComplete, "catalog-input", true, "AUDIT_WRITER_CATALOG must name the shared source inventory by absolute path")
		return
	}
	var err error
	w.catalog, w.corpus.CatalogSHA256, err = writerCatalog(catalogPath)
	if err != nil {
		w.evidence.unknown(writerCatalogComplete, "catalog-input", true, err.Error())
		return
	}
	w.corpus.Version, w.corpus.Source = writerCorpusVersion, os.Getenv("AUDIT_SOURCE_ID")
	w.corpus.Command = os.Getenv("AUDIT_CAPTURE_COMMAND")
	if w.corpus.Command == "" {
		w.corpus.Command = strings.Join(os.Args, " ")
	}
	w.corpus.SQL = writerCaptureSQL
	w.corpus.BrokerSHA256, err = writerHashFile(in.broker)
	if err != nil || w.corpus.Source == "" {
		w.evidence.unknown(writerCompatibility, "source-input", true, "AUDIT_SOURCE_ID and a readable tested broker are required")
		return
	}
	if w.capture {
		w.corpus.Inventory, err = writerReleaseInventory(os.Getenv("AUDIT_RELEASE_INVENTORY"))
		if err != nil {
			w.evidence.unknown(writerCompatibility, "release-inventory", "the release's own producer inventory, or the stand-in its source needs", err.Error())
			return
		}
		w.evidence.record(writerCompatibility, "release-inventory", auditPass, "the producer inventory this release's capture is held to", w.corpus.Inventory.source())
	}
	if !w.capture && w.wants(writerSourceOne) {
		w.sourceInvariant(t)
	}
	producers := w.capture || w.wants(writerCatalogComplete) || w.wants(writerCompatibility) || w.wants(writerAirlockLine) || w.wants(writerAirlockNoRow) || w.wants(writerModelCall)
	if producers {
		w.producerFlows(t)
	}
	if !w.capture {
		w.atomicFlows(t)
	}
	if producers {
		w.finish(t)
	}
	finished = !w.interrupted
	if finished {
		w.evidence.record("", "scenario-complete", auditPass, true, true)
	}
}

// Each flow must return normally. Assertion failures still complete a causal control,
// but Fatal, Skip and panic leave the scenario incomplete. In a capture, a step the release's own
// route refused with a 4xx answer ends its flow as a completed one (writerFlowRefused), and any
// other flow that does not pass fails writer-compatibility (captureFlow).
func (w *writerRun) run(t *testing.T, name string, flow func(*testing.T)) {
	completed := false
	w.flow = name
	passed := t.Run(name, func(t *testing.T) {
		defer func() {
			if v := recover(); v != nil {
				if _, refused := v.(writerFlowRefused); !refused {
					w.captureFlow(name, false, false)
					panic(v)
				}
				completed = true
			}
		}()
		flow(t)
		completed = true
	})
	w.interrupted = w.interrupted || !completed
	w.captureFlow(name, completed, passed)
}

// captureFlow judges, in a capture, how one of its flows ended (writerCaptureFlow). A flow that did
// not pass leaves the capture incomplete; a head run judges none here.
func (w *writerRun) captureFlow(name string, completed, passed bool) {
	if !w.capture {
		return
	}
	expected := "the flow ends, or stops at a step the release's own route refused with a 4xx answer, and fails no expectation"
	switch status, why := writerCaptureFlow(completed, passed); status {
	case auditPass:
	case auditUnknown:
		w.failed = true
		w.evidence.unknown(writerCompatibility, "capture-flow/"+name, expected, why)
	default:
		w.failed = true
		w.evidence.judge(writerCompatibility, "capture-flow/"+name, false, expected, why)
	}
}

// writerCaptureFlow is the status writer-compatibility takes for one flow of a capture, and why,
// from whether the flow returned or stopped at its release's own refusal (completed) and whether
// its subtest passed. Only a flow that did both passes. One that completed after a failed
// expectation fails, as one that stopped otherwise does (a failed check, a transport error, a 5xx
// answer or a crash), and a skipped one is UNKNOWN.
func writerCaptureFlow(completed, passed bool) (auditStatus, string) {
	switch {
	case completed && passed:
		return auditPass, ""
	case completed:
		return auditFail, "the flow ended after a failed expectation (failure-sites.json names where)"
	case passed:
		return auditUnknown, "the flow was skipped"
	default:
		return auditFail, "the flow stopped otherwise: a failed expectation, a transport error, a 5xx answer or a crash (failure-sites.json names where)"
	}
}

func (w *writerRun) producerFlows(t *testing.T) {
	w.enrollmentFlows(t)
	w.requestFlows(t)
	w.credentialFlows(t)
	w.judgedFlows(t)
	w.policyFlows(t)
	w.airlockFlows(t)
}

func (w *writerRun) wants(property auditProperty) bool {
	return w.selected == nil || w.selected[string(property)]
}

func (w *writerRun) substitute(from, to string) {
	if from == "" {
		return
	}
	// A reused request/grant keeps its first semantic identity.
	if w.rules[from] != "" {
		return
	}
	w.rules[from] = to
}

func (w *writerRun) substitutions() []writerSubstitution {
	keys := make([]string, 0, len(w.rules))
	for key := range w.rules {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]writerSubstitution, 0, len(keys))
	for _, key := range keys {
		out = append(out, writerSubstitution{key, w.rules[key]})
	}
	return out
}

func (w *writerRun) sourceInvariant(t *testing.T) {
	root := os.Getenv("AUDIT_SOURCE_ROOT")
	if !filepath.IsAbs(root) {
		w.evidence.unknown(writerSourceOne, "tested-source", true, "AUDIT_SOURCE_ROOT must come from the tested binary manifest")
		return
	}
	binary := os.Getenv("AUDIT_SOURCE_CHECK")
	if !filepath.IsAbs(binary) {
		w.evidence.unknown(writerSourceOne, "tested-source", true, "AUDIT_SOURCE_CHECK must name the prebuilt canonical source invariant")
		return
	}
	cmd := exec.Command(binary, "-test.v", "-test.run=^TestOnlyTheAuditWriterInsertsIntoAudit$", "-test.timeout=1m")
	cmd.Dir = filepath.Join(root, "packages", "envoy", "internal", "cipher", "store")
	out, err := cmd.CombinedOutput()
	// Only Go's named verdict is read from the output; none of the output is kept.
	named := strings.Contains(string(out), "--- PASS: TestOnlyTheAuditWriterInsertsIntoAudit") || strings.Contains(string(out), "--- FAIL: TestOnlyTheAuditWriterInsertsIntoAudit")
	if !named {
		w.evidence.unknown(writerSourceOne, "tested-source", "canonical invariant executes", "source invariant did not produce its own non-skipped verdict")
		return
	}
	w.evidence.judge(writerSourceOne, "tested-source", err == nil, "only AppendAudit inserts production audit rows", map[string]any{"canonical_assertion_failed": err != nil, "source_root": root})
}

type writerRig struct {
	w            *writerRun
	t            *testing.T
	db           *pgx.Conn
	dbURL        string
	front        *front
	broker       *brokerProcess
	issuer       *oidctest.Issuer
	key          *oidctest.Key
	dispatch     *projectaccesstest.Server
	secrets      string
	env          []string
	enrollCounts map[string]int
	// mu guards inStep, set while a step's action runs, and last: the last answer of the release's
	// that the action received and that no check of the action accepted (forget).
	mu     sync.Mutex
	inStep bool
	last   *writerAnswer
}

// writerAnswer is one answer a rig received while a step's action ran: the release's own, from a
// front's broker or from its airlock proxy, or one that is not: the front's 502 when it could not
// reach the broker, or an upstream service's answer that the airlock proxy relayed.
type writerAnswer struct {
	writerResponse
	broker bool
}

// writerRefusal is the panic a capture step's action raises at a failed check bound to the
// release's own 4xx answer: the step records it as its refusal (writerRig.act).
type writerRefusal struct{ answer writerResponse }

// writerFlowRefused is the panic that ends a capture's flow after the step its release refused,
// which writerRun.run recovers.
type writerFlowRefused struct{}

// newFront is a front (approval_page_test.go) of this rig alone, whose proxy also keeps, while a
// step's action runs, the last answer the broker behind it gave, CLI and browser requests
// included: method, path and status, never a query, a header or a body. When it cannot reach
// the broker it answers 502, which it keeps as its own answer, not the broker's.
func (r *writerRig) newFront() *front {
	f := &front{}
	f.Server = httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(f.backend.Load())
			p.Out.Host = p.In.Host
		},
		ModifyResponse: func(res *http.Response) error {
			r.answered(writerResponse{Method: res.Request.Method, Path: res.Request.URL.Path, Status: res.StatusCode}, true)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, _ error) {
			r.answered(writerResponse{Method: req.Method, Path: req.URL.Path, Status: http.StatusBadGateway}, false)
			w.WriteHeader(http.StatusBadGateway)
		},
	})
	r.t.Cleanup(f.Close)
	return f
}

func (r *writerRig) answered(answer writerResponse, broker bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inStep {
		r.last = &writerAnswer{answer, broker}
	}
}

// forget drops the answer a step's action received last. A check that accepts an answer forgets
// it, a 4xx the check expects included, and so does a CLI run or an airlock call as it begins: a
// failed check is bound only to an answer of the operation it judges, never to an earlier one.
func (r *writerRig) forget() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = nil
}

// refusal is the answer that lets a capture stop a flow: in a release capture alone, while a step's
// action runs, the last answer the action received, when it is a 4xx of the release's own route
// that no check accepted (forget). A head run, a step's setup, an accepted answer, a 5xx answer,
// the front's own 502 and an upstream's answer that the airlock proxy relayed never are.
func (r *writerRig) refusal() (writerResponse, bool) {
	if !r.w.capture {
		return writerResponse{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.inStep || r.last == nil || !r.last.broker || r.last.Status < 400 || r.last.Status > 499 {
		return writerResponse{}, false
	}
	return r.last.writerResponse, true
}

// fatalf fails the test as t.Fatalf does, except at the release's own refusal of the operation
// whose check failed (refusal), which it hands to the step instead.
func (r *writerRig) fatalf(format string, args ...any) {
	r.t.Helper()
	if answer, ok := r.refusal(); ok {
		panic(writerRefusal{answer})
	}
	r.t.Fatalf(format, args...)
}

// status judges the status of an HTTP answer. It accepts the wanted one (forget). Another fails
// the check at the release's own refusal only when that refusal is the answer it judged, of the
// same status, and fails the test otherwise.
func (r *writerRig) status(got, want int) {
	r.t.Helper()
	if got == want {
		r.forget()
		return
	}
	if answer, ok := r.refusal(); ok && answer.Status == got {
		panic(writerRefusal{answer})
	}
	r.t.Fatalf("broker HTTP status %d, want %d (body withheld)", got, want)
}

// exited judges the exit code of a CLI run. It accepts one of want (forget). Another fails the
// check at the release's own refusal of the run's last request, when it had one (fatalf): the exit
// code alone is never a refusal.
func (r *writerRig) exited(what string, code int, want ...int) {
	r.t.Helper()
	if slices.Contains(want, code) {
		r.forget()
		return
	}
	r.fatalf("%s exited %d (output withheld)", what, code)
}

func (r *writerRig) decode(data []byte, into any) {
	r.t.Helper()
	if json.Unmarshal(data, into) != nil {
		r.fatalf("broker response was not the required JSON shape (body withheld)")
	}
}

// act runs a step's action and answers the release's refusal that stopped it, or nil.
func (r *writerRig) act(action func()) (refused *writerResponse) {
	r.mu.Lock()
	r.inStep, r.last = true, nil
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.inStep = false
		r.mu.Unlock()
		if v := recover(); v != nil {
			refusal, ok := v.(writerRefusal)
			if !ok {
				panic(v)
			}
			refused = &refusal.answer
		}
	}()
	action()
	return nil
}

func (w *writerRun) rig(t *testing.T, extra ...string) *writerRig {
	t.Helper()
	// An empty database lets the TESTED binary install its own schema. In particular, an old
	// capture never receives the driver's expansion through storetest.URL's migrated template.
	r := &writerRig{w: w, t: t, dbURL: storetest.DatabaseURL(t), issuer: oidctest.New(t), enrollCounts: map[string]int{}}
	r.front = r.newFront()
	database, err := url.Parse(r.dbURL)
	if err != nil {
		t.Fatal("parse scenario database identity")
	}
	w.substitute(strings.TrimPrefix(database.Path, "/"), "@scenario-database")
	r.key = r.issuer.PublishKey(t, "writer-key")
	ciphertest.SignIn(r.issuer, r.key)
	r.dispatch = projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"ACME": {Visibility: "public", Owner: ada}}, map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull, carol: projectaccess.MemberFull})
	r.secrets = writeTempFile(t, "writer-secrets.json", []byte(`{"secrets":[
		{"name":"`+testSecretsPrefix+`writer-auto","tags":{"owner":"shared","tier":"agent"},"value":"writer-auto-value"},
		{"name":"`+testSecretsPrefix+`writer-person","tags":{"owner":"`+ada+`","tier":"agent"},"value":"writer-person-value"},
		{"name":"`+testSecretsPrefix+`writer-human","tags":{"owner":"`+ada+`","tier":"human"},"value":"writer-human-value"},
		{"name":"`+testSecretsPrefix+`writer-project","tags":{"owner":"`+ada+`","tier":"human","dispatch-project":"MISSING"},"value":"writer-project-value"}
	]}`))
	r.env = []string{
		"BROKER_DATABASE_URL=" + r.dbURL, "BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=" + r.front.URL,
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + r.secrets,
		"BROKER_K8S_OIDC_ISSUER=" + r.issuer.URL(), "BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_SERVICE_LOGINS=" + writerService + "=" + writerLoginAccount + " audit-person=" + writerPersonAccount,
		"BROKER_SERVICES=" + writerService + "=" + writerAccount, "BROKER_POD_OPERATORS=" + ada + "=" + writerPersonAccount,
		"BROKER_SIGNIN_ISSUER=" + r.issuer.URL(), "BROKER_SIGNIN_CLIENT_ID=" + ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInClientSecretFile(t), "BROKER_SIGNIN_DOMAIN=" + ciphertest.SignInDomain,
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL, "BROKER_API_ACCOUNTS=dispatch=" + apiAccount,
		"BROKER_GOOGLE_OIDC_ISSUER=" + r.issuer.URL(), "BROKER_GOOGLE_OIDC_AUDIENCE=" + machineAudience,
		"BROKER_VM_SERVICES=audit-vm=" + writerVMAccount, "BROKER_SIGNIN_DEVICE_AUDIENCE=" + deviceAudience,
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_PROJECT_ACCESS_URL=" + r.dispatch.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE=" + writeTempFile(t, "writer-dispatch-token", []byte(r.dispatch.Token)),
		"BROKER_LEASE_SECONDS=3600", "BROKER_SWEEP_SECONDS=1", "BROKER_SESSION_CARRY_SECONDS=86400",
	}
	r.boot(extra...)
	r.db = connectToBroker(t, r.dbURL)
	// A serving boot leaves a pending concurrent-index migration, and every file after it, to
	// envoy-broker migrate (store.Store.migrate). A release whose boot says so is migrated by its
	// own command and booted again, so its flows run on its whole schema: the request path of a
	// release after request_secrets_target_locations reads that migration's column.
	if len(recordsWith(r.broker.Log(), "broker: pending migrations require envoy-broker migrate; boot leaves this file and every later pending file unapplied", nil)) > 0 {
		if !fieldsMigrate(t, w.in, r) {
			t.Fatal("the tested broker's migrate command failed")
		}
		r.boot()
	}
	if w.rigReady != nil {
		w.rigReady(r)
	}
	if w.rigDone != nil {
		t.Cleanup(func() { w.rigDone(r) })
	}
	return r
}

func (r *writerRig) boot(extra ...string) {
	if r.broker != nil {
		r.broker.Terminate(r.t)
		if err := r.broker.AwaitExit(r.t); err != nil {
			r.t.Fatal("tested broker did not stop cleanly")
		}
	}
	r.env = append(r.env, extra...)
	r.broker = startBroker(r.t, brokerOptions{Binary: r.w.in.broker, Env: r.env})
	r.front.route(r.t, r.broker)
	r.w.substitute(r.front.URL, "@broker")
	r.w.substitute(r.issuer.URL(), "@issuer")
}

// writerForms is what the tested release's own binaries take, in which a flow writes what it gives
// that release: whether its profiles reader takes a generation member, which orders a changed
// configuration in the head's generation fence (store.CommitPolicyRevision), and whether its
// agent-secrets request takes --target. Each is read from the release's binaries
// (readWriterForms), never from its version or its commit.
type writerForms struct {
	Generation bool `json:"profile_generation"`
	Target     bool `json:"request_target"`
}

// writerNoProfiles is a profiles file that serves no profile and names no generation.
const writerNoProfiles = `{"profiles": []}`

// releaseForms reads the tested release's writerForms once for its binaries, and in a capture
// records them beside its inventory. A release none of whose forms can be read fails the flow, and
// so does a head run whose binaries take either form not: the head's generation fence and its
// requests' targets are what its run exercises, so no reading drops them.
func (w *writerRun) releaseForms(t *testing.T) writerForms {
	t.Helper()
	if forms, ok := w.forms[w.in]; ok {
		return forms
	}
	forms, err := readWriterForms(t, w.in)
	if err != nil {
		t.Fatal(err)
	}
	if !w.capture && (!forms.Generation || !forms.Target) {
		t.Fatalf("the head's own binaries must take a profiles generation and a request target, and read %+v", forms)
	}
	if w.forms == nil {
		w.forms = map[auditInputs]writerForms{}
	}
	w.forms[w.in] = forms
	if w.capture {
		w.evidence.record(writerCompatibility, "release-forms", auditPass, "the forms the release's own profiles check and agent-secrets request take", forms)
	}
	return forms
}

// readWriterForms asks the release's binaries what they take. Generation: its broker's own
// `profiles check`, the boot's own reader, serves a file that names a generation; a release whose
// check refuses that file with its usual failure exit, naming the member, and serves the same file
// without it takes none. Any other answer of the check is no reading, and fails. Target: its
// agent-secrets request lists --target among its flags, beside the --reason every flow gives it.
// Neither keeps any output but those facts.
func readWriterForms(t *testing.T, in auditInputs) (writerForms, error) {
	t.Helper()
	env := []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "HOME=" + t.TempDir()}
	check := func(profiles string) (int, string, error) {
		cmd := exec.Command(in.broker, profilesCommand, profilesCheckCommand, profilesFile(t, profiles))
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil {
			return 0, "", fmt.Errorf("run the tested broker's %s: %v", profilesCheckName, err)
		}
		return cmd.ProcessState.ExitCode(), string(out), nil
	}
	var forms writerForms
	code, out, err := check(atGeneration(t, writerNoProfiles, 1))
	if err != nil {
		return forms, err
	}
	switch {
	case code == 0:
		forms.Generation = true
	case code == 1 && strings.Contains(out, `"generation"`):
		plain, _, err := check(writerNoProfiles)
		if err != nil {
			return forms, err
		}
		if plain != 0 {
			return forms, fmt.Errorf("the tested broker's own %s refuses a profiles generation and exits %d on the same file without one", profilesCheckName, plain)
		}
	default:
		return forms, fmt.Errorf("the tested broker's own %s of a profiles file with a generation exited %d without refusing the member", profilesCheckName, code)
	}
	cmd := exec.Command(in.agentSecrets, "request", "-h")
	cmd.Env = env
	usage, err := cmd.CombinedOutput()
	if err != nil {
		return forms, fmt.Errorf("the tested agent-secrets request -h: %v", err)
	}
	flags := map[string]bool{}
	for line := range strings.Lines(string(usage)) {
		// The flag package lists each flag on a line of its own: two spaces, -name and its type.
		if name, ok := strings.CutPrefix(line, "  -"); ok && len(strings.Fields(name)) > 0 {
			flags[strings.Fields(name)[0]] = true
		}
	}
	if !flags["reason"] {
		return forms, errors.New("the tested agent-secrets request -h lists no --reason flag, so its flags were not read")
	}
	forms.Target = flags["target"]
	return forms, nil
}

// profilesAt is the BROKER_PROFILES_FILE setting of profiles, a profiles file that names no
// generation, at generation where the tested release's own reader takes one (writerForms), and
// as written where its reader refuses the member.
func (r *writerRig) profilesAt(generation int64, profiles string) string {
	r.t.Helper()
	if r.w.releaseForms(r.t).Generation {
		profiles = atGeneration(r.t, profiles, generation)
	}
	return "BROKER_PROFILES_FILE=" + profilesFile(r.t, profiles)
}

// All exchanges keep bodies and credentials private. Evidence stores statuses and lengths only.
func writerHTTP(t *testing.T, client *http.Client, method, target, contentType string, headers map[string]string, body []byte) (int, []byte) {
	t.Helper()
	status, data, err := writerExchange(client, method, target, contentType, headers, body)
	if err != nil {
		t.Fatal("writer HTTP exchange failed (request and credentials withheld)")
	}
	return status, data
}

// writerExchange sends one request and reads its whole answer, or answers why it could not: its
// error never holds the request, a credential or a body.
func writerExchange(client *http.Client, method, target, contentType string, headers map[string]string, body []byte) (int, []byte, error) {
	req, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, errors.New("construct writer HTTP request")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, errors.New("writer HTTP exchange failed")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, nil, errors.New("read writer HTTP response")
	}
	return res.StatusCode, data, nil
}

func (r *writerRig) call(method, path string, by *launcher, session *pod, body any) (int, []byte) {
	r.t.Helper()
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	headers := map[string]string{}
	if by != nil {
		headers["Proof"], err = proof.SignLauncher(by.key, by.credentialID, method, r.front.URL+path, time.Now())
	}
	if session != nil {
		headers["Proof"], err = proof.Sign(session.key, session.enrollmentID, method, r.front.URL+path, time.Now())
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return writerHTTP(r.t, http.DefaultClient, method, r.front.URL+path, "application/json", headers, data)
}

func writerDecode(t *testing.T, data []byte, into any) {
	t.Helper()
	if json.Unmarshal(data, into) != nil {
		t.Fatal("broker response was not the required JSON shape (body withheld)")
	}
}
func writerStatus(t *testing.T, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("broker HTTP status %d, want %d (body withheld)", got, want)
	}
}

func (r *writerRig) login(service, account, uid string) launcher {
	key := proofKey(r.t)
	signed, err := record.Sign(key, r.front.URL, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: "writer-host-" + service + uid, Service: service}}, "", "", nil, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	status, data := r.call(http.MethodPost, "/v1/launcher-credentials/token", nil, nil, map[string]any{"token": mintPodToken(r.t, r.issuer, r.key, account, enrolmentAudience, uid), "request": signed})
	r.status(status, 200)
	var answer struct {
		ID string `json:"credential_id"`
	}
	r.decode(data, &answer)
	if answer.ID == "" {
		r.fatalf("token login returned no credential identity")
	}
	tp, _ := proof.Thumbprint(&key.PublicKey)
	r.w.substitute(tp, "@launcher-key:"+service+uid)
	r.w.substitute(answer.ID, "@credential:"+service+uid)
	return launcher{key: key, credentialID: answer.ID}
}

func (r *writerRig) enroll(by launcher, name, session, claim, slot string, personSession bool) pod {
	key := proofKey(r.t)
	tp, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		r.t.Fatal(err)
	}
	body := map[string]any{"kind": "pod", "runtime_id": name, "thumbprint": tp, "pod_token": mintPodToken(r.t, r.issuer, r.key, writerAccount, enrolmentAudience, name)}
	if personSession {
		body["kind"] = "session"
		delete(body, "pod_token")
	}
	if session != "" {
		body["session_id"] = session
	}
	if claim != "" {
		body["claim"] = claim
	}
	if slot != "" {
		body["slot"] = slot
	}
	status, data := r.call(http.MethodPost, "/v1/enrollments", &by, nil, body)
	r.status(status, 201)
	var answer struct {
		ID string `json:"enrollment_id"`
	}
	r.decode(data, &answer)
	if answer.ID == "" {
		r.fatalf("enrollment returned no identity")
	}
	label := name + slot
	r.enrollCounts[label]++
	if r.enrollCounts[label] > 1 {
		label += "/" + strconv.Itoa(r.enrollCounts[label])
	}
	r.w.substitute(answer.ID, "@enrollment:"+label)
	r.w.substitute(tp, "@session-key:"+label)
	return pod{runtimeID: name, key: key, enrollmentID: answer.ID}
}

func (r *writerRig) cliPod(by launcher, name string) requesterSession {
	// Existing helper uses the actual keygen and enrollment protocol. It logs no signed body.
	pods := podBroker{t: r.t, base: r.front.URL, issuer: r.issuer, key: r.key, audience: enrolmentAudience}
	s := enrolCLIPod(r.t, r.w.in.agentSecrets, pods, by, writerService, writerAccount, name)
	r.w.substitute(s.enrollmentID, "@enrollment:"+name)
	var tp string
	if err := r.db.QueryRow(context.Background(), `select thumbprint from enrollments where id=$1`, s.enrollmentID).Scan(&tp); err != nil {
		r.t.Fatal(err)
	}
	r.w.substitute(tp, "@session-key:"+name)
	return s
}

// cli runs the supplied agent-secrets against the rig's front. Its exit code is no answer of the
// release's: a caller judges it with exited, whose failure is bound to the run's own requests.
func (r *writerRig) cli(s requesterSession, args ...string) (int, []byte) {
	r.forget()
	cmd := exec.Command(r.w.in.agentSecrets, args...)
	cmd.Env = agentSecretsEnv(r.front.URL, s.keyDir)
	var out, errs bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errs
	err := cmd.Run()
	if cmd.ProcessState == nil {
		r.t.Fatalf("start supplied agent-secrets: %v", err)
	}
	return cmd.ProcessState.ExitCode(), out.Bytes()
}

type writerAsk struct {
	ID     string  `json:"request_id"`
	State  string  `json:"state"`
	Grant  *string `json:"grant_id"`
	Record *string `json:"record_id"`
}

func (r *writerRig) asked(data []byte, label string) writerAsk {
	var a writerAsk
	r.decode(data, &a)
	if a.ID == "" {
		r.fatalf("request returned no identity")
	}
	r.w.substitute(a.ID, "@request:"+label)
	if a.Grant != nil {
		r.w.substitute(*a.Grant, "@grant:"+label)
	}
	if a.Record != nil {
		r.w.substitute(*a.Record, "@record:"+label)
	}
	return a
}
func (r *writerRig) ask(p pod, label, secret string) writerAsk {
	signed, err := record.Sign(p.key, r.front.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: secret, Actions: []string{"inject"}}}, "writer asks "+label, "", nil, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	status, data := r.call(http.MethodPost, "/v1/requests", nil, &p, map[string]any{"request": signed})
	r.status(status, 200)
	return r.asked(data, label)
}
func (r *writerRig) askCLI(s requesterSession, label, secret string) writerAsk {
	code, data := r.cli(s, "request", secret, "--reason", "writer asks "+label, "--json")
	r.exited("CLI request", code, 0, cliExitPending, cliExitDenied)
	return r.asked(data, label)
}
func (r *writerRig) end(by launcher, p pod) {
	status, _ := r.call(http.MethodDelete, "/v1/enrollments/"+p.enrollmentID, &by, nil, nil)
	r.status(status, 204)
}
func (r *writerRig) sql(query string, args ...any) {
	if _, err := r.db.Exec(context.Background(), query, args...); err != nil {
		r.t.Fatal(err)
	}
}
func (r *writerRig) count(query string, args ...any) int {
	var n int
	if err := r.db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}
func (r *writerRig) await(query string, args ...any) {
	if !auditWait(20*time.Second, func() bool { return r.count(query, args...) > 0 }) {
		r.t.Fatal("real producer did not reach its expected committed state")
	}
}

// writerCaptureSQL is the query each step captures its committed rows with, recorded in the corpus.
const writerCaptureSQL = "select kind, actor, coalesce(enrollment_id::text,''), coalesce(request_id::text,''), coalesce(grant_id::text,''), detail from audit where id > $1 order by id"

// writerSiteOf names the producer site of one committed row of a step, from its kind and detail:
// the flow supplies it, never audit.Forms or the event kind alone.
type writerSiteOf func(row writerCapturedRow, detail map[string]any) string

// A step reads its committed rows once, after its HTTP/CLI response or explicit state barrier.
// Each row records the site its flow names and the catalog variants it claims (claim). In a
// capture, a step its release's own route refused with a 4xx answer is recorded with that
// refusal and the rows it committed, and ends its flow (writerFlowRefused).
func (r *writerRig) step(name, flow string, siteOf writerSiteOf, action func()) {
	var before int64
	if err := r.db.QueryRow(context.Background(), `select coalesce(max(id),0) from audit`).Scan(&before); err != nil {
		r.t.Fatal(err)
	}
	refused := r.act(action)
	rows, err := r.db.Query(context.Background(), writerCaptureSQL, before)
	if err != nil {
		r.t.Fatal(err)
	}
	captured := writerCaptureCase{Name: name, Flow: flow, Run: r.w.flow, Rows: []writerCapturedRow{}, Claims: []writerCatalogRow{}, Refusal: refused}
	for rows.Next() {
		row := writerCapturedRow{Claims: []writerCatalogRow{}}
		if err := rows.Scan(&row.Kind, &row.Actor, &row.EnrollmentID, &row.RequestID, &row.GrantID, &row.Detail); err != nil {
			rows.Close()
			r.t.Fatal(err)
		}
		captured.Rows = append(captured.Rows, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		r.t.Fatal(err)
	}
	for i, row := range captured.Rows {
		var detail map[string]any
		decoder := json.NewDecoder(bytes.NewReader(row.Detail))
		decoder.UseNumber()
		if err := decoder.Decode(&detail); err != nil {
			r.t.Fatal(err)
		}
		site := ""
		if siteOf != nil {
			site = siteOf(row, detail)
		}
		r.w.claim(&captured, i, site, detail)
		for _, key := range []string{"expires_at", "token_expires_at"} {
			if value, ok := detail[key].(string); ok {
				shape := writerTimeShape(value)
				r.w.substitute(value, "@time:"+shape)
			}
		}
	}
	if r.w.afterStep != nil {
		r.w.afterStep(r, captured)
	}
	r.w.corpus.Cases = append(r.w.corpus.Cases, captured)
	if r.w.wants(writerCatalogComplete) {
		observed := map[string]any{"rows": len(captured.Rows), "variants": len(captured.Claims), "flow": flow}
		switch {
		case refused != nil:
			observed["refusal_status"] = refused.Status
			r.w.evidence.record(writerCatalogComplete, name, auditPass, "the release's own route refused the step with a 4xx answer, which ends its flow", observed)
		case len(captured.Rows) == 0 && !r.w.capture:
			r.w.evidence.unknown(writerCatalogComplete, name, "at least one real producer row", "the flow produced no committed audit row")
		default:
			r.w.evidence.record(writerCatalogComplete, name, auditPass, "real producer response and committed rows observed", observed)
		}
	}
	partial := r.w.corpus
	partial.Complete = false
	partial.Substitutions = r.w.substitutions()
	directory := filepath.Dir(r.w.in.evidence)
	if r.w.capture {
		directory = os.Getenv("AUDIT_CAPTURE_BASELINE")
	}
	if err := writerWriteCorpus(filepath.Join(directory, "corpus.partial.json"), partial); err != nil {
		r.t.Fatal(err)
	}
	if refused != nil {
		panic(writerFlowRefused{})
	}
}

// claim records on c's row i its primary producer site and each catalog variant the row's detail
// and actor match along that writer path: as the row's claims, as its case's and as covered by the
// case. A posted judged row covers both CommitVerdict and its shared logJudged path; a row of a
// release whose broker judges itself (writerJudgeInBroker) was posted by no one.
func (w *writerRun) claim(c *writerCaptureCase, i int, site string, d map[string]any) {
	row := &c.Rows[i]
	row.Site = site
	posted := row.Kind == "request.judged" && site == writerLogJudgedSite && w.judge != writerJudgeInBroker
	for _, want := range w.catalog {
		// CommitVerdict is the broker's only caller of logJudged, so its posted row also
		// covers LogJudged's shared writer path without changing the row's primary site.
		sameSite := want.Site == site || posted && want.Site == writerCommitSite
		if want.Kind == row.Kind && sameSite && writerVariant(want.Variant, d, row.Actor) {
			row.Claims = append(row.Claims, want)
			c.Claims = append(c.Claims, want)
			w.covered[want] = append(w.covered[want], c.Name)
		}
	}
}

// writerVariant matches a catalog variant against a row's detail and actor. "With/without X/Y"
// names whether either optional key is present: each key is omitted independently when empty.
// A token_login variant that starts "with issuer, " claims a row that names its issuer, and the
// two without that start claim a row that names none, so neither pair claims the other's rows.
func writerVariant(v string, d map[string]any, actor string) bool {
	has := func(k string) bool { _, ok := d[k]; return ok }
	empty := len(d) == 0
	switch v {
	case "with pod_uid/operator":
		return !has("issuer") && (has("pod_uid") || has("operator"))
	case "without pod_uid/operator":
		return !has("issuer") && !has("pod_uid") && !has("operator")
	case "with issuer, with pod_uid/operator":
		return has("issuer") && (has("pod_uid") || has("operator"))
	case "with issuer, without pod_uid/operator":
		return has("issuer") && !has("pod_uid") && !has("operator")
	case "with operator, without pod_uid":
		return has("operator") && !has("pod_uid")
	case "with slot/claim":
		return has("slot") || has("claim")
	case "without slot/claim":
		return !has("slot") && !has("claim")
	case "with slot, without claim":
		return has("slot") && !has("claim")
	case "with claim, without slot":
		return has("claim") && !has("slot")
	case "{from,to}":
		return len(d) == 2 && has("from") && has("to")
	case "rule session":
		return d["rule"] == "session"
	case "rule claim":
		return d["rule"] == "claim"
	case "dormant true":
		return d["dormant"] == true
	case "dormant false":
		return d["dormant"] == false
	case "{reason, dormant:true}":
		return len(d) == 2 && d["dormant"] == true && has("reason")
	case "{reason}":
		return len(d) == 1 && has("reason")
	case "{reason, handed_to}":
		return len(d) == 2 && has("reason") && has("handed_to")
	case "with service":
		return has("service")
	case "without service":
		return !has("service")
	case "enrollments empty":
		a, ok := d["enrollments"].([]any)
		return ok && len(a) == 0
	case "enrollments non-empty":
		a, ok := d["enrollments"].([]any)
		return ok && len(a) > 0
	case "{withheld:[names]}":
		a, ok := d["withheld"].([]any)
		return len(d) == 1 && ok && len(a) > 0
	case "{}":
		return empty
	case "{reason: BrokerMovedDetail}":
		s, _ := d["reason"].(string)
		return strings.Contains(s, "broker") && strings.Contains(s, "address")
	case "{reason: the requesting enrollment ended: …}":
		s, _ := d["reason"].(string)
		return strings.HasPrefix(s, "the requesting enrollment ended: ")
	case "{}, actor broker:signin-off":
		return empty && actor == "broker:signin-off"
	case "{policy_revision}, actor broker:signin-off":
		return writerKeysExactly(d, v) && actor == "broker:signin-off"
	case "{reason}, actor broker:release-recheck":
		return len(d) == 1 && has("reason") && actor == "broker:release-recheck"
	case "state granted", "state pending", "state denied":
		return d["state"] == strings.TrimPrefix(v, "state ")
	case "with person", "with project_missing", "with policy_revision", "with pending_expires_at":
		return has(strings.TrimPrefix(v, "with "))
	case "without person", "without project_missing", "without pending_expires_at":
		return !has(strings.TrimPrefix(v, "without "))
	case "with projects", "with target_locations":
		a, ok := d[strings.TrimPrefix(v, "with ")].([]any)
		return ok && len(a) > 0
	case "without projects ([])", "without target_locations ([])":
		a, ok := d[strings.Fields(v)[1]].([]any)
		return ok && len(a) == 0
	case "with target":
		s, ok := d["target"].(string)
		return ok && s != ""
	case `without target ("")`:
		s, ok := d["target"].(string)
		return ok && s == ""
	case "with github_narrowing":
		n, ok := d["github_narrowing"].(map[string]any)
		return ok && n != nil
	case "without github_narrowing (null)":
		return has("github_narrowing") && d["github_narrowing"] == nil
	case "applied absent":
		return !has("applied")
	case "applied true":
		return d["applied"] == true
	case "applied false":
		return d["applied"] == false
	case `applied "unknown"`:
		return d["applied"] == "unknown"
	case "with applied_unknown", "with not_applied", "with error", "with raw_answer":
		return has(strings.TrimPrefix(v, "with "))
	case "hand-over, with policy_revision/prompt_digest/scope_digest":
		return d["verdict"] == "handed to the person" && has("policy_revision") && has("prompt_digest") && has("scope_digest")
	case "hand-over at a bound, checks [bound]":
		checks, _ := d["checks"].([]any)
		first, _ := writerFirst(checks)["check"].(string)
		return d["verdict"] == "handed to the person" && len(checks) == 1 && first == "bound"
	case "with calls, a call verdict person":
		calls, _ := d["calls"].([]any)
		return slices.ContainsFunc(calls, func(c any) bool { call, _ := c.(map[string]any); return call["verdict"] == "person" })
	case "applied false, with not_applied":
		return d["applied"] == false && has("not_applied")
	case `applied "unknown", with applied_unknown`:
		return d["applied"] == "unknown" && has("applied_unknown")
	case "scope changed: applied false, not_applied, verdict handed over", "issue mismatch: checks + issue, applied false, not_applied":
		checks, _ := d["checks"].([]any)
		issue := slices.ContainsFunc(checks, func(c any) bool {
			check, _ := c.(map[string]any)
			return check["check"] == "issue" && check["passed"] == false
		})
		return d["applied"] == false && has("not_applied") && d["verdict"] == "handed to the person" && issue == strings.HasPrefix(v, "issue mismatch")
	case "with scope_digest and policy_revision":
		return has("scope_digest") && has("policy_revision")
	case "a posted verdict's, with policy_revision/prompt_digest/scope_digest":
		_, decided := d["applied"].(bool)
		return decided && has("policy_revision") && has("prompt_digest") && has("scope_digest")
	case "{detail, record_id}, actor human", "{detail, policy_revision, record_id, scope_digest}, actor human":
		return writerKeysExactly(d, v) && strings.HasPrefix(actor, "human:")
	case "{detail, record_id}, actor judge", "{detail, policy_revision, record_id, scope_digest}, actor judge",
		"{detail, judge_evidence, policy_revision, record_id, scope_digest}, actor judge":
		return writerKeysExactly(d, v) && strings.HasPrefix(actor, "judge:")
	case "{detail, record_id}, actor broker:policy", "{detail, policy_revision, record_id, scope_digest}, actor broker:policy":
		return writerKeysExactly(d, v) && actor == "broker:policy"
	case "applied true, verdict granted":
		return d["applied"] == true && d["verdict"] == "granted"
	case "applied false, verdict refused":
		return d["applied"] == false && d["verdict"] == "refused"
	case "session {names, reason, command}", "session {names, reason, command, policy_revision}", "session {names, reason, command, policy_revision, values}":
		return writerKeysExactly(d, v)
	case "session with call_reason":
		return has("names") && has("reason") && has("command") && has("call_reason")
	case "airlock {names, reason, airlock:true}", "airlock {names, reason, airlock:true, policy_revision}", "airlock {names, reason, airlock:true, policy_revision, incarnation}":
		return writerKeysExactly(d, v) && d["airlock"] == true
	case "a name served in both revisions, the fields that changed", "a name added: every field, old null", "a name removed: every field, new null":
		return writerPolicyChange(v, d)
	case "{member_kind_unchecked}":
		return len(d) == 1 && d["member_kind_unchecked"] == true
	case "{withheld}":
		return len(d) == 1 && has("withheld")
	case "{withheld, withheld_on}":
		return len(d) == 2 && has("withheld") && has("withheld_on")
	default:
		return false
	}
}

func TestAuditWriterHeadOnlyExactKeyVariantsStaySeparate(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ old, head, actor, detail string }{
		{"{}, actor broker:signin-off", "{policy_revision}, actor broker:signin-off", "broker:signin-off", `{"policy_revision":"8"}`},
		{"{detail, policy_revision, record_id, scope_digest}, actor judge", "{detail, judge_evidence, policy_revision, record_id, scope_digest}, actor judge", "judge:model", `{"detail":"granted","judge_evidence":{},"policy_revision":"8","record_id":"record","scope_digest":"scope"}`},
		{"session {names, reason, command, policy_revision}", "session {names, reason, command, policy_revision, values}", "", `{"names":["KEY"],"reason":"release","command":[],"policy_revision":"8","values":[{"name":"KEY","value_version":"1"}]}`},
		{"airlock {names, reason, airlock:true, policy_revision}", "airlock {names, reason, airlock:true, policy_revision, incarnation}", "", `{"names":["KEY"],"reason":"release","airlock":true,"policy_revision":"8","incarnation":"process"}`},
	} {
		t.Run(c.head, func(t *testing.T) {
			var detail map[string]any
			writerDecode(t, []byte(c.detail), &detail)
			if !writerVariant(c.head, detail, c.actor) || writerVariant(c.old, detail, c.actor) {
				t.Fatal("the head-only shape must match its own variant and not the preceding exact-key variant")
			}
			detail["unexpected"] = true
			if writerVariant(c.head, detail, c.actor) {
				t.Fatal("an extra key must not match the head-only exact-key variant")
			}
		})
	}
}

func TestAuditWriterOptionalKeyPairsPartitionPresence(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct {
		name          string
		first, second string
		detail        map[string]any
	}{
		{"slot/claim", "slot", "claim", map[string]any{"kind": "session", "runtime_id": "pod", "thumbprint": "key"}},
		{"pod_uid/operator", "pod_uid", "operator", map[string]any{"credential_id": "credential", "key_thumbprint": "key", "service": "service", "subject": "subject", "expires_at": "2026-12-08 01:00:00+00", "token_expires_at": "2026-12-08 02:00:00+00"}},
	} {
		t.Run(pair.name, func(t *testing.T) {
			for _, form := range []struct {
				name          string
				first, second bool
			}{
				{"neither", false, false},
				{"first-only", true, false},
				{"second-only", false, true},
				{"both", true, true},
			} {
				t.Run(form.name, func(t *testing.T) {
					delete(pair.detail, pair.first)
					delete(pair.detail, pair.second)
					if form.first {
						pair.detail[pair.first] = "first"
					}
					if form.second {
						pair.detail[pair.second] = "second"
					}
					with := writerVariant("with "+pair.name, pair.detail, "broker")
					without := writerVariant("without "+pair.name, pair.detail, "broker")
					if with == without {
						t.Fatalf("presence claims with=%t, without=%t; want exactly one variant", with, without)
					}
					if want := form.first || form.second; with != want {
						t.Fatalf("with variant = %t; want %t for presence of either optional key", with, want)
					}
				})
			}
		})
	}
}

// writerFirst is the first element of a as an object, nil for none.
func writerFirst(a []any) map[string]any {
	if len(a) == 0 {
		return nil
	}
	first, _ := a[0].(map[string]any)
	return first
}

// writerKeysExactly reports whether d's keys are exactly the key set variant v names between its
// braces, a key written key:value naming the key alone: a variant of an exact set holds no row of
// another shape, so a shape that gains a key is a variant of its own.
func writerKeysExactly(d map[string]any, v string) bool {
	_, set, _ := strings.Cut(v, "{")
	set, _, _ = strings.Cut(set, "}")
	keys := strings.Split(set, ", ")
	if len(d) != len(keys) {
		return false
	}
	for _, key := range keys {
		key, _, _ = strings.Cut(key, ":")
		if _, ok := d[key]; !ok {
			return false
		}
	}
	return true
}

// writerPolicyChange reports whether d, a policy.changed row's detail, is variant v: each field
// that changed has its value in both revisions, or, for a name the later revision added or
// removed, every audited field has its value on the side that serves it and null on the other.
func writerPolicyChange(v string, d map[string]any) bool {
	changes, ok := d["changes"].(map[string]any)
	if !ok || len(changes) == 0 || d["name"] == nil || d["policy_revision"] == nil {
		return false
	}
	every := []string{"judge", "max-grant", "owner", "requesters", "tier"}
	for field, value := range changes {
		change, ok := value.(map[string]any)
		old, hadOld := change["old"]
		next, hadNew := change["new"]
		if !ok || !hadOld || !hadNew || !slices.Contains(every, field) {
			return false
		}
		switch v {
		case "a name added: every field, old null":
			ok = old == nil && next != nil
		case "a name removed: every field, new null":
			ok = old != nil && next == nil
		default:
			ok = old != nil && next != nil
		}
		if !ok {
			return false
		}
	}
	return v == "a name served in both revisions, the fields that changed" || len(changes) == len(every)
}

// TestAuditWriterTokenLoginVariantsPartitionIssuer holds each token_login row to exactly one of
// its four catalog variants: a row that names its issuer claims a "with issuer, " variant and one
// that names none claims a variant without it, each split by pod_uid/operator presence.
func TestAuditWriterTokenLoginVariantsPartitionIssuer(t *testing.T) {
	t.Parallel()
	variants := []string{"with pod_uid/operator", "without pod_uid/operator", "with issuer, with pod_uid/operator", "with issuer, without pod_uid/operator"}
	for _, issuer := range []bool{false, true} {
		for _, pod := range []bool{false, true} {
			for _, operator := range []bool{false, true} {
				detail := map[string]any{"credential_id": "credential", "key_thumbprint": "key", "service": "service", "subject": "subject", "expires_at": "2026-12-08 01:00:00+00", "token_expires_at": "2026-12-08 02:00:00+00"}
				want := "without pod_uid/operator"
				if pod || operator {
					want = "with pod_uid/operator"
				}
				if issuer {
					detail["issuer"], want = "@issuer", "with issuer, "+want
				}
				if pod {
					detail["pod_uid"] = "pod"
				}
				if operator {
					detail["operator"] = "person"
				}
				var claimed []string
				for _, v := range variants {
					if writerVariant(v, detail, "launcher:credential") {
						claimed = append(claimed, v)
					}
				}
				if !slices.Equal(claimed, []string{want}) {
					t.Errorf("issuer=%t pod_uid=%t operator=%t claims %q; want exactly %q", issuer, pod, operator, claimed, want)
				}
			}
		}
	}
}

// finish judges the closed source catalog and saves the corpus; a head run then compares it with
// both release captures (compare).
func (w *writerRun) finish(t *testing.T) {
	if w.capture {
		w.finishCapture(t)
		return
	}
	var missing []writerCatalogRow
	for _, row := range w.catalog {
		if len(w.covered[row]) == 0 {
			missing = append(missing, row)
		}
	}
	// A head row that claims no catalog variant fails closed-source-catalog by its case, beside a
	// catalog variant that no real flow wrote.
	claimless := 0
	for _, c := range w.corpus.Cases {
		var rows []map[string]any
		for i, row := range c.Rows {
			if len(row.Claims) == 0 {
				rows = append(rows, map[string]any{"original_head_row": i, "kind": row.Kind, "site": row.Site})
			}
		}
		claimless += len(rows)
		if len(rows) > 0 && w.wants(writerCatalogComplete) {
			w.evidence.judge(writerCatalogComplete, "closed-source-catalog/"+c.Name, false, "each committed row claims a catalog variant of its kind and site", rows)
		}
	}
	if w.wants(writerCatalogComplete) {
		switch {
		case len(missing) > 0 && w.interrupted:
			w.evidence.unknown(writerCatalogComplete, "closed-source-catalog", map[string]any{"variants": len(w.catalog)}, fmt.Sprintf("the flows did not all finish, and %d catalog variants have no real row", len(missing)))
		case len(missing) > 0:
			w.evidence.judge(writerCatalogComplete, "closed-source-catalog", false, map[string]any{"variants": len(w.catalog)}, map[string]any{"missing": missing})
		default:
			w.evidence.record(writerCatalogComplete, "closed-source-catalog", auditPass, len(w.catalog), map[string]any{"covered": len(w.covered), "claimless_rows": claimless})
		}
	}
	w.corpus.Complete = len(missing) == 0 && claimless == 0 && !w.interrupted
	w.corpus.Substitutions = w.substitutions()
	normalized, err := writerNormalizedCorpus(w.corpus)
	if err != nil {
		t.Fatal(err)
	}
	w.corpus = normalized
	if err := writerSaveCorpus(filepath.Join(filepath.Dir(w.in.evidence), "corpus.json"), w.corpus); err != nil {
		t.Fatal(err)
	}
	if w.wants(writerCompatibility) {
		w.compare(t)
	}
}

// finishCapture saves a release capture. It is complete when every flow passed, ending or stopping
// at a step the release's own route refused with a 4xx answer (run), and its rows claim every
// variant that both the release's inventory and the head's catalog name; a capture missing one is
// UNKNOWN. A flow that did not pass already judged writer-compatibility (captureFlow).
func (w *writerRun) finishCapture(t *testing.T) {
	missing := writerMissingClaims(w.corpus, w.catalog)
	if len(missing) > 0 {
		w.evidence.unknown(writerCatalogComplete, "release-inventory-claims", map[string]any{"inventory_variants": len(w.corpus.Inventory.Rows)}, fmt.Sprintf("the capture claims none of %d variants that both its inventory and the head's catalog name: %v", len(missing), missing))
	} else {
		w.evidence.record(writerCatalogComplete, "release-inventory-claims", auditPass, map[string]any{"inventory_variants": len(w.corpus.Inventory.Rows)}, map[string]any{"covered": len(w.covered)})
	}
	w.corpus.Complete = len(missing) == 0 && !w.interrupted && !w.failed
	w.corpus.Substitutions = w.substitutions()
	normalized, err := writerNormalizedCorpus(w.corpus)
	if err != nil {
		t.Fatal(err)
	}
	w.corpus = normalized
	out := filepath.Join(os.Getenv("AUDIT_CAPTURE_BASELINE"), "corpus.json")
	if err := writerSaveCorpus(out, w.corpus); err != nil {
		t.Fatal(err)
	}
	if w.interrupted || w.failed {
		return
	}
	refused := 0
	for _, c := range w.corpus.Cases {
		if c.Refusal != nil {
			refused++
		}
	}
	w.evidence.record(writerCompatibility, "capture-only", auditPass, "every flow ends, or stops at a step the release's own route refused with a 4xx answer", map[string]any{"path": out, "cases": len(w.corpus.Cases), "refused_steps": refused})
}

// compare holds the head to both real release captures, case by case and per variant
// (writerCompare), after their identities, catalog, inventories and completeness, which it reads
// from the original captures. It records whether the approved exception applies, and then judges
// writer-comparison-controls: the exception's named controls on copies of the real captures
// (writerExemptControlResults).
func (w *writerRun) compare(t *testing.T) {
	basePath := os.Getenv("AUDIT_COMPAT_BASE")
	base, err := writerReadCorpus(basePath)
	if err != nil {
		w.evidence.unknown(writerCompatibility, "base-capture", true, err.Error())
		return
	}
	previous, err := writerReadCorpus(os.Getenv("AUDIT_COMPAT_PREVIOUS"))
	if err != nil {
		w.evidence.unknown(writerCompatibility, "previous-capture", true, err.Error())
		return
	}
	image, err := os.ReadFile(filepath.Join(w.in.scripts, "testdata", "audit-previous-broker-image"))
	if err != nil {
		t.Fatal(err)
	}
	headSource, _, _ := strings.Cut(w.corpus.Source, "+patch:")
	if base.Source == headSource || base.BrokerSHA256 == w.corpus.BrokerSHA256 ||
		previous.Source != strings.TrimSpace(string(image)) || base.Source == previous.Source {
		w.evidence.judge(writerCompatibility, "distinct-real-releases", false, "integration-base and pinned-production captures, neither replaced by the tested head", false)
		return
	}
	if base.CatalogSHA256 != w.corpus.CatalogSHA256 || previous.CatalogSHA256 != w.corpus.CatalogSHA256 {
		w.evidence.unknown(writerCompatibility, "shared-catalog", true, "captures did not use this exact producer inventory")
		return
	}
	if base.Inventory.ReleaseCommit != base.Source {
		w.evidence.unknown(writerCompatibility, "base-inventory", base.Source, "the base capture was held to the inventory of release "+base.Inventory.ReleaseCommit)
		return
	}
	if err := writerCaseProblem(w.corpus.Cases); err != nil {
		w.evidence.unknown(writerCompatibility, "head-cases", "head cases matched by name", err.Error())
		return
	}
	// The seed compares the head with a private copy of the base capture; the approved exception's
	// controls run on copies of the real one.
	published := base
	var seeded *writerSeedObservation
	if w.seed == writerMissingHeldCaseSeed {
		if base, seeded = w.seedMissingHeldCase(t, base, basePath); seeded == nil {
			return
		}
	}
	for _, release := range []struct {
		name   string
		corpus writerCorpus
	}{{"base", base}, {"previous", previous}} {
		if missing := writerMissingClaims(release.corpus, w.catalog); len(missing) > 0 {
			w.evidence.unknown(writerCompatibility, release.name+"-capture", "a capture that claims every variant its inventory and the head's catalog name", fmt.Sprintf("the capture claims none of %v", missing))
			return
		}
	}
	w.evidence.record(writerCompatibility, "release-inventories", auditPass, "each release's own producer inventory, or the stand-in its source needs", map[string]any{"base": base.Inventory.source(), "previous": previous.Inventory.source()})
	entry := writerExemptEntry.Kind + " | " + writerExemptEntry.Site + " | " + writerExemptEntry.Variant
	w.evidence.record(writerCompatibility, "exception/"+writerExemptRule, auditPass, "the approved exception applies only while the head catalog does not name "+entry, map[string]any{"applies": writerExemptApplies(w.catalog)})
	baseRelease, previousRelease := newWriterRelease("base", base), newWriterRelease("previous", previous)
	verdicts, extra := writerCompare(w.corpus, baseRelease, previousRelease, w.catalog)
	expected := "each head row one release holds equals its aligned row there; the rows both releases hold equal one release for the whole case"
	for i, v := range verdicts {
		current := w.corpus.Cases[i]
		bi, inBase := baseRelease.cases[current.Name]
		pi, inPrevious := previousRelease.cases[current.Name]
		if inBase && inPrevious {
			b, p := base.Cases[bi], previous.Cases[pi]
			w.evidence.record(writerCompatibility, "release-difference/"+current.Name, auditPass, "retain both release shapes", map[string]any{"different": !writerSameCase(b, p), "base_rows": len(b.Rows), "previous_rows": len(p.Rows)})
		}
		observed := map[string]any{"rows": len(current.Rows), "base": v.Base, "previous": v.Previous, "shared_release": v.Shared}
		if len(v.Guard) > 0 {
			observed["head_guard_original_rows"] = v.Guard
		}
		switch v.Status {
		case auditPass:
			w.evidence.record(writerCompatibility, current.Name, auditPass, expected, observed)
		case auditFail:
			observed["why"] = v.Why
			w.evidence.judge(writerCompatibility, current.Name, false, expected, observed)
		default:
			observed["why"] = v.Why
			t.Errorf("UNKNOWN: %s in %s: %s", writerCompatibility, current.Name, v.Why)
			w.evidence.record(writerCompatibility, current.Name, auditUnknown, expected, observed)
		}
	}
	for _, name := range extra {
		if w.interrupted {
			w.evidence.unknown(writerCompatibility, "release-only/"+name, "every release case is a case the head wrote", "the head's flows did not all finish")
			continue
		}
		w.evidence.judge(writerCompatibility, "release-only/"+name, false, "every release case is a case the head wrote", name)
	}
	// A control's result is evidence about the comparator, not a comparison of the head. Each keeps
	// the writer-compatibility status it required and observed, with its cause; a missing input,
	// another status, UNKNOWN or the status for another cause fails writer-comparison-controls.
	if w.wants(writerComparisonControls) {
		for _, r := range writerExemptControlResults(published, previous, w.catalog) {
			w.evidence.judge(writerComparisonControls, "exception-control/"+r.Control, r.ok(),
				map[string]any{string(writerCompatibility): r.Expected, "inputs": "private copies of the real base and previous captures of " + writerExemptCase + ", not the head's corpus"},
				map[string]any{string(writerCompatibility): r.Actual, "why": r.Why})
		}
	}
	if seeded != nil {
		w.judgeSeed(verdicts, seeded)
	}
}

// writerSeedObservation is what the missing-held-case seed observed: the case it removed, its
// private copy of the base capture and the published slot, before and after.
type writerSeedObservation struct {
	Case          string `json:"case"`
	Copy          string `json:"copy"`
	SlotCases     int    `json:"slot_cases"`
	CopyCases     int    `json:"copy_cases"`
	SlotHoldsCase bool   `json:"slot_holds_case"`
	CopyLacksCase bool   `json:"copy_lacks_case"`
	SlotUnchanged bool   `json:"slot_unchanged"`
	Compared      bool   `json:"comparison_found_case_missing"`
}

// seedMissingHeldCase writes a private copy of base, beside this run's evidence, without the case
// writerHeldCaseToRemove names, reads it back and reads the published slot again. It answers the
// copy to compare the head with, and nil when no case qualifies or a read fails (UNKNOWN).
func (w *writerRun) seedMissingHeldCase(t *testing.T, base writerCorpus, slot string) (writerCorpus, *writerSeedObservation) {
	const name = "base-copy-lacks-held-case"
	expected := "a private copy of the base capture lacks one case whose head rows the base holds, and the published slot is unchanged"
	before, err := writerHashFile(slot)
	if err != nil {
		w.evidence.unknown(auditSeedFaultObserved, name, expected, "the published base capture cannot be hashed")
		return base, nil
	}
	removed := writerHeldCaseToRemove(w.corpus, base, w.catalog)
	if removed == "" {
		w.evidence.unknown(auditSeedFaultObserved, name, expected, "no base case holds a head row while other base cases claim its variants")
		return base, nil
	}
	named := func(c writerCaptureCase) bool { return c.Name == removed }
	seeded := base
	seeded.Cases = slices.DeleteFunc(slices.Clone(base.Cases), named)
	path := filepath.Join(filepath.Dir(w.in.evidence), "seeded-base-corpus.json")
	if err := writerSaveCorpus(path, seeded); err != nil {
		t.Fatal(err)
	}
	copied, err := writerReadCorpus(path)
	if err != nil {
		w.evidence.unknown(auditSeedFaultObserved, name, expected, "the seeded copy is no complete capture: "+err.Error())
		return base, nil
	}
	published, err := writerReadCorpus(slot)
	after, hashErr := writerHashFile(slot)
	if err != nil || hashErr != nil {
		w.evidence.unknown(auditSeedFaultObserved, name, expected, "the published base capture cannot be read again")
		return base, nil
	}
	return copied, &writerSeedObservation{
		Case: removed, Copy: path, SlotCases: len(published.Cases), CopyCases: len(copied.Cases),
		SlotHoldsCase: slices.ContainsFunc(published.Cases, named), CopyLacksCase: !slices.ContainsFunc(copied.Cases, named),
		SlotUnchanged: before == after,
	}
}

// judgeSeed judges seed-fault-observed: the copy lacks the removed case and the slot still holds it
// unchanged, and the comparison itself found the base lacking that case.
func (w *writerRun) judgeSeed(verdicts []writerCaseVerdict, seeded *writerSeedObservation) {
	const name = "base-copy-lacks-held-case"
	expected := "the comparison finds the base lacking the removed held case in a private copy, and the published slot is unchanged"
	for _, v := range verdicts {
		if v.Case == seeded.Case && v.Base.Lacks && v.Base.Problem != "" {
			seeded.Compared = true
		}
	}
	injected := seeded.CopyLacksCase && seeded.SlotHoldsCase && seeded.SlotUnchanged && seeded.CopyCases == seeded.SlotCases-1
	if injected && !seeded.Compared {
		w.evidence.unknown(auditSeedFaultObserved, name, expected, "the comparison did not find the base lacking the removed case")
		return
	}
	w.evidence.judge(auditSeedFaultObserved, name, injected, expected, seeded)
}
