import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { cleanup, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { stubFailedCopy } from "../../../__tests__/clipboard";
import { renderWithQueries } from "../../../__tests__/query-provider";
import { api } from "../../../api/client";
import { clockWords } from "../../../lib/clock-words";
import { endWords } from "../../going/run-states";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { type RunModel, RunView, TurnView } from "./PlanCard";
import { callRow, changePlan, planRow } from "./plan-fixture";
import { resultWords } from "./result-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let summaries: { readonly mockRestore: () => void } | undefined;

beforeEach(() => {
  summaries = spyOn(api, "getIssueSummary").mockImplementation(() => new Promise(() => undefined));
});

afterEach(() => {
  cleanup();
  summaries?.mockRestore();
});

const nothing = () => undefined;

function turnModel(shape: Partial<RunModel>): RunModel {
  return {
    answer: undefined,
    approve: nothing,
    asker: "ana@example.com",
    blocks: [],
    busy: undefined,
    carried: undefined,
    changed: new Set(),
    corrections: [],
    edit: nothing,
    editValue: nothing,
    edits: {},
    ended: true,
    enter: nothing,
    enterApproves: false,
    failure: undefined,
    foot: undefined,
    hint: undefined,
    items: [],
    lost: undefined,
    note: undefined,
    noteAction: undefined,
    phase: "result",
    plan: undefined,
    pressedEarly: false,
    readable: true,
    reading: false,
    reject: nothing,
    reply: undefined,
    running: [],
    status: "",
    steps: [],
    ticks: {},
    toBox: nothing,
    toggle: nothing,
    undo: undefined,
    undoRun: nothing,
    undoable: false,
    values: {},
    waitsForChanges: false,
    words: "set DEMO-15 to P1",
    worked: undefined,
    writing: undefined,
    ...shape,
  };
}

function drawn(model: RunModel): HTMLElement {
  const { container } = renderWithQueries(
    <MemoryRouter>
      <TurnView model={model} turn="run-1" />
    </MemoryRouter>
  );
  const turn = container.querySelector<HTMLElement>('[data-plan-earlier="run-1"]');
  if (turn === null) throw new Error("the turn is not drawn");
  return turn;
}

test("a turn that a correction stopped is greyed and says Replaced, with no words of a stop and no way to try again", () => {
  const turn = drawn(
    turnModel({
      failure: { action: { label: "Try again", run: nothing }, own: true, text: "You stopped it." },
      foot: "Stopped",
      note: "Dispatch did not finish this request.",
      phase: "failure",
      replaced: true,
    })
  );
  expect(turn.hasAttribute("data-plan-replaced")).toBe(true);
  expect(turn.className).toContain("opacity-60");
  expect(within(turn).getByText("Replaced")).toBeDefined();
  expect(turn.textContent).not.toContain("Stopped");
  expect(turn.textContent).not.toContain("did not finish");
  expect(within(turn).queryByRole("button", { name: /Try again|Retry/u })).toBeNull();
});

test("a waiting plan that new words replaced stays in the turns, greyed, without its approval or its buttons", () => {
  const turn = drawn(
    turnModel({
      enterApproves: true,
      phase: "review",
      plan: changePlan([planRow(0)]),
      replaced: true,
      ticks: { 0: true },
    })
  );
  expect(within(turn).getByText("Replaced")).toBeDefined();
  expect(turn.querySelector("[data-plan-title]")?.textContent).toBe("Change DEMO-15");
  expect(turn.textContent).not.toContain("Approval:");
  expect(within(turn).queryAllByRole("button", { name: /^(Approve|Reject|Discard)/u })).toEqual([]);
  expect(within(turn).queryAllByRole("checkbox")).toEqual([]);
});

test("a turn that nothing replaced keeps its foot and its plan's buttons", () => {
  const turn = drawn(
    turnModel({ foot: "Done", phase: "review", plan: changePlan([planRow(0)]), ticks: { 0: true } })
  );
  expect(turn.hasAttribute("data-plan-replaced")).toBe(false);
  expect(within(turn).queryByText("Replaced")).toBeNull();
  expect(turn.textContent).toContain("Done");
  expect(within(turn).getAllByRole("button", { name: /^Approve/u }).length).toBeGreaterThan(0);
});

test("under an answer the foot says Done, with Copy, which copies the answer's words, and Retry when the bar offers it", async () => {
  const writeText = jest.fn((_text: string) => Promise.resolve());
  const user = userEvent.setup();
  const originalClipboard = navigator.clipboard;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const retry = jest.fn(() => undefined);
  try {
    const turn = drawn(
      turnModel({
        answer: "Two are open.",
        foot: "Done",
        retry: { label: "Retry", run: retry },
      })
    );
    const foot = turn.querySelector("[data-run-foot]");
    expect(foot?.textContent).toBe("Done");
    const actions = turn.querySelector<HTMLElement>("[data-run-foot-actions]");
    expect(actions?.className).toContain("group-hover/turn:opacity-100");
    expect(turn.className).toContain("group/turn");
    await user.click(within(turn).getByRole("button", { name: "Copy the answer" }));
    expect(writeText).toHaveBeenCalledWith("Two are open.");
    expect(within(turn).getByRole("button", { name: "Copied the answer" }).textContent).toBe(
      "Copied"
    );
    await user.click(within(turn).getByRole("button", { name: "Retry" }));
    expect(retry).toHaveBeenCalledTimes(1);
  } finally {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
  }
});

test("a Copy of the answer that the browser refuses says so on its button", async () => {
  const user = userEvent.setup();
  const restoreCopy = stubFailedCopy();
  try {
    const turn = drawn(turnModel({ answer: "Two are open.", foot: "Done" }));
    await user.click(within(turn).getByRole("button", { name: "Copy the answer" }));
    expect(
      await within(turn).findByRole("button", { name: "Copy failed - select the text" })
    ).toBeTruthy();
    expect(within(turn).queryByRole("button", { name: /^Copied/u })).toBeNull();
  } finally {
    restoreCopy();
  }
});

test("a foot with no answer and no Retry offers neither", () => {
  const turn = drawn(turnModel({ foot: "Done" }));
  expect(turn.querySelector("[data-run-foot-actions]")).toBeNull();
});

test('an earlier turn\'s applied plan folds to one line with its Undo, and opens to rows under "Applied 1 change" and the time', async () => {
  const user = userEvent.setup();
  const undoRun = jest.fn(() => undefined);
  const endedAt = Date.UTC(2026, 11, 31, 16, 42);
  const turn = drawn(
    turnModel({
      endedAt,
      plan: changePlan([planRow(0, { state: "done" })], { state: "done" }),
      undoRun,
      undoable: true,
    })
  );
  const folded = turn.querySelector<HTMLElement>("[data-plan-folded]");
  if (folded === null) throw new Error("the applied plan is not folded");
  expect(folded.textContent).toBe("Applied 1 changeUndo");
  expect(turn.querySelector("[data-plan-row]")).toBeNull();
  await user.click(within(folded).getByRole("button", { name: "Undo" }));
  expect(undoRun).toHaveBeenCalledTimes(1);
  await user.click(within(folded).getByRole("button", { name: /Applied 1 change/u }));
  expect(turn.querySelector("[data-plan-header]")?.textContent).toBe(
    `Applied 1 change · ${clockWords(endedAt)}`
  );
  expect(turn.querySelector("[data-plan-row]")).not.toBeNull();
});

test("a run stopped at its level's time limit is a grey pause that counts what it read, with Continue and Continue in Deep", async () => {
  const user = userEvent.setup();
  const carryOn = jest.fn(() => undefined);
  const inDeep = jest.fn(() => undefined);
  const ending = endWords(
    "stopped_bound",
    "TIME_BUDGET: the run's model time ran out",
    "standard",
    ""
  );
  if (ending === undefined) throw new Error("a bound stop has no words");
  expect(ending.continueInDeep).toBe(true);
  const read = {
    count: undefined,
    failed: undefined,
    kind: "read" as const,
    label: "Read DEMO-15",
    noun: undefined,
  };
  const { container } = renderWithQueries(
    <MemoryRouter>
      <RunView
        model={turnModel({
          failure: {
            action: { label: "Continue", run: carryOn },
            bound: true,
            deep: { label: "Continue in Deep", run: inDeep },
            own: false,
            text: ending.text,
          },
          phase: "failure",
          steps: Array.from({ length: 14 }, () => read),
        })}
        viewRef={null}
      />
    </MemoryRouter>
  );
  const end = container.querySelector<HTMLElement>("[data-plan-end]");
  if (end === null) throw new Error("the stopped card is not drawn");
  expect(end.getAttribute("data-plan-end")).toBe("bound");
  expect(end.className).not.toContain("danger");
  expect(
    within(end).getByText("Stopped at Standard's time limit · read 14 items so far")
  ).toBeDefined();
  await user.click(within(end).getByRole("button", { name: "Continue" }));
  await user.click(within(end).getByRole("button", { name: "Continue in Deep" }));
  expect(carryOn).toHaveBeenCalledTimes(1);
  expect(inDeep).toHaveBeenCalledTimes(1);
});

function rowOf(turn: HTMLElement, row: number): HTMLElement {
  const found = turn.querySelector<HTMLElement>(`[data-plan-row="${row}"]`);
  if (found === null) throw new Error(`row ${row} is not drawn`);
  return found;
}

test('a row whose needed change is unticked says "Needs the change above", and no row counts its place', () => {
  const rows = [planRow(0), planRow(1, { issue: "DEMO-16", item: "DEMO-16", needs: [0] })];
  const unticked = drawn(
    turnModel({ phase: "review", plan: changePlan(rows), ticks: { 0: false, 1: false } })
  );
  expect(rowOf(unticked, 1).textContent).toContain("Needs the change above");
  expect(rowOf(unticked, 1).textContent).not.toMatch(/after 1/u);
  cleanup();
  const ticked = drawn(
    turnModel({ phase: "review", plan: changePlan(rows), ticks: { 0: true, 1: true } })
  );
  expect(rowOf(ticked, 1).textContent).not.toContain("Needs the change above");
  expect(rowOf(ticked, 1).textContent).not.toMatch(/after 1/u);
});

test("a row whose item changed since the plan names the value now", () => {
  const turn = drawn(
    turnModel({
      changed: new Set([0]),
      phase: "review",
      plan: changePlan([
        planRow(0, { before: { priority: 3, priority_from: null, resolved_priority: 3 } }),
      ]),
    })
  );
  expect(rowOf(turn, 0).textContent).toContain("Changed since the plan: now P3");
});

test("a call row whose read moved since the plan names the value it now sends, and not one the plan gives", () => {
  const path = "/api/v2/artifacts/a1/reviews";
  const review = (body: Readonly<Record<string, unknown>>) =>
    callRow(
      0,
      "POST",
      path,
      [
        { editable: false, in: "path", label: "document", name: "id", type: "string", value: "a1" },
        {
          editable: true,
          in: "body",
          label: "verdict",
          name: "verdict",
          type: "string",
          value: "approved",
        },
        {
          editable: false,
          in: "body",
          label: "version",
          name: "version",
          type: "integer",
          value: 2,
        },
      ],
      {
        arguments: { body, method: "POST", path },
        says: "Review: document a1; verdict approved; version 2",
      }
    );
  const sent = drawn(
    turnModel({
      changed: new Set([0]),
      phase: "review",
      plan: changePlan([review({ verdict: "approved" })]),
    })
  );
  expect(rowOf(sent, 0).textContent).toContain("Changed since the plan: now version 2");
  cleanup();
  const given = drawn(
    turnModel({
      changed: new Set([0]),
      phase: "review",
      plan: changePlan([review({ verdict: "approved", version: 2 })]),
    })
  );
  expect(rowOf(given, 0).textContent).toContain("Changed since the plan");
  expect(rowOf(given, 0).textContent).not.toContain("now version");
});

test("in Auto-review a row that ran says it passed review, and a row that waits says why in words", () => {
  const rows = [
    planRow(0, { review: { outcome: "passed", reason: "asked" }, state: "done" }),
    planRow(1, {
      issue: "DEMO-16",
      item: "DEMO-16",
      review: { outcome: "waits", reason: "agent_session" },
    }),
    planRow(2, {
      issue: "DEMO-17",
      item: "DEMO-17",
      needs: [1],
      review: { needs_row: 1, outcome: "waits", reason: "needs" },
    }),
  ];
  const turn = drawn(turnModel({ phase: "review", plan: changePlan(rows) }));
  expect(rowOf(turn, 0).textContent).toContain("Ran · passed review");
  expect(rowOf(turn, 1).textContent).toContain(
    "Waits for you: an agent session holds this issue or would be told of the change"
  );
  expect(rowOf(turn, 2).textContent).toContain("Waits for you: it needs change 2, which waits");
});

test("in Ask every row waits and no row gives a reason", () => {
  const turn = drawn(turnModel({ phase: "review", plan: changePlan([planRow(0)]) }));
  expect(turn.textContent).not.toContain("Waits for you");
  expect(turn.textContent).not.toContain("passed review");
});

test("a run whose sign-in ended counts its changes once, in its end line, and not again in the plan's foot", () => {
  const plan = changePlan(
    [
      planRow(0, { state: "done" }),
      planRow(1, { issue: "DEMO-16", item: "DEMO-16", state: "approved" }),
    ],
    { state: "approved" }
  );
  const made = resultWords(plan);
  const { container } = renderWithQueries(
    <MemoryRouter>
      <RunView
        model={turnModel({
          failure: {
            action: { label: "Continue", run: nothing },
            own: false,
            text: `Stopped because your sign-in ended. ${made}.`,
          },
          phase: "result",
          plan,
        })}
        viewRef={null}
      />
    </MemoryRouter>
  );
  expect(container.querySelector("[data-plan-end]")?.textContent).toContain(made);
  expect(container.querySelector("[data-plan-foot]")?.textContent).not.toContain(made);
});
