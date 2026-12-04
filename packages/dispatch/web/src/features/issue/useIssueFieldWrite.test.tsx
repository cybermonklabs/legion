import { beforeAll, expect, jest, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";

import { endAsAReload } from "../../__tests__/draft-matrix-fixture";
import { realClock, tick } from "../../__tests__/fake-clock";
import { keptWrites } from "../../__tests__/kept-sends-harness";
import { renderOnQueue } from "../../__tests__/query-provider";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { ApiError, issuePatchRequest, NetworkError } from "../../api/client";
import type { Issue, IssueDetails } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS, SendExpiredError, SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { resetWriteStorage } from "../writes/write-storage";
import { plainWrite, writesOf } from "../writes/write-store";
import { useIssueAssignee } from "./useIssueAssignee";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The assignee field of CORE-1 over one app's queue, with alice signed in: the field every
 *  single-field issue write is made through (`useIssueFieldWrite`). Its host passes no assignee,
 *  as CORE-1 has none here. */
function renderAssignee() {
  return renderOnQueue(() => useIssueAssignee("CORE-1", null));
}

/** The assignee each issue's host passes, read from caches these rows never write. */
const hosts: Readonly<Record<string, string | null>> = { "CORE-1": null, "CORE-2": "dave" };

/** CORE-1's assignee as Dispatch holds it, answering its patches as it keeps a key
 *  (`api/request_keys.go`): the first request under a key makes the change, and each later one
 *  under it is answered with that answer, nothing made again. While the line is down no answer
 *  comes back, though the change was made. */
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

const unreachable = new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));
const notAllowed = new ApiError(422, {
  code: "ASSIGNEE_NOT_ALLOWED",
  error: "Dispatch refused the assignee",
});

test("a stopped write stays kept when a new pick of the field is pressed, and after that pick is refused and the page reloads it is still there for Retry or Discard", async () => {
  jest.useFakeTimers();
  const patchIssue = answerIssuePatches().mockImplementation((_key, input) =>
    Promise.reject(input.assignee === "alice" ? unreachable : notAllowed)
  );
  let page = renderAssignee();
  try {
    act(() => page.hook.result.current.submit("alice"));
    await stopTheLateWrite(page.client);
    const [stopped] = writesOf(page.client).rows();
    expect(stopped).toMatchObject({ claimed: false, status: "refused" });
    const slot = `dispatch.write:${stopped?.key}`;
    expect(keptWrites()).toEqual([slot]);

    act(() => page.hook.result.current.submit("bob"));
    expect(page.hook.result.current.stopped).toBeUndefined();
    await tick(0);
    expect(page.hook.result.current.error).toBe(notAllowed.message);
    expect(keptWrites()).toContain(slot);
    expect(writesOf(page.client).rows()).toContain(stopped);
    const attempts = patchIssue.mock.calls.length;

    endAsAReload(() => {
      page.hook.unmount();
      resetWriteStorage();
    });
    page = renderAssignee();
    const writes = writesOf(page.client);
    act(() => writes.resume("alice"));
    await tick(0);
    expect(patchIssue).toHaveBeenCalledTimes(attempts);
    const kept = writes.rows().find((row) => row.key === stopped?.key);
    expect(kept).toMatchObject({
      claimed: false,
      refusal: expect.any(SendStoppedError),
      status: "refused",
    });
    act(() => expect(writes.discard(kept?.id ?? 0)).toBe(true));
    expect(keptWrites()).not.toContain(slot);
  } finally {
    page.hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("a stopped write stays kept when its same-key Retry waits its turn and a newer pick that Dispatch then refuses joins: the Retry is not discarded and the record stays", async () => {
  jest.useFakeTimers();
  const blocker = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation((_key, input) =>
    input.priority === 2
      ? blocker.promise
      : Promise.reject(input.assignee === "alice" ? unreachable : notAllowed)
  );
  const { client, hook } = renderAssignee();
  const writes = writesOf(client);
  try {
    act(() => hook.result.current.submit("alice"));
    await stopTheLateWrite(client);
    const stoppedKey = patchIssue.mock.calls[0]?.[2].key;
    const slot = `dispatch.write:${stoppedKey}`;

    act(() => {
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label: "CORE-1 set to P2",
          presentation: "indicator",
          request: issuePatchRequest("CORE-1", { priority: 2 }),
          target: "issue:CORE-1",
        })
        .catch(() => {});
    });
    const { retry } = hook.result.current;
    expect(retry).toBeDefined();
    act(() => retry?.());
    await tick(0);
    expect(writes.rows().find((row) => row.key === stoppedKey)).toMatchObject({
      sent: true,
      status: "queued",
    });

    act(() => hook.result.current.submit("bob"));
    await tick(0);
    expect(writes.rows().find((row) => row.key === stoppedKey)?.status).toBe("queued");
    expect(keptWrites()).toContain(slot);
    const beforeRelease = patchIssue.mock.calls.length;
    await act(async () => blocker.resolve({ key: "CORE-1", priority: 2 } as Issue));
    await tick(0);
    expect(patchIssue.mock.calls[beforeRelease]?.[1]).toEqual({ assignee: "alice" });
    expect(patchIssue.mock.calls[beforeRelease]?.[2].key).toBe(stoppedKey);

    await stopTheLateWrite(client);
    expect(patchIssue.mock.calls.at(-1)?.[1]).toEqual({ assignee: "bob" });
    expect(hook.result.current.error).toBe(notAllowed.message);
    expect(writes.rows().find((row) => row.key === stoppedKey)).toMatchObject({
      claimed: false,
      status: "refused",
    });
    expect(keptWrites()).toContain(slot);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

for (const { title, action } of [
  {
    title:
      "a stopped write stays kept with the picker mounted: the picker shows its stopped note and Retry beside the indicator's Retry and Discard, and the picker's Retry goes out under the original key",
    action: "picker",
  },
  {
    title:
      "a stopped write stays kept and Discard in Pending changes ends the picker's stopped note and Retry",
    action: "discard",
  },
  {
    title:
      "a stopped write stays kept and a Retry in Pending changes ends the picker's stopped note before its answer arrives",
    action: "retry",
  },
] as const) {
  test(title, async () => {
    jest.useFakeTimers();
    const { held, patchIssue } = dispatchHoldingAssignee();
    const { client, hook } = renderAssignee();
    const writes = writesOf(client);
    try {
      act(() => hook.result.current.submit("alice"));
      await stopTheLateWrite(client);
      const [row] = writes.rows();
      expect(row).toMatchObject({
        claimed: false,
        status: "refused",
      });
      expect(row?.status === "refused" && row.refusal).toBeInstanceOf(SendStoppedError);
      expect(keptWrites()).toEqual([`dispatch.write:${row?.key}`]);
      expect(hook.result.current.stopped).toContain("Dispatch has not confirmed");
      const { retry } = hook.result.current;
      expect(retry).toBeDefined();
      const stopped = patchIssue.mock.calls.length;
      const answer = Promise.withResolvers<Issue>();

      if (action === "picker") {
        held.answering = true;
        act(() => retry?.());
      } else if (action === "discard") {
        act(() => expect(writes.discard(row?.id ?? 0)).toBe(true));
      } else {
        patchIssue.mockReturnValueOnce(answer.promise);
        act(() => writes.retry(row?.id ?? 0));
      }
      await tick(0);
      expect(hook.result.current.stopped).toBeUndefined();
      expect(hook.result.current.retry).toBeUndefined();
      if (action !== "discard") {
        expect(patchIssue).toHaveBeenCalledTimes(stopped + 1);
        expect(patchIssue.mock.calls.at(-1)?.[2].key).toBe(row?.key);
      }
      if (action === "retry") {
        expect(writes.rows()).toEqual([
          expect.objectContaining({ key: row?.key, status: "sending" }),
        ]);
        await act(async () => answer.resolve({ assignee: "alice", key: "CORE-1" } as Issue));
      }
      expect(writes.rows()).toEqual([]);
      expect(keptWrites()).toEqual([]);
    } finally {
      hook.unmount();
      patchIssue.mockRestore();
      realClock();
    }
  });
}

test("a stopped write stays kept when the picker unmounts before the stop settles, and Pending changes shows it with Retry and Discard without a reload", async () => {
  jest.useFakeTimers();
  const answer = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockReturnValueOnce(answer.promise)
    .mockRejectedValue(notAllowed);
  const { client, hook } = renderAssignee();
  const writes = writesOf(client);
  try {
    act(() => hook.result.current.submit("alice"));
    await tick(SEND_DEADLINE_MS + 1_000);
    const [late] = writes.rows();
    expect(late?.status).toBe("late");
    act(() => expect(writes.stop(late?.id ?? 0)).toBe(true));
    hook.unmount();
    await act(async () => answer.reject(unreachable));
    await tick(0);
    const [row] = writes.rows();
    expect(row).toMatchObject({
      claimed: false,
      key: late?.key,
      status: "refused",
    });
    expect(row?.status === "refused" && row.refusal).toBeInstanceOf(SendStoppedError);
    expect(keptWrites()).toEqual([`dispatch.write:${late?.key}`]);

    const attempts = patchIssue.mock.calls.length;
    act(() => writes.retry(row?.id ?? 0));
    await tick(0);
    expect(patchIssue).toHaveBeenCalledTimes(attempts + 1);
    expect(patchIssue.mock.calls.at(-1)?.[2].key).toBe(late?.key);
    const [retried] = writes.rows();
    expect(retried?.status === "refused" && retried.refusal).toBe(notAllowed);
    act(() => expect(writes.discard(retried?.id ?? 0)).toBe(true));
    expect(keptWrites()).toEqual([]);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("the picker retries an expired pick under a new key and replaces the stopped row", async () => {
  jest.useFakeTimers();
  const answer = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockReturnValueOnce(answer.promise)
    .mockRejectedValue(notAllowed);
  const { client, hook } = renderAssignee();
  const writes = writesOf(client);
  try {
    act(() => hook.result.current.submit("alice"));
    await tick(0);
    expect(patchIssue).toHaveBeenCalledTimes(1);
    jest.setSystemTime(Date.now() + IDEMPOTENCY_KEY_TTL_MS);
    await act(async () => answer.reject(unreachable));
    await tick(60_000);

    const [stopped] = writes.rows();
    expect(stopped).toMatchObject({ refusal: expect.any(SendExpiredError), status: "refused" });
    expect(keptWrites()).toEqual([`dispatch.write:${stopped?.key}`]);
    const { retry } = hook.result.current;
    expect(retry).toBeDefined();
    act(() => retry?.());
    await tick(0);

    const newKey = patchIssue.mock.calls[1]?.[2].key;
    expect(newKey).toBeDefined();
    expect(newKey).not.toBe(stopped?.key);
    expect(writes.rows()).toEqual([
      expect.objectContaining({ key: newKey, refusal: notAllowed, status: "refused" }),
    ]);
    expect(keptWrites()).toEqual([`dispatch.write:${newKey}`]);
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

// A pick the reader stopped belongs to the save that made it, never to the login it carried.
// Here the stopped save of alice had reached Dispatch, a save of bob landed after it, and the
// person picks alice again. Sent under the stopped save's key, that pick would be answered with
// what the stopped save did, the change not made, and the issue would stay bob's while the
// control said it was alice's. So the pick goes under a key of its own, and the issue ends at
// the person's last pick.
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

// The control's Retry is the one way back to a stopped save: it may have reached Dispatch, so
// the Retry goes under its key, and Dispatch answers it with what that save did rather than
// making it a second time.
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

// After the picker changes issue, Pending changes retries the stopped pick under its own key.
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

// A Retry from Pending changes writes the stopped pick without drawing it in another issue's picker.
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

// The same holds of a pick the host has not been told of yet when it draws the control for
// another issue: the pick is CORE-1's, so CORE-2's control draws CORE-2's assignee.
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

// A pick made during a save waits behind it in its issue's line (`issue:<KEY>`). A pick on
// another issue goes in that issue's own line rather than in place of the one already waiting,
// so that one is still saved, not left on screen with no save behind it. Each line sends its
// picks in the order they were made; the two lines are not ordered against each other.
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

// A picker reused for another issue cannot report a refusal of the old issue under the new one.
// The write store keeps that refusal instead, including after a shell Retry fails.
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

// A refused save rolls its issue's detail back to what that issue held, and leaves a pick of
// another issue out at the same time showing on that issue: refused in turn, that pick rolls its
// issue back to that issue's own detail, never to the detail of the issue the first save was of.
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
    // The pick joins its line in a microtask of the press, and shows once it has.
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
