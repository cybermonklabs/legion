/**
 * The reading column's own pick of a row against the row the reader picks, at 1440 px.
 * The thread read (`api.listMyReplies`, answered inside the one Inbox read) is held until a row
 * lands it (`holdThreadsRead`), and the column picks a row by itself only once every row the list
 * will draw has arrived (`rowsReady`, `pane-selection.ts`). It picks its first row only where the
 * reader picked none, or on the browser's Back onto an entry that names no row. A cold load reads
 * the asks with the threads in one request, so the rows below whose asks are drawn while the first
 * thread read is out start from the asks an earlier read left (`seedAsksReadBefore`): a reader who
 * opened Done, which reads the asks and not the threads, and then the Inbox list.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event cannot send bare travel, a cancelled touch, or a move with its settle timer held.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { flushSync } from "react-dom";
import { MemoryRouter } from "react-router-dom";

import { answerInboxDismisses } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { inboxKey, inboxThreadsQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { useHistoryEntry } from "../../lib/page-address";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { replyRow } from "../threads/replies-fixture";
import { inboxEntryState } from "./entry-state";
import { Inbox } from "./Inbox";
import { installInboxApiMocks, mockAskReads, mockCommentThreadReads } from "./inbox-fixture";
import {
  address,
  holdThreadsRead,
  inboxIssue,
  mockIssueReads,
  RouteProbe,
  renderInbox,
  rowIds,
  seedAsksReadBefore,
  selectedIds,
  shortRow,
} from "./inbox-page-fixture";

// The column draws its question through the shared renderer, whose Markdown engine loads lazily,
// and the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

/** Whether the history entry the page is on says the column picked its row by itself. */
function DefaultPickProbe() {
  const { state } = useHistoryEntry();
  return (
    <output data-testid="default-pick">
      {inboxEntryState(state).inboxDefaultPick === true ? "column" : "reader"}
    </output>
  );
}

function pickedBy(): string | null {
  return screen.getByTestId("default-pick").textContent;
}

/** The width the Inbox shows its reading column from (`READING_PANE_QUERY`, 1280 px). happy-dom
 *  answers `matchMedia` from the window it is given, so the window is the whole fixture. */
function widenToReadingPane(): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 1440 });
  return () => window_.happyDOM.setViewport({ width: was });
}

/** The Inbox page a row reads, and what it holds of it. */
interface MountedInbox {
  /** Has the asks' read answer `ask-a`, `ask-b` and `ask-c` from now on, and asks it again. */
  readonly addAskC: () => Promise<void>;
  /** Unmounts the page and puts back every answer it was mounted with. */
  readonly end: () => void;
  readonly land: (rows: readonly MyReplyRow[]) => Promise<void>;
  readonly refuse: (error: Error) => Promise<void>;
  readonly nextRead: () => { requested: Promise<void> };
  readonly queryClient: QueryClient;
}

/** The Inbox page at 1440 px, on the last of `paths`: its asks `ask-a` then `ask-b` stand drawn
 *  from an earlier read (`seedAsksReadBefore`) and answer at once when read again, and its thread
 *  read waits for the row to land it. */
function inboxAt(paths: readonly string[]): MountedInbox {
  const narrow = widenToReadingPane();
  const askA = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const askB = inboxIssue("ask-b", "CORE-2", "Which format?");
  const askC = inboxIssue("ask-c", "CORE-3", "Which release?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB, askC]);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const threads = holdThreadsRead();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  seedAsksReadBefore(queryClient, [askA, askB]);
  const view = render(
    <MemoryRouter initialEntries={[...paths]} initialIndex={paths.length - 1}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <RouteProbe />
          <DefaultPickProbe />
          <Inbox />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    addAskC: async () => {
      getInbox.mockResolvedValue([askA, askB, askC]);
      // Every list of the asks the page has drawn: this one reads every open ask.
      await act(() => queryClient.invalidateQueries({ queryKey: inboxKey }));
    },
    end: () => {
      view.unmount();
      narrow();
      threads.restore();
      getComment.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    },
    land: threads.land,
    refuse: threads.refuse,
    nextRead: threads.nextRead,
    queryClient,
  };
}

/** A short row's age: the one part of it that is neither its owner link nor a control, so a
 *  press there reaches the row itself (`e2e/inbox-pane.ts`'s `selectRow`). */
function ageOf(id: string): HTMLElement {
  const age = shortRow(id).querySelector<HTMLElement>("time");
  if (age === null) throw new Error(`${id} has no age to press`);
  return age;
}

/** The asks are drawn and the thread read is out, so the column has picked no row. */
async function asksDrawnThreadsOut(): Promise<void> {
  await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
  expect(selectedIds()).toEqual([]);
  expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
}

/** Lands the thread read, and waits for the commit that draws its row: the column settles in
 *  that commit, its rows all there. */
async function landThreads(inbox: MountedInbox): Promise<void> {
  await inbox.land([replyRow("c1")]);
  await waitFor(() => expect(rowIds()).toContain("reply:c1"));
}

/** Holds only the motion timers armed by this move; reads and user-event keep their real clock.
 *  Running the saved callbacks lets the pointer settle without depending on runner speed. */
function travelOverList(target: HTMLElement): () => void {
  const realTimeout = window.setTimeout.bind(window);
  const settles: (() => void)[] = [];
  const timer = spyOn(window, "setTimeout").mockImplementation(((
    handler: TimerHandler,
    delay?: number,
    ...args: unknown[]
  ) => {
    if (delay !== 400) return realTimeout(handler, delay, ...args);
    if (typeof handler !== "function") throw new Error("the motion hold armed a string timer");
    settles.push(() => handler());
    return -settles.length;
  }) as typeof window.setTimeout);
  try {
    // Arm only the held settle timer; user-event's move would also send mouse transitions.
    fireEvent.pointerMove(target);
  } finally {
    timer.mockRestore();
  }
  expect(settles.length).toBeGreaterThan(0);
  return () =>
    act(() => {
      for (const settle of settles) settle();
    });
}

test("a row the reader clicks while the thread read is out stays selected once the read answers, and the column picks nothing", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    await user.click(ageOf("ask-b"));
    expect(selectedIds()).toEqual(["ask-b"]);

    await landThreads(inbox);
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(address()).toBe("/?item=ask-b&assignee=everyone");
    expect(pickedBy()).toBe("reader");
  } finally {
    inbox.end();
  }
});

test("a row the reader clicks while the pointer hold keeps the answered thread read back stays selected once the hold lets its rows go", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    travelOverList(ageOf("ask-b"));
    await inbox.land([replyRow("c1")]);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(selectedIds()).toEqual([]);

    await user.click(ageOf("ask-b"));
    await waitFor(() => expect(rowIds()).toContain("reply:c1"));
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(address()).toBe("/?item=ask-b&assignee=everyone");
    expect(pickedBy()).toBe("reader");
  } finally {
    inbox.end();
  }
});

test("a press made with the pointer at rest keeps the thread read that answers under it back until its click has run, and the column picks nothing", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    const age = ageOf("ask-b");
    // Split pointer actions let the answer land while this stationary press stays down.
    await user.pointer({ keys: "[MouseLeft>]", target: age });
    await inbox.land([replyRow("c1")]);
    // A default pane here would move the row out from under a real browser's release.
    expect(selectedIds()).toEqual([]);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    await user.pointer({ keys: "[/MouseLeft]", target: age });
    await waitFor(() => expect(rowIds()).toContain("reply:c1"));
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(address()).toBe("/?item=ask-b&assignee=everyone");
    expect(pickedBy()).toBe("reader");
  } finally {
    inbox.end();
  }
});

test("a row the reader picked, its address drawn, stays selected when the column settles on a later read", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    await landThreads(inbox);
    await user.click(ageOf("ask-b"));
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(address()).toBe("/?item=ask-b&assignee=everyone");

    // The asks' read answers again with one more row: the list changes, and the column settles
    // again against it.
    await inbox.addAskC();
    await waitFor(() => expect(rowIds()).toContain("ask-c"));
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(address()).toBe("/?item=ask-b&assignee=everyone");
    expect(pickedBy()).toBe("reader");
  } finally {
    inbox.end();
  }
});

test("with no click, the column picks its first row by itself once the thread read answers", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    await asksDrawnThreadsOut();
    await landThreads(inbox);
    expect(rowIds()).toEqual(["reply:c1", "ask-a", "ask-b"]);
    expect(selectedIds()).toEqual(["reply:c1"]);
    expect(address()).toBe("/?item=reply%3Ac1&assignee=everyone");
    expect(pickedBy()).toBe("column");
  } finally {
    inbox.end();
  }
});

test("Back onto an Inbox entry that names no row has the column pick its first row by itself, where the reader had picked another", async () => {
  const inbox = inboxAt(["/", "/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    await landThreads(inbox);
    expect(selectedIds()).toEqual(["reply:c1"]);
    await user.click(ageOf("ask-b"));
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(address()).toBe("/?item=ask-b&assignee=everyone");

    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(address()).toBe("/?item=reply%3Ac1"));
    expect(selectedIds()).toEqual(["reply:c1"]);
    expect(pickedBy()).toBe("column");
  } finally {
    inbox.end();
  }
});

test("a refused first thread read stays behind an at-rest press until its click", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    const age = ageOf("ask-b");
    await user.pointer({ keys: "[MouseLeft>]", target: age });
    await inbox.refuse(new ApiError(404, { code: "SOURCE_NOT_FOUND", error: "test refusal" }));
    expect(selectedIds()).toEqual([]);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(screen.queryByText("Could not load your replies.")).not.toBeInTheDocument();
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    await user.pointer({ keys: "[/MouseLeft]", target: age });
    await screen.findByText("Could not load your replies.");
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(pickedBy()).toBe("reader");
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
  } finally {
    inbox.end();
  }
});

test("a refused first thread read waits for pointer travel to settle", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    await asksDrawnThreadsOut();
    const settle = travelOverList(ageOf("ask-b"));
    await inbox.refuse(new ApiError(404, { code: "SOURCE_NOT_FOUND", error: "test refusal" }));
    expect(screen.queryByText("Could not load your replies.")).not.toBeInTheDocument();
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(selectedIds()).toEqual([]);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    settle();
    await screen.findByText("Could not load your replies.");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(pickedBy()).toBe("column");
  } finally {
    inbox.end();
  }
});

test("a press at rest after a refused first read holds the first rows through its click", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    await inbox.refuse(new ApiError(404, { code: "SOURCE_NOT_FOUND", error: "test refusal" }));
    await screen.findByText("Could not load your replies.");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const before = { rows: rowIds(), selected: selectedIds(), picked: pickedBy() };
    const age = ageOf("ask-b");
    await user.pointer({ keys: "[MouseLeft>]", target: age });
    const next = inbox.nextRead();
    let refetched = Promise.resolve();
    await act(async () => {
      refetched = inbox.queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey });
      await next.requested;
    });
    await inbox.land([replyRow("c1")]);
    await act(() => refetched);
    expect({ rows: rowIds(), selected: selectedIds(), picked: pickedBy() }).toEqual(before);
    expect(screen.getByText("Could not load your replies.")).toBeInTheDocument();

    await user.pointer({ keys: "[/MouseLeft]", target: age });
    await waitFor(() => expect(rowIds()).toContain("reply:c1"));
    expect(screen.queryByText("Could not load your replies.")).not.toBeInTheDocument();
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(pickedBy()).toBe("reader");
  } finally {
    inbox.end();
  }
});

test("an own Answer held before the first thread read keeps its hand-off until adoption", async () => {
  const narrow = widenToReadingPane();
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }],
  });
  const next = inboxIssue("ask-b", "CORE-2", "Which format?");
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce([first, next])
    .mockResolvedValue([next]);
  const getAsk = mockAskReads([first, next]);
  const getIssue = mockIssueReads();
  const response = Promise.withResolvers<typeof first>();
  const answerAsk = spyOn(api, "answerAsk").mockReturnValue(response.promise);
  const threads = holdThreadsRead();
  const { unmount } = renderInbox("/?assignee=everyone", { asksReadBefore: [first, next] });
  try {
    await asksDrawnThreadsOut();
    await user.click(ageOf("ask-a"));
    const card = within(await screen.findByTestId("ask-ask-a"));
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    const send = card.getByRole("button", { name: "Answer" });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    // A touch has no compatibility mousedown yet. Cancel it below without moving Send's focus;
    // user-event cannot express that interrupted press.
    fireEvent.pointerDown(ageOf("ask-b"), { button: 0, pointerType: "touch" });
    await act(async () => {
      response.resolve({
        ...first,
        answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
        state: "answered",
      });
      await response.promise;
    });
    await threads.land([]);
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(1));
    expect(address()).toBe("/?item=ask-a&assignee=everyone");
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(send).not.toBeDisabled();
    expect(send).toHaveFocus();
    expect(card.getByRole("button", { name: "Answer" })).toBe(send);

    // user-event has no pointercancel action; end this touch without compatibility mouse events.
    fireEvent.pointerCancel(document.body, { pointerType: "touch" });
    await screen.findByTestId("ask-ask-b");
    await waitFor(() => expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus());
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(rowIds()).toEqual(["ask-b"]);
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    threads.restore();
    answerAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    narrow();
  }
});

for (const [order, title] of [
  [
    "before click",
    "a Dismiss pointerdown at rest on cached rows adopts the refetch, and its click sends one write",
  ],
  [
    "after click",
    "a Dismiss click cancels a refetch still out and adopts the read after its write",
  ],
] as const) {
  test.each(["list row", "column head"] as const)(`${title} (%s)`, async (surface) => {
    const narrow = widenToReadingPane();
    const user = userEvent.setup();
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const getIssue = mockIssueReads();
    const getComment = mockCommentThreadReads([]);
    const threads = holdThreadsRead();
    const dismiss = answerInboxDismisses().mockResolvedValue({ dismissed: 1 });
    const { queryClient, unmount } = renderInbox("/?item=reply:c1");
    const cancel = spyOn(queryClient, "cancelQueries");
    try {
      await threads.land([replyRow("c1"), replyRow("c2")]);
      await waitFor(() => expect(selectedIds()).toEqual(["reply:c1"]));
      const next = threads.nextRead();
      let refetched = Promise.resolve();
      await act(async () => {
        refetched = queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey });
        await next.requested;
      });
      const host = surface === "list row" ? shortRow("reply:c1") : screen.getByTestId("inbox-pane");
      const control = within(host).getByRole("button", { name: /^Dismiss: / });
      await user.pointer({ keys: "[MouseLeft>]", target: control });
      expect(control).toHaveFocus();
      expect(dismiss).not.toHaveBeenCalled();
      if (order === "before click") {
        await next.land([
          replyRow("c1"),
          replyRow("c2", { subject: "Adopted while the pointer is down." }),
        ]);
        await act(() => refetched);
        await within(shortRow("reply:c2")).findByText("Adopted while the pointer is down.");
        expect(dismiss).not.toHaveBeenCalled();
        expect(control).toHaveFocus();
      }
      // A completed click cancels the old read and starts a distinct read after its write.
      const afterWrite = threads.nextRead();
      await user.pointer({ keys: "[/MouseLeft]", target: control });
      await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
      expect(cancel).toHaveBeenCalledWith({ queryKey: inboxThreadsQuery().queryKey });
      await act(async () => {
        await afterWrite.requested;
      });
      if (order === "after click") {
        await act(() => refetched);
        await next.land([replyRow("c1"), replyRow("cancelled")]);
        expect(
          queryClient.getQueryData(inboxThreadsQuery().queryKey)?.rows?.map((row) => row.thread_id)
        ).toEqual(["c2"]);
        await waitFor(() => expect(rowIds()).toEqual(["reply:c2"]));
        expect(rowIds()).not.toContain("reply:cancelled");
      }
      await afterWrite.land([replyRow("c2", { subject: "The post-write read was adopted." })]);
      await waitFor(() => expect(rowIds()).toEqual(["reply:c2"]));
      await within(shortRow("reply:c2")).findByText("The post-write read was adopted.");
      expect(selectedIds()).toEqual(["reply:c2"]);
      // The head has a focus hand-off; the list-row control has no such policy.
      if (surface === "column head") {
        await waitFor(() => expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus());
      }
      expect(dismiss).toHaveBeenCalledTimes(1);
    } finally {
      unmount();
      cancel.mockRestore();
      threads.restore();
      getComment.mockRestore();
      getIssue.mockRestore();
      getInbox.mockRestore();
      narrow();
    }
  });
}

/** The selection generation the column's result for `askId` is tagged under, read from the tags
 *  its owners build (`inbox-open:<generation>:<thread>:<part>`). */
function shownGeneration(askId: string): Promise<string> {
  return waitFor(() => {
    const tag = document
      .querySelector(`#inbox-pane [elementtiming*=":${askId}:"]`)
      ?.getAttribute("elementtiming");
    if (tag === null || tag === undefined) throw new Error(`the column holds no tag of ${askId}`);
    return tag.split(":")[1] ?? "";
  });
}

// A result selected again is a selection of its own: its owners build its words again under the
// new generation, so an open of it is timed by elements built for that open.
test("selecting A, then B, then A again draws each under a generation of its own", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    await user.click(ageOf("ask-a"));
    const first = await shownGeneration("ask-a");
    await user.click(ageOf("ask-b"));
    const second = await shownGeneration("ask-b");
    await user.click(ageOf("ask-a"));
    const third = await shownGeneration("ask-a");
    expect(new Set([first, second, third]).size).toBe(3);
  } finally {
    inbox.end();
  }
});

// The generation follows the selection, however it changes: no press of a row is needed.
test("a selection the address, Back and a key step change, with no press of a row, takes a new generation each time", async () => {
  const inbox = inboxAt(["/?item=ask-b&assignee=everyone", "/?item=ask-a&assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await inbox.land([]);
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const linked = await shownGeneration("ask-a");
    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    const back = await shownGeneration("ask-b");
    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const stepped = await shownGeneration("ask-a");
    expect(new Set([linked, back, stepped]).size).toBe(3);
  } finally {
    inbox.end();
  }
});

test("the column's own pick of its first row takes a new generation, and the next selection another", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    const user = userEvent.setup();
    await asksDrawnThreadsOut();
    await inbox.land([]);
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(pickedBy()).toBe("column");
    const picked = await shownGeneration("ask-a");
    // The column under no selection is in the first generation; its own pick is a change.
    expect(picked).not.toBe("0");
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(await shownGeneration("ask-b")).not.toBe(picked);
  } finally {
    inbox.end();
  }
});

/** The tagged holders the column draws for `askId`'s result. */
function holdersOf(askId: string): HTMLElement[] {
  return [...document.querySelectorAll<HTMLElement>(`#inbox-pane [elementtiming*=":${askId}:"]`)];
}

// A key moves the highlight at once and the column's pane only when its posted task runs
// (`PaneSelection.paneId`). The generation follows the pane, so the pane the key leaves keeps the
// holders it built, with their tags, and the pane it lands on draws under a new generation.
//
// Control: the generation minted on the selection (`id`) in place of `paneId` builds ask-a's
// holders again under a new tag at the key, and the row fails on the holders it left.
test("a key builds no tagged holder of the pane it leaves, and the pane it lands on draws under a new generation", async () => {
  const inbox = inboxAt(["/?item=ask-a&assignee=everyone"]);
  const savedScheduler = Object.getOwnPropertyDescriptor(window, "scheduler");
  const posted: (() => void)[] = [];
  Object.defineProperty(window, "scheduler", {
    configurable: true,
    value: {
      postTask: (run: () => void) => {
        posted.push(run);
        return Promise.resolve();
      },
    },
  });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await inbox.land([]);
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const left = await shownGeneration("ask-a");
    const holders = holdersOf("ask-a");
    const tags = holders.map((holder) => holder.getAttribute("elementtiming"));
    act(() => {
      flushSync(() => fireEvent.keyDown(document.body, { key: "j" }));
    });
    expect(selectedIds()).toEqual(["ask-b"]);
    await act(async () => {});
    const kept = holdersOf("ask-a");
    expect(kept.length).toBe(holders.length);
    expect(kept.every((holder, index) => holder === holders[index])).toBe(true);
    expect(kept.map((holder) => holder.getAttribute("elementtiming"))).toEqual(tags);
    expect(posted.length).toBeGreaterThan(0);
    act(() => {
      for (const run of posted.splice(0)) run();
    });
    expect(await shownGeneration("ask-b")).not.toBe(left);
  } finally {
    if (savedScheduler === undefined) {
      Reflect.deleteProperty(window, "scheduler");
    } else {
      Object.defineProperty(window, "scheduler", savedScheduler);
    }
    inbox.end();
  }
});
