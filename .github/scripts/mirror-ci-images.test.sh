#!/usr/bin/env bash
# Tests for `mirror-ci-images.sh`: it copies the rows the package does not hold, it copies no row
# the package already holds, it asks for the row's digest and never an upstream tag, a run whose
# package holds every row reads nothing outside that package, it refuses a library/golang row —
# held or being copied — whose image carries another Go than the row's tag names, it reads which
# repository a row names as .github/scripts/ci_images.py does, it copies nothing and reads no
# registry for a row this repository builds rather than copies, it reads a copied tag again while
# the registry does not show it yet and fails naming the row when it never does, and it fails
# naming the row when a copy lands at another digest. Its `pin-built` mode moves a built row, and
# every tracked file pinning that row's old digest or tag, onto a new digest only when every
# platform ci_images.py registers for the Dockerfile carries this tree's recipe in that
# Dockerfile's own label and gh accepts an attestation of the digest by the registered signer
# workflow of this repository, on a GitHub-hosted runner, at the source ref ci_images.py registers
# for the row (main, for the tar-build row) or at any ref where it registers none; it leaves
# records, binary and untracked files, files a symlink reaches and longer names holding the old
# ones as they were; and a refusal or a failed write leaves the checkout as it was.
#
# NO CASE REACHES THE NETWORK. Every case but the pin-built ones puts a stand-in `crane` first on
# PATH, which reads and writes a stand-in registry under $CRANE_STATE: `tags` is one
# `<reference>\t<digest>` line per tag `crane digest` can read, `upstreams` is one
# `<reference>\t<digest>` line per reference a copy can read, `configs` is one
# `<reference>\t<GOLANG_VERSION>` line per reference `crane config` can read, `package` is one
# digest per line, `copied` is one reference per line the stand-in copied, `references` is
# every reference the stand-in was asked for, in the order it was asked, which is what a case
# reads to say where a run went, `lag`, where a case writes it, is how many reads of a tag a copy
# has just written answer "not found" first, and `stale`, where a case writes it, how many answer
# the digest the tag named before the copy, as a registry does for a moment after a write. The
# stand-in `sleep` beside it waits for nothing and appends each wait it was asked for to `sleeps`,
# so a case reads the waits without taking them. The cases before the last build a miniature
# repository under a temporary directory and symlink the real script, and the reference grammar
# it reads a row with (ci_images.py), into it, so the script under test is the file CI runs: it
# resolves its root from its own path (`cd "$(dirname "$0")/../.."`), which the symlink puts at
# the fixture root.
#
# The last of the mirror's cases is the ordering a copy and the gate keep: the package mode of
# check-ci-images.sh reads which rows the package holds, so the copy for this change must run
# before it. It runs both scripts over the repository's own .github/ci-images.yaml, against a
# stand-in package that holds every row but one, and drives the gate through its documented
# CI_IMAGES_MANIFEST_HEAD seam.
#
# THE PIN-BUILT CASES each run `mirror-ci-images.sh pin-built` in a git checkout of their own,
# $work/<name>/repo, holding the three Dockerfiles ci_images.py registers, the build workflow
# their recipe hashes, a row built from each, and the files that pin one of those rows
# (move_fixture). Their stand-ins are in $work/pin-bin, and their state is beside the checkout,
# in $work/<name>/state, so a snapshot of the whole checkout — every path, its type, its mode,
# and the sha256 of a file's bytes or a symlink's target — holds what pin-built may write and
# nothing else: each refusal compares the snapshot taken before the run with one taken after.
# The stand-in crane answers `crane config --platform <platform> <reference>` from a JSON file
# per digest and platform; the stand-in gh applies each flag of `gh attestation verify` the way
# gh documents it to the JSON attestation records of the state, so a case fails when pin-built
# drops or loosens a flag that restricts which attestation passes, and no case compares an argv.
#
# One case follows the ordering case, and it is not the mirror's: it runs the tag step of the
# publish job of .github/workflows/ci-image-build.yaml, which this test's data holds, from this
# repository's own root, with stand-ins of its own that log under $TAG_STATE. What the paragraphs
# above say of the stand-in crane, $CRANE_STATE and the miniature repositories is not true of it.
#
# Run from anywhere: .github/scripts/mirror-ci-images.test.sh
# CI runs it as the Bazel test //.github/scripts:mirror_ci_images_test.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit
# Every git variable the environment sets goes before any git runs, and every git runs with no
# configuration file of the machine or of the user: GIT_DIR would point pin-built's `git grep` at
# another repository, and a Legion pod sets configuration through GIT_CONFIG_COUNT.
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

# The digests the fixtures use. Made up: nothing is pulled, and what each case reads is the row
# they match.
NATS=sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
BUN=sha256:1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
GOLANG=sha256:3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
OTHER=sha256:9f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a3021
BROWSER=sha256:60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
REGISTRY=ghcr.io/cybermonklabs/legion/ci

# The pin-built cases' rows: each registered Dockerfile, the label its build writes the recipe
# hash into, the platforms its image is built for, the digest its row holds and the digest a
# case moves it to. They are written out here rather than read from ci_images.py, so a change
# to what that file registers is a change these cases see.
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
# The certificate identity of the registered signer workflow, before the `@<ref>` it ran at.
SIGNER=https://github.com/cybermonklabs/legion/$BUILT_WORKFLOW
# Every path a move writes, in the order its `changed` lines name them: the image list and the
# pins pin_consumers writes, sorted.
MOVED=(
  .github/ci-images.yaml
  .github/workflows/ci.yaml
  MODULE.bazel
  bazel/images/tags.bzl
  packages/daemon/docker/worker.Dockerfile
  packages/envoy/internal/testpg/testpg.go
  scripts/e2e/pull.sh
)
# The stage of packages/daemon/docker/worker.Dockerfile that each built image is the base of, as
# the worker image's tar stage is built on the tar-build image.
declare -A STAGE=(
  ["$BROWSER_DOCKERFILE"]=browser
  ["$PGVECTOR_DOCKERFILE"]=pgvector-textsearch
  ["$TAR_DOCKERFILE"]=tar
)

# The stand-in crane: `digest` prints what the registry's tag points at, and exits 1 where it
# points at nothing, as crane does for a tag the registry does not hold. `copy` reads the
# upstream's digest and writes it under the tag, so a copy lands where `upstreams` says, and the
# first `lag` reads of that tag after it answer as crane does for a tag the registry does not hold,
# and the next `stale` reads the digest the tag named before the copy.
# `config` prints an image config of the shape library/golang's own build writes, carrying the
# Go version `configs` gives that reference. Every reference it is asked for, whichever
# subcommand asks, it appends to `references`: that file is what a case reads to say which
# registries a run went to, and a real crane would reach the network for each line of it.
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

# The stand-in for check-ci-images.sh's package reads: 200 for a digest the stand-in package
# holds, and after it the legion.browser-image.source-sha256 label `labels` pairs with that
# digest; 404 for the one row `missing` names until a copy lands it; and 200 for any other digest,
# a pin no row holds, which the real package keeps after its row moves. The label is not
# decoration: the gate's rule 10 reads it back out of a `built` row's image, and refuses a built
# row this stand-in answered a status alone for, since a status alone answers for the manifest
# and not for the label.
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
# .github/workflows/ci-image-build.yaml pushes. The stand-in registry is given no tag and no
# upstream for it: a run that read either would be a run that reached a registry for a row
# nothing copies.
browser_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: .github/docker/browser.Dockerfile
    tag: browser-60718293
    digest: $BROWSER
YAML
}

# run_mirror <root>: runs the script under test against that tree, with the stand-in crane first
# on PATH, setting `out` to its combined output and `status` to its exit code. Not a subshell, so
# both survive the call.
run_mirror() {
  local root=$1
  set +e
  out=$(PATH="$work/bin:$PATH" CRANE_STATE="$root/state" \
    "$root/.github/scripts/mirror-ci-images.sh" 2>&1)
  status=$?
  set -e
}

# The pin-built cases' stand-ins, in a directory of their own so the copying cases' crane above
# stays as it is. Both read the fixture's state from $PIN_STATE and record each call there.
#
# crane answers `crane config --platform <platform> <reference>` and nothing else: from
# registry/<reference>/<platform>.json, the config of the index's child of that platform, or,
# where the reference is an image and no index, from registry/<reference>/image.json whatever
# platform was asked, as crane answers for an image whose manifest lists no platforms. It fails
# as crane does for a reference the registry does not hold and for an index with no child of
# the platform asked. Each call appends `<platform> <reference>` to `crane-calls`.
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

# gh answers `gh attestation verify oci://<repository>@<digest>` over `attestations`, one JSON
# record per line: the subject digest, the certificate's workflow identity
# (https://github.com/<owner>/<repo>/<workflow path>@<ref>), the source repository and ref, and
# the runner, github-hosted or self-hosted. It applies each flag as gh documents it: --repo is
# required and fetches the records of that repository alone; --cert-identity-regex must match the
# identity (Python's re.search, which agrees with Go's RE2 on these patterns); --signer-workflow W
# asks only that the identity start with https://github.com/W, which is gh's prefix rule; with
# neither, the identity must be a workflow of the --repo repository; --deny-self-hosted-runners
# refuses a self-hosted record; and --source-ref must be the record's ref. A digest passes when
# one of its records satisfies every flag given. It refuses a flag it does not know, so what
# decides a run is what the flags pin-built passes restrict. Its refusals are gh 2.98's own words,
# in gh's order: a 404 of the attestations API where --repo holds no record of the digest; then
# the signature check, whose certificate identity holds the identity flags and the runner, and
# which refuses with `verifying with issuer "sigstore.dev"`, naming no field
# (pkg/cmd/attestation/verify/policy.go, verification/sigstore.go); then the certificate's
# extensions, which name a source ref that is not --source-ref (`expected SourceRepositoryRef to
# be <ref>, got <ref>`, verification/extensions.go). With `--format json` it prints each passing
# record's certificate, as gh does. Each call appends its arguments, as a JSON list, to
# `gh-calls`.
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

# tag_of <dockerfile> <digest>: the tag a built row of that Dockerfile and digest carries, its
# file name without .Dockerfile and the first eight hex characters of the digest.
tag_of() {
  local stem=${1##*/}
  echo "${stem%.Dockerfile}-${2:7:8}"
}

# pin_images <browser digest> <pgvector-textsearch digest> <tar-build digest>: an image list
# holding a copied row and a row built from each registered Dockerfile at those digests, each
# with the tag its digest gives it. An empty digest leaves its row out.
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

# pin_consumers <dir> <digest> <tag> <old digest> <old tag> <stage>: writes under <dir> the files
# that pull or pin a built row, at <digest> and <tag> — a job's container inside .github, a
# script, a Go package, the worker image's <stage> stage and MODULE.bazel outside it, and the
# loader tag bazel/images/tags.bzl gives the image — each of them sorted into MOVED. Beside those
# pins, the script and the loaders name another image whose digest or tag holds the old one
# inside a longer word: those lines keep <old digest> and <old tag> whatever <digest> and <tag>
# are, since a move leaves them.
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

# recipe <root> <dockerfile>: the sha256 of that tree's build recipe for <dockerfile>, which the
# build stamps into the image it pushes, under the Dockerfile's label. It is ci_images.py's
# recipe_sha256, the function pin-built holds that label to, so the hash here is the one the
# build writes rather than a second copy of the rule.
recipe() {
  (cd "$1" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=".github/scripts${PYTHONPATH:+:$PYTHONPATH}" \
    DOCKERFILE="$2" python3 -c '
import os

from ci_images import BUILT_WORKFLOW, recipe_sha256

print(recipe_sha256(os.environ["DOCKERFILE"], BUILT_WORKFLOW))
')
}

# image_config <root> <digest> <file> <platform> <label> <sha256>: writes the config the
# stand-in crane answers from <file>.json at <digest> in that fixture's registry — a platform
# for an index's child, `image` for an image that is no index — as an image built for
# <platform> carrying <sha256> in <label>.
image_config() {
  local file="${1%/repo}/state/registry/$REGISTRY@$2/$3.json"
  mkdir -p "$(dirname "$file")"
  printf '{"architecture": "%s", "os": "%s", "config": {"Labels": {"%s": "%s"}}}\n' \
    "${4#*/}" "${4%/*}" "$5" "$6" > "$file"
}

# attest <root> <digest> <identity> <source repository> <source ref> <runner> [policy]: adds to
# that fixture's attestation store a record of <digest>, as gh reads one. A policy of `refused`
# makes gh refuse the record under pin-built's policy whatever its certificate holds.
attest() {
  printf '{"digest": "%s", "identity": "%s", "repository": "%s", "source_ref": "%s", "runner": "%s", "policy": "%s"}\n' \
    "$2" "$3" "$4" "$5" "$6" "${7-}" >> "${1%/repo}/state/attestations"
}

# move_fixture <name> <dockerfile>: a checkout for a move of the row built from <dockerfile>
# onto its NEXT_DIGEST. Echoes its root, $work/<name>/repo; the stand-in state is beside it, in
# $work/<name>/state, and $work/<name>/expected holds each path of MOVED as the move leaves it.
# The checkout holds the three registered Dockerfiles, the build workflow, a row built from each
# (pin_images), the pins of that row (pin_consumers) and, beside them, what a move must leave as
# it is: a file of longer names holding the old ones, a file git reads as text whose bytes are
# not UTF-8, a file git reads as binary for its NUL byte, a tracked symlink to a file outside
# the checkout, a tracked file whose directory became a symlink to a directory outside it, and
# an untracked copy of a pin. The stand-in registry answers each platform registered for
# <dockerfile> at the new digest with this tree's recipe in its label, and the attestation store
# is empty, so the attestation a case adds, or a config it rewrites, decides the run.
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
  # After the index lists third_party/pins/pins.txt, which `git grep` then reads through the
  # symlink its directory became, and before the untracked copy exists.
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

# snapshot <root>: one line per path of that checkout outside .git, sorted: the path, its type,
# its mode, and the sha256 of a file's bytes or a symlink's target. Two snapshots differ when a
# run added, removed, retyped, re-moded or rewrote any path, a staged file it left included.
# .git is left out: git's own reads may refresh its index there, and no move writes it.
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

# same <snapshot> <snapshot> <path>: true when both snapshots hold that path, alike.
same() {
  local was now
  was=$(awk -F'\t' -v path="$3" '$1 == path' <<<"$1")
  now=$(awk -F'\t' -v path="$3" '$1 == path' <<<"$2")
  [ -n "$was" ] && [ "$was" = "$now" ] && echo true || echo false
}

# without_paths <snapshot> <path>...: that snapshot less the lines of those paths.
without_paths() {
  local snapshot=$1
  shift
  awk -F'\t' 'NR == FNR { skip[$0]; next } !($1 in skip)' <(printf '%s\n' "$@") - <<<"$snapshot"
}

# run_pin <root> <argument>...: runs the script under test in that checkout with those
# arguments and the pin-built stand-ins first on PATH, setting `out` and `status` as run_mirror
# does. run_pin_on <PATH> <root> <argument>... runs it under that PATH alone.
run_pin_on() {
  local path=$1 root=$2
  shift 2
  set +e
  out=$(PATH="$path" PIN_STATE="${root%/repo}/state" "$root/.github/scripts/mirror-ci-images.sh" "$@" 2>&1)
  status=$?
  set -e
}
run_pin() { run_pin_on "$work/pin-bin:$PATH" "$@"; }

# path_without <tool>: a directory to be the whole PATH of a run that has every program
# pin-built runs but <tool>: bash, dirname and python3 for the script, the machine's git and the
# two stand-ins. Echoes it. Leaving the stand-ins' directory off PATH is not enough, since the
# machine's PATH can hold a real crane, gh or git.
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

# check_move <root> <dockerfile> <snapshot before the run>: what every move holds. The row and
# each pin of its old digest or tag read as move_fixture's expected tree says, the run names
# those paths and no other, in order, and every other path of the checkout keeps its type, its
# mode and its bytes, as do the files outside it that a symlink reaches. The run read each
# platform registered for the Dockerfile at the new digest, and verified the new digest's
# attestation once.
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

# check_refused <status> <root> <snapshot before the run>: the run exited <status> and left the
# checkout as it was, path for path.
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
# A built row names the Dockerfile .github/workflows/ci-image-build.yaml builds the image from,
# and that workflow pushes it: this script copies nothing for it and asks no registry about it.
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
check "and says what to do" "$(contains "$out" 're-run the ci-images job')"
check "after reading the tag five more times, with waits of 1, 2, 4, 8 and 16 seconds" \
  "$(is "$(tr '\n' ' ' < "$root/state/sleeps")" "1 2 4 8 16 ")"

echo "case: a copy whose tag the registry shows only after a moment"
# A registry can answer "not found" for a tag it has just written. The read after the copy runs
# again after a wait, and the copy is not made again.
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
# A tag that named another digest before the copy can still answer that digest for a moment.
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
# The browser row registers no source ref: a pull request that changes the recipe pins the
# digest image-publish.yaml pushed for it, which is attested at the pull request's merge ref, and
# any ref of this repository passes.
root=$(move_fixture pin-browser "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/pull/2913/merge" cybermonklabs/legion \
  refs/pull/2913/merge github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
check_move "$root" "$BROWSER_DOCKERFILE" "$before"

echo "case: pin-built moves the pgvector-textsearch row, reading both platforms, on a branch's attestation"
# The PostgreSQL image is an index of a linux/amd64 and a linux/arm64 image, and each carries
# the recipe in its own config, so the move reads both. Its row registers no source ref either:
# a branch other than main passes.
root=$(move_fixture pin-pgvector "$PGVECTOR_DOCKERFILE")
attest "$root" "$PGVECTOR_NEXT" "$SIGNER@refs/heads/bump-pgvector-textsearch" cybermonklabs/legion \
  refs/heads/bump-pgvector-textsearch github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$PGVECTOR_DOCKERFILE" "$PGVECTOR_NEXT"
check_move "$root" "$PGVECTOR_DOCKERFILE" "$before"

echo "case: pin-built moves the tar-build row, on main's attestation"
# The tar-build row registers refs/heads/main: it builds the tar stage of the worker image that
# production runs, so only a digest main published moves it.
root=$(move_fixture pin-tar-build "$TAR_DOCKERFILE")
attest "$root" "$TAR_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main github-hosted
before=$(snapshot "$root")
run_pin "$root" pin-built "$TAR_DOCKERFILE" "$TAR_NEXT"
check_move "$root" "$TAR_DOCKERFILE" "$before"
check "moves the worker image's tar stage onto the new digest" \
  "$(contains "$(cat "$root/packages/daemon/docker/worker.Dockerfile")" "^FROM $REGISTRY@$TAR_NEXT AS tar$")"

echo "case: pin-built leaves each record as it was recorded"
# A record says what was true when it was written: a testdata snapshot, which a test compares as
# it was recorded, the history under docs/plans and docs/solutions, and a CHANGELOG.md, which
# only a release writes. Each names the old digest, and the move beside them goes on.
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
# A run over the tree a move left verifies the digest again, since the row alone says nothing of
# what wrote it, and then writes nothing.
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
# The source repository is this one, so --repo alone would pass it. The certificate names
# ci.yaml, which signs no image this repository registers.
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
# gh's --signer-workflow matches a workflow's path as a prefix, which this name passes. The
# identity pin-built asks for names the signer's whole path, up to the `@` of its ref.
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
# Another repository can call this repository's reusable signer workflow, and the certificate
# then names that workflow: --repo reads this repository's attestations alone, and the other
# repository's run stored its attestation in that other repository.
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
# Whoever holds a self-hosted runner can change what it builds, so the signer's name on its
# attestation says nothing of the bytes.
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
# The store attests the row's old digest and not the new one: gh finds an attestation by the
# digest of its subject.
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
# The caller of a reusable workflow names the ref it runs that workflow at, so a run for a feature
# branch that calls ci-image-build.yaml@main carries a certificate naming main, which the
# identity passes. The source ref, which --source-ref alone reads, is the branch the run was for,
# and the tar-build row takes main's alone.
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
# The run was for main, and main's workflow called the signer at refs/heads/main-next, so the
# signer's code is that branch's and not main's: only the identity, held to the whole of main's
# ref, refuses it.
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
# gh refuses this attestation under pin-built's policy with only `verifying with issuer`, and the
# certificate pin-built then reads for its message names the signer at main on a GitHub-hosted
# runner, every field the policy asks for: the read names them and decides nothing.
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
# The configs carry the hash of this tree's pgvector-textsearch recipe, but in the browser
# image's label: a digest is held to the label its own Dockerfile registers.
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
# The amd64 child carries this tree's recipe and the arm64 child another: every registered
# platform is read, and one child of another recipe is a digest this tree did not build.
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
# crane answers for an image that is no index with that image's config whatever platform is
# asked, so the arm64 read gets an amd64 config: the digest has no arm64 image.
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
# A Dockerfile's first row is written by hand: a move moves a row it finds.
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
# The file is in the tree and a row is built from it, and neither gives pin-built the label, the
# platforms and the signer that registering it does.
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
# It stages every new file beside its target before it replaces any, so a directory it cannot
# write in stops it before the first replace. scripts/e2e sorts after every other path it
# writes, so the image list and five pins were staged before that write failed: each staged
# file is removed, and every target keeps its bytes.
root=$(move_fixture pin-partial-write "$BROWSER_DOCKERFILE")
attest "$root" "$BROWSER_NEXT" "$SIGNER@refs/heads/main" cybermonklabs/legion refs/heads/main \
  github-hosted
chmod a-w "$root/scripts/e2e"
before=$(snapshot "$root")
run_pin "$root" pin-built "$BROWSER_DOCKERFILE" "$BROWSER_NEXT"
after=$(snapshot "$root")
staged=$(find "$root" -name '*.pin-built-*')
# Before any check, so the harness's rm -rf can empty the directory however the case ends.
chmod u+w "$root/scripts/e2e"
check "exits 1" "$(is "$status" 1)"
check "names the write that failed" "$(contains "$out" "the write of scripts/e2e/pull.sh failed")"
check "and says no file was written" "$(contains "$out" 'No file was written\.')"
check "leaves the whole checkout as it was" "$(is "$after" "$before")"
check "and no staged file behind" "$(is "$staged" "")"

# replace_fault <root>: puts in that checkout's .github/scripts, which pin-built's PYTHONPATH
# names, a sitecustomize.py that Python loads at start: where PIN_REPLACE_FAIL_AT is N, the Nth
# os.replace of the run fails, and where PIN_RESTORE_FAILS names a path, Path.write_bytes of that
# path fails. Either fails with EPERM, as a replace onto an immutable target does. Nothing else of
# the run changes, so the failure lands in the replace phase, after earlier targets moved.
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
# The image list is replaced first, then the second replace fails: the image list goes back to
# its own bytes, every staged file is removed, and the checkout is as it was.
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
# The same failure, and putting back the image list fails too: the run says that file holds the
# new digest and tag rather than that nothing was written, removes every staged file, and leaves
# every other path as it was.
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
# The copy (image-publish.yaml's ci-images job) runs before the gate's package mode reads the package,
# because that mode reads which rows the package holds. Here the stand-in package holds every
# row of .github/ci-images.yaml but the last one this script copies.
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
# A registry can answer "not found" for a manifest it has just written, and `crane tag` reads the
# image before it writes the tag, so the publish job's tag step tags again after a wait. The step's
# `run:` is read out of the workflow by job and step name and run under `bash -e`, the shell GitHub
# runs a `run:` with where neither the step nor a `defaults.run.shell` names one, from the
# repository root, as the job's checkout leaves it, with the environment the job gives it for the
# pgvector-textsearch image, an index of two platforms. The stand-in docker writes the index
# digest into the metadata file, as buildx does; the stand-in crane fails its first `unseen` tags
# as crane does for a manifest the registry does not show; the stand-in sleep waits for nothing
# and logs each wait. Every stand-in logs its calls under $TAG_STATE, and python3 is the real one,
# which runs ci_images.py's row_tag as the job does.
build_workflow="$repository/.github/workflows/ci-image-build.yaml"
# build_step_run <job> <step name>: that step's `run: |` body, unindented, read as
# release-push.test.sh's workflow_step_run reads it. The job's lines come in on a here-string, not
# a pipe: this awk exits at the body's end, and under pipefail the writing side of a pipe it left
# could fail with SIGPIPE.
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
# run_tag_step <publish> <unseen>: runs the step with PUBLISH=<publish> and crane failing its first
# <unseen> tags, setting `out` to its combined output and `status` to its exit code. Not a
# subshell, so both survive the call. The row it starts from names $OTHER.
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
# tag_calls <n>: what the crane log holds after <n> tags of the index under its row's tag.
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
