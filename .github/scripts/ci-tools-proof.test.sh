#!/usr/bin/env bash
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
# (records 18 to 20 of its listing). THOSE 63 s ARE A READING OF THE 60 s LADDER that job ran
# under. Since dispatch://INFRA-1545 raised `--retry-max-time` to 300 s the same case reads
# 127 s, and the window it is held to moved with it, so the records below are re-derived from
# this tree's own listing rather than carried: job 130686006739 (`tool-fallback`, success, head
# 974a67db6338) reads `github.com: full, curl exit 22, 127s` beside honest ghcr.io fetches of
# 1 s and 0 s. A case here that kept 63 s would now take the under-floor arm of the window
# chain and prove the opposite of what it says. That case also makes a fourth fetch now: the
# blob request to ghcr.io follows no redirect, since it carries the pull token, so the store
# ghcr.io's 307 points at, pkg-containers.githubusercontent.com, is read in a call of its own
# (ci-tools-proof.sh's LADDER_RECORDS says where). This log writes the kept case's seconds
# re-derived to that 127 s, keeps the token request at 0 s, writes the blob that read 1 s as
# the blob request at 0 s and the store's read at 1 s, and puts the other
# 62 in three shapes that no refusal of the verb reads: 18 refusals of the faulted release host,
# 11 refusals of the dead address and 33 fetches that served the bytes. Each record carries the
# answer such a fetch ends on: the fault proxy's 504 for the faulted release host, none for the
# dead address, which answers nothing, the 307 of the blob request, which follows no redirect,
# and 200 for every other fetch that served the bytes. That listing mixes its hosts in another
# order; the verb reads no order. Every case below is built from this one log.
legitimate_log() {
  repeat 18 "seconds=0 decision=shortened host=github.com exit=22 answer=504 full-ladder=none"
  printf '%s\n' \
    "seconds=127 decision=full host=github.com exit=22 answer=504 full-ladder=crane-head" \
    "seconds=0 decision=full host=ghcr.io exit=0 answer=200 full-ladder=crane-head" \
    "seconds=0 decision=full host=ghcr.io exit=0 answer=307 full-ladder=crane-head" \
    "seconds=1 decision=full host=pkg-containers.githubusercontent.com exit=0 answer=200 full-ladder=crane-head"
  repeat 11 "seconds=0 decision=shortened host=127.0.0.1 exit=7 answer=none full-ladder=none"
  repeat 33 "seconds=1 decision=full host=registry.npmjs.org exit=0 answer=200 full-ladder=none"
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
fifth="seconds=0 decision=full host=ghcr.io exit=0 answer=200 full-ladder=crane-head"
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
run_report "$(repeat 65 "seconds=127 decision=full host=github.com exit=22 answer=504 full-ladder=crane-head")"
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
# above with one field changed, 10 s in place of that 127 s, so it takes that chain's under-floor arm,
# and written as a further `elif` the verb would then say nothing of its 65 records at all.
# That rewrite is what the two assertions below on the count refusal and on the number of
# refusals redden for.
run_report "$(repeat 65 "seconds=10 decision=full host=github.com exit=22 answer=504 full-ladder=crane-head")"
check "exits 1" "$(is "$status" 1)"
check "the under-floor refusal speaks" \
  "$(contains "$out" "measured 10 s, under the floor of 109 s, so it stopped driving the real ladder")"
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

echo "case: a shortened fetch that exited 0 on an answer of 400 or above refuses nothing"
# The fetch helper hands curl no `--fail`, so curl exits 0 on the 504 the fault proxy answers
# for a host this job faults, and such a fetch served nothing. These four are the fetches of the
# faulted local registry that run 47511975272's tool-fallback job read as served the bytes; the
# 400 beside them holds the rule at 400 itself.
run_report "$log"$'\n'"$(repeat 4 "seconds=0 decision=shortened host=127.0.0.1 exit=0 answer=504 full-ladder=none")"$'\n'"seconds=0 decision=shortened host=github.com exit=0 answer=400 full-ladder=none"
check "exits 0" "$(is "$status" 0)"
check "prints each fetch with its answer beside curl's exit" \
  "$(contains "$out" "127.0.0.1: shortened, curl exit 0, answer 504, 0s, full-ladder none")"
check "prints the closing sentence" "$(contains "$out" "$closing")"
check "no refusal speaks" "$(is "$(error_count "$out")" 0)"

echo "case: a shortened fetch that exited 0 on an answer below 400 is refused as served"
# The 399 holds the rule at the last answer below 400.
run_report "$log"$'\n'"seconds=0 decision=shortened host=127.0.0.1 exit=0 answer=200 full-ladder=none"$'\n'"seconds=0 decision=shortened host=github.com exit=0 answer=399 full-ladder=none"
check "exits 1" "$(is "$status" 1)"
check "the served reading names both hosts" \
  "$(contains "$out" "the fetch of 127.0.0.1 github.com was shortened and then served the bytes")"
check "prints no closing sentence" "$(is "$(contains "$out" "$closing")" false)"
check "no other refusal speaks" "$(is "$(error_count "$out")" 1)"

echo "case: a shortened fetch that exited 0 with answer=none is refused as served"
# A dump that holds no HTTP status is read by curl's exit alone, as `--fail` reads it.
run_report "$log"$'\n'"seconds=0 decision=shortened host=127.0.0.1 exit=0 answer=none full-ladder=none"
check "exits 1" "$(is "$status" 1)"
check "the served reading names the host" \
  "$(contains "$out" "the fetch of 127.0.0.1 was shortened and then served the bytes")"
check "prints no closing sentence" "$(is "$(contains "$out" "$closing")" false)"
check "no other refusal speaks" "$(is "$(error_count "$out")" 1)"

echo "case: a full-ladder fetch at the floor that exited 0 on an answer of 400 or above is refused as unrecognised"
# A fetch the stand-in left on the pinned ladder that spent the floor's 109 s and ended on the
# fault proxy's 504 served nothing though curl exited 0, so it is a refusal whose shape the
# stand-in's rule does not recognise, and no flap the ladder rode out.
run_report "$log"$'\n'"seconds=109 decision=full host=127.0.0.1 exit=0 answer=504 full-ladder=none"
check "exits 1" "$(is "$status" 1)"
check "the unrecognised-refusal reading names the host" \
  "$(contains "$out" "the fetch of 127.0.0.1 stayed on the pinned ladder")"
check "the unrecognised-refusal reading says what it read" \
  "$(contains "$out" "so this job arranged a refusal whose shape the stand-in curl does not recognise")"
check "prints no warning that it rode out a flap" "$(is "$(contains "$out" "::warning::")" false)"
check "prints no closing sentence" "$(is "$(contains "$out" "$closing")" false)"
check "no other refusal speaks" "$(is "$(error_count "$out")" 1)"

summary "ci-tools-proof.sh ladder-report"
