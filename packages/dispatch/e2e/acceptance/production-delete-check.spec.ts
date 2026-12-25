import { randomUUID } from "node:crypto";
import { lstat, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { test } from "@playwright/test";

import {
  probeStagingSmokeProject,
  runSafeDeleteScenario,
  ScenarioSetupError,
} from "../scenarios/safe-delete-scenario";
import { prepareSafeDeleteRun } from "./production-delete-preflight";
import {
  readScenario,
  record,
  stagingSmokeRecord,
  UnknownEvidence,
} from "./production-read-evidence";

async function compactDocument(origin: string, bearer: string, artifactId: string) {
  const response = await fetch(new URL(`/api/v1/artifacts/${artifactId}/_test/compact`, origin), {
    method: "POST",
    headers: { Authorization: `Bearer ${bearer}` },
    redirect: "error",
    signal: AbortSignal.timeout(30_000),
  });
  if (response.status !== 204) {
    throw new ScenarioSetupError(`The test compaction hook returned HTTP ${response.status}`);
  }
}

test("records the page and CLI delete scenarios for the storage read", async ({ browser }) => {
  const runId = randomUUID();
  const startedAt = new Date().toISOString();
  const directory = process.env.DISPATCH_CHECK_DIR ?? "";
  if (!isAbsolute(directory)) throw new Error("DISPATCH_CHECK_DIR must be absolute");
  const dir = await lstat(directory).catch(() => undefined);
  if (!dir?.isDirectory() || (dir.mode & 0o077) !== 0 || dir.uid !== process.getuid?.()) {
    throw new Error("DISPATCH_CHECK_DIR must be a private directory owned by this user");
  }
  const recordPath = join(
    directory,
    process.env.DISPATCH_CHECK_MODE === "staging" ? "staging-smoke.json" : "scenario.json"
  );
  if (
    await lstat(recordPath).then(
      () => true,
      () => false
    )
  ) {
    throw new Error("DISPATCH_CHECK_DIR already contains a result; use a new directory");
  }
  try {
    const compact = process.env.DISPATCH_CHECK_TEST_COMPACTION === "1";
    if (compact && process.env.DISPATCH_CHECK_MODE !== "test") {
      throw new ScenarioSetupError("Compaction is a control for the test stack only");
    }
    const { context, mode, control, deployment, revoke } = await prepareSafeDeleteRun(
      process.env,
      runId,
      directory
    );
    let revoked: number | undefined;
    const documents = await runSafeDeleteScenario(browser, context, async (document) => {
      if (compact) {
        if (document.writeReceipts.length < 2) {
          throw new ScenarioSetupError("The compaction case did not write multiple updates");
        }
        await compactDocument(context.origin, context.bearer, document.artifactId);
        document.checks.push({
          name: "compaction hook accepted",
          passed: true,
          observed: "HTTP 204",
        });
      }
      return { ...document, storage: mode === "staging" ? ("NOT_RUN" as const) : document.storage };
    }).finally(async () => {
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
    const { health } = deployment;
    const smokeProject =
      mode === "staging"
        ? await probeStagingSmokeProject(context, record(health) && health.document_delete === "on")
        : undefined;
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
    const result =
      smokeProject === undefined
        ? readScenario(scenario)
        : stagingSmokeRecord(scenario, smokeProject);
    await writeFile(recordPath, `${JSON.stringify(result, null, 2)}\n`, {
      flag: "wx",
      mode: 0o600,
    });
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
