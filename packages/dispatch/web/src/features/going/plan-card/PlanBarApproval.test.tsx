import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { ACTION_BOUND_MS } from "../../../components/focus-place";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  ASKED,
  ASKER,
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
  runView,
  showPlan,
  threeRows,
  ticks,
  typeWords,
  wordsOf,
  writes,
} from "./plan-bar-fixture";
import { callRow, changePlan, changeRun, planRow } from "./plan-fixture";
import type { PlanRow } from "./run-api";
import { keepRun, resetKeptRun } from "./run-store";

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
const NEW_TITLE = "Title of the new issue in row 2";

function reviewed(bar: Bar): readonly unknown[] {
  return writes(bar, "PUT", REVIEW);
}

test("a row unticked and a title edited stay so after the bar closes and opens, and Approve sends them", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan(threeRows, { state: "approved" }));
  try {
    await planSeen(bar);
    const [, , last] = ticks();
    if (last === undefined) throw new Error("the plan has no third tick");
    await bar.user.click(last);
    const title = within(runView()).getByRole("textbox", { name: NEW_TITLE });
    await bar.user.clear(title);
    await bar.user.type(title, "Parse all footnotes");
    bar.reopen();
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    expect(ticks().map((one) => one.getAttribute("aria-checked"))).toEqual([
      "true",
      "true",
      "false",
    ]);
    expect(
      within(runView()).getByRole<HTMLInputElement>("textbox", { name: NEW_TITLE }).value
    ).toBe("Parse all footnotes");
    await tick(600, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 2 changes" }));
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({
        rows: [
          { row: 0, tick: true },
          { row: 1, tick: true, values: { title: "Parse all footnotes" } },
          { row: 2, tick: false },
        ],
      }),
    ]);
  } finally {
    bar.restore();
  }
});

function filedCall(row: number, title: string): PlanRow {
  return callRow(
    row,
    "POST",
    "/api/v2/issues",
    [
      {
        editable: true,
        in: "body",
        label: "parent",
        name: "parent",
        type: "string",
        value: "DEMO-6",
      },
      {
        editable: true,
        in: "body",
        label: "project",
        name: "project",
        type: "string",
        value: "DEMO",
      },
      { editable: true, in: "body", label: "title", name: "title", type: "string", value: title },
    ],
    {
      after: { assignee: ASKER, parent: "DEMO-6", title },
      class: "create_plain",
      fields: ["issue"],
      item: "DEMO",
      says: `Create an issue: parent DEMO-6; project DEMO; title ${title}`,
    }
  );
}

test("a title edited on a new issue that the one dispatch tool files is sent with Approve", async () => {
  const bar = openBar();
  const filed = changePlan([
    filedCall(0, "Keyboard: move a card up and down"),
    filedCall(1, "Keyboard: move a card to another column"),
    filedCall(2, "Keyboard: announce card moves to screen readers"),
  ]);
  bar.answers.set(`PUT ${REVIEW}`, () => ({ ...filed, state: "approved" }));
  try {
    await planSeen(bar, filed);
    const title = within(runView()).getByRole("textbox", {
      name: "Title of the new issue in row 3",
    });
    await bar.user.clear(title);
    await bar.user.type(title, "Keyboard: read each card move aloud");
    await tick(600, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({
        rows: [
          { row: 0, tick: true },
          { row: 1, tick: true },
          { row: 2, tick: true, values: { title: "Keyboard: read each card move aloud" } },
        ],
      }),
    ]);
    expect(within(runView()).queryByRole("button", { name: /^Edit the values/u })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a plan that changed while the bar was closed keeps the untick and the edited title on the same changes", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan(threeRows, { state: "approved" }));
  try {
    await planSeen(bar);
    const [, , last] = ticks();
    if (last === undefined) throw new Error("the plan has no third tick");
    await bar.user.click(last);
    const title = within(runView()).getByRole("textbox", { name: NEW_TITLE });
    await bar.user.clear(title);
    await bar.user.type(title, "Parse all footnotes");
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(threeRows, { version: "v2" }),
    });
    bar.reopen();
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    expect(ticks().map((one) => one.getAttribute("aria-checked"))).toEqual([
      "true",
      "true",
      "false",
    ]);
    expect(
      within(runView()).getByRole<HTMLInputElement>("textbox", { name: NEW_TITLE }).value
    ).toBe("Parse all footnotes");
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a new version of the shown plan starts the 600 ms wait again before Enter in the box approves", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan(threeRows, { state: "approved" }));
  try {
    await planSeen(bar);
    await showPlan(bar, changePlan(threeRows, { version: "v2" }));
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar)).toEqual([]);
    await tick(700, 100);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar)).toEqual([expect.objectContaining({ version: "v2" })]);
  } finally {
    bar.restore();
  }
});

test("a row Dispatch returns to waiting is marked, and the rows it left approved go with the next approval", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set(`PUT ${REVIEW}`, (body) =>
    Reflect.get(body as object, "version") === "v1"
      ? changePlan(approved, { state: "approved" })
      : changePlan(approved, { state: "approved", version: "v2" })
  );
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    const returned: PlanRow[] = [
      planRow(0),
      { ...approved[1], state: "approved" } as PlanRow,
      { ...approved[2], state: "approved" } as PlanRow,
    ];
    await showPlan(bar, changePlan(returned, { version: "v2" }));
    await tick(700, 100);
    expect(planRowElement(0).textContent).toContain("Changed since the plan");
    expect(planRowElement(1).textContent).not.toContain("Changed since the plan");
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(reviewed(bar).at(-1)).toEqual({
      decision: "approve",
      plan: 1,
      rows: [
        { row: 0, tick: true },
        { row: 1, tick: true },
        { row: 2, tick: true },
      ],
      version: "v2",
    });
  } finally {
    bar.restore();
  }
});

test("a plan rejected after a row was made shows what was made, and Undo", async () => {
  const bar = openBar();
  const rows: PlanRow[] = [
    { ...planRow(0), state: "done" },
    { ...planRow(1, { issue: "DEMO-1", item: "DEMO-1" }), state: "waiting" },
  ];
  bar.answers.set(`PUT ${REVIEW}`, () => {
    const rejected = changePlan(rows, { state: "rejected", version: "v2" });
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: rejected,
      state: "stopped",
      stop_reason: "PLAN_REJECTED: the person rejected the plan",
      undoable: true,
    });
    return rejected;
  });
  try {
    await planSeen(bar, changePlan(rows, { version: "v2" }));
    await bar.user.click(screen.getByRole("button", { name: "Discard" }));
    await flush();
    expect(runView().textContent).not.toContain("Nothing changed");
    expect(planFoot().textContent).toContain("Made 1 change. You discarded the rest.");
    expect(within(planFoot()).getByRole("button", { name: "Undo" })).toBeTruthy();
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("rejected");
  } finally {
    bar.restore();
  }
});

test("an approval refused for the sign-in shows Dispatch's own sentence, and Start over plans the same words again", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => {
    throw new ApiError(409, {
      code: "GOING_PLAN_CHANGED",
      error: "the run's original credential no longer permits approval",
    });
  });
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(runView().textContent).toContain(
      "The run's original credential no longer permits approval."
    );
    expect(runView().textContent).not.toContain("present sign-in");
    expect(screen.queryByRole("button", { name: "Leave this run" })).toBeNull();
    await bar.user.click(screen.getByRole("button", { name: "Start over" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([
      { reason: "superseded", state: "stopped" },
    ]);
    expect(
      bar.sent
        .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
        .map((one) => wordsOf(one.body))
    ).toEqual([ASKED, ASKED]);
  } finally {
    bar.restore();
  }
});

test("Start over after a correction plans the words of every turn, under the first request", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-2/plan-review", () => {
    throw new ApiError(409, {
      code: "GOING_PLAN_CHANGED",
      error: "the run's original credential no longer permits approval",
    });
  });
  try {
    await planSeen(bar);
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    await tick(700, 100);
    const heading = runView().querySelector<HTMLElement>("[data-plan-turn]");
    if (heading === null) throw new Error("the turn has no heading");
    expect(heading.textContent).toContain(ASKED);
    expect(heading.querySelector("[data-plan-corrections]")?.textContent).toBe("and DEMO-16 too");
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Start over" }));
    await flush();
    expect(
      bar.sent
        .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
        .map((one) => wordsOf(one.body))
    ).toEqual([ASKED, "and DEMO-16 too", `${ASKED}\nand DEMO-16 too`]);
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a rejection refused for the sign-in says what to do, and Leave this run goes back to search", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => {
    throw new ApiError(409, { code: "LOGIN_CHANGED", error: "the sign-in changed" });
  });
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Discard" }));
    await flush();
    expect(runView().textContent).toContain(
      "This plan can no longer be discarded with your present sign-in. Leave this run and nothing changes."
    );
    await bar.user.click(screen.getByRole("button", { name: "Leave this run" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([{ state: "stopped" }]);
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe(ASKED);
  } finally {
    bar.restore();
  }
});

test("a refused approval whose plan Dispatch has made again says nothing and shows the new plan", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, (body) => {
    if (Reflect.get(body as object, "version") === "v1") {
      bar.runs.set("run-1", {
        ...runOf(bar, "run-1"),
        plan: changePlan(threeRows, { version: "v2" }),
      });
      throw new ApiError(409, { code: "PLAN_VERSION", error: "the plan changed" });
    }
    return changePlan(threeRows, { state: "approved", version: "v2" });
  });
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(runView().textContent).not.toContain("The plan changed");
    expect(screen.queryByRole("button", { name: "Leave this run" })).toBeNull();
    await tick(600, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(reviewed(bar).map((body) => Reflect.get(body as object, "version"))).toEqual([
      "v1",
      "v2",
    ]);
  } finally {
    bar.restore();
  }
});

test("an approval Dispatch refuses says its reason", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => {
    throw new ApiError(400, { code: "INVALID_REVIEW", error: "row 3 needs row 2" });
  });
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(runView().textContent).toContain("Row 3 needs row 2.");
  } finally {
    bar.restore();
  }
});

test("an approval Dispatch does not answer ends after a bound with words, and Approve can be pressed again", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => {
    throw new ApiError(503, { code: "UNAVAILABLE", error: "the server is busy" });
  });
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await tick(ACTION_BOUND_MS + 5000, 1000);
    expect(runView().textContent).toContain("Dispatch did not answer the approval.");
    expect(
      screen.getByRole("button", { name: "Approve 3 changes" }).getAttribute("aria-busy")
    ).toBeNull();
  } finally {
    bar.restore();
  }
});

test("an approval's late answer does not take back the changes a newer read has shown as made", async () => {
  const bar = openBar();
  const late = Promise.withResolvers<unknown>();
  bar.answers.set(`PUT ${REVIEW}`, () => late.promise);
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        threeRows.map((row) => ({ ...row, state: "done" as const })),
        { state: "done" }
      ),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(runView().textContent).toContain("Made 3 changes");
    bar.readFault.current = new TypeError("Failed to fetch");
    await act(async () =>
      late.resolve(
        changePlan(
          threeRows.map((row) => ({ ...row, state: "approved" as const })),
          { state: "approved" }
        )
      )
    );
    await flush();
    expect(runView().textContent).toContain("Made 3 changes");
  } finally {
    bar.restore();
  }
});

test("an approval's late answer does not replace a newer version of the plan that waits for review", async () => {
  const bar = openBar();
  const late = Promise.withResolvers<unknown>();
  bar.answers.set(`PUT ${REVIEW}`, () => late.promise);
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(threeRows.slice(0, 2), { version: "v2" }),
    });
    await give(bar, "run-1", "plan", { plan: 1, state: "waiting" });
    expect(runView().textContent).toContain("Approve 2 changes");
    bar.readFault.current = new TypeError("Failed to fetch");
    await act(async () =>
      late.resolve(
        changePlan(
          threeRows.map((row) => ({ ...row, state: "approved" as const })),
          { state: "approved" }
        )
      )
    );
    await flush();
    expect(runView().textContent).toContain("Approve 2 changes");
    expect(runView().textContent).not.toContain("Making the changes…");
  } finally {
    bar.restore();
  }
});

test("a second approval while the first is out is refused", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => new Promise(() => {}));
  try {
    await planSeen(bar);
    const approve = screen.getByRole("button", { name: "Approve 3 changes" });
    await bar.user.click(approve);
    await flush();
    await bar.user.click(approve);
    await focusOn(box());
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar)).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("Approve by keyboard leaves the focus in the box once the changes are being made", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan(approved, { state: "approved" }));
  try {
    await planSeen(bar);
    await focusOn(screen.getByRole("button", { name: "Approve 3 changes" }));
    await bar.user.keyboard("{Enter}");
    await flush();
    await give(bar, "run-1", "plan", { plan: 1, state: "approved" });
    expect(planFoot().textContent).toContain("Making the changes…");
    expect(document.activeElement).toBe(box());
  } finally {
    bar.restore();
  }
});

test("words sent while the changes are made wait in the box, and the bar says so", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set(`PUT ${REVIEW}`, () => changePlan(approved, { state: "approved" }));
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    await bar.user.click(box());
    await bar.user.paste("also set DEMO-16 to P2");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(box().value).toBe("also set DEMO-16 to P2");
    expect(runView().textContent).toContain("Your words wait in the box");
    expect(writes(bar, "POST", "/api/v2/going-runs")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("Leave this run takes the run's line away", async () => {
  const bar = openBar();
  bar.answers.set(`PUT ${REVIEW}`, () => {
    throw new ApiError(409, { code: "LOGIN_CHANGED", error: "the sign-in changed" });
  });
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Discard" }));
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Leave this run" }));
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(screen.queryAllByTestId("kept-run").map((line) => line.textContent)).toEqual([]);
  } finally {
    bar.restore();
  }
});

const APPROVAL_KEPT =
  "Your approval is kept. Dispatch makes the changes when changes are on again.";

test("an approved plan that waits while changes are off says the approval is kept, not that the changes are being made", async () => {
  const bar = openBar({ canChange: false });
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  try {
    bar.runs.set(
      "run-1",
      changeRun({
        plan: changePlan(approved, { state: "approved" }),
        state: "queued",
        words: ASKED,
      })
    );
    act(() => keepRun({ id: "run-1", login: ASKER, typed: ASKED }));
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    expect(planFoot().textContent).toBe(APPROVAL_KEPT);
    expect(runView().textContent).not.toContain("Making the change");
    expect(within(runView()).getByRole("status").textContent).toBe(APPROVAL_KEPT);
  } finally {
    bar.restore();
  }
});

test("ticks and titles are closed while an approval is on its way", async () => {
  const bar = openBar();
  const held = Promise.withResolvers<void>();
  bar.answers.set(`PUT ${REVIEW}`, async () => {
    await held.promise;
    return changePlan(
      threeRows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    );
  });
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    const [first] = ticks();
    if (first === undefined) throw new Error("the plan has no tick");
    await bar.user.click(first);
    const title = within(runView()).getByRole<HTMLInputElement>("textbox", { name: NEW_TITLE });
    await bar.user.type(title, " too");
    await flush();
    expect(ticks().map((one) => one.getAttribute("aria-checked"))).toEqual([
      "true",
      "true",
      "true",
    ]);
    expect(title.value).toBe("Parse footnotes");
  } finally {
    held.resolve();
    bar.restore();
  }
});

test("a row a Continue carried says what became of it: it may have been made, or it changed since its approval", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        planRow(0, { outcome_unknown: true }),
        planRow(1, { changed_since_approval: true }),
        planRow(2),
      ])
    );
    await tick(700, 100);
    expect(planRowElement(0).textContent).toContain("May have been made");
    expect(planRowElement(1).textContent).toContain("Changed since the plan");
    expect(planRowElement(1).textContent).not.toContain("May have been made");
    expect(planRowElement(2).textContent).not.toContain("May have been made");
    expect(planRowElement(2).textContent).not.toContain("Changed since the plan");
  } finally {
    bar.restore();
  }
});
