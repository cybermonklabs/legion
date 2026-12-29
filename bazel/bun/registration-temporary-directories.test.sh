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
import { test } from "bun:test";
import { fileLimit } from "./fixtures/row-clock";
import { temporaryDirectory } from "./fixtures/temporary-directories";
fileLimit(9_000);
temporaryDirectory("shared");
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
assert.deepEqual(deadlines("default"), [
  ["beforeAll", 4000], ["afterAll", 4000], ["afterEach", 4000], ["afterAll", 4000],
]);
assert.deepEqual(deadlines("declared"), [["beforeAll", 9000], ["afterAll", 9000]]);
'
