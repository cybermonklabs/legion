#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
mkdir -p "$work/bin" "$work/seed/widget/.changes/unreleased"

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
if [[ $1 == api && $2 == repos/example/project/releases/assets/42 ]]; then
  [[ $3 == -H && $4 == 'Accept: application/octet-stream' ]] || exit 2
  echo fetched >> "$RETRY_DIR/fetches"
  [[ $ARCHIVE != unavailable ]] || exit 1
  cat "$RETRY_DIR/release.tgz"
  exit
fi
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
  assets='[]'
  if [[ -n ${ARCHIVE:-} && $tag == widget-v1.0.0 ]]; then
    [[ $ARCHIVE != lookup-error ]] || exit 1
    digest=$(sha256sum < "$RETRY_DIR/release.tgz")
    [[ $ARCHIVE != corrupt ]] || digest=$(printf '%064d' 0)
    assets=$(jq -nc --arg d "sha256:${digest%% *}" '[
      {name:"elsewhere-1.0.0.tgz", id:41},
      {name:"example-widget-1.0.0.tgz", id:42, digest:$d, state:"uploaded"}]')
  fi
  jq --argjson assets "$assets" '.assets = $assets | .published_at =
    (if env.AGE == "missing" then null elif env.AGE == "invalid" then "bad-date"
     else (((env.RELEASE_TEST_NOW // now) | tonumber) - ((env.AGE // "3600") | tonumber) | todateiso8601) end)' <<< "$release" | jq -r "$4"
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
lookup='^ (r[0-9]+): release\(tagName: "([^"]*)"\) \{ isDraft isPrerelease publishedAt \}(.*)$'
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
      if .state == "public" then {isDraft: false, isPrerelease: false, publishedAt:
        (if env.AGE == "missing" then null elif env.AGE == "invalid" then "bad-date"
         else (((env.RELEASE_TEST_NOW // now) | tonumber) - ((env.AGE // "3600") | tonumber) | todateiso8601) end)}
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
[[ $# -eq 5 && "$1 $2 $3 $5" == 'view --json --prefer-online versions' ]] || { echo "the npm fake does not model: npm $*" >&2; exit 2; }
for setting in "${npm_config_offline:-}" "${NPM_CONFIG_OFFLINE:-}" "${npm_config_prefer_offline:-}" "${NPM_CONFIG_PREFER_OFFLINE:-}"; do
  [ -z "$setting" ] || { echo 'the npm fake does not model npm told to answer from its cache' >&2; exit 2; }
done
name=$4
printf '%s\n' "$*" >> "$NPM_CALLS"
reply=${NPM_LATEST:-}
override=NPM_OVERRIDE_$name
if [ -n "${!override+set}" ]; then reply=${!override}; fi
case "$reply" in
  missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
  unreadable) echo '{"error":{"code":"E503"}}'; exit 1 ;;
  null) echo null ;;
  pair) echo '"1.0.0" "1.10.0"' ;;
  escaped) printf '%s\n' '"1.0.0\n"'; exit 0 ;;
  nul) printf '%s\n' '"1.0.0\u0000"'; exit 0 ;;
  string-null) echo '"1.0.0" null'; exit 0 ;;
  single) printf '"1.0.0"\n' ;;
  \[*) echo "$reply" ;;
  *) printf '["%s"]\n' "$reply" ;;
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

forced_patch_runs_no_pack_comparison() {
  local scripts=$work/forced-scripts
  mkdir -p "$scripts"
  cp "$root/release-plan.sh" "$scripts/"
  cat > "$scripts/release-pack-decision.sh" <<'MOCK'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$DECISION_CALLS"
printf 'unchanged\n'
MOCK
  chmod +x "$scripts/release-pack-decision.sh"
  forced_plan() {
    rm -f -- "$work/notes.md"; : > "$work/npm-calls"; : > "$work/decision-calls"; status=0
    result=$(cd "$work/run" && env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" NPM_LATEST="$npm_latest" NPM_CALLS="$work/npm-calls" DECISION_CALLS="$work/decision-calls" bash "$scripts/release-plan.sh" widget-v widget "$work/notes.md" --npm example "$@" 2> "$work/error") || status=$?
  }
  remote "1.0.1:$older:public" "1.1.0:$next:public"
  checkout "$next"
  forced_plan
  outputs skip=true superseded=false 'version=' previous=1.1.0 notes=false resolved_version=1.1.0 ||
    fail 'expected the unchanged comparison to skip the plugin'
  [ -s "$work/decision-calls" ] || fail 'the plan ran no comparison'
  forced_plan --force-patch
  outputs skip=false superseded=false version=1.1.1 previous=1.1.0 tag=widget-v1.1.1 notes=false resolved_version=1.1.1 ||
    fail 'expected a forced patch'
  [ ! -s "$work/decision-calls" ] || fail "--force-patch ran the comparison: $(<"$work/decision-calls")"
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
  [ "$(<"$work/npm-calls")" = 'view --json --prefer-online example versions' ] || fail 'the npm orphan was not read'
  remote
  plan_at "$newer" --npm example
  expect_plugin_release 33.0.1 0.0.0 older newer
  [ "$(<"$work/npm-calls")" = 'view --json --prefer-online example versions' ] || fail 'npm was not read without any release tag'
  npm_latest='["33.0.0","0.0.0-stage","32.1.0"]'
  remote "32.0.0:$older:public"
  plan_at "$newer" --npm example
  expect_plugin_release 33.0.1 32.0.0 newer
  npm_latest=0.0.0-stage
  plan_at "$newer" --npm example
  expect_plugin_release 32.1.0 32.0.0 newer
  npm_latest=1.1.0
}

a_revert_past_unpublished_version_still_ships() {
  remote "1.0.0:$initial:public" "1.1.0:$newer:prerelease"
  npm_latest=1.1.0
  plan_at "$next" --content-decision unchanged --npm example
  expect_plugin_release 1.1.1 1.0.0 older newer next
  [ "$(<"$work/npm-calls")" = 'view --json --prefer-online example versions' ] ||
    fail 'expected exactly one npm read for tagged-but-unpublished revert'

  remote "1.0.0:$initial:public" "1.1.0:$newer:bare"
  npm_latest=1.0.0
  plan_at "$next" --content-decision unchanged --npm example
  expect_plugin_release 1.1.1 1.0.0 older newer next
  [ "$(<"$work/npm-calls")" = 'view --json --prefer-online example versions' ] ||
    fail 'expected exactly one npm read for reserved-only revert'

  remote "1.0.0:$initial:public"
  npm_latest=1.1.0
  plan_at "$next" --content-decision unchanged --npm example
  expect_plugin_release 1.1.1 1.0.0 older newer next
  [ "$(<"$work/npm-calls")" = 'view --json --prefer-online example versions' ] ||
    fail 'expected exactly one npm read for tagless npm orphan revert'

  remote "1.0.0:$initial:public" "1.1.0:$newer:prerelease" "1.1.1:$next:public"
  npm_latest=1.1.1
  plan_at "$next" --content-decision unchanged --npm example
  outputs skip=true superseded=false 'version=' 'previous=1.1.1' notes=false 'resolved_version=1.1.1' ||
    fail 'expected skip after repair is public'
  [ ! -e "$work/notes.md" ] || fail 'a repaired skip wrote notes'

  remote "1.0.0:$initial:public"
  npm_latest=1.0.0
  plan_at "$next" --content-decision unchanged --npm example
  outputs skip=true superseded=false 'version=' 'previous=1.0.0' notes=false 'resolved_version=1.0.0' ||
    fail 'expected skip when genuinely unchanged'

  remote "1.0.0:$initial:public" "1.1.0:$newer:prerelease"
  plan_at "$next" --content-decision unchanged
  expect_release 1.1.1 1.0.0 older newer next

  remote "1.0.0:$initial:public"
  plan_at "$next" --content-decision unchanged
  expect_skip 1.0.0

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
directory_placeholder_is_accepted_or_rejected() {
  local anchor
  mkdir -p "$work/seed/plugins/anchor/.changes/unreleased"
  cp "$work/seed/widget/.changie.yaml" "$work/seed/plugins/anchor/.changie.yaml"
  touch "$work/seed/plugins/anchor/.changes/unreleased/.gitkeep"
  git -C "$work/seed" add plugins/anchor
  git -C "$work/seed" commit -qm 'feat: anchor plugin with placeholder'
  anchor=$(git -C "$work/seed" rev-parse HEAD)
  git -C "$work/seed" push -q origin main
  git -C "$work/run" fetch -q origin main
  anchor_plan() {
    rm -f -- "$work/notes.md"
    : > "$work/npm-calls"
    status=0
    result=$(
      cd "$work/run" &&
        env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
          NPM_LATEST="$npm_latest" NPM_CALLS="$work/npm-calls" \
          bash "$root/release-plan.sh" anchor-v plugins/anchor "$work/notes.md" --npm example "$@" -- plugins/anchor/ 2> "$work/error"
    ) || status=$?
  }

  remote
  checkout "$anchor"
  npm_latest=missing
  anchor_plan --content-decision unchanged
  [ "$status" -eq 0 ] || fail 'placeholder alone with unchanged must not error'
  grep -q 'skip=true' <<< "$result" ||
    fail 'expected skip for unchanged placeholder alone'

  remote "1.0.0:$initial:public"
  checkout "$anchor"
  npm_latest=1.0.0
  anchor_plan --content-decision changed
  [ "$status" -eq 0 ] || fail 'placeholder alone with changed must not error'
  grep -Fxq 'skip=false' <<< "$result" || fail 'expected skip=false for changed placeholder'
  grep -Fxq 'version=1.0.1' <<< "$result" || fail 'expected auto-increment to 1.0.1'
  grep -Fxq 'notes=false' <<< "$result" || fail 'placeholder alone must not produce notes'
  [ ! -e "$work/notes.md" ] || fail 'notes file must not exist for placeholder alone'

  printf 'kind: Added\nbody: Anchor feature\n' > "$work/seed/plugins/anchor/.changes/unreleased/anchor-feature.yaml"
  git -C "$work/seed" add plugins/anchor
  git -C "$work/seed" commit -qm 'feat: anchor fragment'
  anchor=$(git -C "$work/seed" rev-parse HEAD)
  git -C "$work/seed" push -q origin main
  git -C "$work/run" fetch -q origin main
  remote
  checkout "$anchor"
  npm_latest=0.1.0
  anchor_plan
  [ "$status" -eq 0 ] || fail 'placeholder with real fragment must succeed'
  [ "$(sed -n 's/^- //p' "$work/notes.md")" = 'Anchor feature' ] ||
    fail 'expected the anchor fragment in the notes'

  touch "$work/seed/plugins/anchor/.changes/unreleased/junk.txt"
  git -C "$work/seed" add plugins/anchor
  git -C "$work/seed" commit -qm 'bad: junk file'
  anchor=$(git -C "$work/seed" rev-parse HEAD)
  git -C "$work/seed" push -q origin main
  git -C "$work/run" fetch -q origin main
  checkout "$anchor"
  anchor_plan
  [ "$status" -ne 0 ] || fail 'junk.txt must be rejected'
  grep -q 'Not a Changie fragment' "$work/error" || fail 'expected rejection for junk.txt'

  git -C "$work/seed" rm -q plugins/anchor/.changes/unreleased/junk.txt
  mkdir -p "$work/seed/plugins/anchor/.changes/unreleased/sub"
  printf 'kind: Added\nbody: nested\n' > "$work/seed/plugins/anchor/.changes/unreleased/sub/nested.yaml"
  git -C "$work/seed" add plugins/anchor
  git -C "$work/seed" commit -qm 'bad: nested yaml'
  anchor=$(git -C "$work/seed" rev-parse HEAD)
  git -C "$work/seed" push -q origin main
  git -C "$work/run" fetch -q origin main
  checkout "$anchor"
  anchor_plan
  [ "$status" -ne 0 ] || fail 'nested yaml must be rejected'
  grep -q 'Not a Changie fragment' "$work/error" || fail 'expected rejection for nested yaml'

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

npm_malformed_refuses_to_plan() {
  remote "1.0.0:$initial:public"
  npm_latest=null
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected null to be caught'

  npm_latest=abc
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected non-semver to be caught'

  npm_latest=01.0.0
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected leading zero to be caught'

  npm_latest=pair
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected pair to be caught'

  npm_latest=escaped
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected encoded newline to be caught'

  npm_latest=nul
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected encoded NUL to be caught'

  npm_latest=string-null
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected string-null multi-doc to be caught'
  npm_latest=1.1.0
}

npm_prerelease_bumps_past_base_version() {
  remote "1.0.0:$initial:public"
  npm_latest='["1.0.0","1.1.0-beta.1"]'
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.1 1.0.0 older newer
  npm_latest=1.1.0
}

npm_malformed_prerelease_mixtures() {
  remote "1.0.0:$initial:public"

  npm_latest='["1.0.0","2.0.0-."]'
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected trailing dot prerelease to be caught'

  npm_latest='["1.0.0","2.0.0-alpha..2"]'
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected double dot prerelease to be caught'

  npm_latest='["1.0.0","2.0.0-alpha.02"]'
  plan_at "$newer" --npm example
  expect_failure
  grep -q 'npm returned no valid version' "$work/error" || fail 'expected leading zero numeric prerelease to be caught'

  npm_latest='["1.0.0","1.1.0-rc.1"]'
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.1 1.0.0 older newer

  npm_latest='["1.0.0","1.1.0-0alpha"]'
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.1 1.0.0 older newer

  npm_latest=1.1.0
}

npm_single_string_version() {
  remote "1.0.0:$initial:public"
  npm_latest='single'
  plan_at "$newer" --npm example
  expect_plugin_release 1.1.0 1.0.0 older newer
  npm_latest=1.1.0
}

npm_occupied_stable_outside_latest_forces_above_on_revert() {
  remote "1.0.0:$initial:public" "1.1.0:$newer:prerelease"
  checkout "$next"
  rm -f -- "$work/notes.md"
  : > "$work/npm-calls"
  : > "$work/gh-calls"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        GH_CALLS="$work/gh-calls" NPM_LATEST='["1.5.0-beta.1","2.0.0","1.0.0"]' NPM_CALLS="$work/npm-calls" \
        NPM_OVERRIDE_other='["3.0.0","1.5.0","1.0.0"]' \
        bash "$root/release-plan.sh" widget-v widget "$work/notes.md" --content-decision unchanged --npm example --npm other -- widget 2> "$work/error"
  ) || status=$?
  [ "$status" -eq 0 ] || fail 'expected success with occupied stable outside latest on revert'
  grep -Fxq 'version=3.0.1' <<< "$result" || fail 'expected version bump past highest occupied stable (3.0.0)'
  grep -Fxq 'previous=1.0.0' <<< "$result" || fail 'expected previous to be the last public tag'
  grep -Fxq 'notes=true' <<< "$result" || fail 'expected notes for a revert past occupied stable'
  [ "$(sed -n 's/^- //p' "$work/notes.md" | sort)" = "$(printf '%s\n' newer next older | sort)" ] ||
    fail 'expected notes to span from public tag through the revert'
  local example_reads other_reads
  example_reads=$(awk '$4=="example"{n++} END{print n+0}' "$work/npm-calls")
  other_reads=$(awk '$4=="other"{n++} END{print n+0}' "$work/npm-calls")
  [ "$example_reads" -eq 1 ] && [ "$other_reads" -eq 1 ] || fail "expected 1 lookup each but got example=$example_reads other=$other_reads"
  npm_latest=1.1.0
}

npm_missing_with_existing_release_errors() {
  remote "1.0.0:$initial:public"
  npm_latest=missing
  plan_at "$newer" --content-decision unchanged --npm example
  expect_failure
  grep -q 'E404 but has prior release' "$work/error" || fail 'expected E404 error with existing release'
  npm_latest=1.1.0
}

npm_second_package_ahead_bumps_version() {
  remote "1.0.0:$initial:public"
  checkout "$newer"
  rm -f -- "$work/notes.md"
  : > "$work/npm-calls"
  : > "$work/gh-calls"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        GH_CALLS="$work/gh-calls" NPM_LATEST=1.0.1 NPM_CALLS="$work/npm-calls" \
        NPM_OVERRIDE_other=2.0.0 \
        bash "$root/release-plan.sh" widget-v widget "$work/notes.md" --npm example --npm other -- widget 2> "$work/error"
  ) || status=$?
  [ "$status" -eq 0 ] || fail 'expected success with second package ahead'
  grep -Fxq 'version=2.0.1' <<< "$result" || fail 'expected version bump past second package'
  local example_reads other_reads
  example_reads=$(awk '$4=="example"{n++} END{print n+0}' "$work/npm-calls")
  other_reads=$(awk '$4=="other"{n++} END{print n+0}' "$work/npm-calls")
  [ "$example_reads" -eq 1 ] && [ "$other_reads" -eq 1 ] || fail "expected 1 read each but got example=$example_reads other=$other_reads"
}

npm_second_package_error_refuses_plan() {
  remote "1.0.0:$initial:public"
  checkout "$newer"
  rm -f -- "$work/notes.md"
  : > "$work/npm-calls"
  : > "$work/gh-calls"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        GH_CALLS="$work/gh-calls" NPM_LATEST=1.0.1 NPM_CALLS="$work/npm-calls" \
        NPM_OVERRIDE_other=unreadable \
        bash "$root/release-plan.sh" widget-v widget "$work/notes.md" --npm example --npm other -- widget 2> "$work/error"
  ) || status=$?
  expect_failure
  grep -q 'npm lookup failed' "$work/error" || fail 'expected error from second package failure'
  local example_reads other_reads
  example_reads=$(awk '$4=="example"{n++} END{print n+0}' "$work/npm-calls")
  other_reads=$(awk '$4=="other"{n++} END{print n+0}' "$work/npm-calls")
  [ "$example_reads" -eq 1 ] && [ "$other_reads" -eq 1 ] || fail "expected 1 read each but got example=$example_reads other=$other_reads"
}

npm_bootstrap_caches_read() {
  local boot_scripts count
  boot_scripts=$work/boot-scripts
  mkdir -p "$boot_scripts"
  cp "$root/release-plan.sh" "$boot_scripts/"
  cat > "$boot_scripts/release-pack-decision.sh" <<'MOCK'
#!/usr/bin/env bash
case "$2" in 1.0.0) printf 'unchanged\n' ;; *) printf 'nonexistent %s\n' "$2" >&2; exit 1 ;; esac
MOCK
  chmod +x "$boot_scripts/release-pack-decision.sh"
  boot_plan() {
    rm -f -- "$work/notes.md"; : > "$work/npm-calls"; : > "$work/gh-calls"; status=0
    result=$( cd "$work/run" && env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" GH_CALLS="$work/gh-calls" NPM_LATEST="$npm_latest" NPM_CALLS="$work/npm-calls" bash "$boot_scripts/release-plan.sh" widget-v widget "$work/notes.md" --npm example 2> "$work/error" ) || status=$?
  }
  remote
  checkout "$newer"
  npm_latest=1.0.0; boot_plan
  [ "$status" -eq 0 ] || fail 'expected success for bootstrap cache test'
  outputs skip=true superseded=false 'version=' 'previous=1.0.0' notes=false 'resolved_version=1.0.0' || fail 'expected skip from bootstrap unchanged with cached npm read'
  count=$(wc -l < "$work/npm-calls")
  [ "$count" -eq 1 ] || fail "expected 1 npm call but got $count"
  npm_latest='["1.0.0","2.0.0-beta.1"]'; boot_plan
  [ "$status" -eq 0 ] || fail 'mixed stable+prerelease: comparator must not receive invented 2.0.0'
  outputs skip=false superseded=false 'version=2.0.1' 'previous=1.0.0' 'tag=widget-v2.0.1' notes=true 'resolved_version=2.0.1' || fail 'mixed: bump above prerelease after comparison to stable'
  npm_latest='["2.0.0-beta.1"]'; boot_plan
  [ "$status" -eq 0 ] || fail 'prerelease only: expected success without pack comparison'
  grep -Fxq 'version=2.0.1' <<< "$result" || fail 'prerelease only: expected version 2.0.1 above base 2.0.0'
  grep -Fxq 'previous=0.0.0' <<< "$result" || fail 'prerelease only: expected previous 0.0.0 with no stable archive'
  npm_latest=1.1.0
}

npm_numeric_ordering() {
  remote "1.9.0:$older:public"
  npm_latest=1.10.0
  plan_at "$newer" --content-decision unchanged --npm example
  [ "$status" -eq 0 ] || fail 'expected success for numeric ordering test'
  grep -Fxq 'skip=false' <<< "$result" || fail 'expected no skip when npm is numerically ahead'
  grep -Fxq 'version=1.10.1' <<< "$result" || fail 'expected version 1.10.1 past numeric npm version'
  npm_latest=1.1.0
}

npm_skip_decision_checks_all_packages() {
  remote "1.0.0:$initial:public"
  checkout "$newer"
  rm -f -- "$work/notes.md"
  : > "$work/npm-calls"
  : > "$work/gh-calls"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        GH_CALLS="$work/gh-calls" NPM_LATEST=1.0.0 NPM_CALLS="$work/npm-calls" \
        NPM_OVERRIDE_other=1.1.0 \
        bash "$root/release-plan.sh" widget-v widget "$work/notes.md" --content-decision unchanged --npm example --npm other -- widget 2> "$work/error"
  ) || status=$?
  [ "$status" -eq 0 ] || fail 'expected success when second package is ahead'
  grep -Fxq 'skip=false' <<< "$result" || fail 'expected no skip when npm is ahead'
  local example_reads other_reads
  example_reads=$(awk '$4=="example"{n++} END{print n+0}' "$work/npm-calls")
  other_reads=$(awk '$4=="other"{n++} END{print n+0}' "$work/npm-calls")
  [ "$example_reads" -eq 1 ] && [ "$other_reads" -eq 1 ] || fail "expected 1 read each but got example=$example_reads other=$other_reads"
}

highest_merged_forces_release_on_unchanged() {
  remote "1.0.0:$initial:public" "1.1.0:$newer:prerelease"
  plan_at "$next" --content-decision unchanged --npm example
  [ "$status" -eq 0 ] || fail 'expected success when highest_merged forces release'
  grep -Fxq 'skip=false' <<< "$result" || fail 'expected no skip when highest_merged exists'
  npm_latest=1.1.0
}

recent_release_archive_retries() (
  local fake=$work/registry
  mkdir -p "$fake"
  cat > "$fake/bun" <<'SH'
#!/usr/bin/env bash
[[ $1 == install ]] && exit 0
[[ "$1 $2 $3" == 'pm pack --destination' ]] || exit 2
if [[ -n ${ARCHIVE:-} ]]; then
  [[ -z ${GH_TOKEN:-} && -z ${GITHUB_TOKEN:-} ]] || exit 3
  tar -czf "$4/head.tgz" -C "$RETRY_DIR" package
  exit
fi
tar -czf "$4/head.tgz" . || exit 2
cp "$4/head.tgz" "$RETRY_DIR/same.tgz"
SH
  cat > "$fake/npm" <<'SH'
#!/usr/bin/env bash
if [[ $1 == view ]]; then printf '"%s"\n' "${LISTED_VERSION:-1.0.0}"; exit 0; fi
[[ $1 == pack && $2 == *@1.0.0 && $3 == --pack-destination && $5 == --prefer-online ]] || exit 2
echo "$2" >> "$RETRY_DIR/calls"
if (( $(wc -l < "$RETRY_DIR/calls") <= FAILURES )); then
  printf partial > "$4/aborted.tgz"
  if [[ $2 == alias@* ]]; then CODE=${CODE#*,}; else CODE=${CODE%%,*}; fi
  if [[ $CODE == legacy ]]; then echo 'npm ERR! code E404' >&2; else echo "npm error code $CODE" >&2; fi
  exit 1
fi
cp "$RETRY_DIR/same.tgz" "$4/previous.tgz"
SH
  printf '%s\n' '#!/usr/bin/env bash' 'echo "$1" >> "$RETRY_DIR/waits"' > "$fake/sleep"
  cat > "$fake/date" <<'SH'
#!/usr/bin/env bash
[[ $* == '-u +%s' ]] || exit 2
awk -v start="$RELEASE_TEST_NOW" '{start+=$1} END {print start}' "$RETRY_DIR/waits"
SH
  chmod +x "$fake"/{npm,bun,sleep,date}
  RELEASE_TEST_NOW=$(date -u +%s)
  export RELEASE_TEST_NOW
  checkout "$initial"
  unset LEGION_LAZY_BUN_CHECKOUT_INSTALL LEGION_LAZY_BUN_CHECKOUT_TOOL
  check_download() {
    local age=$1 code=$2 failures=$3 calls=$4 wait=$5 expected=$6 state=${7:-public}
    local names=(--npm example)
    if [[ -n ${ARCHIVE:-} ]]; then names=(--npm @example/widget); fi
    if [[ ${8:-} == alias ]]; then names+=(--npm alias); fi
    remote "1.0.0:$initial:$state"
    : > "$fake/calls"
    : > "$fake/waits"
    status=0
    result=$(
      cd "$work/run" &&
        env PATH="$fake:$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
          RELEASE_SOURCE_ROOT="$work/run" RETRY_DIR="$fake" CODE="$code" FAILURES="$failures" AGE="$age" LISTED_VERSION="${LISTED_VERSION:-1.0.0}" \
          bash "$root/release-plan.sh" widget-v widget "$work/notes.md" "${names[@]}" -- 2> "$work/error"
    ) || status=$?
    [[ $(wc -l < "$fake/calls") == "$calls" ]] || fail "age $age, $code: expected $calls downloads"
    [[ $(awk '{s+=$1} END {print s+0}' "$fake/waits") == "$wait" ]] || fail "age $age, $code: expected $wait seconds"
    if [[ ${8:-} == alias ]]; then
      [[ $(cat "$fake/calls") == $'example@1.0.0\nalias@1.0.0' ]] || fail 'did not try both names in order'
    fi
    if [[ $expected == 1.* ]]; then
      outputs skip=false superseded=false "version=$expected" previous=1.0.0 "tag=widget-v$expected" notes=false "resolved_version=$expected" || fail 'wrong next version'
    elif [[ $expected == skip ]]; then
      [[ $status == 0 && $result == skip=true* ]] || fail 'expected identical archive to skip the release'
    else
      [[ $status != 0 && -z $result ]] || fail 'planned a release with unknown prior content'
      grep -Eq 'cannot establish prior content|pack comparison against npm .* failed' "$work/error" || fail 'missing comparison failure'
      if [[ $code == *,* ]]; then
        if [[ $code == E500,E403 ]]; then
          grep -Fq 'could not download example@1.0.0' "$work/error" || fail 'lost the failing primary package'
          grep -Fq 'npm error code E500' "$work/error" || fail 'lost the server error'
        fi
        local denied=example
        if [[ $code == *,E403 ]]; then denied=alias; fi
        grep -Fq "could not download $denied@1.0.0" "$work/error" || fail 'reported the wrong package name'
        grep -Fq 'npm error code E403' "$work/error" || fail 'lost the permission error'
      fi
    fi
  }
  check_download 30 E500,E403 2 2 0 fail public alias
  check_download 120 ETARGET 1 2 30 skip
  check_download 650 E404 2 3 60 skip
  check_download 30 E404 1 2 30 skip draft-over-public
  check_download 104 ETARGET 10 11 300 skip
  check_download 30 E404 20 21 600 skip
  check_download 90 E404 48 49 1440 skip
  check_download 1655 ETARGET 5 6 145 skip
  check_download 1655 E404 6 6 145 fail
  check_download 1799 E404 2 2 1 fail
  check_download 0 ETARGET 61 61 1800 fail
  check_download 3600 E404 1 1 0 fail
  check_download 30 E403 1 1 0 fail
  check_download -600 E404 1 1 0 fail
  check_download 30 E404 0 1 0 skip
  check_download 30 E404 1 2 0 skip public alias
  check_download 30 E403,E404 2 2 0 fail public alias
  check_download 30 E404,E403 2 2 0 fail public alias
  check_download 30 legacy 1 2 30 skip
  check_download missing E404 1 1 0 fail
  check_download invalid E404 1 1 0 fail
  check_download 30 E404 1 1 0 fail bare
  check_download 1800 E404 1 1 0 fail

  mkdir "$fake/package"
  printf '%s\n' '{"name":"@example/widget","version":"1.0.0"}' > "$fake/package/package.json"
  tar -czf "$fake/release.tgz" -C "$fake" package
  export ARCHIVE=present GH_TOKEN=fixture GITHUB_TOKEN=fixture
  check_download 3600 ETARGET 1 0 0 skip
  [[ $(cat "$fake/fetches") == fetched ]] || fail 'did not use the matching release archive'
  LISTED_VERSION=0.9.9 check_download 3600 ETARGET 1 0 0 1.0.1
  LISTED_VERSION=1.0.0-rc.1 check_download 3600 ETARGET 1 0 0 1.0.1
  LISTED_VERSION=1.0.4 check_download 3600 ETARGET 1 0 0 1.0.5
  echo changed > "$fake/package/new-file"
  check_download 30 E404 1 0 0 1.0.1 draft-over-public
  for ARCHIVE in corrupt unavailable lookup-error; do
    check_download 3600 ETARGET 1 0 0 fail
  done
  ARCHIVE=present
  for manifest in '{"name":"@example/other","version":"1.0.0"}' '{"name":"@example/widget","version":"1.0.1"}'; do
    echo "$manifest" > "$fake/package/package.json"
    tar -czf "$fake/release.tgz" -C "$fake" package
    check_download 3600 ETARGET 1 0 0 fail
  done
)

scenarios=("$@")
if [ "$#" -eq 0 ]; then
  scenarios=(
    recent_release_archive_retries
    only_public_releases_bound_the_notes
    previous_only_reads_the_published_ancestor
    a_test_image_names_its_rollback_target
    a_source_with_a_newer_release_is_compared_with_the_workflow_release
    no_published_release_gives_the_rollback_check_none
    the_rollback_target_check_compares_versions_by_number
    only_a_public_release_ships_an_older_source
    superseded_plugin_has_no_resolved_version
    forced_plugin_patch_without_source_changes
    forced_patch_runs_no_pack_comparison
    cli_resolves_only_a_public_release
    unrelated_release_reads_are_required
    coalesced_and_reordered_pushes_lose_no_change
    a_reservation_belongs_to_its_source
    a_prerelease_is_not_adopted_as_reservation
    a_draft_is_answered_as_no_release
    a_draft_beside_a_published_release_is_the_published_release
    a_new_version_passes_the_highest_merged_tag
    npm_orphan_without_tag_bumps_past_published_version
    a_revert_past_unpublished_version_still_ships
    exact_remote_tags_identify_releases
    unreadable_state_plans_nothing
    a_first_release_under_plugins_plans_past_e404_alone
    directory_placeholder_is_accepted_or_rejected
    the_walk_asks_github_once_for_a_hundred_tags
    a_far_behind_source_asks_a_hundred_tags_a_request
    a_refused_request_plans_nothing
    npm_malformed_refuses_to_plan
    npm_prerelease_bumps_past_base_version
    npm_malformed_prerelease_mixtures
    npm_single_string_version
    npm_occupied_stable_outside_latest_forces_above_on_revert
    npm_missing_with_existing_release_errors
    npm_second_package_ahead_bumps_version
    npm_second_package_error_refuses_plan
    npm_bootstrap_caches_read
    npm_numeric_ordering
    npm_skip_decision_checks_all_packages
    highest_merged_forces_release_on_unchanged
  )
fi
for scenario in "${scenarios[@]}"; do
  "$scenario"
  printf 'PASS: %s\n' "$scenario"
done
