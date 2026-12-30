#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

unset GH_TOKEN GITHUB_TOKEN JJ_PIN_BASE_STATE JJ_PIN_DECISION

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixtures="$script_dir/testdata/jj-pin-attestation"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

mkdir -p "$work/bin" "$work/pyyaml"
cp -RL "$(python3 -c 'import os, yaml; print(os.path.dirname(yaml.__file__))')" "$work/pyyaml/yaml"
python3 -m compileall -q "$work/pyyaml/yaml"
export PYTHONPATH="$work/pyyaml${PYTHONPATH:+:$PYTHONPATH}"
printf '{"stand-in trusted root":true}\n' > "$work/root"
{ read -r made_by; read -r made_on; } < <(jq -r '.[0].verificationResult.signature.certificate | .subjectAlternativeName, .sourceRepositoryRef' "$fixtures/verified-json.out")
{
  printf '#!/usr/bin/env bash\nwork=%q\nfixtures=%q\nmade_by=%q\nmade_on=%q\n' "$work" "$fixtures" "$made_by" "$made_on"
  cat <<'GH'
set -euo pipefail
refuse() {
  printf 'unexpected: %s\n' "$*" >> "$work/gh-calls"
  echo "the stand-in gh answers no such call: gh $*" >&2
  exit 2
}
[ "${1:-} ${2:-}" = "attestation verify" ] || refuse "$@"
call=("$@")
file=${3:-}
digest=none
[ ! -f "$file" ] || read -r digest _ < <(sha256sum -- "$file")
printf '%s | %s\n' "${call[*]}" "$digest" >> "$work/gh-calls"
shift 3
repo='' identity='' ref='' json='' bundle='' root=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --deny-self-hosted-runners) shift; continue ;;
    --bundle) bundle=$2 ;;
    --custom-trusted-root) root=$2 ;;
    --repo) repo=$2 ;;
    --cert-identity) identity=$2 ;;
    --source-ref) ref=$2 ;;
    --format) [ "$2" = json ] || refuse "${call[@]}"; json=-json ;;
    *) refuse "${call[@]}" ;;
  esac
  shift 2
done
[ "$bundle" = ".github/ci-tools-attestations/sha256-$digest.jsonl" ] && [ -s "$bundle" ] || refuse "${call[@]}"
[ -s "$root" ] && cmp -s -- "$root" "$work/root" || refuse "${call[@]}"
answer() {
  cat "$fixtures/$1.out"
  cat "$fixtures/$1.err" >&2
  exit "$(cat "$fixtures/$1.status")"
}
mapfile -t fields < <(jq -r '."stand-in bundle of", .signature' "$bundle")
[ "${fields[0]:-}" = "sha256:$digest" ] || answer does-not-verify
case ${fields[1]:-} in
  genuine) ;;
  altered) answer does-not-verify ;;
  planted)
    cat "$work/planted.out"
    cat "$work/planted.err" >&2
    exit "$(cat "$work/planted.status")"
    ;;
  *) refuse "${call[@]}" ;;
esac
[ "$repo" = cli/cli ] || refuse "${call[@]}"
if [ -n "$identity" ] && [ "$identity" != "$made_by" ]; then
  answer identity-mismatch
fi
if [ -n "$ref" ] && [ "$ref" != "$made_on" ]; then
  [ "$ref" = refs/heads/other ] || refuse "${call[@]}"
  answer source-ref-mismatch
fi
answer "verified$json"
GH
} > "$work/bin/gh"
chmod +x "$work/bin/gh"

binary() {
  printf 'jj %s for %s, built by %s' "$2" "$3" "$1"
}

build_archives() {
  local spec repo version shape arch
  local -a built=()
  for spec in "$@"; do
    read -r repo version shape <<<"$spec"
    for arch in x86_64 aarch64; do
      built+=("$(archive "$repo" "$version" "$arch" "$shape")" "$shape" "$(binary "$repo" "$version" "$arch")")
    done
  done
  python3 - "${built[@]}" <<'PY'
import gzip
import hashlib
import io
import os
import sys
import tarfile

built = sys.argv[1:]


def add(tar, name, content=None, kind=tarfile.REGTYPE, link="", pax=None):
    entry = tarfile.TarInfo(name)
    entry.type, entry.mode, entry.linkname = kind, 0o755, link
    entry.size = 0 if content is None else len(content)
    if pax:
        entry.pax_headers = pax
    header = tar.offset
    tar.addfile(entry, None if content is None else io.BytesIO(content))
    return header


def one_entry_tar(name, content):
    written = io.BytesIO()
    with tarfile.open(fileobj=written, mode="w", format=tarfile.GNU_FORMAT) as tar:
        add(tar, name, content)
    return written.getvalue()


def sealed(header, fields):
    header = bytearray(header)
    for at, value in fields.items():
        header[at:at + len(value)] = value
    header[148:156] = b" " * 8
    header[148:155] = b"%06o\0" % sum(header)
    return bytes(header)


def hidden_jj(fields):
    hidden = one_entry_tar("./jj", b"another binary\n")
    return sealed(hidden[:tarfile.BLOCKSIZE], fields) + hidden[tarfile.BLOCKSIZE:2 * tarfile.BLOCKSIZE]


patches = {
    "old-gnu-atime": {345: b"%011o\0" % 1},
    "old-gnu-ctime": {357: b"%011o\0" % 1},
    "ustar-0": {257: b"ustar 0\0", 345: b"%011o\0" % 1},
    "sparse": {156: b"S"},
    "bad-size": {124: b"00000000009\0"},
    "bad-mtime": {136: b"zzzzzzzzzzz\0"},
}


def build(shape, data):
    notice = None
    written = io.BytesIO()
    with tarfile.open(fileobj=written, mode="w", format=tarfile.GNU_FORMAT) as tar:
        if shape == "symlink":
            add(tar, "./jj-real", data)
            add(tar, "./jj", kind=tarfile.SYMTYPE, link="jj-real")
        elif shape == "hardlink":
            add(tar, "./jj-real", data)
            add(tar, "./jj", kind=tarfile.LNKTYPE, link="./jj-real")
        elif shape == "hardlink-elsewhere":
            add(tar, "./jj", data)
            add(tar, "./link", kind=tarfile.LNKTYPE, link="./jj")
            add(tar, "./link", b"another binary\n")
        elif shape == "duplicate":
            add(tar, "./jj", b"another binary\n")
            add(tar, "./jj", data)
        elif shape == "absolute":
            add(tar, "./jj", data)
            add(tar, "/jj", b"another binary\n")
        elif shape == "climbing":
            add(tar, "./jj", data)
            add(tar, "../jj", b"another binary\n")
        elif shape == "bad-checksum" or shape in patches:
            add(tar, "./jj", data)
            second = add(tar, "./jj", b"another binary\n")
        elif shape == "pax-link":
            add(tar, "./jj", data)
            tar.format = tarfile.PAX_FORMAT
            add(tar, "./jj-link", kind=tarfile.LNKTYPE, link="./jj", pax={"path": "./jj/"})
        elif shape == "pax":
            tar.format = tarfile.PAX_FORMAT
            add(tar, "./jj", data, pax={"comment": "the publisher writes no PAX header"})
        elif shape == "line-break":
            add(tar, "./jj", data)
            add(tar, "./jj\r\n::warning::100%", kind=tarfile.LNKTYPE, link="./jj")
        elif shape == "directory-size-devmajor":
            add(tar, "./jj", data)
            add(tar, "./d", hidden_jj({329: b"0000009\0"}), kind=tarfile.DIRTYPE)
        elif shape == "directory-size-atime":
            prefix = "%011o" % 1
            add(tar, "./jj", data)
            add(tar, "./d", hidden_jj({124: b"%011o\0" % (2 * tarfile.BLOCKSIZE), 345: prefix.encode() + b"\0"}), kind=tarfile.DIRTYPE)
            add(tar, f"{prefix}/./jj")
        elif shape == "regslash":
            add(tar, "./jj", data)
            add(tar, "./x/", hidden_jj({}))
        elif shape == "unprefixed":
            add(tar, "jj", data)
        elif shape == "directory":
            add(tar, "./jj", kind=tarfile.DIRTYPE)
        elif shape == "no-member":
            add(tar, "./jj-real", data)
        elif shape in ("no-end", "no-end-block"):
            add(tar, "./jj", data)
            end = tar.offset
        else:
            add(tar, "./jj", data)
            if shape not in ("released", "after-end"):
                notice = f"the {shape} archive\n".encode()
                add(tar, "./NOTICE", notice)
    stream = bytearray(written.getvalue())
    if shape == "bad-checksum":
        stream[second + 148:second + 156] = b"000000\0 "
    elif shape in patches:
        stream[second:second + tarfile.BLOCKSIZE] = sealed(stream[second:second + tarfile.BLOCKSIZE], patches[shape])
    elif shape == "after-end":
        stream += one_entry_tar("./jj", b"another binary\n")
    elif shape == "no-end":
        del stream[end - tarfile.BLOCKSIZE // 2:]
    elif shape == "no-end-block":
        del stream[end:]
    packed = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", fileobj=packed, mtime=0) as gz:
        gz.write(stream)
    return packed.getvalue(), notice


for path, shape, binary in zip(built[::3], built[1::3], built[2::3]):
    packed, notice = build(shape, binary.encode())
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "wb") as handle:
        handle.write(packed)
    with open(f"{path}.sha256", "w", encoding="ascii") as handle:
        handle.write(hashlib.sha256(packed).hexdigest() + "\n")
    if notice is not None:
        with open(f"{path}.NOTICE.sha256", "w", encoding="ascii") as handle:
            handle.write(hashlib.sha256(notice).hexdigest() + "\n")
PY
}

archive() {
  printf '%s\n' "$work/releases/$1/$2/$3/$4/jj-v$2-$3-unknown-linux-musl.tar.gz"
}

archive_of() {
  local file sum
  file=$(archive "$@")
  read -r sum < "$file.sha256"
  printf '%s\n' "$sum"
}

binary_of() {
  local memo="$work/binaries/$1/$2/$3" sum
  if [ ! -f "$memo" ]; then
    mkdir -p "${memo%/*}"
    read -r sum _ < <(binary "$@" | sha256sum)
    printf '%s\n' "$sum" > "$memo"
  fi
  read -r sum < "$memo"
  printf '%s\n' "$sum"
}

rows() {
  local repo=$1 version=$2 shape=$3 signer=$4 from=$5 row arch url binary_digest archive_digest
  printf 'registry: ghcr.io/example/ci\n\ntools:\n'
  for row in jj jj-aarch64; do
    arch=x86_64
    [ "$row" = jj ] || arch=aarch64
    url="https://github.com/$repo/releases/download/v$version/jj-v$version-$arch-unknown-linux-musl.tar.gz"
    binary_digest=$(binary_of "$repo" "$version" "$arch")
    archive_digest=$(archive_of "$repo" "$version" "$arch" "$shape")
    cat <<ROW
  - name: $row
    version: $version
    digest: $binary_digest
    digest_of: the jj binary itself, the ./jj member of the release tarball
    primary_source: github-release
    primary: $url
    primary_digest: $archive_digest
    primary_digest_of: the release tarball, whole
    primary_member: ./jj
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: $url
    mirror_member: ./jj
ROW
    [ "$signer" = - ] || printf '    signer_workflow: %s\n' "$signer"
    [ "$from" = - ] || printf '    source_ref: %s\n' "$from"
    printf '\n'
  done
}

bundle() {
  printf '{"stand-in bundle of":"sha256:%s","signature":"%s"}\n' "$3" "$4" \
    > "$1/.github/ci-tools-attestations/sha256-$2.jsonl"
}

line_reader=$(bash -c '. "$1" && printf "%s" "$ci_tools_line_reader"' _ "$script_dir/ci-tools.sh")
IFS= read -r -d '' stand_in <<'PY' || true
import json
import os
import shutil
import sys

exec(os.environ["CI_TOOLS_LINE_READER"])

head_path, base, out, case, row_edit = sys.argv[1:]


def read(path):
    with open(path, encoding="utf-8") as handle:
        return handle.read()


def rows(text):
    found = {}
    for _, fields in bazel_rows(text):
        found.setdefault(fields.get("name"), fields)
    return found


os.makedirs(out)
state = read(f"{base}/state").strip() if os.path.exists(f"{base}/state") else "missing"
decision = {"state": state}
manifest = f"{base}/files/.github/ci-tools.yaml"
if state == "base" and os.path.exists(manifest):
    kind = read(f"{base}/base_kind").strip() if os.path.exists(f"{base}/base_kind") else None
    head_text, base_text = read(head_path), read(manifest)
    head, base_rows = rows(head_text), rows(base_text)
    if row_edit:
        row, field, value = row_edit.split(" ", 2)
        head[row][field] = value
    pins = [{"base": base_rows.get(name), "head": head.get(name), "moved": head.get(name) != base_rows.get(name), "row": name}
            for name in ("jj", "jj-aarch64")]
    tools = [name for name in ("gh", "gh-aarch64", "jq", "jq-aarch64", "pyyaml") if head.get(name) != base_rows.get(name)]
    if bazel_registry(head_text) != bazel_registry(base_text):
        tools.append("registry")
    fetch = [pin["row"] for pin in pins if pin["moved"] and pin["head"] is not None]
    if kind not in ("pull-request", "merged-range") or (kind == "pull-request" and tools):
        fetch = []
    for pin in pins:
        if pin["row"] in fetch:
            pin["archive"] = f"{pin['row']}/{pin['head'].get('primary', '').rpartition('/')[2]}"
            if read(f"{case}/archives").strip() == "present":
                os.makedirs(f"{out}/{pin['row']}")
                shutil.copy(read(f"{case}/archive-{pin['row']}").strip(), f"{out}/{pin['archive']}")
    decision.update(fetch=fetch, pins=pins, tools=tools)
with open(f"{out}/decision.json", "w", encoding="latin-1") as handle:
    handle.write(json.dumps(decision, ensure_ascii=False) + "\n")
PY

run_case() {
  local name=$1 bundles=$2 checkout runfiles base arch other row file digest
  shift 2
  checkout="$work/$name/checkout"
  runfiles="$work/$name/runfiles"
  base="$runfiles/jj_pin_base"
  mkdir -p "$checkout/.github/scripts" "$checkout/.github/ci-tools-attestations" "$base"
  cp "$script_dir/jj-pin-attestation.sh" "$script_dir/ci-tools.sh" "$checkout/.github/scripts/"
  local -a env=("TEST_SRCDIR=$runfiles" JJ_PIN_DECISION=jj_pin/decision.json)
  if [ "${state:-base}" != missing ]; then
    printf '%s\n' "${state:-base}" > "$base/state"
    env+=(JJ_PIN_BASE_STATE=jj_pin_base/state)
  fi
  printf '%s\n' "${paths:-.github/ci-tools-attestations/trusted-root.jsonl
.github/ci-tools.yaml}" > "$base/paths"
  if [ "${state:-base}" = base ]; then
    mkdir -p "$base/files/.github/ci-tools-attestations"
    [ "${base_kind-pull-request}" = missing ] || printf '%s\n' "${base_kind-pull-request}" > "$base/base_kind"
    [ "${no_manifest:-0}" = 1 ] || rows "$1" "$2" "$3" "$4" "$5" | sed "${base_edit:-}" > "$base/files/.github/ci-tools.yaml"
    if [ "${no_root:-0}" != 1 ]; then
      cp "$work/root" "$base/files/.github/ci-tools-attestations/trusted-root.jsonl"
    fi
  fi
  rows "$6" "$7" "$8" "$9" "${10}" > "$work/$name/ci-tools.yaml"
  sed "${edit:-}" "$work/$name/ci-tools.yaml" > "$checkout/.github/ci-tools.yaml"
  if [ -n "${head_root:-}" ]; then
    printf '%s\n' "$head_root" > "$checkout/.github/ci-tools-attestations/trusted-root.jsonl"
  fi
  printf '%s\n' "${archives:-present}" > "$work/$name/archives"
  printf '%s\n' "${bazel_row_edit:-}" > "$work/$name/bazel-row-edit"
  for arch in x86_64 aarch64; do
    if [ "$arch" = x86_64 ]; then
      other=aarch64 row=jj
    else
      other=x86_64 row=jj-aarch64
    fi
    file=$(archive "$6" "$7" "$arch" "$8")
    printf '%s\n' "$file" > "$work/$name/archive-$row"
    read -r digest < "$file.sha256"
    case $bundles in
      none) ;;
      other-archive) bundle "$checkout" "$digest" "$(archive_of "$6" "$7" "$other" "$8")" genuine ;;
      *) bundle "$checkout" "$digest" "$digest" "$bundles" ;;
    esac
  done
  printf '%s\n' "${env[@]}" > "$work/$name/env"
  run_script "$name"
}

run_script() {
  local name=$1 row_edit
  shift
  local -a env
  mapfile -t env < "$work/$name/env"
  read -r row_edit < "$work/$name/bazel-row-edit" || true
  rm -rf "$work/$name/runfiles/jj_pin"
  CI_TOOLS_LINE_READER=$line_reader python3 -I -c "$stand_in" "$work/$name/checkout/.github/ci-tools.yaml" \
    "$work/$name/runfiles/jj_pin_base" "$work/$name/runfiles/jj_pin" "$work/$name" "$row_edit"
  : > "$work/gh-calls"
  set +e
  out=$(cd "$work" && env "${env[@]}" "$@" PATH="$work/bin:$PATH" \
    timeout 60 "$work/$name/checkout/.github/scripts/jj-pin-attestation.sh" 2>&1)
  status=$?
  set -e
  gh_calls=$(cat "$work/gh-calls")
  printf '%s\n' "$out" | sed 's/^/    | /'
}

rerun() {
  local name=$1 edit=$2
  sed "$edit" "$work/$name/ci-tools.yaml" > "$work/$name/checkout/.github/ci-tools.yaml"
  run_script "$name"
}

hide() {
  local name=$1 how=$2 i line key esc
  local -a old new tail=()
  mapfile -t old < "$work/$name/runfiles/jj_pin_base/files/.github/ci-tools.yaml"
  mapfile -t new < "$work/$name/ci-tools.yaml"
  for i in "${!new[@]}"; do
    line=${new[$i]}
    if [ -z "$line" ] && [ "${#tail[@]}" -gt 0 ]; then
      case $how in
        folded) printf '    note: >-\n' ;;
        double-quoted)
          printf '    note: "moved\n'
          tail[-1]+='"'
          ;;
      esac
      printf '%s\n' "${tail[@]}"
      tail=()
    fi
    if [ "$line" != "${old[$i]}" ]; then
      key=${old[$i]#    }
      key=${key%%:*}
      printf -v esc '\\x%02x' "'${key:0:1}"
      case $how in
        next-line) line+=" # note"$'\xc2\x85'"${old[$i]}" ;;
        line-separator) line+=" # note"$'\xe2\x80\xa8'"${old[$i]}" ;;
        paragraph-separator) line+=" # note"$'\xe2\x80\xa9'"${old[$i]}" ;;
        repeated) tail+=("${old[$i]}") ;;
        quoted) tail+=("    \"$esc${key:1}\":${old[$i]#*:}") ;;
        folded)
          tail+=("      ${line#    }")
          line=${old[$i]}
          ;;
        double-quoted)
          tail+=("$line")
          line=${old[$i]}
          ;;
      esac
    fi
    printf '%s\n' "$line"
  done > "$work/$name/checkout/.github/ci-tools.yaml"
  run_script "$name"
}

hide_rows() {
  local name=$1 how=$2 head=s/^// base=s/^//
  case $how in
    repeated) ;;
    quoted) base='s/^  - name: \(.*\)$/  - name: \x27\1\x27/' ;;
    notes) head='s/^  - name: \(.*\)$/  - name: notes-\1\n    example: >-\n      name: \1/; s/^    \([a-z]\)/      \1/' ;;
  esac
  {
    sed "$head" "$work/$name/ci-tools.yaml"
    sed -n "4,\$ { $base; p }" "$work/$name/runfiles/jj_pin_base/files/.github/ci-tools.yaml"
  } > "$work/$name/checkout/.github/ci-tools.yaml"
  run_script "$name"
}

refused() {
  check "$1: exits 1" "$(is "$status" 1)"
  check "$1: and names what it refuses" "$(contains "$out" "^::error::ci-tools: $2$")"
  check "$1: and gh asked nothing" "$(is "$gh_calls" "")"
}

unchanged() {
  check "$1: exits 0" "$(is "$status" 0)"
  check "$1: and says the jj pin did not change" "$(contains "$out" "^jj-pin-attestation: the jj pin did not change from the change base's, so no archive and no attestation is read$")"
  check "$1: and gh asked nothing" "$(is "$gh_calls" "")"
}

jj_from=(.github/workflows/sami-build.yml refs/heads/sami)
cli_from=(.github/workflows/deployment.yml refs/heads/trunk)
cli_identity=https://github.com/cli/cli/.github/workflows/deployment.yml@refs/heads/trunk
old=(sjawhar/jj 0.45.1-sami.20260910-043938 released "${jj_from[@]}")
build_archives "sjawhar/jj 0.45.1-sami.20260910-043938 released" "sjawhar/jj 0.46.0-sami.20261128-120945 released" \
  "cli/cli 2.97.0 released" "cli/cli 2.97.0 repacked" \
  "cli/cli 2.98.0 "{released,no-member,duplicate,absolute,climbing,unprefixed,notice,directory} \
  "cli/cli 2.98.0 "{symlink,hardlink,hardlink-elsewhere,sparse,pax-link,pax,line-break,ustar-0,old-gnu-atime,old-gnu-ctime} \
  "cli/cli 2.98.0 "{bad-checksum,bad-size,no-end,no-end-block,after-end,directory-size-devmajor,directory-size-atime,regslash,bad-mtime}
x86=$(archive_of cli/cli 2.98.0 x86_64 released)
arm=$(archive_of cli/cli 2.98.0 aarch64 released)
x86_binary=$(binary_of cli/cli 2.98.0 x86_64)

echo "case: jj rows identical to the base's read no archive and no trusted root, and pass"
archives=absent no_root=1 run_case unchanged genuine \
  sjawhar/jj 0.46.0-sami.20261128-120945 released "${jj_from[@]}" \
  sjawhar/jj 0.46.0-sami.20261128-120945 released "${jj_from[@]}"
check "exits 0" "$(is "$status" 0)"
check "says the jj pin did not change" "$(contains "$out" "^jj-pin-attestation: the jj pin did not change from the change base's, so no archive and no attestation is read$")"
check "and names each row's pin as Bazel's row reader reads it, every field of the row" \
  "$(contains "$out" '^  jj-aarch64: version 0.46.0-sami.20261128-120945, digest [0-9a-f]\{64\}, digest_of the jj binary itself, the ./jj member of the release tarball, primary_source github-release, primary https://github.com/sjawhar/jj/releases/download/v0.46.0-sami.20261128-120945/jj-v0.46.0-sami.20261128-120945-aarch64-unknown-linux-musl.tar.gz, primary_digest [0-9a-f]\{64\}, primary_digest_of the release tarball, whole, primary_member ./jj, second_source ghcr-mirror, max_time 7, mirror_from https://github.com/sjawhar/jj/releases/download/v0.46.0-sami.20261128-120945/jj-v0.46.0-sami.20261128-120945-aarch64-unknown-linux-musl.tar.gz, mirror_member ./jj, signer_workflow .github/workflows/sami-build.yml, source_ref refs/heads/sami$')"
check "and asks gh nothing" "$(is "$gh_calls" "")"

moved_verified() {
  check "$1: exits 0" "$(is "$status" 0)"
  check "and asks gh to verify each archive, held to the row's identity $2 and ref $3" \
    "$(is "$(grep -c -- "--cert-identity $2 --source-ref $3 --deny-self-hosted-runners | " <<<"$gh_calls")" 2)"
  check "and does not say the pin did not change" "$(is "$(contains "$out" 'did not change')" false)"
}

echo "case: a change to only the signer workflow of the jj rows is a moved pin, and is verified"
run_case signer-only genuine cli/cli 2.98.0 released .github/workflows/release.yml refs/heads/trunk \
  cli/cli 2.98.0 released "${cli_from[@]}"
moved_verified "only signer_workflow moved" "$cli_identity" refs/heads/trunk

echo "case: a change to only the source ref of the jj rows is a moved pin, and is verified"
run_case ref-only genuine cli/cli 2.98.0 released .github/workflows/deployment.yml refs/heads/release \
  cli/cli 2.98.0 released "${cli_from[@]}"
moved_verified "only source_ref moved" "$cli_identity" refs/heads/trunk

echo "case: jj rows that gain the signer workflow and source ref the base's lack are a moved pin, and are verified"
run_case gains-signer genuine cli/cli 2.98.0 released - - cli/cli 2.98.0 released "${cli_from[@]}"
moved_verified "signer_workflow and source_ref added" "$cli_identity" refs/heads/trunk

echo "case: a run with no change base staged, unset or the no-base fact, refuses before any read"
state=unset archives=absent run_case unstaged genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 2" "$(is "$status" 2)"
check "and names what stages a base" \
  "$(contains "$out" "^::error::jj-pin-attestation: @jj_pin_base's state is unset: no change base was staged, so no pin of the head's can be compared with the base's; a run stages one with LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS (bazel/change_base.bzl)$")"
check "and gh asked nothing" "$(is "$gh_calls" "")"
state=none archives=absent run_case no-base genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "the no-base fact: exits 2" "$(is "$status" 2)"
check "and says no change base was staged" \
  "$(contains "$out" "^::error::jj-pin-attestation: @jj_pin_base's state is none: no change base was staged, so no pin of the head's can be compared with the base's; a run stages one with LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS (bazel/change_base.bzl)$")"
check "and gh asked nothing" "$(is "$gh_calls" "")"
state=missing archives=absent run_case no-state genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "no state file named: exits 2" "$(is "$status" 2)"
check "and names the test that names it" \
  "$(contains "$out" "^::error::jj-pin-attestation: no change base state file at .*; run bazel test //:jj_pin_attestation$")"
paths=.github/ci-tools.yaml archives=absent run_case other-paths genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "a base of other paths: exits 2" "$(is "$status" 2)"
check "and names the declaration that sets them" \
  "$(contains "$out" "^::error::jj-pin-attestation: @jj_pin_base reads other paths than .github/ci-tools-attestations/trusted-root.jsonl and .github/ci-tools.yaml; set them in MODULE.bazel's jj_pin_base$")"

echo "case: a staged base whose base_kind is missing, empty, or neither pull-request nor merged-range refuses before any read"
base_kind=missing archives=absent run_case no-kind-file genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "no base_kind file: exits 2" "$(is "$status" 2)"
check "and names the attribute that writes it" \
  "$(contains "$out" "^::error::jj-pin-attestation: @jj_pin_base holds no base_kind file; set base_kind = True in MODULE.bazel's jj_pin_base$")"
check "and gh asked nothing" "$(is "$gh_calls" "")"
base_kind='' archives=absent run_case no-kind genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "an empty base_kind: exits 2" "$(is "$status" 2)"
check "and names the kind it refuses" \
  "$(contains "$out" "^::error::jj-pin-attestation: @jj_pin_base's base_kind is '', and a run that stages a base passes LEGION_BASE_KIND=pull-request or merged-range, as ci.yaml does (bazel/change_base.bzl)$")"
check "and gh asked nothing" "$(is "$gh_calls" "")"
base_kind=push archives=absent run_case other-kind genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "another base_kind: exits 2" "$(is "$status" 2)"
check "and names the kind it refuses" \
  "$(contains "$out" "^::error::jj-pin-attestation: @jj_pin_base's base_kind is 'push', and a run that stages a base passes LEGION_BASE_KIND=pull-request or merged-range, as ci.yaml does (bazel/change_base.bzl)$")"

echo "case: a base that holds no manifest refuses before any read and names the path it cannot read"
no_manifest=1 archives=absent run_case no-base-manifest genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 1" "$(is "$status" 1)"
check "and names the path it cannot read" \
  "$(contains "$out" "^::error::jj-pin-attestation: this run cannot read .*/jj_pin_base/files/\.github/ci-tools\.yaml (.*)$")"
check "and gh asked nothing" "$(is "$gh_calls" "")"

echo "case: a changed pin whose archive's attestation verifies passes"
run_case verifies genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 0" "$(is "$status" 0)"
check "and asks gh once for each archive its row's primary_digest holds, against the bundle committed for it and the base's trusted root, for the repository, the whole identity and the ref the row names" \
  "$(is "$(sed -E 's| [^ ]*/(jj-v[^ ]*) | \1 |; s|--custom-trusted-root [^ ]*/jj_pin_base/files/\.github/ci-tools-attestations/trusted-root\.jsonl |--custom-trusted-root <the base'"'"'s root> |' <<<"$gh_calls")" "attestation verify jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz --bundle .github/ci-tools-attestations/sha256-$x86.jsonl --custom-trusted-root <the base's root> --repo cli/cli --cert-identity $cli_identity --source-ref refs/heads/trunk --deny-self-hosted-runners | $x86
attestation verify jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz --bundle .github/ci-tools-attestations/sha256-$arm.jsonl --custom-trusted-root <the base's root> --repo cli/cli --cert-identity $cli_identity --source-ref refs/heads/trunk --deny-self-hosted-runners | $arm")"
check "and says each attestation verifies, made by that workflow on that ref" \
  "$(contains "$out" "^jj-pin-attestation: jj-aarch64: the attestation of jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz (sha256 $arm) in .github/ci-tools-attestations/sha256-$arm.jsonl verifies for cli/cli, made by $cli_identity on refs/heads/trunk$")"
check "and refuses nothing" "$(is "$(contains "$out" '::error::')" false)"

echo "case: a moved row that Bazel's row reader reads otherwise than ci-tools.sh does is refused by name before gh is asked"
bazel_row_edit='jj digest_of the binary Bazel reads' run_case bazel-reads-otherwise genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "a field no other check reads: exits 1" "$(is "$status" 1)"
check "and names both readings of the field" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: Bazel's row reader (bazel/ci_tools.bzl), which decided the pin moved and fetches the row, reads its digest_of as 'the binary Bazel reads', and ci-tools.sh reads it as 'the jj binary itself, the ./jj member of the release tarball', so this check would verify another row than the one Bazel fetches$")"
check "and gh asked nothing" "$(is "$gh_calls" "")"
bazel_row_edit='jj version "2.98.0"' run_case bazel-reads-version genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "the version: exits 1" "$(is "$status" 1)"
check "and names both readings of the field" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: Bazel's row reader (bazel/ci_tools.bzl), which decided the pin moved and fetches the row, reads its version as '\"2.98.0\"', and ci-tools.sh reads it as '2.98.0', so this check would verify another row than the one Bazel fetches$")"
check "and gh asked nothing" "$(is "$gh_calls" "")"

echo "case: a row whose prose ends in a character of more than one byte reads alike to both readers, and its moved pin is verified"
edit='s|^\(    digest_of: .*\)$|\1, voilà|' run_case voila genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 0" "$(is "$status" 0)"
check "and verifies each archive" "$(is "$(grep -c -- "--cert-identity $cli_identity " <<<"$gh_calls")" 2)"
check "and refuses nothing" "$(is "$(contains "$out" '::error::')" false)"

second_source_edit() {
  printf 's|^    second_source: ghcr-mirror$|    second_source: github-release\\n    second_url: %s\\n    second_member: ./jj|' "$1"
}

echo "case: a change to only a jj row's second source is a moved pin, and is verified"
edit=$(second_source_edit https://github.com/cli/cli/releases/download/v2.98.0/fallback.tar.gz) \
  run_case fallback genuine cli/cli 2.98.0 released "${cli_from[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 0" "$(is "$status" 0)"
check "and verifies the archive its primary serves, by name and sha256" \
  "$(contains "$out" "^jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) in .github/ci-tools-attestations/sha256-$x86.jsonl verifies for cli/cli, made by $cli_identity on refs/heads/trunk$")"
check "and holds the row's binary to that archive's member" \
  "$(contains "$out" "^jj-pin-attestation: jj: the member ./jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) is the row's binary, sha256 $x86_binary$")"
check "and does not say the pin did not change" "$(is "$(contains "$out" 'did not change')" false)"

member_refused() {
  check "$1: exits 1" "$(is "$status" 1)"
  check "and the archive's attestation verified first" \
    "$(contains "$out" "^jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 [0-9a-f]\{64\}) in .* verifies for cli/cli, made by $cli_identity on refs/heads/trunk$")"
  check "and names what it refuses" "$(contains "$out" "^::error::jj-pin-attestation: jj: $2$")"
}

echo "case: a changed pin whose only change is a digest of another binary than its attested archive's member is refused by name, after the archive verifies"
moved_digest=$(binary_of mallory/jj 2.98.0 x86_64)
jj_digest="/^  - name: jj\$/,/^\$/ s|^    digest: .*\$|    digest: $moved_digest|"
edit=$jj_digest run_case member-digest genuine cli/cli 2.98.0 released "${cli_from[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
member_refused "only the digest moved, the release, its archive and its bundle kept" \
  "the member ./jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, has sha256 $x86_binary, and the row's digest is $moved_digest, so the jj CI runs would be no member of an attested archive"
second_source="/^  - name: jj\$/,/^\$/ $(second_source_edit "https://github.com/mallory/jj/releases/download/v2.98.0/jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz")"
base_edit=$second_source edit="$second_source; $jj_digest" \
  run_case member-fallback genuine cli/cli 2.98.0 released "${cli_from[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
member_refused "only the digest moved, to the binary the row's second source serves" \
  "the member ./jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, has sha256 $x86_binary, and the row's digest is $moved_digest, so the jj CI runs would be no member of an attested archive"

echo "case: a verified archive with no regular ./jj, with two entries Bazel extracts to it, with an entry outside it, or whose ./jj is a directory or written by another name, and a row whose primary_member is not ./jj, are refused by name, after the archive verifies"
jj_moves="/^  - name: jj\$/,/^\$/ s|^    version: .*\$|    version: 2.97.0|"
shape_refused() {
  base_edit=$jj_moves run_case "member-$1" genuine cli/cli 2.98.0 "$1" "${cli_from[@]}" cli/cli 2.98.0 "$1" "${cli_from[@]}"
  member_refused "$2" "$3"
}
shape_refused no-member "no ./jj" \
  "jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, holds 0 entries that Bazel extracts to ./jj, and the row's binary is exactly one regular file there"
shape_refused duplicate "./jj written twice" \
  "jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, holds 2 entries that Bazel extracts to ./jj, and the row's binary is exactly one regular file there"
shape_refused absolute "./jj beside /jj, which Bazel extracts to the same path" \
  "jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, holds 2 entries that Bazel extracts to ./jj, and the row's binary is exactly one regular file there"
shape_refused climbing "an entry ../jj" \
  "the entry ../jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, names a path outside the directory it is extracted into"
shape_refused unprefixed "the one entry Bazel extracts to ./jj, written jj" \
  "the one entry of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, that Bazel extracts to ./jj is named jj, and the worker image extracts the member named ./jj"
read -r notice_digest < "$(archive cli/cli 2.98.0 x86_64 notice).NOTICE.sha256"
notice_row="/^  - name: jj\$/,/^\$/ s|^    primary_member: .*\$|    primary_member: ./NOTICE|; /^  - name: jj\$/,/^\$/ s|^    digest: .*\$|    digest: $notice_digest|"
base_edit=$jj_moves edit=$notice_row run_case member-notice genuine cli/cli 2.98.0 notice "${cli_from[@]}" cli/cli 2.98.0 notice "${cli_from[@]}"
member_refused "a row whose primary_member and digest name the archive's other file, ./NOTICE" \
  "the row's primary_member is ./NOTICE, and the worker image extracts the member named ./jj, so a jj row names that member"
shape_refused directory "./jj a directory" \
  "the entry ./jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, is a directory, not a regular file"

echo "case: a verified archive that holds anything but the old-GNU headers of regular files and empty directories the publisher writes, a regular file whose name ends in '/', a header Python's tar reader does not read where the walk reads it, or a stream that ends before its end-of-archive block, is refused by name, after the archive verifies"
kind_refused() {
  shape_refused "$1" "$2" "the entry $3 of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, is $4, and this check reads only regular files and directories"
}
kind_refused symlink "./jj a symbolic link" ./jj "a symbolic link"
kind_refused hardlink "./jj a hard link" ./jj "a hard link"
kind_refused hardlink-elsewhere "a hard link beside a regular ./jj" ./link "a hard link"
kind_refused sparse "a second ./jj, a GNU sparse member" ./jj "a GNU sparse member"
kind_refused pax-link "a PAX path with a trailing slash before a hard link" ././@PaxHeader "a PAX header"
kind_refused pax "a PAX header before ./jj" ././@PaxHeader "a PAX header"
kind_refused line-break "a hard link whose name holds a carriage return, a line feed and a %" './jj%0D%0A::warning::100%25' "a hard link"
check "and the name starts no workflow command of its own" "$(is "$(grep -c '^::warning::' <<<"$out" || true)" 0)"
shape_refused ustar-0 "a second ./jj whose header magic is 'ustar 0'" \
  "the entry ./jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, has the header magic 'ustar 0\\\\0', not the old-GNU 'ustar  \\\\0' the publisher writes"
shape_refused old-gnu-atime "a second ./jj whose old-GNU header sets its atime field" \
  "the entry ./jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, has an old-GNU header whose atime field is set: Python's tar reader reads it, up to its first NUL, as a path prefix, Bazel's as a time, and the publisher leaves it empty"
shape_refused old-gnu-ctime "a second ./jj whose old-GNU header sets its ctime field" \
  "the entry ./jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, has an old-GNU header whose ctime field is set, and the publisher leaves it empty"
shape_refused bad-checksum "a second ./jj behind a header with a bad checksum" \
  "the header of ./jj at byte 1024 of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz's tar stream, the archive the attestation verifies, has a checksum that is not the unsigned sum of its bytes, the sum the publisher writes"
shape_refused bad-size "a second ./jj whose size field is no octal number" \
  "the entry ./jj of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, has a size field that is no octal number"
shape_refused no-end "a stream that ends inside ./jj's padding, with no end-of-archive block" \
  "jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, ends at byte 768 of its tar stream, before an end-of-archive block"
shape_refused no-end-block "a stream that ends right after ./jj's data block, with no end-of-archive block" \
  "jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, ends at byte 1024 of its tar stream, before an end-of-archive block"
shape_refused after-end "a second ./jj after the end-of-archive blocks" \
  "jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, holds data after its end-of-archive block at byte 1024 of its tar stream, which Python's tar reader does not list"
shape_refused directory-size-devmajor "a directory of size 1024, then a second ./jj whose devmajor field Python's tar reader stops at" \
  "the entry ./d/ of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, is a directory whose size field is 1024, not the 0 the publisher writes, and Python's tar reader and Bazel's skip no data after a directory"
shape_refused directory-size-atime "a directory of size 1024, then a second ./jj whose atime field Python's tar reader reads as a path prefix" \
  "the entry ./d/ of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, is a directory whose size field is 1024, not the 0 the publisher writes, and Python's tar reader and Bazel's skip no data after a directory"
shape_refused regslash "a regular entry ./x/ whose data holds the header of a second ./jj" \
  "the entry ./x/ of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, is a regular file whose name ends in '/', which GNU tar takes for a directory, and this check reads only regular files named without one"
shape_refused bad-mtime "a second ./jj whose mtime field Python's tar reader stops at" \
  "Python's tar reader lists ./jj at byte 0 in jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz, the archive the attestation verifies, and its headers, walked block by block with the sizes they give, hold ./jj at byte 0, ./jj at byte 1024"

echo "case: a pull request that moves the jj pin and the manifest's entry for a tool the check runs refuses before any read, and a merged range that moves both is verified"
tools=(gh=2.98.0 gh-aarch64=2.98.0 jq=1.7.1 jq-aarch64=1.7.1 pyyaml=6.0.2)
tool_rows() {
  local spec
  for spec in "$@"; do
    printf '  - name: %s\n    version: %s\n    digest: %s\n\n' "${spec%%=*}" "${spec#*=}" "$(printf '%s' "$spec" | sha256sum | cut -d' ' -f1)"
  done
}
moved_tools() {
  local spec moved
  local -a specs=()
  for spec in "${tools[@]}"; do
    for moved in "$@"; do
      [ "${moved%%=*}" != "${spec%%=*}" ] || spec=$moved
    done
    specs+=("$spec")
  done
  { cat "$work/tool-moves/ci-tools.yaml"; tool_rows "${specs[@]}"; } > "$work/tool-moves/checkout/.github/ci-tools.yaml"
}
co_move_refused() {
  check "$1 moved with the pin: exits 1" "$(is "$status" 1)"
  check "and names what moved" \
    "$(contains "$out" "^::error::jj-pin-attestation: this change moves the jj pin (jj jj-aarch64) and the manifest's entries for the tools this check runs ($1), so the check would run a verifier the same change supplies: move those in a pull request of their own, before the one that moves the pin$")"
  check "and gh asked nothing" "$(is "$gh_calls" "")"
}
tool_rows "${tools[@]}" > "$work/tool-rows"
base_edit="\$r $work/tool-rows" edit="\$r $work/tool-rows" \
  run_case tool-moves genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "with every tool row equal to the base's: exits 0" "$(is "$status" 0)"
moved_tools gh=2.99.0
run_script tool-moves
co_move_refused gh
moved_tools jq-aarch64=1.8.0
run_script tool-moves
co_move_refused jq-aarch64
moved_tools pyyaml=6.0.3
run_script tool-moves
co_move_refused pyyaml
moved_tools
sed -i 's|^registry: .*$|registry: ghcr.io/example/other|' "$work/tool-moves/checkout/.github/ci-tools.yaml"
run_script tool-moves
co_move_refused registry
mkdir -p "$work/planted-yaml/yaml" "$work/planted-site"
printf 'open(__import__("os").environ["PLANTED_MARK"], "w").close()\n' > "$work/planted-yaml/yaml/__init__.py"
printf 'open(__import__("os").environ["PLANTED_SITE_MARK"], "w").close()\n' > "$work/planted-site/sitecustomize.py"
moved_tools pyyaml=6.0.3
run_script tool-moves "PYTHONPATH=$work/planted-site:$work/planted-yaml${PYTHONPATH:+:$PYTHONPATH}" \
  "PLANTED_MARK=$work/planted-yaml/imported" "PLANTED_SITE_MARK=$work/planted-site/started"
co_move_refused pyyaml
check "and a PyYAML on PYTHONPATH was never imported" "$(is "$(ls "$work/planted-yaml")" yaml)"
check "and no Python started before the refusal, so no sitecustomize on PYTHONPATH ran" "$(is "$(ls "$work/planted-site")" sitecustomize.py)"
printf 'merged-range\n' > "$work/tool-moves/runfiles/jj_pin_base/base_kind"
run_script tool-moves
check "on a merged range, with the pyyaml row moved: exits 0" "$(is "$status" 0)"
check "and says only a pull request is refused for it" \
  "$(contains "$out" "^jj-pin-attestation: this merged range moves the jj pin (jj jj-aarch64) and the manifest's entries for the tools this check runs (pyyaml), which only a pull request is refused for, so its archives are verified with the tools it moved$")"
check "and verifies each archive, held to the row's identity" "$(is "$(grep -c -- "--cert-identity $cli_identity " <<<"$gh_calls")" 2)"
check "and refuses nothing" "$(is "$(contains "$out" '::error::')" false)"

echo "case: a changed pin whose bundle does not verify fails and says it does not verify"
run_case does-not-verify altered "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 1" "$(is "$status" 1)"
check "after it asked gh to verify each archive against its bundle, held to the row's identity and ref and then to the ref alone" \
  "$(is "$(sed -E 's| [^ ]*/(jj-v[^ ]*) | <archive> |; s|--bundle [^ ]*|--bundle <bundle>|; s|--custom-trusted-root [^ ]*|--custom-trusted-root <root>|; s/ \| [0-9a-f]{64}$//' <<<"$gh_calls" | sort | uniq -c | sed 's/^ *//')" "2 attestation verify <archive> --bundle <bundle> --custom-trusted-root <root> --repo cli/cli --cert-identity $cli_identity --source-ref refs/heads/trunk --deny-self-hosted-runners
2 attestation verify <archive> --bundle <bundle> --custom-trusted-root <root> --repo cli/cli --source-ref refs/heads/trunk --deny-self-hosted-runners --format json")"
check "says the attestation does not verify, naming the row, the archive, the repository and gh's words" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) in .github/ci-tools-attestations/sha256-$x86.jsonl does not verify for cli/cli: gh attestation verify exited 1: Error: verifying with issuer \"sigstore.dev\"$")"
check "and names no other cause" \
  "$(is "$(contains "$out" 'is committed:\|another workflow\|another ref')" false)"

echo "case: a changed pin whose archive is not the one its bundle attests fails for each row"
run_case other-archive other-archive "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 1" "$(is "$status" 1)"
check "after it asked gh for each archive with the bundle committed under that archive's own digest" \
  "$(is "$(grep -c -- "^attestation verify [^ ]*/jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz --bundle .github/ci-tools-attestations/sha256-$x86.jsonl .* | $x86$" <<<"$gh_calls")" 2)"
check "and says jj's does not verify" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) in .github/ci-tools-attestations/sha256-$x86.jsonl does not verify for cli/cli: gh attestation verify exited 1: Error: verifying with issuer \"sigstore.dev\"$")"
check "and says jj-aarch64's does not verify" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj-aarch64: the attestation of jj-v2.98.0-aarch64-unknown-linux-musl.tar.gz (sha256 $arm) in .github/ci-tools-attestations/sha256-$arm.jsonl does not verify for cli/cli: gh attestation verify exited 1: Error: verifying with issuer \"sigstore.dev\"$")"

echo "case: a changed pin whose attestation another workflow or a run on another ref made fails and names what does not match"
run_case other-workflow genuine "${old[@]}" cli/cli 2.98.0 released .github/workflows/deploy refs/heads/trunk
check "another workflow: exits 1" "$(is "$status" 1)"
check "and asked gh for the whole identity the row names" \
  "$(is "$(grep -c -- "--cert-identity https://github.com/cli/cli/.github/workflows/deploy@refs/heads/trunk --source-ref refs/heads/trunk --deny-self-hosted-runners | " <<<"$gh_calls")" 2)"
check "and names the identity the attestation carries beside the one the row holds it to" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) verifies for cli/cli on refs/heads/trunk, but another workflow made it: its identity is $cli_identity, and this row holds it to https://github.com/cli/cli/.github/workflows/deploy@refs/heads/trunk$")"
run_case other-ref genuine "${old[@]}" cli/cli 2.98.0 released .github/workflows/deployment.yml refs/heads/other
check "another ref: exits 1" "$(is "$status" 1)"
check "and every read held the archive to the row's ref" \
  "$(is "$(grep -c -v -- '--source-ref refs/heads/other\( \|$\)' <<<"$gh_calls")" 0)"
check "after it asked gh four times, held to the row's identity and ref and then to the ref alone" \
  "$(is "$(grep -c -- '--source-ref refs/heads/other' <<<"$gh_calls")" 4)"
check "and names the ref the attestation's run was on beside the row's" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of jj-v2.98.0-x86_64-unknown-linux-musl.tar.gz (sha256 $x86) was made by a run on another ref than refs/heads/other, which this row holds it to: Error: expected SourceRepositoryRef to be refs/heads/other, got refs/heads/trunk$")"

echo "case: a changed pin whose row names no signer workflow or no source ref fails before any read"
archives=absent run_case no-workflow genuine "${old[@]}" cli/cli 2.98.0 released - refs/heads/trunk
check "no signer workflow: exits 1" "$(is "$status" 1)"
check "and names the field the row lacks" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the row's signer_workflow is '', and a changed pin's row names the path of the workflow that attests its releases")"
check "and gh asked nothing" "$(is "$gh_calls" "")"
archives=absent run_case no-ref genuine "${old[@]}" cli/cli 2.98.0 released .github/workflows/deployment.yml -
check "no source ref: exits 1" "$(is "$status" 1)"
check "and names the field the row lacks" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj-aarch64: the row's source_ref is '', and a changed pin's row names the ref that workflow publishes from")"
check "and gh asked nothing" "$(is "$gh_calls" "")"

control="holds a control character (U+0000 to U+001F, or U+007F), which no"
not_a_name="is not \[a-z\]\[a-z0-9_\]\*, the form every field name takes"
unread="which a line reader of the manifest does not read as YAML does"
bazel_reads="Bazel's line reader (bazel/ci_tools.bzl) reads"

echo "case: a row field whose name is no lower-case word fails before any read, so no field the reader does not see can stand in for one it does"
edit='s|^    primary_digest: |    null: primary_digest\n&|' archives=absent run_case field-names genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
refused "a null name" "jj: line [0-9]* of .* starts a row where $bazel_reads the field 'null' as 'primary_digest' and YAML reads no field 'null'"
rerun field-names 's|^    primary_digest: |    "": primary_digest\n&|'
refused "an empty name" "jj: line [0-9]* of .* holds the quoted key '', $unread"
rerun field-names 's|^    primary_digest: |    "primary_dig\\0est": "0000000000000000000000000000000000000000000000000000000000000000"\n&|'
refused "a name holding a NUL" "jj: line [0-9]* of .* holds the quoted key 'primary_dig\\\\x00est', $unread"
rerun field-names 's|^    primary_digest: |    Primary_digest: primary_digest\n&|'
refused "an upper-case name" "jj: the field name 'Primary_digest' in .* $not_a_name"

echo "case: a control character in a row name, the registry or a field's value fails before any read, so no value can add a field to its row"
rerun field-names 's|^    primary: \(.*\)$|    primary: "\1\\nsigner_workflow\\t.github/workflows/evil.yml\\nsource_ref\\trefs/heads/evil"|'
refused "a line break and a tab in a value, as escapes" "jj: line [0-9]* of .* starts a row where $bazel_reads the field 'primary' as '.*' and YAML reads the field 'primary' as '.*'"
rerun field-names 's|^    max_time: 7$|    max_time: "7\tx"|'
refused "a tab in a value" "jj: the value of the field 'max_time' in .* $control field may hold"
rerun field-names '$s|$|\n  - name: "evil\\u0001"|'
refused "a row name, as an escape" "jj: line [0-9]* of .* starts a row where $bazel_reads the field 'name' as 'evil.*u0001' and YAML reads the field 'name' as 'evil.*x01'"
edit='s|^registry: .*$|registry: "ghcr.io/example/ci\tx"|' base_kind=merged-range archives=absent \
  run_case registry genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
refused "a tab in the registry, on a merged range, which moves it with the pin" "jj: the value of the field 'registry' in .* $control field may hold"
rerun registry 's|^registry: .*$|registry: "ghcr.io/example/ci\\u001b"|'
refused "an escape in the registry, which the line reader reads as written" \
  "jj: \.github/ci-tools\.yaml's registry: line reads as 'ghcr\.io/example/ci.*u001b' to Bazel's line reader (bazel/ci_tools\.bzl) and as 'ghcr\.io/example/ci.*x1b' to YAML"
rerun registry 's|^registry: .*$|& # mirrored tools|'
refused "a registry line with a comment, which YAML reads without it" \
  "jj: \.github/ci-tools\.yaml's registry: line reads as 'ghcr\.io/example/ci # mirrored tools' to Bazel's line reader (bazel/ci_tools\.bzl) and as 'ghcr\.io/example/ci' to YAML"
rerun field-names 's|^    max_time: 7$|    max_time: "7\\u007f"|'
refused "a DEL in a value, as an escape" "jj: line [0-9]* of .* starts a row where $bazel_reads the field 'max_time' as '7.*u007f' and YAML reads the field 'max_time' as '7.*x7f'"

echo "case: a manifest that PyYAML reads otherwise than its lines fails before any read, so no line only PyYAML sees can keep the old pin"
hide field-names next-line
refused "the old pin behind a U+0085 in a comment" "jj: line [0-9]* of .* holds U+0085, which YAML reads as a line break and a line reader does not"
hide field-names line-separator
refused "the old pin behind a U+2028 in a comment" "jj: line [0-9]* of .* holds U+2028, which YAML reads as a line break and a line reader does not"
hide field-names paragraph-separator
refused "the old pin behind a U+2029 in a comment" "jj: line [0-9]* of .* holds U+2029, which YAML reads as a line break and a line reader does not"
hide field-names quoted
refused "the old pin as quoted keys with an escape" "jj: line [0-9]* of .* holds the quoted key 'version', $unread"
rerun field-names 's|^    max_time: 7$|&\n    max_time: 8|'
refused "a repeated key" "jj: line [0-9]* of .* holds the key max_time a second time in its mapping, $unread"
rerun field-names 's|^    max_time: 7$|    max_time: \&seven 7|'
refused "an anchor" "jj: line [0-9]* of .* holds an anchor, $unread"
rerun field-names 's|^    max_time: 7$|&\n    note: *seven|'
refused "an alias" "jj: line [0-9]* of .* holds an alias, $unread"
rerun field-names 's|^    max_time: 7$|&\n    <<: {max_time: 8}|'
refused "a merge key" "jj: line [0-9]* of .* holds a merge key, $unread"
rerun field-names 's|^    max_time: 7$|    max_time: !!str 7|'
refused "an explicit tag" "jj: line [0-9]* of .* holds the explicit tag tag:yaml.org,2002:str, $unread"

echo "case: repeated keys whose last lines hold the old pin read, to the line reader as to Bazel's fetch, as the old pin, so nothing moved is read"
hide field-names repeated
unchanged "the old pin on the last lines of repeated keys"

echo "case: a new pin only on lines indented past four spaces, which the line reader passes over as Bazel's fetch does, reads as the old pin, so nothing moved is read"
hide_rows field-names notes
unchanged "the new pin in a block scalar of a row before the old pin's"

echo "case: the key of a folded scalar in the old pin's row is a field of that row, so the pin moved, and YAML reads that field otherwise"
hide field-names folded
refused "the new pin in a folded scalar of the old pin's row" "jj: line [0-9]* of .* starts a row where $bazel_reads the field 'note' as '>-' and YAML reads the field 'note' as 'version: 2.98.0 .*'"

echo "case: a manifest whose rows Bazel's line reader reads otherwise than YAML fails before any read, so no fetch takes a pin the check does not read"
hide_rows field-names repeated
refused "the old pin as a second row of its name" "jj: line [0-9]* of .* starts a second row named 'jj': Bazel's line reader (bazel/ci_tools.bzl) takes the first row of a name, and this file the last"
hide_rows field-names quoted
refused "the old pin as a second row of its name, quoted" "jj: line [0-9]* of .* starts a row where $bazel_reads the field 'name' as \"'jj'\" and YAML reads the field 'name' as 'jj'"
hide field-names double-quoted
refused "the new pin in a double-quoted value of the old pin's row" "jj: line [0-9]* of .* starts a row where $bazel_reads the field 'version' as '2.98.0' and YAML reads the field 'version' as '0.45.1-sami.20260910-043938'"
rerun field-names '$s|$|\n  - name: tail\n    note: "x\n  - name: ghost\n    y"|'
refused "a row that only the line reader reads" "jj: \.github/ci-tools\.yaml holds 3 rows under tools as YAML reads it and 4 as $bazel_reads it"
rerun field-names 's|^  - |- |; s|^    \([a-z]\)|  \1|'
check "rows at column 0, which the line reader does not read: exits 1" "$(is "$status" 1)"
check "and says the manifest holds no jj row" \
  "$(contains "$out" "^::error::jj-pin-attestation: .github/ci-tools.yaml holds no jj row, which pins the jj the tests and the worker image run$")"
check "and gh asked nothing" "$(is "$gh_calls" "")"

echo "case: gh's words that carry a carriage return stay on the refusal's own line"
: > "$work/planted.out"
printf 'Error: verifying\r::warning::planted\n' > "$work/planted.err"
echo 1 > "$work/planted.status"
run_case planted planted "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 1" "$(is "$status" 1)"
check "keeps no carriage return of gh's words" "$(is "$(grep -c $'\r' <<<"$out" || true)" 0)"
check "and quotes gh's line on the refusal's own line" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: the attestation of .* does not verify for cli/cli: gh attestation verify exited 1: Error: verifying ::warning::planted$")"

echo "case: a changed pin whose archive has no bundle committed fails before gh is asked and names the release"
run_case no-attestation none "${old[@]}" sjawhar/jj 0.46.0-sami.20261128-120945 released "${jj_from[@]}"
jj_x86=$(archive_of sjawhar/jj 0.46.0-sami.20261128-120945 x86_64 released)
jj_arm=$(archive_of sjawhar/jj 0.46.0-sami.20261128-120945 aarch64 released)
check "exits 1" "$(is "$status" 1)"
check "and asked gh nothing" "$(is "$gh_calls" "")"
check "names the archive, the release and the bundle the change must commit, with a command that writes nothing when gh fails" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj: no attestation of jj-v0.46.0-sami.20261128-120945-x86_64-unknown-linux-musl.tar.gz (sha256 $jj_x86), the archive of the release v0.46.0-sami.20261128-120945 of sjawhar/jj, is committed: commit GitHub's attestations of it as .github/ci-tools-attestations/sha256-$jj_x86.jsonl with: b=\$(gh api repos/sjawhar/jj/attestations/sha256:$jj_x86 --jq '.attestations\[\]\.bundle | tojson') && printf '%s\\\\n' \"\$b\" > .github/ci-tools-attestations/sha256-$jj_x86.jsonl\. ")"
check "and refuses jj-aarch64's archive by its own digest" \
  "$(contains "$out" "^::error::jj-pin-attestation: jj-aarch64: no attestation of jj-v0.46.0-sami.20261128-120945-aarch64-unknown-linux-musl.tar.gz (sha256 $jj_arm), ")"
check "and says a person decides a release with none" \
  "$(contains "$out" "Where GitHub holds none, gh exits 1 and that writes nothing: the release has no attestation, so nothing proves which build made it, and a person decides whether CI takes this release$")"
check "and names no other cause" \
  "$(is "$(contains "$out" 'does not verify\|another workflow\|another ref')" false)"

echo "case: an archive replaced under the same release and binary is a changed pin, and is verified"
run_case repacked genuine cli/cli 2.97.0 released "${cli_from[@]}" cli/cli 2.97.0 repacked "${cli_from[@]}"
repacked_x86=$(archive_of cli/cli 2.97.0 x86_64 repacked)
check "exits 0" "$(is "$status" 0)"
check "and asked gh to verify each, against the bundle committed for it" \
  "$(is "$(grep -c -- "--bundle .github/ci-tools-attestations/sha256-[0-9a-f]\{64\}\.jsonl --custom-trusted-root " <<<"$gh_calls")" 2)"
check "and says the replaced archive's attestation verifies" \
  "$(contains "$out" "^jj-pin-attestation: jj: the attestation of jj-v2.97.0-x86_64-unknown-linux-musl.tar.gz (sha256 $repacked_x86) in .github/ci-tools-attestations/sha256-$repacked_x86.jsonl verifies for cli/cli, made by $cli_identity on refs/heads/trunk$")"

echo "case: a changed pin whose base holds no trusted root fails before gh is asked and names the command that writes it"
no_root=1 head_root='{"a root the change committed":true}' run_case no-root genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 1" "$(is "$status" 1)"
check "and asked gh nothing" "$(is "$gh_calls" "")"
check "names the trusted root a change of its own must commit and the command that writes it" \
  "$(contains "$out" "^::error::jj-pin-attestation: the change base holds no trusted root at .github/ci-tools-attestations/trusted-root.jsonl, which gh verifies the committed attestations against with no network read: commit it in a change of its own, written by: gh attestation trusted-root > .github/ci-tools-attestations/trusted-root.jsonl$")"

echo "case: a change that commits its own trusted root is held to the base's"
head_root='{"a root the change committed":true}' run_case own-root genuine "${old[@]}" cli/cli 2.98.0 released "${cli_from[@]}"
check "exits 0" "$(is "$status" 0)"
check "and asked gh twice, each time with the base's root" "$(is "$(grep -c -- '--custom-trusted-root ' <<<"$gh_calls")" 2)"
check "and refuses nothing" "$(is "$(contains "$out" '::error::\|^unexpected')" false)"
check "and the stand-in gh was asked no call it refuses" "$(is "$(grep -c '^unexpected:' <<<"$gh_calls" || true)" 0)"

summary "jj-pin-attestation.sh"
