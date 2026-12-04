/**
 * The hand-on (`useAskHandOn`) against the Inbox read it moves the ask in: a read asked while the
 * hand-on is out waits for Dispatch's answer.
 */

import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { settle } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { ApiError, api } from "../../api/client";
import { inboxQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type { DispatchEvent, InboxRow } from "../../api/types";
import { issueAsk } from "./inbox-fixture";
import { useAskHandOn } from "./useAskHandOn";

/** Whom each ask of an Inbox read waits on. */
function waitingOn(rows: readonly InboxRow[] | undefined): (string | undefined)[] | undefined {
  return rows?.map((row) => row.waiting_on_person);
}

// A read of the Inbox asked while a hand-on is out - an event's refresh, another surface - can
// reach Dispatch before the hand-on does, and its answer would put the ask back on the person the
// reader just handed it away from while the card still says it is handing on.
test("a read of the Inbox asked while a hand-on is out waits for its answer, and never puts back the person from before the press", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  // What Dispatch holds: the ask waits on alice, who holds its issue, until it takes the hand-on.
  let served: InboxRow[] = [ask];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = spyOn(api, "handAskTo").mockReturnValue(handOn.promise);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(
    () => ({ handOn: useAskHandOn(ask), inbox: useQuery(inboxQuery()).data }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(waitingOn(result.current.inbox)).toEqual(["alice"]));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledWith("ask-1", "bob", keyedAttempt));
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    // Dispatch has not taken the hand-on, so a read that reached it now would answer alice.
    await act(async () => {
      void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    // Dispatch takes it, stamped with its own moment: the read goes now, and draws what it holds.
    const handed: InboxRow = {
      ...ask,
      asked_of: "bob",
      asked_of_at: "2026-11-19T09:00:00Z",
      asked_of_by: "alice",
      waiting_on_person: "bob",
    };
    served = [handed];
    await act(async () => {
      handOn.resolve(handed);
      await settle();
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(1));
    await waitFor(() => expect(result.current.inbox).toEqual([handed]));
  } finally {
    unmount();
    getInbox.mockRestore();
    handAskTo.mockRestore();
  }
});

/** The event alice's feed carries once Dispatch has written ask `id`: `type`, by `actor`. */
function askEvent(
  type: "ask.answered" | "ask.asked_of",
  id: string,
  actor = "alice"
): DispatchEvent {
  return {
    actor: { id: actor, kind: "user" },
    created_at: "2026-11-19T09:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload: { id },
    seq: 1,
    type,
  } as DispatchEvent;
}

// The Inbox lists the questions other people ask, so a read held until the hand-on's answer,
// however late, would keep back a question asked meanwhile that long. The hand-on's own event -
// `ask.asked_of` for its ask - says Dispatch has taken it: the held read goes then, and draws the
// ask on bob beside the new question while the hand-on's answer is still out. Another ask's
// hand-on, an answer of this ask, or carol's hand-on of this ask leaves the read held.
test("a read of the Inbox held behind a hand-on goes on the hand-on's own event, and shows a question asked meanwhile before its answer", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  let served: InboxRow[] = [ask];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = spyOn(api, "handAskTo").mockReturnValue(handOn.promise);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(
    () => ({ handOn: useAskHandOn(ask), inbox: useQuery(inboxQuery()).data }),
    { wrapper }
  );
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(waitingOn(result.current.inbox)).toEqual(["alice"]));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledWith("ask-1", "bob", keyedAttempt));
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    // Dispatch has not taken the hand-on, so a read that reached it now would answer alice.
    await act(async () => {
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    // Neither another ask's hand-on, nor an answer of this one, nor carol's hand-on of this one
    // is alice's hand-on.
    await act(async () => {
      hearLiveEvent(client, askEvent("ask.asked_of", "ask-4"), "alice");
      hearLiveEvent(client, askEvent("ask.answered", ask.id), "alice");
      hearLiveEvent(client, askEvent("ask.asked_of", ask.id, "carol"), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    // Dispatch takes the hand-on, and somebody asks alice a new question meanwhile: the hand-on's
    // event comes, and the read it held goes, with the refresh the event asks for behind it.
    const handed: InboxRow = {
      ...ask,
      asked_of: "bob",
      asked_of_at: "2026-11-19T09:00:00Z",
      asked_of_by: "alice",
      waiting_on_person: "bob",
    };
    served = [handed, issueAsk({ id: "ask-2" })];
    await act(async () => {
      hearLiveEvent(client, askEvent("ask.asked_of", ask.id), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(result.current.inbox).toEqual(served));
    expect(result.current.handOn.pending).toBe(true);

    await act(async () => {
      handOn.resolve(handed);
      await settle();
    });
    await waitFor(() => expect(result.current.handOn.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(result.current.inbox).toEqual(served);
  } finally {
    unmount();
    getInbox.mockRestore();
    handAskTo.mockRestore();
  }
});

// dispatch://INFRA-7682/spec#b-ask-source while a hand-on is out: the card and the Inbox row read
// the ask's person and the step that gave it (`waiting_on_source`) from one Inbox row, and the
// hand-on moves both on the press, so the two never pair the new person with the old step. The
// server's answer then replaces both, and a refusal puts back the pair the press replaced.

/** The hand-on of `ask` by `reader`, beside the Inbox read it moves the ask in, which answers
 *  `served()`, the rows Dispatch holds when the read reaches it; the hand-on waits until the row
 *  answers it (`handOn`). */
function handOnBeside(ask: InboxRow, reader: string, served: () => InboxRow[]) {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: reader });
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served());
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = spyOn(api, "handAskTo").mockReturnValue(handOn.promise);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const view = renderHook(
    () => ({ handOn: useAskHandOn(ask), inbox: useQuery(inboxQuery()).data }),
    { wrapper }
  );
  return {
    handAskTo,
    handOn,
    result: view.result,
    restore: () => {
      view.unmount();
      getInbox.mockRestore();
      handAskTo.mockRestore();
    },
  };
}

/** How the Inbox read holds its one ask now: whom it waits on, by which step, whom it is stored
 *  as asked of, and who handed it on. */
function reach(rows: readonly InboxRow[] | undefined) {
  const [row] = rows ?? [];
  return row === undefined
    ? undefined
    : {
        asked_of: row.asked_of,
        asked_of_by: row.asked_of_by,
        waiting_on_person: row.waiting_on_person,
        waiting_on_source: row.waiting_on_source,
      };
}

test("a hand-on from the issue's assignee to another person shows as handed on while it is pending", async () => {
  // alice holds CORE-1, so its ask reaches her as the issue's assignee.
  const ask = issueAsk({ id: "ask-1" });
  const hand = handOnBeside(ask, "alice", () => [ask]);
  try {
    await waitFor(() =>
      expect(reach(hand.result.current.inbox)).toEqual({
        asked_of: null,
        asked_of_by: null,
        waiting_on_person: "alice",
        waiting_on_source: "assignee",
      })
    );
    act(() => hand.result.current.handOn.submit("bob"));
    await waitFor(() => expect(hand.handAskTo).toHaveBeenCalledWith("ask-1", "bob", keyedAttempt));
    expect(hand.result.current.handOn.pending).toBe(true);
    expect(reach(hand.result.current.inbox)).toEqual({
      asked_of: "bob",
      asked_of_by: "alice",
      waiting_on_person: "bob",
      waiting_on_source: "asked_of",
    });
  } finally {
    hand.restore();
  }
});

test("a hand-back to the issue's assignee shows as handed back while it is pending", async () => {
  // alice handed the ask on to bob; bob hands it back to alice, who holds its issue.
  const ask = issueAsk({
    asked_of: "bob",
    asked_of_at: "2026-11-19T08:00:00Z",
    asked_of_by: "alice",
    id: "ask-1",
  });
  const hand = handOnBeside(ask, "bob", () => [ask]);
  try {
    await waitFor(() =>
      expect(reach(hand.result.current.inbox)?.waiting_on_source).toBe("asked_of")
    );
    act(() => hand.result.current.handOn.submit("alice"));
    await waitFor(() =>
      expect(hand.handAskTo).toHaveBeenCalledWith("ask-1", "alice", keyedAttempt)
    );
    expect(hand.result.current.handOn.pending).toBe(true);
    expect(reach(hand.result.current.inbox)).toEqual({
      asked_of: null,
      asked_of_by: "bob",
      waiting_on_person: "alice",
      waiting_on_source: "assignee",
    });
  } finally {
    hand.restore();
  }
});

test("the server's answer replaces the pending source", async () => {
  const ask = issueAsk({ id: "ask-1" });
  let served: InboxRow[] = [ask];
  const hand = handOnBeside(ask, "alice", () => served);
  try {
    await waitFor(() => expect(reach(hand.result.current.inbox)?.waiting_on_person).toBe("alice"));
    act(() => hand.result.current.handOn.submit("bob"));
    await waitFor(() => expect(hand.handAskTo).toHaveBeenCalledWith("ask-1", "bob", keyedAttempt));
    expect(reach(hand.result.current.inbox)?.waiting_on_source).toBe("asked_of");

    // bob took CORE-1 before the hand-on reached Dispatch, so Dispatch stored a hand-back to the
    // issue's assignee: nobody stored as asked of, and bob reached as that assignee.
    const stored: InboxRow = {
      ...ask,
      asked_of: null,
      asked_of_at: "2026-11-19T09:00:00Z",
      asked_of_by: "alice",
      issue: { assignee: "bob", key: "CORE-1", title: "Fix the thing" },
      waiting_on_person: "bob",
      waiting_on_source: "assignee",
    };
    served = [stored];
    await act(async () => {
      hand.handOn.resolve(stored);
      await settle();
    });
    await waitFor(() => expect(hand.result.current.inbox).toEqual([stored]));
    expect(hand.result.current.handOn.pending).toBe(false);
  } finally {
    hand.restore();
  }
});

test("a refused hand-on restores the source it replaced", async () => {
  // alice handed the ask on to bob; bob's hand-back to alice is refused.
  const ask = issueAsk({
    asked_of: "bob",
    asked_of_at: "2026-11-19T08:00:00Z",
    asked_of_by: "alice",
    id: "ask-1",
  });
  const hand = handOnBeside(ask, "bob", () => [ask]);
  try {
    await waitFor(() => expect(hand.result.current.inbox).toEqual([ask]));
    act(() => hand.result.current.handOn.submit("alice"));
    await waitFor(() =>
      expect(hand.handAskTo).toHaveBeenCalledWith("ask-1", "alice", keyedAttempt)
    );
    expect(reach(hand.result.current.inbox)?.waiting_on_source).toBe("assignee");

    await act(async () => {
      hand.handOn.reject(
        new ApiError(400, { code: "ASKED_OF_NOT_ALLOWED", error: '"alice" cannot take it' })
      );
      await settle();
    });
    await waitFor(() => expect(hand.result.current.handOn.failed).toBe(true));
    expect(reach(hand.result.current.inbox)).toEqual({
      asked_of: "bob",
      asked_of_by: "alice",
      waiting_on_person: "bob",
      waiting_on_source: "asked_of",
    });
    await waitFor(() => expect(hand.result.current.inbox).toEqual([ask]));
  } finally {
    hand.restore();
  }
});
