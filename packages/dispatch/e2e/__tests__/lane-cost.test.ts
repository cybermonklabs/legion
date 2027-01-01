import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { laneCost } from "../tools/lane-cost";

const temp = temporaryDirectories("lane-cost-");
const start = Date.parse("2026-01-01T00:00:00Z");
const label = "//packages/dispatch:e2e_restore";

function zipReport(text: string): Buffer {
  const name = Buffer.from("report.jsonl");
  const data = Buffer.from(text);
  const local = Buffer.alloc(30);
  local.writeUInt32LE(0x04034b50);
  local.writeUInt16LE(20, 4);
  local.writeUInt32LE(Bun.hash.crc32(data), 14);
  local.writeUInt32LE(data.length, 18);
  local.writeUInt32LE(data.length, 22);
  local.writeUInt16LE(name.length, 26);
  const central = Buffer.alloc(46);
  central.writeUInt32LE(0x02014b50);
  central.writeUInt16LE(20, 4);
  local.copy(central, 6, 4, 28);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50);
  end.writeUInt16LE(1, 8);
  end.writeUInt16LE(1, 10);
  end.writeUInt32LE(central.length + name.length, 12);
  end.writeUInt32LE(local.length + name.length + data.length, 16);
  return Buffer.concat([local, name, data, central, name, end]);
}

type Rows = "seeded" | "restored" | "unseeded";

function records(rows: Rows): string {
  const restore = rows === "restored";
  const root = temp();
  const output = join(root, "testlogs", "packages", "dispatch", "e2e_restore", "test.outputs");
  const blobs = join(output, "blob-report");
  const worker = join(output, "dispatch-e2e-record", "workers", "worker-0");
  mkdirSync(blobs, { recursive: true });
  mkdirSync(worker, { recursive: true });
  writeFileSync(
    join(root, "bep.json"),
    JSON.stringify({
      id: { testResult: { label } },
      testResult: {
        status: "PASSED",
        testAttemptDurationMillis: 6000,
        testAttemptStartMillisEpoch: start,
      },
    })
  );

  const ids = ["first", "second"];
  const events = [
    { method: "onConfigure", params: { config: { rootDir: "/checkout/packages/dispatch" } } },
    {
      method: "onProject",
      params: {
        project: {
          name: "chromium",
          suites: [
            {
              entries: ids.map((id) => ({
                location: { file: "e2e/restore.e2e.ts" },
                testId: id,
                title: id,
              })),
            },
          ],
        },
      },
    },
  ];
  const lines: string[] = [];
  const emit = (method: string, params: object) => lines.push(JSON.stringify({ method, params }));
  for (const event of events) emit(event.method, event.params);
  const requests: string[] = [];
  for (const [index, id] of ids.entries()) {
    const rowStart = start + index * 3000;
    const restoreAfterHooks = restore && index === 1;
    const restoreStart = restoreAfterHooks ? 200 : 100;
    const step = (
      stepID: string,
      title: string,
      offset: number,
      duration: number,
      parentStepId?: string
    ) => {
      emit("onStepBegin", {
        resultId: id,
        step: {
          id: stepID,
          parentStepId,
          startTime: rowStart + offset,
          title,
          subtitle: "http://dispatch/inbox",
        },
      });
      emit("onStepEnd", { resultId: id, step: { duration, id: stepID } });
    };
    emit("onTestBegin", { result: { id, parallelIndex: 0, startTime: rowStart }, testId: id });
    emit("onStepBegin", {
      resultId: id,
      step: { id: `${id}-before`, startTime: rowStart, title: "Before Hooks" },
    });
    if (restoreAfterHooks) {
      emit("onStepEnd", { resultId: id, step: { duration: 200, id: `${id}-before` } });
    }
    if (restore) {
      emit("onStepBegin", {
        resultId: id,
        step: {
          id: `${id}-restore`,
          parentStepId: restoreAfterHooks ? undefined : `${id}-before`,
          startTime: rowStart + restoreStart,
          title: "blockState restore inbox 7e4c0b03983a1adc",
        },
      });
      step(`${id}-fakes`, "fakes", restoreStart + 140, 160, `${id}-restore`);
      emit("onStepEnd", { resultId: id, step: { duration: 300, id: `${id}-restore` } });
    }
    if (!restoreAfterHooks) {
      emit("onStepEnd", { resultId: id, step: { duration: 500, id: `${id}-before` } });
    }
    step(`${id}-navigation`, "Navigate", 700, 100);
    emit("onTestEnd", { result: { duration: 2000, id, status: "passed" } });
    for (const [offset, route] of [
      "artifacts/_test/quiesce",
      "database/_test/forget",
      "agents/_test/publish",
    ].entries()) {
      // An unseeded row sends its requests after it opens its page, so none is a seed call.
      const sent =
        rowStart + (restore ? restoreStart + 150 : rows === "unseeded" ? 900 : 550) + offset * 10;
      const started = new Date(sent).toISOString();
      const when = new Date(
        restore && offset === 2 ? rowStart + restoreStart + 305 : sent + 1
      ).toISOString();
      requests.push(
        `time=${when} level=INFO msg="dispatch: request" method=POST route=/api/v1/${route} user_agent=node status=200 elapsed_ms=1 bytes=2 request_started_at=${started}`
      );
    }
  }
  writeFileSync(join(blobs, "report.zip"), zipReport(lines.join("\n")));
  writeFileSync(join(worker, "dispatch.log"), requests.join("\n"));
  return root;
}

function measure(rows: Rows) {
  const stdout: string[] = [];
  const stderr: string[] = [];
  const status = laneCost(
    [
      "--requests",
      records(rows),
      "--seed-requests",
      "2",
      "--no-duplicate-seeds",
      "--seed-share",
      "0.2",
      "--json",
    ],
    { err: (line) => stderr.push(line), out: (line) => stdout.push(line) }
  );
  expect(stdout, stderr.join("\n")).toHaveLength(1);
  return { result: JSON.parse(stdout[0]), status };
}

test("restore calls stay in server totals and seed time, outside both seed request gates", () => {
  const control = measure("seeded");
  expect(control.status).toBe(1);
  expect(
    control.result.budgets.map(({ flag, verdict }: { flag: string; verdict: string }) => [
      flag,
      verdict,
    ])
  ).toEqual([
    ["--seed-share", "met"],
    ["--seed-requests", "passed"],
    ["--no-duplicate-seeds", "passed"],
  ]);
  expect(control.result.seed.duplicateRows).toBe(2);

  const restored = measure("restored");
  expect(restored.status).toBe(1);
  expect(restored.result.budgets.map(({ verdict }: { verdict: string }) => verdict)).toEqual([
    "passed",
    "met",
    "met",
  ]);
  expect(restored.result.seed.share).toBe(0.25);
  expect(restored.result.seed.duplicateRows).toBe(0);
  for (const attempt of restored.result.seed.attempts) {
    expect(attempt.blockState).toBe(true);
    expect(attempt.seedPhaseMs).toBe(500);
    expect(attempt.seedRequests).toBe(0);
    expect(attempt.served.nodeCount).toBe(3);
  }
});

test("two ordinary rows that open the same page with no seed call are duplicates", () => {
  const { result, status } = measure("unseeded");
  for (const attempt of result.seed.attempts) {
    expect(attempt.blockState).toBe(false);
    expect(attempt.seedRequests).toBe(0);
  }
  expect(result.seed.duplicateRows).toBe(2);
  expect(
    result.budgets.map(({ flag, verdict }: { flag: string; verdict: string }) => [flag, verdict])
  ).toContainEqual(["--no-duplicate-seeds", "passed"]);
  expect(status).toBe(1);
});
