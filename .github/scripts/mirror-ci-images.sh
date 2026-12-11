#!/usr/bin/env bash
# Copies every image .github/ci-images.yaml names an upstream for into the package that file's
# `registry:` names, so no CI job fetches an image from a third-party registry
# (sjawhar/legion#2512). `crane copy` keeps the manifest digest, so a copy's digest is its
# upstream's digest, and every consumer names that one string. Registered `built:` rows are
# published by their main-only entry workflows, not copied here.
#
# `pin-built <Dockerfile>` verifies main's image of this tree's registered recipe, then moves
# that row and every tracked text consumer of its old digest. Every refusal precedes writes.
#
# Per row: `crane digest <registry>:<tag>` reads the digest the tag points at now. A tag that
# already points at the row's digest is held, and nothing is copied, so the common run copies
# nothing and takes seconds. Any other answer is copied with
# `crane copy <the row's upstream>@<the row's digest> <registry>:<tag>`, and the same read runs
# again. crane parses that source with go-containerregistry's `name.NewDigest`, which drops a
# tag written before the `@`, so the source names the row's repository at the row's digest
# whatever tag the row's upstream carries. The copy never names the row's upstream tag alone:
# an upstream tag floats, and two runs that read it on different days copy different bytes
# under one mirror tag. A copy that lands at another digest fails, naming the row: a consumer
# pins the digest the row says, and the package now holds other bytes under that tag.
#
# NO READ OF AN UPSTREAM TAG CAN STAND HERE. An upstream tag floats: the bytes
# docker.io/library/nats:2.15.1-alpine names this month are not the bytes it named last month.
# A run that read a row's upstream tag, and refused the row when the answer was not the row's
# digest, could not tell a row written now with a wrong label from a row written long ago with
# a right one. It would fail the second one on every run until a person rewrote the row. The
# two paragraphs below bind a row's label to its bytes, and neither reads a tag.
#
# THE GO CHECK, ON EVERY TAGGED LIBRARY/GOLANG ROW. Everywhere else, which Go a row carries is the
# text of that row's upstream tag (.github/scripts/check-ci-images.sh rules 3 and 7), so a row
# labelled with one Go and holding the digest of another passes every other gate. library/golang
# writes its own version into the image config, so the bytes themselves say which Go they are:
# `crane config --platform linux/amd64 <a reference at the row's digest>` answers a config whose
# `.config.Env` holds GOLANG_VERSION. This run reads it for every library/golang row whose
# upstream names a tag, held or copied, and fails when it is not the version that tag names. A
# library/golang row whose upstream names a digest alone carries no version to compare, so this
# run skips it; rule 7 of check-ci-images.sh refuses any reference on such a row, and rule 3 asks
# for a tagged row at the pin. Where it reads it
# is wherever those bytes are: `crane copy` keeps the manifest digest, so the package's copy and
# the upstream are the same bytes under the same digest, and the answer is the same from either.
# A row the package holds is read in the package, `<registry>@<the row's digest>`, so a run that
# copies nothing — the common one — reads no registry but the package this repository publishes.
# A row this run copies is read at `<the row's upstream>@<the row's digest>` before the copy, so
# bytes whose label is wrong never land in the package; that read is a read of the upstream, as
# the copy beside it is. The read asks for the row's digest and for no tag, so its answer is the
# same on every day. No read of a tag could say as much.
#
# THE BUN SIDE. An oven/bun image declares its version in no part of its config, so no read of
# this kind can hold a Bun row to its label. The builds that run those bytes hold them to the
# pin instead, and both copy .bun-version into the stage: the plugin stage of
# packages/daemon/docker/worker.Dockerfile, whose build script refuses any Bun but the one that
# file pins, and the web stage of packages/envoy/docker/Dockerfile, which refuses a
# `bun --version` that is not that file's content.
#
# It prints one line for each row the package already holds, two for each row it copies (the
# copy it starts, then the digest that copy landed at), one for each row this repository builds
# rather than copies, one more before either copy line for each library/golang row (the
# reference it read and the Go those bytes carry), and one summary line at the end, which
# accounts for every row. It copies with `crane` from PATH (.github/actions/install-crane
# installs it) under a login that may write the package.
#
# Run from anywhere: .github/scripts/mirror-ci-images.sh
# CI runs it in ci.yaml's ci-images job, before the package mode of
# .github/scripts/check-ci-images.sh reads the package in that same job. That job is the one
# copy path. Its tests are in ci.yaml's test job.
set -euo pipefail

cd "$(dirname "$0")/../.."

case "$#:${1:-}" in
  0: | 2:pin-built) ;;
  *) echo 'usage: mirror-ci-images.sh [pin-built <registered-Dockerfile>]' >&2; exit 2 ;;
esac

if ! command -v crane >/dev/null 2>&1; then
  echo "::error file=.github/scripts/mirror-ci-images.sh::crane is not on PATH, and this script copies with it. Run .github/actions/install-crane first." >&2
  exit 1
fi

# Resolve the registered recipe tag, verify every native child and the immutable subject's
# attestation, then prepare all edits before writing any.
pin_built() {
  DOCKERFILE="$1" PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 - <<'PY'
import json
import os
import re
import shutil
import subprocess
from pathlib import Path

import yaml

from ci_images import (
    BUILT, DIGEST, TAG, attestation_verify_args, built_image, publisher_identity,
    recipe_sha256, recipe_tag, row_kind, row_tag, split_reference,
)


def refuse(message):
    raise SystemExit(f"::error::{message}")


def run(*args):
    done = subprocess.run(args, capture_output=True, text=True, check=False)
    if done.returncode:
        refuse(f"{' '.join(args)} exited {done.returncode}: {done.stderr.strip()}")
    return done.stdout.strip()


for tool in ("crane", "gh", "git"):
    if not shutil.which(tool):
        refuse(f"{tool} is not on PATH; pin-built needs it before changing any file")
if run("git", "rev-parse", "--is-inside-work-tree") != "true":
    refuse("pin-built requires a Git worktree")
if Path(run("git", "rev-parse", "--show-toplevel")).resolve() != Path.cwd().resolve():
    refuse("pin-built must run at this script's Git worktree root")
dockerfile = Path(os.environ["DOCKERFILE"]).as_posix()
image = built_image(dockerfile)
if image is None:
    refuse(f"{dockerfile} is not a registered Dockerfile")
images = Path(".github/ci-images.yaml")
original = images.read_bytes().decode("utf-8")
document = yaml.safe_load(original)
if not isinstance(document, dict) or not isinstance(document.get("images"), list):
    refuse(f"{images} must hold a registry and image rows")
registry = document.get("registry")
parts = split_reference(registry) if isinstance(registry, str) else None
if parts is None or parts[2] or parts[3]:
    refuse(f"{images} has no registry repository without a tag or digest")
selected = [
    index for index, row in enumerate(document["images"])
    if (kind := row_kind(row)) and kind[0] == BUILT and Path(kind[1]).as_posix() == dockerfile
]
if len(selected) != 1:
    refuse(f"{len(selected)} rows are built from {dockerfile}; pin-built moves exactly one")
row = document["images"][selected[0]]
old_digest, old_tag = row.get("digest"), row.get("tag")
if not isinstance(old_digest, str) or not DIGEST.fullmatch(old_digest):
    refuse("the selected row has no valid old digest")
if not isinstance(old_tag, str) or not TAG.fullmatch(old_tag):
    refuse("the selected row has no valid old tag")
recipe = recipe_sha256(dockerfile)
tag = recipe_tag(dockerfile, recipe)
print(f"recipe {recipe} of {dockerfile}")
digest = run("crane", "digest", f"{registry}:{tag}")
if not DIGEST.fullmatch(digest):
    refuse(f"{registry}:{tag} returned no valid digest; wait for {image.entry} on main")
for platform in image.platforms:
    config = json.loads(run("crane", "config", "--platform", platform, f"{registry}@{digest}"))
    actual = f"{config.get('os')}/{config.get('architecture')}"
    if actual != platform:
        refuse(f"{registry}@{digest} returned platform {actual}, not {platform}")
    carried = (config.get("config") or {}).get("Labels") or {}
    if carried.get(image.label) != recipe:
        refuse(f"{registry}@{digest} on {platform} has no matching {image.label} recipe label")
repository = "cybermonklabs/legion"
run("gh", *attestation_verify_args(dockerfile, registry, digest, repository))
print(f"verified {registry}@{digest}: attested by {publisher_identity(dockerfile, repository)}")
if digest == old_digest:
    print(f"the row already pins {registry}@{digest}")
    raise SystemExit(0)

# YAML node offsets select this row's own scalar values, not another row or a comment.
tree = yaml.compose(original)
row_lists = [value for key, value in tree.value if key.value == "images"]
if len(row_lists) != 1 or not isinstance(row_lists[0], yaml.SequenceNode):
    refuse("the manifest must have exactly one images sequence")
node = row_lists[0].value[selected[0]]
edits = []
for key, old, new in (
    ("tag", old_tag, row_tag(BUILT, dockerfile, digest)),
    ("digest", old_digest, digest),
):
    values = [value for name, value in node.value if name.value == key]
    if len(values) != 1 or not isinstance(values[0], yaml.ScalarNode) or values[0].value != old:
        refuse(f"the selected row must have exactly one {key} scalar")
    value = values[0]
    edits.append((value.start_mark.index, value.end_mark.index, new))
text = original
for start, end, value in sorted(edits, reverse=True):
    text = text[:start] + value + text[end:]
changed = {images: text.encode("utf-8")}
tracked = subprocess.run(
    ["git", "ls-files", "--stage", "-z"], capture_output=True, check=True,
).stdout
old_pin = re.compile(r"(?<![A-Za-z0-9_])" + re.escape(old_digest) + r"(?![A-Za-z0-9_])")
old_digest_bytes = old_digest.encode("ascii")
for entry in tracked.split(b"\0"):
    if not entry:
        continue
    metadata, name = entry.split(b"\t", 1)
    mode, _, stage = metadata.split()
    if stage != b"0":
        refuse("pin-built refuses an unmerged Git index")
    if mode not in (b"100644", b"100755"):
        continue
    path = Path(os.fsdecode(name))
    if path == images or any(parent.is_symlink() for parent in (path, *path.parents)):
        continue
    content = path.read_bytes()
    if old_digest_bytes not in content or b"\0" in content:
        continue
    try:
        text = content.decode("utf-8")
    except UnicodeDecodeError:
        continue
    replacement = old_pin.sub(digest, text)
    if replacement != text:
        changed[path] = replacement.encode("utf-8")
for path, content in sorted(changed.items(), key=lambda item: item[0].as_posix()):
    path.write_bytes(content)
    print(f"changed {path.as_posix()}")
PY
}

if [ "${1:-}" = pin-built ]; then
  pin_built "$2"
  exit
fi

# The reference grammar is .github/scripts/ci_images.py's, beside this script in the repository
# it copies for, which PYTHONPATH names: the gate reads a row's upstream with the same two
# functions, so a row it counts as the library/golang row is a row this script checks.
# PYTHONDONTWRITEBYTECODE keeps the imports from leaving a __pycache__ in the tree.
rows=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 - <<'PY'
import yaml

from ci_images import BUILT, row_kind, upstream_parts

GOLANG = "library/golang"
# Which kind a row is, is ci_images.row_kind's, the one reader of that every script of this
# repository shares: a row carrying `upstream:` is one this script copies, and a row carrying
# `built:` is one this repository builds. The kind travels to the loop below as the literal
# word row_kind gives, because no constant of this heredoc can reach that loop, and that loop
# tests the same literal: the producing side and the consuming side spell the kind alike on
# purpose. A row row_kind cannot read is left to .github/scripts/check-ci-images.sh, whose rule
# 1 says which of the four shapes it is; this script's own refusal below only has to stop the
# copy.

document = yaml.safe_load(open(".github/ci-images.yaml"))
registry = document["registry"]
for row in document["images"]:
    kind_and_source = row_kind(row)
    if kind_and_source is None:
        raise SystemExit(
            "::error file=.github/ci-images.yaml::a row of this file carries neither a "
            "`upstream:` to copy from nor a `built:` this repository builds, so this copy "
            "cannot tell what to do with it. .github/scripts/check-ci-images.sh's rule 1 says "
            "which shape it is."
        )
    kind, source = kind_and_source
    # Registered publishers push built rows from main; this copy leaves them alone.
    if kind == BUILT:
        print("\t".join((registry, row["tag"], row["digest"], source, kind, "")))
        continue
    # The row's upstream without the digest it may carry, and that same string at the row's
    # digest, which is what the copy asks for: crane drops a tag written before the `@`.
    labelled = source.partition("@")[0]
    reference = f"{labelled}@{row['digest']}"
    # The Go version this row's label claims, empty where the row copies another image or
    # names no tag. The Go a `1.27.1-alpine` tag names is the part before the first `-`, which
    # is how rule 7 of check-ci-images.sh reads the same tag.
    _, repository, tag, _ = upstream_parts(source)
    claimed_go = tag.partition("-")[0] if repository == GOLANG else ""
    print("\t".join((registry, row["tag"], row["digest"], reference, kind, claimed_go)))
PY
)
if [ -z "$rows" ]; then
  echo "::error file=.github/ci-images.yaml::this file holds no row, so there is nothing to copy" >&2
  exit 1
fi

# image_go <reference>: the GOLANG_VERSION of that image's config, which library/golang's own
# build writes there. Prints nothing where the config carries no such entry.
image_go() {
  crane config --platform linux/amd64 "$1" | PYTHONDONTWRITEBYTECODE=1 python3 -c '
import json
import sys

for entry in (json.load(sys.stdin).get("config") or {}).get("Env") or []:
    name, separator, value = entry.partition("=")
    if separator and name == "GOLANG_VERSION":
        print(value)
'
}

check_go() {
  local reference=$1 claimed_go=$2 upstream=$3 carried_go carries
  carried_go=$(image_go "$reference")
  if [ "$carried_go" != "$claimed_go" ]; then
    carries="Go $carried_go"
    [ -n "$carried_go" ] || carries="no GOLANG_VERSION, which every library/golang image declares"
    echo "::error file=.github/ci-images.yaml::$reference carries $carries, and this row's upstream tag names Go $claimed_go. The row's label and its bytes disagree, and every other gate reads the label: it is the row's upstream text that says which Go this image is. That read named $reference, which holds this row's digest. Write the digest $upstream names now, or label this row with the version its digest carries." >&2
    exit 1
  fi
  echo "go     $reference carries Go $carried_go, the version its upstream tag names"
}

held=0
copied=0
built=0
while IFS=$'\t' read -r registry tag digest source kind claimed_go; do
  if [ "$kind" = "built" ]; then
    # Registered publishers push this row. Package mode reads whether its digest exists.
    echo "built  $registry:$tag $digest ($source)"
    built=$((built + 1))
    continue
  fi
  have=$(crane digest "$registry:$tag" 2>/dev/null || true)
  if [ "$have" = "$digest" ]; then
    # The Go check on the package's own copy: `crane copy` kept the manifest digest, so those
    # are this row's bytes under this row's digest, and a run that copies nothing — the common
    # one — reads no registry but the package.
    if [ -n "$claimed_go" ]; then
      check_go "$registry@$digest" "$claimed_go" "${source%@*}"
    fi
    echo "held   $registry:$tag $digest"
    held=$((held + 1))
    continue
  fi
  # The same check at the upstream the copy below reads, and before it: bytes whose label is
  # wrong never land in the package. The copy reads that registry anyway.
  if [ -n "$claimed_go" ]; then
    check_go "$source" "$claimed_go" "${source%@*}"
  fi
  echo "copy   $source -> $registry:$tag"
  crane copy "$source" "$registry:$tag"
  have=$(crane digest "$registry:$tag")
  if [ "$have" != "$digest" ]; then
    echo "::error file=.github/ci-images.yaml::$registry:$tag landed at $have, and the row says $digest. This copy read $source, so the bytes it copied are the row's: another writer moved this tag after the copy. Read the package for what else writes this tag, then re-run the ci-images job." >&2
    exit 1
  fi
  echo "copied $registry:$tag $digest"
  copied=$((copied + 1))
done <<<"$rows"
echo "$held row(s) already in the package, $copied copied, $built built by this repository"
