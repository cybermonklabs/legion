#!/usr/bin/env bash
# Runs one variant of c-receipt-time of INFRA-8612 as one cluster Job, and judges the evidence that the Job stored.
# final-receipts.md says which variants to start, and what each answer means.
set -euo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES

W=/legion/workspaces/cybermonklabs/legion/infra-8612
RUNS=/legion/scratch/tmp/tester/later/final-receipts
INPUT='replay-workload.json=legion/infra-8612/receipt-replay-20261223-7ec8f0b5693d.json#1798392034970851@7ec8f0b5693dcea8c39bbd2f05e79f550325f7395ac1d94b4127f203d89955d6'
CONTROL_PATCH=/legion/scratch/tmp/infra8612.qSP3vY/review17/controls/keeper-periodic-only.patch
CONTROL_SHA256=27f4d4aad96f7bec782826753a685670d4fc300fa52d58dfaf2736b1ac264e97
CONTROL_NUMSTAT=$'7\t0\tpackages/daemon/internal/launcher/claude.go\n40\t2\tpackages/daemon/internal/launcher/claude_save.go'
KEEPER=packages/daemon/internal/launcher/claude_save.go
CLAUDE_PIN=packages/daemon/docker/claude-code/package.json
SIZE=(--class build-nosandbox --request-limits --mem 16Gi --work-disk 96Gi --deadline 14400)
DRIVER_LIMIT=10800
QUALIFIER=/legion/scratch/tmp/tester/later/remote-qualify.sh
DATABASE_WITNESS=/legion/scratch/tmp/tester/later/receipt-database-witness.py

usage() {
  cat <<'EOF'
usage: final-receipts.sh PRODUCT_SHA QUALIFIED_DRIVER_SHA HOST STATE EVIDENCE_SUFFIX [options]
       final-receipts.sh --collect EVIDENCE_DIR

HOST STATE:  pi file | pi sql | claude file | claude terminal | claude sql
  --held-product SHA    one commit on PRODUCT_SHA that adds only the proof hook to the host's plugin;
                        required unless PRODUCT_SHA itself uses the hook
  --claude-version V    Claude Code to run: the product's pin (the default), or a version whose lock the driver holds
  --negative-control    claude sql only: the launcher saves only at its periodic tick, and the run must be over the limit
  --prepare-only        make the fixture commit and the manifest; push nothing and start no Job
  --collect             fetch and judge again the evidence of a run that already started

Commits are full 40-character SHAs. The evidence directory must not exist yet.
exit: 0 pass (for the control: over the limit, as it must be), 1 fail, 2 the driver refused, 3 no verdict,
      64 refused before any Job. Any other exit is a command that failed: git before the Job, or jq after it.
EOF
}
die() { printf 'final-receipts: %s\n' "$*" >&2; exit 64; }
say() { printf 'final-receipts: %s\n' "$*"; }
g() { git -C "$W" "$@"; }

# ---------------------------------------------------------------- evidence
stored_line() {
  { grep -haoE 'stored as gs://[^ ,]+/artifacts\.tar\.gz, generation [0-9a-z]+, sha256 [0-9a-f]{64}' "$@" || true; } | sed -n '$p'
}
present() { if [ -s "$1" ]; then printf '%s\n' "$1"; else echo /dev/null; fi; }
no_verdict() {
  jq -n --arg reason "$2" --slurpfile manifest "$1/manifest.json" --slurpfile exit "$(present "$1/exit")" \
    '{verdict: "none", reason: $reason, runnerExit: $exit[0], manifest: $manifest[0]}' >"$1/verdict.json"
  say "no verdict: $2"
  exit 3
}

# Fetches the archive that the run's own log names, by its generation and SHA-256, and writes verdict.json.
collect() {
  local e=$1 file line log uri generation sum r dir periodic verdict database_witness_sha256
  local logs=()
  for file in "$e/run.log" "$e/run.out"; do [ ! -s "$file" ] || logs+=("$file"); done
  [ "${#logs[@]}" -gt 0 ] || no_verdict "$e" 'the runner left no log'
  line=$(stored_line "${logs[@]}")
  if [ -z "$line" ]; then
    # The runner lost the Job. The pod still stores its log and its archive, so ask for the log.
    log=$({ grep -haoE 'gs://[^ ,]+/pod\.log' "${logs[@]}" || true; } | sed -n '$p')
    [ -n "$log" ] || log=$({ grep -haoE 'gs://[^ ,]+/artifacts\.tar\.gz' "${logs[@]}" || true; } | sed -n '$s#/artifacts\.tar\.gz$#/pod.log#p')
    [ -n "$log" ] || no_verdict "$e" 'the run names no stored log and no stored evidence'
    gcloud storage cp --no-user-output-enabled "$log" "$e/pod.log" ||
      no_verdict "$e" 'the pod has stored no log yet; run --collect again after the Job ends'
    line=$(stored_line "$e/pod.log")
    [ -n "$line" ] || no_verdict "$e" 'the pod stored a log and no evidence'
  fi
  read -r _ _ uri _ generation _ sum <<<"$line"
  uri=${uri%,} generation=${generation%,}
  case $generation in *[!0-9]*) ;; *) uri=$uri#$generation ;; esac
  gcloud storage cp --no-user-output-enabled "$uri" "$e/artifacts.tar.gz" || no_verdict "$e" 'the stored evidence was not fetched'
  [ "$(sha256sum "$e/artifacts.tar.gz" | cut -d' ' -f1)" = "$sum" ] || no_verdict "$e" 'the fetched evidence has another SHA-256 than the log names'
  rm -rf -- "$e/artifacts"
  mkdir "$e/artifacts"
  tar -xzf "$e/artifacts.tar.gz" -C "$e/artifacts" || no_verdict "$e" 'the evidence did not unpack'

  r=$e/artifacts/receipts
  [ -s "$r/pod.json" ] && [ -s "$r/evidence/report.json" ] || no_verdict "$e" 'the driver wrote no report; read artifacts/receipts/driver.log and run.log'
  if [ "$(jq -r .storage "$e/manifest.json")" = sql ]; then
    database_witness_sha256=$(jq -r '.databaseWitnessSha256 // ""' "$e/manifest.json")
    printf '%s\n' '{"valid":false,"samplesChecked":0,"samplesProvided":0,"error":"missing or unqualified database witness helper"}' >"$e/database-witness-validation.json"
    if [[ $database_witness_sha256 =~ ^[0-9a-f]{64}$ ]] && [ -s "$r/receipt-database-witness.py" ] &&
      [ "$(sha256sum "$r/receipt-database-witness.py" | cut -d' ' -f1)" = "$database_witness_sha256" ]; then
      command -v python3 >/dev/null || die 'python3 is required to judge the SQL database witness'
      python3 -B "$r/receipt-database-witness.py" validate --witness "$r/database-witness.json" --samples "$r/sql-live.jsonl" \
        --driver-started-at "$(jq -r .startedAt "$r/pod.json")" --source-sha256 "$database_witness_sha256" \
        --helper "$r/receipt-database-witness.py" --out "$e/database-witness-validation.json" \
        >"$e/database-witness-validation.log" 2>&1 || true
    fi
  fi
  dir=$r/evidence/$(jq -r '.host + "/receipt-time/" + .schedule' "$e/manifest.json")
  periodic=0
  [ ! -s "$dir/keeper-events.jsonl" ] || periodic=$(jq -s 'map(select(.operation == "periodic-only")) | length' "$dir/keeper-events.jsonl")
  jq -n --arg sum "$sum" --arg generation "$generation" --argjson periodic "$periodic" \
    --slurpfile manifest "$e/manifest.json" --slurpfile exit "$(present "$e/exit")" --slurpfile pod "$r/pod.json" \
    --slurpfile report "$r/evidence/report.json" --slurpfile summary "$(present "$dir/receipt-summary.json")" \
    --slurpfile live "$(present "$r/sql-live.jsonl")" --slurpfile configured "$(present "$dir/actual-storage.jsonl")" \
    --slurpfile processes "$(present "$r/routes-live.jsonl")" --slurpfile databaseWitness "$(present "$e/database-witness-validation.json")" \
    --slurpfile qualification "$(present "$r/resume-driver-qualification/qualification.json")" '
    $manifest[0] as $m | $pod[0] as $pod | $report[0] as $r | $r.results[0] as $one | $summary[0] as $s
    | $m.negativeControl as $control
    | (if $control then 10 else 100 end) as $least
    | [$live[] | select(.paths != null)] as $seen
    | ([$seen[].paths | length] | max // 0) as $files
    | ([$processes[].routes[]] | group_by(.) | map({key: .[0], value: length}) | from_entries) as $routes
    | ($s.p99StorageToReceiptMs | type == "number") as $measured
    | {
        driverExit: ($pod.driverExit == 0),
        runnerExit: ($exit[0] as $x | $x == null or $x == $pod.driverExit or $x == 70 or $x == 75),
        testedCommit: ($r.testedCommit == $m.fixture and $pod.head == $m.fixture),
        driverQualification: ($qualification[0] as $q | $q.commit == $m.fixture and $q.selectors == 1
          and $q.driverTypeDiagnostics == 0 and $q.typeNegativeControl == "TS2322"),
        report: ($r.verdict == "pass" and $r.complete == true and ($r.results | length) == 1 and $one.verdict == "pass"
          and $one.host == $m.host and $one.case == "receipt-time" and $one.name == $m.schedule and $one.placement == "local"),
        hostVersion: (if $m.host == "pi" then $one.hostPins.sourcePin == $m.ompPin else $one.hostPins.version == $m.claudeVersion end),
        load: (if $control then $s.quietOnly == true and $s.window.copies == 0 and $s.quiet.copies > 0
          else $s.quietOnly == false and $s.window.copies == 12536 end),
        counted: ($s.countedMinimum == $least and $s.counted >= $least),
        limit: ($measured and $s.limitMs == 2000
          and (if $control then $s.p99StorageToReceiptMs > 2000 else $s.p99StorageToReceiptMs <= 2000 end)),
        currentAfterPeak: ($control or ($s.currentAfterPeakMs | type) == "number"),
        eachEventOnce: ($s.unrecordedEvents == 0 and $s.misshownEvents == 0),
        storage: (($seen | length) > 0 and (if $m.storage == "sql" then $files > 0 else $files == 0 end)
          and ($m.host != "pi" or (($configured | length) > 0 and all($configured[]; .storage == $m.storage)))),
        durableDatabase: ($m.storage != "sql" or ($databaseWitness[0].valid == true and $databaseWitness[0].samplesChecked > 0
          and ($seen | length) > 0
          and all($seen[]; .settings.fsync == "on" and .settings.full_page_writes == "on" and .settings.synchronous_commit == "on"))),
        # The hand-over until the line is saved, with the agent free and busy, and the line until it is saved. The driver leaves
        # out a time that no message had. The control is only asked whether it is over the limit.
        repeatTimes: ($m.host != "claude" or $control
          or ([$s.repeatTimes.handOverToSaved.free, $s.repeatTimes.handOverToSaved.busy, $s.repeatTimes.lineToSaved]
            | all(.count > 0 and all([.count, .medianMs, .p99Ms, .longestMs][]; type == "number")))),
        # An empty route is a Claude Code whose parents had just ended.
        route: ($m.host != "claude"
          or ($routes | del(.[""]) | keys) == [({file: "bridge", sql: "launcher bridge", terminal: "terminal"})[$m.state]]),
        periodicSavesOnly: (if $control then $periodic > 0 else $periodic == 0 end)
      } as $checks
    | {
        verdict: (if all($checks[]; .) then "pass" elif $r.verdict == "refused" then "refused" else "fail" end),
        failedChecks: [$checks | to_entries[] | select(.value | not) | .key],
        deciding: $m.deciding,
        manifest: $m,
        runnerExit: $exit[0],
        pod: $pod,
        report: {verdict: $r.verdict, complete: $r.complete, testedCommit: $r.testedCommit, stackExit: $r.stackExit,
          hostPins: $r.hostPins, reason: ($one.reason // null)},
        observedStorage: {samples: ($seen | length), failedSamples: (($live | length) - ($seen | length)), mostFiles: $files},
        databaseWitness: (if $m.storage == "sql" then $databaseWitness[0] else null end),
        observedRoutes: $routes,
        periodicOnlySaves: $periodic,
        summary: (if $s == null then null else $s | del(.source, .quietKinds, .quietBasis, .storage) end),
        artifacts: {generation: $generation, sha256: $sum}
      }' >"$e/verdict.json"
  jq -c '{verdict, failedChecks, deciding, p99Ms: .summary.p99StorageToReceiptMs, counted: .summary.counted, currentAfterPeakMs: .summary.currentAfterPeakMs, reason: (.report.reason // "" | .[0:600])}' "$e/verdict.json"
  verdict=$(jq -r .verdict "$e/verdict.json")
  say "$verdict; $e/verdict.json"
  case $verdict in pass) exit 0 ;; refused) exit 2 ;; *) exit 1 ;; esac
}

# ---------------------------------------------------------------- arguments
case ${1:-} in
  --help | -h) usage; exit 0 ;;
  --collect)
    [ $# -eq 2 ] || die '--collect takes one evidence directory'
    [ -s "$2/manifest.json" ] || die "$2 has no manifest.json"
    collect "$(realpath -- "$2")" ;;
esac
[ $# -ge 5 ] || { usage >&2; exit 64; }
product=$1 driver=$2 host=$3 state=$4 suffix=$5
shift 5
held='' version='' control=false prepare_only=0
while [ $# -gt 0 ]; do
  case $1 in
    --held-product | --claude-version)
      [ $# -ge 2 ] || die "$1 needs a value"
      if [ "$1" = --held-product ]; then held=$2; else version=$2; fi
      shift ;;
    --negative-control) control=true ;;
    --prepare-only) prepare_only=1 ;;
    *) die "unknown option $1" ;;
  esac
  shift
done
[[ $suffix =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || die 'the evidence suffix holds only letters, digits, . _ -'
case "$host $state" in
  'pi file') schedule=requested-save storage=file ;;
  'pi sql') schedule=requested-save storage=sql ;;
  'claude file') schedule=requested-save storage=file ;;
  'claude terminal') schedule=terminal-save storage=file ;;
  'claude sql') schedule=database-save storage=sql ;;
  *) die "no variant $host $state; see --help" ;;
esac
case $host in pi) package=packages/pi-envoy ;; claude) package=packages/claude-envoy ;; esac
if $control; then
  [ "$host $state" = 'claude sql' ] || die 'the driver has the periodic-save control only for claude sql'
  schedule=periodic-save-control
fi
[ "$host" = claude ] || [ -z "$version" ] || die '--claude-version is only for claude'
for tool in git jq gcloud sha256sum tar; do command -v "$tool" >/dev/null || die "$tool is not on PATH"; done
[ "$prepare_only" = 1 ] || [ -x "${LEGION_REMOTE_TEST:-}" ] || die 'LEGION_REMOTE_TEST names no runner'
[ -s "$QUALIFIER" ] || die 'the strict runner qualifier is absent'
qualifier_sha256=$(sha256sum "$QUALIFIER" | cut -d' ' -f1)
database_witness_sha256=''
if [ "$storage" = sql ]; then
  [ -s "$DATABASE_WITNESS" ] || die 'the server-side database witness helper is absent'
  command -v python3 >/dev/null || die 'python3 is required to judge the SQL database witness'
  database_witness_sha256=$(sha256sum "$DATABASE_WITNESS" | cut -d' ' -f1)
  SIZE+=(--postgres-data-disk 16Gi --postgres-setting fsync=on --postgres-setting full_page_writes=on --postgres-setting synchronous_commit=on)
fi

commit() {
  [[ $2 =~ ^[0-9a-f]{40}$ ]] || die "$1 is not a full commit SHA: $2"
  g cat-file -e "$2^{commit}" 2>/dev/null || g fetch -q --no-write-fetch-head origin "$2" || die "$1 $2 is neither here nor on origin"
}
commit 'the product' "$product"
commit 'the driver' "$driver"
base=$product
if [ -n "$held" ]; then
  commit 'the held product' "$held"
  [ "$(g show -s --format=%P "$held")" = "$product" ] || die "$held is not one commit on $product"
  changed=$(g diff --no-renames --name-only "$product" "$held")
  [ -n "$changed" ] || die "$held changes nothing"
  ! grep -qv "^$package/" <<<"$changed" || die "$held changes files outside $package"
  base=$held
fi

# ---------------------------------------------------------------- what the variant needs from the build
# A name that stands only in the hook's type, on a line that starts with |, is not a use of it.
uses() {
  local lines
  lines=$(g grep -hF -e "$1" "$base" -- "$package" ":(exclude,glob)$package/**/*.test.ts" | grep -cvE '^[[:space:]]*\|' || true)
  [ "${lines:-0}" -gt 0 ]
}
uses LEGION_HOST_RECORDS_PROOF_DIR || die "$base has no proof hook in $package, so the driver refuses it; give --held-product"
case $host in pi) steps=(after-append) ;; claude) steps=(hand-over after-confirmRow after-append) ;; esac
for step in "${steps[@]}"; do uses "\"$step\"" || die "the proof hook of $base never reports \"$step\", which this measurement reads"; done
g cat-file -e "$driver:scripts/e2e/host-records-relay.sh" 2>/dev/null || die "$driver has no scripts/e2e/host-records-relay.sh"
if [ "$host" = pi ]; then
  g grep -q HOST_RECORDS_PI_STORAGE "$driver" -- scripts/e2e/lib/host-records-pi-host.ts || die "$driver cannot select Oh My Pi's storage"
  g grep -q actual-storage "$driver" -- scripts/e2e/lib/host-records-pi-host.ts || die "$driver does not record Oh My Pi's actual storage"
fi
if [ "$host $state" = 'claude sql' ]; then
  g cat-file -e "$base:$KEEPER" 2>/dev/null || die "$base has no $KEEPER: its launcher cannot save on request, so join part B first"
fi
omp_pin='' omp_sha256='' deciding=true
if [ "$host" = pi ]; then
  omp_pin=$(g show "$base:.omp-pin")
  omp_sha256=$(g show "$base:packages/daemon/docker/worker.Dockerfile" | sed -n 's/^ARG OMP_SHA256=\([0-9a-f]\{64\}\)$/\1/p')
else
  pinned=$(g show "$base:$CLAUDE_PIN" | jq -r '.dependencies["@anthropic-ai/claude-code"]')
  version=${version:-$pinned}
  if [ "$version" != "$pinned" ]; then
    g cat-file -e "$driver:scripts/e2e/testdata/host-records-claude/$version/package-lock.json" 2>/dev/null || die "the driver holds no lock of Claude Code $version"
    deciding=false
  fi
fi
if $control; then
  [ -s "$CONTROL_PATCH" ] || die "no $CONTROL_PATCH"
  [ "$(sha256sum "$CONTROL_PATCH" | cut -d' ' -f1)" = "$CONTROL_SHA256" ] || die "$CONTROL_PATCH is not the patch that was reviewed"
fi

# ---------------------------------------------------------------- the fixture commit
name=$host-$state
[ "$deciding" = true ] || name+=-$version
! $control || name+=-control
e=$RUNS/$name-$suffix
mkdir -p "$RUNS"
mkdir "$e" 2>/dev/null || die "$e exists; take another suffix"
if [ "$storage" = sql ]; then
  cp -- "$DATABASE_WITNESS" "$e/receipt-database-witness.py"
  [ "$(sha256sum "$e/receipt-database-witness.py" | cut -d' ' -f1)" = "$database_witness_sha256" ] || die 'the database witness helper changed while preparing'
fi

# The product with the driver's host-records files, made in an index of its own: the checkout stays as it is.
export GIT_INDEX_FILE=$e/index
g read-tree "$base"
files='(^|/)host-records[^/]*(/|$)'
{
  { g ls-files -- scripts/e2e | grep -E "$files" || true; } | sed 's/^/0 0000000000000000000000000000000000000000\t/'
  g ls-tree -r "$driver" -- scripts/e2e | awk -F'\t' -v s="$files" '$2 ~ s {split($1, a, " "); print a[1] " " a[3] "\t" $2}'
} | g update-index --index-info
subject="scratch: the receipt-time driver of ${driver:0:12} on ${base:0:12}"
outside=''
if $control; then
  cp -- "$CONTROL_PATCH" "$e/control.patch"
  # Part B moved one neighbouring line since the patch was made, so git gets two lines of context; the counts below stay exact.
  g apply --cached -C2 "$e/control.patch" || die "the control patch does not apply to $base"
  subject+=', with periodic saves only'
  outside=$CONTROL_NUMSTAT
fi
tree=$(g write-tree)
unset GIT_INDEX_FILE
rm -f -- "$e/index"
# The driver's date keeps the SHA the same for each variant that runs the same files.
date=$(g show -s --format='%ct +0000' "$driver")
fixture=$(GIT_AUTHOR_DATE=$date GIT_COMMITTER_DATE=$date git -C "$W" commit-tree "$tree" -p "$base" \
  -m "$subject"$'\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
[ "$(g diff --no-renames --numstat "$base" "$fixture" -- . ':(exclude)scripts/e2e')" = "$outside" ] ||
  die "the fixture $fixture differs from $base outside scripts/e2e in another way than it must"
branch=scratch/INFRA-8612-tester-receipts-${fixture:0:12}

# ---------------------------------------------------------------- the command of the pod
{
  printf '%s=%q\n' FIXTURE "$fixture" HOST "$host" SCHEDULE "$schedule" STORAGE "$storage" VERSION "$version" LIMIT "$DRIVER_LIMIT" QUALIFIER_SHA256 "$qualifier_sha256"
  if [ "$storage" = sql ]; then printf '%s=%q\n' DATABASE_WITNESS_SHA256 "$database_witness_sha256"; fi
  cat <<'POD'
set -uo pipefail
out=/work/out/receipts ev=/work/out/receipts/evidence
mkdir -p "$out" || exit 8
head=$(git rev-parse HEAD)
echo "TESTED $head"
[ "$head" = "$FIXTURE" ] || { echo "SETUP the checkout is not $FIXTURE"; exit 8; }
[ -s /work/in/replay-workload.json ] || { echo 'SETUP no measured load'; exit 8; }
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$out/install.log" 2>&1 || { tail -n 30 "$out/install.log"; echo 'SETUP bun install failed'; exit 8; }
git diff --quiet HEAD || { git diff --stat HEAD; echo 'SETUP the install changed the checkout'; exit 8; }
export HOST_RECORDS_WORKLOAD_FILE=/work/in/replay-workload.json
unset HOST_RECORDS_PI_STORAGE HOST_RECORDS_PREBUILT_DIR
if [ "$HOST" = pi ]; then export HOST_RECORDS_PI_STORAGE=$STORAGE; fi
POD
  printf 'cat >"$out/qualify.sh" <<'"'"'QUALIFY'"'"'\n'
  cat "$QUALIFIER"
  printf 'QUALIFY\n'
  cat <<'POD'
printf '%s  %s\n' "$QUALIFIER_SHA256" "$out/qualify.sh" | sha256sum --check --status || { echo 'SETUP qualifier bytes changed'; exit 8; }
bun packages/contracts/scripts/gen-api.ts >"$out/generated-api.log" 2>&1 || { echo 'SETUP API generation failed'; exit 8; }
RUNNER_TEMP="$out" HOST_KIND="$HOST" VERSION="$VERSION" CASES="receipt-time/$SCHEDULE" BASE='' EXTRA='' bash "$out/qualify.sh" \
  >"$out/qualification.log" 2>&1 || { tail -n 40 "$out/qualification.log"; echo 'SETUP driver not qualified'; exit 8; }
POD
  if [ "$storage" = sql ]; then
    printf 'cat >"$out/receipt-database-witness.py" <<'"'"'DATABASE_WITNESS_HELPER'"'"'\n'
    cat "$e/receipt-database-witness.py"
    printf 'DATABASE_WITNESS_HELPER\n'
    cat <<'POD'
printf '%s  %s\n' "$DATABASE_WITNESS_SHA256" "$out/receipt-database-witness.py" | sha256sum --check --status || { echo 'SETUP database witness bytes changed'; exit 8; }
python3 -B "$out/receipt-database-witness.py" capture --out "$out/database-witness.json" \
  >"$out/database-witness.log" 2>&1 || { echo 'SETUP database witness rejected; workload not started'; exit 8; }
database_server_sql=$(python3 -B "$out/receipt-database-witness.py" server-sql) || { echo 'SETUP database identity SQL unavailable'; exit 8; }
database_server_field="'server', $database_server_sql,"
POD
  fi
  cat <<'POD'

# What the run is made of, read while it runs: how Claude Code was started, and the session database, which the driver drops at the end.
# A route is what stands above one Claude Code process, from the outside in: "bridge", "launcher bridge" or "terminal".
see_processes() {
  python3 -B - >>"$out/routes-live.jsonl" 2>>"$out/routes-live.err" <<'PY'
import datetime
import json
import os

seen = {}
for pid in filter(str.isdigit, os.listdir("/proc")):
    try:
        with open(f"/proc/{pid}/cmdline", errors="replace") as file:
            words = file.read().split("\0")
        with open(f"/proc/{pid}/stat", errors="replace") as file:
            name, rest = file.read().split("(", 1)[1].rsplit(")", 1)
    except OSError:
        continue
    try:
        program = os.readlink(f"/proc/{pid}/exe")
    except OSError:
        program = words[0]
    seen[pid] = (rest.split()[1], name, words, program)


def part(pid):
    _, name, words, _ = seen[pid]
    if name.startswith("tmux"):
        return "terminal"
    if os.path.basename(words[0]) == "legion":
        return {"claude-bridge": "bridge", "launcher": "launcher"}.get(words[1])
    return None


routes = []
for parent, _, words, program in seen.values():
    if "/claude-install/" not in program or "--version" in words:
        continue
    route = []
    while parent in seen:
        above = part(parent)
        if above is not None and above not in route:
            route.insert(0, above)
        parent = seen[parent][0]
    routes.append(" ".join(route))
print(json.dumps({"at": datetime.datetime.now(datetime.timezone.utc).isoformat(), "routes": routes}))
PY
}
see_database() {
  local url row table server_field=${database_server_field:-}
  [ -s "$ev/stack/database-url" ] || return
  url=$(cat "$ev/stack/database-url")
  table=$(psql "$url" -XAtq -v ON_ERROR_STOP=1 -c "select to_regclass('public.omp_session_files') is not null" 2>>"$out/sql-live.err")
  case $table in
    t) row=$(psql "$url" -XAtq -v ON_ERROR_STOP=1 -c "select json_build_object('at', now(), 'database', current_database(), $server_field 'table', true, 'settings', json_build_object('fsync', current_setting('fsync'), 'full_page_writes', current_setting('full_page_writes'), 'synchronous_commit', current_setting('synchronous_commit')), 'paths', coalesce(json_agg(path), '[]'::json)) from public.omp_session_files" 2>>"$out/sql-live.err") ;;
    f) row=$(psql "$url" -XAtq -v ON_ERROR_STOP=1 -c "select json_build_object('at', now(), 'database', current_database(), $server_field 'table', false, 'settings', json_build_object('fsync', current_setting('fsync'), 'full_page_writes', current_setting('full_page_writes'), 'synchronous_commit', current_setting('synchronous_commit')), 'paths', '[]'::json)" 2>>"$out/sql-live.err") ;;
    *) row= ;;
  esac
  [ -n "$row" ] || row='{"failed":true}'
  printf '%s\n' "$row" >>"$out/sql-live.jsonl"
}
export PGCONNECT_TIMEOUT=10
while sleep 30; do see_processes; see_database; done &
watcher=$!

args=(--host "$HOST" --case receipt-time --schedule "$SCHEDULE" --evidence-dir "$ev")
[ -z "$VERSION" ] || args+=(--claude-version "$VERSION")
echo "BEGIN $(date -u +%FT%TZ) ${args[*]}"
begun=$(date +%s)
database_driver_started_at=''
if [ "$STORAGE" = sql ]; then database_driver_started_at=$(date -u +%FT%T.%NZ); fi
timeout --kill-after=120 "$LIMIT" bash scripts/e2e/host-records-relay.sh "${args[@]}" >"$out/driver.log" 2>&1 </dev/null
code=$?
ended=$(date +%s)
kill "$watcher" 2>/dev/null
wait "$watcher" 2>/dev/null
jq -n --arg head "$head" --arg pod "$(hostname)" --arg startedAt "$database_driver_started_at" --argjson code "$code" --argjson begun "$begun" --argjson ended "$ended" --argjson cpus "$(nproc)" \
  '{head: $head, pod: $pod, driverExit: $code, startedAt: (if $startedAt == "" then ($begun | todate) else $startedAt end), seconds: ($ended - $begun), cpus: $cpus}' >"$out/pod.json"
echo "END $(date -u +%FT%TZ) exit $code after $((ended - begun)) s"
grep -E '^(PASS|FAIL|REFUSED) ' "$out/driver.log" | cut -c1-1500
[ "$code" -eq 0 ] || tail -n 30 "$out/driver.log" | cut -c1-600
if [ -s "$ev/report.json" ]; then jq -c '{verdict, complete, testedCommit, hostPins, stackExit}' "$ev/report.json"; fi
summary=$ev/$HOST/receipt-time/$SCHEDULE/receipt-summary.json
if [ -s "$summary" ]; then jq -c 'del(.source, .quietKinds, .quietBasis)' "$summary"; fi

# The programs can be built again from the commit. Their sizes and hashes stay, and so does each log and record.
if [ -d "$ev/stack" ]; then (
  cd "$ev/stack" || exit
  shopt -s nullglob
  programs=()
  for path in bin claude-install node_modules nats-store */stage pi/omp pi/omp.tar.gz pi/natives; do [ ! -e "$path" ] || programs+=("$path"); done
  [ "${#programs[@]}" -gt 0 ] || exit
  { du -sk -- "${programs[@]}"; find "${programs[@]}" -type f -size +5M -exec sha256sum {} +; } >"$out/removed-programs.txt"
  rm -rf -- "${programs[@]}"
); fi
du -sh "$out"
exit "$code"
POD
} >"$e/command.sh"

runner_sha256=''
[ ! -r "${LEGION_REMOTE_TEST:-}" ] || runner_sha256=$(sha256sum "$LEGION_REMOTE_TEST" | cut -d' ' -f1)
jq -n --arg product "$product" --arg held "$held" --arg driver "$driver" --arg fixture "$fixture" --arg branch "$branch" \
  --arg host "$host" --arg state "$state" --arg storage "$storage" --arg schedule "$schedule" --argjson control "$control" --argjson deciding "$deciding" \
  --arg claude "$version" --arg ompPin "$omp_pin" --arg ompSha256 "$omp_sha256" --arg input "$INPUT" --arg patch "$CONTROL_SHA256" \
  --arg runner "$runner_sha256" --arg qualifier "$qualifier_sha256" --arg databaseWitness "$database_witness_sha256" --arg command "$(sha256sum "$e/command.sh" | cut -d' ' -f1)" --arg size "${SIZE[*]}" --arg at "$(date -u +%FT%TZ)" '
  def given: if . == "" then null else . end;
  {preparedAt: $at, product: $product, heldProduct: ($held | given), driver: $driver, fixture: $fixture, branch: $branch,
   host: $host, state: $state, storage: $storage, schedule: $schedule, negativeControl: $control, deciding: $deciding,
   claudeVersion: ($claude | given), ompPin: ($ompPin | given), ompSha256: ($ompSha256 | given),
   controlPatchSha256: (if $control then $patch else null end), input: $input, size: $size,
   runnerSha256: ($runner | given), qualifierSha256: $qualifier, databaseWitnessSha256: ($databaseWitness | given), commandSha256: $command}' >"$e/manifest.json"
say "$name: fixture $fixture, schedule $schedule, evidence $e"
if [ "$prepare_only" = 1 ]; then
  say 'prepared only: nothing was pushed and no Job started'
  exit 0
fi

# ---------------------------------------------------------------- the Job
on_origin() { g ls-remote origin "refs/heads/$branch" | cut -f1; }
if [ "$(on_origin)" != "$fixture" ]; then
  # Another variant of the same files can push the same commit at the same time.
  g push -q origin "$fixture:refs/heads/$branch" || [ "$(on_origin)" = "$fixture" ] || die "$branch was not pushed"
fi
cd "$W"
code=0
"$LEGION_REMOTE_TEST" --title "INFRA-8612 c-receipt-time $name on ${product:0:12}" --input "$INPUT" --ref "$fixture" "${SIZE[@]}" \
  --artifacts /work/out/receipts --out "$e/run.log" --tail 40 --sh "$(cat "$e/command.sh")" >"$e/run.out" 2>&1 || code=$?
echo "$code" >"$e/exit"
say "the runner ended with $code"
collect "$e"
