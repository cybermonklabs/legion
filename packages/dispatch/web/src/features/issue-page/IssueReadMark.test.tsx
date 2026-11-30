/**
 * The issue's read mark at the end of the new page's outline: the end
 * three-quarters on screen for a second writes the issue's head as read, once, and a mark already
 * at the head is written again by nothing; nor is the end on screen before the outline holds the
 * reads it draws the conversation from.
 */

import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";

import { jump, realClock } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssueStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type { CommentWithTrees, UserIssueState, UserState } from "../../api/types";
import { IssueReadMark } from "./IssueReadMark";
import { VIEW_READS } from "./view-reads";

afterEach(() => {
  cleanup();
});

/** The issue's newest event with its marks alone (`fields=marks`, dispatch://INFRA-6679 K7a),
 *  which is what a dwell on the end reads the issue through. */
function headMark(seq: number) {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-11-16T00:00:00Z",
    id: seq,
    issue_key: "CORE-1",
    payload: {},
    seq,
    type: "issue.created",
  } as never;
}

function issueState(lastReadSeq: number): UserIssueState {
  return { dismissed: [], last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

/** The reads the outline draws the conversation from, under the keys Conversation reads them by
 *  (`VIEW_READS`), which the end waits on: the whole asks and comments, and the messages the
 *  outline draws (`messages?outline=true`). */
const CONVERSATION = VIEW_READS.conversation({ decisionsDocument: undefined, key: "CORE-1" });
const OUTLINE_READS = ["asks", "comments", "messages"] as const;

/** Draws the mark for CORE-1 on a page of its own, signed in as alice, and hands back the mark's
 *  element; the reads it makes are the test's to answer. The outline's reads hold their answers
 *  before it mounts, as the outline drawn above it holds them, save those `unanswered` names:
 *  the test answers those. */
function drawMark(unanswered: readonly (typeof OUTLINE_READS)[number][] = []) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  // The mark goes as the person reading.
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  for (const read of OUTLINE_READS) {
    if (!unanswered.includes(read)) client.setQueryData(CONVERSATION[read].queryKey, []);
  }
  const view = render(
    <QueryClientProvider client={client}>
      <IssueReadMark issueKey="CORE-1" />
    </QueryClientProvider>
  );
  const mark = view.container.querySelector("[data-outline-end]");
  if (mark === null) throw new Error("expected the end of the outline");
  return { client, mark, view };
}

test("the end on screen for a second writes the mark once, and nothing when it is there", async () => {
  const viewport = installIntersectionObserver();
  let stored = 1;
  const getMyState = spyOn(api, "getMyState").mockImplementation(
    async (): Promise<UserState> => ({ "CORE-1": issueState(stored) })
  );
  const getIssueEventMarks = spyOn(api, "getIssueEventMarks").mockResolvedValue([headMark(7)]);
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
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
    // The head is read with its marks alone, the whole event never (K7a).
    expect(getIssueEventMarks).toHaveBeenCalledWith("CORE-1", { limit: 1, order: "desc" });
    expect(getIssueEvents, "the mark read the whole head event").not.toHaveBeenCalled();
    // No whole messages list is read for the end of the conversation: the outline draws the
    // messages `outline=true` answers (K3).
    expect(unread.client.getQueryState(["issue-messages", "CORE-1"])).toBeUndefined();
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, unread.mark, { height: 1 });
      expect(putIssueState.mock.calls).toEqual([["CORE-1", { last_read_seq: 7 }, keyedAttempt]]);
      expect(putIssueState.mock.calls[0]?.[2]?.login).toBe("alice");
      expect(unread.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(
        7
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
    stored = 7;
    const read = drawMark();
    await waitFor(() =>
      expect(read.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(7)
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
  } finally {
    getMyState.mockRestore();
    getIssueEventMarks.mockRestore();
    getIssueEvents.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});

// The reviewer's finding 4593511267: while the outline's comments read is out the outline draws
// none of the conversation, and the end under it on screen is no end the reader has read to, so
// it writes nothing however long it stays there; once the read answers, the same end on screen
// for a second writes the mark, once.
test("the end on screen writes nothing until the outline holds its reads, and then once", async () => {
  const viewport = installIntersectionObserver();
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": issueState(1) });
  const getIssueEventMarks = spyOn(api, "getIssueEventMarks").mockResolvedValue([headMark(7)]);
  const comments = Promise.withResolvers<CommentWithTrees[]>();
  const listComments = spyOn(api, "listComments").mockReturnValue(comments.promise);
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const page = drawMark(["comments"]);
    await waitFor(() =>
      expect(page.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(1)
    );
    await waitFor(() => expect(getIssueEventMarks).toHaveBeenCalledTimes(1));
    expect(listComments).toHaveBeenCalledWith("CORE-1");
    jest.useFakeTimers();
    try {
      // The end on screen for two seconds while the comments read is out.
      await dwellOn(viewport, page.mark, { height: 1 });
      await jump(1_000);
    } finally {
      realClock();
    }
    expect(putIssueState).not.toHaveBeenCalled();

    await act(async () => comments.resolve([]));
    await waitFor(() => expect(viewport.observed()).toContain(page.mark));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, page.mark, { height: 1 });
      expect(putIssueState.mock.calls).toEqual([["CORE-1", { last_read_seq: 7 }, keyedAttempt]]);
      await dwellOn(viewport, page.mark, { height: 1 });
      await jump(2_000);
    } finally {
      realClock();
    }
    expect(putIssueState).toHaveBeenCalledTimes(1);
    expect(listComments).toHaveBeenCalledTimes(1);
  } finally {
    getMyState.mockRestore();
    getIssueEventMarks.mockRestore();
    listComments.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});
