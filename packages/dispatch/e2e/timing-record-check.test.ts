import { afterAll, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  type Placement,
  TIMING_INSTANCE_TYPE,
  TIMING_LABEL_KEY,
  TIMING_LABEL_VALUE,
} from "./acceptance/timing-record-check";

const check = join(import.meta.dir, "acceptance/timing-record-check.ts");
const scratch = mkdtempSync(join(tmpdir(), "timing-record-check-"));
afterAll(() => rmSync(scratch, { force: true, recursive: true }));

const HEAD = "a".repeat(40);

function record(runId: string, timed: boolean): { placement: Placement } {
  return {
    placement: {
      builtCommit: HEAD,
      calibration: {
        after: { check: 1, ms: 100, runs: [100] },
        before: { check: 1, ms: 100, runs: [100] },
      },
      cpuModel: "a test processor",
      cpuRequestMillis: 6000,
      endedAt: "2026-12-20T01:00:00Z",
      instanceType: TIMING_INSTANCE_TYPE,
      job: `job-${runId}`,
      label: { key: TIMING_LABEL_KEY, value: TIMING_LABEL_VALUE },
      node: `node-${runId}`,
      pressure: null,
      runId,
      side: "candidate",
      startedAt: "2026-12-20T00:00:00Z",
      timed,
    },
  };
}

async function checkRecords(...records: { placement: Placement }[]) {
  const files = records.map((each, index) => {
    const path = join(scratch, `${each.placement.runId}-${index}.json`);
    writeFileSync(path, JSON.stringify(each));
    return path;
  });
  const child = Bun.spawn([process.execPath, check, "--head", HEAD, ...files], {
    stderr: "pipe",
    stdout: "pipe",
  });
  const [code, stdout] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  return { code, stdout };
}

describe("the timing record check", () => {
  test("fails a run set none of whose records is timed, though each record is sound", async () => {
    const { code, stdout } = await checkRecords(
      record("untimed-1", false),
      record("untimed-2", false)
    );
    expect(stdout).toContain("untimed ");
    expect(stdout).toContain("fail: no record is timed");
    expect(code).toBe(1);
  });

  test("passes the same run set with one timed record", async () => {
    const { code, stdout } = await checkRecords(
      record("timed-1", true),
      record("untimed-3", false)
    );
    expect(stdout).not.toContain("fail");
    expect(code).toBe(0);
  });
});
