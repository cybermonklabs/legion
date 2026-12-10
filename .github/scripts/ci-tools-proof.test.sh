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

# seed-mise-jj must write where mise reads, since install-jj finds the seeded jj through mise.
# mise reads its installs from MISE_DATA_DIR, then $XDG_DATA_HOME/mise, then ~/.local/share/mise:
# with MISE_DATA_DIR unset and XDG_DATA_HOME set, mise 2026.8.12's
# `mise where github:sjawhar/jj@<version>` answered "not installed" for a seed under
# ~/.local/share/mise and found one under $XDG_DATA_HOME/mise. Each case below reads where the
# seed went, in directories of its own. The rig runs from a root of this harness's: the rig and
# the helper it sources as they are, and a .github/ci-tools.yaml whose jj row, read as
# ci_tools_github_pin reads it, names a tool no real install holds, at a version whose suffix the
# directory must keep.
fixture_root="$work/root"
mkdir -p "$fixture_root/.github/scripts"
cp -- "$rig" "$script_dir/ci-tools.sh" "$fixture_root/.github/scripts/"
printf 'tools:\n  - name: jj\n    version: 0.1.0-fixture.20261207\n    mirror_from: https://github.com/example/jj/releases/download/v0.1.0-fixture.20261207/jj-v0.1.0-fixture.20261207-x86_64-unknown-linux-musl.tar.gz\n' > "$fixture_root/.github/ci-tools.yaml"
seed_file="$work/jj"
printf '#!/bin/sh\nexit 0\n' > "$seed_file"
chmod 0755 "$seed_file"
seeded=installs/github-example-jj/0.1.0-fixture.20261207/jj

# run_seed <xdg|both|neither>: seed-mise-jj of that executable with a HOME of the case's own and,
# for xdg, XDG_DATA_HOME set, for both, XDG_DATA_HOME and MISE_DATA_DIR set, and for neither,
# neither; no value of them reaches it from this harness's environment.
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
check "the seeded jj is an executable under \$XDG_DATA_HOME/mise, where mise reads it" \
  "$(executable "$xdg/mise/$seeded")"
check "nothing is seeded under ~/.local/share/mise, which mise does not read here" \
  "$(is "$(present "$home/.local/share/mise")" false)"

echo "case: seed-mise-jj with MISE_DATA_DIR and XDG_DATA_HOME both set seeds MISE_DATA_DIR"
run_seed both
check "exits 0" "$(is "$status" 0)"
check "the seeded jj is an executable under MISE_DATA_DIR" "$(executable "$data/$seeded")"
check "nothing is seeded under \$XDG_DATA_HOME/mise" "$(is "$(present "$xdg/mise")" false)"
check "nothing is seeded under ~/.local/share/mise" "$(is "$(present "$home/.local/share/mise")" false)"

echo "case: seed-mise-jj with neither set seeds ~/.local/share/mise"
run_seed neither
check "exits 0" "$(is "$status" 0)"
check "the seeded jj is an executable under ~/.local/share/mise" \
  "$(executable "$home/.local/share/mise/$seeded")"

summary "ci-tools-proof.sh ladder-report and seed-mise-jj"
