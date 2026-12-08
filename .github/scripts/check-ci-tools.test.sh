#!/usr/bin/env bash
# Tests for `check-ci-tools.sh`: one red case per refusal it makes and one green case beside it,
# so each rule is shown to refuse what it should and to pass what it should.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# gate into it — the entry script, its collector, the schema and the policy directory — so the
# code under test is the code CI runs, not a copy that can drift: the script resolves its root
# from its own path (`cd "$(dirname "$0")/../.."`), which the symlink puts at the fixture root.
# A fixture holds the whole green tree — the manifest, the two pins the rows agree with, a
# workflow and an action — and a red case changes one thing in it.
# A refusal of the policy is asserted by its sentence, the file and the line; a refusal of the
# schema by the node of the manifest's view jv names and the keyword that failed there, since
# jv's words are jv's.
#
# NO CASE REACHES THE NETWORK. The check under test reads the tree alone and has no mode that
# reads the package, because .github/scripts/mirror-ci-tools.sh reads the package on every run of
# the ci-images job and is the only judge of a copy's state. jv and conftest come from PATH: CI
# installs mise.toml's pins of both through .github/actions/install-mise before this runs.
#
# No case runs the gate over this repository's own tree: the lint job does, through
# `mise run ci:lint`'s check:ci-tools, on every change, so a case here would only reach that same
# verdict a second time in the same CI run.
#
# Run from anywhere: .github/scripts/check-ci-tools.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
check_script="$script_dir/check-ci-tools.sh"
repo_paths_script="$script_dir/repo-paths.sh"
collector_script="$script_dir/ci-tools-input.py"
schema_file="$repo_root/.github/ci-tools.schema.json"
policy_dir="$repo_root/rules/conftest/ci-tools"
model_tools=.github/actions/install-model-tools
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

for tool in jv conftest jq; do
  if ! command -v "$tool" > /dev/null; then
    echo "FAIL: no $tool on PATH; the gate under test runs it, and CI prepares mise.toml's pin of it through .github/actions/install-mise" >&2
    exit 1
  fi
done

# colon is the colon of a path:line that the check under test prints. It is built at run
# time so that this file's text holds no path followed by a colon and a line number, which
# ci_citations.py refuses wherever it stands under .github.
colon=':'

# The digests the fixtures use. Made up: nothing fetches them, and what each case reads is the
# row and the pin they match.
TOOL=0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
MISE=1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
JJ=2c3d4e5f607182932c3d4e5f607182932c3d4e5f607182932c3d4e5f60718293
BUN=3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
SOLO=5f60718293a4b5c65f60718293a4b5c65f60718293a4b5c65f60718293a4b5c6
UV=4e5f60718293a4b54e5f60718293a4b54e5f60718293a4b54e5f60718293a4b5
UV_ARCHIVE=60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
PLUGIN=718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8
REGISTRY=ghcr.io/example/fixture/ci
TOOL_URL=https://github.com/example/tool/releases/download/v1.0.0/tool_1.0.0_linux_amd64.tar.gz
MISE_URL=https://github.com/example/mise/releases/download/v7.7.7/mise-v7.7.7-linux-x64
JJ_URL=https://github.com/example/jj/releases/download/v5.5.5/jj-v5.5.5-x86_64.tar.gz
BUN_URL=https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.9.tgz
SOLO_URL=https://github.com/example/solo/releases/download/v2.2.2/solo-2.2.2.tar.gz
UV_URL=https://github.com/example/uv/releases/download/6.6.6/uv-x86_64-unknown-linux-gnu.tar.gz
UV_WHEEL=https://files.pythonhosted.org/packages/py3/u/uv/uv-6.6.6-py3-none-any.whl
PLUGIN_URL=https://github.com/example/pulumi-docker/releases/download/v4.4.4/pulumi-resource-docker-v4.4.4-linux-amd64.tar.gz
PLUGIN_VENDOR=https://get.pulumi.com/releases/plugins/pulumi-resource-docker-v4.4.4-linux-amd64.tar.gz

pins() {
  local root=$1 bun=${2:-9.9.9} mise_version=${3:-v7.7.7} mise_sha256=${4:-$MISE} \
    jj_tool=${5:-github:example/jj@5.5.5} uv_version=${6:-6.6.6} uv_sha256=${7:-$UV_ARCHIVE} \
    docker_plugin=${8:-4.4.4}
  printf '%s\n' "$bun" > "$root/.bun-version"
  cat > "$root/packages/daemon/docker/worker.Dockerfile" <<DOCKERFILE
# syntax=docker/dockerfile:1
ARG MISE_VERSION=$mise_version
ARG MISE_SHA256=$mise_sha256
ARG JJ_TOOL=$jj_tool
ARG UV_VERSION=$uv_version
ARG UV_SHA256=$uv_sha256
FROM scratch
DOCKERFILE
  cat > "$root/packages/envoy/infra/internal/pulumitest/pulumitest.go" <<GO
package pulumitest

// DockerPluginVersion is the plugin version the live programs pin.
const DockerPluginVersion = "$docker_plugin"
GO
}

# fixture <name> [self-pinned row name]: a green tree with six rows, the pins they agree with,
# and a workflow and an action that fetch a tool through the helper and name no URL
# of their own. Echoes the fixture root. Each case names its own tree: two cases sharing a name
# would share a tree, so a repeated name is refused here rather than surfacing as the `ln -s`
# below failing.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/actions/install-tool" \
    "$root/packages/daemon/docker" "$root/packages/envoy/infra/internal/pulumitest" "$root/rules/conftest"
  ln -s "$check_script" "$root/.github/scripts/check-ci-tools.sh"
  ln -s "$collector_script" "$root/.github/scripts/ci-tools-input.py"
  ln -s "$schema_file" "$root/.github/ci-tools.schema.json"
  ln -s "$policy_dir" "$root/rules/conftest/ci-tools"
  # The gate reads this repository's own name out of what repo-paths.sh answers, and refuses
  # with no other verdict when it cannot run it, so the fixture holds the real script beside the
  # gate. The name every fixture is judged against is the one that script defaults to,
  # cybermonklabs/legion, because the gate takes GITHUB_REPOSITORY out of its environment.
  ln -s "$repo_paths_script" "$root/.github/scripts/repo-paths.sh"
  pins "$root"
  cat > "$root/.github/ci-tools.yaml" <<YAML
registry: $REGISTRY

tools:
  - name: ${2:-tool}
    version: 1.0.0
    digest: $TOOL
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: $TOOL_URL
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: $TOOL_URL
    mirror_member: ""

  - name: mise
    version: 7.7.7
    digest: $MISE
    digest_of: the release binary, whole
    primary_source: github-release
    primary: $MISE_URL
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: $MISE_URL
    mirror_member: ""

  - name: jj
    version: 5.5.5
    digest: $JJ
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: $JJ_URL
    mirror_member: ./jj

  - name: bun-linux-x64
    version: 9.9.9
    digest: $BUN
    digest_of: the installed bun binary
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@oven/bun-linux-x64"
    npm_member: package/bin/bun

  - name: uv
    version: 6.6.6
    digest: $UV
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: $UV_URL
    primary_digest: $UV_ARCHIVE
    primary_digest_of: the release tarball, whole
    primary_member: uv-x86_64-unknown-linux-gnu/uv
    second_source: pypi
    max_time: 60
    second_url: $UV_WHEEL
    second_member: uv-6.6.6.data/scripts/uv

  - name: pulumi-docker
    version: 4.4.4
    digest: $PLUGIN
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: $PLUGIN_URL
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: pulumi-releases
    max_time: 60
    second_url: $PLUGIN_VENDOR
    second_member: ""
YAML
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [push]
jobs:
  lint:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/install-tool
YAML
  cat > "$root/.github/actions/install-tool/action.yml" <<'YAML'
name: Install tool
description: Installs the tool through the one helper, so it names no URL of its own.
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        . "$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh"
        ci_tools_fetch tool "$RUNNER_TEMP/tool.tar.gz"
YAML
  echo "$root"
}

# run_gate <root>: the check under test against that tree. Sets `out` to the combined output and
# `status` to the exit code. Not a subshell, so both survive the call.
run_gate() {
  set +e
  out=$("$1/.github/scripts/check-ci-tools.sh" 2>&1)
  status=$?
  set -e
}

# holds <text> <fixed string>: true/false for check, a fixed string rather than contains' regex,
# for jv's lines, which quote patterns and JSON pointers.
holds() { grep -Fq -- "$2" <<<"$1" && echo true || echo false; }

# schema_refuses <description> <jv's line>: the gate failed on the schema, with jv's line for
# the node and the keyword that failed there.
schema_refuses() {
  check "fails" "$(is "$status" 1)"
  check "names the schema" "$(contains "$out" '^::error file=.github/ci-tools.schema.json::')"
  check "$1" "$(holds "$out" "$2")"
}

echo "case: a tree every rule passes"
root=$(fixture green)
run_gate "$root"
check "exits 0" "$(is "$status" 0)"
check "counts the rows, counts the entries, and says each row agrees with its pin" \
  "$(contains "$out" '^.github/ci-tools.yaml holds 6 row(s), each agreeing with the pin that installs it, and 0 no_second_source entries;')"
check "and sweeps .github for a short reference" \
  "$(contains "$out" 'none names a tool blob by a registry reference$')"

echo "case: rule 1 — a row that carries no digest_of"
root=$(fixture shape-missing-field)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: partial
    version: 1.0.0
    digest: $TOOL
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@oven/bun-linux-x64"
    npm_member: package/bin/bun
YAML
run_gate "$root"
schema_refuses "names the row's node and the field it carries no value for" \
  "- at '/root/fields/tools/items/6/fields': missing property 'digest_of'"
check "and the policy refuses nothing more" \
  "$(is "$(contains "$out" '^::error::[0-9]* problem(s)')" false)"

echo "case: rule 1 — a digest that is not 64 lower-case hex"
root=$(fixture shape-digest)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: shouty
    version: 1.0.0
    digest: sha256:${TOOL^^}
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@oven/bun-linux-x64"
    npm_member: package/bin/bun
YAML
run_gate "$root"
schema_refuses "names the row's digest and the bare 64-hex form it does not match" \
  "- at '/root/fields/tools/items/6/fields/digest/text': 'sha256:${TOOL^^}' does not match pattern '^[0-9a-f]{64}\$'"

echo "case: rule 1 — two rows with one name"
root=$(fixture shape-two-names)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: tool
    version: 2.0.0
    digest: $BUN
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@oven/bun-linux-x64"
    npm_member: package/bin/bun
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the row the earlier one is on" \
  "$(contains "$out" 'tool is also the name of the row on line 4, and a call site naming it would read one of the two')"

echo "case: rule 1 — a second_source neither source serves"
root=$(fixture shape-second-source)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: elsewhere
    version: 1.0.0
    digest: $BUN
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: s3
    max_time: 60
YAML
run_gate "$root"
schema_refuses "names the row's second_source and the six words the helper serves" \
  "- at '/root/fields/tools/items/6/fields/second_source/value': value must be one of 'github-release', 'ghcr-mirror', 'npm', 'pypi', 'pulumi-releases', 'helm-releases'"

echo "case: rule 1 — a primary that does not hold the row's version"
root=$(fixture shape-primary-version)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: adrift
    version: 4.4.4
    digest: $BUN
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: https://github.com/example/tool/releases/download/v4.4.3/adrift-4.4.3.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/tool/releases/download/v4.4.4/adrift-4.4.4.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the URL and the version it does not hold" \
  "$(contains "$out" "the adrift row's primary is https://github.com/example/tool/releases/download/v4.4.3/adrift-4.4.3.tar.gz and this row's version is 4.4.4, which that URL does not hold")"
check "and says what such a row does" \
  "$(contains "$out" 'installs one version and pins another')"

echo "case: rule 2 — a bun row at a version .bun-version does not pin"
root=$(fixture pin-bun)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: bun-linux-aarch64
    version: 9.9.8
    digest: $BUN
    digest_of: the installed bun binary
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@oven/bun-linux-aarch64"
    npm_member: package/bin/bun
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both values and both files" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the bun-linux-aarch64 row's version is 9.9.8 and .bun-version pins 9.9.9")"
check "and says the bun rows move in the second commit of a Bun raise, with the pin, and that no call site moves" \
  "$(contains "$out" 'Raising Bun takes two commits, unlike raising any other tool here: the new oven/bun row of .github/ci-images.yaml first, then .bun-version, the ARG BUN_VERSION default of packages/daemon/docker/worker.Dockerfile and every FROM on the row it leaves, and the three bun-\* rows of this file move in that second commit, with .bun-version. No call site moves, because a call site names a row rather than a version; that is also why a second row of this tool would have no name one could use.')"

echo "case: rule 2 — the mise row and ARG MISE_VERSION disagree"
root=$(fixture pin-mise-version)
pins "$root" 9.9.9 v8.8.8
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both values and both files" \
  "$(contains "$out" "the mise row's version is 7.7.7 and packages/daemon/docker/worker.Dockerfile pins ARG MISE_VERSION=v8.8.8, which is 8.8.8 without its leading v")"

echo "case: rule 2 — the mise row and ARG MISE_SHA256 disagree"
root=$(fixture pin-mise-digest)
pins "$root" 9.9.9 v7.7.7 "$BUN"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both digests and both files" \
  "$(contains "$out" "the mise row's digest is $MISE and packages/daemon/docker/worker.Dockerfile pins ARG MISE_SHA256=$BUN")"
check "and says one admits what the other refuses" \
  "$(contains "$out" 'one of the two admits bytes the other refuses')"

echo "case: rule 2 — the jj row and ARG JJ_TOOL disagree"
root=$(fixture pin-jj)
pins "$root" 9.9.9 v7.7.7 "$MISE" github:example/jj@6.6.6
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both values and both files" \
  "$(contains "$out" "the jj row's version is 5.5.5 and packages/daemon/docker/worker.Dockerfile pins ARG JJ_TOOL=github:example/jj@6.6.6, whose version is 6.6.6")"

# arm64_row <root> <name> <version>: appends the arm64 build of a tool at that version, in the
# shape the manifest's -aarch64 rows take, with URLs that hold the version so rule 1 reads nothing
# else in them.
arm64_row() {
  cat >> "$1/.github/ci-tools.yaml" <<YAML

  - name: $2
    version: $3
    digest: $SOLO
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: https://github.com/example/tool/releases/download/v$3/tool_$3_linux_arm64.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/tool/releases/download/v$3/tool_$3_linux_arm64.tar.gz
    mirror_member: ""
YAML
}

echo "case: rule 2 — gotestsum is its own pin and its arm64 row agrees"
root=$(fixture pin-arm64-agrees gotestsum)
arm64_row "$root" gotestsum-aarch64 1.0.0
run_gate "$root"
check "exits 0" "$(is "$status" 0)"
check "and counts the arm64 row with the rest" \
  "$(contains "$out" '^.github/ci-tools.yaml holds 7 row(s), each agreeing with the pin that installs it')"

echo "case: rule 2 — the gotestsum-aarch64 row is at another version than its base row"
root=$(fixture pin-arm64-version gotestsum)
arm64_row "$root" gotestsum-aarch64 2.0.0
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both rows and both versions" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the gotestsum-aarch64 row's version is 2.0.0 and the gotestsum row's is 1.0.0.")"
check "and says the two move together" "$(contains "$out" 'move the two rows together')"

echo "case: rule 2 — an -aarch64 row whose base row the manifest does not hold"
root=$(fixture pin-arm64-orphan)
arm64_row "$root" orphan-aarch64 1.0.0
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the row and the base row it lacks" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the orphan-aarch64 row is the arm64 build of a orphan row this file does not hold")"

echo "case: rule 2 — the bun aarch64 row answers to .bun-version, not to a base row"
# bun-linux-aarch64 has no bun-linux row beside it, by the naming Bun's own assets use, and the
# clause above leaves it to the .bun-version one: a bun row at the pinned version is no orphan.
root=$(fixture pin-arm64-bun)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: bun-linux-aarch64
    version: 9.9.9
    digest: $SOLO
    digest_of: the installed bun binary
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@oven/bun-linux-aarch64"
    npm_member: package/bin/bun
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 2 — the uv row and ARG UV_VERSION disagree"
# The uv row answers to the same file the mise row does, and for the same reason: the image's
# own toolchain stage builds uv from that ARG, so a row at another version installs one uv and
# the image builds another.
root=$(fixture pin-uv-version)
pins "$root" 9.9.9 v7.7.7 "$MISE" github:example/jj@5.5.5 8.8.8
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both values and both files" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the uv row's version is 6.6.6 and packages/daemon/docker/worker.Dockerfile pins ARG UV_VERSION=8.8.8.")"
check "and says which of the two to move" \
  "$(contains "$out" 'move this row to the ARG.s version, or the ARG to the row.s.')"

echo "case: rule 2 — the uv row's primary_digest and ARG UV_SHA256 disagree"
# The row's own `digest` is of the binary inside the tarball, so the literal that answers to
# the ARG is `primary_digest`: both are the digest of the archive that release serves.
root=$(fixture pin-uv-digest)
pins "$root" 9.9.9 v7.7.7 "$MISE" github:example/jj@5.5.5 6.6.6 "$BUN"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both digests and both files" \
  "$(contains "$out" "the uv row's primary_digest is $UV_ARCHIVE and packages/daemon/docker/worker.Dockerfile pins ARG UV_SHA256=$BUN")"
check "and says one admits what the other refuses" \
  "$(contains "$out" 'one of the two admits bytes the other refuses')"

echo "case: rule 2 — the pulumi-docker row and const DockerPluginVersion disagree"
root=$(fixture pin-docker-plugin)
pins "$root" 9.9.9 v7.7.7 "$MISE" github:example/jj@5.5.5 6.6.6 "$UV_ARCHIVE" 5.5.5
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both values and both files" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the pulumi-docker row's version is 4.4.4 and packages/envoy/infra/internal/pulumitest/pulumitest.go pins const DockerPluginVersion = \"5.5.5\".")"
check "and says which of the two to move" \
  "$(contains "$out" "move this row to the constant's version, or the constant to the row's.")"

helm_row() {
  cat >> "$1/.github/ci-tools.yaml" <<YAML

  - name: helm
    version: $2
    digest: $SOLO
    digest_of: the release tarball, whole
    primary_source: helm-releases
    primary: https://get.helm.sh/helm-v$2-linux-amd64.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://get.helm.sh/helm-v$2-linux-amd64.tar.gz
    mirror_member: ""
YAML
}

# render_nats <root> [line]: writes packages/envoy/loadtest/cluster/render-nats.sh holding that
# line, by default the HELM= line a helm row at 3.3.3 agrees with. The green fixture writes no
# such file and holds no helm row, which is the tree in which the gate does not read it.
render_nats() {
  mkdir -p "$1/packages/envoy/loadtest/cluster"
  printf '#!/usr/bin/env bash\n%s\n' "${2:-HELM=helm.sh/helm/v3/cmd/helm@v3.3.3}" \
    > "$1/packages/envoy/loadtest/cluster/render-nats.sh"
}

echo "case: rule 2 — the helm row at the version render-nats.sh's HELM= line pins"
root=$(fixture pin-helm-agrees)
helm_row "$root" 3.3.3
render_nats "$root"
run_gate "$root"
check "exits 0" "$(is "$status" 0)"
check "and counts the helm row with the rest" \
  "$(contains "$out" '^.github/ci-tools.yaml holds 7 row(s), each agreeing with the pin that installs it')"

echo "case: rule 2 — the helm row and render-nats.sh's HELM= line disagree"
# The render runs an installed helm only where it answers the version that line names, so a row
# at another version installs a helm the render passes over for one it builds itself.
root=$(fixture pin-helm-version)
helm_row "$root" 3.3.3
render_nats "$root" HELM=helm.sh/helm/v3/cmd/helm@v3.4.0
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both values and both files" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the helm row's version is 3.3.3 and packages/envoy/loadtest/cluster/render-nats.sh pins HELM=helm.sh/helm/v3/cmd/helm@v3.4.0, whose version is 3.4.0.")"
check "and says which of the two to move" \
  "$(contains "$out" "move this row to the HELM= line's version, or that line to the row's.$")"

echo "case: rule 2 — a helm row and no render-nats.sh"
root=$(fixture pin-helm-no-render)
helm_row "$root" 3.3.3
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file and the row that answers to it" \
  "$(contains "$out" "^packages/envoy/loadtest/cluster/render-nats.sh${colon}1: this file is missing or is not readable as text, and the helm row of .github/ci-tools.yaml carries the version its HELM= line pins\$")"

echo "case: rule 2 — a helm row and a render-nats.sh with no HELM= line"
# A comment that names the pin is no pin: the line the gate reads is the assignment the script
# runs.
root=$(fixture pin-helm-no-line)
helm_row "$root" 3.3.3
render_nats "$root" '# HELM=helm.sh/helm/v3/cmd/helm@v3.3.3'
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file and the line it lacks" \
  "$(contains "$out" "^packages/envoy/loadtest/cluster/render-nats.sh${colon}1: this file declares no HELM=helm.sh/helm/v<major>/cmd/helm@v<version> line, and the helm row of .github/ci-tools.yaml carries what it pins\$")"

quint_row() {
  local root=$1 name=$2 version=$3 digest=$4
  local url="https://github.com/example/models/releases/download/v$version/$name-$version.tar.gz"
  cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: $name
    version: $version
    digest: $digest
    digest_of: the release asset, whole
    primary_source: github-release
    primary: $url
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: $url
    mirror_member: ""
YAML
}

quint_fixture() {
  local root
  root=$(fixture "$1")
  ln -s "$script_dir/ci-tools.sh" "$root/.github/scripts/ci-tools.sh"
  quint_row "$root" quint "${5-0.35.0}" "$TOOL"
  printf '    pairing_read_from: 0.35.0\n    evaluator_version: 0.8.0\n    apalache_version: %s\n' "${4-0.62.4}" >> "$root/.github/ci-tools.yaml"
  quint_row "$root" quint-aarch64 "${2:-0.35.0}" "$MISE"
  printf '    pairing_read_from: 0.35.0\n    evaluator_version: 0.8.0\n    apalache_version: 0.62.4\n' >> "$root/.github/ci-tools.yaml"
  quint_row "$root" quint-evaluator "${3:-0.8.0}" "$JJ"
  quint_row "$root" quint-evaluator-aarch64 0.8.0 "$BUN"
  quint_row "$root" apalache 0.62.4 "$SOLO"
  printf '%s\n' "$root"
}

echo "case: rule 2 — the Quint bundle agrees with the release pairing"
root=$(quint_fixture pin-quint-agrees)
run_gate "$root"
check "passes with the matching Quint bundle" "$(is "$status" 0)"

echo "case: rule 2 — the Quint version disagrees with the release pairing"
root=$(quint_fixture pin-quint-alone 999.0.0 0.8.0 0.62.4 999.0.0)
run_gate "$root"
check "refuses the Quint version change with both architectures at the same release" "$(is "$status" 1)"
check "names the Quint row and the pairing field" \
  "$(contains "$out" "the quint row's version is '999\\.0\\.0', but its pairing_read_from pins 0\\.35\\.0")"

echo "case: rule 2 — a newline in the base Quint version"
root=$(quint_fixture pin-quint-newline 0.35.0 0.8.0 0.62.4 '"0.35.0\n0.36.0"')
run_gate "$root"
check "refuses the malformed Quint version" "$(is "$status" 1)"
check "prints the release version diagnostic" \
  "$(contains "$out" "the quint row's version must be a release version")"
check "reports the gate's refusal instead of a traceback" \
  "$(contains "$out" '^::error::[0-9][0-9]* problem(s) between \.github/ci-tools\.yaml and the tools CI installs$')"

echo "case: rule 2 — the Quint arm64 version disagrees with the base row"
root=$(quint_fixture pin-quint-version 999.0.0)
run_gate "$root"
check "refuses the Quint version change" "$(is "$status" 1)"
check "names the mismatched Quint versions" \
  "$(grep -Fq -- "the quint-aarch64 row's version is '999.0.0', but the quint row pins 0.35.0" <<<"$out" && echo true || echo false)"

echo "case: rule 2 — the evaluator version disagrees with Quint's release pairing"
root=$(quint_fixture pin-evaluator-version 0.35.0 999.0.0)
run_gate "$root"
check "refuses the evaluator version change" "$(is "$status" 1)"
check "names the evaluator row and pin field" \
  "$(grep -Fq -- "the quint-evaluator row's version is '999.0.0', but the quint row's evaluator_version pins 0.8.0" <<<"$out" && echo true || echo false)"

echo "case: rule 2 — a Quint row lacks a pairing field"
root=$(quint_fixture pin-apalache-missing 0.35.0 0.8.0 '""')
run_gate "$root"
check "refuses the empty pin" "$(is "$status" 1)"
check "names the Apalache pin field" \
  "$(contains "$out" "the quint row's apalache_version must be a release version")"

# installer_fixture <name> <uname -s result>: a minimal tree that must never try to fetch.
installer_fixture() {
  local root="$work/$1"
  mkdir -p "$root/bin" "$root/$model_tools" "$root/.github/scripts"
  ln -s "$script_dir/../../$model_tools/install.sh" "$root/$model_tools/install.sh"
  printf '%s\n' 'echo "sourced ci-tools.sh too early" >&2' 'return 99' > "$root/.github/scripts/ci-tools.sh"
  printf '%s\n' '#!/bin/sh' "[ \"\$#\" = 1 ] && [ \"\$1\" = -s ] || exit 99" \
    "printf '%s\\n' '$2'" > "$root/bin/uname"
  chmod +x "$root/bin/uname"
  printf '%s\n' "$root"
}

echo "case: the model tools installer refuses when curl and sha256sum are missing"
root=$(installer_fixture missing-prerequisites Linux)
for command_name in python3 tar; do
  ln -s "$(command -v "$command_name")" "$root/bin/$command_name"
done
status=0
out=$(PATH="$root/bin" "$BASH" "$root/$model_tools/install.sh" "$root/not-installed" 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "prints only the missing curl and sha256sum diagnostic" \
  "$(is "$out" 'install-model-tools: missing prerequisites: curl sha256sum')"
check "does not create an installation directory" "$(is "$([[ -e $root/not-installed ]] && echo yes || echo no)" no)"

echo "case: the model tools installer refuses a non-Linux host"
root=$(installer_fixture non-linux Darwin)
status=0
out=$(PATH="$root/bin" "$BASH" "$root/$model_tools/install.sh" "$root/not-installed" 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "prints only the Linux requirement" "$(is "$out" 'install-model-tools: Linux is required')"
check "does not create an installation directory" "$(is "$([[ -e $root/not-installed ]] && echo yes || echo no)" no)"

# Use the real pairing helper, but fail without reaching the network if the
# installer attempts a fetch.
quint_installer_fixture() {
  local root
  root=$(quint_fixture "$@")
  mkdir -p "$root/bin" "$root/$model_tools"
  ln -s "$script_dir/../../$model_tools/install.sh" "$root/$model_tools/install.sh"
  printf '%s\n' '#!/bin/sh' 'echo "unexpected curl" >&2' 'exit 99' > "$root/bin/curl"
  chmod +x "$root/bin/curl"
  printf '%s\n' "$root"
}

run_installer() {
  status=0
  out=$(PATH="$1/bin:$PATH" "$BASH" "$1/$model_tools/install.sh" "$1/tools" 2>"$1/stderr") || status=$?
  err=$(<"$1/stderr")
}

echo "case: the model tools installer refuses a mismatched Quint release pairing"
root=$(quint_installer_fixture installer-pairing-mismatch 0.35.0 999.0.0)
run_installer "$root"
check "exits 1" "$(is "$status" 1)"
check "keeps stdout empty on refusal" "$(is "$out" '')"
check "names the evaluator mismatch on stderr" \
  "$(contains "$err" "the quint-evaluator row's version is '999\\.0\\.0', but the quint row's evaluator_version pins 0\\.8\\.0")"
check "refuses before creating a tools directory" "$(is "$([[ -e $root/tools ]] && echo yes || echo no)" no)"

echo "case: the model tools installer prints a failed pairing check's stderr"
root=$(quint_installer_fixture installer-pairing-read-error)
rm -- "$root/.github/ci-tools.yaml"
run_installer "$root"
check "exits 1" "$(is "$status" 1)"
check "names the failed pairing check" "$(contains "$err" 'cannot check the Quint release pairing')"
check "prints the helper's diagnostic on stderr" "$(contains "$err" 'No such file or directory')"

echo "case: the model tools installer ignores stderr from a successful pairing check"
root=$(quint_installer_fixture installer-pairing-warning)
{
  printf '%s\n' '#!/usr/bin/env bash' "python=$(printf '%q' "$(command -v python3)")" \
    "warned=$(printf '%q' "$root/warned")"
  cat <<'BASH'
if [[ $# == 3 && $1 == -B && $2 == - && $3 == "$CI_TOOLS_MANIFEST" ]]; then
  echo 'pairing warning' >&2
  : > "$warned"
fi
exec "$python" "$@"
BASH
} > "$root/bin/python3"
chmod +x "$root/bin/python3"
quint_install="$root/tools/quint-0.35.0"
evaluator_install="$root/tools/quint-home/rust-evaluator-v0.8.0"
mkdir -p "$quint_install" "$evaluator_install"
touch "$quint_install/quint" "$evaluator_install/quint_evaluator"
chmod +x "$quint_install/quint" "$evaluator_install/quint_evaluator"
printf '%s\n' "$TOOL" > "$quint_install/.ci-tools-quint"
printf '%s\n' "$MISE" > "$quint_install/.ci-tools-quint-aarch64"
printf '%s\n' "$JJ" > "$evaluator_install/.ci-tools-quint-evaluator"
printf '%s\n' "$BUN" > "$evaluator_install/.ci-tools-quint-evaluator-aarch64"
run_installer "$root"
check "exits 0" "$(is "$status" 0)"
check "prints pinned Quint settings on stdout" "$(contains "$out" '^QUINT_VERSION=0\.35\.0$')"
check "the pairing helper emitted the warning" "$(is "$([[ -f $root/warned ]] && echo yes || echo no)" yes)"
check "does not print the pairing warning on stderr" "$(is "$([[ $err == *'pairing warning'* ]] && echo yes || echo no)" no)"

echo "case: rule 1 — a second_url that does not hold its row's version"
# The rule that holds a URL to the row's version reads every URL the row writes, so a second
# source at another version is refused where a primary at another version is.
root=$(fixture shape-second-url-version)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: adrift-second
    version: 4.4.4
    digest: $BUN
    digest_of: the release tarball, whole
    primary_source: pulumi-releases
    primary: https://get.pulumi.com/releases/sdk/adrift-v4.4.4.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: github-release
    max_time: 60
    second_url: https://github.com/example/adrift/releases/download/v4.4.3/adrift-4.4.3.tar.gz
    second_member: ""
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the URL and the version it does not hold" \
  "$(contains "$out" "the adrift-second row's second_url is https://github.com/example/adrift/releases/download/v4.4.3/adrift-4.4.3.tar.gz and this row's version is 4.4.4, which that URL does not hold")"
check "and says what such a row does" \
  "$(contains "$out" 'installs one version and pins another')"

echo "case: rule 1 — a second_member left at a version the row does not name"
# The raise this rule exists for: the row's version and both of its URLs move, the member of
# the wheel does not, and the install fetches the new wheel and looks inside it for the old
# path. Only ci.yaml's tool-fallback job runs that install.
root=$(fixture shape-second-member-version)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: adrift-wheel
    version: 4.4.4
    digest: $BUN
    digest_of: the binary inside the wheel
    primary_source: github-release
    primary: https://github.com/example/adrift/releases/download/4.4.4/adrift-x86_64.tar.gz
    primary_digest: $SOLO
    primary_digest_of: the release tarball, whole
    primary_member: adrift-x86_64/adrift
    second_source: pypi
    max_time: 60
    second_url: https://files.pythonhosted.org/packages/py3/a/adrift/adrift-4.4.4-py3-none-any.whl
    second_member: adrift-4.4.3.data/scripts/adrift
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the field, the version it holds and the row's own" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the adrift-wheel row's second_member is adrift-4.4.3.data/scripts/adrift, which holds the version 4.4.3, and this row's version is 4.4.4.")"
check "says what such a member is" \
  "$(contains "$out" "A member is the path inside what this row.s address served, so a member at another version is a path that archive does not hold")"
check "and says which of the two to move" \
  "$(contains "$out" 'move this member to 4.4.4, or the row to the version its member holds.$')"

echo "case: rule 1 — a primary_member left at a version the row does not name"
# The same hole on the primary side: the rule reads all four member fields, because a member
# of the primary's archive goes stale in the same raise the second source's does.
root=$(fixture shape-primary-member-version)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: adrift-tarball
    version: 4.4.4
    digest: $BUN
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: https://github.com/example/adrift/releases/download/v4.4.4/adrift-4.4.4.tar.gz
    primary_digest: $SOLO
    primary_digest_of: the release tarball, whole
    primary_member: adrift-4.4.3/adrift
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/adrift/releases/download/v4.4.4/adrift-4.4.4.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the field, the version it holds and the row's own" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the adrift-tarball row's primary_member is adrift-4.4.3/adrift, which holds the version 4.4.3, and this row's version is 4.4.4.")"

echo "case: rule 1 — a mirror_member and an npm_member left at such a version"
# The other two of the four fields, in the two shapes that write them: a copy's member and the
# npm package's. One tree holds both, so the rule is shown to read each field of a row and not
# the first member it finds.
root=$(fixture shape-other-member-versions)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: adrift-copy
    version: 4.4.4
    digest: $BUN
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/adrift/releases/download/v4.4.4/adrift-4.4.4.tar.gz
    mirror_member: ./adrift-4.4.3

  - name: adrift-packaged
    version: 4.4.4
    digest: $SOLO
    digest_of: the installed binary
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@example/adrift"
    npm_member: package/bin/adrift-4.4.3
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the mirror_member, the version it holds and the row's own" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the adrift-copy row's mirror_member is ./adrift-4.4.3, which holds the version 4.4.3, and this row's version is 4.4.4.")"
check "and the npm_member beside it" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the adrift-packaged row's npm_member is package/bin/adrift-4.4.3, which holds the version 4.4.3, and this row's version is 4.4.4.")"

echo "case: rule 1 — a member that holds no version at all"
# The three shapes the manifest writes today, in one row apiece: the jj row's ./jj, a bun row's
# package/bin/bun, and the uv row's uv-x86_64-unknown-linux-gnu/uv, whose digits are no dotted
# run. A rule that read a version into any of them would refuse a member that is right.
root=$(fixture shape-member-without-version)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: unversioned-copy
    version: 4.4.4
    digest: $BUN
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/adrift/releases/download/v4.4.4/adrift-4.4.4.tar.gz
    mirror_member: ./adrift

  - name: unversioned-packaged
    version: 4.4.4
    digest: $SOLO
    digest_of: the installed binary
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@example/adrift"
    npm_member: package/bin/adrift

  - name: unversioned-member
    version: 4.4.4
    digest: $TOOL
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: https://github.com/example/adrift/releases/download/v4.4.4/adrift-4.4.4.tar.gz
    primary_digest: $PLUGIN
    primary_digest_of: the release tarball, whole
    primary_member: adrift-x86_64-unknown-linux-gnu/adrift
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/adrift/releases/download/v4.4.4/adrift-4.4.4.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 1 — an empty member and a member holding the row's own version"
# The two shapes that are right and hold a token: nothing at all, which is what every row but
# four writes, and the row's own version, which is what a raise leaves behind it.
root=$(fixture shape-member-own-version)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: adrift-held
    version: 4.4.4
    digest: $BUN
    digest_of: the binary inside the wheel
    primary_source: github-release
    primary: https://github.com/example/adrift/releases/download/4.4.4/adrift-x86_64.tar.gz
    primary_digest: $SOLO
    primary_digest_of: the release tarball, whole
    primary_member: adrift-4.4.4/adrift
    second_source: pypi
    max_time: 60
    second_url: https://files.pythonhosted.org/packages/py3/a/adrift/adrift-4.4.4-py3-none-any.whl
    second_member: adrift-4.4.4.data/scripts/adrift

  - name: adrift-whole
    version: 4.4.4
    digest: $PLUGIN
    digest_of: the release tarball, whole
    primary_source: pulumi-releases
    primary: https://get.pulumi.com/releases/sdk/adrift-v4.4.4.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: github-release
    max_time: 60
    second_url: https://github.com/example/adrift/releases/download/v4.4.4/adrift-4.4.4.tar.gz
    second_member: ""
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 1 — a primary_member with no primary_digest"
root=$(fixture shape-member-without-digest)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: unheld
    version: 1.0.0
    digest: $BUN
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: https://github.com/example/unheld/releases/download/v1.0.0/unheld-1.0.0.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: unheld-1.0.0/unheld
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/unheld/releases/download/v1.0.0/unheld-1.0.0.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the member and the field the row does not carry" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the unheld row takes unheld-1.0.0/unheld out of the primary's archive and carries no primary_digest, so nothing holds the archive that member came out of.")"

echo "case: rule 1 — a primary_digest with no primary_digest_of"
root=$(fixture shape-digest-without-of)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: unsaid
    version: 1.0.0
    digest: $BUN
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: https://github.com/example/unsaid/releases/download/v1.0.0/unsaid-1.0.0.tar.gz
    primary_digest: $TOOL
    primary_digest_of: ""
    primary_member: unsaid-1.0.0/unsaid
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/unsaid/releases/download/v1.0.0/unsaid-1.0.0.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the row and says what the missing prose is for" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the unsaid row carries a primary_digest and no primary_digest_of, so nothing says which bytes that digest is of. A digest that does not say what it is of is how an archive comes to be checked against a binary and called equal.$")"

echo "case: rule 1 — a primary_digest that is not 64 lower-case hex"
root=$(fixture shape-primary-digest)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: shouty-primary
    version: 1.0.0
    digest: $BUN
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: https://github.com/example/shouty/releases/download/v1.0.0/shouty-1.0.0.tar.gz
    primary_digest: sha256:${TOOL^^}
    primary_digest_of: the release tarball, whole
    primary_member: shouty-1.0.0/shouty
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/shouty/releases/download/v1.0.0/shouty-1.0.0.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
schema_refuses "names the row's primary_digest and the bare 64-hex form it does not match" \
  "- at '/root/fields/tools/items/6/fields/primary_digest/text': 'sha256:${TOOL^^}' does not match pattern '^(?:[0-9a-f]{64})?\$'"

echo "case: rule 1 — a primary_source of ghcr-mirror"
root=$(fixture shape-primary-source-copy)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: copied
    version: 1.0.0
    digest: $BUN
    digest_of: the release tarball, whole
    primary_source: ghcr-mirror
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/copied/releases/download/v1.0.0/copied-1.0.0.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
schema_refuses "names the row's primary_source and the four words a primary is written in" \
  "- at '/root/fields/tools/items/6/fields/primary_source/value': value must be one of 'github-release', 'pypi', 'pulumi-releases', 'helm-releases'"

echo "case: rule 1 — a primary_source no source of the helper reads"
root=$(fixture shape-primary-source-unknown)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: elsewhere-primary
    version: 1.0.0
    digest: $BUN
    digest_of: the release tarball, whole
    primary_source: s3
    primary: https://github.com/example/elsewhere/releases/download/v1.0.0/elsewhere-1.0.0.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/elsewhere/releases/download/v1.0.0/elsewhere-1.0.0.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
schema_refuses "names the row's primary_source and the four words a primary is written in" \
  "- at '/root/fields/tools/items/6/fields/primary_source/value': value must be one of 'github-release', 'pypi', 'pulumi-releases', 'helm-releases'"

echo "case: rule 3 — an action that fetches a covered release asset no row names"
root=$(fixture reach-unnamed-asset)
cat > "$root/.github/actions/install-tool/action.yml" <<YAML
name: Install tool
description: Fetches the asset itself, at a version no row of the manifest holds.
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        curl -fsSL -o "\$RUNNER_TEMP/tool.tar.gz" \\
          https://github.com/example/tool/releases/download/v2.0.0/tool_2.0.0_linux_amd64.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the line and the URL" \
  "$(contains "$out" '^.github/actions/install-tool/action.yml:9: this file fetches a release asset of example/tool at https://github.com/example/tool/releases/download/v2.0.0/tool_2.0.0_linux_amd64.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "and says a fetch nothing names has no second source" \
  "$(contains "$out" 'a fetch nothing names has none')"

echo "case: rule 3 — a workflow that builds a covered release URL"
root=$(fixture reach-built-url)
cat > "$root/.github/workflows/tools.yaml" <<'YAML'
name: Tools
on: [push]
jobs:
  tools:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O "https://github.com/example/mise/releases/download/${MISE_VERSION}/mise.tar.gz"
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the built URL" \
  "$(contains "$out" "this file builds the address of a release asset of example/mise (https://github.com/example/mise/releases/download/\${MISE_VERSION}/mise.tar.gz)")"
check "and says a built URL cannot be compared with a row" \
  "$(contains "$out" 'a built URL cannot be compared with a row')"

echo "case: rule 3 — a script that fetches a release asset no row names"
# The rule reads every file under .github/, and not the two directories its npm half reads: a
# script installs a tool as readily as a workflow step does.
root=$(fixture reach-script-asset)
cat > "$root/.github/scripts/install-thing.sh" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
curl -fsSL -O https://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
SCRIPT
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the script, the line and the URL" \
  "$(contains "$out" '^.github/scripts/install-thing.sh:3: this file fetches a release asset of other/thing at https://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — a URL built with a bare \$version"
root=$(fixture reach-bare-variable)
cat > "$root/.github/workflows/uv.yaml" <<'YAML'
name: uv
on: [push]
jobs:
  uv:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O https://github.com/example/uv/releases/download/$version/uv.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the line and the address the job builds" \
  "$(contains "$out" "^.github/workflows/uv.yaml:8: this file builds the address of a release asset of example/uv (https://github.com/example/uv/releases/download/\$version/uv.tar.gz)")"

echo "case: rule 3 — release-asset addresses the gate's one spelling misses"
# GitHub serves one release asset at more than one address, and this rule compares text against
# one of them. All three below were measured against github.com on 2026-11-09:
# /releases/latest/download/<asset> answered 302 to the tagged asset, and the http:// and the
# www.github.com spellings each answered 301 to it. None of the three is an address a job
# assembles from pieces, and none is in a file whose name holds .test., so none is one of the two
# bounds this gate's header names: each is a release asset a new install fetches with no row, no
# entry and nothing saying so, which is the class rule 3 closes.
root=$(fixture reach-asset-spellings)
cat > "$root/.github/workflows/spellings.yaml" <<'YAML'
name: Spellings
on: [push]
jobs:
  spellings:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com/other/thing/releases/latest/download/thing.tar.gz
          curl -fsSL -O http://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://www.github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the latest-release permalink" \
  "$(contains "$out" '^.github/workflows/spellings.yaml:9: this file fetches a release asset of other/thing at https://github.com/other/thing/releases/latest/download/thing.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the http:// spelling of a tagged asset" \
  "$(contains "$out" '^.github/workflows/spellings.yaml:10: this file fetches a release asset of other/thing at http://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the www.github.com spelling of a tagged asset" \
  "$(contains "$out" '^.github/workflows/spellings.yaml:11: this file fetches a release asset of other/thing at https://www.github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — the host is case-insensitive and the path is not"
# A URL's host is not case-sensitive and github.com's release path is, measured against
# github.com on 2026-11-09: https://GitHub.com/<o>/<r>/releases/download/<tag>/<asset> answered
# 302 with the asset, and so did https://GITHUB.COM/<o>/<r>/releases/latest/download/<asset>,
# while /RELEASES/download/ and /releases/DOWNLOAD/ each answered 404. So the two spellings that
# serve the asset are refused and the one that serves nothing is not: a rule that reads the whole
# address without regard to case would refuse an address github.com does not answer, which is a
# false refusal of its own. The count assertion is what holds those two apart.
root=$(fixture reach-host-case)
cat > "$root/.github/workflows/host-case.yaml" <<'YAML'
name: Host case
on: [push]
jobs:
  host-case:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://GitHub.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://GITHUB.COM/other/thing/releases/latest/download/thing.tar.gz
          curl -fsSL -O https://github.com/other/thing/RELEASES/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the mixed-case host" \
  "$(contains "$out" '^.github/workflows/host-case.yaml:9: this file fetches a release asset of other/thing at https://GitHub.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the upper-case host on the latest permalink" \
  "$(contains "$out" '^.github/workflows/host-case.yaml:10: this file fetches a release asset of other/thing at https://GITHUB.COM/other/thing/releases/latest/download/thing.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "and refuses those two alone, leaving the upper-case path github.com answers 404 for" \
  "$(contains "$out" '^::error::2 problem(s) between .github/ci-tools.yaml and the tools CI installs$')"

echo "case: rule 3 — the host written with a trailing dot and with an explicit port"
# Two more spellings of the same host, measured against github.com on 2026-11-09:
# https://github.com./<o>/<r>/releases/download/… answered 301 to the canonical form,
# https://github.com:443/… answered 302 with the asset, and http://github.com:80/… answered 301.
# A host is the same host written these ways, so the rule reads all three.
root=$(fixture reach-host-dot-port)
cat > "$root/.github/workflows/host-forms.yaml" <<'YAML'
name: Host forms
on: [push]
jobs:
  host-forms:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com./other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://github.com:443/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O http://github.com:80/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the trailing-dot host" \
  "$(contains "$out" '^.github/workflows/host-forms.yaml:9: this file fetches a release asset of other/thing at https://github.com./other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the host with an explicit 443" \
  "$(contains "$out" '^.github/workflows/host-forms.yaml:10: this file fetches a release asset of other/thing at https://github.com:443/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "and names the http host with an explicit 80" \
  "$(contains "$out" '^.github/workflows/host-forms.yaml:11: this file fetches a release asset of other/thing at http://github.com:80/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — a bare host, an upper-case scheme, userinfo, and an Actions expression"
# Four spellings of one install that a pattern reading `https://github.com/` and nothing else
# misses. A scheme is case-insensitive, so HTTPS:// is the same address; curl and wget are
# handed a bare github.com/… and supply the scheme themselves; userinfo before the host is a
# credential github.com ignores; and an Actions expression holds spaces, so no element class
# matches it, and a job writes one where <owner>/<repo> stands.
# The fourth is refused as an address the job builds rather than as an unnamed one: its text
# holds a `$`, and what the expression stands for cannot be read here.
# The fifth is the API endpoint written with no scheme, because the start of a match and the
# repository are one piece of pattern both addresses are built from, and a spelling read at
# github.com and missed at api.github.com would be the same hole in the other half.
root=$(fixture reach-scheme-and-userinfo)
cat > "$root/.github/workflows/spellings-more.yaml" <<'YAML'
name: More spellings
on: [push]
jobs:
  more:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O HTTPS://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://user@github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O "https://github.com/${{ inputs.repo }}/releases/download/v3.0.0/thing-3.0.0.tar.gz"
          curl -fsSL -O api.github.com/repos/other/thing/releases/assets/183937293
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the address written with no scheme at all" \
  "$(contains "$out" '^.github/workflows/spellings-more.yaml:9: this file fetches a release asset of other/thing at github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the upper-case scheme" \
  "$(contains "$out" '^.github/workflows/spellings-more.yaml:10: this file fetches a release asset of other/thing at HTTPS://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the address that carries userinfo" \
  "$(contains "$out" '^.github/workflows/spellings-more.yaml:11: this file fetches a release asset of other/thing at https://user@github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the expression standing where the repository stands, as an address the job builds" \
  "$(contains "$out" "^.github/workflows/spellings-more.yaml:12: this file builds the address of a release asset of \${{ inputs.repo }} (https://github.com/\${{ inputs.repo }}/releases/download/v3.0.0/thing-3.0.0.tar.gz)")"
check "names the API endpoint written with no scheme" \
  "$(contains "$out" '^.github/workflows/spellings-more.yaml:13: this file fetches a release asset of other/thing at api.github.com/repos/other/thing/releases/assets/183937293, and no row of .github/ci-tools.yaml names that URL')"
check "and refuses those five and nothing else" \
  "$(contains "$out" '^::error::5 problem(s) between .github/ci-tools.yaml and the tools CI installs$')"

echo "case: rule 3 — a host that only ENDS in github.com, and github.com under another host"
# What an optional scheme costs, and the guard that pays for it. notgithub.com is a third party
# whose text ends in github.com; evil.example laying GitHub's path under its own host is
# another, and those bytes come from evil.example, while the class this rule closes is the
# release assets github.com serves. Neither is read, so neither is refused, and the day the
# guard goes this case turns red rather than a release of notgithub.com being refused as
# GitHub's.
root=$(fixture reach-host-suffix)
cat > "$root/.github/workflows/host-suffix.yaml" <<'YAML'
name: Host suffix
on: [push]
jobs:
  suffix:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://notgithub.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://evil.example/github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 3 — the API's release-asset endpoint"
# api.github.com serves the same bytes at /repos/<o>/<r>/releases/assets/<id>, measured on
# 2026-11-09: that address answered 302 to the asset under `Accept: application/octet-stream`.
# Its owner sits one path element later than github.com's, so it is read by a pattern of its own.
root=$(fixture reach-api-asset)
cat > "$root/.github/workflows/api-asset.yaml" <<'YAML'
name: API asset
on: [push]
jobs:
  api-asset:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -H "Accept: application/octet-stream" \
            -O https://api.github.com/repos/other/thing/releases/assets/183937293
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the repository the API endpoint's path carries" \
  "$(contains "$out" '^.github/workflows/api-asset.yaml:10: this file fetches a release asset of other/thing at https://api.github.com/repos/other/thing/releases/assets/183937293, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — the path spellings the rule leaves open"
# The host is read without regard to case; the path is compared as text, and four spellings of
# it are invisible to the patterns' own shape: an extra slash before the owner, after the owner
# or after `releases`, and a `/.` segment. Each was measured answering 302 with the asset at
# github.com, each reading taken between two readings of the canonical address that answered 302
# themselves. Closing them means normalising a path, which takes in percent-encoding and dot
# segments too. An extra slash after `download` is NOT one of them, whatever a server answers:
# the trailing wildcard swallows it, so the rule reads that URL, and the case below this one
# drives it.
# This gate's header names these as open, and a named gap is a claim: this
# case is what holds that claim true, and it turns red the day the rule closes them.
root=$(fixture reach-open-path-spellings)
cat > "$root/.github/workflows/open-paths.yaml" <<'YAML'
name: Open paths
on: [push]
jobs:
  open-paths:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com//other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://github.com/other//thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://github.com/other/thing/releases//download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://github.com/./other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "exits 0, which is the gap this gate's header names" "$(is "$status" 0)"

echo 'case: rule 3 — an extra slash after download, which the rule does read'
# The case above lists the path spellings the rule misses. This one is the neighbour that looks
# like them and is not: the patterns end in a wildcard, which swallows a slash after `download`,
# so that URL IS read and refused. It sits here because the four above are a named gap and a
# named gap is a claim — one spelling more in that list than the code supports is the same
# defect as one spelling fewer, and only a case tells the two apart.
root=$(fixture reach-slash-after-download)
cat > "$root/.github/workflows/after-download.yaml" <<'YAML'
name: After download
on: [push]
jobs:
  after-download:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O https://github.com/other/thing/releases/download//v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the URL with the doubled slash" \
  "$(contains "$out" '^.github/workflows/after-download.yaml:8: this file fetches a release asset of other/thing at https://github.com/other/thing/releases/download//v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — a workflow that fetches Bun's own release asset"
# No bun row carries a primary, because oven-sh/setup-bun fetches that asset. So this URL is a
# release asset no row and no entry names, and the gate refuses it as it refuses any other,
# whatever repository it names.
root=$(fixture reach-bun-asset)
cat > "$root/.github/workflows/bun.yaml" <<'YAML'
name: Bun
on: [push]
jobs:
  bun:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O https://github.com/oven-sh/bun/releases/download/bun-v9.9.9/bun-linux-x64.zip
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the asset" \
  "$(contains "$out" 'this file fetches a release asset of oven-sh/bun at https://github.com/oven-sh/bun/releases/download/bun-v9.9.9/bun-linux-x64.zip')"

echo "case: rule 3 — a workflow that fetches an npm tarball no row derives"
root=$(fixture reach-npm-tarball)
cat > "$root/.github/workflows/bun.yaml" <<'YAML'
name: Bun
on: [push]
jobs:
  bun:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.8.tgz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the package and the URL" \
  "$(contains "$out" 'this file fetches an npm package under @oven at https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.8.tgz')"

echo "case: rule 3 — an npm tarball whose address the job builds"
root=$(fixture reach-npm-built)
cat > "$root/.github/workflows/bun-built.yaml" <<'YAML'
name: Bun built
on: [push]
jobs:
  bun:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O "https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-${VERSION}.tgz"
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the address the job builds" \
  "$(contains "$out" "^.github/workflows/bun-built.yaml:8: this file builds the address of an npm package under @oven (https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-\${VERSION}.tgz)")"
check "sends the reader to the row, and says no entry can decline this address" \
  "$(contains "$out" 'Read the address from the row with .github/scripts/ci-tools.sh instead. No no_second_source entry can decline this address: an entry takes a GitHub release-asset URL and nothing else.$')"
check "and does not advise writing an entry, which the entry shape rule would refuse" \
  "$(is "$(contains "$out" "no_second_source entry's url")" false)"

echo "case: rule 3 — a URL that differs from a row's primary in its letter case alone"
# The covered-repository rule compares <owner>/<repo> without regard to case, because
# github.com reads an owner and a repository that way. A URL against a row's primary stays
# exact text all the same: the manifest names one address, and the rest of a release-asset path
# is case-sensitive at github.com, where /RELEASES/download/ answered 404 on 2026-11-09. So the
# tool row's primary with one letter in another case is a fetch no row names.
root=$(fixture reach-primary-case)
cat > "$root/.github/workflows/tool-case.yaml" <<'YAML'
name: Tool case
on: [push]
jobs:
  tool:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O https://github.com/example/Tool/releases/download/v1.0.0/tool_1.0.0_linux_amd64.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names it as a fetch no row names, though a row's primary differs from it in case alone" \
  "$(contains "$out" '^.github/workflows/tool-case.yaml:8: this file fetches a release asset of example/Tool at https://github.com/example/Tool/releases/download/v1.0.0/tool_1.0.0_linux_amd64.tar.gz, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — the URLs the rows name, beside two of a repository no row covers"
root=$(fixture reach-named-urls)
cat > "$root/.github/workflows/tools.yaml" <<YAML
name: Tools
on: [push]
jobs:
  tools:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O $TOOL_URL
          curl -fsSL -O $JJ_URL
          curl -fsSL -O $BUN_URL
          curl -fsSL -O https://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O "https://github.com/other/built/releases/download/\${VERSION}/built.tar.gz"
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the asset of the repository no row covers" \
  "$(contains "$out" '^.github/workflows/tools.yaml:12: this file fetches a release asset of other/thing at https://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the address the job builds" \
  "$(contains "$out" "^.github/workflows/tools.yaml:13: this file builds the address of a release asset of other/built (https://github.com/other/built/releases/download/\${VERSION}/built.tar.gz)")"
check "and refuses those two alone, so the three the rows name still pass" \
  "$(contains "$out" '^::error::2 problem(s) between .github/ci-tools.yaml and the tools CI installs$')"

echo "case: rule 3 — a release asset of this repository's own"
# These bytes this repository publishes, and no job of it installs them, so the address is read
# and passed over. The name it is compared against is what repo-paths.sh answers, and that
# comparison is casefolded like every other comparison of a repository here: the second URL is
# this repository's own name in another case, which github.com reads as the same repository
# publishing the same bytes.
root=$(fixture reach-own-asset)
cat > "$root/.github/workflows/publish.yaml" <<'YAML'
name: Publish
on: [push]
jobs:
  publish:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v1.2.3/envoy-infra-linux-amd64.tar.gz
          curl -fsSL -O https://github.com/CyberMonkLabs/Legion/releases/download/envoy-infra-v1.2.3/envoy-infra-linux-amd64.tar.gz
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 3 — a URL in a file whose name holds .test."
# A test's URLs are fixtures it feeds to a gate, and the gate reading them is the code under
# test. The file you are reading is one of those, and every URL above is one of these.
root=$(fixture reach-test-file)
cat > "$root/.github/scripts/install-thing.test.sh" <<'SCRIPT'
#!/usr/bin/env bash
# A fixture address a test feeds to a gate. Nothing fetches it.
url=https://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
SCRIPT
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 3 — an npm tarball outside the two directories the npm half reads"
# The npm half is the one half that reads .github/actions and .github/workflows alone, because
# this repository writes the npm registry's address outside those two for reasons that fetch
# nothing. The release-asset half and the download-host half read every file under .github/.
root=$(fixture reach-npm-outside)
cat > "$root/.github/scripts/detect-bun.sh" <<'SCRIPT'
#!/usr/bin/env bash
# The address a lockfile line carries, written here so a check can find it. Nothing fetches it.
pattern=https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.8.tgz
SCRIPT
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 3 — a get.pulumi.com fetch under .github/actions that no row names"
root=$(fixture reach-download-host)
cat > "$root/.github/actions/install-tool/action.yml" <<YAML
name: Install tool
description: Fetches the plugin from the row's address, and a CLI from an address no row names.
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        curl -fsSL -O $PLUGIN_VENDOR
        curl -fsSL -O https://get.pulumi.com/releases/sdk/pulumi-v9.9.9-linux-x64.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the line and the host" \
  "$(contains "$out" "^.github/actions/install-tool/action.yml:9: this file fetches a download from get.pulumi.com at https://get.pulumi.com/releases/sdk/pulumi-v9.9.9-linux-x64.tar.gz, and no row of .github/ci-tools.yaml names that URL.")"
check "names the row whose address put that host in the set" \
  "$(contains "$out" "That host is named by the pulumi-docker row's second_url, and a tool CI installs from a service a row names is fetched at the row.s own address, so a fetch nothing names has no second source.")"
check "and sends the reader to the row or to a new one" \
  "$(contains "$out" 'Read the address from the row with .github/scripts/ci-tools.sh, or add a row naming this address and its second source.$')"
check "and refuses that one alone, so the row's own address passes" \
  "$(contains "$out" '^::error::1 problem(s) between .github/ci-tools.yaml and the tools CI installs$')"

echo "case: rule 3 — a get.pulumi.com fetch in a script under .github/scripts/"
# The reach this half claims is the release-asset half's and not the npm half's, and this is
# the case that says so: a vendor fetch written in a shell script is the install it exists to
# close. The Pulumi CLI's was one `curl` in an action, and the same `curl` one directory over
# would be the same hole.
root=$(fixture reach-download-host-script)
cat > "$root/.github/scripts/fetch-cli.sh" <<'SCRIPT'
#!/usr/bin/env bash
curl -fsSLO https://get.pulumi.com/releases/sdk/pulumi-v3.270.0-linux-x64.tar.gz
SCRIPT
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the line and the host" \
  "$(contains "$out" "^.github/scripts/fetch-cli.sh:2: this file fetches a download from get.pulumi.com at https://get.pulumi.com/releases/sdk/pulumi-v3.270.0-linux-x64.tar.gz, and no row of .github/ci-tools.yaml names that URL.")"
check "and sends the reader to the row or to a new one" \
  "$(contains "$out" 'Read the address from the row with .github/scripts/ci-tools.sh, or add a row naming this address and its second source.$')"

echo "case: rule 3 — the two edges of the download-host half"
root=$(fixture reach-download-host-edges)
cat > "$root/.github/scripts/stage-plugin.test.sh" <<'SCRIPT'
#!/usr/bin/env bash
# A fixture address a test feeds to a gate. Nothing fetches it.
vendor=https://get.pulumi.com/releases/sdk/pulumi-v9.9.9-linux-x64.tar.gz
SCRIPT
cat > "$root/.github/workflows/other-host.yaml" <<'YAML'
name: Other host
on: [push]
jobs:
  other:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O https://downloads.example.com/releases/sdk/thing-1.0.0.tar.gz
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a no_second_source entry allows the one URL it names"
root=$(fixture decline-allows)
cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O $SOLO_URL
          echo "$SOLO  solo-2.2.2.tar.gz" | sha256sum -c -
YAML
run_gate "$root"
check "fails while no entry names the URL" "$(is "$status" 1)"
check "and names it as a fetch nothing names" \
  "$(contains "$out" "this file fetches a release asset of example/solo at $SOLO_URL")"
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/workflows/solo.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "exits 0 once the entry names it" "$(is "$status" 0)"
check "and counts the entry in the summary" \
  "$(contains "$out" ', and 1 no_second_source entry;')"

echo "case: a no_second_source entry that carries no why"
# The shape is read before the rules that judge an entry, so an entry the gate cannot read is
# refused once rather than rule by rule. Its URL is in no file here: an entry this short allows
# nothing.
root=$(fixture decline-no-why)
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/workflows/ci.yaml
YAML
run_gate "$root"
schema_refuses "names the entry's node and the field it carries no value for" \
  "- at '/root/fields/no_second_source/items/0/fields': missing property 'why'"

echo "case: a no_second_source entry whose why is a placeholder"
# Whether the reason is true is the reviewer's judgement. Whether anything was written at all is
# this gate's, and TODO is the word a reviewer would have had to catch.
root=$(fixture decline-placeholder-why)
cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O $SOLO_URL
          echo "$SOLO  solo-2.2.2.tar.gz" | sha256sum -c -
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/workflows/solo.yaml
    why: TODO
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "quotes the placeholder and says how much the gate wants" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: this entry's why is TODO, which says nothing a reader could act on. Write at least 40 characters naming which second source was looked for, why there is none today, and what building one would take.")"

echo "case: a no_second_source entry whose why is a placeholder padded past the length bound"
# Every placeholder the gate knows is shorter than the 40 characters it wants, so the case above
# would be refused on length alone and the list of placeholders would never be read. This one is
# 41 characters of `unknown` and padding: only the list refuses it.
root=$(fixture decline-padded-placeholder-why)
cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O $SOLO_URL
          echo "$SOLO  solo-2.2.2.tar.gz" | sha256sum -c -
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/workflows/solo.yaml
    why: unknown . . . . . . . . . . . . . . . . .
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "refuses the padded placeholder, which is long enough for the length bound" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: this entry's why is unknown . . . . . . . . . . . . . . . . ., which says nothing a reader could act on. Write at least 40 characters naming which second source was looked for, why there is none today, and what building one would take.")"

echo "case: a no_second_source entry whose URL no file under .github writes"
# The install this entry declined a second source for was deleted and the entry stayed. Refusing
# it is how the list prunes itself.
root=$(fixture decline-no-writer)
cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: echo "$SOLO  solo-2.2.2.tar.gz" | sha256sum -c -
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/workflows/solo.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the URL nothing writes and what to do with the entry" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: no file under .github writes $SOLO_URL, so this entry declines a second source for an install that is no longer here. Delete the entry, or correct its url to the text the file that fetches those bytes writes.$")"

echo "case: a no_second_source entry whose digest the file it names does not hold"
root=$(fixture decline-digest-unpinned)
cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O $SOLO_URL
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/workflows/solo.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the digest and the file it does not occur in" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: this entry's digest $SOLO does not occur in .github/workflows/solo.yaml, the file it names as the pin, so nothing checks the bytes this entry declines a second source for. One source never means no checksum.$")"

decline_by_arg() {
  local root=$1 pinned_as=$2 pinned_as_line=""
  shift 2
  [ "$pinned_as" = - ] || pinned_as_line="    pinned_as: $pinned_as"
  cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O $SOLO_URL
YAML
  printf '%s\n' "$@" >> "$root/packages/daemon/docker/worker.Dockerfile"
  cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: packages/daemon/docker/worker.Dockerfile
$pinned_as_line
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
}

echo "case: a no_second_source entry pinned as an ARG whose value is its digest"
root=$(fixture decline-pinned-as)
decline_by_arg "$root" "ARG SOLO_SHA256" "ARG SOLO_SHA256=$SOLO"
run_gate "$root"
check "passes" "$(is "$status" 0)"

echo "case: a no_second_source entry pinned as an ARG that moved, its old digest left in a comment"
# The digest still occurs in the file, which is all the occurrence rule reads; pinned_as is what
# reads the ARG's own value.
root=$(fixture decline-pinned-as-moved)
decline_by_arg "$root" "ARG SOLO_SHA256" "# was $SOLO" "ARG SOLO_SHA256=$TOOL"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the digest, the file and the ARG's value" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: this entry's digest is $SOLO and packages/daemon/docker/worker.Dockerfile pins ARG SOLO_SHA256=$TOOL. ")"

echo "case: a no_second_source entry whose pinned_as is not an ARG"
root=$(fixture decline-pinned-as-shape)
decline_by_arg "$root" "SOLO_SHA256" "ARG SOLO_SHA256=$SOLO"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the form pinned_as takes" \
  "$(contains "$out" "this entry's pinned_as is SOLO_SHA256, and the one form it takes is \`ARG <NAME>\`")"

echo "case: a no_second_source entry a Dockerfile ARG pins, its pinned_as line deleted"
# Without pinned_as the occurrence rule alone reads the entry, and the ARG's value is what a
# Dockerfile checks the bytes against, so the line is required wherever the pin is a Dockerfile.
root=$(fixture decline-pinned-as-missing)
decline_by_arg "$root" - "ARG SOLO_SHA256=$SOLO"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the entry, the Dockerfile and the ARG line that holds the digest" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: this entry names packages/daemon/docker/worker.Dockerfile, a Dockerfile, as the file that pins these bytes, and carries no \`pinned_as: ARG <NAME>\`. .*packages/daemon/docker/worker.Dockerfile:[0-9]* holds it as ARG SOLO_SHA256: add \`pinned_as: ARG SOLO_SHA256\` to this entry.")"

echo "case: a no_second_source entry whose pinned_as line is deleted and whose ARG moved, its old digest left in a comment"
# The reviewer's plant: without the requirement above, the comment meets the occurrence rule and
# the gate passes a digest no ARG holds.
root=$(fixture decline-pinned-as-missing-moved)
decline_by_arg "$root" - "# was $SOLO" "ARG SOLO_SHA256=$TOOL"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the entry and says no ARG line holds the digest" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: this entry names packages/daemon/docker/worker.Dockerfile, a Dockerfile, as the file that pins these bytes, and carries no \`pinned_as: ARG <NAME>\`. .*No ARG line of packages/daemon/docker/worker.Dockerfile holds $SOLO")"

echo "case: a no_second_source entry pinned in the manifest itself"
# The trap the rule above exists for: the entry's own `digest:` line is in the manifest, so the
# digest rule would find the digest there and a fetch with no checksum anywhere would pass. The
# workflow here checks nothing, which is the state that would ship.
root=$(fixture decline-pinned-in-manifest)
cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O $SOLO_URL
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/ci-tools.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the manifest and says a file that fetches nothing pins nothing" \
  "$(contains "$out" '^.github/ci-tools.yaml:[0-9]*: this entry names .github/ci-tools.yaml as the file that pins these bytes, and that file fetches nothing and checks nothing, so it cannot be what pins them. Name the file whose install of these bytes checks the digest — the workflow, action or Dockerfile a job runs.$')"

echo "case: a no_second_source entry pinned in a file whose name holds .test."
# The same trap by the other door: a fixture's digests are the ones a test feeds to a gate, and
# this one holds the entry's digest, so the digest rule would be satisfied by a file no job
# runs. Rule 3 does not read a .test. file either, so nothing there fetches these bytes.
root=$(fixture decline-pinned-in-test-file)
cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: curl -fsSL -O $SOLO_URL
YAML
cat > "$root/.github/scripts/pin.test.sh" <<SCRIPT
#!/usr/bin/env bash
# A fixture digest a test feeds to a gate. No job installs these bytes.
digest=$SOLO
SCRIPT
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/scripts/pin.test.sh
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the fixture and says it pins nothing, though it holds the digest" \
  "$(contains "$out" '^.github/ci-tools.yaml:[0-9]*: this entry names .github/scripts/pin.test.sh as the file that pins these bytes, and that file fetches nothing and checks nothing, so it cannot be what pins them.')"

echo "case: a no_second_source entry whose repository a row already covers"
root=$(fixture decline-covered-repository)
cat > "$root/.github/workflows/tool.yaml" <<YAML
name: Tool
on: [push]
jobs:
  tool:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com/example/tool/releases/download/v2.0.0/tool_2.0.0_linux_amd64.tar.gz
          echo "$SOLO  tool_2.0.0_linux_amd64.tar.gz" | sha256sum -c -
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: https://github.com/example/tool/releases/download/v2.0.0/tool_2.0.0_linux_amd64.tar.gz
    digest: $SOLO
    pinned_in: .github/workflows/tool.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the row that covers the repository and where to fetch the bytes" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the tool row's primary already covers example/tool, so this tool has a second source and its call site reads it with .github/scripts/ci-tools.sh. An entry declines a URL nothing else serves; delete this one and fetch the bytes from the row.$")"

echo "case: a no_second_source entry declining a Bun release asset"
# No bun row writes a URL — oven-sh/setup-bun fetches that asset — so no row of them
# contributes oven-sh/bun to the repositories the rows cover, and this entry would pass on that
# alone. Those rows cover the tool all the same, with npm as their second source, which is why
# the gate names that repository itself.
root=$(fixture decline-bun-repository)
cat > "$root/.github/workflows/bun.yaml" <<YAML
name: Bun
on: [push]
jobs:
  bun:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com/oven-sh/bun/releases/download/bun-v9.9.9/bun-linux-x64.zip
          echo "$SOLO  bun-linux-x64.zip" | sha256sum -c -
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: https://github.com/oven-sh/bun/releases/download/bun-v9.9.9/bun-linux-x64.zip
    digest: $SOLO
    pinned_in: .github/workflows/bun.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the bun row that covers oven-sh/bun" \
  "$(contains "$out" '^.github/ci-tools.yaml:[0-9]*: the bun-linux-x64 row already covers oven-sh/bun, so this tool has a second source and its call site reads it with .github/scripts/ci-tools.sh.')"
check "and refuses that alone, so the entry is right in every other way" \
  "$(contains "$out" '^::error::1 problem(s) between .github/ci-tools.yaml and the tools CI installs$')"

echo "case: a no_second_source entry whose repository a row covers in another letter case"
# github.com reads an owner and a repository without regard to case, measured on 2026-11-09:
# the owner in another case, the repository in another case and both at once each answered 302
# with the asset, between two readings of the canonical address that answered 302. So
# Example/Tool is the tool row's repository, and an entry for it bypasses a tool that has a
# second source.
root=$(fixture decline-covered-repository-case)
cat > "$root/.github/workflows/tool.yaml" <<YAML
name: Tool
on: [push]
jobs:
  tool:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com/Example/Tool/releases/download/v2.0.0/tool_2.0.0_linux_amd64.tar.gz
          echo "$SOLO  tool_2.0.0_linux_amd64.tar.gz" | sha256sum -c -
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: https://github.com/Example/Tool/releases/download/v2.0.0/tool_2.0.0_linux_amd64.tar.gz
    digest: $SOLO
    pinned_in: .github/workflows/tool.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the row that covers it, and the repository as the entry writes it" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the tool row's primary already covers Example/Tool, so this tool has a second source")"

echo "case: a no_second_source entry whose url is not a release asset"
# An entry declines one release-asset address. Anything else is outside the class this rule
# reads, and an entry for it would allow nothing.
root=$(fixture decline-url-not-an-asset)
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: https://registry.npmjs.org/solo/-/solo-2.2.2.tgz
    digest: $SOLO
    pinned_in: .github/workflows/ci.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "quotes the url and says what an entry declines" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: this no_second_source entry's url is https://registry.npmjs.org/solo/-/solo-2.2.2.tgz, which is not a GitHub release-asset address. An entry declines one such URL, written exactly as the file that fetches it writes it.$")"

echo "case: two no_second_source entries for one URL"
root=$(fixture decline-two-entries)
cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O $SOLO_URL
          echo "$SOLO  solo-2.2.2.tar.gz" | sha256sum -c -
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/workflows/solo.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.

  - url: $SOLO_URL
    digest: $SOLO
    pinned_in: .github/workflows/solo.yaml
    why: The same bytes again, with another reason a reader would have to choose between.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the line the earlier entry is on" \
  "$(contains "$out" "^.github/ci-tools.yaml${colon}94: this URL is also declined by the no_second_source entry on line 89, and two entries for one URL carry two reasons a reader must choose between. Keep one.\$")"

echo "case: rule 4 — a short reference to a tool blob"
root=$(fixture short-reference)
cat > "$root/.github/workflows/tools.yaml" <<YAML
name: Tools
on: [push]
jobs:
  tools:
    runs-on: ubuntu-24.04
    container:
      image: $REGISTRY@sha256:$TOOL
    steps:
      - run: true
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the line and the row" \
  "$(contains "$out" "^.github/workflows/tools.yaml:7: this file names the tool row's blob as $REGISTRY@sha256:$TOOL, a registry reference")"
check "says which gate it would meet" \
  "$(contains "$out" 'Rule 6 of .github/scripts/check-ci-images.sh refuses a reference of this shape')"
check "and names the URL a reader of a tool blob uses" \
  "$(contains "$out" 'A tool blob is read at the full blobs/sha256: URL .github/scripts/ci-tools.sh builds from the row')"

echo "case: rule 4 — the same string in .github/ci-images.yaml"
# That file's own rows are images, and its digests are read by check-ci-images.sh. This sweep
# skips it, so a row of it that happened to carry a tool row's digest is no problem of this
# gate. It is the one case that needs the file at all: every other case's tree holds none, and
# the gate reads that path only as one to skip.
root=$(fixture short-reference-in-ci-images)
cat > "$root/.github/ci-images.yaml" <<YAML
registry: $REGISTRY

images:
  - upstream: docker.io/library/nats:2.10
    tag: nats-2.10-0a1b2c3d
    digest: sha256:4e5f60718293a4b54e5f60718293a4b54e5f60718293a4b54e5f60718293a4b5
  # $REGISTRY@sha256:$TOOL
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the sweep names a file it could not read as UTF-8"
# read_text answers None for bytes that are not UTF-8, and the pass goes on to the next file.
# Unsaid, that is a file neither rule read sitting inside a summary that counts what they did,
# and a reader cannot tell a file that was read from one that was not. The summary names it.
root=$(fixture sweep-unreadable-file)
printf 'tool \377\376 blob\n' > "$root/.github/actions/install-tool/binary.dat"
run_gate "$root"
check "exits 0" "$(is "$status" 0)"
check "names the file neither rule read" \
  "$(contains "$out" '; 1 file(s) under .github are not valid UTF-8, so neither rule read them: .github/actions/install-tool/binary.dat$')"

# ------------------------------------------------------------------ additional refusal fixtures

# row <root> <name> <second_source> [field: value …]: appends a row whose primary is empty and
# whose second side is the word given, with the fields that word wants at an address on that
# word's own host, then each extra line given, which replaces nothing: a case that wants a field
# changed edits it with edit_row.
row() {
  local root=$1 name=$2 second=$3
  shift 3
  {
    printf '\n  - name: %s\n    version: 1.0.0\n    digest: %s\n    digest_of: the release tarball, whole\n' "$name" "$BUN"
    printf '    primary_source: github-release\n    primary: ""\n    primary_digest: ""\n    primary_digest_of: ""\n    primary_member: ""\n'
    printf '    second_source: %s\n    max_time: 60\n' "$second"
    case $second in
      ghcr-mirror) printf '    mirror_from: https://github.com/example/%s/releases/download/v1.0.0/%s-1.0.0.tar.gz\n    mirror_member: ""\n' "$name" "$name" ;;
      npm) printf '    npm_package: "@example/%s"\n    npm_member: package/bin/%s\n' "$name" "$name" ;;
      pypi) printf '    second_url: https://files.pythonhosted.org/packages/py3/x/%s/%s-1.0.0-py3-none-any.whl\n    second_member: ""\n' "$name" "$name" ;;
      pulumi-releases) printf '    second_url: https://get.pulumi.com/releases/plugins/%s-v1.0.0-linux-amd64.tar.gz\n    second_member: ""\n' "$name" ;;
      helm-releases) printf '    second_url: https://get.helm.sh/%s-v1.0.0-linux-amd64.tar.gz\n    second_member: ""\n' "$name" ;;
      *) printf '    second_url: https://github.com/example/%s/releases/download/v1.0.0/%s-1.0.0.tar.gz\n    second_member: ""\n' "$name" "$name" ;;
    esac
    for line in "$@"; do
      printf '    %s\n' "$line"
    done
  } >> "$root/.github/ci-tools.yaml"
}

# edit_row <root> <name> <field> <value>: rewrites one field of the named row in place, the rest
# of the manifest as it was.
edit_row() {
  python3 - "$@" <<'PY'
import re, sys
root, name, field, value = sys.argv[1:]
path = f"{root}/.github/ci-tools.yaml"
text = open(path).read()
start = text.index(f"  - name: {name}\n")
end = text.find("\n  - name: ", start + 1)
end = len(text) if end < 0 else end
block = re.sub(rf"^(  - |    ){field}:.*$", lambda m: f"{m[1]}{field}: {value}", text[start:end], count=1, flags=re.M)
open(path, "w").write(text[:start] + block + text[end:])
PY
}

# drop_field <root> <name> <field>: deletes one field of the named row.
drop_field() {
  python3 - "$@" <<'PY'
import re, sys
root, name, field = sys.argv[1:]
path = f"{root}/.github/ci-tools.yaml"
text = open(path).read()
start = text.index(f"  - name: {name}\n")
end = text.find("\n  - name: ", start + 1)
end = len(text) if end < 0 else end
block = re.sub(rf"^    {field}:.*\n", "", text[start:end], count=1, flags=re.M)
open(path, "w").write(text[:start] + block + text[end:])
PY
}

echo "case: P-shape — no manifest at all"
root=$(fixture shape-no-manifest)
rm "$root/.github/ci-tools.yaml"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the manifest and what it is for" \
  "$(contains "$out" '^::error file=.github/ci-tools.yaml::.github/ci-tools.yaml is missing: it is the one place that says which version of a tool a job installs')"
check "and the schema refuses the view of a file that is not there" "$(holds "$out" "- at '/state': value must be 'parsed'")"

echo "case: P-shape — a manifest that is not YAML"
root=$(fixture shape-not-yaml)
printf 'registry: [unclosed\ntools:\n' > "$root/.github/ci-tools.yaml"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the manifest and says it is not YAML" \
  "$(contains "$out" '^::error file=.github/ci-tools.yaml::.github/ci-tools.yaml is not valid YAML: ')"

echo "case: P-shape — a manifest that is a list rather than a mapping"
root=$(fixture shape-not-a-mapping)
printf -- '- registry\n- tools\n' > "$root/.github/ci-tools.yaml"
run_gate "$root"
schema_refuses "names the root and the kind it must be" "- at '/root/kind': value must be 'mapping'"

echo "case: P-shape — a blank registry, an empty tools list, a tools mapping and a no_second_source mapping"
for spec in 'blank-registry=registry: "  "' 'empty-tools=tools: []' 'mapped-tools=tools: {}' 'mapped-declines=no_second_source: {}'; do
  shape=${spec#*=}
  root=$(fixture "shape-container-${spec%%=*}")
  key=${shape%%:*}
  python3 - "$root/.github/ci-tools.yaml" "$key" "$shape" <<'PY'
import sys
path, key, line = sys.argv[1:]
text = open(path).read()
if key == "tools":
    text = text[: text.index("tools:")] + line + "\n"
elif key == "registry":
    text = line + "\n" + text.split("\n", 1)[1]
else:
    text += "\n" + line + "\n"
open(path, "w").write(text)
PY
  run_gate "$root"
  case $shape in
    registry*) schema_refuses "names the blank registry" "- at '/root/fields/registry/text': minLength: got 0, want 1" ;;
    'tools: []') schema_refuses "names the empty tools list" "- at '/root/fields/tools/items': minItems: got 0, want 1" ;;
    'tools: {}') schema_refuses "names tools that are no list" "- at '/root/fields/tools/kind': value must be 'sequence'" ;;
    *) schema_refuses "names no_second_source that is no list" "- at '/root/fields/no_second_source/kind': value must be 'sequence'" ;;
  esac
done

echo "case: P-shape — a row that is a scalar, a blank name and a name that is no string"
root=$(fixture shape-scalar-row)
printf '\n  - just-a-name\n' >> "$root/.github/ci-tools.yaml"
run_gate "$root"
schema_refuses "names the scalar row" "- at '/root/fields/tools/items/6/kind': value must be 'mapping'"
root=$(fixture shape-blank-name)
row "$root" placeholder npm
edit_row "$root" placeholder name '"  "'
run_gate "$root"
schema_refuses "names the blank name" "- at '/root/fields/tools/items/6/fields/name/text': minLength: got 0, want 1"
root=$(fixture shape-number-name)
row "$root" placeholder npm
edit_row "$root" placeholder name 7
run_gate "$root"
schema_refuses "names the name that is no string" "- at '/root/fields/tools/items/6/fields/name/type': value must be 'str'"

echo "case: P-shape — each second source's own two fields, missing and empty"
for spec in ghcr-mirror:mirror_from ghcr-mirror:mirror_member npm:npm_package npm:npm_member \
  github-release:second_url pypi:second_member pulumi-releases:second_url helm-releases:second_member; do
  second=${spec%%:*} field=${spec#*:}
  root=$(fixture "shape-family-$second-$field")
  row "$root" famous "$second"
  drop_field "$root" famous "$field"
  run_gate "$root"
  schema_refuses "a $second row without $field names that field" \
    "- at '/root/fields/tools/items/6/fields': missing property '$field'"
done
for spec in ghcr-mirror:mirror_from npm:npm_package npm:npm_member pypi:second_url; do
  second=${spec%%:*} field=${spec#*:}
  root=$(fixture "shape-family-empty-$second-$field")
  row "$root" famous "$second"
  edit_row "$root" famous "$field" '""'
  run_gate "$root"
  schema_refuses "a $second row whose $field is empty names that field" \
    "- at '/root/fields/tools/items/6/fields/$field/text': minLength: got 0, want 1"
done

echo "case: P-shape — a field of another source's family is no field of this row's"
# The fields a second source wants are the fields of its own word: a ghcr-mirror row that also
# writes an empty second_url, and an npm row that writes an empty mirror_member, are read for
# their own family alone, as the gate always read them.
root=$(fixture shape-family-other)
row "$root" mirrored ghcr-mirror 'second_url: ""'
row "$root" packaged npm 'mirror_member: ""'
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: P-sources — npm as a primary"
root=$(fixture sources-npm-primary)
row "$root" packaged npm
edit_row "$root" packaged primary_source npm
run_gate "$root"
schema_refuses "names the primary_source npm is no word of" \
  "- at '/root/fields/tools/items/6/fields/primary_source/value': value must be one of 'github-release', 'pypi', 'pulumi-releases', 'helm-releases'"

echo "case: P-sources — each word a primary and a second source may be written in"
# Every word on each side it is allowed on, in one tree: the four primaries and the six second
# sources. The rows' URL words put their hosts among the download hosts, and no file of the
# tree fetches from them.
root=$(fixture sources-every-side)
for primary in pypi pulumi-releases helm-releases; do
  row "$root" "from-$primary" ghcr-mirror
  edit_row "$root" "from-$primary" primary_source "$primary"
done
for second in github-release helm-releases; do
  row "$root" "to-$second" "$second"
done
run_gate "$root"
check "exits 0" "$(is "$status" 0)"
check "and counts every row" "$(contains "$out" '^.github/ci-tools.yaml holds 11 row(s), each agreeing with the pin')"

echo "case: P-sources — a null primary, a null primary_source and a blank second_source"
root=$(fixture sources-null-primary)
row "$root" thirdparty npm
edit_row "$root" thirdparty primary null
edit_row "$root" thirdparty primary_digest null
run_gate "$root"
check "a null primary and primary_digest read as empty, which they may be" "$(is "$status" 0)"
root=$(fixture sources-null-primary-source)
row "$root" thirdparty npm
edit_row "$root" thirdparty primary_source null
run_gate "$root"
schema_refuses "a null primary_source is no word" \
  "- at '/root/fields/tools/items/6/fields/primary_source/value': value must be one of"
root=$(fixture sources-blank-second-source)
row "$root" thirdparty npm
edit_row "$root" thirdparty second_source '""'
run_gate "$root"
schema_refuses "a blank second_source is no word" \
  "- at '/root/fields/tools/items/6/fields/second_source/value': value must be one of"

echo "case: P-digests — a null digest and an empty digest_of"
root=$(fixture digest-null)
row "$root" unpinned npm
edit_row "$root" unpinned digest null
run_gate "$root"
schema_refuses "a null digest reads as empty" "- at '/root/fields/tools/items/6/fields/digest/text': minLength: got 0, want 1"
root=$(fixture digest-of-empty)
row "$root" unsaid npm
edit_row "$root" unsaid digest_of '""'
run_gate "$root"
schema_refuses "an empty digest_of is refused" "- at '/root/fields/tools/items/6/fields/digest_of/text': minLength: got 0, want 1"

echo "case: P-digests — a valid archive digest beside a member of another version"
# The archive is held (primary_digest and primary_digest_of are right), and the member taken out
# of it names a path the archive does not hold: the archive's digest does not excuse the member.
root=$(fixture digest-valid-archive-bad-member)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: archived
    version: 4.4.4
    digest: $BUN
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: https://github.com/example/archived/releases/download/v4.4.4/archived-4.4.4.tar.gz
    primary_digest: $SOLO
    primary_digest_of: the release tarball, whole
    primary_member: archived-4.4.2/archived
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/archived/releases/download/v4.4.4/archived-4.4.4.tar.gz
    mirror_member: archived-4.4.4/archived
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the primary_member and the version it holds" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the archived row's primary_member is archived-4.4.2/archived, which holds the version 4.4.2, and this row's version is 4.4.4.")"
check "and refuses that alone, so the mirror_member at the row's version passes" \
  "$(contains "$out" '^::error::1 problem(s) between .github/ci-tools.yaml and the tools CI installs$')"

echo "case: P-versions — a mirror_from that does not hold its row's version"
root=$(fixture versions-mirror-from)
row "$root" adrift-copy ghcr-mirror
edit_row "$root" adrift-copy mirror_from https://github.com/example/adrift-copy/releases/download/v0.9.0/adrift-copy-0.9.0.tar.gz
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the mirror_from and the version it does not hold" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the adrift-copy row's mirror_from is https://github.com/example/adrift-copy/releases/download/v0.9.0/adrift-copy-0.9.0.tar.gz and this row's version is 1.0.0, which that URL does not hold.")"

echo "case: P-versions — a member with two version tokens"
# Each token of a member is read: the row's own version beside another refuses the member and
# names the other, and two tokens that are both the row's own pass.
root=$(fixture versions-two-tokens)
row "$root" twice ghcr-mirror 'extra: none'
edit_row "$root" twice mirror_member twice-1.0.0/lib-2.3/twice
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the token that is not the row's version" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the twice row's mirror_member is twice-1.0.0/lib-2.3/twice, which holds the version 2.3, and this row's version is 1.0.0.")"
root=$(fixture versions-two-own-tokens)
row "$root" twice ghcr-mirror
edit_row "$root" twice mirror_member twice-1.0.0/twice-1.0.0
run_gate "$root"
check "two tokens that are both the row's own pass" "$(is "$status" 0)"

echo "case: P-pins — each pin file missing, or not UTF-8"
for spec in missing:.bun-version undecodable:.bun-version missing:packages/daemon/docker/worker.Dockerfile \
  undecodable:packages/daemon/docker/worker.Dockerfile missing:packages/envoy/infra/internal/pulumitest/pulumitest.go \
  undecodable:packages/envoy/infra/internal/pulumitest/pulumitest.go; do
  fault=${spec%%:*} file=${spec#*:}
  root=$(fixture "pin-input-$fault-$(basename "$file")")
  if [ "$fault" = missing ]; then
    rm "$root/$file"
  else
    printf 'ARG MISE_VERSION=v7.7.7\n\377\376\n' > "$root/$file"
  fi
  run_gate "$root"
  check "a $fault $file fails" "$(is "$status" 1)"
  check "and names that file" "$(contains "$out" "^$file${colon}1: this file ")"
done

echo "case: P-pins — render-nats.sh not UTF-8 where a helm row exists"
root=$(fixture pin-helm-undecodable)
helm_row "$root" 3.3.3
render_nats "$root"
printf '\377\376\n' >> "$root/packages/envoy/loadtest/cluster/render-nats.sh"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file and the row that answers to it" \
  "$(contains "$out" "^packages/envoy/loadtest/cluster/render-nats.sh${colon}1: this file is missing or is not readable as text, and the helm row")"

echo "case: P-pins — a Dockerfile that declares no ARG UV_SHA256"
root=$(fixture pin-no-uv-sha256)
python3 - "$root/packages/daemon/docker/worker.Dockerfile" <<'PY'
import sys
path = sys.argv[1]
with open(path) as handle:
    lines = handle.readlines()
with open(path, "w") as handle:
    handle.writelines(line for line in lines if not line.startswith("ARG UV_SHA256="))
PY
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the ARG the file does not declare" \
  "$(contains "$out" "^packages/daemon/docker/worker.Dockerfile${colon}1: this file declares no ARG UV_SHA256=<value>, and a row of .github/ci-tools.yaml carries what it pins\$")"
printf 'ARG UV_SHA256=%s\n' "$UV_ARCHIVE" >> "$root/packages/daemon/docker/worker.Dockerfile"
run_gate "$root"
check "restoring only ARG UV_SHA256 passes" "$(is "$status" 0)"

echo "case: P-pins — the last assigned ARG decides, and a later bare ARG does not"
root=$(fixture pin-last-arg)
printf 'ARG MISE_VERSION=v8.8.8\n' >> "$root/packages/daemon/docker/worker.Dockerfile"
run_gate "$root"
check "a later ARG MISE_VERSION=v8.8.8 is the pin, which the row disagrees with" "$(is "$status" 1)"
check "and names the later value" "$(contains "$out" "pins ARG MISE_VERSION=v8.8.8, which is 8.8.8 without its leading v")"
root=$(fixture pin-earlier-arg)
pins "$root" 9.9.9 v8.8.8
printf 'ARG MISE_VERSION=v7.7.7\n' >> "$root/packages/daemon/docker/worker.Dockerfile"
run_gate "$root"
check "an earlier ARG at another version is overridden by the last one" "$(is "$status" 0)"
root=$(fixture pin-bare-arg)
printf 'FROM scratch AS later\nARG MISE_VERSION\nARG MISE_SHA256\nARG JJ_TOOL\n' >> "$root/packages/daemon/docker/worker.Dockerfile"
run_gate "$root"
check "a later bare ARG carries no value and changes nothing" "$(is "$status" 0)"

echo "case: P-quint — a bundle without its arm64 evaluator"
root=$(quint_fixture quint-partial-bundle)
python3 - "$root/.github/ci-tools.yaml" <<'PY'
import sys
path = sys.argv[1]
text = open(path).read()
start = text.index("  - name: quint-evaluator-aarch64\n")
end = text.index("\n  - name: apalache", start)
open(path, "w").write(text[:start] + text[end + 1:])
PY
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the row the pairing wants" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the quint-evaluator-aarch64 row is missing, but the quint-aarch64 row's evaluator_version requires version 0.8.0$")"

echo "case: P-quint — the arm64 evaluator at another version"
root=$(quint_fixture quint-arm-mismatch)
edit_row "$root" quint-evaluator-aarch64 version 0.9.0
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the arm64 row and the pin it disagrees with" \
  "$(holds "$out" "the quint-evaluator-aarch64 row's version is '0.9.0', but the quint-aarch64 row's evaluator_version pins 0.8.0")"

# quint_stub <root> <body>: replaces the fixture's helper with one whose pairing check runs <body>.
quint_stub() {
  rm "$1/.github/scripts/ci-tools.sh"
  printf 'ci_tools_check_quint_pairing() {\n%s\n}\n' "$2" > "$1/.github/scripts/ci-tools.sh"
}

echo "case: P-quint — a pairing check whose output is no record"
root=$(quint_fixture quint-malformed)
quint_stub "$root" "  printf 'quint version\\n'"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the record that is not one" \
  "$(contains "$out" "^.github/ci-tools.yaml${colon}1: cannot check the Quint release pairing: .github/scripts/ci-tools.sh printed quint version, which is not a")"

echo "case: P-quint — the model installer's directory alone asks for the pairing"
# A tree with no Quint row and the installer's directory is a tree the installer would refuse,
# so the gate runs the pairing check there too, and its records refuse it.
root=$(fixture quint-directory-only)
ln -s "$script_dir/ci-tools.sh" "$root/.github/scripts/ci-tools.sh"
mkdir -p "$root/$model_tools"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the Quint row the pairing wants" \
  "$(contains "$out" "^.github/ci-tools.yaml${colon}3: the quint row is missing from the Quint release pairing$")"
root=$(fixture quint-no-directory)
ln -s "$script_dir/ci-tools.sh" "$root/.github/scripts/ci-tools.sh"
run_gate "$root"
check "and the same tree without that directory and with no Quint row passes" "$(is "$status" 0)"

echo "case: P-input — a failed pairing check, and one that writes on stderr and passes"
root=$(quint_fixture input-pairing-fails)
quint_stub "$root" "  echo 'the manifest vanished' >&2; return 4"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the failed check and its diagnostic" \
  "$(contains "$out" "^.github/ci-tools.yaml${colon}1: cannot check the Quint release pairing: the manifest vanished$")"
root=$(quint_fixture input-pairing-stderr)
quint_stub "$root" "  echo 'a warning of the check' >&2"
run_gate "$root"
check "a passing check's stderr is no refusal" "$(is "$status" 0)"

echo "case: P-reach-npm — the controls of the npm half"
# An npm URL under a scope no row names; one in a file of another suffix; one in a .YML whose
# suffix is not the lower-case one the half reads; and a covered tarball whose trailing
# punctuation the rule takes off, which leaves the row's own derived URL. None is refused.
root=$(fixture reach-npm-controls)
cat > "$root/.github/workflows/scopes.yaml" <<'YAML'
name: Scopes
on: [push]
jobs:
  scopes:
    runs-on: ubuntu-24.04
    steps:
      - run: |
          curl -fsSL -O https://registry.npmjs.org/@other/pkg/-/pkg-1.0.0.tgz
          echo "(https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.9.tgz),"
YAML
printf 'curl -O https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.8.tgz\n' \
  > "$root/.github/workflows/fetch.yaml.bak"
printf 'run: curl -O https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.8.tgz\n' \
  > "$root/.github/workflows/fetch.YML"
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: P-reach-npm — an action's and a .test. directory's npm fetch are read"
root=$(fixture reach-npm-action)
printf 'run: curl -O https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.8.tgz\n' \
  >> "$root/.github/actions/install-tool/action.yml"
mkdir -p "$root/.github/workflows/fixtures.test.d"
printf 'run: curl -O https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.7.tgz\n' \
  > "$root/.github/workflows/fixtures.test.d/fetch.yaml"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the action's fetch" \
  "$(contains "$out" '^.github/actions/install-tool/action.yml:[0-9]*: this file fetches an npm package under @oven at https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.8.tgz')"
check "and the fetch in a directory whose name, not whose file's, holds .test." \
  "$(contains "$out" '^.github/workflows/fixtures.test.d/fetch.yaml:1: this file fetches an npm package under @oven')"

# decline_case <name> <pinned_in> [pinned_as] [why]: a tree with one workflow fetching the solo
# asset and an entry declining it, pinned where the case says.
decline_case() {
  local root
  root=$(fixture "$1")
  cat > "$root/.github/workflows/solo.yaml" <<YAML
name: Solo
on: [push]
jobs:
  solo:
    runs-on: ubuntu-24.04
    steps:
      - run: curl -fsSL -O $SOLO_URL
YAML
  {
    printf '\nno_second_source:\n  - url: %s\n    digest: %s\n    pinned_in: %s\n' "$SOLO_URL" "$SOLO" "$2"
    [ -z "${3-}" ] || printf '    pinned_as: %s\n' "$3"
    printf '    why: %s\n' "${4:-No registry outside this release serves these bytes, and a copy is not built yet.}"
  } >> "$root/.github/ci-tools.yaml"
  printf '%s\n' "$root"
}

echo "case: P-declines — a digest that is no digest"
root=$(decline_case decline-bad-digest .github/workflows/solo.yaml)
python3 - "$root/.github/ci-tools.yaml" "$SOLO" <<'PY'
import sys
path, digest = sys.argv[1:]
text = open(path).read()
open(path, "w").write(text.replace(f"    digest: {digest}\n    pinned_in", "    digest: sha256:SHOUTY\n    pinned_in"))
PY
run_gate "$root"
schema_refuses "names the entry's digest and the bare 64-hex form" \
  "- at '/root/fields/no_second_source/items/0/fields/digest/text': 'sha256:SHOUTY' does not match pattern '^[0-9a-f]{64}\$'"

echo "case: P-declines — a pin that is missing, and one that is not UTF-8"
root=$(decline_case decline-pin-missing .github/workflows/nowhere.yaml)
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the missing pin" \
  "$(contains "$out" '^.github/ci-tools.yaml:[0-9]*: this entry names .github/workflows/nowhere.yaml as the file that pins these bytes, and that file is missing or is not readable as text.')"
root=$(decline_case decline-pin-undecodable .github/workflows/pin.bin)
printf '%s \377\376\n' "$SOLO" > "$root/.github/workflows/pin.bin"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the pin that is not text" \
  "$(contains "$out" '^.github/ci-tools.yaml:[0-9]*: this entry names .github/workflows/pin.bin as the file that pins these bytes, and that file is missing or is not readable as text.')"

echo "case: P-declines — a pinned_as ARG the Dockerfile does not declare"
root=$(fixture decline-missing-arg)
decline_by_arg "$root" "ARG NOPE_SHA256" "# $SOLO"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the ARG and says there is none" \
  "$(contains "$out" "pins ARG NOPE_SHA256=(no such ARG)")"

echo "case: P-declines — a why one character short of the bound, and one at it"
why39=$(printf 'w%.0s' $(seq 39))
root=$(decline_case decline-why-39 .github/workflows/solo.yaml "" "$why39")
printf '      - run: echo "%s  solo-2.2.2.tar.gz" | sha256sum -c -\n' "$SOLO" >> "$root/.github/workflows/solo.yaml"
run_gate "$root"
check "39 characters are refused" "$(is "$status" 1)"
check "and named by the bound" "$(contains "$out" "this entry's why is $why39, which says nothing a reader could act on. Write at least 40 characters")"
root=$(decline_case decline-why-40 .github/workflows/solo.yaml "" "${why39}w")
printf '      - run: echo "%s  solo-2.2.2.tar.gz" | sha256sum -c -\n' "$SOLO" >> "$root/.github/workflows/solo.yaml"
run_gate "$root"
check "40 characters pass" "$(is "$status" 0)"

echo "case: P-declines — each name a Dockerfile takes, and one it does not"
for name in Dockerfile Dockerfile.ci ci.Dockerfile Dockerfile-ci; do
  root=$(decline_case "decline-name-$name" "packages/docker/$name")
  mkdir -p "$root/packages/docker"
  printf 'FROM scratch\nARG SOLO_SHA256=%s\n' "$SOLO" > "$root/packages/docker/$name"
  run_gate "$root"
  if [ "$name" = Dockerfile-ci ]; then
    check "$name is no Dockerfile name, so no pinned_as is asked of it" "$(is "$status" 0)"
  else
    check "$name is a Dockerfile, so an entry pinned there carries pinned_as" "$(is "$status" 1)"
    check "and the refusal names its ARG" "$(contains "$out" "packages/docker/$name${colon}2 holds it as ARG SOLO_SHA256")"
  fi
done

echo "case: P-shorthand — a short reference in the manifest and in a .test. file"
# Rule 4's sweep reads the manifest and the files whose name holds .test., which rule 3 does
# not: a short reference is refused wherever it is written but .github/ci-images.yaml.
root=$(fixture short-reference-in-manifest)
printf '# %s@sha256:%s\n' "$REGISTRY" "$TOOL" >> "$root/.github/ci-tools.yaml"
printf 'ref=%s@sha256:%s\n' "$REGISTRY" "$MISE" > "$root/.github/scripts/blob.test.sh"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the manifest's line" \
  "$(contains "$out" "^.github/ci-tools.yaml${colon}[0-9]*: this file names the tool row's blob as $REGISTRY@sha256:$TOOL, a registry reference")"
check "and the test file's" \
  "$(contains "$out" "^.github/scripts/blob.test.sh${colon}1: this file names the mise row's blob as $REGISTRY@sha256:$MISE, a registry reference")"

# repo_paths_stub <root> <body>: replaces the fixture's repo-paths.sh with a script running <body>.
repo_paths_stub() {
  rm "$1/.github/scripts/repo-paths.sh"
  printf '#!/usr/bin/env bash\n%s\n' "$2" > "$1/.github/scripts/repo-paths.sh"
}

echo "case: P-input — repo-paths.sh fails, and answers something that is no address"
root=$(fixture input-repo-paths-fails)
repo_paths_stub "$root" "echo 'no such answer' >&2; exit 3"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names repo-paths.sh, its status and its diagnostic" \
  "$(contains "$out" '^::error file=.github/ci-tools.yaml::.github/scripts/repo-paths.sh did not answer plugin_download_url (it exited 3: no such answer)')"
root=$(fixture input-repo-paths-malformed)
repo_paths_stub "$root" "echo not-an-address"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names repo-paths.sh and its answer" \
  "$(contains "$out" '^::error file=.github/ci-tools.yaml::.github/scripts/repo-paths.sh answered plugin_download_url with not-an-address, which is not a GitHub release-asset address')"

echo "case: P-input — GITHUB_REPOSITORY is not the name the gate reads"
# A fork's runner hands GITHUB_REPOSITORY its own name; this repository's own asset is still
# this repository's, so the gate passes it whatever that variable holds.
root=$(fixture input-github-repository)
cat > "$root/.github/workflows/publish.yaml" <<'YAML'
name: Publish
on: [push]
jobs:
  publish:
    runs-on: ubuntu-24.04
    steps:
      - run: curl -fsSL -O https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v1.2.3/envoy-infra-linux-amd64.tar.gz
YAML
set +e
out=$(GITHUB_REPOSITORY=someone/fork "$root/.github/scripts/check-ci-tools.sh" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"

echo "case: P-input — a file whose text holds backslashes"
# The collector carries text as JSON, which escapes a backslash; the policy reads it back as the
# file wrote it, so the address with a literal \n and a trailing \ is the one refused.
root=$(fixture input-backslash)
cat > "$root/.github/workflows/backslash.yaml" <<'YAML'
name: Backslash
on: [push]
jobs:
  backslash:
    runs-on: ubuntu-24.04
    steps:
      - run: curl -fsSL -O https://github.com/other/thing/releases/download/v3.0.0/thing\n3.0.0.tar.gz\
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the address with its backslashes as written" \
  "$(holds "$out" '.github/workflows/backslash.yaml:7: this file fetches a release asset of other/thing at https://github.com/other/thing/releases/download/v3.0.0/thing\n3.0.0.tar.gz\, and no row')"

# mutate_collector <root> <python>: replaces the fixture's collector with one that runs the real
# collector and then runs <python> over its `document`, which is how a case hands the policy a
# document the real collector never writes.
mutate_collector() {
  rm "$1/.github/scripts/ci-tools-input.py"
  {
    printf 'import json, subprocess, sys\n'
    printf 'document = json.loads(subprocess.run([sys.executable, "%s", *sys.argv[1:]], check=True, capture_output=True).stdout)\n' "$collector_script"
    printf '%s\n' "$2"
    printf 'json.dump(document, sys.stdout)\n'
  } > "$1/.github/scripts/ci-tools-input.py"
}

echo "case: P-input — a document that omits a file's record, or holds it twice"
root=$(fixture input-omitted-file)
mutate_collector "$root" 'document["files"] = [f for f in document["files"] if f["path"] != ".github/workflows/ci.yaml"]'
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file find lists and the document omits" \
  "$(contains "$out" '^preparation error: find lists .github/workflows/ci.yaml, and the collector carries no record of it$')"
root=$(fixture input-duplicate-file)
mutate_collector "$root" 'document["files"].append(document["files"][0])'
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file recorded twice" "$(contains "$out" '^preparation error: the collector carries more than one record of ')"

echo "case: P-input — a document without one of its keys"
for key in manifest inputs directories pins files children; do
  root=$(fixture "input-no-$key")
  mutate_collector "$root" "del document['$key']"
  run_gate "$root"
  check "a document without $key fails" "$(is "$status" 1)"
  check "and says which key it lacks" "$(contains "$out" "preparation error: the collected document carries no [a-z]* $key\$")"
done

echo "case: P-input — a record of a file outside .github, and an input of the wrong identity"
root=$(fixture input-wrong-directory)
mutate_collector "$root" 'document["files"][0]["path"] = "elsewhere/" + document["files"][0]["path"]'
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the record outside .github" \
  "$(contains "$out" '^preparation error: the collector carries a record of elsewhere/.*, which is not a read of a file under .github$')"
check "and the file find lists that no record holds" \
  "$(contains "$out" '^preparation error: find lists .*, and the collector carries no record of it$')"
root=$(fixture input-wrong-identity)
mutate_collector "$root" 'document["inputs"][1]["path"] = "elsewhere/worker.Dockerfile"'
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the input it lacks" \
  "$(contains "$out" '^preparation error: expected one record of packages/daemon/docker/worker.Dockerfile among the collected inputs, found 0$')"

echo "case: P-input — a collector that writes no document"
root=$(fixture input-collector-fails)
rm "$root/.github/scripts/ci-tools-input.py"
printf 'raise SystemExit(5)\n' > "$root/.github/scripts/ci-tools-input.py"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the collector" \
  "$(contains "$out" '^::error file=.github/scripts/ci-tools-input.py::.github/scripts/ci-tools-input.py could not write its document')"

echo "case: the policy fails closed — missing, empty, in another namespace, and an invalid schema"
root=$(fixture closed-no-policy)
rm "$root/rules/conftest/ci-tools"
run_gate "$root"
check "a missing policy directory fails" "$(is "$status" 1)"
check "and says conftest judged nothing" "$(contains "$out" '^::error file=rules/conftest/ci-tools::conftest exited 1 evaluating rules/conftest/ci-tools')"
root=$(fixture closed-empty-policy)
rm "$root/rules/conftest/ci-tools"
mkdir "$root/rules/conftest/ci-tools"
printf 'package main\n' > "$root/rules/conftest/ci-tools/ci_tools.rego"
run_gate "$root"
check "a policy with no rules fails" "$(is "$status" 1)"
check "and says it gave no summary" "$(contains "$out" 'gave 0 summary line(s) rather than one, so it judged nothing')"
root=$(fixture closed-other-namespace)
rm "$root/rules/conftest/ci-tools"
mkdir "$root/rules/conftest/ci-tools"
sed 's/^package main$/package other/' "$policy_dir/ci_tools.rego" > "$root/rules/conftest/ci-tools/ci_tools.rego"
run_gate "$root"
check "the policy in another namespace fails" "$(is "$status" 1)"
check "and says it gave no summary" "$(contains "$out" 'gave 0 summary line(s) rather than one, so it judged nothing')"
root=$(fixture closed-invalid-schema)
rm "$root/.github/ci-tools.schema.json"
printf '{"type": 5}\n' > "$root/.github/ci-tools.schema.json"
run_gate "$root"
check "an invalid schema fails" "$(is "$status" 1)"
check "and names it" "$(contains "$out" '^::error file=.github/ci-tools.schema.json::')"
check "with jv's reading of it" "$(holds "$out" 'is not valid against metaschema')"

echo "case: P-parser — PyYAML's readings of consumed fields"
# The manifest is read with PyYAML's SafeLoader, as it always was: a duplicate key keeps its last
# value and its last line, yes reads as true, 1.10 as the float 1.1, 0755 as the octal 493, a
# date as a date, and a field no rule reads passes. Each reading is shown in a field a rule reads.
root=$(fixture parser-readings)
row "$root" readings ghcr-mirror 'unknown_field: anything' '17: ignored non-string key' 'version: 1.0.0'
edit_row "$root" readings max_time yes
row "$root" octal ghcr-mirror
edit_row "$root" octal max_time 0755
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: dated
    version: 2026-01-01
    digest: $SOLO
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: https://github.com/example/dated/releases/download/2026-01-01/dated.tar.gz
    primary_digest: null
    primary_digest_of: null
    primary_member: null
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/dated/releases/download/2026-01-01/dated.tar.gz
    mirror_member: null

  - name: floating
    version: 1.10
    digest: $PLUGIN
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: https://github.com/example/floating/releases/download/v1.10/floating-1.10.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/floating/releases/download/v1.10/floating-1.10.tar.gz
    mirror_member: ""
YAML
run_gate "$root"
check "exits 0: yes, 0755, a date, null, 1.10 and an unknown field each read as the gate always read them" "$(is "$status" 0)"
root=$(fixture parser-float-member)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: floating
    version: 1.10
    digest: $PLUGIN
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/floating/releases/download/v1.10/floating-1.10.tar.gz
    mirror_member: floating-1.10/floating
YAML
run_gate "$root"
check "a version of 1.10 reads as 1.1, so a member at 1.10 is another version" "$(is "$status" 1)"
check "and the refusal says so" \
  "$(contains "$out" "the floating row's mirror_member is floating-1.10/floating, which holds the version 1.10, and this row's version is 1.1.")"
root=$(fixture parser-duplicate-key)
row "$root" twice ghcr-mirror 'version: 9.0.0'
run_gate "$root"
check "a duplicate version key keeps its last value, which the URLs do not hold" "$(is "$status" 1)"
check "and the refusal reads the last value" \
  "$(contains "$out" "^.github/ci-tools.yaml${colon}[0-9]*: the twice row's mirror_from is .* and this row's version is 9.0.0, which that URL does not hold.")"

echo "case: P-parser — a numeric max_time of 0, false, and a null digest_of read as empty"
for value in 0 false; do
  root=$(fixture "parser-max-time-$value")
  row "$root" stopped ghcr-mirror
  edit_row "$root" stopped max_time "$value"
  run_gate "$root"
  schema_refuses "max_time: $value reads as empty" "- at '/root/fields/tools/items/6/fields/max_time/text': minLength: got 0, want 1"
done
root=$(fixture parser-null-digest-of)
row "$root" unsaid ghcr-mirror
edit_row "$root" unsaid digest_of null
run_gate "$root"
schema_refuses "digest_of: null reads as empty" "- at '/root/fields/tools/items/6/fields/digest_of/text': minLength: got 0, want 1"

summary "check-ci-tools.sh"
