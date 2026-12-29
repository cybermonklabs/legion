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

test("Mod+Enter runs the words from anywhere in the list", async () => {
  const bar = openBar({ hits: [astrolabe] });
  try {
    await typeWords(bar, "astrolabe history");
    await bar.user.keyboard("{Control>}{Enter}{/Control}");
    await flush();
    expect(writes(bar, "POST", "/api/v2/going-runs").map(wordsOf)).toEqual(["astrolabe history"]);
  } finally {
    bar.restore();
  }
});

test("an exact issue title keeps its place above the Do row", async () => {
  const drawer: SearchResult = {
    ...astrolabe,
    owner: { key: "DEMO-3", kind: "issue", status: "todo", title: "Close the sextant drawer" },
  };
  const bar = openBar({ hits: [drawer] });
  try {
    await typeWords(bar, "close the sextant drawer");
    expect(screen.getAllByRole("option").at(-1)?.id).toBe(DO_ROW);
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
    await bar.user.click(screen.getByRole("button", { name: "Approve 1" }));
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
    await bar.user.click(screen.getByRole("button", { name: "Approve" }));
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
    await bar.user.click(screen.getByRole("button", { name: "Approve" }));
    await flush();
    expect(planRowElement(0).textContent).toContain("Changed since the plan");
    expect(planRowElement(0).textContent).toContain("P2");
    expect(planRowElement(2).textContent).not.toContain("Changed since the plan");
    await bar.user.click(screen.getByRole("button", { name: "Approve" }));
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
    await bar.user.click(screen.getByRole("button", { name: "Approve" }));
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
    expect(screen.getByRole("button", { name: "Approve 1" })).toBeTruthy();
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
    await bar.user.click(screen.getByRole("button", { name: "Approve" }));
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
