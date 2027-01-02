import { expect, test } from "bun:test";

import {
  broadcastCall,
  callRow,
  changePlan,
  commentCall,
  documentEditCall,
  fieldRow,
  issueCall,
  newIssueCall,
  planRow,
} from "./plan-fixture";
import {
  endsSomething,
  type Part,
  partsText,
  planCount,
  planTitle,
  rowView,
  specLead,
  type ValueChange,
  type ValueView,
} from "./plan-rows";
import type { PlanValue } from "./run-api";

function changeText(change: ValueChange): string {
  return `${change.label}: ${partsText(change.before)} → ${partsText(change.after)}`;
}

function shown(row: Parameters<typeof rowView>[0], rows = [row], edits = {}) {
  const view = rowView(row, changePlan(rows), edits);
  return {
    changes: view.changes.map(changeText),
    chips: view.chips.map((chip) => `${chip.label}: ${partsText(chip.after)}`),
    sentence: partsText(view.sentence),
    view,
  };
}

test("a new issue's row holds its spec while it waits, while it files and once it is filed, and the spec as the person edits it", () => {
  const made = newIssueCall(0, { spec: "Say each move aloud.", title: "Announce moves" });
  expect(shown(made).view.spec).toBe("Say each move aloud.");
  expect(shown({ ...made, state: "approved" }).view.spec).toBe("Say each move aloud.");
  expect(shown({ ...made, created: "DEMO-20", state: "done" }).view.spec).toBe(
    "Say each move aloud."
  );
  expect(shown(made, [made], { 0: { spec: "Say each move and its column." } }).view.spec).toBe(
    "Say each move and its column."
  );
  expect(shown(newIssueCall(0, { title: "Announce moves" })).view.spec).toBeUndefined();
  expect(shown(planRow(0)).view.spec).toBeUndefined();
});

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
  expect(shown(moved, [filed, moved], { 0: { title: "Parse the footnotes" } }).changes).toEqual([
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

test("a labels row shows the whole list before and after, the added label marked added and the removed one removed", () => {
  const labels = (before: string[], after: string[]) =>
    shown(planRow(0, { after: { labels: after }, before: { labels: before }, fields: ["labels"] }));
  const both = labels(["ux", "bug"], ["bug", "export"]);
  expect(both).toMatchObject({
    changes: ["Labels: ux bug → bug export"],
    sentence: "Change the labels of “Export the board as CSV” DEMO-15",
  });
  expect(both.view.changes[0]?.before.map((part) => part.mark)).toEqual(["removed", undefined]);
  expect(both.view.changes[0]?.after.map((part) => part.mark)).toEqual([undefined, "added"]);
  expect(labels(["board"], ["board", "ux"])).toMatchObject({
    changes: ["Labels: board → board ux"],
    sentence: "Label “Export the board as CSV” DEMO-15",
  });
  expect(labels(["bug", "ux"], ["bug"]).sentence).toBe(
    "Remove a label from “Export the board as CSV” DEMO-15"
  );
  expect(labels([], ["export"]).changes).toEqual(["Labels: None → export"]);
  expect(labels(["export"], []).changes).toEqual(["Labels: export → None"]);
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
    changes: ["Blocked by: None → “Footnotes in documents” DEMO-1"],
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

test("a new issue row names its project and parent, keeps its title to edit, and gives the rest as chips", () => {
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
  expect(waiting.view.newIssue?.title).toBe("Parse footnotes");
  expect(waiting.view.newIssue?.project).toBe("DEMO");
  expect(partsText(waiting.view.newIssue?.parent ?? [])).toBe("“Footnotes in documents” DEMO-1");
  expect(waiting.changes).toEqual([]);
  expect(waiting.chips).toEqual(["Labels: parser", "Priority: P1"]);
  expect(shown(filed, [filed], { 0: { title: "Parse the footnotes" } }).view.newIssue?.title).toBe(
    "Parse the footnotes"
  );
  expect(shown({ ...filed, created: "DEMO-41", state: "done" }).sentence).toBe(
    "Filed “Parse footnotes” DEMO-41 in DEMO, under “Footnotes in documents” DEMO-1"
  );
  const refused = shown({ ...filed, reason: "possible duplicate of DEMO-42", state: "failed" });
  expect(refused.sentence).toBe(
    "File “Parse footnotes” in DEMO, under “Footnotes in documents” DEMO-1"
  );
  expect(refused.view.newIssue).toBeUndefined();
  expect(refused.chips).toEqual(["Labels: parser", "Priority: P1"]);
  expect(shown({ ...filed, after: { title: "Parse footnotes" }, state: "done" }).sentence).toBe(
    "Filed “Parse footnotes” in DEMO"
  );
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
    commentCall,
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

test("a plan's title is a sentence made from its rows", () => {
  const filed = (row: number) => newIssueCall(row, { title: `New ${row}` });
  const moved = (row: number, key: string) =>
    planRow(row, {
      after: { parent: "DEMO-1" },
      before: { parent: null },
      fields: ["parent"],
      issue: key,
      item: key,
    });
  const said: readonly PlanValue[] = [
    { editable: true, in: "body", name: "body", type: "string", value: "Look at the board." },
  ];
  const message = callRow(0, "POST", "/api/v2/issues/DEMO-18/messages", said, { leaves: "sent" });
  const unmarked = callRow(0, "POST", "/api/v2/issues/DEMO-18/messages", said);
  expect(planTitle([planRow(0, { issue: "DEMO-10", item: "DEMO-10" })])).toBe("Change DEMO-10");
  expect(
    planTitle([filed(0), filed(1), moved(2, "DEMO-4"), moved(3, "DEMO-5"), moved(4, "DEMO-6")])
  ).toBe("File 2 issues and move 3");
  expect(planTitle([moved(0, "DEMO-4"), moved(1, "DEMO-5")])).toBe("Move 2 issues");
  expect(planTitle([moved(0, "DEMO-4")])).toBe("Move DEMO-4");
  expect(planTitle([message])).toBe("Send 1 message");
  expect(planTitle([broadcastCall])).toBe("Send 1 message");
  expect(planTitle([unmarked])).toBe("Make 1 change");
  expect(planTitle([{ ...commentCall, leaves: "sent" }])).toBe("Send 1 message");
  expect(
    planTitle([
      filed(0),
      planRow(1, { issue: "DEMO-3", item: "DEMO-3" }),
      planRow(2, { issue: "DEMO-4", item: "DEMO-4" }),
      { ...message, row: 3 },
    ])
  ).toBe("File 1 issue, change 2 and send 1 message");
  expect(planTitle([filed(0), planRow(1), moved(2, "DEMO-15")])).toBe(
    "File 1 issue and change DEMO-15"
  );
  expect(planTitle([commentCall, { ...documentEditCall, row: 1 }])).toBe("Make 2 changes");
});

test("a spec's lead is its first three sentences, headings left out", () => {
  expect(specLead("Say each move aloud.")).toBe("Say each move aloud.");
  expect(
    specLead(
      "## Why\n\nA person who cannot see the board loses track of a card. Say each move aloud!\nSay the column it lands in? Keep it short.\n\n- a list item"
    )
  ).toBe(
    "A person who cannot see the board loses track of a card. Say each move aloud! Say the column it lands in?"
  );
});

test("a row that closes, deletes or removes something ends something, and others do not", () => {
  const ends = (row: Parameters<typeof rowView>[0]) => endsSomething(row, shown(row).view);
  expect(ends(planRow(0))).toBe(false);
  expect(
    ends(planRow(0, { after: { status: "done" }, before: { status: "todo" }, fields: ["status"] }))
  ).toBe(true);
  expect(
    ends(
      planRow(0, {
        after: { labels: ["bug"] },
        before: { labels: ["bug", "ux"] },
        fields: ["labels"],
      })
    )
  ).toBe(true);
  expect(
    ends(
      planRow(0, {
        after: { labels: ["bug", "ux"] },
        before: { labels: ["bug"] },
        fields: ["labels"],
      })
    )
  ).toBe(false);
  expect(ends(callRow(0, "DELETE", "/api/v2/issues/DEMO-1/comments/c-1", []))).toBe(true);
  expect(ends(commentCall)).toBe(false);
});

test("parts keep the key apart so it can be linked", () => {
  const parts: readonly Part[] = rowView(planRow(0), changePlan([planRow(0)]), {}).sentence;
  expect(parts).toContainEqual({
    key: "DEMO-15",
    kind: "issue",
    title: "Export the board as CSV",
  });
});

const linked = fieldRow(
  0,
  { external_links: ["https://example.test/new"] },
  {
    after: {
      external_links: [
        { kind: "pull_request", url: "https://example.test/held" },
        { url: "https://example.test/new" },
      ],
    },
    before: { external_links: [{ kind: "pull_request", url: "https://example.test/held" }] },
  }
);

test("a links row shows the links before and after, and an edited link takes its place on the row", () => {
  expect(shown(linked)).toMatchObject({
    changes: [
      "Links: https://example.test/held → https://example.test/held https://example.test/new",
    ],
    sentence: "Link “Export the board as CSV” DEMO-15",
  });
  expect(
    shown(linked, [linked], { 0: { external_links: "https://example.test/edited" } }).changes
  ).toEqual([
    "Links: https://example.test/held → https://example.test/held https://example.test/edited",
  ]);
  expect(shown(linked, [linked], { 0: { external_links: "" } })).toMatchObject({
    changes: ["Links: https://example.test/held → None"],
    sentence: "Remove links from “Export the board as CSV” DEMO-15",
  });
});

test("an order row says above, below or between which issues, as proposed and once carried out", () => {
  const order = (rank: Record<string, string>) =>
    fieldRow(0, { rank }, { after: { rank }, before: { rank: "h0" }, editable: [] });
  expect(shown(order({ before: "DEMO-7" }))).toMatchObject({
    changes: ["Order:  → Above DEMO-7"],
    sentence: "Reorder “Export the board as CSV” DEMO-15",
  });
  expect(shown(order({ after: "DEMO-7" })).changes).toEqual(["Order:  → Below DEMO-7"]);
  const between = order({ after: "DEMO-8", before: "DEMO-7" });
  expect(shown(between).changes).toEqual(["Order:  → Above DEMO-7 and below DEMO-8"]);
  expect(shown({ ...between, after: { rank: "g0" }, state: "done" }).changes).toEqual([
    "Order:  → Above DEMO-7 and below DEMO-8",
  ]);
});

test("a components row shows where the components come from once that changes, and the reason for none", () => {
  const listed = fieldRow(
    0,
    { components: { ids: ["web"], mode: "explicit" } },
    {
      after: { components: { ids: ["web"], mode: "explicit" } },
      before: { components: { ids: ["old"], mode: "explicit" } },
    }
  );
  expect(shown(listed).changes).toEqual(["Components: old → web"]);
  expect(shown(listed, [listed], { 0: { components_mode: "inherit" } }).changes).toEqual([
    "Components: old → Inherited",
  ]);
  expect(
    shown(listed, [listed], { 0: { components_mode: "none", components_reason: "Process work" } })
      .changes
  ).toEqual(["Components: old → None — Process work"]);
  const inherited = { components: { mode: "inherit" } };
  expect(
    shown(fieldRow(0, inherited, { after: inherited, before: listed.before })).changes
  ).toEqual(["Components: old → Inherited"]);
});

function valueLine(value: ValueView): string {
  return `${value.label}: ${partsText(value.parts)}`;
}

test("a comment call row reads as its route's words on the linked issue and shows its body as a comment row does", () => {
  const view = rowView(commentCall, changePlan([commentCall]), {});
  expect(partsText(view.sentence)).toBe("Comment on “Footnotes in documents” DEMO-1");
  expect(view.sentence.at(-1)).toEqual({
    key: "DEMO-1",
    kind: "issue",
    title: "Footnotes in documents",
  });
  expect(
    view.values.map(({ label, prose, text, where }) => ({ label, prose, text, where }))
  ).toEqual([{ label: "Comment", prose: true, text: "The ferry is late.", where: "body" }]);
  expect(view.kept).toBe(false);
});

test("a call value shaped like $5 reads as what change 6 makes only where the row needs change 6", () => {
  const value: PlanValue = {
    editable: true,
    in: "body",
    name: "body",
    type: "string",
    value: "$5",
  };
  const worded = callRow(0, "POST", "/api/v2/issues/DEMO-1/comments", [value], { needs: [] });
  expect(rowView(worded, changePlan([worded]), {}).values.map(valueLine)).toEqual(["Body: $5"]);
  const bound = callRow(0, "POST", "/api/v2/issues/DEMO-1/comments", [{ ...value, value: "$0" }], {
    needs: [0],
  });
  expect(rowView(bound, changePlan([bound]), {}).values.map(valueLine)).toEqual([
    "Body: what change 1 makes",
  ]);
});

test("a document edit row names the document as a person sees it and shows the change, with no id and no op", () => {
  const view = rowView(documentEditCall, changePlan([documentEditCall]), {});
  expect(partsText(view.sentence)).toBe("Edit the spec of DEMO-7");
  expect(view.values.map(valueLine)).toEqual([
    "Change: at the end: “Column order is saved for each person.”",
  ]);
  const words = `${partsText(view.sentence)} ${view.values.map(valueLine).join(" ")}`;
  expect(words).not.toMatch(/a-spec|\bops?\b|[{}[\]]/u);
});

test("a document change call row says what it changes first and keeps the lines it takes out and puts in under it", () => {
  const suggested = callRow(
    0,
    "POST",
    "/api/v2/issues/DEMO-1/comments",
    [
      { editable: false, in: "path", label: "issue", name: "key", type: "string", value: "DEMO-1" },
      {
        editable: true,
        in: "body",
        label: "comment",
        name: "body",
        type: "string",
        value: "Points step 4 at the current path.",
      },
      {
        editable: false,
        in: "body",
        name: "anchor",
        value: { artifact: "a-spec", quote: "Point it at /old." },
      },
      {
        editable: false,
        in: "body",
        name: "suggestion",
        value: { replace_with: "Point it at /current." },
      },
    ],
    {
      issue: "DEMO-1",
      says: "Comment on: issue DEMO-1; comment Points step 4 at the current path.",
    }
  );
  const view = rowView(suggested, changePlan([suggested]), {});
  expect(partsText(view.sentence)).toBe(
    "Suggest a change in a document of “Footnotes in documents” DEMO-1"
  );
  expect(view.summary).toBe("Points step 4 at the current path.");
  expect(view.diff).toEqual([
    { kind: "removed", text: "Point it at /old." },
    { kind: "added", text: "Point it at /current." },
  ]);
  expect(view.values).toEqual([]);
  const edited = callRow(
    0,
    "POST",
    "/api/v2/artifacts/a-spec/edits",
    [
      {
        editable: false,
        in: "path",
        label: "document",
        name: "id",
        shown: "the spec of DEMO-7",
        type: "string",
        value: "a-spec",
      },
      {
        editable: false,
        in: "body",
        label: "change",
        name: "ops",
        value: [
          { find: "Old.", op: "replace", with: "New." },
          { after: "end", markdown: "Added.", op: "insert" },
        ],
      },
      {
        editable: true,
        in: "body",
        name: "summary",
        type: "string",
        value: "Rewords one sentence and adds one.",
      },
    ],
    { says: "Edit: document the spec of DEMO-7; change Old." }
  );
  const direct = rowView(edited, changePlan([edited]), {});
  expect(partsText(direct.sentence)).toBe("Edit the spec of DEMO-7");
  expect(direct.summary).toBe("Rewords one sentence and adds one.");
  expect(direct.diff).toEqual([
    { kind: "removed", text: "Old." },
    { kind: "added", text: "New." },
    { kind: "same", text: "…" },
    { kind: "added", text: "Added." },
  ]);
  expect(direct.values).toEqual([]);
});

test("a block edit call row shows each block's old text beside its new text and can be undone", () => {
  const edited = callRow(
    0,
    "POST",
    "/api/v2/artifacts/a-spec/block-edits",
    [
      {
        editable: false,
        in: "path",
        label: "document",
        name: "id",
        shown: "the spec of DEMO-7",
        type: "string",
        value: "a-spec",
      },
      {
        editable: false,
        in: "body",
        label: "change",
        name: "edits",
        value: [
          { block: "b-2", markdown: "The board shows its columns." },
          { block: "b-4", markdown: "Fast to read.\n\nColumn order is saved for each person." },
        ],
      },
      { editable: false, in: "body", name: "version", type: "integer", value: 3 },
    ],
    {
      was: {
        edits: [
          { block: "b-2", markdown: "The board shows columns." },
          { block: "b-4", markdown: "Fast to read." },
        ],
      },
      says: "Edit: document the spec of DEMO-7; change The board shows its columns.",
      undoable: true,
    }
  );
  const view = rowView(edited, changePlan([edited]), {});
  expect(partsText(view.sentence)).toBe("Edit the spec of DEMO-7");
  expect(view.diff).toEqual([
    { kind: "removed", text: "The board shows columns." },
    { kind: "added", text: "The board shows its columns." },
    { kind: "same", text: "…" },
    { kind: "same", text: "Fast to read." },
    { kind: "added", text: "" },
    { kind: "added", text: "Column order is saved for each person." },
  ]);
  expect(view.values).toEqual([]);
  expect(view.kept).toBe(false);
});

test("a message call row takes its head from the server and names its reader and delivery there alone", () => {
  const message = callRow(
    0,
    "POST",
    "/api/v2/issues/DEMO-18/messages",
    [
      {
        editable: false,
        head: true,
        in: "path",
        label: "issue",
        name: "key",
        type: "string",
        value: "DEMO-18",
      },
      {
        editable: true,
        in: "body",
        label: "message",
        name: "body",
        type: "string",
        value: "Please rerun.",
      },
      {
        allowed: ["aside", "btw", "steer"],
        editable: true,
        head: true,
        in: "body",
        label: "delivery",
        name: "delivery",
        shown: "a steer",
        type: "string",
        value: "steer",
      },
      {
        editable: true,
        head: true,
        in: "body",
        label: "recipient",
        name: "target",
        shown: "“Tester of DEMO-18”",
        type: "string",
        value: "session:session-tester-01",
      },
    ],
    {
      issue: "DEMO-18",
      says: "Message to “Tester of DEMO-18” on DEMO-18 · as a steer: message Please rerun.",
    }
  );
  const view = rowView(message, changePlan([message]), {});
  expect(partsText(view.sentence)).toBe("Message to “Tester of DEMO-18” on DEMO-18 · as a steer");
  expect(view.values.filter((value) => value.head).map((value) => value.name)).toEqual([
    "key",
    "delivery",
    "target",
  ]);
  expect(view.values.filter((value) => !value.head).map((value) => value.name)).toEqual(["body"]);
});

test("a broadcast-like call row lists its recipients as items and its words as a body, and cannot be undone", () => {
  const view = rowView(broadcastCall, changePlan([broadcastCall]), {});
  expect(partsText(view.sentence)).toBe("Send a message to agent sessions");
  expect(view.values.map(valueLine)).toEqual([
    "Body: Standup moves to ten.",
    "Delivery: aside",
    "Session ids: s-ana s-ben",
  ]);
  expect(view.values[2]?.parts).toEqual([
    { kind: "item", text: "s-ana" },
    { kind: "item", text: "s-ben" },
  ]);
  expect(view.values.map((value) => value.prose)).toEqual([true, false, false]);
  expect(view.kept).toBe(true);
});

test("a call value shows a record as its members, a list of records as items and an absent value as the none word, never JSON", () => {
  const row = callRow(0, "POST", "/api/v2/sessions/s-ana/messages", [
    { editable: false, in: "path", name: "session_id", type: "string", value: "s-ana" },
    { editable: false, in: "body", name: "options", value: { silent: true, ttl_minutes: 5 } },
    { editable: false, in: "body", name: "links", value: [{ href: "a", title: null }] },
    { editable: false, in: "body", name: "note", type: "string", value: null },
    { editable: false, in: "body", name: "parent", type: "string", value: "DEMO-1" },
  ]);
  const view = rowView(row, changePlan([row]), {});
  expect(partsText(view.sentence)).toBe("Change");
  expect(view.values.map(valueLine)).toEqual([
    "Session id: s-ana",
    "Options: silent Yes, ttl minutes 5",
    "Links: (href a, title None)",
    "Note: None",
    "Parent: “Footnotes in documents” DEMO-1",
  ]);
  expect(view.values.map(valueLine).join(" ")).not.toMatch(/[{}"[\]]/u);
});

test("each editable call value gets an input that fits its type, a query value too, and a value not in editable gets none", () => {
  const view = rowView(issueCall, changePlan([issueCall]), {});
  expect(partsText(view.sentence)).toBe("Change an issue “Export the board as CSV” DEMO-15");
  expect(view.values.map((value) => [value.name, value.where, value.input])).toEqual([
    ["labels", "body", undefined],
    ["priority", "body", "number"],
    ["status", "body", "choice"],
    ["title", "body", "text"],
    ["notify", "query", "check"],
  ]);
  expect(view.values.map(valueLine)).toEqual([
    "Labels: export",
    "Priority: P2",
    "Status: Todo",
    "Title: Export the board",
    "Notify: No",
  ]);
  expect(view.values[2]?.choices.map((choice) => choice.words)).toEqual([
    "Todo",
    "In progress",
    "Done",
  ]);
  const unlisted = { ...issueCall, editable: ["title"] };
  expect(rowView(unlisted, changePlan([unlisted]), {}).values.map((value) => value.input)).toEqual([
    undefined,
    undefined,
    undefined,
    "text",
    undefined,
  ]);
});

test("an edited call value shows as the person typed it, and an edit to a value that is not editable shows nothing", () => {
  const view = rowView(
    issueCall,
    changePlan([issueCall]),
    {},
    {
      0: { labels: ["docs"], notify: true, priority: "1", status: "done", title: "Export it" },
    }
  );
  expect(view.values.map(valueLine)).toEqual([
    "Labels: export",
    "Priority: P1",
    "Status: Done",
    "Title: Export it",
    "Notify: Yes",
  ]);
  expect(view.values[1]?.text).toBe("1");
  expect(view.values[2]?.chosen).toBe('"done"');
});

test("the plan count names issues only when every call row changes one", () => {
  expect(planCount([commentCall, { ...issueCall, row: 1 }])).toBe("2 changes on 2 issues");
  expect(planCount([broadcastCall])).toBe("1 change");
  expect(planCount([commentCall, { ...broadcastCall, row: 1 }])).toBe("2 changes");
});

test("a priority set on an issue that inherits the same level says it is now set here", () => {
  const inheritsP1 = { priority: null, priority_from: "DEMO-1", resolved_priority: 1 };
  expect(shown(planRow(0, { after: { priority: 1 }, before: inheritsP1 })).changes).toEqual([
    "Priority: P1, from DEMO-1 → P1, set here",
  ]);
  expect(shown(planRow(0, { after: { priority: 0 }, before: inheritsP1 })).changes).toEqual([
    "Priority: P1, from DEMO-1 → P0",
  ]);
});
