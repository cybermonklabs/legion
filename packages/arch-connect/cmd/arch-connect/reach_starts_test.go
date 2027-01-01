package main

import (
	"strings"
	"testing"
)

func (p reachPlacement) reachStartRowsAt(file string, line int) []reachStartRow {
	var rows []reachStartRow
	for _, row := range p.starts {
		if row.From[0].File == file && row.From[0].Line == line {
			rows = append(rows, row)
		}
	}
	return rows
}

func reachWantStart(t *testing.T, p reachPlacement, file string, line int, name, to, starter string) reachStartRow {
	t.Helper()
	for _, row := range p.reachStartRowsAt(file, line) {
		if row.Name != name {
			continue
		}
		ok := false
		switch got := row.To.(type) {
		case reachThing:
			ok = got.Thing == to
		case []end:
			ok = strings.HasPrefix(to, "main:") && len(got) == 1 && strings.HasSuffix(got[0].Symbol, strings.TrimPrefix(to, "main:"))
		case openEnd:
			ok = to == "open"
		}
		if ok && row.From[0].Starter == starter && row.Kind == "process" && row.Via[0].Role == "start" {
			return row
		}
	}
	t.Errorf("no start row at %s:%d naming %q to %s with starter %q; rows there: %+v", file, line, name, to, starter, p.reachStartRowsAt(file, line))
	return reachStartRow{}
}

// A production release job's run steps, and the repository scripts they run, start programs: an
// outside program, a main package through go run, a program through a wrapper or a script function
// that runs its arguments, and a program read at run time (open). Builtins start nothing. A
// released image's ENTRYPOINT starts its program; its CMD, then only arguments, starts nothing.
func TestReachStartsReleaseSteps(t *testing.T) {
	workflow := `name: release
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
      - run: |
          set -eu
          go run ./packages/envoy/cmd/grant --check
          if [ -n "$TAG" ]; then
            gh release upload "$TAG" out/x.tar
          fi
          timeout 5m curl -sf https://example.com
          .github/scripts/build.sh
          "$TOOL" --version
          echo done
      - run: 'gh auth status'
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: packages/envoy/Dockerfile
  test:
    runs-on: ubuntu-latest
    steps:
      - run: make lint
`
	script := "#!/bin/bash\nphase() { shift; \"$@\"; }\nphase build docker buildx build .\n"
	dockerfile := `FROM golang:1.27 AS build
WORKDIR /src/packages/envoy
COPY packages/envoy .
RUN go build -o /out/grant ./cmd/grant
FROM debian
COPY --from=build /out/grant /usr/local/bin/grant
ENTRYPOINT ["/usr/local/bin/grant"]
CMD ["serve"]
`
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml":     workflow,
		".github/scripts/build.sh":           script,
		"packages/envoy/Dockerfile":          dockerfile,
		"packages/envoy/go.mod":              reachEnvoyMod,
		"packages/envoy/cmd/grant/main.go":   "package main\n\nfunc main() {}\n",
		"packages/envoy/cmd/checker/main.go": "package main\n\nfunc main() {}\n",
	})
	const file, actions = ".github/workflows/release.yaml", "thing:outside|github-actions"
	goLine := reachLine(t, workflow, "go run")
	row := reachWantStart(t, p, file, goLine, "go", "outside|go", actions)
	if row.Kind != "" && (row.From[0].Col != strings.Index(strings.Split(workflow, "\n")[goLine-1], "go run")+1 || row.From[0].Expr != "go run ./packages/envoy/cmd/grant --check") {
		t.Errorf("go run row from = %+v, want the command's column and text", row.From[0])
	}
	reachWantStart(t, p, file, goLine, "grant", "main:cmd/grant.main", actions)
	lines := strings.Split(workflow, "\n")
	for _, marker := range []string{"gh release", "gh auth"} {
		n := reachLine(t, workflow, marker)
		if row := reachWantStart(t, p, file, n, "gh", "outside|gh", actions); row.Kind != "" && row.From[0].Col != strings.Index(lines[n-1], marker)+1 {
			t.Errorf("%s row column = %d, want %d", marker, row.From[0].Col, strings.Index(lines[n-1], marker)+1)
		}
	}
	reachWantStart(t, p, file, reachLine(t, workflow, "timeout 5m"), "timeout", "outside|timeout", actions)
	reachWantStart(t, p, file, reachLine(t, workflow, "timeout 5m"), "curl", "outside|curl", actions)
	reachWantStart(t, p, ".github/scripts/build.sh", 3, "docker", "outside|docker", actions)
	reachWantStart(t, p, file, reachLine(t, workflow, `"$TOOL"`), "", "open", actions)
	const image = "packages/envoy/Dockerfile"
	if row := reachWantStart(t, p, image, reachLine(t, dockerfile, "ENTRYPOINT"), "grant", "main:cmd/grant.main", "thing:outside|container-runtime"); row.Kind != "" && row.From[0].Expr != `ENTRYPOINT ["/usr/local/bin/grant"]` {
		t.Errorf("ENTRYPOINT row expr = %q, want the instruction", row.From[0].Expr)
	}
	for _, quiet := range []struct {
		file string
		line int
	}{
		{file, reachLine(t, workflow, "set -eu")},
		{file, reachLine(t, workflow, "echo done")},
		{file, reachLine(t, workflow, ".github/scripts/build.sh")},
		{file, reachLine(t, workflow, "make lint")},
		{".github/scripts/build.sh", 2},
		{image, reachLine(t, dockerfile, "CMD")},
	} {
		if rows := p.reachStartRowsAt(quiet.file, quiet.line); len(rows) > 0 {
			t.Errorf("%s:%d starts %+v, want no start (a builtin, a followed script, a test job, or a function's \"$@\")", quiet.file, quiet.line, rows)
		}
	}
}

// A command in a command or process substitution starts its program too, wherever the word stands
// (a command, an assignment, a declaration, a redirection, a test, a loop, a case or arithmetic). A
// step's program written $GITHUB_WORKSPACE/<path> is that script of the checkout, read for its own
// commands. A reusable workflow a shipping job calls is read as its own release workflow, and a
// composite action a step uses runs its steps, where $GITHUB_ACTION_PATH/<path> is a script of the
// action.
func TestReachStartsReleaseReach(t *testing.T) {
	workflow := `name: release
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
      - run: |
          tag=$(jq -r .tag plan.json)
          if [ "$(uname -m)" = x86_64 ]; then echo "$tag"; fi
          while read -r f; do echo "$f"; done < <(ls dist)
          [[ $(git rev-parse HEAD) == "$GITHUB_SHA" ]]
          export started=$(date +%s)
          for f in $(find dist -name '*.tgz'); do echo "$f"; done
          case "$(id -u)" in 0) echo root ;; esac
          (( $(nproc) > 2 )) && echo many
          "$GITHUB_WORKSPACE/.github/scripts/publish.sh" "$tag"
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: packages/envoy/Dockerfile
  worker:
    needs: build
    uses: ./.github/workflows/worker.yaml
    permissions:
      packages: write
`
	worker := `name: worker
on:
  workflow_call:
jobs:
  publish:
    runs-on: ubuntu-latest
    permissions:
      packages: write
    steps:
      - uses: actions/checkout@v5
      - uses: ./.github/actions/setup-tool
      - run: skopeo copy oci:a docker://b
  lint:
    runs-on: ubuntu-latest
    steps:
      - run: shellcheck x.sh
`
	action := `name: setup-tool
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        curl -fsSL https://example.com/tool.tgz -o tool.tgz
        "$GITHUB_ACTION_PATH/install.sh" tool.tgz
`
	dockerfile := `FROM golang:1.27 AS build
WORKDIR /src/packages/envoy
COPY packages/envoy .
RUN go build -o /out/grant ./cmd/grant
FROM debian
COPY --from=build /out/grant /usr/local/bin/grant
COPY packages/envoy/entry.sh /usr/local/bin/entry.sh
ENTRYPOINT /usr/local/bin/entry.sh --name "$(hostname)"
`
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml":        workflow,
		".github/workflows/worker.yaml":         worker,
		".github/actions/setup-tool/action.yml": action,
		".github/actions/setup-tool/install.sh": "#!/bin/sh\ninstall -m 0755 tool /usr/local/bin/tool\n",
		".github/scripts/publish.sh":            "#!/bin/sh\noras push \"$1\"\n",
		"packages/envoy/Dockerfile":             dockerfile,
		"packages/envoy/entry.sh":               "#!/bin/sh\nexec /usr/local/bin/grant \"$@\"\n",
		"packages/envoy/go.mod":                 reachEnvoyMod,
		"packages/envoy/cmd/grant/main.go":      "package main\n\nfunc main() {}\n",
		"packages/envoy/cmd/checker/main.go":    "package main\n\nfunc main() {}\n",
	})
	const file, actions = ".github/workflows/release.yaml", "thing:outside|github-actions"
	lines := strings.Split(workflow, "\n")
	for _, want := range []struct{ marker, name string }{{"jq -r", "jq"}, {"uname -m", "uname"}, {"ls dist", "ls"},
		{"git rev-parse", "git"}, {"date +%s", "date"}, {"find dist", "find"}, {"id -u", "id"}, {"nproc", "nproc"}} {
		n := reachLine(t, workflow, want.marker)
		if row := reachWantStart(t, p, file, n, want.name, "outside|"+want.name, actions); row.Kind != "" && row.From[0].Col != strings.Index(lines[n-1], want.marker)+1 {
			t.Errorf("%s row column = %d, want %d", want.name, row.From[0].Col, strings.Index(lines[n-1], want.marker)+1)
		}
	}
	reachWantStart(t, p, ".github/scripts/publish.sh", 2, "oras", "outside|oras", actions)
	const workerFile, actionFile = ".github/workflows/worker.yaml", ".github/actions/setup-tool/action.yml"
	reachWantStart(t, p, workerFile, reachLine(t, worker, "skopeo"), "skopeo", "outside|skopeo", actions)
	row := reachWantStart(t, p, actionFile, reachLine(t, action, "curl"), "curl", "outside|curl", actions)
	if want := strings.Index(strings.Split(action, "\n")[reachLine(t, action, "curl")-1], "curl") + 1; row.Kind != "" && (row.From[0].Col != want || !strings.Contains(row.Via[0].How, "uses .github/actions/setup-tool ("+workerFile+":")) {
		t.Errorf("curl row = %+v %+v, want column %d and the step that uses the action", row.From[0], row.Via[0], want)
	}
	reachWantStart(t, p, ".github/actions/setup-tool/install.sh", 2, "install", "outside|install", actions)
	const image, runtime = "packages/envoy/Dockerfile", "thing:outside|container-runtime"
	reachWantStart(t, p, "packages/envoy/entry.sh", 2, "grant", "main:cmd/grant.main", runtime)
	reachWantStart(t, p, image, reachLine(t, dockerfile, "ENTRYPOINT"), "hostname", "outside|hostname", runtime)
	for _, quiet := range []struct {
		file string
		line int
	}{
		{file, reachLine(t, workflow, "publish.sh")},
		{workerFile, reachLine(t, worker, "shellcheck")},
		{actionFile, reachLine(t, action, "install.sh")},
	} {
		if rows := p.reachStartRowsAt(quiet.file, quiet.line); len(rows) > 0 {
			t.Errorf("%s:%d starts %+v, want no start (a followed script, or a job that ships nothing)", quiet.file, quiet.line, rows)
		}
	}
}

// A call of a shell function starts no program of its name: a function the script declares later,
// or one a repository file it sources declares (by a path, an anchor, or its own directory). A
// function that hands "$@" on, through another function that shifts and runs it inside an if,
// starts the program its caller names. A repository script a followed script runs, directly,
// through a wrapper or as bash's operand, is followed in turn: its commands are rows, and its own
// path is no program (bash keeps its row).
func TestReachStartsShellFunctions(t *testing.T) {
	workflow := `name: release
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
      - uses: ./.github/actions/setup-tool
      - run: |
          source .github/scripts/ci.sh
          ci_fetch plan.json
          "$GITHUB_WORKSPACE/.github/scripts/publish.sh" v1
`
	action := `name: setup-tool
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        . "$GITHUB_ACTION_PATH/../../scripts/ci.sh"
        ci_fetch tool.tgz
`
	publish := `#!/bin/bash
pass() { wait_reset "$@"; }
pass true
source "$(dirname -- "${BASH_SOURCE[0]}")/lib.sh"
pass gh auth status
helper() { later "$1"; }
oras push "$1"
wait_reset gh release upload "$1" x.tgz
no_args
image=$(.github/scripts/paths.sh image)
timeout 60 .github/scripts/paths.sh check
bash tools/archive.sh out
later() { echo "$1"; }
`
	lib := `#!/bin/bash
run_shimmed() {
  local dir=$1
  shift
  if [ -x "$dir/gh" ]; then
    PATH="$dir:$PATH" "$@"
  else
    "$@"
  fi
}
wait_reset() {
  dir=$(mktemp -d) || return 1
  run_shimmed "$dir" "$@" || status=$?
}
no_args() { curl -s https://example.com; }
`
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml":        workflow,
		".github/actions/setup-tool/action.yml": action,
		".github/scripts/ci.sh":                 "ci_fetch() { curl -fsSL \"$1\" -o \"$1\"; }\n",
		".github/scripts/publish.sh":            publish,
		".github/scripts/lib.sh":                lib,
		".github/scripts/paths.sh":              "#!/bin/sh\ngit rev-parse --show-toplevel\n",
		"tools/archive.sh":                      "#!/bin/sh\ntar -cf \"$1.tar\" .\n",
		"packages/envoy/go.mod":                 reachEnvoyMod,
		"packages/envoy/cmd/checker/main.go":    "package main\n\nfunc main() {}\n",
	})
	const file, actions, script = ".github/workflows/release.yaml", "thing:outside|github-actions", ".github/scripts/publish.sh"
	reachWantStart(t, p, script, reachLine(t, publish, "oras"), "oras", "outside|oras", actions)
	reachWantStart(t, p, script, reachLine(t, publish, "wait_reset gh"), "gh", "outside|gh", actions)
	reachWantStart(t, p, script, reachLine(t, publish, "pass gh"), "gh", "outside|gh", actions)
	reachWantStart(t, p, ".github/scripts/paths.sh", 2, "git", "outside|git", actions)
	reachWantStart(t, p, script, reachLine(t, publish, "timeout 60"), "timeout", "outside|timeout", actions)
	reachWantStart(t, p, script, reachLine(t, publish, "bash tools"), "bash", "outside|bash", actions)
	reachWantStart(t, p, "tools/archive.sh", 2, "tar", "outside|tar", actions)
	for _, quiet := range []struct {
		file string
		line int
	}{
		{file, reachLine(t, workflow, "ci_fetch")},
		{".github/actions/setup-tool/action.yml", reachLine(t, action, "ci_fetch")},
		{script, reachLine(t, publish, "helper()")},
		{script, reachLine(t, publish, "no_args")},
		{script, reachLine(t, publish, "image=$(")},
	} {
		if rows := p.reachStartRowsAt(quiet.file, quiet.line); len(rows) > 0 {
			t.Errorf("%s:%d starts %+v, want no start (a shell function, or a followed script)", quiet.file, quiet.line, rows)
		}
	}
	for _, row := range p.reachStartRowsAt(script, reachLine(t, publish, "timeout 60")) {
		if row.Name != "timeout" {
			t.Errorf("timeout line starts %+v, want only timeout (paths.sh is followed)", row)
		}
	}
}

// A shell script Go code hands to sh -c, built from constants, fmt.Sprintf with a constant format,
// a local variable's += and a function's single return, starts each program it names, from the line
// that writes the command; a piece known only at run time is open. A quoting helper reached through
// several calls and variables keeps both its quotes.
func TestReachStartsGoShellScripts(t *testing.T) {
	source := "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"os/exec\"\n\t\"strings\"\n)\n\nconst header = \"set -eu\\n\"\n\n" +
		"func quote(v string) string { return \"'\" + strings.ReplaceAll(v, \"'\", `'\\''`) + \"'\" }\n\n" +
		"func block(dir string, wait int) string {\n\td := quote(dir)\n\treturn fmt.Sprintf(`(\n  mkdir -p -- %s\n  /usr/bin/flock -w %d -- \"$cache\" /usr/local/bin/npm ci --omit=dev\n) 1>&2\n`, d, wait)\n}\n\n" +
		"func script(dir, tool string) string {\n\ts := header\n\ts += block(dir, 30)\n\ts += tool + \" --check\\n\"\n\treturn s + \"exec \\\"$@\\\"\\n\"\n}\n\n" +
		"func main() {\n\t_ = exec.Command(\"/bin/sh\", \"-c\", script(\"/tmp/x\", os.Getenv(\"TOOL\")), \"start\").Run()\n}\n"
	p := reachPlace(t, map[string]string{
		"packages/envoy/go.mod":               reachEnvoyMod,
		"packages/envoy/cmd/listener/main.go": source,
	})
	const file = "packages/envoy/cmd/listener/main.go"
	flock := reachLine(t, source, "/usr/bin/flock")
	for _, want := range []struct {
		line     int
		name, to string
	}{
		{reachLine(t, source, "mkdir -p"), "mkdir", "outside|mkdir"},
		{flock, "flock", "outside|flock"},
		{flock, "npm", "outside|npm"},
		{reachLine(t, source, `os.Getenv("TOOL")`), "", "open"},
	} {
		row := reachWantStart(t, p, file, want.line, want.name, want.to, "")
		if row.Kind != "" && row.From[0].Symbol != "github.com/sjawhar/envoy/cmd/listener.main" {
			t.Errorf("%s row symbol = %q, want the function that hands the script to sh -c", want.name, row.From[0].Symbol)
		}
		if want.to == "open" && row.Kind != "" && !strings.Contains(row.Via[0].Open, `os.Getenv("TOOL")`) {
			t.Errorf("open row = %+v, want the run-time Go value named", row.Via[0])
		}
	}
	if rows := p.reachStartRowsAt(file, reachLine(t, source, "const header")); len(rows) > 0 {
		t.Errorf("set -eu starts %+v, want nothing (a builtin)", rows)
	}
}

// A script constant joined with + from string literals and other constants, of its own package or
// an imported one, starts each program from the line of the literal that writes the command.
func TestReachStartsGoShellConstants(t *testing.T) {
	probe := strings.ReplaceAll(`package main

import (
	"os/exec"

	"github.com/sjawhar/envoy/internal/paths"
)

const tokenFile = "/run/token"

const startup = BQmkdir -p /tmp/a
if [ -f 'BQ + tokenFile + BQ' ]; then
  cat 'BQ + paths.Token + BQ'
fiBQ

func probe() {
	_ = exec.Command("/bin/sh", "-c", startup).Run()
}

func main() { probe() }
`, "BQ", "`")
	p := reachPlace(t, map[string]string{
		"packages/envoy/go.mod":                 reachEnvoyMod,
		"packages/envoy/cmd/listener/main.go":   probe,
		"packages/envoy/internal/paths/path.go": "package paths\n\nconst Token = \"/run/other\"\n",
	})
	const file, symbol = "packages/envoy/cmd/listener/main.go", "github.com/sjawhar/envoy/cmd/listener.probe"
	lines := strings.Split(probe, "\n")
	for _, want := range []struct{ marker, name string }{{"mkdir -p", "mkdir"}, {"  cat '", "cat"}} {
		n := reachLine(t, probe, want.marker)
		row := reachWantStart(t, p, file, n, want.name, "outside|"+want.name, "")
		if row.Kind != "" && (row.From[0].Symbol != symbol || row.From[0].Col != strings.Index(lines[n-1], want.name)+1) {
			t.Errorf("%s row from = %+v, want %s at column %d", want.name, row.From[0], symbol, strings.Index(lines[n-1], want.name)+1)
		}
	}
	if row := reachWantStart(t, p, file, reachLine(t, probe, "  cat '"), "cat", "outside|cat", ""); row.Kind != "" && row.From[0].Expr != "cat '/run/other'" {
		t.Errorf("cat row expr = %q, want the imported constant's value", row.From[0].Expr)
	}
}
