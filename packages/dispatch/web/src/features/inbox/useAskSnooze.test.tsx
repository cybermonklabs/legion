/**
 * The snooze writes (`useAskSnoozeWrites`, `useAskSnoozeMany`) against the Inbox read they move
 * the rows in: a read asked while a snooze is out waits for Dispatch's answer.
 */

import { expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { jump, onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { answerAskSnoozes, answerAskUnsnoozes } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import {
  ApiError,
  api,
  askSnoozeRequest,
  askUnsnoozeRequest,
  NetworkError,
} from "../../api/client";
import { asksWaitingCountQuery, inboxQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type { AskSnooze, DispatchEvent, InboxRow } from "../../api/types";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { writesOf } from "../writes/write-store";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { issueAsk } from "./inbox-fixture";
import { type InboxListRow, rowId } from "./list-row";
import { SnoozeControl } from "./SnoozeControl";
import { type AskSnoozeFailure, useAskSnooze, useAskSnoozeMany } from "./useAskSnooze";
import { useInboxSelection } from "./useInboxSelection";

const UNTIL = "2026-11-20T09:00:00Z";

/**
 * `use` beside the Inbox's read and under the Inbox's snooze writes, under Dispatch's own client
 * signed in as alice, with `GET /api/v1/inbox` answering what `served.rows` holds when it is
 * asked: what Dispatch holds, which the test moves as Dispatch takes each write.
 */
function renderBesideInbox<T>(served: { rows: InboxRow[] }, use: () => T) {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served.rows);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <SnoozeWrites>{children}</SnoozeWrites>
    </QueryClientProvider>
  );
  const hook = renderHook(() => ({ inbox: useQuery(inboxQuery()).data, write: use() }), {
    wrapper,
  });
  return { client, getInbox, hook };
}

/** When each row of an Inbox read is snoozed until. */
function snoozedUntil(rows: readonly InboxRow[] | undefined): (string | null)[] | undefined {
  return rows?.map((row) => row.snoozed_until);
}

// A read of the Inbox asked while a snooze is out - an event's refresh, another surface - can
// reach Dispatch before the snooze does, and its answer would bring the row back out of Later
// while the control still says it is saving.
test("a read of the Inbox asked while a snooze is out waits for its answer, and never brings the row back out of Later", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" })] };
  const snooze = Promise.withResolvers<AskSnooze>();
  const snoozeAsk = answerAskSnoozes().mockReturnValue(snooze.promise);
  const { client, getInbox, hook } = renderBesideInbox(served, () => useAskSnooze("ask-1"));
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null]));
    act(() => hook.result.current.write.submit(UNTIL));
    await waitFor(() =>
      expect(snoozeAsk).toHaveBeenCalledWith("ask-1", { snoozed_until: UNTIL }, keyedAttempt)
    );
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL]);

    // Dispatch has not taken the snooze, so a read that reached it now would answer no moment.
    await act(async () => {
      void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL]);

    // Dispatch takes it, and somebody asks another question meanwhile: the read goes now, and
    // draws both.
    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      snooze.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(1));
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

// A bulk snooze moves every marked row into Later at once and is out until the last of its asks
// is decided: a read answered before then would bring back out of Later the rows Dispatch has not
// taken yet.
test("a read of the Inbox asked while a bulk snooze is out waits until the last of its asks is decided", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const answers = new Map<string, ReturnType<typeof Promise.withResolvers<AskSnooze>>>();
  answerAskSnoozes().mockImplementation((id) => {
    const answer = Promise.withResolvers<AskSnooze>();
    answers.set(id, answer);
    return answer.promise;
  });
  const { client, getInbox, hook } = renderBesideInbox(served, useAskSnoozeMany);
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    let submitted: Promise<{ failed: readonly AskSnoozeFailure[] }> | undefined;
    act(() => {
      submitted = hook.result.current.write.submit(["ask-1", "ask-2"], UNTIL);
    });
    await waitFor(() => expect([...answers.keys()]).toEqual(["ask-1", "ask-2"]));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // Dispatch has taken neither, so a read that reached it now would answer no moment for both.
    await act(async () => {
      void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    // It takes the first; the second is still out, so the read still waits.
    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      answers.get("ask-1")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // It refuses the second, and somebody asks another question meanwhile: that row is rolled
    // back, and then the read goes and draws what Dispatch holds.
    served.rows = [...served.rows, issueAsk({ id: "ask-3" })];
    await act(async () => {
      answers
        .get("ask-2")
        ?.reject(new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until is too far" }));
      await settle();
    });
    expect(await submitted).toEqual({
      failed: [{ askId: "ask-2", reason: "snoozed_until is too far", stopped: false }],
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(1));
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

// Each ask of a bulk snooze is a write of its own, kept apart: when the browser refuses to keep
// one of three, only that one's row says a reload loses it, and in the words of one ask's snooze,
// since the other two are kept.
test("a bulk snooze whose one keep storage refuses says only that ask's snooze will not survive a reload", async () => {
  const served = {
    rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" }), issueAsk({ id: "ask-3" })],
  };
  const answers = new Map<string, ReturnType<typeof Promise.withResolvers<AskSnooze>>>();
  answerAskSnoozes().mockImplementation((id) => {
    const answer = Promise.withResolvers<AskSnooze>();
    answers.set(id, answer);
    return answer.promise;
  });
  const storage = window.sessionStorage;
  const setItem = storage.setItem;
  Object.defineProperty(storage, "setItem", {
    configurable: true,
    value: (name: string, value: string) => {
      if (name.startsWith("dispatch.write:") && value.includes('"ask-snooze:ask-2"')) {
        throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
      }
      setItem.call(storage, name, value);
    },
    writable: true,
  });
  const { client, getInbox, hook } = renderBesideInbox(served, useAskSnoozeMany);
  const indicator = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toHaveLength(3));
    let submitted: Promise<{ failed: readonly AskSnoozeFailure[] }> | undefined;
    act(() => {
      submitted = hook.result.current.write.submit(["ask-1", "ask-2", "ask-3"], UNTIL);
    });
    await waitFor(() => expect([...answers.keys()]).toEqual(["ask-1", "ask-2", "ask-3"]));
    await act(settle);
    expect(
      writesOf(client)
        .rows()
        .map(({ storageRefused, target, what }) => ({ storageRefused, target, what }))
    ).toEqual([
      { storageRefused: false, target: "ask-snooze:ask-1", what: "the snooze" },
      { storageRefused: true, target: "ask-snooze:ask-2", what: "the snooze" },
      { storageRefused: false, target: "ask-snooze:ask-3", what: "the snooze" },
    ]);
    const pending = within(indicator.container).getByRole("region", { name: "Pending changes" });
    expect(pending).toHaveTextContent(
      "This browser refused to keep the snooze, so a reload loses it. It is still being sent."
    );
    expect(pending.textContent).not.toContain("asks");
    await act(async () => {
      for (const answer of answers.values()) answer.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    expect(await submitted).toEqual({ failed: [] });
  } finally {
    indicator.unmount();
    hook.unmount();
    getInbox.mockRestore();
    Object.defineProperty(storage, "setItem", {
      configurable: true,
      value: setItem,
      writable: true,
    });
  }
});

/** The `user_state.updated` event alice's feed carries once Dispatch has moved `changed` of
 *  `login`'s state: a snooze names `snoozed` and no ask. */
function userStateEvent(login: string, changed: readonly string[]): DispatchEvent {
  return {
    actor: { id: login, kind: "user" },
    created_at: "2026-11-19T09:00:00Z",
    id: 1,
    issue_key: null,
    notify: false,
    payload: { changed, login },
    seq: 1,
    type: "user_state.updated",
  } as DispatchEvent;
}

// The Inbox lists the questions other people ask, so a read held until the snooze's answer,
// however late, would keep back a question asked meanwhile that long. The snooze's own event -
// alice's state, its snoozes moved - says Dispatch has taken it: the held read goes then, and draws
// the row in Later beside the new question while the snooze's answer is still out. Bob's snooze,
// or a change of alice's state that moves no snooze, leaves the read held.
test("a read of the Inbox held behind a snooze goes on the snooze's own event, and shows a question asked meanwhile before its answer", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" })] };
  const snooze = Promise.withResolvers<AskSnooze>();
  const snoozeAsk = answerAskSnoozes().mockReturnValue(snooze.promise);
  const { client, getInbox, hook } = renderBesideInbox(served, () => useAskSnooze("ask-1"));
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null]));
    act(() => hook.result.current.write.submit(UNTIL));
    await waitFor(() =>
      expect(snoozeAsk).toHaveBeenCalledWith("ask-1", { snoozed_until: UNTIL }, keyedAttempt)
    );
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL]);

    // Dispatch has not taken the snooze, so a read that reached it now would answer no moment.
    await act(async () => {
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    // Neither bob's snooze nor a change of alice's state that moves no snooze is this snooze.
    await act(async () => {
      hearLiveEvent(client, userStateEvent("bob", ["snoozed"]), "alice");
      hearLiveEvent(client, userStateEvent("alice", ["pinned"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL]);

    // Dispatch takes the snooze, and somebody asks another question meanwhile: the snooze's event
    // comes, and the read it held goes, with the refresh the event asks for behind it.
    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));
    expect(hook.result.current.write.pending).toBe(true);

    await act(async () => {
      snooze.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

// A bulk snooze's asks each publish a snooze event that names no ask, so its hold ends once as
// many of them have come as it has asks: one alone may be the first ask's, with the second not
// yet taken. The held read goes then, and draws both rows in Later beside the question asked
// meanwhile while the asks' answers are still out. A change that moves no snooze counts none.
test("a read of the Inbox held behind a bulk snooze goes once as many snooze events as asks have come, and shows a question asked meanwhile before their answers", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const answers = new Map<string, ReturnType<typeof Promise.withResolvers<AskSnooze>>>();
  answerAskSnoozes().mockImplementation((id) => {
    const answer = Promise.withResolvers<AskSnooze>();
    answers.set(id, answer);
    return answer.promise;
  });
  const { client, getInbox, hook } = renderBesideInbox(served, useAskSnoozeMany);
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    let submitted: Promise<{ failed: readonly AskSnoozeFailure[] }> | undefined;
    act(() => {
      submitted = hook.result.current.write.submit(["ask-1", "ask-2"], UNTIL);
    });
    await waitFor(() => expect([...answers.keys()]).toEqual(["ask-1", "ask-2"]));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // Dispatch has taken neither, so a read that reached it now would answer no moment for both.
    await act(async () => {
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    // It takes the first, whose event comes; bob's snooze and a change of alice's state that
    // moves no snooze come too. The second may not be in yet, so the read still waits.
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      hearLiveEvent(client, userStateEvent("bob", ["snoozed"]), "alice");
      hearLiveEvent(client, userStateEvent("alice", ["pinned"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // It takes the second, and somebody asks another question meanwhile: the second event comes,
    // and the read the set held goes, with the refresh the event asks for behind it.
    served.rows = [
      issueAsk({ id: "ask-1", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-2", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-3" }),
    ];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));
    expect(hook.result.current.write.pending).toBe(true);

    await act(async () => {
      answers.get("ask-1")?.resolve({ snoozed_until: UNTIL });
      answers.get("ask-2")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    expect(await submitted).toEqual({ failed: [] });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

/** A snooze route that answers each ask's snooze when the row says: each answer, by ask id. */
function heldSnoozeAnswers(): Map<string, (answer: AskSnooze) => void> {
  const answers = new Map<string, (answer: AskSnooze) => void>();
  answerAskSnoozes().mockImplementation((id) => {
    const answer = Promise.withResolvers<AskSnooze>();
    answers.set(id, answer.resolve);
    return answer.promise;
  });
  return answers;
}

// A snooze's event names no ask: Dispatch replays it to every signed-in feed. So with two snoozes
// out, one such event is one of the two, and says nothing of the other, which Dispatch may not
// have taken yet: it ends one hold, and a read of the Inbox asked then still waits, since its
// answer could bring the other row back out of Later. The second event ends the other hold.
test("one snooze event ends the hold of one of two snoozes out, and a read of the Inbox waits for the other's", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const answers = heldSnoozeAnswers();
  const { client, getInbox, hook } = renderBesideInbox(served, () => ({
    first: useAskSnooze("ask-1"),
    second: useAskSnooze("ask-2"),
  }));
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    act(() => hook.result.current.write.first.submit(UNTIL));
    act(() => hook.result.current.write.second.submit(UNTIL));
    await waitFor(() => expect([...answers.keys()].sort()).toEqual(["ask-1", "ask-2"]));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // Dispatch takes one of the two, whose event comes. The other may not be in yet, so a read
    // asked now waits.
    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // It takes the other, and somebody asks another question meanwhile: the second event comes,
    // and the read goes.
    served.rows = [
      issueAsk({ id: "ask-1", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-2", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-3" }),
    ];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));

    await act(async () => {
      answers.get("ask-1")?.({ snoozed_until: UNTIL });
      answers.get("ask-2")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.pending).toBe(false));
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

// Dispatch can take a later snooze first and answer it while an older one is still out. That
// answer says the later snooze is in, so its event is due, where the older one may not be in yet:
// the next snooze event goes to the snooze whose answer is in, and a read of the Inbox asked then
// still waits for the older snooze's event.
test("a snooze answered before the one pressed ahead of it takes the next snooze event, and a read of the Inbox waits for the older one's", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const answers = heldSnoozeAnswers();
  const { client, getInbox, hook } = renderBesideInbox(served, () => ({
    first: useAskSnooze("ask-1"),
    second: useAskSnooze("ask-2"),
  }));
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    act(() => hook.result.current.write.first.submit(UNTIL));
    act(() => hook.result.current.write.second.submit(UNTIL));
    await waitFor(() => expect([...answers.keys()].sort()).toEqual(["ask-1", "ask-2"]));

    // Dispatch takes the second and answers it. The first is still out, so the read the second
    // asks as it settles waits.
    served.rows = [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2", snoozed_until: UNTIL })];
    await act(async () => {
      answers.get("ask-2")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // The second's event comes after its answer. The first is still out, and the read waits.
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // Dispatch takes the first, whose event comes, and somebody asks another question meanwhile:
    // the read goes.
    served.rows = [
      issueAsk({ id: "ask-1", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-2", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-3" }),
    ];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));

    await act(async () => {
      answers.get("ask-1")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

// A bulk snooze of two asks waits for two snooze events, and a snooze pressed after it for one.
// Each event is one write's, so it counts toward one hold alone, the oldest still waiting for
// one: the first two end the bulk snooze's hold, and a read of the Inbox asked then still waits
// for the third, which ends the later snooze's.
test("a bulk snooze of two asks and a snooze pressed after it hold the Inbox until three snooze events have come", async () => {
  const served = {
    rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" }), issueAsk({ id: "ask-3" })],
  };
  const answers = heldSnoozeAnswers();
  const { client, getInbox, hook } = renderBesideInbox(served, () => ({
    many: useAskSnoozeMany(),
    one: useAskSnooze("ask-3"),
  }));
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() =>
      expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null, null])
    );
    let submitted: Promise<{ failed: readonly AskSnoozeFailure[] }> | undefined;
    act(() => {
      submitted = hook.result.current.write.many.submit(["ask-1", "ask-2"], UNTIL);
    });
    await waitFor(() => expect([...answers.keys()].sort()).toEqual(["ask-1", "ask-2"]));
    act(() => hook.result.current.write.one.submit(UNTIL));
    await waitFor(() => expect([...answers.keys()].sort()).toEqual(["ask-1", "ask-2", "ask-3"]));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL, UNTIL]);

    // Two snooze events come: as many as the bulk snooze has asks, but one of them may be the
    // later snooze's, and a read asked now waits.
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL, UNTIL]);

    // The third comes, and the read goes.
    served.rows = [
      issueAsk({ id: "ask-1", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-2", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-3", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-4" }),
    ];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));

    await act(async () => {
      for (const answer of answers.values()) answer({ snoozed_until: UNTIL });
      await settle();
    });
    expect(await submitted).toEqual({ failed: [] });
    await waitFor(() => expect(hook.result.current.write.one.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

/**
 * Has Dispatch take a snooze later than its deadline and then a snooze pressed after it: the first
 * snooze's hold lets the Inbox's reads go at its deadline, with the snooze still out, and the
 * reader then snoozes the second ask. Dispatch answers the first, and its event comes
 * `eventAfterAnswer` ms after that answer. A read of the Inbox asked then waits through the first
 * snooze's event for the second's, and then shows what Dispatch holds.
 */
async function snoozePastDeadlineThenAnother(eventAfterAnswer: number): Promise<void> {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const answers = heldSnoozeAnswers();
  const { client, getInbox, hook } = renderBesideInbox(served, () => ({
    first: useAskSnooze("ask-1"),
    second: useAskSnooze("ask-2"),
  }));
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    act(() => hook.result.current.write.first.submit(UNTIL));
    await waitFor(() => expect([...answers.keys()]).toEqual(["ask-1"]));

    // Dispatch has not taken the first snooze by its deadline, and the reader snoozes the second
    // ask.
    await jump(SEND_DEADLINE_MS);
    act(() => hook.result.current.write.second.submit(UNTIL));
    await waitFor(() => expect([...answers.keys()]).toEqual(["ask-1", "ask-2"]));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // Dispatch takes the first and answers it. The second is still out, so the read the first
    // asks as it settles waits.
    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      answers.get("ask-1")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.pending).toBe(false));
    expect(getInbox).toHaveBeenCalledTimes(1);

    // The first's event comes after its answer. It is the first's, and the read waits still.
    if (eventAfterAnswer > 0) await jump(eventAfterAnswer);
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    // Dispatch takes the second, whose event comes, and somebody asks another question meanwhile:
    // the read goes.
    served.rows = [
      issueAsk({ id: "ask-1", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-2", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-3" }),
    ];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));

    await act(async () => {
      answers.get("ask-2")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
}

// Dispatch can take a snooze later than its deadline: its hold lets the Inbox's reads go then,
// and the snooze is still out. Its event still comes once Dispatch takes it, here after its
// answer, and is still that snooze's. A snooze pressed after the deadline holds the Inbox until
// its own event: the late snooze's event, though it names no ask, ends no hold of the later one.
test("a snooze past its deadline takes its own event after its answer, and a read of the Inbox waits for the event of the snooze pressed after it", async () => {
  await onFakeClock(() => snoozePastDeadlineThenAnother(0));
});

// The page's live feed carries an event only once every write transaction open on Dispatch's
// Postgres instance before it has ended (the safe horizon of the event stream relay), so with the
// socket up all along a snooze's event can come seconds after its answer. It is still that
// snooze's, and ends no hold of the snooze pressed after it.
test("a snooze past its deadline takes its own event 5 s after its answer, and a read of the Inbox waits for the event of the snooze pressed after it", async () => {
  await onFakeClock(() => snoozePastDeadlineThenAnother(5_000));
});

/** How the row has Dispatch decide one snooze: answer it, or refuse it. */
interface SnoozeVerdict {
  readonly resolve: (answer: AskSnooze) => void;
  readonly reject: (refusal: unknown) => void;
}

/** A snooze route that answers or refuses each ask's snooze when the row says: each snooze's
 *  verdict, by ask id. */
function heldSnoozeVerdicts(): Map<string, SnoozeVerdict> {
  const verdicts = new Map<string, SnoozeVerdict>();
  answerAskSnoozes().mockImplementation((id) => {
    const verdict = Promise.withResolvers<AskSnooze>();
    verdicts.set(id, verdict);
    return verdict.promise;
  });
  return verdicts;
}

/** What Dispatch answers a snooze it refuses. */
const refusal = () =>
  new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until is too far" });

// Dispatch commits nothing of a snooze it refuses, so it publishes no event for it. The refused
// snooze's hold waits for none: the next snooze event is the one pressed after it, and ends that
// one's hold, so a read of the Inbox asked then goes.
test("a snooze Dispatch refuses waits for no event, and the next snooze event ends the hold of the snooze pressed after it", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const verdicts = heldSnoozeVerdicts();
  const { client, getInbox, hook } = renderBesideInbox(served, () => ({
    first: useAskSnooze("ask-1"),
    second: useAskSnooze("ask-2"),
  }));
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    act(() => hook.result.current.write.first.submit(UNTIL));
    act(() => hook.result.current.write.second.submit(UNTIL));
    await waitFor(() => expect([...verdicts.keys()].sort()).toEqual(["ask-1", "ask-2"]));

    // Dispatch refuses the first, and the read it asks as it settles waits for the second.
    await act(async () => {
      verdicts.get("ask-1")?.reject(refusal());
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.failed).toBe(true));
    expect(getInbox).toHaveBeenCalledTimes(1);

    // Dispatch takes the second, whose event comes, and somebody asks another question meanwhile:
    // the read goes.
    served.rows = [
      issueAsk({ id: "ask-1" }),
      issueAsk({ id: "ask-2", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-3" }),
    ];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));

    await act(async () => {
      verdicts.get("ask-2")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

// A refusal puts back the refused ask's own moment and nothing else. Another ask's snooze, pressed
// after it and taken while it was out, keeps the moment Dispatch took, though the read of the
// Inbox that would bring that moment is still to come: the cache as it stood at the refused press
// would bring that ask back out of Later.
test("a refused snooze puts back its own ask's moment alone, and keeps the moment of another ask Dispatch took while it was out", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const verdicts = heldSnoozeVerdicts();
  const { client, getInbox, hook } = renderBesideInbox(served, () => ({
    first: useAskSnooze("ask-1"),
    second: useAskSnooze("ask-2"),
  }));
  const reads = Promise.withResolvers<void>();
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    // Every read of the Inbox from here waits, so the cache holds what the writes made of it.
    getInbox.mockImplementation(async () => {
      await reads.promise;
      return served.rows;
    });
    act(() => hook.result.current.write.second.submit(UNTIL));
    await waitFor(() => expect([...verdicts.keys()]).toEqual(["ask-2"]));
    act(() => hook.result.current.write.first.submit(UNTIL));
    await waitFor(() => expect([...verdicts.keys()].sort()).toEqual(["ask-1", "ask-2"]));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      verdicts.get("ask-1")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.pending).toBe(false));
    await act(async () => {
      verdicts.get("ask-2")?.reject(refusal());
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.failed).toBe(true));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, null]);

    // The read then answers what Dispatch holds, which is the same.
    await act(async () => {
      reads.resolve();
      await settle();
    });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, null]);
  } finally {
    reads.resolve();
    hook.unmount();
    getInbox.mockRestore();
  }
});

/**
 * Has Dispatch take a first snooze whose answer is lost on the way back, and refuse the page's
 * retry of it, the snooze's moment having passed: a snooze is a `PUT`, which sends no key, so the
 * retry runs Dispatch's handler again. `retry` is how the page comes to try it again. A second
 * snooze is pressed meanwhile and stays out. That refusal says nothing of the attempt the page had
 * no answer to, so the first snooze's hold still waits for its event, which comes and ends no
 * hold of the second: a read of the Inbox waits for the second's own event.
 */
async function snoozeRefusedAfterLostAnswer(
  retry: (client: DispatchQueryClient) => Promise<void>
): Promise<void> {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const verdicts = heldSnoozeVerdicts();
  const { client, getInbox, hook } = renderBesideInbox(served, () => ({
    first: useAskSnooze("ask-1"),
    second: useAskSnooze("ask-2"),
  }));
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    // Signed in as the app's shell signs in on each load of the page.
    act(() => writesOf(client).signedIn("alice"));
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    act(() => hook.result.current.write.first.submit(UNTIL));
    await waitFor(() => expect([...verdicts.keys()]).toEqual(["ask-1"]));
    const firstAttempt = verdicts.get("ask-1");

    // Dispatch takes the first snooze, and its answer is lost on the way back.
    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      firstAttempt?.reject(
        new NetworkError("/api/v1/asks/ask-1/snooze", new TypeError("Failed to fetch"))
      );
      await settle();
    });
    // The reader snoozes the second ask, which stays out.
    act(() => hook.result.current.write.second.submit(UNTIL));
    await waitFor(() => expect(verdicts.has("ask-2")).toBe(true));

    // The page tries the first again, and Dispatch refuses the retry. The read the first asks as
    // it settles waits for the second.
    await retry(client);
    await waitFor(() => expect(verdicts.get("ask-1")).not.toBe(firstAttempt));
    await act(async () => {
      verdicts.get("ask-1")?.reject(refusal());
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.failed).toBe(true));
    expect(getInbox).toHaveBeenCalledTimes(1);

    // The first snooze's event comes. It is the first's, and the read waits still.
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    // Dispatch takes the second, whose event comes, and somebody asks another question
    // meanwhile: the read goes.
    served.rows = [
      issueAsk({ id: "ask-1", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-2", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-3" }),
    ];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));

    await act(async () => {
      verdicts.get("ask-2")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
}

// The page's own backoff tries the snooze again, in the same try.
test("a snooze refused after an attempt it had no answer to takes its own event, and a read of the Inbox waits for the event of the snooze pressed after it", async () => {
  await onFakeClock(() => snoozeRefusedAfterLostAnswer(() => jump(FIRST_BACKOFF_MS)));
});

// The session lapses while the page waits to try the snooze again, which stops that try, and the
// same person signs in again: the page takes the snooze up in a try of its own, whose first attempt
// is the one Dispatch refuses. The attempt it had no answer to was the earlier try's, and the
// refusal still says nothing of it.
test("a snooze refused after a lapse and a sign-in, its first attempt unanswered before the lapse, takes its own event, and a read of the Inbox waits for the event of the snooze pressed after it", async () => {
  await onFakeClock(() =>
    snoozeRefusedAfterLostAnswer(async (client) => {
      act(() => writesOf(client).signedIn(undefined));
      await settle();
      act(() => writesOf(client).signedIn("alice"));
      await settle();
    })
  );
});

// A bulk snooze waits for one snooze event for each ask, and Dispatch publishes none for an ask it
// refuses. So a bulk snooze of two asks, one refused, waits for one event: the snooze event after
// it is the one of a snooze pressed after the bulk snooze, and ends that one's hold.
test("a bulk snooze waits for no event of an ask Dispatch refused, and the next snooze event ends the hold of a snooze pressed after it", async () => {
  const served = {
    rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" }), issueAsk({ id: "ask-3" })],
  };
  const verdicts = heldSnoozeVerdicts();
  const { client, getInbox, hook } = renderBesideInbox(served, () => ({
    many: useAskSnoozeMany(),
    one: useAskSnooze("ask-3"),
  }));
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() =>
      expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null, null])
    );
    let submitted: Promise<{ failed: readonly AskSnoozeFailure[] }> | undefined;
    act(() => {
      submitted = hook.result.current.write.many.submit(["ask-1", "ask-2"], UNTIL);
    });
    await waitFor(() => expect([...verdicts.keys()].sort()).toEqual(["ask-1", "ask-2"]));
    act(() => hook.result.current.write.one.submit(UNTIL));
    await waitFor(() => expect([...verdicts.keys()].sort()).toEqual(["ask-1", "ask-2", "ask-3"]));

    // Dispatch refuses the first ask and takes the second. The read the bulk snooze asks once it
    // is decided waits for the later snooze.
    await act(async () => {
      verdicts.get("ask-1")?.reject(refusal());
      verdicts.get("ask-2")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    expect(await submitted).toEqual({
      failed: [{ askId: "ask-1", reason: "snoozed_until is too far", stopped: false }],
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, UNTIL, UNTIL]);

    // The second ask's event comes. The later snooze is still out, and the read waits.
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    // Dispatch takes the later snooze, whose event comes, and somebody asks another question
    // meanwhile: the read goes.
    served.rows = [
      issueAsk({ id: "ask-1" }),
      issueAsk({ id: "ask-2", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-3", snoozed_until: UNTIL }),
      issueAsk({ id: "ask-4" }),
    ];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(served.rows));

    await act(async () => {
      verdicts.get("ask-3")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.one.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(served.rows);
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

for (const { action, title } of [
  { action: "Retry", title: "Retry in Pending changes clears the row snooze's stopped note" },
  { action: "Discard", title: "Discard in Pending changes clears the row snooze's stopped note" },
] as const) {
  test(title, async () => {
    const served = { rows: [issueAsk({ id: "ask-1" })] };
    const snooze = answerAskSnoozes().mockRejectedValue(
      new NetworkError("/api/v1/me/asks/ask-1/snooze", new TypeError("Failed to fetch"))
    );
    const { client, getInbox, hook } = renderBesideInbox(served, () => useAskSnooze("ask-1"));
    try {
      await onFakeClock(async () => {
        act(() => hook.result.current.write.submit(UNTIL));
        await stopTheLateWrite(client);
        expect(hook.result.current.write.error).toContain("Dispatch has not confirmed the snooze");
        const writes = writesOf(client);
        const [row] = writes.rows();
        if (row?.status !== "refused") throw new Error("No stopped snooze");
        expect(row.refusal).toBeInstanceOf(SendStoppedError);

        if (action === "Retry") {
          const answer = Promise.withResolvers<AskSnooze>();
          snooze.mockReturnValueOnce(answer.promise);
          act(() => writes.retry(row.id));
          await tick(0);
          expect(writes.rows()).toEqual([
            expect.objectContaining({ id: row.id, status: "sending" }),
          ]);
          expect(hook.result.current.write.error).toBeUndefined();
          await act(async () => answer.resolve({ snoozed_until: UNTIL }));
        } else {
          act(() => expect(writes.discard(row.id)).toBe(true));
          expect(hook.result.current.write.error).toBeUndefined();
        }
        expect(hook.result.current.write.failed).toBe(false);
      });
    } finally {
      hook.unmount();
      getInbox.mockRestore();
      client.clear();
    }
  });
}

for (const { title, count, retry } of [
  {
    title: "a stopped write stays kept and Discard in Pending changes ends the bulk snooze note",
    count: 1,
    retry: false,
  },
  {
    title:
      "a stopped write stays kept and a Retry in Pending changes ends the bulk snooze note before its answer arrives",
    count: 1,
    retry: true,
  },
  {
    title:
      "a stopped write stays kept and Discard of one of three stopped snoozes in Pending changes counts two",
    count: 3,
    retry: false,
  },
]) {
  test(title, async () => {
    const served = {
      rows: Array.from({ length: count }, (_, index) => issueAsk({ id: `ask-${index + 1}` })),
    };
    const candidates = served.rows.map((ask): InboxListRow => ({ ask, kind: "ask" }));
    const rows = new Map(candidates.map((row) => [rowId(row), row]));
    const drawnIds = new Set(rows.keys());
    const { client, getInbox, hook } = renderBesideInbox(served, () =>
      useInboxSelection({
        asOf: undefined,
        candidates,
        drawnIds,
        filters: {},
        order: () => [...rows.keys()],
        rows,
        showDismissed: false,
      })
    );
    const snooze = answerAskSnoozes().mockRejectedValue(
      new NetworkError("/api/v1/me/asks/ask-1/snooze", new TypeError("Failed to fetch"))
    );
    try {
      await onFakeClock(async () => {
        act(() => hook.result.current.write.selectAll());
        const writes = writesOf(client);
        let submitted: Promise<void> | undefined;
        act(() => {
          submitted = hook.result.current.write.snoozePick(UNTIL);
        });
        await tick(SEND_DEADLINE_MS + 1_000);
        const late = writes.rows();
        expect(late).toHaveLength(count);
        act(() => {
          for (const row of late) {
            expect(row.status).toBe("late");
            expect(writes.stop(row.id)).toBe(true);
          }
        });
        await tick(60_000);
        await act(async () => submitted);
        const stopped = writes.rows();
        expect(stopped).toHaveLength(count);
        for (const row of stopped) {
          if (row.status !== "refused") throw new Error("No stopped snooze");
          expect(row.claimed).toBe(false);
          expect(row.refusal).toBeInstanceOf(SendStoppedError);
        }
        expect(hook.result.current.write.snoozeRefusal).toContain(
          `Dispatch has not confirmed the snooze of ${count} of ${count}`
        );
        const first = stopped[0];
        if (first === undefined) throw new Error("No stopped snooze");

        if (retry) {
          const answer = Promise.withResolvers<AskSnooze>();
          const before = snooze.mock.calls.length;
          snooze.mockReturnValueOnce(answer.promise);
          act(() => writes.retry(first.id));
          await tick(0);
          expect(hook.result.current.write.snoozeRefusal).toBeUndefined();
          expect(writes.rows()).toEqual([
            expect.objectContaining({ id: first.id, key: first.key, status: "sending" }),
          ]);
          expect(snooze).toHaveBeenCalledTimes(before + 1);
          await act(async () => answer.resolve({ snoozed_until: UNTIL }));
        } else {
          act(() => expect(writes.discard(first.id)).toBe(true));
          expect(writes.rows().map(({ id }) => id)).toEqual(stopped.slice(1).map(({ id }) => id));
          if (count === 3) {
            expect(hook.result.current.write.snoozeRefusal).toEqual(
              expect.stringContaining("Dispatch has not confirmed the snooze of 2 of 3")
            );
            act(() => {
              for (const row of stopped.slice(1)) expect(writes.discard(row.id)).toBe(true);
            });
          }
          expect(hook.result.current.write.snoozeRefusal).toBeUndefined();
          expect(writes.rows()).toEqual([]);
        }
      });
    } finally {
      hook.unmount();
      client.clear();
      getInbox.mockRestore();
    }
  });
}

// The reader's ask counts hold no row a snooze could
// patch on its press, so the Inbox number moves on the snooze's own answer as well as on its
// event. Each snooze, a row's own and a bulk one, reads the counts again once it settles, taken or
// refused, and not while it is out.
test("a settled snooze reads the reader's ask counts again, taken or refused, and a bulk one too", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const getAsksWaitingCount = spyOn(api, "getAsksWaitingCount").mockResolvedValue({ count: 1 });
  const taken = Promise.withResolvers<AskSnooze>();
  const snoozeAsk = answerAskSnoozes()
    .mockReturnValueOnce(taken.promise)
    .mockRejectedValueOnce(refusal())
    .mockResolvedValue({ snoozed_until: UNTIL });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <SnoozeWrites>{children}</SnoozeWrites>
    </QueryClientProvider>
  );
  const hook = renderHook(
    () => ({
      count: useQuery(asksWaitingCountQuery()).data,
      many: useAskSnoozeMany(),
      one: useAskSnooze("ask-1"),
    }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(hook.result.current.count).toBe(1));
    expect(getAsksWaitingCount).toHaveBeenCalledTimes(1);

    act(() => hook.result.current.one.submit(UNTIL));
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      await settle();
    });
    expect(getAsksWaitingCount).toHaveBeenCalledTimes(1);
    await act(async () => {
      taken.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(getAsksWaitingCount).toHaveBeenCalledTimes(2));

    act(() => hook.result.current.one.submit(UNTIL));
    await waitFor(() => expect(hook.result.current.one.failed).toBe(true));
    await waitFor(() => expect(getAsksWaitingCount).toHaveBeenCalledTimes(3));

    await act(async () => {
      await hook.result.current.many.submit(["ask-1", "ask-2"], UNTIL);
    });
    await waitFor(() => expect(getAsksWaitingCount).toHaveBeenCalledTimes(4));
  } finally {
    hook.unmount();
    getAsksWaitingCount.mockRestore();
  }
});

/** What a snooze a reload ended says after its request went out (S3), and before any did (S4):
 *  a `PUT` sends no key, so its Retry is the same change made again. */
const S3_SNOOZE =
  "Dispatch has not confirmed the snooze: it may have been saved. A Retry sends the same change again, which is the same however often it is made.";
const S4_SNOOZE =
  "Not sent: this page was closed before the snooze went out. A Retry sends the same change again, which is the same however often it is made.";

/** The row's snooze control beside the shell's Pending changes, as a page draws them over
 *  `client`, under the Inbox's snooze writes (`SnoozeWrites`). */
function snoozePage(client: QueryClient): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <SnoozeWrites>
          <SnoozeControl askId="ask-1" label="CORE-1" snoozedUntil={null} />
        </SnoozeWrites>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Snoozes the row until tomorrow morning, as the reader picks it from the control's list. */
async function snoozeTillTomorrow(): Promise<void> {
  await screen.findByLabelText("Snooze CORE-1");
  await pickIn(userEvent.setup(), () => screen.getByLabelText("Snooze CORE-1"), "Tomorrow");
}

/** What every polite status on the page says: the control's own one status, which says nothing
 *  while no write of its row is out (`SnoozeControl`). */
function statusWords(): (string | null)[] {
  return screen.queryAllByRole("status").map((status) => status.textContent);
}

// A snooze a reload interrupted before any request of it went out reached nothing: the control
// drawn for its row after the reload says it was not sent, as plain text, beside one Pending
// changes row of the same write with no alert of its own, and its Retry saves it, which takes
// both away once it lands.
test("nothing went out: a snooze a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry saves it", async () => {
  const snoozed = answerAskSnoozes();
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  // Another tab's sign-out holds alice's writes: the snooze keeps its request and sends nothing.
  beforeWrites.holdFor("alice");
  const first = render(snoozePage(before));
  let key = "";
  let kept: Record<string, unknown> = {};
  // The snooze the press asked for, as its request carries it.
  let asked: unknown;
  try {
    await snoozeTillTomorrow();
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(snoozed).not.toHaveBeenCalled();
    const row = beforeWrites.rows()[0];
    key = row?.key ?? "";
    asked = row === undefined ? undefined : beforeWrites.requestOf(row.id)?.body;
    expect(asked).toEqual({ snoozed_until: expect.any(String) });
    kept = keptWriteOf(key);
    expect(kept.carried).toBeNull();
    expect(kept.subject).toBe("snooze:ask-1");
  } finally {
    first.unmount();
    beforeWrites.clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(snoozePage(client));
  try {
    const note = await screen.findByText(S4_SNOOZE);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(statusWords()).toEqual([""]);
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(
        /^Not saved: Ask snoozed — this page was closed before it went out\./
      )
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<AskSnooze>();
    snoozed.mockImplementation(() => landed.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(snoozed).toHaveBeenCalledTimes(1));
    const [id, body, bounds] = snoozed.mock.calls[0] ?? [];
    expect(id).toBe("ask-1");
    expect(asked).toEqual(body);
    expect(bounds).toEqual(keyedAttempt);
    expect(bounds?.key).toBe(key);
    await act(async () => landed.resolve({ snoozed_until: UNTIL }));
    await waitFor(() => expect(screen.queryByText(S4_SNOOZE)).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A snooze a reload interrupted after its request went out may have been saved: the control
// says Dispatch has not confirmed it, as plain text, beside one Pending changes row of the same
// write with no alert of its own, and its Retry makes the same change again under the write's own
// key, which takes both away once it lands.
test("unknown outcome: a snooze a reload interrupted after its request went out says Dispatch has not confirmed it beside one Pending changes row with no alert, and its Retry keeps its key", async () => {
  const snoozed = answerAskSnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(snoozePage(before));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await snoozeTillTomorrow();
    await waitFor(() => expect(snoozed).toHaveBeenCalledTimes(1));
    key = snoozed.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
    expect(kept.carried).toBe("PUT");
    expect(kept.subject).toBe("snooze:ask-1");
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(snoozePage(client));
  try {
    const note = await screen.findByText(S3_SNOOZE);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(statusWords()).toEqual([""]);
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not confirmed: Ask snoozed — it may have been saved\./)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<AskSnooze>();
    snoozed.mockImplementation(() => landed.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(snoozed).toHaveBeenCalledTimes(2));
    expect(snoozed.mock.calls[1]?.[2].key).toBe(key);
    await act(async () => landed.resolve({ snoozed_until: UNTIL }));
    await waitFor(() => expect(screen.queryByText(S3_SNOOZE)).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A Retry pressed on the control's own kept snooze is a press in the page: where Dispatch refuses
// it, the control keeps its note of the snooze, which says Dispatch's refusal as the one alert,
// inside the control, while Pending changes still names the write with no alert of its own
// (b-c-refused-retry).
test("a kept snooze's refused own Retry is the control's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const snoozed = answerAskSnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(snoozePage(before));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await snoozeTillTomorrow();
    await waitFor(() => expect(snoozed).toHaveBeenCalledTimes(1));
    key = snoozed.mock.calls[0]?.[2].key ?? "";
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
        <SnoozeWrites>
          <div data-testid="snooze">
            <SnoozeControl askId="ask-1" label="CORE-1" snoozedUntil={null} />
          </div>
        </SnoozeWrites>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const control = screen.getByTestId("snooze");
    const note = await within(control).findByText(S3_SNOOZE);
    expect(screen.queryByRole("alert")).toBeNull();
    const refused = Promise.withResolvers<never>();
    snoozed.mockImplementation(() => refused.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(snoozed).toHaveBeenCalledTimes(2));
    const words = "this ask cannot be snoozed";
    await act(async () => {
      refused.reject(new ApiError(422, { code: "SNOOZE_INVALID", error: words }));
    });
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(control).toContainElement(alert);
    const corner = screen.getByTestId("pending-writes");
    expect(corner).not.toContainElement(alert);
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(within(corner).getByText(`Not saved: Ask snoozed — ${words}`)).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

/** A save of ask-1's snooze as the control makes one (`snooze:ask-1`), for page 1 of a reload
 *  (`keptBeforeReload`), which the test gives the save's request. */
const SNOOZE_SAVE = { label: "Ask snoozed", subject: "snooze:ask-1" } as const;

/** `useAskSnooze` of ask-1 over `client`, as the row's control draws it, under the Inbox's snooze
 *  writes (`SnoozeWrites`). */
function renderSnoozeOver(client: QueryClient) {
  return renderHook(() => useAskSnooze("ask-1"), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>
        <SnoozeWrites>{children}</SnoozeWrites>
      </QueryClientProvider>
    ),
  });
}

// A kept un-snooze a reload made again on its own, a moment after its press, holds the control
// while it is out, and the control's busy label says which way it goes from its request: it
// brings the row back (`null`), so the control says Un-snoozing…, not Snoozing….
test("a kept un-snooze a reload made again on its own is an un-snooze while it is out", async () => {
  const unsnoozed = answerAskUnsnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    ...SNOOZE_SAVE,
    request: askUnsnoozeRequest("ask-1"),
  });
  const resent = Promise.withResolvers<void>();
  unsnoozed.mockImplementation(() => resent.promise);
  window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
  const client = signedInClient();
  const writes = writesOf(client);
  writes.resume("alice");
  const hook = renderSnoozeOver(client);
  try {
    await waitFor(() => expect(unsnoozed).toHaveBeenCalledTimes(2));
    expect(writes.rows()).toMatchObject([{ key, resumed: true }]);
    expect(hook.result.current.pending).toBe(true);
    expect(hook.result.current.pendingUntil).toBeNull();
    await act(async () => resent.resolve());
    await waitFor(() => expect(hook.result.current.pending).toBe(false));
    expect(hook.result.current.pendingUntil).toBeUndefined();
  } finally {
    hook.unmount();
    writes.clear();
  }
});

// A kept un-snooze Pending changes made again (`Writes.retry`), not the control, is an un-snooze
// all the same while it is out: the control reads its direction from the write's own request.
test("a kept un-snooze Pending changes' Retry made again is an un-snooze while it is out", async () => {
  const unsnoozed = answerAskUnsnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    ...SNOOZE_SAVE,
    request: askUnsnoozeRequest("ask-1"),
  });
  const { client, writes } = reloadWith(key, kept);
  const hook = renderSnoozeOver(client);
  try {
    await waitFor(() => expect(hook.result.current.kept).toBeDefined());
    expect(hook.result.current.pending).toBe(false);
    const id = writes.rows()[0]?.id ?? 0;
    act(() => writes.retry(id));
    await waitFor(() => expect(unsnoozed).toHaveBeenCalledTimes(2));
    expect(hook.result.current.pending).toBe(true);
    expect(hook.result.current.pendingUntil).toBeNull();
  } finally {
    hook.unmount();
    writes.clear();
  }
});

// Each kept save says its own direction while it is out, read from its own request, never from
// the one made again before it: a kept un-snooze the control's Retry made again, then a kept
// snooze Pending changes made again, reads the moment the snooze saves.
test("a kept snooze made again after a kept un-snooze is a snooze to its own moment while it is out", async () => {
  const snoozed = answerAskSnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const unsnoozed = answerAskUnsnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const snooze = await keptBeforeReload({
    ...SNOOZE_SAVE,
    request: askSnoozeRequest("ask-1", UNTIL),
  });
  const unsnooze = await keptBeforeReload({
    ...SNOOZE_SAVE,
    request: askUnsnoozeRequest("ask-1"),
  });
  // Page 2 of a reload: both pressed longer ago than KEPT_SEND_RESUME_MS, the un-snooze last, so
  // the control shows it first.
  for (const [index, { key, kept }] of [snooze, unsnooze].entries()) {
    window.sessionStorage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        ...kept,
        pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 2_000 + index * 1_000,
      })
    );
  }
  const client = signedInClient();
  const writes = writesOf(client);
  writes.resume("alice");
  const hook = renderSnoozeOver(client);
  try {
    await waitFor(() => expect(hook.result.current.kept?.note).toContain("the un-snooze"));
    const landed = Promise.withResolvers<void>();
    unsnoozed.mockImplementation(() => landed.promise);
    act(() => hook.result.current.kept?.retry());
    await waitFor(() => expect(unsnoozed).toHaveBeenCalledTimes(2));
    expect(hook.result.current.pendingUntil).toBeNull();
    await act(async () => landed.resolve());
    await waitFor(() => expect(hook.result.current.kept?.note).toContain("the snooze"));
    expect(hook.result.current.pending).toBe(false);

    const id = writes.rows().find((row) => row.key === snooze.key)?.id ?? 0;
    act(() => writes.retry(id));
    await waitFor(() => expect(snoozed).toHaveBeenCalledTimes(2));
    expect(hook.result.current.pending).toBe(true);
    expect(hook.result.current.pendingUntil).toBe(UNTIL);
  } finally {
    hook.unmount();
    writes.clear();
  }
});
