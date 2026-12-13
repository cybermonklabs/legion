//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "upload-clients",
		Modes:       []string{idRefModeComplete, idRefModeProduction},
		Implemented: true,
		Run:         famUploadRun,
	})
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "client",
		Modes:       []string{idRefModeComplete, idRefModeProduction},
		Implemented: true,
		Run:         famClientRun,
	})
}

type famClientAttemptRecord struct {
	TargetRole  string
	Method      string
	Path        string
	ContentType string
	KeySHA256   string
	HasKey      bool
	BodySHA256  string
	RawBody     []byte
	Status      int
	Code        string
	KeyEchoed   bool
	Dropped     bool
}

type famClientStep struct {
	Target        *identifierRoleStack
	Drop          bool
	BeforeForward func()
}

type famClientProxy struct {
	server        *httptest.Server
	defaultTarget *identifierRoleStack
	uploadPath    string
	steps         []famClientStep
	mu            sync.Mutex
	attempts      []famClientAttemptRecord
}

func famClientStartProxy(t *testing.T, defaultTarget *identifierRoleStack, uploadPath string, steps []famClientStep) *famClientProxy {
	t.Helper()
	p := &famClientProxy{
		defaultTarget: defaultTarget,
		uploadPath:    uploadPath,
		steps:         steps,
	}
	client := &http.Client{
		Transport:     &http.Transport{DisableCompression: true},
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(func() { client.Transport.(*http.Transport).CloseIdleConnections() })

	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read request body", http.StatusBadGateway)
			return
		}
		isUpload := r.Method == http.MethodPost && r.URL.Path == p.uploadPath
		target := p.defaultTarget
		drop := false
		var beforeForward func()
		attemptIdx := -1
		if isUpload {
			p.mu.Lock()
			attemptIdx = len(p.attempts)
			if attemptIdx < len(p.steps) {
				target = p.steps[attemptIdx].Target
				drop = p.steps[attemptIdx].Drop
				beforeForward = p.steps[attemptIdx].BeforeForward
			} else if len(p.steps) > 0 {
				target = p.steps[len(p.steps)-1].Target
			}
			p.mu.Unlock()
		}
		if beforeForward != nil {
			beforeForward()
		}

		outURL := target.Process.url(r.URL.RequestURI())
		outReq, err := http.NewRequestWithContext(r.Context(), r.Method, outURL, bytes.NewReader(bodyBytes))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		outReq.Host = idRefCanonicalHost
		for k, vals := range r.Header {
			for _, v := range vals {
				outReq.Header.Add(k, v)
			}
		}
		outReq.Header.Set("Accept-Encoding", "identity")
		resp, err := client.Do(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		respBody, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}

		if isUpload {
			key := r.Header.Get("Idempotency-Key")
			keySHA := ""
			if key != "" {
				sum := sha256.Sum256([]byte(key))
				keySHA = hex.EncodeToString(sum[:])
			}
			bodySum := sha256.Sum256(bodyBytes)
			code := ""
			if rb, parseErr := parseRefusalBody(respBody); parseErr == nil {
				code = rb.Code
			}
			p.mu.Lock()
			p.attempts = append(p.attempts, famClientAttemptRecord{
				TargetRole:  target.Role,
				Method:      r.Method,
				Path:        r.URL.Path,
				ContentType: r.Header.Get("Content-Type"),
				KeySHA256:   keySHA,
				HasKey:      key != "",
				BodySHA256:  hex.EncodeToString(bodySum[:]),
				RawBody:     bytes.Clone(bodyBytes),
				Status:      resp.StatusCode,
				Code:        code,
				KeyEchoed:   resp.Header.Get("Idempotency-Key") != "",
				Dropped:     drop,
			})
			p.mu.Unlock()
		}

		if drop {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, hErr := hj.Hijack(); hErr == nil {
					_ = conn.Close()
					return
				}
			}
			return
		}

		for k, vals := range resp.Header {
			if strings.EqualFold(k, "Content-Length") || strings.EqualFold(k, "Transfer-Encoding") {
				continue
			}
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBody)
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *famClientProxy) recordedAttempts() []famClientAttemptRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]famClientAttemptRecord, len(p.attempts))
	copy(out, p.attempts)
	return out
}

type famClientCLIRun struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

func famClientRunCLI(t *testing.T, cliPath, serverURL, token string, args ...string) famClientCLIRun {
	t.Helper()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun not found on PATH: %v", err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmdArgs := append([]string{cliPath}, args...)
	cmd := exec.CommandContext(ctx, bun, cmdArgs...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"TMPDIR=" + home,
		"DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + idRefSharedAgentSess,
		"DISPATCH_URL=" + serverURL,
		"DISPATCH_TOKEN=" + token,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			t.Fatalf("run dispatch CLI %v: %v", args, err)
		}
	}
	return famClientCLIRun{
		ExitCode: exitCode,
		Stdout:   stdout.Bytes(),
		Stderr:   stderr.Bytes(),
	}
}

// famClientServiceUnsettledRe matches DispatchWriteUnsettledError when its last error is a
// DispatchServiceError (such as an enforcing pre-claim 400 refusal with no Idempotency-Key echo).
var famClientServiceUnsettledRe = regexp.MustCompile(`^([A-Z][A-Z0-9_]+): (.+) \(the last of (\d+) attempts\), and an earlier attempt of the write may have reached Dispatch, so it may or may not have taken effect\.`)

type famClientParsedOutcome struct {
	Kind      string
	Code      string
	Attempts  int
	Unsettled bool
	Message   string
}

func famClientParseOutcome(stdout, stderr []byte, exitCode int) (famClientParsedOutcome, error) {
	combined := strings.TrimSpace(string(stdout))
	if combined == "" {
		combined = strings.TrimSpace(string(stderr))
	}
	if exitCode != 0 {
		if m := famClientServiceUnsettledRe.FindStringSubmatch(combined); m != nil {
			n, err := strconv.Atoi(m[3])
			if err != nil {
				return famClientParsedOutcome{}, err
			}
			return famClientParsedOutcome{
				Kind:      "unsettled-refusal",
				Code:      m[1],
				Attempts:  n,
				Unsettled: true,
				Message:   combined,
			}, nil
		}
	}
	base, err := parseDispatchCLIOutcome(stdout, stderr, exitCode)
	if err != nil {
		return famClientParsedOutcome{}, err
	}
	return famClientParsedOutcome{
		Kind:      base.Kind,
		Code:      base.Code,
		Attempts:  base.Attempts,
		Unsettled: base.Unsettled,
		Message:   base.Message,
	}, nil
}

func famUploadRun(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
	}
	cliPath := h.Inputs.Head.DispatchCLI

	const proj = "FUP0"
	fieldRowEnsureProject(t, head, proj)
	if base != nil {
		fieldRowEnsureProject(t, base, proj)
	}

	t.Run("cli-json-name", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Upload CLI JSON lone-CR")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{{Target: head}})
		head.quiesce(t, "upload-clients/cli-json-name")
		before := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"artifacts", "artifact_versions"})

		const leftTok, rightTok = "UPCLIJSONL", "UPCLIJSONR"
		loneName := leftTok + "\r" + rightTok + ".md"
		res := famClientRunCLI(t, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", loneName, "--content", "Synthetic CLI JSON document.\n", "--force")
		after := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"artifacts", "artifact_versions"})

		attempts := proxy.recordedAttempts()
		if len(attempts) != 1 {
			t.Fatalf("cli-json-name: got %d upload attempts, want 1", len(attempts))
		}
		parsedJSON, err := parseJSONRequestBody(attempts[0].RawBody)
		if err != nil || !parsedJSON.HasName || !parsedJSON.NameHasLone {
			t.Fatalf("cli-json-name: wire JSON body must hold lone CR in name (err=%v hasLone=%v)", err, parsedJSON.NameHasLone)
		}
		if attempts[0].Status != http.StatusBadRequest || attempts[0].Code != "INVALID_ARTIFACT" {
			t.Errorf("cli-json-name: H answered status=%d code=%q, want 400 INVALID_ARTIFACT", attempts[0].Status, attempts[0].Code)
		}
		if attempts[0].KeyEchoed {
			t.Errorf("cli-json-name: pre-claim refusal must not echo Idempotency-Key")
		}
		if res.ExitCode == 0 {
			t.Errorf("cli-json-name: CLI exited 0, want non-zero refusal")
		} else if out, err := famClientParseOutcome(res.Stdout, res.Stderr, res.ExitCode); err != nil || out.Kind != "refusal" || out.Code != "INVALID_ARTIFACT" {
			t.Errorf("cli-json-name: CLI outcome=%+v err=%v, want refusal INVALID_ARTIFACT", out, err)
		}
		assertEffectSnapshotEqual(t, "upload-clients/cli-json-name", before, after)
	})

	t.Run("cli-multipart-name", func(t *testing.T) {
		tmpFile := filepath.Join(t.TempDir(), "synthetic.txt")
		if err := os.WriteFile(tmpFile, []byte("Synthetic multipart payload.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runOn := func(t *testing.T, stack *identifierRoleStack) {
			t.Helper()
			issueKey, _ := fieldRowCreateIssue(t, stack, proj, "Upload CLI multipart")
			uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
			proxy := famClientStartProxy(t, stack, uploadPath, []famClientStep{{Target: stack}})
			res := famClientRunCLI(t, cliPath, proxy.server.URL, stack.Creds.PersonalPersonToken,
				"artifact", "--issue", issueKey, "--name", "UPCLIMPL\rUPCLIMPR.txt", "--path", tmpFile, "--force")
			if res.ExitCode != 0 {
				t.Fatalf("%s cli-multipart-name: exit=%d stdout=%s stderr=%s", stack.Role, res.ExitCode, string(res.Stdout), string(res.Stderr))
			}
			attempts := proxy.recordedAttempts()
			if len(attempts) != 1 || attempts[0].Status != http.StatusCreated {
				t.Fatalf("%s cli-multipart-name: attempts=%d status=%d", stack.Role, len(attempts), attempts[0].Status)
			}
			mp, err := parseMultipartRequest(attempts[0].ContentType, attempts[0].RawBody)
			if err != nil {
				t.Fatalf("%s parse multipart: %v", stack.Role, err)
			}
			namePart, ok := mp.fieldPart("name")
			if !ok || namePart.HasLoneCR || namePart.CRLFCount != 1 {
				t.Fatalf("%s cli-multipart-name: expected Bun multipart name normalized to CRLF (ok=%v lone=%v crlf=%d)", stack.Role, ok, namePart.HasLoneCR, namePart.CRLFCount)
			}
		}
		runOn(t, head)
		if base != nil {
			runOn(t, base)
		}
	})

	t.Run("cli-picture-basename", func(t *testing.T) {
		pngBytes := []byte{
			0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
			0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
			0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
			0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
			0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
			0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
			0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
			0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
			0x44, 0xae, 0x42, 0x60, 0x82,
		}
		imgPath := filepath.Join(t.TempDir(), "UPPICL\rUPPICR.png")
		if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		runOn := func(t *testing.T, stack *identifierRoleStack) {
			t.Helper()
			issueKey, _ := fieldRowCreateIssue(t, stack, proj, "Upload CLI picture")
			uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
			proxy := famClientStartProxy(t, stack, uploadPath, []famClientStep{{Target: stack}})
			res := famClientRunCLI(t, cliPath, proxy.server.URL, stack.Creds.PersonalPersonToken,
				"comment", "--issue", issueKey, "--body", "Picture with CR basename.", "--image", imgPath)
			if res.ExitCode != 0 {
				t.Fatalf("%s cli-picture-basename: exit=%d stdout=%s stderr=%s", stack.Role, res.ExitCode, string(res.Stdout), string(res.Stderr))
			}
			attempts := proxy.recordedAttempts()
			if len(attempts) != 1 || attempts[0].Status != http.StatusCreated {
				t.Fatalf("%s cli-picture-basename: attempts=%d", stack.Role, len(attempts))
			}
			mp, err := parseMultipartRequest(attempts[0].ContentType, attempts[0].RawBody)
			if err != nil {
				t.Fatalf("%s parse picture multipart: %v", stack.Role, err)
			}
			namePart, ok := mp.fieldPart("name")
			if !ok || namePart.HasLoneCR || namePart.CRLFCount != 1 {
				t.Fatalf("%s cli-picture-basename: expected CRLF name (ok=%v lone=%v crlf=%d)", stack.Role, ok, namePart.HasLoneCR, namePart.CRLFCount)
			}
		}
		runOn(t, head)
		if base != nil {
			runOn(t, base)
		}
	})

	t.Run("browser-fixture", func(t *testing.T) {
		fixtureDir := filepath.Join("testdata", "identifier-refusals")
		metaRaw, err := os.ReadFile(filepath.Join(fixtureDir, "chromium-upload-name.metadata.json"))
		if err != nil {
			t.Fatal(err)
		}
		var meta struct {
			ContentType string `json:"content_type"`
		}
		if err := json.Unmarshal(metaRaw, &meta); err != nil || meta.ContentType == "" {
			t.Fatalf("decode chromium metadata: err=%v ct=%q", err, meta.ContentType)
		}
		wireBody, err := os.ReadFile(filepath.Join(fixtureDir, "chromium-upload-name.multipart"))
		if err != nil {
			t.Fatal(err)
		}
		runOn := func(t *testing.T, stack *identifierRoleStack) {
			t.Helper()
			issueKey, _ := fieldRowCreateIssue(t, stack, proj, "Browser fixture upload")
			ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPost,
				Path:       "/api/v2/issues/" + issueKey + "/artifacts",
				Body:       string(wireBody),
				Headers:    http.Header{"Content-Type": {meta.ContentType}},
				Credential: credPersonCookie,
				UserAgent:  h.nextUserAgent("upload-browser-fixture"),
			})
			if ans.status != http.StatusCreated {
				t.Fatalf("%s browser-fixture: status=%d, want 201 (body=%s)", stack.Role, ans.status, string(ans.body))
			}
			var storedName string
			if err := stack.Pool.QueryRow(context.Background(),
				`SELECT name FROM artifacts WHERE issue_key = $1 ORDER BY created_at DESC LIMIT 1`, issueKey).Scan(&storedName); err != nil {
				t.Fatalf("%s read stored browser artifact name: %v", stack.Role, err)
			}
			_, crlf, lone := countCRStats(storedName)
			if lone || crlf != 1 {
				t.Fatalf("%s browser-fixture stored name expected CRLF (crlf=%d lone=%v)", stack.Role, crlf, lone)
			}
		}
		runOn(t, head)
		if base != nil {
			runOn(t, base)
		}
	})

	t.Run("handcrafted-multipart-lone-cr", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Handcrafted multipart lone CR")
		agentSess := fieldRowDeterministicUUID("famUpload-handcrafted-agent")
		for _, tc := range []struct {
			name    string
			path    string
			file    string
			ct      string
			content []byte
		}{
			{"v1-issue", "/api/v1/issues/" + issueKey + "/artifacts", "hc.md", "text/markdown", []byte("# HC\n")},
			{"v2-issue", "/api/v2/issues/" + issueKey + "/artifacts", "hc.md", "text/markdown", []byte("# HC\n")},
			{"v1-project", "/api/v1/projects/" + proj + "/artifacts", "hc.md", "text/markdown", []byte("# HC\n")},
			{"v2-project", "/api/v2/projects/" + proj + "/artifacts", "hc.md", "text/markdown", []byte("# HC\n")},
			{"v1-agent", "/api/v1/agents/" + agentSess + "/artifacts", "hc.bin", "application/octet-stream", []byte("hc")},
			{"v2-agent", "/api/v2/agents/" + agentSess + "/artifacts", "hc.bin", "application/octet-stream", []byte("hc")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				left, right := fieldRowTokens("hc-" + tc.name)
				mp, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
					{Field: "name", Body: []byte(left + "\r" + right)},
					{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
					{Field: "file", Filename: tc.file, ContentType: tc.ct, Body: tc.content},
				})
				famWholeSetAssertRefusedNoEffect(t, head, identifierBuiltRequest{
					Method:         http.MethodPost,
					Path:           tc.path,
					Body:           string(mp),
					Headers:        http.Header{"Content-Type": {ct}},
					Credential:     credPersonalPerson,
					UserAgent:      h.nextUserAgent("upload-hc-" + tc.name),
					IdempotencyKey: fieldRowDeterministicUUID("upload-hc-key-" + tc.name),
					SideTokens:     []identifierSideTokenPair{{FieldID: "form:name", Left: left, Right: right}},
					ExtraTables:    []string{"artifacts", "artifact_versions"},
				}, "INVALID_ARTIFACT", "name")
			})
		}
	})

	t.Run("v1-query-precedence", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "V1 query precedence")
		agentSess := fieldRowDeterministicUUID("famUpload-v1-qprec-agent")
		owners := []struct {
			name    string
			path    string
			file    string
			ct      string
			content []byte
		}{
			{"issue", "/api/v1/issues/" + issueKey + "/artifacts", "q.md", "text/markdown", []byte("# Q\n")},
			{"project", "/api/v1/projects/" + proj + "/artifacts", "q.md", "text/markdown", []byte("# Q\n")},
			{"agent", "/api/v1/agents/" + agentSess + "/artifacts", "q.bin", "application/octet-stream", []byte("q")},
		}

		for _, owner := range owners {
			t.Run("query-name-before-clean-part/"+owner.name, func(t *testing.T) {
				left, right := fieldRowTokens("qname-" + owner.name)
				mp, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
					{Field: "name", Body: []byte("clean-part-name.md")},
					{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
					{Field: "file", Filename: owner.file, ContentType: owner.ct, Body: owner.content},
				})
				famWholeSetAssertRefusedNoEffect(t, head, identifierBuiltRequest{
					Method:         http.MethodPost,
					Path:           owner.path + "?" + url.Values{"name": {left + "\r" + right}}.Encode(),
					Body:           string(mp),
					Headers:        http.Header{"Content-Type": {ct}},
					Credential:     credPersonalPerson,
					UserAgent:      h.nextUserAgent("upload-qname-" + owner.name),
					IdempotencyKey: fieldRowDeterministicUUID("upload-qname-key-" + owner.name),
					SideTokens:     []identifierSideTokenPair{{FieldID: "?name", Left: left, Right: right}},
					ExtraTables:    []string{"artifacts", "artifact_versions"},
				}, "INVALID_ARTIFACT", "name")
			})

			t.Run("query-actor-before-clean-part/"+owner.name, func(t *testing.T) {
				left, right := fieldRowTokens("qactor-" + owner.name)
				badActor, _ := json.Marshal(map[string]string{"kind": "session", "id": left + "\r" + right})
				mp, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
					{Field: "name", Body: []byte("clean-qactor-" + owner.name + ".md")},
					{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
					{Field: "file", Filename: owner.file, ContentType: owner.ct, Body: owner.content},
				})
				famWholeSetAssertRefusedNoEffect(t, head, identifierBuiltRequest{
					Method:         http.MethodPost,
					Path:           owner.path + "?" + url.Values{"actor": {string(badActor)}}.Encode(),
					Body:           string(mp),
					Headers:        http.Header{"Content-Type": {ct}},
					Credential:     credSharedAgent,
					UserAgent:      h.nextUserAgent("upload-qactor-" + owner.name),
					IdempotencyKey: fieldRowDeterministicUUID("upload-qactor-key-" + owner.name),
					SideTokens:     []identifierSideTokenPair{{FieldID: "actor.id", Left: left, Right: right}},
					ExtraTables:    []string{"artifacts", "artifact_versions"},
				}, "ACTOR_KIND", "actor")
			})
		}

		t.Run("explicit-empty-query-name-wins-over-lone-cr-part", func(t *testing.T) {
			left, right := fieldRowTokens("empty-qname")
			mp, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
				{Field: "name", Body: []byte(left + "\r" + right)},
				{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
				{Field: "file", Filename: "e.md", ContentType: "text/markdown", Body: []byte("# E\n")},
			})
			ans, _, _ := head.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPost,
				Path:       "/api/v1/issues/" + issueKey + "/artifacts?name=",
				Body:       string(mp),
				Headers:    http.Header{"Content-Type": {ct}},
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("upload-empty-qname"),
			})
			// r.FormValue returns the explicit empty query value first, so the handler refuses blank name (not lone CR).
			if ans.status != http.StatusBadRequest {
				t.Fatalf("explicit empty ?name= status=%d, want 400", ans.status)
			}
			rb, err := parseRefusalBody(ans.body)
			if err != nil || rb.Code != "INVALID_ARTIFACT" || strings.Contains(strings.ToLower(rb.Error), "lone carriage return") {
				t.Fatalf("explicit empty ?name= should hit blank name refusal, got code=%q err=%v", rb.Code, err)
			}
		})

		t.Run("duplicate-multipart-name-first-wins", func(t *testing.T) {
			left, right := fieldRowTokens("dup-v1-first")
			mpBadFirst, ctBad := fieldRowBuildMultipart(t, []fieldRowMPPart{
				{Field: "name", Body: []byte(left + "\r" + right)},
				{Field: "name", Body: []byte("clean-second.md")},
				{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
				{Field: "file", Filename: "d1.md", ContentType: "text/markdown", Body: []byte("# D1\n")},
			})
			famWholeSetAssertRefusedNoEffect(t, head, identifierBuiltRequest{
				Method:         http.MethodPost,
				Path:           "/api/v1/issues/" + issueKey + "/artifacts",
				Body:           string(mpBadFirst),
				Headers:        http.Header{"Content-Type": {ctBad}},
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("upload-v1-dup-bad-first"),
				IdempotencyKey: fieldRowDeterministicUUID("upload-v1-dup-bad-first"),
				SideTokens:     []identifierSideTokenPair{{FieldID: "form:name", Left: left, Right: right}},
				ExtraTables:    []string{"artifacts", "artifact_versions"},
			}, "INVALID_ARTIFACT", "name")
		})
	})

	t.Run("clean-file-part-named-name-before-lone-cr-field", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "File part named name before lone-CR field")
		for _, ver := range []string{"v1", "v2"} {
			t.Run(ver, func(t *testing.T) {
				left, right := fieldRowTokens("file-part-name-" + ver)
				mp, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
					{Field: "name", Filename: "clean.md", ContentType: "text/markdown", Body: []byte("clean file part named name")},
					{Field: "name", Body: []byte(left + "\r" + right)},
					{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
					{Field: "file", Filename: "payload.md", ContentType: "text/markdown", Body: []byte("# Payload\n")},
				})
				famWholeSetAssertRefusedNoEffect(t, head, identifierBuiltRequest{
					Method:         http.MethodPost,
					Path:           "/api/" + ver + "/issues/" + issueKey + "/artifacts",
					Body:           string(mp),
					Headers:        http.Header{"Content-Type": {ct}},
					Credential:     credPersonalPerson,
					UserAgent:      h.nextUserAgent("upload-filepart-name-" + ver),
					IdempotencyKey: fieldRowDeterministicUUID("upload-filepart-name-" + ver),
					SideTokens:     []identifierSideTokenPair{{FieldID: "form:name", Left: left, Right: right}},
					ExtraTables:    []string{"artifacts", "artifact_versions"},
				}, "INVALID_ARTIFACT", "name")
			})
		}
	})

	t.Run("v2-duplicate-fields-invalid-body", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "V2 duplicate fields and body-only")
		for _, tc := range []struct {
			name   string
			first  string
			second string
		}{
			{"clean-and-clean", "dup-a.md", "dup-b.md"},
			{"lone-cr-and-clean", "V2DUPL\rV2DUPR.md", "dup-clean.md"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mp, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
					{Field: "name", Body: []byte(tc.first)},
					{Field: "name", Body: []byte(tc.second)},
					{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
					{Field: "file", Filename: "v2dup.md", ContentType: "text/markdown", Body: []byte("# V2\n")},
				})
				ans, _, _ := head.sendBuilt(t, identifierBuiltRequest{
					Method:     http.MethodPost,
					Path:       "/api/v2/issues/" + issueKey + "/artifacts",
					Body:       string(mp),
					Headers:    http.Header{"Content-Type": {ct}},
					Credential: credPersonalPerson,
					UserAgent:  h.nextUserAgent("upload-v2-dup-" + tc.name),
				})
				if ans.status != http.StatusBadRequest {
					t.Fatalf("v2 duplicate name (%s): status=%d, want 400", tc.name, ans.status)
				}
				fieldRowRequireCode(t, ans, "INVALID_BODY")
			})
		}

		t.Run("v2-refuses-undeclared-query-name", func(t *testing.T) {
			mp, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
				{Field: "name", Body: []byte("v2-body-only-clean.md")},
				{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
				{Field: "file", Filename: "v2q.md", ContentType: "text/markdown", Body: []byte("# V2Q\n")},
			})
			ans, _, logLines := head.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPost,
				Path:       "/api/v2/issues/" + issueKey + "/artifacts?" + url.Values{"name": {"V2QIGNL\rV2QIGNR"}}.Encode(),
				Body:       string(mp),
				Headers:    http.Header{"Content-Type": {ct}},
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("upload-v2-undeclared-query"),
			})
			if ans.status != http.StatusBadRequest {
				t.Fatalf("v2 upload with undeclared ?name=<lone-cr>: status=%d, want 400", ans.status)
			}
			fieldRowRequireCode(t, ans, "QUERY_KEY_UNKNOWN")
			if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
				CaseID: "upload-v2-undeclared-query",
				Tokens: []identifierSideTokenPair{{FieldID: "?name", Left: "V2QIGNL", Right: "V2QIGNR"}},
			}); len(findings) != 0 {
				t.Errorf("v2 upload undeclared ?name leaked value: %s", formatLeakFindingsSummary(findings))
			}
		})
	})

	t.Run("v1-json-stray-closing-bracket", func(t *testing.T) {
		left, right := fieldRowTokens("v1-stray-bracket")
		const cleanProj, badProj = "FUP1", "FUP2"
		fieldRowEnsureProject(t, head, cleanProj)
		fieldRowEnsureProject(t, head, badProj)
		rawClean, _ := json.Marshal(map[string]any{
			"project": cleanProj,
			"title":   "Stray closing bracket clean control",
			"labels":  []string{left + "-clean-" + right},
			"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		cleanAns, _, _ := head.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues",
			Body:       string(rawClean) + "]",
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("upload-v1-stray-clean"),
		})
		if cleanAns.status != http.StatusCreated {
			t.Fatalf("v1 stray bracket clean control: status=%d, want 201", cleanAns.status)
		}

		rawBad, _ := json.Marshal(map[string]any{
			"project": badProj,
			"title":   "Stray closing bracket lone-CR",
			"labels":  []string{left + "\r" + right},
			"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		famWholeSetAssertRefusedNoEffect(t, head, identifierBuiltRequest{
			Method:         http.MethodPost,
			Path:           "/api/v1/issues",
			Body:           string(rawBad) + "]",
			Credential:     credPersonalPerson,
			UserAgent:      h.nextUserAgent("upload-v1-stray-bad"),
			IdempotencyKey: fieldRowDeterministicUUID("upload-v1-stray-bad"),
			SideTokens:     []identifierSideTokenPair{{FieldID: "labels[]", Left: left, Right: right}},
			ExtraTables:    []string{"issues", "artifacts", "near_copy_checks"},
		}, "LABELS_INPUT", "labels")
	})
}

func famClientRun(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var sharedBase *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		// Run a migration-compatible warning-stage B process against H's own DB so mixed-build
		// lost-answer retries observe the same committed artifact and request_keys rows.
		sharedBase = h.ensureBaseOn(t, head.DatabaseURL)
	}
	cliPath := h.Inputs.Head.DispatchCLI

	const proj = "FCL0"
	fieldRowEnsureProject(t, head, proj)

	t.Run("first-attempt-refused", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Client first attempt refused")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{{Target: head, Drop: false}})
		head.quiesce(t, "client/first-attempt-refused")
		before := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"artifacts", "artifact_versions"})

		res := famClientRunCLI(t, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", "CLIFIRSTL\rCLIFIRSTR.md", "--content", "First attempt refused.\n", "--force")
		after := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"artifacts", "artifact_versions"})

		attempts := proxy.recordedAttempts()
		if len(attempts) != 1 {
			t.Fatalf("first-attempt-refused: got %d attempts, want 1", len(attempts))
		}
		if attempts[0].TargetRole != head.Role || attempts[0].Status != http.StatusBadRequest || attempts[0].Code != "INVALID_ARTIFACT" {
			t.Errorf("first-attempt-refused: attempt 1 role=%s status=%d code=%q, want %s 400 INVALID_ARTIFACT",
				attempts[0].TargetRole, attempts[0].Status, attempts[0].Code, head.Role)
		}
		if attempts[0].KeyEchoed {
			t.Errorf("first-attempt-refused: enforcing refusal must not echo Idempotency-Key")
		}
		out, err := famClientParseOutcome(res.Stdout, res.Stderr, res.ExitCode)
		if err != nil || res.ExitCode == 0 || out.Unsettled || out.Kind != "refusal" || out.Code != "INVALID_ARTIFACT" {
			t.Errorf("first-attempt-refused: CLI exit=%d outcome=%+v err=%v, want settled refusal INVALID_ARTIFACT", res.ExitCode, out, err)
		}
		if strings.Contains(string(res.Stdout), "CLIFIRSTL") || strings.Contains(string(res.Stdout), "CLIFIRSTR") ||
			strings.Contains(string(res.Stderr), "CLIFIRSTL") || strings.Contains(string(res.Stderr), "CLIFIRSTR") {
			t.Errorf("first-attempt-refused: CLI output leaked lone-CR identifier side tokens")
		}
		assertEffectSnapshotEqual(t, "client/first-attempt-refused", before, after)
	})

	t.Run("lost-refusal", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Client lost refusal")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{
			{Target: head, Drop: true},
			{Target: head, Drop: false},
		})
		head.quiesce(t, "client/lost-refusal")
		before := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"artifacts", "artifact_versions"})

		res := famClientRunCLI(t, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", "CLILOSTRL\rCLILOSTRR.md", "--content", "Lost refusal retry.\n", "--force")
		after := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"artifacts", "artifact_versions"})

		attempts := proxy.recordedAttempts()
		if len(attempts) != 2 {
			t.Fatalf("lost-refusal: got %d attempts, want 2 (attempt 1 dropped, attempt 2 enforcing)", len(attempts))
		}
		if !attempts[0].HasKey || attempts[0].KeySHA256 != attempts[1].KeySHA256 || attempts[0].BodySHA256 != attempts[1].BodySHA256 {
			t.Errorf("lost-refusal: retry did not reuse identical Idempotency-Key and body")
		}
		for i, a := range attempts {
			if a.TargetRole != head.Role || a.Status != http.StatusBadRequest || a.Code != "INVALID_ARTIFACT" || a.KeyEchoed {
				t.Errorf("lost-refusal: attempt %d role=%s status=%d code=%q keyEchoed=%v, want %s 400 INVALID_ARTIFACT keyEchoed=false",
					i+1, a.TargetRole, a.Status, a.Code, a.KeyEchoed, head.Role)
			}
		}
		out, err := famClientParseOutcome(res.Stdout, res.Stderr, res.ExitCode)
		if err != nil || res.ExitCode == 0 || !out.Unsettled || out.Kind != "unsettled-refusal" || out.Code != "INVALID_ARTIFACT" || out.Attempts != 2 {
			t.Errorf("lost-refusal: CLI exit=%d outcome=%+v err=%v, want DispatchWriteUnsettledError (unsettled-refusal, INVALID_ARTIFACT, 2 attempts)", res.ExitCode, out, err)
		}
		if strings.Contains(string(res.Stdout), "CLILOSTRL") || strings.Contains(string(res.Stdout), "CLILOSTRR") {
			t.Errorf("lost-refusal: CLI output leaked lone-CR identifier side tokens")
		}
		assertEffectSnapshotEqual(t, "client/lost-refusal", before, after)
	})

	if sharedBase == nil {
		return
	}

	t.Run("lost-warning-build-answer", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Client lost warning build answer")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		var beforeRetry identifierEffectSnapshot
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{
			{Target: sharedBase, Drop: true},
			{
				Target: head,
				Drop:   false,
				BeforeForward: func() {
					head.quiesce(t, "client/lost-warning-build-answer")
					beforeRetry = captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"artifacts", "artifact_versions"})
				},
			},
		})

		const leftTok, rightTok = "CLILOSTWL", "CLILOSTWR"
		res := famClientRunCLI(t, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", leftTok+"\r"+rightTok+".md", "--content", "Committed on warning build.\n", "--force")
		afterRetry := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"artifacts", "artifact_versions"})

		attempts := proxy.recordedAttempts()
		if len(attempts) != 2 {
			t.Fatalf("lost-warning-build-answer: got %d attempts, want 2", len(attempts))
		}
		if !attempts[0].HasKey || attempts[0].KeySHA256 != attempts[1].KeySHA256 || attempts[0].BodySHA256 != attempts[1].BodySHA256 {
			t.Errorf("lost-warning-build-answer: retry did not reuse identical Idempotency-Key and body")
		}
		if attempts[0].TargetRole != sharedBase.Role || attempts[0].Status != http.StatusCreated || !attempts[0].Dropped {
			t.Errorf("lost-warning-build-answer: attempt 1 role=%s status=%d dropped=%v, want %s 201 dropped=true",
				attempts[0].TargetRole, attempts[0].Status, attempts[0].Dropped, sharedBase.Role)
		}
		if attempts[1].TargetRole != head.Role || attempts[1].Status != http.StatusBadRequest || attempts[1].Code != "INVALID_ARTIFACT" || attempts[1].KeyEchoed {
			t.Errorf("lost-warning-build-answer: attempt 2 role=%s status=%d code=%q keyEchoed=%v, want %s 400 INVALID_ARTIFACT keyEchoed=false",
				attempts[1].TargetRole, attempts[1].Status, attempts[1].Code, attempts[1].KeyEchoed, head.Role)
		}
		out, err := famClientParseOutcome(res.Stdout, res.Stderr, res.ExitCode)
		if err != nil || res.ExitCode == 0 || !out.Unsettled || out.Kind != "unsettled-refusal" || out.Code != "INVALID_ARTIFACT" || out.Attempts != 2 {
			t.Errorf("lost-warning-build-answer: CLI exit=%d outcome=%+v err=%v, want DispatchWriteUnsettledError (unsettled-refusal, INVALID_ARTIFACT, 2 attempts)", res.ExitCode, out, err)
		}
		if strings.Contains(string(res.Stdout), leftTok) || strings.Contains(string(res.Stdout), rightTok) {
			t.Errorf("lost-warning-build-answer: CLI output leaked lone-CR identifier side tokens")
		}
		assertEffectSnapshotEqual(t, "client/lost-warning-build-answer(post-attempt1)", beforeRetry, afterRetry)

		var committedCount int
		if err := head.Pool.QueryRow(context.Background(),
			`SELECT COUNT(*) FROM artifacts WHERE issue_key = $1 AND name = $2`,
			issueKey, leftTok+"\r"+rightTok+".md").Scan(&committedCount); err != nil || committedCount != 1 {
			t.Errorf("lost-warning-build-answer: B's committed artifact row should remain intact (count=%d err=%v)", committedCount, err)
		}
	})

	t.Run("lost-refusal-retried-on-warning-build", func(t *testing.T) {
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Client lost refusal retried on warning build")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{
			{Target: head, Drop: true},
			{Target: sharedBase, Drop: false},
		})

		const leftTok, rightTok = "CLIROLLL", "CLIROLLR"
		res := famClientRunCLI(t, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", leftTok+"\r"+rightTok+".md", "--content", "Retried on warning build.\n", "--force")

		attempts := proxy.recordedAttempts()
		if len(attempts) != 2 {
			t.Fatalf("lost-refusal-retried-on-warning-build: got %d attempts, want 2", len(attempts))
		}
		if !attempts[0].HasKey || attempts[0].KeySHA256 != attempts[1].KeySHA256 || attempts[0].BodySHA256 != attempts[1].BodySHA256 {
			t.Errorf("lost-refusal-retried-on-warning-build: retry did not reuse identical Idempotency-Key and body")
		}
		if attempts[0].TargetRole != head.Role || attempts[0].Status != http.StatusBadRequest || attempts[0].Code != "INVALID_ARTIFACT" || attempts[0].KeyEchoed {
			t.Errorf("lost-refusal-retried-on-warning-build: attempt 1 role=%s status=%d code=%q keyEchoed=%v, want %s 400 INVALID_ARTIFACT keyEchoed=false",
				attempts[0].TargetRole, attempts[0].Status, attempts[0].Code, attempts[0].KeyEchoed, head.Role)
		}
		if attempts[1].TargetRole != sharedBase.Role || attempts[1].Status != http.StatusCreated || !attempts[1].KeyEchoed {
			t.Errorf("lost-refusal-retried-on-warning-build: attempt 2 role=%s status=%d keyEchoed=%v, want %s 201 keyEchoed=true",
				attempts[1].TargetRole, attempts[1].Status, attempts[1].KeyEchoed, sharedBase.Role)
		}
		if res.ExitCode != 0 {
			t.Errorf("lost-refusal-retried-on-warning-build: CLI exit=%d, want 0 (stdout=%s stderr=%s)", res.ExitCode, string(res.Stdout), string(res.Stderr))
		}
		var storedCount int
		if err := head.Pool.QueryRow(context.Background(),
			`SELECT COUNT(*) FROM artifacts WHERE issue_key = $1 AND name = $2`,
			issueKey, leftTok+"\r"+rightTok+".md").Scan(&storedCount); err != nil || storedCount != 1 {
			t.Errorf("lost-refusal-retried-on-warning-build: warning-build retry should have stored artifact (count=%d err=%v)", storedCount, err)
		}
	})
}
