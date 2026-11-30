/**
 * The issue's read mark at the end of the new page's outline: the end
 * three-quarters on screen for a second writes the issue's head as read, once, and a mark already
 * at the head is written again by nothing; nor is the end on screen before the outline holds the
 * reads it draws the conversation from. The foot hands the mark the head and whether the outline
 * holds those reads, so the mark sends no read of the issue, of its events, nor of what the
 * outline reads. Those reads are the tree read, which every row of the outline comes from, and
 * the asks, the comments and the messages; the case of the tree read draws the foot itself
 * (`FootSlot`), which reads them as the outline reads them.
 */

import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { jump, realClock } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssueStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { issueAskThreadsQuery } from "../../api/queries";
import type { IssueDetails, UserIssueState, UserState } from "../../api/types";
import { parseIssuePath } from "../refs/routes";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { IssueReadMark } from "./IssueReadMark";
import { presetPath } from "./issue-address";
import { FootSlot } from "./slots/foot";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders, stubReads, treeOf } from "./slots/stage-fixtures";
import type { TreeAnswer } from "./tree-read/tree-read";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

afterEach(() => {
  cleanup();
});

/** CORE-1's head as the foot hands it to the mark, the issue read's `last_seq`: what a dwell on
 *  the end reads the issue through. */
const HEAD = 7;

function issueState(lastReadSeq: number): UserIssueState {
  return { dismissed: [], last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

/** Answers the reads the page and its outline make and the mark does not: the issue, its events,
 *  its asks, its comments and its messages. Each is answered, so one the mark sent would be named
 *  by `sent` and would not fail the case some other way. */
function answerPageReads() {
  const reads = [
    ["getIssue", spyOn(api, "getIssue").mockResolvedValue(issueDetails())],
    ["getIssueEvents", spyOn(api, "getIssueEvents").mockResolvedValue([])],
    ["listComments", spyOn(api, "listComments").mockResolvedValue([])],
    ["listIssueAskThreads", spyOn(api, "listIssueAskThreads").mockResolvedValue([])],
    ["listIssueAsks", spyOn(api, "listIssueAsks").mockResolvedValue([])],
    ["listIssueMessages", spyOn(api, "listIssueMessages").mockResolvedValue([])],
  ] as const;
  return {
    restore: () => {
      for (const [, read] of reads) read.mockRestore();
    },
    sent: () => reads.filter(([, read]) => read.mock.calls.length > 0).map(([name]) => name),
  };
}

/** A client as a case of the mark takes one: no read tried again, and signed in as alice, since
 *  the mark goes as the person reading. */
function signedInClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

/** Draws the mark for CORE-1 on a page of its own, signed in as alice, as the foot draws it: with
 *  the issue's head (`HEAD`) and whether the outline holds its reads (`outlineHeld`). `hold`
 *  draws it again with those reads held, as the foot does once the last of them answers. It hands
 *  back the mark's element; the reader's state is the one read the mark makes, and the test's to
 *  answer. */
function drawMark(outlineHeld = true) {
  const client = signedInClient();
  const page = (held: boolean) => (
    <QueryClientProvider client={client}>
      <IssueReadMark headSeq={HEAD} issueKey="CORE-1" outlineHeld={held} />
    </QueryClientProvider>
  );
  const view = render(page(outlineHeld));
  const mark = view.container.querySelector("[data-outline-end]");
  if (mark === null) throw new Error("expected the end of the outline");
  return { client, hold: () => view.rerender(page(true)), mark, view };
}

test("the end on screen for a second writes the mark once, and nothing when it is there", async () => {
  const viewport = installIntersectionObserver();
  let stored = 1;
  const getMyState = spyOn(api, "getMyState").mockImplementation(
    async (): Promise<UserState> => ({ "CORE-1": issueState(stored) })
  );
  const pageReads = answerPageReads();
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    // Under the head: the end on screen for a second reads the issue through it, as the reader.
    const unread = drawMark();
    await waitFor(() =>
      expect(unread.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(
        1
      )
    );
    await waitFor(() => expect(viewport.observed()).toContain(unread.mark));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, unread.mark, { height: 1 });
      expect(putIssueState.mock.calls).toEqual([["CORE-1", { last_read_seq: HEAD }, keyedAttempt]]);
      expect(putIssueState.mock.calls[0]?.[2]?.login).toBe("alice");
      expect(unread.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(
        HEAD
      );
      // Once: the end on screen again, and for longer, writes nothing more.
      await dwellOn(viewport, unread.mark, { height: 1 });
      await jump(2_000);
      expect(putIssueState).toHaveBeenCalledTimes(1);
    } finally {
      realClock();
    }
    unread.view.unmount();

    // At the head already: the same dwell writes nothing.
    stored = HEAD;
    const read = drawMark();
    await waitFor(() =>
      expect(read.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(
        HEAD
      )
    );
    await waitFor(() => expect(viewport.observed()).toContain(read.mark));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, read.mark, { height: 1 });
      await jump(2_000);
    } finally {
      realClock();
    }
    expect(putIssueState).toHaveBeenCalledTimes(1);
    // The mark's one read is the reader's state: the head and the outline's reads are handed to
    // it, so it sent no read of the issue, of its events, nor of its asks, comments or messages.
    expect(pageReads.sent()).toEqual([]);
  } finally {
    getMyState.mockRestore();
    pageReads.restore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});

// While a read of the outline's is out the outline draws none of the conversation, and the end
// under it on screen is no end the reader has read to, so it writes nothing however long it stays
// there; once the outline holds its reads, the same end on screen for a second writes the mark,
// once.
test("the end on screen writes nothing until the outline holds its reads, and then once", async () => {
  const viewport = installIntersectionObserver();
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": issueState(1) });
  const pageReads = answerPageReads();
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const page = drawMark(false);
    await waitFor(() =>
      expect(page.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(1)
    );
    jest.useFakeTimers();
    try {
      // The end on screen for two seconds while the outline is short of a read.
      await dwellOn(viewport, page.mark, { height: 1 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState).not.toHaveBeenCalled();

    page.hold();
    await waitFor(() => expect(viewport.observed()).toContain(page.mark));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, page.mark, { height: 1 });
      expect(putIssueState.mock.calls).toEqual([["CORE-1", { last_read_seq: HEAD }, keyedAttempt]]);
      await dwellOn(viewport, page.mark, { height: 1 });
      await jump(2_000);
    } finally {
      realClock();
    }
    expect(putIssueState).toHaveBeenCalledTimes(1);
    expect(pageReads.sent()).toEqual([]);
  } finally {
    getMyState.mockRestore();
    pageReads.restore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});

/** The foot as the page's root draws it (`IssueOutlinePage.tsx`), under the page's providers: the
 *  route read from the address the router holds. */
function AddressedFoot({ issue }: { readonly issue: IssueDetails }): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={issue} route={route}>
      <FootSlot issue={issue} route={route} />
    </ProvidersSlot>
  );
}

/** Draws the foot (`FootSlot`) for CORE-1 at its Conversation address, where it draws the mark,
 *  signed in as alice, under what the app provides above the page: the issue at its head
 *  (`HEAD`), and the outline's reads, which the foot reads itself (`useOutlineReads`) and the
 *  test answers. It hands back the mark's element. */
function drawFoot() {
  const client = signedInClient();
  const issue: IssueDetails = { ...issueDetails(), last_seq: HEAD };
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "conversation")]}>
      <AppProviders client={client}>
        <AddressedFoot issue={issue} />
      </AppProviders>
    </MemoryRouter>
  );
  const mark = view.container.querySelector("[data-outline-end]");
  if (mark === null) throw new Error("expected the end of the outline");
  return { client, mark };
}

/** Whether the asks, the comments and the messages each hold an answer in `client`, under the
 *  keys the outline reads them by. */
function conversationAnswered(client: QueryClient): boolean {
  return [
    issueAskThreadsQuery("CORE-1"),
    issueCommentsQuery("CORE-1"),
    issueMessagesQuery("CORE-1"),
  ].every((query) => client.getQueryData(query.queryKey) !== undefined);
}

// Every row of the outline comes from the tree read: while it is out the outline draws none,
// however the asks, the comments and the messages have answered, and the end under it on screen
// is no end the reader has read to, so it writes nothing however long it stays there. Once the
// tree read answers, the same end on screen for a second writes the mark, once.
test("the end at the foot writes nothing until the tree read has drawn the outline, and then once", async () => {
  const viewport = installIntersectionObserver();
  const reads = stubReads();
  const tree = Promise.withResolvers<TreeAnswer>();
  const treeRead = spyOn(api, "getIssueTree").mockReturnValue(tree.promise);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": issueState(1) });
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const page = drawFoot();
    await waitFor(() => {
      expect(page.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(
        1
      );
      expect(conversationAnswered(page.client)).toBe(true);
      expect(treeRead).toHaveBeenCalled();
    });
    jest.useFakeTimers();
    try {
      // The end on screen for two seconds while the tree read is out.
      await dwellOn(viewport, page.mark, { height: 1 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState).not.toHaveBeenCalled();

    await act(async () => {
      tree.resolve(treeOf([]));
    });
    await waitFor(() => expect(viewport.observed()).toContain(page.mark));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, page.mark, { height: 1 });
      expect(putIssueState.mock.calls).toEqual([["CORE-1", { last_read_seq: HEAD }, keyedAttempt]]);
      await dwellOn(viewport, page.mark, { height: 1 });
      await jump(2_000);
    } finally {
      realClock();
    }
    expect(putIssueState).toHaveBeenCalledTimes(1);
  } finally {
    getMyState.mockRestore();
    for (const read of reads) read.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});
