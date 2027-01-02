package hooks

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

const childMarker = "__agent-host-hook__"

func TestMain(m *testing.M) {
	if spec, ok := os.LookupEnv(wrapperVariable); ok {
		os.Exit(runWrapper(spec))
	}
	if len(os.Args) > 1 && os.Args[1] == childMarker {
		self, _ := os.Executable()
		os.Exit(Execute(context.Background(), &Process{Self: []string{self, childMarker}}, os.Args[2:]))
	}
	os.Exit(m.Run())
}

const wrapperVariable = "HOOK_PARITY_WRAPPER"

type wrapperSpec struct {
	Setup     string   `json:"setup"`
	Argv      []string `json:"argv"`
	ParentOut string   `json:"parentOut"`
}

func runWrapper(raw string) int {
	var spec wrapperSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		fmt.Fprintln(os.Stderr, "parity wrapper:", err)
		return 97
	}
	pid := strconv.Itoa(os.Getpid())
	start := procStart(os.Getpid())
	if err := os.WriteFile(spec.ParentOut, []byte(pid+" "+start), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "parity wrapper:", err)
		return 97
	}
	env := []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, wrapperVariable+"=") {
			env = append(env, entry)
		}
	}
	if spec.Setup != "" {
		setup := strings.NewReplacer("${PPID}", pid, "${PARENT_START}", start).Replace(spec.Setup)
		cmd := exec.Command("/bin/sh", "-c", setup)
		cmd.Env = env
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "parity wrapper setup:", err)
			return 97
		}
	}
	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exitErr):
		return exitErr.ExitCode()
	default:
		fmt.Fprintln(os.Stderr, "parity wrapper:", err)
		return 97
	}
}

func procStart(pid int) string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return ""
	}
	text := string(raw)
	fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}

type parentSpec struct {
	Name  string   `json:"name"`
	Args  []string `json:"args,omitempty"`
	Setup string   `json:"setup,omitempty"`
}

type scenarioFile struct {
	Name           string            `json:"name"`
	Hook           string            `json:"hook"`
	Host           string            `json:"host"`
	Args           []string          `json:"args,omitempty"`
	Bun            []string          `json:"bun"`
	Stdin          string            `json:"stdin"`
	Env            map[string]string `json:"env,omitempty"`
	Files          []fileSpec        `json:"files,omitempty"`
	Dispatch       []exchange        `json:"dispatch,omitempty"`
	RequestHeaders []string          `json:"requestHeaders,omitempty"`
	Cwd            string            `json:"cwd,omitempty"`
	TimeoutMs      int               `json:"timeoutMs,omitempty"`
	SettleMs       int               `json:"settleMs,omitempty"`
	AwaitGone      []string          `json:"awaitGone,omitempty"`
	Ignore         []string          `json:"ignore,omitempty"`
	Normalize      []rule            `json:"normalize,omitempty"`
	MaxElapsedMs   int               `json:"maxElapsedMs,omitempty"`
	Timing         bool              `json:"timing,omitempty"`
	Parent         *parentSpec       `json:"parent,omitempty"`
	StderrCrash    bool              `json:"stderrCrash,omitempty"`
	StdoutClosed   bool              `json:"stdoutClosed,omitempty"`
	StdoutFull     bool              `json:"stdoutFull,omitempty"`
	Codex          *codexScenario    `json:"codex,omitempty"`
	Note           string            `json:"note,omitempty"`
	Recorded       *outcome          `json:"recorded,omitempty"`
}

type fileSpec struct {
	Path    string          `json:"path"`
	Text    *string         `json:"text,omitempty"`
	JSON    json.RawMessage `json:"json,omitempty"`
	Mode    string          `json:"mode,omitempty"`
	Dir     bool            `json:"dir,omitempty"`
	Symlink string          `json:"symlink,omitempty"`
	Mtime   string          `json:"mtime,omitempty"`
}

type exchange struct {
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Query    *string           `json:"query,omitempty"`
	Status   int               `json:"status"`
	Headers  map[string]string `json:"headers,omitempty"`
	Body     json.RawMessage   `json:"body,omitempty"`
	BodyText *string           `json:"bodyText,omitempty"`
	Body64   *string           `json:"bodyBase64,omitempty"`
	DelayMs  int               `json:"delayMs,omitempty"`
	Repeat   bool              `json:"repeat,omitempty"`
}

type rule struct {
	Pattern string `json:"pattern"`
	Replace string `json:"replace"`
}

type request struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Query   string            `json:"query,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Wire    map[string]string `json:"wire,omitempty"`
	Body    string            `json:"body,omitempty"`
	Matched bool              `json:"matched"`
}

type fileState struct {
	Text    *string `json:"text,omitempty"`
	Mode    string  `json:"mode"`
	Dir     bool    `json:"dir,omitempty"`
	Symlink string  `json:"symlink,omitempty"`
	Deleted bool    `json:"deleted,omitempty"`
}

type outcome struct {
	Stdout   string               `json:"stdout"`
	Stderr   string               `json:"stderr"`
	Exit     int                  `json:"exit"`
	Files    map[string]fileState `json:"files"`
	Requests []request            `json:"requests"`
	Elapsed  time.Duration        `json:"-"`
}

type fakeDispatch struct {
	t         testing.TB
	server    *httptest.Server
	mu        sync.Mutex
	exchanges []exchange
	used      []bool
	headers   []string
	requests  []request
}

func startDispatch(t testing.TB, exchanges []exchange, headers []string) *fakeDispatch {
	f := &fakeDispatch{t: t, exchanges: exchanges, used: make([]bool, len(exchanges)), headers: headers}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeDispatch) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rawPath, _, _ := strings.Cut(r.RequestURI, "?")
	seen := request{Method: r.Method, Path: rawPath, Query: r.URL.RawQuery, Body: string(body)}
	for _, name := range f.headers {
		if value := r.Header.Get(name); value != "" {
			if seen.Headers == nil {
				seen.Headers = map[string]string{}
			}
			seen.Headers[http.CanonicalHeaderKey(name)] = value
		}
	}
	named := map[string]bool{"Host": true, "Connection": true}
	for _, name := range f.headers {
		named[http.CanonicalHeaderKey(name)] = true
	}
	for name, values := range r.Header {
		if named[name] {
			continue
		}
		if seen.Wire == nil {
			seen.Wire = map[string]string{}
		}
		seen.Wire[name] = strings.Join(values, ", ")
	}
	f.mu.Lock()
	chosen := -1
	for i, candidate := range f.exchanges {
		if f.used[i] && !candidate.Repeat {
			continue
		}
		if candidate.Method != r.Method || candidate.Path != rawPath {
			continue
		}
		if candidate.Query != nil && *candidate.Query != r.URL.RawQuery {
			continue
		}
		chosen = i
		f.used[i] = true
		break
	}
	seen.Matched = chosen >= 0
	f.requests = append(f.requests, seen)
	f.mu.Unlock()
	if chosen < 0 {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"type":"about:blank","title":"Not Found","status":404,"detail":"the parity fake has no exchange for this request"}`))
		return
	}
	answer := f.exchanges[chosen]
	if answer.DelayMs > 0 {
		select {
		case <-time.After(time.Duration(answer.DelayMs) * time.Millisecond):
		case <-r.Context().Done():
			return
		}
	}
	for name, value := range answer.Headers {
		w.Header().Set(name, value)
	}
	var payload []byte
	switch {
	case answer.BodyText != nil:
		payload = []byte(*answer.BodyText)
	case answer.Body64 != nil:
		payload, _ = base64.StdEncoding.DecodeString(*answer.Body64)
	case len(answer.Body) > 0:
		payload = answer.Body
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
	}
	status := answer.Status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

func (f *fakeDispatch) seen() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.requests...)
}

type sandbox struct {
	root     string
	repo     string
	self     string
	dispatch *fakeDispatch
	marker   string
	anchor   time.Time
	ppid     string
	pstart   string
	dynamic  map[string]string
}

var dynamicPattern = regexp.MustCompile(`\$\{(TIME|MS):([+-]?)(\d+)(ms|s|m|h|d)\}`)

func (s *sandbox) expand(value string) string {
	value = dynamicPattern.ReplaceAllStringFunc(value, func(token string) string {
		parts := dynamicPattern.FindStringSubmatch(token)
		amount, _ := strconv.Atoi(parts[3])
		unit := map[string]time.Duration{"ms": time.Millisecond, "s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[parts[4]]
		offset := time.Duration(amount) * unit
		if parts[2] == "-" {
			offset = -offset
		}
		at := s.anchor.Add(offset)
		var text string
		if parts[1] == "TIME" {
			text = at.UTC().Format("2006-01-02T15:04:05.000Z")
		} else {
			text = strconv.FormatInt(at.UnixMilli(), 10)
		}
		if s.dynamic == nil {
			s.dynamic = map[string]string{}
		}
		s.dynamic[text] = token
		return text
	})
	return strings.NewReplacer(
		"${ROOT}", s.root,
		"${REPO}", s.repo,
		"${DISPATCH_URL}", s.dispatch.server.URL,
		"${DISPATCH_HOST}", strings.TrimPrefix(s.dispatch.server.URL, "http://"),
		"${PPID}", s.ppid,
		"${PARENT_START}", s.pstart,
		"${ACCOUNT_HOME}", accountHome(),
	).Replace(value)
}

func accountHome() string {
	account, err := user.Current()
	if err != nil {
		return "/nonexistent-account-home"
	}
	return account.HomeDir
}

func parseMode(raw string, fallback fs.FileMode) fs.FileMode {
	if raw == "" {
		return fallback
	}
	mode, err := strconv.ParseUint(raw, 8, 32)
	if err != nil {
		panic(err)
	}
	return fs.FileMode(mode)
}

func (s *sandbox) write(t testing.TB, files []fileSpec) {
	for _, file := range files {
		path := filepath.Join(s.root, filepath.FromSlash(s.expand(file.Path)))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		switch {
		case file.Dir:
			if err := os.MkdirAll(path, parseMode(file.Mode, 0o755)); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, parseMode(file.Mode, 0o755)); err != nil {
				t.Fatal(err)
			}
		case file.Symlink != "":
			if err := os.Symlink(s.expand(file.Symlink), path); err != nil {
				t.Fatal(err)
			}
		default:
			var content []byte
			if file.Text != nil {
				content = []byte(s.expand(*file.Text))
			} else if len(file.JSON) > 0 {
				content = []byte(s.expand(string(file.JSON)))
			}
			if err := os.WriteFile(path, content, parseMode(file.Mode, 0o644)); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, parseMode(file.Mode, 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		if file.Mtime != "" {
			at, err := time.Parse("2006-01-02T15:04:05.000Z", s.expand(file.Mtime))
			if err != nil {
				t.Fatalf("mtime of %s: %v", file.Path, err)
			}
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func snapshot(t testing.TB, root string) map[string]fileState {
	states := map[string]fileState{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if path == root {
			return nil
		}
		relative := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		state := fileState{Mode: fmt.Sprintf("%04o", info.Mode().Perm())}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			state.Symlink = target
			state.Mode = ""
		case info.IsDir():
			state.Dir = true
		case info.Mode().IsRegular():
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(content)
			state.Text = &text
		default:
			state.Mode = "special"
		}
		states[relative] = state
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return states
}

func changed(before, after map[string]fileState) map[string]fileState {
	out := map[string]fileState{}
	for path, state := range after {
		if old, ok := before[path]; ok && sameState(old, state) {
			continue
		}
		out[path] = state
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			out[path] = fileState{Deleted: true}
		}
	}
	return out
}

func sameState(a, b fileState) bool {
	if a.Mode != b.Mode || a.Dir != b.Dir || a.Symlink != b.Symlink || (a.Text == nil) != (b.Text == nil) {
		return false
	}
	return a.Text == nil || *a.Text == *b.Text
}

type normaliser struct{ pairs []rule }

func (n normaliser) text(value string) string {
	for _, pair := range n.pairs {
		if strings.HasPrefix(pair.Pattern, "re:") {
			value = regexp.MustCompile(strings.TrimPrefix(pair.Pattern, "re:")).ReplaceAllString(value, strings.ReplaceAll(pair.Replace, "${", "$${"))
			continue
		}
		if pair.Pattern != "" {
			value = strings.ReplaceAll(value, pair.Pattern, pair.Replace)
		}
	}
	return value
}

func (n normaliser) outcome(in outcome, ignore []string) outcome {
	out := outcome{Stdout: n.text(in.Stdout), Stderr: n.text(in.Stderr), Exit: in.Exit, Files: map[string]fileState{}}
	for path, state := range in.Files {
		if ignored(path, ignore) {
			continue
		}
		if state.Text != nil {
			text := n.text(*state.Text)
			state.Text = &text
		}
		state.Symlink = n.text(state.Symlink)
		out.Files[n.text(path)] = state
	}
	for _, seen := range in.Requests {
		seen.Path = n.text(seen.Path)
		seen.Query = n.text(seen.Query)
		seen.Body = n.text(seen.Body)
		if seen.Headers != nil {
			headers := map[string]string{}
			for name, value := range seen.Headers {
				headers[name] = n.text(value)
			}
			seen.Headers = headers
		}
		if seen.Wire != nil {
			wire := map[string]string{}
			for name, value := range seen.Wire {
				wire[name] = n.text(value)
			}
			seen.Wire = wire
		}
		out.Requests = append(out.Requests, seen)
	}
	sort.SliceStable(out.Requests, func(i, j int) bool {
		return mustJSON(out.Requests[i]) < mustJSON(out.Requests[j])
	})
	return out
}

var alwaysIgnored = []string{"tmp", "tmp/**", "home/.bun", "home/.bun/**", "home/.cache", "home/.cache/**"}

func ignored(path string, globs []string) bool {
	if filepath.Base(path) == LogFileName {
		return true
	}
	for _, glob := range append(append([]string(nil), alwaysIgnored...), globs...) {
		if matchGlob(glob, path) {
			return true
		}
	}
	return false
}

func matchGlob(glob, path string) bool {
	if strings.HasSuffix(glob, "/**") {
		prefix := strings.TrimSuffix(glob, "/**")
		return path == prefix || strings.HasPrefix(path, prefix+"/")
	}
	matched, _ := filepath.Match(glob, path)
	return matched
}

type runResult struct {
	stdout, stderr string
	exit           int
	elapsed        time.Duration
	pid            int
}

func (s *sandbox) run(t testing.TB, sc *scenarioFile, record bool) runResult {
	var argv []string
	if record {
		argv = append([]string{"bun", "--no-env-file", "--config=/dev/null"}, expandAll(s, sc.Bun)...)
	} else {
		argv = append([]string{s.self, childMarker, "hook", sc.Hook, "--host", sc.Host}, expandAll(s, sc.Args)...)
	}
	timeout := time.Duration(sc.TimeoutMs) * time.Millisecond
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	env := s.environment(sc, record)
	if sc.Parent != nil {
		link := filepath.Join(s.root, "tmp", "parent", sc.Parent.Name)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(s.self, link); err != nil {
			t.Fatal(err)
		}
		kept := strings.NewReplacer("${PPID}", "\x00PPID\x00", "${PARENT_START}", "\x00PARENT_START\x00").Replace(sc.Parent.Setup)
		setup := strings.NewReplacer("\x00PPID\x00", "${PPID}", "\x00PARENT_START\x00", "${PARENT_START}").Replace(s.expand(kept))
		spec, _ := json.Marshal(wrapperSpec{Setup: setup, Argv: argv, ParentOut: filepath.Join(s.root, "tmp", "parent.pid")})
		env = append(env, wrapperVariable+"="+string(spec))
		argv = append([]string{link}, expandAll(s, sc.Parent.Args)...)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = filepath.Join(s.root, filepath.FromSlash(orDefault(sc.Cwd, "work")))
	cmd.Env = env
	cmd.Stdin = strings.NewReader(s.expand(sc.Stdin))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	if file := s.codexStdout(t, sc); file != nil {
		defer file.Close()
		cmd.Stdout = file
	}
	if sc.StdoutClosed {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_ = reader.Close()
		defer writer.Close()
		cmd.Stdout = writer
	}
	if sc.StdoutFull {
		full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer full.Close()
		cmd.Stdout = full
	}
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	began := time.Now()
	err := cmd.Run()
	elapsed := time.Since(began)
	exit := 0
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		exit = exitErr.ExitCode()
	case ctx.Err() != nil:
		t.Fatalf("%s: the hook ran past %s", sc.Name, timeout)
	default:
		t.Fatalf("%s: start %v: %v", sc.Name, argv, err)
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	return runResult{stdout: stdout.String(), stderr: stderr.String(), exit: exit, elapsed: elapsed, pid: pid}
}

func expandAll(s *sandbox, values []string) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = s.expand(value)
	}
	return out
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (s *sandbox) environment(sc *scenarioFile, record bool) []string {
	env := map[string]string{
		"HOME":                 filepath.Join(s.root, "home"),
		"TMPDIR":               filepath.Join(s.root, "tmp"),
		"PATH":                 filepath.Join(s.root, "bin") + ":" + os.Getenv("PATH"),
		"HOOK_PARITY_SCENARIO": s.marker,
	}
	if record {
		env["BUN_RUNTIME_TRANSPILER_CACHE_PATH"] = "0"
	}
	for name, value := range sc.Env {
		if value == "${UNSET}" {
			delete(env, name)
			continue
		}
		env[name] = s.expand(value)
	}
	out := make([]string, 0, len(env))
	for name, value := range env {
		out = append(out, name+"="+value)
	}
	sort.Strings(out)
	return out
}

func (s *sandbox) settle(t testing.TB, sc *scenarioFile) {
	deadline := time.Now().Add(10 * time.Second)
	for _, path := range sc.AwaitGone {
		full := filepath.Join(s.root, filepath.FromSlash(path))
		for {
			if _, err := os.Lstat(full); errors.Is(err, fs.ErrNotExist) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %s still there after 10 s", sc.Name, path)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if sc.SettleMs > 0 {
		time.Sleep(time.Duration(sc.SettleMs) * time.Millisecond)
	}
}

func (s *sandbox) reap() {
	entries, _ := os.ReadDir("/proc")
	needle := []byte("HOOK_PARITY_SCENARIO=" + s.marker + "\x00")
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		environ, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err == nil && bytes.Contains(environ, needle) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func (s *sandbox) normaliser(sc *scenarioFile, pid int) normaliser {
	pairs := []rule{
		{Pattern: s.root, Replace: "${ROOT}"},
		{Pattern: s.repo, Replace: "${REPO}"},
		{Pattern: s.self, Replace: "${SELF}"},
		{Pattern: s.dispatch.server.URL, Replace: "${DISPATCH_URL}"},
		{Pattern: strings.TrimPrefix(s.dispatch.server.URL, "http://"), Replace: "${DISPATCH_HOST}"},
	}
	for _, custom := range sc.Normalize {
		pairs = append(pairs, rule{Pattern: s.expand(custom.Pattern), Replace: custom.Replace})
	}
	values := make([]string, 0, len(s.dynamic))
	for value := range s.dynamic {
		values = append(values, value)
	}
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, value := range values {
		pairs = append(pairs, rule{Pattern: value, Replace: s.dynamic[value]})
	}
	ppid, pstart := s.ppid, s.pstart
	if sc.Parent != nil {
		if raw, err := os.ReadFile(filepath.Join(s.root, "tmp", "parent.pid")); err == nil {
			ppid, pstart, _ = strings.Cut(string(raw), " ")
		}
	}
	if pstart != "" {
		pairs = append(pairs, rule{Pattern: "re:\\b" + pstart + "\\b", Replace: "${PARENT_START}"})
	}
	pairs = append(pairs,
		rule{Pattern: "re:\\b" + ppid + "\\b", Replace: "${PPID}"},
		rule{Pattern: fmt.Sprintf("re:\\b%d\\b", pid), Replace: "${PID}"},
		rule{Pattern: accountHome(), Replace: "${ACCOUNT_HOME}"},
	)
	return normaliser{pairs: pairs}
}

func loadScenarios(t *testing.T) []string {
	paths, err := filepath.Glob(filepath.Join("testdata", "parity", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	return paths
}

func readScenario(t testing.TB, path string) *scenarioFile {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var sc scenarioFile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&sc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if sc.Name == "" {
		sc.Name = strings.TrimSuffix(filepath.Base(path), ".json")
	}
	return &sc
}

func runScenario(t *testing.T, sc *scenarioFile, record bool) outcome {
	return runScenarioWith(t, sc, record, nil)
}

func runScenarioWith(t *testing.T, sc *scenarioFile, record bool, onRoot func(root string)) outcome {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"home", "tmp", "work", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	box := &sandbox{
		root:     root,
		self:     self,
		dispatch: startDispatch(t, sc.Dispatch, append([]string{"Authorization"}, sc.RequestHeaders...)),
		marker:   fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()),
		anchor:   time.Now(),
		ppid:     strconv.Itoa(os.Getpid()),
		pstart:   procStart(os.Getpid()),
	}
	if record {
		box.repo = testcheckout.RepositoryRoot(t)
	} else {
		box.repo = "/nonexistent-repository-root"
	}
	t.Cleanup(box.reap)
	if onRoot != nil {
		onRoot(root)
	}
	box.write(t, sc.Files)
	before := snapshot(t, root)
	result := box.run(t, sc, record)
	box.settle(t, sc)
	box.codexAfterRun(t, sc)
	after := snapshot(t, root)
	if !record && sc.MaxElapsedMs > 0 && result.elapsed > time.Duration(sc.MaxElapsedMs)*time.Millisecond {
		t.Errorf("%s: the hook took %s, past its bound of %d ms", sc.Name, result.elapsed, sc.MaxElapsedMs)
	}
	stderr := result.stderr
	if sc.StderrCrash {
		stderr = crashLine(stderr)
	}
	got := outcome{Stdout: result.stdout, Stderr: stderr, Exit: result.exit, Files: changed(before, after), Requests: box.dispatch.seen(), Elapsed: result.elapsed}
	normalised := box.normaliser(sc, result.pid).outcome(got, sc.Ignore)
	normalised.Elapsed = result.elapsed
	return normalised
}

var crashHeader = regexp.MustCompile(`^(?:[A-Z][A-Za-z]*Error|error|E[A-Z]+): `)

func crashLine(stderr string) string {
	lines := strings.Split(stderr, "\n")
	start := -1
	for i, line := range lines {
		if crashHeader.MatchString(line) {
			start = i
		}
	}
	if start < 0 {
		return stderr
	}
	var block []string
	for _, line := range lines[start:] {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "at ") {
			break
		}
		block = append(block, line)
	}
	return strings.Join(block, "\n") + "\n"
}

func TestHookParity(t *testing.T) {
	record := os.Getenv("HOOK_PARITY_RECORD") == "1"
	only := os.Getenv("HOOK_PARITY_ONLY")
	paths := loadScenarios(t)
	if len(paths) == 0 {
		t.Fatal("no parity scenarios under testdata/parity")
	}
	if only != "" {
		steps, _ := filepath.Glob(filepath.Join("testdata", "parity", "answers", "steps", "*.json"))
		matched := false
		for _, path := range append(append([]string{}, paths...), steps...) {
			matched = matched || regexp.MustCompile(only).MatchString(path)
		}
		if !matched {
			t.Fatalf("HOOK_PARITY_ONLY=%q matches no scenario or step file", only)
		}
	}
	for _, path := range paths {
		sc := readScenario(t, path)
		if only != "" && !regexp.MustCompile(only).MatchString(path) {
			continue
		}
		t.Run(strings.TrimSuffix(strings.TrimPrefix(path, filepath.Join("testdata", "parity")+string(filepath.Separator)), ".json"), func(t *testing.T) {
			if record {
				if _, err := exec.LookPath("bun"); err != nil {
					t.Skip("recording needs bun on PATH")
				}
				got := runScenario(t, sc, true)
				sc.Recorded = &got
				writeScenario(t, path, sc)
				return
			}
			if sc.Recorded == nil {
				t.Fatalf("%s holds no recording: run HOOK_PARITY_RECORD=1 go test -run TestHookParity", path)
			}
			if _, ok := duties[sc.Hook]; !ok {
				t.Fatalf("%s names hook %q, which agent-host does not have", path, sc.Hook)
			}
			got := runScenario(t, sc, false)
			compareOutcome(t, *sc.Recorded, got)
		})
	}
}

func writeScenario(t testing.TB, path string, sc *scenarioFile) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(sc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buffer.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func compareOutcome(t *testing.T, want, got outcome) {
	t.Helper()
	if want.Exit != got.Exit {
		t.Errorf("exit code: recorded %d, Go %d", want.Exit, got.Exit)
	}
	if want.Stdout != got.Stdout {
		t.Errorf("stdout differs:\nrecorded: %q\nGo:       %q", want.Stdout, got.Stdout)
	}
	if want.Stderr != got.Stderr {
		t.Errorf("stderr differs:\nrecorded: %q\nGo:       %q", want.Stderr, got.Stderr)
	}
	paths := map[string]bool{}
	for path := range want.Files {
		paths[path] = true
	}
	for path := range got.Files {
		paths[path] = true
	}
	sorted := make([]string, 0, len(paths))
	for path := range paths {
		sorted = append(sorted, path)
	}
	sort.Strings(sorted)
	for _, path := range sorted {
		w, inWant := want.Files[path]
		g, inGot := got.Files[path]
		switch {
		case !inWant:
			t.Errorf("file %s: the Go hook changed it and the Bun hook did not: %s", path, describe(g))
		case !inGot:
			t.Errorf("file %s: the Bun hook changed it and the Go hook did not: %s", path, describe(w))
		case !sameState(w, g) || w.Deleted != g.Deleted:
			t.Errorf("file %s differs:\nrecorded: %s\nGo:       %s", path, describe(w), describe(g))
		}
	}
	if !sameRequests(want.Requests, got.Requests) {
		t.Errorf("Dispatch requests differ:\nrecorded: %s\nGo:       %s", mustJSON(want.Requests), mustJSON(got.Requests))
	}
}

func sameRequests(want, got []request) bool {
	kept := append([]request(nil), got...)
	for i := range kept {
		if i < len(want) && want[i].Wire == nil {
			kept[i].Wire = nil
		}
	}
	return mustJSON(want) == mustJSON(kept)
}

func describe(state fileState) string {
	return mustJSON(state)
}

func mustJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(raw)
}
