/** Observer-only IO failures, made real by `fixtures/module-timing/observer-fault.ts` on the
 *  observer's own files, beside the same fixture run with the observer off. The application's
 *  rows, errors, witnessed work and exit must match the unobserved run exactly, and the reader
 *  must refuse the evidence the failure left. */
import { beforeAll, describe, expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { stripVTControlCharacters } from "node:util";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { readModuleTimingRecords } from "../tools/module-timing-records";
import { rowLimit } from "./bounded-subprocess";
import { block, type FixtureRun, fixtureRuns, reportedRows } from "./module-timing-fixtures";
import { framedLines, readWire } from "./module-timing-wire";

const preload = fileURLToPath(new URL("../tools/module-timing-preload.cjs", import.meta.url));
const root = temporaryDirectory("module-timing-observer");
const runs = fixtureRuns({
  group: "observer",
  root,
  preload,
  from: import.meta.url,
  retained: process.env.MODULE_TIMING_PROOF_DIR,
});

/** What the application did: each row's status and errors, the run's own errors, every witnessed
 *  piece of work and the exit code. Nothing here depends on the observer. */
function outcome(run: FixtureRun) {
  const messages = (errors: { message?: string }[] = []) =>
    errors.map((error) => stripVTControlCharacters(error.message ?? ""));
  return {
    code: run.code,
    rows: reportedRows(run.report)
      .map((row) => ({ title: row.title, status: row.status, errors: messages(row.errors) }))
      .sort((a, b) => a.title.localeCompare(b.title)),
    errors: messages(run.report.errors),
    witnesses: run.events.map((item) => item.name).sort(),
  };
}
/** The reader's refusal of the run's whole stderr. */
function refusal(run: FixtureRun): string {
  expect(() => readModuleTimingRecords(run.stderr)).toThrow("Invalid module timing evidence: ");
  return run.refusal ?? "";
}

describe("a passing run", () => {
  let unobserved: FixtureRun;
  let observed: FixtureRun;
  let noDirectory: FixtureRun;
  let unreadableLedger: FixtureRun;
  let workerCompletion: FixtureRun;
  beforeAll(
    async () => {
      unobserved = await runs.run("pass-unobserved", { env: { DISPATCH_E2E_MODULE_TIMING: "0" } });
      observed = await runs.run("pass-observed");
      noDirectory = await runs.run("pass-directory-fault", {
        env: { MODULE_TIMING_OBSERVER_FAULT: "directory" },
      });
      unreadableLedger = await runs.run("pass-ledger-entry-fault", {
        env: { MODULE_TIMING_OBSERVER_FAULT: "ledger-entry" },
      });
      workerCompletion = await runs.run("pass-worker-completion-fault", {
        env: { MODULE_TIMING_OBSERVER_FAULT: "worker-completion" },
      });
    },
    rowLimit("short", "short", "short", "short", "short")
  );

  test(
    "an observer without faults leaves the run unchanged and its evidence complete",
    () => {
      expect(unobserved.code).toBe(0);
      expect(framedLines(unobserved.stderr)).toEqual([]);
      expect(outcome(observed)).toEqual(outcome(unobserved));
      expect(block(observed).records.length).toBeGreaterThan(0);
    },
    rowLimit()
  );

  test(
    "worker ledgers that cannot be opened leave every row, witness and the exit unchanged",
    () => {
      expect(outcome(noDirectory)).toEqual(outcome(unobserved));
      const reason = refusal(noDirectory);
      expect(reason).toContain("unobserved boundary/runtime");
      expect(reason).toContain("observer failure: worker ledgers: ENOTDIR");
      // The runner still wrote what it observed; the worker's lost evidence is no empty success.
      const wire = readWire(noDirectory.stderr);
      expect(wire.contexts.map((item) => item.role)).toEqual(["runner"]);
      expect(wire.observations.some((item) => item.event === "worker-fork")).toBe(true);
    },
    rowLimit()
  );

  test(
    "a ledger the runner cannot read at exit keeps the exit and refuses the evidence",
    () => {
      expect(outcome(unreadableLedger)).toEqual(outcome(unobserved));
      const reason = refusal(unreadableLedger);
      expect(reason).toContain("observer failure: worker ledger 1.jsonl: EISDIR");
    },
    rowLimit()
  );

  test(
    "a worker whose final ledger write fails leaves an incomplete marker the reader refuses",
    () => {
      expect(outcome(workerCompletion)).toEqual(outcome(unobserved));
      const reason = refusal(workerCompletion);
      expect(reason).toMatch(/worker \d+ ledger completion failed: .*ledger completion: EISDIR/);
    },
    rowLimit()
  );
});

describe("a run whose worker cannot import its test file", () => {
  let unobserved: FixtureRun;
  let noDirectory: FixtureRun;
  beforeAll(
    async () => {
      unobserved = await runs.run("broken-unobserved", {
        env: { DISPATCH_E2E_MODULE_TIMING: "0", MODULE_TIMING_BROKEN: "1" },
      });
      noDirectory = await runs.run("broken-directory-fault", {
        env: { MODULE_TIMING_BROKEN: "1", MODULE_TIMING_OBSERVER_FAULT: "directory" },
      });
    },
    rowLimit("short", "short")
  );

  test(
    "failing observer IO keeps the import's own rejection, its report and the exit",
    () => {
      expect(unobserved.code).toBe(1);
      expect(JSON.stringify(outcome(unobserved))).toContain("deliberate fixture import failure");
      expect(outcome(noDirectory)).toEqual(outcome(unobserved));
      expect(refusal(noDirectory)).toContain("observer failure: worker ledgers: ENOTDIR");
    },
    rowLimit()
  );
});

describe("a run whose global setup throws synchronously", () => {
  let unobserved: FixtureRun;
  let unreadableLedger: FixtureRun;
  beforeAll(
    async () => {
      unobserved = await runs.run("setup-throw-unobserved", {
        env: { DISPATCH_E2E_MODULE_TIMING: "0", MODULE_TIMING_SETUP_THROW: "1" },
      });
      unreadableLedger = await runs.run("setup-throw-ledger-entry-fault", {
        env: { MODULE_TIMING_SETUP_THROW: "1", MODULE_TIMING_OBSERVER_FAULT: "ledger-entry" },
      });
    },
    rowLimit("short", "short")
  );

  test(
    "a ledger the runner cannot read at exit keeps the setup's own throw, its report and the exit",
    () => {
      expect(unobserved.code).not.toBe(0);
      expect(outcome(unobserved).errors.join("\n")).toContain(
        "deliberate fixture global setup failure"
      );
      expect(outcome(unreadableLedger)).toEqual(outcome(unobserved));
      const reason = refusal(unreadableLedger);
      expect(reason).toContain("observer failure: worker ledger 1.jsonl: EISDIR");
      // The throw left the observer's global-setup span through its synchronous catch.
      const setup = readWire(unreadableLedger.stderr).records.filter(
        (item) => item.phase === "global-setup"
      );
      expect(setup.map((item) => item.outcome)).toEqual(["failed"]);
    },
    rowLimit()
  );
});
