#!/usr/bin/env bash
# Tests for `check-test-reach.sh`: a fixture repository that passes, and one fixture for each kind
# of finding - a `_test.go` file with a tag no job passes, a test one `-skip` leaves out, a Go test
# and a Bun test that skip on a variable no job sets, a helper that skips on the variable its
# parameter names, read at each call, and on the variable a field of a caller's struct literal
# names, an assertion that runs only when such a variable is set, a
# script with no tool line that no job runs, and a scheduled step - each of which must fail and
# name its file; a script reached through a step's env: array handed to bun run, and through a
# path pattern a harness names and sources, each with the forms that reach nothing; and the
# registry's classes, each held to a gate. Then the fixtures of the forms
# the layout of matrix jobs writes, each named in its checks: a go test in a matrix value, in a
# script, in a composite action and in a called workflow's input, read as runs; a $GITHUB_ENV
# write of an action's step, read by that action's later steps and the job's; gotestsum's `-skip`
# and `-tags` after its `--`; a legs job's step, read as running every package its job's legs list
# (a split one whole), and a package no leg of its job lists;
# workflows no merge waits for (run on a pull request only when their files change, schedule-only,
# workflow_dispatch-only, a called workflow) with a test, a preload or a repeat count, and a
# spec-results go test step whose spec go checks a required job covers, does not, or names no
# package of; release
# steps listed, unlisted, and reading nothing their job built; race-impossible tests, a module or
# an excluded package no step runs, and constraints and file names no test step's platform meets;
# a tool's runs lines, reached through a step's `exec timeout …` too, and a script its source
# names, and one it only reads as a key (`"typecheck" in scripts`, `scripts["typecheck"]`) beside
# the same name in a run, in an array and in a longer operand of `in`; the not-a-test line on a
# harness, a proof and a script that cancels runs; and a `cd` inside a subshell, which moves no
# command after the subshell, and inside a group, which does, for a unittest module, a `bun test`
# and the path of a script.
#
# Each case builds a miniature repository under a temporary directory and symlinks into it the
# real script and the modules it imports, the step reader go_test_steps.py, the readings it
# imports (audited_scripts.py), go_build_tags.py, the reader of a workflow's events
# (workflow_paths.py) and the module that names the Bun test wrapper (bun_test_record.py),
# so the code under test is the code CI runs: the script resolves its root from its own path
# (`cd "$(dirname "$0")/../.."`), which the symlink puts at the fixture root. A fixture is no git
# checkout, so the search walks it.
#
# No case runs the search over this repository's own tree: ci.yaml's test-reach job does
# ("Check every test reaches a job ci-ok needs").
#
# Run from anywhere: .github/scripts/check-test-reach.test.sh
# CI runs it in ci-job-test.yaml's test job.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: a tree that passes. Echoes the fixture root.
#   - the ci-ok job of ci.yaml needs `lint`, which runs the search, `go`, which runs the Go module's
#     tests (its unit step over ./..., and its tagged step with the `live` tag and FIXTURE_DSN),
#     and `bun`, which runs the Bun package's tests with FIXTURE_FLAG;
#   - live_test.go skips without FIXTURE_DSN, a `set` row naming `go`, and flag.test.ts skips
#     without FIXTURE_FLAG, a `selector` row naming `bun`.
# A repeated name is refused, since two cases sharing a tree would share their edits.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/packages/envoy/unit" \
    "$root/packages/envoy/live" "$root/packages/web" "$root/scripts"
  for linked in check-test-reach.sh go_test_steps.py audited_scripts.py go_build_tags.py workflow_paths.py \
    bun_test_record.py; do
    ln -s "$script_dir/$linked" "$root/.github/scripts/$linked"
  done
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request, merge_group]
jobs:
  lint:
    runs-on: ubuntu-24.04
    steps:
      - name: Check every test reaches a job ci-ok needs
        run: .github/scripts/check-test-reach.sh
  go:
    runs-on: ubuntu-24.04
    steps:
      - name: Unit test
        run: go test -v -count=1 ./...
        working-directory: packages/envoy
      - name: Live test
        run: go test -v -count=1 -tags live ./live/
        working-directory: packages/envoy
        env:
          FIXTURE_DSN: postgres://fixture
  bun:
    runs-on: ubuntu-24.04
    steps:
      - name: Bun tests
        run: bun test
        working-directory: packages/web
        env:
          FIXTURE_FLAG: "1"
  ci-ok:
    needs: [lint, go, bun]
    if: ${{ always() }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo judged
YAML
  printf 'module example.com/envoy\n\ngo 1.27\n' > "$root/packages/envoy/go.mod"
  cat > "$root/packages/envoy/unit/unit_test.go" <<'GO'
package unit

import "testing"

func TestUnit(t *testing.T) {
	if 1+1 != 2 {
		t.Fatal("arithmetic")
	}
}
GO
  cat > "$root/packages/envoy/live/live_test.go" <<'GO'
//go:build live

package live

import (
	"os"
	"testing"
)

func TestLive(t *testing.T) {
	if os.Getenv("FIXTURE_DSN") == "" {
		t.Skip("FIXTURE_DSN names no server")
	}
}
GO
  printf '{ "name": "web", "scripts": { "test": "bun test" } }\n' > "$root/packages/web/package.json"
  cat > "$root/packages/web/flag.test.ts" <<'TS'
import { expect, test } from "bun:test";

test.skipIf(process.env.FIXTURE_FLAG !== "1")("the flagged row", () => {
  expect(1).toBe(1);
});
TS
  cat > "$root/.github/test-variables.yaml" <<'YAML'
variables:
  FIXTURE_DSN:
    class: set
    jobs: [go]
    why: The server the live test reads, which the go job's live step names.
  FIXTURE_FLAG:
    class: selector
    jobs: [bun]
    why: Selects the flagged row, which the bun job runs.
YAML
  printf 'checks: []\n' > "$root/.github/release-checks.yaml"
  echo "$root"
}

# required_job <root> <job id> <the job's body, indented four spaces>: one more job of ci.yaml,
# which ci-ok needs.
required_job() {
  local root=$1 job=$2 body=$3
  printf '  %s:\n%s\n' "$job" "$body" >> "$root/.github/workflows/ci.yaml"
  sed -i "s|^    needs: \[\(.*\)\]\$|    needs: [\1, $job]|" "$root/.github/workflows/ci.yaml"
}

# unit_only <root>: the go job's unit step runs the unit and live packages alone, so a package the
# case adds is run only by the steps the case gives it.
unit_only() {
  sed -i 's|        run: go test -v -count=1 ./...|        run: go test -v -count=1 ./unit/ ./live/|' "$1/.github/workflows/ci.yaml"
}

# go_test_file <path> <package> <constraint or ""> <test name…>: a test file of empty tests.
go_test_file() {
  local path=$1 package=$2 constraint=$3
  shift 3
  mkdir -p "$(dirname "$path")"
  {
    [ -z "$constraint" ] || printf '//go:build %s\n\n' "$constraint"
    printf 'package %s\n\nimport "testing"\n' "$package"
    for name in "$@"; do
      printf '\nfunc %s(t *testing.T) {}\n' "$name"
    done
  } > "$path"
}

# run_check <root>: runs the search, setting `out` to its combined output and `status` to its exit
# code. Not a subshell, so both survive the call.
run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-test-reach.sh" 2>&1)
  status=$?
  set -e
}

# passes <description>: the last run exited 0, and its output is shown only where it did not.
passes() {
  if [ "$status" -eq 0 ]; then
    check "$1" true
  else
    check "$1 (exit $status): $out" false
  fi
}

# row <root> <variable> <line…>: one more row of the registry.
row() {
  local root=$1 variable=$2
  shift 2
  printf '  %s:\n' "$variable" >> "$root/.github/test-variables.yaml"
  printf '    %s\n' "$@" >> "$root/.github/test-variables.yaml"
}

echo "case: a tree where every test reaches a job ci-ok needs"
root=$(fixture clean)
run_check "$root"
passes "exits 0"
check "says so" "$(contains "$out" 'every test reaches a job ci-ok needs')"

echo "case: 1 - a build tag no required step passes"
root=$(fixture tag)
go_test_file "$root/packages/envoy/unit/nightly_test.go" unit nightly TestNightly
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, its line and the tag" "$(contains "$out" '^check-test-reach: tag: packages/envoy/unit/nightly_test.go:1: nightly: ')"

root=$(fixture tag-platform)
go_test_file "$root/packages/envoy/unit/linux_test.go" unit 'linux && !race' TestOnLinux
run_check "$root"
passes "a constraint that selects a platform passes"

echo "case: 2 - a test one step's -skip leaves out and no other step runs"
root=$(fixture skip)
cat >> "$root/packages/envoy/unit/unit_test.go" <<'GO'

func TestSkipped(t *testing.T) {}
GO
sed -i "s|        run: go test -v -count=1 ./...|        run: go test -v -count=1 -skip '^(TestSkipped)\$' ./...|" "$root/.github/workflows/ci.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the test and the step" \
  "$(contains "$out" "^check-test-reach: skip: packages/envoy/unit/unit_test.go:11: TestSkipped: .*'s go / Unit test skips it")"

root=$(fixture skip-run-elsewhere)
cat >> "$root/packages/envoy/unit/unit_test.go" <<'GO'

func TestSkipped(t *testing.T) {}
GO
sed -i "s|        run: go test -v -count=1 ./...|        run: go test -v -count=1 -skip '^(TestSkipped)\$' ./...|" "$root/.github/workflows/ci.yaml"
required_job "$root" go-skipped '    runs-on: ubuntu-24.04
    steps:
      - name: The skipped test
        run: go test -v -count=1 -run '"'"'^(TestSkipped)$'"'"' ./unit/
        working-directory: packages/envoy'
run_check "$root"
passes "a skipped test another required step runs passes"

echo "case: 3 - a Go test that skips on a variable no job sets"
root=$(fixture go-variable)
cat > "$root/packages/envoy/unit/unset_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestNeedsAServer(t *testing.T) {
	server := os.Getenv("FIXTURE_SERVER")
	if server == "" {
		t.Skip("FIXTURE_SERVER names no server")
	}
}
GO
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/unset_test.go:10: FIXTURE_SERVER: TestNeedsAServer gates on it and no row')"

row "$root" FIXTURE_SERVER 'class: set' 'jobs: [go]' 'why: Names a server.'
run_check "$root"
check "a set row naming a job that does not set it fails" "$(is "$status" 1)"
check "names the row and the job" "$(contains "$out" 'test-variables.yaml:[0-9]*: FIXTURE_SERVER: its row names go, which does not set it')"
check "and the gate its class does not hold for" \
  "$(contains "$out" 'unset_test.go:10: FIXTURE_SERVER: its row.s class is set, and no job it names (go) runs TestNeedsAServer with it set')"

echo "case: 3 - a helper that gates on its parameter, read at each call, beside a constant of that name"
root=$(fixture helper-parameter)
cat > "$root/packages/envoy/unit/helper_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func envOrSkip(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Skipf("%s is not set", name)
	}
	return v
}

func TestNeedsAProject(t *testing.T) {
	_ = envOrSkip(t, "FIXTURE_PROJECT")
}

func TestNamesAKey(t *testing.T) {
	const name = "fixture/a-key"
	_ = name
}
GO
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the call's line and the variable the call hands the helper" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/helper_test.go:18: FIXTURE_PROJECT: TestNeedsAProject gates on it and no row')"
check "and not the constant that shares the parameter's name" "$(is "$(contains "$out" 'fixture/a-key')" false)"

echo "case: 3 - a helper that gates on a field of a struct literal, read through each caller's literal"
root=$(fixture helper-struct-field)
cat > "$root/packages/envoy/unit/field_helper_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

const projectKeyEnv = "FIXTURE_PROJECT_KEY"

type proof struct {
	keyEnv string
	other  string
}

func startProof(t *testing.T, p proof) {
	t.Helper()
	if os.Getenv(p.keyEnv) == "" {
		t.Skipf("%s is not set", p.keyEnv)
	}
}

func TestNeedsAKey(t *testing.T) {
	startProof(t, proof{keyEnv: projectKeyEnv, other: "ignored"})
}
GO
run_check "$root"
check "helper-struct-field: fails" "$(is "$status" 1)"
check "helper-struct-field: names the call's line and the variable the literal's field holds" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/field_helper_test.go:[0-9]*: FIXTURE_PROJECT_KEY: TestNeedsAKey gates on it and no row')"

# The must-keep control: a field set from a value the search cannot read reports nothing false.
root=$(fixture helper-struct-field-unread)
cat > "$root/packages/envoy/unit/field_helper_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

type proof struct {
	keyEnv string
}

func pickKeyEnv() string { return "FIXTURE_PICKED" }

func startProof(t *testing.T, p proof) {
	t.Helper()
	if os.Getenv(p.keyEnv) == "" {
		t.Skip("no key")
	}
}

func TestPicksAKey(t *testing.T) {
	startProof(t, proof{keyEnv: pickKeyEnv()})
}
GO
run_check "$root"
passes "helper-struct-field-unread: a field set from a value the search cannot read reports nothing false"

echo "case: 3 - a Bun test that skips on a variable no job sets"
root=$(fixture bun-variable)
cat > "$root/packages/web/unset.test.ts" <<'TS'
import { expect, test } from "bun:test";

const live = process.env["FIXTURE_LIVE"];

test.skipIf(live === undefined)("the live row", () => {
  expect(live).toBeDefined();
});
TS
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/web/unset.test.ts:5: FIXTURE_LIVE: ')"

echo "case: 3 - a file a step's bun test runs by its path, whatever its name"
root=$(fixture bun-path)
mkdir -p "$root/packages/web/test"
cat > "$root/packages/web/test/rig.ts" <<'TS'
import { expect, test } from "bun:test";

const rig = process.env["FIXTURE_RIG"];

test.skipIf(rig === undefined)("the rig's row", () => {
  expect(rig).toBeDefined();
});
TS
required_job "$root" rig '    runs-on: ubuntu-24.04
    steps:
      - name: The rig
        run: bun test ./test/rig.ts
        working-directory: packages/web'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file the step runs by its path, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/web/test/rig.ts:5: FIXTURE_RIG: ')"

echo "case: 3 - an assertion that runs only when such a variable is set"
root=$(fixture assertion)
cat > "$root/packages/envoy/unit/measure_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
	"time"
)

func TestDrainsInTime(t *testing.T) {
	started := time.Now()
	elapsed := time.Since(started)
	if os.Getenv("FIXTURE_MEASURE") == "1" && elapsed > time.Second {
		t.Errorf("drained in %s, want under a second", elapsed)
	}
}
GO
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/measure_test.go:12: FIXTURE_MEASURE: TestDrainsInTime gates on it')"

root=$(fixture environment-check)
cat > "$root/packages/envoy/unit/leak_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestNothingLeaksTheVariable(t *testing.T) {
	if _, set := os.LookupEnv("FIXTURE_LEAK"); set {
		t.Fatal("FIXTURE_LEAK is set")
	}
}
GO
run_check "$root"
passes "an if that is itself an assertion about the environment is no gate"

echo "case: 3 - a comparison of one read with a value the test holds asserts on that value, unless it joins another term or skips"
root=$(fixture value-comparison)
cat > "$root/packages/envoy/unit/path_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

type command struct {
	Env map[string]string
}

func TestHandsOnThePath(t *testing.T) {
	c := command{Env: map[string]string{"PATH": "/usr/bin:/bin"}}
	if c.Env["PATH"] != os.Getenv("PATH") {
		t.Fatal(c.Env["PATH"])
	}
}
GO
run_check "$root"
passes "value-comparison: a comparison of one read with a value the test holds, whose branch only asserts, is no gate"
cat > "$root/packages/envoy/unit/joined_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
	"time"
)

func TestDrainsInTimeWhereMeasured(t *testing.T) {
	started := time.Now()
	elapsed := time.Since(started)
	if os.Getenv("FIXTURE_X") == "1" && elapsed > time.Second {
		t.Errorf("drained in %s, want under a second", elapsed)
	}
}
GO
cat > "$root/packages/envoy/unit/skipped_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestSkipsWhereUnlike(t *testing.T) {
	want := "on"
	if os.Getenv("FIXTURE_Y") != want {
		t.Skip("FIXTURE_Y is not " + want)
	}
}
GO
run_check "$root"
check "value-comparison: a read joined with another term by && and a comparison whose branch skips fail" "$(is "$status" 1)"
check "value-comparison: names the comparison joined by && by its file, line, variable and test" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/joined_test.go:12: FIXTURE_X: TestDrainsInTimeWhereMeasured gates on it')"
check "value-comparison: names the comparison whose branch skips by its file, line, variable and test" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/skipped_test.go:10: FIXTURE_Y: TestSkipsWhereUnlike gates on it')"
check "value-comparison: and not the comparison whose branch only asserts" "$(is "$(contains "$out" 'path_test.go')" false)"

echo "case: 3 - a read of a variable its package's TestMain sets for the whole test process"
root=$(fixture test-main-setting)
cat > "$root/packages/envoy/unit/own_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestReadsWhatItsTestMainSet(t *testing.T) {
	if os.Getenv("FIXTURE_OWN") == "" {
		t.Skip("FIXTURE_OWN is unset, though its package's TestMain sets it")
	}
}
GO
run_check "$root"
check "with no TestMain setting it, the read is a gate" "$(is "$status" 1)"
check "names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/own_test.go:9: FIXTURE_OWN: TestReadsWhatItsTestMainSet gates on it')"
cat > "$root/packages/envoy/unit/main_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if err := os.Setenv("FIXTURE_OWN", "from-main"); err != nil {
		os.Exit(1)
	}
	os.Exit(m.Run())
}
GO
run_check "$root"
passes "once its package's TestMain sets it, the read is no gate"

echo "case: 3 - a message that names the variable and its value hides no gate, and a child's entry does"
root=$(fixture child-entry)
cat > "$root/packages/envoy/unit/switch_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

const switchEnv = "FIXTURE_SWITCH"

func TestRunsOnlyWhereSwitched(t *testing.T) {
	if os.Getenv(switchEnv) != "1" {
		t.Skip("runs only where " + switchEnv + "=1: it reads this machine's own memory")
	}
}
GO
run_check "$root"
check "a skip message that spells NAME=1 leaves the read a gate" "$(is "$status" 1)"
check "names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/switch_test.go:11: FIXTURE_SWITCH: TestRunsOnlyWhereSwitched gates on it and no row')"
cat > "$root/packages/envoy/unit/child_test.go" <<'GO'
package unit

import (
	"os"
	"os/exec"
	"testing"
)

func TestStartsItsChild(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestRunsOnlyWhereSwitched$")
	command.Env = append(os.Environ(), switchEnv+"=1")
	_ = command
}
GO
run_check "$root"
passes "once a test of the package hands a child NAME=1, the read is the child's, no gate"

echo "case: 3 - the other classes, each held to its gate"
root=$(fixture prerequisite)
cat > "$root/packages/envoy/unit/prerequisite_test.go" <<'GO'
package unit

import (
	"os"
	"testing"

	"example.com/envoy/testprereq"
)

func TestNeedsATool(t *testing.T) {
	testprereq.Require(t, os.Getenv("FIXTURE_TOOL") != "", "go", "FIXTURE_TOOL names no tool")
}

func TestSkipsOnATool(t *testing.T) {
	if os.Getenv("FIXTURE_TOOL") == "" {
		t.Skip("FIXTURE_TOOL names no tool")
	}
}
GO
row "$root" FIXTURE_TOOL 'class: prerequisite' 'why: A tool the test needs.'
run_check "$root"
check "a prerequisite row holds for the gate that calls testprereq.Require, and not for a bare skip" "$(is "$status" 1)"
check "names only the bare skip" "$(contains "$out" 'prerequisite_test.go:15: FIXTURE_TOOL: its row.s class is prerequisite, and this gate neither')"
check "and not the call" "$(is "$(contains "$out" 'prerequisite_test.go:11:')" false)"

# The module's own testprereq.Require, whose `if present { return }` ends before its t.Fatalf: a
# call of it is the prerequisite gate alone, and not also a call that hands its condition to a
# function that ends before an assertion on it. The read goes through another package's constant,
# as the Dispatch API's fork-point test reads testbaseline.Variable. The negative control is the
# search with testprereq.Require read as such a function too, which names the call as a gate that
# calls no testprereq.Require.
root=$(fixture prerequisite-module)
mkdir -p "$root/packages/envoy/testprereq" "$root/packages/envoy/baseline"
cat > "$root/packages/envoy/testprereq/testprereq.go" <<'GO'
package testprereq

import (
	"fmt"
	"testing"
)

func Require(t testing.TB, present bool, job, format string, args ...any) {
	t.Helper()
	if present {
		return
	}
	t.Fatalf("a prerequisite that ci.yaml's %s job must give is missing: %s", job, fmt.Sprintf(format, args...))
}
GO
printf 'package baseline\n\nconst Variable = "FIXTURE_BASE"\n' > "$root/packages/envoy/baseline/baseline.go"
cat > "$root/packages/envoy/unit/base_test.go" <<'GO'
package unit

import (
	"os"
	"strings"
	"testing"

	"example.com/envoy/baseline"
	"example.com/envoy/testprereq"
)

func TestNeedsTheBase(t *testing.T) {
	testprereq.Require(t, strings.TrimSpace(os.Getenv(baseline.Variable)) != "", "go", "%s names no base", baseline.Variable)
}
GO
row "$root" FIXTURE_BASE 'class: prerequisite' 'why: The base the test reads.'
run_check "$root"
passes "a call of the module's own testprereq.Require is the prerequisite gate alone, through another package's constant"

root=$(fixture tool)
cat > "$root/packages/envoy/unit/bench_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func BenchmarkTheCorpus(b *testing.B) {
	if os.Getenv("FIXTURE_CORPUS") == "" {
		b.Skip("FIXTURE_CORPUS names no corpus")
	}
}
GO
row "$root" FIXTURE_CORPUS 'class: tool' 'why: The corpus the benchmark reads.'
run_check "$root"
passes "a tool row holds for a gate in a Benchmark"

root=$(fixture opt-out)
cat > "$root/packages/envoy/unit/optout_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestWithContainers(t *testing.T) {
	if os.Getenv("FIXTURE_NO_CONTAINERS") == "1" {
		t.Skip("this box runs no containers")
	}
}
GO
row "$root" FIXTURE_NO_CONTAINERS 'class: opt-out' 'why: A box without containers opts out.'
run_check "$root"
passes "an opt-out row holds where no step that runs the test sets it"
sed -i 's|        run: go test -v -count=1 ./...|        run: FIXTURE_NO_CONTAINERS=1 go test -v -count=1 ./...|' "$root/.github/workflows/ci.yaml"
run_check "$root"
check "and fails where a step that runs it sets it" "$(is "$status" 1)"
check "naming the job that opts the run out" \
  "$(contains "$out" 'optout_test.go:9: FIXTURE_NO_CONTAINERS: its row.s class is opt-out, and go runs TestWithContainers with it set')"

root=$(fixture set-by-script)
cat > "$root/packages/web/seeded.test.ts" <<'TS'
import { expect, test } from "bun:test";

test.skipIf(process.env.FIXTURE_SEED === undefined)("the seeded row", () => {
  expect(1).toBe(1);
});
TS
cat > "$root/packages/web/seed-run.sh" <<'SH'
#!/usr/bin/env bash
# Runs the seeded row with a seed of its own.
FIXTURE_SEED=/tmp/seed bun test seeded.test.ts
SH
required_job "$root" seeded '    runs-on: ubuntu-24.04
    steps:
      - name: Seeded run
        run: ./seed-run.sh
        working-directory: packages/web'
row "$root" FIXTURE_SEED 'class: set' 'jobs: [seeded]' 'set_by_script: packages/web/seed-run.sh' 'why: The seed seed-run.sh writes.'
run_check "$root"
passes "a set row whose script assigns it and that a named job runs holds"
sed -i 's|^FIXTURE_SEED=/tmp/seed ||' "$root/packages/web/seed-run.sh"
run_check "$root"
check "and fails once the script no longer assigns it" "$(is "$status" 1)"
check "naming the script" "$(contains "$out" 'FIXTURE_SEED: its row.s set_by_script names packages/web/seed-run.sh, which does not set it')"

# The shape of DISPATCH_E2E_VISUAL_SEED: the set_by_script script hands the variable to the
# container its tests run in (`docker run -e "NAME=value"`), and the job's step runs it through a
# wrapper of .github/scripts, which runs it from the step's directory.
root=$(fixture set-by-wrapped-script)
cat > "$root/packages/web/seeded.test.ts" <<'TS'
import { expect, test } from "bun:test";

test.skipIf(process.env.FIXTURE_SEED === undefined)("the seeded row", () => {
  expect(1).toBe(1);
});
TS
cat > "$root/packages/web/seed-run.sh" <<'SH'
#!/usr/bin/env bash
# Runs the seeded row in a container, with a seed of its own.
docker run --rm -e HOME -e "FIXTURE_SEED=/seed" fixture-image bun test seeded.test.ts
SH
cat > "$root/.github/scripts/seeded-suite.sh" <<'SH'
#!/usr/bin/env bash
# The seeded leg: its one run, from the step's directory.
./seed-run.sh
SH
required_job "$root" seeded '    runs-on: ubuntu-24.04
    steps:
      - name: Seeded run
        run: '"'"'"$GITHUB_WORKSPACE/.github/scripts/seeded-suite.sh"'"'"'
        working-directory: packages/web'
row "$root" FIXTURE_SEED 'class: set' 'jobs: [seeded]' 'set_by_script: packages/web/seed-run.sh' 'why: The seed seed-run.sh hands its container.'
run_check "$root"
passes "a set row whose script hands it to a container, run through a wrapper, holds"
sed -i 's|^\./seed-run\.sh$|echo "no seeded run"|' "$root/.github/scripts/seeded-suite.sh"
run_check "$root"
check "and fails once the wrapper no longer runs the script" "$(is "$status" 1)"
check "naming the script no named job runs" \
  "$(contains "$out" 'FIXTURE_SEED: no step of a job its row names runs packages/web/seed-run.sh, which sets it')"
check "and the job that no longer sets it" "$(contains "$out" 'FIXTURE_SEED: its row names seeded, which does not set it')"
sed -i 's|^echo "no seeded run"$|./seed-run.sh|' "$root/.github/scripts/seeded-suite.sh"
sed -i 's|-e "FIXTURE_SEED=/seed"|-e FIXTURE_SEED|' "$root/packages/web/seed-run.sh"
run_check "$root"
check "and fails where the script forwards the caller's value (-e NAME) and sets none" "$(is "$status" 1)"
check "naming the script that does not set it" \
  "$(contains "$out" 'FIXTURE_SEED: its row.s set_by_script names packages/web/seed-run.sh, which does not set it')"

echo "case: 3 - a step that runs a script of the repository, which exports the variable and runs the tests"
root=$(fixture script-step)
cat > "$root/.github/scripts/web-suite.sh" <<'SH'
#!/usr/bin/env bash
# Runs the web package's tests with the flag their flagged row reads.
export FIXTURE_FLAG=1
bun test
SH
sed -i -e 's|        run: bun test|        run: "$GITHUB_WORKSPACE/.github/scripts/web-suite.sh"|' \
  -e '/^        env:$/{N;/FIXTURE_FLAG/d}' "$root/.github/workflows/ci.yaml"
run_check "$root"
passes "the script's export and its bun test are read as the step's"
sed -i 's|^export FIXTURE_FLAG=1$||' "$root/.github/scripts/web-suite.sh"
run_check "$root"
check "and the row fails once the script no longer exports it" "$(is "$status" 1)"
check "naming the job that no longer sets it" \
  "$(contains "$out" 'FIXTURE_FLAG: its row names bun, which does not set it')"

root=$(fixture stale-row)
row "$root" FIXTURE_GONE 'class: tool' 'why: A tool that is gone.'
run_check "$root"
check "a row whose variable no gate reads fails" "$(is "$status" 1)"
check "names the row" "$(contains "$out" 'FIXTURE_GONE: its row names a variable no gate of the tree reads')"

echo "case: 4 - a script that uses the words, no job runs and no line names"
root=$(fixture script)
cat > "$root/scripts/smoke-the-stack.sh" <<'SH'
#!/usr/bin/env bash
# A smoke test of the whole stack.
echo "smoke"
SH
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the script" "$(contains "$out" '^check-test-reach: script: scripts/smoke-the-stack.sh:1: smoke-the-stack.sh: ')"

sed -i '2i # legion: tool - times the stack for a person who changes it.' "$root/scripts/smoke-the-stack.sh"
run_check "$root"
passes "the tool line is its home"

root=$(fixture script-not-a-test)
printf '#!/usr/bin/env bash\n# legion: not a test - starts the stack the smoke checks run on.\n# A smoke stack.\n' \
  > "$root/scripts/smoke-stack.sh"
run_check "$root"
passes "the not-a-test line is its home"

root=$(fixture script-run)
printf '#!/usr/bin/env bash\n# A smoke test of the whole stack.\necho smoke\n' > "$root/scripts/smoke-run.sh"
required_job "$root" smoke '    runs-on: ubuntu-24.04
    steps:
      - run: bash scripts/smoke-run.sh'
run_check "$root"
passes "a script a required step runs passes"

# A step that reads a variable of its env: into an array and hands the array to bun run, as
# ci-job-dispatch-ui.yaml's steps run packages/dispatch's `test` script command by command: the
# package script the array names runs, and so does each test file it runs, which names a script.
# The negative controls: an array read from a variable no env: block gives a value, and one whose
# words name no script of the package, leave the script unreached.
echo "case: 4 - a script a test names, run by the package script a step reads from its env: into an array"
root=$(fixture script-env-array)
mkdir -p "$root/packages/lane/src"
printf '{ "name": "lane", "scripts": { "test:lane": "bun test" } }\n' > "$root/packages/lane/package.json"
cat > "$root/packages/lane/src/lane.test.ts" <<'TS'
import { expect, test } from "bun:test";
import { join } from "node:path";

test("the lane's check script sits beside this file", () => {
  expect(join(import.meta.dir, "lane-check.sh")).toContain("lane-check.sh");
});
TS
printf '#!/usr/bin/env bash\n# Checks the lane fixture.\necho checked\n' > "$root/packages/lane/src/lane-check.sh"
required_job "$root" lane '    runs-on: ubuntu-24.04
    env:
      LANE_TEST: test:lane src
    steps:
      - name: The lane
        run: |
          read -ra lane <<< "$LANE_TEST"
          bun run "${lane[@]}"
        working-directory: packages/lane'
run_check "$root"
passes "the array is the env: value's words, so its bun run runs the test that names the script"
sed -i 's|<<< "$LANE_TEST"|<<< "$LANE_GONE"|' "$root/.github/workflows/ci.yaml"
run_check "$root"
check "an array read from a variable no env: block sets runs nothing" "$(is "$status" 1)"
check "so the script the test names is reached by no step" \
  "$(contains "$out" '^check-test-reach: script: packages/lane/src/lane-check.sh:1: ')"
sed -i -e 's|<<< "$LANE_GONE"|<<< "$LANE_TEST"|' -e 's|LANE_TEST: test:lane src|LANE_TEST: test:other src|' \
  "$root/.github/workflows/ci.yaml"
run_check "$root"
check "an array whose words name no script of the package runs nothing" "$(is "$status" 1)"
check "so the script stays unreached" \
  "$(contains "$out" '^check-test-reach: script: packages/lane/src/lane-check.sh:1: ')"

# A harness that lists its row files by a path pattern and sources each one by a path of that
# pattern, as packages/envoy/infra/scripts/operator-token-minters.test.sh does: the files the
# pattern names are run. The negative controls: a script of that directory the pattern does not
# name, and the pattern once no command sources a script of it, leave the scripts unreached.
echo "case: 4 - scripts a harness names by a path pattern and sources by a path of that pattern"
root=$(fixture script-glob)
mkdir -p "$root/scripts/rows"
cat > "$root/scripts/rows.test.sh" <<'SH'
#!/usr/bin/env bash
# Tests the rows, one file of them at a time.
set -euo pipefail
script_dir=$(cd "$(dirname "$0")" && pwd)
files=("$script_dir"/rows/test-rows-*.sh)
for file in "${files[@]}"; do
  name=${file##*/test-rows-}
  name=${name%.sh}
  . "$script_dir/rows/test-rows-$name.sh"
done
SH
for name in alpha beta; do
  printf '#!/usr/bin/env bash\n# The %s rows of the rows test.\necho %s\n' "$name" "$name" \
    > "$root/scripts/rows/test-rows-$name.sh"
done
required_job "$root" rows '    runs-on: ubuntu-24.04
    steps:
      - run: bash scripts/rows.test.sh'
run_check "$root"
passes "each file the pattern names, which the harness sources by a path of that pattern, is run"
printf '#!/usr/bin/env bash\n# The other rows test.\necho other\n' > "$root/scripts/rows/other-rows.sh"
run_check "$root"
check "a script of that directory the pattern does not name is not run by it" "$(is "$status" 1)"
check "and is named" "$(contains "$out" '^check-test-reach: script: scripts/rows/other-rows.sh:1: ')"
check "while the files the pattern names are not" "$(is "$(grep -c 'test-rows-' <<<"$out" || true)" 0)"
rm "$root/scripts/rows/other-rows.sh"
sed -i 's|^  \. "\$script_dir/rows/test-rows-\$name\.sh"$|  echo "$name"|' "$root/scripts/rows.test.sh"
run_check "$root"
check "a pattern no command of the harness sources a script by runs nothing" "$(is "$status" 1)"
check "so each file it names is reached by no step" \
  "$(contains "$out" '^check-test-reach: script: scripts/rows/test-rows-alpha.sh:1: ')"

# A test binary a step builds and runs by a path a TEST_BINARY_SCRIPTS entry names, after `bash`:
# the `<binary> -test.run '<pattern>'` the script runs is a run of its package's tests. The
# control: with that step no longer running the script, nothing reaches the package, as the old
# `join(step.workdir, words[0])` left it - words[0] is `bash`, no script.
echo "case: a test binary a step builds and runs through bash <script>"
root=$(fixture test-binary)
unit_only "$root"
go_test_file "$root/packages/envoy/internal/dispatch/pmdoc/differential_test.go" pmdoc "" \
  TestDifferentialCompare TestDifferentialDump
mkdir -p "$root/packages/envoy/internal/dispatch/pmdoc/gen"
cat > "$root/packages/envoy/internal/dispatch/pmdoc/gen/differential.sh" <<'SH'
#!/usr/bin/env bash
# Builds the pmdoc test binary and runs its differential tests.
set -euo pipefail
go test -c -o pmdoc.test .
./pmdoc.test -test.run '^(TestDifferentialCompare|TestDifferentialDump)$'
SH
required_job "$root" differential '    runs-on: ubuntu-24.04
    steps:
      - name: The pmdoc differential
        run: bash gen/differential.sh
        working-directory: packages/envoy/internal/dispatch/pmdoc'
run_check "$root"
passes "a test binary built and run through bash <script> reaches the tests it runs"
sed -i 's|        run: bash gen/differential.sh|        run: echo skipped|' "$root/.github/workflows/ci.yaml"
run_check "$root"
check "without a recognised script run the pmdoc tests are unreached" "$(is "$status" 1)"
check "and TestDifferentialCompare is named" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/internal/dispatch/pmdoc/differential_test.go:[0-9]*: TestDifferentialCompare: ')"

echo "case: 5 - a scheduled step whose test command no required job runs"
root=$(fixture schedule)
go_test_file "$root/packages/envoy/nightly/nightly_test.go" nightly "" TestNightlyOnly
cat > "$root/.github/workflows/nightly.yaml" <<'YAML'
name: Nightly
on:
  schedule:
    - cron: "17 2 * * *"
  workflow_dispatch:
jobs:
  nightly:
    runs-on: ubuntu-24.04
    steps:
      - name: The nightly suite
        run: go test -v -count=1 -run '^(TestNightlyOnly)$' ./nightly/
        working-directory: packages/envoy
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the workflow, the step's line and the step" \
  "$(contains "$out" '^check-test-reach: schedule: .github/workflows/nightly.yaml:10: The nightly suite: ')"

echo "case: 5 - a step whose own if: admits only schedule, in a required job"
root=$(fixture schedule-step)
go_test_file "$root/packages/envoy/weekly/weekly_test.go" weekly "" TestWeeklyOnly
unit_only "$root"
required_job "$root" weekly '    runs-on: ubuntu-24.04
    steps:
      - name: The weekly suite
        if: github.event_name == '"'"'schedule'"'"'
        run: go test -v -count=1 ./weekly/
        working-directory: packages/envoy'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "reads the step's if: as running its test on schedule alone" \
  "$(contains "$out" '^check-test-reach: schedule: .github/workflows/ci.yaml:[0-9]*: The weekly suite: ')"

echo "case: an input the search cannot read"
root=$(fixture unreadable)
row "$root" FIXTURE_ODD 'class: sometimes' 'why: No class.'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "names the row" "$(contains "$out" "FIXTURE_ODD's class is 'sometimes'")"

# The forms a go test takes in the layout of matrix jobs and composite actions. Each fixture's test
# file carries a tag that only the form under test passes, so a search that does not read the form
# names the file as a tag no required step passes, and the case fails.
echo "case: a test whose only go test is a matrix value of a job"
root=$(fixture go-matrix)
go_test_file "$root/packages/envoy/unit/matrix_test.go" unit matrixtag TestOnlyInTheMatrix
required_job "$root" matrix '    runs-on: ubuntu-24.04
    strategy:
      fail-fast: false
      matrix:
        include:
          - leg: tagged
            command: go test -count=1 -tags matrixtag ./unit/
    steps:
      - name: The leg'"'"'s tests
        run: ${{ matrix.command }}
        working-directory: packages/envoy'
run_check "$root"
passes "go-matrix: the go test in the matrix value is read as a run"

echo "case: a test whose only go test is in a script a job runs"
root=$(fixture go-script)
go_test_file "$root/packages/envoy/unit/script_test.go" unit scripttag TestOnlyInTheScript
cat > "$root/scripts/tagged-tests.sh" <<'SH'
#!/usr/bin/env bash
# Runs the unit package's scripttag tests.
set -euo pipefail
cd "$(dirname "$0")/../packages/envoy"
go test -count=1 -tags scripttag ./unit/
SH
chmod +x "$root/scripts/tagged-tests.sh"
required_job "$root" scripted '    runs-on: ubuntu-24.04
    steps:
      - name: The script'"'"'s tests
        run: scripts/tagged-tests.sh'
run_check "$root"
passes "go-script: the script's go test, in the directory it moves to, is read as a run"

echo "case: a test whose only go test is in a composite action a job runs"
root=$(fixture go-action)
go_test_file "$root/packages/envoy/unit/action_test.go" unit actiontag TestOnlyInTheAction
mkdir -p "$root/.github/actions/tagged-tests"
cat > "$root/.github/actions/tagged-tests/action.yml" <<'YAML'
name: Tagged tests
description: Runs the unit package's tests under the tags its user names.
inputs:
  tags:
    description: The build tags.
    required: true
runs:
  using: composite
  steps:
    - name: The tagged tests
      shell: bash
      run: go test -count=1 -tags ${{ inputs.tags }} ./unit/
      working-directory: packages/envoy
YAML
required_job "$root" action '    runs-on: ubuntu-24.04
    steps:
      - name: The action'"'"'s tests
        uses: ./.github/actions/tagged-tests
        with:
          tags: actiontag'
run_check "$root"
passes "go-action: the action's go test, under the input its user gives, is read as a run"

echo "case: a variable an action's step writes into \$GITHUB_ENV, read by that action's later step and the job's"
root=$(fixture action-env)
for package in inner later; do
  mkdir -p "$root/packages/envoy/$package"
  cat > "$root/packages/envoy/$package/${package}_test.go" <<GO
package $package

import (
	"os"
	"testing"
)

func TestNeedsTheActionsServer(t *testing.T) {
	if os.Getenv("FIXTURE_ACTION_SERVER") == "" {
		t.Skip("FIXTURE_ACTION_SERVER names no server")
	}
}
GO
done
mkdir -p "$root/.github/actions/server-then-test"
cat > "$root/.github/actions/server-then-test/action.yml" <<'YAML'
name: Server then test
description: Names the server, then runs the inner package's tests against it.
runs:
  using: composite
  steps:
    - name: Name the server
      shell: bash
      run: echo "FIXTURE_ACTION_SERVER=postgres://action" >> "$GITHUB_ENV"
    - name: The inner tests
      shell: bash
      run: go test -count=1 ./inner/
      working-directory: packages/envoy
YAML
required_job "$root" action-env '    runs-on: ubuntu-24.04
    steps:
      - name: The server and the inner tests
        uses: ./.github/actions/server-then-test
      - name: The later tests
        run: go test -count=1 ./later/
        working-directory: packages/envoy'
row "$root" FIXTURE_ACTION_SERVER 'class: set' 'jobs: [action-env]' 'why: Names the server the action starts.'
run_check "$root"
passes "action-env: the write reaches the action's later step and the job's later step"
# The write after the inner tests reaches the job's later step and not the step before it.
cat > "$root/.github/actions/server-then-test/action.yml" <<'YAML'
name: Server then test
description: Runs the inner package's tests, then names the server.
runs:
  using: composite
  steps:
    - name: The inner tests
      shell: bash
      run: go test -count=1 ./inner/
      working-directory: packages/envoy
    - name: Name the server
      shell: bash
      run: echo "FIXTURE_ACTION_SERVER=postgres://action" >> "$GITHUB_ENV"
YAML
run_check "$root"
check "action-env: a write after the action's step fails" "$(is "$status" 1)"
check "action-env: names the test the step before the write runs" \
  "$(contains "$out" 'packages/envoy/inner/inner_test.go:[0-9]*: FIXTURE_ACTION_SERVER: its row.s class is set, and no job it names (action-env) runs TestNeedsTheActionsServer with it set')"
check "action-env: and not the test of the job's later step" "$(is "$(contains "$out" 'later_test.go')" false)"

echo "case: a test whose only go test is an input a job gives a called workflow"
root=$(fixture go-called-input)
go_test_file "$root/packages/envoy/unit/input_test.go" unit inputtag TestOnlyInTheInput
cat > "$root/.github/workflows/called-tests.yaml" <<'YAML'
name: Called tests
on:
  workflow_call:
    inputs:
      command:
        type: string
        required: true
jobs:
  tests:
    runs-on: ubuntu-24.04
    steps:
      - name: The caller's command
        run: ${{ inputs.command }}
        working-directory: packages/envoy
YAML
required_job "$root" called '    uses: ./.github/workflows/called-tests.yaml
    with:
      command: go test -count=1 -tags inputtag ./unit/'
run_check "$root"
passes "go-called-input: the go test the caller's input gives is read as a run"

echo "case: a test that a -skip passed through gotestsum, after its --, leaves out"
root=$(fixture gotestsum-skip)
cat >> "$root/packages/envoy/unit/unit_test.go" <<'GO'

func TestSkipped(t *testing.T) {}
GO
sed -i "s|        run: go test -v -count=1 ./...|        run: gotestsum --format standard-verbose --jsonfile unit.json --packages ./... -- -count=1 -skip '^(TestSkipped)\$'|" \
  "$root/.github/workflows/ci.yaml"
run_check "$root"
check "gotestsum-skip: fails" "$(is "$status" 1)"
check "gotestsum-skip: names TestSkipped and the step whose gotestsum skips it" \
  "$(contains "$out" "^check-test-reach: skip: packages/envoy/unit/unit_test.go:11: TestSkipped: .*'s go / Unit test skips it")"

echo "case: a test file whose build tag only a -tags passed through gotestsum names"
root=$(fixture gotestsum-tags)
go_test_file "$root/packages/envoy/unit/gotestsum_test.go" unit gotestsumtag TestOnlyThroughGotestsum
required_job "$root" gotestsum '    runs-on: ubuntu-24.04
    steps:
      - name: The tagged tests through gotestsum
        run: gotestsum --format standard-verbose --jsonfile tagged.json --packages "./unit/" -- -count=1 -tags gotestsumtag
        working-directory: packages/envoy'
run_check "$root"
passes "gotestsum-tags: the -tags after gotestsum's -- builds the file"

# legs_job <root> <job id>: a required job of two legs whose go test step runs, in each leg, the
# packages .github/go-legs.yaml lists for that leg, as .github/scripts/go_legs.py prints them.
legs_job() {
  required_job "$1" "$2" '    runs-on: ubuntu-24.04
    strategy:
      fail-fast: false
      matrix:
        leg: [1, 2]
    steps:
      - name: The leg'"'"'s packages
        run: |
          set -o pipefail
          python3 ../../.github/scripts/go_legs.py packages/envoy '"$2"' ${{ matrix.leg }} ${{ strategy.job-total }} | xargs go test -count=1
        working-directory: packages/envoy'
}

echo "case: a legs job's step is read as running every package its job's legs list, a split one whole"
root=$(fixture legs)
unit_only "$root"
go_test_file "$root/packages/envoy/one/one_test.go" one "" TestInTheFirstLeg
go_test_file "$root/packages/envoy/two/two_test.go" two "" TestInTheSecondLeg
go_test_file "$root/packages/envoy/split/split_test.go" split "" TestInTheFirstGroup TestInTheSecondGroup
cat > "$root/.github/go-legs.yaml" <<'YAML'
packages/envoy:
  legs:
    1:
      - one
      - split: 1
    2:
      - two
      - split: 2
YAML
legs_job "$root" legs
run_check "$root"
passes "legs: the union of the job's legs runs one, two and both groups of split"

echo "case: a package no leg of its job lists"
root=$(fixture legs-missing)
unit_only "$root"
go_test_file "$root/packages/envoy/one/one_test.go" one "" TestInTheFirstLeg
go_test_file "$root/packages/envoy/three/three_test.go" three "" TestInNoLeg
printf 'packages/envoy:\n  legs:\n    1:\n      - one\n    2: []\n' > "$root/.github/go-legs.yaml"
legs_job "$root" legs
run_check "$root"
check "legs-missing: fails" "$(is "$status" 1)"
check "legs-missing: names the test of the package no leg lists" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/three/three_test.go:[0-9]*: TestInNoLeg: no required step.s go test runs its package, packages/envoy/three$')"
check "legs-missing: and not the test of the package a leg lists" "$(is "$(contains "$out" 'TestInTheFirstLeg')" false)"

echo "case: a package no place names runs in the legs of the job the module's unlisted names"
root=$(fixture legs-unlisted)
unit_only "$root"
go_test_file "$root/packages/envoy/one/one_test.go" one "" TestInTheFirstLeg
go_test_file "$root/packages/envoy/three/three_test.go" three "" TestInTheLastLegUnlisted
printf 'packages/envoy:\n  unlisted: legs\n  legs:\n    1:\n      - one\n    2: []\n' > "$root/.github/go-legs.yaml"
legs_job "$root" legs
run_check "$root"
passes "legs-unlisted: go_legs.py's last leg of the unlisted job runs three"
printf 'packages/envoy:\n  unlisted: other\n  other:\n    1:\n      - unit\n  legs:\n    1:\n      - one\n    2: []\n' > "$root/.github/go-legs.yaml"
run_check "$root"
check "legs-unlisted: an unlisted naming another job leaves three unrun" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/three/three_test.go:[0-9]*: TestInTheLastLegUnlisted: no required step.s go test runs its package, packages/envoy/three$')"

echo "case: a legs step whose job go-legs.yaml lists no legs of"
root=$(fixture legs-no-job)
printf 'packages/envoy:\n  other:\n    1:\n      - unit\n' > "$root/.github/go-legs.yaml"
legs_job "$root" legs
run_check "$root"
check "legs-no-job: exits 2, as an input it cannot read" "$(is "$status" 2)"
check "legs-no-job: names the job and the file" \
  "$(contains "$out" 'cannot read an input: .*legs / The leg.s packages: .github/go-legs.yaml lists no legs of legs under packages/envoy')"

echo "case: a go test a step runs under go-test.sh's race memory sampler"
root=$(fixture race-memory)
go_test_file "$root/packages/envoy/unit/sampled_test.go" unit sampledtag TestOnlyUnderTheSampler
required_job "$root" sampled '    runs-on: ubuntu-24.04
    steps:
      - name: Race-test under the sampler
        run: RACE_MEM_LIMIT_KB=8388608 ../../.github/scripts/go-test.sh --race-memory go test -race -count=1 -exec "env GODEBUG=checkfinalizers=1" -tags sampledtag ./unit/
        working-directory: packages/envoy'
run_check "$root"
passes "race-memory: the go test behind go-test.sh --race-memory is read, its -tags among it"

# Workflows ci-ok does not need, each of whose steps that runs a test file is read.
echo "case: a workflow run on a pull request only when its own files change, with a preload"
root=$(fixture pr-preload)
printf '%s\n' '{ "name": "web", "scripts": { "test": "bun test", "test:cold": "bun test --preload ./hold.ts" } }' \
  > "$root/packages/web/package.json"
printf 'export {};\n' > "$root/packages/web/hold.ts"
cat > "$root/.github/workflows/web-cold.yaml" <<'YAML'
name: Web cold
on:
  pull_request:
    paths:
      - .github/workflows/web-cold.yaml
      - packages/web/hold.ts
jobs:
  cold:
    runs-on: ubuntu-24.04
    steps:
      - name: The web tests with the preload
        run: bun run test:cold
        working-directory: packages/web
YAML
run_check "$root"
check "pr-preload: fails" "$(is "$status" 1)"
check "pr-preload: names the workflow, the step and its command" \
  "$(contains "$out" '^check-test-reach: outside: .github/workflows/web-cold.yaml:[0-9]*: The web tests with the preload: it runs `bun run test:cold` in a workflow no merge waits for')"
sed -i '1a # legion: tool - runs the web tests with a preload, for a person who chases a late load.' "$root/.github/workflows/web-cold.yaml"
run_check "$root"
check "pr-preload: still fails with the tool line, since no required job passes that preload" "$(is "$status" 1)"
check "pr-preload: names the preload no required job passes" \
  "$(contains "$out" '^check-test-reach: outside: .github/workflows/web-cold.yaml:[0-9]*: The web tests with the preload: its workflow carries the tool line, and it runs packages/web/flag.test.ts with --preload packages/web/hold.ts')"

echo "case: the same kind of workflow with a repeat count alone, and the tool line"
root=$(fixture pr-repeat-tool)
printf '%s\n' '{ "name": "web", "scripts": { "test": "bun test", "test:repeat": "bun test --rerun-each=20" } }' \
  > "$root/packages/web/package.json"
cat > "$root/.github/workflows/web-repeat.yaml" <<'YAML'
name: Web repeated
# legion: tool - repeats the web tests to find the rows that fail only sometimes, for a person who fixes one.
on:
  pull_request:
    paths:
      - .github/workflows/web-repeat.yaml
jobs:
  repeat:
    runs-on: ubuntu-24.04
    steps:
      - name: The web tests twenty times
        run: bun run test:repeat
        working-directory: packages/web
YAML
run_check "$root"
passes "pr-repeat-tool: a repeat count of what a required job runs, in a tool workflow, passes"
sed -i '/legion: tool - /d' "$root/.github/workflows/web-repeat.yaml"
run_check "$root"
check "pr-repeat-tool: and fails without the tool line" "$(is "$status" 1)"
check "pr-repeat-tool: names the step" \
  "$(contains "$out" '^check-test-reach: outside: .github/workflows/web-repeat.yaml:[0-9]*: The web tests twenty times: it runs `bun run test:repeat` in a workflow no merge waits for')"

echo "case: a workflow run only on schedule, with a step that runs a test file"
root=$(fixture schedule-only)
mkdir -p "$root/packages/other"
printf '{ "name": "other", "scripts": { "test": "bun test" } }\n' > "$root/packages/other/package.json"
cat > "$root/packages/other/nightly.test.ts" <<'TS'
import { expect, test } from "bun:test";

test("the nightly row", () => {
  expect(1).toBe(1);
});
TS
cat > "$root/.github/workflows/nightly-bun.yaml" <<'YAML'
name: Nightly Bun
on:
  schedule:
    - cron: "17 3 * * *"
jobs:
  nightly:
    runs-on: ubuntu-24.04
    steps:
      - name: The other package's tests
        run: bun test ./nightly.test.ts
        working-directory: packages/other
YAML
run_check "$root"
check "schedule-only: fails" "$(is "$status" 1)"
check "schedule-only: names the workflow, the step and its command" \
  "$(contains "$out" '^check-test-reach: schedule: .github/workflows/nightly-bun.yaml:[0-9]*: The other package.s tests: it runs `bun test ./nightly.test.ts` only on schedule or workflow_dispatch')"

echo "case: a workflow run only by workflow_dispatch, with a step that runs a test file"
root=$(fixture dispatch-only)
go_test_file "$root/packages/envoy/ondemand/ondemand_test.go" ondemand "" TestOnDemand
cat > "$root/.github/workflows/on-demand.yaml" <<'YAML'
name: On demand
on: workflow_dispatch
jobs:
  ondemand:
    runs-on: ubuntu-24.04
    steps:
      - name: The on-demand suite
        run: go test -count=1 -run '^(TestOnDemand)$' ./ondemand/
        working-directory: packages/envoy
YAML
run_check "$root"
check "dispatch-only: fails" "$(is "$status" 1)"
check "dispatch-only: names the workflow, the step and its command" \
  "$(contains "$out" '^check-test-reach: schedule: .github/workflows/on-demand.yaml:[0-9]*: The on-demand suite: it runs `go test')"

echo "case: a workflow no merge waits for whose job calls a workflow that runs a test file"
root=$(fixture called-workflow)
mkdir -p "$root/packages/other"
printf '{ "name": "other", "scripts": { "test": "bun test" } }\n' > "$root/packages/other/package.json"
cat > "$root/packages/other/other.test.ts" <<'TS'
import { expect, test } from "bun:test";

test("the other row", () => {
  expect(1).toBe(1);
});
TS
cat > "$root/.github/workflows/other-suite.yaml" <<'YAML'
name: Other suite
on: workflow_call
jobs:
  suite:
    runs-on: ubuntu-24.04
    steps:
      - name: The other package's tests
        run: bun test
        working-directory: packages/other
YAML
cat > "$root/.github/workflows/other.yaml" <<'YAML'
name: Other
on:
  pull_request:
    paths:
      - packages/other/**
jobs:
  call:
    uses: ./.github/workflows/other-suite.yaml
YAML
run_check "$root"
check "called-workflow: fails" "$(is "$status" 1)"
check "called-workflow: names the called workflow's step and its command" \
  "$(contains "$out" '^check-test-reach: outside: .github/workflows/other-suite.yaml:[0-9]*: The other package.s tests: it runs `bun test` in a workflow no merge waits for')"

echo "case: two shell steps that run no test file and no script are not read"
root=$(fixture release-stamp)
cat > "$root/.github/workflows/release.yaml" <<'YAML'
name: Release
on:
  push:
    branches: [main]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - name: Check the stamped version
        run: |
          version=$(out/tool --version)
          test "$version" = "tool v1"
YAML
run_check "$root"
passes "release-stamp: a release step that checks a version it stamped passes"

root=$(fixture schedule-shell)
cat > "$root/.github/workflows/weekly-disk.yaml" <<'YAML'
name: Weekly disk
on:
  schedule:
    - cron: "41 4 * * 1"
jobs:
  disk:
    runs-on: ubuntu-24.04
    steps:
      - name: Read the runner's disk
        run: df -h && echo "the runner's disk"
YAML
run_check "$root"
passes "schedule-shell: a scheduled shell step that runs no test passes"

# The go test step of ci-results.yaml runs the go program checks of a spec directory - each a
# `<import path> <test>` selector of a .dispatch/spec document that names the job and the runner go
# (check-ci-filters.sh's rule 27 (m)) - filling the `$names` its `go … test -run "^($names)\$"`
# runs. It reads as reached when each named test runs in a required job, in the same package and
# under the step's -tags and -race; a selector no package and test of this tree can be read from is
# reported.
# spec_results <root>: the workflow no merge waits for, with the checks step and the go test step,
# and the spec directory.
spec_results() {
  mkdir -p "$1/.dispatch/spec"
  cat > "$1/.github/workflows/spec-results.yaml" <<'YAML'
name: Spec results
on:
  workflow_call:
  schedule:
    - cron: "23 3 * * *"
jobs:
  go-checks:
    runs-on: ubuntu-24.04
    steps:
      - id: checks
        run: spec-check checks --dir .dispatch/spec --job go-checks > checks.json
      - id: tests
        run: |
          go -C "$dir" test -json -count=1 -run "^($names)\$" .
YAML
}

# spec_check <path> <id> <selector>: one go program check of a spec file.
spec_check() {
  cat > "$1" <<YAML
type: check
procedure: program
id: $2
test:
  runner: go
  job: go-checks
  selector: $3
YAML
}

echo "case: 7 - a spec-results go test step whose every named test a required job runs"
root=$(fixture spec-covered)
spec_results "$root"
spec_check "$root/.dispatch/spec/unit.yaml" c-unit "example.com/envoy/unit TestUnit"
run_check "$root"
passes "spec-covered: a spec go check whose test a required job runs passes"

echo "case: 7 - a spec-results go test step whose named test no required job runs in the step's mode"
root=$(fixture spec-uncovered)
unit_only "$root"
go_test_file "$root/packages/envoy/specpkg/spec_test.go" specpkg "" TestSpecOnly
required_job "$root" go-race '    runs-on: ubuntu-24.04
    steps:
      - name: The spec package under race
        run: go test -race -count=1 -run '"'"'^(TestSpecOnly)$'"'"' ./specpkg/
        working-directory: packages/envoy'
spec_results "$root"
spec_check "$root/.dispatch/spec/spec.yaml" c-spec "example.com/envoy/specpkg TestSpecOnly"
run_check "$root"
check "spec-uncovered: fails" "$(is "$status" 1)"
check "spec-uncovered: names the step and the test no required job runs in its mode" \
  "$(contains "$out" '^check-test-reach: outside: .github/workflows/spec-results.yaml:[0-9]*: step 2: it runs the go check TestSpecOnly of example.com/envoy/specpkg, which no required job runs in example.com/envoy/specpkg with the same build tags and -race')"

echo "case: 7 - a spec selector whose package no module of this tree holds"
root=$(fixture spec-unreadable)
spec_results "$root"
spec_check "$root/.dispatch/spec/gone.yaml" c-gone "nonexistent.example/pkg TestGone"
run_check "$root"
check "spec-unreadable: fails" "$(is "$status" 1)"
check "spec-unreadable: names the check whose package it cannot read" \
  "$(contains "$out" '^check-test-reach: outside: .github/workflows/spec-results.yaml:[0-9]*: step 2: it runs the go check TestGone of nonexistent.example/pkg, which names no package of this tree.s modules')"

# Release workflows: a step that runs a check passes where the list of release checks names it,
# with what it checks; a go test there must read what its own job built.
# smoke_package <root>: a smoke test a required job runs too, as every test of the tree is run.
smoke_package() {
  go_test_file "$1/packages/envoy/smoke/smoke_test.go" smoke smoke TestTheImageAnswers
  required_job "$1" smoke '    runs-on: ubuntu-24.04
    steps:
      - name: Smoke-test the image of the tree
        run: go test -count=1 -tags smoke ./smoke/
        working-directory: packages/envoy'
}
echo "case: a release workflow's step that the list of release checks names"
root=$(fixture release-listed)
smoke_package "$root"
cat > "$root/.github/workflows/release.yaml" <<'YAML'
name: Release
on:
  push:
    branches: [main]
jobs:
  image:
    runs-on: ubuntu-24.04
    env:
      FIXTURE_SMOKE_IMAGE: fixture-smoke:latest
    steps:
      - name: Build the image the smoke test runs against
        run: docker build -t "$FIXTURE_SMOKE_IMAGE" .
      - name: Smoke-test the built image
        run: go test -count=1 -tags smoke ./smoke/
        working-directory: packages/envoy
YAML
cat > "$root/.github/release-checks.yaml" <<'YAML'
checks:
  - workflow: .github/workflows/release.yaml
    job: image
    step: Smoke-test the built image
    artifact: the image the job's build step tagged FIXTURE_SMOKE_IMAGE
YAML
run_check "$root"
passes "release-listed: a listed step whose go test reads what its job built passes"

echo "case: a release workflow's step that runs go test over the source, unlisted"
root=$(fixture release-go-source)
cat > "$root/.github/workflows/release.yaml" <<'YAML'
name: Release
on:
  push:
    branches: [main]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - name: Unit test before the release
        run: go test -count=1 ./unit/
        working-directory: packages/envoy
YAML
run_check "$root"
check "release-go-source: fails" "$(is "$status" 1)"
check "release-go-source: names the release step and its go test" \
  "$(contains "$out" '^check-test-reach: release: .github/workflows/release.yaml:[0-9]*: Unit test before the release: it runs `go test -count=1 ./unit/` over the tree.s source in a release workflow')"

echo "case: a listed release step whose go test reads no variable its own job built"
root=$(fixture release-unbuilt)
smoke_package "$root"
cat > "$root/.github/workflows/release.yaml" <<'YAML'
name: Release
on:
  push:
    branches: [main]
jobs:
  image:
    runs-on: ubuntu-24.04
    env:
      FIXTURE_SMOKE_TARGET: example
    steps:
      - name: Get ready
        run: echo ready
      - name: Smoke-test the target
        run: go test -count=1 -tags smoke ./smoke/
        working-directory: packages/envoy
YAML
cat > "$root/.github/release-checks.yaml" <<'YAML'
checks:
  - workflow: .github/workflows/release.yaml
    job: image
    step: Smoke-test the target
    artifact: the target
YAML
run_check "$root"
check "release-unbuilt: fails" "$(is "$status" 1)"
check "release-unbuilt: names the entry" \
  "$(contains "$out" '^check-test-reach: release: \.github/release-checks\.yaml:2: \.github/workflows/release\.yaml / image / Smoke-test the target: it runs go test, and its environment holds no variable an earlier step of its job built')"

# Race-impossible tests: a //go:build !race file, and a test that reads raceEnabled, count as run
# only by a step without -race whose -run and -skip select them; a //go:build race file only by
# a -race step.
race_job() {
  required_job "$1" race '    runs-on: ubuntu-24.04
    steps:
      - name: Race-test the racy package
        run: go test -count=1 -race ./racy/
        working-directory: packages/envoy'
}
echo "case: a test in a //go:build !race file of a package only a -race step runs"
root=$(fixture norace-file)
unit_only "$root"
go_test_file "$root/packages/envoy/racy/racy_test.go" racy "" TestUnderTheDetector
go_test_file "$root/packages/envoy/racy/norace_test.go" racy '!race' TestTooSlowForTheDetector
race_job "$root"
run_check "$root"
check "norace-file: fails" "$(is "$status" 1)"
check "norace-file: names TestTooSlowForTheDetector" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/racy/norace_test.go:[0-9]*: TestTooSlowForTheDetector: ')"
check "norace-file: and not the test the -race step runs" "$(is "$(contains "$out" 'TestUnderTheDetector')" false)"

echo "case: a test that reads raceEnabled in a package only a -race step runs"
root=$(fixture race-enabled)
unit_only "$root"
mkdir -p "$root/packages/envoy/racy"
printf '//go:build race\n\npackage racy\n\nconst raceEnabled = true\n' > "$root/packages/envoy/racy/race_enabled_test.go"
printf '//go:build !race\n\npackage racy\n\nconst raceEnabled = false\n' > "$root/packages/envoy/racy/race_disabled_test.go"
cat > "$root/packages/envoy/racy/storm_test.go" <<'GO'
package racy

import "testing"

func TestTheStormAtFullSize(t *testing.T) {
	connections := 500
	if raceEnabled {
		connections = 200
	}
	_ = connections
}
GO
race_job "$root"
run_check "$root"
check "race-enabled: fails" "$(is "$status" 1)"
check "race-enabled: names TestTheStormAtFullSize and why" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/racy/storm_test.go:5: TestTheStormAtFullSize: it reads raceEnabled')"
required_job "$root" storm '    runs-on: ubuntu-24.04
    steps:
      - name: The storm at full size
        run: go test -count=1 -run '"'"'^(TestTheStormAtFullSize)$'"'"' ./racy/
        working-directory: packages/envoy'
run_check "$root"
passes "race-enabled: and passes once a step without -race selects it"

echo "case: a test added to bus/norace_test.go while the plain step's -run list stays as it was"
root=$(fixture bus-norace)
unit_only "$root"
go_test_file "$root/packages/envoy/internal/bus/bus_test.go" bus "" TestTheBusDelivers
go_test_file "$root/packages/envoy/internal/bus/norace_test.go" bus '!race' TestTheFloodAtFullSize
required_job "$root" bus '    runs-on: ubuntu-24.04
    steps:
      - name: Race-test the bus
        run: go test -count=1 -race ./internal/bus/
        working-directory: packages/envoy
      - name: Test what the race build cannot run
        run: go test -count=1 -run '"'"'^(TestTheFloodAtFullSize)$'"'"' ./internal/bus/
        working-directory: packages/envoy'
run_check "$root"
passes "bus-norace: the bus as the -run list names it passes"
printf '\nfunc TestAddedLater(t *testing.T) {}\n' >> "$root/packages/envoy/internal/bus/norace_test.go"
run_check "$root"
check "bus-norace: fails once norace_test.go holds a test the -run list does not name" "$(is "$status" 1)"
check "bus-norace: names TestAddedLater" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/internal/bus/norace_test.go:[0-9]*: TestAddedLater: each required step that builds it')"

echo "case: a test in a //go:build race file of a package no -race step runs"
root=$(fixture race-file)
go_test_file "$root/packages/envoy/racy/racy_test.go" racy "" TestPlain
go_test_file "$root/packages/envoy/racy/race_only_test.go" racy race TestOnlyUnderTheDetector
run_check "$root"
check "race-file: fails" "$(is "$status" 1)"
check "race-file: names TestOnlyUnderTheDetector" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/racy/race_only_test.go:[0-9]*: TestOnlyUnderTheDetector: `//go:build race` holds for none')"

echo "case: a Go module with a test no step runs"
root=$(fixture module-unrun)
mkdir -p "$root/tools/extra"
printf 'module example.com/extra\n\ngo 1.27\n' > "$root/tools/extra/go.mod"
go_test_file "$root/tools/extra/extra_test.go" extra "" TestTheExtraModule
run_check "$root"
check "module-unrun: fails" "$(is "$status" 1)"
check "module-unrun: names TestTheExtraModule" \
  "$(contains "$out" '^check-test-reach: unrun: tools/extra/extra_test.go:[0-9]*: TestTheExtraModule: no required step.s go test runs its package, tools/extra')"

echo "case: a package the only step that runs its module leaves out by its exclusion list"
root=$(fixture excluded-package)
go_test_file "$root/packages/envoy/excluded/excluded_test.go" excluded "" TestLeftOut
sed -i "s#        run: go test -v -count=1 ./...#        run: go list ./... | grep -Ev '/excluded\$' | xargs go test -v -count=1#" \
  "$root/.github/workflows/ci.yaml"
run_check "$root"
check "excluded-package: fails" "$(is "$status" 1)"
check "excluded-package: names TestLeftOut" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/excluded/excluded_test.go:[0-9]*: TestLeftOut: no required step.s go test runs its package')"
check "excluded-package: and not the tests the list keeps" "$(is "$(contains "$out" 'TestUnit')" false)"

# Constraints and file-name suffixes, against each test step's GOOS, GOARCH and tags. A go vet
# for darwin compiles the package for darwin and runs none of its tests.
vet_darwin() {
  required_job "$1" vet-darwin '    runs-on: ubuntu-24.04
    steps:
      - name: Vet the unit package for darwin
        run: GOOS=darwin go vet ./unit/
        working-directory: packages/envoy'
}
echo "case: a //go:build darwin test file in a package whose only darwin step is a go vet"
root=$(fixture darwin-build)
go_test_file "$root/packages/envoy/unit/darwin_build_test.go" unit darwin TestOnDarwin
vet_darwin "$root"
run_check "$root"
check "darwin-build: fails" "$(is "$status" 1)"
check "darwin-build: names TestOnDarwin" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/unit/darwin_build_test.go:[0-9]*: TestOnDarwin: `//go:build darwin` holds for none')"
required_job "$root" darwin '    runs-on: macos-15
    steps:
      - name: Test the unit package on darwin
        run: go test -count=1 ./unit/
        working-directory: packages/envoy'
run_check "$root"
passes "darwin-build: and passes once a step on a macos runner runs the package"

echo "case: a *_darwin_test.go file in a package whose only darwin step is a go vet"
root=$(fixture darwin-name)
go_test_file "$root/packages/envoy/unit/prompt_darwin_test.go" unit "" TestThePromptOnDarwin
vet_darwin "$root"
run_check "$root"
check "darwin-name: fails" "$(is "$status" 1)"
check "darwin-name: names TestThePromptOnDarwin" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/unit/prompt_darwin_test.go:[0-9]*: TestThePromptOnDarwin: its file name.s `darwin` holds for none')"

echo "case: a test file whose //go:build constraint no step that runs tests meets"
root=$(fixture constraint-unmet)
go_test_file "$root/packages/envoy/unit/s390x_test.go" unit 'linux && s390x' TestOnS390x
run_check "$root"
check "constraint-unmet: fails" "$(is "$status" 1)"
check "constraint-unmet: names TestOnS390x" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/unit/s390x_test.go:[0-9]*: TestOnS390x: `//go:build linux && s390x` holds for none')"

# A tool a step reaches through `bun run`: what it runs is read through the `legion: runs - `
# lines of its header, and a package script its source names that no such line names fails.
echo "case: a tool that names, in a runs line, a package script with a preload no required job passes"
root=$(fixture tool-runs-preload)
printf '%s\n' '{ "name": "web", "scripts": { "test": "bun test", "test:cold": "bun test --preload ./hold.ts", "repeat": "bun tools/repeat.ts" } }' \
  > "$root/packages/web/package.json"
printf 'export {};\n' > "$root/packages/web/hold.ts"
mkdir -p "$root/packages/web/tools"
cat > "$root/packages/web/tools/repeat.ts" <<'TS'
// legion: tool - repeats a lane of the web tests, for a person who chases a row that fails only sometimes.
// legion: runs - test:cold

console.log("repeating the cold lane");
TS
cat > "$root/.github/workflows/web-repeat.yaml" <<'YAML'
name: Web repeated by the tool
# legion: tool - repeats the web tests' cold lane through the repeat tool, for a person who chases a row.
on:
  pull_request:
    paths:
      - .github/workflows/web-repeat.yaml
jobs:
  repeat:
    runs-on: ubuntu-24.04
    steps:
      - name: The cold lane through the tool
        run: bun run repeat
        working-directory: packages/web
YAML
run_check "$root"
check "tool-runs-preload: fails" "$(is "$status" 1)"
check "tool-runs-preload: names the step and the preload the tool's runs line comes to" \
  "$(contains "$out" '^check-test-reach: outside: .github/workflows/web-repeat.yaml:[0-9]*: The cold lane through the tool: its workflow carries the tool line, and it runs packages/web/flag.test.ts with --preload packages/web/hold.ts')"

# dispatch-unit-repeat.yaml's lane step starts its tool through `exec timeout`, so the reader reads
# past those words to the `bun run` they start, and on through the tool's runs lines.
echo "case: a tool a step starts through exec and timeout, whose runs line has a preload no required job passes"
root=$(fixture tool-runs-timeout)
printf '%s\n' '{ "name": "web", "scripts": { "test": "bun test", "test:cold": "bun test --preload ./hold.ts", "repeat": "bun tools/repeat.ts" } }' \
  > "$root/packages/web/package.json"
printf 'export {};\n' > "$root/packages/web/hold.ts"
mkdir -p "$root/packages/web/tools"
cat > "$root/packages/web/tools/repeat.ts" <<'TS'
// legion: tool - repeats a lane of the web tests, for a person who chases a row that fails only sometimes.
// legion: runs - test:cold

console.log("repeating the cold lane");
TS
cat > "$root/.github/workflows/web-repeat.yaml" <<'YAML'
name: Web repeated by the tool under a deadline
# legion: tool - repeats the web tests' cold lane through the repeat tool, for a person who chases a row.
on:
  schedule:
    - cron: "5 6 * * 2"
jobs:
  repeat:
    runs-on: ubuntu-24.04
    strategy:
      matrix:
        include:
          - {lane: cold, deadline_seconds: 600}
    steps:
      - name: The cold lane through the tool, under a deadline
        run: >-
          exec timeout --foreground --signal=TERM --kill-after=60 ${{ matrix.deadline_seconds }}
          bun run repeat --lane ${{ matrix.lane }}
        working-directory: packages/web
YAML
run_check "$root"
check "tool-runs-timeout: fails" "$(is "$status" 1)"
check "tool-runs-timeout: names the step and the preload the tool's runs line comes to" \
  "$(contains "$out" '^check-test-reach: schedule: .github/workflows/web-repeat.yaml:[0-9]*: The cold lane through the tool, under a deadline: its workflow carries the tool line, and it runs packages/web/flag.test.ts with --preload packages/web/hold.ts')"
sed -i 's|exec timeout --foreground --signal=TERM --kill-after=60|exec timeout -s TERM -k 60 --preserve-status -v|' \
  "$root/.github/workflows/web-repeat.yaml"
run_check "$root"
check "tool-runs-timeout: and with timeout's short options, whose values are words of their own" \
  "$(contains "$out" '^check-test-reach: schedule: .github/workflows/web-repeat.yaml:[0-9]*: The cold lane through the tool, under a deadline: its workflow carries the tool line, and it runs packages/web/flag.test.ts with --preload packages/web/hold.ts')"

echo "case: a step that uses a local action whose step runs that test"
root=$(fixture action-runs-preload)
printf '%s\n' '{ "name": "web", "scripts": { "test": "bun test", "test:cold": "bun test --preload ./hold.ts" } }' \
  > "$root/packages/web/package.json"
printf 'export {};\n' > "$root/packages/web/hold.ts"
mkdir -p "$root/.github/actions/cold-lane"
cat > "$root/.github/actions/cold-lane/action.yml" <<'YAML'
name: Cold lane
description: Runs the web tests with the preload that holds each lazy load back.
runs:
  using: composite
  steps:
    - name: The cold lane
      shell: bash
      run: bun run test:cold
      working-directory: packages/web
YAML
cat > "$root/.github/workflows/web-cold.yaml" <<'YAML'
name: Web cold
# legion: tool - runs the web tests' cold lane, for a person who chases a late load.
on:
  schedule:
    - cron: "5 6 * * 2"
jobs:
  cold:
    runs-on: ubuntu-24.04
    steps:
      - name: The cold lane through the action
        uses: ./.github/actions/cold-lane
YAML
run_check "$root"
check "action-runs-preload: fails" "$(is "$status" 1)"
check "action-runs-preload: names the step that uses the action, and the preload" \
  "$(contains "$out" '^check-test-reach: schedule: .github/workflows/web-cold.yaml:[0-9]*: The cold lane through the action (.github/actions/cold-lane/action.yml): its workflow carries the tool line, and it runs packages/web/flag.test.ts with --preload packages/web/hold.ts')"

echo "case: a tool whose source names a package script that no runs line names"
root=$(fixture tool-unlisted)
printf '%s\n' '{ "name": "web", "scripts": { "test": "bun test", "check-all": "bun tools/check-all.ts" } }' \
  > "$root/packages/web/package.json"
mkdir -p "$root/packages/web/tools"
cat > "$root/packages/web/tools/check-all.ts" <<'TS'
// legion: tool - runs the web package's tests before a commit, for a person who runs it by hand.

const script = "test";
Bun.spawnSync(["bun", "run", script]);
TS
required_job "$root" check-all '    runs-on: ubuntu-24.04
    steps:
      - name: Check all of the web package
        run: bun run check-all
        working-directory: packages/web'
run_check "$root"
check "tool-unlisted: fails" "$(is "$status" 1)"
check "tool-unlisted: names the tool and the script" \
  "$(contains "$out" '^check-test-reach: runs: packages/web/tools/check-all.ts:3: test: the tool names the package script test of packages/web/package.json in a string, and no `legion: runs - ` line')"
sed -i '1a // legion: runs - test' "$root/packages/web/tools/check-all.ts"
run_check "$root"
passes "tool-unlisted: and passes once a runs line names it"

# A string that only reads a key names no script. packages/dispatch/scripts/check-programs.ts
# parses the proof editor's package.json, tests `"typecheck" in scripts` and reads the script's
# command, and its own package has a typecheck script. The key's receiver may be a name, a
# property (`editor.of`), a non-null name (`scripts!`) or `?.`. The same name assigned to a
# variable, handed to a run, put in an array whose `[` follows `=`, a keyword, a spread's `...`
# or a `!` that is no non-null assertion, or inside a longer operand of `in`, still names the
# script.
echo "case: a tool that tests and reads another package's script by its name, and runs no script"
root=$(fixture tool-key-read)
printf '%s\n' '{ "name": "web", "scripts": { "test": "bun test", "typecheck": "tsc --noEmit", "check:programs": "bun tools/check-programs.ts" } }' \
  > "$root/packages/web/package.json"
mkdir -p "$root/packages/web/tools"
cat > "$root/packages/web/tools/check-programs.ts" <<'TS'
// legion: tool - prints the command of the editor's typecheck script, for a person who edits it.
import { readFileSync } from "node:fs";

function hasTypecheck(scripts: Record<string, string>): boolean {
  return "typecheck" in scripts;
}

const manifest: unknown = JSON.parse(readFileSync("../editor/package.json", "utf8"));
const scripts =
  typeof manifest === "object" && manifest !== null && "scripts" in manifest
    ? (manifest.scripts as Record<string, string> | undefined)
    : undefined;
const typecheck =
  typeof scripts === "object" && scripts !== null && "typecheck" in scripts
    ? scripts["typecheck"]
    : undefined;
const watches = scripts?.["typecheck"]?.includes("--watch") ?? false;
const command = hasTypecheck(scripts ?? {}) ? scripts!["typecheck"] : "none";
const editor = { of: scripts ?? {} };
console.log(typecheck ?? "none", watches, command, editor.of["typecheck"]);
TS
required_job "$root" check-programs '    runs-on: ubuntu-24.04
    steps:
      - name: Check the programs of the web package
        run: bun run check:programs
        working-directory: packages/web'
run_check "$root"
passes "tool-key-read: passes, since the in tests and the computed member reads run no script"
cat >> "$root/packages/web/tools/check-programs.ts" <<'TS'
const script = "typecheck";
Bun.spawnSync(["bun", "run", script]);
const lanes = ["typecheck"];
for (const lane of lanes) Bun.spawnSync(["bun", "run", lane]);
for (const lane of ["typecheck"]) Bun.spawnSync(["bun", "run", lane]);
Bun.spawnSync(["bun", "run", ...["typecheck"]]);
const none = !["typecheck"].length;
const prefixed = "lane:" + "typecheck" in scripts;
Bun.spawnSync(["bun", "run", "typecheck"]);
TS
run_check "$root"
check "tool-key-read: fails once the tool runs the script" "$(is "$status" 1)"
check "tool-key-read: names the name handed to a run" \
  "$(contains "$out" '^check-test-reach: runs: packages/web/tools/check-programs.ts:29: typecheck: the tool names the package script typecheck of packages/web/package.json in a string, and no `legion: runs - ` line')"
check "tool-key-read: names the name a variable is assigned" \
  "$(contains "$out" '^check-test-reach: runs: packages/web/tools/check-programs.ts:21: typecheck: ')"
check "tool-key-read: names the name in an array a variable is assigned" \
  "$(contains "$out" '^check-test-reach: runs: packages/web/tools/check-programs.ts:23: typecheck: ')"
check "tool-key-read: names the name in an array after a keyword, of" \
  "$(contains "$out" '^check-test-reach: runs: packages/web/tools/check-programs.ts:25: typecheck: ')"
check "tool-key-read: names the name in an array after a spread, whose dots are no ?." \
  "$(contains "$out" '^check-test-reach: runs: packages/web/tools/check-programs.ts:26: typecheck: ')"
check "tool-key-read: names the name in an array after a !, which follows no receiver" \
  "$(contains "$out" '^check-test-reach: runs: packages/web/tools/check-programs.ts:27: typecheck: ')"
check "tool-key-read: names the name inside a longer left operand of in" \
  "$(contains "$out" '^check-test-reach: runs: packages/web/tools/check-programs.ts:28: typecheck: ')"
check "tool-key-read: and not the key reads" \
  "$(is "$(contains "$out" 'check-programs.ts:\(5\|1[4578]\|20\): ')" false)"

# The not-a-test line marks only a script that acts on GitHub, a release or a deployment and
# judges no code: a harness, or a script whose header calls it a test or a proof, fails on it,
# whatever its name.
echo "case: a *.test.sh harness that carries the not-a-test line"
root=$(fixture testsh-not-a-test)
printf '#!/usr/bin/env bash\n# legion: not a test - checks the flags file by hand.\n# Reads the flags file.\necho ok\n' \
  > "$root/scripts/flags.test.sh"
run_check "$root"
check "testsh-not-a-test: fails" "$(is "$status" 1)"
check "testsh-not-a-test: names the harness" \
  "$(contains "$out" '^check-test-reach: script: scripts/flags.test.sh:2: flags.test.sh: it is a harness (\*.test.sh), and it carries `legion: not a test - `')"

echo "case: a script a workflow runs to cancel runs, with the not-a-test line"
root=$(fixture cancel-script)
printf '#!/usr/bin/env bash\n# legion: not a test - cancels the merge-group runs a newer queue entry replaced.\n# The merge-group runs the queue has replaced, cancelled one by one.\necho cancel\n' \
  > "$root/.github/scripts/cancel-replaced.sh"
cat > "$root/.github/workflows/cancel.yaml" <<'YAML'
name: Cancel
on: pull_request
jobs:
  cancel:
    runs-on: ubuntu-24.04
    steps:
      - name: Cancel the replaced runs
        run: .github/scripts/cancel-replaced.sh
YAML
run_check "$root"
passes "cancel-script: passes"

echo "case: a script not named *.test.sh whose header calls it a proof, with the not-a-test line"
root=$(fixture proof-not-a-test)
printf '#!/usr/bin/env bash\n# legion: not a test - prints what the reviewer reads.\n# A proof that the store keeps every row it was handed.\necho proof\n' \
  > "$root/scripts/store-rows.sh"
run_check "$root"
check "proof-not-a-test: fails" "$(is "$status" 1)"
check "proof-not-a-test: names the script" \
  "$(contains "$out" '^check-test-reach: script: scripts/store-rows.sh:2: store-rows.sh: its header calls it a test, a proof or a smoke test, and it carries `legion: not a test - `')"

# The list of tests given a home the tree does not give yet
# (.github/test-reach-unhomed.yaml): a finding it names passes, the same kind of finding it does
# not name fails, and an entry no finding answers fails as stale.
# unhomed <root> <finding…>: the list, one entry per finding, each with a row.
unhomed() {
  local root=$1
  shift
  printf 'unhomed:\n' > "$root/.github/test-reach-unhomed.yaml"
  for finding in "$@"; do
    printf '  - finding: "%s"\n    row: "test-value-md 9.9, a row of the fixture"\n' "$finding" \
      >> "$root/.github/test-reach-unhomed.yaml"
  done
}

echo "case: a tagged test the list of unhomed tests names"
root=$(fixture listed)
go_test_file "$root/packages/envoy/unit/nightly_test.go" unit nightly TestNightly
unhomed "$root" "tag: packages/envoy/unit/nightly_test.go: nightly"
run_check "$root"
passes "listed: the listed finding passes"
check "listed: the pass line counts the listed test" "$(contains "$out" 'but the 1 the list of unhomed tests names')"

echo "case: a tagged test of the same kind the list does not name"
root=$(fixture listed-other)
go_test_file "$root/packages/envoy/unit/nightly_test.go" unit nightly TestNightly
go_test_file "$root/packages/envoy/unit/weekly_test.go" unit weekly TestWeekly
unhomed "$root" "tag: packages/envoy/unit/nightly_test.go: nightly"
run_check "$root"
check "listed-other: fails" "$(is "$status" 1)"
check "listed-other: names the test the list does not name" \
  "$(contains "$out" '^check-test-reach: tag: packages/envoy/unit/weekly_test.go:1: weekly: ')"
check "listed-other: and not the one it names" "$(is "$(contains "$out" 'nightly_test.go')" false)"

echo "case: a listed test that a job ci-ok needs now runs"
root=$(fixture listed-stale)
go_test_file "$root/packages/envoy/unit/nightly_test.go" unit nightly TestNightly
unhomed "$root" "tag: packages/envoy/unit/nightly_test.go: nightly"
required_job "$root" nightly '    runs-on: ubuntu-24.04
    steps:
      - name: The nightly tests, now in a job ci-ok needs
        run: go test -count=1 -tags nightly ./unit/
        working-directory: packages/envoy'
run_check "$root"
check "listed-stale: fails" "$(is "$status" 1)"
check "listed-stale: names the stale entry" \
  "$(contains "$out" '^check-test-reach: listed: \.github/test-reach-unhomed\.yaml:2: tag: packages/envoy/unit/nightly_test\.go: nightly: the list names it as a test with no home yet (test-value-md 9\.9, a row of the fixture), and the search no longer finds it: a job ci-ok needs runs it now, or it is gone')"

echo "case: a list entry of no kind the search finds"
root=$(fixture listed-unreadable)
unhomed "$root" "flaky: packages/envoy/unit/unit_test.go: TestUnit"
run_check "$root"
check "listed-unreadable: exits 2" "$(is "$status" 2)"
check "listed-unreadable: names the entry" \
  "$(contains "$out" 'cannot read an input: \.github/test-reach-unhomed\.yaml:2: `flaky: packages/envoy/unit/unit_test\.go: TestUnit` is no')"

# A whole-daemon driver added under `//go:build e2e` beside the daemon's untagged tests, which the
# daemon's go test step runs, fails by its file.
echo "case: a //go:build e2e test file added to packages/daemon/internal/daemon, not listed"
root=$(fixture daemon-e2e)
mkdir -p "$root/packages/daemon"
printf 'module example.com/daemon\n\ngo 1.27\n' > "$root/packages/daemon/go.mod"
go_test_file "$root/packages/daemon/internal/daemon/daemon_test.go" daemon "" TestTheDaemonBoots
go_test_file "$root/packages/daemon/internal/daemon/new_driver_live_test.go" daemon e2e TestANewDriverLive
required_job "$root" daemon-go '    runs-on: ubuntu-24.04
    steps:
      - name: Test the daemon
        run: go test -count=1 ./...
        working-directory: packages/daemon'
run_check "$root"
check "daemon-e2e: fails" "$(is "$status" 1)"
check "daemon-e2e: names the file and its tag" \
  "$(contains "$out" '^check-test-reach: tag: packages/daemon/internal/daemon/new_driver_live_test.go:1: e2e: no required step.s go test builds packages/daemon/internal/daemon')"
check "daemon-e2e: and not the untagged test the step runs" "$(is "$(contains "$out" 'TestTheDaemonBoots')" false)"

# The computed filters' declarations: each file of .github/ci-gates is run by the module that
# calls load_gate_files, which a required step reaches, and by nothing else.
echo "case: a gate file of .github/ci-gates, run by the loader a required step runs"
root=$(fixture gate-files)
mkdir -p "$root/.github/ci-gates"
printf '# The check_flags_test filter'"'"'s gate: what job test reads.\nGATE = harness("check_flags_test")\n' \
  > "$root/.github/ci-gates/test.check_flags_test.py"
printf '"""The gates, from each file of .github/ci-gates."""\nfrom gate_loader import load_gate_files\n\nGATES = load_gate_files(globals())\n' \
  > "$root/.github/scripts/gate_data.py"
printf 'def load_gate_files(namespace):\n    return ()\n' > "$root/.github/scripts/gate_loader.py"
required_job "$root" filters '    runs-on: ubuntu-24.04
    steps:
      - name: Read the gates
        run: python3 .github/scripts/gate_data.py'
run_check "$root"
passes "gate-files: the gate file is run by the loader the required step runs"
sed -i 's|^GATES = load_gate_files(globals())$|GATES = ()|' "$root/.github/scripts/gate_data.py"
run_check "$root"
check "gate-files: with no load_gate_files call, the gate file fails" "$(is "$status" 1)"
check "gate-files: and is named" \
  "$(contains "$out" '^check-test-reach: script: .github/ci-gates/test.check_flags_test.py:1: test.check_flags_test.py: ')"

# A Bun gate whose condition cannot hold on GitHub Actions, `skipIf(<missing> && !onActions)` with
# the condition in a declaration of its own, runs its test there and fails without what it needs.
echo "case: a Bun gate that never skips on GitHub Actions"
root=$(fixture bun-on-actions)
cat > "$root/packages/web/binary.test.ts" <<'TS'
import { expect, test } from "bun:test";

const binary = process.env.FIXTURE_BINARY;
const onActions = process.env.GITHUB_ACTIONS === "true";
const skipped = binary === undefined && !onActions;

test.skipIf(skipped)("the row that needs the binary", () => {
  if (binary === undefined) throw new Error("FIXTURE_BINARY is unset on GitHub Actions");
  expect(binary).toBeTruthy();
});
TS
row "$root" FIXTURE_BINARY 'class: prerequisite' 'why: The binary the row runs, which skips off GitHub Actions and fails on it.'
row "$root" GITHUB_ACTIONS 'class: prerequisite' 'why: The row skips off GitHub Actions alone.'
run_check "$root"
passes "bun-on-actions: the gate never skips on GitHub Actions"
sed -i 's|^const skipped = binary === undefined \&\& !onActions;$|const skipped = binary === undefined;|' \
  "$root/packages/web/binary.test.ts"
run_check "$root"
check "bun-on-actions: without the Actions term the gate fails" "$(is "$status" 1)"
check "bun-on-actions: and names the file and its variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/web/binary.test.ts:[0-9]*: FIXTURE_BINARY: its row.s class is prerequisite, and this gate neither calls')"

# platform_gate <root> <condition>: a Bun test of the binary, gated by `skipIf(<condition>)`, whose
# test throws first where FIXTURE_BINARY is unset, and the prerequisite rows of the two variables
# its conditions read.
platform_gate() {
  cat > "$1/packages/web/binary.test.ts" <<TS
import { expect, test } from "bun:test";

const notLinux = process.platform !== "linux";
const binary = process.env.FIXTURE_BINARY;
const onActions = process.env.GITHUB_ACTIONS === "true";

test.skipIf($2)(
  "the row that needs the binary",
  async () => {
    if (binary === undefined) throw new Error("FIXTURE_BINARY is unset on GitHub Actions");
    expect(Bun.spawnSync([binary]).exitCode).toBe(0);
  },
);
TS
  row "$1" FIXTURE_BINARY 'class: prerequisite' 'why: The binary the row runs, which skips off GitHub Actions and fails on it.'
  row "$1" GITHUB_ACTIONS 'class: prerequisite' 'why: The row skips off GitHub Actions alone.'
}

# A Bun gate whose condition holds on GitHub Actions only through a term that reads no variable,
# `skipIf(notLinux || (<missing> && !onActions))`, runs its test there whatever the variable
# holds, and the test throws where it is missing before it uses it: it fails there without it.
echo "case: a Bun gate that skips on GitHub Actions only off Linux"
root=$(fixture bun-on-actions-off-linux)
platform_gate "$root" 'notLinux || (binary === undefined && !onActions)'
run_check "$root"
passes "bun-on-actions-off-linux: on GitHub Actions the gate skips only off Linux, and the test throws without the binary"
sed -i '/^    if (binary === undefined) throw /d' "$root/packages/web/binary.test.ts"
run_check "$root"
check "bun-on-actions-off-linux: with no throw in the test the gate fails" "$(is "$status" 1)"
check "bun-on-actions-off-linux: and names the file and GITHUB_ACTIONS" \
  "$(contains "$out" '^check-test-reach: variable: packages/web/binary.test.ts:[0-9]*: GITHUB_ACTIONS: its row.s class is prerequisite, and this gate neither calls')"

# The same gate with a term that skips on GitHub Actions too, on the variable's value, keeps the
# test out there where the variable is empty, whatever the test throws.
echo "case: a Bun gate that skips off Linux and, on GitHub Actions too, on an empty variable"
root=$(fixture bun-on-actions-empty)
platform_gate "$root" 'notLinux || (binary === undefined && !onActions) || binary === ""'
run_check "$root"
check "bun-on-actions-empty: the gate fails" "$(is "$status" 1)"
check "bun-on-actions-empty: and names the file and GITHUB_ACTIONS" \
  "$(contains "$out" '^check-test-reach: variable: packages/web/binary.test.ts:[0-9]*: GITHUB_ACTIONS: its row.s class is prerequisite, and this gate neither calls')"

# A test that points a variable at a value of its own (t.Setenv, in a fixture helper of its
# package) reads its own value back: no job must give it.
echo "case: a Go test that reads a variable its own helper set"
root=$(fixture own-setenv)
cat > "$root/packages/envoy/unit/own_file_test.go" <<'GO'
package unit

import (
	"os"
	"strings"
	"testing"
)

const fileVar = "FIXTURE_CREDENTIALS_FILE"

func pointAtAFile(t *testing.T) {
	t.Setenv(fileVar, t.TempDir()+"/credentials.json")
}

func describe(path string) string { return "the file " + fileVar + " names is unread" }

func TestTheFileIsNamedInTheError(t *testing.T) {
	pointAtAFile(t)
	path := os.Getenv(fileVar)
	got := describe(path)
	if got == "" || strings.Contains(got, path) {
		t.Fatalf("describe(%q) = %q, want the variable named and not the path", path, got)
	}
}
GO
run_check "$root"
passes "own-setenv: the read of the test's own value is no gate"
sed -i 's|^\tt.Setenv(fileVar, t.TempDir()+"/credentials.json")$|\t_ = t|' "$root/packages/envoy/unit/own_file_test.go"
run_check "$root"
check "own-setenv: with no Setenv the read is a gate, and fails" "$(is "$status" 1)"
check "own-setenv: and names the test and its variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/own_file_test.go:[0-9]*: FIXTURE_CREDENTIALS_FILE: TestTheFileIsNamedInTheError gates on it')"

# A go test that runs none of its tests (`-run '^$'`, a cache fill linking each test binary) is no
# test command in a workflow no merge waits for.
echo "case: a go test that runs no test, in a workflow no merge waits for"
root=$(fixture runs-none)
cat > "$root/.github/workflows/caches.yaml" <<'YAML'
name: Caches
on: push
jobs:
  fill:
    runs-on: ubuntu-24.04
    steps:
      - name: Start every test binary, running no test
        run: go test -count=1 -run '^$' ./...
        working-directory: packages/envoy
YAML
run_check "$root"
passes "runs-none: the step that runs no test is not read"
sed -i "s|go test -count=1 -run '^\\\$' ./...|go test -count=1 -run '^TestUnit\$' ./...|" "$root/.github/workflows/caches.yaml"
run_check "$root"
check "runs-none: the same step with a -run that selects a test fails" "$(is "$status" 1)"
check "runs-none: and names the workflow and the step" \
  "$(contains "$out" '^check-test-reach: outside: .github/workflows/caches.yaml:[0-9]*: Start every test binary, running no test: ')"

# Gates and test steps the search names and passes: an early return or a
# TestMain exit on a variable ("each assertion that runs only when such a variable is set"), a read
# in a package-level declaration or in a helper of the package's non-test source ("directly or in a
# helper"), a Bun test chosen between test and test.skip ("each test.skip"), a *.test.sh harness
# whose header uses none of the four words, a scheduled gotestsum step (a go test command under the
# wrapper this change runs every Go test step with), and a release step that runs a check script
# that no list of release checks names.
echo "case: 3 - an early return on a variable no job sets"
root=$(fixture go-early-return)
cat > "$root/packages/envoy/unit/early_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestReturnsWithoutTheServer(t *testing.T) {
	if os.Getenv("FIXTURE_EARLY") == "" {
		return
	}
	if 1+1 != 2 {
		t.Fatal("arithmetic")
	}
}
GO
run_check "$root"
check "go-early-return: fails" "$(is "$status" 1)"
check "go-early-return: names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/early_test.go:9: FIXTURE_EARLY: ')"

echo "case: 3 - a skip on the error a value package's parse of a variable returns"
root=$(fixture go-parse-error)
cat > "$root/packages/envoy/unit/parse_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
	"time"
)

func TestHoldsForTheWaitItIsGiven(t *testing.T) {
	wait, err := time.ParseDuration(os.Getenv("FIXTURE_HOLD"))
	if err != nil {
		t.Skip("FIXTURE_HOLD names no wait")
	}
	_ = wait
	if err := os.WriteFile(os.DevNull, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}
GO
run_check "$root"
check "go-parse-error: fails" "$(is "$status" 1)"
check "go-parse-error: names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/parse_test.go:11: FIXTURE_HOLD: ')"
check "go-parse-error: and reads no later err of another call as a gate" \
  "$(is "$(grep -c 'parse_test.go' <<<"$out")" 1)"

# The error of a parse that takes no read says nothing of any variable, so its skip is no gate.
echo "case: 3 - a skip on the error of a parse of a constant"
root=$(fixture go-parse-constant)
cat > "$root/packages/envoy/unit/parse_constant_test.go" <<'GO'
package unit

import (
	"strconv"
	"testing"
)

func TestCountsTheConstant(t *testing.T) {
	count, err := strconv.Atoi("12")
	if err != nil {
		t.Skip("the constant is no number")
	}
	if count != 12 {
		t.Fatal("the constant")
	}
}
GO
run_check "$root"
check "go-parse-constant: passes" "$(is "$status" 0)"
check "go-parse-constant: reports no variable" \
  "$(is "$(grep -c 'parse_constant_test.go' <<<"$out")" 0)"

echo "case: 3 - a Bun test chosen between test and test.skip on a variable no job sets"
root=$(fixture bun-ternary)
cat > "$root/packages/web/ternary.test.ts" <<'TS'
import { expect, test } from "bun:test";

const maybe = process.env.FIXTURE_TERNARY ? test : test.skip;

maybe("runs only where FIXTURE_TERNARY is set", () => {
  expect(1 + 1).toBe(2);
});
TS
run_check "$root"
check "bun-ternary: fails" "$(is "$status" 1)"
check "bun-ternary: names the file and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/web/ternary.test.ts:[0-9]*: FIXTURE_TERNARY: ')"

echo "case: 3 - a gate on a function of the package's own non-test source"
root=$(fixture go-source-helper)
cat > "$root/packages/envoy/unit/live.go" <<'GO'
package unit

import "os"

func liveEnabled() bool {
	return os.Getenv("FIXTURE_SOURCE_LIVE") != ""
}
GO
cat > "$root/packages/envoy/unit/source_helper_test.go" <<'GO'
package unit

import "testing"

func TestNeedsTheLiveServer(t *testing.T) {
	if !liveEnabled() {
		t.Skip("FIXTURE_SOURCE_LIVE names no server")
	}
}
GO
run_check "$root"
check "go-source-helper: fails" "$(is "$status" 1)"
check "go-source-helper: names the variable" "$(contains "$out" '^check-test-reach: variable: .*FIXTURE_SOURCE_LIVE: ')"

echo "case: 3 - a gate on a package-level variable a declaration initialises"
root=$(fixture go-package-initialiser)
cat > "$root/packages/envoy/unit/initialiser_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

var initialisedDSN = os.Getenv("FIXTURE_INITIALISED")

func TestNeedsTheInitialisedServer(t *testing.T) {
	if initialisedDSN == "" {
		t.Skip("FIXTURE_INITIALISED names no server")
	}
}
GO
run_check "$root"
check "go-package-initialiser: fails" "$(is "$status" 1)"
check "go-package-initialiser: names the file and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/initialiser_test.go:[0-9]*: FIXTURE_INITIALISED: ')"

echo "case: 3 - a TestMain that exits before m.Run on a variable no job sets"
root=$(fixture go-test-main-exit)
cat > "$root/packages/envoy/unit/main_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("FIXTURE_MAIN") == "" {
		os.Exit(0)
	}
	os.Exit(m.Run())
}
GO
run_check "$root"
check "go-test-main-exit: fails" "$(is "$status" 1)"
check "go-test-main-exit: names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/main_test.go:9: FIXTURE_MAIN: ')"

echo "case: 4 - a *.test.sh harness whose header uses none of the words, that no job runs"
root=$(fixture harness-no-words)
cat > "$root/scripts/drive.test.sh" <<'SH'
#!/usr/bin/env bash
# Drives the stack through a restart and asserts it answers afterwards.
set -euo pipefail
[ "$(echo answered)" = answered ]
SH
chmod +x "$root/scripts/drive.test.sh"
run_check "$root"
check "harness-no-words: fails" "$(is "$status" 1)"
check "harness-no-words: names the harness" "$(contains "$out" '^check-test-reach: script: scripts/drive.test.sh:')"

echo "case: 5 - a scheduled gotestsum step no required job runs"
root=$(fixture schedule-gotestsum)
cat > "$root/.github/workflows/nightly.yaml" <<'YAML'
name: Nightly
on:
  schedule:
    - cron: "0 3 * * *"
jobs:
  soak:
    runs-on: ubuntu-24.04
    steps:
      - name: Soak the unit tests
        run: gotestsum --format testname -- -count=50 ./unit/
        working-directory: packages/envoy
YAML
run_check "$root"
check "schedule-gotestsum: fails" "$(is "$status" 1)"
check "schedule-gotestsum: names the workflow and the step" \
  "$(contains "$out" '^check-test-reach: schedule: .github/workflows/nightly.yaml:[0-9]*: Soak the unit tests: ')"

echo "case: 8 - a release step that runs a check script, unlisted"
root=$(fixture release-script)
cat > "$root/scripts/check-packed.sh" <<'SH'
#!/usr/bin/env bash
# Checks the packed tarball before the publish job is handed it.
test -s tarball
SH
chmod +x "$root/scripts/check-packed.sh"
required_job "$root" packed '    runs-on: ubuntu-24.04
    steps:
      - name: Check the check script on a fixture tarball
        run: scripts/check-packed.sh'
cat > "$root/.github/workflows/release.yaml" <<'YAML'
name: Release
on:
  push:
    tags: ["v*"]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - name: Pack
        run: echo packed > tarball
      - name: Check the packed tarball
        run: scripts/check-packed.sh
YAML
run_check "$root"
check "release-script: fails" "$(is "$status" 1)"
check "release-script: names the workflow and the step" \
  "$(contains "$out" '^check-test-reach: release: .github/workflows/release.yaml:[0-9]*: Check the packed tarball: ')"

# The three cases: a Bun test file
# or a Playwright spec that no required step runs, a Bun test that returns early where a variable is
# unset, and a test that skips where CI is set, which every runner sets.
echo "case: 6 - a Bun test file no required step runs"
root=$(fixture bun-unrun)
mkdir -p "$root/scripts/lost"
cat > "$root/scripts/lost/lost.test.ts" <<'TS'
import { expect, test } from "bun:test";

test("a row no job runs", () => {
  expect(1 + 1).toBe(2);
});
TS
run_check "$root"
check "bun-unrun: fails" "$(is "$status" 1)"
check "bun-unrun: names the file" "$(contains "$out" '^check-test-reach: [a-z]*: scripts/lost/lost.test.ts')"

echo "case: 6 - a Playwright spec no required step runs"
root=$(fixture playwright-unrun)
mkdir -p "$root/packages/site/e2e"
cat > "$root/packages/site/e2e/lost.e2e.ts" <<'TS'
import { expect, test } from "@playwright/test";

test("a row no job runs", async () => {
  expect(1 + 1).toBe(2);
});
TS
run_check "$root"
check "playwright-unrun: fails" "$(is "$status" 1)"
check "playwright-unrun: names the file" "$(contains "$out" '^check-test-reach: [a-z]*: packages/site/e2e/lost.e2e.ts')"

echo "case: 3 - a Bun test that returns early on a variable no job sets"
root=$(fixture bun-early-return)
cat > "$root/packages/web/early.test.ts" <<'TS'
import { expect, test } from "bun:test";

test("asserts only where FIXTURE_EARLY is set", () => {
  if (!process.env.FIXTURE_EARLY) return;
  expect(1 + 1).toBe(2);
});
TS
run_check "$root"
check "bun-early-return: fails" "$(is "$status" 1)"
check "bun-early-return: names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/web/early.test.ts:4: FIXTURE_EARLY: ')"

echo "case: 3 - a Go test that skips wherever its set row's variable is set"
root=$(fixture go-skips-where-set)
cat > "$root/packages/envoy/unit/off_ci_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestRunsOnlyOffCI(t *testing.T) {
	if os.Getenv("CI") != "" {
		t.Skip("runs only off CI")
	}
}
GO
row "$root" CI 'class: set' 'jobs: [go]' 'why: GitHub sets it in every job.'
run_check "$root"
check "go-skips-where-set: fails" "$(is "$status" 1)"
check "go-skips-where-set: names the file, the gate's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/off_ci_test.go:9: CI: ')"

# A required step that runs `python3 -m unittest [options] <module>…` runs each module's file in its
# directory, a dotted name as its path, as test / "Test the search-measure helpers" runs
# scripts/search-measure's pg_test and stream_test; a sibling *_test.py the
# command does not name is a script no required step runs.
echo "case: 4 - the modules a required step's python3 -m unittest names, and a sibling it does not"
root=$(fixture unittest-modules)
mkdir -p "$root/scripts/measure/lib"
for module in tally_reads_test lib/shelf_rows_test; do
  printf '"""Tests for the measure helpers."""\nimport unittest\n' > "$root/scripts/measure/$module.py"
done
required_job "$root" measure '    runs-on: ubuntu-24.04
    steps:
      - name: Test the measure helpers
        run: python3 -m unittest -v tally_reads_test lib.shelf_rows_test
        working-directory: scripts/measure'
run_check "$root"
passes "unittest-modules: each module the step names, by its name and by its dotted path, is run"
cp "$root/scripts/measure/tally_reads_test.py" "$root/scripts/measure/stream_test.py"
run_check "$root"
check "unittest-modules: a sibling the step does not name fails" "$(is "$status" 1)"
check "unittest-modules: and is named" \
  "$(contains "$out" '^check-test-reach: script: scripts/measure/stream_test.py:1: stream_test.py: ')"
check "unittest-modules: and not the modules the step names" "$(is "$(contains "$out" 'tally_reads_test.py\|shelf_rows_test.py')" false)"

# measure_module <root> <path under scripts/measure, less .py>: a unittest module of that path.
# Its file's name must be one the search's own text names nowhere: every fixture's lint step runs
# the search, so a file that text names reads as reached whatever the case's step runs.
measure_module() {
  mkdir -p "$(dirname "$1/scripts/measure/$2")"
  printf '"""Tests for the measure helpers."""\nimport unittest\n' > "$1/scripts/measure/$2.py"
}

# script_job <root> <job id> <working-directory>: one more job ci-ok needs, whose one step runs
# the script on standard input in that directory. Each case gives the script as a here-document:
# the search reads this harness as the script its own step runs, and a here-document's lines as
# no command of it, where it would read the lines of a quoted script - a `cd`, a `bun test` - as
# the harness's own.
script_job() {
  required_job "$1" "$2" "    runs-on: ubuntu-24.04
    steps:
      - name: The script
        run: |
$(sed 's/^/          /')
        working-directory: $3"
}

# A `cd` inside a subshell moves that subshell alone, so a step that runs `(cd / && true)` and then
# `python3 -m unittest <module>` runs the module's file in its own directory, as a step that runs
# psql from `/` in a subshell before its helpers' modules does. Read as a `cd` of the whole step,
# it names a file of `/`, and the module is a script no required step runs.
echo "case: 4 - a module python3 -m unittest names after a subshell that moved"
root=$(fixture unittest-after-subshell)
measure_module "$root" tally_test
script_job "$root" measure scripts/measure <<'SH'
(cd / && true)
python3 -m unittest -v tally_test
SH
run_check "$root"
passes "unittest-after-subshell: the module is run in the step's directory, not in the subshell's"

# A group `{ … }` runs in the step's own shell, so its `cd` stays in force after it: the module is
# a file of the directory the group moved to from the step's own, the subshell before it having
# moved nothing.
echo "case: 4 - a module python3 -m unittest names after a group that moved"
root=$(fixture unittest-after-group)
measure_module "$root" lib/shelf_test
script_job "$root" measure scripts/measure <<'SH'
(cd / && true)
{ cd lib; }
python3 -m unittest -v shelf_test
SH
run_check "$root"
passes "unittest-after-group: the module is run in the directory the group moved to"

# A subshell inside a subshell: the inner one's `cd` ends at its own `)`, so the module after it is
# a file of the directory the outer one moved to, and the module after both is one of the step's.
echo "case: 4 - a module python3 -m unittest names inside a subshell, after a subshell of that one moved"
root=$(fixture unittest-nested-subshell)
measure_module "$root" lib/shelf_test
measure_module "$root" tally_test
script_job "$root" measure scripts/measure <<'SH'
(cd lib && (cd deep && true) && python3 -m unittest -v shelf_test)
python3 -m unittest -v tally_test
SH
run_check "$root"
passes "unittest-nested-subshell: each module is run in the directory of the shell that names it"

# What closes no subshell: the `)` of a `$(…)` it holds, though a `|` parts the two, and the `)`
# that ends a pattern of a `case` it holds. Each module the subshell names after one is a file of
# the directory the subshell moved to, and the module after the subshell is one of the step's.
echo "case: 4 - modules python3 -m unittest names inside a subshell that holds a command substitution or a case"
root=$(fixture unittest-subshell-holds)
measure_module "$root" lib/shelf_test
measure_module "$root" lib/arm_test
measure_module "$root" tally_test
script_job "$root" measure scripts/measure <<'SH'
(cd lib && count=$(ls | wc -l) && python3 -m unittest -v shelf_test)
(
  cd lib
  case "$RUNNER_OS" in
    Linux)
      python3 -m unittest -v arm_test
      ;;
  esac
)
python3 -m unittest -v tally_test
SH
run_check "$root"
passes "unittest-subshell-holds: neither closes the subshell, and its own ) does"

# The same for the directory of a step's `bun test`: the files it runs are those of the directory
# the group moved to from the step's own, which holds another package's.
echo "case: 6 - a Bun test a step's bun test runs after a subshell and a group that moved"
root=$(fixture bun-after-group)
mkdir -p "$root/packages/site"
printf '{ "name": "site" }\n' > "$root/packages/site/package.json"
cat > "$root/packages/site/page.test.ts" <<'TS'
import { expect, test } from "bun:test";
test("runs", () => { expect(1).toBe(1); });
TS
script_job "$root" site packages/web <<'SH'
(cd / && true)
{ cd ../site; }
bun test
SH
run_check "$root"
passes "bun-after-group: bun test runs the files of the directory the group moved to"

# seeded <root>: a Bun test of packages/web that skips without FIXTURE_SEED, the script beside it
# that sets the variable and runs the test, and the `set` row that names the script and the job
# `seeded`.
seeded() {
  cat > "$1/packages/web/seeded.test.ts" <<'TS'
import { expect, test } from "bun:test";

test.skipIf(process.env.FIXTURE_SEED === undefined)("the seeded row", () => {
  expect(1).toBe(1);
});
TS
  cat > "$1/packages/web/seed-run.sh" <<'SH'
#!/usr/bin/env bash
# Runs the seeded row with a seed of its own.
FIXTURE_SEED=/tmp/seed bun test seeded.test.ts
SH
  row "$1" FIXTURE_SEED 'class: set' 'jobs: [seeded]' 'set_by_script: packages/web/seed-run.sh' 'why: The seed seed-run.sh writes.'
}

# And for the path of a script a step runs: `./seed-run.sh` after a subshell and a group that moved
# is the script of the directory the group moved to, so the job runs the script that sets its
# row's variable, and the script's `bun test` runs there. A wrapper of .github/scripts that moves
# the same way before it runs the script is read the same way.
echo "case: 3 - a script a step runs by its path after a subshell and a group that moved"
root=$(fixture script-after-group)
seeded "$root"
script_job "$root" seeded . <<'SH'
(cd / && true)
{ cd packages/web; }
./seed-run.sh
SH
run_check "$root"
passes "script-after-group: the step runs the script of the directory the group moved to"
root=$(fixture script-after-group-in-wrapper)
seeded "$root"
cat > "$root/.github/scripts/seeded-suite.sh" <<'SH'
#!/usr/bin/env bash
# The seeded leg: its one run, from the package's directory.
(cd / && true)
{ cd packages/web; }
./seed-run.sh
SH
script_job "$root" seeded . <<'SH'
.github/scripts/seeded-suite.sh
SH
run_check "$root"
passes "script-after-group-in-wrapper: the wrapper runs the script of the directory its group moved to"


# A Bun test step wrapped in .github/scripts/bun_test_run.py (every Bun test step of ci.yaml's run,
# alone or behind harness-pool.sh start, and with a local variable naming the package script, as
# ci-job-envoy-client.yaml does) runs its bun test or bun run command.
echo "case: 6 - bun test and bun run behind bun_test_run.py, harness-pool.sh and a step scalar"
root=$(fixture bun-test-run-wrapper)
mkdir -p "$root/packages/wrapped"
cat > "$root/packages/wrapped/package.json" <<'JSON'
{ "name": "wrapped", "scripts": { "test:main": "bun test main.test.ts" } }
JSON
for f in main.test.ts direct.test.ts; do
  cat > "$root/packages/wrapped/$f" <<'TS'
import { expect, test } from "bun:test";
test("runs", () => { expect(1).toBe(1); });
TS
done
required_job "$root" wrapped '    runs-on: ubuntu-24.04
    steps:
      - name: Run wrapped bun scripts
        run: |
          main=test:main
          TMPDIR=/tmp ../../.github/scripts/bun_test_run.py test bun run "$main"
          ../../.github/scripts/harness-pool.sh start direct ../../.github/scripts/bun_test_run.py direct bun test direct.test.ts
        working-directory: packages/wrapped'
run_check "$root"
passes "bun-test-run-wrapper: bun_test_run.py behind env, harness-pool.sh and a step scalar runs its test files"

# A helper of another package of the module, in its non-test source, that skips on the value a
# test reads and hands it, through a constant of that package, as benchtime.Timing(t,
# os.Getenv(benchtime.TimingEnv)) is in packages/envoy/internal/dispatch: the call is the test's
# gate on the variable the constant names in that package's source, not on a constant of the same
# name its external tests declare. The negative control: the helper that never skips on the value
# gates nothing. A helper that skips before it returns what it opens (benchtime.Open) gates too.
echo "case: 3 - a helper of another package that skips on the value a test reads through that package's constant"
root=$(fixture go-cross-package-helper)
mkdir -p "$root/packages/envoy/a" "$root/packages/envoy/b"
cat > "$root/packages/envoy/b/b.go" <<'GO'
package b

import "testing"

// Name names the variable Gate's callers read.
const Name = "FIXTURE_CROSS"

// Gate skips t where v, what Name names, is empty.
func Gate(t testing.TB, v string) {
	t.Helper()
	if v == "" {
		t.Skip(Name + " is unset")
	}
}
GO
cat > "$root/packages/envoy/b/b_test.go" <<'GO'
package b_test

import "testing"

const Name = "FIXTURE_NOT_CROSS"

func TestB(t *testing.T) {
	_ = Name
}
GO
cat > "$root/packages/envoy/a/a_test.go" <<'GO'
package a

import (
	"os"
	"testing"

	"example.com/envoy/b"
)

func TestCrossesIntoB(t *testing.T) {
	b.Gate(t, os.Getenv(b.Name))
}
GO
run_check "$root"
check "go-cross-package-helper: fails" "$(is "$status" 1)"
check "go-cross-package-helper: names the call's line and the variable b's source names" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/a/a_test.go:11: FIXTURE_CROSS: TestCrossesIntoB gates on it and no row')"
check "go-cross-package-helper: and not the constant b's external tests declare" \
  "$(is "$(contains "$out" 'FIXTURE_NOT_CROSS')" false)"
cat > "$root/packages/envoy/b/b.go" <<'GO'
package b

import "testing"

// Name names the variable Gate's callers read.
const Name = "FIXTURE_CROSS"

// Gate logs where v, what Name names, is empty, and runs on.
func Gate(t testing.TB, v string) {
	t.Helper()
	if v == "" {
		t.Log(Name + " is unset, so the row reads its default")
	}
}
GO
run_check "$root"
passes "go-cross-package-helper: a helper that never skips on the value gates nothing"
cat >> "$root/packages/envoy/b/b.go" <<'GO'

// Runner is what Open opens.
type Runner struct{ url string }

// Open skips t where url, what Name names, is empty, and opens a runner on it otherwise.
func Open(t testing.TB, url string) *Runner {
	t.Helper()
	if url == "" {
		t.Skip(Name + " names no database")
	}
	return &Runner{url: url}
}
GO
cat >> "$root/packages/envoy/a/a_test.go" <<'GO'

func TestOpensThroughB(t *testing.T) {
	runner := b.Open(t, os.Getenv(b.Name))
	_ = runner
}
GO
run_check "$root"
check "go-cross-package-helper: a helper that skips before it returns a runner fails" "$(is "$status" 1)"
check "go-cross-package-helper: names that call's line and the variable" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/a/a_test.go:15: FIXTURE_CROSS: TestOpensThroughB gates on it and no row')"

# A script a test file names in its skip message, in a package a required step builds under the
# file's tag while its -run leaves the file's test out, as ci-job-plugin-pack.yaml's
# step-models-chain builds packages/daemon/internal/daemon's retro_after_close_live_test.go, whose
# skip names scripts/e2e/retro-after-close.sh: the file runs nothing there, so the script is
# reached by no step. Once the step's -run takes the test in, the file runs, and so does the
# script it names, as this search reads a mention.
echo "case: 4 - a script named by a test file whose test no required step's -run takes in"
root=$(fixture script-named-by-unrun-test)
cat > "$root/scripts/drive-live.sh" <<'SH'
#!/usr/bin/env bash
# The live proof of the driver, which runs TestDriverLive.
echo drive
SH
cat > "$root/packages/envoy/unit/driver_live_test.go" <<'GO'
//go:build e2e

package unit

import "testing"

func TestDriverLive(t *testing.T) {
	t.Skip("scripts/drive-live.sh starts the stack and runs this driver")
}
GO
go_test_file "$root/packages/envoy/unit/chain_live_test.go" unit e2e TestTheChainLive
required_job "$root" e2e-chain '    runs-on: ubuntu-24.04
    steps:
      - name: The chain
        run: go test -count=1 -tags e2e -run '"'"'^TestTheChainLive$'"'"' ./unit/
        working-directory: packages/envoy'
run_check "$root"
check "script-named-by-unrun-test: fails" "$(is "$status" 1)"
check "script-named-by-unrun-test: names the script" \
  "$(contains "$out" '^check-test-reach: script: scripts/drive-live.sh:1: drive-live.sh: ')"
check "script-named-by-unrun-test: and the test the step builds and leaves out" \
  "$(contains "$out" '^check-test-reach: unrun: packages/envoy/unit/driver_live_test.go:[0-9]*: TestDriverLive: ')"
sed -i "s#-run '^TestTheChainLive\$'#-run '^(TestTheChainLive|TestDriverLive)\$'#" "$root/.github/workflows/ci.yaml"
run_check "$root"
passes "script-named-by-unrun-test: once the step runs the test, the script its file names is reached"

# A read assigned to one field of a struct is held by that field alone: an `if` that checks the
# error of a call on another field (its init statement assigning that field and `err`, which the
# condition does not read) gates on nothing. A field that holds the read and is then tested gates.
echo "case: 3 - a helper that sets one field from a variable, then checks the error of a call on another field"
root=$(fixture go-field-path)
cat > "$root/packages/envoy/unit/stack_test.go" <<'GO'
package unit

import (
	"os"
	"path/filepath"
	"testing"
)

type config struct {
	url string
}

type store struct{}

func (s *store) ping(name string) error { return nil }

type stack struct {
	logs string
	cfg  config
	db   *store
}

func open(url string) (*store, error) { return &store{}, nil }

func startStack(t *testing.T) *stack {
	t.Helper()
	s := &stack{cfg: config{url: "postgres://stack"}}
	if logs := os.Getenv("FIXTURE_LOGS"); logs != "" {
		s.logs = filepath.Dir(logs)
	}
	var err error
	if s.db, err = open(s.cfg.url); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	if err := s.db.ping(t.Name()); err != nil {
		t.Fatalf("ping the store: %v", err)
	}
	return s
}

func TestUsesTheStack(t *testing.T) {
	_ = startStack(t)
}
GO
run_check "$root"
passes "go-field-path: a field set from a read, then the error of a call on another field, is no gate"

echo "case: 3 - a field that holds a read and is then tested with a skip"
root=$(fixture go-field-tested)
cat > "$root/packages/envoy/unit/evidence_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

type proof struct {
	evidence string
	st       string
}

func TestKeepsItsEvidence(t *testing.T) {
	p := &proof{st: "store"}
	p.evidence = os.Getenv("FIXTURE_EVIDENCE")
	if p.evidence == "" {
		t.Skip("FIXTURE_EVIDENCE names no file")
	}
}
GO
run_check "$root"
check "go-field-tested: fails" "$(is "$status" 1)"
check "go-field-tested: names the skip on the field by its file, line, variable and test" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/evidence_test.go:16: FIXTURE_EVIDENCE: TestKeepsItsEvidence gates on it')"

# A test its package's tests start again as a child process, which skips first unless its own
# helper variable is set, assigns a package variable only in that child: in the test process the
# variable keeps the value it starts with, so another test that asserts on it gates on nothing,
# and neither does one that a function only that helper calls assigns.
echo "case: 3 - a package variable only a child helper test assigns from a read, itself or through a function only it calls"
root=$(fixture go-child-helper-variable)
cat > "$root/packages/envoy/unit/drain.go" <<'GO'
package unit

import "time"

var drainBound = 10 * time.Second

var readWindow time.Duration
GO
cat > "$root/packages/envoy/unit/drain_test.go" <<'GO'
package unit

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestDrainsInTime(t *testing.T) {
	started := time.Now()
	command := exec.Command("sh", "-c", "FIXTURE_HELPER=1 FIXTURE_BOUND=100ms "+os.Args[0]+" -test.run=^TestDrainHelper$")
	out, err := command.CombinedOutput()
	if waited := time.Since(started); err != nil || waited > drainBound+readWindow {
		t.Fatalf("the helper waited %s: %v: %s", waited, err, out)
	}
}

func TestDrainHelper(t *testing.T) {
	if os.Getenv("FIXTURE_HELPER") == "" {
		t.Skip("subprocess helper")
	}
	if bound := os.Getenv("FIXTURE_BOUND"); bound != "" {
		d, err := time.ParseDuration(bound)
		if err != nil {
			t.Fatal(err)
		}
		drainBound = d
	}
	setWindow()
}

func setWindow() {
	if window := os.Getenv("FIXTURE_WINDOW"); window != "" {
		readWindow, _ = time.ParseDuration(window)
	}
}
GO
run_check "$root"
passes "go-child-helper-variable: a package variable only a child helper test assigns from a read is no gate in another test"

echo "case: 3 - a package variable TestMain or an ordinary test assigns from a read, then tested with a skip"
root=$(fixture go-snapshot-variable)
cat > "$root/packages/envoy/unit/snapshot_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

var snapshotDSN, ordinaryDSN string

func TestMain(m *testing.M) {
	snapshotDSN = os.Getenv("FIXTURE_SNAPSHOT")
	os.Exit(m.Run())
}

func TestTakesTheOrdinaryServer(t *testing.T) {
	ordinaryDSN = os.Getenv("FIXTURE_ORDINARY")
}

func TestNeedsBothServers(t *testing.T) {
	if snapshotDSN == "" {
		t.Skip("FIXTURE_SNAPSHOT names no server")
	}
	if ordinaryDSN == "" {
		t.Skip("FIXTURE_ORDINARY names no server")
	}
}
GO
run_check "$root"
check "go-snapshot-variable: fails" "$(is "$status" 1)"
check "go-snapshot-variable: names the skip on what TestMain assigns" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/snapshot_test.go:20: FIXTURE_SNAPSHOT: TestNeedsBothServers gates on it')"
check "go-snapshot-variable: and the skip on what an ordinary test assigns" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/snapshot_test.go:23: FIXTURE_ORDINARY: TestNeedsBothServers gates on it')"

# A read that only gives the value an assertion's own comparison expects asserts on what the test
# holds, joined to other terms that hold no read; one on the side the condition tests, with a
# branch that skips, gates.
echo "case: 3 - a variable that only feeds the value an assertion's comparison expects"
root=$(fixture go-expected-value)
cat > "$root/packages/envoy/unit/expected_test.go" <<'GO'
package unit

import (
	"os"
	"strings"
	"testing"
)

func TestReadsTheExpectedName(t *testing.T) {
	want := strings.TrimSpace(os.Getenv("FIXTURE_EXPECTED"))
	got := []string{"name"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %v, want [%s]", got, want)
	}
}
GO
run_check "$root"
passes "go-expected-value: a read that only feeds the expected value of an assertion's comparison is no gate"

echo "case: 3 - a read on the tested side of a comparison whose branch skips"
root=$(fixture go-tested-side)
cat > "$root/packages/envoy/unit/mode_test.go" <<'GO'
package unit

import (
	"os"
	"testing"
)

func TestRunsOnlyInItsMode(t *testing.T) {
	want := "fast"
	if got := os.Getenv("FIXTURE_MODE"); got != want {
		t.Skipf("FIXTURE_MODE is %q, not %q", got, want)
	}
}
GO
run_check "$root"
check "go-tested-side: fails" "$(is "$status" 1)"
check "go-tested-side: names the comparison whose branch skips by its file, line, variable and test" \
  "$(contains "$out" '^check-test-reach: variable: packages/envoy/unit/mode_test.go:10: FIXTURE_MODE: TestRunsOnlyInItsMode gates on it')"

# A script a required step runs that sources a set_by_script script by its path from the checkout's
# root (`. "$root/lib/x.sh"`, root its own `$(dirname "$0")` and depth) runs that script in its
# shell, and so its job sets what that script sets.
echo "case: 3 - a set_by_script script that a required step's script sources from the checkout's root"
root=$(fixture set-by-sourced-script)
cat > "$root/packages/web/sourced.test.ts" <<'TS'
import { expect, test } from "bun:test";

test.skipIf(process.env.FIXTURE_SOURCED === undefined)("the sourced row", () => {
  expect(1).toBe(1);
});
TS
mkdir -p "$root/lib"
cat > "$root/lib/x.sh" <<'SH'
#!/usr/bin/env bash
# The setup the sourced check reads: the seed of its row.
export FIXTURE_SOURCED=/tmp/sourced
SH
cat > "$root/scripts/sourced-check.sh" <<'SH'
#!/usr/bin/env bash
# Prints the seed the setup it sources gives.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
. "$root/lib/x.sh"
echo "seed: $FIXTURE_SOURCED"
SH
required_job "$root" sourced '    runs-on: ubuntu-24.04
    steps:
      - name: Sourced run
        run: scripts/sourced-check.sh'
row "$root" FIXTURE_SOURCED 'class: set' 'jobs: [sourced]' 'set_by_script: lib/x.sh' 'why: The seed lib/x.sh exports into the script that sources it.'
run_check "$root"
passes "set-by-sourced-script: a script that the script a named job runs sources from the root sets what it sets"
check "set-by-sourced-script: and the sourced script is reached" "$(is "$(contains "$out" 'script: lib/x.sh')" false)"

echo "case: 3 - a set_by_script script sourced through a variable the search cannot tie to the checkout's root"
root=$(fixture set-by-unresolved-source)
cat > "$root/packages/web/unresolved.test.ts" <<'TS'
import { expect, test } from "bun:test";

test.skipIf(process.env.FIXTURE_UNRESOLVED === undefined)("the unresolved row", () => {
  expect(1).toBe(1);
});
TS
mkdir -p "$root/lib"
cat > "$root/lib/y.sh" <<'SH'
#!/usr/bin/env bash
# The setup the unresolved check reads: the seed of its row.
export FIXTURE_UNRESOLVED=/tmp/unresolved
SH
cat > "$root/scripts/unresolved-check.sh" <<'SH'
#!/usr/bin/env bash
# Prints the seed the setup it sources gives.
set -euo pipefail
somewhere=${FIXTURE_SETUP_DIR:-/opt/setup}
. "$somewhere/lib/y.sh"
echo "seed: $FIXTURE_UNRESOLVED"
SH
required_job "$root" unresolved '    runs-on: ubuntu-24.04
    steps:
      - name: Unresolved run
        run: scripts/unresolved-check.sh'
row "$root" FIXTURE_UNRESOLVED 'class: set' 'jobs: [unresolved]' 'set_by_script: lib/y.sh' 'why: The seed lib/y.sh exports into the script that sources it.'
run_check "$root"
check "set-by-unresolved-source: a source through a variable not tied to the root fails" "$(is "$status" 1)"
check "set-by-unresolved-source: naming the script no named job runs" \
  "$(contains "$out" 'FIXTURE_UNRESOLVED: no step of a job its row names runs lib/y.sh, which sets it')"
sed -i 's|^somewhere=.*$|somewhere=$(cd "$(dirname "$0")" \&\& pwd)|' "$root/scripts/unresolved-check.sh"
run_check "$root"
check "set-by-unresolved-source: and so does one through the script's directory, which is not the root" \
  "$(contains "$out" 'FIXTURE_UNRESOLVED: no step of a job its row names runs lib/y.sh, which sets it')"
sed -i 's|^somewhere=.*$|somewhere=$(cd "$(dirname "$0")/.." \&\& pwd)|' "$root/scripts/unresolved-check.sh"
run_check "$root"
passes "set-by-unresolved-source: once the variable is the script's checkout root, the source runs the script"

summary "check-test-reach.sh"
