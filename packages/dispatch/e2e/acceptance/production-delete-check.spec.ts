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
  readUpdateRange,
  record,
  stagingSmokeRecord,
  UnknownEvidence,
} from "./production-read-evidence";

async function witnessUpdates(
  origin: string,
  bearer: string,
  artifactId: string,
  compact: boolean,
  lastWriteReceipt: string | undefined
) {
  const artifact = `/api/v1/artifacts/${artifactId}`;
  const request = (path: string, method: "GET" | "POST") => {
    const url = new URL(path, origin);
    if (url.origin !== origin)
      throw new ScenarioSetupError("History witness requested another origin");
    return fetch(url, {
      method,
      headers: { Authorization: `Bearer ${bearer}` },
      redirect: "error",
      signal: AbortSignal.timeout(30_000),
    }).catch(() => undefined);
  };
  async function range() {
    const response = await request(`${artifact}/text?update_range=true`, "GET");
    if (response?.status !== 200) return null;
    const answer = (await response.json().catch(() => undefined)) as
      | { update_range?: unknown }
      | undefined;
    return readUpdateRange(answer?.update_range);
  }
  const before = await range();
  if (!compact) return { updateRange: before, compaction: undefined };
  const folded =
    before?.first === "1" && before.first !== before.last && before.last === lastWriteReceipt
      ? await request(`${artifact}/_test/compact`, "POST")
      : undefined;
  const after = folded?.status === 204 ? await range() : null;
  const passed =
    before !== null && after !== null && after.first === before.last && after.last === before.last;
  return {
    updateRange: passed ? after : null,
    foldedThrough: passed ? after?.last : undefined,
    compaction: {
      name: "compaction folded the stored update range into its final row",
      passed,
      observed: `${before ? `${before.first}..${before.last}` : "no range"}; HTTP ${folded?.status ?? "not sent"}; ${after ? `${after.first}..${after.last}` : "no range"}`,
    },
  };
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
      if (mode === "staging")
        return { ...document, updateRange: null, storage: "NOT_RUN" as const };
      const { updateRange, compaction, foldedThrough } = await witnessUpdates(
        context.origin,
        context.bearer,
        document.artifactId,
        compact,
        document.writeReceipts.at(-1)
      );
      if (compaction) document.checks.push(compaction);
      return { ...document, updateRange, ...(foldedThrough ? { foldedThrough } : {}) };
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
    let result: unknown = readScenario(scenario);
    if (mode === "staging") {
      const { health } = deployment;
      const smokeProject = await probeStagingSmokeProject(
        context,
        record(health) && health.document_delete === "on"
      );
      result = stagingSmokeRecord(scenario, smokeProject);
    }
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
