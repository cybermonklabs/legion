#!/usr/bin/env bash
# Prepare only filesystem bytes, inventories, directory presence and a successful own-URL
# answer. jv and Conftest read the manifest natively; this script creates no manifest view.
# Run as an independent process: a caller's conditional must not disable this errexit boundary.
# Paths and bodies are base64-encoded before jq reads them. Original NUL listings survive until
# their framing and UTF-8 identity have been checked; duplicate records fail before map reduction.
set -euo pipefail
cd "$(dirname "$0")/../.."
[[ $# == 1 && -d $1 ]] || { echo 'usage: ci-tools-inputs.sh <existing-work-directory>' >&2; exit 1; }
work=$1
fail() { printf 'preparation error: %s\n' "$*" >&2; exit 1; }
manifest=.github/ci-tools.yaml
worker=packages/daemon/docker/worker.Dockerfile

conftest parse --parser yaml "$manifest" > "$work/manifest.json" || fail "$manifest: conftest parse failed"
jq -e 'type == "object" and (.tools | type == "array") and ((.no_second_source // []) | type == "array")' \
  "$work/manifest.json" > /dev/null || fail "$manifest: expected one native object with tools and no_second_source arrays"
find .github -xtype f -print0 > "$work/scan.expected" || fail 'find failed listing .github'
find .github -xtype f -print0 > "$work/scan.read" || fail 'find failed listing .github for reading'

# Declaring pointers stay beside required paths until reads have succeeded. Strip the same
# Unicode blanks that the schema and policy refuse in names; do not rewrite an original path.
jq --arg worker "$worker" '
  def stripped: gsub("^[\t-\r\u001c-\u0020\u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+|[\t-\r\u001c-\u0020\u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+$"; "");
  [{path:".bun-version",declaration:"Bun pin"},
   {path:$worker,declaration:"worker pins"},
   {path:"packages/envoy/infra/internal/pulumitest/pulumitest.go",declaration:"DockerPluginVersion pin"}]
  + [if any(.tools[]; type == "object" and (.name | type == "string") and (.name | stripped) == "helm") then
      {path:"packages/envoy/loadtest/cluster/render-nats.sh",declaration:"helm row"} else empty end]
  + [(.no_second_source // []) | to_entries[] | select(.value | type == "object") |
      select(.value.pinned_in | type == "string") |
      {path:(.value.pinned_in | stripped),declaration:(".github/ci-tools.yaml /no_second_source/" + (.key|tostring) + "/pinned_in")}]
  | if any(.[]; .path == "" or (.path | contains("\u0000"))) then error("invalid required filename in pinned_in") else . end
' "$work/manifest.json" > "$work/required.json" || fail "$manifest: jq could not extract required pinned_in paths"
jq -j '.[] | .path, "\u0000", .declaration, "\u0000"' "$work/required.json" > "$work/required.records" || fail "$manifest: jq could not write required filename records"

: > "$work/encoded.records" || fail "$work/encoded.records: cannot create records"
declare -A loaded=()
encode_file() {
  local path=$1 declaration=$2
  printf '%s' "$path" | base64 -w0 >> "$work/encoded.records" || fail "$path ($declaration): base64 filename encoding failed"
  printf '\0' >> "$work/encoded.records" || fail "$path: cannot write filename record"
  base64 -w0 < "$path" >> "$work/encoded.records" || fail "$path ($declaration): reading or base64 encoding failed"
  printf '\0' >> "$work/encoded.records" || fail "$path: cannot finish encoded record"
}
# No sort -u: a repeated scan filename remains a duplicate record and is refused below.
while IFS= read -r -d '' path; do
  encode_file "$path" '.github scan'
  loaded["$path"]=1
done < "$work/scan.read"
while IFS= read -r -d '' path; do
  IFS= read -r -d '' declaration || fail "$path: incomplete required filename pair"
  if [[ ! ${loaded["$path"]+present} ]]; then
    encode_file "$path" "$declaration"
    loaded["$path"]=1
  fi
done < "$work/required.records"

# Harness-only fault injection at the actual raw-stream boundary, before validation/reduction.
# Normal check execution sets no hook; fixture wrappers use this to damage framing and writes.
if [[ -n ${CI_TOOLS_INPUTS_TEST_HOOK:-} ]]; then
  bash "$CI_TOOLS_INPUTS_TEST_HOOK" "$work" || fail 'test preparation hook failed'
fi
base64 -w0 < "$work/scan.expected" > "$work/scan.expected.base64" || fail '.github: base64 expected listing failed'
base64 -w0 < "$work/scan.read" > "$work/scan.read.base64" || fail '.github: base64 read listing failed'
own_status=0
env -u GITHUB_REPOSITORY bash .github/scripts/repo-paths.sh plugin_download_url \
  > "$work/own.stdout" 2> "$work/own.stderr" || own_status=$?
if [[ $own_status != 0 ]]; then
  cat "$work/own.stderr" >&2
  fail ".github/scripts/repo-paths.sh plugin_download_url exited $own_status"
fi
base64 -w0 < "$work/own.stdout" > "$work/own.base64" || fail '.github/scripts/repo-paths.sh: base64 output encoding failed'
if [[ -d .github/actions/install-model-tools ]]; then model=true; else model=false; fi

# jq sees ASCII encodings first. Round trips reject filename-byte loss before a filename is
# used as a key. Validate terminators, complete pairs, duplicates and all three scan sets before
# reducing file records to ci_file_bytes. Rego independently checks the facts it consumes.
jq -n --rawfile records "$work/encoded.records" --rawfile expected "$work/scan.expected.base64" \
  --rawfile read_listing "$work/scan.read.base64" --rawfile own "$work/own.base64" \
  --slurpfile required "$work/required.json" --argjson model "$model" '
  def decoded($value; $source):
    if ($value | test("^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$")) | not
    then error($source + ": malformed base64")
    elif ($value | @base64d | @base64) != $value then error($source + ": filename is not valid UTF-8")
    else $value | @base64d end;
  def fields($text; $source):
    if $text == "" then [] elif ($text | endswith("\u0000")) | not
    then error($source + ": not NUL-terminated") else ($text | split("\u0000")) | .[0:length-1] end;
  def unique_names($names; $source):
    if ($names | length) != ($names | unique | length) then error($source + ": duplicate filename record")
    elif any($names[]; . == "") then error($source + ": empty filename") else $names end;
  (decoded($expected; ".github expected listing") | fields(.; ".github expected listing") | unique_names(.; ".github expected listing")) as $expected_paths |
  (decoded($read_listing; ".github read listing") | fields(.; ".github read listing") | unique_names(.; ".github read listing")) as $scan_paths |
  fields($records; "encoded.records") as $parts |
  if ($parts | length) % 2 != 0 then error("encoded.records: incomplete filename/body pair") else . end |
  [range(0; $parts|length; 2) as $i | {path:decoded($parts[$i]; "encoded.records filename"),body:$parts[$i+1]}] as $pairs |
  unique_names([$pairs[].path]; "encoded.records") as $loaded_paths |
  if ($expected_paths | sort) != ($scan_paths | sort) then error(".github: expected/read listing mismatch")
  elif any($scan_paths[]; startswith(".github/") | not) then error(".github: wrong-directory scan filename")
  elif (($expected_paths - $loaded_paths) | length) > 0 then error(".github: listed filename was not loaded")
  elif (($loaded_paths - $expected_paths - [$required[0][].path]) | length) > 0 then error("encoded.records: unexpected filename")
  elif (([$required[0][].path] - $loaded_paths) | length) > 0 then error("required filename was not loaded")
  else {ci_tools_context:{ci_file_bytes:($pairs | map({key:.path,value:.body}) | from_entries),ci_scan_paths:$scan_paths,ci_scan_listing:$expected,ci_own_url:$own,ci_model_tools_present:$model}} end
' > "$work/facts.json" || fail "$work/facts.json: jq input framing, filename identity or facts write failed"
