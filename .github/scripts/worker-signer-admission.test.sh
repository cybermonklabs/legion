#!/usr/bin/env bash
set -euo pipefail
mode=${1:-admission}
[[ $mode == admission || $mode == scan ]]
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/worker-signer-admission.XXXXXXXX")
cd "$work"
mkdir -p bin .github/scripts assets
cp "$scripts"/{release-create,release-current-source,release-registry-image,release-worker-tip}.sh .github/scripts/
cp "$scripts/release-worker-draft.sh" .github/scripts/release-worker-draft-guard.sh
cat > .github/scripts/release-worker-draft.sh <<'SH'
#!/bin/bash
set -eu
if [[ $1 == guard-unpublished ]]; then
  exec "$(dirname "$0")/release-worker-draft-guard.sh" "$@"
fi
[[ $1 == begin && $2 == legion-v1.2.3 && -s $3 && ! -e fixture-draft ]]
touch fixture-draft
echo draft >> effects
echo draft_id=441
SH
chmod +x .github/scripts/release-worker-draft.sh
printf 'fixture\n' > assets/legion-linux-amd64.tar.gz
yq -o=json 'explode(.) | .jobs.publish_worker.steps' "$scripts/../workflows/worker-image.yaml" > steps.json

git init -q -b main
git config user.name Fixture
git config user.email fixture@example.invalid
git remote add origin .
if [[ $mode == scan ]]; then
  mkdir -p packages/daemon/docker
  printf 'FROM scratch\nENV WORKER_FIXTURE=original\n' > packages/daemon/docker/worker.Dockerfile
  git add packages/daemon/docker/worker.Dockerfile
fi
git commit -qm base --allow-empty
prior=$(git rev-parse HEAD)
git commit -qm intermediate --allow-empty
intermediate=$(git rev-parse HEAD)
git commit -qm reservation --allow-empty
source=$(git rev-parse HEAD)
tag=legion-v1.2.3
ref=refs/tags/$tag
digest=sha256:$(printf '8%.0s' {1..64})
cat > bin/gh <<'SH'
#!/bin/bash
set -eu
case "$*" in
  'api repos/example/project/releases/tags/legion-v1.2.3'*)
    if [[ -n ${SCAN_CHANGE:-} && $# == 2 ]]; then
      echo release >> scans
        case $SCAN_CHANGE in
          worker) git update-ref refs/heads/main "$MERGE" "$ORIGINAL" ;;
          same-commit) touch visible/legion-v1.2.1 ;;
          intermediate-public) touch visible/legion-v1.2.2 ;;
          higher-public) touch visible/legion-v1.2.4 ;;
        esac
    fi
    printf 'gh: Not Found (HTTP 404)\n' >&2; exit 1 ;;
  'api repos/example/project/releases/tags/legion-v1.2.'[0124]' --jq '*)
    version=${2##*/}
    if [[ -f visible/$version ]]; then echo public
    else printf 'gh: Not Found (HTTP 404)\n' >&2; exit 1; fi ;;
  'api repos/example/project')
    if [[ $VIEW == limited ]]; then push=false; else push=true; fi
    printf '{"full_name":"example/project","permissions":{"push":%s}}\n' "$push" ;;
  'api --paginate --slurp repos/example/project/releases?per_page=100')
    case $VIEW in
      hidden-draft) echo '[[{"id":12,"tag_name":"legion-v1.2.3","draft":true,"prerelease":false}]]' ;;
      incomplete) echo '[[]]'; exit 1 ;;
      malformed) echo '[]' ;;
      advance-main) git update-ref refs/heads/main "$MERGE" "$ORIGINAL"; echo '[[]]' ;;
      *)
        if [[ -f fixture-draft ]]; then
          echo '[[{"id":441,"tag_name":"legion-v1.2.3","draft":true,"prerelease":false}]]'
        else echo '[[]]'; fi ;;
    esac ;;
  'release create legion-v1.2.3 '*) printf 'release\n' >> effects ;;
  *) printf 'Unexpected offline gh call: %s\n' "$*" >&2; exit 65 ;;
esac
SH
cat > bin/skopeo <<'SH'
#!/bin/bash
set -eu
[[ $1 == copy && $* == *':sha-'* ]]
printf 'commit-tag\n' >> effects
SH
chmod +x bin/*
environment=(PATH="$work/bin:$PATH" GIT_ALLOW_PROTOCOL=file GH_TOKEN=fixture-writer GITHUB_WORKSPACE="$work" RUNNER_TEMP="$work"
  GITHUB_OUTPUT="$work/output" GITHUB_REPOSITORY=example/project GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$source"
  CHECKED_TIP="$source" WORKER_RELEASE_KEY="$source" LEGION=1.2.3 LEGION_STATE=reserved PREVIOUS=0.0.0
  PLAN="$(jq -cn --arg source "$source" '{legion:{tag_object:$source}}')"
  WORKER_IMAGE=ghcr.io/example/project-worker WORKER_DIGEST="$digest" RELEASE_DIGEST="$digest" HELD_DIGEST='')
body() { jq -er --arg id "$1" '.[] | select(.id == $id) | .run' steps.json; }
execute() { local program=$1; shift; env "${environment[@]}" "$@" bash -eo pipefail -c "$program"; }
execute "$(body legion_draft_body)" HAS_NOTES=false GITHUB_OUTPUT="$work/prepared-output"
body_digest=$(sed -n 's/^digest=//p' "$work/prepared-output")
[[ $body_digest =~ ^[0-9a-f]{64}$ ]]
status=0
if [[ $mode == scan ]]; then
  mkdir visible
  git tag legion-v1.2.0 "$prior"
  git tag legion-v1.2.1 "$prior"
  git tag legion-v1.2.2 "$intermediate"
  git tag legion-v1.2.4 "$source"
  touch visible/legion-v1.2.0
  boundary_plan=$(jq -cn --arg raw "$source" --arg baseline "$prior" \
    '{legion:{tag_object:$raw,notice_baseline:$baseline,version:"1.2.3",previous:"1.2.0",state:"reserved"},
      pi_envoy:{},pi_legion:{},claude_envoy:{}}')
  alias_condition=$(jq -er '.[] | select(.id == "worker_version") | .if' steps.json)
  job_env=$(yq -o=json 'explode(.) | .jobs.publish_worker.env' "$scripts/../workflows/worker-image.yaml")
  step_env=$(jq -cer '.[] | select(.id == "legion_release") | .env' steps.json)
  release_body=$(body legion_release)
  printf 'test archive member\n' > fixture-member
  tar -czf assets/legion-linux-amd64.tar.gz fixture-member
  git switch -qc worker-change
  printf 'FROM scratch\nENV WORKER_FIXTURE=updated\n' > packages/daemon/docker/worker.Dockerfile
  git add packages/daemon/docker/worker.Dockerfile
  git commit -qm 'change the worker Dockerfile'
  worker_change=$(git rev-parse HEAD)
  git switch -q main
  merge=$(git commit-tree "$worker_change^{tree}" -p "$source" -p "$worker_change" -m 'merge changed worker')
  [[ $(git diff --name-only "$source" "$merge") == packages/daemon/docker/worker.Dockerfile ]]
  for change in same worker same-commit intermediate-public higher-public missing-raw missing-key missing-plan; do
    git update-ref refs/heads/main "$source"
    git update-ref "$ref" "$source"
    rm -f visible/legion-v1.2.1 visible/legion-v1.2.2 visible/legion-v1.2.4
    rm -f fixture-draft
    : > output
    : > draft-output
    : > effects
    : > scans
    execute "$(body worker_source)" VIEW=absent PLAN="$boundary_plan" PREVIOUS=1.2.0 > stdout 2> stderr
    captured=$(sed -n 's/^tag_object=//p' output)
    [[ $captured == "$source" ]]
    grep -qx 'release_state=missing' output
    rc=0
    missing=
    case $change in
      missing-raw) missing=WORKER_TAG_OBJECT ;;
      missing-key) missing=WORKER_RELEASE_KEY ;;
      missing-plan) missing=PLAN ;;
    esac
    worker_outputs=$(jq -Rn '[inputs | capture("^(?<key>[^=]+)=(?<value>.*)$")] | from_entries' < output)
    release_env=$(jq -cn --argjson job "$job_env" --argjson step "$step_env" --arg missing "$missing" \
      --arg plan "$boundary_plan" --arg source "$source" --argjson worker "$worker_outputs" --arg digest "$digest" \
      --arg body_digest "$body_digest" '
        {job:$job,step:($step | del(.[$missing])),context:{
          github:{token:"fixture-writer"},
          inputs:{builds:({plan_and_reserve:{outputs:{plan:$plan}},
            worker_image:{outputs:{image:"ghcr.io/example/project-worker",digest:$digest}}} | tojson)},
          needs:{publish:{outputs:{worker:"true",worker_tip:$source,worker_release_key:$source}}},
          steps:{worker_source:{outputs:$worker},worker:{outputs:{digest:$digest}},
            legion_draft_body:{outputs:{digest:$body_digest}}}}}
      ' | bun --no-install "$scripts/worker-bindings.mjs" --project-env)
    mapfile -d '' -t release_inputs < <(jq -j 'to_entries[] | "\(.key)=\(.value)\u0000"' <<< "$release_env")
    env -i PATH="$work/bin:$PATH" GIT_ALLOW_PROTOCOL=file GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
      GITHUB_WORKSPACE="$work" RUNNER_TEMP="$work" TMPDIR="$work" GITHUB_REPOSITORY=example/project \
      GITHUB_OUTPUT="$work/draft-output" \
      GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$source" VIEW=absent SCAN_CHANGE="$change" \
      MERGE="$merge" ORIGINAL="$source" \
      "${release_inputs[@]}" \
      bash -eo pipefail -c "$release_body" > stdout 2> stderr || rc=$?
    if [[ -n $missing ]]; then
      [[ ! -s scans ]] && grep -Fq "$missing:" stderr || status=1
    else
      [[ $(<scans) == release ]]
    fi
    observed=$(git rev-parse refs/heads/main)
    [[ $(git rev-parse "$ref") == "$captured" && $(git rev-parse "$ref^{commit}") == "$source" ]]
    own_state=$(execute '.github/scripts/release-current-source.sh --legion-release-state legion-v1.2.3 --draft-id' VIEW=absent)
    case $change in
      same-commit) [[ -f visible/legion-v1.2.1 && $(git rev-parse refs/tags/legion-v1.2.1) == "$prior" ]] ;;
      intermediate-public) [[ -f visible/legion-v1.2.2 && $(git rev-parse refs/tags/legion-v1.2.2) == "$intermediate" ]] ;;
      higher-public) [[ -f visible/legion-v1.2.4 && $(git rev-parse refs/tags/legion-v1.2.4) == "$source" ]] ;;
    esac
    if [[ $change != worker ]]; then
      after_scan=$(execute '.github/scripts/release-current-source.sh legion-v --tag legion-v1.2.3 \
        --tag-object "$RAW" --worker-release-key "$WORKER_RELEASE_KEY" --worker-notice-baseline 1.2.0 "$BASELINE"' \
        RAW="$captured" BASELINE="$prior" VIEW=absent 2> check-err)
      case $change in
        same|same-commit) [[ $after_scan == current=true ]] ;;
        intermediate-public|higher-public) [[ $after_scan == current=false ]] ;;
      esac
    fi
    release_outcome=failure
    if [[ $rc == 0 ]]; then release_outcome=success; fi
    alias_ready=$(jq -cn --arg condition "$alias_condition" --arg outcome "$release_outcome" --argjson worker "$worker_outputs" '
      {cancelled:false,conditions:{alias:$condition},context:{steps:{
        source:{outcome:"success",outputs:{current:"true"}},
        worker_source:{outcome:"success",outputs:$worker},
        legion_release:{outcome:$outcome},legion_finish:{outcome:"skipped"}}}}
      ' | bun --no-install "$scripts/worker-bindings.mjs" --evaluate | jq -er '.alias | tostring')
    printf 'scan=%s tip=%s tag_object=%s own_state=%s exit=%s effects=%s alias_eligible=%s\n' \
      "$change" "$observed" "$captured" "$own_state" "$rc" "$(paste -sd, effects)" "$alias_ready"
    case $change in
      same|same-commit)
        [[ $observed == "$source" && $rc == 0 && $own_state == draft:441 &&
           $(<draft-output) == draft_id=441 && $(<effects) == draft && $alias_ready == false ]] || status=1 ;;
      worker)
        [[ $observed == "$merge" && $rc == 1 && $own_state == missing &&
           ! -s draft-output && ! -s effects && $alias_ready == false ]] || status=1 ;;
      intermediate-public|higher-public|missing-raw|missing-key|missing-plan)
        [[ $observed == "$source" && $rc == 1 && $own_state == missing &&
           ! -s draft-output && ! -s effects && $alias_ready == false ]] || status=1 ;;
    esac
  done
  rm -f visible/legion-v1.2.1 visible/legion-v1.2.2 visible/legion-v1.2.4
  rm -f fixture-draft
  for guard in worker_attest_source worker legion_attest_source worker_release_attest_source; do
    git update-ref refs/heads/main "$source"
    : > effects
    rc=0
    execute "$(body "$guard")" WORKER_TAG_OBJECT="$source" VIEW=advance-main MERGE="$merge" ORIGINAL="$source" \
      > stdout 2> stderr || rc=$?
    [[ $(git rev-parse refs/heads/main) == "$merge" ]]
    printf 'release-list=%s exit=%s effects=%s\n' "$guard" "$rc" "$(paste -sd, effects)"
    [[ $rc == 1 && ! -s effects ]] || status=1
  done
  exit "$status"
fi
git tag -am 'exact release reservation' "$tag" "$source"
raw=$(git rev-parse "$ref")
[[ $raw != "$source" && $(git rev-parse "$ref^{commit}") == "$source" ]]
direct_plan=$(jq -cn --arg raw "$raw" '{legion:{tag_object:$raw,notice_baseline:"initial"}}')
direct_create='.github/scripts/release-create.sh legion-v1.2.3 /dev/null assets/*'
for view in absent hidden-draft limited incomplete malformed; do
  git update-ref "$ref" "$raw"
  : > output
  : > effects
  rc=0
  execute "$(body worker_source)" VIEW="$view" PLAN="$direct_plan" > stdout 2> stderr || rc=$?
  state=$(sed -n 's/^release_state=//p' output)
  printf 'visibility=%s admission=%s release_state=%s\n' "$view" "$rc" "${state:-none}"
  if [[ $view == absent ]]; then
    [[ $rc == 0 && $state == missing ]] || status=1
    grep -Fxq "tag_object=$raw" output || status=1
  elif [[ $rc != 1 || -n $state ]]; then
    status=1
  fi
  rc=0
  execute "$direct_create" VIEW="$view" PLAN="$direct_plan" WORKER_TAG_OBJECT="$raw" > stdout 2> stderr || rc=$?
  printf 'visibility=%s modern-direct-create=%s effects=%s\n' "$view" "$rc" "$(paste -sd, effects)"
  if [[ $view == absent ]]; then
    [[ $rc == 0 && $(<effects) == release ]] || status=1
  elif [[ $rc != 1 || -s effects ]]; then
    status=1
  fi
done
for control in key-without-raw legacy; do
  : > effects
  rc=0
  case $control in
    key-without-raw) clear='unset WORKER_TAG_OBJECT' ;;
    legacy) clear='unset WORKER_RELEASE_KEY WORKER_TAG_OBJECT' ;;
  esac
  execute "$clear && $direct_create" VIEW=absent PLAN="$direct_plan" > stdout 2> stderr || rc=$?
  printf 'direct-create=%s exit=%s effects=%s\n' "$control" "$rc" "$(paste -sd, effects)"
  case $control in
    key-without-raw)
      [[ $rc == 1 && ! -s effects ]] && grep -Fq 'worker reservation object' stderr || status=1 ;;
    legacy) [[ $rc == 0 && $(<effects) == release ]] || status=1 ;;
  esac
done
for guard in worker_attest_source worker legion_attest_source worker_release_attest_source legion_release; do
  for mutation in unchanged peeled raw removed; do
    git update-ref "$ref" "$source"
    : > output
    : > effects
    rm -f fixture-draft
    execute "$(body worker_source)" VIEW=absent > stdout 2> stderr
    captured=$(sed -n 's/^tag_object=//p' output)
    case $mutation in
      peeled) git update-ref "$ref" "$prior" ;;
      raw) git tag -af -m 'different tag object on same source' "$tag" "$source" >/dev/null ;;
      removed) git update-ref -d "$ref" ;;
    esac
    rc=0
    execute "$(body "$guard")" TAG_OBJECT="$captured" WORKER_TAG_OBJECT="$captured" BODY_DIGEST="$body_digest" VIEW=absent \
      > stdout 2> stderr || rc=$?
    printf 'guard=%s mutation=%s exit=%s effects=%s\n' "$guard" "$mutation" "$rc" "$(paste -sd, effects)"
    if [[ $mutation == unchanged ]]; then
      [[ $rc == 0 ]] || status=1
    elif [[ $rc != 1 || -s effects ]]; then
      status=1
    fi
  done
done
exit "$status"
