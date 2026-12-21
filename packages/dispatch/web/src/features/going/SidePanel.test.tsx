import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";

import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { GoingBlockData } from "../../api/types";
import type { GoingRun } from "./going-run";
import { openConversation, resetGoingStore, setPlace } from "./going-store";
import { SidePanel } from "./SidePanel";

const PAGE = "/issues/CORE-1";
const RUNS = "/api/v2/going-runs";
const AT = "2026-12-20T00:00:00Z";
const RUN: GoingRun = {
  context: null,
  continues: null,
  conversation: "c-1",
  created_at: AT,
  finished_at: null,
  first_step_at: null,
  first_text_at: null,
  id: "r-1",
  issues: [],
  level: "standard",
  line: "ask",
  mode: "ask",
  state: "working",
  stop_reason: null,
  used: { calls: 1, tokens: 10, working_ms: 1_000 },
  words: "Where are the open issues?",
};

let sizes: ResizeControl;
beforeEach(() => {
  sizes = installResizeObserver();
});
afterEach(() => {
  cleanup();
  resetGoingStore();
  sizes.restore();
});

function Here() {
  return <p data-testid="page-location">{useLocation().pathname}</p>;
}

/** Only the response at the network boundary is replaced: W2 parses and folds the saved events. */
function panel(run: GoingRun = RUN) {
  let body: ReadableStreamDefaultController<Uint8Array> | undefined;
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      body = controller;
    },
    cancel() {
      body = undefined;
    },
  });
  const requests: string[] = [];
  const fetch = spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    const path = String(input);
    requests.push(`${init?.method ?? "GET"} ${path}`);
    if (path === `${RUNS}/${run.id}/events`) {
      expect(new Headers(init?.headers).get("Last-Event-ID")).toBe("0");
      return new Response(stream, { headers: { "Content-Type": "text/event-stream" } });
    }
    throw new Error(`Unexpected request ${path}`);
  }) as typeof globalThis.fetch);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  openConversation([run]);
  setPlace("side");
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter
        future={{ v7_relativeSplatPath: true, v7_startTransition: true }}
        initialEntries={[PAGE]}
      >
        <Here />
        <SidePanel />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const encoder = new TextEncoder();
  let id = 0;
  return {
    requests,
    send: async (...frames: readonly (readonly [name: string, data: object])[]) => {
      await act(async () => {
        const events = frames.map(([name, data]) => {
          id += 1;
          return `id: ${id}\nevent: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
        });
        if (!body) throw new Error("The panel event stream is closed");
        body.enqueue(encoder.encode(events.join("")));
      });
    },
    restore: async () => {
      cleanup();
      resetGoingStore();
      body?.close();
      fetch.mockRestore();
    },
  };
}

const READ = { items: ["CORE-7"], kind: "read", label: "Read CORE-7", step: 2, tool: "read" };
const DONE = { offers: [], reason: "", state: "done" };
const SOURCE = { params: {}, source: "run", table: "chain" };
const BLOCKS: readonly GoingBlockData[] = [
  {
    kind: "chart",
    rows: [{ issues: 1, status: "todo" }, { issues: 4, status: "in_progress" }],
    spec: { ...SOURCE, mark: "bar", x: "status", y: "issues" },
    title: "Issues by status",
  },
  {
    kind: "table",
    rows: Array.from({ length: 12 }, (_, index) => ({ key: `CORE-${index + 7}`, status: "todo" })),
    spec: { ...SOURCE, columns: ["key", "status"] },
    title: "Open issues",
  },
  {
    kind: "metric",
    rows: [{ issues: 12 }],
    spec: { ...SOURCE, field: "issues", label: "Issues" },
    title: "Issue count",
  },
  {
    kind: "progress",
    rows: [{ done: 2, label: "Tasks", total: 5 }],
    spec: { ...SOURCE, done: "done", label: "label", total: "total" },
    title: "Progress",
  },
  {
    kind: "issue_list",
    rows: [{ key: "CORE-7", status: "todo", title: "Track the comet" }],
    spec: SOURCE,
    title: "Issues",
  },
  {
    kind: "agent_status",
    rows: [{ last_activity: "", open_asks: 1, session_id: "s-1", state: "live", title: "Planner" }],
    spec: SOURCE,
    title: "Agents",
  },
  {
    kind: "timeline",
    rows: [{ at: AT, label: "Traced the issue", lane: "merge" }],
    spec: SOURCE,
    title: "Recent work",
  },
];

// A real panel reading W2's saved frames. Removing block rendering or in-place navigation must
// fail these assertions, even when the stream still yields valid prose and a finished turn.
test("saved panel frames draw live work, prose and all seven blocks; a full-table link opens in place", async () => {
  const user = userEvent.setup();
  const summary = spyOn(api, "getIssueSummary").mockImplementation(async (key: string) => ({
    documents: [],
    key,
    project: "CORE",
    status: "todo",
    title: key === "CORE-7" ? "Track the comet" : key,
  }));
  const run = panel();
  try {
    const side = screen.getByRole("complementary", { name: "Command bar at the side" });
    const conversation = within(side);
    expect(conversation.getByTestId("going-thinking")).toHaveTextContent("Thinking…");
    await run.send(["call", { kind: "read", label: "Reading CORE-7", step: 2, tool: "read" }]);
    expect(await conversation.findByTestId("going-step-label")).toHaveTextContent("Reading CORE-7…");
    expect(conversation.queryByTestId("going-run-answer")).toBeNull();

    await run.send(
      ["tool", READ],
      ["reply", { labels: [], text: "Four issues are in progress.\n\n[CORE-6](dispatch://CORE-6)", tools: [] }],
      ...BLOCKS.map((block) => ["block", block] as const),
      ["end", DONE]
    );
    const fold = await conversation.findByTestId("going-steps-fold");
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold).toHaveTextContent("read 1 item");
    expect(await conversation.findByText("Four issues are in progress.")).toBeInTheDocument();
    expect(conversation.getByTestId("going-run-state")).toHaveTextContent("Done");
    expect(conversation.getAllByTestId("going-block").map((block) => block.dataset.kind)).toEqual([
      "chart",
      "table",
      "metric",
      "progress",
      "issue_list",
      "agent_status",
      "timeline",
    ]);
    const chart = conversation.getByTestId("going-block-chart");
    Object.defineProperty(chart, "clientWidth", { configurable: true, value: 360 });
    sizes.resize(chart);
    expect(
      within(chart)
        .getAllByTestId("going-block-chart-mark")
        .map((mark) => mark.getAttribute("aria-label"))
    ).toEqual(["Todo, Issues: 1", "In progress, Issues: 4"]);
    expect(conversation.getByTestId("going-block-metric-value")).toHaveTextContent("12");
    expect(conversation.getByRole("progressbar", { name: "Tasks" })).toHaveAttribute(
      "aria-valuenow",
      "2"
    );
    expect(conversation.getByTestId("going-block-issue")).toHaveTextContent("Track the comet");
    expect(conversation.getByTestId("going-block-agent")).toHaveTextContent("Planner");
    expect(conversation.getByTestId("going-block-timeline-event")).toHaveTextContent(
      "Traced the issue"
    );

    const answer = conversation.getByTestId("going-run-answer");
    const before = window.location.href;
    await user.click(await within(answer).findByRole("link", { name: /CORE-6/u }));
    await waitFor(() =>
      expect(screen.getByTestId("page-location")).toHaveTextContent("/issues/CORE-6")
    );
    expect(window.location.href).toBe(before);
    expect(conversation.getByTestId("going-box-chip")).toHaveTextContent("CORE-6");

    expect(within(conversation.getByTestId("going-block-table")).getAllByRole("row")).toHaveLength(9);
    await user.click(conversation.getByTestId("going-block-show-all"));
    const whole = conversation.getByTestId("going-block-whole");
    expect(whole.parentElement).toBe(side);
    expect(within(whole).getAllByRole("row")).toHaveLength(13);
    expect(within(whole).getByRole("button", { name: /Back to the conversation/ })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(conversation.queryByTestId("going-block-whole")).toBeNull();
    await user.click(conversation.getByTestId("going-block-show-all"));
    const table = within(conversation.getByTestId("going-block-whole"));
    const link = table.getAllByTestId("going-block-item")[0];
    if (link === undefined) throw new Error("The first saved issue has no table link");
    expect(link).toHaveAttribute("href", "/issues/CORE-7");
    await user.click(link);
    await waitFor(() =>
      expect(screen.getByTestId("page-location")).toHaveTextContent("/issues/CORE-7")
    );
    expect(window.location.href).toBe(before);
    expect(screen.getByRole("complementary", { name: "Command bar at the side" })).toBe(side);
    expect(conversation.getByTestId("going-run-answer")).toBe(answer);
    expect(run.requests).toEqual([`GET ${RUNS}/${RUN.id}/events`]);
  } finally {
    await run.restore();
    summary.mockRestore();
  }
});

test("a Stop folds its read and leaves Continue, not Try again", async () => {
  const run = panel();
  try {
    await run.send(
      ["tool", READ],
      ["end", { offers: [], reason: "STOPPED: its person stopped it", state: "stopped" }]
    );
    const end = within(await screen.findByTestId("going-run-end"));
    expect(end.getByRole("status")).toHaveTextContent("Stopped · read 1 item");
    expect(end.getByRole("button", { name: "Continue" })).toBeEnabled();
    expect(end.queryByRole("button", { name: "Try again" })).toBeNull();
    expect(screen.getByTestId("going-steps-fold")).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("going-step-label")).toBeNull();
  } finally {
    await run.restore();
  }
});

test("a failure explains the problem and shows Try again without provider diagnostics", async () => {
  const run = panel();
  try {
    await run.send([
      "end",
      { offers: [], reason: "MODEL_FAILED: azure: 502 Bad Gateway", state: "failed" },
    ]);
    const end = within(await screen.findByTestId("going-run-end"));
    expect(end.getByRole("status")).toHaveTextContent("Dispatch could not reach the model.");
    expect(end.getByRole("button", { name: "Try again" })).toBeEnabled();
    expect(end.queryByText(/MODEL_FAILED|502/u)).toBeNull();
    expect(end.queryByRole("button", { name: "Continue" })).toBeNull();
  } finally {
    await run.restore();
  }
});
