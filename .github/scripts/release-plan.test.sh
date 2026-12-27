#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
origin=$work/origin.git
export GIT_CONFIG_GLOBAL=$work/gitconfig GIT_CONFIG_NOSYSTEM=1
git config --global user.name Release
git config --global user.email release@example.invalid
mkdir -p "$work/bin" "$work/repo/widget/.changes/unreleased"
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "$#" -eq 4 && "$1" == api && "$2" == repos/example/project/releases/tags/* && "$3" == --jq ]] || exit 2
tag=${2##*/}
case $(awk -v tag="$tag" '$1 == tag { print $2 }' "$RELEASE_TAGS") in
  public) draft=false prerelease=false ;;
  draft) draft=true prerelease=false ;;
  prerelease) draft=false prerelease=true ;;
  invalid) draft=null prerelease=null ;;
  unreadable) echo 'gh: Server Error (HTTP 502)' >&2; exit 1 ;;
  *) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
esac
printf '{"tag_name":"%s","target_commitish":"main","draft":%s,"prerelease":%s,"assets":[]}\n' \
  "$tag" "$draft" "$prerelease" | jq -r "$4"
SH
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
[[ "$*" = 'view --json --prefer-online example version' ]] || exit 2
if [ "$NPM_LATEST" = unreadable ]; then
  echo 'npm error code E503' >&2
  echo '{"error":{"code":"E503"}}'
  exit 1
fi
printf '"%s"\n' "$NPM_LATEST"
SH
chmod +x "$work/bin/gh" "$work/bin/npm"

git init -q --bare -b main "$origin"
cd "$work/repo"
git init -q -b main
git remote add origin "$origin"
cat > widget/.changie.yaml <<'YAML'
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
git add widget
git commit -qm initial
initial=$(git rev-parse HEAD)

push() {
  local name=$1 kind=$2 type=$3
  printf 'kind: %s\nbody: %s\n' "$kind" "$name" > "widget/.changes/unreleased/$name.yaml"
  git add widget
  git commit -qm "$type: $name"
  git push -q origin HEAD
}
push older Fixed fix
older=$(git rev-parse HEAD)
push newer Added feat
newer=$(git rev-parse HEAD)
push next Fixed fix
next=$(git rev-parse HEAD)
git checkout -q -b side "$older"
push side Fixed fix
side=$(git rev-parse HEAD)
git checkout -q main

remote() {
  local entry version source state
  git -C "$origin" for-each-ref --format='delete %(refname)' refs/tags | git -C "$origin" update-ref --stdin
  : > "$work/releases"
  for entry in "$@"; do
    IFS=: read -r version source state <<< "$entry"
    git -C "$origin" tag "widget-v$version" "$source"
    printf 'widget-v%s %s\n' "$version" "$state" >> "$work/releases"
  done
}

annotate() {
  git -C "$origin" tag -f -a -m "$1" "widget-v$1" "widget-v$1^{commit}" >/dev/null
}

checkout() {
  rm -rf -- "$work/run"
  git clone -q "$origin" "$work/run"
  git -C "$work/run" checkout -q --detach "$1"
}

npm_latest=1.1.0
plan() {
  rm -f -- "$work/notes.md"
  status=0
  result=$(
    cd "$work/run" &&
      env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
        NPM_LATEST="$npm_latest" \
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
  outputs skip=false "version=$version" "previous=$previous" "tag=widget-v$version" notes=true ||
    fail "expected version $version after $previous"
  [ "$(sed -n 's/^- //p' "$work/notes.md" | sort)" = "$(printf '%s\n' "$@" | sort)" ] ||
    fail "expected exactly these changes in the notes: $*"
}

expect_skip() {
  outputs skip=true 'version=' "previous=$1" 'tag=' notes=false || fail "expected a skip after $1"
  [ ! -e "$work/notes.md" ] || fail 'a skipped plan wrote notes'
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
  expect_skip 1.0.1
  plan_at "$next"
  expect_skip 1.1.1
  plan_at "$side"
  expect_release 1.0.2 1.0.1 side
}

unrelated_release_reads_are_required() {
  local state
  remote "1.0.1:$older:public" "1.2.0:$side:public"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  remote "1.0.1:$older:public" "1.1.0:$next:public" "1.2.0:$side:public"
  plan_at "$newer"
  expect_skip 1.0.1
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
  expect_skip 1.0.0
  plan_at "$older"
  expect_skip 1.0.0
  remote "1.0.0:$initial:public" "1.1.0:$next:bare" "1.1.1:$newer:public"
  plan_at "$next"
  expect_release 1.1.2 1.1.1 next
}

a_reservation_belongs_to_its_source() {
  remote "1.0.1:$older:public"
  plan_at "$newer" --npm example
  expect_release 1.1.1 1.0.1 newer
  remote "1.0.1:$older:public" "1.1.0:$newer:bare"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  plan_at "$newer" --npm example
  expect_release 1.1.0 1.0.1 newer
  plan_at "$next"
  expect_release 1.1.1 1.0.1 newer next
  plan_at "$next" --npm example
  expect_release 1.1.1 1.0.1 newer next
  annotate 1.1.0
  plan_at "$newer" --npm example
  expect_release 1.1.0 1.0.1 newer
  remote "1.0.1:$older:public" "1.1.0:$newer:bare" "1.1.1:$newer:bare"
  plan_at "$newer" --npm example
  expect_release 1.1.1 1.0.1 newer
}

exact_remote_tags_identify_releases() {
  remote "1.0.1:$older:public" "1.2.0-rc.1:$newer:public"
  git -C "$origin" tag archive/refs/tags/widget-v1.1.0 "$older"
  plan_at "$newer"
  expect_release 1.1.0 1.0.1 newer
  push later Fixed fix
  remote "1.0.1:$older:public" "1.2.0:$(git rev-parse HEAD):public"
  annotate 1.2.0
  plan
  expect_skip 1.0.1
}

unreadable_state_plans_nothing() {
  local state
  for state in unreadable invalid; do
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
  git -C "$work/run" remote set-url origin "$work/absent.git"
  plan
  expect_failure
}

scenarios=("$@")
if [ "$#" -eq 0 ]; then
  scenarios=(
    only_public_releases_bound_the_notes
    only_a_public_release_ships_an_older_source
    unrelated_release_reads_are_required
    coalesced_and_reordered_pushes_lose_no_change
    a_reservation_belongs_to_its_source
    exact_remote_tags_identify_releases
    unreadable_state_plans_nothing
  )
fi
for scenario in "${scenarios[@]}"; do
  "$scenario"
  printf 'PASS: %s\n' "$scenario"
done
if [ "$#" -eq 0 ]; then
  bash "$root/release-readers.sh" "$root/../.."
fi
