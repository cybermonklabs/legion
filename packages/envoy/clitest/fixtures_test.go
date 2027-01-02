//go:build testhooks && linux

package clitest_test

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rogpeppe/go-internal/testscript"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	childEnv    = "CLITEST_CHILD_CASE"
	childGuard  = 15 * time.Minute
	token       = `t0k"n with space`
	fixtureDir  = "./clitest/testdata/"
	environment = "CLITEST_ENVIRONMENT"
	fakeStrace  = `#!/bin/sh
out=
while [ $# -gt 0 ]; do
  case $1 in
    -V) echo "strace -- version 0, the clitest fake that traces nothing"; exit 0 ;;
    -o) out=$2; shift 2 ;;
    --) shift; break ;;
    *) shift ;;
  esac
done
: > "$out"
exec "$@"
`
)

var scratch string

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "" {
		testwait.SkipChildTests("TestChildConformance")
	}
	dir, err := os.MkdirTemp("", "clitest-fixtures-")
	if err == nil {
		err = straceOnPath(dir)
	}
	if err == nil {
		err = keepArtifacts()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "clitest fixtures: %v\n", err)
		os.Exit(1)
	}
	scratch = dir
	code := testwait.Run(m)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func straceOnPath(dir string) error {
	given := os.Getenv("LEGION_STRACE")
	if given == "" {
		return nil
	}
	bin := filepath.Join(dir, "strace-bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		return err
	}
	if err := os.Symlink(given, filepath.Join(bin, "strace")); err != nil {
		return err
	}
	return os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func keepArtifacts() error {
	if !flag.Parsed() {
		flag.Parse()
	}
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" || flag.Lookup("test.outputdir").Value.String() != "" {
		return nil
	}
	return errors.Join(flag.Set("test.artifacts", "true"), flag.Set("test.outputdir", outputs))
}

type fixtures struct {
	module, goCommand, exe string
	ctx                    context.Context
	catalogues             sync.Map
	fakeOnce               sync.Once
	fakeErr                error
}

func newFixtures(t *testing.T) *fixtures {
	t.Helper()
	goCommand, err := exec.LookPath("go")
	if err == nil {
		goCommand, err = filepath.Abs(goCommand)
	}
	if err != nil {
		t.Fatalf("go is not on PATH (%v), so no fixture can be built: UNKNOWN", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("the test binary's path is not known (%v), so no child test can run: UNKNOWN", err)
	}
	return &fixtures{module: filepath.Dir(testcheckout.Dir(t)), goCommand: goCommand, exe: exe, ctx: testwait.Context(t)}
}

type spec struct {
	pkg, x, mode, declared string
	untagged               bool
}

var linkModes = map[string]struct {
	link string
	cgo  bool
}{"static": {"internal", false}, "dynamic": {"external", true}}

func (f *fixtures) declare(s spec, mode string) clitest.Build {
	m := linkModes[mode]
	ldflags := "-ldflags=-linkmode=" + m.link
	if s.x != "" {
		ldflags = "-ldflags=-X " + s.x + " -linkmode=" + m.link
	}
	var tags []string
	if !s.untagged {
		tags = []string{"testhooks"}
	}
	return clitest.Build{
		ModuleDir:           f.module,
		Package:             fixtureDir + s.pkg,
		GoCommand:           f.goCommand,
		Tags:                tags,
		Flags:               []string{"-buildvcs=false", ldflags},
		LinkDecidingImports: []string{"net"},
		LinkMode:            m.link,
		CGOEnabled:          m.cgo,
	}
}

func (f *fixtures) build(s spec) (clitest.Build, error) {
	if s.mode == "" {
		s.mode = "static"
	}
	if s.declared == "" {
		s.declared = s.mode
	}
	for _, mode := range []string{s.mode, s.declared} {
		if _, ok := linkModes[mode]; !ok {
			return clitest.Build{}, fmt.Errorf("the link mode %q is neither static nor dynamic", mode)
		}
	}
	name := strings.ReplaceAll(s.pkg, "/", "-")
	if _, value, ok := strings.Cut(s.x, "="); ok {
		name += "-" + strings.ReplaceAll(value, ":", "-")
	}
	path, err := f.compile(f.declare(s, s.mode), name)
	if err != nil {
		return clitest.Build{}, err
	}
	declared := f.declare(s, s.declared)
	declared.Binary = path
	return declared, nil
}

func (f *fixtures) mustBuild(t *testing.T, s spec) clitest.Build {
	t.Helper()
	b, err := f.build(s)
	if err != nil {
		t.Fatalf("%v: UNKNOWN", err)
	}
	return b
}

type compiled struct {
	once sync.Once
	path string
	err  error
}

var compiles sync.Map

func (f *fixtures) compile(b clitest.Build, name string) (string, error) {
	key, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(key)
	dir := filepath.Join(scratch, hex.EncodeToString(sum[:6]))
	entry, _ := compiles.LoadOrStore(dir, &compiled{})
	c := entry.(*compiled)
	c.once.Do(func() {
		c.path = filepath.Join(dir, name)
		if c.err = os.MkdirAll(dir, 0o755); c.err != nil {
			return
		}
		args := []string{"build", "-o", c.path}
		if len(b.Tags) > 0 {
			args = append(args, "-tags="+strings.Join(b.Tags, ","))
		}
		args = append(append(args, b.Flags...), b.Package)
		cgo := "0"
		if b.CGOEnabled {
			cgo = "1"
		}
		cmd := exec.CommandContext(f.ctx, b.GoCommand, args...)
		cmd.Dir, cmd.Env = b.ModuleDir, append(os.Environ(), "CGO_ENABLED="+cgo)
		if out, err := cmd.CombinedOutput(); err != nil {
			c.err = fmt.Errorf("%s %s, with CGO_ENABLED=%s, in %s: %v\n%s", b.GoCommand, strings.Join(args, " "), cgo, b.ModuleDir, err, out)
		}
	})
	return c.path, c.err
}

type catalogue struct {
	visible, hidden [][]string
	takes           map[string]int
}

type modeCatalogue struct {
	once sync.Once
	c    catalogue
	err  error
}

func (f *fixtures) commandCatalogue(mode string) (catalogue, error) {
	entry, _ := f.catalogues.LoadOrStore(mode, &modeCatalogue{})
	m := entry.(*modeCatalogue)
	m.once.Do(func() {
		b, err := f.build(spec{pkg: "cmd/good", mode: mode})
		if err != nil {
			m.err = err
			return
		}
		m.c, m.err = readCatalogue(f.ctx, b.Binary)
	})
	return m.c, m.err
}

func readCatalogue(ctx context.Context, bin string) (catalogue, error) {
	out, err := exec.CommandContext(ctx, bin, "paths").Output()
	if err != nil {
		return catalogue{}, fmt.Errorf("%s paths: %v, so the fixture's command tree is not known: UNKNOWN", bin, err)
	}
	c := catalogue{takes: map[string]int{}}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return catalogue{}, fmt.Errorf("%s paths printed %q, not STATE WORDS PATH: UNKNOWN", bin, line)
		}
		n, err := strconv.Atoi(fields[1])
		if err != nil {
			return catalogue{}, fmt.Errorf("%s paths printed %q, whose word count is not a number: UNKNOWN", bin, line)
		}
		switch fields[0] {
		case "visible":
			c.visible = append(c.visible, fields[2:])
		case "hidden":
			c.hidden = append(c.hidden, fields[2:])
		default:
			return catalogue{}, fmt.Errorf("%s paths printed %q, whose state is neither visible nor hidden: UNKNOWN", bin, line)
		}
		c.takes[strings.Join(fields[2:], " ")] = n
	}
	if len(c.visible) == 0 {
		return catalogue{}, fmt.Errorf("%s paths listed no visible command: UNKNOWN", bin)
	}
	return c, nil
}

func (c catalogue) all() [][]string { return slices.Concat(c.visible, c.hidden) }

func (c catalogue) isGroup(path []string) bool {
	return slices.ContainsFunc(c.all(), func(other []string) bool {
		return len(other) == len(path)+1 && slices.Equal(other[:len(path)], path)
	})
}

func (c catalogue) children(path []string) []string {
	var names []string
	for _, other := range c.visible {
		if len(other) == len(path)+1 && slices.Equal(other[:len(path)], path) {
			names = append(names, other[len(path)])
		}
	}
	return names
}

func with(path []string, more ...string) []string { return slices.Concat(path, more) }

func commandEndpoints() []clitest.Endpoint {
	return []clitest.Endpoint{
		{Variable: "FIXTURE_URL", Network: "tcp", ValueFormat: "http://%s"},
		{Variable: "FIXTURE_SOCKET", Network: "unix", ValueFormat: "%s"},
	}
}

func serverEndpoints() []clitest.Endpoint {
	return []clitest.Endpoint{
		{Variable: "FIXTURE_DATABASE_URL", Network: "tcp", ValueFormat: "http://%s"},
		{Variable: "FIXTURE_SOCKET", Network: "unix", ValueFormat: "%s"},
	}
}

func (f *fixtures) sensitiveCase(bin, normal string) (clitest.SensitiveCase, error) {
	c, err := f.commandCatalogue("static")
	if err != nil {
		return clitest.SensitiveCase{}, err
	}
	var groups, bare [][]string
	var oneWord []string
	for _, path := range c.all() {
		switch {
		case c.isGroup(path):
			groups = append(groups, path)
		case c.takes[strings.Join(path, " ")] == 0:
			bare = append(bare, path)
		case c.takes[strings.Join(path, " ")] == 1 && oneWord == nil:
			oneWord = path
		}
	}
	if len(groups) == 0 || len(bare) == 0 || oneWord == nil {
		return clitest.SensitiveCase{}, errors.New("the fixture's tree has no group, no leaf that takes no word or no leaf that takes one: UNKNOWN")
	}
	leaf := bare[0]
	type planted struct {
		name string
		args []string
	}
	positions := []planted{
		{"flag-value", with(leaf, "--format", token)},
		{"flag-equals", with(leaf, "--format="+token)},
		{"unknown-long-flag", with(leaf, "--"+token)},
		{"shorthand-cluster", with(leaf, "-v"+token)},
		{"unknown-at-root", []string{token}},
	}
	for _, group := range groups {
		positions = append(positions, planted{"unknown-under-" + strings.Join(group, "-"), with(group, token)})
	}
	for _, path := range bare {
		positions = append(positions, planted{"positional-after-" + strings.Join(path, "-"), with(path, token)})
	}
	calls := []clitest.SensitiveCall{{Name: "help-topic", Args: []string{"help", token}, WantExit: 2}}
	for _, p := range positions {
		calls = append(calls,
			clitest.SensitiveCall{Name: p.name, Args: p.args, WantExit: 2},
			clitest.SensitiveCall{Name: "complete-" + p.name, Args: slices.Concat([]string{"__complete"}, p.args, []string{""}), WantExit: 2, Completion: true},
			clitest.SensitiveCall{Name: "complete-nodesc-" + p.name, Args: slices.Concat([]string{"__completeNoDesc"}, p.args, []string{""}), WantExit: 2, Completion: true},
		)
	}
	calls = append(calls,
		clitest.SensitiveCall{Name: "word-as-data", Args: with(oneWord, token)},
		clitest.SensitiveCall{Name: "complete-root", Args: []string{"__complete", ""}, Completion: true, Candidates: with(c.children(nil), "completion")},
		clitest.SensitiveCall{Name: "complete-nodesc-group", Args: slices.Concat([]string{"__completeNoDesc"}, groups[0], []string{""}), Completion: true, Candidates: c.children(groups[0])},
		clitest.SensitiveCall{Name: "complete-enum", Args: slices.Concat([]string{"__complete"}, leaf, []string{"--format", ""}), Completion: true, Candidates: []string{"text", "json"}},
		clitest.SensitiveCall{Name: "complete-flags", Args: slices.Concat([]string{"__complete"}, leaf, []string{"--"}), Completion: true, Candidates: []string{"--format", "--help", "--quiet", "--verbose"}},
	)
	return clitest.SensitiveCase{
		Case:         clitest.Case{Commands: c.visible, Hidden: c.hidden},
		Token:        token,
		NormalBinary: normal,
		Endpoints:    commandEndpoints(),
		Calls:        calls,
	}, nil
}

func serverCase() clitest.ServerCase {
	return clitest.ServerCase{
		Name:            "fixture-server",
		Service:         "the clitest fixture's database",
		SettingsCommand: "fixture-server-settings check",
		ValidOptions:    []string{"-poll", "1s", "-label", "clitest"},
		Endpoints:       serverEndpoints(),
	}
}

func (f *fixtures) readCase(pkg, mode string, b clitest.Build) (clitest.ReadBoundaryCase, error) {
	c := clitest.ReadBoundaryCase{Target: b, BaselinePackage: fixtureDir + "baseline"}
	switch {
	case strings.HasPrefix(pkg, "server/"):
		c.Endpoints = serverEndpoints()
		c.Calls = []clitest.ReadCall{
			{Name: "short-help", Args: []string{"-h"}, Terminal: true},
			{Name: "long-help", Args: []string{"--help"}, Terminal: true},
			{Name: "help", Args: []string{"help"}, Terminal: true},
			{Name: "version", Args: []string{"--version"}, Terminal: true},
			{Name: "unknown-word", Args: []string{"clitest-unknown-word"}, WantExit: 2, Terminal: true},
			{Name: "unknown-flag", Args: []string{"--nonsense"}, WantExit: 2, Terminal: true},
			{Name: "help-extra", Args: []string{"help", "extra"}, WantExit: 2, Terminal: true},
			{Name: "missing-value", Args: []string{"-poll"}, WantExit: 2, Terminal: true},
			{Name: "word-after-options", Args: []string{"-poll", "1s", "extra"}, WantExit: 2, Terminal: true},
			{Name: "start", Args: []string{"-poll", "1s", "-label", "clitest"}, PostParseFile: "$XDG_CONFIG_HOME/fixture-server/settings.json", PostParseContent: "{}\n"},
		}
		return c, nil
	case strings.HasPrefix(pkg, "cmd/"):
		tree, err := f.commandCatalogue(mode)
		if err != nil {
			return c, err
		}
		c.Endpoints = commandEndpoints()
		c.Calls = []clitest.ReadCall{
			{Name: "short-help", Args: []string{"-h"}, Terminal: true},
			{Name: "long-help", Args: []string{"--help"}, Terminal: true},
			{Name: "help", Args: []string{"help"}, Terminal: true},
		}
		for _, path := range tree.all() {
			name := strings.Join(path, "-")
			c.Calls = append(c.Calls,
				clitest.ReadCall{Name: "help-" + name, Args: with([]string{"help"}, path...), Terminal: true},
				clitest.ReadCall{Name: name + "-help", Args: with(path, "--help"), Terminal: true},
			)
			if tree.isGroup(path) {
				c.Calls = append(c.Calls, clitest.ReadCall{Name: name, Args: path, Terminal: true})
			}
		}
		const settings, content = "$XDG_CONFIG_HOME/fixture/settings.json", `{"label": "clitest"}` + "\n"
		c.Calls = append(c.Calls,
			clitest.ReadCall{Name: "unknown-word", Args: []string{"clitest-unknown-word"}, WantExit: 2, Terminal: true},
			clitest.ReadCall{Name: "unknown-flag", Args: []string{"secret", "list", "--clitest-unknown-flag"}, WantExit: 2, Terminal: true},
			clitest.ReadCall{Name: "missing-positional", Args: []string{"secret", "show"}, WantExit: 2, Terminal: true},
			clitest.ReadCall{Name: "extra-positional", Args: []string{"secret", "list", "extra"}, WantExit: 2, Terminal: true},
			clitest.ReadCall{Name: "value-then-missing-positional", Args: []string{"secret", "put", "--value", "v"}, WantExit: 2, Terminal: true},
			clitest.ReadCall{Name: "secret-list", Args: []string{"secret", "list"}, PostParseFile: settings, PostParseContent: content},
			clitest.ReadCall{Name: "secret-put", Args: []string{"secret", "put", "NAME", "--value", "v"}, PostParseFile: settings, PostParseContent: content},
			clitest.ReadCall{Name: "remote-ping", Args: []string{"remote", "ping"}, PostParseFile: settings, PostParseContent: content},
		)
		return c, nil
	}
	return c, fmt.Errorf("%s is neither a command fixture (cmd/) nor a server fixture (server/)", pkg)
}

type childCase struct {
	Bin          string                    `json:",omitempty"`
	Recorder     string                    `json:",omitempty"`
	Sensitive    *clitest.SensitiveCase    `json:",omitempty"`
	Server       *clitest.ServerCase       `json:",omitempty"`
	ReadBoundary *clitest.ReadBoundaryCase `json:",omitempty"`
	Ordinary     *clitest.Case             `json:",omitempty"`
}

func (c *childCase) edit(name string) error {
	switch {
	case c.Sensitive != nil && name == "server-and-endpoints":
		c.Recorder = "server"
	case c.Sensitive != nil && name == "env-names-endpoint":
		c.Sensitive.Env = append(c.Sensitive.Env, c.Sensitive.Endpoints[0].Variable+"=http://127.0.0.1:9")
	case c.Sensitive != nil && name == "recorder":
		c.Sensitive.Endpoints, c.Recorder = nil, "server-env"
	case c.Sensitive != nil && name == "no-recorder":
		c.Sensitive.Endpoints = nil
	case c.Sensitive != nil && name == "no-help-topic":
		c.Sensitive.Calls = slices.DeleteFunc(c.Sensitive.Calls, func(call clitest.SensitiveCall) bool { return call.Name == "help-topic" })
	case c.Server != nil && name == "no-endpoints":
		c.Server.Endpoints = nil
	case c.Server != nil && name == "env-names-endpoint":
		c.Server.Env = append(c.Server.Env, c.Server.Endpoints[0].Variable+"=http://127.0.0.1:9")
	case c.ReadBoundary != nil && name == "no-go-command":
		c.ReadBoundary.Target.GoCommand = ""
	case c.ReadBoundary != nil && name == "no-ordinary-call":
		c.ReadBoundary.Calls = slices.DeleteFunc(c.ReadBoundary.Calls, func(call clitest.ReadCall) bool { return !call.Terminal })
	case c.ReadBoundary != nil && name == "env-sets-home":
		c.ReadBoundary.Env = append(c.ReadBoundary.Env, "HOME=/clitest-home")
	default:
		return fmt.Errorf("conformance: this entry point has no edit %q", name)
	}
	return nil
}

func TestChildConformance(t *testing.T) {
	var c childCase
	if err := json.Unmarshal([]byte(os.Getenv(childEnv)), &c); err != nil {
		t.Fatalf("%s holds no case (%v): UNKNOWN", childEnv, err)
	}
	if c.Sensitive != nil && c.Recorder != "" {
		recorder := clitest.NewRecorder(t)
		c.Sensitive.Server = recorder
		if c.Recorder == "server-env" {
			c.Sensitive.Env = append(c.Sensitive.Env, "FIXTURE_URL="+recorder.URL())
		}
	}
	switch {
	case c.Sensitive != nil:
		clitest.SensitiveConformance(t, c.Bin, *c.Sensitive)
	case c.Server != nil:
		clitest.ServerConformance(t, c.Bin, *c.Server)
	case c.ReadBoundary != nil:
		clitest.ReadBoundaryConformance(t, *c.ReadBoundary)
	case c.Ordinary != nil:
		clitest.Conformance(t, c.Bin, *c.Ordinary)
	default:
		t.Fatalf("%s names no entry point: UNKNOWN", childEnv)
	}
}

type childResult struct {
	output string
	exit   int
	err    error
}

func (f *fixtures) runChild(c childCase, env ...string) childResult {
	data, err := json.Marshal(c)
	if err != nil {
		return childResult{exit: -1, err: err}
	}
	ctx, cancel := context.WithTimeout(f.ctx, childGuard+time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.exe, "-test.run=^TestChildConformance$", "-test.v", "-test.timeout="+childGuard.String())
	cmd.Env = append(append(os.Environ(), childEnv+"="+string(data), "GO_TEST_WRAP=0"), env...)
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	r := childResult{output: string(out), err: err}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		r.exit = exit.ExitCode()
	default:
		r.exit = -1
	}
	return r
}

func (r childResult) verdict(wantFailure bool) error {
	switch {
	case r.exit < 0:
		return fmt.Errorf("the child test did not run to its end (%v): UNKNOWN", r.err)
	case wantFailure && r.exit == 0:
		return errors.New("the child test passed, and its fixture must fail it")
	case wantFailure && (r.exit != 1 || !strings.Contains(r.output, "--- FAIL: TestChildConformance ")):
		return fmt.Errorf("the child exited %d with no failed TestChildConformance, so it did not fail as a test: UNKNOWN", r.exit)
	case !wantFailure && r.exit != 0:
		return fmt.Errorf("the child test failed (exit %d)", r.exit)
	case !wantFailure && !strings.Contains(r.output, "--- PASS: TestChildConformance "):
		return errors.New("the child ran no TestChildConformance to a pass: UNKNOWN")
	}
	return nil
}

func (f *fixtures) wantChildFailure(t *testing.T, c childCase, wants ...string) {
	t.Helper()
	r := f.runChild(c)
	if err := r.verdict(true); err != nil {
		t.Fatalf("%v\n%s", err, r.output)
	}
	for _, want := range wants {
		if !strings.Contains(r.output, want) {
			t.Errorf("the child test failed without %q in its output\n%s", want, r.output)
		}
	}
	for line := range strings.Lines(r.output) {
		if strings.Contains(line, wants[0]) {
			t.Logf("the child test failed as it must: %s", strings.TrimSpace(line))
			break
		}
	}
}

func (f *fixtures) straceEnv(kind string) ([]string, error) {
	switch kind {
	case "":
		return nil, nil
	case "none":
		dir := filepath.Join(scratch, "no-strace")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		return []string{"PATH=" + dir, "LEGION_STRACE="}, nil
	case "fake":
		dir := filepath.Join(scratch, "fake-strace")
		f.fakeOnce.Do(func() {
			if f.fakeErr = os.MkdirAll(dir, 0o755); f.fakeErr == nil {
				f.fakeErr = os.WriteFile(filepath.Join(dir, "strace"), []byte(fakeStrace), 0o755)
			}
		})
		return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "LEGION_STRACE="}, f.fakeErr
	}
	return nil, fmt.Errorf("conformance: -strace is none or fake, not %q", kind)
}

func (f *fixtures) conformance(ts *testscript.TestScript, neg bool, args []string) {
	flags := flag.NewFlagSet("conformance", flag.ContinueOnError)
	x := flags.String("x", "", "the -X value of the fixture's link")
	mode := flags.String("mode", "static", "the fixture's link: static or dynamic")
	declared := flags.String("declare", "", "the link that the case declares, when it is not the fixture's")
	untagged := flags.Bool("untagged", false, "build the fixture and declare it without the testhooks tag")
	normal := flags.String("normal", "cmd/normal", "the fixture of the sensitive case's NormalBinary")
	normalX := flags.String("normalx", "", "the -X value of the NormalBinary fixture's link")
	baseline := flags.String("baseline", "baseline", "the fixture of the read-boundary case's BaselinePackage")
	edit := flags.String("edit", "", "a change to the case")
	strace := flags.String("strace", "", "none or fake: the strace that the child finds")
	interp := flags.String("interp", "", "an ELF interpreter to write over the target's own, in a copy of it")
	var extra []string
	flags.Func("childenv", "a variable of the child's environment", func(v string) error {
		extra = append(extra, v)
		return nil
	})
	if len(args) < 2 {
		ts.Fatalf("usage: conformance sensitive|server|read-boundary|ordinary FIXTURE [options]")
	}
	if err := flags.Parse(args[2:]); err != nil {
		ts.Fatalf("conformance: %v", err)
	}
	entry, pkg := args[0], args[1]
	b, err := f.build(spec{pkg: pkg, x: *x, mode: *mode, declared: *declared, untagged: *untagged})
	ts.Check(err)
	if *interp != "" {
		b.Binary, err = withInterpreter(b.Binary, ts.MkAbs("interp-target"), *interp)
		ts.Check(err)
	}
	c := childCase{Bin: b.Binary}
	switch entry {
	case "sensitive":
		n, err := f.build(spec{pkg: *normal, x: *normalX})
		ts.Check(err)
		sc, err := f.sensitiveCase(b.Binary, n.Binary)
		ts.Check(err)
		c.Sensitive = &sc
	case "server":
		sc := serverCase()
		c.Server = &sc
	case "read-boundary":
		rc, err := f.readCase(pkg, *mode, b)
		ts.Check(err)
		rc.BaselinePackage = fixtureDir + *baseline
		c.ReadBoundary = &rc
	case "ordinary":
		c.Ordinary = &clitest.Case{}
	default:
		ts.Fatalf("conformance: no entry point %q", entry)
	}
	if *edit != "" {
		ts.Check(c.edit(*edit))
	}
	env, err := f.straceEnv(*strace)
	ts.Check(err)
	r := f.runChild(c, append(env, extra...)...)
	_, _ = fmt.Fprint(ts.Stdout(), r.output)
	if err := r.verdict(neg); err != nil {
		ts.Fatalf("%v", err)
	}
}

func withInterpreter(bin, out, interp string) (string, error) {
	data, err := os.ReadFile(bin)
	if err != nil {
		return "", err
	}
	f, err := elf.Open(bin)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	for _, prog := range f.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		if uint64(len(interp)) >= prog.Filesz {
			return "", fmt.Errorf("conformance: the interpreter %q does not fit in the %d bytes of %s's", interp, prog.Filesz, bin)
		}
		field := data[prog.Off : prog.Off+prog.Filesz]
		clear(field)
		copy(field, interp)
		return out, os.WriteFile(out, data, 0o755)
	}
	return "", fmt.Errorf("conformance: %s has no ELF interpreter to write over", bin)
}

func (f *fixtures) scripts(t *testing.T, dir string) {
	t.Helper()
	testscript.Run(t, testscript.Params{
		Dir:  filepath.Join("testdata", dir),
		Cmds: map[string]func(*testscript.TestScript, bool, []string){"conformance": f.conformance},
	})
}

func TestFixtureSensitiveMode(t *testing.T) {
	f := newFixtures(t)
	good := f.mustBuild(t, spec{pkg: "cmd/good"})
	normal := f.mustBuild(t, spec{pkg: "cmd/normal"})
	c, err := f.sensitiveCase(good.Binary, normal.Binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("faults", func(t *testing.T) { f.scripts(t, "sensitive") })
	t.Run("good", func(t *testing.T) { clitest.SensitiveConformance(t, good.Binary, c) })
}

func TestFixtureServerEntry(t *testing.T) {
	f := newFixtures(t)
	good := f.mustBuild(t, spec{pkg: "server/good"})
	t.Run("faults", func(t *testing.T) { f.scripts(t, "server") })
	t.Run("start-faults", func(t *testing.T) {
		for mutant, want := range map[string]string{
			"double-start":    `made the requests ["GET /start?label=clitest&poll=1s" "GET /start?label=clitest&poll=1s"]`,
			"default-options": `made the requests ["GET /start?label=fixture&poll=1s"]`,
		} {
			t.Run(mutant, func(t *testing.T) {
				b := f.mustBuild(t, spec{pkg: "server/mutant", x: "main.mutant=" + mutant})
				if err := f.startsOnce(t, b.Binary); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the start check of the %s server gave %v, want an error that says it %s", mutant, err, want)
				}
			})
		}
	})
	t.Run("good", func(t *testing.T) { clitest.ServerConformance(t, good.Binary, serverCase()) })
	t.Run("starts-once", func(t *testing.T) {
		if err := f.startsOnce(t, good.Binary); err != nil {
			t.Error(err)
		}
	})
}

func (f *fixtures) startsOnce(t *testing.T, bin string) error {
	recorder := clitest.NewRecorder(t)
	options := serverCase().ValidOptions
	cmd := exec.CommandContext(f.ctx, bin, options...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "XDG_CONFIG_HOME=" + t.TempDir(), "FIXTURE_DATABASE_URL=" + recorder.URL()}
	argv := bin + " " + strings.Join(options, " ")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %v\n%s", argv, err, out)
	}
	want := []string{"GET /start?label=clitest&poll=1s"}
	if got := recorder.Requests(); !slices.Equal(got, want) {
		return fmt.Errorf("%s made the requests %q, want one start with the options it parsed, %q", argv, got, want)
	}
	return nil
}

func TestFixtureReadBoundaryStatic(t *testing.T) { goodReadBoundaries(t, "static") }

func TestFixtureReadBoundaryDynamic(t *testing.T) { goodReadBoundaries(t, "dynamic") }

func goodReadBoundaries(t *testing.T, mode string) {
	t.Helper()
	f := newFixtures(t)
	for _, pkg := range []string{"cmd/good", "server/good"} {
		t.Run(strings.ReplaceAll(pkg, "/", "-"), func(t *testing.T) {
			c, err := f.readCase(pkg, mode, f.mustBuild(t, spec{pkg: pkg, mode: mode}))
			if err != nil {
				t.Fatal(err)
			}
			clitest.ReadBoundaryConformance(t, c)
		})
	}
}

func TestFixtureReadBoundaryEvidence(t *testing.T) {
	newFixtures(t).scripts(t, "readboundary/evidence")
}

func TestFixtureReadBoundaryMarkers(t *testing.T) {
	newFixtures(t).scripts(t, "readboundary/markers")
}

func TestFixtureReadBoundaryPlantedStatic(t *testing.T) {
	newFixtures(t).scripts(t, "readboundary/planted-static")
}

func TestFixtureReadBoundaryPlantedDynamic(t *testing.T) {
	f := newFixtures(t)
	if _, err := f.commandCatalogue("dynamic"); err != nil {
		t.Fatal(err)
	}
	f.scripts(t, "readboundary/planted-dynamic")
}

func TestFixtureEnvironmentReadPolicy(t *testing.T) {
	f := newFixtures(t)
	b := f.mustBuild(t, spec{pkg: "environment"})
	for _, read := range []string{"get", "lookup", "environ"} {
		t.Run(read, func(t *testing.T) {
			name := environment
			if read == "environ" {
				name = "the environment"
			}
			out, code := runFixture(t, b.Binary, read)
			if want := "panic: serverentry: read of " + name + " before argument parsing ended"; code != 2 || !strings.Contains(out, want) {
				t.Errorf("%s before parsing ends: exit %d, want 2 and %q\n%s", read, code, want, out)
			}
			out, code = runFixture(t, b.Binary, "after-"+read)
			if code != 0 || !strings.Contains(out, "clitest-value") {
				t.Errorf("%s after parsing ends: exit %d, want 0 and the fixture's value\n%s", read, code, out)
			}
		})
	}
	t.Run("accessor-in-init", func(t *testing.T) { f.scripts(t, "environment") })
}

func TestFixtureForbidigo(t *testing.T) {
	f := newFixtures(t)
	lint, err := exec.LookPath("golangci-lint")
	if err != nil {
		t.Fatalf("golangci-lint is not on PATH (%v), so the forbidigo rule is not run: UNKNOWN", err)
	}
	const forbidden = "./clitest/testdata/lint/forbidden"
	reads := []string{"getenv.go:11:", "getenv.go:12:", "renamed.go:10:"}
	clean := []string{
		"./serverentry",
		fixtureDir + "baseline",
		fixtureDir + "cmd/good",
		fixtureDir + "cmd/mutant",
		fixtureDir + "cmd/normal",
		fixtureDir + "cmd/planted",
		fixtureDir + "command",
		fixtureDir + "environment",
		fixtureDir + "server/good",
		fixtureDir + "serverfixture",
	}
	env := append(os.Environ(), "CGO_ENABLED=0", "GOLANGCI_LINT_CACHE="+t.TempDir())
	for _, tags := range []string{"", "testhooks"} {
		t.Run("tags="+tags, func(t *testing.T) {
			list := exec.CommandContext(f.ctx, f.goCommand, append([]string{"list", "-tags", tags, forbidden}, clean...)...)
			list.Dir, list.Env = f.module, env
			listed, err := list.Output()
			if named := len(strings.Fields(string(listed))); err != nil || named != 1+len(clean) {
				t.Fatalf("%s named %d packages of %d (%v), so the lint would pass over the others: UNKNOWN", list, named, 1+len(clean), err)
			}
			run := func(packages ...string) (string, error) {
				args := []string{"run", "--config", "../../.golangci.yml", "--enable-only", "forbidigo", "--allow-parallel-runners"}
				if tags != "" {
					args = append(args, "--build-tags", tags)
				}
				cmd := exec.CommandContext(f.ctx, lint, append(args, packages...)...)
				cmd.Dir, cmd.Env = f.module, env
				out, err := cmd.CombinedOutput()
				t.Logf("%s: %v\n%s", cmd, err, out)
				return string(out), err
			}

			found, err := run(forbidden)
			if err == nil {
				t.Errorf("the rule passed %s, so it is not shown to catch a read: UNKNOWN", forbidden)
			}
			for _, read := range reads {
				if !slices.ContainsFunc(strings.Split(found, "\n"), func(line string) bool {
					return strings.Contains(line, "/lint/forbidden/"+read) && strings.Contains(line, "(forbidigo)")
				}) {
					t.Errorf("the rule did not report the read at %s: UNKNOWN", read)
				}
			}
			if _, err := run(clean...); err != nil {
				t.Errorf("the rule does not pass serverentry and the fixture programs: %v", err)
			}
		})
	}
}

func runFixture(t *testing.T, bin string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), bin, args...)
	cmd.Env = []string{environment + "=clitest-value"}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return string(out), exit.ExitCode()
	}
	t.Fatalf("%s %s: %v: UNKNOWN", bin, strings.Join(args, " "), err)
	return "", 0
}
