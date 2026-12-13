package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	loneCRFormInterior     = "interior"
	loneCRFormLeading      = "leading"
	loneCRFormTrailing     = "trailing"
	loneCRFormOnly         = "only"
	loneCRFormAfterRef     = "after-ref"
	loneCRFormAfterRefTail = "after-ref-tail"
	loneCRFormOrdinary     = "ordinary"
	loneCRFormLF           = "lf"
	loneCRFormCRLF         = "crlf"
)

var loneCRStandardForms = []string{
	loneCRFormInterior,
	loneCRFormLeading,
	loneCRFormTrailing,
	loneCRFormOnly,
	loneCRFormOrdinary,
	loneCRFormLF,
	loneCRFormCRLF,
}

var loneCRRecordingScreenshotForms = []string{
	loneCRFormInterior,
	loneCRFormLeading,
	loneCRFormAfterRef,
	loneCRFormAfterRefTail,
	loneCRFormOnly,
	loneCRFormOrdinary,
	loneCRFormLF,
	loneCRFormCRLF,
}

func loneCRSpell(base, form string) string {
	middle := len(base) / 2
	switch form {
	case loneCRFormInterior:
		return base[:middle] + "\r" + base[middle:]
	case loneCRFormLeading:
		return "\r" + base
	case loneCRFormTrailing:
		return base + "\r"
	case loneCRFormOnly:
		return "\r"
	case loneCRFormOrdinary:
		return base
	case loneCRFormLF:
		return base[:middle] + "\n" + base[middle:]
	case loneCRFormCRLF:
		return base[:middle] + "\r\n" + base[middle:]
	default:
		panic("unknown lone-CR form: " + form)
	}
}

func loneCRValueDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

func loneCRSideTokens(sent string) []string {
	var tokens []string
	for _, piece := range strings.FieldsFunc(sent, func(r rune) bool { return r == '\r' || r == '\n' }) {
		if len(piece) >= 6 && !slices.Contains(tokens, piece) {
			tokens = append(tokens, piece)
		}
	}
	return tokens
}

// loneCRFieldCoverage is read by TestEveryInventoryRefusalHasARow directly from the
// package-level slices iterated by the seven field tests.
type loneCRFieldCoverage struct {
	EntryIDs      []string
	Row12Branches [][3]string
}

func declaredLoneCRFieldCoverage() loneCRFieldCoverage {
	var out loneCRFieldCoverage
	seenID := map[string]bool{}
	seenBranch := map[[3]string]bool{}
	addID := func(id string) {
		if id == "" || seenID[id] {
			return
		}
		seenID[id] = true
		out.EntryIDs = append(out.EntryIDs, id)
	}
	addBranch := func(triple [3]string) {
		if triple[0] == "" || seenBranch[triple] {
			return
		}
		seenBranch[triple] = true
		out.Row12Branches = append(out.Row12Branches, triple)
	}
	for _, rows := range [][]loneCRFieldCase{
		loneCRRow3Cases,
		loneCRIssueFieldCases,
		loneCRDocumentDeliveryFieldCases,
		loneCRSessionGateFieldCases,
		loneCRScreenshotCases,
	} {
		for _, row := range rows {
			addID(row.entryID)
		}
	}
	for _, rows := range [][]loneCRFieldCase{
		loneCRRow1Cases,
		loneCRRow1DeliveryCases,
		loneCRRow1SubscriberCases,
		loneCRRow1BoundCases,
		loneCRRow2Cases,
		loneCRRow2SubscriberCases,
		loneCRRow2ReadCases,
	} {
		for _, row := range rows {
			addID(row.entryID)
			for _, triple := range row.row12 {
				addBranch(triple)
			}
		}
	}
	return out
}

type loneCRRecordingFileStore struct {
	*filestest.Memory
	mu   sync.Mutex
	puts []string
}

func newLoneCRRecordingFileStore() *loneCRRecordingFileStore {
	return &loneCRRecordingFileStore{Memory: filestest.NewMemory()}
}

func (s *loneCRRecordingFileStore) Put(ctx context.Context, sha, mime string, body []byte) error {
	err := s.Memory.Put(ctx, sha, mime, body)
	s.mu.Lock()
	s.puts = append(s.puts, fmt.Sprintf("%s:%s:%s:%v", sha, mime, files.SHA256(body), err != nil))
	s.mu.Unlock()
	return err
}

func (s *loneCRRecordingFileStore) snapshot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("len=%d|%s", s.Memory.Len(), strings.Join(s.puts, ","))
}

type loneCRHTTPProbe struct {
	mu    sync.Mutex
	calls []string
}

func (p *loneCRHTTPProbe) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.calls = append(p.calls, r.Method+" "+r.URL.RequestURI())
		p.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func (p *loneCRHTTPProbe) snapshot() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.calls, "\n")
}

func (p *loneCRHTTPProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func loneCRGitHubOptions(t *testing.T, fake *fakeGitHubApp, probe *loneCRHTTPProbe) testServerOptions {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: probe.wrap(fake.handler(t)).ServeHTTP}),
	}
}

type loneCRFieldProbe struct {
	name string
	read func(t *testing.T) string
}

type loneCRFieldRig struct {
	handler       http.Handler
	database      *store.Store
	served        *server
	deps          Deps
	documentClock *clocktest.Fake
	probes        []loneCRFieldProbe
	logs          *logBuffer

	brokerRig    *brokerTokenRig
	controller   *controllerAPIRig
	broker       *fakeBrokerRig
	brokerCalls  func() int
	caller       *brokerCaller
	brokerToken  string
	approveToken string
	personal     agentTokenResponse

	files         *loneCRRecordingFileStore
	githubProbe   *loneCRHTTPProbe
	listenerProbe *loneCRHTTPProbe
	stream        *agentstream.Memory
	live          *liveRegistry
	sends         *[]map[string]any
	fakeListener  *fakeListener

	projects   int
	revisions  map[string]int
	cachedProj map[string]string
	fixtures   map[string]string
}

func newLoneCRFieldRig(t *testing.T, options testServerOptions, probes ...loneCRFieldProbe) *loneCRFieldRig {
	t.Helper()
	docClock := clocktest.New(time.Now())
	options.documentClock = docClock
	handler, database, deps, served := newRegisteredTestServer(t, options)
	return &loneCRFieldRig{
		handler:       handler,
		database:      database,
		served:        served,
		deps:          deps,
		documentClock: docClock,
		probes:        probes,
		revisions:     map[string]int{},
		cachedProj:    map[string]string{},
		fixtures:      map[string]string{},
	}
}

func newLoneCRBrokerFieldRig(t *testing.T, options testServerOptions, probes ...loneCRFieldProbe) *loneCRFieldRig {
	t.Helper()
	docClock := clocktest.New(time.Now())
	options.documentClock = docClock
	brokerRig := newBrokerTokenRigOn(t, options)
	caller := newBrokerCaller(t)
	const token, approveToken = "lone-cr-person-broker-token", "lone-cr-sign-in-approve-token"
	brokerRig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
	brokerRig.broker.Says(approveToken, signInApproveAnswer(caller.jkt))
	personal := mintPersonalToken(t, brokerRig.handler, brokerTestPerson, actingTokenName, nil)
	return &loneCRFieldRig{
		handler:       brokerRig.handler,
		database:      brokerRig.database,
		served:        brokerRig.served,
		deps:          brokerRig.deps,
		documentClock: docClock,
		probes:        probes,
		brokerRig:     brokerRig,
		caller:        caller,
		brokerToken:   token,
		approveToken:  approveToken,
		personal:      personal,
		revisions:     map[string]int{},
		cachedProj:    map[string]string{},
		fixtures:      map[string]string{},
	}
}

func newLoneCRControllerFieldRig(t *testing.T, options testServerOptions, probes ...loneCRFieldProbe) *loneCRFieldRig {
	t.Helper()
	docClock := clocktest.New(time.Now())
	options.documentClock = docClock
	ctrl := newControllerAPIRig(t, options)
	return &loneCRFieldRig{
		handler:       ctrl.handler,
		database:      ctrl.database,
		served:        ctrl.served,
		deps:          ctrl.deps,
		documentClock: docClock,
		probes:        probes,
		brokerRig:     ctrl.brokerTokenRig,
		controller:    ctrl,
		caller:        ctrl.caller,
		revisions:     map[string]int{},
		cachedProj:    map[string]string{},
		fixtures:      map[string]string{},
	}
}

func (rig *loneCRFieldRig) nextProject(t *testing.T, prefix string) string {
	t.Helper()
	rig.projects++
	key := fmt.Sprintf("%s%c%c", prefix, 'A'+(rig.projects/26)%26, 'A'+rig.projects%26)
	createTestProject(t, rig.handler, key)
	return key
}

func (rig *loneCRFieldRig) project(t *testing.T, name string) string {
	t.Helper()
	if key, ok := rig.cachedProj[name]; ok {
		return key
	}
	key := rig.nextProject(t, name)
	rig.cachedProj[name] = key
	return key
}

func (rig *loneCRFieldRig) newIssue(t *testing.T, project, spec string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	body := map[string]any{
		"project": project,
		"title":   "Fixture " + uuid.NewString(),
		"force":   true,
	}
	if spec != "" {
		body["spec"] = spec
	}
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", body, "alice")
	wantStatus(t, "seed issue", response, http.StatusCreated)
	return decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, response)
}

func (rig *loneCRFieldRig) nextRevision(project string) int {
	rig.revisions[project]++
	return rig.revisions[project]
}

type loneCRStateSnapshot struct {
	tables map[string]string
	probes map[string]string
}

var loneCRKeyTables = []string{"request_keys", "request_key_steps", "message_send_request_keys"}

func (rig *loneCRFieldRig) snapshot(t *testing.T) loneCRStateSnapshot {
	t.Helper()
	if rig.documentClock != nil {
		awaitNoSettlementOwedOn(t, rig.database, rig.documentClock)
	}
	if rig.served != nil {
		awaitBackgroundWrites(t, rig.served)
	}
	tables := databaseFingerprint(t, rig.database)
	// Authentication bookkeeping is written when a request proves its credential, before
	// route validation decides whether to accept or refuse; exclude it from route effects.
	delete(tables, "dpop_proofs")
	delete(tables, "event_horizon")
	delete(tables, "github_rate_limits")
	for _, tokenTable := range []string{"agent_tokens", "agent_read_tokens"} {
		if _, present := tables[tokenTable]; present {
			var digest string
			if err := rig.database.Pool.QueryRow(context.Background(), fmt.Sprintf(
				`select count(*) || ':' || coalesce(md5(string_agg((to_jsonb(t) - 'last_used_at')::text, ',' order by t.id::text)), '') from %s t`,
				pgx.Identifier{tokenTable}.Sanitize(),
			)).Scan(&digest); err != nil {
				t.Fatalf("fingerprint %s without last_used_at: %v", tokenTable, err)
			}
			tables[tokenTable] = digest
		}
	}
	probes := make(map[string]string, len(rig.probes))
	for _, probe := range rig.probes {
		probes[probe.name] = probe.read(t)
	}
	return loneCRStateSnapshot{tables: tables, probes: probes}
}

func assertLoneCRSnapshotUnchanged(t *testing.T, label string, before, after loneCRStateSnapshot, allowTables ...string) {
	t.Helper()
	allowed := map[string]bool{}
	for _, name := range allowTables {
		allowed[name] = true
	}
	for _, table := range slices.Sorted(maps.Keys(after.tables)) {
		if allowed[table] {
			continue
		}
		if before.tables[table] != after.tables[table] {
			t.Errorf("%s: changed table %s", label, table)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(after.probes)) {
		if before.probes[name] != after.probes[name] {
			t.Errorf("%s: external probe %s changed", label, name)
		}
	}
}

func assertLoneCRSomeTableChanged(t *testing.T, label string, before, after loneCRStateSnapshot, tables ...string) {
	t.Helper()
	for _, table := range tables {
		if before.tables[table] != after.tables[table] {
			return
		}
	}
	t.Errorf("%s: none of expected effect tables %v changed", label, tables)
}

func assertLoneCRProbeChanged(t *testing.T, label, probeName string, before, after loneCRStateSnapshot) {
	t.Helper()
	if before.probes[probeName] == after.probes[probeName] {
		t.Errorf("%s: expected probe %s to record an effect, but it did not change", label, probeName)
	}
}

func loneCRJSONRequest(t *testing.T, method, target string, body any, login, bearer, key string) *http.Request {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, target, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func loneCRServe(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func requireLoneCRNoValueLeak(t *testing.T, label, text, sent string) {
	t.Helper()
	if strings.ContainsRune(text, '\r') {
		t.Errorf("%s: holds a raw carriage return", label)
	}
	lower := strings.ToLower(text)
	for _, escaped := range []string{`\r`, `\u000d`, `%0d`} {
		if strings.Contains(lower, escaped) {
			t.Errorf("%s: holds escaped CR spelling %s", label, escaped)
		}
	}
	for _, token := range loneCRSideTokens(sent) {
		if strings.Contains(text, token) {
			t.Errorf("%s: holds a side token of the sent value (digest %s)", label, loneCRValueDigest(sent))
		}
	}
}

func requireLoneCRHeadersClean(t *testing.T, label string, headers http.Header, sent string) {
	t.Helper()
	for name, values := range headers {
		for _, value := range values {
			requireLoneCRNoValueLeak(t, label+" header "+name, value, sent)
		}
	}
}

func requireLoneCRRefusal(t *testing.T, label string, response *httptest.ResponseRecorder, wantStatus int, wantCode string, fieldTerms []string, sent string, keyed bool) {
	t.Helper()
	var body apiErrorBody
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != wantStatus || body.Code != wantCode {
		t.Errorf("%s: status=%d code=%q, want %d %s (sent digest %s)", label, response.Code, body.Code, wantStatus, wantCode, loneCRValueDigest(sent))
		return
	}
	lower := strings.ToLower(body.Error)
	for _, term := range fieldTerms {
		if !strings.Contains(lower, strings.ToLower(term)) {
			t.Errorf("%s: refusal message does not name field term %q", label, term)
		}
	}
	if !strings.Contains(lower, "lone carriage return") {
		t.Errorf("%s: refusal message does not say 'lone carriage return'", label)
	}
	if !strings.Contains(lower, "remove") {
		t.Errorf("%s: refusal message does not instruct the caller to remove the CR", label)
	}
	requireLoneCRNoValueLeak(t, label+" refusal message", body.Error, sent)
	requireLoneCRHeadersClean(t, label, response.Header(), sent)
	if keyed {
		if got := response.Header().Get(contracts.IdempotencyKeyHeader); got != "" {
			t.Errorf("%s: pre-claim refusal echoed %s", label, contracts.IdempotencyKeyHeader)
		}
		if got := response.Header().Get(contracts.IdempotencyReplayedHeader); got != "" {
			t.Errorf("%s: pre-claim refusal set %s", label, contracts.IdempotencyReplayedHeader)
		}
	}
}

func requireLoneCRCompatRefusal(t *testing.T, label string, response *httptest.ResponseRecorder, wantStatus int, wantCode string, keyed bool) {
	t.Helper()
	var body apiErrorBody
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != wantStatus || body.Code != wantCode {
		t.Errorf("%s: compat status=%d code=%q, want %d %s", label, response.Code, body.Code, wantStatus, wantCode)
		return
	}
	if keyed && response.Header().Get(contracts.IdempotencyKeyHeader) == "" {
		t.Errorf("%s: keyed compat refusal did not echo %s", label, contracts.IdempotencyKeyHeader)
	}
}

func requireLoneCRLogClean(t *testing.T, label, added, sent string) {
	t.Helper()
	// The access log's path field is the request's own escaped path (accesslog.go:787), logged
	// whatever the answer, so a value sent in the path is checked everywhere but there.
	var kept []string
	for _, field := range strings.Fields(added) {
		if !strings.HasPrefix(field, "path=") {
			kept = append(kept, field)
		}
	}
	added = strings.Join(kept, " ")
	if added == "" {
		return
	}
	if strings.ContainsRune(added, '\r') {
		t.Errorf("%s: log holds a raw carriage return", label)
	}
	lower := strings.ToLower(added)
	for _, escaped := range []string{`\r`, `\u000d`, `%0d`} {
		if strings.Contains(lower, escaped) {
			t.Errorf("%s: log holds escaped CR spelling %s", label, escaped)
		}
	}
	for _, token := range loneCRSideTokens(sent) {
		if strings.Contains(added, token) {
			t.Errorf("%s: log holds a side token of the sent value (digest %s)", label, loneCRValueDigest(sent))
		}
	}
}

type loneCRCompatAnswer struct {
	status int
	code   string
}

type loneCRFieldAttempt struct {
	request    *http.Request
	check      func(t *testing.T, response *httptest.ResponseRecorder, before, after loneCRStateSnapshot)
	sent       string
	skipLogChk bool
}

type loneCRFieldCase struct {
	name           string
	entryID        string
	row12          [][3]string
	fieldTerms     []string
	code           string
	status         int
	keyed          bool
	ordinaryStatus int
	forms          []string
	refuses        []string
	compat         map[string]loneCRCompatAnswer
	// compatNoKeyEcho marks a compat refusal that happens outside keyedWrites (e.g. a
	// v2 body decoder refusal or unkeyed route) or where the handler answers before claim.
	compatNoKeyEcho bool
	base            string
	spell           func(base, form string) string
	arrange         func(t *testing.T, rig *loneCRFieldRig, form, sent string) loneCRFieldAttempt
}

func runLoneCRFieldCases(t *testing.T, rig *loneCRFieldRig, cases []loneCRFieldCase) {
	t.Helper()
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			forms := row.forms
			if len(forms) == 0 {
				forms = loneCRStandardForms
			}
			spell := row.spell
			if spell == nil {
				spell = loneCRSpell
			}
			status := row.status
			if status == 0 {
				status = http.StatusBadRequest
			}
			for _, form := range forms {
				t.Run(form, func(t *testing.T) {
					sent := spell(row.base, form)
					attempt := row.arrange(t, rig, form, sent)
					if attempt.sent != "" {
						sent = attempt.sent
					}
					if row.keyed && attempt.request.Header.Get(contracts.IdempotencyKeyHeader) == "" {
						attempt.request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
					}
					before := rig.snapshot(t)
					logMark := 0
					if rig.logs != nil {
						logMark = rig.logs.Len()
					}
					response := loneCRServe(rig.handler, attempt.request)
					after := rig.snapshot(t)

					switch {
					case slices.Contains(row.refuses, form):
						requireLoneCRRefusal(t, row.name+"/"+form, response, status, row.code, row.fieldTerms, sent, row.keyed)
						assertLoneCRSnapshotUnchanged(t, row.name+"/"+form, before, after)
						if rig.logs != nil && !attempt.skipLogChk {
							requireLoneCRLogClean(t, row.name+"/"+form, rig.logs.String()[logMark:], sent)
						}
					case row.compat[form].code != "":
						want := row.compat[form]
						requireLoneCRCompatRefusal(t, row.name+"/"+form, response, want.status, want.code, row.keyed && !row.compatNoKeyEcho)
						if row.keyed {
							assertLoneCRSnapshotUnchanged(t, row.name+"/"+form, before, after, loneCRKeyTables...)
						} else {
							assertLoneCRSnapshotUnchanged(t, row.name+"/"+form, before, after)
						}
					default:
						want := row.ordinaryStatus
						if want == 0 {
							want = http.StatusOK
						}
						if response.Code != want {
							t.Fatalf("%s/%s: status=%d code=%q, want %d (sent digest %s)", row.name, form, response.Code, responseCode(t, response), want, loneCRValueDigest(sent))
						}
						if attempt.check != nil {
							attempt.check(t, response, before, after)
						}
					}
				})
			}
		})
	}
}
