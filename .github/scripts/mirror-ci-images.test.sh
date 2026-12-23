#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
mirror_script="$script_dir/mirror-ci-images.sh"
gate_script="$script_dir/check-ci-images.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

NATS=sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
BUN=sha256:1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
GOLANG=sha256:3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
OTHER=sha256:9f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a3021
BROWSER=sha256:60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
REGISTRY=ghcr.io/cybermonklabs/legion/ci

BROWSER_DOCKERFILE=.github/docker/browser.Dockerfile
PGVECTOR_DOCKERFILE=.github/pgvector-textsearch/pgvector-textsearch.Dockerfile
TAR_DOCKERFILE=.github/tar-build/tar-build.Dockerfile
BUILT_WORKFLOW=.github/workflows/ci-image-build.yaml
PGVECTOR=sha256:718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8
TAR=sha256:8293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f9
BROWSER_NEXT=sha256:a4b5c6d7e8f90a1ba4b5c6d7e8f90a1ba4b5c6d7e8f90a1ba4b5c6d7e8f90a1b
PGVECTOR_NEXT=sha256:b5c6d7e8f90a1b2cb5c6d7e8f90a1b2cb5c6d7e8f90a1b2cb5c6d7e8f90a1b2c
TAR_NEXT=sha256:c6d7e8f90a1b2c3dc6d7e8f90a1b2c3dc6d7e8f90a1b2c3dc6d7e8f90a1b2c3d
declare -A RECIPE_LABEL=(
  ["$BROWSER_DOCKERFILE"]=legion.browser-image.source-sha256
  ["$PGVECTOR_DOCKERFILE"]=legion.pgvector-textsearch-image.source-sha256
  ["$TAR_DOCKERFILE"]=legion.tar-build-image.source-sha256
)
declare -A PLATFORMS=(
  ["$BROWSER_DOCKERFILE"]=linux/amd64
  ["$PGVECTOR_DOCKERFILE"]="linux/amd64 linux/arm64"
  ["$TAR_DOCKERFILE"]=linux/amd64
)
declare -A OLD_DIGEST=(
  ["$BROWSER_DOCKERFILE"]=$BROWSER
  ["$PGVECTOR_DOCKERFILE"]=$PGVECTOR
  ["$TAR_DOCKERFILE"]=$TAR
)
declare -A NEXT_DIGEST=(
  ["$BROWSER_DOCKERFILE"]=$BROWSER_NEXT
  ["$PGVECTOR_DOCKERFILE"]=$PGVECTOR_NEXT
  ["$TAR_DOCKERFILE"]=$TAR_NEXT
)
SIGNER=https://github.com/cybermonklabs/legion/$BUILT_WORKFLOW
MOVED=(
  .github/ci-images.yaml
  .github/workflows/ci.yaml
  MODULE.bazel
  bazel/images/tags.bzl
  packages/daemon/docker/worker.Dockerfile
  packages/envoy/internal/testpg/testpg.go
  scripts/e2e/pull.sh
)
declare -A STAGE=(
  ["$BROWSER_DOCKERFILE"]=browser
  ["$PGVECTOR_DOCKERFILE"]=pgvector-textsearch
  ["$TAR_DOCKERFILE"]=tar
)

mkdir -p "$work/bin"
cat > "$work/bin/crane" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
state=${CRANE_STATE:?CRANE_STATE names the stand-in registry}
case "${1:-}" in
  digest)
    printf '%s\n' "$2" >> "$state/references"
    unseen="$state/unseen-$(printf '%s' "$2" | tr '/:@' '___')"
    if [ -s "$unseen" ] && [ "$(<"$unseen")" -gt 0 ]; then
      echo $(($(<"$unseen") - 1)) > "$unseen"
      repository=${2%:*}
      echo "Error: HEAD https://${repository%%/*}/v2/${repository#*/}/manifests/${2##*:}: unexpected status code 404 Not Found (HEAD responses have no body, use GET for details)" >&2
      exit 1
    fi
    stale="$state/stale-$(printf '%s' "$2" | tr '/:@' '___')"
    if [ -s "$stale" ] && [ "$(<"$stale")" -gt 0 ]; then
      echo $(($(<"$stale") - 1)) > "$stale"
      awk -F'\t' -v reference="$2" '$1 == reference { print $2; exit }' "$state/tags"
      exit 0
    fi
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
    if [ -s "$state/lag" ]; then
      cp "$state/lag" "$state/unseen-$(printf '%s' "$3" | tr '/:@' '___')"
    fi
    if [ -s "$state/stale" ]; then
      cp "$state/stale" "$state/stale-$(printf '%s' "$3" | tr '/:@' '___')"
    fi
    ;;
  config)
    # `crane config --platform <platform> <reference>`, the call the script makes. The platform
    # is read here so that a call without it fails this stand-in rather than passing unseen.
    shift
    if [ "${1:-}" != "--platform" ]; then
      echo "crane: this test's stand-in reads config with --platform, not ${1:-nothing}" >&2
      exit 1
    fi
    shift 2
    # The reference comes last, after the platform the branch above read off the front.
    printf '%s\n' "${1:-}" >> "$state/references"
    version=$(awk -F'\t' -v reference="${1:-}" '$1 == reference { print $2 }' "$state/configs")
    if [ -z "$version" ]; then
      echo "crane: ${1:-} is in no config of this test" >&2
      exit 1
    fi
    printf '{"architecture":"amd64","os":"linux","config":{"Env":["PATH=/usr/local/go/bin:/usr/local/bin:/bin","GOLANG_VERSION=%s","GOTOOLCHAIN=local","GOPATH=/go"]}}\n' \
      "$version"
    ;;
  *)
    echo "crane: this test's stand-in reads digest, copy and config, not ${1:-nothing}" >&2
    exit 1
    ;;
esac
SH
chmod +x "$work/bin/crane"
cat > "$work/bin/sleep" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$1" >> "${CRANE_STATE:?}/sleeps"
SH
chmod +x "$work/bin/sleep"

head_script="$work/head.sh"
cat > "$head_script" <<'SH'
#!/usr/bin/env bash
if ! grep -qxF -- "$1" "${CRANE_STATE:?}/package"; then
  if grep -qxF -- "$1" "$CRANE_STATE/missing"; then
    echo 404
  else
    echo 200
  fi
  exit 0
fi
label=$(awk -F'\t' -v digest="$1" '$1 == digest { print $2 }' "$CRANE_STATE/labels")
echo "200${label:+ $label}"
SH
chmod +x "$head_script"

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/state"
  ln -s "$mirror_script" "$root/.github/scripts/mirror-ci-images.sh"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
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
  : > "$root/state/copied"
  : > "$root/state/references"
  : > "$root/state/sleeps"
  echo "$root"
}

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

browser_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: .github/docker/browser.Dockerfile
    tag: browser-60718293
    digest: $BROWSER
YAML
}

run_mirror() {
  local root=$1
  set +e
  out=$(PATH="$work/bin:$PATH" CRANE_STATE="$root/state" \
    "$root/.github/scripts/mirror-ci-images.sh" 2>&1)
  status=$?
  set -e
}

mkdir -p "$work/pin-bin"
cat > "$work/pin-bin/crane" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
state=${PIN_STATE:?PIN_STATE names the stand-in registry}
if [ "$#" -ne 4 ] || [ "$1" != config ] || [ "$2" != --platform ]; then
  echo "crane: this test's pin-built stand-in answers config --platform <platform> <reference>, not $*" >&2
  exit 1
fi
platform=$3 reference=$4
printf '%s %s\n' "$platform" "$reference" >> "$state/crane-calls"
image="$state/registry/$reference"
if [ ! -d "$image" ]; then
  echo "Error: fetching manifest $reference: MANIFEST_UNKNOWN: manifest unknown" >&2
  exit 1
elif [ -f "$image/$platform.json" ]; then
  cat "$image/$platform.json"
elif [ -f "$image/image.json" ]; then
  cat "$image/image.json"
else
  echo "Error: no child with platform $platform in index $reference" >&2
  exit 1
fi
SH
chmod +x "$work/pin-bin/crane"

cat > "$work/pin-bin/gh" <<'PY'
#!/usr/bin/env python3
import json
import os
import re
import sys

state = os.environ["PIN_STATE"]
args = sys.argv[1:]
with open(os.path.join(state, "gh-calls"), "a") as calls:
    calls.write(json.dumps(args) + "\n")


def fail(message):
    print(f"Error: {message}", file=sys.stderr)
    sys.exit(1)


if args[:2] != ["attestation", "verify"]:
    fail(f"this test's stand-in runs attestation verify, not {' '.join(args) or 'nothing'}")
VALUED = ("--repo", "--cert-identity-regex", "--signer-workflow", "--source-ref", "--format")
SWITCHES = ("--deny-self-hosted-runners",)
subjects, flags, rest = [], {}, args[2:]
while rest:
    arg = rest.pop(0)
    name, equals, value = arg.partition("=")
    if name in VALUED:
        if not equals:
            if not rest:
                fail(f"flag needs an argument: {name}")
            value = rest.pop(0)
        flags[name] = value
    elif arg in SWITCHES:
        flags[arg] = True
    elif arg.startswith("-"):
        fail(f"unknown flag: {arg}")
    else:
        subjects.append(arg)
if len(subjects) != 1:
    fail(f"accepts 1 arg(s), received {len(subjects)}")
if "--repo" not in flags:
    fail("one of --owner or --repo is required")
if "--cert-identity-regex" in flags and "--signer-workflow" in flags:
    fail("--cert-identity-regex and --signer-workflow cannot both be set")
if flags.get("--format", "json") != "json":
    fail(f"invalid argument \"{flags['--format']}\" for \"--format\" flag")
subject = re.fullmatch(r"oci://[^@]+@(sha256:[0-9a-f]{64})", subjects[0])
if subject is None:
    fail(f"{subjects[0]} names no OCI image by digest")
digest, repository = subject.group(1), flags["--repo"]
with open(os.path.join(state, "attestations")) as stream:
    records = [json.loads(line) for line in stream if line.strip()]
records = [
    record for record in records
    if record["digest"] == digest and record["repository"] == repository
]
if not records:
    fail(
        f"HTTP 404: Not Found (https://api.github.com/repos/{repository}/attestations/{digest}"
        f"?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1)"
    )


def signature_holds(record):
    """gh's signature check: the identity flags and the runner, which its certificate identity
    holds."""
    identity = record["identity"]
    # A record whose certificate holds every field the policy asks for, and which gh still
    # refuses under that policy, as it refuses a signature that does not verify.
    if record.get("policy") == "refused" and "--cert-identity-regex" in flags:
        return False
    if "--cert-identity-regex" in flags:
        holds = re.search(flags["--cert-identity-regex"], identity) is not None
    elif "--signer-workflow" in flags:
        holds = identity.startswith(f"https://github.com/{flags['--signer-workflow']}")
    else:
        holds = identity.startswith(f"https://github.com/{repository}/")
    return holds and ("--deny-self-hosted-runners" not in flags or record["runner"] == "github-hosted")


signed = [record for record in records if signature_holds(record)]
if not signed:
    fail('verifying with issuer "sigstore.dev"')
passing = [
    record for record in signed
    if "--source-ref" not in flags or record["source_ref"] == flags["--source-ref"]
]
if not passing:
    fail(f"expected SourceRepositoryRef to be {flags['--source-ref']}, got {signed[0]['source_ref']}")
if "--format" in flags:
    print(json.dumps([
        {"verificationResult": {"signature": {"certificate": {
            "subjectAlternativeName": record["identity"],
            "sourceRepositoryURI": f"https://github.com/{record['repository']}",
            "sourceRepositoryRef": record["source_ref"],
            "runnerEnvironment": record["runner"],
        }}}}
        for record in passing
    ]))
else:
    print(f"Verification succeeded! {subjects[0]} carries an attestation every flag accepts")
PY
chmod +x "$work/pin-bin/gh"

tag_of() {
  local stem=${1##*/}
  echo "${stem%.Dockerfile}-${2:7:8}"
}

pin_images() {
  local dockerfile digest
  printf 'registry: %s\n\nimages:\n' "$REGISTRY"
  printf '  - upstream: docker.io/library/nats:2.10\n    tag: nats-2.10-0a1b2c3d\n    digest: %s\n' \
    "$NATS"
  for dockerfile in "$BROWSER_DOCKERFILE" "$PGVECTOR_DOCKERFILE" "$TAR_DOCKERFILE"; do
    digest=$1
    shift
    if [ -n "$digest" ]; then
      printf '  - built: %s\n    tag: %s\n    digest: %s\n' \
        "$dockerfile" "$(tag_of "$dockerfile" "$digest")" "$digest"
    fi
  done
}

pin_consumers() {
  local dir=$1 digest=$2 tag=$3 old=$4 old_tag=$5 stage=$6
  mkdir -p "$dir/.github/workflows" "$dir/scripts/e2e" "$dir/packages/envoy/internal/testpg" \
    "$dir/packages/daemon/docker" "$dir/bazel/images"
  cat > "$dir/.github/workflows/ci.yaml" <<YAML
name: CI
on: [push]
jobs:
  test:
    runs-on: ubuntu-24.04
    container:
      image: ghcr.io:443/cybermonklabs/legion/ci@$digest
    steps:
      - run: docker pull $REGISTRY@$digest
YAML
  cat > "$dir/scripts/e2e/pull.sh" <<SH
#!/usr/bin/env bash
image=$REGISTRY@$digest
docker pull "\$image"
longer_digest=$REGISTRY@${old}0f
longer_tag=$REGISTRY:$old_tag-debug
SH
  chmod 755 "$dir/scripts/e2e/pull.sh"
  cat > "$dir/packages/envoy/internal/testpg/testpg.go" <<GO
package testpg

const Image = "$REGISTRY@$digest"
GO
  cat > "$dir/packages/daemon/docker/worker.Dockerfile" <<DOCKERFILE
FROM $REGISTRY@$NATS AS plugin
FROM $REGISTRY@$digest AS $stage
DOCKERFILE
  cat > "$dir/MODULE.bazel" <<BZL
module(name = "fixture")

oci = use_extension("@rules_oci//oci:extensions.bzl", "oci")

oci.pull(
    name = "ci_image",
    digest = "$digest",
    image = "$REGISTRY",
    platforms = ["linux/amd64"],
)
BZL
  cat > "$dir/bazel/images/tags.bzl" <<BZL
IMAGE_TAGS = {
    "//bazel/images:ci_image": "$REGISTRY:$tag",
    "//bazel/images:ci_image_debug": "$REGISTRY:$old_tag-debug",
    "//bazel/images:ci_image_arm": "$REGISTRY:arm-$old_tag",
}
BZL
}

recipe() {
  (cd "$1" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=".github/scripts${PYTHONPATH:+:$PYTHONPATH}" \
    DOCKERFILE="$2" python3 -c '
import os

from ci_images import BUILT_WORKFLOW, recipe_sha256

print(recipe_sha256(os.environ["DOCKERFILE"], BUILT_WORKFLOW))
')
}

image_config() {
  local file="${1%/repo}/state/registry/$REGISTRY@$2/$3.json"
  mkdir -p "$(dirname "$file")"
  printf '{"architecture": "%s", "os": "%s", "config": {"Labels": {"%s": "%s"}}}\n' \
    "${4#*/}" "${4%/*}" "$5" "$6" > "$file"
}

attest() {
  printf '{"digest": "%s", "identity": "%s", "repository": "%s", "source_ref": "%s", "runner": "%s", "policy": "%s"}\n' \
    "$2" "$3" "$4" "$5" "$6" "${7-}" >> "${1%/repo}/state/attestations"
}

move_fixture() {
  local dockerfile=$2 base="$work/$1" root="$work/$1/repo" platform hash
  local old=${OLD_DIGEST[$2]} new=${NEXT_DIGEST[$2]} old_tag new_tag
  local browser=$BROWSER pgvector=$PGVECTOR tar=$TAR
  old_tag=$(tag_of "$dockerfile" "$old")
  new_tag=$(tag_of "$dockerfile" "$new")
  if [ -e "$base" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/docker" \
    "$root/.github/pgvector-textsearch" "$root/.github/tar-build" "$root/packages/assets" \
    "$root/third_party/pins" "$base/state" "$base/outside" "$base/expected/.github"
  git init -q -b main "$root"
  ln -s "$mirror_script" "$root/.github/scripts/mirror-ci-images.sh"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
  printf 'FROM %s@%s\nRUN echo the browser host image\n' "$REGISTRY" "$NATS" \
    > "$root/$BROWSER_DOCKERFILE"
  printf 'FROM %s@%s\nRUN echo the pgvector textsearch image\n' "$REGISTRY" "$NATS" \
    > "$root/$PGVECTOR_DOCKERFILE"
  printf 'FROM %s@%s\nRUN echo the tar builder packages\n' "$REGISTRY" "$NATS" \
    > "$root/$TAR_DOCKERFILE"
  cat > "$root/$BUILT_WORKFLOW" <<'YAML'
name: Build CI Image
on: [workflow_call]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: echo the build no fixture runs
YAML
  pin_images "$BROWSER" "$PGVECTOR" "$TAR" > "$root/.github/ci-images.yaml"
  pin_consumers "$root" "$old" "$old_tag" "$old" "$old_tag" "${STAGE[$dockerfile]}"
  printf '%s\n' "$REGISTRY@${old}0f" "$REGISTRY:$old_tag.1" "x$old" > "$root/scripts/other-images.txt"
  printf '\xff\xfe %s %s\n' "$old" "$old_tag" > "$root/packages/assets/pins.bin"
  printf 'image\0%s %s\n' "$old" "$old_tag" > "$root/packages/assets/pins-nul.txt"
  printf '%s\n' "$REGISTRY@$old" > "$base/outside/linked-pins.txt"
  ln -s ../../outside/linked-pins.txt "$root/scripts/linked-pins.txt"
  printf '%s\n' "$REGISTRY@$old" > "$root/third_party/pins/pins.txt"
  git -C "$root" add --all --force
  mv "$root/third_party/pins" "$base/outside/pins"
  ln -s ../../outside/pins "$root/third_party/pins"
  cp -p "$root/scripts/e2e/pull.sh" "$root/scripts/e2e/pull.local.sh"
  hash=$(recipe "$root" "$dockerfile")
  for platform in ${PLATFORMS[$dockerfile]}; do
    image_config "$root" "$new" "$platform" "$platform" "${RECIPE_LABEL[$dockerfile]}" "$hash"
  done
  : > "$base/state/attestations"
  : > "$base/state/crane-calls"
  : > "$base/state/gh-calls"
  case $dockerfile in
    "$BROWSER_DOCKERFILE") browser=$new ;;
    "$PGVECTOR_DOCKERFILE") pgvector=$new ;;
    "$TAR_DOCKERFILE") tar=$new ;;
  esac
  pin_images "$browser" "$pgvector" "$tar" > "$base/expected/.github/ci-images.yaml"
  pin_consumers "$base/expected" "$new" "$new_tag" "$old" "$old_tag" "${STAGE[$dockerfile]}"
  echo "$root"
}

snapshot() {
  python3 - "$1" <<'PY'
import hashlib
import os
import stat
import sys

root = sys.argv[1]
lines = []
for directory, directories, files in os.walk(root):
    if directory == root:
        directories.remove(".git")
    for name in directories + files:
        path = os.path.join(directory, name)
        info = os.lstat(path)
        if stat.S_ISLNK(info.st_mode):
            kind, content = "link", os.readlink(path)
        elif stat.S_ISDIR(info.st_mode):
            kind, content = "dir", ""
        else:
            with open(path, "rb") as stream:
                kind, content = "file", hashlib.sha256(stream.read()).hexdigest()
        mode = stat.S_IMODE(info.st_mode)
        lines.append(f"{os.path.relpath(path, root)}\t{kind}\t{mode:o}\t{content}")
print("\n".join(sorted(lines)))
PY
}

same() {
  local was now
  was=$(awk -F'\t' -v path="$3" '$1 == path' <<<"$1")
  now=$(awk -F'\t' -v path="$3" '$1 == path' <<<"$2")
  [ -n "$was" ] && [ "$was" = "$now" ] && echo true || echo false
}

without_paths() {
  local snapshot=$1
  shift
  awk -F'\t' 'NR == FNR { skip[$0]; next } !($1 in skip)' <(printf '%s\n' "$@") - <<<"$snapshot"
}

run_pin_on() {
  local path=$1 root=$2
  shift 2
  set +e
  out=$(PATH="$path" PIN_STATE="${root%/repo}/state" "$root/.github/scripts/mirror-ci-images.sh" "$@" 2>&1)
  status=$?
  set -e
}
run_pin() { run_pin_on "$work/pin-bin:$PATH" "$@"; }

path_without() {
  local dir="$work/without-$1" name
  mkdir "$dir"
  for name in bash dirname python3 git; do
    if [ "$name" != "$1" ]; then
      printf '#!/bin/sh\nexec '\''%s'\'' "$@"\n' "$(command -v "$name")" > "$dir/$name"
      chmod +x "$dir/$name"
    fi
  done
  for name in crane gh; do
    if [ "$name" != "$1" ]; then
      ln -s "$work/pin-bin/$name" "$dir/$name"
    fi
  done
  echo "$dir"
}

check_move() {
  local root=$1 dockerfile=$2 before=$3 base="${1%/repo}" path after
  local old=${OLD_DIGEST[$2]} new=${NEXT_DIGEST[$2]} old_tag new_tag
  old_tag=$(tag_of "$dockerfile" "$old")
  new_tag=$(tag_of "$dockerfile" "$new")
  after=$(snapshot "$root")
  check "exits 0" "$(is "$status" 0)"
  check "names the move" \
    "$(contains "$out" "^pinned $dockerfile $old -> $new, tag $old_tag -> $new_tag$")"
  for path in "${MOVED[@]}"; do
    check "writes $path as the move leaves it" \
      "$(cmp -s "$root/$path" "$base/expected/$path" && echo true || echo false)"
  done
  check "names exactly the paths it wrote, in order" \
    "$(is "$(grep '^changed ' <<<"$out" || true)" "$(printf 'changed %s\n' "${MOVED[@]}")")"
  check "keeps every path's type and mode, and leaves no staged file" \
    "$(is "$(cut -f1-3 <<<"$after")" "$(cut -f1-3 <<<"$before")")"
  check "leaves every other path of the checkout as it was" \
    "$(is "$(without_paths "$after" "${MOVED[@]}")" "$(without_paths "$before" "${MOVED[@]}")")"
  check "leaves a file of longer names that hold the old ones" \
    "$(same "$before" "$after" scripts/other-images.txt)"
  check "leaves a file git reads as text whose bytes are not UTF-8" \
    "$(same "$before" "$after" packages/assets/pins.bin)"
  check "leaves a file git reads as binary for its NUL byte" \
    "$(same "$before" "$after" packages/assets/pins-nul.txt)"
  check "leaves an untracked copy of a pin" "$(same "$before" "$after" scripts/e2e/pull.local.sh)"
  check "leaves a tracked symlink" "$(same "$before" "$after" scripts/linked-pins.txt)"
  check "leaves the symlink a tracked file's directory became" \
    "$(same "$before" "$after" third_party/pins)"
  check "and the files outside the checkout those two reach" \
    "$(is "$(cat "$base/outside/linked-pins.txt" "$base/outside/pins/pins.txt")" \
      "$REGISTRY@$old"$'\n'"$REGISTRY@$old")"
  # shellcheck disable=SC2086 # PLATFORMS holds one word per platform.
  check "reads each platform registered for $dockerfile at the new digest" \
    "$(is "$(cat "$base/state/crane-calls")" "$(printf "%s $REGISTRY@$new\n" ${PLATFORMS[$dockerfile]})")"
  check "and verifies the new digest's attestation once" \
    "$(is "$(wc -l < "$base/state/gh-calls") $(grep -c "\"oci://$REGISTRY@$new\"" "$base/state/gh-calls" || true)" "1 1")"
}

check_refused() {
  check "exits $1" "$(is "$status" "$1")"
  check "leaves the whole checkout as it was" "$(is "$(snapshot "$2")" "$3")"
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

echo "case: a run whose package holds every row"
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
check "and says what to do" "$(contains "$out" 're-run the ci-images job')"
check "after reading the tag five more times, with waits of 1, 2, 4, 8 and 16 seconds" \
  "$(is "$(tr '\n' ' ' < "$root/state/sleeps")" "1 2 4 8 16 ")"

echo "case: a copy whose tag the registry shows only after a moment"
root=$(fixture copy-shows-late)
echo 1 > "$root/state/lag"
run_mirror "$root"
check "exits 0" "$(is "$status" 0)"
check "says it reads the tag again" \
  "$(contains "$out" "^wait   $REGISTRY:bun-1.3.14-1b2c3d4e names nothing crane could read yet; reading it again in 1s$")"
check "after a wait of one second" "$(is "$(tr '\n' ' ' < "$root/state/sleeps")" "1 ")"
check "and names the digest it landed at" "$(contains "$out" "copied $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"
check "copying the row once" "$(is "$(cat "$root/state/copied")" "docker.io/oven/bun:1.3.14@$BUN")"

echo "case: a copy whose tag the registry shows only at the last read"
root=$(fixture copy-shows-at-the-last-read)
echo 5 > "$root/state/lag"
run_mirror "$root"
check "exits 0" "$(is "$status" 0)"
check "after waits of 1, 2, 4, 8 and 16 seconds" "$(is "$(tr '\n' ' ' < "$root/state/sleeps")" "1 2 4 8 16 ")"
check "and names the digest it landed at" "$(contains "$out" "copied $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"

echo "case: a copy whose tag the registry first shows at the digest it named before"
root=$(fixture copy-shows-the-old-digest-first)
printf '%s\t%s\n' "$REGISTRY:bun-1.3.14-1b2c3d4e" "$OTHER" >> "$root/state/tags"
echo 1 > "$root/state/stale"
run_mirror "$root"
check "exits 0" "$(is "$status" 0)"
check "says it reads the tag again" \
  "$(contains "$out" "^wait   $REGISTRY:bun-1.3.14-1b2c3d4e names $OTHER yet; reading it again in 1s$")"
check "after a wait of one second" "$(is "$(tr '\n' ' ' < "$root/state/sleeps")" "1 ")"
check "and names the digest it landed at" "$(contains "$out" "copied $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"

echo "case: a copy whose tag the registry never shows"
root=$(fixture copy-never-shows)
echo 6 > "$root/state/lag"
run_mirror "$root"
check "fails" "$(is "$status" 1)"
check "names the row and the digest it says" \
  "$(contains "$out" "::error file=\.github/ci-images\.yaml::$REGISTRY:bun-1.3.14-1b2c3d4e could not be read in six reads after the copy wrote it, with waits of 1, 2, 4, 8 and 16 seconds between them (crane's words are above), and the row says $BUN")"
check "beside crane's own words" "$(contains "$out" '404 Not Found')"
check "after the read before the copy, the copy, and six reads of the tag after it" \
  "$(is "$(grep -cxF "$REGISTRY:bun-1.3.14-1b2c3d4e" "$root/state/references")" 8)"
check "with waits of 1, 2, 4, 8 and 16 seconds between them" \
  "$(is "$(tr '\n' ' ' < "$root/state/sleeps")" "1 2 4 8 16 ")"
check "and says nothing was copied" "$(is "$(contains "$out" '^copied ')" false)"

echo "case: pin-built moves the browser row and every pin of it, on a pull request's attestation"
root=$(move_fixture pin-browser "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/pull/2913/merge" cybermonklabs/legion \
  refs/pull/2913/merge github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
check_move "$root" "$BROWSER_DOCKERFILE" "$before"

echo "case: pin-built moves the pgvector-textsearch row, reading both platforms, on a branch's attestation"
root=$(move_fixture pin-pgvector "$PGVECTOR_DOCKERFILE")
attest "$root" "$PGVECTOR_NEXT" "$SIGNER@refs/heads/bump-pgvector-textsearch" cybermonklabs/legion \
  refs/heads/bump-pgvector-textsearch github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$PGVECTOR_DOCKERFILE" "$PGVECTOR_NEXT"
check_move "$root" "$PGVECTOR_DOCKERFILE" "$before"

echo "case: pin-built moves the tar-build row, on main's attestation"
root=$(move_fixture pin-tar-build "$TAR_DOCKERFILE")
attest "$root" "$TAR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$TAR_DOCKERFILE" "$TAR_NEXT"
check_move "$root" "$TAR_DOCKERFILE" "$before"
check "moves the worker image's tar stage onto the new digest" \
  "$(contains "$(cat "$root/packages/daemon/docker/worker.Dockerfile")" "^FROM $REGISTRY@$TAR_NEXT AS tar$")"

echo "case: pin-built leaves each record as it was recorded"
root=$(move_fixture pin-records "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main github-hosted
records=(
  CHANGELOG.md
  docs/plans/2026-12-01-browser-image.md
  docs/solutions/ci/pinning-the-browser-image.md
  packages/envoy/cmd/merge-bot-check/testdata/required-set/today.json
  packages/pi-envoy/CHANGELOG.md
)
mkdir -p "$root/docs/plans" "$root/docs/solutions/ci" \
  "$root/packages/envoy/cmd/merge-bot-check/testdata/required-set" "$root/packages/pi-envoy"
printf '# Changelog\n\n- The browser image is %s.\n' "$BROWSER" > "$root/CHANGELOG.md"
cp "$root/CHANGELOG.md" "$root/packages/pi-envoy/CHANGELOG.md"
printf '# The browser image\n\nPin %s.\n' "$BROWSER" > "$root/docs/plans/2026-12-01-browser-image.md"
printf '# Pinning the browser image\n\nThe row held %s, tagged browser-60718293.\n' "$BROWSER" \
  > "$root/docs/solutions/ci/pinning-the-browser-image.md"
printf '{\n  "text": "container:\\n  image: ghcr.io:443/cybermonklabs/legion/ci@%s\\n"\n}\n' "$BROWSER" \
  > "$root/packages/envoy/cmd/merge-bot-check/testdata/required-set/today.json"
git -C "$root" add "${records[@]}"
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
check_move "$root" "$BROWSER_DOCKERFILE" "$before"
after=$(snapshot "$root")
for record in "${records[@]}"; do
  check "keeps the bytes of $record" "$(same "$before" "$after" "$record")"
  check "and names it a record that keeps the old name" \
    "$(contains "$out" "^record $record keeps the old name$")"
done

echo "case: pin-built on a row already at the digest"
root=$(move_fixture pin-already-pinned "$TAR_DOCKERFILE")
attest "$root" "$TAR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main github-hosted
run_pin "$root" pin-built "$TAR_DOCKERFILE" "$TAR_NEXT"
check "the first run moves the row" "$(is "$status" 0)"
: > "${root%/repo}/state/gh-calls"
before=$(snapshot "$root")
run_pin "$root" pin-built "$TAR_DOCKERFILE" "$TAR_NEXT"
check "exits 0" "$(is "$status" 0)"
check "says the row already pins the digest" \
  "$(contains "$out" "^pinned $TAR_DOCKERFILE already pins $REGISTRY@$TAR_NEXT; no file changed$")"
check "verifies the digest's attestation again" \
  "$(is "$(grep -c "\"oci://$REGISTRY@$TAR_NEXT\"" "${root%/repo}/state/gh-calls" || true)" 1)"
check "names no changed file" "$(is "$(contains "$out" '^changed ')" false)"
check "and leaves the whole checkout as it was" "$(is "$(snapshot "$root")" "$before")"

echo "case: pin-built refuses an attestation another workflow of this repository made"
root=$(move_fixture pin-other-workflow "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" \
  "https://github.com/cybermonklabs/legion/.github/workflows/ci.yaml@refs/heads/main" \
  cybermonklabs/legion refs/heads/main github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
check_refused 1 "$root" "$before"
check "names the verification that refused it" \
  "$(contains "$out" "gh attestation verify oci://$REGISTRY@$BROWSER_NEXT .*exited 1")"
check "where gh names no field, the workflow its certificate names" \
  "$(contains "$out" 'exited 1: Error: verifying with issuer "sigstore.dev"\. The attestation gh finds for it in cybermonklabs/legion names signer workflow https://github.com/cybermonklabs/legion/.github/workflows/ci.yaml@refs/heads/main, source ref refs/heads/main, runner github-hosted')"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses a workflow whose name only starts like the signer's"
root=$(move_fixture pin-signer-prefix "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER-other.yaml@refs/heads/main" cybermonklabs/legion \
  refs/heads/main github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
check_refused 1 "$root" "$before"
check "names the verification that refused it" \
  "$(contains "$out" "gh attestation verify oci://$REGISTRY@$BROWSER_NEXT .*exited 1")"
check "for the workflow its certificate names" \
  "$(contains "$out" "names signer workflow $SIGNER-other.yaml@refs/heads/main, source ref")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses an attestation of another repository"
root=$(move_fixture pin-other-repository "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" someone/legion-fork refs/heads/main \
  github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
check_refused 1 "$root" "$before"
check "names the verification that refused it" \
  "$(contains "$out" "gh attestation verify oci://$REGISTRY@$BROWSER_NEXT .*exited 1")"
check "for the repository whose attestations gh read" \
  "$(contains "$out" "HTTP 404: Not Found (https://api.github.com/repos/cybermonklabs/legion/attestations/$BROWSER_NEXT")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses an attestation made on a self-hosted runner"
root=$(move_fixture pin-self-hosted "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  self-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
check_refused 1 "$root" "$before"
check "names the verification that refused it" \
  "$(contains "$out" "gh attestation verify oci://$REGISTRY@$BROWSER_NEXT .*exited 1")"
check "for the runner it was made on" "$(contains "$out" "names signer workflow $SIGNER@refs/heads/main, source ref refs/heads/main, runner self-hosted")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses a digest with no attestation"
root=$(move_fixture pin-unattested "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
check_refused 1 "$root" "$before"
check "names the verification that refused it" \
  "$(contains "$out" "gh attestation verify oci://$REGISTRY@$BROWSER_NEXT .*exited 1")"
check "for the digest it found no attestation of" \
  "$(contains "$out" "HTTP 404: Not Found (https://api.github.com/repos/cybermonklabs/legion/attestations/$BROWSER_NEXT")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses a tar-build attestation for a branch whose workflow called the signer at main"
root=$(move_fixture pin-tar-build-feature "$TAR_DOCKERFILE")
attest "$root" "$TAR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/feature \
  github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$TAR_DOCKERFILE" "$TAR_NEXT"
check_refused 1 "$root" "$before"
check "names the verification that refused it" \
  "$(contains "$out" "gh attestation verify oci://$REGISTRY@$TAR_NEXT .*exited 1")"
check "for the ref the run was for, as gh names it" \
  "$(contains "$out" "exited 1: Error: expected SourceRepositoryRef to be refs/heads/main, got refs/heads/feature\.")"
check "and the signer its certificate names" \
  "$(contains "$out" "names signer workflow $SIGNER@refs/heads/main, source ref refs/heads/feature, runner github-hosted")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses a tar-build attestation whose signer ran at a ref that only starts with main"
root=$(move_fixture pin-tar-build-signer-ref "$TAR_DOCKERFILE")
attest "$root" "$TAR_NEXT" "$SIGNER@refs/heads/main-next" cybermonklabs/legion refs/heads/main \
  github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$TAR_DOCKERFILE" "$TAR_NEXT"
check_refused 1 "$root" "$before"
check "names the verification that refused it" \
  "$(contains "$out" "gh attestation verify oci://$REGISTRY@$TAR_NEXT .*exited 1")"
check "for the ref its certificate names" \
  "$(contains "$out" "names signer workflow $SIGNER@refs/heads/main-next, source ref refs/heads/main")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses what gh refuses, whatever certificate it names"
root=$(move_fixture pin-refused-matching-certificate "$TAR_DOCKERFILE")
attest "$root" "$TAR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted refused
before=$(snapshot "$root")
run_pin "$root" pin-built "$TAR_DOCKERFILE" "$TAR_NEXT"
check_refused 1 "$root" "$before"
check "names gh's refusal, which names no field" \
  "$(contains "$out" "gh attestation verify oci://$REGISTRY@$TAR_NEXT .*exited 1: Error: verifying with issuer \"sigstore.dev\"")"
check "and the certificate it read for the message" \
  "$(contains "$out" "names signer workflow $SIGNER@refs/heads/main, source ref refs/heads/main, runner github-hosted")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses a PostgreSQL digest carrying another image's label"
root=$(move_fixture pin-pgvector-other-label "$PGVECTOR_DOCKERFILE")
attest "$root" "$PGVECTOR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
hash=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
for platform in linux/amd64 linux/arm64; do
  image_config "$root" "$PGVECTOR_NEXT" "$platform" "$platform" \
    "${RECIPE_LABEL[$BROWSER_DOCKERFILE]}" "$hash"
done
before=$(snapshot "$root")
run_pin "$root" pin-built "$PGVECTOR_DOCKERFILE" "$PGVECTOR_NEXT"
check_refused 1 "$root" "$before"
check "names the recipe label it lacks and the image whose label it carries" \
  "$(contains "$out" "$REGISTRY@$PGVECTOR_NEXT on linux/amd64 carries no legion.pgvector-textsearch-image.source-sha256 label but the label of $BROWSER_DOCKERFILE, another image")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"
check "and asks gh nothing" "$(is "$(cat "${root%/repo}/state/gh-calls")" "")"

echo "case: pin-built refuses a label holding another recipe hash"
root=$(move_fixture pin-pgvector-other-recipe "$PGVECTOR_DOCKERFILE")
attest "$root" "$PGVECTOR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
image_config "$root" "$PGVECTOR_NEXT" linux/arm64 linux/arm64 \
  "${RECIPE_LABEL[$PGVECTOR_DOCKERFILE]}" "${OTHER#sha256:}"
before=$(snapshot "$root")
run_pin "$root" pin-built "$PGVECTOR_DOCKERFILE" "$PGVECTOR_NEXT"
check_refused 1 "$root" "$before"
check "names the platform and the hash its label holds" \
  "$(contains "$out" "$REGISTRY@$PGVECTOR_NEXT on linux/arm64 carries recipe ${OTHER#sha256:} in its ${RECIPE_LABEL[$PGVECTOR_DOCKERFILE]} label")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"
check "and asks gh nothing" "$(is "$(cat "${root%/repo}/state/gh-calls")" "")"

echo "case: pin-built refuses a PostgreSQL index with no arm64 child"
root=$(move_fixture pin-pgvector-no-arm64 "$PGVECTOR_DOCKERFILE")
attest "$root" "$PGVECTOR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
rm "${root%/repo}/state/registry/$REGISTRY@$PGVECTOR_NEXT/linux/arm64.json"
before=$(snapshot "$root")
run_pin "$root" pin-built "$PGVECTOR_DOCKERFILE" "$PGVECTOR_NEXT"
check_refused 1 "$root" "$before"
check "names the read that failed" \
  "$(contains "$out" "crane config --platform linux/arm64 $REGISTRY@$PGVECTOR_NEXT\` exited 1")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"
check "and asks gh nothing" "$(is "$(cat "${root%/repo}/state/gh-calls")" "")"

echo "case: pin-built refuses a PostgreSQL digest of a single amd64 image"
root=$(move_fixture pin-pgvector-single-image "$PGVECTOR_DOCKERFILE")
attest "$root" "$PGVECTOR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
rm -r "${root%/repo}/state/registry/$REGISTRY@$PGVECTOR_NEXT"
image_config "$root" "$PGVECTOR_NEXT" image linux/amd64 "${RECIPE_LABEL[$PGVECTOR_DOCKERFILE]}" \
  "$(recipe "$root" "$PGVECTOR_DOCKERFILE")"
before=$(snapshot "$root")
run_pin "$root" pin-built "$PGVECTOR_DOCKERFILE" "$PGVECTOR_NEXT"
check_refused 1 "$root" "$before"
check "says the digest has no arm64 image" \
  "$(contains "$out" "$REGISTRY@$PGVECTOR_NEXT has no linux/arm64 image: \`crane config --platform linux/arm64\` answered linux/amd64")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"
check "and asks gh nothing" "$(is "$(cat "${root%/repo}/state/gh-calls")" "")"

echo "case: pin-built refuses a Dockerfile no row is built from, and adds none"
root=$(move_fixture pin-no-row "$TAR_DOCKERFILE")
attest "$root" "$TAR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main github-hosted
pin_images "$BROWSER" "$PGVECTOR" "" > "$root/.github/ci-images.yaml"
git -C "$root" add .github/ci-images.yaml
before=$(snapshot "$root")
run_pin "$root" pin-built "$TAR_DOCKERFILE" "$TAR_NEXT"
check_refused 1 "$root" "$before"
check "says it moves a row and adds none" \
  "$(contains "$out" "has no row built from $TAR_DOCKERFILE; it moves a row and adds none")"
check "and adds no row" \
  "$(is "$(contains "$(cat "$root/.github/ci-images.yaml")" "built: $TAR_DOCKERFILE")" false)"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses a Dockerfile BUILT_IMAGES does not register"
root=$(move_fixture pin-unregistered "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
printf 'FROM %s@%s\n' "$REGISTRY" "$NATS" > "$root/.github/docker/other.Dockerfile"
cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: .github/docker/other.Dockerfile
    tag: other-9f8e7d6c
    digest: $OTHER
YAML
git -C "$root" add .github/docker/other.Dockerfile .github/ci-images.yaml
before=$(snapshot "$root")
run_pin "$root" pin-built .github/docker/other.Dockerfile "$BROWSER_NEXT"
check_refused 1 "$root" "$before"
check "says the Dockerfile is not registered" \
  "$(contains "$out" ".github/docker/other.Dockerfile is none of the Dockerfiles BUILT_IMAGES registers")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"

echo "case: pin-built refuses a digest that is not sha256:<64 hex>"
root=$(move_fixture pin-bad-digest "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
before=$(snapshot "$root")
hex=${BROWSER_NEXT#sha256:}
for digest in "sha256:${hex^^}" "${BROWSER_NEXT:0:70}" "$(tag_of "$BROWSER_DOCKERFILE" "$BROWSER_NEXT")"; do
  run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$digest"
  check "refuses $digest" "$(is "$status" 1)"
  check "saying it is no sha256 manifest digest" \
    "$(contains "$out" "$digest is not a sha256 manifest digest\. No file was written\.")"
  check "and leaves the whole checkout as it was" "$(is "$(snapshot "$root")" "$before")"
done

echo "case: pin-built refuses a wrong argument count"
root=$(move_fixture pin-argument-count "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE"
check_refused 2 "$root" "$before"
check "prints the usage" "$(contains "$out" '^usage: .*pin-built <registered Dockerfile> <sha256 digest>')"
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT" "$BROWSER_NEXT"
check_refused 2 "$root" "$before"
check "prints the usage" "$(contains "$out" '^usage: .*pin-built <registered Dockerfile> <sha256 digest>')"

echo "case: pin-built refuses without crane, gh or git on PATH"
for tool in crane gh git; do
  root=$(move_fixture "pin-without-$tool" "$BROWSER_DOCKERFILE")
  attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
    github-hosted
  bare_path=$(path_without "$tool")
  before=$(snapshot "$root")
  run_pin_on "$bare_path" "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
  check "without $tool, exits 1" "$(is "$status" 1)"
  check "names $tool as not on PATH" "$(contains "$out" "$tool is not on PATH")"
  check "and leaves the whole checkout as it was" "$(is "$(snapshot "$root")" "$before")"
done

echo "case: pin-built writes nothing when one write fails"
root=$(move_fixture pin-partial-write "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
chmod a-w "$root/scripts/e2e"
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
after=$(snapshot "$root")
staged=$(find "$root" -name '*.pin-built-*')
chmod u+w "$root/scripts/e2e"
check "exits 1" "$(is "$status" 1)"
check "names the write that failed" "$(contains "$out" "the write of scripts/e2e/pull.sh failed")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"
check "leaves the whole checkout as it was" "$(is "$after" "$before")"
check "and no staged file behind" "$(is "$staged" "")"

replace_fault() {
  cat > "$1/.github/scripts/sitecustomize.py" <<'PY'
import os
import pathlib

fail_at = int(os.environ.get("PIN_REPLACE_FAIL_AT") or 0)
restore_fails = os.environ.get("PIN_RESTORE_FAILS", "")
if fail_at:
    replace = os.replace
    calls = []

    def failing_replace(source, target, *args, **kwargs):
        calls.append(target)
        if len(calls) == fail_at:
            raise PermissionError(1, "Operation not permitted", os.fspath(target))
        return replace(source, target, *args, **kwargs)

    os.replace = failing_replace
if restore_fails:
    write_bytes = pathlib.Path.write_bytes

    def failing_write_bytes(self, data):
        if self.as_posix() == restore_fails:
            raise PermissionError(1, "Operation not permitted", os.fspath(self))
        return write_bytes(self, data)

    pathlib.Path.write_bytes = failing_write_bytes
PY
}

echo "case: pin-built puts back the files it replaced when a later replace fails"
root=$(move_fixture pin-replace-fails "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
replace_fault "$root"
before=$(snapshot "$root")
export PIN_REPLACE_FAIL_AT=2
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
unset PIN_REPLACE_FAIL_AT
check_refused 1 "$root" "$before"
check "names the replace that failed" \
  "$(contains "$out" "the replace of ${MOVED[1]} failed: \[Errno 1\] Operation not permitted")"
check "says the files replaced before it were put back" \
  "$(contains "$out" 'the files replaced before it were put back\. No file was written\.')"

echo "case: pin-built names each file it could not put back"
root=$(move_fixture pin-restore-fails "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
replace_fault "$root"
before=$(snapshot "$root")
export PIN_REPLACE_FAIL_AT=2 PIN_RESTORE_FAILS=.github/ci-images.yaml
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
unset PIN_REPLACE_FAIL_AT PIN_RESTORE_FAILS
after=$(snapshot "$root")
check "exits 1" "$(is "$status" 1)"
check "names the file it could not put back" \
  "$(contains "$out" "putting back .github/ci-images.yaml (\[Errno 1\] Operation not permitted.*) failed too, so those files hold the new digest or tag")"
check "and does not say that no file was written" "$(is "$(contains "$out" 'No file was written')" false)"
check "leaves that file as the move writes it" \
  "$(cmp -s "$root/.github/ci-images.yaml" "${root%/repo}/expected/.github/ci-images.yaml" && echo true || echo false)"
check "and every other path, with no staged file, as it was" \
  "$(is "$(without_paths "$after" .github/ci-images.yaml)" "$(without_paths "$before" .github/ci-images.yaml)")"

echo "case: the gate's rule 9 before the copy, and after it"
state="$work/ordering"
mkdir -p "$state"
: > "$state/copied"
: > "$state/references"
held_back=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$repository/.github/scripts${PYTHONPATH:+:$PYTHONPATH}" \
  python3 - "$repository" "$state" <<'PY'
import os
import sys

import yaml

from ci_images import BUILT_WORKFLOW, recipe_sha256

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
with open(f"{state}/missing", "w") as missing:
    missing.write(f"{held_back['digest']}\n")
# The label the image of a `built` row carries: the sha256 of the build recipe that row's
# Dockerfile belongs to — every file of its context directory and the workflow that builds it
# — which that workflow stamps into the image it pushes and the gate's rule 10 reads back out
# of the published image. The stand-in head prints it after the status for that row's digest,
# because a status alone would answer for the manifest and not for the label, and rule 10
# refuses a built row answered that way. recipe_sha256 reads both paths from the repository
# root, which is where every reader of a row runs, so the hash is taken there, and it is the
# gate's own function rather than a second copy of the rule.
os.chdir(repository)
with open(f"{state}/labels", "w") as labels:
    for row in rows:
        if "built" in row:
            recipe = recipe_sha256(row["built"], BUILT_WORKFLOW)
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

echo "case: ci-image-build.yaml's tag step, while the registry does not show the index it pushed"
build_workflow="$repository/.github/workflows/ci-image-build.yaml"
build_step_run() {
  local job_lines
  job_lines=$(awk -v job="  $1:" '
    $0 == job { in_job = 1; next }
    in_job && /^  [A-Za-z_][A-Za-z0-9_-]*:/ { exit }
    in_job { print }
  ' "$build_workflow")
  awk -v name="      - name: $2" '
    $0 == name { step = 1; next }
    step && /^      - / { exit }
    step && $0 == "        run: |" { body = 1; next }
    body && $0 != "" && $0 !~ /^          / { exit }
    body { sub(/^          /, ""); print }
  ' <<<"$job_lines"
}
tag_step=$(build_step_run publish "Tag and record the image this run leaves")
check "the step's run: is read out of the workflow, through to its summary" \
  "$(is "$(contains "$tag_step" 'crane tag "\$ref" "\$tag"')|$(contains "$tag_step" 'GITHUB_STEP_SUMMARY')" "true|true")"

TAG_INDEX=sha256:4e5f60718293a4b54e5f60718293a4b54e5f60718293a4b54e5f60718293a4b5
TAG_AMD64=sha256:5f60718293a4b5c65f60718293a4b5c65f60718293a4b5c65f60718293a4b5c6
TAG_ARM64=sha256:718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8
TAG_REF="$REGISTRY@$TAG_INDEX"
TAG_NAME=pgvector-textsearch-4e5f6071
tag_bin="$work/tag-bin"
mkdir -p "$tag_bin"
cat > "$tag_bin/docker" <<'SH'
#!/usr/bin/env bash
# `docker buildx imagetools create --metadata-file <file> ...`, the one call the step makes.
printf '%s\n' "$*" >> "${TAG_STATE:?}/docker"
[ "$1 $2 $3 $4" = "buildx imagetools create --metadata-file" ] || exit 2
printf '{"containerimage.descriptor": {"digest": "%s"}}\n' "${INDEX_DIGEST:?}" > "$5"
SH
cat > "$tag_bin/crane" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${TAG_STATE:?}/crane"
[ "$1" = tag ] || exit 2
unseen=$(<"$TAG_STATE/unseen")
if [ "$unseen" -gt 0 ]; then
  echo $((unseen - 1)) > "$TAG_STATE/unseen"
  repository=${2%@*}
  echo "Error: fetching \"$2\": GET https://${repository%%/*}/v2/${repository#*/}/manifests/${2#*@}: MANIFEST_UNKNOWN: manifest unknown" >&2
  exit 1
fi
SH
cat > "$tag_bin/sleep" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$1" >> "${TAG_STATE:?}/sleeps"
SH
chmod +x "$tag_bin/docker" "$tag_bin/crane" "$tag_bin/sleep"
tag_state="$work/tag-state"
tag_temp="$work/tag-temp"
run_tag_step() {
  rm -rf "$tag_state" "$tag_temp"
  mkdir -p "$tag_state" "$tag_temp/digests"
  : > "$tag_state/docker"
  : > "$tag_state/crane"
  : > "$tag_state/sleeps"
  : > "$tag_temp/output"
  echo "$2" > "$tag_state/unseen"
  printf '%s\n' "$TAG_AMD64" > "$tag_temp/digests/digest-amd64"
  printf '%s\n' "$TAG_ARM64" > "$tag_temp/digests/digest-arm64"
  set +e
  out=$(cd "$repository" && PATH="$tag_bin:$PATH" TAG_STATE="$tag_state" INDEX_DIGEST="$TAG_INDEX" \
    REGISTRY="$REGISTRY" ROW_DIGEST="$OTHER" PUBLISH="$1" \
    DOCKERFILE=.github/pgvector-textsearch/pgvector-textsearch.Dockerfile \
    PLATFORMS='["linux/amd64","linux/arm64"]' IMAGE_KEY=pgvector-textsearch \
    RUNNER_TEMP="$tag_temp" GITHUB_OUTPUT="$tag_temp/output" GITHUB_STEP_SUMMARY="$tag_temp/summary" \
    bash -e -c "$tag_step" 2>&1)
  status=$?
  set -e
}
tag_calls() {
  local i
  for ((i = 0; i < $1; i++)); do
    printf 'tag %s %s\n' "$TAG_REF" "$TAG_NAME"
  done
}

run_tag_step true 0
check "a tag the registry takes at once: exits 0" "$(is "$status" 0)"
check "  after joining both legs into an index under the staging tag" \
  "$(is "$(cat "$tag_state/docker")" "buildx imagetools create --metadata-file $tag_temp/index-metadata.json --tag $REGISTRY:pgvector-textsearch-index $REGISTRY@$TAG_AMD64 $REGISTRY@$TAG_ARM64")"
check "  tags that index once, under the tag ci_images.py's row_tag gives it" \
  "$(is "$(cat "$tag_state/crane")" "$(tag_calls 1)")"
check "  waits for nothing" "$(is "$(cat "$tag_state/sleeps")" "")"
check "  and records the index" \
  "$(is "$(cat "$tag_temp/output")" "$(printf 'digest=%s\nref=%s' "$TAG_INDEX" "$TAG_REF")")"

run_tag_step true 1
check "a tag crane can write only at its second try: exits 0" "$(is "$status" 0)"
check "  shows crane's own words" "$(contains "$out" 'MANIFEST_UNKNOWN: manifest unknown')"
check "  says it tags again" \
  "$(contains "$out" "^$TAG_REF is not readable yet; tagging it again in 1s$")"
check "  after a wait of one second" "$(is "$(tr '\n' ' ' < "$tag_state/sleeps")" "1 ")"
check "  tags twice" "$(is "$(cat "$tag_state/crane")" "$(tag_calls 2)")"
check "  and records the index" \
  "$(is "$(cat "$tag_temp/output")" "$(printf 'digest=%s\nref=%s' "$TAG_INDEX" "$TAG_REF")")"

run_tag_step true 5
check "a tag crane can write only at its sixth try: exits 0" "$(is "$status" 0)"
check "  after waits of 1, 2, 4, 8 and 16 seconds" \
  "$(is "$(tr '\n' ' ' < "$tag_state/sleeps")" "1 2 4 8 16 ")"
check "  tags six times" "$(is "$(cat "$tag_state/crane")" "$(tag_calls 6)")"
check "  and records the index" \
  "$(is "$(cat "$tag_temp/output")" "$(printf 'digest=%s\nref=%s' "$TAG_INDEX" "$TAG_REF")")"

run_tag_step true 6
check "a tag crane never writes: fails" "$(is "$status" 1)"
check "  naming the index and the tag" \
  "$(contains "$out" "^::error::crane could not tag $TAG_REF as $REGISTRY:$TAG_NAME (its words are above)$")"
check "  after six tries, with waits of 1, 2, 4, 8 and 16 seconds between them" \
  "$(is "$(tr '\n' ' ' < "$tag_state/sleeps")|$(cat "$tag_state/crane")" "1 2 4 8 16 |$(tag_calls 6)")"
check "  and records nothing" "$(is "$(cat "$tag_temp/output")" "")"

run_tag_step false 0
check "a run that published nothing: exits 0" "$(is "$status" 0)"
check "  pushes and tags nothing" "$(is "$(cat "$tag_state/docker")$(cat "$tag_state/crane")" "")"
check "  and records the row's digest" \
  "$(is "$(cat "$tag_temp/output")" "$(printf 'digest=%s\nref=%s' "$OTHER" "$REGISTRY@$OTHER")")"

summary "mirror-ci-images.sh, and the tag step of ci-image-build.yaml, which tags again while the registry does not show the index it pushed"
