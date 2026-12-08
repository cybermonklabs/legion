#!/usr/bin/env bash
# Exercises the rig's existing reports and the real registry matrix when a prepared
# Distribution v3.0.0 executable is supplied in CI_TOOLS_PROOF_REGISTRY_BINARY.
# Without that variable only the named before-merge registry case is skipped; a supplied
# missing, empty or wrong binary fails. CI's test job supplies none and proves no registry run.
# The roundtrip argument cases use a local copier stand-in, not a credentialed GHCR write.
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
check "installs no model row without Java but Quint and its evaluator" \
  "$(is "$(grep -E "caller=$model\$" <<<"$inventory" | grep -vE '^row=quint(-evaluator)?(-aarch64)? ' || true)" "")"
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
single_record() {
  status=0
  out=$(RUNNER_TEMP="$single" CI_TOOLS_MANIFEST="$single_manifest" "$rig" record \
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
status=0
PATH="$pairing/bin:$PATH" bash "$pairing/.github/actions/install-model-tools/install.sh" "$pairing/tools" \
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

summary "ci-tools-proof.sh installation reports, seed-mise-jj, registry refusals and roundtrip arguments $registry_summary"
