import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("multiprocess-run-");

test.each([
  { web: "/runfiles/dispatch web/dist", expected: "/runfiles/dispatch web/dist" },
  { web: "", expected: "web/dist" },
])("retention compares the dashboard being served: $expected", ({ web, expected }) => {
  const root = makeDirectory();
  const dispatch = join(root, "packages/dispatch");
  const e2e = join(dispatch, "e2e");
  const previous = join(root, "previous release");
  const bin = join(root, "bin");
  const temp = join(root, "temp");
  for (const dir of [e2e, join(previous, "web"), bin, temp]) mkdirSync(dir, { recursive: true });
  copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
  writeFileSync(join(previous, "COMMIT"), `${"a".repeat(40)}\n`);
  writeFileSync(
    join(bin, "bun"),
    '#!/bin/bash\nif [ "$1" = e2e/tools/retention-pair.ts ]; then printf "%s\\n" "$3" > "$RECORD"; printf "\\n"; fi\n',
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "bunx"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  // The runs go through e2e/own-network.sh, which needs a user namespace; this test reads only the
  // retention pair, so a stand-in runs each command as it is.
  writeFileSync(join(e2e, "own-network.sh"), '#!/bin/sh\nexec "$@"\n', { mode: 0o755 });
  const record = join(root, "record");
  const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh", previous], {
    cwd: dispatch,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      TEST_TMPDIR: temp,
      PGBIN: join(root, "pgbin"),
      DISPATCH_E2E_WEB_DIST: web,
      RECORD: record,
    },
  });
  expect(result.exitCode).toBe(0);
  expect(readFileSync(record, "utf8")).toBe(`${expected}\n`);
});
