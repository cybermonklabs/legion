//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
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

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "r4",
		Modes:       []string{idRefModeComplete, idRefModeProduction},
		Implemented: true,
		Run:         r4NativeRunR4Family,
	})
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "main-control",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         r4NativeRunMainControlFamily,
	})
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

	r4NativeCasesMu.Lock()
	names := slices.Clone(r4NativeCaseOrder)
	cases := make(map[string]r4Case, len(r4NativeCasesByKey))
	for k, v := range r4NativeCasesByKey {
		cases[k] = v
	}
	r4NativeCasesMu.Unlock()
	slices.Sort(names)

	for _, name := range names {
		tc := cases[name]
		t.Run(tc.Name, func(t *testing.T) {
			start := time.Now()
			tc.Run(t, h)
			t.Logf("r4/%s p_row=%s d_rows=%s elapsed=%s",
				tc.Name, tc.PRow, strings.Join(tc.DRows, ","), time.Since(start).Round(time.Millisecond))
		})
	}
}

func r4NativeRunMainControlFamily(t *testing.T, h *identifierRefusalsHarness) {
	base := h.ensureBaseStack(t)

	idRefRegistryMu.Lock()
	builders := make(map[string]registeredEntryBuilder, len(idRefEntryBuilders))
	for id, b := range idRefEntryBuilders {
		builders[id] = b
	}
	idRefRegistryMu.Unlock()

	ids := make([]string, 0, len(builders))
	for id := range builders {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	for _, id := range ids {
		reg := builders[id]
		entry, ok := h.ByID[id]
		if !ok {
			continue
		}
		t.Run(id, func(t *testing.T) {
			for _, form := range reg.Forms {
				spec, err := classifyIdentifierForm(entry, h.ByID, form)
				if err != nil {
					t.Fatalf("classify form %s/%s: %v", id, form, err)
				}
				t.Run(form, func(t *testing.T) {
					caseStart := time.Now()
					env := &identifierCaseEnv{
						Stack:   base,
						Project: idRefProjectKey,
						Form:    form,
						Seq:     h.caseCounter.Add(1),
					}
					req := reg.Builder(t, env, entry, form)
					if req.UserAgent == "" {
						req.UserAgent = h.nextUserAgent("b-ctrl-" + id + "-" + form)
					}
					var before identifierEffectSnapshot
					if spec.Class == formClassCompat {
						before = captureEffectSnapshot(t, context.Background(), base.Pool, base.Probes, req.ExtraTables)
					}
					ans, _, logLines := base.sendBuilt(t, req)
					logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
					if err != nil {
						t.Fatalf("parse B main-control logs: %v", err)
					}

					switch spec.Class {
					case formClassControl, formClassAnsweredBy:
						if ans.status != spec.WarningStatus {
							t.Fatalf("B main-control %s %s (%s, class=%s): status=%d, want %d (body_sha256=%s)",
								req.Method, req.Path, form, spec.Class, ans.status, spec.WarningStatus, sha256HexString(string(ans.body))[:12])
						}
						assertWarningLogCount(t, "B", id, form, logs, req)
					case formClassCompat:
						if ans.status != spec.Compat.Status {
							t.Fatalf("B main-control %s %s (%s, compat): status=%d, want %d (body_sha256=%s)",
								req.Method, req.Path, form, ans.status, spec.Compat.Status, sha256HexString(string(ans.body))[:12])
						}
						if spec.Compat.Code != "" {
							rb, err := parseRefusalBody(ans.body)
							if err != nil {
								t.Fatalf("B main-control %s (%s): compat refusal body invalid: %v", id, form, err)
							}
							if rb.Code != spec.Compat.Code {
								t.Fatalf("B main-control %s (%s): compat code=%q, want %q", id, form, rb.Code, spec.Compat.Code)
							}
						}
						after := captureEffectSnapshot(t, context.Background(), base.Pool, base.Probes, req.ExtraTables)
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
					t.Logf("case main-control/%s/%s finished in %s (class=%s status=%d warnings=%d)",
						id, form, time.Since(caseStart).Round(time.Millisecond), spec.Class, ans.status, len(logs.Warnings))
				})
			}
		})
	}
}

// r4NativeEnsureWarningStack returns a shared isolated W stack for read/native observations
// inside r4 without touching h.WarningDB, which stays dedicated to W->H upgrade seeding.
func r4NativeEnsureWarningStack(t *testing.T, h *identifierRefusalsHarness) *identifierRoleStack {
	t.Helper()
	if h.Inputs.Mode != idRefModeComplete {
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

func r4NativeRegisterSession(t *testing.T, stack *identifierRoleStack, sid string, overrides map[string]any) httpAnswer {
	t.Helper()
	body := map[string]any{
		"session_id":   sid,
		"dir":          "/work/r4-" + sid,
		"title":        "clean session " + sid,
		"host":         "r4-host-clean",
		"topics":       []string{"notifications.team.r4"},
		"capabilities": []string{"aside", "btw"},
		"delivery":     map[string]any{"consumer": true, "epoch": "ep-" + sid},
	}
	for k, v := range overrides {
		body[k] = v
	}
	return r4NativeListenerCall(t, stack.DirectHTTP, http.MethodPost, stack.Listener.url("/v1/interests/subscribe"), idRefListenerAPIToken, body)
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

func r4NativeCreateIssue(t *testing.T, stack *identifierRoleStack, title string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   title,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/issues",
		Body:       string(body),
		Credential: credPersonalPerson,
		UserAgent:  "r4-create-issue-" + stack.Role,
	})
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create issue: status=%d body_sha256=%s", stack.Role, ans.status, sha256HexString(string(ans.body))[:12])
	}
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
		UserAgent:  "r4-create-doc-" + stack.Role,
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

func r4NativeWaitUntil(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", within, what)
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
}

type r4NativeEphemeralStack struct {
	Stack         *identifierRoleStack
	NATSServer    *testnats.Server
	DirectNATSURL string
	ListenerProxy *r4NativeFaultProxy
}

func (e *r4NativeEphemeralStack) stop(t *testing.T) {
	t.Helper()
	if e == nil {
		return
	}
	if e.Stack != nil {
		e.Stack.stop(t)
	}
	if e.ListenerProxy != nil {
		e.ListenerProxy.Close()
	}
}

// r4NativeFaultProxy sits between Dispatch and a native listener so a subcase can
// inject deterministic outage statuses, opaque reasons, or gate/hold specific reads.
type r4NativeFaultProxy struct {
	server    *httptest.Server
	target    *url.URL
	mu        sync.Mutex
	intercept func(w http.ResponseWriter, r *http.Request) (handled bool)
	calls     []listenerProxyCall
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
				fp.mu.Unlock()
				return
			}
		}
		if rp == nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		rp.ServeHTTP(rec, r)
		fp.mu.Lock()
		fp.calls = append(fp.calls, listenerProxyCall{Method: r.Method, Path: r.URL.Path, Status: rec.status})
		fp.mu.Unlock()
	}))
	t.Cleanup(fp.server.Close)
	return fp
}

func (fp *r4NativeFaultProxy) URL() string { return fp.server.URL }
func (fp *r4NativeFaultProxy) Close()      { fp.server.Close() }

func (fp *r4NativeFaultProxy) SetIntercept(fn func(w http.ResponseWriter, r *http.Request) bool) {
	fp.mu.Lock()
	fp.intercept = fn
	fp.mu.Unlock()
}

func (fp *r4NativeFaultProxy) Calls() []listenerProxyCall {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return slices.Clone(fp.calls)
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

	listenerNATS := opts.ListenerNATSURL
	if listenerNATS == "" {
		listenerNATS = directNATS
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
		listener = startNativeListenerProcess(t, opts.Role, opts.Input.ListenerBin, listenerNATS, opts.Rig.issuerURL)
		faultProxy = r4NativeNewFaultProxy(t, listener.url(""))
		listenerProxy = startIdentifierListenerProxy(t, faultProxy.URL())
		envoyURL = listenerProxy.URL()
	}

	ghCount := new(atomic.Int64)
	ghURL := opts.CustomGitHubURL
	if ghURL == "" {
		ghURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			ghCount.Add(1)
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}})
	}

	blobBucket := "idref-" + strings.ToLower(strings.ReplaceAll(opts.Role, "_", "-")) + "-blobs"
	blobStore := filestest.NewS3Server(t, blobBucket)
	s3Endpoint := *blobStore.Config().BaseEndpoint
	noneAWS := filepath.Join(t.TempDir(), "aws-none")

	env := map[string]string{
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_SERVER_URL":                       idRefCanonicalOrigin,
		"DISPATCH_SIGNIN_ISSUER":                    opts.Rig.issuerURL,
		"DISPATCH_SIGNIN_CLIENT_ID":                 opts.Rig.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":             opts.Rig.clientSecret,
		"DISPATCH_SIGNIN_GROUP":                     idRefPersonGroup,
		"DISPATCH_AGENT_SECRETS_URL":                opts.Rig.broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": opts.Rig.brokerAccountFile,
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.idrefe2e",
		"DISPATCH_APP_PEM_B64":                      opts.Rig.githubPEM,
		"DISPATCH_GITHUB_API_BASE":                  ghURL,
		"DISPATCH_FILE_STORE_BUCKET":                blobBucket,
		"DISPATCH_TEST_EMBEDDER_OFF":                "1",
		"AWS_ENDPOINT_URL_S3":                       s3Endpoint,
		"AWS_REGION":                                "us-east-1",
		"AWS_ACCESS_KEY_ID":                         "test",
		"AWS_SECRET_ACCESS_KEY":                     "test",
		"AWS_CONFIG_FILE":                           noneAWS,
		"AWS_SHARED_CREDENTIALS_FILE":               noneAWS,
		"AWS_EC2_METADATA_DISABLED":                 "true",
	}
	if envoyURL != "" {
		env["ENVOY_URL"] = envoyURL
		env["ENVOY_ACCOUNT_TOKEN_FILE"] = opts.Rig.listenerTokenFile
	}
	for k, v := range opts.ExtraEnv {
		env[k] = v
	}

	without := append([]string{"DISPATCH_IDENTITY_HEADER_TRUSTED"}, opts.WithoutEnv...)
	proc := startDispatchProcessWith(t, dbURL, dispatchOptions{
		Binary:        opts.Input.DispatchBin,
		NATSURL:       dispatchNATS,
		SkipProvision: true,
		SigningKey:    opts.Rig.signingKey,
		Env:           env,
		Without:       without,
	})
	proc.waitHealthy(t)
	binarySHA := verifyRunningProcessExecutable(t, "envoy-dispatch-"+opts.Role, proc.Cmd.Process.Pid, opts.Input.DispatchBin)
	health := verifyDispatchProcessHealth(t, opts.Role, proc, opts.Input.DispatchCommit)

	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("%s open pgxpool: %v", opts.Role, err)
	}
	t.Cleanup(pool.Close)

	backendURL, err := url.Parse(proc.url(""))
	if err != nil {
		t.Fatal(err)
	}
	frontDoor := startTLSFrontDoor(t, opts.Rig.serving, backendURL)
	httpClient := newFrontDoorClient(t, opts.Rig.pool, frontDoor, nil)
	directClient := &http.Client{
		Transport:     &http.Transport{DisableCompression: true},
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(func() { directClient.Transport.(*http.Transport).CloseIdleConnections() })

	stack := &identifierRoleStack{
		Role:        opts.Role,
		Input:       opts.Input,
		Rig:         opts.Rig,
		DatabaseURL: dbURL,
		Pool:        pool,
		NATSServer:  natsSrv,
		NATSURL:     directNATS,
		Listener:    listener,
		Probes: &identifierExternalProbes{
			ListenerProxy:    listenerProxy,
			Broker:           opts.Rig.broker,
			GitHubURL:        ghURL,
			GitHubRequests:   ghCount,
			AgentStreamStops: new(atomic.Int64),
			BlobStore:        blobStore,
			BlobBucket:       blobBucket,
			NATSConn:         nc,
			NATSJetStream:    js,
		},
		Process:    proc,
		BinarySHA:  binarySHA,
		Health:     health,
		FrontDoor:  frontDoor,
		HTTPClient: httpClient,
		DirectHTTP: directClient,
	}
	stack.Creds = stack.signInAndMintTokens(t)
	if !opts.SkipSeedProject {
		stack.ensureSeedProject(t, idRefProjectKey)
	}

	eph := &r4NativeEphemeralStack{
		Stack:         stack,
		NATSServer:    natsSrv,
		DirectNATSURL: directNATS,
		ListenerProxy: faultProxy,
	}
	t.Cleanup(func() { eph.stop(t) })
	return eph
}

// r4NativeCountCutNATSProxy wraps a TCP NATS relay and cuts all client connections
// right after matchCount client->server payloads containing matchPattern have passed.
type r4NativeCountCutNATSProxy struct {
	ln           net.Listener
	target       string
	mu           sync.Mutex
	conns        map[net.Conn]struct{}
	cut          bool
	matchPattern []byte
	afterCount   int
	seenCount    int
	fired        chan struct{}
	closed       bool
}

func r4NativeStartCountCutNATSProxy(t *testing.T, targetURL string) *r4NativeCountCutNATSProxy {
	t.Helper()
	parsed, err := url.Parse(targetURL)
	if err != nil || parsed.Host == "" {
		t.Fatalf("parse NATS target %s: %v", targetURL, err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen count-cut NATS proxy: %v", err)
	}
	p := &r4NativeCountCutNATSProxy{
		ln:     ln,
		target: parsed.Host,
		conns:  map[net.Conn]struct{}{},
	}
	go p.serve()
	t.Cleanup(p.Close)
	return p
}

func (p *r4NativeCountCutNATSProxy) URL() string {
	return "nats://" + p.ln.Addr().String()
}

func (p *r4NativeCountCutNATSProxy) ArmCutAfterPayload(pattern string, afterCount int) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	fired := make(chan struct{})
	p.matchPattern = []byte(pattern)
	p.afterCount = afterCount
	p.seenCount = 0
	p.fired = fired
	p.cut = false
	return fired
}

func (p *r4NativeCountCutNATSProxy) Restore() {
	p.mu.Lock()
	p.cut = false
	p.matchPattern = nil
	p.mu.Unlock()
}

func (p *r4NativeCountCutNATSProxy) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.cut = true
	conns := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		conns = append(conns, c)
	}
	clear(p.conns)
	p.mu.Unlock()
	_ = p.ln.Close()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (p *r4NativeCountCutNATSProxy) cutNowLocked() {
	p.cut = true
	for c := range p.conns {
		_ = c.Close()
	}
	clear(p.conns)
	if p.fired != nil {
		select {
		case <-p.fired:
		default:
			close(p.fired)
		}
	}
}

func (p *r4NativeCountCutNATSProxy) serve() {
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.cut || p.closed {
			p.mu.Unlock()
			_ = client.Close()
			continue
		}
		p.mu.Unlock()

		server, err := net.DialTimeout("tcp", p.target, 5*time.Second)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.mu.Lock()
		if p.cut || p.closed {
			p.mu.Unlock()
			_ = client.Close()
			_ = server.Close()
			continue
		}
		p.conns[client] = struct{}{}
		p.conns[server] = struct{}{}
		p.mu.Unlock()

		go p.relay(client, server, true)
		go p.relay(server, client, false)
	}
}

func (p *r4NativeCountCutNATSProxy) relay(src, dst net.Conn, clientToServer bool) {
	defer func() {
		p.mu.Lock()
		delete(p.conns, src)
		delete(p.conns, dst)
		p.mu.Unlock()
		_ = src.Close()
		_ = dst.Close()
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if _, werr := dst.Write(chunk); werr != nil {
				return
			}
			if !clientToServer {
				p.mu.Lock()
				if len(p.matchPattern) > 0 && bytes.Contains(chunk, p.matchPattern) {
					p.seenCount += bytes.Count(chunk, p.matchPattern)
					if p.seenCount >= p.afterCount {
						p.cutNowLocked()
						p.mu.Unlock()
						return
					}
				}
				p.mu.Unlock()
			}
		}
		if err != nil {
			return
		}
	}
}
