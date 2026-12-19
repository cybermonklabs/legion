#!/usr/bin/env bash
# Tests for `dispatch-browser-reading-leg-exits.sh`, reading three of dispatch-browser.yaml's merge
# job: what each leg that did not succeed is named with, read from its own blob reports. A shard
# leg's reports are its groups', each named in the leg's manifest; an alone leg's is named for the
# leg. Each case builds the $RUNNER_TEMP the merge job's earlier steps leave - the jobs list with
# one failed job, and the selected blob reports and manifests - and reads the step summary.
#
# A stand-in `bunx`, first on the call's PATH, takes the place of `playwright merge-reports`: it
# appends the reports it was handed to $RUNNER_TEMP/seen and writes a merged report whose failed
# rows are the sum of theirs, so a fixture's blob report is one line of JSON holding its stats.
#
# NO CASE REACHES THE NETWORK OR PLAYWRIGHT: each one is directories, files and the script.
#
# Run from anywhere: .github/scripts/dispatch-browser-reading-leg-exits.test.sh
# CI runs it from dispatch-browser-reading-rows.test.sh.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
exits_script="$script_dir/dispatch-browser-reading-leg-exits.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

mkdir -p "$work/bin"
cat > "$work/bin/bunx" <<'BUNX'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$4"/*.zip >> "$RUNNER_TEMP/seen"
jq -s '{stats: {unexpected: (map(.stats.unexpected) | add)}}' "$4"/*.zip > "$PLAYWRIGHT_JSON_OUTPUT_NAME"
BUNX
chmod +x "$work/bin/bunx"

# fixture <name> <leg>: one case's root, holding its $RUNNER_TEMP, whose jobs list has one job,
# on <leg>, that failed. Echoes the root. A repeated name is refused here rather than surfacing as
# one case reading another's files.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "two cases named $1" >&2
    return 1
  fi
  mkdir -p "$root/temp/selected-blobs/blob-report" "$root/temp/selected-blobs/rows" \
    "$root/workspace/packages/dispatch"
  : > "$root/summary.md"
  jq -n --arg leg "$2" '[{id: 1, name: ("dispatch-browser / " + $leg), conclusion: "failure", leg: $leg}]' \
    > "$root/temp/jobs.json"
  echo "$root"
}

# report <root> <name> <failed>: the selected blob report report-<name>.zip, with <failed> failed
# rows.
report() {
  printf '{"stats":{"unexpected":%s}}\n' "$3" > "$1/temp/selected-blobs/blob-report/report-$2.zip"
}

# manifest <root> <leg> <line>...: the shard leg's manifest, one line for each argument.
manifest() {
  local root=$1 leg=$2
  shift 2
  printf '%s\n' "$@" > "$root/temp/selected-blobs/rows/$leg.targets"
}

# run_exits <root>: runs the script over that root's $RUNNER_TEMP, setting `out` and `status`.
run_exits() {
  set +e
  out=$(PATH="$work/bin:$PATH" RUNNER_TEMP="$1/temp" GITHUB_WORKSPACE="$1/workspace" \
    GITHUB_STEP_SUMMARY="$1/summary.md" "$exits_script" 2>&1)
  status=$?
  set -e
}

# seen <root>: the file names of the reports the stand-in merge was handed, sorted, on one line.
seen() {
  if [ -f "$1/temp/seen" ]; then sed 's#.*/##' "$1/temp/seen" | LC_ALL=C sort | paste -sd ' ' -; fi
}
said() { cat "$1/summary.md"; }

echo "case: a shard leg's groups are merged together, and no file named for the leg is read"
root=$(fixture groups shard-1)
manifest "$root" shard-1 full-shard-7 full-shard-301
report "$root" full-shard-7 2
report "$root" full-shard-301 1
report "$root" shard-1 5
run_exits "$root"
check "exits 0" "$(is "$status" 0)"
check "hands the merge each group's report and no other" \
  "$(is "$(seen "$root")" 'report-full-shard-301.zip report-full-shard-7.zip')"
check "and counts the groups' failed rows together" \
  "$(contains "$(said "$root")" '^- job 1 (dispatch-browser / shard-1) ended failure with 3 failed rows in the merged report$')"
check "and its notice line says the same" \
  "$(contains "$out" '^::notice title=dispatch-browser leg exits::job 1 (dispatch-browser / shard-1) ended failure with 3 failed rows in the merged report$')"

echo "case: a shard leg whose groups failed no row"
root=$(fixture groups-green shard-2)
manifest "$root" shard-2 pull-request-shard-5 pull-request-shard-201
report "$root" pull-request-shard-5 0
report "$root" pull-request-shard-201 0
run_exits "$root"
check "reads the pull-request lane's groups too" \
  "$(is "$(seen "$root")" 'report-pull-request-shard-201.zip report-pull-request-shard-5.zip')"
check "and says the leg died outside the suite" \
  "$(contains "$(said "$root")" 'ended failure with no failed row in the merged report, so it died outside the suite$')"

echo "case: a group the manifest names left no report"
root=$(fixture group-absent shard-1)
manifest "$root" shard-1 full-shard-7 full-shard-301
report "$root" full-shard-7 2
run_exits "$root"
check "exits 0" "$(is "$status" 0)"
check "names the group whose report is absent" \
  "$(contains "$(said "$root")" 'ended failure and uploaded no blob report of its groups full-shard-301, so what it ran is unknown$')"
check "and merges nothing, which would read as the whole leg" "$(is "$(seen "$root")" "")"

echo "case: a shard leg with no manifest"
root=$(fixture no-manifest shard-1)
report "$root" shard-1 1
run_exits "$root"
check "says it uploaded no manifest" \
  "$(contains "$(said "$root")" 'ended failure and uploaded no manifest of the groups it ran, so what it ran is unknown$')"
check "and does not take a report named for the leg as its own" "$(is "$(seen "$root")" "")"

echo "case: an empty manifest"
root=$(fixture empty-manifest shard-1)
: > "$root/temp/selected-blobs/rows/shard-1.targets"
run_exits "$root"
check "says the manifest could not be read" \
  "$(contains "$(said "$root")" 'ended failure and its manifest of the groups it ran could not be read, so what it ran is unknown$')"
check "and merges nothing" "$(is "$(seen "$root")" "")"

echo "case: a manifest line that is no group's identity"
root=$(fixture not-an-identity shard-1)
manifest "$root" shard-1 shard-1
report "$root" shard-1 1
run_exits "$root"
check "says the manifest could not be read" \
  "$(contains "$(said "$root")" 'its manifest of the groups it ran could not be read')"
check "and merges nothing" "$(is "$(seen "$root")" "")"

echo "case: an alone leg keeps its own report"
root=$(fixture alone alone-webkit-alone)
report "$root" alone-webkit-alone 1
run_exits "$root"
check "merges the report named for the leg" "$(is "$(seen "$root")" 'report-alone-webkit-alone.zip')"
check "and names its failed row" "$(contains "$(said "$root")" 'ended failure with 1 failed rows in the merged report$')"

root=$(fixture alone-absent alone-webkit-alone)
run_exits "$root"
check "an alone leg with no report is named as having uploaded none" \
  "$(contains "$(said "$root")" 'ended failure and uploaded no blob report, so the merged report holds none of its rows$')"

echo "case: a leg named neither shard-<n> nor alone-<project> reads no report"
# The leg comes from the jobs API's job name, and mktemp and cp would quote it in their errors.
root=$(fixture odd-name 'alone-Web ##[error]planted')
report "$root" 'alone-Web ##[error]planted' 1
run_exits "$root"
check "exits 0" "$(is "$status" 0)"
check "merges nothing" "$(is "$(seen "$root")" "")"
check "names the leg's job with fixed words" \
  "$(contains "$(said "$root")" 'ended failure on a leg named neither shard-<n> nor alone-<project>, so no blob report is read as its own$')"
check "and its notice line says the same" \
  "$(contains "$out" '^::notice title=dispatch-browser leg exits::job 1 (dispatch-browser / alone-Web ##\[error\]planted) ended failure on a leg named neither')"

summary "dispatch-browser-reading-leg-exits.sh"
