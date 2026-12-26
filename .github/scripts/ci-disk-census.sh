#!/usr/bin/env bash
set -uo pipefail
export LC_ALL=C

measure() {
  local label=$1 path=$2 mode value status remaining
  local -a as=()
  if [[ $label == 'Isolated Docker root' && $EUID != 0 ]]; then as=(sudo -n); fi
  for mode in -B1 --inodes; do
    remaining=$((14 - SECONDS))
    if (( remaining <= 0 )); then
      printf 'du %s %s: unknown; not started before the scan deadline\n' "$mode" "$label"
      continue
    fi
    if (( remaining > 4 )); then remaining=4; fi
    status=0
    value=$("${as[@]}" timeout --foreground --signal=KILL "${remaining}s" \
      du -s -H -x "$mode" -- "$path" 2>/dev/null) || status=$?
    value=${value%%$'\t'*}
    if [[ ! $value =~ ^[0-9]+$ ]]; then
      printf 'du %s %s: unknown; du exit %s\n' "$mode" "$label" "$status"
    elif (( status == 0 )); then
      printf 'du %s %s: %s; complete\n' "$mode" "$label" "$value"
    else
      printf 'du %s %s: at least %s; incomplete, du exit %s\n' "$mode" "$label" "$value" "$status"
    fi
  done
}

scan() {
  local temp=${RUNNER_TEMP:?} docker=${LEGION_TEST_DOCKER_HOST:-} goroot=${GOROOT:-}
  local logs='' base='' execroot='' setup='' scratch mode status index running=0
  if [[ -f $temp/testlogs-path ]]; then IFS= read -r -n 4096 logs < "$temp/testlogs-path"; fi
  if [[ $logs =~ ^((/.+)/execroot/[^/]+)/bazel-out/[^/]+/testlogs$ ]]; then
    execroot=${BASH_REMATCH[1]}
    base=${BASH_REMATCH[2]}
  fi
  if [[ $docker == unix:///*/docker.sock ]]; then
    docker=${docker#unix://}
    docker=${docker%/docker.sock}
  else
    docker=''
  fi
  if [[ $goroot == /*/external/* ]]; then setup=${goroot%/external/*}; fi
  local -a labels=('Head external repositories' 'Head bazel-out' 'Head sandbox' 'Repository contents cache'
    'Remote cache proxy' 'Isolated Docker root' 'Go SDK (GOROOT)')
  local -a paths=("${base:+$base/external}" "${execroot:+$execroot/bazel-out}" "${base:+$base/sandbox}"
    /tmp/legion-bazel/repository-cache/contents "$temp/bazel-remote" "$docker" "$goroot")
  for scratch in "$temp"/bazel-diff.*; do
    [[ -d $scratch ]] || continue
    if (( ${#paths[@]} >= 15 )); then
      printf 'Selector scratches after the first four: unknown; omitted\n'
      break
    fi
    labels+=('Selector base worktree' 'Selector base output base')
    paths+=("$scratch/base" "$scratch/base-output")
  done
  if (( ${#paths[@]} == 7 )); then
    labels+=('Selector base worktree' 'Selector base output base')
    paths+=('' '')
  fi
  labels+=('Repository cache' 'Head output base' 'Setup output base (owner of GOROOT)' 'Runner workspace'
    'Runner temporary directory' 'Bazel test sandbox')
  paths+=(/tmp/legion-bazel/repository-cache "$base" "$setup" "${GITHUB_WORKSPACE:-}" "$temp" /mnt/legion-bazel-sandbox)

  if [[ -e $temp/ci-report-disk-reserve ]]; then
    printf 'Report reserve: held\n'
  else
    printf 'Report reserve: not held\n'
  fi
  printf 'A snapshot without its final Census state is incomplete; measurements not listed are unknown.\n'
  local -a existing=(/)
  for index in "${!paths[@]}"; do
    if [[ -n ${paths[index]} && -e ${paths[index]} ]]; then
      printf 'root %s: %q\n' "${labels[index]}" "${paths[index]}"
      existing+=("${paths[index]}")
    else
      printf 'root %s: unavailable; absent or not established (%q)\n' "${labels[index]}" "${paths[index]}"
      unset 'paths[index]'
    fi
  done
  for mode in -B1 -i; do
    status=0
    timeout --foreground --signal=KILL 1s df "$mode" -- "${existing[@]}" 2>/dev/null || status=$?
    if (( status == 0 )); then
      printf 'df %s: complete\n' "$mode"
    else
      printf 'df %s: incomplete, df exit %s; filesystems not listed are unknown\n' "$mode" "$status"
    fi
  done
  printf 'Allocated bytes (-B1) and inodes (--inodes) per root; roots overlap, so do not add them:\n'
  for index in "${!paths[@]}"; do
    if (( running < 4 )); then running=$((running + 1)); else wait -n; fi
    measure "${labels[index]}" "${paths[index]}" &
  done
  wait
}

case "${1:-}" in
  --scan)
    scan
    exit 0
    ;;
  --bounded) shift ;;
  before-build | exit-before-docker) exec timeout --signal=KILL 20s bash "$0" --bounded "$1" ;;
  *)
    echo 'usage: ci-disk-census.sh before-build | exit-before-docker' >&2
    exit 2
    ;;
esac

exec 2>/dev/null
phase=$1
status=0
sample=$(timeout --signal=KILL 17s bash "$0" --scan | head -c 30001) || status=$?
state='finished; each root above has its own state'
if (( ${#sample} > 30000 )); then
  sample=${sample:0:30000}
  state='incomplete; output limit reached, so every value not shown is unknown'
elif (( status == 137 )); then
  state='incomplete; time limit reached, so every value not shown is unknown'
elif (( status != 0 )); then
  state="incomplete; scan exit $status, so every value not shown is unknown"
fi
printf -v report 'CI disk census %s (limits: 20 seconds, 32768 bytes)\n%s\nCensus %s: %s\n' \
  "$phase" "$sample" "$phase" "$state"
artifact=${BEP_DIR:-${RUNNER_TEMP:?}/bazel-bep}/disk-$phase.txt
# shellcheck disable=SC2016
if ! timeout --signal=KILL 1s bash -c \
  'mkdir -p -- "${1%/*}" && printf "%s" "$2" > "$1" || { rm -f -- "$1"; exit 1; }' _ "$artifact" "$report"; then
  printf 'Census artifact: unavailable; this log holds the only copy\n'
fi
printf '%s' "$report"
