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
setDefaultTimeout(6000);
beforeAll(() => { throw new Error('configured hook ran'); }, 8000);
EOF
cat > "$pkg/cli.ts" <<'EOF'
import { afterAll, jest } from 'bun:test';
import { readFileSync } from 'node:fs';
if (!(globalThis as any).configured) throw new Error('configured preload order');
(globalThis as any).cli = true;
jest.setTimeout(readFileSync('/proc/self/cmdline', 'utf8').split('\0').includes('--test-worker') ? 17000 : 7000);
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
  bash "$runner" bun - "${BUN_REGISTRATION_TEST_DIRECTORY:-pkg}" --junit --case-cap-checker check script _main/bazel/bun/case-caps.ts \
    -- bun run test --timeout=31000 "$@"
)
reject() {
  local arm=$1 reason=$2
  shift 2
  if run "$arm" "$@" > "$scratch/$arm.log" 2>&1; then
    echo "registration capture accepted $arm" >&2
    exit 1
  fi
  grep -F 'UNKNOWN' "$scratch/$arm.log"
  grep -F "$reason" "$scratch/$arm.log"
  test ! -e "$scratch/$arm/outputs/registrations.json"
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
  run "$arm" --parallel=2 --test-name-pattern '^nothing matches$' \
    ./a.test.ts ./b.test.cjs > "$scratch/$arm.log" 2>&1 || {
      cat "$scratch/$arm.log" >&2
      exit 1
    }
done
cmp "$scratch/parallel/outputs/registrations.json" "$scratch/repeat/outputs/registrations.json"
run parallel-empty --parallel=2 ./a.test.ts ./b.test.cjs ./empty.test.ts
run serial ./a.test.ts ./b.test.cjs ./empty.test.ts
run imported ./import-a.test.ts ./import-b.test.ts
run one-parallel-entry --parallel=2 ./b.test.cjs
run one-worker --parallel=1 ./a.test.ts ./b.test.cjs
run empty ./empty.test.ts
implicit_global_capture
native_defaults

REGISTRATION_HARNESS_SCRATCH="$scratch" "$runfiles/bun" --no-env-file -e '
import assert from "node:assert/strict";
const load = async (arm) => Bun.file(`${process.env.REGISTRATION_HARNESS_SCRATCH}/${arm}/outputs/registrations.json`).json();
const a = await load("parallel");
assert.deepEqual(Object.keys(a), ["format", "target", "bun", "entries", "scopes", "rows"]);
assert.equal(a.format, 1);
assert.equal(a.target, "//pkg:recorder");
assert.equal(a.bun, Bun.version);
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
for (const arm of ["serial", "one-parallel-entry", "one-worker"]) {
  assert.equal((await load(arm)).rows.find((row) => row.name === "CJS").default, 7000);
}
const empty = await load("empty");
assert.deepEqual(empty.entries, ["pkg/empty.test.ts"]);
assert.deepEqual(empty.rows.filter(isCandidate), []);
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
