import { afterEach, expect, jest, spyOn, test } from "bun:test";
import type { CommentWithTrees, DispatchEvent, UserIssueState, UserState } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { jump, realClock } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssueStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { IssueReadMark } from "./IssueReadMark";

afterEach(() => {
  cleanup();
});

function headEvent(seq: number): DispatchEvent {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-11-16T00:00:00Z",
    id: seq,
    issue_key: "CORE-1",
    notify: false,
    payload: {},
    seq,
    type: "issue.created",
  } as DispatchEvent;
}

function issueState(lastReadSeq: number): UserIssueState {
  return { dismissed: [], last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

const OUTLINE_READS = ["asks", "comments", "issue-messages"] as const;

function drawMark(unanswered: readonly (typeof OUTLINE_READS)[number][] = []) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  for (const read of OUTLINE_READS) {
    if (!unanswered.includes(read)) client.setQueryData([read, "CORE-1"], []);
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
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([headEvent(7)]);
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const unread = drawMark();
    await waitFor(() =>
      expect(unread.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(
        1
      )
    );
    await waitFor(() => expect(viewport.observed()).toContain(unread.mark));
    expect(getIssueEvents).toHaveBeenCalledWith("CORE-1", { limit: 1, order: "desc" });
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, unread.mark, { height: 1 });
      expect(putIssueState.mock.calls).toEqual([["CORE-1", { last_read_seq: 7 }, keyedAttempt]]);
      expect(putIssueState.mock.calls[0]?.[2]?.login).toBe("alice");
      expect(unread.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(
        7
      );
      await dwellOn(viewport, unread.mark, { height: 1 });
      await jump(2_000);
      expect(putIssueState).toHaveBeenCalledTimes(1);
    } finally {
      realClock();
    }
    unread.view.unmount();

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
    getIssueEvents.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});

test("the end on screen writes nothing until the outline holds its reads, and then once", async () => {
  const viewport = installIntersectionObserver();
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": issueState(1) });
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([headEvent(7)]);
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
    await waitFor(() => expect(getIssueEvents).toHaveBeenCalledTimes(1));
    expect(listComments.mock.calls[0]?.[0]).toBe("CORE-1");
    jest.useFakeTimers();
    try {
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
    getIssueEvents.mockRestore();
    listComments.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});
