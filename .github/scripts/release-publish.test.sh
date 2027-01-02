#!/usr/bin/env bash
set -euo pipefail

part=${1:-all}
[[ $# -le 1 && $part =~ ^(all|reservation|publication)$ ]] || {
  echo 'usage: release-publish.test.sh [reservation|publication]' >&2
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
commit() {
  printf '%s\n' "$1" > "$checkout/.github/workflows/release.yaml"
  printf '%s\n' "$2" > "$checkout/source"
  git -C "$checkout" add -A
  git -C "$checkout" commit -q -m "$2"
  git -C "$checkout" rev-parse HEAD
}
other=$(commit 'name: Release' 'an earlier source')
sha=$(commit 'name: Release' 'the release source')
unrelated=$(commit 'name: Release' 'a later source')
drifted=$(commit 'name: Release again' 'a later workflow')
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
    [ -d "$RELEASES/$tag" ] || refuse 'Not Found (HTTP 404)'
    draft=${DRAFT:-false} prerelease=${PRERELEASE:-false}
    [ ! -e "$RELEASES/$tag.draft" ] || draft=true
    [ ! -e "$RELEASES/$tag.prerelease" ] || prerelease=true
    body=$((cd "$RELEASES/$tag" && ls -A) |
      jq -Rn --argjson draft "$draft" --argjson prerelease "$prerelease" \
        '{draft: $draft, prerelease: $prerelease, assets: [inputs | {name: .}]}')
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
    case "$STATE" in
      published) if [ "$5" = name ]; then printf '"%s"\n' "$4"; else printf '"%s"\n' "$INTEGRITY"; fi ;;
      processing)
        views=$(($(cat "$VIEWS") + 1))
        printf '%s\n' "$views" > "$VIEWS"
        if [ "$views" -lt "$VISIBLE_AFTER" ]; then echo '{"error":{"code":"E404"}}'; exit 1; fi
        printf '"%s"\n' "$INTEGRITY" ;;
      different) printf '"%s"\n' "$DIFFERENT" ;;
      failing) printf '"%s"\n' "$INTEGRITY"; exit 1 ;;
      missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
      offline) echo '{"error":{"code":"E503"}}'; exit 1 ;;
      crashed) echo 'npm error a failure with no JSON answer' >&2; exit 1 ;;
    esac ;;
  'publish --ignore-scripts')
    [[ " $* " == *' --access public '* && " $* " == *' --provenance '* ]] || exit 2
    case ${PUBLISH:-accepted} in
      staged)
        printf 'npm error code E409\nnpm error 409 Conflict - PUT https://registry.npmjs.org/example - Cannot publish over previously staged version "1.2.3".\n' >&2
        exit 1 ;;
      refused)
        printf 'npm error code E403\nnpm error 403 Forbidden - PUT https://registry.npmjs.org/example\n' >&2
        exit 1 ;;
      conflict)
        printf 'npm error code E409\nnpm error 409 Conflict - PUT https://registry.npmjs.org/example - Document update conflict.\n' >&2
        exit 1 ;;
      mislabeled)
        printf 'npm notice package/Cannot publish over previously staged version.txt\nnpm error code E403\nnpm error 403 Forbidden - Cannot publish over previously staged version "1.2.3".\n' >&2
        exit 1 ;;
      republished)
        printf 'npm error code E403\nnpm error 403 403 Forbidden - PUT https://registry.npmjs.org/example - You cannot publish over the previously published versions: 1.2.3.\n' >&2
        exit 1 ;;
      duplicate)
        printf 'npm error You cannot publish over the previously published versions: 1.2.3.\n' >&2
        exit 1 ;;
    esac
    printf 'npm %s\n' "${!#}" >> "$EFFECTS" ;;
  *) exit 2 ;;
esac
SH
cat > "$work/bin/git" <<'SH'
#!/usr/bin/env bash
if [ "${FAIL_ANCESTRY:-false}" = true ] && [ "${1:-}" = rev-list ]; then exit 71; fi
exec "$REAL_GIT" "$@"
SH
sleep() {
  printf '%s\n' "$1" >> "$SLEPT"
  printf '%s\n' "$(($(<"$CLOCK") + $1))" > "$CLOCK"
}
date() { if [ "$*" = +%s ]; then printf '%s\n' "$(<"$CLOCK")"; else command date "$@"; fi; }
timeout() {
  printf '%s\n' "$1" >> "$LIMITS"
  [[ -d ${npm_config_cache:-} && $npm_config_cache != "$HOME/.npm" ]] || return 99
  shift
  "$@"
}
export -f sleep date timeout
chmod +x "$work/bin/"*
integrity="sha512-$(openssl dgst -sha512 -binary "$work/example.tgz" | openssl base64 -A)"
different="sha512-$(printf 'other bytes' | openssl dgst -sha512 -binary | openssl base64 -A)"

out='' rc=0
: > "$work/err"
set -E
trap 'echo "FAIL: line $LINENO${FUNCNAME:+ called from line ${BASH_LINENO[0]}}: exit $rc, stdout: $out" >&2; cat "$work/err" >&2' ERR
attempt() {
  local script=$1
  shift
  : > "$work/calls"
  : > "$work/effects"
  : > "$work/summary"
  rc=0
  out=$(trap - ERR; cd "$checkout" && env PATH="$work/bin:$PATH" GH_TOKEN="${token-fixture}" GITHUB_REPOSITORY=example/project \
    GITHUB_EVENT_NAME="${event_name-push}" GITHUB_REF="${ref_name-refs/heads/main}" \
    GITHUB_SHA="$sha" INTEGRITY="$integrity" DIFFERENT="$different" OTHER="$other" \
    ORIGIN="$origin" RELEASES="$work/releases" CALLS="$work/calls" EFFECTS="$work/effects" \
    CLOCK="$work/clock" SLEPT="$work/slept" VIEWS="$work/views" LIMITS="$work/limits" \
    GITHUB_STEP_SUMMARY="$work/summary" bash "$script_dir/$script" "$@" 2> "$work/err") || rc=$?
}
reserve() { attempt release-create.sh --reserve "$1"; }
publish() { attempt release-create.sh "$@"; }
publish_npm() { attempt release-publish-npm.sh example 1.2.3 "$work/example.tgz"; }
await_npm() {
  printf '%s\n' "${clock:-0}" > "$work/clock"
  printf '0\n' > "$work/views"
  : > "$work/slept"
  : > "$work/limits"
  attempt release-publish-npm.sh --await example "${1-1.2.3}" "$work/example.tgz"
}
slept() { [ "$(paste -sd ' ' "$work/slept")" = "$1" ]; }
limits() { [ "$(paste -sd ' ' "$work/limits")" = "$1" ]; }
guard() { attempt release-current-source.sh "$@"; }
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
said() { grep -qF -- "$1" "$work/err"; }
summary() { [ "$(<"$work/summary")" = "$1" ]; }

if [[ $part =~ ^(all|reservation)$ ]]; then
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
    publish "$early" "$work/notes" "$work/new.tar.gz"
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
  echo 'PASS: an early reservation publishes after workflow drift; a late one defers, or fails for the provider'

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
  for state in different offline; do
    STATE=$state publish_npm
    [ "$rc" -ne 0 ]
    effects ''
  done
  STATE=missing PUBLISH=staged publish_npm
  succeeded
  effects ''
  said 'npm already holds example@1.2.3 from an earlier upload'
  for refusal in republished duplicate; do
    printf '0\n' > "$work/views"
    STATE=processing VISIBLE_AFTER=2 PUBLISH=$refusal publish_npm
    succeeded
    effects ''
    calls 3
    said 'npm began to serve example@1.2.3 with the bytes of example.tgz during this upload'
  done
  for refusal in refused conflict mislabeled republished duplicate; do
    STATE=missing PUBLISH=$refusal publish_npm
    [ "$rc" -ne 0 ]
    effects ''
  done
  echo 'PASS: an upload that npm still processes counts as sent, and any other refusal fails'

  STATE=published await_npm
  succeeded
  calls 1
  slept ''
  limits '60'
  STATE=processing VISIBLE_AFTER=4 await_npm
  succeeded
  [ "$(sort -u "$work/calls")" = 'view --json --prefer-online example@1.2.3 dist.integrity' ]
  calls 4
  slept '5 10 20'
  limits '60 60 60 60'
  effects ''
  echo "PASS: an await asks npm again, less often each time, until npm serves the archive's bytes"

  STATE=missing await_npm
  refused
  slept "5 10 20$(printf ' 30%.0s' {1..18}) 25"
  limits "$(printf '60 %.0s' {1..20})55 30 30"
  said 'npm did not serve example@1.2.3 with the bytes of example.tgz by 1970-01-01T00:10:00Z (last answer: E404)'
  effects ''
  for state in missing offline crashed failing; do
    clock=1000 STATE=$state RELEASE_NPM_AWAIT_UNTIL=1040 await_npm
    refused
    slept '5 10 20 5'
    limits '40 35 30 30 30'
  done
  clock=1000 STATE=missing RELEASE_NPM_AWAIT_UNTIL=900 await_npm
  refused
  calls 1
  slept ''
  limits '30'
  clock=1000 STATE=published RELEASE_NPM_AWAIT_UNTIL=900 await_npm
  succeeded
  calls 1
  echo 'PASS: an await gives up at RELEASE_NPM_AWAIT_UNTIL, else ten minutes on, and bounds each question to npm by it'

  STATE=different await_npm
  refused
  calls 1
  slept ''
  said 'different bytes'
  for deadline in soon 09 0 0999 1234567890123; do
    STATE=published RELEASE_NPM_AWAIT_UNTIL=$deadline await_npm
    [ "$rc" -eq 2 ]
    calls 0
    said 'RELEASE_NPM_AWAIT_UNTIL must be a time in seconds since 1970'
  done
  STATE=published await_npm 1.2.4
  [ "$rc" -ne 0 ]
  calls 0
  for arguments in 'example 1.2.3 ARCHIVE --await' '--await example 1.2.3 ARCHIVE ARCHIVE' 'example 1.2.3'; do
    read -ra words <<< "${arguments//ARCHIVE/$work/example.tgz}"
    STATE=missing attempt release-publish-npm.sh "${words[@]}"
    [ "$rc" -eq 2 ]
    calls 0
    effects ''
  done
  echo 'PASS: an await fails at once on other bytes on npm, a malformed deadline, an archive of another version or other arguments'

  for state in missing published offline crashed; do
    STATE=$state attempt release-npm-package-exists.sh example
    case $state in
      missing) [ "$rc|$out" = '0|false' ] ;;
      published) [ "$rc|$out" = '0|true' ] ;;
      *) [ "$rc|$out" = '1|' ]; said 'so whether it exists is unknown' ;;
    esac
    [ "$(<"$work/calls")" = 'view --json --prefer-online example name' ]
    effects ''
  done
  attempt release-npm-package-exists.sh
  [ "$rc|$out" = '2|' ]
  calls 0
  echo 'PASS: a package reads as absent from npm only on E404 for its name'

  new_tags "$sha"
  PLANTED_TARGET=$sha publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  said '(HTTP 403)'
  effects ''
  for error in 'gh: Service Unavailable (HTTP 503)' 'gh: proxy got (HTTP 404) upstream (HTTP 502)' \
    'upstream error mentioning (HTTP 404)' $'gh: upstream (HTTP 404)\ngh: Bad Gateway (HTTP 502)'; do
    FAULT='api */releases/tags/*' FAULT_ERROR=$error publish "$tag" "$work/notes" "$work/example.tgz"
    refused
    effects ''
  done
  publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  effects "release $tag $sha"
  cmp "$work/notes" "$work/releases/$tag.notes"
  cmp "$work/example.tgz" "$work/releases/$tag/example.tgz"
  publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  effects ''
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

