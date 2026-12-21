import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import {
  type KeptSettleDeps,
  keptSettleBoundSeconds,
  keptSettleScript,
  settleCorpusStacks,
  waitForSettledKeptCount,
} from "../kept-settle";

const unsettled =
  "kept=present asks=3 rows=1 missing=2 marks=0 pending=1 definitions=1 storages=1 epoch=0 newest_count_age_s=0 settled=f";
const settled =
  "kept=present asks=3 rows=3 missing=0 marks=0 pending=0 definitions=1 storages=1 epoch=0 newest_count_age_s=0 settled=t";

/** Deps whose clock moves only when the wait sleeps; each read takes the next reading, and the
 *  last one again once the list is spent. */
function fakeDeps(readings: (string | Error)[]) {
  let now = 0;
  const logs: string[] = [];
  const reads: string[] = [];
  const deps: KeptSettleDeps = {
    read: async (url) => {
      reads.push(url);
      const next = readings.length > 1 ? readings.shift() : readings[0];
      if (next instanceof Error) throw next;
      return next ?? "";
    },
    now: () => now,
    sleep: async (ms) => {
      now += ms;
    },
    log: (line) => logs.push(line),
  };
  return { deps, logs, reads };
}

describe("waitForSettledKeptCount", () => {
  test("returns at the first settled reading and logs it with the seconds waited", async () => {
    const { deps, logs, reads } = fakeDeps([unsettled, unsettled, settled]);
    expect(await waitForSettledKeptCount("postgres://db", "stack-0", 1800, deps)).toBe(settled);
    expect(reads).toEqual(["postgres://db", "postgres://db", "postgres://db"]);
    expect(logs).toEqual([
      `e2e/kept-settle.ts: KEPT-SETTLED server=stack-0 waited_s=4 bound_s=1800 ${settled}`,
    ]);
  });

  test("a database without the kept count's tables reads settled at once", async () => {
    const { deps, logs } = fakeDeps(["kept=absent settled=t"]);
    await waitForSettledKeptCount("postgres://db", "stack-0", 1800, deps);
    expect(logs).toEqual([
      "e2e/kept-settle.ts: KEPT-SETTLED server=stack-0 waited_s=0 bound_s=1800 kept=absent settled=t",
    ]);
  });

  test("past the bound it fails with its last reading and logs progress each 60 s", async () => {
    const { deps, logs } = fakeDeps([unsettled]);
    await expect(waitForSettledKeptCount("postgres://db", "stack-1", 130, deps)).rejects.toThrow(
      `e2e/kept-settle.ts: KEPT-SETTLE-TIMEOUT server=stack-1 waited_s=130 bound_s=130 ${unsettled}`
    );
    expect(logs).toEqual([
      `e2e/kept-settle.ts: KEPT-SETTLE server=stack-1 waited_s=60 bound_s=130 ${unsettled}`,
      `e2e/kept-settle.ts: KEPT-SETTLE server=stack-1 waited_s=120 bound_s=130 ${unsettled}`,
    ]);
  });

  test("a reading psql cannot make fails the wait", async () => {
    const { deps } = fakeDeps([new Error("psql exited 2: connection refused")]);
    await expect(waitForSettledKeptCount("postgres://db", "stack-0", 1800, deps)).rejects.toThrow(
      "e2e/kept-settle.ts: KEPT-SETTLE-FAILED server=stack-0 the reading failed: Error: psql exited 2: connection refused"
    );
  });
});

describe("settleCorpusStacks", () => {
  const stacks = [
    { index: 0, env: { DATABASE_URL: "postgres://a" } },
    { index: 1, env: { DATABASE_URL: "postgres://b" } },
  ];

  function recorder() {
    const calls: [string, string, number][] = [];
    const wait = async (url: string, server: string, bound: number) => {
      calls.push([url, server, bound]);
      return "kept=absent settled=t";
    };
    return { calls, wait };
  }

  test("a corpus run waits on every stack's database before it goes on", async () => {
    const { calls, wait } = recorder();
    await settleCorpusStacks(stacks, { DISPATCH_E2E_CORPUS: "1" }, wait);
    expect(calls).toEqual([
      ["postgres://a", "stack-0", 1800],
      ["postgres://b", "stack-1", 1800],
    ]);
  });

  test("a corpus run's bound is DISPATCH_E2E_KEPT_SETTLE_SECONDS where it names one", async () => {
    const { calls, wait } = recorder();
    await settleCorpusStacks(
      stacks.slice(0, 1),
      { DISPATCH_E2E_CORPUS: "1", DISPATCH_E2E_KEPT_SETTLE_SECONDS: "600" },
      wait
    );
    expect(calls).toEqual([["postgres://a", "stack-0", 600]]);
  });

  test("a run that is not a corpus run waits on nothing", async () => {
    const { calls, wait } = recorder();
    await settleCorpusStacks(stacks, {}, wait);
    await settleCorpusStacks(stacks, { DISPATCH_E2E_CORPUS: "0" }, wait);
    expect(calls).toEqual([]);
  });

  test("a corpus run's stack with no database is refused", async () => {
    const { wait } = recorder();
    await expect(
      settleCorpusStacks([{ index: 2, env: {} }], { DISPATCH_E2E_CORPUS: "1" }, wait)
    ).rejects.toThrow("stack 2 of a corpus run names no DATABASE_URL to wait on");
  });
});

test("the bound refuses anything but a positive whole number of seconds", () => {
  expect(keptSettleBoundSeconds({})).toBe(1800);
  expect(keptSettleBoundSeconds({ DISPATCH_E2E_KEPT_SETTLE_SECONDS: "" })).toBe(1800);
  expect(keptSettleBoundSeconds({ DISPATCH_E2E_KEPT_SETTLE_SECONDS: "45" })).toBe(45);
  for (const given of ["0", "1.5", "-3", "ten"]) {
    expect(() => keptSettleBoundSeconds({ DISPATCH_E2E_KEPT_SETTLE_SECONDS: given })).toThrow(
      "DISPATCH_E2E_KEPT_SETTLE_SECONDS must be a positive whole number of seconds"
    );
  }
});

test("the reading keys an ask's row as the worker does and settles with nothing owed", () => {
  expect(keptSettleScript).toContain("c.target_kind = 'ask' and c.target_id = a.id::text");
  expect(keptSettleScript).toContain(
    "case when s.missing = 0 and s.marks = 0 and s.pending = 0 then 't' else 'f' end"
  );
  expect(keptSettleScript).toContain("\\if :kept_present");
  expect(keptSettleScript).toContain("select 'kept=absent settled=t';");
});

test("global setup waits for the corpus stacks after the preflight and before it returns", () => {
  const source = readFileSync(
    fileURLToPath(new URL("../global-setup.ts", import.meta.url)),
    "utf8"
  );
  const preflight = source.indexOf("for (const stack of stacks) await checkStack(stack, count);");
  const settle = source.indexOf("await settleCorpusStacks(stacks, process.env);");
  const done = source.indexOf("return openCliTranspilerCache();\n}");
  expect(preflight).toBeGreaterThan(-1);
  expect(settle).toBeGreaterThan(preflight);
  expect(done).toBeGreaterThan(settle);
});
