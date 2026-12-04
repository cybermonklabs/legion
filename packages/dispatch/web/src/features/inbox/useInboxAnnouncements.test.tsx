import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import type { EventPages } from "../../api/event-feed";
import type { AskRead, DispatchEvent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import type { InboxGroup } from "./grouping";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import {
  mockIssueReads,
  movableReadingPaneWidth,
  renderInbox,
  rowIds,
  shortRow,
} from "./inbox-page-fixture";
import { type InboxListRow, rowId } from "./list-row";
import {
  INBOX_ARRIVAL_DEBOUNCE_MS,
  INBOX_ARRIVAL_MAX_WAIT_MS,
  useInboxAnnouncements,
} from "./useInboxAnnouncements";

installInboxApiMocks();

function ask(id: string) {
  return { ask: issueAsk({ id }), kind: "ask" } as const;
}

const a = ask("ask-a");
const b = ask("ask-b");
const c = ask("ask-c");
const d = ask("ask-d");
const reply: InboxListRow = { kind: "thread", thread: replyRow("reply-1") };

function read(...rows: InboxListRow[]): InboxGroup[] {
  return [{ key: "human", label: "Waiting on you", rows }];
}

function moved(row: InboxListRow, ...others: InboxListRow[]): InboxGroup[] {
  return [...read(...others), { key: "agent", label: "Waiting on agents", rows: [row] }];
}

function terminal(record: typeof a, state: "answered" | "resolved"): AskRead {
  const { ask } = record;
  return {
    ...ask.thread,
    ask:
      state === "answered"
        ? {
            ...ask,
            answer: { at: "2026-11-11T00:00:00Z", selected: [], text: "Yes.", user: "alice" },
            state,
          }
        : {
            ...ask,
            resolution: {
              actor: ask.author,
              at: "2026-11-11T00:00:00Z",
              kind: "resolved",
              reason: "No answer needed.",
            },
            state,
          },
  };
}

interface View {
  bands: InboxGroup[];
  filterSignature: string;
  focused?: string;
  inboxDefaultPick?: boolean;
  selectedId?: string;
  stillInInbox?: string;
  ownMove?: string;
}

function Regions(view: View) {
  const rows = view.bands.flatMap((band) => band.rows);
  const listed = new Map(rows.map((row) => [rowId(row), row]));
  const { arrivals, held, clearHeld } = useInboxAnnouncements({
    bands: view.bands,
    drawnIds: new Set(listed.keys()),
    filterSignature: view.filterSignature,
    focusedId: () => view.focused,
    inInbox: (id) => listed.has(id) || view.stillInInbox === id,
    leftByReader: (id) => view.ownMove === id,
    listed,
    openedId: view.inboxDefaultPick ? undefined : view.selectedId,
    rowsReady: true,
  });
  return (
    <>
      <p data-inbox-row-left="" role="status">
        {held?.text}
      </p>
      <p data-inbox-arrivals="" role="status">
        {arrivals?.text}
      </p>
      <button type="button" onClick={clearHeld}>
        Open row C
      </button>
    </>
  );
}

function rig(initial: Partial<View> = {}) {
  const client = new QueryClient();
  let state: View = {
    bands: read(a, b),
    filterSignature: "default",
    selectedId: a.ask.id,
    ...initial,
  };
  const tree = () => (
    <QueryClientProvider client={client}>
      <Regions {...state} />
    </QueryClientProvider>
  );
  const view = render(tree());
  return {
    client,
    change(next: Partial<View>) {
      state = { ...state, ...next };
      view.rerender(tree());
    },
    unmount: view.unmount,
  };
}

function notices(held = "", arrivals = "") {
  expect(document.querySelector("[data-inbox-row-left]")?.textContent).toBe(held);
  expect(document.querySelector("[data-inbox-arrivals]")?.textContent).toBe(arrivals);
}

test("1: an automatic column pick is not a subject for arrivals or departures", async () => {
  await onFakeClock(async () => {
    const view = rig({ inboxDefaultPick: true });
    const getAsk = spyOn(api, "getAsk");
    try {
      view.change({ bands: read(c, d, a, b) });
      await tick(INBOX_ARRIVAL_DEBOUNCE_MS);
      view.change({ bands: read(c, d, b), selectedId: b.ask.id });
      notices();
      expect(getAsk).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      getAsk.mockRestore();
    }
  });
});

test("2: a new ask below the open row is not an arrival above it", async () => {
  await onFakeClock(async () => {
    const view = rig();
    try {
      view.change({ bands: read(a, c, b) });
      await tick(INBOX_ARRIVAL_DEBOUNCE_MS);
      notices();
    } finally {
      view.unmount();
    }
  });
});

test("3: an existing ask from below does not become an arrival as it moves above", async () => {
  await onFakeClock(async () => {
    const view = rig();
    try {
      view.change({ bands: read(b, a) });
      await tick(INBOX_ARRIVAL_DEBOUNCE_MS);
      notices();
    } finally {
      view.unmount();
    }
  });
});

test("4: two asks within the wait speak once, after the last arrival settles", async () => {
  await onFakeClock(async () => {
    const view = rig();
    try {
      view.change({ bands: read(c, a, b) });
      await tick(400);
      notices();
      view.change({ bands: read(c, d, a, b) });
      await tick(INBOX_ARRIVAL_DEBOUNCE_MS - 200);
      notices();
      await tick(200);
      notices("", "2 new asks above.");
    } finally {
      view.unmount();
    }
  });
});

test("5: an ask and a thread speak as items", async () => {
  await onFakeClock(async () => {
    const view = rig();
    try {
      view.change({ bands: read(c, reply, a, b) });
      await tick(INBOX_ARRIVAL_DEBOUNCE_MS);
      notices("", "2 new items above.");
    } finally {
      view.unmount();
    }
  });
});

test("6: an unrelated ask leaves above the open row without an announcement", async () => {
  await onFakeClock(async () => {
    const view = rig({ bands: read(b, a) });
    const getAsk = spyOn(api, "getAsk");
    try {
      view.client.setQueryData(["ask-thread", b.ask.id], terminal(b, "answered"));
      view.change({ bands: read(a) });
      await tick(INBOX_ARRIVAL_DEBOUNCE_MS);
      notices();
      expect(getAsk).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      getAsk.mockRestore();
    }
  });
});

test("7: clearing a filter, unfolding a band, or showing more does not count revealed asks", async () => {
  await onFakeClock(async () => {
    const view = rig();
    try {
      for (const filterSignature of ["filter cleared", "band unfolded", "more rows"]) {
        view.change({ bands: read(a), filterSignature: `before ${filterSignature}` });
        view.change({ bands: read(b, c, d, a), filterSignature });
        await tick(INBOX_ARRIVAL_DEBOUNCE_MS);
        notices();
      }
    } finally {
      view.unmount();
    }
  });
});

test("8: a logical band change speaks immediately even if the held row is still drawn in its old band", async () => {
  await warmMarkdownRenderer();
  const width = movableReadingPaneWidth(1440);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([a.ask, b.ask]);
  const getAsk = mockAskReads([a.ask, b.ask]);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox(`/?item=${a.ask.id}&group=waiting-on`);
  try {
    await screen.findByTestId("inbox-pane");
    const row = shortRow(a.ask.id);
    act(() => row.focus());
    expect(row.closest("[data-inbox-section]")?.getAttribute("data-inbox-section")).toBe("human");
    notices();

    const note = {
      author: { id: "session-1", kind: "session" } as const,
      created_at: "2026-11-11T00:00:00Z",
    };
    getInbox.mockResolvedValue([{ ...a.ask, last_reply: note, waiting_on: "agent" }, b.ask]);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(row).toHaveFocus();
    expect(row.closest("[data-inbox-section]")?.getAttribute("data-inbox-section")).toBe("human");
    notices("This item moved to Waiting on agents.");
  } finally {
    unmount();
    width.restore();
    getInbox.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
  }
});

test("9: the reader's own snooze does not announce a band move or leave", () => {
  const view = rig();
  try {
    view.change({ bands: moved(a, b), ownMove: a.ask.id });
    notices();
    view.change({ bands: read(b) });
    notices();
  } finally {
    view.unmount();
  }
});

test("10: an answer by the same login in another tab speaks as answered elsewhere", () => {
  const view = rig();
  const getAsk = spyOn(api, "getAsk");
  try {
    const events: EventPages = {
      pageParams: [undefined],
      pages: [
        [
          {
            actor: { id: "alice", kind: "user" },
            created_at: "2026-11-11T00:00:00Z",
            id: 2,
            issue_key: a.ask.issue_key,
            notify: false,
            payload: { id: a.ask.id },
            seq: 2,
            type: "ask.answered",
          } as DispatchEvent,
        ],
      ],
    };
    view.client.setQueryData(["events", a.ask.issue_key], events);
    view.change({ bands: read(b) });
    notices("This ask was answered elsewhere.");
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("11: a resolved ask leaves without an answered-elsewhere announcement", () => {
  const view = rig();
  const getAsk = spyOn(api, "getAsk");
  try {
    view.client.setQueryData(["ask-thread", a.ask.id], terminal(a, "resolved"));
    view.change({ bands: read(b) });
    notices("This item left your Inbox.");
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("12: one failed fallback read says the item left", async () => {
  const view = rig();
  const getAsk = spyOn(api, "getAsk").mockRejectedValue(new Error("The ask could not be read"));
  try {
    await act(async () => view.change({ bands: read(b) }));
    view.change({ bands: read(b, c) });
    notices("This item left your Inbox.");
    expect(getAsk.mock.calls).toEqual([[a.ask.id]]);
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("13: an open ask outside only this filter has not left the Inbox", () => {
  const view = rig();
  const getAsk = spyOn(api, "getAsk");
  try {
    view.change({ bands: read(b), stillInInbox: a.ask.id });
    notices();
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("14: the opened ask is the subject even while a different row has keyboard focus", async () => {
  const view = rig({ focused: b.ask.id });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(terminal(a, "answered"));
  try {
    await act(async () => view.change({ bands: read(b) }));
    notices("This ask was answered elsewhere.");
    expect(getAsk.mock.calls).toEqual([[a.ask.id]]);
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("15: without an opened row, the focused row's band change speaks", () => {
  const view = rig({ focused: b.ask.id, selectedId: undefined });
  try {
    view.change({ bands: moved(b, a) });
    notices("This item moved to Waiting on agents.");
  } finally {
    view.unmount();
  }
});

test("16: a key, pointer press, or row open clears the held announcement", () => {
  const view = rig();
  try {
    for (const clear of [
      () => document.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab" })),
      () => document.dispatchEvent(new PointerEvent("pointerdown")),
      // A programmatic row open does not dispatch a pointer event.
      () => screen.getByRole("button", { name: "Open row C" }).click(),
    ]) {
      view.change({ bands: read(a, b, c) });
      view.change({ bands: moved(a, b, c) });
      notices("This item moved to Waiting on agents.");
      act(() => {
        clear();
      });
      notices();
    }
  } finally {
    view.unmount();
  }
});

test("17: below 1280 px resolving the opened ask returns to the list and says it left", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([a.ask, b.ask]);
  const getAsk = mockAskReads([a.ask, b.ask]);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual([a.ask.id, b.ask.id]));
    await user.click(shortRow(a.ask.id));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow(a.ask.id));
    notices();
    getInbox.mockResolvedValue([b.ask]);
    await act(async () => {
      queryClient.setQueryData(["ask-thread", a.ask.id], terminal(a, "resolved"));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(shortRow(b.ask.id)).toHaveFocus();
    notices("This item left your Inbox.");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("continuous arrivals speak once at the maximum wait", async () => {
  await onFakeClock(async () => {
    const view = rig();
    try {
      const added = [c];
      view.change({ bands: read(...added, a, b) });
      for (let i = 1; i <= 4; i += 1) {
        await tick(990);
        added.push(ask(`incoming-${i}`));
        view.change({ bands: read(...added, a, b) });
        notices();
      }
      await tick(INBOX_ARRIVAL_MAX_WAIT_MS - 4000);
      notices();
      await tick(40);
      notices("", "5 new asks above.");
    } finally {
      view.unmount();
    }
  });
});

test("a reader action clears a pending leave before its fallback read returns", async () => {
  const view = rig();
  const answer = Promise.withResolvers<AskRead>();
  const getAsk = spyOn(api, "getAsk").mockReturnValue(answer.promise);
  try {
    view.change({ bands: read(b) });
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab" }));
    });
    await act(async () => answer.resolve(terminal(a, "answered")));
    notices();
    expect(getAsk.mock.calls).toEqual([[a.ask.id]]);
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});
