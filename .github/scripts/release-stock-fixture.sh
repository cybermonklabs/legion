#!/usr/bin/env bash

if [[ ${BASH_SOURCE[0]} != "$0" && ${BASH_SOURCE[0]##*/} == ci-tools.sh ]]; then
  ci_tools_fetch() {
    local root directory
    root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
    directory=${2%/*}
    [ -s "$root/.github/ci-tools.yaml" ]
    printf '#!/bin/sh\nexit 0\n' > "$directory/crane"
    chmod +x "$directory/crane"
    tar -czf "$2" -C "$directory" crane
    rm -- "$directory/crane"
  }
  return
fi
set -euo pipefail

implementation=${BASH_SOURCE[0]}
if [[ -L $implementation ]]; then implementation=$(realpath -- "$implementation"); fi
scripts=$(cd -- "$(dirname -- "$implementation")" && pwd)
root=$(cd -- "$scripts/../.." && pwd)

seed() {
  local history=$1 path
  git init -q -b main "$history"
  for path in .github/workflows/{release,dispatch-grant-backfill,worker-image}.yaml \
      .github/{release-version-args,go-release-targets}.json \
      .github/actions/setup-worker-release/action.yml \
      .bazelversion .omp-pin .github/ci-tools.yaml .github/scripts/ci-tools.sh \
      .github/actions/setup-bazel/{downloader.cfg,home-rc.sh,sandbox-rc.sh,sandbox.bazelrc} \
      packages/daemon/docker/worker.Dockerfile \
      tools/worker-release/release-{args.jq,workflow.jq,workflow.yq}; do
    [[ -s $root/$path ]]
    install -D -m 600 "$root/$path" "$history/$path"
  done
}

seed_listener_archives() {
  local directory=$1 name
  for name in {legion-envoy,merge-bot-check}-{amd64,arm64}; do
    printf '%s' "$name" > "$directory/$name.tar.gz"
  done
}

stock() {
  local binary harness tools
  binary=$(realpath -- "$1")
  harness=$(realpath -- "$2")
  shift 2
  [[ -x $binary && -x $harness && -s $root/.github/actions/setup-worker-release/action.yml ]]
  tools=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-stock-tools.XXXXXXXX")
  ln -s -- "$binary" "$tools/worker-release"
  PATH="$tools:$PATH" exec "$harness" "$@"
}

notice_context() {
  local origin=$1 revision=$2 temp=$3 output=$3/worker-notice-sources
  [[ $revision =~ ^[0-9a-f]{40}$ ]]
  mkdir -p -- "$output"
  git --git-dir="$origin" cat-file blob "$revision:.github/release-version-args.json" > "$output/version-profiles.json"
  git --git-dir="$origin" cat-file blob "$revision:packages/daemon/docker/worker.Dockerfile" > "$output/worker.Dockerfile"
  jq -cn --arg directory "$output" '{"build-contexts":("worker-notice-sources="+$directory)}'
}

notice_plan() {
  local evidence='' context='' source baseline comparison
  while [[ $# -gt 0 ]]; do
    case $1 in
      --notice-evidence) evidence=$2; shift 2 ;;
      --notice-context) context=$2; shift 2 ;;
      *) shift ;;
    esac
  done
  IFS=: read -r source baseline comparison <<< "$evidence"
  if [[ $source == "$GITHUB_SHA" && ( $baseline == initial || $baseline =~ ^[0-9a-f]{40}$ ) &&
        ( $comparison == same || $comparison == different ) ]]; then
    printf 'notice_ready=true\nnotice_baseline=%s\nnotice_context=%s\n' "$baseline" "$context"
  else
    printf 'notice_ready=false\n'
  fi
}

record_upload() {
  local catalog=$1 run=$2 attempt=$3 options=$4 path=$5 name archive id key digest= receipt
  [[ $run =~ ^[1-9][0-9]{0,14}$ && $attempt =~ ^[1-9][0-9]{0,14}$ ]]
  name=$(jq -r '.name // ""' <<< "$options")
  archive=$(jq -r 'if has("archive") then .archive else true end' <<< "$options")
  case $archive in
    false)
      [[ -f $path && ! -L $path && -z $name ]]
      name=${path##*/}
      digest=$(sha256sum < "$path")
      digest=${digest%% *} ;;
    true) ;;
    *) return 1 ;;
  esac
  [[ $name =~ ^[A-Za-z0-9._-]+$ && $name != . && $name != .. ]]
  # The fixture allocates stable positive IDs per run, attempt and upload name.
  # Raw uploads return the SHA-256 of the exact file the workflow supplied.
  key=$(printf '%s\n' "$run" "$attempt" "$name" | sha256sum)
  id=$((16#${key:0:12} + 1))
  mkdir -p -- "$catalog/names"
  receipt=$(jq -cn --arg name "$name" --arg id "$id" --arg digest "$digest" --arg run "$run" --arg attempt "$attempt" \
    '{name:$name,run:$run,attempt:$attempt,outputs:({"artifact-id":$id} + if $digest=="" then {} else {"artifact-digest":$digest} end)}')
  if [[ -e $catalog/names/$name || -e $catalog/$id ]]; then
    printf 'Fixture artifact %s was already uploaded.\n' "$name" >&2
    return 1
  fi
  printf '%s\n' "$receipt" > "$catalog/$id"
  printf '%s\n' "$id" > "$catalog/names/$name"
  printf '%s\n' "$receipt"
}

build_output() {
  local job=$1 options=$2 output destination target type work labels
  output=$(jq -er '.outputs' <<< "$options")
  target=$(jq -r '.target // ""' <<< "$options")
  [[ $output =~ ^type=(local|oci),dest=([^,]+)$ ]]
  type=${BASH_REMATCH[1]}
  destination=${BASH_REMATCH[2]}
  [[ ${destination%/*} == "$RUNNER_TEMP" ]]
  case "$target:$type" in
    dist-input:local) mkdir -- "$destination" ;;
    worker-contract:local)
      mkdir -- "$destination"
      printf '1 1\n' > "$destination/contract-range" ;;
    *:oci)
      case $job in
        worker_image|worker_image_test)
          labels=$(jq -ec '
            (.labels | split("\n") | map(select(test("\\S")))) as $lines |
            [$lines[] | capture("^(?<key>[a-zA-Z0-9._-]+)=(?<value>.*)$")] |
            select(length == ($lines | length) and length == (map(.key) | unique | length)) | from_entries' <<< "$options")
          bash "$scripts/release-stock-worker.sh" seed "$destination" "" "$labels" ;;
        *)
          work=$(mktemp -d "$RUNNER_TEMP/build-output.XXXXXXXX")
          printf '{"manifests":[{"digest":"%s"}]}\n' "$FIXTURE_DIGEST" > "$work/index.json"
          tar -cf "$destination" -C "$work" index.json ;;
      esac ;;
    *) return 2 ;;
  esac
}

extra_upload() {
  local catalog=$1 run=$2 attempt=$3 name=$4 directory="$1/extras/$4"
  [[ $name =~ ^[A-Za-z0-9_-][A-Za-z0-9._-]*$ ]]
  mkdir -p -- "$catalog/extras"
  mkdir -- "$directory"
  printf 'replaced' > "$directory/$name"
  record_upload "$catalog" "$run" "$attempt" '{"archive":false}' "$directory/$name" >/dev/null
}

record_action() {
  local catalog=$1 run=$2 attempt=$3 receipt name id key next
  receipt=$(record_upload "$@")
  name=$(jq -er '.name' <<< "$receipt")
  if [[ $name =~ ^legion-assets-([0-9a-f]{64})-$attempt-linux-amd64\.tar\.gz$ ]]; then
    key=${BASH_REMATCH[1]}
    id=$(jq -er '.outputs["artifact-id"]' <<< "$receipt")
    case ${FIXTURE_CASE:-} in
      legion-extra-artifact)
        next="legion-assets-$key-$((attempt + 1))-linux-amd64.tar.gz"
        extra_upload "$catalog" "$run" "$((attempt + 1))" "$next" ;;
      legion-archive|legion-rogue-selected-member|legion-corrupt-selected-bytes)
        mkdir -p -- "$catalog/faults"
        case $FIXTURE_CASE in
          legion-archive) printf 'missing\n' ;;
          legion-rogue-selected-member) printf 'surplus\n' ;;
          legion-corrupt-selected-bytes) printf 'bytes\n' ;;
        esac > "$catalog/faults/$id" ;;
    esac
  fi
  if [[ -n ${FIXTURE_JOB_SCOPE:-} ]]; then event upload "$FIXTURE_JOB_SCOPE" "$name" "${5##*/}"; fi
  printf '%s\n' "$receipt"
}

apply_download_fault() {
  local catalog=$1 name=$2 destination=$3 id path
  [[ $name =~ ^[A-Za-z0-9_-][A-Za-z0-9._-]*$ ]]
  id=$(<"$catalog/names/$name")
  [[ $id =~ ^[1-9][0-9]{0,14}$ ]]
  if [[ ! -f $catalog/faults/$id ]]; then return 0; fi
  path="$destination/$name"
  [[ -f $path && ! -L $path ]]
  case $(<"$catalog/faults/$id") in
    missing) rm -- "$path" ;;
    surplus) printf 'replaced' > "$destination/unplanned.tar.gz" ;;
    bytes) printf 'changed' >> "$path" ;;
    *) return 2 ;;
  esac
}

record_manual_upload() {
  local catalog=$1 run=$2 attempt=$3 options=$4 path=$5 receipt id sum
  receipt=$(record_upload "$catalog" "$run" "$attempt" "$options" "$path")
  id=$(jq -er '.outputs["artifact-id"]' <<< "$receipt")
  mkdir -p -- "$catalog/payload"
  mkdir -- "$catalog/payload/$id"
  cp -- "$path" "$catalog/payload/$id/${path##*/}"
  sum=$(sha256sum < "$path")
  printf '%s\t%s\n' "${path##*/}" "${sum%% *}" > "$catalog/$id.payload"
  if [[ $(jq -er '.name' <<< "$receipt") == worker-oci ]]; then
    case ${FIXTURE_DOWNLOAD_FAULT:-} in
      '') ;;
      missing) rm -- "$catalog/payload/$id/${path##*/}" ;;
      bytes) printf 'changed after upload\n' >> "$catalog/payload/$id/${path##*/}" ;;
      surplus) printf 'unrecorded\n' > "$catalog/payload/$id/surplus.tar" ;;
      *) return 2 ;;
    esac
  fi
  printf '%s\n' "$receipt"
}

download_manual_uploads() (
  local catalog=$1 ids=$2 destination=$3 merge=$4 id name payload expected sum base source
  [[ $ids =~ ^[1-9][0-9]{0,14}(,[1-9][0-9]{0,14})*$ ]]
  local -a chosen entries
  IFS=, read -r -a chosen <<< "$ids"
  shopt -s dotglob nullglob
  for id in "${chosen[@]}"; do
    if ! name=$(jq -er --arg id "$id" --arg run "$BUILD_RUN" '
      select(.run == $run and .outputs["artifact-id"] == $id) | .name' "$catalog/$id"); then
      printf 'Selected upload %s does not identify build run %s.\n' "$id" "$BUILD_RUN" >&2
      return 1
    fi
    [[ $name =~ ^[A-Za-z0-9._-]+$ && $name != . && $name != .. ]]
    IFS=$'\t' read -r payload expected < "$catalog/$id.payload"
    [[ $payload =~ ^[A-Za-z0-9._-]+\.(tar|txt)$ && $expected =~ ^[0-9a-f]{64}$ ]]
    base="$catalog/payload/$id"
    source="$base/$payload"
    entries=("$base"/*)
    if [[ ${#entries[@]} != 1 || ! -f $source || -L $source ]]; then
      printf 'Selected upload %s has missing or surplus files for %s.\n' "$id" "$payload" >&2
      return 1
    fi
    sum=$(sha256sum < "$source")
    if [[ ${sum%% *} != "$expected" ]]; then
      printf 'Selected upload %s differs from its recorded bytes for %s.\n' "$id" "$payload" >&2
      return 1
    fi
    base=$destination
    if [[ $merge == false ]]; then base+=/"$name"; fi
    mkdir -p -- "$base"
    [[ ! -e $base/$payload && ! -L $base/$payload ]]
    cp -- "$source" "$base/$payload"
  done
)

select_uploads() {
  local catalog=$1 options=$2 id name pattern run requested_run ids=() names=()
  shift 2
  if jq -e 'has("artifact-ids")' <<< "$options" >/dev/null; then
    id=$(jq -r '."artifact-ids" // ""' <<< "$options")
    if [[ -z $id ]]; then printf '[]\n'; return; fi
    if [[ ! $id =~ ^[1-9][0-9]{0,14}(,[1-9][0-9]{0,14})*$ ]]; then printf '[]\n'; return; fi
    requested_run=$(jq -r '."run-id" // ""' <<< "$options")
    IFS=, read -r -a ids <<< "$id"
    local -A used=() available=()
    for name; do available[$name]=1; done
    for id in "${ids[@]}"; do
      if [[ -v used[$id] || ! -r $catalog/$id ]]; then printf '[]\n'; return; fi
      name=$(jq -er --arg id "$id" 'select(.outputs["artifact-id"] == $id) | .name' "$catalog/$id")
      [[ $name =~ ^[A-Za-z0-9._-]+$ && $name != . && $name != .. ]]
      run=$(jq -er '.run' "$catalog/$id")
      if [[ ! -r $catalog/names/$name || $(<"$catalog/names/$name") != "$id" ||
        ( -n $requested_run && $run != "$requested_run" ) ]]; then printf '[]\n'; return; fi
      if [[ ! -v available[$name] ]]; then printf '[]\n'; return; fi
      used[$id]=1
      names+=("$name")
    done
  else
    pattern=$(jq -r '.name // .pattern // .artifact // ""' <<< "$options")
    for name; do
      if [[ $name == $pattern ]]; then names+=("$name"); fi
    done
  fi
  jq -cn --args '$ARGS.positional' -- "${names[@]}"
}

select_visible_uploads() (
  local catalog=$1 options=$2 directory
  shift 2
  shopt -s nullglob
  for directory in "$catalog"/extras/*; do set -- "$@" "${directory##*/}"; done
  select_uploads "$catalog" "$options" "$@"
)

job_order() {
  jq -ce '
    def dependencies:
      (.needs // []) | if type=="string" then [.] else . end;
    to_entries as $jobs |
    reduce $jobs[] as $unused ([]; . as $done |
      (first($jobs[] | .key as $id |
        select(($done | index($id)) == null) |
        select(all(.value | dependencies[]; . as $need | ($done | index($need)) != null)) |
        .key) // error("Unresolved workflow job dependencies")) as $job |
      . + [$job])' <<< "$1"
}

arrival_queue() {
  jq -cen --argjson ready "$1" --argjson previous "$2" --arg source "$3" --argjson pushed "$4" \
    --argjson builds "$5" --argjson locks "$6" --argjson outcomes "$7" --argjson events "$8" --argjson releases "$9" '
    def require($ok; $why): if $ok then . else error($why) end;
    def queue($name): {group:$name, "cancel-in-progress":false, queue:"max"};
    ($previous // {pending:[$ready[0]], completed:[], published:[]}) as $state |
    ([$source] + $pushed) as $offers |
    ($state.completed + $state.pending + $pushed) as $known |
    require(($ready|length)>0 and ($ready|unique|length)==($ready|length) and
      all($ready[]; type=="string" and test("\\A[0-9a-f]{40}\\z"));
      "Invalid independent-run readiness data") |
    require($source==$state.pending[0] and ($known|unique|length)==($known|length) and
      all($known[]; . as $run | $ready|index($run)!=null);
      "An independent run was lost, repeated, or started out of readiness order") |
    require($builds == (reduce $offers[] as $run ({}; .["release-packages-build-"+$run]=[[$run],[]]));
      "A push did not enter its own uncancelled build group") |
    require($locks["release.yaml/plan_and_reserve"]==queue("release-production") and
      $locks["release.yaml/publish"]==queue("release-production");
      "The reservation or shared publication queue changed") |
    ($releases|length==1) as $publishing |
    ([$events[] | select(.[0]=="contract-stamp" or .[0]=="reserve" or .[0]=="release" or
      .[:2]==["upload","pi_envoy_build"] or .[:2]==["npm","@sjawhar/pi-envoy"])]) as $writes |
    require(if $publishing then
        ($releases[0][1]) as $tag | ($tag|ltrimstr("pi-envoy-v")) as $version |
        $outcomes==["success","success","success","success"] and
        ($writes|length)==5 and $writes[0]==["contract-stamp","plan_releases"] and
        $writes[1]==["reserve",$tag] and $writes[2][:3]==["upload","pi_envoy_build","pi-envoy-tarball-1"] and
        $writes[3][:3]==["npm","@sjawhar/pi-envoy",$version] and
        (try ($writes[3][3]|fromjson) catch null) == {name:"@sjawhar/pi-envoy",version:$version} and
        $writes[4]==$releases[0]
      else
        $releases==[] and $outcomes==["success","success","skipped","skipped"] and
        $writes==[["contract-stamp","plan_releases"]]
      end; "The observed release did not follow planning, reservation, build, and shared publication") |
    {pending: (($state.pending[1:] + $pushed) | sort_by(. as $run | $ready|index($run))),
      completed:($state.completed+[$source]), published:($state.published+(if $publishing then [$source] else [] end))}'
}

matrix_legs() {
  jq -ce --arg scope "$2" --arg run "$3" --argjson context "$4" '
    (if .=={} then [{}]
     elif keys==["target"] then .target | map({target:.})
     elif keys==["include"] then .include | map(select(type=="object"))
     else error("Unsupported release fixture matrix")
     end) | to_entries | map(
       . as $leg | ($scope + (if .key==0 then "" else ".\(.key)" end)) as $name |
       {name:$name, context:($context |
         .matrix += $leg.value | .strategy["job-index"]=$leg.key |
         .runner.temp=($run + "/" + ($name | gsub("/"; "__")) + "/temp"))})' <<< "$1"
}

merge_outputs() {
  jq -ce '
    reduce (.[] | to_entries[]) as $entry ({};
      if has($entry.key) and $entry.value=="" then .
      elif ((.[$entry.key] // "") | IN("",$entry.value)) then .[$entry.key]=$entry.value
      else error("Conflicting release fixture matrix output: \($entry.key)")
      end)' <<< "$1"
}

matrix_result() {
  local legs=$1 outputs outcomes
  outputs=$(jq -ce 'map(.[1])' <<< "$legs")
  outputs=$(merge_outputs "$outputs")
  outcomes=$(jq -ce 'map(.[0])' <<< "$legs")
  job_result "$outcomes" "$outputs" false
}

job_kind() {
  local id=$1 scope=$2 job=$3 inherited_permissions=$4 inherited_cache=$5 mode=$6 kind writes
  writes=$(jq -cr --argjson inherited "$inherited_permissions" '
    (if has("permissions") then .permissions else $inherited end) |
    . == null or . == "write-all" or (type=="object" and any(.[]; .=="write"))' <<< "$job")
  case "$writes:$id" in
    true:*) kind=publisher ;;
    *:plan_releases|*:targets|*:image_source|*:ref|*:notice_baseline|*:measure|*:freshness|*:report_listener_reservation_failure)
      kind=control ;;
    *) kind=build ;;
  esac
  if [[ $mode == workflow_dispatch ]]; then
    if [[ $writes == true ]]; then event exposed "$scope" 'write token'; fi
    if ! jq -e --argjson inherited "$inherited_cache" '(.["cache-mode"] // $inherited) | IN("read","none")' <<< "$job" >/dev/null; then
      event exposed "$scope" 'writable cache'
    fi
  fi
  printf '%s\n' "$kind"
}

job_cacheable() {
  local json=$1 stateful=$2 failure=$3 hook=$4
  jq -c --arg stateful "$stateful" --arg failure "$failure" --arg hook "$hook" '
    ($stateful != "true" and $failure != "true" and $hook != "true") and
    ((.permissions // {} | if type=="object" then .packages else . end) | IN("write","write-all") | not) and
    (all(.steps[]; ((.uses // "") | startswith("actions/upload-artifact@") or startswith("docker/login-action@")) | not) and
     all(.steps[]; (.with // {}) | has("artifact-ids") | not))' <<< "$json"
}

job_result() {
  local statuses=$1 outputs=$2 cancelled=$3
  jq -cn --argjson statuses "$statuses" --argjson outputs "$outputs" --arg cancelled "$cancelled" '
    {result:(if $cancelled=="true" or any($statuses[]; .=="cancelled") then "cancelled"
             elif any($statuses[]; .=="failure") then "failure" else "success" end),outputs:$outputs}'
}

cancel_after() {
  local active=$1 stopped=$2 scope=$3 job=$4 result=$5
  if [[ $active == true || ( $result != skipped && ( $stopped == "$scope" || $stopped == "$job" ) ) ]]; then
    printf 'true\n'
  else
    printf 'false\n'
  fi
}

step_runs() {
  local kind=$1 key=$2 script=$3
  [[ $key != go ]] || return 1
  if [[ $script == *'revision=$(git rev-parse HEAD)'* && $script == *'is not a commit.'* ]]; then return 0; fi
  case "$kind:$key" in
    publisher:*|control:*|*:pi_dispatch_payload|*:daemon_api|*:worker_start|*:contract_budget|*:build_budget|*:upload_budget) return 0 ;;
  esac
  local native='scripts/(release-(plan|resolve-version|build|smoke|worker-notices|legion-artifacts|distribution|check-daemon-rollback|rollback-target|[a-z]+-[a-z]+-(version|check-packed)|(pi-dispatch|cipher|dispatch-host)-manifest\.sh)|repo-paths|check-loadtest-image|worker-image-check)'
  local tool='aws-provider/(build\.sh|pins\.json)|worker\.oci\.tar|bazel/images/|LOADTEST_DOCKERFILE|TestIntakeImageInventory|(^|[^[:alnum:]_])gh([^[:alnum:]_]|$)'
  [[ $script =~ $native || $script =~ $tool ]]
}

checkout_history() (
  local history=$1 target=$2 origin=$3 revision=$4 path gitdir="$2/.git"
  mkdir -- "$gitdir"
  shopt -s dotglob nullglob
  for path in "$history"/.git/*; do
    case ${path##*/} in objects|logs|hooks|COMMIT_EDITMSG) continue ;; esac
    cp -a -- "$path" "$gitdir/"
  done
  mkdir -p -- "$gitdir/objects/info" "$gitdir/refs/remotes/origin"
  printf '%s\n' "$history/.git/objects" > "$gitdir/objects/info/alternates"
  printf '%s\n' "$revision" > "$gitdir/HEAD"
  cp -- "$origin/refs/heads/main" "$gitdir/refs/remotes/origin/main"
  printf '\n[remote "origin"]\n\turl = %s\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n' "$origin" >> "$gitdir/config"
)

checkout_action() {
  local history=$1 repo=$2 origin=$3 source=$4 options=$5 kind=$6 scope=$7 job=$8
  local revision target depth filter
  revision=$(jq -er --arg source "$source" '.ref // $source | if .=="" then $source else . end' <<< "$options")
  target="$repo/$(jq -er '.path // "."' <<< "$options")"
  depth=$(jq -er '.["fetch-depth"] // 1 | tostring' <<< "$options")
  filter=$(jq -r '.filter // ""' <<< "$options")
  mkdir -p -- "$target"
  event checkout "$job" "$depth" "$filter"
  event checkout-scope "$scope" "$depth" "$filter"
  event checkout-revision "$scope" "$revision" "$(jq -r '.path // "."' <<< "$options")"
  if ! jq -e '.["persist-credentials"] == false' <<< "$options" >/dev/null; then
    event exposed "$(jq -r '.path // "."' <<< "$options")" 'persisted checkout credential'
  fi
  if [[ $kind != build || $depth == 0 || $scope == envoy_image_*/image* || $scope == merge_window_docker* ]]; then
    checkout_history "$history" "$target" "$origin" "$revision"
  fi
  if [[ $kind != build && $depth == 1 ]]; then printf '%s\n' "$revision" > "$target/.git/shallow"; fi
  printf '%s' "$revision" > "$target/.fixture-revision"
  jq -cn --arg rev "$revision" --arg directory "$target" '{revision:$rev,directory:$directory}'
}

world_state() (
  cd -- "$1"
  shopt -s globstar nullglob
  local path value
  local -a files=()
  for path in origin.git/refs/**/* releases/*; do
    [[ -f $path ]] || continue
    IFS= read -r -d '' value < "$path" || :
    files+=("$path" "$value")
  done
  jq -cn --args '$ARGS.positional as $files |
    [range(0; $files|length; 2) as $i | {key:$files[$i],value:$files[$i+1]}] | from_entries' -- "${files[@]}"
)

registry_fingerprint() (
  cd -- "$1/releases"
  shopt -s globstar nullglob
  local path sum
  local -a files=()
  for path in .stock-worker/**/*; do
    if [[ -f $path ]]; then files+=("$path"); fi
  done
  sum=$(sha256sum -z -- "${files[@]}" < /dev/null | sha256sum)
  printf '%s\n' "${sum%% *}"
)

cache_state() {
  local world=$1 text=$2 families=$3 state registry
  state=$(world_state "$world")
  registry=$(registry_fingerprint "$world")
  jq -c --arg text "$text" --arg registry "$registry" --argjson families "$families" '
    ($families | map(select(. as $prefix | $text | contains($prefix)))) as $prefixes |
    {registry:$registry, refs:with_entries(select(.key == "origin.git/refs/heads/main" or
      (.key | split("/")[-1] as $leaf | any($prefixes[]; . as $prefix | $leaf | startswith($prefix)))))}' <<< "$state"
}

body() {
  jq -er --arg id "$2" '.[] | select((.id // .name)==$id) | .run' "$1"
}

read_outputs() {
  jq -Rn '[inputs | capture("^(?<key>[^=]+)=(?<value>.*)$")] | from_entries' < "$1"
}

step_outputs() {
  if [[ $1 == daemon_api && $2 == 0 ]]; then
    jq -Rsec 'capture("\\Alabels<<EOF\n(?<labels>[^\u0000]+)\nEOF\n\\z")' "$3"
  else
    read_outputs "$3"
  fi
}

manual_archives() (
  local scratch=$1 steps=$2 inputs=$3 release=$4 recipes=$5 destination=$6
  local clock attempt reported_attempt name producer path receipt id size digest job ids selected names entry run artifact_head
  local -a files
  local -a uploads=(
    'envoy_image_test / Listener test image (amd64)|envoy-image-oci-amd64'
    'envoy_image_test / Listener test image (arm64)|envoy-image-oci-arm64'
    'merge window docker (amd64)|merge-window-image-oci-amd64'
    'merge window docker (arm64)|merge-window-image-oci-arm64'
  )
  if [[ $IMAGES == loadtest ]]; then uploads=(); fi
  if [[ $IMAGES == all ]]; then
    uploads+=('worker_image_test|worker-oci' 'nats_hub_build|nats-hub-oci'
      'intake receiver docker (amd64)|intake-receiver-image-oci-amd64'
      'intake receiver docker (arm64)|intake-receiver-image-oci-arm64')
  fi
  if [[ $(jq -er '.postgres' <<< "$recipes") == true ]]; then
    uploads+=('postgres_fixture_test|postgres-fixture-oci')
  fi
  if [[ $(jq -er '.loadtest' <<< "$recipes") == true ]]; then
    uploads+=('Loadtest image (amd64)|loadtest-oci-amd64' 'Loadtest image (arm64)|loadtest-oci-arm64')
  fi
  mkdir -- "$scratch" "$scratch/bin"
  ln -s -- "$scripts/release-stock-fixture.sh" "$scratch/bin/gh"
  clock=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  [[ $BUILD_ATTEMPT == 1 || $BUILD_ATTEMPT == 2 ]]
  : > "$scratch/jobs-1.rows"
  : > "$scratch/jobs-2.rows"
  jq -cn --argjson run "$BUILD_RUN" --argjson attempt "$BUILD_ATTEMPT" --arg sha "$BUILD_SHA" \
    --arg repository "$GITHUB_REPOSITORY" --arg title "$BUILD_TITLE" '
      {id:$run,run_attempt:$attempt,head_sha:$sha,head_branch:"main",head_repository:{full_name:$repository},
       display_title:$title,path:".github/workflows/release.yaml",event:"workflow_dispatch",status:"completed",conclusion:"success"}
    ' > "$scratch/run.json"
  job=10
  for entry in "${uploads[@]}"; do
    IFS='|' read -r producer name <<< "$entry"
    attempt=$BUILD_ATTEMPT
    if [[ $name == nats-hub-oci ]]; then attempt=1; fi
    if [[ ${FIXTURE_ARCHIVE_FAULT:-} == mixed && $name == envoy-image-oci-arm64 ]]; then attempt=1; fi
    if [[ ${FIXTURE_ARCHIVE_FAULT:-} == unprefixed ]]; then producer=${producer#envoy_image_test / }; fi
    reported_attempt=$attempt
    if [[ ${FIXTURE_ARCHIVE_FAULT:-} == attempt && $name == worker-oci ]]; then reported_attempt=1; fi
    if [[ ${FIXTURE_ARCHIVE_FAULT:-} == dispatch && $name == envoy-image-oci-arm64 ]]; then reported_attempt=1; fi
    files=("$inputs/$name/"*.tar)
    if [[ ${#files[@]} != 1 || ! -f ${files[0]} || -L ${files[0]} ]]; then
      local expected_file=${files[0]}
      if [[ $name == postgres-fixture-oci ]]; then expected_file="$inputs/$name/postgres-fixture.oci.tar"; fi
      printf 'Missing or ambiguous archive for %s (%s).\n' "$name" "$expected_file" >&2
      return 1
    fi
    path=${files[0]}
    receipt=$(record_manual_upload "$scratch/catalog" "$BUILD_RUN" "$attempt" \
      "$(jq -cn --arg name "$name" '{name:$name}')" "$path")
    id=$(jq -er '.outputs["artifact-id"]' <<< "$receipt")
    size=$(wc -c < "$path")
    digest=$(sha256sum < "$path")
    jq -cn --arg name "$producer" --argjson job "$job" --argjson run "$BUILD_RUN" --arg sha "$BUILD_SHA" \
      --argjson attempt "$reported_attempt" \
      '{id:$job,name:$name,run_id:$run,run_attempt:$attempt,head_sha:$sha,status:"completed",conclusion:"success"}' \
      >> "$scratch/jobs-$attempt.rows"
    run=$BUILD_RUN
    if [[ ${FIXTURE_ARCHIVE_FAULT:-} == run && $name == worker-oci ]]; then run=$((BUILD_RUN + 1)); fi
    artifact_head=$BUILD_SHA
    if [[ ${FIXTURE_ARCHIVE_FAULT:-} == head && $name == worker-oci ]]; then artifact_head=$release; fi
    jq -cn --arg name "$name" --argjson id "$id" --argjson size "$size" --argjson run "$run" \
      --arg sha "$artifact_head" --arg digest "sha256:${digest%% *}" '
      {id:$id,name:$name,size_in_bytes:$size,digest:$digest,expired:false,
       workflow_run:{id:$run,head_sha:$sha,head_branch:"main"}}
      ' > "$scratch/artifact-$id.json"
    if [[ ${FIXTURE_ARCHIVE_FAULT:-} == id && $name == worker-oci ]]; then id=$((id + 1)); fi
    printf '%s Artifact %s has been successfully uploaded! Final size is %s bytes. Artifact ID is %s\n' \
      "$clock" "$name" "$size" "$id" > "$scratch/job-$job.log"
    ((job+=1))
  done
  for ((attempt=1; attempt<=BUILD_ATTEMPT; attempt++)); do
    jq -s '[{total_count:length,jobs:.}]' "$scratch/jobs-$attempt.rows" > "$scratch/jobs-$attempt.json"
  done
  export STOCK_RECEIPTS="$scratch" STOCK_ARCHIVE_TRANSPORT=true GITHUB_OUTPUT="$scratch/received"
  export POSTGRES_REQUIRED LOADTEST_REQUIRED
  POSTGRES_REQUIRED=$(jq -er '.postgres' <<< "$recipes")
  LOADTEST_REQUIRED=$(jq -er '.loadtest' <<< "$recipes")
  PATH="$scratch/bin:$PATH" bash -eo pipefail -c "$(body "$steps" archives)"
  ids=$(read_outputs "$GITHUB_OUTPUT" | jq -er '.ids')
  names=$(printf '%s\n' "${uploads[@]#*|}" | jq -Rsc 'split("\n")[:-1] | sort')
  selected=$(select_uploads "$scratch/catalog" \
    "$(jq -cn --arg id "$ids" --arg run "$BUILD_RUN" '{"artifact-ids":$id,"run-id":$run}')" "${uploads[@]#*|}")
  jq -e --argjson names "$names" 'sort == $names' <<< "$selected" >/dev/null
  download_manual_uploads "$scratch/catalog" "$ids" "$destination" false
)

manual_download_contract() {
  jq -e '
    [.[] | select(.uses? | strings | startswith("actions/download-artifact@")) | .with] as $downloads |
    ($downloads | length) == 2 and
    all($downloads[]; .["run-id"] == "${{ github.event.workflow_run.id }}" and
      .["digest-mismatch"] == "error" and ((has("name") or has("pattern")) | not)) and
    $downloads[0]["artifact-ids"] == "${{ steps.archives.outputs.ids }}" and
    $downloads[0].path == "${{ runner.temp }}/oci" and
    $downloads[1]["artifact-ids"] == "${{ steps.dist.outputs.ids }}" and
    $downloads[1].path == "${{ runner.temp }}/oci/dist-pair" and
    $downloads[1]["merge-multiple"] == true and $downloads[1]["skip-decompress"] == true
  ' "$1" >/dev/null
}

manual_steps() {
  local workflows=$1 output=$2
  yq -e -o=json 'explode(.) | .jobs.publish_test_images.steps' "$workflows/release-envoy-listener.yaml" > "$output"
  manual_download_contract "$output"
}

manual_delivery_fault() {
  local destination=$1 dist_file="$1/dist-pair/legion-dist-$BUILD_RUN-$BUILD_ATTEMPT.tar"
  case ${FIXTURE_DELIVERY_FAULT:-} in
    '') ;;
    missing-dist) rm -- "$dist_file" ;;
    missing-postgres) rm -- "$destination/postgres-fixture-oci/postgres-fixture.oci.tar" ;;
    surplus-dist) printf 'surplus\n' > "$destination/dist-pair/unselected.tar" ;;
    surplus-unselected)
      mkdir -- "$destination/dist-pair" "$destination/postgres-fixture-oci"
      printf 'unselected\n' > "$dist_file"
      printf 'unselected\n' > "$destination/postgres-fixture-oci/postgres-fixture.oci.tar" ;;
    *) return 2 ;;
  esac
}

manual_inputs() (
  local uploads=$1 workflows=$2 inputs=$3 requested=$RELEASE_SHA destination=${4:-}
  local scratch steps=${5:-} source recipes dist release archive inventory origin clock
  [[ ${BUILD_SHA:-} =~ ^[0-9a-f]{40}$ && $BUILD_SHA != "$requested" ]]
  scratch=$(mktemp -d "$RUNNER_TEMP/manual-receipts.XXXXXXXX")
  destination=${destination:-$scratch/downloaded}
  mkdir -- "$destination"
  if [[ -z $steps ]]; then
    steps=$scratch/steps.json
    manual_steps "$workflows" "$steps"
  fi
  export GITHUB_OUTPUT="$scratch/source" GITHUB_STEP_SUMMARY="$scratch/summary"
  export BUILD_BRANCH=main BUILD_TITLE="Test images v2 · $requested"
  if [[ ${FIXTURE_IMAGES:-all} == dispatch ]]; then BUILD_TITLE="Dispatch images v2 · $requested"; fi
  if [[ ${FIXTURE_IMAGES:-all} == loadtest ]]; then BUILD_TITLE="Loadtest images v2 · $requested"; fi
  bash -eo pipefail -c "$(body "$steps" source)"
  source=$(read_outputs "$GITHUB_OUTPUT")
  release=$(jq -er '.commit' <<< "$source")
  export IMAGES
  IMAGES=$(jq -er '.images // "all"' <<< "$source")
  [[ $IMAGES == "${FIXTURE_IMAGES:-all}" ]]
  [[ $release == "$requested" ]]
  export RELEASE_SHA="$release" GITHUB_OUTPUT="$scratch/recipes"
  bash -eo pipefail -c "$(body "$steps" recipes)"
  recipes=$(read_outputs "$GITHUB_OUTPUT")
  manual_archives "$scratch/oci-receipts" "$steps" "$inputs" "$release" "$recipes" "$destination"
  dist='{"origin":""}'
  if [[ $(jq -er '.dist' <<< "$recipes") == true ]]; then
    export GITHUB_RUN_ID="$BUILD_RUN" GITHUB_RUN_ATTEMPT="$BUILD_ATTEMPT"
    export RUNNER_TEMP="$scratch/producer" GITHUB_WORKSPACE="$root" GITHUB_SHA="$BUILD_SHA"
    mkdir -- "$RUNNER_TEMP"
    archive=legion-dist-$BUILD_RUN-$BUILD_ATTEMPT.tar
    inventory=legion-dist-$BUILD_RUN-$BUILD_ATTEMPT.txt
    cp -- "$inputs/dist-pair/$archive" "$inputs/dist-pair/$inventory" "$RUNNER_TEMP/"
    local a i
    a=$(record_manual_upload "$scratch/catalog" "$BUILD_RUN" "$BUILD_ATTEMPT" '{"archive":false}' "$RUNNER_TEMP/$archive")
    i=$(record_manual_upload "$scratch/catalog" "$BUILD_RUN" "$BUILD_ATTEMPT" '{"archive":false}' "$RUNNER_TEMP/$inventory")
    export ARCHIVE_ID ARCHIVE_DIGEST INVENTORY_ID INVENTORY_DIGEST
    ARCHIVE_ID=$(jq -er '.outputs["artifact-id"]' <<< "$a")
    ARCHIVE_DIGEST=$(jq -er '.outputs["artifact-digest"]' <<< "$a")
    INVENTORY_ID=$(jq -er '.outputs["artifact-id"]' <<< "$i")
    INVENTORY_DIGEST=$(jq -er '.outputs["artifact-digest"]' <<< "$i")
    export GITHUB_OUTPUT="$scratch/produced"
    local producer
    producer=$(JOB=dist_build yq -e -o=json 'explode(.) | .jobs[strenv(JOB)].steps' "$workflows/release.yaml" | jq -er '.[]|select(.id=="origin").run')
    bash -eo pipefail -c "$producer" > "$scratch/producer.log"
    origin=$(read_outputs "$GITHUB_OUTPUT" | jq -er '.origin')
    clock=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    printf '%s distribution-origin=%s\n' "$clock" "$origin" > "$scratch/job.log"
    jq -cn --argjson run "$BUILD_RUN" --argjson attempt "$BUILD_ATTEMPT" --arg source "$BUILD_SHA" '
      {id:$run,run_attempt:$attempt,head_sha:$source,head_branch:"main",path:".github/workflows/release.yaml",
       event:"workflow_dispatch",status:"completed",conclusion:"success"}' > "$scratch/run.json"
    jq -cn --argjson run "$BUILD_RUN" --argjson attempt "$BUILD_ATTEMPT" --arg source "$BUILD_SHA" --arg clock "$clock" '
      [{total_count:1,jobs:[{id:1,name:"dist_build / dist_build",run_id:$run,run_attempt:$attempt,head_sha:$source,
         status:"completed",conclusion:"success",steps:[{name:"Verify both distribution uploads",status:"completed",
         conclusion:"success",started_at:$clock,completed_at:$clock}]}]}]' > "$scratch/jobs.json"
    local artifact_head=$BUILD_SHA
    if [[ ${FIXTURE_DIST_FAULT:-} == head ]]; then artifact_head=$release; fi
    jq -cn --argjson origin "$origin" --argjson run "$BUILD_RUN" --arg source "$artifact_head" '
      [{total_count:2,artifacts:([$origin.archive,$origin.inventory]|map(.id|=tonumber | .digest|=("sha256:"+.) |
        .expired=false | .workflow_run={id:$run,head_sha:$source,head_branch:"main"}))}]' > "$scratch/artifacts.json"
    mkdir -- "$scratch/bin" "$scratch/receiver" "$scratch/receiver/oci"
    ln -s -- "$scripts/release-stock-fixture.sh" "$scratch/bin/gh"
    export STOCK_RECEIPTS="$scratch" RUNNER_TEMP="$scratch/receiver" GITHUB_OUTPUT="$scratch/received"
    PATH="$scratch/bin:$PATH" bash -eo pipefail -c "$(body "$steps" dist)"
    local received ids selected
    received=$(read_outputs "$GITHUB_OUTPUT")
    ids=$(jq -er '.ids' <<< "$received")
    selected=$(select_uploads "$scratch/catalog" \
      "$(jq -cn --arg id "$ids" --arg run "$BUILD_RUN" '{"artifact-ids":$id,"run-id":$run}')" "$archive" "$inventory")
    jq -e --arg archive "$archive" --arg inventory "$inventory" '.==[$archive,$inventory]' <<< "$selected" >/dev/null
    jq -e --argjson produced "$origin" '(.origin|fromjson)==$produced' <<< "$received" >/dev/null
    jq -e --arg release "$release" --arg head "$BUILD_SHA" --slurpfile run "$scratch/run.json" \
      '.source == $release and .source != $head and $run[0].head_sha == $head' <<< "$origin" >/dev/null
    download_manual_uploads "$scratch/catalog" "$ids" "$destination/dist-pair" true
    dist=$received
  fi
  manual_delivery_fault "$destination"
  jq -er --argjson outputs "$(jq -cn --argjson source "$source" --argjson recipes "$recipes" --argjson dist "$dist" \
      '{source:$source,recipes:$recipes,dist:$dist}')" '
    .[] | select(.name=="Publish only commit-tagged test images").env | to_entries[] |
    (.value|capture("^\\$\\{\\{ steps\\.(?<step>\\w+)\\.outputs\\.(?<key>\\w+) \\}\\}$")) as $binding |
    "\(.key)=\($outputs[$binding.step][$binding.key] | strings)"' "$steps" > "$uploads"
)

manual_publish() (
  local uploads=$1 workflows=$2 inputs=$3 destination=$4 steps
  steps=$(mktemp "$RUNNER_TEMP/manual-steps.XXXXXXXX")
  manual_steps "$workflows" "$steps"
  manual_inputs "$uploads" "$workflows" "$inputs" "$destination" "$steps"
  manual_publish_staged "$uploads" "$steps"
)

manual_publish_staged() (
  local uploads=$1 steps=$2 values key value body
  values=$(read_outputs "$uploads")
  TEST_TAG=$(jq -er '.TEST_TAG | strings | select(length > 0)' <<< "$values")
  export TEST_TAG
  for key in IMAGES RELEASE_SHA POSTGRES_REQUIRED LOADTEST_REQUIRED DIST_REQUIRED DIST_ORIGIN; do
    if [[ -v $key ]]; then continue; fi
    value=$(jq -er --arg k "$key" '.[$k] | strings' <<< "$values")
    printf -v "$key" '%s' "$value"
    export "$key"
  done
  body=$(jq -er '.[] | select(.name == "Publish only commit-tagged test images") | .run' "$steps")
  GITHUB_OUTPUT="${GITHUB_OUTPUT:-$RUNNER_TEMP/manual-digests}" bash -eo pipefail -c "$body"
)

manual_checks() (
  local workflows=$1 inputs=$2 selected=$3 old=$4 current=$5 steps=$6 prepared=$7
  local base payload case_id rc expected previous both recorded value older_template
  base=$(mktemp -d "$RUNNER_TEMP/manual-contract.XXXXXXXX")
  local fixture="$scripts/release-stock-fixture.sh"
  unset TEST_TAG DIST_ORIGIN POSTGRES_REQUIRED LOADTEST_REQUIRED DIST_REQUIRED
  for case_id in intact attempt run id head missing bytes surplus dist-head; do
    payload="$base/selection-$case_id"
    mkdir -- "$payload"
    export RUNNER_TEMP="$payload" RELEASE_SHA="$current" BUILD_ATTEMPT=2
    local FIXTURE_ARCHIVE_FAULT= FIXTURE_DOWNLOAD_FAULT= FIXTURE_DIST_FAULT=
    case $case_id in
      intact) ;;
      attempt|run|id|head) FIXTURE_ARCHIVE_FAULT=$case_id ;;
      missing|bytes|surplus) FIXTURE_DOWNLOAD_FAULT=$case_id ;;
      dist-head) FIXTURE_DIST_FAULT=head; RELEASE_SHA=$selected ;;
    esac
    export FIXTURE_ARCHIVE_FAULT FIXTURE_DOWNLOAD_FAULT FIXTURE_DIST_FAULT
    if [[ $case_id == intact ]]; then
      bash "$fixture" manual "$payload/selection" "$workflows" "$inputs" "$payload/oci" "$steps"
      grep -Fxq 'DIST_REQUIRED=false' "$payload/selection"
      continue
    fi
    if bash "$fixture" manual "$payload/selection" "$workflows" "$inputs" "$payload/oci" "$steps"; then
      printf 'Bad manual selection was accepted: %s.\n' "$case_id" >&2
      return 1
    fi
    [[ ! -e $payload/selection ]]
  done
  unset FIXTURE_ARCHIVE_FAULT FIXTURE_DOWNLOAD_FAULT FIXTURE_DIST_FAULT
  older_template="$base/old-attempt-two"
  mkdir -- "$older_template"
  RUNNER_TEMP="$older_template" RELEASE_SHA="$old" BUILD_ATTEMPT=2 \
    manual_inputs "$older_template/selection" "$workflows" "$inputs" "$older_template/oci" "$steps"
  for case_id in missing-dist missing-postgres surplus-dist surplus-unselected wrong-arch; do
    payload="$base/$case_id"
    mkdir -- "$payload"
    export RUNNER_TEMP="$payload" RELEASE_SHA="$selected" BUILD_ATTEMPT=2
    export CALLS="$payload/calls" LAYOUTS="$payload/layouts" GITHUB_STEP_SUMMARY="$payload/summary"
    if [[ $case_id == surplus-unselected ]]; then
      RELEASE_SHA=$old
      cp -- "$older_template/selection" "$payload/selection"
      cp -a -- "$older_template/oci" "$payload/oci"
      FIXTURE_DELIVERY_FAULT=$case_id manual_delivery_fault "$payload/oci"
      bash "$fixture" manual-staged "$payload/selection" "$steps"
      [[ $(<"$payload/oci/dist-pair/legion-dist-$BUILD_RUN-2.tar") == unselected &&
        $(<"$payload/oci/postgres-fixture-oci/postgres-fixture.oci.tar") == unselected ]]
      if grep -Eq 'project-dist|/postgres-fixture' "$GITHUB_STEP_SUMMARY"; then return 1; fi
    else
      cp -- "$prepared/output" "$payload/selection"
      cp -a -- "$prepared/oci" "$payload/oci"
      rc=0
      if [[ $case_id == wrong-arch ]]; then
        WRONG_CONFIG_FOR=arm64 WRONG_CONFIG_ARCH=amd64 \
          bash "$fixture" manual-staged "$payload/selection" "$steps" || rc=$?
      else
        FIXTURE_DELIVERY_FAULT=$case_id manual_delivery_fault "$payload/oci"
        bash "$fixture" manual-staged "$payload/selection" "$steps" || rc=$?
      fi
      [[ $rc == 1 && -s $payload/selection && -s $LAYOUTS && ! -e $CALLS ]]
    fi
  done

  payload="$base/persistent"
  mkdir -- "$payload"
  export STOCK_PERSIST_REGISTRY=true RUNNER_TEMP="$payload" RELEASE_SHA="$old"
  for case_id in newer older repeat; do
    export BUILD_ATTEMPT=2
    if [[ $case_id == older ]]; then BUILD_ATTEMPT=1; fi
    export CALLS="$payload/calls-$case_id" LAYOUTS="$payload/layouts-$case_id" GITHUB_STEP_SUMMARY="$payload/summary-$case_id"
    if [[ $case_id == older ]]; then
      manual_inputs "$payload/selection-$case_id" "$workflows" "$inputs" "$payload/oci" "$steps"
    else
      cp -- "$older_template/selection" "$payload/selection-$case_id"
      cp -a -- "$older_template/oci" "$payload/oci"
    fi
    manual_publish_staged "$payload/selection-$case_id" "$steps"
    expected=$(read_outputs "$payload/selection-$case_id" | jq -er '.TEST_TAG')
    [[ $expected == "test-v2-$old-$BUILD_RUN-$BUILD_ATTEMPT" ]]
    grep -Fq ":$expected\`" "$GITHUB_STEP_SUMMARY"
    recorded=$(bash "$scripts/release-stock-registry.sh" snapshot)
    case $case_id in
      newer) [[ -n $recorded && -s $CALLS ]]; previous=$recorded ;;
      older)
        [[ $recorded != "$previous" && -s $CALLS ]]
        while IFS= read -r value; do grep -Fxq -- "$value" <<< "$recorded"; done <<< "$previous"
        both=$recorded ;;
      repeat) [[ ! -e $CALLS && $recorded == "$both" ]] ;;
    esac
    mv -- "$payload/oci" "$payload/staged-$case_id"
  done
)

manual_fixture_inputs() (
  if (( $# == 4 || $# == 5 )); then manual_inputs "$@"; return; fi
  [[ $# == 3 ]]
  local output=$1 workflows=$2 inputs=$3 stage
  local selected=${FIXTURE_SELECTED:?selected fixture revision}
  local old=${FIXTURE_OLD:?older fixture revision} current=${FIXTURE_CURRENT:?current fixture revision}
  [[ $selected =~ ^[0-9a-f]{40}$ && $old =~ ^[0-9a-f]{40}$ && $current =~ ^[0-9a-f]{40}$ &&
    $selected != "$old" && $selected != "$current" && $old != "$current" ]]
  if [[ $RELEASE_SHA != "$selected" || -v TRUNCATED_TREE || -v UNAVAILABLE_TREE || -v OVERRIDE_TREE ]]; then
    manual_inputs "$@"
    return
  fi
  stage=$(mktemp -d "$RUNNER_TEMP/manual-fixture.XXXXXXXX")
  manual_steps "$workflows" "$stage/steps.json"
  manual_inputs "$stage/output" "$workflows" "$inputs" "$stage/oci" "$stage/steps.json"
  manual_checks "$workflows" "$inputs" "$selected" "$old" "$current" "$stage/steps.json" "$stage"
  mv -- "$stage/output" "$output"
)

event() { printf '%s' "$1" >> "$EVENTS"; shift; printf '\t%s' "$@" >> "$EVENTS"; printf '\n' >> "$EVENTS"; }

workflow_shim() (
program=${0##*/}
if [ -n "${DEPLOY_KEY+x}" ] && [ "$program ${1:-}" != 'release-push.sh push-pin' ]; then event exposed "$program"; exit 1; fi
case $program in
  release-plan.sh)
    if [[ $1 == legion-v && " $* " == *' --notice-baseline '* ]]; then
      exec "$REAL_SCRIPTS/release-plan.sh" "$@"
    fi
    printf '%q ' "$@" >> "$EVENTS.plans"; printf '\n' >> "$EVENTS.plans"
    if [ "${REAL_PLAN:-false}" = true ] && [ "$1" = pi-envoy-v ]; then
      exec "$REAL_SCRIPTS/release-plan.sh" "$@"
    fi
    while IFS='|' read -r prefix version previous skip superseded resolved unnoted; do
      [ "$prefix" = "$1" ] || continue
      notes=false
      if [ "$skip$unnoted" = falsefalse ]; then notes=true; printf 'Frozen %s notes: %s\n' "$prefix" "$version" > "$3"; fi
      printf 'skip=%s\nsuperseded=%s\nversion=%s\nprevious=%s\nnotes=%s\n' "$skip" "$superseded" "$version" "$previous" "$notes"
      [ -z "$version" ] || printf 'tag=%s%s\n' "$prefix" "$version"
      case " $* " in *' --npm '*) printf 'resolved_version=%s\n' "$resolved" ;; esac
      if [[ $prefix == legion-v ]]; then bash "$REAL_SCRIPTS/release-stock-fixture.sh" notice-plan "${@:4}"; fi
      exit 0
    done <<< "$FIXTURE_PLANS"
    exit 1 ;;
  release-rollback-target.sh)
    event rollback-target "$1" "$(<.fixture-revision)" "$(<"$2/.fixture-revision")" "${3:-}"
    while IFS='|' read -r prefix version previous rest; do
      [ "$prefix" = "$1" ] || continue
      target=${3#"$1"}
      printf 'version=%s\n' "${target:-$previous}" >> "$GITHUB_OUTPUT"
      exit 0
    done <<< "$FIXTURE_PLANS"
    exit 1 ;;
  release-check-daemon-rollback.sh)
    [ "$(<.fixture-revision)" = "$2" ]
    event daemon-rollback "$1" "$2" "$3"
    [ "$FIXTURE_ROLLBACK_REFUSED" = false ] ;;
  release-create.sh)
    if [ "$1" = --reserve ]; then
      event reserve "$2"
      while IFS='|' read -r tag status answer; do
        [ "$tag" = "$2" ] || continue
        printf '%b' "$answer"; exit "$status"
      done <<< "$FIXTURE_ANSWERS"
      exec "$REAL_SCRIPTS/release-create.sh" "$@"
    fi
    if [[ $1 == --worker-draft ]]; then
      exec "$REAL_SCRIPTS/release-create.sh" "$@"
    fi
    [[ $1 != -* && $# -gt 2 ]]
    [ "$(<"$ORIGIN_GIT/refs/tags/$1")" = "$GITHUB_SHA" ]
    for asset in "${@:3}"; do [ -f "$asset" ]; done
    printf '%s\n' "$(<"$2")" > "$EVENTS.$1.md"
    : > "$RELEASES/$1"
    event assets "$1" "${@:3}"
    event release "$1" ;;
  release-publish-npm.sh) event npm "$1" "$2" "$(tar -xOf "$3" package/package.json)" ;;
    release-npm-package-exists.sh)
      [ "$1" = @sjawhar/pi-dispatch ]
      event dispatch-exists "${FIXTURE_DISPATCH_EXISTS:-true}"
      echo "${FIXTURE_DISPATCH_EXISTS:-true}" ;;
  release-push.sh)
    case $1 in
      push-pin) [ -n "$DEPLOY_KEY" ]; event pin "$2" ;;
      aws-provider-decision) printf 'action=%s\n' "$FIXTURE_ACTION" ;;
      legion-targets) jq -er '.legion[]' "$(dirname "$0")/../go-release-targets.json" ;;
      infra-targets) jq -er '.["envoy-infra"][]' "$(dirname "$0")/../envoy-infra-targets.json" ;;
      gather-assets) exec "$REAL_SCRIPTS/release-push.sh" "$@" ;;
      no-credential) ;;
      *) exit 2 ;;
    esac ;;
  release-build-legion.sh)
    [ "$1" = build ]
    event consume legion "$2" "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION"
    event stamp legion "$2" "${LEGION_CONTRACT_ORDER:-}"
    mkdir -p assets out; echo "$2" > out/target; echo "legion $2" > "assets/legion-${2/\//-}.tar.gz" ;;
  release-smoke-legion.sh)
    event consume legion-smoke "$(<out/target)" "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION"
    event stamp legion-smoke "$(<out/target)" "${LEGION_CONTRACT_ORDER:-}" ;;
  release-pi-envoy-version.sh | release-pi-legion-version.sh | release-claude-envoy-version.sh | release-claude-envoy-check-packed.sh | release-codex-envoy-check-packed.sh | release-pi-dispatch-manifest.sh | release-cipher-manifest.sh | release-dispatch-host-manifest.sh)
    event consume "$program" "$VERSION" ;;
  release-pack-decision.sh)
    echo "${FIXTURE_PACK_DECISION:-changed}" ;;
  worker-image-check.sh)
    test -f packages/daemon/docker/tool-namespace-check.py
    test "$(<.fixture-revision)" = "$GITHUB_SHA"
    [[ $# == 1 && $1 == "$RUNNER_TEMP/worker.oci.tar" && -s $1 ]]
    event worker-probe "$1" ;;
  release-build-agent-secrets.sh)
    event consume agent-secrets "$TAG"
    mkdir -p agent-secrets-assets; echo agent-secrets > agent-secrets-assets/agent-secrets-amd64.tar.gz ;;
  release-build-envoy-infra.sh)
    event consume envoy-infra "$VERSION" "$1"
    mkdir -p assets out; echo "$1" > out/target; echo "plugin $1" > "assets/pulumi-resource-envoy-infra-v$VERSION-${1/\//-}.tar.gz"
    echo "cli $1" > "assets/envoy-infra-${1/\//-}.tar.gz" ;;
  release-smoke-envoy-infra.sh) event consume envoy-infra-smoke "$(<out/target)" "$VERSION" ;;
  check-loadtest-image.sh)
    grep -Fxq -- "$1" "$RUNNER_TEMP/loaded-images"
    root=$(cd "$(dirname "$0")/../.." && pwd)
    event judge loadtest "$(<"$root/.fixture-revision")" "$1"
    [ "${FIXTURE_JUDGE_FAILURE:-}" != loadtest ] ;;
  archive.sh)
    [ -d "$1" ]
    event dist-archive "$(git rev-parse HEAD)" "$GITHUB_SHA" "$3"
    fixture=$(mktemp -d "$2/dist-layout.XXXXXXXX")
    printf '{"manifests":[{"digest":"%s"}]}\n' "$FIXTURE_DIGEST" > "$fixture/index.json"
    tar -C "$fixture" -cf "$2/dist.oci.tar" ./index.json
    printf '/opt/legion/bin/legion\n' > "$2/dist-files.txt" ;;
  repo-paths.sh)
    case $1 in
      worker_image|dist_image) exec "$REAL_SCRIPTS/repo-paths.sh" "$@" ;;
      envoy_image) echo example.invalid/listener ;;
      *) exit 2 ;;
    esac ;;
  release-registry-image.sh)
    if [[ $1 == --worker-reservation || $1 == --worker-installed-bundles || $1 == --worker-notes ||
      $1 == --worker-release-binding || $1 == --worker-cache || $1 == --worker-missing ||
      $1 == --complete-worker || $1 == ghcr.io/example/project-worker:* ]]; then
      exec "$REAL_SCRIPTS/release-registry-image.sh" "$@"
    elif [[ $1 == ghcr.io/example/project-dist:* ]]; then
      [[ -n $2 && $3 == "$FIXTURE_DIGEST" && $# -eq 3 ]]
      event dist-check "$1" "$2" "$GITHUB_SHA"
      if grep -Fxq "$(printf 'image\t%s' "$1")" "$EVENTS"; then
        printf 'digest=%s\nsigned=true\n' "$3"
      fi
    elif [[ $# == 3 && $1 =~ ^example\.invalid/listener:[0-9]+\.[0-9]+\.[0-9]+$ &&
      $2 == release-envoy-listener.yaml && $3 == "$FIXTURE_DIGEST" ]]; then
      exec bash "$REAL_SCRIPTS/release-registry-image.sh" "$@"
    elif [[ $1 == "ghcr.io/cybermonklabs/legion/ci:nats-hub-sha-$GITHUB_SHA" ]]; then
      [ "$2 $3 $4" = "release-envoy-infra.yaml $FIXTURE_DIGEST --allow-unsigned" ]
      if [[ ${FIXTURE_NATS_ATTESTED:-} == true ]]; then
        event nats-check "$1"
        if grep -Fxq "$(printf 'image\t%s' "$1")" "$EVENTS"; then
          printf 'digest=%s\nsigned=false\n' "$3"
        fi
      fi
    else
      printf 'Unexpected fixture registry operation: %s\n' "$1" >&2
      exit 2
    fi ;;
  release-publish-index.sh)
    image=$1; shift
    archives=()
    for archive in "$@"; do archives+=("${archive##*/}"); done
    event index-archives "$image" "${archives[@]}"
    event index "$image"
    printf 'digest=%s\nsigned=false\n' "$FIXTURE_DIGEST" ;;
  skopeo)
    case "$*" in
      *" oci:$RUNNER_TEMP/worker-oci"*|"inspect --raw oci:$RUNNER_TEMP/worker-oci"|\
      *"docker://ghcr.io/$GITHUB_REPOSITORY-worker"*|*" docker-daemon:worker-inspection:"*)
        exec bash "$REAL_SCRIPTS/release-stock-worker.sh" skopeo "$@" ;;
    esac
    if [ "$1 $2" = 'inspect --raw' ]; then
      case $3 in
        oci-archive:*) archive=${3#oci-archive:} ;;
        docker://*) archive=$RUNNER_TEMP/postgres-registry.tar; event inspect "$3" ;;
        *) exit 2 ;;
      esac
      digest=$(tar -xOf "$archive" ./index.json | jq -er '.manifests[0].digest')
      tar -xOf "$archive" "./blobs/sha256/${digest#sha256:}"
      exit
    fi
    if [[ $1 == copy && ${*: -1} == docker://*:nats-hub-sha-* ]]; then
      event nats-push-attempt "${*: -1}" "${@: -2:1}"
    fi
    [ "$1 $2 $3" = 'copy --all --preserve-digests' ]
    if [[ $4 == --dest-oci-accept-uncompressed-layers && $5 == --digestfile &&
      ${7:-} == "oci-archive:$RUNNER_TEMP/nats-hub-oci/nats-hub.oci.tar" && ${8:-} == oci:* ]]; then
      layout=${8#oci:}
      mkdir -p "$layout"
      tar -xf "${7#oci-archive:}" -C "$layout"
      jq -er '.manifests[0].digest' "$layout/index.json" > "$6"
      event nats-stage "$layout" "$(<"$6")"
      exit
    fi
    if [ "$4" = --digestfile ]; then
      tar -xOf "${6#oci-archive:}" --wildcards '*index.json' | jq -er '.manifests[0].digest' > "$5"
    else
      [[ $5 == docker://* ]]
      if [[ $5 == docker://*:postgres-fixture-sha-* ]]; then
        cp "${4#oci-archive:}" "$RUNNER_TEMP/postgres-registry.tar"
      elif [[ $4 == oci:* && $5 == docker://*:nats-hub-sha-* ]]; then
        jq -er '.manifests[0].digest' "${4#oci:}/index.json" > "$EVENTS.pushed"
      elif [[ $4 == oci-archive:* ]]; then
        tar -xOf "${4#oci-archive:}" --wildcards '*index.json' | jq -er '.manifests[0].digest' > "$EVENTS.pushed"
      fi
      event image "${5#docker://}"
    fi ;;
  docker)
    case "$*" in
      'image ls --quiet --filter reference=worker-inspection:'*|\
      'image inspect --format {{.Id}} worker-inspection:'*|'image rm worker-inspection:'*|\
      'create --pull=never --network=none --read-only --entrypoint /bin/false sha256:'*|\
      'container inspect --format {{.Image}} {{len .Mounts}} '*|'cp '*':/opt/legion/'*|'rm -v '*|\
      "buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/$GITHUB_REPOSITORY-worker"*)
        exec bash "$REAL_SCRIPTS/release-stock-worker.sh" docker "$@" ;;
    esac
    case "$1 $2 $3 $4" in
      'buildx imagetools create --tag') event image "$5" ;;
      'buildx imagetools inspect --format')
        if [[ $# == 6 && $5 == '{{.Manifest.Digest}}' &&
          $6 =~ ^example\.invalid/listener:[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
          printf 'ERROR: %s: not found\n' "$6" >&2
          exit 1
        fi
        if [[ ${6:-} == *:nats-hub-sha-* && -n ${FIXTURE_NATS_READBACK_DIGEST:-} ]]; then
          printf '%s\n' "$FIXTURE_NATS_READBACK_DIGEST"
        else
          cat "$EVENTS.pushed"
        fi ;;
      'image save --output '*)
        grep -Fxq -- "$5" "$RUNNER_TEMP/loaded-images"
        printf receiver > "$4" ;;
      'run --rm '*)
        grep -Fxq -- "$3" "$RUNNER_TEMP/loaded-images"
        event judge receiver "$3" ;;
      'buildx imagetools inspect --raw') printf '{"annotations":{"org.opencontainers.image.revision":"%s"}}\n' "$GITHUB_SHA" ;;
      *) exit 2 ;;
    esac ;;
  gh)
    case "$1 $2" in
      "api repos/$GITHUB_REPOSITORY/git/refs")
        ref='' sha=''
        shift 2
        while [ "$#" -gt 0 ]; do
          case $1 in
            --method) [ "$2" = POST ]; shift 2 ;;
            -f)
              case $2 in ref=*) ref=${2#ref=} ;; sha=*) sha=${2#sha=} ;; *) exit 2 ;; esac
              shift 2 ;;
            *) exit 2 ;;
          esac
        done
        [[ $ref == refs/tags/* && $sha =~ ^[0-9a-f]{40}$ ]]
        if [ -e "$ORIGIN_GIT/$ref" ]; then echo 'gh: Reference already exists (HTTP 422)' >&2; exit 1; fi
        printf '%s\n' "$sha" > "$ORIGIN_GIT/$ref"
        printf '{"ref":"%s","object":{"type":"commit","sha":"%s"}}\n' "$ref" "$sha" ;;
      "api repos/$GITHUB_REPOSITORY"|"api repos/$GITHUB_REPOSITORY/releases/"*|'api --method'|'api --paginate')
        exec bash "$REAL_SCRIPTS/release-stock-worker.sh" gh "$@" ;;
      'api graphql')
        query=''
        shift 2
        while [ "$#" -gt 0 ]; do
          [ "$1" = -f ] || exit 2
          case $2 in
            owner=*) [ "${2#owner=}" = "${GITHUB_REPOSITORY%%/*}" ] ;;
            name=*) [ "${2#name=}" = "${GITHUB_REPOSITORY#*/}" ] ;;
            query=*) query=${2#query=} ;;
            *) exit 2 ;;
          esac
          shift 2
        done
        lookup='(r[0-9]+): release\(tagName: "([^"]+)"\) \{ isDraft isPrerelease \}'
        answer=''
        while [[ $query =~ $lookup ]]; do
          tag=${BASH_REMATCH[2]} release=null
          if [ -f "$RELEASES/$tag" ]; then
            draft=false prerelease=false
            [ ! -e "$RELEASES/$tag.draft" ] || draft=true
            [ ! -e "$RELEASES/$tag.prerelease" ] || prerelease=true
            release="{\"isDraft\":$draft,\"isPrerelease\":$prerelease}"
          fi
          answer+="${answer:+,}\"${BASH_REMATCH[1]}\":$release"
          query=${query#*"${BASH_REMATCH[0]}"}
        done
        [ -n "$answer" ] || exit 2
        printf '{"data":{"repository":{%s}}}\n' "$answer" ;;
      'attestation verify')
        if [[ $3 == oci://ghcr.io/cybermonklabs/legion/ci@"$FIXTURE_DIGEST" ]]; then
          [[ ${FIXTURE_NATS_ATTESTED:-} == true ]]
        else
          exec bash "$REAL_SCRIPTS/release-stock-worker.sh" verify "${@:3}"
        fi ;;
      *) event unanswered "${*//$'\n'/ }"; exit 2 ;;
    esac ;;
  curl) exec bash "$REAL_SCRIPTS/release-stock-worker.sh" upload "$@" ;;
  bazel)
    name=${*: -1}
    name=${name#//bazel/images/}
    name=${name%%:*}
    case $1 in
      test | build) ;;
      info) printf '%s/bazel-out\n' "$PWD" ;;
      cquery)
        mkdir -p "bazel-out/$name"
        digest=$FIXTURE_DIGEST
        if [[ $name == postgres ]]; then
          digest=$FIXTURE_POSTGRES_DIGEST
          mkdir -p "bazel-out/$name/blobs/sha256"
          printf '%s' "$FIXTURE_POSTGRES_INDEX" > "bazel-out/$name/blobs/sha256/${digest#sha256:}"
        fi
        printf '{"manifests":[{"digest":"%s"}]}\n' "$digest" > "bazel-out/$name/index.json"
        printf '%s\n' "$name" ;;
      *) exit 2 ;;
    esac ;;
  npm)
    [[ "$*" == 'view --json --prefer-online '* ]]
    echo '"1.0.0"' ;;
  go)
    if [[ $* == *TestIntakeImageInventory* ]]; then
      for path in go.mod go.sum intake_inventory_test.go internal/testimage; do [ -e "$2/$path" ]; done
      [ -s "${*: -1}" ]
      event judge intake "$(<.fixture-revision)"
      [ "${FIXTURE_JUDGE_FAILURE:-}" != intake ]
      exit
    fi
    case " $* " in
      *' -deps '*) printf '%s/fixture-dependency/%s-%s\n' "$PWD" "$GOOS" "$GOARCH" ;;
      *' -m '*) printf '%s/packages/envoy/infra/go.mod\n' "$PWD" ;;
      *' env GOWORK '*) printf '%s/go.work\n' "$PWD" ;;
      *) exit 2 ;;
    esac ;;
  build.sh)
    action=$1 name=pulumi-resource-$FIXTURE_PROVIDER_NAME; shift
    if [ "$action" = identity ]; then printf 'version=%s\nidentity=%s\n' "${FIXTURE_PROVIDER_NAME#aws-v}" "$FIXTURE_IDENTITY"; exit 0; fi
    event provider "$action"
    declare -A option=()
    while [ "$#" -gt 0 ]; do option[$1]=$2; shift 2; done
    [ "$action" = prepare ] || [ -s "${option[--source-archive]}" ]
    [ "$action" = verify ] || mkdir -p "${option[--output-dir]}"
    case $action in
      prepare) echo source > "${option[--output-dir]}/$name-source.tar.gz" ;;
      build)
        target=${option[--target]/\//-}; mkdir -p "${option[--work-dir]}/records"
        echo binary > "${option[--output-dir]}/$name-$target.tar.gz"
        printf '{"target":"%s"}\n' "$target" > "${option[--work-dir]}/records/$target.json" ;;
      verify) [ -s "${option[--archive]}" ]; [ "$FIXTURE_SCHEMA" = same ] ;;
      record)
        [ -s "${option[--records]}/linux-amd64.json" ]
        printf '{"identity":"%s"}\n' "$FIXTURE_RECORDED" > "${option[--output-dir]}/$name-build.json" ;;
      *) exit 2 ;;
    esac ;;
  *) exit 2 ;;
esac
)

case ${0##*/} in
  release-stock-fixture.sh) ;;
  gh)
    if [[ ! -v STOCK_RECEIPTS ]]; then workflow_shim "$@"; exit; fi
    endpoint="repos/$GITHUB_REPOSITORY/actions/runs/$BUILD_RUN"
    if [[ ${STOCK_ARCHIVE_TRANSPORT:-} == true ]]; then
      case "$*" in
      "api $endpoint")
        if [[ ${FIXTURE_ARCHIVE_FAULT:-} == stale ]]; then
          jq '.run_attempt += 1' "$STOCK_RECEIPTS/run.json"
        else
          cat "$STOCK_RECEIPTS/run.json"
        fi ;;
        "api $endpoint/attempts/$BUILD_ATTEMPT") cat "$STOCK_RECEIPTS/run.json" ;;
        "api --paginate --slurp $endpoint/attempts/1/jobs?per_page=100") cat "$STOCK_RECEIPTS/jobs-1.json" ;;
        "api --paginate --slurp $endpoint/attempts/$BUILD_ATTEMPT/jobs?per_page=100") cat "$STOCK_RECEIPTS/jobs-$BUILD_ATTEMPT.json" ;;
        *)
          if [[ $# == 2 && $1 == api && $2 =~ ^repos/$GITHUB_REPOSITORY/actions/jobs/([1-9][0-9]{0,14})/logs$ ]]; then
            cat "$STOCK_RECEIPTS/job-${BASH_REMATCH[1]}.log"
          elif [[ $# == 2 && $1 == api && $2 =~ ^repos/$GITHUB_REPOSITORY/actions/artifacts/([1-9][0-9]{0,14})$ ]]; then
            cat "$STOCK_RECEIPTS/artifact-${BASH_REMATCH[1]}.json"
          else
            printf 'Unexpected fixture archive API request: %s\n' "$*" >&2
            exit 74
          fi ;;
      esac
      exit
    fi
    case "$*" in
      "api $endpoint/attempts/$BUILD_ATTEMPT") cat "$STOCK_RECEIPTS/run.json" ;;
      "api --paginate --slurp $endpoint/attempts/$BUILD_ATTEMPT/jobs?per_page=100") cat "$STOCK_RECEIPTS/jobs.json" ;;
      "api repos/$GITHUB_REPOSITORY/actions/jobs/1/logs") cat "$STOCK_RECEIPTS/job.log" ;;
      "api --paginate --slurp $endpoint/artifacts?per_page=100") cat "$STOCK_RECEIPTS/artifacts.json" ;;
      *) printf 'Unexpected fixture API request: %s\n' "$*" >&2; exit 74 ;;
    esac
    exit ;;
  *) workflow_shim "$@"; exit ;;
esac

checkout_contract() {
  local actual expected
  actual=$(jq -ec 'select(type == "array" and all(.[]; type == "array" and length == 4 and
    .[0] == "checkout-scope" and all(.[]; type == "string"))) | map(.[1:]) | sort' <<< "$1")
  expected=$(jq -Rsc 'split("\n")[:-1] | map(split("|")) | sort' <<'ROWS'
notice_baseline|0|
notice_previous/measure|1|
notice_previous/measure|1|
notice_current/measure|1|
notice_current/measure|1|
plan_and_reserve/plan_releases|1|blob:none
plan_and_reserve/reserve_releases|1|
daemon_rollback|0|blob:none
daemon_rollback|0|blob:none
legion_build|1|
legion_build.1|1|
legion_build.2|1|
legion_build.3|1|
pi_envoy_build|1|
pi_legion_build|1|
pi_dispatch_build|1|
claude_envoy_build|1|
codex_envoy_build|1|
pi_cipher_build|1|
claude_code_cipher_build|1|
codex_cipher_build|1|
claude_code_dispatch_build|1|
codex_dispatch_build|1|
worker_image|1|
worker_image|1|
worker_image|1|
dist_build|1|
dist_build|0|blob:none
envoy_image_build/image|1|
envoy_image_build/image.1|1|
merge_window_docker|1|
merge_window_docker.1|1|
merge_proofs_docker|1|
intake_receiver_docker|1|
intake_receiver_docker|1|
intake_receiver_docker.1|1|
intake_receiver_docker.1|1|
envoy_archive_build|1|
infra_check|1|
infra_build|1|
infra_build.1|1|
infra_build.2|1|
infra_build.3|1|
nats_hub_build|1|
postgres_fixture_build|1|
envoy_publish/publish_indexes|1|blob:none
envoy_publish/freshness/freshness|0|
envoy_publish/publish|1|blob:none
infra_publish/freshness/freshness|0|
infra_publish/publish|1|
infra_publish/publish_postgres|1|
publish/freshness|0|
publish/publish|1|
publish/publish_dispatch|1|
publish/publish_claude|1|
publish/publish_worker|1|
ROWS
  )
  if [[ $actual != "$expected" ]]; then
    jq -cn --argjson actual "$actual" --argjson expected "$expected" '
      ($actual + $expected | unique) |
      map(. as $row | {row:$row, observed:([$actual[]|select(.==$row)]|length),
          expected:([$expected[]|select(.==$row)]|length)} | select(.observed != .expected))' >&2
    return 1
  fi
}

download_faults() {
  local catalog=$1 downloads=$2 name destination
  [[ -d $catalog/faults ]] || return 0
  while IFS=$'\t' read -r name destination; do
    apply_download_fault "$catalog" "$name" "$destination"
  done < <(jq -r '.[] | @tsv' <<< "$downloads")
}

world_start() {
  local origin=$1 releases=$2 base=$3 source=$4 previous=$5
  [[ $base =~ ^[0-9a-f]{40}$ && $source =~ ^[0-9a-f]{40}$ && $previous =~ ^legion-v[0-9]+\.[0-9]+\.[0-9]+$ ]]
  printf '%s\n' "$source" > "$origin/refs/heads/main"
  printf '%s\n' "$base" > "$origin/refs/tags/$previous"
  : > "$releases/$previous"
}

advance_origin() {
  local history=$1 origin=$2 commit=$3 subject=$4 branch=$5 parent tree
  [[ $commit =~ ^[0-9a-f]{40}$ && $branch =~ ^[a-zA-Z0-9_-][a-zA-Z0-9._-]*$ ]]
  case $subject in
    '') ;;
    tag-visibility)
      parent=$(<"$origin/refs/heads/$branch")
      [[ $parent =~ ^[0-9a-f]{40}$ ]]
      tree=$(git -C "$history" rev-parse --verify "$parent^{tree}")
      commit=$(git -C "$history" commit-tree "$tree" -p "$parent" -m 'fixture: tag visibility without worker input changes') ;;
    *) return 2 ;;
  esac
  [[ $commit =~ ^[0-9a-f]{40}$ ]]
  printf '%s\n' "$commit" > "$origin/refs/heads/$branch"
  printf '%s\n' "$commit"
}

stopped_contract() {
  local scenario=$1 origin=$2 sha=$3 reservations=$4 results=$5 artifacts=$6 builds=$7 failures=$8 tag state
  shift 8
  state=$(jq -cer '.plan_and_reserve.outputs' <<< "$results")
  case $scenario in
    reserve-*)
      jq -e '.pi_envoy_state == "failed" and (.plan | fromjson | .legion_embed_ready == false)' <<< "$state" >/dev/null
      jq -e '.report_listener_reservation_failure.result == "failure"' <<< "$results" >/dev/null
      jq -e 'any(.[]; .[:2] == ["failure","report_listener_reservation_failure"] and
         (.[3] | contains("Release planning or reservation failed for a family.")))' <<< "$failures" >/dev/null
      jq -e 'index("pi-envoy-tarball-1") == null and index("postgres-fixture-oci") != null' <<< "$artifacts" >/dev/null
      jq -e 'all(.[]; .[0] != "worker-input")' <<< "$builds" >/dev/null ;;
    *)
      [[ $builds == '[]' ]]
      jq -e 'index("postgres-fixture-oci") == null' <<< "$artifacts" >/dev/null
      case $scenario in
        cancelled-before-reservation)
          jq -e '.plan_and_reserve.result == "cancelled"' <<< "$results" >/dev/null
          [[ $reservations == '[]' ]]
          for tag; do [[ ! -e $origin/refs/tags/$tag ]]; done ;;
        cancelled-after-reservation)
          jq -e '.plan_and_reserve.result == "success"' <<< "$results" >/dev/null
          jq -e --args 'map(.[1]) | sort == ($ARGS.positional | sort)' -- "$@" <<< "$reservations" >/dev/null
          for tag; do [[ $(<"$origin/refs/tags/$tag") == "$sha" ]]; done ;;
      esac ;;
  esac
}

stock_download_targets() {
  local catalog=$1 options=$2 destination=$3 selected=$4 name directory targets
  local -a remaining=()
  targets=$(jq -cn --argjson selected "$selected" --argjson options "$options" --arg dest "$destination" '
    ($options | (has("name") or .["merge-multiple"] == true)) as $flat |
    $selected | map([., if $flat or ($selected|length) == 1 then $dest else $dest+"/"+. end])')
  while IFS=$'\t' read -r name directory; do
    if [[ -d $catalog/extras/$name ]]; then
      mkdir -p -- "$directory"
      cp -- "$catalog/extras/$name/$name" "$directory/$name"
    else
      remaining+=("$name")
    fi
  done < <(jq -r '.[] | @tsv' <<< "$targets")
  jq -c --args 'map(.[0] as $name | select($ARGS.positional | index($name) != null))' -- "${remaining[@]}" <<< "$targets"
}

worker_attest_action() {
  local workflow=$1 job=$2 settings=$3
  [[ $workflow == worker-image.yaml && $job == publish_worker ]] || return 0
  if jq -e --arg name "ghcr.io/$GITHUB_REPOSITORY-dist" '."subject-name" == $name' <<< "$settings" >/dev/null; then return 0; fi
  bash "$scripts/release-stock-worker.sh" attest "$settings"
}

stock_build_image() {
  local job=$1 scope=$2 revision=$3 docker_revision=$4 options=$5 values
  local -a arguments labels tags
  mapfile -t arguments < <(jq -r '."build-args" // "" | split("\n")[] | select(. != "")' <<< "$options")
  mapfile -t labels < <(jq -r '.labels // "" | split("\n")[] | select(. != "")' <<< "$options")
  mapfile -t tags < <(jq -r '.tags // "" | split("\n")[] | select(. != "")' <<< "$options")
  values=$(jq -r '[.target // "", ((.load // false)|tostring), ."build-contexts" // ""] | join("\u001f")' <<< "$options")
  local target loaded context
  IFS=$'\x1f' read -r target loaded context <<< "$values"
  case $target:$job in
    worker-contract:*) ;;
    dist-input:*) event dist-input "$revision" "$docker_revision" "$context" "${arguments[@]}" ;;
    *:worker_image|*:worker_image_test) event worker-input "$revision" "$context" "${arguments[@]}" "${labels[@]}" ;;
    *) event image-input "$scope" "$revision" "$docker_revision" "$loaded" "${tags[@]}" "${arguments[@]}" ;;
  esac
  if [[ $loaded == true && ${#tags[@]} -gt 0 ]]; then
    printf '%s\n' "${tags[@]}" >> "$RUNNER_TEMP/loaded-images"
  fi
  local output platform
  output=$(jq -r '.outputs // ""' <<< "$options")
  if [[ -n $output ]]; then
    build_output "$job" "$options"
    platform=$(jq -r '.platforms // ""' <<< "$options")
    event image-archive "$scope" "$platform" "${output##*/}"
  fi
}

independent_image_source() (
  local directory=$1 body
  body=$(yq -e -o=json 'explode(.) | .jobs.image_source.steps' "$root/.github/workflows/release.yaml" |
    jq -er '.[] | select(.id=="source").run')
  export GITHUB_OUTPUT="$directory/independent" GITHUB_STEP_SUMMARY="$directory/independent-summary"
  export GITHUB_WORKFLOW_SHA="$GITHUB_SHA"
  bash -eo pipefail -c "$body"
  [[ $(<"$GITHUB_OUTPUT") == "commit=$GITHUB_SHA" ]]
)

worker_movement_checks() (
  local directory=$1 origin=$2 source=$3 next=$4 steps=$5 digest=$6 guard code=0 diff=0
  local ref="$origin/refs/heads/main"
  mkdir -- "$directory"
  export EVENTS="$directory/events" GITHUB_OUTPUT="$directory/old-output" LEGION_STATE=skipped
  guard=$(body "$steps" worker_source)
  [[ $source == "$CHECKED_TIP" && $(<"$ref") == "$source" && $source != "$next" &&
    $digest =~ ^sha256:[0-9a-f]{64}$ && $("$scripts/release-worker-tip.sh") == true ]]
  bash -eo pipefail -c "$guard"
  [[ $(<"$GITHUB_OUTPUT") == current=true ]]
  event worker-input "$source" "$digest"
  git --git-dir="$origin" merge-base --is-ancestor "$source" "$next"
  git --git-dir="$origin" diff --quiet "$source" "$next" -- packages/pi-envoy/source || diff=$?
  [[ $diff == 1 ]] || { printf 'The movement fixture must change the worker input.\n' >&2; return 1; }
  trap 'printf "%s\n" "$source" > "$ref"' EXIT
  printf '%s\n' "$next" > "$ref"
  event worker-tip-moved publish/publish_worker "$source" "$next"
  export GITHUB_OUTPUT="$directory/moved-output"
  bash -eo pipefail -c "$guard" 2>"$directory/guard-error" || code=$?
  [[ $code == 1 && $(<"$GITHUB_OUTPUT") == current=false && $(<"$ref") == "$next" ]]
  grep -Fxq '::error::Main advanced after the worker input proof. See docs/kubernetes/worker-image.md#release-run-recovery.' "$directory/guard-error"
  [[ $(<"$EVENTS") == $'worker-input\t'"$source"$'\t'"$digest"$'\nworker-tip-moved\tpublish/publish_worker\t'"$source"$'\t'"$next" &&
    ! -e $RELEASES/.stock-worker ]]
  independent_image_source "$directory"
)

selected_artifact_checks() (
  local directory=$1 scenario trial blob receipt origin selected ids code
  local target=linux/amd64 key
  key=$(printf 'fixture worker archive' | sha256sum)
  key=${key%% *}
  export GITHUB_RUN_ID=100 GITHUB_RUN_ATTEMPT=1
  local name="legion-assets-$key-1-linux-amd64.tar.gz"
  local verifier="$scripts/release-legion-artifacts.sh"
  mkdir -- "$directory"
  for scenario in intact legion-rogue-selected-member legion-corrupt-selected-bytes; do
    trial="$directory/$scenario"
    mkdir -- "$trial" "$trial/download"
    cd -- "$trial"
    blob="$trial/$name"
    printf 'fixture worker archive\n' > "$blob"
    receipt=$(FIXTURE_CASE="$scenario" record_action "$trial/catalog" "$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT" '{"archive":false}' "$blob")
    origin=$(bash "$verifier" record "$target" "$key" "$(jq -er '.outputs["artifact-id"]' <<< "$receipt")" \
      "$(jq -er '.outputs["artifact-digest"]' <<< "$receipt")" "$blob")
    PLAN=$(jq -cn --arg key "$key" '{legion_archive_key:$key,legion_targets:["linux/amd64"]}') \
      MATRIX_OUTPUTS=$(jq -cn --arg origin "${origin#origin=}" '{linux_amd64:$origin}') RUNNER_TEMP="$trial" \
      bash "$verifier" select > "$trial/selection"
    selected=$(read_outputs "$trial/selection")
    ids=$(jq -er '.ids' <<< "$selected")
    [[ $(select_uploads "$trial/catalog" "$(jq -cn --arg ids "$ids" '{"artifact-ids":$ids}')" "$name") == "[\"$name\"]" ]]
    cp -- "$blob" "$trial/download/$name"
    download_faults "$trial/catalog" "$(jq -cn --arg name "$name" --arg path "$trial/download" '[[$name,$path]]')"
    code=0
    ARCHIVE_DOWNLOAD="$trial/download" ARCHIVE_ORIGINS=$(jq -er '.origins' <<< "$selected") \
      bash "$verifier" verify 2>"$trial/verifier-error" || code=$?
    case $scenario in
      intact)
        [[ $code == 0 ]]
        cmp -- "$blob" assets/legion-linux-amd64.tar.gz ;;
      legion-rogue-selected-member)
        [[ $code == 1 && ! -e assets/legion-linux-amd64.tar.gz ]]
        grep -Fq 'The download did not return exactly the selected Legion artifacts.' "$trial/verifier-error" ;;
      legion-corrupt-selected-bytes)
        [[ $code == 1 && ! -e assets/legion-linux-amd64.tar.gz ]]
        grep -Fq 'The exact download does not match the producer digest for linux/amd64.' "$trial/verifier-error" ;;
    esac
    independent_image_source "$trial"
  done
)

worker_tag_checks() (
  local workspace=$1 origin=$2 source=$3 newer=$4 version=$5
  local tag="legion-v$version" endpoint steps repair gate restore digest alternate targets target asset payload draft held log
  [[ $source =~ ^[0-9a-f]{40}$ && $newer =~ ^[0-9a-f]{40}$ && $source != "$newer" ]]
  export GITHUB_REPOSITORY=example/project GITHUB_SERVER_URL=https://github.com
  export GITHUB_SHA="$source" GITHUB_REF=refs/heads/main GITHUB_EVENT_NAME=push
  export GITHUB_WORKSPACE="$root" RUNNER_TEMP="$workspace/worker" TMPDIR="$workspace"
  export GITHUB_WORKFLOW_REF="$GITHUB_REPOSITORY/.github/workflows/release.yaml@refs/heads/main"
  export CHECKED_TIP="$source" WORKER_TAG_OBJECT="$source" LEGION="$version"
  export ACCEPTED_PI_ENVOY=1.2.3 ACCEPTED_PI_LEGION=4.5.6 ACCEPTED_PI_DISPATCH=7.8.9
  export RELEASES="$workspace/releases" EVENTS="$workspace/events" GITHUB_OUTPUT="$workspace/output"
  export STOCK_WORKER_TOOL="$scripts/release-stock-worker.sh" GH_TOKEN=fixture
  export WORKER_IMAGE="ghcr.io/$GITHUB_REPOSITORY-worker"
  endpoint="repos/$GITHUB_REPOSITORY/releases"

  worker_transport() { bash "$STOCK_WORKER_TOOL" "$@"; }
  docker() { worker_transport docker "$@"; }
  skopeo() { worker_transport skopeo "$@"; }
  gh() {
    if [[ ${1:-} == attestation && ${2:-} == verify ]]; then
      worker_transport verify "${@:3}"
    else
      worker_transport gh "$@"
    fi
  }
  export -f worker_transport docker skopeo gh

  cd -- "$workspace"
  mkdir -- "$RUNNER_TEMP" "$RELEASES" assets
  printf '%s\n' "$source" > "$origin/refs/tags/$tag"
  steps="$workspace/worker-steps"
  repair="$workspace/repair-steps"
  yq -e -o=json 'explode(.) | .jobs.publish_worker.steps' "$root/.github/workflows/worker-image.yaml" > "$steps"
  yq -e -o=json 'explode(.) | .jobs.repair_worker_alias.steps' "$root/.github/workflows/release.yaml" > "$repair"
  gate=$(body "$repair" 'Check the exact worker alias request')
  restore=$(body "$repair" 'Restore the version tag from the signed release digest')

  worker_transport seed "$RUNNER_TEMP/worker.oci.tar" "$source" \
    "$(jq -cn --arg version "$version" \
      '{"org.opencontainers.image.version":$version,"dev.legion.pi-envoy-version":"1.2.3","dev.legion.pi-legion-version":"4.5.6","dev.legion.pi-dispatch-version":"7.8.9"}')"
  skopeo copy --all --preserve-digests --digestfile "$RUNNER_TEMP/worker.digest" \
    "oci-archive:$RUNNER_TEMP/worker.oci.tar" "oci:$RUNNER_TEMP/worker-oci"
  digest=$(<"$RUNNER_TEMP/worker.digest")
  export WORKER_DIGEST="$digest" RELEASE_DIGEST="$digest"
  worker_movement_checks "$workspace/movement" "$origin" "$source" "$newer" "$steps" "$digest"
  selected_artifact_checks "$workspace/selected-artifacts"
  worker_transport attest "$(jq -cn --arg digest "$digest" --arg image "$WORKER_IMAGE" \
    '{"subject-name":$image,"subject-digest":$digest}')"
  bash -eo pipefail -c "$(body "$steps" held)"
  [[ ! -e $GITHUB_OUTPUT && ! -e $EVENTS ]]
  HELD_DIGEST= bash -eo pipefail -c "$(body "$steps" worker)"
  [[ $(<"$EVENTS") == $'worker-copy\t'"oci:$RUNNER_TEMP/worker-oci"$'\t'"docker://$WORKER_IMAGE:sha-${source:0:12}"$'\nimage\t'"$WORKER_IMAGE:sha-${source:0:12}" ]]
  : > "$GITHUB_OUTPUT"
  bash -eo pipefail -c "$(body "$steps" held)"
  held=$(read_outputs "$GITHUB_OUTPUT")
  jq -e --arg digest "$digest" '.present == "true" and .digest == $digest' <<< "$held" >/dev/null
  log=$(<"$EVENTS")
  HELD_DIGEST=$(jq -er '.digest' <<< "$held") bash -eo pipefail -c "$(body "$steps" worker)"
  [[ $(<"$EVENTS") == "$log" ]]

  targets=$(jq -er '.legion[]' "$root/.github/go-release-targets.json")
  while IFS= read -r target; do
    [[ $target =~ ^[a-z0-9]+/[a-z0-9]+$ ]]
    printf 'Legion test archive for %s\n' "$target" > "assets/legion-${target/\//-}.tar.gz"
  done <<< "$targets"
  (cd assets && sha256sum -- *.tar.gz > SHA256SUMS)
  bash -eo pipefail -c "$(body "$steps" worker_release_binding)"
  for asset in "$RUNNER_TEMP/worker-release-binding.json" 'assets/*.tar.gz'; do
    worker_transport attest "$(jq -cn --arg file "$asset" '{"subject-path":$file}')"
  done
  "$scripts/release-registry-image.sh" --worker-notes "$WORKER_IMAGE" "$digest" /dev/null > "$workspace/body"
  payload="$workspace/release.json"
  jq -cn --arg tag "$tag" --arg source "$source" --rawfile body "$workspace/body" \
    '{tag_name:$tag,name:$tag,draft:true,prerelease:false,body:$body,target_commitish:$source}' > "$payload"
  draft=$(gh api --method POST "$endpoint" --input "$payload" | jq -er '.id')
  for asset in assets/*; do
    worker_transport upload --fail-with-body --silent --show-error --proto '=https' --max-time 120 --request POST \
      --header "Authorization: Bearer $GH_TOKEN" --header 'Content-Type: application/octet-stream' --data-binary "@$asset" \
      "https://uploads.github.com/$endpoint/$draft/assets?name=${asset##*/}" >/dev/null
  done
  jq -cn --rawfile body "$workspace/body" '{body:$body,draft:false}' > "$payload"
  gh api --method PATCH "$endpoint/$draft" --input "$payload" >/dev/null
  [[ $("$scripts/release-registry-image.sh" --worker-missing "$WORKER_IMAGE" "$version") == missing=true ]]

  printf '%s\n' "$newer" > "$origin/refs/heads/main"
  mkdir -- "$workspace/next"
  alternate=$(GITHUB_SHA="$newer" RUNNER_TEMP="$workspace/next" worker_transport repair-candidate "$newer" "$digest")
  export GITHUB_SHA="$newer" GITHUB_EVENT_NAME=workflow_dispatch VERSION="$version"
  unset CHECKED_TIP WORKER_TAG_OBJECT
  log=$(<"$EVENTS")
  if GITHUB_REF=refs/heads/MAIN bash -eo pipefail -c "$gate"; then return 1; fi
  if GITHUB_WORKFLOW_REF="$GITHUB_REPOSITORY/.github/workflows/ci.yaml@refs/heads/main" bash -eo pipefail -c "$gate"; then return 1; fi
  [[ $(<"$EVENTS") == "$log" ]]
  bash -eo pipefail -c "$gate"
  bash -eo pipefail -c "$restore"
  [[ $(<"$EVENTS") == "$log"$'\nworker-copy\t'"docker://$WORKER_IMAGE@$digest"$'\t'"docker://$WORKER_IMAGE:$version"$'\nimage\t'"$WORKER_IMAGE:$version" ]]
  log=$(<"$EVENTS")
  bash -eo pipefail -c "$restore"
  [[ $(<"$EVENTS") == "$log" ]]
  worker_transport repair-held-mismatch "$version" "$alternate"
  log=$(<"$EVENTS")
  if bash -eo pipefail -c "$restore" 2>"$workspace/mismatch"; then return 1; fi
  grep -Fq "holds digest $alternate; expected $digest" "$workspace/mismatch"
  [[ $(<"$EVENTS") == "$log" ]]
)

worker_fault_contract() {
  local scenario=$1 rows=$2
  case $scenario in
    legion-archive)
      jq -e 'any(.[]; .[:3] == ["failure","publish/publish_worker","legion_assets"])' <<< "$rows" >/dev/null ;;
  esac
}

judge_contract() {
  local rows=$1 selected=$2 trusted=$3 loadtest=$4
  jq -e --arg selected "$selected" --arg trusted "$trusted" --arg loadtest "$loadtest" '
    def rows($event; $scope): [to_entries[] | select(.value[:2] == [$event,$scope])];
    def image($row; $loaded):
      $row.value[2:5] == [$selected,$selected,$loaded] and
      ($row.value | index("LEGION_COMMIT="+$selected) != null);
    def judges($after; $before):
      [.[$after+1:$before][] | select(.[0] == "judge")];
    def archive($scope; $arch; $stem; $label; $after):
      rows("image-archive";$scope) as $built | rows("upload";$scope) as $uploaded |
      ($built|length) == 1 and ($uploaded|length) == 1 and
      $built[0].value[2:] == ["linux/"+$arch,$stem+"-"+$arch+".oci.tar"] and
      $uploaded[0].value[2:] == [$label+"-"+$arch,$stem+"-"+$arch+".oci.tar"] and
      $after < $built[0].key and $built[0].key < $uploaded[0].key;
    def receiver($scope; $arch):
      rows("image-input";$scope) as $builds |
      ($builds|length) == 2 and image($builds[0];"true") and image($builds[1];"false") and
      judges($builds[0].key;$builds[1].key) ==
        [["judge","intake",$trusted],["judge","receiver",("legion-intake-receiver:"+$selected)]] and
      archive($scope;$arch;"envoy-intake-receiver";"intake-receiver-image-oci";$builds[1].key);
    def loadtest($scope; $arch):
      rows("image-input";$scope) as $builds | rows("upload";$scope) as $upload |
      [rows("checkout-revision";$scope)[] | select(.value[3] == ".release-workflow")] as $checkout |
      ($builds|length) == 1 and image($builds[0];"true") and
      archive($scope;$arch;"loadtest";"loadtest-oci";$builds[0].key) and
      ($checkout|length) == 1 and $checkout[0].value[2] == $trusted and
      rows("image-archive";$scope)[0].key < $checkout[0].key and $checkout[0].key < $upload[0].key and
      judges($builds[0].key;$checkout[0].key) == [] and
      judges($checkout[0].key;$upload[0].key) == [["judge","loadtest",$trusted,"legion-loadtest:smoke"]];
    receiver("intake_receiver_docker";"amd64") and receiver("intake_receiver_docker.1";"arm64") and
    if $loadtest == "true" then loadtest("loadtest_image_build";"amd64") and loadtest("loadtest_image_build.1";"arm64")
    else all(.[]; .[:2] != ["judge","loadtest"] and
      ((.[0] | IN("image-input","image-archive","upload") | not) or (.[1] | startswith("loadtest_image_build") | not)))
    end' \
    <<< "$rows" >/dev/null
}

notice_arguments() {
  local sha=$1 base=$2 jobs=$3 inputs=$4
  jq -ce --arg sha "$sha" --arg base "$base" --argjson inputs "$inputs" '
    .notice_baseline.outputs as $baseline |
    .notice_current.outputs.context as $context |
    select([$baseline.source,$baseline.baseline,$baseline.comparison] == [$sha,$base,"measure"]) |
    select($context == .notice_previous.outputs.context and ($context | test("\\A(?:inline|sha256:[0-9a-f]{64})\\z"))) |
    ["--notice-context",$context,"--worker-inputs","--notice-evidence","\($sha):\($base):same"] as $expected |
    $inputs | select(.["legion-v"][:5] == $expected) | .["legion-v"] |= .[5:]' <<< "$jobs"
}

provider_cancelled_contract() {
  local scenario=$1 source=$2 tag=$3 releases=$4
  if [[ $scenario == cancelled ]]; then [[ $tag == "$source" && $releases == '[]' ]]; fi
}

judge_refusal() {
  local job=$1 stem=$2 step=$3 files=$4 failures=$5
  jq -en --arg job "$job" --arg stem "$stem" --arg step "$step" --argjson files "$files" --argjson failures "$failures" '
    all(["amd64","arm64"][]; . as $arch | $files | index($stem+"-"+$arch) == null) and
    ([$failures[] | select(.[2] == $step) | .[1]] | unique) == [$job,$job+".1"]' >/dev/null
}

command=${1:?stock fixture command}
shift
case $command in
  seed) seed "$@" ;;
  world-start) world_start "$@" ;;
  advance-origin) advance_origin "$@" ;;
  seed-listener-archives) seed_listener_archives "$@" ;;
  build-output) build_output "$@" ;;
  image-action) stock_build_image "$@" ;;
  attest-action) worker_attest_action "$@" ;;
  checkout-contract) checkout_contract "$@" ;;
  stopped-contract) stopped_contract "$@" ;;
  download-targets) stock_download_targets "$@" ;;
  download-faults) download_faults "$@" ;;
  step-outputs) step_outputs "$@" ;;
  stock) stock "$@" ;;
  verify-worker) [[ -x $(command -v worker-release) ]] ;;
  notices) notice_context "$@" ;;
  notice-plan) notice_plan "$@" ;;
  record) record_action "$@" ;;
  select) select_uploads "$@" ;;
  select-visible) select_visible_uploads "$@" ;;
  job-order) job_order "$@" ;;
  job-kind) job_kind "$@" ;;
  job-cacheable) job_cacheable "$@" ;;
  job-result) job_result "$@" ;;
  cancel-after) cancel_after "$@" ;;
  matrix-legs) matrix_legs "$@" ;;
  matrix-result) matrix_result "$@" ;;
  step-runs) step_runs "$@" ;;
  checkout-history) checkout_history "$@" ;;
  checkout-action) checkout_action "$@" ;;
  world-state) world_state "$@" ;;
  cache-state) cache_state "$@" ;;
  manual) manual_fixture_inputs "$@" ;;
  manual-publish) manual_publish "$@" ;;
  manual-staged) manual_publish_staged "$@" ;;
  worker-tag-checks) worker_tag_checks "$@" ;;
  arrival-queue) arrival_queue "$@" ;;
  worker-fault-contract) worker_fault_contract "$@" ;;
  judge-contract) judge_contract "$@" ;;
  judge-refusal) judge_refusal "$@" ;;
  notice-arguments) notice_arguments "$@" ;;
  provider-cancelled-contract) provider_cancelled_contract "$@" ;;
  *) exit 2 ;;
esac
