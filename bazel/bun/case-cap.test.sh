#!/usr/bin/env bash
# A few seconds of deliberate wall-clock work. Fake clocks cannot exercise Bun's real timeout.
set -euo pipefail
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
runfiles=$scratch/runfiles
mkdir -p "$runfiles/_main/bazel/bun" "$runfiles/_main/pkg" "$runfiles/_main/held" "$runfiles/_main/packages/test-fixtures"
ln -s "$TEST_SRCDIR/_main/packages/test-fixtures/src" "$runfiles/_main/packages/test-fixtures/src"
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

# A call that names no --timeout takes the 60 s cap held to what is left of the target's budget.
# A fake date makes each reading exact, as bazel/go/wrapper.test.sh's does for Go.
mkdir "$scratch/clock"
cat > "$scratch/clock/date" <<'EOF'
#!/usr/bin/env bash
[ "$#" = 1 ] && [ "$1" = +%s ] || exit 2
printf '%s\n' 1003
EOF
chmod +x "$scratch/clock/date"
assert_case_timeout() {
  local want=$1 got
  shift
  got=$(env PATH="$scratch/clock:$PATH" "$@" | tr '\0' ' ')
  if [ "$got" != "$want" ]; then
    printf 'case-timeout.sh emitted %s, want %s\n' "$got" "$want" >&2
    exit 1
  fi
}
timeout_script=$TEST_SRCDIR/_main/bazel/bun/case-timeout.sh
assert_case_timeout 'a.test.ts --timeout=22000 ' LEGION_DEADLINE_END=1025 bash "$timeout_script" a.test.ts
assert_case_timeout 'a.test.ts --timeout=1 ' LEGION_DEADLINE_END=995 bash "$timeout_script" a.test.ts
assert_case_timeout 'a.test.ts --timeout=60000 ' LEGION_DEADLINE_END=1200 bash "$timeout_script" a.test.ts
assert_case_timeout 'a.test.ts --timeout=60000 ' LEGION_DEADLINE_END= bash "$timeout_script" a.test.ts
assert_case_timeout 'a.test.ts --timeout=5000 ' LEGION_DEADLINE_END=1025 bash "$timeout_script" --timeout 5000 a.test.ts

# Where nothing has named the end, the runner names it first: Bazel's TEST_TIMEOUT from now, less
# deadline.sh's 5 s lead with its floor of 1 s. budget takes a run's name, then the variables it
# sets (no inherited end or TEST_TIMEOUT), then the runner's own arguments.
budget() (
  export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/$1 XML_OUTPUT_FILE=$scratch/$1.xml
  export LEGION_CASE_CAPS=default LEGION_CASE_CAP_TARGET=//held:budget
  mkdir "$TEST_TMPDIR"
  shift
  unset LEGION_DEADLINE_END LEGION_DEADLINE_BUDGET TEST_TIMEOUT
  while [[ "${1:-}" == [A-Z]*=* ]]; do export "${1?}"; shift; done
  bash "$runner" bun - held "$@"
)
clock=PATH=$scratch/clock:$PATH
assert_end() {
  local want=$1 name=$2 got
  shift 2
  got=$(budget "$name" "$clock" "$@" -- bun -e 'const { LEGION_DEADLINE_END: end, LEGION_DEADLINE_BUDGET: budget } = process.env; console.log(`${end ?? "unset"} ${budget ?? "unset"}`)')
  if [ "$got" != "$want" ]; then
    printf 'runner.sh exported LEGION_DEADLINE_END and LEGION_DEADLINE_BUDGET %s, want %s\n' "$got" "$want" >&2
    exit 1
  fi
}
assert_end '1028 30' end-30 TEST_TIMEOUT=30
assert_end '1004 4' end-floor TEST_TIMEOUT=4
assert_end '1500 unset' end-given TEST_TIMEOUT=30 LEGION_DEADLINE_END=1500
assert_end 'unset unset' end-none
if budget malformed "$clock" TEST_TIMEOUT=soon -- bun -e '' > "$scratch/malformed.log" 2>&1; then
  echo 'the Bazel runner accepted a TEST_TIMEOUT that is not whole seconds' >&2
  exit 1
fi
grep -F 'TEST_TIMEOUT is soon, not whole seconds above 0' "$scratch/malformed.log"
cat > "$runfiles/_main/held/budget.test.ts" <<'EOF'
import { test } from 'bun:test';
import { readFileSync } from 'node:fs';
test('budget', () => {
  const args = readFileSync('/proc/self/cmdline', 'utf8').split('\0');
  console.log(`budget: ${process.env.LEGION_DEADLINE_END} ${args.filter((arg) => arg.startsWith('--timeout')).join(' ')}`);
});
EOF
capped=(--junit --case-cap-checker check - _main/bazel/bun/case-caps.ts --)
budget budget-run "$clock" TEST_TIMEOUT=30 "${capped[@]}" bun test budget.test.ts > "$scratch/budget-run.log" 2>&1
grep -F 'budget: 1028 --timeout=25000' "$scratch/budget-run.log"

# Each wait on Bun's fake clock ends at the end of the target's budget in real time, whether the
# row has advanced the fake clock past that end or held it while real time ran: turnsUntil and
# settledInRealTime, the two callers of realTimeDeadline. Each is timed from outside Bun, by date,
# since the fake clock holds every clock inside it. The row names its own --timeout, so Bun's kill
# of it comes long after that end.
cat > "$runfiles/_main/held/held-clock.test.ts" <<'EOF'
import { jest, test } from 'bun:test';
import { settledInRealTime, turnsUntil } from '../packages/test-fixtures/src/fake-clock';
const end = Number(process.env.LEGION_DEADLINE_END) * 1_000;
function gaveUp(wait: Promise<unknown>): Promise<string> {
  return wait.then(
    () => 'never gave up',
    (error: Error) => `${Number(Bun.spawnSync(['date', '+%s%3N']).stdout.toString()) - end} ms from the end: ${error.message}`
  );
}
test('waits on the held clock', async () => {
  jest.useFakeTimers();
  if (process.env.HELD_CLOCK === 'advanced') jest.advanceTimersByTime(60_000);
  else Bun.sleepSync(2_500);
  const waits = Object.entries({
    turnsUntil: gaveUp(turnsUntil('a fact that never holds', () => false)),
    settledInRealTime: gaveUp(settledInRealTime('a fact that never holds', new Promise(() => {}))),
  });
  for (const [name, wait] of waits) console.log(`held clock ${name}: ${await wait}`);
  jest.useRealTimers();
});
EOF
for held in advanced held; do
  budget "held-$held" TEST_TIMEOUT=10 HELD_CLOCK=$held "${capped[@]}" bun test --timeout 60000 held-clock.test.ts > "$scratch/held-$held.log" 2>&1
  grep "^held clock " "$scratch/held-$held.log"
  for wait in turnsUntil settledInRealTime; do
    from=$(sed -n "s/^held clock $wait: \(-\{0,1\}[0-9]*\) ms from the end: $wait gave up waiting for a fact that never holds, at the end of the target's budget .*/\1/p" "$scratch/held-$held.log")
    if [ -z "$from" ] || ((from < -100 || from > 1000)); then
      printf '%s on the %s fake clock gave up %s ms from the end of the target, not at it\n' "$wait" "$held" "${from:-UNKNOWN}" >&2
      cat "$scratch/held-$held.log" >&2
      exit 1
    fi
  done
done
