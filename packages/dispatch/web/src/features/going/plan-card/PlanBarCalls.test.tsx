import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  box,
  flush,
  focusOn,
  give,
  openBar,
  planFoot,
  planRowElement,
  planSeen,
  runOf,
  startRun,
  writes,
} from "./plan-bar-fixture";
import { broadcastCall, callRow, changePlan, commentCall, issueCall } from "./plan-fixture";
import { resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
});

const REVIEW = "/api/v2/going-runs/run-1/plan-review";

function reviewed(bar: Bar): readonly unknown[] {
  return writes(bar, "PUT", REVIEW);
}

const INPUT_ROLES = ["textbox", "spinbutton", "combobox", "checkbox"] as const;

function inputs(row: HTMLElement): readonly string[] {
  return INPUT_ROLES.flatMap((role) =>
    within(row)
      .queryAllByRole(role)
      .filter((input) => input.getAttribute("data-plan-tick") === null)
      .map(() => role)
  );
}

test("a call row in review gives each editable value an input by its type, and Approve sends the changed values", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan([issueCall], { state: "approved" }));
  try {
    await planSeen(bar, changePlan([issueCall]));
    const row = within(planRowElement(0));
    expect(planRowElement(0).textContent).toContain(
      "Change an issue “Export the board as CSV” DEMO-15"
    );
    expect(planRowElement(0).textContent).toContain("Labelsexport");
    expect(row.queryByRole("textbox", { name: "Labels" })).toBeNull();
    expect(inputs(planRowElement(0))).toEqual(["textbox", "spinbutton", "combobox", "checkbox"]);
    const priority = row.getByRole<HTMLInputElement>("spinbutton", { name: "Priority" });
    expect(priority.value).toBe("2");
    await bar.user.clear(priority);
    await bar.user.type(priority, "1");
    const status = row.getByRole("combobox", { name: "Status" });
    expect(status.textContent).toContain("Todo");
    await bar.user.click(status);
    await flush();
    await bar.user.click(screen.getByRole("option", { name: "Done" }));
    await flush();
    expect(status.textContent).toContain("Done");
    const title = row.getByRole<HTMLInputElement>("textbox", { name: "Title" });
    await bar.user.clear(title);
    await bar.user.type(title, "Export the board as CSV");
    await bar.user.click(row.getByRole("checkbox", { name: "Notify" }));
    await tick(600, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 1 change" }));
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({
        rows: [
          {
            row: 0,
            tick: true,
            values: { notify: true, priority: 1, status: "done", title: "Export the board as CSV" },
          },
        ],
      }),
    ]);
  } finally {
    bar.restore();
  }
});

test("Approve and Enter stay held while an edited call value does not fit its type, and the Enter hint says why", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([issueCall]));
    const priority = within(planRowElement(0)).getByRole("spinbutton", { name: "Priority" });
    await bar.user.clear(priority);
    await tick(600, 100);
    expect(planRowElement(0).textContent).toContain("Priority needs a whole number.");
    const approve = screen.getByRole("button", { name: "Approve 1 change" });
    await bar.user.click(approve);
    await flush();
    expect(reviewed(bar)).toEqual([]);
    await focusOn(box());
    expect(document.querySelector("[data-bar-hint]")?.textContent).toBe(
      "Priority needs a whole number."
    );
    expect(approve.querySelector("[data-enter-key]")).toBeNull();
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar)).toEqual([]);
  } finally {
    bar.restore();
  }
});

test("a comment call row shows its body to edit, and the edited body goes with the approval", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan([commentCall], { state: "approved" }));
  try {
    await planSeen(bar, changePlan([commentCall]));
    const body = within(planRowElement(0)).getByRole<HTMLTextAreaElement>("textbox", {
      name: "Comment",
    });
    expect(body.value).toBe("The ferry is late.");
    await bar.user.clear(body);
    await bar.user.type(body, "The ferry is an hour late.");
    await tick(600, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 1 change" }));
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({
        rows: [{ row: 0, tick: true, values: { body: "The ferry is an hour late." } }],
      }),
    ]);
  } finally {
    bar.restore();
  }
});

test("a done broadcast-like call row shows its recipients and words with no input", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan([broadcastCall], { state: "approved" }));
  try {
    await planSeen(bar, changePlan([broadcastCall]));
    expect(planRowElement(0).textContent).toContain("Cannot be undone");
    await bar.user.click(screen.getByRole("button", { name: "Approve 1 change" }));
    await flush();
    const done = changePlan([{ ...broadcastCall, state: "done" }], { state: "done" });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), plan: done, state: "done" });
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    const row = planRowElement(0);
    expect(row.getAttribute("data-plan-mark")).toBe("done");
    expect(inputs(row)).toEqual([]);
    expect(row.textContent).toContain("Standup moves to ten.");
    expect(
      [...row.querySelectorAll("[data-plan-values] span")].map((one) => one.textContent)
    ).toEqual(expect.arrayContaining(["s-ana", "s-ben"]));
  } finally {
    bar.restore();
  }
});

const answerCall = callRow(
  0,
  "PUT",
  "/api/v2/asks/ask-1/state",
  [
    { editable: false, in: "path", label: "ask", name: "id", type: "string", value: "ask-1" },
    { editable: true, in: "body", label: "answer", name: "text", type: "string", value: "Yes." },
  ],
  { says: "Answer an ask: ask ask-1; answer Yes.", undoable: false }
);

const issueMessageCall = callRow(
  1,
  "POST",
  "/api/v2/issues/DEMO-15/messages",
  [
    { editable: false, in: "path", label: "issue", name: "key", type: "string", value: "DEMO-15" },
    {
      editable: true,
      in: "body",
      label: "message",
      name: "body",
      type: "string",
      value: "Rebase first.",
    },
    { editable: true, in: "body", name: "delivery", type: "string", value: "aside" },
  ],
  {
    issue: "DEMO-15",
    leaves: "sent",
    says: "Post a message on: issue DEMO-15; message Rebase first.",
    undoable: false,
  }
);

const threadPostCall = callRow(
  3,
  "POST",
  "/api/v2/issues/DEMO-15/messages",
  [
    { editable: false, in: "path", label: "issue", name: "key", type: "string", value: "DEMO-15" },
    { editable: true, in: "body", label: "message", name: "body", type: "string", value: "Noted." },
  ],
  {
    issue: "DEMO-15",
    leaves: "sent",
    says: "Post a message on: issue DEMO-15; message Noted.",
    undoable: false,
  }
);

const newDocumentCall = callRow(
  2,
  "POST",
  "/api/v2/projects/DEMO/artifacts",
  [
    { editable: false, in: "path", label: "project", name: "key", type: "string", value: "DEMO" },
    { editable: true, in: "body", name: "name", type: "string", value: "runbook.md" },
    { editable: true, in: "body", name: "content", type: "string", value: "# Runbook" },
  ],
  { leaves: "stays", says: "Upload a document to: project DEMO; name runbook.md", undoable: false }
);

const lasting = [answerCall, issueMessageCall, newDocumentCall, threadPostCall];

function lastingChip(row: number): string | null | undefined {
  return planRowElement(row).querySelector("[data-plan-lasting]")?.textContent;
}

test("a row with no Undo says before approval what stays: a message once sent, a new document after Undo", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan(lasting));
    expect([0, 1, 2, 3].map(lastingChip)).toEqual([
      "Cannot be undone",
      "Cannot be undone once sent",
      "Stays after Undo",
      "Cannot be undone once sent",
    ]);
  } finally {
    bar.restore();
  }
});

test("after Undo a row with no Undo names what it kept in the words it gave before approval", async () => {
  const bar = openBar();
  const kept = (row: number, field: string, message: string) => ({
    fields: [{ field, message, ok: false }],
    plan: 1,
    row,
  });
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => {
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), undoable: false });
    return {
      lines: [
        kept(0, "text", "its route has no Undo"),
        kept(1, "body", "sent, not undone: its route has no Undo"),
        kept(2, "content", "made, not undone: its route has no Undo"),
        kept(3, "body", "sent, not undone: its route has no Undo"),
      ],
      run: "run-1",
    };
  });
  try {
    await startRun(bar);
    const outcome = (kind: "sent" | "posted") => [{ count: 1, outcome: kind }];
    const done = lasting.map((row) => ({
      ...row,
      state: "done" as const,
      ...(row === issueMessageCall ? { delivered: outcome("sent") } : {}),
      ...(row === threadPostCall ? { delivered: outcome("posted") } : {}),
    }));
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(done, { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect([0, 1, 2, 3].map(lastingChip)).toEqual([
      "Cannot be undone",
      "Sent",
      "Stays after Undo",
      "Posted",
    ]);
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect([0, 1, 2, 3].map(lastingChip)).toEqual([
      "Not undone",
      "Sent, not undone",
      "Stays after Undo",
      "Posted, not undone",
    ]);
  } finally {
    bar.restore();
  }
});

test("a done message row says what became of its delivery, plainly until an Undo leaves it, and a failed delivery's tick is not green", async () => {
  const bar = openBar();
  type Outcome = "sent" | "queued" | "pending" | "failed" | "unknown" | "posted";
  const one = (outcome: Outcome, count = 1) => ({ count, outcome });
  const said: readonly (readonly ReturnType<typeof one>[] | undefined)[] = [
    [one("sent")],
    [one("queued")],
    [one("pending")],
    [one("failed")],
    [one("unknown")],
    [one("posted")],
    undefined,
    [one("sent", 3), one("failed")],
    [one("sent", 2), one("queued"), one("unknown")],
  ];
  const sent = said.map((delivered, row) => ({
    ...(row < 7 ? issueMessageCall : broadcastCall),
    ...(delivered === undefined ? {} : { delivered: [...delivered] }),
    row,
    state: "done" as const,
  }));
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => {
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), undoable: false });
    return {
      lines: said.map((_, row) => ({
        fields: [{ field: "body", message: "sent, not undone: its route has no Undo", ok: false }],
        plan: 1,
        row,
      })),
      run: "run-1",
    };
  });
  const words = [
    "Sent",
    "Queued",
    "Sending",
    "Not delivered",
    "Delivery not known",
    "Posted",
    "Delivery not known",
    "Sent to 3, not delivered to 1",
    "Sent to 2, queued to 1, delivery not known for 1",
  ];
  const warns = [false, false, false, true, true, false, true, true, true];
  const undelivered = [false, false, false, true, false, false, false, true, false];
  const kept = [
    "Sent, not undone",
    "Queued, not undone",
    "Sending, not undone",
    "Not delivered",
    "Delivery not known",
    "Posted, not undone",
    "Delivery not known",
    "Sent to 3, not delivered to 1",
    "Sent to 2, queued to 1, delivery not known for 1",
  ];
  const tone = (row: number) =>
    planRowElement(row).querySelector("[data-plan-lasting]")?.getAttribute("data-plan-lasting");
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(sent, { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(said.map((_, row) => lastingChip(row))).toEqual(words);
    expect(said.map((_, row) => tone(row))).toEqual(warns.map((warn) => (warn ? "warn" : "plain")));
    expect(said.map((_, row) => planRowElement(row).getAttribute("data-plan-mark"))).toEqual(
      undelivered.map((failed) => (failed ? "undelivered" : "done"))
    );
    expect(said.map((_, row) => planRowElement(row).querySelector(".text-success"))).toEqual(
      undelivered.map((failed) => (failed ? null : expect.anything()))
    );
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(said.map((_, row) => lastingChip(row))).toEqual(kept);
  } finally {
    bar.restore();
  }
});
