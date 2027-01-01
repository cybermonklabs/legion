import { beforeAll, expect, jest, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { realClock, tick } from "../../__tests__/fake-clock";
import { renderOnQueue } from "../../__tests__/query-provider";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { ApiError, NetworkError } from "../../api/client";
import type { Issue, IssueDetails } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { leftOpenBy, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { useIssueAssignee } from "./useIssueAssignee";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function renderAssignee() {
  return renderOnQueue(() => useIssueAssignee("CORE-1", null));
}

const hosts: Readonly<Record<string, string | null>> = { "CORE-1": null, "CORE-2": "dave" };

function dispatchHoldingAssignee() {
  const held = { answering: false, assignee: null as string | null };
  const answers = new Map<string, Issue>();
  const patchIssue = answerIssuePatches().mockImplementation((key, input, bounds) => {
    let answer = answers.get(bounds.key);
    if (answer === undefined) {
      held.assignee = input.assignee ?? null;
      answer = { assignee: held.assignee, key } as Issue;
      answers.set(bounds.key, answer);
    }
    return held.answering
      ? Promise.resolve(answer)
      : Promise.reject(new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch")));
  });
  return { held, patchIssue };
}

test("picking again the assignee a stopped save carried goes under its own key and lands", async () => {
  jest.useFakeTimers();
  const { held, patchIssue } = dispatchHoldingAssignee();
  const { client, hook } = renderAssignee();

  try {
    act(() => hook.result.current.submit("alice"));
    await stopTheLateWrite(client);
    expect(hook.result.current.failed).toBe(true);
    const stoppedKey = patchIssue.mock.calls[0]?.[2]?.key;

    held.answering = true;
    act(() => hook.result.current.submit("bob"));
    await tick(1_000);
    expect(held.assignee).toBe("bob");

    act(() => hook.result.current.submit("alice"));
    await tick(1_000);

    const back = patchIssue.mock.calls.at(-1);
    expect(back?.[1]).toEqual({ assignee: "alice" });
    expect(back?.[2]?.key).not.toBe(stoppedKey);
    expect(held.assignee).toBe("alice");
    expect(hook.result.current.failed).toBe(false);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("the control's Retry after a stopped save goes under that save's key", async () => {
  jest.useFakeTimers();
  const { held, patchIssue } = dispatchHoldingAssignee();
  const { client, hook } = renderAssignee();

  try {
    act(() => hook.result.current.submit("alice"));
    await stopTheLateWrite(client);
    const stoppedKey = patchIssue.mock.calls[0]?.[2]?.key;
    const stopped = patchIssue.mock.calls.length;

    held.answering = true;
    const { retry } = hook.result.current;
    expect(retry).toBeDefined();
    act(() => retry?.());
    await tick(1_000);

    expect(patchIssue).toHaveBeenCalledTimes(stopped + 1);
    expect(patchIssue.mock.calls.at(-1)?.[2]?.key).toBe(stoppedKey);
    expect(held.assignee).toBe("alice");
    expect(hook.result.current.failed).toBe(false);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("Discard after a stopped save drops the refusal and leaves nothing in Pending changes", async () => {
  jest.useFakeTimers();
  const { patchIssue } = dispatchHoldingAssignee();
  const { client, hook } = renderAssignee();

  try {
    expect(hook.result.current.discard).toBeUndefined();
    act(() => hook.result.current.submit("alice"));
    await stopTheLateWrite(client);
    expect(hook.result.current.failed).toBe(true);
    expect(writesOf(client).rows()).toHaveLength(1);
    const sent = patchIssue.mock.calls.length;

    act(() => hook.result.current.discard?.());

    expect(hook.result.current).toMatchObject({
      discard: undefined,
      error: undefined,
      failed: false,
      retry: undefined,
      shown: null,
    });
    expect(writesOf(client).rows()).toEqual([]);
    expect(patchIssue).toHaveBeenCalledTimes(sent);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("a pick that may have been saved keeps its doubt under each new key, and offers no Retry once Dispatch refuses it for good", async () => {
  jest.useFakeTimers();
  const patchIssue = answerIssuePatches()
    .mockImplementation(async () => {
      throw refusedBeforeKey();
    })
    .mockRejectedValueOnce(new NetworkError("/api/v1/issues/CORE-1", new TypeError("Lost")));
  const { hook } = renderAssignee();
  const doubt = stoppedWriteNote("the assignee of CORE-1", "saved", {
    method: "PATCH",
    stopped: leftOpenBy(refusedBeforeKey(), "elsewhere"),
  });
  const retryIt = async () => {
    act(() => hook.result.current.retry?.());
    await tick(1_000);
  };

  try {
    act(() => hook.result.current.submit("alice"));
    await tick(2_000);
    expect(hook.result.current.error).toBe(doubt);

    await retryIt();
    expect(hook.result.current.error).toBe(doubt);
    expect(patchIssue.mock.calls.map(([, , bounds]) => bounds.key)).toEqual([
      patchIssue.mock.calls[0]?.[2].key ?? "",
      patchIssue.mock.calls[0]?.[2].key ?? "",
      expect.not.stringMatching(patchIssue.mock.calls[0]?.[2].key ?? ""),
    ]);

    patchIssue.mockRejectedValue(
      new ApiError(413, { code: "CAP_EXCEEDED", error: "The change is too long" })
    );
    await retryIt();
    expect(hook.result.current).toMatchObject({
      error:
        "Dispatch has not confirmed the assignee of CORE-1: it may have been saved. " +
        'Dispatch\'s last answer: "The change is too long".',
      retry: undefined,
    });
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("a pick that may have been saved, with a newer pick behind it, says that the newer one is stored last", async () => {
  jest.useFakeTimers();
  const newer = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementation((_key, input) =>
      input.assignee === "alice" ? Promise.reject(refusedBeforeKey()) : newer.promise
    )
    .mockRejectedValueOnce(new NetworkError("/api/v1/issues/CORE-1", new TypeError("Lost")));
  const { hook } = renderAssignee();

  try {
    act(() => hook.result.current.submit("alice"));
    await tick(0);
    act(() => hook.result.current.submit("bob"));
    await tick(2_000);
    expect(hook.result.current).toMatchObject({
      error: stoppedWriteNote("the assignee of CORE-1", "saved", {
        anew: "The newer change shown goes to Dispatch after it, so that one is stored last.",
        stopped: refusedBeforeKey(),
      }),
      pending: true,
      retry: undefined,
    });
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("Pending changes retries the stopped pick under its own key after the picker changes issue", async () => {
  jest.useFakeTimers();
  const { held, patchIssue } = dispatchHoldingAssignee();
  let issueKey = "CORE-1";
  const { client, hook } = renderOnQueue(() => useIssueAssignee(issueKey, hosts[issueKey] ?? null));

  try {
    act(() => hook.result.current.submit("alice"));
    await stopTheLateWrite(client);
    const stoppedKey = patchIssue.mock.calls[0]?.[2]?.key;
    const stopped = patchIssue.mock.calls.length;

    issueKey = "CORE-2";
    hook.rerender();
    expect(hook.result.current.error).toBeUndefined();
    held.answering = true;
    const [refused] = writesOf(client).rows();
    expect(refused).toMatchObject({ claimed: false, status: "refused", target: "issue:CORE-1" });
    if (refused === undefined) throw new Error("The stopped pick is not in Pending changes.");
    act(() => writesOf(client).retry(refused.id));
    await tick(1_000);

    expect(patchIssue).toHaveBeenCalledTimes(stopped + 1);
    const again = patchIssue.mock.calls.at(-1);
    expect(again?.[0]).toBe("CORE-1");
    expect(again?.[1]).toEqual({ assignee: "alice" });
    expect(again?.[2]?.key).toBe(stoppedKey);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("retrying a stopped pick in Pending changes leaves the new issue's assignee drawn", async () => {
  jest.useFakeTimers();
  const { held, patchIssue } = dispatchHoldingAssignee();
  let issueKey = "CORE-1";
  const { client, hook } = renderOnQueue(() => useIssueAssignee(issueKey, hosts[issueKey] ?? null));

  try {
    act(() => hook.result.current.submit("alice"));
    await stopTheLateWrite(client);

    issueKey = "CORE-2";
    hook.rerender();
    held.answering = true;
    const [refused] = writesOf(client).rows();
    expect(refused).toMatchObject({ claimed: false, status: "refused" });
    if (refused === undefined) throw new Error("The stopped pick is not in Pending changes.");
    act(() => writesOf(client).retry(refused.id));

    expect(hook.result.current.shown).toBe("dave");
    await tick(1_000);
    expect(patchIssue.mock.calls.at(-1)?.[0]).toBe("CORE-1");
    expect(hook.result.current.shown).toBe("dave");
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("a pick's hold is not drawn once the host draws the control for another issue", async () => {
  jest.useFakeTimers();
  const patchIssue = answerIssuePatches().mockImplementation(
    async (key, input) => ({ assignee: input.assignee ?? null, key }) as Issue
  );
  let issueKey = "CORE-1";
  const { hook } = renderOnQueue(() => useIssueAssignee(issueKey, hosts[issueKey] ?? null));

  try {
    act(() => hook.result.current.submit("alice"));
    expect(hook.result.current.shown).toBe("alice");
    issueKey = "CORE-2";
    hook.rerender();

    expect(hook.result.current.shown).toBe("dave");
    await tick(1_000);
    expect(patchIssue.mock.calls.at(-1)?.[0]).toBe("CORE-1");
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("a pick waiting behind a save is still saved when a pick on another issue waits too", async () => {
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementation(async (key, input) => ({ assignee: input.assignee ?? null, key }) as Issue);
  let issueKey = "CORE-1";
  const { hook } = renderOnQueue(() => useIssueAssignee(issueKey, null));

  try {
    act(() => hook.result.current.submit("alice"));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    act(() => hook.result.current.submit("bob"));
    issueKey = "CORE-2";
    hook.rerender();
    act(() => hook.result.current.submit("carol"));

    await act(async () => {
      first.resolve({ assignee: "alice", key: "CORE-1" } as Issue);
      await first.promise;
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(3));
    const sent = patchIssue.mock.calls.map(([key, input]) => [key, input]);
    expect(sent.filter(([key]) => key === "CORE-1")).toEqual([
      ["CORE-1", { assignee: "alice" }],
      ["CORE-1", { assignee: "bob" }],
    ]);
    expect(sent.filter(([key]) => key === "CORE-2")).toEqual([["CORE-2", { assignee: "carol" }]]);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

test("a refusal after the picker moves to another issue stays in Pending changes", async () => {
  const first = Promise.withResolvers<Issue>();
  const retry = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => retry.promise);
  let issueKey = "CORE-1";
  const { client, hook } = renderOnQueue(() => useIssueAssignee(issueKey, hosts[issueKey] ?? null));
  const writes = writesOf(client);
  const reason = new Error("Dispatch refused the assignee");

  try {
    await act(async () => hook.result.current.submit("alice"));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    issueKey = "CORE-2";
    hook.rerender();
    await act(async () => first.reject(reason));

    expect(writes.rows()).toEqual([
      expect.objectContaining({ refusal: reason, status: "refused", target: "issue:CORE-1" }),
    ]);
    expect(hook.result.current).toMatchObject({ failed: false, retry: undefined, shown: "dave" });

    const [refused] = writes.rows();
    if (refused === undefined) throw new Error("The refusal is not in Pending changes.");
    issueKey = "CORE-1";
    hook.rerender();
    await act(async () => writes.retry(refused.id));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    await act(async () => retry.reject(reason));

    expect(writes.rows()).toEqual([
      expect.objectContaining({ refusal: reason, status: "refused", target: "issue:CORE-1" }),
    ]);
    expect(hook.result.current.failed).toBe(false);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

test.each(["unmounts", "changes issue"] as const)(
  "a refusal shown by the picker goes to Pending changes when the picker %s",
  async (leaves) => {
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockReturnValueOnce(save.promise);
    let issueKey = "CORE-1";
    const { client, hook } = renderOnQueue(() =>
      useIssueAssignee(issueKey, hosts[issueKey] ?? null)
    );
    const indicator = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    const reason = new ApiError(422, {
      code: "ASSIGNEE_NOT_ALLOWED",
      error: "Dispatch refused the assignee",
    });
    try {
      await act(async () => hook.result.current.submit("alice"));
      expect(patchIssue).toHaveBeenCalledTimes(1);
      await act(async () => save.reject(reason));

      expect(hook.result.current.error).toBe(reason.message);
      expect(hook.result.current.retry).toBeDefined();
      expect(screen.queryByRole("region", { name: "Pending changes" })).not.toBeInTheDocument();

      if (leaves === "unmounts") {
        hook.unmount();
      } else {
        issueKey = "CORE-2";
        hook.rerender();
        expect(hook.result.current.shown).toBe("dave");
      }

      const pending = screen.getByRole("region", { name: "Pending changes" });
      expect(pending).toHaveTextContent("CORE-1 assigned to alice");
      expect(pending).toHaveTextContent(reason.message);
      expect(within(pending).getByRole("button", { name: "Retry" })).toBeInTheDocument();
      expect(within(pending).getByRole("button", { name: "Discard" })).toBeInTheDocument();
      if (leaves === "changes issue") {
        expect(hook.result.current.error).toBeUndefined();
        expect(hook.result.current.retry).toBeUndefined();
      }
    } finally {
      indicator.unmount();
      hook.unmount();
      patchIssue.mockRestore();
    }
  }
);

test.each(["the reader picks again", "a newer pick is saved", "the reader retries"] as const)(
  "the picker settles its held refusal when %s",
  async (ends) => {
    const first = Promise.withResolvers<Issue>();
    const second = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches()
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);
    const { client, hook } = renderAssignee();
    const writes = writesOf(client);
    const reason = new Error("Dispatch refused the assignee");
    try {
      await act(async () => hook.result.current.submit("alice"));
      if (ends === "a newer pick is saved") {
        await act(async () => hook.result.current.submit("bob"));
      }
      await act(async () => first.reject(reason));

      expect(hook.result.current.error).toBe(reason.message);
      expect(writes.rows()).toContainEqual(
        expect.objectContaining({ claimed: true, refusal: reason, status: "refused" })
      );

      if (ends === "the reader picks again") {
        await act(async () => hook.result.current.submit("bob"));
      } else if (ends === "the reader retries") {
        const { retry } = hook.result.current;
        expect(retry).toBeDefined();
        await act(async () => retry?.());
      }
      const assignee = ends === "the reader retries" ? "alice" : "bob";
      expect(patchIssue.mock.calls[1]?.[1]).toEqual({ assignee });

      if (ends !== "a newer pick is saved") {
        expect(writes.rows()).toHaveLength(1);
        expect(writes.rows()[0]?.status).toBe("sending");
        expect(hook.result.current.error).toBeUndefined();
      }
      await act(async () => second.resolve({ assignee, key: "CORE-1" } as Issue));
      expect(writes.rows()).toEqual([]);
      expect(hook.result.current.error).toBeUndefined();
    } finally {
      hook.unmount();
      patchIssue.mockRestore();
    }
  }
);

test("a refused pick of one issue after a refused save of another rolls back to its own detail", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  let issueKey = "CORE-1";
  const { client, hook } = renderOnQueue(() => useIssueAssignee(issueKey, hosts[issueKey] ?? null));
  const core1 = { assignee: null, key: "CORE-1" } as IssueDetails;
  const core2 = { assignee: "dave", key: "CORE-2" } as IssueDetails;
  client.setQueryData(["issue", "CORE-1"], core1);
  client.setQueryData(["issue", "CORE-2"], core2);

  try {
    act(() => hook.result.current.submit("alice"));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    issueKey = "CORE-2";
    hook.rerender();
    await act(async () => hook.result.current.submit("carol"));
    expect(client.getQueryData<IssueDetails>(["issue", "CORE-2"])).toEqual({
      ...core2,
      assignee: "carol",
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));

    await act(async () => {
      first.reject(new Error("refused"));
    });
    await waitFor(() =>
      expect(client.getQueryData<IssueDetails>(["issue", "CORE-1"])).toEqual(core1)
    );
    expect(client.getQueryData<IssueDetails>(["issue", "CORE-2"])).toEqual({
      ...core2,
      assignee: "carol",
    });
    await act(async () => {
      second.reject(new Error("refused"));
    });

    await waitFor(() =>
      expect(client.getQueryData<IssueDetails>(["issue", "CORE-2"])).toEqual(core2)
    );
    expect(client.getQueryData<IssueDetails>(["issue", "CORE-1"])).toEqual(core1);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});
