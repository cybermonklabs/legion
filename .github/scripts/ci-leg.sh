#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
usage='usage: ci-leg.sh restores|validate|prepare|service|ordinary|daily|verdict|failed-targets <job> <leg>, or ci-leg.sh evidence <job> <leg> <ordinary|fresh>'
command=${1:-}
case "$command:$#" in
  restores:3 | validate:3 | prepare:3 | service:3 | ordinary:3 | daily:3 | verdict:3 | failed-targets:3 | evidence:4) ;;
  *)
    echo "::error::$usage" >&2
    exit 2
    ;;
esac
job=$2 leg=$3
case "$job" in
  test-arm64 | test-x86_64 | test-browser) ;;
  *)
    echo "::error::ci-leg: no test job $job: want test-arm64, test-x86_64 or test-browser; $usage" >&2
    exit 2
    ;;
esac
if ! [[ $leg =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::ci-leg: leg $leg is not a leg number from 1; $usage" >&2
  exit 2
fi
if [ "$command" = evidence ] && [ "$4" != ordinary ] && [ "$4" != fresh ]; then
  echo "::error::ci-leg: evidence keeps an ordinary or a fresh run, not $4; $usage" >&2
  exit 2
fi

: "${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
cd "$script_dir/../.."
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL

manifest=$RUNNER_TEMP/ci-targets/selection.json
part=$RUNNER_TEMP/ci-targets/parts/$job-$leg.txt
base_file=$RUNNER_TEMP/ci-targets/base.txt
legdir=$RUNNER_TEMP/leg
rc=$RUNNER_TEMP/runtime.bazelrc
rc_lines=$RUNNER_TEMP/runtime.bazelrc.d
rc_record=$legdir/runtime.bazelrc.sha256
SMOKE_IMAGE_TARGET=//packages/envoy:smoke_image
HELD_PORT_IMAGE_TARGET=//packages/envoy/infra/host/heldportwrapper:heldport_image
fresh_base=$RUNNER_TEMP/bazel-from-nothing
FROM_NOTHING=(--remote_cache= --noremote_accept_cached --noremote_upload_local_results --nocache_test_results --experimental_convenience_symlinks=ignore)

fail() {
  echo "::error::ci-leg: $job leg $leg: $*" >&2
  exit 1
}

field() {
  jq -r --arg field "$1" '.[$field] | if type == "string" or type == "number" then tostring else "(\(type))" end' "$manifest"
}

same_run() {
  local value
  value=$(field "$1")
  [ "$value" = "$2" ] || fail "selection manifest of $3: its $1 is $value, and this leg's is $2"
}

no_later_attempt() {
  local value this=${GITHUB_RUN_ATTEMPT:?GITHUB_RUN_ATTEMPT must name this attempt}
  [[ $this =~ ^[1-9][0-9]{0,8}$ ]] || fail "GITHUB_RUN_ATTEMPT is \"$this\", not an attempt number"
  value=$(field run_attempt)
  [[ $value =~ ^[1-9][0-9]{0,8}$ ]] ||
    fail "malformed selection manifest: $manifest has run_attempt $value, not an attempt number"
  ((value <= this)) || fail "selection manifest of a later attempt: its run_attempt is $value, and this leg's is $this"
}

validate_selection() {
  [ -f "$manifest" ] || fail "no selection manifest: $manifest is missing (the targets job's artifact ci-targets)"
  local shape
  shape=$(jq -s -r 'if length == 1 and (.[0] | type) == "object" then "object" else "\(length) JSON value(s), the first \(.[0] | type)" end' "$manifest" 2>&1) ||
    fail "malformed selection manifest: $manifest is not JSON: $shape"
  [ "$shape" = object ] || fail "malformed selection manifest: $manifest holds $shape, not one JSON object"
  local complete
  complete=$(jq -c '.complete' "$manifest")
  [ "$complete" = true ] || fail "incomplete selection manifest: $manifest has complete $complete, not true"
  same_run run_id "${GITHUB_RUN_ID:?GITHUB_RUN_ID must name this run}" "another run"
  no_later_attempt
  same_run head_sha "${GITHUB_SHA:?GITHUB_SHA must name the tested commit}" "another head"
  local entry
  entry=$(jq -c --arg job "$job" --arg leg "$leg" '.legs | if type == "object" then .[$job] else null end | if type == "object" then .[$leg] else null end' "$manifest")
  [ "$entry" != null ] || fail "no entry for $job leg $leg in the selection manifest $manifest"
  jq -e '(.labels | type == "array" and all(.[]; type == "string"))
    and (.daily | type == "array" and all(.[]; type == "string"))
    and (.env_inherit | type == "array" and all(.[]; type == "string"))
    and ([.bun_checkout, .playwright, .machine_watch, .dispatch_build_cache, .docker] | all(type == "boolean"))' <<<"$entry" > /dev/null 2>&1 ||
    fail "malformed entry for $job leg $leg in the selection manifest: want the label lists labels and daily, the variable list env_inherit and the booleans bun_checkout, playwright, machine_watch, dispatch_build_cache and docker, got $entry"
  [ -f "$part" ] || fail "no part file: $part is missing (the targets job's artifact ci-targets)"
  local listed parted
  listed=$(jq -r '.labels[]' <<<"$entry")
  parted=$(< "$part")
  if [ "$listed" != "$parted" ]; then
    diff <(printf '%s\n' "$listed") <(printf '%s\n' "$parted") >&2 || true
    fail "the selection manifest's entry for $job leg $leg differs from its part file $part (above: < the manifest, > the part)"
  fi
  local strays
  strays=$(jq -r '(.daily - .labels) | join(" ")' <<<"$entry")
  [ -z "$strays" ] || fail "the daily set of $job leg $leg names labels its part does not hold: $strays"
  jq -e '(.daily | length) == (.daily | unique | length)' <<<"$entry" > /dev/null ||
    fail "the daily set of $job leg $leg names a label twice"
  mapfile -t labels < <(jq -r '.labels[]' <<<"$entry")
  mapfile -t daily < <(jq -r '.daily[]' <<<"$entry")
  bun_checkout=$(jq -r '.bun_checkout' <<<"$entry")
  playwright=$(jq -r '.playwright' <<<"$entry")
  machine_watch=$(jq -r '.machine_watch' <<<"$entry")
  dispatch_build_cache=$(jq -r '.dispatch_build_cache' <<<"$entry")
  mapfile -t inherited < <(jq -r '.env_inherit[]' <<<"$entry")
  docker=$(jq -r '.docker' <<<"$entry")
  manifest_sha=$(sha256sum < "$manifest")
  manifest_sha=${manifest_sha%% *}
  [ -f "$base_file" ] || fail "no change base: $base_file is missing (the targets job's artifact ci-targets)"
  local base
  base=$(< "$base_file")
  if [ "$base" = CI_COMPARISON_KIND=none ]; then
    [ "${GITHUB_ACTIONS:-}" != true ] ||
      fail "$base_file holds the no-base fact CI_COMPARISON_KIND=none, and a run of ci.yaml always has its base: edited-migrations-base.sh writes the fact outside Actions alone"
  else
    [[ $base =~ ^[0-9a-f]{40}$ ]] || fail "malformed change base: $base_file holds \"$base\", not one 40-hex commit id"
  fi
  [ -n "${GITHUB_EVENT_NAME:-}" ] || fail "GITHUB_EVENT_NAME is unset or empty; the tests read it through env_inherit"
  if [ "$base" = CI_COMPARISON_KIND=none ]; then
    unset LEGION_BASE_SHA
    export CI_COMPARISON_KIND=none
  else
    unset CI_COMPARISON_KIND
    export LEGION_BASE_SHA=$base
  fi
  unset REGISTRY_BASE_SHA
  export REGISTRY_MODE=head REGISTRY_HEAD_SHA="$GITHUB_SHA"
  if [ "$GITHUB_EVENT_NAME" = merge_group ] ||
     { [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ "${GITHUB_REF:-}" = refs/heads/main ]; } ||
     { [ "$GITHUB_EVENT_NAME" = push ] && [ "$(field route)" = group ] &&
       [[ ${GITHUB_REF:-} == refs/heads/automation/merge-bot/* ]]; }; then
    export REGISTRY_MODE=merged-range
  fi
  if [ -n "${LEGION_BASE_SHA:-}" ]; then
    export REGISTRY_BASE_SHA="$LEGION_BASE_SHA"
  fi
  export LEGION_BROWSER_IDENTITY_FILE="$RUNNER_TEMP/run-identity.env"
  if [ -n "${DISPATCH_TEST_DATABASE_URL:-}" ]; then
    export DISPATCH_TEST_SLOTS_DIR="$RUNNER_TEMP/dispatch-test-slots"
  fi
}

frozen_rc() {
  [ -f "$rc_record" ] || fail "no frozen runtime.bazelrc: the service step left no $rc_record"
  [ -f "$rc" ] || fail "no $rc, which the service step froze (its SHA-256 is in $rc_record)"
  local recorded actual
  recorded=$(< "$rc_record")
  actual=$(sha256sum < "$rc")
  actual=${actual%% *}
  [ "$actual" = "$recorded" ] || fail "$rc changed since the service step froze it: its SHA-256 was $recorded and is $actual"
}

point_origin_main() {
  if [ -z "${LEGION_BASE_SHA:-}" ]; then
    echo "ci-leg: $job leg $leg: no change base (CI_COMPARISON_KIND=none), so origin/main stays as it is"
    return 0
  fi
  local shallow status
  shallow=$(git rev-parse --is-shallow-repository) ||
    fail "git could not read whether this checkout is shallow, so whether it holds the change base $LEGION_BASE_SHA is unknown"
  [ "$shallow" = false ] ||
    fail "this checkout is shallow (git rev-parse --is-shallow-repository printed \"$shallow\"), so its history ends at a cut and the change base $LEGION_BASE_SHA cannot be read in it: the leg's step \"Fetch HEAD's and main's history, without their files\" runs .github/scripts/fetch-main-history.sh before this one"
  GIT_NO_LAZY_FETCH=1 git cat-file -e "$LEGION_BASE_SHA^{commit}" 2> /dev/null ||
    fail "the checkout holds no commit $LEGION_BASE_SHA, the change base the targets job's base.txt names"
  status=0
  GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor "$LEGION_BASE_SHA" "$GITHUB_SHA" || status=$?
  case "$status" in
    0) ;;
    1) fail "the change base $LEGION_BASE_SHA, which the targets job's base.txt names, is no ancestor of $GITHUB_SHA, the commit this leg tests" ;;
    *) fail "git could not read whether the change base $LEGION_BASE_SHA is an ancestor of $GITHUB_SHA (git merge-base --is-ancestor exited $status)" ;;
  esac
  git update-ref refs/remotes/origin/main "$LEGION_BASE_SHA"
  echo "ci-leg: $job leg $leg: the checkout holds the change base $LEGION_BASE_SHA under HEAD $GITHUB_SHA, and origin/main is that base"
}

cmd_validate() {
  point_origin_main
  mkdir -p "$legdir"
  if [ "${#labels[@]}" -eq 0 ]; then
    printf '%s\n' "$manifest_sha" > "$legdir/empty-part"
    echo "ci-leg: $job leg $leg: a validated empty part (selection.json $manifest_sha); the leg runs no test and passes"
  else
    echo "ci-leg: $job leg $leg runs ${#labels[@]} target(s):"
    printf '  %s\n' "${labels[@]}"
  fi
}

cmd_prepare() {
  if holds //.github/scripts:gh_read_test; then
    echo "ci-leg: $job leg $leg: the part holds //.github/scripts:gh_read_test, so its real Runner.Worker case runs on this step's shell"
    bash "$script_dir/gh-read.test.sh" --runner-worker ||
      fail "gh-read.test.sh --runner-worker failed: gh-read.sh did not read this job's start off its Runner.Worker (its output above)"
  fi
  if [ "$machine_watch" = true ]; then
    sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true
  fi
  if [ "$bun_checkout" = true ]; then
    bazel run --config=ci //bazel/tools:publish_bun_checkout
  else
    bun install --frozen-lockfile --ignore-scripts
  fi
  local image
  for image in "$SMOKE_IMAGE_TARGET" "$HELD_PORT_IMAGE_TARGET"; do
    ! holds "$image" ||
      fail "the part holds $image, an image target this step builds for the tests that read its image, so the ordinary run would build it again: tag it ci-shared-image, which targets.py leaves out of every selection"
  done
  local smoke held_port readers
  smoke=$(inheritors ENVOY_SMOKE_IMAGE)
  held_port=$(inheritors ENVOY_SMOKE_HELD_PORT_IMAGE)
  if [ -n "$smoke$held_port" ]; then
    readers=$(printf '%s\n' "$smoke" "$held_port" | sed '/^$/d' | sort -u)
    build_image ENVOY_SMOKE_IMAGE "legion-envoy-smoke:$GITHUB_SHA" "$readers" \
      --nocache_test_results --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE "$SMOKE_IMAGE_TARGET"
  fi
  if [ -n "$held_port" ]; then
    build_image ENVOY_SMOKE_HELD_PORT_IMAGE "legion-envoy-smoke-heldport:$GITHUB_SHA" "$held_port" \
      --test_timeout=900 --test_env=ENVOY_SMOKE_IMAGE --test_env=ENVOY_SMOKE_HELD_PORT_IMAGE \
      "$HELD_PORT_IMAGE_TARGET"
  fi
  local stack
  stack=$(inheritors LEGION_ENVOY_STACK_BIN)
  if [ -n "$stack" ]; then
    build_envoy_stack "$stack"
  fi
  if [ "$job" = test-x86_64 ] && inherits LEGION_TEST_OMP; then
    prepare_omp
  fi
  local stamped
  stamped=$(query_part "the part's targets that link the contract order" \
    "attr(x_defs, \"\\bSTABLE_DAEMON_CONTRACT_ORDER\\b\", deps($(part_set), 1))")
  if [ -n "$stamped" ]; then
    stamp_leg "$stamped"
  fi
  mkdir -p "$legdir"
  go_tests > "$legdir/go-tests"
  if [ -s "$legdir/go-tests" ]; then
    prepare_test2json
  fi
  case "$job" in
    test-x86_64 | test-browser) bash "$script_dir/dispatch-e2e-prepare.sh" "$manifest" "$job" "$leg" ;;
  esac
}

prepare_test2json() {
  local bin why=
  rm -f -- "$legdir/test2json"
  if ! bazel build --config=ci //bazel/go:test2json; then
    why="building //bazel/go:test2json failed"
  elif ! bin=$(bazel info --config=ci bazel-bin); then
    why="reading bazel-bin for //bazel/go:test2json failed"
  elif [ ! -x "$bin/bazel/go/test2json" ]; then
    why="//bazel/go:test2json built no executable $bin/bazel/go/test2json"
  elif ! cp -f -- "$bin/bazel/go/test2json" "$RUNNER_TEMP/test2json"; then
    why="copying //bazel/go:test2json to $RUNNER_TEMP/test2json failed"
  fi
  if [ -n "$why" ]; then
    echo "::warning::ci-leg: $job leg $leg: $why, so the evidence step fails when it has a Go result to convert" >&2
    return 0
  fi
  printf '%s\n' "$RUNNER_TEMP/test2json" > "$legdir/test2json"
}

holds() {
  local label
  for label in "${labels[@]}"; do
    [ "$label" != "$1" ] || return 0
  done
  return 1
}

part_set() {
  local quoted=() label
  for label in "${labels[@]}"; do
    quoted+=("\"$label\"")
  done
  printf 'set(%s)' "${quoted[*]}"
}

query_part() {
  local file="$RUNNER_TEMP/ci-leg-part.query"
  printf '%s\n' "$2" > "$file"
  bazel query --query_file="$file" --output=label || fail "the query of $1 failed"
}

inheritors() {
  query_part "the part's tests that inherit $1" "attr(env_inherit, \"\\b$1\\b\", $(part_set))"
}

go_tests() {
  local file="$RUNNER_TEMP/ci-leg-part.query" rules
  printf '%s\n' "let p = $(part_set) in kind(\"(go|sh|service|timed_service)_test rule\", \$p) + attr(tags, \"\\bci-inner\\b\", kind(\"^go_test rule\$\", labels(data, \$p)))" > "$file"
  rules=$(bazel query --query_file="$file" --output=streamed_jsonproto --noproto:rule_inputs_and_outputs \
    --noproto:locations --proto:output_rule_attrs=data,tags) || fail "the query of the part's Go tests failed"
  jq -rn '
    def listed($name): [.attribute[]? | select(.name == $name) | .stringListValue[]?];
    def inner: listed("tags") | any(.[]; . == "ci-inner");
    [inputs | select(.type == "RULE") | .rule] as $rules
    | [$rules[] | select(.ruleClass == "go_test" and inner) | .name] as $inners
    | $rules[] | select(inner | not)
    | select(.ruleClass == "go_test" or any(listed("data")[]; . as $item | any($inners[]; . == $item)))
    | .name' <<<"$rules"
}

stamp_leg() {
  local stamped=$1
  echo "ci-leg: $job leg $leg: stamping the leg's test runs with the contract order, for:"
  sed 's/^/  /' <<<"$stamped"
  mkdir -p "$rc_lines" "$legdir"
  printf '%s\n' "test:ci --stamp=true" "test:ci --workspace_status_command=bazel/go/contract-order-status.sh" > "$rc_lines/stamp.bazelrc"
  printf '%s\n' "$stamped" > "$legdir/stamp"
}

build_image() {
  local variable=$1 tag=$2 readers=$3
  shift 3
  local target=${!#} named identity
  named=$(paste -sd ' ' - <<<"$readers")
  echo "ci-leg: $job leg $leg: building the image $variable=$tag ($target), for:"
  sed 's/^/  /' <<<"$readers"
  export "$variable=$tag"
  bazel test --config=ci "$@" ||
    fail "building the image $variable=$tag ($target) failed, so the tests that read it cannot run: $named"
  identity=$(docker image inspect --format '{{.Id}} {{.Os}}/{{.Architecture}}' "$tag") ||
    fail "$target built, but Docker holds no image $tag, so the tests that read $variable cannot run: $named"
  [[ $identity =~ ^sha256:[0-9a-f]{64}\ linux/amd64$ ]] ||
    fail "the image $tag that $target built is \"$identity\", not one image ID on linux/amd64, the platform the tests that read $variable run: $named"
  echo "ci-leg: $job leg $leg: $variable=$tag is ${identity% *}, ${identity##* }"
  mkdir -p "$legdir"
  printf '%s=%s %s\n' "$variable" "$tag" "$named" >> "$legdir/images"
}

build_envoy_stack() {
  local readers=$1 dir=$RUNNER_TEMP/envoy-stack-bin named bin
  named=$(paste -sd ' ' - <<<"$readers")
  echo "ci-leg: $job leg $leg: preparing the Bazel-built Envoy stack in $dir for:"
  sed 's/^/  /' <<<"$readers"
  bazel build --config=ci //packages/envoy:envoy_stack_binaries ||
    fail "building //packages/envoy:envoy_stack_binaries failed, so the tests that start them cannot run: $named"
  bin=$(bazel info --config=ci bazel-bin) || fail "reading bazel-bin for //packages/envoy:envoy_stack_binaries failed"
  mkdir -p "$dir"
  cp -a "$bin/packages/envoy/envoy_stack_binaries/." "$dir/" ||
    fail "materializing //packages/envoy:envoy_stack_binaries failed: $named"
  export "LEGION_ENVOY_STACK_BIN=$dir"
  mkdir -p "$legdir"
  printf 'LEGION_ENVOY_STACK_BIN=%s %s\n' "$dir" "$named" > "$legdir/envoy-stack"
}

inherits() {
  local name
  for name in "${inherited[@]}"; do
    [ "$name" != "$1" ] || return 0
  done
  return 1
}

prepare_omp() {
  local why="the part's env_inherit holds LEGION_TEST_OMP" base files binary row digest dir
  echo "ci-leg: $job leg $leg: laying out Oh My Pi from //bazel/tools:omp, since $why"
  bazel build --config=ci //bazel/tools:omp //bazel/tools:omp_row ||
    fail "building //bazel/tools:omp failed, so the tests that run Oh My Pi cannot run ($why)"
  base=$(bazel info --config=ci output_base) || fail "reading Bazel's output base for //bazel/tools:omp failed ($why)"
  files=$(bazel cquery --config=ci --output=files 'set(//bazel/tools:omp //bazel/tools:omp_row)') ||
    fail "reading the files of //bazel/tools:omp failed ($why)"
  binary=$(sed -n '/\/bin\/omp$/p' <<<"$files")
  row=$(sed -n '/\/ci_tools_row\.txt$/p' <<<"$files")
  [ -n "$binary" ] && [ -n "$row" ] && [ -f "$base/$row" ] ||
    fail "//bazel/tools:omp and //bazel/tools:omp_row name no bin/omp and ci_tools_row.txt under $base (cquery printed: $files)"
  read -r _ _ digest _ < "$base/$row" || true
  [[ $digest =~ ^[0-9a-f]{64}$ ]] ||
    fail "$row names no sha256 of the Oh My Pi archive (it reads \"$(< "$base/$row")\")"
  dir=$RUNNER_TEMP/omp-$digest
  rm -rf "$dir"
  mkdir -p "$dir"
  cp -a "$base/${binary%/bin/omp}/." "$dir/" || fail "laying out Oh My Pi at $dir failed"
  [ -x "$dir/bin/omp" ] || fail "$dir/bin/omp is no executable after the layout"
  export "LEGION_TEST_OMP=$dir/bin/omp"
  mkdir -p "$legdir"
  printf 'LEGION_TEST_OMP=%s\n' "$dir/bin/omp" > "$legdir/omp"
  echo "ci-leg: $job leg $leg: LEGION_TEST_OMP=$dir/bin/omp, the archive of sha256 $digest"
}

export_prepared() {
  local record assignment
  for record in "$legdir/images" "$legdir/envoy-stack" "$legdir/omp"; do
    [ -f "$record" ] || continue
    while read -r assignment _; do
      export "${assignment?}"
    done < "$record"
  done
}

cmd_service() {
  [ ! -e "$rc" ] || fail "$rc exists already; the service step writes it once"
  local images='{}' settings='{}'
  if [ "$job" = test-browser ]; then
    [ -n "${BROWSER_IMAGE:-}" ] ||
      fail "BROWSER_IMAGE is unset: every test of a test-browser leg runs in the job's container, whose image and options key them"
    images=$(jq -cn --arg image "$BROWSER_IMAGE" '{container: $image}')
    settings=$(jq -cn --arg options "${BROWSER_CONTAINER_OPTIONS:-}" '{container: {options: $options}}')
  fi
  if [ "$job" = test-browser ] && [ "$playwright" = true ]; then
    bash "$script_dir/dispatch-browser-runtime-inputs.sh" --bazelrc "$rc" ||
      fail "the browser shards' runtime inputs are unknown (the error above names the cause)"
    echo "ci-leg: $job leg $leg: the browser runtime inputs are this leg's service identities"
  else
    bazel run --config=ci //tools/bazelci/cmd/runtime-inputs -- services \
      --images-json "$images" --settings-json "$settings" --bazelrc "$rc"
    [ -s "$rc" ] || fail "runtime-inputs services wrote no $rc"
  fi
  local lines=()
  if [ "$job" = test-arm64 ]; then
    lines+=("test:ci --test_env=GOCACHE=/home/runner/.cache/go-build")
  fi
  local file line
  for file in "$rc_lines"/*.bazelrc; do
    [ -f "$file" ] || continue
    while IFS= read -r line || [ -n "$line" ]; do
      [ -n "$line" ] || continue
      [[ $line =~ ^test:ci\ --[a-z_]+=[^[:space:]] ]] ||
        fail "$file: \"$line\" is no test:ci --<option>=<value> line"
      case "$line" in
        *LEGION_RUN_FUZZ_ITERS* | *LEGION_KEPT_PROPERTY_RUNS*)
          fail "$file: \"$line\" names a variable that reaches its targets from the test step's environment alone"
          ;;
      esac
      lines+=("$line")
    done < "$file"
  done
  local twice
  twice=$({ cat "$rc"; printf '%s\n' "${lines[@]}"; } | sed -n 's/^test:ci --test_env=\([^=]*\)=.*/\1/p' | sort | uniq -d | paste -sd ' ' -)
  [ -z "$twice" ] || fail "runtime.bazelrc would set $twice more than once"
  if [ "${#lines[@]}" -gt 0 ]; then
    printf '%s\n' "${lines[@]}" >> "$rc"
  fi
  chmod a-w "$rc"
  mkdir -p "$legdir"
  local sum
  sum=$(sha256sum < "$rc")
  printf '%s\n' "${sum%% *}" > "$rc_record"
  echo "ci-leg: $job leg $leg: froze $rc, SHA-256 ${sum%% *}:"
  cat "$rc"
}

oom_kills() {
  local file count='' cgroup=''
  case "$1" in
    vmstat) file=${CI_LEG_VMSTAT:-/proc/vmstat} ;;
    cgroup)
      file=${CI_LEG_MEMORY_EVENTS:-}
      if [ -z "$file" ]; then
        cgroup=$(awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup 2> /dev/null) || cgroup=''
        file=/sys/fs/cgroup$cgroup/memory.events
      fi
      ;;
  esac
  count=$(awk '$1 == "oom_kill" { print $2; exit }' "$file" 2> /dev/null) || count=''
  if [[ $count =~ ^[0-9]+$ ]]; then printf '%s' "$count"; else printf null; fi
}

oom_span() {
  if [ "$1" = null ] || [ "$2" = null ]; then printf unreadable; else printf '%s to %s' "$1" "$2"; fi
}

oom_control() {
  local status=0
  if [ -n "${CI_LEG_OOM_CONTROL:-}" ]; then
    bash -c "$CI_LEG_OOM_CONTROL" > /dev/null 2>&1 || status=$?
  else
    timeout 30 sudo -n systemd-run --scope --quiet -p MemoryMax=32M -p MemorySwapMax=0 -- tail /dev/zero \
      > /dev/null 2>&1 || status=$?
  fi
  if [ "$status" -eq 137 ]; then printf ran; else printf 'not_run (exit %s)' "$status"; fi
}

oom_controlled() {
  if [ "$1" != ran ]; then
    printf '%s' "$3"
  elif [ "$2" != null ] && [ "$3" != null ] && [ "$3" -eq $(($2 + 1)) ]; then
    printf '%s' "$3"
  else
    printf null
  fi
}

oom_killers() {
  local state oomd earlyoom
  state=$(systemctl is-active systemd-oomd 2> /dev/null) || true
  oomd=${state:-unknown}
  state=$(systemctl is-active earlyoom 2> /dev/null) || true
  earlyoom=${state:-unknown}
  printf 'systemd-oomd %s, earlyoom %s' "$oomd" "$earlyoom"
}

machine_line() {
  local memory swap disk load largest="" pid rss comm target package where
  if [ -n "${CI_LEG_MACHINE_SNAPSHOT:-}" ]; then
    { read -r memory swap disk load
      while IFS=$'\t' read -r rss comm where || [ -n "$rss" ]; do
        where=${where//$'\n'/ }
        largest+="${largest:+, }$comm $((rss / 1024)) MB${where:+ ($where)}"
      done
    } < "$CI_LEG_MACHINE_SNAPSHOT"
  else
    memory=$(awk '/^MemAvailable:/ { print $2 }' /proc/meminfo)
    swap=$(awk '/^SwapTotal:/ { total = $2 } /^SwapFree:/ { free = $2 } END { print total - free }' /proc/meminfo)
    disk=$(df -Pk / | awk 'NR == 2 { print $4 }')
    load=$(cut -d ' ' -f 1 /proc/loadavg)
    while read -r pid rss comm; do
      target=$(test_target_of "$pid")
      package=""
      if [ "$comm" = compile ]; then
        package=$(awk -v RS='\0' 'next_is_package { print; exit } $0 == "-p" { next_is_package = 1 }' "/proc/$pid/cmdline" 2> /dev/null) || package=""
      fi
      where="${package:+$package}${package:+${target:+ in }}${target}"
      where=${where//$'\n'/ }
      largest+="${largest:+, }$comm $((rss / 1024)) MB${where:+ ($where)}"
    done < <(ps -eo pid=,rss=,comm= --sort=-rss | head -n 3)
  fi
  echo "ci-leg: machine $(date -u +%H:%M:%SZ): available memory ${memory:-unknown} kB, swap used ${swap:-unknown} kB, free disk ${disk:-unknown} kB, load ${load:-unknown}; largest: ${largest:-unknown}"
}

test_target_of() {
  local pid=$1 target
  for _ in $(seq 8); do
    [ -n "$pid" ] && [ "$pid" != 0 ] && [ "$pid" != 1 ] || return 0
    target=$(awk -v RS='\0' 'sub(/^TEST_TARGET=/, "") { print; exit }' "/proc/$pid/environ" 2> /dev/null) || target=""
    if [ -n "$target" ]; then
      printf '%s' "$target"
      return 0
    fi
    pid=$(awk '/^PPid:/ { print $2 }' "/proc/$pid/status" 2> /dev/null) || return 0
  done
}

go_ledger() {
  bash "$script_dir/leg-evidence.sh" ledger "$job" "$leg" "$1" "$2"
}

cmd_evidence() {
  local status=0
  bash "$script_dir/leg-evidence.sh" "$job" "$leg" "$1" || status=$?
  exit "$status"
}

forward_cut() {
  cut="${cut:+$cut, then }$1"
  if [ "$signals" -lt 2 ]; then
    signals=$((signals + 1))
    kill -INT "$pid" 2> /dev/null || true
  fi
}

cmd_ordinary() {
  frozen_rc
  local fresh=()
  case "${CI_LEG_FRESH:-}" in
    true) fresh=(--nocache_test_results) ;;
    '' | false) ;;
    *) fail "CI_LEG_FRESH is $CI_LEG_FRESH; want true, false or empty" ;;
  esac
  local fast=()
  if fast_only; then
    fast=(--test_timeout_filters=short,moderate --test_tag_filters=-external)
  fi
  mkdir -p "$legdir/ordinary"
  local step_minutes margin=${CI_LEG_DEADLINE_MARGIN_SECONDS:-60} remaining
  step_minutes=$(jq -r --arg job "$job" --arg leg "$leg" '.legs[$job][$leg].step_minutes // "missing"' "$manifest")
  [[ $step_minutes =~ ^[0-9]+$ ]] && [ "$step_minutes" -ge 2 ] ||
    fail "the selection manifest gives $job leg $leg the test step limit $step_minutes; want whole minutes, at least 2 (targets.py's step_minutes)"
  [[ $margin =~ ^[0-9]+$ ]] || fail "CI_LEG_DEADLINE_MARGIN_SECONDS is $margin; want whole seconds"
  go_ledger ordinary "$part"
  machine_line || true
  local control control_vmstat control_cgroup vmstat_shown cgroup_shown vmstat_before cgroup_before
  control_vmstat=$(oom_kills vmstat)
  control_cgroup=$(oom_kills cgroup)
  control=$(oom_control)
  vmstat_shown=$(oom_kills vmstat)
  cgroup_shown=$(oom_kills cgroup)
  vmstat_before=$(oom_controlled "$control" "$control_vmstat" "$vmstat_shown")
  cgroup_before=$(oom_controlled "$control" "$control_cgroup" "$cgroup_shown")
  if [ "$control" = ran ]; then
    echo "ci-leg: $job leg $leg: a planted out-of-memory kill moved the counts: machine $(oom_span "$control_vmstat" "$vmstat_shown"), job cgroup $(oom_span "$control_cgroup" "$cgroup_shown"); a count it did not raise by 1 reads as unread; userspace killers: $(oom_killers)"
  else
    echo "ci-leg: $job leg $leg: the planted out-of-memory kill did not run ${control#not_run }, so the counts are used as read, unproven; userspace killers: $(oom_killers)"
  fi
  (
    nap=''
    trap '[ -z "$nap" ] || { kill "$nap"; wait "$nap"; } 2> /dev/null; exit 0' TERM
    while :; do
      sleep "${CI_LEG_MACHINE_SECONDS:-15}" < /dev/null > /dev/null 2>&1 &
      nap=$!
      wait "$nap" || exit 0
      machine_line || true
    done
  ) &
  local watch=$! status=0 started=$SECONDS pid last signals=0 cut='' timer
  (exec bazel --bazelrc="$rc" test --config=ci "${fresh[@]}" "${fast[@]}" --experimental_remote_cache_eviction_retries=0 \
    --build_event_json_file="$legdir/ordinary/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs --target_pattern_file="$part") &
  pid=$!
  trap 'forward_cut SIGINT' INT
  trap 'forward_cut SIGTERM' TERM
  trap 'forward_cut deadline' USR1
  remaining=$((step_minutes * 60 - margin - SECONDS))
  (
    nap=''
    trap '[ -z "$nap" ] || { kill "$nap"; wait "$nap"; } 2> /dev/null; exit 0' TERM
    if [ "$remaining" -gt 0 ]; then
      sleep "$remaining" &
      nap=$!
      wait "$nap" || exit 0
    fi
    kill -USR1 "$$" 2> /dev/null || true
  ) < /dev/null > /dev/null 2>&1 &
  timer=$!
  while :; do
    status=0
    wait "$pid" || status=$?
    kill -0 "$pid" 2> /dev/null || break
  done
  last=0
  wait "$pid" || last=$?
  status=$last
  trap '' USR1
  kill "$timer" "$watch" 2> /dev/null || true
  wait "$timer" 2> /dev/null || true
  wait "$watch" 2> /dev/null || true
  local why='' named="the leg's deadline"
  case "$cut" in
    '') ;;
    deadline*) why="$named, $margin s before the step's limit${cut#deadline}" ;;
    *) why="the step was signalled (${cut//deadline/$named}) at the step's limit or the run's cancel" ;;
  esac
  if [ -n "$cut" ]; then
    printf '%s cut: %s, and Bazel was interrupted\n' "$status" "$why" > "$legdir/ordinary/status"
  elif [ "$status" -eq 130 ] || [ "$status" -eq 143 ]; then
    printf '%s cut: the Bazel client ended on a signal this step did not forward\n' "$status" \
      > "$legdir/ordinary/status"
  else
    printf '%s\n' "$status" > "$legdir/ordinary/status"
  fi
  local vmstat_after cgroup_after
  vmstat_after=$(oom_kills vmstat)
  cgroup_after=$(oom_kills cgroup)
  printf '{"vmstat":{"before":%s,"after":%s},"cgroup":{"before":%s,"after":%s},"control":"%s"}\n' \
    "$vmstat_before" "$vmstat_after" "$cgroup_before" "$cgroup_after" "$control" > "$legdir/ordinary/oom-kills.json"
  echo "ci-leg: $job leg $leg: the out-of-memory killer's count while Bazel ran: machine $(oom_span "$vmstat_before" "$vmstat_after"), job cgroup $(oom_span "$cgroup_before" "$cgroup_after")"
  printf '%s\n' "$((SECONDS - started))" > "$legdir/ordinary/wall-seconds"
  echo "ci-leg: $job leg $leg: the ordinary run exited $status; the verdict step judges its BEP"
  case "$cut" in
    '') ;;
    deadline*)
      echo "::error::ci-leg: $job leg $leg: the ordinary run was cut at $why; its evidence, upload and verdict steps still run, after the daily pair's step on a run that owes it, which has a limit of its own" >&2
      exit 1
      ;;
    *)
      echo "::error::ci-leg: $job leg $leg: the ordinary run was cut: $why; after the step's limit its evidence, upload and verdict steps run, and on a cancelled run they skip" >&2
      exit 1
      ;;
  esac
}

cmd_daily() {
  mkdir -p "$legdir/daily"
  frozen_rc
  if [ "${#daily[@]}" -eq 0 ]; then
    jq -n --arg leg "$job-$leg" --arg part "$part" \
      '{leg: $leg, part: $part, labels: $ARGS.positional, comparison: "none owed: the daily set is empty, each label tagged external or withheld (the manifest says why)"}' \
      --args "${labels[@]}" > "$legdir/daily/empty"
    echo "ci-leg: $job leg $leg: the daily set is empty, so no run from nothing and no comparison"
    return 0
  fi
  printf '%s\n' "${daily[@]}" > "$legdir/daily/set.txt"
  mkdir -p "$legdir/fresh" "$fresh_base"
  go_ledger fresh "$legdir/daily/set.txt"
  echo "ci-leg: $job leg $leg: running ${#daily[@]} target(s) from nothing in $fresh_base (${#labels[@]} in the part; the rest are tagged external or withheld)"
  local status=0
  bazel --output_base="$fresh_base" --bazelrc="$rc" test --config=ci "${FROM_NOTHING[@]}" \
    --build_event_json_file="$legdir/fresh/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs --target_pattern_file="$legdir/daily/set.txt" || status=$?
  printf '%s\n' "$status" > "$legdir/fresh/status"
  bazel --output_base="$fresh_base" --bazelrc="$rc" shutdown || true
  local evidence=0
  bash "$script_dir/leg-evidence.sh" "$job" "$leg" fresh || evidence=$?
  local targets=() label
  for label in "${daily[@]}"; do
    targets+=(--target "$label")
  done
  status=0
  bazel --bazelrc="$rc" run --config=ci //tools/bazelci/cmd/bazel-cache -- daily \
    --cached-bep "$legdir/ordinary/bep.json" --fresh-bep "$legdir/fresh/bep.json" \
    --suite "$job-$leg" "${targets[@]}" --artifacts "$legdir/daily" > "$legdir/daily/comparison.txt" || status=$?
  printf '%s\n' "$status" > "$legdir/daily/status"
  cat "$legdir/daily/comparison.txt"
  echo "ci-leg: $job leg $leg: the run from nothing exited $(< "$legdir/fresh/status") and the comparator $status; the verdict step judges both"
  if [ -s "$legdir/fresh/cache-hits.txt" ]; then
    echo "ci-leg: $job leg $leg: a cache served the run from nothing: $(paste -sd ';' "$legdir/fresh/cache-hits.txt")"
  fi
  [ "$evidence" -eq 0 ] || fail "keeping the fresh run's evidence failed with status $evidence (leg-evidence.sh, with its Go ledger)"
}

problems=()
problem() {
  echo "::error::ci-leg: $job leg $leg: $*" >&2
  problems+=("$*")
}

report_ordinary_work() {
  local actual=$1 predicted wall=unknown
  predicted=$(jq -r --arg job "$job" --arg leg "$leg" '.legs[$job][$leg].predicted_test_seconds // "unknown"' "$manifest")
  if [ -f "$legdir/ordinary/wall-seconds" ]; then
    wall=$(< "$legdir/ordinary/wall-seconds")
  fi
  echo "ci-leg: $job leg $leg: predicted test work $predicted s; actual executed test work $actual s; ordinary wall $wall s (test work is uncached execution summed across tests)"
}

judge() {
  local run=$1 requested=$2
  local bep=$legdir/$run/bep.json verdict=$legdir/$run/verdict.json
  if [ ! -f "$bep" ]; then
    problem "a non-empty part whose $run run left no BEP: $bep is missing"
    if [ "$run" = ordinary ]; then report_ordinary_work unknown; fi
    return 0
  fi
  local status=0
  bazel --bazelrc="$rc" run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test \
    --requested "$requested" --action-logs "$legdir/$run/action-stderr" "$bep" > "$verdict" || status=$?
  if [ "$status" -ne 0 ]; then
    problem "the verdict reader failed on the $run run's BEP: it exited $status"
    if [ "$run" = ordinary ]; then report_ordinary_work unknown; fi
    return 0
  fi
  if ! jq -e 'type == "object" and (.outcome | type) == "string" and (.targets | type) == "array"' "$verdict" > /dev/null 2>&1; then
    problem "the verdict reader printed no judgment of the $run run: $(head -c 300 "$verdict")"
    if [ "$run" = ordinary ]; then report_ordinary_work unknown; fi
    return 0
  fi
  if [ "$run" = ordinary ]; then
    local actual
    actual=$(jq -r '
      if (.test_work.seconds | type) != "number" then "unknown"
      elif .test_work.complete == true then (.test_work.seconds | tostring)
      else ((.test_work.seconds | tostring) + " (partial BEP)") end
    ' "$verdict")
    report_ordinary_work "$actual"
  fi
  local reasons reason
  reasons=$(jq -r --rawfile requested "$requested" --arg run "$run" '
    ($requested | split("\n") | map(select(length > 0))) as $want
    | (reduce .targets[] as $t ({}; .[$t["label"]] = $t)) as $by
    | (if .outcome == "PASS" and .complete == true then empty
       else "the \($run) run is \(.outcome), complete \(.complete)\(if (.reasons // []) == [] then "" else ": " + (.reasons | join("; ")) end)" end),
      ($want[] as $wanted | $by[$wanted] as $t
       | if $t == null then "\($wanted): no judgment in the \($run) run"
         elif $t.outcome == "PASS" and $t.complete == true then empty
         else "\($wanted): \($t.outcome), complete \($t.complete): \([$t.reasons[]?, ($t.configurations[]? | .reasons[]?)] | join("; "))" end)
  ' "$verdict")
  while IFS= read -r reason; do
    [ -z "$reason" ] || problem "$reason"
  done <<< "$reasons"
}

cmd_verdict() {
  if [ "${#labels[@]}" -eq 0 ]; then
    local recorded=
    if [ -f "$legdir/empty-part" ]; then
      recorded=$(< "$legdir/empty-part")
    fi
    [ "$recorded" = "$manifest_sha" ] ||
      fail "an empty part with no record of its validation: $legdir/empty-part holds \"$recorded\", not selection.json's SHA-256 $manifest_sha"
    echo "ci-leg: $job leg $leg: PASS, a validated empty part (selection.json $manifest_sha)"
    return 0
  fi
  judge ordinary "$part"
  local owed=false
  case "${CI_DAILY_PAIR:-}" in
    true) owed=true ;;
    '' | false) ;;
    *) fail "CI_DAILY_PAIR is $CI_DAILY_PAIR; want true, false or empty" ;;
  esac
  if [ -d "$legdir/daily" ] || [ "$owed" = true ]; then
    if [ -f "$legdir/daily/empty" ]; then
      echo "ci-leg: $job leg $leg: no daily comparison owed ($legdir/daily/empty)"
    elif [ ! -f "$legdir/daily/set.txt" ]; then
      problem "a daily pair is owed and the daily step left neither $legdir/daily/empty nor its set $legdir/daily/set.txt"
    else
      judge fresh "$legdir/daily/set.txt"
      if [ ! -f "$legdir/fresh/cache-hits.txt" ]; then
        problem "the daily step left no record of the caches that served its run from nothing ($legdir/fresh/cache-hits.txt)"
      else
        local hit
        while IFS= read -r hit; do
          [ -z "$hit" ] || problem "the run from nothing is no run from nothing: $hit"
        done < "$legdir/fresh/cache-hits.txt"
      fi
      local compared=missing
      if [ -f "$legdir/daily/status" ]; then
        compared=$(< "$legdir/daily/status")
      fi
      [ "$compared" = 0 ] || problem "the daily comparator's status is $compared, not 0 ($legdir/daily/comparison.txt)"
    fi
  fi
  if [ "${#problems[@]}" -gt 0 ]; then
    echo "ci-leg: $job leg $leg: FAIL, ${#problems[@]} reason(s) above" >&2
    exit 1
  fi
  echo "ci-leg: $job leg $leg: PASS, every label of its part PASS and complete"
}

cmd_failed_targets() {
  local status=0
  bash "$script_dir/leg-failed-targets.sh" "$job" "$leg" "$rc" || status=$?
  exit "$status"
}
fast_only() {
  [ "$(field route)" = pull_request ]
}

VARIABLE_RESTORES=(uv=LEGION_TEST_UV docker-plugin=ENVOY_INFRA_DOCKER_PLUGIN worker-tar-cache=LEGION_WORKER_TAR_CACHE)

cmd_restores() {
  local empty=false whole=false infra=false darwin_vet=false label pair output variable wanted name restores=()
  [ "${#labels[@]}" -gt 0 ] || [ "$docker" = true ] || empty=true
  if [ "${#labels[@]}" -gt 0 ] && ! fast_only; then
    whole=true
  fi
  for label in "${labels[@]}"; do
    case "$label" in
      //packages/envoy/infra:go_vet_darwin | //packages/envoy/infra/host:host_pulumilive_test) infra=$whole ;;
      //packages/envoy:go_vet_darwin) darwin_vet=$whole ;;
    esac
  done
  echo "empty=$empty" >> "${GITHUB_OUTPUT:?ci-leg: restores writes its outputs to GITHUB_OUTPUT, which is unset}"
  echo "host-go=$whole" >> "$GITHUB_OUTPUT"
  echo "buildx=$whole" >> "$GITHUB_OUTPUT"
  echo "go-envoy-infra=$infra" >> "$GITHUB_OUTPUT"
  echo "go-envoy-darwin-vet=$darwin_vet" >> "$GITHUB_OUTPUT"
  echo "dispatch-build-cache=$dispatch_build_cache" >> "$GITHUB_OUTPUT"
  for pair in "${VARIABLE_RESTORES[@]}"; do
    output=${pair%%=*} variable=${pair#*=} wanted=false
    for name in "${inherited[@]}"; do
      [ "$name" != "$variable" ] || wanted=true
    done
    echo "$output=$wanted" >> "$GITHUB_OUTPUT"
    restores+=("$output=$wanted")
  done
  echo "docker=$docker" >> "$GITHUB_OUTPUT"
  if [ "$empty" = true ]; then
    echo "ci-leg: $job leg $leg: an empty part, so the leg skips its restores, installs and setup (empty=true)"
  elif [ "${#labels[@]}" -eq 0 ]; then
    echo "ci-leg: $job leg $leg: an empty part whose entry says docker, so the leg sets up and runs the test Docker's canary (empty=false)"
  fi
  echo "ci-leg: $job leg $leg: empty=$empty host-go=$whole buildx=$whole go-envoy-infra=$infra go-envoy-darwin-vet=$darwin_vet docker=$docker ${restores[*]}"
}

if [ "$command" = evidence ]; then
  cmd_evidence "$4"
fi
validate_selection
export_prepared
case "$command" in
  restores) cmd_restores ;;
  validate) cmd_validate ;;
  verdict) cmd_verdict ;;
  failed-targets) cmd_failed_targets ;;
  *)
    if [ "${#labels[@]}" -eq 0 ]; then
      echo "ci-leg: $job leg $leg: a validated empty part, so $command runs nothing"
      if [ "$command" = ordinary ]; then
        echo "ci-leg: $job leg $leg: predicted test work 0 s; actual executed test work 0 s; ordinary wall 0 s (empty part)"
      fi
      exit 0
    fi
    "cmd_$command"
    ;;
esac
