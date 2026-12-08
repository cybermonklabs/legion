//go:build multiprocess

package main

//ci:reads packages/envoy/internal/cipher/store/audit_writer_test.go writerCatalog reads the same independent producer inventory for all three builds
//ci:reads packages/envoy/scripts/testdata/audit-previous-broker-image writerRun.finish checks the previous capture's actual image identity
// Writer input contract (test-only): AUDIT_SOURCE_ROOT is the manifest's tested source tree.
// AUDIT_SOURCE_CHECK is the prebuilt store test binary that holds the canonical source invariant.
// AUDIT_WRITER_CATALOG is the head's store/audit_writer_test.go, shared by all three releases.
// AUDIT_CAPTURE_BASELINE names an output directory for capture-only. Otherwise
// AUDIT_COMPAT_BASE and AUDIT_COMPAT_PREVIOUS name real corpus.json captures. AUDIT_SOURCE_ID
// identifies the tested commit or pinned image digest, and AUDIT_CAPTURE_COMMAND, when set, the
// capture's recorded command. No capture is embedded or invented here.
// The parent entry remains runAuditScenario(t, "writer"), and all binaries come from childInputs.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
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
}

func TestAuditRuntimeWriter(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "writer")
		return
	}
	in := childInputs(t)
	w := &writerRun{in: in, evidence: openAuditEvidence(t, in), covered: map[writerCatalogRow][]string{}, rules: map[string]string{}, capture: os.Getenv("AUDIT_CAPTURE_BASELINE") != ""}
	w.selected = runtimeProperties(t, string(writerCompatibility), string(writerCatalogComplete), string(writerSourceOne), string(writerDecisionAtomic), string(writerReleaseSession), string(writerReleaseAirlock), string(writerAirlockLine), string(writerAirlockNoRow))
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
	w.corpus.Version, w.corpus.Source = 1, os.Getenv("AUDIT_SOURCE_ID")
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
	if !w.capture && w.wants(writerSourceOne) {
		w.sourceInvariant(t)
	}
	producers := w.capture || w.wants(writerCatalogComplete) || w.wants(writerCompatibility) || w.wants(writerAirlockLine) || w.wants(writerAirlockNoRow)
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
// but Fatal, Skip and panic leave the scenario incomplete.
func (w *writerRun) run(t *testing.T, name string, flow func(*testing.T)) {
	completed := false
	t.Run(name, func(t *testing.T) {
		flow(t)
		completed = true
	})
	w.interrupted = w.interrupted || !completed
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
}

func (w *writerRun) rig(t *testing.T, extra ...string) *writerRig {
	t.Helper()
	// An empty database lets the TESTED binary install its own schema. In particular, an old
	// capture never receives the driver's expansion through storetest.URL's migrated template.
	r := &writerRig{w: w, t: t, dbURL: storetest.DatabaseURL(t), front: newFront(t), issuer: oidctest.New(t), enrollCounts: map[string]int{}}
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

// All exchanges keep bodies and credentials private. Evidence stores statuses and lengths only.
func writerHTTP(t *testing.T, client *http.Client, method, target, contentType string, headers map[string]string, body []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal("construct writer HTTP request")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal("writer HTTP exchange failed (request and credentials withheld)")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal("read writer HTTP response")
	}
	return res.StatusCode, data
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
	writerStatus(r.t, status, 200)
	var answer struct {
		ID string `json:"credential_id"`
	}
	writerDecode(r.t, data, &answer)
	if answer.ID == "" {
		r.t.Fatal("token login returned no credential identity")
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
	writerStatus(r.t, status, 201)
	var answer struct {
		ID string `json:"enrollment_id"`
	}
	writerDecode(r.t, data, &answer)
	if answer.ID == "" {
		r.t.Fatal("enrollment returned no identity")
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

func (r *writerRig) cli(s requesterSession, args ...string) (int, []byte) {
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
	writerDecode(r.t, data, &a)
	if a.ID == "" {
		r.t.Fatal("request returned no identity")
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
	writerStatus(r.t, status, 200)
	return r.asked(data, label)
}
func (r *writerRig) askCLI(s requesterSession, label, secret string) writerAsk {
	code, data := r.cli(s, "request", secret, "--reason", "writer asks "+label, "--json")
	if code != 0 && code != cliExitPending && code != cliExitDenied {
		r.t.Fatalf("CLI request exited %d (output withheld)", code)
	}
	return r.asked(data, label)
}
func (r *writerRig) end(by launcher, p pod) {
	status, _ := r.call(http.MethodDelete, "/v1/enrollments/"+p.enrollmentID, &by, nil, nil)
	writerStatus(r.t, status, 204)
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

// A step reads its committed rows once, after its HTTP/CLI response or explicit state barrier.
// The source site is supplied by the flow, not guessed from audit.Forms or the event kind.
func (r *writerRig) step(name, flow string, sites map[string]string, action func()) {
	var before int64
	if err := r.db.QueryRow(context.Background(), `select coalesce(max(id),0) from audit`).Scan(&before); err != nil {
		r.t.Fatal(err)
	}
	action()
	rows, err := r.db.Query(context.Background(), writerCaptureSQL, before)
	if err != nil {
		r.t.Fatal(err)
	}
	captured := writerCaptureCase{Name: name, Flow: flow, Rows: []writerCapturedRow{}, Claims: []writerCatalogRow{}}
	for rows.Next() {
		var row writerCapturedRow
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
	for _, row := range captured.Rows {
		var detail map[string]any
		decoder := json.NewDecoder(bytes.NewReader(row.Detail))
		decoder.UseNumber()
		if err := decoder.Decode(&detail); err != nil {
			r.t.Fatal(err)
		}
		r.w.claim(&captured, row.Kind, sites[row.Kind], row.Actor, detail)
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
		if len(captured.Rows) == 0 {
			r.w.evidence.unknown(writerCatalogComplete, name, "at least one real producer row", "the flow produced no committed audit row")
		} else {
			r.w.evidence.record(writerCatalogComplete, name, auditPass, "real producer response and committed rows observed", map[string]any{"rows": len(captured.Rows), "variants": len(captured.Claims), "flow": flow})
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
}

// claim records each catalog variant that a row of kind from site, with detail d and actor,
// matches as one of c's claims and as covered by c.
func (w *writerRun) claim(c *writerCaptureCase, kind, site, actor string, d map[string]any) {
	for _, want := range w.catalog {
		if want.Kind == kind && want.Site == site && writerVariant(want.Variant, d, actor) {
			c.Claims = append(c.Claims, want)
			w.covered[want] = append(w.covered[want], c.Name)
		}
	}
}

func writerVariant(v string, d map[string]any, actor string) bool {
	has := func(k string) bool { _, ok := d[k]; return ok }
	empty := len(d) == 0
	switch v {
	case "with pod_uid/operator":
		return has("pod_uid") && has("operator")
	case "without pod_uid/operator":
		return !has("pod_uid") && !has("operator")
	case "with slot/claim":
		return has("slot") && has("claim")
	case "without slot/claim":
		return !has("slot") && !has("claim")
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

func (w *writerRun) finish(t *testing.T) {
	var missing []writerCatalogRow
	for _, row := range w.catalog {
		if len(w.covered[row]) == 0 {
			missing = append(missing, row)
		}
	}
	if len(missing) > 0 {
		w.evidence.record(writerCatalogComplete, "closed-source-catalog", auditUnknown, map[string]any{"variants": len(w.catalog)}, map[string]any{"missing": missing})
		t.Error("the real flows did not observe every source-inventory variant")
	} else {
		w.evidence.record(writerCatalogComplete, "closed-source-catalog", auditPass, len(w.catalog), len(w.covered))
	}
	w.corpus.Complete = len(missing) == 0 && !w.interrupted
	w.corpus.Substitutions = w.substitutions()
	normalized, err := writerNormalizedCorpus(w.corpus)
	if err != nil {
		t.Fatal(err)
	}
	w.corpus = normalized
	out := filepath.Join(filepath.Dir(w.in.evidence), "corpus.json")
	if w.capture {
		out = filepath.Join(os.Getenv("AUDIT_CAPTURE_BASELINE"), "corpus.json")
	}
	if err := writerSaveCorpus(out, w.corpus); err != nil {
		t.Fatal(err)
	}
	if w.capture {
		w.evidence.judge(writerCompatibility, "capture-only", len(missing) == 0, "complete real producer capture", map[string]any{"path": out, "cases": len(w.corpus.Cases)})
		return
	}
	base, err := writerReadCorpus(os.Getenv("AUDIT_COMPAT_BASE"))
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
	for i, current := range w.corpus.Cases {
		if i >= len(base.Cases) || i >= len(previous.Cases) {
			w.evidence.judge(writerCompatibility, current.Name, false, "case exists in both real captures", false)
			continue
		}
		b, p := base.Cases[i], previous.Cases[i]
		w.evidence.record(writerCompatibility, "release-difference/"+current.Name, auditPass, "retain both release shapes", map[string]any{"different": !writerSameCase(b, p), "base_rows": len(b.Rows), "previous_rows": len(p.Rows)})
		w.evidence.judge(writerCompatibility, current.Name, writerSameCase(current, b) || writerSameCase(current, p), "exact rows, optional keys, primitives and array order of a real release capture", map[string]any{"matches_base": writerSameCase(current, b), "matches_previous": writerSameCase(current, p), "rows": len(current.Rows)})
	}
	w.evidence.judge(writerCompatibility, "case-count", len(base.Cases) == len(w.corpus.Cases) && len(previous.Cases) == len(w.corpus.Cases), len(w.corpus.Cases), []int{len(base.Cases), len(previous.Cases)})
}
