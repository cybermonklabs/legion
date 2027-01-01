#!/usr/bin/env bash
set -euo pipefail

part=${1:-all}
[[ $# -le 1 && $part =~ ^(all|reservation|bash-3|publication)$ ]] || {
  echo 'usage: release-publish.test.sh [reservation|bash-3|publication]' >&2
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
mkdir -p "$work/held-tag/package"
printf '{"name":"example","version":"1.2.3","publishConfig":{"tag":"held"}}\n' > "$work/held-tag/package/package.json"
tar -czf "$work/example-held.tgz" -C "$work/held-tag" package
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
call="gh $*"
origin() { git -C "$ORIGIN" "$@"; }
refuse() { printf 'gh: %s\n' "$1" >&2; exit 1; }
unmodeled() { printf '%s\n' "$call" | tee -a "$UNMODELED" | sed 's/^/the gh fake does not model: /' >&2; exit 2; }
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
declare -A field=() seen=()
if [ "$1" = api ]; then
  (( $# % 2 == 0 )) || unmodeled
  for ((i = 3; i < $#; i += 2)); do
    value=$((i + 1))
    value=${!value}
    option=${!i}
    [ "$option" != -f ] || option="-f ${value%%=*}"
    [ -z "${seen[$option]:-}" ] || unmodeled
    seen[$option]=1
    case ${!i} in
      --method) requested=$value ;;
      -f) field[${value%%=*}]=${value#*=}; method=POST ;;
      --jq) jq_expr=$value ;;
      *) unmodeled ;;
    esac
  done
fi
method=${requested:-$method}
case "$1 $2" in
  'api repos/example/project/git/refs')
    ref=${field[ref]} source=${field[sha]}
    [[ $method == POST && $ref == refs/tags/* ]] || unmodeled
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
    [ "$method" = GET ] || unmodeled
    printf '{"ref":"refs/heads/main","object":{"type":"commit","sha":"%s"}}\n' "$(origin rev-parse refs/heads/main)" ;;
  'api repos/example/project/contents/.github')
    [ "$method" = GET ] || unmodeled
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
    [[ $3 == --repo && $6 == --dir && $# -ge 9 && $(($# % 2)) == 1 ]] || unmodeled
    for ((i = 8; i < $#; i += 2)); do [ "${!i}" = --pattern ] || unmodeled; done
    mkdir -p "$7"
    for ((i = 9; i <= $#; i += 2)); do cp "$RELEASES/$5/${!i}" "$7/" || exit 2; done ;;
  'release upload')
    [[ $3 == --repo && $# -ge 6 ]] || unmodeled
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
        --verify-tag | --target | --notes-file | --repo | --title)
          [ -z "${seen[$1]:-}" ] || unmodeled
          seen[$1]=1 ;;
      esac
      case $1 in
        --verify-tag) verify=true; shift ;;
        --target) target=$2; shift 2 ;;
        --notes-file) notes=$2; shift 2 ;;
        --repo | --title) shift 2 ;;
        -*) unmodeled ;;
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
  *) unmodeled ;;
esac
SH
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CALLS"
unmodeled() { printf '%s\n' "npm $*" | tee -a "$UNMODELED" | sed 's/^/the npm fake does not model: /' >&2; exit 2; }
for setting in "${npm_config_offline:-}" "${NPM_CONFIG_OFFLINE:-}" "${npm_config_prefer_offline:-}" "${NPM_CONFIG_PREFER_OFFLINE:-}"; do
  [ -z "$setting" ] || unmodeled "$@" '(npm told to answer from its cache)'
done
name='(@[a-z0-9._-]+/)?[a-z0-9._-]+'
# The scenario's registry, NPM_REGISTRY: for each package name it holds, the one version the
# scenario asks about, that version's state, and the text npm gives for the package's dist-tags.
# A read or a publication of any other package or version is refused.
holds() { jq -e --arg package "$1" --arg version "$2" 'has($package) and ($version == "" or .[$package].version == $version)' "$NPM_REGISTRY" > /dev/null; }
field() { jq -r --arg package "$1" --arg field "$2" '.[$package][$field]' "$NPM_REGISTRY"; }
if [[ $# == 5 && $1 == view && $2 == --json && $3 == --prefer-online ]]; then
  case $5 in
    dist.integrity) [[ $4 =~ ^$name@[0-9][^@]*$ ]] || unmodeled "$@"; package=${4%@*} version=${4##*@} ;;
    name | dist-tags) [[ $4 =~ ^$name$ ]] || unmodeled "$@"; package=$4 version= ;;
    *) unmodeled "$@" ;;
  esac
  holds "$package" "$version" || unmodeled "$@" "(the scenario's registry holds no $package${version:+@$version})"
  if [ "$5" = dist-tags ]; then
    reads=$(($(<"$NPM_READS") + 1))
    printf '%s\n' "$reads" > "$NPM_READS"
    tags=$(field "$package" dist-tags) published=
    if [ -s "$NPM_PUBLISHED" ] && [ "$reads" -gt "$STALE_READS" ]; then
      read -r published tag version < "$NPM_PUBLISHED"
    fi
    if [ "$published" = "$package" ]; then
      printf '%s\n' "${tags:-null}" | jq -c --arg tag "$tag" --arg version "$version" '(. // {}) + {($tag): $version}'
    else
      printf '%s\n' "$tags"
    fi
    exit 0
  fi
  state=$(field "$package" state)
  case "$state" in
    published) if [ "$5" = name ]; then printf '"%s"\n' "$4"; else printf '"%s"\n' "$INTEGRITY"; fi ;;
    different) echo '"sha512-different"' ;;
    missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
    offline) echo '{"error":{"code":"E503"}}'; exit 1 ;;
    crashed) echo 'npm error a failure with no JSON answer' >&2; exit 1 ;;
    *) unmodeled "$@" "(state $state)" ;;
  esac
  exit 0
fi
if [[ $# == 8 && "$1 $2 $3 $4 $5 $6" == 'publish --ignore-scripts --access public --provenance --tag' && $7 =~ ^[a-z][a-z0-9-]*$ && -f $8 ]]; then
  manifest=$(tar -xOf "$8" package/package.json)
  package=$(jq -r .name <<< "$manifest") version=$(jq -r .version <<< "$manifest")
  holds "$package" "$version" || unmodeled "$@" "(the scenario's registry holds no $package@$version)"
  printf '%s %s %s\n' "$package" "$7" "$version" > "$NPM_PUBLISHED"
  printf 'npm %s\n' "$8" >> "$EFFECTS"
  exit 0
fi
unmodeled "$@"
SH
cat > "$work/bin/git" <<'SH'
#!/usr/bin/env bash
if [ "${FAIL_ANCESTRY:-false}" = true ] && [ "${1:-}" = rev-list ]; then exit 71; fi
exec "$REAL_GIT" "$@"
SH
chmod +x "$work/bin/"*
integrity="sha512-$(openssl dgst -sha512 -binary "$work/example.tgz" | openssl base64 -A)"
held_integrity="sha512-$(openssl dgst -sha512 -binary "$work/example-held.tgz" | openssl base64 -A)"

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
  : > "$work/unmodeled"
  : > "$work/npm-published"
  echo 0 > "$work/npm-reads"
  # The registry holds example 1.2.3, in the scenario's STATE, with the scenario's dist-tags (TAGS).
  jq -cn --arg state "${STATE-}" --arg tags "${TAGS-}" '{example: {version: "1.2.3", state: $state, "dist-tags": $tags}}' > "$work/npm-registry"
  rc=0
  out=$(trap - ERR; cd "$checkout" && env -u STATE -u TAGS PATH="$work/bin:$PATH" GH_TOKEN="${token-fixture}" GITHUB_REPOSITORY=example/project \
    GITHUB_EVENT_NAME="${event_name-push}" GITHUB_REF="${ref_name-refs/heads/main}" \
    GITHUB_SHA="$sha" INTEGRITY="$integrity" OTHER="$other" \
    STALE_READS="${STALE_READS-0}" RELEASE_NPM_TAG_WAIT=0 NPM_REGISTRY="$work/npm-registry" \
    NPM_PUBLISHED="$work/npm-published" NPM_READS="$work/npm-reads" UNMODELED="$work/unmodeled" \
    ORIGIN="$origin" RELEASES="$work/releases" CALLS="$work/calls" EFFECTS="$work/effects" \
    GITHUB_STEP_SUMMARY="$work/summary" bash "$script_dir/$script" "$@" 2> "$work/err") || rc=$?
  if [ -s "$work/unmodeled" ]; then
    printf 'FAIL: %s called a fake in a form the fake does not model:\n' "$script" >&2
    cat "$work/unmodeled" >&2
    return 1
  fi
}
reserve() { attempt release-create.sh --reserve "$1"; }
publish() { attempt release-create.sh "$@"; }
publish_npm() { attempt release-publish-npm.sh example 1.2.3 "$work/${1:-example}.tgz"; }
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
  for family in legion-v legion-cli-v legion-envoy-v pi-envoy-v pi-legion-v pi-dispatch-v claude-envoy-v envoy-infra-v envoy-infra-aws-v; do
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

if [[ $part =~ ^(all|bash-3)$ ]]; then
  # The no-credential tripwire under GNU Bash 3.2 itself: the Debian build that
  # //bazel/tools:bash_3_2 pins (bazel/deb/bash-3.2.lock.json), for Linux x86_64 alone. There a
  # construct of a later Bash in the tripwire's branch is a syntax error, and a builtin or option
  # that Bash 3.2 lacks fails when the branch runs it.
  bash3=${LEGION_TEST_BASH_3_2:-}
  if [ -z "$bash3" ]; then
    echo 'FAIL: the bash-3 part runs GNU Bash 3.2 from LEGION_TEST_BASH_3_2, which is not set (bazel test //:release_bash_3_tripwire_test sets it)' >&2
    exit 1
  fi
  # shellcheck disable=SC2016
  [ "$("$bash3" -c 'echo "${BASH_VERSINFO[0]}.${BASH_VERSINFO[1]}"')" = 3.2 ]
  home=$work/bash-3-home
  mkdir "$home"
  tripwire() {
    cd "$home" && env -i PATH="$PATH" HOME="$home" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null "$@" \
      "$bash3" "$script_dir/release-push.sh" no-credential
  }
  rc=0
  out=$(trap - ERR; tripwire GIT_SSH_COMMAND=fixture) || rc=$?
  [ "$rc" -eq 1 ]
  grep -Fxq '::error::GIT_SSH_COMMAND is set' <<< "$out"
  rc=0
  out=$(trap - ERR; tripwire) || rc=$?
  [ "$rc" -eq 0 ]
  grep -Fxq 'no credential reachable' <<< "$out"
  echo 'PASS: the no-credential tripwire runs under GNU Bash 3.2, and there refuses a credential variable'
fi

if [[ $part =~ ^(all|publication)$ ]]; then
  main_at "$sha"
  cli_tag=legion-cli-v3.4.5
  git -C "$origin" update-ref "refs/tags/$cli_tag" "$sha"
  guard legion-cli-v --tag "$cli_tag"
  [ "$rc|$out" = '0|current=true' ]
  guard legion-cli-v --tag legion-v3.4.5
  refused
  said 'is not a valid legion-cli-v release tag'

  main_at "$drifted"
  STATE=missing publish_npm
  succeeded
  effects "npm $work/example.tgz"
  calls 2
  [ "$(<"$work/npm-published")" = 'example latest 1.2.3' ]
  STATE=published publish_npm
  succeeded
  effects ''
  for state in different offline; do
    STATE=$state publish_npm
    [ "$rc" -ne 0 ]
    effects ''
  done
  echo 'PASS: a package of floating commands publishes under latest'

  STATE=missing TAGS='{"latest":"1.2.2","held":"1.2.1"}' publish_npm example-held
  succeeded
  effects "npm $work/example-held.tgz"
  [ "$(<"$work/npm-published")" = 'example held 1.2.3' ]
  [ "$(grep dist-tags "$work/calls")" = 'view --json --prefer-online example dist-tags' ]
  [ "$out" = 'example@1.2.3 is under the npm dist-tag held; latest is 1.2.2.' ]
  STATE=missing STALE_READS=3 TAGS='{"latest":"1.2.2","held":"1.2.1"}' publish_npm example-held
  succeeded
  [ "$(grep -c dist-tags "$work/calls")" = 4 ]
  STATE=missing TAGS='{"latest":"1.2.3","held":"1.2.1"}' publish_npm example-held
  refused
  said 'example@1.2.3 is held from floating updates, but the npm dist-tag latest names it.'
  STATE=missing STALE_READS=12 TAGS='{"latest":"1.2.2","held":"1.2.1"}' publish_npm example-held
  refused
  said 'so whether latest names it is unknown'
  [ "$(grep -c dist-tags "$work/calls")" = 12 ]
  plain_integrity=$integrity integrity=$held_integrity
  STATE=published TAGS='{"latest":"1.2.3","held":"1.2.4"}' publish_npm example-held
  [ "$rc" -ne 0 ]
  effects ''
  said 'but the npm dist-tag latest names it'
  STATE=published TAGS='{"latest":"1.2.2","held":"1.2.4"}' publish_npm example-held
  succeeded
  effects ''
  for empty in '' 'null' '{}'; do
    STATE=published TAGS=$empty publish_npm example-held
    [ "$rc" -ne 0 ]
    effects ''
    said 'npm returned no dist-tag latest'
  done
  integrity=$plain_integrity
  echo 'PASS: a held package publishes under its dist-tag and fails when latest names it'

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

