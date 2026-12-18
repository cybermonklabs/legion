import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("multiprocess-run-");

/** Runs e2e/multiprocess-run.sh in a checkout of its own, as the Bazel target runs it with no
 *  RUNNER_TEMP, with stand-ins first on PATH for `bun` and `bunx` and for the build preparer;
 *  each stand-in writes to the file `RECORD` names. Answers the exit code and that file. */
function run(bun: string, bunx: string, web: string) {
  const root = makeDirectory();
  const dispatch = join(root, "packages/dispatch");
  const e2e = join(dispatch, "e2e");
  const builder = join(root, "packages/envoy/scripts");
  const bin = join(root, "bin");
  const temp = join(root, "temp");
  for (const dir of [e2e, builder, bin, temp]) mkdirSync(dir, { recursive: true });
  copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
  writeFileSync(join(builder, "dispatch-build-prepare.sh"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(join(bin, "bun"), bun, { mode: 0o755 });
  writeFileSync(join(bin, "bunx"), bunx, { mode: 0o755 });
  const record = join(root, "record");
  writeFileSync(record, "");
  const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh"], {
    cwd: dispatch,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      TEST_TMPDIR: temp,
      DISPATCH_E2E_WEB_DIST: web,
      RECORD: record,
    },
  });
  return { exitCode: result.exitCode, record: readFileSync(record, "utf8") };
}

test.each([
  { web: "/runfiles/dispatch web/dist", expected: "/runfiles/dispatch web/dist" },
  { web: "", expected: "web/dist" },
])("retention compares the dashboard being served: $expected", ({ web, expected }) => {
  const { exitCode, record } = run(
    '#!/bin/bash\nif [ "$1" = e2e/tools/retention-pair.ts ]; then printf "%s\\n" "$3" > "$RECORD"; printf "\\n"; fi\n',
    "#!/bin/sh\nexit 0\n",
    web
  );
  expect(exitCode).toBe(0);
  expect(record).toBe(`${expected}\n`);
});

test("the dashboard run alone takes two workers: the two-builds and sign-in runs take one", () => {
  const { exitCode, record } = run(
    '#!/bin/bash\nprintf "bun %s\\n" "$*" >> "$RECORD"\n',
    '#!/bin/bash\nprintf "bunx %s\\n" "$*" >> "$RECORD"\n',
    ""
  );
  expect(exitCode).toBe(0);
  const output = "e2e/test-results/e2e_multiprocess";
  expect(record.split("\n").filter((line) => !line.startsWith("bun e2e/tools/"))).toEqual([
    `bun run e2e:multiprocess:run -- --output ${output}/two-builds two-builds.multiprocess`,
    `bun run e2e:multiprocess:run -- --output ${output}/two-processes --workers=2`,
    `bunx playwright test --config e2e/playwright.config.ts --output ${output}/sign-in e2e/signin.multiprocess.e2e.ts`,
    "",
  ]);
});
