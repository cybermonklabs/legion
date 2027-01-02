#!/usr/bin/env bash
set -euo pipefail

if [[ -n ${RELEASE_SOURCE_CHECK_SECONDS:-} ]]; then
  [[ $RELEASE_SOURCE_CHECK_SECONDS =~ ^[1-9][0-9]?$ ]] || exit 2
  exec env -u RELEASE_SOURCE_CHECK_SECONDS timeout --kill-after=2s "$RELEASE_SOURCE_CHECK_SECONDS" "$0" "$@"
fi

refuse() {
  printf '%s\n' "$1" >&2
  exit 1
}

gh_http_status() {
  local err pattern='^gh: .* \(HTTP ([0-9]{3})\)$'
  err=$(<"$1")
  if [[ $err != *$'\n'* && $err =~ $pattern ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  fi
}

is_ancestor() {
  local status=0
  git merge-base --is-ancestor "$1" "$2" || status=$?
  [ "$status" -le 1 ] || exit "$status"
  return "$status"
}

tag_records() {
  jq -Rsec --arg ref "$1" --arg scope "$2" '
    def fail: error("invalid remote tag records");
    def own_ref:
      if $scope == "family" then startswith($ref) else . == $ref end;
    def requested_ref:
      own_ref or (if $scope == "family" then contains("/" + $ref) else endswith("/" + $ref) end);
    def valid_ref:
      . as $name |
      (["..", "@{", "//", "~", ":", "?", "*", "[", "\\"] | all(.[]; . as $bad | $name | contains($bad) | not)) and
      (endswith(".") | not) and
      (split("/") | all(.[]; length > 0 and (startswith(".") or endswith(".lock") | not)));
    if . == "" then []
    elif endswith("\n") then split("\n") | .[:-1] | map(split("\t"))
    else fail end
    | if all(.[]; length == 2 and (.[0] | test("\\A[0-9a-f]{40}\\z")) and
          (.[1] | test("\\Arefs/tags/[^\\x00-\\x20\\x7f^]+(?:\\^\\{\\})?\\z") and
            (rtrimstr("^{}") | valid_ref and requested_ref)))
      then . else fail end
    | group_by(.[1] | rtrimstr("^{}"))
    | map((.[0][1] | rtrimstr("^{}")) as $name |
        [ .[] | select(.[1] == $name) | .[0] ] as $direct |
        [ .[] | select(.[1] == ($name + "^{}")) | .[0] ] as $peeled |
        if ($direct | length) == 1 and ($peeled | length) <= 1 then
          {key: $name, value: [$direct[0], ($peeled[0] // $direct[0])]}
        else fail end)
    | map(select(.key | own_ref)) | from_entries
  '
}

if [[ ${1:-} == --tag-records ]]; then
  [[ $# == 2 && $2 == refs/tags/* ]] || refuse 'Expected one exact tag ref.'
  tag_records "$2" exact
  exit
fi

if [[ ${1:-} == --tag-family-records ]]; then
  [[ $# == 2 && $2 == refs/tags/?* ]] || refuse 'Expected a tag family prefix.'
  tag_records "$2" family
  exit
fi

if [[ ${1:-} == --newer-reservations ]]; then
  [[ $# == 1 && $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]] || refuse 'Expected the original source commit.'
  history=()
  if [[ $(git rev-parse --is-shallow-repository) == true ]]; then history+=(--unshallow); fi
  git fetch --quiet --filter=tree:0 --no-tags "${history[@]}" origin +refs/heads/main:refs/remotes/origin/main
  main=$(git rev-parse --verify 'FETCH_HEAD^{commit}')
  is_ancestor "$GITHUB_SHA" "$main" || refuse 'The planned source is no longer on main.'
  newer=$(git rev-list --ancestry-path "$GITHUB_SHA..$main")
  [[ -n $newer ]] || exit 0
  declare -A descendants=()
  while IFS= read -r commit; do descendants[$commit]=1; done <<< "$newer"
  rows=$(git ls-remote --tags origin 'refs/tags/*-v*' | tag_records refs/tags/ family |
    jq -r 'to_entries[] | .value[1] as $commit | .key |
      capture("\\Arefs/tags/(?<family>legion|legion-envoy|pi-envoy|pi-legion|pi-dispatch|claude-envoy|codex-envoy|pi-cipher|claude-code-cipher|codex-cipher|claude-code-dispatch|codex-dispatch|envoy-infra)-v(0|[1-9][0-9]*)([.](0|[1-9][0-9]*)){2}\\z") |
      [(.family | gsub("-"; "_")), $commit] | @tsv')
  while IFS=$'\t' read -r family commit; do
    if [[ -n $commit && -n ${descendants[$commit]:-} ]]; then printf '%s\n' "$family"; fi
  done <<< "$rows"
  exit 0
fi

exact_tag_records() {
  git ls-remote --tags origin "$1" "$1^{}" | tag_records "$1" exact
}

# A tag lookup can return 404 for a draft. Require a complete writer view.
release_matches() {
  local repo=$1 tag=$2
  if ! gh api "repos/$repo" | jq -se --arg repo "$repo" '
    length == 1 and (.[0] | .full_name == $repo and .permissions.push == true)
  ' >/dev/null; then
    refuse "Could not establish draft visibility for release $tag."
  fi
  gh api --paginate --slurp "repos/$repo/releases?per_page=100" | jq -cse --arg tag "$tag" '
    select(length == 1) | .[0] |
    select(type == "array" and length > 0 and
      all(.[]; type == "array" and length <= 100 and
        all(.[]; (.id | type == "number" and . > 0 and . == floor) and
          (.tag_name | type == "string" and length > 0) and
          (.draft | type == "boolean") and (.prerelease | type == "boolean"))) and
      all(.[:-1][]; length == 100) and
      ([.[][].id] | length == (unique | length))) |
    [.[][] | select(.tag_name == $tag)]
  ' || refuse "Could not read a complete release listing for $tag."
}

if [[ ${1:-} == --package-release-absent ]]; then
  tag=${2:?package release tag}
  repo=${GITHUB_REPOSITORY:?repository}
  part='(0|[1-9][0-9]*)'
  [[ $# == 2 && $tag =~ ^(pi-envoy|pi-legion|pi-dispatch|claude-envoy|codex-envoy|pi-cipher|claude-code-cipher|codex-cipher|claude-code-dispatch|codex-dispatch)-v$part\.$part\.$part$ &&
     $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || refuse 'Expected an exact package version and repository.'
  matches=$(release_matches "$repo" "$tag")
  [[ $matches == '[]' ]] || refuse "Release $tag appears in the release listing. Resolve it before creating a package release."
  exit 0
fi

if [[ ${1:-} == --legion-release-state ]]; then
  tag=${2:?Legion release tag}
  repo=${GITHUB_REPOSITORY:?repository}
  part='(0|[1-9][0-9]*)'
  include_draft=false
  if [[ $# == 3 && $3 == --draft-id ]]; then include_draft=true; shift; fi
  [[ $# == 2 && $tag =~ ^legion-v$part\.$part\.$part$ && $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
    refuse 'Expected an exact Legion version and repository.'
  error=$(mktemp)
  trap 'rm -f -- "$error"' EXIT
  if state=$(gh api "repos/$repo/releases/tags/$tag" --jq '
    if .tag_name != "'"$tag"'" or (.draft | type) != "boolean" or (.prerelease | type) != "boolean"
    then error("invalid release state")
    elif .draft then "draft"
    elif .prerelease then "prerelease"
    else "public" end' 2>"$error"); then
    case $state in
      public) echo public; exit 0 ;;
      draft)
        $include_draft || refuse "Release $tag is a draft. Resolve it before starting another Legion publication." ;;
      prerelease) refuse "Release $tag is a prerelease. Resolve it before starting another Legion publication." ;;
      *) refuse "Could not verify the state of release $tag." ;;
    esac
  elif [[ $(gh_http_status "$error") != 404 ]]; then
    cat "$error" >&2
    exit 1
  fi
  matches=$(release_matches "$repo" "$tag")
  if $include_draft && draft=$(jq -er '
    select(length == 1) | .[0] | select(.draft and (.prerelease | not)) | .id |
    select(. > 0 and . <= 9007199254740991 and . == floor)
  ' <<< "$matches"); then
    printf 'draft:%s\n' "$draft"
  elif [[ $matches == '[]' && -z $state ]]; then
    echo missing
  else
    refuse "Release $tag appears in the release listing. Resolve it before starting another Legion publication."
  fi
  exit 0
fi

prefix=${1:?release tag prefix}
shift
exact_tag=''
expected_tag_object=''
worker_release_key=''
worker_notice_baseline=''
notice_baseline_commit=''
shared_freshness=false
while [ "$#" -gt 0 ]; do
  case $1 in
    --tag) exact_tag=${2:?exact release tag}; shift 2 ;;
    --tag-object) expected_tag_object=${2:?reserved tag object}; shift 2 ;;
    --worker-release-key) worker_release_key=${2:?worker release input key}; shift 2 ;;
    --shared-freshness) shared_freshness=true; shift ;;
    --worker-notice-baseline)
      worker_notice_baseline=${2:?worker notice baseline version}
      notice_baseline_commit=${3:?worker notice baseline commit}
      shift 3 ;;
    *) printf 'Unknown option %s in release-current-source.sh\n' "$1" >&2; exit 2 ;;
  esac
done

case $prefix in
  legion-v | legion-envoy-v | pi-envoy-v | pi-legion-v | pi-dispatch-v | claude-envoy-v | codex-envoy-v | envoy-infra-v | pi-cipher-v | claude-code-cipher-v | codex-cipher-v | claude-code-dispatch-v | codex-dispatch-v)
    provider=false ;;
  envoy-infra-aws-v)
    provider=true ;;
  *) refuse "Tag prefix $prefix belongs to no release family." ;;
esac
if $shared_freshness; then
  [[ $prefix != legion-v && $provider == false && -n $expected_tag_object ]] ||
    refuse 'Shared freshness requires a frozen package reservation.'
fi
if [ -n "$expected_tag_object" ]; then
  [[ $expected_tag_object =~ ^[0-9a-f]{40}$ && $provider == false ]] ||
    refuse 'The reserved tag object must be a full object ID for a package release.'
fi
if [ -n "$worker_release_key" ]; then
  [[ $prefix == legion-v && $worker_release_key =~ ^[0-9a-f]{40}$ ]] ||
    refuse 'A worker release input key is valid only for Legion and must be a full commit SHA.'
fi

[ -n "$exact_tag" ] || refuse 'release-current-source.sh requires --tag.'
[ "${GITHUB_EVENT_NAME:-}" = push ] && [ "${GITHUB_REF:-}" = refs/heads/main ] ||
  refuse 'Only main push releases are validated against remote tags and public releases.'
sha=${GITHUB_SHA:?source commit}
[[ $sha =~ ^[0-9a-f]{40}$ ]] || refuse 'GITHUB_SHA must be a 40-hex commit SHA.'
repo=${GITHUB_REPOSITORY:?repository}

number='(0|[1-9][0-9]*)'
semver="$number\\.$number\\.$number"
if [ -n "$worker_notice_baseline" ]; then
  [[ $prefix == legion-v && -n $worker_release_key && $worker_notice_baseline =~ ^$semver$ &&
     ( $notice_baseline_commit =~ ^[0-9a-f]{40}$ || ( $notice_baseline_commit == initial && $worker_notice_baseline == 0.0.0 ) ) ]] ||
    refuse 'A worker notice baseline needs a Legion version and a public source, or an initial release.'
fi

if $provider; then
  [[ $exact_tag =~ ^envoy-infra-aws-v$semver-infra8591\.[1-9][0-9]*$ ]] ||
    refuse "Tag $exact_tag is not a valid $prefix release tag."
  ref=refs/tags/$exact_tag
  records=$(exact_tag_records "$ref") || refuse "Reading tag $exact_tag from origin failed."
  jq -e --arg ref "$ref" --arg sha "$sha" '.[$ref][1] == $sha' <<< "$records" >/dev/null ||
    refuse "Tag $exact_tag does not identify $sha; re-run all jobs for a fresh plan."
  printf 'current=true\n'
  exit 0
fi

[[ $exact_tag =~ ^$prefix$semver$ ]] ||
  refuse "Tag $exact_tag is not a valid $prefix release tag."
if $shared_freshness; then
  [[ ${FRESHNESS_RESULT:-} == success ]] || refuse 'The shared release proof did not complete.'
fi

planned_version=${exact_tag#"$prefix"}
fresh_plan='re-run all jobs for a fresh plan'
if [[ $prefix == legion-v ]]; then
  fresh_plan='see docs/kubernetes/worker-image.md#release-run-recovery to choose the release run for a fresh plan'
fi

history=()
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then history+=(--unshallow); fi
read_main=(git)
if $shared_freshness; then
  read_main=(env -u GH_TOKEN -u GITHUB_TOKEN timeout --kill-after=5s 25s git)
fi
"${read_main[@]}" fetch --quiet --filter=tree:0 --no-tags "${history[@]}" origin +refs/heads/main:refs/remotes/origin/main
main=$("${read_main[@]}" rev-parse --verify 'FETCH_HEAD^{commit}')
is_ancestor "$sha" "$main" || refuse "Release source $sha is not an ancestor of main ($main)."
if $shared_freshness; then
  env -u GH_TOKEN -u GITHUB_TOKEN timeout --kill-after=5s 25s \
    "$(dirname -- "$0")/release-worker-notices.sh" validate-shared "$sha" "$main"
fi
if [[ -n $notice_baseline_commit && $notice_baseline_commit != initial ]]; then
  is_ancestor "$notice_baseline_commit" "$sha" || refuse 'The compared worker notice source is outside the reservation.'
fi

newer_commits=$(git rev-list --ancestry-path "$sha..$main")
declare -A newer_on_main=()
while IFS= read -r commit; do
  [ -z "$commit" ] || newer_on_main[$commit]=1
done <<< "$newer_commits"

declare -A covers_worker_release=()
if [ -n "$worker_release_key" ]; then
  is_ancestor "$worker_release_key" "$sha" || refuse 'The worker release input key is outside the reserved source.'
fi
if [ -n "$worker_release_key" ] && [ -z "$worker_notice_baseline" ]; then
  covers_worker_release[$worker_release_key]=1
  covered_commits=$(git rev-list --first-parent "$worker_release_key..$sha")
  while IFS= read -r commit; do
    [ -z "$commit" ] || covers_worker_release[$commit]=1
  done <<< "$covered_commits"
fi

ref=refs/tags/$exact_tag
# Read the family after shared validation so the public-release checks include
# tags that appeared while resolving the release source.
records=$("${read_main[@]}" ls-remote --tags origin "refs/tags/$prefix*" | tag_records "refs/tags/$prefix" family) ||
  refuse "Reading $prefix* tags from origin failed."
identity=$(jq -er --arg ref "$ref" '.[$ref] | select(type == "array") | @tsv' <<< "$records") ||
  refuse "Tag $exact_tag is missing from origin; $fresh_plan."
IFS=$'\t' read -r direct tag_commit <<< "$identity"
[[ $tag_commit == "$sha" ]] || refuse "Tag $exact_tag refers to $tag_commit, not $sha; $fresh_plan."
if [[ -n $expected_tag_object && $direct != "$expected_tag_object" ]]; then
  refuse "Reservation $exact_tag changed; $fresh_plan."
fi
declare -A tag_commits=()
rows=$(jq -r 'to_entries[] | [.key, .value[1]] | @tsv' <<< "$records")
while IFS=$'\t' read -r name commit; do
  candidate=${name#"refs/tags/$prefix"}
  if [[ $candidate =~ ^$semver$ ]]; then tag_commits[$candidate]=$commit; fi
done <<< "$rows"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

versions=$(printf '%s\n' "${!tag_commits[@]}" | sort -rV)
higher=true
notice_boundary=false
baseline_public=true
if [ -n "$worker_notice_baseline" ]; then
  notice_boundary=true
  if [[ $notice_baseline_commit != initial ]]; then baseline_public=false; fi
fi
for candidate in $versions; do
  if [ "$candidate" = "$planned_version" ]; then
    higher=false
    continue
  fi
  tag=$prefix$candidate
  tag_commit=${tag_commits[$candidate]}
  if ! $higher && ! $notice_boundary && [ -z "${covers_worker_release[$tag_commit]:-}" ] &&
    { [ "$tag_commit" = "$sha" ] || [ -z "${newer_on_main[$tag_commit]:-}" ]; }; then
    continue
  fi
  if visibility=$(gh api "repos/$repo/releases/tags/$tag" --jq \
    'if .draft == false and .prerelease == false then "public"
     elif .draft == true or .prerelease == true then "unpublished"
     else error("invalid release state") end' 2>"$work/github-error"); then
    case "$visibility" in
      public)
        if $notice_boundary && ! $higher && [ "$tag_commit" = "$notice_baseline_commit" ]; then
          baseline_public=true
          notice_boundary=false
          continue
        fi
        printf 'Release source %s has been superseded by public release %s at %s; %s.\n' \
          "$sha" "$tag" "$tag_commit" "$fresh_plan" >&2
        # A superseded publisher skips its writes and succeeds; the run's summary says why.
        if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
          printf '%s is not published: public release %s at %s supersedes source %s.\n' \
            "$exact_tag" "$tag" "$tag_commit" "$sha" >> "$GITHUB_STEP_SUMMARY"
        fi
        printf 'current=false\n'
        exit 0 ;;
      unpublished) continue ;;
      *) refuse "Could not determine whether $tag is a public release." ;;
    esac
  elif [[ $(gh_http_status "$work/github-error") != 404 ]]; then
    cat "$work/github-error" >&2
    exit 1
  fi
done
if ! $baseline_public; then
  printf 'The compared worker notice baseline is no longer public.\n' >&2
  printf 'current=false\n'
  exit 0
fi
records=$(exact_tag_records "$ref") || refuse "Reading tag $exact_tag from origin failed."
jq -e --arg ref "$ref" --arg object "$direct" --arg sha "$sha" \
  '.[$ref] == [$object, $sha]' <<< "$records" >/dev/null ||
  refuse "Reservation $exact_tag changed; $fresh_plan."
printf 'current=true\n'
