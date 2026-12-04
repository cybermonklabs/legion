#!/usr/bin/env bash
# Copies every image .github/ci-images.yaml names an upstream for into the package that file's
# `registry:` names, so no CI job fetches an image from a third-party registry
# (sjawhar/legion#2512). `crane copy` keeps the manifest digest, so a copy's digest is its
# upstream's digest, and every consumer names that one string. A row carrying `built:` where a
# copied row carries `upstream:` is an image this repository builds rather than copies:
# .github/workflows/browser-image-publish.yaml pushes it from main, this script copies nothing for it,
# and the package mode of .github/scripts/check-ci-images.sh is what reads whether the package
# holds it.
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
# PIN-BUILT. `.github/scripts/mirror-ci-images.sh pin-built <Dockerfile>` moves the `built:` row
# of that Dockerfile, and every `<registry>@<its digest>` in the files under .github, onto the
# image .github/workflows/browser-image-publish.yaml published from main for the recipe this tree
# holds. It computes the recipe with .github/scripts/ci_images.py's recipe_sha256, reads the
# digest of the tag recipe_tag gives it (`crane digest`), and refuses that image, changing no
# file, unless its legion.browser-image.source-sha256 label carries that recipe (`crane config`)
# and `gh attestation verify` finds an attestation of browser-image-publish.yaml on
# refs/heads/main for its digest: any writer of the package can move a tag or write a label, and
# only main's publisher can make that attestation. The call's arguments are
# .github/scripts/ci_images.py's browser_attestation_verify_args, the same call rule 11 of
# .github/scripts/check-ci-images.sh makes of every `built` row the package holds, so the tool
# that pins an image and the check that refuses one ask GitHub one question. The repository is
# GITHUB_REPOSITORY, else the one `gh repo view` names. It prints `changed <file>` for each file
# it rewrote. Run it from a checkout of main once that workflow's run on the merge that changed
# the recipe is green, and merge what it writes as its own pull request;
# .github/ci-images.yaml's header says the order.
#
# Run from anywhere: .github/scripts/mirror-ci-images.sh
#                    .github/scripts/mirror-ci-images.sh pin-built .github/docker/browser.Dockerfile
# CI runs the copy in ci.yaml's ci-images job, before the package mode of
# .github/scripts/check-ci-images.sh reads the package in that same job. That job is the one
# copy path. A person runs pin-built. Its tests are in ci.yaml's test job.
set -euo pipefail

cd "$(dirname "$0")/../.."

case "$#:${1:-}" in
  0: | 2:pin-built) ;;
  *)
    echo "::error file=.github/scripts/mirror-ci-images.sh::this script takes no argument, which copies, or \`pin-built <Dockerfile>\`, which pins a built row to main's image of its recipe; it was given: $*" >&2
    exit 1
    ;;
esac

if ! command -v crane >/dev/null 2>&1; then
  echo "::error file=.github/scripts/mirror-ci-images.sh::crane is not on PATH, and this script copies with it. Run .github/actions/install-crane first." >&2
  exit 1
fi

# pin_built <Dockerfile>: the PIN-BUILT paragraph above.
pin_built() {
  local dockerfile=$1 plan registry recipe tag old_tag old_digest source_label digest config label repository identity verified
  if ! command -v gh >/dev/null 2>&1; then
    echo "::error file=.github/scripts/mirror-ci-images.sh::gh is not on PATH, and pin-built verifies the image's attestation with it." >&2
    return 1
  fi
  plan=$(DOCKERFILE="$dockerfile" PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 - <<'PY'
import os
from pathlib import Path

import yaml

from ci_images import BUILD_WORKFLOW, BUILT, SOURCE_LABEL, recipe_sha256, recipe_tag, row_kind

dockerfile = os.environ["DOCKERFILE"]
if not Path(dockerfile).is_file():
    raise SystemExit(f"::error::{dockerfile} is not a file of this tree, so it has no recipe to pin")
document = yaml.safe_load(open(".github/ci-images.yaml"))
rows = [
    row
    for row in document["images"]
    if (kind := row_kind(row)) and kind[0] == BUILT and Path(kind[1]) == Path(dockerfile)
]
if len(rows) != 1:
    raise SystemExit(
        f"::error file=.github/ci-images.yaml::{len(rows)} rows of this file are built from "
        f"{dockerfile}, and pin-built moves exactly one"
    )
recipe = recipe_sha256(dockerfile, BUILD_WORKFLOW)
print("\t".join((document["registry"], recipe, recipe_tag(dockerfile, recipe),
                 rows[0]["tag"], rows[0]["digest"], SOURCE_LABEL)))
PY
  )
  IFS=$'\t' read -r registry recipe tag old_tag old_digest source_label <<<"$plan"
  echo "recipe $recipe of $dockerfile"
  if ! digest=$(crane digest "$registry:$tag"); then
    echo "::error::$registry:$tag names no image: .github/workflows/browser-image-publish.yaml has not published this recipe from main. Merge the change to the recipe, wait for that workflow's run on the merge to pass, and run pin-built from a checkout of main." >&2
    return 1
  fi
  if ! config=$(crane config --platform linux/amd64 "$registry@$digest"); then
    echo "::error::crane could not read the config of $registry@$digest, the image $registry:$tag names, so its recipe label is unread." >&2
    return 1
  fi
  label=$(jq -r --arg key "$source_label" '.config.Labels[$key] // ""' <<<"$config")
  if [ "$label" != "$recipe" ]; then
    echo "::error::$registry@$digest, the image $registry:$tag names, carries recipe ${label:-nothing} in its $source_label label, and this tree's recipe is $recipe, so it is not main's image of this recipe." >&2
    return 1
  fi
  repository=${GITHUB_REPOSITORY:-}
  if [ -z "$repository" ] && ! repository=$(gh repo view --json nameWithOwner --jq .nameWithOwner); then
    echo "::error::gh could not name this checkout's repository; set GITHUB_REPOSITORY to <owner>/<name>." >&2
    return 1
  fi
  identity="https://github.com/$repository/.github/workflows/browser-image-publish.yaml@refs/heads/main"
  if ! verified=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 -c '
import os
import sys

from ci_images import browser_attestation_verify_args

# gh takes this process over, so the status and the output the shell reads are its own.
os.execvp("gh", ["gh", *browser_attestation_verify_args(*sys.argv[1:])])
' "$registry" "$digest" "$repository" 2>&1); then
    echo "::error::$registry@$digest has no attestation that GitHub verifies as made by $identity, so nothing says main built it. gh said: $(tr '\n' ' ' <<<"$verified")" >&2
    return 1
  fi
  echo "verified $registry@$digest: attested by $identity"
  if [ "$digest" = "$old_digest" ]; then
    echo "the row already pins $registry@$digest"
    return 0
  fi
  REGISTRY="$registry" DOCKERFILE="$dockerfile" OLD_TAG="$old_tag" OLD_DIGEST="$old_digest" \
    DIGEST="$digest" PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 - <<'PY'
import os
from pathlib import Path

from ci_images import BUILT, row_tag

registry, old_digest, digest = os.environ["REGISTRY"], os.environ["OLD_DIGEST"], os.environ["DIGEST"]
images = Path(".github/ci-images.yaml")
text = images.read_text()
# The row's own two lines. Rule 2 of check-ci-images.sh holds one tag and one digest to one row,
# so each line is in the file once.
for old, new in (
    (f"tag: {os.environ['OLD_TAG']}\n", f"tag: {row_tag(BUILT, os.environ['DOCKERFILE'], digest)}\n"),
    (f"digest: {old_digest}\n", f"digest: {digest}\n"),
):
    if text.count(old) != 1:
        raise SystemExit(f"::error file={images}::`{old.strip()}` is in this file {text.count(old)} times, and pin-built rewrites it once")
    text = text.replace(old, new)
changed = {images: text}
# Every pin of the old digest under .github, read as files and never through a symbolic link.
old_reference, new_reference = f"{registry}@{old_digest}", f"{registry}@{digest}"
for directory, _, names in os.walk(".github"):
    for name in names:
        path = Path(directory, name)
        if path == images or path.is_symlink():
            continue
        try:
            content = path.read_text()
        except UnicodeDecodeError:
            continue
        if old_reference in content:
            changed[path] = content.replace(old_reference, new_reference)
for path, content in sorted(changed.items()):
    path.write_text(content)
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
    # A row this repository builds names a Dockerfile where a copied row names an upstream, and
    # nothing here copies it: .github/workflows/browser-image-publish.yaml pushes it from main. That
    # Dockerfile goes in the source column, so the line the loop below prints names the thing
    # that exists, and the kind column is what keeps the row away from `crane copy`.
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

# check_go <reference> <the Go the row's upstream tag names> <the row's upstream>: holds the
# bytes at <reference> to the row's label, and fails naming the row where they carry another Go.
# <reference> holds the row's digest, in the package or at the upstream, and the message names
# it, so a refusal says which copy of those bytes was read.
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
    # Nothing to copy, and nothing to read: .github/workflows/browser-image.yaml builds this
    # row's image and pushes it into the package, so this script writes no tag for it and
    # `crane digest` here would read one nothing writes. `check-ci-images.sh package` is what
    # reads whether the package holds this row, as it does for every other row.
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
