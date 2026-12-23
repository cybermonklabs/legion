//go:build e2e

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	r4NativeLoneCRWords     = "a value that holds a lone carriage return"
	r4NativeLoneCRPathWords = "a path that holds a lone carriage return"
	r4NativePreferRecip     = `return=representation; include="dispatch-recipients"`
)

type r4Case struct {
	Name  string
	PRow  string
	DRows []string
	Run   func(t *testing.T, h *identifierRefusalsHarness)
}

var (
	r4NativeCasesMu    sync.Mutex
	r4NativeCasesByKey = map[string]r4Case{}
	r4NativeCaseOrder  []string

	r4NativeWMu    sync.Mutex
	r4NativeWStack *identifierRoleStack
)

func registerR4Case(c r4Case) {
	name := strings.TrimPrefix(strings.TrimSpace(c.Name), "r4/")
	if name == "" || c.Run == nil {
		panic("registerR4Case requires non-empty Name and non-nil Run")
	}
	c.Name = name
	c.DRows = slices.Clone(c.DRows)

	r4NativeCasesMu.Lock()
	defer r4NativeCasesMu.Unlock()
	if _, dup := r4NativeCasesByKey[name]; dup {
		panic("duplicate r4Case name: " + name)
	}
	r4NativeCasesByKey[name] = c
	r4NativeCaseOrder = append(r4NativeCaseOrder, name)
}

// r4RegisteredCases is every registered R4 case, sorted by name.
func r4RegisteredCases() []r4Case {
	r4NativeCasesMu.Lock()
	defer r4NativeCasesMu.Unlock()
	cases := make([]r4Case, 0, len(r4NativeCasesByKey))
	for _, name := range r4NativeCaseOrder {
		cases = append(cases, r4NativeCasesByKey[name])
	}
	slices.SortFunc(cases, func(a, b r4Case) int { return strings.Compare(a.Name, b.Name) })
	return cases
}

// identifierMainControlFamily is the family that sends every registered entry's forms to B alone
// in a whole-schema window. Its entries are split by ID into parts, each a family of its own that
// runs in a shard of its own (identifierShardRules), since one process cannot run them all inside a
// build Job's run time; an entry no part's pattern matches stays with this family.
const identifierMainControlFamily = "main-control"

var identifierMainControlParts = []struct {
	name    string
	entries *regexp.Regexp
}{
	{"main-control-r01-post-v1", regexp.MustCompile(`^r01-post-api-v1-`)},
	{"main-control-r01-delete-put", regexp.MustCompile(`^r01-(delete|put)-`)},
	{"main-control-r02-delete", regexp.MustCompile(`^r02-delete-`)},
	{"main-control-r02-get-head", regexp.MustCompile(`^r02-(get|head)-`)},
	{"main-control-r02-patch", regexp.MustCompile(`^r02-patch-`)},
	{"main-control-r02-post-v1", regexp.MustCompile(`^r02-post-api-v1-`)},
	{"main-control-r02-post-put-v2", regexp.MustCompile(`^r02-(post|put)-api-v2-`)},
	{"main-control-r02-put-v1", regexp.MustCompile(`^r02-put-api-v1-`)},
	{"main-control-r03-on", regexp.MustCompile(`^r(0[3-9]|[1-9][0-9])-`)},
}

// identifierMainControlPartOf is the main-control family that runs entry id: the first part whose
// pattern matches it, else identifierMainControlFamily.
func identifierMainControlPartOf(id string) string {
	for _, part := range identifierMainControlParts {
		if part.entries.MatchString(id) {
			return part.name
		}
	}
	return identifierMainControlFamily
}

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "r4",
		Modes:       []string{idRefModeComplete, idRefModeProduction, idRefModeRehearsal},
		Implemented: true,
		Run:         r4NativeRunR4Family,
	})
	names := []string{identifierMainControlFamily}
	for _, part := range identifierMainControlParts {
		names = append(names, part.name)
	}
	for _, name := range names {
		registerIdentifierFamily(identifierFamilyHook{
			Name:        name,
			Modes:       []string{idRefModeComplete},
			Implemented: true,
			Run: func(t *testing.T, h *identifierRefusalsHarness) {
				r4NativeRunMainControlFamily(t, h, name)
			},
		})
	}
}

func r4NativeRunR4Family(t *testing.T, h *identifierRefusalsHarness) {
	t.Cleanup(func() {
		r4NativeWMu.Lock()
		w := r4NativeWStack
		r4NativeWStack = nil
		r4NativeWMu.Unlock()
		if w != nil {
			w.stop(t)
		}
	})

	cases := r4RegisteredCases()

	t.Run("coverage", func(t *testing.T) {
		refs := make([]r4CaseRef, 0, len(cases))
		for _, tc := range cases {
			refs = append(refs, r4CaseRef{Name: tc.Name, PRow: tc.PRow, DRows: tc.DRows})
		}
		for _, problem := range r4NativeCheckCoverage(refs) {
			t.Error(problem)
		}
	})

	for _, tc := range cases {
		if !h.Inputs.holds(identifierShardUnit{Kind: identifierUnitR4, Name: tc.Name}) {
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			identifierMemCase(t)
			start := time.Now()
			tc.Run(t, h)
			r4NativeCompareHelperAnswers(t, h)
			h.Coverage.recordR4Case(tc.Name)
			t.Logf("r4/%s p_row=%s d_rows=%s elapsed=%s",
				tc.Name, tc.PRow, strings.Join(tc.DRows, ","), time.Since(start).Round(time.Millisecond))
		})
	}
}

// r4MainControlMayChange is the set of tables a main-control form's request may change on B
// (identifierMayChange). B refuses no form for a lone CR, so a form B refuses was refused before
// this release, and its 4xx is stored where the existing rule stores it: a compat form's
// keyStoresAnswer, and for any other form a keyed route (inventory keyed; the keyed layer stores a
// 4xx as it stores a 2xx, api/request_keys.go:77-79 at B, :78-80 at H).
func r4MainControlMayChange(req identifierBuiltRequest, entry identifierInventoryEntry, spec identifierFormSpec, ans httpAnswer) []string {
	storesRefusal := entry.Keyed
	if spec.Class == formClassCompat {
		storesRefusal = spec.Compat.KeyStoresAnswer
	}
	return identifierMayChange(req, ans, storesRefusal)
}

// r4CredentialIdentities is each identity a credential carries into what the server writes: the
// person's login, and the session a broker or shared agent token acts as.
func r4CredentialIdentities(kind identifierCredentialKind) []string {
	switch kind {
	case credPersonCookie, credPersonalPerson, credPersonalRead, credPersonalSettings:
		return []string{idRefPersonEmail}
	case credBrokerPerson:
		return []string{idRefPersonEmail, idRefBrokerSession}
	case credSharedAgent:
		return []string{idRefSharedAgentSess}
	}
	return nil
}

// r4CredentialSession is the session a credential proves itself, which B's act records where a
// request names none (model.Credential.Session, read by actingPerson, api/server.go:3007 at B
// ccd91893): a broker token's and the shared agent token's; a personal token or a cookie proves
// none.
func r4CredentialSession(kind identifierCredentialKind) string {
	switch kind {
	case credBrokerPerson:
		return idRefBrokerSession
	case credSharedAgent:
		return idRefSharedAgentSess
	}
	return ""
}

func r4NativeRunMainControlFamily(t *testing.T, h *identifierRefusalsHarness, family string) {
	base := h.ensureBaseStack(t)

	idRefRegistryMu.Lock()
	builders := make(map[string]registeredEntryBuilder, len(idRefEntryBuilders))
	for id, b := range idRefEntryBuilders {
		builders[id] = b
	}
	githubEntries := maps.Clone(idRefGitHubEntries)
	idRefRegistryMu.Unlock()

	ids := make([]string, 0, len(builders))
	for id := range builders {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	for _, id := range ids {
		reg := builders[id]
		entry, ok := h.ByID[id]
		if !ok || identifierMainControlPartOf(id) != family {
			continue
		}
		t.Run(id, func(t *testing.T) {
			// B is served as refusal-build serves it: an App entry stack for a route that reads the
			// repository through the GitHub App (base serves none and answers 409 SOURCE_ACCESS), and
			// the hook stack for a test hook whose answer needs the in-memory agent relay (base is
			// NATS-backed and answers 503 STREAM_UNAVAILABLE).
			stack := base
			switch {
			case githubEntries[id]:
				stack = h.startGitHubEntryStack(t, id, h.Inputs.Base, entry.TestHook)
			case entry.TestHook:
				stack = h.ensureHookStack(t, "B")
			}
			for _, form := range reg.Forms {
				spec, err := classifyIdentifierForm(entry, h.ByID, form)
				if err != nil {
					t.Fatalf("classify form %s/%s: %v", id, form, err)
				}
				t.Run(form, func(t *testing.T) {
					caseStart := time.Now()
					env := &identifierCaseEnv{
						Stack:   stack,
						Project: idRefProjectKey,
						Form:    form,
						Seq:     h.caseCounter.Add(1),
					}
					req := reg.Builder(t, env, entry, form)
					if req.UserAgent == "" {
						req.UserAgent = h.nextUserAgent("b-ctrl-" + id + "-" + form)
					}
					// Every table is snapshotted around B's request, which has no other side here: each
					// changed row is judged on its own for its table and for being the request's own
					// (identifierOwnRowProblems); refusal-build compares its values with W's, so the
					// window leaves a token table of that comparison to it but for a token's use.
					stack.openWindow(t, "B before "+id+"/"+form)
					var before identifierEffectSnapshot
					if spec.Class == formClassCompat {
						before = captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, req.ExtraTables)
					}
					window := beginR4Window(t, stack.Pool, "B main-control "+id+"/"+form)
					window.caseTables = identifierDeclaredTables(req)
					ans, _, logLines := stack.sendBuilt(t, req)
					delta := window.end(t)
					for _, problem := range identifierOwnRowProblems(req, ans, delta, r4MainControlMayChange(req, entry, spec, ans)) {
						t.Errorf("B main-control %s/%s: %s", id, form, problem)
					}
					logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
					if err != nil {
						t.Fatalf("parse B main-control logs: %v", err)
					}

					switch spec.Class {
					case formClassControl, formClassAnsweredBy:
						if spec.Base != nil {
							if problem := identifierBaseAnswerProblem(spec, strings.EqualFold(req.Method, http.MethodHead), ans.status, ans.body); problem != "" {
								t.Fatalf("B main-control %s %s (%s, class=%s): %s (body_sha256=%s)",
									req.Method, req.Path, form, spec.Class, problem, sha256HexString(string(ans.body))[:12])
							}
						} else if ans.status != spec.WarningStatus {
							t.Fatalf("B main-control %s %s (%s, class=%s): status=%d, want %d (body_sha256=%s)",
								req.Method, req.Path, form, spec.Class, ans.status, spec.WarningStatus, sha256HexString(string(ans.body))[:12])
						}
						assertWarningLogCount(t, "B", id, form, logs, req)
					case formClassCompat:
						if ans.status != spec.Compat.Status {
							t.Fatalf("B main-control %s %s (%s, compat): status=%d, want %d (body_sha256=%s)",
								req.Method, req.Path, form, ans.status, spec.Compat.Status, sha256HexString(string(ans.body))[:12])
						}
						if strings.EqualFold(req.Method, http.MethodHead) {
							if len(ans.body) != 0 {
								t.Fatalf("B main-control %s (%s, compat): HEAD response carried %d body bytes, want 0", id, form, len(ans.body))
							}
						} else if spec.Compat.Code != "" {
							rb, err := parseRefusalBody(ans.body)
							if err != nil {
								t.Fatalf("B main-control %s (%s): compat refusal body invalid: %v", id, form, err)
							}
							if rb.Code != spec.Compat.Code {
								t.Fatalf("B main-control %s (%s): compat code=%q, want %q", id, form, rb.Code, spec.Compat.Code)
							}
						}
						after := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, req.ExtraTables)
						assertCompatEffectSnapshot(t, "B "+id+"/"+form, before, after, *spec.Compat, req.IdempotencyKey)
					case formClassOrdinary:
						if ans.status != spec.WarningStatus {
							t.Fatalf("B main-control %s %s (%s): status=%d, want %d (body_sha256=%s)",
								req.Method, req.Path, form, ans.status, spec.WarningStatus, sha256HexString(string(ans.body))[:12])
						}
						if len(logs.Warnings) != 0 {
							t.Errorf("B main-control %s (%s): ordinary form must emit 0 identifier warnings, got %d", id, form, len(logs.Warnings))
						}
					case formClassLineEndings:
						if len(logs.Warnings) != 0 {
							t.Errorf("B main-control %s (%s): %s form must emit 0 identifier warnings, got %d", id, form, form, len(logs.Warnings))
						}
					}
					t.Logf("case %s/%s/%s finished in %s (class=%s status=%d warnings=%d)",
						family, id, form, time.Since(caseStart).Round(time.Millisecond), spec.Class, ans.status, len(logs.Warnings))
				})
			}
		})
	}
}

// r4NativeEnsureWarningStack returns a shared isolated W stack for read/native observations
// inside r4 without touching h.WarningDB, which stays dedicated to W->H upgrade seeding. Complete
// and production mode have one: production mode's W is the historical warning seed build,
// compared with P. The rehearsal runs no W, so it answers nil there.
func r4NativeEnsureWarningStack(t *testing.T, h *identifierRefusalsHarness) *identifierRoleStack {
	t.Helper()
	if !identifierRunsWarning(h) {
		return nil
	}
	r4NativeWMu.Lock()
	defer r4NativeWMu.Unlock()
	if r4NativeWStack != nil && !r4NativeWStack.stopped {
		return r4NativeWStack
	}
	r4NativeWStack = startIdentifierRoleStack(h.ownerT(t), "W-r4", h.Inputs.Warning, h.Rig, "")
	return r4NativeWStack
}

func r4NativeLoneCRLineFeeds(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := range len(s) {
		if s[i] == '\r' && (i+1 >= len(s) || s[i+1] != '\n') {
			b.WriteByte('\n')
			changed = true
			continue
		}
		b.WriteByte(s[i])
	}
	if !changed {
		return s
	}
	return b.String()
}

func r4NativeHoldsLoneCR(s string) bool {
	for i := range len(s) {
		if s[i] == '\r' && (i+1 >= len(s) || s[i+1] != '\n') {
			return true
		}
	}
	return false
}

func r4NativeDispatchBearer(t *testing.T, rig *identifierSharedRig) string {
	t.Helper()
	raw, err := os.ReadFile(rig.listenerTokenFile)
	if err != nil {
		t.Fatalf("read listener dispatch identity token: %v", err)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		t.Fatalf("listener dispatch identity token file %s is empty", rig.listenerTokenFile)
	}
	return tok
}

func r4NativeListenerCall(t *testing.T, client *http.Client, method, targetURL, bearer string, body any) httpAnswer {
	t.Helper()
	var payload string
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal listener request %s %s: %v", method, targetURL, err)
		}
		payload = string(raw)
	}
	hdr := http.Header{}
	if bearer != "" {
		hdr.Set("Authorization", "Bearer "+bearer)
	}
	return doHTTPRequest(t, client, method, targetURL, "", hdr, payload)
}

func r4NativeObservedFromAnswer(method string, ans httpAnswer, te []string, win identifierTimeWindow, buildCommit string) identifierObservedAnswer {
	return identifierObservedAnswer{
		Method:           method,
		Status:           ans.status,
		Header:           ans.header,
		TransferEncoding: te,
		Body:             ans.body,
		Window:           win,
		BuildCommit:      buildCommit,
	}
}

// r4HealthzSent is the request a stack's GET /healthz sends, with no credential, kept on the answer
// an R4 case observes of it so that the compatibility list sees the answer's route: WB-39 permits
// B's missing_streams on that route alone.
func r4HealthzSent() *identifierSentRequest {
	return &identifierSentRequest{Method: http.MethodGet, Pattern: "/healthz", Path: "/healthz", Credential: credUnauthenticated}
}

// r4ListenerSubscribeSent is the request a native listener registration sends, body its JSON,
// kept on the answer an R4 case observes of it so that the compatibility list sees the answer's
// route: B's listener names subagent_direct in a stored registration's answer, which W's does not
// (cmd/listener/api.go:4585 at B ccd91893). It carries the listener's API token, no credential of
// Dispatch's.
func r4ListenerSubscribeSent(body map[string]any) *identifierSentRequest {
	raw, err := json.Marshal(body)
	if err != nil {
		panic(fmt.Sprintf("encode a registration body: %v", err))
	}
	return &identifierSentRequest{Method: http.MethodPost, Pattern: "/v1/interests/subscribe", Path: "/v1/interests/subscribe", ContentType: "application/json", Body: raw}
}

// r4NativeRegistrationBody is the body r4NativeRegisterSession sends for sid, with overrides.
func r4NativeRegistrationBody(sid string, overrides map[string]any) map[string]any {
	body := map[string]any{
		"session_id":   sid,
		"dir":          "/work/r4-" + sid,
		"title":        "clean session " + sid,
		"host":         "r4-host-clean",
		"topics":       []string{"notifications.team.r4"},
		"capabilities": []string{"aside", "btw"},
		"delivery":     map[string]any{"consumer": true, "epoch": "ep-" + sid},
	}
	maps.Copy(body, overrides)
	return body
}

// TestIdentifierR4HealthzAnswersShowWB39TheirRoute holds an R4 observation's /healthz answer to
// WB-39 through the request r4HealthzSent keeps on it: B's missing_streams [], absent on W, passes
// W-to-B. Without the request the list sees no route and the member fails, as the R4 /healthz
// answers of census 22's r02-put-1, r01-post-3 and r02-head shards did; a named missing stream
// fails with the request too.
func TestIdentifierR4HealthzAnswersShowWB39TheirRoute(t *testing.T) {
	t.Parallel()
	const wBody = `{"ok":true,"db":true,"nats":true,"commit":null}` + "\n"
	withStreams := func(streams string) string {
		return strings.Replace(wBody, `"nats":true,`, `"nats":true,"missing_streams":`+streams+`,`, 1)
	}
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	win := identifierTimeWindow{Start: start, End: start.Add(time.Second)}
	sent := r4HealthzSent()
	compare := func(bBody string, sent *identifierSentRequest) identifierComparisonResult {
		observe := func(role, body string) r4Observation {
			return r4Observation{Role: role, Window: win, Tables: map[string][]r4TableRow{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
				Answers: map[string]identifierObservedAnswer{"short-lf|healthz": {
					Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte(body), Window: win, Sent: sent,
				}}}
		}
		cfg := r4ComparisonConfig{Mode: compareWToB, WToB: &identifierWToBObservationCase{CaseID: "TestIdentifierRefusalsLive/r4/cause/architecture_import/short"}}
		return compareR4ObservationsUnrecorded(observe("W", wBody), observe("B", bBody), cfg)
	}
	if res := compare(withStreams("[]"), sent); !res.Equal {
		t.Fatalf("B's missing_streams [] on an answer that keeps its GET /healthz must pass: %v", res.Differences)
	}
	failsNaming := func(name, want string, res identifierComparisonResult) {
		t.Helper()
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, want) }) {
			t.Errorf("%s must fail naming %q: %v", name, want, res.Differences)
		}
	}
	failsNaming("an answer that keeps no request", "$.missing_streams unexpected member on right", compare(withStreams("[]"), nil))
	failsNaming("a named missing stream", `B's missing_streams is ["ENVOY_NOTIFICATIONS"]`, compare(withStreams(`["ENVOY_NOTIFICATIONS"]`), sent))
}

// TestIdentifierR4RegistrationAnswersKeepTheirRequest holds a native listener registration's
// observed answer to the request it answered (r4ListenerSubscribeSent), by which the compatibility
// list sees its route, as WB-39 sees /healthz's: the request names POST /v1/interests/subscribe and
// carries the body the registration sent, overrides included, and r4PreparedKeepSent adds it to an
// observed answer and keeps the rest of the answer. An answer observed without it keeps no route.
func TestIdentifierR4RegistrationAnswersKeepTheirRequest(t *testing.T) {
	t.Parallel()
	body := r4NativeRegistrationBody("r4-sid", map[string]any{"topics": []string{"notifications.agent.r4-own"}})
	sent := r4ListenerSubscribeSent(body)
	var decoded map[string]any
	if err := json.Unmarshal(sent.Body, &decoded); err != nil || sent.Method != http.MethodPost || sent.Pattern != "/v1/interests/subscribe" ||
		sent.Path != "/v1/interests/subscribe" || decoded["session_id"] != "r4-sid" || fmt.Sprint(decoded["topics"]) != "[notifications.agent.r4-own]" {
		t.Fatalf("the registration's request must name its route and carry its body: %+v %v %v", sent, decoded, err)
	}
	answered := identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Body: []byte(`{"subagent_direct":true}` + "\n")}
	obs := &r4Observation{Answers: map[string]identifierObservedAnswer{"register:own": answered}}
	if obs.Answers["register:own"].Sent != nil {
		t.Fatal("an answer observed with no request must keep none")
	}
	t.Logf("must-fail control: an answer observed with no request keeps no route")
	r4PreparedKeepSent(obs, "register:own", r4ListenerSubscribeSent(r4PreparedRegisterBody("r4p-own", nil)))
	got := obs.Answers["register:own"]
	if got.Sent == nil || got.Sent.Pattern != "/v1/interests/subscribe" || got.Status != answered.Status || string(got.Body) != string(answered.Body) {
		t.Fatalf("the kept request must name the route and leave the answer as observed: %+v", got)
	}
}

// r4NativeListenerCallObserved calls a listener inside an R4 request window on the Dispatch
// database at pool, so the observed answer carries every row the call made Dispatch write.
func r4NativeListenerCallObserved(t *testing.T, pool *pgxpool.Pool, client *http.Client, method, targetURL, bearer string, body any) (httpAnswer, identifierObservedAnswer) {
	t.Helper()
	window := beginR4Window(t, pool, "listener "+method)
	start := time.Now().UTC()
	ans := r4NativeListenerCall(t, client, method, targetURL, bearer, body)
	end := time.Now().UTC()
	observed := r4NativeObservedFromAnswer(method, ans, nil, identifierTimeWindow{Start: start, End: end}, "")
	observed.RequestEffects = window.end(t)
	return ans, observed
}

func r4NativeSendObserved(t *testing.T, s *identifierRoleStack, req identifierBuiltRequest) (httpAnswer, identifierObservedAnswer, []string) {
	t.Helper()
	if req.SettleIdentity {
		s.settleIdentity(t, req.Credential)
	}
	window := beginR4Window(t, s.Pool, s.Role+" "+req.Method)
	ans, te, win, logs, clocks := s.sendBuiltWitnessed(t, req)
	observed := r4NativeObservedFromAnswer(req.Method, ans, te, win, s.Health.Commit)
	observed.Clocks, observed.BuiltCommit = clocks, s.Input.DispatchCommit
	observed.RequestEffects = r4WindowRoute(window.end(t), req.Method, req.Path)
	return ans, observed, logs
}

// TestIdentifierNativeCommentWindowPairsItsListenerCallsThroughTheRoute holds a native comment
// window, ended through r4WindowRoute as r4NativeSendObserved and r4NativePostMentionAndMessage end
// theirs, to the comment route's two goroutines (identifierCommentSendsApart). A resolve-error
// comment's calls, the mention sender's registry read landing among the answer's interests reads at
// another place on each side, compare equal; the same window ended without the route, as endFronts
// leaves it, pairs its calls by index and differs at listener-calls[1]. With the route, interests
// reads out of the answer's order, an extra registry read, a send B did not make and a call of
// neither goroutine still fail.
func TestIdentifierNativeCommentWindowPairsItsListenerCallsThroughTheRoute(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	listener := func(method, path, rawQuery string, query map[string]any) map[string]any {
		uri := path
		if rawQuery != "" {
			uri += "?" + rawQuery
		}
		return identifierProbeCall(method, path, http.StatusOK, &identifierCapturedRequest{
			Host: "127.0.0.1:1", EscapedPath: path, RawQuery: rawQuery, RequestURI: uri, Query: query, Header: map[string]any{},
		})
	}
	interests := func(subject string) map[string]any {
		return listener(http.MethodGet, "/v1/interests/", "subject="+url.QueryEscape(subject), map[string]any{"subject": []any{subject}})
	}
	registry := listener(http.MethodGet, "/v1/registry/r4-p05-re-ordinary", "include=unresponsive,stopped", map[string]any{"include": []any{"unresponsive,stopped"}})
	issue := interests("notifications.dispatch.issue.IDRF-2.comment.created")
	project := interests("notifications.dispatch.issue.IDRF.IDRF-2.comment.created")
	send := listener(http.MethodPost, "/v1/messages/send", "", nil)
	stray := listener(http.MethodGet, "/v1/sessions", "include=unresponsive", map[string]any{"include": []any{"unresponsive"}})
	window := func(win identifierTimeWindow, routed bool, calls ...map[string]any) identifierObservedAnswer {
		delta := &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Window: win,
			Calls:        map[string][]map[string]any{"listener": calls},
			EffectConfig: &identifierEffectConfig{ConcurrentCalls: []identifierConcurrentCalls{identifierStartReadingApart}},
		}
		if routed {
			delta = r4WindowRoute(delta, http.MethodPost, "/api/v1/issues/IDRF-2/comments")
		}
		return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{}, Body: []byte("{}"), Window: win, RequestEffects: delta}
	}
	compare := func(b, h identifierObservedAnswer) identifierComparisonResult {
		return compareIdentifierAnswersUnrecorded(b, h, identifierComparisonConfig{Mode: compareBToH})
	}
	b := window(lWin, true, registry, issue, project, registry)
	if result := compare(b, window(rWin, true, registry, registry, issue, project)); !result.Equal {
		t.Fatalf("the two goroutines' calls in another interleaving did not compare equal through the route: %v", result.Differences)
	}
	unrouted := compare(window(lWin, false, registry, issue, project, registry), window(rWin, false, registry, registry, issue, project))
	if !slices.ContainsFunc(unrouted.Differences, func(d string) bool { return strings.HasPrefix(d, "effect:listener-calls[1].") }) {
		t.Fatalf("a window without the route did not differ at listener-calls[1], so this controls nothing: %v", unrouted.Differences)
	}
	for name, h := range map[string]identifierObservedAnswer{
		"interests-reads-out-of-the-answer's-order": window(rWin, true, registry, registry, project, issue),
		"an-extra-registry-read":                    window(rWin, true, registry, registry, issue, project, registry),
		"a-send-B-did-not-make":                     window(rWin, true, registry, registry, send, issue, project),
		"a-call-of-neither-goroutine":               window(rWin, true, registry, registry, issue, project, stray),
	} {
		if compare(b, h).Equal {
			t.Errorf("%s: compared equal", name)
		}
	}
}

// r4NativeAssertCompareTriple fails the case on each failure of the comparisons of its head
// observation h (r4CompareWithHead): b is B's observation in complete mode and nil in production
// mode, which runs no B and compares W's with h's. The W-to-B or W-to-head comparison asks the
// compatibility list for the case (r4WToBForCase).
func r4NativeAssertCompareTriple(t *testing.T, caseID string, w, b *r4Observation, h r4Observation, wToBCfg, bToHCfg r4ComparisonConfig) {
	t.Helper()
	identifierInventoryLabel(t, caseID)
	wToBCfg = r4WToBForCase(caseID, wToBCfg)
	restore := identifierMarkCompare()
	c := r4CompareWithHead(w, b, h, wToBCfg, bToHCfg)
	restore()
	c.log(t, caseID)
	for _, failure := range c.failures(caseID) {
		t.Error(failure)
	}
}

// r4WToBForCase is wToB whose compatibility list case names case caseID (r4WToBCaseID) where wToB
// names none.
func r4WToBForCase(caseID string, wToB r4ComparisonConfig) r4ComparisonConfig {
	return r4WithWToB(wToB, func(c *identifierWToBObservationCase) {
		c.CaseID = cmp.Or(c.CaseID, r4WToBCaseID(caseID))
	})
}

// r4WToBCaseID is caseID as the compatibility list names an R4 case, under r4/: the prepared
// family names its cases without that prefix.
func r4WToBCaseID(caseID string) string {
	if strings.HasPrefix(caseID, "r4/") {
		return caseID
	}
	return "r4/" + caseID
}

// r4WithWToB is cfg with edit applied to a copy of its compatibility list case
// (r4ComparisonConfig.WToB), a new case where cfg has none, so a configuration copied from cfg
// before keeps the case it had. A W-to-B or W-to-head comparison asks the list only where its
// configuration holds a case.
func r4WithWToB(cfg r4ComparisonConfig, edit func(c *identifierWToBObservationCase)) r4ComparisonConfig {
	var c identifierWToBObservationCase
	if cfg.WToB != nil {
		c = *cfg.WToB
	}
	c.LoneCRValues = slices.Clone(c.LoneCRValues)
	c.Requests = maps.Clone(c.Requests)
	edit(&c)
	cfg.WToB = &c
	return cfg
}

// r4WToBLoneCR is cfg whose list case names each value reqs send in an identifier slot of their
// routes that holds a lone CR (identifierRequestLoneCRValues over the identifier inventory): no
// entry permits the head to differ by such a value in a W-to-head comparison. A value the case
// seeds into storage or the listener, and free text, are no such value.
func r4WToBLoneCR(cfg r4ComparisonConfig, reqs ...identifierBuiltRequest) r4ComparisonConfig {
	inventory := actorRowLoadInventory()
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		for _, req := range reqs {
			for _, value := range identifierRequestLoneCRValues(req, inventory) {
				if !slices.Contains(c.LoneCRValues, value) {
					c.LoneCRValues = append(c.LoneCRValues, value)
				}
			}
		}
	})
}

// r4WToBReplay is cfg whose list case names the request of answer a repeat of a key of origin
// that is answered as replay: the state the case made, which neither answer shows.
func r4WToBReplay(cfg r4ComparisonConfig, answer string, origin, replay identifierWToBReplay) r4ComparisonConfig {
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		req := c.Requests[answer]
		req.KeyOrigin, req.Replay = origin, replay
		c.Requests = r4SetRequest(c.Requests, answer, req)
	})
}

// r4WToBRequest is cfg whose list case gives req as the request of answer, an answer that keeps
// no sent request of its own (a window's), for the registry to read the route and key from.
func r4WToBRequest(cfg r4ComparisonConfig, answer string, req identifierWToBRequest) r4ComparisonConfig {
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		c.Requests = r4SetRequest(c.Requests, answer, req)
	})
}

func r4SetRequest(requests map[string]identifierWToBRequest, answer string, req identifierWToBRequest) map[string]identifierWToBRequest {
	if requests == nil {
		requests = map[string]identifierWToBRequest{}
	}
	requests[answer] = req
	return requests
}

// r4WToHeadConfig is how production mode, which runs no B, compares W's R4 observation with the
// head's: wToB's compatibility list case and rules and bToH's R4 permissions at once, each built for
// W and the head, as complete mode lets W differ from H only as the list and R4 allow
// (compareWToH). An answer's list rules join that answer's R4 permissions, and a path wToB binds
// that bToH leaves unbound keeps wToB's binding. bToH's list case serves where wToB names none, so
// a configuration this already merged keeps its case when merged again.
func r4WToHeadConfig(wToB, bToH r4ComparisonConfig) r4ComparisonConfig {
	cfg := bToH
	cfg.Mode = compareWToH
	cfg.WToB = cmp.Or(wToB.WToB, bToH.WToB)
	cfg.CompatRules = slices.Concat(bToH.CompatRules, wToB.CompatRules)
	cfg.CompatPaths = slices.Concat(bToH.CompatPaths, wToB.CompatPaths)
	cfg.CompatTakeOuts = slices.Concat(bToH.CompatTakeOuts, wToB.CompatTakeOuts)
	cfg.CompatErrors = slices.Concat(bToH.CompatErrors, wToB.CompatErrors)
	cfg.LoneCRValues = slices.Concat(bToH.LoneCRValues, wToB.LoneCRValues)
	if cfg.IDBinder == nil {
		cfg.IDBinder = wToB.IDBinder
	}
	if cfg.effect == nil {
		cfg.effect = wToB.effect
	}
	cfg.TableIDPaths = r4MergeMissing(bToH.TableIDPaths, wToB.TableIDPaths)
	cfg.TableTimestamps = r4MergeMissing(bToH.TableTimestamps, wToB.TableTimestamps)
	cfg.LogIDAttrs = r4MergeMissing(bToH.LogIDAttrs, wToB.LogIDAttrs)
	cfg.LogTimestampAttrs = r4MergeMissing(bToH.LogTimestampAttrs, wToB.LogTimestampAttrs)
	cfg.LogRunScopedAttrs = r4MergeMissing(bToH.LogRunScopedAttrs, wToB.LogRunScopedAttrs)
	if len(wToB.AnswerConfigs) == 0 {
		return cfg
	}
	cfg.AnswerConfigs = maps.Clone(bToH.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	for name, w := range wToB.AnswerConfigs {
		a := cfg.AnswerConfigs[name]
		a.CompatRules = slices.Concat(a.CompatRules, w.CompatRules)
		a.CompatPaths = slices.Concat(a.CompatPaths, w.CompatPaths)
		a.CompatTakeOuts = slices.Concat(a.CompatTakeOuts, w.CompatTakeOuts)
		a.CompatErrors = slices.Concat(a.CompatErrors, w.CompatErrors)
		a.LoneCRValues = slices.Concat(a.LoneCRValues, w.LoneCRValues)
		if a.WToB == nil {
			a.WToB = w.WToB
		}
		a.IDPaths = r4MergeMissing(a.IDPaths, w.IDPaths)
		a.TimestampPaths = r4MergeMissing(a.TimestampPaths, w.TimestampPaths)
		if a.IDBinder == nil {
			a.IDBinder = w.IDBinder
		}
		if a.DeriveETag == nil {
			a.DeriveETag = w.DeriveETag
		}
		cfg.AnswerConfigs[name] = a
	}
	return cfg
}

// r4MergeMissing is own with each entry of other whose key own lacks.
func r4MergeMissing[V any](own, other map[string]V) map[string]V {
	if len(other) == 0 {
		return own
	}
	out := maps.Clone(own)
	if out == nil {
		out = map[string]V{}
	}
	for key, value := range other {
		if _, ok := out[key]; !ok {
			out[key] = value
		}
	}
	return out
}

// r4HeadComparison is each comparison an R4 case makes of its head observation: in complete mode B's
// with the head's and, where W was observed, W's with B's (Triple); in production mode, which runs
// no B, W's with the head's under the compatibility list and R4 at once (WToHead, r4WToHeadConfig).
type r4HeadComparison struct {
	Triple  *r4TripleComparisonResult
	WToHead *identifierComparisonResult
	head    string
}

// r4CompareWithHead compares h with b where b was observed, and otherwise with w. The W-to-B or
// W-to-head comparison asks the compatibility list, with the list case its configuration names or,
// where it names none, with no case information.
func r4CompareWithHead(w, b *r4Observation, h r4Observation, wToB, bToH r4ComparisonConfig) r4HeadComparison {
	asksTheList := func(cfg r4ComparisonConfig) r4ComparisonConfig {
		return r4WithWToB(cfg, func(*identifierWToBObservationCase) {})
	}
	if b != nil {
		res := compareR4Triple(w, *b, h, asksTheList(wToB), bToH)
		return r4HeadComparison{Triple: &res, head: h.Role}
	}
	if w == nil {
		return r4HeadComparison{head: h.Role}
	}
	res := compareR4Observations(*w, h, asksTheList(r4WToHeadConfig(wToB, bToH)))
	return r4HeadComparison{WToHead: &res, head: h.Role}
}

// r4NativeHeadUncompared logs a part of an R4 case whose head observation is compared with nothing
// in production mode, which runs no B, because W predates what the part drives (why).
func r4NativeHeadUncompared(t *testing.T, caseID, why string) {
	t.Helper()
	t.Logf("head-uncompared: %s: %s", caseID, why)
}

// failures is what the case fails with: each difference no rule of a comparison names, and a head
// that neither B nor W was observed beside.
func (c r4HeadComparison) failures(caseID string) []string {
	switch {
	case c.Triple != nil:
		var out []string
		if !c.Triple.BToH.Equal {
			out = append(out, fmt.Sprintf("%s B-to-H complete comparison failed: %s", caseID, strings.Join(c.Triple.BToH.Differences, "; ")))
		}
		if c.Triple.WToB != nil && !c.Triple.WToB.Equal {
			out = append(out, fmt.Sprintf("%s W-to-B complete comparison failed: %s", caseID, strings.Join(c.Triple.WToB.Differences, "; ")))
		}
		return out
	case c.WToHead != nil:
		if c.WToHead.Equal {
			return nil
		}
		return []string{fmt.Sprintf("%s W-to-%s comparison failed, and neither compatibility list %s nor the case's R4 permissions name these differences: %s",
			caseID, c.head, c.WToHead.CompatList, strings.Join(c.WToHead.Differences, "; "))}
	}
	return []string{fmt.Sprintf("%s: the head was observed with neither B nor W beside it, so nothing compared it", caseID)}
}

func (c r4HeadComparison) log(t *testing.T, caseID string) {
	t.Helper()
	switch {
	case c.Triple != nil:
		logR4ComparisonSummary(t, caseID, *c.Triple)
	case c.WToHead != nil:
		t.Logf("r4-compare case=%s w_to_%s(equal=%t bindings=%d diffs=%d compat=%s)",
			caseID, c.head, c.WToHead.Equal, len(c.WToHead.Bindings), len(c.WToHead.Differences), c.WToHead.CompatList)
		logR4GrantReads(t, caseID, "w_to_"+c.head, *c.WToHead)
	}
}

// TestIdentifierR4ProductionComparesWWithP holds an R4 case's comparison of its head observation in
// production mode, which runs no B, to W's observation: a difference no list entry or R4 permission
// names fails it, the same difference an R4 permission names passes, an answer's list rules, path
// rules, take-outs, rule errors and lone-CR values reach that answer beside its R4 permissions, the
// observation's own reach the observation, the W-to-B list case reaches the W-to-head comparison and
// stays through a second merge, and a head observed beside neither B nor W fails.
func TestIdentifierR4ProductionComparesWWithP(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	observe := func(role string, at time.Duration, title string) r4Observation {
		win := identifierTimeWindow{Start: start.Add(at), End: start.Add(at + 2*time.Second)}
		return r4Observation{Role: role, Window: win, Answers: map[string]identifierObservedAnswer{"read": {
			Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte(`{"title":` + title + `}`), Window: win,
		}}}
	}
	w, p := observe("W", 0, `"a\rb"`), observe("P", time.Minute, `"a\nb"`)
	if failures := r4CompareWithHead(&w, nil, p, r4ComparisonConfig{}, r4ComparisonConfig{}).failures("control"); len(failures) == 0 {
		t.Fatal("a W-to-P difference no list entry or R4 permission names must fail")
	}
	permitted := r4ComparisonConfig{Permitted: []r4PermittedTransform{{
		RuleID: "R4-control", Location: r4JSONLocation("read", "$.title"), Kind: r4TransformLoneCRToLF, Slot: "a\rb",
	}}}
	if failures := r4CompareWithHead(&w, nil, p, r4ComparisonConfig{}, permitted).failures("control"); len(failures) != 0 {
		t.Fatalf("the same difference an R4 permission names must pass: %v", failures)
	}
	listRule := identifierCompatibilityRule{ID: "WB-control", Version: wToBCompatibilityListVersion}
	path := identifierWToBPathRule{At: "$.title", Rule: listRule}
	takeOut := identifierWToBTakeOut{Entry: "WB-control", Source: "WB-control:read", Side: 1}
	wToB := r4ComparisonConfig{
		CompatPaths: []identifierWToBPathRule{path}, CompatTakeOuts: []identifierWToBTakeOut{takeOut},
		CompatErrors: []string{"compat rule WB-control: observation"}, LoneCRValues: []string{"x\ry"},
		AnswerConfigs: map[string]identifierComparisonConfig{"read": {
			CompatRules: []identifierCompatibilityRule{listRule}, CompatPaths: []identifierWToBPathRule{path},
			CompatTakeOuts: []identifierWToBTakeOut{takeOut}, CompatErrors: []string{"compat rule WB-control: answer"}, LoneCRValues: []string{"a\rb"},
		}},
	}
	wToB = r4WToBLoneCR(wToB, identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v1/asks/A-1/followers/a%0Db"})
	merged := r4WToHeadConfig(wToB,
		r4ComparisonConfig{AnswerConfigs: map[string]identifierComparisonConfig{"read": {R4Permissions: []identifierR4Permission{{RuleID: "R4-control", Path: "$.title"}}}}},
	)
	got := merged.AnswerConfigs["read"]
	if merged.Mode != compareWToH || len(got.CompatRules) != 1 || len(got.R4Permissions) != 1 || len(got.CompatPaths) != 1 ||
		len(got.CompatTakeOuts) != 1 || len(got.CompatErrors) != 1 || !slices.Equal(got.LoneCRValues, []string{"a\rb"}) {
		t.Fatalf("an answer's list rules, paths, take-outs, errors and lone-CR values and its R4 permission must all reach a W-to-H comparison: mode=%s answer=%+v", merged.Mode, got)
	}
	if len(merged.CompatPaths) != 1 || len(merged.CompatTakeOuts) != 1 || len(merged.CompatErrors) != 1 || !slices.Equal(merged.LoneCRValues, []string{"x\ry"}) {
		t.Fatalf("the observation's list paths, take-outs, errors and lone-CR values must reach a W-to-H comparison: %+v", merged)
	}
	if merged.WToB == nil || !slices.Equal(merged.WToB.LoneCRValues, []string{"a\rb"}) {
		t.Fatalf("the W-to-B list case must reach the W-to-H comparison: %+v", merged.WToB)
	}
	if again := r4WToHeadConfig(r4ComparisonConfig{}, merged); again.WToB != merged.WToB {
		t.Fatalf("a configuration merged again must keep its list case: %+v", again.WToB)
	}
	if failures := r4CompareWithHead(nil, nil, p, r4ComparisonConfig{}, r4ComparisonConfig{}).failures("control"); len(failures) == 0 {
		t.Fatal("a head observed beside neither B nor W must fail")
	}
}

// TestIdentifierR4ListCase holds the list case an R4 site gives its W-to-B configuration: each
// identifier value its requests send in an inventory field that holds a lone CR is named once,
// decoded, while a CRLF value, a lone CR in free text and a lone CR in a path segment no inventory
// field names are not; a replay state reaches only its answer's request and keeps the route a
// request given before it named; a configuration copied before an edit keeps its own case; the
// prepared family's case names gain the r4/ prefix the list names R4 cases with; and a case a site
// named keeps its name.
func TestIdentifierR4ListCase(t *testing.T) {
	t.Parallel()
	follow := func(session string) identifierBuiltRequest {
		return identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v1/asks/A-1/followers/" + session}
	}
	actorDelete := identifierBuiltRequest{Method: http.MethodDelete, Path: "/api/v1/comments/C-1",
		Body: `{"actor":{"kind":"session","id":"u\rv"},"body":"free\rtext"}`}
	unlisted := identifierBuiltRequest{Method: http.MethodGet, Path: "/api/v1/nonexistent/n%0Do"}
	before := r4WToBLoneCR(r4ComparisonConfig{}, follow("s%0Dt"))
	routed := r4WToBRequest(r4WToBLoneCR(before, follow("s%0Dt"), follow("x%0D%0Ay"), actorDelete, unlisted), "window:replay",
		identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/status-change", IdempotencyKey: "k"})
	after := r4WToBReplay(r4WToBReplay(routed, "v1|replay", wtobReplayBCreated, wtobReplayRecovered), "window:replay", wtobReplayBCreated, wtobReplayRecovered)
	if !slices.Equal(before.WToB.LoneCRValues, []string{"s\rt"}) || before.WToB.Requests != nil || len(routed.WToB.Requests) != 1 {
		t.Fatalf("an edit changed a configuration copied before it: before=%+v routed=%+v", before.WToB, routed.WToB)
	}
	if !slices.Equal(after.WToB.LoneCRValues, []string{"s\rt", "u\rv"}) {
		t.Errorf("lone-CR values = %q, want the path session and the body actor once each, and nothing else", after.WToB.LoneCRValues)
	}
	if req := after.WToB.Requests["v1|replay"]; req.KeyOrigin != wtobReplayBCreated || req.Replay != wtobReplayRecovered || req.Pattern != "" || len(after.WToB.Requests) != 2 {
		t.Errorf("replay state = %+v, want v1|replay a recovered repeat of a B-created key with no route of its own", after.WToB.Requests)
	}
	if req := after.WToB.Requests["window:replay"]; req.Replay != wtobReplayRecovered || req.Pattern != "/api/v1/issues/{key}/status-change" || req.IdempotencyKey != "k" {
		t.Errorf("window:replay = %+v, want its route and key kept beside the replay state", req)
	}
	for caseID, want := range map[string]string{"broadcast-title/v1/new-recovery": "r4/broadcast-title/v1/new-recovery", "r4/refusal/structured-exceptions/status-change": "r4/refusal/structured-exceptions/status-change"} {
		if got := r4WToBCaseID(caseID); got != want {
			t.Errorf("r4WToBCaseID(%q) = %q, want %q", caseID, got, want)
		}
	}
	if got := r4WToBForCase("broadcast-title/v1/new-recovery", r4ComparisonConfig{}); got.WToB.CaseID != "r4/broadcast-title/v1/new-recovery" {
		t.Errorf("list case name = %q, want the r4/ case name", got.WToB.CaseID)
	}
	named := r4WithWToB(r4ComparisonConfig{}, func(c *identifierWToBObservationCase) { c.CaseID = "r4/named" })
	if got := r4WToBForCase("other", named); got.WToB.CaseID != "r4/named" {
		t.Errorf("a case the site named became %q", got.WToB.CaseID)
	}
}

// TestIdentifierR4SetupAnswersPairByIdentity holds the comparison of shared setup answers to what
// each answer is: steps two callers, or one caller, ran in swapped order on two sides still pair
// each side's answer with the other's of the same step, a subtest that names a side pairs with its
// counterpart, and an answer of another case is not paired at all.
func TestIdentifierR4SetupAnswersPairByIdentity(t *testing.T) {
	t.Parallel()
	const test = "TestIdentifierRefusalsLive/r4/case"
	answer := func(title string) identifierObservedAnswer {
		return identifierObservedAnswer{Status: http.StatusCreated, Body: []byte(`{"title":"` + title + `"}`)}
	}
	entries := []r4NativeHelperAnswer{
		{test: test + "/first", step: "create issue one", side: "B", answer: answer("first one")},
		{test: test + "/second", step: "create issue one", side: "B", answer: answer("second one")},
		{test: test + "/second", step: "create issue two", side: "B", answer: answer("second two")},
		{test: test + "/second", step: "create issue two", side: "H", answer: answer("second two")},
		{test: test + "/second", step: "create issue one", side: "H", answer: answer("second one")},
		{test: test + "/H/first", step: "create issue one", side: "H", answer: answer("first one")},
		{test: "TestIdentifierRefusalsLive/r4/case-other", step: "create issue one", side: "H", answer: answer("other")},
	}
	pairs := r4NativeHelperPairs(test, entries)
	if len(pairs) != 3 {
		t.Fatalf("got %d identities, want 3: %v", len(pairs), slices.Sorted(maps.Keys(pairs)))
	}
	for _, id := range slices.Sorted(maps.Keys(pairs)) {
		sides := pairs[id]
		if len(sides) != 2 || string(sides["B"].answer.Body) != string(sides["H"].answer.Body) {
			t.Errorf("%s paired B's %s with H's %s", id, sides["B"].answer.Body, sides["H"].answer.Body)
		}
	}
}

// TestIdentifierR4SetupAnswersPairWAcrossItsStackName holds a shared setup answer's identity to the
// probe and step that took it (r4NativeHelperStep): W's shared and probe stacks of the r4 family,
// W-r4 and W-r4-<probe>, pair with B's and H's of the same probe and step, as all three of one
// identity; a W stack whose name only begins with r4, and a B stack's r4 segment, keep theirs.
func TestIdentifierR4SetupAnswersPairWAcrossItsStackName(t *testing.T) {
	t.Parallel()
	const test, step = "TestIdentifierRefusalsLive/r4/outputs/outbox-holder", "forced create issue D32 outbox holder"
	for _, stacks := range [][3]string{{"W-r4", "B", "H"}, {"W-r4-d32", "B-d32", "H-d32"}} {
		var entries []r4NativeHelperAnswer
		for _, role := range stacks {
			side, identity := r4NativeHelperStep(role, step)
			entries = append(entries, r4NativeHelperAnswer{test: test + "/lone-cr", step: identity, side: side})
		}
		pairs := r4NativeHelperPairs(test, entries)
		if len(pairs) != 1 {
			t.Errorf("%v: got %d identities %v, want one", stacks, len(pairs), slices.Sorted(maps.Keys(pairs)))
			continue
		}
		for id, sides := range pairs {
			if len(sides) != 3 || sides["W"].side != "W" || sides["B"].side != "B" || sides["H"].side != "H" {
				t.Errorf("%v: identity %q holds sides %v, want W, B and H", stacks, id, slices.Sorted(maps.Keys(sides)))
			}
		}
	}
	_, b := r4NativeHelperStep("B-d32", step)
	for _, role := range []string{"W-r4p-d32", "B-r4-d32"} {
		if _, identity := r4NativeHelperStep(role, step); identity == b {
			t.Errorf("%s must keep its own segment in its step, got %q", role, identity)
		}
	}
}

// r4NativeRegisterSession registers sid through stack's listener, failing t by the step's name
// where the listener answers other than 200, and records the answer whole for its case's comparison
// of setup answers (r4NativeRecordHelper), with what the answer names of its own side: its
// listener's machine id and its stream's identity and the starts that stream allowed
// (r4NotRemovableRegistration), from the session's first registration on stack on
// (r4NativeRegistrationSpan).
func r4NativeRegisterSession(t *testing.T, stack *identifierRoleStack, sid string, overrides map[string]any) httpAnswer {
	t.Helper()
	body := r4NativeRegistrationBody(sid, overrides)
	_, before := r4NotRemovableStreamOf(t, stack)
	start := time.Now().UTC()
	ans := r4NativeListenerCall(t, stack.DirectHTTP, http.MethodPost, stack.Listener.url("/v1/interests/subscribe"), idRefListenerAPIToken, body)
	answered := r4NativeObservedFromAnswer(http.MethodPost, ans, nil, identifierTimeWindow{Start: start, End: time.Now().UTC()}, "")
	answered.Sent = r4ListenerSubscribeSent(body)
	stream, after := r4NotRemovableStreamOf(t, stack)
	step := "register session " + sid
	registration := r4NativeRegistrationSpan(stack, sid, r4NotRemovableRegistration{
		obs: r4Observation{Window: answered.Window}, machine: "idref-" + strings.ToLower(stack.Role), stream: stream,
		starts: [2]int64{int64(before) + 1, int64(after) + 1},
	})
	r4NativeRecordHelper(t, stack, step, answered, &registration, nil)
	if err := r4NativeSetupStatus(stack.Role, step, ans.status, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	return ans
}

// r4NativeRegisteredSession names one session's registrations on one stack.
type r4NativeRegisteredSession struct {
	stack *identifierRoleStack
	sid   string
}

// r4NativeFirstRegistrations is, by stack and session, the session's first registration there.
var r4NativeFirstRegistrations = map[r4NativeRegisteredSession]r4NotRemovableRegistration{}

// r4NativeRegistrationSpan is registration, of sid on stack, with its window and the starts its
// stream allowed opened back to the start of sid's first registration on stack: a registration of
// a session the listener holds keeps that session's consumer, and so its start, and can answer the
// stamp an earlier registration of the session wrote.
func r4NativeRegistrationSpan(stack *identifierRoleStack, sid string, registration r4NotRemovableRegistration) r4NotRemovableRegistration {
	r4NativeHelperMu.Lock()
	defer r4NativeHelperMu.Unlock()
	key := r4NativeRegisteredSession{stack: stack, sid: sid}
	first, ok := r4NativeFirstRegistrations[key]
	if !ok {
		r4NativeFirstRegistrations[key] = registration
		return registration
	}
	registration.obs.Window.Start = first.obs.Window.Start
	registration.starts[0] = first.starts[0]
	return registration
}

// TestIdentifierR4NativeReregistrationBindsFromTheFirstRegistration holds a registration of a
// session its stack registered before to the span from that first registration on
// (r4NativeRegistrationSpan): a consumer start and a stamp inside the span bind, one from before
// the first registration stays a difference, and another session's or another stack's first
// registration does not widen it.
func TestIdentifierR4NativeReregistrationBindsFromTheFirstRegistration(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	registration := func(from, to int, starts [2]int64) r4NotRemovableRegistration {
		return r4NotRemovableRegistration{obs: r4Observation{Window: identifierTimeWindow{Start: at.Add(time.Duration(from) * time.Second), End: at.Add(time.Duration(to) * time.Second)}},
			machine: "idref-x", starts: starts}
	}
	left, right, other := &identifierRoleStack{}, &identifierRoleStack{}, &identifierRoleStack{}
	r4NativeRegistrationSpan(left, "s", registration(0, 1, [2]int64{6, 6}))
	r4NativeRegistrationSpan(right, "s", registration(0, 1, [2]int64{6, 6}))
	r4NativeRegistrationSpan(other, "s", registration(-60, -59, [2]int64{1, 1}))
	r4NativeRegistrationSpan(left, "another", registration(-60, -59, [2]int64{1, 1}))
	lAgain := r4NativeRegistrationSpan(left, "s", registration(30, 31, [2]int64{9, 9}))
	rAgain := r4NativeRegistrationSpan(right, "s", registration(30, 31, [2]int64{9, 9}))
	if lAgain.obs.Window.Start != at || lAgain.starts != [2]int64{6, 9} {
		t.Fatalf("a second registration did not open back to the session's first on its stack: window=%v starts=%v", lAgain.obs.Window, lAgain.starts)
	}
	answer := r4NotRemovableRegistrationConfig(t, lAgain, rAgain).AnswerConfigs["register"]
	judge := func(path string, left, right int64) identifierComparisonResult {
		var res identifierComparisonResult
		answer.TimestampPaths[path].Derived(path, json.Number(strconv.FormatInt(left, 10)), json.Number(strconv.FormatInt(right, 10)), nil, &res)
		return res
	}
	first, second := at.Add(500*time.Millisecond).UnixMilli(), at.Add(30500*time.Millisecond).UnixMilli()
	if res := judge("$.updated_at", first, second); len(res.Differences) != 0 {
		t.Errorf("stamps inside each side's span must bind: %v", res.Differences)
	}
	if res := judge("$.delivery.consumer_start", 6, 6); len(res.Differences) != 0 {
		t.Errorf("the first registration's consumer start must bind: %v", res.Differences)
	}
	if res := judge("$.updated_at", at.Add(-time.Second).UnixMilli(), second); len(res.Differences) == 0 {
		t.Error("a stamp from before the session's first registration must stay a difference")
	}
	if res := judge("$.delivery.consumer_start", 5, 6); len(res.Differences) == 0 {
		t.Error("a consumer start before the first registration's must stay a difference")
	}
	if res := judge("$.updated_at", first, at.Add(32*time.Second).UnixMilli()); len(res.Differences) == 0 {
		t.Error("a stamp from after this registration ended must stay a difference")
	}
	if res := judge("$.delivery.consumer_start", 6, 10); len(res.Differences) == 0 {
		t.Error("a consumer start past what the stream allowed by this registration's end must stay a difference")
	}
}

// r4NativeHelperAnswer is one answer a shared setup helper got (r4NativeRecordHelper): the test it
// ran in, the step it took there, which names its stack's role past its side and what it made, the
// side whose stack answered, for a registration what that answer names of its own side, whether
// the stack's Envoy refused connections (r4NativeRefusedEnvoys), and for a Dispatch write the
// write_recipients its own inputs predict (r4NativeIssueCreatedPrediction).
type r4NativeHelperAnswer struct {
	test, step, side string
	answer           identifierObservedAnswer
	registration     *r4NotRemovableRegistration
	envoyRefused     bool
	predicted        *identifierWToBPrediction
}

var (
	r4NativeHelperMu      sync.Mutex
	r4NativeHelperAnswers []r4NativeHelperAnswer
)

// r4NativeRecordHelper records answer, of step taken on stack in t, for the comparison of its case's
// setup answers when the case ends (r4NativeCompareHelperAnswers); registration is nil but for a
// listener registration, and predicted nil but for a Dispatch write.
func r4NativeRecordHelper(t testing.TB, stack *identifierRoleStack, step string, answer identifierObservedAnswer, registration *r4NotRemovableRegistration, predicted *identifierWToBPrediction) {
	side, identity := r4NativeHelperStep(stack.Role, step)
	r4NativeHelperMu.Lock()
	defer r4NativeHelperMu.Unlock()
	_, envoyRefused := r4NativeRefusedEnvoys.Load(stack)
	r4NativeHelperAnswers = append(r4NativeHelperAnswers, r4NativeHelperAnswer{
		test: t.Name(), step: identity, side: side, answer: answer, registration: registration, envoyRefused: envoyRefused, predicted: predicted,
	})
}

// r4NativeHelperStep is the side of the stack role names and the step it took there as its
// identity names it: the role past its side, then step. The r4 family names each W stack of its own
// W-r4[-<probe>] (r4NativeEnsureWarningStack, r4NativeStartProbeStack), where B's and H's of the
// same probe are B[-<probe>] and H[-<probe>], so that segment of a W role names nothing the step
// pairs by.
func r4NativeHelperStep(role, step string) (side, identity string) {
	side, rest, _ := strings.Cut(role, "-")
	if probe, r4 := strings.CutPrefix(rest, "r4"); side == "W" && r4 && (probe == "" || probe[0] == '-') {
		rest = strings.TrimPrefix(probe, "-")
	}
	return side, strings.TrimSpace(rest + " " + step)
}

// r4NativeHelperPairs is, by identity, each side's answer among entries recorded in test or a test
// below it. An identity is the path below test with each segment that names a side left out, the
// step, and the step's ordinal among that side's answers of one path and step: two callers pair by
// what they are, whatever order each side ran them in.
func r4NativeHelperPairs(test string, entries []r4NativeHelperAnswer) map[string]map[string]r4NativeHelperAnswer {
	out := map[string]map[string]r4NativeHelperAnswer{}
	ordinals := map[string]int{}
	for _, entry := range entries {
		below, ok := strings.CutPrefix(entry.test, test)
		if !ok || below != "" && !strings.HasPrefix(below, "/") {
			continue
		}
		var path []string
		for _, segment := range strings.Split(strings.TrimPrefix(below, "/"), "/") {
			if segment != "" && segment != "W" && segment != "B" && segment != "H" {
				path = append(path, segment)
			}
		}
		id := strings.Join(path, "/") + " | " + entry.step
		ordinals[entry.side+"\x00"+id]++
		id = fmt.Sprintf("%s #%d", id, ordinals[entry.side+"\x00"+id])
		if out[id] == nil {
			out[id] = map[string]r4NativeHelperAnswer{}
		}
		out[id][entry.side] = entry
	}
	return out
}

// r4NativeCompareHelperAnswers compares, as t, a case or a family, ends, each answer a shared setup
// helper got in it with the other sides' answers of the same identity (r4NativeHelperPairs), as
// the case's own answers compare under h's mode: a registration's under what it names of its own
// side (r4NotRemovableRegistrationConfig), and each value an answer's own window or clock gives it
// bound (r4NativeBindAnswerValues). It forgets those answers.
func r4NativeCompareHelperAnswers(t *testing.T, h *identifierRefusalsHarness) {
	t.Helper()
	r4NativeHelperMu.Lock()
	var mine, rest []r4NativeHelperAnswer
	for _, entry := range r4NativeHelperAnswers {
		if entry.test == t.Name() || strings.HasPrefix(entry.test, t.Name()+"/") {
			mine = append(mine, entry)
		} else {
			rest = append(rest, entry)
		}
	}
	r4NativeHelperAnswers = rest
	r4NativeHelperMu.Unlock()
	pairs := r4NativeHelperPairs(t.Name(), mine)
	for _, id := range slices.Sorted(maps.Keys(pairs)) {
		sides := pairs[id]
		name := "setup"
		for _, entry := range sides {
			if entry.registration != nil {
				name = "register"
			}
		}
		observed := func(side string) *r4Observation {
			entry, ok := sides[side]
			if !ok {
				return nil
			}
			return &r4Observation{Role: side, Answers: map[string]identifierObservedAnswer{name: entry.answer}}
		}
		config := func(l, r *r4Observation) r4ComparisonConfig {
			var cfg r4ComparisonConfig
			if lr, rr := sides[l.Role].registration, sides[r.Role].registration; lr != nil && rr != nil {
				cfg = r4NotRemovableRegistrationConfig(t, *lr, *rr)
			}
			r4NativeBindAnswerValues(&cfg, *l, *r)
			return cfg
		}
		w, b, head := observed("W"), observed("B"), observed("H")
		left := cmp.Or(b, w)
		caseID := "r4/setup/" + strings.TrimPrefix(t.Name(), "TestIdentifierRefusalsLive/") + "/" + id
		if head == nil || left == nil || identifierRunsBase(h) && b == nil {
			r4NativeHeadUncompared(t, caseID, "the step ran on no pair of sides the run compares")
			continue
		}
		var wToB r4ComparisonConfig
		if w != nil && b != nil {
			wToB = r4NativeHelperWToB(config(w, b), name, sides["B"])
		}
		r4NativeAssertHead(t, r4ExpectsRaw(h), caseID, w, b, *head, wToB, config(left, head))
	}
}

// r4NativeHelperWToB is cfg, the W-to-B comparison of the shared setup answer name, with what B's
// own stack and step give WB-1: the write_recipients the step's inputs predict, unknown where B's
// Envoy refused connections, since each interest read B then makes fails (InterestReadsFailed).
func r4NativeHelperWToB(cfg r4ComparisonConfig, name string, b r4NativeHelperAnswer) r4ComparisonConfig {
	if b.predicted == nil && !b.envoyRefused {
		return cfg
	}
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		if b.predicted != nil {
			predicted := *b.predicted
			if b.envoyRefused {
				predicted = predicted.Unknown()
			}
			c.Fixture.Predicted = map[string]identifierWToBPrediction{name: predicted}
		}
		if b.envoyRefused {
			c.Fixture.InterestReadsFailed = map[string]bool{name: true}
		}
	})
}

// r4NativeIssueCreatedPrediction is the write_recipients B names for the shared session's issue
// creation (r4NativeCreateIssue, r4NativeCreateIssueForced): its one issue.created event and
// nobody. The creator is the event's actor, a new issue has no route and no claim, and no session
// the stacks register follows the project's issues.
func r4NativeIssueCreatedPrediction() *identifierWToBPrediction {
	predicted := wtobPredictEvents(wtobPredictedEventOf("issue.created"))
	return &predicted
}

// r4WB1RuleAnswer is side's (0 W, 1 B) answer to sent, a write: status with body, whose window
// appended events.
func r4WB1RuleAnswer(side int, sent identifierSentRequest, status int, body string, events ...r4TableRow) identifierObservedAnswer {
	answer := wtobTestAnswer(side, status, body, nil)
	answer.Method, answer.Sent = sent.Method, &sent
	answer.RequestEffects = wtobTestDelta(side, map[string][]r4TableRow{"events": events}, nil)
	return answer
}

// r4WB1RuleSide is side's R4 observation holding answers alone.
func r4WB1RuleSide(side int, answers map[string]identifierObservedAnswer) r4Observation {
	return r4Observation{Role: [2]string{"W", "B"}[side], Answers: answers, Tables: map[string][]r4TableRow{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}}
}

// r4WB1RuleJudge is WB-1's judgment of answer name of w and b under cfg, the W-to-B configuration a
// case builds: the answer as the list reads it from the case (identifierWToBObservationAnswer), then
// WB-1's rules on the two answers. W's window appended the rows B's did and keeps the calls and
// counters W's own answer records, so only write_recipients, which W does not answer, and what B's
// window called beyond W's set the two answers apart.
func r4WB1RuleJudge(t *testing.T, cfg r4ComparisonConfig, name string, w, b r4Observation) identifierComparisonResult {
	t.Helper()
	cfg.Mode = compareWToB
	wAnswer := w.Answers[name]
	var calls map[string][]map[string]any
	var probes map[string]int64
	if own := wAnswer.RequestEffects; own != nil {
		calls, probes = own.Calls, own.Probes
	}
	wAnswer.RequestEffects = wtobTestDelta(0, b.Answers[name].RequestEffects.Tables, calls)
	maps.Copy(wAnswer.RequestEffects.Probes, probes)
	w.Answers = maps.Clone(w.Answers)
	w.Answers[name] = wAnswer
	answer, ok := identifierWToBObservationAnswer(identifierWToBObservationCaseOf(cfg, w, b), name)
	if !ok {
		t.Fatalf("%s: the list finds the answer on only one side", name)
	}
	return wtobFxAnswers(compareWToB, answer, wtobWB1Answer)
}

// r4WB1RuleExpect requires res to pass, or to fail naming WB-1.
func r4WB1RuleExpect(t *testing.T, what string, pass bool, res identifierComparisonResult) {
	t.Helper()
	switch {
	case pass && !res.Equal:
		t.Errorf("%s: B's value must pass WB-1 under the case's prediction: %v", what, res.Differences)
	case !pass && (res.Equal || !strings.Contains(strings.Join(res.Differences, "\n"), "WB-1")):
		t.Errorf("%s: must fail naming WB-1: passed=%t %v", what, res.Equal, res.Differences)
	}
}

// TestIdentifierR4WB1PredictionsHoldBToTheCaseInputs holds WB-1's judgment of B's write answers to
// the write_recipients each R4 path predicts from its case's inputs, each through the path's own
// configuration: the shared setup helpers' issue creation (r4NativeHelperWToB), an attempt set's
// comment and message (r4NativeAttemptWToB, r4NativeMentionAndMessagePredictions), a comment whose
// mention's mode its session does not advertise (r4NativeCommentAttempt), the answered
// create with its nested reply (r4NativeAttemptSet.planAnswered), the role targets' unresolved
// role (r4NativeBucketOpenWToB), unrecorded holder (r4NativeUnrecordedHolderRoutes) and planned
// role attempts (r4NativeAttemptSet.planMessage, r4NativeListenerReasonWindowsWToB), the outputs
// setup sends' asks, followers, documents and role routes, a broadcast's copy
// (r4PreparedBroadcastPredictions), the architecture syncs' failures (r4PreparedArchFailListCase)
// and imports (r4PreparedArchTitleWToB), a listener reason's message and Retry
// (r4NativeListenerReasonWToB) and an outage's Retry (r4NativeOutageWToB). B's value as predicted
// passes; a wrong state, a missing item or event, an extra event of a kind the prediction does not
// name, and a read beyond the nested reply's predicted ones each fail by name.
func TestIdentifierR4WB1PredictionsHoldBToTheCaseInputs(t *testing.T) {
	t.Parallel()
	recipients := func(body, value string) string { return body + `,"write_recipients":` + value + "}\n" }

	t.Run("setup-helper", func(t *testing.T) {
		sent := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/issues", Path: "/api/v1/issues", ContentType: "application/json",
			Body: []byte(`{"project":"IDRF","title":"rule"}`), Credential: credPersonalPerson}
		const issue = `{"key":"IDRF-1"`
		created := wtobTestEvent(7, "issue.created", map[string]any{"key": "IDRF-1"})
		w := r4WB1RuleSide(0, map[string]identifierObservedAnswer{"setup": r4WB1RuleAnswer(0, sent, http.StatusCreated, issue+"}\n")})
		judge := func(refused bool, value string, events ...r4TableRow) identifierComparisonResult {
			cfg := r4NativeHelperWToB(r4ComparisonConfig{}, "setup", r4NativeHelperAnswer{predicted: r4NativeIssueCreatedPrediction(), envoyRefused: refused})
			b := r4WB1RuleSide(1, map[string]identifierObservedAnswer{"setup": r4WB1RuleAnswer(1, sent, http.StatusCreated, recipients(issue, value), events...)})
			return r4WB1RuleJudge(t, r4WToBForCase("r4/setup/rule", cfg), "setup", w, b)
		}
		r4WB1RuleExpect(t, "the created event and nobody", true, judge(false, `{"known":true,"items":[],"event_ids":[7]}`, created))
		r4WB1RuleExpect(t, "a refused Envoy's unknown audience", true, judge(true, `{"known":false,"items":[],"event_ids":[7]}`, created))
		r4WB1RuleExpect(t, "a known audience where B's Envoy refused", false, judge(true, `{"known":true,"items":[],"event_ids":[7]}`, created))
		r4WB1RuleExpect(t, "a session the creation does not reach", false,
			judge(false, `{"known":true,"items":[{"kind":"session","id":"ses-x","state":"subscribed"}],"event_ids":[7]}`, created))
		r4WB1RuleExpect(t, "an extra event of a kind the prediction does not name", false,
			judge(false, `{"known":true,"items":[],"event_ids":[7,8]}`, created, wtobTestEvent(8, "issue.updated", map[string]any{"key": "IDRF-1"})))
	})

	t.Run("attempt-set", func(t *testing.T) {
		const (
			session = "r4-rule-sess"
			target  = "session:" + session
		)
		comment := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Path: "/api/v1/issues/IDRF-1/comments",
			ContentType: "application/json", Body: []byte(`{"body":"rule"}`), Credential: credPersonCookie}
		message := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages", Path: "/api/v1/issues/IDRF-1/messages",
			ContentType: "application/json", Body: []byte(`{"body":"rule"}`), Credential: credPersonCookie}
		commentCreated := wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"})
		messageCreated := wtobTestEvent(8, "message.created", map[string]any{"id": "m-1"})
		receipt := wtobTestEvent(9, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("1")})
		w := r4NativeAttemptSet{obs: r4WB1RuleSide(0, map[string]identifierObservedAnswer{
			"comment": r4WB1RuleAnswer(0, comment, http.StatusCreated, `{"id":"c-1"}`+"\n"),
			"message": r4WB1RuleAnswer(0, message, http.StatusCreated, `{"id":"m-1"}`+"\n"),
		})}
		attempt := func(item, state string, kept bool) string {
			return fmt.Sprintf(`{"item_id":%q,"target":%q,"state":%q,"kept":%t,"attempt":1,"delivery":"aside"}`, item, target, state, kept)
		}
		routed := `{"kind":"session","id":"` + idRefSharedAgentSess + `","state":"routed"}`
		attempted := func(item, state string, kept bool) string {
			return `{"kind":"session","id":"` + session + `","state":"attempted","attempts":[` + attempt(item, state, kept) + `]}`
		}
		judge := func(name, value string, events ...r4TableRow) identifierComparisonResult {
			plans := r4NativeMentionAndMessagePlans(target, "aside")
			b := r4NativeAttemptSet{plans: plans, predicted: r4NativeMentionAndMessagePredictions("c-1", "m-1", target, plans)}
			b.obs = r4WB1RuleSide(1, map[string]identifierObservedAnswer{
				"comment": r4WB1RuleAnswer(1, comment, http.StatusCreated, recipients(`{"id":"c-1"`, value), events...),
				"message": r4WB1RuleAnswer(1, message, http.StatusCreated, recipients(`{"id":"m-1"`, value), events...),
			})
			return r4WB1RuleJudge(t, r4WToBForCase("r4/native/rule", r4NativeAttemptWToB(t, w, b)), name, w.obs, b.obs)
		}
		// The mention sender settles the comment's mention failed, appending its receipt detached from
		// the request, before the answer reads the attempt (r4NativeHoldMentionAnswer): the receipt is
		// in B's window and not among the answer's events.
		commentReceipt := wtobTestEvent(10, "comment.delivery", map[string]any{"comment_id": "c-1", "target": target, "attempt": json.Number("1")})
		r4WB1RuleExpect(t, "the comment's routed creator and settled mention", true,
			judge("comment", `{"known":true,"items":[`+routed+`,`+attempted("c-1", "failed", false)+`],"event_ids":[7]}`, commentCreated, commentReceipt))
		r4WB1RuleExpect(t, "the message's failed attempt", true,
			judge("message", `{"known":true,"items":[`+attempted("m-1", "failed", false)+`],"event_ids":[8,9]}`, messageCreated, receipt))
		r4WB1RuleExpect(t, "a mention left pending, as an answer read before the mention sender's settle names it", false,
			judge("comment", `{"known":true,"items":[`+routed+`,`+attempted("c-1", "pending", false)+`],"event_ids":[7]}`, commentCreated))
		r4WB1RuleExpect(t, "a mention queued where the case's target resolves to no session", false,
			judge("comment", `{"known":true,"items":[`+routed+`,`+attempted("c-1", "queued", true)+`],"event_ids":[7]}`, commentCreated))
		r4WB1RuleExpect(t, "the creator missing", false,
			judge("comment", `{"known":true,"items":[`+attempted("c-1", "failed", false)+`],"event_ids":[7]}`, commentCreated, commentReceipt))
		r4WB1RuleExpect(t, "the message's receipt missing", false,
			judge("message", `{"known":true,"items":[`+attempted("m-1", "failed", false)+`],"event_ids":[8]}`, messageCreated))
		r4WB1RuleExpect(t, "the mention's receipt among the answer's events", false,
			judge("comment", `{"known":true,"items":[`+routed+`,`+attempted("c-1", "failed", false)+`],"event_ids":[7,10]}`, commentCreated, commentReceipt))
	})

	t.Run("nested-reply", func(t *testing.T) {
		const sid = "r4-rule-sess"
		sent := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages", Path: "/api/v1/issues/IDRF-1/messages",
			ContentType: "application/json", Body: []byte(`{"body":"rule","target":"session:` + sid + `"}`), Credential: credPersonCookie}
		subjects := func(kind string) []string {
			return []string{"notifications.dispatch.issue.IDRF-1." + kind, "notifications.dispatch.issue.IDRF.IDRF-1." + kind}
		}
		events := []r4TableRow{
			wtobTestEvent(8, "message.created", map[string]any{"id": "m-1"}, subjects("message.created")...),
			wtobTestEvent(9, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("1")}, subjects("message.delivery")...),
			wtobTestEvent(10, "message.answered", map[string]any{"id": "m-2"}, subjects("message.answered")...),
		}
		const value = `{"known":true,"items":[{"kind":"session","id":"` + sid + `","state":"attempted","attempts":[{"item_id":"m-1","target":"session:` + sid +
			`","session_id":"` + sid + `","state":"pending","kept":false,"attempt":1,"delivery":"aside"}]}],"event_ids":[8]}`
		// side is side n's create answer, its window reading the interests of each of reads.
		side := func(n int, reads ...string) r4NativeAttemptSet {
			body := `{"id":"m-1"}` + "\n"
			if n == 1 {
				body = recipients(`{"id":"m-1"`, value)
			}
			answer := r4WB1RuleAnswer(n, sent, http.StatusCreated, body, events...)
			calls := make([]map[string]any, len(reads))
			for i, subject := range reads {
				calls[i] = wtobTestRead(subject)
			}
			answer.RequestEffects.Calls["listener"] = calls
			answer.RequestEffects.Probes["listener_requests"] = int64(len(calls))
			return r4NativeAttemptSet{obs: r4WB1RuleSide(n, map[string]identifierObservedAnswer{"create": answer})}
		}
		judgeUnder := func(state string, nested bool, reads ...string) identifierComparisonResult {
			w, b := side(0), side(1, reads...)
			b.planAnswered("m-1", sid, "aside")
			if state != "" {
				plan := identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: state}
				b.plans["create"], b.predicted["create"] = []identifierWToBPlannedAttempt{plan}, r4NativeMessageWritePrediction("m-1", true, "session:"+sid, sid, plan)
			}
			if !nested {
				b.nested = nil
			}
			return r4WB1RuleJudge(t, r4WToBForCase("r4/delivery-title/receipt/ordinary/answered", r4NativeAttemptWToB(t, w, b)), "create", w.obs, b.obs)
		}
		judge := func(nested bool, reads ...string) identifierComparisonResult { return judgeUnder("", nested, reads...) }
		reads := append(subjects("message.answered"), subjects("message.created")...)
		r4WB1RuleExpect(t, "the create's own reads and the nested reply's two", true, judge(true, reads...))
		wtobV3ExpectNamed(t, "B's pending attempt under the plan of a sent one", "event_ids len=1 want=2", judgeUnder("sent", true, reads...))
		unpaired := func(what string, res identifierComparisonResult) {
			t.Helper()
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool {
				return strings.Contains(d, "listener-calls-right") && strings.Contains(d, "pairs with no call of the left side")
			}) {
				t.Errorf("%s must fail naming the unpaired read: %v", what, res.Differences)
			}
		}
		unpaired("a third read of a nested subject", judge(true, append(slices.Clone(reads), subjects("message.answered")[0])...))
		unpaired("the reply's reads where the case names no nested answer", judge(false, reads...))
	})

	t.Run("nested-aged-retry", func(t *testing.T) {
		const role, holder, name, retry = "r4-rule-role", "r4-rule-holder", "window:d27-rnk-pref", "rnk_pref_retry"
		target := "role:" + role
		sent := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages", Path: "/api/v1/issues/IDRF-1/messages",
			ContentType: "application/json", Body: []byte(`{"body":"rule","target":"` + target + `"}`), Credential: credPersonCookie}
		subjects := func(kind string) []string {
			return []string{"notifications.dispatch.issue.IDRF-1." + kind, "notifications.dispatch.issue.IDRF.IDRF-1." + kind}
		}
		// The window holds the create's message.created and the receipts of B's relay giving up the
		// aged attempt 1 before the Retry and the Retry's aged attempt 2 after its answer.
		events := []r4TableRow{
			wtobTestEvent(8, "message.created", map[string]any{"id": "m-1"}, subjects("message.created")...),
			wtobTestEvent(9, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("1")}, subjects("message.delivery")...),
			wtobTestEvent(10, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("2")}, subjects("message.delivery")...),
		}
		const value = `{"known":true,"items":[{"kind":"role","id":"` + role + `","state":"attempted","session_id":"` + holder + `","attempts":[{"item_id":"m-1","target":"role:` +
			role + `","session_id":"` + holder + `","state":"pending","kept":false,"attempt":1,"delivery":"aside"}]}],"event_ids":[8]}`
		side := func(n int, reads ...string) r4Observation {
			body := `{"id":"m-1"}` + "\n"
			if n == 1 {
				body = recipients(`{"id":"m-1"`, value)
			}
			answer := r4WB1RuleAnswer(n, sent, http.StatusCreated, body, events...)
			answer.RequestEffects.Tables["messages"] = []r4TableRow{wtobFxRow("id=m-1", "added", nil, map[string]any{"id": "m-1"})}
			calls := make([]map[string]any, len(reads))
			for i, subject := range reads {
				calls[i] = wtobTestRead(subject)
			}
			answer.RequestEffects.Calls["listener"] = calls
			answer.RequestEffects.Probes["listener_requests"] = int64(len(calls))
			return r4WB1RuleSide(n, map[string]identifierObservedAnswer{name: answer})
		}
		judge := func(nested bool, reads ...string) identifierComparisonResult {
			planned, predicted := r4NativeMessagePlanFor("m-1", target, holder, r4NativeListenerReasonRoleAttempt())
			predictions := map[string]identifierWToBPrediction{name: predicted, retry: r4NativeListenerReasonAgedRetry("m-1", target, holder)}
			var nest map[string][]string
			if nested {
				nest = map[string][]string{name: {retry}}
			}
			cfg := r4NativeListenerReasonWindowsWToB(r4ComparisonConfig{}, map[string][]identifierWToBPlannedAttempt{name: planned}, predictions, nest)
			return r4WB1RuleJudge(t, r4WToBForCase("r4/listener-reason/recognized-prefixes-and-opaque", cfg), name, side(0), side(1, reads...))
		}
		reads := subjects("message.created")
		r4WB1RuleExpect(t, "the create's reads, the nested Retry answering its attempt pending", true, judge(true, reads...))
		unpaired := func(what string, res identifierComparisonResult) {
			t.Helper()
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool {
				return strings.Contains(d, "listener-calls-right") && strings.Contains(d, "pairs with no call of the left side")
			}) {
				t.Errorf("%s must fail naming the unpaired read: %v", what, res.Differences)
			}
		}
		unpaired("a read of a receipt's subject, which the Retry's pending answer does not make", judge(true, append(slices.Clone(reads), subjects("message.delivery")[0])...))
		unpaired("the receipt reads where the window names no nested answer", judge(false, append(slices.Clone(reads), subjects("message.delivery")...)...))
	})

	t.Run("resolve-error-comment", func(t *testing.T) {
		const (
			session = "r4-rule-sess"
			target  = "session:" + session
		)
		comment := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Path: "/api/v1/issues/IDRF-1/comments",
			ContentType: "application/json", Body: []byte(`{"body":"rule","delivery":"steer"}`), Credential: credPersonCookie}
		created := wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"})
		receipt := wtobTestEvent(10, "comment.delivery", map[string]any{"comment_id": "c-1", "target": target, "attempt": json.Number("1")})
		w := r4NativeAttemptSet{obs: r4WB1RuleSide(0, map[string]identifierObservedAnswer{
			"comment_create": r4WB1RuleAnswer(0, comment, http.StatusCreated, `{"id":"c-1"}`+"\n"),
		})}
		routed := `{"kind":"session","id":"` + idRefSharedAgentSess + `","state":"routed"}`
		attempted := func(state string) string {
			return `{"kind":"session","id":"` + session + `","state":"attempted","attempts":[{"item_id":"c-1","target":"` + target +
				`","session_id":"` + session + `","state":"` + state + `","kept":false,"attempt":1,"delivery":"steer"}]}`
		}
		// judge is B's answer naming the mention's attempt in state, judged under plan: the hold
		// (r4NativeHoldMentionAnswer) leaves the relay's receipt in B's window and out of the
		// answer's events.
		judge := func(plan identifierWToBPlannedAttempt, state string) identifierComparisonResult {
			b := r4NativeAttemptSet{
				plans:     map[string][]identifierWToBPlannedAttempt{"comment_create": {plan}},
				predicted: map[string]identifierWToBPrediction{"comment_create": r4NativeCommentWritePrediction("c-1", []string{idRefSharedAgentSess}, target, session, plan)},
			}
			b.obs = r4WB1RuleSide(1, map[string]identifierObservedAnswer{
				"comment_create": r4WB1RuleAnswer(1, comment, http.StatusCreated,
					recipients(`{"id":"c-1"`, `{"known":true,"items":[`+routed+`,`+attempted(state)+`],"event_ids":[7]}`), created, receipt),
			})
			return r4WB1RuleJudge(t, r4WToBForCase("r4/delivery-title/resolve-error/ordinary", r4NativeAttemptWToB(t, w, b)), "comment_create", w.obs, b.obs)
		}
		plan := r4NativeCommentAttempt(1, "steer", []string{"aside"})
		r4WB1RuleExpect(t, "the attempt the relay failed for the unadvertised mode, read after its receipt", true, judge(plan, "failed"))
		r4WB1RuleExpect(t, "the attempt read before the relay settled it", false, judge(plan, "pending"))
		r4WB1RuleExpect(t, "the failed attempt under the plan of a pending one", false,
			judge(identifierWToBPlannedAttempt{Attempt: 1, Delivery: "steer", State: "pending"}, "failed"))
	})

	t.Run("role-targets", func(t *testing.T) {
		const role, holder = "r4-rule-role", "r4-rule-holder"
		post := func(kind string) identifierSentRequest {
			return identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/" + kind, Path: "/api/v1/issues/IDRF-1/" + kind,
				ContentType: "application/json", Body: []byte(`{"body":"rule","target":"role:` + role + `"}`), Credential: credPersonCookie}
		}
		// side is side n's observation of answer name, a post of kind minting id: W's bare, B's
		// carrying value, each window adding the post's row beside events.
		side := func(n int, name, kind, id, value string, events ...r4TableRow) r4Observation {
			body := `{"id":"` + id + `"}` + "\n"
			if n == 1 {
				body = recipients(`{"id":"`+id+`"`, value)
			}
			answer := r4WB1RuleAnswer(n, post(kind), http.StatusCreated, body, events...)
			answer.RequestEffects.Tables[kind] = []r4TableRow{wtobFxRow("id="+id, "added", nil, map[string]any{"id": id})}
			return r4WB1RuleSide(n, map[string]identifierObservedAnswer{name: answer})
		}
		attempt := func(item, state, session string) string {
			pinned := ""
			if session != "" {
				pinned = `,"session_id":"` + session + `"`
			}
			return fmt.Sprintf(`{"item_id":%q,"target":"role:%s"%s,"state":%q,"kept":false,"attempt":1,"delivery":"aside"}`, item, role, pinned, state)
		}
		roleItem := func(state, session string, attempts ...string) string {
			item := `{"kind":"role","id":"` + role + `","state":"` + state + `"`
			if session != "" {
				item += `,"session_id":"` + session + `"`
			}
			if len(attempts) > 0 {
				item += `,"attempts":[` + strings.Join(attempts, ",") + `]`
			}
			return item + "}"
		}
		value := func(known bool, events string, items ...string) string {
			return fmt.Sprintf(`{"known":%t,"items":[%s],"event_ids":[%s]}`, known, strings.Join(items, ","), events)
		}
		commentCreated := wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"})
		messageCreated := wtobTestEvent(8, "message.created", map[string]any{"id": "m-1"})
		receipt := wtobTestEvent(9, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("1")})
		commentReceipt := wtobTestEvent(8, "comment.delivery", map[string]any{"comment_id": "c-1", "target": "role:" + role, "attempt": json.Number("1")})
		routed := `{"kind":"session","id":"` + idRefSharedAgentSess + `","state":"routed"}`

		t.Run("holder-bucket-open", func(t *testing.T) {
			judge := func(v string, events ...r4TableRow) identifierComparisonResult {
				cfg := r4NativeBucketOpenWToB(r4ComparisonConfig{}, "IDRF-1", role, holder)
				return r4WB1RuleJudge(t, r4WToBForCase("r4/target-read/holder-bucket-open/ordinary", cfg), "comment",
					side(0, "comment", "comments", "c-1", ""), side(1, "comment", "comments", "c-1", v, events...))
			}
			r4WB1RuleExpect(t, "the seeded holder's unresolved role", true, judge(value(false, "7", roleItem("unknown", holder)), commentCreated))
			r4WB1RuleExpect(t, "a wrong state", false, judge(value(false, "7", roleItem("pending", holder)), commentCreated))
			r4WB1RuleExpect(t, "the role item missing", false, judge(value(false, "7"), commentCreated))
			r4WB1RuleExpect(t, "an extra event of a kind the prediction does not name", false,
				judge(value(false, "7,8", roleItem("unknown", holder)), commentCreated, commentReceipt))
		})

		t.Run("slot-d-read", func(t *testing.T) {
			judge := func(name, v string, events ...r4TableRow) identifierComparisonResult {
				kind, id := "comments", "c-1"
				if name == "message" {
					kind, id = "messages", "m-1"
				}
				plans := r4NativeMentionAndMessagePlans("role:"+role, "aside")
				b := r4NativeAttemptSet{plans: plans, predicted: r4NativeMentionAndMessagePredictions("c-1", "m-1", "role:"+role, plans),
					roleRoutes: r4NativeUnrecordedHolderRoutes(role, holder), obs: side(1, name, kind, id, v, events...)}
				w := r4NativeAttemptSet{obs: side(0, name, kind, id, "")}
				return r4WB1RuleJudge(t, r4WToBForCase("r4/native/slot-d/read/ordinary", r4NativeAttemptWToB(t, w, b)), name, w.obs, b.obs)
			}
			r4WB1RuleExpect(t, "the comment's routed creator and settled mention to no session", true,
				judge("comment", value(false, "7", routed, roleItem("attempted", "", attempt("c-1", "failed", ""))), commentCreated, commentReceipt))
			r4WB1RuleExpect(t, "the message's failed attempt to no session", true,
				judge("message", value(false, "8,9", roleItem("attempted", "", attempt("m-1", "failed", ""))), messageCreated, receipt))
			r4WB1RuleExpect(t, "a mention left pending, as an answer read before the mention sender's settle names it", false,
				judge("comment", value(false, "7", routed, roleItem("attempted", "", attempt("c-1", "pending", ""))), commentCreated))
			r4WB1RuleExpect(t, "a wrong state", false,
				judge("message", value(false, "8,9", roleItem("attempted", "", attempt("m-1", "sent", ""))), messageCreated, receipt))
			r4WB1RuleExpect(t, "an attempt pinned to the claimed holder", false,
				judge("message", value(false, "8,9", roleItem("attempted", holder, attempt("m-1", "failed", holder))), messageCreated, receipt))
			r4WB1RuleExpect(t, "the creator missing", false,
				judge("comment", value(false, "7", roleItem("attempted", "", attempt("c-1", "failed", ""))), commentCreated, commentReceipt))
			r4WB1RuleExpect(t, "the mention's receipt among the answer's events", false,
				judge("comment", value(false, "7,8", routed, roleItem("attempted", "", attempt("c-1", "failed", ""))), commentCreated, commentReceipt))
		})

		// message is a post to the role whose attempt plan the case resolves to the holder, as
		// moved-role-send, slot-d/send and the d27 windows each plan it, judged under cfgOf's
		// configuration of the case's two attempt sets.
		message := func(t *testing.T, caseID, name string, cfgOf func(t *testing.T, w, b r4NativeAttemptSet) r4ComparisonConfig, plan identifierWToBPlannedAttempt) {
			judge := func(v string, events ...r4TableRow) identifierComparisonResult {
				b := r4NativeAttemptSet{obs: side(1, name, "messages", "m-1", v, events...)}
				b.planMessage(name, "m-1", "role:"+role, holder, plan)
				w := r4NativeAttemptSet{obs: side(0, name, "messages", "m-1", "")}
				return r4WB1RuleJudge(t, r4WToBForCase(caseID, cfgOf(t, w, b)), name, w.obs, b.obs)
			}
			settled, other, events := []r4TableRow{messageCreated, receipt}, "pending", "8,9"
			if plan.State == "pending" {
				settled, other, events = []r4TableRow{messageCreated}, "failed", "8"
			}
			r4WB1RuleExpect(t, "the planned attempt to the holder", true, judge(value(true, events, roleItem("attempted", holder, attempt("m-1", plan.State, holder))), settled...))
			r4WB1RuleExpect(t, "a wrong state", false, judge(value(true, events, roleItem("attempted", holder, attempt("m-1", other, holder))), settled...))
			r4WB1RuleExpect(t, "another holder", false, judge(value(true, events, roleItem("attempted", "r4-rule-other", attempt("m-1", plan.State, "r4-rule-other"))), settled...))
			r4WB1RuleExpect(t, "the role item missing", false, judge(value(true, events), settled...))
			r4WB1RuleExpect(t, "an extra event of a kind the prediction does not name", false,
				judge(value(true, events+",10", roleItem("attempted", holder, attempt("m-1", plan.State, holder))), append(slices.Clone(settled), wtobTestEvent(10, "issue.updated", nil))...))
		}
		t.Run("moved-role-send", func(t *testing.T) {
			message(t, "r4/target-read/moved-role-send/dispatch-message-attempt/ordinary", "message", r4NativeAttemptWToB,
				identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending"})
		})
		t.Run("slot-d-send", func(t *testing.T) {
			message(t, "r4/native/slot-d/send/ordinary/dispatch-role-marked-send", "create", r4NativeAttemptWToB,
				identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending"})
		})
		windows := func(_ *testing.T, _, b r4NativeAttemptSet) r4ComparisonConfig {
			return r4NativeListenerReasonWindowsWToB(r4ComparisonConfig{}, b.plans, b.predicted, b.nested)
		}
		for _, name := range []string{"d27-rnk-pref", "d27-rnk-bare", "d27-ms"} {
			t.Run(name, func(t *testing.T) {
				message(t, "r4/listener-reason/recognized-prefixes-and-opaque", "window:"+name, windows, r4NativeListenerReasonRoleAttempt())
			})
		}
	})

	t.Run("outputs-setup", func(t *testing.T) {
		const role = "r4-rule-role"
		cases := []struct {
			name, pattern string
			predicted     identifierWToBPrediction
			event         r4TableRow
			value, wrong  string
		}{
			{"setup:ask", "/api/v1/issues/{key}/asks", r4OutputsAskOpenedPrediction(), wtobTestEvent(7, "ask.opened", map[string]any{"id": "a-1"}),
				`[{"kind":"person","id":"` + idRefPersonEmail + `","state":"inbox"}]`, `[{"kind":"person","id":"bob@example.test","state":"inbox"}]`},
			{"setup:follower", "/api/v2/asks/{id}/followers/{session_id}", r4OutputsFollowerAddedPrediction("ses-f"), wtobTestEvent(7, "ask.follower_added", map[string]any{"ask_id": "a-1"}),
				`[{"kind":"session","id":"ses-f","state":"routed"}]`, `[{"kind":"session","id":"ses-f","state":"subscribed"}]`},
			{"setup:upload", "/api/v1/issues/{key}/artifacts", r4OutputsDocumentPrediction("artifact.created"), wtobTestEvent(7, "artifact.created", nil),
				`[]`, `[{"kind":"session","id":"` + idRefSharedAgentSess + `","state":"routed"}]`},
			{"setup:route", "/api/v1/issues/{key}", wtobPredictEvents(wtobPredictedEventOf("issue.updated")).RoleKept(role), wtobTestEvent(7, "issue.updated", map[string]any{"key": "K-1"}),
				`[{"kind":"role","id":"` + role + `","state":"will_keep"}]`, `[{"kind":"role","id":"` + role + `","state":"pending","session_id":"ses-h"}]`},
		}
		for _, tc := range cases {
			sent := identifierSentRequest{Method: http.MethodPost, Pattern: tc.pattern, Path: strings.NewReplacer("{key}", "K-1", "{id}", "a-1", "{session_id}", "ses-f").Replace(tc.pattern),
				ContentType: "application/json", Body: []byte(`{}`), Credential: credPersonCookie}
			switch tc.name {
			case "setup:route":
				sent.Method = http.MethodPatch
			case "setup:follower":
				sent.Method = http.MethodPut
			}
			w := r4WB1RuleSide(0, map[string]identifierObservedAnswer{tc.name: r4WB1RuleAnswer(0, sent, http.StatusOK, `{"id":"x-1"}`+"\n")})
			judge := func(value string, events ...r4TableRow) identifierComparisonResult {
				cfg := r4WithWToB(r4ComparisonConfig{}, func(c *identifierWToBObservationCase) {
					c.Fixture.Predicted = map[string]identifierWToBPrediction{tc.name: tc.predicted}
					c.Fixture.RoleRoutes = map[string]identifierWToBRoleRoute{"setup:route": {Issue: "K-1", Role: role, Claim: wtobRoleUnclaimed}}
				})
				b := r4WB1RuleSide(1, map[string]identifierObservedAnswer{tc.name: r4WB1RuleAnswer(1, sent, http.StatusOK, recipients(`{"id":"x-1"`, value), events...)})
				return r4WB1RuleJudge(t, r4WToBForCase("r4/outputs/rule", cfg), tc.name, w, b)
			}
			extra := wtobTestEvent(8, "comment.created", map[string]any{"id": "c-9"})
			r4WB1RuleExpect(t, tc.name+" as predicted", true, judge(`{"known":true,"items":`+tc.value+`,"event_ids":[7]}`, tc.event, extra))
			r4WB1RuleExpect(t, tc.name+" another recipient or state", false, judge(`{"known":true,"items":`+tc.wrong+`,"event_ids":[7]}`, tc.event))
			if tc.value != `[]` {
				r4WB1RuleExpect(t, tc.name+" its recipient missing", false, judge(`{"known":true,"items":[],"event_ids":[7]}`, tc.event))
			}
			r4WB1RuleExpect(t, tc.name+" an extra event of a kind the prediction does not name", false,
				judge(`{"known":true,"items":`+tc.value+`,"event_ids":[7,8]}`, tc.event, extra))
		}
	})

	t.Run("broadcast", func(t *testing.T) {
		sent := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/broadcasts", Path: "/api/v1/broadcasts", ContentType: "application/json",
			Body: []byte(`{"body":"rule","delivery":"aside","session_ids":["r4p-bc-ok-0","r4p-bc-no-0"]}`), Credential: credPersonalPerson, IdempotencyKey: "rule-key"}
		const created = `{"id":"bc-1","recipients":[{"session_id":"r4p-bc-ok-0","message":{"id":"m-1"}}]`
		copyCreated := wtobTestEvent(7, "message.created", map[string]any{"id": "m-1"})
		w := r4WB1RuleSide(0, map[string]identifierObservedAnswer{"v0|create": r4WB1RuleAnswer(0, sent, http.StatusCreated, created+"}\n")})
		item := func(state string) string {
			return `{"kind":"session","id":"r4p-bc-ok-0","state":"attempted","attempts":[{"item_id":"m-1","target":"session:r4p-bc-ok-0","session_id":"r4p-bc-ok-0","state":"` + state + `","kept":false,"attempt":1,"delivery":"aside"}]}`
		}
		judge := func(value string, events ...r4TableRow) identifierComparisonResult {
			b := r4WB1RuleSide(1, map[string]identifierObservedAnswer{"v0|create": r4WB1RuleAnswer(1, sent, http.StatusCreated, recipients(created, value), events...)})
			predicted, err := r4PreparedBroadcastPredictions(&b, 1)
			if err != nil {
				t.Fatal(err)
			}
			cfg := r4WithWToB(r4ComparisonConfig{}, func(c *identifierWToBObservationCase) { c.Fixture.Predicted = predicted })
			return r4WB1RuleJudge(t, r4WToBForCase("broadcast-title/v1/fresh-201", cfg), "v0|create", w, b)
		}
		r4WB1RuleExpect(t, "the ok session's pending copy", true, judge(`{"known":true,"items":[`+item("pending")+`],"event_ids":[7]}`, copyCreated))
		r4WB1RuleExpect(t, "the copy already sent", false, judge(`{"known":true,"items":[`+item("sent")+`],"event_ids":[7]}`, copyCreated))
		r4WB1RuleExpect(t, "the copy missing", false, judge(`{"known":true,"items":[],"event_ids":[7]}`, copyCreated))
		r4WB1RuleExpect(t, "an extra event of a kind the prediction does not name", false,
			judge(`{"known":true,"items":[`+item("pending")+`],"event_ids":[7,8]}`, copyCreated, wtobTestEvent(8, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("1")})))
	})

	t.Run("architecture-failure", func(t *testing.T) {
		sent := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/architecture-syncs", Path: "/api/v2/projects/R4AF/architecture-syncs",
			Credential: credPersonalPerson}
		failed := func(id int64, repo string) r4TableRow {
			return wtobTestEvent(id, "architecture.sync_failed", map[string]any{"repo": repo})
		}
		const answer = `{"state":"failed"`
		w := r4WB1RuleSide(0, map[string]identifierObservedAnswer{"sync": r4WB1RuleAnswer(0, sent, http.StatusOK, answer+"}\n")})
		judge := func(name, value string, events ...r4TableRow) identifierComparisonResult {
			b := r4WB1RuleSide(1, map[string]identifierObservedAnswer{"sync": r4WB1RuleAnswer(1, sent, http.StatusOK, recipients(answer, value), events...)})
			cfg := r4PreparedArchFailListCase(name, &b, r4PreparedArchFailEvents(name, "R4AFERR1\rR4AFERR2", false))
			return r4WB1RuleJudge(t, r4WToBForCase("architecture-failure/"+name, cfg), "sync", w, b)
		}
		r4WB1RuleExpect(t, "other-source-event's two failures", true,
			judge("other-source-event", `{"known":true,"items":[],"event_ids":[7,8]}`, failed(7, r4PreparedArchFailRepoA), failed(8, r4PreparedArchFailRepoB)))
		r4WB1RuleExpect(t, "legacy-raw's unchanged failure", true, judge("legacy-raw", `{"known":true,"items":[],"event_ids":[]}`))
		r4WB1RuleExpect(t, "one failure where the case's inputs make two", false,
			judge("other-source-event", `{"known":true,"items":[],"event_ids":[7]}`, failed(7, r4PreparedArchFailRepoA)))
		r4WB1RuleExpect(t, "a session the project's failure does not reach", false,
			judge("null", `{"known":true,"items":[{"kind":"session","id":"ses-x","state":"subscribed"}],"event_ids":[7]}`, failed(7, r4PreparedArchFailRepoA)))
		r4WB1RuleExpect(t, "an extra event of a kind the prediction does not name", false,
			judge("null", `{"known":true,"items":[],"event_ids":[7,8]}`, failed(7, r4PreparedArchFailRepoA), wtobTestEvent(8, "architecture.synced", nil)))
	})

	t.Run("architecture-title", func(t *testing.T) {
		sent := identifierSentRequest{Method: http.MethodPost, Pattern: r4PreparedArchTitleSyncPattern, Path: r4PreparedArchTitleSyncPath, Credential: credPersonalPerson}
		const answer = `{"project":"R4AT","repo":"acme/arch-title","status":"synced"`
		w := r4WB1RuleSide(0, map[string]identifierObservedAnswer{"sync-2": r4WB1RuleAnswer(0, sent, http.StatusOK, answer+"}\n")})
		synced := wtobTestEvent(8, "architecture.synced", nil)
		judge := func(name, value string, events ...r4TableRow) identifierComparisonResult {
			b := r4WB1RuleSide(1, map[string]identifierObservedAnswer{"sync-2": r4WB1RuleAnswer(1, sent, http.StatusOK, recipients(answer, value), events...)})
			return r4WB1RuleJudge(t, r4WToBForCase("architecture-title/"+name, r4PreparedArchTitleWToB(name, nil)), "sync-2", w, b)
		}
		r4WB1RuleExpect(t, "reprojection's second import", true, judge("reprojection", `{"known":true,"items":[],"event_ids":[8]}`, synced))
		r4WB1RuleExpect(t, "same-commit's second sync, which imports nothing", true, judge("same-commit", `{"known":true,"items":[],"event_ids":[]}`))
		r4WB1RuleExpect(t, "an import where the commit is the one already imported", false,
			judge("same-commit", `{"known":true,"items":[],"event_ids":[8]}`, synced))
		r4WB1RuleExpect(t, "the second import's event missing", false, judge("reprojection", `{"known":true,"items":[],"event_ids":[]}`, synced))
		r4WB1RuleExpect(t, "a session the project's import does not reach", false,
			judge("reprojection", `{"known":true,"items":[{"kind":"session","id":"ses-x","state":"subscribed"}],"event_ids":[8]}`, synced))
		r4WB1RuleExpect(t, "an extra event of a kind the prediction does not name", false,
			judge("reprojection", `{"known":true,"items":[],"event_ids":[8,9]}`, synced, wtobTestEvent(9, "architecture.sync_failed", nil)))
	})

	t.Run("listener-reason", func(t *testing.T) {
		const session = "r4-d27-rule"
		sends := map[string]identifierSentRequest{
			"message": {Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages", Path: "/api/v1/issues/IDRF-1/messages",
				ContentType: "application/json", Body: []byte(`{"body":"rule"}`), Credential: credPersonCookie},
			"retry": {Method: http.MethodPost, Pattern: "/api/v1/messages/{id}/deliveries", Path: "/api/v1/messages/m-1/deliveries",
				ContentType: "application/json", Body: []byte(`{}`), Credential: credPersonCookie},
		}
		w := r4WB1RuleSide(0, map[string]identifierObservedAnswer{
			"message": r4WB1RuleAnswer(0, sends["message"], http.StatusCreated, `{"id":"m-1"}`+"\n"),
			"retry":   r4WB1RuleAnswer(0, sends["retry"], http.StatusCreated, `{"id":"m-1"}`+"\n"),
		})
		created := wtobTestEvent(7, "message.created", map[string]any{"id": "m-1"})
		receipt := func(id int64, attempt string) r4TableRow {
			return wtobTestEvent(id, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number(attempt)})
		}
		item := func(attempt int, state string) string {
			return fmt.Sprintf(`{"kind":"session","id":%q,"state":"attempted","attempts":[{"item_id":"m-1","target":%q,"state":%q,"kept":false,"attempt":%d,"delivery":"aside"}]}`,
				session, "session:"+session, state, attempt)
		}
		judgeUnder := func(plans map[string][]identifierWToBPlannedAttempt, name, value string, events ...r4TableRow) identifierComparisonResult {
			b := r4WB1RuleSide(1, map[string]identifierObservedAnswer{name: r4WB1RuleAnswer(1, sends[name], http.StatusCreated, recipients(`{"id":"m-1"`, value), events...)})
			cfg := r4WithWToB(r4ComparisonConfig{}, func(c *identifierWToBObservationCase) {
				c.Fixture.AttemptPlans = plans
				c.Fixture.Predicted = map[string]identifierWToBPrediction{
					"message": r4NativeMessageWritePrediction("m-1", true, "session:"+session, "", plans["message"]...),
					"retry":   r4NativeMessageWritePrediction("m-1", false, "session:"+session, "", plans["retry"]...),
				}
			})
			return r4WB1RuleJudge(t, r4WToBForCase("r4/listener-reason/rule", cfg), name, w, b)
		}
		judge := func(name, value string, events ...r4TableRow) identifierComparisonResult {
			return judgeUnder(r4NativeListenerReasonPlans(), name, value, events...)
		}
		r4WB1RuleExpect(t, "the message's attempt 1 the relay tries again", true, judge("message", `{"known":true,"items":[`+item(1, "pending")+`],"event_ids":[7]}`, created))
		r4WB1RuleExpect(t, "the Retry's attempt 2 the relay tries again, which names nobody", true, judge("retry", `{"known":true,"items":[],"event_ids":[]}`))
		failed := map[string][]identifierWToBPlannedAttempt{"message": {{Attempt: 1, Delivery: "aside", State: "failed"}}, "retry": {{Attempt: 2, Delivery: "aside", State: "failed"}}}
		wtobV3ExpectNamed(t, "B's pending attempt 1 under the plan of a failed one", "B's window appended 0 events of message.delivery{attempt=1,message_id=m-1}, where the case predicts 1",
			judgeUnder(failed, "message", `{"known":true,"items":[`+item(1, "pending")+`],"event_ids":[7]}`, created))
		wtobV3ExpectNamed(t, "B's pending attempt 2 under the plan of a failed one", "B's window appended 0 events of message.delivery{attempt=2,message_id=m-1}, where the case predicts 1",
			judgeUnder(failed, "retry", `{"known":true,"items":[],"event_ids":[]}`))
		r4WB1RuleExpect(t, "the message's attempt failed with its receipt", false, judge("message", `{"known":true,"items":[`+item(1, "failed")+`],"event_ids":[7,8]}`, created, receipt(8, "1")))
		r4WB1RuleExpect(t, "a message queued where the reason refuses it", false,
			judge("message", `{"known":true,"items":[`+item(1, "queued")+`],"event_ids":[7,8]}`, created, receipt(8, "1")))
		r4WB1RuleExpect(t, "the Retry's pending attempt named, where the Retry appended no event", false,
			judge("retry", `{"known":true,"items":[`+item(2, "pending")+`],"event_ids":[]}`))
		r4WB1RuleExpect(t, "an extra event of a kind the prediction does not name", false,
			judge("message", `{"known":true,"items":[`+item(1, "pending")+`],"event_ids":[7,9]}`, created, wtobTestEvent(9, "comment.created", map[string]any{"id": "c-9"})))
	})

	t.Run("outage-retry", func(t *testing.T) {
		const session = "r4-d04-seed-clean"
		sent := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/messages/{id}/deliveries", Path: "/api/v1/messages/m-1/deliveries",
			ContentType: "application/json", Body: []byte(`{}`), Credential: credPersonCookie}
		w := r4WB1RuleSide(0, map[string]identifierObservedAnswer{"send_retry": r4WB1RuleAnswer(0, sent, http.StatusCreated, `{"id":"m-1"}`+"\n")})
		receipt := wtobTestEvent(8, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("2")})
		item := func(state string) string {
			return fmt.Sprintf(`{"kind":"session","id":%q,"state":"attempted","attempts":[{"item_id":"m-1","target":%q,"session_id":%q,"state":%q,"kept":false,"attempt":2,"delivery":"aside"}]}`,
				session, "session:"+session, session, state)
		}
		judge := func(outage, stubbed bool, value string, events ...r4TableRow) identifierComparisonResult {
			plans, retry := r4NativeOutageRetry("m-1", session, 2, outage, stubbed)
			cfg := r4NativeOutageWToB(r4ComparisonConfig{}, map[string][]identifierWToBPlannedAttempt{"send_retry": plans},
				map[string]identifierWToBPrediction{"send_retry": retry}, stubbed)
			b := r4WB1RuleSide(1, map[string]identifierObservedAnswer{"send_retry": r4WB1RuleAnswer(1, sent, http.StatusCreated, recipients(`{"id":"m-1"`, value), events...)})
			return r4WB1RuleJudge(t, r4WToBForCase("r4/client-target/outage-503", cfg), "send_retry", w, b)
		}
		r4WB1RuleExpect(t, "a stubbed status's unknown audience", true, judge(false, true, `{"known":false,"items":[`+item("failed")+`],"event_ids":[8]}`, receipt))
		r4WB1RuleExpect(t, "the outage's attempt the relay tries again, which names nobody", true, judge(true, false, `{"known":true,"items":[],"event_ids":[]}`))
		r4WB1RuleExpect(t, "the malformed answer's failed attempt", true, judge(false, false, `{"known":true,"items":[`+item("failed")+`],"event_ids":[8]}`, receipt))
		wtobV3ExpectNamed(t, "B's pending outage attempt under the plan of a failed one", "B's window appended 0 events of message.delivery{attempt=2,message_id=m-1}, where the case predicts 1",
			judge(false, false, `{"known":true,"items":[],"event_ids":[]}`))
		r4WB1RuleExpect(t, "the outage's attempt failed with its receipt", false, judge(true, false, `{"known":true,"items":[`+item("failed")+`],"event_ids":[8]}`, receipt))
		r4WB1RuleExpect(t, "the attempt sent where the stub fails it", false, judge(false, false, `{"known":true,"items":[`+item("sent")+`],"event_ids":[8]}`, receipt))
		r4WB1RuleExpect(t, "the outage's pending attempt named, where the Retry appended no event", false,
			judge(true, false, `{"known":true,"items":[`+item("pending")+`],"event_ids":[]}`))
		r4WB1RuleExpect(t, "an extra event of a kind the prediction does not name", false,
			judge(true, false, `{"known":true,"items":[],"event_ids":[9]}`, wtobTestEvent(9, "message.created", map[string]any{"id": "m-1"})))
	})
}

// TestIdentifierR4RelayGiveUpDrivesReadTheHeadsSchema runs, on a database of the head's schema, the
// waits and the drive R4 cases take where B's relay tries a send again. On a B-shaped fixture,
// attempts whose intents wait for a later try after one failed try, the waits the cases took before
// (the stored error at once, an unclaimed attempt) find nothing, and the role holder wait reads the
// attempt as waiting. With a stand-in for the relay's past-bound pass, the drive gives up its own
// attempt alone and gives the row back its commit time, waits for the resend a case counts, and
// fails by name where the relay tried the attempt more often than the case observes or settled it
// first; awaitFailed returns once the relay fails the attempt and names another settled state.
func TestIdentifierR4RelayGiveUpDrivesReadTheHeadsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	const message = "0195d1a0-3242-7000-8000-00000000b901"
	exec(`insert into messages (id, target, body, author) values ($1, 'session:s1', 'b', '{"kind":"system","id":"t"}')`, message)
	exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at)
		select $1, n, 'aside', 's1', 'pending', now() from generate_series(1, 3) n`, message)
	// recordIntentRetry's writes after one failed try of each attempt (api/relay_intent.go:420-445
	// at B d00d0711).
	exec(`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, attempt_count, last_error, next_attempt_at)
		select 'message', $1, 'session:s1', n, 's1', 'direct', 'aside', 'k' || n, 1, 'envoy listener: try ' || n, now() + interval '1 hour'
		from generate_series(1, 3) n`, message)
	intent := func(attempt int64) (string, time.Time) {
		t.Helper()
		var state string
		var created time.Time
		if err := database.Pool.QueryRow(ctx, `select state, created_at from delivery_intents where post_id = $1 and attempt = $2`, message, attempt).Scan(&state, &created); err != nil {
			t.Fatalf("read attempt %d's intent: %v", attempt, err)
		}
		return state, created
	}
	committed := map[int64]time.Time{}
	for _, n := range []int64{1, 2, 3} {
		_, committed[n] = intent(n)
	}

	var stored, unclaimed, waits bool
	if err := database.Pool.QueryRow(ctx, `select error is not null, claimed_at is null from message_deliveries where message_id = $1 and attempt = 1`, message).Scan(&stored, &unclaimed); err != nil {
		t.Fatalf("read attempt 1: %v", err)
	}
	if stored || unclaimed {
		t.Errorf("the B-shaped fixture's retried attempt gives the waits the cases took before what they waited for: error=%t unclaimed=%t", stored, unclaimed)
	}
	if err := database.Pool.QueryRow(ctx, r4NativeRoleHolderWaitSQL(t, database.Pool), message).Scan(&waits); err != nil || !waits {
		t.Errorf("the role holder wait reads B's attempt waiting for its next try as a send under way: waits=%t, %v", waits, err)
	}

	// relay stands in for the relay's past-bound pass: it settles failed each pending intent whose
	// commit lies IntentMaxRetryAge or more back (loadDuePassIntents and settlePastBoundIntent,
	// outbox/intents.go:543-566 and api/relay_intent.go:385-418 at B d00d0711).
	relayCtx, stopRelay := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for relayCtx.Err() == nil {
			_, _ = database.Pool.Exec(relayCtx, `update delivery_intents set state = 'failed', settled_at = now(), next_attempt_at = null
				where state = 'pending' and created_at <= now() - make_interval(secs => $1)`, model.IntentMaxRetryAge.Seconds())
			time.Sleep(r4NativeRelayPoll)
		}
	}()
	defer func() { stopRelay(); <-stopped }()

	if err := (r4NativeGiveUp{messageID: message, attempt: 1, minTries: 1}).drive(ctx, database.Pool, time.Second); err != nil {
		t.Errorf("the drive of B's retried attempt 1: %v", err)
	}
	if state, created := intent(1); state != "failed" || !created.Equal(committed[1]) {
		t.Errorf("the drive left attempt 1's intent %s committed at %s, where the relay fails it and B committed it at %s", state, created, committed[1])
	}
	for _, n := range []int64{2, 3} {
		if state, created := intent(n); state != "pending" || !created.Equal(committed[n]) {
			t.Errorf("the drive of attempt 1 moved attempt %d's intent: %s committed at %s", n, state, created)
		}
	}
	if err := (r4NativeGiveUp{messageID: message, attempt: 1, minTries: 1}).drive(ctx, database.Pool, time.Second); err == nil || !strings.Contains(err.Error(), "settled message "+message+" attempt 1 failed") {
		t.Errorf("a drive of an attempt the relay settled first must fail naming it: %v", err)
	}

	if err := (r4NativeGiveUp{messageID: message, attempt: 2, minTries: r4NativeResendTries}).drive(ctx, database.Pool, 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "recorded 1 failed tries") {
		t.Errorf("a drive that counts a resend gave up attempt 2 after one failed try: %v", err)
	}
	if state, created := intent(2); state != "pending" || !created.Equal(committed[2]) {
		t.Errorf("a drive that waited for a resend moved attempt 2's intent: %s committed at %s", state, created)
	}

	exec(`update delivery_intents set attempt_count = 2 where post_id = $1 and attempt = 3`, message)
	if err := (r4NativeGiveUp{messageID: message, attempt: 3, minTries: 1, maxTries: 1}).drive(ctx, database.Pool, time.Second); err == nil || !strings.Contains(err.Error(), "tried message "+message+" attempt 3 2 times") {
		t.Errorf("a drive of the observed try alone must fail naming the relay's later try: %v", err)
	}
	if state, created := intent(3); state != "pending" || !created.Equal(committed[3]) {
		t.Errorf("a drive of the observed try alone moved attempt 3's intent after a later try: %s committed at %s", state, created)
	}

	exec(`update delivery_intents set created_at = created_at - make_interval(secs => $2) where post_id = $1 and attempt = 2`, message, model.IntentMaxRetryAge.Seconds())
	if err := (r4NativeGiveUp{messageID: message, attempt: 2}).awaitFailed(ctx, database.Pool); err != nil {
		t.Errorf("awaitFailed on the attempt the relay fails: %v", err)
	}
	exec(`update delivery_intents set state = 'refused', settled_at = now(), next_attempt_at = null where post_id = $1 and attempt = 3`, message)
	if err := (r4NativeGiveUp{messageID: message, attempt: 3}).awaitFailed(ctx, database.Pool); err == nil || !strings.Contains(err.Error(), "attempt 3 refused") {
		t.Errorf("awaitFailed must fail naming a settle the case's inputs do not give: %v", err)
	}
}

func r4NativeOpenKV(t *testing.T, js natsgo.JetStreamContext, bucket string) natsgo.KeyValue {
	t.Helper()
	kv, err := js.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open KV bucket %s: %v", bucket, err)
	}
	return kv
}

func r4NativePutKVJSON(t *testing.T, js natsgo.JetStreamContext, bucket, key string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal KV %s/%s: %v", bucket, key, err)
	}
	kv := r4NativeOpenKV(t, js, bucket)
	if _, err := kv.Put(key, raw); err != nil {
		t.Fatalf("put KV %s/%s: %v", bucket, key, err)
	}
}

func r4NativeGetKVBytes(t *testing.T, js natsgo.JetStreamContext, bucket, key string) []byte {
	t.Helper()
	kv := r4NativeOpenKV(t, js, bucket)
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("get KV %s/%s: %v", bucket, key, err)
	}
	return bytes.Clone(entry.Value())
}

func r4NativeSeedLiveSessionKV(t *testing.T, js natsgo.JetStreamContext, sid, title string, caps []string) {
	t.Helper()
	if caps == nil {
		caps = []string{"aside"}
	}
	r4NativePutKVJSON(t, js, "envoy_sessions", sid, map[string]any{
		"session_id":   sid,
		"port":         0,
		"machine_id":   "r4-seed-machine",
		"dir":          "/work/seeded",
		"title":        title,
		"capabilities": caps,
		"updated_at":   time.Now().UnixMilli(),
		"projects":     []string{},
	})
}

// r4NativeCreateIssue creates an issue titled title on stack, inside an R4 window of its own, failing
// t by the step's name where Dispatch answers other than 201, and records the answer whole for its
// case's comparison of setup answers (r4NativeRecordHelper).
func r4NativeCreateIssue(t *testing.T, stack *identifierRoleStack, title string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   title,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	step := "create issue " + title
	ans, observed := r4NativeSetupSend(t, stack, step, http.StatusCreated, identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/issues",
		Body:       string(body),
		Credential: credPersonalPerson,
		UserAgent:  stack.nextUserAgent("r4-create-issue-" + stack.Role),
	})
	r4NativeRecordHelper(t, stack, step, observed, nil, r4NativeIssueCreatedPrediction())
	var out struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Key == "" {
		t.Fatalf("%s decode created issue: err=%v", stack.Role, err)
	}
	return out.Key
}

func r4NativeCreateProjectDoc(t *testing.T, stack *identifierRoleStack, name, content string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"name":    name,
		"content": content,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/projects/" + idRefProjectKey + "/artifacts",
		Body:       string(body),
		Credential: credPersonalPerson,
		UserAgent:  stack.nextUserAgent("r4-create-doc-" + stack.Role),
	})
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create project doc: status=%d body=%s", stack.Role, ans.status, string(ans.body))
	}
	var out struct {
		ID       string `json:"id"`
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil {
		t.Fatalf("%s decode project doc: %v", stack.Role, err)
	}
	id := out.ID
	if id == "" {
		id = out.Artifact.ID
	}
	if id == "" {
		t.Fatalf("%s create project doc returned empty id", stack.Role)
	}
	return id
}

func r4NativeJSONErrorField(t *testing.T, body []byte) (code, errMsg string) {
	t.Helper()
	var parsed struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	return parsed.Code, parsed.Error
}

func r4NativeAssertNoLeakOnH(t *testing.T, caseID string, body []byte, hdr http.Header, logLines []string, tokens []identifierSideTokenPair, exceptions []identifierStructuredException) {
	t.Helper()
	findings := scanIdentifierLeaks(body, hdr, logLines, identifierLeakScanConfig{
		CaseID:               caseID,
		Tokens:               tokens,
		StructuredExceptions: exceptions,
	})
	if len(findings) != 0 {
		t.Errorf("%s: layered R4 leak scan failed: %s", caseID, formatLeakFindingsSummary(findings))
	}
}

// r4NativeWaitUntil asks cond every 50 ms until it holds, and fails the test once within has passed.
// Its conditions read the measured server's database, its listener or its logs
// (testwait.UntilPolling).
func r4NativeWaitUntil(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	if !testwait.UntilPolling(t, 50*time.Millisecond, what+", or "+within.String()+" to pass", func() (bool, bool) {
		held := cond()
		return held, held || !time.Now().Before(deadline)
	}) {
		t.Fatalf("timed out after %s waiting for %s", within, what)
	}
}

type r4NativeEphemeralOpts struct {
	Role              string
	Input             identifierRoleInput
	Rig               *identifierSharedRig
	DatabaseURL       string
	NATSURL           string
	ListenerNATSURL   string
	DispatchNATSURL   string
	NoListener        bool
	CustomEnvoyURL    string
	CustomGitHubURL   string
	ExtraEnv          map[string]string
	WithoutEnv        []string
	SkipSeedProject   bool
	StartListenerOnly bool
	// Background names the idle duties (identifierIdleDuties) whose passes the case drives itself,
	// whose leases the stack leaves free; ExtraEnv sets their schedule.
	Background []string
	// GitHubFrontCloses closes the process's connection to its GitHub front after each answer
	// (identifierExternalProbes.GitHubFrontCloses), for a case whose stand-in drops a connection.
	GitHubFrontCloses bool
}

type r4NativeEphemeralStack struct {
	Stack         *identifierRoleStack
	NATSServer    *testnats.Server
	DirectNATSURL string
	ListenerProxy *r4NativeFaultProxy
	// What launch starts the stack's Dispatch process with.
	env          map[string]string
	dispatchNATS string
	without      []string
}

func (e *r4NativeEphemeralStack) stop(t *testing.T) {
	t.Helper()
	if e == nil {
		return
	}
	if s := e.Stack; s != nil {
		s.stop(t)
	}
	if e.ListenerProxy != nil {
		e.ListenerProxy.Close()
	}
}

// r4NativeFaultProxy sits between Dispatch and a native listener so a subcase can
// inject deterministic outage statuses, opaque reasons, or gate/hold specific reads.
// While an intercept is set, the stack's delivery attempts are held as the case shapes them
// (r4HoldEffects). It keeps the answer of each send it forwards (listenerProxyCall.Answer), and for
// each call whether the case's stub answered it in place of the listener (stubbed).
type r4NativeFaultProxy struct {
	server    *httptest.Server
	target    *url.URL
	mu        sync.Mutex
	intercept func(w http.ResponseWriter, r *http.Request) (handled bool)
	calls     []listenerProxyCall
	stubbed   []bool
	pool      *pgxpool.Pool
	release   func()
}

func r4NativeNewFaultProxy(t *testing.T, targetURL string) *r4NativeFaultProxy {
	t.Helper()
	var parsed *url.URL
	var rp *httputil.ReverseProxy
	if targetURL != "" {
		var err error
		parsed, err = url.Parse(targetURL)
		if err != nil {
			t.Fatalf("parse fault proxy target %s: %v", targetURL, err)
		}
		rp = httputil.NewSingleHostReverseProxy(parsed)
	}
	fp := &r4NativeFaultProxy{target: parsed}
	fp.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fp.mu.Lock()
		fn := fp.intercept
		fp.mu.Unlock()
		if fn != nil {
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			if fn(rec, r) {
				fp.mu.Lock()
				fp.calls = append(fp.calls, listenerProxyCall{Method: r.Method, Path: r.URL.Path, Status: rec.status})
				fp.stubbed = append(fp.stubbed, true)
				fp.mu.Unlock()
				return
			}
		}
		if rp == nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			rec.body = &bytes.Buffer{}
		}
		rp.ServeHTTP(rec, r)
		call := listenerProxyCall{Method: r.Method, Path: r.URL.Path, Status: rec.status}
		if rec.body != nil {
			call.Answer = rec.body.Bytes()
		}
		fp.mu.Lock()
		fp.calls = append(fp.calls, call)
		fp.stubbed = append(fp.stubbed, false)
		fp.mu.Unlock()
	}))
	t.Cleanup(fp.server.Close)
	return fp
}

func (fp *r4NativeFaultProxy) URL() string { return fp.server.URL }
func (fp *r4NativeFaultProxy) Close()      { fp.server.Close() }

func (fp *r4NativeFaultProxy) SetIntercept(fn func(w http.ResponseWriter, r *http.Request) bool) {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	fp.intercept = fn
	switch {
	case fn != nil && fp.release == nil && fp.pool != nil:
		fp.release = r4HoldEffects(fp.pool, r4HeldDeliveries)
	case fn == nil && fp.release != nil:
		fp.release()
		fp.release = nil
	}
}

func (fp *r4NativeFaultProxy) Calls() []listenerProxyCall {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return slices.Clone(fp.calls)
}

// StubbedInterestReads reports whether, among the calls from the from-th on, the stack read some
// subject's interests and the case's stub answered every such read in place of the listener: the
// stack's own setup made its interest reads fail (WB-1's identifierWToBFixture.InterestReadsFailed).
func (fp *r4NativeFaultProxy) StubbedInterestReads(from int) bool {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	reads := 0
	for i := from; i < len(fp.calls); i++ {
		if fp.calls[i].Method != http.MethodGet || !strings.HasPrefix(fp.calls[i].Path, "/v1/interests/") {
			continue
		}
		if !fp.stubbed[i] {
			return false
		}
		reads++
	}
	return reads > 0
}

// r4StartGitHubFront is the GitHub an R4 stack's process calls: a proxy in front of standIn, the
// stand-in that answers, which logs each call on probes as the role stack's stand-in logs its own
// (startIdentifierGitHubStandIn), counted on GitHubRequests as it arrives and logged once answered,
// and whose host is the stack's GitHub endpoint (effectEndpoints, GitHubURL). Each logged call keeps
// the time the front received it, which witnesses the clock values the call carries.
// The stand-in receives each call as the process sent it, its Host the front's, so a URL it builds
// from the request's Host leads back through the front, and each over a connection of its own,
// which no transport retries. A call whose connection the stand-in drops has the process's dropped
// too, logged with status 0 as the listener proxy logs a cut; a front that closes each connection
// after its answer (GitHubFrontCloses) leaves the process's transport no reused connection on
// which to send that call again.
func r4StartGitHubFront(t *testing.T, probes *identifierExternalProbes, standIn string) string {
	t.Helper()
	probes.GitHubRequests = new(atomic.Int64)
	probes.GitHubURL = r4ServeGitHubFront(t, standIn, func() *identifierExternalProbes { return probes })
	return probes.GitHubURL
}

// r4ServeGitHubFront serves the front r4StartGitHubFront describes in front of standIn, logging
// each call on the probes probesOf answers as the call arrives, a token mint's with the token and
// the expiry its answer carried (githubProxyCall.Answered, Expires), which the call log holds no
// other way, and each with the process's connection it arrived on (githubProxyCall.Connection),
// which only the front sees: the stand-in reads each call on a connection of the front's own. A
// call that arrives while it answers none is refused with 502, so no process's call goes unlogged.
// The front is one of r4GitHubFronts while it serves.
func r4ServeGitHubFront(t *testing.T, standIn string, probesOf func() *identifierExternalProbes) string {
	t.Helper()
	target, err := url.Parse(standIn)
	if err != nil {
		t.Fatalf("parse GitHub stand-in %s: %v", standIn, err)
	}
	forward := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
		},
		Transport: identifierOneConnectionEach{},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			if rec, ok := w.(*statusRecorder); ok {
				if conn, _, err := http.NewResponseController(rec).Hijack(); err == nil {
					rec.status = 0
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received := time.Now()
		conn := r.Context().Value(r4FrontConnKey{}).(*r4FrontConn)
		connection := identifierCallConnection{Remote: conn.remote, Request: conn.read.Add(1), Received: received,
			Digest: sha256HexString(r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization"))}
		probes := probesOf()
		if probes == nil {
			http.Error(w, "no stack of the case runs on this GitHub front", http.StatusBadGateway)
			return
		}
		if probes.GitHubFrontCloses {
			w.Header().Set("Connection", "close")
		}
		request := captureIdentifierHTTPRequest(r)
		request.ReceivedAt = received
		probes.GitHubRequests.Add(1)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		target := map[string]any{"method": r.Method, "escaped_path": r.URL.EscapedPath(), "raw_query": []byte(r.URL.RawQuery)}
		mint, grant := identifierInstallationMint.matches(target), identifierInstallationGrant.matches(target)
		if mint || grant {
			rec.body = &bytes.Buffer{}
		}
		defer func() {
			call := githubProxyCall{
				Method: r.Method, Path: r.URL.Path, BodySHA256: request.BodySHA256, Status: rec.status, Request: identifierEffectRequest(request),
				Connection: connection,
			}
			var minted struct {
				Token     string `json:"token"`
				ExpiresAt string `json:"expires_at"`
			}
			if mint && json.Unmarshal(rec.body.Bytes(), &minted) == nil {
				call.Answered = minted.Token
				call.Expires, _ = time.Parse(time.RFC3339, minted.ExpiresAt)
			}
			var granted struct {
				ID int64 `json:"id"`
			}
			if grant && json.Unmarshal(rec.body.Bytes(), &granted) == nil {
				call.Granted = granted.ID
			}
			probes.recordGitHubCall(call)
		}()
		forward.ServeHTTP(rec, r)
	}))
	server.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, r4FrontConnKey{}, &r4FrontConn{remote: c.RemoteAddr().String()})
	}
	server.Start()
	r4GitHubFrontsMu.Lock()
	r4GitHubFronts[server.URL] = true
	r4GitHubFrontsMu.Unlock()
	t.Cleanup(func() {
		server.Close()
		r4GitHubFrontsMu.Lock()
		delete(r4GitHubFronts, server.URL)
		r4GitHubFrontsMu.Unlock()
	})
	return server.URL
}

// r4FrontConn is a connection a GitHub front accepted: the client's address and how many requests
// the front has read on it.
type r4FrontConn struct {
	remote string
	read   atomic.Int64
}

type r4FrontConnKey struct{}

var (
	r4GitHubFrontsMu sync.Mutex
	// r4GitHubFronts is the URL of every R4 GitHub front that serves: a stack's process writes its
	// own front's into the texts it stores, so a text that holds another front's is another stack's
	// (r4NativeFrontText).
	r4GitHubFronts = map[string]bool{}
)

// r4OtherGitHubFronts is every R4 GitHub front that serves but own, in order.
func r4OtherGitHubFronts(own string) []string {
	r4GitHubFrontsMu.Lock()
	defer r4GitHubFrontsMu.Unlock()
	var others []string
	for front := range r4GitHubFronts {
		if front != own {
			others = append(others, front)
		}
	}
	slices.Sort(others)
	return others
}

// r4CaseGitHubFront is the one GitHub front every prepared stack of a case that calls one stand-in
// reaches: Dispatch writes the base it calls into texts it stores (a failed read's error), so each
// side, and a probe stack whose text seeds a prior, calls one address. A case runs its stacks of one
// stand-in one at a time, so the front logs each call on the probes of the newest of them still
// running (enter).
type r4CaseGitHubFront struct {
	url     string
	mu      sync.Mutex
	running []*identifierExternalProbes
}

var (
	r4CaseGitHubFrontsMu sync.Mutex
	r4CaseGitHubFronts   = map[string]*r4CaseGitHubFront{}
)

// r4CaseGitHubFrontOf is the case front of standIn, started under t, the case whose first stack of
// that stand-in asks for it, and gone with t.
func r4CaseGitHubFrontOf(t *testing.T, standIn string) *r4CaseGitHubFront {
	t.Helper()
	r4CaseGitHubFrontsMu.Lock()
	defer r4CaseGitHubFrontsMu.Unlock()
	if front, ok := r4CaseGitHubFronts[standIn]; ok {
		return front
	}
	front := &r4CaseGitHubFront{}
	front.url = r4ServeGitHubFront(t, standIn, front.current)
	r4CaseGitHubFronts[standIn] = front
	t.Cleanup(func() {
		r4CaseGitHubFrontsMu.Lock()
		defer r4CaseGitHubFrontsMu.Unlock()
		delete(r4CaseGitHubFronts, standIn)
	})
	return front
}

func (f *r4CaseGitHubFront) current() *identifierExternalProbes {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.running) == 0 {
		return nil
	}
	return f.running[len(f.running)-1]
}

// enter makes probes, a stack's, the front's GitHub endpoint and the probes it logs each later
// call on until leave, unless a stack that entered later still runs.
func (f *r4CaseGitHubFront) enter(probes *identifierExternalProbes) (leave func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	probes.GitHubRequests, probes.GitHubURL = new(atomic.Int64), f.url
	f.running = append(f.running, probes)
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.running = slices.DeleteFunc(f.running, func(p *identifierExternalProbes) bool { return p == probes })
	}
}

// r4StackEnv is the settings an R4 stack's process starts with: base, the role stacks' background
// schedule over it (identifierQuietBackground), so that no loop a setting stops runs inside a
// case's window, and each of own over both in turn, the case's own settings among them, which give
// each pass the case drives its schedule.
func r4StackEnv(base map[string]string, own ...map[string]string) map[string]string {
	env := maps.Clone(base)
	maps.Copy(env, identifierQuietBackground())
	for _, settings := range own {
		maps.Copy(env, settings)
	}
	return env
}

// r4AwaitRateReading waits, as a role stack's start waits for its App's (awaitGitHubStartReading),
// until proc, just started with a GitHub App, has logged the App's first rate reading, which reads
// GitHub at once as the process starts (runRateReading), takes no lease and no setting stops. A
// reading a case's stand-in answers with an App hold is that case's own, so no hold is refused here
// as a role stack's start refuses one.
func r4AwaitRateReading(t *testing.T, role string, proc *dispatchProcess) {
	t.Helper()
	r4PreparedPoll(t, role+" App's first rate reading", 30*time.Second, func() (string, bool) {
		lines := strings.Count(proc.Output.String(), `"msg":"`+githubrate.Msg+`"`)
		return fmt.Sprintf("rate reading lines=%d", lines), lines > 0
	})
}

func r4NativeStartEphemeralStack(t *testing.T, opts r4NativeEphemeralOpts) *r4NativeEphemeralStack {
	t.Helper()
	dbURL := opts.DatabaseURL
	if dbURL == "" {
		dbURL = storetest.Empty(t)
	}
	var natsSrv *testnats.Server
	directNATS := opts.NATSURL
	if directNATS == "" {
		natsSrv, directNATS = testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
	}
	nc, err := natsgo.Connect(directNATS)
	if err != nil {
		t.Fatalf("%s connect NATS: %v", opts.Role, err)
	}
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("%s jetstream: %v", opts.Role, err)
	}

	var listenerNATSProxy *identifierNATSProxy
	listenerNATS := opts.ListenerNATSURL
	if listenerNATS == "" {
		listenerNATSProxy = newIdentifierNATSProxy(t, directNATS)
		listenerNATS = listenerNATSProxy.URL()
	}
	dispatchNATS := opts.DispatchNATSURL
	if dispatchNATS == "" {
		dispatchNATS = directNATS
	}

	var listener *nativeListenerProcess
	var faultProxy *r4NativeFaultProxy
	var listenerProxy *identifierListenerProxy
	envoyURL := opts.CustomEnvoyURL
	if !opts.NoListener && envoyURL == "" {
		listener = startNativeListenerProcess(t, opts.Role, opts.Input, listenerNATS, opts.Rig)
		faultProxy = r4NativeNewFaultProxy(t, listener.url(""))
		listenerProxy = startIdentifierListenerProxy(t, faultProxy.URL())
		envoyURL = listenerProxy.URL()
	}

	probes := &identifierExternalProbes{
		ListenerProxy:    listenerProxy,
		ListenerNATS:     listenerNATSProxy,
		Broker:           opts.Rig.broker,
		BrokerFront:      startIdentifierBrokerFront(t, opts.Rig.broker),
		AgentStreamStops: new(atomic.Int64),
		NATSConn:         nc,
		NATSJetStream:    js,
	}
	standIn := opts.CustomGitHubURL
	if standIn == "" {
		standIn = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}})
	}
	probes.GitHubFrontCloses = opts.GitHubFrontCloses
	r4StartGitHubFront(t, probes, standIn)

	// Every stack has a blob store of its own, so one bucket name serves them all, and the blob
	// calls of two stacks name one bucket in their paths.
	blobStore := filestest.NewS3Server(t, idRefBlobBucket)
	probes.BlobStore, probes.BlobBucket = blobStore, idRefBlobBucket
	probes.BlobProxy = startIdentifierBlobProxy(t, *blobStore.Config().BaseEndpoint)
	noneAWS := filepath.Join(t.TempDir(), "aws-none")

	env := r4StackEnv(map[string]string{
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_SERVER_URL":                       idRefCanonicalOrigin,
		"DISPATCH_SIGNIN_ISSUER":                    opts.Rig.issuerURL,
		"DISPATCH_SIGNIN_CLIENT_ID":                 opts.Rig.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":             opts.Rig.clientSecret,
		"DISPATCH_SIGNIN_GROUP":                     idRefPersonGroup,
		"DISPATCH_AGENT_SECRETS_URL":                probes.BrokerFront.URL(),
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": opts.Rig.brokerAccountFile,
		"DISPATCH_APP_CLIENT_ID":                    idRefGitHubAppClientID,
		"DISPATCH_APP_PEM_B64":                      opts.Rig.githubPEM,
		"DISPATCH_GITHUB_API_BASE":                  probes.GitHubURL,
		"DISPATCH_FILE_STORE_BUCKET":                idRefBlobBucket,
		"DISPATCH_TEST_EMBEDDER_OFF":                "1",
		"AWS_ENDPOINT_URL_S3":                       probes.BlobProxy.URL(),
		"AWS_REGION":                                "us-east-1",
		"AWS_ACCESS_KEY_ID":                         "test",
		"AWS_SECRET_ACCESS_KEY":                     idRefS3Secret,
		"AWS_CONFIG_FILE":                           noneAWS,
		"AWS_SHARED_CREDENTIALS_FILE":               noneAWS,
		"AWS_EC2_METADATA_DISABLED":                 "true",
	})
	if envoyURL != "" {
		env["ENVOY_URL"] = envoyURL
		env["ENVOY_ACCOUNT_TOKEN_FILE"] = opts.Rig.listenerTokenFile
	}
	maps.Copy(env, opts.ExtraEnv)

	eph := &r4NativeEphemeralStack{
		Stack: &identifierRoleStack{
			Role:        opts.Role,
			Input:       opts.Input,
			Rig:         opts.Rig,
			DatabaseURL: dbURL,
			NATSServer:  natsSrv,
			NATSURL:     directNATS,
			Listener:    listener,
			Probes:      probes,
		},
		NATSServer:    natsSrv,
		DirectNATSURL: directNATS,
		ListenerProxy: faultProxy,
		env:           env,
		dispatchNATS:  dispatchNATS,
		without:       append([]string{"DISPATCH_IDENTITY_HEADER_TRUSTED"}, opts.WithoutEnv...),
	}
	stack := eph.Stack
	if opts.NoListener && opts.CustomEnvoyURL != "" && r4NativeEnvoyRefuses(opts.CustomEnvoyURL) {
		r4NativeRefusedEnvoys.Store(stack, true)
		t.Cleanup(func() { r4NativeRefusedEnvoys.Delete(stack) })
	}
	eph.launch(t)

	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("%s open pgxpool: %v", opts.Role, err)
	}
	t.Cleanup(pool.Close)
	stack.Pool = pool
	registerR4WindowStack(t, stack)
	stack.holdIdleDuties(t, opts.Background...)
	if faultProxy != nil {
		faultProxy.pool = pool
	} else {
		// No listener of the stack's own answers its delivery attempts.
		t.Cleanup(r4HoldEffects(pool, r4HeldDeliveries))
	}
	stack.DirectHTTP = identifierDirectClient()
	stack.Creds = stack.signInAndMintTokens(t)
	if !opts.SkipSeedProject {
		stack.ensureSeedProject(t, idRefProjectKey)
	}
	t.Cleanup(func() { eph.stop(t) })
	return eph
}

// r4NativeRefusedEnvoys holds each stack whose Envoy URL, the case's own for a stack with no
// listener (r4NativeEphemeralOpts.NoListener and CustomEnvoyURL), refused a connection when the
// stack started; a shared setup answer the stack gives names it to WB-1
// (identifierWToBFixture.InterestReadsFailed), so the claim comes from the stack and not from a list.
var r4NativeRefusedEnvoys sync.Map

// r4NativeEnvoyRefuses is whether a TCP connection to rawURL's host is refused.
func r4NativeEnvoyRefuses(rawURL string) bool {
	target, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	conn, err := net.DialTimeout("tcp", target.Host, time.Second)
	if err == nil {
		_ = conn.Close()
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}

// launch starts the stack's Dispatch process with its settings and binds it to its build, with an
// alignment record of its own, once the process's App has read its rate counters as it starts
// (r4AwaitRateReading).
func (e *r4NativeEphemeralStack) launch(t *testing.T) {
	t.Helper()
	s := e.Stack
	s.githubWindowStart = time.Now()
	proc := startDispatchProcessWith(t, s.DatabaseURL, dispatchOptions{
		Binary:        s.Input.DispatchBin,
		NATSURL:       e.dispatchNATS,
		SkipProvision: true,
		SigningKey:    s.Rig.signingKey,
		Env:           e.env,
		Without:       e.without,
	})
	identifierObserveOutput(proc)
	proc.waitHealthy(t)
	identifierServesDatabase(proc.url(""), s.DatabaseURL)
	identifierRecordLaunch(s.DatabaseURL, proc.Output)
	s.BinarySHA = verifyRunningProcessExecutable(t, "envoy-dispatch-"+s.Role, proc.Cmd.Process.Pid, s.Input.DispatchBin)
	s.Health = verifyDispatchProcessHealth(t, s.Role, proc, s.Input.DispatchCommit)
	s.ClockAlignment = identifierRecordProcessAlignment(t, s.Role, s.Input.DispatchCommit, proc)
	r4AwaitRateReading(t, s.Role, proc)
	backendURL, err := url.Parse(proc.url(""))
	if err != nil {
		t.Fatal(err)
	}
	if s.Process != nil {
		s.relaunched = append(s.relaunched, s.Process)
	}
	s.Process = proc
	s.FrontDoor = startTLSFrontDoor(t, s.Rig.serving, backendURL)
	s.HTTPClient = newFrontDoorClient(t, s.Rig.pool, s.FrontDoor, nil)
}

// restart stops the stack's Dispatch process, calls beforeLaunch while no process serves its
// database, and starts the same build again on the same database, NATS and listener.
func (e *r4NativeEphemeralStack) restart(t *testing.T, beforeLaunch func()) {
	t.Helper()
	s := e.Stack
	select {
	case <-s.Process.Exited:
	default:
		s.Process.Terminate(t)
		s.Process.WaitExit(t, "restart "+s.Role)
	}
	beforeLaunch()
	e.launch(t)
}

// r4RestartHoldBound is how long a restart waits for the started process to take the holds the
// stopped one took: one the stopped process released or lapsed as it stopped is taken at the
// started one's first poll, and one it left held once its TTL, 15 s at most (identifierOwnHolds),
// has run out.
const r4RestartHoldBound = 30 * time.Second

// restartHandedOver restarts the stack's Dispatch process (restart) and answers the record of the
// handover from the stopped process to the started one, read from their own logs: the stopped one
// deregistered before the started one registered (identifierProcessHandover), and the started one
// took every hold the stopped one took. The started process takes its holds in the background once
// its NATS client connects (cmd/dispatch/startup_delivery.go:71 at W 6cece6d2, :73 at B ccd91893 and H),
// after it serves, and a take of a hold whose row still names the stopped process's holder fails
// the window it falls in (identifierOwnRowChanges), so the handover waits for every take.
func (e *r4NativeEphemeralStack) restartHandedOver(t *testing.T) (string, error) {
	t.Helper()
	s := e.Stack
	stopped := s.Process
	e.restart(t, func() {})
	testwait.Until(t, "the "+s.Role+" process the restart started to log its registration", func() (fmt.Stringer, bool) {
		return s.Process.Output, !identifierStackProcessOf(s.Process.Output.String()).Registered.IsZero()
	})
	record, err := identifierProcessHandover(s.Role, stopped.Output.String(), s.Process.Output.String())
	if err != nil {
		return "", err
	}
	before := identifierStackProcessOf(stopped.Output.String())
	held := slices.Sorted(maps.Keys(before.Took))
	deadline := time.Now().Add(r4RestartHoldBound)
	untaken := testwait.Until(t, "the "+s.Role+" process started after "+before.Instance+" to take every hold the stopped one took, or "+r4RestartHoldBound.String()+" to pass", func() ([]string, bool) {
		took := identifierStackProcessOf(s.Process.Output.String()).Took
		left := slices.DeleteFunc(slices.Clone(held), func(name string) bool { return took[name] })
		return left, len(left) == 0 || !time.Now().Before(deadline)
	})
	if len(untaken) > 0 {
		return "", fmt.Errorf("the %s process started after %q took no hold of %s within %s, which the stopped one held", s.Role, before.Instance, strings.Join(untaken, ", "), r4RestartHoldBound)
	}
	return fmt.Sprintf("%s, and took its holds %s", record, strings.Join(held, ", ")), nil
}

// r4AppGroupStep is one step of a case on a stack whose Dispatch process serves the GitHub App: a
// run of the case's windows that no restart of the process splits, and its budget, the bounds of
// those windows and the cost of what the case does between them.
type r4AppGroupStep struct {
	name   string
	budget time.Duration
}

// r4AppGroupPlan is where a case restarts its stack's App process among its steps
// (r4PlanAppGroup). Every side of the case runs the one plan (run), so W, B and H restart before the
// same steps whatever their own times, and each window the case compares runs on every side on a
// process that started before the same step.
type r4AppGroupPlan struct {
	steps []r4AppGroupStep
	// restart is whether the process restarts before each step, and spent the budget of its group
	// then, a restart there not yet made; last is the budget of the last group.
	restart []bool
	spent   []time.Duration
	last    time.Duration
}

// r4PlanAppGroup plans the restarts among steps from their budgets alone. A group, the life of one
// process, counts from start, the budget of the stack's first launch up to its first step, or from
// restart, a restart's up to the step it comes before, and adds each step's budget in turn. Before
// a step whose budget would bring its group to githubrate.Interval, the App's next rate reading,
// which a request (sendBuiltWitnessed) or a window (r4WindowReachesRateReading) of the group that
// reaches it fails, the process restarts, and before no other. A step that reaches the reading
// even right after a restart fails the plan, named.
func r4PlanAppGroup(start, restart time.Duration, steps []r4AppGroupStep) (*r4AppGroupPlan, error) {
	plan := &r4AppGroupPlan{steps: steps, restart: make([]bool, len(steps)), spent: make([]time.Duration, len(steps))}
	spent := start
	for i, step := range steps {
		plan.spent[i] = spent
		if spent+step.budget >= githubrate.Interval {
			if restart+step.budget >= githubrate.Interval {
				return nil, fmt.Errorf("step %s, budgeted %s, reaches the App's next rate reading %s after a restart budgeted %s", step.name, step.budget, githubrate.Interval, restart)
			}
			plan.restart[i], spent = true, restart
		}
		spent += step.budget
	}
	plan.last = spent
	return plan, nil
}

// r4AppGroupRun is one side's run of a plan, step by step.
type r4AppGroupRun struct {
	plan *r4AppGroupPlan
	next int
}

func (p *r4AppGroupPlan) run() *r4AppGroupRun {
	return &r4AppGroupRun{plan: p}
}

// before answers whether the side's process restarts before its next step, name, which must be the
// plan's next: the plan's answer, whatever elapsed, the side's own time since its process started.
// Where it restarts, line logs elapsed beside the plan's budget of the group the restart ends.
func (r *r4AppGroupRun) before(name string, elapsed time.Duration) (restart bool, line string, err error) {
	if r.next == len(r.plan.steps) {
		return false, "", fmt.Errorf("step %s comes after the App group plan's last", name)
	}
	i := r.next
	if want := r.plan.steps[i].name; name != want {
		return false, "", fmt.Errorf("step %s is not the App group plan's next, %s", name, want)
	}
	r.next++
	if !r.plan.restart[i] {
		return false, "", nil
	}
	return true, fmt.Sprintf("elapsed=%s budget=%s window=%s next=%s", elapsed.Round(time.Millisecond), r.plan.spent[i], githubrate.Interval, name), nil
}

// end answers the line that logs the side's last group, elapsed beside the plan's budget of it,
// once the side has run every step of the plan.
func (r *r4AppGroupRun) end(elapsed time.Duration) (string, error) {
	if r.next != len(r.plan.steps) {
		return "", fmt.Errorf("the case ran %d of the App group plan's %d steps", r.next, len(r.plan.steps))
	}
	return fmt.Sprintf("elapsed=%s budget=%s window=%s next=none", elapsed.Round(time.Millisecond), r.plan.last, githubrate.Interval), nil
}

// TestIdentifierR4AppGroupRestartsWhereItsBudgetReachesTheReading holds a case's App group plan
// (r4PlanAppGroup, r4AppGroupRun): its process restarts before a step whose budget would bring the
// group to the App's next rate reading, the edge included, and before no step that fits, the group
// counting again from a restart's budget; a step that reaches the reading even right after a
// restart fails the plan, named. Every side's run of one plan restarts before the same steps,
// whatever its own times, and a run fails on a step the plan does not name next or ends before
// the plan's last.
func TestIdentifierR4AppGroupRestartsWhereItsBudgetReachesTheReading(t *testing.T) {
	t.Parallel()
	steps := func(budgets ...time.Duration) []r4AppGroupStep {
		out := make([]r4AppGroupStep, len(budgets))
		for i, budget := range budgets {
			out[i] = r4AppGroupStep{name: fmt.Sprintf("s%d", i+1), budget: budget}
		}
		return out
	}
	restarts := func(plan *r4AppGroupPlan) []string {
		var names []string
		for i, step := range plan.steps {
			if plan.restart[i] {
				names = append(names, step.name)
			}
		}
		return names
	}
	minutes := func(n int, last time.Duration) []time.Duration {
		out := slices.Repeat([]time.Duration{time.Minute}, n)
		return append(out, last)
	}
	for _, c := range []struct {
		name           string
		start, restart time.Duration
		budgets        []time.Duration
		want           []string
	}{
		{"a-group-that-fits-restarts-nowhere", time.Minute, time.Minute, minutes(7, time.Minute), nil},
		{"a-step-that-ends-a-second-short-of-the-reading-runs-on", time.Minute, time.Minute, minutes(8, 59*time.Second), nil},
		{"a-step-that-ends-at-the-reading-comes-after-a-restart", time.Minute, time.Minute, minutes(8, time.Minute), []string{"s9"}},
		{"the-group-after-a-restart-counts-from-the-restarts-budget", time.Minute, 2 * time.Minute, minutes(17, time.Minute), []string{"s9", "s16"}},
	} {
		plan, err := r4PlanAppGroup(c.start, c.restart, steps(c.budgets...))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := restarts(plan); !slices.Equal(got, c.want) {
			t.Errorf("%s: restarts before %q, want %q", c.name, got, c.want)
		}
	}
	if _, err := r4PlanAppGroup(time.Minute, time.Minute, steps(time.Minute, 9*time.Minute)); err == nil || !strings.Contains(err.Error(), "step s2,") {
		t.Errorf("a step that reaches the reading right after a restart does not fail the plan by name: %v", err)
	}

	plan, err := r4PlanAppGroup(time.Minute, time.Minute, steps(minutes(8, time.Minute)...))
	if err != nil {
		t.Fatal(err)
	}
	for side, elapsed := range map[string]func(step int) time.Duration{
		"W": func(int) time.Duration { return 0 },
		"B": func(step int) time.Duration { return time.Duration(step+1) * 2 * time.Minute },
		"H": func(int) time.Duration { return githubrate.Interval - time.Second },
	} {
		run := plan.run()
		var got []string
		for i, step := range plan.steps {
			restart, line, err := run.before(step.name, elapsed(i))
			if err != nil {
				t.Fatalf("side %s: %v", side, err)
			}
			if restart {
				got = append(got, step.name)
				if !strings.Contains(line, "elapsed="+elapsed(i).String()) || !strings.Contains(line, "next="+step.name) {
					t.Errorf("side %s logs its restart before %s as %q, not with its own time and the step", side, step.name, line)
				}
			}
		}
		if !slices.Equal(got, []string{"s9"}) {
			t.Errorf("side %s, whose own times differ, restarts before %q, want the plan's s9", side, got)
		}
		if _, err := run.end(elapsed(len(plan.steps))); err != nil {
			t.Errorf("side %s ran every step and its end fails: %v", side, err)
		}
	}

	run := plan.run()
	if _, _, err := run.before("s2", 0); err == nil || !strings.Contains(err.Error(), "s1") {
		t.Errorf("a step the plan does not name next passes: %v", err)
	}
	if _, _, err := run.before("s1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := run.end(0); err == nil {
		t.Error("a run that ends before the plan's last step passes")
	}
}
