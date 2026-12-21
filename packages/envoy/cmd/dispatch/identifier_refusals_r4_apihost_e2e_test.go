//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	registerR4Case(r4Case{
		Name:  "claim-title/unconfigured/api-host/origin-fallback",
		PRow:  "P16",
		DRows: []string{"D25", "D38"},
		Run: func(t *testing.T, h *identifierRefusalsHarness) {
			r4APIHostRunSuite(t, h, "origin-fallback", r4APIHostOriginFallbackVariants())
		},
	})
	registerR4Case(r4Case{
		Name:  "claim-title/unconfigured/api-host/no-title",
		PRow:  "P16",
		DRows: []string{"D25", "D38"},
		Run: func(t *testing.T, h *identifierRefusalsHarness) {
			r4APIHostRunSuite(t, h, "no-title", r4APIHostNoTitleVariants())
		},
	})
}

const (
	r4APIHostNilPrefix      = "ENVOY_URL is not configured, so Dispatch cannot tell whether "
	r4APIHostNilSuffix      = " is still working"
	r4APIHostPreferRecip    = `return=representation; include="dispatch-recipients"`
	r4APIHostProjectKey     = "AHST"
	r4APIHostPreStageSource = "02efb736c39624d5fc8333c724dfe20a36082655:packages/envoy/internal/dispatch/api/server.go:1745-1803"
)

type r4APIHostClaimRoute struct {
	name    string
	method  string
	path    func(issueKey string) string
	keyed   bool
	pattern string
}

func r4APIHostClaimRoutes() []r4APIHostClaimRoute {
	const v1, v2 = "/api/v1/issues/{key}/claim", "/api/v2/issues/{key}/claim"
	return []r4APIHostClaimRoute{
		{
			name:    "v1-post",
			method:  http.MethodPost,
			path:    func(k string) string { return "/api/v1/issues/" + url.PathEscape(k) + "/claim" },
			keyed:   true,
			pattern: v1,
		},
		{
			name:    "v1-delete",
			method:  http.MethodDelete,
			path:    func(k string) string { return "/api/v1/issues/" + url.PathEscape(k) + "/claim" },
			keyed:   false,
			pattern: v1,
		},
		{
			name:    "v2-put",
			method:  http.MethodPut,
			path:    func(k string) string { return "/api/v2/issues/" + url.PathEscape(k) + "/claim" },
			keyed:   true,
			pattern: v2,
		},
		{
			name:    "v2-delete",
			method:  http.MethodDelete,
			path:    func(k string) string { return "/api/v2/issues/" + url.PathEscape(k) + "/claim" },
			keyed:   true,
			pattern: v2,
		},
	}
}

type r4APIHostPreferMode struct {
	name   string
	header string
}

func r4APIHostPreferModes() []r4APIHostPreferMode {
	return []r4APIHostPreferMode{
		{name: "nopref", header: ""},
		{name: "recip", header: r4APIHostPreferRecip},
	}
}

type r4APIHostVariant struct {
	name        string
	holderID    string
	holderLeft  string
	holderRight string
	// hasOrigin distinguishes an absent actor.origin from an empty origin.session_title.
	hasOrigin   bool
	originTitle string
	// preFirstStageOrigin marks titles holding raw CR/CRLF bytes that bearerSessionActor
	// stored verbatim at 02efb736c39624d5fc8333c724dfe20a36082655 before actorWithOriginLineFeeds
	// normalized actor origins with pmdoc.LineFeeds.
	preFirstStageOrigin bool
	expectTitlePrepared bool
	expectHolderWords   bool
}

func (v r4APIHostVariant) trimmedOriginTitle() string {
	if !v.hasOrigin {
		return ""
	}
	return strings.TrimSpace(v.originTitle)
}

func r4APIHostOriginFallbackVariants() []r4APIHostVariant {
	return []r4APIHostVariant{
		{
			name:        "ordinary",
			holderID:    "ahst-holder-ord",
			hasOrigin:   true,
			originTitle: "AHSTORD title",
		},
		{
			name:        "lf",
			holderID:    "ahst-holder-lf",
			hasOrigin:   true,
			originTitle: "AHSTLF\ntitle",
		},
		{
			name:                "crlf",
			holderID:            "ahst-holder-crlf",
			hasOrigin:           true,
			originTitle:         "AHSTCRLF\r\ntitle",
			preFirstStageOrigin: true,
		},
		{
			name:                "lone-cr",
			holderID:            "ahst-holder-lonecr",
			hasOrigin:           true,
			originTitle:         "AHSTTITLEA\rAHSTTITLEB",
			preFirstStageOrigin: true,
			expectTitlePrepared: true,
		},
		{
			name:                "mixed",
			holderID:            "ahst-holder-mixed",
			hasOrigin:           true,
			originTitle:         "AHSTMIXA\r\r\nAHSTMIXB",
			preFirstStageOrigin: true,
			expectTitlePrepared: true,
		},
		{
			name:        "literal",
			holderID:    "ahst-holder-literal",
			hasOrigin:   true,
			originTitle: `AHSTLIT\rtitle`,
		},
		{
			name:        "trim-ordinary",
			holderID:    "ahst-holder-trimord",
			hasOrigin:   true,
			originTitle: "  \t AHSTTRIM title \n  ",
		},
		{
			name:                "trim-lone-cr",
			holderID:            "ahst-holder-trimcr",
			hasOrigin:           true,
			originTitle:         "  AHSTTRIMA\rAHSTTRIMB  ",
			preFirstStageOrigin: true,
			expectTitlePrepared: true,
		},
		{
			name:              "lone-cr-holder-clean-title",
			holderID:          "AHSTHOLDA\rAHSTHOLDB",
			holderLeft:        "AHSTHOLDA",
			holderRight:       "AHSTHOLDB",
			hasOrigin:         true,
			originTitle:       "AHSTHOLDTITLE",
			expectHolderWords: true,
		},
		{
			name:                "lone-cr-holder-and-title",
			holderID:            "AHSTBOTHA\rAHSTBOTHB",
			holderLeft:          "AHSTBOTHA",
			holderRight:         "AHSTBOTHB",
			hasOrigin:           true,
			originTitle:         "AHSTBTITA\rAHSTBTITB",
			preFirstStageOrigin: true,
			expectTitlePrepared: true,
			expectHolderWords:   true,
		},
	}
}

func r4APIHostNoTitleVariants() []r4APIHostVariant {
	return []r4APIHostVariant{
		{
			name:      "absent-origin-clean-holder",
			holderID:  "ahst-nt-holder-absent",
			hasOrigin: false,
		},
		{
			name:        "empty-origin-clean-holder",
			holderID:    "ahst-nt-holder-empty",
			hasOrigin:   true,
			originTitle: "",
		},
		{
			name:        "whitespace-origin-clean-holder",
			holderID:    "ahst-nt-holder-ws",
			hasOrigin:   true,
			originTitle: " \t\n ",
		},
		{
			name:                "cr-only-origin-clean-holder",
			holderID:            "ahst-nt-holder-cronly",
			hasOrigin:           true,
			originTitle:         " \r ",
			preFirstStageOrigin: true,
		},
		{
			name:              "absent-origin-lone-cr-holder",
			holderID:          "AHSTNTOLA\rAHSTNTOLB",
			holderLeft:        "AHSTNTOLA",
			holderRight:       "AHSTNTOLB",
			hasOrigin:         false,
			expectHolderWords: true,
		},
		{
			name:              "empty-origin-lone-cr-holder",
			holderID:          "AHSTNTELA\rAHSTNTELB",
			holderLeft:        "AHSTNTELA",
			holderRight:       "AHSTNTELB",
			hasOrigin:         true,
			originTitle:       "",
			expectHolderWords: true,
		},
		{
			name:              "whitespace-origin-lone-cr-holder",
			holderID:          "AHSTNTWLA\rAHSTNTWLB",
			holderLeft:        "AHSTNTWLA",
			holderRight:       "AHSTNTWLB",
			hasOrigin:         true,
			originTitle:       " \t\n ",
			expectHolderWords: true,
		},
	}
}

type r4APIHostProcess struct {
	role       string
	commit     string
	label      string
	proc       *cmdtest.Process
	port       int
	binarySHA  string
	frontDoor  string
	directHTTP *http.Client
	rig        *identifierSharedRig
	stopped    bool
}

func (p *r4APIHostProcess) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(p.port) + path
}

func (p *r4APIHostProcess) stop(t *testing.T) {
	t.Helper()
	if p == nil || p.stopped {
		return
	}
	p.stopped = true
	select {
	case <-p.proc.Exited:
	default:
		p.proc.Terminate(t)
		p.proc.WaitExit(t, "stop "+p.label)
	}
	if identifierEnforcingRole(p.role) {
		identifierScanStoppedStderr(t, "apihost-"+p.role, p.proc.Output.String(), p.rig.protectedTokens())
	}
	identifierRecordRoutesHit(t, p.role, "apihost", p.proc.Output.String())
}

func startR4APIHostProcess(t *testing.T, role string, input identifierRoleInput, rig *identifierSharedRig, dbURL string) *r4APIHostProcess {
	t.Helper()
	label := fmt.Sprintf("api-host harness against revision %s/%s (not cmd/dispatch, not serving image)", role, input.DispatchCommit)
	return startR4APIHostProcessLabelled(t, role, label, input.APIHostBin, input.DispatchCommit, rig, dbURL)
}

func startR4APIHostProcessLabelled(t *testing.T, role, label, bin, commit string, rig *identifierSharedRig, dbURL string) *r4APIHostProcess {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(bin)
	dir := t.TempDir()
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + dir,
		"TMPDIR=" + dir,
		"DATABASE_URL=" + dbURL,
		"DISPATCH_SERVER_URL=" + idRefCanonicalOrigin,
		"DISPATCH_SIGNING_KEY=" + rig.signingKey,
		"DISPATCH_AGENT_TOKEN=" + dispatchTestAgentToken,
		"DISPATCH_SIGNIN_ISSUER=" + rig.issuerURL,
		"DISPATCH_SIGNIN_CLIENT_ID=" + rig.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET=" + rig.clientSecret,
		"DISPATCH_SIGNIN_GROUP=" + idRefPersonGroup,
	}
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	proc := cmdtest.Start(t, "apihost-harness-"+role, cmd)

	host := &r4APIHostProcess{
		role:       role,
		commit:     commit,
		label:      label,
		proc:       proc,
		port:       held.Port,
		directHTTP: identifierDirectClient(),
		rig:        rig,
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("[%s] log tail:\n%s", label, tailLines(proc.Output.String(), 30))
		}
		host.stop(t)
	})

	proc.WaitForOutput(t, "apihost: listening")
	out := proc.Output.String()
	wantCommitField := "commit=" + commit
	if !strings.Contains(out, wantCommitField) || !strings.Contains(out, "envoy_configured=false") {
		t.Fatalf("%s: startup log did not confirm %s and envoy_configured=false:\n%s", label, wantCommitField, tailLines(out, 20))
	}
	host.binarySHA = verifyRunningProcessExecutable(t, "apihost-harness-"+role, proc.Cmd.Process.Pid, bin)
	identifierServesDatabase(host.url(""), dbURL)
	identifierRecordLaunch(dbURL, proc.Output)

	// Confirm the unchanged production router serves real HTTP without adding any host-owned endpoint.
	probe := doHTTPRequest(t, host.directHTTP, http.MethodGet, host.url("/api/v2/openapi"), idRefCanonicalHost, http.Header{"User-Agent": {"apihost-ready-" + role}}, "")
	if probe.status != http.StatusOK {
		t.Fatalf("%s: production GET /api/v2/openapi status=%d, want 200", label, probe.status)
	}

	backendURL, err := url.Parse(host.url(""))
	if err != nil {
		t.Fatal(err)
	}
	host.frontDoor = startTLSFrontDoor(t, rig.serving, backendURL)
	t.Logf("started %s exe_sha256=%s", label, host.binarySHA[:16])
	return host
}

// startR4PreStageSeederProcess starts the unmodified pre-first-stage cmd/dispatch build at
// 02efb736c39624d5fc8333c724dfe20a36082655 solely to write historical CR-bearing origin titles
// through its real POST/PUT claim routes on an unclaimed issue.
func startR4PreStageSeederProcess(t *testing.T, seed identifierSeedBuildInput, rig *identifierSharedRig, dbURL string) *r4APIHostProcess {
	t.Helper()
	label := fmt.Sprintf("pre-first-stage seeding build (normal cmd/dispatch at %s; isolated fixture DB writer only, not W/B/H/P, not serving proof)", seed.Commit)
	env := map[string]string{
		"DISPATCH_IDENTITY":                          "cookie",
		"DISPATCH_SERVER_URL":                        idRefCanonicalOrigin,
		"DISPATCH_SIGNIN_ISSUER":                     rig.issuerURL,
		"DISPATCH_SIGNIN_CLIENT_ID":                  rig.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":              rig.clientSecret,
		"DISPATCH_SIGNIN_GROUP":                      idRefPersonGroup,
		"DISPATCH_TEST_EMBEDDER_OFF":                 "1",
		"DISPATCH_TEST_CI_RECONCILE_AT_START":        "0",
		"DISPATCH_TEST_RECONCILE_AT_START":           "0",
		"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "0",
	}
	proc := startDispatchProcessWith(t, dbURL, dispatchOptions{
		Binary:        seed.Bin,
		NATSURL:       "",
		SkipProvision: true,
		SigningKey:    rig.signingKey,
		Env:           env,
		Without:       []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
	})
	proc.waitHealthy(t)
	identifierServesDatabase(proc.url(""), dbURL)
	identifierRecordLaunch(dbURL, proc.Output)
	binarySHA := verifyRunningProcessExecutable(t, "prestage-seeder", proc.Cmd.Process.Pid, seed.Bin)
	verifyDispatchProcessHealth(t, "PRESTAGE-SEEDER", proc, seed.Commit)

	backendURL, err := url.Parse(proc.url(""))
	if err != nil {
		t.Fatal(err)
	}
	frontDoor := startTLSFrontDoor(t, rig.serving, backendURL)
	host := &r4APIHostProcess{
		role:       "PRESTAGE-SEEDER",
		commit:     seed.Commit,
		label:      label,
		proc:       proc.Process,
		port:       proc.port,
		binarySHA:  binarySHA,
		frontDoor:  frontDoor,
		directHTTP: identifierDirectClient(),
		rig:        rig,
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("[%s] log tail:\n%s", label, tailLines(proc.Output.String(), 30))
		}
		host.stop(t)
	})
	t.Logf("started %s exe_sha256=%s", label, binarySHA[:16])
	return host
}

func (p *r4APIHostProcess) signInPerson(t *testing.T) *http.Cookie {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := newFrontDoorClient(t, p.rig.pool, p.frontDoor, jar)
	startResp := testwait.Until(t, p.label+": /auth/start to answer other than 503", func() (httpAnswer, bool) {
		answer := doHTTPRequest(t, browser, http.MethodGet, idRefCanonicalOrigin+"/auth/start", "", http.Header{"User-Agent": {"apihost-signin"}}, "")
		return answer, answer.status != http.StatusServiceUnavailable
	})
	if startResp.status != http.StatusFound {
		t.Fatalf("%s: /auth/start status=%d, want 302", p.label, startResp.status)
	}
	authz := doHTTPRequest(t, browser, http.MethodGet, startResp.header.Get("Location"), "", http.Header{"User-Agent": {"apihost-signin"}}, "")
	if authz.status != http.StatusFound {
		t.Fatalf("%s: issuer authorize status=%d, want 302", p.label, authz.status)
	}
	cb := doHTTPRequest(t, browser, http.MethodGet, authz.header.Get("Location"), "", http.Header{"User-Agent": {"apihost-signin"}}, "")
	for _, c := range (&http.Response{Header: cb.header}).Cookies() {
		if c.Name == "dsession" && c.Value != "" && c.MaxAge >= 0 {
			return c
		}
	}
	t.Fatalf("%s: /auth/callback produced no dsession cookie (status=%d)", p.label, cb.status)
	return nil
}

func (p *r4APIHostProcess) sendAgentRequest(t *testing.T, method, path, body string, extra http.Header, userAgent string) (httpAnswer, identifierTimeWindow, []string) {
	t.Helper()
	h := http.Header{
		"Authorization": {"Bearer " + dispatchTestAgentToken},
		"User-Agent":    {userAgent},
	}
	for k, vals := range extra {
		h[k] = slices.Clone(vals)
	}
	beforeLogLen := len(p.proc.Output.String())
	winStart := time.Now().UTC().Add(-identifierWindowMargin)
	ans := doHTTPRequest(t, p.directHTTP, method, p.url(path), idRefCanonicalHost, h, body)
	winEnd := time.Now().UTC().Add(identifierWindowMargin)

	identifierAwait(identifierAccessLineBound, func() bool {
		out := p.proc.Output.String()
		return beforeLogLen <= len(out) && strings.Contains(out[beforeLogLen:], userAgent)
	})
	out := p.proc.Output.String()
	var slice string
	if beforeLogLen <= len(out) {
		slice = out[beforeLogLen:]
	}
	parsed, err := parseDispatchLogOutput([]byte(slice))
	if err != nil {
		t.Fatalf("%s: parse request logs: %v", p.label, err)
	}
	return ans, identifierTimeWindow{Start: winStart, End: winEnd}, parsed.AllLines
}

// sentRequest is req as p sent it (sendAgentRequest), recorded as a role stack records its own
// (identifierRoleStack.sentRequest): only the target's port, p's, comes from the stack.
func (p *r4APIHostProcess) sentRequest(req identifierBuiltRequest, pattern string) *identifierSentRequest {
	return (&identifierRoleStack{Process: &dispatchProcess{port: p.port}}).sentRequest(req, pattern)
}

type r4APIHostSeededClaim struct {
	variant           r4APIHostVariant
	issueKey          string
	writerRole        string
	claimedBySHA256   string
	holderIDSHA256    string
	originTitleNil    bool
	originTitleSHA256 string
	claimedAtRFC3339  string
}

type r4APIHostKeyState struct {
	count       int
	status      *int
	hasResponse bool
	hasRecovery bool
	committed   bool
	leased      bool
}

func readR4APIHostKeyState(t *testing.T, pool *pgxpool.Pool, idemKey string) r4APIHostKeyState {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
		SELECT status, response IS NOT NULL, recovery IS NOT NULL, committed_at IS NOT NULL, leased_at IS NOT NULL
		FROM request_keys
		WHERE idempotency_key = $1`, idemKey)
	if err != nil {
		t.Fatalf("read request_keys state: %v", err)
	}
	defer rows.Close()
	var st r4APIHostKeyState
	for rows.Next() {
		st.count++
		var status *int
		var hasResp, hasRec, committed, leased bool
		if err := rows.Scan(&status, &hasResp, &hasRec, &committed, &leased); err != nil {
			t.Fatalf("scan request_keys state: %v", err)
		}
		st.status = status
		st.hasResponse = hasResp
		st.hasRecovery = hasRec
		st.committed = committed
		st.leased = leased
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate request_keys state: %v", err)
	}
	return st
}

func r4APIHostEnsureSeedProject(t *testing.T, writer *r4APIHostProcess) {
	t.Helper()
	cookie := writer.signInPerson(t)
	projBody, err := json.Marshal(map[string]any{
		"key":              r4APIHostProjectKey,
		"name":             "API-Host Nil-Envoy Seed",
		"default_assignee": idRefPersonEmail,
		"actor":            map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	projHeaders := http.Header{
		"Cookie":     {cookie.Name + "=" + cookie.Value},
		"Origin":     {idRefCanonicalOrigin},
		"User-Agent": {"apihost-seed-project"},
	}
	projAns := doHTTPRequest(t, writer.directHTTP, http.MethodPost, writer.url("/api/v1/projects"), idRefCanonicalHost, projHeaders, string(projBody))
	if projAns.status != http.StatusCreated && projAns.status != http.StatusConflict {
		t.Fatalf("%s: seed project %s status=%d", writer.label, r4APIHostProjectKey, projAns.status)
	}
}

// r4APIHostSeedSubset writes one provenance cohort of claims through real HTTP POST/PUT claim routes.
//
// First-stage actorWithOriginLineFeeds (W packages/envoy/internal/dispatch/api/server.go:1822,1886-1901)
// normalizes CR and CRLF in actor.origin.session_title to LF on write, so no W/B/H write path can
// store a CR-bearing origin title. Only pre-first-stage bearerSessionActor at
// 02efb736c39624d5fc8333c724dfe20a36082655 (packages/envoy/internal/dispatch/api/server.go:1745-1803)
// stored raw origin titles verbatim; those variants are written by the pre-first-stage cmd/dispatch
// seeder, while all remaining variants (including W-written lone-CR holder IDs) are written by W.
func r4APIHostSeedSubset(
	t *testing.T,
	writer *r4APIHostProcess,
	pool *pgxpool.Pool,
	writePreStage bool,
	expectWarningLogs bool,
	suiteName string,
	variants []r4APIHostVariant,
	seeded []r4APIHostSeededClaim,
) []r4APIHostSeededClaim {
	t.Helper()
	ctx := context.Background()
	var written []r4APIHostSeededClaim

	for i, v := range variants {
		if v.preFirstStageOrigin != writePreStage {
			continue
		}
		titleHash := sha256HexString(suiteName + ":" + v.name)[:12]
		issueBody, _ := json.Marshal(map[string]any{
			"project": r4APIHostProjectKey,
			"title":   fmt.Sprintf("Nil503 %s %d %s", titleHash, i, v.name),
			"force":   true,
			"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		createAns, _, _ := writer.sendAgentRequest(t, http.MethodPost, "/api/v1/issues", string(issueBody), nil, fmt.Sprintf("apihost-seed-issue-%s-%d", suiteName, i))
		if createAns.status != http.StatusCreated {
			t.Fatalf("%s: seed issue %s status=%d", writer.label, v.name, createAns.status)
		}
		var created struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(createAns.body, &created); err != nil || created.Key == "" {
			t.Fatalf("%s: decode seeded issue %s: %v", writer.label, v.name, err)
		}

		actorPayload := map[string]any{
			"kind": "session",
			"id":   v.holderID,
		}
		if v.hasOrigin {
			actorPayload["origin"] = map[string]any{"session_title": v.originTitle}
		}
		claimBody, _ := json.Marshal(map[string]any{"actor": actorPayload})
		method := http.MethodPost
		claimPath := "/api/v1/issues/" + url.PathEscape(created.Key) + "/claim"
		extra := http.Header{}
		if i%2 == 1 {
			method = http.MethodPut
			claimPath = "/api/v2/issues/" + url.PathEscape(created.Key) + "/claim"
			extra.Set("Idempotency-Key", fmt.Sprintf("ahst-seed-%s-%s-%d", suiteName, v.name, i))
		}
		claimAns, _, claimLogs := writer.sendAgentRequest(t, method, claimPath, string(claimBody), extra, fmt.Sprintf("apihost-seed-claim-%s-%d", suiteName, i))
		if claimAns.status != http.StatusOK {
			t.Fatalf("%s: real %s %s write for %s status=%d, want 200", writer.label, method, claimPath, v.name, claimAns.status)
		}

		if expectWarningLogs && v.expectHolderWords {
			parsedLogs, err := parseDispatchLogOutput([]byte(strings.Join(claimLogs, "\n")))
			if err != nil {
				t.Fatalf("%s: parse W seed claim logs for %s: %v", writer.label, v.name, err)
			}
			warned := slices.ContainsFunc(parsedLogs.Warnings, func(w parsedIdentifierWarning) bool {
				return w.Field == "actor.id"
			})
			if !warned {
				t.Errorf("%s: W real claim write for %s did not emit actor.id lone-CR warning", writer.label, v.name)
			}
		}

		var (
			rawClaimedBy string
			storedID     string
			storedTitle  *string
			claimedAt    time.Time
		)
		if err := pool.QueryRow(ctx, `
			SELECT claimed_by::text, claimed_by->>'id', claimed_by->'origin'->>'session_title', claimed_at
			FROM issues
			WHERE key = $1`, created.Key).Scan(&rawClaimedBy, &storedID, &storedTitle, &claimedAt); err != nil {
			t.Fatalf("%s: read seeded claim for %s: %v", writer.label, v.name, err)
		}
		if storedID != v.holderID {
			t.Fatalf("%s: real claim write did not store exact holder ID for %s (got_sha=%s want_sha=%s)",
				writer.label, v.name, sha256HexString(storedID)[:16], sha256HexString(v.holderID)[:16])
		}

		var originNil bool
		var originSHA string
		if writePreStage {
			if storedTitle == nil {
				t.Fatalf("%s: pre-first-stage write stored nil origin.session_title for %s", writer.label, v.name)
			}
			if *storedTitle != v.originTitle {
				gotCR, gotCRLF, gotLone := countCRStats(*storedTitle)
				wantCR, wantCRLF, wantLone := countCRStats(v.originTitle)
				t.Fatalf("%s: pre-first-stage write altered origin.session_title for %s (got_sha=%s cr=%d crlf=%d lone=%t; want_sha=%s cr=%d crlf=%d lone=%t)",
					writer.label, v.name, sha256HexString(*storedTitle)[:16], gotCR, gotCRLF, gotLone,
					sha256HexString(v.originTitle)[:16], wantCR, wantCRLF, wantLone)
			}
			if !strings.Contains(*storedTitle, "\r") {
				t.Fatalf("%s: pre-first-stage origin.session_title for %s holds no raw CR byte", writer.label, v.name)
			}
			originNil = false
			originSHA = sha256HexString(*storedTitle)
		} else if !v.hasOrigin || v.originTitle == "" {
			if storedTitle != nil && *storedTitle != "" {
				t.Fatalf("%s: unexpected non-empty origin.session_title stored for %s (sha=%s)",
					writer.label, v.name, sha256HexString(*storedTitle)[:16])
			}
			originNil = storedTitle == nil
			if storedTitle != nil {
				originSHA = sha256HexString(*storedTitle)
			}
		} else {
			if storedTitle == nil || *storedTitle != v.originTitle {
				gotSHA := "<nil>"
				if storedTitle != nil {
					gotSHA = sha256HexString(*storedTitle)[:16]
				}
				t.Fatalf("%s: W write stored unexpected origin.session_title for %s (got_sha=%s want_sha=%s)",
					writer.label, v.name, gotSHA, sha256HexString(v.originTitle)[:16])
			}
			originNil = false
			originSHA = sha256HexString(*storedTitle)
		}

		entry := r4APIHostSeededClaim{
			variant:           v,
			issueKey:          created.Key,
			writerRole:        writer.role,
			claimedBySHA256:   sha256HexString(rawClaimedBy),
			holderIDSHA256:    sha256HexString(storedID),
			originTitleNil:    originNil,
			originTitleSHA256: originSHA,
			claimedAtRFC3339:  claimedAt.UTC().Format(time.RFC3339Nano),
		}
		seeded[i] = entry
		written = append(written, entry)
		t.Logf("apihost-provenance suite=%s variant=%s issue=%s method=%s writer=%s commit=%s origin_nil=%t origin_sha256=%s",
			suiteName, v.name, created.Key, method, writer.role, writer.commit[:12], originNil, originSHA[:min(16, len(originSHA))])
	}
	return written
}

func assertR4APIHostSeededClaimsPreserved(t *testing.T, label string, pool *pgxpool.Pool, seeded []r4APIHostSeededClaim) {
	t.Helper()
	ctx := context.Background()
	for _, s := range seeded {
		if s.issueKey == "" {
			continue
		}
		var (
			rawClaimedBy string
			storedID     string
			storedTitle  *string
			claimedAt    time.Time
		)
		if err := pool.QueryRow(ctx, `
			SELECT claimed_by::text, claimed_by->>'id', claimed_by->'origin'->>'session_title', claimed_at
			FROM issues
			WHERE key = $1`, s.issueKey).Scan(&rawClaimedBy, &storedID, &storedTitle, &claimedAt); err != nil {
			t.Fatalf("%s: read stored claim for %s: %v", label, s.variant.name, err)
		}
		if gotSHA := sha256HexString(rawClaimedBy); gotSHA != s.claimedBySHA256 {
			t.Errorf("%s: stored claimed_by mutated for %s (got_sha=%s want_sha=%s)", label, s.variant.name, gotSHA[:16], s.claimedBySHA256[:16])
		}
		if gotIDSHA := sha256HexString(storedID); gotIDSHA != s.holderIDSHA256 {
			t.Errorf("%s: stored claimed_by.id mutated for %s (got_sha=%s want_sha=%s)", label, s.variant.name, gotIDSHA[:16], s.holderIDSHA256[:16])
		}
		if s.originTitleNil {
			if storedTitle != nil {
				t.Errorf("%s: stored origin.session_title changed from nil for %s (got_sha=%s)", label, s.variant.name, sha256HexString(*storedTitle)[:16])
			}
		} else {
			if storedTitle == nil {
				t.Errorf("%s: stored origin.session_title became nil for %s (want_sha=%s)", label, s.variant.name, s.originTitleSHA256[:16])
			} else {
				if gotTitleSHA := sha256HexString(*storedTitle); gotTitleSHA != s.originTitleSHA256 {
					t.Errorf("%s: stored raw origin.session_title mutated for %s (got_sha=%s want_sha=%s)", label, s.variant.name, gotTitleSHA[:16], s.originTitleSHA256[:16])
				}
				if s.variant.preFirstStageOrigin && !strings.Contains(*storedTitle, "\r") {
					t.Errorf("%s: stored pre-first-stage origin.session_title lost raw CR for %s", label, s.variant.name)
				}
			}
		}
		if gotAt := claimedAt.UTC().Format(time.RFC3339Nano); gotAt != s.claimedAtRFC3339 {
			t.Errorf("%s: stored claimed_at mutated for %s (got=%s want=%s)", label, s.variant.name, gotAt, s.claimedAtRFC3339)
		}
	}
}

type r4APIHostDecoded503 struct {
	code      string
	errorText string
}

func decodeR4APIHostNil503(t *testing.T, label string, ans httpAnswer) r4APIHostDecoded503 {
	t.Helper()
	if ans.status != http.StatusServiceUnavailable {
		t.Fatalf("%s: status=%d, want 503", label, ans.status)
	}
	decoded, err := decodeStrictJSON(ans.body)
	if err != nil {
		t.Fatalf("%s: decode 503 JSON: %v", label, err)
	}
	obj, ok := decoded.(map[string]any)
	if !ok {
		t.Fatalf("%s: 503 body is %T, want JSON object", label, decoded)
	}
	if _, hasClaim := obj["claim"]; hasClaim {
		t.Errorf("%s: native nil-Envoy 503 must not carry a structured claim member", label)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"code", "error"}) {
		t.Errorf("%s: native nil-Envoy 503 keys=%v, want [code error]", label, keys)
	}
	code, _ := obj["code"].(string)
	errText, _ := obj["error"].(string)
	if code != "ENVOY_UNAVAILABLE" {
		t.Errorf("%s: code=%q, want ENVOY_UNAVAILABLE", label, code)
	}
	if !strings.HasPrefix(errText, r4APIHostNilPrefix) || !strings.HasSuffix(errText, r4APIHostNilSuffix) {
		t.Fatalf("%s: 503 body is not a genuine nil-Envoy fetchHolderLiveness witness (body_sha=%s len=%d)",
			label, sha256HexString(errText)[:16], len(errText))
	}
	return r4APIHostDecoded503{code: code, errorText: errText}
}

type r4APIHostPassResult struct {
	obs            r4Observation
	decoded        map[string]r4APIHostDecoded503
	reqLogs        map[string][]string
	mainIdemKeys   []string
	keyAfterCounts map[string]int
}

func runR4APIHostPass(
	t *testing.T,
	host *r4APIHostProcess,
	pool *pgxpool.Pool,
	suiteName string,
	seeded []r4APIHostSeededClaim,
) r4APIHostPassResult {
	t.Helper()
	routes := r4APIHostClaimRoutes()
	prefers := r4APIHostPreferModes()

	res := r4APIHostPassResult{
		obs: r4Observation{
			Role:    host.role,
			Answers: map[string]identifierObservedAnswer{},
			Tables:  map[string][]r4TableRow{},
			Logs:    map[string][]r4LogEntry{},
			Probes:  map[string]int64{},
		},
		decoded:        map[string]r4APIHostDecoded503{},
		reqLogs:        map[string][]string{},
		keyAfterCounts: map[string]int{},
	}

	window := beginR4WindowOnAPIHost(t, pool, host.label+" "+suiteName+" nil-503 pass")

	seededKeys := make([]string, len(seeded))
	for i, s := range seeded {
		seededKeys[i] = s.issueKey
	}

	passStart := time.Now().UTC().Add(-identifierWindowMargin)
	for _, sc := range seeded {
		v := sc.variant
		claimant := "ahst-claimant-" + suiteName + "-" + v.name
		reqBodyBytes, _ := json.Marshal(map[string]any{
			"actor": map[string]string{"kind": "session", "id": claimant},
		})
		reqBody := string(reqBodyBytes)

		for _, rt := range routes {
			for _, pf := range prefers {
				ansKey := fmt.Sprintf("%s/%s/%s", v.name, rt.name, pf.name)
				idemKey := fmt.Sprintf("ahst-%s-%s-%s-%s", suiteName, v.name, rt.name, pf.name)
				res.mainIdemKeys = append(res.mainIdemKeys, idemKey)

				beforeKey := readR4APIHostKeyState(t, pool, idemKey)
				if beforeKey.count != 0 {
					t.Fatalf("%s %s: pre-existing request_keys row found before fresh execution (count=%d)", host.label, ansKey, beforeKey.count)
				}

				extra := http.Header{"Idempotency-Key": {idemKey}}
				if pf.header != "" {
					extra.Set("Prefer", pf.header)
				}
				ua := fmt.Sprintf("ahst-%s-%s-%s-%s", suiteName, v.name, rt.name, pf.name)
				ans, win, logLines := host.sendAgentRequest(t, rt.method, rt.path(sc.issueKey), reqBody, extra, ua)

				dec := decodeR4APIHostNil503(t, host.label+" "+ansKey, ans)
				res.decoded[ansKey] = dec
				res.reqLogs[ansKey] = logLines

				afterKey := readR4APIHostKeyState(t, pool, idemKey)
				res.keyAfterCounts[ansKey] = afterKey.count
				if rt.keyed {
					if got := ans.header.Get("Idempotency-Key"); got != idemKey {
						t.Errorf("%s %s: keyed route echoed Idempotency-Key=%q, want %q", host.label, ansKey, got, idemKey)
					}
					if rep := ans.header.Get("Idempotency-Replayed"); rep != "" {
						t.Errorf("%s %s: fresh nil-503 must not carry Idempotency-Replayed=%q", host.label, ansKey, rep)
					}
					if afterKey.status != nil && *afterKey.status == http.StatusServiceUnavailable {
						t.Errorf("%s %s: ordinary nil-503 must not be stored as a retained 503 answer in request_keys", host.label, ansKey)
					}
					if afterKey.hasResponse {
						t.Errorf("%s %s: ordinary nil-503 must not retain response bytes in request_keys", host.label, ansKey)
					}
					if afterKey.hasRecovery || afterKey.committed {
						t.Errorf("%s %s: uncommitted nil-503 must leave no recovery or committed mark (recovery=%t committed=%t)",
							host.label, ansKey, afterKey.hasRecovery, afterKey.committed)
					}
				} else {
					if got := ans.header.Get("Idempotency-Key"); got != "" {
						t.Errorf("%s %s: natively unkeyed route must not echo Idempotency-Key=%q", host.label, ansKey, got)
					}
					if afterKey.count != 0 {
						t.Errorf("%s %s: natively unkeyed route must create no request_keys row (count=%d)", host.label, ansKey, afterKey.count)
					}
				}

				// The natively unkeyed route reads no key: it names none back and stores no row, so
				// the compatibility list takes its request as unkeyed.
				sentHeader := extra
				if !rt.keyed {
					sentHeader = extra.Clone()
					sentHeader.Del("Idempotency-Key")
				}
				res.obs.Answers[ansKey] = identifierObservedAnswer{
					Method:      rt.method,
					Status:      ans.status,
					Header:      ans.header,
					Body:        ans.body,
					Window:      win,
					BuildCommit: host.commit,
					Sent: host.sentRequest(identifierBuiltRequest{
						Method: rt.method, Path: rt.path(sc.issueKey), Body: reqBody, Headers: sentHeader, Credential: credSharedAgent,
					}, rt.pattern),
				}
				parsed, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
				if err != nil {
					t.Fatalf("%s %s: parse logs: %v", host.label, ansKey, err)
				}
				var accessRaw []string
				for _, a := range parsed.Access {
					if a.UserAgent == ua {
						accessRaw = append(accessRaw, a.Raw)
					}
				}
				if len(accessRaw) != 1 {
					t.Errorf("%s %s: expected 1 access log line for user_agent=%s, got %d", host.label, ansKey, ua, len(accessRaw))
				}
				entries := parseR4LogEntries(accessRaw, win)
				for _, entry := range entries {
					if gotBytes, _ := entry.Attrs["bytes"].(string); gotBytes != strconv.Itoa(len(ans.body)) {
						t.Errorf("%s %s: access log bytes=%q != response body length %d", host.label, ansKey, gotBytes, len(ans.body))
					}
				}
				res.obs.Logs["access/"+ansKey] = entries
			}
		}
	}
	res.obs.Window = identifierTimeWindow{Start: passStart, End: time.Now().UTC().Add(identifierWindowMargin)}

	// A nil-503 pass changes no row of any table; its window, empty, is also compared.
	effects := window.end(t)
	for _, table := range slices.Sorted(maps.Keys(effects.Tables)) {
		t.Errorf("%s %s nil-503 pass: changed %d rows of table %s", host.label, suiteName, len(effects.Tables[table]), table)
	}
	r4ObserveWindow(&res.obs, "pass", effects)
	assertR4APIHostSeededClaimsPreserved(t, host.label+" after "+suiteName, pool, seeded)

	// The seeded claims' rows, read whole after the window: W's, B's and H's passes run in turn on
	// one database, so a column an upgrade or a lifecycle request changed outside every window
	// differs between the sides' reads.
	res.obs.Tables["issues"] = r4APIHostWholeRows(t, pool, "issues", []string{"key"},
		"project_key = $1 AND key = ANY($2)", r4APIHostProjectKey, seededKeys)
	res.obs.Tables["events"] = r4APIHostWholeRows(t, pool, "events", []string{"id"},
		"issue_key = ANY($1)", seededKeys)
	res.obs.Tables["request_keys"] = r4APIHostWholeRows(t, pool, "request_keys", []string{"login", "idempotency_key"},
		"idempotency_key = ANY($1)", res.mainIdemKeys)

	return res
}

// r4APIHostWholeRows is every row of table where whereSQL holds, each whole, keyed by its
// pkColumns' values and in their order.
func r4APIHostWholeRows(t *testing.T, pool *pgxpool.Pool, table string, pkColumns []string, whereSQL string, args ...any) []r4TableRow {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	order := make([]string, len(pkColumns))
	for i, column := range pkColumns {
		if !isSafeSQLIdent(column) {
			t.Fatalf("r4APIHostWholeRows(%s): invalid column %q", table, column)
		}
		order[i] = `"` + column + `"`
	}
	if !isSafeSQLIdent(table) {
		t.Fatalf("r4APIHostWholeRows: invalid table %q", table)
	}
	rows, err := pool.Query(context.Background(),
		fmt.Sprintf(`SELECT row_to_json(r)::text FROM "%s" r WHERE %s ORDER BY %s`, table, whereSQL, strings.Join(order, ", ")), args...)
	if err != nil {
		t.Fatalf("r4APIHostWholeRows(%s): %v", table, err)
	}
	defer rows.Close()
	var out []r4TableRow
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("r4APIHostWholeRows(%s) scan: %v", table, err)
		}
		decoded, err := decodeStrictJSON([]byte(raw))
		if err != nil {
			t.Fatalf("r4APIHostWholeRows(%s) decode: %v", table, err)
		}
		columns, _ := decoded.(map[string]any)
		key := make([]string, len(pkColumns))
		for i, column := range pkColumns {
			key[i] = fmt.Sprintf("%s=%v", column, columns[column])
		}
		out = append(out, r4TableRow{Key: strings.Join(key, ","), Columns: columns})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("r4APIHostWholeRows(%s) rows: %v", table, err)
	}
	return out
}

// verifyR4APIHostKeyLifecycle exercises re-execution after best-effort key release and
// verifies that pre-existing committed, committed-without-answer (KEY_COMMITTED) and
// in-flight leased (KEY_IN_FLIGHT) keys retain their native semantics under nil Envoy.
func verifyR4APIHostKeyLifecycle(t *testing.T, host *r4APIHostProcess, pool *pgxpool.Pool, suiteName string, sampleSeeded r4APIHostSeededClaim) {
	t.Helper()
	ctx := context.Background()

	for _, rt := range r4APIHostClaimRoutes() {
		if !rt.keyed {
			continue
		}
		reexecKey := fmt.Sprintf("ahst-reexec-%s-%s-%s", suiteName, host.role, rt.name)
		firstBody, _ := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": "ahst-reexec-a-" + rt.name}})
		secondBody, _ := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": "ahst-reexec-b-" + rt.name}})

		before := readR4APIHostKeyState(t, pool, reexecKey)
		if before.count != 0 {
			t.Fatalf("%s re-exec %s: unexpected pre-existing key row", host.label, rt.name)
		}
		firstAns, _, _ := host.sendAgentRequest(t, rt.method, rt.path(sampleSeeded.issueKey), string(firstBody),
			http.Header{"Idempotency-Key": {reexecKey}}, "ahst-reexec-1-"+rt.name)
		_ = decodeR4APIHostNil503(t, host.label+" re-exec-1 "+rt.name, firstAns)
		if got := firstAns.header.Get("Idempotency-Key"); got != reexecKey {
			t.Errorf("%s re-exec-1 %s: Idempotency-Key=%q, want %q", host.label, rt.name, got, reexecKey)
		}
		afterFirst := readR4APIHostKeyState(t, pool, reexecKey)
		t.Logf("apihost-key-bookkeeping role=%s suite=%s route=%s before_count=%d after_first_count=%d after_first_status=%v",
			host.role, suiteName, rt.name, before.count, afterFirst.count, afterFirst.status)
		if afterFirst.status != nil && *afterFirst.status == http.StatusServiceUnavailable {
			t.Errorf("%s re-exec-1 %s: manufactured retained 503 row", host.label, rt.name)
		}
		if afterFirst.count == 0 {
			repeatAns, _, _ := host.sendAgentRequest(t, rt.method, rt.path(sampleSeeded.issueKey), string(firstBody),
				http.Header{"Idempotency-Key": {reexecKey}}, "ahst-reexec-2-"+rt.name)
			_ = decodeR4APIHostNil503(t, host.label+" re-exec-2 "+rt.name, repeatAns)
			if rep := repeatAns.header.Get("Idempotency-Replayed"); rep != "" {
				t.Errorf("%s re-exec-2 %s: repeat after release must re-execute, not replay (Idempotency-Replayed=%q)", host.label, rt.name, rep)
			}
			changedAns, _, _ := host.sendAgentRequest(t, rt.method, rt.path(sampleSeeded.issueKey), string(secondBody),
				http.Header{"Idempotency-Key": {reexecKey}}, "ahst-reexec-3-"+rt.name)
			_ = decodeR4APIHostNil503(t, host.label+" re-exec-3 "+rt.name, changedAns)
			if rep := changedAns.header.Get("Idempotency-Replayed"); rep != "" {
				t.Errorf("%s re-exec-3 %s: changed body after release must not replay", host.label, rt.name)
			}
		}
	}

	scratchTitleHash := sha256HexString("lifecycle:" + suiteName + ":" + host.role)[:12]
	scratchIssueBody, _ := json.Marshal(map[string]any{
		"project": r4APIHostProjectKey,
		"title":   fmt.Sprintf("Lifecycle %s %s %s", scratchTitleHash, suiteName, host.role),
		"force":   true,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	scratchCreate, _, _ := host.sendAgentRequest(t, http.MethodPost, "/api/v1/issues", string(scratchIssueBody), nil, "ahst-lifecycle-create-"+host.role)
	if scratchCreate.status != http.StatusCreated {
		t.Fatalf("%s lifecycle scratch issue: status=%d", host.label, scratchCreate.status)
	}
	var scratchIssue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(scratchCreate.body, &scratchIssue); err != nil || scratchIssue.Key == "" {
		t.Fatalf("%s decode lifecycle scratch issue: %v", host.label, err)
	}
	scratchClaimPath := "/api/v2/issues/" + url.PathEscape(scratchIssue.Key) + "/claim"
	commitKey := fmt.Sprintf("ahst-committed-%s-%s", suiteName, host.role)
	commitBody, _ := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": "ahst-lifecycle-holder-" + host.role}})

	committedAns, _, _ := host.sendAgentRequest(t, http.MethodPut, scratchClaimPath, string(commitBody),
		http.Header{"Idempotency-Key": {commitKey}}, "ahst-lifecycle-commit-"+host.role)
	if committedAns.status != http.StatusOK {
		t.Fatalf("%s seed committed claim key: status=%d, want 200", host.label, committedAns.status)
	}
	var beforeCommittedRow string
	if err := pool.QueryRow(ctx, `SELECT row_to_json(r)::text FROM request_keys r WHERE idempotency_key = $1`, commitKey).Scan(&beforeCommittedRow); err != nil {
		t.Fatalf("%s read committed key row: %v", host.label, err)
	}
	replayAns, _, _ := host.sendAgentRequest(t, http.MethodPut, scratchClaimPath, string(commitBody),
		http.Header{"Idempotency-Key": {commitKey}}, "ahst-lifecycle-replay-"+host.role)
	if replayAns.status != http.StatusOK || replayAns.header.Get("Idempotency-Replayed") != "?1" {
		t.Errorf("%s pre-existing committed key replay: status=%d replayed=%q, want 200 ?1",
			host.label, replayAns.status, replayAns.header.Get("Idempotency-Replayed"))
	}
	var afterCommittedRow string
	if err := pool.QueryRow(ctx, `SELECT row_to_json(r)::text FROM request_keys r WHERE idempotency_key = $1`, commitKey).Scan(&afterCommittedRow); err != nil {
		t.Fatalf("%s re-read committed key row: %v", host.label, err)
	}
	if beforeCommittedRow != afterCommittedRow {
		t.Errorf("%s pre-existing committed key row changed on replay", host.label)
	}

	if _, err := pool.Exec(ctx, `
		UPDATE request_keys
		SET status = NULL, headers = NULL, response = NULL, leased_at = now() - interval '1 hour'
		WHERE idempotency_key = $1`, commitKey); err != nil {
		t.Fatalf("%s age committed key for KEY_COMMITTED check: %v", host.label, err)
	}
	kcAns, _, _ := host.sendAgentRequest(t, http.MethodPut, scratchClaimPath, string(commitBody),
		http.Header{"Idempotency-Key": {commitKey}}, "ahst-lifecycle-kc-"+host.role)
	kcBody, parseErr := parseRefusalBody(kcAns.body)
	if kcAns.status != http.StatusConflict || parseErr != nil || kcBody.Code != "KEY_COMMITTED" || kcAns.header.Get("Idempotency-Key") != commitKey {
		t.Errorf("%s pre-existing committed-without-answer key: status=%d code=%q key=%q, want 409 KEY_COMMITTED %q",
			host.label, kcAns.status, kcBody.Code, kcAns.header.Get("Idempotency-Key"), commitKey)
	}
	if st := readR4APIHostKeyState(t, pool, commitKey); st.count != 1 || !st.committed {
		t.Errorf("%s pre-existing committed key row must remain preserved after KEY_COMMITTED (count=%d committed=%t)",
			host.label, st.count, st.committed)
	}

	if _, err := pool.Exec(ctx, `
		UPDATE request_keys
		SET leased_at = now()
		WHERE idempotency_key = $1`, commitKey); err != nil {
		t.Fatalf("%s refresh lease for KEY_IN_FLIGHT check: %v", host.label, err)
	}
	ifAns, _, _ := host.sendAgentRequest(t, http.MethodPut, scratchClaimPath, string(commitBody),
		http.Header{"Idempotency-Key": {commitKey}}, "ahst-lifecycle-inflight-"+host.role)
	ifBody, parseErr := parseRefusalBody(ifAns.body)
	if ifAns.status != http.StatusConflict || parseErr != nil || ifBody.Code != "KEY_IN_FLIGHT" || ifAns.header.Get("Idempotency-Key") != commitKey {
		t.Errorf("%s pre-existing leased key: status=%d code=%q key=%q, want 409 KEY_IN_FLIGHT %q",
			host.label, ifAns.status, ifBody.Code, ifAns.header.Get("Idempotency-Key"), commitKey)
	}
	if st := readR4APIHostKeyState(t, pool, commitKey); st.count != 1 || !st.leased {
		t.Errorf("%s pre-existing leased key row must remain preserved (count=%d leased=%t)", host.label, st.count, st.leased)
	}
}

// checkR4APIHostHAssertions evaluates H's fresh-output and log assertions against one answer.
// Returning failures rather than failing directly lets W and B run the exact same checks as
// required unsafe-baseline negative controls.
func checkR4APIHostHAssertions(caseID string, v r4APIHostVariant, ans httpAnswer, dec r4APIHostDecoded503, logLines []string) []string {
	var problems []string
	trimmedTitle := v.trimmedOriginTitle()

	wantHolder := "session " + v.holderID
	if v.expectHolderWords {
		wantHolder = "session " + r4LoneCRWords
	}
	wantTitle := trimmedTitle
	if v.expectTitlePrepared {
		wantTitle = r4StringLoneCRToLF(trimmedTitle)
	}
	wantPhrase := wantHolder
	if wantTitle != "" {
		wantPhrase = wantHolder + " (" + wantTitle + ")"
	}
	wantErr := r4APIHostNilPrefix + wantPhrase + r4APIHostNilSuffix

	if r4StringHoldsLoneCR(dec.errorText) {
		problems = append(problems, fmt.Sprintf("%s: fresh nil-503 error still holds a raw lone CR (sha=%s len=%d)",
			caseID, sha256HexString(dec.errorText)[:16], len(dec.errorText)))
	}
	if dec.errorText != wantErr {
		problems = append(problems, fmt.Sprintf("%s: fresh nil-503 error mismatch (got_sha=%s len=%d want_sha=%s len=%d)",
			caseID, sha256HexString(dec.errorText)[:16], len(dec.errorText), sha256HexString(wantErr)[:16], len(wantErr)))
	}

	var tokens []identifierSideTokenPair
	if v.expectHolderWords {
		tokens = append(tokens, identifierSideTokenPair{
			FieldID: "claim.actor.id",
			Left:    v.holderLeft,
			Right:   v.holderRight,
		})
	}
	if len(tokens) > 0 {
		findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
			CaseID: caseID,
			Tokens: tokens,
		})
		if len(findings) != 0 {
			problems = append(problems, fmt.Sprintf("%s: layered R4 leak scan failed: %s", caseID, formatLeakFindingsSummary(findings)))
		}
	}
	return problems
}

func r4APIHostCheckDualTransform(holderID, trimmedTitle string) func(left, right any) error {
	return func(left, right any) error {
		bVal, bOK := left.(string)
		hVal, hOK := right.(string)
		if !bOK || !hOK {
			return fmt.Errorf("expected string values, got left=%T right=%T", left, right)
		}
		if !strings.Contains(bVal, holderID) {
			return fmt.Errorf("B error does not contain raw lone-CR holder ID (b_sha=%s)", sha256HexString(bVal)[:16])
		}
		if !strings.Contains(bVal, trimmedTitle) {
			return fmt.Errorf("B error does not contain raw lone-CR title (b_sha=%s)", sha256HexString(bVal)[:16])
		}
		onlyID := strings.ReplaceAll(bVal, holderID, r4LoneCRWords)
		onlyTitle := strings.ReplaceAll(bVal, trimmedTitle, r4StringLoneCRToLF(trimmedTitle))
		wantBoth := strings.ReplaceAll(onlyID, trimmedTitle, r4StringLoneCRToLF(trimmedTitle))
		switch hVal {
		case bVal:
			return fmt.Errorf("H equals B: missing both P06 holder-ID protection and P16 title preparation (sha=%s)", sha256HexString(hVal)[:16])
		case onlyID:
			return fmt.Errorf("H protected holder ID but omitted P16 title preparation (sha=%s)", sha256HexString(hVal)[:16])
		case onlyTitle:
			return fmt.Errorf("H prepared title but omitted P06 holder-ID protection (sha=%s)", sha256HexString(hVal)[:16])
		}
		if hVal != wantBoth {
			return fmt.Errorf("H does not equal P06+P16(B) (h_sha=%s len=%d want_sha=%s len=%d)",
				sha256HexString(hVal)[:16], len(hVal), sha256HexString(wantBoth)[:16], len(wantBoth))
		}
		return nil
	}
}

func buildR4APIHostComparisonConfigs(
	seeded []r4APIHostSeededClaim,
	bPass, hPass r4APIHostPassResult,
) (wToBCfg, bToHCfg r4ComparisonConfig) {
	wToBCfg = r4ComparisonConfig{
		LogTimestampAttrs: map[string]identifierTimestampBinding{},
		LogRunScopedAttrs: map[string]func(left, right string) error{},
	}
	bToHCfg = r4ComparisonConfig{
		AnswerConfigs:     map[string]identifierComparisonConfig{},
		LogTimestampAttrs: map[string]identifierTimestampBinding{},
		LogRunScopedAttrs: map[string]func(left, right string) error{},
	}

	routes := r4APIHostClaimRoutes()
	prefers := r4APIHostPreferModes()
	for _, sc := range seeded {
		v := sc.variant
		trimmedTitle := v.trimmedOriginTitle()
		for _, rt := range routes {
			for _, pf := range prefers {
				ansKey := fmt.Sprintf("%s/%s/%s", v.name, rt.name, pf.name)
				stream := "access/" + ansKey
				for _, cfg := range []*r4ComparisonConfig{&wToBCfg, &bToHCfg} {
					cfg.LogTimestampAttrs[stream+".time"] = identifierTimestampBinding{}
					cfg.LogRunScopedAttrs[stream+".elapsed_ms"] = r4APIHostNonNegativeIntAttr
					cfg.LogRunScopedAttrs[stream+".db_ms"] = r4APIHostNonNegativeIntAttr
					cfg.LogRunScopedAttrs[stream+".db_wait_ms"] = r4APIHostNonNegativeIntAttr
					cfg.LogRunScopedAttrs[stream+".roster_wait_ms"] = r4APIHostNonNegativeIntAttr
					cfg.LogRunScopedAttrs[stream+".peer"] = r4APIHostLoopbackPeerAttr
					cfg.LogRunScopedAttrs[stream+".address"] = r4APIHostLoopbackPeerAttr
				}
				// W and B can execute slightly different internal statement counts across releases,
				// while B and H must match db_calls directly.
				wToBCfg.LogRunScopedAttrs[stream+".db_calls"] = r4APIHostNonNegativeIntAttr

				transformed := v.expectHolderWords || v.expectTitlePrepared
				switch {
				case v.expectHolderWords && v.expectTitlePrepared:
					bToHCfg.AnswerConfigs[ansKey] = identifierComparisonConfig{
						R4Permissions: []identifierR4Permission{{
							RuleID: "P06+P16-claim-holder-id-and-title",
							Path:   "$.error",
							Check:  r4APIHostCheckDualTransform(v.holderID, trimmedTitle),
						}},
					}
				case v.expectTitlePrepared:
					bToHCfg.Permitted = append(bToHCfg.Permitted, r4PermittedTransform{
						RuleID:   "P16-claim-holder-title",
						Location: r4JSONLocation(ansKey, "$.error"),
						Kind:     r4TransformLoneCRToLF,
						Slot:     trimmedTitle,
					})
				case v.expectHolderWords:
					bToHCfg.Permitted = append(bToHCfg.Permitted, r4PermittedTransform{
						RuleID:   "P06-claim-holder-id",
						Location: r4JSONLocation(ansKey, "$.error"),
						Kind:     r4TransformWholeIdentifier,
						Slot:     v.holderID,
					})
				}
				// For transformed answers, bind access.bytes to each side's actual observed body length;
				// for safe answers, leave access.bytes unbound so the comparator checks exact equality.
				if transformed {
					bLen := strconv.Itoa(len(bPass.obs.Answers[ansKey].Body))
					hLen := strconv.Itoa(len(hPass.obs.Answers[ansKey].Body))
					bToHCfg.LogRunScopedAttrs[stream+".bytes"] = func(left, right string) error {
						if left != bLen || right != hLen {
							return fmt.Errorf("access bytes left=%q right=%q, want left=%q right=%q", left, right, bLen, hLen)
						}
						return nil
					}
				}
			}
		}
	}
	return wToBCfg, bToHCfg
}

func r4APIHostNonNegativeIntAttr(left, right string) error {
	lv, lErr := strconv.Atoi(left)
	rv, rErr := strconv.Atoi(right)
	if lErr != nil || rErr != nil || lv < 0 || rv < 0 {
		return fmt.Errorf("invalid non-negative int left=%q right=%q", left, right)
	}
	return nil
}

func r4APIHostLoopbackPeerAttr(left, right string) error {
	for _, v := range []string{left, right} {
		if !strings.HasPrefix(v, "127.0.0.1") && !strings.HasPrefix(v, "[::1]") && v != "::1" {
			return fmt.Errorf("non-loopback access peer %q", v)
		}
	}
	return nil
}

// verifyR4APIHostComparatorCorruptions proves the R4 comparator rejects unexplained body
// members, manufactured structured claim members, unexpected error changes and stored claim
// mutations on an actual observed API-host answer pair.
func verifyR4APIHostComparatorCorruptions(t *testing.T, suiteName string, bPass, hPass r4APIHostPassResult, safeAnsKey string) {
	t.Helper()
	bAns, okB := bPass.obs.Answers[safeAnsKey]
	hAns, okH := hPass.obs.Answers[safeAnsKey]
	if !okB || !okH {
		t.Fatalf("comparator corruption control: missing safe answer %s", safeAnsKey)
	}
	makePair := func(mutBody []byte, mutIssues []r4TableRow) (r4Observation, r4Observation) {
		bObs := r4Observation{
			Role:    "B",
			Answers: map[string]identifierObservedAnswer{safeAnsKey: bAns},
			Tables:  map[string][]r4TableRow{"issues": bPass.obs.Tables["issues"]},
			Window:  bPass.obs.Window,
		}
		hMut := hAns
		if mutBody != nil {
			hMut.Body = mutBody
			hMut.Header = hAns.Header.Clone()
			hMut.Header.Set("Content-Length", strconv.Itoa(len(mutBody)))
		}
		issues := hPass.obs.Tables["issues"]
		if mutIssues != nil {
			issues = mutIssues
		}
		hObs := r4Observation{
			Role:    "H",
			Answers: map[string]identifierObservedAnswer{safeAnsKey: hMut},
			Tables:  map[string][]r4TableRow{"issues": issues},
			Window:  hPass.obs.Window,
		}
		return bObs, hObs
	}

	var obj map[string]any
	if err := json.Unmarshal(hAns.Body, &obj); err != nil {
		t.Fatalf("corruption control decode: %v", err)
	}

	obj["unexpected_extra"] = "corrupted"
	unknownBody, _ := json.Marshal(obj)
	unknownBody = append(unknownBody, '\n')
	bObs, hObs := makePair(unknownBody, nil)
	if res := compareR4BToH(bObs, hObs, r4ComparisonConfig{Control: true}); res.Equal {
		t.Errorf("%s comparator corruption control failed: unknown JSON member was not rejected", suiteName)
	}

	delete(obj, "unexpected_extra")
	obj["claim"] = map[string]any{"actor": map[string]any{"kind": "session", "id": "manufactured"}}
	claimBody, _ := json.Marshal(obj)
	claimBody = append(claimBody, '\n')
	bObs, hObs = makePair(claimBody, nil)
	if res := compareR4BToH(bObs, hObs, r4ComparisonConfig{Control: true}); res.Equal {
		t.Errorf("%s comparator corruption control failed: manufactured claim member was not rejected", suiteName)
	}

	delete(obj, "claim")
	obj["error"] = fmt.Sprint(obj["error"]) + " corrupted"
	errBody, _ := json.Marshal(obj)
	errBody = append(errBody, '\n')
	bObs, hObs = makePair(errBody, nil)
	if res := compareR4BToH(bObs, hObs, r4ComparisonConfig{Control: true}); res.Equal {
		t.Errorf("%s comparator corruption control failed: unexplained error mutation was not rejected", suiteName)
	}

	if len(hPass.obs.Tables["issues"]) > 0 {
		mutRows := slices.Clone(hPass.obs.Tables["issues"])
		mutCols := maps.Clone(mutRows[0].Columns)
		mutCols["claimed_by"] = map[string]any{"kind": "session", "id": "mutated-holder"}
		mutRows[0] = r4TableRow{Key: mutRows[0].Key, Columns: mutCols}
		bObs, hObs = makePair(nil, mutRows)
		if res := compareR4BToH(bObs, hObs, r4ComparisonConfig{Control: true}); res.Equal {
			t.Errorf("%s comparator corruption control failed: stored issues.claimed_by mutation was not rejected", suiteName)
		}
	}
}

func r4APIHostRunSuite(t *testing.T, h *identifierRefusalsHarness, suiteName string, variants []r4APIHostVariant) {
	t.Helper()
	dbURL := storetest.Empty(t)
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("open pgxpool for api-host suite %s: %v", suiteName, err)
	}
	t.Cleanup(pool.Close)

	seeded := make([]r4APIHostSeededClaim, len(variants))
	var (
		wPass   *r4APIHostPassResult
		bPass   *r4APIHostPassResult
		hPass   r4APIHostPassResult
		hAllLog string
	)

	preStage := startR4PreStageSeederProcess(t, h.Inputs.PreStageSeed, h.Rig, dbURL)
	r4APIHostEnsureSeedProject(t, preStage)
	preStageSeeded := r4APIHostSeedSubset(t, preStage, pool, true, false, suiteName, variants, seeded)
	assertR4APIHostSeededClaimsPreserved(t, preStage.label+" post-write", pool, preStageSeeded)
	preStage.stop(t)

	// The rehearsal runs no W: its historical warning build writes W's fixtures and answers nothing
	// any comparison reads.
	raw := r4ExpectsRaw(h)
	wInput := h.Inputs.Warning
	if !identifierRunsWarning(h) {
		wInput = h.Inputs.HistoricalWarningSeed
	}
	wHost := startR4APIHostProcess(t, "W", wInput, h.Rig, dbURL)
	assertR4APIHostSeededClaimsPreserved(t, wHost.label+" post-prestage-upgrade", pool, preStageSeeded)
	r4APIHostSeedSubset(t, wHost, pool, false, true, suiteName, variants, seeded)
	assertR4APIHostSeededClaimsPreserved(t, wHost.label+" post-W-writes-prestage-unchanged", pool, preStageSeeded)
	for i, sc := range seeded {
		if sc.issueKey == "" {
			t.Fatalf("%s: variant %s was not seeded", suiteName, variants[i].name)
		}
	}
	if identifierRunsWarning(h) {
		wp := runR4APIHostPass(t, wHost, pool, suiteName, seeded)
		verifyR4APIHostKeyLifecycle(t, wHost, pool, suiteName, seeded[0])
		assertR4APIHostSeededClaimsPreserved(t, wHost.label+" post-lifecycle", pool, seeded)
		wPass = &wp
		r4APIHostRequireUnsafeControls(t, "W", suiteName, seeded, wPass)
	}
	wHost.stop(t)

	upgradedFrom := "W"
	if identifierRunsBase(h) {
		bHost := startR4APIHostProcess(t, "B", h.Inputs.Base, h.Rig, dbURL)
		assertR4APIHostSeededClaimsPreserved(t, bHost.label+" post-W-upgrade", pool, seeded)
		bp := runR4APIHostPass(t, bHost, pool, suiteName, seeded)
		verifyR4APIHostKeyLifecycle(t, bHost, pool, suiteName, seeded[0])
		assertR4APIHostSeededClaimsPreserved(t, bHost.label+" post-lifecycle", pool, seeded)
		bHost.stop(t)
		bPass = &bp
		// In the rehearsal B's answers are the head's expectation, not a control the head must refuse.
		if !raw {
			r4APIHostRequireUnsafeControls(t, "B", suiteName, seeded, bPass)
		}
		upgradedFrom = "B"
	}

	var hHost *r4APIHostProcess
	if raw {
		hHost = identifierRehearsalAPIHostHead(t, h, dbURL)
	} else {
		hHost = startR4APIHostProcess(t, h.Inputs.Head.Role, h.Inputs.Head, h.Rig, dbURL)
	}
	assertR4APIHostSeededClaimsPreserved(t, hHost.label+" post-"+upgradedFrom+"-upgrade", pool, seeded)
	hPass = runR4APIHostPass(t, hHost, pool, suiteName, seeded)
	verifyR4APIHostKeyLifecycle(t, hHost, pool, suiteName, seeded[0])
	assertR4APIHostSeededClaimsPreserved(t, hHost.label+" post-lifecycle", pool, seeded)
	hAllLog = hHost.proc.Output.String()
	hHost.stop(t)

	if raw {
		// The rehearsal holds the head to B's bytes (r4AssertRaw below) in place of the enforcement
		// build's fresh-output, holder-words and stderr assertions, and its lone-CR answers must
		// differ from those of the enforcing P's API-host harness on the same database.
		pBin, pCommit := identifierRehearsalPAPIHost(t)
		pHost := startR4APIHostProcessLabelled(t, "P", "API-host harness against "+pCommit, pBin, pCommit, h.Rig, dbURL)
		pPass := runR4APIHostPass(t, pHost, pool, suiteName, seeded)
		pHost.stop(t)
		identifierRehearsalCompareAPIHostWithP(t, suiteName, seeded, hHost.commit, hPass, pCommit, pPass)
		caseID := "claim-title/unconfigured/api-host/" + suiteName
		_, bToHCfg := buildR4APIHostComparisonConfigs(seeded, *bPass, hPass)
		r4AssertRaw(t, caseID, bPass.obs, hPass.obs, bToHCfg)
		verifyR4APIHostComparatorCorruptions(t, suiteName, *bPass, hPass, fmt.Sprintf("%s/v1-post/nopref", variants[0].name))
		return
	}

	for _, sc := range seeded {
		v := sc.variant
		for _, rt := range r4APIHostClaimRoutes() {
			for _, pf := range r4APIHostPreferModes() {
				ansKey := fmt.Sprintf("%s/%s/%s", v.name, rt.name, pf.name)
				ans := hPass.obs.Answers[ansKey]
				problems := checkR4APIHostHAssertions(h.Inputs.Head.Role+"/"+suiteName+"/"+ansKey, v,
					httpAnswer{status: ans.Status, header: ans.Header, body: ans.Body},
					hPass.decoded[ansKey], hPass.reqLogs[ansKey])
				for _, p := range problems {
					t.Error(p)
				}
			}
		}
	}

	var allHolderTokens []identifierSideTokenPair
	for _, v := range variants {
		if v.expectHolderWords {
			allHolderTokens = append(allHolderTokens, identifierSideTokenPair{
				FieldID: "claim.actor.id:" + v.name,
				Left:    v.holderLeft,
				Right:   v.holderRight,
			})
		}
	}
	if len(allHolderTokens) > 0 {
		allLines := strings.Split(hAllLog, "\n")
		if findings := scanDispatchLogLines(allLines, identifierLeakScanConfig{
			CaseID: "apihost-stderr/" + suiteName,
			Tokens: allHolderTokens,
		}); len(findings) != 0 {
			t.Errorf("%s API-host stderr layered leak scan failed: %s", suiteName, formatLeakFindingsSummary(findings))
		}
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	left := wPass
	var bObs *r4Observation
	if bPass != nil {
		left, bObs = bPass, &bPass.obs
	}
	wToBCfg, bToHCfg := buildR4APIHostComparisonConfigs(seeded, *left, hPass)
	caseID := "claim-title/unconfigured/api-host/" + suiteName
	identifierInventoryLabel(t, caseID)
	c := r4CompareWithHead(&wPass.obs, bObs, hPass.obs, wToBCfg, bToHCfg)
	c.log(t, caseID)
	for _, failure := range c.failures(caseID) {
		t.Error(failure)
	}

	safeAnsKey := fmt.Sprintf("%s/v1-post/nopref", variants[0].name)
	verifyR4APIHostComparatorCorruptions(t, suiteName, *left, hPass, safeAnsKey)
}

// r4APIHostRequireUnsafeControls holds each transformed answer of a pass that is not the head's
// (W's or B's) to fail the head's fresh-output and log assertions.
func r4APIHostRequireUnsafeControls(t *testing.T, role, suiteName string, seeded []r4APIHostSeededClaim, pass *r4APIHostPassResult) {
	t.Helper()
	for _, sc := range seeded {
		v := sc.variant
		if !v.expectTitlePrepared && !v.expectHolderWords {
			continue
		}
		for _, rt := range r4APIHostClaimRoutes() {
			for _, pf := range r4APIHostPreferModes() {
				ansKey := fmt.Sprintf("%s/%s/%s", v.name, rt.name, pf.name)
				ans := pass.obs.Answers[ansKey]
				problems := checkR4APIHostHAssertions(role+"-neg/"+suiteName+"/"+ansKey, v,
					httpAnswer{status: ans.Status, header: ans.Header, body: ans.Body},
					pass.decoded[ansKey], pass.reqLogs[ansKey])
				if len(problems) == 0 {
					t.Errorf("unsafe %s control %s/%s unexpectedly passed H's fresh-output/log assertions", role, suiteName, ansKey)
				}
			}
		}
	}
}
