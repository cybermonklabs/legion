#!/usr/bin/env bash
# bazel/prepush.sh <commit> <ref>: the check a pod's push step runs on each pushed commit
# (packages/daemon/docker/githooks/prepush-check, whose header holds the contract this script
# keeps). It runs the tests CI's pull_request route selects for the commit, less those a pod cannot
# run, and gives the push step its verdict as its exit status:
#   0  every test it ran passed;
#   1  a test ran and failed (each label also goes to PREPUSH_FAILURE_MARKER), and nothing else;
#   3  incomplete: the selection could not be made, or a test did not end (the deadline, a timeout,
#      Bazel stopped for a reason that is no test's failure). The push goes on.
#
# The selection is CI's own, as .github/workflows/ci.yaml's targets job makes it: bazel-diff's
# impacted targets between the commit and its merge base with <ref>
# (.github/scripts/ci-targets/impacted.sh), then `targets.py select --route pull_request`, which
# widens to every test where the change touches a file a run of ci.yaml executes and leaves out the
# tests tagged slow and merge-group-placement. Of that selection it leaves out each test a pod cannot
# run, and counts them by reason:
#   browser, requires-docker   a browser container or the test Docker, which only a CI leg starts;
#   external                   a job's servers (its Postgres, its NATS) or the network;
#   block-network              a network namespace of its own, which gVisor refuses linux-sandbox
#                              (docs/testing/running-tests-with-bazel.md);
#   requires-userns, leg-prepare, leg-variable
#                              what .github/scripts/ci-leg.sh prepares for a leg: the user
#                              namespaces, a leg-prepare:* tag's preparation, and the variables
#                              ENVOY_SMOKE_IMAGE, ENVOY_SMOKE_HELD_PORT_IMAGE, LEGION_ENVOY_STACK_BIN
#                              and DISPATCH_BUILD_CACHE.
# CI still runs every one of them, on the pull request and in the merge group.
#
# It runs `bazel test --config=ci --keep_going` on the rest within the pod's bounds, which
# packages/daemon/internal/prompts/roles/pod.md asks of every Bazel command in a pod: as many local
# actions and tests at once as the pod's CPU limit (its cgroup's quota), and a quarter of its memory
# limit, between 1 and 4 GiB, for Bazel's local actions. Where the pod's broker grants
# LEGION_CACHE_R2_READ, a read-only key of CI's R2 bucket (the JSON object {endpoint, bucket,
# access_key_id, secret_access_key}), it reads CI's remote cache through bazel-remote, started as
# .github/actions/setup-bazel starts it, and writes nothing to it (--noremote_upload_local_results);
# otherwise it runs with the pod's own cache alone. PREPUSH_REMOTE_CACHE=off asks for no remote cache.
#
# What outlives a push is outside the push step's directory, as the contract allows a script's
# caches, in <git common dir>/legion-prepush/, on the clone's own volume (a pod's /tmp is memory):
# the worktree of the pushed commit (head), the base's worktree and its hashes (impacted.sh's
# IMPACTED_STATE), the Bazel output user root, the repository cache, the pinned bazel-diff and
# bazel-remote, and the lock that lets one check run at a time. The worktrees keep their paths, so
# each keeps its Bazel server and output base from one push to the next, and a push re-checks only
# what its commit changed; each server ends after PREPUSH_BAZEL_IDLE_SECONDS (default 600) idle.
#
# It ends within PREPUSH_SECONDS (default 200) of its start, inside the push step's 215 seconds of
# work: Bazel gets SIGINT at the deadline, says which tests it ran, and the verdict counts them. Its
# last line is the summary: the selection, what ran, passed, failed and came from a cache, each
# phase's seconds, and the CPU and memory used.
set -uo pipefail

started=$(date +%s)
deadline=$((started + ${PREPUSH_SECONDS:-200}))
say() { printf 'prepush.sh: %s\n' "$*" >&2; }
# The seconds of each phase that ended, which every verdict line names.
times=
phase=$started
mark() {
  times="$times${times:+, }$1 $(($(date +%s) - phase))"
  phase=$(date +%s)
}
incomplete() {
  say "incomplete after $(($(date +%s) - started)) s (${times:-no phase ended}): $*"
  exit 3
}
left() { echo $((deadline - $(date +%s))); }
# bounded <seconds to keep> <command...>: the command under the time left less the seconds to keep
# for what follows it; 124 when that time is gone or the bound stopped it.
bounded() {
  local keep=$1
  shift
  [ "$(left)" -gt "$keep" ] || return 124
  timeout -k 5 "$(($(left) - keep))" "$@"
}

[ "$#" -eq 2 ] || incomplete "usage: bazel/prepush.sh <commit> <ref>"
commit=$(git rev-parse -q --verify "$1^{commit}") || incomplete "$1 names no commit here"
base=$(git merge-base "$commit" "$2" 2>/dev/null) || incomplete "$commit shares no history with $2"
common=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || incomplete "no git directory here"

# The push step gives each commit a directory of its own and the file of its native failures; a run
# by hand makes both.
parent=${PREPUSH_SCRATCH_PARENT:-$(mktemp -d)}
marker=${PREPUSH_FAILURE_MARKER:-$parent/native-failures}
scratch=$(mktemp -d "$parent/prepush.XXXXXX") || incomplete "no scratch directory under $parent"

state=$common/legion-prepush
mkdir -p "$state/tmp" "$state/bin" "$state/home" || incomplete "cannot make $state"
# One check at a time for each clone; a second one waits a short while, then lets its push go on.
# Every long-lived process this check starts gets fd 9 closed, so none holds the lock after it.
exec 9>"$state/lock"
flock -w 20 9 || incomplete "another push's check holds $state/lock"

# The pod's bounds, from its cgroup: v2's cpu.max and memory.max, or v1's files, which gVisor gives.
read_first() { [ -r "$1" ] && head -c 64 "$1"; }
cpus=
if quota=$(read_first /sys/fs/cgroup/cpu.max); then
  read -r q p <<<"$quota"
  [ "$q" = max ] || cpus=$((q / p))
elif q=$(read_first /sys/fs/cgroup/cpu/cpu.cfs_quota_us) && p=$(read_first /sys/fs/cgroup/cpu/cpu.cfs_period_us); then
  [ "$q" -le 0 ] || cpus=$((q / p))
fi
[ -n "$cpus" ] || cpus=$(nproc)
[ "$cpus" -ge 1 ] || cpus=1
limit=$(read_first /sys/fs/cgroup/memory.max || read_first /sys/fs/cgroup/memory/memory.limit_in_bytes) || limit=
case $limit in '' | max | *[!0-9]*) limit=$(awk '/^MemTotal:/ {print $2 * 1024}' /proc/meminfo) ;; esac
[ "$limit" -le "$(awk '/^MemTotal:/ {print $2 * 1024}' /proc/meminfo)" ] || limit=$(awk '/^MemTotal:/ {print $2 * 1024}' /proc/meminfo)
total_mb=$((limit / 1048576))
memory_mb=$((total_mb / 4))
[ "$memory_mb" -le 4096 ] || memory_mb=4096
[ "$memory_mb" -ge 1024 ] || memory_mb=1024
cpu_ns() { read_first /sys/fs/cgroup/cpuacct/cpuacct.usage || awk '/^usage_usec/ {print $2 * 1000}' /sys/fs/cgroup/cpu.stat 2>/dev/null; }
cpu_start=$(cpu_ns) || cpu_start=

# The pushed commit, in the state's worktree. A checkout a kill stopped leaves an index lock, which
# is a dead one while this check holds the state's lock.
head=$state/head
mark setup
if [ -f "$head/.git" ] && [ "$(git -C "$head" rev-parse --show-toplevel 2>/dev/null)" = "$(cd "$head" && pwd -P)" ]; then
  rm -f "$(git -C "$head" rev-parse --absolute-git-dir)/index.lock"
  git -C "$head" checkout --quiet --detach --force "$commit" && git -C "$head" clean -ffdq ||
    incomplete "the worktree $head could not be checked out at $commit"
else
  rm -rf "$head"
  git worktree add --quiet --force --detach "$head" "$commit" || incomplete "no worktree of $commit at $head"
fi
mark checkout
cd "$head" || incomplete "cannot enter $head"

# The commit's own pins of .github/ci-tools.yaml, each fetched once into the state.
tool() { # <tool> -> its path
  local version path
  version=$(. .github/scripts/ci-tools.sh && ci_tools_field "$1" version) && [ -n "$version" ] || return 1
  path=$state/bin/$1-$version
  [ -x "$path" ] || .github/scripts/fetch-ci-tool.sh "$1" "$path" || return 1
  printf '%s\n' "$path"
}
bazel_diff=$(tool bazel-diff) || incomplete "bazel-diff could not be fetched"
BAZEL=$(command -v bazel) || incomplete "no bazel on PATH"

# Every Bazel command of this check, impacted.sh's, bazel-diff's and targets.py's too, takes the same
# startup options, so all of them share one server per worktree: the state's output user root, and
# its rc file in place of the role's ~/.bazelrc. impacted.sh and targets.py read them from
# BAZEL_STARTUP_OPTIONS, space-separated, so the state's path holds no space. Each Bazel command gets
# fd 9 closed, so no server it starts holds the lock.
case $state in *[[:space:]]*) incomplete "the clone's path holds a space: $state" ;; esac
rc=$state/bazelrc
{
  echo "common --repository_cache=$state/repository-cache"
  echo "build --sandbox_default_allow_network"
  echo "build --jobs=16"
  echo "build --local_resources=cpu=$cpus"
  echo "build --local_resources=memory=$memory_mb"
  echo "test --local_test_jobs=$cpus"
} >"$rc"
startup=("--output_user_root=$state/bazel" "--bazelrc=$rc" "--max_idle_secs=${PREPUSH_BAZEL_IDLE_SECONDS:-600}")
export BAZEL BAZEL_STARTUP_OPTIONS="${startup[*]}" BAZEL_DIFF=$bazel_diff

# CI's remote cache, read-only, where the broker grants its key at once.
remote=none
if [ "${PREPUSH_REMOTE_CACHE:-auto}" = off ]; then
  remote="none (PREPUSH_REMOTE_CACHE=off)"
elif ! command -v agent-secrets >/dev/null 2>&1; then
  remote="none (no agent-secrets)"
elif ! remote_bin=$(tool bazel-remote); then
  remote="none (bazel-remote could not be fetched)"
else
  rm -f "$state/tmp/bazel-remote.pid"
  : >"$state/home/.bazelrc"
  # shellcheck disable=SC2016 # the inner program expands its own variables
  if agent-secrets LEGION_CACHE_R2_READ --wait 0s --reason "Legion's pre-push check reads CI's Bazel remote cache, read-only" -- \
    env HOME="$state/home" RUNNER_TEMP="$state/tmp" BAZEL_REMOTE_GRPC_ADDRESS=127.0.0.1:19092 \
    BAZEL_REMOTE_HTTP_ADDRESS=127.0.0.1:19093 BAZEL_REMOTE_WAIT_SECONDS=10 BAZEL_REMOTE_MAX_SIZE=4 \
    bash -c 'set -e
      for field in endpoint bucket access_key_id secret_access_key; do
        value=$(jq -er ".$field" <<<"$LEGION_CACHE_R2_READ")
        case $field in
          endpoint) export LEGION_CACHE_R2_ENDPOINT=$value ;;
          bucket) export LEGION_CACHE_R2_BUCKET=$value ;;
          access_key_id) export LEGION_CACHE_R2_ACCESS_KEY_ID=$value ;;
          secret_access_key) export LEGION_CACHE_R2_SECRET_ACCESS_KEY=$value ;;
        esac
      done
      unset LEGION_CACHE_R2_READ value
      exec bash .github/actions/setup-bazel/remote-cache.sh start "$1" "$2"' \
    prepush "$remote_bin" "${remote_bin##*-}" >"$scratch/remote-cache.log" 2>&1 9>&-; then
    cat "$state/home/.bazelrc" >>"$rc" && echo "common --noremote_upload_local_results" >>"$rc" && remote=r2-read-only
  else
    remote="none ($(tail -n 1 "$scratch/remote-cache.log"))"
  fi
fi

# CI's selection for the pull_request route, as the targets job makes it.
mark tools
sel=$scratch/selection
mkdir -p "$sel"
bounded 30 env IMPACTED_STATE="$state/impacted-${bazel_diff##*/}" RUNNER_TEMP="$state/tmp" \
  .github/scripts/ci-targets/impacted.sh "$base" "$sel/impacted.txt" 2>"$scratch/impacted.log" 9>&-
status=$?
[ "$status" -eq 0 ] || { tail -n 20 "$scratch/impacted.log" >&2; incomplete "impacted.sh exited $status"; }
mark impacted
bounded 30 "$BAZEL" "${startup[@]}" run //tools/bazelci/cmd/ci-executed -- --workspace "$head" >"$sel/ci-executed.json" 2>"$scratch/ci-executed.log" 9>&-
status=$?
[ "$status" -eq 0 ] || { tail -n 20 "$scratch/ci-executed.log" >&2; incomplete "ci-executed exited $status"; }
mark ci-executed
bounded 30 python3 .github/scripts/ci-targets/targets.py select --route pull_request \
  --execution "$sel/ci-executed.json" --impacted "$sel/impacted.txt" --base "$base" --out "$sel" 2>"$scratch/targets.log" 9>&-
status=$?
grep -E '^select:' "$scratch/targets.log" >&2
[ "$status" -eq 0 ] || { tail -n 20 "$scratch/targets.log" >&2; incomplete "targets.py exited $status"; }
cat "$sel"/parts/*.txt | sed '/^$/d' | sort -u >"$scratch/selected.txt"
selected=$(wc -l <"$scratch/selected.txt")

# Less what a pod cannot run, each test under the first reason that names it, from one query of the
# selected tests' tags and env_inherit (each Bazel command in a gVisor pod costs seconds of its own).
: >"$scratch/left-out.tsv"
if [ "$selected" -gt 0 ]; then
  printf 'set(%s)\n' "$(sed 's/.*/"&"/' "$scratch/selected.txt" | paste -sd ' ')" >"$scratch/query"
  bounded 30 "$BAZEL" "${startup[@]}" query --query_file="$scratch/query" --output=xml --noxml:default_values 9>&- \
    >"$scratch/selected.xml" 2>"$scratch/query.log" ||
    incomplete "the query of the selected tests' tags failed: $(tail -n 3 "$scratch/query.log")"
  python3 - "$scratch/selected.xml" >"$scratch/left-out.tsv" <<'PY' || incomplete "the selected tests' tags could not be read"
import sys
import xml.etree.ElementTree as ET

LEG_VARIABLES = {"ENVOY_SMOKE_IMAGE", "ENVOY_SMOKE_HELD_PORT_IMAGE", "LEGION_ENVOY_STACK_BIN", "DISPATCH_BUILD_CACHE"}
REASONS = (
    ("browser", lambda tags, env: "browser" in tags),
    ("requires-docker", lambda tags, env: "requires-docker" in tags),
    ("external", lambda tags, env: "external" in tags),
    ("block-network", lambda tags, env: "block-network" in tags),
    ("requires-userns", lambda tags, env: "requires-userns" in tags),
    ("leg-prepare", lambda tags, env: any(tag.startswith("leg-prepare:") for tag in tags)),
    ("leg-variable", lambda tags, env: bool(LEG_VARIABLES & set(env))),
)


def strings(rule, name):
    return [item.get("value") for found in rule.findall("list") if found.get("name") == name
            for item in found.findall("string")]


for rule in ET.parse(sys.argv[1]).getroot().iter("rule"):
    tags, env = strings(rule, "tags"), strings(rule, "env_inherit")
    for reason, applies in REASONS:
        if applies(tags, env):
            print(f"{rule.get('name')}\t{reason}")
            break
PY
fi
cut -f1 "$scratch/left-out.tsv" | sort -u >"$scratch/left-out.txt"
left_out=$(cut -f2 "$scratch/left-out.tsv" | sort | uniq -c | awk '{printf " %s=%s", $2, $1}')
comm -23 "$scratch/selected.txt" "$scratch/left-out.txt" >"$scratch/run.txt"
to_run=$(wc -l <"$scratch/run.txt")
mark select
say "base $base: CI's pull_request route selects $selected tests; this pod runs $to_run (left out:${left_out:- none})"

# The tests, with SIGINT at the deadline, so Bazel ends them and writes what it ran.
bep=$scratch/bep.json
: >"$bep"
test_status=0
if [ "$to_run" -gt 0 ]; then
  if [ "$(left)" -gt 15 ]; then
    timeout -s INT -k 10 "$(($(left) - 10))" "$BAZEL" "${startup[@]}" test --config=ci --keep_going \
      --local_resources=memory="$memory_mb" --build_event_json_file="$bep" \
      --target_pattern_file="$scratch/run.txt" </dev/null >&2 9>&-
    test_status=$?
  else
    test_status=124
  fi
fi
mark test

# The verdict, from the build events Bazel wrote, a last line cut by a kill left out: each test's
# summary (FAILED alone is a failure: a test that ran and failed; FAILED_TO_BUILD, a failed
# analysis, a TIMEOUT on a pod's CPUs, an INCOMPLETE or a NO_STATUS is a test that did not end,
# which leaves the push to CI as the step always has), whether every
# result of a test came from a cache, and the build's own counts.
counts=$(jq -nrR --rawfile run "$scratch/run.txt" '
  [inputs | fromjson? // empty] as $events
  | ($run | split("\n") | map(select(. != ""))) as $want
  | ($events | map(select(.id.testSummary) | {key: .id.testSummary.label, value: .testSummary.overallStatus}) | from_entries) as $summary
  | ($events | map(select(.id.testResult)) | group_by(.id.testResult.label)
      | map({key: .[0].id.testResult.label,
             value: all(.[]; .testResult.cachedLocally == true or .testResult.executionInfo.cachedRemotely == true)})
      | from_entries) as $cached
  | ($events | map(select(.buildMetrics)) | .[0].buildMetrics // {}) as $m
  | [ ($want | map(select($summary[.] == "PASSED" or $summary[.] == "FLAKY")) | length),
      ($want | map(. as $l | select($summary[$l] == "FAILED")) | join(",")),
      ($want | map(select($cached[.] == true)) | length),
      ($m.actionSummary.actionsExecuted // 0 | tonumber),
      (($m.actionSummary.runnerCount // []) | map(select(.name == "remote cache hit")) | .[0].count // 0 | tonumber),
      ($m.timingMetrics.cpuTimeInMs // 0 | tonumber / 1000 | floor),
      ($m.memoryMetrics.peakPostGcHeapSize // 0 | tonumber / 1048576 | floor)
    ] | map(tostring) | join("|")' <"$bep" 2>/dev/null) || counts='0||0|0|0|0|0'
IFS='|' read -r passed failed from_cache executed remote_hits bazel_cpu bazel_heap <<<"$counts"
failed_count=0
if [ -n "$failed" ]; then
  tr ',' '\n' <<<"$failed" >>"$marker"
  failed_count=$(tr ',' '\n' <<<"$failed" | wc -l)
fi
cpu_end=$(cpu_ns) || cpu_end=
pod_cpu=unknown
[ -z "$cpu_start" ] || [ -z "$cpu_end" ] || pod_cpu=$(((cpu_end - cpu_start) / 1000000000))
used=$(read_first /sys/fs/cgroup/memory.current || read_first /sys/fs/cgroup/memory/memory.usage_in_bytes) || used=
not_ended=$((to_run - passed - failed_count))
say "commit $commit: $selected selected, $to_run run here: $passed passed ($from_cache of them from a cache), $failed_count failed, $not_ended did not end; bazel test exited $test_status; $(($(date +%s) - started)) s (seconds of each phase: $times); $executed actions executed, $remote_hits remote cache hits, remote cache $remote; Bazel CPU $bazel_cpu s and pod CPU $pod_cpu s on $cpus CPUs; Bazel's actions held to $memory_mb MB of the pod's $total_mb MB, Bazel's peak heap $bazel_heap MB${used:+, pod memory in use at the end $((used / 1048576)) MB}"
if [ "$failed_count" -gt 0 ]; then
  say "FAIL: $(tr ',' ' ' <<<"$failed")"
  exit 1
fi
[ "$to_run" -gt 0 ] || exit 0
[ "$test_status" -ne 0 ] || [ "$not_ended" -ne 0 ] || exit 0
incomplete "$not_ended of the $to_run tests did not end (bazel test exited $test_status)"
