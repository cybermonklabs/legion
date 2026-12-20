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
  const builder = join(root, "packages/envoy/scripts");
  const bin = join(root, "bin");
  const temp = join(root, "temp");
  for (const dir of [e2e, builder, bin, temp]) mkdirSync(dir, { recursive: true });
  copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
  writeFileSync(join(builder, "dispatch-build-prepare.sh"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "bun"),
    '#!/bin/bash\nif [ "$1" = e2e/tools/retention-pair.ts ]; then printf "%s\\n" "$3" > "$RECORD"; printf "\\n"; fi\n',
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "bunx"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  const record = join(root, "record");
  const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh"], {
    cwd: dispatch,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      TEST_TMPDIR: temp,
      DISPATCH_E2E_WEB_DIST: web,
      RECORD: record,
    },
  });
  expect(result.exitCode).toBe(0);
  expect(readFileSync(record, "utf8")).toBe(`${expected}\n`);
});
