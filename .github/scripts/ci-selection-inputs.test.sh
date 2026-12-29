#!/usr/bin/env bash
# Tests for `ci-selection-inputs.py shared`: a change to a workflow that runs the tests, ci.yaml or
# main-cache.yaml, selects every target, and a change to another workflow does not. A change to the
# CI tool pins does where it changes what the job's own steps read, or where the script cannot tell.
# A change to MODULE.bazel does where one of its statements changes, and a change to a module
# include does whole.
#
# Each case commits one change in a miniature repository and runs the real script there. That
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

# names <check> <expected> <command> [<argument>...]: run one case, and check that each of its steps
# exits 0 and that it prints exactly the expected paths. The case runs in its own shell with errexit
# on, so it stops at its first failing step, and that status fails the check whatever the case
# printed: a case that expects no path does not pass where the script fails before it prints. The
# work tree is then reset to the base, whichever step stopped the case.
names() {
  local out status
  set +e
  out=$(set -e; "${@:3}")
  status=$?
  set -e
  git -C "$work" reset -q --hard "$base"
  if [[ $status -ne 0 ]]; then
    echo "  exit $status: ${*:3}"
  fi
  check "$1" "$(is "$status:$out" "0:$2")"
}

# shared_since_base: commit the change, print what the script names for it, and reset to the base.
# The script's status survives the reset. A change that commits nothing stops the case.
shared_since_base() {
  local status=0
  git -C "$work" commit -q -am change
  (cd "$work" && python3 -B "$script" shared "$base" HEAD) || status=$?
  git -C "$work" reset -q --hard "$base"
  return "$status"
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

echo "case: a change to ci.yaml"
names "names ci.yaml" .github/workflows/ci.yaml shared_after ci.yaml

echo "case: a change to ci-full.yaml"
names "names ci-full.yaml" .github/workflows/ci-full.yaml shared_after ci-full.yaml

echo "case: a change to main-cache.yaml"
names "names main-cache.yaml" .github/workflows/main-cache.yaml shared_after main-cache.yaml

echo "case: a change to a workflow that runs no Bazel test"
names "names nothing" "" shared_after docs-site.yaml

echo "case: tool pins that the job's own steps do not read"
names "a comment names nothing" "" shared_after_pins 's/# Jujutsu/# jj/'
names "the digest of a tool that tests run names nothing" "" shared_after_pins '/name: jj$/{n;s/a/b/}'
for row in "${retired_rows[@]}"; do
  names "the digest of retired $row names nothing" "" shared_after_pins "/name: $row\$/{n;s/a/b/}"
done
names "a new row that nobody reads names nothing" "" \
  shared_after_pins 's/^tools:$/&\n  - name: nobody\n    digest: aaaa/'
names "a deleted download without a second source names nothing" "" shared_after_pins '/gitleaks/,+1d'

echo "case: tool pins that the job's own steps read"
for row in "${step_rows[@]}"; do
  names "the digest of $row names the pins" "$pins" shared_after_pins "/name: $row\$/{n;s/a/b/}"
done
names "the digest of a row that a shared script fetches names the pins" "$pins" \
  shared_after_pins '/name: docker$/{n;s/a/b/}'
names "the digest of a row that a shared script names through a variable names the pins" "$pins" \
  shared_after_pins '/name: compose$/{n;s/a/b/}'
names "another registry names the pins" "$pins" shared_after_pins 's/example/other/'
names "a new top-level key names the pins" "$pins" shared_after_pins '1i mirror: example.com'

echo "case: calls whose row the script finds"
found() {
  names "$1" "$2" shared_with "$helper" "${@:3}"
}
found "a literal in quotes" "$pins" "ci_tools_fetch 'compose' \"\$1\""
found "a variable in braces" "$pins" 'tool="compose"' 'digest=$(ci_tools_digest "${tool}")'
found "each literal of a variable" "$pins" 'tool=compose' '[ -z "$1" ] || tool=docker' 'ci_tools_fetch "$tool" "$2"'
found "a call in a comment names nothing" "" '# ci_tools_fetch reads compose' 'ci_tools_fetch docker "$1"'

echo "case: a call whose row the script cannot find, after one whose row it can"
lost() {
  names "$1 selects every target" "//..." shared_with "$helper" 'ci_tools_fetch docker "$1"' "${@:2}"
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
names "in the environment of the step" "//..." shared_with "$step" 'runs:' '  steps:' \
  '    - env: {tool: compose}' '      run: "[ -z $1 ] || tool=docker; ci_tools_fetch $tool $2"'
names "in another step" "//..." shared_with "$step" 'runs:' '  steps:' \
  '    - run: tool=docker' '    - run: ci_tools_fetch $tool $2'

echo "case: tool pins that the script cannot read"
sed -i 's/ci_tools_/pins_/' "$work/$helper" "$work"/.github/{workflows/{ci,main-cache}.yaml,actions/setup-bazel/action.yml}
names "steps without a call of the reader select every target" "//..." \
  shared_after_pins 's/# Jujutsu/# jj/'
git -C "$work" reset -q --hard "$base"
names "a deleted bazel row selects every target" "//..." shared_after_pins '/name: bazel$/,+1d'
names "a broken file selects every target" "//..." shared_after_pins 's/^tools:/tools: [/'
names "a tool without a name selects every target" "//..." shared_after_pins 's/name: jj/id: jj/'
names "a second row of one name selects every target" "//..." shared_after_pins 's/name: jj/name: bazel/'

# shared_after_module <file> <sed expression>: what an edit of the file names, where the module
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

# No registration names @payload, and a registered toolchain's implementation can read it.
source = use_repo_rule("//bazel:source.bzl", "source")
source(name = "payload", version = "one")
source(name = "label", version = "Ã©")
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
  shared_since_base
  git -C "$work" reset -q --hard HEAD^
}

# narrowed <check> <sed expression>: an edit of MODULE.bazel that changes no statement names nothing.
narrowed() {
  names "$1 names nothing" "" shared_after_module MODULE.bazel "$2"
}

# whole <check> <sed expression>: an edit of MODULE.bazel that changes a statement names it.
whole() {
  names "$1 names MODULE.bazel" MODULE.bazel shared_after_module MODULE.bazel "$2"
}

echo "case: MODULE.bazel edits that change no statement"
narrowed "a comment in the module" '1i # A comment.'
narrowed "a comment deleted" '/^# No registration names/d'
narrowed "a call laid out over more lines" 's/^sdk(name = "sdk", version = "1")$/sdk(\n    name = "sdk",\n    version = "1",\n)/'

echo "case: MODULE.bazel edits that Python reads as no change and Bazel reads as one"
# Bazel ends a comment at a line feed alone, and keeps the bytes that an escape names, where Python
# decodes them: "\303\251" is c3 a9 to Bazel and the same two code points as "Ã©" to Python.
whole "a comment that swallows a statement after a carriage return" '1s/^/# A comment.\r/'
whole "the bytes of a literal written as escapes" 's/"Ã©"/"\\303\\251"/'

echo "case: another spelling of a literal, which the comparison counts without decoding it"
whole "a literal written with an escape" 's/version = "v1\.0\.0"/version = "v1.0.\\060"/'
whole "a string in other quotes" "s/\"v1\\.0\\.0\"/'v1.0.0'/"

echo "case: MODULE.bazel statements that only define or import repositories"
# Bazel-diff's query does not show which toolchain a test resolves, so these select every target.
whole "a new version of a go_deps module" 's/v1\.0\.0/v1.1.0/'
whole "a go_deps repository imported" 's/use_repo(go_deps, "com_example_a")/use_repo(go_deps, "com_example_a", "com_example_b")/'
whole "an attribute of a repository rule's call" 's/\["migrations"\]/["migrations", "seeds"]/'
whole "a new call of a repository rule" '$a change_base(name = "seeds_base", paths = ["seeds"])'
whole "a tag of this module's own extension" 's/commit = "aaaa"/commit = "bbbb"/'
whole "the call of a repository rule that no registration names" 's/version = "one"/version = "two"/'
whole "the order of two calls of repository rules" '/^sdk(name/{h;d};/^runner(name/G'

echo "case: other MODULE.bazel statements"
whole "a bazel_dep version" 's/0\.65\.0/0.66.0/'
whole "a new override" '$a single_version_override(module_name = "rules_go", patches = ["//:go.patch"])'
whole "a registered toolchain" 's/linux_amd64/linux_arm64/'
whole "the order of two registered toolchains" '/register_toolchains("@zig_sdk/{h;d};/register_toolchains("@sdk/G'
whole "a tag of another module's extension" 's|//:nogo|//:other_nogo|'
whole "a use_repo of another module's extension" '/^go_sdk\.nogo/a use_repo(go_sdk, "go_toolchains")'
whole "the call of a repository rule that a toolchain is registered from" 's/sdk(name = "sdk", version = "1")/sdk(name = "sdk", version = "2")/'
whole "the call of a repository rule that the .bazelrc names" 's/runner(name = "runner", version = "1")/runner(name = "runner", version = "2")/'
whole "a binding that moves a tag to another module's extension" 's|"//bazel:releases.bzl"|"@other//:releases.bzl"|'
whole "a repository rule's call without a literal name" '$a change_base(name = NAME, paths = ["seeds"])'
whole "a statement that is no call" '$a GO_VERSION = "1.25"'

echo "case: a module include and a module that does not parse"
names "an edit of the include names the include" bazel/tools/tools.MODULE.bazel \
  shared_after_module bazel/tools/tools.MODULE.bazel 's|/tool"|/tool2"|'
names "a module that does not parse selects every target" "//..." \
  shared_after_module MODULE.bazel 's/^module(/module((/'

summary "ci-selection-inputs.py shared"
