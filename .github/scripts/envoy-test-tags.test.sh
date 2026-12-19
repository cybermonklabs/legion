#!/usr/bin/env bash
# Tests for envoy_test_tags.py, the check that each go test or go vet of the Envoy module passes
# testhooks.
#
# Each case builds a fixture tree under a temporary directory, which, but for --base's, is no git
# checkout, so the check walks it, and runs the real check over it with --root: each form it must
# find fails, naming its file and line; each form it must leave alone passes; a directory it cannot
# read leaves the module unknown, and a command whose module is unknown fails; exceptions excuse
# their exact command, Bazel's by target, as many times as their count says; a go command a
# variable holds, the root's go.work, a wrapper's calls, the models manifest, words that are no
# tags and a heredoc a shell runs read as they run; go applies a command's last -tags value, and
# GOFLAGS's only where the command line passes none; bash option clusters, a brace group's cd and a
# step_test's directory read as they run; an append under any guard does not count; the committed
# exception list parses; fixture copies of five fixes of the tree pass with each fix and fail, named
# at the reverted line, without it; and --base, over a fixture git repository of a base commit and a
# head commit, fails on a command, of the Envoy module or of none it can read, that lost a feature
# tag it had at the base, and on no other.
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
check "a cd subshell into a directory a variable names, which leaves the module unknown" \
  "$(contains "$out" '^FAIL scripts/cd-subshell.sh:2: .*: tags none: module unknown$')"
check "a wrapper function whose calls pass no tags, at its own line" "$(contains "$out" '^FAIL scripts/wrapper.sh:4: go test "\$@": tags none: module unknown$')"
check "an env and timeout wrapper" "$(contains "$out" '^FAIL scripts/env-wrapper.sh:2: ')"
check "a GOFLAGS assignment's tags, which lack testhooks" "$(contains "$out" '^FAIL scripts/goflags.sh:2: .*: tags e2e: lacks testhooks$')"
check "bash -c's text" "$(contains "$out" '^FAIL scripts/bash-c.sh:2: go test ./...: ')"
check "an array, from the directory it runs in" "$(contains "$out" '^FAIL scripts/array.sh:2: go test -count=1 ./...: ')"
check "a workflow step in its working-directory" "$(contains "$out" '^FAIL .github/workflows/ci.yaml:11: go test -count=1 ./...: ')"
check "a package.json script, from the package's directory" "$(contains "$out" '^FAIL packages/dispatch/package.json:4: go test ./internal/dispatch/...: ')"
check "a TypeScript spawn whose cwd is a name, which leaves the module unknown" \
  "$(contains "$out" '^FAIL scripts/spawn.ts:5: go test -c -o /tmp/pmdoc.test .: tags none: module unknown$')"
check "a Go exec.Command whose Dir names packages/envoy" "$(contains "$out" '^FAIL scripts/gocheck/check.go:9: go vet ./...: ')"
check "a Python argv list whose cwd names packages/envoy" "$(contains "$out" '^FAIL scripts/run.py:5: go test ./...: ')"
check "a Bazel macro's args, with their own tags" "$(contains "$out" '^FAIL packages/envoy/BUILD.bazel:7: go vet -tags e2e ./...: tags e2e: lacks testhooks$')"
check "a Bazel string command, at its go line" "$(contains "$out" '^FAIL bazel/defs.bzl:8: ')"
check "each of the 15 commands, and no other, fails" "$(is "$(grep -c '^FAIL' <<<"$out")" 15)"
check "the summary counts them, the 12 whose module is envoy among them" \
  "$(contains "$out" '^envoy_test_tags: 15 commands read, 12 envoy commands, 0 of 0 exceptions used, 15 failures$')"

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
  printf '%s\t%s\t%s\t%s\n' packages/envoy/scripts/prod.sh 'go test -count=1 ./prod/' 1 "The fixture's production run, untagged by design."
} > "$root/.github/scripts/envoy-test-tags-exceptions.txt"
run_check "$root"
check "the check exits 0" "$(is "$status" 0)"
check "it prints no failure" "$(is "$(grep -c '^FAIL' <<<"$out" || true)" 0)"
check "it reads the 7 commands, 4 of them envoy's (a -C a variable names is no envoy's), and the exception excuses one" \
  "$(contains "$out" '^envoy_test_tags: 7 commands read, 4 envoy commands, 1 of 1 exceptions used, 0 failures$')"

echo "case: an unknown module, a stale exception and a malformed one fail"
root=$(tree stale-unknown)
cat > "$root/scripts/unknown.sh" <<'SH'
#!/usr/bin/env bash
go -C "$somewhere" test ./...
go -C "$somewhere" test -tags testhooks ./...
SH
{
  printf '%s\t%s\t%s\t%s\n' packages/envoy/scripts/gone.sh 'go test ./gone/' 1 'A script the tree no longer holds.'
  printf '%s\t%s\t%s\n' scripts/unknown.sh 'go test' 'A line with no count.'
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

# control_files <root>: fixture copies of five fixed files of the tree, each holding its fix as the
# tree does, in the context that gives its command its module: a TypeScript spawn, a TypeScript
# argv Biome wraps across lines, a tag array a helper fills, a wrapper function whose body passes
# the tag, and a call that passes a wrapper its tags.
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
# module_tags <dir> [<tag>...]: the -tags argument of a go command in dir, one word a line.
module_tags() {
  local dir=$1 tags
  shift
  tags=$(IFS=,; printf '%s' "$*")
  case ${dir#./}/ in
  packages/envoy/infra/*) ;;
  packages/envoy/*) tags=${tags:+$tags,}testhooks ;;
  esac
  [[ -z $tags ]] || printf '%s\n' -tags "$tags"
}
# check_base_package <dir> [<go build flag>...]: the base's own package in dir builds with the flags.
check_base_package() {
  local dir=$1
  shift
  run_logged "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" test -c "$@" -o /dev/null .
}
if [[ $kind == go ]]; then
  mapfile -t line_tags < <(module_tags "$dir")
  check_base_package "$dir" "${line_tags[@]}"
elif [[ $kind == e2e ]]; then
  mapfile -t driver_tags < <(module_tags "$driver" e2e)
  check_base_package "$driver" "${driver_tags[@]}"
fi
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

# revert <file> <fixed text> <reverted text>: the file with its fixed text replaced by the text
# before the fix.
revert() {
  local text
  text=$(<"$1")
  if [[ $text != *"$2"* ]]; then
    echo "  FAIL: $1 does not hold the fixed text" >&2
    return 1
  fi
  printf '%s\n' "${text/"$2"/"$3"}" > "$1"
}

# control <name> <file> <fixed text> <reverted text>: the check over the control files with the
# one fix reverted; its output in $out, its exit in $status.
control() {
  local root
  root=$(tree "$1")
  control_files "$root"
  revert "$root/$2" "$3" "$4"
  run_check "$root"
}

echo "case: each fix of the tree passes, and with the fix reverted fails, named at its line"
root=$(tree controls)
control_files "$root"
run_check "$root"
check "with each fix in place, the check passes the five files, reading each command and each call of the wrapper" \
  "$(contains "$out" '^envoy_test_tags: 6 commands read, 0 envoy commands, 0 of 0 exceptions used, 0 failures$')"
control control-spawn packages/proof-editor/scripts/parity-fuzz.ts '"-c", "-tags", "testhooks", "-o"' '"-c", "-o"'
check "the spawn without its tags fails at its line, and alone" \
  "$(is "$(grep '^FAIL' <<<"$out")" 'FAIL packages/proof-editor/scripts/parity-fuzz.ts:5: go test -c -o binary .: tags none: module unknown')"
control control-wrapped scripts/dispatch/display-read-census.ts $'"test",\n          "-tags",\n          "testhooks",' '"test",'
check "the wrapped argv without its tags fails at its go line, and alone" \
  "$(is "$(grep '^FAIL' <<<"$out")" 'FAIL scripts/dispatch/display-read-census.ts:9: go test GO_PACKAGE -run ^TestDifferentialDump$ -count=1: tags none: module unknown')"
control control-array scripts/red-at-base.sh ' "${line_tags[@]}" -run "$test" .' ' -run "$test" .'
check "the red-at-base line without its tag array fails at its line, and alone" \
  "$(is "$(grep '^FAIL' <<<"$out")" 'FAIL scripts/red-at-base.sh:26: run_in "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" test -json -count=1 -run "$test" .: tags none: module unknown')"
control control-body scripts/e2e/dispatch-github-verified.sh 'go test -tags testhooks "$@"' 'go test "$@"'
check "the wrapper's body without its tags fails at its go line, and alone" \
  "$(is "$(grep '^FAIL' <<<"$out")" 'FAIL scripts/e2e/dispatch-github-verified.sh:3: go test "$@": tags none: module unknown')"
control control-call scripts/red-at-base.sh 'check_base_package "$dir" "${line_tags[@]}"' 'check_base_package "$dir"'
check "the wrapper's call without its tags fails at the call, and alone" \
  "$(is "$(grep '^FAIL' <<<"$out")" 'FAIL scripts/red-at-base.sh:21: check_base_package "$dir": tags none: module unknown')"

# git_in <root> <git argument>...: git in a fixture repository, with an identity of its own and none
# of the machine's configuration.
git_in() {
  local root=$1
  shift
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -C "$root" -c init.defaultBranch=main \
    -c user.name=fixture -c user.email=fixture@example.com -c commit.gpgsign=false "$@"
}

echo "case: --base fails on a command that lost a feature tag it had at the base, and on no other"
root=$(tree base-history)
mkdir -p "$root/packages/envoy/scripts"
cat > "$root/packages/envoy/scripts/keep.sh" <<'SH'
#!/usr/bin/env bash
go test -tags moto -run '^TestMoto$' ./cmd/cipher/
SH
cat > "$root/packages/envoy/scripts/lose.sh" <<'SH'
#!/usr/bin/env bash
go test -tags moto,testhooks -run '^TestTheBuiltCLIAgainstMoto$' ./cmd/cipher/
SH
cat > "$root/packages/envoy/scripts/vary.sh" <<'SH'
#!/usr/bin/env bash
go test -tags "$STORE_TAG" -run Live ./internal/cipher/secretstore/...
SH
cat > "$root/scripts/unknown.sh" <<'SH'
#!/usr/bin/env bash
cd -- "$envoy_dir"
go test -tags basebuild,testhooks -run '^TestBaseBuild$' ./cmd/dispatch/
SH
cat > "$root/packages/envoy/scripts/order.sh" <<'SH'
#!/usr/bin/env bash
go test -tags smoke,testhooks ./internal/smoke/
SH
cat > "$root/packages/envoy/scripts/swap.sh" <<'SH'
#!/usr/bin/env bash
go test -tags testhooks ./internal/pair/
go test -tags moto,testhooks ./internal/pair/
SH
cat > "$root/packages/envoy/scripts/tie.sh" <<'SH'
#!/usr/bin/env bash
go test -tags moto,testhooks ./internal/tie/
go test -tags smoke,testhooks ./internal/tie/
SH
git_in "$root" init -q
git_in "$root" add -A
git_in "$root" commit -q -m base
base=$(git_in "$root" rev-parse HEAD)
cat > "$root/packages/envoy/scripts/keep.sh" <<'SH'
#!/usr/bin/env bash
go test -tags moto,testhooks -run '^TestMoto$' ./cmd/cipher/
SH
cat > "$root/packages/envoy/scripts/lose.sh" <<'SH'
#!/usr/bin/env bash
go test -tags testhooks -run '^TestTheBuiltCLIAgainstMoto$' ./cmd/cipher/
SH
cat > "$root/packages/envoy/scripts/vary.sh" <<'SH'
#!/usr/bin/env bash
go test -tags "$STORE_TAG,testhooks" -run Live ./internal/cipher/secretstore/...
SH
cat > "$root/scripts/unknown.sh" <<'SH'
#!/usr/bin/env bash
cd -- "$envoy_dir"
go test -tags testhooks -run '^TestBaseBuild$' ./cmd/dispatch/
SH
cat > "$root/packages/envoy/scripts/order.sh" <<'SH'
#!/usr/bin/env bash
go test -tags testhooks ./internal/smoke/
go test -tags smoke,testhooks ./internal/smoke/
SH
cat > "$root/packages/envoy/scripts/swap.sh" <<'SH'
#!/usr/bin/env bash
go test -tags moto,testhooks ./internal/pair/
go test -tags testhooks ./internal/pair/
SH
cat > "$root/packages/envoy/scripts/tie.sh" <<'SH'
#!/usr/bin/env bash
go test -tags moto,smoke,testhooks ./internal/tie/
go test -tags moto,testhooks ./internal/tie/
SH
cat > "$root/packages/envoy/scripts/new.sh" <<'SH'
#!/usr/bin/env bash
go test -tags testhooks ./internal/dispatch/store/
SH
git_in "$root" add -A
git_in "$root" commit -q -m head
run_check "$root" --base "$base"
check "the comparison exits 1" "$(is "$status" 1)"
check "a command that keeps its feature tag and gains testhooks passes" "$(is "$(grep -c '^FAIL packages/envoy/scripts/keep.sh' <<<"$out" || true)" 0)"
check "a command that loses its feature tag fails, naming its path, its line and moto" \
  "$(contains "$out" "^FAIL packages/envoy/scripts/lose.sh:2: go test -tags testhooks -run .*: lost moto (at ${base:0:7}[0-9a-f]*: moto,testhooks)$")"
check "a command new at the head passes" "$(is "$(grep -c '^FAIL packages/envoy/scripts/new.sh' <<<"$out" || true)" 0)"
check "a pair whose base tags a variable names it cannot read is counted, not failed" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/vary.sh' <<<"$out" || true)" 0)"
check "a command whose module is unknown and that loses its feature tag fails, naming basebuild" \
  "$(contains "$out" "^FAIL scripts/unknown.sh:3: go test -tags testhooks -run .*: lost basebuild (at ${base:0:7}[0-9a-f]*: basebuild,testhooks)$")"
check "a command inserted above one of the same key does not take its pair from it" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/order.sh' <<<"$out" || true)" 0)"
check "two commands of one key that swap lines pair by their tags" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/swap.sh' <<<"$out" || true)" 0)"
check "two commands with as many tags each pair so that both keep theirs" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/tie.sh' <<<"$out" || true)" 0)"
check "the summary counts nine pairs, one unread at the base, and two failures" \
  "$(contains "$out" "^envoy_test_tags --base ${base:0:7}[0-9a-f]*: 9 pairs compared, 1 whose tags at ${base:0:7}[0-9a-f]* it could not read, 0 whose tags in the tree it could not read, 2 failures$")"
check "only those two commands fail" "$(is "$(grep -c '^FAIL' <<<"$out")" 2)"
run_check "$root" --base no-such-revision
check "a base revision git cannot read exits 2" "$(is "$status" 2)"
check "and says so" "$(contains "$out" 'git cannot read --base no-such-revision')"

echo "case: an exception excuses its exact command, a Bazel one its target, as many times as its count"
root=$(tree exact-exceptions)
mkdir -p "$root/packages/envoy/scripts"
cat > "$root/packages/envoy/BUILD.bazel" <<'BZL'
with_tools_test(
    name = "go_vet_linux",
    args = ["--in", "packages/envoy", "--", "go", "vet", "./..."],
)
with_tools_test(
    name = "go_vet_linux_testhooks",
    args = ["--in", "packages/envoy", "--", "go", "vet", "./..."],
)
BZL
cat > "$root/packages/envoy/scripts/scratch.sh" <<'SH'
#!/usr/bin/env bash
go test ./a
go test ./api
SH
cat > "$root/packages/envoy/scripts/twice.sh" <<'SH'
#!/usr/bin/env bash
go test ./b
go test ./b
SH
{
  printf '%s\t%s\t%s\t%s\n' packages/envoy/BUILD.bazel go_vet_linux 1 'The fixture production vet.'
  printf '%s\t%s\t%s\t%s\n' packages/envoy/scripts/scratch.sh 'go test ./a' 1 'A throwaway module.'
  printf '%s\t%s\t%s\t%s\n' packages/envoy/scripts/twice.sh 'go test ./b' 1 'Its count says once.'
} > "$root/.github/scripts/envoy-test-tags-exceptions.txt"
run_check "$root"
check "the check exits 1" "$(is "$status" 1)"
check "go_vet_linux_testhooks without its testhooks fails, though its command reads as go_vet_linux's" \
  "$(contains "$out" '^FAIL packages/envoy/BUILD.bazel:7: go vet ./...: tags none: lacks testhooks$')"
check "go_vet_linux, the exception's target, passes" "$(is "$(grep -c '^FAIL packages/envoy/BUILD.bazel:3:' <<<"$out" || true)" 0)"
check "./a excuses ./a and not ./api" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/scratch.sh:2:' <<<"$out" || true) $(grep -c '^FAIL packages/envoy/scripts/scratch.sh:3:' <<<"$out")" "0 1")"
check "an exception that excuses more commands than its count fails, naming both numbers" \
  "$(contains "$out" '^FAIL .github/scripts/envoy-test-tags-exceptions.txt:3: exception packages/envoy/scripts/twice.sh go test ./b excuses 2 failing commands, and its count is 1$')"

echo "case: a go command a variable holds is read through the variable, and its tags through theirs"
root=$(tree go-variable)
mkdir -p "$root/packages/envoy/scripts"
cat > "$root/packages/envoy/scripts/hooked.sh" <<'SH'
#!/usr/bin/env bash
if [ -n "$in_workspace" ]; then
  go_cmd=(env "GOWORK=$work/go.work" go)
else
  go_cmd=(env GOWORK=off go)
fi
tags=odatrace
if [ "$module" = "$envoy" ]; then
  tags=odatrace,testhooks
fi
flags=(-tags "$tags" -race)
"${go_cmd[@]}" test "${flags[@]}" -run '^TestForcedOrder' ./...
SH
cat > "$root/packages/envoy/scripts/unhooked.sh" <<'SH'
#!/usr/bin/env bash
go_cmd=(env GOWORK=off go)
tags=odatrace
flags=(-tags "$tags" -race)
"${go_cmd[@]}" test "${flags[@]}" -run '^TestForcedOrder' ./...
SH
run_check "$root"
check "the command whose tags the Envoy module's branch sets passes" "$(is "$(grep -c '^FAIL packages/envoy/scripts/hooked.sh' <<<"$out" || true)" 0)"
check "the same command with odatrace alone fails, its flags named as tags that lack testhooks" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/unhooked.sh:5: "\${go_cmd\[@\]}" test "\${flags\[@\]}" .*: tags \${flags\[@\]}: lacks testhooks$')"
check "both are read" "$(contains "$out" '^envoy_test_tags: 2 commands read, 2 envoy commands')"

echo "case: from the root, whose go.work binds the modules, the package arguments name the module"
root=$(tree root-workspace)
cat > "$root/scripts/root-go.sh" <<'SH'
#!/usr/bin/env bash
cd "$(dirname "$0")/.."
go test ./packages/envoy/internal/dispatch/api/
go test ./packages/daemon/internal/api/
go -C . vet ./packages/envoy/...
SH
cat > "$root/scripts/root-var.sh" <<'SH'
#!/usr/bin/env bash
root=$(git rev-parse --show-toplevel)
go -C "$root" vet ./packages/envoy/...
SH
run_check "$root"
check "a package of packages/envoy, run from the root, fails" \
  "$(contains "$out" '^FAIL scripts/root-go.sh:3: go test ./packages/envoy/internal/dispatch/api/: tags none: lacks testhooks$')"
check "a package of packages/daemon, run from the root, passes" "$(is "$(grep -c '^FAIL scripts/root-go.sh:4:' <<<"$out" || true)" 0)"
check "go -C . from the root, of ./packages/envoy/..., fails" \
  "$(contains "$out" '^FAIL scripts/root-go.sh:5: go -C . vet ./packages/envoy/...: tags none: lacks testhooks$')"
check "go -C of the root a variable names leaves the module unknown" \
  "$(contains "$out" '^FAIL scripts/root-var.sh:3: go -C "\$root" vet ./packages/envoy/...: tags none: module unknown$')"

echo "case: a wrapper whose calls pass its tags passes, and one call that lacks them fails at the call"
root=$(tree wrapper-calls)
wrapper='#!/usr/bin/env bash
# module_tags <dir>: the -tags argument of a go command in dir, one word a line.
module_tags() {
  case $1/ in
  packages/envoy/infra/*) ;;
  packages/envoy/*) printf "%s\n" -tags testhooks ;;
  esac
}
build() {
  local dir=$1
  shift
  go -C "${wt}/${dir}" test -c "$@" .
}
mapfile -t envoy_tags < <(module_tags "$dir")
build "$dir" "${envoy_tags[@]}"'
printf '%s\nmapfile -t driver_tags < <(module_tags "$driver")\nbuild "$driver" "${driver_tags[@]}"\n' "$wrapper" > "$root/scripts/calls.sh"
printf '%s\nbuild "$driver"\n' "$wrapper" > "$root/scripts/calls-lacking.sh"
run_check "$root"
check "each call passes its tags, so the wrapper passes" "$(is "$(grep -c '^FAIL scripts/calls.sh' <<<"$out" || true)" 0)"
check "the call that lacks them fails, named at the call" \
  "$(contains "$out" '^FAIL scripts/calls-lacking.sh:16: build "\$driver": tags none: module unknown$')"
check "the wrapper's body is not named in its place" "$(is "$(grep -c '^FAIL scripts/calls-lacking.sh:12:' <<<"$out" || true)" 0)"
check "each call is read as a command of its own" "$(contains "$out" '^envoy_test_tags: 4 commands read, 0 envoy commands, 0 of 0 exceptions used, 1 failures$')"

echo "case: the models manifest's go_tests entries are envoy commands with the entry's tags"
root=$(tree models)
mkdir -p "$root/tests/models"
cat > "$root/tests/models/manifest.json" <<'JSON'
{
  "schema": 1,
  "models": [
    {
      "id": "fixture",
      "go_tests": [
        {
          "name": "replay",
          "module": "packages/envoy",
          "package": "./modelreplay/fixturelock",
          "run": "^TestReplay$",
          "tags": ["testhooks"]
        }
      ]
    },
    {
      "id": "airlock",
      "go_tests": [
        {
          "name": "comparison",
          "module": "packages/envoy",
          "package": "./internal/cipher/proxyrules",
          "run": "^FuzzAirlock$"
        }
      ]
    }
  ]
}
JSON
run_check "$root"
check "an entry without testhooks fails, named at its name" \
  "$(contains "$out" '^FAIL tests/models/manifest.json:20: go test -trimpath -count=1 ./internal/cipher/proxyrules -run ^FuzzAirlock\$: tags none: lacks testhooks$')"
check "an entry with testhooks passes" "$(is "$(grep -c '^FAIL tests/models/manifest.json:8:' <<<"$out" || true)" 0)"

echo "case: words that are no tags hold none, an unreadable directory leaves the module unknown, and a shell's heredoc is read"
root=$(tree no-tags)
mkdir -p "$root/packages/envoy/scripts" "$root/packages/daemon/scripts"
cat > "$root/packages/envoy/scripts/not-tags.sh" <<'SH'
#!/usr/bin/env bash
bin=$work/testhooks.test
go test -c -o "$bin" ./internal/x/
go test ./internal/y/ -args -tags testhooks
flags=()
if [ -n "$HOOKS" ]; then flags+=(-tags testhooks); fi
go test "${flags[@]}" ./internal/z/
envoy_flags=()
if [[ $module == packages/envoy ]]; then envoy_flags+=(-tags testhooks); fi
go test "${envoy_flags[@]}" ./internal/u/
SH
cat > "$root/packages/envoy/scripts/heredoc.sh" <<'SH'
#!/usr/bin/env bash
bash <<'EOF'
go test ./internal/w/
EOF
cat <<'EOF'
go test ./internal/v/
EOF
SH
cat > "$root/packages/daemon/scripts/run.sh" <<'SH'
#!/usr/bin/env bash
go -C "$x" test ./...
SH
cat > "$root/scripts/daemon-name.sh" <<'SH'
#!/usr/bin/env bash
(cd "$DAEMON_DIR" && go test ./...)
SH
run_check "$root"
check "a variable whose value holds testhooks but is no -tags value passes none" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/not-tags.sh:3: go test -c -o "\$bin" ./internal/x/: tags none: lacks testhooks$')"
check "-tags after -args is the test binary's, not go's" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/not-tags.sh:4: go test ./internal/y/ -args -tags testhooks: tags none: lacks testhooks$')"
check "an append under a guard does not count" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/not-tags.sh:7: go test "\${flags\[@\]}" ./internal/z/: tags \${flags\[@\]}: lacks testhooks$')"
check "though the guard names the Envoy module" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/not-tags.sh:10: go test "\${envoy_flags\[@\]}" ./internal/u/: tags \${envoy_flags\[@\]}: lacks testhooks$')"
check "a heredoc bash runs as its script is read" "$(contains "$out" '^FAIL packages/envoy/scripts/heredoc.sh:3: go test ./internal/w/: ')"
check "a heredoc cat prints is not" "$(is "$(grep -c '^FAIL packages/envoy/scripts/heredoc.sh:6:' <<<"$out" || true)" 0)"
check "go -C of a variable in a daemon file leaves the module unknown" \
  "$(contains "$out" '^FAIL packages/daemon/scripts/run.sh:2: go -C "\$x" test ./...: tags none: module unknown$')"
check "a variable's name is no module" "$(contains "$out" '^FAIL scripts/daemon-name.sh:2: go test ./...: tags none: module unknown$')"
check "those 7 fail and no other" "$(is "$(grep -c '^FAIL' <<<"$out")" 7)"

echo "case: go applies a command's last -tags value, and GOFLAGS's only where its command line passes none"
root=$(tree last-tags)
mkdir -p "$root/packages/envoy/scripts"
cat > "$root/packages/envoy/scripts/twice.sh" <<'SH'
#!/usr/bin/env bash
go test -tags testhooks -tags e2e ./...
go test -tags e2e -tags testhooks ./...
SH
cat > "$root/packages/envoy/scripts/goflags.sh" <<'SH'
#!/usr/bin/env bash
GOFLAGS=-tags=testhooks go test -tags e2e ./...
GOFLAGS=-tags=testhooks go test -count=1 ./...
SH
cat > "$root/packages/envoy/scripts/argv.ts" <<'TS'
const built = Bun.spawnSync(["go", "test", "-tags", "testhooks", "-tags", "e2e", "./..."]);
const kept = Bun.spawnSync(["go", "test", "-tags", "e2e", "-tags", "testhooks", "./..."]);
TS
cat > "$root/packages/envoy/scripts/wrapper.sh" <<'SH'
#!/usr/bin/env bash
run() { go test -tags testhooks "$@"; }
run -tags e2e ./...
run ./internal/x/
SH
cat > "$root/packages/envoy/scripts/chain.sh" <<'SH'
#!/usr/bin/env bash
inner() { go test -tags testhooks "$@"; }
outer() { inner -count=1 "$@"; }
outer -tags e2e ./...
outer ./internal/x/
SH
run_check "$root"
check "a second -tags replaces the first" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/twice.sh:2: go test -tags testhooks -tags e2e ./...: tags e2e: lacks testhooks$')"
check "a command line's -tags replaces GOFLAGS's" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/goflags.sh:2: GOFLAGS=-tags=testhooks go test -tags e2e ./...: tags e2e: lacks testhooks$')"
check "an argv's second -tags replaces the first" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/argv.ts:1: go test -tags testhooks -tags e2e ./...: tags e2e: lacks testhooks$')"
check "a call's -tags replaces the one its wrapper passes before the call's words" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/wrapper.sh:3: run -tags e2e ./...: tags e2e: lacks testhooks$')"
check "a call that passes its function's arguments on is followed to that function's calls" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/chain.sh:4: outer -tags e2e ./...: tags e2e: lacks testhooks$')"
check "those 5 fail and no other: a last -tags, GOFLAGS alone, and a call with no -tags hold testhooks" \
  "$(is "$(grep -c '^FAIL' <<<"$out")" 5)"
check "each wrapper is read once for each call" "$(contains "$out" '^envoy_test_tags: 10 commands read, 10 envoy commands')"

echo "case: bash option clusters, a brace group's cd, a step_test's directory and a tag file's path read as they run"
root=$(tree as-run)
mkdir -p "$root/packages/envoy/scripts" "$root/packages/daemon/scripts"
cat > "$root/scripts/clusters.sh" <<'SH'
#!/usr/bin/env bash
bash -euo pipefail -c 'cd packages/envoy && go test ./internal/a/'
bash -euo pipefail <<'EOF'
cd packages/envoy
go test ./internal/b/
EOF
SH
cat > "$root/scripts/brace.sh" <<'SH'
#!/usr/bin/env bash
{ cd packages/envoy; }
go test ./internal/c/
SH
cat > "$root/packages/daemon/scripts/func-cd.sh" <<'SH'
#!/usr/bin/env bash
enter() { cd packages/envoy; }
go test ./internal/d/
SH
cat > "$root/scripts/BUILD.bazel" <<'BZL'
step_test(
    name = "envoy_step",
    command = ["go", "test", "./internal/e/"],
    directory = "packages/envoy",
)
BZL
cat > "$root/packages/envoy/scripts/tag-file.sh" <<'SH'
#!/usr/bin/env bash
go test -tags "$(cat x/testhooks.tags)" ./internal/f/
go test -tags "testhooks${extra:+,$extra}" ./internal/g/
SH
cat > "$root/scripts/spawn-c.ts" <<'TS'
const built = Bun.spawnSync(["go", "-C=packages/envoy", "test", "./..."]);
TS
run_check "$root"
check "-euo pipefail -c: o takes pipefail, and -c's text is read" \
  "$(contains "$out" '^FAIL scripts/clusters.sh:2: go test ./internal/a/: tags none: lacks testhooks$')"
check "-euo pipefail with a heredoc: the shell reads its script from the heredoc" \
  "$(contains "$out" '^FAIL scripts/clusters.sh:5: go test ./internal/b/: tags none: lacks testhooks$')"
check "a cd in a brace group holds after it" \
  "$(contains "$out" '^FAIL scripts/brace.sh:3: go test ./internal/c/: tags none: lacks testhooks$')"
check "a cd in a function body is not read after the body" \
  "$(is "$(grep -c '^FAIL packages/daemon/scripts/func-cd.sh' <<<"$out" || true)" 0)"
check "a step_test's command runs in its directory" \
  "$(contains "$out" '^FAIL scripts/BUILD.bazel:3: go test ./internal/e/: tags none: lacks testhooks$')"
check "a -tags value that names testhooks only in a path a substitution reads holds none" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/tag-file.sh:2: go test -tags .*: lacks testhooks$')"
check "testhooks beside an expansion is a tag" "$(is "$(grep -c '^FAIL packages/envoy/scripts/tag-file.sh:3:' <<<"$out" || true)" 0)"
check "an argv's -C=<dir> names its directory" \
  "$(contains "$out" '^FAIL scripts/spawn-c.ts:1: go -C=packages/envoy test ./...: tags none: lacks testhooks$')"
check "those 6 fail and no other" "$(is "$(grep -c '^FAIL' <<<"$out")" 6)"

echo "case: a variable passes the -tags go applies last in each of its ways, a guarded append's value optional"
root=$(tree flag-ways)
mkdir -p "$root/packages/envoy/scripts"
cat > "$root/packages/envoy/scripts/appended.sh" <<'SH'
#!/usr/bin/env bash
flags=(-tags testhooks)
flags+=(-tags e2e)
go test "${flags[@]}" ./a/
SH
cat > "$root/packages/envoy/scripts/guarded.sh" <<'SH'
#!/usr/bin/env bash
flags=(-tags testhooks)
if [ -n "$E2E" ]; then flags+=(-tags e2e); fi
go test "${flags[@]}" ./b/
SH
cat > "$root/packages/envoy/scripts/array.sh" <<'SH'
#!/usr/bin/env bash
cmd=(go test -tags testhooks ./d/)
if [ -n "$E2E" ]; then cmd+=(-tags e2e); fi
"${cmd[@]}"
SH
cat > "$root/packages/envoy/scripts/nested.sh" <<'SH'
#!/usr/bin/env bash
b=(-tags e2e)
a=(-tags testhooks "${b[@]}")
go test "${a[@]}" ./c/
SH
cat > "$root/packages/envoy/scripts/reassigned.sh" <<'SH'
#!/usr/bin/env bash
flags="-tags testhooks"
[ -n "$E2E" ] && flags="-tags e2e"
go test $flags ./f/
SH
cat > "$root/packages/envoy/scripts/empty-guard.sh" <<'SH'
#!/usr/bin/env bash
a=()
>/dev/null && a+=(-tags testhooks)
go test "${a[@]}" ./x/
SH
cat > "$root/packages/envoy/scripts/kept.sh" <<'SH'
#!/usr/bin/env bash
ok=(-tags e2e)
ok+=(-tags testhooks)
go test "${ok[@]}" ./e/
also=(-tags testhooks)
if [ -n "$RACE" ]; then also+=(-tags testhooks,race); fi
go test "${also[@]}" ./g/
SH
run_check "$root"
check "an append's -tags follows the assignment's" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/appended.sh:4: go test "\${flags\[@\]}" ./a/: tags \${flags\[@\]}: lacks testhooks$')"
check "a guarded append of another -tags may run" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/guarded.sh:4: go test "\${flags\[@\]}" ./b/: tags \${flags\[@\]}: lacks testhooks$')"
check "a guarded append to a go test array may run" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/array.sh:2: go test -tags testhooks ./d/: tags e2e: lacks testhooks$')"
check "a variable's words read the variable they expand" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/nested.sh:4: go test "\${a\[@\]}" ./c/: tags \${a\[@\]}: lacks testhooks$')"
check "a guarded plain reassignment is a way of its own, so each way must hold testhooks" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/reassigned.sh:4: go test \$flags ./f/: tags \$flags: lacks testhooks$')"
check "a command of a redirection alone guards what follows its &&" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/empty-guard.sh:4: go test "\${a\[@\]}" ./x/: tags \${a\[@\]}: lacks testhooks$')"
check "those 6 fail and no other: a later -tags testhooks, and a guarded append that keeps it, pass" \
  "$(is "$(grep -c '^FAIL' <<<"$out")" 6)"

echo "case: a flag variable's ways, guards across a line break and a brace group, and an array's own appends"
root=$(tree ways)
mkdir -p "$root/packages/envoy/scripts"
cat > "$root/packages/envoy/scripts/flag-way.sh" <<'SH'
#!/usr/bin/env bash
flags="-tags testhooks"
[ -n "$E2E" ] && flags="-tags e2e"
go test $flags ./...
SH
cat > "$root/packages/envoy/scripts/flag-way-control.sh" <<'SH'
#!/usr/bin/env bash
flags="-tags testhooks"
[ -n "$E2E" ] && flags="-tags e2e,testhooks"
go test $flags ./...
SH
cat > "$root/packages/envoy/scripts/no-tags-way.sh" <<'SH'
#!/usr/bin/env bash
flags="-race"
[ -n "$X" ] && flags="-tags testhooks"
go test -tags e2e $flags ./...
SH
cat > "$root/packages/envoy/scripts/array-reassigned.sh" <<'SH'
#!/usr/bin/env bash
cmd=(go test ./...)
cmd+=(-tags e2e)
cmd=(go test -tags testhooks ./...)
"${cmd[@]}"
SH
cat > "$root/packages/envoy/scripts/array-appended.sh" <<'SH'
#!/usr/bin/env bash
cmd=(go test -tags testhooks ./...)
cmd+=(-tags e2e)
"${cmd[@]}"
SH
cat > "$root/packages/envoy/scripts/guard-newline.sh" <<'SH'
#!/usr/bin/env bash
a=()
[ -n "$X" ] &&
  a+=(-tags testhooks)
go test "${a[@]}" ./x/
SH
cat > "$root/packages/envoy/scripts/guard-newline-control.sh" <<'SH'
#!/usr/bin/env bash
a=()
[ -n "$X" ] || true
a+=(-tags testhooks)
go test "${a[@]}" ./x/
SH
cat > "$root/packages/envoy/scripts/guard-brace.sh" <<'SH'
#!/usr/bin/env bash
a=()
[ -n "$X" ] && {
  a+=(-tags testhooks)
}
go test "${a[@]}" ./x/
SH
cat > "$root/packages/envoy/scripts/guard-brace-control.sh" <<'SH'
#!/usr/bin/env bash
a=()
{
  a+=(-tags testhooks)
}
go test "${a[@]}" ./x/
SH
cat > "$root/packages/envoy/scripts/guard-brace-or.sh" <<'SH'
#!/usr/bin/env bash
a=()
[ -z "$X" ] || {
  a+=(-tags testhooks)
}
go test "${a[@]}" ./x/
SH
cat > "$root/packages/envoy/scripts/guard-brace-or-control.sh" <<'SH'
#!/usr/bin/env bash
a=()
[ -z "$X" ] || { echo "$X"; }
a+=(-tags testhooks)
go test "${a[@]}" ./x/
SH
run_check "$root"
check "a flag variable that may stand as e2e fails, named at its line" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/flag-way.sh:4: go test \$flags ./...: tags \$flags: lacks testhooks$')"
check "control: it passes where each way holds testhooks" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/flag-way-control.sh' <<<"$out" || true)" 0)"
check "a way that passes no -tags decides nothing" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/no-tags-way.sh' <<<"$out" || true)" 0)"
check "an append before an array's reassignment is not the reassigned array's, which passes" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/array-reassigned.sh:4:' <<<"$out" || true)" 0)"
check "it is the first array's, which fails as e2e" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/array-reassigned.sh:2: go test ./...: tags e2e: lacks testhooks$')"
check "control: an append after the array is the array's" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/array-appended.sh:2: go test -tags testhooks ./...: tags e2e: lacks testhooks$')"
check "an append on the line after && is guarded" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/guard-newline.sh:5: go test "\${a\[@\]}" ./x/: tags \${a\[@\]}: lacks testhooks$')"
check "control: an append on the line after a whole && or || list is not" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/guard-newline-control.sh' <<<"$out" || true)" 0)"
check "an append in a brace group && opens is guarded" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/guard-brace.sh:6: go test "\${a\[@\]}" ./x/: tags \${a\[@\]}: lacks testhooks$')"
check "control: an append in a brace group nothing guards is not" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/guard-brace-control.sh' <<<"$out" || true)" 0)"
check "an append in a brace group || opens is guarded" \
  "$(contains "$out" '^FAIL packages/envoy/scripts/guard-brace-or.sh:6: go test "\${a\[@\]}" ./x/: tags \${a\[@\]}: lacks testhooks$')"
check "control: an append after such a brace group closes is not" \
  "$(is "$(grep -c '^FAIL packages/envoy/scripts/guard-brace-or-control.sh' <<<"$out" || true)" 0)"
check "those 6 fail and no other" "$(is "$(grep -c '^FAIL' <<<"$out")" 6)"

echo "case: variables that read one another in a cycle are solved once"
root=$(tree cycle)
mkdir -p "$root/packages/envoy/scripts"
{
  echo '#!/usr/bin/env bash'
  for i in $(seq 12); do
    words=""
    for j in $(seq 12); do
      [ "$j" = "$i" ] || words+=" \"\${a$j[@]}\""
    done
    echo "a$i=($words -tags testhooks)"
  done
  echo 'go test "${a1[@]}" ./...'
} > "$root/packages/envoy/scripts/cycle.sh"
started=${EPOCHREALTIME/[.,]/}
run_check "$root"
took=$(((${EPOCHREALTIME/[.,]/} - started) / 1000))
check "twelve arrays that each expand the other eleven are read, and pass" \
  "$(contains "$out" '^envoy_test_tags: 1 commands read, 1 envoy commands, 0 of 0 exceptions used, 0 failures$')"
check "in under 2 s, the check's own start included ($took ms)" "$(is "$((took < 2000))" 1)"

echo "case: in a Go file of another module, a spawn whose directory the check cannot read runs in that module"
root=$(tree other-module)
mkdir -p "$root/packages/daemon/internal/x" "$root/packages/daemon/internal/y" "$root/packages/envoy/internal/x"
cat > "$root/packages/daemon/internal/x/spawn_test.go" <<'GO'
package x

import (
	"os/exec"
	"testing"
)

func TestSpawn(t *testing.T) {
	cmd := exec.Command("go", "test", "./...")
	cmd.Dir = t.TempDir()
	_ = cmd.Run()
}
GO
cp "$root/packages/daemon/internal/x/spawn_test.go" "$root/packages/envoy/internal/x/spawn_test.go"
cat > "$root/packages/daemon/internal/y/names_test.go" <<'GO'
package y

import (
	"os/exec"
	"testing"
)

const envoyDir = "packages/envoy"

func TestSpawn(t *testing.T) {
	cmd := exec.Command("go", "test", "./...")
	cmd.Dir = t.TempDir()
	_ = cmd.Run()
}
GO
mkdir -p "$root/packages/envoy/internal/z/testdata"
printf '#!/usr/bin/env bash\ngo test ./...\n' > "$root/packages/envoy/internal/z/testdata/make-reports.sh"
mkdir -p "$root/packages/daemon/scripts"
cat > "$root/packages/daemon/scripts/build.py" <<'PY'
import subprocess
from pathlib import Path

envoy = Path(__file__).parents[3] / "packages" / "envoy"
subprocess.run(["go", "test", "./..."], cwd=work)
PY
cat > "$root/scripts/import-path.sh" <<'SH'
#!/usr/bin/env bash
cd "$somewhere"
go test github.com/sjawhar/envoy/internal/x/
go test github.com/sjawhar/envoy/infra/x/
SH
run_check "$root"
check "a daemon test's spawn into t.TempDir() runs in the daemon module, and passes" \
  "$(is "$(grep -c '^FAIL packages/daemon/internal/x/' <<<"$out" || true)" 0)"
check "an Envoy module file's spawn into a directory the check cannot read still fails" \
  "$(contains "$out" '^FAIL packages/envoy/internal/x/spawn_test.go:9: go test ./...: tags none: module unknown$')"
check "a daemon file that names packages/envoy keeps the module unknown, and fails" \
  "$(contains "$out" '^FAIL packages/daemon/internal/y/names_test.go:11: go test ./...: tags none: module unknown$')"
check "a script under testdata/, which go's ./... skips too, is not read" \
  "$(is "$(grep -c '^FAIL packages/envoy/internal/z/' <<<"$out" || true)" 0)"
check "a daemon file that joins \"packages\" / \"envoy\" keeps the module unknown, and fails" \
  "$(contains "$out" '^FAIL packages/daemon/scripts/build.py:5: go test ./...: tags none: module unknown$')"
check "an import path of the Envoy module names it whatever the directory" \
  "$(contains "$out" '^FAIL scripts/import-path.sh:3: go test github.com/sjawhar/envoy/internal/x/: tags none: lacks testhooks$')"
check "control: an import path of its infra module names that module, which passes" \
  "$(is "$(grep -c '^FAIL scripts/import-path.sh:4:' <<<"$out" || true)" 0)"
check "those 4 fail and no other" "$(is "$(grep -c '^FAIL' <<<"$out")" 4)"

echo "case: a usage error exits 2"
run_check "$work/no-such-tree"
check "a --root that is no directory exits 2" "$(is "$status" 2)"
run_check "$work" --no-such-option
check "an unknown option exits 2" "$(is "$status" 2)"

summary "envoy_test_tags.py"
