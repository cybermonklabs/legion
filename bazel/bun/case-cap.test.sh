#!/usr/bin/env bash
# A few seconds of deliberate wall-clock work. Fake clocks cannot exercise Bun's real timeout.
set -euo pipefail
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
runfiles=$scratch/runfiles
mkdir -p "$runfiles/_main/bazel/bun" "$runfiles/_main/pkg"
ln -s "$TEST_SRCDIR/$BUN_CAP_TEST_BUN" "$runfiles/bun"
ln -s "$TEST_SRCDIR/$BUN_CAP_TEST_CHECKER" "$runfiles/check-real"
cat > "$runfiles/check" <<'EOF'
#!/usr/bin/env bash
for arg; do
  if [[ "$arg" = --bun-default* ]]; then
    echo 'runner passed its native timeout to the policy checker' >&2
    exit 83
  fi
done
if [ "${CASE_CAP_PROBE_SHORT:-}" = 1 ]; then
  set -- "$@" --bun-default=0.100
fi
exec "${0%/*}/check-real" "$@"
EOF
chmod +x "$runfiles/check"
printf 'test\nbun test --timeout 80000\n' > "$runfiles/script"
ln -s "$TEST_SRCDIR/_main/bazel/bun/case-caps.ts" "$runfiles/_main/bazel/bun/case-caps.ts"
ln -s "$TEST_SRCDIR/_main/bazel/bun/case-timeout.sh" "$runfiles/_main/bazel/bun/case-timeout.sh"
runner="$TEST_SRCDIR/_main/bazel/bun/runner.sh"
printf '%s\t2\n' '["pkg/mixed.test.ts","controltitle"]' \
  '["pkg/mixed.test.ts","dollar $afalse","body"]' \
  '["pkg/mixed.test.ts","getter first"]' \
  '["pkg/mixed.test.ts","native scope","inner","scope collision"]' \
  '["pkg/mixed.test.ts","nested","seeded"]' \
  '["pkg/mixed.test.ts","ordinary","inner","uses its declared cap"]' > "$runfiles/_main/fragment.tsv"
printf '%s\t1\n' '["pkg/mixed.test.ts","scope collision"]' >> "$runfiles/_main/fragment.tsv"
cat > "$runfiles/_main/pkg/mixed.test.ts" <<'EOF'
import { beforeAll, describe, test } from 'bun:test';
let ready = false;
beforeAll(async () => { await Bun.sleep(180); ready = true; }, 2000);
describe('nested', () => {
  test.each(['seeded'])('%s', async () => {
    if (!ready) throw new Error('the retained hook never completed');
    await Bun.sleep(180);
  }, 2000);
  test('new native timeout', () => Bun.sleep(180));
  test('new reported timeout', {timeout: 2000}, () => Bun.sleep(180));
  test('premature exit', () => process.exit(0));
});
describe.each([[{a: null, b: false}]])('dollar $a:$b', () => {
  test('body', () => Bun.sleep(180), 2000);
});
describe.each([['scope', 'second argument']])('native %s', function (name, second) {
  if (name !== 'scope' || second !== 'second argument') throw new Error('native table arguments changed');
  describe('inner', () => {
    test('scope collision', () => Bun.sleep(1200), 2000);
    test('new unlisted nested row', () => Bun.sleep(180), 2000);
  });
});
test('scope collision', () => Bun.sleep(1200), 2000);
describe('ordinary', () => {
  describe('inner', () => test('uses its declared cap', () => Bun.sleep(180)));
});
test.each([["control\vtitle"], ["new unlisted table row"]])('%s', () => Bun.sleep(180), 2000);
let reads = 0;
test.each([[{ get name() { return ++reads === 1 ? "first" : "second"; } }]])("getter $name", async () => {
  if (reads !== 1) throw new Error(`native registration should read the getter once, got ${reads}`);
  await Bun.sleep(180);
}, 2000);
EOF

run() (
  if [[ "$1" = reported || "$1" = new-table || "$1" = new-nested ]]; then export CASE_CAP_PROBE_SHORT=1; fi
  export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/$1 XML_OUTPUT_FILE=$scratch/$1.xml
  export LEGION_CASE_CAPS=_main/fragment.tsv LEGION_CASE_CAP_TARGET=//pkg:mixed
  mkdir "$TEST_TMPDIR"
  shift
  bash "$runner" bun - pkg --junit --case-cap-checker check script _main/bazel/bun/case-caps.ts -- bun run test --timeout=100 "$@"
)
run seeded --test-name-pattern '^nested seeded$'
run dollar --test-name-pattern '^dollar \$afalse body$'
grep -F 'name="dollar $afalse"' "$scratch/dollar.xml"
run control --test-name-pattern '^control.title$'
grep -F 'name="controltitle"' "$scratch/control.xml"
run getter --test-name-pattern '^getter '
grep -F 'name="getter first"' "$scratch/getter.xml"

(
  cd "$runfiles/_main/pkg"
  "$runfiles/bun" test mixed.test.ts --timeout=100 --test-name-pattern '^getter ' \
    --reporter=junit "--reporter-outfile=$scratch/native-getter.xml"
)
grep -F 'name="getter first"' "$scratch/native-getter.xml"

run table-scope --test-name-pattern '^native scope inner scope collision$'
grep -E 'name="scope collision"[^>]* time="1\.[0-9]+"' "$scratch/table-scope.xml"
run ordinary-scope --test-name-pattern '^ordinary inner uses its declared cap$'
if run parent-scope --test-name-pattern '^scope collision$' > "$scratch/parent-scope.log" 2>&1; then
  echo 'table collection did not restore the enclosing cap' >&2
  exit 1
fi
grep -F 'timed out after 1000ms' "$scratch/parent-scope.log"
if run new-nested --test-name-pattern '^native scope inner new unlisted nested row$' > "$scratch/new-nested.log" 2>&1; then
  echo 'an unlisted nested row escaped the report cap' >&2
  exit 1
fi
grep -F 'name="new unlisted nested row"' "$scratch/new-nested.xml"
grep -F '["pkg/mixed.test.ts","native scope","inner","new unlisted nested row"] took' "$scratch/new-nested.log"

if run new-table --test-name-pattern '^new unlisted table row$' > "$scratch/new-table.log" 2>&1; then
  echo 'a newly added table row inherited a listed case allowance' >&2
  exit 1
fi
grep -F 'new unlisted table row' "$scratch/new-table.xml"
grep -F 'Bun command default' "$scratch/new-table.log"

if run native --test-name-pattern 'new native timeout' > "$scratch/native.log" 2>&1; then
  echo 'native Bun accepted an unlisted case that crossed its default' >&2
  exit 1
fi
if run reported --test-name-pattern 'new reported timeout' > "$scratch/reported.log" 2>&1; then
  echo 'the Bazel runner suppressed a case-cap checker failure' >&2
  exit 1
fi
grep -F 'timed out after 100ms' "$scratch/native.log"
grep -F 'Bun command default' "$scratch/reported.log"
grep -F 'new reported timeout' "$scratch/reported.xml"
if run missing --test-name-pattern 'premature exit' > "$scratch/missing.log" 2>&1; then
  echo 'the Bazel runner accepted a successful command with no producer report' >&2
  exit 1
fi
grep -F 'instrumentation' "$scratch/missing.log"
if run retry --retry=1 > "$scratch/retry.log" 2>&1; then
  echo 'the Bazel runner accepted a retry declaration' >&2
  exit 1
fi
grep -F -- '--retry=1 is not allowed' "$scratch/retry.log"
printf 'test\nbun test && bun test\n' > "$runfiles/script"
if run command > "$scratch/command.log" 2>&1; then
  echo 'the Bazel runner accepted a shell command instead of one literal Bun test' >&2
  exit 1
fi
grep -F 'not one literal bun test command' "$scratch/command.log"

cat > "$runfiles/_main/pkg/tmpdir-probe.ts" <<'EOF'
import { rmSync, writeFileSync } from 'node:fs';
const [status, leave] = process.argv.slice(2);
writeFileSync(process.env.CASE_TMPDIR_SEEN, process.env.TMPDIR);
writeFileSync(`${process.env.TMPDIR}/probe-leftover`, '');
if (leave !== 'leave') rmSync(`${process.env.TMPDIR}/probe-leftover`);
process.exit(Number(status));
EOF
roots=$scratch/roots
root=$roots/client-tmp
mkdir -p "$root"
printf kept > "$root/sentinel"

tmpdir_run() (
  want=$1 name=$2 tmpdir=$3
  shift 3
  export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/$name CASE_TMPDIR_SEEN=$scratch/$name.seen
  mkdir "$TEST_TMPDIR"
  cd "$roots"
  status=0
  env "$tmpdir" bash "$runner" bun - pkg --tmpdir-left-empty -- bun tmpdir-probe.ts "$@" > "$scratch/$name.log" 2>&1 || status=$?
  if [ "$status" != "$want" ]; then
    printf '%s: the runner exited %s, not %s:\n' "$name" "$status" "$want" >&2
    cat "$scratch/$name.log" >&2
    exit 1
  fi
)
ran_in() {
  local seen
  seen=$(cat "$scratch/$1.seen")
  if [ "${seen%/*}" != "$2" ] || [ -z "${seen##*/}" ] || [ -e "$seen" ]; then
    printf '%s: the command ran with TMPDIR=%s, not in a new directory of %s that the runner then removed\n' "$1" "$seen" "$2" >&2
    exit 1
  fi
}
kept() {
  if [ "$(ls -A "$root")" != sentinel ] || [ "$(cat "$root/sentinel")" != kept ]; then
    printf '%s: %s no longer holds only its sentinel:\n' "$1" "$root" >&2
    ls -A "$root" >&2 || :
    exit 1
  fi
}
refused() {
  tmpdir_run 2 "$1" "TMPDIR=$2" 0
  if [ -e "$scratch/$1.seen" ] || ! grep -qF -- "$2" "$scratch/$1.log"; then
    printf '%s: the runner ran the command under TMPDIR=%s, or refused it without naming it:\n' "$1" "$2" >&2
    cat "$scratch/$1.log" >&2
    exit 1
  fi
}

tmpdir_run 0 supplied "TMPDIR=$root/" 0
ran_in supplied "$root"
kept supplied
tmpdir_run 7 supplied-failure "TMPDIR=$root" 7 leave
ran_in supplied-failure "$root"
kept supplied-failure
tmpdir_run 1 supplied-leftover "TMPDIR=$root" 0 leave
ran_in supplied-leftover "$root"
kept supplied-leftover
grep -F probe-leftover "$scratch/supplied-leftover.log"

tmpdir_run 0 unset --unset=TMPDIR 0
ran_in unset /tmp
tmpdir_run 0 empty TMPDIR= 0
ran_in empty /tmp

refused relative client-tmp
kept relative
refused absent "$roots/absent"
[ ! -e "$roots/absent" ] || { echo 'absent: the runner made the TMPDIR it refused' >&2; exit 1; }
printf file > "$roots/plain"
refused plain "$roots/plain"
[ "$(cat "$roots/plain")" = file ] || { echo 'plain: the runner changed the file it refused as TMPDIR' >&2; exit 1; }
if [ "$(id -u)" = 0 ]; then
  echo 'locked: root writes a directory whatever its mode, so this case needs an unprivileged user' >&2
  exit 1
fi
mkdir "$roots/locked"
chmod a-w "$roots/locked"
refused locked "$roots/locked"
if [ ! -d "$roots/locked" ] || [ -n "$(ls -A "$roots/locked")" ]; then
  echo 'locked: the runner removed or wrote the directory it refused as TMPDIR' >&2
  exit 1
fi
