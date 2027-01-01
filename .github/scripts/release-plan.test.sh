#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
mkdir -p "$work/bin" "$work/seed/widget/.changes/unreleased"

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
if [[ $# -eq 4 && "$1 $3" == 'api --jq' && $2 == repos/example/project/releases/tags/* ]]; then
  tag=${2#repos/example/project/releases/tags/}
  printf 'rest %s\n' "$tag" >> "${GH_CALLS:-/dev/null}"
  if [ "${GH_REFUSE:-}" = forbidden-rest ]; then
    echo '{"message":"Resource not accessible by integration","status":"403"}'
    echo 'gh: Resource not accessible by integration (HTTP 403)' >&2
    exit 1
  fi
  case $(awk -v tag="$tag" '$1 == tag { print $2 }' "$RELEASE_TAGS") in
    public | draft-over-public) release='{"draft":false,"prerelease":false}' ;;
    prerelease | draft-over-prerelease) release='{"draft":false,"prerelease":true}' ;;
    *) echo '{"message":"Not Found","status":"404"}'; echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
  esac
  jq -r "$4" <<< "$release"
  exit
fi
[[ "$1 $2" == 'api graphql' ]] || { echo "not a GraphQL request or a release by tag: $*" >&2; exit 2; }
shift 2
owner='' name='' query=''
declare -A seen=()
while [ "$#" -gt 0 ]; do
  [ -z "${seen[$1 ${2%%=*}]:-}" ] || { echo "repeated argument: $1 ${2%%=*}" >&2; exit 2; }
  seen[$1 ${2%%=*}]=1
  case "$1 ${2:-}" in
    '-f owner='*) owner=${2#owner=} ;;
    '-f name='*) name=${2#name=} ;;
    '-f query='*) query=${2#query=} ;;
    *) echo "unexpected argument: $1" >&2; exit 2 ;;
  esac
  shift 2
done
[[ $owner == example && $name == project ]] || { echo "not example/project: $owner/$name" >&2; exit 2; }
query=$(tr -s '[:space:]' ' ' <<< "$query")
head='query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {'
[[ $query == "$head"*'} } ' ]] || { echo "not a query of example/project: $query" >&2; exit 2; }
fields=${query#"$head"}
fields=${fields%'} } '}
lookup='^ (r[0-9]+): release\(tagName: "([^"]*)"\) \{ isDraft isPrerelease \}(.*)$'
pairs='' tags=''
while [[ $fields =~ $lookup ]]; do
  pairs+="${BASH_REMATCH[1]} ${BASH_REMATCH[2]}"$'\n'
  tags+=" ${BASH_REMATCH[2]}"
  fields=${BASH_REMATCH[3]}
done
[[ $fields == ' ' && -n $tags ]] || { echo "not release lookups alone: $query" >&2; exit 2; }
rows=$(awk -v releases="$RELEASE_TAGS" '
  BEGIN { while ((getline line < releases) > 0) { split(line, word, " "); state[word[1]] = word[2] } }
  NF { print $1 "\t" $2 "\t" ($2 in state ? state[$2] : "none") }' <<< "$pairs")
calls=${GH_CALLS:-/dev/null}
printf 'graphql%s\n' "$tags" >> "$calls"
refusal=${GH_REFUSE:-}
case $refusal in
  '' | forbidden-rest) ;;
  no-repository)
    echo '{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name '\''example/project'\''."}]}'
    echo "gh: Could not resolve to a Repository with the name 'example/project'." >&2
    exit 1 ;;
  unpathed-error)
    jq -Rnc '[inputs | select(length > 0) | split("\t")[0] | {key: ., value: null}] | from_entries
      | {data: {repository: .}, errors: [{message: "Something went wrong while executing your query."}]}' <<< "$rows"
    echo 'gh: Something went wrong while executing your query.' >&2
    exit 1 ;;
  *) echo "unknown GH_REFUSE $GH_REFUSE" >&2; exit 2 ;;
esac
answer=$(jq -Rnc '
  [inputs | select(length > 0) | split("\t") | {alias: .[0], tag: .[1], state: .[2]}] as $rows
  | {data: {repository: ($rows | map({key: .alias, value: (
      if .state == "public" then {isDraft: false, isPrerelease: false}
      elif .state == "prerelease" then {isDraft: false, isPrerelease: true}
      elif .state | IN("draft", "draft-over-public", "draft-over-prerelease") then {isDraft: true, isPrerelease: false}
      else null end)}) | from_entries)}}
  + ([$rows[] | select(.state == "unreadable")
      | {path: ["repository", .alias], locations: [{line: 1, column: 1}],
         message: "Something went wrong while executing your query."}] as $errors
    | if $errors == [] then {} else {errors: $errors} end)' <<< "$rows")
printf '%s\n' "$answer"
if jq -e 'has("errors")' <<< "$answer" > /dev/null; then
  printf 'gh: %s\n' "$(jq -r '[.errors[].message] | join("\n")' <<< "$answer")" >&2
  exit 1
fi
SH
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
[[ "$*" == 'view --json --prefer-online example versions' ]] || { echo "the npm fake does not model: npm $*" >&2; exit 2; }
for setting in "${npm_config_offline:-}" "${NPM_CONFIG_OFFLINE:-}" "${npm_config_prefer_offline:-}" "${NPM_CONFIG_PREFER_OFFLINE:-}"; do
  [ -z "$setting" ] || { echo 'the npm fake does not model npm told to answer from its cache' >&2; exit 2; }
done
printf '%s\n' "$*" >> "$NPM_CALLS"
case "${NPM_LATEST:-}" in
  missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
  unreadable) echo '{"error":{"code":"E503"}}'; exit 1 ;;
  *) jq -cn --arg versions "$NPM_LATEST" '$versions | split(" ")' ;;
esac
SH
chmod +x "$work/bin/gh" "$work/bin/npm"

origin=$work/origin.git
git init -q --bare -b main "$origin"
git init -q -b main "$work/seed"
git -C "$work/seed" config user.name Release
git -C "$work/seed" config user.email release@example.invalid
git -C "$work/seed" config commit.gpgsign false
git -C "$work/seed" config tag.gpgSign false
git -C "$work/seed" remote add origin "$origin"
cat > "$work/seed/widget/.changie.yaml" <<'YAML'
changesDir: .changes
unreleasedDir: unreleased
changelogPath: CHANGELOG.md
versionExt: md
changeFormat: '- {{.Body}}'
kinds:
  - label: Added
    auto: minor
  - label: Fixed
    auto: patch
YAML

push() {
  local name=$1 kind=$2 message=$3
  printf 'kind: %s\nbody: %s\n' "$kind" "$name" > "$work/seed/widget/.changes/unreleased/$name.yaml"
  git -C "$work/seed" add widget
  git -C "$work/seed" commit -qm "$message"
  git -C "$work/seed" rev-parse HEAD
}

git -C "$work/seed" add widget
git -C "$work/seed" commit -qm initial
initial=$(git -C "$work/seed" rev-parse HEAD)
older=$(push older Fixed 'fix: first push')
newer=$(push newer Added 'feat: second push')
next=$(push next Fixed 'fix: third push')
git -C "$work/seed" checkout -q -b side "$older"
side=$(push side Fixed 'fix: side branch')
git -C "$work/seed" checkout -q main
git -C "$work/seed" push -q origin main side

git clone -q "$origin" "$work/run"
git -C "$work/run" config user.name Release
git -C "$work/run" config user.email release@example.invalid

remote() {
  local spec version target state updates=''
  local -A objects=()
  git -C "$origin" for-each-ref --format='delete %(refname)' refs/tags | git -C "$origin" update-ref --stdin
  : > "$work/releases"
  for spec in "$@"; do
    IFS=: read -r version target state <<< "$spec"
    [ -n "${objects[$target]:-}" ] || objects[$target]=$(git -C "$origin" rev-parse "$target")
    updates+="create refs/tags/widget-v$version ${objects[$target]}"$'\n'
    [ "$state" = bare ] || printf 'widget-v%s %s\n' "$version" "$state" >> "$work/releases"
  done
  [ -z "$updates" ] || git -C "$origin" update-ref --stdin <<< "${updates%$'\n'}"
}

annotate() {
  local tag="widget-v$1" target
  target=$(git -C "$origin" rev-parse "refs/tags/$tag^{commit}")
  git -C "$origin" -c user.name=Release -c user.email=release@example.invalid -c tag.gpgSign=false \
    tag -af "$tag" -m "annotated $tag" "$target"
}

checkout() {
  git -C "$work/run" checkout -q --detach "$1"
}

npm_latest=1.1.0
gh_refuse=''
status=0
result=''
scenario=''
plan() {
  rm -f -- "$work/notes.md"
  : > "$work/npm-calls"
  : > "$work/gh-calls"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        GH_CALLS="$work/gh-calls" GH_REFUSE="$gh_refuse" NPM_LATEST="$npm_latest" NPM_CALLS="$work/npm-calls" \
        bash "$root/release-plan.sh" widget-v widget "$work/notes.md" "$@" -- widget 2> "$work/error"
  ) || status=$?
}

plan_at() {
  checkout "$1"
  shift
  plan "$@"
}

fail() {
  printf 'FAIL: %s, line %s: %s\nexit status %s, output:\n%s\n' \
    "$scenario" "${BASH_LINENO[1]}" "$1" "$status" "$result" >&2
  cat "$work/error" >&2
  exit 1
}

outputs() {
  [ "$status" -eq 0 ] && [ "$(sort <<< "$result")" = "$(printf '%s\n' "$@" | sort)" ]
}

expect_release() {
  local version=$1 previous=$2
  shift 2
  outputs skip=false superseded=false "version=$version" "previous=$previous" "tag=widget-v$version" notes=true ||
    fail "expected version $version after $previous"
  [ "$(sed -n 's/^- //p' "$work/notes.md" | sort)" = "$(printf '%s\n' "$@" | sort)" ] ||
    fail "expected exactly these changes in the notes: $*"
}

expect_plugin_release() {
  local version=$1 previous=$2
  shift 2
  outputs skip=false superseded=false "version=$version" "previous=$previous" "tag=widget-v$version" notes=true "resolved_version=$version" ||
    fail "expected plugin version $version after $previous"
  [ "$(sed -n 's/^- //p' "$work/notes.md" | sort)" = "$(printf '%s\n' "$@" | sort)" ] ||
    fail "expected exactly these changes in the notes: $*"
}

expect_skip() {
  outputs skip=true superseded=false 'version=' "previous=$1" notes=false || fail "expected a skip after $1"
  [ ! -e "$work/notes.md" ] || fail 'a skipped plan wrote notes'
}

expect_superseded() {
  outputs skip=true superseded=true 'version=' "previous=$1" notes=false || fail "expected superseded after $1"
  [ ! -e "$work/notes.md" ] || fail 'a superseded plan wrote notes'
}

expect_failure() {
  [ "$status" -ne 0 ] && [ -z "$result" ] && [ -s "$work/error" ] || fail 'expected an error and no plan'
}

expect_requests() {
  [ "$(<"$work/gh-calls")" = "$(printf '%s\n' "$@")" ] ||
    fail "expected these GitHub requests: $*; got: $(<"$work/gh-calls")"
}

expect_counted() {
  grep -Fxq "release-plan.sh: widget-v: github_requests=$1 releases_asked=$2 releases_reached=$3" "$work/error" ||
    fail "expected a line that counts $1 requests, $2 tags asked and $3 reached"
}

only_public_releases_bound_the_notes() {
  local state
  for state in bare draft prerelease; do
    remote "1.0.0:$initial:public" "1.0.1:$older:$state"
    plan_at "$newer"
    expect_release 1.1.0 1.0.0 older newer
  done
  remote "1.0.0:$initial:public" "1.0.1:$older:public"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  remote
  plan_at "$newer"
  expect_release 0.1.0 0.0.0 older newer
}

only_a_public_release_ships_an_older_source() {
  local state
  for state in bare draft prerelease; do
    remote "1.0.1:$older:public" "1.1.0:$next:$state"
    plan_at "$newer"
    expect_release 1.1.1 1.0.1 newer
  done
  remote "1.0.1:$older:public" "1.1.0:$newer:bare" "1.1.1:$next:public"
  plan_at "$newer"
  expect_superseded 1.0.1
  plan_at "$next"
  expect_skip 1.1.1
  plan_at "$side"
  expect_release 1.0.2 1.0.1 side
}

superseded_plugin_has_no_resolved_version() {
  remote "1.0.1:$older:public" "1.1.0:$next:public"
  plan_at "$newer" --npm example
  outputs skip=true superseded=true 'version=' 'previous=1.0.1' notes=false 'resolved_version=' ||
    fail 'expected superseded plugin to emit empty resolved_version'
  [ ! -e "$work/notes.md" ] || fail 'a superseded plugin plan wrote notes'
  plan_at "$next" --npm example
  outputs skip=true superseded=false 'version=' 'previous=1.1.0' notes=false 'resolved_version=1.1.0' ||
    fail 'expected unchanged plugin to keep previous as resolved_version'
}

forced_plugin_patch_without_source_changes() {
  remote "1.0.1:$older:public" "1.1.0:$next:public"
  plan_at "$next" --npm example --force-patch
  outputs skip=false superseded=false version=1.1.1 previous=1.1.0 tag=widget-v1.1.1 notes=false resolved_version=1.1.1 ||
    fail 'expected a forced patch for the carrying plugin'
  [ ! -e "$work/notes.md" ] || fail 'a forced patch wrote notes without fragments'
}

cli_resolves_only_a_public_release() {
  remote
  checkout "$initial"
  plan --npm example --resolve-public-only
  outputs skip=true superseded=false 'version=' previous=0.0.0 notes=false 'resolved_version=' ||
    fail 'an unpublished family must have an empty resolved version'
  remote "0.0.0:$initial:public"
  plan --npm example --resolve-public-only
  outputs skip=true superseded=false 'version=' previous=0.0.0 notes=false resolved_version=0.0.0 ||
    fail 'a published 0.0.0 is a resolvable version'
}

unrelated_release_reads_are_required() {
  remote "1.0.1:$older:public" "1.2.0:$side:public"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  remote "1.0.1:$older:public" "1.1.0:$next:public" "1.2.0:$side:public"
  plan_at "$newer"
  expect_superseded 1.0.1
  remote "1.0.1:$older:public" "1.2.0:$side:unreadable"
  plan_at "$newer"
  expect_failure
}

coalesced_and_reordered_pushes_lose_no_change() {
  remote "1.0.0:$initial:public"
  plan_at "$next"
  expect_release 1.1.0 1.0.0 older newer next
  remote "1.0.0:$initial:public" "1.1.0:$next:public"
  plan_at "$newer"
  expect_superseded 1.0.0
  plan_at "$older"
  expect_superseded 1.0.0
  remote "1.0.0:$initial:public" "1.1.0:$next:bare" "1.1.1:$newer:public"
  plan_at "$next"
  expect_release 1.1.2 1.1.1 next
}

a_reservation_belongs_to_its_source() {
  npm_latest=1.1.0
  remote "1.0.1:$older:public"
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.1 1.0.1 newer
  remote "1.0.1:$older:public" "1.1.0:$newer:bare"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.0 1.0.1 newer
  plan_at "$next"
  expect_release 1.1.1 1.0.1 newer next
  plan_at "$next" --npm example
  expect_plugin_release 1.1.1 1.0.1 newer next
  annotate 1.1.0
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.0 1.0.1 newer
  remote "1.0.1:$older:public" "1.1.0:$newer:bare" "1.1.1:$newer:bare"
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.1 1.0.1 newer
}

a_prerelease_is_not_adopted_as_reservation() {
  npm_latest=missing
  remote "1.0.1:$older:public" "1.1.0:$newer:prerelease"
  plan_at "$newer"
  expect_release 1.1.1 1.0.1 newer
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.1 1.0.1 newer
  npm_latest=1.1.0
}

a_draft_is_answered_as_no_release() {
  npm_latest=missing
  remote "1.0.1:$older:public" "1.1.0:$newer:draft"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  expect_requests 'graphql widget-v1.1.0 widget-v1.0.1' 'rest widget-v1.1.0'
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.0 1.0.1 newer
  npm_latest=1.1.0
}

a_draft_beside_a_published_release_is_the_published_release() {
  remote "1.0.1:$older:public" "1.1.0:$newer:draft-over-public"
  plan_at "$next"
  expect_release 1.1.1 1.1.0 next
  expect_requests 'graphql widget-v1.1.0 widget-v1.0.1' 'rest widget-v1.1.0'
  remote "1.0.1:$older:public" "1.1.0:$newer:draft-over-prerelease"
  plan_at "$newer"
  expect_release 1.1.1 1.0.1 newer
  expect_requests 'graphql widget-v1.1.0 widget-v1.0.1' 'rest widget-v1.1.0'
  remote "1.0.1:$older:public" "1.1.0:$newer:draft"
  gh_refuse=forbidden-rest
  plan_at "$newer"
  [ "$status" -eq 1 ] && [ -z "$result" ] &&
    grep -Fxq 'gh: Resource not accessible by integration (HTTP 403)' "$work/error" ||
    fail 'expected a refused release request to stop the plan with gh'\''s words'
  gh_refuse=''
}

a_new_version_passes_the_highest_merged_tag() {
  local state
  for state in bare draft; do
    remote "1.0.1:$older:public" "3.0.0:$newer:$state"
    plan_at "$next"
    expect_release 3.0.1 1.0.1 newer next
  done
}

npm_orphan_without_tag_bumps_past_published_version() {
  npm_latest=33.0.0
  remote "32.0.0:$older:public"
  plan_at "$newer" --npm example
  expect_plugin_release 33.0.1 32.0.0 newer
  remote
  plan_at "$newer" --npm example
  expect_plugin_release 33.0.1 0.0.0 older newer
  npm_latest='33.0.0 0.0.0-stage 32.1.0'
  remote "32.0.0:$older:public"
  plan_at "$newer" --npm example
  expect_plugin_release 33.0.1 32.0.0 newer
  npm_latest=0.0.0-stage
  plan_at "$newer" --npm example
  expect_plugin_release 32.1.0 32.0.0 newer
  npm_latest=1.1.0
}

exact_remote_tags_identify_releases() {
  remote "1.0.1:$older:public" "1.2.0-rc.1:$newer:public"
  git -C "$origin" tag archive/refs/tags/widget-v1.1.0 "$older"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  local later
  later=$(push later Fixed 'fix: later')
  git -C "$work/seed" push -q origin main
  git -C "$work/run" fetch -q origin main
  remote "1.0.1:$older:public" "1.2.0:$later:public"
  annotate 1.2.0
  plan_at "$later"
  expect_skip 1.2.0
  plan_at "$newer"
  expect_superseded 1.0.1
}

unreadable_state_plans_nothing() {
  local state words
  while IFS='|' read -r state words; do
    remote "1.0.1:$older:public" "1.1.0:$next:$state"
    plan_at "$newer"
    expect_failure
    [ "$status" -eq 1 ] && grep -Fxq "$words" "$work/error" || fail "expected $state to stop the plan with: $words"
  done <<'ROWS'
unreadable|GitHub did not answer the release lookups of widget-v1.1.0 to widget-v1.0.1.
ROWS
  remote "1.0.1:$older:public" "1.1.0:$newer^{tree}:bare"
  plan_at "$newer"
  expect_failure
  remote "1.0.1:$older:public"
  npm_latest=unreadable
  plan_at "$newer" --npm example
  expect_failure
  npm_latest=1.1.0
  git -C "$work/run" remote set-url origin "$work/absent.git"
  plan
  expect_failure
  git -C "$work/run" remote set-url origin "$origin"
}

a_first_release_under_plugins_plans_past_e404_alone() {
  local gadget
  mkdir -p "$work/seed/plugins/gadget/.changes/unreleased"
  cp "$work/seed/widget/.changie.yaml" "$work/seed/plugins/gadget/.changie.yaml"
  printf 'kind: Added\nbody: The gadget plugin ships\n' > "$work/seed/plugins/gadget/.changes/unreleased/first.yaml"
  git -C "$work/seed" add plugins
  git -C "$work/seed" commit -qm 'feat: the gadget plugin'
  gadget=$(git -C "$work/seed" rev-parse HEAD)
  git -C "$work/seed" push -q origin main
  git -C "$work/run" fetch -q origin main
  remote
  checkout "$gadget"
  gadget_plan() {
    rm -f -- "$work/notes.md"
    : > "$work/npm-calls"
    status=0
    result=$(
      cd "$work/run" &&
        env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
          NPM_LATEST="$npm_latest" NPM_CALLS="$work/npm-calls" \
          bash "$root/release-plan.sh" gadget-v plugins/gadget "$work/notes.md" --npm example -- plugins/gadget/ 2> "$work/error"
    ) || status=$?
  }
  npm_latest=missing
  gadget_plan
  outputs skip=false superseded=false version=0.1.0 previous=0.0.0 tag=gadget-v0.1.0 notes=true resolved_version=0.1.0 ||
    fail 'expected the first gadget version, 0.1.0, past an npm E404'
  [ "$(sed -n 's/^- //p' "$work/notes.md")" = 'The gadget plugin ships' ] || fail 'expected the gadget fragment in the notes'
  npm_latest=0.1.0
  gadget_plan
  outputs skip=false superseded=false version=0.1.1 previous=0.0.0 tag=gadget-v0.1.1 notes=true resolved_version=0.1.1 ||
    fail 'expected 0.1.1 after a version npm already holds'
  [ "$(sed -n 's/^- //p' "$work/notes.md")" = 'The gadget plugin ships' ] || fail 'expected the gadget fragment in the notes'
  npm_latest=unreadable
  gadget_plan
  expect_failure
  npm_latest=1.1.0
}

the_walk_asks_github_once_for_a_hundred_tags() {
  local state
  remote
  plan_at "$newer"
  expect_release 0.1.0 0.0.0 older newer
  expect_requests
  remote "1.0.0:$initial:public" "1.0.1:$older:public"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  expect_requests 'graphql widget-v1.0.1 widget-v1.0.0'
  for state in bare prerelease; do
    remote "1.0.1:$older:public" "1.1.0:$newer:$state"
    plan_at "$newer"
    expect_requests 'graphql widget-v1.1.0 widget-v1.0.1'
  done
}

a_far_behind_source_asks_a_hundred_tags_a_request() {
  local i specs=() first=graphql second=graphql
  for ((i = 0; i < 120; i++)); do specs+=("2.0.$i:$next:public"); done
  for ((i = 119; i >= 20; i--)); do first+=" widget-v2.0.$i"; done
  for ((i = 19; i >= 0; i--)); do second+=" widget-v2.0.$i"; done
  second+=' widget-v1.0.1 widget-v1.0.0'
  remote "1.0.0:$initial:public" "1.0.1:$older:public" "${specs[@]}"
  plan_at "$newer"
  expect_superseded 1.0.1
  expect_requests "$first" "$second"
  expect_counted 2 122 121
}

a_refused_request_plans_nothing() {
  local words
  remote "1.0.1:$older:public"
  while IFS='|' read -r gh_refuse words; do
    plan_at "$newer"
    [ "$status" -eq 1 ] && [ -z "$result" ] && grep -Fq "$words" "$work/error" ||
      fail "expected $gh_refuse to stop the plan with: $words"
    expect_requests 'graphql widget-v1.0.1'
  done <<'ROWS'
no-repository|Could not resolve to a Repository with the name 'example/project'.
unpathed-error|Something went wrong while executing your query.
ROWS
  gh_refuse=''
}

previous_only_reads_the_published_ancestor() {
  remote "1.0.0:$initial:public" "1.1.0:$older:draft" "2.0.0:$newer:bare" "9.0.0:$side:public"
  checkout "$newer"
  rm -f -- "$work/notes.md"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        bash "$root/release-plan.sh" --previous-only widget-v 2> "$work/error"
  ) || status=$?
  [ "$status" -eq 0 ] && [ "$result" = 1.0.0 ] && [ ! -e "$work/notes.md" ] ||
    fail 'expected the published ancestor alone, with no release planning'
  plan
  [ "$status" -eq 0 ] && grep -Fxq 'previous=1.0.0' <<< "$result" ||
    fail 'expected normal planning to use the same previous release'
}

rollback_target() {
  : > "$work/output"
  : > "$work/summary"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        GITHUB_OUTPUT="$work/output" GITHUB_STEP_SUMMARY="$work/summary" \
        bash "$root/release-rollback-target.sh" widget-v "$work/source" "$1" 2>&1
  ) || status=$?
  : > "$work/error"
}

a_test_image_names_its_rollback_target() {
  local answer note tag
  remote "0.9.0:$initial:public" "1.0.0:$initial:public" "1.0.1:$older:bare" "1.0.2:$older:draft" \
    "1.0.3:$older:prerelease" "1.2.0:$newer:public"
  checkout "$newer"
  git clone -q "$origin" "$work/source"
  git -C "$work/source" checkout -q --detach "$older"
  rollback_target ''
  [ "$status" -ne 0 ] && [ ! -s "$work/output" ] && [ ! -s "$work/summary" ] &&
    grep -Fq '::error::The source commit does not contain widget-v1.2.0, the newest published release. Set rollback_target to widget-v1.0.0, the newest published release it contains, or merge main into its branch.' <<< "$result" ||
    fail 'expected no rollback_target on a source without the newest release to be refused at once, with its remedy'
  while IFS='|' read -r tag answer note; do
    rollback_target "$tag"
    [ "$status" -eq 0 ] && [ "$(< "$work/output")" = "version=$answer" ] && grep -Fq "$note" "$work/summary" ||
      fail "expected ${tag:-no tag} to give $answer and a summary that says: $note"
  done <<'ROWS'
widget-v1.0.0|1.0.0|`widget-v1.0.0`, which rollback_target names. The newest published release is `widget-v1.2.0`.
ROWS
  for tag in widget-v0.9.0 widget-v1.0.1 widget-v1.0.2 widget-v1.0.3 widget-v1.2.0 widget-v7.0.0 1.0.0 'widget-v1.0.0;id'; do
    rollback_target "$tag"
    [ "$status" -ne 0 ] && [ ! -s "$work/output" ] && [ ! -s "$work/summary" ] &&
      grep -Fq 'must be widget-v1.0.0, the newest published release that the source commit contains' <<< "$result" ||
      fail "expected $tag to be refused"
  done
  git -C "$work/source" checkout -q --detach "$newer"
  for tag in '' widget-v1.2.0; do
    rollback_target "$tag"
    [ "$status" -eq 0 ] && [ "$(< "$work/output")" = version=1.2.0 ] && grep -Fq ', the newest published release.' "$work/summary" ||
      fail "expected ${tag:-no tag} on a source with the newest release to give it and call it the newest"
  done
  remote "1.2.0:$newer:public"
  git -C "$work/source" checkout -q --detach "$older"
  rollback_target widget-v1.2.0
  [ "$status" -ne 0 ] && [ ! -s "$work/output" ] && grep -Fq 'contains no published widget-v* release' <<< "$result" ||
    fail 'expected a source older than every release to be refused'
  rollback_target ''
  [ "$status" -ne 0 ] && [ ! -s "$work/output" ] && [ ! -s "$work/summary" ] &&
    grep -Fq '::error::The source commit contains no published widget-v* release, so the rollback check has no release to compare with. Merge main into its branch.' <<< "$result" ||
    fail 'expected no rollback_target on a source older than every release to be refused at once, with its remedy'
}

# The workflow checkout is at $1 and the source at $2. No rollback_target.
rollback_target_of_source_at() {
  checkout "$1"
  rm -rf -- "$work/source"
  git clone -q "$origin" "$work/source"
  git -C "$work/source" checkout -q --detach "$2"
  rollback_target ''
}

# The source contains the newest published release of the workflow checkout and a newer one, as when a release turns
# public between the two lookups.
a_source_with_a_newer_release_is_compared_with_the_workflow_release() {
  remote "1.0.0:$older:public" "2.0.0:$next:public"
  rollback_target_of_source_at "$newer" "$next"
  [ "$status" -eq 0 ] && [ "$(< "$work/output")" = version=1.0.0 ] ||
    fail 'expected a source at next, with widget-v1.0.0 and widget-v2.0.0, to be compared with widget-v1.0.0 of the workflow checkout at newer'
  remote "1.0.0:$initial:public" "1.2.0:$newer:public"
  rollback_target_of_source_at "$older" "$newer"
  [ "$status" -eq 0 ] && [ "$(< "$work/output")" = version=1.0.0 ] ||
    fail 'expected a source at newer, with widget-v1.0.0 and widget-v1.2.0, to be compared with widget-v1.0.0 of the workflow checkout at older'
}

# With no published release, the rollback check has nothing to compare with and passes.
no_published_release_gives_the_rollback_check_none() {
  remote
  rollback_target_of_source_at "$newer" "$older"
  [ "$status" -eq 0 ] && [ "$(< "$work/output")" = version=0.0.0 ] ||
    fail 'expected no published release to give version 0.0.0, which the rollback check passes'
}

# widget-v1.10.0 is newer than widget-v1.9.0, though it sorts first as text.
the_rollback_target_check_compares_versions_by_number() {
  remote "1.9.0:$older:public" "1.10.0:$newer:public"
  rollback_target_of_source_at "$newer" "$older"
  [ "$status" -ne 0 ] && [ ! -s "$work/output" ] && grep -Fq 'does not contain widget-v1.10.0' <<< "$result" &&
    grep -Fq 'Set rollback_target to widget-v1.9.0' <<< "$result" ||
    fail 'expected a source at older, with widget-v1.9.0 alone, to be refused for lacking widget-v1.10.0 of the workflow checkout at newer'
  rollback_target_of_source_at "$older" "$newer"
  [ "$status" -eq 0 ] && [ "$(< "$work/output")" = version=1.9.0 ] ||
    fail 'expected a source at newer, with widget-v1.9.0 and widget-v1.10.0, to be compared with widget-v1.9.0 of the workflow checkout at older'
}

scenarios=("$@")
if [ "$#" -eq 0 ]; then
  scenarios=(
    only_public_releases_bound_the_notes
    previous_only_reads_the_published_ancestor
    a_test_image_names_its_rollback_target
    a_source_with_a_newer_release_is_compared_with_the_workflow_release
    no_published_release_gives_the_rollback_check_none
    the_rollback_target_check_compares_versions_by_number
    only_a_public_release_ships_an_older_source
    superseded_plugin_has_no_resolved_version
    forced_plugin_patch_without_source_changes
    cli_resolves_only_a_public_release
    unrelated_release_reads_are_required
    coalesced_and_reordered_pushes_lose_no_change
    a_reservation_belongs_to_its_source
    a_prerelease_is_not_adopted_as_reservation
    a_draft_is_answered_as_no_release
    a_draft_beside_a_published_release_is_the_published_release
    a_new_version_passes_the_highest_merged_tag
    npm_orphan_without_tag_bumps_past_published_version
    exact_remote_tags_identify_releases
    unreadable_state_plans_nothing
    a_first_release_under_plugins_plans_past_e404_alone
    the_walk_asks_github_once_for_a_hundred_tags
    a_far_behind_source_asks_a_hundred_tags_a_request
    a_refused_request_plans_nothing
  )
fi
for scenario in "${scenarios[@]}"; do
  "$scenario"
  printf 'PASS: %s\n' "$scenario"
done
