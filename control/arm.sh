#!/usr/bin/env bash
# One arm of row 113's control: each site $ROW113_SITES names, in order, built first and then run
# $ROW113_RUNS times, each run under a forcing force-ports.sh takes for it alone, with what the
# site did kept under $ROW113_OUT/<arm>/<site> and what each run and its daemon did under
# $ROW113_OUT/<arm>/<site>/run-<n>. The planted arm takes the sites $ROW113_PLANTED_SITES names
# instead, each run once, under the same forcing. A site's outcome is evidence for summarize.sh,
# not this script's status: it exits non-zero only where the control itself could not run a site.
#
# Usage: arm.sh <base|head|planted> <checkout>
set -euo pipefail

usage="usage: arm.sh <base|head|planted> <checkout>"
[ $# = 2 ] || { echo "$usage" >&2; exit 2; }
arm=$1
checkout=$2
case "$arm" in
  base | head | planted) ;;
  *) echo "$usage" >&2; exit 2 ;;
esac
[ -d "$checkout/.git" ] || { echo "arm.sh: $checkout is no checkout" >&2; exit 2; }
: "${ROW113_OUT:?the workflow names the evidence directory in ROW113_OUT}"
: "${ROW113_SITES:?the workflow names the sites in ROW113_SITES}"
[[ ${ROW113_RUNS:-} =~ ^[1-9]$ ]] || { echo "arm.sh: ROW113_RUNS is '${ROW113_RUNS:-}', not a count of runs from 1 to 9" >&2; exit 2; }
sites=$ROW113_SITES
runs=$ROW113_RUNS
if [ "$arm" = planted ]; then
  sites=${ROW113_PLANTED_SITES:?the workflow names the planted sites in ROW113_PLANTED_SITES}
  runs=1
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
test_docker_log=${RUNNER_TEMP:?}/legion-test-docker/dockerd.log
broken=0

row() { awk -F'\t' -v id="$1" '!/^#/ && $1 == id' "$here/sites.tsv"; }

stop() {
  kill -TERM -- "-$1" 2> /dev/null || true
  wait "$1" 2> /dev/null || true
}

run_site() {
  local id=$1 docker form head image load publish count kind target leftover out daemon status n
  IFS=$'\t' read -r _ docker form head image load publish count kind target leftover <<< "$(row "$id")"
  if [ -z "$target" ]; then
    echo "arm.sh: no row of sites.tsv is $id" >&2
    broken=1
    return
  fi
  if [ -z "$leftover" ]; then
    echo "arm.sh: $id's row has no leftover column (- for none)" >&2
    broken=1
    return
  fi
  case "$docker" in
    job) daemon=unix:///var/run/docker.sock ;;
    test) daemon=${LEGION_TEST_DOCKER_HOST:?setup-bazel exports the test Docker as LEGION_TEST_DOCKER_HOST} ;;
    *) echo "arm.sh: $id names a Docker that is neither job nor test: $docker" >&2; broken=1; return ;;
  esac
  case "$kind" in
    bazel | script | harness | built) ;;
    *) echo "arm.sh: $id names a kind that is neither bazel, script, harness nor built: $kind" >&2; broken=1; return ;;
  esac
  if { [ "$kind" = harness ] || [ "$kind" = built ]; } && [ ! -f "$here/$target" ]; then
    echo "arm.sh: $id names the harness $target, which control/ does not hold" >&2
    broken=1
    return
  fi
  out=$ROW113_OUT/$arm/$id
  mkdir -p "$out"
  printf '%s=%s\n' site "$id" arm "$arm" commit "$(git -C "$checkout" rev-parse HEAD)" docker "$docker" \
    form "$form" head "$head" image "$image" load "$load" publish "$publish" count "$count" \
    kind "$kind" target "$target" leftover "$leftover" runs "$runs" > "$out/site.env"

  # The build first, outside the forcing: a target that does not build is not a site that Docker
  # refused, and the forcing's window holds the test alone.
  if [ "$kind" = bazel ] || [ "$kind" = built ]; then
    status=0
    if [ "$kind" = bazel ]; then
      (cd "$checkout" && exec bazel build --config=ci "$target") > "$out/build.log" 2>&1 || status=$?
    else
      (cd "$checkout" && exec timeout 1800 bash "$here/$target" build "$checkout") > "$out/build.log" 2>&1 || status=$?
    fi
    echo "$status" > "$out/build.exit"
    if [ "$status" != 0 ]; then
      echo "row113: $arm $id did not build (exit $status), so its test does not run" >&2
      tail -n 30 "$out/build.log" >&2
      return
    fi
  fi
  # The test Docker cannot pull: the probe's image goes in through the loader with-tools.sh runs.
  if [ "$load" != - ]; then
    status=0
    (cd "$checkout" && DOCKER_HOST=$daemon exec bazel run --config=ci "$load") > "$out/load.log" 2>&1 || status=$?
    if [ "$status" != 0 ]; then
      echo "arm.sh: $load did not load $image into the test Docker (exit $status)" >&2
      tail -n 30 "$out/load.log" >&2
      broken=1
      return
    fi
  fi
  if ! DOCKER_HOST=$daemon docker image inspect "$image" > /dev/null 2>&1; then
    echo "arm.sh: the $docker Docker holds no $image, which the probe runs" >&2
    broken=1
    return
  fi
  for ((n = 1; n <= runs; n++)); do
    run_forced "$n"
  done
}

# run_forced <n>: run <n> of the site run_site built and loaded, under a forcing taken for this run
# alone, with its evidence under run-<n> of the site's directory. It reads the site's row and daemon
# from run_site's locals, which bash's dynamic scope gives each function run_site calls.
run_forced() {
  local out=$ROW113_OUT/$arm/$id/run-$1 status started from watcher testlogs path file left
  local -a logs
  mkdir -p "$out"

  DOCKER_HOST=$daemon setsid bash "$here/watch-containers.sh" "$out/containers" > "$out/watch.log" 2>&1 < /dev/null &
  watcher=$!
  sleep 1
  started=$(date +%s)
  from=0
  if [ "$docker" = test ]; then
    from=$(stat -c %s "$test_docker_log")
  fi

  if ! DOCKER_HOST=$daemon bash "$here/force-ports.sh" hold "$out/forcing" "$image" "$publish" "$count" 2>> "$out/forcing.log"; then
    echo "arm.sh: the forcing of $id run $1 failed at $arm:" >&2
    cat "$out/forcing.log" >&2
    if [ -f "$out/forcing/holder.pid" ]; then
      DOCKER_HOST=$daemon bash "$here/force-ports.sh" release "$out/forcing" 2>> "$out/forcing.log" || true
    fi
    stop "$watcher"
    broken=1
    return
  fi

  status=0
  case "$kind" in
    bazel)
      (cd "$checkout" && exec bazel test --config=ci --nocache_test_results --test_output=errors \
        --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion "$target") \
        > "$out/run.log" 2>&1 || status=$?
      ;;
    script)
      (cd "$checkout" && exec env -u LEGION_E2E_PG_DSN timeout 1800 bash "$target") > "$out/run.log" 2>&1 || status=$?
      ;;
    harness)
      (cd "$checkout" && exec env -u LEGION_E2E_PG_DSN DOCKER_HOST="$daemon" timeout 1800 bash "$here/$target" "$checkout") \
        > "$out/run.log" 2>&1 || status=$?
      ;;
    built)
      (cd "$checkout" && exec env -u LEGION_E2E_PG_DSN DOCKER_HOST="$daemon" timeout 1800 bash "$here/$target" run "$checkout") \
        > "$out/run.log" 2>&1 || status=$?
      ;;
  esac
  echo "$status" > "$out/exit"
  if [ "$leftover" != - ] &&
    ! DOCKER_HOST=$daemon docker ps -a --filter "name=$leftover" --format '{{.Names}} {{.Status}}' > "$out/leftover.txt"; then
    rm -f "$out/leftover.txt"
    broken=1
  fi

  DOCKER_HOST=$daemon bash "$here/force-ports.sh" release "$out/forcing" 2>> "$out/forcing.log" || broken=1
  DOCKER_HOST=$daemon bash "$here/force-ports.sh" after "$out/forcing" "$image" "$publish" 2>> "$out/forcing.log" || broken=1
  sleep 1
  stop "$watcher"

  if [ "$docker" = job ]; then
    # shellcheck disable=SC2024 # sudo reads the daemon's journal; this user writes the file.
    sudo -n journalctl -u docker.service --since "@$started" --no-pager -o short-iso-precise > "$out/dockerd.log" 2>&1 || true
  else
    tail -c "+$((from + 1))" "$test_docker_log" > "$out/dockerd.log" || true
  fi
  grep -cE 'Failed to allocate (and map )?port' "$out/dockerd.log" > "$out/retries" || true

  logs=("$out/run.log")
  if [ "$kind" = bazel ] && testlogs=$(cd "$checkout" && bazel info --config=ci bazel-testlogs 2> /dev/null); then
    path=${target#//}
    path=$testlogs/${path/://}
    mkdir -p "$out/testlogs"
    for file in test.log test.xml; do
      if [ -f "$path/$file" ]; then
        cp "$path/$file" "$out/testlogs/"
      fi
    done
    if [ -f "$out/testlogs/test.log" ]; then
      logs+=("$out/testlogs/test.log")
    fi
  fi
  grep -hE 'address already in use|port is already allocated|failed to bind host port|programming external connectivity|Error starting userland proxy' \
    "${logs[@]}" > "$out/allocator-lines.txt" || true

  # A container the site left would hold its ports, and its allocations, into the next run.
  DOCKER_HOST=$daemon docker ps -a --no-trunc > "$out/containers-left.txt" 2>&1 || true
  left=$(DOCKER_HOST=$daemon docker ps -aq) || left=
  if [ -n "$left" ]; then
    # shellcheck disable=SC2086
    DOCKER_HOST=$daemon docker rm -f -v $left > /dev/null || broken=1
  fi

  echo "row113: $arm $id run $1 exited $status; $(paste -sd' ' "$out/forcing/forcing.env" 2> /dev/null)"
  tail -n 20 "$out/run.log"
}

mkdir -p "$ROW113_OUT/$arm"
{ df -h / "$RUNNER_TEMP"; free -m; } > "$ROW113_OUT/$arm/machine-before.txt" 2>&1 || true
for id in $sites; do
  run_site "$id"
done
{ df -h / "$RUNNER_TEMP"; free -m; } > "$ROW113_OUT/$arm/machine-after.txt" 2>&1 || true
if [ "$arm" = base ]; then
  # The head arm builds in an output base of its own, on the same 14 GB disk.
  (cd "$checkout" && exec bazel clean --expunge) > /dev/null 2>&1 || true
else
  (cd "$checkout" && exec bazel shutdown) > /dev/null 2>&1 || true
fi
exit "$broken"
