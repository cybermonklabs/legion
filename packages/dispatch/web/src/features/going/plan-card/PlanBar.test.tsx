import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import type { SearchResult } from "../../../api/types";
import * as rum from "../../../lib/rum";
import { TIMING_MARK } from "../../../lib/timing-contract";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { markdownWorkerThreshold } from "../../refs/markdown-worker-threshold";
import { installFakeParseWorker, restoreParseWorker } from "../../refs/parse-worker-fixture";
import { appKeymap } from "../../shell/keymap";
import { panelState, resetPanel } from "../panel/panel-store";
import {
  ASKED,
  astrolabe,
  type Bar,
  box,
  comment,
  DO_ROW,
  flush,
  focusOn,
  give,
  giveTogether,
  message,
  openBar,
  PAGE,
  planFoot,
  planRowElement,
  planSeen,
  pressRepeatedEnter,
  runOf,
  runsStarted,
  runView,
  showPlan,
  startRun,
  threeRows,
  ticks,
  typeWords,
  wordsOf,
  writes,
} from "./plan-bar-fixture";
import { changePlan, planRow } from "./plan-fixture";
import type { ChangeRun, PlanRow } from "./run-api";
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

test("change words put the Do row first, hits arriving keep it chosen, and Enter runs the words in place of the list", async () => {
  const bar = openBar({ hits: [astrolabe] });
  try {
    await typeWords(bar, ASKED);
    const options = screen.getAllByRole("option");
    expect(options.length).toBeGreaterThan(1);
    expect(options[0]?.id).toBe(DO_ROW);
    expect(options[0]?.textContent).toContain(`Do: ${ASKED}`);
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");

    await bar.user.keyboard("{Enter}");
    await flush();

    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([
      {
        context: expect.objectContaining({ path: PAGE }),
        level: "standard",
        line: "do",
        words: ASKED,
      },
    ]);
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(runView().textContent).toContain(ASKED);
    expect(runView().textContent).toContain("Working…");
    expect(box().placeholder).toBe("Follow up, or say what to change…");
    expect(screen.getByTestId("plan-run").compareDocumentPosition(box())).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING
    );
    expect(document.activeElement).toBe(box());

    await give(bar, "run-1", "call", { label: "Read DEMO-15" });
    expect(within(runView()).getByRole("link", { name: "DEMO-15" })).toBeTruthy();
    expect(runView().textContent).toContain("Read DEMO-15");
    await give(bar, "run-1", "call", { label: "Left out: DEMO-9 is closed" });
    const steps = within(runView()).getAllByRole("listitem");
    expect(steps.map((step) => step.querySelector("svg") !== null)).toEqual([true, false]);
    expect(steps[1]?.textContent).toBe("–Left out: DEMO-9 is closed");

    await showPlan(bar, changePlan(threeRows));
    const plan = screen.getByRole("region", { name: "Plan" });
    expect(plan.textContent).toContain("3 changes on 2 issues");
    expect(ticks().map((one) => one.getAttribute("aria-label"))).toEqual([
      "Set the priority of “Export the board as CSV” DEMO-15",
      "File a new issue in DEMO",
      "Move “Export the board as CSV” DEMO-15",
    ]);
    expect(planRowElement(2).textContent).toContain("after 2");
    expect(within(runView()).getByRole("status").textContent).toBe("Plan: 3 changes on 2 issues");
    expect(screen.queryByText("Working…")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("other words put the Do row on top unchosen, where Enter opens the first hit", async () => {
  const bar = openBar({ hits: [astrolabe] });
  try {
    await typeWords(bar, "astrolabe history");
    const options = screen.getAllByRole("option");
    expect(options[0]?.id).toBe(DO_ROW);
    expect(options[0]?.getAttribute("aria-selected")).toBe("false");
    expect(options[1]?.getAttribute("aria-selected")).toBe("true");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("Mod+Enter on a highlighted hit opens it in a new tab and starts no run", async () => {
  const bar = openBar({ hits: [astrolabe] });
  const open = spyOn(window, "open").mockImplementation(() => null);
  try {
    await typeWords(bar, ASKED);
    expect(screen.getAllByRole("option")[0]?.id).toBe(DO_ROW);
    await bar.user.keyboard("{ArrowDown}");
    expect(screen.getAllByRole("option")[1]?.getAttribute("aria-selected")).toBe("true");
    await bar.user.keyboard("{Control>}{Enter}{/Control}");
    await flush();
    expect(open.mock.calls).toEqual([[astrolabe.href, "_blank", "noopener"]]);
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(bar.onClose).not.toHaveBeenCalled();
  } finally {
    open.mockRestore();
    bar.restore();
  }
});

test("Mod+Enter on the Do row plans the change, as Enter does, and opens no tab", async () => {
  const bar = openBar({ hits: [astrolabe] });
  const open = spyOn(window, "open").mockImplementation(() => null);
  try {
    await typeWords(bar, ASKED);
    expect(box().getAttribute("aria-activedescendant")).toBe(DO_ROW);
    await bar.user.keyboard("{Meta>}{Enter}{/Meta}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toHaveLength(1);
    expect(open.mock.calls).toEqual([]);
  } finally {
    open.mockRestore();
    bar.restore();
  }
});

const drawer: SearchResult = {
  ...astrolabe,
  href: "/issues/DEMO-4",
  id: "DEMO-4",
  owner: { key: "DEMO-4", kind: "issue", status: "todo", title: "Close the sextant drawer" },
  snippet: "Close the sextant drawer",
};

async function pasteWords(bar: Bar, words: string): Promise<void> {
  await bar.user.click(box());
  await bar.user.paste(words);
}

test("an issue whose title is the words leads the hits and is chosen", async () => {
  const bar = openBar({ hits: [astrolabe, drawer] });
  try {
    await typeWords(bar, "close the sextant drawer");
    const options = screen.getAllByRole("option");
    expect(options[0]?.id).toBe(DO_ROW);
    expect(options[1]?.textContent).toContain("DEMO-4");
    expect(options[1]?.getAttribute("aria-selected")).toBe("true");
  } finally {
    bar.restore();
  }
});

test("an exact issue title arriving after the Do row led takes the choice, and Enter opens it", async () => {
  const bar = openBar({ hits: [drawer] });
  try {
    await pasteWords(bar, "close the sextant drawer");
    expect(screen.getAllByRole("option")[0]?.id).toBe(DO_ROW);
    expect(screen.getAllByRole("option")[0]?.getAttribute("aria-selected")).toBe("true");
    await tick(600, 50);
    const options = screen.getAllByRole("option");
    expect(options[0]?.id).toBe(DO_ROW);
    expect(options[1]?.textContent).toContain("DEMO-4");
    expect(options[1]?.getAttribute("aria-selected")).toBe("true");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("a Do row picked with an arrow key stays picked while hits arrive", async () => {
  const bar = openBar({ hits: [drawer] });
  try {
    await pasteWords(bar, "close the sextant drawer");
    await bar.user.keyboard("{ArrowDown}{ArrowUp}");
    expect(screen.getAllByRole("option")[0]?.id).toBe(DO_ROW);
    expect(screen.getAllByRole("option")[0]?.getAttribute("aria-selected")).toBe("true");
    await tick(600, 50);
    const options = screen.getAllByRole("option");
    expect(options[0]?.id).toBe(DO_ROW);
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs").map(wordsOf)).toEqual([
      "close the sextant drawer",
    ]);
  } finally {
    bar.restore();
  }
});

test("an action whose name starts with the words leads over the Do row, and Enter picks it", async () => {
  const unregister = appKeymap.register("global", [
    {
      effect: "moves nothing",
      id: "focus-pane",
      keys: [],
      label: "Move the focus into the reading pane",
      run: () => {},
    },
  ]);
  const bar = openBar({ hits: [astrolabe] });
  try {
    await typeWords(bar, "move the focus");
    const options = screen.getAllByRole("option");
    expect(options[0]?.id).toBe(DO_ROW);
    expect(options[1]?.id).toBe("search-option-action-global-focus-pane");
    expect(options[1]?.getAttribute("aria-selected")).toBe("true");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
    unregister();
  }
});

test("a question never gets a Do row: with answers it gets Ask on top, without them no step row", async () => {
  for (const [asks, first] of [
    [true, "Ask: who owns the astrolabe"],
    [false, undefined],
  ] as const) {
    const bar = openBar({ asks, hits: [astrolabe] });
    try {
      await typeWords(bar, "who owns the astrolabe");
      const options = screen.getAllByRole("option");
      expect(options.some((one) => one.textContent?.includes("Do:"))).toBe(false);
      if (first === undefined) expect(options[0]?.id).not.toBe(DO_ROW);
      else expect(options[0]?.textContent).toContain(first);
    } finally {
      bar.restore();
    }
  }
});

test("the card has a head with the request and its issue, a You bubble, open steps and a Close", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "call", { label: "Read DEMO-15" });
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    const head = document.querySelector("[data-plan-head]");
    if (head === null) throw new Error("the card has no head");
    expect(head.querySelector("h2")?.textContent).toBe(ASKED);
    expect(head.querySelector("h2 span")?.className).toContain("line-clamp-2");
    expect(head.querySelector("h2")?.className).toContain("md:flex");
    const turn = runView().querySelector<HTMLElement>("[data-plan-turn]");
    expect(turn?.textContent).toContain(`You${ASKED}`);
    const steps = runView().querySelector<HTMLElement>("[data-plan-steps]");
    expect(steps?.querySelector("ul")).not.toBeNull();
    expect(steps?.textContent).toContain("Read DEMO-15");
    expect(steps?.querySelector("details")).toBeNull();
    await bar.user.click(within(head as HTMLElement).getByRole("button", { name: "Close" }));
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("every struck old value keeps one thin line, at any length", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        planRow(0, { before: { priority: 3, priority_from: null, resolved_priority: 3 } }),
        planRow(1, {
          after: { title: "Hull plating survey, part two" },
          before: { title: "Hull plating survey" },
          fields: ["title"],
        }),
      ])
    );
    const short = planRowElement(0).querySelector(".line-through");
    const long = planRowElement(1).querySelector(".line-through");
    expect(short?.textContent).toBe("P3");
    expect(short?.className).not.toContain("decoration-2");
    expect(long?.className).not.toContain("decoration-2");
  } finally {
    bar.restore();
  }
});

test("a new issue's title box stays inside the card", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        planRow(0, {
          after: { title: "Parse footnotes" },
          before: null,
          class: "create_plain",
          fields: ["title"],
          tool: "dispatch_create_issue",
        }),
      ])
    );
    const fields = planRowElement(0).querySelector("[data-plan-fields]");
    const measure = fields?.querySelector("[data-plan-title-width]");
    expect(measure?.className).toContain("max-w-full");
    expect(fields?.firstElementChild?.className).toContain("max-w-full");
  } finally {
    bar.restore();
  }
});

test("a plan that moved under the approval says so on the screen, not only to a reader", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () => {
    throw new ApiError(409, { code: "PLAN_MOVED", error: "the plan moved" });
  });
  try {
    await planSeen(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        threeRows.map((row, at) =>
          at === 0 ? { ...row, claim: { id: "ben@example.com", kind: "user" } } : row
        ) as PlanRow[],
        { state: "waiting", version: "v2" }
      ),
    });
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    const moved = runView().querySelector("[data-plan-moved]");
    expect(moved?.textContent).toBe(
      "The plan changed before your approval, and nothing was approved."
    );
  } finally {
    bar.restore();
  }
});

test("the promise that nothing changes until an approval stands where there is no wide screen", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    const promise = within(planFoot()).getByText("Nothing changes until you approve.");
    expect(promise.className).not.toContain("hidden");
  } finally {
    bar.restore();
  }
});

test("the old value is struck through in the removed colours", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    const struck = planRowElement(0).querySelector(".line-through");
    if (struck === null) throw new Error("no old value is struck through");
    expect(struck.textContent).toBe("No priority");
    expect(struck.className).not.toContain("decoration-2");
    expect(struck.className).toContain("bg-badge-danger-raised");
    expect(struck.className).toContain("text-diff-removed-ink");
  } finally {
    bar.restore();
  }
});

test("the done card names the change that was not made", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(approved, { state: "approved" })
  );
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    const landed = approved.map((row, at) =>
      at === 2
        ? { ...row, reason: "The issue is closed", state: "failed" as const }
        : { ...row, state: "done" as const }
    );
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(landed as PlanRow[], { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    const foot = planFoot();
    expect(foot.textContent).toContain("Made 2 of 3 changes");
    const notMade = foot.querySelector("[data-plan-not-made]");
    expect(notMade?.textContent).toBe(
      "Not made: Move “Export the board as CSV” DEMO-15. Ask for it again to try it."
    );
  } finally {
    bar.restore();
  }
});

test("the done card counts the changes that were not made", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(approved, { state: "approved" })
  );
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    const landed = approved.map((row, at) =>
      at === 1
        ? { ...row, state: "done" as const }
        : { ...row, reason: "The issue is closed", state: "failed" as const }
    );
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(landed as PlanRow[], { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planFoot().querySelector("[data-plan-not-made]")?.textContent).toBe(
      "Not made, 2 changes: Set the priority of “Export the board as CSV” DEMO-15; Move “Export the board as CSV” DEMO-15. Ask for them again to try them."
    );
  } finally {
    bar.restore();
  }
});

test("the done card says what Undo reverses at the left, with Undo at the right", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(approved, { state: "approved" })
  );
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(approved.map((row) => ({ ...row, state: "done" as const })) as PlanRow[], {
        state: "done",
      }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    const foot = planFoot();
    expect(foot.textContent).toBe(
      "Made 3 changesUndo reverses the 3 changes that were made, newest first.Undo"
    );
    const undo = within(foot).getByRole("button", { name: "Undo" });
    const words = foot.firstElementChild;
    if (words === null) throw new Error("the foot says nothing");
    expect(words.compareDocumentPosition(undo)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(words.className).toContain("flex-1");
  } finally {
    bar.restore();
  }
});

test("without can_change the bar lists no Do row and its keys do what they did", async () => {
  const bar = openBar({ canChange: false, hits: [astrolabe] });
  try {
    await typeWords(bar, ASKED);
    expect(document.getElementById(DO_ROW)).toBeNull();
    expect(screen.queryByText(`Do: ${ASKED}`)).toBeNull();
    await bar.user.keyboard("{Control>}{Enter}{/Control}");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("unticking a row unticks the rows that need it, and approval sends every waiting row with its tick", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(threeRows, { state: "approved" })
  );
  try {
    await planSeen(bar);
    await bar.user.click(ticks()[1] as HTMLElement);
    await flush();
    expect(ticks().map((one) => one.getAttribute("aria-checked"))).toEqual([
      "true",
      "false",
      "false",
    ]);
    await bar.user.click(screen.getByRole("button", { name: "Approve 1 change" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([
      {
        decision: "approve",
        plan: 1,
        rows: [
          { row: 0, tick: true },
          { row: 1, tick: false },
          { row: 2, tick: false },
        ],
        version: "v1",
      },
    ]);
  } finally {
    bar.restore();
  }
});

test("a new issue's edited title goes with the approval", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(threeRows, { state: "approved" })
  );
  try {
    await planSeen(bar);
    const title = within(runView()).getByRole("textbox", {
      name: "Title of the new issue in row 2",
    });
    await bar.user.clear(title);
    await bar.user.type(title, "Parse the footnotes");
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([
      expect.objectContaining({
        rows: [
          { row: 0, tick: true },
          { row: 1, tick: true, values: { title: "Parse the footnotes" } },
          { row: 2, tick: true },
        ],
      }),
    ]);
  } finally {
    bar.restore();
  }
});

test("a plan that changed since it was shown marks the changed rows and is approved again", async () => {
  const bar = openBar();
  const moved = [
    planRow(0, { before: { priority: 2, priority_from: null, resolved_priority: 2 } }),
    ...threeRows.slice(1),
  ];
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", (body) =>
    Reflect.get(body as object, "version") === "v1"
      ? changePlan(moved, { version: "v2" })
      : changePlan(moved, { state: "approved", version: "v2" })
  );
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(planRowElement(0).textContent).toContain("Changed since the plan");
    expect(planRowElement(0).textContent).toContain("P2");
    expect(planRowElement(2).textContent).not.toContain("Changed since the plan");
    await tick(600, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(
      writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review").map((body) =>
        Reflect.get(body as object, "version")
      )
    ).toEqual(["v1", "v2"]);
  } finally {
    bar.restore();
  }
});

test("the result marks each row, says why one failed, counts what was made, and Undo says what stayed", async () => {
  const bar = openBar();
  const rows = [planRow(0), planRow(1, { issue: "DEMO-1", item: "DEMO-1" }), planRow(2)];
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(
      rows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    )
  );
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => ({
    lines: [
      {
        fields: [
          {
            by: { id: "ben@example.com", kind: "user" },
            field: "priority",
            message: "kept; the field is no longer the run's change",
            ok: false,
          },
        ],
        plan: 1,
        row: 0,
      },
    ],
    run: "run-1",
  }));
  try {
    await planSeen(bar, changePlan(rows));
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    const landed = changePlan(
      [
        { ...planRow(0), state: "done" },
        {
          ...planRow(1, { issue: "DEMO-1", item: "DEMO-1" }),
          reason: "DEMO-1 is closed, so its priority stays.",
          state: "failed",
        },
        { ...planRow(2), state: "approved" },
      ],
      { state: "done" }
    );
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), plan: landed, state: "done", undoable: true });
    await give(bar, "run-1", "row", { plan: 1, row: 1 });
    await give(bar, "run-1", "end", { offers: [], state: "done" });

    expect(runView().textContent).toContain("Made 1 of 3 changes");
    expect(planRowElement(0).textContent).toContain("Done");
    expect(planRowElement(1).textContent).toContain("Failed");
    expect(planRowElement(1).textContent).toContain("DEMO-1 is closed, so its priority stays.");
    expect(planRowElement(2).textContent).toContain("Not done");
    expect(screen.queryByRole("checkbox")).toBeNull();

    bar.runs.set("run-1", { ...runOf(bar, "run-1"), undoable: false });
    await bar.user.click(screen.getByRole("button", { name: "Undo" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/reversal")).toEqual([undefined]);
    expect(planFoot().textContent).toBe("Nothing undone");
    expect(runView().textContent).toContain("Plan · not undone");
    expect(planRowElement(0).textContent).toContain(
      "Priority stays: it changed after this run, by ben@example.com."
    );
    expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a question shows its sentence under the words, and the answer continues the run", async () => {
  const bar = openBar();
  const question = "Which issue do you mean? Give its key, or the project to look in.";
  try {
    await startRun(bar, "close this");
    await give(bar, "run-1", "reply", { text: question });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(runView().textContent).toContain("close this");
    expect(runView().textContent).toContain(question);
    expect(document.activeElement).toBe(box());

    await bar.user.paste("DEMO-24");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([
      expect.objectContaining({ line: "do", words: "close this" }),
      expect.objectContaining({ continues: "run-1", line: "do", words: "DEMO-24" }),
    ]);
    expect(runView().textContent).toContain("DEMO-24");
    expect(runView().textContent).toContain("Working…");
  } finally {
    bar.restore();
  }
});

test("an answer shows as it streams, while the run still works", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    expect(runView().querySelector("[data-plan-answer]")).toBeNull();
    await give(bar, "run-1", "text", { text: "The parser waits " });
    await give(bar, "run-1", "text", { text: "for the lexer." });
    expect(runView().querySelector("[data-plan-answer]")?.textContent).toBe(
      "The parser waits for the lexer."
    );
    expect(runView().querySelector("[data-plan-working]")).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("words the check takes back leave the run, and the answer that replaces them says so", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: "The parser waits for the printer." });
    await give(bar, "run-1", "replace", {});
    expect(runView().querySelector("[data-plan-answer]")).toBeNull();
    await give(bar, "run-1", "text", { text: "The parser waits for the lexer." });
    expect(runView().textContent).not.toContain("printer");
    expect(runView().querySelector("[data-plan-answer]")?.textContent).toBe(
      "The parser waits for the lexer."
    );
    expect(runView().querySelector("[data-plan-replaced]")?.textContent).toBe(
      "Dispatch replaced the first answer."
    );
    await give(bar, "run-1", "reply", { text: "The parser waits for the lexer." });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(runView().querySelector("[data-plan-working]")).toBeNull();
    expect(runView().querySelectorAll("[data-plan-answer]")).toHaveLength(1);
    expect(runView().querySelectorAll("[data-plan-replaced]")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("words taken back in the read that brought them never showed, so the answer says nothing was replaced", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await giveTogether(bar, "run-1", [
      ["text", { text: "The parser waits for the printer." }],
      ["replace", {}],
    ]);
    await give(bar, "run-1", "text", { text: "The parser waits for the lexer." });
    expect(runView().querySelector("[data-plan-answer]")?.textContent).toBe(
      "The parser waits for the lexer."
    );
    expect(runView().querySelector("[data-plan-replaced]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("blank words taken back showed nothing, so the answer says nothing was replaced", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: "\n\n" });
    await give(bar, "run-1", "replace", {});
    await give(bar, "run-1", "text", { text: "The parser waits for the lexer." });
    expect(runView().querySelector("[data-plan-answer]")?.textContent).toBe(
      "The parser waits for the lexer."
    );
    expect(runView().querySelector("[data-plan-replaced]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("words shown as raw text while the parser works, then taken back, say Dispatch replaced them", async () => {
  const worker = installFakeParseWorker();
  const bar = openBar();
  try {
    await startRun(bar);
    const long = `The parser waits for the printer.\n\n${"- x\n".repeat(Math.ceil(markdownWorkerThreshold / 4) + 50)}`;
    await give(bar, "run-1", "text", { text: long });
    await worker.waitForRequests(1);
    expect(runView().textContent).toContain("The parser waits for the printer.");
    await give(bar, "run-1", "replace", {});
    await give(bar, "run-1", "text", { text: "The parser waits for the lexer." });
    expect(runView().querySelector("[data-plan-replaced]")?.textContent).toBe(
      "Dispatch replaced the first answer."
    );
  } finally {
    bar.restore();
    restoreParseWorker();
  }
});

test("a replaced answer that the planner's question follows says once that Dispatch replaced it", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: "The parser waits for the printer." });
    await give(bar, "run-1", "replace", {});
    await give(bar, "run-1", "text", { text: "The parser waits for the lexer." });
    await give(bar, "run-1", "reply", {
      text: "The parser waits for the lexer.",
      // biome-ignore lint/suspicious/noThenProperty: the reply frame's field that says a plan follows, never a thenable
      then: "plan",
    });
    await give(bar, "run-1", "reply", { text: "Which issue do you mean?" });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(runView().querySelectorAll("[data-plan-answer]")).toHaveLength(2);
    expect(runView().querySelectorAll("[data-plan-replaced]")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("an answer whose source the person lost leaves the run, streamed or whole", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: "The parser waits for the lexer." });
    await give(bar, "run-1", "reply", {
      text: "The parser waits for the lexer.",
      // biome-ignore lint/suspicious/noThenProperty: the reply frame's field that says a plan follows, never a thenable
      then: "plan",
    });
    expect(runView().textContent).toContain("lexer");
    await give(bar, "run-1", "replace", { blocks: true });
    await give(bar, "run-1", "reply", {
      text: "You can no longer see something this answer was made from.",
    });
    expect(runView().textContent).not.toContain("lexer");
    expect(runView().querySelector("[data-plan-answer]")).toBeNull();
  } finally {
    bar.restore();
  }
});

function watchRunTiming() {
  const clock = { now: 1_000 };
  const now = spyOn(performance, "now").mockImplementation(() => clock.now);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  return {
    clock,
    marks: () =>
      mark.mock.calls
        .filter(([name]) => name === TIMING_MARK.modelAid)
        .map(([, context]) => context),
    restore: () => {
      now.mockRestore();
      mark.mockRestore();
    },
  };
}

test("a change request sends one bar-plan action, timed from the press to its first plan row", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  try {
    await startRun(bar);
    expect(watch.marks()).toEqual([]);
    watch.clock.now = 1_900;
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    expect(planRowElement(0)).toBeTruthy();
    expect(watch.marks()).toEqual([
      { aid: "bar-plan", first_word_ms: 900, outcome: "shown", whole_ms: 900 },
    ]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a plan with no rows is not a shown plan, so it sends no bar-plan time", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  try {
    await startRun(bar);
    watch.clock.now = 1_900;
    await showPlan(bar, changePlan([]));
    await tick(700, 100);
    expect(watch.marks()).toEqual([]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a change request the bar answers with words sends one bar-plan action, answered, with no time", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "call", { label: "Read DEMO-15" });
    await give(bar, "run-1", "text", { text: "DEMO-15 is P2 already." });
    await give(bar, "run-1", "reply", { text: "DEMO-15 is P2 already." });
    expect(watch.marks()).toEqual([]);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "answered" }]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a change request whose run cannot start sends one bar-plan action, failed", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  bar.answers.set("POST /api/v2/going-runs", () =>
    Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "the database is away" }))
  );
  try {
    await startRun(bar);
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "failed" }]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a change request left before its run starts sends one bar-plan action, abandoned", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  const make = bar.answers.get("POST /api/v2/going-runs");
  let release = () => {};
  bar.answers.set(
    "POST /api/v2/going-runs",
    (body) =>
      new Promise((resolve) => {
        release = () => resolve(make?.(body));
      })
  );
  try {
    await startRun(bar);
    await bar.user.keyboard("{Escape}");
    await flush();
    release();
    await flush();
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "abandoned" }]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a follow-up is timed from its press, through the earlier change's end and a new start of the conversation", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  const make = bar.answers.get("POST /api/v2/going-runs");
  let first = true;
  bar.answers.set("POST /api/v2/going-runs", (body) => {
    const continues =
      typeof body === "object" && body !== null ? Reflect.get(body, "continues") : undefined;
    if (continues !== undefined && !first) {
      throw new ApiError(409, {
        code: "GOING_RUN_NOT_LATEST",
        error: "continue the conversation from its newest run",
      });
    }
    first = false;
    return make?.(body);
  });
  let release = () => {};
  bar.answers.set(
    "PUT /api/v2/going-runs/run-1/state",
    () =>
      new Promise((resolve) => {
        release = () => resolve({ ...runOf(bar, "run-1"), state: "stopped" });
      })
  );
  try {
    await startRun(bar);
    watch.clock.now = 1_900;
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    watch.clock.now = 5_000;
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    watch.clock.now = 5_600;
    release();
    await flush();
    watch.clock.now = 6_500;
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    expect(watch.marks()).toEqual([
      { aid: "bar-plan", first_word_ms: 900, outcome: "shown", whole_ms: 900 },
      { aid: "bar-plan", first_word_ms: 1_500, outcome: "shown", whole_ms: 1_500 },
    ]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a follow-up refused because the earlier change would not end sends one bar-plan action, failed", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/state", () =>
    Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "the database is away" }))
  );
  try {
    await startRun(bar);
    watch.clock.now = 1_900;
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    await typeWords(bar, "and DEMO-16 too");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(watch.marks()).toEqual([
      { aid: "bar-plan", first_word_ms: 900, outcome: "shown", whole_ms: 900 },
      { aid: "bar-plan", outcome: "failed" },
    ]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

function holdEarlierStop(bar: ReturnType<typeof openBar>) {
  const held = Promise.withResolvers<ChangeRun>();
  bar.answers.set("PUT /api/v2/going-runs/run-1/state", () => held.promise);
  return {
    refuse: () =>
      held.reject(new ApiError(503, { code: "UNAVAILABLE", error: "the database is away" })),
    release: () => {
      const run = bar.runs.get("run-1");
      if (run !== undefined) held.resolve({ ...run, state: "stopped" });
    },
  };
}

async function followUpWhileHeld(
  bar: ReturnType<typeof openBar>,
  watch: ReturnType<typeof watchRunTiming>
) {
  await startRun(bar);
  watch.clock.now = 1_900;
  await showPlan(bar, changePlan(threeRows));
  await tick(700, 100);
  await typeWords(bar, "and DEMO-16 too");
  await bar.user.keyboard("{Enter}");
  await flush();
}

const FIRST_PLAN_SHOWN = {
  aid: "bar-plan",
  first_word_ms: 900,
  outcome: "shown",
  whole_ms: 900,
} as const;

test("a follow-up whose bar closes while the earlier change stops ends abandoned, and the stop's end starts nothing", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  const stop = holdEarlierStop(bar);
  try {
    await followUpWhileHeld(bar, watch);
    expect(watch.marks()).toEqual([FIRST_PLAN_SHOWN]);
    bar.reopen();
    await flush();
    const marks = [FIRST_PLAN_SHOWN, { aid: "bar-plan", outcome: "abandoned" } as const];
    expect(watch.marks()).toEqual(marks);
    stop.release();
    await flush();
    expect(watch.marks()).toEqual(marks);
    expect(runsStarted(bar)).toHaveLength(1);
  } finally {
    stop.release();
    bar.restore();
    watch.restore();
  }
});

for (const [ending, after] of [
  ["release", "a stop that ends after it starts nothing"],
  ["refuse", "a stop that fails after it marks nothing"],
] as const) {
  test(`a follow-up left with Escape while the earlier change stops ends abandoned, and ${after}`, async () => {
    const watch = watchRunTiming();
    const bar = openBar();
    const stop = holdEarlierStop(bar);
    try {
      await startRun(bar);
      await typeWords(bar, "and DEMO-16 too");
      await bar.user.keyboard("{Enter}");
      await flush();
      await bar.user.keyboard("{Escape}");
      await flush();
      const left = { aid: "bar-plan", outcome: "abandoned" } as const;
      expect(watch.marks()).toEqual([left, left]);
      stop[ending]();
      await flush();
      expect(watch.marks()).toEqual([left, left]);
      expect(runsStarted(bar)).toHaveLength(1);
    } finally {
      stop.release();
      bar.restore();
      watch.restore();
    }
  });
}

test("a change request stopped with its Stop before the server names the run sends one bar-plan action, stopped", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  const held = Promise.withResolvers<void>();
  bar.answers.set("POST /api/v2/going-runs", async (body: unknown) => {
    await held.promise;
    return starts(body);
  });
  try {
    await startRun(bar);
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "stopped" }]);
    held.resolve();
    await flush();
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "stopped" }]);
  } finally {
    held.resolve();
    bar.restore();
    watch.restore();
  }
});

test("a change request answered with words before a plan that never comes sends one bar-plan action, answered, when its run ends", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "reply", {
      text: "Two are open.",
      // biome-ignore lint/suspicious/noThenProperty: the reply frame's field that says a plan follows, never a thenable
      then: "plan",
    });
    expect(runView().textContent).toContain("Two are open.");
    expect(watch.marks()).toEqual([]);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "answered" }]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a change request that fails before its plan sends one bar-plan action, failed, with no time", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "failed", stop_reason: "CALL_FAILED" });
    await give(bar, "run-1", "end", { offers: [], reason: "CALL_FAILED", state: "failed" });
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "failed" }]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a change request the person stopped sends one bar-plan action, stopped, with no time", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "stopped", stop_reason: "STOPPED" });
    await give(bar, "run-1", "end", { offers: [], reason: "STOPPED", state: "stopped" });
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "stopped" }]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("a change request left with Escape before its plan sends one bar-plan action, abandoned", async () => {
  const watch = watchRunTiming();
  const bar = openBar();
  try {
    await startRun(bar);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(watch.marks()).toEqual([{ aid: "bar-plan", outcome: "abandoned" }]);
  } finally {
    bar.restore();
    watch.restore();
  }
});

test("Escape while it works stops the run and gives back the typed words", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([{ state: "stopped" }]);
    expect(screen.queryByTestId("plan-run")).toBeNull();
    expect(box().value).toBe(ASKED);
    expect(document.getElementById(DO_ROW)).not.toBeNull();
    expect(bar.onClose).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("words typed while a plan waits stop the run without rejecting its request, then start a follow-up", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await bar.user.paste("only the priority");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([]);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([{ state: "stopped" }]);
    expect(writes(bar, "POST", "/api/v2/going-runs").at(-1)).toEqual(
      expect.objectContaining({ continues: "run-1", words: "only the priority" })
    );
  } finally {
    bar.restore();
  }
});

test("Reject ends the plan with nothing changed", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () => {
    const rejected = changePlan(threeRows, { state: "rejected" });
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: rejected,
      state: "stopped",
      stop_reason: "PLAN_REJECTED: the person rejected the plan",
    });
    return rejected;
  });
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Reject" }));
    await flush();
    expect(runView().textContent).toContain("Plan · rejected");
    expect(runView().textContent).toContain("Nothing changed.");
    expect(runView().textContent).not.toContain("PLAN_REJECTED");
  } finally {
    bar.restore();
  }
});

test("a failed run says one sentence, never its code, and offers one action", async () => {
  const bar = openBar();
  const reason = "MODEL_REFUSED: the model refused";
  try {
    await startRun(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "failed", stop_reason: reason });
    await give(bar, "run-1", "end", { offers: [], reason, state: "failed" });
    expect(runView().textContent).toContain("The model refused to answer.");
    expect(runView().textContent).not.toContain("MODEL_REFUSED");
    await bar.user.click(within(runView()).getByRole("button", { name: "Try again" }));
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs").at(-1)).toEqual(
      expect.objectContaining({ continues: "run-1", words: ASKED })
    );
  } finally {
    bar.restore();
  }
});

test("a start refused for want of a sign-in says so in words", async () => {
  const bar = openBar();
  bar.answers.set("POST /api/v2/going-runs", () => {
    throw new ApiError(403, {
      code: "RUN_NEEDS_PERSON_CREDENTIAL",
      error: "run needs a person credential",
    });
  });
  try {
    await startRun(bar);
    expect(runView().textContent).toContain("Changes need your own sign-in in this browser.");
    expect(runView().textContent).not.toContain("RUN_NEEDS_PERSON_CREDENTIAL");
  } finally {
    bar.restore();
  }
});

test("↑ from the empty box walks into the ticks, Space ticks, and Escape returns to the box", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await bar.user.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(ticks()[2] as HTMLElement);
    await bar.user.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(ticks()[1] as HTMLElement);
    await bar.user.keyboard(" ");
    await flush();
    expect(ticks().map((one) => one.getAttribute("aria-checked"))).toEqual([
      "true",
      "false",
      "false",
    ]);
    await bar.user.keyboard("{Escape}");
    expect(document.activeElement).toBe(box());
    expect(bar.onClose).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Approve 1 change" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("every way to approve waits 600 ms after a plan or a new version of it shows: the box, Approve and a tick", async () => {
  const bar = openBar();
  const moved = [
    planRow(0, { before: { priority: 2, priority_from: null, resolved_priority: 2 } }),
    ...threeRows.slice(1),
  ];
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", (body) =>
    Reflect.get(body as object, "version") === "v1"
      ? changePlan(moved, { version: "v2" })
      : changePlan(moved, { state: "approved", version: "v2" })
  );
  const versions = () =>
    writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review").map((body) =>
      Reflect.get(body as object, "version")
    );
  const everyWay = async () => {
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await focusOn(ticks()[0]);
    await bar.user.keyboard("{Enter}");
    await focusOn(box());
    await bar.user.keyboard("{Enter}");
    await flush();
  };
  try {
    await startRun(bar);
    await showPlan(bar, changePlan(threeRows));
    await everyWay();
    expect(versions()).toEqual([]);
    await tick(600, 100);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(versions()).toEqual(["v1"]);
    expect(planRowElement(0).textContent).toContain("Changed since the plan");
    await everyWay();
    expect(versions()).toEqual(["v1"]);
    await tick(600, 100);
    await focusOn(ticks()[0]);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(versions()).toEqual(["v1", "v2"]);
  } finally {
    bar.restore();
  }
});

test("Approve says it is not ready until a plan or a new version of it has shown for 600 ms", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(
      [
        planRow(0, { before: { priority: 2, priority_from: null, resolved_priority: 2 } }),
        ...threeRows.slice(1),
      ],
      { version: "v2" }
    )
  );
  const refused = () =>
    screen.getByRole("button", { name: "Approve 3 changes" }).getAttribute("aria-disabled");
  try {
    await startRun(bar);
    await showPlan(bar, changePlan(threeRows));
    expect(refused()).toBe("true");
    await tick(300, 50);
    expect(refused()).toBe("true");
    await tick(200, 50);
    expect(refused()).not.toBe("true");
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(planRowElement(0).textContent).toContain("Changed since the plan");
    expect(refused()).toBe("true");
    await tick(600, 100);
    expect(refused()).not.toBe("true");
  } finally {
    bar.restore();
  }
});

test("a held Enter does not approve, in the box or on a tick", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await pressRepeatedEnter(box());
    await pressRepeatedEnter(ticks()[0] as HTMLElement);
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([]);
    expect(screen.getByRole("region", { name: "Plan" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a question marks the Ask line on top, and Enter hands it to the panel", async () => {
  const bar = openBar({ asks: true, hits: [astrolabe] });
  try {
    await bar.user.click(box());
    await bar.user.paste("what is left of the astrolabe history");
    await flush();
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-ask");
    expect(screen.getByTestId("search-keyboard-hints").textContent).toContain("to ask");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(runsStarted(bar)).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
    expect(panelState().taking).toMatchObject({
      kind: "ask",
      line: "ask",
      words: "what is left of the astrolabe history",
    });
  } finally {
    resetPanel();
    bar.restore();
  }
});

test("searched words keep Ask on top unmarked: Enter opens the first hit, and one arrow up marks Ask", async () => {
  const bar = openBar({ asks: true, hits: [astrolabe] });
  try {
    await bar.user.click(box());
    await bar.user.paste("astrolabe");
    await flush();
    expect(screen.getAllByRole("option")[0]?.id).toBe("search-option-ask");
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-issue-DEMO-3");
    await bar.user.keyboard("{ArrowUp}");
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-ask");
    await bar.user.keyboard("{ArrowDown}{Enter}");
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
    expect(runsStarted(bar)).toEqual([]);
  } finally {
    bar.restore();
  }
});

test("with Ask marked, the bar says nothing about search forms the person did not use", async () => {
  const bar = openBar({ asks: true, hits: [astrolabe] });
  const forms = () => screen.queryByRole("list", { name: "What the words can do" });
  try {
    await bar.user.click(box());
    await bar.user.paste('what does "astrolabe history" cover');
    await flush();
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-ask");
    expect(forms()).toBeNull();
    await bar.user.clear(box());
    await bar.user.paste('"astrolabe history"');
    await flush();
    expect(forms()).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("the request is the run's heading in its own words, and a moving mark shows the work until the plan comes", async () => {
  const bar = openBar();
  const working = () => runView().querySelector("[data-plan-working]");
  try {
    await startRun(bar);
    const heading = within(runView()).getByRole("heading");
    expect(heading.textContent).toBe(ASKED);
    expect(heading.className).not.toMatch(/font-(medium|semibold|bold)/u);
    expect(working()?.querySelector("[data-plan-spinner]")).not.toBeNull();
    await give(bar, "run-1", "call", { label: "Read DEMO-15" });
    expect(working()?.textContent).toBe("Working…");
    await showPlan(bar, changePlan(threeRows));
    expect(working()).toBeNull();
    expect(runView().querySelector("[data-plan-steps] p")?.textContent).toBe("Steps1 step");
    expect(within(runView()).getByRole("heading").textContent).toBe(ASKED);
  } finally {
    bar.restore();
  }
});

test("a new issue's row is one line of fields, its title to edit beside its project and parent, with the rest as chips", async () => {
  const bar = openBar();
  const filed = planRow(0, {
    after: { assignee: "ana@example.com", parent: "DEMO-1", priority: 1, title: "Parse footnotes" },
    before: null,
    class: "create_plain",
    fields: ["issue"],
    issue: undefined,
    item: "DEMO",
  });
  try {
    await planSeen(bar, changePlan([filed]));
    const fields = planRowElement(0).querySelector<HTMLElement>("[data-plan-fields]");
    if (fields === null) throw new Error("the new issue has no line of fields");
    expect(
      within(fields).getByRole<HTMLInputElement>("textbox", {
        name: "Title of the new issue in row 1",
      }).value
    ).toBe("Parse footnotes");
    expect(fields.textContent).toContain("ProjectDEMO");
    expect(fields.textContent).toContain("ParentDEMO-1Footnotes in documents");
    expect(fields.textContent).toContain("P1");
    expect(fields.textContent).toContain("ana@example.com");
    expect(screen.getByRole("button", { name: "Approve 1 change" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("while the plan lands the row being made carries the moving mark, and once it ran Undo stands where Approve stood", async () => {
  const bar = openBar();
  const approved = threeRows.map((row) => ({ ...row, state: "approved" as const }));
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(approved, { state: "approved" })
  );
  const marks = () => [0, 1, 2].map((row) => planRowElement(row).getAttribute("data-plan-mark"));
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    const landing = [{ ...approved[0], state: "done" as const }, approved[1], approved[2]];
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(landing as PlanRow[], { state: "approved" }),
      state: "working",
    });
    await give(bar, "run-1", "row", { plan: 1, row: 0 });
    expect(marks()).toEqual(["done", "running", "waiting"]);
    expect(planRowElement(1).querySelector("[data-plan-spinner]")).not.toBeNull();
    expect(planFoot().textContent).toContain("Making the changes…");
    expect(screen.getByRole("region", { name: "Plan" }).textContent).toContain("1 of 3 made");

    const landed = landing.map((row) => ({
      ...row,
      created: row.row === 1 ? "DEMO-41" : undefined,
      state: "done" as const,
    }));
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(landed as PlanRow[], { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(marks()).toEqual(["done", "done", "done"]);
    expect(within(planFoot()).getByRole("button", { name: "Undo" })).toBeTruthy();
    expect(planFoot().textContent).toContain("Made 3 changes");
    expect(screen.queryByRole("button", { name: /^Approve/ })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a row the server marks as not undoable says so before approval, and one it marks undoable does not", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        { ...comment, undoable: false },
        { ...message, undoable: true },
        { ...planRow(2), undoable: true },
      ])
    );
    expect(planRowElement(0).querySelector("[data-plan-chips]")?.textContent).toBe(
      "Cannot be undone"
    );
    expect(planRowElement(1).textContent).not.toContain("Cannot be undone");
    expect(planRowElement(2).textContent).not.toContain("Cannot be undone");
  } finally {
    bar.restore();
  }
});

test("a row that names where its value came from shows the record and the words it read", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        {
          ...planRow(0),
          source: {
            field: "description",
            record: "DEMO-12",
            words: "When run 3 passes, move DEMO-15 to Todo.",
          },
        },
        { ...planRow(1), source: { record: "DEMO-12", words: "Close it when done." } },
        planRow(2),
      ])
    );
    const first = planRowElement(0).querySelector("[data-plan-source]");
    expect(first?.textContent).toBe(
      "from DEMO-12's description“When run 3 passes, move DEMO-15 to Todo.”"
    );
    expect(within(first as HTMLElement).getByRole("link", { name: "DEMO-12" })).toBeTruthy();
    expect(first?.firstElementChild?.childNodes).toHaveLength(1);
    expect(planRowElement(1).querySelector("[data-plan-source]")?.textContent).toBe(
      "from DEMO-12“Close it when done.”"
    );
    expect(planRowElement(2).querySelector("[data-plan-source]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a comment's and a message's words are edited in the plan and go with the approval, and the message says it cannot be undone", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan([comment, message], { state: "approved" })
  );
  try {
    await planSeen(bar, changePlan([comment, message]));
    expect(planRowElement(0).textContent).toContain("Comment on “Export the board as CSV” DEMO-15");
    expect(
      within(planRowElement(0)).getByRole<HTMLTextAreaElement>("textbox", { name: "The comment" })
        .value
    ).toBe("Keep the handle in view.");
    expect(planRowElement(0).textContent).not.toContain("Cannot be undone");
    expect(planRowElement(1).querySelector("[data-plan-chips]")?.textContent).toBe(
      "Cannot be undoneDelivery: Aside"
    );
    const words = within(planRowElement(1)).getByRole("textbox", { name: "The message" });
    await bar.user.clear(words);
    await bar.user.type(words, "Put it first.");
    await bar.user.click(screen.getByRole("button", { name: "Approve 2 changes" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([
      expect.objectContaining({
        rows: [
          { row: 0, tick: true },
          { row: 1, tick: true, values: { body: "Put it first." } },
        ],
      }),
    ]);
  } finally {
    bar.restore();
  }
});

test("rows Undo reversed wear the undo mark, a sent message says it stays sent, and the plan says what was undone", async () => {
  const bar = openBar();
  const done = [
    { ...comment, state: "done" as const },
    { ...message, state: "done" as const },
  ];
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => {
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), undoable: false });
    return {
      lines: [{ fields: [{ field: "comment", message: "reversed", ok: true }], plan: 1, row: 0 }],
      run: "run-1",
    };
  });
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(done, { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("undone");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("done");
    expect(planRowElement(1).textContent).toContain("Sent, not undone");
    expect(within(planRowElement(1)).queryByRole("textbox")).toBeNull();
    expect(planRowElement(1).textContent).toContain("Put the back-link first.");
    expect(screen.getByRole("region", { name: "Plan" }).textContent).toContain(
      "Plan · undone in part"
    );
    expect(planFoot().textContent).toBe("Undone 1 of 2 changes");
  } finally {
    bar.restore();
  }
});

test("a document change gives its summary, and its lines out and in under Show the change", async () => {
  const bar = openBar();
  const edited = planRow(0, {
    after: {
      diff: "@@ -1 +1 @@\n-Old line.\n+New line.",
      summary: "Puts the new line in.",
      title: "Suggest an edit of spec.md",
    },
    before: { version: 2 },
    class: "document",
    fields: ["document"],
    item: "artifact-1",
    tool: "dispatch_suggest",
  });
  try {
    await planSeen(bar, changePlan([edited]));
    const row = planRowElement(0);
    expect(row.textContent).toContain(
      "Suggest an edit of spec.md on “Export the board as CSV” DEMO-15"
    );
    expect(row.textContent).toContain("Puts the new line in.");
    const shown = row.querySelector("details");
    expect(shown?.open).toBe(false);
    expect(shown?.querySelector("summary")?.textContent).toBe(
      "Show the change: 1 line out, 1 line in"
    );
    expect(shown?.querySelector("del")?.textContent).toBe("Old line.");
    expect(shown?.querySelector("ins")?.textContent).toBe("New line.");
  } finally {
    bar.restore();
  }
});

test("a question from the bar is said beside the drawn mark, and the box asks for the answer", async () => {
  const bar = openBar();
  try {
    await startRun(bar, "close this");
    await give(bar, "run-1", "reply", { text: "Which issue do you mean?" });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(box().placeholder).toBe("Answer, or say what to change…");
    const said = within(runView()).getByText("Which issue do you mean?", {
      selector: "p:not([role])",
    });
    expect(said.closest("[data-plan-answer]")?.querySelector("svg")).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("the search Filter leaves the box while a run is open", async () => {
  const bar = openBar();
  try {
    expect(screen.getByRole("button", { name: "Filter" })).toBeTruthy();
    await startRun(bar);
    expect(screen.queryByRole("button", { name: "Filter" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a new issue's title box is as wide as its words, and a crowded line shortens the parent to its key", async () => {
  const bar = openBar();
  const filed = (row: number, title: string, more: Record<string, unknown> = {}) =>
    planRow(row, {
      after: { parent: "DEMO-1", title, ...more },
      before: null,
      class: "create_plain",
      fields: ["issue"],
      issue: undefined,
      item: "DEMO",
    });
  const long = "Quote every field that holds a comma in the CSV export";
  const parentTitle = (row: number) =>
    [...planRowElement(row).querySelectorAll("[data-plan-fields] span")].find(
      (span) => span.textContent === "Footnotes in documents"
    );
  try {
    await planSeen(
      bar,
      changePlan([
        filed(0, "Parse footnotes"),
        filed(1, long),
        filed(2, "Fix page breaks in PDF export", { assignee: "bo@example.com", priority: 1 }),
      ])
    );
    expect(planRowElement(1).querySelector("[data-plan-title-width]")?.textContent).toBe(long);
    expect(parentTitle(0)?.className).toContain("md:not-sr-only");
    expect(parentTitle(1)?.className).toBe("sr-only");
    expect(parentTitle(2)?.className).toBe("sr-only");
  } finally {
    bar.restore();
  }
});

test("a filed issue's chips end its sentence, and an assignee who is the asker is left out", async () => {
  const bar = openBar();
  const filed = (row: number, assignee: string) => ({
    ...planRow(row, {
      after: { assignee, parent: "DEMO-1", title: `Child ${row + 1}` },
      before: null,
      class: "create_plain",
      fields: ["issue"],
      issue: undefined,
      item: "DEMO",
    }),
    created: `DEMO-${41 + row}`,
    state: "done" as const,
  });
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan([filed(0, "ana@example.com"), filed(1, "bo@example.com")], {
        state: "done",
      }),
      state: "done",
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planRowElement(0).textContent).not.toContain("ana@example.com");
    const sentence = planRowElement(1).querySelector("p");
    expect(sentence?.textContent).toContain("Assignee: bo@example.com");
    expect(planRowElement(1).querySelector("[data-plan-chips]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a plan whose only row is a sent message says nothing was undone after Undo", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => {
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), undoable: false });
    return { lines: [{ fields: [], plan: 1, row: 0 }], run: "run-1" };
  });
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan([{ ...message, row: 0, state: "done" as const }], { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    expect(screen.getByRole("region", { name: "Plan" }).textContent).toContain("Plan · not undone");
    expect(planFoot().textContent).toBe("Nothing undone");
  } finally {
    bar.restore();
  }
});

test("an issue key inside a row's sentence keeps the sentence's line height on a touch screen", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    const keys = [...planRowElement(0).querySelectorAll("a")];
    expect(keys.length).toBeGreaterThan(0);
    for (const key of keys) expect(key.className).toContain("dispatch-inline-link");
  } finally {
    bar.restore();
  }
});

test("a new issue's title stands on the baseline of its project and parent, and on a phone takes its own line above them", async () => {
  const bar = openBar();
  const filed = planRow(0, {
    after: { assignee: "bo@example.com", parent: "DEMO-1", priority: 1, title: "Parse footnotes" },
    before: null,
    class: "create_plain",
    fields: ["issue"],
    issue: undefined,
    item: "DEMO",
  });
  try {
    await planSeen(bar, changePlan([filed]));
    const measure = planRowElement(0).querySelector<HTMLElement>("[data-plan-title-width]");
    expect(measure?.className.split(" ")).toContain("border-x");
    expect(measure?.className.split(" ")).not.toContain("border");
    expect(measure?.parentElement?.className.split(" ")).toContain("basis-full");
    const line = planRowElement(0).querySelector<HTMLElement>("[data-plan-field-line]");
    expect(line?.textContent).toBe(
      "ProjectDEMOParentDEMO-1Footnotes in documentsPriority: P1Assignee: bo@example.com"
    );
    expect(
      line?.contains(
        within(planRowElement(0)).getByRole("textbox", {
          name: "Title of the new issue in row 1",
        })
      )
    ).toBe(false);
  } finally {
    bar.restore();
  }
});

test("a request cut at four lines opens in full with a tap on its words, and closes again", async () => {
  const bar = openBar();
  const scrollHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
  const clientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this.tagName === "H2" ? 200 : 0;
    },
  });
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this.tagName === "H2" && this.className.includes("line-clamp-4") ? 80 : 200;
    },
  });
  try {
    await startRun(bar);
    const heading = within(runView()).getByRole("heading");
    expect(heading.className).toContain("line-clamp-4");
    await bar.user.click(within(runView()).getByRole("button", { name: "Show the whole request" }));
    expect(heading.className).not.toContain("line-clamp-4");
    const open = within(runView()).getByRole("button", { name: "Show less of the request" });
    expect(open.getAttribute("aria-expanded")).toBe("true");
    await bar.user.click(open);
    expect(heading.className).toContain("line-clamp-4");
  } finally {
    if (scrollHeight !== undefined)
      Object.defineProperty(HTMLElement.prototype, "scrollHeight", scrollHeight);
    if (clientHeight !== undefined)
      Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
    bar.restore();
  }
});
