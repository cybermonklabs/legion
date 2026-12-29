cp -RL "$TEST_SRCDIR/_main/packages/test-fixtures/src" "$pkg/fixtures"
cat > "$pkg/directory-default.test.ts" <<'EOF'
import { setDefaultTimeout, test } from "bun:test";
import { temporaryDirectories, temporaryDirectory } from "./fixtures/temporary-directories";
setDefaultTimeout(4_000);
temporaryDirectory("shared");
temporaryDirectories("per-row");
test("fixture body", () => { throw new Error("fixture body ran"); });
EOF
cat > "$pkg/directory-declared.test.ts" <<'EOF'
import { setDefaultTimeout, test } from "bun:test";
import { fileLimit } from "./fixtures/row-clock";
import { temporaryDirectories, temporaryDirectory } from "./fixtures/temporary-directories";
setDefaultTimeout(12_000);
fileLimit(9_000);
temporaryDirectory("shared");
temporaryDirectories("per-row");
test("fixture body", () => { throw new Error("fixture body ran"); });
EOF
run directory-deadlines ./directory-default.test.ts ./directory-declared.test.ts
REGISTRATION_DEADLINES="$scratch/directory-deadlines/outputs/registrations.json" \
  "$runfiles/bun" --no-env-file -e '
import assert from "node:assert/strict";
const receipt = await Bun.file(process.env.REGISTRATION_DEADLINES).json();
const hooks = receipt.rows.filter((row) => row.kind === "hook" &&
  row.site?.[0] === "pkg/fixtures/temporary-directories.ts");
const deadlines = (entry) => hooks.filter((row) => row.entry === `pkg/directory-${entry}.test.ts`)
  .map((row) => [row.name, row.timeout]);
const expected = [
  ["beforeAll", 5000], ["afterAll", 5000], ["afterEach", 5000], ["afterAll", 5000],
];
assert.deepEqual(deadlines("default"), expected);
assert.deepEqual(deadlines("declared"), expected);
'

ordinary=$scratch/ordinary-cleanup
mkdir -p "$ordinary"
cat > "$ordinary/removal.test.ts" <<'EOF'
import { test } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import { temporaryDirectories } from "../runfiles/_main/pkg/fixtures/temporary-directories";

const trace = process.env.CLEANUP_TRACE;
if (trace === undefined) throw new Error("cleanup trace path missing");
const spawn = Bun.spawn;
Bun.spawn = ((argv: string[], options: object) => {
  if (argv[0] !== "/bin/rm") {
    writeFileSync(`${trace}.fallback`, "started");
    return spawn(argv, options);
  }
  writeFileSync(`${trace}.start`, "started");
  const program = process.env.CLEANUP_ARM === "error"
    ? "process.exit(7)"
    : `import { rmSync } from "node:fs"; await Bun.sleep(7000);
       rmSync(${JSON.stringify(argv.at(-1))}, { recursive: true, force: true });
       await Bun.write(${JSON.stringify(`${trace}.late`)}, "finished");`;
  return spawn([process.execPath, "--no-env-file", "-e", program], options);
}) as typeof Bun.spawn;

const make = temporaryDirectories("real-removal");
test("create a temporary directory", () => {
  const directory = make();
  if (!existsSync(directory)) throw new Error("fixture did not create a directory");
  writeFileSync(`${trace}.directory`, directory);
});
EOF
for arm in error stalled; do
  trace=$ordinary/$arm
  mkdir "$trace.tmp"
  status=0
  (cd "$ordinary" && TMPDIR="$trace.tmp" CLEANUP_TRACE="$trace" CLEANUP_ARM="$arm" \
    "$runfiles/bun" test --no-env-file --timeout=25000 ./removal.test.ts) > "$trace.log" 2>&1 || status=$?
  test -f "$trace.start"
  test ! -e "$trace.late"
  if [ "$arm" = error ]; then
    test "$status" -eq 0
    test -f "$trace.fallback"
    test ! -e "$(<"$trace.directory")"
  else
    test "$status" -eq 1
    grep -F 'hook timed out' "$trace.log"
    grep -F 'killed 1 dangling process' "$trace.log"
    test ! -e "$trace.fallback"
  fi
done
