import { beforeAll, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// `e2e/run-server.sh` passes the server the period its creation hold judges a Legion daemon's
// declaration by from `DISPATCH_TEST_DECLARATION_PERIOD`, read before the script removes every
// inherited `DISPATCH_*` variable, as it reads `DISPATCH_TEST_CREATE_STAGED`. A stand-in server
// binary prints what it got.
const runServer = fileURLToPath(new URL("../run-server.sh", import.meta.url));
const directory = temporaryDirectory("run-server-declaration-period");
const binary = join(directory, "envoy-dispatch");
beforeAll(() => {
  writeFileSync(
    binary,
    '#!/usr/bin/env bash\necho "DISPATCH_TEST_DECLARATION_PERIOD=$(printenv DISPATCH_TEST_DECLARATION_PERIOD || echo unset)"\n',
    { mode: 0o755 }
  );
});

async function declarationPeriodGiven(env: Record<string, string>): Promise<string> {
  const child = Bun.spawn(["bash", runServer], {
    env: {
      PATH: process.env.PATH ?? "",
      HOME: directory,
      TMPDIR: tmpdir(),
      DATABASE_URL: "postgres://postgres@127.0.0.1:1/never-opened",
      DISPATCH_E2E_PORT: "8777",
      DISPATCH_E2E_SERVER_BIN: binary,
      FAKE_BROKER_PORT: "9024",
      FAKE_ENVOY_PORT: "9021",
      FAKE_GITHUB_PORT: "9022",
      ...env,
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(code, stderr).toBe(0);
  return stdout;
}

test("run-server.sh passes the server the declaration period its caller set, and none where it set none", async () => {
  expect(await declarationPeriodGiven({})).toBe("DISPATCH_TEST_DECLARATION_PERIOD=unset\n");
  expect(await declarationPeriodGiven({ DISPATCH_TEST_DECLARATION_PERIOD: "60s" })).toBe(
    "DISPATCH_TEST_DECLARATION_PERIOD=60s\n"
  );
  expect(await declarationPeriodGiven({ DISPATCH_TEST_DECLARATION_PERIOD: "" })).toBe(
    "DISPATCH_TEST_DECLARATION_PERIOD=unset\n"
  );
});
