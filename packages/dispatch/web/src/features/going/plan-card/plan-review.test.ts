import { expect, test } from "bun:test";

import { changePlan, planRow } from "./plan-fixture";
import {
  approveHeld,
  approveWords,
  changedRows,
  isTicked,
  reviewOf,
  setTick,
  tickedCount,
} from "./plan-review";

const filed = planRow(0, {
  after: { title: "Parse footnotes" },
  before: null,
  class: "create_plain",
  item: "DEMO",
});
const moved = planRow(1, { after: { parent: "$0" }, before: { parent: "DEMO-1" }, needs: [0] });
const raised = planRow(2, { issue: undefined, item: "$0", needs: [1] });
const other = planRow(3, { issue: "DEMO-4", item: "DEMO-4" });
const rows = [filed, moved, raised, other];

test("every waiting row starts ticked", () => {
  expect(rows.map((row) => isTicked({}, row.row))).toEqual([true, true, true, true]);
  expect(tickedCount(rows, {})).toBe(4);
});

test("unticking a row unticks every row that needs it, and only those", () => {
  const ticks = setTick(rows, {}, 0, false);
  expect(rows.map((row) => isTicked(ticks, row.row))).toEqual([false, false, false, true]);
  expect(tickedCount(rows, ticks)).toBe(1);
});

test("ticking a row ticks the rows it needs", () => {
  const none = setTick(rows, {}, 0, false);
  const again = setTick(rows, none, 2, true);
  expect(rows.map((row) => isTicked(again, row.row))).toEqual([true, true, true, true]);
});

test("Approve says how many changes it makes", () => {
  expect(approveWords(rows, {})).toBe("Approve 4 changes");
  expect(approveWords(rows, setTick(rows, {}, 3, false))).toBe("Approve 3 changes");
  expect(approveWords(rows, setTick(rows, {}, 0, false))).toBe("Approve 1 change");
});

test("an approval sends every waiting row with its tick and an edited new issue's title", () => {
  const plan = changePlan(rows, { plan: 2, version: "v7" });
  const ticks = setTick(rows, {}, 3, false);
  expect(reviewOf(plan, ticks, { 0: "  Parse the footnotes " })).toEqual({
    decision: "approve",
    plan: 2,
    rows: [
      { row: 0, tick: true, values: { title: "Parse the footnotes" } },
      { row: 1, tick: true },
      { row: 2, tick: true },
      { row: 3, tick: false },
    ],
    version: "v7",
  });
});

test("an approval leaves out rows that are not waiting and sends no title left as it was", () => {
  const plan = changePlan([{ ...filed, state: "done" }, moved]);
  expect(reviewOf(plan, {}, { 0: "Parse footnotes", 1: "ignored" })).toEqual({
    decision: "approve",
    plan: 1,
    rows: [{ row: 1, tick: true }],
    version: "v1",
  });
});

test("a plan shown again marks the rows whose values changed since it was shown", () => {
  const shown = changePlan(rows);
  const next = changePlan(
    [
      filed,
      { ...moved, before: { parent: "DEMO-9" } },
      raised,
      { ...other, before: { resolved_priority: null, priority_from: null, priority: null } },
    ],
    { version: "v2" }
  );
  expect([...changedRows(shown, next)]).toEqual([1]);
});

test("Approve is held while no row is ticked or a ticked new issue has no title", () => {
  expect(approveHeld(rows, {}, {})).toBeUndefined();
  const none = rows.reduce((ticks, row) => setTick(rows, ticks, row.row, false), {});
  expect(approveHeld(rows, none, {})).toBe("No change is ticked.");
  expect(approveHeld(rows, {}, { 0: "  " })).toBe("A new issue needs a title.");
  expect(approveHeld(rows, setTick(rows, {}, 0, false), { 0: "" })).toBeUndefined();
});

const message = planRow(4, {
  after: { body: "Put the back-link first.", to: "Architect of DEMO-1" },
  before: {},
  class: "send",
});
const comment = planRow(5, { after: { body: "Done." }, before: {}, class: "text" });

test("an edited message or comment goes with the approval as its body, and an unedited one does not", () => {
  const plan = changePlan([message, comment]);
  expect(reviewOf(plan, {}, { 4: " Put it first. ", 5: "Done." })).toEqual({
    decision: "approve",
    plan: 1,
    rows: [
      { row: 4, tick: true, values: { body: "Put it first." } },
      { row: 5, tick: true },
    ],
    version: "v1",
  });
});

test("Approve is held while a ticked message or comment has no words", () => {
  expect(approveHeld([message, comment], {}, { 4: " " })).toBe("A message needs words.");
  expect(approveHeld([message, comment], {}, { 5: "" })).toBe("A post needs words.");
  expect(approveHeld([message, comment], { 4: false }, { 4: "" })).toBeUndefined();
});
