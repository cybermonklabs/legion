#!/usr/bin/env bash
# release-check-daemon-rollback.sh with the previous release named by its version, as the release
# job names it, or by its commit, as a rollback names the image it returns to.
set -euo pipefail
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

repo="$work/repo"
migrations=packages/daemon/internal/store/migrations
mkdir -p "$repo/.github/scripts" "$repo/$migrations" "$work/bin"
cp "$script_dir/release-check-daemon-rollback.sh" "$repo/.github/scripts/"
git init -q -b main "$repo"
git -C "$repo" config user.name "rollback check fixture"
git -C "$repo" config user.email "rollback-check-fixture@example.com"

commit_file() {
  printf '%s\n' "$2" > "$repo/$1"
  git -C "$repo" add -A
  git -C "$repo" commit -qm "$3"
  git -C "$repo" rev-parse HEAD
}
previous=$(commit_file "$migrations/0001_init.up.sql" 'select 1;' 'the previous release')
git -C "$repo" tag legion-v1.2.3 "$previous"
candidate=$(commit_file "$migrations/0002_next.up.sql" 'select 2;' 'the candidate, which adds a migration')
later=$(commit_file notes.txt 'no migration' 'a commit that adds no migration')
git -C "$repo" checkout -q -b aside "$previous"
aside=$(commit_file notes.txt 'aside' 'a commit that is not in the candidate history')
git -C "$repo" tag legion-v1.2.4 "$aside"

# The checker the script builds records the arguments it is given, and runs nothing else.
cat > "$work/bin/go" <<'GO'
#!/bin/sh
while [ $# -gt 0 ]; do
  if [ "$1" = -o ]; then out=$2; fi
  shift
done
printf '#!/bin/sh\necho "$*" > "$RECORD"\n' > "$out"
chmod +x "$out"
GO
chmod +x "$work/bin/go"

# run <previous> <candidate>: run the script in a checkout of the candidate, as the release job does.
run() {
  rm -f "$work/record"
  git -C "$repo" checkout -q --detach "$2"
  set +e
  out=$(cd "$repo" && PATH="$work/bin:$PATH" RECORD="$work/record" LEGION_TEST_PG_DSN=postgres://unused@127.0.0.1:1/unused \
    "$repo/.github/scripts/release-check-daemon-rollback.sh" "$1" "$2" 2>&1)
  rc=$?
  set -e
  recorded=none
  if [[ -f $work/record ]]; then recorded=$(<"$work/record"); fi
}

echo "Case: the previous release named by its commit"
run "$previous" "$candidate"
check "the checker replays from that commit" "$(is "$rc|$recorded" "0|--replay $previous $candidate")"

echo "Case: the previous release named by its commit in upper case"
run "${previous^^}" "$candidate"
check "the checker replays from that commit, in lower case" "$(is "$rc|$recorded" "0|--replay $previous $candidate")"

echo "Case: the previous release named by its version, as the release job names it"
run 1.2.3 "$candidate"
check "the checker replays from the release's tag" "$(is "$rc|$recorded" "0|--replay refs/tags/legion-v1.2.3 $candidate")"

echo "Case: a commit that is not in the candidate's history"
run "$aside" "$candidate"
check "the script refuses it and runs no checker" "$(is "$rc|$recorded|$(contains "$out" "does not contain the previous daemon release $aside")" "1|none|true")"

echo "Case: a release version whose tag is not in the candidate's history"
run 1.2.4 "$candidate"
check "the script refuses it, names the remedy, and runs no checker" "$(is "$rc|$recorded|$(contains "$out" "does not contain the published daemon release legion-v1.2.4")|$(contains "$out" "Merge main into its branch")" "1|none|true|true")"

echo "Case: a short commit"
run "${previous:0:12}" "$candidate"
check "the script refuses it by name and runs no checker" "$(is "$rc|$recorded|$(contains "$out" "${previous:0:12}")" "1|none|true")"

echo "Case: forty characters that are not hexadecimal"
run "$(printf 'g%.0s' {1..40})" "$candidate"
check "the script refuses them and runs no checker" "$(is "$rc|$recorded|$(contains "$out" "40-character commit")" "1|none|true")"

echo "Case: forty hexadecimal digits that name no commit of the checkout"
run "$(printf '%040d' 7)" "$candidate"
check "the script refuses them and runs no checker" "$(is "$rc|$recorded|$(contains "$out" "is not a commit of this checkout")" "1|none|true")"

echo "Case: a previous commit with no migration between it and the candidate"
run "$candidate" "$later"
check "the script exits 0 and runs no checker" "$(is "$rc|$recorded|$(contains "$out" "No new daemon migrations")" "0|none|true")"

echo "Case: no previous release"
run 0.0.0 "$candidate"
check "the script exits 0 and runs no checker" "$(is "$rc|$recorded" "0|none")"

summary "the daemon rollback check names its previous release by a version or a commit"
