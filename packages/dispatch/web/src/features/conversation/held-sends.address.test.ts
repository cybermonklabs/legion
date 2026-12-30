import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { type MutationKey, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { keptTab } from "../../__tests__/kept-sends-harness";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { ApiError, api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { type HeldSend, type HeldSends, heldSends, useHeldSendsTo } from "./held-sends";
import { agentKey, agentSend, heldOf, request, verdict } from "./held-sends-fixture";
import { requestFor, SendMovedError, type SentRequest } from "./send-request";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const documentSend: SentRequest = {
  ...request,
  owner: { artifactId: "artifact-1", kind: "artifact", project: "CORE" },
  sendKey: "send-document",
};

function replySend(id: string): SentRequest {
  return {
    ...request,
    replyTo: { actor: { id: "bob", kind: "user" }, excerpt: "Earlier", id, parentKind: "comment" },
    sendKey: `send-reply-${id}`,
  };
}

function watchAddresses(): { reached: string[]; restore: () => void } {
  const reached: string[] = [];
  const reach = async (where: string, reply: string | null | undefined): Promise<never> => {
    reached.push(reply === null || reply === undefined ? where : `${where}, reply to ${reply}`);
    if (reached.length === 1) throw verdict;
    return {} as never;
  };
  const spies = [
    spyOn(api, "createAgentMessage").mockImplementation((session, input) =>
      reach(`session ${session}`, input.in_reply_to)
    ),
    spyOn(api, "createComment").mockImplementation((issue, input) =>
      reach(`issue ${issue}`, input.reply_to)
    ),
    spyOn(api, "createArtifactComment").mockImplementation((artifact, input) =>
      reach(`document ${artifact}`, input.reply_to)
    ),
  ];
  return {
    reached,
    restore: () => {
      for (const spy of spies) spy.mockRestore();
    },
  };
}

function pressOver(
  store: HeldSends,
  name: MutationKey,
  shown: Omit<SentRequest, "sendKey">
): boolean {
  const held = store.get(name);
  return store.send(
    name,
    requestFor(held?.request, held?.status === "refused" ? held.refusal : undefined, shown)
  );
}

function shownAs(
  sent: SentRequest,
  change: Partial<Omit<SentRequest, "sendKey">> = {}
): Omit<SentRequest, "sendKey"> {
  const { sendKey: _key, ...shown } = sent;
  return { ...shown, ...change };
}

async function retriedFrom(
  sent: SentRequest,
  elsewhere: Partial<Omit<SentRequest, "sendKey">>,
  draft: SentRequest["draft"] = sent.draft
): Promise<{ away: boolean; reached: string[] }> {
  const watched = watchAddresses();
  const { held } = heldOf();
  const name: MutationKey = ["composer", sent.sendKey];
  try {
    held.send(name, sent);
    await waitFor(() => expect(held.get(name)?.status).toBe("refused"));
    const away = pressOver(held, name, shownAs(sent, { ...elsewhere, draft }));
    await settle();
    if (held.get(name)?.status === "refused") pressOver(held, name, shownAs(sent, { draft }));
    await waitFor(() => expect(held.get(name)).toBeUndefined());
    return { away, reached: watched.reached };
  } finally {
    watched.restore();
  }
}

test("a refused message to a session is retried to that session alone", async () => {
  const { away, reached } = await retriedFrom(agentSend, {
    owner: { issueKey: "CORE-1", kind: "issue" },
  });
  expect(reached).toEqual(["session planner-session", "session planner-session"]);
  expect(away).toBe(false);
});

test("a refused comment on an issue is retried to that issue alone", async () => {
  const { away, reached } = await retriedFrom(request, {
    owner: { kind: "session", sessionId: "planner-session" },
  });
  expect(reached).toEqual(["issue CORE-1", "issue CORE-1"]);
  expect(away).toBe(false);
});

test("a refused comment on a document is retried to that document alone", async () => {
  const { away, reached } = await retriedFrom(documentSend, {
    owner: { artifactId: "artifact-2", kind: "artifact", project: "CORE" },
  });
  expect(reached).toEqual(["document artifact-1", "document artifact-1"]);
  expect(away).toBe(false);
});

test("an edited reply refused once is retried as a reply to the same comment alone", async () => {
  const edited = { body: "Held, and then some", replacement: "" };
  const { away, reached } = await retriedFrom(replySend("comment-1"), { replyTo: null }, edited);
  expect(reached).toEqual(["issue CORE-1, reply to comment-1", "issue CORE-1, reply to comment-1"]);
  expect(away).toBe(false);
});

test("a refused reply the reader carries off its comment goes from where they took it", async () => {
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(verdict)
    .mockResolvedValue({} as never);
  const { held } = heldOf();
  const sent = replySend("comment-1");
  const name: MutationKey = ["composer", sent.sendKey];
  try {
    held.send(name, sent);
    await waitFor(() => expect(held.get(name)?.status).toBe("refused"));
    held.carry(name, replySend("comment-2"), { owner: sent.owner, replyTo: null });
    expect(held.get(name)?.request).toEqual(sent);
    held.carry(name, sent, { owner: sent.owner, replyTo: null });

    expect(pressOver(held, name, shownAs(sent))).toBe(false);
    expect(pressOver(held, name, shownAs(sent, { replyTo: null }))).toBe(true);
    await waitFor(() => expect(held.get(name)).toBeUndefined());
    expect(createComment.mock.calls.map(([issue, input]) => [issue, input])).toEqual([
      ["CORE-1", { body: "Held", reply_to: "comment-1" }],
      ["CORE-1", { body: "Held" }],
    ]);
    const [first, carried] = createComment.mock.calls.map(([, , bounds]) => bounds.key);
    expect(carried).not.toBe(first);
  } finally {
    createComment.mockRestore();
  }
});

test("a refused send carried from an issue to a session shows in that session's held sends, also after a reload", async () => {
  const client = signedInClient();
  const writes = writesOf(client);
  const held = heldSends(client);
  const sent = { ...request, sendKey: "send-carried-to-session" };
  const owner = { kind: "session", sessionId: "planner-session" } as const;
  const createComment = spyOn(api, "createComment").mockRejectedValue(verdict);
  const live = renderHook(() => useHeldSendsTo(owner.sessionId), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  let kept: Record<string, unknown>;
  try {
    await act(async () => {
      expect(held.send(agentKey, sent)).toBe(true);
      await settle();
    });
    expect(held.get(agentKey)?.status).toBe("refused");
    expect(live.result.current).toEqual([]);
    act(() => held.carry(agentKey, sent, { owner, replyTo: null }));
    const carried = held.get(agentKey);
    if (carried === undefined) throw new Error("expected the carried send to stay held");
    expect(live.result.current).toEqual([carried]);
    expect(live.result.current).toMatchObject([
      { draft: { draft: sent.draft }, request: { owner }, status: "refused" },
    ]);
    expect(writes.rows()[0]?.target).toBeUndefined();
    kept = keptWriteOf(sent.sendKey);
  } finally {
    live.unmount();
    writes.clear();
    client.clear();
    createComment.mockRestore();
  }

  const reloaded = reloadWith(sent.sendKey, kept);
  const after = renderHook(() => useHeldSendsTo(owner.sessionId), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: reloaded.client }, children),
  });
  try {
    expect(after.result.current).toMatchObject([
      { draft: { draft: sent.draft }, request: { owner }, restored: true, status: "refused" },
    ]);
    expect(after.result.current).toHaveLength(1);
    expect(reloaded.writes.rows()[0]?.target).toBeUndefined();
  } finally {
    after.unmount();
    reloaded.writes.clear();
    reloaded.client.clear();
  }
});

const STOPPED_AS_DIRECT_MESSAGE =
  "Dispatch has not confirmed this message, sent as a direct message: it may have been delivered there. " +
  "Sending from here is a new write. Your text may appear twice.";

test("a stopped send carried away goes on under a new key, and carried back is its own again", async () => {
  const tab = keptTab();
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "down" })
    );
    const { held } = heldOf(tab);
    try {
      held.send(agentKey, agentSend);
      for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.stop(agentKey)).toBe(true);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();

      held.carry(agentKey, agentSend, {
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
      });
      const away = held.get(agentKey);
      expect(away?.request.owner).toEqual({ issueKey: "CORE-1", kind: "issue" });
      expect(away?.request.sendKey).not.toBe(agentSend.sendKey);
      expect(away?.status === "refused" && away.refusal.message).toBe(STOPPED_AS_DIRECT_MESSAGE);

      const { held: reloaded, writes } = heldOf(tab);
      writes.resume("alice");
      await settle();
      const kept = reloaded.get(agentKey);
      expect(kept?.request).toEqual(away?.request);
      expect(kept?.status === "refused" && kept.refusal.message).toBe(STOPPED_AS_DIRECT_MESSAGE);

      reloaded.carry(agentKey, request, { owner: agentSend.owner, replyTo: null });
      const back = reloaded.get(agentKey);
      expect(back?.request).toEqual(agentSend);
      expect(back?.status === "refused" && back.refusal.message).toBe(
        new SendStoppedError().message
      );
    } finally {
      createAgentMessage.mockRestore();
      tab.close();
    }
  });
});

const threadKey: MutationKey = ["conversation-composer", "CORE-1", "phone-thread"];
const dockedKey: MutationKey = ["conversation-composer", "CORE-1"];

test("a refused reply carried into another composer goes from there", async () => {
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(verdict)
    .mockResolvedValue({} as never);
  const { held } = heldOf();
  const sent = replySend("comment-1");
  try {
    held.send(threadKey, sent);
    await waitFor(() => expect(held.get(threadKey)?.status).toBe("refused"));
    held.carryInto(threadKey, dockedKey, { owner: sent.owner, replyTo: null });
    expect(held.get(threadKey)).toBeUndefined();
    expect(pressOver(held, dockedKey, shownAs(sent))).toBe(false);
    expect(pressOver(held, dockedKey, shownAs(sent, { replyTo: null }))).toBe(true);
    await waitFor(() => expect(held.get(dockedKey)).toBeUndefined());
    expect(createComment.mock.calls.map(([issue, input]) => [issue, input])).toEqual([
      ["CORE-1", { body: "Held", reply_to: "comment-1" }],
      ["CORE-1", { body: "Held" }],
    ]);
    const [first, carried] = createComment.mock.calls.map(([, , bounds]) => bounds.key);
    expect(carried).not.toBe(first);
  } finally {
    createComment.mockRestore();
  }
});

const STOPPED_AS_REPLY =
  "Dispatch has not confirmed this comment, sent as a reply: it may have been posted there. " +
  "Sending from here is a new write. Your text may appear twice.";

test("a stopped reply carried into another composer goes on there under a new key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const { held, writes } = heldOf(tab);
    const sent = replySend("comment-1");
    const path = "/api/v1/issues/CORE-1/comments";
    const fetch = spyOn(globalThis, "fetch")
      .mockRejectedValue(new Error("Unexpected fetch"))
      .mockResolvedValueOnce(
        Response.json(
          { code: "KEY_IN_FLIGHT", error: "still running" },
          { headers: { "Idempotency-Key": sent.sendKey, "Retry-After": "60" }, status: 409 }
        )
      );
    try {
      expect(held.send(threadKey, sent)).toBe(true);
      await settle();
      expect(fetch).toHaveBeenCalledTimes(1);
      const [firstPath, first] = fetch.mock.calls[0] ?? [];
      expect(firstPath).toBe(path);
      expect(first?.method).toBe("POST");
      expect(first?.body).toBe('{"body":"Held","reply_to":"comment-1"}');
      expect(new Headers(first?.headers).get("Idempotency-Key")).toBe(sent.sendKey);

      jest.advanceTimersByTime(SEND_DEADLINE_MS);
      await settle();
      expect(held.stop(threadKey)).toBe(true);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();

      held.carryInto(threadKey, dockedKey, { owner: sent.owner, replyTo: null });
      expect(held.get(threadKey)).toBeUndefined();
      const carried = held.get(dockedKey);
      if (carried === undefined) throw new Error("The moved reply must be available to Retry.");
      expect(carried.request.replyTo).toBeNull();
      expect(carried.request.sendKey).not.toBe(sent.sendKey);
      expect(carried.status === "refused" && carried.refusal.message).toBe(STOPPED_AS_REPLY);
      const original = writes.rows()[0];
      expect(original).toMatchObject({ key: sent.sendKey, sent: true });
      expect(writes.requestOf(original?.id ?? 0)).toMatchObject({
        body: { body: "Held", reply_to: "comment-1" },
        method: "POST",
        path,
      });

      fetch.mockResolvedValueOnce(Response.json({ id: "carried-comment" }, { status: 201 }));
      held.retry(dockedKey);
      await settle();

      expect(fetch).toHaveBeenCalledTimes(2);
      const [retryPath, retry] = fetch.mock.calls[1] ?? [];
      expect(retryPath).toBe(path);
      expect(retry?.method).toBe("POST");
      expect(new Headers(retry?.headers).get("Idempotency-Key")).toBe(carried.request.sendKey);
      expect(retry?.body).toBe('{"body":"Held"}');
      expect(held.get(dockedKey)).toBeUndefined();
    } finally {
      writes.clear();
      tab.close();
      fetch.mockRestore();
    }
  });
});

const composeKey: MutationKey = ["margin-composer", "core-1-spec"];
const asideKey: MutationKey = ["margin-composer-kept", "core-1-spec"];

test("a stopped margin comment switched to a suggestion retries under a new key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const { held, writes } = heldOf(tab);
    const path = "/api/v1/issues/CORE-1/comments";
    const sent: SentRequest = {
      ...request,
      anchor: { artifact: "core-1-spec", mark_id: "mark-1", quote: "original words" },
      draft: { body: "Keep this note", replacement: "Better words" },
      sendKey: "send-margin-mark-1",
    };
    const fetch = spyOn(globalThis, "fetch")
      .mockRejectedValue(new Error("Unexpected fetch"))
      .mockResolvedValueOnce(
        Response.json(
          { code: "KEY_IN_FLIGHT", error: "still running" },
          { headers: { "Idempotency-Key": sent.sendKey, "Retry-After": "60" }, status: 409 }
        )
      );
    try {
      expect(held.send(composeKey, sent)).toBe(true);
      await settle();
      expect(fetch).toHaveBeenCalledTimes(1);
      const [firstPath, first] = fetch.mock.calls[0] ?? [];
      const firstBody = {
        body: "Keep this note",
        anchor: { artifact: "core-1-spec", mark_id: "mark-1" },
      };
      expect(firstPath).toBe(path);
      expect(first?.method).toBe("POST");
      expect(first?.body).toBe(JSON.stringify(firstBody));
      expect(new Headers(first?.headers).get("Idempotency-Key")).toBe(sent.sendKey);

      jest.advanceTimersByTime(SEND_DEADLINE_MS);
      await settle();
      expect(held.stop(composeKey)).toBe(true);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();

      const stopped = held.get(composeKey);
      if (stopped?.status !== "refused" || !(stopped.refusal instanceof SendStoppedError)) {
        throw new Error("The margin comment must be stopped before switching its kind.");
      }
      expect(writes.requestOf(stopped.id)).toMatchObject({ body: firstBody, method: "POST", path });
      expect(fetch).toHaveBeenCalledTimes(1);

      const anchor = { artifact: "core-1-spec", mark_id: "mark-2", quote: "original words" };
      held.readdress(composeKey, { ...stopped.request, anchor, kind: "suggestion" });
      const switched = held.get(composeKey);
      if (switched?.status !== "refused") throw new Error("The suggestion must be ready to Retry.");
      expect(switched.request).toMatchObject({ anchor, kind: "suggestion" });
      expect(fetch).toHaveBeenCalledTimes(1);

      fetch.mockResolvedValueOnce(Response.json({ id: "switched-suggestion" }, { status: 201 }));
      held.retry(composeKey);
      await settle();

      expect(fetch).toHaveBeenCalledTimes(2);
      const [retryPath, retry] = fetch.mock.calls[1] ?? [];
      const retryKey = new Headers(retry?.headers).get("Idempotency-Key");
      expect({
        body: retry?.body,
        key: retryKey,
        method: retry?.method,
        path: retryPath,
        reusedOriginalKey: retryKey === sent.sendKey,
      }).toEqual({
        body: JSON.stringify({
          body: "Keep this note",
          suggestion: { replace_with: "Better words" },
          anchor: { artifact: "core-1-spec", mark_id: "mark-2" },
        }),
        key: expect.any(String),
        method: "POST",
        path,
        reusedOriginalKey: false,
      });
      expect(retryKey).toBe(switched.request.sendKey);
      expect(switched.refusal).toBeInstanceOf(SendMovedError);
      expect(held.get(composeKey)).toBeUndefined();
    } finally {
      writes.clear();
      tab.close();
      fetch.mockRestore();
    }
  });
});

const quoteSend: SentRequest = {
  ...request,
  anchor: { artifact: "core-1-spec", occurrence: 0, quote: "the outline scrolls" },
  draft: { body: "Even on a phone?", replacement: "" },
  sendKey: "send-quote",
};

async function retriedAfterUseMyDraft(at: Pick<SentRequest, "anchor" | "kind">): Promise<{
  held: HeldSend | undefined;
  retried: { anchor: unknown; issue: string; key: string; suggestion: unknown }[];
}> {
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "down" })
  );
  const { held } = heldOf();
  let taken: HeldSend | undefined;
  let before = 0;
  try {
    await onFakeClock(async () => {
      held.send(composeKey, quoteSend);
      for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.stop(composeKey)).toBe(true);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();

      held.setAside(composeKey, asideKey);
      held.carryInto(asideKey, composeKey, { owner: quoteSend.owner, replyTo: null }, at);
      taken = held.get(composeKey);
      before = createComment.mock.calls.length;
      createComment.mockResolvedValue({} as never);
      expect(pressOver(held, composeKey, shownAs(quoteSend, at))).toBe(true);
      await settle();
    });
    expect(held.get(composeKey)).toBeUndefined();
    return {
      held: taken,
      retried: createComment.mock.calls.slice(before).map(([issue, input, bounds]) => ({
        anchor: input.anchor,
        issue,
        key: bounds.key,
        suggestion: input.suggestion,
      })),
    };
  } finally {
    createComment.mockRestore();
  }
}

function keyName(key: string): string {
  return key === quoteSend.sendKey ? "the stopped send's key" : "a new key";
}

test("unsent work: a stopped margin send that Use my draft takes to other words sends the new quote under a new key", async () => {
  const at = { artifact: "core-1-spec", occurrence: 0, quote: "the box stays at the foot" };
  const { held, retried } = await retriedAfterUseMyDraft({ anchor: at, kind: "comment" });
  expect(retried.map(({ anchor, issue, key }) => [issue, anchor, keyName(key)])).toEqual([
    ["CORE-1", at, "a new key"],
  ]);
  expect(held?.status === "refused" && held.refusal).toBeInstanceOf(SendMovedError);
});

test("unsent work: a stopped margin send that Use my draft takes to the same words sends them under its own key", async () => {
  const at = { artifact: "core-1-spec", occurrence: 0, quote: "the outline scrolls" };
  const { held, retried } = await retriedAfterUseMyDraft({ anchor: at, kind: "comment" });
  expect(retried).toEqual([
    { anchor: at, issue: "CORE-1", key: quoteSend.sendKey, suggestion: undefined },
  ]);
  expect(held?.request).toEqual(quoteSend);
  expect(held?.status === "refused" && held.refusal).not.toBeInstanceOf(SendMovedError);
});

test("unsent work: a stopped margin send that Use my draft takes to another occurrence of its words sends that occurrence under a new key", async () => {
  const at = { artifact: "core-1-spec", occurrence: 1, quote: "the outline scrolls" };
  const { held, retried } = await retriedAfterUseMyDraft({ anchor: at, kind: "comment" });
  expect(retried.map(({ anchor, issue, key }) => [issue, anchor, keyName(key)])).toEqual([
    ["CORE-1", at, "a new key"],
  ]);
  expect(held?.status === "refused" && held.refusal).toBeInstanceOf(SendMovedError);
});

test("unsent work: a stopped margin send that Use my draft takes to its words in another kind goes in that kind under a new key", async () => {
  const at = { artifact: "core-1-spec", occurrence: 0, quote: "the outline scrolls" };
  const { held, retried } = await retriedAfterUseMyDraft({ anchor: at, kind: "suggestion" });
  expect(
    retried.map(({ anchor, issue, key, suggestion }) => [issue, anchor, suggestion, keyName(key)])
  ).toEqual([["CORE-1", at, { replace_with: "" }, "a new key"]]);
  expect(held?.request.kind).toBe("suggestion");
  expect(held?.request.sendKey).toBe(retried[0]?.key);
  expect(held?.status === "refused" && held.refusal).toBeInstanceOf(SendMovedError);
});
