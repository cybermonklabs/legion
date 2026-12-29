import { afterAll, afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useParams } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { ApiError, api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentConversationPage } from "./AgentConversationPage";

const naturalWidth = Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, "naturalWidth");

beforeAll(async () => {
  await warmMarkdownRenderer();
  Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", {
    configurable: true,
    get: () => 1,
  });
});

afterAll(() => {
  if (naturalWidth !== undefined) {
    Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", naturalWidth);
  }
});

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const PNG =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
const PNG_BYTES = atob(PNG).length;
const SHOWN = `PNG from the conversation, ${PNG_BYTES} B`;
const REFUSED = "This image cannot be shown.";

const agent: Agent = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  host: "planner-host",
  last_activity: null,
  last_seen: Date.now(),
  machine_id: "planner-host",
  open_asks: 0,
  roles: [],
  session_id: SESSION,
  state: "live",
  title: "Planner",
};

let sockets: FakeLiveSockets;
let queryClient: QueryClient | undefined;
const spies: { mockRestore(): void }[] = [];

beforeEach(() => {
  sockets = installFakeLiveSockets();
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([agent]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({})
  );
});

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  if (queryClient !== undefined) liveSocketFor(queryClient).close();
  queryClient = undefined;
  sockets.restore();
});

function LiveView() {
  const { sessionId = "" } = useParams<{ sessionId: string }>();
  return <AgentConversationPage front sessionId={sessionId} />;
}

function renderPage(): void {
  queryClient = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  render(
    <MemoryRouter initialEntries={[`/agents/${SESSION}/live`]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route element={<LiveView />} path="/agents/:sessionId/live" />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function subscriptions(): string[] {
  return sockets
    .latest()
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === SESSION)
    .map((frame) => frame.sub);
}

function replay(frames: readonly unknown[]): void {
  const socket = sockets.latest();
  if (socket.readyState !== 1) act(() => socket.open());
  const sub = subscriptions().at(-1);
  if (sub === undefined) throw new Error("the page subscribed no live view of the session");
  act(() => {
    socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: { earlier: null, frames: frames as AgentStreamFrame[], session_id: SESSION, v: 1 },
    });
  });
}

function live(frame: unknown): void {
  const socket = sockets.latest();
  const sub = subscriptions().at(-1);
  if (sub === undefined) throw new Error("the page subscribed no live view of the session");
  act(() =>
    socket.receive({ type: "agent", sub, event: "frame", data: frame as AgentStreamFrame })
  );
}

const noAnswer = () =>
  new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER", error: "The session did not answer." });

function pictureReads(answered: ReadonlySet<string>) {
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, before) => {
    if (!answered.has(before)) throw noAnswer();
    return {
      frames: [],
      image: { data: PNG },
      kind: "history",
      session_id: SESSION,
      v: 1,
    } as never;
  });
  spies.push(read);
  return read;
}

const picture = (cursor: string) => ({ bytes: PNG_BYTES, cursor, mimeType: "image/png" });

function message(id: string, seq: number, cursors: readonly string[]) {
  return {
    kind: "message",
    message: {
      at: seq * 10,
      id,
      images: cursors.map(picture),
      parts: [
        { text: `Screens ${id}.`, type: "text" },
        ...cursors.map(() => ({ text: "[image]", type: "text" })),
      ],
      role: "user",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

test("the page draws a listed picture from the session's answer, in place of its [image] text", async () => {
  const read = pictureReads(new Set(["pic-1"]));
  renderPage();
  replay([message("u10", 2, ["pic-1"])]);

  const row = await screen.findByTestId("agent-message-user");
  expect(await within(row).findByRole("img", { name: SHOWN })).toBeTruthy();
  expect(row).not.toHaveTextContent("[image]");
  expect(read.mock.calls.map((call) => call[1])).toEqual(["pic-1"]);
});

test("a picture whose read gets no answer subscribes once more and is read from the cursor the new replay gives it", async () => {
  const read = pictureReads(new Set(["pic-new"]));
  renderPage();
  replay([message("u10", 2, ["pic-old"])]);

  await waitFor(() => expect(subscriptions()).toHaveLength(2));
  replay([message("u10", 2, ["pic-new"])]);

  const row = await screen.findByTestId("agent-message-user");
  expect(await within(row).findByRole("img", { name: SHOWN })).toBeTruthy();
  expect(within(row).queryByText(REFUSED)).toBeNull();
  expect(read.mock.calls.map((call) => call[1])).toEqual(["pic-old", "pic-old", "pic-new"]);
  expect(subscriptions()).toHaveLength(2);
});

test("a picture the new replay lists under its old cursor is read again once the session answers", async () => {
  const answered = new Set<string>();
  const read = pictureReads(answered);
  renderPage();
  replay([message("u10", 2, ["pic-1"])]);

  const row = await screen.findByTestId("agent-message-user");
  expect(await within(row).findByText(REFUSED)).toBeTruthy();
  await waitFor(() => expect(subscriptions()).toHaveLength(2));
  answered.add("pic-1");
  replay([message("u10", 2, ["pic-1"])]);

  expect(await within(row).findByRole("img", { name: SHOWN })).toBeTruthy();
  expect(within(row).queryByText(REFUSED)).toBeNull();
  expect(read.mock.calls.map((call) => call[1])).toEqual(["pic-1", "pic-1"]);
  expect(subscriptions()).toHaveLength(2);
});

test("pictures still not answered after that one new subscription say they cannot be shown, and the page subscribes no more", async () => {
  const read = pictureReads(new Set());
  renderPage();
  replay([message("u10", 2, ["a-1", "b-1"])]);

  await waitFor(() => expect(subscriptions()).toHaveLength(2));
  replay([message("u10", 2, ["a-2", "b-2"])]);

  const row = await screen.findByTestId("agent-message-user");
  await waitFor(() => expect(within(row).getAllByText(REFUSED)).toHaveLength(2));
  await waitFor(() =>
    expect(read.mock.calls.map((call) => call[1]).sort()).toEqual([
      "a-1",
      "a-1",
      "a-2",
      "b-1",
      "b-1",
      "b-2",
    ])
  );
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  expect(subscriptions()).toHaveLength(2);
  expect(read).toHaveBeenCalledTimes(6);
  expect(within(row).queryByRole("button", { name: "Try again" })).toBeNull();
  expect(within(row).queryByRole("img")).toBeNull();
});

test("a picture whose row the new replay does not list again keeps saying it cannot be shown", async () => {
  const read = pictureReads(new Set());
  renderPage();
  replay([message("u10", 2, ["old-1"])]);

  await waitFor(() => expect(subscriptions()).toHaveLength(2));
  replay([message("u20", 3, [])]);

  await screen.findByText("Screens u20.");
  const row = screen.getByText("Screens u10.").closest('[data-testid="agent-message-user"]');
  if (!(row instanceof HTMLElement)) throw new Error("the first row left the page");
  expect(await within(row).findByText(REFUSED)).toBeTruthy();
  await afterFrameAndTasks();
  expect(read.mock.calls.map((call) => call[1])).toEqual(["old-1", "old-1"]);
  expect(subscriptions()).toHaveLength(2);
});

test("once the new subscription brings a picture back, a later picture with no answer subscribes once more", async () => {
  const read = pictureReads(new Set(["pic-new", "pic-3"]));
  renderPage();
  replay([message("u10", 2, ["pic-old"])]);
  await waitFor(() => expect(subscriptions()).toHaveLength(2));
  replay([message("u10", 2, ["pic-new"])]);
  expect(await screen.findByRole("img", { name: SHOWN })).toBeTruthy();

  live(message("u20", 3, ["pic-2"]));
  await waitFor(() => expect(subscriptions()).toHaveLength(3));
  replay([message("u10", 2, ["pic-new"]), message("u20", 3, ["pic-3"])]);

  await waitFor(() => expect(screen.getAllByRole("img", { name: SHOWN })).toHaveLength(2));
  expect(read.mock.calls.map((call) => call[1])).toEqual([
    "pic-old",
    "pic-old",
    "pic-new",
    "pic-2",
    "pic-2",
    "pic-3",
  ]);
  expect(subscriptions()).toHaveLength(3);
});

test("a picture that shows beside one with no answer leaves the page on its one new subscription", async () => {
  const read = pictureReads(new Set(["b-1"]));
  renderPage();
  replay([message("u10", 2, ["a-1", "b-1"])]);

  await waitFor(() => expect(subscriptions()).toHaveLength(2));
  expect(await screen.findByRole("img", { name: SHOWN })).toBeTruthy();
  live(message("u20", 3, ["c-1"]));

  await screen.findByText("Screens u20.");
  await waitFor(() => expect(read.mock.calls.map((call) => call[1])).toContain("c-1"));
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  expect(subscriptions()).toHaveLength(2);
});

test("a picture that answers after the recovery replay leaves the stuck one on its one subscription", async () => {
  const shownLater = Promise.withResolvers<unknown>();
  const retry = Promise.withResolvers<never>();
  let aReads = 0;
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, before) => {
    if (before === "b-1") return shownLater.promise as never;
    aReads += 1;
    if (aReads === 1) throw noAnswer();
    return retry.promise;
  });
  spies.push(read);
  renderPage();
  replay([message("u10", 2, ["a-1", "b-1"])]);

  await waitFor(() => expect(subscriptions()).toHaveLength(2));
  replay([message("u10", 2, ["a-1", "b-1"])]);
  await waitFor(() => expect(aReads).toBe(2));
  await act(async () => {
    shownLater.resolve({
      frames: [],
      image: { data: PNG },
      kind: "history",
      session_id: SESSION,
      v: 1,
    });
    await shownLater.promise;
  });
  expect(await screen.findByRole("img", { name: SHOWN })).toBeTruthy();
  await act(async () => {
    retry.reject(noAnswer());
    await retry.promise.catch(() => undefined);
  });

  await waitFor(() => expect(screen.getByText(REFUSED)).toBeTruthy());
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  expect(subscriptions()).toHaveLength(2);
});
