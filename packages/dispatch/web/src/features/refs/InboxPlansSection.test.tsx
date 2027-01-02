import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type { GoingConversation } from "@legion/contracts/dispatch-api-v2";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { type HeldStream, holdStreams } from "../../__tests__/held-streams";
import { layPlanRowsApart } from "../../__tests__/laid-out-rows";
import { answerMyInbox } from "../../__tests__/network";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import type { AuthenticatedUser } from "../../api/types";
import {
  WAITING_PLANS_REREAD_MS,
  type WaitingPlan,
  waitingPlansQuery,
} from "../../api/waiting-plans";
import { useInboxCount, useInboxCountReads } from "../inbox/useInboxCount";
import { answerIssueSummaries } from "../search/plan-card/plan-bar-fixture";
import { changePlan, changeRun, issueCall, planRow } from "../search/plan-card/plan-fixture";
import { planTitle } from "../search/plan-card/plan-rows";
import { resultWords } from "../search/plan-card/result-words";
import type { ChangePlan, ChangeRun } from "../search/plan-card/run-api";
import { LANDING_READ_MS, PLAN_READ_MS } from "../search/plan-card/useRun";
import { InboxPlansSection, WAITING_PLANS_NOT_LOADED } from "./InboxPlansSection";
import { warmMarkdownRenderer } from "./markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
});

const CONVERSATIONS_ROUTE = "/api/v2/going-conversations";
const RUN_ROUTE = "/api/v2/going-runs/{id}";
const PROPOSED = "2026-12-28T19:00:00Z";

interface Waiting extends WaitingPlan {
  readonly words: string;
}

function waitingPlan(run: string, shape: Partial<Waiting> = {}): Waiting {
  return {
    at: proposedAt(run),
    changes: 2,
    context: { block: "", issue: "DEMO-15", path: "/issues/DEMO-15", project: "DEMO" },
    conversation: `conversation-${run}`,
    issues: 1,
    plan: 1,
    run,
    title: "set DEMO-15 to P1 and assign it to me",
    version: "v1",
    waiting: 2,
    words: "set DEMO-15 to P1 and assign it to me",
    ...shape,
  };
}

function proposedAt(run: string): string {
  return new Date(Date.parse(PROPOSED) - Number(run.replace(/\D/gu, "")) * 60_000).toISOString();
}

function conversationOf(plan: Waiting): GoingConversation {
  return {
    at: plan.at,
    context: plan.context,
    id: plan.conversation,
    kept_until: new Date(Date.parse(plan.at) + 7 * 86_400_000).toISOString(),
    latest: plan.run,
    latest_context: plan.context,
    latest_title: plan.title,
    level: "standard",
    mode: "ask",
    offers: [],
    plan: {
      at: plan.at,
      changes: plan.changes,
      issues: plan.issues,
      plan: plan.plan,
      run: plan.run,
      state: "waiting",
      version: plan.version,
      waiting: plan.waiting,
    },
    state: "waiting",
    stop_reason: null,
    title: `the first turn of ${plan.conversation}`,
    turn_count: 1,
  };
}

interface ListQuery {
  readonly limit?: number;
  readonly offset?: number;
  readonly state?: string;
}

interface Sent {
  readonly body: unknown;
  readonly method: string;
  readonly path: string;
}

interface Page {
  beforePage: (offset: number) => void;
  readonly waitingReads: () => number;
  readonly plans: Map<string, Waiting>;
  readonly runs: Map<string, ChangeRun>;
  readonly sent: Sent[];
  readonly restore: () => void;
  readonly streams: () => readonly HeldStream[];
  failWaiting: boolean;
}

const twoRows = [planRow(0), planRow(1, { fields: ["assignee"], after: { assignee: "ana" } })];

function InboxNumber(): ReactNode {
  useInboxCountReads();
  const count = useInboxCount();
  return <output data-testid="inbox-number">{count === undefined ? "none" : count}</output>;
}

function openSection(
  plans: readonly Waiting[],
  drawn: ReactNode = <InboxPlansSection />,
  failing = false,
  kind: "session" | "user" = "user"
): Page {
  const listed = new Map(plans.map((plan) => [plan.run, plan]));
  const runs = new Map<string, ChangeRun>(
    plans.map((plan) => [
      plan.run,
      changeRun({
        id: plan.run,
        plan: changePlan(twoRows, { run: plan.run, version: plan.version }),
        state: "waiting",
        words: plan.words,
      }),
    ])
  );
  const sent: Sent[] = [];
  let waitingReads = 0;
  const page: Page = {
    beforePage: () => undefined,
    failWaiting: failing,
    plans: listed,
    restore: () => undefined,
    runs,
    sent,
    streams: () => [],
    waitingReads: () => waitingReads,
  };
  const realGet = api.get.bind(api) as (...args: unknown[]) => Promise<unknown>;
  const spies = [
    answerIssueSummaries(),
    spyOn(api, "getGoingCapability").mockResolvedValue({
      answer: { configured: false, model: "" },
      can_answer: false,
      can_change: true,
      model_configured: false,
    }),
    spyOn(api, "get").mockImplementation(((
      pattern: string,
      params: { readonly id?: string },
      ...rest: unknown[]
    ) => {
      if (pattern === CONVERSATIONS_ROUTE) {
        const query = (rest[0] ?? {}) as ListQuery;
        if (query.state !== "waiting") {
          return Promise.reject(new Error("the waiting plans were read without state=waiting"));
        }
        waitingReads += 1;
        const offset = query.offset ?? 0;
        page.beforePage(offset);
        const all = [...listed.values()];
        const limit = query.limit ?? 50;
        return page.failWaiting
          ? Promise.reject(new ApiError(500, { code: "INTERNAL", error: "down" }))
          : Promise.resolve({
              items: all.slice(offset, offset + limit).map(conversationOf),
              limit,
              offset,
              total: all.length,
            });
      }
      if (pattern !== RUN_ROUTE) return realGet(pattern, params, ...rest);
      const run = runs.get(params.id ?? "");
      return run === undefined
        ? Promise.reject(new ApiError(404, { code: "RUN_NOT_FOUND", error: "no such run" }))
        : Promise.resolve(structuredClone(run));
    }) as typeof api.get),
    spyOn(api, "send").mockImplementation((async (request: WriteRequest) => {
      sent.push({ body: request.body, method: request.method, path: request.path });
      const reviewed = /^\/api\/v2\/going-runs\/([^/]+)\/plan-review$/u.exec(request.path)?.[1];
      const run = reviewed === undefined ? undefined : runs.get(reviewed);
      if (request.method !== "PUT" || run?.plan === undefined) {
        throw new Error(`nothing answers ${request.method} ${request.path}`);
      }
      const decision = Reflect.get(request.body as object, "decision");
      const plan: ChangePlan = {
        ...run.plan,
        state: decision === "approve" ? "approved" : "rejected",
      };
      runs.set(run.id, {
        ...run,
        plan,
        state: decision === "approve" ? "queued" : "stopped",
        stop_reason: decision === "approve" ? null : "PLAN_REJECTED: the person rejected the plan",
      });
      listed.delete(run.id);
      return plan;
    }) as typeof api.send),
  ];
  const held = holdStreams();
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { ...APP_QUERY_DEFAULTS, retry: false } },
  });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(
    whoAmIQuery().queryKey,
    kind === "user"
      ? { event_head: "0", kind: "user", login: "ana@example.com" }
      : ({ event_head: "0", kind: "session", login: "planner" } as unknown as AuthenticatedUser)
  );
  const view = render(
    <MemoryRouter initialEntries={["/inbox"]}>
      <QueryClientProvider client={queryClient}>{drawn}</QueryClientProvider>
    </MemoryRouter>
  );
  return Object.assign(page, {
    streams: () => held.reads,
    restore: () => {
      for (const spy of spies) spy.mockRestore();
      held.readStream.mockRestore();
      view.unmount();
      queryClient.clear();
    },
  });
}

async function flush(): Promise<void> {
  await tick(200, 10);
}

async function planSeen(): Promise<void> {
  await tick(PLAN_READ_MS + 100, 100);
}

function item(run: string): HTMLElement {
  const found = document.querySelector(`[data-waiting-plan="${run}"]`);
  if (!(found instanceof HTMLElement)) throw new Error(`no waiting plan ${run}`);
  return found;
}

function reviews(page: Page, run: string): readonly unknown[] {
  return page.sent
    .filter((one) => one.method === "PUT" && one.path === `/api/v2/going-runs/${run}/plan-review`)
    .map((one) => one.body);
}

function lineOf(run: string): string {
  return item(run).querySelector("h3")?.textContent ?? "";
}

test("a waiting plan reads Plan, the plan's title, the conversation it came from and its time, with Review", async () => {
  const page = openSection([
    waitingPlan("run-1"),
    waitingPlan("run-2", {
      changes: 1,
      context: null,
      issues: 0,
      title: "make an issue for the footnotes",
      words: "make an issue for the footnotes",
    }),
  ]);
  try {
    await flush();
    const title = planTitle(twoRows);
    expect(lineOf("run-1")).toStartWith(
      `Plan · ${title} · from set DEMO-15 to P1 and assign it to me · `
    );
    expect(lineOf("run-2")).toStartWith(
      `Plan · ${title} · from make an issue for the footnotes · `
    );
    expect(within(item("run-1")).getByRole("button", { name: "Review" })).toBeTruthy();
    expect(item("run-1").textContent).not.toContain("waits for your approval");
    expect(screen.queryByTestId("plan-run")).toBeNull();
  } finally {
    page.restore();
  }
});

test("a waiting plan whose run is not read yet names the size of its plan in the place of its title", async () => {
  const page = openSection([waitingPlan("run-1")]);
  page.runs.delete("run-1");
  try {
    await flush();
    expect(lineOf("run-1")).toStartWith(
      "Plan · 2 changes on 1 issue · from set DEMO-15 to P1 and assign it to me · "
    );
  } finally {
    page.restore();
  }
});

test("an opened plan whose edited call value does not fit its type holds Approve with the reason and shows no Enter mark on it", async () => {
  const page = openSection([waitingPlan("run-1")]);
  page.runs.set(
    "run-1",
    changeRun({
      id: "run-1",
      plan: changePlan([issueCall], { run: "run-1", version: "v1" }),
      state: "waiting",
    })
  );
  const user = userOnFakeClock();
  try {
    await flush();
    await user.click(within(item("run-1")).getByRole("button", { name: "Review" }));
    await flush();
    await planSeen();
    const card = within(within(item("run-1")).getByTestId("plan-run"));
    await user.clear(card.getByRole("spinbutton", { name: "Priority" }));
    await planSeen();
    const approve = card.getByRole("button", { name: /^Approve/u });
    expect(approve).toHaveAccessibleDescription("Priority needs a whole number.");
    expect(approve.querySelector("[data-enter-key]")).toBeNull();
    await user.click(approve);
    await flush();
    expect(reviews(page, "run-1")).toEqual([]);
  } finally {
    page.restore();
  }
});

test("opening a waiting plan shows its plan card, and approving it sends the version the card shows", async () => {
  const page = openSection([waitingPlan("run-1")]);
  const user = userOnFakeClock();
  try {
    await flush();
    await user.click(within(item("run-1")).getByRole("button", { name: "Review" }));
    await flush();
    const card = within(item("run-1")).getByTestId("plan-run");
    expect(within(card).getByRole("region", { name: "Plan" })).toBeTruthy();
    await user.click(within(card).getByRole("button", { name: /^Approve/u }));
    await flush();
    expect(reviews(page, "run-1")).toEqual([]);
    expect(within(card).getByRole("button", { name: /^Approve/u })).toHaveAccessibleDescription(
      "New changes came into view. Press Approve again."
    );
    expect(within(card).getByText("New changes came into view. Press Approve again.")).toBeTruthy();
    await planSeen();
    await user.click(within(card).getByRole("button", { name: /^Approve/u }));
    await flush();
    expect(reviews(page, "run-1")).toEqual([
      expect.objectContaining({ decision: "approve", plan: 1, version: "v1" }),
    ]);
    expect(within(item("run-1")).getByTestId("plan-run").textContent).toContain(
      "Making the changes"
    );
    expect(document.querySelectorAll("[data-waiting-plan]")).toHaveLength(1);
    const landing = page.runs.get("run-1");
    if (landing?.plan === undefined) throw new Error("the approved run has no plan");
    page.runs.set("run-1", {
      ...landing,
      plan: {
        ...landing.plan,
        rows: (landing.plan.rows ?? []).map((row) => ({ ...row, state: "done" })),
        state: "done",
      },
      state: "done",
    });
    await tick(LANDING_READ_MS, 100);
    await flush();
    const result = within(item("run-1")).getByTestId("plan-run").textContent;
    expect(result).not.toContain("Making the changes");
    expect(result).toContain(resultWords(page.runs.get("run-1")?.plan ?? changePlan([])));
  } finally {
    page.restore();
  }
});

test("an opened plan says what it left out before its plan and its Approve, with nothing to open first", async () => {
  const left = 'Left out: "ask the reviewer to check the wording"';
  const page = openSection([waitingPlan("run-1")]);
  const user = userOnFakeClock();
  try {
    await flush();
    await user.click(within(item("run-1")).getByRole("button", { name: "Review" }));
    await flush();
    const stream = page.streams().find((one) => one.path === "/api/v2/going-runs/run-1/events");
    if (stream === undefined) throw new Error("no stream reads run-1");
    await act(async () =>
      stream.give(`id: 1\nevent: call\ndata: ${JSON.stringify({ label: left })}\n\n`)
    );
    await flush();
    const card = within(item("run-1")).getByTestId("plan-run");
    const line = within(card).getByText(left);
    const approve = within(card).getByRole("button", { name: /^Approve/u });
    expect(line.compareDocumentPosition(approve), "Approve after the line").toBe(
      Node.DOCUMENT_POSITION_FOLLOWING
    );
    expect(line.closest("[data-plan-steps]"), "the line outside Worked for").toBeNull();
  } finally {
    page.restore();
  }
});

async function enterOnFirstTick(below: boolean): Promise<readonly unknown[]> {
  const laid = layPlanRowsApart(below ? window.innerHeight : 120, 2);
  const page = openSection([waitingPlan("run-1")]);
  const user = userOnFakeClock();
  try {
    await flush();
    await user.click(within(item("run-1")).getByRole("button", { name: "Review" }));
    await flush();
    await planSeen();
    const first = within(item("run-1"))
      .getByTestId("plan-run")
      .querySelector<HTMLElement>("[data-plan-tick]");
    if (first === null) throw new Error("no tick on the first row");
    first.focus();
    await user.keyboard("{Enter}");
    await flush();
    return reviews(page, "run-1");
  } finally {
    page.restore();
    laid();
  }
}

test("in the Inbox, Enter on a row approves nothing while a later row was never in view", async () => {
  expect(await enterOnFirstTick(true)).toEqual([]);
});

test("in the Inbox, Enter on a row approves once every row was in view", async () => {
  expect(await enterOnFirstTick(false)).toHaveLength(1);
});

test("a plan rejected in the Inbox sends a rejection, and a closed answered plan leaves the list", async () => {
  const page = openSection([waitingPlan("run-1"), waitingPlan("run-2")]);
  const user = userOnFakeClock();
  try {
    await flush();
    await user.click(within(item("run-1")).getByRole("button", { name: "Review" }));
    await flush();
    await planSeen();
    await user.click(
      within(within(item("run-1")).getByTestId("plan-run")).getByRole("button", {
        name: /^Discard/u,
      })
    );
    await flush();
    expect(reviews(page, "run-1")).toEqual([
      expect.objectContaining({ decision: "reject", plan: 1, version: "v1" }),
    ]);
    expect(item("run-1").textContent).toContain("Nothing changed");
    expect(lineOf("run-1")).toContain(" · answered · ");
    expect(
      within(item("run-1")).getByRole("heading", { name: "set DEMO-15 to P1 and assign it to me" })
    ).toBeTruthy();
    expect(
      within(item("run-1")).getAllByText("set DEMO-15 to P1 and assign it to me")
    ).toHaveLength(1);
    expect(
      [...document.querySelectorAll<HTMLElement>("[data-waiting-plan]")].map(
        (one) => one.dataset.waitingPlan
      )
    ).toEqual(["run-1", "run-2"]);
    await user.click(within(item("run-1")).getByRole("button", { name: "Close the plan" }));
    await flush();
    expect(document.querySelector('[data-waiting-plan="run-1"]')).toBeNull();
    expect(item("run-2")).toBeTruthy();
  } finally {
    page.restore();
  }
});

test("the waiting plans are read again every thirty seconds, and a plan answered elsewhere leaves", async () => {
  const page = openSection([waitingPlan("run-1")]);
  try {
    await flush();
    const before = page.waitingReads();
    page.plans.delete("run-1");
    await act(async () => {
      jest.advanceTimersByTime(WAITING_PLANS_REREAD_MS);
    });
    await flush();
    expect(page.waitingReads()).toBe(before + 1);
    expect(document.querySelector('[data-waiting-plan="run-1"]')).toBeNull();
  } finally {
    page.restore();
  }
});

test("a hidden tab reads no waiting plans, and reads them once when it is shown again", async () => {
  const page = openSection([waitingPlan("run-1")]);
  try {
    await flush();
    const before = page.waitingReads();
    act(() => focusManager.setFocused(false));
    await act(async () => {
      jest.advanceTimersByTime(3 * WAITING_PLANS_REREAD_MS);
    });
    await flush();
    expect(page.waitingReads()).toBe(before);
    act(() => focusManager.setFocused(true));
    await flush();
    expect(page.waitingReads()).toBe(before + 1);
  } finally {
    act(() => focusManager.setFocused(undefined));
    page.restore();
  }
});

test("a failed read of the waiting plans says so", async () => {
  const page = openSection([]);
  try {
    await flush();
    expect(page.waitingReads()).toBe(1);
    page.failWaiting = true;
    await act(async () => {
      jest.advanceTimersByTime(WAITING_PLANS_REREAD_MS);
    });
    await flush();
    expect(screen.getByText(WAITING_PLANS_NOT_LOADED)).toBeTruthy();
  } finally {
    page.restore();
  }
});

test("the Inbox number counts each waiting plan once, as the Inbox counts give it, and reads no waiting plans", async () => {
  const plans = [waitingPlan("run-1"), waitingPlan("run-2")];
  const counted = spyOn(api, "getMyInbox").mockImplementation(async (query) => {
    const read = await answerMyInbox(query);
    const counts = read.answer.counts;
    return {
      ...read,
      answer: {
        ...read.answer,
        counts: {
          ...counts,
          needs_you: counts.needs_you + plans.length,
          plans_waiting: plans.length,
        },
      },
    };
  });
  const page = openSection(plans, <InboxNumber />);
  try {
    await flush();
    expect(screen.getByTestId("inbox-number").textContent).toBe("2");
    expect(page.waitingReads()).toBe(0);
  } finally {
    page.restore();
    counted.mockRestore();
  }
});

test("an approved plan leaves the Inbox number at once: the answer reads the number again", async () => {
  let waiting = () => 1;
  const counted = spyOn(api, "getMyInbox").mockImplementation(async (query) => {
    const read = await answerMyInbox(query);
    const counts = read.answer.counts;
    const plans = waiting();
    return {
      ...read,
      answer: {
        ...read.answer,
        counts: { ...counts, needs_you: counts.needs_you + plans, plans_waiting: plans },
      },
    };
  });
  const page = openSection(
    [waitingPlan("run-1")],
    <>
      <InboxNumber />
      <InboxPlansSection />
    </>
  );
  waiting = () => page.plans.size;
  const user = userOnFakeClock();
  try {
    await flush();
    expect(screen.getByTestId("inbox-number").textContent).toBe("1");
    await user.click(within(item("run-1")).getByRole("button", { name: "Review" }));
    await flush();
    await planSeen();
    const card = within(item("run-1")).getByTestId("plan-run");
    await user.click(within(card).getByRole("button", { name: /^Approve/u }));
    await flush();
    expect(reviews(page, "run-1")).toEqual([expect.objectContaining({ decision: "approve" })]);
    expect(screen.getByTestId("inbox-number").textContent).toBe("0");
  } finally {
    page.restore();
    counted.mockRestore();
  }
});

test("the waiting plans are read past one page of the list, each plan once", async () => {
  const many = Array.from({ length: 201 }, (_, index) => waitingPlan(`run-${index + 1}`));
  const page = openSection(many, null);
  const client = new QueryClient();
  try {
    expect(await client.fetchQuery(waitingPlansQuery())).toHaveLength(201);
    expect(page.waitingReads()).toBe(2);
    client.clear();
    page.beforePage = (offset) => {
      if (offset === 0) return;
      const earlier = [...page.plans.values()];
      page.plans.clear();
      for (const plan of [waitingPlan("run-0"), ...earlier]) page.plans.set(plan.run, plan);
    };
    expect(await client.fetchQuery(waitingPlansQuery())).toHaveLength(201);
    expect(page.waitingReads()).toBe(4);
  } finally {
    page.restore();
    client.clear();
  }
});

test("an agent's Inbox reads no command-bar plans", async () => {
  const page = openSection([waitingPlan("run-1")], <InboxPlansSection />, false, "session");
  try {
    await flush();
    expect(page.waitingReads()).toBe(0);
    expect(document.querySelector("[data-waiting-plan]")).toBeNull();
  } finally {
    page.restore();
  }
});
