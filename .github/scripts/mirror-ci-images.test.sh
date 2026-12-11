#!/usr/bin/env bash
# Tests for `mirror-ci-images.sh`: it copies the rows the package does not hold, it copies no row
# the package already holds, it asks for the row's digest and never an upstream tag, a run whose
# package holds every row reads nothing outside that package, it refuses a library/golang row —
# held or being copied — whose image carries another Go than the row's tag names, it reads which
# repository a row names as .github/scripts/ci_images.py does, it copies nothing and reads no
# registry for a row this repository builds rather than copies, and it fails naming the row
# when a copy lands at another digest.
#
# NO CASE REACHES THE NETWORK. Every case puts a stand-in `crane` first on PATH, which reads and
# writes a stand-in registry under $CRANE_STATE: `tags` is one `<reference>\t<digest>` line per
# tag `crane digest` can read, `upstreams` is one `<reference>\t<digest>` line per reference a
# copy can read, `configs` is one `<reference>\t<GOLANG_VERSION>` line per reference
# `crane config` can read, `package` is one digest per line, `copied` is one reference per line
# the stand-in copied, and `references` is every reference the stand-in was asked for, in the
# order it was asked, which is what a case reads to say where a run went. The cases before the
# last build a miniature repository under a temporary directory and symlink the real script, and
# the reference grammar it reads a row with (ci_images.py), into it, so the script under test is
# the file CI runs: it resolves its root from its own path (`cd "$(dirname "$0")/../.."`), which
# the symlink puts at the fixture root.
#
# The last case is the ordering ci.yaml's ci-images job keeps: the package mode of
# check-ci-images.sh reads which rows the package holds, so the copy for this change must run
# before it. It runs both scripts over the repository's own .github/ci-images.yaml, against a
# stand-in package that holds every row but one, and drives the gate through its documented
# CI_IMAGES_MANIFEST_HEAD seam.
#
# Run from anywhere: .github/scripts/mirror-ci-images.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

while read -r name; do unset "$name"; done < <(compgen -e GIT_)
while read -r name; do unset "$name"; done < <(compgen -e LEGION_)
unset RECIPE_BASE CI_BASE_SHA
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }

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

# The stand-in crane: `digest` prints what the registry's tag points at, and exits 1 where it
# points at nothing, as crane does for a tag the registry does not hold. `copy` reads the
# upstream's digest and writes it under the tag, so a copy lands where `upstreams` says.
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
    platform=$2
    shift 2
    # The reference comes last, after the platform the branch above read off the front.
    printf '%s\n' "${1:-}" >> "$state/references"
    if [ -f "$state/pin-mode" ]; then
      printf '%s\n' "$platform" >> "$state/platforms"
      [ "${1:-}" = "$(cat "$state/immutable")" ] || exit 1
      cat "$state/config-${platform#*/}.json"
      exit
    fi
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
# main's registered browser publisher pushes. The stand-in registry is given no tag and no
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
# A built row names its registered Dockerfile. Main's publisher pushes it:
# this script copies nothing for it and asks no registry about it.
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

echo "case: the gate's rule 9 before the copy, and after it"
# ci.yaml's ci-images job runs this script and then the gate's package mode, in that order,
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

from ci_images import recipe_sha256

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
            recipe = recipe_sha256(row["built"])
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

# ---------------------------------------------------------------- per-image pin-built
cat > "$work/bin/gh" <<'PY'
#!/usr/bin/env python3
import json
import os
import sys
from pathlib import Path
state = Path(os.environ["CRANE_STATE"])
args = sys.argv[1:]
with (state / "gh-calls").open("a") as calls:
    calls.write(json.dumps(args) + "\n")
if args != json.loads((state / "expected-argv.json").read_text()):
    sys.exit("gh: verification policy differs from the registered main-only signer")
attestation = json.loads((state / "attestation.json").read_text())
if (
    attestation.get("subject") != args[2]
    or attestation.get("identity") != args[6]
    or attestation.get("ref") != "refs/heads/main"
    or attestation.get("runner") != "github-hosted"
):
    sys.exit("gh: no attestation satisfies this subject, signer, source ref and runner policy")
print("verified")
PY
chmod +x "$work/bin/gh"

pin_snapshot() {
  python3 - "$1" <<'PY'
import hashlib
import json
import os
import stat
import sys
from pathlib import Path
root = Path(sys.argv[1])
files = {}
for directory, dirs, names in os.walk(root):
    dirs[:] = [name for name in dirs if name not in (".git", "state")]
    for name in names:
        path = Path(directory, name)
        mode = stat.S_IMODE(path.lstat().st_mode)
        files[path.relative_to(root).as_posix()] = (
            [mode, "link", os.readlink(path)] if path.is_symlink()
            else [mode, hashlib.sha256(path.read_bytes()).hexdigest()]
        )
print(json.dumps(files, sort_keys=True))
PY
}

pin_fixture() {
  local root image=$2
  root=$(fixture "$1")
  browser_row "$root"
  mkdir -p "$root/.github/docker" "$root/.github/pgvector-textsearch" \
    "$root/.github/workflows" "$root/scripts" "$root/configs" "$root/packages/pins" "$root/tests"
  cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
    tag: pgvector-textsearch-718293a4
    digest: sha256:718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8
YAML
  printf 'FROM %s@%s\n' "$REGISTRY" "$NATS" > "$root/.github/docker/browser.Dockerfile"
  cp "$root/.github/docker/browser.Dockerfile" \
    "$root/.github/pgvector-textsearch/pgvector-textsearch.Dockerfile"
  printf '# browser build\n' > "$root/.github/workflows/browser-image.yaml"
  printf '# PostgreSQL build\n' > "$root/.github/workflows/ci-image-build.yaml"
  printf '# browser probe\n' > "$root/.github/scripts/browser-image.sh"
  printf '# PostgreSQL probe\n' > "$root/.github/scripts/pgvector-textsearch-image.sh"
  : > "$root/state/pin-mode"
  : > "$root/state/platforms"
  : > "$root/state/gh-calls"
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" \
    python3 - "$root" "$image" "$OTHER" <<'PY'
import json
import os
import sys
from pathlib import Path
from ci_images import built_image, recipe_sha256, recipe_tag
root, selected, digest = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
os.chdir(root)
dockerfile = (
    ".github/docker/browser.Dockerfile" if selected == "browser"
    else ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile"
)
image = built_image(dockerfile)
recipe = recipe_sha256(dockerfile)
registry = "ghcr.io/cybermonklabs/legion/ci"
signer = (
    ".github/workflows/browser-image-publish.yaml" if selected == "browser"
    else ".github/workflows/ci-image-build.yaml"
)
identity = f"https://github.com/cybermonklabs/legion/{signer}@refs/heads/main"
subject = f"oci://{registry}@{digest}"
state = Path("state")
state.joinpath("dockerfile").write_text(dockerfile)
state.joinpath("immutable").write_text(f"{registry}@{digest}")
state.joinpath("tags").write_text(f"{registry}:{recipe_tag(dockerfile, recipe)}\t{digest}\n")
state.joinpath("expected-argv.json").write_text(json.dumps([
    "attestation", "verify", subject, "--repo", "cybermonklabs/legion",
    "--cert-identity", identity, "--source-ref", "refs/heads/main",
    "--deny-self-hosted-runners",
]))
state.joinpath("attestation.json").write_text(json.dumps({
    "subject": subject, "identity": identity, "ref": "refs/heads/main", "runner": "github-hosted",
}))
for platform in image.platforms:
    os_name, arch = platform.split("/")
    state.joinpath(f"config-{arch}.json").write_text(json.dumps({
        "os": os_name, "architecture": arch, "config": {"Labels": {image.label: recipe}},
    }))
old = (
    "sha256:60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7"
    if selected == "browser" else
    "sha256:718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8"
)
consumers = {
    ".github/workflows/service.yaml": f"jobs:\n  test:\n    services:\n      db:\n        image: {registry}@{old}\n",
    ".github/scripts/same.sh": f"# inside .github\nimage={registry}@{old}\n",
    "scripts/same.sh": f"# outside .github\nimage={registry}@{old}\n",
    ".bazelrc": f"# image: {registry}@{old}\n",
    "configs/compose.yaml": f"services:\n  db:\n    image: {registry}@{old}\n",
    "configs-a.yaml": f"image: {registry}@{old}\n",
    "packages/pins/image.go": f'package pins\nconst Image = "{registry}@{old}"\n',
    "tests/bare.txt": f"{old}\n{old}f\n",
}
for name, text in consumers.items():
    Path(name).write_text(text)
Path("tests/binary.dat").write_bytes(b"\xff" + old.encode())
Path("tests/nul.dat").write_bytes(b"\0" + old.encode())
Path("tests/linked").symlink_to("../scripts/same.sh")
state.joinpath("consumers.json").write_text(json.dumps(consumers))
state.joinpath("old-digest").write_text(old)
PY
  printf '/state/\n' > "$root/.gitignore"
  chmod +x "$root/scripts/same.sh"
  git_fixture -C "$root" init -q
  git_fixture -C "$root" add .
  git_fixture -C "$root" commit -qm fixture
  cp "$root/scripts/same.sh" "$root/untracked.sh"
  echo "$root"
}

run_pin() {
  local root=$1
  shift
  set +e
  out=$(PATH="$work/bin:$PATH" CRANE_STATE="$root/state" \
    GITHUB_REPOSITORY=untrusted/other \
    "$root/.github/scripts/mirror-ci-images.sh" pin-built "$@" 2>&1)
  status=$?
  set -e
}

for image in browser pgvector-textsearch; do
  echo "case: pin-built moves every tracked $image consumer"
  root=$(pin_fixture "pin-$image" "$image")
  dockerfile=$(cat "$root/state/dockerfile")
  run_pin "$root" "./$dockerfile"
  check "the verified image pins successfully" "$(is "$status" 0)"
  result=$(python3 - "$root" "$OTHER" <<'PY'
import json
import sys
from pathlib import Path
root, digest = Path(sys.argv[1]), sys.argv[2]
state = root / "state"
old = state.joinpath("old-digest").read_text()
consumers = json.loads(state.joinpath("consumers.json").read_text())
for name, original in consumers.items():
    expected = original.replace(old, digest) if name != "tests/bare.txt" else f"{digest}\n{old}f\n"
    assert root.joinpath(name).read_text() == expected, name
assert root.joinpath("untracked.sh").read_text() == consumers["scripts/same.sh"]
assert root.joinpath("tests/binary.dat").read_bytes() == b"\xff" + old.encode()
assert root.joinpath("tests/nul.dat").read_bytes() == b"\0" + old.encode()
assert root.joinpath("tests/linked").is_symlink()
assert root.joinpath("tests/linked").readlink().as_posix() == "../scripts/same.sh"
print("\n".join(f"changed {name}" for name in sorted([".github/ci-images.yaml", *consumers])))
PY
  )
  check "all and only planned paths are reported in sorted order" \
    "$(is "$(grep '^changed ' <<< "$out")" "$result")"
  if [ "$image" = browser ]; then expected=linux/amd64; else expected=$'linux/amd64\nlinux/arm64'; fi
  check "every native platform was read" "$(is "$(cat "$root/state/platforms")" "$expected")"
  before=$(pin_snapshot "$root")
  run_pin "$root" "$dockerfile"
  check "already-pinned still verifies successfully" "$(is "$status" 0)"
  check "already-pinned writes no files" "$(is "$(pin_snapshot "$root")" "$before")"
  check "already-pinned makes a second attestation verification" \
    "$(is "$(wc -l < "$root/state/gh-calls")" 2)"

  for refusal in missing-tag invalid-digest missing-label wrong-label wrong-platform \
    missing-child unreadable-child missing-attestation wrong-attestation wrong-ref cross-image self-hosted bad-row; do
    echo "case: $image refuses $refusal without writes"
    root=$(pin_fixture "pin-$image-$refusal" "$image")
    dockerfile=$(cat "$root/state/dockerfile")
    python3 - "$root" "$refusal" "$image" <<'PY'
import json
import sys
from pathlib import Path
root, refusal, image = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
state = root / "state"
if refusal == "missing-tag":
    state.joinpath("tags").write_text("")
elif refusal == "invalid-digest":
    path = state / "tags"
    path.write_text(path.read_text().split("\t")[0] + "\tinvalid\n")
elif refusal in ("missing-label", "wrong-label", "wrong-platform", "missing-child", "unreadable-child"):
    arch = "arm64" if image != "browser" and refusal in ("missing-child", "unreadable-child") else "amd64"
    path = state / f"config-{arch}.json"
    if refusal == "missing-child":
        path.unlink()
    elif refusal == "unreadable-child":
        path.write_text("not JSON")
    else:
        config = json.loads(path.read_text())
        if refusal == "missing-label":
            config["config"]["Labels"] = {}
        elif refusal == "wrong-label":
            config["config"]["Labels"] = {key: "wrong" for key in config["config"]["Labels"]}
        else:
            config["architecture"] = "wrong"
        path.write_text(json.dumps(config))
elif refusal == "bad-row":
    path = root / ".github/ci-images.yaml"
    text = path.read_text()
    old = state.joinpath("old-digest").read_text()
    path.write_text(text.replace(f"digest: {old}", f"digest: {old}\n    digest: {old}"))
else:
    path = state / "attestation.json"
    attestation = json.loads(path.read_text())
    if refusal == "missing-attestation":
        attestation = {}
    elif refusal == "wrong-attestation":
        attestation["subject"] = "oci://another/image@sha256:" + "0" * 64
    elif refusal == "wrong-ref":
        # An image attested on a PR, even with plausible recipe labels, must never be pinned.
        digest = "sha256:b12f94e6637c3358b843a67f785cf7b21265b7f57f9b85a7b231f39cb0cc157f"
        tag = state.joinpath("tags").read_text().split("\t")[0]
        state.joinpath("tags").write_text(f"{tag}\t{digest}\n")
        state.joinpath("immutable").write_text(f"ghcr.io/cybermonklabs/legion/ci@{digest}")
        args = json.loads(state.joinpath("expected-argv.json").read_text())
        args[2] = f"oci://ghcr.io/cybermonklabs/legion/ci@{digest}"
        state.joinpath("expected-argv.json").write_text(json.dumps(args))
        attestation["subject"] = args[2]
        attestation["ref"] = "refs/pull/123/merge"
    elif refusal == "cross-image":
        other = "ci-image-build.yaml" if image == "browser" else "browser-image-publish.yaml"
        attestation["identity"] = f"https://github.com/cybermonklabs/legion/.github/workflows/{other}@refs/heads/main"
    else:
        attestation["runner"] = "self-hosted"
    path.write_text(json.dumps(attestation))
PY
    before=$(pin_snapshot "$root")
    run_pin "$root" "$dockerfile"
    check "the invalid publication refuses" "$(is "$(is "$status" 0)" false)"
    check "the complete tree is unchanged, keyed by relative path" \
      "$(is "$(pin_snapshot "$root")" "$before")"
    if [ "$refusal" = missing-tag ]; then
      check "a missing recipe tag makes no gh call" "$(is "$(cat "$root/state/gh-calls")" "")"
    fi
  done
done

echo "case: pin-built rejects bad arguments and a non-Git tree"
root=$(fixture pin-no-git)
before=$(pin_snapshot "$root")
run_pin "$root" .github/docker/browser.Dockerfile
check "a non-Git tree refuses" "$(is "$(is "$status" 0)" false)"
check "non-Git refusal changes no files" "$(is "$(pin_snapshot "$root")" "$before")"
root=$(pin_fixture pin-bad-arguments browser)
before=$(pin_snapshot "$root")
for arguments in "" unregistered.Dockerfile; do
  run_pin "$root" "$arguments"
  check "an unregistered or empty Dockerfile refuses" "$(is "$(is "$status" 0)" false)"
  check "bad Dockerfile changes no files" "$(is "$(pin_snapshot "$root")" "$before")"
done
run_pin "$root" .github/docker/browser.Dockerfile extra
check "extra arguments refuse" "$(is "$(is "$status" 0)" false)"
check "argument-count refusal changes no files" "$(is "$(pin_snapshot "$root")" "$before")"

echo "case: missing pin-built tools refuse without writes"
root=$(pin_fixture pin-missing-tools browser)
before=$(pin_snapshot "$root")
for missing in crane gh git python3; do
  tools="$work/no-$missing"
  mkdir -p "$tools"
  for tool in bash dirname python3 git; do
    if [ "$tool" != "$missing" ]; then ln -s "$(command -v "$tool")" "$tools/$tool"; fi
  done
  if [ "$missing" != crane ]; then ln -s "$work/bin/crane" "$tools/crane"; fi
  if [ "$missing" != gh ]; then ln -s "$work/bin/gh" "$tools/gh"; fi
  set +e
  out=$(PATH="$tools" CRANE_STATE="$root/state" \
    "$root/.github/scripts/mirror-ci-images.sh" pin-built .github/docker/browser.Dockerfile 2>&1)
  status=$?
  set -e
  check "missing $missing refuses" "$(is "$(is "$status" 0)" false)"
  check "missing $missing writes no files" "$(is "$(pin_snapshot "$root")" "$before")"
done

echo "case: real-tree pin-built followed by tree mode"
root="$work/real-tree"
python3 - "$repository" "$root" <<'PY'
import shutil
import sys
shutil.copytree(sys.argv[1], sys.argv[2], ignore=shutil.ignore_patterns(
    ".git", ".jj", "node_modules", ".venv", "vendor", ".legion", ".codegraph", "__pycache__", "bazel-*",
))
PY
mkdir -p "$root/state"
printf '/state/\n' >> "$root/.gitignore"
git_fixture -C "$root" init -q
git_fixture -C "$root" add .
git_fixture -C "$root" commit -qm fixture
# Set up only registry data; the actual recipes, manifest and consumers stay as copied.
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 - "$root" "$OTHER" <<'PY'
import json
import os
import sys
from pathlib import Path
from ci_images import built_image, recipe_sha256, recipe_tag
os.chdir(sys.argv[1])
digest = sys.argv[2]
dockerfile = ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile"
image = built_image(dockerfile)
recipe = recipe_sha256(dockerfile)
registry = "ghcr.io/cybermonklabs/legion/ci"
state = Path("state")
state.joinpath("pin-mode").touch()
state.joinpath("platforms").touch()
state.joinpath("gh-calls").touch()
state.joinpath("references").touch()
state.joinpath("immutable").write_text(f"{registry}@{digest}")
state.joinpath("tags").write_text(f"{registry}:{recipe_tag(dockerfile, recipe)}\t{digest}\n")
identity = "https://github.com/cybermonklabs/legion/.github/workflows/ci-image-build.yaml@refs/heads/main"
subject = f"oci://{registry}@{digest}"
state.joinpath("expected-argv.json").write_text(json.dumps([
    "attestation", "verify", subject, "--repo", "cybermonklabs/legion", "--cert-identity",
    identity, "--source-ref", "refs/heads/main", "--deny-self-hosted-runners",
]))
state.joinpath("attestation.json").write_text(json.dumps({
    "subject": subject, "identity": identity, "ref": "refs/heads/main", "runner": "github-hosted",
}))
for platform in image.platforms:
    system, arch = platform.split("/")
    state.joinpath(f"config-{arch}.json").write_text(json.dumps({
        "os": system, "architecture": arch, "config": {"Labels": {image.label: recipe}},
    }))
PY
run_pin "$root" .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
check "the real-tree mover succeeds" "$(is "$status" 0)"
set +e
out=$("$root/.github/scripts/check-ci-images.sh" tree 2>&1)
status=$?
set -e
check "the moved real tree passes tree mode" "$(is "$status" 0)"
if [ "$status" -ne 0 ]; then printf '%s\n' "$out"; fi

summary "mirror-ci-images.sh"
