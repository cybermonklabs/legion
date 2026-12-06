/**
 * The hand-on (`useAskHandOn`) against the Inbox read it moves the ask in: a frame of the Inbox's
 * view that comes while the hand-on is out waits for Dispatch to take it.
 */

import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { settle } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { serveListViews } from "../../__tests__/live-socket-harness";
import { ApiError, api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { asksWaitingCountQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type { DispatchEvent, InboxRow } from "../../api/types";
import { issueAsk } from "./inbox-fixture";
import { inboxQuery, useInboxView } from "./inbox-query";
import { useAskHandOn } from "./useAskHandOn";

/** Whom each ask of an Inbox read waits on. */
function waitingOn(rows: readonly InboxRow[] | undefined): (string | undefined)[] | undefined {
  return rows?.map((row) => row.waiting_on_person);
}

/** The ids of an Inbox read's rows, in id order. */
function idsOf(rows: readonly InboxRow[] | undefined): string[] | undefined {
  return rows?.map((row) => row.id).sort();
}

/** Renders `ask`'s hand-on beside the Inbox's read, holding the Inbox's view as the page does,
 *  and records whom the ask waits on in each render. */
function renderBesideInbox(client: DispatchQueryClient, ask: InboxRow) {
  const seen: (string | undefined)[] = [];
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(
    () => {
      useInboxView();
      const handOn = useAskHandOn(ask);
      const inbox = useQuery(inboxQuery()).data;
      seen.push(inbox?.find((row) => row.id === ask.id)?.waiting_on_person);
      return { handOn, inbox };
    },
    { wrapper }
  );
  return { ...hook, seen };
}

/** Whom the ask waited on in each render from the one the press first drew bob in. */
function sinceBob(seen: readonly (string | undefined)[]): (string | undefined)[] {
  return seen.slice(seen.indexOf("bob"));
}

// A frame of the Inbox's view that comes while a hand-on is out - Dispatch reading the view again
// for another write - can be composed before Dispatch takes the hand-on, so it waits for the
// hand-on's answer, and the ask stays on the person the reader handed it to while the card says it
// is handing on.
test("a frame of the Inbox's view that comes while a hand-on is out waits for its answer, and never puts back the person from before the press", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  // What Dispatch holds: the ask waits on alice, who holds its issue, until it takes the hand-on.
  const views = serveListViews();
  views.inbox.serve([ask]);
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = spyOn(api, "handAskTo").mockReturnValue(handOn.promise);
  const { result, seen, unmount } = renderBesideInbox(client, ask);
  try {
    await waitFor(() => expect(waitingOn(result.current.inbox)).toEqual(["alice"]));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledWith("ask-1", "bob", keyedAttempt));
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    // Dispatch has not taken the hand-on, and the ask is edited and somebody asks alice a new
    // question: the frame that carries both, the ask still on alice, waits.
    const edited = { ...ask, question: "Which approach, now?" };
    const asked = issueAsk({ id: "ask-2" });
    const frames = views.inbox.frames();
    await views.inbox.send([edited, asked]);
    expect(views.inbox.frames()).toBe(frames + 1);
    await act(async () => {
      await settle();
    });
    expect(idsOf(result.current.inbox)).toEqual(["ask-1"]);
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    // Dispatch takes it, stamped with its own moment: the held frame lands with the new question
    // and leaves the ask on bob, and the next frame carries the ask as Dispatch holds it.
    const handed: InboxRow = {
      ...edited,
      asked_of: "bob",
      asked_of_at: "2026-11-19T09:00:00Z",
      asked_of_by: "alice",
      waiting_on_person: "bob",
    };
    await act(async () => {
      handOn.resolve(handed);
      await settle();
    });
    await waitFor(() => expect(idsOf(result.current.inbox)).toEqual(["ask-1", "ask-2"]));
    expect(result.current.inbox?.find((row) => row.id === ask.id)?.waiting_on_person).toBe("bob");
    await views.inbox.send([handed, asked]);
    await waitFor(() =>
      expect(result.current.inbox?.find((row) => row.id === ask.id)).toEqual(handed)
    );
    expect(sinceBob(seen).filter((person) => person !== "bob")).toEqual([]);
  } finally {
    unmount();
    handAskTo.mockRestore();
    liveSocketFor(client).close();
    views.restore();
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

// The Inbox lists the questions other people ask, so a frame held until the hand-on's answer,
// however late, would keep back a question asked meanwhile that long. The hand-on's own event -
// `ask.asked_of` for its ask - says Dispatch has taken it: the held frame lands then, and the
// read draws the ask on bob beside the new question while the hand-on's answer is still out.
// Another ask's hand-on, an answer of this ask, or carol's hand-on of this ask leaves it held.
test("a frame of the Inbox's view held behind a hand-on lands on the hand-on's own event, and shows a question asked meanwhile before its answer", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  const views = serveListViews();
  views.inbox.serve([ask]);
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = spyOn(api, "handAskTo").mockReturnValue(handOn.promise);
  const { result, seen, unmount } = renderBesideInbox(client, ask);
  try {
    await waitFor(() => expect(waitingOn(result.current.inbox)).toEqual(["alice"]));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledWith("ask-1", "bob", keyedAttempt));
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    // Dispatch has not taken the hand-on, and somebody asks alice a new question: the frame
    // that brings it waits.
    const asked = issueAsk({ id: "ask-2" });
    await views.inbox.send([ask, asked]);
    await act(async () => {
      await settle();
    });
    expect(idsOf(result.current.inbox)).toEqual(["ask-1"]);

    // Neither another ask's hand-on, nor an answer of this one, nor carol's hand-on of this one
    // is alice's hand-on.
    await act(async () => {
      hearLiveEvent(client, askEvent("ask.asked_of", "ask-4"), "alice");
      hearLiveEvent(client, askEvent("ask.answered", ask.id), "alice");
      hearLiveEvent(client, askEvent("ask.asked_of", ask.id, "carol"), "alice");
      await settle();
    });
    expect(idsOf(result.current.inbox)).toEqual(["ask-1"]);
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    // Dispatch takes the hand-on: its event comes, the held frame lands with the new question,
    // and the frame Dispatch sends for the hand-on carries the ask as it holds it.
    const handed: InboxRow = {
      ...ask,
      asked_of: "bob",
      asked_of_at: "2026-11-19T09:00:00Z",
      asked_of_by: "alice",
      waiting_on_person: "bob",
    };
    await act(async () => {
      hearLiveEvent(client, askEvent("ask.asked_of", ask.id), "alice");
      await settle();
    });
    await waitFor(() => expect(idsOf(result.current.inbox)).toEqual(["ask-1", "ask-2"]));
    await views.inbox.send([handed, asked]);
    await waitFor(() =>
      expect(result.current.inbox?.find((row) => row.id === ask.id)).toEqual(handed)
    );
    expect(result.current.handOn.pending).toBe(true);

    await act(async () => {
      handOn.resolve(handed);
      await settle();
    });
    await waitFor(() => expect(result.current.handOn.pending).toBe(false));
    expect(idsOf(result.current.inbox)).toEqual(["ask-1", "ask-2"]);
    expect(result.current.inbox?.find((row) => row.id === ask.id)).toEqual(handed);
    expect(sinceBob(seen).filter((person) => person !== "bob")).toEqual([]);
  } finally {
    unmount();
    handAskTo.mockRestore();
    liveSocketFor(client).close();
    views.restore();
  }
});

// The reader's ask counts hold no row a hand-on could
// patch on its press, so the Inbox number moves on the hand-on's own answer as well as on its
// `ask.asked_of` event. A hand-on reads the counts again once it settles, taken or refused, and not
// while it is out.
test("a settled hand-on reads the reader's ask counts again, taken or refused", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  const getAsksWaitingCount = spyOn(api, "getAsksWaitingCount").mockResolvedValue({ count: 1 });
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = spyOn(api, "handAskTo")
    .mockReturnValueOnce(handOn.promise)
    .mockRejectedValueOnce(
      new ApiError(400, { code: "ASKED_OF_UNKNOWN", error: "no such person" })
    );
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(
    () => ({ count: useQuery(asksWaitingCountQuery()).data, handOn: useAskHandOn(ask) }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(result.current.count).toBe(1));
    expect(getAsksWaitingCount).toHaveBeenCalledTimes(1);

    act(() => result.current.handOn.submit("bob"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(1));
    await act(async () => {
      await settle();
    });
    expect(getAsksWaitingCount).toHaveBeenCalledTimes(1);
    await act(async () => {
      handOn.resolve({ ...ask, asked_of: "bob", waiting_on_person: "bob" });
      await settle();
    });
    await waitFor(() => expect(getAsksWaitingCount).toHaveBeenCalledTimes(2));

    act(() => result.current.handOn.submit("carol"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(getAsksWaitingCount).toHaveBeenCalledTimes(3));
  } finally {
    unmount();
    getAsksWaitingCount.mockRestore();
    handAskTo.mockRestore();
  }
});
