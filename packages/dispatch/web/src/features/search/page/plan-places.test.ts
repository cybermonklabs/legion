import { expect, test } from "bun:test";

import { callRow, changePlan, commentCall, planRow } from "../plan-card/plan-fixture";
import { drawnRows, rowPlace } from "./plan-places";

test("a field change is drawn at the issue it changes", () => {
  expect(rowPlace(planRow(0, { issue: "DEMO-15", item: "DEMO-15" }))).toEqual({
    item: "DEMO-15",
    kind: "item",
  });
});

test("a claim change is drawn at the issue it claims", () => {
  const row = planRow(0, {
    after: null,
    class: "claim",
    fields: ["claim"],
    issue: "DEMO-3",
    item: "DEMO-3",
  });
  expect(rowPlace(row)).toEqual({ item: "DEMO-3", kind: "item" });
});

test("a new issue under a parent is drawn under that parent", () => {
  const row = planRow(0, {
    after: { parent: "DEMO-1", title: "Parse footnotes" },
    class: "create_plain",
    issue: undefined,
    item: "DEMO",
  });
  expect(rowPlace(row)).toEqual({ kind: "new", under: "DEMO-1" });
});

test("a new issue with no parent is drawn in its project", () => {
  const row = planRow(0, {
    after: { title: "Parse footnotes" },
    class: "create_plain",
    issue: undefined,
    item: "DEMO",
  });
  expect(rowPlace(row)).toEqual({ kind: "project", project: "DEMO" });
});

test("a change to a document's text is drawn at the document it changes", () => {
  const row = callRow(0, "POST", "/api/v2/artifacts/artifact-7/edits", [
    { editable: false, in: "path", name: "id", type: "string", value: "artifact-7" },
    { editable: false, in: "body", name: "ops", value: [{ find: "Old.", with: "New." }] },
    {
      editable: true,
      in: "body",
      name: "summary",
      type: "string",
      value: "It renames the fields.",
    },
  ]);
  expect(rowPlace(row)).toEqual({ artifact: "artifact-7", kind: "document" });
});

test("a comment on a document leaves its text alone, so it is drawn on no page", () => {
  const row = callRow(0, "POST", "/api/v2/artifacts/artifact-7/comments", [
    { editable: false, in: "path", name: "id", type: "string", value: "artifact-7" },
    { editable: true, in: "body", name: "body", type: "string", value: "Looks right." },
  ]);
  expect(rowPlace(row)).toBeUndefined();
});

test("a message to an agent is drawn on no page, so the plan card alone holds it", () => {
  const row = callRow(
    0,
    "POST",
    "/api/v2/issues/DEMO-15/messages",
    [{ editable: true, in: "body", name: "body", type: "string", value: "Look at the board." }],
    { issue: "DEMO-15", undoable: false }
  );
  expect(rowPlace(row)).toBeUndefined();
});

test("a comment is drawn on no page, so the plan card alone holds it", () => {
  expect(rowPlace(commentCall)).toBeUndefined();
});

test("every ticked row of a plan that waits is drawn", () => {
  const plan = changePlan([planRow(0), planRow(1, { item: "DEMO-1" })]);
  expect(drawnRows(plan, {}).map((row) => row.row)).toEqual([0, 1]);
});

test("a row the person unticked is drawn nowhere", () => {
  const plan = changePlan([planRow(0), planRow(1, { item: "DEMO-1" })]);
  expect(drawnRows(plan, { 1: false }).map((row) => row.row)).toEqual([0]);
});

test("a row that already landed is drawn no longer, since the page holds its new value", () => {
  const plan = changePlan(
    [planRow(0, { state: "done" }), planRow(1, { item: "DEMO-1", state: "approved" })],
    { state: "approved" }
  );
  expect(drawnRows(plan, {}).map((row) => row.row)).toEqual([1]);
});

test("a plan the person rejected draws nothing", () => {
  const plan = changePlan([planRow(0)], { state: "rejected" });
  expect(drawnRows(plan, {})).toEqual([]);
});

test("a plan whose rows all landed draws nothing", () => {
  const plan = changePlan([planRow(0, { state: "done" })], { state: "done" });
  expect(drawnRows(plan, {})).toEqual([]);
});
