import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { TooltipsProvider } from "@legion/design/components/surface";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import {
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { LegionIssueResponse, LegionIssueState } from "../../api/types";
import { LegionBlock } from "./LegionBlock";
import { AUTHOR_TEXT_ATTRIBUTE } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

const KEY = "ACME-1";
const LEGION = CONTROL_LABELS.legion;

let sockets: FakeLiveSockets;
const clients: QueryClient[] = [];

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) liveSocketFor(client).close();
  sockets.restore();
});

const IMPLEMENTING: LegionIssueState = {
  blocked_by: [],
  phase: "implementing",
  phase_since: "2026-11-20T18:35:00Z",
  phase_start_seen: true,
  roles: [
    { role: "architect", state: "working" },
    { role: "implementer", state: "working" },
    { role: "tester", state: "idle" },
  ],
  slot: 0,
  waiting_line: null,
  waiting_on: null,
};

function answerOf(state: Partial<LegionIssueState> = {}): LegionIssueResponse {
  return {
    configured: true,
    issue: KEY,
    project: "ACME",
    read: { at: "2026-11-20T20:22:00Z", error: null, ok: true },
    runs_revision: 2,
    state: { ...IMPLEMENTING, ...state },
  };
}

/** The block alone, as Details draws it while it is open. */
function renderBlock(tooltips = true): void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(client);
  render(
    <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
      <QueryClientProvider client={client}>
        <TooltipsProvider enabled={tooltips}>
          <LegionBlock issueKey={KEY} />
        </TooltipsProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** The page's live socket, accepted, and the `legion_issue` subscription it sent last. */
async function subscribed(): Promise<{ socket: FakeLiveSocket; sub: string }> {
  await waitFor(() => expect(sockets.sockets.length).toBeGreaterThan(0));
  const socket = sockets.latest();
  if (socket.readyState !== 1) act(() => socket.open());
  const frame = socket.subscribed("legion_issue");
  expect(frame.view).toEqual({ issue: KEY, kind: "legion_issue" });
  return { socket, sub: frame.sub };
}

function legionSubscribes(socket: FakeLiveSocket): number {
  return socket.subscribes().filter((frame) => frame.view.kind === "legion_issue").length;
}

function block(): HTMLElement {
  return screen.getByRole("region", { name: LEGION.heading });
}

function roleLines(region: HTMLElement): (string | null)[] {
  return within(region)
    .getAllByRole("listitem")
    .map((item) => item.textContent);
}

/** Dispatch's refusal of the subscription `sub`: a failure of its own, never `INVALID_FRAME`,
 *  which closes the socket rather than the subscription. */
function refusal(sub: string) {
  return errorFrame(sub, "INTERNAL", "the state could not be read: refused by the store");
}

test("Q1: while the first answer is out the block draws nothing", async () => {
  renderBlock();
  const { socket } = await subscribed();
  expect(legionSubscribes(socket)).toBe(1);
  expect(screen.queryByRole("region", { name: LEGION.heading })).toBeNull();
  expect(screen.queryByText(LEGION.heading)).toBeNull();
  expect(screen.queryByText(ANSWER_LINES.legion_unreadable)).toBeNull();
});

test("Q2: a read that failed draws the heading, the error line and Retry", async () => {
  renderBlock();
  const { socket, sub } = await subscribed();
  act(() => socket.receive(refusal(sub)));
  const region = await screen.findByRole("region", { name: LEGION.heading });
  expect(within(region).getByRole("heading", { name: LEGION.heading })).toBeDefined();
  expect(within(region).getByRole("alert").textContent).toBe(ANSWER_LINES.legion_unreadable);
  expect(within(region).getByRole("button", { name: CONTROL_LABELS.retry })).toBeDefined();
  expect(region.textContent, "the block drew Dispatch's error text").not.toContain("refused");
});

test("Q3: Retry subscribes again, and the block draws the answer", async () => {
  renderBlock();
  const { socket, sub } = await subscribed();
  act(() => socket.receive(refusal(sub)));
  const retry = await within(
    await screen.findByRole("region", { name: LEGION.heading })
  ).findByRole("button", { name: CONTROL_LABELS.retry });
  await userEvent.click(retry);
  await waitFor(() => expect(legionSubscribes(socket)).toBe(2));
  const again = socket.subscribed("legion_issue").sub;
  expect(again).not.toBe(sub);
  act(() => socket.receive(snapshotFrame(again, answerOf())));
  await waitFor(() => expect(within(block()).queryByRole("alert")).toBeNull());
  expect(within(block()).getByText("Implementing")).toBeDefined();
  expect(within(block()).queryByRole("button", { name: CONTROL_LABELS.retry })).toBeNull();
  expect(document.activeElement).toBe(
    within(block()).getByRole("heading", { name: LEGION.heading })
  );
});

test("Q4: a failure after an answer keeps the block and says so", async () => {
  renderBlock();
  const { socket, sub } = await subscribed();
  act(() => socket.receive(snapshotFrame(sub, answerOf())));
  expect(
    within(await screen.findByRole("region", { name: LEGION.heading })).getByText("Implementing")
  ).toBeDefined();
  act(() => socket.receive(refusal(sub)));
  await waitFor(() =>
    expect(within(block()).getByRole("alert").textContent).toBe(ANSWER_LINES.legion_unreadable)
  );
  expect(within(block()).getByText("Implementing")).toBeDefined();
  expect(within(block()).getByText(LEGION.at_work)).toBeDefined();
  expect(within(block()).getByRole("button", { name: CONTROL_LABELS.retry })).toBeDefined();
});

test("the block holds no list of runs or handoffs", async () => {
  const reads = [
    spyOn(api, "listSteps"),
    spyOn(api, "listHandoffs"),
    spyOn(api, "getHandoff"),
    spyOn(api, "getIssueEvents"),
  ];
  try {
    renderBlock();
    const { socket, sub } = await subscribed();
    act(() => socket.receive(snapshotFrame(sub, answerOf())));
    const region = await screen.findByRole("region", { name: LEGION.heading });
    expect(within(region).getAllByRole("list")).toHaveLength(1);
    expect(roleLines(region)).toEqual([
      "architect in a turn",
      "implementer in a turn",
      "tester idle",
    ]);
    expect(
      region.querySelector("[data-step-run], [data-history-item], [data-event-seq], [data-turn]"),
      "the block holds an entry of a run or a handoff"
    ).toBeNull();
    expect(
      reads.map((read) => read.mock.calls.length),
      "the block read the runs, the handoffs or the log"
    ).toEqual([0, 0, 0, 0]);
  } finally {
    for (const read of reads) read.mockRestore();
  }
});

test("a member of waiting_on is drawn as text", async () => {
  const kind = '<b data-wait-markup="kind">gate</b>';
  const ask = '<img data-wait-markup="ask" src="x" onerror="window.__waited = 1">';
  const url = "https://evil.example/asks/1";
  renderBlock();
  const { socket, sub } = await subscribed();
  act(() =>
    socket.receive(
      snapshotFrame(
        sub,
        answerOf({
          phase: "awaiting_person",
          slot: null,
          waiting_on: { ask, artifact_id: url, kind },
        })
      )
    )
  );
  const region = await screen.findByRole("region", { name: LEGION.heading });
  expect(within(region).getByText(LEGION.waits_on_person)).toBeDefined();
  expect(
    region.querySelector("[data-wait-markup]"),
    "a member of the wait became markup"
  ).toBeNull();
  expect(region.querySelector("a"), "a member of the wait became a link").toBeNull();
  for (const member of [kind, ask, url]) {
    const drawn = within(region).getByText(member);
    expect(drawn.closest(`[${AUTHOR_TEXT_ATTRIBUTE}]`), member).not.toBeNull();
  }
});

test("a delta of the live view changes the words", async () => {
  renderBlock();
  const { socket, sub } = await subscribed();
  act(() => socket.receive(snapshotFrame(sub, answerOf())));
  const region = await screen.findByRole("region", { name: LEGION.heading });
  expect(within(region).getByText("Implementing")).toBeDefined();
  expect(roleLines(region)).toEqual([
    "architect in a turn",
    "implementer in a turn",
    "tester idle",
  ]);
  const testing: LegionIssueState = {
    ...IMPLEMENTING,
    phase: "testing",
    roles: [
      { role: "architect", state: "working" },
      { role: "implementer", state: "idle" },
      { role: "tester", state: "working" },
    ],
  };
  act(() =>
    socket.receive({
      changed_at: null,
      counts: {},
      items: {},
      maps: {},
      revs: { fields: { state: "2" } },
      seq: "2",
      set: { state: testing },
      sub,
      type: "delta",
    })
  );
  await waitFor(() => expect(within(block()).getByText("Testing")).toBeDefined());
  expect(within(block()).queryByText("Implementing")).toBeNull();
  expect(roleLines(block())).toEqual([
    "architect in a turn",
    "implementer idle",
    "tester in a turn",
  ]);
  expect(legionSubscribes(socket), "the delta subscribed the view again").toBe(1);
});

test("tooltip-free Legion full times follow the current phase and read without retaining absent instants", async () => {
  renderBlock(false);
  const { socket, sub } = await subscribed();
  act(() => socket.receive(snapshotFrame(sub, answerOf())));
  const region = await screen.findByRole("region", { name: LEGION.heading });
  const initialPhase = new Date(IMPLEMENTING.phase_since ?? "").toLocaleString();
  const initialRead = new Date("2026-11-20T20:22:00Z").toLocaleString();
  for (const words of [initialPhase, initialRead]) {
    const fact = within(region).getByText(words, { exact: true, selector: "time" });
    expect(fact).toBeVisible();
    expect(fact).not.toHaveAttribute("tabindex");
  }
  const nextPhaseAt = "2026-11-21T08:14:37Z";
  const nextReadAt = "2026-11-21T08:19:43Z";
  const nextPhase = new Date(nextPhaseAt).toLocaleString();
  const nextRead = new Date(nextReadAt).toLocaleString();
  act(() =>
    socket.receive({
      type: "delta",
      sub,
      seq: "2",
      changed_at: null,
      counts: {},
      items: {},
      maps: {},
      revs: { fields: { state: "2", read: "2" } },
      set: {
        state: {
          ...IMPLEMENTING,
          phase: "testing",
          phase_since: nextPhaseAt,
          phase_start_seen: false,
        },
        read: { at: nextReadAt, ok: false, error: "read refused" },
      },
    })
  );
  await waitFor(() => {
    expect(within(region).queryByText(initialPhase, { exact: true, selector: "time" })).toBeNull();
    expect(within(region).queryByText(initialRead, { exact: true, selector: "time" })).toBeNull();
    expect(within(region).getByText(nextPhase, { exact: true, selector: "time" })).toBeVisible();
    expect(within(region).getByText(nextRead, { exact: true, selector: "time" })).toBeVisible();
  });
  expect(region.querySelector('[data-legion-line="phase"]')).toHaveTextContent(LEGION.since_before);
  expect(region.querySelector('[data-legion-line="read"]')).toHaveTextContent(
    LEGION.read_failed.before
  );
  expect(region.querySelector('[data-legion-line="read"]')).toHaveTextContent(
    LEGION.read_failed.after
  );
  expect(within(region).queryByRole("tooltip")).toBeNull();
  act(() =>
    socket.receive({
      type: "delta",
      sub,
      seq: "3",
      changed_at: null,
      counts: {},
      items: {},
      maps: {},
      revs: { fields: { state: "3", read: "3" } },
      set: {
        state: { ...IMPLEMENTING, phase_since: null },
        read: null,
      },
    })
  );
  await waitFor(() => {
    expect(within(region).queryByText(nextPhase, { exact: true, selector: "time" })).toBeNull();
    expect(within(region).queryByText(nextRead, { exact: true, selector: "time" })).toBeNull();
    expect(region.querySelector('[data-legion-line="read"]')).toBeNull();
  });
});
