/** @stack real */
import { expect, test } from "@playwright/test";
import { execFile } from "node:child_process";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { baseUrl, createProject, e2eAgentToken } from "./api";
import { resetDatabase } from "./reset";

test("requirement and check CLI commands write and read the same native nodes", async ({}, testInfo) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const run = promisify(execFile);
  const { stdout } = await run(
    "bash",
    [fileURLToPath(new URL("./acceptance/conversation-nodes.sh", import.meta.url))],
    {
      env: {
        ...process.env,
        DEV_SIGNIN_LOGIN: "alice",
        DISPATCH_TOKEN: e2eAgentToken,
        DISPATCH_URL: baseUrl,
        PROJECT: "CORE",
      },
    }
  );
  await testInfo.attach("CLI authoring round trip", { body: stdout, contentType: "text/plain" });
  expect(stdout).toContain("PASS: readback CLI session reads the state the person settled");
});
