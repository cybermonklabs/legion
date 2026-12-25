#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

cd "$(dirname "$0")/../.."

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh

manifest=.github/ci-tools.yaml
CI_TOOLS_MANIFEST=$manifest
bundles=.github/ci-tools-attestations
trusted_root=$bundles/trusted-root.jsonl
rows=(jj jj-aarch64)
verifier_rows=(gh gh-aarch64 jq jq-aarch64 pyyaml)
declare -A archives=([jj]=${JJ_PIN_ARCHIVE_JJ:-} [jj-aarch64]=${JJ_PIN_ARCHIVE_JJ_AARCH64:-})

state=${TEST_SRCDIR:-}/${JJ_PIN_BASE_STATE:-}
if [ -z "${TEST_SRCDIR:-}" ] || [ -z "${JJ_PIN_BASE_STATE:-}" ] || [ ! -f "$state" ]; then
  echo "::error::jj-pin-attestation: no change base state file at $state; run bazel test //:jj_pin_attestation" >&2
  exit 2
fi
base_root=${state%/*}
if [ "$(<"$base_root/paths")" != "$trusted_root"$'\n'"$manifest" ]; then
  echo "::error::jj-pin-attestation: @jj_pin_base reads other paths than $trusted_root and $manifest; set them in MODULE.bazel's jj_pin_base" >&2
  exit 2
fi
staged=$(<"$state")
case $staged in
  base) ;;
  none | unset)
    echo "::error::jj-pin-attestation: @jj_pin_base's state is $staged: no change base was staged, so no pin of the head's can be compared with the base's; a run stages one with LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS (bazel/change_base.bzl)" >&2
    exit 2
    ;;
  *)
    echo "::error::jj-pin-attestation: $state holds '$staged', and a change base's state is base, none or unset" >&2
    exit 2
    ;;
esac
if [ ! -f "$base_root/base_kind" ]; then
  echo "::error::jj-pin-attestation: @jj_pin_base holds no base_kind file; set base_kind = True in MODULE.bazel's jj_pin_base" >&2
  exit 2
fi
base_kind=$(<"$base_root/base_kind")
case $base_kind in
  pull-request | merged-range) ;;
  *)
    echo "::error::jj-pin-attestation: @jj_pin_base's base_kind is '$base_kind', and a run that stages a base passes LEGION_BASE_KIND=pull-request or merged-range, as ci.yaml does (bazel/change_base.bzl)" >&2
    exit 2
    ;;
esac

first_line() {
  local line=''
  IFS= read -r line || true
  printf '%s\n' "${line//$'\r'/ }"
}

github_repo() {
  local row=$1 version field address
  version=$(ci_tools_field "$row" version) || return 1
  for field in primary mirror_from; do
    address=$(ci_tools_field "$row" "$field" 2>/dev/null) || continue
    [[ $address =~ ^https://github\.com/([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)/releases/download/([^/]+)/[^/]+$ ]] || continue
    if [ "${BASH_REMATCH[2]}" != "v$version" ]; then
      echo "::error::jj-pin-attestation: $row: the row's $field names the tag ${BASH_REMATCH[2]}, and its version is $version, whose tag is v$version" >&2
      return 1
    fi
    printf '%s\n' "${BASH_REMATCH[1]}"
    return 0
  done
  echo "::error::jj-pin-attestation: $row: the row names no GitHub release asset in its primary or mirror_from, so it pins no github:<owner>/<repo>@<version>" >&2
  return 1
}

field_of() {
  ci_tools_field "$1" "$2" 2>/dev/null || true
}

decision=$(CI_TOOLS_LINE_READER="$ci_tools_line_reader" python3 -I - "$manifest" "$base_root/files/$manifest" "${rows[*]}" "${verifier_rows[*]}" <<'PY'
import os
import sys

exec(os.environ["CI_TOOLS_LINE_READER"])

head_path, base_path, pin_rows, tool_rows = sys.argv[1:]


def manifest(path):
    try:
        with open(path, encoding="utf-8") as handle:
            text = handle.read()
    except (OSError, ValueError) as error:
        sys.stderr.write(f"::error::jj-pin-attestation: this run cannot read {path} ({error})\n")
        raise SystemExit(1)
    rows = {}
    for _, fields in bazel_rows(text):
        rows.setdefault(fields.get("name"), fields)
    return rows, bazel_registry(text)


(head, head_registry), (base, base_registry) = manifest(head_path), manifest(base_path)
pin_fields = (
    "version", "digest", "primary_source", "primary", "primary_digest", "primary_member",
    "second_source", "second_url", "second_member", "mirror_from", "mirror_member",
)
for row in pin_rows.split():
    if row not in head:
        sys.stderr.write(f"::error::jj-pin-attestation: {head_path} holds no {row} row, which pins the jj the tests and the worker image run\n")
        raise SystemExit(1)
    pin = [head[row].get(field, "") for field in pin_fields]
    held = row in base and [base[row].get(field, "") for field in pin_fields] == pin
    shown = ", ".join(f"{field} {as_written(head[row][field])}" for field in pin_fields if field in head[row])
    print("pin", row, "held" if held else "moved", shown, sep="\t")
for row in tool_rows.split():
    if head.get(row) != base.get(row):
        print("tool", row, sep="\t")
if head_registry != base_registry:
    print("tool", "registry", sep="\t")
PY
)
changed=()
moved=()
pins=()
while IFS=$'\t' read -r what row how pin; do
  case $what in
    pin)
      pins+=("$row: $pin")
      [ "$how" = held ] || changed+=("$row")
      ;;
    tool) moved+=("$row") ;;
  esac
done <<<"$decision"

if [ "${#changed[@]}" -eq 0 ]; then
  echo "jj-pin-attestation: the jj pin did not change from the change base's, so no archive and no attestation is read"
  printf '  %s\n' "${pins[@]}"
  exit 0
fi
if [ "${#moved[@]}" -gt 0 ]; then
  if [ "$base_kind" = pull-request ]; then
    echo "::error::jj-pin-attestation: this change moves the jj pin (${changed[*]}) and the manifest's entries for the tools this check runs (${moved[*]}), so the check would run a verifier the same change supplies: move those in a pull request of their own, before the one that moves the pin" >&2
    exit 1
  fi
  echo "jj-pin-attestation: this merged range moves the jj pin (${changed[*]}) and the manifest's entries for the tools this check runs (${moved[*]}), which only a pull request is refused for, so its archives are verified with the tools it moved"
fi

declare -A repos=() versions=() workflows=() refs=() members=() digests=()
missing=0
for row in "${changed[@]}"; do
  ci_tools_row "$row"
  repos[$row]=$(github_repo "$row")
  versions[$row]=$(ci_tools_field "$row" version)
  workflows[$row]=$(field_of "$row" signer_workflow)
  refs[$row]=$(field_of "$row" source_ref)
  members[$row]=$(field_of "$row" primary_member)
  digests[$row]=$(ci_tools_digest "$row")
  if [[ ! ${workflows[$row]} =~ ^\.github/workflows/[A-Za-z0-9._-]+$ ]]; then
    echo "::error::jj-pin-attestation: $row: the row's signer_workflow is '${workflows[$row]}', and a changed pin's row names the path of the workflow that attests its releases, .github/workflows/<file>, so no archive and no attestation is read" >&2
    missing=1
  fi
  if [[ ! ${refs[$row]} =~ ^refs/(heads|tags)/[A-Za-z0-9._/-]+$ ]]; then
    echo "::error::jj-pin-attestation: $row: the row's source_ref is '${refs[$row]}', and a changed pin's row names the ref that workflow publishes from, refs/heads/<branch> or refs/tags/<tag>, so no archive and no attestation is read" >&2
    missing=1
  fi
done
[ "$missing" -eq 0 ] || exit 1
root=$base_root/files/$trusted_root
if [ ! -s "$root" ]; then
  echo "::error::jj-pin-attestation: the change base holds no trusted root at $trusted_root, which gh verifies the committed attestations against with no network read: commit it in a change of its own, written by: gh attestation trusted-root > $trusted_root" >&2
  exit 1
fi

member_check() {
  python3 -I - "$@" <<'PY'
import gzip
import hashlib
import posixpath
import sys
import tarfile
import zlib

row, archive, asset, archive_sha256, member, digest = sys.argv[1:]
KINDS = {
    b"1": "a hard link",
    b"2": "a symbolic link",
    b"3": "a character device",
    b"4": "a block device",
    b"6": "a FIFO",
    b"7": "a contiguous file",
    b"g": "a PAX global header",
    b"x": "a PAX header",
    b"K": "a GNU long-link record",
    b"L": "a GNU long-name record",
    b"S": "a GNU sparse member",
}


def refuse(why):
    escaped = why.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")
    sys.stderr.write(f"::error::jj-pin-attestation: {row}: {escaped}\n")
    raise SystemExit(1)


def bazel_path(name):
    path = posixpath.normpath(name.lstrip("/"))
    return None if path == ".." or path.startswith("../") else path


def octal(field):
    digits = field.split(b"\0", 1)[0].strip(b" ")
    return int(digits, 8) if digits and not digits.strip(b"01234567") else None


def headers(stream):
    walked = []
    while True:
        at = stream.tell()
        block = stream.read(tarfile.BLOCKSIZE)
        if len(block) < tarfile.BLOCKSIZE:
            refuse(f"{asset}, the archive the attestation verifies, ends at byte {stream.tell()} of its tar stream, before an end-of-archive block")
        if not block.strip(b"\0"):
            break
        written = block[:100].split(b"\0", 1)[0]
        shown = written.decode("utf-8", "replace")
        if octal(block[148:156]) != 256 + sum(block[:148]) + sum(block[156:]):
            refuse(f"the header of {shown} at byte {at} of {asset}'s tar stream, the archive the attestation verifies, has a checksum that is not the unsigned sum of its bytes, the sum the publisher writes")
        kind = block[156:157]
        if kind not in (tarfile.REGTYPE, tarfile.DIRTYPE):
            refuse(f"the entry {shown} of {asset}, the archive the attestation verifies, is {KINDS.get(kind, f'of the tar type {kind!r}')}, and this check reads only regular files and directories")
        if kind == tarfile.REGTYPE and written.endswith(b"/"):
            refuse(f"the entry {shown} of {asset}, the archive the attestation verifies, is a regular file whose name ends in '/', which Bazel's tar reader and GNU tar take for a directory, and this check reads only regular files named without one")
        magic = block[257:265]
        if magic != tarfile.GNU_MAGIC:
            written_magic = magic.decode("latin-1").replace("\0", "\\0")
            refuse(f"the entry {shown} of {asset}, the archive the attestation verifies, has the header magic '{written_magic}', not the old-GNU 'ustar  \\0' the publisher writes")
        if block[345:357].strip(b"\0"):
            refuse(f"the entry {shown} of {asset}, the archive the attestation verifies, has an old-GNU header whose atime field is set: Python's tar reader reads it, up to its first NUL, as a path prefix, Bazel's as a time, and the publisher leaves it empty")
        if block[357:369].strip(b"\0"):
            refuse(f"the entry {shown} of {asset}, the archive the attestation verifies, has an old-GNU header whose ctime field is set, and the publisher leaves it empty")
        size = octal(block[124:136])
        if size is None:
            refuse(f"the entry {shown} of {asset}, the archive the attestation verifies, has a size field that is no octal number")
        if kind == tarfile.DIRTYPE and size:
            refuse(f"the entry {shown} of {asset}, the archive the attestation verifies, is a directory whose size field is {size}, not the 0 the publisher writes, and Python's tar reader and Bazel's skip no data after a directory")
        walked.append((at, shown))
        stream.seek(-(-size // tarfile.BLOCKSIZE) * tarfile.BLOCKSIZE, 1)
    if any(chunk.strip(b"\0") for chunk in iter(lambda: stream.read(1 << 20), b"")):
        refuse(f"{asset}, the archive the attestation verifies, holds data after its end-of-archive block at byte {at} of its tar stream, which Python's tar reader does not list")
    return walked


if not asset.endswith((".tar.gz", ".tgz")):
    refuse(f"{asset}, the archive the attestation verifies, is no .tar.gz, the one archive this check takes {member} out of")
if member != "./jj":
    refuse(f"the row's primary_member is {member}, and the worker image extracts the member named ./jj, so a jj row names that member")
name = bazel_path(member)
found = hashlib.sha256()
try:
    with gzip.open(archive) as stream:
        walked = headers(stream)
        stream.seek(0)
        with tarfile.open(fileobj=stream, mode="r:") as tar:
            listed = tar.getmembers()
            if [entry.offset for entry in listed] != [at for at, _ in walked]:
                python_reads = ", ".join(f"{entry.name} at byte {entry.offset}" for entry in listed) or "nothing"
                header_reads = ", ".join(f"{shown} at byte {at}" for at, shown in walked) or "nothing"
                refuse(f"Python's tar reader lists {python_reads} in {asset}, the archive the attestation verifies, and its headers, walked block by block with the sizes they give, hold {header_reads}")
            entries = []
            for entry in listed:
                path = bazel_path(entry.name)
                if path is None:
                    refuse(f"the entry {entry.name} of {asset}, the archive the attestation verifies, names a path outside the directory it is extracted into")
                if path == name:
                    entries.append(entry)
            if len(entries) != 1:
                refuse(f"{asset}, the archive the attestation verifies, holds {len(entries)} entries that Bazel extracts to {member}, and the row's binary is exactly one regular file there")
            (entry,) = entries
            if not entry.isreg():
                refuse(f"the entry {member} of {asset}, the archive the attestation verifies, is a directory, not a regular file")
            if entry.name != member:
                refuse(f"the one entry of {asset}, the archive the attestation verifies, that Bazel extracts to {member} is named {entry.name}, and the worker image extracts the member named {member}")
            with tar.extractfile(entry) as handle:
                for chunk in iter(lambda: handle.read(1 << 20), b""):
                    found.update(chunk)
except (OSError, EOFError, zlib.error, tarfile.TarError) as error:
    refuse(f"this run cannot read {asset}, the archive the attestation verifies, as a .tar.gz ({error})")
if found.hexdigest() != digest:
    refuse(f"the member {member} of {asset}, the archive the attestation verifies, has sha256 {found.hexdigest()}, and the row's digest is {digest}, so the jj CI runs would be no member of an attested archive")
print(f"jj-pin-attestation: {row}: the member {member} of {asset} (sha256 {archive_sha256}) is the row's binary, sha256 {digest}")
PY
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
failed=0
for row in "${changed[@]}"; do
  repo=${repos[$row]}
  version=${versions[$row]}
  ref=${refs[$row]}
  tool="github:$repo@$version"
  identity="https://github.com/$repo/${workflows[$row]}@$ref"
  primary=$(ci_tools_field "$row" primary)
  asset=${primary##*/}
  archive=$TEST_SRCDIR/${archives[$row]}
  echo "jj-pin-attestation: $row now pins $tool; reading its archive $asset, held to an attestation by $identity on $ref"
  sha256=$(sha256sum < "$archive")
  sha256=${sha256%% *}
  bundle="$bundles/sha256-$sha256.jsonl"
  if [ ! -s "$bundle" ]; then
    echo "::error::jj-pin-attestation: $row: no attestation of $asset (sha256 $sha256), the archive of the release v$version of $repo, is committed: commit GitHub's attestations of it as $bundle with: b=\$(gh api repos/$repo/attestations/sha256:$sha256 --jq '.attestations[].bundle | tojson') && printf '%s\\n' \"\$b\" > $bundle. Where GitHub holds none, gh exits 1 and that writes nothing: the release has no attestation, so nothing proves which build made it, and a person decides whether CI takes this release" >&2
    failed=1
    continue
  fi
  verify_status=0
  answer=$(gh attestation verify "$archive" --bundle "$bundle" --custom-trusted-root "$root" --repo "$repo" --cert-identity "$identity" --source-ref "$ref" --deny-self-hosted-runners 2>&1) || verify_status=$?
  if [ "$verify_status" -eq 0 ]; then
    echo "jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) in $bundle verifies for $repo, made by $identity on $ref"
    member_check "$row" "$archive" "$asset" "$sha256" "${members[$row]}" "${digests[$row]}" || failed=1
    continue
  fi
  failed=1
  second_status=0
  found=$(gh attestation verify "$archive" --bundle "$bundle" --custom-trusted-root "$root" --repo "$repo" --source-ref "$ref" --deny-self-hosted-runners --format json 2> "$scratch/second.err") || second_status=$?
  second=$(cat "$scratch/second.err")
  made_by=''
  if [ "$second_status" -eq 0 ]; then
    made_by=$(jq -r '[.[].verificationResult.signature.certificate.subjectAlternativeName] | unique | join(", ")' <<<"$found" | first_line || true)
  fi
  if [ "$second_status" -eq 0 ] && [[ $made_by != *"$identity"* ]]; then
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) verifies for $repo on $ref, but another workflow made it: its identity is ${made_by:-one gh does not name}, and this row holds it to $identity" >&2
  elif grep -q 'expected SourceRepositoryRef' <<<"$second"; then
    mismatch=$(grep -m 1 'expected SourceRepositoryRef' <<<"$second" | first_line)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) was made by a run on another ref than $ref, which this row holds it to: $mismatch" >&2
  else
    last=$(grep -v '^[[:space:]]*$' <<<"$answer" | tail -n 1 | first_line || true)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) in $bundle does not verify for $repo: gh attestation verify exited $verify_status: ${last:-and printed nothing}" >&2
  fi
done
exit "$failed"
