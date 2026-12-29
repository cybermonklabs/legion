import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { expectKept, noAnswer, refusal } from "../../__tests__/kept-page";
import { statesOf } from "../../__tests__/registry-states";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { prependEventToLog } from "../../api/event-feed";
import type { Query } from "../../api/paths";
import { DispatchQueryClient } from "../../api/query-client";
import type { DispatchEvent, UserIssueState, UserState } from "../../api/types";
import { ACTION_BOUND_MS } from "../../components/focus-place";
import { runningAgent } from "../credentials/agent-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { writesOf } from "../writes/write-store";
import { ActivityTab } from "./ActivityTab";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function message(
  seq: number,
  by?: Extract<DispatchEvent, { type: "message.created" }>["payload"]["author"]
): DispatchEvent {
  const actor = by ?? { id: "alice", kind: "user" as const };
  return {
    actor,
    created_at: "2026-09-09T00:00:00Z",
    id: seq,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      author: actor,
      body: `Message ${seq}`,
      broadcast_id: null,
      reply_block: null,
      created_at: "2026-09-09T00:00:00Z",
      deliveries: [],
      id: `message-${seq}`,
      in_reply_to: null,
      issue_key: "CORE-1",
      target: null,
    },
    seq,
    type: "message.created",
  };
}

const QUERY_DEFAULTS = {
  defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
};

function newQueryClient(): QueryClient {
  return new QueryClient(QUERY_DEFAULTS);
}

function issueState(lastReadSeq = 0): UserIssueState {
  return { dismissed: [], last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

function renderTab(state: UserState, queryClient: QueryClient = newQueryClient()) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <main>
          <ActivityTab issueKey="CORE-1" state={state} />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("ActivityTab lists the issue's events under its own label and writes no read mark", async () => {
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([
    message(3),
    message(2),
    message(1),
  ]);
  const putIssueState = spyOn(api, "putIssueState");
  const view = renderTab({
    "CORE-1": { dismissed: [], last_read_seq: 2, pinned: false, seq: 0 },
  });

  try {
    const list = await screen.findByRole("list", { name: "Issue activity" });
    expect(within(list).getAllByText("sent a message")).toHaveLength(3);
    expect(within(list).getByLabelText("New since you last read")).toBeDefined();
    expect(putIssueState).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
    putIssueState.mockRestore();
  }
});

test("Load older hands the focus on after a read of the last page that took longer than a press lasts, and keeps the list when it gets no answer", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const last = Promise.withResolvers<DispatchEvent[]>();
  let down = true;
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, page) => {
    if (page?.before === undefined) {
      return Array.from({ length: 200 }, (_, index) => message(400 - index));
    }
    if (down) throw noAnswer();
    return last.promise;
  });
  const stop = emulateChromiumFocusFixup();
  const view = renderTab({}, new DispatchQueryClient(QUERY_DEFAULTS));
  try {
    await tick(300, 100);
    const older = screen.getByRole("button", { name: "Load older" });
    act(() => older.focus());
    await user.keyboard("{Enter}");
    await tick(300, 100);
    expectKept("the activity", older, "Load older");
    down = false;
    await user.keyboard("{Enter}");
    await tick(2 * ACTION_BOUND_MS, 1_000);
    expect(older).toHaveAccessibleName("Loading…");
    expect(document.activeElement).toBe(older);

    await act(async () => last.resolve([message(200)]));
    await tick(300, 100);
    expect(older.isConnected).toBe(false);
    expect(document.activeElement).toHaveAccessibleName("Pin");
  } finally {
    view.unmount();
    stop();
    getIssueEvents.mockRestore();
    realClock();
  }
});

test("a failed older read says so beside Load older, until the older rows are in", async () => {
  const user = userEvent.setup();
  let down = true;
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, page) => {
    if (page?.before === undefined) {
      return Array.from({ length: 200 }, (_, index) => message(400 - index));
    }
    if (down) throw noAnswer();
    return Array.from({ length: 200 }, (_, index) => message(200 - index));
  });
  const view = renderTab({}, new DispatchQueryClient(QUERY_DEFAULTS));
  const words = "Could not load older activity.";
  try {
    const older = await screen.findByRole("button", { name: "Load older" });
    expect(screen.queryByText(words)).toBeNull();
    await user.click(older);
    expect((await screen.findByText(words)).parentElement).toContainElement(older);

    down = false;
    await user.click(older);
    await waitFor(() => expect(document.querySelectorAll("[data-event-seq]")).toHaveLength(400));
    expect(older).toBeInTheDocument();
    expect(screen.queryByText(words)).toBeNull();
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("Retry after a failed Load older reads the older events, not the newest ones again", async () => {
  const user = userEvent.setup();
  const asked: (number | undefined)[] = [];
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, page) => {
    asked.push(page?.before);
    if (page?.before === undefined) {
      return Array.from({ length: 200 }, (_, index) => message(400 - index));
    }
    if (asked.length === 2) throw noAnswer();
    return [message(200)];
  });
  const view = renderTab({}, new DispatchQueryClient(QUERY_DEFAULTS));
  try {
    await user.click(await screen.findByRole("button", { name: "Load older" }));
    await user.click(await screen.findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Load older" })).toBeNull());
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(asked).toEqual([undefined, 201, 201]);
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("ActivityTab's Load older fetches the page before the oldest event it holds", async () => {
  const user = userEvent.setup();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const calls: Query<"/api/v1/issues/{key}/events", "get">[] = [];
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    calls.push(options ?? {});
    return options?.before === undefined ? firstPage : [message(0)];
  });
  const view = renderTab({});

  try {
    await screen.findByRole("list", { name: "Issue activity" });
    await user.click(await screen.findByRole("button", { name: "Load older" }));

    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[1]).toEqual({ before: 1, limit: 200 });
    await waitFor(() =>
      expect(
        within(screen.getByRole("list", { name: "Issue activity" })).getAllByText("sent a message")
      ).toHaveLength(201)
    );
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("Load older keeps the focus, says it is busy and sends no second read while the older page is read", async () => {
  const user = userEvent.setup();
  const older = Promise.withResolvers<DispatchEvent[]>();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(400 - index));
  let reads = 0;
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    if (options?.before === undefined) return firstPage;
    reads += 1;
    return older.promise;
  });
  const view = renderTab({});

  try {
    const loadOlder = await screen.findByRole("button", { name: "Load older" });
    expect(loadOlder).not.toHaveAttribute("aria-busy");
    await pressHeld(user, loadOlder, { name: "Load older", sent: () => reads });
    expect(loadOlder).toHaveTextContent("Loading…");
    expect(loadOlder).toHaveAttribute("aria-busy", "true");
    await act(async () =>
      older.resolve(Array.from({ length: 200 }, (_, index) => message(200 - index)))
    );
    await waitFor(() => expect(loadOlder).toHaveTextContent("Load older"));
    expect(loadOlder).not.toHaveAttribute("aria-disabled");
    expect(loadOlder).not.toHaveAttribute("aria-busy");
  } finally {
    older.resolve([]);
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("ActivityTab names a session author by its registered title", async () => {
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([
    message(1, { id: "e2e-long-title-session", kind: "session" }),
  ]);
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "e2e-long-title-session", title: "Reviewing PR #1478" })])
  );
  const view = renderTab({});

  try {
    const list = await screen.findByRole("list", { name: "Issue activity" });
    const name = await within(list).findByRole("link", { name: "Reviewing PR #1478" });
    expect(name).toHaveAttribute("href", "/agents/e2e-long-title-session/live");
    expect(name.closest("[title]")?.getAttribute("title")).toBe("Reviewing PR #1478");
    expect(within(list).queryByText(/^session:/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
    listAgentStates.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("a pin the server refuses shows refused in the store, and Retry re-sends it", async () => {
  const user = userEvent.setup();
  const originalGetMyState = api.getMyState;
  const originalPutIssueState = api.putIssueState;
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([message(1)]);
  const writes: string[][] = [];
  let refuse = true;
  let unmount: (() => void) | undefined;
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    api.getMyState = async () => ({ "CORE-1": issueState(9) });
    api.putIssueState = async (_issueKey, input) => {
      const dismissed = input.dismissed ?? [];
      writes.push(dismissed);
      if (refuse) {
        throw new ApiError(409, { code: "PIN_REFUSED", error: "refused" });
      }
      return { ...issueState(9), dismissed, seq: input.seq ?? 1 };
    };
    unmount = renderTab({ "CORE-1": issueState(9) }, queryClient).unmount;
    await user.click(await screen.findByRole("button", { name: "Pin" }));

    await waitFor(() =>
      expect(
        writesOf(queryClient)
          .rows()
          .map((write) => [write.label, write.status])
      ).toEqual([["Pin on CORE-1", "refused"]])
    );
    expect(screen.getByRole("button", { name: "Pin" })).not.toHaveAttribute("disabled");

    refuse = false;
    act(() => writesOf(queryClient).retry(writesOf(queryClient).rows()[0]?.id ?? 0));
    await waitFor(() => expect(writesOf(queryClient).rows()).toEqual([]));
    expect(writes).toEqual([["pinned_items:event:1"], ["pinned_items:event:1"]]);
  } finally {
    unmount?.();
    api.getMyState = originalGetMyState;
    api.putIssueState = originalPutIssueState;
    getIssueEvents.mockRestore();
  }
});

const ROW_HEIGHT = 40;
const LIST_TOP = 100;

function setScrollY(value: number): void {
  Object.defineProperty(window, "scrollY", { configurable: true, value, writable: true });
}

function installRowLayout(): { restore: () => void } {
  const rows = () => [...document.querySelectorAll<HTMLElement>("[data-event-seq]")];
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const all = rows();
    const index = all.indexOf(this as HTMLElement);
    const top = LIST_TOP + (index < 0 ? 0 : index * ROW_HEIGHT) - window.scrollY;
    const height = index < 0 ? all.length * ROW_HEIGHT : ROW_HEIGHT;
    return {
      bottom: top + height,
      height,
      left: 0,
      right: 100,
      toJSON: () => ({}),
      top,
      width: 100,
      x: 0,
      y: top,
    } as DOMRect;
  });
  const point = spyOn(document, "elementFromPoint").mockImplementation(
    (_x, y) => rows()[Math.floor((window.scrollY + y - LIST_TOP) / ROW_HEIGHT)] ?? null
  );
  const originalScrollBy = window.scrollBy;
  window.scrollBy = ((x: number | ScrollToOptions, y?: number) => {
    const top = typeof x === "number" ? y : x.top;
    if (top !== undefined) setScrollY(window.scrollY + top);
  }) as typeof window.scrollBy;
  return {
    restore: () => {
      rect.mockRestore();
      point.mockRestore();
      window.scrollBy = originalScrollBy;
    },
  };
}

test("an event arriving while the reader is in the history leaves their row where it was", async () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue(
    Array.from({ length: 12 }, (_, index) => message(12 - index))
  );
  const layout = installRowLayout();
  const queryClient = newQueryClient();
  let unmount: (() => void) | undefined;

  try {
    unmount = renderTab({ "CORE-1": issueState(99) }, queryClient).unmount;
    await screen.findByRole("list", { name: "Issue activity" });
    setScrollY(300);
    const reading = document.querySelectorAll<HTMLElement>("[data-event-seq]")[8];
    const seq = reading?.getAttribute("data-event-seq");
    const before = reading?.getBoundingClientRect().top;

    act(() => {
      prependEventToLog(queryClient, message(13));
    });
    await waitFor(() => expect(document.querySelectorAll("[data-event-seq]")).toHaveLength(13));

    expect(document.querySelector(`[data-event-seq="${seq}"]`)?.getBoundingClientRect().top).toBe(
      before
    );
    expect(window.scrollY).toBe(300 + ROW_HEIGHT);
  } finally {
    unmount?.();
    layout.restore();
    getIssueEvents.mockRestore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

async function withOlderRead(
  use: (tab: {
    fail: () => Promise<void>;
    land: (...rows: readonly DispatchEvent[]) => Promise<void>;
    pinOf: (seq: number) => HTMLElement | null;
    user: UserEvent;
  }) => Promise<void>
): Promise<void> {
  const user = userEvent.setup();
  const older = Promise.withResolvers<DispatchEvent[]>();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : older.promise
  );
  const view = render(
    <main>
      <button type="button">Watch</button>
      <MemoryRouter>
        <QueryClientProvider client={newQueryClient()}>
          <ActivityTab issueKey="CORE-1" state={{}} />
        </QueryClientProvider>
      </MemoryRouter>
    </main>
  );
  try {
    const loadOlder = await screen.findByRole("button", { name: "Load older" });
    act(() => loadOlder.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(loadOlder).toHaveTextContent("Loading…"));
    expect(loadOlder).toHaveFocus();
    await use({
      fail: () => act(async () => older.reject(refusal())),
      land: (...rows) => act(async () => older.resolve([...rows])),
      pinOf: (seq) =>
        document.querySelector<HTMLElement>(`[data-event-seq="${seq}"] button[aria-pressed]`),
      user,
    });
  } finally {
    older.resolve([]);
    view.unmount();
    getIssueEvents.mockRestore();
  }
}

test("Load older hands the focus to the last row that stood above it when no older page is left", async () => {
  await withOlderRead(async ({ land, pinOf }) => {
    await land(message(0), message(-1));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Load older" })).toBeNull());
    expect(pinOf(1)).toHaveFocus();
  });
});

test("Load older hands the focus to the last row when the older page is empty", async () => {
  await withOlderRead(async ({ land, pinOf }) => {
    await land();
    await waitFor(() => expect(screen.queryByText("Loading…")).toBeNull());
    expect(document.querySelectorAll("[data-event-seq]")).toHaveLength(200);
    expect(pinOf(1)).toHaveFocus();
  });
});

test("Load older hands the focus to a control that stays when the older read fails", async () => {
  await withOlderRead(async ({ fail }) => {
    await fail();
    expect(await screen.findByText("Could not load the activity.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry" })).toHaveFocus();
  });
});

test("rows that Load older adds leave the focus where the reader moved it during the read", async () => {
  await withOlderRead(async ({ land, pinOf, user }) => {
    await user.tab({ shift: true });
    expect(pinOf(1)).toHaveFocus();
    await land(message(0));
    await waitFor(() => expect(pinOf(0)).not.toBeNull());
    expect(pinOf(1)).toHaveFocus();
  });
});
