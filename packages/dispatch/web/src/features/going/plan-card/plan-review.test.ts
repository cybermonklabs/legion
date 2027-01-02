import { expect, test } from "bun:test";

import {
  changePlan,
  commentCall,
  fieldRow,
  issueCall,
  newIssueCall,
  planRow,
} from "./plan-fixture";
import {
  approveHeld,
  approveWords,
  changedRows,
  isTicked,
  placeChoices,
  reviewOf,
  setTick,
  tickedCount,
} from "./plan-review";

const filed = newIssueCall(0, { title: "Parse footnotes" });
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
  expect(reviewOf(plan, ticks, { 0: { title: "  Parse the footnotes " } }, {})).toEqual({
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
  expect(
    reviewOf(plan, {}, { 0: { title: "Parse footnotes" }, 1: { title: "ignored" } }, {})
  ).toEqual({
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
  expect(approveHeld(rows, {}, {}, {})).toBeUndefined();
  const none = rows.reduce((ticks, row) => setTick(rows, ticks, row.row, false), {});
  expect(approveHeld(rows, none, {}, {})).toBe("No change is ticked.");
  expect(approveHeld(rows, {}, { 0: { title: "  " } }, {})).toBe("A new issue needs a title.");
  expect(approveHeld(rows, setTick(rows, {}, 0, false), { 0: { title: "" } }, {})).toBeUndefined();
});

const raise = planRow(6, {
  arguments: {
    body: { priority: 1, status: "todo" },
    method: "PATCH",
    path: "/api/v2/issues/DEMO-15",
  },
  editable: ["priority", "status"],
  fields: ["priority", "status"],
  tool: "dispatch",
});

test("an approval sends each value the person edited as the argument it replaces", () => {
  const plan = changePlan([raise]);
  expect(reviewOf(plan, {}, { 6: { priority: "0", status: "in_progress" } }, {})).toEqual({
    decision: "approve",
    plan: 1,
    rows: [{ row: 6, tick: true, values: { priority: 0, status: "in_progress" } }],
    version: "v1",
  });
  expect(reviewOf(plan, { 6: false }, { 6: { priority: "0" } }, {}).rows).toEqual([
    { row: 6, tick: false },
  ]);
});

test("Approve is held while a ticked row holds a value the server would refuse", () => {
  const due = fieldRow(7, { due_date: "2027-01-09" });
  expect(approveHeld([raise, due], {}, { 7: { due_date: "Friday" } }, {})).toBe(
    "Write the due date as YYYY-MM-DD."
  );
  expect(
    approveHeld([raise, due], { 7: false }, { 7: { due_date: "Friday" } }, {})
  ).toBeUndefined();
});

test("an approval sends each edited call value by its type, a query value too, and no value left as it was or not editable", () => {
  const plan = changePlan([issueCall]);
  expect(
    reviewOf(
      plan,
      {},
      {},
      {
        0: {
          labels: "docs",
          notify: true,
          priority: " 1 ",
          status: "done",
          title: "  Export the board as CSV ",
        },
      }
    )
  ).toEqual({
    decision: "approve",
    plan: 1,
    rows: [
      {
        row: 0,
        tick: true,
        values: { notify: true, priority: 1, status: "done", title: "Export the board as CSV" },
      },
    ],
    version: "v1",
  });
  expect(
    reviewOf(plan, {}, {}, { 0: { notify: false, priority: "2", title: "Export the board " } }).rows
  ).toEqual([{ row: 0, tick: true }]);
  expect(reviewOf(plan, { 0: false }, {}, { 0: { priority: "1" } }).rows).toEqual([
    { row: 0, tick: false },
  ]);
});

test("an edited comment call goes with the approval as its body", () => {
  expect(
    reviewOf(changePlan([commentCall]), {}, {}, { 0: { body: " The ferry is an hour late. " } })
      .rows
  ).toEqual([{ row: 0, tick: true, values: { body: "The ferry is an hour late." } }]);
});

test("Approve is held while a ticked call value does not fit its type", () => {
  expect(approveHeld([issueCall], {}, {}, { 0: { priority: "1.5" } })).toBe(
    "Priority needs a whole number."
  );
  expect(approveHeld([issueCall], {}, {}, { 0: { priority: "" } })).toBe(
    "Priority needs a whole number."
  );
  expect(approveHeld([commentCall], {}, {}, { 0: { body: "  " } })).toBe("Comment needs words.");
  expect(approveHeld([issueCall], { 0: false }, {}, { 0: { priority: "x" } })).toBe(
    "No change is ticked."
  );
  expect(approveHeld([issueCall], {}, {}, { 0: { priority: "3" } })).toBeUndefined();
});

test("a revised plan finds a row by its words where a text shaped like $5 names no change the row needs", () => {
  const was = planRow(0, { after: { title: "$5" }, fields: ["title"], needs: [] });
  const now = planRow(0, { after: { title: "$6" }, fields: ["title"], needs: [] });
  expect(placeChoices([was], { 0: false }, {}, [now]).missed).toEqual([was]);
  expect(
    placeChoices([was], { 0: false }, {}, [{ ...now, after: { title: "$5" } }]).missed
  ).toEqual([]);
});
