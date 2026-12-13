import { expect, test } from "bun:test";

import type { GoingPlanAnswer, GoingPlanRow, GoingUndoLine } from "../../api/types";
import { clockWords } from "../search/blocks/block-cells";
import type { PlanDraft } from "./going-store";
import {
  appliedWords,
  approvalOf,
  cardTitle,
  changeLabel,
  documentNaming,
  editPreview,
  fieldWords,
  irreversibleWords,
  keptValue,
  labelMarks,
  messageReach,
  planTitle,
  removalWords,
  reviewWords,
  rowChanges,
  rowIrreversible,
  rowKind,
  rowLabel,
  rowOutcome,
  rowRemoves,
  specSentences,
  tickedCount,
  undoButtonWords,
  undoLineLabel,
  undoLineRow,
  undoneStateWords,
  undoneTitle,
  undoRecord,
  undoWords,
  valuesNowWords,
  valueWords,
  wasReverted,
  withChangesUnticked,
} from "./plan-rows";

// What a plan's rows say to the person (design v3, state 6, rule 6): the card's title made from
// its rows, each field in the issue page's words, each value as the page shows it and never as
// JSON, each reason Auto-review leaves a row to the person in words, and the rows that take
// something out.

function row(number: number, extra: Partial<GoingPlanRow>): GoingPlanRow {
  return {
    arguments: {},
    changed: false,
    claim: null,
    class: "field",
    fields: [],
    issue: "",
    item: "",
    needs: [],
    now: null,
    result: null,
    row: number,
    state: "waiting",
    tool: "dispatch_issue_update",
    waits: [],
    ...extra,
  };
}

function update(number: number, key: string, args: Record<string, unknown>): GoingPlanRow {
  return row(number, {
    arguments: { issue: key, ...args },
    fields: Object.keys(args),
    issue: key,
    item: key,
  });
}

function newIssue(number: number, title: string): GoingPlanRow {
  return row(number, {
    arguments: { project: "DEMO", title },
    class: "create_plain",
    tool: "dispatch_issue",
  });
}

function message(number: number): GoingPlanRow {
  return row(number, {
    arguments: { body: "Please look.", issue: "DEMO-15" },
    class: "message",
    issue: "DEMO-15",
    item: "DEMO-15",
    tool: "dispatch_message",
  });
}

/** A row of `tool`, an edit or a delete of a comment or an issue message, on DEMO-15: its post
 *  read as the plan reads it, alice's with its body. */
function post(number: number, tool: string, args: Record<string, unknown> = {}): GoingPlanRow {
  return row(number, {
    arguments: { ...(tool.endsWith("message") ? { message: "m-1" } : { comment: "c-1" }), ...args },
    class: "text",
    fields: ["body"],
    issue: "DEMO-15",
    item: tool.endsWith("message") ? "m-1" : "c-1",
    now: { author: { id: "alice", kind: "user" }, body: "The window is 24 hours." },
    tool,
  });
}

const plan: GoingPlanAnswer = {
  mode: "ask",
  plan: 1,
  rows: [],
  run: "run-1",
  state: "waiting",
  summary: "",
  version: "v1",
};

test("the card's title is a sentence made from its rows", () => {
  expect(planTitle([update(0, "DEMO-10", { priority: 2 })])).toBe("Change DEMO-10");
  // Two changes of one item still name it.
  expect(
    planTitle([update(0, "DEMO-10", { priority: 2 }), update(1, "DEMO-10", { title: "Dome" })])
  ).toBe("Change DEMO-10");
  expect(
    planTitle([
      newIssue(0, "North half"),
      newIssue(1, "South half"),
      update(2, "DEMO-3", { parent: "$0" }),
      update(3, "DEMO-4", { parent: "$0" }),
      update(4, "DEMO-5", { parent: "$1" }),
    ])
  ).toBe("File 2 issues and move 3");
  expect(planTitle([message(0)])).toBe("Send 1 message");
  expect(planTitle([update(0, "DEMO-10", { status: "done" })])).toBe("Close DEMO-10");
  expect(planTitle([update(0, "DEMO-10", { priority: 1 }), message(1), message(2)])).toBe(
    "Change DEMO-10 and send 2 messages"
  );
  expect(
    planTitle([
      message(0),
      row(1, { arguments: { ask: "ask-1" }, class: "ask_answer", tool: "dispatch_resolve_ask" }),
    ])
  ).toBe("Send 1 message and make 1 other change");
});

// Past two kinds of change the sentence runs to a second line, the last key alone on it: the
// title counts instead, the changes of items in one count and the messages in their own.
test("past two kinds of change, the title counts items and messages", () => {
  expect(
    planTitle([
      newIssue(0, "Fit a motor"),
      update(1, "DEMO-2", { labels: ["optics"], priority: 2 }),
      row(2, {
        arguments: { artifact: "spec", issue: "DEMO-5" },
        class: "document",
        issue: "DEMO-5",
        tool: "dispatch_suggest",
      }),
      message(3),
      update(4, "DEMO-6", { status: "done" }),
    ])
  ).toBe("Change 4 items and send 1 message");
  expect(
    planTitle([
      newIssue(0, "North half"),
      update(1, "DEMO-3", { priority: 1 }),
      update(2, "DEMO-4", { status: "done" }),
    ])
  ).toBe("Change 3 items");
});

test("each field is named as the issue page names it", () => {
  expect(fieldWords("priority")).toBe("Priority");
  expect(fieldWords("labels")).toBe("Labels");
  expect(fieldWords("parent")).toBe("Parent");
  expect(fieldWords("blocked_by")).toBe("Blocked by");
  expect(fieldWords("route")).toBe("Messages go to");
  expect(fieldWords("repo")).toBe("Repository");
  expect(fieldWords("claim")).toBe("Claimed by");
  expect(fieldWords("rank")).toBe("Place on the board");
});

test("each value shows as the issue page shows it, and none as its JSON", () => {
  expect(valueWords("priority", null)).toBe("No priority");
  expect(valueWords("priority", 2)).toBe("P2");
  expect(valueWords("labels", ["board", "accessibility"])).toBe("board, accessibility");
  expect(valueWords("labels", [])).toBe("None");
  expect(valueWords("status", "in_progress")).toBe("In progress");
  expect(valueWords("assignee", null)).toBe("None");
  expect(valueWords("assignee", "alice@example.com")).toBe("alice@example.com");
  expect(valueWords("blocked_by", ["DEMO-2", "$0"], new Map([[0, "North half"]]))).toBe(
    "DEMO-2, North half (new)"
  );
  // A text that reads as "$N" names no new issue where the field takes no issue.
  expect(valueWords("title", "$0")).toBe("$0");
  expect(valueWords("rank", { after: "DEMO-2", before: "DEMO-5", rank: "a0" })).toBe(
    "after DEMO-2, before DEMO-5"
  );
  expect(valueWords("advances", { ids: ["p-1", "p-2"], revision: 3 })).toBe("2 priorities");
  expect(valueWords("components", { ids: [], mode: "inherit", reason: null })).toBe(
    "Inherited from the issue above"
  );
  expect(valueWords("external_links", [{ kind: "pr", url: "https://example.com/pr/1" }])).toBe(
    "https://example.com/pr/1"
  );
  expect(valueWords("claim", null)).toBe("Nobody");
  expect(valueWords("claim", { id: "alice", kind: "user" })).toBe("alice");
  expect(valueWords("options", [{ label: "Ship Friday" }, { label: "Hold" }])).toBe(
    "Ship Friday, Hold"
  );
  expect(valueWords("multiple", true)).toBe("Yes");
  expect(valueWords("urgency", "high")).toBe("High");
  for (const value of [{ ids: [], revision: 1 }, ["a"], { unknown: 1 }, 7, false]) {
    expect(valueWords("anything", value)).not.toMatch(/[{}[\]"]/u);
  }
});

test("a change of labels keeps, adds and takes out labels, whatever their case", () => {
  expect(labelMarks(["board", "A11y"], ["Board", "accessibility"])).toEqual([
    { label: "Board", mark: "kept" },
    { label: "accessibility", mark: "added" },
    { label: "A11y", mark: "removed" },
  ]);
});

test("a row's fields hold the value now and the new value; a claim's new holder is the person or nobody", () => {
  const changes = rowChanges(
    row(0, {
      arguments: { issue: "DEMO-10", labels: ["board", "accessibility"], priority: 2 },
      fields: ["labels", "priority"],
      item: "DEMO-10",
      now: { labels: ["board"], priority: null },
    }),
    { priority: 1 },
    new Map()
  );
  expect(changes).toEqual([
    {
      edit: "labels",
      edited: false,
      field: "labels",
      namesNewIssue: false,
      next: ["board", "accessibility"],
      now: ["board"],
    },
    {
      edit: "priority",
      edited: true,
      field: "priority",
      namesNewIssue: false,
      next: 1,
      now: null,
      priorityNext: { from: null, level: 1, own: 1 },
      priorityNow: { from: null, level: null, own: null },
    },
  ]);
  const claim = (release: boolean) =>
    rowChanges(
      row(0, {
        arguments: release ? { issue: "DEMO-10", release } : { issue: "DEMO-10" },
        class: "claim",
        fields: ["claim"],
        now: release ? { id: "alice", kind: "user" } : null,
        tool: "dispatch_claim",
      }),
      undefined,
      new Map()
    ).map((change) => [
      valueWords(change.field, change.now),
      valueWords(change.field, change.next),
    ]);
  expect(claim(false)).toEqual([["Nobody", "You"]]);
  expect(claim(true)).toEqual([["alice", "Nobody"]]);
  // A field another tool's read names but its arguments give no value shows no line.
  expect(
    rowChanges(
      row(0, {
        arguments: { body: "Hi", issue: "DEMO-1" },
        fields: ["comment"],
        tool: "dispatch_comment",
      }),
      undefined,
      new Map()
    )
  ).toEqual([]);
});

// The plan's read of an issue answers, beside its own priority, the priority
// the issue works at and the issue that comes from (going_observe.go `goingPriorityNow`). A change
// of the priority keeps the own one as its value now - the one it replaces, and its Undo writes
// back - with the one the issue works at beside it, which the row draws and says; and a change of
// that alone, the issue above it moving its priority, unticks no row again, as the server waits no
// row again for it (going_plan.go `goingRowShown.same`).
test("a change of a priority holds the priority its issue works at beside its own, says it, and is held to its own", () => {
  const priority = (now: Record<string, unknown>, changed = false): GoingPlanRow =>
    row(0, {
      arguments: { issue: "ACME-2", priority: 2 },
      changed,
      fields: ["priority"],
      issue: "ACME-2",
      item: "ACME-2",
      now,
    });
  const inherited = { priority: null, priority_from: "ACME-1", resolved_priority: 1 };
  expect(rowChanges(priority(inherited), undefined, new Map())).toEqual([
    {
      edit: "priority",
      edited: false,
      field: "priority",
      namesNewIssue: false,
      next: 2,
      now: null,
      priorityNext: { from: null, level: 2, own: 2 },
      priorityNow: { from: "ACME-1", level: 1, own: null },
    },
  ]);
  const nowWords = (now: Record<string, unknown>) =>
    valuesNowWords(rowChanges(priority(now), undefined, new Map()));
  expect(nowWords(inherited)).toBe("P1, from ACME-1");
  expect(nowWords({ priority: 3, priority_from: null, resolved_priority: 3 })).toBe("P3");
  expect(nowWords({ priority: null, priority_from: null, resolved_priority: null })).toBe(
    "No priority"
  );
  // A read of a Dispatch that answered neither works at its own priority alone.
  expect(nowWords({ priority: null })).toBe("No priority");

  // Another writer cleared the issue's own priority after the plan showed it, so it works at its
  // parent's: the row unticks once. The parent's priority moving then unticks it no more.
  const cleared = (resolved: number): GoingPlanAnswer => ({
    ...plan,
    rows: [priority({ ...inherited, resolved_priority: resolved }, true)],
  });
  const empty: PlanDraft = { edits: new Map(), plan: 1, run: "run-1", unticked: new Set() };
  const once = withChangesUnticked(empty, cleared(1));
  expect([...once.unticked]).toEqual([0]);
  const ticked = { ...once, unticked: new Set<number>() };
  expect(withChangesUnticked(ticked, cleared(3))).toBe(ticked);
});

// The plan's read of an issue whose priority a row writes also answers the priority the issue
// works at with none of its own and the issue that comes from (`inherited_priority`,
// `inherited_priority_from`; going_plan.go `goingReadInheritedPriority`). A clear of the issue's
// own priority draws that one as its new value, "P0 · from ACME-1", where the issue then takes one
// from above, and none where it takes none or the read said neither; a change that sets an own
// priority draws that one. A change of the inherited one alone, the issue above it moving its
// priority, unticks no row again, as the server waits no row again for it.
test("a clear of an issue's own priority draws the one the issue then takes from above as its new value", () => {
  const priority = (
    next: number | null,
    now: Record<string, unknown>,
    changed = false
  ): GoingPlanRow =>
    row(0, {
      arguments: { issue: "ACME-3", priority: next },
      changed,
      fields: ["priority"],
      issue: "ACME-3",
      item: "ACME-3",
      now,
    });
  const own = { priority: 3, priority_from: null, resolved_priority: 3 };
  const underP0 = { ...own, inherited_priority: 0, inherited_priority_from: "ACME-1" };
  const nextOf = (next: number | null, now: Record<string, unknown>) =>
    rowChanges(priority(next, now), undefined, new Map()).map((change) => change.priorityNext);
  expect(nextOf(null, underP0)).toEqual([{ from: "ACME-1", level: 0, own: null }]);
  expect(nextOf(1, underP0)).toEqual([{ from: null, level: 1, own: 1 }]);
  const takesNone = { ...own, inherited_priority: null, inherited_priority_from: null };
  expect(nextOf(null, takesNone)).toEqual([{ from: null, level: null, own: null }]);
  // A read of a Dispatch that answered neither draws no priority.
  expect(nextOf(null, own)).toEqual([{ from: null, level: null, own: null }]);

  const moved = (inherited: number): GoingPlanAnswer => ({
    ...plan,
    rows: [priority(null, { ...underP0, inherited_priority: inherited }, true)],
  });
  const empty: PlanDraft = { edits: new Map(), plan: 1, run: "run-1", unticked: new Set() };
  const once = withChangesUnticked(empty, moved(0));
  expect([...once.unticked]).toEqual([0]);
  const ticked = { ...once, unticked: new Set<number>() };
  expect(withChangesUnticked(ticked, moved(2))).toBe(ticked);
});

test("a row that closes, deletes or removes something is told apart from one that adds", () => {
  const removes = (planned: GoingPlanRow) =>
    rowRemoves(planned, rowChanges(planned, undefined, new Map()));
  const labels = (now: string[], next: string[]) =>
    row(0, {
      arguments: { issue: "DEMO-1", labels: next },
      fields: ["labels"],
      item: "DEMO-1",
      now: { labels: now },
    });
  expect(removes(labels(["board", "a11y"], ["board"]))).toBe(true);
  expect(removes(labels(["board"], ["board", "a11y"]))).toBe(false);
  expect(removes(update(0, "DEMO-1", { status: "done" }))).toBe(true);
  expect(removes(update(0, "DEMO-1", { status: "todo" }))).toBe(false);
  expect(
    removes(
      row(0, {
        arguments: { issue: "DEMO-1", parent: "" },
        fields: ["parent"],
        now: { parent: "DEMO-9" },
      })
    )
  ).toBe(true);
  expect(
    removes(row(0, { arguments: { issue: "DEMO-1", release: true }, tool: "dispatch_claim" }))
  ).toBe(true);
  expect(removes(row(0, { arguments: { issue: "DEMO-1" }, tool: "dispatch_claim" }))).toBe(false);
  expect(
    removes(row(0, { arguments: { priority: "p-1" }, tool: "dispatch_delete_priority" }))
  ).toBe(true);
  expect(removes(newIssue(0, "North half"))).toBe(false);
});

// A project's default repository is one tool, dispatch_set_default_repository, whose repo null
// clears it. Its row reads no field, so
// the row says what the press writes: the repository it sets, or that it clears the default,
// which is marked as taking something out.
test("a default repository row names the repository it sets, and a clear says so and is marked", () => {
  const setting = (repo: string | null) =>
    row(0, {
      arguments: { project: "CORE", repo },
      class: "setting",
      tool: "dispatch_set_default_repository",
    });
  const removes = (planned: GoingPlanRow) =>
    rowRemoves(planned, rowChanges(planned, undefined, new Map()));
  expect(rowLabel(setting("acme/infra"))).toBe("Set the default repository of CORE to acme/infra");
  expect(removes(setting("acme/infra"))).toBe(false);
  expect(rowLabel(setting(null))).toBe("Clear the default repository of CORE");
  expect(removes(setting(null))).toBe(true);
});

// A project's Legion controller is set by its daemon alone, so a person's row of
// dispatch_set_project_controller clears it (session null): the row says so and is marked as
// taking something out.
test("a Legion controller row that clears the controller says so and is marked", () => {
  const controller = (session: string | null) =>
    row(0, {
      arguments: { project: "CORE", session },
      class: "setting",
      tool: "dispatch_set_project_controller",
    });
  const removes = (planned: GoingPlanRow) =>
    rowRemoves(planned, rowChanges(planned, undefined, new Map()));
  expect(rowLabel(controller(null))).toBe("Clear the Legion controller of CORE");
  expect(removes(controller(null))).toBe(true);
  expect(removes(controller("session-1"))).toBe(false);
});

// A row that adds labels (labels_add) shows the labels now with those it adds, the
// added one marked, nothing taken out; a row that takes values out names each of them.
test("a row that adds labels keeps the issue's others and shows them, and nothing as removed", () => {
  const adds = (now: string[], added: string[]) =>
    row(0, {
      arguments: { issue: "DEMO-10", labels_add: added, priority: 2 },
      fields: ["labels", "priority"],
      item: "DEMO-10",
      now: { labels: now, priority: null },
    });
  const [labels] = rowChanges(adds(["board"], ["accessibility"]), undefined, new Map());
  expect(labels).toEqual({
    edit: "labels",
    edited: false,
    field: "labels",
    namesNewIssue: false,
    next: ["board", "accessibility"],
    now: ["board"],
  });
  expect(valueWords("labels", labels?.now)).toBe("board");
  expect(valueWords("labels", labels?.next)).toBe("board, accessibility");
  expect(labelMarks(labels?.now, labels?.next)).toEqual([
    { label: "board", mark: "kept" },
    { label: "accessibility", mark: "added" },
  ]);
  const planned = adds(["board", "API"], [" api ", "ui"]);
  const changes = rowChanges(planned, undefined, new Map());
  // A label the issue holds in another case is one it holds, and is not added twice.
  expect(changes[0]?.next).toEqual(["board", "API", "ui"]);
  expect(rowRemoves(planned, changes)).toBe(false);
  // The person's edit of the labels is the whole set they chose, which may take one out.
  const edited = rowChanges(planned, { labels: ["board", "ui"] }, new Map());
  expect(edited[0]).toMatchObject({ edited: true, next: ["board", "ui"] });
  expect(removalWords(edited)).toBe("Removes API");
});

test("a row that takes values out names each of them, and a close or a delete says no more than its words", () => {
  const words = (planned: GoingPlanRow) => removalWords(rowChanges(planned, undefined, new Map()));
  const labels = (now: string[], next: string[], extra: Record<string, unknown> = {}) =>
    row(0, {
      arguments: { issue: "DEMO-1", labels: next, ...extra },
      fields: ["labels", ...Object.keys(extra)],
      item: "DEMO-1",
      now: { labels: now },
    });
  expect(words(labels(["board", "a11y"], ["accessibility"]))).toBe("Removes board and a11y");
  expect(words(labels(["board"], ["accessibility"]))).toBe("Removes board");
  expect(words(labels(["board", "api", "ui"], []))).toBe("Removes board, api and ui");
  // A close alone says nothing under its red mark: "Status: Triage → Done" says it.
  expect(words(update(0, "DEMO-1", { status: "done" }))).toBe("");
  expect(words(labels(["board"], [], { status: "done" }))).toBe("Closes, and removes board");
  expect(
    words(
      row(0, {
        arguments: { blocked_by: ["DEMO-3"], issue: "DEMO-1" },
        fields: ["blocked_by"],
        now: { blocked_by: ["DEMO-3", "DEMO-4"] },
        tool: "dispatch_issue_blocker_remove",
      })
    )
  ).toBe("Removes DEMO-3");
  expect(
    words(
      row(0, {
        arguments: { issue: "DEMO-1", parent: "" },
        fields: ["parent"],
        now: { parent: "DEMO-9" },
      })
    )
  ).toBe("Removes DEMO-9");
  // A delete's own words say what it removes, and its red mark marks it: no bare "Removes"
  // stands under them.
  expect(words(row(0, { arguments: { priority: "p-1" }, tool: "dispatch_delete_priority" }))).toBe(
    ""
  );
});

// A blocker add or remove names only the keys it changes, and keeps every other link: its row
// shows the keys the issue is blocked by now and once it runs, so only a remove takes one out.
test("a blocker row shows the issue's links once it runs, and only a remove takes one out", () => {
  const blockers = (tool: string, named: string[], now: string[]) =>
    row(0, {
      arguments: { blocked_by: named, issue: "DEMO-1" },
      fields: ["blocked_by"],
      issue: "DEMO-1",
      item: "DEMO-1",
      now: { blocked_by: now },
      tool,
    });
  const newIssues = new Map([[0, "North half"]]);
  // An add keeps the keys the issue holds, adds each it does not once, and may name a new issue.
  const add = blockers(
    "dispatch_issue_blocker_add",
    ["DEMO-4", "DEMO-5", "DEMO-5", "$0"],
    ["DEMO-3", "DEMO-4"]
  );
  const added = rowChanges(add, undefined, newIssues);
  expect(added).toEqual([
    {
      edit: undefined,
      edited: false,
      field: "blocked_by",
      namesNewIssue: true,
      next: ["DEMO-3", "DEMO-4", "DEMO-5", "$0"],
      now: ["DEMO-3", "DEMO-4"],
    },
  ]);
  expect(valueWords("blocked_by", added[0]?.next, newIssues)).toBe(
    "DEMO-3, DEMO-4, DEMO-5, North half (new)"
  );
  expect(rowRemoves(add, added)).toBe(false);
  // A remove keeps every key it does not name; a key the issue does not hold changes nothing.
  const remove = blockers(
    "dispatch_issue_blocker_remove",
    ["DEMO-3", "DEMO-9"],
    ["DEMO-3", "DEMO-4"]
  );
  const removed = rowChanges(remove, undefined, newIssues);
  expect(removed[0]).toMatchObject({
    namesNewIssue: false,
    next: ["DEMO-4"],
    now: ["DEMO-3", "DEMO-4"],
  });
  expect(rowRemoves(remove, removed)).toBe(true);
  expect(removalWords(removed)).toBe("Removes DEMO-3");
  // Each is a change of its issue, which the card's title names by its key.
  expect(rowKind(add)).toBe("change");
  expect(rowKind(remove)).toBe("change");
  expect(planTitle([add, remove])).toBe("Change DEMO-1");
  expect(changeLabel("dispatch_issue_blocker_add", { issue: "DEMO-1" })).toBe(
    "Add blocked-by links to DEMO-1"
  );
  expect(changeLabel("dispatch_issue_blocker_remove", { issue: "DEMO-1" })).toBe(
    "Remove blocked-by links from DEMO-1"
  );
});

test("Auto-review says why each row waits, in words, and that a row it let through ran", () => {
  const auto = { ...plan, mode: "auto_review" as const };
  const reasons: Record<string, string> = {
    ask_answer: "Waits for you: it answers a question in your name",
    broadcast: "Waits for you: it sends a message to several agent sessions",
    claimed_by_session: "Waits for you: an agent session holds this issue's claim",
    decision: "Waits for you: it keeps a decision in your name",
    delivers_to_session: "Waits for you: Dispatch hands this change to an agent session at once",
    message: "Waits for you: it sends a message",
    result: "Waits for you: it records a check result in your name",
    review: "Waits for you: it gives a review in your name",
    setting: "Waits for you: it changes a setting of Dispatch",
  };
  for (const [reason, words] of Object.entries(reasons)) {
    expect(reviewWords(auto, row(0, { waits: [reason] }))).toBe(words);
  }
  expect(reviewWords(auto, row(0, { waits: ["claimed_by_session", "delivers_to_session"] }))).toBe(
    "Waits for you: an agent session holds this issue's claim; Dispatch hands this change to an agent session at once"
  );
  expect(reviewWords(auto, row(0, { class: "text" }))).toBe(
    "Waits for you: it changes text, which Auto-review never runs"
  );
  // A stop of an agent session's turn waits in Ask and in Auto-review (going_modes.go), and its
  // class has words of its own.
  expect(reviewWords(auto, row(0, { class: "stop", tool: "dispatch_stop_agent_turn" }))).toBe(
    "Waits for you: it stops an agent session's turn, which Auto-review never runs"
  );
  expect(reviewWords(auto, row(0, { class: "field" }))).toBe(
    "Waits for you: your words did not ask for this change"
  );
  // A reason this build has no words for shows none of its token.
  expect(reviewWords(auto, row(0, { waits: ["new_reason"] }))).toBe(
    "Waits for you: your words did not ask for this change"
  );
  expect(reviewWords(auto, row(0, { state: "done" }))).toBe("Ran · passed review");
  // In Ask every row waits, and no reason shows.
  expect(reviewWords(plan, row(0, { waits: ["claimed_by_session"] }))).toBeUndefined();
  expect(reviewWords({ ...auto, state: "done" }, row(0, { state: "done" }))).toBeUndefined();
});

test("a change is named as its step is, as an order, a new issue by its title, a document by its name", () => {
  expect(changeLabel("dispatch_issue_update", { issue: "DEMO-3" })).toBe("Update DEMO-3");
  expect(changeLabel("dispatch_claim", { issue: "DEMO-3" })).toBe("Change the claim on DEMO-3");
  expect(changeLabel("dispatch_message", { body: "Hi", issue: "DEMO-1" })).toBe(
    "Send a message to DEMO-1"
  );
  expect(changeLabel("dispatch_issue", { project: "DEMO", title: "North half" })).toBe(
    "File North half"
  );
  expect(changeLabel("dispatch_issue_update", { issue: "$0" }, new Map([[0, "North half"]]))).toBe(
    "Update North half (new)"
  );
  expect(changeLabel("dispatch_no_such_tool", {})).toBe("Make a change");
  expect(
    rowLabel(
      row(0, {
        arguments: { artifact: "spec", issue: "DEMO-1", ops: [], summary: "" },
        tool: "dispatch_doc_edit",
      })
    )
  ).toBe("Edit the text of spec");
});

// An Undo line carries its tool and its item alone, and a label filled from those two dropped a
// setting's project and said a value its write never set: "Set the default repository of to
// none" for a row that set acme/infra. The line is named by the row of the plan it undid, whose
// arguments fill every argument the label names; without that row it is named by its item where
// the item is all the label needs, and as a change to its item otherwise.
test("an Undo line is named by its plan row's arguments, and without its row only where its item fills the label", () => {
  const repository = row(0, {
    arguments: { project: "CORE", repo: "acme/infra" },
    class: "setting",
    item: "CORE",
    tool: "dispatch_set_default_repository",
  });
  const assignee = row(1, {
    arguments: { assignee: "bob@example.com", project: "CORE" },
    class: "setting",
    item: "CORE",
    tool: "dispatch_set_default_assignee",
  });
  expect(undoLineLabel({ item: "CORE", tool: "dispatch_set_default_repository" }, repository)).toBe(
    "Set the default repository of CORE to acme/infra"
  );
  expect(undoLineLabel({ item: "CORE", tool: "dispatch_set_default_assignee" }, assignee)).toBe(
    "Set the default assignee of CORE to bob@example.com"
  );
  // A new issue's row names it by its title, as the plan's card did.
  expect(undoLineLabel({ item: "DEMO-9", tool: "dispatch_issue" }, newIssue(2, "North half"))).toBe(
    "File North half"
  );

  // With no row at hand, a label the item fills reads as before.
  expect(undoLineLabel({ item: "DEMO-9", tool: "dispatch_issue" }, undefined)).toBe("File DEMO-9");
  expect(undoLineLabel({ item: "DEMO-1", tool: "dispatch_message" }, undefined)).toBe(
    "Send a message to DEMO-1"
  );
  // One that needs an argument the line does not carry is written with no gap and no value.
  expect(undoLineLabel({ item: "CORE", tool: "dispatch_set_default_repository" }, undefined)).toBe(
    "A change to CORE"
  );
  expect(undoLineLabel({ item: "", tool: "dispatch_set_default_assignee" }, undefined)).toBe(
    "A change"
  );

  // The row is the one of the line's own plan and number.
  const ran: GoingPlanAnswer = { ...plan, plan: 2, rows: [repository, assignee], state: "done" };
  expect(undoLineRow({ plan: 2, row: 1 }, ran)).toBe(assignee);
  expect(undoLineRow({ plan: 1, row: 1 }, ran)).toBeUndefined();
  expect(undoLineRow({ plan: 2, row: 7 }, ran)).toBeUndefined();
  expect(undoLineRow({ plan: 2, row: 1 }, undefined)).toBeUndefined();
});

test("each kind of row is told apart", () => {
  expect(rowKind(newIssue(0, "North half"))).toBe("new_issue");
  expect(rowKind(update(0, "DEMO-1", { priority: 1 }))).toBe("change");
  expect(rowKind(message(0))).toBe("message");
  expect(rowKind(row(0, { arguments: { delivery: "aside" }, tool: "dispatch_broadcast" }))).toBe(
    "message"
  );
  expect(
    rowKind(row(0, { arguments: { quote: "a", replace_with: "b" }, tool: "dispatch_suggest" }))
  ).toBe("document");
  expect(rowKind(row(0, { tool: "dispatch_claim" }))).toBe("claim");
  expect(rowKind(row(0, { tool: "dispatch_resolve_ask" }))).toBe("other");
});

// The line over the pinned Approve names each row under it that cannot be undone by its kind:
// a message, a post's deletion; two or more of one kind counted.
test("rows that cannot be undone are named by their kind, and counted where one kind comes twice", () => {
  const removeComment = post(1, "dispatch_delete_comment");
  expect(irreversibleWords([message(0)])).toBe("a message");
  expect(irreversibleWords([message(0), removeComment])).toBe("a message and a comment's deletion");
  expect(
    irreversibleWords([message(0), removeComment, message(2), post(3, "dispatch_delete_message")])
  ).toBe("2 messages, a comment's deletion and a message's deletion");
  // A change Undo takes back, and an edit of a post, are none of them.
  expect(
    irreversibleWords([
      update(0, "DEMO-1", { priority: 1 }),
      post(1, "dispatch_edit_comment", { body: "x" }),
    ])
  ).toBe("");
});

// A document row names what it does from its own data, never from its tool's label:
// an issue's spec is "the spec", and the issue it is of follows the words, for the row's chip.
test("a document row is named from its own data: the document, then the issue it is of", () => {
  const suggest = { quote: "a", replace_with: "b" };
  expect(
    documentNaming(
      row(0, {
        arguments: { artifact: "spec", issue: "DEMO-5", ...suggest },
        issue: "DEMO-5",
        tool: "dispatch_suggest",
      })
    )
  ).toEqual({ issue: "DEMO-5", words: "Suggest a change to the spec of" });
  expect(
    documentNaming(
      row(0, {
        arguments: { artifact: "notes.md", issue: "DEMO-5", ops: [] },
        tool: "dispatch_doc_edit",
      })
    )
  ).toEqual({ issue: "DEMO-5", words: "Edit the text of notes.md of" });
  // A reference names the document where no name does.
  expect(
    documentNaming(
      row(0, {
        arguments: { ops: [], ref: "dispatch://DEMO-5/spec#b-x" },
        issue: "DEMO-5",
        tool: "dispatch_doc_edit",
      })
    )
  ).toEqual({ issue: "DEMO-5", words: "Edit the text of the spec of" });
  expect(
    documentNaming(
      row(0, {
        arguments: { content: "x", issue: "DEMO-16", name: "design.md" },
        tool: "dispatch_artifact",
      })
    )
  ).toEqual({ issue: "DEMO-16", words: "Upload design.md to" });
  // A project's document is of no issue: its words end with the project, or with its name.
  expect(
    documentNaming(
      row(0, {
        arguments: { content: "x", name: "design.md", project: "DEMO" },
        tool: "dispatch_artifact",
      })
    )
  ).toEqual({ issue: "", words: "Upload design.md to DEMO" });
  expect(
    documentNaming(
      row(0, { arguments: { artifact: "notes.md", ...suggest }, tool: "dispatch_suggest" })
    )
  ).toEqual({ issue: "", words: "Suggest a change to notes.md" });
});

// An edit and a delete of a comment or an issue message are one kind of row, the post's, named by
// what the row does and the issue the post is on, as its arguments name the post by an id alone;
// the card's title takes its verb from the tool's label. An edit changes the one field body, from
// the body the plan read; a delete changes no field.
test("a row that edits or deletes a comment or an issue message is a post row, named by its verb and its issue", () => {
  const edit = post(0, "dispatch_edit_comment", { body: "The window is 72 hours." });
  const remove = post(1, "dispatch_delete_message");
  expect(rowKind(edit)).toBe("post");
  expect(rowKind(remove)).toBe("post");
  expect(rowLabel(edit)).toBe("Edit the comment on DEMO-15");
  expect(rowLabel(remove)).toBe("Delete the message on DEMO-15");
  // A comment on a project's document is on no issue.
  expect(rowLabel({ ...edit, issue: "" })).toBe("Edit the comment");
  expect(planTitle([edit, remove])).toBe("Edit 1 comment and delete 1 message");
  expect(
    planTitle([edit, post(1, "dispatch_edit_comment"), post(2, "dispatch_delete_comment")])
  ).toBe("Edit 2 comments and delete 1");
  // An edit of a document and an edit of a comment are two parts of the title, each its noun.
  expect(
    planTitle([row(0, { arguments: { ops: [], ref: "spec" }, tool: "dispatch_doc_edit" }), edit])
  ).toBe("Edit 1 document and edit 1 comment");
  expect(rowChanges(edit, undefined, new Map())).toEqual([
    {
      edit: "text",
      edited: false,
      field: "body",
      namesNewIssue: false,
      next: "The window is 72 hours.",
      now: "The window is 24 hours.",
    },
  ]);
  expect(rowChanges(remove, undefined, new Map())).toEqual([]);
  // A post deleted since the plan read it has no body now, whatever its read held.
  expect(
    rowChanges({ ...edit, deleted: true }, undefined, new Map()).map((change) => change.now)
  ).toEqual([undefined]);
});

// Dispatch refuses an approval that ticks a row whose post was deleted since the plan read it
// (409 POST_DELETED): nothing edits or deletes a deleted post. So the draft never ticks it, nor a
// row that needs it, and Approve counts neither.
test("a row whose post was deleted since is never ticked, nor a row that needs it", () => {
  const gone = {
    ...post(0, "dispatch_edit_comment", { body: "The window is 72 hours." }),
    deleted: true,
  };
  const needing = { ...update(1, "DEMO-15", { priority: 1 }), needs: [0] };
  const other = update(2, "DEMO-16", { priority: 2 });
  const shown: GoingPlanAnswer = { ...plan, rows: [gone, needing, other] };
  const draft: PlanDraft = { edits: new Map(), plan: 1, run: "run-1", unticked: new Set() };
  expect(tickedCount(shown, draft)).toBe(1);
  expect(approvalOf(shown, draft).rows).toEqual([
    { row: 0, tick: false },
    { row: 1, tick: false },
    { row: 2, tick: true },
  ]);
  // The same rows with the post standing are all ticked.
  const standing: GoingPlanAnswer = {
    ...shown,
    rows: [{ ...gone, deleted: false }, needing, other],
  };
  expect(tickedCount(standing, draft)).toBe(3);
});

test("a new issue's spec shows as its first two or three sentences, in plain words", () => {
  expect(
    specSentences(
      "# The dome\n\nThe dome splits in **two**. Each half turns alone.\n\n- The motor stays.\n- Nothing else moves."
    )
  ).toBe("The dome splits in two. Each half turns alone. The motor stays.");
  const long = `${"A".repeat(200)}. ${"B".repeat(150)}. Short.`;
  expect(specSentences(long)).toBe(`${"A".repeat(200)}.`);
});

// The preview of a long edit of a post's body: two or three of its sentences, its
// lines run together, with the words the edit takes out and puts in marked, so the person reads
// what changes without opening the diff. A change of several words reads as one run out and one
// in. A change past the body's first sentences shows from the sentence that holds it, led by
// "…", and a sentence too long for the preview shows from a few words before the change.
test("a long edit's preview marks the words it takes out and puts in, in the sentences that hold them", () => {
  const rails =
    "Wipe its rails with a dry cloth after each night of use.\n\nTighten the four bolts at both ends of the track once a month, and replace the felt strip when it frays.";
  expect(editPreview(rails, rails.replace("once a month", "every two weeks"))).toEqual([
    {
      kind: "same",
      value:
        "Wipe its rails with a dry cloth after each night of use. Tighten the four bolts at both ends of the track ",
    },
    { kind: "removed", value: "once a month" },
    { kind: "added", value: "every two weeks" },
    { kind: "same", value: ", and replace the felt strip when it frays." },
  ]);

  const dome =
    "The dome turns by hand. Its crank sits by the door. Its rails need oil. The shutter opens at dusk. It shuts at dawn. Nothing else moves. It stays that way.";
  expect(editPreview(dome, dome.replace("at dusk", "at noon"))).toEqual([
    { kind: "same", value: "…" },
    { kind: "same", value: "The shutter opens at " },
    { kind: "removed", value: "dusk" },
    { kind: "added", value: "noon" },
    { kind: "same", value: ". It shuts at dawn. Nothing else moves." },
    { kind: "same", value: "…" },
  ]);

  const unbroken = Array.from({ length: 90 }, (_, index) => `w${index}`).join(" ");
  const cut = editPreview(unbroken, unbroken.replace("w70", "x70"));
  expect(cut.filter((part) => part.kind !== "same")).toEqual([
    { kind: "removed", value: "w70" },
    { kind: "added", value: "x70" },
  ]);
  expect(cut[0]).toEqual({ kind: "same", value: "…" });
  expect(cut[1]?.value).toMatch(/^w\d+ /u);
  expect(cut.at(-1)).toEqual({ kind: "same", value: "…" });
});

// A long edit's preview reads as plain words, as a new issue's spec does (`specSentences`): a
// link reads as its words, a heading keeps its words without its `#` marks, since an edit can
// change a heading, and emphasis, code and list marks are left out; the words the edit takes out
// and puts in are marked in them. An edit of the marks alone - only a link's address - leaves the
// plain words the same, and its preview marks the changed words of the body as written, so it
// never reads as no change.
test("a long edit's preview reads the body's Markdown as plain words, and an edit of a link's address alone still marks a change", () => {
  const rails =
    "## The rails\n\nWipe them with a **dry** cloth and `oil`.\n\n- Tighten the bolts of [the track](dispatch://DEMO-7) once a month.";
  expect(editPreview(rails, rails.replace("once a month", "every two weeks"))).toEqual([
    {
      kind: "same",
      value: "The rails Wipe them with a dry cloth and oil. Tighten the bolts of the track ",
    },
    { kind: "removed", value: "once a month" },
    { kind: "added", value: "every two weeks" },
    { kind: "same", value: "." },
  ]);

  const dome = "# The dome\n\nIt turns by hand.";
  expect(editPreview(dome, dome.replace("dome", "roof"))).toEqual([
    { kind: "same", value: "The " },
    { kind: "removed", value: "dome" },
    { kind: "added", value: "roof" },
    { kind: "same", value: " It turns by hand." },
  ]);

  const moved = editPreview(rails, rails.replace("DEMO-7", "DEMO-8"));
  expect(moved.filter((part) => part.kind !== "same")).toEqual([
    { kind: "removed", value: "7" },
    { kind: "added", value: "8" },
  ]);
});

test("a row whose item changed after the plan showed is unticked once for each change, with what needs it", () => {
  const changed = (title: string): GoingPlanAnswer => ({
    ...plan,
    rows: [
      row(0, {
        arguments: { issue: "DEMO-1", title: "Dome" },
        changed: true,
        fields: ["title"],
        now: { title },
      }),
      row(1, { arguments: { issue: "DEMO-2", status: "todo" }, needs: [0] }),
    ],
  });
  const empty: PlanDraft = { edits: new Map(), plan: 1, run: "run-1", unticked: new Set() };
  const once = withChangesUnticked(empty, changed("Bob's dome"));
  expect([...once.unticked]).toEqual([0, 1]);
  // The person ticks it again, and the same change does not untick it twice.
  const ticked = { ...once, unticked: new Set<number>() };
  expect(withChangesUnticked(ticked, changed("Bob's dome"))).toBe(ticked);
  // Another change of the item unticks it again.
  expect([...withChangesUnticked(ticked, changed("Carol's dome")).unticked]).toEqual([0, 1]);
});

// After approval (design v2, state 7): the card's title follows its rows, each row says how it
// stands in words, and Undo's answer is said per change, a kept value named as data.
function undoLine(extra: Partial<GoingUndoLine>): GoingUndoLine {
  return {
    fields: [],
    item: "DEMO-1",
    outcome: { code: "", message: "written back", ok: true, status: 200 },
    plan: 1,
    row: 0,
    tool: "dispatch_issue_update",
    undo: "write_back",
    ...extra,
  };
}

/** A plan in `state` whose rows, one per issue, stand in `states`. */
function sentPlan(
  state: GoingPlanAnswer["state"],
  states: readonly GoingPlanRow["state"][]
): GoingPlanAnswer {
  return {
    ...plan,
    rows: states.map((stands, number) => ({
      ...update(number, `DEMO-${number}`, { priority: 1 }),
      state: stands,
    })),
    state,
  };
}

test("the card's title says Applying 1 of 3 while its rows run, then Applied with the time it ended", () => {
  expect(
    cardTitle(sentPlan("running", ["running", "approved", "approved"]), undefined, undefined)
  ).toBe("Applying 1 of 3…");
  expect(
    cardTitle(
      sentPlan("running", ["done", "running", "approved", "unticked"]),
      undefined,
      undefined
    )
  ).toBe("Applying 2 of 3…");
  const at = Date.parse("2026-11-22T16:42:00Z");
  expect(cardTitle(sentPlan("done", ["done", "done", "done"]), undefined, at)).toBe(
    `Applied 3 changes · ${clockWords(at)}`
  );
  expect(cardTitle(sentPlan("done", ["done", "failed", "skipped"]), undefined, undefined)).toBe(
    "Applied 1 of 3 changes"
  );
  expect(cardTitle(sentPlan("done", ["unticked"]), undefined, undefined)).toBe("Nothing applied");
  expect(cardTitle(sentPlan("rejected", ["waiting"]), undefined, undefined)).toBe(
    "Discarded · nothing ran"
  );
  // While it waits, the title is the sentence its rows make.
  expect(cardTitle(sentPlan("waiting", ["waiting"]), undefined, undefined)).toBe("Change DEMO-0");
});

test("after Undo the title counts the changes reverted, never a message", () => {
  const lines = [
    undoLine({ row: 0 }),
    undoLine({ row: 1 }),
    undoLine({ row: 2, tool: "dispatch_message", undo: "not_undone" }),
  ];
  expect(undoneTitle(lines)).toBe("Undone · 2 changes reverted");
  expect(cardTitle({ ...plan, state: "done" }, lines, Date.now())).toBe(
    "Undone · 2 changes reverted"
  );
  expect(
    undoneTitle([
      undoLine({ row: 0 }),
      undoLine({
        outcome: { code: "GOING_UNDO_CHANGED", message: "kept", ok: false, status: 409 },
      }),
    ])
  ).toBe("Undone · 1 of 2 changes reverted");
  expect(undoneTitle([])).toBe("Undone · nothing to revert");
});

// A run whose Undo this page holds no answer of says when Dispatch's undo of it landed: wholly
// where none of its changes stays, and in part where one does, whether Undo can still take it
// back or leaves it standing. `undone_at` is the newest undo of any one change.
test("a run Dispatch says was undone reads Undone at that time, or Partly undone where a change stays", () => {
  const at = Date.parse("2026-11-18T11:35:00Z");
  const ran = sentPlan("done", ["done", "done"]);
  expect(cardTitle(ran, undefined, undefined, { at, stays: 0 })).toBe(`Undone · ${clockWords(at)}`);
  expect(cardTitle(ran, undefined, undefined, { at, stays: 1 })).toBe(
    `Partly undone · ${clockWords(at)}`
  );
  // What this page's Undo answered says more, and is said instead.
  expect(cardTitle(ran, [undoLine({ row: 0 })], undefined, { at, stays: 1 })).toBe(
    "Undone · 1 change reverted"
  );
});

// What Undo did and can still do is what Dispatch's record of the run counts, never a count of
// the plan's rows: a row that ran can be a setting Undo
// leaves as it is, or a change whose undo is refused for good.
test("what Undo took back, can still take back and leaves is read off the run's record", () => {
  const at = "2026-11-18T11:35:00Z";
  // Never undone: an issue updated and a default repository set. Undo takes back one.
  expect(undoRecord({ standing_count: 1, undoable_count: 1, undone_at: null })).toEqual({
    at: undefined,
    stays: 2,
    undoable: 1,
  });
  // Undone, with the setting left standing: one change stays, and Undo has nothing left.
  expect(undoRecord({ standing_count: 1, undoable_count: 0, undone_at: at })).toEqual({
    at: Date.parse(at),
    stays: 1,
    undoable: 0,
  });
  // A time that does not read is no undo.
  expect(
    undoRecord({ standing_count: 0, undoable_count: 0, undone_at: "soon" }).at
  ).toBeUndefined();

  expect(undoneStateWords(0)).toBe("Undone");
  expect(undoneStateWords(1)).toBe("Partly undone · 1 change stays");
  expect(undoneStateWords(3)).toBe("Partly undone · 3 changes stay");
  expect(undoButtonWords(1)).toBe("Undo 1 change");
  expect(undoButtonWords(2)).toBe("Undo 2 changes");
});

// The line the steps fold into is the run's work: it says what the run
// applied, and an Undo since changes nothing of it.
test("the fold line says what the run's plan applied, counting every row that ran", () => {
  const ran: GoingPlanAnswer = {
    ...sentPlan("done", ["done", "done"]),
    rows: [...(sentPlan("done", ["done", "done"]).rows ?? []), { ...message(2), state: "done" }],
  };
  expect(appliedWords(ran)).toBe("applied 3 changes");
  expect(appliedWords(sentPlan("done", ["done", "failed"]))).toBe("applied 1 change");
  expect(appliedWords(sentPlan("done", ["failed"]))).toBeUndefined();
  expect(appliedWords(sentPlan("running", ["done", "running"]))).toBeUndefined();
});

// Whom a message on an issue reaches: the session its route names or that holds the
// role it names, the session that holds its claim and the sessions that follow it, each once;
// the role by its name where no session is known to hold it; and the followers only where the
// page read them.
test("a message on an issue reaches its route, its claimant and its followers, each once", () => {
  const at = "2026-11-18T11:35:00Z";
  expect(messageReach(undefined, ["s-1"])).toEqual({
    followersKnown: false,
    role: undefined,
    sessions: [],
  });
  expect(
    messageReach(
      {
        claim: { actor: { id: "s-2", kind: "session" }, at },
        route: "session:s-1",
        route_holder: "s-1",
      },
      ["s-2", "s-3"]
    )
  ).toEqual({ followersKnown: true, role: undefined, sessions: ["s-1", "s-2", "s-3"] });
  // A role nobody is known to hold is named; its holder, where the issue's read names one, is
  // the session.
  expect(messageReach({ claim: null, route: "role:planner", route_holder: null }, [])).toEqual({
    followersKnown: true,
    role: "planner",
    sessions: [],
  });
  expect(
    messageReach({ claim: null, route: "role:planner", route_holder: "s-9" }, undefined)
  ).toEqual({ followersKnown: false, role: undefined, sessions: ["s-9"] });
  // A person's claim is no session.
  expect(
    messageReach(
      { claim: { actor: { id: "bob", kind: "user" }, at }, route: null, route_holder: null },
      []
    )
  ).toEqual({ followersKnown: true, role: undefined, sessions: [] });
});

test("a row that no longer waits says how it stands: a message's result, a failure, a row not run", () => {
  const sent = (delivery: "sent" | "queued" | "refused", words: string): GoingPlanRow => ({
    ...message(0),
    result: { code: "", delivery, message: words, status: delivery === "refused" ? 409 : 201 },
    state: delivery === "refused" ? "failed" : "done",
  });
  expect(rowOutcome(sent("sent", ""))).toEqual({ failed: false, text: "Sent" });
  expect(rowOutcome(sent("queued", ""))).toEqual({
    failed: false,
    text: "Queued: Dispatch delivers it when the session can take it",
  });
  expect(rowOutcome(sent("refused", "the session is gone"))).toEqual({
    failed: true,
    text: "Refused: the session is gone",
  });
  expect(
    rowOutcome({
      ...update(1, "DEMO-1", { priority: 1 }),
      result: { code: "FORBIDDEN", delivery: null, message: "you have no access", status: 403 },
      state: "failed",
    })
  ).toEqual({ failed: true, text: "you have no access" });
  expect(rowOutcome({ ...update(2, "DEMO-2", { priority: 1 }), state: "skipped" })).toEqual({
    failed: false,
    text: "Not run: it needs the change above",
  });
  expect(rowOutcome({ ...update(3, "DEMO-3", { priority: 1 }), state: "unticked" })?.text).toBe(
    "Not run: you left it unticked"
  );
  for (const state of ["approved", "running", "done", "waiting"] as const) {
    expect(rowOutcome({ ...update(4, "DEMO-4", { priority: 1 }), state })).toBeUndefined();
  }
});

// R6: nothing restores a deleted post, so a delete that ran reads
// "Deleted, not undone", and so does its line once its run's Undo answered; a message stays "Sent,
// not undone".
test("a delete of a post that ran, and its Undo line, read Deleted, not undone", () => {
  const deleted = { ...post(0, "dispatch_delete_comment"), state: "done" as const };
  expect(rowOutcome(deleted)).toEqual({ failed: false, text: "Deleted, not undone" });
  expect(rowOutcome({ ...post(1, "dispatch_delete_message"), state: "done" })?.text).toBe(
    "Deleted, not undone"
  );
  // An edit that ran says nothing past its check, as any change of a field does.
  expect(rowOutcome({ ...post(2, "dispatch_edit_comment"), state: "done" })).toBeUndefined();
  expect(rowOutcome({ ...deleted, state: "unticked" })?.text).toBe("Not run: you left it unticked");
  for (const tool of ["dispatch_delete_comment", "dispatch_delete_message"]) {
    expect(undoWords(undoLine({ tool, undo: "not_undone" }))).toBe("Deleted, not undone");
  }
  expect(undoWords(undoLine({ tool: "dispatch_message", undo: "not_undone" }))).toBe(
    "Sent, not undone"
  );
  // A delete is never reverted, so the Undo's title counts it in neither.
  expect(
    undoneTitle([
      undoLine({ row: 0, tool: "dispatch_delete_comment", undo: "not_undone" }),
      undoLine({ row: 1 }),
    ])
  ).toBe("Undone · 1 change reverted");
});

/** A record of a deploy of acme/widgets' worker at a commit of d's, with `args`, as the plan reads
 *  it beside the program's current deploy, at a commit of c's with no URL
 *  (going_observe.go `deployRecorded`). */
function deploy(number: number, args: Record<string, unknown> = {}): GoingPlanRow {
  return row(number, {
    arguments: { commit: "d".repeat(40), program: "worker", repo: "acme/widgets", ...args },
    class: "result",
    fields: ["commit", "url"],
    now: { commit: "c".repeat(40), url: "" },
    tool: "dispatch_deploy",
    waits: ["result"],
  });
}

// dispatch_deploy: a record of a deploy is a row of the plan that names
// the repository and the program, and shows the commit and, where the call names one, the URL it
// records beside the program's current deploy; it waits in Auto-review as the person's own record,
// and once it ran, and in its Undo line, it reads "Recorded, not undone", as R6 names a message
// "Sent, not undone": no route removes a deploy's record.
test("a record of a deploy shows what it records, and reads Recorded, not undone once it ran and in its Undo line", () => {
  const reads = (planned: GoingPlanRow) => [
    rowLabel(planned),
    ...rowChanges(planned, undefined, new Map()).map(
      (change) =>
        `${fieldWords(change.field)}: ${valueWords(change.field, change.now)} → ${valueWords(change.field, change.next)}`
    ),
  ];
  const linked = deploy(0, { url: "https://worker.example.com" });
  expect([reads(linked), reads(deploy(1))]).toEqual([
    [
      "Record the deploy of worker in acme/widgets",
      `Commit: ${"c".repeat(40)} → ${"d".repeat(40)}`,
      "URL: None → https://worker.example.com",
    ],
    [
      "Record the deploy of worker in acme/widgets",
      `Commit: ${"c".repeat(40)} → ${"d".repeat(40)}`,
    ],
  ]);
  expect(reviewWords({ ...plan, mode: "auto_review" }, linked)).toBe(
    "Waits for you: it records a deploy in your name"
  );
  expect(rowOutcome({ ...linked, state: "done" })).toEqual({
    failed: false,
    text: "Recorded, not undone",
  });
  expect(rowOutcome({ ...linked, state: "running" })).toBeUndefined();
  expect(undoWords(undoLine({ tool: "dispatch_deploy", undo: "not_undone" }))).toBe(
    "Recorded, not undone"
  );
  // A message stays sent, not undone, once it ran and in its Undo line.
  expect(rowOutcome({ ...message(2), state: "done" })).toBeUndefined();
  expect(undoWords(undoLine({ tool: "dispatch_message", undo: "not_undone" }))).toBe(
    "Sent, not undone"
  );
});

/** A Rewrite request of an ask, or a definition of words of it, as the plan reads it: a write of
 *  the class of a message that delivers nothing (going_tools.go). */
function recorded(
  number: number,
  tool: "dispatch_define_words" | "dispatch_rewrite_ask"
): GoingPlanRow {
  const ask = "0190c7d2-1111-7222-8333-444444444444";
  return row(number, {
    arguments: tool === "dispatch_define_words" ? { ask_id: ask, words: ["node"] } : { ask },
    class: "message",
    tool,
  });
}

// dispatch_rewrite_ask and dispatch_define_words: Dispatch keeps a Rewrite request and a
// definition, and Undo takes neither back, so each reads "Recorded, not undone" once it ran and in
// its Undo line, as a record of a deploy does, never a message's "Sent, not undone"; and the line
// over the pinned Approve names each among the rows that cannot be undone.
test("a Rewrite request and a definition read Recorded, not undone once they ran and in their Undo lines, and are named as rows that cannot be undone", () => {
  const rewrite = recorded(0, "dispatch_rewrite_ask");
  const define = recorded(1, "dispatch_define_words");
  const kept = { code: "", message: "recorded, not undone", ok: true, status: 200 };
  for (const each of [rewrite, define]) {
    expect(rowIrreversible(each)).toBe(true);
    expect(rowOutcome({ ...each, state: "done" })).toEqual({
      failed: false,
      text: "Recorded, not undone",
    });
    expect(rowOutcome({ ...each, state: "running" })).toBeUndefined();
    expect(undoWords(undoLine({ outcome: kept, tool: each.tool, undo: "not_undone" }))).toBe(
      "Recorded, not undone"
    );
  }
  // A record of a deploy reads so too.
  expect(rowOutcome({ ...deploy(2), state: "done" })).toEqual({
    failed: false,
    text: "Recorded, not undone",
  });
  expect(undoWords(undoLine({ outcome: kept, tool: "dispatch_deploy", undo: "not_undone" }))).toBe(
    "Recorded, not undone"
  );
  // Each is named by its kind, one of it and more, beside a message.
  expect(irreversibleWords([rewrite])).toBe("a Rewrite request");
  expect(irreversibleWords([define])).toBe("a definition");
  expect(irreversibleWords([rewrite, recorded(2, "dispatch_rewrite_ask")])).toBe(
    "2 Rewrite requests"
  );
  expect(irreversibleWords([define, recorded(3, "dispatch_define_words")])).toBe("2 definitions");
  expect(
    irreversibleWords([message(4), rewrite, define, recorded(5, "dispatch_define_words")])
  ).toBe("a message, a Rewrite request and 2 definitions");
});

/** A change of CORE's proven-sessions setting to `setting`, as the plan reads it beside the setting
 *  now (going_observe.go `provenSessionsSet`). */
function provenSessions(number: number, setting: "on" | "off", now: boolean): GoingPlanRow {
  return row(number, {
    arguments: { project: "CORE", proven_sessions: setting },
    class: "setting",
    fields: ["proven_sessions"],
    item: "CORE",
    now: { proven_sessions: now },
    tool: "dispatch_project_update",
    waits: ["setting"],
  });
}

// dispatch_project_update: a change of a project's proven-sessions
// setting is a row of the plan that names the project and shows the setting before and after, on
// or off, which the person cannot type over; it waits in Auto-review as every change of a setting
// of Dispatch does, and says nothing of its own once it ran. Undo sends the other route, so its
// line reads as any reverse reads: "Reverted", or the setting another writer left, kept and named.
test("a change of a project's proven-sessions setting shows it before and after, waits as a setting, and its Undo line reads as a reverse's", () => {
  const reads = (planned: GoingPlanRow) => [
    rowLabel(planned),
    ...rowChanges(planned, undefined, new Map()).map(
      (change) =>
        `${fieldWords(change.field)}: ${valueWords(change.field, change.now)} → ${valueWords(change.field, change.next)}`
    ),
  ];
  const on = provenSessions(0, "on", false);
  const off = provenSessions(1, "off", true);
  expect([reads(on), reads(off)]).toEqual([
    ["Set the proven-sessions check of CORE", "Proven sessions: Off → On"],
    ["Set the proven-sessions check of CORE", "Proven sessions: On → Off"],
  ]);
  // The setting is no text to type over, and it takes no value out.
  expect(rowChanges(on, undefined, new Map()).map((change) => change.edit)).toEqual([undefined]);
  expect(rowRemoves(on, rowChanges(on, undefined, new Map()))).toBe(false);
  expect(reviewWords({ ...plan, mode: "auto_review" }, on)).toBe(
    "Waits for you: it changes a setting of Dispatch"
  );
  expect(reviewWords(plan, on)).toBeUndefined();
  expect(rowOutcome({ ...on, state: "done" })).toBeUndefined();
  // Undo's line is a reverse's: reverted, or kept as another writer left it, in the page's words.
  const reverse = undoLine({ item: "CORE", tool: "dispatch_project_update", undo: "reverse" });
  expect(undoWords(reverse)).toBe("Reverted");
  expect(wasReverted(reverse)).toBe(true);
  expect(undoLineLabel(reverse, on)).toBe("Set the proven-sessions check of CORE");
  expect(
    keptValue({
      by: { id: "bob", kind: "user" },
      field: "proven_sessions",
      message: "holds true now, which user bob wrote after this run, so it is kept",
      now: true,
      ok: false,
    })
  ).toEqual({ by: { id: "bob", kind: "user" }, now: true });
  expect(valueWords("proven_sessions", true)).toBe("On");
  expect(valueWords("proven_sessions", false)).toBe("Off");
  expect(valueWords("multiple", true)).toBe("Yes");
});

test("Undo's answer names a kept value as data, and a message sent, not undone", () => {
  expect(
    keptValue({
      by: { id: "bob", kind: "user" },
      field: "title",
      message: `holds "Bob's dome" now, which user bob wrote after this run, so it is kept`,
      now: "Bob's dome",
      ok: false,
    })
  ).toEqual({ by: { id: "bob", kind: "user" }, now: "Bob's dome" });
  // A value cleared since is kept as no value, which is data too.
  expect(keptValue({ field: "route", message: "holds null now…", now: null, ok: false })).toEqual({
    by: undefined,
    now: null,
  });
  // An answer of a server that named the value in its message alone, and a field written back.
  expect(keptValue({ field: "title", message: "holds …", ok: false })).toBeUndefined();
  expect(
    keptValue({ field: "title", message: "written back", now: "x", ok: true })
  ).toBeUndefined();
  expect(undoWords(undoLine({ tool: "dispatch_message", undo: "not_undone" }))).toBe(
    "Sent, not undone"
  );
  expect(undoWords(undoLine({}))).toBe("Reverted");
  expect(
    undoWords(
      undoLine({ outcome: { code: "X", message: "the issue was deleted", ok: false, status: 404 } })
    )
  ).toBe("Not reverted: the issue was deleted");
});
