#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

case "$#:${1:-}" in
  0:) ;;
  3:pin-built) ;;
  *)
    echo "usage: .github/scripts/mirror-ci-images.sh [pin-built <registered Dockerfile> <sha256 digest>]" >&2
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
    BUILT, BUILT_IMAGES, BUILT_WORKFLOW, DIGEST, REPOSITORY, attestation_verify_args,
    built_image, publisher_identity, recipe_sha256, row_kind, row_tag, split_reference,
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
if image is None:
    refuse(f"{dockerfile} is none of the Dockerfiles BUILT_IMAGES registers ({', '.join(BUILT_IMAGES)}).")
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
recipe = recipe_sha256(dockerfile, BUILT_WORKFLOW)
for platform in image.platforms:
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

new_tag = row_tag(BUILT, dockerfile, digest)
if (old_digest, old_tag) == (digest, new_tag):
    print(f"pinned {dockerfile} already pins {registry}@{digest}; no file changed")
    raise SystemExit(0)

# The row's own two scalars, found by their YAML node offsets, so a comment or another row that
# names the same text keeps it.
node = next(value for key, value in yaml.compose(original).value if key.value == "images")
edits = []
for key, new in (("tag", new_tag), ("digest", digest)):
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
    echo "built  $registry:$tag $digest ($source)"
    built=$((built + 1))
    continue
  fi
  have=$(crane digest "$registry:$tag" 2>/dev/null || true)
  if [ "$have" = "$digest" ]; then
    if [ -n "$claimed_go" ]; then
      check_go "$registry@$digest" "$claimed_go" "${source%@*}"
    fi
    echo "held   $registry:$tag $digest"
    held=$((held + 1))
    continue
  fi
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
