//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	famReplayResultCommit = "0123456789abcdef0123456789abcdef01234567"
	famReplayTwoChecks    = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
		"The server records a result against a check.\n" +
		":::\n\n" +
		":::check{#k2 when=\"after_merge\"}\n" +
		"Production answers at the merged commit.\n" +
		":::\n"
	famReplayWrongToken      = `{"document":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}`
	famReplayPreferRecipient = `return=representation; include="dispatch-recipients"`
	// pmdoc's maxNesting at the warning build: a version nested past it is refused by every parse but
	// a display read, which is how T38's unreadable approved version is made.
	famReplayPmdocMaxNesting = 100
)

type famReplayForm struct {
	name   string
	insert string
}

func (f famReplayForm) loneCR() bool { return f.name == "lone-cr" || f.name == "backslash-lone-cr" }

// word is base as form's value spells it: a lone-CR form, whose side tokens a send protects, keeps
// base, and any other form takes it in lower case, so the access line of a form whose path an
// enforcement build logs as it logs any path holds no token a lone-CR form of its row protected.
func (f famReplayForm) word(base string) string {
	if f.loneCR() {
		return base
	}
	return strings.ToLower(base)
}

func famReplaySForms() []famReplayForm {
	return []famReplayForm{{"lone-cr", "\r"}, {"crlf", "\r\n"}, {"backslash-r", `\r`}}
}

func famReplayQForms() []famReplayForm {
	return append(famReplaySForms(), famReplayForm{"backslash-lone-cr", "\\\r"})
}

func famReplayCRForms() []famReplayForm {
	var out []famReplayForm
	for _, f := range famReplayQForms() {
		if f.name != "backslash-r" {
			out = append(out, f)
		}
	}
	return out
}

// famReplayField is the inventory field refusal the head answers a byte-for-byte repeat whose
// request holds a lone CR in a field the transferred inventory validates.
type famReplayField struct {
	EntryID string
	Status  int
	Code    string
	Field   string
}

type famReplayCase struct {
	Name         string
	Template     string
	Method       string
	Path         string
	Body         string
	Headers      http.Header
	Key          string
	Login        string
	StoredStatus int
	StoredBody   []byte
	RowDigest    string
	SlotLoneCR   bool
	Early        *famReplayField
	Question     bool
	SpecForm     bool
	RunHeader    string
	Tokens       []identifierSideTokenPair
	SlotValues   []string
	SeedErr      string
	// WReplay is W's repeat of the key, sent once W stored the refusal and before any build migrated
	// the database (famReplayRig.replay), which B's repeat is compared with (famReplayCompareWToB);
	// nil where the seed failed before it.
	WReplay *identifierObservedAnswer
}

type famReplayExchange struct {
	method      string
	path        string
	contentType string
	body        []byte
	credential  string
	prefer      string
}

type famReplayOpts struct {
	slotLoneCR bool
	early      *famReplayField
	question   bool
	specForm   bool
	tokens     []identifierSideTokenPair
	slotValues []string
	stored     bool
}

var (
	famReplayMu    sync.Mutex
	famReplayCases []famReplayCase
	famReplayNotes []string
)

func init() {
	registerIdentifierStackEnv(func(t *testing.T, role string, env map[string]string) {
		if roots := env["DISPATCH_SPEC_ROOTS"]; roots != "" {
			env["DISPATCH_SPEC_ROOTS"] = roots + "," + famReplaySpecRoot
			return
		}
		env["DISPATCH_SPEC_ROOTS"] = famReplaySpecRoot
	})
	registerIdentifierWarningSeeder(identifierWarningSeedHook{Name: "famReplay-stored-refusals", Seed: famReplaySeedWarning})
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "keyed/legacy-refusal-replay",
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famReplayRun,
	})
}

const (
	famReplaySpecProject = "FRSPEC"
	famReplaySpecRoot    = famReplaySpecProject + "-1"
)

type famReplayRig struct {
	t       *testing.T
	stack   *identifierRoleStack
	token   string
	seq     int
	inv     map[string]identifierInventoryEntry
	prefix  string
	counter int
	record  func(c famReplayCase)
}

func (r *famReplayRig) field(entryID string) *famReplayField {
	r.t.Helper()
	e, ok := r.inv[entryID]
	if !ok {
		r.t.Fatalf("inventory has no entry %s", entryID)
	}
	return &famReplayField{EntryID: e.ID, Status: e.Status, Code: e.Code, Field: e.Field}
}

func (r *famReplayRig) do(method, path, contentType string, body []byte, headers http.Header) httpAnswer {
	r.t.Helper()
	h := famKeyedCloneHeaders(headers)
	if len(body) > 0 && contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return doHTTPRequest(r.t, r.stack.DirectHTTP, method, r.stack.Process.url(path), idRefCanonicalHost, h, string(body))
}

func (r *famReplayRig) personSeedHeaders(method, path string) http.Header {
	return r.stack.credentialHeaders(r.t, credPersonCookie, method, path)
}

func (r *famReplayRig) credHeaders(credential string) http.Header {
	switch credential {
	case "person":
		return http.Header{"Authorization": {"Bearer " + r.token}}
	case "cookie":
		return r.stack.credentialHeaders(r.t, credPersonCookie, http.MethodPost, "/")
	case "agent":
		return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	}
	r.t.Fatalf("unknown credential %q", credential)
	return nil
}

func (r *famReplayRig) seed(method, path string, body any, want int) []byte {
	r.t.Helper()
	var raw []byte
	if body != nil {
		raw = famReplayMust(r.t, body)
	}
	ans := r.do(method, path, "application/json", raw, r.personSeedHeaders(method, path))
	if want != 0 && ans.status != want {
		r.t.Fatalf("seed %s %s: status=%d want %d (code=%s)", method, path, ans.status, want, ans.code())
	}
	return ans.body
}

func (r *famReplayRig) seedRaw(method, path, contentType string, body []byte, want int) []byte {
	r.t.Helper()
	ans := r.do(method, path, contentType, body, r.personSeedHeaders(method, path))
	if want != 0 && ans.status != want {
		r.t.Fatalf("seed %s %s: status=%d want %d (code=%s)", method, path, ans.status, want, ans.code())
	}
	return ans.body
}

func (r *famReplayRig) seedAgent(method, path string, body any, want int) []byte {
	r.t.Helper()
	ans := r.do(method, path, "application/json", famReplayMust(r.t, body), r.credHeaders("agent"))
	if want != 0 && ans.status != want {
		r.t.Fatalf("seed agent %s %s: status=%d want %d (code=%s)", method, path, ans.status, want, ans.code())
	}
	return ans.body
}

func (r *famReplayRig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.stack.Pool.Exec(context.Background(), statement, args...); err != nil {
		r.t.Fatalf("seed database (%s): %v", strings.Fields(statement)[0], err)
	}
}

func (r *famReplayRig) newProject() string {
	r.t.Helper()
	r.seq++
	n := r.seq
	key := fmt.Sprintf("%s%c%c", r.prefix, 'A'+n/26%26, 'A'+n%26)
	r.stack.ensureSeedProject(r.t, key)
	return key
}

type famReplayCreated struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

type famReplayUploaded struct {
	Artifact struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"artifact"`
}

func famReplayDecode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode seed answer: %v (sha256=%s)", err, sha256HexString(string(raw)))
	}
	return v
}

func (r *famReplayRig) newIssue(fields map[string]any) string {
	r.t.Helper()
	project := r.newProject()
	body := map[string]any{"project": project, "title": "Replay issue " + project, "spec": "A spec\n", "force": true}
	for k, v := range fields {
		body[k] = v
	}
	return famReplayDecode[famReplayCreated](r.t, r.seed(http.MethodPost, "/api/v1/issues", body, http.StatusCreated)).Key
}

func (r *famReplayRig) document(owner, name, content string) famReplayUploaded {
	r.t.Helper()
	return famReplayDecode[famReplayUploaded](r.t, r.seed(http.MethodPost, owner+"/artifacts", map[string]any{"name": name, "content": content}, http.StatusCreated))
}

func famReplayMultipart(t *testing.T, fields map[string]string, filename, contentType string, content []byte) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := writer.WriteField(name, fields[name]); err != nil {
			t.Fatal(err)
		}
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, filename))
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType()
}

func famReplayPNG(body string) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), body...)
}

func (r *famReplayRig) issueImage(owner, name string) famReplayUploaded {
	r.t.Helper()
	body, ct := famReplayMultipart(r.t, map[string]string{"name": name}, "replay.png", "image/png", famReplayPNG("pixels "+name))
	return famReplayDecode[famReplayUploaded](r.t, r.seedRaw(http.MethodPost, owner+"/artifacts", ct, body, http.StatusCreated))
}

func (r *famReplayRig) uploadJSON(owner string, body map[string]any) famReplayExchange {
	return famReplayExchange{method: http.MethodPost, path: owner + "/artifacts", credential: "person", body: famReplayMust(r.t, body)}
}

func (r *famReplayRig) uploadImageExchange(owner string, fields map[string]string) famReplayExchange {
	fields["actor"] = `{"kind":"session","id":"fam-replay-uploader-session"}`
	body, ct := famReplayMultipart(r.t, fields, "replay.png", "image/png", famReplayPNG("replacement pixels"))
	return famReplayExchange{method: http.MethodPost, path: owner + "/artifacts", credential: "person", body: body, contentType: ct}
}

func famReplayMust(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func famReplayActor(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

func famReplayTok(field, left, right string) []identifierSideTokenPair {
	return []identifierSideTokenPair{{FieldID: field, Left: left, Right: right}}
}

func (r *famReplayRig) send(ex famReplayExchange, key, runHeader string) (httpAnswer, http.Header) {
	r.t.Helper()
	ct := ex.contentType
	if ct == "" {
		ct = "application/json"
	}
	h := r.credHeaders(ex.credential)
	h.Set(contracts.IdempotencyKeyHeader, key)
	if runHeader != "" {
		h.Set(contracts.GoingRunHeader, runHeader)
	}
	if ex.prefer != "" {
		h.Set("Prefer", ex.prefer)
	}
	if len(ex.body) > 0 {
		h.Set("Content-Type", ct)
	}
	ans := r.do(ex.method, ex.path, ct, ex.body, h)
	return ans, h
}

func (r *famReplayRig) liveRun() string {
	r.t.Helper()
	ans := r.do(http.MethodPost, "/api/v1/going/requests", "application/json",
		famReplayMust(r.t, map[string]any{"words": "Which replay case is this?", "project": ""}), r.credHeaders("person"))
	if ans.status != http.StatusCreated {
		r.t.Fatalf("record going run: status=%d code=%s", ans.status, ans.code())
	}
	var run struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &run); err != nil || run.ID == "" {
		r.t.Fatalf("decode going run: %v", err)
	}
	return run.ID
}

func (r *famReplayRig) store(name, template, wantCode string, ex famReplayExchange, opts famReplayOpts, runHeader string) famReplayCase {
	r.t.Helper()
	r.counter++
	key := fmt.Sprintf("fam-replay-%s-%d", strings.ToLower(strings.NewReplacer("/", "-", "_", "-").Replace(name)), r.counter)
	ans, headers := r.send(ex, key, runHeader)
	c := famReplayCase{
		Name:         name,
		Template:     template,
		Method:       ex.method,
		Path:         ex.path,
		Body:         string(ex.body),
		Headers:      headers,
		Key:          key,
		StoredStatus: ans.status,
		StoredBody:   ans.body,
		SlotLoneCR:   opts.slotLoneCR,
		Early:        opts.early,
		Question:     opts.question,
		SpecForm:     opts.specForm,
		RunHeader:    runHeader,
		Tokens:       opts.tokens,
		SlotValues:   opts.slotValues,
	}
	switch {
	case ans.status < 400 || ans.code() != wantCode:
		c.SeedErr = fmt.Sprintf("warning build answered %d %s, want stored refusal %s", ans.status, ans.code(), wantCode)
	default:
		keys, _, _ := famKeyedKeyCount(r.t, r.stack.Pool, key)
		if keys != 1 {
			c.SeedErr = fmt.Sprintf("warning build stored %d request_keys rows for the refusal, want 1", keys)
		} else {
			c.Login = famKeyedKeyLogin(r.t, r.stack.Pool, key)
			c.RowDigest = famKeyedKeyRowDigest(r.t, r.stack.Pool, c.Login, key)
		}
	}
	return c
}

// keyed stores one template refusal under a key, in a subtest named along the family's own path
// (keyed/legacy-refusal-replay/<template>/<variant>/w-seed), so a selector that runs a replay case
// also seeds it, and one failed seed fails only its own case. A request whose own value the head
// refuses (opts.early) is stored a second time under a going run that then ends, so its repeat
// reaches the stored answer through withinGoingRun's refused-run path, which runs before the
// head's pre-claim rule, rather than meeting the rule. W repeats each key once its run has ended,
// as every later repeat meets it.
func (r *famReplayRig) keyed(template, variant, wantCode string, build func() (famReplayExchange, famReplayOpts)) {
	name := template + "/" + variant
	parent := r.t
	parent.Run("keyed/legacy-refusal-replay/"+name+"/w-seed", func(t *testing.T) {
		r.t = t
		defer func() { r.t = parent }()
		ex, opts := build()
		if opts.stored {
			return
		}
		cases := []famReplayCase{r.store(name, template, wantCode, ex, opts, "")}
		if opts.early != nil && ex.credential == "person" {
			run := r.liveRun()
			cases = append(cases, r.store(name+"/going-run-refused", template, wantCode, ex, opts, run))
			r.exec(`UPDATE going_requests SET ends_at = now() - interval '1 second' WHERE id = $1::uuid`, run)
		}
		for _, c := range cases {
			r.replay(&c)
			r.record(c)
		}
	})
}

// replay repeats c's request on W under its key, in a request capture of its own, as B's repeat of
// the key after the migration sends it (famReplaySend), and keeps W's answer on c. A repeat W does
// not mark as replayed, or that leaves an effect, fails the seed as the fixture's, never as a
// W-to-B difference.
func (r *famReplayRig) replay(c *famReplayCase) {
	r.t.Helper()
	if c.SeedErr != "" {
		return
	}
	ans, obs, lines := famReplaySend(r.t, r.stack, *c, r.stack.nextUserAgent("fam-replay-w-"+c.Template), r.inv)
	for _, place := range famReplayWEchoPlaces(*c, ans, lines) {
		r.t.Errorf("%s: W's repeat holds the lone CR its request sent at %s, outside the refusal's error", c.Name, place)
	}
	if rep := ans.header.Get(contracts.IdempotencyReplayedHeader); rep != "?1" {
		r.t.Errorf("%s: W answered its own key's repeat %d with %s=%q, want ?1", c.Name, ans.status, contracts.IdempotencyReplayedHeader, rep)
	}
	if famKeyedKeyRowDigest(r.t, r.stack.Pool, c.Login, c.Key) != c.RowDigest {
		r.t.Errorf("%s: W's repeat modified the held request_keys row", c.Name)
	}
	c.WReplay = &obs
}

// famReplayWEchoPlaces scans W's repeat of a stored refusal whose lone CR no side token can name, a
// role name's (T7, T10, T11 and T13, whose value must spell the role exactly), where the value is
// sent: W's legacy refusal quotes the name it refuses in its error (api/artifacts.go:3030-3032 and
// :3122, api/artifact_rename.go:154 at W 6cece6d2), so the scan leaves out that one member, and
// every other place of W's answer and lines must hold no lone CR the request sent
// (identifierLoneCRPlaces). It records the scan (identifierNoteLoneCRLayerScan), so the send is
// covered in every run that seeds it, whether or not the run holds keyed/legacy-refusal-replay. A
// repeat whose slot carries side tokens, or that sends no lone CR, is left to them.
func famReplayWEchoPlaces(c famReplayCase, ans httpAnswer, lines []string) []string {
	req := identifierBuiltRequest{Method: c.Method, Path: c.Path, Body: c.Body, Headers: famKeyedCloneHeaders(c.Headers)}
	if len(famReplayRepeatTokens(c)) > 0 || !identifierRequestHoldsLoneCR(req) {
		return nil
	}
	identifierNoteLoneCRLayerScan(req)
	return identifierLoneCRPlaces(ans.body, ans.header, lines, []identifierStructuredException{{JSONPath: "$.error"}}, identifierSentBackslashRValues(req))
}

// TestFamReplayScansWsRepeatOfATokenlessLoneCRSeed holds W's repeat of a role-name seed to its scan
// (famReplayWEchoPlaces): W's refusal quoting the name in its error passes and records the scan, so
// the shared send path's check counts the send as scanned; the same answer scanned without leaving
// out the error fails there, as does the lone CR in another member of the body or in a line; a seed
// with side tokens is left to them and records nothing; and a token-less seed that no scan covered
// still fails that check by its case's name.
func TestFamReplayScansWsRepeatOfATokenlessLoneCRSeed(t *testing.T) {
	seed := func(path string, tokens []identifierSideTokenPair) famReplayCase {
		return famReplayCase{Name: "T13/r1-name-lone-cr", Method: http.MethodPatch, Path: path, Body: `{"name":"Plan\r.md"}`,
			Headers: http.Header{"Content-Type": {"application/json"}}, SlotLoneCR: true, Tokens: tokens}
	}
	request := func(c famReplayCase) identifierBuiltRequest {
		return identifierBuiltRequest{Method: c.Method, Path: c.Path, Body: c.Body, Headers: c.Headers}
	}
	refusal := `{"code":"ARTIFACT_ROLE_NAME","error":"\"Plan\\r.md\" gives the slug plan-md, the slug of the issue's plan document, which this document is not; give it another name"}`
	answer := func(body string) httpAnswer {
		return httpAnswer{status: http.StatusConflict, header: http.Header{"Content-Type": {"application/json"}}, body: []byte(body)}
	}

	scanned := seed("/api/v1/artifacts/fam-replay-w-echo-scanned", nil)
	if places := famReplayWEchoPlaces(scanned, answer(refusal), []string{`msg="request" method=PATCH status=409`}); len(places) != 0 {
		t.Fatalf("W's refusal quoting the name in its error must pass: %v", places)
	}
	if !identifierLoneCRLayerScanned(identifierRequestKey(request(scanned))) {
		t.Fatal("the scan of W's repeat must be recorded for the shared send path's check")
	}
	if places := identifierLoneCRPlaces([]byte(refusal), nil, nil, nil, nil); !slices.ContainsFunc(places, func(p string) bool { return strings.HasPrefix(p, "body $.error ") }) {
		t.Errorf("the refusal scanned without leaving out its error must fail there: %v", places)
	}
	echoed := strings.Replace(refusal, `{"code"`, `{"name":"Plan\r.md","code"`, 1)
	if places := famReplayWEchoPlaces(scanned, answer(echoed), nil); !slices.ContainsFunc(places, func(p string) bool { return strings.HasPrefix(p, "body $.name ") }) {
		t.Errorf("the lone CR in another member of W's answer must fail there: %v", places)
	}
	if places := famReplayWEchoPlaces(scanned, answer(refusal), []string{"msg=\"refused\" name=\"Plan\\r.md\""}); !slices.ContainsFunc(places, func(p string) bool { return strings.HasPrefix(p, "line") }) {
		t.Errorf("the lone CR in one of W's lines must fail there: %v", places)
	}
	tokened := seed("/api/v1/artifacts/fam-replay-w-echo-tokens", famReplayTok("name", "Plan", ".md"))
	if places := famReplayWEchoPlaces(tokened, answer(`{"name":"Plan\r.md"}`), nil); places != nil || identifierLoneCRLayerScanned(identifierRequestKey(request(tokened))) {
		t.Errorf("a seed with side tokens must be left to them and record no scan: %v", places)
	}

	rig := &identifierSharedRig{}
	rig.noteLoneCRSend("TestIdentifierRefusalsLive/keyed/legacy-refusal-replay/T13/r1-name-lone-cr/w-seed", "W", request(scanned))
	unscanned := seed("/api/v1/artifacts/fam-replay-w-echo-unscanned", nil)
	rig.noteLoneCRSend("TestIdentifierRefusalsLive/keyed/legacy-refusal-replay/T10/r1-name-lone-cr/w-seed", "W", request(unscanned))
	counts, findings := rig.loneCRSendFindings()
	if want := (identifierLoneCRSendCounts{Recorded: 2, LoneCRLayer: 1}); counts != want {
		t.Errorf("counts %+v, want %+v", counts, want)
	}
	if len(findings) != 1 || !strings.HasSuffix(findings[0], "case TestIdentifierRefusalsLive/keyed/legacy-refusal-replay/T10/r1-name-lone-cr/w-seed") {
		t.Errorf("the seed no scan covered must fail by its case's name, and only it: %q", findings)
	}
}

func famReplayRecord(c famReplayCase) {
	if c.SeedErr == "" {
		var stored struct{ Error string }
		if err := json.Unmarshal(c.StoredBody, &stored); err != nil || stored.Error == "" {
			c.SeedErr = "stored replay has no readable error for its source metadata"
		} else if _, err := famReplayReplaceSourceSlots(c, stored.Error, true); err != nil {
			c.SeedErr = "stored replay source metadata: " + err.Error()
		}
	}
	famReplayMu.Lock()
	defer famReplayMu.Unlock()
	famReplayCases = append(famReplayCases, c)
}

func famReplaySeedWarning(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	inv := loadIdentifierInventory(t)
	byID := map[string]identifierInventoryEntry{}
	for _, e := range inv.Entries {
		byID[e.ID] = e
	}
	famReplayMu.Lock()
	famReplayCases = nil
	famReplayNotes = []string{
		"T3 not stored: answered only on a concurrent insert race; the api row seeds its stored answer",
		"T14 not stored: PUT /api/v2/settings/delivery is OfINFRA979, keyed on neither version, so it has no replay",
		"T17, T42, T43, T47, T48 are never stored under a key",
		"T30 not stored: CLAIM_CONTENDED needs a gated two-change listener race the shared listener proxy cannot gate",
		"T32 not stored: no current writer makes a lone-CR ask or block address",
	}
	famReplayMu.Unlock()

	r := &famReplayRig{t: t, stack: w, inv: byID, prefix: "FR", record: famReplayRecord}
	minted := famReplayDecode[struct {
		Token string `json:"token"`
	}](t, r.seed(http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "fam replay", "scopes": []string{"person", "approve"}}, http.StatusCreated))
	if minted.Token == "" {
		t.Fatal("W minted no personal token")
	}
	r.token = minted.Token

	famReplaySeedT1(r)
	famReplaySeedT2(r)
	famReplaySeedT4(r)
	famReplaySeedUploads(r)
	famReplaySeedRenames(r)
	famReplaySeedT15(r)
	famReplaySeedGroups(r)
	famReplaySeedRemovals(r)
	famReplaySeedReviews(r)
	famReplaySeedT27(r)
	famReplaySeedT29(r)
	famReplaySeedT31(r)
	famReplaySeedSlugReferences(r)
	famReplaySeedT35(r)
	famReplaySeedMarks(r)
	famReplaySeedDaemonWrites(r)
	famReplaySeedT49(r)
	famReplaySeedSpecForm(r)
}

func famReplaySeedT1(r *famReplayRig) {
	for _, form := range famReplaySForms() {
		r.keyed("T1", "r1-actor-id-"+form.name, "DOCUMENT_WRITER_NOT_ARCHITECT", func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(map[string]any{"labels": []string{"legion"}})
			r.exec(`insert into project_role_holder_marks (project_key) values ($1)`, strings.Split(key, "-")[0])
			opts := famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{"FRTONERA" + form.insert + "FRTONERB"}, tokens: famReplayTok("actor.id", "FRTONERA", "FRTONERB")}
			if form.loneCR() {
				opts.early = r.field("r01-post-api-v1-issues-key-artifacts-actor-id-json")
			}
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/issues/" + key + "/artifacts", credential: "agent",
				body: famReplayMust(r.t, map[string]any{"name": "verification.md", "content": famReplayTwoChecks, "actor": famReplayActor("FRTONERA" + form.insert + "FRTONERB")})}, opts
		})
		r.keyed("T1", "s5-architect-"+form.name, "DOCUMENT_WRITER_NOT_ARCHITECT", func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(map[string]any{"labels": []string{"legion"}})
			r.exec(`insert into project_role_holder_marks (project_key) values ($1)`, strings.Split(key, "-")[0])
			r.exec(`insert into issue_role_session_holders (issue_key, role, session) values ($1, 'architect', $2)`, key, "FRTONESA"+form.insert+"FRTONESB")
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/issues/" + key + "/artifacts", credential: "agent",
					body: famReplayMust(r.t, map[string]any{"name": "verification.md", "content": famReplayTwoChecks, "actor": famReplayActor("fam-replay-writer-session")})},
				famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{"FRTONESA" + form.insert + "FRTONESB"}, tokens: famReplayTok("architects", "FRTONESA", "FRTONESB")}
		})
	}
}

func famReplaySeedT2(r *famReplayRig) {
	for _, form := range []struct {
		name, suffix string
		loneCR       bool
	}{
		{"trailing-lone-cr", "\r", true},
		{"trailing-crlf", "\r\n", false},
		{"interior-backslash-r", `\rpath`, false},
	} {
		r.keyed("T2", "r1-url-"+form.name, "EXTERNAL_LINK_TAKEN", func() (famReplayExchange, famReplayOpts) {
			link := fmt.Sprintf("https://example.test/FRTTWOA/%s%s", uuid.NewString()[:8], form.suffix)
			holder := r.newIssue(nil)
			r.seed(http.MethodPatch, "/api/v1/issues/"+holder, map[string]any{"external_links": []map[string]string{{"url": link}}}, http.StatusOK)
			key := r.newIssue(nil)
			opts := famReplayOpts{slotLoneCR: form.loneCR, slotValues: []string{link}, tokens: famReplayTok("external_links[].url", "FRTTWOA", "")}
			if form.loneCR {
				opts.early = r.field("r07-patch-api-v1-issues-key-external-links-url")
			}
			return famReplayExchange{method: http.MethodPatch, path: "/api/v1/issues/" + key, credential: "person",
				body: famReplayMust(r.t, map[string]any{"external_links": []map[string]string{{"url": link}}, "actor": famReplayActor("fam-replay-linker-session")})}, opts
		})
	}
}

func famReplaySeedT4(r *famReplayRig) {
	for _, form := range famReplaySForms() {
		r.keyed("T4", "r1-session-"+form.name, "BROADCAST_EMPTY", func() (famReplayExchange, famReplayOpts) {
			opts := famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{"FRTFOURA" + form.insert + "FRTFOURB"}, tokens: famReplayTok("session_ids[]", "FRTFOURA", "FRTFOURB")}
			if form.loneCR() {
				opts.early = r.field("r15-post-api-v1-broadcasts-session-ids")
			}
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/broadcasts", credential: "person",
				body: famReplayMust(r.t, map[string]any{"body": "A replay broadcast.", "delivery": "btw", "session_ids": []string{"FRTFOURA" + form.insert + "FRTFOURB"}})}, opts
		})
	}
}

func famReplaySeedUploads(r *famReplayRig) {
	actor := famReplayActor("fam-replay-uploader-session")
	jsonName := "r09-post-api-v1-issues-key-artifacts-name-json"
	formName := "r09-post-api-v1-issues-key-artifacts-form-name-multipart-form"
	early := func(form famReplayForm, entryID string) *famReplayField {
		if form.loneCR() {
			return r.field(entryID)
		}
		return nil
	}
	for _, form := range famReplayQForms() {
		r.keyed("T5", "r1-name-"+form.name, "PRECONDITION_FAILED", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			var precondition map[string]string
			_ = json.Unmarshal([]byte(famReplayWrongToken), &precondition)
			return r.uploadJSON(owner, map[string]any{"name": "FRTFIVEA" + form.insert + "FRTFIVEB.md", "content": "# T5\n", "precondition": precondition, "actor": actor}),
				famReplayOpts{slotLoneCR: form.loneCR(), early: early(form, jsonName), slotValues: []string{"FRTFIVEA" + form.insert + "FRTFIVEB.md"}, tokens: famReplayTok("name", "FRTFIVEA", "FRTFIVEB")}
		})
		r.keyed("T6", "r2-name-"+form.name, "PRECONDITION_FAILED", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := "FRTSIXA" + form.insert + "FRTSIXB.png"
			r.issueImage(owner, name)
			return r.uploadImageExchange(owner, map[string]string{"name": name, "precondition": famReplayWrongToken}),
				famReplayOpts{slotLoneCR: form.loneCR(), early: early(form, formName), slotValues: []string{name}, tokens: famReplayTok("form:name", "FRTSIXA", "FRTSIXB")}
		})
		r.keyed("T8", "r1-s3-name-"+form.name, "ARTIFACT_KIND_MISMATCH", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := "FRTEIGHTA" + form.insert + "FRTEIGHTB.png"
			r.issueImage(owner, name)
			return r.uploadJSON(owner, map[string]any{"name": name, "content": "# T8\n", "actor": actor}),
				famReplayOpts{slotLoneCR: form.loneCR(), early: early(form, jsonName), slotValues: []string{name}, tokens: famReplayTok("name", "FRTEIGHTA", "FRTEIGHTB")}
		})
		r.keyed("T9", "r1-s3-name-"+form.name, "ARTIFACT_INPUT", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := "FRTNINEA" + form.insert + "FRTNINEB.md"
			r.document(owner, name, "# T9\n\nHeld.\n")
			return r.uploadJSON(owner, map[string]any{"name": name, "actor": actor}),
				famReplayOpts{slotLoneCR: form.loneCR(), early: early(form, jsonName), slotValues: []string{name}, tokens: famReplayTok("name", "FRTNINEA", "FRTNINEB")}
		})
	}
	for _, form := range famReplaySForms() {
		r.keyed("T8", "s3-name-"+form.name, "ARTIFACT_KIND_MISMATCH", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			image := r.issueImage(owner, "FRTEIGHTSA"+form.insert+"FRTEIGHTSB.png")
			return r.uploadJSON(owner, map[string]any{"name": image.Artifact.Slug, "content": "# T8\n", "actor": actor}),
				famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{image.Artifact.Name}, tokens: famReplayTok("stored name", "FRTEIGHTSA", "FRTEIGHTSB")}
		})
		r.keyed("T9", "s3-name-"+form.name, "ARTIFACT_INPUT", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			doc := r.document(owner, "FRTNINESA"+form.insert+"FRTNINESB.md", "# T9\n\nHeld.\n")
			return r.uploadJSON(owner, map[string]any{"name": doc.Artifact.Slug, "actor": actor}),
				famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{doc.Artifact.Name}, tokens: famReplayTok("stored name", "FRTNINESA", "FRTNINESB")}
		})
		r.keyed("T21", "s1-name-"+form.name, "DOCUMENT_RETIRED", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := "FRTTWONEA" + form.insert + "FRTTWONEB.md"
			doc := r.document(owner, name, "# T21\n\nRetired.\n")
			r.exec(`insert into artifact_retirements (artifact_id) values ($1::uuid)`, doc.Artifact.ID)
			return r.uploadJSON(owner, map[string]any{"name": name, "content": "# T21\n\nAgain.\n", "actor": actor}),
				famReplayOpts{slotLoneCR: form.loneCR(), early: early(form, jsonName), slotValues: []string{doc.Artifact.Name}, tokens: famReplayTok("name", "FRTTWONEA", "FRTTWONEB")}
		})
	}
	for _, form := range famReplayCRForms() {
		r.keyed("T7", "r1-name-"+form.name, "DECISIONS_ARE_NODES", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			value := "decisions" + form.insert + ".md"
			return r.uploadJSON(owner, map[string]any{"name": value, "content": "# Decisions\n", "actor": actor}),
				famReplayOpts{slotLoneCR: form.loneCR(), early: early(form, jsonName), slotValues: []string{value}}
		})
		r.keyed("T10", "r1-name-"+form.name, "ARTIFACT_ROLE_NAME", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			value := "Plan" + form.insert + ".md"
			return r.uploadJSON(owner, map[string]any{"name": value, "actor": actor}),
				famReplayOpts{slotLoneCR: form.loneCR(), early: early(form, jsonName), slotValues: []string{value}}
		})
		r.keyed("T11", "r1-name-"+form.name, "ARTIFACT_ROLE_NAME", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			value := "Plan" + form.insert + ".md"
			return r.uploadImageExchange(owner, map[string]string{"name": value}),
				famReplayOpts{slotLoneCR: form.loneCR(), early: early(form, formName), slotValues: []string{value}}
		})
	}
}

func famReplaySeedRenames(r *famReplayRig) {
	rename := func(id, name string) famReplayExchange {
		return famReplayExchange{method: http.MethodPatch, path: "/api/v1/artifacts/" + id, credential: "person", body: famReplayMust(r.t, map[string]any{"name": name})}
	}
	renameEntry := "r10-patch-api-v1-artifacts-id-name"
	for _, form := range famReplayQForms() {
		r.keyed("T12", "r1-s3-name-"+form.name, "ARTIFACT_NAME_TAKEN", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := "FRTTWELVEA" + form.insert + "FRTTWELVEB.md"
			r.document(owner, name, "# Held\n")
			other := r.document(owner, "fam-replay-t12-other.md", "# Other\n")
			opts := famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{name}, tokens: famReplayTok("name", "FRTTWELVEA", "FRTTWELVEB")}
			if form.loneCR() {
				opts.early = r.field(renameEntry)
			}
			return rename(other.Artifact.ID, name), opts
		})
	}
	for _, form := range famReplaySForms() {
		r.keyed("T12", "s3-name-"+form.name, "ARTIFACT_NAME_TAKEN", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			held := r.document(owner, "FRTTWELVESA"+form.insert+"FRTTWELVESB.md", "# Held\n")
			other := r.document(owner, "fam-replay-t12-other.md", "# Other\n")
			return rename(other.Artifact.ID, held.Artifact.Slug), famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{held.Artifact.Name}, tokens: famReplayTok("stored name", "FRTTWELVESA", "FRTTWELVESB")}
		})
		r.keyed("T20", "s2-name-"+form.name, "ARTIFACT_KIND_MISMATCH", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			image := r.issueImage(owner, "FRTTWENTYA"+form.insert+"FRTTWENTYB.png")
			return rename(image.Artifact.ID, "fam-replay-t20-renamed.md"), famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{image.Artifact.Name}, tokens: famReplayTok("stored name", "FRTTWENTYA", "FRTTWENTYB")}
		})
	}
	for _, form := range famReplayCRForms() {
		r.keyed("T13", "r1-name-"+form.name, "ARTIFACT_ROLE_NAME", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			doc := r.document(owner, "fam-replay-t13.md", "# T13\n")
			value := "Plan" + form.insert + ".md"
			opts := famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{value}}
			if form.loneCR() {
				opts.early = r.field(renameEntry)
			}
			return rename(doc.Artifact.ID, value), opts
		})
	}
}

// resultIssue is a new issue holding a verification document and a screenshot named shot, and the
// screenshot's dispatch:// reference.
func (r *famReplayRig) resultIssue(shot string) (string, string) {
	r.t.Helper()
	key := r.newIssue(nil)
	r.document("/api/v1/issues/"+key, "verification.md", famReplayTwoChecks)
	image := r.issueImage("/api/v1/issues/"+key, shot)
	return key, "dispatch://" + key + "/artifact/" + image.Artifact.Slug
}

func famReplayResultRequest(screenshot string) map[string]any {
	return map[string]any{
		"check": "k1", "verdict": "pass", "commit": famReplayResultCommit,
		"negative_control": "Broke what the check proves and the run failed.",
		"screenshots":      []string{screenshot},
		"actor":            famReplayActor("fam-replay-recorder-session"),
	}
}

// famReplaySeedT15 stores the result refusals of a screenshot reference holding each form, whose
// screenshot is named by two side tokens, which the reference spells in the screenshot's slug. An
// interior form goes where it went in the reference to a screenshot named shot.png (slug shot-png),
// half way along that reference, so the head's answer is the stored refusal's replay it was.
func famReplaySeedT15(r *famReplayRig) {
	const left, right = "frtfifteena", "frtfifteenb"
	for _, form := range []struct {
		name   string
		insert string
		lead   bool
		loneCR bool
	}{
		{"r1-leading-lone-cr", "\r", true, true},
		{"r1-interior-lone-cr", "\r", false, true},
		{"r1-interior-crlf", "\r\n", false, false},
		{"r1-interior-backslash-r", `\r`, false, false},
		{"r1-interior-backslash-lone-cr", "\\\r", false, true},
	} {
		r.keyed("T15", form.name, "RESULT_INPUT", func() (famReplayExchange, famReplayOpts) {
			key, shot := r.resultIssue(left + "-" + right + ".png")
			slug := shot[strings.LastIndex(shot, "/")+1:]
			if !strings.Contains(slug, left) || !strings.Contains(slug, right) {
				r.t.Fatalf("T15: the screenshot's slug does not spell both side tokens (sha256=%s)", sha256HexString(slug))
			}
			value := form.insert + shot
			if !form.lead {
				at := (len(shot) - len(slug) + len("shot-png")) / 2
				value = shot[:at] + form.insert + shot[at:]
			}
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/issues/" + key + "/results", credential: "person",
				body: famReplayMust(r.t, famReplayResultRequest(value))}, famReplayOpts{slotLoneCR: form.loneCR, slotValues: []string{value}, tokens: famReplayTok("screenshots[]", left, right)}
		})
	}
}

func (r *famReplayRig) groupExchange(name string, sessions ...string) famReplayExchange {
	return famReplayExchange{method: http.MethodPost, path: "/api/v1/delivery/session-groups", credential: "person",
		body: famReplayMust(r.t, map[string]any{"name": name, "sessions": sessions, "actor": famReplayActor("fam-replay-group-session")})}
}

func (r *famReplayRig) seedPopulation(session, title string) {
	r.t.Helper()
	r.counter++
	r.exec(`insert into delivery_pull_requests (repo, number, title, url, author, sessions) values ('acme/fam-replay', $1, 'Replay pull request', $2, 'octocat', array[$3::text])`,
		r.counter, fmt.Sprintf("https://github.com/acme/fam-replay/pull/%d", r.counter), session)
	r.exec(`insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, session, title)
}

func famReplaySeedGroups(r *famReplayRig) {
	nameEntry := "r11-post-api-v1-delivery-session-groups-name"
	sessionsEntry := "r12-post-api-v1-delivery-session-groups-sessions"
	rnd := func() string { return strings.ToLower(uuid.NewString()[:6]) }
	for _, form := range famReplaySForms() {
		r.keyed("T18", "s1-member-"+form.name, "SESSION_IN_GROUP", func() (famReplayExchange, famReplayOpts) {
			member := "FRTEIGHTEENMA" + form.insert + "FRTEIGHTEENMB" + rnd()
			r.seed(http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{"name": "fam-replay-t18-group-" + rnd(), "sessions": []string{member}}, http.StatusCreated)
			opts := famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{member}, tokens: famReplayTok("member", "FRTEIGHTEENMA", "FRTEIGHTEENMB")}
			if form.loneCR() {
				opts.early = r.field(sessionsEntry)
			}
			return r.groupExchange("fam-replay-t18-other-"+rnd(), member), opts
		})
		r.keyed("T16", "s2-session-"+form.name, "SESSION_GROUP_NAME_IS_SESSION_TITLE", func() (famReplayExchange, famReplayOpts) {
			session := "FRTSIXTEENSA" + form.insert + "FRTSIXTEENSB" + rnd()
			title := "fam-replay-t16-title-" + rnd()
			r.seedPopulation(session, title)
			return r.groupExchange(title, "fam-replay-t16-member-"+rnd()), famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{session}, tokens: famReplayTok("pull-request session", "FRTSIXTEENSA", "FRTSIXTEENSB")}
		})
	}
	for _, form := range famReplayQForms() {
		r.keyed("T18", "s2-group-name-"+form.name, "SESSION_IN_GROUP", func() (famReplayExchange, famReplayOpts) {
			member := "fam-replay-t18-member-" + rnd()
			name := "FRTEIGHTEENGA" + form.insert + "FRTEIGHTEENGB" + rnd()
			r.seed(http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{"name": name, "sessions": []string{member}}, http.StatusCreated)
			return r.groupExchange("fam-replay-t18-other-"+rnd(), member), famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{name}, tokens: famReplayTok("group name", "FRTEIGHTEENGA", "FRTEIGHTEENGB")}
		})
		r.keyed("T19", "s1-group-name-"+form.name, "SESSION_GROUP_NAME_TAKEN", func() (famReplayExchange, famReplayOpts) {
			name := "FRTNINETEENA" + form.insert + "FRTNINETEENB" + rnd()
			r.seed(http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{"name": name, "sessions": []string{"fam-replay-t19-member-" + rnd()}}, http.StatusCreated)
			opts := famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{name}, tokens: famReplayTok("group name", "FRTNINETEENA", "FRTNINETEENB")}
			if form.loneCR() {
				opts.early = r.field(nameEntry)
			}
			return r.groupExchange(name, "fam-replay-t19-other-"+rnd()), opts
		})
		r.keyed("T16", "r1-group-name-"+form.name, "SESSION_GROUP_NAME_IS_SESSION_TITLE", func() (famReplayExchange, famReplayOpts) {
			title := "FRTSIXTEENRA" + form.insert + "FRTSIXTEENRB" + rnd()
			r.seedPopulation("fam-replay-t16-session-"+rnd(), title)
			opts := famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{title}, tokens: famReplayTok("name", "FRTSIXTEENRA", "FRTSIXTEENRB")}
			if form.loneCR() {
				opts.early = r.field(nameEntry)
			}
			return r.groupExchange(title, "fam-replay-t16-member-"+rnd()), opts
		})
	}
}

func famReplaySeedRemovals(r *famReplayRig) {
	for _, form := range famReplaySForms() {
		r.keyed("T22", "s2-name-"+form.name, "ARTIFACT_NOT_UNTOUCHED", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			doc := r.document(owner, "FRTTWTWOA"+form.insert+"FRTTWTWOB.md", "# T22\n\nIt holds text.\n")
			return famReplayExchange{method: http.MethodDelete, path: "/api/v2/artifacts/" + doc.Artifact.ID, credential: "person",
				body: famReplayMust(r.t, map[string]any{"actor": famReplayActor("fam-replay-remover-session")})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{doc.Artifact.Name}, tokens: famReplayTok("stored name", "FRTTWTWOA", "FRTTWTWOB")}
		})
		r.keyed("T23", "s2-name-"+form.name, "ARTIFACT_PROJECT_DOCUMENT", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/projects/" + r.newProject()
			doc := r.document(owner, "FRTTWTHREEA"+form.insert+"FRTTWTHREEB.md", "# T23\n")
			return famReplayExchange{method: http.MethodDelete, path: "/api/v2/artifacts/" + doc.Artifact.ID, credential: "person",
				body: famReplayMust(r.t, map[string]any{"actor": famReplayActor("fam-replay-remover-session")})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{doc.Artifact.Name}, tokens: famReplayTok("stored name", "FRTTWTHREEA", "FRTTWTHREEB")}
		})
	}
}

func famReplaySeedReviews(r *famReplayRig) {
	for _, form := range famReplaySForms() {
		r.keyed("T24", "s2-name-"+form.name, "REVIEW_VERSION_MOVED", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := "FRTTWFOURA" + form.insert + "FRTTWFOURB.md"
			doc := r.document(owner, name, "# T24\n\nFirst.\n")
			r.document(owner, name, "# T24\n\nSecond.\n")
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/artifacts/" + doc.Artifact.ID + "/versions/1/reviews", credential: "person",
				body: famReplayMust(r.t, map[string]any{"state": "approved"})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{doc.Artifact.Name}, tokens: famReplayTok("stored name", "FRTTWFOURA", "FRTTWFOURB")}
		})
		r.keyed("T25", "s1-name-"+form.name, "NO_VERSION", func() (famReplayExchange, famReplayOpts) {
			created := famReplayDecode[famReplayCreated](r.t, r.seed(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.newProject(), "title": "Replay T25", "spec": "A spec\n", "force": true}, http.StatusCreated))
			owner := "/api/v1/issues/" + created.Key
			blank := famReplayDecode[famReplayUploaded](r.t, r.seed(http.MethodPost, owner+"/artifacts", map[string]any{"name": "FRTTWFIVEA" + form.insert + "FRTTWFIVEB.md"}, http.StatusCreated))
			r.exec(`delete from artifact_versions where artifact_id = $1::uuid`, blank.Artifact.ID)
			r.exec(`update artifacts set slug = 'verification-md', role = 'verification' where id = $1::uuid`, blank.Artifact.ID)
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/artifacts/" + created.PrimaryArtifactID + "/approval-requests", credential: "agent",
				body: famReplayMust(r.t, map[string]any{"include_verification": true, "actor": famReplayActor("fam-replay-requester-session")})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{blank.Artifact.Name}, tokens: famReplayTok("stored name", "FRTTWFIVEA", "FRTTWFIVEB")}
		})
		r.keyed("T26", "s1-s4-name-"+form.name, "NOT_PLAN_DOCUMENT", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			image := r.issueImage(owner, "FRTTWSIXA"+form.insert+"FRTTWSIXB.png")
			r.exec(`update artifacts set slug = 'plan-md' where id = $1::uuid`, image.Artifact.ID)
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/artifacts/" + image.Artifact.ID + "/plan-reviews", credential: "agent",
				body: famReplayMust(r.t, map[string]any{"version": 1, "actor": famReplayActor("fam-replay-reviewer-session")})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{image.Artifact.Name}, tokens: famReplayTok("stored name", "FRTTWSIXA", "FRTTWSIXB")}
		})
	}
}

func (r *famReplayRig) lastBlock(artifactID string) string {
	r.t.Helper()
	raw := r.seed(http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, http.StatusOK)
	var read struct {
		Blocks []struct {
			ID string `json:"id"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &read); err == nil && len(read.Blocks) > 0 {
		return read.Blocks[len(read.Blocks)-1].ID
	}
	var list []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
		r.t.Fatalf("no block in the document's block read (sha256=%s)", sha256HexString(string(raw)))
	}
	return list[len(list)-1].ID
}

func famReplaySeedT27(r *famReplayRig) {
	for _, form := range famReplaySForms() {
		r.keyed("T27", "s2-name-"+form.name, "TARGET_NOT_FOUND", func() (famReplayExchange, famReplayOpts) {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			doc := r.document(owner, "FRTTWSEVENA"+form.insert+"FRTTWSEVENB.md", "# T27\n\nA paragraph that holds no decision.\n")
			block := r.lastBlock(doc.Artifact.ID)
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/artifacts/" + doc.Artifact.ID + "/blocks/" + block + "/keep", credential: "person",
				body: famReplayMust(r.t, map[string]any{"text_sha256": strings.Repeat("0", 64)})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{doc.Artifact.Name}, tokens: famReplayTok("stored name", "FRTTWSEVENA", "FRTTWSEVENB")}
		})
	}
}

// famReplaySeedT29 stores ISSUE_CLAIMED with a clean holder id and a live native-listener title
// holding a lone CR, the shape the native capture admitted: a lone-CR holder id is refused by the
// native registration (503), so the stored id slot is clean and its replay keeps every byte.
func famReplaySeedT29(r *famReplayRig) {
	r.keyed("T29", "s1-live-title-lone-cr", "ISSUE_CLAIMED", func() (famReplayExchange, famReplayOpts) {
		holder := "fam-replay-t29-holder-" + strings.ToLower(uuid.NewString()[:6])
		regBody := famReplayMust(r.t, map[string]any{
			"session_id":   holder,
			"dir":          "/work/fam-replay-claim",
			"title":        "FRTTWNINEA\rFRTTWNINEB",
			"topics":       []string{"notifications.team.famreplay"},
			"capabilities": []string{"aside"},
			"delivery":     map[string]any{"consumer": true, "epoch": "ep-" + holder},
		})
		reg := doHTTPRequest(r.t, r.stack.DirectHTTP, http.MethodPost, r.stack.Listener.url("/v1/interests/subscribe"), "",
			http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer " + idRefListenerAPIToken}}, string(regBody))
		if reg.status != http.StatusOK {
			r.t.Fatalf("register T29 holder: status=%d", reg.status)
		}
		key := r.newIssue(nil)
		r.seedAgent(http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{"actor": famReplayActor(holder)}, http.StatusOK)
		return famReplayExchange{method: http.MethodPost, path: "/api/v1/issues/" + key + "/claim", credential: "person",
			body: famReplayMust(r.t, map[string]any{"actor": famReplayActor("fam-replay-claimant-session")})}, famReplayOpts{}
	})
}

func famReplaySeedT31(r *famReplayRig) {
	for _, form := range famReplayCRForms() {
		r.keyed("T31", "r1-path-session-"+form.name, "INVALID_SESSION_ID", func() (famReplayExchange, famReplayOpts) {
			left, right := form.word("FRTTHONEA"), form.word("FRTTHONEB")
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/agents/" + url.PathEscape(left+form.insert+right) + "/artifacts", credential: "person",
				body: famReplayMust(r.t, map[string]any{"name": "fam-replay.md", "content": "# T31\n"})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{left + form.insert + right}, tokens: famReplayTok("path:session_id", left, right)}
		})
	}
}

func (r *famReplayRig) edits(key, slug string) famReplayExchange {
	return famReplayExchange{method: http.MethodPost, path: "/api/v1/issues/" + key + "/artifacts/" + slug + "/edits", credential: "person",
		body: famReplayMust(r.t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}, "actor": famReplayActor("fam-replay-editor-session")})}
}

func famReplaySeedSlugReferences(r *famReplayRig) {
	for _, form := range famReplayQForms() {
		r.keyed("T33", "r1-path-slug-"+form.name, "ARTIFACT_NOT_FOUND", func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(nil)
			left, right := form.word("FRTTHTHREEA"), form.word("FRTTHTHREEB")
			return r.edits(key, url.PathEscape(left+form.insert+right)), famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{left + form.insert + right}, tokens: famReplayTok("path:slug", left, right)}
		})
		r.keyed("T34", "r1-s5-name-"+form.name, "ARTIFACT_REFERENCE_AMBIGUOUS", func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(nil)
			owner := "/api/v1/issues/" + key
			left, right := form.word("FRTTHFOURA"), form.word("FRTTHFOURB")
			name := left + form.insert + right + ".md"
			first := r.document(owner, "fam-replay-t34-a.md", "# A\n\nbefore\n")
			second := r.document(owner, "fam-replay-t34-b.md", "# B\n\nbefore\n")
			r.exec(`update artifacts set name = $1 where id in ($2::uuid, $3::uuid)`, name, first.Artifact.ID, second.Artifact.ID)
			return r.edits(key, url.PathEscape(name)), famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{name}, tokens: famReplayTok("path:slug", left, right)}
		})
		r.keyed("T39", "r1-path-slug-"+form.name, "ARTIFACT_NOT_FOUND", func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(nil)
			left, right := form.word("FRTTHNINEA"), form.word("FRTTHNINEB")
			return famReplayExchange{method: http.MethodPost, path: "/api/v1/issues/" + key + "/artifacts/" + url.PathEscape(left+form.insert+right) + "/premortem-convert", credential: "person",
				body: famReplayMust(r.t, map[string]any{"prevented_by": []any{}, "actor": famReplayActor("fam-replay-converter-session")})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{left + form.insert + right}, tokens: famReplayTok("path:slug", left, right)}
		})
	}
	for _, form := range famReplaySForms() {
		r.keyed("T33", "s3-label-"+form.name, "ARTIFACT_NOT_FOUND", func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(nil)
			doc := r.document("/api/v1/issues/"+key, "FRTTHTHREESA"+form.insert+"FRTTHTHREESB.md", "# T33\n")
			return r.edits(key, "fam-replay-missing-doc"), famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{doc.Artifact.Name}, tokens: famReplayTok("label name", "FRTTHTHREESA", "FRTTHTHREESB")}
		})
	}
}

type famReplayT35Row struct {
	variant, name, summary, seeded string
	loneCR                         bool
}

func famReplayT35Rows() []famReplayT35Row {
	return []famReplayT35Row{
		{"name-lone-cr", "FRTTHFIVEA\rFRTTHFIVEB.md", "Approve it.", "", true},
		{"summary-lone-cr", "fam-replay-t35.md", "Approve it.", "Approve\rit.", true},
		{"ordinary", "fam-replay-t35.md", "Approve it.", "", false},
		{"name-crlf", "FRTTHFIVEA\r\nFRTTHFIVEB.md", "Approve it.", "", false},
		{"name-backslash-r", `FRTTHFIVEA\rFRTTHFIVEB.md`, "Approve it.", "", false},
		{"name-lone-cr-summary-crlf", "FRTTHFIVEA\rFRTTHFIVEB.md", "Approve it.", "Approve\r\nit.", true},
		{"name-lone-cr-summary-backslash-r", "FRTTHFIVEA\rFRTTHFIVEB.md", `Approve \r it.`, "", true},
	}
}

// H refuses lone-CR upload names, so its legacy fixture is renamed after creation.
// Renewal locates the summary from the approval's document names, which must keep that name too.
func (r *famReplayRig) famReplayT35Open(row famReplayT35Row, seedLegacyInDB bool) (famReplayExchange, string, string) {
	r.t.Helper()
	owner := "/api/v1/issues/" + r.newIssue(nil)
	uploadName := row.name
	if seedLegacyInDB && famReplayHoldsRawLoneCR(row.name) {
		uploadName = "fam-replay-t35-legacy.md"
	}
	doc := r.document(owner, uploadName, "# T35\n\nApprove this.\n")
	opened := famReplayDecode[struct {
		Ask struct {
			ID       string `json:"id"`
			Question string `json:"question"`
		} `json:"ask"`
	}](r.t, r.seedAgent(http.MethodPost, "/api/v1/artifacts/"+doc.Artifact.ID+"/approval-requests",
		map[string]any{"summary": row.summary, "actor": famReplayActor("fam-replay-requester-session")}, http.StatusCreated))
	question := opened.Ask.Question
	changed := false
	if uploadName != row.name {
		r.exec(`update artifacts set name = $2 where id = $1::uuid`, doc.Artifact.ID, row.name)
		r.exec(`update asks set approval = jsonb_set(
				case when approval ? 'name' then jsonb_set(approval, '{name}', to_jsonb($2::text)) else approval end,
				'{documents,0,name}', to_jsonb($2::text))
			where id = $1::uuid`, opened.Ask.ID, row.name)
		question = strings.ReplaceAll(question, uploadName, row.name)
		changed = true
	}
	if row.seeded != "" {
		question = strings.TrimSuffix(question, row.summary) + row.seeded
		changed = true
	}
	if changed {
		r.exec(`update asks set question = $2 where id = $1::uuid`, opened.Ask.ID, question)
	}
	return famReplayExchange{method: http.MethodPost, path: "/api/v1/artifacts/" + doc.Artifact.ID + "/approval-requests", credential: "agent",
		body: famReplayMust(r.t, map[string]any{"summary": "A different summary.", "actor": famReplayActor("fam-replay-requester-session")})}, opened.Ask.ID, question
}

func famReplaySeedT35(r *famReplayRig) {
	for _, row := range famReplayT35Rows() {
		r.keyed("T35", "s1-question-"+row.variant, "APPROVAL_WAITS_ON_HUMAN", func() (famReplayExchange, famReplayOpts) {
			ex, _, question := r.famReplayT35Open(row, false)
			return ex, famReplayOpts{slotLoneCR: row.loneCR, question: true, slotValues: []string{question}, tokens: famReplayTok("question", "FRTTHFIVEA", "FRTTHFIVEB")}
		})
	}
}

func famReplaySeedMarks(r *famReplayRig) {
	for _, form := range famReplaySForms() {
		r.keyed("T40", "r2-session-"+form.name, "INVALID_JSON", func() (famReplayExchange, famReplayOpts) {
			return famReplayExchange{method: http.MethodPatch, path: "/api/v2/me/marks", credential: "person",
				body: famReplayMust(r.t, map[string]any{"items": []map[string]any{{"kind": "agent", "id": "FRTFORTYA" + form.insert + "FRTFORTYB", "pinned": "yes"}}})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{"FRTFORTYA" + form.insert + "FRTFORTYB"}, tokens: famReplayTok("items[].id", "FRTFORTYA", "FRTFORTYB")}
		})
		r.keyed("T41", "r2-session-"+form.name, "INVALID_QUERY", func() (famReplayExchange, famReplayOpts) {
			item := map[string]any{"kind": "agent", "id": "FRTFONEA" + form.insert + "FRTFONEB", "pinned": true}
			return famReplayExchange{method: http.MethodPatch, path: "/api/v2/me/marks", credential: "person",
				body: famReplayMust(r.t, map[string]any{"items": []map[string]any{item, item}})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{item["id"].(string)}, tokens: famReplayTok("items[].id", "FRTFONEA", "FRTFONEB")}
		})
	}
	for _, form := range famReplayQForms() {
		r.keyed("T44", "r1-path-session-"+form.name, "INVALID_STATE", func() (famReplayExchange, famReplayOpts) {
			left, right := form.word("FRTFFOURA"), form.word("FRTFFOURB")
			return famReplayExchange{method: http.MethodPatch, path: "/api/v2/me/marks/agent/" + url.PathEscape(left+form.insert+right), credential: "person",
				body: famReplayMust(r.t, map[string]any{"pinned": true})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{left + form.insert + right}, tokens: famReplayTok("path:id", left, right)}
		})
		r.keyed("T44", "r1-item-session-"+form.name, "INVALID_STATE", func() (famReplayExchange, famReplayOpts) {
			return famReplayExchange{method: http.MethodPatch, path: "/api/v2/me/marks", credential: "person",
				body: famReplayMust(r.t, map[string]any{"items": []map[string]any{{"kind": "agent", "id": "FRTFFOURIA" + form.insert + "FRTFFOURIB", "pinned": true}}})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{"FRTFFOURIA" + form.insert + "FRTFFOURIB"}, tokens: famReplayTok("items[].id", "FRTFFOURIA", "FRTFFOURIB")}
		})
	}
}

func famReplaySeedDaemonWrites(r *famReplayRig) {
	for _, form := range famReplayCRForms() {
		r.keyed("T45", "r1-session-"+form.name, contracts.StepInputCode, func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(nil)
			daemon := famReplayActor("legion-daemon:" + strings.Split(key, "-")[0])
			return famReplayExchange{method: http.MethodPut, path: "/api/v2/issues/" + key + "/steps/" + uuid.NewString(), credential: "agent",
				body: famReplayMust(r.t, map[string]any{
					"actor": daemon, "task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation", "generation": 1,
					"agent": "legion-replay-implementer", "started_at": time.Now().UTC().Format(time.RFC3339), "session": "FRTFFIVEA" + form.insert + "FRTFFIVEB",
				})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{"FRTFFIVEA" + form.insert + "FRTFFIVEB"}, tokens: famReplayTok("session", "FRTFFIVEA", "FRTFFIVEB")}
		})
	}
	for _, form := range famReplaySForms() {
		r.keyed("T46", "r1-role-"+form.name, "INVALID_ROLE_HOLDER", func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(nil)
			daemon := famReplayActor("legion-daemon:" + strings.Split(key, "-")[0])
			value := "imple" + form.insert + "menter"
			return famReplayExchange{method: http.MethodPut, path: "/api/v2/issues/" + key + "/role-holder-set", credential: "agent",
				body: famReplayMust(r.t, map[string]any{"holders": []map[string]string{{"role": value, "session": "fam-replay-holder-session"}}, "actor": daemon})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{value}}
		})
		r.keyed("T46", "r1-claim-"+form.name, "INVALID_ROLE_HOLDER", func() (famReplayExchange, famReplayOpts) {
			key := r.newIssue(nil)
			daemon := famReplayActor("legion-daemon:" + strings.Split(key, "-")[0])
			return famReplayExchange{method: http.MethodPut, path: "/api/v2/issues/" + key + "/role-holder-session-set", credential: "agent",
				body: famReplayMust(r.t, map[string]any{"holders": []map[string]any{{"role": "implementer", "session": "fam-replay-holder-session", "claim": "FRTFSIXA" + form.insert + "FRTFSIXB"}}, "actor": daemon})}, famReplayOpts{slotLoneCR: form.loneCR(), slotValues: []string{"FRTFSIXA" + form.insert + "FRTFSIXB"}, tokens: famReplayTok("claim", "FRTFSIXA", "FRTFSIXB")}
		})
	}
}

// famReplaySeedT49 writes a legacy interest record straight into W's envoy_interests bucket, as an
// earlier listener could have kept it, so the native admission rule cannot drop the lone-CR topic
// before the keyed removal stores NOT_REMOVABLE.
func famReplaySeedT49(r *famReplayRig) {
	var (
		ready  bool
		key    string
		docID  string
		sessID = "fam-replay-notrem-legacy"
	)
	ensure := func() {
		if ready {
			return
		}
		js := r.stack.Probes.NATSJetStream
		key = r.newIssue(nil)
		// An issue's own primary artifact answers ARTIFACT_LINKED before the subscriber removal is
		// judged, so the artifact route targets a project document, as the native capture did.
		docID = r.document("/api/v1/projects/"+r.newProject(), "fam-replay-notrem-doc.md", "# Doc\n\nBody text.\n").Artifact.ID
		kv, err := js.KeyValue("envoy_interests")
		if err != nil {
			r.t.Fatalf("open envoy_interests bucket: %v", err)
		}
		raw := famReplayMust(r.t, map[string]any{
			"session_id": sessID,
			"machine_id": "fam-replay-legacy-machine",
			"dir":        "/work/fam-replay-legacy",
			"topics":     []string{"notifications.dispatch.>.FRTFNINEA\rFRTFNINEB"},
			"updated_at": time.Now().UnixMilli(),
		})
		if _, err := kv.Put(sessID, raw); err != nil {
			r.t.Fatalf("put legacy interest: %v", err)
		}
		ready = true
	}
	for _, route := range []struct {
		name string
		path func() string
	}{
		{"v2-issue", func() string { return "/api/v2/issues/" + key + "/subscribers/" + sessID }},
		{"v2-artifact", func() string { return "/api/v2/artifacts/" + docID + "/subscribers/" + sessID }},
	} {
		for _, prefer := range []struct{ name, value string }{{"nopref", ""}, {"pref", famReplayPreferRecipient}} {
			r.keyed("T49", route.name+"-"+prefer.name, "NOT_REMOVABLE", func() (famReplayExchange, famReplayOpts) {
				ensure()
				return famReplayExchange{method: http.MethodDelete, path: route.path(), credential: "cookie", prefer: prefer.value},
					famReplayOpts{slotLoneCR: true, slotValues: []string{"notifications.dispatch.>.FRTFNINEA\rFRTFNINEB"}, tokens: famReplayTok("topic", "FRTFNINEA", "FRTFNINEB")}
			})
		}
	}
}

func famReplaySeedSpecForm(r *famReplayRig) {
	var rootReady bool
	ensureRoot := func() {
		if rootReady {
			return
		}
		r.stack.ensureSeedProject(r.t, famReplaySpecProject)
		root := famReplayDecode[famReplayCreated](r.t, r.seed(http.MethodPost, "/api/v1/issues", map[string]any{"project": famReplaySpecProject, "title": "The root of the written account", "spec": "# The Spec\n\nThe design of the written account.\n", "force": true}, http.StatusCreated))
		if root.Key != famReplaySpecRoot {
			r.t.Fatalf("first %s issue is %s, want %s, the root DISPATCH_SPEC_ROOTS names", famReplaySpecProject, root.Key, famReplaySpecRoot)
		}
		rootReady = true
	}
	child := func(title, spec string) famReplayCreated {
		ensureRoot()
		return famReplayDecode[famReplayCreated](r.t, r.seed(http.MethodPost, "/api/v1/issues", map[string]any{"project": famReplaySpecProject, "parent": famReplaySpecRoot, "title": title + " " + uuid.NewString()[:6], "spec": spec, "force": true}, http.StatusCreated))
	}
	brokenCheck := func(id string) string {
		return fmt.Sprintf(":::check{#%s run=%q}\nDispatch keeps each record.\n:::\n", id, "Run the merge test against a fixture server that holds two approved specs of the same issue and three open requests.")
	}
	request := func(artifactID string) famReplayExchange {
		return famReplayExchange{method: http.MethodPost, path: "/api/v1/artifacts/" + artifactID + "/approval-requests", credential: "agent",
			body: famReplayMust(r.t, map[string]any{"actor": famReplayActor("fam-replay-requester-session")})}
	}
	verification := func(key, name, content string) string {
		doc := r.document("/api/v1/issues/"+key, "verification.md", content)
		r.seed(http.MethodPatch, "/api/v1/artifacts/"+doc.Artifact.ID, map[string]any{"name": name}, http.StatusOK)
		return doc.Artifact.ID
	}
	for _, form := range famReplaySForms() {
		r.keyed("SPEC_FORM", "verification-name-"+form.name, "SPEC_FORM", func() (famReplayExchange, famReplayOpts) {
			issue := child("Judged Verification", "# Spec\n\nThe judged spec.\n")
			id := verification(issue.Key, "FRSFVA"+form.insert+"FRSFVB.md", brokenCheck("run-merge"))
			return request(id), famReplayOpts{slotLoneCR: form.loneCR(), specForm: true, slotValues: []string{"FRSFVA" + form.insert + "FRSFVB.md"}, tokens: famReplayTok("document", "FRSFVA", "FRSFVB")}
		})
		r.keyed("T37", "s1-more-name-"+form.name, "SPEC_FORM", func() (famReplayExchange, famReplayOpts) {
			issue := child("Many findings", "# Spec\n\nThe judged spec.\n")
			var checks strings.Builder
			for i := range 21 {
				checks.WriteString(brokenCheck(fmt.Sprintf("run-merge-%d", i)))
				checks.WriteString("\n")
			}
			id := verification(issue.Key, "FRTTSEVENA"+form.insert+"FRTTSEVENB.md", checks.String())
			return request(id), famReplayOpts{slotLoneCR: form.loneCR(), specForm: true, slotValues: []string{"FRTTSEVENA" + form.insert + "FRTTSEVENB.md"}, tokens: famReplayTok("refusal.more", "FRTTSEVENA", "FRTTSEVENB")}
		})
	}
	r.keyed("SPEC_FORM", "free-text-entity-lone-cr", "SPEC_FORM", func() (famReplayExchange, famReplayOpts) {
		issue := child("Free text", "# Spec\n\n:::requirement{#store-comment}\nDispatch stores each comment.&#13;Dispatch indexes each comment. Dispatch shows each comment.\n:::\n")
		return request(issue.PrimaryArtifactID), famReplayOpts{specForm: true}
	})
	for _, form := range famReplaySForms() {
		r.keyed("T28", "s1-spec-terms-name-"+form.name, "VERSION_NOT_FOUND", func() (famReplayExchange, famReplayOpts) {
			approved := child("Approved", "# Spec\n\nAn approved spec.\n")
			id := verification(approved.Key, "FRTTEIGHTA"+form.insert+"FRTTEIGHTB.md", "# Verification\n\n:::check{#keeps}\nDispatch keeps each record.\n:::\n")
			r.seed(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
			r.exec(`update artifact_reviews set version = 99 where artifact_id = $1::uuid`, id)
			// The broken review would answer every later judgment under the root, so it is put back.
			defer r.exec(`update artifact_reviews set version = 1 where artifact_id = $1::uuid`, id)
			judged := child("Judged", "# Spec\n\nThe judged spec.\n")
			ex := request(judged.PrimaryArtifactID)
			r.counter++
			key := fmt.Sprintf("fam-replay-t28-%s-%d", form.name, r.counter)
			ans, headers := r.send(ex, key, "")
			c := famReplayCase{Name: "T28/s1-spec-terms-name-" + form.name, Template: "T28", Method: ex.method, Path: ex.path, Body: string(ex.body), Headers: headers,
				Key: key, StoredStatus: ans.status, StoredBody: ans.body, SlotLoneCR: form.loneCR(), SpecForm: true, SlotValues: []string{"FRTTEIGHTA" + form.insert + "FRTTEIGHTB.md"}, Tokens: famReplayTok("document name", "FRTTEIGHTA", "FRTTEIGHTB")}
			if ans.code() != "VERSION_NOT_FOUND" {
				c.SeedErr = fmt.Sprintf("warning build answered %d %s, want stored refusal VERSION_NOT_FOUND", ans.status, ans.code())
			} else {
				c.Login = famKeyedKeyLogin(r.t, r.stack.Pool, key)
				c.RowDigest = famKeyedKeyRowDigest(r.t, r.stack.Pool, c.Login, key)
			}
			r.replay(&c)
			r.record(c)
			return famReplayExchange{}, famReplayOpts{stored: true}
		})
	}
	for _, form := range famReplaySForms() {
		r.keyed("T38", "s1-unread-name-"+form.name, "SPEC_FORM", func() (famReplayExchange, famReplayOpts) {
			approved := child("Unreadable", "# Spec\n\nAn approved spec.\n")
			id := verification(approved.Key, "FRTTEIGHTUA"+form.insert+"FRTTEIGHTUB.md", "# Verification\n\n:::check{#keeps}\nDispatch keeps each record.\n:::\n")
			r.seed(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
			var stored string
			if err := r.stack.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1::uuid and number = 1`, id).Scan(&stored); err != nil {
				r.t.Fatalf("read approved version: %v", err)
			}
			r.exec(`update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, id, strings.Repeat("> ", famReplayPmdocMaxNesting+1)+"deep\n")
			// The unreadable version would answer every later judgment under the root, so it is put back.
			defer r.exec(`update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, id, stored)
			judged := child("Judged unread", "# Spec\n\nThe judged spec.\n")
			judgedID := verification(judged.Key, "verification.md", brokenCheck("run-merge"))
			ex := request(judgedID)
			r.counter++
			key := fmt.Sprintf("fam-replay-t38-%s-%d", form.name, r.counter)
			ans, headers := r.send(ex, key, "")
			c := famReplayCase{Name: "T38/s1-unread-name-" + form.name, Template: "T38", Method: ex.method, Path: ex.path, Body: string(ex.body), Headers: headers,
				Key: key, StoredStatus: ans.status, StoredBody: ans.body, SlotLoneCR: form.loneCR(), SpecForm: true, SlotValues: []string{"FRTTEIGHTUA" + form.insert + "FRTTEIGHTUB.md"}, Tokens: famReplayTok("notes name", "FRTTEIGHTUA", "FRTTEIGHTUB")}
			if ans.code() != "SPEC_FORM" {
				c.SeedErr = fmt.Sprintf("warning build answered %d %s, want stored refusal SPEC_FORM", ans.status, ans.code())
			} else {
				c.Login = famKeyedKeyLogin(r.t, r.stack.Pool, key)
				c.RowDigest = famKeyedKeyRowDigest(r.t, r.stack.Pool, c.Login, key)
			}
			r.replay(&c)
			r.record(c)
			return famReplayExchange{}, famReplayOpts{stored: true}
		})
	}
}
