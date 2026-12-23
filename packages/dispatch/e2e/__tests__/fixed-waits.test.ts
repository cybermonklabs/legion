import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import {
  type FixedWait,
  minimumReasonWords,
  reasonWords,
  refusedWaits,
  suiteFiles,
  waitsOfFiles,
} from "../fixed-waits";
import { specFiles } from "../no-browser-rows";

const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));

const scannedFiles = suiteFiles(e2eDirectory);
const realWaits = waitsOfFiles(e2eDirectory, scannedFiles);
const realRefused = refusedWaits(realWaits);

const fixture = "__tests__/fixtures/fixed-waits.fixture.ts";
const fixtureWaits = waitsOfFiles(e2eDirectory, [fixture]);

function planted(line: number): FixedWait {
  const found = fixtureWaits.find((wait) => wait.line === line);
  if (found === undefined) throw new Error(`${fixture} holds no wait on line ${line}`);
  return found;
}

test("the scan reads files and waits of the real suite", () => {
  expect(scannedFiles.length).toBeGreaterThan(0);
  expect(realWaits.length).toBeGreaterThan(0);
});

test("the scan reads every spec of the suite, and the helpers beside them", () => {
  const scanned = new Set(scannedFiles);
  expect(specFiles(e2eDirectory).filter((file) => !scanned.has(file))).toEqual([]);
  expect(scannedFiles).toContain("touch.ts");
  expect(scannedFiles.some((file) => file.startsWith("__tests__/"))).toBe(false);
  expect(scannedFiles.filter((file) => file.startsWith("harness-"))).toEqual([]);
});

test("the SQL pg_sleep of two specs is no wait of this rule's", () => {
  const sqlFiles = ["failed-room.e2e.ts", "keyed-writes.e2e.ts"];
  for (const file of sqlFiles) {
    expect(readFileSync(join(e2eDirectory, file), "utf8")).toContain("pg_sleep");
  }
  expect(waitsOfFiles(e2eDirectory, sqlFiles)).toEqual([]);
});

test("every fixed wait of the suite says why it is one", () => {
  expect(realRefused.map((refusal) => refusal.why)).toEqual([]);
});

test("a planted wait with a reason above it is kept, and one with no comment is refused", () => {
  expect(planted(32).reason).toStartWith("The sweep runs on a clock of its own");
  expect(refusedWaits([planted(32)])).toEqual([]);

  const refused = refusedWaits([planted(32), planted(34)]);
  expect(refused.map((refusal) => refusal.wait.line)).toEqual([34]);
  expect(refused[0].why).toStartWith(`${fixture}:34 page.waitForTimeout(200) has no reason`);
  expect(refused[0].why).toContain("on the line directly above the call");
  expect(refused[0].why).toContain("`expect.poll`");
});

test("a wait on node's timers is read from the import, and a same-named local function is not", () => {
  expect(planted(62).call).toBe("waitOut(1_000)");
  expect(planted(62).reason).toStartWith("The other spelling, under a reason");
  expect(refusedWaits([planted(62)])).toEqual([]);

  const refused = refusedWaits([planted(62), planted(64)]);
  expect(refused.map((refusal) => refusal.wait.call)).toEqual(["waitOut(1_100)"]);
  expect(refused[0].why).toStartWith(`${fixture}:64 waitOut(1_100) has no reason`);

  expect(fixtureWaits.map((wait) => wait.line)).not.toContain(66);
});

test("a planted wait under a bare comment is refused for what that comment leaves out", () => {
  const refused = refusedWaits([planted(37), planted(58)]);
  expect(refused.map((refusal) => refusal.wait.line)).toEqual([37, 58]);
  expect(refused[0].why).toContain(`stands under "wait", which is 1 word`);
  expect(refused[0].why).toContain(`the rule asks for ${minimumReasonWords}`);
  expect(refused[1].why).toContain(`stands under "900", which is 0 words`);
  expect(reasonWords(planted(37).reason)).toEqual(["wait"]);
  expect(reasonWords(planted(58).reason)).toEqual([]);
});

test("a reason is read on the line above the call, in whichever way it is written", () => {
  expect(planted(42).reason).toBe("");
  expect(planted(48).reason).toBe("");
  expect(refusedWaits([planted(42), planted(48)]).map((refusal) => refusal.wait.line)).toEqual([
    42, 48,
  ]);

  expect(planted(46).reason).toBe(
    "A block comment is a comment: what matters is that a reason ends on the line above the " +
      "call, not which way it was written."
  );
  expect(refusedWaits([planted(46)])).toEqual([]);
});

test("a wait written on a later line of its statement stands under no reason", () => {
  const inExpression = planted(53);
  expect(inExpression.call).toBe("page.waitForTimeout(milliseconds)");
  expect(inExpression.reason).toBe("");
  const refused = refusedWaits([inExpression]);
  expect(refused).toHaveLength(1);
  expect(refused[0].why).toContain("giving the call a line of its own where it has none");
});

test("the suite's waits are reported for the record", () => {
  if (realRefused.length === 0) {
    console.log(
      `fixed waits: scanned ${scannedFiles.length} files and found ${realWaits.length} ` +
        "`waitForTimeout` and timers `setTimeout` calls in " +
        `${new Set(realWaits.map((wait) => wait.file)).size} of them; every one carries a ` +
        `reason of at least ${minimumReasonWords} words on the line above it.`
    );
  }
  expect(realRefused).toEqual([]);
});
