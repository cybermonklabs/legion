#!/usr/bin/env bash
set -euo pipefail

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

prefix=${1:?release tag prefix}
shift
exact_tag=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --tag) exact_tag=${2:?exact release tag}; shift 2 ;;
    *) printf 'Unknown option %s in release-current-source.sh\n' "$1" >&2; exit 2 ;;
  esac
done

case $prefix in
  legion-v | legion-cli-v | legion-envoy-v | pi-envoy-v | pi-legion-v | pi-dispatch-v | claude-envoy-v | codex-envoy-v | envoy-infra-v | pi-cipher-v | claude-code-cipher-v | codex-cipher-v | claude-code-dispatch-v | codex-dispatch-v)
    provider=false ;;
  envoy-infra-aws-v)
    provider=true ;;
  *) refuse "Tag prefix $prefix belongs to no release family." ;;
esac

[ -n "$exact_tag" ] || refuse 'release-current-source.sh requires --tag.'
[ "${GITHUB_EVENT_NAME:-}" = push ] && [ "${GITHUB_REF:-}" = refs/heads/main ] ||
  refuse 'Only main push releases are validated against remote tags and public releases.'
sha=${GITHUB_SHA:?source commit}
[[ $sha =~ ^[0-9a-f]{40}$ ]] || refuse 'GITHUB_SHA must be a 40-hex commit SHA.'
repo=${GITHUB_REPOSITORY:?repository}
: "${GH_TOKEN:?GitHub token}"

number='(0|[1-9][0-9]*)'
semver="$number\\.$number\\.$number"

if $provider; then
  [[ $exact_tag =~ ^envoy-infra-aws-v$semver-infra8591\.[1-9][0-9]*$ ]] ||
    refuse "Tag $exact_tag is not a valid $prefix release tag."
  rows=$(git ls-remote origin "refs/tags/$exact_tag" "refs/tags/$exact_tag^{}") ||
    refuse "Reading tag $exact_tag from origin failed."
  direct='' peeled=''
  while IFS=$'\t' read -r object ref; do
    case $ref in
      "refs/tags/$exact_tag") direct=$object ;;
      "refs/tags/$exact_tag^{}") peeled=$object ;;
    esac
  done <<< "$rows"
  tag_commit=${peeled:-$direct}
  if [ -z "$direct" ]; then
    refuse "Tag $exact_tag is missing from origin; re-run all jobs for a fresh plan."
  fi
  [[ $direct =~ ^[0-9a-f]{40}$ ]] ||
    refuse "Origin returned no exact record of tag $exact_tag; re-run all jobs for a fresh plan."
  if [ "$tag_commit" != "$sha" ]; then
    refuse "Tag $exact_tag refers to $tag_commit, not $sha; re-run all jobs for a fresh plan."
  fi
  printf 'current=true\n'
  exit 0
fi

[[ $exact_tag =~ ^$prefix$semver$ ]] ||
  refuse "Tag $exact_tag is not a valid $prefix release tag."
planned_version=${exact_tag#"$prefix"}

remote_tags=$(git ls-remote --tags origin "refs/tags/$prefix*") ||
  refuse "Reading $prefix* tags from origin failed."
declare -A direct_tags=() peeled_tags=()
while IFS=$'\t' read -r object ref; do
  if [[ $ref == "refs/tags/$prefix"*'^{}' ]]; then
    candidate=${ref#"refs/tags/$prefix"}
    candidate=${candidate%'^{}'}
    [[ $candidate =~ ^$semver$ ]] || continue
    peeled_tags[$candidate]=$object
  elif [[ $ref == "refs/tags/$prefix"* ]]; then
    candidate=${ref#"refs/tags/$prefix"}
    [[ $candidate =~ ^$semver$ ]] || continue
    direct_tags[$candidate]=$object
  fi
done <<< "$remote_tags"

direct=${direct_tags[$planned_version]:-}
if [ -z "$direct" ]; then
  refuse "Tag $exact_tag is missing from origin; re-run all jobs for a fresh plan."
fi
[[ $direct =~ ^[0-9a-f]{40}$ ]] ||
  refuse "Origin returned no exact record of tag $exact_tag; re-run all jobs for a fresh plan."
tag_commit=${peeled_tags[$planned_version]:-$direct}
if [ "$tag_commit" != "$sha" ]; then
  refuse "Tag $exact_tag refers to $tag_commit, not $sha; re-run all jobs for a fresh plan."
fi

history=()
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then history+=(--unshallow); fi
git fetch --quiet --filter=tree:0 --no-tags "${history[@]}" origin +refs/heads/main:refs/remotes/origin/main
main=$(git rev-parse --verify 'FETCH_HEAD^{commit}')
is_ancestor "$sha" "$main" || refuse "Release source $sha is not an ancestor of main ($main)."

newer_commits=$(git rev-list --ancestry-path "$sha..$main")
declare -A newer_on_main=()
while IFS= read -r commit; do
  [ -z "$commit" ] || newer_on_main[$commit]=1
done <<< "$newer_commits"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

versions=$(printf '%s\n' "${!direct_tags[@]}" | sort -rV)
higher=true
for candidate in $versions; do
  if [ "$candidate" = "$planned_version" ]; then
    higher=false
    continue
  fi
  tag=$prefix$candidate
  tag_commit=${peeled_tags[$candidate]:-${direct_tags[$candidate]}}
  if ! $higher && { [ "$tag_commit" = "$sha" ] || [ -z "${newer_on_main[$tag_commit]:-}" ]; }; then
    continue
  fi
  if visibility=$(gh api "repos/$repo/releases/tags/$tag" --jq \
    'if .draft == false and .prerelease == false then "public"
     elif .draft == true or .prerelease == true then "unpublished"
     else error("invalid release state") end' 2>"$work/github-error"); then
    case "$visibility" in
      public)
        printf 'Release source %s has been superseded by public release %s at %s; re-run all jobs for a fresh plan.\n' \
          "$sha" "$tag" "$tag_commit" >&2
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
printf 'current=true\n'
