/**
 * The reading column's own pick of a row against the row the reader picks, at 1440 px: one row
 * for each line of the state table "Inbox selection" (INFRA-8090's plan, task `inbox-press`).
 * The thread read (`api.listMyReplies`) is held until a row lands it (`holdThreadsRead`), and the
 * column picks a row by itself only once every row the list will draw has arrived (`rowsReady`,
 * `pane-selection.ts`). It picks its first row only where the reader picked none, or on the
 * browser's Back onto an entry that names no row.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the pointer hold arms on a bare pointermove, and a press with the pointer at rest is a bare pointerdown with no move before it; user-event has no form for either.
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { useHistoryEntry } from "../../lib/page-address";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { replyRow } from "../threads/replies-fixture";
import { inboxEntryState } from "./entry-state";
import { Inbox } from "./Inbox";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  address,
  holdThreadsRead,
  inboxIssue,
  mockIssueReads,
  RouteProbe,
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
  /** Has the asks' read answer `ask-a`, `ask-b` and `ask-c` from now on, and asks it again. */
  readonly addAskC: () => Promise<void>;
  /** Unmounts the page and puts back every answer it was mounted with. */
  readonly end: () => void;
  /** Lands the page's thread read (`holdThreadsRead`) with `rows`. */
  readonly land: (rows: readonly MyReplyRow[]) => Promise<void>;
}

/** The Inbox page at 1440 px, on the last of `paths`: its asks `ask-a` then `ask-b` answer at
 *  once, and its thread read waits for the row to land it. */
function inboxAt(paths: readonly string[]): MountedInbox {
  const narrow = widenToReadingPane();
  const askA = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const askB = inboxIssue("ask-b", "CORE-2", "Which format?");
  const askC = inboxIssue("ask-c", "CORE-3", "Which release?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB, askC]);
  const getIssue = mockIssueReads();
  const listComments = spyOn(api, "listComments").mockResolvedValue([]);
  const threads = holdThreadsRead();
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
  return {
    addAskC: async () => {
      getInbox.mockResolvedValue([askA, askB, askC]);
      await act(() => queryClient.invalidateQueries({ queryKey: inboxQuery().queryKey }));
    },
    end: () => {
      view.unmount();
      narrow();
      threads.restore();
      listComments.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    },
    land: threads.land,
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
    // A pointer travels over the list as the thread read lands: the list keeps its rows as they
    // are until the pointer settles (`useMotionHold`), so the column has not picked yet.
    fireEvent.pointerMove(ageOf("ask-b"));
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
    await asksDrawnThreadsOut();
    const age = ageOf("ask-b");
    // Only the raw down, with no move before it: the pointer rests on the row as it presses.
    // user-event's click sends a move first, and its release with it.
    fireEvent.pointerDown(age);
    await inbox.land([replyRow("c1")]);
    // Under the press the column picks nothing and opens no pane where the reader's release will
    // land: in a browser that pane takes the release, and the click selects nothing. The list
    // keeps its rows as they were.
    expect(selectedIds()).toEqual([]);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    // Release the raw press; user-event would add another press.
    fireEvent.pointerUp(age);
    // Send this press's click in the release's task, before the hold's release timer can run.
    fireEvent.click(age);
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
