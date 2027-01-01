package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const reachEnvoyMod = "module github.com/sjawhar/envoy\n\ngo 1.27.3\n"

func reachPlace(t *testing.T, files map[string]string) reachPlacement {
	t.Helper()
	root, worlds := reachWorlds(t, files)
	placement, err := reachCompute(document{Commit: "0123456789abcdef0123456789abcdef01234567"}, worlds...).placement(root)
	if err != nil {
		t.Fatal(err)
	}
	return placement
}

func reachWorlds(t *testing.T, files map[string]string) (string, []*world) {
	t.Helper()
	root := t.TempDir()
	for name, source := range files {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	var worlds []*world
	for _, module := range modulePaths {
		dir := filepath.Join(root, module)
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			continue
		}
		w, err := load(root, dir)
		if err != nil {
			t.Fatal(err)
		}
		worlds = append(worlds, w)
	}
	return root, worlds
}

func reachLine(t *testing.T, text, marker string) int {
	t.Helper()
	for i, line := range strings.Split(text, "\n") {
		if strings.Contains(line, marker) {
			return i + 1
		}
	}
	t.Fatalf("no line holds %q", marker)
	return 0
}

func (p reachPlacement) program(id string) *reachProgram {
	for i := range p.Programs {
		if p.Programs[i].ID == id {
			return &p.Programs[i]
		}
	}
	return nil
}

func (p reachPlacement) notProduction(id string) *reachNotProduction {
	for i := range p.NotProduction {
		if p.NotProduction[i].ID == id {
			return &p.NotProduction[i]
		}
	}
	return nil
}

func reachWantPlaced(t *testing.T, p reachPlacement, symbol string, want ...string) {
	t.Helper()
	got, ok := p.ByFunction[symbol]
	if !ok {
		t.Fatalf("by_function lacks %s", symbol)
	}
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("by_function[%s] = %v, want %v", symbol, got, want)
	}
}

const reachReleaseShipsDispatch = `name: release
on:
  push:
    tags: ['v*']
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: write
    steps:
      - uses: actions/checkout@v5
      - run: go build ./cmd/dispatch
        working-directory: packages/envoy
`

// A function stored in a table at package initialization, or passed as a value, runs in a program
// only when that program reaches a call that can run it. Generic code calls through its type
// parameters, so a type parameter matches any type.
func TestReachPlacementFunctionValues(t *testing.T) {
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml": strings.ReplaceAll(reachReleaseShipsDispatch, "./cmd/dispatch", "./cmd/dispatch ./cmd/dispatch-grant"),
		"packages/envoy/go.mod":          reachEnvoyMod,
		"packages/envoy/internal/api/api.go": `package api

import "net/http"

type routeRow struct {
	Path    string
	Handler func(http.ResponseWriter, *http.Request)
}

var Routes = []routeRow{{"/messages", getMessage}}

const Port = 8080

func getMessage(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("m")) }

func Serve() error {
	mux := http.NewServeMux()
	for _, row := range Routes {
		mux.HandleFunc(row.Path, row.Handler)
	}
	return http.ListenAndServe(":8080", mux)
}

func Each[T any](items []T, f func(T)) {
	for _, item := range items {
		f(item)
	}
}

type Core[S any] interface{ Step(S) S }

type Runner[S any] struct{ core Core[S] }

func New[S any](core Core[S]) *Runner[S] { return &Runner[S]{core: core} }

func (r *Runner[S]) Run(s S) S { return r.core.Step(s) }
`,
		"packages/envoy/cmd/dispatch/main.go": `package main

import "github.com/sjawhar/envoy/internal/api"

type counter struct{}

func (counter) Step(n int) int { return stepped(n) }

func stepped(n int) int { return n + 1 }

func perItem(int) {}

func main() {
	api.Each([]int{1}, perItem)
	api.New[int](counter{}).Run(1)
	_ = api.Serve()
}
`,
		"packages/envoy/cmd/dispatch-grant/main.go": `package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/api"
)

func main() {
	for _, row := range api.Routes {
		fmt.Println("grant", row.Path)
	}
}
`,
		"packages/envoy/cmd/dispatch-seed/main.go": `package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/api"
)

func main() {
	for _, row := range api.Routes {
		fmt.Println(row.Path, api.Port)
	}
}
`,
	})
	const dispatch = "prog:packages/envoy/cmd/dispatch"
	t.Run("route_table_handler_runs_only_where_served", func(t *testing.T) {
		reachWantPlaced(t, p, "github.com/sjawhar/envoy/internal/api.getMessage", dispatch)
		if p.program("prog:packages/envoy/cmd/dispatch-grant") == nil {
			t.Errorf("the shipped table reader is not a program: %+v", p.NotProduction)
		}
		if got := p.TestOnlyByFunction["github.com/sjawhar/envoy/internal/api.getMessage"]; got != nil {
			t.Errorf("the seeder that only reads the route table runs the handler: test_only = %v", got)
		}
		if p.notProduction("prog:packages/envoy/cmd/dispatch-seed") == nil {
			t.Errorf("the seeder is a production program: %+v", p.Programs)
		}
	})
	t.Run("generic_function_calls_its_function_value", func(t *testing.T) {
		reachWantPlaced(t, p, "github.com/sjawhar/envoy/cmd/dispatch.perItem", dispatch)
	})
	t.Run("generic_interface_calls_its_implementation", func(t *testing.T) {
		reachWantPlaced(t, p, "(github.com/sjawhar/envoy/cmd/dispatch.counter).Step", dispatch)
		reachWantPlaced(t, p, "github.com/sjawhar/envoy/cmd/dispatch.stepped", dispatch)
	})
}

// Only production programs are programs, each with the file and line that ships it; the rest are
// listed with their reason.
func TestReachPlacementProduction(t *testing.T) {
	release := `name: release
on:
  push:
    tags: ['v*']
jobs:
  image:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v5
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: packages/envoy/docker/Dockerfile
  binaries:
    runs-on: ubuntu-latest
    defaults:
      run:
        working-directory: packages/envoy
    steps:
      - uses: actions/checkout@v5
      - run: |
          go build ./cmd/listener
  loadtest:
    runs-on: ubuntu-latest
    steps:
      - run: go build ./packages/envoy/loadtest
  publish:
    needs: [image, binaries]
    permissions:
      contents: write
      packages: write
    runs-on: ubuntu-latest
    steps:
      - run: echo publish
`
	dockerfile := `FROM golang:1.27 AS build
WORKDIR /src
COPY packages/envoy packages/envoy
WORKDIR /src/packages/envoy
RUN go build -o /out/dispatch ./cmd/dispatch
FROM debian
COPY --from=build /out/dispatch /usr/local/bin/dispatch
`
	main := "package main\n\nfunc main() {}\n"
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml":           release,
		"packages/envoy/docker/Dockerfile":         dockerfile,
		"packages/envoy/go.mod":                    reachEnvoyMod,
		"packages/envoy/cmd/dispatch/main.go":      main,
		"packages/envoy/cmd/listener/main.go":      main,
		"packages/envoy/loadtest/main.go":          main,
		"packages/envoy/cmd/dispatch-seed/main.go": main,
	})
	for _, test := range []struct {
		id, startedBy, file string
		line                int
	}{
		{"prog:packages/envoy/cmd/dispatch", "image", "packages/envoy/docker/Dockerfile", reachLine(t, dockerfile, "go build")},
		{"prog:packages/envoy/cmd/listener", "release", ".github/workflows/release.yaml", reachLine(t, release, "go build ./cmd/listener")},
	} {
		program := p.program(test.id)
		if program == nil {
			t.Errorf("%s is not a production program; not_production = %+v", test.id, p.NotProduction)
			continue
		}
		got := program.Production
		if got.StartedBy != test.startedBy || got.File != test.file || got.Line != test.line || got.Why == "" {
			t.Errorf("%s production = %+v, want %s at %s:%d", test.id, got, test.startedBy, test.file, test.line)
		}
	}
	for _, id := range []string{"prog:packages/envoy/loadtest", "prog:packages/envoy/cmd/dispatch-seed"} {
		if p.program(id) != nil {
			t.Errorf("%s is a production program, but no publishing release job builds it", id)
		}
		if n := p.notProduction(id); n == nil || n.Why == "" {
			t.Errorf("not_production lacks %s with its reason: %+v", id, p.NotProduction)
		}
	}
	if len(p.Programs) != 2 {
		t.Errorf("programs = %+v, want dispatch and listener", p.Programs)
	}
}

// Code a program starts as a child process runs in the child. A start counts as the child's
// evidence only when the starting code runs in a production program.
func TestReachPlacementChildProcess(t *testing.T) {
	cipherd := `package main

import (
	"os/exec"

	"github.com/sjawhar/envoy/internal/helper"
)

func main() {
	_ = exec.Command("cipher-helper", helper.Flag).Run()
}
`
	rig := `package main

import "os/exec"

func main() {
	_ = exec.Command("rig-child").Run()
}
`
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml": strings.ReplaceAll(reachReleaseShipsDispatch, "./cmd/dispatch", "./cmd/cipherd"),
		"packages/envoy/go.mod":          reachEnvoyMod,
		"packages/envoy/internal/helper/helper.go": `package helper

const Flag = "--serve"

var handlers = map[string]func(){"x": handle}

func handle() {}

func Serve() {
	for _, h := range handlers {
		h()
	}
}
`,
		"packages/envoy/cmd/cipherd/main.go":       cipherd,
		"packages/envoy/cmd/cipher-helper/main.go": "package main\n\nimport \"github.com/sjawhar/envoy/internal/helper\"\n\nfunc main() { helper.Serve() }\n",
		"packages/envoy/cmd/rig/main.go":           rig,
		"packages/envoy/cmd/rig-child/main.go":     "package main\n\nfunc main() { child() }\n\nfunc child() {}\n",
	})
	const helper = "prog:packages/envoy/cmd/cipher-helper"
	t.Run("child_code_runs_in_the_child", func(t *testing.T) {
		reachWantPlaced(t, p, "github.com/sjawhar/envoy/internal/helper.handle", helper)
		reachWantPlaced(t, p, "github.com/sjawhar/envoy/internal/helper.Serve", helper)
	})
	t.Run("production_code_starting_a_child_is_its_evidence", func(t *testing.T) {
		program := p.program(helper)
		if program == nil {
			t.Fatalf("the child cipherd starts is not a production program; not_production = %+v", p.NotProduction)
		}
		got := program.Production
		if got.StartedBy != "code" || got.File != "packages/envoy/cmd/cipherd/main.go" || got.Line != reachLine(t, cipherd, "exec.Command") {
			t.Errorf("cipher-helper production = %+v, want code at cipherd's exec.Command", got)
		}
	})
	t.Run("a_start_by_a_rig_is_no_evidence", func(t *testing.T) {
		if p.program("prog:packages/envoy/cmd/rig-child") != nil {
			t.Fatalf("a child only a rig starts is a production program")
		}
		n := p.notProduction("prog:packages/envoy/cmd/rig-child")
		if n == nil || !strings.Contains(n.Why, "packages/envoy/cmd/rig/main.go:"+strconv.Itoa(reachLine(t, rig, "exec.Command"))) {
			t.Errorf("not_production for rig-child = %+v, want the rig's start named", n)
		}
		if got := p.TestOnlyByFunction["github.com/sjawhar/envoy/cmd/rig-child.child"]; !reflect.DeepEqual(got, []string{"prog:packages/envoy/cmd/rig-child"}) {
			t.Errorf("test_only[rig-child.child] = %v", got)
		}
	})
}

// A legion subcommand runs as its own program, apart from the daemon the same binary holds; the
// binary's startup runs in each. A group whose runner only prints usage is no program. A shipped
// script that runs a command is that command's starting code, when something running runs the
// script: the image's PATH, ENTRYPOINT or CMD, a hook path a running script sets, or production
// code. A test or load-test script never is.
func TestReachPlacementLegionCommands(t *testing.T) {
	legion := `package main

import (
	"database/sql"
	"os"
	"os/exec"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/daemonapi"
	"github.com/spf13/cobra"
)

func root() *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "legion"},
		&cobra.Command{Use: "start", RunE: clicmd.Runs(start)},
		&cobra.Command{Use: "status", RunE: clicmd.Runs(status)},
		&cobra.Command{Use: "worker-shim", RunE: clicmd.Runs(workerShim)},
		clicmd.Group(&cobra.Command{Use: "leak-check"}, &cobra.Command{Use: "pre-push", RunE: clicmd.Runs(prePush)}),
		&cobra.Command{Use: "git-check", RunE: clicmd.Runs(gitCheck)},
		&cobra.Command{Use: "jj-check", RunE: clicmd.Runs(jjCheck)},
		&cobra.Command{Use: "entry", RunE: clicmd.Runs(entry)},
		&cobra.Command{Use: "probe", RunE: clicmd.Runs(probe)},
		&cobra.Command{Use: "capture", RunE: clicmd.Runs(capture)},
		&cobra.Command{Use: "print", RunE: clicmd.Runs(print)},
		&cobra.Command{Use: "cluster", RunE: clicmd.Runs(cluster)},
		&cobra.Command{Use: "smoke", RunE: clicmd.Runs(smoke)},
	)
}

func start([]string) int {
	_ = exec.Command("legiond").Start()
	return 0
}

func status([]string) int {
	daemonapi.Status()
	statusOnly()
	config{run: launch}.run()
	(&mode{}).report()
	record(nil, len(os.Args))
	return 0
}

// A command's program runs the startup and that command, so it takes the startup's stores and
// its own: the startup sets verbose, so chatter runs in each command that reports; probe sets
// quiet, so hush runs in probe, not in status; no code sets loud.
type mode struct{ loud, quiet, verbose bool }

func (m *mode) report() {
	if m.loud {
		shout()
	}
	if m.quiet {
		hush()
	}
	if m.verbose {
		chatter()
	}
}

func shout() {}

func hush() {}

func chatter() {}

func keepMode(*mode) {}

func statusOnly() {}

var launch = func() { launched() }

type config struct{ run func() }

func launched() {}

func workerShim([]string) int { return 0 }

func prePush([]string) int { return 0 }

func gitCheck([]string) int { return 0 }

func jjCheck([]string) int { return 1 }

func entry([]string) int { return 2 }

func probe([]string) int {
	(&mode{quiet: true}).report()
	return 3
}

func capture([]string) int {
	speakAll(nil)
	return 4
}

func print([]string) int {
	keepWriter(fileWriter{})
	return 5
}

func cluster([]string) int { return 6 }

func smoke([]string) int {
	callThrough(func(int) {})
	return 7
}

// A command continues what the startup met: capture's interface call reaches a type the startup
// saw, print's type answers an interface call the startup made, and smoke's call in generic code
// takes a function value the startup referred to.
type speaker interface{ speak() }

type loudSpeaker struct{}

func (loudSpeaker) speak() {}

func keep(speaker) {}

func speakAll(s speaker) { s.speak() }

type writer interface{ write() }

type fileWriter struct{}

func (fileWriter) write() {}

func emit(w writer) { w.write() }

func keepWriter(writer) {}

var intHandler func(int) = handleInt

func handleInt(int) {}

func callThrough[T any](f func(T)) {
	var zero T
	f(zero)
}

func startup() {
	keep(loudSpeaker{})
	emit(nil)
	record(nil, 0)
	keepMode(&mode{verbose: true})
}

// record's query runs in status, which passes a count it reads at run time, and in no other
// command: each has only the startup's call, with 0.
func record(db *sql.DB, n int) {
	if n > 0 {
		_, _ = db.Exec("select 1")
	}
}

func main() {
	startup()
	_ = root().Execute()
}
`
	legiond := `package main

import (
	"os/exec"

	"github.com/sjawhar/legion/daemon/internal/daemon"
)

func main() {
	daemon.Run()
	_ = exec.Command("/opt/legion/bin/legion", "worker-shim").Start()
	_ = exec.Command("/opt/legion/libexec/probe.sh").Run()
	spare(false)
	run([]string{"nosuch"})
}

// spare's runs of jj, of legion start and (through run) of legion status are in a side no path
// takes: none is evidence, though spare and run both run.
func spare(on bool) {
	if on {
		_ = exec.Command("/opt/legion/libexec/jj").Run()
		_ = exec.Command("/opt/legion/bin/legion", "start").Start()
		run([]string{"status"})
	}
}

func run(argv []string) { _ = exec.Command("/opt/legion/bin/legion", argv...).Start() }
`
	dockerfile := `FROM golang:1.27 AS build
WORKDIR /src
COPY packages/daemon packages/daemon
WORKDIR /src/packages/daemon
RUN go build -o /out/ ./cmd/legion ./cmd/legiond
FROM debian
ENV HOME=/home/legion \
    PATH=/opt/legion/bin:/usr/bin:/bin
COPY --from=build /out/ /opt/legion/bin/
COPY packages/daemon/docker/githooks /opt/legion/githooks
COPY packages/daemon/docker/git /opt/legion/bin/git
COPY packages/daemon/docker/jj /opt/legion/libexec/jj
COPY packages/daemon/docker/entry.sh /entry.sh
COPY packages/daemon/docker/probe.sh /opt/legion/libexec/
COPY packages/daemon/docker/warm.sh /opt/legion/libexec/warm.sh
COPY packages/daemon/docker/hooks /opt/legion/hooks
RUN git config --system core.hooksPath /opt/legion/hooks
COPY packages/daemon/docker/tools /opt/tools
COPY packages/daemon/docker/testdata/print.sh /opt/legion/bin/print
COPY packages/daemon/loadtest/cluster.sh /opt/legion/bin/cluster
COPY packages/daemon/docker/smoke_test.sh /opt/legion/bin/smoke
ENV PATH=$PATH:/opt/tools/testdata
ENTRYPOINT ["/entry.sh"]
`
	hook := "#!/bin/sh\nexec '/opt/legion/bin/legion' leak-check pre-push \"$@\"\n"
	git := "#!/bin/sh\nhooks=/opt/legion/githooks\n/opt/legion/bin/legion git-check\nexec /usr/bin/git -c \"core.hooksPath=$hooks\" \"$@\"\n"
	runs := func(words string) string { return "#!/bin/sh\nexec /opt/legion/bin/legion " + words + "\n" }
	cobraDir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod": "module github.com/spf13/cobra\n\ngo 1.27.3\n",
		"cobra.go": `package cobra

type Command struct {
	Use  string
	Run  func(*Command, []string)
	RunE func(*Command, []string) error
	Args func(*Command, []string) error
}

func (c *Command) AddCommand(...*Command) {}
func (c *Command) UsageString() string  { return "" }
func (c *Command) Execute() error       { return nil }
`,
	} {
		if err := os.WriteFile(filepath.Join(cobraDir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := reachPlaceRows(t, map[string]string{
		".github/workflows/release.yaml": `name: release
on:
  push:
    tags: ['v*']
jobs:
  worker_image:
    runs-on: ubuntu-latest
    permissions:
      packages: write
    steps:
      - uses: actions/checkout@v5
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: packages/daemon/docker/worker.Dockerfile
`,
		"packages/daemon/docker/worker.Dockerfile":         dockerfile,
		"packages/daemon/docker/githooks/pre-push":         hook,
		"packages/daemon/docker/git":                       git,
		"packages/daemon/docker/jj":                        runs("jj-check"),
		"packages/daemon/docker/entry.sh":                  runs("entry"),
		"packages/daemon/docker/probe.sh":                  "#!/bin/sh\n/opt/legion/libexec/warm.sh\nexec /opt/legion/bin/legion probe\n",
		"packages/daemon/docker/warm.sh":                   "#!/bin/sh\nmkdir -p /tmp/warm\n/opt/legion/bin/legion nosuch\n",
		"packages/daemon/docker/hooks/post-checkout":       "#!/bin/sh\nmkdir -p /tmp/checked\n",
		"packages/daemon/docker/tools/testdata/capture.sh": runs("capture"),
		"packages/daemon/docker/testdata/print.sh":         runs("print"),
		"packages/daemon/loadtest/cluster.sh":              runs("cluster"),
		"packages/daemon/docker/smoke_test.sh":             runs("smoke"),
		"packages/daemon/go.mod":                           "module github.com/sjawhar/legion/daemon\n\ngo 1.27.3\n\nrequire github.com/spf13/cobra v0.0.0\nreplace github.com/spf13/cobra => " + cobraDir + "\n",
		"packages/daemon/internal/clicmd/clicmd.go": `package clicmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

type Action func(args []string) int

func Runs(do Action) func(*cobra.Command, []string) error {
	return func(_ *cobra.Command, args []string) error {
		if code := do(args); code != 0 {
			return fmt.Errorf("exit %d", code)
		}
		return nil
	}
}

func Group(cmd *cobra.Command, children ...*cobra.Command) *cobra.Command {
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		_, _ = fmt.Fprint(os.Stderr, cmd.UsageString())
		return nil
	}
	cmd.AddCommand(children...)
	return cmd
}
`,
		"packages/daemon/internal/daemon/daemon.go":       "package daemon\n\nfunc Run() {}\n",
		"packages/daemon/internal/daemonapi/daemonapi.go": "package daemonapi\n\nfunc Status() {}\n",
		"packages/daemon/cmd/legion/main.go":              legion,
		"packages/daemon/cmd/legiond/main.go":             legiond,
	})
	const (
		cli     = "github.com/sjawhar/legion/daemon/cmd/legion"
		daemon  = "prog:packages/daemon/cmd/legiond"
		status  = "prog:legion status"
		start   = "prog:legion start"
		shim    = "prog:legion worker-shim"
		prePush = "prog:legion leak-check pre-push"
		gitChk  = "prog:legion git-check"
		jjChk   = "prog:legion jj-check"
		entryP  = "prog:legion entry"
		probeP  = "prog:legion probe"
	)
	t.Run("subcommand_is_its_own_program", func(t *testing.T) {
		reachWantPlaced(t, p, "github.com/sjawhar/legion/daemon/internal/daemon.Run", daemon)
		reachWantPlaced(t, p, "github.com/sjawhar/legion/daemon/internal/daemonapi.Status", status)
		reachWantPlaced(t, p, cli+".statusOnly", status)
		reachWantPlaced(t, p, cli+".launched", status)
		reachWantPlaced(t, p, cli+".startup", "prog:legion capture", "prog:legion cluster", entryP, gitChk, jjChk, prePush, "prog:legion print", probeP, "prog:legion smoke", start, status, shim)
		if program := p.program(status); program == nil || program.Kind != "legion-command" || program.Entry.Symbol != cli+".status" {
			t.Errorf("legion status program = %+v, want a legion-command entered at its action", program)
		}
	})
	t.Run("command_continues_the_startup", func(t *testing.T) {
		reachWantPlaced(t, p, "("+cli+".loudSpeaker).speak", "prog:legion capture")
		reachWantPlaced(t, p, "("+cli+".fileWriter).write", "prog:legion print")
		reachWantPlaced(t, p, cli+".handleInt", "prog:legion smoke")
	})
	t.Run("site_marks_per_command", func(t *testing.T) {
		line := reachLine(t, legion, `db.Exec("select 1")`)
		for _, id := range []string{"prog:legion capture", "prog:legion cluster", entryP, gitChk, jjChk, prePush, "prog:legion print", probeP, "prog:legion smoke", start, shim} {
			reachWantSites(t, p, cli+".record", id, line)
		}
		if mark, ok := p.Pruned[cli+".record"][status]; ok {
			t.Errorf("pruned[record][status] = %+v, want none: status passes a count it reads at run time", mark)
		}
	})
	t.Run("field_values_per_command", func(t *testing.T) {
		reachWantPlaced(t, p, cli+".shout")
		reachWantPruned(t, p, cli+".shout", probeP, status)
		reachWantPlaced(t, p, cli+".hush", probeP)
		reachWantPruned(t, p, cli+".hush", status)
		reachWantPlaced(t, p, cli+".chatter", probeP, status)
		reachWantPruned(t, p, cli+".chatter")
	})
	t.Run("usage_only_group_is_no_program", func(t *testing.T) {
		for _, id := range []string{"prog:legion", "prog:legion leak-check"} {
			if n := p.notProduction(id); n == nil || n.Why != reachGroupWhy {
				t.Errorf("not_production[%s] = %+v, want %q", id, n, reachGroupWhy)
			}
			if p.program(id) != nil {
				t.Errorf("%s is a program", id)
			}
		}
	})
	t.Run("started_by", func(t *testing.T) {
		buildLine := reachLine(t, dockerfile, "go build")
		for _, test := range []struct {
			id, startedBy, file string
			line                int
		}{
			{shim, "code", "packages/daemon/cmd/legiond/main.go", reachLine(t, legiond, "worker-shim")},
			{prePush, "code", "packages/daemon/docker/githooks/pre-push", 2},
			{daemon, "code", "packages/daemon/cmd/legion/main.go", reachLine(t, legion, `"legiond"`)},
			{status, "person", "packages/daemon/docker/worker.Dockerfile", buildLine},
			{start, "person", "packages/daemon/docker/worker.Dockerfile", buildLine},
			{gitChk, "code", "packages/daemon/docker/git", 3},
			{entryP, "code", "packages/daemon/docker/entry.sh", 2},
			{probeP, "code", "packages/daemon/docker/probe.sh", 3},
			{jjChk, "person", "packages/daemon/docker/worker.Dockerfile", buildLine},
		} {
			program := p.program(test.id)
			if program == nil {
				t.Errorf("%s is not a program; not_production = %+v", test.id, p.NotProduction)
				continue
			}
			got := program.Production
			if got.StartedBy != test.startedBy || got.File != test.file || got.Line != test.line || got.Why == "" {
				t.Errorf("%s production = %+v, want %s at %s:%d", test.id, got, test.startedBy, test.file, test.line)
			}
		}
		if got := p.program(daemon).Production.Also; !slices.ContainsFunc(got, func(s reachSite) bool {
			return s.File == "packages/daemon/docker/worker.Dockerfile" && s.Line == buildLine
		}) {
			t.Errorf("legiond's also = %+v, want its build line", got)
		}
	})
	t.Run("script_runs_only_with_proof", func(t *testing.T) {
		const docker = "packages/daemon/docker/worker.Dockerfile"
		for _, test := range []struct {
			id   string
			want []reachSite
		}{
			{gitChk, []reachSite{{File: docker, Line: reachLine(t, dockerfile, "docker/git ")}, {File: docker, Line: reachLine(t, dockerfile, "ENV HOME")}}},
			{prePush, []reachSite{{File: docker, Line: reachLine(t, dockerfile, "docker/githooks ")}, {File: "packages/daemon/docker/git", Line: 4}}},
			{entryP, []reachSite{{File: docker, Line: reachLine(t, dockerfile, "entry.sh /entry.sh")}, {File: docker, Line: reachLine(t, dockerfile, "ENTRYPOINT")}}},
			{probeP, []reachSite{{File: docker, Line: reachLine(t, dockerfile, "probe.sh /opt")}, {File: "packages/daemon/cmd/legiond/main.go", Line: reachLine(t, legiond, "probe.sh")}}},
		} {
			program := p.program(test.id)
			if program == nil {
				t.Errorf("%s is not a program", test.id)
				continue
			}
			for _, want := range test.want {
				if !slices.ContainsFunc(program.Production.Also, func(s reachSite) bool { return s.File == want.File && s.Line == want.Line }) {
					t.Errorf("%s also = %+v, want %s:%d", test.id, program.Production.Also, want.File, want.Line)
				}
			}
		}
	})
	for _, test := range []struct{ name, id string }{
		{"testdata_script_in_directory_copy", "prog:legion capture"},
		{"testdata_script_in_image_stage", "prog:legion print"},
		{"load_test_script", "prog:legion cluster"},
		{"test_named_script", "prog:legion smoke"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if program := p.program(test.id); program == nil || program.Production.StartedBy != "person" {
				t.Errorf("%s = %+v, want a person-run command no script starts", test.id, program)
			}
		})
	}
	t.Run("script_start_rows", func(t *testing.T) {
		reachWantStart(t, p, "packages/daemon/docker/git", 3, "legion git-check", "main:gitCheck", "thing:outside|path-shim:git")
		if row := reachWantStart(t, p, "packages/daemon/docker/git", 4, "git", "outside|git", "thing:outside|path-shim:git"); row.Kind != "" && row.Via[0].Waits {
			t.Errorf("exec git row waits; exec replaces the shell")
		}
		reachWantStart(t, p, "packages/daemon/docker/githooks/pre-push", 2, "legion leak-check pre-push", "main:prePush", "thing:outside|git")
		reachWantStart(t, p, "packages/daemon/docker/entry.sh", 2, "legion entry", "main:entry", "thing:outside|container-runtime")
		reachWantStart(t, p, "packages/daemon/docker/probe.sh", 3, "legion probe", "main:probe", "prog:packages/daemon/cmd/legiond")
		reachWantStart(t, p, "packages/daemon/docker/warm.sh", 2, "mkdir", "outside|mkdir", "prog:packages/daemon/cmd/legiond")
		reachWantStart(t, p, "packages/daemon/docker/warm.sh", 3, "", "open", "prog:packages/daemon/cmd/legiond")
		if rows := p.reachStartRowsAt("packages/daemon/docker/probe.sh", 2); len(rows) > 0 {
			t.Errorf("probe.sh's run of warm.sh starts %+v, want no row", rows)
		}
		reachWantStart(t, p, "packages/daemon/docker/hooks/post-checkout", 2, "mkdir", "outside|mkdir", "thing:outside|git")
		for _, quiet := range []string{"packages/daemon/docker/jj", "packages/daemon/docker/testdata/print.sh", "packages/daemon/loadtest/cluster.sh", "packages/daemon/docker/tools/testdata/capture.sh", "packages/daemon/docker/smoke_test.sh"} {
			if rows := p.reachStartRowsAt(quiet, 2); len(rows) > 0 {
				t.Errorf("%s starts %+v, want nothing: nothing running runs it, or it is a test file", quiet, rows)
			}
		}
		if rows := p.reachStartRowsAt("packages/daemon/docker/worker.Dockerfile", reachLine(t, dockerfile, "ENTRYPOINT")); len(rows) > 0 {
			t.Errorf("the ENTRYPOINT starts %+v, want no row: the shipped script it names is no program", rows)
		}
	})
}
