#!/usr/bin/env bash
set -euo pipefail
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
runfiles=$scratch/runfiles
pkg=$runfiles/_main/pkg
mkdir -p "$runfiles/_main/bazel/bun" "$pkg"
ln -s "$TEST_SRCDIR/$BUN_REGISTRATION_TEST_BUN" "$runfiles/bun"
ln -s "$TEST_SRCDIR/$BUN_REGISTRATION_TEST_CHECKER" "$runfiles/check"
for file in case-caps.ts case-timeout.sh registrations.ts registration-mode.sh; do
  source=$TEST_SRCDIR/_main/bazel/bun/$file
  if [ -f "$source" ]; then ln -s "$source" "$runfiles/_main/bazel/bun/$file"; fi
done
runner=${BUN_REGISTRATION_TEST_RUNNER:-$TEST_SRCDIR/_main/bazel/bun/runner.sh}
printf '[test]\npreload = ["./configured.ts"]\n' > "$pkg/bunfig.toml"
printf 'test\nbun test --preload ./cli.ts\n' > "$runfiles/script"
cat > "$pkg/configured.ts" <<'EOF'
import { beforeAll, setDefaultTimeout } from 'bun:test';
(globalThis as any).configured = true;
if (process.env.BUN_REGISTRATION_TEST_PRELOAD_OVERRIDES === '1') setDefaultTimeout(6000);
beforeAll(() => { throw new Error('configured hook ran'); }, 8000);
EOF
cat > "$pkg/cli.ts" <<'EOF'
import { afterAll, jest } from 'bun:test';
import { readFileSync } from 'node:fs';
if (!(globalThis as any).configured) throw new Error('configured preload order');
(globalThis as any).cli = true;
if (process.env.BUN_REGISTRATION_TEST_PRELOAD_OVERRIDES === '1') {
  jest.setTimeout(readFileSync('/proc/self/cmdline', 'utf8').split('\0').includes('--test-worker') ? 17000 : 7000);
}
afterAll(() => { throw new Error('CLI hook ran'); });
EOF
cat > "$pkg/shared.ts" <<'EOF'
import { test } from 'bun:test';
test('from shared module', () => { throw new Error('shared test ran'); });
EOF
cat > "$pkg/a.test.ts" <<'EOF'
import { beforeEach, describe, setDefaultTimeout, test } from 'bun:test';
import './shared';
if (!(globalThis as any).cli) throw new Error('CLI preload was skipped');
describe.each([['north'], ['south']])('table %s', (region) => {
  beforeEach(() => { throw new Error('candidate hook ran'); }, 9000);
  test('body', () => { throw new Error('candidate test ran'); }, region === 'north' ? 20000 : 5000);
});
describe('duplicate', () => test('first', () => { throw new Error('first test ran'); }));
describe('duplicate', () => test('second', () => { throw new Error('second test ran'); }));
let reads = 0;
const records = [{get name() {
  if (++reads !== 1) throw new Error('getter read twice');
  return 'A & <B> "C"';
}}, {name: 'other'}];
test.each(records)('row $name', () => { throw new Error('each body ran'); }, 11000);
describe('nested rows', () => {
  test.each(['north', 'south'])('nested %s', () => { throw new Error('nested table body ran'); }, 9000);
  test.each([{get name() {
    test('from title getter', () => { throw new Error('getter test body ran'); });
    return 'getter';
  }}])('nested $name', () => { throw new Error('nested getter row ran'); }, 11500);
});
setDefaultTimeout(12000);
test.if(false)('conditional', () => { throw new Error('conditional body ran'); });
test('unbounded', () => { throw new Error('unbounded body ran'); }, 0);
test.todo('todo');
EOF
cat > "$pkg/b.test.cjs" <<'EOF'
const { test } = require('bun:test');
require('./shared');
test('CJS', {timeout: 10000}, () => { throw new Error('CJS body ran'); });
Bun.jest(__filename).it('legacy', () => { throw new Error('legacy body ran'); }, 13000);
EOF
cat > "$pkg/empty.test.ts" <<'EOF'
if (!(globalThis as any).cli) throw new Error('empty module missed preload');
console.log('empty module evaluated');
EOF
cat > "$pkg/nested-suites.test.ts" <<'EOF'
import { beforeEach, describe, test } from 'bun:test';
const north = ["north"];
Object.defineProperty(north, "0", {
  get() {
    test("from nested suite table getter", () => { throw new Error("getter test body ran"); }, 4321);
    return "north";
  },
});
describe('outer', () => {
  describe.each([north, ["south"]])("region %s", (region) => {
    if (region !== "north" && region !== "south") throw new Error("native table argument changed");
    beforeEach(() => { throw new Error("nested suite hook ran"); }, 9000);
    test.each([["first"], ["second"]])("%s", () => { throw new Error("nested suite test ran"); },
      region === "north" ? 20000 : 10000);
  });
});
EOF
cat > "$scratch/tail-frame.test.ts" <<'EOF'
import { describe, test } from 'bun:test';
const observe = new Proxy(() => {}, {
  apply() { console.log(new Error().stack); },
});
describe('concise native callback', () => observe());
test('carrier', () => {});
EOF
cat > "$pkg/exit.test.ts" <<'EOF'
import { test } from 'bun:test';
test('incomplete worker', () => { throw new Error('early-exit test ran'); });
process.exit(0);
EOF
cat > "$pkg/global.test.ts" <<'EOF'
const implicit = Reflect.get(globalThis, 'test');
if (typeof implicit !== 'function') throw new Error('implicit test global unavailable');
implicit('implicit global', () => { throw new Error('implicit body ran'); }, 14000);
EOF
cat > "$pkg/expose-test.ts" <<'EOF'
import { test } from 'bun:test';
Reflect.set(globalThis, 'test', test);
EOF
cat > "$pkg/missing.test.ts" <<'EOF'
import './missing-provider';
EOF
cat > "$pkg/import-a.test.ts" <<'EOF'
import './import-b.test.ts';
import { test } from 'bun:test';
test('importer', () => { throw new Error('importer body ran'); });
EOF
cat > "$pkg/import-b.test.ts" <<'EOF'
import { test } from 'bun:test';
test('imported entry body', () => { throw new Error('imported body ran'); });
EOF
mkdir "$pkg/dom"
ln -s ../configured.ts "$pkg/dom/configured.ts"
ln -s ../cli.ts "$pkg/dom/cli.ts"
cp "$pkg/bunfig.toml" "$pkg/dom/bunfig.toml"
cat > "$pkg/dom/dom.ts" <<'EOF'
import { afterAll } from 'bun:test';
export function registerDom() {
  if (Reflect.has(globalThis, '__registeredDOM')) throw new Error('DOM is already globally registered');
  Reflect.set(globalThis, '__registeredDOM', true);
  afterAll(() => { throw new Error('DOM cleanup body ran'); });
}
EOF
cat > "$pkg/dom/claims.test.tsx" <<'EOF'
import { describe, test } from 'bun:test';
import { registerDom } from './dom';
registerDom();
describe('same', () => test('claims', () => { throw new Error('claims test body ran'); }));
describe('same', () => {});
describe.skip('same');
describe.skip.each([['north']])('empty table %s');
EOF
cat > "$pkg/dom/since.test.tsx" <<'EOF'
import { test } from 'bun:test';
import { registerDom } from './dom';
registerDom();
test('since', () => { throw new Error('since test body ran'); });
EOF
cat > "$pkg/dom/empty.test.cjs" <<'EOF'
if (!globalThis.cli) throw new Error('empty CommonJS missed CLI preload');
console.log('evaluated empty CommonJS');
EOF
mkdir -p "$pkg/selection/__tests__" "$pkg/selection/target"
ln -s ../configured.ts "$pkg/selection/configured.ts"
ln -s ../cli.ts "$pkg/selection/cli.ts"
cp "$pkg/bunfig.toml" "$pkg/selection/bunfig.toml"
for source in dashed-case.test.ts dashed-case-test.ts explicit.test.ts bare.ts __tests__/helper.ts target/nested.spec.ts; do
  : > "$pkg/selection/$source"
done
selector_aliases='ln -s dashed-case.test.ts pkg/selection/symlink.test.ts && ln -s target pkg/selection/symlink-dir'

run() (
  export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/$1
  export LEGION_BUN_REGISTRATIONS=1 LEGION_CASE_CAPS=default LEGION_CASE_CAP_TARGET=//pkg:recorder
  export TEST_UNDECLARED_OUTPUTS_DIR=$TEST_TMPDIR/outputs XML_OUTPUT_FILE=$TEST_TMPDIR/junit.xml
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR"
  shift
  local script=script
  local -a command=(bun run test --timeout=31000 "$@")
  if [ "${BUN_REGISTRATION_TEST_DIRECT:-}" = 1 ]; then
    script=-
    command=(bun test "$@")
  fi
  bash "$runner" bun - "${BUN_REGISTRATION_TEST_DIRECTORY:-pkg}" --junit --case-cap-checker check "$script" _main/bazel/bun/case-caps.ts \
    -- "${command[@]}"
)
reject() {
  local arm=$1 reason=$2 status=0
  shift 2
  run "$arm" "$@" > "$scratch/$arm.log" 2>&1 || status=$?
  if [ "$status" -ne 2 ]; then
    cat "$scratch/$arm.log" >&2
    echo "registration capture for $arm exited $status, expected 2" >&2
    exit 1
  fi
  grep -F 'UNKNOWN' "$scratch/$arm.log"
  grep -F -- "$reason" "$scratch/$arm.log"
  test ! -e "$scratch/$arm/outputs/registrations.json"
  test ! -e "$scratch/$arm/outputs/discovery.json"
}

dom_capture() {
  BUN_REGISTRATION_TEST_DIRECTORY=pkg/dom run dom ./claims.test.tsx ./since.test.tsx "$@"
}

implicit_global_capture() {
  reject global-unavailable 'implicit test global unavailable' ./global.test.ts
  run global-exposed --preload ./expose-test.ts ./global.test.ts
  REGISTRATION_GLOBAL_RECEIPT="$scratch/global-exposed/outputs/registrations.json" \
    "$runfiles/bun" --no-env-file -e '
import assert from "node:assert/strict";
const receipt = await Bun.file(process.env.REGISTRATION_GLOBAL_RECEIPT).json();
assert.deepEqual(receipt.entries, ["pkg/global.test.ts"]);
assert.deepEqual(receipt.rows.filter((row) => !row.preload).map((row) => [row.name, row.operand]), [["implicit global", 14000]]);
console.log("wrapped implicit global registration recorded");
'
}

native_defaults() (
  export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/native-defaults
  export LEGION_BUN_REGISTRATIONS=1 LEGION_CASE_CAPS=default LEGION_CASE_CAP_TARGET=//pkg:recorder
  export TEST_UNDECLARED_OUTPUTS_DIR=$TEST_TMPDIR/outputs XML_OUTPUT_FILE=$TEST_TMPDIR/junit.xml
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR" "$pkg/defaults"
  printf '[test]\ntimeout = 20\n' > "$pkg/defaults/bunfig.toml"
  cat > "$pkg/defaults/inherited.test.ts" <<'EOF'
import { afterAll, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";
const path = mkdtempSync(join(tmpdir(), "registered-cleanup-"));
afterAll(() => rmSync(path, { recursive: true }));
test("inherited", () => { throw new Error("body ran"); });
EOF
  bash "$runner" bun - pkg/defaults --junit --tmpdir-left-empty \
    --case-cap-checker check - _main/bazel/bun/case-caps.ts \
    -- bun test ./inherited.test.ts
  RECEIPT="$TEST_UNDECLARED_OUTPUTS_DIR/registrations.json" "$runfiles/bun" --no-env-file -e '
import assert from "node:assert/strict";
const {rows} = await Bun.file(process.env.RECEIPT).json();
assert.deepEqual(rows.map((row) => [row.name, row.default, row.timeout]),
  [["afterAll", 5000, 5000], ["inherited", 5000, 5000]]);
'
)

native_timeout_arm() (
  local arm=$1 expected_status=$2 expected_rows=$3 expected_worker=$4 expected_preloads=$5 status=0
  shift 5
  cd "$pkg/timeout-matrix"
  env -u LEGION_BUN_REGISTRATIONS -u LEGION_BUN_REGISTRATION_DISCOVERY -u BUN_OPTIONS -u NODE_OPTIONS -u XML_OUTPUT_FILE \
    HOME="$scratch/native-home" NO_COLOR=1 \
    "$runfiles/bun" test --no-env-file --reporter=junit "--reporter-outfile=$scratch/$arm.xml" "$@" \
    > "$scratch/$arm.log" 2>&1 || status=$?
  if [ "$status" -ne "$expected_status" ]; then
    cat "$scratch/$arm.log" >&2
    echo "ordinary Bun for $arm exited $status, expected $expected_status" >&2
    exit 1
  fi
  NATIVE_ARM="$scratch/$arm" NATIVE_ROWS="$expected_rows" NATIVE_WORKER="$expected_worker" NATIVE_PRELOADS="$expected_preloads" \
    "$runfiles/bun" --no-env-file -e '
import assert from "node:assert/strict";
const { NATIVE_ARM, NATIVE_ROWS, NATIVE_WORKER, NATIVE_PRELOADS } = process.env;
const expected = JSON.parse(NATIVE_ROWS);
const xml = await Bun.file(`${NATIVE_ARM}.xml`).text();
const cases = [...xml.matchAll(/<testcase\b[^>]*\bname="([^"]+)"[^>]*?(?:\/>|>([\s\S]*?)<\/testcase>)/g)];
const outcomes = cases.map(([, name, children]) => {
  const result = children?.trim() ?? "";
  assert.ok(!result || /^<failure type="TimeoutError" message="test timed out"\s*\/>$/.test(result), `${name}: ${result}`);
  return [name, result ? "timeout" : "pass"];
});
assert.deepEqual(outcomes.sort(), expected, NATIVE_ARM);
const log = await Bun.file(`${NATIVE_ARM}.log`).text();
const workers = [...log.matchAll(/^NATIVE_WORKER (first|second) (\d+) (true|false)$/gm)];
assert.deepEqual(workers.map(([, name, , worker]) => [name, worker]).sort(),
  expected.map(([name]) => [name, NATIVE_WORKER]), NATIVE_ARM);
const processIds = new Set(workers.map(([, , pid]) => pid));
if (NATIVE_WORKER === "false") assert.equal(processIds.size, 1, NATIVE_ARM);
const preloads = [...log.matchAll(/^NATIVE_PRELOAD (\d+) (\d+)$/gm)];
assert.equal(preloads.length, Number(NATIVE_PRELOADS), NATIVE_ARM);
assert.ok(preloads.every(([, pid, count]) => processIds.has(pid) && count === "1"), NATIVE_ARM);
console.log(`${NATIVE_ARM.split("/").at(-1)} ${JSON.stringify(outcomes)} worker=${NATIVE_WORKER} processes=${processIds.size} preloads=${preloads.length}`);
'
)

timeout_precedence_matrix() (
  export BUN_REGISTRATION_TEST_DIRECT=1 BUN_REGISTRATION_TEST_DIRECTORY=pkg/timeout-matrix
  local width
  local -a entries=(./first.test.ts ./second.test.ts)
  mkdir -p "$pkg/timeout-matrix" "$scratch/native-home"
  cat > "$pkg/timeout-matrix/first.test.ts" <<'EOF'
import { readFileSync } from "node:fs";
import { basename } from "node:path";
import { test } from "bun:test";
const name = basename(Bun.main, ".test.ts");
const worker = readFileSync("/proc/self/cmdline", "utf8").split("\0").includes("--test-worker");
console.error(`NATIVE_WORKER ${name} ${process.pid} ${worker}`);
test(name, () => Bun.sleep(180));
EOF
  cp "$pkg/timeout-matrix/first.test.ts" "$pkg/timeout-matrix/second.test.ts"
  cat > "$pkg/timeout-matrix/preload.ts" <<'EOF'
import { setDefaultTimeout } from "bun:test";
setDefaultTimeout(60);
globalThis.nativePreloadCount = (globalThis.nativePreloadCount ?? 0) + 1;
console.error(`NATIVE_PRELOAD ${process.pid} ${globalThis.nativePreloadCount}`);
EOF
  local both_pass='[["first","pass"],["second","pass"]]'
  local both_timeout='[["first","timeout"],["second","timeout"]]'
  printf '[test]\ntimeout = 60\n' > "$pkg/timeout-matrix/bunfig.toml"
  native_timeout_arm bunfig-timeout 0 "$both_pass" false 0 "${entries[@]}"
  native_timeout_arm cli-over-config 0 "$both_pass" false 0 --timeout=450 "${entries[@]}"
  : > "$pkg/timeout-matrix/bunfig.toml"
  native_timeout_arm cli-timeout 1 "$both_timeout" false 0 --timeout=60 "${entries[@]}"
  printf '[test]\npreload = ["./preload.ts"]\n' > "$pkg/timeout-matrix/bunfig.toml"
  native_timeout_arm serial-preload 1 '[["first","timeout"],["second","pass"]]' false 1 "${entries[@]}"
  reject serial-preload 'plain serial Bun resets the preload default between files' "${entries[@]}"

  native_timeout_arm parallel-preload 1 "$both_timeout" true 2 --parallel=2 "${entries[@]}"
  native_timeout_arm bare-parallel 1 "$both_timeout" true 2 --parallel "${entries[@]}"
  native_timeout_arm width-one 1 "$both_timeout" false 2 --parallel=1 "${entries[@]}"
  native_timeout_arm single-parallel 1 '[["first","timeout"]]' false 1 --parallel=2 "${entries[0]}"
  for width in 1 2; do
    native_timeout_arm "separate-$width" 1 "$both_timeout" true 2 --parallel "$width" "${entries[@]}"
    reject "separate-$width" 'separated numeric --parallel operand' --parallel "$width" "${entries[@]}"
    LEGION_BUN_REGISTRATION_DISCOVERY=1 reject "discover-separate-$width" \
      'separated numeric --parallel operand' --parallel "$width" "${entries[@]}"
  done
  reject no-isolate 'multiple selected entries with --no-isolate' --parallel=2 --no-isolate "${entries[@]}"
  LEGION_BUN_REGISTRATION_DISCOVERY=1 reject discover-no-isolate \
    'multiple selected entries with --no-isolate' --parallel=2 --no-isolate "${entries[@]}"
  run matrix-parallel --parallel=2 "${entries[@]}"
  run matrix-bare --parallel "${entries[@]}"
  run matrix-one --parallel=1 "${entries[@]}"
  run matrix-single --parallel=2 "${entries[0]}"
)

capped_launch_default() (
  export BUN_REGISTRATION_TEST_DIRECT=1 BUN_REGISTRATION_TEST_DIRECTORY=pkg/capped-default
  local normalizer=$runfiles/_main/bazel/bun/case-timeout.sh status=0
  local -a command=(--env-file fixture.env ./explicit.test.ts --preload=./clock.ts)
  bash "$normalizer" --env-file --timeout=20000 "${command[@]:1}" > "$scratch/ambiguous-timeout.log" 2>&1 ||
    status=$?
  test "$status" -eq 2
  grep -F -- '--env-file expects its value before --timeout' "$scratch/ambiguous-timeout.log"
  bash "$normalizer" "${command[@]}" --timeout=20000 > "$scratch/normalized-timeout.args"
  local -a normalized
  mapfile -d '' -t normalized < "$scratch/normalized-timeout.args"
  test "${#normalized[@]}" -eq 5
  test "${normalized[1]}" = fixture.env
  test "${normalized[4]}" = --timeout=20000
  mkdir -p "$pkg/capped-default"
  cat > "$pkg/capped-default/explicit.test.ts" <<'EOF'
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "bun:test";
const command = readFileSync("/proc/self/cmdline", "utf8").split("\0");
assert.ok(command.includes("--timeout=60000"), `expected capped Bun launch: ${command}`);
test("explicit deadline", () => {}, 5000);
EOF
  (
    export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/capped-ordinary
    export LEGION_CASE_CAPS=default LEGION_CASE_CAP_TARGET=//pkg:recorder
    unset LEGION_BUN_REGISTRATIONS
    mkdir -p "$TEST_TMPDIR"
    export XML_OUTPUT_FILE=$TEST_TMPDIR/junit.xml
    bash "$runner" bun - "$BUN_REGISTRATION_TEST_DIRECTORY" \
      --junit --case-cap-checker check - _main/bazel/bun/case-caps.ts \
      -- bun test --timeout 70000 ./explicit.test.ts
  )
  run capped-recorder --timeout 70000 ./explicit.test.ts
  REGISTRATION_CAPPED_RECEIPT="$scratch/capped-recorder/outputs/registrations.json" \
    "$runfiles/bun" --no-env-file -e '
import assert from "node:assert/strict";
const result = await Bun.file(process.env.REGISTRATION_CAPPED_RECEIPT).json();
assert.deepEqual(result.arguments, ["--timeout", "70000", "./explicit.test.ts"]);
assert.deepEqual(result.rows.map(({ name, default: initial, timeout }) => [name, initial, timeout]),
  [["explicit deadline", 60000, 5000]]);
'
)

ordered_default_events() (
  export BUN_REGISTRATION_TEST_DIRECT=1 BUN_REGISTRATION_TEST_DIRECTORY=pkg/ordered-defaults
  mkdir -p "$pkg/ordered-defaults"
  printf '[test]\npreload = ["./preload.ts"]\n' > "$pkg/ordered-defaults/bunfig.toml"
  cat > "$pkg/ordered-defaults/preload.ts" <<'EOF'
import { beforeAll, setDefaultTimeout } from "bun:test";
beforeAll(() => { throw new Error("early hook body ran"); });
setDefaultTimeout(300_000);
EOF
  cat > "$pkg/ordered-defaults/first.test.ts" <<'EOF'
import { setDefaultTimeout, test } from "bun:test";
test.each(["one", "two"])("body %s", () => { throw new Error("table body ran"); });
setDefaultTimeout(8_000);
test("late body", () => { throw new Error("late body ran"); });
EOF
  cat > "$pkg/ordered-defaults/second.test.ts" <<'EOF'
import { test } from "bun:test";
test("another body", () => { throw new Error("other body ran"); });
EOF
  cat > "$pkg/ordered-defaults/invalid.test.ts" <<'EOF'
import { setDefaultTimeout, test } from "bun:test";
try { setDefaultTimeout(0); } catch (error) { console.error(String(error)); }
test("invalid setter was caught", () => {});
EOF
  run ordered-defaults --parallel=2 ./first.test.ts ./second.test.ts
  reject invalid-setter 'unsupported native default timeout setter value' ./invalid.test.ts
)

inert_discovery() (
  local before='printf "%s\n" "throw new Error(\"candidate ran during discovery\")" > pkg/inert/created.test.ts'
  mkdir -p "$pkg/inert"
  printf '[test]\npreload = ["./configured.ts"]\n' > "$pkg/inert/bunfig.toml"
  printf '%s\n' 'throw new Error("preload ran during discovery")' > "$pkg/inert/configured.ts"
  cp "$pkg/inert/configured.ts" "$pkg/inert/cli.ts"
  export LEGION_BUN_REGISTRATION_DISCOVERY=1 BUN_REGISTRATION_TEST_DIRECT=1 BUN_RUNNER_BEFORE="$before"
  BUN_REGISTRATION_TEST_DIRECTORY=pkg/inert run inert-discovery \
    --preload ./cli.ts --test-name-pattern $' space\tand\nnewline ' -t '' ./created.test.ts
  BUN_REGISTRATION_TEST_DIRECTORY=. run root-discovery ./pkg/inert/created.test.ts
  local guarded='[[ ! -v LEGION_BUN_REGISTRATIONS && ! -v LEGION_BUN_REGISTRATION_DISCOVERY ]] && '"$before"
  BUN_RUNNER_BEFORE="$guarded" BUN_REGISTRATION_TEST_DIRECTORY=pkg/inert \
    run ordinary-setup-discovery ./created.test.ts
  for arm in inert-discovery root-discovery ordinary-setup-discovery; do
    test ! -e "$scratch/$arm/outputs/registrations.json"
    test ! -e "$scratch/$arm/junit.xml"
    test -f "$scratch/$arm/outputs/discovery.json"
  done
)

weighted_shard() (
  mkdir -p "$pkg/weighted"
  for name in a b c d; do
    printf 'import { test } from "bun:test"; test("%s", () => {});\n' "$name" \
      > "$pkg/weighted/$name.test.ts"
  done
  printf '%s\n' '{"version":1,"files":{"a.test.ts":12000,"b.test.ts":8000,"c.test.ts":4000,"d.test.ts":1000}}' \
    > "$pkg/weighted/timings.json"
  export BUN_REGISTRATION_TEST_DIRECT=1 BUN_REGISTRATION_TEST_DIRECTORY=pkg/weighted
  local reason='--shard with --timings has unsupported weighted selection'
  reject weighted-registration "$reason" --shard=1/2 --timings=timings.json
  LEGION_BUN_REGISTRATION_DISCOVERY=1 reject weighted-discovery "$reason" --timings timings.json --shard 2/2
)

if [ "${1:-}" = --weighted-shard ]; then
  weighted_shard
  exit
fi

if [ "${1:-}" = --inert-discovery ]; then
  inert_discovery
  exit
fi

if [ "${1:-}" = --native-defaults ]; then
  native_defaults
  exit
fi

if [ "${1:-}" = --implicit-global ]; then
  implicit_global_capture
  exit
fi

if [ "${1:-}" = --dom ]; then
  shift
  dom_capture "$@"
  exit
fi

if [ "${1:-}" = --capped-launch ]; then
  capped_launch_default
  exit
fi

if [ "${1:-}" = --red ]; then
  if run uninstrumented ./a.test.ts > "$scratch/red.log" 2>&1; then
    echo 'wanted the original runner to execute the configured hook and fail' >&2
    exit 1
  fi
  grep -F 'configured hook ran' "$scratch/red.log"
  test ! -e "$scratch/uninstrumented/outputs/registrations.json"
  exit
fi

(cd "$scratch" && "$runfiles/bun" test --no-env-file ./tail-frame.test.ts) > "$scratch/tail-frame.log" 2>&1
grep -F 'at unknown' "$scratch/tail-frame.log"

dom_capture
BUN_REGISTRATION_TEST_DIRECTORY=pkg/dom run dom-discovery
BUN_REGISTRATION_TEST_DIRECTORY=pkg/dom run dom-filter since.test
BUN_REGISTRATION_TEST_DIRECTORY=pkg/dom run dom-shard --shard=2/3
BUN_REGISTRATION_TEST_DIRECTORY=pkg/dom run dom-ignore --path-ignore-patterns claims.test.tsx
BUN_REGISTRATION_TEST_DIRECTORY=pkg/selection run naming
BUN_REGISTRATION_TEST_DIRECTORY=pkg/selection run mixed-bare ./explicit.test.ts bare.ts __tests__/helper.ts
BUN_REGISTRATION_TEST_DIRECTORY=pkg/selection BUN_RUNNER_BEFORE="$selector_aliases" run symlink-file ./symlink.test.ts
BUN_REGISTRATION_TEST_DIRECTORY=pkg/selection BUN_RUNNER_BEFORE="$selector_aliases" run symlink-dir ./symlink-dir
for arm in parallel repeat; do
  BUN_REGISTRATION_TEST_PRELOAD_OVERRIDES=1 \
  run "$arm" --parallel=2 --test-name-pattern '^nothing matches$' \
    ./a.test.ts ./b.test.cjs > "$scratch/$arm.log" 2>&1 || {
      cat "$scratch/$arm.log" >&2
      exit 1
    }
done
cmp "$scratch/parallel/outputs/registrations.json" "$scratch/repeat/outputs/registrations.json"
BUN_REGISTRATION_TEST_PRELOAD_OVERRIDES=1 run parallel-empty --parallel=2 ./a.test.ts ./b.test.cjs ./empty.test.ts
run serial ./a.test.ts ./b.test.cjs ./empty.test.ts
BUN_REGISTRATION_TEST_PRELOAD_OVERRIDES=1 reject serial-overrides \
  'plain serial Bun resets the preload default between files' ./a.test.ts ./b.test.cjs ./empty.test.ts
run imported ./import-a.test.ts ./import-b.test.ts
BUN_REGISTRATION_TEST_PRELOAD_OVERRIDES=1 run one-parallel-entry --parallel=2 ./b.test.cjs
BUN_REGISTRATION_TEST_PRELOAD_OVERRIDES=1 run one-worker --parallel=1 ./a.test.ts ./b.test.cjs
run empty ./empty.test.ts
run nested-suites ./nested-suites.test.ts
implicit_global_capture
native_defaults
timeout_precedence_matrix
capped_launch_default
ordered_default_events
inert_discovery
weighted_shard

REGISTRATION_HARNESS_SCRATCH="$scratch" "$runfiles/bun" --no-env-file -e '
import assert from "node:assert/strict";
const load = async (arm) => Bun.file(`${process.env.REGISTRATION_HARNESS_SCRATCH}/${arm}/outputs/registrations.json`).json();
const a = await load("parallel");
assert.deepEqual(Object.keys(a), ["format", "target", "bun", "directory", "arguments", "entries", "scopes", "rows", "defaults"]);
assert.equal(a.format, 2);
assert.equal(a.target, "//pkg:recorder");
assert.equal(a.bun, Bun.version);
assert.equal(a.directory, "pkg");
assert.deepEqual(a.arguments, ["--preload", "./cli.ts", "--timeout=31000", "--parallel=2",
  "--test-name-pattern", "^nothing matches$", "./a.test.ts", "./b.test.cjs"]);
assert.deepEqual(a.entries, ["pkg/a.test.ts", "pkg/b.test.cjs"]);
const isCandidate = (row) => !row.preload;
const rows = a.rows.filter(isCandidate);
const find = (name) => rows.find((row) => row.name === name);
assert.deepEqual(
  rows.filter((row) => row.name === "from shared module").map((row) => row.entry),
  ["pkg/a.test.ts", "pkg/b.test.cjs"],
  JSON.stringify(a.rows.map((row) => [row.entry, row.name, row.default, row.preload])),
);
const parallelEmpty = await load("parallel-empty");
assert.deepEqual(parallelEmpty.entries, ["pkg/a.test.ts", "pkg/b.test.cjs", "pkg/empty.test.ts"]);
assert.equal(parallelEmpty.rows.filter((row) => row.entry === "pkg/empty.test.ts" && isCandidate(row)).length, 0);
assert.deepEqual(a.rows.filter((row) => row.preload && row.entry === "pkg/b.test.cjs").map((row) => [row.name, row.operand, row.default, row.timeout]), [["beforeAll", 8000, 6000, 8000], ["afterAll", null, 17000, 17000]]);
assert.deepEqual(rows.filter((row) => row.name === "body").map((row) => [row.suite[0].title, row.timeout]), [["table north", 20000], ["table south", 5000]]);
assert.deepEqual(
  [find("first"), find("second")].map((row) => [
    row.entry, row.suite.map((scope) => [scope.title, scope.occurrence]), row.name,
    row.occurrence, row.site, row.timeout,
  ]),
  [
    ["pkg/a.test.ts", [["duplicate", 1]], "first", 1, null, 12000],
    ["pkg/a.test.ts", [["duplicate", 2]], "second", 1, null, 12000],
  ],
);
assert.equal(find("CJS").operand, 10000);
assert.equal(find("legacy").timeout, 13000);
assert.equal(find("conditional").timeout, 12000);
assert.equal(find("unbounded").timeout, 0);
assert.equal(find("todo").operand, null);
assert.equal(find("row A & <B> \"C\"").timeout, 11000);
assert.equal(find("row other").timeout, 11000);
assert.deepEqual(
  ["nested north", "nested south", "nested getter", "from title getter"].map((name) => {
    const row = find(name);
    return [row.name, row.suite.map((scope) => scope.title), row.operand];
  }),
  [
    ["nested north", ["nested rows"], 9000],
    ["nested south", ["nested rows"], 9000],
    ["nested getter", ["nested rows"], 11500],
    ["from title getter", ["nested rows"], null],
  ],
);
assert.deepEqual(Object.keys(find("body")), ["entry", "kind", "name", "suite", "occurrence", "site", "caller", "operand", "default", "timeout", "preload"]);
assert.deepEqual(find("body").site.slice(0, 2), ["pkg/a.test.ts", 6]);
assert.deepEqual(find("body").suite[0].site.slice(0, 2), ["pkg/a.test.ts", 4]);
const serial = await load("serial");
assert.deepEqual(serial.rows.filter((row) => row.name === "from shared module").map((row) => row.entry), ["pkg/a.test.ts", "pkg/b.test.cjs"]);
assert.deepEqual(serial.defaults.map(({entry, worker, setters}) => [entry, worker, setters.length]), [
  ["pkg/a.test.ts", false, 1], ["pkg/b.test.cjs", false, 0], ["pkg/empty.test.ts", false, 0],
]);
assert.deepEqual(serial.rows.filter((row) => row.preload && row.entry === "pkg/b.test.cjs")
  .map((row) => [row.name, row.operand, row.default, row.timeout]),
  [["beforeAll", 8000, 31000, 8000], ["afterAll", null, 31000, 31000]]);
assert.equal(serial.rows.find((row) => row.name === "CJS").default, 31000);
for (const arm of ["one-parallel-entry", "one-worker"]) {
  assert.equal((await load(arm)).rows.find((row) => row.name === "CJS").default, 7000);
}
const empty = await load("empty");
assert.deepEqual(empty.entries, ["pkg/empty.test.ts"]);
assert.deepEqual(empty.rows.filter(isCandidate), []);
const nestedSuites = await load("nested-suites");
assert.deepEqual(nestedSuites.entries, ["pkg/nested-suites.test.ts"]);
assert.deepEqual(nestedSuites.rows.filter(isCandidate).map(({name, suite, timeout}) =>
  [suite.map(({title}) => title), name, timeout]), [
  [["outer"], "from nested suite table getter", 4321],
  [["outer", "region north"], "beforeEach", 9000],
  [["outer", "region north"], "first", 20000],
  [["outer", "region north"], "second", 20000],
  [["outer", "region south"], "beforeEach", 9000],
  [["outer", "region south"], "first", 10000],
  [["outer", "region south"], "second", 10000],
]);
const dom = await load("dom");
assert.deepEqual(dom.rows.filter(isCandidate).map(({kind, name}) => [kind, name]), [
  ["hook", "afterAll"], ["row", "claims"], ["hook", "afterAll"], ["row", "since"],
]);
assert.deepEqual(dom.scopes.map(({entry, suite}) => [entry, suite.map(({title, occurrence}) => [title, occurrence])]), [
  ["pkg/dom/claims.test.tsx", [["same", 1]]],
  ["pkg/dom/claims.test.tsx", [["same", 2]]],
  ["pkg/dom/claims.test.tsx", [["same", 3]]],
  ["pkg/dom/claims.test.tsx", [["empty table north", 1]]],
]);
const discovery = await load("dom-discovery");
assert.deepEqual(discovery.entries, ["pkg/dom/claims.test.tsx", "pkg/dom/empty.test.cjs", "pkg/dom/since.test.tsx"]);
assert.deepEqual(discovery.rows.filter((row) => row.entry === "pkg/dom/empty.test.cjs" && isCandidate(row)), []);
assert.deepEqual((await load("dom-filter")).entries, ["pkg/dom/since.test.tsx"]);
assert.deepEqual((await load("dom-shard")).entries, ["pkg/dom/empty.test.cjs"]);
assert.deepEqual((await load("dom-ignore")).entries, ["pkg/dom/empty.test.cjs", "pkg/dom/since.test.tsx"]);
assert.deepEqual((await load("naming")).entries, [
  "pkg/selection/dashed-case.test.ts", "pkg/selection/explicit.test.ts", "pkg/selection/target/nested.spec.ts",
]);
assert.deepEqual((await load("mixed-bare")).entries, [
  "pkg/selection/__tests__/helper.ts", "pkg/selection/bare.ts", "pkg/selection/explicit.test.ts",
]);
assert.deepEqual((await load("symlink-file")).entries, ["pkg/selection/dashed-case.test.ts"]);
assert.deepEqual((await load("symlink-dir")).entries, ["pkg/selection/target/nested.spec.ts"]);
const imported = await load("imported");
assert.deepEqual(imported.entries, ["pkg/import-a.test.ts", "pkg/import-b.test.ts"]);
assert.deepEqual(imported.rows.filter(isCandidate).map((row) => [row.entry, row.name]), [
  ["pkg/import-a.test.ts", "imported entry body"],
  ["pkg/import-a.test.ts", "importer"],
  ["pkg/import-b.test.ts", "imported entry body"],
]);

for (const [arm, worker, expected] of [
  ["matrix-parallel", true, ["first", "second"]], ["matrix-bare", true, ["first", "second"]],
  ["matrix-one", false, ["first", "second"]], ["matrix-single", false, ["first"]],
]) {
  const capture = await load(arm);
  assert.deepEqual(capture.entries, expected.map((name) => `pkg/timeout-matrix/${name}.test.ts`));
  assert.deepEqual(capture.defaults, capture.entries.map((entry) => ({
    entry, worker, setters: [{site: ["pkg/timeout-matrix/preload.ts", 2, 1], preload: true, timeout: 60, position: 0}],
  })), arm);
  assert.deepEqual(capture.rows.map(({ name, default: fallback, timeout, preload }) => [name, fallback, timeout, preload]),
    expected.map((name) => [name, 60, 60, false]), arm);
}

const ordered = await load("ordered-defaults");
const firstEntry = "pkg/ordered-defaults/first.test.ts";
const secondEntry = "pkg/ordered-defaults/second.test.ts";
const preloadSetter = { site: ["pkg/ordered-defaults/preload.ts", 3, 1], preload: true, timeout: 300000, position: 1 };
assert.deepEqual(ordered.defaults, [
  { entry: firstEntry, worker: true, setters: [preloadSetter, {site: [firstEntry, 3, 1], preload: false, timeout: 8000, position: 3}] },
  { entry: secondEntry, worker: true, setters: [preloadSetter] },
]);
assert.deepEqual(ordered.rows.map(({ entry, name, default: fallback, timeout, preload }) => [entry, name, fallback, timeout, preload]), [
  [firstEntry, "beforeAll", 5000, 5000, true],
  [firstEntry, "body one", 300000, 300000, false],
  [firstEntry, "body two", 300000, 300000, false],
  [firstEntry, "late body", 8000, 8000, false],
  [secondEntry, "beforeAll", 5000, 5000, true],
  [secondEntry, "another body", 300000, 300000, false],
]);

for (const [arm, directory, args] of [
  ["inert-discovery", "pkg/inert", ["--preload", "./cli.ts", "--test-name-pattern", " space\tand\nnewline ", "-t", "", "./created.test.ts"]],
  ["root-discovery", "", ["./pkg/inert/created.test.ts"]],
  ["ordinary-setup-discovery", "pkg/inert", ["./created.test.ts"]],
]) {
  const found = await Bun.file(`${process.env.REGISTRATION_HARNESS_SCRATCH}/${arm}/outputs/discovery.json`).json();
  assert.deepEqual(Object.keys(found), ["format", "target", "bun", "directory", "arguments", "entries"]);
  assert.deepEqual(found, { format: 1, target: "//pkg:recorder", bun: Bun.version, directory, arguments: args,
    entries: ["pkg/inert/created.test.ts"] });
}
'

reject early 'completion' ./exit.test.ts
reject failed-worker 'worker crashed' --parallel=2 ./a.test.ts ./exit.test.ts
reject missing-provider 'missing-provider' ./missing.test.ts
reject missing-selection 'selected' ./unmatched-file.test.ts
reject changed-selection 'native Git dependency scan' --changed ./a.test.ts
BUN_REGISTRATION_TEST_DIRECTORY=pkg/selection reject mixed-filter 'selected file or directory is missing' ./explicit.test.ts dashed-case
BUN_REGISTRATION_TEST_DIRECTORY=pkg/selection BUN_RUNNER_BEFORE="$selector_aliases" reject repeated-alias 'selected files but loaded'

source "$TEST_SRCDIR/_main/bazel/bun/registration-temporary-directories.test.sh"

mv -- "$runfiles/bun" "$runfiles/native-bun"
cat > "$runfiles/bun" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
"${0%/*}/native-bun" "$@"
if [ "$1" = test ] && [ -n "${LEGION_BUN_REGISTRATION_ENTRY:-}" ]; then
  case "$REGISTRATION_JUNIT_PLANT" in
    missing) rm -- "$XML_OUTPUT_FILE" ;;
    unexpected) sed -i '0,/name="__bun_registration_/s//name="unexpected_/' "$XML_OUTPUT_FILE" ;;
  esac
fi
EOF
chmod +x "$runfiles/bun"
REGISTRATION_JUNIT_PLANT=missing reject missing-markers 'native table markers' ./a.test.ts
REGISTRATION_JUNIT_PLANT=unexpected reject unknown-markers 'unexpected testcase' ./a.test.ts
