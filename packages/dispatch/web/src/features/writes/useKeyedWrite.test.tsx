import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import {
  onlineManager,
  type QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { jump, realClock, settle, tick } from "../../__tests__/fake-clock";
import { keptTab } from "../../__tests__/kept-sends-harness";
import { renderOnQueue } from "../../__tests__/query-provider";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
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
import { SEND_DEADLINE_MS, SendExpiredError, SendStoppedError } from "./keyed-write";
import { PendingWritesIndicator } from "./PendingWritesIndicator";
import { type KeyedWriteResult, useKeyedWrite } from "./useKeyedWrite";
import { KEPT_SEND_RESUME_MS } from "./write-storage";
import { defineWriteKind, plainWrite, type Writes, writesOf } from "./write-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const refusal = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
const verdict = new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });

interface AnswerWriteSettled {
  readonly onError?: () => void;
  readonly onSuccess?: (data: unknown) => void;
}

function renderAnswerWrite(settled: AnswerWriteSettled = {}) {
  return renderOnQueue(() =>
    useKeyedWrite({
      inline: true,
      label: () => "Answer to “Ship?”",
      ...settled,
      method: "POST",
      write: (input: { selected: string[] }, bounds) =>
        api.answerAsk("ask-1", { expected_edited_at: null, ...input }, bounds),
    })
  );
}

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

    answerAsk.mockRejectedValueOnce(verdict);
    act(() => hook.result.current.retry());
    await tick(0);
    expect(answerAsk.mock.calls.at(-1)?.[2]?.key).toBe(stoppedKey);
    expect(hook.result.current.error).toBe(verdict);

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

    answerAsk.mockResolvedValueOnce({ id: "ask-1" } as never);
    act(() => hook.result.current.mutate({ selected: ["Hold"] }));
    await tick(0);
    expect(hook.result.current.isSuccess).toBe(true);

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

const overList: WriteRequest = {
  body: { expected: { title: ["Old", "Mine"] }, title: "Mine, more" },
  method: "PATCH",
  path: "/api/v1/priorities/p1",
};
const overOne: WriteRequest = {
  ...overList,
  body: { expected: { title: "Old" }, title: "Mine, more" },
};

const listWrite = defineWriteKind<{ readonly list: boolean }>({
  fallback: (detail, refusal) =>
    detail.list && refusal instanceof ApiError && refusal.code === "INVALID_JSON"
      ? { detail: { list: false }, request: overOne }
      : undefined,
  kept: (value): value is { readonly list: boolean } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "list") === "boolean",
  name: "test-hook-list",
});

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
        onSettled: () => client.invalidateQueries({ queryKey: ["things"] }),
        write: () => answer.promise,
      }),
    { wrapper }
  );
  return { answer, client, hook, reads, server, stopReading };
}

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

test("a write that holds its query lets the reads it held go once its refusal is rolled back", async () => {
  const tab = keptTab();
  const { answer, client, hook, reads, stopReading } = renderHeldWrite();
  try {
    await waitFor(() => expect(reads).toEqual(["before"]));
    act(() => hook.result.current.mutate());
    await act(async () => {
      void client.invalidateQueries({ queryKey: ["things"] });
    });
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

test("a surface shows a kept stopped write of its subject without claiming it, and its Retry keeps the key", async () => {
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
    const originalKey = writes.rows()[0]?.key ?? "";
    const kept = keptWriteOf(originalKey);
    writes.clear();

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
      expect(afterWrites.rows()).toMatchObject([{ claimed: false, status: "refused" }]);
      expect(second.result.current.kept?.id).toBe(afterWrites.rows()[0]?.id);
      expect(second.result.current.kept?.alert).toBe(false);

      first.rerender({ drawnFor: "answer:ask-2" });
      await waitFor(() => expect(first.result.current.kept).toBeUndefined());
      expect(second.result.current.kept?.id).toBe(afterWrites.rows()[0]?.id);

      second.unmount();
      expect(afterWrites.rows()).toMatchObject([{ claimed: false, status: "refused" }]);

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

    const retried = Promise.withResolvers<never>();
    answerAsk.mockImplementationOnce(() => retried.promise);
    act(() => hook.result.current.retry());
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[2].key).toBe(firstKey);
    expect(writes.rows()).toMatchObject([{ key: firstKey, status: "sending" }]);
    expect(writes.rows()).toHaveLength(1);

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

test("switching drawnFor while a kept retry is in flight hides the earlier subject's late state and drops its callbacks", async () => {
  jest.useFakeTimers();
  const seedWrites = writesOf(signedInClient());
  const answerAsk = answerAskAnswers().mockImplementation(
    () => Promise.withResolvers<never>().promise
  );

  try {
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

const ANSWER_OF_ASK_1 = {
  drawnFor: "answer:ask-1",
  inline: true,
  label: () => "Answer to “Ship?”",
  made: "saved",
  request: () => answerAskRequest("ask-1", { expected_edited_at: null, selected: ["Ship"] }),
  subject: () => "answer:ask-1",
  target: () => undefined,
} as const;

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

function listedAnswer(
  buildable: () => boolean = () => true,
  inline: (choice: string, refused: Error) => boolean = () => false
) {
  const answerAsk = answerAskAnswers();
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { gcTime: Infinity, retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const hook = renderHook(
    () =>
      useKeyedWrite({
        inline,
        label: () => "Answer to “Ship?”",
        made: "saved",
        request: (choice: string) => {
          if (!buildable()) throw new Error("request could not be built");
          return answerAskRequest("ask-1", { expected_edited_at: null, selected: [choice] });
        },
        subject: () => "answer:ask-1",
        target: () => undefined,
      }),
    { wrapper: providerOf(client) }
  );
  const writes = writesOf(client);
  const listRetry = async () => {
    act(() => writes.retry(writes.rows()[0]?.id ?? 0));
    await tick(0);
  };
  const retry = async () => {
    act(() => hook.result.current.retry());
    await tick(0);
  };
  return { answerAsk, client, hook, listRetry, retry, writes };
}

async function stoppedAndTooOld(buildable?: () => boolean) {
  const page = listedAnswer(buildable);
  const { answerAsk, client, hook, retry, writes } = page;
  answerAsk.mockRejectedValue(refusal);
  act(() => hook.result.current.mutate("Ship"));
  await stopTheLateWrite(client);
  const oldKey = writes.rows()[0]?.key ?? "";
  const tries = answerAsk.mock.calls.length;

  await jump(IDEMPOTENCY_KEY_TTL_MS);
  await retry();
  expect(hook.result.current.error).toBeInstanceOf(SendExpiredError);
  expect(answerAsk, "a key too old went out").toHaveBeenCalledTimes(tries);
  expect(writes.rows()).toMatchObject([{ key: oldKey, status: "refused" }]);

  answerAsk.mockResolvedValue({ id: "ask-1" } as never);
  return { ...page, oldKey, tries };
}

async function refusedAnswer(buildable?: () => boolean) {
  const page = listedAnswer(buildable);
  const { answerAsk, hook, writes } = page;
  answerAsk.mockRejectedValue(verdict);
  act(() => hook.result.current.mutate("Ship"));
  await tick(0);
  expect(hook.result.current.error).toBe(verdict);
  expect(writes.rows()).toMatchObject([{ refusal: verdict, status: "refused" }]);

  answerAsk.mockResolvedValue({ id: "ask-1" } as never);
  return { ...page, tries: answerAsk.mock.calls.length };
}

// If this test fails because it is brittle, delete it.
test("a surface's Retry of a stopped write whose key is too old saves it under a new key and leaves no row of the old one", async () => {
  jest.useFakeTimers();
  const { answerAsk, hook, oldKey, retry, tries, writes } = await stoppedAndTooOld();

  try {
    await retry();

    expect(hook.result.current.isSuccess).toBe(true);
    expect(answerAsk).toHaveBeenCalledTimes(tries + 1);
    expect(answerAsk.mock.calls.at(-1)?.[2].key).not.toBe(oldKey);
    expect(writes.rows(), "the old row stayed, with a Retry of its own").toEqual([]);
    expect(window.sessionStorage.getItem(`dispatch.write:${oldKey}`)).toBeNull();
  } finally {
    hook.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

// If this test fails because it is brittle, delete it.
test("a too old write's row stays while its Retry cannot be built, and goes with the Retry that saves it", async () => {
  jest.useFakeTimers();
  let buildable = true;
  const { answerAsk, hook, oldKey, retry, tries, writes } = await stoppedAndTooOld(() => buildable);

  try {
    buildable = false;
    await retry();
    expect(answerAsk).toHaveBeenCalledTimes(tries);
    expect(writes.rows()).toMatchObject([{ key: oldKey, status: "refused" }]);
    expect(window.sessionStorage.getItem(`dispatch.write:${oldKey}`)).not.toBeNull();

    buildable = true;
    await retry();
    expect(hook.result.current.isSuccess).toBe(true);
    expect(answerAsk).toHaveBeenCalledTimes(tries + 1);
    expect(writes.rows(), "the old row stayed, with a Retry of its own").toEqual([]);
  } finally {
    hook.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

// If this test fails because it is brittle, delete it.
test("a too old write that the list's Retry sent and nobody answered leaves no row once the page's Retry saves it", async () => {
  jest.useFakeTimers();
  const { answerAsk, client, hook, listRetry, oldKey, retry, writes } = await stoppedAndTooOld();

  try {
    answerAsk.mockRejectedValue(refusal);
    await listRetry();
    await stopTheLateWrite(client);
    const [stopped, ...more] = writes.rows();
    expect(stopped?.status).toBe("refused");
    expect(stopped?.key).not.toBe(oldKey);
    expect(more).toEqual([]);

    answerAsk.mockResolvedValue({ id: "ask-1" } as never);
    await retry();
    expect(hook.result.current.isSuccess).toBe(true);
    expect(writes.rows(), "the list's row stayed, with a Retry of its own").toEqual([]);
  } finally {
    hook.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

for (const [ended, press] of [
  ["a too old write", stoppedAndTooOld],
  ["a write Dispatch refused", refusedAnswer],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`${ended} that the list's Retry saves is offered no more by the page that pressed it`, async () => {
    jest.useFakeTimers();
    const { answerAsk, hook, listRetry, retry, tries, writes } = await press();

    try {
      await listRetry();
      expect(answerAsk).toHaveBeenCalledTimes(tries + 1);
      expect(writes.rows()).toEqual([]);
      expect(hook.result.current.error, "the page still offers the saved change").toBeNull();

      await retry();
      expect(answerAsk, "the page saved the change once more").toHaveBeenCalledTimes(tries + 1);
    } finally {
      hook.unmount();
      writes.clear();
      answerAsk.mockRestore();
      realClock();
    }
  });
}

// If this test fails because it is brittle, delete it.
test("a write Dispatch refused leaves no row once the page's Retry saves it", async () => {
  jest.useFakeTimers();
  const { answerAsk, hook, retry, tries, writes } = await refusedAnswer();

  try {
    await retry();
    expect(hook.result.current.isSuccess).toBe(true);
    expect(answerAsk).toHaveBeenCalledTimes(tries + 1);
    expect(writes.rows(), "the refused row stayed, with a Retry of its own").toEqual([]);
  } finally {
    hook.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

// If this test fails because it is brittle, delete it.
test("a refused write's row stays while its Retry cannot be built, and the page offers it no more once the list saves it", async () => {
  jest.useFakeTimers();
  let buildable = true;
  const { answerAsk, hook, listRetry, retry, tries, writes } = await refusedAnswer(() => buildable);

  try {
    buildable = false;
    await retry();
    expect(hook.result.current.error?.message).toBe("request could not be built");
    expect(writes.rows()).toMatchObject([{ refusal: verdict, status: "refused" }]);

    buildable = true;
    await listRetry();
    expect(answerAsk).toHaveBeenCalledTimes(tries + 1);
    expect(writes.rows()).toEqual([]);
    expect(hook.result.current.error, "the page still offers the saved change").toBeNull();
  } finally {
    hook.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

const refusedAnew = () =>
  Promise.reject(new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" }));

const REFUSED_AFTER_UNSEEN =
  "Not saved: Answer to “Ship?” — the key names another write. An earlier save may have gone through.";

function refusedRow(client: QueryClient): string | null {
  const list = render(<PendingWritesIndicator />, { wrapper: providerOf(client) });
  try {
    return screen.getByText(/^Not saved:/u).textContent;
  } finally {
    list.unmount();
  }
}

for (const from of ["page", "list"] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a too old write that the ${from}'s Retry sends and Dispatch refuses says an earlier save may have gone through, also after a reload`, async () => {
    jest.useFakeTimers();
    const { answerAsk, client, hook, listRetry, oldKey, retry, tries, writes } =
      await stoppedAndTooOld();
    const again = from === "page" ? retry : listRetry;
    const reloaded = signedInClient();

    try {
      answerAsk.mockImplementation(refusedAnew);
      await again();
      expect(refusedRow(client)).toBe(REFUSED_AFTER_UNSEEN);
      await again();
      expect(refusedRow(client), "the second refusal cleared the mark").toBe(REFUSED_AFTER_UNSEEN);
      const keys = answerAsk.mock.calls.slice(tries).map(([, , bounds]) => bounds.key);
      expect(new Set([oldKey, ...keys]).size).toBe(3);
      expect(keptWriteOf(keys.at(-1) ?? "")).toMatchObject({ unseen: "elsewhere" });

      hook.unmount();
      writesOf(reloaded).resume("alice");
      expect(refusedRow(reloaded)).toBe(REFUSED_AFTER_UNSEEN);
    } finally {
      hook.unmount();
      writes.clear();
      writesOf(reloaded).clear();
      answerAsk.mockRestore();
      realClock();
    }
  });
}

// If this test fails because it is brittle, delete it.
test("a Retry after refusals that only the page showed still says that an earlier save may have gone through", async () => {
  jest.useFakeTimers();
  const { answerAsk, client, hook, retry, writes } = listedAnswer(
    undefined,
    (_choice, refused) => refused instanceof ApiError && refused.code === "SHOWN_ON_PAGE"
  );

  try {
    answerAsk.mockRejectedValue(refusal);
    act(() => hook.result.current.mutate("Ship"));
    await stopTheLateWrite(client);

    answerAsk.mockImplementation(() =>
      Promise.reject(new ApiError(422, { code: "SHOWN_ON_PAGE", error: "refused on the page" }))
    );
    await retry();
    await retry();
    expect(hook.result.current.error?.message).toBe("refused on the page");
    expect(writes.rows()).toEqual([]);

    answerAsk.mockImplementation(refusedAnew);
    await retry();
    expect(refusedRow(client)).toBe(REFUSED_AFTER_UNSEEN);
  } finally {
    hook.unmount();
    writes.clear();
    answerAsk.mockRestore();
    realClock();
  }
});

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

async function reloadedAnswers(
  askIds: readonly string[]
): Promise<{ readonly client: QueryClient; readonly writes: Writes }> {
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

function providerOf(client: QueryClient) {
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
}

type DrawnAnswers = Map<string, KeyedWriteResult<Ask, void, unknown>>;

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

      hook.rerender({ drawnFor: "answer:ask-2" });
      expect(hook.result.current.keptPending).toBe(false);
      hook.rerender({ drawnFor: "answer:ask-1" });
      expect(hook.result.current.keptPending).toBe(true);

      await act(async () => {
        landing.resolve({ id: "ask-1", state: "answered" });
      });
      await tick(0);
      expect(hook.result.current.keptPending).toBe(false);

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

      const freshPress = Promise.withResolvers<never>();
      answerAsk.mockImplementationOnce(() => freshPress.promise);
      act(() => drawn.get("turn")?.mutate());
      await tick(0);
      expect(writes.rows()).toMatchObject([{ resumed: false, subject: "answer:ask-1" }]);
      expect(drawn.get("turn")?.isPending).toBe(true);
      expect(pending()).toEqual([false, true]);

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
