#!/usr/bin/env bash
# browser-job.sh --commit <sha> --targets <labels> [--patch <file>] [--no-cache] --out <dir>
#                [--select] [--cache <name>] [--cache-read-only] [--reuse-test-results]
#                [--lane full|pull-request] [--build <labels>] [--via job|local] [--dry-run]
#
# Runs `bazel test --config=ci <labels>` of cybermonklabs/legion at <sha> in one build Job, in the
# image that .github/workflows/ci.yaml's &browser-image anchor names at that commit (with the patch
# applied, where it changes ci.yaml), and copies each target's records back to <dir>. Push the
# commit first: the pod fetches it from GitHub. job/pod.sh says what the pod does.
#   --commit <sha>       the 40-hex commit to test
#   --targets <labels>   Bazel labels or patterns, separated by commas or spaces
#   --patch <file>       a diff applied with `git apply --3way` and committed before the run
#   --no-cache           a fresh output base, no disk cache and no remote cache
#   --cache <name>       the disk cache the run reads and adds to (default browser-job), kept in
#                        the build bucket between Jobs, or in BROWSER_JOB_LOCAL_CACHE for --via
#                        local; a name that does not exist yet starts empty
#   --cache-read-only    read the cache, add nothing to it, and refuse a cache that does not exist
#   --reuse-test-results let Bazel take a test result from the cache, as CI's remote cache does,
#                        and keep each result the run makes in it: selection-replay.ts's runs,
#                        which count each result as reused or executed. Without it every target
#                        runs (--cache_test_results=no; Bazel 8.9.0 then keeps none of the run's
#                        test results in the cache), so a repeat of a run measures the targets
#                        again, and a BEP that still names a result a cache served is refused
#   --select             run CI's own pull_request selection between <sha> and the patched tree
#                        and test only the selected test-browser targets among tests(<labels>)
#   --lane <lane>        the lane `runtime-inputs browser` keys the targets under (default full,
#                        as on every route but pull_request)
#   --build <labels>     also build these labels and copy their outputs to <dir>/build/
#   --via local          run the same pod script in a local container of the image, for a
#                        single spec target; the default, job, is a build Job
#   --dry-run            print the Job's manifest and stop before the bucket or the cluster
# <dir> receives testlogs/packages/dispatch/<name>/{test.outputs/,test.xml,test.log} for each
# target that ran, bep.json, bazel-exit, report.json (the merged Playwright JSON report, absent
# where no blob report was written), reports/<name>.json (each target's own), job.log (the
# pod's log), and for --select selection/, universe-base.txt, universe.txt, select-exit,
# select-cause (where the selection failed) and selected.txt (job/pod.sh says what each holds).
# Exit 0 when the Job ran and the outputs came back, whatever Bazel's exit code (read bazel-exit,
# bep.json and test.xml); 2 on a bad command line, when the Job, its setup or the copy back
# failed, or when a run without --reuse-test-results got a test result from a cache (its outputs
# stay in <dir>), with the cause on stderr.
#
# The catalog (job/catalog.sh, which needs AGENT_INFRA_CATALOG_REPO) gives the build namespace of
# BROWSER_JOB_PROJECT (default INFRA), the label domain, the compute classes and the bucket;
# BROWSER_JOB_CATALOG_VALUES may name a file of the same `key=value` lines instead. Also read:
# BROWSER_JOB_DEADLINE (seconds, default 14400; past 14400 the Job takes the on-demand class, as
# the classes' use rules say for a pod that cannot resume), BROWSER_JOB_CPU (default 16: at 8, in
# gVisor, e2e_full_shard_20 ran past Bazel's 900 s twice; at 16 its Job took 1,245 s in gVisor and
# 905 s with no sandbox), BROWSER_JOB_MEM (default 64Gi), BROWSER_JOB_DISK (default 200Gi),
# BROWSER_JOB_OWNER (default the user), BROWSER_JOB_QUEUE_SECONDS (how long to wait for admission,
# default 3600),
# BROWSER_JOB_POLL_SECONDS (how often to read the Job, default 10 while it waits for admission and
# 15 after), BROWSER_JOB_STATE_TRIES (how many failed reads of the Job's state in a row stop the
# run, default 20), and BROWSER_JOB_SANDBOX (gvisor, the default, or none: no runtime class, which
# the pool's classes admit; a CI runner runs the targets with no such sandbox, and under it they
# run slower).
#
# Only the manager's NotFound ends the follow of a Job without its Complete or Failed: any other
# failed read is read again, and a Job whose state cannot be read stops the run UNKNOWN and is
# left to its deadline rather than deleted while its pod may run. A SIGINT or SIGTERM, at any
# point, ends the run and deletes its Job, found by the run's label so a Job whose creation the
# signal met is deleted too.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
usage="usage: browser-job.sh --commit <sha> --targets <labels> [--patch <file>] [--no-cache] --out <dir> [--select] [--cache <name>] [--cache-read-only] [--reuse-test-results] [--lane full|pull-request] [--build <labels>] [--via job|local] [--dry-run]"
refuse() { echo "browser-job.sh: $*" >&2; exit 2; }

commit='' targets='' patch='' out='' no_cache=0 cache='' read_only=0 reuse=0 selecting=0 lane=full build='' via=job dry_run=0
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
while [ "$#" -gt 0 ]; do
  case $1 in
    --commit | --targets | --patch | --out | --cache | --lane | --build | --via)
      [ "$#" -ge 2 ] || refuse "$1 takes a value"
      case $1 in
        --commit) commit=$2 ;;
        --targets) targets=$2 ;;
        --patch) patch=$2 ;;
        --out) out=$2 ;;
        --cache) cache=$2 ;;
        --lane) lane=$2 ;;
        --build) build=$2 ;;
        --via) via=$2 ;;
      esac
      shift 2
      ;;
    --no-cache) no_cache=1; shift ;;
    --cache-read-only) read_only=1; shift ;;
    --reuse-test-results) reuse=1; shift ;;
    --select) selecting=1; shift ;;
    --dry-run) dry_run=1; shift ;;
    *) refuse "unknown argument $1"$'\n'"$usage" ;;
  esac
done
[ -n "$commit" ] || refuse "--commit is required"$'\n'"$usage"
[[ $commit =~ ^[0-9a-f]{40}$ ]] || refuse "--commit $commit is not a 40-hex commit"
[ -n "$targets" ] || refuse "--targets is required"$'\n'"$usage"
[ -n "$out" ] || refuse "--out is required"$'\n'"$usage"
label='^(@[A-Za-z0-9_.~+-]*)?//[A-Za-z0-9_./+=,@~-]*(:[A-Za-z0-9_./+=,@~-]+)?$'
read -ra target_list <<< "${targets//,/ }"
[ "${#target_list[@]}" -gt 0 ] || refuse "--targets names no label"
for target in "${target_list[@]}"; do [[ $target =~ $label ]] || refuse "--targets: '$target' is not a Bazel label"; done
read -ra build_list <<< "${build//,/ }"
for target in "${build_list[@]}"; do [[ $target =~ $label ]] || refuse "--build '$build' is not a Bazel label"; done
if [ -n "$patch" ] && { [ ! -f "$patch" ] || [ ! -r "$patch" ]; }; then refuse "--patch $patch is no readable file"; fi
case $via in job | local) ;; *) refuse "--via is job or local, not $via" ;; esac
case $lane in full | pull-request) ;; *) refuse "--lane is full or pull-request, not $lane" ;; esac
if [ "$no_cache" = 1 ]; then
  [ -z "$cache" ] && [ "$read_only" = 0 ] || refuse "--no-cache reads no cache, so it takes no --cache or --cache-read-only"
else
  cache=${cache:-browser-job}
  [[ $cache =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || refuse "--cache '$cache' is not a cache name (letters, digits, . _ -)"
fi
deadline=${BROWSER_JOB_DEADLINE:-14400} cpu=${BROWSER_JOB_CPU:-16} mem=${BROWSER_JOB_MEM:-64Gi} disk=${BROWSER_JOB_DISK:-200Gi}
project_key=${BROWSER_JOB_PROJECT:-INFRA}
poll=${BROWSER_JOB_POLL_SECONDS:-15} admission_poll=${BROWSER_JOB_POLL_SECONDS:-10}
tries=${BROWSER_JOB_STATE_TRIES:-20}
[[ $deadline =~ ^[1-9][0-9]*$ && $cpu =~ ^[1-9][0-9]*$ && $mem =~ ^[1-9][0-9]*Gi$ && $disk =~ ^[1-9][0-9]*Gi$ && $project_key =~ ^[A-Z0-9]+$ ]] \
  || refuse "BROWSER_JOB_DEADLINE, BROWSER_JOB_CPU, BROWSER_JOB_MEM, BROWSER_JOB_DISK or BROWSER_JOB_PROJECT is not of its shape"
[[ $poll =~ ^[0-9]+$ && $tries =~ ^[1-9][0-9]*$ ]] \
  || refuse "BROWSER_JOB_POLL_SECONDS is a whole number of seconds and BROWSER_JOB_STATE_TRIES a positive one"

root=$(git -C "$here" rev-parse --show-toplevel) || refuse "$here is in no git checkout"
git -C "$root" cat-file -e "$commit^{commit}" 2> /dev/null \
  || refuse "$commit is not a commit of this clone ($root): fetch it, and push it, since the pod fetches it from GitHub"
work=$(mktemp -d "${TMPDIR:-/tmp}/browser-job.XXXXXX")
exec 3>&2
note() { printf 'browser-job.sh %s: %s\n' "$(date -u +%H:%M:%SZ)" "$*" >&3; }
# On every exit: end the pod's log follower, and delete the Job once one may exist, by the run's
# label (a signal during `kubectl create` leaves a Job whose name the run never read), unless its
# state could not be read; keep the run's directory (its manifest and the pod's log) only where a
# run did not succeed, and never the cluster credentials in it.
succeeded=0 job='' kc='' creating=0 keep_job=0 follower=''
on_exit() {
  [ -z "$follower" ] || kill "$follower" 2> /dev/null || true
  if [ "$keep_job" = 1 ]; then
    note "left Job $job on the manager, whose state could not be read: its deadline ends it, or run kubectl --context $mctx -n $namespace delete job -l $label_domain/browser-job-run=$run"
  elif [ "$creating" = 1 ]; then
    if m delete job -l "$label_domain/browser-job-run=$run" --ignore-not-found --wait=false > /dev/null 2>&1; then
      note "deleted Job ${job:-of run $run} on the manager"
    else
      note "could not delete Job ${job:-of run $run}: run KUBECONFIG=$kc kubectl --context $mctx -n $namespace delete job -l $label_domain/browser-job-run=$run"
      return
    fi
  fi
  if [ "$succeeded" = 1 ] || [ ! -f "$work/pod.log" ]; then
    rm -rf "$work"
  else
    rm -f "$work/kubeconfig" "$work/gke_gcloud_auth_plugin_cache"
    note "the manifest and the pod's log stay in $work"
  fi
}
trap on_exit EXIT
trap 'exit 2' INT TERM

# ci.yaml as CI runs it for this tree: the commit's, with the patch's change to it where it has one,
# applied in an index of the run's own so no checkout changes.
ci=$work/ci.yaml
if [ -n "$patch" ]; then
  GIT_INDEX_FILE=$work/index git -C "$root" read-tree "$commit" \
    && GIT_INDEX_FILE=$work/index git -C "$root" apply --cached --3way --allow-empty --include=.github/workflows/ci.yaml "$(realpath "$patch")" 2> "$work/apply.err" \
    && GIT_INDEX_FILE=$work/index git -C "$root" show :.github/workflows/ci.yaml > "$ci" \
    || refuse "the patch does not apply to $commit's .github/workflows/ci.yaml: $(head -c 400 "$work/apply.err")"
else
  git -C "$root" show "$commit:.github/workflows/ci.yaml" > "$ci" 2> /dev/null || refuse "$commit holds no .github/workflows/ci.yaml"
fi
image=$(bash "$here/job/ci-anchor.sh" "$ci" browser-image 2>&1) || refuse "${image//$ci/$commit:.github/workflows/ci.yaml}"
options=$(bash "$here/job/ci-anchor.sh" "$ci" browser-options 2>&1) || refuse "${options//$ci/$commit:.github/workflows/ci.yaml}"

# The catalog's values, as `key=value` lines.
catalog_values() {
  if [ -n "${BROWSER_JOB_CATALOG_VALUES:-}" ]; then
    cat "$BROWSER_JOB_CATALOG_VALUES"
    return
  fi
  # shellcheck source=packages/dispatch/e2e/tools/job/catalog.sh
  . "$here/job/catalog.sh"
  local grants template
  grants=$(catalog cluster-grants -c '{buildNamespaces, computeClasses}') || return 1
  template=$(catalog template build-warm) || return 1
  jq -r --arg project "$project_key" '
    ([.buildNamespaces[] | select(.project == $project and .purpose == "build" and (.ci | not))][0].name // "") as $namespace
    | ([.computeClasses[] | select(.pool and .spot)] | if length == 1 then .[0] else {} end) as $spot
    | ([.computeClasses[] | select(.pool and (.spot | not))] | if length == 1 then .[0].name else "" end) as $onDemand
    | "namespace=\($namespace)", "spot_class=\($spot.name // "")", "runtime_class=\($spot.runtimeClass // "")",
      "on_demand_class=\($onDemand)"
  ' <<< "$grants"
  sed -nE 's/^[[:space:]]*([a-z0-9.-]+)\/omp-session:.*/label_domain=\1/p' <<< "$template" | head -n 1
  sed -nE 's|.*gs://([a-z0-9._-]+)/([a-z0-9._-]+/)\$PROJECT/\$RUN/out\.tgz.*|bucket=\1\nout_prefix=\2|p' <<< "$template" | head -n 2
  sed -nE 's|.*gs://[a-z0-9._-]+/([a-z0-9._-]+/)\$PROJECT/\$RUN/input\.tar\.gz.*|in_prefix=\1|p' <<< "$template" | head -n 1
}
project=$(tr '[:upper:]' '[:lower:]' <<< "$project_key")
run=bj-$(date -u +%Y%m%dt%H%M%S)-${commit:0:8}-$(od -An -N2 -tx2 /dev/urandom | tr -d ' \n')
cache_save=0
if [ -n "$cache" ] && [ "$read_only" = 0 ]; then cache_save=1; fi

# The Job's manifest, from the catalog's values. A local run reaches no cluster and no bucket, so
# it reads no catalog.
if [ "$via" = job ] || [ "$dry_run" = 1 ]; then
  values=$(catalog_values) || refuse "cannot read the catalog (job/catalog.sh, which needs AGENT_INFRA_CATALOG_REPO), or set BROWSER_JOB_CATALOG_VALUES"
  value() { sed -n "s/^$1=//p" <<< "$values" | head -n 1; }
  namespace=$(value namespace) label_domain=$(value label_domain) bucket=$(value bucket)
  in_prefix=$(value in_prefix) out_prefix=$(value out_prefix)
  if [ "$deadline" -gt 14400 ]; then class=$(value on_demand_class); else class=$(value spot_class); fi
  case ${BROWSER_JOB_SANDBOX:-gvisor} in
    gvisor) runtime_class=$(value runtime_class) ;;
    none) runtime_class='' ;;
    *) refuse "BROWSER_JOB_SANDBOX is gvisor or none, not $BROWSER_JOB_SANDBOX" ;;
  esac
  for name in namespace label_domain bucket class; do
    [ -n "${!name}" ] || refuse "the catalog gave no $name for project $project_key"
  done
  [ -n "$runtime_class" ] || [ "${BROWSER_JOB_SANDBOX:-gvisor}" = none ] || refuse "the catalog gave no runtime_class for project $project_key"
  in_prefix=${in_prefix:-in/} out_prefix=${out_prefix:-out/}
  session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
  title=''
  if [ -n "$session" ]; then
    for file in "$HOME"/.omp/agent/sessions/*/*_"$session".jsonl; do
      [ -f "$file" ] && title=$(head -n 1 "$file" | jq -r '.title // empty' 2> /dev/null) && break
    done
  fi
  title=$(tr -d "'\"\\\\[:cntrl:]" <<< "${title:-legion browser-job $run}" | cut -c 1-200)
  owner=${BROWSER_JOB_OWNER:-$(id -un | tr '[:upper:]' '[:lower:]')}
  cache_object='' patch_object=''
  [ -z "$cache" ] || cache_object=${out_prefix}$project/browser-job-cache/$cache.tar.zst
  [ -z "$patch" ] || patch_object=${in_prefix}$project/browser-job/$run/patch.diff
  out_object=${out_prefix}$project/browser-job/$run/out.tar.zst
  BJ_IMAGE=$image BJ_OPTIONS=$options BJ_NAMESPACE=$namespace BJ_LABEL_DOMAIN=$label_domain BJ_CLASS=$class \
  BJ_RUNTIME_CLASS=$runtime_class BJ_BUCKET=$bucket BJ_OWNER=$owner BJ_PROJECT=$project BJ_SESSION=$session \
  BJ_TITLE=$title BJ_DEADLINE=$deadline BJ_CPU=$cpu BJ_MEM=$mem BJ_DISK=$disk BJ_COMMIT=$commit \
  BJ_TARGETS="${target_list[*]}" BJ_BUILD="${build_list[*]}" BJ_LANE=$lane BJ_PATCH=$([ -n "$patch" ] && echo 1 || echo 0) \
  BJ_SELECT=$selecting BJ_CACHE_SAVE=$cache_save BJ_CACHE=$cache BJ_CACHE_OBJECT=$cache_object \
  BJ_PATCH_OBJECT=$patch_object BJ_OUT_OBJECT=$out_object BJ_RUN=$run BJ_REUSE_TEST_RESULTS=$reuse \
    bash "$here/job/render.sh" > "$work/job.yaml" 2> "$work/render.err" || refuse "$(cat "$work/render.err")"
  if [ "$dry_run" = 1 ]; then
    cat "$work/job.yaml"
    rm -rf "$work"
    exit 0
  fi
fi
note "run $run via $via: $commit${patch:+ with $patch}, targets ${target_list[*]}, image $image"
mkdir -p "$out"
log=$work/pod.log

# A pod's outputs, from the Job's archive or the local run's directory, into --out; then the
# verdict on what came back.
finish() {
  cp "$log" "$out/job.log" 2> /dev/null || true
  # Bazel leaves a target's outputs read-only and the copies keep that mode; a caller that removes
  # <out> would delete the writable files and then fail on the rest.
  chmod -R u+w "$out" 2> /dev/null || true
  grep -q '^BJ-SETUP-FAILED' "$log" 2> /dev/null && { note "setup failed in the pod: $(grep -m1 '^BJ-SETUP-FAILED' "$log" | cut -c 17-)"; exit 2; }
  grep -q '^BJ-DONE' "$log" 2> /dev/null || { note "the pod's log holds no BJ-DONE: the run's outputs are unknown (log $log)"; exit 2; }
  if [ "$selecting" = 1 ]; then
    [ -f "$out/select-exit" ] || { note "the run wrote no select-exit"; exit 2; }
    if [ "$(cat "$out/select-exit")" = 0 ] && [ -s "$out/selected.txt" ] && { [ ! -f "$out/bep.json" ] || [ ! -f "$out/bazel-exit" ]; }; then
      note "the selection named targets and the run wrote no bep.json or bazel-exit"; exit 2
    fi
  elif [ ! -f "$out/bep.json" ] || [ ! -f "$out/bazel-exit" ]; then
    note "the run wrote no bep.json or bazel-exit"; exit 2
  fi
  # A result a cache served carries a stored run's duration and outputs. Without
  # --reuse-test-results the pod asked Bazel to run every target, so such a result is refused by
  # name rather than read as this run's.
  if [ "$reuse" = 0 ] && [ -f "$out/bep.json" ]; then
    local cached labels count where="the cache '$cache'"
    [ -n "$cache" ] || where="a cache"
    cached=$(jq -r 'select(.id.testResult) | select(.testResult.cachedLocally == true or .testResult.executionInfo.cachedRemotely == true) | .id.testResult.label' "$out/bep.json" 2> "$work/cached.err") \
      || { note "cannot read $out/bep.json, so whether a test result came from a cache is unknown: $(head -c 300 "$work/cached.err")"; exit 2; }
    if [ -n "$cached" ]; then
      labels=$(sort -u <<< "$cached")
      count=$(wc -l <<< "$labels")
      if [ "$count" = 1 ]; then
        note "refused: 1 test result came from $where, not from this run, so its time and outputs are a stored run's: $labels; pass --reuse-test-results to take a cached result"
      else
        note "refused: $count test results came from $where, not from this run, so their times and outputs are a stored run's: $(paste -sd ' ' <<< "$labels"); pass --reuse-test-results to take a cached result"
      fi
      exit 2
    fi
  fi
  note "outputs in $out ($(grep -m1 '^BJ-RESULT' "$log" || echo 'no BJ-RESULT line'))"
  succeeded=1
  exit 0
}

pod_env=(
  "HOME=/work/home" "TMPDIR=/work/tmp" "PATH=/work/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/lib/postgresql/18/bin"
  "BJ_COMMIT=$commit" "BJ_TARGETS=${target_list[*]}" "BJ_BUILD=${build_list[*]}" "BJ_PATCH=$([ -n "$patch" ] && echo 1 || echo 0)"
  "BJ_SELECT=$selecting" "BJ_LANE=$lane" "BJ_CACHE=$cache" "BJ_CACHE_SAVE=$cache_save" "BJ_REUSE_TEST_RESULTS=$reuse" "BJ_BUCKET="
  "BJ_CACHE_OBJECT=" "BJ_PATCH_OBJECT=" "BJ_OUT_OBJECT=" "BROWSER_IMAGE=$image" "BROWSER_CONTAINER_OPTIONS=$options"
)
if [ "$via" = local ]; then
  store=${BROWSER_JOB_LOCAL_CACHE:-$HOME/.cache/legion-browser-job}
  w=$work/w
  mkdir -p "$w/in" "$store"
  # The container runs as the image's uid 1001, as CI's does; it owns what it writes here.
  chmod 0777 "$w" "$w/in" "$store"
  [ -z "$patch" ] || { cp "$patch" "$w/in/patch.diff" && chmod 0644 "$w/in/patch.diff"; }
  env_args=()
  for assignment in "${pod_env[@]}"; do env_args+=(-e "$assignment"); done
  set +e
  docker run --rm --name "legion-$run" --user 1001 --init --shm-size=4g --security-opt seccomp=unconfined \
    --cpus "$cpu" --memory "${mem%i}" -v "$w:/work" -v "$store:/store" "${env_args[@]}" "$image" \
    bash -c "$(cat "$here/job/pod.sh")" browser-job https://github.com/cybermonklabs/legion 2>&1 | tee "$log" >&3
  set -e
  # Hand what the container wrote back to this user, then remove the run's directory.
  docker run --rm --user 0 -v "$w:/work" "$image" chown -R "$(id -u):$(id -g)" /work > /dev/null 2>&1 || note "could not take back $w"
  [ ! -d "$w/out" ] || cp -r "$w/out/." "$out/"
  rm -rf "$w"
  finish
fi

# shellcheck source=packages/dispatch/e2e/tools/job/catalog.sh
. "$here/job/catalog.sh"
queue_seconds=${BROWSER_JOB_QUEUE_SECONDS:-3600}
kc=$work/kubeconfig
read -r manager mloc mproject < <(catalog cluster -r '.clusters[] | select(.manager) | "\(.name) \(.location) \(.project)"') \
  || refuse "the catalog names no MultiKueue manager"
mapfile -t workers < <(catalog cluster-grants -r --arg ns "$namespace" '.clusters[] | select(any(.buildNamespaces[]; .name == $ns and .submit)) | "\(.name) \(.location) \(.project)"')
[ "${#workers[@]}" -gt 0 ] || refuse "the catalog names no worker that takes Jobs in $namespace"
log_project=$(catalog cluster-grants -r '[.clusters[].project] | unique[]' | head -n 1)
for entry in "${workers[@]}"; do
  read -r name loc proj <<< "$entry"
  KUBECONFIG=$kc gcloud container clusters get-credentials "$name" --location "$loc" --project "$proj" < /dev/null > /dev/null 2>&1 \
    || refuse "get-credentials for worker $name failed"
done
KUBECONFIG=$kc gcloud container clusters get-credentials "$manager" --location "$mloc" --project "$mproject" < /dev/null > /dev/null 2>&1 \
  || refuse "get-credentials for the manager $manager failed"
mctx="gke_${mproject}_${mloc}_${manager}"
m() { KUBECONFIG=$kc kubectl --context "$mctx" -n "$namespace" "$@"; }

managed=$(m create --dry-run=server -f "$work/job.yaml" -o jsonpath='{.spec.managedBy}' 2> "$work/dry-run.err") \
  || refuse "the server dry run refused the Job: $(cat "$work/dry-run.err")"
[ "$managed" = kueue.x-k8s.io/multikueue ] || refuse "the dry run's spec.managedBy is '$managed', not kueue.x-k8s.io/multikueue; not creating"
if [ -n "$patch" ]; then
  gcloud storage cp --quiet "$patch" "gs://$bucket/$patch_object" > /dev/null 2> "$work/stage.err" \
    || refuse "cannot stage the patch at gs://$bucket/$patch_object: $(head -c 400 "$work/stage.err")"
fi
creating=1
job=$(m create -f "$work/job.yaml" -o jsonpath='{.metadata.name}')
created=$(date +%s)
note "created Job $job in $namespace on $manager"

# A wait the traps can end at once: bash runs a trap only when its foreground command ends.
pause() { sleep "$1" & wait $!; }
# The Job's conditions as " <type>=<status>" words, or " NotFound" where the manager answers that
# it holds no such Job. Any other failed read prints nothing and fails: the Job's state is then
# unknown, and a caller that read it as an end would delete a Job whose pod may still run.
job_state() {
  local said
  if said=$(m get job "$job" -o jsonpath='{range .status.conditions[*]} {.type}={.status}{end}' 2> "$work/job-state.err"); then
    printf '%s\n' "$said"
  elif grep -q '(NotFound)' "$work/job-state.err"; then
    echo " NotFound"
  else
    return 1
  fi
}
# The Job's state into $state, read again after a failed read; $tries failed reads in a row stop
# the run UNKNOWN, and the Job is left to its deadline.
read_state() {
  local failed=0
  until state=$(job_state); do
    failed=$((failed + 1))
    note "could not read Job $job ($failed of $tries): $(head -c 300 "$work/job-state.err")"
    if [ "$failed" -ge "$tries" ]; then
      note "UNKNOWN: the state of Job $job could not be read $tries times in a row"
      keep_job=1
      exit 2
    fi
    pause "$poll"
  done
}
ended() { case "$1" in *" Complete=True"* | *" Failed=True"* | *NotFound*) return 0 ;; *) return 1 ;; esac; }

uid=$(m get job "$job" -o jsonpath='{.metadata.uid}')
cluster=
while [ -z "$cluster" ]; do
  cluster=$(m get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" -o jsonpath='{.items[0].status.clusterName}' 2> /dev/null) || cluster=
  [ -z "$cluster" ] || break
  read_state
  if ended "$state"; then note "Job $job ended before a worker admitted it:$state"; exit 2; fi
  if [ $(( $(date +%s) - created )) -ge "$queue_seconds" ]; then
    note "no worker admitted $job in $queue_seconds s; its Workload says:"
    m get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" -o jsonpath='{range .items[0].status.conditions[*]}  {.type}={.status} {.reason}: {.message}{"\n"}{end}' >&3 || true
    exit 2
  fi
  pause "$admission_poll"
done
admitted=$(date +%s)
wctx=
for entry in "${workers[@]}"; do
  read -r name loc proj <<< "$entry"
  [ "$name" != "$cluster" ] || wctx="gke_${proj}_${loc}_${name}"
done
[ -n "$wctx" ] || { note "worker $cluster is not a worker of $namespace in the catalog"; exit 2; }
k() { KUBECONFIG=$kc kubectl --context "$wctx" -n "$namespace" "$@"; }
note "admitted on $cluster after $(( admitted - created )) s"

followed=
while :; do
  read_state
  pod=$(k get pods -l "batch.kubernetes.io/job-name=$job" --sort-by=.metadata.creationTimestamp -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2> /dev/null | awk 'NF {p = $0} END {print p}') || pod=
  if [ -n "$pod" ] && [ "$pod" != "$followed" ]; then
    cstate=$(k get pod "$pod" -o jsonpath='{.status.containerStatuses[?(@.name=="run")].state}' 2> /dev/null) || cstate=
    case "$cstate" in
      *running* | *terminated*)
        note "following pod $pod on $cluster"
        k logs -f "pod/$pod" -c run > "$log.$pod" 2> "$work/logs.err" &
        follower=$!
        wait "$follower" || note "kubectl logs ended with an error: $(head -c 300 "$work/logs.err")"
        follower=''
        cp "$log.$pod" "$log"
        cstate=$(k get pod "$pod" -o jsonpath='{.status.containerStatuses[?(@.name=="run")].state}' 2> /dev/null) || cstate=
        if ! grep -q '^BJ-DONE' "$log.$pod" && [[ $cstate == *running* ]]; then
          note "the follow of $pod ended while its container runs; following again"
          pause 5
        else
          followed=$pod
        fi
        continue
        ;;
      *)
        waiting=$(k get pod "$pod" -o jsonpath='{.status.phase} {.status.conditions[?(@.type=="PodScheduled")].reason}' 2> /dev/null) || waiting=
        [ -z "$waiting" ] || note "pod $pod not started yet: $waiting"
        ;;
    esac
  fi
  if ended "$state"; then break; fi
  pause "$poll"
done
finished=$(date +%s)
note "Job $job ended:$state, queued $(( admitted - created )) s, ran $(( finished - admitted )) s"

if ! grep -q '^BJ-DONE' "$log" 2> /dev/null && [ -n "$followed" ]; then
  since=$(date -u -d "@$((created - 60))" +%Y-%m-%dT%H:%M:%SZ)
  for attempt in 1 2 3 4 5 6; do
    note "reading pod $followed's log from Cloud Logging (attempt $attempt)"
    gcloud logging read "resource.type=\"k8s_container\" resource.labels.namespace_name=\"$namespace\" resource.labels.pod_name=\"$followed\" resource.labels.container_name=\"run\" timestamp>=\"$since\"" \
      --project "$log_project" --order=asc --format='value(textPayload)' > "$log" 2> "$work/logging.err" || note "gcloud logging read failed: $(head -c 300 "$work/logging.err")"
    ! grep -q '^BJ-DONE' "$log" || break
    pause 20
  done
fi
if grep -q '^BJ-DONE' "$log" 2> /dev/null && ! grep -q '^BJ-SETUP-FAILED' "$log"; then
  gcloud storage cp --quiet "gs://$bucket/$out_object" "$work/out.tar.zst" > /dev/null 2> "$work/fetch.err" \
    || { note "cannot read the outputs gs://$bucket/$out_object: $(head -c 300 "$work/fetch.err")"; exit 2; }
  zstd -dcq "$work/out.tar.zst" | tar -x -C "$out" || { note "the outputs' archive does not unpack"; exit 2; }
  rm -f "$work/out.tar.zst"
fi
finish
