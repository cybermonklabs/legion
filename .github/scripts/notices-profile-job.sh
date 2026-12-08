#!/usr/bin/env bash
# Scratch-only steps around one production notices part. The timer, component tables and BEP
# readers come from the successful whole-target diagnostic; expected/report select this part only.
#
#   notices-profile-job.sh mark <name> | preflight | expected | report
#
# NOTICES_PROFILE_PART is one explicit target suffix from ci-caches.yaml's matrix. All writes are
# inside NOTICES_PROFILE_DIR, except preflight's new job-local cache directories and GITHUB_ENV.
# A complete time is job-first-step -> bazel-test-end, including setup, SDK, compilation, execution
# and Bazel's teardown, not the test body alone. Report generation and upload are separate. Runner
# pickup comes later from the jobs API; no estimate fills a missing measurement.
#
# A missing, extra, duplicated, failed or censored component makes report fail, after keeping the
# full report. No acceptance verdict is made here: the parent compares all four complete times.
set -euo pipefail
export LC_ALL=C

dir=${NOTICES_PROFILE_DIR:?is unset: the first step of the job sets it}
scripts=$(dirname "$(readlink -f "$0")")
root=$(cd "$scripts/../.." && pwd)
part=${NOTICES_PROFILE_PART:?is unset: the matrix sets one explicit production part}
case $part in
  legion_linux | legion_darwin | envoy_infra_linux | envoy_infra_darwin) ;;
  *) echo "notices-profile-job.sh: unknown part $part" >&2; exit 2 ;;
esac

mark() {
  printf '%s\t%s\n' "$1" "$EPOCHREALTIME" >>"$dir/phases.tsv"
}

# state <path>: true only for an absent path or empty directory/file, never a symbolic link.
state() {
  local path=$1 owner entries kib size
  if [ ! -e "$path" ] && [ ! -L "$path" ]; then
    printf '%s: absent\n' "$path"
    return 0
  fi
  owner=$(stat -c '%U:%G mode %a' -- "$path")
  if [ -L "$path" ]; then
    printf '%s: symbolic link, %s\n' "$path" "$owner"
    return 1
  fi
  if [ -d "$path" ]; then
    entries=$( (find "$path" -mindepth 1 2>/dev/null || echo unreadable) | wc -l)
    kib=$( (du -sk -- "$path" 2>/dev/null || true) | cut -f1)
    printf '%s: directory, %s, %s entries, %s KiB\n' "$path" "$owner" "$entries" "$kib"
    [ "$entries" -eq 0 ]
    return
  fi
  size=$(stat -c %s -- "$path")
  printf '%s: file, %s, %s bytes\n' "$path" "$owner" "$size"
  [ "$size" -eq 0 ]
}

preflight() {
  local out=$dir/preflight.txt base path name
  local -a legion_bazel occupied=() identity=()
  mark setup-bazel-done
  shopt -s nullglob dotglob
  legion_bazel=(/tmp/legion-bazel/*)
  shopt -u nullglob dotglob
  {
    printf '# Cold preflight before any Go or Bazel command (%s); part %s\n\n' "$(date -u +%FT%TZ)" "$part"
    echo '## Required empty or absent; nothing is deleted to make this pass'
    for path in "$HOME/go/pkg/mod" "$HOME/.cache/go-build" "$HOME/.cache/bazel" "$HOME/.cache/legion" \
      "$RUNNER_TEMP/bazel-new" /tmp/legion-bazel "${legion_bazel[@]}"; do
      if ! state "$path"; then
        [ "$path" = /tmp/legion-bazel ] || occupied+=("$path")
      fi
    done
    echo
    echo '## Setup and effective cache policy'
    echo 'setup-bazel: restore-cache=false restore-disk-cache=false restore-fills=false'
    echo 'remote_accept_cached=false remote_upload_local_results=false remote_cache=<empty> remote_executor=<empty>'
    echo 'disk_cache=<empty> cache_test_results=false; no backend, bucket, region, role, fill or cache artifact'
    echo 'Go caches start empty; normal reuse within this one part is not reuse between parts.'
    echo "$HOME/.bazelrc, as setup-bazel wrote it (command-line flags override its disk cache):"
    sed 's/^/  /' "$HOME/.bazelrc" 2>/dev/null || echo '  (absent)'
    for name in GOMODCACHE GOCACHE GOPATH GOFLAGS GOPROXY GOTOOLCHAIN GOROOT XDG_CACHE_HOME BUN_INSTALL_CACHE_DIR BAZELISK_HOME; do
      echo "$name=${!name-<unset>}"
    done
    echo
    echo '## Identity-bearing variables: presence only, never their values; every one must be unset'
    for name in ACTIONS_ID_TOKEN_REQUEST_URL ACTIONS_ID_TOKEN_REQUEST_TOKEN AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY \
      AWS_SESSION_TOKEN AWS_ROLE_ARN AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE AWS_SHARED_CREDENTIALS_FILE \
      AWS_CONFIG_FILE AWS_WEB_IDENTITY_TOKEN_FILE LEGION_CACHE_BUCKET LEGION_CACHE_REGION \
      LEGION_CACHE_READER_ROLE LEGION_CACHE_WRITER_ROLE; do
      if [ "${!name+x}" = x ]; then
        echo "$name: set (refused)"
        identity+=("$name")
      else
        echo "$name: unset"
      fi
    done
    echo
    echo '## What .bazelrc passes to the target environment'
    grep -nE -- '--test_env=(HOME|GO[A-Z]*|XDG_[A-Z_]*)([= ]|$)' "$root/.bazelrc" | sed 's/^/  .bazelrc:/' || true
    echo 'XDG_CACHE_HOME is not passed: each test builds go-licenses under its fresh TEST_TMPDIR/HOME.'
  } >"$out"
  if [ "${#occupied[@]}" -gt 0 ] || [ "${#identity[@]}" -gt 0 ]; then
    cat "$out"
    echo "::error::notices-profile-job.sh: cold preflight failed; occupied caches: ${occupied[*]}; set identity variable names: ${identity[*]}" >&2
    return 1
  fi
  base=$(mktemp -d "$RUNNER_TEMP/notices-profile-caches-$part-XXXXXXXX")
  mkdir -- "$base/gomodcache" "$base/gocache" "$base/xdg-cache"
  {
    echo
    echo "## Fresh directories for this matrix leg alone: $base"
    for path in "$base/gomodcache" "$base/gocache" "$base/xdg-cache"; do state "$path"; done
  } >>"$out"
  {
    echo "GOMODCACHE=$base/gomodcache"
    echo "GOCACHE=$base/gocache"
    echo "XDG_CACHE_HOME=$base/xdg-cache"
  } >>"$GITHUB_ENV"
  cat "$out"
  "$scripts/notices-profile.sh" --header >"$dir/components.tsv"
  mark preflight-done
}

manifest() {
  local -a sources=(
    .github/workflows/ci-caches.yaml .github/workflows/cache-upload.yaml .github/workflows/image-candidate.yaml
    .github/actions/setup-bazel/action.yml .github/ci/configurations.json
    .bazelrc .bazelversion .github/scripts/BUILD.bazel .github/scripts/go-release-notices.sh
    .github/scripts/release-build-legion.sh .github/scripts/release-push.sh scripts/go-third-party-notices.sh
    .github/scripts/notices-profile.sh .github/scripts/notices-profile-job.sh .github/scripts/identity-out.sh
    .github/go-release-targets.json .github/agent-secrets-client-targets.json .github/envoy-infra-targets.json
    bazel/sh/checkout.sh bazel/sh/defs.bzl tools/go.mod tools/go.sum go.work go.work.sum MODULE.bazel MODULE.bazel.lock
  )
  local name job
  printf '# Sources, tools, runner and cache settings (%s)\n\n' "$(date -u +%FT%TZ)"
  echo '## Source'
  echo 'production parent: 81d08fb705024318f4a99bcfc76c4dfdc8f3b0b7'
  echo "commit: $(git -C "$root" rev-parse HEAD 2>&1 || true)"
  echo "ref: ${GITHUB_REF-}; workflow: ${GITHUB_WORKFLOW-}; event: ${GITHUB_EVENT_NAME-}; run ${GITHUB_RUN_ID-} attempt ${GITHUB_RUN_ATTEMPT-}; job ${GITHUB_JOB-}; part $part"
  echo "target: //.github/scripts:go_release_notices_$part"
  echo 'sha256 of the files the commands read:'
  (cd "$root" && sha256sum -- "${sources[@]}" 2>&1 | sed 's/^/  /') || true
  echo
  echo '## Tools recorded by the job, without starting another Go or Bazel invocation'
  echo "go (the go-sdk step): $(cat "$dir/go-version.txt" 2>/dev/null || echo 'not recorded')"
  echo 'bazel info after the test (release and output roots):'
  sed 's/^/  /' "$dir/bazel-info.txt" 2>/dev/null || echo '  not recorded'
  echo "bash: ${BASH_VERSION}; jq: $(jq --version 2>/dev/null || echo none)"
  echo
  echo '## Runner'
  for name in ImageOS ImageVersion RUNNER_OS RUNNER_ARCH RUNNER_ENVIRONMENT RUNNER_NAME; do echo "$name: ${!name-<unset>}"; done
  echo "nproc: $(nproc)"
  echo "memory: $(awk '/^MemTotal:/ { print $2, $3 }' /proc/meminfo)"
  echo "cpu: $(awk -F': ' '/^model name/ { print $2; exit }' /proc/cpuinfo)"
  echo "kernel: $(uname -srm)"
  echo "os: $(. /etc/os-release && echo "$PRETTY_NAME")"
  df -h "$RUNNER_TEMP" / 2>&1 | sed 's/^/  /' || true
  echo
  echo '## Cache settings'
  for name in GOMODCACHE GOCACHE GOPATH GOFLAGS GOPROXY GOTOOLCHAIN GOROOT XDG_CACHE_HOME BUN_INSTALL_CACHE_DIR BAZELISK_HOME; do
    echo "$name=${!name-<unset>}"
  done
  for name in bazel-sdk-flags.txt bazel-test-flags.txt; do
    echo "$name (after the rc files):"
    sed 's/^/  /' "$dir/$name" 2>/dev/null || echo '  not recorded'
  done
  job=$(awk '/^  notices:$/ { on = 1; print; next } on && (/^  [a-z][a-z0-9-]*:$/ || /^  #/) { exit } on' "$root/.github/workflows/ci-caches.yaml")
  echo "actions/cache steps in this job: $(grep -c 'actions/cache/' <<<"$job" || true)"
  echo 'this job, as ci-caches.yaml defines it:'
  sed 's/^/  /' <<<"$job"
}

# The BASE population, generated from the very lists the production selector reads. A failed list
# read fails this command rather than silently removing expected rows.
expected_all() {
  local target arch targets arches clients infra
  targets=$("$root/.github/scripts/release-push.sh" legion-targets) || return
  arches=$(jq -er '.envoy[]' "$root/.github/go-release-targets.json") || return
  clients=$(jq -er '.["agent-secrets-client"][]' "$root/.github/agent-secrets-client-targets.json") || return
  infra=$(jq -er '.["envoy-infra"][]' "$root/.github/envoy-infra-targets.json") || return
  for target in $targets; do
    printf 'legion\tbuild\t./cmd/legion\t%s\n' "$target"
    printf 'legion\tnotices\tlegion-%s-%s\t%s\n' "${target%/*}" "${target#*/}" "$target"
  done
  for arch in $arches; do
    printf 'envoy\tnotices\tlegion-envoy-%s\tlinux/%s\n' "$arch" "$arch"
    printf 'envoy\tnotices\tagent-secrets-%s\tlinux/%s\n' "$arch" "$arch"
  done
  for target in $clients; do
    printf 'agent-secrets-client\tbuild\t./cmd/cipher\t%s\n' "$target"
    printf 'agent-secrets-client\tnotices\tagent-secrets-%s-%s\t%s\n' "${target%/*}" "${target#*/}" "$target"
  done
  for target in $infra; do
    printf 'envoy-infra\tbuild\t./cmd/...\t%s\n' "$target"
    printf 'envoy-infra\tnotices\tpulumi-resource-envoy-infra-%s-%s\t%s\n' "${target%/*}" "${target#*/}" "$target"
    printf 'envoy-infra\tnotices\tenvoy-infra-%s-%s\t%s\n' "${target%/*}" "${target#*/}" "$target"
  done
}

expected() {
  expected_all | awk -F'\t' -v part="${part//_/-}" '
    { split($4, platform, "/")
      if (($1 == "legion" || $1 == "envoy-infra") && (platform[1] == "linux" || platform[1] == "darwin")) of = $1 "-" platform[1]
      else if ($1 == "envoy" || $1 == "agent-secrets-client") of = "legion-linux"
      else { print "no production part for " $0 > "/dev/stderr"; bad = 1; next }
      if (of == part) { print; n++ }
    }
    END { if (!n || bad) exit 1 }'
}

# The successful BASE diagnostic's native BEP readers, including timeout lower bounds.
BEP_DEFS='
def ms: if . == null then null else tostring | tonumber / 1000 end;
def secs:
  if type != "string" then null
  elif test("^[0-9]+(\\.[0-9]+)?s$") then rtrimstr("s") | tonumber
  elif test("^[0-9]{4}-") then
    capture("^(?<base>[^.Z]+)(?<frac>\\.[0-9]+)?Z$") as $t
    | ($t.base + "Z" | fromdateiso8601) + (("0" + ($t.frac // "")) | tonumber)
  else null end;
def timeout: (.completed.testTimeout | secs) // (.completed.testTimeoutSeconds | if . == null then null else tostring | tonumber end);
[inputs | fromjson?] as $events
| ($events | map(select(.completed)) | first | timeout) as $timeout
'
BEP_KILL='
| [$events[] | select(.testResult.status == "TIMEOUT") | .testResult
   | ((.testAttemptStart | secs) // (.testAttemptStartMillisEpoch | ms))
   | select(. != null and $timeout != null) | . + $timeout] | max // empty
'
BEP_REPORT='
def s3: if . == null then "not recorded" else (. * 1000 | round / 1000 | tostring) + " s" end;
$events
| ($events | map(select(.started)) | first | .started) as $started
| ($events | map(select(.finished)) | first | .finished) as $finished
| ($events | map(select(.testSummary)) | first | .testSummary) as $summary
| ($events | map(select(.buildMetrics)) | first | .buildMetrics) as $metrics
| ($events | map(select(.optionsParsed)) | first | .optionsParsed) as $options
| (($started.startTime | secs) // ($started.startTimeMillis | ms)) as $begin
| (($finished.finishTime | secs) // ($finished.finishTimeMillis | ms)) as $end
| "invocation: \(if $begin and $end then ($end - $begin) | s3 else "not recorded" end), exit \($finished.exitCode.name // "not recorded"); the target'"'"'s timeout: \($timeout | s3)",
  ($events | map(select(.testResult)) | .[]
    | ((.testResult.testAttemptStart | secs) // (.testResult.testAttemptStartMillisEpoch | ms)) as $start
    | ((.testResult.testAttemptDuration | secs) // (.testResult.testAttemptDurationMillis | ms)) as $length
    | "test \(.id.testResult.label) run \(.id.testResult.run) attempt \(.id.testResult.attempt): \(.testResult.status)",
      "  before the attempt (Bazel loading, analysis and the build of its inputs): \(if $begin and $start then ($start - $begin) | s3 else "not recorded" end)",
      "  the attempt (the test body): \($length | s3)",
      "  after the attempt (to the invocation end): \(if $end and $start and $length then ($end - $start - $length) | s3 else "not recorded" end)",
      "  cached locally: \(.testResult.cachedLocally // false); cached remotely: \(.testResult.executionInfo.cachedRemotely // false); strategy: \(.testResult.executionInfo.strategy // "not recorded")"),
  "test summary: \($summary.overallStatus // "not recorded"), total run \((($summary.totalRunDuration | secs) // ($summary.totalRunDurationMillis | ms)) | s3)",
  "timing metrics: \($metrics.timingMetrics // "not recorded" | tojson)",
  "actions: \($metrics.actionSummary | if . then {actionsCreated, actionsExecuted} | tojson else "not recorded" end)",
  "runners: \($metrics.actionSummary.runnerCount // [] | map("\(.name)=\(.count)") | join(", "))",
  "local action cache: \($metrics.actionSummary.actionCacheStatistics // "not recorded" | tojson)",
  "explicit options: \($options.explicitCmdLine // [] | join(" "))",
  "options with the rc files: \($options.cmdLine // [] | join(" "))"
'

report() {
  local components=$dir/components.tsv expect=$dir/population-expected.tsv kill=0 status=0
  echo "# Independently cold notices part: $part ($(date -u +%FT%TZ))"
  echo 'Acceptance is evaluated later over four complete paths: each <=480 s; sum <=1095.4 s. Test-body times are not complete times.'
  echo
  echo '## Job phases (including setup and the SDK, separate from the test body)'
  if [ -s "$dir/phases.tsv" ]; then
    if ! awk -F'\t' '
      NR == 1 { next }
      { if (seen) printf "  %-44s %10.3f s\n", prev " -> " $1, $2 - at
        seen = 1; prev = $1; at = $2; t[$1] = $2; count[$1]++ }
      END {
        if (count["job-first-step"] == 1 && count["bazel-test-end"] == 1 && t["bazel-test-end"] >= t["job-first-step"])
          printf "  in-job cold work path, job-first-step -> bazel-test-end: %.3f s\n", t["bazel-test-end"] - t["job-first-step"]
        else { print "  in-job cold work path: not complete (missing, duplicate or unordered marks)"; bad = 1 }
        print "  runner pickup: not recorded; read jobs API created_at -> started_at later"
        print "  after Bazel, not part of complete time: test-log collection, report generation and artifact upload"
        exit bad
      }' "$dir/phases.tsv"; then status=1; fi
  else
    echo '  no phases.tsv; complete time is not recorded'
    status=1
  fi
  echo
  echo "## Bazel test invocation (exit: $(cat "$dir/bazel-test-exit" 2>/dev/null || echo 'not recorded'))"
  if [ -s "$dir/bep-test.json" ]; then
    jq -n -R -r "$BEP_DEFS| $BEP_REPORT" "$dir/bep-test.json" | sed 's/^/  /' || status=1
    kill=$(jq -n -R -r "$BEP_DEFS $BEP_KILL" "$dir/bep-test.json" 2>/dev/null || true)
    if [ -n "$kill" ]; then echo "  timeout signal at epoch $kill; begun-only commands are lower bounds"; fi
    kill=${kill:-0}
    if ! jq -n -R -e --arg label "//.github/scripts:go_release_notices_$part" '
      [inputs | fromjson?] as $e
      | [$e[] | select(.testResult)] as $r
      | ($r | length) == 1 and $r[0].id.testResult.label == $label
        and $r[0].testResult.status == "PASSED"
        and ($r[0].testResult.cachedLocally // false) == false
        and ($r[0].testResult.executionInfo.cachedRemotely // false) == false
        and ([$e[] | select(.finished.exitCode.name == "SUCCESS")] | length) == 1
      ' "$dir/bep-test.json" >/dev/null; then
      echo '  INVALID: expected exactly one successful uncached attempt of this part and a successful invocation'
      status=1
    fi
  else
    echo '  no build events: no complete test measurement'
    status=1
  fi
  [ "$(cat "$dir/bazel-test-exit" 2>/dev/null)" = 0 ] || status=1
  expected >"$expect" || return 1
  echo
  echo "## Every release build and notices script of this part (expected: $(wc -l <"$expect") rows)"
  if [ ! -s "$components" ]; then
    echo '  no components.tsv; no population can pass'
    return 1
  fi
  if ! awk -F'\t' -v kill="$kill" '
    FILENAME == ARGV[1] { n++; key[n] = $1 SUBSEP $2 SUBSEP $3 SUBSEP $4; row[n] = $0; if (want[key[n]]++) malformed++; next }
    FNR == 1 { if (NF != 20 || $1 != "event") malformed++; next }
    NF != 20 || ($1 != "begin" && $1 != "end") { malformed++; next }
    {
      stamp = ($1 == "end") ? $13 + $17 : $13; if (stamp > last) last = stamp
      if ($1 == "begin") allbegin[$2]++; else { allend[$2]++; if ($18 != "exit:0") records_failed++ }
    }
    $4 != "step" || $3 != "-" { next }
    { k = $6 SUBSEP $10 SUBSEP $11 SUBSEP $7 "/" $8
      if (!(k in want) && !(k in extra)) { extra[k] = 1; extras[++x] = $6 " " $10 " " $11 " " $7 "/" $8 }
    }
    $1 == "begin" { began[k] = $13; nb[k]++; cgo[k] = $9 }
    $1 == "end" { ended[k] = 1; ne[k]++; el[k] = $14; us[k] = $15; sy[k] = $16; out[k] = $18 }
    END {
      if (kill + 0 > last) last = kill + 0
      printf "  %-20s %-7s %-44s %-12s %-5s %11s %10s %10s  %s\n", "family", "op", "subject", "platform", "cgo", "elapsed_s", "user_s", "sys_s", "outcome"
      for (i = 1; i <= n; i++) {
        k = key[i]; split(row[i], f, "\t")
        if (k in ended) {
          printf "  %-20s %-7s %-44s %-12s %-5s %11s %10s %10s  %s\n", f[1], f[2], f[3], f[4], cgo[k], el[k], us[k], sy[k], out[k]
          done++; total += el[k]; user += us[k]; sys += sy[k]; byop[f[2]] += el[k]
          if (out[k] != "exit:0") failed++
          if (nb[k] != 1 || ne[k] != 1) { print "  INVALID row multiplicity: " row[i] ", begins=" nb[k] ", ends=" ne[k]; duplicate++ }
        } else if (k in began) {
          printf "  %-20s %-7s %-44s %-12s %-5s %11s %10s %10s  %s\n", f[1], f[2], f[3], f[4], cgo[k], sprintf(">=%.3f", last - began[k]), "-", "-", "censored: begun, never ended (lower bound)"
          censored++
        } else {
          printf "  %-20s %-7s %-44s %-12s %-5s %11s %10s %10s  %s\n", f[1], f[2], f[3], f[4], "-", "-", "-", "-", "not reached"
          missing++
        }
      }
      printf "  ended: %d of %d (%d failed); censored: %d; not reached: %d\n", done, n, failed, censored, missing
      printf "  summed elapsed of ended rows: %.3f s (builds %.3f s, notices scripts %.3f s), user %.3f s, sys %.3f s; NOT complete time\n", total, byop["build"], byop["notices"], user, sys
      for (i = 1; i <= x; i++) print "  a record the lists do not name: " extras[i]
      for (id in allbegin) if (allbegin[id] != 1 || allend[id] != 1) { print "  incomplete or duplicate command id: " id; unpaired++ }
      for (id in allend) if (!(id in allbegin)) { print "  end without begin: " id; unpaired++ }
      printf "  record integrity: %d malformed, %d unpaired/duplicate ids, %d failed commands, %d extra release rows\n", malformed, unpaired, records_failed, x
      exit (done != n || failed || censored || missing || x || duplicate || malformed || unpaired || records_failed)
    }' "$expect" "$components"; then status=1; fi
  echo
  echo "## Each notices script's operations (elapsed seconds; the rest is its own awk, sort and writing)"
  awk -F'\t' '
    BEGIN { ops = "go-env build-go-licenses module-list check report deps"; nops = split(ops, op, " ") }
    FNR == 1 { next }
    $4 != "step" { next }
    $3 == "-" && $10 == "notices" && $1 == "begin" { order[++n] = $2; name[$2] = $11; plat[$2] = $7 "/" $8; next }
    $3 == "-" && $10 == "notices" { tot[$2] = $14; res[$2] = $18; next }
    $3 == "-" { next }
    $1 == "begin" { open[$2] = $3 SUBSEP $10; next }
    { delete open[$2]; t[$3, $10] += $14; sum[$3] += $14
      all[$10] += $14; alluser[$10] += $15; allsys[$10] += $16; alln[$10]++
      if ($18 != "exit:0") bad[$3, $10] = $18 }
    END {
      for (id in open) { split(open[id], p, SUBSEP); cut[p[1], p[2]] = 1 }
      printf "  %-44s %-12s", "archive", "platform"
      for (i = 1; i <= nops; i++) printf " %17s", op[i]
      printf " %9s %10s  %s\n", "rest", "total", "outcome"
      for (j = 1; j <= n; j++) {
        id = order[j]; printf "  %-44s %-12s", name[id], plat[id]
        for (i = 1; i <= nops; i++) {
          v = ((id, op[i]) in t) ? sprintf("%.3f", t[id, op[i]]) : "-"
          if ((id, op[i]) in cut) v = v "(censored)"
          if ((id, op[i]) in bad) v = v "(" bad[id, op[i]] ")"
          printf " %17s", v
        }
        if (id in tot) printf " %9.3f %10.3f  %s\n", tot[id] - sum[id], tot[id], res[id]
        else printf " %9s %10s  %s\n", "-", "-", "censored or not ended"
      }
      print "  over every archive:"
      for (i = 1; i <= nops; i++) if (op[i] in all)
        printf "    %-18s %4d runs, elapsed %10.3f s, user %10.3f s, sys %10.3f s\n", op[i], alln[op[i]], all[op[i]], alluser[op[i]], allsys[op[i]]
    }' "$components"
  echo
  echo '## Compiler, assembler, cgo and linker work (summed real time exceeds wall time for parallel tools)'
  awk -F'\t' -v kill="$kill" '
    FNR == 1 { next }
    $1 == "begin" {
      up[$2] = $3
      if ($4 == "step" && $3 == "-") desc[$2] = $6 " " $10 " " $11 " " $7 "/" $8
      if ($4 == "tool") { open[$2] = $10 " " $11 " " $7 "/" $8; opened[$2] = $13 }
      if ($13 > last) last = $13
      next
    }
    { stamp = $13 + $17; if (stamp > last) last = stamp }
    $4 != "tool" { next }
    {
      delete open[$2]
      top = $3; while ((top in up) && up[top] != "-") top = up[top]
      k = ((top in desc) ? desc[top] : "(no release step)") SUBSEP $5 SUBSEP $10 SUBSEP $7 "/" $8
      if (!(k in n)) keys[++nk] = k
      n[k]++; el[k] += $14; us[k] += $15; sy[k] += $16
      kn[$10]++; kel[$10] += $14; kus[$10] += $15; ksy[$10] += $16
      if ($14 > kmax[$10]) kmax[$10] = $14
      if ($18 != "exit:0") kbad[$10]++
      if ($12 != "-") { if ($12 in seen) { repeats[$10]++; again[$12] = $10 " " $11 " " $7 "/" $8 } else { seen[$12] = 1; distinct[$10]++ } }
      cost += $17 - $14; costn++
    }
    END {
      if (kill + 0 > last) last = kill + 0
      print "  by release step (family, op, subject, platform), path, tool kind and platform:"
      for (i = 1; i <= nk; i++) {
        split(keys[i], f, SUBSEP)
        printf "    %-64s %-26s %-8s %-12s %6d runs, elapsed %10.3f s, user %10.3f s, sys %9.3f s\n", f[1], f[2], f[3], f[4], n[keys[i]], el[keys[i]], us[keys[i]], sy[keys[i]]
      }
      print "  by tool kind:"
      for (kind in kn)
        printf "    %-8s %6d runs (%d failed), elapsed %10.3f s (longest %.3f s), user %10.3f s, sys %9.3f s, %d action IDs, %d runs repeating an action ID already run\n", kind, kn[kind], kbad[kind], kel[kind], kmax[kind], kus[kind], ksy[kind], distinct[kind], repeats[kind]
      for (b in again) print "    repeated action ID " b ": " again[b]
      for (id in open) printf "    censored: %s, begun, never ended, >=%.3f s\n", open[id], last - opened[id]
      if (costn) printf "  the profiler'"'"'s own time around the tools (span_s less elapsed_s): %.3f s over %d runs, %.4f s a run\n", cost, costn, cost / costn
    }' "$components"
  echo
  echo '## The 25 longest tool runs (elapsed seconds, tool, package, platform)'
  awk -F'\t' '$1 == "end" && $4 == "tool" { printf "%s\t%s\t%s\t%s/%s\n", $14, $10, $11, $7, $8 }' "$components" |
    sort -t "$(printf '\t')" -k1,1gr | awk 'NR <= 25 { print "  " $0 }'
  echo
  if [ "$status" = 0 ]; then echo 'Record completeness: valid (not a timing acceptance verdict).'
  else echo 'Record completeness: INVALID; retain every row and resolve before a timing verdict.'; fi
  return "$status"
}

case ${1-} in
  mark) mark "${2:?usage: notices-profile-job.sh mark <name>}" ;;
  preflight) preflight ;;
  expected) expected ;;
  report)
    mark report-start
    manifest >"$dir/manifest.txt"
    status=0
    report >"$dir/report.txt" || status=$?
    mark report-done
    awk -F'\t' '$1 == "report-start" { start = $2 } $1 == "report-done" { printf "\nReport generation after Bazel (report-start -> report-done): %.3f s\nArtifact upload: not recorded; read its step times from jobs API later.\n", $2 - start }' \
      "$dir/phases.tsv" >>"$dir/report.txt"
    cat "$dir/manifest.txt" "$dir/report.txt"
    exit "$status"
    ;;
  *) echo 'usage: notices-profile-job.sh mark <name> | preflight | expected | report' >&2; exit 2 ;;
esac
