#!/usr/bin/env bash
# Tests for `squawk-migrations.sh`: which migrations the CI lint hands Squawk, in which mode, which
# names it refuses, and how its log lines name them.
#
# Each case builds a fixture repository with a base commit and a head commit and runs the script
# there with SQUAWK set to a stub, which records each call's arguments and fails for an unreadable
# file or one whose text holds the word FINDING, as Squawk fails for a finding. The stub stands in
# for Squawk, since what is under test is the file selection, the transaction mode and the
# script's own log lines, not Squawk's rules.
#
# Run from anywhere: .github/scripts/squawk-migrations.test.sh
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/squawk-migrations.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

# The stub: one line per call in $work/calls, the mode then the files; exit 2 when it cannot read
# the configuration or a file it is given, and exit 1 when such a file holds FINDING.
stub="$work/squawk"
cat >"$stub" <<'STUB'
#!/usr/bin/env bash
mode=none
files=()
while (($#)); do
  case $1 in
    --config)
      shift
      [[ -r $1 ]] || { echo "cannot read config: $1" >&2; exit 2; }
      ;;
    --assume-in-transaction) mode=transaction ;;
    --no-assume-in-transaction) mode=none ;;
    *) files+=("$1") ;;
  esac
  shift
done
echo "$mode ${files[*]}" >>"$CALLS"
status=0
for file in "${files[@]}"; do
  [[ -r $file ]] || { echo "cannot read migration: $file" >&2; exit 2; }
  if grep -q FINDING "$file"; then
    echo "warning[stub-finding]: $file"
    status=1
  fi
done
exit "$status"
STUB
chmod +x "$stub"

store=packages/envoy/internal/dispatch/store/migrations
cipher=packages/envoy/internal/cipher/store/migrations

# repo <name>: a fixture repository whose base commit holds one migration with a finding, which the
# script must never lint; prints its directory. The caller adds the head's files and commits them.
repo() {
  local dir="$work/$1"
  mkdir -p "$dir/$store" "$dir/$cipher"
  git_fixture init -q "$dir"
  printf 'FINDING held by the base\n' >"$dir/$store/0001_held.up.sql"
  printf 'excluded_rules = []\n' >"$dir/.squawk.toml"
  git_fixture -C "$dir" add -A
  git_fixture -C "$dir" commit -q -m base
  echo "$dir"
}

# run <dir>: runs the script from dir at the head against the base, capturing its output and exit
# code.
run() {
  local dir=$1
  : >"$work/calls"
  set +e
  out=$(cd "$dir" && CALLS="$work/calls" SQUAWK="$stub" BASE=$(git_fixture -C "$dir" rev-parse HEAD~1) \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 "$script" 2>&1)
  status=$?
  set -e
  calls=$(cat "$work/calls")
}

echo "case: a change that adds no migration passes and runs Squawk on nothing"
dir=$(repo none)
printf 'no migration\n' >"$dir/README.md"
printf 'FINDING in an edit of the held migration\n' >>"$dir/$store/0001_held.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it says the change adds no migration" "$(contains "$out" 'adds no migration')"
check "it calls Squawk no time" "$(is "$calls" '')"

echo "case: an empty change passes and runs Squawk on nothing"
dir=$(repo empty)
git_fixture -C "$dir" commit -q --allow-empty -m head
run "$dir"
check "it exits 0 for an empty change" "$(is "$status" 0)"
check "it calls Squawk no time for an empty change" "$(is "$calls" '')"

echo "case: an added transactional migration with a finding fails, linted inside a transaction"
dir=$(repo finding)
printf 'create index i on t (c); -- FINDING\n' >"$dir/$store/20261231000001_plain_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1" "$(is "$status" 1)"
check "it prints Squawk's report" "$(contains "$out" 'stub-finding')"
check "it lints the added file alone, assuming a transaction" \
  "$(is "$calls" "transaction $store/20261231000001_plain_index.up.sql")"

echo "case: an added migration with a non-ASCII filename is linted"
dir=$(repo non-ascii)
printf 'create index i on t (c); -- FINDING\n' >"$dir/$store/20261209120000_café.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1 for a finding in a non-ASCII filename" "$(is "$status" 1)"
check "it prints the non-ASCII file's finding" "$(contains "$out" 'stub-finding')"
check "it hands Squawk the unquoted non-ASCII filename" \
  "$(is "$calls" "transaction $store/20261209120000_café.up.sql")"

# The line that refuses an added migration's name, before the name shell-quoted.
refusal="squawk-migrations: refusing an added migration whose name holds a control character, which no migration name needs and which Squawk's report would print raw:"

echo "case: an added migration whose filename holds a newline is refused and starts no line of the log"
dir=$(repo newline)
newline_file=$store/$'20261231000006_x\n::warning::x.up.sql'
printf 'select 1;\n' >"$dir/$newline_file"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1 for a filename that holds a newline" "$(is "$status" 1)"
check "it calls Squawk no time for a filename that holds a newline" "$(is "$calls" '')"
check "it refuses the filename, printed shell-quoted" \
  "$(is "$out" "$refusal \$'$store/20261231000006_x\\n::warning::x.up.sql'")"
check "no line of its output starts with ::" "$(is "$(contains "$out" '^::')" false)"

echo "case: an added migration whose filename holds a newline and whose text has a finding is refused and starts no line of the log"
dir=$(repo newline-finding)
newline_finding_file=$store/$'20261231000007_x\n::error file=a::injected.up.sql'
printf 'create index i on t (c); -- FINDING\n' >"$dir/$newline_finding_file"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1 for a finding in a filename that holds a newline" "$(is "$status" 1)"
check "it calls Squawk no time for a finding in a filename that holds a newline" "$(is "$calls" '')"
check "it refuses the filename with the finding, printed shell-quoted" \
  "$(is "$out" "$refusal \$'$store/20261231000007_x\\n::error file=a::injected.up.sql'")"
check "no line of its output starts with :: for a finding in such a filename" \
  "$(is "$(contains "$out" '^::')" false)"

echo "case: an added migration whose filename holds a tab is refused, and no migration of the change is linted"
dir=$(repo tab)
printf 'select 1;\n' >"$dir/$store/"$'20261231000008_x\ty.up.sql'
printf 'select 1;\n' >"$dir/$store/20261231000009_ordinary.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1 for a filename that holds a tab" "$(is "$status" 1)"
check "it calls Squawk no time, for the ordinary file either" "$(is "$calls" '')"
check "it refuses the tab's filename alone, printed shell-quoted" \
  "$(is "$out" "$refusal \$'$store/20261231000008_x\\ty.up.sql'")"

echo "case: invocation from a subdirectory still lints an added migration"
dir=$(repo subdirectory)
printf 'create index i on t (c); -- FINDING\n' >"$dir/$store/20261231000001_plain_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir/packages/envoy"
check "it exits 1 for a finding when invoked from a subdirectory" "$(is "$status" 1)"
check "it prints the finding from the repository root" "$(contains "$out" 'stub-finding')"
check "it hands Squawk the path from the repository root" \
  "$(is "$calls" "transaction $store/20261231000001_plain_index.up.sql")"

echo "case: an added non-transactional migration is linted as it runs, outside a transaction"
dir=$(repo concurrent)
printf -- '-- pgmigrate:non-transactional\ncreate index concurrently if not exists i on t (c);\n' \
  >"$dir/$store/20261231000002_concurrent_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it lints the file without a transaction" \
  "$(is "$calls" "none $store/20261231000002_concurrent_index.up.sql")"

echo "case: a CRLF non-transactional marker selects the runner's transaction mode"
dir=$(repo crlf)
printf -- '-- pgmigrate:non-transactional\r\ncreate index concurrently if not exists i on t (c);\r\n' \
  >"$dir/$store/20261231000002_concurrent_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0 for a CRLF migration" "$(is "$status" 0)"
check "it lints the CRLF file without a transaction" \
  "$(is "$calls" "none $store/20261231000002_concurrent_index.up.sql")"

echo "case: the held migration, a rollback script and a testdata fixture are not linted"
dir=$(repo skipped)
printf 'FINDING in a rollback script\n' >"$dir/$store/20261231000003_x.down.sql"
mkdir -p "$dir/packages/envoy/internal/dispatch/tables/testdata/lint/$store"
printf 'FINDING in a fixture\n' >"$dir/packages/envoy/internal/dispatch/tables/testdata/lint/$store/001.up.sql"
mkdir -p "$dir/packages/daemon/internal/store/migrations"
printf 'FINDING outside packages/envoy\n' \
  >"$dir/packages/daemon/internal/store/migrations/0002_elsewhere.up.sql"
printf 'select 1;\n' >"$dir/$cipher/0058_added.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it lints the cipher store's added migration alone" "$(is "$calls" "transaction $cipher/0058_added.up.sql")"

echo "case: a transactional and a non-transactional migration added together are linted in two calls"
dir=$(repo both)
printf 'select 1;\n' >"$dir/$store/20261231000004_a.up.sql"
printf -- '-- pgmigrate:non-transactional\ndrop index concurrently if exists i; -- FINDING\n' \
  >"$dir/$store/20261231000005_b.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1, for the non-transactional file's finding" "$(is "$status" 1)"
check "it makes one call for each mode" \
  "$(is "$calls" "transaction $store/20261231000004_a.up.sql
none $store/20261231000005_b.up.sql")"

echo "case: an added baseline is not linted, and one line names each baseline it skips"
dir=$(repo baseline)
printf -- '-- pgmigrate:baseline\ncreate table t (c int); -- FINDING\n' >"$dir/$store/20261231000010_baseline.up.sql"
printf -- '-- pgmigrate:baseline\r\ncreate index i on t (c); -- FINDING\r\n' >"$dir/$store/20261231000011_baseline.up.sql"
printf 'select 1;\n' >"$dir/$store/20261231000012_after.up.sql"
printf 'select 1;\n-- pgmigrate:baseline\n' >"$dir/$store/20261231000013_marker_later.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0, for the baselines' findings are not read" "$(is "$status" 0)"
check "it lints the migrations beside them, the one whose marker is not its first line among them" \
  "$(is "$calls" "transaction $store/20261231000012_after.up.sql $store/20261231000013_marker_later.up.sql")"
check "one line names both baselines, the CRLF one too" \
  "$(contains "$out" "^squawk-migrations: skipping 2 baseline(s), .*: $store/20261231000010_baseline.up.sql $store/20261231000011_baseline.up.sql\$")"

echo "case: a change that adds a baseline alone runs Squawk on nothing"
dir=$(repo baseline-alone)
printf -- '-- pgmigrate:baseline\ncreate table t (c int); -- FINDING\n' >"$dir/$store/20261231000010_baseline.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0 for a baseline alone" "$(is "$status" 0)"
check "it calls Squawk no time for a baseline alone" "$(is "$calls" '')"
check "it names the baseline it skips" "$(contains "$out" "^squawk-migrations: skipping 1 baseline(s), .*: $store/20261231000010_baseline.up.sql\$")"
check "it says no migration is left to lint" "$(contains "$out" 'adds no migration to lint')"

echo "control: with no base it refuses to run"
set +e
out=$(cd "$dir" && BASE='' SQUAWK="$stub" "$script" 2>&1)
status=$?
set -e
check "it exits 2" "$(is "$status" 2)"
check "it says BASE names no commit" "$(contains "$out" 'BASE names no commit')"

summary "the migrations the CI lint hands Squawk"
