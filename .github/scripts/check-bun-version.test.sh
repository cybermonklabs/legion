#!/usr/bin/env bash
# Tests for `check-bun-version.sh`: every rule it enforces, one case each, plus the shapes six
# review rounds planted by hand and threw away. The gate's rule set changed in four of those
# rounds — twice because a rule was missing rather than wrong — so the probes live here now.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script, and the reference grammar it reads an image reference with (ci_images.py), into it, so
# the code under test is the code CI runs, not a copy that can drift: the script resolves its
# root from its own path (`cd "$(dirname "$0")/../.."`), which the symlink puts at the fixture
# root, and imports the module from the .github/scripts under it.
#
# No case runs the gate over this repository's own tree: the target
# //.github/scripts:check_bun_version does ("Check every Bun install reads .bun-version"), in a
# test leg of ci.yaml, on every change to a file it reads (its data is those files of //:tree,
# families/tree_checks.bzl), so a case here would only run that same check a second time in the
# same CI run.
#
# Run from anywhere: .github/scripts/check-bun-version.test.sh
# CI runs it as //.github/scripts:check_bun_version_test, in a test leg of ci.yaml.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-bun-version.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: a tree that passes — the pin, the wrapper action, one workflow using it, and
# a Dockerfile whose Bun tag comes from the ARG. Echoes the fixture root. Each case names its
# own tree: two cases sharing a name would share a tree, so a repeated name is refused here
# rather than surfacing as the `ln -s` below failing.
#
# The wrapper holds the install and then the digest check of rule 9, which is what the real one
# holds, so a case that gives the wrapper another input writes it with on_setup_bun below and
# one that gives it another step writes it with before_the_check: a line appended to the end of
# this file would land inside that check's script.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/actions/setup-bun"
  ln -s "$check_script" "$root/.github/scripts/check-bun-version.sh"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
  echo "1.3.14" > "$root/.bun-version"
  cat > "$root/.github/actions/setup-bun/action.yml" <<'YAML'
name: Setup Bun
description: Install the Bun version .bun-version locks.
runs:
  using: composite
  steps:
    - uses: oven-sh/setup-bun@v2
      with:
        bun-version-file: .bun-version
    - name: Check the installed Bun is the pinned binary
      shell: bash
      run: |
        bun=$(command -v bun)
        ci_tools_verify bun-linux-x64 "$bun" github-release
YAML
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [push]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v5
      - uses: ./.github/actions/setup-bun
      - run: bun install --frozen-lockfile
YAML
  cat > "$root/Dockerfile" <<'YAML'
ARG BUN_VERSION=1.3.14
FROM oven/bun:${BUN_VERSION} AS web
RUN bun install
YAML
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-bun-version.sh" 2>&1)
  status=$?
  set -e
}

# wrapper_lines <root> <before|after> <anchor> <line…>: those lines written into the wrapper at
# the one line holding <anchor>, in the order given and with their indentation as written. The
# wrapper's last step is the digest check of rule 9, so a case that hands the wrapper another
# input or another step writes it here rather than at the end of the file, where it would land
# inside that check.
wrapper_lines() {
  local root=$1 where=$2 anchor=$3
  shift 3
  python3 - "$root/.github/actions/setup-bun/action.yml" "$where" "$anchor" "$@" <<'PY'
import sys

path, where, anchor, lines = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]
text = open(path).read().splitlines()
at = next(number for number, line in enumerate(text) if anchor in line)
at = at + 1 if where == "after" else at
text[at:at] = lines
open(path, "w").write("\n".join(text) + "\n")
PY
}

on_setup_bun() {
  local root=$1
  shift
  wrapper_lines "$root" after 'bun-version-file: .bun-version' "$@"
}

before_the_check() {
  local root=$1
  shift
  wrapper_lines "$root" before 'name: Check the installed Bun' "$@"
}

echo "case: a tree where every Bun install reads the pin"
root=$(fixture green)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says so" "$(contains "$out" 'every Bun install reads .bun-version (1.3.14)')"

echo "case: rule 1 — the pin file itself"
root=$(fixture pin-missing)
rm "$root/.bun-version"
run_check "$root"
check "missing pin fails" "$(is "$status" 1)"
check "names the file" "$(contains "$out" '.bun-version is missing')"

root=$(fixture pin-empty)
: > "$root/.bun-version"
run_check "$root"
check "empty pin fails" "$(is "$status" 1)"
check "names the file" "$(contains "$out" '.bun-version is empty')"

for range in 1 1.3 "^1.3.14"; do
  root=$(fixture "pin-range-$(echo "$range" | tr -d '^.')")
  echo "$range" > "$root/.bun-version"
  sed -i "s/^ARG BUN_VERSION=.*/ARG BUN_VERSION=$range/" "$root/Dockerfile"
  run_check "$root"
  check "a floating pin ($range) fails even when everything agrees with it" "$(is "$status" 1)"
  check "says it is not a release" "$(contains "$out" 'not a release')"
done

echo "case: rule 2 — a file that is not YAML"
root=$(fixture bad-yaml)
printf 'jobs: [\n' > "$root/.github/workflows/broken.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, without a traceback" "$(contains "$out" 'broken.yaml is not valid YAML')"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

root=$(fixture half-written)
for shape in "jobs:" "jobs: []" "jobs: lint"; do
  printf 'name: half\non: [push]\n%s\n' "$shape" > "$root/.github/workflows/half.yaml"
  run_check "$root"
  check "a half-written workflow ($shape) walks to nothing" "$(is "$status" 0)"
done

echo "case: rule 3 — setup-bun outside the wrapper"
root=$(fixture raw-setup-bun)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - uses: oven-sh/setup-bun@v2
        with:
          bun-version-file: .bun-version
YAML
run_check "$root"
check "a correctly-pinned direct call still fails" "$(is "$status" 1)"
check "points at the wrapper" "$(contains "$out" 'is called directly')"

root=$(fixture raw-unpinned)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - uses: oven-sh/setup-bun@v2
YAML
run_check "$root"
check "an unpinned direct call fails" "$(is "$status" 1)"

root=$(fixture nested-action)
mkdir -p "$root/tools/deep/setup"
cat > "$root/tools/deep/setup/action.yml" <<'YAML'
name: deep
runs:
  using: composite
  steps:
    - uses: oven-sh/setup-bun@v2
YAML
run_check "$root"
check "a composite action anywhere in the tree is reached" "$(is "$status" 1)"
check "names that file" "$(contains "$out" 'tools/deep/setup/action.yml')"

root=$(fixture wrapper-literal)
sed -i 's/        bun-version-file: .bun-version/        bun-version: 1.4.2/' \
  "$root/.github/actions/setup-bun/action.yml"
run_check "$root"
check "the wrapper itself must pass the file" "$(is "$status" 1)"
check "says which input it wants" "$(contains "$out" 'must pass bun-version-file')"

root=$(fixture wrapper-download-url)
on_setup_bun "$root" '        bun-download-url: https://example.com/bun-v1.4.2.zip'
run_check "$root"
check "any other input on the wrapper fails, since setup-bun prefers them" "$(is "$status" 1)"
check "names the input" "$(contains "$out" 'bun-download-url')"

root=$(fixture wrapper-no-cache)
on_setup_bun "$root" "        no-cache: \${{ github.ref != 'refs/heads/main' }}"
run_check "$root"
check "no-cache on the wrapper passes, since it selects no Bun version" "$(is "$status" 0)"

root=$(fixture wrapper-no-cache-and-literal)
on_setup_bun "$root" '        no-cache: true' '        bun-version: latest'
run_check "$root"
check "a version beside no-cache still fails" "$(is "$status" 1)"
check "names only the version input" "$(contains "$out" 'passes bun-version beside the version file')"

echo "case: rule 4 — a step or a RUN that installs Bun itself"
installers=(
  'curl -fsSL https://bun.sh/install | bash'
  'curl -fsSL https://bun.com/install | bash'
  'npm install -g bun@1.4.2'
  'npm install bun -g'
  'npm i --global bun'
  'mise use -g bun@1.4.2'
  'curl -L https://github.com/oven-sh/bun/releases/download/bun-v1.4.2/bun-linux-x64.zip -o bun.zip'
  'curl -L https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-1.4.4.tgz -o bun.tgz'
)
for index in "${!installers[@]}"; do
  installer=${installers[index]}
  root=$(fixture "installer-$index")
  printf '      - run: %s\n' "$installer" >> "$root/.github/workflows/ci.yaml"
  run_check "$root"
  check "a run: step that does '${installer:0:28}…' fails" "$(is "$status" 1)"
done

root=$(fixture dockerfile-run)
printf 'RUN curl -fsSL https://bun.sh/install | bash\n' >> "$root/Dockerfile"
run_check "$root"
check "the same command in a Dockerfile RUN fails" "$(is "$status" 1)"
check "says so" "$(contains "$out" 'this RUN installs Bun itself')"

echo "case: rule 5 — a job runner or service on a Bun image"
root=$(fixture container-image)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  boxed:
    runs-on: ubuntu-24.04
    container:
      image: oven/bun:latest
    steps:
      - run: bun test
YAML
run_check "$root"
check "an unpinned container image fails" "$(is "$status" 1)"
check "names the pin to use" "$(contains "$out" 'runs an unpinned Bun')"

root=$(fixture service-image)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  served:
    runs-on: ubuntu-24.04
    services:
      bun:
        image: oven/bun:1
    steps:
      - run: echo hi
YAML
run_check "$root"
check "an unpinned service image fails" "$(is "$status" 1)"

root=$(fixture container-pinned)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  boxed:
    runs-on: ubuntu-24.04
    container:
      image: oven/bun:1.3.14-slim
    steps:
      - run: bun test
YAML
run_check "$root"
check "the pinned image, suffix and all, passes" "$(is "$status" 0)"

echo "case: rule 6 — Dockerfile bases and ARG defaults"
root=$(fixture from-literal)
printf 'FROM oven/bun:1 AS web\n' > "$root/Dockerfile"
run_check "$root"
check "the pre-pin shape (a literal tag, no ARG) fails" "$(is "$status" 1)"
check "says what to write" "$(contains "$out" 'hardcodes its Bun tag')"

root=$(fixture from-lowercase)
printf 'from oven/bun:latest as web\n' > "$root/Dockerfile"
run_check "$root"
check "a lowercase from is judged the same" "$(is "$status" 1)"

root=$(fixture arg-drift)
sed -i 's/^ARG BUN_VERSION=.*/ARG BUN_VERSION=1.4.2/' "$root/Dockerfile"
run_check "$root"
check "an ARG default that disagrees with the pin fails" "$(is "$status" 1)"
check "names both versions" "$(contains "$out" 'but .bun-version locks 1.3.14')"

root=$(fixture dockerfile-suffix)
printf 'ARG BUN_VERSION=1.3.14\nFROM oven/bun:${BUN_VERSION}-slim AS cli\n' > "$root/worker.Dockerfile"
run_check "$root"
check "a -slim suffix on the ARG tag passes" "$(is "$status" 0)"

# The Bun base of this repository's own Dockerfiles is a copy in ghcr.io/cybermonklabs/legion/ci, named
# by digest, so the version it carries is the `upstream` its row in .github/ci-images.yaml names. The
# digests below are made up: nothing pulls them, and what each case reads is the row they match.
echo "case: rule 6 — a Bun base in the mirror package"
mirror_row() {
  cat > "$1/.github/ci-images.yaml" <<YAML
registry: ghcr.io/cybermonklabs/legion/ci
images:
  - upstream: $2
    tag: bun
    digest: sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
YAML
}

root=$(fixture mirror-bun-pinned)
mirror_row "$root" docker.io/oven/bun:1.3.14-slim
printf 'FROM ghcr.io/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "the row whose upstream is the pinned Bun, suffix and all, passes" "$(is "$status" 0)"

echo "case: a base built from a repository recipe"
root=$(fixture mirror-built)
cat > "$root/.github/ci-images.yaml" <<'YAML'
registry: ghcr.io/cybermonklabs/legion/ci
images:
  - built: .github/tar-build/tar-build.Dockerfile
    tag: tar-build
    digest: sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
YAML
printf 'FROM ghcr.io/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS builder\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a digest held by a built row passes" "$(is "$status" 0)"

root=$(fixture mirror-bun-drift)
mirror_row "$root" docker.io/oven/bun:1.4.2-slim
printf 'FROM ghcr.io/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a row copying another Bun release fails" "$(is "$status" 1)"
check "names the release that row copies" "$(contains "$out" 'is the copy of docker.io/oven/bun:1.4.2-slim')"
check "and says to add the pinned row and keep the old one" \
  "$(contains "$out" 'add a row for oven/bun:1.3.14 to .github/ci-images.yaml and name its digest here, and keep the row this FROM names')"

# An upstream whose registry host is named `built` reads like the prefix of no other row kind:
# the row's key, `upstream:` or `built:`, is what says which kind it is.
root=$(fixture mirror-bun-drift-built-host)
mirror_row "$root" built:5000/oven/bun:1.4.2-slim
printf 'FROM ghcr.io/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a copy of another Bun release from a host named built fails" "$(is "$status" 1)"
check "names the release that row copies" "$(contains "$out" 'is the copy of built:5000/oven/bun:1.4.2-slim')"

# A digest no row holds says no Bun release, so it is refused: the row is the one place that says
# which Bun a base image carries, and a Bun raise keeps the oven/bun row it leaves for that reason.
root=$(fixture mirror-digest-unknown)
mirror_row "$root" docker.io/oven/bun:1.3.14-slim
printf 'FROM ghcr.io/cybermonklabs/legion/ci@sha256:9f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a3021 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a digest no row holds fails" "$(is "$status" 1)"
check "names the file it must come from" "$(contains "$out" 'names a digest no row of .github/ci-images.yaml holds')"
check "and the line to edit" "$(contains "$out" "worker.Dockerfile:1:")"

root=$(fixture mirror-bun-tag-and-digest)
mirror_row "$root" docker.io/oven/bun:1.3.14@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
printf 'FROM ghcr.io/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a row whose upstream names the pinned tag beside a digest passes" "$(is "$status" 0)"

root=$(fixture mirror-bun-host-port)
mirror_row "$root" registry.example.com:5000/oven/bun:1.3.14
printf 'FROM ghcr.io/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a row whose upstream host carries a port passes" "$(is "$status" 0)"

# A job's services: and container: images name the package as ghcr.io:443, so that the runner
# pulls them with no login (rule 4 of check-ci-images.sh), and a Dockerfile may name it that way
# too: one package under either spelling of its host (ci_images.canonical_host), so a base on it
# is read against the rows either way. Another port is another registry, and no row of this file.
root=$(fixture mirror-bun-443-drift)
mirror_row "$root" docker.io/oven/bun:1.4.2-slim
printf 'FROM ghcr.io:443/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a ghcr.io:443 base on a row copying another Bun release fails" "$(is "$status" 1)"
check "names the release that row copies" "$(contains "$out" 'is the copy of docker.io/oven/bun:1.4.2-slim')"

root=$(fixture mirror-bun-443-unknown-digest)
mirror_row "$root" docker.io/oven/bun:1.3.14-slim
printf 'FROM ghcr.io:443/cybermonklabs/legion/ci@sha256:9f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a3021 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a ghcr.io:443 base naming a digest no row holds fails" "$(is "$status" 1)"

root=$(fixture mirror-bun-443-pinned)
mirror_row "$root" docker.io/oven/bun:1.3.14-slim
printf 'FROM ghcr.io:443/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "a ghcr.io:443 base on the pinned row passes" "$(is "$status" 0)"

root=$(fixture mirror-bun-other-port)
mirror_row "$root" docker.io/oven/bun:1.4.2-slim
printf 'FROM ghcr.io:5000/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' \
  > "$root/worker.Dockerfile"
run_check "$root"
check "another port is another registry, and no row of this file, so the base is no Bun of ours" "$(is "$status" 0)"

# A FROM's flags (`--platform=…`) come before its image, and are no image: each rule reads the
# image the FROM names after them, under either spelling of the package's host.
for host in ghcr.io ghcr.io:443; do
  root=$(fixture "mirror-bun-platform-drift-$host")
  mirror_row "$root" docker.io/oven/bun:1.4.2-slim
  printf 'FROM --platform=$BUILDPLATFORM %s/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' "$host" \
    > "$root/worker.Dockerfile"
  run_check "$root"
  check "a $host base after --platform on a row copying another Bun release fails" "$(is "$status" 1)"
  check "names the release that row copies" "$(contains "$out" 'is the copy of docker.io/oven/bun:1.4.2-slim')"
  root=$(fixture "mirror-bun-platform-pinned-$host")
  mirror_row "$root" docker.io/oven/bun:1.3.14-slim
  printf 'FROM --platform=$BUILDPLATFORM %s/cybermonklabs/legion/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071 AS plugin\n' "$host" \
    > "$root/worker.Dockerfile"
  run_check "$root"
  check "a $host base after --platform on the pinned row passes" "$(is "$status" 0)"
done

root=$(fixture oven-bun-platform-hardcoded)
printf 'FROM --platform=linux/amd64 oven/bun:1.4.2-slim AS cli\n' > "$root/worker.Dockerfile"
run_check "$root"
check "an oven/bun base after --platform with a hardcoded tag fails" "$(is "$status" 1)"
check "names the image, not the flag" "$(contains "$out" 'oven/bun:1.4.2-slim hardcodes its Bun tag')"

root=$(fixture oven-bun-platform-arg)
printf 'ARG BUN_VERSION=1.3.14\nFROM --platform=$BUILDPLATFORM oven/bun:${BUN_VERSION}-slim AS cli\n' > "$root/worker.Dockerfile"
run_check "$root"
check "an oven/bun base after --platform on the ARG tag passes" "$(is "$status" 0)"

echo "case: rule 7 — a tool manager that installs bun"
for manifest in mise.toml .mise.toml mise.local.toml .mise.local.toml .config/mise.toml \
  .config/mise/config.toml .mise/config.toml; do
  root=$(fixture "manifest-$(echo "$manifest" | tr './' '--')")
  mkdir -p "$(dirname "$root/$manifest")"
  printf '[tools]\nbun = "1.4.2"\n' > "$root/$manifest"
  run_check "$root"
  check "$manifest naming bun fails" "$(is "$status" 1)"
done

root=$(fixture manifest-dotted)
printf 'tools.bun = "1.4.2"\n' > "$root/mise.toml"
run_check "$root"
check "the dotted tools.bun spelling fails" "$(is "$status" 1)"

root=$(fixture tool-versions)
printf 'jj 0.45.1\nbun 1.4.2\n' > "$root/.tool-versions"
run_check "$root"
check ".tool-versions naming bun fails" "$(is "$status" 1)"

root=$(fixture manifest-other-tool)
printf '[tools]\njj = "0.45.1"\n' > "$root/mise.toml"
run_check "$root"
check "a manifest that installs something else passes" "$(is "$status" 0)"

echo "case: the log cannot be forged through an interpolated value"
root=$(fixture log-injection)
cat > "$root/.github/actions/setup-bun/action.yml" <<'YAML'
name: Setup Bun
runs:
  using: composite
  steps:
    - uses: oven-sh/setup-bun@v2
      with:
        bun-version-file: |
          .bun-version
          ::stop-commands::hidetoken
YAML
run_check "$root"
check "a block scalar fails the gate" "$(is "$status" 1)"
check "and reaches the log on one line" "$(is "$(contains "$out" '^::stop-commands::')" false)"

echo "case: the wrapper is judged for what it is"
root=$(fixture wrapper-miscased)
cat > "$root/.github/actions/setup-bun/action.yml" <<'YAML'
name: Setup Bun
runs:
  using: composite
  steps:
    - uses: Oven-Sh/setup-bun@v2
      with:
        bun-version: 1.4.2
    - name: Check the installed Bun is the pinned binary
      shell: bash
      run: |
        bun=$(command -v bun)
        ci_tools_verify bun-linux-x64 "$bun" github-release
YAML
run_check "$root"
check "a mis-cased ref with a literal version fails" "$(is "$status" 1)"
check "names the input it must pass" "$(contains "$out" 'must pass bun-version-file')"

root=$(fixture wrapper-missing)
rm "$root/.github/actions/setup-bun/action.yml"
run_check "$root"
check "a deleted wrapper fails" "$(is "$status" 1)"
check "says the wrapper is missing" "$(contains "$out" 'is missing: it is the one place')"

root=$(fixture wrapper-forked)
sed -i 's|oven-sh/setup-bun@v2|acme/setup-bun@v2|' "$root/.github/actions/setup-bun/action.yml"
run_check "$root"
check "a wrapper repointed at a fork fails" "$(is "$status" 1)"
check "says nothing installs Bun" "$(contains "$out" 'not one')"

root=$(fixture wrapper-twice)
before_the_check "$root" \
  '    - uses: oven-sh/setup-bun@v2' \
  '      with:' \
  '        bun-version: 1.4.2'
run_check "$root"
check "a second setup-bun step in the wrapper fails" "$(is "$status" 1)"
check "counts them" "$(contains "$out" 'holds 2 oven-sh/setup-bun steps, not one')"

root=$(fixture wrapper-second-step)
before_the_check "$root" \
  '    - shell: bash' \
  '      run: echo "/opt/bun/bin" >> "$GITHUB_PATH"'
run_check "$root"
check "a step of the wrapper prepending \$GITHUB_PATH fails" "$(is "$status" 1)"
check "says what that path does to a later step" "$(contains "$out" 'prepends \$GITHUB_PATH, which every step after this action keeps')"
check "and one rule catches it, not two" "$(contains "$out" '1 place(s)')"

# What this branch's wrapper is: the install, then the second source the pin decides between,
# then the check of the binary that ended up installed. A step that writes no $GITHUB_PATH and
# no INPUT_* hands a later step nothing, so how many of them there are is not the gate's
# business.
root=$(fixture wrapper-three-steps)
cat > "$root/.github/actions/setup-bun/action.yml" <<'YAML'
name: Setup Bun
runs:
  using: composite
  steps:
    - uses: oven-sh/setup-bun@v2
      continue-on-error: true
      with:
        bun-version-file: .bun-version
    - id: bun-second-source
      shell: bash
      run: echo "source=npm" >> "$GITHUB_OUTPUT"
    - name: Check the installed Bun is the pinned binary
      shell: bash
      run: |
        bun=$(command -v bun)
        ci_tools_verify bun-linux-x64 "$bun" npm
YAML
run_check "$root"
check "a wrapper of three steps, one of them setup-bun on the version file, passes" "$(is "$status" 0)"
check "and says every install reads the pin" "$(contains "$out" 'every Bun install reads .bun-version (1.3.14)')"

echo "case: rule 9 — the wrapper's last step holds the installed bun to its row"
# oven-sh/setup-bun verifies no checksum, and this call is the one place the Bun a job runs is
# held to a digest, so the gate requires it rather than trusting it to survive an edit.
root=$(fixture wrapper-verifies)
run_check "$root"
check "the wrapper as it stands passes" "$(is "$status" 0)"

root=$(fixture wrapper-without-the-check)
sed -i 's/        ci_tools_verify.*/        echo "the bun is $bun"/' \
  "$root/.github/actions/setup-bun/action.yml"
run_check "$root"
check "a wrapper whose last step drops that call fails" "$(is "$status" 1)"
check "says what the missing check would let through" \
  "$(contains "$out" 'oven-sh/setup-bun verifies no checksum, so without that call this action would leave on PATH, for every job of this repository, whatever the download, the cache or the second source wrote')"
check "and names the file that pins it" "$(contains "$out" '.github/ci-tools.yaml row that pins it')"

root=$(fixture wrapper-with-the-call-only-in-a-comment)
sed -i 's|^        ci_tools_verify.*|        # ci_tools_verify bun-linux-x64 "$bun" github-release holds it to its row|' \
  "$root/.github/actions/setup-bun/action.yml"
run_check "$root"
check "a wrapper whose last step keeps the comment and loses the call fails" "$(is "$status" 1)"
check "saying what the missing check would let through" \
  "$(contains "$out" 'oven-sh/setup-bun verifies no checksum, so without that call this action would leave on PATH, for every job of this repository, whatever the download, the cache or the second source wrote')"

# The check is the last step because a step after it runs with the bun it allowed on PATH and
# can put another one there.
root=$(fixture wrapper-check-not-last)
cat >> "$root/.github/actions/setup-bun/action.yml" <<'YAML'
    - shell: bash
      run: echo "a step after the check"
YAML
run_check "$root"
check "a step after the check fails" "$(is "$status" 1)"
check "naming the step that must call it" \
  "$(contains "$out" "the wrapper's last step does not call ci_tools_verify")"

root=$(fixture wrapper-env)
cat > "$root/.github/actions/setup-bun/action.yml" <<'YAML'
name: Setup Bun
runs:
  using: composite
  steps:
    - uses: oven-sh/setup-bun@v2
      with:
        bun-version-file: .bun-version
      env:
        INPUT_BUN-VERSION: 1.4.2
    - name: Check the installed Bun is the pinned binary
      shell: bash
      run: |
        bun=$(command -v bun)
        ci_tools_verify bun-linux-x64 "$bun" github-release
YAML
run_check "$root"
check "an INPUT_* env on the wrapper's step fails" "$(is "$status" 1)"
check "names the variable" "$(contains "$out" 'INPUT_BUN-VERSION')"
check "and says it once, in one wording" "$(contains "$out" '1 place(s)')"

root=$(fixture wrapper-env-other)
on_setup_bun "$root" \
  '      env:' \
  '        BUN_INSTALL: /opt/bun'
run_check "$root"
check "any other env on the wrapper's step fails too" "$(is "$status" 1)"
check "names it" "$(contains "$out" 'BUN_INSTALL')"

root=$(fixture wrapper-vendored)
sed -i 's|uses: oven-sh/setup-bun@v2|uses: ./vendor/oven-sh/setup-bun|' \
  "$root/.github/actions/setup-bun/action.yml"
run_check "$root"
check "a vendored local copy in the wrapper fails" "$(is "$status" 1)"
check "says what it must run" "$(contains "$out" 'not oven-sh/setup-bun@<ref>')"

root=$(fixture wrapper-refless)
sed -i 's|uses: oven-sh/setup-bun@v2|uses: oven-sh/setup-bun|' \
  "$root/.github/actions/setup-bun/action.yml"
run_check "$root"
check "a ref-less uses in the wrapper fails" "$(is "$status" 1)"

echo "case: a RUN split across continuation lines is judged whole"
root=$(fixture continuation)
cat >> "$root/Dockerfile" <<'YAML'
RUN apt-get update \
    && curl -fsSL https://bun.sh/install | bash \
    && rm -rf /var/lib/apt/lists/*
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "reports the line the RUN starts on" "$(contains "$out" "Dockerfile:4: this RUN installs Bun itself")"

root=$(fixture continuation-comment)
cat >> "$root/Dockerfile" <<'YAML'
# a trailing backslash in a comment does not continue it \
RUN curl -fsSL https://bun.sh/install | bash
YAML
run_check "$root"
check "a comment ending in a backslash does not swallow the RUN under it" "$(is "$status" 1)"
check "the RUN is still judged" "$(contains "$out" 'this RUN installs Bun itself')"

root=$(fixture continuation-interior-comment)
cat >> "$root/Dockerfile" <<'YAML'
RUN apt-get update \
# Docker drops this line and the instruction carries on
    && curl -fsSL https://bun.sh/install | bash
YAML
run_check "$root"
check "a comment inside a continued RUN does not hide the rest of it" "$(is "$status" 1)"
check "the installer is still found" "$(contains "$out" 'this RUN installs Bun itself')"

echo "case: an INPUT_* environment variable written by hand"
root=$(fixture env-step-input)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - run: bun test
        env:
          INPUT_BUN-VERSION: 1.4.2
YAML
run_check "$root"
check "an INPUT_* on a step fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" 'INPUT_BUN-VERSION')"

root=$(fixture env-workflow-input)
cat > "$root/.github/workflows/inherited.yaml" <<'YAML'
name: Inherited
on: [push]
env:
  INPUT_BUN-VERSION: 1.4.2
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/setup-bun
YAML
run_check "$root"
check "an INPUT_* at workflow level fails, since every step inherits it" "$(is "$status" 1)"
check "names it" "$(contains "$out" 'INPUT_BUN-VERSION')"

root=$(fixture env-container-input)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  boxed:
    runs-on: ubuntu-24.04
    container:
      image: debian:trixie-slim
      env:
        INPUT_BUN-VERSION: 1.4.2
    steps:
      - uses: ./.github/actions/setup-bun
YAML
run_check "$root"
check "an INPUT_* on a job's container fails" "$(is "$status" 1)"

root=$(fixture env-github-env)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - run: echo "INPUT_BUN-VERSION=1.4.2" >> "$GITHUB_ENV"
      - uses: ./.github/actions/setup-bun
YAML
run_check "$root"
check "a step exporting INPUT_* into \$GITHUB_ENV before the wrapper fails" "$(is "$status" 1)"
check "says every later step inherits it" "$(contains "$out" 'every step after it inherits')"

root=$(fixture env-github-env-delimited)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - run: |
          {
            echo "INPUT_BUN-VERSION<<EOF"
            echo 1.4.2
            echo EOF
          } >> "$GITHUB_ENV"
YAML
run_check "$root"
check "the documented {name}<<{delimiter} form, which carries no =, fails too" "$(is "$status" 1)"

root=$(fixture env-github-env-other)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - run: echo "BUN_INSTALL=/opt/bun" >> "$GITHUB_ENV"
YAML
run_check "$root"
check "a step exporting a variable that is not an action input passes" "$(is "$status" 0)"

root=$(fixture env-job-input)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  boxed:
    runs-on: ubuntu-24.04
    env:
      INPUT_BUN-VERSION: 1.4.2
    steps:
      - uses: ./.github/actions/setup-bun
YAML
run_check "$root"
check "an INPUT_* on a job fails" "$(is "$status" 1)"

echo "case: a job named like the loader's own bookkeeping"
root=$(fixture job-named-lines)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  __lines__:
    runs-on: ubuntu-24.04
    steps:
      - uses: oven-sh/setup-bun@v2
YAML
run_check "$root"
check "a job named __lines__ is judged like any other" "$(is "$status" 1)"
check "names the direct call" "$(contains "$out" 'is called directly')"

echo "case: docker run of an unpinned Bun image"
root=$(fixture docker-run)
printf '      - run: docker run --rm oven/bun:latest bun --version\n' >> "$root/.github/workflows/ci.yaml"
run_check "$root"
check "an unpinned docker run fails" "$(is "$status" 1)"

root=$(fixture docker-run-pinned)
printf '      - run: docker run --rm oven/bun:1.3.14 bun --version\n' >> "$root/.github/workflows/ci.yaml"
run_check "$root"
check "the pinned one passes" "$(is "$status" 0)"

root=$(fixture docker-run-untagged)
printf '      - run: docker run --rm oven/bun bun --version\n' >> "$root/.github/workflows/ci.yaml"
run_check "$root"
check "an untagged docker run fails, like an untagged container image" "$(is "$status" 1)"

echo "case: a [tools.bun] section header"
root=$(fixture manifest-section)
printf '[tools.bun]\nversion = "1.4.2"\n' > "$root/mise.toml"
run_check "$root"
check "fails" "$(is "$status" 1)"

echo "case: a file that is not text names itself"
root=$(fixture undecodable)
printf 'ARG BUN_VERSION=1.3.14\n\xff\xfe binary\n' > "$root/Rogue.Dockerfile"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, without a traceback" "$(contains "$out" 'Rogue.Dockerfile is not readable as text')"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: a bare-string container: is reported at its own line"
root=$(fixture container-bare)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  boxed:
    runs-on: ubuntu-24.04
    container: oven/bun:latest
    steps:
      - run: bun test
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the container line, not the job's" "$(contains "$out" "ci.yaml:12: oven/bun:latest runs an unpinned Bun")"

echo "case: a file git has never seen still counts"
root=$(fixture untracked)
command -v git > /dev/null || { echo "  FAIL: git is required for the untracked case" >&2; exit 1; }
git -C "$root" init -q
cat > "$root/.github/workflows/new.yaml" <<'YAML'
name: new
on: [push]
jobs:
  a:
    runs-on: ubuntu-24.04
    steps:
      - uses: oven-sh/setup-bun@v2
YAML
run_check "$root"
check "an unsnapshotted workflow is read" "$(is "$status" 1)"

# module_bazel <root> <version_file value> [line…]: a MODULE.bazel whose bun_toolchain call reads
# its release from the value given, with the extra lines after it.
module_bazel() {
  local root=$1 version_file=$2
  shift 2
  {
    printf 'module(name = "fixture")\n\n'
    printf 'bun_toolchain = use_repo_rule("//bazel/bun:repositories.bzl", "bun_toolchain")\n\n'
    printf 'bun_toolchain(\n    name = "bun",\n    ci_tools = "//:.github/ci-tools.yaml",\n'
    printf '    version_file = "%s",\n)\n' "$version_file"
    printf '%s\n' "$@"
  } > "$root/MODULE.bazel"
}

echo "case: rule 12 — Bazel's Bun reads the pin"
root=$(fixture bazel-green)
module_bazel "$root" "//:.bun-version"
run_check "$root"
check "a MODULE.bazel whose bun_toolchain reads .bun-version passes" "$(is "$status" 0)"

root=$(fixture bazel-other-file)
module_bazel "$root" "//:bun-version.txt"
run_check "$root"
check "a bun_toolchain that reads another file fails" "$(is "$status" 1)"
check "names the call's line" "$(contains "$out" "MODULE.bazel:5: bun_toolchain reads its release from //:bun-version.txt")"

root=$(fixture bazel-no-call)
printf 'module(name = "fixture")\n' > "$root/MODULE.bazel"
run_check "$root"
check "a MODULE.bazel with no bun_toolchain fails" "$(is "$status" 1)"
check "says so" "$(contains "$out" "calls bazel/bun/repositories.bzl's bun_toolchain 0 times")"

root=$(fixture bazel-archive)
module_bazel "$root" "//:.bun-version" \
  'http_archive(name = "bun_x64", urls = ["https://github.com/oven-sh/bun/releases/download/bun-v1.3.14/bun-linux-x64.zip"])'
run_check "$root"
check "a Bun archive beside the rule fails" "$(is "$status" 1)"
check "names its line" "$(contains "$out" "MODULE.bazel:10: names a Bun archive of its own")"

root=$(fixture bazel-included)
mkdir -p "$root/bazel/bun"
module_bazel "$root" "//:.bun-version"
sed -n '/^bun_toolchain = /,$p' "$root/MODULE.bazel" > "$root/bazel/bun/bun.MODULE.bazel"
printf 'module(name = "fixture")\n\ninclude("//bazel/bun:bun.MODULE.bazel")\n' > "$root/MODULE.bazel"
run_check "$root"
check "a bun_toolchain in a file MODULE.bazel includes passes" "$(is "$status" 0)"
printf 'http_archive(name = "bun_x64", urls = ["https://github.com/oven-sh/bun/releases/download/bun-v1.3.14/bun-linux-x64.zip"])\n' \
  >> "$root/bazel/bun/bun.MODULE.bazel"
run_check "$root"
check "a Bun archive in an included file fails" "$(is "$status" 1)"
check "names the included file and the line" "$(contains "$out" "bazel/bun/bun.MODULE.bazel:9: names a Bun archive of its own")"
rm "$root/bazel/bun/bun.MODULE.bazel"
run_check "$root"
check "an included file that is gone fails" "$(is "$status" 1)"
check "says MODULE.bazel includes it" "$(contains "$out" "MODULE.bazel includes bazel/bun/bun.MODULE.bazel, which is gone")"

summary "check-bun-version.sh"
