#!/usr/bin/env bash
# Tests for `mirror-ci-images.sh`: it copies the rows the package does not hold, it copies no row
# the package already holds, it asks for the row's digest and never an upstream tag, a run whose
# package holds every row reads nothing outside that package, it refuses a library/golang row —
# held or being copied — whose image carries another Go than the row's tag names, it reads which
# repository a row names as .github/scripts/ci_images.py does, it copies nothing and reads no
# registry for a row this repository builds rather than copies, and it fails naming the row when
# a copy lands at another digest. Its
# `pin-built` command moves a built row and every pin of it onto the image main published from
# the tree's recipe, and only after that image's label and its attestation say so.
#
# NO CASE REACHES THE NETWORK. Every case puts a stand-in `crane` first on PATH, which reads and
# writes a stand-in registry under $CRANE_STATE: `tags` is one `<reference>\t<digest>` line per
# tag `crane digest` can read, `upstreams` is one `<reference>\t<digest>` line per reference a
# copy can read, `configs` is one `<reference>\t<GOLANG_VERSION>` line per reference
# `crane config` can read, `config-labels` is one `<reference>\t<label>` line per reference whose
# config carries a legion.browser-image.source-sha256 label, `package` is one digest per line,
# `copied` is one reference per line the stand-in copied, and `references` is every reference the
# stand-in was asked for, in the order it was asked, which is what a case reads to say where a run
# went. A stand-in `gh` beside it answers `repo view` and `attestation verify`: `attested` is one
# `<subject>\t<certificate identity>` line per attestation it holds, and `gh-calls` is every call
# it was given. The cases before the
# last build a miniature repository under a temporary directory and symlink the real script, and
# the reference grammar it reads a row with (ci_images.py), into it, so the script under test is
# the file CI runs: it resolves its root from its own path (`cd "$(dirname "$0")/../.."`), which
# the symlink puts at the fixture root.
#
# The last case is the ordering ci.yaml's changes and shard jobs keep: the package mode of
# check-ci-images.sh reads which rows the package holds, so the copy for this change must run
# before it. It runs both scripts over the repository's own .github/ci-images.yaml, against a
# stand-in package that holds every row but one, and drives the gate through its documented
# CI_IMAGES_MANIFEST_HEAD seam.
#
# Run from anywhere: .github/scripts/mirror-ci-images.test.sh
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
mirror_script="$script_dir/mirror-ci-images.sh"
gate_script="$script_dir/check-ci-images.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The digests the fixtures use. Made up: nothing is pulled, and what each case reads is the row
# they match.
NATS=sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
BUN=sha256:1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
GOLANG=sha256:3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
OTHER=sha256:9f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a3021
BROWSER=sha256:60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
BROWSER_NEXT=sha256:8293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f9
REGISTRY=ghcr.io/cybermonklabs/legion/ci

# The stand-in crane: `digest` prints what the registry's tag points at, and exits 1 where it
# points at nothing, as crane does for a tag the registry does not hold. `copy` reads the
# upstream's digest and writes it under the tag, so a copy lands where `upstreams` says.
# `config` prints an image config of the shape library/golang's own build writes, carrying the
# Go version `configs` gives that reference, or a config whose labels carry the recipe sha256
# `config-labels` gives it. Every reference it is asked for, whichever subcommand asks, it
# appends to `references`: that file is what a case reads to say which registries a run went to,
# and a real crane would reach the network for each line of it.
mkdir -p "$work/bin"
cat > "$work/bin/crane" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
state=${CRANE_STATE:?CRANE_STATE names the stand-in registry}
case "${1:-}" in
  digest)
    printf '%s\n' "$2" >> "$state/references"
    awk -F'\t' -v reference="$2" '$1 == reference { digest = $2 } END { if (digest == "") exit 1; print digest }' \
      "$state/tags"
    ;;
  copy)
    printf '%s\n%s\n' "$2" "$3" >> "$state/references"
    digest=$(awk -F'\t' -v upstream="$2" '$1 == upstream { print $2 }' "$state/upstreams")
    if [ -z "$digest" ]; then
      echo "crane: $2 is in no upstream of this test" >&2
      exit 1
    fi
    printf '%s\t%s\n' "$3" "$digest" >> "$state/tags"
    printf '%s\n' "$digest" >> "$state/package"
    printf '%s\n' "$2" >> "$state/copied"
    ;;
  config)
    # `crane config --platform <platform> <reference>`, the call the script makes. The platform
    # is read here so that a call without it fails this stand-in rather than passing unseen.
    shift
    if [ "${1:-}" != "--platform" ]; then
      echo "crane: this test's stand-in reads config with --platform, not ${1:-nothing}" >&2
      exit 1
    fi
    platform=${2:?a platform is required}
    shift 2
    # The reference comes last, after the platform the branch above read off the front.
    printf '%s\n' "${1:-}" >> "$state/references"
    version=$(awk -F'\t' -v reference="${1:-}" '$1 == reference { print $2 }' "$state/configs")
    label=$(awk -F'\t' -v reference="${1:-}" '$1 == reference { print $2 }' "$state/config-labels" 2>/dev/null || true)
    platform_label=$(awk -F'\t' -v reference="${1:-}" -v platform="$platform" \
      '$1 == reference && $2 == platform { print $3 "\t" $4 }' "$state/config-platform-labels" 2>/dev/null || true)
    if [ -n "$platform_label" ]; then
      IFS=$'\t' read -r name value <<<"$platform_label"
      printf '{"architecture":"%s","os":"linux","config":{"Labels":{"%s":"%s"}}}\n' \
        "${platform#*/}" "$name" "$value"
      exit 0
    fi
    if [ -n "$label" ]; then
      printf '{"architecture":"amd64","os":"linux","config":{"Labels":{"legion.browser-image.source-sha256":"%s"}}}\n' \
        "$label"
    elif [ -n "$version" ]; then
      printf '{"architecture":"amd64","os":"linux","config":{"Env":["PATH=/usr/local/go/bin:/usr/local/bin:/bin","GOLANG_VERSION=%s","GOTOOLCHAIN=local","GOPATH=/go"]}}\n' \
        "$version"
    else
      echo "crane: ${1:-} is in no config of this test" >&2
      exit 1
    fi
    ;;
  *)
    echo "crane: this test's stand-in reads digest, copy and config, not ${1:-nothing}" >&2
    exit 1
    ;;
esac
SH
chmod +x "$work/bin/crane"

# The stand-in gh: `repo view` names the repository a checkout of this one would, and
# `attestation verify <subject> … --cert-identity <identity> …` passes only where `attested` holds
# that subject with that identity, as GitHub's own verification passes only an attestation whose
# certificate names the identity asked for. Every call is appended to `gh-calls`.
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
state=${CRANE_STATE:?CRANE_STATE names the stand-in registry}
printf '%s\n' "$*" >> "$state/gh-calls"
case "${1:-} ${2:-}" in
  "repo view")
    echo "cybermonklabs/legion"
    ;;
  "attestation verify")
    subject=${3:-}
    identity=
    shift 3
    while [ $# -gt 0 ]; do
      case "$1" in
        --cert-identity) identity=${2:-}; shift 2 ;;
        *) shift ;;
      esac
    done
    if grep -qxF -- "$subject"$'\t'"$identity" "$state/attested"; then
      echo "Verification succeeded!"
      exit 0
    fi
    echo "Error: no attestation of $subject has the certificate identity $identity" >&2
    exit 1
    ;;
  *)
    echo "gh: this test's stand-in reads repo view and attestation verify, not $*" >&2
    exit 1
    ;;
esac
SH
chmod +x "$work/bin/gh"

# The stand-in for check-ci-images.sh's package reads: 200 for a digest the stand-in package
# holds, 404 for one it does not, and after a 200 the legion.browser-image.source-sha256 label
# `labels` pairs with that digest. The label is not decoration: the gate's rule 10 reads it
# back out of a `built` row's image, and refuses a built row this stand-in answered a status
# alone for, since a status alone answers for the manifest and not for the label.
head_script="$work/head.sh"
cat > "$head_script" <<'SH'
#!/usr/bin/env bash
if ! grep -qxF -- "$1" "${CRANE_STATE:?}/package"; then
  echo 404
  exit 0
fi
label=$(awk -F'\t' -v digest="$1" '$1 == digest { print $2 }' "$CRANE_STATE/labels")
echo "200${label:+ $label}"
SH
chmod +x "$head_script"

# fixture <name>: a tree of two rows, with a stand-in registry that holds the first row's tag and
# not the second's, and that reads each row's digest reference. Echoes the fixture root. Each
# case names its own tree: two cases sharing a name would share a tree, so a repeated name is
# refused here rather than surfacing as the `ln -s` below failing.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/state"
  ln -s "$mirror_script" "$root/.github/scripts/mirror-ci-images.sh"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
  cp "$script_dir/browser-image.sh" "$root/.github/scripts/browser-image.sh"
  cat > "$root/.github/ci-images.yaml" <<YAML
registry: $REGISTRY

images:
  - upstream: docker.io/library/nats:2.10
    tag: nats-2.10-0a1b2c3d
    digest: $NATS
  - upstream: docker.io/oven/bun:1.3.14
    tag: bun-1.3.14-1b2c3d4e
    digest: $BUN
YAML
  printf '%s\t%s\n' "docker.io/library/nats:2.10@$NATS" "$NATS" > "$root/state/upstreams"
  printf '%s\t%s\n' "docker.io/oven/bun:1.3.14@$BUN" "$BUN" >> "$root/state/upstreams"
  printf '%s\t%s\n' "$REGISTRY:nats-2.10-0a1b2c3d" "$NATS" > "$root/state/tags"
  printf '%s\n' "$NATS" > "$root/state/package"
  : > "$root/state/configs"
  : > "$root/state/config-labels"
  : > "$root/state/attested"
  : > "$root/state/gh-calls"
  : > "$root/state/copied"
  : > "$root/state/references"
  echo "$root"
}

# golang_row <root> <version>: appends a library/golang row to that tree, which the package does
# not hold, with a stand-in registry that reads its digest reference and answers `crane config`
# with an image carrying Go <version>. The row's own upstream tag names 1.27.1, so any other
# <version> is an image whose bytes are another Go than its label claims. The config answers
# alike at the upstream and in the package: `crane copy` keeps the manifest digest, so one
# digest is one set of bytes wherever a run reads it, and a case that holds the row reads the
# second line.
golang_row() {
  local root=$1 version=$2
  cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/library/golang:1.27.1-alpine
    tag: golang-1.27.1-alpine-3d4e5f60
    digest: $GOLANG
YAML
  printf '%s\t%s\n' "docker.io/library/golang:1.27.1-alpine@$GOLANG" "$GOLANG" \
    >> "$root/state/upstreams"
  printf '%s\t%s\n' "docker.io/library/golang:1.27.1-alpine@$GOLANG" "$version" \
    >> "$root/state/configs"
  printf '%s\t%s\n' "$REGISTRY@$GOLANG" "$version" >> "$root/state/configs"
}

# browser_row <root>: appends the row this repository builds rather than copies, the image
# its main-only publisher pushes. The stand-in registry is given no tag and no
# upstream for it: a run that read either would be a run that reached a registry for a row
# nothing copies.
browser_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: .github/docker/browser.Dockerfile
    tag: browser-60718293
    digest: $BROWSER
YAML
}

# run_mirror <root> [arguments...]: runs the script with the stand-in crane and gh first on PATH.
# GITHUB_REPOSITORY is unset so pin-built reads the checkout's repository from gh.
# Sets out to the combined output and status to the exit code.
run_mirror() {
  local root=$1
  shift
  set +e
  out=$(env -u GITHUB_REPOSITORY PATH="$work/bin:$PATH" CRANE_STATE="$root/state" \
    "$root/.github/scripts/mirror-ci-images.sh" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: a row the package does not hold"
root=$(fixture copies-the-missing-row)
run_mirror "$root"
check "exits 0" "$(is "$status" 0)"
check "names the copy" "$(contains "$out" "copy   docker.io/oven/bun:1.3.14@$BUN -> $REGISTRY:bun-1.3.14-1b2c3d4e")"
check "and the digest it landed at" "$(contains "$out" "copied $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"
check "counts the row it held" \
  "$(contains "$out" '^1 row(s) already in the package, 1 copied, 0 built by this repository$')"
check "copied that row alone" "$(is "$(cat "$root/state/copied")" "docker.io/oven/bun:1.3.14@$BUN")"
check "and the package now holds its digest" "$(contains "$(cat "$root/state/package")" "$BUN")"
# An upstream tag floats, so a reference without a digest names other bytes on another day.
check "asked crane for no upstream tag" \
  "$(is "$(contains "$(cat "$root/state/references")" '^docker\.io/[a-z/]*:[^@]*$')" false)"

echo "case: a row the package already holds"
root=$(fixture copies-no-held-row)
printf '%s\t%s\n' "$REGISTRY:bun-1.3.14-1b2c3d4e" "$BUN" >> "$root/state/tags"
printf '%s\n' "$BUN" >> "$root/state/package"
run_mirror "$root"
check "exits 0" "$(is "$status" 0)"
check "holds both rows" "$(contains "$out" "held   $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"
check "copies nothing" "$(is "$(cat "$root/state/copied")" "")"
check "and says so" \
  "$(contains "$out" '^2 row(s) already in the package, 0 copied, 0 built by this repository$')"

echo "case: a row this repository builds, beside the rows it copies"
# A built row names the Dockerfile its registered workflow builds the image from.
# The main-only publisher pushes it: the copy path asks no registry about it.
# The rows beside it are copied as they always were, and the summary accounts for all three.
root=$(fixture builds-one-row)
browser_row "$root"
run_mirror "$root"
check "exits 0" "$(is "$status" 0)"
check "names the row it builds and the Dockerfile that builds it" \
  "$(contains "$out" "^built  $REGISTRY:browser-60718293 $BROWSER (\.github/docker/browser\.Dockerfile)$")"
check "copies the row the package lacks" \
  "$(contains "$out" "copied $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"
check "copies the built row nowhere" \
  "$(is "$(cat "$root/state/copied")" "docker.io/oven/bun:1.3.14@$BUN")"
check "counts every row" \
  "$(contains "$out" '^1 row(s) already in the package, 1 copied, 1 built by this repository$')"
check "and asks crane about it nowhere" \
  "$(is "$(contains "$(cat "$root/state/references")" 'browser')" false)"

echo "case: both registered built images are left to their publishers"
root=$(fixture builds-two-rows)
browser_row "$root"
cat >> "$root/.github/ci-images.yaml" <<'YAML'
  - built: .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
    tag: pgvector-textsearch-718293a4
    digest: sha256:718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8
YAML
run_mirror "$root"
check "exits 0 and accounts for both built rows" \
  "$(is "$status:$(contains "$out" '^1 row(s) already in the package, 1 copied, 2 built by this repository$')" 0:true)"
check "prints the pgvector-textsearch build source" \
  "$(contains "$out" 'built  .*pgvector-textsearch-718293a4 .*pgvector-textsearch.Dockerfile')"
check "copies only the upstream row" \
  "$(is "$(cat "$root/state/copied")" "docker.io/oven/bun:1.3.14@$BUN")"
check "reads no registry reference for either built row" \
  "$(is "$(contains "$(cat "$root/state/references")" 'browser\|pgvector-textsearch')" false)"

echo "case: a run whose package holds every row"
# The common run: the package holds each row, and nothing is copied. Every read it makes is a
# read of the package this repository publishes, the Go check included, which reads the row's
# digest there. A read of Docker Hub in this run would be a third-party fetch in a CI job on a
# run that copies nothing, which is what this package exists to end (sjawhar/legion#2512).
root=$(fixture holds-every-row)
golang_row "$root" 1.27.1
printf '%s\t%s\n' "$REGISTRY:bun-1.3.14-1b2c3d4e" "$BUN" >> "$root/state/tags"
printf '%s\t%s\n' "$REGISTRY:golang-1.27.1-alpine-3d4e5f60" "$GOLANG" >> "$root/state/tags"
printf '%s\n%s\n' "$BUN" "$GOLANG" >> "$root/state/package"
run_mirror "$root"
check "exits 0" "$(is "$status" 0)"
check "holds every row" \
  "$(contains "$out" '^3 row(s) already in the package, 0 copied, 0 built by this repository$')"
check "reads the Go of the package's own copy" \
  "$(contains "$out" "go     $REGISTRY@$GOLANG carries Go 1.27.1, the version its upstream tag names")"
check "copies nothing" "$(is "$(cat "$root/state/copied")" "")"
check "asks crane for no docker.io reference" \
  "$(is "$(contains "$(cat "$root/state/references")" '^docker\.io/')" false)"
check "and for no reference outside the package at all" \
  "$(is "$(grep -v "^${REGISTRY}[:@]" "$root/state/references" || true)" "")"

echo "case: a held library/golang row whose image carries another Go than its tag names"
# The row is labelled 1.27.1-alpine and its digest holds a Go 1.26.3 image. Every other gate
# reads that label and never the bytes. library/golang writes its own version into the image
# config, so this run reads it, and the package holds this row already: the read is of the
# package's own copy at the row's digest, which `crane copy` kept, so it is the same bytes the
# upstream holds under that digest.
root=$(fixture golang-config-disagrees)
golang_row "$root" 1.26.3
printf '%s\t%s\n' "$REGISTRY:golang-1.27.1-alpine-3d4e5f60" "$GOLANG" >> "$root/state/tags"
printf '%s\n' "$GOLANG" >> "$root/state/package"
run_mirror "$root"
check "fails" "$(is "$status" 1)"
check "names the reference it read and both versions" \
  "$(contains "$out" "$REGISTRY@$GOLANG carries Go 1.26.3, and this row's upstream tag names Go 1.27.1")"
check "says the label and the bytes disagree" "$(contains "$out" "The row's label and its bytes disagree")"
check "says which copy of those bytes it read" \
  "$(contains "$out" "That read named $REGISTRY@$GOLANG, which holds this row's digest")"
check "names the row's whole upstream tag in the remedy" \
  "$(contains "$out" "Write the digest docker.io/library/golang:1.27.1-alpine names now")"
check "read the package for it, and not Docker Hub" \
  "$(is "$(contains "$(cat "$root/state/references")" '^docker\.io/library/golang')" false)"
check "and copies no golang row" \
  "$(is "$(contains "$(cat "$root/state/copied")" "golang")" false)"

echo "case: a library/golang row being copied whose image carries another Go than its tag names"
# The package does not hold this row, so the check reads the upstream the copy below would read,
# and reads it first: bytes whose label is wrong never land in the package.
root=$(fixture golang-copy-disagrees)
golang_row "$root" 1.26.3
run_mirror "$root"
check "fails" "$(is "$status" 1)"
check "names the reference it read and both versions" \
  "$(contains "$out" "docker.io/library/golang:1.27.1-alpine@$GOLANG carries Go 1.26.3, and this row's upstream tag names Go 1.27.1")"
check "names the row's whole upstream tag in the remedy" \
  "$(contains "$out" "Write the digest docker.io/library/golang:1.27.1-alpine names now")"
check "and copies no golang row" \
  "$(is "$(contains "$(cat "$root/state/copied")" "golang")" false)"

echo "case: a library/golang row whose image carries the Go its tag names"
root=$(fixture golang-config-agrees)
golang_row "$root" 1.27.1
run_mirror "$root"
check "exits 0" "$(is "$status" 0)"
check "names the Go the row's bytes carry" \
  "$(contains "$out" "go     docker.io/library/golang:1.27.1-alpine@$GOLANG carries Go 1.27.1, the version its upstream tag names")"
check "and copies the row" "$(contains "$out" "copied $REGISTRY:golang-1.27.1-alpine-3d4e5f60 $GOLANG")"

echo "case: a library/golang row whose upstream names a host with a port"
root=$(fixture golang-host-with-port)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: registry.example.com:5000/library/golang:1.27.1-alpine
    tag: golang-1.27.1-alpine-3d4e5f60
    digest: $GOLANG
YAML
printf '%s\t%s\n' "registry.example.com:5000/library/golang:1.27.1-alpine@$GOLANG" "$GOLANG" \
  >> "$root/state/upstreams"
printf '%s\t%s\n' "registry.example.com:5000/library/golang:1.27.1-alpine@$GOLANG" "1.26.3" \
  >> "$root/state/configs"
run_mirror "$root"
check "fails" "$(is "$status" 1)"
check "names the reference it read and both versions" \
  "$(contains "$out" "registry.example.com:5000/library/golang:1.27.1-alpine@$GOLANG carries Go 1.26.3, and this row's upstream tag names Go 1.27.1")"
check "and copies no golang row" \
  "$(is "$(contains "$(cat "$root/state/copied")" "golang")" false)"

echo "case: a copy that lands at another digest"
root=$(fixture copy-lands-elsewhere)
printf '%s\t%s\n' "docker.io/oven/bun:1.3.14@$BUN" "$OTHER" > "$root/state/upstreams"
run_mirror "$root"
check "fails" "$(is "$status" 1)"
check "names the row and both digests" \
  "$(contains "$out" "$REGISTRY:bun-1.3.14-1b2c3d4e landed at $OTHER, and the row says $BUN")"
check "names the reference it copied" "$(contains "$out" "This copy read docker.io/oven/bun:1.3.14@$BUN")"

recipe() {
  (cd "$1" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 -c '
from ci_images import BUILD_WORKFLOW, recipe_sha256

print(recipe_sha256(".github/docker/browser.Dockerfile", BUILD_WORKFLOW))
')
}

pin_files=(
  .github/ci-images.yaml
  .github/workflows/dispatch-browser.yaml
  .github/scripts/dispatch-browser-target.sh
)

# pin_fixture <name>: a built row, its complete recipe, two YAML pins and the real shell
# consumer shape. The stand-in package holds the main-published recipe tag and matching label
# at BROWSER_NEXT, with the required main-publisher attestation.
# Each refusal case removes one of those conditions. Echoes the fixture root.
pin_fixture() {
  local root recipe
  root=$(fixture "$1")
  browser_row "$root"
  mkdir -p "$root/.github/docker" "$root/.github/workflows"
  printf 'FROM scratch\n' > "$root/.github/docker/browser.Dockerfile"
  printf 'name: Browser Image\non: [workflow_call]\n' > "$root/.github/workflows/browser-image.yaml"
  mkdir -p "$root/tools/bazelci/cmd/browser-inputs" "$root/tools/bazelci/pins"
  printf 'module example.invalid/tools\n\ngo 1.27.3\n' > "$root/tools/go.mod"
  printf 'package main\n' > "$root/tools/bazelci/cmd/browser-inputs/main.go"
  printf 'package pins\n' > "$root/tools/bazelci/pins/rows.go"
  printf 'pins:\n  - name: pgdg-key\n    url: https://example.invalid/key.asc\n    digest: key\n' \
    > "$root/.github/ci-tools.yaml"
  cat > "$root/.github/workflows/dispatch-browser.yaml" <<YAML
jobs:
  shard:
    container:
      image: $REGISTRY@$BROWSER
  alone:
    container:
      image: $REGISTRY@$BROWSER
YAML
  cat > "$root/.github/scripts/dispatch-browser-target.sh" <<SH
#!/usr/bin/env bash
docker run --name "\$container" --rm --init --ipc=host --network host \\
  --user "\$(id -u):\$(id -g)" --cpus 4 --memory 15g \\
  $REGISTRY@$BROWSER \\
  "\$@" &
wait "\$!"
SH
  recipe=$(recipe "$root")
  printf '%s\t%s\n' "$REGISTRY:browser-recipe-${recipe:0:12}" "$BROWSER_NEXT" >> "$root/state/tags"
  printf '%s\t%s\n' "$REGISTRY@$BROWSER_NEXT" "$recipe" >> "$root/state/config-labels"
  printf '%s\t%s\n' "oci://$REGISTRY@$BROWSER_NEXT" \
    "https://github.com/cybermonklabs/legion/.github/workflows/browser-image-publish.yaml@refs/heads/main" \
    >> "$root/state/attested"
  echo "$root"
}

pg_pin_fixture() {
  local root recipe digest
  root=$(pin_fixture "$1")
  mkdir -p "$root/.github/pgvector-textsearch"
  printf 'FROM scratch\n' > "$root/.github/pgvector-textsearch/pgvector-textsearch.Dockerfile"
  printf 'name: Build CI Image\non: [workflow_call]\n' > "$root/.github/workflows/ci-image-build.yaml"
  cat >> "$root/.github/ci-images.yaml" <<'YAML'
  - built: .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
    tag: pgvector-textsearch-718293a4
    digest: sha256:718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8
YAML
  printf 'test:ci --test_env=LEGION_SERVICE_IMAGES=postgres=%s@sha256:718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8\n' \
    "$REGISTRY" > "$root/.bazelrc"
  recipe=$(cd "$root" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 -c '
from ci_images import BUILT_WORKFLOW, recipe_sha256
print(recipe_sha256(".github/pgvector-textsearch/pgvector-textsearch.Dockerfile", BUILT_WORKFLOW))')
  digest=sha256:8293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f9
  printf '%s\t%s\n' "$REGISTRY:pgvector-textsearch-index" "$digest" >> "$root/state/tags"
  for platform in linux/amd64 linux/arm64; do
    printf '%s\t%s\t%s\t%s\n' "$REGISTRY@$digest" "$platform" \
      legion.pgvector-textsearch-image.source-sha256 "$recipe" >> "$root/state/config-platform-labels"
  done
  printf '%s\t%s\n' "oci://$REGISTRY@$digest" \
    "https://github.com/cybermonklabs/legion/.github/workflows/ci-image-build.yaml@refs/heads/main" \
    >> "$root/state/attested"
  echo "$root"
}

echo "case: pin-built checks and pins both platforms of the pgvector-textsearch image"
root=$(pg_pin_fixture pg-pin-moves)
run_mirror "$root" pin-built .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
check "exits 0" "$(is "$status" 0)"
check "updates the pgvector row's tag" \
  "$(contains "$(cat "$root/.github/ci-images.yaml")" 'tag: pgvector-textsearch-8293a4b5')"
check "updates the keyed service image too" \
  "$(contains "$(cat "$root/.bazelrc")" 'postgres=.*@sha256:8293a4b5')"
check "requires the multi-platform build's attestation on main" \
  "$(contains "$(cat "$root/state/gh-calls")" 'ci-image-build.yaml@refs/heads/main')"

root=$(pg_pin_fixture pg-pin-missing-arm64)
grep -v 'linux/arm64' "$root/state/config-platform-labels" > "$root/state/config-platform-labels.kept"
mv "$root/state/config-platform-labels.kept" "$root/state/config-platform-labels"
run_mirror "$root" pin-built .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
check "a missing arm64 config fails" "$(is "$status" 1)"
check "leaves the row and keyed service image unchanged" \
  "$(is "$(contains "$(cat "$root/.github/ci-images.yaml")" 'tag: pgvector-textsearch-718293a4'):$(contains "$(cat "$root/.bazelrc")" '@sha256:718293a4')" true:true)"


# run_pin <root>: snapshots the row and consumers before running the pin command.
run_pin() {
  local file
  for file in "${pin_files[@]}"; do
    cp "$1/$file" "$1/state/${file##*/}.before"
  done
  run_mirror "$1" pin-built .github/docker/browser.Dockerfile
}

# unchanged <root>: compares every byte of the row and both consumer fixtures with their snapshots.
unchanged() {
  local file
  for file in "${pin_files[@]}"; do
    if ! cmp -s "$1/$file" "$1/state/${file##*/}.before"; then
      echo false
      return
    fi
  done
  echo true
}

echo "case: pin-built moves the row and both container pins"
root=$(pin_fixture pin-moves)
recipe=$(recipe "$root")
run_pin "$root"
check "exits 0" "$(is "$status" 0)"
check "the row carries the new digest" "$(contains "$(cat "$root/.github/ci-images.yaml")" "^    digest: $BROWSER_NEXT\$")"
check "and the tag that digest gives it" "$(contains "$(cat "$root/.github/ci-images.yaml")" '^    tag: browser-8293a4b5$')"
check "both container pins name the new digest" \
  "$(is "$(grep -c "$REGISTRY@$BROWSER_NEXT\$" "$root/.github/workflows/dispatch-browser.yaml")" 2)"
check "and none names the old one" "$(is "$(contains "$(cat "$root/.github/workflows/dispatch-browser.yaml")" "$BROWSER")" false)"
check "the real shell-script consumer shape names the new digest" \
  "$(contains "$(cat "$root/.github/scripts/dispatch-browser-target.sh")" "$REGISTRY@$BROWSER_NEXT")"
check "and keeps no old shell pin" \
  "$(is "$(contains "$(cat "$root/.github/scripts/dispatch-browser-target.sh")" "$REGISTRY@$BROWSER")" false)"
check "names each file it changed" \
  "$(is "$(contains "$out" '^changed \.github/ci-images\.yaml$'):$(contains "$out" '^changed \.github/workflows/dispatch-browser\.yaml$')" true:true)"
check "read the recipe tag main's publisher writes" \
  "$(contains "$(cat "$root/state/references")" "^$REGISTRY:browser-recipe-${recipe:0:12}\$")"
check "and asked for the publisher's attestation on main" \
  "$(contains "$(cat "$root/state/gh-calls")" "^attestation verify oci://$REGISTRY@$BROWSER_NEXT --repo cybermonklabs/legion --cert-identity https://github.com/cybermonklabs/legion/\.github/workflows/browser-image-publish\.yaml@refs/heads/main --source-ref refs/heads/main --deny-self-hosted-runners\$")"
check "reports the changed shell-script consumer" \
  "$(contains "$out" '^changed \.github/scripts/dispatch-browser-target\.sh$')"

echo "case: pin-built matches a path-equivalent built row"
root=$(pin_fixture pin-path-equivalent)
sed -i 's|built: .github/docker/browser.Dockerfile|built: ./.github/docker/browser.Dockerfile|' \
  "$root/.github/ci-images.yaml"
run_pin "$root"
check "the path-equivalent row is pinned" "$(is "$status" 0)"
check "the shell consumer moves with it" \
  "$(contains "$(cat "$root/.github/scripts/dispatch-browser-target.sh")" "$REGISTRY@$BROWSER_NEXT")"

echo "case: pin-built refuses an unattested image"
# The tag and the label are what any writer of the package can set; the attestation's
# certificate names the workflow and the ref that made it, which only main's publisher has.
root=$(pin_fixture pin-unattested)
printf '%s\t%s\n' "oci://$REGISTRY@$BROWSER_NEXT" \
  "https://github.com/cybermonklabs/legion/.github/workflows/browser-image-publish.yaml@refs/pull/1/merge" \
  > "$root/state/attested"
run_pin "$root"
check "fails" "$(is "$status" 1)"
check "names the main-publisher identity it required" \
  "$(contains "$out" "github\.com/cybermonklabs/legion/\.github/workflows/browser-image-publish\.yaml@refs/heads/main")"
check "and changes no file" "$(unchanged "$root")"

echo "case: pin-built refuses a label of another recipe"
root=$(pin_fixture pin-other-recipe)
other=0000000000000000000000000000000000000000000000000000000000000000
printf '%s\t%s\n' "$REGISTRY@$BROWSER_NEXT" "$other" > "$root/state/config-labels"
run_pin "$root"
check "fails" "$(is "$status" 1)"
check "names the label it read" "$(contains "$out" "$other")"
check "and changes no file" "$(unchanged "$root")"

echo "case: pin-built with no recipe tag"
# main has not published this recipe yet: the pull request that changed it has not merged, or
# the publisher's run on that merge has not finished.
root=$(pin_fixture pin-no-tag)
grep -v 'browser-recipe-' "$root/state/tags" > "$root/state/tags.kept"
mv "$root/state/tags.kept" "$root/state/tags"
run_pin "$root"
check "fails" "$(is "$status" 1)"
check "names the tag it looked for" "$(contains "$out" "$REGISTRY:browser-recipe-[0-9a-f]\{12\}")"
check "and changes no file" "$(unchanged "$root")"
check "and asks gh nothing about it" "$(is "$(contains "$(cat "$root/state/gh-calls")" 'attestation')" false)"

echo "case: an argument the script does not take"
root=$(fixture unknown-argument)
set +e
out=$(PATH="$work/bin:$PATH" CRANE_STATE="$root/state" "$root/.github/scripts/mirror-ci-images.sh" pin 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"

echo "case: the gate's rule 9 before the copy, and after it"
# ci.yaml's changes job runs this script before a shard job runs the gate's package mode,
# because that mode reads which rows the package holds. Here the stand-in package holds every
# row of .github/ci-images.yaml but the last one this script copies.
state="$work/ordering"
mkdir -p "$state"
: > "$state/copied"
: > "$state/references"
held_back=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$repository/.github/scripts" \
  python3 - "$repository" "$state" <<'PY'
import os
import sys

import yaml

from ci_images import built_image, recipe_sha256

repository, state = sys.argv[1], sys.argv[2]
document = yaml.safe_load(open(f"{repository}/.github/ci-images.yaml"))
registry, rows = document["registry"], document["images"]
# The rows this script copies. A row carrying `built:` names a Dockerfile and no upstream:
# nothing copies it, and the stand-in package holds it from the start, as the real package
# holds it from the push that built it.
copied = [row for row in rows if "built" not in row]
held_back = copied[-1]
with open(f"{state}/upstreams", "w") as upstreams, open(f"{state}/configs", "w") as configs:
    for row in copied:
        # The reference the script reads for this row: its upstream without the digest it may
        # carry, at the row's digest. The copy asks for that string, and the Go check reads the
        # config of that same string.
        source = f"{row['upstream'].partition('@')[0]}@{row['digest']}"
        upstreams.write(f"{source}\t{row['digest']}\n")
        if "/golang:" in row["upstream"]:
            # The Go the row's upstream tag names, which a library/golang image declares as
            # GOLANG_VERSION. These bytes carry the Go their label claims, so the Go check
            # passes over the repository's own rows. One digest is one set of bytes, so the
            # package's copy answers as the upstream does: a held row is read there.
            carried = row["upstream"].partition("@")[0].rpartition(":")[2]
            go = carried.partition("-")[0]
            configs.write(f"{source}\t{go}\n")
            configs.write(f"{registry}@{row['digest']}\t{go}\n")
with open(f"{state}/tags", "w") as tags, open(f"{state}/package", "w") as package:
    for row in rows:
        if row is held_back:
            continue
        # A built row is in the package and under no tag this script writes.
        if "built" not in row:
            tags.write(f"{registry}:{row['tag']}\t{row['digest']}\n")
        package.write(f"{row['digest']}\n")
# The label the image of a `built` row carries: the sha256 of the build recipe that row's
# Dockerfile belongs to: its path, context, workflow, helper and preparation inputs.
# The workflow or native helper stamps that hash into the image.
# The gate's rule 10 reads it from the pinned digest.
# The stand-in head prints the label after the status.
# A status alone would answer for the manifest, not the label, and rule 10 refuses it.
# recipe_sha256 reads these paths from the repository root, where every reader runs.
# The gate and harness use the same recipe rule.
os.chdir(repository)
with open(f"{state}/labels", "w") as labels:
    for row in rows:
        if "built" in row:
            recipe = recipe_sha256(row["built"], built_image(row["built"]).workflow)
            labels.write(f"{row['digest']}\t{recipe}\n")
print(held_back["tag"])
PY
)

set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" CRANE_STATE="$state" "$gate_script" package 2>&1)
status=$?
set -e
check "the gate fails before the copy" "$(is "$status" 1)"
check "naming the row the package lacks" "$(contains "$out" "($held_back, the copy of")"
check "and the status it answered" "$(contains "$out" 'is not in the package: a manifest HEAD answered 404')"

set +e
out=$(PATH="$work/bin:$PATH" CRANE_STATE="$state" "$mirror_script" 2>&1)
status=$?
set -e
check "the copy runs" "$(is "$status" 0)"
check "and copies that one row" "$(contains "$out" "copied $REGISTRY:$held_back ")"

set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" CRANE_STATE="$state" "$gate_script" package 2>&1)
status=$?
set -e
check "the gate passes after the copy" "$(is "$status" 0)"
check "with every row in the package" "$(contains "$out" "holds .* row(s), .* of them in the package")"

summary "mirror-ci-images.sh"
