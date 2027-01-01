// Package clitest checks a command-line program against the CLI contract, from a Go test.
//
// Conformance runs the help, refusals and completion of an ordinary command tree.
// SensitiveConformance checks that a program in sensitive mode prints no word that its caller
// gave. ServerConformance checks a program that takes no commands, such as a serverentry server.
// ReadBoundaryConformance traces a program on Linux and checks that it reads nothing until its
// arguments are parsed. Scripts runs testscript scenarios against fake HTTP servers. An input
// or a host that cannot prove conformance fails the test with UNKNOWN; it never passes.
package clitest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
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

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type Case struct {
	Commands [][]string
	Hidden   [][]string
	Env      []string
	Server   *Recorder
}

const runTimeout = time.Minute

const (
	positional   = "clitest-positional"
	unknownFlag  = "--clitest-unknown-flag"
	unknownShell = "clitest-unknown-shell"
	unknownTopic = "clitest-unknown-topic"
)

var syntaxCheck = map[string]string{"bash": "-n", "zsh": "-n", "fish": "--no-execute"}

func Conformance(t *testing.T, bin string, c Case) {
	t.Helper()
	if err := c.validate(); err != nil {
		t.Fatalf("clitest: %v", err)
	}
	h := newHarness(t, bin, c)
	t.Run("help", h.help)
	t.Run("flag-after-positional", h.flagAfterPositional)
	t.Run("unknown-flag", h.unknownFlag)
	t.Run("usage-error", h.builtinUsageErrors)
	t.Run("typo", h.typo)
	t.Run("completion", h.completion)
	t.Run("complete", h.complete)
}

func newHarness(t *testing.T, bin string, c Case) *harness {
	t.Helper()
	path, err := exec.LookPath(bin)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		t.Fatalf("clitest: %v", err)
	}
	h := newRunner(t, path, filepath.Base(bin), c.Env, []contactRecorder{c.Server})
	h.commands, h.hidden = c.Commands, c.Hidden
	return h
}

func newRunner(t *testing.T, path, name string, env []string, servers []contactRecorder) *harness {
	t.Helper()
	home := t.TempDir()
	return &harness{
		waits:   testwait.Context(t),
		bin:     path,
		name:    name,
		dir:     home,
		env:     append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + t.TempDir()}, env...),
		outputs: t.TempDir(),
		servers: servers,
	}
}

func (c Case) validate() error {
	if len(c.Commands) == 0 {
		return errors.New("Case.Commands lists no command, so there is nothing to check: UNKNOWN")
	}
	if err := c.validateServer(); err != nil {
		return err
	}
	return c.validateCommands()
}

func (c Case) validateServer() error {
	if c.Server == nil {
		return errors.New("Case.Server is nil, so no request a typo makes can be counted: UNKNOWN")
	}
	if addr := c.Server.address(); !slices.ContainsFunc(c.Env, func(entry string) bool {
		_, value, _ := strings.Cut(entry, "=")
		return strings.Contains(value, addr)
	}) {
		return fmt.Errorf("Case.Env holds no value that names Case.Server's address %s, so no contact a run makes can be counted: UNKNOWN", addr)
	}
	return nil
}

func (c Case) validateCommands() error {
	visible := map[string]bool{}
	listed := map[string]bool{}
	for _, list := range [][][]string{c.Commands, c.Hidden} {
		for _, command := range list {
			if len(command) == 0 {
				return errors.New("Case lists a command with no words")
			}
			for _, word := range command {
				if word == "" || strings.HasPrefix(word, "-") || strings.ContainsAny(word, " \t\n") {
					return fmt.Errorf("Case lists %q, whose word %q is no command's name", words(command), word)
				}
			}
			if listed[words(command)] {
				return fmt.Errorf("%q is listed twice", words(command))
			}
			listed[words(command)] = true
		}
	}
	for _, command := range c.Commands {
		visible[words(command)] = true
	}
	for _, command := range c.Commands {
		if group := command[:len(command)-1]; len(group) > 0 && !visible[words(group)] {
			return fmt.Errorf("Case.Commands lists %q but not %q, the group it is in", words(command), words(group))
		}
	}
	for _, command := range c.Hidden {
		if group := command[:len(command)-1]; len(group) > 0 && !listed[words(group)] {
			return fmt.Errorf("Case.Hidden lists %q, but neither list holds %q, the group it is in", words(command), words(group))
		}
	}
	return nil
}

type harness struct {
	waits    context.Context
	bin      string
	name     string
	dir      string
	env      []string
	outputs  string
	servers  []contactRecorder
	commands [][]string
	hidden   [][]string
}

type contactRecorder interface {
	marks() (requests, connections int)
	contactsSince(ctx context.Context, requests, connections int) ([]string, int, error)
}

func (h *harness) help(t *testing.T) {
	var root result
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}} {
		root = h.run(args...)
		if root.wantExit(t, 0) && strings.TrimSpace(root.stdout+root.stderr) == "" {
			t.Errorf("%s: printed nothing", root.argv)
		}
	}
	for _, command := range h.commands {
		for _, args := range [][]string{with(command, "-h"), with(command, "--help"), slices.Concat([]string{"help"}, command)} {
			h.run(args...).wantHelpOf(t, command, root)
		}
	}
	for _, command := range h.hidden {
		h.run(slices.Concat([]string{"help"}, command)...).wantHelpOf(t, command, root)
	}
}

func (h *harness) flagAfterPositional(t *testing.T) {
	for _, command := range h.commands {
		want := h.run(with(command, "--help")...)
		if !want.wantExit(t, 0) {
			continue
		}
		got := h.run(with(command, positional, "--help")...)
		if got.wantExit(t, 0) && (got.stdout != want.stdout || got.stderr != want.stderr) {
			t.Errorf("%s: printed other than %s does, so the --help after %q was not read as a flag%s",
				got.argv, want.argv, positional, got.output())
		}
	}
}

func (h *harness) unknownFlag(t *testing.T) {
	for _, command := range slices.Concat([][]string{nil}, h.commands) {
		h.wantUsageError(t, unknownFlag, with(command, unknownFlag)...)
	}
}

func (h *harness) builtinUsageErrors(t *testing.T) {
	h.wantUsageError(t, unknownShell, "completion", unknownShell)
	h.wantUsageError(t, unknownTopic, "help", unknownTopic)
}

func (h *harness) typo(t *testing.T) {
	for _, command := range h.commands {
		h.typoOf(t, command, true)
	}
	for _, command := range h.hidden {
		h.typoOf(t, command, false)
	}
}

func (h *harness) typoOf(t *testing.T, command []string, suggested bool) {
	t.Helper()
	group, word := command[:len(command)-1], command[len(command)-1]
	typed, ok := misspell(word, h.siblings(group))
	if !ok {
		t.Errorf("clitest: %q has no ASCII letter that can become x, q or z without naming another command of its group", words(command))
		return
	}
	r := h.wantUsageError(t, typed, with(group, typed)...)
	if suggested && !r.hasLine(word, words(command)) {
		t.Errorf("%s: no line of its output is %q alone, as cobra's suggestion of it is%s", r.argv, word, r.output())
	}
}

func (h *harness) completion(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		t.Run(shell, func(t *testing.T) {
			r := h.run("completion", shell)
			r.wantExit(t, 0)
			if r.stdout == "" {
				t.Errorf("%s: printed nothing on standard output%s", r.argv, r.output())
				return
			}
			h.readScript(t, shell, r)
		})
	}
}

func (h *harness) readScript(t *testing.T, shell string, r result) {
	t.Helper()
	flag, ok := syntaxCheck[shell]
	if !ok {
		return
	}
	reader, err := exec.LookPath(shell)
	if err != nil {
		if shell == "bash" {
			t.Errorf("bash is not on PATH, so the output of %s cannot be read with bash -n", r.argv)
		} else {
			t.Logf("%s is not on PATH, so the output of %s is not read with %s %s", shell, r.argv, shell, flag)
		}
		return
	}
	script := filepath.Join(t.TempDir(), "completion."+shell)
	if err := os.WriteFile(script, []byte(r.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := h.newStreamFile()
	defer out.drop()
	if err != nil {
		t.Fatalf("no file for the output of %s %s could be made: %v", shell, flag, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	cmd := h.command(ctx, reader, flag, script)
	inOwnGroup(cmd)
	cmd.Stdout, cmd.Stderr = out.file, out.file
	err = cmd.Run()
	exited := ctx.Err() == nil
	groupEnded := cmd.Process == nil || waitGroup(ctx, cmd)
	said, readErr := out.read()
	if readErr != nil {
		t.Fatalf("the output of %s %s could not be read: %v", shell, flag, readErr)
	}
	if exited && !groupEnded {
		t.Errorf("%s %s exited on the output of %s, but a process it started was still running %s after it began\n%s", shell, flag, r.argv, runTimeout, said)
	}
	if err != nil {
		t.Errorf("%s %s refuses the output of %s: %v\n%s", shell, flag, r.argv, err, said)
	}
}

func (h *harness) complete(t *testing.T) {
	groups := [][]string{nil}
	for _, command := range h.commands {
		if len(children(h.commands, command))+len(children(h.hidden, command)) > 0 {
			groups = append(groups, command)
		}
	}
	for _, group := range groups {
		r := h.run(slices.Concat([]string{"__complete"}, group, []string{""})...)
		if !r.wantExit(t, 0) {
			continue
		}
		listed := completions(r.stdout)
		for _, name := range children(h.commands, group) {
			if !listed[name] {
				t.Errorf("%s: does not list %q%s", r.argv, name, r.output())
			}
		}
		for _, name := range children(h.hidden, group) {
			if listed[name] {
				t.Errorf("%s: lists the hidden command %q%s", r.argv, name, r.output())
			}
		}
	}
	for _, command := range h.commands {
		group, word := command[:len(command)-1], command[len(command)-1]
		r := h.run(slices.Concat([]string{"__complete"}, group, []string{word[:min(3, len(word))]})...)
		if r.wantExit(t, 0) && !completions(r.stdout)[word] {
			t.Errorf("%s: does not list %q%s", r.argv, word, r.output())
		}
	}
}

func children(list [][]string, group []string) []string {
	var names []string
	for _, command := range list {
		if len(command) == len(group)+1 && slices.Equal(command[:len(group)], group) {
			names = append(names, command[len(group)])
		}
	}
	return names
}

func (h *harness) siblings(group []string) map[string]bool {
	names := map[string]bool{}
	if len(group) == 0 {
		for _, name := range []string{"help", "completion", "__complete", "__completeNoDesc"} {
			names[name] = true
		}
	}
	for _, list := range [][][]string{h.commands, h.hidden} {
		for _, name := range children(list, group) {
			names[name] = true
		}
	}
	return names
}

func (h *harness) wantUsageError(t *testing.T, word string, args ...string) result {
	t.Helper()
	r := h.run(args...)
	if r.wantExit(t, 2) {
		if r.crashed() {
			t.Errorf("%s: the Go runtime ended it, with a panic or a fatal error, which exits 2 as a usage error does%s", r.argv, r.output())
		}
		if !strings.Contains(r.stdout+r.stderr, word) {
			t.Errorf("%s: its output does not name %q, the word it refuses%s", r.argv, word, r.output())
		}
	}
	switch {
	case len(r.requests) > 0:
		t.Errorf("%s: made %d request(s), want none: %s%s", r.argv, len(r.requests), strings.Join(r.requests, ", "), r.output())
	case r.connections > 0:
		t.Errorf("%s: opened %d connection(s) to the recorder, want none%s", r.argv, r.connections, r.output())
	}
	return r
}

type result struct {
	argv           string
	code           int
	stdout, stderr string
	failed         string
	requests       []string
	connections    int
}

var crashLine = regexp.MustCompile(`(?m)^(panic|fatal error): `)

func (r result) crashed() bool { return crashLine.MatchString(r.stdout + "\n" + r.stderr) }

func (h *harness) run(args ...string) result {
	r := result{argv: h.display(args)}
	stdout, errStdout := h.newStreamFile()
	defer stdout.drop()
	stderr, errStderr := h.newStreamFile()
	defer stderr.drop()
	if err := errors.Join(errStdout, errStderr); err != nil {
		r.failed = fmt.Sprintf("no file for its output could be made: %v: UNKNOWN", err)
		return r
	}
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	marks := h.marks()
	cmd := h.command(ctx, h.bin, args...)
	inOwnGroup(cmd)
	cmd.Stdout, cmd.Stderr = stdout.file, stderr.file
	err := cmd.Run()
	exited := ctx.Err() == nil
	groupEnded := cmd.Process == nil || waitGroup(ctx, cmd)
	r.stdout, errStdout = stdout.read()
	r.stderr, errStderr = stderr.read()
	readErr := errors.Join(errStdout, errStderr)
	var exit *exec.ExitError
	switch {
	case !exited:
		r.failed = fmt.Sprintf("did not exit within %s", runTimeout)
	case !groupEnded:
		r.failed = fmt.Sprintf("exited, but a process it started was still running %s after the run began", runTimeout)
	case readErr != nil:
		r.failed = fmt.Sprintf("its output could not be read: %v: UNKNOWN", readErr)
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		r.code = exit.ExitCode()
	default:
		r.failed = err.Error()
	}
	r.requests, r.connections, err = h.contactsSince(marks)
	if err != nil && r.failed == "" {
		r.failed = fmt.Sprintf("the recorder's count after the run could not be read: %v: UNKNOWN", err)
	}
	return r
}

func (h *harness) marks() [][2]int {
	marks := make([][2]int, len(h.servers))
	for i, server := range h.servers {
		marks[i][0], marks[i][1] = server.marks()
	}
	return marks
}

func (h *harness) contactsSince(marks [][2]int) ([]string, int, error) {
	var requests []string
	var connections int
	for i, server := range h.servers {
		got, count, err := server.contactsSince(h.waits, marks[i][0], marks[i][1])
		if err != nil {
			return nil, 0, err
		}
		requests, connections = append(requests, got...), connections+count
	}
	return requests, connections, nil
}

func (h *harness) command(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env, cmd.Dir, cmd.WaitDelay = h.env, h.dir, time.Second
	return cmd
}

type streamFile struct {
	file *os.File
}

func (h *harness) newStreamFile() (streamFile, error) {
	file, err := os.CreateTemp(h.outputs, "clitest-output-")
	return streamFile{file: file}, err
}

func (s streamFile) read() (string, error) {
	out, err := os.ReadFile(s.file.Name())
	return string(out), err
}

func (s streamFile) drop() {
	if s.file != nil {
		_ = s.file.Close()
		_ = os.Remove(s.file.Name())
	}
}

func (h *harness) display(args []string) string {
	quoted := []string{h.name}
	for _, arg := range args {
		switch {
		case arg == "":
			arg = "''"
		case strings.ContainsAny(arg, " \t\n'\"\\$`"):
			arg = strconv.Quote(arg)
		}
		quoted = append(quoted, arg)
	}
	return strings.Join(quoted, " ")
}

func (r result) wantExit(t *testing.T, code int) bool {
	t.Helper()
	switch {
	case r.failed != "":
		t.Errorf("%s: %s%s", r.argv, r.failed, r.output())
	case r.code != code:
		t.Errorf("%s: exit %d, want %d%s", r.argv, r.code, code, r.output())
	default:
		return true
	}
	return false
}

func (r result) wantHelpOf(t *testing.T, command []string, root result) {
	t.Helper()
	if !r.wantExit(t, 0) {
		return
	}
	rootPrinted := root.failed == "" && root.code == 0 && strings.TrimSpace(root.stdout+root.stderr) != ""
	switch {
	case rootPrinted && r.stdout == root.stdout && r.stderr == root.stderr:
		t.Errorf("%s: printed what %s prints, the root's help%s", r.argv, root.argv, r.output())
	case !strings.Contains(r.stdout+r.stderr, words(command)):
		t.Errorf("%s: its output does not name %q%s", r.argv, words(command), r.output())
	}
}

func (r result) hasLine(names ...string) bool {
	for line := range strings.Lines(r.stdout + "\n" + r.stderr) {
		if slices.Contains(names, strings.TrimSpace(line)) {
			return true
		}
	}
	return false
}

func (r result) output() string {
	return fmt.Sprintf("\n  stdout: %q\n  stderr: %q", cut(r.stdout), cut(r.stderr))
}

const outputLimit = 2048

func cut(s string) string {
	if len(s) <= outputLimit {
		return s
	}
	return s[:outputLimit] + "…"
}

func completions(stdout string) map[string]bool {
	names := map[string]bool{}
	for line := range strings.Lines(stdout) {
		line = strings.TrimRight(line, "\r\n")
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		name, _, _ := strings.Cut(line, "\t")
		names[name] = true
	}
	return names
}

func misspell(word string, taken map[string]bool) (string, bool) {
	for i := len(word) - 1; i >= 0; i-- {
		c := word[i] | 0x20
		if c < 'a' || c > 'z' {
			continue
		}
		for _, letter := range "xqz" {
			typed := word[:i] + string(letter) + word[i+1:]
			if byte(letter) != c && !taken[typed] {
				return typed, true
			}
		}
	}
	return "", false
}

func words(command []string) string { return strings.Join(command, " ") }

func with(command []string, more ...string) []string {
	return slices.Concat(command, more)
}

type Recorder struct {
	server      *httptest.Server
	mu          sync.Mutex
	requests    []string
	connections []string
	taken       chan struct{}
}

func NewRecorder(t testing.TB) *Recorder {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("clitest: listen for the recorder: %v", err)
	}
	r := &Recorder{taken: make(chan struct{})}
	r.server = httptest.NewUnstartedServer(http.HandlerFunc(r.record))
	_ = r.server.Listener.Close()
	r.server.Listener = listener
	r.server.Config.ConnState = r.connState
	r.server.Start()
	t.Cleanup(r.server.Close)
	return r
}

func (r *Recorder) record(w http.ResponseWriter, req *http.Request) {
	request := req.Method + " " + req.URL.RequestURI()
	r.mu.Lock()
	r.requests = append(r.requests, request)
	r.mu.Unlock()
	http.Error(w, "clitest: the recorder serves nothing", http.StatusNotFound)
}

func (r *Recorder) connState(c net.Conn, state http.ConnState) {
	if state != http.StateNew {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connections = append(r.connections, c.RemoteAddr().String())
	close(r.taken)
	r.taken = make(chan struct{})
}

func (r *Recorder) marks() (requests, connections int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests), len(r.connections)
}

func (r *Recorder) contactsSince(ctx context.Context, requests, connections int) ([]string, int, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", r.address())
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = conn.Close() }()
	own := conn.LocalAddr().String()
	r.mu.Lock()
	defer r.mu.Unlock()
	for {
		if i := slices.Index(r.connections[connections:], own); i >= 0 {
			r.connections = slices.Delete(r.connections, connections+i, connections+i+1)
			return slices.Clone(r.requests[requests:]), len(r.connections) - connections, nil
		}
		taken := r.taken
		r.mu.Unlock()
		select {
		case <-taken:
			r.mu.Lock()
		case <-ctx.Done():
			r.mu.Lock()
			return nil, 0, ctx.Err()
		}
	}
}

func (r *Recorder) address() string { return r.server.Listener.Addr().String() }

func (r *Recorder) URL() string { return r.server.URL }

func (r *Recorder) Requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}
