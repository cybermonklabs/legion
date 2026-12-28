import { expect, test } from "bun:test";

import { changePlan, planRow } from "./plan-fixture";
import { type Part, partsText, planCount, rowView, type ValueChange } from "./plan-rows";

function changeText(change: ValueChange): string {
  return `${change.label}: ${partsText(change.before)} → ${partsText(change.after)}`;
}

function shown(row: Parameters<typeof rowView>[0], rows = [row], edits = {}) {
  const view = rowView(row, changePlan(rows), edits);
  return { changes: view.changes.map(changeText), sentence: partsText(view.sentence), view };
}

test("a priority row names the issue by its title and key and shows the priority as the issue page does", () => {
  expect(shown(planRow(0))).toMatchObject({
    changes: ["Priority: No priority → P1"],
    sentence: "Set the priority of “Export the board as CSV” DEMO-15",
  });
  const inherited = planRow(0, {
    after: { priority: null },
    before: { priority: 2, priority_from: "DEMO-1", resolved_priority: 2 },
  });
  expect(shown(inherited).changes).toEqual(["Priority: P2 → No priority"]);
});

test("a parent row reads as a move, and a new issue of an earlier row shows its title and (new)", () => {
  const filed = planRow(0, {
    after: { parent: "DEMO-1", priority: 1, title: "Parse footnotes" },
    before: null,
    class: "create_plain",
    fields: ["issue"],
    issue: undefined,
    item: "DEMO",
  });
  const moved = planRow(1, {
    after: { parent: "$0" },
    before: { parent: "DEMO-1" },
    fields: ["parent"],
    needs: [0],
  });
  expect(shown(moved, [filed, moved])).toMatchObject({
    changes: ["Parent: “Footnotes in documents” DEMO-1 → “Parse footnotes” (new)"],
    sentence: "Move “Export the board as CSV” DEMO-15",
  });
  expect(shown(moved, [filed, moved]).view.needs).toEqual([0]);
  expect(shown(moved, [{ ...filed, created: "DEMO-41", state: "done" }, moved]).changes).toEqual([
    "Parent: “Footnotes in documents” DEMO-1 → “Parse footnotes” DEMO-41",
  ]);
  expect(shown(moved, [filed, moved], { 0: "Parse the footnotes" }).changes).toEqual([
    "Parent: “Footnotes in documents” DEMO-1 → “Parse the footnotes” (new)",
  ]);
});

test("a status row shows the status by its word", () => {
  expect(
    shown(planRow(0, { after: { status: "done" }, before: { status: "todo" }, fields: ["status"] }))
  ).toMatchObject({
    changes: ["Status: Todo → Done"],
    sentence: "Set the status of “Export the board as CSV” DEMO-15",
  });
});

test("an assignee row assigns or unassigns a person by name", () => {
  expect(
    shown(
      planRow(0, {
        after: { assignee: "ana@example.com" },
        before: { assignee: null },
        fields: ["assignee"],
      })
    )
  ).toMatchObject({
    changes: ["Assignee: Unassigned → ana@example.com"],
    sentence: "Assign “Export the board as CSV” DEMO-15",
  });
  expect(
    shown(
      planRow(0, {
        after: { assignee: null },
        before: { assignee: "ana@example.com" },
        fields: ["assignee"],
      })
    ).sentence
  ).toBe("Unassign “Export the board as CSV” DEMO-15");
});

test("a labels row shows what it removes and what it adds, as chips", () => {
  const labels = (before: string[], after: string[]) =>
    shown(planRow(0, { after: { labels: after }, before: { labels: before }, fields: ["labels"] }));
  const both = labels(["ux", "bug"], ["bug", "export"]);
  expect(both).toMatchObject({
    changes: ["Labels: ux → export"],
    sentence: "Change the labels of “Export the board as CSV” DEMO-15",
  });
  expect(labels(["bug"], ["bug", "export"])).toMatchObject({
    changes: ["Labels:  → export"],
    sentence: "Label “Export the board as CSV” DEMO-15",
  });
  expect(labels(["bug", "ux"], ["bug"]).sentence).toBe(
    "Remove a label from “Export the board as CSV” DEMO-15"
  );
});

test("a blocked-by row shows the blockers it adds and removes", () => {
  const blocked = (before: string[], after: string[]) =>
    shown(
      planRow(0, {
        after: { blocked_by: after },
        before: { blocked_by: before },
        fields: ["blocked_by"],
      })
    );
  expect(blocked([], ["DEMO-1"])).toMatchObject({
    changes: ["Blocked by:  → “Footnotes in documents” DEMO-1"],
    sentence: "Block “Export the board as CSV” DEMO-15",
  });
  expect(blocked(["DEMO-1"], []).sentence).toBe("Unblock “Export the board as CSV” DEMO-15");
  expect(blocked(["DEMO-1"], ["DEMO-9"]).changes).toEqual([
    "Blocked by: “Footnotes in documents” DEMO-1 → DEMO-9",
  ]);
});

test("a due date and a title row read as a date and a rename", () => {
  expect(
    shown(
      planRow(0, {
        after: { due_date: "2026-12-31" },
        before: { due_date: null },
        fields: ["due_date"],
      })
    )
  ).toMatchObject({
    changes: ["Due date: None → 2026-12-31"],
    sentence: "Set the due date of “Export the board as CSV” DEMO-15",
  });
  expect(
    shown(
      planRow(0, {
        after: { title: "Export the board" },
        before: { title: "Export the board as CSV" },
        fields: ["title"],
      })
    )
  ).toMatchObject({
    changes: ["Title: Export the board as CSV → Export the board"],
    sentence: "Rename “Export the board as CSV” DEMO-15",
  });
});

test("a row of several fields says Change and gives a line for each", () => {
  const view = shown(
    planRow(0, {
      after: { priority: 1, status: "in_progress" },
      before: { priority: 2, priority_from: null, resolved_priority: 2, status: "todo" },
      fields: ["priority", "status"],
    })
  );
  expect(view.sentence).toBe("Change “Export the board as CSV” DEMO-15");
  expect(view.changes).toEqual(["Priority: P2 → P1", "Status: Todo → In progress"]);
});

test("a new issue row names its project, keeps its title to edit, and lists what it sets", () => {
  const filed = planRow(0, {
    after: { labels: ["parser"], parent: "DEMO-1", priority: 1, title: "Parse footnotes" },
    before: null,
    class: "create_plain",
    fields: ["issue"],
    issue: undefined,
    item: "DEMO",
  });
  const waiting = shown(filed);
  expect(waiting.sentence).toBe("File a new issue in DEMO");
  expect(waiting.view.newTitle).toBe("Parse footnotes");
  expect(waiting.changes).toEqual([
    "Parent:  → “Footnotes in documents” DEMO-1",
    "Labels:  → parser",
    "Priority:  → P1",
  ]);
  expect(shown({ ...filed, created: "DEMO-41", state: "done" }).sentence).toBe(
    "Filed “Parse footnotes” DEMO-41 in DEMO, under “Footnotes in documents” DEMO-1"
  );
  const refused = shown({ ...filed, reason: "possible duplicate of DEMO-42", state: "failed" });
  expect(refused.sentence).toBe("File “Parse footnotes” in DEMO");
  expect(refused.view.newTitle).toBeUndefined();
  expect(shown({ ...filed, state: "done" }).sentence).toBe("Filed “Parse footnotes” in DEMO");
});

test("a claim row claims or releases, with the holder by name", () => {
  const claim = planRow(0, {
    after: { id: "alice", kind: "person" },
    before: null,
    class: "claim",
    fields: ["claim"],
  });
  expect(shown(claim)).toMatchObject({
    changes: ["Claimed by: None → alice"],
    sentence: "Claim “Export the board as CSV” DEMO-15",
  });
  expect(
    shown({ ...claim, after: null, before: { id: "planner-7", kind: "session" } })
  ).toMatchObject({
    changes: ["Claimed by: planner-7 → None"],
    sentence: "Release “Export the board as CSV” DEMO-15",
  });
});

test("an issue the person may not see is named by its key alone", () => {
  const row = planRow(0, { issue: "SECRET-3", item: "SECRET-3" });
  expect(shown(row).sentence).toBe("Set the priority of SECRET-3");
});

test("no row shows a tool name or JSON", () => {
  const rows = [
    planRow(0, { after: { following: true }, before: { following: false }, class: "link" }),
    planRow(1, { after: { route: "session:x" }, before: { route: null }, fields: ["route"] }),
  ];
  for (const row of rows) {
    const text = [shown(row, rows).sentence, ...shown(row, rows).changes].join(" ");
    expect(text).not.toContain("dispatch_");
    expect(text).not.toContain("{");
  }
});

test("a plan counts its changes and the issues they touch, a new issue as one", () => {
  const rows = [
    planRow(0, { after: { title: "A" }, before: null, class: "create_plain", item: "DEMO" }),
    planRow(1, { issue: "DEMO-3", item: "DEMO-3" }),
    planRow(2, { issue: "DEMO-4", item: "DEMO-4" }),
    planRow(3, { issue: "DEMO-4", item: "DEMO-4" }),
    planRow(4, { issue: undefined, item: "$0", needs: [0] }),
  ];
  expect(planCount(rows)).toBe("5 changes on 3 issues");
  expect(planCount([planRow(0)])).toBe("1 change on 1 issue");
});

test("parts keep the key apart so it can be linked", () => {
  const parts: readonly Part[] = rowView(planRow(0), changePlan([planRow(0)]), {}).sentence;
  expect(parts).toContainEqual({
    key: "DEMO-15",
    kind: "issue",
    title: "Export the board as CSV",
  });
});
