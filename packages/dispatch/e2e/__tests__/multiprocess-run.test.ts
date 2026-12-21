import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("multiprocess-run-");

function fixture() {
  const root = makeDirectory();
  const e2e = join(root, "e2e");
  const bin = join(root, "bin");
  const temp = join(root, "temp");
  const reports = join(root, "reports");
  for (const dir of [e2e, bin, temp, reports]) mkdirSync(dir);
  copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
  return {
    root,
    bin,
    temp,
    reports,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      PGBIN: join(root, "pgbin"),
      TEST_TMPDIR: temp,
      TEST_UNDECLARED_OUTPUTS_DIR: reports,
      RECORD: join(root, "calls"),
    },
  };
}

test.each([
  { web: "/runfiles/dispatch web/dist", expected: "/runfiles/dispatch web/dist", status: 0 },
  { web: "", expected: "web/dist", status: 0 },
  { web: "", expected: "web/dist", status: 19 },
])("retention uses $expected and returns status $status", ({ web, expected, status }) => {
  const { root, bin, reports, env } = fixture();
  const previous = join(root, "previous release");
  const commit = "a".repeat(40);
  mkdirSync(join(previous, "web"), { recursive: true });
  writeFileSync(join(previous, "COMMIT"), `${commit}\n`);
  writeFileSync(
    join(bin, "bun"),
    `#!/bin/bash
if [[ "$1" == e2e/tools/retention-pair.ts ]]; then
  printf '%s\\n' "$3" "$5" > "$RECORD"
  printf '%s\\n' '/retained build'
  exit "$RETENTION_STATUS"
fi
printf '%s\\n' "$@" "$DISPATCH_E2E_WEB_DIST_B" "$DISPATCH_E2E_RETENTION_BUILD" "\${DISPATCH_E2E_PG_STALL_DIR:-}" >> "$RECORD"
`,
    { mode: 0o755 }
  );
  const result = Bun.spawnSync(
    ["bash", "e2e/multiprocess-run.sh", "two-builds", "--project=chromium", "previous release"],
    {
      cwd: root,
      env: {
        ...env,
        TEST_SRCDIR: root,
        DISPATCH_E2E_WEB_DIST: web,
        DISPATCH_E2E_PG_STALL_DIR: "unused-stall-dir",
        RETENTION_STATUS: String(status),
      },
    }
  );
  expect(result.exitCode).toBe(status);
  const calls = [expected, join(previous, "web")];
  if (status === 0) {
    calls.push(
      "run",
      "e2e:multiprocess:run",
      "--",
      "--output",
      join(reports, "test-results", "two-builds"),
      "--project=chromium",
      "two-builds.multiprocess",
      join(previous, "web"),
      "/retained build",
      ""
    );
  } else {
    expect(result.stderr.toString()).toContain(`retention-pair.ts exited ${status}`);
    expect(result.stderr.toString()).toContain(commit);
  }
  expect(readFileSync(env.RECORD, "utf8")).toBe([...calls, ""].join("\n"));
});

test.each([
  ["dashboard", ["--shard=1/4"], "two-processes-1", 0],
  ["dashboard", ["--shard=2/4"], "two-processes-2", 72],
  ["dashboard", ["--shard=3/4"], "two-processes-3", 0],
  ["dashboard", ["--shard=4/4"], "two-processes-4", 0],
  ["sign-in", [], "sign-in", 0],
] as const)("%s %j runs only its own browser invocation", (phase, args, output, status) => {
  const { root, bin, temp, reports, env } = fixture();
  const recorder = `#!/bin/bash
printf '%s\\n' "\${0##*/}" "$@" "\${DISPATCH_E2E_PG_STALL_DIR:-}" "$DISPATCH_E2E_PG_BIN" "\${DISPATCH_E2E_SIGNIN:-}" "\${DISPATCH_E2E_PROCESSES:-}" >> "$RECORD"
exit "$RESULT"
`;
  for (const tool of ["bun", "bunx"]) {
    writeFileSync(join(bin, tool), recorder, { mode: 0o755 });
  }
  const result = Bun.spawnSync(
    ["bash", "e2e/multiprocess-run.sh", phase, "--project=chromium", ...args],
    { cwd: root, env: { ...env, RESULT: String(status) } }
  );
  expect(result.exitCode).toBe(status);
  const outputDir = join(reports, "test-results", output);
  const expected =
    phase === "dashboard"
      ? [
          "bun",
          "run",
          "e2e:multiprocess:run",
          "--",
          "--output",
          outputDir,
          "--project=chromium",
          ...args,
          join(temp, "pg-stall"),
          env.PGBIN,
          "",
          "",
        ]
      : [
          "bunx",
          "playwright",
          "test",
          "--config",
          "e2e/playwright.config.ts",
          "--output",
          outputDir,
          "--project=chromium",
          "e2e/signin.multiprocess.e2e.ts",
          "",
          env.PGBIN,
          "oidc",
          "2",
        ];
  expect(readFileSync(env.RECORD, "utf8")).toBe([...expected, ""].join("\n"));
});
