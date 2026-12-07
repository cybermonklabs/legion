#!/usr/bin/env bash
# The check that no file a job uploads holds a value of the cache's identity (R22): the step just
# before the job's first actions/upload-artifact, and again before a later upload of files it did
# not read. On any hit it fails, and each upload that reads its paths from it runs only where it
# passed, so no file with a hit is uploaded.
# why: .github/ci-notes/ci.md#no-upload-holds-a-value-of-the-caches-identity
#
# The step's env holds:
#   UPLOADS        one line for each path an upload takes, `<key> <path>`. On a pass the script
#                  writes each key's paths, one a line, as the step's output <key>, and that
#                  upload's `path:` reads it, so the scan and the upload read one list. A path that
#                  does not exist is no file, as `if-no-files-found: ignore` takes it. A glob or an
#                  exclusion is refused.
#   GITHUB_OUTPUT  the step's output file.
#   each value of the identity that the job holds, under its own name (IDENTITY below), from
#   where the job holds it (a secret, or the masked output of the role's sign-in). An empty or
#   unset one is not held, and nothing is searched for it.
#
# It reads every file under the paths as bytes, binaries and disk-cache blobs included, a symlink
# followed and a broken one skipped as the upload does. It also reads the decompressed contents of
# each .zst (the compact execution log among them), .gz, .tgz and .zip file, and a file it cannot
# decompress fails it. It prints file names, counts and the names of the variables, never a value.
#
# Exit status: 0 when no file holds a value; 1 when one does; 2 when a file cannot be read or
# decompressed, or the step's input is wrong.
set -euo pipefail
shopt -u patsub_replacement 2>/dev/null || true
export LC_ALL=C

# The values the scan searches for: the cache's identity, as a job holds it. The region is left
# out: it is AWS's public name of a region.
IDENTITY=(AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN LEGION_CACHE_BUCKET
  LEGION_CACHE_READER_ROLE LEGION_CACHE_WRITER_ROLE)

# forms <value>: each byte string that holds the value, one a line. The rule, in one place: the
# value as it is (a log, a blob, a compact log's protobuf), and the value as Bazel's build events
# write it in bep.json, JSON with HTML-safe escapes, where `=` is \u003d, so a session token that
# ends in base64 padding is other bytes there.
forms() {
  local json=$1
  json=${json//\\/\\\\}
  json=${json//\"/\\\"}
  json=${json//=/\\u003d}
  json=${json//</\\u003c}
  json=${json//>/\\u003e}
  json=${json//&/\\u0026}
  json=${json//\'/\\u0027}
  printf '%s\n' "$1"
  [ "$json" = "$1" ] || printf '%s\n' "$json"
}

# patterns <name>...: the forms of each named value, the list grep reads from a pipe, so no value
# is on a command line or in a file.
patterns() {
  local name
  for name in "$@"; do forms "${!name}"; done
}

# The decompressed contents of a zip, member after member, for the scan to read as one stream.
ZIP_STREAM='
import shutil, sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as archive:
    for member in archive.infolist():
        with archive.open(member) as data:
            shutil.copyfileobj(data, sys.stdout.buffer)
'

refuse() {
  echo "::error::identity-out: $1" >&2
  exit 2
}

[ -n "${GITHUB_OUTPUT:-}" ] || refuse "GITHUB_OUTPUT is empty"
[ -n "${UPLOADS:-}" ] || refuse "UPLOADS is empty: name each path an upload of this job takes"

held=()
absent=()
for name in "${IDENTITY[@]}"; do
  if [ -z "${!name:-}" ]; then
    absent+=("$name")
    continue
  fi
  case ${!name} in
    *$'\n'*) refuse "the value of $name holds a line break" ;;
  esac
  held+=("$name")
done
echo "identity-out: values held: ${held[*]:-none}; not held: ${absent[*]:-none}"

# The upload paths, by key in the order UPLOADS first names each key.
keys=()
declare -A listed=()
roots=()
while IFS= read -r line; do
  line=${line#"${line%%[![:space:]]*}"}
  line=${line%"${line##*[![:space:]]}"}
  [ -n "$line" ] || continue
  key=${line%%[[:space:]]*}
  path=${line#"$key"}
  path=${path#"${path%%[![:space:]]*}"}
  [[ $key =~ ^[a-z][a-z0-9_-]*$ ]] && [ -n "$path" ] ||
    refuse "UPLOADS line '$line' is not '<key> <path>'"
  case $path in
    '!'* | *'*'* | *'?'* | *'['*) refuse "UPLOADS path '$path' is a glob or an exclusion, which this check does not expand" ;;
  esac
  if [ -z "${listed[$key]+set}" ]; then
    keys+=("$key")
    listed[$key]=$path
  else
    listed[$key]+=$'\n'$path
  fi
  case $path in
    /*) roots+=("$path") ;;
    *) roots+=("./$path") ;;
  esac
done <<<"$UPLOADS"
[ "${#keys[@]}" -gt 0 ] || refuse "UPLOADS names no path"

# outputs: each key's paths, the step's outputs that the uploads read.
outputs() {
  local key
  for key in "${keys[@]}"; do
    printf '%s<<identity-out-paths\n%s\nidentity-out-paths\n' "$key" "${listed[$key]}"
  done >> "$GITHUB_OUTPUT"
}

if [ "${#held[@]}" -eq 0 ]; then
  echo "identity-out: no value of the cache's identity is held, so no file can hold one"
  outputs
  exit 0
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

existing=()
for root in "${roots[@]}"; do
  if [ -e "$root" ]; then
    existing+=("$root")
  else
    echo "identity-out: $root does not exist, so its upload takes nothing from it"
  fi
done
files=()
if [ "${#existing[@]}" -gt 0 ]; then
  find -L "${existing[@]}" -type f -print0 > "$work/files" ||
    refuse "cannot list every file under the upload paths"
  mapfile -d '' files < "$work/files"
fi

hits=0
errors=0

# report <file> <how> <name>...: name each held value the file holds, or its contents
# decompressed as how says, with its count of lines.
report() {
  local file=$1 how=$2 name count
  shift 2
  for name in "$@"; do
    count=$(count_in "$file" "$how" "$name") || continue
    [ "$count" = 0 ] || echo "::error::identity-out: $file${how:+ (decompressed as $how)}: $count lines hold the value of $name"
  done
}

# count_in <file> <how> <name>...: the lines of the file, or of its contents decompressed as how
# says (zst, gz, zip), that hold a form of a named value. It fails where it cannot decompress.
count_in() {
  local file=$1 how=$2 out count read_status grep_status
  shift 2
  if [ -z "$how" ]; then
    count=$(grep -F -a -c -f <(patterns "$@") -- "$file") || [ "$?" -eq 1 ] || return 1
    printf '%s\n' "$count"
    return 0
  fi
  out=$(
    case $how in
      zst) zstd -q -dc -- "$file" ;;
      gz) gzip -dc -- "$file" ;;
      zip) python3 -c "$ZIP_STREAM" "$file" ;;
    esac 2>/dev/null | grep -F -a -c -f <(patterns "$@")
    printf ' %s %s' "${PIPESTATUS[0]}" "${PIPESTATUS[1]}"
  )
  read -r count read_status grep_status <<<"${out//$'\n'/ }"
  [ "$read_status" = 0 ] && [ "$grep_status" -le 1 ] || return 1
  printf '%s\n' "$count"
}

# Every file's own bytes, a batch of files to each grep.
scan_batch() {
  local status=0 file count
  grep -F -a -c -H -Z -f <(patterns "${held[@]}") -- "$@" > "$work/counts" || status=$?
  if [ "$status" -gt 1 ]; then
    echo "::error::identity-out: cannot read every file of a batch of $# under the upload paths" >&2
    errors=$((errors + 1))
  fi
  while IFS= read -r -d '' file && IFS= read -r count; do
    [ "$count" = 0 ] && continue
    hits=$((hits + 1))
    report "$file" "" "${held[@]}"
  done < "$work/counts"
}

for ((i = 0; i < ${#files[@]}; i += 256)); do
  scan_batch "${files[@]:i:256}"
done

# The contents of each compressed file, decompressed.
decompressed=0
for file in "${files[@]}"; do
  case $file in
    *.zst) how=zst ;;
    *.gz | *.tgz) how=gz ;;
    *.zip) how=zip ;;
    *) continue ;;
  esac
  decompressed=$((decompressed + 1))
  if ! count=$(count_in "$file" "$how" "${held[@]}"); then
    echo "::error::identity-out: $file: cannot decompress it as $how, so its contents are unread" >&2
    errors=$((errors + 1))
    continue
  fi
  [ "$count" = 0 ] && continue
  hits=$((hits + 1))
  report "$file" "$how" "${held[@]}"
done

echo "identity-out: read ${#files[@]} files under ${#roots[@]} upload paths, $decompressed of them decompressed as well"
if [ "$hits" -gt 0 ]; then
  echo "::error::identity-out: $hits of those files, or their decompressed contents, hold a value of the cache's identity, so this job uploads nothing" >&2
  exit 1
fi
if [ "$errors" -gt 0 ]; then
  echo "::error::identity-out: $errors files or batches could not be read, so this job uploads nothing" >&2
  exit 2
fi
outputs
echo "identity-out: no file holds a value of the cache's identity"
