import { randomUUID } from "node:crypto";
import { lstat, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { test } from "@playwright/test";

import { runSafeDeleteScenario, ScenarioSetupError } from "../scenarios/safe-delete-scenario";
import { prepareSafeDeleteRun } from "./production-delete-preflight";
import { readScenario, UnknownEvidence } from "./production-read-evidence";

test("records the page and CLI delete scenarios for the storage read", async ({ browser }) => {
  const runId = randomUUID();
  const startedAt = new Date().toISOString();
  const directory = process.env.DISPATCH_CHECK_DIR ?? "";
  if (!isAbsolute(directory)) throw new Error("DISPATCH_CHECK_DIR must be absolute");
  const dir = await lstat(directory).catch(() => undefined);
  if (!dir?.isDirectory() || (dir.mode & 0o077) !== 0 || dir.uid !== process.getuid?.()) {
    throw new Error("DISPATCH_CHECK_DIR must be a private directory owned by this user");
  }
  const record = join(directory, "scenario.json");
  if (
    await lstat(record).then(
      () => true,
      () => false
    )
  ) {
    throw new Error("DISPATCH_CHECK_DIR already contains scenario.json; use a new directory");
  }
  try {
    const { context, mode, control, deployment, revoke } = await prepareSafeDeleteRun(
      process.env,
      runId,
      directory
    );
    let revoked: number | undefined;
    const documents = await runSafeDeleteScenario(browser, context).finally(async () => {
      revoked = await revoke?.();
    });
    if (revoked !== undefined) {
      for (const document of documents) {
        document.checks.push({
          name: "harness personal bearer revoked",
          passed: revoked === 204,
          observed: revoked === 0 ? "no response" : `HTTP ${revoked}`,
        });
      }
    }
    const scenario = {
      runId,
      startedAt,
      endedAt: new Date().toISOString(),
      origin: context.origin,
      project: context.project,
      mode,
      control,
      deployment,
      documents,
    };
    readScenario(scenario);
    await writeFile(record, `${JSON.stringify(scenario, null, 2)}\n`, { flag: "wx", mode: 0o600 });
  } catch (error) {
    const message =
      error instanceof ScenarioSetupError || error instanceof UnknownEvidence
        ? error.message
        : "Scenario could not finish";
    await writeFile(join(directory, "scenario-error.txt"), `${message}\n`, {
      flag: "wx",
      mode: 0o600,
    });
    throw new Error(message);
  }
});
