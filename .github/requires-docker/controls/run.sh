#!/usr/bin/env bash
set -euo pipefail
unset GIT_INDEX_FILE
inputs=$(realpath "$1")
repo=$(realpath "$2")
out=$(realpath -m "$3")
mkdir -p "$out"
cd "$repo"
head=$(git rev-parse HEAD)
if [[ ${TESTED_SHA:-} != "$head" ]]; then
  printf 'run.sh: TESTED_SHA is %s, and the checkout is at %s\n' "${TESTED_SHA:-unset}" "$head" >&2
  exit 2
fi
git diff --exit-code HEAD --
: "${LEGION_TEST_DOCKER_HOST:?test-docker.sh names the isolated Docker}"
: "${LEGION_TEST_NET_CGROUP:?test-docker.sh names the closed cgroup}"
: "${LEGION_TEST_IMAGES:?the container rows name their image loader}"
: "${LEGION_TEST_NATS_IMAGE_2_15_4:?the container rows name the loaded hub tag}"
export DOCKER_HOST=$LEGION_TEST_DOCKER_HOST
export TESTCONTAINERS_RYUK_DISABLED=true
work=$(mktemp -d)
applied_patch=
cleanup() {
  local status=$?
  if [[ -n $applied_patch ]]; then
    git apply -R "$applied_patch" || status=1
  fi
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export TEST_SRCDIR="$work/runfiles"
mkdir -p "$TEST_SRCDIR/bin"
export ENVOY_TEST_BINARIES='{"command":"envoy-catchup","binaries":[{"flags":[],"path":"bin/envoy-catchup"},{"flags":["-tags","natslive"],"path":"bin/envoy-catchup-natslive"}]}'
printf 'CONTROL_HEAD=%s\n' "$head" | tee "$out/head"
printf 'CONTROL_DOCKER_HOST=%s\nCONTROL_NET_CGROUP=%s\nCONTROL_HUB_IMAGE=%s\n' \
  "$DOCKER_HOST" "$LEGION_TEST_NET_CGROUP" "$LEGION_TEST_NATS_IMAGE_2_15_4" > "$out/environment"
printf 'id\thead\tbackend\tbaseline\tmutant\trestored\n' > "$out/results.tsv"
mapfile -t controls < "$inputs/docker.tsv"
if [[ ${#controls[@]} != 6 ]]; then
  printf 'run.sh: docker.tsv holds %s rows, not 6\n' "${#controls[@]}" >&2
  exit 2
fi

# The build reaches the network outside the closed cgroup; the test binary runs inside it, under
# the 60-second deadline of the row's Bazel target.
run() {
  local module=$1 package=$2 pattern=$3 tags=$4 log=$5
  local binary="$work/control.test" since status=0 started
  if ! {
    go -C "$module" test -c -tags "$tags" -o "$binary" "$package" &&
      if [[ $package == ./internal/catchup ]]; then
        go -C "$module" build -o "$TEST_SRCDIR/bin/envoy-catchup" ./cmd/catchup &&
          go -C "$module" build -tags natslive -o "$TEST_SRCDIR/bin/envoy-catchup-natslive" ./cmd/catchup
      fi
  } > "$log" 2>&1; then
    return 2
  fi
  since=$(date +%s.%N)
  (
    printf '%s\n' "$BASHPID" > "/sys/fs/cgroup$LEGION_TEST_NET_CGROUP/cgroup.procs" || exit 2
    printf 'CONTROL_TEST_CGROUP '
    cat /proc/self/cgroup || exit 2
    cd "$repo/$module/${package#./}" || exit 2
    exec bash "$repo/bazel/sh/deadline.sh" 60 "$binary" \
      -test.count=1 -test.parallel=1 -test.timeout=55s -test.v -test.run "$pattern"
  ) >> "$log" 2>&1 || status=$?
  started=$(docker events --since "$since" --until "$(date +%s.%N)" \
    --filter type=container --filter event=start --format '{{.Actor.ID}}') || return 2
  printf 'CONTROL_CONTAINER_STARTS %s\n' "$(grep -c . <<< "$started")" >> "$log"
  return "$status"
}
on_backend() {
  case $backend in
    docker-containers) grep -Eq '^CONTROL_CONTAINER_STARTS [1-9]' "$1" ;;
    in-process) grep -qx 'CONTROL_CONTAINER_STARTS 0' "$1" ;;
  esac
}
passed() {
  grep -q '^--- PASS: Test' "$1" && on_backend "$1" &&
    ! grep -Eq -- '--- SKIP:|no tests to run' "$1" || return 1
  if [[ $id == record45-early-serving ]]; then
    grep -Fq -- '--- PASS: TestFirstDeployRow01FirstStoreRefused/native_history_with_only_served_refused ' "$1"
  fi
}

for row in "${controls[@]}"; do
  IFS=$'\t' read -r id kind module package pattern tags patch <<< "$row"
  if [[ $kind != go || $module != packages/envoy || $tags != natslive ]]; then
    printf 'run.sh: unsupported row %s\n' "$id" >&2
    exit 2
  fi
  case $package in
    ./internal/catchup) backend=docker-containers ;;
    ./internal/testnats) backend=in-process ;;
    *) printf 'run.sh: unsupported package of %s: %s\n' "$id" "$package" >&2; exit 2 ;;
  esac
  # The assertion that each mutant must fail on.
  case $id in
    final-12170d62660e8db9bcc1 | final-d78f2f0ecd66bcba2b35)
      assertion='the answering connection admitted at iat .* still stands past .* want it ended' ;;
    final-1ad53368ae41c2f8c054 | final-2ef6cb7913fb3db8c360)
      assertion='gave up waiting for the first served store or its committed acknowledgement' ;;
    final-95e929619c9988b2da2f)
      assertion='after the Publish to .*owner\.0 the connection.s last error is .* want the server.s permissions violation' ;;
    record45-early-serving)
      assertion="the registration's context has head revision [1-9][0-9]*, want 0; head .*Status:registered" ;;
    *) printf 'run.sh: no assertion for %s\n' "$id" >&2; exit 2 ;;
  esac
  printf 'CONTROL_BEGIN %s %s backend=%s\n' "$id" "$head" "$backend"
  baseline=$out/$id-baseline.log mutant=$out/$id-mutant.log restored=$out/$id-restored.log
  run "$module" "$package" "$pattern" "$tags" "$baseline" && passed "$baseline" || { cat "$baseline"; exit 1; }
  git apply "$inputs/$patch"
  applied_patch=$inputs/$patch
  code=0
  run "$module" "$package" "$pattern" "$tags" "$mutant" || code=$?
  git apply -R "$applied_patch"
  applied_patch=
  cat "$mutant"
  if [[ $code != 1 ]] || ! on_backend "$mutant" || ! grep -q '^--- FAIL: Test' "$mutant" ||
    ! grep -Eq "_test\.go:[0-9]+: .*$assertion" "$mutant" ||
    grep -Eq -- 'panic:|test timed out|no tests to run|--- SKIP:|ran past its deadline' "$mutant"; then
    printf 'CONTROL_NOT_PROOF %s exit=%s\n' "$id" "$code"
    exit 1
  fi
  run "$module" "$package" "$pattern" "$tags" "$restored" && passed "$restored" || { cat "$restored"; exit 1; }
  printf '%s\t%s\t%s\tpass\tassertion-failure\tpass\n' "$id" "$head" "$backend" >> "$out/results.tsv"
  printf 'CONTROL_PASS %s %s backend=%s\n' "$id" "$head" "$backend"
done
printf 'CONTROLS_COMPLETE %s\n' "$head"
