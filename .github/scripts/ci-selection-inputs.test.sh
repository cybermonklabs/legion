#!/usr/bin/env bash
# Tests for `ci-selection-inputs.py shared`: a change to a workflow that runs the tests, ci.yaml or
# main-cache.yaml, selects every target, and a change to another workflow does not. A change to the
# CI tool pins does where it changes what the job's own steps read, or where the script cannot tell.
# A change to MODULE.bazel does where a statement changes that Bazel-diff cannot follow, and a change
# to a module include does whole. Then `ci-selection-inputs.py build-inputs`: each shared path, any
# *.bzl, anything under bazel/, the root MODULE.bazel and the Go module files at any depth count, and
# a source file elsewhere does not.
#
# Each case commits one change in a miniature repository and runs the selector there. That
# repository holds the real setup-bazel action and workflows, so a case fails here when one of their
# steps gains a call whose row the script cannot find or step_rows does not list.
#
# Run from anywhere: .github/scripts/ci-selection-inputs.test.sh
# CI runs it as the Bazel test //:ci_selection_inputs_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/ci-selection-inputs.py"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
git -C "$work" init -q
git -C "$work" config user.email test@example.com
git -C "$work" config user.name test
mkdir -p "$work/.github/workflows" "$work/.github/actions/setup-bazel" "$work/bazel/tools"
printf 'module(name = "fixture")\n' > "$work/MODULE.bazel"
printf 'name: docs-site.yaml\n' > "$work/.github/workflows/docs-site.yaml"
for path in .github/workflows/{ci,ci-full,main-cache}.yaml .github/actions/setup-bazel/action.yml; do
  cat "$script_dir/../../$path" > "$work/$path"
done
helper=bazel/tools/test-docker.sh
cat > "$work/$helper" <<'SH'
. .github/scripts/ci-tools.sh
ci_tools_fetch docker "$1"
tool=compose
ci_tools_fetch "$tool" "$2"
SH
pins=.github/ci-tools.yaml
cat > "$work/$pins" <<'YAML'
registry: ghcr.io/example/ci
tools:
  # Jujutsu, which tests run.
  - name: jj
    digest: aaaa
  - name: docker
    digest: aaaa
  - name: compose
    digest: aaaa
YAML
step_rows=({bazelisk,bazel,bazel-diff}{,-aarch64})
retired_rows=(bazel-remote{,-aarch64})
printf '  - name: %s\n    digest: aaaa\n' "${step_rows[@]}" "${retired_rows[@]}" >> "$work/$pins"
cat >> "$work/$pins" <<'YAML'
no_second_source:
  - url: https://example.com/gitleaks.tar.gz
    digest: aaaa
  - name: omp
    digest: aaaa
YAML
git -C "$work" add -A
git -C "$work" commit -q -m base
base=$(git -C "$work" rev-parse HEAD)

coproc selector {
  cd "$work"
  exec python3 -B -c '
import runpy
import sys
from functools import cache

script = sys.argv[1]
main = runpy.run_path(script)["main"]
selector = main.__globals__
git = selector["git"]

@cache
def read_blob(oid):
    return git("cat-file", "blob", oid)

def fixture_git(*args):
    if len(args) == 3 and args[:2] == ("cat-file", "blob"):
        return read_blob(args[2])
    return git(*args)

selector["git"] = fixture_git
selector["read_config"] = cache(selector["read_config"])
selector["shell_scripts"] = cache(selector["shell_scripts"])
for request in sys.stdin:
    base, head = request.split()
    sys.argv = [script, "shared", base, head]
    main()
    sys.stdout.write("\0")
    sys.stdout.flush()
' "$script"
}
selector_pid=$selector_PID
selector_request=${selector[1]}
selector_result=${selector[0]}
exec {request_fd}>&"$selector_request" {result_fd}<&"$selector_result"
exec {selector_request}>&- {selector_result}<&-

shared_since_base() {
  local head result
  git -C "$work" commit -q -am change
  if [[ ${1:-} == cli ]]; then
    (cd "$work" && python3 -B "$script" shared "$base" HEAD)
  else
    head=$(git -C "$work" rev-parse HEAD)
    printf '%s %s\n' "$base" "$head" >&"$request_fd"
    IFS= read -r -d '' result <&"$result_fd"
    printf '%s' "$result"
  fi
  git -C "$work" reset -q --hard "$base"
}

shared_after() {
  printf '# changed\n' >> "$work/.github/workflows/$1"
  shared_since_base
}

shared_after_pins() {
  sed -i "$1" "$work/$pins"
  shared_since_base
}

# A new digest of the compose row, where the file has held these lines since before the change.
shared_with() {
  local base
  printf '%s\n' "${@:2}" > "$work/$1"
  git -C "$work" add -A
  git -C "$work" commit -q -m "$1"
  base=$(git -C "$work" rev-parse HEAD)
  shared_after_pins '/name: compose$/{n;s/a/b/}'
  git -C "$work" reset -q --hard HEAD^
}

check_shared() {
  local description=$1 expected=$2 actual
  shift 2
  actual=$("$@")
  check "$description" "$(is "$actual" "$expected")"
}

echo "case: a change to ci.yaml"
check_shared "names ci.yaml" .github/workflows/ci.yaml shared_after ci.yaml

echo "case: a change to ci-full.yaml"
check_shared "names ci-full.yaml" .github/workflows/ci-full.yaml shared_after ci-full.yaml

echo "case: a change to main-cache.yaml"
check_shared "names main-cache.yaml" .github/workflows/main-cache.yaml shared_after main-cache.yaml

echo "case: a change to a workflow that runs no Bazel test"
check_shared "names nothing" "" shared_after docs-site.yaml

echo "case: tool pins that the job's own steps do not read"
check_shared "a comment names nothing" "" shared_after_pins 's/# Jujutsu/# jj/'
check_shared "the digest of a tool that tests run names nothing" "" \
  shared_after_pins '/name: jj$/{n;s/a/b/}'
for row in "${retired_rows[@]}"; do
  check_shared "the digest of retired $row names nothing" "" \
    shared_after_pins "/name: $row\$/{n;s/a/b/}"
done
check_shared "a new row that nobody reads names nothing" "" \
  shared_after_pins 's/^tools:$/&\n  - name: nobody\n    digest: aaaa/'
check_shared "a deleted download without a second source names nothing" "" \
  shared_after_pins '/gitleaks/,+1d'

echo "case: tool pins that the job's own steps read"
for row in "${step_rows[@]}"; do
  check_shared "the digest of $row names the pins" "$pins" \
    shared_after_pins "/name: $row\$/{n;s/a/b/}"
done
check_shared "the digest of a row that a shared script fetches names the pins" "$pins" \
  shared_after_pins '/name: docker$/{n;s/a/b/}'
check_shared "the digest of a row that a shared script names through a variable names the pins" "$pins" \
  shared_after_pins '/name: compose$/{n;s/a/b/}'
check_shared "another registry names the pins" "$pins" shared_after_pins 's/example/other/'
check_shared "a new top-level key names the pins" "$pins" shared_after_pins '1i mirror: example.com'

echo "case: calls whose row the script finds"
found() {
  check_shared "$1" "$2" shared_with "$helper" "${@:3}"
}
found "a literal in quotes" "$pins" "ci_tools_fetch 'compose' \"\$1\""
found "a variable in braces" "$pins" 'tool="compose"' 'digest=$(ci_tools_digest "${tool}")'
found "each literal of a variable" "$pins" 'tool=compose' '[ -z "$1" ] || tool=docker' 'ci_tools_fetch "$tool" "$2"'
found "a call in a comment names nothing" "" '# ci_tools_fetch reads compose' 'ci_tools_fetch docker "$1"'

echo "case: a call whose row the script cannot find, after one whose row it can"
lost() {
  check_shared "$1 selects every target" "//..." \
    shared_with "$helper" 'ci_tools_fetch docker "$1"' "${@:2}"
}
lost "a variable that the script never sets" 'ci_tools_fetch "$tool" "$2"'
lost "a variable that is also set to no literal" 'tool=docker' '[ -z "$3" ] || tool=$3' 'ci_tools_fetch "$tool" "$2"'
lost "a variable that a loop also sets" 'tool=docker' 'for tool in compose; do ci_tools_fetch "$tool" "$2"; done'
lost "a variable that its expansion also sets" '[ -z "$3" ] || tool=docker' ': "${tool:=compose}"' 'ci_tools_fetch "$tool" "$2"'
lost "a name that is part literal" 'ci_tools_fetch "com$3" "$2"'
lost "a literal with more after its quotes" 'ci_tools_fetch "docker"$3 "$2"'
lost "a call without an argument" 'for tool in $(ci_tools_rows); do echo "$tool"; done'
lost "a row that the pins do not hold" 'ci_tools_fetch podman "$2"'

echo "case: a variable of a step, whose workflow or another step sets it"
step=.github/actions/setup-bazel/step.yml
check_shared "in the environment of the step" "//..." shared_with "$step" 'runs:' '  steps:' \
  '    - env: {tool: compose}' '      run: "[ -z $1 ] || tool=docker; ci_tools_fetch $tool $2"'
check_shared "in another step" "//..." shared_with "$step" 'runs:' '  steps:' \
  '    - run: tool=docker' '    - run: ci_tools_fetch $tool $2'

echo "case: tool pins that the script cannot read"
sed -i 's/ci_tools_/pins_/' "$work/$helper" "$work"/.github/{workflows/{ci,main-cache}.yaml,actions/setup-bazel/action.yml}
check_shared "steps without a call of the reader select every target" "//..." \
  shared_after_pins 's/# Jujutsu/# jj/'
git -C "$work" reset -q --hard "$base"
check_shared "a deleted bazel row selects every target" "//..." shared_after_pins '/name: bazel$/,+1d'
check_shared "a broken file selects every target" "//..." shared_after_pins 's/^tools:/tools: [/'
check_shared "a tool without a name selects every target" "//..." shared_after_pins 's/name: jj/id: jj/'
check_shared "a second row of one name selects every target" "//..." \
  shared_after_pins 's/name: jj/name: bazel/'

# shared_after_module <file> <sed expression> [cli]: what an edit of the file names, where the module
# below, its include and a .bazelrc have held these lines since before the change.
shared_after_module() {
  local base
  cat > "$work/MODULE.bazel" <<'STARLARK'
module(name = "fixture")

bazel_dep(name = "rules_go", version = "0.65.0")
bazel_dep(name = "gazelle", version = "0.54.0")

zig = use_extension("@hermetic_cc_toolchain//toolchain:ext.bzl", "toolchains")
use_repo(zig, "zig_sdk")

register_toolchains("@zig_sdk//toolchain:linux_amd64")
register_toolchains("@sdk//:all")

include("//bazel/tools:tools.MODULE.bazel")

go_sdk = use_extension("@rules_go//go:extensions.bzl", "go_sdk")
go_sdk.nogo(nogo = "//:nogo")

go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.module(path = "example.com/a", sum = "h1:a", version = "v1.0.0")
use_repo(go_deps, "com_example_a")

releases = use_extension("//bazel:releases.bzl", "releases")
releases.release(name = "release_a", commit = "aaaa")
use_repo(releases, "release_a")

change_base = use_repo_rule("//bazel:change_base.bzl", "change_base")
change_base(name = "migrations_base", paths = ["migrations"])

sdk = use_repo_rule("//bazel:sdk.bzl", "sdk")
sdk(name = "sdk", version = "1")

runner = use_repo_rule("//bazel:runner.bzl", "runner")
runner(name = "runner", version = "1")
STARLARK
  cat > "$work/bazel/tools/tools.MODULE.bazel" <<'STARLARK'
http_file = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_file")
http_file(name = "tool", url = "https://example.com/tool")
STARLARK
  printf 'test --run_under=@runner//:run\n' > "$work/.bazelrc"
  git -C "$work" add -A
  git -C "$work" commit -q -m module
  base=$(git -C "$work" rev-parse HEAD)
  sed -i "$2" "$work/$1"
  shared_since_base "${3:-}"
  git -C "$work" reset -q --hard HEAD^
}

# narrowed <check> <sed expression>: an edit of MODULE.bazel that Bazel-diff follows names nothing.
narrowed() {
  check_shared "$1 names nothing" "" shared_after_module MODULE.bazel "$2"
}

# whole <check> <sed expression>: an edit of MODULE.bazel that Bazel-diff cannot follow names it.
whole() {
  check_shared "$1 names MODULE.bazel" MODULE.bazel shared_after_module MODULE.bazel "$2"
}

echo "case: MODULE.bazel statements that only define or import repositories"
narrowed "a comment in the module" '1i # A comment.'
narrowed "a new version of a go_deps module" 's/v1\.0\.0/v1.1.0/'
narrowed "a go_deps repository imported" 's/use_repo(go_deps, "com_example_a")/use_repo(go_deps, "com_example_a", "com_example_b")/'
narrowed "an attribute of a repository rule's call" 's/\["migrations"\]/["migrations", "seeds"]/'
narrowed "a new call of a repository rule" '$a change_base(name = "seeds_base", paths = ["seeds"])'
narrowed "a tag of this module's own extension" 's/commit = "aaaa"/commit = "bbbb"/'

echo "case: MODULE.bazel statements that Bazel-diff cannot follow"
whole "a bazel_dep version" 's/0\.65\.0/0.66.0/'
whole "a new override" '$a single_version_override(module_name = "rules_go", patches = ["//:go.patch"])'
whole "a registered toolchain" 's/linux_amd64/linux_arm64/'
whole "the order of two registered toolchains" '/register_toolchains("@zig_sdk/{h;d};/register_toolchains("@sdk/G'
whole "a tag of another module's extension that the script does not list" 's|//:nogo|//:other_nogo|'
whole "a use_repo of another module's extension that the script does not list" '/^go_sdk\.nogo/a use_repo(go_sdk, "go_toolchains")'
whole "the call of a repository rule that a toolchain is registered from" 's/sdk(name = "sdk", version = "1")/sdk(name = "sdk", version = "2")/'
whole "the call of a repository rule that the .bazelrc names" 's/runner(name = "runner", version = "1")/runner(name = "runner", version = "2")/'
whole "a binding that moves a tag to another module's extension" 's|"//bazel:releases.bzl"|"@other//:releases.bzl"|'
whole "a repository rule's call without a literal name" '$a change_base(name = NAME, paths = ["seeds"])'
whole "a statement the script cannot read" '$a GO_VERSION = "1.25"'

echo "case: a module include and a module that does not parse"
check_shared "an edit of the include names the include" bazel/tools/tools.MODULE.bazel \
  shared_after_module bazel/tools/tools.MODULE.bazel 's|/tool"|/tool2"|'
check_shared "a module that does not parse selects every target" "//..." \
  shared_after_module MODULE.bazel 's/^module(/module((/' cli

# build_inputs_after <path>...: what build-inputs names for a commit that appends a comment to each
# path, or the line BUILD_INPUT_LINE where it is set.
build_inputs_after() {
  local path
  for path; do
    mkdir -p "$work/$(dirname "$path")"
    printf '%s\n' "${BUILD_INPUT_LINE:-# changed}" >> "$work/$path"
  done
  git -C "$work" add -A
  git -C "$work" commit -q -m change
  (cd "$work" && python3 -B "$script" build-inputs "$base" HEAD)
  git -C "$work" reset -q --hard "$base"
}

echo "case: build-inputs, the paths that other packages' builds read"
check_shared "a shared path counts" .bazelrc build_inputs_after .bazelrc
check_shared "Starlark counts in any directory" "$(printf '%s\n' deep/nested/rules.bzl packages/x/defs.bzl)" \
  build_inputs_after packages/x/defs.bzl deep/nested/rules.bzl
check_shared "any file under bazel/ counts" bazel/casecap/fragments/x.tsv \
  build_inputs_after bazel/casecap/fragments/x.tsv
check_shared "the root MODULE.bazel counts where shared names nothing" MODULE.bazel build_inputs_after MODULE.bazel
check_shared "the Go module files count at any depth" "$(printf '%s\n' go.mod pkg/go.sum tools/deep/go.work.sum)" \
  build_inputs_after go.mod pkg/go.sum tools/deep/go.work.sum
check_shared "a source file names nothing" "" build_inputs_after pkg/x.go
check_shared "a nested MODULE.bazel or bazel directory names nothing" "" \
  build_inputs_after pkg/MODULE.bazel pkg/bazel/x.txt pkg/go.mod.txt
check_shared "a mixed change names each input once, sorted" "$(printf '%s\n' bazel/x.bzl go.mod)" \
  build_inputs_after pkg/x.go go.mod bazel/x.bzl
unreadable_module() {
  BUILD_INPUT_LINE='module((' build_inputs_after MODULE.bazel
}
check_shared "a shared configuration that cannot be read selects every target" "//..." unreadable_module

exec {request_fd}>&- {result_fd}<&-
wait "$selector_pid"
summary "ci-selection-inputs.py shared and build-inputs"
