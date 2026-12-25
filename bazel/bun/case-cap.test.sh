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

memory_need_kib=1048576
mkdir "$scratch/stub-bin" "$scratch/memory" "$scratch/disk"
cat > "$scratch/stub-bin/df" <<EOF
#!/usr/bin/env bash
available=\$(<"$scratch/df-available")
printf 'Filesystem Type 1024-blocks Used Available Capacity Mounted on\n'
printf 'stub tmpfs 2097152 0 %s 0%% %s\n' "\$available" "$scratch/memory"
EOF
chmod +x "$scratch/stub-bin/df"

tmpdir_run() (
  name=$1 memory_root=$2
  printf '%s\n' "$3" > "$scratch/df-available"
  shift 3
  export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/tmpdir-$name PATH="$scratch/stub-bin:$PATH"
  export BUN_RUNNER_TEST_ONLY_MEMORY_ROOT=$memory_root BUN_RUNNER_TEST_ONLY_DISK_ROOT=$scratch/disk
  mkdir "$TEST_TMPDIR"
  bash "$runner" bun - pkg --tmpdir-left-empty -- bash -c "$@" > "$scratch/tmpdir-$name.log" 2>&1
)
record='printf %s "$TMPDIR" > "$1"'

tmpdir_under() {
  local recorded
  recorded=$(<"$scratch/tmpdir-$1.path")
  if [[ $recorded != "$2/bun-test."?????? ]]; then
    echo "$1: TMPDIR was $recorded, not a bun-test.XXXXXX directory under $2"
    return 1
  fi
  if [[ -e $recorded ]]; then
    echo "$1: the runner left its TMPDIR $recorded"
    return 1
  fi
  if [[ -n $(ls -A "$scratch/memory") ]]; then
    echo "$1: the runner left $(ls -A "$scratch/memory") in the memory root"
    return 1
  fi
}

tmpdir_memory() {
  tmpdir_run memory "$scratch/memory" "$memory_need_kib" "$record" _ "$scratch/tmpdir-memory.path" ||
    { echo "memory: the runner failed: $(<"$scratch/tmpdir-memory.log")"; return 1; }
  tmpdir_under memory "$scratch/memory"
}

tmpdir_small() {
  tmpdir_run small "$scratch/memory" "$((memory_need_kib - 1))" "$record" _ "$scratch/tmpdir-small.path" ||
    { echo "small: the runner failed: $(<"$scratch/tmpdir-small.log")"; return 1; }
  tmpdir_under small "$scratch/disk"
}

tmpdir_absent() {
  tmpdir_run absent "$scratch/no-memory-root" "$memory_need_kib" "$record" _ "$scratch/tmpdir-absent.path" ||
    { echo "absent: the runner failed: $(<"$scratch/tmpdir-absent.log")"; return 1; }
  tmpdir_under absent "$scratch/disk"
}

tmpdir_full() {
  local status=0 recorded diagnostic
  tmpdir_run roomy "$scratch/memory" "$memory_need_kib" "$record; printf 65536 > \"\$2\"; exit 3" _ \
    "$scratch/tmpdir-roomy.path" "$scratch/df-available" || status=$?
  if [[ $status != 3 ]] || grep -qF ENOSPC "$scratch/tmpdir-roomy.log"; then
    echo "full: a command that failed with room left ended $status, with: $(<"$scratch/tmpdir-roomy.log")"
    return 1
  fi
  status=0
  tmpdir_run full "$scratch/memory" "$memory_need_kib" "$record; printf 0 > \"\$2\"; exit 3" _ \
    "$scratch/tmpdir-full.path" "$scratch/df-available" || status=$?
  recorded=$(<"$scratch/tmpdir-full.path")
  diagnostic=$(grep -F ENOSPC "$scratch/tmpdir-full.log") || diagnostic=
  if [[ $status != 3 || $diagnostic != *"$recorded"* || $diagnostic != *tmpfs* ||
    $diagnostic != *"$scratch/memory"* || $diagnostic != *"0 KiB"* || $diagnostic == *$'\n'* ]]; then
    echo "full: a command that filled the memory root ended $status, with: $(<"$scratch/tmpdir-full.log")"
    return 1
  fi
  if [[ -e $recorded ]]; then
    echo "full: the runner left its TMPDIR $recorded"
    return 1
  fi
}

failed=()
for tmpdir_case in tmpdir_memory tmpdir_small tmpdir_absent tmpdir_full; do
  "$tmpdir_case" || failed+=("$tmpdir_case")
done
if [[ ${#failed[@]} != 0 ]]; then
  echo "TMPDIR cases failed: ${failed[*]}" >&2
  exit 1
fi
