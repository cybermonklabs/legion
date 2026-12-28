#!/usr/bin/env bash
# Tests for `ci-selection-inputs.py shared`: a change to a workflow that runs the tests, ci.yaml or
# main-cache.yaml, selects every target, and a change to another workflow does not. A change to the
# CI tool pins does where it changes what the job's own steps read, or where the script cannot tell.
#
# Each case commits one change in a miniature repository and runs the real script there. That
# repository holds the real setup-bazel action and workflows, so a step that names its row in a form
# the script does not read fails a case here.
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
for path in .github/workflows/{ci,main-cache}.yaml .github/actions/setup-bazel/action.yml; do
  cat "$script_dir/../../$path" > "$work/$path"
done
helper=bazel/tools/test-docker.sh
printf '. .github/scripts/ci-tools.sh\nci_tools_fetch docker "$1"\n' > "$work/$helper"
pins=.github/ci-tools.yaml
cat > "$work/$pins" <<'YAML'
registry: ghcr.io/example/ci
tools:
  # Jujutsu, which tests run.
  - name: jj
    digest: aaaa
  - name: docker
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

echo "case: a change to ci.yaml"
check "names ci.yaml" "$(is "$(shared_after ci.yaml)" .github/workflows/ci.yaml)"

echo "case: a change to main-cache.yaml"
check "names main-cache.yaml" "$(is "$(shared_after main-cache.yaml)" .github/workflows/main-cache.yaml)"

echo "case: a change to a workflow that runs no Bazel test"
check "names nothing" "$(is "$(shared_after docs-site.yaml)" "")"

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
check "a deleted bazel row names the pins" "$(is "$(shared_after_pins '/name: bazel$/,+1d')" "$pins")"
check "another registry names the pins" "$(is "$(shared_after_pins 's/example/other/')" "$pins")"
check "a new top-level key names the pins" "$(is "$(shared_after_pins '1i mirror: example.com')" "$pins")"

echo "case: tool pins that the script cannot read"
sed -i 's/fetch docker/fetch "$tool"/' "$work/$helper"
check "a shared script that names no row selects every target" \
  "$(is "$(shared_after_pins 's/# Jujutsu/# jj/')" "//...")"
check "a broken file selects every target" "$(is "$(shared_after_pins 's/^tools:/tools: [/')" "//...")"
check "a tool without a name selects every target" "$(is "$(shared_after_pins 's/name: jj/id: jj/')" "//...")"
check "a second row of one name selects every target" \
  "$(is "$(shared_after_pins 's/name: jj/name: bazel/')" "//...")"

summary "ci-selection-inputs.py shared"
