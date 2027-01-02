#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
mode=${1:-green}
workflow=${2:-"$scripts/../workflows/worker-image.yaml"}
helpers=${3:-"$scripts"}
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/worker-admission.XXXXXXXX")
repo=$work/checkout
bin=$work/bin
mkdir -p "$repo/.github/scripts" "$bin" "$work/assets"
for name in release-worker-tip.sh release-worker-draft.sh release-distribution.sh; do
  cp "$helpers/$name" "$repo/.github/scripts/"
  chmod 700 "$repo/.github/scripts/$name"
done
printf -v source '%040d' 1
printf -v moved '%040d' 2
printf -v object '%040d' 3
printf -v key '%040d' 4
printf -v raw_digest '%064d' 5
digest=sha256:$raw_digest

cat > "$bin/git" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ $* == 'ls-remote --exit-code origin refs/heads/main' ]]
printf '%s\trefs/heads/main\n' "$(<"$STATE/main")"
MOCK
cat > "$repo/.github/scripts/release-current-source.sh" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == --legion-release-state ]]; then
  [[ $2 == legion-v1.2.3 ]]
  cat "$STATE/release"
  exit
fi
family=$1
shift
if [[ $family == pi-dispatch-v && $(<"$STATE/dispatch") == hard ]]; then exit 91; fi
if [[ $family == legion-v && $(<"$STATE/legion") == hard ]]; then exit 91; fi
[[ $1 == --tag && $2 == "${family}1.2.3" ]]; shift 2
if [[ $# -gt 0 ]]; then
  [[ $1 == --tag-object ]]
  if [[ $2 != $(<"$STATE/reservation") ]]; then printf 'current=false\n'; exit; fi
  shift 2
fi
if [[ ${1:-} == --worker-release-key ]]; then [[ $2 == "$WORKER_RELEASE_KEY" ]]; fi
printf 'current=true\n'
MOCK
cat > "$repo/.github/scripts/release-registry-image.sh" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
case $1 in
  --worker-reservation) [[ $# == 2 && $2 == 1.2.3 ]]; cat "$STATE/reservation" ;;
  --complete-worker)
    [[ $2 == "$WORKER_IMAGE" && ( $3 == 1.2.2 || $3 == 1.2.3 ) ]]
    if [[ ! -e $STATE/alias-$3 ]]; then
      : > "$STATE/alias-$3"
      echo "alias-$3" >> "$STATE/effects"
    fi ;;
  ghcr.io/example/project-dist:1.2.3)
    [[ $# == 3 && $2 == worker-image.yaml && $3 == "$DIST_DIGEST" ]]
    if [[ -e $STATE/dist ]]; then printf 'present=true\n'; fi ;;
  *) exit 92 ;;
esac
MOCK
cat > "$repo/.github/scripts/repo-paths.sh" <<'MOCK'
#!/usr/bin/env bash
[[ $# == 1 && $1 == worker_image ]] || exit 92
printf 'ghcr.io/example/project-worker\n'
MOCK
cat > "$bin/skopeo" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
if [[ $# == 7 && $1 == copy && $2 == --all && $3 == --preserve-digests ]]; then
  [[ $4 == --digestfile && $5 == "$RUNNER_TEMP/worker.digest" &&
     $6 == "oci-archive:$RUNNER_TEMP/worker.oci.tar" && $7 == "oci:$RUNNER_TEMP/worker-oci" ]]
  cat -- "${6#oci-archive:}" > "$5"
  exit
fi
[[ $1 == copy && $2 == --all && $3 == --preserve-digests && $# == 5 ]]
case $5 in
  docker://ghcr.io/example/project-worker:sha-*) echo worker-commit >> "$STATE/effects" ;;
  docker://ghcr.io/example/project-dist:1.2.3) : > "$STATE/dist"; echo distribution >> "$STATE/effects" ;;
  *) exit 92 ;;
esac
MOCK
cat > "$bin/gh" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
case "$1 $2" in
  'attestation verify')
    [[ $* == *"--source-digest $GITHUB_SHA --signer-digest $GITHUB_SHA --deny-self-hosted-runners" ]] ;;
  'api repos/example/project/releases/41') cat "$STATE/draft.json" ;;
  'api --method')
    [[ $3 == PATCH && $4 == repos/example/project/releases/41 && $5 == --input ]]
    jq -e '.draft == false' "$6" >/dev/null
    jq --slurpfile request "$6" '.draft=false | .body=$request[0].body | .published_at="fixture"' "$STATE/draft.json"
    printf 'public\n' > "$STATE/release"
    echo legion-release >> "$STATE/effects" ;;
  *) exit 92 ;;
esac
MOCK
cat > "$bin/curl" <<'MOCK'
#!/usr/bin/env bash
exit 92
MOCK
cat > "$bin/rm" <<'MOCK'
#!/usr/bin/env bash
[[ $# == 3 && $1 == -rf && $2 == -- && $3 == "$TMPDIR/"* ]]
MOCK
chmod 700 "$bin/"* "$repo/.github/scripts/"*.sh
ln -s "$(command -v jq)" "$bin/jq"

state=reserved
held_digest=
origin='{}'
expected_tip=$source
build_digest=$digest
builds='{}'
plan='{}'
package_mode=required
freshness_result=success

new_case() {
  STATE=$(mktemp -d "$work/case.XXXXXXXX")
  mkdir "$STATE/temp"
  printf '%s\n' "$source" > "$STATE/main"
  printf '%s\n' "$object" > "$STATE/reservation"
  printf '%s\n' missing > "$STATE/release"
  printf '%s\n' healthy > "$STATE/dispatch"
  printf '%s\n' healthy > "$STATE/legion"
  : > "$STATE/effects"
  : > "$STATE/output"
}

new_plan() {
  plan=$(jq -cn --arg state "$state" --arg object "$object" '
    {worker_eligible:true,worker_proof_failed:false,legion_embed_ready:true,legion_targets:["linux/amd64"]} +
    (reduce ["legion","pi_envoy","pi_legion","pi_dispatch","claude_envoy",
             "codex_envoy","pi_cipher","claude_code_cipher","codex_cipher","claude_code_dispatch","codex_dispatch"][] as $family ({};
      .[$family] = {state:"reserved",version:"1.2.3",previous:"1.2.2",notes:"false",resolved_version:"1.2.3",
                    tag:($family | gsub("_";"-") + "-v1.2.3"),tag_object:$object,notice_baseline:"initial"})) |
    if $state=="skipped" then .legion |= (.state="skipped" | .version="" | .tag="") else . end')
  builds=$(jq -cn --arg digest "$build_digest" --arg plan "$plan" '
    def job: {result:"success",outputs:{}};
    reduce ["plan_and_reserve","daemon_rollback","legion_build","pi_envoy_build","pi_legion_build","pi_dispatch_build",
            "claude_envoy_build","codex_envoy_build","pi_cipher_build","claude_code_cipher_build","codex_cipher_build","claude_code_dispatch_build","codex_dispatch_build",
            "worker_image","dist_build"][] as $name ({}; .[$name]=job) |
    .plan_and_reserve.outputs={plan:$plan,planned:"true"} |
    .worker_image.outputs={image:"ghcr.io/example/project-worker",digest:$digest,version:"1.2.3",
                           pi_envoy_version:"1.2.3",pi_dispatch_version:"1.2.3",pi_legion_version:"1.2.3",artifact_attempt:"1",artifact_id:"15"} |
    .dist_build.outputs={image:"ghcr.io/example/project-dist",digest:"malformed"}')
}

extract() {
  JOB=$1 STEP=$2 yq -er 'explode(.) | .jobs[strenv(JOB)].steps[] | select(.id == strenv(STEP) or .name == strenv(STEP)) | .run' "$workflow"
}

run_script() (
  cd "$work"
  env -i PATH="$bin:/usr/bin:/bin" LC_ALL=C TMPDIR="$STATE/temp" STATE="$STATE" \
    GITHUB_WORKSPACE="$repo" RUNNER_TEMP="$STATE/temp" GITHUB_OUTPUT="$STATE/output" GITHUB_STEP_SUMMARY="$STATE/summary" \
    GITHUB_SHA="$source" GITHUB_RUN_ID=100 GITHUB_RUN_ATTEMPT=1 GITHUB_REPOSITORY=example/project \
    GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_WORKFLOW_REF=example/project/.github/workflows/release.yaml@refs/heads/main \
    CHECKED_TIP="$expected_tip" FRESHNESS_RESULT="$freshness_result" WORKER_RELEASE_KEY="$key" WORKER_TAG_OBJECT="$object" \
    PLAN="$plan" BUILDS="$builds" LEGION_STATE="$state" LEGION=1.2.3 PREVIOUS=1.2.2 NOTICE_BASELINE=initial \
    LEGION_EMBED_READY=true WORKER_IMAGE=ghcr.io/example/project-worker WORKER_DIGEST="$digest" HELD_DIGEST="$held_digest" \
    RELEASE_DIGEST="$digest" RESERVATION_ATTEMPT=1 HELD_PRESENT=true DRAFT_ID=41 PACKAGE_PUBLICATION="$package_mode" \
    PRESENT=false DIST_IMAGE=ghcr.io/example/project-dist DIST_DIGEST="$digest" DIST_ORIGIN="$origin" \
    ARTIFACT_ID="${artifact_id:-}" CLAUDE=1.2.3 CODEX=1.2.3 PI_DISPATCH=1.2.3 FAILED_NPM="${failed_npm:-}" \
    /usr/bin/bash -eo pipefail -c "$1"
)

run_step() {
  local body
  body=$(extract "$1" "$2") || return 93
  run_script "$body"
}

new_case
new_plan
case $mode in
  red-tip)
    state=skipped
    new_plan
    run_step publish_worker source
    grep -Fxq current=true "$STATE/output"
    printf '%s\n' "$moved" > "$STATE/main"
    run_step publish_worker worker
    grep -Fxq worker-commit "$STATE/effects"
    echo 'old skipped Legion wrote a worker tag after main moved' >&2
    exit 1 ;;
  red-dispatch)
    printf 'hard\n' > "$STATE/dispatch"
    rc=0
    run_step publish source || rc=$?
    [[ $rc == 91 ]]
    ! grep -Fxq claude=true "$STATE/output" || exit 92
    echo 'old hard Pi Dispatch lookup aborted the package source check' >&2
    exit 1 ;;
  red-dist)
    invalid_builds=$builds
    builds=$(jq -c --arg digest "$digest" '.dist_build.outputs.digest=$digest' <<< "$builds")
    run_step publish validated
    builds=$invalid_builds
    rc=0
    run_step publish validated || rc=$?
    [[ $rc == 1 && ! -s $STATE/effects ]]
    echo 'old malformed distribution output blocked worker admission' >&2
    exit 1 ;;
  green) ;;
  *) exit 92 ;;
esac

make_draft() {
  printf 'fixture archive\n' > "$work/assets/legion-linux-amd64.tar.gz"
  (cd "$work/assets" && sha256sum legion-linux-amd64.tar.gz > SHA256SUMS)
  assets=$(for f in "$work/assets/"*; do
    h=$(sha256sum < "$f")
    jq -cn --arg name "${f##*/}" --arg d "sha256:${h%% *}" --argjson size "$(wc -c < "$f")" '{name:$name,size:$size,digest:$d}'
  done | jq -csS 'sort_by(.name)')
  notes='Fixture notes'
  h=$(printf '%s' "$notes" | sha256sum)
  receipt=$(jq -cn --arg source "$source" --arg object "$object" --arg digest "$digest" --arg hash "${h%% *}" --argjson assets "$assets" '
    {schema:"legion-worker-draft/v1",repository:"example/project",release_id:41,run_id:100,attempt:1,reservation_attempt:1,
     source:$source,tag:"legion-v1.2.3",tag_object:$object,previous:"1.2.2",notice_baseline:"initial",
     notes_sha256:$hash,image:"ghcr.io/example/project-worker",worker_digest:$digest,assets:$assets}')
  encoded=$(printf '%s' "$receipt" | base64 -w0)
  printf '%s\n<!-- legion-worker-draft %s -->\n' "$notes" "$encoded" > "$STATE/body"
  jq -cn --rawfile body "$STATE/body" --argjson assets "$assets" '
    {id:41,tag_name:"legion-v1.2.3",name:"legion-v1.2.3",draft:true,prerelease:false,published_at:null,body:$body,
     upload_url:"https://uploads.github.com/repos/example/project/releases/41/assets{?name,label}",assets:($assets|map(.state="uploaded"))}' > "$STATE/draft.json"
  printf 'draft:41\n' > "$STATE/release"
}

fail_without_write() {
  local rc=0 before
  before=$(wc -l < "$STATE/effects")
  "$@" || rc=$?
  [[ $rc != 0 && $(wc -l < "$STATE/effects") == "$before" ]]
}

assert_dispatch_isolated() {
  printf 'hard\n' > "$STATE/dispatch"
  package_mode=dispatch
  run_step publish_dispatch source
  grep -Fxq pi_dispatch=false "$STATE/output"
  grep -Fxq plugin_proof_failed=true "$STATE/output"
  : > "$STATE/output"
  package_mode=required
  run_step publish source
  local line
  for line in current=true pi_envoy=true pi_legion=true claude=true; do
    grep -Fxq "$line" "$STATE/output"
  done

  grep -Fxq pi_dispatch=false "$STATE/output"
  grep -Fxq plugin_proof_failed=true "$STATE/output"
  printf 'healthy\n' > "$STATE/dispatch"
  : > "$STATE/output"
  run_step publish source
  grep -Fxq pi_dispatch=true "$STATE/output"
  : > "$STATE/output"
}

for state in skipped reserved; do
  for replay in fresh reused; do
    new_case
    new_plan
    run_step publish validated
    assert_dispatch_isolated
    run_step publish worker_ready
    grep -Fxq ready=true "$STATE/output"
    grep -Fxq "tip=$source" "$STATE/output"
    grep -Fxq "release_key=$key" "$STATE/output"
    : > "$STATE/output"
    run_step publish_worker worker_source
    grep -Fxq current=true "$STATE/output"
    held_digest=
    if [[ $replay == reused ]]; then held_digest=$digest; fi
    printf '%s\n' "$moved" > "$STATE/main"
    if [[ $state == skipped ]]; then
      fail_without_write run_step publish_worker repaired
    else
      fail_without_write run_step publish_worker worker
    fi
    printf 'state=%s image=%s moved_after_signer_check writable=0\n' "$state" "$replay"
    printf '%s\n' "$source" > "$STATE/main"
    if [[ $state == skipped ]]; then
      run_step publish_worker repaired
      run_step publish_worker repaired
      [[ $(grep -Fxc alias-1.2.2 "$STATE/effects") == 1 ]]
      ! grep -q worker-commit "$STATE/effects" || exit 92
    else
      printf '%s\n' "$moved" > "$STATE/reservation"
      fail_without_write run_step publish_worker worker
      printf '%s\n' "$object" > "$STATE/reservation"
      run_step publish_worker worker
      if [[ $replay == fresh ]]; then grep -Fxq worker-commit "$STATE/effects"; else [[ ! -s $STATE/effects ]]; fi
      make_draft
      printf '%s\n' "$moved" > "$STATE/main"
      fail_without_write run_step publish_worker legion_finish
      printf '%s\n' "$source" > "$STATE/main"
      run_step publish_worker legion_finish
      printf '%s\n' "$moved" > "$STATE/main"
      fail_without_write run_step publish_worker worker_version
      printf '%s\n' "$source" > "$STATE/main"
      run_step publish_worker worker_version
      if [[ $replay == fresh ]]; then
        diff -u <(printf '%s\n' worker-commit legion-release alias-1.2.3) "$STATE/effects"
      else
        diff -u <(printf '%s\n' legion-release alias-1.2.3) "$STATE/effects"
      fi
      fail_without_write run_step publish_worker dist_held
      printf 'state=reserved image=%s release_then_version=1 malformed_distribution_only_refused=1\n' "$replay"
      origin=$(jq -cn --arg s "$source" --arg d "$raw_digest" '
        {run:"100",attempt:"1",source:$s,archive:{name:"legion-dist-100-1.tar",id:"21",digest:$d},
         inventory:{name:"legion-dist-100-1.txt",id:"22",digest:$d}}')
      valid_origin=$origin
      origin=$(jq -c '.archive.digest="malformed"' <<< "$valid_origin")
      fail_without_write run_step publish_worker dist_held
      origin=$(jq -c '.inventory.id=.archive.id' <<< "$valid_origin")
      fail_without_write run_step publish_worker dist_held
      origin=$valid_origin
      run_step publish_worker dist_held
      printf '%s\n' "$moved" > "$STATE/main"
      fail_without_write run_step publish_worker 'Publish the attested distribution version tag'
      printf '%s\n' "$source" > "$STATE/main"
      run_step publish_worker 'Publish the attested distribution version tag'
      grep -Fxq distribution "$STATE/effects"
      printf 'state=reserved image=%s moved_distribution_refused_then_current_release_succeeded=1\n' "$replay"
      origin='{}'
    fi
  done
done
new_case
state=reserved
new_plan
printf 'hard\n' > "$STATE/legion"
run_step publish source
grep -Fxq current=false "$STATE/output"
grep -Fxq proof_failed=true "$STATE/output"
grep -Fxq claude=true "$STATE/output"
fail_without_write run_step publish_worker worker_source
printf 'healthy\n' > "$STATE/legion"
run_step publish_worker worker_source
grep -Fxq current=true "$STATE/output"
[[ ! -s $STATE/effects ]]
printf 'hard Legion reservation failure withheld worker readiness while package sources stayed eligible\n'
new_case
freshness_result=failure
fail_without_write run_step publish source
[[ ! -s $STATE/output ]]
freshness_result=success
state=reserved
build_digest=malformed
new_plan
run_step publish validated
plan='{malformed'
fail_without_write run_step publish validated
[[ ! -s $STATE/effects ]]
printf 'malformed common plan and worker metadata refused before writes; healthy worker flows require a fresh Pi Dispatch check\n'

# The retry-selected artifact ID, rather than an unqualified artifact name,
# determines which bytes the real archive verification receives.
producer=$(dirname -- "$workflow")/release.yaml
yq -e -o=json 'explode(.) | .jobs.worker_image' "$producer" | jq -e '
  .outputs.artifact_id=="${{ steps.upload_worker.outputs.artifact-id }}" and
  any(.steps[]; .id=="upload_worker" and (.with.name|contains("format(\u0027worker-oci-{0}\u0027, github.run_attempt)")))' >/dev/null
yq -e '.jobs.publish_worker.steps[] | select(.id=="worker_archive").with."artifact-ids" == "${{ steps.worker_origin.outputs.id }}"' \
  "$workflow" >/dev/null
new_case
artifact_id=worker-oci
fail_without_write run_step publish_worker worker_origin
[[ ! -s $STATE/output ]]
artifact_id=27
run_step publish_worker worker_origin
printf 'id=27\n' | cmp - "$STATE/output"
mkdir "$STATE/artifacts"
printf '%s\n' "$digest" > "$STATE/artifacts/27"
printf 'sha256:%064d\n' 9 > "$STATE/artifacts/worker-oci"
selected=$(sed -n 's/^id=//p' "$STATE/output")
cp "$STATE/artifacts/$selected" "$STATE/temp/worker.oci.tar"
run_step publish_worker worker_layout
cp "$STATE/artifacts/worker-oci" "$STATE/artifacts/27"
cp "$STATE/artifacts/$selected" "$STATE/temp/worker.oci.tar"
fail_without_write run_step publish_worker worker_layout
printf 'PASS selected worker artifact ID 27 succeeded and its substituted archive digest was refused\n'

# Evaluate the actual job or step condition. Accept only the expression vocabulary
# used by these gates. Unknown tokens fail the fixture before evaluation.
condition_result() {
  local job=$1 step=$2 context=$3 document=${4:-$workflow} expression filter
  expression=$(JOB=$job yq -e -o=json 'explode(.) | .jobs[strenv(JOB)]' "$document" |
    jq -er --arg step "$step" 'if $step=="" then .if else .steps[] | select(.id==$step).if end')
  filter=$(jq -ner --arg text "$expression" '
    def token: "!cancelled\\(\\)|always\\(\\)|fromJSON\\((?:env|inputs|needs)(?:\\.[A-Za-z_][A-Za-z_0-9]*)+\\)|(?:steps|needs|env|inputs|github)(?:\\.[A-Za-z_][A-Za-z_0-9]*)+|(?:\\.[A-Za-z_][A-Za-z_0-9]*)+|\u0027[A-Za-z_0-9.-]+\u0027|&&|\\|\\||==|!=|[()]";
    ($text|sub("^\\$\\{\\{\\s*";"")|sub("\\s*\\}\\}$";"")) as $expr |
    if ($expr|gsub(token;"")|test("^\\s*$")|not) then error("unsupported release fixture condition") else
      [$expr|scan(token) |
        if .=="!cancelled()" then "(.cancelled | not)"
        elif .=="always()" then "true"
        elif .=="&&" then "and" elif .=="||" then "or"
        elif startswith("fromJSON(") then "(.\(.[9:-1]) | fromjson)"
        elif startswith("\u0027") then (.[1:-1]|@json)
        elif test("^(steps|needs|env|inputs|github)\\.") then "."+. else . end] | join(" ")
    end')
  jq -r "$filter" <<<"$context"
}

cat > "$repo/.github/scripts/release-package-notes.sh" <<'MOCK'
#!/usr/bin/env bash
[[ $* == 'verify codex-envoy' || $* == 'prepare codex-envoy' ||
   $* == 'verify claude-envoy' || $* == 'prepare claude-envoy' ||
   $* == 'verify pi-dispatch' || $* == 'prepare pi-dispatch' ]]
MOCK
cat > "$repo/.github/scripts/release-npm-package-exists.sh" <<'MOCK'
#!/usr/bin/env bash
[[ $* == @sjawhar/pi-dispatch ]] || exit 92
printf 'true\n'
MOCK
cat > "$repo/.github/scripts/release-publish-npm.sh" <<'MOCK'
#!/usr/bin/env bash
set -eu
[[ $# == 3 && $2 == 1.2.3 && -f $3 ]]
[[ $1 != "@sjawhar/$FAILED_NPM" ]] || exit 29
printf 'npm %s\n' "$1" >> "$STATE/effects"
MOCK
cat > "$repo/.github/scripts/release-create.sh" <<'MOCK'
#!/usr/bin/env bash
set -eu
case $1 in claude-envoy-v1.2.3|codex-envoy-v1.2.3|pi-dispatch-v1.2.3) ;; *) exit 92 ;; esac
printf 'release %s\n' "$1" >> "$STATE/effects"
MOCK
chmod 700 "$repo/.github/scripts/"release-{package-notes,npm-package-exists,publish-npm,create}.sh
build_digest=$digest
new_plan
for failed_npm in claude-envoy codex-envoy ''; do
  new_case
  for name in claude-envoy codex-envoy pi-dispatch; do
    mkdir -p "$STATE/temp/packages/$name-tarball"
    : > "$STATE/temp/packages/$name-tarball/sjawhar-$name-1.2.3.tgz"
  done
  expected=()
  claude=success codex=success
  if run_step publish_claude claude; then expected+=('npm @sjawhar/claude-envoy'); else claude=failure; fi
  if run_step publish codex; then expected+=('npm @sjawhar/codex-envoy' 'release codex-envoy-v1.2.3'); else codex=failure; fi
  [[ $claude == "$(if [[ $failed_npm == claude-envoy ]]; then echo failure; else echo success; fi)" ]]
  [[ $codex == "$(if [[ $failed_npm == codex-envoy ]]; then echo failure; else echo success; fi)" ]]
  context=$(jq -cn --arg claude "$claude" --arg codex "$codex" --arg plan "$plan" --arg builds "$builds" '
    def successful: {outcome:"success"};
    {cancelled:false,inputs:{builds:$builds},env:{LEGION_STATE:"reserved",PI_ENVOY_STATE:"reserved",
      PI_LEGION_STATE:"reserved",PI_DISPATCH_STATE:"reserved",CLAUDE_STATE:"reserved",PREVIOUS:"1.2.2",RELEASE_PACKAGE_PLAN:$plan},
     needs:{publish_dispatch:{result:"success",outputs:{published:"true"}},freshness:{result:"success"}},
     steps:{source:{outcome:"success",outputs:{current:"true",pi_envoy:"true",pi_legion:"true",pi_dispatch:"true",claude:"true"}},
      claude:{outcome:$claude},codex:{outcome:$codex},validated:successful,npm:successful,
      claude_package:successful,verified_pi_dispatch:successful,pi_envoy:successful,pi_legion:successful}}')
  published=$(condition_result publish_claude claude_release "$context")
  if [[ $failed_npm != claude-envoy ]]; then
    [[ $published == true ]]
    run_step publish_claude claude_release
    expected+=('release claude-envoy-v1.2.3')
    pair=success
  else
    [[ $published == false ]]
    pair=failure
  fi
  context=$(jq -c --arg pair "$pair" --arg published "$published" \
    '.needs.publish_claude={result:$pair,outputs:{published:$published}}' <<<"$context")
  [[ $(condition_result publish worker_ready "$context") == "$published" ]]
  [[ $(condition_result publish_dispatch pi_dispatch "$context") == true ]]
  run_step publish_dispatch pi_dispatch
  expected+=('npm @sjawhar/pi-dispatch' 'release pi-dispatch-v1.2.3')
  printf '%s\n' "${expected[@]}" | cmp - "$STATE/effects"
  printf 'PASS npm failure=%s Claude release and worker ready=%s; independent Pi Dispatch published\n' "${failed_npm:-none}" "$published"
done

rollback=$(jq -c '
  {cancelled:false,github:{event_name:"workflow_dispatch"},needs:.} |
  .needs.image_source.result="success" | .needs.worker_image_test.result="success" |
  .needs.worker_repair_check={result:"success",outputs:{missing:"true"}} |
  .needs.plan_and_reserve.outputs += {legion_state:"reserved",worker_any_reserved:"true"}' <<<"$builds")
manual_name=$(yq -e -o=json 'explode(.) | .jobs.worker_image_test.steps' "$producer" | jq -er '
  .[] | select(.id=="upload_worker") | .with.name |
  select(.=="${{ github.event_name == \u0027push\u0027 && format(\u0027worker-oci-{0}\u0027, github.run_attempt) || \u0027worker-oci\u0027 }}") |
  capture(" \\|\\| \u0027(?<name>[a-z0-9-]+)\u0027").name')
manual_upload() {
  local context=$1 admission
  admission=$(condition_result worker_image_test '' "$context" "$producer")
  case $admission in
    true) printf '%s\n' "$manual_name" ;;
    false) ;;
    *) return 1 ;;
  esac
}
manual_upload "$rollback" > "$STATE/manual-allowed"
printf 'worker-oci\n' | cmp - "$STATE/manual-allowed"
[[ $(condition_result dist_build '' "$rollback" "$producer") == true ]]
refused=$(jq -c '.needs.daemon_rollback.result="failure"' <<<"$rollback")
manual_upload "$refused" > "$STATE/manual-refused"
[[ ! -s $STATE/manual-refused ]]
[[ $(condition_result dist_build '' "$refused" "$producer") == false ]]

# Pass the actual root dependencies through the bound reusable-workflow input.
publish_needs=$(yq -e -o=json '.jobs.publish' "$producer" | jq -ce '
  select(.with.builds=="${{ toJSON(needs) }}") | .needs')
publisher_context() {
  jq -c --argjson caller "$1" --argjson jobs "$publish_needs" '
    .inputs.builds=([$jobs[] as $name | {key:$name,value:$caller.needs[$name]}] | from_entries | tojson)' <<<"$context"
}

push=$(jq -c '.github.event_name="push"' <<<"$rollback")
[[ $(condition_result dist_build '' "$push" "$producer") == true ]]
[[ $(condition_result publish worker_ready "$(publisher_context "$push")") == true ]]
refused=$(jq -c '.needs.daemon_rollback.result="failure"' <<<"$push")
[[ $(condition_result worker_image '' "$refused" "$producer") == true ]]
[[ $(condition_result publish '' "$refused" "$producer") == true ]]
[[ $(condition_result dist_build '' "$refused" "$producer") == false ]]
ready=$(condition_result publish worker_ready "$(publisher_context "$refused")")
if [[ $ready != false ]]; then
  printf 'Failed rollback must withhold worker readiness; got %s\n' "$ready" >&2
  exit 1
fi
yq -e '.jobs.publish.outputs.worker == "${{ steps.worker_ready.outputs.ready }}"' "$workflow" >/dev/null
signing=$(jq -cn '{cancelled:false,needs:{publish:{result:"success",outputs:{worker:"true"}}}}')
[[ $(condition_result publish_worker '' "$signing") == true ]]
signing=$(jq -c --arg ready "$ready" '.needs.publish.outputs.worker=(if $ready=="true" then $ready else "" end)' <<<"$signing")
[[ $(condition_result publish_worker '' "$signing") == false ]]

repair=$(jq -c '.needs.plan_and_reserve.outputs |=
  (.worker_any_reserved="false" | .legion_state="skipped" | .plan|=(fromjson|.legion.state="skipped"|tojson))' <<<"$push")
[[ $(condition_result publish '' "$repair" "$producer") == true ]]
refused=$(jq -c '.needs.daemon_rollback.result="failure"' <<<"$repair")
[[ $(condition_result publish '' "$refused" "$producer") == false ]]
printf 'PASS manual rollback refusal withheld worker upload; push rollback refusal withheld distribution, signer admission and automatic repair\n'
