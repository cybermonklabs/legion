import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, within } from "@testing-library/react";

import { jump, realClock, settle } from "../../__tests__/fake-clock";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { ApiError } from "../../api/client";
import { LIVE_SOCKET_STUCK_MS, liveSocketFor } from "../../api/live-socket";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { plainWrite, type Writes, writesOf } from "../writes/write-store";
import { BACK_ONLINE_DISMISS_MS, ConnectionNotice } from "./ConnectionNotice";

const start = new Date(2026, 9, 12, 9, 45);
const localTime = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });
const originalOnline = Object.getOwnPropertyDescriptor(navigator, "onLine");
let dispose: (() => void) | undefined;

beforeEach(() => {
  jest.useFakeTimers();
  jest.setSystemTime(start);
});

afterEach(() => {
  dispose?.();
  dispose = undefined;
  if (originalOnline === undefined) Reflect.deleteProperty(navigator, "onLine");
  else Object.defineProperty(navigator, "onLine", originalOnline);
  window.dispatchEvent(new Event("online"));
  realClock();
});

function setNetwork(online: boolean): void {
  Object.defineProperty(navigator, "onLine", { configurable: true, value: online });
  act(() => window.dispatchEvent(new Event(online ? "online" : "offline")));
}

function mountNotice(connectSocket = false) {
  const client = new QueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const live = liveSocketFor(client);
  const sockets = installFakeLiveSockets();
  const view = render(
    <QueryClientProvider client={client}>
      <ConnectionNotice />
    </QueryClientProvider>
  );
  dispose = () => {
    view.unmount();
    live.close();
    sockets.restore();
  };
  if (connectSocket) {
    act(() => {
      live.subscribeEvents({ since: () => null, onEvent() {}, onStart() {} });
      sockets.latest().open();
    });
  }
  return { notice: view.getByTestId("connection-pill"), writes: writesOf(client), live, sockets };
}

function press(writes: Writes, presentation: "indicator" | "quiet" = "indicator") {
  const reply = Promise.withResolvers<unknown>();
  act(() => {
    void writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Save the change",
        method: "POST",
        presentation,
        write: () => reply.promise,
      })
      .catch(() => undefined);
  });
  return reply;
}

function refuseReconnects(sockets: FakeLiveSockets): void {
  act(() => {
    for (let elapsed = 0; elapsed < LIVE_SOCKET_STUCK_MS; elapsed += 500) {
      jest.advanceTimersByTime(500);
      const socket = sockets.latest();
      if (socket.readyState === 0) socket.drop(1006);
    }
  });
}

test("a page that starts offline reports the time it mounted", () => {
  Object.defineProperty(navigator, "onLine", { configurable: true, value: false });
  const { notice } = mountNotice();
  expect(notice.textContent).toBe(
    `Offline since ${localTime.format(start)}. This page shows what it read before then, and keeps the changes you make in this tab until Dispatch can be reached.`
  );
});

test("an idle connection notice is mounted as an empty polite status", () => {
  const { notice } = mountNotice(true);
  expect(notice.tagName).toBe("P");
  expect(notice).toHaveAttribute("role", "status");
  expect(notice).toHaveAttribute("aria-live", "polite");
  expect(notice).toHaveAttribute("data-sr", "sr-shell-connection");
  expect(notice).toBeEmptyDOMElement();
});

test("an online socket that drops shows Reconnecting…", () => {
  const { notice, sockets } = mountNotice(true);
  act(() => sockets.latest().drop(1006));
  expect(notice.textContent).toBe("Reconnecting…");
});

test("two minutes of failed reconnects while online show the stuck notice and Reload", () => {
  const { notice, sockets } = mountNotice(true);
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    act(() => sockets.latest().drop(1006));
    refuseReconnects(sockets);
    expect(notice).toHaveTextContent("Live updates are not reaching this page");
    expect(within(notice).getByRole("button", { name: "Reload" })).toBeInTheDocument();
  } finally {
    random.mockRestore();
  }
});

test("the offline event replaces Reconnecting… with the local time of the transition", () => {
  const { notice, sockets } = mountNotice(true);
  act(() => sockets.latest().drop(1006));
  expect(notice.textContent).toBe("Reconnecting…");
  setNetwork(false);
  expect(notice.textContent).toBe(
    `Offline since ${localTime.format(start)}. This page shows what it read before then, and keeps the changes you make in this tab until Dispatch can be reached.`
  );
});

test("going offline keeps the offline notice even when the socket becomes stuck", () => {
  const { live, notice, sockets } = mountNotice(true);
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    setNetwork(false);
    const offline = notice.textContent;
    refuseReconnects(sockets);
    expect(live.state().stuck).toBe(true);
    expect(notice.textContent).toBe(offline);
    expect(within(notice).queryByRole("button", { name: "Reload" })).not.toBeInTheDocument();
  } finally {
    random.mockRestore();
  }
});

test("a reconnect with no tracked writes clears the notice when the socket opens", () => {
  const { notice, sockets } = mountNotice(true);
  setNetwork(false);
  setNetwork(true);
  act(() => sockets.latest().open());
  expect(notice).toBeEmptyDOMElement();
});

test("a reconnect with no tracked writes can still show Reconnecting…", () => {
  const { notice } = mountNotice(true);
  setNetwork(false);
  setNetwork(true);
  expect(notice.textContent).toBe("Reconnecting…");
});

test("the summary waits for both the pre-offline and offline writes to land", async () => {
  const { notice, writes } = mountNotice();
  const first = press(writes);
  setNetwork(false);
  const second = press(writes);
  setNetwork(true);
  first.resolve({});
  await act(settle);
  expect(notice).toBeEmptyDOMElement();
  second.resolve({});
  await act(settle);
  expect(notice.textContent).toBe("Back online: 2 changes sent.");
});

test("a landing and a definitive refusal appear together in the summary", async () => {
  const { notice, writes } = mountNotice(true);
  setNetwork(false);
  const first = press(writes);
  const second = press(writes);
  first.resolve({});
  await act(settle);
  expect(notice.textContent).toStartWith("Offline since ");
  setNetwork(true);
  expect(notice.textContent).toBe("Reconnecting…");
  second.reject(new ApiError(403, { error: "Forbidden" }));
  await act(settle);
  expect(notice.textContent).toBe("Back online: 1 change sent, 1 change not saved.");
});

test("the reconnect deadline counts a write still out, and its later landing does not change the summary", async () => {
  const { notice, writes } = mountNotice();
  setNetwork(false);
  const first = press(writes);
  const second = press(writes);
  setNetwork(true);
  first.resolve({});
  await act(settle);
  act(() => jest.advanceTimersByTime(SEND_DEADLINE_MS - 1));
  expect(notice).toBeEmptyDOMElement();
  await jump(1);
  expect(notice.textContent).toBe("Back online: 1 change sent, 1 change not confirmed yet.");
  second.resolve({});
  await act(settle);
  expect(writes.rows()).toHaveLength(0);
  expect(notice.textContent).toBe("Back online: 1 change sent, 1 change not confirmed yet.");
});

test("a stopped write is not confirmed rather than not saved", async () => {
  const { notice, writes } = mountNotice();
  setNetwork(false);
  const reply = press(writes);
  await jump(SEND_DEADLINE_MS);
  const [row] = writes.rows();
  expect(row.status).toBe("late");
  setNetwork(true);
  expect(writes.stop(row.id)).toBe(true);
  reply.reject(new ApiError(503, { error: "Unavailable" }));
  await act(settle);
  expect(notice.textContent).toBe("Back online: 1 change not confirmed yet.");
});

test("discarding the only tracked write while offline leaves no reconnect summary", () => {
  const { notice, writes } = mountNotice();
  setNetwork(false);
  writes.holdFor("alice");
  press(writes);
  const [row] = writes.rows();
  expect(row.status).toBe("queued");
  expect(writes.discard(row.id)).toBe(true);
  setNetwork(true);
  expect(notice).toBeEmptyDOMElement();
});

test("the reader's next key or pointer press clears the summary", async () => {
  const { notice, writes } = mountNotice();
  for (const pressEvent of ["keydown", "pointerdown"]) {
    setNetwork(false);
    const reply = press(writes);
    setNetwork(true);
    reply.resolve({});
    await act(settle);
    expect(notice.textContent).toBe("Back online: 1 change sent.");
    act(() => notice.dispatchEvent(new Event(pressEvent, { bubbles: true })));
    expect(notice).toBeEmptyDOMElement();
  }
});

test("the summary expires after 60 seconds", async () => {
  const { notice, writes } = mountNotice();
  setNetwork(false);
  const reply = press(writes);
  setNetwork(true);
  reply.resolve({});
  await act(settle);
  act(() => jest.advanceTimersByTime(BACK_ONLINE_DISMISS_MS - 1));
  expect(notice.textContent).toBe("Back online: 1 change sent.");
  await jump(1);
  expect(notice).toBeEmptyDOMElement();
});

test("a second offline event changes the time without losing the writes still being reconciled", async () => {
  const { notice, writes } = mountNotice();
  setNetwork(false);
  const first = press(writes);
  const second = press(writes);
  setNetwork(true);
  first.resolve({});
  await act(settle);
  await jump(5_000);
  const againAt = new Date(2026, 9, 12, 10, 15);
  jest.setSystemTime(againAt);
  setNetwork(false);
  await jump(SEND_DEADLINE_MS);
  expect(notice.textContent).toStartWith(`Offline since ${localTime.format(againAt)}.`);
  setNetwork(true);
  expect(notice).toBeEmptyDOMElement();
  second.resolve({});
  await act(settle);
  expect(notice.textContent).toBe("Back online: 2 changes sent.");
});

test("a write pressed and landed online does not trigger the summary", async () => {
  const { notice, writes } = mountNotice();
  const reply = press(writes);
  reply.resolve({});
  await act(settle);
  expect(writes.rows()).toHaveLength(0);
  expect(notice).toBeEmptyDOMElement();
});

test("the summary counts a quiet write once alongside an ordinary write", async () => {
  const { notice, writes } = mountNotice();
  setNetwork(false);
  const quiet = press(writes, "quiet");
  const ordinary = press(writes);
  setNetwork(true);
  quiet.resolve({});
  ordinary.resolve({});
  await act(settle);
  expect(notice.textContent).toBe("Back online: 2 changes sent.");
});
