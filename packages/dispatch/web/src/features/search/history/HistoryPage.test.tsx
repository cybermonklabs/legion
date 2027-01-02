import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type { GoingConversation, GoingConversationRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { type HeldStream, holdStreams } from "../../../__tests__/held-streams";
import { layPlanRowsApart } from "../../../__tests__/laid-out-rows";
import { userOnFakeClock } from "../../../__tests__/user";
import { ApiError, api, type WriteRequest } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../../api/query-client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { panelState, resetPanel } from "../panel/panel-store";
import { answerIssueSummaries } from "../plan-card/plan-bar-fixture";
import { changePlan, changeRun, planRow } from "../plan-card/plan-fixture";
import type { ChangeRun } from "../plan-card/run-api";
import { keepRun, resetKeptRun } from "../plan-card/run-store";
import { PLAN_READ_MS } from "../plan-card/useRun";
import { conversation } from "./conversation-fixture";
import { HistoryPage } from "./HistoryPage";
import { HISTORY_EMPTY, HISTORY_LEAD, HISTORY_NOT_LOADED, HISTORY_TITLE } from "./history-route";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
});

const LIST_ROUTE = "/api/v2/going-conversations";
const READ_ROUTE = "/api/v2/going-conversations/{id}";
const RUN_ROUTE = "/api/v2/going-runs/{id}";

interface Page {
  readonly restore: () => void;
  readonly sent: { readonly method: string; readonly path: string }[];
  readonly streams: HeldStream[];
}

function open(
  {
    failList = false,
    listed = [conversation()],
    read,
    reviewed,
    runs = new Map<string, ChangeRun>(),
  }: {
    failList?: boolean;
    listed?: readonly GoingConversation[];
    read?: GoingConversationRead;
    reviewed?: () => unknown;
    runs?: Map<string, ChangeRun>;
  },
  at = "/command-bar"
): Page {
  const sent: { method: string; path: string }[] = [];
  const realGet = api.get.bind(api) as (...args: unknown[]) => Promise<unknown>;
  const spies = [
    answerIssueSummaries(),
    spyOn(api, "get").mockImplementation(((
      pattern: string,
      params: { readonly id?: string },
      ...rest: unknown[]
    ) => {
      if (pattern === LIST_ROUTE) {
        return failList
          ? Promise.reject(new ApiError(500, { code: "INTERNAL", error: "down" }))
          : Promise.resolve({ items: [...listed], limit: 50, offset: 0, total: listed.length });
      }
      if (pattern === READ_ROUTE) {
        return read === undefined || read.id !== params.id
          ? Promise.reject(new ApiError(404, { code: "GOING_RUN_NOT_FOUND", error: "no" }))
          : Promise.resolve(structuredClone(read));
      }
      if (pattern === RUN_ROUTE) {
        const run = runs.get(params.id ?? "");
        return run === undefined
          ? Promise.reject(new ApiError(404, { code: "RUN_NOT_FOUND", error: "no such run" }))
          : Promise.resolve(structuredClone(run));
      }
      return realGet(pattern, params, ...rest);
    }) as typeof api.get),
    spyOn(api, "send").mockImplementation((async (request: WriteRequest) => {
      sent.push({ method: request.method, path: request.path });
      const undone = /^\/api\/v2\/going-runs\/([^/]+)\/reversal$/u.exec(request.path)?.[1];
      if (undone !== undefined) return { lines: [], run: undone };
      if (reviewed !== undefined && request.path.endsWith("/plan-review")) return reviewed();
      throw new Error(`nothing answers ${request.method} ${request.path}`);
    }) as typeof api.send),
  ];
  const held = holdStreams();
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { ...APP_QUERY_DEFAULTS, retry: false } },
  });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "ana@example.com",
  });
  const view = render(
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route element={<HistoryPage />} path="/command-bar" />
          <Route element={<HistoryPage />} path="/command-bar/:id" />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    restore: () => {
      for (const spy of spies) spy.mockRestore();
      held.readStream.mockRestore();
      view.unmount();
      queryClient.clear();
      resetPanel();
    },
    sent,
    streams: held.reads,
  };
}

async function flush(): Promise<void> {
  await tick(200, 10);
}

function row(id: string): HTMLElement {
  const found = document.querySelector(`[data-conversation="${id}"]`);
  if (!(found instanceof HTMLElement)) throw new Error(`no conversation ${id}`);
  return found;
}

function stateOf(id: string): string | undefined {
  return row(id).querySelector<HTMLElement>("[data-conversation-state]")?.textContent ?? undefined;
}

function chipIn(scope: Element): string | null | undefined {
  return scope.querySelector("[data-conversation-state]")?.getAttribute("data-conversation-state");
}

function header(): Element {
  const found = screen.getByTestId("command-bar-conversation").querySelector("header");
  if (found === null) throw new Error("no conversation header");
  return found;
}

test("History lists only the person's own conversations, each with its state, page and level", async () => {
  const page = open({
    listed: [
      conversation(),
      conversation({
        id: "run-2",
        plan: {
          at: "2026-12-29T08:57:00Z",
          changes: 7,
          issues: 5,
          plan: 1,
          run: "run-2",
          state: "waiting",
          version: "v1",
          waiting: 7,
        },
        state: "waiting",
        title: "Split INFRA-12 into parser and renderer",
      }),
      conversation({
        context: { block: "", issue: "", path: "/projects/BET", project: "BET" },
        id: "run-3",
        level: "standard",
        state: "done",
        title: "Where are my two evals",
      }),
      conversation({
        id: "run-4",
        level: "fast",
        state: "stopped",
        stop_reason: "CALL_BUDGET: the run reached its 6 model calls",
        title: "Find every issue that mentions the old upload route",
      }),
      conversation({
        id: "run-5",
        state: "stopped",
        stop_reason: "STOPPED: its person stopped it",
        title: "Draft release notes for INFRA's November work",
      }),
      conversation({
        id: "run-6",
        level: "fast",
        state: "failed",
        stop_reason: "MODEL_UNAVAILABLE: 503 Service Unavailable",
        title: "Relabel the intake issues by component",
      }),
    ],
  });
  try {
    await flush();
    expect(screen.getByRole("heading", { name: "Command bar" })).toBeTruthy();
    expect(screen.getByTestId("command-bar-history").textContent).toContain(HISTORY_LEAD);
    expect([stateOf("run-1"), stateOf("run-2"), stateOf("run-3")]).toEqual([
      "Working",
      "Needs you",
      "Done",
    ]);
    expect([stateOf("run-4"), stateOf("run-5"), stateOf("run-6")]).toEqual([
      "Stopped",
      "Stopped",
      "Failed",
    ]);
    expect(row("run-1").textContent).toContain("on DEMO-15");
    expect(row("run-1").textContent).toContain("Deep");
    expect(row("run-3").textContent).toContain("on the project BET");
    expect(row("run-2").textContent).toContain("A plan of 7 changes on 5 issues");
    expect(row("run-4").textContent).toContain("Stopped at Fast's step limit");
    expect(
      within(row("run-1"))
        .getByRole("link", { name: /Summarise this week/u })
        .getAttribute("href")
    ).toBe("/command-bar/run-1");
  } finally {
    page.restore();
  }
});

function groupsShown(): { readonly name: string; readonly titles: string[] }[] {
  return screen
    .getAllByRole("region", { name: /^(Today|Yesterday|This week|Earlier)$/u })
    .map((group) => ({
      name: group.getAttribute("aria-label") ?? "",
      titles: within(group)
        .getAllByRole("link")
        .map((link) => link.querySelector("[data-conversation-title]")?.textContent ?? ""),
    }));
}

const WEEK = [
  conversation({ at: "2026-12-29T09:00:00Z", id: "run-1", title: "Summarise the reviews" }),
  conversation({ at: "2026-12-28T15:00:00Z", id: "run-2", title: "Who owns the parser" }),
  conversation({ at: "2026-12-25T10:00:00Z", id: "run-3", title: "Relabel the intake reviews" }),
  conversation({ at: "2026-12-10T10:00:00Z", id: "run-4", title: "An older question" }),
];

test("History groups the conversations into Today, Yesterday, This week and Earlier", async () => {
  jest.setSystemTime(new Date("2026-12-29T12:00:00Z"));
  const page = open({ listed: WEEK });
  try {
    await flush();
    expect(groupsShown()).toEqual([
      { name: "Today", titles: ["Summarise the reviews"] },
      { name: "Yesterday", titles: ["Who owns the parser"] },
      { name: "This week", titles: ["Relabel the intake reviews"] },
      { name: "Earlier", titles: ["An older question"] },
    ]);
  } finally {
    page.restore();
  }
});

test("typing in History's filter keeps the conversations whose title holds the words", async () => {
  jest.setSystemTime(new Date("2026-12-29T12:00:00Z"));
  const user = userOnFakeClock();
  const page = open({ listed: WEEK });
  try {
    await flush();
    await user.type(screen.getByRole("searchbox", { name: "Filter conversations" }), "REVIEWS");
    await flush();
    expect(groupsShown()).toEqual([
      { name: "Today", titles: ["Summarise the reviews"] },
      { name: "This week", titles: ["Relabel the intake reviews"] },
    ]);
    await user.clear(screen.getByRole("searchbox", { name: "Filter conversations" }));
    await user.type(screen.getByRole("searchbox", { name: "Filter conversations" }), "astrolabe");
    await flush();
    expect(screen.getByTestId("command-bar-history").textContent).toContain(
      "No conversation matches “astrolabe”."
    );
  } finally {
    page.restore();
  }
});

test("Down and Up walk History's rows from the filter, and Enter opens the one with the focus", async () => {
  jest.setSystemTime(new Date("2026-12-29T12:00:00Z"));
  const user = userOnFakeClock();
  const page = open({ listed: WEEK });
  const link = (id: string) => within(row(id)).getByRole("link");
  try {
    await flush();
    const filter = screen.getByRole("searchbox", { name: "Filter conversations" });
    await user.click(filter);
    await user.keyboard("{ArrowDown}");
    expect(link("run-1")).toHaveFocus();
    await user.keyboard("{ArrowDown}{ArrowDown}");
    expect(link("run-3")).toHaveFocus();
    await user.keyboard("{ArrowUp}");
    expect(link("run-2")).toHaveFocus();
    await user.keyboard("{ArrowUp}{ArrowUp}");
    expect(filter).toHaveFocus();
    await user.keyboard("{ArrowDown}{ArrowDown}{Enter}");
    await flush();
    expect(screen.queryByRole("searchbox", { name: "Filter conversations" })).toBeNull();
  } finally {
    page.restore();
  }
});

test("an empty History and a failed read each say so", async () => {
  const empty = open({ listed: [] });
  try {
    await flush();
    expect(screen.getByText(HISTORY_EMPTY)).toBeTruthy();
  } finally {
    empty.restore();
  }
  const failed = open({ failList: true });
  try {
    await flush();
    expect(screen.getByText(HISTORY_NOT_LOADED)).toBeTruthy();
  } finally {
    failed.restore();
  }
});

const DONE_PLAN = changePlan([planRow(0, { state: "done" })], { run: "run-1", state: "done" });

function readOf(): GoingConversationRead {
  return {
    ...conversation({ state: "waiting", turn_count: 2 }),
    turns: [
      {
        ...changeRun({ id: "run-1", state: "done", undoable: true, words: "Set DEMO-15 to P1" }),
        context: null,
        frames: [],
        plan: DONE_PLAN,
        steps: [],
        undoable: true,
      },
      {
        ...changeRun({ id: "run-2", state: "waiting", words: "Now assign it to me" }),
        context: null,
        frames: [],
        plan: changePlan([planRow(0)], { run: "run-2" }),
        steps: [],
        undoable: false,
      },
    ],
  } as GoingConversationRead;
}

test("an earlier question that a later turn answered says Done, not that it waits for an answer", async () => {
  const asked = changeRun({
    id: "run-1",
    line: "ask",
    reply: "Which project should hold the new issue?",
    state: "done",
    words: "Log a bug: exports time out on big boards.",
  });
  const answer = changeRun({
    continues: "run-1",
    id: "run-2",
    line: "ask",
    reply: "Filed in DEMO.",
    state: "done",
    words: "DEMO",
  });
  const read = {
    ...conversation({ state: "done", turn_count: 2 }),
    turns: [asked, answer].map((run) => ({
      ...run,
      context: null,
      frames: [],
      steps: [],
    })),
  } as GoingConversationRead;
  const runs = new Map<string, ChangeRun>([
    ["run-1", asked],
    ["run-2", answer],
  ]);
  const page = open({ read, runs }, "/command-bar/run-1");
  try {
    await flush();
    const earlier = document.querySelector('[data-plan-earlier="run-1"]');
    if (!(earlier instanceof HTMLElement)) throw new Error("the earlier turn is not drawn");
    expect(earlier.textContent).toContain("Which project should hold the new issue?");
    expect(earlier.textContent).not.toContain("Waits for your answer");
    expect(earlier.textContent).toContain("Done");
  } finally {
    page.restore();
  }
});

test("a conversation reopens with its earlier turns, and Undo reverses the earlier one", async () => {
  const read = readOf();
  const runs = new Map<string, ChangeRun>([
    [
      "run-1",
      changeRun({
        id: "run-1",
        plan: DONE_PLAN,
        state: "done",
        undoable: true,
        words: "Set DEMO-15 to P1",
      }),
    ],
    [
      "run-2",
      changeRun({
        id: "run-2",
        plan: changePlan([planRow(0)], { run: "run-2" }),
        state: "waiting",
        words: "Now assign it to me",
      }),
    ],
  ]);
  const page = open({ read, runs }, "/command-bar/run-1");
  const user = userOnFakeClock();
  try {
    await flush();
    const view = screen.getByTestId("command-bar-conversation");
    expect(screen.getByTestId("conversation-title").textContent).toBe(
      "Summarise this week's reviews in BET"
    );
    expect(view.textContent).toContain("2 requests");
    expect(view.textContent).toContain("Set DEMO-15 to P1");
    expect(view.textContent).toContain("Now assign it to me");
    expect(
      within(view).getByTestId("plan-run").className.split(/\s+/u),
      "no rule inside the conversation's frame above its newest turn"
    ).not.toContain("border-t");
    const earlier = document.querySelector('[data-plan-earlier="run-1"]');
    if (!(earlier instanceof HTMLElement)) throw new Error("the earlier turn is not drawn");
    await user.click(within(earlier).getByRole("button", { name: /^Undo/u }));
    await flush();
    expect(page.sent).toEqual([{ method: "PUT", path: "/api/v2/going-runs/run-1/reversal" }]);
  } finally {
    page.restore();
  }
});

function replacedAt(undoable: boolean): {
  readonly read: GoingConversationRead;
  readonly runs: Map<string, ChangeRun>;
} {
  const replacedRun = changeRun({
    id: "run-1",
    plan: changePlan([planRow(0, { state: undoable ? "done" : "waiting" })], { run: "run-1" }),
    state: "stopped",
    stop_reason: "SUPERSEDED: its person's next message replaced it",
    undoable,
    words: "Set DEMO-15 to P1",
  });
  const read = readOf();
  const turns = read.turns ?? [];
  const replacing = { ...read, turns: [{ ...turns[0], ...replacedRun }, turns[1]] };
  const runs = new Map<string, ChangeRun>([
    ["run-1", replacedRun],
    [
      "run-2",
      changeRun({
        id: "run-2",
        plan: changePlan([planRow(0)], { run: "run-2" }),
        state: "waiting",
        words: "Now assign it to me",
      }),
    ],
  ]);
  return { read: replacing as GoingConversationRead, runs };
}

function earlierTurn(): HTMLElement {
  const earlier = document.querySelector('[data-plan-earlier="run-1"]');
  if (!(earlier instanceof HTMLElement)) throw new Error("the earlier turn is not drawn");
  return earlier;
}

test("a turn that the person's next words replaced reopens greyed as Replaced, with no words of a stop", async () => {
  const page = open(replacedAt(false), "/command-bar/run-1");
  try {
    await flush();
    expect(earlierTurn().hasAttribute("data-plan-replaced")).toBe(true);
    expect(within(earlierTurn()).getByText("Replaced")).toBeDefined();
    expect(earlierTurn().textContent).not.toContain("Stopped");
  } finally {
    page.restore();
  }
});

test("a replaced turn that made a change keeps its Undo and is not greyed", async () => {
  const page = open(replacedAt(true), "/command-bar/run-1");
  try {
    await flush();
    expect(earlierTurn().hasAttribute("data-plan-replaced")).toBe(false);
    expect(within(earlierTurn()).getByRole("button", { name: /^Undo/u })).toBeDefined();
  } finally {
    page.restore();
  }
});

test("the newest turn of a conversation that waits can be approved from History", async () => {
  const read = readOf();
  const runs = new Map<string, ChangeRun>([
    [
      "run-2",
      changeRun({
        id: "run-2",
        plan: changePlan([planRow(0)], { run: "run-2" }),
        state: "waiting",
        words: "Now assign it to me",
      }),
    ],
  ]);
  const page = open({ read, runs }, "/command-bar/run-1");
  try {
    await flush();
    await tick(PLAN_READ_MS + 100, 100);
    const now = screen.getByTestId("plan-run");
    expect(within(now).getByRole("region", { name: "Plan" })).toBeTruthy();
    expect(within(now).getByRole("button", { name: /^Approve/u })).toBeTruthy();
  } finally {
    page.restore();
  }
});

test("a waiting turn in History says what its plan left out before its Approve, with nothing to open first", async () => {
  const left = 'Left out: "ask the reviewer to check the wording"';
  const read = readOf();
  const runs = new Map<string, ChangeRun>([
    [
      "run-2",
      changeRun({
        id: "run-2",
        plan: changePlan([planRow(0)], { run: "run-2" }),
        state: "waiting",
        words: "Now assign it to me",
      }),
    ],
  ]);
  const page = open({ read, runs }, "/command-bar/run-1");
  try {
    await flush();
    const stream = page.streams.find((one) => one.path === "/api/v2/going-runs/run-2/events");
    if (stream === undefined) throw new Error("no stream reads run-2");
    stream.give(`id: 1\nevent: call\ndata: ${JSON.stringify({ label: left })}\n\n`);
    await flush();
    await tick(PLAN_READ_MS + 100, 100);
    const now = screen.getByTestId("plan-run");
    const line = within(now).getByText(left);
    const approve = within(now).getByRole("button", { name: /^Approve/u });
    expect(line.compareDocumentPosition(approve), "Approve after the line").toBe(
      Node.DOCUMENT_POSITION_FOLLOWING
    );
    expect(line.closest("[data-plan-steps]"), "the line outside Worked for").toBeNull();
  } finally {
    page.restore();
  }
});

test("after an approval in History, the conversation's state and its row in the list change with no reload", async () => {
  const user = userOnFakeClock();
  const read = readOf();
  const listed = [conversation({ state: "waiting", turn_count: 2 })];
  const runs = new Map<string, ChangeRun>([
    [
      "run-2",
      changeRun({
        id: "run-2",
        plan: changePlan([planRow(0)], { run: "run-2" }),
        state: "waiting",
        words: "Now assign it to me",
      }),
    ],
  ]);
  const reviewed = () => {
    Object.assign(read, { state: "working" });
    listed[0] = conversation({ state: "working", turn_count: 2 });
    return changePlan([planRow(0)], { run: "run-2", state: "approved" });
  };
  const page = open({ listed, read, reviewed, runs });
  try {
    await flush();
    expect(chipIn(row("run-1"))).toBe("waits");
    await user.click(within(row("run-1")).getByRole("link"));
    await flush();
    await tick(PLAN_READ_MS + 100, 100);
    expect(chipIn(header())).toBe("waits");
    await user.click(
      within(screen.getByTestId("plan-run")).getByRole("button", { name: /^Approve/u })
    );
    await flush();
    expect(page.sent.filter((one) => one.path === REVIEW_ROUTE)).toHaveLength(1);
    expect(chipIn(header())).toBe("running");
    await user.click(screen.getByRole("link", { name: HISTORY_TITLE }));
    await flush();
    expect(chipIn(row("run-1"))).toBe("running");
  } finally {
    page.restore();
  }
});

async function headerAfterEvent(
  frame: string,
  state: GoingConversation["state"],
  moved: Partial<ChangeRun>
): Promise<[string | null | undefined, string | null | undefined]> {
  const read = readOf();
  Object.assign(read, { state: "working" });
  Object.assign(read.turns?.[1] ?? {}, { plan: null, state: "working" });
  const words = "Now assign it to me";
  const runs = new Map<string, ChangeRun>([
    ["run-2", changeRun({ id: "run-2", state: "working", words })],
  ]);
  const page = open({ read, runs }, "/command-bar/run-1");
  try {
    await flush();
    const before = chipIn(header());
    const stream = page.streams.find((one) => one.path === "/api/v2/going-runs/run-2/events");
    if (stream === undefined) throw new Error("no stream reads run-2");
    Object.assign(read, { state });
    runs.set("run-2", changeRun({ id: "run-2", words, ...moved }));
    stream.give(frame);
    await flush();
    return [before, chipIn(header())];
  } finally {
    page.restore();
  }
}

test("when the newest turn ends while its conversation is open in History, the conversation's state changes with no reload", async () => {
  expect(
    await headerAfterEvent('id: 1\nevent: end\ndata: {"reason":"","state":"done"}\n\n', "done", {
      state: "done",
    })
  ).toEqual(["running", "done"]);
});

test("when the newest turn's plan comes while its conversation is open in History, the conversation says it waits with no reload", async () => {
  expect(
    await headerAfterEvent("id: 1\nevent: plan\ndata: {}\n\n", "waiting", {
      plan: changePlan([planRow(0)], { run: "run-2" }),
      state: "waiting",
    })
  ).toEqual(["running", "waits"]);
});

const REVIEW_ROUTE = "/api/v2/going-runs/run-2/plan-review";

async function enterOnFirstTick(below: boolean): Promise<string[]> {
  const user = userOnFakeClock();
  const rows = [0, 1, 2].map((at) =>
    planRow(at, { issue: `DEMO-${15 + at}`, item: `DEMO-${15 + at}` })
  );
  const plan = changePlan(rows, { run: "run-2" });
  const read = readOf();
  const runs = new Map<string, ChangeRun>([
    ["run-2", changeRun({ id: "run-2", plan, state: "waiting", words: "Now assign it to me" })],
  ]);
  const laid = layPlanRowsApart(below ? window.innerHeight : 120, rows.length);
  const page = open({ read, runs }, "/command-bar/run-1");
  try {
    await flush();
    await tick(PLAN_READ_MS + 100, 100);
    const first = screen.getByTestId("plan-run").querySelector<HTMLElement>("[data-plan-tick]");
    if (first === null) throw new Error("no tick on the first row");
    first.focus();
    await user.keyboard("{Enter}");
    await flush();
    return page.sent.filter((write) => write.path === REVIEW_ROUTE).map((write) => write.method);
  } finally {
    page.restore();
    laid();
  }
}

test("in History, Enter on a row approves nothing while later rows were never in view", async () => {
  expect(await enterOnFirstTick(true)).toEqual([]);
});

test("in History, Enter on a row approves once every row was in view", async () => {
  expect(await enterOnFirstTick(false)).toEqual(["PUT"]);
});

test("a conversation continues in the side panel from its newest turn, with the earlier turns above", async () => {
  const read = readOf();
  const page = open({ read }, "/command-bar/run-1");
  const user = userOnFakeClock();
  try {
    await flush();
    await user.click(screen.getByRole("button", { name: "Continue in the panel" }));
    expect(panelState().open).toBe(true);
    const taking = panelState().taking;
    expect(taking?.kind === "run" ? taking.run : taking).toEqual({
      draft: "",
      earlier: ["run-1"],
      id: "run-2",
      login: "ana@example.com",
      place: {
        context: {
          block: "",
          blocks: [],
          issue: "DEMO-15",
          issues: [],
          path: "/issues/DEMO-15",
          project: "DEMO",
          selection: "",
          session: "",
        },
        scope: undefined,
      },
      typed: "Now assign it to me",
    });
  } finally {
    page.restore();
  }
});

test("Continue in the panel keeps the words that the person left in the newest turn's box", async () => {
  keepRun({ draft: "and DEMO-16 too", id: "run-2", login: "ana@example.com", typed: "" });
  const page = open({ read: readOf() }, "/command-bar/run-1");
  const user = userOnFakeClock();
  try {
    await flush();
    await user.click(screen.getByRole("button", { name: "Continue in the panel" }));
    const taking = panelState().taking;
    expect(taking?.kind === "run" ? taking.run.draft : undefined).toBe("and DEMO-16 too");
  } finally {
    page.restore();
    resetKeptRun();
  }
});

test("a conversation whose place is hidden names no place in History, in its view or in the panel", async () => {
  const hidden = { context: null, latest_context: null };
  const listed = open({ listed: [conversation(hidden)] });
  try {
    await flush();
    expect(row("run-1").textContent).not.toContain("DEMO-15");
    expect(row("run-1").textContent).not.toMatch(/\bon\b/u);
  } finally {
    listed.restore();
  }
  const page = open({ read: { ...readOf(), ...hidden } }, "/command-bar/run-1");
  const user = userOnFakeClock();
  try {
    await flush();
    const head = screen.getByTestId("command-bar-conversation").querySelector("header");
    expect(head?.textContent).not.toContain("DEMO-15");
    expect(head?.textContent).not.toMatch(/\bon (the project )?[A-Z]/u);
    await user.click(screen.getByRole("button", { name: "Continue in the panel" }));
    const taking = panelState().taking;
    expect(taking?.kind).toBe("run");
    expect(taking?.kind === "run" ? taking.run.place : taking).toBeUndefined();
  } finally {
    page.restore();
  }
});

test("a conversation whose newest place is hidden continues in the panel with no place, not its first one", async () => {
  const page = open({ read: { ...readOf(), latest_context: null } }, "/command-bar/run-1");
  const user = userOnFakeClock();
  try {
    await flush();
    await user.click(screen.getByRole("button", { name: "Continue in the panel" }));
    const taking = panelState().taking;
    expect(taking?.kind).toBe("run");
    expect(taking?.kind === "run" ? taking.run.place : taking).toBeUndefined();
  } finally {
    page.restore();
  }
});

test("a conversation Dispatch cannot show names both reasons, seven days with no new turn or something the person can no longer open", async () => {
  const page = open({}, "/command-bar/gone");
  try {
    await flush();
    expect(
      screen.getByText(
        "Dispatch cannot show this. The conversation had no new turn for 7 days, or it used something that you can no longer open."
      )
    ).toBeTruthy();
  } finally {
    page.restore();
  }
});

test("a conversation whose approver signed out after the approval says so at its end, with what it made", async () => {
  const rows = [0, 1, 2].map((row) => planRow(row, { state: "approved" }));
  const plan = changePlan(rows, { run: "run-1", state: "approved" });
  const stopped = changeRun({
    id: "run-1",
    plan,
    state: "stopped",
    stop_reason: "SESSION_ENDED: the person this run acts for signed out",
    words: "Set DEMO-15 to P1",
  });
  const read = {
    ...conversation({ state: "stopped", stop_reason: stopped.stop_reason }),
    turns: [{ ...stopped, context: null, frames: [], plan, steps: [], undoable: false }],
  } as GoingConversationRead;
  const page = open({ read, runs: new Map([["run-1", stopped]]) }, "/command-bar/run-1");
  try {
    await flush();
    await tick(PLAN_READ_MS + 100, 100);
    const view = screen.getByTestId("command-bar-conversation");
    expect(view.querySelector("[data-plan-end]")?.textContent).toBe(
      "Stopped because your sign-in ended. Made 0 of 3 changes."
    );
  } finally {
    page.restore();
  }
});

test("on a phone a conversation's title keeps a readable width, and its state, page, level and time wrap under it", async () => {
  const page = open({ listed: [conversation()] });
  try {
    await flush();
    const title = within(row("run-1")).getByText("Summarise this week's reviews in BET");
    expect(title.className.split(/\s+/u)).toContain("min-w-[min(100%,16rem)]");
    expect(title.parentElement?.className.split(/\s+/u)).toContain("flex-wrap");
  } finally {
    page.restore();
  }
});
