//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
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

// famClientAttemptRecord is one upload attempt the CLI sent through the proxy. key is the raw
// Idempotency-Key, kept unexported so no failure message or log line prints it.
type famClientAttemptRecord struct {
	TargetRole       string
	Method           string
	Path             string
	Query            string
	ContentType      string
	RunSHA256        string
	KeySHA256        string
	HasKey           bool
	BodySHA256       string
	RawBody          []byte
	Forwarded        bool
	Status           int
	Code             string
	KeyEchoed        bool
	Replayed         string
	Header           http.Header
	TransferEncoding []string
	Answer           []byte
	Window           identifierTimeWindow
	Dropped          bool
	key              string
}

// answer is the answer the attempt's target gave, as the proxy recorded it.
func (rec famClientAttemptRecord) answer() httpAnswer {
	return httpAnswer{status: rec.Status, header: rec.Header, body: rec.Answer}
}

// sent is the request the client sent in the attempt, as the proxy recorded it.
func (rec famClientAttemptRecord) sent() identifierBuiltRequest {
	path := rec.Path
	if rec.Query != "" {
		path += "?" + rec.Query
	}
	return identifierBuiltRequest{Method: rec.Method, Path: path, Body: string(rec.RawBody), Headers: http.Header{"Content-Type": {rec.ContentType}}}
}

// famClientStep routes one upload attempt. A Gate holds the attempt until the test opens it and
// sends it to the stack it opens with; an attempt its client gives up on first is recorded and
// never forwarded. Detach forwards on a context of its own and hangs up on the client once Held
// returns, a transport fault while the target still runs the write; the target's answer is
// recorded when it arrives. Hooks run on the proxy's goroutines, so a test hands them a
// famClientHandoff and makes its checks on its own goroutine.
type famClientStep struct {
	Target        *identifierRoleStack
	Gate          *famClientGate
	Drop          bool
	Detach        bool
	BeforeForward func(famClientAttemptRecord)
	Held          func(famClientAttemptRecord)
	AfterAnswer   func(famClientAttemptRecord)
}

type famClientGate struct {
	opened chan struct{}
	target *identifierRoleStack
}

func newFamClientGate() *famClientGate {
	return &famClientGate{opened: make(chan struct{})}
}

func (g *famClientGate) open(target *identifierRoleStack) {
	g.target = target
	close(g.opened)
}

type famClientHandoff struct {
	reached chan famClientAttemptRecord
	resume  chan struct{}
}

func newFamClientHandoff() *famClientHandoff {
	return &famClientHandoff{reached: make(chan famClientAttemptRecord, 1), resume: make(chan struct{})}
}

func (hf *famClientHandoff) hook(rec famClientAttemptRecord) {
	hf.reached <- rec
	<-hf.resume
}

type famClientAnswer struct {
	status           int
	header           http.Header
	transferEncoding []string
	body             []byte
	window           identifierTimeWindow
}

type famClientProxy struct {
	server        *httptest.Server
	uploadPath    string
	steps         []famClientStep
	quit          chan struct{}
	mu            sync.Mutex
	defaultTarget *identifierRoleStack
	attempts      []famClientAttemptRecord
	settled       []chan struct{}
}

func famClientStartProxy(t *testing.T, defaultTarget *identifierRoleStack, uploadPath string, steps []famClientStep) *famClientProxy {
	t.Helper()
	p := &famClientProxy{
		defaultTarget: defaultTarget,
		uploadPath:    uploadPath,
		steps:         steps,
		quit:          make(chan struct{}),
	}
	client := identifierDirectClient()

	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read request body", http.StatusBadGateway)
			return
		}
		method, uri, header := r.Method, r.URL.RequestURI(), r.Header.Clone()
		if method != http.MethodPost || r.URL.Path != p.uploadPath {
			p.mu.Lock()
			target := p.defaultTarget
			p.mu.Unlock()
			ans, err := famClientForward(r.Context(), client, target, method, uri, header, bodyBytes)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			famClientWriteAnswer(w, ans)
			return
		}

		idx, step, rec := p.arrive(r, bodyBytes)
		target := step.Target
		if step.Gate != nil {
			select {
			case <-step.Gate.opened:
				target = step.Gate.target
			case <-r.Context().Done():
				p.settle(idx, rec)
				return
			case <-p.quit:
				p.settle(idx, rec)
				return
			}
		}
		rec.TargetRole = target.Role
		if !p.call(step.BeforeForward, rec) {
			p.settle(idx, rec)
			return
		}

		if step.Detach {
			detached := rec
			go func() {
				ans, err := famClientForward(context.Background(), client, target, method, uri, header, bodyBytes)
				if err == nil {
					detached = famClientWithAnswer(detached, ans, true)
				}
				p.settle(idx, detached)
			}()
			p.call(step.Held, rec)
			famClientHangUp(w)
			return
		}

		ans, err := famClientForward(r.Context(), client, target, method, uri, header, bodyBytes)
		if err != nil {
			p.settle(idx, rec)
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		rec = famClientWithAnswer(rec, ans, step.Drop)
		p.settle(idx, rec)
		if !p.call(step.AfterAnswer, rec) || step.Drop {
			famClientHangUp(w)
			return
		}
		famClientWriteAnswer(w, ans)
	}))
	// Cleanups run last-registered first: quit unblocks a handler parked in a gate or a hook, so
	// the server's Close, which waits for every handler, can return after a failed test.
	t.Cleanup(p.server.Close)
	t.Cleanup(func() { close(p.quit) })
	return p
}

func (p *famClientProxy) arrive(r *http.Request, body []byte) (int, famClientStep, famClientAttemptRecord) {
	key := r.Header.Get(contracts.IdempotencyKeyHeader)
	bodySum := sha256.Sum256(body)
	rec := famClientAttemptRecord{
		Method:      r.Method,
		Path:        r.URL.Path,
		Query:       r.URL.RawQuery,
		ContentType: r.Header.Get("Content-Type"),
		HasKey:      key != "",
		BodySHA256:  hex.EncodeToString(bodySum[:]),
		RawBody:     bytes.Clone(body),
		key:         key,
	}
	if key != "" {
		rec.KeySHA256 = sha256HexString(key)
	}
	if runs := r.Header.Values(contracts.GoingRunHeader); len(runs) > 0 {
		rec.RunSHA256 = sha256HexString(strings.Join(runs, ", "))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	idx := len(p.attempts)
	step := famClientStep{Target: p.defaultTarget}
	if idx < len(p.steps) {
		step = p.steps[idx]
	} else if len(p.steps) > 0 {
		step = p.steps[len(p.steps)-1]
	}
	p.attempts = append(p.attempts, rec)
	p.settled = append(p.settled, make(chan struct{}))
	return idx, step, rec
}

func (p *famClientProxy) settle(idx int, rec famClientAttemptRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts[idx] = rec
	close(p.settled[idx])
}

// call runs a hook, and gives up waiting once the test has ended, so a hook a failed test never
// released cannot hold the server's Close.
func (p *famClientProxy) call(hook func(famClientAttemptRecord), rec famClientAttemptRecord) bool {
	if hook == nil {
		return true
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		hook(rec)
	}()
	select {
	case <-done:
		return true
	case <-p.quit:
		return false
	}
}

func (p *famClientProxy) setDefaultTarget(target *identifierRoleStack) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.defaultTarget = target
}

// settledAttempt waits for upload attempt i (from 0) to arrive and settle: answered, or given up.
func (p *famClientProxy) settledAttempt(t *testing.T, i int) famClientAttemptRecord {
	t.Helper()
	settled := testwait.Until(t, fmt.Sprintf("upload attempt %d to reach the proxy", i+1), func() (<-chan struct{}, bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if i < len(p.settled) {
			return p.settled[i], true
		}
		return nil, false
	})
	testwait.Receive(t, fmt.Sprintf("upload attempt %d to settle", i+1), settled)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts[i]
}

func (p *famClientProxy) recordedAttempts() []famClientAttemptRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.attempts)
}

// famClientForward sends a client's request on to target as the client sent it, and records what
// it presents in the ledger the windows judge token rows by (identifierRecordPresentation), as a
// direct send does: a token the client sends through the proxy is one a request presented.
func famClientForward(ctx context.Context, client *http.Client, target *identifierRoleStack, method, uri string, header http.Header, body []byte) (famClientAnswer, error) {
	outReq, err := http.NewRequestWithContext(ctx, method, target.Process.url(uri), bytes.NewReader(body))
	if err != nil {
		return famClientAnswer{}, err
	}
	outReq.Host = idRefCanonicalHost
	for k, vals := range header {
		for _, v := range vals {
			outReq.Header.Add(k, v)
		}
	}
	outReq.Header.Set("Accept-Encoding", "identity")
	identifierRecordPresentation(outReq.URL.String(), outReq.Header)
	start := time.Now().UTC().Add(-identifierWindowMargin)
	resp, err := client.Do(outReq)
	if err != nil {
		return famClientAnswer{}, err
	}
	respBody, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return famClientAnswer{}, err
	}
	return famClientAnswer{
		status:           resp.StatusCode,
		header:           resp.Header,
		transferEncoding: slices.Clone(resp.TransferEncoding),
		body:             respBody,
		window:           identifierTimeWindow{Start: start, End: time.Now().UTC().Add(identifierWindowMargin)},
	}, nil
}

func famClientWithAnswer(rec famClientAttemptRecord, ans famClientAnswer, dropped bool) famClientAttemptRecord {
	rec.Forwarded = true
	rec.Status = ans.status
	if rb, err := parseRefusalBody(ans.body); err == nil {
		rec.Code = rb.Code
	}
	echoed := ans.header.Get(contracts.IdempotencyKeyHeader)
	rec.KeyEchoed = echoed != "" && echoed == rec.key
	rec.Replayed = ans.header.Get(contracts.IdempotencyReplayedHeader)
	rec.Header = ans.header
	rec.TransferEncoding = ans.transferEncoding
	rec.Answer = ans.body
	rec.Window = ans.window
	rec.Dropped = dropped
	return rec
}

func famClientWriteAnswer(w http.ResponseWriter, ans famClientAnswer) {
	for k, vals := range ans.header {
		if strings.EqualFold(k, "Content-Length") || strings.EqualFold(k, "Transfer-Encoding") {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(ans.status)
	_, _ = w.Write(ans.body)
}

func famClientHangUp(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
		}
	}
}

func famClientObserved(rec famClientAttemptRecord, buildCommit string) identifierObservedAnswer {
	return identifierObservedAnswer{
		Method:           rec.Method,
		Status:           rec.Status,
		Header:           rec.Header,
		TransferEncoding: rec.TransferEncoding,
		Body:             rec.Answer,
		Window:           rec.Window,
		BuildCommit:      buildCommit,
	}
}

type famClientCLIRun struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
	Err      error
}

// famClientStartCLI starts the real dispatch command and answers its run once it exits; within
// bounds it, and the test's end stops it.
func famClientStartCLI(t *testing.T, within time.Duration, cliPath, serverURL, token string, args ...string) <-chan famClientCLIRun {
	t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("bun not found on PATH: %v", err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, bun, append([]string{cliPath}, args...)...)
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
	done := make(chan famClientCLIRun, 1)
	go func() {
		err := cmd.Run()
		run := famClientCLIRun{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
		var exitErr *exec.ExitError
		switch {
		case errors.As(err, &exitErr):
			run.ExitCode = exitErr.ExitCode()
		case err != nil:
			run.Err = err
		}
		done <- run
	}()
	return done
}

func famClientRunCLI(t *testing.T, cliPath, serverURL, token string, args ...string) famClientCLIRun {
	t.Helper()
	run := <-famClientStartCLI(t, 90*time.Second, cliPath, serverURL, token, args...)
	if run.Err != nil {
		t.Fatalf("run dispatch CLI %v: %v", args, run.Err)
	}
	return run
}

// famClientRunCLIHeld runs the dispatch command and takes the snapshot of tables on stack while
// held, the BeforeForward hook of the upload's proxy step, holds the upload. The command first
// sends its own keyed POST /api/v1/markdown/round-trip, whose request_keys row the keyed layer
// settles before it delivers the answer, and only then the upload, so the snapshot brackets the
// upload alone. A caller settles stack first: the command cuts an attempt silent for 20s
// (DISPATCH_WRITE_RETRY.silenceMs) and sends it again.
func famClientRunCLIHeld(t *testing.T, label string, held *famClientHandoff, stack *identifierRoleStack, tables []string, cliPath, serverURL, token string, args ...string) (identifierEffectSnapshot, famClientCLIRun) {
	t.Helper()
	cliDone := famClientStartCLI(t, 90*time.Second, cliPath, serverURL, token, args...)
	testwait.Until(t, label+": the CLI's upload to reach the proxy", func() (bool, bool) {
		select {
		case <-held.reached:
			return true, true
		case early := <-cliDone:
			t.Fatalf("%s: the CLI ended (exit=%d err=%v) before its upload reached the proxy", label, early.ExitCode, early.Err)
		default:
		}
		return false, false
	})
	before := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, tables)
	close(held.resume)
	run := testwait.Receive(t, label+": the CLI to end", cliDone)
	if run.Err != nil {
		t.Fatalf("%s: run dispatch CLI: %v", label, run.Err)
	}
	return before, run
}

// famClientServiceUnsettledRe matches DispatchWriteUnsettledError when its last error is a
// DispatchServiceError (such as an enforcing pre-claim 400 refusal with no Idempotency-Key echo).
var famClientServiceUnsettledRe = regexp.MustCompile(`^([A-Z][A-Z0-9_]+): (.+) \(the last of (\d+) attempts\), and an earlier attempt of the write may have reached Dispatch, so it may or may not have taken effect\.`)

// famClientUnsettledKeyRe matches the advice DispatchWriteUnsettledError prints only when the
// write carried an Idempotency-Key (its key field is set), so it shows the error kept the key.
var famClientUnsettledKeyRe = regexp.MustCompile(`may or may not have taken effect\. Dispatch finishes an attempt it received whatever this command does, so read the write back before you send it again: a new command sends it under a new key\.`)

type famClientParsedOutcome struct {
	Kind       string
	ErrorClass string
	Code       string
	Attempts   int
	Unsettled  bool
	KeyCarried bool
	Message    string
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
				Kind:       "unsettled-refusal",
				ErrorClass: "DispatchWriteUnsettledError",
				Code:       m[1],
				Attempts:   n,
				Unsettled:  true,
				KeyCarried: famClientUnsettledKeyRe.MatchString(combined),
				Message:    combined,
			}, nil
		}
	}
	base, err := parseDispatchCLIOutcome(stdout, stderr, exitCode)
	if err != nil {
		return famClientParsedOutcome{}, err
	}
	out := famClientParsedOutcome{
		Kind:      base.Kind,
		Code:      base.Code,
		Attempts:  base.Attempts,
		Unsettled: base.Unsettled,
		Message:   base.Message,
	}
	switch {
	case base.Unsettled:
		out.ErrorClass = "DispatchWriteUnsettledError"
		out.KeyCarried = famClientUnsettledKeyRe.MatchString(combined)
	case base.Kind == "refusal":
		out.ErrorClass = "DispatchServiceError"
	default:
		out.ErrorClass = "none"
	}
	return out, nil
}

// famClientOutcome parses the CLI's printed outcome and logs it by digest, exit status and error
// class, never by value.
func famClientOutcome(t *testing.T, label string, run famClientCLIRun) (famClientParsedOutcome, error) {
	t.Helper()
	out, err := famClientParseOutcome(run.Stdout, run.Stderr, run.ExitCode)
	t.Logf("%s: CLI exit=%d class=%s kind=%s code=%s attempts=%d key_carried=%t stdout_sha256=%s stderr_sha256=%s parse_err=%v",
		label, run.ExitCode, out.ErrorClass, out.Kind, out.Code, out.Attempts, out.KeyCarried,
		sha256HexString(string(run.Stdout)), sha256HexString(string(run.Stderr)), err)
	return out, err
}

// famClientCheckNoLeak scans the enforcing answer the proxy recorded, the stack's log lines since
// beforeLog, and the CLI's printed output for either side token.
func famClientCheckNoLeak(t *testing.T, label string, stack *identifierRoleStack, beforeLog int, rec famClientAttemptRecord, run famClientCLIRun, tokens []identifierSideTokenPair) {
	t.Helper()
	identifierLeakScan(t, label, rec.sent(), rec.answer(), famClientLogLinesSince(t, label, stack, beforeLog), tokens)
	printed := []string{string(run.Stdout), string(run.Stderr)}
	if findings := scanIdentifierLeaks(nil, nil, printed, identifierLeakScanConfig{CaseID: label + "/cli", Tokens: tokens}); len(findings) != 0 {
		t.Errorf("%s: CLI output leaked a lone-CR identifier side token: %s", label, formatLeakFindingsSummary(findings))
	}
}

// famClientLogLinesSince is each Dispatch line stack logged after the first beforeLog bytes of its
// output.
func famClientLogLinesSince(t *testing.T, label string, stack *identifierRoleStack, beforeLog int) []string {
	t.Helper()
	out := stack.Process.Output.String()
	if beforeLog > len(out) {
		return nil
	}
	parsed, err := parseDispatchLogOutput([]byte(out[beforeLog:]))
	if err != nil {
		t.Fatalf("%s: parse %s logs: %v", label, stack.Role, err)
	}
	return parsed.AllLines
}

// famClientSDKDriverSource is a separately labelled SDK process, not the dispatch command: the
// unchanged DispatchClient keyed upload (projectArtifact with the caller's key), given through its
// declared fetchImpl seam an adapter that adds one fixed Dispatch-Going-Run header to every send
// and records a clone of each answer, and otherwise hands the request to fetch and the response or
// error back unchanged. No production client sends that header (envoy-client has no sender of
// GOING_RUN_HEADER; api.GoingCaller has no production builder), so no stock client can reach
// withinGoingRun's refused-run branch. The two %s are the client's bearer.ts and dispatch-http.ts.
const famClientSDKDriverSource = `import { bearerCredential } from %s;
import { DispatchClient } from %s;

const call = JSON.parse(process.env.FAM_CLIENT_SDK_CALL ?? "{}");
const seen: Promise<Record<string, unknown>>[] = [];
const adapter = Object.assign(
  async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
    const headers = new Headers(init?.headers);
    headers.set("Dispatch-Going-Run", call.run);
    const response = await fetch(input, { ...init, headers });
    const copy = response.clone();
    seen.push(
      copy.arrayBuffer().then((body) => ({
        status: copy.status,
        headers: Object.fromEntries(copy.headers),
        body: Buffer.from(body).toString("base64"),
      }))
    );
    return response;
  },
  { preconnect: fetch.preconnect }
);

const client = new DispatchClient(call.url, bearerCredential(call.token), adapter);
let outcome: Record<string, unknown>;
try {
  const result = await client.projectArtifact(
    call.project,
    { name: call.name, content: call.content, actor: call.actor },
    call.key
  );
  outcome = { kind: "returned", result: Buffer.from(JSON.stringify(result)).toString("base64") };
} catch (error) {
  const fields = (error ?? {}) as Record<string, unknown>;
  outcome = {
    kind: "threw",
    class: error instanceof Error ? error.constructor.name : typeof error,
    code: typeof fields.code === "string" ? fields.code : "",
    status: typeof fields.status === "number" ? fields.status : 0,
    key_matches: fields.key === call.key,
    attempts: typeof fields.attempts === "number" ? fields.attempts : 0,
  };
}
console.log(JSON.stringify({ outcome, observed: await Promise.all(seen) }));
`

type famClientSDK struct {
	bun    string
	dir    string
	driver string
}

// famClientSDKCall is one projectArtifact call; the driver reads it from FAM_CLIENT_SDK_CALL.
type famClientSDKCall struct {
	URL     string            `json:"url"`
	Token   string            `json:"token"`
	Run     string            `json:"run"`
	Project string            `json:"project"`
	Name    string            `json:"name"`
	Content string            `json:"content"`
	Actor   map[string]string `json:"actor"`
	Key     string            `json:"key"`
}

type famClientSDKAnswer struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    []byte            `json:"body"`
}

type famClientSDKOutcome struct {
	Kind       string `json:"kind"`
	Result     []byte `json:"result"`
	Class      string `json:"class"`
	Code       string `json:"code"`
	Status     int    `json:"status"`
	KeyMatches bool   `json:"key_matches"`
	Attempts   int    `json:"attempts"`
}

type famClientSDKRun struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
	Outcome  famClientSDKOutcome
	Observed []famClientSDKAnswer
}

// famClientWriteSDKDriver writes the driver to a directory of its own and binds it, by digest, to
// the exact client modules of the tree whose dispatch command cliPath is, and to bun's version.
func famClientWriteSDKDriver(t *testing.T, cliPath string) famClientSDK {
	t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("bun not found on PATH: %v", err)
	}
	pkg := filepath.Dir(filepath.Dir(cliPath))
	bearerModule := filepath.Join(pkg, "src", "bearer.ts")
	httpModule := filepath.Join(pkg, "src", "dispatch-http.ts")
	digests := make([]string, 0, 2)
	for _, module := range []string{bearerModule, httpModule} {
		raw, err := os.ReadFile(module)
		if err != nil {
			t.Fatalf("read client module beside the dispatch command: %v", err)
		}
		digests = append(digests, sha256HexString(string(raw)))
	}
	source := fmt.Sprintf(famClientSDKDriverSource, strconv.Quote(bearerModule), strconv.Quote(httpModule))
	driver := filepath.Join(t.TempDir(), "keyed-sdk-driver.ts")
	if err := os.WriteFile(driver, []byte(source), 0o600); err != nil {
		t.Fatalf("write SDK driver: %v", err)
	}
	version, err := exec.Command(bun, "--version").Output()
	if err != nil {
		t.Fatalf("bun --version: %v", err)
	}
	t.Logf("SDK process: driver sha256=%s bearer.ts sha256=%s dispatch-http.ts sha256=%s bun=%s",
		sha256HexString(source), digests[0], digests[1], strings.TrimSpace(string(version)))
	return famClientSDK{bun: bun, dir: pkg, driver: driver}
}

func famClientRunSDK(t *testing.T, sdk famClientSDK, call famClientSDKCall, tokens []identifierSideTokenPair) famClientSDKRun {
	t.Helper()
	config, err := json.Marshal(call)
	if err != nil {
		t.Fatalf("encode SDK call: %v", err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, sdk.bun, sdk.driver)
	cmd.Dir = sdk.dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"TMPDIR=" + home,
		"FAM_CLIENT_SDK_CALL=" + string(config),
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	run := famClientSDKRun{}
	var exitErr *exec.ExitError
	switch err := cmd.Run(); {
	case errors.As(err, &exitErr):
		run.ExitCode = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("run SDK driver: %v", err)
	}
	run.Stdout, run.Stderr = stdout.Bytes(), stderr.Bytes()
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	var report struct {
		Outcome  famClientSDKOutcome  `json:"outcome"`
		Observed []famClientSDKAnswer `json:"observed"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &report); run.ExitCode != 0 || err != nil {
		t.Fatalf("SDK driver exit=%d report err=%v stdout_sha256=%s stderr=%q",
			run.ExitCode, err, sha256HexString(stdout.String()), famClientScrub(stderr.String(), tokens))
	}
	run.Outcome, run.Observed = report.Outcome, report.Observed
	return run
}

// famClientScrub replaces each side token, so a failure can show a process's own words.
func famClientScrub(text string, tokens []identifierSideTokenPair) string {
	for _, tok := range tokens {
		for _, side := range []string{tok.Left, tok.Right} {
			if side != "" {
				text = strings.ReplaceAll(text, side, "<side-token>")
			}
		}
	}
	return text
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
		const label = "upload-clients/cli-json-name"
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Upload CLI JSON lone-CR")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		tables := []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"}
		upload := newFamClientHandoff()
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{{Target: head, BeforeForward: upload.hook}})
		newFamKeyedSettler().settle(t, label, head, "Bearer "+head.Creds.PersonalPersonToken, tables)

		const leftTok, rightTok = "UPCLIJSONL", "UPCLIJSONR"
		loneName := leftTok + "\r" + rightTok + ".md"
		tokens := []identifierSideTokenPair{{FieldID: "name", Left: leftTok, Right: rightTok}}
		h.Rig.protectTokens(tokens...)
		beforeLog := len(head.Process.Output.String())
		before, res := famClientRunCLIHeld(t, label, upload, head, tables, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", loneName, "--content", "Synthetic CLI JSON document.\n", "--force")
		after := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, tables)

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
		famClientCheckNoLeak(t, label, head, beforeLog, attempts[0], res, tokens)
		assertEffectSnapshotEqual(t, label, before, after)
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
					ExtraTables:    []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"},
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
					ExtraTables:    []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"},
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
					ExtraTables:    []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"},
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
			tokens := []identifierSideTokenPair{{FieldID: "form:name", Left: left, Right: right}}
			req := identifierBuiltRequest{
				Method:     http.MethodPost,
				Path:       "/api/v1/issues/" + issueKey + "/artifacts?name=",
				Body:       string(mp),
				Headers:    http.Header{"Content-Type": {ct}},
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("upload-empty-qname"),
				SideTokens: tokens,
			}
			ans, _, logLines := head.sendBuilt(t, req)
			identifierLeakScan(t, "upload-clients/v1-query-precedence/explicit-empty-query-name-wins-over-lone-cr-part", req, ans, logLines, tokens)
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
				ExtraTables:    []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"},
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
					ExtraTables:    []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"},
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
			tokens []identifierSideTokenPair
		}{
			{"clean-and-clean", "dup-a.md", "dup-b.md", nil},
			{"lone-cr-and-clean", "V2DUPL\rV2DUPR.md", "dup-clean.md", []identifierSideTokenPair{{FieldID: "form:name", Left: "V2DUPL", Right: "V2DUPR"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mp, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
					{Field: "name", Body: []byte(tc.first)},
					{Field: "name", Body: []byte(tc.second)},
					{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
					{Field: "file", Filename: "v2dup.md", ContentType: "text/markdown", Body: []byte("# V2\n")},
				})
				req := identifierBuiltRequest{
					Method:     http.MethodPost,
					Path:       "/api/v2/issues/" + issueKey + "/artifacts",
					Body:       string(mp),
					Headers:    http.Header{"Content-Type": {ct}},
					Credential: credPersonalPerson,
					UserAgent:  h.nextUserAgent("upload-v2-dup-" + tc.name),
					SideTokens: tc.tokens,
				}
				ans, _, logLines := head.sendBuilt(t, req)
				if ans.status != http.StatusBadRequest {
					t.Fatalf("v2 duplicate name (%s): status=%d, want 400", tc.name, ans.status)
				}
				fieldRowRequireCode(t, ans, "INVALID_BODY")
				if tc.tokens != nil {
					identifierLeakScan(t, "upload-clients/v2-duplicate-fields-invalid-body/"+tc.name, req, ans, logLines, tc.tokens)
				}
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
		// The clean control's tokens are its own, so the stop scan for the lone-CR label's tokens
		// matches no label H accepted.
		cleanLeft, cleanRight := fieldRowTokens("v1-stray-bracket-clean")
		const cleanProj, badProj = "FUP1", "FUP2"
		fieldRowEnsureProject(t, head, cleanProj)
		fieldRowEnsureProject(t, head, badProj)
		rawClean, _ := json.Marshal(map[string]any{
			"project": cleanProj,
			"title":   "Stray closing bracket clean control",
			"labels":  []string{cleanLeft + "-clean-" + cleanRight},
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
	settler := newFamKeyedSettler()

	t.Run("first-attempt-refused", func(t *testing.T) {
		const label = "client/first-attempt-refused"
		const leftTok, rightTok = "CLIFIRSTL", "CLIFIRSTR"
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Client first attempt refused")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		tables := []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"}
		upload := newFamClientHandoff()
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{{Target: head, BeforeForward: upload.hook}})
		settler.settle(t, label, head, "Bearer "+head.Creds.PersonalPersonToken, tables, sharedBase)
		beforeLog := len(head.Process.Output.String())

		before, res := famClientRunCLIHeld(t, label, upload, head, tables, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", leftTok+"\r"+rightTok+".md", "--content", "First attempt refused.\n", "--force")
		after := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, tables)
		out, err := famClientOutcome(t, label, res)

		attempts := proxy.recordedAttempts()
		if len(attempts) != 1 || !attempts[0].HasKey {
			t.Fatalf("%s: got %d keyed attempts, want 1", label, len(attempts))
		}
		if attempts[0].TargetRole != head.Role || attempts[0].Status != http.StatusBadRequest || attempts[0].Code != "INVALID_ARTIFACT" {
			t.Errorf("%s: attempt 1 role=%s status=%d code=%q, want %s 400 INVALID_ARTIFACT",
				label, attempts[0].TargetRole, attempts[0].Status, attempts[0].Code, head.Role)
		}
		if attempts[0].KeyEchoed || attempts[0].Replayed != "" {
			t.Errorf("%s: enforcing refusal must not echo Idempotency-Key or mark a replay", label)
		}
		if err != nil || res.ExitCode == 0 || out.Unsettled || out.ErrorClass != "DispatchServiceError" || out.Code != "INVALID_ARTIFACT" {
			t.Errorf("%s: CLI exit=%d class=%s code=%q err=%v, want settled refusal INVALID_ARTIFACT", label, res.ExitCode, out.ErrorClass, out.Code, err)
		}
		if keys, steps, msgKeys := famKeyedKeyCount(t, head.Pool, attempts[0].key); keys != 0 || steps != 0 || msgKeys != 0 {
			t.Errorf("%s: refused write left key rows (request_keys=%d steps=%d message_send_request_keys=%d)", label, keys, steps, msgKeys)
		}
		famClientCheckNoLeak(t, label, head, beforeLog, attempts[0], res, []identifierSideTokenPair{{FieldID: "name", Left: leftTok, Right: rightTok}})
		assertEffectSnapshotEqual(t, label, before, after)
	})

	t.Run("lost-refusal", func(t *testing.T) {
		const label = "client/lost-refusal"
		const leftTok, rightTok = "CLILOSTRL", "CLILOSTRR"
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Client lost refusal")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		tables := []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"}
		upload := newFamClientHandoff()
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{
			{Target: head, Drop: true, BeforeForward: upload.hook},
			{Target: head},
		})
		settler.settle(t, label, head, "Bearer "+head.Creds.PersonalPersonToken, tables, sharedBase)
		beforeLog := len(head.Process.Output.String())

		before, res := famClientRunCLIHeld(t, label, upload, head, tables, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", leftTok+"\r"+rightTok+".md", "--content", "Lost refusal retry.\n", "--force")
		after := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, tables)
		out, err := famClientOutcome(t, label, res)

		attempts := proxy.recordedAttempts()
		if len(attempts) != 2 {
			t.Fatalf("%s: got %d attempts, want 2 (attempt 1 dropped, attempt 2 enforcing)", label, len(attempts))
		}
		if !attempts[0].HasKey || attempts[0].KeySHA256 != attempts[1].KeySHA256 || attempts[0].BodySHA256 != attempts[1].BodySHA256 {
			t.Errorf("%s: retry did not reuse identical Idempotency-Key and body", label)
		}
		for i, a := range attempts {
			if a.TargetRole != head.Role || a.Status != http.StatusBadRequest || a.Code != "INVALID_ARTIFACT" || a.KeyEchoed || a.Replayed != "" {
				t.Errorf("%s: attempt %d role=%s status=%d code=%q keyEchoed=%v replayed=%q, want %s 400 INVALID_ARTIFACT with no key echo",
					label, i+1, a.TargetRole, a.Status, a.Code, a.KeyEchoed, a.Replayed, head.Role)
			}
		}
		if err != nil || res.ExitCode == 0 || !out.Unsettled || out.Kind != "unsettled-refusal" || !out.KeyCarried || out.Code != "INVALID_ARTIFACT" || out.Attempts != 2 {
			t.Errorf("%s: CLI exit=%d outcome=%s/%s code=%q keyCarried=%t attempts=%d err=%v, want DispatchWriteUnsettledError with its key after INVALID_ARTIFACT (2 attempts)",
				label, res.ExitCode, out.ErrorClass, out.Kind, out.Code, out.KeyCarried, out.Attempts, err)
		}
		if keys, steps, msgKeys := famKeyedKeyCount(t, head.Pool, attempts[0].key); keys != 0 || steps != 0 || msgKeys != 0 {
			t.Errorf("%s: refused write left key rows (request_keys=%d steps=%d message_send_request_keys=%d)", label, keys, steps, msgKeys)
		}
		famClientCheckNoLeak(t, label, head, beforeLog, attempts[1], res, []identifierSideTokenPair{{FieldID: "name", Left: leftTok, Right: rightTok}})
		assertEffectSnapshotEqual(t, label, before, after)
	})

	if sharedBase == nil {
		return
	}

	t.Run("lost-warning-build-answer", func(t *testing.T) {
		const label = "client/lost-warning-build-answer"
		const leftTok, rightTok = "CLILOSTWL", "CLILOSTWR"
		ctx := context.Background()
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Client lost warning build answer")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		retry := newFamClientHandoff()
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{
			{Target: sharedBase, Drop: true},
			{Target: head, BeforeForward: retry.hook},
		})
		head.openWindow(t, label)

		cliDone := famClientStartCLI(t, 3*time.Minute, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", leftTok+"\r"+rightTok+".md", "--content", "Committed on warning build.\n", "--force")
		first := proxy.settledAttempt(t, 0)
		testwait.Receive(t, label+": the CLI's retry to reach the proxy", retry.reached)
		login := famKeyedKeyLogin(t, head.Pool, first.key)
		head.quiesce(t, label)
		rowBefore := famKeyedKeyRowDigest(t, head.Pool, login, first.key)
		versionsBefore, writeBefore := famKeyedArtifactWriteDigest(t, head.Pool, issueKey)
		beforeLog := len(head.Process.Output.String())
		beforeRetry := captureEffectSnapshot(t, ctx, head.Pool, head.Probes, []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"})
		close(retry.resume)

		res := testwait.Receive(t, label+": the CLI to end", cliDone)
		if res.Err != nil {
			t.Fatalf("%s: run dispatch CLI: %v", label, res.Err)
		}
		head.quiesce(t, label)
		afterRetry := captureEffectSnapshot(t, ctx, head.Pool, head.Probes, []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"})
		out, err := famClientOutcome(t, label, res)

		attempts := proxy.recordedAttempts()
		if len(attempts) != 2 {
			t.Fatalf("%s: got %d attempts, want 2", label, len(attempts))
		}
		if !attempts[0].HasKey || attempts[0].KeySHA256 != attempts[1].KeySHA256 || attempts[0].BodySHA256 != attempts[1].BodySHA256 {
			t.Errorf("%s: retry did not reuse identical Idempotency-Key and body", label)
		}
		if attempts[0].TargetRole != sharedBase.Role || attempts[0].Status != http.StatusCreated || !attempts[0].KeyEchoed || !attempts[0].Dropped {
			t.Errorf("%s: attempt 1 role=%s status=%d keyEchoed=%v dropped=%v, want %s 201 with key echo, dropped",
				label, attempts[0].TargetRole, attempts[0].Status, attempts[0].KeyEchoed, attempts[0].Dropped, sharedBase.Role)
		}
		if attempts[1].TargetRole != head.Role || attempts[1].Status != http.StatusBadRequest || attempts[1].Code != "INVALID_ARTIFACT" || attempts[1].KeyEchoed || attempts[1].Replayed != "" {
			t.Errorf("%s: attempt 2 role=%s status=%d code=%q keyEchoed=%v replayed=%q, want %s 400 INVALID_ARTIFACT with no key echo",
				label, attempts[1].TargetRole, attempts[1].Status, attempts[1].Code, attempts[1].KeyEchoed, attempts[1].Replayed, head.Role)
		}
		if err != nil || res.ExitCode == 0 || !out.Unsettled || out.Kind != "unsettled-refusal" || !out.KeyCarried || out.Code != "INVALID_ARTIFACT" || out.Attempts != 2 {
			t.Errorf("%s: CLI exit=%d outcome=%s/%s code=%q keyCarried=%t attempts=%d err=%v, want DispatchWriteUnsettledError with its key after INVALID_ARTIFACT (2 attempts)",
				label, res.ExitCode, out.ErrorClass, out.Kind, out.Code, out.KeyCarried, out.Attempts, err)
		}
		famClientCheckNoLeak(t, label, head, beforeLog, attempts[1], res, []identifierSideTokenPair{{FieldID: "name", Left: leftTok, Right: rightTok}})
		assertEffectSnapshotEqual(t, label+"(post-attempt1)", beforeRetry, afterRetry)
		if got := famKeyedKeyRowDigest(t, head.Pool, login, first.key); got != rowBefore {
			t.Errorf("%s: B's held request_keys row changed on the H retry", label)
		}
		if versions, write := famKeyedArtifactWriteDigest(t, head.Pool, issueKey); versionsBefore != 1 || versions != 1 || write != writeBefore {
			t.Errorf("%s: B's committed upload changed (versions before=%d after=%d)", label, versionsBefore, versions)
		}
	})

	t.Run("lost-refusal-retried-on-warning-build", func(t *testing.T) {
		const label = "client/lost-refusal-retried-on-warning-build"
		issueKey, _ := fieldRowCreateIssue(t, head, proj, "Client lost refusal retried on warning build")
		uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
		proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{
			{Target: head, Drop: true},
			{Target: sharedBase},
		})

		const leftTok, rightTok = "CLIROLLL", "CLIROLLR"
		tokens := []identifierSideTokenPair{{FieldID: "name", Left: leftTok, Right: rightTok}}
		h.Rig.protectTokens(tokens...)
		beforeLog := len(head.Process.Output.String())
		res := famClientRunCLI(t, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
			"artifact", "--issue", issueKey, "--name", leftTok+"\r"+rightTok+".md", "--content", "Retried on warning build.\n", "--force")
		out, err := famClientOutcome(t, label, res)

		attempts := proxy.recordedAttempts()
		if len(attempts) != 2 {
			t.Fatalf("%s: got %d attempts, want 2", label, len(attempts))
		}
		if !attempts[0].HasKey || attempts[0].KeySHA256 != attempts[1].KeySHA256 || attempts[0].BodySHA256 != attempts[1].BodySHA256 {
			t.Errorf("%s: retry did not reuse identical Idempotency-Key and body", label)
		}
		if attempts[0].TargetRole != head.Role || attempts[0].Status != http.StatusBadRequest || attempts[0].Code != "INVALID_ARTIFACT" || attempts[0].KeyEchoed {
			t.Errorf("%s: attempt 1 role=%s status=%d code=%q keyEchoed=%v, want %s 400 INVALID_ARTIFACT keyEchoed=false",
				label, attempts[0].TargetRole, attempts[0].Status, attempts[0].Code, attempts[0].KeyEchoed, head.Role)
		}
		// The CLI prints the answer of B, the unprotected baseline that stored the name, so only the
		// head's answer and lines are held to the tokens.
		identifierLeakScan(t, label, attempts[0].sent(), attempts[0].answer(), famClientLogLinesSince(t, label, head, beforeLog), tokens)
		if attempts[1].TargetRole != sharedBase.Role || attempts[1].Status != http.StatusCreated || !attempts[1].KeyEchoed {
			t.Errorf("%s: attempt 2 role=%s status=%d keyEchoed=%v, want %s 201 keyEchoed=true",
				label, attempts[1].TargetRole, attempts[1].Status, attempts[1].KeyEchoed, sharedBase.Role)
		}
		if err != nil || res.ExitCode != 0 || out.ErrorClass != "none" {
			t.Errorf("%s: CLI exit=%d class=%s err=%v, want exit 0 with no error", label, res.ExitCode, out.ErrorClass, err)
		}
		var storedCount int
		if err := head.Pool.QueryRow(context.Background(),
			`SELECT COUNT(*) FROM artifacts WHERE issue_key = $1 AND name = $2`,
			issueKey, leftTok+"\r"+rightTok+".md").Scan(&storedCount); err != nil || storedCount != 1 {
			t.Errorf("%s: warning-build retry should have stored artifact (count=%d err=%v)", label, storedCount, err)
		}
	})
}
