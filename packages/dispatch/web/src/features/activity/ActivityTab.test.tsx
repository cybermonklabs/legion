import { beforeAll, expect, spyOn, test } from "bun:test";
import { notifyManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the press must reach the window before the refetch notification.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld, pressWithoutConnection } from "../../__tests__/held-press";
import { statesOf } from "../../__tests__/registry-states";
import { ApiError, api } from "../../api/client";
import { prependEventToLog } from "../../api/event-feed";
import type { Query } from "../../api/paths";
import { DispatchQueryClient } from "../../api/query-client";
import {
  backgroundRead,
  limitBackgroundReads,
  readContext,
  readingAs,
  waitForStart,
} from "../../api/read-purpose";
import type { DispatchEvent, UserIssueState, UserState } from "../../api/types";
import { runningAgent } from "../credentials/agent-fixture";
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

function newQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

function issueState(lastReadSeq = 0): UserIssueState {
  return { dismissed: [], last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

function renderTab(state: UserState, queryClient: QueryClient = newQueryClient()) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ActivityTab issueKey="CORE-1" state={state} />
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

test.each([
  {
    name: "a refused Activity refresh replaces the cached list",
    error: new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "Issue not found" }),
    message: "Could not load the activity.",
    retry: undefined,
    keepRows: false,
  },
  {
    name: "an unanswered Activity refresh keeps the cached list",
    error: new ApiError(503, { error: "Service unavailable" }),
    message: "Could not refresh the activity.",
    retry: "Retry refresh",
    keepRows: true,
  },
])("$name", async ({ error, message: failure, retry, keepRows }) => {
  const queryClient = newQueryClient();
  const getIssueEvents = spyOn(api, "getIssueEvents")
    .mockResolvedValueOnce([message(14)])
    .mockRejectedValueOnce(error)
    .mockResolvedValue([message(15)]);
  const view = renderTab({}, queryClient);
  try {
    await screen.findByRole("list", { name: "Issue activity" });
    expect(document.querySelector('[data-event-seq="14"]')).not.toBeNull();
    await act(() => queryClient.refetchQueries({ queryKey: ["events", "CORE-1"] }));
    const alert = await screen.findByRole("alert");
    expect(document.querySelector('[data-event-seq="14"]') !== null).toBe(keepRows);
    expect(alert).toHaveTextContent(failure);
    if (retry === undefined) {
      expect(within(alert).queryByRole("button")).toBeNull();
      await act(() => queryClient.refetchQueries({ queryKey: ["events", "CORE-1"] }));
    } else {
      await userEvent.setup().click(screen.getByRole("button", { name: retry }));
    }
    await waitFor(() => expect(document.querySelector('[data-event-seq="15"]')).not.toBeNull());
    expect(screen.queryByRole("alert")).toBeNull();
    expect(getIssueEvents).toHaveBeenCalledTimes(3);
    expect(getIssueEvents.mock.calls.every(([, options]) => options?.before === undefined)).toBe(
      true
    );
  } finally {
    view.unmount();
    queryClient.clear();
    getIssueEvents.mockRestore();
  }
});

test("ActivityTab mounts one window of its events, and Load older fetches the page before the oldest it holds", async () => {
  const user = userEvent.setup();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const calls: Query<"/api/v1/issues/{key}/events", "get">[] = [];
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    calls.push(options ?? {});
    return options?.before === undefined ? firstPage : [message(0)];
  });
  const layout = installRowLayout();
  const view = renderTab({});

  try {
    const list = await screen.findByRole("list", { name: "Issue activity" });
    await waitFor(() =>
      expect(within(list).getAllByText("sent a message").length).toBeGreaterThan(0)
    );
    const drawn = within(list).getAllByText("sent a message").length;
    expect(drawn, "the list mounts every event it holds").toBeLessThan(100);
    expect(calls, "the window read the next page before the reader reached it").toHaveLength(1);

    await user.click(await screen.findByRole("button", { name: "Load older" }));

    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[1]).toEqual({ before: 1, limit: 200 });
    await waitFor(() =>
      expect(
        screen.queryByRole("button", { name: "Load older" }),
        "the older page never landed"
      ).toBeNull()
    );
    expect(within(list).getAllByText("sent a message").length).toBe(drawn);
  } finally {
    view.unmount();
    layout.restore();
    getIssueEvents.mockRestore();
  }
});

test("ActivityTab reads the page before its oldest event once, when the reader reaches its oldest event", async () => {
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const calls: Query<"/api/v1/issues/{key}/events", "get">[] = [];
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    calls.push(options ?? {});
    return options?.before === undefined ? firstPage : [message(0)];
  });
  const layout = installRowLayout();
  const view = renderTab({});

  try {
    const list = await screen.findByRole("list", { name: "Issue activity" });
    await waitFor(() => expect(list.querySelector("[data-event-seq]")).not.toBeNull());
    expect(calls, "a page was read before the reader reached the end").toHaveLength(1);
    act(() => scrollTo(LIST_TOP + firstPage.length * ROW_STEP));
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[1]).toEqual({ before: 1, limit: 200 });
    await waitFor(() => expect(list.querySelector('[data-event-seq="0"]')).not.toBeNull());
    expect(screen.queryByRole("button", { name: "Load older" })).toBeNull();
    expect(list.querySelector("[data-event-seq]")?.getAttribute("aria-setsize")).toBe("-1");
    expect(calls).toHaveLength(2);
  } finally {
    view.unmount();
    layout.restore();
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

const ROW_HEIGHT = 44;
const ROW_STEP = ROW_HEIGHT + 4;
const LIST_TOP = 100;

function setScrollY(value: number): void {
  Object.defineProperty(window, "scrollY", { configurable: true, value, writable: true });
}

function scrollTo(value: number): void {
  setScrollY(value);
  window.dispatchEvent(new Event("scroll"));
}

function installRowLayout(drawEnd: () => boolean = () => true): { restore: () => void } {
  const rows = () => [...document.querySelectorAll<HTMLElement>("[data-event-seq]")];
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const all = rows();
    const row = this.closest("[data-event-seq][data-index]");
    const control =
      this instanceof HTMLButtonElement &&
      this.closest("section[aria-label='Activity']") &&
      row === null;
    const index = row === null ? (control ? 202 : -1) : Number(row.getAttribute("data-index"));
    const top = LIST_TOP + (index < 0 ? 0 : index * ROW_STEP) - window.scrollY;
    const height =
      index < 0 ? all.length * ROW_STEP : index >= 200 && !control && !drawEnd() ? 0 : ROW_HEIGHT;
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
    (_x, y) =>
      rows().find((row) => {
        const box = row.getBoundingClientRect();
        return box.top <= y && y < box.bottom;
      }) ?? null
  );
  const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this.getBoundingClientRect().height;
    },
  });
  const originalScrollBy = window.scrollBy;
  const originalScrollTo = window.scrollTo;
  window.scrollBy = ((x: number | ScrollToOptions, y?: number) => {
    const top = typeof x === "number" ? y : x.top;
    if (top !== undefined) scrollTo(window.scrollY + top);
  }) as typeof window.scrollBy;
  window.scrollTo = ((x: number | ScrollToOptions, y?: number) => {
    const top = typeof x === "number" ? y : x.top;
    if (top !== undefined) scrollTo(top);
  }) as typeof window.scrollTo;
  return {
    restore: () => {
      rect.mockRestore();
      point.mockRestore();
      if (offsetHeight === undefined) {
        Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
      } else {
        Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
      }
      window.scrollBy = originalScrollBy;
      window.scrollTo = originalScrollTo;
      Reflect.deleteProperty(window, "scrollY");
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
    act(() => scrollTo(300));
    const reading = document.querySelectorAll<HTMLElement>("[data-event-seq]")[8];
    const seq = reading?.getAttribute("data-event-seq");
    const before = reading?.getBoundingClientRect().top;

    act(() => {
      prependEventToLog(queryClient, message(13));
    });
    await waitFor(() => expect(document.querySelectorAll("[data-event-seq]")).toHaveLength(13));

    await waitFor(() => expect(window.scrollY).toBe(300 + ROW_STEP));
    expect(document.querySelector(`[data-event-seq="${seq}"]`)?.getBoundingClientRect().top).toBe(
      before
    );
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
    fail: (error?: Error) => Promise<void>;
    land: (...rows: readonly DispatchEvent[]) => Promise<void>;
    pinOf: (seq: number) => HTMLElement | null;
    user: UserEvent;
  }) => Promise<void>,
  startedBy: "press" | "press without a connection" | "scroll" = "press"
): Promise<void> {
  const user = userEvent.setup();
  const older = Promise.withResolvers<DispatchEvent[]>();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : older.promise
  );
  let drawEnd = startedBy === "scroll";
  const layout = installRowLayout(() => drawEnd);
  setScrollY(LIST_TOP + (firstPage.length - 4) * ROW_STEP);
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
    const pinOf = (seq: number) =>
      document.querySelector<HTMLElement>(`[data-event-seq="${seq}"] button[aria-label="Pin"]`);
    if (startedBy !== "scroll") {
      const loadOlder = await screen.findByRole("button", { name: "Load older" });
      if (startedBy === "press") {
        act(() => loadOlder.focus());
        await user.keyboard("{Enter}");
      } else {
        await pressWithoutConnection(user, loadOlder, "Load older");
      }
      await waitFor(() => expect(loadOlder).toHaveTextContent("Loading…"));
      expect(loadOlder).toHaveFocus();
      drawEnd = true;
      await waitFor(() => expect(pinOf(1)).not.toBeNull());
    } else {
      const loading = await screen.findByRole("button", { name: "Loading…" });
      act(() => pinOf(1)?.focus());
      await user.tab();
      expect(loading).toHaveFocus();
    }
    await use({
      fail: (error = new Error("offline")) => act(async () => older.reject(error)),
      land: (...rows) => act(async () => older.resolve([...rows])),
      pinOf,
      user,
    });
  } finally {
    older.resolve([]);
    view.unmount();
    layout.restore();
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
    expect(pinOf(1)).toHaveFocus();
  });
});

for (const pressed of [false, true]) {
  test(`the last older page hands the focus to its first row from a control ${pressed ? "pressed" : "reached"} while the page was read`, async () => {
    await withOlderRead(async ({ land, pinOf, user }) => {
      if (pressed) await user.keyboard("{Enter}");
      await land(message(0), message(-1));
      await waitFor(() => expect(screen.queryByText("Loading…")).toBeNull());
      expect(pinOf(0)).toHaveFocus();
    }, "scroll");
  });
}

test("an empty last page hands the focus of an unpressed control to the last row", async () => {
  await withOlderRead(async ({ land, pinOf }) => {
    await land();
    await waitFor(() => expect(screen.queryByText("Loading…")).toBeNull());
    expect(pinOf(1)).toHaveFocus();
  }, "scroll");
});

test("the last older page hands the focus to the Activity section when its rows are out of sight", async () => {
  await withOlderRead(async ({ land }) => {
    act(() => scrollTo(0));
    await land(message(0));
    await waitFor(() => expect(screen.queryByText("Loading…")).toBeNull());
    expect(screen.getByRole("region", { name: "Activity" })).toHaveFocus();
  }, "scroll");
});

test("a page that the reader did not ask for leaves the focus where the reader moved it during the read", async () => {
  await withOlderRead(async ({ land, pinOf, user }) => {
    await user.tab({ shift: true });
    expect(pinOf(1)).toHaveFocus();
    await land(message(0));
    await waitFor(() => expect(pinOf(0)).not.toBeNull());
    expect(pinOf(1)).toHaveFocus();
  }, "scroll");
});

test("Load older retains its focus when the older read fails and the control becomes Retry", async () => {
  await withOlderRead(async ({ fail }) => {
    await fail();
    expect(await screen.findByText("Could not load older activity.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry" })).toHaveFocus();
  });
});

test("a page of older events that Dispatch refuses offers no Retry, and Load older hands its focus to the last row", async () => {
  await withOlderRead(async ({ fail, pinOf }) => {
    await fail(new ApiError(403, { code: "FORBIDDEN", error: "no" }));
    expect(await screen.findByText("Could not load older activity.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^(?:Load older|Retry)$/ })).toBeNull();
    expect(pinOf(1)).toHaveFocus();
  });
});

test("Load older pressed without a connection hands the focus to the first row it adds", async () => {
  await withOlderRead(async ({ land, pinOf }) => {
    await land(message(0), message(-1));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Load older" })).toBeNull());
    await afterFrameAndTasks();
    expect(pinOf(0)).toHaveFocus();
  }, "press without a connection");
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

test("a page of older events that fails keeps the events drawn and offers Retry beside them", async () => {
  const user = userEvent.setup();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  let older = Promise.reject<DispatchEvent[]>(new Error("the log is down"));
  older.catch(() => undefined);
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : older
  );
  const olderReads = () =>
    getIssueEvents.mock.calls.filter(([, options]) => options?.before !== undefined).length;
  const layout = installRowLayout();
  const queryClient = newQueryClient();
  const view = renderTab({}, queryClient);

  try {
    const list = await screen.findByRole("list", { name: "Issue activity" });
    await waitFor(() => expect(list.querySelector("[data-event-seq]")).not.toBeNull());
    act(() => scrollTo(LIST_TOP + firstPage.length * ROW_STEP));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load older activity.");
    expect(screen.queryByText("Could not load the activity.")).toBeNull();
    expect(within(list).getAllByText("sent a message").length).toBeGreaterThan(0);
    expect(olderReads()).toBe(1);

    const placeOfOldest = () =>
      list.querySelector('[data-event-seq="1"]')?.getAttribute("aria-posinset") ?? null;
    const placeBefore = Number(placeOfOldest());
    act(() => {
      prependEventToLog(queryClient, message(201));
    });
    await waitFor(() => expect(Number(placeOfOldest())).toBe(placeBefore + 1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(olderReads(), "a live event asked for the refused page again without Retry").toBe(1);

    act(() => {
      queryClient.setQueryData(["events", "CORE-1"], {
        pageParams: [null],
        pages: [Array.from({ length: 200 }, (_, index) => message(202 - index))],
      });
    });
    await waitFor(() => expect(list.querySelector('[data-event-seq="2"]')).toBeNull());
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(olderReads(), "a refreshed first page asked for older events again without Retry").toBe(
      1
    );
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load older activity.");

    older = Promise.resolve([message(0)]);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(list.querySelector('[data-event-seq="0"]')).not.toBeNull());
    expect(olderReads()).toBe(2);
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
    layout.restore();
    getIssueEvents.mockRestore();
  }
});

test("a Retry that fails is not sent again without a second press, after a refreshed first page moved the cursor", async () => {
  const user = userEvent.setup();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    if (options?.before === undefined) return firstPage;
    throw new Error("the log is down");
  });
  const olderReads = () =>
    getIssueEvents.mock.calls
      .map(([, options]) => options?.before)
      .filter((before) => before !== undefined);
  const layout = installRowLayout();
  const queryClient = newQueryClient();
  const view = renderTab({}, queryClient);

  try {
    const list = await screen.findByRole("list", { name: "Issue activity" });
    await waitFor(() => expect(list.querySelector("[data-event-seq]")).not.toBeNull());
    act(() => scrollTo(LIST_TOP + firstPage.length * ROW_STEP));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load older activity.");
    expect(olderReads()).toEqual([1]);

    act(() => {
      queryClient.setQueryData(["events", "CORE-1"], {
        pageParams: [null],
        pages: [Array.from({ length: 200 }, (_, index) => message(202 - index))],
      });
    });
    await waitFor(() => expect(list.querySelector('[data-event-seq="2"]')).toBeNull());
    await afterFrameAndTasks();
    expect(olderReads(), "a refreshed first page asked for older events without Retry").toEqual([
      1,
    ]);

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(olderReads()).toEqual([1, 3]));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load older activity.");
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(olderReads(), "a failed Retry was sent again without a second press").toEqual([1, 3]);
  } finally {
    view.unmount();
    layout.restore();
    getIssueEvents.mockRestore();
  }
});

test("Load older fetches no page but the one the window asked for, while the drawn list lags the cache", async () => {
  const user = userEvent.setup();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : [message(0)]
  );
  const olderReads = () =>
    getIssueEvents.mock.calls
      .map(([, options]) => options?.before)
      .filter((before) => before !== undefined);
  const queryClient = newQueryClient();
  const view = renderTab({}, queryClient);
  const held: (() => void)[] = [];

  try {
    await screen.findByRole("button", { name: "Load older" });
    notifyManager.setScheduler((callback) => {
      held.push(callback);
    });
    act(() => {
      queryClient.setQueryData(["events", "CORE-1"], {
        pageParams: [null],
        pages: [Array.from({ length: 200 }, (_, index) => message(202 - index))],
      });
    });
    await user.click(screen.getByRole("button", { name: "Load older" }));
    await afterFrameAndTasks();
    expect(olderReads(), "a page the window did not ask for was fetched").toEqual([]);
  } finally {
    notifyManager.setScheduler((callback) => setTimeout(callback, 0));
    act(() => {
      for (const callback of held.splice(0)) callback();
    });
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("the older page that a background refresh brings to the end on the screen is read in the background, and the one that a person scrolls to is the person's", async () => {
  const messages = (newest: number, count: number) =>
    Array.from({ length: count }, (_, index) => message(newest - index));
  const older: [number, string][] = [];
  let firstPage = messages(400, 199);
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    const before = options?.before;
    if (before === undefined) return firstPage;
    older.push([before, readContext().purpose]);
    return messages(before - 1, before === 202 ? 200 : 1);
  });
  const layout = installRowLayout();
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderTab({}, queryClient);

  try {
    const list = await screen.findByRole("list", { name: "Issue activity" });
    const drawn = (seq: number) => list.querySelector(`[data-event-seq="${seq}"]`);
    await waitFor(() => expect(list.querySelector("[data-event-seq]")).not.toBeNull());
    act(() => scrollTo(LIST_TOP + firstPage.length * ROW_STEP));
    await waitFor(() => expect(drawn(202)).not.toBeNull());
    await afterFrameAndTasks();
    expect(older).toEqual([]);

    firstPage = messages(401, 200);
    await act(() =>
      readingAs(backgroundRead(), () =>
        queryClient.refetchQueries({ queryKey: ["events", "CORE-1"] })
      )
    );
    await waitFor(() => expect(drawn(201)).not.toBeNull());
    await afterFrameAndTasks();
    expect(older).toEqual([[202, "background"]]);

    act(() => scrollTo(LIST_TOP + 400 * ROW_STEP));
    await waitFor(() => expect(older).toHaveLength(2));
    expect(older[1]).toEqual([2, "interactive"]);
  } finally {
    view.unmount();
    layout.restore();
    queryClient.clear();
    getIssueEvents.mockRestore();
  }
});

for (const { goOn, name, newest } of [
  {
    goOn: () => scrollTo(LIST_TOP + 200 * ROW_STEP),
    name: "reaches the end of the log",
    newest: 401,
  },
  {
    goOn: () => {
      fireEvent.click(screen.getByRole("button", { name: "Load older" }));
    },
    name: "presses Load older",
    newest: 400,
  },
]) {
  test(`a person who ${name} during its refresh ends the refresh's wait for the budget, and reads the older page`, async () => {
    const reads: [before: number | undefined, purpose: string][] = [];
    const pageFrom = (first: number) =>
      Array.from({ length: 200 }, (_, index) => message(first - index));
    let firstPage = pageFrom(400);
    const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(
      async (_key, options) => {
        const before = options?.before;
        const context = readContext();
        await waitForStart(context);
        reads.push([before, context.purpose]);
        return before === undefined ? firstPage : [message(before - 1)];
      }
    );
    const layout = installRowLayout();
    const queryClient = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const view = renderTab({}, queryClient);

    try {
      const list = await screen.findByRole("list", { name: "Issue activity" });
      await waitFor(() => expect(list.querySelector("[data-event-seq]")).not.toBeNull());
      reads.splice(0);
      firstPage = pageFrom(newest);
      limitBackgroundReads({
        claim: (_costs, signal) => {
          const { promise, reject } = Promise.withResolvers<number>();
          signal?.addEventListener("abort", () => reject(signal.reason));
          return promise;
        },
      });
      await act(async () => {
        void readingAs(backgroundRead(), () =>
          queryClient.refetchQueries({ queryKey: ["events", "CORE-1"] })
        );
        await afterFrameAndTasks();
      });
      expect(reads).toEqual([]);

      act(goOn);
      await waitFor(() =>
        expect(reads).toEqual([
          [undefined, "interactive"],
          [newest - 199, "interactive"],
        ])
      );
    } finally {
      limitBackgroundReads(undefined);
      view.unmount();
      layout.restore();
      queryClient.clear();
      getIssueEvents.mockRestore();
    }
  });
}

function deferred<Value>(): {
  readonly promise: Promise<Value>;
  readonly resolve: (value: Value) => void;
} {
  let resolve: (value: Value) => void = () => undefined;
  const promise = new Promise<Value>((settle) => {
    resolve = settle;
  });
  return { promise, resolve };
}

function holdNotifications(): { readonly release: () => void } {
  const held: (() => void)[] = [];
  notifyManager.setScheduler((callback) => {
    held.push(callback);
  });
  return {
    release: () => {
      notifyManager.setScheduler((callback) => setTimeout(callback, 0));
      act(() => {
        for (const callback of held.splice(0)) callback();
      });
    },
  };
}

test("Load older waits for a background refetch the list has not drawn yet, then reads the older page once", async () => {
  const user = userEvent.setup();
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const refetch = deferred<DispatchEvent[]>();
  let headReads = 0;
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    if (options?.before !== undefined) return [message(0)];
    headReads += 1;
    return headReads === 1 ? firstPage : refetch.promise;
  });
  const olderReads = () =>
    getIssueEvents.mock.calls
      .map(([, options]) => options?.before)
      .filter((before) => before !== undefined);
  const queryClient = newQueryClient();
  const view = renderTab({}, queryClient);
  let notifications: { readonly release: () => void } | undefined;

  try {
    await screen.findByRole("button", { name: "Load older" });
    notifications = holdNotifications();
    void queryClient.refetchQueries({ queryKey: ["events", "CORE-1"] });
    await afterFrameAndTasks();
    await user.click(screen.getByRole("button", { name: "Load older" }));
    await afterFrameAndTasks();
    expect(olderReads(), "Load older read while the refetch was still fetching").toEqual([]);

    refetch.resolve(firstPage);
    await waitFor(() => expect(olderReads()).toEqual([1]));
    notifications.release();
    notifications = undefined;
    await afterFrameAndTasks();
    expect(olderReads()).toEqual([1]);
  } finally {
    notifications?.release();
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("a refetch that settles back at the drawn cursor reads the older page, after the cache had run ahead of the list", async () => {
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : [message(0)]
  );
  const olderReads = () =>
    getIssueEvents.mock.calls
      .map(([, options]) => options?.before)
      .filter((before) => before !== undefined);
  const layout = installRowLayout();
  const queryClient = newQueryClient();
  const view = renderTab({}, queryClient);
  let notifications: { readonly release: () => void } | undefined;

  try {
    const list = await screen.findByRole("list", { name: "Issue activity" });
    await waitFor(() => expect(list.querySelector("[data-event-seq]")).not.toBeNull());
    notifications = holdNotifications();
    act(() => {
      queryClient.setQueryData(["events", "CORE-1"], {
        pageParams: [null],
        pages: [Array.from({ length: 200 }, (_, index) => message(202 - index))],
      });
    });
    act(() => scrollTo(LIST_TOP + firstPage.length * ROW_STEP));
    await afterFrameAndTasks();
    await afterFrameAndTasks();

    await act(() => queryClient.refetchQueries({ queryKey: ["events", "CORE-1"] }));
    await waitFor(() =>
      expect(olderReads(), "no older read after the refetch settled at the drawn cursor").toEqual([
        1,
      ])
    );
    notifications.release();
    notifications = undefined;
    await afterFrameAndTasks();
    expect(olderReads()).toEqual([1]);
  } finally {
    notifications?.release();
    view.unmount();
    layout.restore();
    getIssueEvents.mockRestore();
  }
});

test("a Load older pressed in the same task a background refetch starts reads nothing until the refetch settles", async () => {
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const refetch = deferred<DispatchEvent[]>();
  let headReads = 0;
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    if (options?.before !== undefined) return [message(0)];
    headReads += 1;
    return headReads === 1 ? firstPage : refetch.promise;
  });
  const olderReads = () =>
    getIssueEvents.mock.calls
      .map(([, options]) => options?.before)
      .filter((before) => before !== undefined);
  const queryClient = newQueryClient();
  const view = renderTab({}, queryClient);

  try {
    const button = await screen.findByRole("button", { name: "Load older" });
    act(() => {
      void queryClient.refetchQueries({ queryKey: ["events", "CORE-1"] });
      fireEvent.click(button);
    });
    await afterFrameAndTasks();
    expect(olderReads(), "Load older read while the refetch was still fetching").toEqual([]);

    await act(async () => refetch.resolve(firstPage));
    await waitFor(() => expect(olderReads()).toEqual([1]));
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

const pagesEndingAt = (oldest: number) => ({
  pageParams: [null],
  pages: [Array.from({ length: 200 }, (_, index) => message(oldest + 199 - index))],
});

test("a Load older pressed while the cache has run ahead of the drawn list is dropped, and reads nothing when the cache returns", async () => {
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : [message(0)]
  );
  const olderReads = () =>
    getIssueEvents.mock.calls
      .map(([, options]) => options?.before)
      .filter((before) => before !== undefined);
  const queryClient = newQueryClient();
  const view = renderTab({}, queryClient);
  let notifications: { readonly release: () => void } | undefined;

  try {
    const button = await screen.findByRole("button", { name: "Load older" });
    notifications = holdNotifications();
    act(() => {
      queryClient.setQueryData(["events", "CORE-1"], pagesEndingAt(3));
      fireEvent.click(button);
      queryClient.setQueryData(["events", "CORE-1"], pagesEndingAt(1));
    });
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(olderReads(), "a press made against a list behind its cache read a page later").toEqual(
      []
    );
  } finally {
    notifications?.release();
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("a Load older pressed when the drawn list and the cache are both back at its cursor reads that page at once", async () => {
  const firstPage = Array.from({ length: 200 }, (_, index) => message(200 - index));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : [message(0)]
  );
  const olderReads = () =>
    getIssueEvents.mock.calls
      .map(([, options]) => options?.before)
      .filter((before) => before !== undefined);
  const queryClient = newQueryClient();
  const view = renderTab({}, queryClient);
  let notifications: { readonly release: () => void } | undefined;

  try {
    const button = await screen.findByRole("button", { name: "Load older" });
    notifications = holdNotifications();
    act(() => {
      queryClient.setQueryData(["events", "CORE-1"], pagesEndingAt(3));
    });
    await afterFrameAndTasks();
    act(() => {
      queryClient.setQueryData(["events", "CORE-1"], pagesEndingAt(1));
      fireEvent.click(button);
    });
    await waitFor(() =>
      expect(olderReads(), "a press made when the list and the cache agree was dropped").toEqual([
        1,
      ])
    );
  } finally {
    notifications?.release();
    view.unmount();
    getIssueEvents.mockRestore();
  }
});
