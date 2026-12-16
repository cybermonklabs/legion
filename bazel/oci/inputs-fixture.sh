#!/usr/bin/env bash
# bazel/oci/inputs-fixture.sh [<case>...]
#
# The fixture harness of bazel/oci/inputs.bzl's repository rules. It runs Bazel itself, in a scratch
# copy of the fixture module bazel/oci/testdata/inputs, so it runs where Bazel and the network are:
# `bash bazel/oci/inputs-fixture.sh` in the build-cluster Job, not as a Bazel test.
#
# Setup: it copies the fixture to `mktemp -d`, with bazel/oci/inputs.bzl at bazel/oci/inputs.bzl
# (and an empty bazel/oci/BUILD.bazel), scripts/check-pins-locks.sh at check-pins-locks.sh and the
# repository's .bazelversion beside it, and makes the copy a git repository, which
# plant-checksum.sh copies by git's file list. It serves upstream/ with python3's http.server on a
# free port of 127.0.0.1, writes that port for each @PORT@ of the copy, and starts bazel-remote
# (fetched with .github/scripts/ci-tools.sh) with the remote asset API, which Bazel's
# --experimental_remote_downloader calls. Each case starts from a fresh copy of the fixture, and
# each Bazel command runs with an output base and a repository cache of its own unless the case
# says it shares one, and reads no home or system bazelrc, which could add a downloader or a cache.
#
# The cases, Task 2 Step 1 of the worker image plan, each also printing Bazel's real text:
#   test_good_fetch                      each rule fetches, context/ holds the expected files, and
#                                        a fetch again replaces the read-only context/
#   test_wrong_sha256_<rule>             one checksum's last hex digit changed, for each of the six
#                                        rules: the fetch exits non-zero, naming the wanted digest
#   test_version_bump_without_lock_change_fails
#                                        the Dockerfile's A_VERSION moves and the lock does not:
#                                        the pins gate fails naming the lock, while the fetch
#                                        through the downloader still passes with the old bytes
#   control_canonical_id_rule_is_blind   the same bump read by version 2's rule shape (blind.bzl):
#                                        through the downloader it passes with the old bytes, and
#                                        only an upstream fetch fails
#   test_hand_edited_lock_url_fails_upstream
#                                        a row's URL moved by hand, its sha256 kept: the downloader
#                                        passes it, the upstream fetch refuses it
#   test_vanished_url_fails_upstream_fetch
#                                        a row's URL that serves nothing: the upstream fetch fails
#                                        naming it, and a cache that holds the blob hides it
#   test_oci_layout_cached_needs_no_token
#                                        a base in the repository cache fetches with no download
#   test_duplicate_row_fails             a file named twice in a pins lock
#   test_committed_body_edited_by_hand_fails
#                                        a record's committed body edited, its row kept: over a
#                                        repository cache that holds the row's bytes, the rule's
#                                        own refusal names the record, the path and the file; over
#                                        an empty one, Bazel's checksum line names the row's digest
#   test_recorded_proxy_cached_needs_no_download
#                                        a record with a committed body fetches from the repository
#                                        cache with --repository_disable_download (control: not from
#                                        an empty one), and through the remote downloader
#   test_plant_checksum_<fetch|base>     plant-checksum.sh refuses its plant in the fixture, and
#                                        reports NOT refused with --no-plant
#
# Besides its own server the fixture reads ghcr.io (oci_layout_pull reads nothing else) and
# raw.githubusercontent.com (notices_lock_files reads nothing else); Bazel reads the module
# registry, and bazel-remote fetches what the downloader is asked for that it does not hold.
#
# Arguments name the cases to run (default: every case). It prints `case: <name>` and a PASS or
# FAIL line per check, and ends with the summary. It exits non-zero when a check failed, and when it
# ran no case, which is no pass. It needs python3 (with PyYAML, for ci-tools.sh), curl, git, tar,
# sha256sum and network access. BAZEL names the Bazel command (default: bazel).
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repository/.github/scripts/test-lib.sh"
# shellcheck source=.github/scripts/ci-tools.sh
source "$repository/.github/scripts/ci-tools.sh"

bazel=${BAZEL:-bazel}
# Every Bazel command here, shutdown included, takes the same startup options: a client whose
# options differ from its server's restarts that server first.
startup=(--nohome_rc --nosystem_rc --max_idle_secs=300)

all_cases=(
  test_good_fetch
  test_wrong_sha256_dockerfile_fetch
  test_wrong_sha256_oci_layout_pull
  test_wrong_sha256_apt_lock_debs
  test_wrong_sha256_recorded_proxy
  test_wrong_sha256_notices_lock_files
  test_wrong_sha256_url_lock_files
  test_version_bump_without_lock_change_fails
  control_canonical_id_rule_is_blind
  test_hand_edited_lock_url_fails_upstream
  test_vanished_url_fails_upstream_fetch
  test_oci_layout_cached_needs_no_token
  test_duplicate_row_fails
  test_committed_body_edited_by_hand_fails
  test_recorded_proxy_cached_needs_no_download
  test_plant_checksum_fetch
  test_plant_checksum_base
)
selected=("$@")
[ "${#selected[@]}" -gt 0 ] || selected=("${all_cases[@]}")
for name in "${selected[@]}"; do
  case " ${all_cases[*]} " in
    *" $name "*) ;;
    *)
      echo "inputs-fixture: there is no case $name; the cases are ${all_cases[*]}" >&2
      exit 2
      ;;
  esac
done

for tool in python3 curl git tar sha256sum; do
  command -v "$tool" >/dev/null || {
    echo "inputs-fixture: $tool is not on PATH" >&2
    exit 1
  }
done
command -v "$bazel" >/dev/null || {
  echo "inputs-fixture: BAZEL=$bazel is no command" >&2
  exit 1
}

work=$(mktemp -d)
pristine=$work/pristine
fixture=$work/fixture
http_pid=
remote_pid=
# The output bases whose Bazel server may be running.
servers=()

# stop_bazel: stops the Bazel server of each output base used since the last call, by its own
# command and failing that by the exact PID it recorded.
stop_bazel() {
  local output_base pid_file pid
  for output_base in ${servers[@]+"${servers[@]}"}; do
    pid_file=$output_base/server/server.pid.txt
    [ -f "$pid_file" ] || continue
    pid=$(<"$pid_file")
    (cd "$fixture" && "$bazel" "${startup[@]}" --output_base="$output_base" shutdown) >/dev/null 2>&1 ||
      kill "$pid" 2>/dev/null || true
  done
  servers=()
}

# The servers stop by their exact PIDs, and the scratch goes, however the run ends. A fetched
# repository's context/ is read-only, so write permission comes back before the removal.
# shellcheck disable=SC2329 # run by the EXIT trap below
cleanup() {
  local pid
  stop_bazel
  for pid in "$http_pid" "$remote_pid"; do
    [ -n "$pid" ] || continue
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  chmod -R u+w "$work" 2>/dev/null || true
  rm -rf -- "$work" || echo "inputs-fixture: could not remove $work" >&2
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# setup_failed <reason> [<log>]: the run cannot start, so it is no pass: exit 1 with the reason and
# the log's last lines.
setup_failed() {
  echo "inputs-fixture: $1" >&2
  [ -z "${2-}" ] || tail -n 20 "$2" | sed 's/^/  /' >&2
  exit 1
}

# ready <pid> <url> <what>: waits up to 30 s for url to answer while pid runs.
ready() {
  local pid=$1 url=$2 what=$3
  for _ in $(seq 1 300); do
    kill -0 "$pid" 2>/dev/null || {
      echo "inputs-fixture: $what exited before it answered $url" >&2
      return 1
    }
    curl -fsS -o /dev/null "$url" 2>/dev/null && return 0
    sleep 0.1
  done
  echo "inputs-fixture: $what did not answer $url in 30 s" >&2
  return 1
}

echo "setup: the fixture, inputs.bzl and check-pins-locks.sh in $pristine"
mkdir -p "$pristine/bazel/oci"
cp -R "$script_dir/testdata/inputs/." "$pristine/"
cp "$script_dir/inputs.bzl" "$pristine/bazel/oci/inputs.bzl"
: >"$pristine/bazel/oci/BUILD.bazel"
cp "$repository/scripts/check-pins-locks.sh" "$pristine/check-pins-locks.sh"
chmod +x "$pristine/check-pins-locks.sh"
cp "$repository/.bazelversion" "$pristine/.bazelversion"

# Three ports held at once, so they differ: the upstream server's, and bazel-remote's gRPC and HTTP.
read -r port grpc_port remote_http_port < <(python3 -c '
import socket
held = [socket.socket() for _ in range(3)]
for s in held:
    s.bind(("127.0.0.1", 0))
print(*(s.getsockname()[1] for s in held))
')
mapfile -t placeholders < <(grep -rlF '@PORT@' "$pristine" || true)
[ "${#placeholders[@]}" -gt 0 ] || setup_failed "no file of the fixture holds @PORT@"
sed -i "s/@PORT@/$port/g" "${placeholders[@]}"
[ -z "$(grep -rlF '@PORT@' "$pristine" || true)" ] || setup_failed "a file of $pristine still holds @PORT@"
git init -q "$pristine"

echo "setup: the upstream server on 127.0.0.1:$port, serving the fixture's upstream/"
python3 -m http.server --bind 127.0.0.1 --directory "$pristine/upstream" "$port" >"$work/http.log" 2>&1 &
http_pid=$!
ready "$http_pid" "http://127.0.0.1:$port/a-1.tar" "the upstream server" || setup_failed "no upstream server" "$work/http.log"

case $(uname -m) in
  x86_64) remote_row='bazel-remote' ;;
  aarch64 | arm64) remote_row='bazel-remote-aarch64' ;;
  *) setup_failed ".github/ci-tools.yaml holds no bazel-remote row for a $(uname -m) machine" ;;
esac
mkdir -p "$work/bin"
# Only the checkout's manifest pins this binary; CI_TOOLS_MANIFEST is ci-tools.sh's seam for tests.
CI_TOOLS_MANIFEST="$repository/.github/ci-tools.yaml" ci_tools_fetch "$remote_row" "$work/bin/bazel-remote" ||
  setup_failed "ci_tools_fetch $remote_row failed"
chmod +x "$work/bin/bazel-remote"
echo "setup: bazel-remote with the remote asset API on grpc://127.0.0.1:$grpc_port (HTTP 127.0.0.1:$remote_http_port)"
"$work/bin/bazel-remote" --dir "$work/bazel-remote" --max_size 1 --grpc_address "127.0.0.1:$grpc_port" \
  --http_address "127.0.0.1:$remote_http_port" --experimental_remote_asset_api >"$work/bazel-remote.log" 2>&1 &
remote_pid=$!
ready "$remote_pid" "http://127.0.0.1:$remote_http_port/status" bazel-remote ||
  setup_failed "no bazel-remote" "$work/bazel-remote.log"
echo "setup: $(cd "$pristine" && "$bazel" --version)"

# Bazel 8.9.0 refuses --experimental_remote_downloader without a gRPC remote cache ("The remote
# downloader can only be used in combination with gRPC caching"), so both name bazel-remote, as a
# CI job's ~/.bazelrc names it for both.
downloader=("--remote_cache=grpc://127.0.0.1:$grpc_port" "--experimental_remote_downloader=grpc://127.0.0.1:$grpc_port")
X=$(sha256sum <"$pristine/upstream/a-1.tar" | cut -d' ' -f1)
Y=$(sha256sum <"$pristine/upstream/a-2.tar" | cut -d' ' -f1)
from_digest=$(awk 'toupper($1) == "FROM" { sub(/.*@/, "", $2); print $2 }' "$pristine/Dockerfile")
echo "setup: a-1.tar is X = $X, a-2.tar is Y = $Y, and the FROM digest is $from_digest"

# reset_fixture: the case's own fresh copy of the fixture.
reset_fixture() {
  stop_bazel
  chmod -R u+w "$fixture" 2>/dev/null || true
  rm -rf -- "$fixture"
  cp -a "$pristine" "$fixture"
}

# fresh: a new output base (base) and repository cache (cache) under the work directory.
fresh() {
  base=$(mktemp -d "$work/output-base.XXXXXX")
  cache=$(mktemp -d "$work/repository-cache.XXXXXX")
}

# bazel_in <output base> <command> <argument>...: runs Bazel in the fixture copy with that output
# base, no home or system bazelrc, no colour and no progress bar. Sets status, err (stderr) and out
# (stdout, then stderr), and prints the command with its exit status.
bazel_in() {
  local output_base=$1 command=$2 shown
  shift 2
  servers+=("$output_base")
  status=0
  (cd "$fixture" && "$bazel" "${startup[@]}" --output_base="$output_base" "$command" --color=no --curses=no "$@") \
    >"$work/stdout" 2>"$work/stderr" || status=$?
  err=$(<"$work/stderr")
  out=$(<"$work/stdout")$'\n'$err
  shown="$command $*"
  echo "    bazel ${shown//"$work"/<work>}: exit $status"
}

# fetch <repository cache> <argument>...: bazel fetch with a new output base (base) and that cache.
fetch() {
  local repository_cache=$1
  shift
  base=$(mktemp -d "$work/output-base.XXXXXX")
  bazel_in "$base" fetch --repository_cache="$repository_cache" --lockfile_mode=off "$@"
}

# exits <0|3|nonzero> <description>: checks the last command's exit status, and prints the end of
# its stderr where the check fails.
exits() {
  local ok
  if [ "$1" = nonzero ]; then
    ok=$([ "$status" -ne 0 ] && echo true || echo false)
  else
    ok=$(is "$status" "$1")
  fi
  check "$2" "$ok"
  [ "$ok" = true ] || tail -n 15 <<<"$err" | sed 's/^/      | /'
}

# saying <out|err> <regex> <description>: checks the last command's output (or its stderr alone)
# holds a line that matches, and prints its end where it does not.
saying() {
  local text ok
  if [ "$1" = err ]; then text=$err; else text=$out; fi
  ok=$(contains "$text" "$2")
  check "$3" "$ok"
  [ "$ok" = true ] || tail -n 15 <<<"$text" | sed 's/^/      | /'
}

# record <text>: prints the first line of the last command's output that holds the fixed text: the
# real text the plan pins.
record() {
  local line
  line=$(grep -m1 -F -- "$1" <<<"$out" || true)
  echo "    recorded: ${line:-(no line holds $1)}"
}

# sha_of <file>: its sha256, or `missing`.
sha_of() {
  if [ -f "$1" ]; then sha256sum <"$1" | cut -d' ' -f1; else echo missing; fi
}

# text_of <file>: its text without the last newline, or `missing`.
text_of() {
  if [ -f "$1" ]; then printf '%s' "$(<"$1")"; else echo missing; fi
}

# remote_holds <sha256>: true where bazel-remote's CAS holds that blob.
remote_holds() {
  curl -fsS -o /dev/null "http://127.0.0.1:$remote_http_port/cas/$1" 2>/dev/null && echo true || echo false
}

# find_repo <apparent name>: sets repo to the one directory of that repository under the last
# output base's external/, whatever its canonical name, and checks there is exactly one; repo is
# empty where there is not.
find_repo() {
  local dir found=()
  for dir in "$base"/external/*[+~]"$1"; do
    [ -d "$dir" ] && found+=("$dir")
  done
  repo=
  [ "${#found[@]}" -ne 1 ] || repo=${found[0]}
  check "the output base holds one directory of @$1 (it holds ${#found[@]})" "$(is "${#found[@]}" 1)"
  [ -n "$repo" ]
}

# read_only: checks no entry of the repository's context/ has a write bit.
read_only() {
  check "@$1: no entry of context/ has a write bit" \
    "$([ -d "$repo/context" ] && [ -z "$(find "$repo/context" -perm /222 -print -quit)" ] && echo true || echo false)"
}

# holds <apparent name> <path>=<sha256, or - for any>...: the repository's context/ holds exactly
# those files, each with that sha256, and no entry of it can be written. Leaves repo set as
# find_repo does.
holds() {
  local name=$1 entry path want listed
  shift
  find_repo "$name" || return 0
  for entry; do
    path=${entry%%=*}
    want=${entry#*=}
    if [ "$want" = - ]; then
      check "@$name: context/$path is a file" "$([ -f "$repo/context/$path" ] && echo true || echo false)"
    else
      check "@$name: context/$path hashes to $want" "$(is "$(sha_of "$repo/context/$path")" "$want")"
    fi
  done
  listed=$(cd "$repo/context" && find . -type f | sed 's#^\./##' | LC_ALL=C sort)
  check "@$name: context/ holds those $# files and no other" \
    "$(is "$listed" "$(printf '%s\n' "${@%%=*}" | LC_ALL=C sort)")"
  read_only "$name"
}

# edit <file> <sed expression>: edits the fixture copy's file, and fails a check where that changed
# nothing, so no case goes on as if an edit had happened.
edit() {
  local file=$fixture/$1 before
  before=$(<"$file")
  sed -i "$2" "$file"
  check "the edit $2 changed $1" "$([ "$(<"$file")" != "$before" ] && echo true || echo false)"
}

test_good_fetch() {
  local notices_sha committed_sha ok
  fresh
  bazel_in "$base" fetch --repository_cache="$cache" --lockfile_mode=off --repo=@fixture_fetch_a \
    --repo=@fixture_base --repo=@fixture_debs --repo=@fixture_proxy --repo=@fixture_notices --repo=@fixture_wheels
  exits 0 'bazel fetch of the six repositories exits 0'
  notices_sha=$(awk -F '\t' 'NR == 2 { print $5 }' "$fixture/notices/notices.lock")
  committed_sha=$(sha_of "$fixture/proxy/committed-body.txt")
  holds fixture_fetch_a "a.tar=$X"
  holds fixture_debs "fixture-a_1_amd64.deb=$X" "fixture.amd64.lock=$(sha_of "$fixture/apt/fixture.amd64.lock")"
  holds fixture_notices "astral-sh/uv/LICENSE-MIT=$notices_sha" "notices.lock=$(sha_of "$fixture/notices/notices.lock")"
  holds fixture_wheels "a-2-py3-none-any.whl=$Y"
  holds fixture_proxy "bodies/$Y=$Y" "bodies/$committed_sha=$committed_sha" "record.json=-"
  if [ -n "$repo" ]; then
    ok=true
    python3 - "$fixture/proxy/fixture.lock.json" "$repo/context/record.json" <<'PY' || ok=false
import json
import sys

with open(sys.argv[1]) as handle:
    lock = json.load(handle)
with open(sys.argv[2]) as handle:
    written = json.load(handle)
want = {
    "responses": [{key: value for key, value in row.items() if key != "file"} for row in lock["responses"]],
    "upstream": lock["upstream"],
}
if written != want:
    sys.exit(f"record.json is {written}, not {want}")
PY
    check "@fixture_proxy: context/record.json is the record's rows without file" "$ok"
  fi
  if find_repo fixture_base; then
    check "@fixture_base: digest is the FROM digest" "$(is "$(text_of "$repo/digest")" "$from_digest")"
    check "@fixture_base: reference is the FROM reference" \
      "$(is "$(text_of "$repo/reference")" "ghcr.io/cybermonklabs/legion/ci@$from_digest")"
    check "@fixture_base: context/oci-layout names layout version 1.0.0" \
      "$(is "$(text_of "$repo/context/oci-layout")" '{"imageLayoutVersion":"1.0.0"}')"
    ok=true
    python3 - "$repo/context" "$from_digest" <<'PY' || ok=false
import hashlib
import json
import os
import sys

context, digest = sys.argv[1], sys.argv[2]
blobs = os.path.join(context, "blobs", "sha256")


def blob(name):
    path = os.path.join(blobs, name.split(":", 1)[1])
    with open(path, "rb") as handle:
        data = handle.read()
    if hashlib.sha256(data).hexdigest() != os.path.basename(path):
        sys.exit(f"{path} does not hash to its name")
    return data


for name in os.listdir(blobs):
    blob("sha256:" + name)
with open(os.path.join(context, "index.json")) as handle:
    index = json.load(handle)
top = blob(digest)
entry = {"mediaType": json.loads(top).get("mediaType"), "digest": digest, "size": len(top)}
if index.get("manifests") != [entry]:
    sys.exit(f"index.json is {index}, not one entry {entry}")
manifest = json.loads(top)
if "manifests" in manifest:
    chosen = [
        m
        for m in manifest["manifests"]
        if m.get("platform", {}).get("os") == "linux" and m.get("platform", {}).get("architecture") == "amd64"
    ]
    if len(chosen) != 1:
        sys.exit(f"the index holds {len(chosen)} linux/amd64 manifests")
    manifest = json.loads(blob(chosen[0]["digest"]))
for descriptor in [manifest["config"]] + manifest.get("layers", []):
    blob(descriptor["digest"])
PY
    check "@fixture_base: index.json names the FROM digest, and the layout holds the linux/amd64 manifest, its config and its layers, each hashing to its name" "$ok"
    read_only fixture_base
  fi
  bazel_in "$base" build --repository_cache="$cache" --lockfile_mode=off @fixture_fetch_a//:context \
    @fixture_base//:context @fixture_base//:digest @fixture_base//:reference @fixture_debs//:context \
    @fixture_proxy//:context @fixture_proxy//:context/record.json @fixture_notices//:context @fixture_wheels//:context
  exits 0 'bazel build of each //:context, and of the files the repositories export, exits 0'
  # Each rule leaves context/ read-only, so a fetch again in the same output base (after a lock edit,
  # say) must still be able to replace it.
  bazel_in "$base" fetch --repository_cache="$cache" --lockfile_mode=off --force --repo=@fixture_fetch_a \
    --repo=@fixture_base --repo=@fixture_debs --repo=@fixture_proxy --repo=@fixture_notices --repo=@fixture_wheels
  exits 0 'bazel fetch --force of the six again, over their read-only context/ in the same output base, exits 0'
}

# wrong_case <rule> <good file> <wrong file>: @fixture_wrong_<rule> reads the wrong file, the good
# one with one digest changed. Its fetch exits non-zero, and stderr names that digest in Bazel's
# checksum line, or for oci_layout_pull in the rule's own refusal, since ghcr.io serves no blob of a
# planted digest.
wrong_case() {
  local rule=$1 good=$2 wrong=$3 planted
  planted=$(LC_ALL=C comm -13 <(grep -oE '[0-9a-f]{64}' "$fixture/$good" | LC_ALL=C sort -u) \
    <(grep -oE '[0-9a-f]{64}' "$fixture/$wrong" | LC_ALL=C sort -u))
  check "$wrong holds one digest $good does not ($planted)" \
    "$([[ $planted =~ ^[0-9a-f]{64}$ ]] && echo true || echo false)"
  fresh
  fetch "$cache" "--repo=@fixture_wrong_$rule"
  exits nonzero 'bazel fetch exits non-zero'
  if [ "$rule" = oci_layout_pull ]; then
    saying err "oci_layout_pull: [^ ]*fixture_wrong_oci_layout_pull: the blob sha256:$planted of ghcr.io/cybermonklabs/legion/ci@sha256:$planted was not served with that digest from https://ghcr.io/v2/cybermonklabs/legion/ci/manifests/sha256:$planted" \
      "stderr holds oci_layout_pull's refusal of the blob sha256:$planted"
    record 'oci_layout_pull: '
  else
    saying err "Checksum was [^ ]* but wanted $planted" "stderr holds Bazel's line: Checksum was <x> but wanted $planted"
    record 'Checksum was'
  fi
}

test_wrong_sha256_dockerfile_fetch() { wrong_case dockerfile_fetch pins/fetch-a.lock pins/wrong-fetch-a.lock; }
test_wrong_sha256_oci_layout_pull() { wrong_case oci_layout_pull Dockerfile wrong.Dockerfile; }
test_wrong_sha256_apt_lock_debs() { wrong_case apt_lock_debs apt/fixture.amd64.lock apt/wrong.amd64.lock; }
test_wrong_sha256_recorded_proxy() { wrong_case recorded_proxy proxy/fixture.lock.json proxy/wrong.lock.json; }
test_wrong_sha256_notices_lock_files() { wrong_case notices_lock_files notices/notices.lock notices/wrong.lock; }
test_wrong_sha256_url_lock_files() { wrong_case url_lock_files wheels/wheels.lock wheels/wrong.lock; }

test_version_bump_without_lock_change_fails() {
  fresh
  bazel_in "$base" test --repository_cache="$cache" --lockfile_mode=off "${downloader[@]}" --test_output=errors //:pins_locks_test
  exits 0 'before the bump, //:pins_locks_test passes (exit 0)'
  fresh
  fetch "$cache" "${downloader[@]}" --repo=@fixture_fetch_a
  exits 0 'the fetch of @fixture_fetch_a through the downloader exits 0'
  check "bazel-remote then holds a-1.tar (X) by its digest" "$(remote_holds "$X")"
  edit Dockerfile 's/^ARG A_VERSION=1$/ARG A_VERSION=2/'
  fresh
  bazel_in "$base" test --repository_cache="$cache" --lockfile_mode=off "${downloader[@]}" --test_output=errors //:pins_locks_test
  exits 3 'after the bump, //:pins_locks_test fails (exit 3: it built, and the test failed)'
  saying out "pins/fetch-a.lock:3: a.tar: Dockerfile expands http://127.0.0.1:$port/a-2.tar, and the lock holds http://127.0.0.1:$port/a-1.tar" \
    'its log names pins/fetch-a.lock, the URL the Dockerfile now expands and the one the lock holds'
  record 'pins/fetch-a.lock:'
  fresh
  bazel_in "$base" build --repository_cache="$cache" --lockfile_mode=off "${downloader[@]}" @fixture_fetch_a//:context
  exits 0 'bazel build @fixture_fetch_a//:context through the downloader still exits 0: the rule reads no Dockerfile'
  find_repo fixture_fetch_a || return 0
  check 'and context/a.tar is still a-1.tar (X)' "$(is "$(sha_of "$repo/context/a.tar")" "$X")"
}

control_canonical_id_rule_is_blind() {
  fresh
  fetch "$cache" "${downloader[@]}" --repo=@fixture_blind
  exits 0 'before the bump, the fetch of @fixture_blind through the downloader exits 0'
  check "bazel-remote then holds a-1.tar (X) by its digest" "$(remote_holds "$X")"
  edit Dockerfile 's/^ARG A_VERSION=1$/ARG A_VERSION=2/'
  fresh
  fetch "$cache" "${downloader[@]}" --repo=@fixture_blind
  exits 0 'after the bump, the fetch of @fixture_blind through the downloader exits 0'
  if find_repo fixture_blind; then
    check 'and its context/a.tar is a-1.tar (X), though it asked for a-2.tar: the downloader read no canonical_id' \
      "$(is "$(sha_of "$repo/context/a.tar")" "$X")"
  fi
  fresh
  fetch "$cache" --repo=@fixture_blind
  exits nonzero 'with no downloader and a fresh repository cache, the fetch exits non-zero'
  saying err "Checksum was $Y but wanted $X" "with Bazel's line: Checksum was $Y but wanted $X"
  record 'Checksum was'
}

test_hand_edited_lock_url_fails_upstream() {
  fresh
  fetch "$cache" "${downloader[@]}" --repo=@fixture_fetch_a
  exits 0 'the fetch of @fixture_fetch_a through the downloader exits 0'
  check "bazel-remote then holds a-1.tar (X) by its digest" "$(remote_holds "$X")"
  edit pins/fetch-a.lock '3s#/a-1\.tar$#/a-2.tar#'
  fresh
  fetch "$cache" "${downloader[@]}" --repo=@fixture_fetch_a
  exits 0 'with the row moved to a-2.tar, the fetch through the downloader exits 0: it cannot see the edit'
  if find_repo fixture_fetch_a; then
    check 'and context/a.tar is a-1.tar (X)' "$(is "$(sha_of "$repo/context/a.tar")" "$X")"
  fi
  fresh
  fetch "$cache" --force --repo=@fixture_fetch_a
  exits nonzero 'with no downloader and a fresh repository cache, bazel fetch --force exits non-zero'
  saying err "Checksum was $Y but wanted $X" "with Bazel's line: Checksum was $Y but wanted $X"
  record 'Checksum was'
}

test_vanished_url_fails_upstream_fetch() {
  local held
  fresh
  held=$cache
  fetch "$held" --repo=@fixture_fetch_a
  exits 0 'the upstream fetch of @fixture_fetch_a exits 0, and fills a repository cache'
  fresh
  fetch "$cache" "${downloader[@]}" --repo=@fixture_fetch_a
  exits 0 'the fetch through the downloader exits 0'
  check "bazel-remote then holds a-1.tar (X) by its digest" "$(remote_holds "$X")"
  edit pins/fetch-a.lock '3s#/a-1\.tar$#/vanished/a-1.tar#'
  fresh
  fetch "$cache" --force --repo=@fixture_fetch_a
  exits nonzero 'with no downloader and a fresh repository cache, bazel fetch --force exits non-zero'
  saying err "http://127.0.0.1:$port/vanished/a-1.tar" "stderr names the URL http://127.0.0.1:$port/vanished/a-1.tar"
  record "/vanished/a-1.tar"
  fetch "$held" --force --repo=@fixture_fetch_a
  exits 0 'over the repository cache that holds the blob, the same fetch exits 0'
  fresh
  fetch "$cache" --force "${downloader[@]}" --repo=@fixture_fetch_a
  exits 0 'through the bazel-remote that holds it, the same fetch exits 0'
}

test_oci_layout_cached_needs_no_token() {
  local held
  fresh
  held=$cache
  fetch "$held" --repo=@fixture_base
  exits 0 'the fetch of @fixture_base exits 0, and fills a repository cache'
  fetch "$held" --repository_disable_download --repo=@fixture_base
  exits 0 'a second fetch, in a fresh output base over that cache, with --repository_disable_download, exits 0'
  if find_repo fixture_base; then
    check 'and its digest is the FROM digest' "$(is "$(text_of "$repo/digest")" "$from_digest")"
  fi
  # The control: the flag does stop a download this rule makes, so the pass above was the cache's.
  # Each of the rule's downloads allows failure, so a stopped one ends in its own refusal of the
  # first blob, the index, and not in a failure of something else.
  fresh
  fetch "$cache" --repository_disable_download --repo=@fixture_base
  exits nonzero 'control: the same fetch over an empty repository cache exits non-zero'
  saying err "the blob $from_digest of ghcr.io/cybermonklabs/legion/ci@$from_digest was not served with that digest" \
    "with oci_layout_pull's refusal of the index blob $from_digest"
  record 'oci_layout_pull: '
}

test_duplicate_row_fails() {
  edit pins/fetch-a.lock '3p'
  fresh
  fetch "$cache" --repo=@fixture_fetch_a
  exits nonzero 'with a.tar named on lines 3 and 4, bazel fetch exits non-zero'
  saying err 'a.tar is named twice, on lines 3 and 4' 'stderr names the file and both lines'
  record 'named twice'
}

test_committed_body_edited_by_hand_fails() {
  local held committed_sha
  committed_sha=$(sha_of "$fixture/proxy/committed-body.txt")
  fresh
  held=$cache
  fetch "$held" --repo=@fixture_proxy
  exits 0 'the fetch of @fixture_proxy exits 0, and fills a repository cache'
  edit proxy/committed-body.txt 's/$/ edited by hand/'
  fetch "$held" --repo=@fixture_proxy
  exits nonzero 'with its committed body edited and its row kept, the fetch over that cache exits non-zero'
  saying err "recorded_proxy: [^ ]*proxy/fixture.lock.json gives /committed the sha256 $committed_sha, and its committed body committed-body.txt holds other bytes" \
    "stderr holds recorded_proxy's refusal, naming the record, the path and the file"
  record 'recorded_proxy: '
  fresh
  fetch "$cache" --repo=@fixture_proxy
  exits nonzero 'over an empty repository cache, the fetch exits non-zero too'
  saying err "Checksum was [^ ]* but wanted $committed_sha" "with Bazel's line: Checksum was <x> but wanted $committed_sha"
  record 'Checksum was'
}

test_recorded_proxy_cached_needs_no_download() {
  local held committed_sha
  committed_sha=$(sha_of "$fixture/proxy/committed-body.txt")
  fresh
  held=$cache
  fetch "$held" --repo=@fixture_proxy
  exits 0 'the fetch of @fixture_proxy exits 0, and fills a repository cache'
  fetch "$held" --repository_disable_download --repo=@fixture_proxy
  exits 0 'a second fetch, in a fresh output base over that cache, with --repository_disable_download, exits 0'
  holds fixture_proxy "bodies/$Y=$Y" "bodies/$committed_sha=$committed_sha" "record.json=-"
  # The control: the flag does stop a download this rule makes, so the pass above was the cache's.
  fresh
  fetch "$cache" --repository_disable_download --repo=@fixture_proxy
  exits nonzero 'control: the same fetch over an empty repository cache exits non-zero'
  saying err 'download is disabled' "with Bazel's refusal: download is disabled"
  record 'download is disabled'
  fresh
  fetch "$cache" "${downloader[@]}" --repo=@fixture_proxy
  exits 0 'through the remote downloader, over an empty repository cache, the fetch exits 0'
  holds fixture_proxy "bodies/$Y=$Y" "bodies/$committed_sha=$committed_sha" "record.json=-"
}

# plant_case <kind>: plant-checksum.sh against the fixture copy refuses its plant, and its control,
# the same run with --no-plant, reports NOT refused and exits 1.
plant_case() {
  local kind=$1 flag shown
  for flag in "" --no-plant; do
    status=0
    out=$(BAZEL="$bazel" bash "$script_dir/plant-checksum.sh" "$kind" --root "$fixture" ${flag:+"$flag"} 2>&1) || status=$?
    err=$out
    shown="plant-checksum.sh $kind --root <fixture>${flag:+ $flag}"
    echo "    $shown: exit $status"
    grep '^plant-checksum:' <<<"$out" | sed 's/^/      /' || true
    if [ -z "$flag" ]; then
      exits 0 "$shown exits 0"
      saying out "^plant-checksum: $kind: refused as expected$" "and prints plant-checksum: $kind: refused as expected"
      if [ "$kind" = base ]; then record 'oci_layout_pull: '; else record 'Checksum was'; fi
    else
      exits 1 "control: $shown exits 1"
      saying out "^plant-checksum: $kind: NOT refused" "and prints plant-checksum: $kind: NOT refused"
    fi
  done
}

test_plant_checksum_fetch() { plant_case fetch; }
test_plant_checksum_base() { plant_case base; }

ran=0
for name in "${selected[@]}"; do
  echo "case: $name"
  reset_fixture
  checks=$((PASS + FAIL))
  "$name"
  stop_bazel
  [ $((PASS + FAIL)) -gt "$checks" ] || check "$name made a check" false
  ran=$((ran + 1))
  chmod -R u+w "$work"/output-base.* "$work"/repository-cache.* 2>/dev/null || true
  rm -rf -- "$work"/output-base.* "$work"/repository-cache.*
done

echo "case: the run itself"
check "ran each of the ${#selected[@]} selected cases, and one or more" \
  "$([ "$ran" -gt 0 ] && [ "$ran" -eq "${#selected[@]}" ] && echo true || echo false)"
summary "bazel/oci/inputs.bzl: each rule fetches and refuses a wrong checksum; the pins gate and the upstream fetch catch what the downloader cannot"
