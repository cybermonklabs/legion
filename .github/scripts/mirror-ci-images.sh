#!/usr/bin/env bash
# Copies every image .github/ci-images.yaml names an upstream for into the package that file's
# `registry:` names, so no CI job fetches an image from a third-party registry
# (sjawhar/legion#2512). `crane copy` keeps the manifest digest, so a copy's digest is its
# upstream's digest, and a consumer that pins the row pins that one string. A row carrying
# `built:` where a copied row carries `upstream:` is an image this repository builds rather than
# copies: .github/workflows/ci-image-build.yaml builds and pushes it, or, for a BUILD.bazel
# .github/scripts/ci_images.py's BAZEL_IMAGES registers, the workflow that entry names; this
# script copies nothing for it, and the package mode of .github/scripts/check-ci-images.sh is
# what reads whether the package holds it.
#
# Per row: `crane digest <registry>:<tag>` reads the digest the tag points at now. A tag that
# already points at the row's digest is held, and nothing is copied, so the common run copies
# nothing and takes seconds. Any other answer is copied with
# `crane copy <the row's upstream>@<the row's digest> <registry>:<tag>`. crane parses that source
# with go-containerregistry's `name.NewDigest`, which drops a tag written before the `@`, so the
# source names the row's repository at the row's digest whatever tag the row's upstream carries.
# The copy never names the row's upstream tag alone: an upstream tag floats, and two runs that
# read it on different days copy different bytes under one mirror tag. After the copy the same
# read runs again, up to six times with waits of 1, 2, 4, 8 and 16 seconds between them, until the
# tag names the row's digest: a registry can answer "not found", or the digest the tag named
# before, for a moment after it wrote the tag. A copy whose tag still names another digest after
# those reads fails, naming the row: a consumer moved onto the row pins the digest the row says,
# and the package now holds other bytes under that tag. So does one whose tag none of those reads
# could resolve.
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
# copy it starts, then the digest that copy landed at) and one between them for each read of the
# copied tag that has to wait, one for each row this repository builds
# rather than copies, one more before either copy line for each library/golang row (the
# reference it read and the Go those bytes carry), and one summary line at the end, which
# accounts for every row. It copies with `crane` from PATH (.github/actions/install-crane
# installs it) under a login that may write the package.
#
# Run from anywhere: .github/scripts/mirror-ci-images.sh
# CI runs it in the ci-images job of .github/workflows/image-publish.yaml, on each push to main
# and on a dispatch of any branch: that job is the one copy path. The package mode of
# .github/scripts/check-ci-images.sh, the Bazel test //.github/scripts:check_ci_images_package,
# reads the package after it.
#
# PIN-BUILT. `mirror-ci-images.sh pin-built <dockerfile> <digest>` moves the built row of a
# Dockerfile .github/scripts/ci_images.py registers onto a digest a run of image-publish.yaml
# pushed, and copies nothing. It first reads, with `crane config`, every platform
# BUILT_IMAGES registers for that Dockerfile: each must be at that digest and carry, in the
# Dockerfile's recipe label, the recipe hash of this tree. It then runs
# `gh attestation verify` with ci_images.attestation_verify_args: the digest must carry an
# attestation that the registered signer workflow of this repository made on a GitHub-hosted
# runner, at the row's source ref when BUILT_IMAGES names one. Only then does it write the row's
# new `digest:` and `tag:`, and every tracked text file of the repository that pulls or pins the
# image by the old digest or the old tag, such as bazel/images/tags.bzl, MODULE.bazel and the tar
# stage of packages/daemon/docker/worker.Dockerfile, onto the new ones. A record keeps its
# bytes: a file under a testdata directory, which a test compares as it was recorded, the history
# under docs/plans and docs/solutions, and a CHANGELOG.md, which only a release writes. It writes
# every file or none: a refusal or a write that fails leaves the tree as it was, and where putting
# back a replaced file fails too, the refusal names each file left holding the new digest or tag.
# It adds no row: a Dockerfile's first row is written by hand. gh 2.98 refuses a certificate
# identity or a self-hosted runner with only `verifying with issuer`, which names no field, so a
# refusal of the attestation adds the signer workflow, source ref and runner of each attestation gh
# finds for the digest with --repo alone, a read that decides nothing.
# `pin-built <BUILD.bazel> <digest>` moves the row of a BUILD.bazel BAZEL_IMAGES registers the
# same way, with no recipe label to read: each registered platform must be at the digest and
# carry the revision and version labels BAZEL_ROW_FIELDS names, gh must accept the digest as
# attested by the registered signer at its source ref, and the row's new tag is the signer's tag
# for the commit that attestation names, which the package must hold at the digest. It writes
# the row's `git_commit` (the revision's first 7 characters) and `version` beside its tag and
# digest.
# A person runs it at the root of a checkout, with crane, gh and git on PATH, after the
# dispatch of image-publish.yaml, or for the tar-build row the push to main, prints the digest.
set -euo pipefail

cd "$(dirname "$0")/../.."

case "$#:${1:-}" in
  0:) ;;
  3:pin-built) ;;
  *)
    echo "usage: .github/scripts/mirror-ci-images.sh [pin-built <registered Dockerfile or BUILD.bazel> <sha256 digest>]" >&2
    exit 2
    ;;
esac

if ! command -v crane >/dev/null 2>&1; then
  echo "::error file=.github/scripts/mirror-ci-images.sh::crane is not on PATH, and this script copies with it. Run .github/actions/install-crane first." >&2
  exit 1
fi

pin_built() {
  DOCKERFILE="$1" DIGEST="$2" PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts${PYTHONPATH:+:$PYTHONPATH} python3 - <<'PY'
import json
import os
import re
import shutil
import stat
import subprocess
import tempfile
from pathlib import Path

import yaml

from ci_images import (
    BAZEL_IMAGES, BAZEL_ROW_FIELDS, BUILT, BUILT_IMAGES, BUILT_WORKFLOW, DIGEST, REPOSITORY,
    attestation_verify_args, bazel_image, built_image, publisher_identity, recipe_sha256,
    row_kind, row_tag, split_reference,
)

IMAGES = Path(".github/ci-images.yaml")


def refuse(message):
    message = message.rstrip()
    ending = "" if message.endswith(".") else "."
    raise SystemExit(f"::error file={IMAGES}::pin-built: {message}{ending} No file was written.")


def run(*args):
    done = subprocess.run(args, capture_output=True, text=True, check=False)
    if done.returncode:
        refuse(f"`{' '.join(args)}` exited {done.returncode}: {done.stderr.strip()}")
    return done.stdout


for tool in ("crane", "gh", "git"):
    if shutil.which(tool) is None:
        refuse(f"{tool} is not on PATH.")
if run("git", "rev-parse", "--is-inside-work-tree").strip() != "true":
    refuse("it runs in a Git checkout, and this directory is not one.")
if Path(run("git", "rev-parse", "--show-toplevel").strip()).resolve() != Path.cwd().resolve():
    refuse("it runs at the root of the checkout that holds this script.")
if run("git", "ls-files", "--unmerged"):
    refuse("the Git index holds unmerged paths; resolve them first.")

dockerfile = Path(os.environ["DOCKERFILE"]).as_posix()
digest = os.environ["DIGEST"]
image = built_image(dockerfile)
bazel = bazel_image(dockerfile)
if image is None and bazel is None:
    refuse(
        f"{dockerfile} is none of the Dockerfiles BUILT_IMAGES registers ({', '.join(BUILT_IMAGES)}) "
        f"and none of the BUILD.bazel files BAZEL_IMAGES registers ({', '.join(BAZEL_IMAGES)})."
    )
if not DIGEST.fullmatch(digest):
    refuse(f"{digest} is not a sha256 manifest digest.")

original = IMAGES.read_text()
document = yaml.safe_load(original)
registry = document.get("registry") if isinstance(document, dict) else None
parts = split_reference(registry) if isinstance(registry, str) else None
if parts is None or parts[2] or parts[3] or not isinstance(document.get("images"), list):
    refuse(f"{IMAGES} holds no `registry:` repository and `images:` list.")
selected = [
    index for index, row in enumerate(document["images"])
    if (kind := row_kind(row)) and kind[0] == BUILT and Path(kind[1]).as_posix() == dockerfile
]
if not selected:
    refuse(f"{IMAGES} has no row built from {dockerfile}; it moves a row and adds none.")
if len(selected) > 1:
    refuse(f"{IMAGES} has {len(selected)} rows built from {dockerfile}; it moves exactly one.")
row = document["images"][selected[0]]
old_digest, old_tag = row.get("digest"), row.get("tag")
if not isinstance(old_digest, str) or not isinstance(old_tag, str):
    refuse(f"the row built from {dockerfile} holds no `digest:` or no `tag:`.")

# Every registered platform must be at the digest and carry this tree's recipe: a digest of
# another image carries another label, and one of another recipe another hash.
recipe = recipe_sha256(dockerfile, BUILT_WORKFLOW) if image else ""
for platform in image.platforms if image else ():
    reference = f"{registry}@{digest}"
    try:
        config = json.loads(run("crane", "config", "--platform", platform, reference))
    except json.JSONDecodeError as error:
        refuse(f"the {platform} config of {reference} is not JSON: {error}.")
    actual = f"{config.get('os')}/{config.get('architecture')}"
    if actual != platform:
        refuse(f"{reference} has no {platform} image: `crane config --platform {platform}` answered {actual}.")
    labels = (config.get("config") or {}).get("Labels") or {}
    carried = labels.get(image.label)
    if carried != recipe:
        others = [path for path, other in BUILT_IMAGES.items() if other.label in labels and path != dockerfile]
        why = (
            f"carries no {image.label} label but the label of {', '.join(others)}, another image"
            if carried is None and others
            else f"carries no {image.label} label" if carried is None
            else f"carries recipe {carried} in its {image.label} label"
        )
        remedy = (
            f"Pin the digest the push to {image.source_ref} printed for this recipe"
            if image.source_ref else "Dispatch image-publish.yaml on this branch and pin the digest it prints"
        )
        refuse(
            f"{reference} on {platform} {why}, and this tree's recipe of {dockerfile} hashes to "
            f"{recipe}. {remedy}."
        )
    print(f"label  {reference} {platform} carries recipe {recipe}")

fields = {}
for platform in bazel.platforms if bazel else ():
    reference = f"{registry}@{digest}"
    try:
        config = json.loads(run("crane", "config", "--platform", platform, reference))
    except json.JSONDecodeError as error:
        refuse(f"the {platform} config of {reference} is not JSON: {error}.")
    actual = f"{config.get('os')}/{config.get('architecture')}"
    if actual != platform:
        refuse(f"{reference} has no {platform} image: `crane config --platform {platform}` answered {actual}.")
    labels = (config.get("config") or {}).get("Labels") or {}
    for field, (label, form) in BAZEL_ROW_FIELDS.items():
        carried = labels.get(label)
        if not isinstance(carried, str) or not form.fullmatch(carried):
            refuse(f"{reference} on {platform} carries {label} {carried!r}, which is not the form of a row's {field}.")
        value = carried[:7] if field == "git_commit" else carried
        if fields.setdefault(field, value) != value:
            refuse(f"{reference} on {platform} carries {label} {carried}, and another platform of it another.")
    print(f"label  {reference} {platform} carries git_commit {fields['git_commit']} and version {fields['version']}")


def signers(reference):
    """What the certificate of each attestation gh finds for `reference` in REPOSITORY states:
    its signer workflow and ref, its source ref and its runner. gh's refusal of a certificate
    identity or a runner names none of them, so a refusal names them from this read; it verifies
    with --repo alone, and decides nothing."""
    done = subprocess.run(
        ("gh", "attestation", "verify", f"oci://{reference}", "--repo", REPOSITORY, "--format", "json"),
        capture_output=True, text=True, check=False,
    )
    try:
        found = json.loads(done.stdout) if done.returncode == 0 else []
    except json.JSONDecodeError:
        found = []
    certificates = [
        ((record.get("verificationResult") or {}).get("signature") or {}).get("certificate") or {}
        for record in found if isinstance(record, dict)
    ]
    named = "; ".join(
        f"signer workflow {certificate.get('subjectAlternativeName')}, source ref "
        f"{certificate.get('sourceRepositoryRef')}, runner {certificate.get('runnerEnvironment')}"
        for certificate in certificates
    )
    return (
        f" The attestation gh finds for it in {REPOSITORY} names {named}, read with --repo alone "
        f"for this message." if named else ""
    )


args = attestation_verify_args(dockerfile, registry, digest, REPOSITORY)
if bazel:
    args += ("--format", "json")
verified = subprocess.run(("gh", *args), capture_output=True, text=True, check=False)
if verified.returncode:
    refuse(
        f"`gh {' '.join(args)}` exited {verified.returncode}: {verified.stderr.strip().rstrip('.')}."
        f"{signers(f'{registry}@{digest}')}"
    )
print(
    f"attest {registry}@{digest} carries an attestation whose identity matches "
    f"{publisher_identity(dockerfile, REPOSITORY)} on a GitHub-hosted runner"
)

if bazel:
    try:
        records = json.loads(verified.stdout)
    except json.JSONDecodeError as error:
        refuse(f"`gh {' '.join(args)}` printed what is not JSON: {error}.")
    commits = sorted({
        (((record.get("verificationResult") or {}).get("signature") or {}).get("certificate") or {})
        .get("sourceRepositoryDigest") or ""
        for record in records if isinstance(record, dict)
    })
    tagged = [
        commit for commit in commits
        if re.fullmatch(r"[0-9a-f]{40}", commit) and subprocess.run(
            ("crane", "digest", f"{registry}:{bazel.tag_prefix}{commit}"),
            capture_output=True, text=True, check=False,
        ).stdout.strip() == digest
    ]
    if not tagged:
        refuse(
            f"no tag {bazel.tag_prefix}<commit> of {registry} names {digest} for a commit its "
            f"attestations name ({', '.join(commits) or 'none'}), and a row of {dockerfile} names "
            f"the tag {bazel.signer} pushed."
        )
    new_tag = f"{bazel.tag_prefix}{tagged[0]}"
    print(f"tag    {registry}:{new_tag} names {digest}")
else:
    new_tag = row_tag(BUILT, dockerfile, digest)
new_fields = {"git_commit": json.dumps(fields["git_commit"]), "version": fields["version"]} if bazel else {}
if (old_digest, old_tag) == (digest, new_tag) and all(
    str(row.get(field)) == fields[field] for field in new_fields
):
    print(f"pinned {dockerfile} already pins {registry}@{digest}; no file changed")
    raise SystemExit(0)

# The row's own two scalars, found by their YAML node offsets, so a comment or another row that
# names the same text keeps it.
node = next(value for key, value in yaml.compose(original).value if key.value == "images")
edits = []
for key, new in (("tag", new_tag), ("digest", digest), *new_fields.items()):
    values = [value for name, value in node.value[selected[0]].value if name.value == key]
    if len(values) != 1:
        refuse(f"the row built from {dockerfile} holds {len(values)} `{key}:` keys.")
    edits.append((values[0].start_mark.index, values[0].end_mark.index, new))
text = original
for start, end, new in sorted(edits, reverse=True):
    text = text[:start] + new + text[end:]
originals = {IMAGES: original.encode()}
changed = {IMAGES: text.encode()}

# Every other tracked file that names the old digest or the old tag, whole, as a word of
# reference text: the same characters inside a longer digest or tag are another image.
old_names = re.compile(
    rf"(?<![A-Za-z0-9_]){re.escape(old_digest)}(?![A-Za-z0-9_])"
    rf"|(?<![A-Za-z0-9_.-]){re.escape(old_tag)}(?![A-Za-z0-9_.-])"
)
replacements = {old_digest: digest, old_tag: new_tag}
found = subprocess.run(
    ["git", "grep", "-z", "-l", "-I", "-F", "-e", old_digest, "-e", old_tag],
    capture_output=True, check=False,
)
if found.returncode not in (0, 1):
    refuse(f"`git grep` exited {found.returncode}: {found.stderr.decode(errors='replace').strip()}")
for name in sorted(filter(None, found.stdout.split(b"\0"))):
    path = Path(os.fsdecode(name))
    # A tracked path reached through a symlink in the checkout is a file outside the tree.
    if path == IMAGES or any(part.is_symlink() for part in (path, *path.parents)):
        continue
    if "testdata" in path.parts or path.parts[:2] in (("docs", "plans"), ("docs", "solutions")) \
            or path.name == "CHANGELOG.md":
        print(f"record {path.as_posix()} keeps the old name")
        continue
    content = path.read_bytes()
    try:
        before = content.decode()
    except UnicodeDecodeError:
        continue
    after = old_names.sub(lambda match: replacements[match.group(0)], before)
    if after != before:
        originals[path] = content
        changed[path] = after.encode()


def discard(staged):
    """Removes each staged file, and names the ones it could not remove."""
    left = []
    for _, temporary in staged:
        try:
            temporary.unlink(missing_ok=True)
        except OSError as error:
            left.append(f"{temporary} ({error})")
    return f" These staged files could not be removed: {', '.join(left)}." if left else ""


# Write every new file beside its target first, then replace the targets, so a write that
# fails stops before any target changes; a replace that fails puts back the ones before it.
staged = []
try:
    for path, content in changed.items():
        handle, temporary = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.pin-built-")
        staged.append((path, Path(temporary)))
        with os.fdopen(handle, "wb") as stream:
            stream.write(content)
        os.chmod(temporary, stat.S_IMODE(path.stat().st_mode))
except OSError as error:
    refuse(f"the write of {path} failed: {error}.{discard(staged)}")
replaced = []
try:
    for path, temporary in staged:
        os.replace(temporary, path)
        replaced.append(path)
except OSError as error:
    failed = path
    unrestored = []
    for path in replaced:
        try:
            path.write_bytes(originals[path])
        except OSError as restore_error:
            unrestored.append(f"{path} ({restore_error})")
    leftovers = discard(staged)
    if unrestored:
        raise SystemExit(
            f"::error file={IMAGES}::pin-built: the replace of {failed} failed: {error}, and "
            f"putting back {', '.join(unrestored)} failed too, so those files hold the new digest "
            f"or tag: restore them with `git checkout -- <path>`.{leftovers}"
        )
    refuse(f"the replace of {failed} failed: {error}; the files replaced before it were put back.{leftovers}")
for path in sorted(changed, key=lambda path: path.as_posix()):
    print(f"changed {path.as_posix()}")
print(f"pinned {dockerfile} {old_digest} -> {digest}, tag {old_tag} -> {new_tag}")
PY
}

if [ "${1:-}" = pin-built ]; then
  pin_built "$2" "$3"
  exit
fi

# The reference grammar is .github/scripts/ci_images.py's, beside this script in the repository
# it copies for, which PYTHONPATH names: the gate reads a row's upstream with the same two
# functions, so a row it counts as the library/golang row is a row this script checks.
# PYTHONDONTWRITEBYTECODE keeps the imports from leaving a __pycache__ in the tree. The caller's
# PYTHONPATH stays after it: a Bazel target's declared PyYAML is there (bazel/tools/defs.bzl).
rows=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts${PYTHONPATH:+:$PYTHONPATH} python3 - <<'PY'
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
    # nothing here copies it: .github/workflows/ci-image-build.yaml builds and pushes it. That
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
    # Nothing to copy, and nothing to read: .github/workflows/ci-image-build.yaml builds this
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
  for wait in 1 2 4 8 16 0; do
    have=$(crane digest "$registry:$tag") || have=''
    if [ "$have" = "$digest" ] || [ "$wait" = 0 ]; then
      break
    fi
    echo "wait   $registry:$tag names ${have:-nothing crane could read} yet; reading it again in ${wait}s"
    sleep "$wait"
  done
  if [ -z "$have" ]; then
    echo "::error file=.github/ci-images.yaml::$registry:$tag could not be read in six reads after the copy wrote it, with waits of 1, 2, 4, 8 and 16 seconds between them (crane's words are above), and the row says $digest. Read the package for this tag, then re-run the ci-images job." >&2
    exit 1
  fi
  if [ "$have" != "$digest" ]; then
    echo "::error file=.github/ci-images.yaml::$registry:$tag landed at $have, and the row says $digest. This copy read $source, so the bytes it copied are the row's: another writer moved this tag after the copy, or the registry still answers with what the tag named before it. Read the package for what this tag names now, then re-run the ci-images job." >&2
    exit 1
  fi
  echo "copied $registry:$tag $digest"
  copied=$((copied + 1))
done <<<"$rows"
echo "$held row(s) already in the package, $copied copied, $built built by this repository"
