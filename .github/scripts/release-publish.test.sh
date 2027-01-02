#!/usr/bin/env bash
set -euo pipefail

part=${1:-all}
[[ $# -le 1 && $part =~ ^(all|reservation|publication|listener-result|plugin-source|plugin-writes)$ ]] || {
  echo 'usage: release-publish.test.sh [reservation|publication|listener-result|plugin-source|plugin-writes]' >&2
  exit 2
}
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
real_git=$(command -v git)
export REAL_GIT="$real_git"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/package" "$work/held" "$work/changed" "$work/releases"
printf '{"name":"example","version":"1.2.3"}\n' > "$work/package/package.json"
tar -czf "$work/example.tgz" -C "$work" package
printf 'Both unreleased fragments\n' > "$work/notes"
printf 'new archive\n' > "$work/package/provider"
tar -czf "$work/new.tar.gz" -C "$work" package
printf 'published bytes\n' > "$work/package/provider"
tar -czf "$work/held/old.tar.gz" -C "$work" package
printf 'different rebuilt bytes\n' > "$work/package/provider"
tar -czf "$work/old.tar.gz" -C "$work" package
cp "$work/old.tar.gz" "$work/changed/new.tar.gz"
old_sha=$(sha256sum < "$work/held/old.tar.gz")
new_sha=$(sha256sum < "$work/new.tar.gz")
printf '%s  old.tar.gz\n%s  new.tar.gz\n' "${old_sha%% *}" "${new_sha%% *}" > "$work/held/SHA256SUMS"

origin=$work/origin.git checkout=$work/checkout
git init -q -b main "$checkout"
git -C "$checkout" config user.name 'Release fixture'
git -C "$checkout" config user.email fixture@example.invalid
mkdir -p "$checkout/.github/workflows"
if [[ $part =~ ^(all|reservation|plugin-source|plugin-writes)$ ]]; then
  cp "$script_dir/../release-version-args.json" "$checkout/.github/"
fi
commit() {
  printf '%s\n' "$1" > "$checkout/.github/workflows/release.yaml"
  printf '%s\n' "$2" > "$checkout/source"
  git -C "$checkout" add -A
  git -C "$checkout" commit -q -m "$2"
  git -C "$checkout" rev-parse HEAD
}
workflow='name: Release'
if [[ $part =~ ^(all|reservation|plugin-source|plugin-writes)$ ]]; then
  workflow=$(<"$script_dir/../workflows/release.yaml")
fi
other=$(commit "$workflow" 'an earlier source')
sha=$(commit "$workflow" 'the release source')
unrelated=$(commit "$workflow" 'a later source')
drifted=$(commit 'name: Release again' 'a later workflow')
if [[ $part == plugin-writes ]]; then
  git -C "$checkout" checkout -q --detach "$unrelated"
  jq 'del(.legion_envoy)' "$checkout/.github/release-version-args.json" > "$work/malformed.json"
  cp "$work/malformed.json" "$checkout/.github/release-version-args.json"
  git -C "$checkout" add .github/release-version-args.json
  git -C "$checkout" commit -qm 'Descendant missing the Listener profile'
  bad_shared=$(git -C "$checkout" rev-parse HEAD)
  [[ $(git -C "$checkout" rev-parse "$bad_shared^") == "$unrelated" ]]
  [[ $(git -C "$checkout" diff --name-only "$unrelated" "$bad_shared") == .github/release-version-args.json ]]
  git -C "$checkout" tag fixture-malformed-shared "$bad_shared"
  git -C "$checkout" checkout -q main
fi
git -C "$checkout" tag -a annotated-source -m source "$sha"
git -C "$checkout" tag -a annotated-other -m other "$other"
annotated=$(git -C "$checkout" rev-parse annotated-source)
annotated_other=$(git -C "$checkout" rev-parse annotated-other)
git clone -q --bare "$checkout" "$origin"
git -C "$checkout" remote add origin "$origin"

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CALLS"
origin() { git -C "$ORIGIN" "$@"; }
refuse() { printf 'gh: %s\n' "$1" >&2; exit 1; }
drifts() {
  [ "$(origin rev-parse "$1:.github/workflows")" != "$(origin rev-parse refs/heads/main:.github/workflows)" ]
}
[ -n "$GH_TOKEN" ] || refuse 'Bad credentials (HTTP 401)'
if [ -n "${FAULT:-}" ] && [[ "$*" == $FAULT ]]; then
  if [ -n "${FAULT_ERROR:-}" ]; then printf '%s\n' "$FAULT_ERROR" >&2; exit 1; fi
  printf '%s\n' "$FAULT_BODY"
  exit
fi
if [[ $1 == api && $2 == repos/example/project/releases/assets/731 ]]; then
  [[ $# == 4 && $3 == -H && $4 == 'Accept: application/octet-stream' ]] || exit 2
  files=("$RELEASES"/*/*.tgz)
  [[ ${#files[@]} == 1 && -f ${files[0]} ]] || exit 2
  if [[ -n ${RETAG_ON_DOWNLOAD:-} ]]; then origin update-ref "${RETAG_ON_DOWNLOAD%%:*}" "${RETAG_ON_DOWNLOAD#*:}"; fi
  case ${ASSET_FAULT:-} in
    unreadable) refuse 'Service Unavailable (HTTP 503)' ;;
    changed) printf 'different bytes' ;;
    *)
      cat "${files[0]}" || exit 2
      if [[ -n ${AFTER_DOWNLOAD:-} ]]; then echo 'membership bytes' >> "$SCAN_CALLS"; fi ;;
  esac
  exit
fi
if [[ $1 == api && $2 == --paginate ]]; then
  [[ $# == 4 && $3 == --slurp && $4 == 'repos/example/project/releases?per_page=100' ]] || exit 2
  for directory in "$RELEASES"/*/; do
    [[ -d $directory ]] || continue
    tag=${directory%/}
    tag=${tag##*/}
    draft=false prerelease=false
    [ ! -e "$RELEASES/$tag.draft" ] || draft=true
    [ ! -e "$RELEASES/$tag.prerelease" ] || prerelease=true
    printf '%s\t%s\t%s\n' "$tag" "$draft" "$prerelease"
  done | jq -Rn '
    [inputs | split("\t") | {tag_name:.[0], draft:(.[1] | fromjson), prerelease:(.[2] | fromjson)}]
    | to_entries | map(.value + {id:(.key + 1)}) as $releases
    | if ($releases | length) == 0 then [[]]
      else [range(0; ($releases | length); 100) as $start | $releases[$start:($start + 100)]] end'
  exit
fi
if [[ $1 == api && $2 == --method && $3 == GET ]]; then
  case "$*" in
  esac
fi
method=GET requested='' jq_expr=''
declare -A field=()
if [ "$1" = api ]; then
  for ((i = 3; i < $#; i += 2)); do
    value=$((i + 1))
    value=${!value}
    case ${!i} in
      --method) requested=$value ;;
      -f) field[${value%%=*}]=${value#*=}; method=POST ;;
      --jq) jq_expr=$value ;;
      *) exit 2 ;;
    esac
  done
fi
method=${requested:-$method}
case "$1 $2" in
  'api repos/example/project')
    [[ $# == 2 ]] || exit 2
    printf '{"full_name":"example/project","permissions":{"push":true}}\n' ;;
  'api repos/example/project/git/refs')
    ref=${field[ref]} source=${field[sha]}
    [[ $method == POST && $ref == refs/tags/* ]] || exit 2
    origin cat-file -e "$source^{commit}" 2>/dev/null || refuse 'Object does not exist (HTTP 422)'
    [ -z "${RACE:-}" ] || origin update-ref "$ref" "$RACE"
    if origin show-ref --verify --quiet "$ref"; then refuse 'Reference already exists (HTTP 422)'; fi
    if drifts "$source"; then refuse 'Resource not accessible by integration (HTTP 403)'; fi
    case ${CREATED:-} in
      absent) ;;
      moved) origin update-ref "$ref" "$OTHER" ;;
      *) origin update-ref "$ref" "$source" ;;
    esac
    printf 'tag %s %s\n' "${ref#refs/tags/}" "$source" >> "$EFFECTS"
    [ "${CREATED:-}" != unreadable ] || mv "$ORIGIN" "$ORIGIN.away"
    case ${CREATED:-} in
      invalid-json) printf '{'; exit 0 ;;
      wrong-ref) ref=refs/tags/another ;;
      wrong-type) printf '{"ref":"%s","object":{"type":"tag","sha":"%s"}}\n' "$ref" "$source"; exit 0 ;;
      wrong-sha) source=$OTHER ;;
    esac
    printf '{"ref":"%s","object":{"type":"commit","sha":"%s"}}\n' "$ref" "$source" ;;
  'api repos/example/project/git/ref/heads/main')
    [ "$method" = GET ] || exit 2
    printf '{"ref":"refs/heads/main","object":{"type":"commit","sha":"%s"}}\n' "$(origin rev-parse refs/heads/main)" ;;
  'api repos/example/project/contents/.github')
    [ "$method" = GET ] || exit 2
    origin cat-file -e "${field[ref]}:.github" 2>/dev/null || refuse 'No commit found for the ref (HTTP 404)'
    origin ls-tree "${field[ref]}:.github" | jq -Rn '[inputs
      | capture("^[0-9]+ (?<type>[a-z]+) (?<sha>[0-9a-f]+)\\t(?<name>.+)$")
      | {name, path: (".github/" + .name), sha, type: (if .type == "tree" then "dir" else "file" end)}]' ;;
  'api repos/example/project/releases/tags/'*)
    tag=${2##*/}
    [ -z "${VANISH:-}" ] || origin update-ref -d "refs/tags/$tag"
      if [[ -z $jq_expr && ! -d "$RELEASES/$tag" ]]; then
        echo release >> "$SCAN_CALLS"
      if [[ -n ${RETAG_DURING_LOOKUP:-} ]]; then
        git -C "$ORIGIN" update-ref "${RETAG_DURING_LOOKUP%%:*}" "${RETAG_DURING_LOOKUP#*:}"
        printf 'scan retag %s\n' "$RETAG_DURING_LOOKUP" >> "$SCAN_CALLS"
      fi
      if [[ -n ${ADVANCE_SHARED_DURING_LOOKUP:-} ]]; then
        git -C "$ORIGIN" update-ref refs/heads/main "$ADVANCE_SHARED_DURING_LOOKUP"
        printf 'scan shared %s\n' "$ADVANCE_SHARED_DURING_LOOKUP" >> "$SCAN_CALLS"
      fi
      if [[ -n ${ADVANCE_DURING_LOOKUP:-} ]]; then
        git -C "$ORIGIN" update-ref refs/heads/main "$ADVANCE_DURING_LOOKUP" "$CHECKED_TIP"
      fi
      fi
    [ -d "$RELEASES/$tag" ] || refuse 'Not Found (HTTP 404)'
    draft=${DRAFT:-false} prerelease=${PRERELEASE:-false}
    [ ! -e "$RELEASES/$tag.draft" ] || draft=true
    [ ! -e "$RELEASES/$tag.prerelease" ] || prerelease=true
    body=$((cd "$RELEASES/$tag" && ls -A) |
      jq -Rn --arg tag "$tag" --argjson draft "$draft" --argjson prerelease "$prerelease" \
        '{tag_name: $tag, draft: $draft, prerelease: $prerelease, assets: [inputs | {name: .}]}')
    if [[ $tag == pi-*-v* || $tag == claude-envoy-v* || $tag == codex-envoy-v* ]]; then
      after=''
      if [[ -n ${AFTER_DOWNLOAD:-} ]]; then
        if grep -Fxq 'membership bytes' "$SCAN_CALLS"; then
          after=$AFTER_DOWNLOAD
          printf 'membership after %s\n' "$after" >> "$SCAN_CALLS"
          if [[ $after == unavailable ]]; then refuse 'Service Unavailable (HTTP 503)'; fi
        else
          echo 'membership before' >> "$SCAN_CALLS"
        fi
      fi
      body=$(jq -c --arg fault "${ASSET_FAULT:-}" --arg sum "${PACKAGE_DIGEST:-}" --arg after "$after" '
        .id=41 | .assets |= map(. + {id:731,state:"uploaded"}) |
        if $fault == "declared" then .assets[0].digest=("sha256:" + $sum) else . end |
        if $fault == "duplicate" then .assets += .assets
        elif $fault == "other-tag" then .tag_name="pi-dispatch-v9.9.9"
        elif $fault == "partial" then .assets[0].state="starter"
        elif $fault == "missing-id" then del(.assets[0].id)
        elif $fault == "other-digest" then .assets[0].digest=("sha256:" + ("0"*64))
        elif $after == "replaced" then .assets[0].id=732
        elif $after == "removed" then .assets=[]
        elif $after == "renamed" then .assets[0].name="another.tgz"
        elif $after == "unfinished" then .assets[0].state="starter"
        elif $after == "new-release" then .id=42
        elif $after == "missing-release-id" then del(.id)
        elif $after == "wrong-digest" then .assets[0].digest=("sha256:" + ("0"*64))
        elif $after == "duplicate-name" then .assets += [.assets[0] + {id:732}]
        elif $after == "duplicate-id" then .assets += [.assets[0] + {name:"another.tgz"}]
        elif $after == "draft" then .draft=true
        elif $after == "retagged" then .tag_name="pi-dispatch-v9.9.9"
        else . end' <<< "$body")
    fi
    if [ -n "$jq_expr" ]; then jq -r "$jq_expr" <<< "$body"; else printf '%s\n' "$body"; fi ;;
  'release download')
    mkdir -p "$7"
    for ((i = 9; i <= $#; i += 2)); do cp "$RELEASES/$5/${!i}" "$7/" || exit 2; done ;;
  'release upload')
    for asset in "${@:6}"; do
      [ ! -e "$RELEASES/$5/${asset##*/}" ] || refuse 'asset under the same name already exists'
    done
    for asset in "${@:6}"; do
      cp "$asset" "$RELEASES/$5/" || exit 2
      printf 'upload %s %s\n' "$5" "${asset##*/}" >> "$EFFECTS"
    done ;;
  'release create')
    tag=$3 target=${PLANTED_TARGET:-} verify=false notes='' assets=()
    shift 3
    while [ "$#" -gt 0 ]; do
      case $1 in
        --verify-tag) verify=true; shift ;;
        --target) target=$2; shift 2 ;;
        --notes-file) notes=$2; shift 2 ;;
        --repo | --title) shift 2 ;;
        -*) exit 2 ;;
        *) assets+=("$1"); shift ;;
      esac
    done
    if [ -n "$target" ] && drifts "$target"; then refuse 'Resource not accessible by integration (HTTP 403)'; fi
    if ! origin show-ref --verify --quiet "refs/tags/$tag"; then
      if $verify; then refuse 'the tag does not exist, aborting due to --verify-tag'; fi
      origin update-ref "refs/tags/$tag" "${target:-refs/heads/main}"
    fi
    mkdir "$RELEASES/$tag" || refuse 'Release.tag_name already exists (HTTP 422)'
    if [[ ${LOSE_PACKAGE_RESPONSE:-} == true ]]; then
      : > "$RELEASES/$tag.draft"
      printf 'draft %s\n' "$tag" >> "$EFFECTS"
      refuse 'Lost response (HTTP 500)'
    fi
    cp "${assets[@]}" "$RELEASES/$tag/" && cp "$notes" "$RELEASES/$tag.notes" || exit 2
    printf 'release %s %s\n' "$tag" "$(origin rev-parse "refs/tags/$tag^{commit}")" >> "$EFFECTS" ;;
  *) exit 2 ;;
esac
SH
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CALLS"
case "$1 $2" in
  'view --json')
    if [[ $4 == @sjawhar/pi-dispatch && $5 == name && ${PI_DISPATCH_EXISTS:-} == true ]]; then
      printf '"%s"\n' "$4"
      exit 0
    fi
    if [[ -n ${RETAG_ON_NPM_VIEW:-} ]]; then
      git -C "$ORIGIN" update-ref "${RETAG_ON_NPM_VIEW%%:*}" "${RETAG_ON_NPM_VIEW#*:}" || exit 2
      printf 'npm view retag %s\n' "$RETAG_ON_NPM_VIEW" >> "$SCAN_CALLS"
    fi
    if [[ -n ${RELEASE_ON_NPM_VIEW:-} ]]; then
      mkdir "$RELEASES/$RELEASE_ON_NPM_VIEW" || exit 2
      printf 'npm view release %s\n' "$RELEASE_ON_NPM_VIEW" >> "$SCAN_CALLS"
    fi
    if [[ -n ${ADVANCE_SHARED_ON_NPM_VIEW:-} ]]; then
      git -C "$ORIGIN" update-ref refs/heads/main "$ADVANCE_SHARED_ON_NPM_VIEW" || exit 2
      printf 'npm view shared %s\n' "$ADVANCE_SHARED_ON_NPM_VIEW" >> "$SCAN_CALLS"
    fi
    case "$STATE" in
      published) if [ "$5" = name ]; then printf '"%s"\n' "$4"; else printf '"%s"\n' "$INTEGRITY"; fi ;;
      multiple) printf '"sha512-different"\n"%s"\n' "$INTEGRITY" ;;
      different) echo '"sha512-different"' ;;
      missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
      offline) echo '{"error":{"code":"E503"}}'; exit 1 ;;
      crashed) echo 'npm error a failure with no JSON answer' >&2; exit 1 ;;
    esac ;;
  'publish --ignore-scripts')
    [[ " $* " == *' --access public '* && " $* " == *' --provenance '* ]] || exit 2
    printf 'npm %s\n' "${!#}" >> "$EFFECTS" ;;
  *) exit 2 ;;
esac
SH
cat > "$work/bin/git" <<'SH'
#!/usr/bin/env bash
if [ "${FAIL_ANCESTRY:-false}" = true ] && [ "${1:-}" = rev-list ]; then exit 71; fi
exec "$REAL_GIT" "$@"
SH
chmod +x "$work/bin/"*
integrity="sha512-$(openssl dgst -sha512 -binary "$work/example.tgz" | openssl base64 -A)"

out='' rc=0
: > "$work/err"
set -E
trap 'echo "FAIL: line $LINENO${FUNCNAME:+ called from line ${BASH_LINENO[0]}}: exit $rc, stdout: $out" >&2; cat "$work/err" >&2' ERR
attempt() {
  : > "$work/calls"
  : > "$work/dispatch-output"
  : > "$work/effects"
  : > "$work/summary"
  : > "$work/scans"
  rc=0
  (trap - ERR; cd "$checkout" && env PATH="$work/bin:$PATH" GH_TOKEN="${token-fixture}" GITHUB_REPOSITORY=example/project \
    GITHUB_EVENT_NAME="${event_name-push}" GITHUB_REF="${ref_name-refs/heads/main}" \
    GITHUB_SHA="$sha" INTEGRITY="${CASE_INTEGRITY:-$integrity}" OTHER="$other" \
    FRESHNESS_RESULT="${FRESHNESS_RESULT:-success}" \
    ORIGIN="$origin" RELEASES="${PLUGIN_RELEASES:-$work/releases}" CALLS="$work/calls" EFFECTS="$work/effects" SCAN_CALLS="$work/scans" \
    GITHUB_STEP_SUMMARY="$work/summary" bash "$@") > "$work/stdout" 2> "$work/err" || rc=$?
  out=$(<"$work/stdout")
}
reserve() { attempt "$script_dir/release-create.sh" --reserve "$1"; }
publish() { attempt "$script_dir/release-create.sh" "$@"; }
publish_npm() { attempt "$script_dir/release-publish-npm.sh" example 1.2.3 "$work/example.tgz"; }
guard() { attempt "$script_dir/release-current-source.sh" "$@"; }
main_at() { git -C "$origin" update-ref refs/heads/main "$1"; }
number=0
new_tags() {
  number=$((number + 1))
  tag=legion-v2.0.$number provider=envoy-infra-aws-v2.0.$number-infra8591.1
  if [ "$#" -gt 0 ]; then
    git -C "$origin" update-ref "refs/tags/$tag" "$1"
    git -C "$origin" update-ref "refs/tags/$provider" "$1"
  fi
}
tag_is() { [ "$(git -C "$origin" show-ref --verify --hash "refs/tags/$1")" = "$2" ]; }
no_tag() { ! git -C "$origin" show-ref --verify --quiet "refs/tags/$1"; }
succeeded() { [ "$rc" -eq 0 ]; }
reserved() { [ "$rc $out" = '0 state=reserved' ]; }
deferred() { [ "$rc $out" = '0 state=deferred' ]; }
refused() { [ "$rc" -ne 0 ] && [ -z "$out" ]; }
effects() { [ "$(<"$work/effects")" = "$1" ]; }
calls() { [ "$(wc -l < "$work/calls")" -eq "$1" ]; }
called() { grep -Fxq -- "$1" "$work/calls"; }
not_called() { ! called "$1"; }
no_release_request() { ! grep -q '^release create ' "$work/calls"; }
said() { grep -qF -- "$1" "$work/err"; }
summary() { [ "$(<"$work/summary")" = "$1" ]; }

if [[ $part == plugin-source || $part == plugin-writes ]]; then
  mkdir -p "$checkout/.github/scripts"
  cp "$script_dir"/{release-create,release-current-source,release-npm-package-exists,release-package-notes,release-publish-npm,release-push,release-worker-notices,release-worker-tip}.sh "$checkout/.github/scripts/"
  mkdir -p "$checkout/tools/worker-release"
  cp "$script_dir/../../tools/worker-release/"release-{args.jq,workflow.jq,workflow.yq} "$checkout/tools/worker-release/"
  chmod +x "$checkout"/.github/scripts/*.sh
  main_at "$sha"
  plugin_steps=$(yq -o=json 'explode(.) | .jobs |
    .publish.steps + .publish_dispatch.steps + .publish_claude.steps' "$script_dir/../workflows/worker-image.yaml" |
    jq -c 'unique_by(.id // .name // .uses)')
  plugin_step() { jq -er --arg id "$1" '.[] | select(.id == $id or .name == $id) | .run' <<< "$plugin_steps"; }
  run_plugin() {
    local writer=$1
    if [[ -d $runner_temp/notes ]]; then
      mv "$runner_temp/notes" "$(mktemp -d "$work/package-writer.XXXXXXXX")/"
    fi
    RUNNER_TEMP="$runner_temp" RELEASE_PACKAGE_PLAN='{"pi_envoy":{"notes":"false"},"pi_legion":{"notes":"false"},"pi_dispatch":{"notes":"false"},"claude_envoy":{"notes":"false"},"codex_envoy":{"notes":"false"},"pi_cipher":{"notes":"false"},"claude_code_cipher":{"notes":"false"},"codex_cipher":{"notes":"false"},"claude_code_dispatch":{"notes":"false"},"codex_dispatch":{"notes":"false"}}' \
      RELEASE_PACKAGE_ORIGINS='{}' attempt -eo pipefail -c "$(plugin_step "$writer")"
  }
  runner_temp="$work/runner-temp"
  mkdir -p "$runner_temp"
  failures=0
  check_case() {
    local title=$1
    shift
    if "$@"; then
      printf 'PASS: %s\n' "$title"
    else
      printf 'FAIL: %s\n' "$title" >&2
      failures=$((failures + 1))
    fi
  }
  log_plugin() {
    local label=$1 ref=$2 original=$3 raw peeled
    raw=$(git -C "$origin" rev-parse --verify "$ref" 2>/dev/null) || raw=absent
    peeled=$(git -C "$origin" rev-parse --verify "$ref^{commit}" 2>/dev/null) || peeled=absent
    printf '%s exit=%s old_raw=%s new_raw=%s peeled=%s hooks=%s effects=%s\n' \
      "$label" "$rc" "$original" "$raw" "$peeled" "$(paste -sd, "$work/scans")" "$(paste -sd, "$work/effects")"
    cat "$work/err"
  }
  for name in pi-envoy pi-legion pi-dispatch claude-envoy codex-envoy; do
    mkdir -p "$runner_temp/packages/$name-tarball"
    jq -n --arg name "@sjawhar/$name" '{name:$name,version:"1.2.3"}' > "$work/package/package.json"
    archive=package.tgz
    if [[ $name == pi-dispatch ]]; then archive=sjawhar-pi-dispatch-1.2.3.tgz; fi
    tar -czf "$runner_temp/packages/$name-tarball/$archive" -C "$work" package
  done
fi

if [[ $part == plugin-source ]]; then
  plan=$(jq -cn --arg sha "$sha" '
    def skipped: {skip:"true",superseded:"false",notes:"false",tag:"",version:"",previous:"1.0.0"};
    def reserved($name): {skip:"false",superseded:"false",notes:"false",version:"1.2.3",
      previous:"1.0.0",tag:($name + "-v1.2.3"),resolved_version:"1.2.3",tag_object:$sha,state:"reserved"};
    {worker_proof_failed:false,legion_targets:["linux/amd64"],legion:(skipped+{state:"skipped"}),
     legion_envoy:skipped,envoy_infra:skipped,pi_envoy:reserved("pi-envoy"),
     pi_legion:reserved("pi-legion"),pi_dispatch:(skipped+{state:"skipped",resolved_version:"1.0.0"}),
     claude_envoy:reserved("claude-envoy"),codex_envoy:reserved("codex-envoy"),
       pi_cipher:(skipped+{state:"skipped",resolved_version:"1.0.0"}),
       claude_code_cipher:(skipped+{state:"skipped",resolved_version:"1.0.0"}),
       codex_cipher:(skipped+{state:"skipped",resolved_version:"1.0.0"}),
       claude_code_dispatch:(skipped+{state:"skipped",resolved_version:"1.0.0"}),
       codex_dispatch:(skipped+{state:"skipped",resolved_version:"1.0.0"})} ')
  reserve_step=$(yq -er '.jobs.reserve_releases.steps[] | select(.id == "reserve") | .run' \
    "$script_dir/../workflows/dispatch-grant-backfill.yaml")
  git -C "$origin" update-ref refs/tags/pi-legion-v1.2.3 "$annotated"
  GITHUB_WORKSPACE="$checkout" GITHUB_OUTPUT="$work/outputs" GITHUB_STEP_SUMMARY="$work/summary" RUNNER_TEMP="$work" \
    PLAN="$plan" PLAN_ATTEMPT=1 GITHUB_RUN_ATTEMPT=1 CHECKED_TIP="$sha" WORKER_RELEASE_KEY="$sha" \
    FAULT="api repos/example/project/git/refs --method POST -f ref=refs/tags/pi-envoy-v1.2.3 -f sha=$sha" \
    FAULT_ERROR='gh: Reference update failed (HTTP 422)' attempt -eo pipefail -c "$reserve_step"
  printf 'Single failed Pi Envoy reservation exit=%s effects=%s\n' "$rc" "$(paste -sd, "$work/effects")"
  check_case 'single Pi Envoy failure leaves the planner runnable' succeeded
  check_case 'failed Pi Envoy reservation left its tag absent' no_tag pi-envoy-v1.2.3
  check_case 'the planner retained the exact adopted Pi Legion tag' tag_is pi-legion-v1.2.3 "$annotated"
  check_case 'the planner reserved healthy Claude' tag_is claude-envoy-v1.2.3 "$sha"
  check_case 'the planner captured failed and adopted reservations' jq -e --arg sha "$sha" --arg adopted "$annotated" \
    '.pi_envoy.state == "failed" and .pi_legion.tag_object == $adopted and .claude_envoy.tag_object == $sha' \
    <(sed -n 's/^plan=//p' "$work/outputs")
  plugin_batch() {
    local label=$1 source_result=$2 source_outputs steps selection script object_key object outcome writer version
    source_outputs=$(jq -Rn '[inputs | capture("^(?<key>[^=]+)=(?<value>.*)$")] | from_entries' < "$work/outputs")
    steps=$(jq -cn --arg result "$source_result" --argjson outputs "$source_outputs" '
      {source:{outcome:$result,outputs:$outputs}} +
      (["npm","pi_envoy_package","pi_legion_package","claude_package","codex_package"] |
        map({key:.,value:{outcome:"success"}}) | from_entries)')
    mkdir -p "$work/batch-$label"
    : > "$work/batch-effects"
    for writer in pi_envoy pi_legion claude codex 'Publish the Claude Envoy release'; do
      script=$(jq -cer --arg writer "$writer" '.[] | select(.id == $writer or .name == $writer)' <<< "$plugin_steps")
      selection=$(jq -cn --argjson step "$script" --arg plan "$plan" --argjson steps "$steps" '
        {cancelled:false,conditions:{writer:$step.if},context:{steps:$steps,
          env:{RELEASE_PACKAGE_PLAN:$plan},inputs:{builds:({plan_and_reserve:{outputs:{plan:$plan}}} | tojson)}}}
        ' | bun --no-install "$script_dir/worker-bindings.mjs" --evaluate)
      outcome=skipped
      if jq -e '.writer' <<< "$selection" >/dev/null; then
        object_key=$(jq -r '.env.PACKAGE_TAG_OBJECT // "" |
          [capture("steps.source.outputs.(?<key>[a-z_]+)").key] | .[0] // ""' <<< "$script")
        object=$(jq -r --arg key "$object_key" '.[$key] // ""' <<< "$source_outputs")
        local -a reservation=()
        if [[ -n $object_key ]]; then reservation=("PACKAGE_TAG_OBJECT=$object"); fi
        version=1.2.3
        (
          export "${reservation[@]}" PLUGIN_RELEASES="$work/batch-$label/$object_key"
          mkdir -p "$PLUGIN_RELEASES"
          GITHUB_WORKSPACE="$checkout" RUNNER_TEMP="$runner_temp" STATE=missing \
            PI_ENVOY=$version PI_LEGION=$version CLAUDE=$version CODEX=$version run_plugin "$writer"
          cat "$work/effects" >> "$work/batch-effects"
          printf '%s\n' "$rc" > "$work/batch-status"
        )
        outcome=failure
        if [[ $(<"$work/batch-status") == 0 ]]; then outcome=success; fi
      fi
      printf '%s writer=%s outcome=%s\n' "$label" "$writer" "$outcome"
      steps=$(jq -c --arg writer "$writer" --arg outcome "$outcome" \
        '.[$writer] = {outcome:$outcome}' <<< "$steps")
    done
    cat "$work/batch-effects"
  }
  plan_seed=$plan
  report_step=$(yq -er '.jobs.report_listener_reservation_failure.steps[0].run' "$script_dir/../workflows/release.yaml")
  report_identity=$(printf '%s\n' "$report_step" | sha256sum)
  reporter_failed_as_expected() {
    local status=$1 stdout=$2 stderr=$3 writes=$4
    [[ $status == 1 && ! -s $stdout && ! -s $writes ]] &&
      grep -Fxq '::error::Release planning or reservation failed for a family. See the reservation job for the cause.' "$stderr"
  }
  for control in occupied-reservation missing moved same-source-retag healthy; do
    plan=$plan_seed
    case $control in
      occupied-reservation)
        git -C "$origin" update-ref refs/tags/pi-envoy-v1.2.3 "$other"
        : > "$work/outputs"
        GITHUB_WORKSPACE="$checkout" GITHUB_OUTPUT="$work/outputs" GITHUB_STEP_SUMMARY="$work/summary" RUNNER_TEMP="$work" \
          PLAN="$plan" PLAN_ATTEMPT=1 GITHUB_RUN_ATTEMPT=1 CHECKED_TIP="$sha" WORKER_RELEASE_KEY="$sha" attempt -eo pipefail -c "$reserve_step"
        check_case 'occupied Pi Envoy reservation leaves the planner runnable' succeeded
        check_case 'occupied Pi Envoy ref stays at the other source' tag_is pi-envoy-v1.2.3 "$other"
        plan=$(sed -n 's/^plan=//p' "$work/outputs")
        check_case 'the frozen plan isolates the wrong-source ref and keeps the adopted sibling' \
          jq -e --arg raw "$annotated" '.pi_envoy.state == "failed" and .pi_legion.state == "reserved" and
            .pi_legion.tag_object == $raw' <<< "$plan"
        check_case 'the retained sibling raw object peels to the publisher source' test \
          "$(git -C "$origin" rev-parse 'refs/tags/pi-legion-v1.2.3^{commit}')" = "$sha"
        printf 'Pi Legion adopted raw=%s peeled=%s\n' "$annotated" "$sha"
        token= attempt -eo pipefail -c "$report_step"
        printf 'Reporter workflow=release.yaml job=report_listener_reservation_failure step=0 body_sha256=%s exit=%s effects=%s\n' \
          "${report_identity%% *}" "$rc" "$(wc -l < "$work/effects")"
        printf 'Reporter stdout begin\n'
        cat "$work/stdout"
        printf 'Reporter stdout end\nReporter stderr begin\n'
        cat "$work/err"
        printf 'Reporter stderr end\n'
        check_case 'the reporter identifies the failed reservation and directs the operator on stderr' \
          reporter_failed_as_expected "$rc" "$work/stdout" "$work/err" "$work/effects"
        : > "$work/report-empty"
        for location in missing misrouted; do
          report_stdout=$work/report-empty
          if [[ $location == misrouted ]]; then report_stdout=$work/err; fi
          if reporter_failed_as_expected "$rc" "$report_stdout" "$work/report-empty" "$work/effects"; then
            check_case "reporter rejects $location stderr" false
          else
            printf 'PASS: reporter rejected %s stderr exit=%s effects=%s\n' "$location" "$rc" "$(wc -l < "$work/effects")"
          fi
        done ;;
      missing)
        git -C "$origin" update-ref -d refs/tags/pi-envoy-v1.2.3 "$other"
        git -C "$origin" update-ref refs/tags/pi-legion-v1.2.3 "$sha"
        git -C "$origin" update-ref refs/tags/claude-envoy-v1.2.3 "$sha"
        git -C "$origin" update-ref refs/tags/codex-envoy-v1.2.3 "$sha" ;;
      moved) git -C "$origin" update-ref refs/tags/pi-envoy-v1.2.3 "$other" ;;
      same-source-retag) git -C "$origin" update-ref refs/tags/pi-envoy-v1.2.3 "$annotated" ;;
      healthy) git -C "$origin" update-ref refs/tags/pi-envoy-v1.2.3 "$sha" ;;
    esac
    : > "$work/outputs"
    GITHUB_WORKSPACE="$checkout" GITHUB_OUTPUT="$work/outputs" CHECKED_TIP="$sha" WORKER_RELEASE_KEY="$sha" \
      FRESHNESS_RESULT=success PACKAGE_PUBLICATION=required PLAN="$plan" run_plugin source
    printf 'Plugin source %s exit=%s outputs=%s\n' "$control" "$rc" "$(paste -sd, "$work/outputs")"
    check_case "$control source check ran" succeeded
    check_case "$control retained Pi Legion admission" grep -Fxq 'pi_legion=true' "$work/outputs"
    check_case "$control retained Claude admission" grep -Fxq 'claude=true' "$work/outputs"
    if [[ $control == healthy ]]; then
      check_case "$control kept Pi Envoy eligible" grep -Fxq 'pi_envoy=true' "$work/outputs"
    else
      check_case "$control refused stale Pi Envoy" grep -Fxq 'pi_envoy=false' "$work/outputs"
    fi
    if [[ $control == occupied-reservation || $control == same-source-retag || $control == healthy ]]; then
      source_result=success
      if [[ $rc != 0 ]]; then source_result=failure; fi
      plugin_batch "$control" "$source_result"
      if [[ $control != healthy ]]; then
        check_case 'changed Pi Envoy has no npm or GitHub effect' test \
          "$(grep -c 'pi-envoy' "$work/batch-effects" || :)" = 0
      else
        check_case 'unchanged Pi Envoy made both writes' test \
          "$(grep -c 'pi-envoy' "$work/batch-effects" || :)" = 2
      fi
      check_case "$control Pi Legion made both writes" test "$(grep -c 'pi-legion' "$work/batch-effects" || :)" = 2
      check_case "$control Claude and Codex each made an npm write and a release" test \
        "$(grep -Ec 'claude-envoy|codex-envoy' "$work/batch-effects" || :)" = 4
    fi
  done
  [[ $failures == 0 ]]
  exit
fi

if [[ $part == plugin-writes ]]; then
  blocked() { [[ $rc != 0 ]] && effects ''; }
  plugin_case() {
    local label=$1 writer=$2
    shift 2
    mkdir -p "$work/plugin-releases/$label"
    (
      export PLUGIN_RELEASES="$work/plugin-releases/$label"
      export GITHUB_WORKSPACE="$checkout" RUNNER_TEMP="$runner_temp"
      export GITHUB_OUTPUT="$work/dispatch-output"
      local sum
      sum=$(sha256sum < "$runner_temp/packages/pi-dispatch-tarball/sjawhar-pi-dispatch-1.2.3.tgz")
      export PACKAGE_DIGEST="${sum%% *}"
      export STATE=missing PI_ENVOY=1.2.3 PI_LEGION=1.2.3 PI_DISPATCH=1.2.3 CLAUDE=1.2.3 CODEX=1.2.3 PI_DISPATCH_EXISTS=true
      export PACKAGE_TAG_OBJECT="$sha"
      if [ "$#" -gt 0 ]; then export "$@"; fi
      run_plugin "$writer"
      printf '%s\n' "$rc" > "$work/plugin-status"
    )
    rc=$(<"$work/plugin-status")
  }
  for writer in pi_envoy pi_legion pi_dispatch claude codex; do
    case $writer in
      pi_envoy) family=pi-envoy; package=pi-envoy ;;
      pi_legion) family=pi-legion; package=pi-legion ;;
      pi_dispatch) family=pi-dispatch; package=pi-dispatch ;;
      claude) family=claude-envoy; package=claude-envoy ;;
      codex) family=codex-envoy; package=codex-envoy ;;
    esac
    ref=refs/tags/$family-v1.2.3
    git -C "$origin" update-ref "$ref" "$sha"
    plugin_case "$writer-moved" "$writer" "RETAG_ON_NPM_VIEW=$ref:$annotated"
    log_plugin "$writer changed during npm lookup" "$ref" "$sha"
    check_case "$writer reached the raw replacement hook" grep -Fxq "npm view retag $ref:$annotated" "$work/scans"
    check_case "$writer refused the replaced object with no writes" blocked
    check_case "$writer replacement retains the source commit" test "$(git -C "$origin" rev-parse "$ref^{commit}")" = "$sha"
    check_case "$writer now has the planted raw object" tag_is "$family-v1.2.3" "$annotated"
    git -C "$origin" update-ref "$ref" "$sha"
    plugin_case "$writer-healthy" "$writer"
    log_plugin "$writer unchanged" "$ref" "$sha"
    check_case "$writer healthy writer succeeded" succeeded
    archive=$runner_temp/packages/$package-tarball/package.tgz
    if [[ $writer == pi_dispatch ]]; then archive=$runner_temp/packages/$package-tarball/sjawhar-pi-dispatch-1.2.3.tgz; fi
    check_case "$writer healthy npm effect" grep -Fxq "npm $archive" "$work/effects"
    if [[ $writer == pi_envoy || $writer == pi_legion ]]; then
      exact="sha512-$(openssl dgst -sha512 -binary "$archive" | openssl base64 -A)"
      plugin_case "$writer-healthy" "$writer" STATE=published "CASE_INTEGRITY=$exact" ASSET_FAULT=changed
      check_case "$writer rejected an existing GitHub asset with different bytes" blocked
      check_case "$writer read the asset" called 'api repos/example/project/releases/assets/731 -H Accept: application/octet-stream'
    fi
    if [[ $writer == pi_dispatch ]]; then
      check_case 'Pi Dispatch healthy GitHub effect' grep -Fxq "release pi-dispatch-v1.2.3 $sha" "$work/effects"
      check_case 'only verified Dispatch acceptance is reported' test "$(<"$work/dispatch-output")" = published=true
      plugin_case dispatch-first "$writer" PI_DISPATCH_EXISTS=false
      check_case 'missing Dispatch package keeps first publication manual' succeeded
      check_case 'missing package made no terminal writes' effects ''
      check_case 'a successful no-op does not enable the worker' test ! -s "$work/dispatch-output"
      check_case 'the package-name lookup alone ran' calls 1
      check_case 'the exact package name was requested' called 'view --json --prefer-online @sjawhar/pi-dispatch name'
      exact="sha512-$(openssl dgst -sha512 -binary "$archive" | openssl base64 -A)"
      tag=pi-dispatch-v1.2.3
      listing='api --paginate --slurp repos/example/project/releases?per_page=100'
      plugin_case lost-response "$writer" LOSE_PACKAGE_RESPONSE=true
      check_case 'a lost create response failed the writer' test "$rc" -ne 0
      check_case 'npm succeeded and the server retained a draft' effects "npm $archive"$'\n'"draft $tag"
      check_case 'the failed create did not enable the worker' test ! -s "$work/dispatch-output"
      plugin_case lost-response "$writer" STATE=published "CASE_INTEGRITY=$exact" \
        "FAULT=api repos/example/project/releases/tags/$tag" 'FAULT_ERROR=gh: Not Found (HTTP 404)'
      check_case 'retry saw the draft through the writer listing' called "$listing"
      check_case 'retry left the hidden draft and npm alone' blocked
      check_case 'retry made no second create request' no_release_request
      check_case 'the hidden draft did not enable the worker' test ! -s "$work/dispatch-output"
      plugin_case lost-response pi_legion
      check_case 'a different package can publish beside the draft' succeeded
      check_case 'the sibling reached its own release' grep -Fxq "release pi-legion-v1.2.3 $sha" "$work/effects"

      pages=$(jq -cn --arg tag "$tag" '
        [[range(100) | {id:(. + 1), tag_name:("pi-envoy-v1.0." + tostring), draft:false, prerelease:false}],
         [{id:101, tag_name:$tag, draft:true, prerelease:false}]]')
      for fault in later-page contradictory incomplete read-error; do
        response=("FAULT_BODY=$pages")
        case $fault in
          contradictory) response=("FAULT_BODY=$(jq -c '.[1][0].draft = false' <<< "$pages")") ;;
          incomplete) response=('FAULT_BODY=[[],[]]') ;;
          read-error) response=('FAULT_ERROR=gh: Service Unavailable (HTTP 503)') ;;
        esac
        plugin_case "listing-$fault" "$writer" STATE=published "CASE_INTEGRITY=$exact" "FAULT=$listing" "${response[@]}"
        check_case "$fault reached the listing" called "$listing"
        check_case "$fault stopped the writer before creation" blocked
        check_case "$fault made no create request" no_release_request
        check_case "$fault withheld worker admission" test ! -s "$work/dispatch-output"
      done
      plugin_case dispatch-same "$writer" STATE=published "CASE_INTEGRITY=$exact"
      check_case 'exact npm readback can finish a missing release' succeeded
      check_case 'readback requested the frozen version' called 'view --json --prefer-online @sjawhar/pi-dispatch@1.2.3 dist.integrity'
      check_case 'readback did not rewrite npm' effects "release pi-dispatch-v1.2.3 $sha"
      check_case 'exact readback qualifies for readiness' test "$(<"$work/dispatch-output")" = published=true
      published_dir=$work/plugin-releases/dispatch-same/$tag
      published_file=$published_dir/${archive##*/}
      retry_dispatch() { plugin_case dispatch-same "$writer" STATE=published "CASE_INTEGRITY=$exact" "$@"; }
      retry_dispatch ASSET_FAULT=declared
      check_case 'matching npm and GitHub readbacks need no writes' succeeded
      check_case 'an existing asset was downloaded by its ID' called 'api repos/example/project/releases/assets/731 -H Accept: application/octet-stream'
      check_case 'both matching readbacks give readiness' test "$(<"$work/dispatch-output")" = published=true
      check_case 'matched bytes were left alone' effects ''
      cp "$work/example.tgz" "$published_file"
      retry_dispatch ASSET_FAULT=declared
      check_case 'same name with different published bytes blocks admission' blocked
      check_case 'same name gives no receipt' test ! -s "$work/dispatch-output"
      check_case 'mismatched bytes were left alone' cmp "$work/example.tgz" "$published_file"
      cp "$archive" "$published_file"
      # The first listing and the downloaded bytes are correct in every case.
      for route in create retry; do
        for change in replaced removed renamed unfinished new-release missing-release-id wrong-digest \
            duplicate-name duplicate-id draft retagged unavailable unchanged without-digest; do
          metadata=declared
          if [[ $change == without-digest ]]; then metadata=none; fi
          if [[ $route == create ]]; then
            plugin_case "dispatch-create-$change" "$writer" STATE=published "CASE_INTEGRITY=$exact" \
              "ASSET_FAULT=$metadata" "AFTER_DOWNLOAD=$change"
            check_case "$route $change only created the release" effects "release $tag $sha"
          else
            retry_dispatch "ASSET_FAULT=$metadata" "AFTER_DOWNLOAD=$change"
            check_case "$route $change wrote nothing" effects ''
          fi
          seen=$(grep '^membership ' "$work/scans" || true)
          check_case "$route $change read both listings around the bytes exactly once" \
            test "$seen" = $'membership before\nmembership bytes\nmembership after '"$change"
          if [[ $change == unchanged || $change == without-digest ]]; then
            check_case "$route $change kept the asset" succeeded
            check_case "$route $change gave readiness" test "$(<"$work/dispatch-output")" = published=true
          else
            check_case "$route $change was refused after the download" test "$rc" -ne 0
            check_case "$route $change gave no receipt" test ! -s "$work/dispatch-output"
          fi
        done
      done
      for fault in changed unreadable duplicate other-tag partial missing-id other-digest; do
        retry_dispatch "ASSET_FAULT=$fault"
        check_case "asset $fault refused without writes" blocked
        check_case "asset $fault suppressed the receipt" test ! -s "$work/dispatch-output"
      done
      retry_dispatch PRERELEASE=true
      check_case 'a prerelease cannot satisfy the frozen version' blocked
      retry_dispatch PACKAGE_DIGEST="$(printf '0%.0s' {1..64})"
      check_case 'producer digest mismatch blocks retry' blocked
      for replacement in "$annotated" "$other"; do
        retry_dispatch "RETAG_ON_DOWNLOAD=$ref:$replacement"
        check_case 'the final download reached the tag replacement' tag_is "$tag" "$replacement"
        check_case 'a replacement during download blocks the receipt' blocked
        check_case 'no marker after a tag change' test ! -s "$work/dispatch-output"
        retry_dispatch
        check_case 'a replaced reservation cannot be adopted on retry' blocked
        git -C "$origin" update-ref "$ref" "$sha"
      done
      plugin_case dispatch-post-create "$writer" STATE=published "CASE_INTEGRITY=$exact" ASSET_FAULT=changed
      check_case 'a successful create still needs exact asset bytes' test "$rc" -ne 0
      check_case 'creation occurred but the readback failed' effects "release $tag $sha"
      check_case 'creation alone emits no marker' test ! -s "$work/dispatch-output"
      plugin_case dispatch-other "$writer" STATE=different
      check_case 'other bytes at the frozen version are refused' blocked
      check_case 'other bytes give no readiness' test ! -s "$work/dispatch-output"
      plugin_case dispatch-npm-refusal "$writer" STATE=offline
      check_case 'Pi Dispatch npm refusal leaves both terminal effects absent' blocked
      check_case 'npm refusal gives no readiness' test ! -s "$work/dispatch-output"
      sum=$(sha256sum < "$archive")
      verify_dispatch() {
        RUNNER_TEMP="$runner_temp" PI_DISPATCH=1.2.3 PACKAGE_DIGEST="${sum%% *}" HAS_NOTES="$1" NOTES_DIGEST="${2:-}" \
          attempt -eo pipefail -c "$(plugin_step verified_pi_dispatch)"
      }
      verify_dispatch false
      check_case 'Pi Dispatch accepts its exact archive' succeeded
      PACKAGE_DIGEST=$(printf '0%.0s' {1..64}) RUNNER_TEMP="$runner_temp" PI_DISPATCH=1.2.3 HAS_NOTES=false \
        attempt -eo pipefail -c "$(plugin_step verified_pi_dispatch)"
      check_case 'Pi Dispatch refuses a substituted payload digest' blocked
      extra="${archive%/*}/extra.tgz"
      cp "$archive" "$extra"
      verify_dispatch false
      check_case 'Pi Dispatch refuses an extra packed archive' blocked
      mv "$extra" "$work/extra-package.tgz"
      mkdir -p "$runner_temp/notes/pi-dispatch-notes"
      notes="$runner_temp/notes/pi-dispatch-notes/release-notes.md"
      printf 'original notes\n' > "$notes"
      notes_sum=$(sha256sum < "$notes")
      verify_dispatch true "${notes_sum%% *}"
      check_case 'Pi Dispatch accepts the exact producer notes' succeeded
      printf 'substituted notes\n' > "$notes"
      verify_dispatch true "${notes_sum%% *}"
      check_case 'Pi Dispatch refuses notes changed since production' blocked
      plugin_case "$writer-scan-retag" "$writer" "RETAG_DURING_LOOKUP=$ref:$annotated"
      log_plugin 'Pi Dispatch release changed during release lookup' "$ref" "$sha"
      check_case 'Pi Dispatch reached the lookup replacement' grep -Fxq "scan retag $ref:$annotated" "$work/scans"
      check_case 'Pi Dispatch retained only the earlier npm effect' \
        effects "npm $archive"
      check_case 'Pi Dispatch refused the replaced GitHub tag' refused
      check_case 'only an npm write cannot report complete acceptance' test ! -s "$work/dispatch-output"
      check_case 'Pi Dispatch sent no release request' no_release_request
      main_at "$unrelated"
      git -C "$origin" update-ref "$ref" "$sha"
      plugin_case malformed-on-npm-view "$writer" "ADVANCE_SHARED_ON_NPM_VIEW=$bad_shared"
      check_case 'Pi Dispatch observed malformed main during its npm lookup' grep -Fxq "npm view shared $bad_shared" "$work/scans"
      check_case 'Pi Dispatch rejected the malformed npm snapshot with no subsequent writes' blocked
      check_case 'The late npm writer decoded the selected bad profile' said 'invalid release arguments for legion_envoy'
      main_at "$unrelated"
      plugin_case malformed-on-release-scan "$writer" "ADVANCE_SHARED_DURING_LOOKUP=$bad_shared"
      check_case 'Pi Dispatch observed malformed main during its release lookup' grep -Fxq "scan shared $bad_shared" "$work/scans"
      check_case 'Pi Dispatch retained the prior npm write and refused the GitHub release' effects "npm $archive"
      check_case 'The late GitHub writer decoded the selected bad profile' said 'invalid release arguments for legion_envoy'
      check_case 'Pi Dispatch sent no release request against the malformed snapshot' no_release_request
      main_at "$sha"
    fi
  done
  ref=refs/tags/claude-envoy-v1.2.3
  git -C "$origin" update-ref "$ref" "$sha"
  plugin_case github-moved 'Publish the Claude Envoy release' "RETAG_DURING_LOOKUP=$ref:$annotated"
  log_plugin 'Claude release changed during release lookup' "$ref" "$sha"
  check_case 'Claude release reached the lookup replacement' grep -Fxq "scan retag $ref:$annotated" "$work/scans"
  check_case 'Claude refused the replaced object with no writes' blocked
  check_case 'Claude sent no release request' no_release_request
  check_case 'Claude now has the planted raw object' tag_is claude-envoy-v1.2.3 "$annotated"
  plugin_case github-healthy 'Publish the Claude Envoy release' "PACKAGE_TAG_OBJECT=$annotated"
  log_plugin 'Claude adopted reservation unchanged' "$ref" "$annotated"
  check_case 'Claude adopted object succeeded' succeeded
  check_case 'Claude healthy GitHub release effect' effects "release claude-envoy-v1.2.3 $sha"
  plugin_case github-healthy 'Publish the Claude Envoy release' "PACKAGE_TAG_OBJECT=$annotated" ASSET_FAULT=changed
  check_case 'Claude release rejected a different existing asset' blocked
  check_case 'Claude release read the asset' called 'api repos/example/project/releases/assets/731 -H Accept: application/octet-stream'
  git -C "$origin" update-ref refs/tags/pi-envoy-v1.2.4 "$sha"
  plugin_case public-newer pi_envoy RELEASE_ON_NPM_VIEW=pi-envoy-v1.2.4
  log_plugin 'Pi Envoy superseded during npm lookup' refs/tags/pi-envoy-v1.2.3 "$sha"
  check_case 'Pi Envoy reached the newer public release hook' grep -Fxq 'npm view release pi-envoy-v1.2.4' "$work/scans"
  check_case 'newer public Pi Envoy release blocked the old writer' blocked
  [[ $failures == 0 ]]
  exit
fi

check_release_jobs() {
  local conclusion=$1 cancelled=$2
  shift 2
  local plan_outputs context builds writers active report_rc=0
  plan_outputs=$(jq -Rn '[inputs | capture("^(?<key>[^=]+)=(?<value>.*)$")] |
    from_entries + {planned:"true"}' < "$work/outputs")
  context=$(jq -cn --arg conclusion "$conclusion" --argjson outputs "$plan_outputs" '
    {inputs:{}, github:{event_name:"push", ref:"refs/heads/main"},
     needs:{plan_and_reserve:{result:$conclusion, outputs:$outputs},
            daemon_rollback:{result:"success", outputs:{}},
            image_source:{result:"success", outputs:{}}, worker_repair_check:{result:"skipped", outputs:{}}}}')
  builds=$(release_job_conditions "$context" "$cancelled" \
    legion_build worker_image pi_legion_build envoy_image_build merge_window_docker merge_proofs_docker intake_receiver_docker envoy_archive_build)
  # A permitted build supplies its artifact in this fixture. A skipped build supplies nothing.
  context=$(jq -c --argjson builds "$builds" '.needs += ($builds | map_values(
    {result:(if . then "success" else "skipped" end), outputs:{}}))' <<< "$context")
  writers=$(release_job_conditions "$context" "$cancelled" publish envoy_publish report_listener_reservation_failure)
  active=$(jq -nr --argjson builds "$builds" --argjson writers "$writers" \
    '$builds + $writers | to_entries | map(select(.value).key) | sort | join(" ")')
  printf 'Listener result %s, cancelled=%s: eligible jobs %s\n' "$case_name" "$cancelled" "${active:-none}"
  printf 'Expected eligible jobs: %s\n' "${*:-none}"
  [[ $active == "$*" ]]
  if jq -e '.report_listener_reservation_failure' <<< "$writers" >/dev/null; then
    local body
    body=$(jq -er '.report_listener_reservation_failure |
      select(.permissions == {} and (.["continue-on-error"] // false) == false and
        (.steps | length) == 1 and .steps[0].if == null and
        (.steps[0]["continue-on-error"] // false) == false) |
      .steps[0].run' <<< "$release_jobs")
    env -u GH_TOKEN -u GITHUB_TOKEN bash -eo pipefail -c "$body" > "$work/report.out" 2> "$work/report.err" || report_rc=$?
    [[ $report_rc == 1 ]]
    grep -Fq '::error::' "$work/report.err"
  fi
}

release_job_conditions() {
  local context=$1 cancelled=$2
  shift 2
  jq -cn --argjson jobs "$release_jobs" --argjson context "$context" --argjson cancelled "$cancelled" '
    {context:$context, cancelled:$cancelled,
     conditions:($ARGS.positional | map(. as $job | {key:$job, value:($jobs[$job].if // "false")}) | from_entries)}
  ' --args "$@" | bun --no-install "$script_dir/worker-bindings.mjs" --evaluate
}

if [[ $part =~ ^(all|reservation|listener-result)$ ]]; then
  # Exercise the production reservation step with a file-only origin.
  reservation_step=$(yq -er '.jobs.reserve_releases.steps[] | select(.id == "reserve") | .run' \
    "$script_dir/../workflows/dispatch-grant-backfill.yaml")
  mkdir -p "$checkout/.github/scripts"
  cp "$script_dir"/{release-create,release-current-source,release-worker-tip}.sh "$checkout/.github/scripts/"
  if [[ $part == all || $part == reservation ]]; then
    cp "$script_dir/release-worker-notices.sh" "$checkout/.github/scripts/"
    mkdir -p "$checkout/tools/worker-release"
    cp "$script_dir/../../tools/worker-release/"release-{args.jq,workflow.jq,workflow.yq} "$checkout/tools/worker-release/"
  fi
  chmod +x "$checkout"/.github/scripts/*.sh
  if [[ $part == reservation || $part == all ]]; then
    # The reusable caller can retry reservation using a plan from a prior attempt.
    main_at "$unrelated"
    git -C "$origin" update-ref refs/tags/pi-dispatch-v1.3.0 "$unrelated"
    retry_plan=$(jq -cn '
      def skipped: {skip:"true",superseded:"false",version:"",previous:"1.0.0",tag:"",notes:"false"};
      def plugin: skipped + {resolved_version:"1.0.0"};
      def reserved($family): plugin + {skip:"false",version:"1.2.3",resolved_version:"1.2.3",tag:($family+"-v1.2.3")};
      {legion_targets:["linux/amd64"],legion:skipped,legion_envoy:skipped,envoy_infra:skipped,
       pi_envoy:reserved("pi-envoy"),pi_legion:plugin,pi_dispatch:reserved("pi-dispatch"),claude_envoy:plugin,
     codex_envoy:plugin,pi_cipher:plugin,claude_code_cipher:plugin,codex_cipher:plugin,claude_code_dispatch:plugin,codex_dispatch:plugin}')
    retry_reservation() {
      : > "$work/outputs"
      GITHUB_WORKSPACE="$checkout" GITHUB_OUTPUT="$work/outputs" RUNNER_TEMP="$work" \
        PLAN="$retry_plan" PLAN_ATTEMPT=1 GITHUB_RUN_ATTEMPT=2 CHECKED_TIP="$sha" WORKER_RELEASE_KEY="$sha" \
        attempt -eo pipefail -c "$reservation_step"
    }
    FAIL_ANCESTRY=true retry_reservation
    refused && effects '' && no_tag pi-envoy-v1.2.3 && no_tag pi-dispatch-v1.2.3 || exit 1
    retry_reservation
    succeeded
    grep -Fxq pi_dispatch_state=superseded "$work/outputs"
    grep -Fxq pi_envoy_state=reserved "$work/outputs"
    no_tag pi-dispatch-v1.2.3
    tag_is pi-dispatch-v1.3.0 "$unrelated"
    tag_is pi-envoy-v1.2.3 "$sha"
    retry_reservation
    succeeded
    grep -Fxq pi_envoy_state=reserved "$work/outputs"
    no_tag pi-dispatch-v1.2.3
    effects ''
    git -C "$origin" update-ref -d refs/tags/pi-dispatch-v1.3.0 "$unrelated"
    # An inherited plan still sees a lower annotated reservation behind a public ancestor.
    git -C "$origin" update-ref refs/tags/pi-dispatch-v2.0.0 "$other"
    mkdir -p "$work/releases/pi-dispatch-v2.0.0"
    git -C "$origin" -c user.name=Release -c user.email=release@example.invalid -c tag.gpgSign=false \
      tag -a pi-dispatch-v1.9.0 -m reserved "$unrelated"
    retry_plan=$(jq -c '.pi_dispatch |= (.previous="2.0.0" | .version="2.1.0" | .resolved_version="2.1.0" | .tag="pi-dispatch-v2.1.0")' <<< "$retry_plan")
    retry_reservation
    succeeded
    grep -Fxq pi_dispatch_state=superseded "$work/outputs"
    grep -Fxq pi_envoy_state=reserved "$work/outputs"
    no_tag pi-dispatch-v2.1.0
    test "$(git -C "$origin" rev-parse 'refs/tags/pi-dispatch-v1.9.0^{commit}')" = "$unrelated"
    effects ''
    git -C "$origin" update-ref -d refs/tags/pi-dispatch-v1.9.0
    git -C "$origin" update-ref -d refs/tags/pi-dispatch-v2.0.0 "$other"
    git -C "$origin" update-ref -d refs/tags/pi-envoy-v1.2.3 "$sha"
  fi
  index=0
  cases=(listener-422 all-reserved first-release all-skipped malformed-plan wrong-family missing-embed stale-worker malformed-worker-proof occupied-listener occupied-worker)
  if [[ $part == listener-result ]]; then
    release_jobs=$(yq -o=json '.jobs' "$script_dir/../workflows/release.yaml")
    jq -e '[.[] | (.needs // []) | if type == "array" then .[] else . end] |
      index("report_listener_reservation_failure") == null' <<< "$release_jobs" >/dev/null
    cases=(listener-422 all-reserved listener-skipped missing-embed stale-worker occupied-listener occupied-worker)
  fi
  for case_name in "${cases[@]}"; do
    index=$((index + 1))
    version=4.0.$index
    legion_tag=legion-v$version listener_tag=legion-envoy-v$version pi_tag=pi-legion-v$version
    plan=$(jq -cn --arg version "$version" '
      def reserve($tag):
        {skip:"false", superseded:"false", version:$version, previous:"3.0.0",
         tag:($tag + "-v" + $version), notes:"true"};
      def skipped:
        {skip:"true", superseded:"false", version:"", previous:"3.0.0", tag:"", notes:"false"};
      {
        legion_targets:["linux/amd64"], legion:reserve("legion"), legion_envoy:reserve("legion-envoy"),
        pi_envoy:(skipped + {resolved_version:"3.0.0"}),
        pi_legion:(reserve("pi-legion") + {resolved_version:$version}),
        pi_dispatch:(skipped + {resolved_version:"3.0.0"}),
        claude_envoy:(skipped + {resolved_version:"3.0.0"}), envoy_infra:skipped,
        codex_envoy:(skipped + {resolved_version:"3.0.0"}),pi_cipher:(skipped + {resolved_version:"3.0.0"}),claude_code_cipher:(skipped + {resolved_version:"3.0.0"}),codex_cipher:(skipped + {resolved_version:"3.0.0"}),claude_code_dispatch:(skipped + {resolved_version:"3.0.0"}),codex_dispatch:(skipped + {resolved_version:"3.0.0"})
      }')
    main_at "$sha"
    checked_tip=$sha
    fault="api repos/example/project/git/refs --method POST -f ref=refs/tags/$listener_tag -f sha=$sha"
    case $case_name in
      all-reserved) fault='' ;;
      first-release)
        fault=''
        plan=$(jq -c '.legion.previous = "0.0.0" | .pi_legion.previous = "0.0.0"' <<< "$plan") ;;
      listener-skipped|all-skipped)
        fault=''
        plan=$(jq -c --arg scenario "$case_name" '
          def no_change: . + {skip:"true", version:"", tag:"", notes:"false"};
          .legion_envoy |= no_change |
          if $scenario == "all-skipped" then
            .legion |= no_change |
            .pi_legion |= (no_change | .previous = "0.0.0" | .resolved_version = "0.0.0")
          else . end
        ' <<< "$plan") ;;
      malformed-plan)
        git -C "$origin" update-ref "refs/tags/$legion_tag" "$other"
        plan=$(jq -c '.envoy_infra.skip = "unknown"' <<< "$plan") ;;
      wrong-family) plan=$(jq -c '.legion_envoy.tag = .legion.tag' <<< "$plan") ;;
      missing-embed)
        plan=$(jq -c '.pi_envoy.superseded = "true" | .pi_envoy.resolved_version = ""' <<< "$plan") ;;
      stale-worker) main_at "$unrelated" ;;
      malformed-worker-proof) checked_tip=malformed ;;
      occupied-listener) git -C "$origin" update-ref "refs/tags/$listener_tag" "$other" ;;
      occupied-worker)
        fault=''
        git -C "$origin" update-ref "refs/tags/$legion_tag" "$other" ;;
    esac
    : > "$work/outputs"
    : > "$work/summary"
    GITHUB_WORKSPACE="$checkout" GITHUB_OUTPUT="$work/outputs" GITHUB_STEP_SUMMARY="$work/summary" \
      PLAN="$plan" PLAN_ATTEMPT=1 GITHUB_RUN_ATTEMPT=1 CHECKED_TIP="$checked_tip" WORKER_RELEASE_KEY="$sha" FAULT="$fault" FAULT_ERROR='gh: Reference update failed (HTTP 422)' \
      attempt -eo pipefail -c "$reservation_step"
    final_plan=$(sed -n 's/^plan=//p' "$work/outputs")
    outputs=$(paste -sd, "$work/outputs")
    printf '%s exit=%s outputs=%s writes=%s\n' "$case_name" "$rc" "${outputs:-none}" "$(paste -sd, "$work/effects")"
    case $case_name in
      malformed-plan|wrong-family)
        refused
        test ! -s "$work/outputs"
        effects ''
        calls 0
        continue ;;
      occupied-listener)
        refused
        tag_is "$listener_tag" "$other"
        no_tag "$pi_tag"
        test -z "$final_plan"
        if [[ $part == listener-result ]]; then check_release_jobs failure false; fi
        continue ;;
      occupied-worker)
        succeeded
        tag_is "$legion_tag" "$other"
        tag_is "$listener_tag" "$sha"
        tag_is "$pi_tag" "$sha"
        jq -e '.legion.state == "failed" and (.legion | has("tag_object") | not) and
          .pi_legion.state == "reserved" and .legion_envoy.state == "reserved" and .worker_any_reserved == true' \
          <<< "$final_plan" >/dev/null
        if [[ $part == listener-result ]]; then
          signer_admission=$(yq -er '.jobs.publish.steps[] | select(.id == "validated") | .run' \
            "$script_dir/../workflows/worker-image.yaml")
          builds=$(jq -cn '
            def job($result): {result:$result,outputs:{}};
            {plan_and_reserve:(job("success") | .outputs.planned="true"),
             legion_build:job("skipped"), pi_envoy_build:job("skipped"), worker_image:job("skipped"),
             codex_envoy_build:job("skipped"),pi_cipher_build:job("skipped"),claude_code_cipher_build:job("skipped"),codex_cipher_build:job("skipped"),claude_code_dispatch_build:job("skipped"),codex_dispatch_build:job("skipped"),
        claude_envoy_build:job("skipped"), pi_dispatch_build:job("skipped"), pi_legion_build:job("success")}')
          PLAN="$final_plan" BUILDS="$builds" attempt -eo pipefail -c "$signer_admission"
          printf 'Signer admission for the independent Pi Legion build with failed Legion reservation, exit=%s\n' "$rc"
          succeeded
          effects ''
          check_release_jobs success false envoy_archive_build envoy_image_build envoy_publish intake_receiver_docker \
            merge_proofs_docker merge_window_docker pi_legion_build publish report_listener_reservation_failure
        fi
        continue ;;
      all-skipped)
        succeeded
        effects ''
        calls 0
        jq -e 'all(.legion, .legion_envoy, .pi_envoy, .pi_legion, .pi_dispatch, .claude_envoy, .envoy_infra; .state == "skipped") and
          .pi_legion.resolved_version == "0.0.0" and .worker_any_reserved == false' <<< "$final_plan" >/dev/null
        continue ;;
      all-reserved|first-release) tag_is "$listener_tag" "$sha" ;;
      listener-skipped) no_tag "$listener_tag" ;;
      *)
        said '(HTTP 422)'
        said "Origin has no tag $listener_tag after the reservation request."
        no_tag "$listener_tag"
        [[ $(grep -Fxc -- "$fault" "$work/calls") == 1 ]]
        succeeded
        grep -Fq "$listener_tag" "$work/summary"
        jq -e '.legion_envoy.state == "failed"' <<< "$final_plan" >/dev/null ;;
    esac
    tag_is "$pi_tag" "$sha"
    jq -e '.pi_legion.state == "reserved" and .worker_any_reserved == true' <<< "$final_plan" >/dev/null
    case $case_name in
      missing-embed)
        tag_is "$legion_tag" "$sha"
        jq -e '.legion.state == "reserved" and .legion_embed_ready == false' <<< "$final_plan" >/dev/null ;;
      stale-worker)
        no_tag "$legion_tag"
        jq -e '.legion.state == "deferred" and .worker_eligible == false' <<< "$final_plan" >/dev/null ;;
      malformed-worker-proof)
        no_tag "$legion_tag"
        jq -e '.legion.state == "deferred" and .worker_eligible == false and .worker_proof_failed == true' \
          <<< "$final_plan" >/dev/null
        grep -Fq 'The worker proof is unavailable.' "$work/summary" ;;
      *)
        tag_is "$legion_tag" "$sha"
        jq -e '.legion.state == "reserved" and .legion_embed_ready == true and .worker_eligible == true' \
          <<< "$final_plan" >/dev/null ;;
    esac
    if [[ $part == listener-result ]]; then
      case $case_name in
        listener-422)
          check_release_jobs success false legion_build pi_legion_build publish report_listener_reservation_failure worker_image
          check_release_jobs success true ;;
        all-reserved)
          check_release_jobs success false envoy_archive_build envoy_image_build envoy_publish intake_receiver_docker \
            legion_build merge_proofs_docker merge_window_docker pi_legion_build publish worker_image ;;
        listener-skipped)
          check_release_jobs success false envoy_image_build envoy_publish intake_receiver_docker legion_build merge_proofs_docker merge_window_docker \
            pi_legion_build publish worker_image ;;
        missing-embed|stale-worker)
          check_release_jobs success false pi_legion_build publish report_listener_reservation_failure ;;
      esac
    fi
  done
  echo 'PASS: the Listener reservation failure preserves independent reservations and all worker admission requirements'
  if [[ $part == listener-result ]]; then exit 0; fi

  for family in legion-v legion-envoy-v pi-envoy-v pi-legion-v pi-dispatch-v claude-envoy-v envoy-infra-v envoy-infra-aws-v; do
    suffix=''
    if [ "$family" = envoy-infra-aws-v ]; then suffix=-infra8591.1; fi
    early=${family}1.2.3$suffix late=${family}1.2.4$suffix
    main_at "$unrelated"
    reserve "$early"
    reserved
    effects "tag $early $sha"
    tag_is "$early" "$sha"

    main_at "$drifted"
    if [[ $family == legion-envoy-v || $family == envoy-infra-v || $family == pi-*-v || $family == claude-envoy-v ]]; then
      asset="$work/new.tar.gz"
      if [[ $family == pi-*-v || $family == claude-envoy-v ]]; then asset="$work/example.tgz"; fi
      sum=$(sha256sum < "$asset")
      mkdir -p "$work/reserved-$early"
      publish_reserved() {
        PLUGIN_RELEASES="$work/reserved-$early" PACKAGE_TAG_OBJECT="$sha" PACKAGE_DIGEST="${sum%% *}"           publish "$early" "$work/notes" "$asset"
      }
      publish_reserved
      refused
      said 'is no longer current before creation'
      effects ''
      tag_is "$early" "$sha"
      main_at "$unrelated"
      publish_reserved
      main_at "$drifted"
    else
      publish "$early" "$work/notes" "$work/new.tar.gz"
    fi
    succeeded
    effects "release $early $sha"
    tag_is "$early" "$sha"

    reserve "$late"
    said '(HTTP 403)'
    if [ "$family" = envoy-infra-aws-v ]; then
      refused
    else
      deferred
    fi
    effects ''
    no_tag "$late"
    publish "$late" "$work/notes" "$work/new.tar.gz"
    refused
    calls 0
  done
  echo 'PASS: early reservations preserve their exact tags and shared publication rechecks workflow drift'

  for object in "$sha" "$annotated" "$other" "$annotated_other"; do
    new_tags "$object"
    for name in "$tag" "$provider"; do
      reserve "$name"
      case $object in
        "$sha" | "$annotated") reserved ;;
        *) refused; said "$other" ;;
      esac
      calls 0
      tag_is "$name" "$object"
    done
  done
  sha=$unrelated reserve envoy-infra-aws-v1.2.3-infra8591.1
  refused
  said "$sha"
  main_at "$unrelated"
  new_tags
  git -C "$origin" update-ref "refs/tags/nested/refs/tags/$tag" "$annotated"
  reserve "$tag"
  reserved
  tag_is "$tag" "$sha"
  new_tags "$sha"
  git -C "$origin" update-ref "refs/heads/refs/tags/$tag" "$other"
  reserve "$tag"
  reserved
  calls 0
  new_tags "$other"
  git -C "$origin" update-ref "refs/tags/nested/refs/tags/$tag" "$annotated"
  reserve "$tag"
  refused
  tag_is "$tag" "$other"
  for name in widget-v1.2.3 legion-v01.2.3 pi-envoy-v1.02.3 pi-legion-v1.2.03 claude-envoy-v1.2 envoy-infra-v1.2.3-rc.1 \
    envoy-infra-aws-v1.2.3 envoy-infra-aws-v1.2.3-infra8591.0 envoy-infra-aws-v1.2.3-infra8591.01 \
    legion-v1.2.3/x $'legion-v1.2.3\n'; do
    reserve "$name"
    refused
    calls 0
  done
  echo 'PASS: only the exact tag of a known family at this source counts as reserved, and no tag moves'

  for object in "$sha" "$annotated" "$other"; do
    new_tags
    RACE=$object reserve "$tag"
    if [ "$object" = "$other" ]; then refused; said "$other"; else reserved; fi
    calls 1
    tag_is "$tag" "$object"
  done
  for created in absent moved unreadable; do
    new_tags
    CREATED=$created reserve "$tag"
    refused
    calls 1
    if [ "$created" = unreadable ]; then mv "$origin.away" "$origin"; fi
  done
  for created in invalid-json wrong-ref wrong-type wrong-sha; do
    new_tags
    CREATED=$created reserve "$tag"
    refused
    calls 1
    tag_is "$tag" "$sha"
  done
  new_tags
  sha=8888888888888888888888888888888888888888 reserve "$tag"
  refused
  mv "$origin" "$origin.away"
  reserve "$tag"
  mv "$origin.away" "$origin"
  refused
  calls 0
  echo 'PASS: a create race or a created tag is accepted only after an exact read of this source'

  for main in "$sha" "$unrelated"; do
    main_at "$main"
    FAULT='api */git/refs *' FAULT_ERROR='gh: workflow files changed (HTTP 403)' reserve "$tag"
    refused
  done
  main_at "$drifted"
  for error in 'gh: Bad credentials (HTTP 401)' 'gh: Not Found (HTTP 404)' 'gh: Validation Failed (HTTP 422)' \
    'gh: Too Many Requests (HTTP 429)' 'gh: proxy got (HTTP 403) upstream (HTTP 502)' 'gh: HTTP 403' \
    'error connecting to api.github.com'; do
    FAULT='api */git/refs *' FAULT_ERROR=$error reserve "$tag"
    refused
    calls 1
  done
  token='' reserve "$tag"
  refused
  main_read='api */git/ref/heads/main' source_read="api */contents/.github *$sha" drift_read="api */contents/.github *$drifted"
  FAULT=$main_read FAULT_ERROR='gh: Bad credentials (HTTP 401)' reserve "$tag"
  refused
  FAULT=$source_read FAULT_ERROR='gh: No commit found for the ref (HTTP 404)' reserve "$tag"
  refused
  FAULT=$drift_read FAULT_ERROR='gh: Service Unavailable (HTTP 503)' reserve "$tag"
  refused
  for body in '{' '{"message":"Not Found"}' '{"ref":"refs/heads/main","object":{"type":"commit","sha":"main"}}' \
    '{"ref":"refs/heads/main","object":{"type":"tag","sha":"'"$drifted"'"}}' \
    '{"ref":"refs/heads/main-old","object":{"type":"commit","sha":"'"$drifted"'"}}'; do
    FAULT=$main_read FAULT_BODY=$body reserve "$tag"
    refused
  done
  entry='{"name":"workflows","path":".github/workflows","type":"dir","sha":"'"$other"'"}'
  FAULT=$drift_read FAULT_BODY="[$entry]" reserve "$tag"
  deferred
  for body in '{' '{"message":"Not Found"}' '[]' "[$entry,$entry]" "[${entry/$other/changed}]" "[${entry/dir/file}]"; do
    FAULT=$drift_read FAULT_BODY=$body reserve "$tag"
    refused
  done
  no_tag "$tag"
  echo 'PASS: only a 403 with two complete, different workflow trees defers a reservation'
fi

if [[ $part =~ ^(all|publication)$ ]]; then
  main_at "$drifted"
  STATE=missing publish_npm
  succeeded
  effects "npm $work/example.tgz"
  STATE=published publish_npm
  succeeded
  effects ''
  STATE=published attempt "$script_dir/release-publish-npm.sh" example 1.2.4 "$work/example.tgz"
refused
calls 0
STATE=published attempt "$script_dir/release-publish-npm.sh" example 1.2.3 "$work/example.tgz" "$work/example.tgz"
refused
calls 0
for state in different multiple offline; do
    STATE=$state publish_npm
    [ "$rc" -ne 0 ]
    effects ''
  done

  for state in missing published offline crashed; do
    STATE=$state attempt "$script_dir/release-npm-package-exists.sh" example
    case $state in
      missing) [ "$rc|$out" = '0|false' ] ;;
      published) [ "$rc|$out" = '0|true' ] ;;
      *) [ "$rc|$out" = '1|' ]; said 'so whether it exists is unknown' ;;
    esac
    [ "$(<"$work/calls")" = 'view --json --prefer-online example name' ]
    effects ''
  done
  attempt "$script_dir/release-npm-package-exists.sh"
  [ "$rc|$out" = '2|' ]
  calls 0
  echo 'PASS: a package reads as absent from npm only on E404 for its name'

  new_tags "$sha"
  PLANTED_TARGET=$sha publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  said '(HTTP 403)'
  effects ''
  repository_read='api repos/example/project'
  release_list='api --paginate --slurp repos/example/project/releases?per_page=100'
  called "$repository_read"
  called "$release_list"
  called "release create $tag --repo example/project --verify-tag --title $tag --notes-file $work/notes $work/example.tgz"
  echo 'PASS: proved absence reaches the intended HTTP 403 from release creation'
  for error in 'gh: Service Unavailable (HTTP 503)' 'gh: proxy got (HTTP 404) upstream (HTTP 502)' \
    'upstream error mentioning (HTTP 404)' $'gh: upstream (HTTP 404)\ngh: Bad Gateway (HTTP 502)'; do
    FAULT='api */releases/tags/*' FAULT_ERROR=$error publish "$tag" "$work/notes" "$work/example.tgz"
    refused
    effects ''
    not_called "$repository_read"
    not_called "$release_list"
    no_release_request
  done
  FAULT=$repository_read FAULT_ERROR='gh: Resource not accessible by integration (HTTP 403)' \
    publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  said 'Could not establish draft visibility'
  called "$repository_read"
  not_called "$release_list"
  no_release_request
  effects ''
  for repository in '{"full_name":"example/project","permissions":{"push":false}}' \
    '{"full_name":"example/elsewhere","permissions":{"push":true}}'; do
    FAULT=$repository_read FAULT_BODY=$repository publish "$tag" "$work/notes" "$work/example.tgz"
    refused
    said 'Could not establish draft visibility'
    called "$repository_read"
    not_called "$release_list"
    no_release_request
    effects ''
  done
  FAULT=$release_list FAULT_ERROR='gh: Service Unavailable (HTTP 503)' publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  said 'Could not read a complete release listing'
  called "$release_list"
  no_release_request
  effects ''
  FAULT=$release_list FAULT_BODY='[[],[]]' publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  said 'Could not read a complete release listing'
  called "$release_list"
  no_release_request
  effects ''
  pages=$(jq -cn --arg tag "$tag" '
    [[range(100) | {id:(. + 1), tag_name:("legion-v1.0." + tostring), draft:false, prerelease:false}],
     [{id:101, tag_name:$tag, draft:true, prerelease:false}]]')
  FAULT=$release_list FAULT_BODY=$pages publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  said "Release $tag appears in the release listing."
  called "$release_list"
  no_release_request
  effects ''
  absent_pages=$(jq -c '.[1][0].tag_name = "legion-v1.1.0"' <<< "$pages")
  FAULT=$release_list FAULT_BODY=$absent_pages publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  effects "release $tag $sha"
  called "$release_list"
  called "release create $tag --repo example/project --verify-tag --title $tag --notes-file $work/notes $work/example.tgz"
  echo 'PASS: a complete paginated listing allows an absent release and refuses a same-tag draft on a later page'
  cmp "$work/notes" "$work/releases/$tag.notes"
  cmp "$work/example.tgz" "$work/releases/$tag/example.tgz"
  publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  effects ''
  no_release_request
  DRAFT=true publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  effects ''
  publish "$tag" "$work/notes" "$work/example.tgz" "$work/new.tar.gz"
  refused
  effects ''

  new_tags "$annotated"
  publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  effects "release $tag $sha"
  tag_is "$tag" "$annotated"

  new_tags "$annotated"
  main_at "$unrelated"
  CHECKED_TIP=$unrelated WORKER_TAG_OBJECT=$annotated ADVANCE_DURING_LOOKUP=$drifted \
    publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  said 'The worker proof no longer matches main before release creation.'
  [[ $(<"$work/scans") == release ]]
  [[ $(git -C "$origin" rev-parse refs/heads/main) == "$drifted" ]]
  tag_is "$tag" "$annotated"
  no_release_request
  effects ''

  main_at "$unrelated"
  CHECKED_TIP=$unrelated WORKER_TAG_OBJECT=$annotated publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  [[ $(<"$work/scans") == release ]]
  effects "release $tag $sha"
  called "release create $tag --repo example/project --verify-tag --title $tag --notes-file $work/notes $work/example.tgz"
  echo 'PASS: the guarded release rechecks main before creation before creating exactly one absent version'
  for object in '' "$other" "$annotated_other"; do
    new_tags ${object:+"$object"}
    if [ -z "$object" ]; then
      git -C "$origin" update-ref "refs/tags/nested/refs/tags/$tag" "$annotated"
      git -C "$origin" update-ref "refs/heads/refs/tags/$provider" "$sha"
    fi
    publish "$tag" "$work/notes" "$work/example.tgz"
    refused
    calls 0
    publish "$provider" "$work/notes" "$work/new.tar.gz"
    refused
    calls 0
  done
  new_tags "$sha"
  VANISH=true publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  effects ''
  no_tag "$tag"
  echo 'PASS: publication needs the exact existing tag, names no commit and never creates a tag'

  new_tags "$sha"
  mkdir "$work/releases/$provider"
  cp "$work/held/old.tar.gz" "$work/held/SHA256SUMS" "$work/releases/$provider/"
  publish "$provider" "$work/notes" "$work/old.tar.gz" "$work/changed/new.tar.gz"
  refused
  said 'checksum for new.tar.gz'
  effects ''
  publish "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
  succeeded
  effects "upload $provider new.tar.gz"
  cmp "$work/held/old.tar.gz" "$work/releases/$provider/old.tar.gz"
  cmp "$work/held/SHA256SUMS" "$work/releases/$provider/SHA256SUMS"
  publish "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
  succeeded
  effects ''

  new_tags "$sha"
  mkdir "$work/releases/$provider"
  cp "$work/held/old.tar.gz" "$work/releases/$provider/"
  publish "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
  succeeded
  effects "upload $provider new.tar.gz"$'\n'"upload $provider SHA256SUMS"
  cmp "$work/held/old.tar.gz" "$work/releases/$provider/old.tar.gz"
  cmp "$work/held/SHA256SUMS" "$work/releases/$provider/SHA256SUMS"

  new_tags "$sha"
  publish "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
  succeeded
  effects "release $provider $sha"
  (cd "$work" && sha256sum -- old.tar.gz new.tar.gz) | cmp - "$work/releases/$provider/SHA256SUMS"
  echo 'PASS: a provider release gains only its missing files, archives before checksums'

  main_at "$unrelated"
  git -C "$origin" for-each-ref --format='delete %(refname)' refs/tags | git -C "$origin" update-ref --stdin
  rm -rf "$work/releases"
  mkdir "$work/releases"

  guard pi-envoy-v
  refused
  guard pi-envoy-v --tag pi-envoy-v3.0.1
  refused
  said 're-run all jobs for a fresh plan'
  git -C "$origin" update-ref refs/tags/nested/refs/tags/pi-envoy-v3.0.1 "$sha"
  git -C "$origin" update-ref refs/heads/refs/tags/pi-envoy-v3.0.1 "$sha"
  guard pi-envoy-v --tag pi-envoy-v3.0.1
  refused
  no_tag pi-envoy-v3.0.1

  git -C "$origin" update-ref refs/tags/pi-envoy-v3.0.1 "$other"
  guard pi-envoy-v --tag pi-envoy-v3.0.1
  refused
  said 're-run all jobs for a fresh plan'
  git -C "$origin" update-ref refs/tags/pi-envoy-v3.0.1 "$annotated"
  for event_name in workflow_dispatch pull_request; do
    guard pi-envoy-v --tag pi-envoy-v3.0.1
    refused
  done
  unset event_name
  ref_name=refs/heads/topic guard pi-envoy-v --tag pi-envoy-v3.0.1
  refused
  guard pi-envoy-v --tag pi-legion-v3.0.1
  refused

  git -C "$origin" update-ref refs/tags/pi-envoy-v3.0.2 "$unrelated"
  guard pi-envoy-v --tag pi-envoy-v3.0.1
  succeeded
  [ "$out" = current=true ]
  summary ''
  mkdir "$work/releases/pi-envoy-v3.0.2"
  for visibility in draft prerelease; do
    : > "$work/releases/pi-envoy-v3.0.2.$visibility"
    guard pi-envoy-v --tag pi-envoy-v3.0.1
    succeeded
    [ "$out" = current=true ]
    rm "$work/releases/pi-envoy-v3.0.2.$visibility"
  done
  for error in 'gh: proxy got (HTTP 404) upstream (HTTP 502)' 'upstream error mentioning (HTTP 404)' \
    $'gh: upstream (HTTP 404)\ngh: Bad Gateway (HTTP 502)'; do
    FAULT='api */releases/tags/pi-envoy-v3.0.2*' FAULT_ERROR=$error guard pi-envoy-v --tag pi-envoy-v3.0.1
    refused
  done
  guard pi-envoy-v --tag pi-envoy-v3.0.1
  succeeded
  [ "$out" = current=false ]
  said 're-run all jobs for a fresh plan'
  summary "pi-envoy-v3.0.1 is not published: public release pi-envoy-v3.0.2 at $unrelated supersedes source $sha."

  git -C "$origin" update-ref refs/tags/pi-legion-v4.0.1 "$sha"
  git -C "$origin" update-ref refs/tags/pi-legion-v4.1.0 "$other"
  guard pi-legion-v --tag pi-legion-v4.0.1
  succeeded
  [ "$out" = current=true ]
  mkdir "$work/releases/pi-legion-v4.1.0"
  guard pi-legion-v --tag pi-legion-v4.0.1
  succeeded
  [ "$out" = current=false ]

  git -C "$origin" update-ref refs/tags/legion-v5.0.1 "$sha"
  git -C "$origin" update-ref refs/tags/legion-v4.9.0 "$unrelated"
  mkdir "$work/releases/legion-v4.9.0"
  guard legion-v --tag legion-v5.0.1
  succeeded
  [ "$out" = current=false ]
  FAIL_ANCESTRY=true guard legion-v --tag legion-v5.0.1
  refused
  [ "$rc" -eq 71 ]
  main_at "$other"
  guard legion-v --tag legion-v5.0.1
  refused
  said 'is not an ancestor of main'
  main_at "$unrelated"

  git -C "$checkout" remote set-url origin "$work/absent.git"
  guard legion-v --tag legion-v5.0.1
  git -C "$checkout" remote set-url origin "$origin"
  refused
  effects ''
  git -C "$origin" update-ref refs/tags/envoy-infra-aws-v9.9.9-infra8591.1 "$unrelated"
  mkdir "$work/releases/envoy-infra-aws-v9.9.9-infra8591.1"
  guard envoy-infra-aws-v --tag envoy-infra-aws-v5.0.1-infra8591.1
  refused
  git -C "$origin" update-ref refs/tags/envoy-infra-aws-v5.0.1-infra8591.1 "$sha"
  guard envoy-infra-aws-v --tag envoy-infra-aws-v5.0.1-infra8591.1
  succeeded
  [ "$out" = current=true ]
  calls 0
  effects ''
  echo 'PASS: the read-only guard requires an exact main-push tag on main and refuses unreadable ancestry or newer public releases'
fi

