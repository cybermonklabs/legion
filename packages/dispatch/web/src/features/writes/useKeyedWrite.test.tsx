import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import {
  onlineManager,
  type QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { keptTab, keptWrites } from "../../__tests__/kept-sends-harness";
import { renderOnQueue } from "../../__tests__/query-provider";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  answerAskRequest,
  api,
  NetworkError,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Ask } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS, SendStoppedError } from "./keyed-write";
import { type KeyedWriteResult, stoppedNote, useKeyedWrite } from "./useKeyedWrite";
import { KEPT_SEND_RESUME_MS } from "./write-storage";
import { defineWriteKind, plainWrite, type Writes, writesOf } from "./write-store";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const refusal = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
const verdict = new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });

/** What a surface does once its write settles, where a test counts it: its rollback (`onError`)
 *  and its landing (`onSuccess`). */
interface AnswerWriteSettled {
  readonly onError?: () => void;
  readonly onSuccess?: (data: unknown) => void;
}

/** A surface's write of an answer, as `AskCard`'s form makes it. */
function useAnswerWrite(settled: AnswerWriteSettled = {}) {
  return useKeyedWrite({
    inline: true,
    label: () => "Answer to “Ship?”",
    ...settled,
    method: "POST",
    write: (input: { selected: string[] }, bounds) =>
      api.answerAsk("ask-1", { expected_edited_at: null, ...input }, bounds),
  });
}

function renderAnswerWrite(settled: AnswerWriteSettled = {}) {
  return renderOnQueue(() => useAnswerWrite(settled));
}

/** The same write of an answer, but one the shell's pending writes show, with their Retry, once
 *  the reader stopped it, as they show a header's pin: its surface shows no refusal itself. */
function renderShownAnswerWrite() {
  return renderOnQueue(() =>
    useKeyedWrite({
      label: () => "Answer to “Ship?”",
      method: "POST",
      write: (input: { selected: string[] }, bounds) =>
        api.answerAsk("ask-1", { expected_edited_at: null, ...input }, bounds),
    })
  );
}

/** A surface's write whose variables are a string - a document's corrected title, as
 *  `CorrectTitle` makes it - over one app's queue. */
function renderRenameWrite() {
  return renderOnQueue(() =>
    useKeyedWrite({
      inline: true,
      label: (name: string) => `Rename to ${name}`,
      method: "PATCH",
      write: (name: string, bounds) => api.renameArtifact("artifact-1", { name }, bounds),
    })
  );
}

// Decision 3: a write the reader stopped may have reached Dispatch, so its Retry - the surface's
// own Retry of that very press (`retry`) - goes under its own key, and Dispatch answers it with
// what the first did. After Dispatch's own refusal the Retry is a new press under a new key, since
// Dispatch would answer the old one with that refusal for a day.
test("a surface's Retry keeps the key after Stop trying, and takes a new one after Dispatch refused", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const { client, hook } = renderAnswerWrite();

  try {
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await stopTheLateWrite(client);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    const stoppedKey = answerAsk.mock.calls[0]?.[2]?.key;

    // Retry after the stop: the same press, under the same key.
    answerAsk.mockRejectedValueOnce(verdict);
    act(() => hook.result.current.retry());
    await tick(0);
    expect(answerAsk.mock.calls.at(-1)?.[2]?.key).toBe(stoppedKey);
    expect(hook.result.current.error).toBe(verdict);

    // Retry after Dispatch's refusal: a press of its own.
    answerAsk.mockResolvedValueOnce({ id: "ask-1" } as never);
    act(() => hook.result.current.retry());
    await tick(0);
    expect(answerAsk.mock.calls.at(-1)?.[2]?.key).not.toBe(stoppedKey);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    tab.close();
    realClock();
  }
});

// A press the reader stopped belongs to the press that made it, not to the values it carried:
// only a Retry of that press reaches it, the surface's own or the shell's. So an action the reader
// takes later - a form's submit, a chip's Approve - is a press of its own under a key of its own,
// however alike the two read, and Dispatch decides it rather than answering with what the stopped
// press did. A press between the two does not come into it: the stopped press is held until a
// Retry makes it again.
test("a later press built afresh from equal values takes a key of its own", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const { client, hook } = renderAnswerWrite();

  try {
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await stopTheLateWrite(client);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    const stoppedKey = answerAsk.mock.calls[0]?.[2]?.key;

    // Another answer of this surface, which lands.
    answerAsk.mockResolvedValueOnce({ id: "ask-1" } as never);
    act(() => hook.result.current.mutate({ selected: ["Hold"] }));
    await tick(0);
    expect(hook.result.current.isSuccess).toBe(true);

    // "Ship" again, as the form builds it: the same values, a new press.
    answerAsk.mockResolvedValueOnce({ id: "ask-1" } as never);
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await tick(0);
    const key = answerAsk.mock.calls.at(-1)?.[2]?.key;
    expect(key).not.toBe(stoppedKey);
    expect(key).not.toBe(answerAsk.mock.calls.at(-2)?.[2]?.key);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    tab.close();
    realClock();
  }
});

// The other half of that rule: a surface with more than one press out names the stopped press
// its refusal is about (`stopped`) and makes that press again by the handle it was given
// (`again`), and that press goes out under the key its attempts went out under - Dispatch may
// have taken it, and answers the key with what it did there.
test("the press `stopped` handed back, made again, goes under its own key", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const { client, hook } = renderAnswerWrite();

  try {
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await stopTheLateWrite(client);
    const stoppedKey = answerAsk.mock.calls[0]?.[2]?.key;

    const stopped = hook.result.current.stopped((variables) => variables.selected[0] === "Ship");
    if (stopped === undefined) {
      throw new Error("the hook held no stopped press to make again");
    }
    answerAsk.mockRejectedValueOnce(verdict);
    act(() => hook.result.current.again(stopped));
    await tick(0);

    expect(answerAsk.mock.calls.at(-1)?.[2]?.key).toBe(stoppedKey);
    expect(hook.result.current.error).toBe(verdict);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    tab.close();
    realClock();
  }
});

// The shell's Retry makes a stopped press again under its key, outside the surface's hook
// (`Writes.retry`), for a write the shell shows: one its surface does not show the refusal of
// itself, as a header's pin. Once it lands, the hook holds that press no longer and its newest
// press no longer ends stopped: the surface's note that Dispatch has not confirmed it goes, and
// its own Retry has nothing to make again.
test("a stopped press the store's Retry lands is the hook's stopped press no longer", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const { client, hook } = renderShownAnswerWrite();

  try {
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await stopTheLateWrite(client);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    const stoppedKey = answerAsk.mock.calls[0]?.[2]?.key;
    const tries = answerAsk.mock.calls.length;
    const [row, ...more] = writesOf(client).rows();
    expect(row?.key, "the shell shows no stopped write to retry").toBe(stoppedKey);
    expect(more).toEqual([]);

    answerAsk.mockResolvedValueOnce({ id: "ask-1" } as never);
    act(() => writesOf(client).retry(row?.id ?? 0));
    await tick(0);

    expect(answerAsk.mock.calls.length).toBe(tries + 1);
    expect(answerAsk.mock.calls.at(-1)?.[2]?.key).toBe(stoppedKey);
    expect(writesOf(client).rows(), "the store's Retry did not land").toEqual([]);
    expect(hook.result.current.error, "the landed press still ends stopped").toBeNull();
    expect(hook.result.current.method).toBeUndefined();
    expect(
      hook.result.current.stopped(() => true),
      "the hook still holds the landed press"
    ).toBe(undefined);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    tab.close();
    realClock();
  }
});

test("a stopped write stays kept and Discard in Pending changes ends the surface's stopped note", async () => {
  function Surface() {
    const write = useAnswerWrite();
    const note = stoppedNote(write, "the answer", "sent");
    return (
      <>
        <button onClick={() => write.mutate({ selected: ["Ship"] })} type="button">
          Answer
        </button>
        {note === undefined ? null : (
          <p role="alert">
            {note}{" "}
            <button onClick={write.retry} type="button">
              Retry
            </button>
          </p>
        )}
      </>
    );
  }
  jest.useFakeTimers();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const client = new DispatchQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <QueryClientProvider client={client}>
      <Surface />
    </QueryClientProvider>
  );
  try {
    await userOnFakeClock().click(screen.getByRole("button", { name: "Answer" }));
    await stopTheLateWrite(client);
    const writes = writesOf(client);
    const [row] = writes.rows();
    expect(row).toMatchObject({
      claimed: false,
      status: "refused",
    });
    expect(row?.status === "refused" && row.refusal).toBeInstanceOf(SendStoppedError);
    expect(keptWrites()).toEqual([`dispatch.write:${row?.key}`]);
    expect(screen.getByRole("alert")).toHaveTextContent("Dispatch has not confirmed");
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();

    act(() => expect(writes.discard(row?.id ?? 0)).toBe(true));
    await tick(0);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(keptWrites()).toEqual([]);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    realClock();
  }
});

test("a stopped write stays kept and Discard in Pending changes resets the hook that made it", async () => {
  jest.useFakeTimers();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const { client, hook } = renderAnswerWrite();
  const writes = writesOf(client);
  try {
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await stopTheLateWrite(client);
    const [row] = writes.rows();
    expect(row).toMatchObject({ claimed: false, status: "refused" });
    expect(keptWrites()).toEqual([`dispatch.write:${row?.key}`]);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    expect(hook.result.current.stopped(() => true)).toBeDefined();

    act(() => expect(writes.discard(row?.id ?? 0)).toBe(true));
    await tick(0);
    expect(hook.result.current.status).toBe("idle");
    expect(hook.result.current.stopped(() => true)).toBeUndefined();
    expect(keptWrites()).toEqual([]);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    realClock();
  }
});

test("a stopped write stays kept and a Retry in Pending changes resets the hook that made it before its answer arrives", async () => {
  jest.useFakeTimers();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const { client, hook } = renderAnswerWrite();
  const writes = writesOf(client);
  try {
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await stopTheLateWrite(client);
    const [row] = writes.rows();
    expect(row).toMatchObject({ claimed: false, status: "refused" });
    expect(keptWrites()).toEqual([`dispatch.write:${row?.key}`]);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    expect(hook.result.current.stopped(() => true)).toBeDefined();

    const answer = Promise.withResolvers<never>();
    answerAsk.mockReturnValueOnce(answer.promise);
    act(() => writes.retry(row?.id ?? 0));
    await tick(0);
    expect(answerAsk.mock.calls.at(-1)?.[2]?.key).toBe(row?.key);
    expect(writes.rows()).toEqual([expect.objectContaining({ key: row?.key, status: "sending" })]);
    expect(hook.result.current.status).toBe("idle");
    expect(hook.result.current.stopped(() => true)).toBeUndefined();
    await act(async () => answer.reject(verdict));
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    realClock();
  }
});

test("a stopped write stays kept and shows in Pending changes with Retry and Discard when its surface resets before the stop settles", async () => {
  jest.useFakeTimers();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const { client, hook } = renderAnswerWrite();
  const writes = writesOf(client);
  try {
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await tick(SEND_DEADLINE_MS + 1_000);
    const [late] = writes.rows();
    expect(late?.status).toBe("late");
    act(() => {
      expect(writes.stop(late?.id ?? 0)).toBe(true);
      hook.result.current.reset();
    });
    await tick(60_000);
    const [stopped] = writes.rows();
    expect(stopped).toMatchObject({
      claimed: false,
      id: late?.id,
      status: "refused",
    });
    expect(stopped?.status === "refused" && stopped.refusal).toBeInstanceOf(SendStoppedError);
    expect(keptWrites()).toEqual([`dispatch.write:${late?.key}`]);
    expect(hook.result.current.status).toBe("idle");

    const attempts = answerAsk.mock.calls.length;
    act(() => writes.retry(stopped?.id ?? 0));
    expect(writes.rows()[0]?.key).toBe(late?.key);
    await tick(0);
    expect(answerAsk.mock.calls[attempts]?.[2]?.key).toBe(late?.key);
    await stopTheLateWrite(client);
    const [retried] = writes.rows();
    expect(retried?.status).toBe("refused");
    act(() => expect(writes.discard(retried?.id ?? 0)).toBe(true));
    expect(keptWrites()).toEqual([]);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    realClock();
  }
});

/** A write of a priority's title over a list of texts, as far as the hook is concerned, and the
 *  same title over one text, the form a build of Dispatch from before the list reads. */
const overList: WriteRequest = {
  body: { expected: { title: ["Old", "Mine"] }, title: "Mine, more" },
  method: "PATCH",
  path: "/api/v1/priorities/p1",
};
const overOne: WriteRequest = {
  ...overList,
  body: { expected: { title: "Old" }, title: "Mine, more" },
};

/** A write whose record says whether its request names a list: one such Dispatch refuses
 *  `400 INVALID_JSON` its kind makes again over one text (`WriteKind.fallback`). */
const listWrite = defineWriteKind<{ readonly list: boolean }>({
  fallback: (detail, refusal) =>
    detail.list && refusal instanceof ApiError && refusal.code === "INVALID_JSON"
      ? { detail: { list: false }, request: overOne }
      : undefined,
  kept: (value): value is { readonly list: boolean } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "list") === "boolean",
  name: "test-hook-list",
});

// The same where the shell's Retry of the stopped press meets an older build, which refuses its
// list: the write its kind makes in its place goes under a key of its own (`WriteKind.fallback`),
// and lands. The hook follows the write to that landing, so it holds the press no longer and its
// error goes.
test("a stopped press the store's Retry lands after its kind made another write in its place is the hook's stopped press no longer", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const keys: string[] = [];
  let answer = (_request: WriteRequest): Promise<unknown> => Promise.reject(refusal);
  const send = spyOn(api, "send").mockImplementation(((
    request: WriteRequest,
    bounds: WriteBounds
  ) => {
    keys.push(bounds.key);
    bounds.sent?.(request);
    return answer(request);
  }) as typeof api.send);
  const { client, hook } = renderOnQueue(() =>
    useKeyedWrite({
      detail: () => ({ list: true }),
      kind: listWrite,
      label: () => "Rename the priority",
      request: () => overList,
      target: () => "priority:p1",
    })
  );

  try {
    act(() => hook.result.current.mutate());
    await stopTheLateWrite(client);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    const [row] = writesOf(client).rows();
    const stoppedKey = row?.key;

    answer = (request) =>
      request === overList
        ? Promise.reject(
            new ApiError(400, {
              code: "INVALID_JSON",
              error: "the body is not the JSON it should be",
            })
          )
        : Promise.resolve({ id: "p1" });
    const tries = send.mock.calls.length;
    act(() => writesOf(client).retry(row?.id ?? 0));
    await tick(0);

    expect(send.mock.calls.slice(tries).map(([request]) => request)).toEqual([overList, overOne]);
    expect(keys.at(-2)).toBe(stoppedKey);
    expect(keys.at(-1)).not.toBe(stoppedKey);
    expect(writesOf(client).rows(), "the store's Retry did not land").toEqual([]);
    expect(hook.result.current.error, "the landed press still ends stopped").toBeNull();
    expect(
      hook.result.current.stopped(() => true),
      "the hook still holds the landed press"
    ).toBe(undefined);
  } finally {
    hook.unmount();
    send.mockRestore();
    tab.close();
    realClock();
  }
});

// The order review 11 traced: the reader makes a new press, and the shell's Retry of the stopped
// press lands before React draws that new press. TanStack tells React of a press on a timer of its
// own (`holdNotifications`), and here the press and the landing fall in one task, so React draws
// neither before both are done. The landing lets the stopped press go and nothing more: the new
// press stays pending, and Dispatch's refusal of it is the hook's error, which a surface says. A
// surface makes a press by `mutate` or by `mutateAsync` (a label's or an agent pin's save), and
// each must count as the press the hook made last.
for (const made of ["mutate", "mutateAsync"] as const) {
  test(`a stopped press the store's Retry lands before a newer press is drawn leaves that press its state (${made})`, async () => {
    jest.useFakeTimers();
    const tab = keptTab();
    const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
    const { client, hook } = renderShownAnswerWrite();
    let notifications: HeldNotifications | undefined;

    try {
      act(() => hook.result.current.mutate({ selected: ["Ship"] }));
      await stopTheLateWrite(client);
      const [row] = writesOf(client).rows();
      const stoppedKey = row?.key;
      const retried = Promise.withResolvers<{ id: string }>();
      const newer = Promise.withResolvers<never>();
      answerAsk
        .mockImplementationOnce(() => retried.promise as never)
        .mockImplementationOnce(() => newer.promise);
      act(() => writesOf(client).retry(row?.id ?? 0));
      await tick(0);
      expect(answerAsk.mock.calls.at(-1)?.[2]?.key, "the shell's Retry did not go out").toBe(
        stoppedKey
      );

      notifications = holdNotifications();
      await act(async () => {
        if (made === "mutate") hook.result.current.mutate({ selected: ["Hold"] });
        else void hook.result.current.mutateAsync({ selected: ["Hold"] }).catch(() => undefined);
        await settle();
        retried.resolve({ id: "ask-1" });
        await settle();
      });
      expect(answerAsk.mock.calls.at(-1)?.[1]?.selected, "the newer press did not go out").toEqual([
        "Hold",
      ]);
      expect(
        writesOf(client)
          .rows()
          .map((write) => write.key),
        "the shell's Retry did not land"
      ).not.toContain(stoppedKey);
      expect(
        notifications.held(),
        "React was told of the newer press before the landing, so the order is not held"
      ).toBeGreaterThan(0);
      notifications.tell();

      expect(hook.result.current.status, "the stopped press's landing reset the newer press").toBe(
        "pending"
      );
      expect(hook.result.current.variables).toEqual({ selected: ["Hold"] });
      newer.reject(verdict);
      await tick(0);
      expect(hook.result.current.error, "the newer press's refusal left the hook").toBe(verdict);
    } finally {
      notifications?.tell();
      hook.unmount();
      answerAsk.mockRestore();
      tab.close();
      realClock();
    }
  });
}

// A surface with two stopped presses makes the older one again by its handle (`again`), and
// React draws that press; then the shell's Retry of the newer one lands. The press the hook made
// last is the one `again` made, so the landing lets the newer stopped press go and leaves the
// older press's state: it is pending, and Dispatch's refusal of it is the hook's error.
test("a stopped press the store's Retry lands after `again` made an older one leaves that one its state", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(refusal);
  const { client, hook } = renderShownAnswerWrite();
  const stopLate = async () => {
    await tick(SEND_DEADLINE_MS + 1_000);
    const late = writesOf(client)
      .rows()
      .find((write) => write.status === "late");
    expect(late, "no write went late to stop").toBeDefined();
    act(() => {
      writesOf(client).stop(late?.id ?? 0);
    });
    await tick(60_000);
  };

  try {
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await stopLate();
    act(() => hook.result.current.mutate({ selected: ["Hold"] }));
    await stopLate();
    const older = hook.result.current.stopped((variables) => variables.selected[0] === "Ship");
    if (older === undefined) throw new Error("the hook held no stopped press of Ship");
    const newerRow = writesOf(client)
      .rows()
      .find((write) => write.key !== answerAsk.mock.calls[0]?.[2]?.key);
    expect(newerRow, "the shell shows no stopped press of Hold").toBeDefined();

    const again = Promise.withResolvers<never>();
    const retried = Promise.withResolvers<{ id: string }>();
    answerAsk
      .mockImplementationOnce(() => again.promise)
      .mockImplementationOnce(() => retried.promise as never);
    act(() => hook.result.current.again(older));
    await tick(0);
    expect(hook.result.current.variables, "the older press was not drawn").toEqual({
      selected: ["Ship"],
    });
    act(() => writesOf(client).retry(newerRow?.id ?? 0));
    await tick(0);
    retried.resolve({ id: "ask-1" });
    await tick(0);

    expect(hook.result.current.status, "the newer press's landing reset the older press").toBe(
      "pending"
    );
    again.reject(verdict);
    await tick(0);
    expect(hook.result.current.error, "the older press's refusal left the hook").toBe(verdict);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    tab.close();
    realClock();
  }
});

// A key belongs to the press that made it, not to what the press carries, and a string carries
// nothing but its text: a title typed again is the very string a stopped press of that title was
// made with. Here the stopped rename to "X" had reached Dispatch, a rename to "Y" landed after it,
// and the person renames to "X" again. Under the stopped press's key Dispatch would answer with
// what that press did, its handler not run, and the title would stay "Y" while the surface said
// it was saved. So the press made anew goes under a key of its own.
test("a string pressed anew after its stopped press and another press's landing takes a key of its own", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const renameArtifact = spyOn(api, "renameArtifact").mockRejectedValue(refusal);
  const { client, hook } = renderRenameWrite();

  try {
    act(() => hook.result.current.mutate("X"));
    await stopTheLateWrite(client);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    const stoppedKey = renameArtifact.mock.calls[0]?.[2]?.key;

    renameArtifact.mockResolvedValueOnce({ id: "artifact-1", name: "Y" } as never);
    act(() => hook.result.current.mutate("Y"));
    await tick(0);
    expect(hook.result.current.isSuccess).toBe(true);
    const landedKey = renameArtifact.mock.calls.at(-1)?.[2]?.key;

    renameArtifact.mockResolvedValueOnce({ id: "artifact-1", name: "X" } as never);
    act(() => hook.result.current.mutate("X"));
    await tick(0);
    const again = renameArtifact.mock.calls.at(-1);
    expect(again?.[1]).toEqual({ name: "X" });
    expect(again?.[2]?.key).not.toBe(stoppedKey);
    expect(again?.[2]?.key).not.toBe(landedKey);
  } finally {
    hook.unmount();
    renameArtifact.mockRestore();
    tab.close();
    realClock();
  }
});

// The same string pressed anew right after its press was stopped is a press of its own too: the
// hook never matches a press by what it carries. The stopped presses stay held, each its own,
// and only a Retry reaches one: `retry` the newest, here the second, and the handle `stopped`
// gives the one it names, here the first, each under the key its attempts went out under.
test("a string stopped and pressed anew takes a key of its own, and only a Retry reaches each stopped press", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const renameArtifact = spyOn(api, "renameArtifact").mockRejectedValue(refusal);
  const { client, hook } = renderRenameWrite();

  try {
    act(() => hook.result.current.mutate("X"));
    await stopTheLateWrite(client);
    const firstKey = renameArtifact.mock.calls[0]?.[2]?.key;

    act(() => hook.result.current.mutate("X"));
    await tick(0);
    const secondKey = renameArtifact.mock.calls.at(-1)?.[2]?.key;
    expect(secondKey).not.toBe(firstKey);
    await stopTheLateWrite(client);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);

    // Dispatch's own refusal ends each Retry, so neither press is held again after it.
    renameArtifact.mockRejectedValueOnce(verdict);
    act(() => hook.result.current.retry());
    await tick(0);
    expect(renameArtifact.mock.calls.at(-1)?.[2]?.key).toBe(secondKey);
    expect(hook.result.current.error).toBe(verdict);

    const first = hook.result.current.stopped((name) => name === "X");
    if (first === undefined) {
      throw new Error("the hook held no stopped press to make again");
    }
    renameArtifact.mockRejectedValueOnce(verdict);
    act(() => hook.result.current.again(first));
    await tick(0);
    expect(renameArtifact.mock.calls.at(-1)?.[2]?.key).toBe(firstKey);
    expect(hook.result.current.stopped((name) => name === "X")).toBeUndefined();
  } finally {
    hook.unmount();
    renameArtifact.mockRestore();
    tab.close();
    realClock();
  }
});

// W27. A write that landed with no answer to give - Dispatch answered its key `409 KEY_COMMITTED` -
// is a success with no data: the surface's `onSuccess` runs with `null`, nothing is rolled back,
// nothing shows as failed, and `mutateAsync` resolves.
test("a write answered KEY_COMMITTED succeeds with null: no error and no rollback", async () => {
  const tab = keptTab();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  let rolledBack = 0;
  const succeeded: unknown[] = [];
  const { client, hook } = renderAnswerWrite({
    onError: () => {
      rolledBack += 1;
    },
    onSuccess: (data) => succeeded.push(data),
  });

  try {
    let resolved: unknown = "unset";
    await act(async () => {
      resolved = await hook.result.current.mutateAsync({ selected: ["Ship"] });
    });
    expect(resolved).toBeNull();
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(hook.result.current.isSuccess).toBe(true);
    expect(hook.result.current.data).toBeNull();
    expect(rolledBack).toBe(0);
    expect(succeeded).toEqual([null]);
    expect(writesOf(client).rows()).toEqual([]);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    tab.close();
  }
});

// W27 again, for the other answer a landed write can get: a repeat under the key that Dispatch
// answers with the first answer's own 2xx, replayed (`Idempotency-Replayed: ?1`), and a body that
// reads ANSWER_NOT_KEPT, since it keeps no copy of that answer. The write was made, so it too
// succeeds with `null`: nothing is rolled back, nothing shows as failed, and it is not sent again.
test("a write whose replayed answer Dispatch kept no copy of succeeds with null: no error and no rollback", async () => {
  const tab = keptTab();
  const answerPath = "/api/v1/asks/ask-1/answer";
  const fetched = spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL
  ) =>
    String(input) === answerPath
      ? Response.json(
          { code: "ANSWER_NOT_KEPT", error: "Dispatch kept no copy of this answer" },
          { headers: { "Idempotency-Replayed": "?1" }, status: 200 }
        )
      : Response.json(
          { code: "NOT_FOUND", error: "no such route" },
          { status: 404 }
        )) as typeof fetch);
  let rolledBack = 0;
  const succeeded: unknown[] = [];
  const { client, hook } = renderAnswerWrite({
    onError: () => {
      rolledBack += 1;
    },
    onSuccess: (data) => succeeded.push(data),
  });

  try {
    let resolved: unknown = "unset";
    await act(async () => {
      resolved = await hook.result.current.mutateAsync({ selected: ["Ship"] });
    });
    expect(resolved).toBeNull();
    expect(fetched.mock.calls.map(([input]) => String(input))).toEqual([answerPath]);
    expect(hook.result.current.isSuccess).toBe(true);
    expect(hook.result.current.data).toBeNull();
    expect(rolledBack).toBe(0);
    expect(succeeded).toEqual([null]);
    expect(writesOf(client).rows()).toEqual([]);
  } finally {
    hook.unmount();
    fetched.mockRestore();
    tab.close();
  }
});

// A write pressed while the browser says it is offline is attempted, not paused: its own retries
// wait out the network, so it goes late at its deadline and can be stopped (`networkMode:
// "always"`).
test("a write pressed offline is attempted and goes late", async () => {
  jest.useFakeTimers();
  const online = onlineManager.isOnline();
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(
    new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch"))
  );
  const { client, hook } = renderAnswerWrite();
  try {
    onlineManager.setOnline(false);
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await tick(0);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    await tick(SEND_DEADLINE_MS + 1_000);
    expect(writesOf(client).rows()[0]?.status).toBe("late");
  } finally {
    onlineManager.setOnline(online);
    hook.unmount();
    answerAsk.mockRestore();
    realClock();
  }
});

/** A write whose optimistic value stands in `["things"]` (`holds`), under Dispatch's own client,
 *  with a read of that query mounted: what each request of the read answered, in order, and the
 *  answer the test gives the write. */
function renderHeldWrite() {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const server = { value: "before" };
  const reads: string[] = [];
  const stopReading = new QueryObserver(client, {
    queryFn: () => {
      reads.push(server.value);
      return Promise.resolve(server.value);
    },
    queryKey: ["things"],
  }).subscribe(() => {});
  const answer = Promise.withResolvers<string>();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(
    () =>
      useKeyedWrite<string, void, { previous: string | undefined }>({
        holds: () => ({ keys: [["things"]] }),
        inline: true,
        label: () => "A thing",
        method: "POST",
        onError: (_error, _variables, context) => {
          client.setQueryData(["things"], context?.previous);
        },
        onMutate: () => {
          const previous = client.getQueryData<string>(["things"]);
          client.setQueryData(["things"], "optimistic");
          return { previous };
        },
        onSuccess: (data) => {
          client.setQueryData(["things"], data);
        },
        // TanStack waits for this before the write stops being pending: a hold kept until then
        // would keep this read waiting for the write, and the write for this read.
        onSettled: () => client.invalidateQueries({ queryKey: ["things"] }),
        write: () => answer.promise,
      }),
    { wrapper }
  );
  return { answer, client, hook, reads, server, stopReading };
}

// A read asked while an optimistic write is out could be answered before Dispatch takes the
// write, and would put back the value the press replaced. It waits for the write's answer, which
// it then reads; the write still settles though its `onSettled` reads the query again.
test("a write that holds its query keeps a read asked while it is out until its answer is in", async () => {
  const tab = keptTab();
  const { answer, client, hook, reads, server, stopReading } = renderHeldWrite();
  try {
    await waitFor(() => expect(reads).toEqual(["before"]));
    act(() => hook.result.current.mutate());
    await waitFor(() => expect(client.getQueryData<string>(["things"])).toBe("optimistic"));
    await act(async () => {
      void client.invalidateQueries({ queryKey: ["things"] });
    });
    // The read is asked - TanStack marks its query fetching and calls the query's function in the
    // same call - and the hold keeps it there before it reads.
    expect(client.getQueryState(["things"])?.fetchStatus).toBe("fetching");
    expect(reads).toEqual(["before"]);
    expect(client.getQueryData<string>(["things"])).toBe("optimistic");

    server.value = "after";
    await act(async () => {
      answer.resolve("after");
    });
    await waitFor(() => expect(hook.result.current.isSuccess).toBe(true));
    expect(reads.length).toBeGreaterThan(1);
    expect(reads.slice(1).every((read) => read === "after")).toBe(true);
    expect(client.getQueryData<string>(["things"])).toBe("after");
  } finally {
    hook.unmount();
    stopReading();
    tab.close();
  }
});

// A refused write puts the value from before the press back, and the reads it held then go.
test("a write that holds its query lets the reads it held go once its refusal is rolled back", async () => {
  const tab = keptTab();
  const { answer, client, hook, reads, stopReading } = renderHeldWrite();
  try {
    await waitFor(() => expect(reads).toEqual(["before"]));
    act(() => hook.result.current.mutate());
    await act(async () => {
      void client.invalidateQueries({ queryKey: ["things"] });
    });
    // Asked, and held before it reads, as above.
    expect(client.getQueryState(["things"])?.fetchStatus).toBe("fetching");
    expect(reads).toEqual(["before"]);

    await act(async () => {
      answer.reject(verdict);
    });
    await waitFor(() => expect(hook.result.current.isError).toBe(true));
    expect(reads.length).toBeGreaterThan(1);
    expect(client.getQueryData<string>(["things"])).toBe("before");
  } finally {
    hook.unmount();
    stopReading();
    tab.close();
  }
});

// A held read keeps back whatever anybody else changed in its query too, so a write whose answer
// does not come holds it no longer than its deadline: a read asked while it is out waits until
// `SEND_DEADLINE_MS` after the press, and then asks, though the write is still out, and late.
test("a write that holds its query lets a read asked while it is out go at its deadline, with no answer in", async () => {
  jest.useFakeTimers();
  const tab = keptTab();
  const { client, hook, reads, server, stopReading } = renderHeldWrite();
  try {
    await tick(0);
    expect(reads).toEqual(["before"]);
    act(() => hook.result.current.mutate());
    await tick(0);
    expect(client.getQueryData<string>(["things"])).toBe("optimistic");
    await act(async () => {
      void client.invalidateQueries({ queryKey: ["things"] });
    });
    // Another person's change, which the held read would bring.
    server.value = "elsewhere";

    await tick(SEND_DEADLINE_MS - 1_000);
    expect(reads).toEqual(["before"]);
    expect(client.getQueryData<string>(["things"])).toBe("optimistic");

    await tick(1_000);
    expect(reads).toEqual(["before", "elsewhere"]);
    expect(client.getQueryData<string>(["things"])).toBe("elsewhere");
    expect(hook.result.current.isPending).toBe(true);
    expect(writesOf(client).rows()[0]?.status).toBe("late");
  } finally {
    hook.unmount();
    stopReading();
    tab.close();
    realClock();
  }
});

// `late` and `stop` follow the newest press's row: undefined until SEND_DEADLINE_MS, `{ stopping:
// false }` past it, `{ stopping: true }` once `stop()` is called, and undefined again once stopped.
test("late and stop follow the newest press's row", async () => {
  jest.useFakeTimers();
  const inFlight = Promise.withResolvers<never>();
  const answerAsk = spyOn(api, "answerAsk").mockImplementation(() => inFlight.promise);
  const { hook } = renderAnswerWrite();

  try {
    expect(hook.result.current.late).toBeUndefined();
    act(() => hook.result.current.mutate({ selected: ["Ship"] }));
    await tick(0);
    expect(hook.result.current.late).toBeUndefined();

    await tick(SEND_DEADLINE_MS - 1_000);
    expect(hook.result.current.late).toBeUndefined();

    await tick(1_000);
    expect(hook.result.current.late).toEqual({ live: true, stopping: false });

    act(() => hook.result.current.stop());
    await tick(0);
    expect(hook.result.current.late).toEqual({ live: true, stopping: true });
    await act(async () => {
      inFlight.reject(refusal);
    });
    await tick(0);
    expect(hook.result.current.late).toBeUndefined();
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
  } finally {
    hook.unmount();
    answerAsk.mockRestore();
    realClock();
  }
});

// A surface with `drawnFor` shows a kept stopped write of its subject as `kept` and never claims
// it: the row stays unclaimed in the store, so Pending changes shows it too, and of the surfaces
// drawn for that subject the first one shows it, the next one once the first is drawn for another
// subject. Its Retry sends under the original key, `onKeptSuccess` firing when it lands, which
// leaves both.
test("a surface shows a kept stopped write of its subject without claiming it, and its Retry keeps the key", async () => {
  jest.useFakeTimers();
  const writes = writesOf(signedInClient());
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );

  try {
    // Seed a kept write that went out before reload and was pressed more than KEPT_SEND_RESUME_MS ago.
    void writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Answer to “Ship?”",
        made: "saved",
        presentation: "indicator",
        request: answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
        subject: "answer:ask-1",
      })
      .catch(() => {});
    await settle();
    const originalKey = writes.rows()[0]?.key ?? "";
    const kept = keptWriteOf(originalKey);
    writes.clear();

    // Resume on a fresh client (simulating reload).
    const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
    const afterWrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={afterClient}>{children}</QueryClientProvider>
    );
    expect(afterWrites.rows()).toMatchObject([
      { claimed: false, status: "refused", subject: "answer:ask-1" },
    ]);

    const landed: unknown[] = [];
    const first = renderHook(
      ({ drawnFor }: { drawnFor: string | undefined }) =>
        useKeyedWrite({
          drawnFor,
          inline: true,
          label: () => "Answer to “Ship?”",
          made: "saved",
          onKeptSuccess: (data) => landed.push(data),
          request: () =>
            answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
          subject: () => "answer:ask-1",
          target: () => undefined,
        }),
      { initialProps: { drawnFor: "answer:ask-1" as string | undefined }, wrapper: afterWrapper }
    );
    const second = renderHook(
      () =>
        useKeyedWrite({
          drawnFor: "answer:ask-1",
          inline: true,
          label: () => "Answer to “Ship?”",
          made: "saved",
          request: () =>
            answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
          subject: () => "answer:ask-1",
          target: () => undefined,
        }),
      { wrapper: afterWrapper }
    );

    try {
      await waitFor(() => expect(first.result.current.kept).toBeDefined());
      expect(first.result.current.kept?.method).toBe("POST");
      expect(first.result.current.kept?.refusal).toBeInstanceOf(SendStoppedError);
      expect(first.result.current.kept?.alert).toBe(false);
      // Never claimed: the row stays the shell's line's too.
      expect(afterWrites.rows()).toMatchObject([{ claimed: false, status: "refused" }]);
      // A second surface drawn for the same subject reads the same kept write as plain text too.
      expect(second.result.current.kept?.id).toBe(afterWrites.rows()[0]?.id);
      expect(second.result.current.kept?.alert).toBe(false);

      // A surface drawn for another subject shows it no longer; the other one still shows it.
      first.rerender({ drawnFor: "answer:ask-2" });
      await waitFor(() => expect(first.result.current.kept).toBeUndefined());
      expect(second.result.current.kept?.id).toBe(afterWrites.rows()[0]?.id);

      second.unmount();
      expect(afterWrites.rows()).toMatchObject([{ claimed: false, status: "refused" }]);

      // Drawn for `answer:ask-1` again, the surface shows it, and Retry sends under the original
      // key.
      first.rerender({ drawnFor: "answer:ask-1" });
      await waitFor(() => expect(first.result.current.kept).toBeDefined());
      answerAsk.mockResolvedValueOnce({ id: "ask-1", state: "answered" } as never);
      act(() => first.result.current.kept?.retry());
      await tick(0);

      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
      expect(answerAsk.mock.calls[1]?.[2].key).toBe(originalKey);
      expect(landed).toEqual([{ id: "ask-1", state: "answered" }]);
      expect(afterWrites.rows()).toEqual([]);
      expect(first.result.current.kept).toBeUndefined();
    } finally {
      first.unmount();
      second.unmount();
      afterWrites.clear();
    }
  } finally {
    writes.clear();
    realClock();
  }
});

// A press the reader stopped stays on the shell's line, unclaimed, while the surface says
// Dispatch has not confirmed it, and the two act on the one write: the surface's Retry makes it
// again under its own key and lets the stopped row go as it does, so the line never names it
// twice, and the line's Discard drops it, which clears the surface's error with it (`reset`).
test("a stopped press stays unclaimed on the shell's line, the surface's Retry replaces its row, and the line's Discard clears the surface's error", async () => {
  jest.useFakeTimers();
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const writes = writesOf(client);
  const first = Promise.withResolvers<never>();
  const answerAsk = answerAskAnswers().mockImplementation(() => first.promise);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );

  const hook = renderHook(
    () =>
      useKeyedWrite({
        label: () => "Answer to “Ship?”",
        made: "saved",
        request: (choice: string) =>
          answerAskRequest("ask-1", { expected_edited_at: null, selected: [choice] }),
        subject: () => "answer:ask-1",
        target: () => undefined,
      }),
    { wrapper }
  );

  try {
    // The press goes late and the reader stops it: the line keeps its row, unclaimed, and the tab
    // keeps the write.
    act(() => hook.result.current.mutate("Ship"));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    const firstKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    await tick(SEND_DEADLINE_MS);
    act(() => hook.result.current.stop());
    await act(async () => {
      first.reject(new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch")));
    });
    await tick(0);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    expect(writes.rows()).toMatchObject([{ claimed: false, key: firstKey, status: "refused" }]);
    expect(window.sessionStorage.getItem(`dispatch.write:${firstKey}`)).not.toBeNull();

    // The surface's Retry goes under the same key and takes the stopped row's place: one row.
    const retried = Promise.withResolvers<never>();
    answerAsk.mockImplementationOnce(() => retried.promise);
    act(() => hook.result.current.retry());
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[2].key).toBe(firstKey);
    expect(writes.rows()).toMatchObject([{ key: firstKey, status: "sending" }]);
    expect(writes.rows()).toHaveLength(1);

    // Stopped again, it is the line's row again, unclaimed.
    await tick(SEND_DEADLINE_MS);
    act(() => hook.result.current.stop());
    await act(async () => {
      retried.reject(
        new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch"))
      );
    });
    await tick(0);
    expect(hook.result.current.error).toBeInstanceOf(SendStoppedError);
    const [stopped, ...more] = writes.rows();
    expect(stopped).toMatchObject({ claimed: false, key: firstKey, status: "refused" });
    expect(more).toEqual([]);

    // The line's Discard drops the one write, and the surface's note goes with it.
    act(() => {
      writes.discard(stopped?.id ?? 0);
    });
    expect(writes.rows()).toEqual([]);
    expect(hook.result.current.error).toBeNull();
    expect(hook.result.current.method).toBeUndefined();
    expect(hook.result.current.stopped(() => true)).toBeUndefined();
    expect(window.sessionStorage.getItem(`dispatch.write:${firstKey}`)).toBeNull();
  } finally {
    hook.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

// When a surface calls `kept.retry()` for subject A and `drawnFor` switches to subject B, or to no
// subject at all, while A's retry is still in flight, the surface must not show A's late state for
// B or receive A's `onKeptSuccess` / `onKeptError` callbacks when A settles.
test("switching drawnFor while a kept retry is in flight hides the earlier subject's late state and drops its callbacks", async () => {
  jest.useFakeTimers();
  const seedWrites = writesOf(signedInClient());
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );

  try {
    // Seed four kept writes (for ask-1, ask-3, ask-4 and ask-5) that went out before a reload and
    // aged past KEPT_SEND_RESUME_MS so they resume as refused `SendStoppedError` writes.
    for (const askId of ["ask-1", "ask-3", "ask-4", "ask-5"]) {
      void seedWrites
        .run({
          detail: null,
          kind: plainWrite,
          label: `Answer to ${askId}`,
          made: "saved",
          presentation: "indicator",
          request: answerAskRequest(askId, { expected_edited_at: null, selected: ["Ship"] }),
          subject: `answer:${askId}`,
        })
        .catch(() => {});
    }
    await settle();
    const keys = seedWrites.rows().map((row) => row.key);
    expect(keys).toHaveLength(4);
    const agedEntries = keys.map(
      (key) =>
        [
          key,
          JSON.stringify({
            ...keptWriteOf(key),
            pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000,
          }),
        ] as const
    );
    seedWrites.clear();
    for (const [key, value] of agedEntries) {
      window.sessionStorage.setItem(`dispatch.write:${key}`, value);
    }

    const afterClient = signedInClient();
    const afterWrites = writesOf(afterClient);
    afterWrites.resume("alice");
    const afterWrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={afterClient}>{children}</QueryClientProvider>
    );

    const keptSuccesses: Array<{
      readonly drawnFor: string | undefined;
      readonly subject: string | undefined;
    }> = [];
    const keptErrors: Array<{
      readonly drawnFor: string | undefined;
      readonly subject: string | undefined;
    }> = [];
    const hook = renderHook(
      ({ drawnFor }: { drawnFor: string | undefined }) =>
        useKeyedWrite({
          drawnFor,
          inline: true,
          label: () => "Answer",
          made: "saved",
          onKeptError: (_error, write) => {
            keptErrors.push({ drawnFor, subject: write.subject });
          },
          onKeptSuccess: (_data, write) => {
            keptSuccesses.push({ drawnFor, subject: write.subject });
          },
          request: () =>
            answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
          subject: () => drawnFor ?? "answer:ask-1",
          target: () => undefined,
        }),
      { initialProps: { drawnFor: "answer:ask-1" as string | undefined }, wrapper: afterWrapper }
    );

    try {
      // Case 1: kept retry of ask-1 goes late, then host switches to ask-2 before ask-1 lands.
      await waitFor(() => expect(hook.result.current.kept).toBeDefined());
      const firstRetry = Promise.withResolvers<unknown>();
      answerAsk.mockImplementationOnce(() => firstRetry.promise as never);
      act(() => hook.result.current.kept?.retry());
      await tick(0);
      await tick(SEND_DEADLINE_MS);
      expect(hook.result.current.late).toEqual({ live: true, stopping: false });

      hook.rerender({ drawnFor: "answer:ask-2" });
      await tick(0);
      expect(hook.result.current.late).toBeUndefined();

      await act(async () => {
        firstRetry.resolve({ id: "ask-1", state: "answered" });
      });
      await tick(0);
      expect(keptSuccesses).toEqual([]);

      // Case 2: kept retry of ask-3 goes late, then host switches to ask-2 before Dispatch refuses ask-3.
      hook.rerender({ drawnFor: "answer:ask-3" });
      await waitFor(() => expect(hook.result.current.kept).toBeDefined());
      const secondRetry = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => secondRetry.promise);
      act(() => hook.result.current.kept?.retry());
      await tick(0);
      await tick(SEND_DEADLINE_MS);
      expect(hook.result.current.late).toEqual({ live: true, stopping: false });

      hook.rerender({ drawnFor: "answer:ask-2" });
      await tick(0);
      expect(hook.result.current.late).toBeUndefined();

      await act(async () => {
        secondRetry.reject(verdict);
      });
      await tick(0);
      expect(keptErrors).toEqual([]);

      // Case 3: kept retry of ask-4, then the host draws the surface for no subject before ask-4
      // lands.
      hook.rerender({ drawnFor: "answer:ask-4" });
      await waitFor(() => expect(hook.result.current.kept).toBeDefined());
      const thirdRetry = Promise.withResolvers<unknown>();
      answerAsk.mockImplementationOnce(() => thirdRetry.promise as never);
      act(() => hook.result.current.kept?.retry());
      await tick(0);
      hook.rerender({ drawnFor: undefined });
      await tick(0);
      await act(async () => {
        thirdRetry.resolve({ id: "ask-4", state: "answered" });
      });
      await tick(0);
      expect(keptSuccesses).toEqual([]);

      // Case 4: kept retry of ask-5, then the host draws the surface for no subject before
      // Dispatch refuses ask-5.
      hook.rerender({ drawnFor: "answer:ask-5" });
      await waitFor(() => expect(hook.result.current.kept).toBeDefined());
      const fourthRetry = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => fourthRetry.promise);
      act(() => hook.result.current.kept?.retry());
      await tick(0);
      hook.rerender({ drawnFor: undefined });
      await tick(0);
      await act(async () => {
        fourthRetry.reject(verdict);
      });
      await tick(0);
      expect(keptErrors).toEqual([]);
    } finally {
      hook.unmount();
      afterWrites.clear();
    }
  } finally {
    seedWrites.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

/** An answer's write as a surface drawn for `answer:ask-1` makes it, from its request alone. */
const ANSWER_OF_ASK_1 = {
  drawnFor: "answer:ask-1",
  inline: true,
  label: () => "Answer to “Ship?”",
  made: "saved",
  request: () => answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
  subject: () => "answer:ask-1",
  target: () => undefined,
} as const;

// Two surfaces drawn for one subject, as two cards of one ask are: the one that presses answers
// its own landing (`onSuccess`), and the other reads the landing outcome from the store
// (`onKeptSuccess`) so both surfaces stay in sync.
test("a surface drawn for the same subject is told via onKeptSuccess when another surface's press lands", async () => {
  const client = signedInClient();
  const answerAsk = answerAskAnswers().mockResolvedValue({
    id: "ask-1",
    state: "answered",
  } as never);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const landed: unknown[] = [];
  const told: unknown[] = [];
  const pressing = renderHook(
    () => useKeyedWrite({ ...ANSWER_OF_ASK_1, onSuccess: (data) => landed.push(data) }),
    { wrapper }
  );
  const other = renderHook(
    () => useKeyedWrite({ ...ANSWER_OF_ASK_1, onKeptSuccess: (data) => told.push(data) }),
    { wrapper }
  );

  try {
    act(() => pressing.result.current.mutate());
    await waitFor(() => expect(landed).toEqual([{ id: "ask-1", state: "answered" }]));
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(told).toEqual([{ id: "ask-1", state: "answered" }]);
  } finally {
    pressing.unmount();
    other.unmount();
    writesOf(client).clear();
  }
});

// A write a reload took up within KEPT_SEND_RESUME_MS of its press is made again on its own, and
// the surface drawn for its subject is told when it lands (`onKeptSuccess`), as it is of a kept
// write it retried itself.
test("a surface is told of a kept write of its subject that a reload made again on its own and that landed", async () => {
  jest.useFakeTimers();
  const writes = writesOf(signedInClient());
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );

  try {
    void writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Answer to “Ship?”",
        made: "saved",
        presentation: "indicator",
        request: answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
        subject: "answer:ask-1",
      })
      .catch(() => {});
    await settle();
    const key = writes.rows()[0]?.key ?? "";
    const kept = keptWriteOf(key);
    writes.clear();

    // Page 2, a moment after the press: the reload sends the write again on its own.
    const resent = Promise.withResolvers<unknown>();
    answerAsk.mockImplementationOnce(() => resent.promise as never);
    window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
    const afterClient = signedInClient();
    const afterWrites = writesOf(afterClient);
    afterWrites.resume("alice");
    const told: unknown[] = [];
    const surface = renderHook(
      () => useKeyedWrite({ ...ANSWER_OF_ASK_1, onKeptSuccess: (data) => told.push(data) }),
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={afterClient}>{children}</QueryClientProvider>
        ),
      }
    );

    try {
      await tick(0);
      expect(answerAsk).toHaveBeenCalledTimes(2);
      expect(answerAsk.mock.calls[1]?.[2].key).toBe(key);
      await act(async () => {
        resent.resolve({ id: "ask-1", state: "answered" });
      });
      await tick(0);
      expect(told).toEqual([{ id: "ask-1", state: "answered" }]);
    } finally {
      surface.unmount();
      afterWrites.clear();
    }
  } finally {
    writes.clear();
    realClock();
  }
});

// Where `request(variables)` throws as the surface's Retry makes a stopped press again, the
// stopped row stays on the shell's line and in `sessionStorage`: the hook lets it go only as the
// press goes out again in its place, so a Retry that never went out loses nothing.
test("a surface's Retry whose request cannot be built leaves the stopped write on the shell's line and in sessionStorage", async () => {
  jest.useFakeTimers();
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const writes = writesOf(client);
  const first = Promise.withResolvers<never>();
  const answerAsk = answerAskAnswers().mockImplementation(() => first.promise);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  let failRequest = false;

  const hook = renderHook(
    () =>
      useKeyedWrite({
        label: () => "Answer to “Ship?”",
        made: "saved",
        request: (choice: string) => {
          if (failRequest) throw new Error("request could not be built");
          return answerAskRequest("ask-1", { expected_edited_at: null, selected: [choice] });
        },
        subject: () => "answer:ask-1",
        target: () => undefined,
      }),
    { wrapper }
  );

  try {
    act(() => hook.result.current.mutate("Ship"));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    const firstKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    await tick(SEND_DEADLINE_MS);
    act(() => hook.result.current.stop());
    await act(async () => {
      first.reject(new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch")));
    });
    await tick(0);

    expect(writes.rows()).toMatchObject([{ claimed: false, key: firstKey, status: "refused" }]);
    expect(window.sessionStorage.getItem(`dispatch.write:${firstKey}`)).not.toBeNull();

    failRequest = true;
    act(() => hook.result.current.retry());
    await waitFor(() =>
      expect(hook.result.current.error?.message).toBe("request could not be built")
    );

    expect(answerAsk).toHaveBeenCalledTimes(1);
    await waitFor(() =>
      expect(writes.rows()).toMatchObject([{ claimed: false, key: firstKey, status: "refused" }])
    );
    expect(window.sessionStorage.getItem(`dispatch.write:${firstKey}`)).not.toBeNull();
  } finally {
    hook.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

// The shell's Discard of a kept stopped write that a surface shows drops the one write: the
// surface drawn for its subject shows it no longer, as the shell's line does not.
test("a kept stopped write the shell's Discard drops leaves the surface drawn for its subject", async () => {
  jest.useFakeTimers();
  const writes = writesOf(signedInClient());
  answerAskAnswers().mockImplementation(() => Promise.withResolvers<never>().promise);

  try {
    void writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Answer to “Ship?”",
        made: "saved",
        presentation: "indicator",
        request: answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
        subject: "answer:ask-1",
      })
      .catch(() => {});
    await settle();
    const key = writes.rows()[0]?.key ?? "";
    const kept = keptWriteOf(key);
    writes.clear();

    const { client: afterClient, writes: afterWrites } = reloadWith(key, kept);
    const surface = renderHook(() => useKeyedWrite(ANSWER_OF_ASK_1), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={afterClient}>{children}</QueryClientProvider>
      ),
    });
    try {
      await waitFor(() => expect(surface.result.current.kept).toBeDefined());
      const [row] = afterWrites.rows();
      expect(row).toMatchObject({ claimed: false, status: "refused" });
      expect(surface.result.current.kept?.id).toBe(row?.id);

      act(() => {
        afterWrites.discard(row?.id ?? 0);
      });
      expect(afterWrites.rows()).toEqual([]);
      expect(surface.result.current.kept).toBeUndefined();
    } finally {
      surface.unmount();
      afterWrites.clear();
    }
  } finally {
    writes.clear();
    realClock();
  }
});

/** Page 2 of a reload after an answer to each of `askIds` went out and was kept, each pressed
 *  longer ago than KEPT_SEND_RESUME_MS: a client signed in as alice whose store has taken every
 *  one up, ended without Dispatch's verdict. The test's answers of `answerAsk` hold page 1's
 *  attempts out. */
async function reloadedAnswers(
  askIds: readonly string[]
): Promise<{ readonly client: QueryClient; readonly writes: Writes }> {
  // Page 1 lets go of its writes before page 2 takes them up from what the tab kept of them,
  // which its letting go deletes, so each is put back after it.
  const seedWrites = writesOf(signedInClient());
  for (const askId of askIds) {
    void seedWrites
      .run({
        detail: null,
        kind: plainWrite,
        label: `Answer to ${askId}`,
        made: "saved",
        presentation: "indicator",
        request: answerAskRequest(askId, { expected_edited_at: null, selected: ["Ship"] }),
        subject: `answer:${askId}`,
      })
      .catch(() => {});
  }
  await settle();
  const aged = seedWrites.rows().map(
    (row) =>
      [
        row.key,
        JSON.stringify({
          ...keptWriteOf(row.key),
          pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000,
        }),
      ] as const
  );
  seedWrites.clear();
  for (const [key, value] of aged) {
    window.sessionStorage.setItem(`dispatch.write:${key}`, value);
  }
  const client = signedInClient();
  const writes = writesOf(client);
  writes.resume("alice");
  return { client, writes };
}

/** Draws its children over `client`, as a surface's page does. */
function providerOf(client: QueryClient) {
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
}

/** What a surface's answer write of `answer:ask-1` (`ANSWER_OF_ASK_1`) gave when it was drawn
 *  last, by the surface's name. */
type DrawnAnswers = Map<string, KeyedWriteResult<Ask, void, unknown>>;

/** A surface drawn for `answer:ask-1`, which keeps what its write gave in `drawn` under `name`.
 *  Its write leaves its refusals to Pending changes (`inline: false`), so a press of its own the
 *  reader stopped stays in the store, where every surface drawn for its subject reads it. */
function AnswerSurface({
  drawn,
  name,
}: {
  readonly drawn: DrawnAnswers;
  readonly name: string;
}): null {
  drawn.set(name, useKeyedWrite({ ...ANSWER_OF_ASK_1, inline: false }));
  return null;
}

/** A page over `client` that draws a surface for `answer:ask-1` under each of `names`, in one
 *  commit, as the issue page draws an open ask's turn in the Conversation and its card in the
 *  review margin. */
function answerSurfaces(
  client: QueryClient,
  drawn: DrawnAnswers,
  names: readonly string[]
): ReactNode {
  return (
    <QueryClientProvider client={client}>
      {names.map((name) => (
        <AnswerSurface drawn={drawn} key={name} name={name} />
      ))}
    </QueryClientProvider>
  );
}

// A kept write the surface made again (`kept.retry()`) is the surface's own press in all but
// name while it is out (`keptPending`): from the Retry until it lands or Dispatch refuses it, and
// only while the surface is drawn for its subject.
test("keptPending holds while a kept write the surface made again is out, and not once it lands or is refused, nor while the surface is drawn for another subject", async () => {
  jest.useFakeTimers();
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  try {
    const { client, writes } = await reloadedAnswers(["ask-1", "ask-3"]);
    const hook = renderHook(
      ({ drawnFor }: { drawnFor: string }) => useKeyedWrite({ ...ANSWER_OF_ASK_1, drawnFor }),
      { initialProps: { drawnFor: "answer:ask-1" }, wrapper: providerOf(client) }
    );
    try {
      await waitFor(() => expect(hook.result.current.kept).toBeDefined());
      expect(hook.result.current.keptPending).toBe(false);

      const landing = Promise.withResolvers<unknown>();
      answerAsk.mockImplementationOnce(() => landing.promise as never);
      act(() => hook.result.current.kept?.retry());
      await tick(0);
      expect(hook.result.current.keptPending).toBe(true);

      // Drawn for another subject, the surface holds nothing; drawn for it again, it holds again.
      hook.rerender({ drawnFor: "answer:ask-2" });
      expect(hook.result.current.keptPending).toBe(false);
      hook.rerender({ drawnFor: "answer:ask-1" });
      expect(hook.result.current.keptPending).toBe(true);

      await act(async () => {
        landing.resolve({ id: "ask-1", state: "answered" });
      });
      await tick(0);
      expect(hook.result.current.keptPending).toBe(false);

      // The kept write of another subject, which Dispatch refuses.
      hook.rerender({ drawnFor: "answer:ask-3" });
      await waitFor(() => expect(hook.result.current.kept).toBeDefined());
      const refused = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => refused.promise);
      act(() => hook.result.current.kept?.retry());
      await tick(0);
      expect(hook.result.current.keptPending).toBe(true);
      await act(async () => {
        refused.reject(verdict);
      });
      await tick(0);
      expect(hook.result.current.keptPending).toBe(false);
    } finally {
      hook.unmount();
      writes.clear();
    }
  } finally {
    answerAsk.mockRestore();
    realClock();
  }
});

// Two surfaces drawn for one subject after a reload both show the kept write with `alert: false`;
// pressing `kept.retry()` on one and stopping it again sets `alert: true` on that surface alone
// and keeps `alert: false` on the other.
test("of two surfaces drawn for one subject after a reload, both show the kept write with alert false, and only the surface whose Retry stopped again gets alert true", async () => {
  jest.useFakeTimers();
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  try {
    const { client, writes } = await reloadedAnswers(["ask-1"]);
    const drawn: DrawnAnswers = new Map();
    const page = render(answerSurfaces(client, drawn, ["turn", "margin"]));
    try {
      const [row] = writes.rows();
      expect(row).toMatchObject({ claimed: false, status: "refused", subject: "answer:ask-1" });
      expect(drawn.get("turn")?.kept?.id).toBe(row?.id);
      expect(drawn.get("turn")?.kept?.alert).toBe(false);
      expect(drawn.get("margin")?.kept?.id).toBe(row?.id);
      expect(drawn.get("margin")?.kept?.alert).toBe(false);

      // Retry from `turn`, let it go late, and stop it: `turn` alone gets `alert: true`.
      const retried = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => retried.promise);
      act(() => drawn.get("turn")?.kept?.retry());
      await tick(0);
      await tick(SEND_DEADLINE_MS);
      expect(drawn.get("turn")?.late).toEqual({ live: true, stopping: false });
      expect(drawn.get("margin")?.late).toEqual({ live: false, stopping: false });
      act(() => drawn.get("turn")?.stop());
      await act(async () => {
        retried.reject(
          new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch"))
        );
      });
      await tick(0);

      expect(drawn.get("turn")?.kept?.id).toBe(row?.id);
      expect(drawn.get("turn")?.kept?.alert).toBe(true);
      expect(drawn.get("margin")?.kept?.id).toBe(row?.id);
      expect(drawn.get("margin")?.kept?.alert).toBe(false);
    } finally {
      page.unmount();
      writes.clear();
    }
  } finally {
    answerAsk.mockRestore();
    realClock();
  }
});

// A surface that retried a kept write still receives `onKeptSuccess` and `onKeptError` when its
// container is hidden (e.g. an inactive tab panel kept mounted with the `hidden` attribute).
test("a surface that retried a kept write still receives onKeptSuccess and onKeptError while its container is hidden", async () => {
  jest.useFakeTimers();
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  try {
    const { client, writes } = await reloadedAnswers(["ask-1", "ask-3"]);
    const successes: unknown[] = [];
    const errors: Error[] = [];
    let latest: KeyedWriteResult<Ask, void, unknown> | undefined;
    function HiddenSurface({ drawnFor }: { readonly drawnFor: string }): null {
      latest = useKeyedWrite({
        ...ANSWER_OF_ASK_1,
        drawnFor,
        onKeptError: (error) => {
          errors.push(error);
        },
        onKeptSuccess: (data) => successes.push(data),
        subject: () => drawnFor,
      });
      return null;
    }
    const tree = (drawnFor: string, hidden: boolean) => (
      <QueryClientProvider client={client}>
        <div hidden={hidden}>
          <HiddenSurface drawnFor={drawnFor} />
        </div>
      </QueryClientProvider>
    );
    const page = render(tree("answer:ask-1", false));
    try {
      // Case 1: landing while hidden delivers `onKeptSuccess`.
      expect(latest?.kept).toBeDefined();
      const landed = Promise.withResolvers<unknown>();
      answerAsk.mockImplementationOnce(() => landed.promise as never);
      act(() => latest?.kept?.retry());
      await tick(0);
      page.rerender(tree("answer:ask-1", true));
      await act(async () => {
        landed.resolve({ id: "ask-1", state: "answered" });
      });
      await tick(0);
      expect(successes).toEqual([{ id: "ask-1", state: "answered" }]);

      // Case 2: Dispatch refusal while hidden delivers `onKeptError` and supersedes the row.
      page.rerender(tree("answer:ask-3", false));
      expect(latest?.kept).toBeDefined();
      const refused = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => refused.promise);
      act(() => latest?.kept?.retry());
      await tick(0);
      page.rerender(tree("answer:ask-3", true));
      await act(async () => {
        refused.reject(verdict);
      });
      await tick(0);
      expect(errors).toEqual([verdict]);
      expect(writes.rows()).toEqual([]);
    } finally {
      page.unmount();
      writes.clear();
    }
  } finally {
    answerAsk.mockRestore();
    realClock();
  }
});

// A press the reader stopped is said by the pressing surface's own error (`stoppedNote`, an alert);
// another surface drawn for the same subject reads the kept write from the store with `alert: false`
// (no second alert).
test("a surface's own stopped press is said by its own error, and another surface drawn for its subject sees kept with alert false", async () => {
  jest.useFakeTimers();
  const client = signedInClient();
  const writes = writesOf(client);
  const answerAsk = answerAskAnswers().mockRejectedValue(refusal);
  const drawn: DrawnAnswers = new Map();
  const page = render(answerSurfaces(client, drawn, ["pressing", "other"]));
  try {
    act(() => drawn.get("pressing")?.mutate());
    await waitFor(() => expect(answerAsk).toHaveBeenCalled());
    await stopTheLateWrite(client);

    const [row] = writes.rows();
    expect(row).toMatchObject({ claimed: false, status: "refused", subject: "answer:ask-1" });
    expect(drawn.get("pressing")?.error).toBeInstanceOf(SendStoppedError);
    expect(drawn.get("pressing")?.method).toBe("POST");
    expect(drawn.get("pressing")?.kept).toBeUndefined();
    expect(drawn.get("other")?.kept?.id).toBe(row?.id);
    expect(drawn.get("other")?.kept?.alert).toBe(false);

    page.rerender(answerSurfaces(client, drawn, ["other"]));
    expect(drawn.get("other")?.kept?.id).toBe(row?.id);
    expect(drawn.get("other")?.kept?.alert).toBe(false);
  } finally {
    page.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

// `keptPending` holds on every surface drawn for the subject while ANY non-own write of that
// subject is out in the store: resumed by reload, retried from Pending changes (with or without a
// reload), or pressed/retried by another surface.
test("keptPending holds on every surface drawn for a subject while any non-own write of it is out", async () => {
  jest.useFakeTimers();
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  try {
    const { client, writes } = await reloadedAnswers(["ask-1"]);
    const drawn: DrawnAnswers = new Map();
    const page = render(answerSurfaces(client, drawn, ["turn", "margin"]));
    const pending = () => [drawn.get("turn")?.keptPending, drawn.get("margin")?.keptPending];
    try {
      const id = writes.rows()[0]?.id ?? 0;
      expect(drawn.get("turn")?.kept?.id).toBe(id);
      expect(drawn.get("margin")?.kept?.id).toBe(id);
      expect(pending()).toEqual([false, false]);

      // 1. Retry from one surface (`turn`), stopped again: both surfaces hold `keptPending`.
      const retried = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => retried.promise);
      act(() => drawn.get("turn")?.kept?.retry());
      await tick(0);
      expect(pending()).toEqual([true, true]);
      await tick(SEND_DEADLINE_MS);
      act(() => drawn.get("turn")?.stop());
      await act(async () => {
        retried.reject(
          new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch"))
        );
      });
      await tick(0);
      expect(writes.rows()).toMatchObject([{ id, resumed: true, status: "refused" }]);
      expect(pending()).toEqual([false, false]);

      // 2. Pending changes' Retry of a resumed write: both surfaces hold `keptPending` until landing.
      const landing = Promise.withResolvers<unknown>();
      answerAsk.mockImplementationOnce(() => landing.promise as never);
      act(() => writes.retry(id));
      await tick(0);
      expect(pending()).toEqual([true, true]);
      await act(async () => {
        landing.resolve({ id: "ask-1", state: "answered" });
      });
      await tick(0);
      expect(writes.rows()).toEqual([]);
      expect(pending()).toEqual([false, false]);

      // 3. Another surface's fresh press (`turn.mutate()`): `turn` is `isPending` (not `keptPending`),
      //    and `margin` holds `keptPending` while `turn`'s press is out.
      const freshPress = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => freshPress.promise);
      act(() => drawn.get("turn")?.mutate());
      await tick(0);
      expect(writes.rows()).toMatchObject([{ resumed: false, subject: "answer:ask-1" }]);
      expect(drawn.get("turn")?.isPending).toBe(true);
      expect(pending()).toEqual([false, true]);

      // 4. Stop that fresh press (not resumed by a reload) and retry it from Pending changes:
      //    `margin` holds `keptPending` even though `resumed` is false.
      const freshId = writes.rows()[0]?.id ?? 0;
      await tick(SEND_DEADLINE_MS);
      act(() => drawn.get("turn")?.stop());
      await act(async () => {
        freshPress.reject(
          new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch"))
        );
      });
      await tick(0);
      expect(writes.rows()).toMatchObject([{ id: freshId, resumed: false, status: "refused" }]);
      expect(pending()).toEqual([false, false]);

      const pendingChangesRetry = Promise.withResolvers<unknown>();
      answerAsk.mockImplementationOnce(() => pendingChangesRetry.promise as never);
      act(() => writes.retry(freshId));
      await tick(0);
      expect(pending()).toEqual([false, true]);
      await act(async () => {
        pendingChangesRetry.resolve({ id: "ask-1", state: "answered" });
      });
      await tick(0);
      expect(writes.rows()).toEqual([]);
      expect(pending()).toEqual([false, false]);
    } finally {
      page.unmount();
      writes.clear();
    }
  } finally {
    answerAsk.mockRestore();
    realClock();
  }
});

// A write a reload resumed past `SEND_DEADLINE_MS` sets `late` on every surface drawn for the
// subject with `live: false` (so duplicate surfaces do not announce twice); Stop trying on either
// stops it and makes it `kept` with `alert: false` on both.
test("a write a reload resumed goes late on every surface drawn for its subject with live false, and Stop trying makes it kept with alert false", async () => {
  jest.useFakeTimers();
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const seedWrites = writesOf(signedInClient());
  try {
    void seedWrites
      .run({
        detail: null,
        kind: plainWrite,
        label: "Answer to “Ship?”",
        made: "saved",
        presentation: "indicator",
        request: answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
        subject: "answer:ask-1",
      })
      .catch(() => {});
    await settle();
    const key = seedWrites.rows()[0]?.key ?? "";
    const kept = keptWriteOf(key);
    seedWrites.clear();

    // Page 2, a moment after the press: the reload sends the write again on its own.
    const resent = Promise.withResolvers<never>();
    answerAsk.mockImplementationOnce(() => resent.promise);
    window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
    const client = signedInClient();
    const writes = writesOf(client);
    writes.resume("alice");
    const drawn: DrawnAnswers = new Map();
    const page = render(answerSurfaces(client, drawn, ["turn", "margin"]));
    const pending = () => [drawn.get("turn")?.keptPending, drawn.get("margin")?.keptPending];
    try {
      await tick(0);
      expect(answerAsk).toHaveBeenCalledTimes(2);
      const id = writes.rows()[0]?.id ?? 0;
      expect(writes.rows()).toMatchObject([{ id, resumed: true }]);
      expect(pending()).toEqual([true, true]);
      expect(drawn.get("turn")?.late).toBeUndefined();
      expect(drawn.get("margin")?.late).toBeUndefined();

      await tick(SEND_DEADLINE_MS);
      expect(writes.rows()).toMatchObject([{ id, status: "late" }]);
      expect(drawn.get("turn")?.late).toEqual({ live: false, stopping: false });
      expect(drawn.get("margin")?.late).toEqual({ live: false, stopping: false });
      expect(pending()).toEqual([true, true]);

      act(() => drawn.get("turn")?.stop());
      await tick(0);
      expect(drawn.get("turn")?.late).toEqual({ live: false, stopping: true });
      expect(drawn.get("margin")?.late).toEqual({ live: false, stopping: true });
      await act(async () => {
        resent.reject(
          new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch"))
        );
      });
      await tick(0);
      expect(writes.rows()).toMatchObject([{ id, status: "refused" }]);
      expect(drawn.get("turn")?.late).toBeUndefined();
      expect(drawn.get("margin")?.late).toBeUndefined();
      expect(drawn.get("turn")?.kept?.id).toBe(id);
      expect(drawn.get("turn")?.kept?.refusal).toBeInstanceOf(SendStoppedError);
      expect(drawn.get("turn")?.kept?.alert).toBe(false);
      expect(drawn.get("margin")?.kept?.id).toBe(id);
      expect(drawn.get("margin")?.kept?.alert).toBe(false);
      expect(pending()).toEqual([false, false]);
    } finally {
      page.unmount();
      writes.clear();
    }
  } finally {
    seedWrites.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

// A kept write is shown and made again as the request it was kept as, whose method its sentence
// reads: a write made by an attempt of its own that ended stopped before any request of it went
// out holds no request, and the surface drawn for its subject shows none, rather than a method
// it would have to guess.
test("a kept stopped write the store holds no request of is no kept write of the surface drawn for its subject", async () => {
  jest.useFakeTimers();
  const client = signedInClient();
  const writes = writesOf(client);
  const attempt = jest.fn(() => Promise.reject(refusal));
  try {
    void writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Answer to “Ship?”",
        method: "POST",
        presentation: "indicator",
        subject: "answer:ask-1",
        write: attempt,
      })
      .catch(() => {});
    await stopTheLateWrite(client);
    const [row] = writes.rows();
    expect(row).toMatchObject({ claimed: false, status: "refused", subject: "answer:ask-1" });
    expect(row?.status === "refused" ? row.refusal : undefined).toBeInstanceOf(SendStoppedError);
    expect(writes.requestOf(row?.id ?? 0)).toBeUndefined();

    const surface = renderHook(() => useKeyedWrite(ANSWER_OF_ASK_1), {
      wrapper: providerOf(client),
    });
    try {
      expect(surface.result.current.kept).toBeUndefined();
    } finally {
      surface.unmount();
    }
  } finally {
    writes.clear();
    realClock();
  }
});

// Dispatch's refusal of a kept write the surface made again is said once. A surface that says it
// itself (`onKeptError`) has the store let the refused write go before it does, so Pending
// changes holds no row of it to say it again; a surface that names no `onKeptError` says it in its
// kept note (`KeptSurfaceWrite.refused`), and the row stays in Pending changes.
test("a kept write's Retry that Dispatch refuses leaves the store where the surface names `onKeptError`, and stays there refused where it names none", async () => {
  jest.useFakeTimers();
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  try {
    const { client, writes } = await reloadedAnswers(["ask-1", "ask-3"]);
    const told: Error[] = [];
    const saying = renderHook(
      () =>
        useKeyedWrite({
          ...ANSWER_OF_ASK_1,
          onKeptError: (error) => {
            told.push(error);
          },
        }),
      { wrapper: providerOf(client) }
    );
    const leaving = renderHook(
      () =>
        useKeyedWrite({
          ...ANSWER_OF_ASK_1,
          drawnFor: "answer:ask-3",
          subject: () => "answer:ask-3",
        }),
      { wrapper: providerOf(client) }
    );
    try {
      await waitFor(() => expect(saying.result.current.kept).toBeDefined());
      await waitFor(() => expect(leaving.result.current.kept).toBeDefined());
      expect(writes.rows()).toHaveLength(2);

      const sayingRefused = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => sayingRefused.promise);
      act(() => saying.result.current.kept?.retry());
      await tick(0);
      await act(async () => {
        sayingRefused.reject(verdict);
      });
      await tick(0);
      expect(told).toEqual([verdict]);
      expect(writes.rows().filter((row) => row.subject === "answer:ask-1")).toEqual([]);

      const leavingRefused = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => leavingRefused.promise);
      act(() => leaving.result.current.kept?.retry());
      await tick(0);
      await act(async () => {
        leavingRefused.reject(verdict);
      });
      await tick(0);
      expect(writes.rows()).toMatchObject([
        { claimed: false, refusal: verdict, status: "refused", subject: "answer:ask-3" },
      ]);
    } finally {
      saying.unmount();
      leaving.unmount();
      writes.clear();
    }
  } finally {
    answerAsk.mockRestore();
    realClock();
  }
});
