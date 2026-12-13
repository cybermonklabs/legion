//go:build e2e

// Package identifiercapture captures the LINUX-3242 fixture inventory from the warning build's own
// envoy-dispatch process. It lives on the capture branch alone and is never delivered.
package identifiercapture

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const warningCommit = "6cece6d2631cdcae657df24b08c873a9acc6e08d"

const (
	apiFixtures = "packages/envoy/internal/dispatch/api/testdata/identifier-refusals"
	cmdFixtures = "packages/envoy/cmd/dispatch/testdata/identifier-refusals"
)

const resultCommit = "0123456789abcdef0123456789abcdef01234567"

const twoChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n"

func TestCaptureIdentifierRefusalFixtures(t *testing.T) {
	binary, out, admin, mode := os.Getenv("CAPTURE_W_BIN"), os.Getenv("CAPTURE_OUT"), os.Getenv("DISPATCH_TEST_DATABASE_URL"), os.Getenv("CAPTURE_MODE")
	if binary == "" || out == "" || admin == "" || (mode != "small" && mode != "full") {
		t.Fatal("CAPTURE_W_BIN, CAPTURE_OUT, DISPATCH_TEST_DATABASE_URL and CAPTURE_MODE (small or full) are required: a run without them captures nothing")
	}
	r := startRig(t, binary, out, admin)
	defer r.finish()
	r.captureHealth()
	r.mintCredential()
	if mode == "small" {
		r.captureT15(true)
		return
	}
	r.captureFull()
}

// rig is the warning process, its isolated database and what the capture has written.
type rig struct {
	t          *testing.T
	ctx        context.Context
	out        string
	base       string
	port       int
	person     string
	agentToken string
	token      string
	db         *pgx.Conn
	cmd        *exec.Cmd
	exited     chan error
	stderr     *lockedBuffer
	stderrPath string
	timings    map[string]float64
	records    []map[string]any
	skipped    []map[string]string
	counter    int
	projects   int
	prs        int
}

type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

func (b *lockedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Len()
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

func startRig(t *testing.T, binary, out, admin string) *rig {
	for _, dir := range []string{apiFixtures, cmdFixtures, "private", "requests"} {
		if err := os.MkdirAll(filepath.Join(out, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	database := testdb.DatabaseOn(t, admin, "", "l3242_capture")
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal("connect to the capture database")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	r := &rig{
		t: t, ctx: ctx, out: out, person: "capture-person@example.test", agentToken: "l3242-shared-" + randomHex(t, 12),
		db: conn, stderr: &lockedBuffer{}, timings: map[string]float64{}, exited: make(chan error, 1),
	}
	home := t.TempDir()
	registry := startRegistryStandIn(t)
	accountToken := filepath.Join(home, "listener-account-token")
	if err := os.WriteFile(accountToken, []byte("l3242-capture-listener-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	held := cmdtest.HoldPort(t)
	r.port = held.Port
	r.base = "http://127.0.0.1:" + strconv.Itoa(held.Port)
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"TMPDIR=" + home,
		"DATABASE_URL=" + database,
		"DISPATCH_AGENT_TOKEN=" + r.agentToken,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST=" + home,
		"DISPATCH_NATS_DISABLED=1",
		"DISPATCH_SPEC_ROOTS=SPEC-1",
		"ENVOY_URL=" + registry.URL,
		"ENVOY_ACCOUNT_TOKEN_FILE=" + accountToken,
	}
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	r.stderrPath = filepath.Join(out, "private", "warning-process.stderr")
	stderrFile, err := os.Create(r.stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	stdoutFile, err := os.Create(filepath.Join(out, "private", "warning-process.stdout"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = io.MultiWriter(stderrFile, r.stderr)
	cmd.Stdout = stdoutFile
	started := time.Now()
	if err := cmd.Start(); err != nil {
		cmdtest.CloseExtraFiles(cmd)
		t.Fatalf("start the warning build: %v", err)
	}
	cmdtest.CloseExtraFiles(cmd)
	r.cmd = cmd
	go func() {
		r.exited <- cmd.Wait()
		_ = stderrFile.Close()
		_ = stdoutFile.Close()
	}()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	listening := `msg="dispatch: listening" addr=127.0.0.1:` + strconv.Itoa(held.Port)
	deadline := time.Now().Add(5 * time.Minute)
	for {
		select {
		case err := <-r.exited:
			t.Fatalf("the warning build exited before it served (%v):\n%s", err, r.stderr.String())
		default:
		}
		if strings.Contains(r.stderr.String(), listening) {
			response, err := http.Get(r.base + "/healthz")
			if err == nil {
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
				if response.StatusCode == http.StatusOK {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the warning build did not serve within 5 minutes:\n%s", r.stderr.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.timings["startup_seconds"] = time.Since(started).Seconds()
	t.Logf("timing: startup %.3fs", r.timings["startup_seconds"])
	return r
}

// finish stops the warning process with SIGTERM, as a deploy does, and writes the index of every
// fixture, its timings and each fixture the run did not capture with the reason.
func (r *rig) finish() {
	t := r.t
	if r.cmd != nil && r.cmd.ProcessState == nil {
		_ = r.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-r.exited:
			code := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				code = -1
			}
			r.timings["exit_status"] = float64(code)
			t.Logf("warning build exit status %d", code)
		case <-time.After(60 * time.Second):
			_ = r.cmd.Process.Kill()
			t.Error("the warning build did not exit within 60 s of SIGTERM")
		}
	}
	index := map[string]any{
		"warning_commit": warningCommit,
		"timings":        r.timings,
		"fixtures":       r.records,
		"not_captured":   r.skipped,
	}
	raw, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.out, "capture-index.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// seed sends a JSON write as the person through header identity: setup, never a fixture.
func (r *rig) seed(method, path string, body any, want int) []byte {
	r.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	return r.seedRaw(method, path, "application/json", reader, want, nil)
}

func (r *rig) seedRaw(method, path, contentType string, body io.Reader, want int, header http.Header) []byte {
	r.t.Helper()
	request, err := http.NewRequest(method, r.base+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", contentType)
	}
	request.Header.Set("X-Dispatch-User", r.person)
	for name, values := range header {
		if values == nil {
			request.Header.Del(name)
			continue
		}
		request.Header[name] = values
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		r.t.Fatalf("seed %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	if want != 0 && response.StatusCode != want {
		r.t.Fatalf("seed %s %s answered %d, want %d: %s", method, path, response.StatusCode, want, answer)
	}
	return answer
}

func (r *rig) seedAgent(method, path string, body any, want int) []byte {
	r.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.seedRaw(method, path, "application/json", bytes.NewReader(raw), want, http.Header{
		"Authorization": {"Bearer " + r.agentToken}, "X-Dispatch-User": nil,
	})
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

// exchange is one captured request: the curl command form of the plan's fixture table, run by
// bash with the capture's substitutions in its environment.
type exchange struct {
	method      string
	path        string
	contentType string
	body        []byte
	credential  string
	key         string
	userAgent   string
}

type answer struct {
	status  int
	headers []byte
	body    []byte
	header  http.Header
	seconds float64
}

func (e exchange) command(name, requestFile string) string {
	parts := []string{"curl -sS", "-D " + name + ".headers", "-o " + name + ".body", `-H "Authorization: Bearer $CAPTURE_AUTH"`}
	if e.body != nil {
		parts = append(parts, "-H 'Content-Type: "+e.contentType+"'")
	}
	if e.key != "" {
		parts = append(parts, `-H "Idempotency-Key: $CAPTURE_KEY"`)
	}
	if e.userAgent != "" {
		parts = append(parts, `-A "$CAPTURE_USER_AGENT"`)
	}
	if (e.body != nil && e.method != http.MethodPost) || (e.body == nil && e.method != http.MethodGet) {
		parts = append(parts, "-X "+e.method)
	}
	if e.body != nil {
		parts = append(parts, "--data-binary @"+requestFile)
	}
	parts = append(parts, `"$CAPTURE_BASE_URL`+e.path+`"`)
	return strings.Join(parts, " ")
}

func (r *rig) credentialValue(credential string) (string, string) {
	switch credential {
	case "person":
		return r.token, "a personal token (dsp_) the warning build minted for " + r.person + " with scopes person and approve; value not recorded"
	case "agent":
		return r.agentToken, "the warning build's shared agent token (DISPATCH_AGENT_TOKEN), a random synthetic value; value not recorded"
	}
	r.t.Fatalf("unknown credential %q", credential)
	return "", ""
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// send runs e's curl command in dir, writing name.headers and name.body there, with the request
// bytes in requestFile (relative to dir).
func (r *rig) send(dir, name, requestFile string, e exchange) (answer, string, map[string]string) {
	t := r.t
	t.Helper()
	if strings.ContainsAny(e.path, "\"$`\\ ") {
		t.Fatalf("path %q holds a character the shell command would read", e.path)
	}
	if e.contentType == "" {
		e.contentType = "application/json"
	}
	absolute := filepath.Join(r.out, dir)
	if e.body != nil {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(absolute, requestFile)), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(absolute, requestFile)); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(filepath.Join(absolute, requestFile), e.body, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	command := e.command(name, requestFile)
	auth, authNote := r.credentialValue(e.credential)
	cmd := exec.Command("bash", "-c", command)
	cmd.Dir = absolute
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"CAPTURE_BASE_URL=" + r.base,
		"CAPTURE_AUTH=" + auth,
		"CAPTURE_KEY=" + e.key,
		"CAPTURE_USER_AGENT=" + e.userAgent,
	}
	started := time.Now()
	output, err := cmd.CombinedOutput()
	seconds := time.Since(started).Seconds()
	if err != nil {
		t.Fatalf("%s: %v: %s", command, err, output)
	}
	headers, err := os.ReadFile(filepath.Join(absolute, name+".headers"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(absolute, name+".body"))
	if err != nil {
		t.Fatal(err)
	}
	status, header := parseHeaders(t, headers)
	substitutions := map[string]string{
		"CAPTURE_BASE_URL": r.base + " (the isolated loopback warning process)",
		"CAPTURE_AUTH":     authNote,
	}
	if e.key != "" {
		substitutions["CAPTURE_KEY"] = e.key
	}
	if e.userAgent != "" {
		substitutions["CAPTURE_USER_AGENT"] = e.userAgent
	}
	return answer{status: status, headers: headers, body: body, header: header, seconds: seconds}, command, substitutions
}

func parseHeaders(t *testing.T, raw []byte) (int, http.Header) {
	t.Helper()
	blocks := strings.Split(strings.TrimRight(string(raw), "\r\n"), "\r\n\r\n")
	last := blocks[len(blocks)-1]
	lines := strings.SplitN(last, "\r\n", 2)
	fields := strings.Fields(lines[0])
	if len(fields) < 2 {
		t.Fatalf("no status line in %q", raw)
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("status line %q", lines[0])
	}
	header := http.Header{}
	if len(lines) == 2 {
		reader := textproto.NewReader(bufio.NewReader(strings.NewReader(lines[1] + "\r\n\r\n")))
		mime, err := reader.ReadMIMEHeader()
		if err != nil {
			t.Fatalf("headers %q: %v", lines[1], err)
		}
		header = http.Header(mime)
	}
	return status, header
}

// shape is the parsed shape the fixture's reader expects: the status, and for a JSON body each
// top-level member with its JSON type, the code, and whether the decoded error holds a CR.
func shape(status int, header http.Header, body []byte) map[string]any {
	parsed := map[string]any{"status": status}
	if !strings.HasPrefix(header.Get("Content-Type"), "application/json") {
		return parsed
	}
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		parsed["json"] = "not an object: " + err.Error()
		return parsed
	}
	members := map[string]string{}
	for name, value := range object {
		members[name] = jsonType(value)
	}
	parsed["members"] = members
	if code, ok := object["code"].(string); ok {
		parsed["code"] = code
	}
	if message, ok := object["error"].(string); ok {
		parsed["error_holds_cr"] = strings.Contains(message, "\r")
		parsed["error_holds_crlf"] = strings.Contains(message, "\r\n")
		parsed["error_holds_backslash_r"] = strings.Contains(message, `\r`)
	}
	return parsed
}

func jsonType(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	default:
		return "object"
	}
}

// record writes the fixture's metadata beside it and keeps it for the index.
func (r *rig) record(dir, name, command, requestFile string, e exchange, a answer, substitutions map[string]string, notes map[string]any) {
	t := r.t
	absolute := filepath.Join(r.out, dir)
	meta := map[string]any{
		"fixture":        name,
		"directory":      dir,
		"warning_commit": warningCommit,
		"command":        command,
		"substitutions":  substitutions,
		"headers":        map[string]string{"file": name + ".headers", "sha256": fileSHA(t, filepath.Join(absolute, name+".headers"))},
		"body":           map[string]string{"file": name + ".body", "sha256": fileSHA(t, filepath.Join(absolute, name+".body"))},
		"content_type":   a.header.Get("Content-Type"),
		"status":         a.status,
		"shape":          shape(a.status, a.header, a.body),
		"seconds":        a.seconds,
		"request": map[string]any{
			"method": e.method, "path": e.path, "content_type": e.contentType, "credential": e.credential,
			"idempotency_key": e.key != "", "user_agent": e.userAgent != "",
		},
	}
	if e.body != nil {
		request := meta["request"].(map[string]any)
		request["file"] = requestFile
		request["sha256"] = fileSHA(t, filepath.Join(absolute, requestFile))
		request["bytes"] = len(e.body)
	}
	if replayed := a.header.Get("Idempotency-Replayed"); replayed != "" {
		meta["idempotency_replayed"] = replayed
	}
	if echoed := a.header.Get("Idempotency-Key"); echoed != "" {
		meta["idempotency_key_echoed"] = echoed == e.key
	}
	for key, value := range notes {
		meta[key] = value
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(absolute, name+".meta.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	r.records = append(r.records, meta)
	t.Logf("captured %s/%s: %d %v in %.3fs", dir, name, a.status, meta["shape"].(map[string]any)["code"], a.seconds)
}

// capture sends e once and records it as dir/name.
func (r *rig) capture(dir, name string, e exchange, notes map[string]any) answer {
	r.t.Helper()
	requestFile := "requests/" + name + ".request"
	a, command, substitutions := r.send(dir, name, requestFile, e)
	r.record(dir, name, command, requestFile, e, a, substitutions, notes)
	return a
}

// keyed captures a keyed refusal as the warning build stores it and its byte-for-byte repeat under
// the same key: stored-refusal-<id>-<variant> and replayed-refusal-<id>-<variant>. It fails when
// the first answer is not the refusal want names, or the repeat is no replay of it.
func (r *rig) keyed(id, variant, want string, e exchange, notes map[string]any) (answer, answer) {
	t := r.t
	t.Helper()
	r.counter++
	e.key = fmt.Sprintf("l3242-%s-%d-%s", strings.ToLower(id), r.counter, randomHex(t, 6))
	suffix := id
	if variant != "" {
		suffix += "-" + variant
	}
	stored := "stored-refusal-" + suffix
	replayed := "replayed-refusal-" + suffix
	requestFile := "requests/" + stored + ".request"
	if notes == nil {
		notes = map[string]any{}
	}
	notes["template"] = id
	notes["variant"] = variant
	notes["expected_code"] = want
	first, command, substitutions := r.send(apiFixtures, stored, requestFile, e)
	r.record(apiFixtures, stored, command, requestFile, e, first, substitutions, merge(notes, map[string]any{"role": "stored", "pair": replayed}))
	second, command, substitutions := r.send(apiFixtures, replayed, requestFile, e)
	r.record(apiFixtures, replayed, command, requestFile, e, second, substitutions, merge(notes, map[string]any{"role": "replayed", "pair": stored}))
	if code, _ := shape(first.status, first.header, first.body)["code"].(string); first.status < 400 || code != want {
		t.Errorf("%s answered %d %s, want the refusal %s", stored, first.status, code, want)
	}
	if second.header.Get("Idempotency-Replayed") != "?1" || !bytes.Equal(first.body, second.body) || first.status != second.status {
		t.Errorf("%s is no replay of %s: status %d/%d, replayed header %q", replayed, stored, first.status, second.status, second.header.Get("Idempotency-Replayed"))
	}
	return first, second
}

func merge(maps ...map[string]any) map[string]any {
	merged := map[string]any{}
	for _, m := range maps {
		for key, value := range m {
			merged[key] = value
		}
	}
	return merged
}

func (r *rig) notCaptured(fixture, reason string) {
	r.skipped = append(r.skipped, map[string]string{"fixture": fixture, "reason": reason})
	r.t.Logf("not captured: %s: %s", fixture, reason)
}

func (r *rig) captureHealth() {
	t := r.t
	cmd := exec.Command("bash", "-c", `curl -fsS "$CAPTURE_BASE_URL/healthz" -o health-warning.json`)
	cmd.Dir = filepath.Join(r.out, cmdFixtures)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "CAPTURE_BASE_URL=" + r.base}
	started := time.Now()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("read /healthz: %v: %s", err, output)
	}
	r.timings["health_request_seconds"] = time.Since(started).Seconds()
	path := filepath.Join(r.out, cmdFixtures, "health-warning.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var health map[string]any
	if err := json.Unmarshal(raw, &health); err != nil {
		t.Fatalf("/healthz answered no JSON object: %v", err)
	}
	if health["commit"] != warningCommit {
		t.Fatalf("/healthz commit = %v, want the warning build %s: the capture would prove nothing", health["commit"], warningCommit)
	}
	members := map[string]string{}
	for name, value := range health {
		members[name] = jsonType(value)
	}
	meta := map[string]any{
		"fixture":          "health-warning.json",
		"directory":        cmdFixtures,
		"warning_commit":   warningCommit,
		"command":          `curl -fsS "$CAPTURE_BASE_URL/healthz" -o health-warning.json`,
		"substitutions":    map[string]string{"CAPTURE_BASE_URL": r.base + " (the isolated loopback warning process)"},
		"body":             map[string]string{"file": "health-warning.json", "sha256": fileSHA(t, path)},
		"content_type":     "application/json (curl -o keeps no headers; the route writes JSON)",
		"seconds":          r.timings["health_request_seconds"],
		"shape":            map[string]any{"members": members, "commit": health["commit"], "fleet_commit": health["fleet_commit"], "idempotency_keys": health["idempotency_keys"], "schema_version": health["schema_version"]},
		"process_settings": "DISPATCH_IDENTITY=header:X-Dispatch-User (trusted), DISPATCH_NATS_DISABLED=1, DISPATCH_SPEC_ROOTS=SPEC-1, ENVOY_URL the in-test registry stand-in, files in Postgres",
	}
	raw, err = json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.out, cmdFixtures, "health-warning.json.meta.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	r.records = append(r.records, meta)
	t.Logf("timing: health request %.3fs; commit %v fleet_commit %v idempotency_keys %v", r.timings["health_request_seconds"], health["commit"], health["fleet_commit"], health["idempotency_keys"])
}

// mintCredential mints the personal token the captures present (CAPTURE_AUTH), through the
// warning build's own mint, as the person header identity names.
func (r *rig) mintCredential() {
	minted := decode[struct {
		Token string `json:"token"`
	}](r.t, r.seed(http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "l3242 capture", "scopes": []string{"person", "approve"}}, http.StatusCreated))
	if !strings.HasPrefix(minted.Token, "dsp_") {
		r.t.Fatal("the warning build minted no personal token")
	}
	r.token = minted.Token
}

func (r *rig) project(key string) {
	r.t.Helper()
	r.seed(http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key + " project"}, http.StatusCreated)
}

type createdIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

func (r *rig) issue(project, title, spec string) createdIssue {
	r.t.Helper()
	return decode[createdIssue](r.t, r.seed(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "force": true,
	}, http.StatusCreated))
}

type uploaded struct {
	Artifact struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"artifact"`
	Version struct {
		Number int `json:"number"`
	} `json:"version"`
}

func (r *rig) document(owner, name, content string) uploaded {
	r.t.Helper()
	return decode[uploaded](r.t, r.seed(http.MethodPost, owner+"/artifacts", map[string]any{"name": name, "content": content}, http.StatusCreated))
}

func multipartBody(t *testing.T, fields map[string]string, filename, contentType string, content []byte) ([]byte, string) {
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

func pngBytes(body string) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), body...)
}

func (r *rig) image(issueKey, name, pixels string) uploaded {
	r.t.Helper()
	body, contentType := multipartBody(r.t, map[string]string{"name": name}, name, "image/png", pngBytes(pixels))
	return decode[uploaded](r.t, r.seedRaw(http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", contentType, bytes.NewReader(body), http.StatusCreated, nil))
}

func jsonBody(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// resultIssue makes an issue with a Verification document holding k1 and k2 and an image the
// result's screenshot names, as TestResultScreenshotsWarnOfALoneCRAndKeepTheExistingReferenceCheck
// does, and answers the issue key and the image's dispatch:// reference.
func (r *rig) resultIssue(project string) (string, string) {
	r.project(project)
	key := r.issue(project, "A screenshot's reference", "A spec\n").Key
	r.document("/api/v1/issues/"+key, "verification.md", twoChecks)
	shot := r.image(key, "shot.png", "pixels")
	return key, "dispatch://" + key + "/artifact/" + shot.Artifact.Slug
}

// resultRequest is a result of k1 naming screenshots, recorded by a session: a bearer names the
// session it records for (ACTOR_KIND otherwise).
func resultRequest(screenshots ...string) map[string]any {
	return map[string]any{
		"check": "k1", "verdict": "pass", "commit": resultCommit,
		"negative_control": "Broke what the check proves and the run failed.",
		"screenshots":      screenshots,
		"actor":            map[string]any{"kind": "session", "id": "capture-recorder-session"},
	}
}

// captureT15 captures T15, RESULT_INPUT's `screenshot %q names no image document of %s or %s`,
// from the recording route. small captures the one pair of the small case alone.
func (r *rig) captureT15(small bool) {
	t := r.t
	key, shot := r.resultIssue("CAPA")
	half := len(shot) / 2
	forms := []struct{ variant, value, note string }{
		{"r1-leading-lone-cr", "\r" + shot, "a lone CR before the reference"},
	}
	if !small {
		forms = append(forms,
			struct{ variant, value, note string }{"r1-interior-lone-cr", shot[:half] + "\r" + shot[half:], "a lone CR inside the reference"},
			struct{ variant, value, note string }{"r1-interior-crlf", shot[:half] + "\r\n" + shot[half:], "a CR LF inside the reference"},
			struct{ variant, value, note string }{"r1-interior-backslash-r", shot[:half] + `\r` + shot[half:], "a literal backslash and r inside the reference, which %q writes as \\\\r"},
			struct{ variant, value, note string }{"r1-interior-backslash-lone-cr", shot[:half] + "\\\r" + shot[half:], "a literal backslash then a lone CR inside the reference, which %q writes as \\\\\\r"},
		)
	}
	for _, form := range forms {
		started := time.Now()
		first, second := r.keyed("T15", form.variant, "RESULT_INPUT", exchange{
			method: http.MethodPost, path: "/api/v1/issues/" + key + "/results",
			body: jsonBody(t, resultRequest(form.value)), credential: "person",
		}, map[string]any{"slot": "screenshot %q (slot 1, request)", "form": form.note, "route": "POST /api/v1/issues/{key}/results"})
		if small {
			r.timings["t15_stored_request_seconds"] = first.seconds
			r.timings["t15_replayed_request_seconds"] = second.seconds
			t.Logf("timing: T15 stored %.3fs, replayed %.3fs (pair %.3fs)", first.seconds, second.seconds, time.Since(started).Seconds())
		}
	}
}

// startRegistryStandIn serves the listener reads the captured refusals need, as the Dispatch
// tests' stand-in listeners do: no session list, and a live registry record for a session whose id
// starts with holder- (a claim's holder) and none for any other (a broadcast's absent recipient).
// Every other call answers 404.
func startRegistryStandIn(t *testing.T) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/holder-"):
			record, _ := json.Marshal(map[string]any{
				"session_id": strings.TrimPrefix(r.URL.Path, "/v1/registry/"), "title": "capture holder", "state": "live",
				"last_seen": time.Now().UnixMilli(), "capabilities": []string{"steer", "btw", "aside"},
			})
			_, _ = w.Write(record)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(server.Close)
	return server
}
