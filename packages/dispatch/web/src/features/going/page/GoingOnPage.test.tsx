import { afterEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type RefObject, useState } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { holdStreams } from "../../../__tests__/held-streams";
import { ApiError, api } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import { PlanDrawingPage, PlannedChanges } from "../../refs/Planned";
import { forgetOpenAsk, openGoingRun, openRunAsked } from "../open-ask";
import { keepAtSide, resetPanel } from "../panel/panel-store";
import { changePlan, changeRun, fieldRow, issueCall, planRow } from "../plan-card/plan-fixture";
import { choicePlan } from "../plan-card/plan-review";
import { APPROVAL_KEPT, resultWords } from "../plan-card/result-words";
import type { ChangePlan, ChangeRun } from "../plan-card/run-api";
import { keepChoices, keepRun, keptRuns, resetKeptRun } from "../plan-card/run-store";
import { GoingOnPage } from "./GoingOnPage";
import { resetPagePlan } from "./page-plan";

const LOGIN = "ana@example.com";

const RUN_ROUTE = "/api/v2/going-runs/{id}";

interface Page {
  readonly onOpen: Mock<() => void>;
  readonly reads: string[];
  readonly sent: { readonly method: string; readonly path: string; readonly body: unknown }[];
  closeBar(): void;
  end(next: ChangeRun): Promise<void>;
  give(name: string, data: unknown): Promise<void>;
  stop(): void;
}

let open: Page | undefined;

afterEach(() => {
  open?.stop();
  open = undefined;
  act(() => {
    resetKeptRun();
    resetPagePlan();
    forgetOpenAsk();
    resetPanel();
  });
  jest.useRealTimers();
});

function showPage({
  barOpen = false,
  canChange = true,
  corner,
  draws,
  earlier = [],
  gone = [],
  run,
  turns = [],
}: {
  readonly barOpen?: boolean;
  readonly canChange?: boolean;
  readonly corner?: RefObject<HTMLElement | null>;
  readonly draws?: string;
  readonly earlier?: readonly ChangeRun[];
  readonly gone?: readonly string[];
  readonly run: ChangeRun;
  readonly turns?: readonly ChangeRun[];
}): Page {
  const sent: { method: string; path: string; body: unknown }[] = [];
  const reads: string[] = [];
  let current = run;
  const spies = [
    spyOn(api, "getGoingCapability").mockResolvedValue({
      answer: { configured: false, model: "" },
      can_answer: false,
      can_change: canChange,
      model_configured: false,
    }),
    spyOn(api, "get").mockImplementation(((pattern: string, params?: { readonly id?: string }) => {
      if (pattern !== RUN_ROUTE) return Promise.reject(new Error(`nothing answers ${pattern}`));
      reads.push(pattern);
      if (gone.includes(params?.id ?? "")) {
        return Promise.reject(
          new ApiError(404, { code: "GOING_RUN_NOT_FOUND", error: "no such run" })
        );
      }
      const other = [...earlier, ...turns].find((one) => one.id === params?.id);
      return Promise.resolve(structuredClone(other ?? current));
    }) as unknown as typeof api.get),
    spyOn(api, "send").mockImplementation(((request: {
      readonly body: unknown;
      readonly method: string;
      readonly path: string;
    }) => {
      sent.push({ body: request.body, method: request.method, path: request.path });
      return Promise.resolve(run.plan === undefined ? {} : { ...run.plan, state: "approved" });
    }) as unknown as typeof api.send),
  ];
  const held = holdStreams();
  let frames = 0;
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: LOGIN,
  });
  for (const one of [...earlier].reverse()) keepRun({ id: one.id, login: LOGIN, typed: one.words });
  keepRun({
    id: run.id,
    login: LOGIN,
    typed: run.words,
    ...(turns.length === 0 ? {} : { earlier: turns.map((one) => one.id) }),
  });
  const onOpen = jest.fn(() => {});
  let setBar: ((shown: boolean) => void) | undefined;
  function Host(): React.ReactNode {
    const [shown, show] = useState(barOpen);
    setBar = show;
    return <GoingOnPage barOpen={shown} corner={corner} onOpen={onOpen} />;
  }
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Navigator />
        {draws === undefined ? null : <FirstPage item={draws} />}
        <Host />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    closeBar: () => act(() => setBar?.(false)),
    end: async (next) => {
      current = next;
      const before = reads.length;
      const stream = held.reads
        .filter((one) => one.path === `/api/v2/going-runs/${run.id}/events`)
        .at(-1);
      await act(async () => {
        stream?.give("id: 9\nevent: row\ndata: {}\n\n");
        await new Promise((settled) => setTimeout(settled, 30));
      });
      await waitFor(() => {
        expect(reads.length).toBeGreaterThan(before);
      });
      await act(async () => {
        await new Promise((settled) => setTimeout(settled, 30));
      });
    },
    give: async (name, data) => {
      const stream = held.reads
        .filter((one) => one.path === `/api/v2/going-runs/${run.id}/events`)
        .at(-1);
      frames += 1;
      await act(async () => {
        stream?.give(`id: ${frames}\nevent: ${name}\ndata: ${JSON.stringify(data)}\n\n`);
        await new Promise((settled) => setTimeout(settled, 30));
      });
    },
    onOpen,
    reads,
    sent,
    stop: () => {
      for (const spy of spies) spy.mockRestore();
      held.readStream.mockRestore();
      view.unmount();
      queryClient.clear();
    },
  };
}

function FirstPage({ item }: { readonly item: string }): React.ReactNode {
  if (useLocation().pathname !== "/") return null;
  return (
    <PlanDrawingPage>
      <PlannedChanges item={item} />
    </PlanDrawingPage>
  );
}

let goTo: ((path: string) => void) | undefined;

function Navigator(): null {
  goTo = useNavigate();
  return null;
}

function waitingPlan(): ChangePlan {
  return changePlan([planRow(0)]);
}

async function chip(): Promise<HTMLElement> {
  return waitFor(() => screen.getByTestId("going-chip"));
}

test("a run that is still working shows a chip that says so", async () => {
  open = showPage({ run: changeRun({ words: "set DEMO-15 to P1" }) });
  const seen = await chip();
  expect(seen).toHaveAttribute("data-state", "working");
  expect(screen.getByTestId("going-chip-text")).toHaveTextContent("Working · set DEMO-15 to P1");
});

test("with no run kept, the page takes no update when the network drops", () => {
  const online = onlineManager.isOnline();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: LOGIN });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <GoingOnPage barOpen={false} onOpen={() => {}} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    onlineManager.setOnline(false);
    expect(view.container.textContent).toBe("");
    expect(view.container.querySelectorAll("*")).toHaveLength(1);
  } finally {
    act(() => onlineManager.setOnline(online));
    view.unmount();
    queryClient.clear();
  }
});

test("a plan waiting on a page that draws none of it says it needs approval", async () => {
  open = showPage({ run: changeRun({ plan: waitingPlan() }) });
  expect(await chip()).toHaveAttribute("data-state", "approval");
  expect(screen.queryByTestId("going-page-bar")).toBeNull();
});

test("a run that is done, failed or stopped says which", async () => {
  for (const [state, word] of [
    ["done", "Done"],
    ["failed", "Failed"],
    ["stopped", "Stopped"],
  ] as const) {
    open = showPage({ run: changeRun({ state }) });
    const seen = await chip();
    expect(seen).toHaveAttribute("data-state", state === "done" ? "done" : state);
    expect(screen.getByTestId("going-chip-text")).toHaveTextContent(word);
    open.stop();
    open = undefined;
    act(() => {
      resetKeptRun();
    });
  }
});

test("with more than one conversation, the chip names the most urgent and counts the others", async () => {
  open = showPage({
    earlier: [
      changeRun({
        id: "run-2",
        plan: changePlan([planRow(0, { issue: "DEMO-10", item: "DEMO-10" })]),
        words: "set DEMO-10 to P1",
      }),
      changeRun({ id: "run-3", state: "done", words: "who owns DEMO-12" }),
    ],
    run: changeRun({ words: "set DEMO-15 to P1" }),
  });
  await waitFor(() => {
    expect(screen.getByTestId("going-chip")).toHaveAttribute("data-state", "approval");
  });
  expect(screen.getByTestId("going-chip-text")).toHaveTextContent("Needs you · Change DEMO-10");
  expect(screen.getByTestId("going-chip-open")).toHaveTextContent("+2");
  expect(screen.getByTestId("going-chip-open")).toHaveAccessibleName(
    "Needs you · Change DEMO-10 and 2 more"
  );
  await userEvent.setup().click(screen.getByTestId("going-chip-open"));
  expect(openRunAsked("bar")).toBe("run-2");
});

test("a kept conversation that the server no longer has is dropped by the chip's read, as by the bar's", async () => {
  open = showPage({
    earlier: [changeRun({ id: "run-2", state: "done", words: "who owns DEMO-12" })],
    gone: ["run-2"],
    run: changeRun({ words: "set DEMO-15 to P1" }),
  });
  await chip();
  await waitFor(() => expect(keptRuns().map((one) => one.id)).toEqual(["run-1"]));
});

test("the chip ranks Failed over Working, Working over Done, and Done over Stopped", async () => {
  for (const [states, word] of [
    [["working", "failed"], "Failed"],
    [["done", "working"], "Working"],
    [["stopped", "done"], "Done"],
  ] as const) {
    const [newer, older] = states;
    open = showPage({
      earlier: [changeRun({ id: "run-2", state: older, words: "older" })],
      run: changeRun({ state: newer, words: "newer" }),
    });
    await waitFor(() => {
      expect(screen.getByTestId("going-chip-text")).toHaveTextContent(`${word} · `);
    });
    expect(screen.getByTestId("going-chip-open")).toHaveTextContent("+1");
    open.stop();
    open = undefined;
    act(() => {
      resetKeptRun();
    });
  }
});

test("a single conversation's chip counts no others", async () => {
  open = showPage({ run: changeRun({ words: "set DEMO-15 to P1" }) });
  await chip();
  expect(screen.getByTestId("going-chip-open")).not.toHaveTextContent("+");
});

test("the chip names a conversation of two turns by its title, its first question, as the bar's head does", async () => {
  open = showPage({
    run: changeRun({ line: "ask", state: "done", words: "and since when?" }),
    turns: [
      changeRun({ id: "run-0", line: "ask", state: "done", words: "what does DEMO-7 wait on?" }),
    ],
  });
  await chip();
  await waitFor(() => {
    expect(screen.getByTestId("going-chip-text").textContent).toBe(
      "Done · what does DEMO-7 wait on?"
    );
  });
});

async function runRead(page: Page): Promise<void> {
  await waitFor(() => {
    expect(page.reads.length).toBeGreaterThan(0);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

test("the open bar holds the run, so the page draws no chip of its own", async () => {
  open = showPage({ barOpen: true, run: changeRun({ state: "done" }) });
  await runRead(open);
  expect(screen.queryByTestId("going-chip")).toBeNull();
});

test("a run that failed while the bar was open on a search, which did not show it, keeps its chip once the bar closes", async () => {
  open = showPage({ barOpen: true, run: changeRun({ state: "failed" }) });
  await runRead(open);
  open.closeBar();
  expect(await chip()).toHaveAttribute("data-state", "failed");
});

test("a run that still works when the bar closes shows its chip", async () => {
  open = showPage({ barOpen: true, run: changeRun({}) });
  await runRead(open);
  open.closeBar();
  expect(await chip()).toHaveAttribute("data-state", "working");
});

test("the open bar holds the plan, so the page draws no plan bar", async () => {
  open = showPage({ barOpen: true, draws: "DEMO-15", run: changeRun({ plan: waitingPlan() }) });
  await waitFor(() => screen.getByTestId("going-planned"));
  expect(screen.queryByTestId("going-page-bar")).toBeNull();
  expect(screen.queryByTestId("going-chip")).toBeNull();
});

test("the page that drew the plan's changes offers the plan bar, not the chip", async () => {
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan: waitingPlan() }) });
  const bar = await waitFor(() => screen.getByTestId("going-page-bar"));
  expect(bar).toHaveAttribute("data-phase", "review");
  expect(screen.getByTestId("going-page-bar-drawn")).toHaveTextContent(
    "The one change is drawn on the page"
  );
  expect(screen.queryByTestId("going-chip")).toBeNull();
});

test("the page bar holds Approve until the plan can be read, as the card does", async () => {
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan: waitingPlan() }) });
  await waitFor(() => screen.getByTestId("going-page-bar"));
  const button = screen.getByRole("button", { name: /Approve/u });
  expect(button).toHaveAttribute("aria-disabled", "true");
  await userEvent.setup().click(button);
  expect(open.sent).toHaveLength(0);
});

test("the page bar holds Approve with the card's words while an edited call value of another row does not fit its type", async () => {
  const plan = changePlan([planRow(0), { ...issueCall, row: 1 }]);
  act(() => {
    keepChoices("run-1", {
      edits: {},
      notKept: [],
      on: choicePlan(plan),
      ticks: {},
      values: { 1: { priority: "" } },
    });
  });
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan }) });
  await waitFor(() => screen.getByTestId("going-page-bar"));
  const button = screen.getByRole("button", { name: /Approve/u });
  await waitFor(() => {
    expect(button).toHaveAccessibleDescription("Priority needs a whole number.");
  });
  expect(button).toHaveAttribute("aria-disabled", "true");
  await userEvent.setup().click(button);
  expect(open.sent).toHaveLength(0);
});

test("an approved plan that waits while changes are off says on the page bar that the approval is kept", async () => {
  const approved = changePlan([{ ...planRow(0), state: "approved" as const }], {
    state: "approved",
  });
  open = showPage({
    canChange: false,
    draws: "DEMO-15",
    run: changeRun({ plan: approved, state: "queued" }),
  });
  const bar = await waitFor(() => screen.getByTestId("going-page-bar"));
  await waitFor(() => {
    expect(bar.textContent).toContain(APPROVAL_KEPT);
  });
  expect(bar.textContent).not.toContain("Making the changes");
});

test("Approve on the page bar writes the review the card writes", async () => {
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan: waitingPlan() }) });
  await waitFor(() => screen.getByTestId("going-page-bar"));
  const button = screen.getByRole("button", { name: /Approve/u });
  await waitFor(() => {
    expect(button).not.toHaveAttribute("aria-disabled");
  });
  await userEvent.setup().click(button);
  await waitFor(() => {
    expect(open?.sent.length ?? 0).toBeGreaterThan(0);
  });
  const write = open.sent[0];
  expect(write?.method).toBe("PUT");
  expect(write?.path).toBe("/api/v2/going-runs/run-1/plan-review");
  expect(write?.body).toMatchObject({ decision: "approve", plan: 1 });
});

test("a value edited in the card is the value the page draws, and Approve on the page sends it with the edited call values", async () => {
  const plan = changePlan([fieldRow(0, { priority: 1 }), { ...issueCall, row: 1 }]);
  act(() => {
    keepChoices("run-1", {
      edits: { 0: { priority: "0" } },
      notKept: [],
      on: choicePlan(plan),
      ticks: {},
      values: { 1: { priority: "3" } },
    });
  });
  open = showPage({ barOpen: true, draws: "DEMO-15", run: changeRun({ plan }) });
  const drawn = await waitFor(() => screen.getByTestId("going-planned"));
  expect(drawn).toHaveTextContent("P0");
  expect(drawn).not.toHaveTextContent("P1");
  open.closeBar();
  const button = await waitFor(() => screen.getByRole("button", { name: /Approve/u }));
  await waitFor(() => {
    expect(button).not.toHaveAttribute("aria-disabled");
  });
  expect(screen.getByTestId("going-planned")).toHaveTextContent("P0");
  await userEvent.setup().click(button);
  await waitFor(() => {
    expect(open?.sent.length ?? 0).toBeGreaterThan(0);
  });
  expect(open.sent[0]?.body).toMatchObject({
    decision: "approve",
    rows: [
      { row: 0, tick: true, values: { priority: 0 } },
      { row: 1, tick: true, values: { priority: 3 } },
    ],
  });
});

test("the chip opens its own run, not the list of kept runs", async () => {
  open = showPage({ run: changeRun({}) });
  await chip();
  await userEvent.setup().click(screen.getByTestId("going-chip-open"));
  expect(open.onOpen).toHaveBeenCalled();
  expect(openRunAsked("bar")).toBe("run-1");
});

test("a run that ended can be hidden, and hiding it forgets the run", async () => {
  open = showPage({ run: changeRun({ state: "done" }) });
  await chip();
  await userEvent.setup().click(screen.getByTestId("going-chip-hide"));
  await waitFor(() => {
    expect(screen.queryByTestId("going-chip")).toBeNull();
  });
  expect(keptRuns()).toHaveLength(0);
});

test("an ended run's chip takes Tab at open and then at hide; Enter on open opens its run, and Enter on hide forgets it", async () => {
  open = showPage({ run: changeRun({ state: "done" }) });
  await chip();
  const user = userEvent.setup();
  await user.tab();
  expect(document.activeElement).toBe(screen.getByTestId("going-chip-open"));
  await user.tab();
  expect(document.activeElement).toBe(screen.getByTestId("going-chip-hide"));
  await user.tab({ shift: true });
  await user.keyboard("{Enter}");
  expect(open.onOpen).toHaveBeenCalled();
  expect(openRunAsked("bar")).toBe("run-1");
  await user.tab();
  await user.keyboard("{Enter}");
  await waitFor(() => {
    expect(screen.queryByTestId("going-chip")).toBeNull();
  });
  expect(keptRuns()).toHaveLength(0);
});

test("Enter on an ended run's hide gives the focus back to where the person was before the chip", async () => {
  const before = document.body.insertBefore(
    document.createElement("button"),
    document.body.firstChild
  );
  before.textContent = "Elsewhere";
  try {
    open = showPage({ run: changeRun({ state: "done" }) });
    await chip();
    const user = userEvent.setup();
    act(() => before.focus());
    await user.tab();
    await user.tab();
    expect(document.activeElement).toBe(screen.getByTestId("going-chip-hide"));
    await user.keyboard("{Enter}");
    await waitFor(() => {
      expect(screen.queryByTestId("going-chip")).toBeNull();
    });
    expect(document.activeElement).toBe(before);
  } finally {
    before.remove();
  }
});

test("a run that still works cannot be hidden from the page", async () => {
  open = showPage({ run: changeRun({}) });
  await chip();
  expect(screen.queryByTestId("going-chip-hide")).toBeNull();
});

test("the page bar counts only the changes the person kept ticked", async () => {
  const plan = changePlan([planRow(0), planRow(1, { issue: "DEMO-1", item: "DEMO-1" })]);
  act(() => {
    keepChoices("run-1", {
      edits: {},
      notKept: [],
      on: choicePlan(plan),
      ticks: { 1: false },
      values: {},
    });
  });
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan }) });
  await waitFor(() => screen.getByTestId("going-page-bar"));
  expect(screen.getByTestId("going-page-bar-drawn")).toHaveTextContent(
    "The one change is drawn on the page"
  );
});

test("Enter on the page bar's Approve approves nothing while a change is drawn on no page, and opens the conversation", async () => {
  const plan = changePlan([planRow(0), planRow(1, { issue: "DEMO-1", item: "DEMO-1" })]);
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan }) });
  await waitFor(() => screen.getByTestId("going-page-bar"));
  expect(screen.getByTestId("going-page-bar-drawn")).toHaveTextContent("1 of 2 drawn on the page");
  const button = screen.getByRole("button", { name: /Approve/u });
  await waitFor(() => {
    expect(button).not.toHaveAttribute("aria-disabled");
  });
  button.focus();
  await userEvent.setup().keyboard("{Enter}");
  await act(async () => undefined);
  expect(open.sent).toEqual([]);
  expect(open.onOpen).toHaveBeenCalledTimes(1);
});

test("the page bar says how much an Undo made elsewhere took back, as the card does", async () => {
  const rows = [planRow(0), planRow(1)];
  const plan = changePlan(rows);
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan }) });
  await waitFor(() => screen.getByTestId("going-page-bar"));
  await open.end(
    changeRun({
      plan: changePlan(
        rows.map((row) => ({ ...row, state: "done" as const })),
        { state: "done" }
      ),
      reversals: [
        { fields: [{ field: "priority", message: "", ok: true }], plan: plan.plan, row: 0 },
      ],
      state: "done",
      undoable: true,
    })
  );
  await waitFor(() =>
    expect(screen.getByTestId("going-page-bar")).toHaveTextContent("Undone 1 of 2 changes")
  );
  expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
});

const LEFT = [
  'Left out: "ask the reviewer to check the wording"',
  "Left out: I found nothing to change for the assignee",
  "Left out: a new issue cannot get its status in the plan that makes it",
];

function leftLines(scope: HTMLElement): readonly (string | null)[] {
  return within(scope)
    .getAllByRole("listitem")
    .map((line) => line.textContent);
}

test("a waiting plan with parts left out says each on the page bar before its Approve, with nothing to open first", async () => {
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan: waitingPlan() }) });
  const bar = await waitFor(() => screen.getByTestId("going-page-bar"));
  for (const label of LEFT) await open.give("call", { label });
  await waitFor(() => expect(leftLines(bar)).toEqual(LEFT.map((label) => `–${label}`)));
  const lines = bar.querySelector("[data-plan-done-steps]");
  const approve = within(bar).getByRole("button", { name: /^Approve/u });
  expect(lines?.compareDocumentPosition(approve), "Approve after the lines").toBe(
    Node.DOCUMENT_POSITION_FOLLOWING
  );
  expect(within(bar).queryByRole("button", { name: /^Worked for/u })).toBeNull();
});

test("after an Auto-review run, the page bar's result stands with what the plan left out", async () => {
  const rows = [planRow(0)];
  const landed = (state: "approved" | "done") =>
    changePlan(
      rows.map((row) => ({ ...row, state })),
      { state }
    );
  open = showPage({
    draws: "DEMO-15",
    run: changeRun({ mode: "auto_review", plan: landed("approved"), state: "queued" }),
  });
  await waitFor(() =>
    expect(screen.getByTestId("going-page-bar")).toHaveAttribute("data-phase", "landing")
  );
  await open.give("call", { label: LEFT[0] });
  await open.end(
    changeRun({ mode: "auto_review", plan: landed("done"), state: "done", undoable: true })
  );
  const bar = await waitFor(() => {
    const found = screen.getByTestId("going-page-bar");
    expect(found).toHaveAttribute("data-phase", "result");
    return found;
  });
  expect(bar).toHaveTextContent(resultWords(landed("done")));
  expect(leftLines(bar)).toEqual([`–${LEFT[0]}`]);
});

test("a run whose plan the server has not made yet still shows its chip", async () => {
  open = showPage({ run: { ...changeRun({}), plan: null } as unknown as ChangeRun });
  expect(await chip()).toHaveAttribute("data-state", "working");
});

test("a page that draws none of the plan leaves it to the chip, however the page before drew it", async () => {
  open = showPage({ draws: "DEMO-15", run: changeRun({ plan: waitingPlan() }) });
  await waitFor(() => screen.getByTestId("going-page-bar"));
  act(() => {
    goTo?.("/agents");
  });
  await waitFor(() => {
    expect(screen.queryByTestId("going-page-bar")).toBeNull();
  });
  expect(screen.getByTestId("going-chip")).toHaveAttribute("data-state", "approval");
});

test("the chip stands in the page's status corner, at its foot on the right", async () => {
  const corner = { current: document.body.appendChild(document.createElement("div")) };
  corner.current.dataset.testid = "status-corner";
  try {
    open = showPage({ corner, run: changeRun({ state: "done" }) });
    expect((await chip()).parentElement).toBe(corner.current);
  } finally {
    corner.current.remove();
  }
});

test("a run that ends while the bar and the panel are closed shows Done with Open for 6 s, then the chip alone", async () => {
  open = showPage({ run: changeRun({}) });
  await chip();
  expect(screen.queryByRole("button", { name: "Open" })).toBeNull();
  await open.end(changeRun({ state: "done" }));
  const shown = screen.getByTestId("going-chip");
  expect(screen.getByTestId("going-chip-text").textContent).toBe("Done · set this to P1");
  expect(screen.getByRole("button", { name: "Open" })).toBeTruthy();
  const user = userEvent.setup({ delay: null });
  await user.hover(shown);
  jest.useFakeTimers();
  await user.unhover(shown);
  act(() => jest.advanceTimersByTime(5_000));
  expect(screen.queryByRole("button", { name: "Open" })).not.toBeNull();
  act(() => jest.advanceTimersByTime(1_500));
  expect(screen.queryByRole("button", { name: "Open" })).toBeNull();
  expect(screen.getByTestId("going-chip-text").textContent).toBe("Done · set this to P1");
});

test("a plan that comes to wait while the bar is closed says Needs you, with Review", async () => {
  open = showPage({ run: changeRun({}) });
  await chip();
  await open.end(changeRun({ plan: waitingPlan(), state: "waiting" }));
  expect(screen.getByTestId("going-chip-text").textContent).toBe("Needs you · Change DEMO-15");
  await userEvent.setup().click(screen.getByRole("button", { name: "Review" }));
  expect(open.onOpen).toHaveBeenCalled();
});

test("a run that ends while the docked panel shows another conversation shows no notice, only the chip", async () => {
  const before = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  try {
    open = showPage({ run: changeRun({}) });
    await chip();
    act(() => {
      keepAtSide({ draft: "", earlier: [], id: "run-9", login: LOGIN, typed: "another question" });
    });
    await open.end(changeRun({ state: "done" }));
    expect(screen.getByTestId("going-chip").getAttribute("data-state")).toBe("done");
    expect(screen.queryByRole("button", { name: "Open" })).toBeNull();
  } finally {
    window.matchMedia = before;
  }
});

test("a run that had already ended when the page came shows the chip, with no notice", async () => {
  open = showPage({ run: changeRun({ state: "done" }) });
  await chip();
  expect(screen.queryByRole("button", { name: "Open" })).toBeNull();
});

test("Ctrl-K opens the conversation of a run that works or whose plan waits, and the search otherwise", async () => {
  open = showPage({ run: changeRun({}) });
  await chip();
  openGoingRun();
  expect(openRunAsked("bar")).toBe("run-1");
  forgetOpenAsk();
  await open.end(changeRun({ plan: waitingPlan(), state: "waiting" }));
  openGoingRun();
  expect(openRunAsked("bar")).toBe("run-1");
  forgetOpenAsk();
  await open.end(changeRun({ state: "done" }));
  openGoingRun();
  expect(openRunAsked("bar")).toBeUndefined();
});
