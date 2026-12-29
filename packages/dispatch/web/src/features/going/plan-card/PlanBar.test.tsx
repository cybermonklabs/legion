import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { type HeldStream, holdStreams } from "../../../__tests__/held-streams";
import { userOnFakeClock } from "../../../__tests__/user";
import { ApiError, api, type WriteRequest } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import type { SearchResult } from "../../../api/types";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { SearchPalette } from "../../search/SearchPalette";
import { searchAnswer } from "../../search/search-fixture";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { appKeymap } from "../../shell/keymap";
import { changePlan, changeRun, planRow } from "./plan-fixture";
import type { ChangePlan, ChangeRun, PlanRow } from "./run-api";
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

const RUN_ROUTE = "/api/v2/going-runs/{id}";
const PAGE = "/projects/DEMO/issues";
const ASKED = "set DEMO-15 to P1";
const DO_ROW = "search-option-do";

const astrolabe: SearchResult = {
  href: "/issues/DEMO-3",
  id: "DEMO-3",
  kind: "issue",
  owner: { key: "DEMO-3", kind: "issue", status: "todo", title: "Astrolabe history" },
  rank: 1,
  snippet: "Astrolabe history",
};

const threeRows: readonly PlanRow[] = [
  planRow(0),
  planRow(1, {
    after: { parent: "DEMO-1", title: "Parse footnotes" },
    before: null,
    class: "create_plain",
    fields: ["issue"],
    issue: undefined,
    item: "DEMO",
  }),
  planRow(2, {
    after: { parent: "$1" },
    before: { parent: "DEMO-1" },
    fields: ["parent"],
    needs: [1],
  }),
];

interface Sent {
  readonly body: unknown;
  readonly method: string;
  readonly path: string;
}

type Answer = (body: unknown) => unknown;

interface Bar {
  readonly answers: Map<string, Answer>;
  readonly onClose: Mock<() => void>;
  readonly runs: Map<string, ChangeRun>;
  readonly sent: Sent[];
  readonly streams: HeldStream[];
  readonly user: UserEvent;
  readonly reopen: () => void;
  readonly restore: () => void;
}

function wordsOf(body: unknown): string {
  const words = typeof body === "object" && body !== null ? Reflect.get(body, "words") : "";
  return typeof words === "string" ? words : "";
}

function openBar({
  asks = false,
  canChange = true,
  hits = [],
}: {
  readonly asks?: boolean;
  readonly canChange?: boolean;
  readonly hits?: readonly SearchResult[];
} = {}): Bar {
  const runs = new Map<string, ChangeRun>();
  const sent: Sent[] = [];
  const answers = new Map<string, Answer>([
    [
      "POST /api/v2/going-runs",
      (body) => {
        const id = `run-${runs.size + 1}`;
        const made = changeRun({ id, words: wordsOf(body) });
        runs.set(id, made);
        return made;
      },
    ],
  ]);
  const answer = (method: string, path: string, body: unknown): unknown => {
    const given = answers.get(`${method} ${path}`);
    if (given !== undefined) {
      const answered = given(body);
      const reviewed = /^\/api\/v2\/going-runs\/([^/]+)\/plan-review$/u.exec(path)?.[1];
      const run = reviewed === undefined ? undefined : runs.get(reviewed);
      if (run !== undefined) runs.set(run.id, { ...run, plan: answered as ChangePlan });
      return answered;
    }
    const stopped = /^\/api\/v2\/going-runs\/([^/]+)\/state$/u.exec(path)?.[1];
    const run = stopped === undefined ? undefined : runs.get(stopped);
    if (method === "PUT" && run !== undefined) {
      const ended = { ...run, state: "stopped" as const };
      runs.set(run.id, ended);
      return ended;
    }
    throw new Error(`nothing answers ${method} ${path}`);
  };
  const realGet = api.get.bind(api) as (...args: unknown[]) => Promise<unknown>;
  const spies = [
    spyOn(api, "search").mockResolvedValue(searchAnswer([...hits])),
    spyOn(api, "getGoingCapability").mockResolvedValue({
      answer: { configured: asks, model: asks ? "answer-model" : "" },
      can_change: canChange,
      model_configured: false,
    }),
    spyOn(api, "getNewIssueSettings").mockResolvedValue({ label: "", session: "" }),
    spyOn(api, "send").mockImplementation((async (request: WriteRequest) => {
      sent.push({ body: request.body, method: request.method, path: request.path });
      return answer(request.method, request.path, request.body);
    }) as typeof api.send),
    spyOn(api, "get").mockImplementation(((
      pattern: string,
      params: { readonly id?: string },
      ...rest: unknown[]
    ) => {
      if (pattern !== RUN_ROUTE) return realGet(pattern, params, ...rest);
      const run = runs.get(params.id ?? "");
      return run === undefined
        ? Promise.reject(new ApiError(404, { code: "RUN_NOT_FOUND", error: "no such run" }))
        : Promise.resolve(structuredClone(run));
    }) as typeof api.get),
  ];
  const held = holdStreams();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "ana@example.com",
  });
  const onClose = jest.fn(() => {});
  const palette = () =>
    render(
      <MemoryRouter initialEntries={[PAGE]}>
        <QueryClientProvider client={queryClient}>
          <KeymapProvider>
            <SearchPalette onClose={onClose} open />
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  let view = palette();
  return {
    answers,
    onClose,
    reopen: () => {
      view.unmount();
      view = palette();
    },
    restore: () => {
      for (const spy of spies) spy.mockRestore();
      held.readStream.mockRestore();
      view.unmount();
      queryClient.clear();
    },
    runs,
    sent,
    streams: held.reads,
    user: userOnFakeClock(),
  };
}

async function flush(): Promise<void> {
  await tick(200, 10);
}

function box(): HTMLTextAreaElement {
  const found = screen.getByRole("combobox", { name: "Search" });
  if (!(found instanceof HTMLTextAreaElement)) throw new Error("the search box is not a textarea");
  return found;
}

function runView(): HTMLElement {
  return screen.getByTestId("plan-run");
}

function writes(bar: Bar, method: string, path: string): readonly unknown[] {
  return bar.sent
    .filter((one) => one.method === method && one.path === path)
    .map((one) => one.body);
}

function runOf(bar: Bar, id: string): ChangeRun {
  const run = bar.runs.get(id);
  if (run === undefined) throw new Error(`no run ${id}`);
  return run;
}

let eventId = 0;

async function give(bar: Bar, run: string, name: string, data: unknown): Promise<void> {
  const stream = bar.streams
    .filter((one) => one.path === `/api/v2/going-runs/${run}/events`)
    .at(-1);
  if (stream === undefined) throw new Error(`no stream reads ${run}`);
  eventId += 1;
  await act(async () =>
    stream.give(`id: ${eventId}\nevent: ${name}\ndata: ${JSON.stringify(data)}\n\n`)
  );
  await flush();
}

async function typeWords(bar: Bar, words: string): Promise<void> {
  await bar.user.click(box());
  await bar.user.paste(words);
  await tick(600, 50);
}

async function startRun(bar: Bar, words = ASKED): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
}

async function showPlan(bar: Bar, plan: ChangePlan, run = "run-1"): Promise<void> {
  bar.runs.set(run, { ...runOf(bar, run), plan, state: "waiting" });
  await give(bar, run, "plan", { plan: plan.plan, state: plan.state });
}

async function planSeen(bar: Bar, plan = changePlan(threeRows)): Promise<void> {
  await startRun(bar);
  await showPlan(bar, plan);
  await tick(700, 100);
}

function ticks(): HTMLElement[] {
  return within(screen.getByRole("region", { name: "Plan" })).getAllByRole("checkbox");
}

function planRowElement(row: number): HTMLElement {
  const found = runView().querySelector<HTMLElement>(`[data-plan-row="${row}"]`);
  if (found === null) throw new Error(`no plan row ${row}`);
  return found;
}

async function pressRepeatedEnter(target: HTMLElement): Promise<void> {
  await act(async () => {
    target.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", repeat: true })
    );
  });
  await flush();
}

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
      { context: expect.objectContaining({ path: PAGE }), line: "do", words: ASKED },
    ]);
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(runView().textContent).toContain(ASKED);
    expect(runView().textContent).toContain("Working…");
    expect(box().placeholder).toBe("Say what to change…");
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

test("other words put the Do row at the foot, where Enter opens the first hit", async () => {
  const bar = openBar({ hits: [astrolabe] });
  try {
    await typeWords(bar, "astrolabe history");
    const options = screen.getAllByRole("option");
    expect(options.at(-1)?.id).toBe(DO_ROW);
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("Mod+Enter opens the highlighted row, as Enter does", async () => {
  const bar = openBar({ hits: [astrolabe] });
  try {
    await typeWords(bar, ASKED);
    expect(screen.getAllByRole("option")[0]?.id).toBe(DO_ROW);
    await bar.user.keyboard("{ArrowDown}");
    expect(screen.getAllByRole("option")[1]?.getAttribute("aria-selected")).toBe("true");
    await bar.user.keyboard("{Control>}{Enter}{/Control}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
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
    expect(options[0]?.textContent).toContain("DEMO-4");
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    expect(options.at(-1)?.id).toBe(DO_ROW);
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
    expect(options[0]?.textContent).toContain("DEMO-4");
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    expect(options.at(-1)?.id).toBe(DO_ROW);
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
    expect(options.at(-1)?.id).toBe(DO_ROW);
    expect(options.at(-1)?.getAttribute("aria-selected")).toBe("true");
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
    expect(options[0]?.id).toBe("search-option-action-global-focus-pane");
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    expect(options.at(-1)?.id).toBe(DO_ROW);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs")).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
    unregister();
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
    const title = within(runView()).getByRole("textbox", { name: "Title" });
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
            field: "priority",
            message: "Someone set the priority to P2 since, so it stays.",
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
    expect(runView().textContent).toContain("Undone");
    expect(runView().textContent).toContain("Plan · undone");
    expect(planRowElement(0).textContent).toContain(
      "Someone set the priority to P2 since, so it stays."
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

test("closing the bar keeps a waiting plan, and opening it on the same page shows the plan again", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    bar.reopen();
    await flush();
    expect(screen.getByRole("region", { name: "Plan" }).textContent).toContain(
      "3 changes on 2 issues"
    );
    expect(ticks()).toHaveLength(3);
  } finally {
    bar.restore();
  }
});

test("words typed while a plan waits reject it, then start a follow-up", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () => {
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "stopped" });
    return changePlan(threeRows, { state: "rejected" });
  });
  try {
    await planSeen(bar);
    await bar.user.paste("only the priority");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([
      { decision: "reject", plan: 1, version: "v1" },
    ]);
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

test("Enter in the empty box waits 600 ms after the plan first shows before it approves, and the button works at once", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(threeRows, { state: "approved" })
  );
  try {
    await startRun(bar);
    await showPlan(bar, changePlan(threeRows));
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([]);
    await tick(600, 100);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("the Approve button approves a plan the moment it shows", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(threeRows, { state: "approved" })
  );
  try {
    await startRun(bar);
    await showPlan(bar, changePlan(threeRows));
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toHaveLength(1);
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

function runsStarted(bar: Bar): readonly unknown[] {
  return bar.sent
    .filter((sent) => sent.method === "POST" && sent.path === "/api/v2/going-runs")
    .map((sent) =>
      typeof sent.body === "object" && sent.body !== null ? Reflect.get(sent.body, "line") : ""
    );
}

test("a question marks the Ask line on top, and Enter asks it as a question run", async () => {
  const bar = openBar({ asks: true, hits: [astrolabe] });
  try {
    await bar.user.click(box());
    await bar.user.paste("what is left of the astrolabe history");
    await flush();
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-ask");
    expect(screen.getByTestId("search-keyboard-hints").textContent).toContain("to ask");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(runsStarted(bar)).toEqual(["ask"]);
  } finally {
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

function planFoot(): HTMLElement {
  const found = runView().querySelector<HTMLElement>("[data-plan-foot]");
  if (found === null) throw new Error("the plan has no foot");
  return found;
}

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
    expect(runView().querySelector("details summary")?.textContent).toBe("1 step");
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
    expect(within(fields).getByRole<HTMLInputElement>("textbox", { name: "Title" }).value).toBe(
      "Parse footnotes"
    );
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

const comment = planRow(0, {
  after: { body: "Keep the handle in view." },
  before: {},
  class: "text",
  fields: ["comment"],
  tool: "dispatch_comment",
});

const message = planRow(1, {
  after: {
    body: "Put the back-link first.",
    delivery: "aside",
    session: "session-1",
    to: "Architect of DEMO-15",
  },
  before: {},
  class: "send",
  fields: ["message"],
  tool: "dispatch_send_to_agent",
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

test("rows Undo reversed wear the undo mark, a sent message says it stays sent, and the plan says it is undone", async () => {
  const bar = openBar();
  const done = [
    { ...comment, result: "undone" as const, state: "done" as const },
    { ...message, result: "sent_not_undone" as const, state: "done" as const },
  ];
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(done, { state: "done" }),
      state: "done",
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(planRowElement(0).getAttribute("data-plan-mark")).toBe("undone");
    expect(planRowElement(1).getAttribute("data-plan-mark")).toBe("done");
    expect(planRowElement(1).textContent).toContain("Sent, not undone");
    expect(within(planRowElement(1)).queryByRole("textbox")).toBeNull();
    expect(planRowElement(1).textContent).toContain("Put the back-link first.");
    expect(screen.getByRole("region", { name: "Plan" }).textContent).toContain("Plan · undone");
    expect(planFoot().textContent).toBe("Undone, except 1 change that stays");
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
    expect(said.parentElement?.querySelector("svg")).not.toBeNull();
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

test("a plan whose only row is a message that stays sent still reads as undone after Undo", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        [{ ...message, row: 0, result: "sent_not_undone" as const, state: "done" as const }],
        {
          state: "done",
        }
      ),
      state: "done",
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(screen.getByRole("region", { name: "Plan" }).textContent).toContain("Plan · undone");
    expect(planFoot().textContent).toBe("Undone, except 1 change that stays");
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
    expect(line?.contains(within(planRowElement(0)).getByRole("textbox", { name: "Title" }))).toBe(
      false
    );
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
