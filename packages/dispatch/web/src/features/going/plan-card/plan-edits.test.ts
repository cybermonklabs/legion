import { expect, test } from "bun:test";

import { editedArguments, editHeld, rowEditors, shownAfter } from "./plan-edits";
import { fieldRow, newIssueCall, planRow } from "./plan-fixture";

const update = fieldRow(
  0,
  {
    assignee: "ada",
    due_date: "2027-01-09",
    expected_sequence: 12,
    priority: 1,
    status: "in_progress",
  },
  {
    after: { assignee: "ada", due_date: "2027-01-09", priority: 1, status: "in_progress" },
    before: { assignee: null, due_date: null, priority: null, status: "todo" },
    editable: ["assignee", "due_date", "priority", "status"],
    fields: ["assignee", "due_date", "priority", "status"],
  }
);

const filed = newIssueCall(1, { priority: 2, repo: "acme/web", title: "Parse footnotes" });

const labelled = fieldRow(
  2,
  { labels_add: ["sextant"] },
  { after: { labels: ["rota", "sextant"] }, before: { labels: ["rota"] }, fields: ["labels"] }
);

const blocked = fieldRow(
  3,
  { blocked_by: ["DEMO-3"] },
  { after: { blocked_by: ["DEMO-3"] }, before: { blocked_by: ["DEMO-3", "DEMO-4"] } }
);

function kinds(row: Parameters<typeof rowEditors>[0], edits = {}): readonly string[] {
  return rowEditors(row, edits).map((editor) => `${editor.field}:${editor.kind}:${editor.value}`);
}

test("every argument of a row gets the editor its value asks for", () => {
  expect(kinds(update)).toEqual([
    "status:status:in_progress",
    "priority:priority:1",
    "assignee:assignee:ada",
    "due_date:date:2027-01-09",
  ]);
  expect(rowEditors(update, {}).map((editor) => editor.label)).toEqual([
    "Status",
    "Priority",
    "Assignee",
    "Due date",
  ]);
  expect(kinds(update, { priority: "3" })[1]).toBe("priority:priority:3");
});

test("the row's identity, its fences and a value bound to a create in the plan have no editor", () => {
  const bound = planRow(4, {
    arguments: {
      body: { advances_revision: 3, parent: "$0", title: "Parse footnotes" },
      method: "PATCH",
      path: "/api/v2/issues/DEMO-15",
    },
    editable: ["parent", "title"],
    needs: [0],
  });
  expect(kinds(bound)).toEqual(["title:text:Parse footnotes"]);
});

test("a value shaped like $5 on a row that needs no change 5 is its own words and has its editor", () => {
  const worded = planRow(4, {
    arguments: { body: { title: "$5" }, method: "PATCH", path: "/api/v2/issues/DEMO-15" },
    editable: ["title"],
    needs: [],
  });
  expect(kinds(worded)).toEqual(["title:text:$5"]);
});

test("a field row of the one dispatch tool edits only the body members the server lets a review change", () => {
  const patched = planRow(7, {
    arguments: {
      body: { expected_sequence: 12, priority: 1 },
      method: "PATCH",
      path: "/api/v2/issues/DEMO-15",
    },
    editable: ["priority"],
    tool: "dispatch",
  });
  expect(kinds(patched)).toEqual(["priority:priority:1"]);
  expect(editedArguments(patched, { priority: "2" })).toEqual({ priority: 2 });
  expect(kinds({ ...patched, editable: [] })).toEqual([]);
});

test("a new issue of the one dispatch tool edits its title and the body members the server lets a review change", () => {
  const made = newIssueCall(8, {
    parent: "DEMO-6",
    spec: "Read each move aloud.",
    title: "Keyboard: announce card moves",
  });
  expect(kinds(made)).toEqual([
    "title:text:Keyboard: announce card moves",
    "parent:text:DEMO-6",
    "spec:words:Read each move aloud.",
  ]);
  expect(editedArguments(made, { title: "Keyboard: read each card move aloud" })).toEqual({
    title: "Keyboard: read each card move aloud",
  });
  expect(kinds({ ...made, editable: ["project", "title"] })).toEqual([
    "title:text:Keyboard: announce card moves",
  ]);
});

test("a status row can be moved to done only when it proposes done", () => {
  expect(rowEditors(update, {})[0]?.choices).not.toContain("done");
  expect(rowEditors(update, {})[0]?.choices).toContain("needs_review");
  expect(rowEditors(fieldRow(6, { status: "done" }), {})[0]?.choices).toContain("done");
});

test("labels to add open the label picker's kind, and go back as a list", () => {
  expect(kinds(labelled)).toEqual(["labels_add:labels:sextant"]);
  expect(rowEditors(labelled, {})[0]?.label).toBe("Labels to add");
  expect(editedArguments(labelled, { labels_add: "sextant\n rota, then ship " })).toEqual({
    labels_add: ["sextant", "rota, then ship"],
  });
});

test("an edit that matches what the agent proposed sends nothing", () => {
  expect(editedArguments(update, { priority: "1", status: "in_progress" })).toBeUndefined();
  expect(editedArguments(labelled, { labels_add: " sextant \n" })).toBeUndefined();
});

test("a number goes back as a number, and an emptied value clears the field it can clear", () => {
  expect(editedArguments(update, { priority: "0" })).toEqual({ priority: 0 });
  expect(editedArguments(update, { assignee: "", due_date: "", priority: "" })).toEqual({
    assignee: null,
    due_date: null,
    priority: null,
  });
});

test("a new issue's field cannot be emptied, because the create takes no empty value", () => {
  expect(rowEditors(filed, {}).map((editor) => `${editor.field}:${editor.clearable}`)).toEqual([
    "title:false",
    "priority:false",
    "repo:false",
  ]);
  expect(editHeld(filed, { priority: "" })).toBe("Pick a priority.");
  expect(editHeld(filed, { title: "  " })).toBe("A new issue needs a title.");
  expect(editedArguments(filed, { title: " Parse the footnotes " })).toEqual({
    title: "Parse the footnotes",
  });
});

test("the row shows what the person edited, and a delta shows as the list it leaves", () => {
  expect(shownAfter(update, { status: "retro" }).status).toBe("retro");
  expect(shownAfter(update, { due_date: "soon" }).due_date).toBe("2027-01-09");
  expect(shownAfter(labelled, { labels_add: "compass" }).labels).toEqual(["rota", "compass"]);
  expect(shownAfter(blocked, { blocked_by: "DEMO-4" }).blocked_by).toEqual(["DEMO-4"]);
});

test("a value the server would refuse holds the approval and says what to write", () => {
  expect(editHeld(update, { due_date: "9 January" })).toBe("Write the due date as YYYY-MM-DD.");
  expect(editHeld(update, { due_date: "2027-02-01" })).toBeUndefined();
  expect(editedArguments(blocked, { blocked_by: " , " })).toEqual({ blocked_by: [] });
  expect(editHeld(blocked, { blocked_by: "DEMO-3, rota" })).toBe(
    "Write each issue as a key, such as DEMO-12."
  );
  const moved = fieldRow(7, { parent: "DEMO-1" });
  expect(editHeld(moved, { parent: "the footnotes issue" })).toBe(
    "Write the parent as a key, such as DEMO-12."
  );
  expect(editedArguments(moved, { parent: "" })).toEqual({ parent: null });
  const repo = fieldRow(8, { repo: "acme/web" });
  expect(editHeld(repo, { repo: "acme" })).toBe("Write the repository as owner/name.");
  expect(editedArguments(repo, { repo: "" })).toEqual({ repo: "" });
  const routed = fieldRow(9, { route: "role:architect" });
  expect(editHeld(routed, { route: "the architect" })).toBe(
    "Write the route as role:<name> or session:<id>."
  );
});

test("a label named twice is added once, as the server adds it", () => {
  expect(editedArguments(labelled, { labels_add: "compass\ncompass" })).toEqual({
    labels_add: ["compass"],
  });
  expect(shownAfter(labelled, { labels_add: "compass\ncompass" }).labels).toEqual([
    "rota",
    "compass",
  ]);
  expect(editedArguments(labelled, { labels_add: "sextant\nsextant" })).toBeUndefined();
});

test("labels to add cannot be emptied, because a row that adds nothing changes nothing", () => {
  expect(rowEditors(labelled, {})[0]?.clearable).toBe(false);
  expect(editHeld(labelled, { labels_add: "" })).toBe("Name a label to add.");
  expect(editHeld(labelled, { labels_add: " \n " })).toBe("Name a label to add.");
  expect(editedArguments(labelled, { labels_add: "" })).toBeUndefined();
});

function componentsRow(components: Record<string, unknown>) {
  return fieldRow(
    11,
    { components },
    { after: { components }, before: { components: { ids: ["web"], mode: "explicit" } } }
  );
}

test("a components row edits where its components come from, and the ids or the reason that mode needs", () => {
  const none = componentsRow({ mode: "none", reason: "Process work" });
  expect(kinds(none)).toEqual([
    "components_mode:choice:none",
    "components_reason:text:Process work",
  ]);
  expect(rowEditors(none, {})[0]?.choices).toEqual(["inherit", "explicit", "none"]);
  expect(kinds(componentsRow({ mode: "inherit" }))).toEqual(["components_mode:choice:inherit"]);
  expect(kinds(componentsRow({ ids: ["web"], mode: "explicit" }))).toEqual([
    "components_mode:choice:explicit",
    "components:list:web",
  ]);
  expect(kinds(none, { components_mode: "explicit" })).toEqual([
    "components_mode:choice:explicit",
    "components:list:",
  ]);
});

test("a components edit goes back as the object the server takes", () => {
  const none = componentsRow({ mode: "none", reason: "Process work" });
  expect(editedArguments(none, { components_reason: " Tooling only " })).toEqual({
    components: { mode: "none", reason: "Tooling only" },
  });
  expect(editedArguments(none, { components_mode: "inherit" })).toEqual({
    components: { mode: "inherit" },
  });
  expect(editedArguments(none, { components: "web, api", components_mode: "explicit" })).toEqual({
    components: { ids: ["web", "api"], mode: "explicit" },
  });
  expect(editedArguments(none, { components_reason: "Process work" })).toBeUndefined();
  expect(shownAfter(none, { components_mode: "inherit" }).components).toEqual({ mode: "inherit" });
});

test("a components edit the server would refuse holds the approval", () => {
  const none = componentsRow({ mode: "none", reason: "Process work" });
  expect(editHeld(none, { components_reason: " " })).toBe(
    "Say why the issue belongs to no component."
  );
  expect(editHeld(none, { components_mode: "explicit" })).toBe(
    "Name a component, or pick Inherited or None."
  );
  const many = Array.from({ length: 51 }, (_, at) => `c${at}`).join(", ");
  expect(editHeld(none, { components: many, components_mode: "explicit" })).toBe(
    "A row takes at most 50 components."
  );
  expect(editedArguments(none, { components_reason: "" })).toBeUndefined();
});

function keys(count: number): string {
  return Array.from({ length: count }, (_, at) => `DEMO-${at + 1}`).join(", ");
}

test("a title holds at most 1,000 characters, counted as the server counts them", () => {
  const titled = fieldRow(12, { title: "Parse footnotes" });
  expect(editHeld(titled, { title: "a".repeat(1000) })).toBeUndefined();
  expect(editHeld(titled, { title: "a".repeat(1001) })).toBe(
    "A title has at most 1,000 characters."
  );
  expect(editHeld(titled, { title: "\u{1F600}".repeat(501) })).toBe(
    "A title has at most 1,000 characters."
  );
  expect(editedArguments(titled, { title: "a".repeat(1001) })).toBeUndefined();
});

test("an issue holds at most 20 blockers", () => {
  expect(editHeld(blocked, { blocked_by: keys(20) })).toBeUndefined();
  expect(editHeld(blocked, { blocked_by: keys(21) })).toBe("An issue has at most 20 blockers.");
});

test("an issue advances at most 20 priorities", () => {
  const advancing = fieldRow(15, { advances: ["ship-1"] });
  const priorities = (count: number) =>
    Array.from({ length: count }, (_, at) => `ship-${at + 1}`).join(", ");
  expect(editHeld(advancing, { advances: priorities(20) })).toBeUndefined();
  expect(editHeld(advancing, { advances: priorities(21) })).toBe(
    "An issue advances at most 20 priorities."
  );
});
