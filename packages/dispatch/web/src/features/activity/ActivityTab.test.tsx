import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld, pressWithoutConnection } from "../../__tests__/held-press";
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

test.each([
  ["loads", false],
  ["fails", true],
] as const)(
  "a failed refresh warning survives Load older that %s, and Retry refreshes the newest activity",
  async (_ending, olderFails) => {
    const user = userEvent.setup();
    const asked: (number | undefined)[] = [];
    let refreshFails = false;
    let newest = 400;
    const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, page) => {
      asked.push(page?.before);
      if (page?.before === undefined) {
        if (refreshFails) throw noAnswer();
        return Array.from({ length: 200 }, (_, index) => message(newest - index));
      }
      if (olderFails) throw noAnswer();
      return Array.from({ length: 200 }, (_, index) => message((page.before ?? 0) - 1 - index));
    });
    const client = new DispatchQueryClient(QUERY_DEFAULTS);
    const view = renderTab({}, client);
    const warning = "Could not refresh the activity. Showing what was last loaded.";
    try {
      const older = await screen.findByRole("button", { name: "Load older" });
      refreshFails = true;
      newest = 401;
      await act(() => client.refetchQueries({ queryKey: ["events", "CORE-1"] }));
      await screen.findByText(warning);
      refreshFails = false;
      await user.click(older);
      await waitFor(() => expect(older.textContent).toBe("Load older"));
      if (!olderFails) {
        await waitFor(() =>
          expect(document.querySelector('[data-event-seq="200"]') !== null).toBe(true)
        );
      }
      expect(document.querySelector('[data-event-seq="401"]') !== null).toBe(false);
      expect(screen.queryByText(warning)?.textContent).toBe(warning);
      expect(asked).toEqual([undefined, undefined, 201]);

      await user.click(screen.getByRole("button", { name: "Retry" }));
      expect(asked[3], "Retry begins with the newest page").toBeUndefined();
      await waitFor(() =>
        expect(document.querySelector('[data-event-seq="401"]') !== null).toBe(true)
      );
      await waitFor(() => expect(screen.queryByText(warning) === null).toBe(true));
      expect(asked).toEqual(
        olderFails
          ? [undefined, undefined, 201, undefined]
          : [undefined, undefined, 201, undefined, 202]
      );
    } finally {
      view.unmount();
      client.clear();
      getIssueEvents.mockRestore();
    }
  }
);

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
    expect(loadOlder.getAttribute("data-acts-at-once")).toBeNull();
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

function installRowLayout(rowHeight = ROW_HEIGHT): { restore: () => void } {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const rows = () => [...document.querySelectorAll<HTMLElement>("[data-event-seq]")];
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const all = rows();
    const row = this.closest<HTMLElement>("[data-event-seq]");
    const index = row === null ? -1 : all.indexOf(row);
    const top = LIST_TOP + (index < 0 ? 0 : index * rowHeight) - window.scrollY;
    const height = index < 0 ? all.length * rowHeight : rowHeight;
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
    (_x, y) => rows()[Math.floor((window.scrollY + y - LIST_TOP) / rowHeight)] ?? null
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
      if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", scrollY);
    },
  };
}

test("an event arriving while the reader is in the history leaves their row where it was", async () => {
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
  }
});

const NEWEST_PAGE = Array.from({ length: 200 }, (_, index) => message(200 - index));

async function withOlderRead(
  use: (tab: {
    fail: () => Promise<void>;
    getIssueEvents: Mock<typeof api.getIssueEvents>;
    land: (...rows: readonly DispatchEvent[]) => Promise<void>;
    loadOlder: HTMLElement;
    pinOf: (seq: number) => HTMLElement | null;
    queryClient: QueryClient;
    user: UserEvent;
  }) => Promise<void>
): Promise<void> {
  const user = userEvent.setup();
  const older = Promise.withResolvers<DispatchEvent[]>();
  const queryClient = newQueryClient();
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? NEWEST_PAGE : older.promise
  );
  const view = render(
    <main>
      <button type="button">Watch</button>
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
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
      getIssueEvents,
      land: (...rows) => act(async () => older.resolve([...rows])),
      loadOlder,
      pinOf: (seq) =>
        document.querySelector<HTMLElement>(`[data-event-seq="${seq}"] button[aria-label="Pin"]`),
      queryClient,
      user,
    });
  } finally {
    older.resolve([]);
    view.unmount();
    getIssueEvents.mockRestore();
  }
}

test("Load older hands the focus to the first row it adds when no older page is left", async () => {
  await withOlderRead(async ({ land, pinOf }) => {
    await land(message(0), message(-1));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Load older" })).toBeNull());
    expect(pinOf(0)).toHaveFocus();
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

test("Load older pressed without a connection hands the focus to the first row it adds", async () => {
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : [message(0), message(-1)]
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
    const older = await screen.findByRole("button", { name: "Load older" });
    await pressWithoutConnection(userEvent.setup(), older, "Load older");
    await waitFor(() => expect(older).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.querySelector('[data-event-seq="0"] button[aria-label="Pin"]')).toHaveFocus();
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
  }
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

test.each([
  [
    "Load older, pressed and scrolled out of sight,",
    { lands: ["region", "Activity"], later: false, rowHeight: ROW_HEIGHT, scrolledTo: 7_340 },
  ],
  [
    "Retry of a refresh that failed once Load older was done, pressed and scrolled out of sight,",
    { lands: ["region", "Activity"], later: true, rowHeight: ROW_HEIGHT, scrolledTo: 8_000 },
  ],
  [
    "Retry of a refresh that failed once Load older was done, pressed and still in sight,",
    { lands: ["button", "Watch"], later: true, rowHeight: 3, scrolledTo: 0 },
  ],
] as const)(
  "%s hands the focus to no Pin, though one is in sight, and scrolls nothing",
  async (_pressed, { lands: [role, name], later, rowHeight, scrolledTo }) => {
    const layout = installRowLayout(rowHeight);
    const standAt = (control: HTMLElement, top: number) => {
      control.getBoundingClientRect = () => new DOMRect(0, top - window.scrollY, 60, 20);
    };
    const scrollTo = async (top: number) => {
      setScrollY(top);
      await afterFrameAndTasks();
    };
    try {
      await withOlderRead(async ({ getIssueEvents, land, loadOlder, pinOf, queryClient, user }) => {
        const listEnd = LIST_TOP + NEWEST_PAGE.length * rowHeight;
        standAt(loadOlder, listEnd + 12);
        await scrollTo(listEnd - 500);
        let pressed = loadOlder;
        let answer = () => land(message(0));
        if (later) {
          await answer();
          await waitFor(() => expect(loadOlder).not.toBeInTheDocument());
          await waitFor(() => expect(pinOf(0)).toHaveFocus());
          getIssueEvents.mockRejectedValueOnce(noAnswer());
          await act(async () => void queryClient.refetchQueries({ queryKey: ["events"] }));
          pressed = await screen.findByRole("button", { name: "Retry" });
          standAt(pressed, LIST_TOP - 40);
          await scrollTo(0);
          act(() => pressed.focus());
          const newest = Promise.withResolvers<DispatchEvent[]>();
          getIssueEvents.mockReturnValueOnce(newest.promise);
          await user.keyboard("{Enter}");
          await waitFor(() => expect(pressed).toHaveTextContent("Retrying…"));
          answer = () => act(async () => newest.resolve(NEWEST_PAGE));
        }
        await scrollTo(scrolledTo);
        expect(pressed).toHaveFocus();

        await answer();
        await waitFor(() => expect(pressed).not.toBeInTheDocument());
        await afterFrameAndTasks();
        const landing = screen.getByRole(role, { name });
        expect(landing).toHaveFocus();
        await user.keyboard("{Enter} ");
        expect(writesOf(queryClient).rows()).toEqual([]);
        expect(landing).toHaveFocus();
        expect(window.scrollY).toBe(scrolledTo);
        await user.tab();
        expect(pinOf(200)).toHaveFocus();
      });
    } finally {
      layout.restore();
    }
  }
);
