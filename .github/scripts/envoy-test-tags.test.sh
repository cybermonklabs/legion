#!/usr/bin/env bash
# Tests for envoy_test_tags.py, the check that each go test or go vet of the Envoy module passes
# testhooks.
#
# Each case builds a fixture tree under a temporary directory, which is no git checkout, so the
# check walks it, and runs the real check over it with --root: each form it must find fails,
# naming its file and line; each form it must leave alone passes; a stale exception, a malformed
# one and a command whose module is unknown fail; the committed exception list parses; and
# --controls over fixture copies of the four control files names each control and refuses a stale
# one.
#
# Run from anywhere: .github/scripts/envoy-test-tags.test.sh
# CI runs it as //.github/scripts:envoy_test_tags_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root"
  echo "$root"
}

# tree <name>: a fixture tree holding the go.mod of the Envoy, infra and daemon modules.
tree() {
  local root
  root=$(fixture "$1")
  mkdir -p "$root/packages/envoy/infra" "$root/packages/daemon" "$root/.github/scripts" "$root/scripts"
  printf 'module github.com/sjawhar/envoy\n\ngo 1.24\n' > "$root/packages/envoy/go.mod"
  printf 'module github.com/sjawhar/envoy/infra\n\ngo 1.24\n' > "$root/packages/envoy/infra/go.mod"
  printf 'module github.com/sjawhar/legion\n\ngo 1.24\n' > "$root/packages/daemon/go.mod"
  echo "$root"
}

# run_check <root> [option...]: runs the check over the tree; its output in $out, its exit in $status.
run_check() {
  local root=$1
  shift
  status=0
  out=$(python3 "$script_dir/envoy_test_tags.py" --root "$root" "$@" 2>&1) || status=$?
}

echo "case: each form of an untagged envoy command fails, naming its file and line"
root=$(tree finds)
mkdir -p "$root/packages/envoy/scripts" "$root/packages/dispatch" "$root/scripts/gocheck" "$root/.github/workflows" "$root/bazel"
cat > "$root/packages/envoy/scripts/direct.sh" <<'SH'
#!/usr/bin/env bash
go test -count=1 ./...
SH
cat > "$root/scripts/minus-c.sh" <<'SH'
#!/usr/bin/env bash
root=$(git rev-parse --show-toplevel)
go -C "$root/packages/envoy" test -c -o /dev/null ./cmd/dispatch
SH
cat > "$root/scripts/cd-subshell.sh" <<'SH'
#!/usr/bin/env bash
(cd "$ENVOY_DIR" && go test ./internal/...)
SH
cat > "$root/scripts/wrapper.sh" <<'SH'
#!/usr/bin/env bash
# go_tests ARG... runs go test in the step's directory.
go_tests() {
  go test "$@"
}
step() {
  local dir=$1
  shift
  (cd "$dir" && "$@")
}
envoy=$root/packages/envoy
step "$envoy" go_tests -count=1 ./internal/dispatch/store/
SH
cat > "$root/scripts/env-wrapper.sh" <<'SH'
#!/usr/bin/env bash
timeout 600 env GOWORK=off go -C packages/envoy vet ./...
SH
cat > "$root/scripts/goflags.sh" <<'SH'
#!/usr/bin/env bash
GOFLAGS=-tags=e2e go -C packages/envoy test ./cmd/dispatch
SH
cat > "$root/scripts/bash-c.sh" <<'SH'
#!/usr/bin/env bash
bash -c 'cd packages/envoy && go test ./...'
SH
cat > "$root/scripts/array.sh" <<'SH'
#!/usr/bin/env bash
command=(go test -count=1 ./...)
(cd packages/envoy && "${command[@]}")
SH
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: push
jobs:
  envoy:
    runs-on: ubuntu-latest
    steps:
      - name: Test
        working-directory: packages/envoy
        run: |
          echo "go test runs next"
          go test -count=1 ./...
YAML
cat > "$root/packages/dispatch/package.json" <<'JSON'
{
  "name": "dispatch",
  "scripts": {
    "test:go": "cd ../envoy && go test ./internal/dispatch/..."
  }
}
JSON
cat > "$root/scripts/spawn.ts" <<'TS'
import { join } from "node:path";
const root = join(import.meta.dir, "..");
const pmdoc = join(root, "packages", "envoy", "internal", "dispatch", "pmdoc");
// Bun.spawnSync(["go", "test", "."]) in a comment is not read.
const built = Bun.spawnSync(["go", "test", "-c", "-o", "/tmp/pmdoc.test", "."], {
  cwd: pmdoc,
});
TS
cat > "$root/scripts/gocheck/check.go" <<'GO'
package gocheck

import (
	"os/exec"
	"path/filepath"
)

func vet(root string) error {
	cmd := exec.Command("go", "vet", "./...")
	cmd.Dir = filepath.Join(root, "packages", "envoy")
	return cmd.Run()
}
GO
cat > "$root/scripts/run.py" <<'PY'
import os
import subprocess

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
subprocess.run(["go", "test", "./..."], cwd=os.path.join(ROOT, "packages", "envoy"), check=True)
PY
cat > "$root/packages/envoy/BUILD.bazel" <<'BZL'
with_tools_test(
    name = "go_vet_e2e",
    args = [
        "--in",
        "packages/envoy",
        "--",
        "go",
        "vet",
        "-tags",
        "e2e",
        "./...",
    ],
)
BZL
cat > "$root/bazel/defs.bzl" <<'BZL'
def envoy_check(name):
    """Runs the envoy module's go test; a docstring, which is not read."""
    native.sh_test(
        name = name,
        args = [
            "-c",
            "cd packages/envoy && " +
            "go test ./internal/...",
        ],
    )
BZL
run_check "$root"
check "the check exits 1" "$(is "$status" 1)"
check "a direct command in packages/envoy" "$(contains "$out" '^FAIL packages/envoy/scripts/direct.sh:2: go test -count=1 ./...: tags none: lacks testhooks$')"
check "go -C into packages/envoy" "$(contains "$out" '^FAIL scripts/minus-c.sh:3: .*: tags none: lacks testhooks$')"
check "a cd subshell into a directory whose variable names envoy" "$(contains "$out" '^FAIL scripts/cd-subshell.sh:2: ')"
check "a wrapper function, at its go line, from its caller's directory" "$(contains "$out" '^FAIL scripts/wrapper.sh:4: go test "\$@": tags none: lacks testhooks$')"
check "an env and timeout wrapper" "$(contains "$out" '^FAIL scripts/env-wrapper.sh:2: ')"
check "a GOFLAGS assignment's tags, which lack testhooks" "$(contains "$out" '^FAIL scripts/goflags.sh:2: .*: tags e2e: lacks testhooks$')"
check "bash -c's text" "$(contains "$out" '^FAIL scripts/bash-c.sh:2: go test ./...: ')"
check "an array, from the directory it runs in" "$(contains "$out" '^FAIL scripts/array.sh:2: go test -count=1 ./...: ')"
check "a workflow step in its working-directory" "$(contains "$out" '^FAIL .github/workflows/ci.yaml:11: go test -count=1 ./...: ')"
check "a package.json script, from the package's directory" "$(contains "$out" '^FAIL packages/dispatch/package.json:4: go test ./internal/dispatch/...: ')"
check "a TypeScript spawn whose cwd const names packages/envoy" "$(contains "$out" '^FAIL scripts/spawn.ts:5: go test -c -o /tmp/pmdoc.test .: ')"
check "a Go exec.Command whose Dir names packages/envoy" "$(contains "$out" '^FAIL scripts/gocheck/check.go:9: go vet ./...: ')"
check "a Python argv list whose cwd names packages/envoy" "$(contains "$out" '^FAIL scripts/run.py:5: go test ./...: ')"
check "a Bazel macro's args, with their own tags" "$(contains "$out" '^FAIL packages/envoy/BUILD.bazel:7: go vet -tags e2e ./...: tags e2e: lacks testhooks$')"
check "a Bazel string command, at its go line" "$(contains "$out" '^FAIL bazel/defs.bzl:8: ')"
check "each of the 15 commands, and no other, fails" "$(is "$(grep -c '^FAIL' <<<"$out")" 15)"
check "the summary counts them" "$(contains "$out" '^envoy_test_tags: 15 commands read, 15 envoy commands, 0 of 0 exceptions used, 15 failures$')"

echo "case: messages, comments, heredocs, other modules, tagged commands and an exception pass"
root=$(tree leaves)
mkdir -p "$root/packages/envoy/scripts" "$root/packages/envoy/internal/hooks"
cat > "$root/packages/envoy/scripts/quiet.sh" <<'SH'
#!/usr/bin/env bash
echo "go test exited 1"
# go test ./... is how a person runs it by hand.
cat <<'EOF'
go test ./...
EOF
printf '%s\n' 'go vet ./...'
SH
cat > "$root/scripts/other-modules.sh" <<'SH'
#!/usr/bin/env bash
go -C packages/daemon test -tags e2e ./internal/daemon
(cd packages/envoy/infra && go test ./...)
SH
cat > "$root/packages/envoy/internal/hooks/hooks_test.go" <<'GO'
package hooks

import (
	"os/exec"
	"testing"

	"github.com/sjawhar/envoy/internal/testcheckout"
)

func TestBuild(t *testing.T) {
	cmd := exec.Command("go", "test", "-tags", testcheckout.Tags, "-count=1", ".")
	_ = cmd
}
GO
cat > "$root/scripts/tagged.sh" <<'SH'
#!/usr/bin/env bash
go -C packages/envoy test -tags e2e,testhooks ./cmd/dispatch
# module_tags <dir>: the -tags argument of a go command in dir, one word a line.
module_tags() {
  case $1/ in
  packages/envoy/infra/*) ;;
  packages/envoy/*) printf '%s\n' -tags testhooks ;;
  esac
}
d=packages/envoy/internal/x
mapfile -t line_tags < <(module_tags "$d")
go -C "$d" test "${line_tags[@]}" .
SH
cat > "$root/packages/envoy/scripts/tags-var.sh" <<'SH'
#!/usr/bin/env bash
tags=odatrace,testhooks
go test -race -tags "$tags" ./internal/bus/
SH
cat > "$root/packages/envoy/scripts/prod.sh" <<'SH'
#!/usr/bin/env bash
go test -count=1 ./prod/
SH
{
  echo '# The fixture production run.'
  printf '%s\t%s\t%s\n' packages/envoy/scripts/prod.sh 'go test -count=1' "The fixture's production run, untagged by design."
} > "$root/.github/scripts/envoy-test-tags-exceptions.txt"
run_check "$root"
check "the check exits 0" "$(is "$status" 0)"
check "it prints no failure" "$(is "$(grep -c '^FAIL' <<<"$out" || true)" 0)"
check "it reads the 7 commands, 5 of them envoy's, and the exception excuses one" \
  "$(contains "$out" '^envoy_test_tags: 7 commands read, 5 envoy commands, 1 of 1 exceptions used, 0 failures$')"

echo "case: an unknown module, a stale exception and a malformed one fail"
root=$(tree stale-unknown)
cat > "$root/scripts/unknown.sh" <<'SH'
#!/usr/bin/env bash
go -C "$somewhere" test ./...
go -C "$somewhere" test -tags testhooks ./...
SH
{
  printf '%s\t%s\t%s\n' packages/envoy/scripts/gone.sh '*' 'A script the tree no longer holds.'
  printf '%s\t%s\n' scripts/unknown.sh 'go test'
} > "$root/.github/scripts/envoy-test-tags-exceptions.txt"
run_check "$root"
check "the check exits 1" "$(is "$status" 1)"
check "an untagged command whose module no step names fails as module unknown" \
  "$(contains "$out" '^FAIL scripts/unknown.sh:2: go -C "\$somewhere" test ./...: tags none: module unknown$')"
check "the same command with testhooks passes" "$(is "$(grep -c '^FAIL scripts/unknown.sh:3:' <<<"$out" || true)" 0)"
check "an exception that excuses no command fails as stale" \
  "$(contains "$out" '^FAIL .github/scripts/envoy-test-tags-exceptions.txt:1: stale exception: packages/envoy/scripts/gone.sh ')"
check "an exception with no reason fails as malformed" \
  "$(contains "$out" '^FAIL .github/scripts/envoy-test-tags-exceptions.txt:2: malformed exception')"
check "the summary counts three failures" "$(contains "$out" '^envoy_test_tags: 2 commands read, 0 envoy commands, 0 of 1 exceptions used, 3 failures$')"

echo "case: the committed exception list parses, and over a tree of none of its commands each entry is stale"
root=$(tree committed)
cp "$script_dir/envoy-test-tags-exceptions.txt" "$root/.github/scripts/"
entries=$(grep -c -v -e '^#' -e '^[[:space:]]*$' "$script_dir/envoy-test-tags-exceptions.txt")
run_check "$root"
check "the list holds entries" "$(is "$((entries > 0))" 1)"
check "no entry is malformed" "$(is "$(grep -c 'malformed exception' <<<"$out" || true)" 0)"
check "each entry is stale" "$(is "$(grep -c 'stale exception' <<<"$out")" "$entries")"

# control_files <root>: fixture copies of the four control files, each holding its fix as the
# tree does, in the context that gives its command its module.
control_files() {
  local root=$1
  mkdir -p "$root/packages/proof-editor/scripts" "$root/scripts/dispatch" "$root/scripts/e2e"
  cat > "$root/packages/proof-editor/scripts/parity-fuzz.ts" <<'TS'
import { join } from "node:path";
const repository = join(import.meta.dir, "..", "..", "..");
const pmdoc = join(repository, "packages", "envoy", "internal", "dispatch", "pmdoc");
const binary = join("/tmp", "pmdoc.test");
const built = Bun.spawnSync(["go", "test", "-c", "-tags", "testhooks", "-o", binary, "."], {
  cwd: pmdoc,
});
TS
  cat > "$root/scripts/dispatch/display-read-census.ts" <<'TS'
import { join } from "node:path";
const REPO = join(import.meta.dir, "..", "..");
const GO_MODULE = join(REPO, "packages/envoy");
const GO_PACKAGE = "./internal/dispatch/pmdoc";
export async function classify(dir: string): Promise<void> {
  for (const shard of [dir]) {
      await run(
        [
          "go",
          "test",
          "-tags",
          "testhooks",
          GO_PACKAGE,
          "-run",
          "^TestDifferentialDump$",
          "-count=1",
        ],
        GO_MODULE,
        join(shard, "go.log")
      );
  }
}
TS
  cat > "$root/scripts/red-at-base.sh" <<'SH'
#!/usr/bin/env bash
# module_tags <dir>: the -tags argument of a go command in dir, one word a line.
module_tags() {
  case ${1#./}/ in
  packages/envoy/infra/*) ;;
  packages/envoy/*) printf '%s\n' -tags testhooks ;;
  esac
}
mapfile -t line_tags < <(module_tags "$dir")
run_in "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" test -json -count=1 "${line_tags[@]}" -run "$test" .
SH
  cat > "$root/scripts/e2e/dispatch-github-verified.sh" <<'SH'
#!/usr/bin/env bash
go_tests() {
  go test -tags testhooks "$@"
}
envoy=$dispatch_tree/packages/envoy
step go-store c-snippet "$envoy" go_tests -count=1 ./internal/dispatch/store/
SH
}

echo "case: --controls names each control with its fix reverted"
root=$(tree controls)
control_files "$root"
run_check "$root" --controls
check "the controls exit 0" "$(is "$status" 0)"
check "the spawn without its tags is named" "$(contains "$out" '^control packages/proof-editor/scripts/parity-fuzz.ts:5: named')"
check "the wrapped argv without its tags is named at its go line" "$(contains "$out" '^control scripts/dispatch/display-read-census.ts:9: named')"
check "the red-at-base line without its tags is named" "$(contains "$out" '^control scripts/red-at-base.sh:10: named')"
check "the wrapper without its tags is named from its callers' directory" "$(contains "$out" '^control scripts/e2e/dispatch-github-verified.sh:3: named')"
run_check "$root"
check "with each fix in place, the check passes the four files, reading each command" \
  "$(contains "$out" '^envoy_test_tags: 4 commands read, 3 envoy commands, 0 of 0 exceptions used, 0 failures$')"

echo "case: a control whose fixed text the tree no longer holds is refused as stale"
root=$(tree controls-stale)
control_files "$root"
sed -i 's/"-tags", "testhooks", //' "$root/packages/proof-editor/scripts/parity-fuzz.ts"
run_check "$root" --controls
check "the controls exit 1" "$(is "$status" 1)"
check "the stale control is named" "$(contains "$out" '^FAIL control packages/proof-editor/scripts/parity-fuzz.ts: control stale')"
check "the other three are still named" "$(is "$(grep -c '^control .*: named' <<<"$out")" 3)"

echo "case: a usage error exits 2"
run_check "$work/no-such-tree"
check "a --root that is no directory exits 2" "$(is "$status" 2)"
run_check "$work" --no-such-option
check "an unknown option exits 2" "$(is "$status" 2)"

summary "envoy_test_tags.py"
