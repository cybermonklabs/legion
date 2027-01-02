import { expect, jest, spyOn, test } from "bun:test";
import type { DispatchEvent, InboxRow } from "@legion/contracts";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import { jump, onFakeClock, realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerMyInbox, asInboxAnswers } from "../../__tests__/network";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import {
  type AskSnoozeMark,
  answerAskSnoozes,
  answerAskUnsnoozes,
  answerRoute,
} from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, askSnoozeRequest, type MyInboxRead, NetworkError } from "../../api/client";
import { inboxKey, inboxQuery, myInboxCountQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import { ACTION_BOUND_MS, pressLive, pressOfWrite } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { sameKeyRetryNote } from "../writes/write-words";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { issueAsk } from "./inbox-fixture";
import { SnoozeControl } from "./SnoozeControl";
import {
  type AskSnoozeFailure,
  type AskSnoozeState,
  useAskSnooze,
  useAskSnoozeMany,
  useAskSnoozeState,
} from "./useAskSnooze";

const UNTIL = "2026-11-20T09:00:00Z";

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

function snoozedUntil(rows: readonly InboxRow[] | undefined): (string | null)[] | undefined {
  return rows?.map((row) => row.snoozed_until);
}

test("a read of the Inbox asked while a snooze is out waits for its answer, and never brings the row back out of Snoozed", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" })] };
  const snooze = Promise.withResolvers<AskSnoozeMark>();
  const snoozeAsk = answerAskSnoozes().mockReturnValue(snooze.promise);
  const { client, getInbox, hook } = renderBesideInbox(served, () => useAskSnooze("ask-1"));
  try {
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null]));
    act(() => hook.result.current.write.submit(UNTIL));
    await waitFor(() =>
      expect(snoozeAsk).toHaveBeenCalledWith("ask-1", { snoozed_until: UNTIL }, keyedAttempt)
    );
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL]);

    await act(async () => {
      void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL]);

    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      snooze.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(1));
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

test("a read of the Inbox asked while a bulk snooze is out waits until the last of its asks is decided", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const answers = new Map<string, ReturnType<typeof Promise.withResolvers<AskSnoozeMark>>>();
  answerAskSnoozes().mockImplementation((id) => {
    const answer = Promise.withResolvers<AskSnoozeMark>();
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

    await act(async () => {
      void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      answers.get("ask-1")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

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

test("a read of the Inbox held behind a snooze goes on the snooze's own event, and shows a question asked meanwhile before its answer", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" })] };
  const snooze = Promise.withResolvers<AskSnoozeMark>();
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

    await act(async () => {
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    await act(async () => {
      hearLiveEvent(client, userStateEvent("bob", ["snoozed"]), "alice");
      hearLiveEvent(client, userStateEvent("alice", ["pinned"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL]);

    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));
    expect(hook.result.current.write.pending).toBe(true);

    await act(async () => {
      snooze.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

test("a read of the Inbox held behind a bulk snooze goes once as many snooze events as asks have come, and shows a question asked meanwhile before their answers", async () => {
  const served = { rows: [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })] };
  const answers = new Map<string, ReturnType<typeof Promise.withResolvers<AskSnoozeMark>>>();
  answerAskSnoozes().mockImplementation((id) => {
    const answer = Promise.withResolvers<AskSnoozeMark>();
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

    await act(async () => {
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      hearLiveEvent(client, userStateEvent("bob", ["snoozed"]), "alice");
      hearLiveEvent(client, userStateEvent("alice", ["pinned"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));
    expect(hook.result.current.write.pending).toBe(true);

    await act(async () => {
      answers.get("ask-1")?.resolve({ snoozed_until: UNTIL });
      answers.get("ask-2")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    expect(await submitted).toEqual({ failed: [] });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

function heldSnoozeAnswers(): Map<string, (answer: AskSnoozeMark) => void> {
  const answers = new Map<string, (answer: AskSnoozeMark) => void>();
  answerAskSnoozes().mockImplementation((id) => {
    const answer = Promise.withResolvers<AskSnoozeMark>();
    answers.set(id, answer.resolve);
    return answer.promise;
  });
  return answers;
}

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

    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));

    await act(async () => {
      answers.get("ask-1")?.({ snoozed_until: UNTIL });
      answers.get("ask-2")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.pending).toBe(false));
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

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

    served.rows = [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2", snoozed_until: UNTIL })];
    await act(async () => {
      answers.get("ask-2")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));

    await act(async () => {
      answers.get("ask-1")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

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

    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL, UNTIL]);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));

    await act(async () => {
      for (const answer of answers.values()) answer({ snoozed_until: UNTIL });
      await settle();
    });
    expect(await submitted).toEqual({ failed: [] });
    await waitFor(() => expect(hook.result.current.write.one.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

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

    await jump(SEND_DEADLINE_MS);
    act(() => hook.result.current.write.second.submit(UNTIL));
    await waitFor(() => expect([...answers.keys()]).toEqual(["ask-1", "ask-2"]));
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      answers.get("ask-1")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.pending).toBe(false));
    expect(getInbox).toHaveBeenCalledTimes(1);

    if (eventAfterAnswer > 0) await jump(eventAfterAnswer);
    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(snoozedUntil(hook.result.current.inbox)).toEqual([UNTIL, UNTIL]);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));

    await act(async () => {
      answers.get("ask-2")?.({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
}

test("a snooze past its deadline takes its own event after its answer, and a read of the Inbox waits for the event of the snooze pressed after it", async () => {
  await onFakeClock(() => snoozePastDeadlineThenAnother(0));
});

test("a snooze past its deadline takes its own event 5 s after its answer, and a read of the Inbox waits for the event of the snooze pressed after it", async () => {
  await onFakeClock(() => snoozePastDeadlineThenAnother(5_000));
});

interface SnoozeVerdict {
  readonly resolve: (answer: AskSnoozeMark) => void;
  readonly reject: (refusal: unknown) => void;
}

function heldSnoozeVerdicts(): Map<string, SnoozeVerdict> {
  const verdicts = new Map<string, SnoozeVerdict>();
  answerAskSnoozes().mockImplementation((id) => {
    const verdict = Promise.withResolvers<AskSnoozeMark>();
    verdicts.set(id, verdict);
    return verdict.promise;
  });
  return verdicts;
}

const refusal = () =>
  new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until is too far" });

const refusalBeforeKey = () =>
  new ApiError(403, { code: "FORBIDDEN", error: "not yours" }, undefined, undefined, true);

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

    await act(async () => {
      verdicts.get("ask-1")?.reject(refusal());
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.failed).toBe(true));
    expect(getInbox).toHaveBeenCalledTimes(1);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));

    await act(async () => {
      verdicts.get("ask-2")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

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
    act(() => writesOf(client).signedIn("alice"));
    await waitFor(() => expect(snoozedUntil(hook.result.current.inbox)).toEqual([null, null]));
    act(() => hook.result.current.write.first.submit(UNTIL));
    await waitFor(() => expect([...verdicts.keys()]).toEqual(["ask-1"]));
    const firstAttempt = verdicts.get("ask-1");

    served.rows = [issueAsk({ id: "ask-1", snoozed_until: UNTIL }), issueAsk({ id: "ask-2" })];
    await act(async () => {
      firstAttempt?.reject(
        new NetworkError("/api/v2/me/marks/ask/ask-1", new TypeError("Failed to fetch"))
      );
      await settle();
    });
    act(() => hook.result.current.write.second.submit(UNTIL));
    await waitFor(() => expect(verdicts.has("ask-2")).toBe(true));

    await retry(client);
    await waitFor(() => expect(verdicts.get("ask-1")).not.toBe(firstAttempt));
    await act(async () => {
      verdicts.get("ask-1")?.reject(refusalBeforeKey());
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.first.failed).toBe(true));
    expect(getInbox).toHaveBeenCalledTimes(1);

    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));

    await act(async () => {
      verdicts.get("ask-2")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.second.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
}

test("a snooze refused before its key, after an attempt it had no answer to, takes its own event, and a read of the Inbox waits for the event of the snooze pressed after it", async () => {
  await onFakeClock(() => snoozeRefusedAfterLostAnswer(() => jump(FIRST_BACKOFF_MS)));
});

test("a snooze refused before its key after a lapse and a sign-in, its first attempt unanswered before the lapse, takes its own event, and a read of the Inbox waits for the event of the snooze pressed after it", async () => {
  await onFakeClock(() =>
    snoozeRefusedAfterLostAnswer(async (client) => {
      act(() => writesOf(client).signedIn(undefined));
      await settle();
      act(() => writesOf(client).signedIn("alice"));
      await settle();
    })
  );
});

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

    await act(async () => {
      hearLiveEvent(client, userStateEvent("alice", ["snoozed"]), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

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
    await waitFor(() => expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows)));

    await act(async () => {
      verdicts.get("ask-3")?.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(hook.result.current.write.one.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.inbox).toEqual(asInboxAnswers(served.rows));
  } finally {
    hook.unmount();
    getInbox.mockRestore();
  }
});

test("a settled snooze reads the reader's ask counts again, taken or refused, and a bulk one too", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation((query) =>
    answerMyInbox(query, 1)
  );
  const taken = Promise.withResolvers<AskSnoozeMark>();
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
      count: useQuery(myInboxCountQuery()).data?.asks_waiting,
      many: useAskSnoozeMany(),
      one: useAskSnooze("ask-1"),
    }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(hook.result.current.count).toBe(1));
    expect(getMyInbox).toHaveBeenCalledTimes(1);

    act(() => hook.result.current.one.submit(UNTIL));
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      await settle();
    });
    expect(getMyInbox).toHaveBeenCalledTimes(1);
    await act(async () => {
      taken.resolve({ snoozed_until: UNTIL });
      await settle();
    });
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(2));

    act(() => hook.result.current.one.submit(UNTIL));
    await waitFor(() => expect(hook.result.current.one.failed).toBe(true));
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(3));

    await act(async () => {
      await hook.result.current.many.submit(["ask-1", "ask-2"], UNTIL);
    });
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(4));
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

const S3_SNOOZE = `Dispatch has not confirmed the snooze: it may have been saved. ${sameKeyRetryNote("saved")}`;
const S4_SNOOZE = `Not sent: this page was closed before the snooze went out. ${sameKeyRetryNote("saved")}`;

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

async function snoozeTillTomorrow(): Promise<void> {
  await screen.findByLabelText("Snooze CORE-1");
  await pickIn(userEvent.setup(), () => screen.getByLabelText("Snooze CORE-1"), "Tomorrow");
}

function statusWords(): (string | null)[] {
  return screen.queryAllByRole("status").map((status) => status.textContent);
}

test("nothing went out: a snooze a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry saves it", async () => {
  const snoozed = answerAskSnoozes();
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(snoozePage(before));
  let key = "";
  let kept: Record<string, unknown> = {};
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
    const landed = Promise.withResolvers<AskSnoozeMark>();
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
    expect(kept.carried).toBe("PATCH");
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
    const landed = Promise.withResolvers<AskSnoozeMark>();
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

const SNOOZE_SAVE = { label: "Ask snoozed", subject: "snooze:ask-1" } as const;

function renderSnoozeOver(client: QueryClient) {
  return renderHook(() => useAskSnooze("ask-1"), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>
        <SnoozeWrites>{children}</SnoozeWrites>
      </QueryClientProvider>
    ),
  });
}

test("a kept un-snooze a reload made again on its own is an un-snooze while it is out", async () => {
  const unsnoozed = answerAskUnsnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    ...SNOOZE_SAVE,
    request: askSnoozeRequest("ask-1", null),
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

const KEPT_UNSNOOZES = [
  { kept: "a kept un-snooze", request: askSnoozeRequest("ask-1", null) },
  {
    kept: "an un-snooze a page kept with the old address",
    request: { method: "DELETE", path: "/api/v1/me/asks/ask-1/snooze" },
  },
] as const;

for (const { kept: name, request } of KEPT_UNSNOOZES) {
  test(`${name} says so, and Pending changes' Retry made again is an un-snooze while it is out`, async () => {
    const unsnoozed = answerRoute<() => Promise<unknown>>(request.method, request.path);
    unsnoozed.mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await keptBeforeReload({ ...SNOOZE_SAVE, request });
    const { client, writes } = reloadWith(key, kept);
    const hook = renderSnoozeOver(client);
    try {
      await waitFor(() => expect(hook.result.current.kept?.note).toContain("the un-snooze"));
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
}

test("a kept snooze made again after a kept un-snooze is a snooze to its own moment while it is out", async () => {
  const snoozed = answerAskSnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const unsnoozed = answerAskUnsnoozes().mockImplementation(() => new Promise<never>(() => {}));
  const snooze = await keptBeforeReload({
    ...SNOOZE_SAVE,
    request: askSnoozeRequest("ask-1", UNTIL),
  });
  const unsnooze = await keptBeforeReload({
    ...SNOOZE_SAVE,
    request: askSnoozeRequest("ask-1", null),
  });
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
    act(() => hook.result.current.kept?.retry?.());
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

test.each([
  ["lands", () => Promise.resolve({ snoozed_until: UNTIL }), true],
  ["gets no answer", () => Promise.reject(new SendStoppedError()), true],
  [
    "is refused by Dispatch",
    () => Promise.reject(new ApiError(400, { code: "SNOOZE_INPUT", error: "too far" })),
    false,
  ],
] as const)(
  "the press of a Snooze of the marked questions, where each %s, lasts as its own read of the Inbox allows",
  async (_ends, answer, lasts) => {
    jest.useFakeTimers();
    const snoozeAsk = answerAskSnoozes().mockImplementation(answer);
    const reread = Promise.withResolvers<InboxRow[]>();
    const rows = [issueAsk({ id: "ask-1" }), issueAsk({ id: "ask-2" })];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
    function Bar(): ReactNode {
      const inbox = useQuery(inboxQuery());
      const snooze = useAskSnoozeMany();
      const submit = () => void snooze.submit(["ask-1", "ask-2"], UNTIL);
      return (
        <main>
          <p>{inbox.data?.length}</p>
          <button {...heldPress(false, submit)} type="button">
            Snooze
          </button>
        </main>
      );
    }
    const view = render(
      <QueryClientProvider client={client}>
        <Bar />
      </QueryClientProvider>
    );
    try {
      await tick(0);
      getInbox.mockReturnValue(reread.promise);
      const reads = getInbox.mock.calls.length;
      act(() => screen.getByRole("button", { name: "Snooze" }).focus());
      await userOnFakeClock().keyboard("{Enter}");
      const press = pressOfWrite();
      expect(pressLive(press)).toBe(true);
      await tick(ACTION_BOUND_MS + 10_000, 5_000);
      expect(snoozeAsk).toHaveBeenCalledTimes(2);
      expect(getInbox.mock.calls.length).toBeGreaterThan(reads);
      expect(pressLive(press)).toBe(lasts);
      await act(async () => reread.resolve(rows));
      await tick(ACTION_BOUND_MS + 10_000, 5_000);
      expect(pressLive(press)).toBe(false);
    } finally {
      disarm();
      view.unmount();
      client.clear();
      getInbox.mockRestore();
      snoozeAsk.mockRestore();
      realClock();
    }
  }
);

function myInboxOf(rows: readonly InboxRow[]): MyInboxRead {
  return {
    answer: {
      counts: { asks_waiting: 0, by_type: {}, needs_you: 0, threads_unread: 0 },
      items: rows.map((ask) => ({ ask, at: ask.created_at, kind: "ask", type: "question" })),
      total: rows.length,
    },
    asOf: "2026-11-19T09:00:00Z",
  } as unknown as MyInboxRead;
}

function renderSnoozeState(client: QueryClient) {
  return renderHook(() => useAskSnoozeState("ask-1", true, undefined), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
}

test("where no list of the Inbox is read, the snooze state reads the reader's own list once and is ready from it", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(
    myInboxOf([issueAsk({ id: "ask-1", snoozed_until: UNTIL })])
  );
  const hook = renderSnoozeState(client);
  try {
    expect(hook.result.current).toEqual({ state: "loading" });
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: UNTIL }));
    expect(getMyInbox.mock.calls).toEqual([[{}]]);
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

test("where the reader's own read of the Inbox fails, the snooze state offers no Snooze and does not stay loading", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const getMyInbox = spyOn(api, "getMyInbox").mockRejectedValue(
    new ApiError(503, { code: "OVERLOADED", error: "unavailable" })
  );
  const hook = renderSnoozeState(client);
  try {
    await waitFor(() => expect(hook.result.current).toEqual({ state: "unlisted" }));
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

test("beside the list of the Assignee filter in force, the snooze state reads no list of its own: an ask that list lacks is unlisted, and one it holds is ready", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(myInboxOf([]));
  client.setQueryData(inboxQuery("anyone").queryKey, [issueAsk({ id: "ask-2" })]);
  const hook = renderSnoozeState(client);
  try {
    expect(hook.result.current).toEqual({ state: "unlisted" });
    act(() => {
      client.setQueryData(inboxQuery("anyone").queryKey, [
        issueAsk({ id: "ask-2" }),
        issueAsk({ id: "ask-1", snoozed_until: UNTIL }),
      ]);
    });
    expect(hook.result.current).toEqual({ state: "ready", until: UNTIL });
    expect(getMyInbox).not.toHaveBeenCalled();
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

test("the reader's own list, out of date while nothing on the page read it, is read again once the snooze state mounts, and a list not out of date is not", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(
    myInboxOf([issueAsk({ id: "ask-1", snoozed_until: UNTIL })])
  );
  client.setQueryData(inboxQuery().queryKey, [issueAsk({ id: "ask-1" })]);
  const fresh = renderSnoozeState(client);
  try {
    expect(fresh.result.current).toEqual({ state: "ready", until: null });
    await afterFrameAndTasks();
    expect(getMyInbox, "the reads of a list not out of date").not.toHaveBeenCalled();
  } finally {
    fresh.unmount();
  }
  await client.invalidateQueries({ queryKey: inboxKey });
  expect(getMyInbox, "the reads of an out of date list nothing reads").not.toHaveBeenCalled();
  const hook = renderSnoozeState(client);
  try {
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: UNTIL }));
    expect(getMyInbox.mock.calls).toEqual([[{}]]);
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

test("a list of another filter that nothing shows stands in for the reader's own list while it is not out of date, and once it is, the own list is read", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(
    myInboxOf([issueAsk({ id: "ask-1", snoozed_until: UNTIL })])
  );
  client.setQueryData(inboxQuery("anyone").queryKey, [issueAsk({ id: "ask-1" })]);
  const fresh = renderSnoozeState(client);
  try {
    expect(fresh.result.current).toEqual({ state: "ready", until: null });
    await afterFrameAndTasks();
    expect(getMyInbox, "the reads beside a list not out of date").not.toHaveBeenCalled();
  } finally {
    fresh.unmount();
  }
  await client.invalidateQueries({ queryKey: inboxKey });
  expect(getMyInbox, "the reads of an out of date list nothing shows").not.toHaveBeenCalled();
  const hook = renderSnoozeState(client);
  try {
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: UNTIL }));
    expect(getMyInbox.mock.calls).toEqual([[{}]]);
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

test("the reader's own list, out of date while nothing read it, gives its row from the first drawing while the snooze state reads it again", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const read = Promise.withResolvers<MyInboxRead>();
  const getMyInbox = spyOn(api, "getMyInbox").mockReturnValue(read.promise);
  client.setQueryData(inboxQuery().queryKey, [issueAsk({ id: "ask-1" })]);
  await client.invalidateQueries({ queryKey: inboxKey });
  const drawings: AskSnoozeState[] = [];
  const hook = renderHook(
    () => {
      const state = useAskSnoozeState("ask-1", true, undefined);
      drawings.push(state);
      return state;
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(1));
    expect(drawings, "the drawings while the read is out").toEqual(
      drawings.map(() => ({ state: "ready", until: null }))
    );
    expect(drawings.length).toBeGreaterThan(0);
    await act(async () =>
      read.resolve(myInboxOf([issueAsk({ id: "ask-1", snoozed_until: UNTIL })]))
    );
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: UNTIL }));
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

test("a list of another filter that goes out of date while the snooze state is mounted makes it read the reader's own list", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(
    myInboxOf([issueAsk({ id: "ask-1", snoozed_until: UNTIL })])
  );
  client.setQueryData(inboxQuery("anyone").queryKey, [issueAsk({ id: "ask-1" })]);
  const hook = renderSnoozeState(client);
  try {
    expect(hook.result.current).toEqual({ state: "ready", until: null });
    await afterFrameAndTasks();
    expect(getMyInbox, "the reads beside a list not out of date").not.toHaveBeenCalled();
    await act(() => client.invalidateQueries({ queryKey: inboxKey }));
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: UNTIL }));
    expect(getMyInbox.mock.calls).toEqual([[{}]]);
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

test.each(["cancelled", "failed"] as const)(
  "a list of another filter whose read was %s stands in for no list: the snooze state reads the reader's own list",
  async (ending) => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(
      myInboxOf([issueAsk({ id: "ask-1", snoozed_until: UNTIL })])
    );
    const { queryKey } = inboxQuery("anyone");
    if (ending === "failed") {
      await client.prefetchQuery({ queryFn: () => Promise.reject(new Error("refused")), queryKey });
    } else {
      void client.prefetchQuery({ queryFn: () => new Promise<InboxRow[]>(() => {}), queryKey });
      await client.cancelQueries({ queryKey });
    }
    expect(client.getQueryState(queryKey)).toMatchObject({
      data: undefined,
      status: ending === "failed" ? "error" : "pending",
    });
    const hook = renderSnoozeState(client);
    try {
      await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: UNTIL }));
      expect(getMyInbox.mock.calls).toEqual([[{}]]);
    } finally {
      hook.unmount();
      getMyInbox.mockRestore();
    }
  }
);

test("the reader's own list read after a list of another filter decides the snooze state, also where it no longer holds the ask", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(myInboxOf([]));
  client.setQueryData(
    inboxQuery("anyone").queryKey,
    [issueAsk({ id: "ask-1", snoozed_until: UNTIL })],
    { updatedAt: 1_000 }
  );
  client.setQueryData(inboxQuery().queryKey, [], { updatedAt: 2_000 });
  const fresh = renderSnoozeState(client);
  try {
    expect(fresh.result.current, "beside an older list of another filter").toEqual({
      state: "unlisted",
    });
    await afterFrameAndTasks();
    expect(getMyInbox).not.toHaveBeenCalled();
  } finally {
    fresh.unmount();
  }
  client.removeQueries({ exact: true, queryKey: inboxQuery().queryKey });
  await client.invalidateQueries({ queryKey: inboxKey });
  const hook = renderSnoozeState(client);
  try {
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(hook.result.current, "beside an out of date list of another filter").toEqual({
        state: "unlisted",
      })
    );
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

test("where two lists of the Inbox hold the ask, the snooze state takes the row of the list read last", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(myInboxOf([]));
  const later = "2026-11-21T09:00:00Z";
  client.setQueryData(
    inboxQuery("anyone").queryKey,
    [issueAsk({ id: "ask-1", snoozed_until: UNTIL })],
    { updatedAt: 1_000 }
  );
  client.setQueryData(inboxQuery("alice").queryKey, [issueAsk({ id: "ask-1" })], {
    updatedAt: 2_000,
  });
  const hook = renderSnoozeState(client);
  try {
    expect(hook.result.current, "the un-snoozed row read last").toEqual({
      state: "ready",
      until: null,
    });
    act(() => {
      client.setQueryData(
        inboxQuery("anyone").queryKey,
        [issueAsk({ id: "ask-1", snoozed_until: later })],
        { updatedAt: 3_000 }
      );
    });
    expect(hook.result.current, "the snoozed row read last").toEqual({
      state: "ready",
      until: later,
    });
    expect(getMyInbox).not.toHaveBeenCalled();
  } finally {
    hook.unmount();
    getMyInbox.mockRestore();
  }
});

function SnoozedQuestion(): ReactNode {
  const until = useQuery(inboxQuery()).data?.[0]?.snoozed_until ?? null;
  return <SnoozeControl askId="ask-1" label="CORE-1" snoozedUntil={until} />;
}

function drawSnoozed(before: string | null) {
  const served = { rows: [issueAsk({ id: "ask-1", snoozed_until: before })] };
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served.rows);
  let saved = Promise.withResolvers<AskSnoozeMark>();
  answerAskSnoozes().mockImplementation(() => saved.promise);
  answerAskUnsnoozes().mockImplementation(() => saved.promise);
  const client = signedInClient();
  client.setQueryData(inboxQuery().queryKey, served.rows);
  const stopFixup = emulateChromiumFocusFixup();
  const user = userEvent.setup();
  const page = render(
    <main tabIndex={-1}>
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SnoozeWrites>
            <SnoozedQuestion />
          </SnoozeWrites>
        </QueryClientProvider>
      </MemoryRouter>
      <button type="button">Elsewhere</button>
    </main>
  );
  const answer = (end: () => void) =>
    act(async () => {
      end();
      saved = Promise.withResolvers<AskSnoozeMark>();
      await afterFrameAndTasks();
    });
  return {
    end: () => {
      page.unmount();
      stopFixup();
      getInbox.mockRestore();
    },
    press: async (control: HTMLElement, keys: readonly string[]) => {
      act(() => control.focus());
      for (const key of keys) {
        await user.keyboard(key);
        await act(afterFrameAndTasks);
      }
    },
    refuse: () =>
      answer(() =>
        saved.reject(new ApiError(422, { code: "SNOOZE_INVALID", error: "this ask is held" }))
      ),
    save: (until: string | null) => {
      served.rows = [issueAsk({ id: "ask-1", snoozed_until: until })];
      return answer(() => saved.resolve({ snoozed_until: until ?? undefined }));
    },
  };
}

const SNOOZE_PRESSES = [
  {
    act: "snooze",
    after: UNTIL,
    before: null,
    keys: ["{Enter}", "Tomorrow", "{Enter}"],
    name: "Snooze CORE-1",
    taken: "Un-snooze CORE-1",
  },
  {
    act: "un-snooze",
    after: null,
    before: UNTIL,
    keys: ["{Enter}"],
    name: "Un-snooze CORE-1",
    taken: "Snooze CORE-1",
  },
];

for (const { act: pressed, keys, name, after, before, taken } of SNOOZE_PRESSES) {
  test(`after a saved ${pressed}, the control that takes the pressed one's place has its focus, and a focus elsewhere stays`, async () => {
    const drawn = drawSnoozed(before);
    try {
      await drawn.press(screen.getByLabelText(name), keys);
      await drawn.save(after);
      expect(await screen.findByLabelText(taken)).toHaveFocus();
    } finally {
      drawn.end();
    }
    const again = drawSnoozed(before);
    try {
      await again.press(screen.getByLabelText(name), keys);
      const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
      act(() => elsewhere.focus());
      await again.save(after);
      await screen.findByLabelText(taken);
      expect(elsewhere).toHaveFocus();
    } finally {
      again.end();
    }
  });

  test.each(["Discard", "Retry"])(
    `%s of a refused ${pressed} takes its notice away and leaves the focus on a control that stays`,
    async (button) => {
      const { end, press, refuse, save } = drawSnoozed(before);
      try {
        await press(screen.getByLabelText(name), keys);
        await refuse();
        await press(screen.getByRole("button", { name: button }), ["{Enter}"]);
        expect(screen.queryByRole("alert")).toBeNull();
        expect(screen.getByRole("button", { name: "Elsewhere" })).toHaveFocus();
        if (button === "Discard") return;
        await save(after);
        await screen.findByLabelText(taken);
        expect(screen.getByRole("button", { name: "Elsewhere" })).toHaveFocus();
      } finally {
        end();
      }
    }
  );
}
