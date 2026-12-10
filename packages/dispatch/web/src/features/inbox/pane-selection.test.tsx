/**
 * The reading column's own pick of a row against the row the reader picks, at 1440 px.
 * The one read lists the asks and the threads alike. In most tests its first answer lands the
 * asks with no thread, and the answer that adds the thread rows is the next read of it, held
 * until a row lands it (`holdOneRead`'s `nextRead`); in the tests of the column's first pick of
 * a thread row, the first answer itself is held, and lands the asks and the thread rows together.
 * The column holds the rows a read answers under the reader's hand until that hand leaves the
 * list (`useInboxThreadRows`, `motion-hold.ts`), and picks its first row by itself only where the
 * reader picked none, or on the browser's Back onto an entry that names no row.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import { meInboxThreads } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event cannot send bare travel, or a move with its settle timer held.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { answerInboxDismisses } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { meInboxKey, meInboxQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { useHistoryEntry } from "../../lib/page-address";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { replyRow } from "../threads/replies-fixture";
import { inboxEntryState } from "./entry-state";
import { Inbox } from "./Inbox";
import { answerOpenAsks, installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  address,
  type HeldOneRead,
  holdOneRead,
  inboxIssue,
  mockIssueReads,
  RouteProbe,
  renderInbox,
  rowIds,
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
  /** Has the one read answer `ask-a`, `ask-b` and `ask-c` from now on, and asks it again. */
  readonly addAskC: () => Promise<void>;
  /** Unmounts the page and puts back every answer it was mounted with. */
  readonly end: () => void;
  readonly land: (rows: readonly MyReplyRow[]) => Promise<void>;
  readonly refuse: (error: Error) => Promise<void>;
}

/** The Inbox page at 1440 px, on the last of `paths`: the one read's first answer lists its asks
 *  `ask-a` then `ask-b` and no thread, and each later answer waits for the row to land it. With
 *  `firstHeld`, the first answer waits for the row too, and lists the threads the row lands beside
 *  those asks. Under `?assignee=everyone` the page reads every other person's asks as well, from
 *  the read of the open asks (`one-read.ts`), which answers at once with the asks the one read
 *  lists: each of them waits on the reader, so the list draws them from the one read. */
function inboxAt(
  paths: readonly string[],
  { firstHeld = false }: { firstHeld?: boolean } = {}
): MountedInbox {
  const narrow = widenToReadingPane();
  const askA = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const askB = inboxIssue("ask-b", "CORE-2", "Which format?");
  const askC = inboxIssue("ask-c", "CORE-3", "Which release?");
  let asks = [askA, askB];
  let threads: readonly MyReplyRow[] = [];
  const getAsk = mockAskReads([askA, askB, askC]);
  const getIssue = mockIssueReads();
  const listComments = spyOn(api, "listComments").mockResolvedValue([]);
  const listOpenAsks = answerOpenAsks(() => asks);
  const oneRead = holdOneRead(firstHeld ? undefined : { asks });
  // With `firstHeld`, the page's first read, which the page asks for itself; else the next answer
  // is armed and asked for here.
  let armed: HeldOneRead | undefined = firstHeld ? oneRead.nextRead() : undefined;
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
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
  const answerNext = async (answer: (next: HeldOneRead) => Promise<void>): Promise<void> => {
    let next = armed;
    armed = undefined;
    let refetched = Promise.resolve();
    if (next === undefined) {
      const asked = oneRead.nextRead();
      next = asked;
      await act(async () => {
        refetched = queryClient.invalidateQueries({ queryKey: meInboxQuery().queryKey });
        await asked.requested;
      });
    }
    await answer(next);
    await act(() => refetched);
  };
  return {
    addAskC: async () => {
      asks = [askA, askB, askC];
      await answerNext((next) => next.land({ asks, threads }));
    },
    end: () => {
      view.unmount();
      narrow();
      oneRead.restore();
      listOpenAsks.mockRestore();
      listComments.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
    },
    land: async (rows) => {
      threads = rows;
      await answerNext((next) => next.land({ asks, threads: rows }));
    },
    refuse: (error) => answerNext(() => oneRead.refuse(error)),
  };
}

/** A short row's age: the one part of it that is neither its owner link nor a control, so a
 *  press there reaches the row itself (`e2e/inbox-pane.ts`'s `selectRow`). */
function ageOf(id: string): HTMLElement {
  const age = shortRow(id).querySelector<HTMLElement>("time");
  if (age === null) throw new Error(`${id} has no age to press`);
  return age;
}

/** The asks are drawn and the thread rows are not answered yet. The one read's first answer is a
 *  whole answer of the list, with no thread in it, so the column has picked its first row by
 *  itself. */
async function asksDrawnThreadsOut(): Promise<void> {
  await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
  await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
  expect(pickedBy()).toBe("column");
}

/** The one read's first answer is out. It lists the asks and the threads alike, so the list draws
 *  no row until it answers, and the column has picked none. */
async function firstReadOut(): Promise<void> {
  await waitFor(() => expect(api.getMeInboxPage).toHaveBeenCalledWith({ state: "inbox" }));
  expect(rowIds()).toEqual([]);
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
    expect(selectedIds()).toEqual(["ask-a"]);

    await user.click(ageOf("ask-b"));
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
  // The column's first pick is made once, on the read that lists every row: the one read's first
  // answer, which brings the thread rows with the asks.
  const inbox = inboxAt(["/?assignee=everyone"], { firstHeld: true });
  try {
    await firstReadOut();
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
  const inbox = inboxAt(["/", "/?assignee=everyone"], { firstHeld: true });
  try {
    const user = userEvent.setup();
    await firstReadOut();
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

test("a refused first thread read waits for pointer travel to settle", async () => {
  const inbox = inboxAt(["/?assignee=everyone"]);
  try {
    await asksDrawnThreadsOut();
    const settle = travelOverList(ageOf("ask-b"));
    await inbox.refuse(new ApiError(404, { code: "SOURCE_NOT_FOUND", error: "test refusal" }));
    expect(screen.queryByText("Could not load your replies.")).not.toBeInTheDocument();
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    settle();
    await screen.findByText("Could not load your replies.");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(pickedBy()).toBe("column");
  } finally {
    inbox.end();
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
    const getIssue = mockIssueReads();
    const listComments = spyOn(api, "listComments").mockResolvedValue([]);
    const threads = holdOneRead();
    const dismiss = answerInboxDismisses().mockResolvedValue({ dismissed: 1 });
    const { queryClient, unmount } = renderInbox("/?item=reply:c1");
    const cancel = spyOn(queryClient, "cancelQueries");
    try {
      await threads.land({ threads: [replyRow("c1"), replyRow("c2")] });
      await waitFor(() => expect(selectedIds()).toEqual(["reply:c1"]));
      const next = threads.nextRead();
      let refetched = Promise.resolve();
      await act(async () => {
        refetched = queryClient.invalidateQueries({ queryKey: meInboxQuery().queryKey });
        await next.requested;
      });
      const host = surface === "list row" ? shortRow("reply:c1") : screen.getByTestId("inbox-pane");
      const control = within(host).getByRole("button", { name: /^Dismiss: / });
      await user.pointer({ keys: "[MouseLeft>]", target: control });
      expect(control).toHaveFocus();
      expect(dismiss).not.toHaveBeenCalled();
      if (order === "before click") {
        await next.land({
          threads: [
            replyRow("c1"),
            replyRow("c2", { subject: "Adopted while the pointer is down." }),
          ],
        });
        await act(() => refetched);
        await within(shortRow("reply:c2")).findByText("Adopted while the pointer is down.");
        expect(dismiss).not.toHaveBeenCalled();
        expect(control).toHaveFocus();
      }
      // A completed click cancels the old read and starts a distinct read after its write.
      const afterWrite = threads.nextRead();
      await user.pointer({ keys: "[/MouseLeft]", target: control });
      await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
      // The write cancels every read of the one read (`cancelMeInbox`), the one out among them.
      expect(cancel).toHaveBeenCalledWith({ queryKey: meInboxKey });
      await act(async () => {
        await afterWrite.requested;
      });
      if (order === "after click") {
        await act(() => refetched);
        await next.land({ threads: [replyRow("c1"), replyRow("cancelled")] });
        expect(
          meInboxThreads(queryClient.getQueryData(meInboxQuery().queryKey)).map(
            (row) => row.thread_id
          )
        ).toEqual(["c2"]);
        await waitFor(() => expect(rowIds()).toEqual(["reply:c2"]));
        expect(rowIds()).not.toContain("reply:cancelled");
      }
      await afterWrite.land({
        threads: [replyRow("c2", { subject: "The post-write read was adopted." })],
      });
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
      listComments.mockRestore();
      getIssue.mockRestore();
      narrow();
    }
  });
}
