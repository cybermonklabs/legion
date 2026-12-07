#!/usr/bin/env bash
# The steps of ci-caches.yaml's notices diagnostic around its `bazel test`: the uncached baseline
# of //.github/scripts:go_release_notices, whose commands .github/scripts/notices-profile.sh times
# inside the target.
#
#   notices-profile-job.sh mark <name>
#   notices-profile-job.sh preflight
#   notices-profile-job.sh report
#
# Each reads NOTICES_PROFILE_DIR, the directory the job uploads, and writes only there and to
# GITHUB_ENV.
#
# mark <name>: appends `<name> <epoch seconds>` to phases.tsv. The job's first step writes the
#   file's first mark itself, before the checkout that brings this script, and each later step
#   marks its own end, so the report gives each step's time with the runner's time between steps in
#   it, and the in-job total. The runner's pickup of the job, before its first step, and the
#   artifact upload, its last step, are outside every mark: the run's jobs API gives both
#   (created_at to started_at, and the upload step's own times).
#
# preflight: before the job's first Bazel or Go command. Fails unless each cache the runner could
#   hand the build is empty or absent: ~/go/pkg/mod, ~/.cache/go-build and each entry of
#   /tmp/legion-bazel (setup-bazel's repository caches and its Go and Bun caches, which this job
#   restores nothing into). Records their state, the state of every other cache a run could read,
#   the variables that would name a role or a remote cache (set or unset, never a value), and what
#   .bazelrc passes to the target's environment, in preflight.txt. Then makes GOMODCACHE, GOCACHE
#   and XDG_CACHE_HOME new empty directories of this job's own, records them, exports them to the
#   later steps, and writes components.tsv's header. XDG_CACHE_HOME is set before the first Bazel
#   command because Bazel's output user root follows it: one root for every command of the job,
#   which bazel-info.txt then names.
#
# report: after the target, whatever its outcome. Writes manifest.txt (the commit and the sha256 of
#   each file the run reads, the Go and Bazel versions, the runner, every cache setting and this
#   job's own definition) and report.txt, and prints the report: the job's phases; Bazel's
#   invocation split at the test attempt (build before it, the test body, the end after it) from
#   its build events; every release build and notices script the target lists against the records,
#   a missing one named as not reached and a begun one as censored; each notices script's
#   operations; the compiler and linker work by release step and by tool; and the totals. Every
#   time it prints is one a record or Bazel measured: none is filled in.
set -euo pipefail
export LC_ALL=C

dir=${NOTICES_PROFILE_DIR:?is unset: the first step of the job sets it}
scripts=$(dirname "$(readlink -f "$0")")
root=$(cd "$scripts/../.." && pwd)

mark() {
  printf '%s\t%s\n' "$1" "$EPOCHREALTIME" >>"$dir/phases.tsv"
}

# state <path>: one line saying what is at <path>, and true where nothing is: absent, or an empty
# directory or file. A symbolic link is never empty: it can lead to a cache.
state() {
  local path=$1 owner entries kib size
  if [ ! -e "$path" ] && [ ! -L "$path" ]; then
    printf '%s: absent\n' "$path"
    return 0
  fi
  owner=$(stat -c '%U:%G mode %a' -- "$path")
  if [ -L "$path" ]; then
    printf '%s: symbolic link to %s, %s\n' "$path" "$(readlink -- "$path")" "$owner"
    return 1
  fi
  if [ -d "$path" ]; then
    # An entry find or du cannot read is still counted where it can be listed; a failure is no
    # empty directory.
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
  local -a legion_bazel occupied=()
  mark setup-bazel-done
  shopt -s nullglob dotglob
  legion_bazel=(/tmp/legion-bazel/*)
  shopt -u nullglob dotglob
  {
    printf '# The caches a run could read, before the job'\''s first Bazel or Go command (%s)\n\n' "$(date -u +%FT%TZ)"
    echo "## Each must be empty or absent"
    for path in "$HOME/go/pkg/mod" "$HOME/.cache/go-build" /tmp/legion-bazel "${legion_bazel[@]}"; do
      if ! state "$path"; then
        [ "$path" = /tmp/legion-bazel ] || occupied+=("$path")
      fi
    done
    echo
    echo "## Recorded, not required: the other caches and settings a run could read"
    for path in "$HOME/.cache" "$HOME/.cache/bazel" "$HOME/.cache/legion" "$HOME/go" \
      "$RUNNER_TEMP/bazel-new" "$RUNNER_TEMP/bazel-invocation" "$HOME/.bazelrc"; do
      state "$path" || true
    done
    echo "Each entry of $HOME/.cache:"
    shopt -s nullglob dotglob
    for path in "$HOME/.cache"/*; do
      state "$path" | sed 's/^/  /' || true
    done
    shopt -u nullglob dotglob
    echo "$HOME/.bazelrc, as setup-bazel wrote it:"
    sed 's/^/  /' "$HOME/.bazelrc" 2>/dev/null || echo "  (absent)"
    echo "The environment's Go, Bazel and Bun settings:"
    env | grep -E '^(GO[A-Z0-9_]*|CGO_ENABLED|XDG_[A-Z_]*|BAZEL[A-Z_]*|BUN_[A-Z_]*)=' | sort | sed 's/^/  /' || true
    echo
    echo "## The variables that would name a role, a sign-in or a remote cache (set or unset; never a value)"
    for name in ACTIONS_ID_TOKEN_REQUEST_URL ACTIONS_ID_TOKEN_REQUEST_TOKEN AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY \
      AWS_SESSION_TOKEN AWS_ROLE_ARN AWS_REGION AWS_DEFAULT_REGION LEGION_CACHE_BUCKET LEGION_CACHE_REGION \
      LEGION_CACHE_READER_ROLE LEGION_CACHE_WRITER_ROLE; do
      if [ -n "${!name:-}" ]; then echo "$name: set"; else echo "$name: unset"; fi
    done
    echo
    echo "## What .bazelrc passes to the target's environment"
    grep -nE -- '--test_env=(HOME|GO[A-Z]*|XDG_[A-Z_]*)([= ]|$)' "$root/.bazelrc" | sed 's/^/  .bazelrc:/' || true
    if ! grep -qE -- '--test_env=XDG_CACHE_HOME([= ]|$)' "$root/.bazelrc"; then
      echo "XDG_CACHE_HOME: no --test_env line names it, so the target does not see the job's: scripts/go-third-party-notices.sh"
      echo "  keeps go-licenses under the test's HOME, which test --test_env=HOME= makes \$TEST_TMPDIR, new for each run."
    fi
  } >"$out"
  if [ "${#occupied[@]}" -gt 0 ]; then
    cat "$out"
    echo "::error::notices-profile-job.sh: a cache the build could read is not empty: ${occupied[*]} (preflight.txt has each one's state)" >&2
    exit 1
  fi

  base=$RUNNER_TEMP/notices-profile-caches
  mkdir -- "$base" "$base/gomodcache" "$base/gocache" "$base/xdg-cache"
  {
    echo
    echo "## New, this job's own, exported to the later steps"
    for path in "$base/gomodcache" "$base/gocache" "$base/xdg-cache"; do
      state "$path"
    done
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
    .github/workflows/ci-caches.yaml .github/workflows/cache-upload.yaml .github/actions/setup-bazel/action.yml
    .bazelrc .bazelversion .github/scripts/BUILD.bazel .github/scripts/go-release-notices.sh
    .github/scripts/release-build-legion.sh .github/scripts/release-push.sh scripts/go-third-party-notices.sh
    .github/scripts/notices-profile.sh .github/scripts/notices-profile-job.sh .github/scripts/identity-out.sh
    .github/go-release-targets.json .github/agent-secrets-client-targets.json .github/envoy-infra-targets.json
    bazel/sh/checkout.sh bazel/sh/defs.bzl tools/go.mod tools/go.sum go.work go.work.sum MODULE.bazel
    MODULE.bazel.lock
  )
  local name job
  printf '# The run'\''s sources, tools, runner and cache settings (%s)\n\n' "$(date -u +%FT%TZ)"
  echo "## Source"
  echo "commit: $(git -C "$root" rev-parse HEAD 2>&1 || true)"
  echo "ref: ${GITHUB_REF-}; workflow: ${GITHUB_WORKFLOW-}; event: ${GITHUB_EVENT_NAME-}; run ${GITHUB_RUN_ID-} attempt ${GITHUB_RUN_ATTEMPT-}; job ${GITHUB_JOB-}"
  echo "paths changed in the checkout since it was made: $( (git -C "$root" status --porcelain 2>&1 || true) | wc -l)"
  echo "sha256 of the files the run's commands read:"
  (cd "$root" && sha256sum -- "${sources[@]}" 2>&1 | sed 's/^/  /') || true
  echo
  echo "## Tools"
  echo "go (the go-sdk step): $(cat "$dir/go-version.txt" 2>/dev/null || echo 'not recorded: the step did not run')"
  echo "go (GOROOT): $("${GOROOT:-/nonexistent}/bin/go" version 2>/dev/null || echo 'none')"
  echo "bazel --version: $(bazel --version 2>/dev/null || echo 'none')"
  echo "bazel info after the test:"
  sed 's/^/  /' "$dir/bazel-info.txt" 2>/dev/null || echo "  not recorded: the test step did not reach it"
  echo "bash: ${BASH_VERSION}; jq: $(jq --version 2>/dev/null || echo none)"
  echo
  echo "## Runner"
  for name in ImageOS ImageVersion RUNNER_OS RUNNER_ARCH RUNNER_ENVIRONMENT RUNNER_NAME; do
    echo "$name: ${!name-<unset>}"
  done
  echo "nproc: $(nproc)"
  echo "memory: $(awk '/^MemTotal:/ { print $2, $3 }' /proc/meminfo)"
  echo "cpu: $(awk -F': ' '/^model name/ { print $2; exit }' /proc/cpuinfo)"
  echo "kernel: $(uname -srm)"
  echo "os: $(. /etc/os-release && echo "$PRETTY_NAME")"
  echo "disk:"
  df -h "$RUNNER_TEMP" / 2>&1 | sed 's/^/  /' || true
  echo
  echo "## Cache settings"
  for name in GOMODCACHE GOCACHE GOPATH GOFLAGS GOPROXY GOTOOLCHAIN GOROOT XDG_CACHE_HOME BUN_INSTALL_CACHE_DIR \
    BAZELISK_HOME; do
    echo "$name=${!name-<unset>}"
  done
  echo "bazel test's flags (bazel-test-flags.txt), after the rc files' (bazel-test.log's --announce_rc lines):"
  sed 's/^/  /' "$dir/bazel-test-flags.txt" 2>/dev/null || echo "  not recorded: the test step did not run"
  echo "$HOME/.bazelrc:"
  sed 's/^/  /' "$HOME/.bazelrc" 2>/dev/null || echo "  (absent)"
  # From the job's key to the next job's, or to the comment above it.
  job=$(awk '/^  notices:$/ { on = 1; print; next } on && (/^  [a-z][a-z0-9-]*:$/ || /^  #/) { exit } on' \
    "$root/.github/workflows/ci-caches.yaml")
  echo "actions/cache steps in this job: $(grep -c 'actions/cache/' <<<"$job" || true)"
  echo "this job, as ci-caches.yaml defines it:"
  sed 's/^/  /' <<<"$job"
}

# The release builds and notices scripts go-release-notices.sh runs, one line each in its order:
# family, operation, subject, platform. The lists are the ones the script reads; the rows are its
# loops'.
expected() {
  local target arch
  while IFS= read -r target; do
    printf 'legion\tbuild\t./cmd/legion\t%s\n' "$target"
    printf 'legion\tnotices\tlegion-%s-%s\t%s\n' "${target%/*}" "${target#*/}" "$target"
  done < <("$root/.github/scripts/release-push.sh" legion-targets)
  for arch in $(jq -r '.envoy[]' "$root/.github/go-release-targets.json"); do
    printf 'envoy\tnotices\tlegion-envoy-%s\tlinux/%s\n' "$arch" "$arch"
    printf 'envoy\tnotices\tagent-secrets-%s\tlinux/%s\n' "$arch" "$arch"
  done
  for target in $(jq -r '.["agent-secrets-client"][]' "$root/.github/agent-secrets-client-targets.json"); do
    printf 'agent-secrets-client\tbuild\t./cmd/cipher\t%s\n' "$target"
    printf 'agent-secrets-client\tnotices\tagent-secrets-%s-%s\t%s\n' "${target%/*}" "${target#*/}" "$target"
  done
  for target in $(jq -r '.["envoy-infra"][]' "$root/.github/envoy-infra-targets.json"); do
    printf 'envoy-infra\tbuild\t./cmd/...\t%s\n' "$target"
    printf 'envoy-infra\tnotices\tpulumi-resource-envoy-infra-%s-%s\t%s\n' "${target%/*}" "${target#*/}" "$target"
    printf 'envoy-infra\tnotices\tenvoy-infra-%s-%s\t%s\n' "${target%/*}" "${target#*/}" "$target"
  done
}

# The build events of the test invocation: its start and end, each test attempt, and Bazel's own
# metrics and options. A time is RFC 3339 (Bazel 8's *Time fields), milliseconds (the older *Millis
# ones), or a Duration ("12.5s"). Each line is read on its own, so a last line a killed Bazel left
# half written costs that event alone.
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
# The time Bazel signalled a test it timed out: the attempt's start plus the target's timeout. Its
# process wrapper starts the timer after Bazel takes that start, so a command begun at b and not
# ended had run no less than this time less b. Empty where no attempt timed out.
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
  local components=$dir/components.tsv expect kill=0
  echo "# The uncached notices baseline: report ($(date -u +%FT%TZ))"
  echo
  echo "## The job's phases (phases.tsv: each line is the time from the mark before it to its own)"
  if [ -s "$dir/phases.tsv" ]; then
    awk -F'\t' '
      NR == 1 { next }
      { if (seen) printf "  %-44s %10.3f s\n", prev " -> " $1, $2 - at; else first = $2
        seen = 1; prev = $1; at = $2; t[$1] = $2 }
      END {
        if ("bazel-test-end" in t) printf "  in-job cold work path, job-first-step -> bazel-test-end: %.3f s\n", t["bazel-test-end"] - first
        else print "  in-job cold work path: not complete (no bazel-test-end mark)"
        print "  not in any mark: the runner pickup (the jobs API, created_at -> started_at) and the artifact upload (its step'"'"'s own times)"
      }' "$dir/phases.tsv"
  else
    echo "  no phases.tsv"
  fi
  echo
  echo "## Bazel's test invocation (bep-test.json; the exit status of bazel test: $(cat "$dir/bazel-test-exit" 2>/dev/null || echo 'not recorded'))"
  if [ -s "$dir/bep-test.json" ]; then
    jq -n -R -r "$BEP_DEFS| $BEP_REPORT" "$dir/bep-test.json" | sed 's/^/  /' || echo "  the build events could not be read (jq's error is above)"
    kill=$(jq -n -R -r "$BEP_DEFS $BEP_KILL" "$dir/bep-test.json" 2>/dev/null || true)
    if [ -n "$kill" ]; then
      echo "  Bazel timed the test out and signalled it at $(date -u -d "@$kill" +%FT%T.%3NZ 2>/dev/null || echo "$kill"): a command begun before that and never ended ran no less than to it"
    fi
    kill=${kill:-0}
  else
    echo "  no build events: the test step did not start Bazel's invocation"
  fi
  echo
  if [ ! -s "$components" ] || [ "$(wc -l <"$components")" -le 1 ]; then
    echo "## No component records: the target wrote none (components.tsv is absent or holds its header alone)"
    return 0
  fi
  expect=$dir/population-expected.tsv
  expected >"$expect"
  echo "## Every release build and notices script the target lists (expected: $(wc -l <"$expect") rows, population-expected.tsv, from the target lists)"
  awk -F'\t' -v kill="$kill" '
    FILENAME == ARGV[1] { n++; key[n] = $1 SUBSEP $2 SUBSEP $3 SUBSEP $4; row[n] = $0; want[key[n]] = 1; next }
    FNR == 1 { next }
    { stamp = ($1 == "end") ? $13 + $17 : $13; if (stamp > last) last = stamp }
    $4 != "step" || $3 != "-" { next }
    { k = $6 SUBSEP $10 SUBSEP $11 SUBSEP $7 "/" $8 }
    $1 == "begin" { began[k] = $13; cgo[k] = $9; if (!(k in want) && !(k in extra)) { extra[k] = 1; extras[++x] = $6 " " $10 " " $11 " " $7 "/" $8 } }
    $1 == "end" { ended[k] = 1; el[k] = $14; us[k] = $15; sy[k] = $16; out[k] = $18 }
    END {
      if (kill + 0 > last) last = kill + 0
      printf "  %-20s %-7s %-44s %-12s %-5s %11s %10s %10s  %s\n", "family", "op", "subject", "platform", "cgo", "elapsed_s", "user_s", "sys_s", "outcome"
      for (i = 1; i <= n; i++) {
        k = key[i]; split(row[i], f, "\t")
        if (k in ended) {
          printf "  %-20s %-7s %-44s %-12s %-5s %11s %10s %10s  %s\n", f[1], f[2], f[3], f[4], cgo[k], el[k], us[k], sy[k], out[k]
          done++; total += el[k]; user += us[k]; sys += sy[k]; byop[f[2]] += el[k]
          if (out[k] != "exit:0") failed++
        } else if (k in began) {
          printf "  %-20s %-7s %-44s %-12s %-5s %11s %10s %10s  %s\n", f[1], f[2], f[3], f[4], cgo[k], sprintf(">=%.3f", last - began[k]), "-", "-", "censored: begun, never ended (a lower bound: to Bazel'"'"'s timeout signal, or to the run'"'"'s last record where later)"
          censored++
        } else {
          printf "  %-20s %-7s %-44s %-12s %-5s %11s %10s %10s  %s\n", f[1], f[2], f[3], f[4], "-", "-", "-", "-", "not reached"
          missing++
        }
      }
      printf "  ended: %d of %d (%d failed); censored: %d; not reached: %d\n", done, n, failed, censored, missing
      printf "  summed elapsed of the ended rows: %.3f s (builds %.3f s, notices scripts %.3f s), user %.3f s, sys %.3f s\n", total, byop["build"], byop["notices"], user, sys
      for (i = 1; i <= x; i++) print "  a record the lists do not name: " extras[i]
    }' "$expect" "$components"
  echo "  (the records list $(awk -F'\t' '$1 == "end" { n++ } END { print n + 0 }' "$components") ended and $(awk -F'\t' '$1 == "begin" { n++ } END { print n + 0 }' "$components") begun commands in all)"
  echo
  echo "## Each notices script's operations (the rest is its own awk, sort and writing; elapsed seconds)"
  awk -F'\t' '
    BEGIN { ops = "go-env build-go-licenses module-list check report deps"; nops = split(ops, op, " ") }
    FNR == 1 { next }
    $4 != "step" { next }
    $3 == "-" && $10 == "notices" && $1 == "begin" { order[++n] = $2; name[$2] = $11; plat[$2] = $7 "/" $8; next }
    $3 == "-" && $10 == "notices" { tot[$2] = $14; res[$2] = $18; next }
    $3 == "-" { next }
    $1 == "begin" { open[$2] = $3 SUBSEP $10; next }
    {
      delete open[$2]
      t[$3, $10] += $14; sum[$3] += $14
      all[$10] += $14; alluser[$10] += $15; allsys[$10] += $16; alln[$10]++
      if ($18 != "exit:0") bad[$3, $10] = $18
    }
    END {
      for (id in open) { split(open[id], p, SUBSEP); cut[p[1], p[2]] = 1 }
      printf "  %-44s %-12s", "archive", "platform"
      for (i = 1; i <= nops; i++) printf " %17s", op[i]
      printf " %9s %10s  %s\n", "rest", "total", "outcome"
      for (j = 1; j <= n; j++) {
        id = order[j]
        printf "  %-44s %-12s", name[id], plat[id]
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
      for (i = 1; i <= nops; i++)
        if (op[i] in all) printf "    %-18s %4d runs, elapsed %10.3f s, user %10.3f s, sys %10.3f s\n", op[i], alln[op[i]], all[op[i]], alluser[op[i]], allsys[op[i]]
    }' "$components"
  echo
  echo "## The compiler, assembler, cgo and linker work (go -toolexec records; summed real time exceeds wall time where go ran tools in parallel)"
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
      print "  by release step (family, op, subject, platform), the path its tools ran under, tool kind and the tool'"'"'s platform:"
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
  echo "## The 25 longest tool runs (elapsed seconds, tool, package, platform)"
  awk -F'\t' '$1 == "end" && $4 == "tool" { printf "%s\t%s\t%s\t%s/%s\n", $14, $10, $11, $7, $8 }' "$components" |
    sort -t "$(printf '\t')" -k1,1gr | awk 'NR <= 25 { print "  " $0 }'
}

case ${1-} in
  mark)
    mark "${2:?usage: notices-profile-job.sh mark <name>}"
    ;;
  preflight)
    preflight
    ;;
  report)
    mark report-start
    manifest >"$dir/manifest.txt"
    report >"$dir/report.txt"
    cat "$dir/manifest.txt" "$dir/report.txt"
    mark report-done
    ;;
  *)
    echo "usage: notices-profile-job.sh mark <name> | preflight | report" >&2
    exit 2
    ;;
esac
