import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError, api } from "../../../api/client";
import type { SearchResult } from "../../../api/types";
import { appKeymap } from "../../../hooks/keymap";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { recordRecent } from "../../search/recents";
import { searchAnswer } from "../../search/search-fixture";
import { panelState, resetPanel } from "../panel/panel-store";
import {
  ASKED,
  ASKER,
  answered,
  astrolabe,
  type Bar,
  box,
  comment,
  DO_ROW,
  flush,
  focusOn,
  give,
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
import { callRow, changePlan, newIssueCall, planRow } from "./plan-fixture";
import type { PlanRow } from "./run-api";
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
        mode: "ask",
        words: ASKED,
      },
    ]);
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(runView().textContent).toContain(ASKED);
    expect(runView().textContent).toContain("Thinking… 0 s");
    expect(box().placeholder).toBe("Ask a follow-up…");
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
    expect(plan.textContent).toContain("File 1 issue and change DEMO-15");
    expect(ticks().map((one) => one.getAttribute("aria-label"))).toEqual([
      "Set the priority of “Export the board as CSV” DEMO-15",
      "File a new issue in DEMO",
      "Move “Export the board as CSV” DEMO-15",
    ]);
    expect(planRowElement(2).textContent).not.toMatch(/after 2|Needs the change above/u);
    expect(within(runView()).getByRole("status").textContent).toBe("Plan: 3 changes on 2 issues");
    expect(runView().querySelector("[data-plan-working]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("other words put the first hit on top, with Do below it, where Enter opens the hit", async () => {
  const bar = openBar({ hits: [astrolabe] });
  try {
    await typeWords(bar, "astrolabe history");
    const options = screen.getAllByRole("option");
    expect(options[0]?.id).toBe("search-option-issue-DEMO-3");
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    expect(options.map((one) => one.id)).toContain(DO_ROW);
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

test("an issue whose title is the words leads the hits and is chosen, with Do below it", async () => {
  const bar = openBar({ hits: [astrolabe, drawer] });
  try {
    await typeWords(bar, "close the sextant drawer");
    const options = screen.getAllByRole("option");
    expect(options[0]?.textContent).toContain("DEMO-4");
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    expect(options.findIndex((one) => one.id === DO_ROW)).toBeGreaterThan(0);
  } finally {
    bar.restore();
  }
});

function slowSearch(hits: readonly SearchResult[]): { readonly answer: () => Promise<void> } {
  const searched = Promise.withResolvers<void>();
  (api.search as unknown as Mock<typeof api.search>).mockImplementation(async () => {
    await searched.promise;
    return searchAnswer([...hits]);
  });
  return {
    answer: async () => {
      await act(async () => searched.resolve());
      await flush();
    },
  };
}

test("an exact issue title arriving after the Do row led takes the top and the choice, and Enter opens it", async () => {
  const bar = openBar({ hits: [drawer] });
  const search = slowSearch([drawer]);
  try {
    await pasteWords(bar, "close the sextant drawer");
    await tick(600, 50);
    expect(screen.getAllByRole("option")[0]?.id).toBe(DO_ROW);
    expect(screen.getAllByRole("option")[0]?.getAttribute("aria-selected")).toBe("true");
    await search.answer();
    const options = screen.getAllByRole("option");
    expect(options[0]?.textContent).toContain("DEMO-4");
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    expect(options.findIndex((one) => one.id === DO_ROW)).toBeGreaterThan(0);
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
  const search = slowSearch([drawer]);
  try {
    await pasteWords(bar, "close the sextant drawer");
    await tick(600, 50);
    await bar.user.keyboard("{ArrowDown}{ArrowUp}");
    expect(screen.getAllByRole("option")[0]?.id).toBe(DO_ROW);
    expect(screen.getAllByRole("option")[0]?.getAttribute("aria-selected")).toBe("true");
    await search.answer();
    expect(box().getAttribute("aria-activedescendant")).toBe(DO_ROW);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs").map(wordsOf)).toEqual([
      "close the sextant drawer",
    ]);
  } finally {
    bar.restore();
  }
});

test("an action whose name starts with the words leads, with Do below it, and Enter picks it", async () => {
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
    expect(options[0]?.id).toBe("search-option-action-global-focus-pane");
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    expect(options.findIndex((one) => one.id === DO_ROW)).toBeGreaterThan(0);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
    unregister();
  }
});

test("a question puts Ask on top with answers and the first hit without them, and Do stays below", async () => {
  for (const [asks, first] of [
    [true, "search-option-ask"],
    [false, "search-option-issue-DEMO-3"],
  ] as const) {
    const bar = openBar({ asks, hits: [astrolabe] });
    try {
      await typeWords(bar, "who owns the astrolabe");
      const options = screen.getAllByRole("option").map((one) => one.id);
      expect(options[0]).toBe(first);
      expect(options.indexOf(DO_ROW)).toBeGreaterThan(0);
    } finally {
      bar.restore();
    }
  }
});

test("the card has a head with the request on one line, a You bubble, folded steps and a Close", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "call", { label: "Read DEMO-15" });
    await showPlan(bar, changePlan(threeRows));
    await tick(700, 100);
    const head = document.querySelector("[data-plan-head]");
    if (head === null) throw new Error("the card has no head");
    expect(head.querySelector("h2")?.textContent).toBe(ASKED);
    expect(head.querySelector("h2")?.className.split(" ")).toContain("truncate");
    const turn = runView().querySelector<HTMLElement>("[data-plan-turn]");
    expect(turn?.textContent).toContain(`You${ASKED}`);
    const steps = runView().querySelector<HTMLElement>("[data-plan-steps]");
    if (steps === null) throw new Error("the card shows no steps");
    const fold = within(steps).getByRole("button", { name: "read 1 item, proposed a plan" });
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    expect(steps.querySelector("ul")).toBeNull();
    await bar.user.click(fold);
    expect(fold.getAttribute("aria-expanded")).toBe("true");
    expect(steps.querySelector("ul")?.textContent).toContain("Read DEMO-15");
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
          arguments: {
            body: { project: "DEMO", title: "Parse footnotes" },
            method: "POST",
            path: "/api/v2/issues",
          },
          editable: ["title"],
          fields: ["issue"],
          issue: undefined,
          item: "DEMO",
        }),
      ])
    );
    const fields = planRowElement(0).querySelector("[data-plan-fields]");
    const measure = fields?.querySelector("[data-plan-title-width]");
    expect(measure?.className).toContain("max-w-full");
    expect(measure?.parentElement?.className).toContain("max-w-full");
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
      "The plan changed before your approval, and nothing was approved. Read each row marked \u201cChanged since the plan\u201d, then approve again."
    );
  } finally {
    bar.restore();
  }
});

test("a waiting plan's foot holds Approve and Discard and no other words", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    expect(
      within(planFoot())
        .getAllByRole("button")
        .map((button) => button.textContent)
    ).toEqual(["Approve 3 changes", "Discard"]);
    expect(planFoot().textContent).not.toContain("Nothing changes until you approve.");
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
        ? {
            ...row,
            reason: "The issue changed while Dispatch wrote it",
            retry: true,
            state: "failed" as const,
          }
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
    expect(
      within(planRowElement(2)).queryByRole("button", { name: "Say what to do instead" })
    ).toBeNull();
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
      "Not made, 2 changes: Set the priority of “Export the board as CSV” DEMO-15; Move “Export the board as CSV” DEMO-15."
    );
    expect(planRowElement(0).textContent).toContain("The issue is closed");
    expect(
      within(planRowElement(1)).queryByRole("button", { name: "Say what to do instead" })
    ).toBeNull();
    await bar.user.click(
      within(planRowElement(2)).getByRole("button", { name: "Say what to do instead" })
    );
    expect(document.activeElement).toBe(box());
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

test("a new issue's spec is under its title and project, closed, and a reader who lost a source reads it hidden", async () => {
  const spec = "Read each card move aloud.\n\nSay the column it lands in.";
  const hidden = "You can no longer see something this answer was made from.";
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        newIssueCall(0, { spec, title: "Keyboard: announce card moves" }),
        newIssueCall(1, { title: "Keyboard: move a card up and down" }),
        newIssueCall(2, { spec: hidden, title: "Keyboard: move a card to another column" }),
      ])
    );
    const part = planRowElement(0).querySelector<HTMLDetailsElement>("[data-plan-spec]");
    if (part === null) throw new Error("the new issue's row shows no spec");
    expect(part.tagName).toBe("DETAILS");
    expect(part.hasAttribute("open")).toBe(false);
    expect(part.querySelector("summary")?.textContent).toBe("The whole spec");
    expect(part.querySelector("textarea")?.value).toBe(spec);
    const fields = planRowElement(0).querySelector("[data-plan-fields]");
    expect(
      fields === null ? 0 : fields.compareDocumentPosition(part) & Node.DOCUMENT_POSITION_FOLLOWING
    ).not.toBe(0);
    expect(planRowElement(1).querySelector("[data-plan-spec]")).toBeNull();
    expect(
      planRowElement(2).querySelector<HTMLTextAreaElement>("[data-plan-spec] textarea")?.value
    ).toBe(hidden);
  } finally {
    bar.restore();
  }
});

test("a new issue's edited spec goes with the approval, and a spec no review may change is read alone", async () => {
  const bar = openBar();
  const rows = [
    newIssueCall(0, { spec: "The parser reads CSV rows.", title: "Parser" }),
    newIssueCall(
      1,
      { spec: "The writer writes PDF pages.", title: "Writer" },
      { editable: ["title"] }
    ),
  ];
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(rows, { state: "approved" })
  );
  try {
    await planSeen(bar, changePlan(rows));
    expect(planRowElement(1).querySelector("[data-plan-spec] textarea")).toBeNull();
    expect(planRowElement(1).querySelector("[data-plan-spec] p")?.textContent).toBe(
      "The writer writes PDF pages."
    );
    const part = planRowElement(0).querySelector<HTMLDetailsElement>("[data-plan-spec]");
    if (part === null) throw new Error("the new issue's row shows no spec");
    await bar.user.click(within(part).getByText("The whole spec"));
    const box = within(part).getByRole("textbox", { name: "Spec of the new issue in row 1" });
    await bar.user.clear(box);
    await bar.user.type(box, "The parser reads CSV rows and skips blank ones.");
    await bar.user.click(screen.getByRole("button", { name: "Approve 2 changes" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([
      expect.objectContaining({
        rows: [
          {
            row: 0,
            tick: true,
            values: { spec: "The parser reads CSV rows and skips blank ones." },
          },
          { row: 1, tick: true },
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
    expect(runView().textContent).toContain("Thinking…");
  } finally {
    bar.restore();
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
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([
      { reason: "superseded", state: "stopped" },
    ]);
    expect(writes(bar, "POST", "/api/v2/going-runs").at(-1)).toEqual(
      expect.objectContaining({ continues: "run-1", words: "only the priority" })
    );
  } finally {
    bar.restore();
  }
});

test("Discard ends the plan with nothing changed", async () => {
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
    await bar.user.click(screen.getByRole("button", { name: "Discard" }));
    await flush();
    expect(runView().textContent).toContain("Plan · discarded");
    expect(runView().textContent).toContain("Discarded. Nothing changed.");
    expect(runView().textContent).not.toContain("PLAN_REJECTED");
  } finally {
    bar.restore();
  }
});

test("the answer to a question, a plan discarded after it and the next question each keep their own turn, and the answered question no longer waits", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-2/plan-review", () => {
    const rejected = changePlan(threeRows, { state: "rejected" });
    bar.runs.set("run-2", {
      ...runOf(bar, "run-2"),
      plan: rejected,
      state: "stopped",
      stop_reason: "PLAN_REJECTED: the person rejected the plan",
    });
    return rejected;
  });
  try {
    await startRun(bar, "Log a bug: exports time out on big boards.");
    await answered(bar, "run-1", "Which project should hold the new issue?");
    await startRun(bar, "DEMO");
    await showPlan(bar, changePlan(threeRows), "run-2");
    await tick(700, 100);
    await bar.user.click(screen.getByRole("button", { name: "Discard" }));
    await flush();
    await startRun(bar, "Who works on OPS-4?");
    const earlier = [...runView().querySelectorAll<HTMLElement>("[data-plan-earlier]")];
    expect(earlier.map((turn) => turn.getAttribute("data-plan-earlier"))).toEqual([
      "run-1",
      "run-2",
    ]);
    expect(earlier[0]?.textContent).toContain("Which project should hold the new issue?");
    expect(earlier[0]?.textContent).not.toContain("Waits for your answer");
    expect(earlier[1]?.textContent).toContain("DEMO");
    expect(earlier[1]?.textContent).toContain("Discarded");
    const now = [...runView().querySelectorAll<HTMLElement>("[data-plan-turn]")].filter(
      (turn) => turn.closest("[data-plan-earlier]") === null
    );
    expect(now.map((turn) => turn.textContent?.replace(/^You/u, ""))).toEqual([
      "Who works on OPS-4?",
    ]);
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
    expect(screen.getByTestId("search-keyboard-hints").textContent).toBe(
      "↵Ask·↑↓Move·EscCloseHistory"
    );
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

test("searched words put the first hit on top: Enter opens it, and the arrows reach Ask below", async () => {
  const bar = openBar({ asks: true, hits: [astrolabe] });
  try {
    await typeWords(bar, "astrolabe");
    await flush();
    const options = screen.getAllByRole("option").map((one) => one.id);
    expect(options[0]).toBe("search-option-issue-DEMO-3");
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-issue-DEMO-3");
    expect(options.indexOf("search-option-ask")).toBeGreaterThan(0);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
    expect(runsStarted(bar)).toEqual([]);
  } finally {
    bar.restore();
  }
});

test("the bar says nothing about search forms under the box, with Ask marked or not", async () => {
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
    expect(forms()).toBeNull();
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
    expect(working()?.textContent).toBe("Thinking… 0 s");
    await showPlan(bar, changePlan(threeRows));
    expect(working()).toBeNull();
    expect(runView().querySelector("[data-plan-steps] button")?.textContent).toBe(
      "read 1 item, proposed a plan"
    );
    expect(within(runView()).getByRole("heading").textContent).toBe(ASKED);
  } finally {
    bar.restore();
  }
});

test("a step shows in the present tense while it runs, with the run's seconds, and in the past tense once it ends", async () => {
  const bar = openBar();
  const running = () => runView().querySelector<HTMLElement>("[data-plan-step-running]");
  const working = () => runView().querySelector<HTMLElement>("[data-plan-working]");
  try {
    await startRun(bar);
    await give(bar, "run-1", "call", {
      call: 1,
      label: "Reading DEMO-15",
      state: "running",
      step: 1,
    });
    expect(running()?.textContent).toBe("Reading DEMO-15… 0 s");
    expect(running()?.querySelector("[data-plan-spinner]")).not.toBeNull();
    expect(working()).toBeNull();
    await tick(5_000, 500);
    expect(running()?.textContent).toMatch(/^Reading DEMO-15… [45] s$/u);
    await give(bar, "run-1", "call", { call: 1, label: "Read DEMO-15", state: "done", step: 1 });
    expect(running()).toBeNull();
    expect(runView().querySelector("[data-plan-steps] ul")?.textContent).toContain("Read DEMO-15");
    expect(runView().querySelector("[data-plan-steps] ul")?.textContent).not.toContain("Reading");
    expect(working()).not.toBeNull();
    await give(bar, "run-1", "call", { call: 1, label: "Read DEMO-7", state: "later", step: 2 });
    expect(running()).toBeNull();
    expect(runView().querySelector("[data-plan-steps] ul")?.textContent).toContain("Read DEMO-7");
  } finally {
    bar.restore();
  }
});

test("the Thinking line counts the seconds the run has worked from 0 s", async () => {
  const bar = openBar();
  const working = () => runView().querySelector<HTMLElement>("[data-plan-working]");
  try {
    await startRun(bar);
    expect(working()?.textContent).toBe("Thinking… 0 s");
    await tick(3_000, 500);
    expect(working()?.textContent).toBe("Thinking… 3 s");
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
    expect(fields.textContent).toContain("DEMO · under DEMO-1 Footnotes in documents");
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
    expect(
      screen.getByRole("region", { name: "Plan" }).querySelector("[data-plan-header]")?.textContent
    ).toBe("Applying 2 of 3…");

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

test("a close row says before approval what else it ends, under its value line", async () => {
  const bar = openBar();
  const also = "Also withdraws 2 open questions and releases the claim.";
  try {
    await planSeen(
      bar,
      changePlan([
        planRow(0, {
          after: { status: "done" },
          also,
          before: { status: "todo" },
          fields: ["status"],
          says: "Change an issue: key DEMO-15; status done",
        }),
        planRow(1),
      ])
    );
    const words = planRowElement(0).querySelector("[data-plan-also]");
    expect(words?.textContent).toBe(also);
    expect(words?.previousElementSibling?.textContent).toContain("Status");
    expect(planRowElement(1).querySelector("[data-plan-also]")).toBeNull();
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

test("after the run a sent message says Sent, plainly, and not that it was not undone before any Undo", async () => {
  const bar = openBar();
  const done = [
    { ...comment, state: "done" as const },
    { ...message, delivered: [{ count: 1, outcome: "sent" as const }], state: "done" as const },
  ];
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(done, { state: "done" }),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planRowElement(1).querySelector("[data-plan-lasting]")?.textContent).toBe("Sent");
    expect(
      planRowElement(1).querySelector("[data-plan-lasting]")?.getAttribute("data-plan-lasting")
    ).toBe("plain");
    expect(planRowElement(1).textContent).not.toContain("not undone");
    expect(planRowElement(0).textContent).not.toContain("not undone");
    expect(within(planFoot()).getByRole("button", { name: "Undo" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("rows Undo reversed wear the undo mark, a sent message says it stays sent, and the plan says what was undone", async () => {
  const bar = openBar();
  const done = [
    { ...comment, state: "done" as const },
    { ...message, delivered: [{ count: 1, outcome: "sent" as const }], state: "done" as const },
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
  const edited = callRow(0, "POST", "/api/v2/artifacts/artifact-1/edits", [
    {
      editable: false,
      in: "path",
      label: "document",
      name: "id",
      shown: "spec.md",
      type: "string",
      value: "artifact-1",
    },
    {
      editable: false,
      in: "body",
      label: "change",
      name: "ops",
      value: [{ find: "Old line.", with: "New line." }],
    },
    {
      editable: false,
      in: "body",
      label: "summary",
      name: "summary",
      value: "Puts the new line in.",
    },
  ]);
  try {
    await planSeen(bar, changePlan([edited]));
    const row = planRowElement(0);
    expect(row.textContent).toContain("spec.md");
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

test("under a finished answer that asks nothing the box asks for a follow-up, and only a reply that asks something asks for an answer", async () => {
  const bar = openBar();
  const ended = async (run: string, text: string) => {
    await give(bar, run, "reply", { text });
    bar.runs.set(run, { ...runOf(bar, run), state: "done" });
    await give(bar, run, "end", { offers: [], state: "done" });
  };
  try {
    await startRun(bar, "close this");
    await ended("run-1", "Two are open: DEMO-15 and DEMO-16.");
    expect(box().placeholder).toBe("Ask a follow-up…");
    expect(screen.getByRole("combobox", { name: "Ask a follow-up" })).toBe(box());
  } finally {
    bar.restore();
  }
  const asking = openBar();
  try {
    await startRun(asking, "close this");
    await give(asking, "run-1", "reply", {
      text: "Two match.\n\nWhich do you mean, **DEMO-15 or DEMO-16?** I close only one.",
    });
    asking.runs.set("run-1", { ...runOf(asking, "run-1"), state: "done" });
    await give(asking, "run-1", "end", { offers: [], state: "done" });
    expect(box().placeholder).toBe("Answer…");
    expect(screen.getByRole("combobox", { name: "Answer" })).toBe(box());
  } finally {
    asking.restore();
  }
});

test("a conversation in the bar makes the bar 80% of the window's height on a wider screen", async () => {
  const bar = openBar();
  try {
    const dialog = () => screen.getByRole("dialog", { name: "Search" });
    const looks = () => dialog().className.split(" ");
    expect(looks()).toContain("md:h-auto");
    expect(looks()).toContain("md:has-[[data-run-open]]:h-[80dvh]");
    expect(dialog().querySelector("[data-run-open]")).toBeNull();
    await startRun(bar, "close this");
    expect(dialog().querySelector("[data-run-open]")).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("an answer that only quotes a question asks for a follow-up, not an answer", async () => {
  const bar = openBar();
  try {
    await startRun(bar, "close this");
    await give(bar, "run-1", "reply", {
      text: "DEMO-7 waits on one ask.\n\nThe ask “Saved per person?” is still open, and ben@example.com holds it.",
    });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(box().placeholder).toBe("Ask a follow-up…");
  } finally {
    bar.restore();
  }
});

test("while a plan waits the box says what it takes: the change to make", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    expect(box().placeholder).toBe("Say what to change…");
    expect(screen.getByRole("combobox", { name: "Say what to change" })).toBe(box());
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
    expect(box().placeholder).toBe("Answer…");
    const said = within(runView()).getByText("Which issue do you mean?", {
      selector: "p:not([role])",
    });
    expect(said.closest("[data-plan-answer]")?.querySelector("svg")).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("the bar's box grows to show three lines of words, also where the browser cannot size it to its text", async () => {
  const bar = openBar();
  const css = Object.getOwnPropertyDescriptor(globalThis, "CSS");
  Object.defineProperty(globalThis, "CSS", {
    configurable: true,
    value: { supports: () => false },
    writable: true,
  });
  try {
    const field = box();
    expect(field.className).toContain("field-sizing-content");
    expect(field.className).toMatch(/max-h-\[calc\(([3-9]|\d{2,})lh/u);
    Object.defineProperty(field, "scrollHeight", { configurable: true, get: () => 96 });
    await bar.user.click(field);
    await bar.user.keyboard("one{Shift>}{Enter}{/Shift}two{Shift>}{Enter}{/Shift}three");
    expect(field.value).toBe("one\ntwo\nthree");
    expect(field.style.height).toBe("98px");
  } finally {
    if (css === undefined) Reflect.deleteProperty(globalThis, "CSS");
    else Object.defineProperty(globalThis, "CSS", css);
    bar.restore();
  }
});

test("a conversation in the bar shows no help, no Recent, no list of actions and no deployment settings", async () => {
  recordRecent(ASKER, { label: "DEMO-3 Lens grinding", path: "/issues/DEMO-3" });
  const bar = openBar();
  try {
    await flush();
    expect(screen.getByRole("group", { name: "Recent" })).toBeTruthy();
    expect(screen.getByRole("listbox", { name: "Search results" })).toBeTruthy();
    expect(screen.getByTestId("search-keyboard-hints").className).toContain("pointer-fine:flex");
    await startRun(bar);
    expect(screen.queryByRole("listbox", { name: "Search results" })).toBeNull();
    for (const name of ["Recent", "Actions", "More actions", "Projects"]) {
      expect(screen.queryByRole("group", { name })).toBeNull();
    }
    const hints = screen.queryByTestId("search-keyboard-hints");
    expect(hints === null || hints.className.split(" ").includes("pointer-fine:flex")).toBe(
      hints === null
    );
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).queryByRole("link", { name: /settings|deployment/iu })).toBeNull();
    expect(dialog.textContent ?? "").not.toMatch(/deployment|keyboard shortcuts/iu);
  } finally {
    window.localStorage.clear();
    bar.restore();
  }
});

test("the search Filters leave the box while a run is open", async () => {
  const bar = openBar();
  try {
    expect(screen.getByRole("button", { name: "Filters" })).toBeTruthy();
    await startRun(bar);
    expect(screen.queryByRole("button", { name: "Filters" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a new issue's assignee is on its line of fields, and says (default) when the words named nobody", async () => {
  const bar = openBar();
  const filed = (row: number, body: Record<string, unknown>) =>
    planRow(row, {
      after: {
        assignee: "ana@example.com",
        parent: "DEMO-1",
        priority: 1,
        title: `Child ${row + 1}`,
      },
      arguments: { body, method: "POST", path: "/api/v2/issues" },
      before: null,
      class: "create_plain",
      fields: ["issue"],
      issue: undefined,
      item: "DEMO",
    });
  const line = (row: number) =>
    planRowElement(row).querySelector<HTMLElement>("[data-plan-field-line]")?.textContent;
  try {
    await planSeen(
      bar,
      changePlan([
        filed(0, { parent: "DEMO-1", priority: 1, project: "DEMO", title: "Child 1" }),
        filed(1, {
          assignee: "ana@example.com",
          parent: "DEMO-1",
          priority: 1,
          project: "DEMO",
          title: "Child 2",
        }),
      ])
    );
    expect(line(0)).toBe(
      "DEMO · under DEMO-1 Footnotes in documents · P1 · ana@example.com (default)"
    );
    expect(line(1)).toBe("DEMO · under DEMO-1 Footnotes in documents · P1 · ana@example.com");
  } finally {
    bar.restore();
  }
});

test("a new issue's title box is as wide as its words, and its parent shows by its key with its title for a reader", async () => {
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
    expect(parentTitle(0)?.className).toBe("sr-only");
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

test("a new issue's title box keeps its measure, and its line of fields stands under it", async () => {
  const bar = openBar();
  const filed = planRow(0, {
    after: { assignee: "bo@example.com", parent: "DEMO-1", priority: 1, title: "Parse footnotes" },
    arguments: {
      body: {
        assignee: "bo@example.com",
        parent: "DEMO-1",
        priority: 1,
        project: "DEMO",
        title: "Parse footnotes",
      },
      method: "POST",
      path: "/api/v2/issues",
    },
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
    const line = planRowElement(0).querySelector<HTMLElement>("[data-plan-field-line]");
    expect(line?.textContent).toBe(
      "DEMO · under DEMO-1 Footnotes in documents · P1 · bo@example.com"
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
    if (scrollHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
    else Object.defineProperty(HTMLElement.prototype, "scrollHeight", scrollHeight);
    if (clientHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    else Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
    bar.restore();
  }
});

test("Esc while the run works and the box holds words not sent closes the bar, and the run goes on", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await bar.user.paste("and who owns it?");
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/state"), "no stop").toEqual([]);
    expect(bar.onClose, "the bar closes").toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("the item chip of a plan row shows the issue's status, as the card's design draws it", async () => {
  const bar = openBar();
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-15",
    project: "DEMO",
    status: "todo",
    title: "Export the board as CSV",
  });
  try {
    await startRun(bar);
    await showPlan(bar, changePlan([planRow(0)]));
    await flush();
    const chip = within(planRowElement(0)).getByTestId("item-chip");
    expect(within(chip).getByTestId("item-chip-status")).toBeTruthy();
    expect(chip.textContent).toContain("Export the board as CSV");
  } finally {
    summary.mockRestore();
    bar.restore();
  }
});
