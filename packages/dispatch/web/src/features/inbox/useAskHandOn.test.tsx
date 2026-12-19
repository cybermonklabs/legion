/**
 * The hand-on (`useAskHandOn`) against the Inbox read it moves the ask in: a frame of the Inbox's
 * view that comes while the hand-on is out waits for Dispatch to take it.
 */

import { expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { settle } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { serveListViews } from "../../__tests__/live-socket-harness";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAskHandOns } from "../../__tests__/send-answers";
import { api } from "../../__tests__/shared-api";
import { ApiError } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { asksWaitingCountQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type { Ask, DispatchEvent, InboxRow } from "../../api/types";
import { AskHandOn } from "../ask-body/AskHandOn";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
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
  const handAskTo = answerAskHandOns().mockReturnValue(handOn.promise);
  const { result, seen, unmount } = renderBesideInbox(client, ask);
  try {
    await waitFor(() => expect(waitingOn(result.current.inbox)).toEqual(["alice"]));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-1", { asked_of: "bob" }, keyedAttempt)
    );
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
  const handAskTo = answerAskHandOns().mockReturnValue(handOn.promise);
  const { result, seen, unmount } = renderBesideInbox(client, ask);
  try {
    await waitFor(() => expect(waitingOn(result.current.inbox)).toEqual(["alice"]));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-1", { asked_of: "bob" }, keyedAttempt)
    );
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

// The reader's ask counts hold no row a hand-on could patch on its press, so the Inbox number
// moves on the hand-on's own answer as well as on its `ask.asked_of` event. A hand-on reads the
// counts again once it settles, taken or refused, and not while it is out.
test("a settled hand-on reads the reader's ask counts again, taken or refused", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  const getAsksWaitingCount = spyOn(api, "getAsksWaitingCount").mockResolvedValue({ count: 1 });
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns()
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

/** What a hand-on a reload ended says after its request went out (S3), and before any did (S4):
 *  a `PUT` sends no key, so its Retry is the same change made again. */
const S3_HAND_ON =
  "Dispatch has not confirmed the hand-on of this question: it may have been made. A Retry sends the same change again, which is the same however often it is made.";
const S4_HAND_ON =
  "Not sent: this page was closed before the hand-on of this question went out. A Retry sends the same change again, which is the same however often it is made.";

/** The ask's hand-on control beside the shell's Pending changes, as a page draws them over
 *  `client`. */
function handOnPage(client: QueryClient, ask: Ask): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <AskHandOn ask={ask} assignee={null} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Hands the ask the control is drawn for to `login`, as the reader picks them. */
async function handTo(login: string): Promise<void> {
  const user = userEvent.setup();
  // The people are read only once the reader reaches for the control, and listed while its list
  // stands open (`AskHandOn`); the list is portalled onto the body.
  await user.click(await screen.findByRole("button", { name: pickNamed("Hand this question to") }));
  await user.click(await screen.findByRole("option", { name: new RegExp(`^${login}\\b`) }));
}

// A hand-on a reload interrupted before any request of it went out reached nothing: the control
// drawn for its ask after the reload says it was not sent, as plain text, beside one Pending
// changes row of the same write with no alert of its own, and its Retry makes it, which takes
// both away once it lands.
test("nothing went out: a hand-on a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry makes it", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const handedOn = answerAskHandOns();
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  try {
    const before = signedInClient();
    const beforeWrites = writesOf(before);
    // Another tab's sign-out holds alice's writes: the hand-on keeps its request and sends nothing.
    beforeWrites.holdFor("alice");
    const first = render(handOnPage(before, ask));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await handTo("bob");
      await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
      expect(handedOn).not.toHaveBeenCalled();
      key = beforeWrites.rows()[0]?.key ?? "";
      kept = keptWriteOf(key);
      expect(kept.carried).toBeNull();
      expect(kept.subject).toBe("hand-on:ask-1");
    } finally {
      first.unmount();
      beforeWrites.clear();
    }

    const { client, writes } = reloadWith(key, kept);
    const second = render(handOnPage(client, ask));
    try {
      const note = await screen.findByText(S4_HAND_ON);
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.queryByRole("status")).toBeNull();
      const corner = screen.getByTestId("pending-writes");
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(
          /^Not saved: Ask handed to bob — this page was closed before it went out\./
        )
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
      const landed = Promise.withResolvers<Ask>();
      handedOn.mockImplementation(() => landed.promise);
      await userEvent
        .setup()
        .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(1));
      expect(handedOn).toHaveBeenCalledWith("ask-1", { asked_of: "bob" }, keyedAttempt);
      expect(handedOn.mock.calls[0]?.[2].key).toBe(key);
      await act(async () => landed.resolve({ ...ask, asked_of: "bob" }));
      await waitFor(() => expect(screen.queryByText(S4_HAND_ON)).toBeNull());
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    listUsers.mockRestore();
  }
});

// A hand-on a reload interrupted after its request went out may have been made: the control
// says Dispatch has not confirmed it, as plain text, beside one Pending changes row of the same
// write with no alert of its own, and its Retry makes the same change again under the write's own
// key, which takes both away once it lands.
test("unknown outcome: a hand-on a reload interrupted after its request went out says Dispatch has not confirmed it beside one Pending changes row with no alert, and its Retry keeps its key", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const handedOn = answerAskHandOns().mockImplementation(() => new Promise<never>(() => {}));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  try {
    const before = signedInClient();
    const first = render(handOnPage(before, ask));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await handTo("bob");
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(1));
      key = handedOn.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
      expect(kept.carried).toBe("PUT");
      expect(kept.subject).toBe("hand-on:ask-1");
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    const { client, writes } = reloadWith(key, kept);
    const second = render(handOnPage(client, ask));
    try {
      const note = await screen.findByText(S3_HAND_ON);
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.queryByRole("status")).toBeNull();
      const corner = screen.getByTestId("pending-writes");
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(/^Not confirmed: Ask handed to bob — it may have been made\./)
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
      const landed = Promise.withResolvers<Ask>();
      handedOn.mockImplementation(() => landed.promise);
      await userEvent
        .setup()
        .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(2));
      expect(handedOn.mock.calls[1]?.[1]).toEqual({ asked_of: "bob" });
      expect(handedOn.mock.calls[1]?.[2].key).toBe(key);
      await act(async () => landed.resolve({ ...ask, asked_of: "bob" }));
      await waitFor(() => expect(screen.queryByText(S3_HAND_ON)).toBeNull());
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    listUsers.mockRestore();
  }
});

// A Retry pressed on the control's own kept hand-on is a press in the page: where Dispatch refuses
// it, the control keeps its note of the hand-on, which says Dispatch's refusal as the one alert,
// inside the control, while Pending changes still names the write with no alert of its own
// (b-c-refused-retry).
test("a kept hand-on's refused own Retry is the control's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const handedOn = answerAskHandOns().mockImplementation(() => new Promise<never>(() => {}));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  try {
    const before = signedInClient();
    const first = render(handOnPage(before, ask));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await handTo("bob");
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(1));
      key = handedOn.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    // Page 2, after the reload: the control beside Pending changes.
    const { client, writes } = reloadWith(key, kept);
    const second = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
          <div data-testid="hand-on">
            <AskHandOn ask={ask} assignee={null} />
          </div>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const control = screen.getByTestId("hand-on");
      const note = await within(control).findByText(S3_HAND_ON);
      expect(screen.queryByRole("alert")).toBeNull();
      const refused = Promise.withResolvers<never>();
      handedOn.mockImplementation(() => refused.promise);
      await userEvent
        .setup()
        .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(2));
      const words = "bob cannot be asked this question";
      await act(async () => {
        refused.reject(new ApiError(422, { code: "ASKED_OF_INVALID", error: words }));
      });
      await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain(words);
      expect(control).toContainElement(alert);
      const corner = screen.getByTestId("pending-writes");
      expect(corner).not.toContainElement(alert);
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(`Not saved: Ask handed to bob — ${words}`)
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    listUsers.mockRestore();
  }
});
