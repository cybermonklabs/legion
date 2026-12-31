#!/usr/bin/env bash
# Checks a release branch of the Envoy Listener family before release.yaml, run from main, builds
# and signs one of its commits. A release branch is release/legion-envoy-<MAJOR>.<MINOR>.x. It starts
# at the tag legion-envoy-v<MAJOR>.<MINOR>.0 and takes repairs only through reviewed pull requests.
#
#   release-branch.sh check <branch> <commit>
#     Run before any build. Exits 0 and prints commit=, branch=, base_tag=, version= and tag= when:
#     - <branch> is release/legion-envoy-<MAJOR>.<MINOR>.x and holds <commit>;
#     - the base tag legion-envoy-v<MAJOR>.<MINOR>.0 is an ancestor of <commit>;
#     - each commit from the base tag to <commit>, first parent only, has one parent and is the
#       squash merge of a merged pull request into <branch> that a user other than its author
#       approved (that user's latest approving or blocking review is an approval), whose last head
#       has a `ci` check run from GitHub Actions that succeeded, and whose last head's tree is the
#       merge commit's tree;
#     - the version is one patch above the highest legion-envoy-v<MAJOR>.<MINOR>.* tag, whose
#       commit is an ancestor of <commit>, or that tag's own version when it already names
#       <commit> (a run that tagged <commit> and stopped before it published).
#   release-branch.sh source <branch> <commit> <version>
#     The signer's guard before each public write. Prints current=true when <branch> still holds
#     <commit> above its base tag and legion-envoy-v<version> either names <commit> or is the next
#     free patch above a tag that is an ancestor of <commit>; current=false when a higher patch of
#     the same minor exists, so a newer release-branch build replaced this one. Refuses otherwise.
#
# Both read git from the checkout's origin, which is public and needs no credential, and check
# reads pull requests, reviews and check runs with gh and $GH_TOKEN.
set -euo pipefail
shopt -s inherit_errexit

# The GitHub Actions app, which posts the `ci` check run; the main ruleset requires `ci` from it.
ci_app=15368

refuse() {
  printf '::error::release-branch.sh: %s\n' "$1" >&2
  exit 1
}

command=${1:-}
case $command in
  check) [ $# -eq 3 ] || refuse 'usage: release-branch.sh check <branch> <commit>' ;;
  source) [ $# -eq 4 ] || refuse 'usage: release-branch.sh source <branch> <commit> <version>' ;;
  *) refuse 'usage: release-branch.sh check|source ...' ;;
esac
branch=$2
commit=$3
number='(0|[1-9][0-9]*)'
[[ $branch =~ ^release/legion-envoy-$number\.$number\.x$ ]] ||
  refuse "the branch must be release/legion-envoy-<MAJOR>.<MINOR>.x, not $(printf '%q' "$branch")"
minor=${BASH_REMATCH[1]}.${BASH_REMATCH[2]}
[[ $commit =~ ^[0-9a-f]{40}$ ]] || refuse 'the commit must be a full lowercase commit SHA'
prefix=legion-envoy-v$minor.
base_tag=${prefix}0
repo=${GITHUB_REPOSITORY:?repository}
origin=$(git remote get-url origin) || refuse "the working directory's checkout has no origin"

# The minor's tags on origin, by patch number, each the commit it names (an annotated tag peeled).
declare -A tags=()
rows=$(git ls-remote --tags origin "refs/tags/$prefix*") || refuse "reading the $prefix* tags from origin failed"
while IFS=$'\t' read -r object ref; do
  [ -n "$ref" ] || continue
  name=${ref#refs/tags/}
  peeled=false
  if [[ $name == *'^{}' ]]; then
    name=${name%'^{}'}
    peeled=true
  fi
  [[ $name =~ ^${prefix//./\\.}$number$ ]] || continue
  patch=${BASH_REMATCH[1]}
  [[ $object =~ ^[0-9a-f]{40}$ ]] || refuse "origin gave no object for $name"
  if $peeled || [ -z "${tags[$patch]:-}" ]; then
    tags[$patch]=$object
  fi
done <<< "$rows"
[ -n "${tags[0]:-}" ] || refuse "origin has no tag $base_tag, where $branch starts"
highest=0
for patch in "${!tags[@]}"; do
  if ((patch > highest)); then highest=$patch; fi
done

# The branch's history as commits alone, from the checkout's origin, in a clone of its own. A
# commit the clone lacks is not on the branch, so git fetches nothing more (GIT_NO_LAZY_FETCH).
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
git clone --quiet --bare --filter=tree:0 --no-tags --single-branch --branch "$branch" -- "$origin" "$work/branch.git" 2> "$work/clone-error" ||
  refuse "reading $branch from origin failed: $(tail -n 1 "$work/clone-error")"
in_branch() { GIT_NO_LAZY_FETCH=1 git -C "$work/branch.git" "$@"; }
tip=$(in_branch rev-parse --verify "refs/heads/$branch^{commit}") || refuse "origin has no branch $branch"
in_branch cat-file -e "$commit^{commit}" 2> /dev/null && in_branch merge-base --is-ancestor "$commit" "$tip" ||
  refuse "$branch (at $tip) does not hold $commit"
base=${tags[0]}
in_branch cat-file -e "$base^{commit}" 2> /dev/null && in_branch merge-base --is-ancestor "$base" "$commit" ||
  refuse "$base_tag ($base) is not an ancestor of $commit"
[ "$commit" != "$base" ] || refuse "$commit is $base_tag itself; a release-branch build releases at least one repair"

# below <patch>: whether the minor's tag <patch> names a commit at or below $commit.
below() {
  local at=${tags[$1]}
  in_branch cat-file -e "$at^{commit}" 2> /dev/null && in_branch merge-base --is-ancestor "$at" "$commit"
}

if [ "$command" = source ]; then
  version=$4
  [[ $version =~ ^${minor//./\\.}\.([1-9][0-9]*)$ ]] || refuse "the version must be $minor.<PATCH>, PATCH at least 1, not $(printf '%q' "$version")"
  patch=$((10#${BASH_REMATCH[1]}))
  if ((highest > patch)); then
    printf '%s is not published: %s%s names %s, a newer build of %s.\n' "$prefix$patch" "$prefix" "$highest" "${tags[$highest]}" "$branch" >&2
    if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
      printf '%s%s is not published: %s%s, a newer build of %s, replaces it.\n' "$prefix" "$patch" "$prefix" "$highest" "$branch" >> "$GITHUB_STEP_SUMMARY"
    fi
    echo current=false
    exit 0
  fi
  if [ -n "${tags[$patch]:-}" ]; then
    [ "${tags[$patch]}" = "$commit" ] || refuse "$prefix$patch names ${tags[$patch]}, not $commit"
  elif ((patch != highest + 1)) || ! below "$highest"; then
    refuse "$prefix$patch is not the next free patch above $prefix$highest at or below $commit"
  fi
  echo current=true
  exit 0
fi

# Every commit from the base tag to $commit, first parent only, oldest first: each must have one
# parent, and the first must sit right on the base tag.
chain=$(in_branch rev-list --reverse --first-parent --parents "$base..$commit") ||
  refuse "listing the commits from $base_tag to $commit failed"
commits=()
expected=$base
while read -r merge parent extra; do
  [ -z "${extra:-}" ] && [ "$parent" = "$expected" ] ||
    refuse "$merge has parents $parent ${extra:-}, not the single parent $expected; a release branch takes squash merges alone"
  commits+=("$merge")
  expected=$merge
done <<< "$chain"
[ "${#commits[@]}" -gt 0 ] && [ "$expected" = "$commit" ] || refuse "the commits from $base_tag do not end at $commit"

api() {
  gh api "$@" 2> "$work/api-error" || refuse "GitHub answered gh api $1 with: $(tail -n 1 "$work/api-error")"
}

summary="| Commit | Pull request | Approved by | ci |"$'\n'"| --- | --- | --- | --- |"$'\n'
for merge in "${commits[@]}"; do
  numbers=$(api --paginate --slurp "repos/$repo/commits/$merge/pulls?per_page=100" |
    jq -er --arg merge "$merge" --arg branch "$branch" '
      [.[][] | select(.merged_at != null and .merge_commit_sha == $merge and .base.ref == $branch) | .number]
      | unique | map(tostring) | join(" ")') || refuse "GitHub gave no pull requests for $merge"
  read -r -a found <<< "$numbers"
  [ "${#found[@]}" -eq 1 ] || refuse "$merge is the squash merge of no single merged pull request into $branch (found: ${numbers:-none})"
  number=${found[0]}
  pull=$(api "repos/$repo/pulls/$number")
  fields=$(jq -er --arg merge "$merge" --arg branch "$branch" '
    select(.merged == true and .merge_commit_sha == $merge and .base.ref == $branch)
    | [.head.sha, .user.login] | select(all(type == "string" and length > 0)) | @tsv' <<< "$pull") ||
    refuse "pull request #$number is not merged into $branch as $merge"
  IFS=$'\t' read -r head author <<< "$fields"
  [[ $head =~ ^[0-9a-f]{40}$ ]] || refuse "pull request #$number names no head commit"
  approvers=$(api --paginate --slurp "repos/$repo/pulls/$number/reviews?per_page=100" |
    jq -er --arg author "$author" '
      [.[][] | select(.user.login != null and .user.login != $author
                      and (.state == "APPROVED" or .state == "CHANGES_REQUESTED" or .state == "DISMISSED"))]
      | group_by(.user.login) | map(max_by(.id)) | map(select(.state == "APPROVED") | .user.login) | join(" ")') ||
    refuse "GitHub gave no reviews for pull request #$number"
  [ -n "$approvers" ] || refuse "pull request #$number has no approval from a user other than its author $author"
  ci=$(api --paginate --slurp "repos/$repo/commits/$head/check-runs?check_name=ci&filter=latest&per_page=100" |
    jq -er --argjson app "$ci_app" '
      [.[].check_runs[] | select(.name == "ci" and .app.id == $app)]
      | if length > 0 and all(.status == "completed" and .conclusion == "success") then "success"
        else (map(.conclusion // .status) | unique | join(",")) end') ||
    refuse "GitHub gave no check runs for $head"
  [ "$ci" = success ] || refuse "pull request #$number's last head $head has no successful ci check run (found: ${ci:-none})"
  head_tree=$(api "repos/$repo/git/commits/$head" | jq -er '.tree.sha | select(test("^[0-9a-f]{40}$"))') ||
    refuse "GitHub gave no tree for $head"
  merge_tree=$(in_branch log -1 --format=%T "$merge")
  [ "$head_tree" = "$merge_tree" ] ||
    refuse "pull request #$number's last head $head has tree $head_tree, but its merge $merge has tree $merge_tree; ci did not test what merged"
  summary+="| \`${merge::12}\` | #$number | $approvers | success |"$'\n'
done

if [ "${tags[$highest]}" = "$commit" ]; then
  version=$minor.$highest
else
  below "$highest" || refuse "$prefix$highest (${tags[$highest]}) is not an ancestor of $commit"
  version=$minor.$((highest + 1))
fi
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  printf 'Release-branch build of `%s` at `%s` as `%s%s`, from `%s`.\n\n%s' \
    "$branch" "$commit" "legion-envoy-v" "$version" "$base_tag" "$summary" >> "$GITHUB_STEP_SUMMARY"
fi
printf 'commit=%s\nbranch=refs/heads/%s\nbase_tag=%s\nversion=%s\ntag=legion-envoy-v%s\n' \
  "$commit" "$branch" "$base_tag" "$version" "$version"
