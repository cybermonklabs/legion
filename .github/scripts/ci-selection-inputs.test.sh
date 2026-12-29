#!/usr/bin/env bash
# Tests for `ci-selection-inputs.py shared`: a change to a workflow that runs the tests, ci.yaml or
# main-cache.yaml, selects every target, and a change to another workflow does not. A change to the
# CI tool pins does where it changes what the job's own steps read, or where the script cannot tell.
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
printf 'module example.invalid/repo\n\ngo 1.27.3\n' > "$work/go.mod"
printf 'unchanged\n' > "$work/unrelated.txt"
printf 'name: docs-site.yaml\n' > "$work/.github/workflows/docs-site.yaml"
for path in .github/workflows/{ci,main-cache}.yaml .github/actions/setup-bazel/action.yml; do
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
step_rows=({bazelisk,bazel,bazel-diff,bazel-remote}{,-aarch64})
printf '  - name: %s\n    digest: aaaa\n' "${step_rows[@]}" >> "$work/$pins"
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

shared_since_base() {
  git -C "$work" commit -q -am change
  (cd "$work" && python3 -B "$script" shared "$base" HEAD)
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

echo "case: a change to ci.yaml"
check "names ci.yaml" "$(is "$(shared_after ci.yaml)" .github/workflows/ci.yaml)"

echo "case: a change to main-cache.yaml"
check "names main-cache.yaml" "$(is "$(shared_after main-cache.yaml)" .github/workflows/main-cache.yaml)"

echo "case: a change to a workflow that runs no Bazel test"
check "names nothing" "$(is "$(shared_after docs-site.yaml)" "")"

echo "case: a change to the root go.mod"
shared_after_module() {
  printf 'module example.invalid/repo\n\n%b\n' "$1" > "$work/go.mod"
  git -C "$work" commit -q -am "change root go.mod"
  (cd "$work" && python3 -B "$script" shared "$base" HEAD)
  git -C "$work" reset -q --hard "$base"
}
check "another Go version names go.mod" "$(is "$(shared_after_module 'go 1.27.4')" go.mod)"
check "a toolchain line names go.mod" "$(is "$(shared_after_module 'go 1.27.3\n\ntoolchain go1.27.4')" go.mod)"
check "a requirement names nothing" "$(is "$(shared_after_module 'go 1.27.3\n\nrequire example.invalid/dep v1.0.0')" "")"
git -C "$work" rm -q go.mod
git -C "$work" commit -q -m "a commit with no root go.mod"
check "a base with no go.mod names it" "$(is "$(cd "$work" && python3 -B "$script" shared HEAD "$base")" go.mod)"
git -C "$work" reset -q --hard "$base"

echo "case: a change to a file that no test run reads"
printf 'changed\n' > "$work/unrelated.txt"
git -C "$work" commit -q -am "change unrelated file"
check "names nothing" "$(is "$(cd "$work" && python3 -B "$script" shared "$base" HEAD)" "")"

echo "case: tool pins that the job's own steps do not read"
check "a comment names nothing" "$(is "$(shared_after_pins 's/# Jujutsu/# jj/')" "")"
check "the digest of a tool that tests run names nothing" \
  "$(is "$(shared_after_pins '/name: jj$/{n;s/a/b/}')" "")"
check "a new row that nobody reads names nothing" \
  "$(is "$(shared_after_pins 's/^tools:$/&\n  - name: nobody\n    digest: aaaa/')" "")"
check "a deleted download without a second source names nothing" \
  "$(is "$(shared_after_pins '/gitleaks/,+1d')" "")"

echo "case: tool pins that the job's own steps read"
for row in "${step_rows[@]}"; do
  check "the digest of $row names the pins" \
    "$(is "$(shared_after_pins "/name: $row\$/{n;s/a/b/}")" "$pins")"
done
check "the digest of a row that a shared script fetches names the pins" \
  "$(is "$(shared_after_pins '/name: docker$/{n;s/a/b/}')" "$pins")"
check "the digest of a row that a shared script names through a variable names the pins" \
  "$(is "$(shared_after_pins '/name: compose$/{n;s/a/b/}')" "$pins")"
check "another registry names the pins" "$(is "$(shared_after_pins 's/example/other/')" "$pins")"
check "a new top-level key names the pins" "$(is "$(shared_after_pins '1i mirror: example.com')" "$pins")"

echo "case: calls whose row the script finds"
found() {
  check "$1" "$(is "$(shared_with "$helper" "${@:3}")" "$2")"
}
found "a literal in quotes" "$pins" "ci_tools_fetch 'compose' \"\$1\""
found "a variable in braces" "$pins" 'tool="compose"' 'digest=$(ci_tools_digest "${tool}")'
found "each literal of a variable" "$pins" 'tool=compose' '[ -z "$1" ] || tool=docker' 'ci_tools_fetch "$tool" "$2"'
found "a call in a comment names nothing" "" '# ci_tools_fetch reads compose' 'ci_tools_fetch docker "$1"'

echo "case: a call whose row the script cannot find, after one whose row it can"
lost() {
  check "$1 selects every target" \
    "$(is "$(shared_with "$helper" 'ci_tools_fetch docker "$1"' "${@:2}")" "//...")"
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
check "in the environment of the step" "$(is "$(shared_with "$step" 'runs:' '  steps:' \
  '    - env: {tool: compose}' '      run: "[ -z $1 ] || tool=docker; ci_tools_fetch $tool $2"')" "//...")"
check "in another step" "$(is "$(shared_with "$step" 'runs:' '  steps:' \
  '    - run: tool=docker' '    - run: ci_tools_fetch $tool $2')" "//...")"

echo "case: tool pins that the script cannot read"
sed -i 's/ci_tools_/pins_/' "$work/$helper" "$work"/.github/{workflows/{ci,main-cache}.yaml,actions/setup-bazel/action.yml}
check "steps without a call of the reader select every target" \
  "$(is "$(shared_after_pins 's/# Jujutsu/# jj/')" "//...")"
git -C "$work" reset -q --hard "$base"
check "a deleted bazel row selects every target" "$(is "$(shared_after_pins '/name: bazel$/,+1d')" "//...")"
check "a broken file selects every target" "$(is "$(shared_after_pins 's/^tools:/tools: [/')" "//...")"
check "a tool without a name selects every target" "$(is "$(shared_after_pins 's/name: jj/id: jj/')" "//...")"
check "a second row of one name selects every target" \
  "$(is "$(shared_after_pins 's/name: jj/name: bazel/')" "//...")"

summary "ci-selection-inputs.py shared"
