#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd -- "$(dirname -- "$0")" && pwd)
flows=$scripts/../workflows
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-dist-origin.XXXXXXXX")
mode=${1:?behavior group}
mkdir -p "$work/.github/scripts" "$work/bin"
ln -s "$scripts/release-distribution.sh" "$work/.github/scripts/"
export PATH="$work/bin:$PATH" GITHUB_WORKSPACE="$work" GITHUB_REPOSITORY=example/release GITHUB_RUN_ID=100
export DIST_IMAGE=ghcr.io/example/release-dist LEGION_STATE=reserved LEGION_EMBED_READY=true LEGION=1.2.3 NOTICE_BASELINE= PREVIOUS=1.2.2 PRESENT=false
printf -v digits '%064d' 0
printf -v head '%040d' 1
printf -v older '%040d' 2
export DIST_DIGEST="sha256:$digits" WORKER_TAG_OBJECT="$head" WORKER_RELEASE_KEY="$head"
export TRACE="$work/effects" ARTIFACTS="$work/artifacts.json" JOBS="$work/jobs.json" RECEIPT="$work/receipt.log" RUN="$work/run.json"
export JOB_READS="$work/job-reads"
: > "$TRACE"

cat > "$work/.github/scripts/release-worker-tip.sh" <<'SH'
#!/usr/bin/env bash
echo true
SH
cat > "$work/.github/scripts/release-current-source.sh" <<'SH'
#!/usr/bin/env bash
set -eu
case "$*" in
  "--legion-release-state legion-v$LEGION") echo public ;;
  "legion-v --tag legion-v$LEGION --tag-object $WORKER_TAG_OBJECT --worker-release-key $WORKER_RELEASE_KEY") echo current=true ;;
  *) exit 71 ;;
esac
SH
cat > "$work/.github/scripts/release-registry-image.sh" <<'SH'
#!/usr/bin/env bash
set -eu
case "$*" in
  "--worker-reservation $LEGION") echo "$WORKER_TAG_OBJECT" ;;
  "$DIST_IMAGE:$LEGION worker-image.yaml $DIST_DIGEST")
    if grep -Fxq "copy $DIST_IMAGE:$LEGION" "$TRACE"; then echo "digest=$DIST_DIGEST"; fi ;;
  *) exit 72 ;;
esac
SH
cat > "$work/bin/skopeo" <<'SH'
#!/usr/bin/env bash
set -eu
case "$*" in
  "copy --all --preserve-digests --digestfile $RUNNER_TEMP/dist.digest oci-archive:$RUNNER_TEMP/dist-download/"*".tar oci:$RUNNER_TEMP/dist-layout")
    test -f "${6#oci-archive:}"
    printf '%s\n' "$DIST_DIGEST" > "$5" ;;
  "copy --all --preserve-digests oci:$RUNNER_TEMP/dist-layout docker://$DIST_IMAGE:$LEGION")
    printf 'copy %s:%s\n' "$DIST_IMAGE" "$LEGION" >> "$TRACE" ;;
  *) exit 73 ;;
esac
SH
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
set -eu
endpoint="repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
case "$*" in
  "api $endpoint")
    printf 'latest\n' >> "$JOB_READS"
    jq '.run_attempt += 1 | .status="in_progress" | .conclusion=null' "$RUN" ;;
  "api $endpoint/attempts/3") cat "$RUN" ;;
  "api --paginate --slurp $endpoint/attempts/"*'/jobs?per_page=100')
    path=${!#}; attempt=${path#"$endpoint/attempts/"}; attempt=${attempt%%/*}
    printf '%s\n' "$attempt" >> "$JOB_READS"
    if [[ ${JOBS_MODE:-} == raw ]]; then printf '\000'; fi
    jq -c --argjson attempt "$attempt" --arg sha "$BUILD_SHA" --arg mode "${JOBS_MODE:-}" '
      [.[].jobs[] | select(.run_attempt == $attempt or ($mode == "foreign-attempt" and .run_attempt > $attempt))] |
      if length == 0 then
        [{id:(100+$attempt),name:"image_source",run_id:100,run_attempt:$attempt,head_sha:$sha,status:"completed",conclusion:"success"}]
      else . end |
      [{total_count:length,jobs:.}]
    ' "$JOBS" ;;
  "api repos/$GITHUB_REPOSITORY/actions/jobs/12/logs")
    cat "$RECEIPT"
    if [[ ${RECEIPT_MODE:-} == failed ]]; then exit 22; fi ;;
  "api --paginate --slurp $endpoint/artifacts?per_page=100") cat "$ARTIFACTS" ;;
  *) exit 74 ;;
esac
SH
chmod +x "$work/bin/"* "$work/.github/scripts/"release-{worker-tip,current-source,registry-image}.sh
worker=$flows/worker-image.yaml
extract() {
  local file=$1 job=$2 id=$3
  yq -e -o=json ".jobs.$job.steps" "$file" | jq -er --arg id "$id" '.[] | select((.id // .name)==$id).run'
}
record=$(extract "$flows/release.yaml" dist_build origin)
yq -e '.jobs.dist_build.name == "dist_build / dist_build"' "$flows/release.yaml" >/dev/null
yq -e -o=json '.jobs.publish_worker.steps' "$worker" |
  jq -e 'any(.[]; .id=="dist_archive" and .with."artifact-ids"=="${{ steps.dist_held.outputs.ids }}" and .with."digest-mismatch"=="error")' >/dev/null
check=$(extract "$worker" publish_worker dist_held)
layout=$(extract "$worker" publish_worker dist_layout)
publish=$(extract "$worker" publish_worker 'Publish the attested distribution version tag')
manual=$(extract "$flows/release-envoy-listener.yaml" publish_test_images dist)
sha() { sha256sum < "$1" | cut -d' ' -f1; }
refused() {
  if "$@" > "$work/refusal.log" 2>&1; then
    cat "$work/refusal.log"
    echo 'Unexpected admission' >&2
    exit 1
  fi
}

if [[ $mode == failures || $mode == recipes-metadata ]]; then
  cat > "$work/bin/curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 6 && $1 == --fail && $6 == "https://api.github.com/repos/$GITHUB_REPOSITORY/git/trees/$RELEASE_SHA" ]]
if [[ $TREE_MODE == raw ]]; then printf '\000'; fi
jq -cn --arg sha "$RELEASE_SHA" '{sha:$sha,truncated:false,tree:[]}'
if [[ $TREE_MODE == failed ]]; then exit 22; fi
SH
  chmod +x "$work/bin/curl"
  recipes=$(extract "$flows/release-envoy-listener.yaml" publish_test_images recipes)
  env TREE_MODE=healthy GITHUB_API_URL=https://api.github.com RELEASE_SHA="$head" \
    GITHUB_OUTPUT="$work/recipes.healthy" bash -eo pipefail -c "$recipes"
  printf 'postgres=false\nloadtest=false\ndist=false\n' | cmp - "$work/recipes.healthy"
  for tree_mode in raw failed; do
    refused env TREE_MODE="$tree_mode" GITHUB_API_URL=https://api.github.com RELEASE_SHA="$head" \
      GITHUB_OUTPUT="$work/recipes.$tree_mode" bash -eo pipefail -c "$recipes"
    [[ ! -e $work/recipes.$tree_mode && ! -s $TRACE ]]
    printf 'PASS manual recipes refuse %s tree metadata before emitting outputs\n' "$tree_mode"
  done
  if [[ $mode == recipes-metadata ]]; then exit 0; fi
fi

for route in push dispatch-current dispatch-older; do
  if [[ $mode == dist-metadata && $route != dispatch-current ]]; then continue; fi
  if [[ $route != push && $mode != retry && $mode != dist-metadata ]]; then continue; fi
  export GITHUB_SHA="$head" RELEASE_SHA="$head" BUILD_SHA="$head" BUILD_RUN=100 BUILD_ATTEMPT=3
  export RUNNER_TEMP="$work/$route" GITHUB_OUTPUT="$work/$route/output" GITHUB_STEP_SUMMARY="$work/$route/summary"
  if [[ $route == dispatch-older ]]; then RELEASE_SHA=$older; fi
  GITHUB_SHA=$RELEASE_SHA
  mkdir -p "$RUNNER_TEMP/oci"
  : > "$TRACE"
  stem="$RUNNER_TEMP/legion-dist-100"
  printf 'first uploaded archive\n' > "$stem-1.tar"
  original=$(sha "$stem-1.tar")
  refused env GITHUB_RUN_ATTEMPT=1 ARCHIVE_ID=17 ARCHIVE_DIGEST="$original" INVENTORY_ID=18 INVENTORY_DIGEST="$original" bash -e -o pipefail -c "$record"
  grep -Fq 'upload digests do not match' "$work/refusal.log"
  [[ ! -e $GITHUB_OUTPUT ]]
  printf 'retried archive\n' > "$stem-2.tar"
  printf '/opt/legion/bin/legion\n' > "$stem-2.txt"
  env GITHUB_RUN_ATTEMPT=2 ARCHIVE_ID=27 ARCHIVE_DIGEST="$(sha "$stem-2.tar")" \
    INVENTORY_ID=28 INVENTORY_DIGEST="$(sha "$stem-2.txt")" bash -e -o pipefail -c "$record"
  origin=$(sed -n 's/^origin=//p' "$GITHUB_OUTPUT")
  jq -e --arg selected "$RELEASE_SHA" '.attempt=="2" and .source==$selected and .archive.id=="27" and .inventory.id=="28"' <<< "$origin" >/dev/null

  if [[ $route == push ]]; then
    if [[ $mode == carried || $mode == failures ]]; then
      for mutation in 'del(.inventory)' '.inventory.id=.archive.id' '.attempt="4"' '.source="0000000000000000000000000000000000000000"' '.inventory.name="legion-dist-100-1.txt"'; do
        refused env GITHUB_RUN_ATTEMPT=3 DIST_ORIGIN="$(jq -c "$mutation" <<< "$origin")" bash -eo pipefail -c "$check"
        grep -Fq 'needs both artifact origins' "$work/refusal.log"
      done
      refused env GITHUB_RUN_ATTEMPT=3 DIST_ORIGIN="$origin" DIST_IMAGE=ghcr.io/example/other-dist bash -eo pipefail -c "$check"
      refused env GITHUB_RUN_ATTEMPT=3 DIST_ORIGIN="$origin" DIST_DIGEST= bash -eo pipefail -c "$check"
    fi
    GITHUB_RUN_ATTEMPT=3 DIST_ORIGIN="$origin" bash -eo pipefail -c "$check"
    grep -Fxq 'ids=27,28' "$GITHUB_OUTPUT"
    cp "$stem-2.tar" "$RUNNER_TEMP/dist-download/"
    if [[ $mode == failures ]]; then
      refused bash -eo pipefail -c "$layout"
      grep -Fq 'did not match both artifact origins' "$work/refusal.log"
      printf 'substituted inventory\n' > "$RUNNER_TEMP/dist-download/legion-dist-100-2.txt"
      refused bash -eo pipefail -c "$layout"
      grep -Fq 'did not match both artifact origins' "$work/refusal.log"
      [[ ! -s $TRACE ]]
    fi
    cp "$stem-2.txt" "$RUNNER_TEMP/dist-download/"
    bash -eo pipefail -c "$layout"
    bash -eo pipefail -c "$publish"
    bash -eo pipefail -c "$publish"
    [[ $(<"$TRACE") == "copy $DIST_IMAGE:$LEGION" ]]
  else
    clock=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    jq -cn --arg sha "$BUILD_SHA" '{id:100,run_attempt:3,head_sha:$sha,head_branch:"main",path:".github/workflows/release.yaml",event:"workflow_dispatch",status:"completed",conclusion:"success"}' > "$RUN"
    jq -cn --arg sha "$BUILD_SHA" --arg clock "$clock" '
      {name:"dist_build / dist_build",run_id:100,head_sha:$sha,status:"completed"} as $job |
      [{total_count:2,jobs:[$job+{id:11,run_attempt:1,conclusion:"failure"},$job+{id:12,run_attempt:2,conclusion:"success",steps:[
      {name:"Verify both distribution uploads",status:"completed",conclusion:"success",started_at:$clock,completed_at:$clock}]}]}]' > "$JOBS"
    cp "$JOBS" "$work/jobs.healthy.json"
    jq -cn --argjson origin "$origin" --arg original "$original" --arg sha "$BUILD_SHA" '
      {id:100,head_sha:$sha,head_branch:"main"} as $run |
      [{total_count:3,artifacts:([$origin.archive,$origin.inventory,{id:"17",name:"legion-dist-100-1.tar",digest:$original}] |
      map(.id |= tonumber | .digest="sha256:\(.digest)" | .expired=false | .workflow_run=$run))}]' > "$work/artifacts.healthy.json"
    for mutation in 'del(.[0].artifacts[1]) | .[0].total_count=2' '.[0].artifacts[1].id=31' '.[0].artifacts[1].digest="invalid"' '.[0].artifacts[1].id=27'; do
      jq -c "$mutation" "$work/artifacts.healthy.json" > "$ARTIFACTS"
      printf '%s distribution-origin=%s\n' "$clock" "$origin" > "$RECEIPT"
      refused bash -eo pipefail -c "$manual"
      [[ ! -e $RUNNER_TEMP/oci/dist-pair ]]
    done
    cp "$work/artifacts.healthy.json" "$ARTIFACTS"
    printf '%s distribution-origin=\000%s\n' "$clock" "$origin" > "$RECEIPT"
    refused bash -eo pipefail -c "$manual"
    [[ ! -e $RUNNER_TEMP/oci/dist-pair && ! -s $TRACE ]]
    printf 'origin=%s\n' "$origin" | cmp - "$GITHUB_OUTPUT"
    printf 'PASS manual distribution refuses a raw NUL in the selected origin before admitting artifacts\n'
    printf '%s distribution-origin=%s\n' "$clock" "$origin" > "$RECEIPT"
    refused env RECEIPT_MODE=failed bash -eo pipefail -c "$manual"
    [[ ! -e $RUNNER_TEMP/oci/dist-pair && ! -s $TRACE ]]
    printf 'origin=%s\n' "$origin" | cmp - "$GITHUB_OUTPUT"
    printf 'PASS manual distribution refuses valid-looking output from a failed log read\n'
    for mutation in '.source="0000000000000000000000000000000000000000"' '.attempt="3"'; do
      printf '%s distribution-origin=%s\n' "$clock" "$(jq -c "$mutation" <<< "$origin")" > "$RECEIPT"
      refused bash -eo pipefail -c "$manual"
      [[ ! -e $RUNNER_TEMP/oci/dist-pair ]]
    done
    printf '%s distribution-origin=%s\n' "$clock" "$origin" > "$RECEIPT"
    for ending in 3:failure 4:success; do
      jq -c --argjson attempt "${ending%:*}" --arg result "${ending#*:}" '
        .[0] |= (.jobs += [.jobs[1] + {id:13,run_attempt:$attempt,conclusion:$result}] | .total_count+=1)' "$work/jobs.healthy.json" > "$JOBS"
      if [[ $ending == 4:* ]]; then refused env JOBS_MODE=foreign-attempt bash -eo pipefail -c "$manual"
      else refused bash -eo pipefail -c "$manual"
      fi
      [[ ! -e $RUNNER_TEMP/oci/dist-pair ]]
    done
    printf '[]\n' > "$JOBS"
    refused bash -eo pipefail -c "$manual"
    [[ ! -e $RUNNER_TEMP/oci/dist-pair ]]
    cp "$work/jobs.healthy.json" "$JOBS"
    refused env JOBS_MODE=raw bash -eo pipefail -c "$manual"
    [[ ! -e $RUNNER_TEMP/oci/dist-pair ]]
    : > "$JOB_READS"
    bash -eo pipefail -c "$manual"
    grep -Fxq 'ids=27,28' "$GITHUB_OUTPUT"
    grep -Fxq "origin=$origin" "$GITHUB_OUTPUT"
    printf '3\n2\n' | cmp - "$JOB_READS"
    printf 'PASS delayed event attempt 3 consumed distribution IDs 27,28 from attempt 2 while latest attempt 4 was in progress\n'
    [[ ! -s $TRACE ]]
  fi
  [[ $(sha "$stem-1.tar") == "$original" ]]
  printf 'PASS distribution %s %s attempt 2 ids 27,28 consumed by attempt 3\n' "$mode" "$route"
done
