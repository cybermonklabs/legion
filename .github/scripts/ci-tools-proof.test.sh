#!/usr/bin/env bash
# Exercises the rig's existing reports and the real registry matrix when a prepared
# Distribution v3.0.0 executable is supplied in CI_TOOLS_PROOF_REGISTRY_BINARY.
# Without that variable only the named before-merge registry case is skipped; a supplied
# missing, empty or wrong binary fails. CI's test job supplies none and proves no registry run.
# The roundtrip argument cases use a local copier stand-in, not a credentialed GHCR write.
# The install-mise boundary cases require real mise on PATH and run its aqua backend against
# loopback origins, with fresh data/cache/config directories. They execute the action's tool
# step, not a copy of its classification. CI's existing tool preparation supplies mise, and
# the Conftest and jv this file runs as well: it finds each by mise's offline, installed-only
# lookup of its row's spec, so no step need put either on PATH.
# The selected-preparation cases run the action's row step on a real `tools` value, the lint
# workflow's own `tools:` expression among them, evaluated by .github/scripts/ci_router_outputs.py,
# hand that step's outputs to the tool step, and start a real `mise run` of a lint task in this
# checkout on the state they prepared.
# CI_TOOLS_TEST_EVIDENCE_DIR retains commands, raw output, request classes and lock/install
# observations, including failures, with fixture credentials redacted. The action must refuse
# local faults even with a colour-enabled parent. The permission fixture denies file creation
# in mise's observed invocation-private directories, then restores their modes in finally.
# CI_TOOLS_TEST_REQUIRE_MOUNTS=1 requires the hosted CI VM's owned small tmpfs mounts.
# The EROFS fixture starts writable; when the native request arrives it binds the tmpfs onto
# itself and remounts only that bind read-only. Cleanup unmounts the bind before the tmpfs.
# Without that variable those cases report NOT RUN.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
rig="$script_dir/ci-tools-proof.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

repeat() {
  local i
  for ((i = 0; i < $1; i++)); do printf '%s\n' "$2"; done
}

# legitimate_log: 66 records of a run that must pass. Merge_group run 42975857631, job
# 130374882879 (`tool-fallback`, success, head 9300f28b1c) read 65 records on a runner, and the
# three that carry the name are the one case that keeps the pinned ladder, at 63 s, 0 s and 1 s
# (records 18 to 20 of its listing). That case now makes a fourth fetch: the blob request to
# ghcr.io follows no redirect, since it carries the pull token, so the store ghcr.io's 307 points
# at, pkg-containers.githubusercontent.com, is read in a call of its own (ci-tools-proof.sh's
# LADDER_RECORDS says where). This log keeps the first two as they are, writes the third, the
# blob that read 1 s, as the blob request at 0 s and the store's read at 1 s, and puts the other
# 62 in three shapes that no refusal of the verb reads: 18 refusals of the faulted release host,
# 11 refusals of the dead address and 33 fetches that served the bytes. That listing mixes its
# hosts in another order; the verb reads no order. Every case below is built from this one log.
legitimate_log() {
  repeat 18 "seconds=0 decision=shortened host=github.com exit=22 full-ladder=none"
  printf '%s\n' \
    "seconds=63 decision=full host=github.com exit=22 full-ladder=crane-head" \
    "seconds=0 decision=full host=ghcr.io exit=0 full-ladder=crane-head" \
    "seconds=0 decision=full host=ghcr.io exit=0 full-ladder=crane-head" \
    "seconds=1 decision=full host=pkg-containers.githubusercontent.com exit=0 full-ladder=crane-head"
  repeat 11 "seconds=0 decision=shortened host=127.0.0.1 exit=7 full-ladder=none"
  repeat 33 "seconds=1 decision=full host=registry.npmjs.org exit=0 full-ladder=none"
}

run_report() {
  local case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/ci-tools-proof"
  printf '%s\n' "$1" > "$case_dir/ci-tools-proof/curl.log"
  set +e
  out=$(RUNNER_TEMP="$case_dir" "$rig" ladder-report 2>&1)
  status=$?
  set -e
}

error_count() { grep -c -- '::error::' <<<"$1" || true; }

closing="every fetch this job shortened is one it arranged to fail, and the one case that kept the pinned ladder measured it inside the window"

log=$(legitimate_log)

echo "case: a legitimate log passes"
run_report "$log"
check "exits 0" "$(is "$status" 0)"
check "prints the count it read beside the bound" \
  "$(contains "$out" "4 of those fetches carried CI_TOOLS_PROOF_FULL_LADDER, and this rig holds that count to 4")"
check "prints the closing sentence" "$(contains "$out" "$closing")"

echo "case: one record more than the bound is refused"
fifth="seconds=0 decision=full host=ghcr.io exit=0 full-ladder=crane-head"
run_report "$log"$'\n'"$fifth"
check "exits 1" "$(is "$status" 1)"
check "names the count it read and the bound" \
  "$(contains "$out" "5 fetches of this job carried CI_TOOLS_PROOF_FULL_LADDER, over the 4 this rig holds that count to, and the names they carried it under are: crane-head")"
check "prints no closing sentence" "$(is "$(contains "$out" "$closing")" false)"
check "no other refusal speaks" "$(is "$(error_count "$out")" 1)"

echo "case: a log whose every record carries the name is refused"
# The log dispatch://INFRA-2850 was filed against. Before the count refusal the verb read one
# name and a measurement inside the window here, passed, and printed a closing sentence that is
# false of this log: every one of these 65 fetches kept the pinned ladder and none was shortened.
run_report "$(repeat 65 "seconds=63 decision=full host=github.com exit=22 full-ladder=crane-head")"
check "exits 1" "$(is "$status" 1)"
check "names the count it read and the bound" \
  "$(contains "$out" "65 fetches of this job carried CI_TOOLS_PROOF_FULL_LADDER, over the 4 this rig holds that count to, and the names they carried it under are: crane-head")"
# The verb's header and the ladder-report step's comment say the count prints on every run that
# reads the log through, whether that reading passes or refuses. The legitimate case holds the
# passing half; this assertion holds the refusing half, and it is what reddens when that line
# moves onto the pass path.
check "prints the count it read beside the bound, on a run that refuses" \
  "$(contains "$out" "65 of those fetches carried CI_TOOLS_PROOF_FULL_LADDER, and this rig holds that count to 4")"
check "prints no closing sentence" "$(is "$(contains "$out" "$closing")" false)"
check "no other refusal speaks" "$(is "$(error_count "$out")" 1)"

echo "case: a log under the floor is refused for its records as well"
# The comment above the count refusal in ci-tools-proof.sh's ladder_report says that refusal
# stands on its own and is no further arm of the window chain above it. This log is the case
# above with one field changed, 10 s in place of 63 s, so it takes that chain's under-floor arm,
# and written as a further `elif` the verb would then say nothing of its 65 records at all.
# That rewrite is what the two assertions below on the count refusal and on the number of
# refusals redden for.
run_report "$(repeat 65 "seconds=10 decision=full host=github.com exit=22 full-ladder=crane-head")"
check "exits 1" "$(is "$status" 1)"
check "the under-floor refusal speaks" \
  "$(contains "$out" "measured 10 s, under the floor of 45 s, so it stopped driving the real ladder")"
check "the count refusal speaks beside it" \
  "$(contains "$out" "65 fetches of this job carried CI_TOOLS_PROOF_FULL_LADDER, over the 4 this rig holds that count to")"
check "no refusal speaks beside those two" "$(is "$(error_count "$out")" 2)"

echo "case: a log with no record of that name still refuses for the old reason"
# The legitimate log with one field changed on every record and nothing else. A run where the
# variable reaches no step writes a log of another shape as well, since the stand-in then
# shortens every fetch of a faulted host; this fixture holds the records where they were, so
# that the count is the one thing between it and the case above.
run_report "${log//full-ladder=crane-head/full-ladder=none}"
check "exits 1" "$(is "$status" 1)"
check "the refusal that was there before speaks" \
  "$(contains "$out" "no fetch of this job carried CI_TOOLS_PROOF_FULL_LADDER")"
check "the count refusal stays silent" "$(is "$(contains "$out" "fetches of this job carried")" false)"
# The 63 s record of the kept case now carries no name either, so the verb reads it as a fetch
# that stayed on the pinned ladder and failed. That second refusal is what this fixture must
# produce, and not a defect of it: the one record above the floor is the measurement of the
# ladder, and nothing but the name tells the verb that this job arranged that refusal.
check "the unrecognised-refusal reading names the host" \
  "$(contains "$out" "the fetch of github.com stayed on the pinned ladder")"
check "the unrecognised-refusal reading says what it read" \
  "$(contains "$out" "so this job arranged a refusal whose shape the stand-in curl does not recognise")"
check "no refusal speaks beside those two" "$(is "$(error_count "$out")" 2)"

# ---------------------------------------------------------------- inventory and matrix-report
#
# Every record below is written by this file and proves no install: each is the line an install
# would write (ci-tools-proof.sh, "THE INVENTORY AND THE INSTALL RECORD"), so these cases read the
# comparison on its own. The inventory they read it against is the actual manifest's, or a
# disposable tree's that is the actual manifest and mise.lock with rows added.

root=$(cd "$script_dir/../.." && pwd)

# run_rig <manifest, or empty for the actual one> <verb> [argument…]: one verb of the rig, under a
# RUNNER_TEMP of its own, so that no case reads another's records, with its whole output in $out
# and its status in $status.
run_rig() {
  local manifest=$1 case_dir
  shift
  # Existing comparison cases deliberately gather both machines. Selector cases pass their
  # machine explicitly; the default-machine case below calls the entry without this helper.
  if [ "${1:-}" = matrix-report ] && [ "${2:-}" != --machine ]; then
    set -- matrix-report --machine all "${@:2}"
  fi
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  set +e
  out=$(RUNNER_TEMP="$case_dir" CI_TOOLS_MANIFEST="$manifest" "$rig" "$@" 2>&1)
  status=$?
  set -e
}

# tuples_of <output>: the inventory's tuples in what the inventory verb printed.
tuples_of() { sed -n 's/^\(row=[^ ]* arch=[^ ]* caller=[^ ]*\)$/\1/p' <<<"$1"; }

# marked <mark> <output>: the lines of that output that start with the mark, without it, sorted.
marked() { sed -n "s/^$1 //p" <<<"$2" | LC_ALL=C sort; }

sorted() { [ -z "$1" ] || LC_ALL=C sort <<<"$1"; }

# records_of <tuples>: one record of a passing install for each tuple.
records_of() {
  local row arch caller
  while read -r row arch caller; do
    printf '%s %s %s source=github-release exit=0 installed=/synthetic/%s\n' \
      "$row" "$arch" "$caller" "${row#row=}"
  done <<<"$1"
}

# drop <records> <tuple>…: those records without the ones of each tuple.
drop() {
  local records=$1 tuple
  shift
  for tuple in "$@"; do
    records=$(awk -v tuple="$tuple " 'index($0, tuple) != 1' <<<"$records")
  done
  printf '%s\n' "$records"
}

# records_file <name> <records>: those records in a file of this run, whose path it prints.
records_file() {
  printf '%s\n' "$2" > "$work/$1.records"
  printf '%s\n' "$work/$1.records"
}

# disposable_tree <name> <rows, as a JSON list> [<text for mise.lock>]: the actual manifest with
# those rows added under tools:, and the actual mise.lock with that text after it, as
# <tree>/.github/ci-tools.yaml and <tree>/mise.lock, the lock the inventory reads beside a
# manifest. It prints the manifest's path.
disposable_tree() {
  local tree="$work/tree-$1"
  mkdir -p "$tree/.github"
  PYTHONDONTWRITEBYTECODE=1 python3 - "$root/.github/ci-tools.yaml" "$tree/.github/ci-tools.yaml" "$2" <<'PY'
import json
import sys

import yaml

source, target, rows = sys.argv[1:4]
with open(source) as handle:
    document = yaml.safe_load(handle)
document["tools"].extend(json.loads(rows))
with open(target, "w") as handle:
    yaml.safe_dump(document, handle, sort_keys=False)
PY
  { cat "$root/mise.lock"; printf '%s\n' "${3:-}"; } > "$tree/mise.lock"
  printf '%s\n' "$tree/.github/ci-tools.yaml"
}

model=.github/actions/install-model-tools
mise_rows=.github/actions/install-mise:rows

echo "case: the inventory of the actual manifest holds every row, both model forms and both declines"
run_rig "" inventory
check "exits 0" "$(is "$status" 0)"
inventory=$(tuples_of "$out")
check "holds no entry it cannot place" "$(is "$(contains "$out" 'arch=unknown')" false)"
# The helper's own reader of the row list, so this case holds the inventory to the rows every
# install reads, and not to a second reading of the manifest.
manifest_rows=$(bash -c '. "$1" && ci_tools_rows' ci-tools "$script_dir/ci-tools.sh")
check "ci_tools_rows reads rows of the manifest" "$(is "$([ -n "$manifest_rows" ] && echo read)" read)"
unplaced=""
for row in $manifest_rows; do
  [ "$(contains "$inventory" "^row=$row arch=")" = true ] || unplaced="$unplaced $row"
done
check "names a tuple of every row ci_tools_rows reads from the manifest (missing:${unplaced:- none})" \
  "$(is "$unplaced" "")"
for tuple in \
  "row=quint arch=x86_64 caller=$model" \
  "row=quint arch=x86_64 caller=$model:java" \
  "row=quint-aarch64 arch=aarch64 caller=$model" \
  "row=quint-aarch64 arch=aarch64 caller=$model:java" \
  "row=quint-evaluator arch=x86_64 caller=$model" \
  "row=quint-evaluator arch=x86_64 caller=$model:java" \
  "row=quint-evaluator-aarch64 arch=aarch64 caller=$model" \
  "row=quint-evaluator-aarch64 arch=aarch64 caller=$model:java" \
  "row=temurin-jre arch=x86_64 caller=$model:java" \
  "row=temurin-jre-aarch64 arch=aarch64 caller=$model:java" \
  "row=apalache arch=x86_64 caller=$model:java" \
  "row=apalache arch=aarch64 caller=$model:java" \
  "row=conftest arch=x86_64 caller=$model" \
  "row=conftest arch=x86_64 caller=$model:java" \
  "row=conftest-aarch64 arch=aarch64 caller=$model" \
  "row=conftest-aarch64 arch=aarch64 caller=$model:java" \
  "row=bun-linux-x64 arch=x86_64 caller=.github/actions/setup-bun" \
  "row=bun-linux-x64-baseline arch=x86_64 caller=.github/actions/setup-bun" \
  "row=bun-linux-aarch64 arch=aarch64 caller=.github/actions/setup-bun" \
  "row=golangci-lint arch=x86_64 caller=$mise_rows" \
  "row=golangci-lint-aarch64 arch=aarch64 caller=$mise_rows" \
  "row=shellcheck arch=x86_64 caller=$mise_rows" \
  "row=shellcheck-aarch64 arch=aarch64 caller=$mise_rows" \
  "row=actionlint arch=x86_64 caller=$mise_rows" \
  "row=actionlint-aarch64 arch=aarch64 caller=$mise_rows" \
  "row=conftest arch=x86_64 caller=$mise_rows" \
  "row=conftest-aarch64 arch=aarch64 caller=$mise_rows" \
  "row=oras arch=x86_64 caller=$mise_rows" \
  "row=oras-aarch64 arch=aarch64 caller=$mise_rows" \
  "row=jv arch=x86_64 caller=$mise_rows" \
  "row=jv-aarch64 arch=aarch64 caller=$mise_rows" \
  "row=no_second_source:gitleaks arch=x86_64 caller=.github/scripts/release-push.sh" \
  "row=no_second_source:omp arch=x86_64 caller=.github/actions/install-omp"; do
  check "holds $tuple" "$(contains "$inventory" "^$tuple\$")"
done
check "non-Java model callers install only Conftest, Quint and its evaluator" \
  "$(is "$(grep -E "caller=$model\$" <<<"$inventory" | grep -vE '^row=(quint(-evaluator)?|conftest)(-aarch64)? ' || true)" "")"
all_records=$(records_of "$inventory")

echo "case: an empty matrix report names every tuple of the inventory unproved"
run_rig "" matrix-report
check "exits 1" "$(is "$status" 1)"
check "names each tuple of the inventory unproved" "$(is "$(marked unproved "$out")" "$(sorted "$inventory")")"
check "names no tuple proved" "$(is "$(marked proved "$out")" "")"

echo "case: a record of every tuple passes"
run_rig "" matrix-report "$(records_file all "$all_records")"
check "exits 0" "$(is "$status" 0)"
check "names each tuple proved" "$(is "$(marked proved "$out")" "$(sorted "$inventory")")"
check "names no tuple unproved" "$(is "$(marked unproved "$out")" "")"
check "rejects no record" "$(is "$(marked rejected "$out")" "")"

echo "case: a matrix that leaves out a model row on one machine is refused, naming it"
omitted="row=quint-aarch64 arch=aarch64 caller=$model:java
row=apalache arch=aarch64 caller=$model:java"
mapfile -t omitted_tuples <<<"$omitted"
run_rig "" matrix-report "$(records_file no-model "$(drop "$all_records" "${omitted_tuples[@]}")")"
check "exits 1" "$(is "$status" 1)"
check "names exactly the left-out tuples unproved" "$(is "$(marked unproved "$out")" "$(sorted "$omitted")")"

echo "case: omitted model prerequisite callers remain unproved"
omitted="row=conftest arch=x86_64 caller=$model
row=conftest-aarch64 arch=aarch64 caller=$model:java"
mapfile -t omitted_tuples <<<"$omitted"
run_rig "" matrix-report "$(records_file no-prerequisite "$(drop "$all_records" "${omitted_tuples[@]}")")"
check "omitted prerequisite consumers refuse" "$(is "$status" 1)"
check "only the omitted prerequisite tuples are unproved" "$(is "$(marked unproved "$out")" "$(sorted "$omitted")")"

echo "case: a record on another machine, or by another form of the caller, proves nothing"
crane="row=crane arch=x86_64 caller=.github/actions/install-crane"
apalache="row=apalache arch=aarch64 caller=$model:java"
wrong_crane="row=crane arch=aarch64 caller=.github/actions/install-crane source=github-release exit=0 installed=/synthetic/crane"
wrong_apalache="row=apalache arch=aarch64 caller=$model source=ghcr-mirror exit=0 installed=/synthetic/apalache"
run_rig "" matrix-report "$(records_file wrong-tuple "$(drop "$all_records" "$crane" "$apalache")
$wrong_crane
$wrong_apalache")"
check "exits 1" "$(is "$status" 1)"
check "rejects both records as wrong tuples" \
  "$(is "$(marked "rejected wrong-tuple" "$out")" "$(sorted "$wrong_crane"$'\n'"$wrong_apalache")")"
check "names the two tuples they stood in for unproved" \
  "$(is "$(marked unproved "$out")" "$(sorted "$crane"$'\n'"$apalache")")"

echo "case: a package HEAD, and a tool found already installed, is no install"
conftest="row=conftest arch=x86_64 caller=$mise_rows"
jre="row=temurin-jre-aarch64 arch=aarch64 caller=$model:java"
head_read="row=conftest arch=x86_64 caller=.github/scripts/tool-fallback-package-blobs.sh source=ghcr-mirror exit=0 installed=/synthetic/conftest"
found="$jre source=existing-install exit=0 installed=/synthetic/temurin-jre-aarch64"
run_rig "" matrix-report "$(records_file no-install "$(drop "$all_records" "$conftest" "$jre")
$head_read
$found")"
check "exits 1" "$(is "$status" 1)"
check "rejects the package HEAD as a wrong tuple" "$(is "$(marked "rejected wrong-tuple" "$out")" "$head_read")"
check "rejects the install that found its tool as no source" "$(is "$(marked "rejected no-source" "$out")" "$found")"
check "names both tuples unproved" "$(is "$(marked unproved "$out")" "$(sorted "$conftest"$'\n'"$jre")")"

echo "case: a failed install proves nothing"
baseline="row=bun-linux-x64-baseline arch=x86_64 caller=.github/actions/setup-bun"
failed="$baseline source=npm exit=1 installed=/synthetic/bun-linux-x64-baseline"
run_rig "" matrix-report "$(records_file failed "$(drop "$all_records" "$baseline")
$failed")"
check "exits 1" "$(is "$status" 1)"
check "rejects it as failed" "$(is "$(marked "rejected failed" "$out")" "$failed")"
check "names its tuple unproved" "$(is "$(marked unproved "$out")" "$baseline")"

echo "case: a failed record and a malformed line are refused beside a passing record of every tuple"
failed_crane="$crane source=ghcr-mirror exit=22 installed=/synthetic/crane"
malformed="$crane source=github-release exit=0"
unknown="row=no-such-row arch=x86_64 caller=.github/actions/install-crane source=github-release exit=0 installed=/synthetic/no-such-row"
run_rig "" matrix-report "$(records_file refused "$all_records
$failed_crane
$malformed
$unknown")"
check "exits 1" "$(is "$status" 1)"
check "rejects the failed record" "$(is "$(marked "rejected failed" "$out")" "$failed_crane")"
check "rejects the malformed line" "$(is "$(marked "rejected malformed" "$out")" "$malformed")"
check "rejects the row the inventory does not hold" "$(is "$(marked "rejected unknown-row" "$out")" "$unknown")"
check "names no tuple unproved" "$(is "$(marked unproved "$out")" "")"

echo "case: a record file that is not there is refused"
run_rig "" matrix-report "$work/no-such.records"
check "exits 1" "$(is "$status" 1)"
check "names no tuple proved" "$(is "$(marked proved "$out")" "")"

echo "case: a row no caller installs is a tuple no record can prove"
manifest=$(disposable_tree unplaced '[{"name": "unplaced-tool", "version": "1.0.0", "digest": "", "primary_source": "github-release", "primary": "", "second_source": "ghcr-mirror", "max_time": 60}]')
run_rig "$manifest" inventory
check "the inventory exits 1" "$(is "$status" 1)"
check "the inventory names it as unknown" "$(contains "$out" '^row=unplaced-tool arch=unknown caller=unknown$')"
check "the inventory still names every tuple of the actual manifest" \
  "$(is "$(sorted "$(tuples_of "$out" | grep -v '^row=unplaced-tool ' || true)")" "$(sorted "$inventory")")"
run_rig "$manifest" matrix-report "$(records_file unplaced "$all_records")"
check "the matrix exits 1 with a record of every other tuple" "$(is "$status" 1)"
check "the matrix names that tuple alone unproved" \
  "$(is "$(marked unproved "$out")" "row=unplaced-tool arch=unknown caller=unknown")"

echo "case: a tool locked in mise.lock joins the inventory with its rows, and a matrix without them is refused"
# Two tools the manifest does not hold, on the two backends mise locks a tool with: aqua, as the
# manifest's mise-backed rows are, and http, which pins an archive by its URL. The names, addresses
# and checksums are this fixture's own.
new_rows='[
  {"name": "probe-tool-a", "version": "1.0.0", "digest": "", "primary_source": "github-release", "primary": "https://github.com/example/probe-tool-a/releases/download/v1.0.0/probe-tool-a_1.0.0_linux_amd64.tar.gz", "second_source": "ghcr-mirror", "max_time": 60},
  {"name": "probe-tool-a-aarch64", "version": "1.0.0", "digest": "", "primary_source": "github-release", "primary": "https://github.com/example/probe-tool-a/releases/download/v1.0.0/probe-tool-a_1.0.0_linux_arm64.tar.gz", "second_source": "ghcr-mirror", "max_time": 60},
  {"name": "probe-tool-b", "version": "2.0.0", "digest": "", "primary_source": "github-release", "primary": "https://github.com/example/probe-tool-b/releases/download/v2.0.0/probe-tool-b-v2.0.0-linux-amd64.tar.gz", "second_source": "ghcr-mirror", "max_time": 60},
  {"name": "probe-tool-b-aarch64", "version": "2.0.0", "digest": "", "primary_source": "github-release", "primary": "https://github.com/example/probe-tool-b/releases/download/v2.0.0/probe-tool-b-v2.0.0-linux-arm64.tar.gz", "second_source": "ghcr-mirror", "max_time": 60}
]'
new_lock='
[[tools."aqua:example/probe-tool-a"]]
version = "1.0.0"
backend = "aqua:example/probe-tool-a"

[tools."aqua:example/probe-tool-a"."platforms.linux-arm64"]
checksum = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
url = "https://github.com/example/probe-tool-a/releases/download/v1.0.0/probe-tool-a_1.0.0_linux_arm64.tar.gz"

[tools."aqua:example/probe-tool-a"."platforms.linux-x64"]
checksum = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
url = "https://github.com/example/probe-tool-a/releases/download/v1.0.0/probe-tool-a_1.0.0_linux_amd64.tar.gz"

[[tools."http:probe-tool-b"]]
version = "2.0.0"
backend = "http:probe-tool-b"

[tools."http:probe-tool-b"."platforms.linux-arm64"]
checksum = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
url = "https://github.com/example/probe-tool-b/releases/download/v2.0.0/probe-tool-b-v2.0.0-linux-arm64.tar.gz"

[tools."http:probe-tool-b"."platforms.linux-x64"]
checksum = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
url = "https://github.com/example/probe-tool-b/releases/download/v2.0.0/probe-tool-b-v2.0.0-linux-amd64.tar.gz"'
manifest=$(disposable_tree new-tools "$new_rows" "$new_lock")
new_tuples="row=probe-tool-a arch=x86_64 caller=$mise_rows
row=probe-tool-a-aarch64 arch=aarch64 caller=$mise_rows
row=probe-tool-b arch=x86_64 caller=$mise_rows
row=probe-tool-b-aarch64 arch=aarch64 caller=$mise_rows"
run_rig "$manifest" inventory
check "the inventory exits 0" "$(is "$status" 0)"
check "the inventory is the actual one and the four new tuples" \
  "$(is "$(sorted "$(tuples_of "$out")")" "$(sorted "$inventory"$'\n'"$new_tuples")")"
run_rig "$manifest" matrix-report "$(records_file new-tools "$all_records
$(records_of "$new_tuples")")"
check "the matrix with a record of each new tuple exits 0" "$(is "$status" 0)"
omitted="row=probe-tool-a arch=x86_64 caller=$mise_rows
row=probe-tool-b-aarch64 arch=aarch64 caller=$mise_rows"
mapfile -t omitted_tuples <<<"$omitted"
run_rig "$manifest" matrix-report "$(records_file no-new-tool "$(drop "$all_records
$(records_of "$new_tuples")" "${omitted_tuples[@]}")")"
check "the matrix that leaves out two new rows exits 1" "$(is "$status" 1)"
check "the matrix names exactly those tuples unproved" "$(is "$(marked unproved "$out")" "$(sorted "$omitted")")"
run_rig "" matrix-report "$(records_file new-against-actual "$all_records
$(records_of "$new_tuples")")"
check "against the actual manifest, the new tools' records are rows it does not hold" \
  "$(is "$(marked "rejected unknown-row" "$out")" "$(sorted "$(records_of "$new_tuples")")")"

echo "case: each machine's matrix drops the other machine's tuples, not missing-row refusals"
for machine in x86_64 aarch64; do
  own=$(awk -v arch="arch=$machine" '$2 == arch' <<<"$inventory")
  run_rig "" matrix-report --machine "$machine" "$(records_file "only-$machine" "$(records_of "$own")")"
  check "$machine passes with exactly its own records" "$(is "$status" 0)"
  check "$machine proves only its own tuples" "$(is "$(marked proved "$out")" "$(sorted "$own")")"
  missing=$(awk '/^row=(quint|quint-aarch64) / {print; exit}' <<<"$own")
  run_rig "" matrix-report --machine "$machine" "$(records_file "missing-model-$machine" "$(drop "$(records_of "$own")" "$missing")")"
  check "$machine missing model fails" "$(is "$status" 1)"
  check "$machine names its missing model only" "$(is "$(marked unproved "$out")" "$missing")"
  missing=$(awk '/^row=(jv|jv-aarch64) / {print; exit}' <<<"$own")
  run_rig "" matrix-report --machine "$machine" "$(records_file "missing-jv-$machine" "$(drop "$(records_of "$own")" "$missing")")"
  check "$machine missing new tool fails" "$(is "$status" 1)"
  check "$machine names its missing new tool only" "$(is "$(marked unproved "$out")" "$missing")"
done
own=$(awk -v arch="arch=$(uname -m)" '$2 == arch' <<<"$inventory")
status=0
out=$(RUNNER_TEMP="$work/default-machine" "$rig" matrix-report "$(records_file default-machine "$(records_of "$own")")" 2>&1) || status=$?
check "matrix-report defaults to uname -m" "$(is "$status" 0)"

# The record verb reads real files here. These fixture bytes qualify the record/check boundary,
# not a release install; all rows and pins of this fixture are explicitly disposable.
echo "case: record reads the installed file before writing the existing record format"
record_dir="$work/record"
mkdir -p "$record_dir/ci-tools-proof"
printf '#!/bin/sh\nprintf \"1.0.0\\n\"\n' > "$record_dir/tool"
chmod 755 "$record_dir/tool"
digest=$(sha256sum "$record_dir/tool"); digest=${digest%% *}
record_row=probe-tool-a
record_url=https://github.com/example/probe-tool-a/releases/download/v1.0.0/probe-tool-a_1.0.0_linux_amd64.tar.gz
if [ "$(uname -m)" = aarch64 ]; then
  record_row+=-aarch64
  record_url=https://github.com/example/probe-tool-a/releases/download/v1.0.0/probe-tool-a_1.0.0_linux_arm64.tar.gz
fi
record_manifest=$(disposable_tree record "[{\"name\":\"$record_row\",\"version\":\"1.0.0\",\"digest\":\"$digest\",\"primary_source\":\"github-release\",\"primary\":\"$record_url\",\"second_source\":\"ghcr-mirror\",\"max_time\":60}]" "$new_lock")
record_call() {
  status=0
  out=$(RUNNER_TEMP="$record_dir" CI_TOOLS_MANIFEST="$record_manifest" "$rig" record \
    --outcome "$1" --row "$record_row" --caller "$mise_rows" --installed "$2" --mode 755 --executable "${@:3}" 2>&1) || status=$?
}
# served <route>: one GET the origin logs for this row on that route, as its log_served writes it.
served() {
  printf 'GET %s row=%s corrupt=no status=200 bytes=1\n' "$1" "$record_row" >> "$record_dir/ci-tools-proof/origin.log"
}
no_record() { is "$([ -s "$record_dir/ci-tools-proof/installs.log" ] && echo yes || echo no)" no; }
# A healthy-looking install read from the real hosts leaves neither log a line: a primary outage
# its real alternate covered reads the same as a primary that served, so no source is assumed.
record_call success "$record_dir/tool"
check "an install no log observed is refused, not given the primary's word" "$(is "$status" 1)"
check "names the missing observation" "$(contains "$out" 'no observation says which source served')"
check "an unobserved install writes no record" "$(no_record)"
served "/github/example/probe-tool-a/releases/download/v1.0.0/${record_url##*/}"
record_call success "$record_dir/tool" --expect-source github-release
check "record exits 0 for the installed pinned file the origin's primary route served" "$(is "$status" 0)"
expected_record="row=$record_row arch=$(uname -m) caller=$mise_rows source=github-release exit=0 installed=$record_dir/tool"
check "writes exactly the six-field record" "$(is "$(<"$record_dir/ci-tools-proof/installs.log")" "$expected_record")"
check "prints the actual mode and executable state" "$(contains "$out" 'mode=755 executable=yes')"
rm "$record_dir/ci-tools-proof/installs.log"
# Each case below starts a window of its own: a refused call advances no mark, so a served line
# a refused case left would still be in the next case's window.
served "/ghcr/v2/fixture/blobs/sha256:$digest"
chmod 755 "$record_dir/tool"
record_call success "$record_dir/tool" --expect-source ghcr-mirror
check "record reads the served route, not a supplied source label" "$(is "$status" 0)"
check "the origin's actual route becomes the record source" "$(contains "$(<"$record_dir/ci-tools-proof/installs.log")" 'source=ghcr-mirror exit=0')"
rm "$record_dir/ci-tools-proof/installs.log"
chmod 755 "$record_dir/tool"
record_call success "$record_dir/tool" --expect-source ghcr-mirror
check "a prior install's source cannot prove a later install" "$(is "$status" 1)"
check "that later install is refused as unobserved" "$(contains "$out" 'no observation says which source served')"
printf 'ci-fault-proxy: 504 CONNECT github.com:443\n' >> "$record_dir/ci-tools-proof/fault.log"
record_call success "$record_dir/tool" --expect-source ghcr-mirror
check "a refused primary request makes the second source the observed one" "$(is "$status" 0)"
check "that record names the second source" "$(contains "$(<"$record_dir/ci-tools-proof/installs.log")" 'source=ghcr-mirror exit=0')"
rm "$record_dir/ci-tools-proof/installs.log"
record_call success "$record_dir/missing"
check "missing installed object refuses" "$(is "$status" 1)"
check "names the missing object" "$(contains "$out" "no installed object at $record_dir/missing")"
check "missing object writes no record" "$(no_record)"
printf '#!/bin/sh\nexit 0\n' > "$record_dir/wrong"
chmod 755 "$record_dir/wrong"
served "/github/example/probe-tool-a/releases/download/v1.0.0/${record_url##*/}"
record_call success "$record_dir/wrong"
check "wrong digest refuses" "$(is "$status" 1)"
check "names the digest refusal" "$(contains "$out" 'not the pinned ones')"
check "wrong digest writes no record" "$(no_record)"
record_call failure "$record_dir/tool"
check "refused outcome is left to report" "$(is "$status" 0)"
check "a refused install never writes a success record" "$(no_record)"
record_call success "$record_dir/tool"
check "a tool found in place before this install window proves no fresh install" "$(is "$status" 1)"
check "names the stale object" "$(contains "$out" 'predates this install window')"

# This fixture checks the single-source receipt boundary, not a release installation.
# The delegated curl is a local stand-in and its payload/digest belong only to this fixture.
echo "case: a single-source record requires this install's successful exact-URL transfer"
single="$work/single"
mkdir -p "$single/bin" "$single/ci-tools-proof"
printf 'single-source fixture bytes\n' > "$single/payload"
single_manifest=$(disposable_tree single-source '[]')
python3 - "$single_manifest" "$single/payload" <<'PY'
import hashlib
import sys
import yaml
from pathlib import Path
path = Path(sys.argv[1])
document = yaml.safe_load(path.read_text())
for entry in document["no_second_source"]:
    if "gitleaks" in entry["url"]:
        entry["digest"] = hashlib.sha256(Path(sys.argv[2]).read_bytes()).hexdigest()
path.write_text(yaml.safe_dump(document, sort_keys=False))
PY
cat > "$single/bin/curl" <<'SH'
#!/usr/bin/env bash
while [ "$#" -gt 0 ]; do
  case $1 in
    -o | --output) cp "$SINGLE_PAYLOAD" "$2"; shift 2 ;;
    *) shift ;;
  esac
done
SH
chmod 755 "$single/bin/curl"
RUNNER_TEMP="$single" CI_TOOLS_MANIFEST="$single_manifest" GITHUB_PATH="$single/path" \
  PATH="$single/bin:$PATH" "$rig" source-fault-start gitleaks --observe
# record picks its inventory tuple by `uname -m`, and the inventory places the gitleaks decline on
# x86_64 alone (the inventory case above holds that tuple), so on another machine record stops at
# the tuple and reads no receipt. So single_record alone runs with a stand-in on its PATH that
# answers `uname -m` with x86_64 and exits 99 on any other call.
mkdir -p "$single/machine"
printf '%s\n' '#!/bin/sh' '[ "$#" = 1 ] && [ "$1" = -m ] || exit 99' "printf '%s\\n' x86_64" > "$single/machine/uname"
chmod +x "$single/machine/uname"
single_record() {
  status=0
  out=$(PATH="$single/machine:$PATH" RUNNER_TEMP="$single" CI_TOOLS_MANIFEST="$single_manifest" "$rig" record \
    --outcome success --row no_second_source:gitleaks --caller .github/scripts/release-push.sh \
    --installed "$single/installed" --expect-source github-release 2>&1) || status=$?
}
cp "$single/payload" "$single/installed"
single_record
check "an existing object without a transfer receipt refuses" "$(is "$status" 1)"
check "the refusal names the missing download observation" "$(contains "$out" 'no successful download observation')"
single_url=$(<"$single/ci-tools-proof/source-fault-url")
SINGLE_PAYLOAD="$single/payload" "$single/ci-tools-proof/source-fault-bin/curl" \
  -o "$single/installed" "$single_url-other"
single_record
check "another URL's successful transfer cannot prove the declared source" "$(is "$status" 1)"
SINGLE_PAYLOAD="$single/payload" "$single/ci-tools-proof/source-fault-bin/curl" \
  -o "$single/installed" "$single_url"
single_record
check "the exact successful transfer and pinned bytes pass" "$(is "$status" 0)"
check "the record names the actual single source" "$(contains "$out" 'source=github-release exit=0')"
RUNNER_TEMP="$single" CI_TOOLS_MANIFEST="$single_manifest" "$rig" source-fault-stop gitleaks success
cp "$single/payload" "$single/installed"
single_record
check "a consumed receipt cannot prove a later cached object" "$(is "$status" 1)"

echo "case: the real model installer refuses a pairing mismatch before any download"
pairing="$work/pairing"
mkdir -p "$pairing/.github/actions/install-model-tools" "$pairing/.github/scripts" "$pairing/bin"
cp "$root/.github/actions/install-model-tools/install.sh" "$pairing/.github/actions/install-model-tools/install.sh"
cp "$script_dir/ci-tools.sh" "$pairing/.github/scripts/ci-tools.sh"
mkdir -p "$pairing/rules/conftest"
cp -R "$root/rules/conftest/quint-pairing" "$pairing/rules/conftest/quint-pairing"
python3 - "$root/.github/ci-tools.yaml" "$pairing/.github/ci-tools.yaml" <<'PY'
import sys
import yaml
with open(sys.argv[1]) as handle:
    document = yaml.safe_load(handle)
for row in document["tools"]:
    if row["name"] in ("quint-evaluator", "quint-evaluator-aarch64"):
        row["version"] = "999.0.0"
with open(sys.argv[2], "w") as handle:
    yaml.safe_dump(document, handle, sort_keys=False)
PY
printf '#!/bin/sh\nprintf unexpected-download > "%s"\nexit 99\n' "$pairing/downloaded" > "$pairing/bin/curl"
chmod 755 "$pairing/bin/curl"
# The installer's policy check runs the Conftest install-mise prepared for this machine's
# conftest row, found as the steps that read a tool mise installed find theirs: the rig's
# `mise-spec` of that row, then mise's offline, installed-only `mise where`, which refuses a
# spec install-mise did not prepare rather than install it.
conftest_row=conftest
if [ "$(uname -m)" = aarch64 ]; then
  conftest_row+=-aarch64
fi
if ! conftest_spec=$(CI_TOOLS_MANIFEST="" "$rig" mise-spec "$conftest_row") ||
  ! conftest_dir=$(MISE_OFFLINE=1 mise where "$conftest_spec") || [ ! -x "$conftest_dir/conftest" ]; then
  echo "FAIL: mise's installed lookup found no Conftest for the $conftest_row row's spec '$conftest_spec'; CI prepares it through .github/actions/install-mise with \`tools: rows\`" >&2
  exit 1
fi
status=0
CI_TOOLS_CONFTEST="$conftest_dir/conftest" PATH="$pairing/bin:$PATH" bash "$pairing/.github/actions/install-model-tools/install.sh" "$pairing/tools" \
  > "$pairing/stdout" 2> "$pairing/stderr" || status=$?
check "pairing mismatch exits nonzero" "$(is "$status" 1)"
check "pairing refusal keeps stdout empty" "$(is "$([ -s "$pairing/stdout" ] && echo yes || echo no)" no)"
check "pairing refusal occurs before tools directory creation" "$(is "$([ -e "$pairing/tools" ] && echo yes || echo no)" no)"
check "pairing refusal performs no download" "$(is "$([ -e "$pairing/downloaded" ] && echo yes || echo no)" no)"
check "pairing stderr names the mismatched evaluator" "$(contains "$(<"$pairing/stderr")" 'quint-evaluator')"

# ---------------------------------------------------------------- hide-oci-clients and restore-oci-clients
#
# The clients these cases hide are stand-ins this file writes into two directories of its own.
# The rig runs with a PATH of those two and of one that links the commands the rig itself runs,
# so no client of the machine that runs this harness is ever found, moved or handed to sudo.

clients="$work/clients"
sysbin="$work/sysbin"
mkdir -p "$sysbin"
for tool in bash env python3 dirname basename mkdir mv rm cat cp ln sed awk grep sort wc date mktemp tr head tail sha256sum cmp tar gzip readlink uname touch chmod; do
  if found=$(command -v "$tool"); then
    ln -s "$found" "$sysbin/$tool"
  fi
done
clients_path="$clients/first:$clients/second:$sysbin"

# stand_ins: oras in the first directory, crane in both, so PATH finds two copies of one name,
# and skopeo in the second; regctl in neither. Each prints its own path.
stand_ins() {
  local directory_name directory name
  rm -rf "$clients"
  mkdir -p "$clients/first" "$clients/second"
  for directory_name in first/oras first/crane second/crane second/skopeo; do
    directory="$clients/${directory_name%/*}"
    name=${directory_name#*/}
    printf '#!/bin/sh\necho "%s/%s"\n' "$directory" "$name" > "$directory/$name"
    chmod 0755 "$directory/$name"
  done
}

# back <directory/name>: whether that stand-in is where stand_ins wrote it, with the bytes it wrote.
back() {
  local file="$clients/$1"
  [ -x "$file" ] && [ "$(cat "$file")" = "$(printf '#!/bin/sh\necho "%s"' "$file")" ] && echo true || echo false
}

# resolved: every name the rig hides that the stand-ins' PATH still resolves, one path a line.
resolved() {
  PATH="$clients_path" bash -c 'for name in oras crane regctl skopeo; do command -v "$name" || true; done'
}

# run_clients <case directory> <verb> [argument…]: one verb of the rig on the stand-ins' PATH,
# under that case's RUNNER_TEMP, so hide-oci-clients and restore-oci-clients read one record.
run_clients() {
  local case_dir=$1
  shift
  set +e
  out=$(PATH="$clients_path" RUNNER_TEMP="$case_dir" "$rig" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: hide-oci-clients takes every client off PATH, both copies of one name too, and restore-oci-clients puts each back"
stand_ins
case_dir=$(mktemp -d "$work/case.XXXXXX")
run_clients "$case_dir" hide-oci-clients
check "hide exits 0" "$(is "$status" 0)"
check "no client resolves on that PATH" "$(is "$(resolved)" "")"
run_clients "$case_dir" restore-oci-clients
check "restore exits 0" "$(is "$status" 0)"
for stand_in in first/oras first/crane second/crane second/skopeo; do
  check "$stand_in is back where it was" "$(back "$stand_in")"
done

echo "case: restore-oci-clients with nothing hidden does nothing"
case_dir=$(mktemp -d "$work/case.XXXXXX")
run_clients "$case_dir" restore-oci-clients
check "exits 0" "$(is "$status" 0)"
check "leaves every stand-in where it is" "$(is "$(resolved | wc -l)" 3)"

echo "case: a second hide before a restore is refused, and loses no hidden client"
stand_ins
case_dir=$(mktemp -d "$work/case.XXXXXX")
run_clients "$case_dir" hide-oci-clients
run_clients "$case_dir" hide-oci-clients
check "the second hide exits 1" "$(is "$status" 1)"
check "names the record it would overwrite" "$(contains "$out" "$case_dir/ci-tools-proof/hidden-oci-clients/moved")"
run_clients "$case_dir" restore-oci-clients
check "the restore after it exits 0" "$(is "$status" 0)"
for stand_in in first/oras first/crane second/crane second/skopeo; do
  check "$stand_in is back where it was" "$(back "$stand_in")"
done

echo "case: restore-oci-clients overwrites nothing at a client's old path, and puts every other one back"
stand_ins
case_dir=$(mktemp -d "$work/case.XXXXXX")
run_clients "$case_dir" hide-oci-clients
printf 'installed since\n' > "$clients/first/oras"
run_clients "$case_dir" restore-oci-clients
check "exits 1" "$(is "$status" 1)"
check "names the occupied path" "$(contains "$out" "$clients/first/oras")"
check "leaves what is there now" "$(is "$(cat "$clients/first/oras")" "installed since")"
for stand_in in first/crane second/crane second/skopeo; do
  check "$stand_in is back where it was" "$(back "$stand_in")"
done
rm -f "$clients/first/oras"
run_clients "$case_dir" restore-oci-clients
check "a restore once the path is free exits 0" "$(is "$status" 0)"
check "and puts the kept client back" "$(back first/oras)"

echo "case: hide-oci-clients takes no argument"
stand_ins
case_dir=$(mktemp -d "$work/case.XXXXXX")
run_clients "$case_dir" hide-oci-clients oras
check "exits 1" "$(is "$status" 1)"
check "moves nothing" "$(is "$(resolved | wc -l)" 3)"

# ---------------------------------------------------------------- held-member
#
# A row of this file's own whose digest is of an archive it packs, with the member an install
# would put on PATH, as the ORAS and jv rows' digests are of their release tarballs.
held="$work/held"
mkdir -p "$held/tree"
printf 'the probe binary\n' > "$held/tree/probe"
printf 'the license\n' > "$held/tree/LICENSE"
tar -czf "$held/probe.tar.gz" -C "$held/tree" LICENSE probe
held_digest=$(sha256sum "$held/probe.tar.gz")
held_digest=${held_digest%% *}
manifest=$(disposable_tree held "[{\"name\": \"probe-tool-c\", \"version\": \"3.0.0\", \"digest\": \"$held_digest\", \"digest_of\": \"this file's probe archive, whole\", \"primary_source\": \"github-release\", \"primary\": \"https://github.com/example/probe-tool-c/releases/download/v3.0.0/probe-tool-c_3.0.0_linux_amd64.tar.gz\", \"second_source\": \"ghcr-mirror\", \"max_time\": 60}]")
cp "$held/tree/probe" "$held/installed"
printf 'another binary\n' > "$held/other"
printf 'not the probe archive\n' > "$held/tree/probe"
tar -czf "$held/not-the-row.tar.gz" -C "$held/tree" LICENSE probe

echo "case: held-member passes the member of the archive the row pins"
run_rig "$manifest" held-member probe-tool-c "$held/probe.tar.gz" probe "$held/installed"
check "exits 0" "$(is "$status" 0)"

echo "case: held-member refuses a file that is not that member"
run_rig "$manifest" held-member probe-tool-c "$held/probe.tar.gz" probe "$held/other"
check "exits 1" "$(is "$status" 1)"
check "names the file" "$(contains "$out" "$held/other")"

echo "case: held-member refuses an archive the row does not pin, even with the right file"
run_rig "$manifest" held-member probe-tool-c "$held/not-the-row.tar.gz" probe "$held/installed"
check "exits 1" "$(is "$status" 1)"
check "names the archive" "$(contains "$out" "$held/not-the-row.tar.gz")"

echo "case: held-member refuses a member the archive does not hold"
run_rig "$manifest" held-member probe-tool-c "$held/probe.tar.gz" no-such-member "$held/installed"
check "exits 1" "$(is "$status" 1)"
check "names the member" "$(contains "$out" "no-such-member")"

echo "case: held-member refuses an installed file that is not there"
run_rig "$manifest" held-member probe-tool-c "$held/probe.tar.gz" probe "$held/absent"
check "exits 1" "$(is "$status" 1)"
check "names the file" "$(contains "$out" "$held/absent")"

# ---------------------------------------------------------------- registry proofs

echo "case: registry requires its pinned executable before it can start anything"
run_rig "" registry
check "missing --registry-binary refuses" "$(is "$status" 1)"
check "names the required prepared executable" "$(contains "$out" 'prepared Distribution v3.0.0 executable')"
wrong_binary="$work/wrong-registry"
printf '#!/bin/sh\nprintf executed > "%s"\n' "$work/wrong-executed" > "$wrong_binary"
chmod 755 "$wrong_binary"
run_rig "" registry --registry-binary "$wrong_binary"
check "wrong executable bytes refuse" "$(is "$status" 1)"
check "the refusal checks the executable SHA-256" "$(contains "$out" 'executable SHA-256 mismatch')"
check "the wrong executable was never run" "$(is "$([ -e "$work/wrong-executed" ] && echo yes || echo no)" no)"

echo "case: roundtrip argument handling with a local copier stand-in, not a registry-write proof"
roundtrip="$work/roundtrip"
mkdir -p "$roundtrip/.github/scripts"
ln -s "$rig" "$roundtrip/.github/scripts/ci-tools-proof.sh"
ln -s "$script_dir/ci-tools.sh" "$roundtrip/.github/scripts/ci-tools.sh"
printf '#!/bin/sh\nprintf called > "%s"\nexit 77\n' "$roundtrip/copier-called" \
  > "$roundtrip/.github/scripts/mirror-ci-tools.sh"
for argument in --unknown --registry-binary --base-ref; do
  status=0
  out=$(unset GITHUB_ACTOR GITHUB_TOKEN; bash "$roundtrip/.github/scripts/ci-tools-proof.sh" registry-roundtrip "$argument" 2>&1) || status=$?
  check "roundtrip refuses $argument" "$(is "$status" 1)"
  check "the argument refusal identifies $argument" "$(contains "$out" "$argument")"
  check "the argument refusal never invokes the copier" "$(is "$([ -e "$roundtrip/copier-called" ] && echo yes || echo no)" no)"
done
status=0
out=$(unset GITHUB_ACTOR GITHUB_TOKEN; bash "$roundtrip/.github/scripts/ci-tools-proof.sh" registry-roundtrip 2>&1) || status=$?
check "roundtrip refuses missing CI credentials" "$(is "$status" 1)"
check "the refusal names the existing credential route" "$(contains "$out" "ci-images' existing GITHUB_ACTOR and GITHUB_TOKEN route")"
check "argument refusals never invoked the stand-in" "$(is "$([ -e "$roundtrip/copier-called" ] && echo yes || echo no)" no)"

if [ "${CI_TOOLS_PROOF_REGISTRY_BINARY+x}" = x ]; then
  echo "case: named before-merge registry proof against the prepared standard process"
  status=0
  out=$(RUNNER_TEMP="${TMPDIR:-/tmp}" bash "$rig" registry \
    --registry-binary "$CI_TOOLS_PROOF_REGISTRY_BINARY" 2>&1) || status=$?
  printf '%s\n' "$out"
  check "the complete real registry matrix passes" "$(is "$status" 0)"
  registry_summary="and the complete real registry matrix"
else
  echo "SKIP: registry is a before-merge proof run by name; set CI_TOOLS_PROOF_REGISTRY_BINARY to the pinned executable"
  registry_summary="with the real registry matrix skipped"
fi

# seed-mise-jj must use the data directory mise actually reads.
# These fixtures preserve MISE_DATA_DIR, XDG_DATA_HOME and HOME precedence coverage.
fixture_root="$work/root"
mkdir -p "$fixture_root/.github/scripts" "$fixture_root/packages/daemon/docker"
cp -- "$rig" "$script_dir/ci-tools.sh" "$fixture_root/.github/scripts/"
printf 'ARG JJ_TOOL=github:example/jj@0.1.0-fixture.20261207\n' > "$fixture_root/packages/daemon/docker/worker.Dockerfile"
seed_file="$work/jj"
printf '#!/bin/sh\nexit 0\n' > "$seed_file"
chmod 0755 "$seed_file"
seeded=installs/github-example-jj/0.1.0-fixture.20261207/jj

run_seed() {
  local case_dir
  case_dir=$(mktemp -d "$work/seed.XXXXXX")
  home="$case_dir/home" xdg="$case_dir/xdg" data="$case_dir/data"
  mkdir -p "$home"
  local given=(RUNNER_TEMP="$case_dir" HOME="$home")
  case $1 in
    xdg) given+=(XDG_DATA_HOME="$xdg") ;;
    both) given+=(XDG_DATA_HOME="$xdg" MISE_DATA_DIR="$data") ;;
    neither) ;;
  esac
  set +e
  out=$(env -u MISE_DATA_DIR -u XDG_DATA_HOME "${given[@]}" "$fixture_root/.github/scripts/ci-tools-proof.sh" seed-mise-jj "$seed_file" 2>&1)
  status=$?
  set -e
}

executable() { [ -f "$1" ] && [ -x "$1" ] && echo true || echo false; }
present() { [ -e "$1" ] && echo true || echo false; }

echo "case: seed-mise-jj with XDG_DATA_HOME set and no MISE_DATA_DIR seeds \$XDG_DATA_HOME/mise"
run_seed xdg
check "exits 0" "$(is "$status" 0)"
check "the seeded jj is executable under \$XDG_DATA_HOME/mise" "$(executable "$xdg/mise/$seeded")"
check "nothing is seeded under ~/.local/share/mise" "$(is "$(present "$home/.local/share/mise")" false)"

echo "case: seed-mise-jj with both variables set seeds MISE_DATA_DIR"
run_seed both
check "exits 0" "$(is "$status" 0)"
check "the seeded jj is executable under MISE_DATA_DIR" "$(executable "$data/$seeded")"
check "nothing is seeded under \$XDG_DATA_HOME/mise" "$(is "$(present "$xdg/mise")" false)"
check "nothing is seeded under ~/.local/share/mise" "$(is "$(present "$home/.local/share/mise")" false)"

echo "case: seed-mise-jj with neither variable set seeds ~/.local/share/mise"
run_seed neither
check "exits 0" "$(is "$status" 0)"
check "the seeded jj is executable under ~/.local/share/mise" "$(executable "$home/.local/share/mise/$seeded")"

# ---------------------------------------------------------------- native mise action boundary
#
# The fixture archive contains the host's native `true` executable under the tool's name, not
# release bytes. A passing fixture proves this action's install/fallback boundary, not a release
# installation, and writes no matrix record. Only curl's retry wait is shortened, by the same
# delegating stand-in the fetch helper's harness uses; mise is never replaced.
echo "case: the real mise aqua backend preserves the action's refusal and fallback boundary"
status=0
python3 - "$root" "$work/native-mise" <<'PY' || status=$?
import base64
import copy
import hashlib
import errno
import http.server
import io
import json
import os
from pathlib import Path
import random
import shlex
import shutil
import signal
import subprocess
import sys
import tarfile
import threading
import time
import urllib.parse

import yaml

root, fixtures = map(Path, sys.argv[1:])
fixtures.mkdir()
mise = shutil.which("mise")
if not mise:
    raise SystemExit("FAIL: real mise is required on PATH; CI prepares it through install-mise")
version = subprocess.check_output([mise, "--version"], text=True, timeout=10).strip()
print(f"native mise: {mise}: {version}", flush=True)
action = yaml.safe_load((root / ".github/actions/install-mise/action.yml").read_text())
tool_step = next(step for step in action["runs"]["steps"]
                 if step.get("name") == "Install the tools beside mise")
script = fixtures / "tools.sh"
script.write_text(tool_step["run"])
arm = os.uname().machine in ("aarch64", "arm64")
suffix = "-aarch64" if arm else ""
# The root manifest, parsed once and read by every block below; the block that changes a row
# changes a deep copy of it.
root_manifest = yaml.safe_load((root / ".github/ci-tools.yaml").read_text())
row_name = "actionlint-aarch64" if arm else "actionlint"
row = next(row for row in root_manifest["tools"] if row["name"] == row_name).copy()
spec = f'aqua:rhysd/actionlint@{row["version"]}'
platform = "linux-arm64" if arm else "linux-x64"
native = Path(shutil.which("true")).read_bytes()
packed = io.BytesIO()
with tarfile.open(fileobj=packed, mode="w:gz") as archive:
    member = tarfile.TarInfo("actionlint")
    member.size, member.mode = len(native), 0o755
    archive.addfile(member, io.BytesIO(native))
good = packed.getvalue()
packed = io.BytesIO()
with tarfile.open(fileobj=packed, mode="w:gz") as archive:
    for filename, body, mode in (("actionlint", native, 0o755),
                                 ("padding", random.Random(0).randbytes(1024 * 1024), 0o644)):
        member = tarfile.TarInfo(filename)
        member.size, member.mode = len(body), mode
        archive.addfile(member, io.BytesIO(body))
large = packed.getvalue()
file_limit = 256 * 1024

bin_dir = fixtures / "bin"
bin_dir.mkdir()
curl = bin_dir / "curl"
curl.write_text("#!/bin/sh\nexec " + shlex.quote(shutil.which("curl")) +
                ' "$@" --retry-max-time 1\n')
curl.chmod(0o755)
evidence = os.environ.get("CI_TOOLS_TEST_EVIDENCE_DIR")

def credential_forms(credentials):
    forms = set()
    for credential in credentials:
        raw = credential.encode()
        forms.update((raw, base64.b64encode(raw), base64.urlsafe_b64encode(raw),
                      base64.b64encode(raw).rstrip(b"="),
                      base64.urlsafe_b64encode(raw).rstrip(b"="),
                      urllib.parse.quote(credential, safe="").encode(),
                      raw.hex().encode(), raw.hex().upper().encode()))
    return forms

def redact_fixture(data, credentials):
    for value in sorted(credential_forms(credentials), key=len, reverse=True):
        data = data.replace(value, b"<fixture-bearer>")
    return data

def interrupted(signum, _):
    raise SystemExit(128 + signum)

signal.signal(signal.SIGTERM, interrupted)
signal.signal(signal.SIGINT, interrupted)

def run_command(case, label, command, env, timeout, pass_fds=(), separate_stderr=False, cwd=None):
    """Keep output and status even when the whole native process group exceeds its bound."""
    record = dict(command=command, cwd=str(cwd or case), timeout_seconds=timeout)
    record_path = case / f"{label}.command.json"
    record_path.write_text(json.dumps(record, indent=2) + "\n")
    log = case / f"{label}.log"
    stderr_log = case / f"{label}.stderr.log"
    with log.open("wb") as output, stderr_log.open("wb") as errors:
        process = subprocess.Popen(command, cwd=cwd or case, env=env, stdout=output,
                                   stderr=errors if separate_stderr else subprocess.STDOUT,
                                   pass_fds=pass_fds,
                                   start_new_session=True)
        try:
            process.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            record["timed_out"] = True
        finally:
            # A timeout or a signal must not leave mise, tee or helper curl running.
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait(timeout=5)
            record.update(exit=process.returncode)
            record_path.write_text(json.dumps(record, indent=2) + "\n")
    result = subprocess.CompletedProcess(command, process.returncode,
        redact_fixture(log.read_bytes(), credentials).decode(errors="replace"),
        redact_fixture(stderr_log.read_bytes(), credentials).decode(errors="replace"))
    result.timed_out = record.get("timed_out", False)
    return result

def mounts_at(case, label, path, env):
    """Return the mounts at path that findmnt reads from the kernel's table, the top one first.

    findmnt lists every mount at the mountpoint, one over another included (only --uniq drops
    those). It exits 1 both when nothing matches and when it cannot read the table, so each call
    is made where the owned tmpfs must be mounted, and any nonzero exit fails the case rather
    than reading as an unmounted path.
    """
    point = os.path.realpath(path)
    inspected = run_command(case, label, [
        "findmnt", "--kernel", "--all", "--list", "--json", "--mountpoint", point,
        "--output", "ID,PARENT,TARGET,VFS-OPTIONS,FSTYPE,FS-OPTIONS"], env, 10,
        separate_stderr=True)
    assert inspected.returncode == 0 and not inspected.timed_out, (
        f"findmnt exit={inspected.returncode} timed_out={inspected.timed_out}: {inspected.stderr}")
    entries = json.loads(inspected.stdout)["filesystems"]
    assert entries and all(entry["target"] == point for entry in entries), entries
    # A mount made over another at the same path has that mount as its parent.
    parents = {entry["parent"] for entry in entries}
    return sorted(entries, key=lambda entry: entry["id"] in parents)

require_mounts = os.environ.get("CI_TOOLS_TEST_REQUIRE_MOUNTS", "0")
assert require_mounts in ("0", "1"), "CI_TOOLS_TEST_REQUIRE_MOUNTS takes 0 or 1"
mount_cases = ("enospc", "erofs")
if require_mounts == "1":
    assert (os.environ.get("GITHUB_ACTIONS") == "true" and
            os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted"), (
        "required mount fixtures run only on the existing hosted CI VM")
else:
    for name in mount_cases:
        print(f"  NOT RUN: native mise action {name}: requires the hosted CI VM's owned mount; "
              "CI_TOOLS_TEST_REQUIRE_MOUNTS is not 1", flush=True)
    if evidence:
        target = Path(evidence) / "mise-action"
        target.mkdir(parents=True)
        (target / "mount-cases.json").write_text(json.dumps(
            dict(required=False, cases={name: "not-run" for name in mount_cases}), indent=2) + "\n")

failures = []
cases = ("healthy", "checksum", "archive", "local-write", "permission-denied", "partial-write",
         "full-device", "outage", "unknown") + (mount_cases if require_mounts == "1" else ())

for name in cases:
    print(f"case: native mise action {name}", flush=True)
    case = fixtures / name
    case.mkdir()
    payload = b"checksum-valid but not a gzip archive\n" if name == "archive" else good
    if name in ("partial-write", "full-device", "enospc"):
        payload = large
    digest = hashlib.sha256(payload).hexdigest()
    requests = []
    credentials = set()
    permission_modes = {}
    permission_observation = dict(directories=[])
    (case / "requests.json").write_text("[]\n")

    class Origin(http.server.BaseHTTPRequestHandler):
        timeout = 10

        def log_message(self, *_):
            pass

        def do_GET(self):
            path = urllib.parse.urlsplit(self.path).path
            code, body = 404, b"Permission denied by the remote origin\n"
            if path.startswith("/github/") and name != "outage":
                code, body = 200, payload if name != "checksum" else b"not the locked bytes\n"
            elif path == "/ghcr/token":
                code, body = 200, b'{"token":"fixture-anonymous-pull"}'
            elif path == f"/ghcr/v2/example/fixture/ci/blobs/sha256:{digest}":
                code, body = 200, payload
            if path == "/ghcr/token" and code == 200:
                credentials.add(json.loads(body)["token"])
            agent = self.headers.get("User-Agent", "")
            request = dict(method="GET", path=path, status=code, bytes=len(body),
                           user_agent=agent, request_client=(
                               "native-mise" if agent.startswith("mise/") else
                               "helper-curl" if agent.startswith("curl/") else "other"),
                           authorization_present=bool(self.headers.get("Authorization")),
                           fixture_bearer_match=any(
                               self.headers.get("Authorization") == "Bearer " + value
                               for value in credentials))
            requests.append(request)
            (case / "requests.json").write_text(json.dumps(requests, indent=2) + "\n")
            if (name == "permission-denied" and path.startswith("/github/") and
                    request["request_client"] == "native-mise"):
                # The request arrives after mise makes its private download directories but
                # before it opens the destination. Deny creation there, not at a guessed
                # public download path that mise may bypass.
                for directory in (case / "cache/invocation-downloads").rglob("*"):
                    if not directory.is_dir():
                        continue
                    mode = directory.stat().st_mode & 0o7777
                    permission_modes.setdefault(directory, mode)
                    directory.chmod(mode & ~0o222)
                    probe = directory / "write-probe"
                    observation = dict(path=str(directory), mode_before=mode,
                                       mode_faulted=directory.stat().st_mode & 0o7777,
                                       write_errno=None)
                    try:
                        with probe.open("xb"):
                            pass
                    except OSError as error:
                        observation["write_errno"] = error.errno
                    else:
                        probe.unlink()
                    permission_observation["directories"].append(observation)
                (case / "permission.json").write_text(
                    json.dumps(permission_observation, indent=2) + "\n")
            if (name == "erofs" and path.startswith("/github/") and
                    request["request_client"] == "native-mise" and
                    "overlay" not in mount_observation):
                # Keep the response pending while a read-only bind of the owned tmpfs covers the
                # private directories mise has made. A read-only remount of the tmpfs itself is
                # refused while a file on it is open for writing; the bind's read-only flag belongs
                # to the bind's own mount, which holds no writer. A path mise opens or renames
                # after this resolves through the bind, while a file it already holds stays writable.
                transition = dict(request_path=path, request_client=request["request_client"],
                                  directories=[])
                mount_observation["overlay"] = transition
                try:
                    assert mounted and os.path.ismount(mount), "the owned tmpfs is not mounted"
                    directories = [directory for directory in mount.rglob("*")
                                   if directory.is_dir()]
                    transition["directories"] = [
                        dict(path=str(directory), write_errno=None) for directory in directories]
                    assert directories, "the native request preceded its private directories"
                    below = {entry["id"] for entry in mounts_at(case, "mounts-before-bind", mount, env)}
                    try:
                        bound = run_command(case, "overlay", [
                            "sudo", "-n", "mount", "--bind", str(mount), str(mount)], env, 10)
                    finally:
                        # Record a bind that took effect even when its command failed or timed
                        # out. The record precedes the remount, so cleanup removes the bind first
                        # whatever the remount does.
                        stack = mounts_at(case, "mounts-after-bind", mount, env)
                        if stack[0]["id"] not in below:
                            transition["mount_id"] = stack[0]["id"]
                    transition.update(bind_exit=bound.returncode, bind_timed_out=bound.timed_out)
                    assert bound.returncode == 0 and not bound.timed_out, bound.stdout
                    assert "mount_id" in transition, f"the bind added no mount at the path: {stack}"
                    remounted = run_command(case, "remount", [
                        "sudo", "-n", "mount", "-o", "remount,bind,ro", str(mount)], env, 10)
                    transition.update(remount_exit=remounted.returncode,
                                      remount_timed_out=remounted.timed_out)
                    stack = transition["mounts"] = mounts_at(case, "mounts-after-remount", mount, env)
                    stat = os.statvfs(mount)
                    transition.update(bytes=stat.f_blocks * stat.f_frsize,
                                      read_only=bool(stat.f_flag & os.ST_RDONLY))
                    for directory, observation in zip(directories, transition["directories"]):
                        probe = directory / "write-probe"
                        try:
                            with probe.open("xb"):
                                pass
                        except OSError as error:
                            observation["write_errno"] = error.errno
                        else:
                            probe.unlink()
                    assert remounted.returncode == 0 and not remounted.timed_out, remounted.stdout
                    assert (stack[0]["id"] == transition["mount_id"] and
                            "ro" in stack[0]["vfs-options"].split(",")), stack
                    assert transition["read_only"], transition
                    assert transition["bytes"] <= 128 * 1024, transition
                    assert all(entry["write_errno"] == errno.EROFS
                               for entry in transition["directories"]), transition
                except Exception as error:
                    transition["error"] = str(error)
                finally:
                    (case / "mount.json").write_text(
                        json.dumps(mount_observation, indent=2) + "\n")
            self.send_response(code)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            try:
                if name in ("partial-write", "full-device"):
                    # Hold the response open until mise has actually written a prefix. This
                    # measures its real temporary target; partial-write then crosses its limit.
                    self.wfile.write(body[:file_limit])
                    self.wfile.flush()
                    deadline = time.monotonic() + 10
                    while time.monotonic() < deadline:
                        for candidate in (case / "cache/invocation-downloads").rglob("*"):
                            # mise can rename or remove a temporary file between this listing
                            # and the reads below; a file gone by then holds no prefix to match.
                            try:
                                written = (candidate.is_file() and candidate.stat().st_size == file_limit
                                           and candidate.read_bytes() == body[:file_limit])
                            except FileNotFoundError:
                                continue
                            if written:
                                request.update(partial_file=str(candidate), partial_bytes=file_limit)
                                break
                        if "partial_bytes" in request:
                            break
                        time.sleep(0.01)
                    (case / "requests.json").write_text(json.dumps(requests, indent=2) + "\n")
                    self.wfile.write(body[file_limit:])
                else:
                    self.wfile.write(body)
            except (BrokenPipeError, ConnectionResetError):
                pass

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Origin)
    server.daemon_threads = False
    thread = threading.Thread(target=server.serve_forever, kwargs=dict(poll_interval=0.01), daemon=True)
    thread.start()
    base = f"http://127.0.0.1:{server.server_port}"
    fixture_row = dict(row, digest=digest, max_time=2)
    manifest = case / "ci-tools.yaml"
    manifest.write_text(yaml.safe_dump(dict(registry="ghcr.io/example/fixture/ci",
                                           tools=[fixture_row])))
    # Baked Aqua metadata and locked URLs require no registry or release-list download.
    # The unknown-failure control omits the URL and must keep the existing fallback.
    (case / "mise.toml").write_text(
        f'[tools]\n"aqua:rhysd/actionlint" = "{row["version"]}"\n'
        '[settings]\nregistry_floating = false\n'
        '[settings.aqua]\nbaked_registry = true\nregistries = []\n')
    locked = (f'[[tools."aqua:rhysd/actionlint"]]\nversion = "{row["version"]}"\n'
              'backend = "aqua:rhysd/actionlint"\n')
    if name != "unknown":
        locked += (f'[tools."aqua:rhysd/actionlint"."platforms.{platform}"]\n'
                   f'checksum = "sha256:{digest}"\nurl = "{row["primary"]}"\n')
    (case / "mise.lock").write_text(locked)
    (case / "runner").mkdir()
    (case / "home").mkdir()
    if name == "local-write":
        downloads = case / "data/downloads"
        downloads.mkdir(parents=True)
        (downloads / "aqua-rhysd-actionlint").write_text("a file blocks directory creation\n")
    device_target = None
    if name == "full-device":
        # Try the ordinary download target before requiring a mount. Current mise may replace
        # or bypass it with its invocation-private temporary download; record which happened.
        device_target = (case / "data/downloads/aqua-rhysd-actionlint" /
                         row["version"] / row["primary"].rsplit("/", 1)[1])
        device_target.parent.mkdir(parents=True)
        device_target.symlink_to("/dev/full")
    env = dict(PATH=f'{bin_dir}:{os.environ["PATH"]}', HOME=str(case / "home"), CI="true",
               TMPDIR=str(case / "runner"), RUNNER_TEMP=str(case / "runner"),
               GITHUB_ACTION_PATH=str(root / ".github/actions/install-mise"),
               TOOL_ROWS=row_name, CI_TOOLS_MANIFEST=str(manifest),
               CI_TOOLS_GITHUB_BASE=base + "/github", CI_TOOLS_GHCR_BASE=base + "/ghcr",
               MISE_DATA_DIR=str(case / "data"), MISE_CACHE_DIR=str(case / "cache"),
               MISE_CONFIG_DIR=str(case / "config"), MISE_STATE_DIR=str(case / "state"),
               MISE_TRUSTED_CONFIG_PATHS=str(case), MISE_YES="1", MISE_COLOR="1",
               MISE_URL_REPLACEMENTS=json.dumps({
                   r"regex:^https://github\.com/": base + "/github/",
                   r"regex:^https://api\.github\.com/": "http://127.0.0.1:9/",
                   r"regex:^https://mise-versions\.jdx\.dev/": base + "/versions/"}),
               http_proxy="http://127.0.0.1:9", https_proxy="http://127.0.0.1:9",
               HTTP_PROXY="http://127.0.0.1:9", HTTPS_PROXY="http://127.0.0.1:9",
               no_proxy="127.0.0.1", NO_PROXY="127.0.0.1")
    lock_before = (case / "mise.lock").read_bytes()
    (case / "mise.lock.before").write_bytes(lock_before)
    (case / "environment.json").write_text(json.dumps(env, indent=2) + "\n")
    mount = None
    mounted = False
    mount_observation = {}
    result = where = None
    copies = primary = []
    command = ["bash", "-x", str(script)]
    if name == "partial-write":
        # Bash's file-size units are KiB; ignoring XFSZ makes mise report the write's errno.
        command = ["bash", "-c",
                   'trap "" XFSZ && ulimit -f "$1" && shift && exec "$@"',
                   "partial-write", str(file_limit // 1024), *command]
    result_path = case / "result.json"
    result_record = dict(command=command, native_command=[mise, "install", "--locked", spec],
                         mise_version=version, sha256=digest, parent_mise_color=env["MISE_COLOR"],
                         file_size_limit=file_limit if name == "partial-write" else None)
    result_path.write_text(json.dumps(result_record, indent=2) + "\n")
    try:
        if name in mount_cases:
            mount = case / "cache/invocation-downloads"
            mount.mkdir(parents=True)
            options = f"size=128k,mode=0700,uid={os.geteuid()},gid={os.getegid()}"
            mount_observation.update(path=str(mount), options=options)
            mounted_result = run_command(case, "mount", [
                "sudo", "-n", "mount", "-t", "tmpfs", "-o", options, "tmpfs", str(mount)],
                env, 10)
            # Check mount state even after a timed-out mount command so finally can undo it.
            mounted = os.path.ismount(mount)
            mount_observation.update(mounted=mounted, mount_exit=mounted_result.returncode,
                                     mount_timed_out=mounted_result.timed_out)
            assert mounted_result.returncode == 0 and mounted, mounted_result.stdout
            stat = os.statvfs(mount)
            mount_observation.update(bytes=stat.f_blocks * stat.f_frsize,
                                     read_only=bool(stat.f_flag & os.ST_RDONLY))
            assert mount_observation["bytes"] <= 128 * 1024, mount_observation
            if name == "erofs":
                assert not mount_observation["read_only"], "the EROFS fixture must start writable"
            (case / "mount.json").write_text(json.dumps(mount_observation, indent=2) + "\n")
        # This trace records the extracted action, including its command-scoped colour setting.
        # The parent remains colour-enabled and contains no real credential.
        with (case / "trace.log").open("w") as trace:
            env["BASH_XTRACEFD"] = str(trace.fileno())
            result = run_command(case, "output", command, env,
                                 12 if name == "full-device" else 45, (trace.fileno(),))
        result_record.update(exit=result.returncode, timed_out=result.timed_out)
        result_path.write_text(json.dumps(result_record, indent=2) + "\n")
    except Exception as error:
        failures.append(f"{name}: {error}")
        (case / "failure.log").write_text(str(error) + "\n")
        print(f"  FAIL: {name}: {error}", flush=True)
    finally:
        env.pop("BASH_XTRACEFD", None)
        try:
            # Join handlers before restoring their faulted directories or owned mount.
            try:
                server.shutdown()
                server.server_close()
                thread.join(timeout=2)
                assert not thread.is_alive(), "the native origin did not stop"
            except Exception as error:
                failures.append(f"{name}: origin cleanup failed: {error}")
            for directory, mode in permission_modes.items():
                if directory.exists():
                    directory.chmod(mode)
            if name == "permission-denied":
                permission_observation["restored"] = all(
                    not directory.exists() or directory.stat().st_mode & 0o7777 == mode
                    for directory, mode in permission_modes.items())
                (case / "permission.json").write_text(
                    json.dumps(permission_observation, indent=2) + "\n")
            # Restore the owned mount before observing installation, including on a failure.
            if mount is not None:
                # Each umount of the path removes its top mount, so the overlay goes first; while it
                # remains, the tmpfs beneath it is left mounted.
                overlay = mount_observation.get("overlay", {})
                if overlay.get("mount_id") is not None:
                    try:
                        stack = mounts_at(case, "mounts-before-overlay-unmount", mount, env)
                        if stack[0]["id"] == overlay["mount_id"]:
                            removed = run_command(case, "overlay-unmount",
                                ["sudo", "-n", "umount", str(mount)], env, 10)
                            overlay.update(unmount_exit=removed.returncode,
                                           unmount_timed_out=removed.timed_out)
                            stack = mounts_at(case, "mounts-after-overlay-unmount", mount, env)
                            if removed.returncode != 0 or any(
                                    entry["id"] == overlay["mount_id"] for entry in stack):
                                failures.append(f"{name}: overlay unmount failed: {removed.stdout}")
                    except Exception as error:
                        overlay["unmount_error"] = str(error)
                        failures.append(f"{name}: overlay unmount failed: {error}")
                    finally:
                        stack = mounts_at(case, "mounts-overlay-cleanup", mount, env)
                        if stack[0]["id"] == overlay["mount_id"]:
                            try:
                                detached = run_command(case, "overlay-detach",
                                    ["sudo", "-n", "umount", "-l", str(mount)], env, 10)
                                overlay.update(detach_exit=detached.returncode,
                                               detach_timed_out=detached.timed_out)
                            except Exception as error:
                                overlay["detach_error"] = str(error)
                            stack = mounts_at(case, "mounts-after-overlay-detach", mount, env)
                        overlay["unmounted"] = all(
                            entry["id"] != overlay["mount_id"] for entry in stack)
                        (case / "mount.json").write_text(
                            json.dumps(mount_observation, indent=2) + "\n")
                        assert overlay["unmounted"], "the overlay remains above the owned tmpfs after cleanup"
                try:
                    mounted = os.path.ismount(mount)
                    if mounted:
                        unmounted = run_command(case, "unmount",
                            ["sudo", "-n", "umount", str(mount)], env, 10)
                        mount_observation.update(unmount_exit=unmounted.returncode,
                                                 unmount_timed_out=unmounted.timed_out)
                        mounted = os.path.ismount(mount)
                        if unmounted.returncode != 0 or mounted:
                            failures.append(f"{name}: normal unmount failed: {unmounted.stdout}")
                except Exception as error:
                    mount_observation["unmount_error"] = str(error)
                    failures.append(f"{name}: normal unmount failed: {error}")
                finally:
                    mounted = os.path.ismount(mount)
                    if mounted:
                        try:
                            detached = run_command(case, "unmount-detach",
                                ["sudo", "-n", "umount", "-l", str(mount)], env, 10)
                            mount_observation.update(detach_exit=detached.returncode,
                                                     detach_timed_out=detached.timed_out)
                        except Exception as error:
                            mount_observation["detach_error"] = str(error)
                        mounted = os.path.ismount(mount)
                    mount_observation["unmounted"] = not mounted
                    (case / "mount.json").write_text(json.dumps(mount_observation, indent=2) + "\n")
                    assert not mounted, "the owned tmpfs remains mounted after cleanup"
            # `where` writes the path to stdout and can warn on stderr for a linked install.
            where = run_command(case, "where", [mise, "where", spec], env, 10,
                                separate_stderr=True)
            lock_after = (case / "mise.lock").read_bytes()
            (case / "mise.lock.after").write_bytes(lock_after)
            installed = None
            if where.returncode == 0:
                installed = Path(where.stdout.strip()) / "actionlint"
            (case / "installed.json").write_text(json.dumps(
                dict(where_exit=where.returncode, path=str(installed) if installed else None,
                     exists=installed.is_file() if installed else False,
                     executable=os.access(installed, os.X_OK) if installed else False,
                     sha256=hashlib.sha256(installed.read_bytes()).hexdigest()
                     if installed and installed.is_file() else None), indent=2) + "\n")
            copies = [r for r in requests if r["path"].startswith("/ghcr/")]
            primary = [r for r in requests if r["path"].startswith("/github/")]
            assert lock_after == lock_before, "the action changed mise.lock"
            assert result is not None, "the native action did not run"
            if name == "erofs":
                transition = mount_observation.get("overlay")
                assert transition and "error" not in transition, mount_observation
                assert mount_observation.get("unmounted"), mount_observation
            if name == "healthy":
                assert len(primary) == 1, requests
                native_agent = primary[0]["user_agent"]
            refused = name in ("checksum", "archive", "local-write", "permission-denied",
                               "partial-write", *mount_cases)
            if name == "full-device":
                enospc_line = f"mise ERROR Failed to install {spec}: No space left on device (os error 28)"
                refused = enospc_line in result.stdout.splitlines()
                device_observation = dict(target=str(device_target),
                    symlink_after=device_target.is_symlink(),
                    target_after=os.readlink(device_target) if device_target.is_symlink() else None,
                    native_enospc=refused, timed_out=result.timed_out,
                    invocation_partial_files=[r["partial_file"] for r in primary if "partial_file" in r])
                (case / "device.json").write_text(json.dumps(device_observation, indent=2) + "\n")
                assert not copies, f"the device probe read the copy: {copies}"
                assert all(r["user_agent"] == native_agent for r in primary), requests
                if not refused:
                    print("  UNAVAILABLE: /dev/full ordinary download-target route produced no "
                          f"native ENOSPC: {json.dumps(device_observation, sort_keys=True)}; "
                          "ENOSPC requires the owned CI tmpfs case", flush=True)
            if name != "full-device" or refused:
                assert not result.timed_out, "the native action exceeded its whole-process deadline"
                assert result.returncode == (1 if refused else 0), result.stdout
            if refused:
                assert where.returncode != 0, "refused bytes left an installed tool"
                assert not copies, f"a refusal read the copy: {copies}"
                assert "\x1b[" not in result.stdout, "the captured native install log is coloured"
                if name == "local-write":
                    assert not requests, f"the local fault reached a source: {requests}"
                else:
                    assert primary and all(r["user_agent"] == native_agent for r in primary), requests
                    if name in ("checksum", "archive"):
                        assert len(primary) == 1, f"the action re-fetched refused bytes: {requests}"
                    if name == "permission-denied":
                        directories = permission_observation["directories"]
                        assert directories and all(
                            entry["write_errno"] == errno.EACCES for entry in directories
                        ), permission_observation
                        assert permission_observation["restored"], permission_observation
                        assert f"mise ERROR Failed to install {spec}: Permission denied (os error 13)" in result.stdout.splitlines(), result.stdout
                    if name in ("permission-denied", "erofs"):
                        helper_fetch_called = any(
                            line.lstrip("+ ").startswith("ci_tools_fetch ")
                            for line in (case / "trace.log").read_text().splitlines())
                        installed_paths = [str(path) for path in
                            (case / "data/installs").rglob("actionlint") if path.is_file()]
                        observation = (permission_observation if name == "permission-denied"
                                       else mount_observation)
                        observation.update(
                            helper_fetch_called=helper_fetch_called, installed_paths=installed_paths,
                            lock_unchanged=lock_after == lock_before, copy_read=bool(copies))
                        observation_file = "permission.json" if name == "permission-denied" else "mount.json"
                        (case / observation_file).write_text(json.dumps(observation, indent=2) + "\n")
                        assert not helper_fetch_called, "the local write failure called ci_tools_fetch"
                        assert not installed_paths, installed_paths
                        assert all(r["request_client"] == "native-mise" for r in requests), requests
                    if name == "partial-write":
                        assert any(r.get("partial_bytes") == file_limit for r in primary), requests
                        assert "\x1b[" in where.stderr, "the parent did not enable native mise colour"
                        assert f"mise ERROR Failed to install {spec}: File too large (os error 27)" in result.stdout.splitlines(), result.stdout
                    if name == "enospc":
                        assert f"mise ERROR Failed to install {spec}: No space left on device (os error 28)" in result.stdout.splitlines(), result.stdout
                if name == "erofs":
                    erofs_line = f"mise ERROR Failed to install {spec}: Read-only file system (os error 30)"
                    assert erofs_line in result.stdout.splitlines(), result.stdout
                    assert len(primary) == 1, requests
                    assert "failed create_dir_all" not in result.stdout, result.stdout
            elif not result.timed_out and result.returncode == 0:
                assert where.returncode == 0, where.stdout
                assert installed.read_bytes() == native, "installed bytes differ from the fixture"
                executed = run_command(case, "execute", [str(installed)], env, 5)
                assert executed.returncode == 0, executed.stdout
                if name == "outage":
                    assert any(r["status"] == 404 and r["path"].startswith("/github/")
                               for r in requests), requests
                    assert any("/blobs/" in r["path"] for r in copies), requests
                else:
                    assert not copies, requests
                if name == "unknown":
                    assert primary and all(r["user_agent"] != native_agent for r in primary), requests
            elif name == "full-device":
                assert where.returncode != 0, "the unsuccessful device probe left an installation"
            if name != "full-device" or refused:
                print(f"  PASS: {name}: action exit={result.returncode}; copy read={bool(copies)}; "
                      f"installed={where.returncode == 0}", flush=True)
            print("  source requests: " + json.dumps(requests, sort_keys=True), flush=True)
        except Exception as error:
            failures.append(f"{name}: {error}")
            (case / "failure.log").write_text(str(error) + "\n")
            print(f"  FAIL: {name}: {error}", flush=True)
        finally:
            if evidence:
                target = Path(evidence) / "mise-action" / name
                target.mkdir(parents=True)
                (target / "tools.sh").write_text(tool_step["run"])
                for path in case.iterdir():
                    if path.is_file():
                        (target / path.name).write_bytes(redact_fixture(path.read_bytes(), credentials))

# ---------------------------------------------------------------- selected tool preparation
#
# The action's own row step reads the `tools` value and chooses this machine's rows. The tool step
# above is then handed what that step wrote to GITHUB_OUTPUT, `tool_rows` and `url_replacements`,
# as the composite action hands them, and runs only where its `if:`, read as GitHub reads it,
# holds. Each case owns fresh mise data, cache, config and state directories and a loopback origin
# with a fixture tarball for each of the six rows, in its release's own layout, whose executable
# prints its row's version and records each call. The lint cases evaluate ci-job-lint.yaml's own
# `tools:` value for both outcomes of its Go-filtered condition, and then start a real
# `mise run check:tool-pins` in this checkout with the lint step's own settings.
sys.dont_write_bytecode = True
sys.path.insert(0, str(root / ".github/scripts"))
from ci_router_outputs import Evaluator, interpolate, runs, text_of  # noqa: E402

row_step = next(step for step in action["runs"]["steps"] if step.get("id") == "row")
row_script = fixtures / "row.sh"
row_script.write_text(row_step["run"])
selected_rows = {item["name"]: item for item in root_manifest["tools"]}
# Where each release tarball keeps its executable: golangci-lint and ShellCheck in a directory of
# their own, the other four at the archive root.
members = {
    "golangci/golangci-lint": lambda archive, version: archive.split(".tar.", 1)[0] + "/golangci-lint",
    "koalaman/shellcheck": lambda archive, version: f"shellcheck-v{version}/shellcheck",
    "rhysd/actionlint": lambda archive, version: "actionlint",
    "open-policy-agent/conftest": lambda archive, version: "conftest",
    "oras-project/oras": lambda archive, version: "oras",
    "santhosh-tekuri/jsonschema": lambda archive, version: "jv",
}
selected = {}
for tool in ("golangci-lint", "shellcheck", "actionlint", "conftest", "oras", "jv"):
    item = selected_rows[tool + suffix]
    address = item["primary"].split("https://github.com/", 1)[1]
    repo = address.split("/releases/", 1)[0]
    archive_name = address.rsplit("/", 1)[1]
    member = members[repo](archive_name, item["version"])
    binary = member.rsplit("/", 1)[-1]
    body = ("#!/bin/sh\nprintf '%s %s\\n' " + shlex.quote(binary) +
            ' "$*" >> "${CI_TOOLS_TEST_CALLS:-/dev/null}"\n'
            "printf '%s\\n' " + shlex.quote(item["version"]) + "\n").encode()
    packed = io.BytesIO()
    with tarfile.open(fileobj=packed, mode="w:xz" if archive_name.endswith(".tar.xz") else "w:gz") as archive:
        info = tarfile.TarInfo(member)
        info.size, info.mode = len(body), 0o755
        archive.addfile(info, io.BytesIO(body))
    payload = packed.getvalue()
    selected[tool] = dict(row=item["name"], repo=repo, version=item["version"], binary=binary,
                          spec=f'aqua:{repo}@{item["version"]}', path="/github/" + address,
                          payload=payload, digest=hashlib.sha256(payload).hexdigest())
selected_manifest = yaml.safe_dump(dict(registry="ghcr.io/example/fixture/ci", tools=[
    selected_rows["mise" + suffix],
    *(dict(selected_rows[fixture["row"]], digest=fixture["digest"], max_time=2)
      for fixture in selected.values())]))
# The six pins the root mise.toml holds, ORAS's among them, locked to the fixtures' checksums.
selected_toml = ("[tools]\n" + "".join(f'"aqua:{fixture["repo"]}" = "{fixture["version"]}"\n'
                                       for fixture in selected.values()) +
                 "[settings]\nregistry_floating = false\n"
                 "[settings.aqua]\nbaked_registry = true\nregistries = []\n")
selected_lock = "".join(
    f'[[tools."aqua:{fixture["repo"]}"]]\nversion = "{fixture["version"]}"\n'
    f'backend = "aqua:{fixture["repo"]}"\n'
    f'[tools."aqua:{fixture["repo"]}"."platforms.{platform}"]\n'
    f'checksum = "sha256:{fixture["digest"]}"\nurl = "{selected_rows[fixture["row"]]["primary"]}"\n'
    for fixture in selected.values())

def selected_origin(case, fault, state, requests, credentials):
    served = {fixture["path"]: fixture for fixture in selected.values()}
    copies = {f"/ghcr/v2/example/fixture/ci/blobs/sha256:{fixture['digest']}": fixture
              for fixture in selected.values()}

    class Origin(http.server.BaseHTTPRequestHandler):
        timeout = 10

        def log_message(self, *_):
            pass

        def answer(self, with_body):
            path = urllib.parse.urlsplit(self.path).path
            code, body = 404, b"not served\n"
            fixture = served.get(path)
            if fixture and fault.get(fixture["row"]) != "outage":
                code, body = 200, (b"not the locked bytes\n" if fault.get(fixture["row"]) == "checksum"
                                   else fixture["payload"])
            elif path == "/ghcr/token":
                code, body = 200, b'{"token":"fixture-anonymous-pull"}'
                credentials.add(json.loads(body)["token"])
            elif path in copies:
                code, body = 200, copies[path]["payload"]
            agent = self.headers.get("User-Agent", "")
            requests.append(dict(phase=state["phase"], method=self.command, path=path, status=code,
                                 request_client="native-mise" if agent.startswith("mise/") else
                                 "helper-curl" if agent.startswith("curl/") else "other",
                                 authorization_present=bool(self.headers.get("Authorization"))))
            (case / "requests.json").write_text(json.dumps(requests, indent=2) + "\n")
            self.send_response(code)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            if with_body:
                try:
                    self.wfile.write(body)
                except (BrokenPipeError, ConnectionResetError):
                    pass

        def do_GET(self):
            self.answer(True)

        def do_HEAD(self):
            self.answer(False)

        do_CONNECT = do_GET

    return Origin

def selected_case(label, tools_value, fault=(), then=None):
    """The row step with this `tools` value, the tool step on its outputs where its `if:` holds,
    then `mise where` of each of the six specs and a run of each installed one through mise."""
    global credentials
    credentials = set()
    case = fixtures / ("selected-" + label)
    case.mkdir()
    for directory in ("runner", "home"):
        (case / directory).mkdir()
    (case / "ci-tools.yaml").write_text(selected_manifest)
    (case / "mise.toml").write_text(selected_toml)
    (case / "mise.lock").write_text(selected_lock)
    state, requests, fault = dict(phase="row"), [], dict(fault)
    server = http.server.ThreadingHTTPServer(
        ("127.0.0.1", 0), selected_origin(case, fault, state, requests, credentials))
    server.daemon_threads = False
    thread = threading.Thread(target=server.serve_forever, kwargs=dict(poll_interval=0.01), daemon=True)
    thread.start()
    base = f"http://127.0.0.1:{server.server_port}"
    env = dict(PATH=f'{bin_dir}:{os.environ["PATH"]}', HOME=str(case / "home"), CI="true",
               TMPDIR=str(case / "runner"), RUNNER_TEMP=str(case / "runner"),
               GITHUB_ACTION_PATH=str(root / ".github/actions/install-mise"),
               CI_TOOLS_MANIFEST=str(case / "ci-tools.yaml"),
               CI_TOOLS_GITHUB_BASE=base + "/github", CI_TOOLS_GHCR_BASE=base + "/ghcr",
               CI_TOOLS_TEST_CALLS=str(case / "calls.log"),
               MISE_DATA_DIR=str(case / "data"), MISE_CACHE_DIR=str(case / "cache"),
               MISE_CONFIG_DIR=str(case / "config"), MISE_STATE_DIR=str(case / "state"),
               MISE_TRUSTED_CONFIG_PATHS=f"{case}:{root}", MISE_YES="1",
               http_proxy="http://127.0.0.1:9", https_proxy="http://127.0.0.1:9",
               HTTP_PROXY="http://127.0.0.1:9", HTTPS_PROXY="http://127.0.0.1:9",
               no_proxy="127.0.0.1", NO_PROXY="127.0.0.1")
    observed = dict(tools=tools_value, fault=fault)
    try:
        output = case / "github-output"
        output.write_text("")
        row = run_command(case, "row", ["bash", str(row_script)],
                          dict(env, TOOLS=tools_value, GITHUB_OUTPUT=str(output)), 15)
        outputs = dict(line.split("=", 1) for line in output.read_text().splitlines())
        tool_if = runs(tool_step, Evaluator({"inputs": {"tools": tools_value}}), "the tool step")
        observed.update(row_exit=row.returncode, row_timed_out=row.timed_out, row_log=row.stdout,
                        outputs=outputs, tool_step_runs=row.returncode == 0 and tool_if)
        if observed["tool_step_runs"]:
            state["phase"] = "tools"
            tool_env = dict(env, TOOL_ROWS=outputs["tool_rows"],
                            MISE_URL_REPLACEMENTS=outputs["url_replacements"])
            with (case / "trace.log").open("w") as trace:
                tool_env["BASH_XTRACEFD"] = str(trace.fileno())
                tools = run_command(case, "tools", ["bash", "-x", str(script)], tool_env, 60,
                                    (trace.fileno(),))
            observed.update(tools_exit=tools.returncode, tools_timed_out=tools.timed_out,
                            tools_log=tools.stdout)
        state["phase"] = "observe"
        offline = dict(env, MISE_OFFLINE="1", MISE_EXEC_AUTO_INSTALL="false")
        observed["installed"], observed["usable"] = {}, {}
        # Where the tool step did not run, the installs directory read below shows that nothing
        # was installed, and mise is asked nothing.
        for tool, fixture in selected.items() if observed["tool_step_runs"] else ():
            where = run_command(case, "where-" + tool, [mise, "where", fixture["spec"]], offline, 10,
                                separate_stderr=True)
            observed["installed"][tool] = where.returncode == 0
            if where.returncode == 0:
                used = run_command(case, "use-" + tool, [mise, "exec", fixture["spec"], "--",
                                   fixture["binary"], "--version"], offline, 10, separate_stderr=True)
                observed["usable"][tool] = used.returncode == 0 and used.stdout.splitlines() == [fixture["version"]]
        observed["installs"] = sorted(path.name for path in (case / "data/installs").iterdir()
                                      if path.is_dir()) if (case / "data/installs").is_dir() else []
        if then:
            then(case, env, base, state, observed)
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=2)
        observed["requests"] = requests
        (case / "observed.json").write_text(json.dumps(observed, indent=2) + "\n")
        if evidence:
            target = Path(evidence) / "mise-action-selected" / label
            target.mkdir(parents=True)
            for path in case.iterdir():
                if path.is_file():
                    (target / path.name).write_bytes(redact_fixture(path.read_bytes(), credentials))
    return observed

def rows_of(tools):
    return " ".join(fixture["row"] for tool, fixture in selected.items() if tool in tools)

def named(requests, fixture):
    return [r for r in requests if fixture["repo"] in r["path"] or fixture["digest"] in r["path"]]

def prepared_exactly(observed, expected):
    """The row step chose these tools' rows, in the table's order, the tool step installed each
    from its primary alone, and no other tool was installed or asked of the origin."""
    assert observed["row_exit"] == 0 and not observed["row_timed_out"], observed["row_log"]
    assert observed["outputs"]["tool_rows"] == rows_of(expected), observed["outputs"]
    assert observed.get("tools_exit") == 0 and not observed["tools_timed_out"], observed.get("tools_log")
    assert observed["installed"] == {tool: tool in expected for tool in selected}, observed["installed"]
    assert observed["usable"] == {tool: True for tool in expected}, observed["usable"]
    prepared = [r for r in observed["requests"] if r["phase"] == "tools"]
    for tool, fixture in selected.items():
        asked = named(prepared, fixture)
        if tool in expected:
            assert asked and all((r["path"], r["status"], r["request_client"]) ==
                                 (fixture["path"], 200, "native-mise") for r in asked), asked
            assert sum(r["method"] == "GET" for r in asked) == 1, asked
        else:
            assert not asked, f"{tool} was asked of the origin: {asked}"
    assert not [r for r in prepared if r["path"].startswith("/ghcr/")], prepared
    assert not [r for r in observed["requests"] if r["phase"] in ("row", "observe")], observed["requests"]

lint_steps = yaml.safe_load((root / ".github/workflows/ci-job-lint.yaml").read_text())["jobs"]["lint"]["steps"]
lint_tools = next(step for step in lint_steps if step.get("uses") == "./.github/actions/install-mise")["with"]["tools"]
# The lint step's own settings, those its file writes as literal text.
lint_env = {str(key): str(value) for key, value in
            next(step for step in lint_steps if step.get("name") == "Run the lint tasks")["env"].items()
            if "${{" not in str(value)}
# What ci:lint's tasks run, and what ci:lint-go's adds, under the Go-filtered condition.
lint_runs = {"shellcheck", "actionlint", "conftest", "jv"}
expected_lint = {True: lint_runs | {"golangci-lint"}, False: lint_runs}

def lint_startup(control):
    """`mise run check:tool-pins` in this checkout, on the mise state the case prepared, with the
    lint step's settings, every https request of mise sent to the case's origin, and a recording
    `oras` first on PATH; with `control`, the same run under mise's default auto-install too, and
    an `oras` run in that environment, which the recording one answers."""
    def then(case, env, base, state, observed):
        sentinel = case / "path-sentinel"
        sentinel.mkdir()
        (sentinel / "oras").write_text("#!/bin/sh\nprintf 'oras-on-path %s\\n' \"$*\" >> \"$CI_TOOLS_TEST_CALLS\"\n")
        (sentinel / "oras").chmod(0o755)
        startup_env = dict(env)
        startup_env.update(lint_env, PATH=f"{sentinel}:{env['PATH']}",
                           MISE_URL_REPLACEMENTS=json.dumps({r"regex:^https://": base + "/"}),
                           HTTP_PROXY=base, HTTPS_PROXY=base, ALL_PROXY=base,
                           http_proxy=base, https_proxy=base, all_proxy=base)
        checkout = {name: (root / name).read_bytes() for name in ("mise.toml", "mise.lock")}
        calls = case / "calls.log"
        unprepared = [fixture for tool, fixture in selected.items() if not observed["installed"][tool]]

        def started(label, command, run_env):
            state["phase"] = label
            before = calls.read_text() if calls.exists() else ""
            ran = run_command(case, label, command, run_env, 60, separate_stderr=True, cwd=root)
            after = calls.read_text() if calls.exists() else ""
            where = run_command(case, label + "-where-oras", [mise, "where", selected["oras"]["spec"]],
                                dict(env, MISE_OFFLINE="1"), 10, separate_stderr=True)
            return dict(exit=ran.returncode, timed_out=ran.timed_out, stdout=ran.stdout, stderr=ran.stderr,
                        calls=after[len(before):].splitlines(), oras_where_exit=where.returncode,
                        words_on_unprepared=[line for line in (ran.stdout + ran.stderr).splitlines()
                                             if any(fixture["repo"] in line for fixture in unprepared)])

        observed["startup"] = started("startup", [mise, "run", "check:tool-pins"], startup_env)
        if control:
            auto = {key: value for key, value in startup_env.items() if key != "MISE_TASK_RUN_AUTO_INSTALL"}
            observed["control_auto_install"] = started("control-auto-install",
                                                       [mise, "run", "check:tool-pins"], auto)
            observed["control_execute"] = started("control-execute", [mise, "exec", "--", "oras", "version"],
                                                  dict(startup_env, MISE_EXEC_AUTO_INSTALL="false"))
        observed["checkout_unchanged"] = all((root / name).read_bytes() == data for name, data in checkout.items())
        observed["installs_after"] = sorted(path.name for path in (case / "data/installs").iterdir()
                                            if path.is_dir())
    return then

def selected_result(label, check):
    try:
        print(f"  PASS: selected {label}: {check()}", flush=True)
    except Exception as error:
        failures.append(f"selected {label}: {error}")
        print(f"  FAIL: selected {label}: {error}", flush=True)

print("case: install-mise's row step chooses the tools of a `tools` list, and lint prepares only its own", flush=True)
lint_values = {}

def lint_expression():
    for changes_result in ("success", "failure"):
        for go_notices in ("true", "false"):
            inputs = {"changes-result": changes_result, "go_notices": go_notices}
            value = text_of(interpolate(lint_tools, Evaluator({"inputs": inputs})))
            lint_values.setdefault(changes_result != "success" or go_notices == "true", set()).add(value)
    # Each outcome of the condition gives one value, whatever input gave it, and the two differ.
    assert sorted(lint_values) == [False, True] and all(len(v) == 1 for v in lint_values.values()), lint_values
    assert lint_values[True] != lint_values[False], f"the lint job's tools value ignores its condition: {lint_values}"
    return "; ".join(f"Go-filtered condition {outcome}: tools={next(iter(lint_values[outcome]))!r}"
                     for outcome in (True, False))

selected_result("lint tools expression", lint_expression)

def lint_case(go_filtered):
    def check():
        value = next(iter(lint_values[go_filtered]))
        observed = selected_case("lint-go" if go_filtered else "lint", value,
                                 then=lint_startup(control=not go_filtered))
        prepared_exactly(observed, expected_lint[go_filtered])
        oras = selected["oras"]
        startup = observed["startup"]
        assert not startup["timed_out"] and startup["exit"] == 0, (
            "`mise run check:tool-pins` did not exit 0 on the prepared state: " + startup["stdout"] + startup["stderr"])
        assert not [r for r in observed["requests"] if r["phase"] == "startup"], observed["requests"]
        assert startup["calls"] and all(line.startswith("conftest ") for line in startup["calls"]), startup["calls"]
        assert startup["oras_where_exit"] != 0 and "aqua-" + oras["repo"].replace("/", "-") not in observed["installs_after"], observed
        assert observed["checkout_unchanged"], "the lint startup changed the checkout's mise.toml or mise.lock"
        controls = ""
        if not go_filtered:
            auto = observed["control_auto_install"]
            asked = named([r for r in observed["requests"] if r["phase"] == "control-auto-install"], oras)
            assert asked and auto["exit"] != 0 and auto["oras_where_exit"] != 0, (asked, auto)
            executed = observed["control_execute"]
            assert "oras-on-path version" in executed["calls"], executed
            controls = (f"; controls: default auto-install asked the origin for {asked[0]['path']} and exited "
                        f"{auto['exit']}, and an `oras` run in that environment reached the recording one, "
                        f"mise saying: {executed['words_on_unprepared'] or 'nothing'}")
        return (f"rows={observed['outputs']['tool_rows']!r}, each installed from its primary and run at its pin, "
                f"ORAS neither asked of the origin nor installed; `mise run check:tool-pins` exited 0 with no "
                f"request, ran the prepared conftest {len(startup['calls'])} times and no oras, and mise's words "
                f"on the unprepared pins: {startup['words_on_unprepared'] or 'none'}" + controls)
    return check

selected_result("lint, Go-filtered condition true", lint_case(True))
selected_result("lint, Go-filtered condition false", lint_case(False))

def rows_case():
    observed = selected_case("rows", "rows")
    prepared_exactly(observed, set(selected))
    return f"rows={observed['outputs']['tool_rows']!r}: all six installed, ORAS asked of the origin"

selected_result("rows, the control that sees ORAS", rows_case)

def repeated_case():
    observed = selected_case("repeated", "jv shellcheck\tjv\n  jv ")
    prepared_exactly(observed, {"shellcheck", "jv"})
    return f"rows={observed['outputs']['tool_rows']!r}: each named tool once, in the table's order"

selected_result("repeated names", repeated_case)

def none_case():
    observed = selected_case("none", "none")
    assert observed["row_exit"] == 0 and observed["outputs"]["tool_rows"] == "", observed
    assert not observed["tool_step_runs"], observed
    assert not observed["requests"] and not observed["installs"], observed
    return "no tool row, the tool step's if: false, nothing installed or asked"

selected_result("none", none_case)

# Each refusal is a named diagnostic of the action, and a refused word is named in it; the
# diagnostic's wording is the action's own. The empty and blank values name no word.
for label, value, token in (
        ("unknown", "jv helm", "helm"),
        ("locked", "locked", "locked"),
        ("empty", "", None),
        ("blank", " \t\n ", None),
        ("rows-and-name", "rows jv", "rows"),
        ("name-and-none", "jv none", "none"),
        ("version", "jv@6", "jv@6"),
        ("flag", "--force", "--force"),
        ("assignment", "shellcheck=0.10", "shellcheck=0.10")):
    def refused(label=label, value=value, token=token):
        observed = selected_case("refused-" + label, value)
        assert observed["row_exit"] == 1 and not observed["row_timed_out"], observed
        diagnostics = [line[len("::error::install-mise:"):] for line in observed["row_log"].splitlines()
                       if line.startswith("::error::install-mise:")]
        assert diagnostics and all(text.strip() for text in diagnostics), observed["row_log"]
        if token is not None:
            # A word of a diagnostic, its quotes and punctuation aside.
            named_words = {word for text in diagnostics
                           for word in text.translate(str.maketrans("'\",;:()", "       ")).split()}
            assert token in named_words, diagnostics
        assert observed["outputs"] == {} and not observed["tool_step_runs"] and "tools_exit" not in observed, observed
        assert not observed["requests"] and not observed["installs"], observed
        return f"tools={value!r}: the row step refused before any output, install or request"
    selected_result("refusal " + label, refused)

def outage_case():
    value = next(iter(lint_values[False]))
    jv = selected["jv"]
    observed = selected_case("outage", value, fault={jv["row"]: "outage"})
    assert observed.get("tools_exit") == 0, observed.get("tools_log")
    assert observed["installed"] == {tool: tool in lint_runs for tool in selected}, observed["installed"]
    assert observed["usable"] == {tool: True for tool in lint_runs}, observed["usable"]
    asked = named(observed["requests"], jv)
    assert any(r["path"] == jv["path"] and r["status"] == 404 and r["request_client"] == "native-mise" for r in asked), asked
    assert any(r["path"].endswith(jv["digest"]) and r["status"] == 200 and r["request_client"] == "helper-curl"
               for r in asked), asked
    assert not named(observed["requests"], selected["oras"]), observed["requests"]
    trace = (fixtures / "selected-outage/trace.log").read_text().splitlines()
    assert any(line.lstrip("+ ").startswith("ci_tools_fetch " + jv["row"]) for line in trace), "no ci_tools_fetch of jv"
    return f"{jv['row']}'s primary refused, ci_tools_fetch read its copy, and mise runs it at its pin"

selected_result("fallback through the origin's fault", outage_case)

def checksum_case():
    value = next(iter(lint_values[False]))
    conftest = selected["conftest"]
    observed = selected_case("checksum", value, fault={conftest["row"]: "checksum"})
    assert observed.get("tools_exit") == 1, observed.get("tools_log")
    assert f"install-mise: {conftest['row']}: mise refused the bytes" in observed["tools_log"], observed["tools_log"]
    assert not [r for r in observed["requests"] if r["path"].startswith("/ghcr/")], observed["requests"]
    # The loop stops at the refused row: jv comes after Conftest and is never asked for.
    assert observed["installed"] == {tool: tool in ("shellcheck", "actionlint") for tool in selected}, observed["installed"]
    assert not named(observed["requests"], selected["jv"]), observed["requests"]
    assert not named(observed["requests"], selected["oras"]), observed["requests"]
    return f"{conftest['row']}'s bytes refused, no copy read, and the loop stopped there"

selected_result("checksum refusal", checksum_case)

# Model footprint fixtures exercise the actual readback/record boundary, not release installs.
# Successful record must validate Conftest before append; all other modes keep direct readback.
case = fixtures / "model-prerequisite-readback"
case.mkdir()
(case / ".github").mkdir()
(case / "runner/ci-tools-proof").mkdir(parents=True)
model_rows = {item["name"]: item.copy() for item in root_manifest["tools"]}
qname, ename, cname, jname = [tool + suffix for tool in
                             ("quint", "quint-evaluator", "conftest", "temurin-jre")]
tools = case / "tools"
qversion, eversion = model_rows[qname]["version"], model_rows[ename]["version"]
quint = tools / ("quint-" + qversion) / "quint"
evaluator = tools / "quint-home" / ("rust-evaluator-v" + eversion) / "quint_evaluator"
quint.parent.mkdir(parents=True)
evaluator.parent.mkdir(parents=True)
quint.write_text("#!/bin/sh\nprintf '%s\\n' " + shlex.quote(qversion) + "\n")
evaluator.write_text("#!/bin/sh\nexit 0\n")
for executable in (quint, evaluator):
    executable.chmod(0o755)
prerequisite_bytes = b"#!/bin/sh\nexit 0\n"
model_payloads = {}
for name, member, body in ((ename, "quint_evaluator", evaluator.read_bytes()),
                           (cname, "conftest", prerequisite_bytes)):
    packed = io.BytesIO()
    with tarfile.open(fileobj=packed, mode="w:gz") as archive:
        info = tarfile.TarInfo(member)
        info.mode, info.size = 0o755, len(body)
        archive.addfile(info, io.BytesIO(body))
    model_payloads[name] = packed.getvalue()
    model_rows[name]["digest"] = hashlib.sha256(packed.getvalue()).hexdigest()
model_rows[qname]["digest"] = hashlib.sha256(quint.read_bytes()).hexdigest()
for name, executable in ((qname, quint), (ename, evaluator)):
    (executable.parent / (".ci-tools-" + name)).write_text(model_rows[name]["digest"] + "\n")
model_manifest = case / ".github/ci-tools.yaml"
model_manifest.write_text(yaml.safe_dump(dict(registry=root_manifest["registry"],
    tools=[model_rows[name] for name in (qname, ename, cname, jname, "apalache")])))
shutil.copyfile(root / "mise.lock", case / "mise.lock")
env = dict(os.environ, CI_TOOLS_MANIFEST=str(model_manifest), RUNNER_TEMP=str(case / "runner"),
           QUINT=str(quint), QUINT_VERSION=qversion, QUINT_HOME=str(tools / "quint-home"),
           QUINT_EVALUATOR_VERSION=eversion, PATH=str(quint.parent) + ":" + os.environ["PATH"])
proof = root / ".github/scripts/ci-tools-proof.sh"
prerequisite = case / "runner/model-tools-prerequisites" / (cname + "-" + model_rows[cname]["digest"])
prerequisite.parent.mkdir()
try:
    for name, body in model_payloads.items():
        result = run_command(case, "payload-" + name, ["bash", str(proof), "payload-path", name], env, 5)
        assert result.returncode == 0, result.stdout
        archive_path = Path(result.stdout.strip())
        archive_path.parent.mkdir(parents=True, exist_ok=True)
        archive_path.write_bytes(body)
    for mode, corrupt in (("", False), ("success", False), ("", True), ("success", True),
                          ("failure", True), ("skipped", True), ("cancelled", True), ("invalid", True)):
        record_dir = case / "runner/ci-tools-proof"
        for filename in ("record.mark", "installs.log"):
            (record_dir / filename).unlink(missing_ok=True)
        (record_dir / "origin.log").write_text("".join(
            f"GET /ghcr/v2/fixture/blobs/sha256:{model_rows[name]['digest']} row={name} corrupt=no status=200 bytes=1\n"
            for name in (qname, ename, cname)))
        prerequisite.write_bytes(prerequisite_bytes + (b"corrupt\n" if corrupt else b""))
        prerequisite.chmod(0o755)
        command = ["bash", str(proof), "model-tools", str(tools)]
        if mode:
            command.extend(("--outcome", mode, "--expect-source", "ghcr-mirror"))
        label = "model-" + (mode or "ordinary") + ("-corrupt" if corrupt else "-healthy")
        result = run_command(case, label, command, env, 15)
        records = record_dir / "installs.log"
        if corrupt:
            assert result.returncode != 0 and "is not the conftest of the archive" in result.stdout, result.stdout
            assert not records.exists(), "corrupt prerequisite wrote a successful record"
        else:
            assert result.returncode == 0, result.stdout
            assert records.exists() == (mode == "success"), result.stdout
        print(f"  PASS: {label}: exit={result.returncode}; success records={records.exists()}", flush=True)
except Exception as error:
    failures.append(f"model-prerequisite-readback: {error}")
    print(f"  FAIL: model-prerequisite-readback: {error}", flush=True)
finally:
    if evidence:
        target = Path(evidence) / "model-prerequisite-readback"
        target.mkdir(parents=True)
        for path in case.iterdir():
            if path.is_file():
                shutil.copyfile(path, target / path.name)

# Observe owned installed fixtures through the real pinned mise interface. Default auto-install
# is deliberately enabled, so offline mode or a prepared PATH cannot hide an accidental repair.
case = fixtures / "installed-observer"
case.mkdir()
(case / ".github/scripts").mkdir(parents=True)
(case / ".github/actions").symlink_to(root / ".github/actions", target_is_directory=True)
for filename in ("ci-tools-proof.sh", "ci-tools.sh", "tool-fallback-installed-versions.sh",
                 "tool-fallback-final-state.sh", "release-push.sh"):
    (case / ".github/scripts" / filename).symlink_to(root / ".github/scripts" / filename)
document = copy.deepcopy(root_manifest)
rows = {item["name"]: item for item in document["tools"]}
home = case / "home"
commands = home / ".local/bin"
commands.mkdir(parents=True)
(home / ".bun/bin").mkdir(parents=True)
(case / "runner/ci-tools-proof").mkdir(parents=True)
omp_pin = (root / ".omp-pin").read_text()
(case / ".omp-pin").write_text(omp_pin)
linked = {}
# jv is the real one install-mise prepared for this machine's jv row, found by mise's offline,
# installed-only lookup of that row's spec.
jv_where = run_command(case, "where-jv", [mise, "where", selected["jv"]["spec"]],
                       dict(os.environ, MISE_OFFLINE="1"), 10, separate_stderr=True)
prepared_jv = Path(jv_where.stdout.strip()) / "jv"
if jv_where.returncode != 0 or not os.access(prepared_jv, os.X_OK):
    raise SystemExit(f"FAIL: mise's installed lookup found no jv for the {selected['jv']['row']} row's spec "
                     f"'{selected['jv']['spec']}' ({jv_where.stderr.strip() or 'no jv at ' + str(prepared_jv)}); "
                     "CI prepares it through .github/actions/install-mise with `tools: rows`")
for tool in ("crane", "changie", "gotestsum", "jj", "elan", "helm", "pulumi", "omp",
             "golangci-lint", "shellcheck", "actionlint", "conftest", "oras", "jv"):
    name = {"helm": "helm", "pulumi": "pulumi-cli"}.get(tool, tool + suffix)
    version_text = omp_pin.strip().rsplit("@", 1)[1] if tool == "omp" else rows[name]["version"]
    directory = case / "prepared" / tool
    directory.mkdir(parents=True)
    executable = directory / tool
    if tool == "jv":
        shutil.copyfile(prepared_jv, executable)
    else:
        prefix = {"shellcheck": "version: ", "conftest": "Conftest: ", "oras": "Version: "}.get(tool, "")
        executable.write_text("#!/bin/sh\nprintf '%s\\n' " + shlex.quote(prefix + version_text) +
            '\ncase " ${OBSERVER_FAIL_TOOLS:-} " in\n  *" ' + tool + ' "*) echo ' +
            shlex.quote(f"{tool} printed {version_text} then exited 7") + ' >&2; exit 7 ;;\nesac\n')
    executable.chmod(0o755)
    (commands / tool).symlink_to(executable)
    linked[tool] = executable
jj_digest = hashlib.sha256(linked["jj"].read_bytes()).hexdigest()
rows["jj" + suffix]["digest"] = jj_digest
rows["jj"]["digest"] = jj_digest
(case / ".github/ci-tools.yaml").write_text(yaml.safe_dump(document))
shutil.copyfile(root / "mise.lock", case / "mise.lock")
(case / "mise.toml").write_text((root / "mise.toml").read_text() +
    "\n[settings.aqua]\nbaked_registry = true\nregistries = []\n")
observer_requests = []
class ObserverOrigin(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass
    def do_GET(self):
        observer_requests.append(self.path)
        self.send_response(404)
        self.end_headers()
    do_CONNECT = do_GET
observer_origin = http.server.ThreadingHTTPServer(("127.0.0.1", 0), ObserverOrigin)
observer_thread = threading.Thread(target=observer_origin.serve_forever, daemon=True)
observer_thread.start()
observer_base = f"http://127.0.0.1:{observer_origin.server_port}"
env = {key: value for key, value in os.environ.items() if not key.startswith("MISE_")}
env.update(HOME=str(home), PATH=str(commands) + ":" + os.environ["PATH"],
           RUNNER_TEMP=str(case / "runner"), TMPDIR=str(case / "runner"),
           CI_TOOLS_MANIFEST=str(case / ".github/ci-tools.yaml"),
           MISE_DATA_DIR=str(case / "data"), MISE_CACHE_DIR=str(case / "cache"),
           MISE_CONFIG_DIR=str(case / "config"), MISE_STATE_DIR=str(case / "state"),
           MISE_TRUSTED_CONFIG_PATHS=str(case), MISE_YES="1", MISE_COLOR="0", MISE_LOCKED="1",
           MISE_AUTO_INSTALL="1", MISE_EXEC_AUTO_INSTALL="1",
           MISE_URL_REPLACEMENTS=json.dumps({r"regex:^https://": observer_base + "/"}),
           HTTP_PROXY=observer_base, HTTPS_PROXY=observer_base, ALL_PROXY=observer_base,
           http_proxy=observer_base, https_proxy=observer_base, all_proxy=observer_base,
           NO_PROXY="127.0.0.1", no_proxy="127.0.0.1")
env["LEGION_TEST_OMP"] = str(linked["omp"])
try:
    for tool in ("golangci-lint", "shellcheck", "actionlint", "conftest", "oras", "jv"):
        result = run_command(case, "link-" + tool, [mise, "link", "--force", selected[tool]["spec"],
                             str(linked[tool].parent)], env, 10)
        assert result.returncode == 0, result.stdout
    (case / "setup-requests.json").write_text(json.dumps(observer_requests, indent=2) + "\n")
    observer_requests.clear()
    observer = case / ".github/scripts/tool-fallback-installed-versions.sh"
    final_state = case / ".github/scripts/tool-fallback-final-state.sh"
    inventory = run_command(case, "observer-inventory", [str(proof), "inventory"], env, 15)
    assert inventory.returncode == 0, inventory.stdout
    records = case / "runner/ci-tools-proof/installs.log"
    record_mark = records.with_name("record.mark")
    origin_log = records.with_name("origin.log")
    for tool in ("crane", "changie", "gotestsum", "elan", "helm", "pulumi", "omp",
                 "golangci-lint", "shellcheck", "actionlint", "conftest", "oras"):
        if arm and tool in ("helm", "pulumi", "omp"):
            continue  # These callers install only on x86-64.
        mise_row = tool in selected
        caller = ".github/actions/install-mise:rows" if mise_row else ".github/actions/install-" + tool
        row = {"helm": "helm", "pulumi": "pulumi-cli", "omp": "no_second_source:omp"}.get(tool, tool + suffix)
        assert f"row={row} arch={os.uname().machine} caller={caller}" in inventory.stdout.splitlines(), row
        records.unlink(missing_ok=True)
        record_mark.unlink(missing_ok=True)
        if tool == "omp":
            for filename, value in (("source-fault-row", row), ("source-fault-mode", "observe"),
                                    ("source-fault-hit", "observed " + row)):
                records.with_name(filename).write_text(value + "\n")
        else:
            origin_log.write_text("GET /github/" + rows[row]["primary"].split("https://github.com/", 1)[1] +
                                  f" row={row} corrupt=no status=200 bytes=1\n")
        command = ["bash", str(observer), caller, "success", "github-release"] + ([row] if mise_row else [])
        failed = run_command(case, "observe-version-failure-" + tool, command,
                             dict(env, OBSERVER_FAIL_TOOLS=tool), 15)
        assert failed.returncode == 7, failed.stdout
        assert "then exited 7" in failed.stdout, failed.stdout
        assert not records.exists(), f"{tool}'s failed version command wrote a successful record"
        healthy = run_command(case, "observe-healthy-" + tool, command, env, 15)
        assert healthy.returncode == 0, healthy.stdout
        assert "source=github-release exit=0" in healthy.stdout, healthy.stdout
        assert records.exists(), f"{tool}'s healthy reading wrote no successful record"
        print(f"  PASS: installed-observer {tool}: pinned text with exit 7 refused without a record; "
              "healthy reading recorded", flush=True)
    final = run_command(case, "final-healthy", ["bash", str(final_state)], env, 20)
    assert final.returncode == 0, final.stdout
    dangling = home / ".bun/bin/bunx"
    dangling.symlink_to("missing-bun")
    refused = run_command(case, "final-dangling", ["bash", str(final_state)], env, 20)
    assert refused.returncode != 0 and str(dangling) + " is still here" in refused.stdout, refused.stdout
    refused_bun = home / ".bun/bin/bun"
    refused_bun.symlink_to("missing-bun")
    failed_tools = ("crane", "changie", "gotestsum", "jj", "helm", "golangci-lint",
                    "shellcheck", "actionlint", "conftest", "oras")
    multiple = run_command(case, "final-version-failures", ["bash", str(final_state)],
                           dict(env, OBSERVER_FAIL_TOOLS=" ".join(failed_tools)), 20)
    assert multiple.returncode == 1, multiple.stdout
    for tool in failed_tools:
        assert f"{tool} printed " in multiple.stdout, multiple.stdout
    assert ("::error:: " + " ".join(failed_tools) + f" {refused_bun} {dangling} is not the required final state"
            in multiple.stdout), multiple.stdout
    for path in (refused_bun, dangling):
        assert str(path) + " is still here" in multiple.stdout, multiple.stdout
    assert "the installed tools pass their final readings" not in multiple.stdout, multiple.stdout
    print("  PASS: final-state collects ten failed version commands and both refused Bun paths "
          "before its failure summary", flush=True)
    refused_bun.unlink()
    dangling.unlink()
    # Remove only this fixture's prepared directory; mise's registration now has no executable.
    linked["actionlint"].unlink()
    linked["actionlint"].parent.rmdir()
    before = records.read_bytes()
    missing = run_command(case, "observe-missing",
        ["bash", str(observer), ".github/actions/install-mise:rows", "success",
         "github-release", "actionlint" + suffix], env, 15)
    assert missing.returncode != 0, missing.stdout
    assert records.read_bytes() == before, "a missing tool wrote a successful record"
    missing_final = run_command(case, "final-missing", ["bash", str(final_state)], env, 20)
    assert missing_final.returncode != 0, missing_final.stdout
    assert not linked["actionlint"].exists(), "the observer repaired the missing tool"
    assert not observer_requests, observer_requests
    print("  PASS: real mise installed-only observers: healthy linked tools, failed version executions, "
          "dangling bunx refusal, missing-tool refusal, no download and no new success record", flush=True)
except Exception as error:
    failures.append(f"installed-observer: {error}")
    print(f"  FAIL: installed-observer: {error}", flush=True)
finally:
    observer_origin.shutdown()
    observer_thread.join()
    observer_origin.server_close()
    (case / "requests.json").write_text(json.dumps(observer_requests, indent=2) + "\n")
    if evidence:
        target = Path(evidence) / "installed-observer"
        target.mkdir(parents=True)
        for path in case.iterdir():
            if path.is_file():
                shutil.copyfile(path, target / path.name)

if failures:
    raise SystemExit("FAIL: native mise action cases:\n" + "\n".join(failures))
PY
check "the native aqua action refusal, fallback and selected-preparation cases pass" "$(is "$status" 0)"

summary "ci-tools-proof.sh installation reports, native mise action boundaries, install-mise's selected preparation, seed-mise-jj, registry refusals and roundtrip arguments $registry_summary"
