#!/usr/bin/env bash
set -euo pipefail
unset GIT_INDEX_FILE
inputs=$(realpath "$1")
repo=$(realpath "$2")
out=$(realpath -m "$3")
mkdir -p "$out"
cd "$repo"
head=$(git rev-parse HEAD)
source_tree=$(git rev-parse 'HEAD^{tree}')
[[ $head == 15f0f01cb80917b8282968bd4a43b0e2ee00bea5 && ${TESTED_SHA:-} == "$head" ]]
[[ $source_tree == "$(cat "$inputs/source-tree")" ]]
(cd "$inputs" && sha256sum --check SHA256SUMS) > "$out/runner-input-check.log" 2>&1
mapfile -t controls < "$inputs/docker.tsv"
[[ ${#controls[@]} == 1 ]]
IFS=$'\t' read -r id kind module package pattern tags patch_name <<< "${controls[0]}"
[[ $id == first-deploy-msg-get && $kind == go && $module == packages/envoy &&
  $package == ./internal/catchup && $pattern == '^TestFirstDeployRow06BothLate$' &&
  $tags == natslive && $patch_name == fanout-msg-get.patch ]]
patch=$inputs/$patch_name
[[ $(sha256sum "$patch") == '6af5ebd51049015ae522c34a680d954d28dfa38675b38b08699076b0a28db4e1 '* ]]
: "${LEGION_TEST_DOCKER_HOST:?test-docker.sh names the isolated Docker}"
: "${LEGION_TEST_NET_CGROUP:?test-docker.sh names the closed cgroup}"
: "${LEGION_TEST_IMAGES:?the container row names its image loader}"
: "${LEGION_TEST_NATS_IMAGE_2_15_4:?the container row names the loaded hub tag}"
export DOCKER_HOST=$LEGION_TEST_DOCKER_HOST
export TESTCONTAINERS_RYUK_DISABLED=true
work=$(mktemp -d)
applied_patch=
last_stage=setup
snapshot() {
  local stage=$1 expected=$2 tree
  last_stage=$stage
  git diff --exit-code --cached HEAD -- > "$out/$stage.index.log" 2>&1 || return 1
  git diff --binary HEAD -- > "$out/$stage.source.patch" || return 1
  GIT_INDEX_FILE="$work/source.index" git read-tree HEAD || return 1
  GIT_INDEX_FILE="$work/source.index" git add -u -- . || return 1
  tree=$(GIT_INDEX_FILE="$work/source.index" git write-tree) || return 1
  printf '%s\n' "$tree" > "$out/$stage.source-tree"
  [[ $tree == "$expected" ]]
}
restore() {
  if [[ -n $applied_patch ]]; then
    if git apply -R --check "$applied_patch" >> "$out/restore.log" 2>&1; then
      git apply -R "$applied_patch" >> "$out/restore.log" 2>&1 || return 1
    else
      git diff --exit-code HEAD -- >> "$out/restore.log" 2>&1 || return 1
    fi
    applied_patch=
  fi
  snapshot restored-source "$source_tree"
}
cleanup() {
  local status=$? failed_stage=$last_stage
  trap - EXIT
  restore || status=1
  printf 'exit=%s\nlast_stage=%s\n' "$status" "$failed_stage" > "$out/runner-exit"
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
printf 'SOURCE_HEAD=%s\nSOURCE_TREE=%s\nSCRATCH_SHA=%s\n' "$head" "$source_tree" "${GITHUB_SHA:-unknown}" > "$out/source"
printf 'DOCKER_HOST=%s\nNET_CGROUP=%s\nHUB_IMAGE=%s\n' \
  "$DOCKER_HOST" "$LEGION_TEST_NET_CGROUP" "$LEGION_TEST_NATS_IMAGE_2_15_4" > "$out/docker-environment"
printf 'phase\texpected\tactual\tstage\n' > "$out/phase-status.tsv"
snapshot initial "$source_tree"
git apply --check "$patch" > "$out/patch-check.log" 2>&1
GIT_INDEX_FILE="$work/mutant.index" git read-tree HEAD
GIT_INDEX_FILE="$work/mutant.index" git apply --cached "$patch"
mutant_tree=$(GIT_INDEX_FILE="$work/mutant.index" git write-tree)
printf '%s\n' "$mutant_tree" > "$out/mutant-source-tree"
go build -o "$work/capture" "$inputs/capture.go" > "$out/capture-build.log" 2>&1

run() {
  local phase=$1 expected=$2 dir binary since status=0 events
  dir=$out/$phase
  mkdir -p "$dir/bin"
  binary=$work/control.test
  export TEST_SRCDIR=$dir
  export ENVOY_TEST_BINARIES='{"command":"envoy-catchup","binaries":[{"flags":[],"path":"bin/envoy-catchup"},{"flags":["-tags","natslive"],"path":"bin/envoy-catchup-natslive"}]}'
  snapshot "$phase-before-build" "$expected" || return 2
  printf 'compile\n' > "$dir/stage"
  if ! {
    go -C "$module" test -c -tags "$tags" -o "$binary" "$package" &&
      go -C "$module" build -o "$dir/bin/envoy-catchup.real" ./cmd/catchup &&
      go -C "$module" build -tags natslive -o "$dir/bin/envoy-catchup-natslive.real" ./cmd/catchup
  } > "$dir/build.log" 2>&1; then
    return 2
  fi
  cp "$work/capture" "$dir/bin/envoy-catchup" || return 2
  cp "$work/capture" "$dir/bin/envoy-catchup-natslive" || return 2
  sha256sum "$binary" "$dir/bin/"* > "$dir/binaries.sha256" || return 2
  snapshot "$phase-after-build" "$expected" || return 2
  printf 'test\n' > "$dir/stage"
  since=$(date +%s.%N)
  (
    printf '%s\n' "$BASHPID" > "/sys/fs/cgroup$LEGION_TEST_NET_CGROUP/cgroup.procs" || exit 2
    printf 'CONTROL_TEST_CGROUP '
    cat /proc/self/cgroup || exit 2
    cd "$repo/$module/${package#./}" || exit 2
    exec bash "$repo/bazel/sh/deadline.sh" 60 "$binary" \
      -test.count=1 -test.parallel=1 -test.timeout=55s -test.v -test.run "$pattern"
  ) > "$dir/test.log" 2>&1 || status=$?
  printf '%s\n' "$status" > "$dir/test-exit"
  printf 'test-finished\n' > "$dir/stage"
  snapshot "$phase-after-test" "$expected" || return 2
  if ! events=$(docker events --since "$since" --until "$(date +%s.%N)" \
    --filter type=container --filter event=start --format '{{.Actor.ID}}' 2> "$dir/docker-events.error"); then
    return 2
  fi
  printf '%s\n' "$events" > "$dir/docker-events"
  printf 'CONTROL_CONTAINER_STARTS %s\n' "$(grep -c . <<< "$events")" >> "$dir/test.log"
  printf 'complete\n' > "$dir/stage"
  return "$status"
}

phase() {
  local name=$1 expected_tree=$2 expected_code=$3 code=0
  last_stage=$name
  run "$name" "$expected_tree" || code=$?
  printf '%s\n' "$code" > "$out/$name/phase-exit"
  printf '%s\t%s\t%s\t%s\n' "$name" "$expected_code" "$code" "$(cat "$out/$name/stage" 2>/dev/null || printf 'source-check')" >> "$out/phase-status.tsv"
}

phase baseline "$source_tree" 0
snapshot before-mutation "$source_tree"
applied_patch=$patch
git apply "$applied_patch" > "$out/apply.log" 2>&1
snapshot after-mutation "$mutant_tree"
phase mutant "$mutant_tree" 1
restore
phase restored "$source_tree" 0
snapshot final "$source_tree"
last_stage=qualification
python3 "$inputs/qualify.py" "$out" > "$out/qualification.log" 2>&1
printf 'CONTROL_PASS %s %s\n' "$id" "$head"
