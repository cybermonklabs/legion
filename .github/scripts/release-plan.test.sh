#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
mkdir -p "$work/bin" "$work/seed/widget/.changes/unreleased"

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
[[ "$#" -eq 4 && "$1" == api && "$2" == repos/example/project/releases/tags/* && "$3" == --jq ]] || exit 2
tag=${2##*/}
case $(awk -v tag="$tag" '$1 == tag { print $2 }' "$RELEASE_TAGS") in
  public) echo public ;;
  draft | prerelease) echo unpublished ;;
  invalid) echo unexpected ;;
  unreadable) echo 'gh: Service Unavailable (HTTP 503)' >&2; exit 1 ;;
  spoofed-502) echo 'gh: proxy got (HTTP 404) upstream (HTTP 502)' >&2; exit 1 ;;
  spoofed-bare) echo 'upstream error mentioning (HTTP 404)' >&2; exit 1 ;;
  spoofed-multiline) printf 'gh: upstream (HTTP 404)\ngh: Bad Gateway (HTTP 502)\n' >&2; exit 1 ;;
  *) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
esac
SH
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
[[ "$*" == 'view --json --prefer-online example version' ]] || exit 2
printf '%s\n' "$*" >> "$NPM_CALLS"
case "${NPM_LATEST:-}" in
  missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
  unreadable) echo '{"error":{"code":"E503"}}'; exit 1 ;;
  *) printf '"%s"\n' "$NPM_LATEST" ;;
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
  local spec version target state
  git -C "$origin" for-each-ref --format='delete %(refname)' refs/tags | git -C "$origin" update-ref --stdin
  : > "$work/releases"
  for spec in "$@"; do
    IFS=: read -r version target state <<< "$spec"
    git -C "$origin" update-ref "refs/tags/widget-v$version" "$(git -C "$origin" rev-parse "$target")"
    [ "$state" = bare ] || printf 'widget-v%s %s\n' "$version" "$state" >> "$work/releases"
  done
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
status=0
result=''
scenario=''
plan() {
  rm -f -- "$work/notes.md"
  : > "$work/npm-calls"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        NPM_LATEST="$npm_latest" NPM_CALLS="$work/npm-calls" \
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

unrelated_release_reads_are_required() {
  local state
  remote "1.0.1:$older:public" "1.2.0:$side:public"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  remote "1.0.1:$older:public" "1.1.0:$next:public" "1.2.0:$side:public"
  plan_at "$newer"
  expect_superseded 1.0.1
  for state in unreadable invalid; do
    remote "1.0.1:$older:public" "1.2.0:$side:$state"
    plan_at "$newer"
    expect_failure
  done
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

draft_or_prerelease_not_adopted_as_reservation() {
  local state
  npm_latest=missing
  for state in draft prerelease; do
    remote "1.0.1:$older:public" "1.1.0:$newer:$state"
    plan_at "$newer"
    expect_release 1.1.1 1.0.1 newer
    plan_at "$newer" --npm example
    expect_plugin_release 1.1.1 1.0.1 newer
  done
  npm_latest=1.1.0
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
  [ "$(<"$work/npm-calls")" = 'view --json --prefer-online example version' ] || fail 'the npm orphan was not read'
  remote
  plan_at "$newer" --npm example
  expect_plugin_release 33.0.1 0.0.0 older newer
  [ "$(<"$work/npm-calls")" = 'view --json --prefer-online example version' ] || fail 'npm was not read without any release tag'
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
  local state
  for state in unreadable invalid spoofed-502 spoofed-bare spoofed-multiline; do
    remote "1.0.1:$older:public" "1.1.0:$next:$state"
    plan_at "$newer"
    expect_failure
  done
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
  while IFS='|' read -r tag answer note; do
    rollback_target "$tag"
    [ "$status" -eq 0 ] && [ "$(< "$work/output")" = "version=$answer" ] && grep -Fq "$note" "$work/summary" ||
      fail "expected ${tag:-no tag} to give $answer and a summary that says: $note"
  done <<'ROWS'
|1.2.0|`widget-v1.2.0`, the newest published release.
widget-v1.0.0|1.0.0|`widget-v1.0.0`, which rollback_target names. The newest published release is `widget-v1.2.0`.
ROWS
  for tag in widget-v0.9.0 widget-v1.0.1 widget-v1.0.2 widget-v1.0.3 widget-v1.2.0 widget-v7.0.0 1.0.0 'widget-v1.0.0;id'; do
    rollback_target "$tag"
    [ "$status" -ne 0 ] && [ ! -s "$work/output" ] && [ ! -s "$work/summary" ] &&
      grep -Fq 'must be widget-v1.0.0, the newest published release that the source commit contains' <<< "$result" ||
      fail "expected $tag to be refused"
  done
  git -C "$work/source" checkout -q --detach "$newer"
  rollback_target widget-v1.2.0
  [ "$status" -eq 0 ] && grep -Fq ', the newest published release.' "$work/summary" ||
    fail 'expected the newest release by name to be called the newest'
  remote "1.2.0:$newer:public"
  git -C "$work/source" checkout -q --detach "$older"
  rollback_target widget-v1.2.0
  [ "$status" -ne 0 ] && [ ! -s "$work/output" ] && grep -Fq 'contains no published widget-v* release' <<< "$result" ||
    fail 'expected a source older than every release to be refused'
}

scenarios=("$@")
if [ "$#" -eq 0 ]; then
  scenarios=(
    only_public_releases_bound_the_notes
    previous_only_reads_the_published_ancestor
    a_test_image_names_its_rollback_target
    only_a_public_release_ships_an_older_source
    superseded_plugin_has_no_resolved_version
    unrelated_release_reads_are_required
    coalesced_and_reordered_pushes_lose_no_change
    a_reservation_belongs_to_its_source
    draft_or_prerelease_not_adopted_as_reservation
    a_new_version_passes_the_highest_merged_tag
    npm_orphan_without_tag_bumps_past_published_version
    exact_remote_tags_identify_releases
    unreadable_state_plans_nothing
    a_first_release_under_plugins_plans_past_e404_alone
    directory_placeholder_is_accepted_or_rejected
  )
fi
for scenario in "${scenarios[@]}"; do
  "$scenario"
  printf 'PASS: %s\n' "$scenario"
done
