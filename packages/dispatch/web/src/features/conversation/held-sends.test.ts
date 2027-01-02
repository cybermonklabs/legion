import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { AgentConversationRead } from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
  DISPATCH_MESSAGE_SOURCE_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import {
  type MutationKey,
  onlineManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { disarm } from "../../__tests__/armed-press";
import { onFakeClock, settle } from "../../__tests__/fake-clock";
import {
  keptTab,
  keyMinted,
  pressedLongAgo,
  UnloadTarget,
} from "../../__tests__/kept-sends-harness";
import { lostThenRefused } from "../../__tests__/late-endings";
import { installRefusingCloses } from "../../__tests__/refusing-closes-storage";
import { ApiError, api, apiErrorMessage, commentBodyRequest, NetworkError } from "../../api/client";
import { agentMessagesQuery } from "../../api/queries";
import type { Comment, Message } from "../../api/types";
import { armHeldControl, pressOfWrite } from "../../components/focus-place";
import { useSending } from "../../hooks/useSending";
import { INBOX_THREAD_SEND } from "../inbox/inbox-row";
import { loadDraftParties } from "../refs/draft-party-reader";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery, messageQuery } from "../refs/reference-target";
import {
  EarlierTryKeptError,
  endedWithoutVerdict,
  FIRST_BACKOFF_MS,
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
} from "../writes/keyed-write";
import { replayClock } from "../writes/replay-ledger";
import { writesOf } from "../writes/write-store";
import { EARLIER_TRY_KEPT_TEXT } from "../writes/write-words";
import { editBlocks } from "./block-spans";
import {
  composerSend,
  composeSendKey,
  type HeldSend,
  type HeldSendOutcome,
  type HeldSends,
  heldSends,
  stoppable,
  useHeldSend,
} from "./held-sends";
import { agentKey, agentSend, heldOf, request, signedIn, verdict } from "./held-sends-fixture";
import { PendingSendTurn } from "./PendingSendTurn";
import { type Address, SendMovedError, type SentRequest, saveCommentEdit } from "./send-request";
import { unsentDraftsOf } from "./unsent-drafts";
import { useComposerSend } from "./useComposerSend";
import { type SessionSends, useSessionSends } from "./useSessionSends";

beforeAll(async () => {
  await warmMarkdownRenderer();
  await loadDraftParties();
});

const sentMessage = {
  body: "Status please",
  deliveries: [],
  id: "message-1",
} as unknown as Message;

const READ_ETAG = '"3"';

const editSend: SentRequest = {
  ...request,
  draft: { body: "Alpha\n\nBeta", replacement: "" },
  edit: {
    base: "Alpha",
    blocks: editBlocks(
      READ_ETAG,
      {
        etag: READ_ETAG,
        spans: {
          held: [],
          live: [
            { end: 5, id: "b1", start: 0 },
            { end: 11, id: "b2", start: 7 },
          ],
        },
        value: "Alpha\n\nBeta",
      },
      "Alpha\n\nBeta"
    ),
    id: "comment-1",
    ifMatch: READ_ETAG,
    save: saveCommentEdit,
  },
  sendKey: "send-edit",
};

const editKey: MutationKey = ["comment-composer", "comment-1"];

const editBody = editSend.draft.body;

const editPut = commentBodyRequest(
  "comment-1",
  {
    blocks: [
      { from: 0, id: "b1" },
      { from: 7, id: "b2" },
    ],
    body: editBody,
  },
  READ_ETAG
);

function retryHeld(store: HeldSends, mutationKey: MutationKey): void {
  if (store.get(mutationKey)?.status !== "refused") {
    throw new Error(`no refused send under ${String(mutationKey)}`);
  }
  store.retry(mutationKey);
}

test("manual Retry after reload sends the saved issue comment POST", async () => {
  const tab = keptTab();
  const path = "/api/v1/issues/CORE-1/comments";
  const mutationKey = ["comment-composer", path];
  const key = keyMinted(Date.now());
  const draft = { ...request.draft, body: "Text in the restored composer" };
  expect(
    tab.page().keep({
      carried: "POST",
      detail: composerSend.keep?.({
        draft: { ask: request.ask, draft },
        mutationKey,
        request: { ...request, draft, sendKey: key },
        rowKey: key,
      }),
      key,
      keyed: true,
      kind: composerSend.name,
      label: "Comment",
      login: "alice",
      made: "posted",
      presentation: "composer",
      pressedAt: Date.now(),
      request: {
        body: { body: "The original POST body", reply_to: "first-comment" },
        method: "POST",
        path,
      },
      sent: true,
      state: { refusal: { kind: "stopped" }, status: "refused" },
      target: null,
    })
  ).toBe(true);
  const fetch = spyOn(globalThis, "fetch").mockResolvedValueOnce(
    Response.json({ id: "restored-comment" }, { status: 201 })
  );
  try {
    const { held, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    expect(fetch).not.toHaveBeenCalled();
    retryHeld(held, mutationKey);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    const [sentPath, init] = fetch.mock.calls[0] ?? [];
    expect(sentPath).toBe(path);
    expect(init?.method).toBe("POST");
    expect(init?.body).toBe('{"body":"The original POST body","reply_to":"first-comment"}');
    expect(new Headers(init?.headers).get("Idempotency-Key")).toBe(key);
    await waitFor(() => expect(held.get(mutationKey)).toBeUndefined());
  } finally {
    fetch.mockRestore();
    tab.close();
  }
});

test.each([
  ["manual issue", { issueKey: "CORE-1", kind: "issue" }, "/api/v1/issues/CORE-1/asks", true],
  [
    "manual artifact",
    { artifactId: "artifact-1", kind: "artifact", project: "CORE" },
    "/api/v1/artifacts/artifact-1/asks",
    true,
  ],
  ["automatic issue", { issueKey: "CORE-1", kind: "issue" }, "/api/v1/issues/CORE-1/asks", false],
  [
    "automatic artifact",
    { artifactId: "artifact-1", kind: "artifact", project: "CORE" },
    "/api/v1/artifacts/artifact-1/asks",
    false,
  ],
] as const)(
  "%s Ask replay after reload sends its original POST once",
  async (_name, owner, path, manual) => {
    const tab = keptTab();
    const mutationKey = ["comment-composer", path];
    const key = keyMinted(Date.now());
    const draft = { body: "Different question in the restored composer", replacement: "" };
    const ask = {
      multiple: false,
      options: [{ label: "Green" }, { label: "Blue" }],
      urgency: "med",
    } as const;
    const body = {
      multiple: true,
      options: [{ label: "Red" }, { label: "Blue" }],
      question: "Which original options?",
      urgency: "high",
    };
    const original = JSON.stringify(body);
    const statuses: number[] = [];
    expect(
      tab.page().keep({
        carried: "POST",
        detail: composerSend.keep?.({
          draft: { ask, draft },
          mutationKey,
          request: { ...request, ask, draft, kind: "ask", owner, sendKey: key },
          rowKey: key,
        }),
        key,
        keyed: true,
        kind: composerSend.name,
        label: "Ask",
        login: "alice",
        made: "posted",
        presentation: "composer",
        pressedAt: Date.now(),
        replaySince: replayClock(),
        request: { body, method: "POST", path },
        sent: true,
        state: manual ? { refusal: { kind: "stopped" }, status: "refused" } : { status: "sending" },
        target: null,
      })
    ).toBe(true);
    async function answer(url: RequestInfo | URL, init?: RequestInit): Promise<Response> {
      if (
        url !== path ||
        init?.method !== "POST" ||
        new Headers(init.headers).get("Idempotency-Key") !== key
      ) {
        throw new Error("Ask replay changed its method, path or key");
      }
      if (init.body !== original) {
        statuses.push(422);
        return Response.json(
          { code: "KEY_REUSED", error: "The saved Ask used a different request body" },
          { headers: { "Idempotency-Key": key }, status: 422 }
        );
      }
      statuses.push(201);
      return Response.json({ id: "restored-ask" }, { status: 201 });
    }
    answer.preconnect = () => {};
    const fetch = spyOn(globalThis, "fetch").mockImplementation(answer);
    const { held, writes } = heldOf(tab);
    try {
      writes.resume("alice");
      if (manual) {
        await settle();
        expect(fetch).not.toHaveBeenCalled();
        retryHeld(held, mutationKey);
      }
      await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
      expect(statuses).toEqual([201]);
      await waitFor(() => expect(held.get(mutationKey)).toBeUndefined());
    } finally {
      writes.clear();
      fetch.mockRestore();
      tab.close();
    }
  }
);

for (const anchor of [
  {
    artifact: "project-file",
    block_range: { block_id: "third", from: 2, to: 8, quote: "ledger" },
    quote: "ledger",
  },
  {
    artifact: "project-file",
    source_snapshot: "snapshot-at-selection",
    quote: "first paragraph\nnext paragraph",
  },
] as const) {
  const name = "block_range" in anchor ? "range" : "snapshot";
  const owner = { artifactId: anchor.artifact, kind: "artifact", project: "CORE" } as const;
  const draft = { body: `> ${anchor.quote}\n\nMy ${name} reply`, replacement: "" };

  test(`on reload a refused ${name} quote keeps the original key, body and anchor without a new send`, async () => {
    const tab = keptTab();
    const key = ["margin-compose", owner.artifactId];
    const send = spyOn(api, "createArtifactComment").mockRejectedValue(verdict);
    try {
      const before = heldOf(tab).held;
      before.send(key, { ...request, owner, anchor, draft, sendKey: "send-1" });
      await waitFor(() => expect(before.get(key)?.status).toBe("refused"));
      const { held, writes } = heldOf(tab);
      writes.resume("alice");
      await settle();
      expect(held.get(key)?.request).toMatchObject({ anchor, draft, owner, sendKey: "send-1" });
      expect(held.get(key)?.status).toBe("refused");
      expect(send).toHaveBeenCalledTimes(1);
      expect(held.discard(key)).toBe(true);
      expect(tab.kept("send-1")).toBeUndefined();
    } finally {
      send.mockRestore();
      tab.close();
    }
  });

  test(`on reload an unsent ${name} quote stays private to its author until sign-out`, () => {
    const key = `margin-${name}`;
    const before = unsentDraftsOf(signedIn());
    before.signedIn("alice");
    before.keepAway(key, { owner, anchor, draft, replyTo: null });
    const other = unsentDraftsOf(signedIn("bob"));
    other.signedIn("bob");
    expect(other.readAway(key, null, anchor)).toBeUndefined();
    const restored = unsentDraftsOf(signedIn());
    restored.signedIn("alice");
    expect(restored.readAway(key, null, anchor)).toMatchObject({ owner, anchor, draft });
    restored.signedOut("alice");
    const again = unsentDraftsOf(signedIn());
    again.signedIn("alice");
    expect(again.readAway(key, null, anchor)).toBeUndefined();
  });
}

test("one send per composer name: out refuses another, refused gives way", async () => {
  const first = Promise.withResolvers<unknown>();
  const createComment = spyOn(api, "createComment")
    .mockReturnValueOnce(first.promise as never)
    .mockResolvedValueOnce({} as never);
  const { held } = heldOf();
  const name: MutationKey = ["conversation-composer", "CORE-1"];
  try {
    expect(held.send(name, request)).toBe(true);
    expect(held.send(name, { ...request, sendKey: "send-x" })).toBe(false);
    expect(held.discard(name)).toBe(false);
    first.reject(verdict);
    await waitFor(() => expect(held.get(name)?.status).toBe("refused"));
    expect(held.send(name, { ...request, sendKey: "send-2" })).toBe(true);
    await waitFor(() => expect(held.get(name)).toBeUndefined());
    expect(createComment).toHaveBeenCalledTimes(2);
  } finally {
    createComment.mockRestore();
  }
});

test("Inbox Compose keeps the refused draft if its replacement cannot be kept", async () => {
  const tab = keptTab();
  const { held } = heldOf(tab);
  const name = composeSendKey("draft", "planner-session");
  const key = keyMinted(Date.now());
  const landing = Promise.withResolvers<Message>();
  const send = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(verdict)
    .mockReturnValueOnce(landing.promise);
  try {
    expect(held.send(name, { ...agentSend, sendKey: key })).toBe(true);
    await waitFor(() => expect(held.get(name)?.status).toBe("refused"));
    const original = tab.kept(key);
    expect(original).toMatchObject({ detail: { draft: { draft: { body: "Status please" } } } });
    const refusal = spyOn(tab.storage, "setItem").mockImplementation(() => {
      throw new DOMException("Storage is full", "QuotaExceededError");
    });
    try {
      expect(held.send(name, { ...agentSend, sendKey: keyMinted(Date.now() + 1) })).toBe(true);
      await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
      expect(tab.kept(key)).toEqual(original);
      landing.resolve(sentMessage);
      await waitFor(() => expect(tab.kept(key)).toBeUndefined());
    } finally {
      refusal.mockRestore();
    }
  } finally {
    send.mockRestore();
    tab.close();
  }
});

test("a send that lands, with or without its answer, refreshes its session", async () => {
  for (const answer of [
    () => Promise.resolve(sentMessage),
    () => Promise.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" })),
  ]) {
    const client = signedIn();
    const invalidate = spyOn(client, "invalidateQueries");
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementationOnce(answer);
    const { held } = heldOf(keptTab(), client);
    const outcomes: string[] = [];
    const stop = held.onOutcome((outcome) => outcomes.push(outcome.kind));
    try {
      held.send(agentKey, agentSend);
      await waitFor(() => expect(held.get(agentKey)).toBeUndefined());
      expect(outcomes).toEqual(["landed"]);
      expect(invalidate).toHaveBeenCalledWith({
        queryKey: agentMessagesQuery("planner-session").queryKey,
      });
    } finally {
      stop();
      createAgentMessage.mockRestore();
    }
  }
});

for (const kind of ["comment", "message"] as const) {
  test(`a held ${kind} reply sent from the Inbox refreshes the thread's root read after its composer left`, async () => {
    const client = signedIn();
    const { held } = heldOf(keptTab(), client);
    const answer = Promise.withResolvers<never>();
    const send =
      kind === "comment"
        ? spyOn(api, "createComment").mockReturnValue(answer.promise)
        : spyOn(api, "createMessage").mockReturnValue(answer.promise);
    const queryKey =
      kind === "comment" ? commentQuery("root").queryKey : messageQuery("CORE-1", "root").queryKey;
    const observer = new QueryObserver(client, {
      queryKey,
      initialData: ["Root"],
      queryFn: async () => ["Root", "My reply"],
      staleTime: Number.POSITIVE_INFINITY,
    });
    const stop = observer.subscribe(() => {});
    const key = [INBOX_THREAD_SEND, "root"];
    try {
      held.send(key, {
        ...request,
        replyTo: { actor: { id: "bob", kind: "user" }, excerpt: "", id: "root", parentKind: kind },
      });
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
      answer.resolve({} as never);
      await waitFor(() => expect(held.get(key)).toBeUndefined());
      expect(observer.getCurrentResult().data).toEqual(["Root", "My reply"]);
    } finally {
      stop();
      send.mockRestore();
      client.clear();
    }
  });
}

test("a send to a session lands with its press and the read of its conversation", async () => {
  const client = signedIn();
  const conversation = agentMessagesQuery("planner-session");
  client.setQueryData(conversation.queryKey, []);
  const reread = Promise.withResolvers<AgentConversationRead[]>();
  const listAgentMessages = spyOn(api, "listAgentMessages").mockReturnValue(reread.promise);
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue(sentMessage);
  const reading = new QueryObserver(client, { ...conversation, staleTime: Infinity }).subscribe(
    () => {}
  );
  const { held } = heldOf(keptTab(), client);
  const landed = Promise.withResolvers<HeldSendOutcome>();
  const stop = held.onOutcome(landed.resolve);
  const send = document.createElement("button");
  document.body.append(send);
  try {
    send.focus();
    armHeldControl(send);
    const press = pressOfWrite();
    expect(press).not.toBeNull();
    held.send(agentKey, agentSend);
    const outcome = await landed.promise;
    expect(outcome.kind).toBe("landed");
    expect(outcome.send.focus).toBe(press);
    const readBack = outcome.kind === "landed" ? outcome.readBack : undefined;
    if (readBack === undefined) throw new Error("the landing gave no read back");
    let read = false;
    void readBack.then(() => {
      read = true;
    });
    await settle();
    expect(listAgentMessages).toHaveBeenCalledTimes(1);
    expect(read).toBe(false);
    reread.resolve([]);
    await settle();
    expect(read).toBe(true);
  } finally {
    disarm();
    send.remove();
    stop();
    reading();
    createAgentMessage.mockRestore();
    listAgentMessages.mockRestore();
  }
});

test("a refusal survives a reload with the draft written over it, until it is discarded", async () => {
  const tab = keptTab();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValueOnce(verdict);
  const before = heldOf(tab).held;
  try {
    before.send(agentKey, agentSend);
    await waitFor(() => expect(before.get(agentKey)?.status).toBe("refused"));
    const rewritten = { ask: agentSend.ask, draft: { ...agentSend.draft, body: "Status, now" } };
    before.keep(agentKey, rewritten);

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    const held = after.get(agentKey);
    expect(held).toMatchObject({ draft: rewritten, status: "refused" });
    expect(held?.request).toEqual(agentSend);
    expect(held?.status === "refused" && held.refusal).toMatchObject({
      code: "COMMENT_INPUT",
      status: 400,
    });
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
    expect(after.discard(agentKey)).toBe(true);
    expect(tab.kept("send-1")).toBeUndefined();
  } finally {
    createAgentMessage.mockRestore();
    tab.close();
  }
});

test("a Live View Send that reads BUILD_RETIRED resumes under its original key after reload", async () => {
  const tab = keptTab();
  const mutationKey: MutationKey = ["agent-live", "planner-session"];
  const key = keyMinted(Date.now());
  const attempts: unknown[] = [];
  const before = heldOf(tab).held;
  function response(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
    const headers = new Headers(init?.headers);
    attempts.push({
      body: init?.body,
      key: headers.get("Idempotency-Key"),
      method: init?.method,
      path: input,
      source: headers.get(DISPATCH_MESSAGE_SOURCE_HEADER),
    });
    return Promise.resolve(
      attempts.length === 1
        ? Response.json({ code: "BUILD_RETIRED", error: "Reload this page" }, { status: 410 })
        : Response.json(sentMessage, { status: 201 })
    );
  }
  response.preconnect = () => {};
  const fetch = spyOn(globalThis, "fetch").mockImplementation(response);
  try {
    expect(
      before.send(mutationKey, {
        ...agentSend,
        messageSource: DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
        sendKey: key,
      })
    ).toBe(true);
    await waitFor(() => expect(before.get(mutationKey)?.status).toBe("refused"));
    expect(tab.kept(key)).toMatchObject({
      state: { refusal: { code: "BUILD_RETIRED", status: 410 }, status: "refused" },
    });

    const { writes } = heldOf(tab);
    writes.resume("alice");
    await waitFor(() => expect(tab.kept(key)).toBeUndefined());
    const posted = {
      body: JSON.stringify({ body: "Status please", delivery: "steer" }),
      key,
      method: "POST",
      path: "/api/v1/agents/planner-session/messages",
      source: DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    };
    expect(attempts).toEqual([posted, posted]);
  } finally {
    fetch.mockRestore();
    tab.close();
  }
});

test("Inbox Compose keeps checking an unconfirmed retirement refusal under its original key", async () => {
  const tab = keptTab();
  const { held } = heldOf(tab);
  const name = composeSendKey("draft", "planner-session");
  const posts: {
    key: string | null;
    body: BodyInit | null | undefined;
    path: RequestInfo | URL;
  }[] = [];
  function response(path: RequestInfo | URL, init?: RequestInit): Promise<Response> {
    if (init?.method !== "POST") return Promise.resolve(Response.json({}));
    posts.push({ body: init.body, key: new Headers(init.headers).get("Idempotency-Key"), path });
    if (posts.length === 1) return Promise.reject(new TypeError("Failed to fetch"));
    if (posts.length <= 3) {
      return Promise.resolve(
        Response.json({ code: "BUILD_RETIRED", error: "Reload this page" }, { status: 410 })
      );
    }
    return Promise.resolve(Response.json(sentMessage, { status: 201 }));
  }
  response.preconnect = () => {};
  const fetch = spyOn(globalThis, "fetch").mockImplementation(response);
  try {
    await onFakeClock(async () => {
      const key = keyMinted(Date.now());
      expect(held.send(name, { ...agentSend, sendKey: key })).toBe(true);
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS * 2);
      await settle();
      for (const offset of [1, 2]) {
        expect(tab.kept(key)).toMatchObject({
          state: { refusal: { code: "BUILD_RETIRED" }, status: "refused" },
          unseen: "under-key",
        });
        expect(held.send(name, { ...agentSend, sendKey: keyMinted(Date.now() + offset) })).toBe(
          true
        );
        await settle();
      }
      const post = {
        body: JSON.stringify({ body: "Status please", delivery: "steer" }),
        key,
        path: "/api/v1/agents/planner-session/messages",
      };
      expect(posts).toEqual([post, post, post, post]);
      expect(tab.kept(key)).toBeUndefined();
    });
  } finally {
    fetch.mockRestore();
    tab.close();
  }
});

test("a reply to a thread is kept and resumed whole", async () => {
  const tab = keptTab();
  const threaded: SentRequest = {
    ...agentSend,
    pickedDelivery: "aside",
    replyTo: {
      actor: { id: "planner-session", kind: "session", origin: { session_title: "Planner" } },
      excerpt: "Can this ship?",
      id: "message-9",
      mentions: [{ target: "session:planner-session", title: "Planner" }],
      parentKind: "message",
      thread: { delivery: "btw", target: "session:planner-session" },
      to: "alice",
    },
    sendKey: "send-9",
  };
  const createAgentMessage = spyOn(api, "createAgentMessage").mockReturnValue(
    Promise.withResolvers<Message>().promise
  );
  try {
    heldOf(tab).held.send(agentKey, threaded);
    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    expect(after.get(agentKey)?.request).toEqual({
      ...threaded,
      anchor: undefined,
      edit: undefined,
    });
    expect(createAgentMessage.mock.calls.at(-1)?.[1]).toEqual({
      body: "Status please",
      delivery: "aside",
      in_reply_to: "message-9",
    });
    expect(createAgentMessage.mock.calls.at(-1)?.[2]?.key).toBe("send-9");
  } finally {
    createAgentMessage.mockRestore();
    tab.close();
  }
});

test("a comment edit keeps its request through two reloads and through a reload that interrupts its Retry", async () => {
  const tab = keptTab();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const keptRequest = () => (tab.kept("send-edit") as { request?: unknown } | undefined)?.request;
  try {
    heldOf(tab).held.send(editKey, editSend);
    await settle();
    const atThePress = keptRequest();
    pressedLongAgo(tab, "send-edit");
    heldOf(tab).writes.resume("alice");
    await settle();
    pressedLongAgo(tab, "send-edit");

    const second = heldOf(tab);
    second.writes.resume("alice");
    await settle();
    retryHeld(second.held, editKey);
    await settle();
    pressedLongAgo(tab, "send-edit");

    const third = heldOf(tab);
    third.writes.resume("alice");
    await settle();
    const afterReloads = keptRequest();
    retryHeld(third.held, editKey);
    await settle();
    expect({
      afterReloads,
      atThePress,
      saves: saveCommentBody.mock.calls.map(([made]) => made),
    }).toEqual({
      afterReloads: editPut,
      atThePress: editPut,
      saves: [editPut, editPut, editPut],
    });
  } finally {
    saveCommentBody.mockRestore();
    tab.close();
  }
});

for (const status of [400, 428]) {
  test(`a comment edit refused ${status} for its missing ETag is saved again at a reload`, async () => {
    const tab = keptTab();
    const saveCommentBody = spyOn(api, "saveCommentBody").mockRejectedValueOnce(
      new ApiError(status, { code: "PRECONDITION_REQUIRED", error: "name the ETag" })
    );
    try {
      const before = heldOf(tab).held;
      before.send(editKey, editSend);
      await waitFor(() => expect(before.get(editKey)?.status).toBe("refused"));
      saveCommentBody.mockReturnValue(Promise.withResolvers<never>().promise);

      const { held: after, writes } = heldOf(tab);
      writes.resume("alice");
      await settle();
      expect({
        saves: saveCommentBody.mock.calls.map(([made]) => made),
        status: after.get(editKey)?.status,
      }).toEqual({ saves: [editPut, editPut], status: "sending" });
    } finally {
      saveCommentBody.mockRestore();
      tab.close();
    }
  });
}

test("a held statement keeps its row across a reload, and a record with a malformed statement is dropped", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const statement = {
    artifact: "core-1-spec",
    quote: "The box stays at the foot of the screen.",
    row: "core-1-spec#b-r1",
  };
  const malformed: Record<string, object> = {
    "send-number": { artifact: 1 },
    "send-rowless": { artifact: statement.artifact, quote: statement.quote },
  };
  const sendKeys = ["send-whole", ...Object.keys(malformed)];
  const keyOf = (sendKey: string): MutationKey => ["issue-composer", sendKey];
  try {
    const before = heldOf(tab).held;
    for (const sendKey of sendKeys) before.send(keyOf(sendKey), { ...request, sendKey, statement });
    await settle();
    for (const [sendKey, held] of Object.entries(malformed)) {
      const kept = tab.kept(sendKey) as { detail: { request: object } };
      const detail = { ...kept.detail, request: { ...kept.detail.request, statement: held } };
      tab.storage.setItem(`dispatch.write:${sendKey}`, JSON.stringify({ ...kept, detail }));
    }
    for (const sendKey of sendKeys) pressedLongAgo(tab, sendKey);

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    expect(after.get(keyOf("send-whole"))?.request.statement).toEqual(statement);
    for (const sendKey of Object.keys(malformed)) {
      expect(after.get(keyOf(sendKey)), sendKey).toBeUndefined();
      expect(tab.kept(sendKey), sendKey).toBeUndefined();
    }
    expect(createComment).toHaveBeenCalledTimes(3);
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

test("a held reply keeps the mentions its box wrote across a reload, one kept without them loads with none, and one with malformed ones is dropped", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const link = "[@Planner](dispatch://agent/planner-session)";
  const seeds = [{ target: "session:planner-session", text: link }];
  const reply: SentRequest = {
    ...request,
    draft: { body: `${link} hello`, replacement: "" },
    replyTo: {
      actor: { id: "planner-session", kind: "session" },
      excerpt: "The relay is fixed",
      id: "comment-3",
      mentions: [{ target: "session:planner-session", title: "Planner" }],
      parentKind: "comment",
    },
  };
  const keyOf = (sendKey: string): MutationKey => ["issue-composer", sendKey];
  try {
    const before = heldOf(tab).held;
    before.send(keyOf("send-seeded"), { ...reply, seeds, sendKey: "send-seeded" });
    before.send(keyOf("send-unseeded"), { ...reply, sendKey: "send-unseeded" });
    before.send(keyOf("send-malformed"), { ...reply, seeds, sendKey: "send-malformed" });
    await settle();
    const unseeded = tab.kept("send-unseeded") as { detail: { request: object } };
    expect("seeds" in unseeded.detail.request).toBe(false);
    const kept = tab.kept("send-malformed") as { detail: { request: object } };
    const detail = { ...kept.detail, request: { ...kept.detail.request, seeds: [{ target: 1 }] } };
    tab.storage.setItem("dispatch.write:send-malformed", JSON.stringify({ ...kept, detail }));
    for (const sendKey of ["send-seeded", "send-unseeded", "send-malformed"]) {
      pressedLongAgo(tab, sendKey);
    }

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    expect(after.get(keyOf("send-seeded"))?.request.seeds).toEqual(seeds);
    expect(after.get(keyOf("send-unseeded"))?.status).toBe("refused");
    expect(after.get(keyOf("send-unseeded"))?.request.seeds).toBeUndefined();
    expect(after.get(keyOf("send-malformed"))).toBeUndefined();
    expect(tab.kept("send-malformed")).toBeUndefined();
    expect(createComment).toHaveBeenCalledTimes(3);
    expect(createComment.mock.calls[0]?.[1]).toEqual({
      body: `${link} hello`,
      delivery: "steer",
      reply_to: "comment-3",
    });
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

test("a held comment on several table cells keeps its anchor across a reload", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const key: MutationKey = ["margin-composer", "send-apart"];
  const anchor = {
    apart: true,
    artifact: "artifact-1",
    mark_id: "mark-1",
    quote: "b1\nb2",
  } as const;
  try {
    heldOf(tab).held.send(key, { ...request, anchor, sendKey: "send-apart" });
    await settle();
    pressedLongAgo(tab, "send-apart");

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    expect(after.get(key)?.request.anchor).toEqual(anchor);
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

test("a keep over a refused reply writes the mentions its box holds into the request, across a reload", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockRejectedValue(verdict);
  const link = "[@Planner](dispatch://agent/planner-session)";
  const seeds = [{ target: "session:planner-session", text: link }];
  const reply: SentRequest = {
    ...request,
    draft: { body: `${link} hello`, replacement: "" },
    replyTo: {
      actor: { id: "planner-session", kind: "session" },
      excerpt: "The relay is fixed",
      id: "comment-3",
      mentions: [{ target: "session:planner-session", title: "Planner" }],
      parentKind: "comment",
    },
  };
  const keyOf = (sendKey: string): MutationKey => ["issue-composer", sendKey];
  const own = {
    ask: reply.ask,
    draft: { body: `${link} the reader wrote this link.`, replacement: "" },
  };
  try {
    const before = heldOf(tab).held;
    before.send(keyOf("send-seeded"), { ...reply, seeds, sendKey: "send-seeded" });
    before.send(keyOf("send-let-go"), { ...reply, seeds, sendKey: "send-let-go" });
    before.send(keyOf("send-unkept"), { ...reply, seeds, sendKey: "send-unkept" });
    await waitFor(() => expect(before.get(keyOf("send-seeded"))?.status).toBe("refused"));
    await waitFor(() => expect(before.get(keyOf("send-let-go"))?.status).toBe("refused"));
    await waitFor(() => expect(before.get(keyOf("send-unkept"))?.status).toBe("refused"));
    before.keep(keyOf("send-seeded"), { ...own, seeds });
    before.keep(keyOf("send-let-go"), { ...own, seeds: [] });
    before.keep(keyOf("send-unkept"), own);
    const letGo = tab.kept("send-let-go") as { detail: { draft: object; request: object } };
    expect(letGo.detail.draft).toEqual(own);
    expect("seeds" in letGo.detail.request).toBe(false);
    const unkept = tab.kept("send-unkept") as { detail: { request: object } };
    expect("seeds" in unkept.detail.request).toBe(false);

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    expect(after.get(keyOf("send-seeded"))).toMatchObject({ draft: own, status: "refused" });
    expect(after.get(keyOf("send-seeded"))?.request).toEqual({
      ...reply,
      seeds,
      sendKey: "send-seeded",
    });
    expect(after.get(keyOf("send-let-go"))).toMatchObject({ draft: own, status: "refused" });
    expect(after.get(keyOf("send-let-go"))?.request).toEqual({ ...reply, sendKey: "send-let-go" });
    expect(after.get(keyOf("send-unkept"))?.request).toEqual({ ...reply, sendKey: "send-unkept" });
    expect(createComment).toHaveBeenCalledTimes(3);
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

test("a refused reply the reader carries off its reply keeps none of its box's mentions, across a reload", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockRejectedValue(verdict);
  const link = "[@Planner](dispatch://agent/planner-session)";
  const reply: SentRequest = {
    ...request,
    draft: { body: `${link} hello`, replacement: "" },
    replyTo: {
      actor: { id: "planner-session", kind: "session" },
      excerpt: "The relay is fixed",
      id: "comment-3",
      mentions: [{ target: "session:planner-session", title: "Planner" }],
      parentKind: "comment",
    },
    sendKey: "send-carried",
  };
  const key: MutationKey = ["issue-composer", "send-carried"];
  const carried = { ...reply, replyTo: null };
  try {
    const before = heldOf(tab).held;
    before.send(key, { ...reply, seeds: [{ target: "session:planner-session", text: link }] });
    await waitFor(() => expect(before.get(key)?.status).toBe("refused"));
    before.carry(key, reply, { owner: reply.owner, replyTo: null });
    expect(before.get(key)?.request).toEqual(carried);
    const kept = tab.kept("send-carried") as { detail: { request: object } };
    expect("seeds" in kept.detail.request).toBe(false);

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    expect(after.get(key)?.status).toBe("refused");
    expect(after.get(key)?.request).toEqual(carried);
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

test("leaving asks for confirmation only while a send is unconfirmed", async () => {
  const unload = new UnloadTarget();
  const answer = Promise.withResolvers<Message>();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockReturnValueOnce(answer.promise);
  const { held } = heldOf(keptTab(), signedIn(), unload);
  try {
    expect(unload.asks()).toBe(false);
    held.send(agentKey, agentSend);
    expect(unload.asks()).toBe(true);
    answer.resolve(sentMessage);
    await waitFor(() => expect(unload.asks()).toBe(false));
  } finally {
    createAgentMessage.mockRestore();
  }
});

test("a send pressed offline is tried, goes late, holds its name, and lands", async () => {
  const online = onlineManager.isOnline();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
    new NetworkError("/api/v1/agents/planner-session/messages", new TypeError("Failed to fetch"))
  );
  const client = signedIn();
  const { held } = heldOf(keptTab(), client);
  try {
    onlineManager.setOnline(false);
    await onFakeClock(async () => {
      held.send(agentKey, agentSend);
      await settle();
      expect(createAgentMessage).toHaveBeenCalledTimes(1);
      expect(client.isMutating({ mutationKey: agentKey })).toBe(1);
      for (let left = SEND_DEADLINE_MS; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.get(agentKey)?.status).toBe("late");
      expect(stoppable(held.get(agentKey))).toBe(true);
      expect(client.isMutating({ mutationKey: agentKey })).toBe(1);

      createAgentMessage.mockResolvedValueOnce(sentMessage);
      onlineManager.setOnline(true);
      for (let left = 31_000; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.get(agentKey)).toBeUndefined();
      expect(client.isMutating({ mutationKey: agentKey })).toBe(0);
    });
    expect(new Set(createAgentMessage.mock.calls.map(([, , bounds]) => bounds?.key)).size).toBe(1);
  } finally {
    onlineManager.setOnline(online);
    createAgentMessage.mockRestore();
  }
});

test("a session's sends are one line, shown and acted on from every surface of it", async () => {
  await onFakeClock(async () => {
    const client = signedIn();
    const bodies: string[] = [];
    const first = Promise.withResolvers<Message>();
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (_session, input) => {
        bodies.push(input.body);
        return input.body === "one" ? first.promise : Promise.withResolvers<Message>().promise;
      }
    );
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children);
    const live = renderHook(() => useSessionSends("planner-session"), { wrapper });
    const row = renderHook(() => useSessionSends("planner-session"), { wrapper });
    const rowHold = renderHook(() => useSending(agentKey), { wrapper });
    try {
      act(() => {
        live.result.current.send(["agent-live", "planner-session"], "one", "steer");
        live.result.current.send(["agent-live", "planner-session"], "two", "steer");
      });
      act(() => {
        heldSends(client).send(agentKey, { ...agentSend, sendKey: "row-1" });
      });
      await act(settle);
      expect(bodies).toEqual(["one"]);
      expect(live.result.current.pending.map((send) => send.draft.draft.body)).toEqual([
        "one",
        "two",
        "Status please",
      ]);
      expect(row.result.current.pending).toEqual(live.result.current.pending);
      expect(rowHold.result.current.sending).toBe(true);

      first.reject(verdict);
      await act(settle);
      expect(bodies).toEqual(["one", "two"]);
      const refused = row.result.current.pending.find((send) => send.status === "refused");
      expect(refused?.draft.draft.body).toBe("one");

      act(() => row.result.current.retry(refused as never));
      await act(settle);
      expect(live.result.current.pending.map((send) => send.draft.draft.body)).toEqual([
        "two",
        "Status please",
        "one",
      ]);
      expect(
        createAgentMessage.mock.calls.every(([session]) => session === "planner-session")
      ).toBe(true);
    } finally {
      live.unmount();
      row.unmount();
      rowHold.unmount();
      createAgentMessage.mockRestore();
    }
  });
});

test("a late send can be stopped, and its Retry goes under its key", async () => {
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "down" })
    );
    const { held } = heldOf();
    try {
      held.send(agentKey, agentSend);
      await pastTheDeadline();
      expect(held.stop(agentKey)).toBe(true);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();
      const stopped = held.get(agentKey);
      expect(stopped?.status === "refused" && stopped.refusal).toBeInstanceOf(SendStoppedError);
      const calls = createAgentMessage.mock.calls.length;
      jest.advanceTimersByTime(30 * 60_000);
      await settle();
      expect(createAgentMessage).toHaveBeenCalledTimes(calls);

      createAgentMessage.mockResolvedValue(sentMessage);
      retryHeld(held, agentKey);
      await settle();
      expect(createAgentMessage).toHaveBeenCalledTimes(calls + 1);
      expect(createAgentMessage.mock.calls.at(-1)?.[2].key).toBe(agentSend.sendKey);
      expect(held.get(agentKey)).toBeUndefined();
    } finally {
      createAgentMessage.mockRestore();
    }
  });
});

test("a message that may have arrived keeps its doubt when it is sent again unchanged, and an edited one starts without it", async () => {
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      lostThenRefused("/api/v1/agents/planner-session/messages")
    );
    const { held } = heldOf();
    const sentAs = async (send: SentRequest) => {
      held.send(agentKey, send);
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await settle();
      const refused = held.get(agentKey);
      return {
        doubted: refused?.status === "refused" && endedWithoutVerdict(refused.refusal),
        tries: createAgentMessage.mock.calls.length,
      };
    };
    try {
      expect(await sentAs(agentSend)).toEqual({ doubted: true, tries: 2 });
      expect(await sentAs({ ...agentSend, sendKey: "send-2" })).toEqual({
        doubted: true,
        tries: 3,
      });
      const edited = { body: "Another message", replacement: "" };
      expect(await sentAs({ ...agentSend, draft: edited, sendKey: "send-3" })).toEqual({
        doubted: false,
        tries: 4,
      });
    } finally {
      createAgentMessage.mockRestore();
    }
  });
});

test("a message that may have arrived keeps its doubt through a Retry, a stop and a second Retry under the same key", async () => {
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      lostThenRefused("/api/v1/agents/planner-session/messages")
    );
    const { held } = heldOf();
    const doubted = () => {
      const refused = held.get(agentKey);
      return refused?.status === "refused" && endedWithoutVerdict(refused.refusal);
    };
    try {
      held.send(agentKey, agentSend);
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await settle();
      expect(doubted()).toBe(true);

      createAgentMessage.mockImplementation(down);
      retryHeld(held, agentKey);
      await pastTheDeadline();
      expect(held.stop(agentKey)).toBe(true);
      await settle();
      const second = held.get(agentKey)?.request.sendKey;
      expect(second).not.toBe(agentSend.sendKey);
      expect(doubted()).toBe(true);

      createAgentMessage.mockRejectedValue(
        new ApiError(403, { code: "FORBIDDEN", error: "not yours" })
      );
      retryHeld(held, agentKey);
      await settle();
      expect(createAgentMessage.mock.calls.at(-1)?.[2].key).toBe(second);
      expect(doubted()).toBe(true);
    } finally {
      createAgentMessage.mockRestore();
    }
  });
});

test("a comment that may have been posted says where it may be once it is carried to another issue", async () => {
  await onFakeClock(async () => {
    const createComment = spyOn(api, "createComment").mockImplementation(
      lostThenRefused("/api/v1/issues/CORE-1/comments")
    );
    const { held } = heldOf();
    const name: MutationKey = ["conversation-composer", "CORE-1"];
    try {
      held.send(name, request);
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await settle();
      held.carry(name, request, {
        owner: { issueKey: "CORE-2", kind: "issue" },
        replyTo: null,
        statement: undefined,
      });
      const carried = held.get(name);
      expect(carried?.status === "refused" && carried.refusal).toBeInstanceOf(SendMovedError);
      expect(carried?.request.sendKey).not.toBe(request.sendKey);
    } finally {
      createComment.mockRestore();
    }
  });
});

function heldTurn(held: HeldSend, sends: Pick<SessionSends, "discard" | "retry" | "stop">) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    createElement(QueryClientProvider, { client }, createElement(PendingSendTurn, { held, sends }))
  );
}

const MESSAGE_NOT_CONFIRMED =
  "Dispatch has not confirmed your message: it may have been delivered. Retry sends it again. " +
  "If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a " +
  "Retry is a new write, and it can be delivered twice.";

function messagesAnswered(answer: () => Promise<Message>) {
  const keys: string[] = [];
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (sessionID, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v1/agents/${sessionID}/messages` });
      keys.push(bounds.key);
      return answer();
    }
  );
  return { createAgentMessage, keys };
}

const down = () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));

const unanswered = () => Promise.withResolvers<Message>().promise;

async function pastTheDeadline(): Promise<void> {
  for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
    jest.advanceTimersByTime(500);
    await settle();
  }
}

test("unknown outcome: a message past its deadline says on its turn that it is still sending, and once stopped that Dispatch has not confirmed it", async () => {
  await onFakeClock(async () => {
    const { createAgentMessage } = messagesAnswered(down);
    const { held } = heldOf();
    const sends = { discard: () => {}, retry: () => true, stop: () => void held.stop(agentKey) };
    try {
      held.send(agentKey, agentSend);
      await pastTheDeadline();
      const late = held.get(agentKey);
      expect(stoppable(late)).toBe(true);
      const turn = heldTurn(late as HeldSend, sends);
      try {
        expect(turn.getByRole("status").textContent).toBe(
          "Still sending — Dispatch has not confirmed it yet. It keeps trying, and the message is delivered once."
        );
        expect(turn.queryByRole("button", { name: "Retry" })).toBeNull();
        act(() => turn.getByRole("button", { name: "Stop trying" }).click());
      } finally {
        turn.unmount();
      }
      jest.advanceTimersByTime(60_000);
      await settle();
      const stopped = heldTurn(held.get(agentKey) as HeldSend, sends);
      try {
        expect(stopped.getByTestId("agent-send-error").textContent).toBe(MESSAGE_NOT_CONFIRMED);
        expect(stopped.getByRole("button", { name: "Retry" })).toBeTruthy();
      } finally {
        stopped.unmount();
      }
    } finally {
      createAgentMessage.mockRestore();
    }
  });
});

test("unknown outcome: a message a reload interrupted after its request went out is not confirmed, and its Retry keeps its key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    let answer: () => Promise<Message> = unanswered;
    const { createAgentMessage, keys } = messagesAnswered(() => answer());
    try {
      heldOf(tab).held.send(agentKey, agentSend);
      await settle();
      expect(tab.kept("send-1")).toMatchObject({ carried: "POST", sent: true });
      pressedLongAgo(tab, "send-1");

      const { held, writes } = heldOf(tab);
      writes.resume("alice");
      await settle();
      const resumed = held.get(agentKey);
      const refusal = resumed?.status === "refused" ? resumed.refusal : undefined;
      expect(refusal).toBeInstanceOf(SendStoppedError);
      expect(refusal).not.toBeInstanceOf(SendInterruptedError);
      expect(refusal?.message).toBe(MESSAGE_NOT_CONFIRMED);
      expect(keys).toEqual(["send-1"]);

      answer = () => Promise.resolve(sentMessage);
      retryHeld(held, agentKey);
      await settle();
      expect(resumed?.request.sendKey).toBe("send-1");
      expect(keys).toEqual(["send-1", "send-1"]);
      expect(held.get(agentKey)).toBeUndefined();
    } finally {
      createAgentMessage.mockRestore();
      tab.close();
    }
  });
});

test("nothing went out: a message a reload interrupted while it waited its turn says it was not sent", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const { createAgentMessage, keys } = messagesAnswered(unanswered);
    const waitingKey: MutationKey = ["agent-live", "planner-session"];
    const waiting: SentRequest = {
      ...agentSend,
      draft: { body: "And then this", replacement: "" },
      sendKey: "send-waiting",
    };
    const sends = { discard: () => {}, retry: () => true, stop: () => {} };
    try {
      const before = heldOf(tab).held;
      before.send(agentKey, agentSend);
      before.send(waitingKey, waiting);
      await settle();
      expect(before.get(waitingKey)?.status).toBe("waiting");
      expect(tab.kept("send-waiting")).toMatchObject({ carried: null, sent: false });
      pressedLongAgo(tab, "send-1");
      pressedLongAgo(tab, "send-waiting");

      const { held, writes } = heldOf(tab);
      writes.resume("alice");
      await settle();
      const resumed = held.get(waitingKey);
      const refusal = resumed?.status === "refused" ? resumed.refusal : undefined;
      expect(refusal).toBeInstanceOf(SendInterruptedError);
      const notSent =
        "Not sent: this page was closed before your message went out. Retry sends it again. If " +
        "you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, " +
        "a Retry is a new write, and it can be delivered twice.";
      expect(refusal?.message).toBe(notSent);
      const turn = heldTurn(resumed as HeldSend, sends);
      try {
        expect(turn.getByTestId("agent-send-error").textContent).toBe(notSent);
      } finally {
        turn.unmount();
      }
      expect(keys).toEqual(["send-1"]);
      const ahead = held.get(agentKey);
      const aheadRefusal = ahead?.status === "refused" ? ahead.refusal : undefined;
      expect(aheadRefusal).toBeInstanceOf(SendStoppedError);
      expect(aheadRefusal).not.toBeInstanceOf(SendInterruptedError);
    } finally {
      createAgentMessage.mockRestore();
      tab.close();
    }
  });
});

test("a send held for a sign-out in another tab says so, and goes on once released", async () => {
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
      new NetworkError("/api/v1/agents/planner-session/messages", new TypeError("Failed to fetch"))
    );
    const { held, writes } = heldOf();
    const sends = { discard: () => {}, retry: () => true, stop: () => {} };
    try {
      held.send(agentKey, agentSend);
      await settle();
      writes.holdFor("alice");
      await settle();
      const waiting = held.get(agentKey);
      expect(waiting?.signingOutElsewhere).toBe(true);
      const turn = heldTurn(waiting as HeldSend, sends);
      expect(turn.getByRole("status").textContent).toBe("Waiting for a sign-out in another tab");
      turn.unmount();
      const calls = createAgentMessage.mock.calls.length;
      jest.advanceTimersByTime(10_000);
      await settle();
      expect(createAgentMessage).toHaveBeenCalledTimes(calls);

      writes.release("alice");
      await settle();
      const going = held.get(agentKey);
      expect(going?.signingOutElsewhere).toBe(false);
      expect(createAgentMessage.mock.calls.length).toBeGreaterThan(calls);
      const again = heldTurn(going as HeldSend, sends);
      expect(again.getByRole("status").textContent).toBe("Sending…");
      again.unmount();
    } finally {
      createAgentMessage.mockRestore();
    }
  });
});

test("a send whose key has run out says so on its turn, with Retry and Discard", async () => {
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v1/agents/${sessionID}/messages`,
        });
        return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      }
    );
    const { held } = heldOf();
    const sends = { discard: () => {}, retry: () => true, stop: () => {} };
    try {
      held.send(agentKey, {
        ...agentSend,
        sendKey: keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS),
      });
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await settle();
      expect(held.get(agentKey)?.status).toBe("refused");
      expect(createAgentMessage).toHaveBeenCalledTimes(1);
      const spent = held.get(agentKey);
      expect(spent?.status === "refused" && spent.refusal).toBeInstanceOf(SendExpiredError);

      const turn = heldTurn(spent as HeldSend, sends);
      try {
        expect(turn.getByTestId("agent-send-error").textContent).toBe(
          new SendExpiredError().message
        );
        expect(turn.getByRole("button", { name: "Retry" })).toBeTruthy();
        expect(turn.getByRole("button", { name: "Discard" })).toBeTruthy();
      } finally {
        turn.unmount();
      }
    } finally {
      createAgentMessage.mockRestore();
    }
  });
});

test("a send re-pressed under its key sends nothing under it after a reload", async () => {
  const waitingOutTheKey = async (reload: boolean) => {
    const tab = keptTab();
    const ahead = Promise.withResolvers<Message>();
    const keys: string[] = [];
    const sendKey = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 2 * SEND_DEADLINE_MS);
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v1/agents/${sessionID}/messages`,
        });
        keys.push(bounds.key);
        return input.body === "Ahead"
          ? ahead.promise
          : Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      }
    );
    const aheadKey: MutationKey = ["agent-live", "planner-session"];
    try {
      const first = heldOf(tab);
      first.held.send(agentKey, { ...agentSend, sendKey });
      await pastTheDeadline();
      expect(first.held.stop(agentKey)).toBe(true);
      await settle();
      first.held.send(aheadKey, {
        ...agentSend,
        draft: { body: "Ahead", replacement: "" },
        sendKey: "send-ahead",
      });
      await settle();
      retryHeld(first.held, agentKey);
      await settle();
      const kept = tab.kept(sendKey);
      const sentUnderIt = () => keys.filter((key) => key === sendKey).length;
      const beforeTheWait = sentUnderIt();
      jest.advanceTimersByTime(IDEMPOTENCY_KEY_TTL_MS);
      await settle();

      const page = reload ? heldOf(tab) : first;
      if (reload) page.writes.resume("alice");
      else ahead.resolve(sentMessage);
      await settle();
      const refused = page.held.get(agentKey);
      retryHeld(page.held, agentKey);
      await settle();
      ahead.resolve(sentMessage);
      await settle();
      return { kept, refused, sentAfterTheWait: sentUnderIt() - beforeTheWait };
    } finally {
      createAgentMessage.mockRestore();
      tab.close();
    }
  };

  await onFakeClock(async () => {
    for (const reload of [false, true]) {
      const { kept, refused, sentAfterTheWait } = await waitingOutTheKey(reload);
      expect(sentAfterTheWait).toBe(0);
      expect(refused?.status === "refused" && refused.refusal).toBeInstanceOf(SendExpiredError);
      expect(kept).toMatchObject({
        carried: "POST",
        request: { body: { body: "Status please", delivery: "steer" } },
        sent: true,
      });
    }
  });
});

const newText: SentRequest = { ...agentSend, draft: { body: "New text", replacement: "" } };

test.each([
  ["recorded", false],
  ["refused", true],
] as const)(
  "a new compose Send in place of a refused message whose close is %s goes out only once that message is retired, and otherwise keeps it and refuses the press",
  async (_how, refuse) => {
    const tab = keptTab();
    const { held, writes } = heldOf(tab);
    const name = composeSendKey("draft", "planner-session");
    const bodies: string[] = [];
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (_session, input) => {
        bodies.push(input.body);
        return bodies.length === 1
          ? Promise.reject(verdict)
          : Promise.withResolvers<Message>().promise;
      }
    );
    try {
      expect(held.send(name, { ...agentSend, sendKey: keyMinted(Date.now()) })).toBe(true);
      await waitFor(() => expect(held.get(name)?.status).toBe("refused"));
      tab.ledger.refuseCloses = refuse;
      const next = { ...newText, sendKey: keyMinted(Date.now() + 1) };
      if (refuse) expect(() => held.send(name, next)).toThrow(EarlierTryKeptError);
      else expect(held.send(name, next)).toBe(true);
      await waitFor(() => expect(bodies).toHaveLength(refuse ? 1 : 2));
      await new Promise((done) => setTimeout(done, 0));
      expect({
        bodies,
        held: { body: held.get(name)?.draft.draft.body, status: held.get(name)?.status },
        rows: writes.rows().length,
      }).toEqual(
        refuse
          ? {
              bodies: ["Status please"],
              held: { body: "Status please", status: "refused" },
              rows: 1,
            }
          : {
              bodies: ["Status please", "New text"],
              held: { body: "New text", status: "sending" },
              rows: 1,
            }
      );
    } finally {
      createAgentMessage.mockRestore();
      writes.clear();
      tab.close();
    }
  }
);

test("a composer whose new Send cannot retire the refused message shows that the earlier try is kept, and sends nothing new", async () => {
  const client = signedIn();
  const name = composeSendKey("draft", "planner-session");
  const bodies: string[] = [];
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (_session, input) => {
      bodies.push(input.body);
      return bodies.length === 1
        ? Promise.reject(verdict)
        : Promise.withResolvers<Message>().promise;
    }
  );
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const composer = renderHook(
    () => useComposerSend(name, { landed: () => {}, refused: () => {} }),
    { wrapper }
  );
  let restore = () => {};
  try {
    act(() =>
      composer.result.current.send(() => ({
        request: { ...agentSend, sendKey: keyMinted(Date.now()) },
      }))
    );
    await waitFor(() => expect(heldSends(client).get(name)?.status).toBe("refused"));
    restore = installRefusingCloses();
    act(() =>
      composer.result.current.send(() => ({
        request: { ...newText, sendKey: keyMinted(Date.now() + 1) },
      }))
    );
    const refusal = composer.result.current.refusal;
    expect(refusal).toBeInstanceOf(EarlierTryKeptError);
    expect(apiErrorMessage(refusal, "Could not send.")).toBe(EARLIER_TRY_KEPT_TEXT);
    await new Promise((done) => setTimeout(done, 0));
    expect(bodies).toEqual(["Status please"]);
    expect(heldSends(client).get(name)?.draft.draft.body).toBe("Status please");
  } finally {
    restore();
    composer.unmount();
    createAgentMessage.mockRestore();
    writesOf(client).clear();
  }
});

test("a session's single-flight send whose earlier try cannot be retired sends nothing new and keeps the earlier try, and the press does not throw", async () => {
  const client = signedIn();
  const bodies: string[] = [];
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (_session, input) => {
      bodies.push(input.body);
      return bodies.length === 1
        ? Promise.reject(verdict)
        : Promise.withResolvers<Message>().promise;
    }
  );
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const sends = renderHook(() => useSessionSends("planner-session"), { wrapper });
  const name: MutationKey = ["agent-live", "planner-session", "send-again", "turn-1"];
  let restore = () => {};
  try {
    act(() => sends.result.current.send(name, "Again", "steer", undefined, { singleFlight: true }));
    await waitFor(() => expect(heldSends(client).get(name)?.status).toBe("refused"));
    restore = installRefusingCloses();
    act(() => sends.result.current.send(name, "Again", "steer", undefined, { singleFlight: true }));
    await new Promise((done) => setTimeout(done, 0));
    expect(bodies).toEqual(["Again"]);
    expect(heldSends(client).get(name)?.status).toBe("refused");
  } finally {
    restore();
    sends.unmount();
    createAgentMessage.mockRestore();
    writesOf(client).clear();
  }
});

test("a new compose Send in place of a refused message records each close once, so a refusal of a second close of the same key cannot drop the new text", async () => {
  const tab = keptTab();
  const { held, writes } = heldOf(tab);
  const name = composeSendKey("draft", "planner-session");
  const bodies: string[] = [];
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (_session, input) => {
      bodies.push(input.body);
      return bodies.length === 1
        ? Promise.reject(verdict)
        : Promise.withResolvers<Message>().promise;
    }
  );
  const close = tab.ledger.close.bind(tab.ledger);
  const closes: string[] = [];
  try {
    expect(held.send(name, { ...agentSend, sendKey: keyMinted(Date.now()) })).toBe(true);
    await waitFor(() => expect(held.get(name)?.status).toBe("refused"));
    tab.ledger.close = (key, now) => {
      closes.push(key);
      return closes.filter((each) => each === key).length === 1 && close(key, now);
    };
    expect(held.send(name, { ...newText, sendKey: keyMinted(Date.now() + 1) })).toBe(true);
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect({
      bodies,
      closedTwice: closes.filter((key, index) => closes.indexOf(key) !== index),
      held: held.get(name)?.draft.draft.body,
    }).toEqual({ bodies: ["Status please", "New text"], closedTwice: [], held: "New text" });
  } finally {
    createAgentMessage.mockRestore();
    writes.clear();
    tab.close();
  }
});

test.each([
  ["recorded", false],
  ["refused", true],
] as const)(
  "a refused turn's Retry whose earlier try's close is %s sends the turn again only once that try is retired, and otherwise says on the turn that the earlier try is kept",
  async (_how, refuse) => {
    const tab = keptTab();
    const { held, writes } = heldOf(tab);
    const bodies: string[] = [];
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (_session, input) => {
        bodies.push(input.body);
        return bodies.length === 1
          ? Promise.reject(verdict)
          : Promise.withResolvers<Message>().promise;
      }
    );
    let thrown: unknown;
    const sends = {
      discard: () => {},
      retry: (pressed: HeldSend) => {
        try {
          return held.retry(pressed.mutationKey);
        } catch (error) {
          thrown = error;
          return true;
        }
      },
      stop: () => {},
    };
    try {
      expect(held.send(agentKey, agentSend)).toBe(true);
      await waitFor(() => expect(held.get(agentKey)?.status).toBe("refused"));
      tab.ledger.refuseCloses = refuse;
      const turn = heldTurn(held.get(agentKey) as HeldSend, sends);
      try {
        act(() => turn.getByRole("button", { name: "Retry" }).click());
        await waitFor(() =>
          expect(thrown !== undefined || bodies.length === (refuse ? 1 : 2)).toBe(true)
        );
        await new Promise((done) => setTimeout(done, 0));
        expect({
          bodies: bodies.length,
          kept: turn.queryByText(EARLIER_TRY_KEPT_TEXT) !== null,
          status: held.get(agentKey)?.status,
          thrown,
        }).toEqual(
          refuse
            ? { bodies: 1, kept: true, status: "refused", thrown: undefined }
            : { bodies: 2, kept: false, status: "sending", thrown: undefined }
        );
      } finally {
        turn.unmount();
      }
    } finally {
      createAgentMessage.mockRestore();
      writes.clear();
      tab.close();
    }
  }
);

test("a composer's Retry that cannot retire the earlier try says so, and the words go once that earlier try is gone", async () => {
  const client = signedIn();
  const name = composeSendKey("draft", "planner-session");
  const bodies: string[] = [];
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (_session, input) => {
      bodies.push(input.body);
      return Promise.reject(verdict);
    }
  );
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const composer = renderHook(
    () => useComposerSend(name, { landed: () => {}, refused: () => {} }),
    { wrapper }
  );
  let restore = () => {};
  try {
    act(() =>
      composer.result.current.send(() => ({
        request: { ...agentSend, sendKey: keyMinted(Date.now()) },
      }))
    );
    await waitFor(() => expect(heldSends(client).get(name)?.status).toBe("refused"));
    restore = installRefusingCloses();
    act(() => composer.result.current.retry());
    expect(composer.result.current.refusal).toBeInstanceOf(EarlierTryKeptError);
    await new Promise((done) => setTimeout(done, 0));
    expect(bodies).toEqual(["Status please"]);
    restore();
    restore = () => {};
    act(() => heldSends(client).discard(name));
    await waitFor(() => expect(heldSends(client).get(name)).toBeUndefined());
    expect(composer.result.current.refusal).toBeUndefined();
  } finally {
    restore();
    composer.unmount();
    createAgentMessage.mockRestore();
    writesOf(client).clear();
  }
});

test("a composer's prepared Send that cannot retire the earlier try says so, and the words go once that earlier try is gone", async () => {
  const client = signedIn();
  const name = composeSendKey("draft", "planner-session");
  const bodies: string[] = [];
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (_session, input) => {
      bodies.push(input.body);
      return Promise.reject(verdict);
    }
  );
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const composer = renderHook(
    () => useComposerSend(name, { landed: () => {}, refused: () => {} }),
    { wrapper }
  );
  let restore = () => {};
  try {
    act(() =>
      composer.result.current.send(() => ({
        request: { ...agentSend, sendKey: keyMinted(Date.now()) },
      }))
    );
    await waitFor(() => expect(heldSends(client).get(name)?.status).toBe("refused"));
    restore = installRefusingCloses();
    act(() =>
      composer.result.current.send(() => {
        const ready = { request: { ...newText, sendKey: keyMinted(Date.now() + 1) } };
        return async () => ready;
      })
    );
    await waitFor(() =>
      expect(composer.result.current.refusal).toBeInstanceOf(EarlierTryKeptError)
    );
    expect(bodies).toEqual(["Status please"]);
    restore();
    restore = () => {};
    act(() => heldSends(client).discard(name));
    await waitFor(() => expect(heldSends(client).get(name)).toBeUndefined());
    expect(composer.result.current.refusal).toBeUndefined();
  } finally {
    restore();
    composer.unmount();
    createAgentMessage.mockRestore();
    writesOf(client).clear();
  }
});

test.each(["Retry", "new Send", "prepared Send"] as const)(
  "a composer's %s whose words say the earlier try is kept gives way to the refusal of a later Retry from Pending changes",
  async (how) => {
    const client = signedIn();
    const name = composeSendKey("draft", "planner-session");
    const later = new ApiError(403, { code: "FORBIDDEN", error: "a later, different refusal" });
    const bodies: string[] = [];
    let refuseWith = verdict;
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (_session, input) => {
        bodies.push(input.body);
        return Promise.reject(refuseWith);
      }
    );
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children);
    const composer = renderHook(
      () => useComposerSend(name, { landed: () => {}, refused: () => {} }),
      { wrapper }
    );
    let restore = () => {};
    try {
      act(() =>
        composer.result.current.send(() => ({
          request: { ...agentSend, sendKey: keyMinted(Date.now()) },
        }))
      );
      await waitFor(() => expect(heldSends(client).get(name)?.status).toBe("refused"));
      restore = installRefusingCloses();
      const next = () => ({ request: { ...newText, sendKey: keyMinted(Date.now() + 1) } });
      act(() => {
        if (how === "Retry") composer.result.current.retry();
        else if (how === "new Send") composer.result.current.send(next);
        else
          composer.result.current.send(() => {
            const ready = next();
            return async () => ready;
          });
      });
      await waitFor(() =>
        expect(composer.result.current.refusal).toBeInstanceOf(EarlierTryKeptError)
      );
      expect(bodies).toEqual(["Status please"]);
      restore();
      restore = () => {};
      const row = heldSends(client).get(name);
      refuseWith = later;
      let retried = false;
      act(() => {
        retried = writesOf(client).retry(row?.id ?? 0);
      });
      expect(retried).toBe(true);
      await waitFor(() => expect(heldSends(client).get(name)).toMatchObject({ refusal: later }));
      expect({
        bodies: bodies.length,
        row: heldSends(client).get(name),
        shown: apiErrorMessage(composer.result.current.refusal, "none"),
      }).toMatchObject({
        bodies: 2,
        row: { id: row?.id, status: "refused" },
        shown: apiErrorMessage(later, "none"),
      });
    } finally {
      restore();
      composer.unmount();
      createAgentMessage.mockRestore();
      writesOf(client).clear();
    }
  }
);

test("a composer's prepared Send that cannot retire the earlier try says so, also when a Retry from Pending changes draws a new refusal while it is prepared", async () => {
  const client = signedIn();
  const name = composeSendKey("draft", "planner-session");
  const later = new ApiError(403, { code: "FORBIDDEN", error: "a later, different refusal" });
  const bodies: string[] = [];
  let refuseWith = verdict;
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (_session, input) => {
      bodies.push(input.body);
      return Promise.reject(refuseWith);
    }
  );
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const composer = renderHook(
    () => useComposerSend(name, { landed: () => {}, refused: () => {} }),
    { wrapper }
  );
  let restore = () => {};
  try {
    act(() =>
      composer.result.current.send(() => ({
        request: { ...agentSend, sendKey: keyMinted(Date.now()) },
      }))
    );
    await waitFor(() => expect(heldSends(client).get(name)?.status).toBe("refused"));
    const row = heldSends(client).get(name);
    const prepared = Promise.withResolvers<void>();
    act(() =>
      composer.result.current.send(() => {
        const ready = { request: { ...newText, sendKey: keyMinted(Date.now() + 1) } };
        return async () => {
          await prepared.promise;
          return ready;
        };
      })
    );
    refuseWith = later;
    let retried = false;
    act(() => {
      retried = writesOf(client).retry(row?.id ?? 0);
    });
    expect(retried).toBe(true);
    await waitFor(() => expect(heldSends(client).get(name)).toMatchObject({ refusal: later }));
    restore = installRefusingCloses();
    await act(async () => {
      prepared.resolve();
      await prepared.promise;
    });
    await waitFor(() => expect(composer.result.current.sending).toBe(false));
    await waitFor(() =>
      expect(composer.result.current.refusal).toBeInstanceOf(EarlierTryKeptError)
    );
    expect({ bodies, row: heldSends(client).get(name) }).toMatchObject({
      bodies: ["Status please", "Status please"],
      row: { id: row?.id, refusal: later, status: "refused" },
    });
  } finally {
    restore();
    composer.unmount();
    createAgentMessage.mockRestore();
    writesOf(client).clear();
  }
});

function replyElsewhere(): Address {
  return {
    anchor: agentSend.anchor,
    edit: undefined,
    kind: agentSend.kind,
    owner: agentSend.owner,
    replyTo: {
      actor: { id: "planner-session", kind: "session" },
      excerpt: "The relay is fixed",
      id: "message-9",
      mentions: [],
      parentKind: "comment",
    },
    statement: agentSend.statement,
  };
}

test("a composer for another reply says its Retry kept the earlier try of a moved send, also after its draft and mentions are kept, and the words give way when a Retry from Pending changes is stopped again", async () => {
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v1/agents/${sessionID}/messages`,
        });
        return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      }
    );
    const client = signedIn();
    const writes = writesOf(client);
    const held = heldSends(client);
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children);
    const stopAgain = async () => {
      await pastTheDeadline();
      held.stop(agentKey);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();
    };
    let restore = () => {};
    const composer = renderHook(
      () =>
        useComposerSend(agentKey, {
          composeAddress: replyElsewhere(),
          landed: () => {},
          refused: () => {},
        }),
      { wrapper }
    );
    try {
      act(() => held.send(agentKey, agentSend));
      await act(stopAgain);
      act(() =>
        held.carry(agentKey, agentSend, {
          owner: agentSend.owner,
          replyTo: {
            actor: { id: "planner-session", kind: "session" },
            excerpt: "The relay is fixed",
            id: "message-3",
            mentions: [],
            parentKind: "comment",
          },
        })
      );
      expect(composer.result.current.refusal).toBeInstanceOf(SendMovedError);
      const posts = createAgentMessage.mock.calls.length;
      restore = installRefusingCloses();
      act(() => composer.result.current.retry());
      await act(settle);
      expect({
        posts: createAgentMessage.mock.calls.length,
        refusal: composer.result.current.refusal,
      }).toMatchObject({ posts, refusal: expect.any(EarlierTryKeptError) });
      restore();
      restore = () => {};
      for (const seeds of [undefined, [{ target: "session:planner-session", text: "@planner" }]]) {
        act(() =>
          composer.result.current.keep({
            ask: agentSend.ask,
            draft: { body: `Status please ${seeds?.length ?? 0}`, replacement: "" },
            seeds,
          })
        );
        await act(settle);
        expect({
          posts: createAgentMessage.mock.calls.length,
          refusal: composer.result.current.refusal,
          status: held.get(agentKey)?.status,
        }).toMatchObject({ posts, refusal: expect.any(EarlierTryKeptError), status: "refused" });
      }
      act(() => {
        writes.retry(held.get(agentKey)?.id ?? 0);
      });
      await act(stopAgain);
      expect(createAgentMessage.mock.calls.length).toBeGreaterThan(posts);
      expect(composer.result.current.refusal).toBeInstanceOf(SendMovedError);
    } finally {
      restore();
      composer.unmount();
      createAgentMessage.mockRestore();
      writes.clear();
    }
  });
});

test("a moved send keeps one refusal across renders of a new address and keeps of its draft and mentions, and a new address or a new refusal of its row makes a new one", async () => {
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v1/agents/${sessionID}/messages`,
        });
        return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      }
    );
    const client = signedIn();
    const writes = writesOf(client);
    const held = heldSends(client);
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children);
    const refusalOf = (send: HeldSend | undefined) =>
      send?.status === "refused" ? send.refusal : undefined;
    const stopAgain = async () => {
      await pastTheDeadline();
      held.stop(agentKey);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();
    };
    try {
      held.send(agentKey, agentSend);
      await stopAgain();
      const before = renderHook(() => useHeldSend(agentKey, replyElsewhere()), { wrapper });
      const first = refusalOf(before.result.current);
      before.rerender();
      const second = refusalOf(before.result.current);
      expect(first).toBeInstanceOf(SendMovedError);
      expect(second).toBe(first);
      act(() => {
        held.keep(agentKey, {
          ask: agentSend.ask,
          draft: { body: "Status, again", replacement: "" },
        });
        held.keep(agentKey, {
          ask: agentSend.ask,
          draft: { body: "Status, @planner", replacement: "" },
          seeds: [{ target: "session:planner-session", text: "@planner" }],
        });
      });
      before.rerender();
      expect(refusalOf(before.result.current)).toBe(first);
      act(() =>
        held.readdress(agentKey, {
          ...agentSend,
          replyTo: {
            actor: { id: "planner-session", kind: "session" },
            excerpt: "The relay is fixed",
            id: "message-3",
            mentions: [],
            parentKind: "comment",
          },
        })
      );
      before.rerender();
      const readdressed = refusalOf(before.result.current);
      before.unmount();
      expect(readdressed).toBeInstanceOf(SendMovedError);
      expect(readdressed).not.toBe(first);
      writes.retry(held.get(agentKey)?.id ?? 0);
      await stopAgain();
      const after = renderHook(() => useHeldSend(agentKey, replyElsewhere()), { wrapper });
      const third = refusalOf(after.result.current);
      after.unmount();
      expect(third).toBeInstanceOf(SendMovedError);
      expect(third).not.toBe(first);
    } finally {
      createAgentMessage.mockRestore();
      writes.clear();
    }
  });
});

for (const how of ["Retry", "Discard"] as const) {
  test(`a composer whose key holds refused messages at two addresses acts on the one it shows: ${how}`, async () => {
    const client = signedIn();
    const writes = writesOf(client);
    const name = composeSendKey("draft", "planner-session");
    const bodies: string[] = [];
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (_session, input) => {
        bodies.push(input.body);
        return Promise.reject(verdict);
      }
    );
    const atB = replyElsewhere();
    let address: Address = atB;
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children);
    const composer = renderHook(
      () => useComposerSend(name, { composeAddress: address, landed: () => {}, refused: () => {} }),
      { wrapper }
    );
    const sendAt = async (body: string, replyTo: SentRequest["replyTo"], later: number) => {
      act(() =>
        composer.result.current.send(() => ({
          request: {
            ...agentSend,
            draft: { body, replacement: "" },
            replyTo,
            sendKey: keyMinted(Date.now() + later),
          },
        }))
      );
      await waitFor(() => expect(bodies.at(-1)).toBe(body));
      await waitFor(() => expect(composer.result.current.held?.status).toBe("refused"));
      return composer.result.current.held?.id;
    };
    try {
      const rowB = await sendAt("B text", atB.replyTo, 0);
      address = { ...atB, replyTo: null };
      composer.rerender();
      const rowA = await sendAt("A text", null, 1);
      address = atB;
      composer.rerender();
      expect({ rowA: rowA === rowB, shown: composer.result.current.held?.id }).toEqual({
        rowA: false,
        shown: rowB,
      });
      if (how === "Retry") {
        act(() => composer.result.current.retry());
        await waitFor(() => expect(bodies).toHaveLength(3));
        expect(bodies).toEqual(["B text", "A text", "B text"]);
      } else {
        act(() => composer.result.current.discard());
        await act(settle);
        expect(writes.rows()).toHaveLength(1);
        expect(heldSends(client).get(name, { ...atB, replyTo: null })?.id).toBe(rowA);
      }
    } finally {
      composer.unmount();
      createAgentMessage.mockRestore();
      writes.clear();
    }
  });
}

for (const stopper of ["composer", "session turn"] as const) {
  test(`a composer whose key holds its late message and a newer refused one at another address says it is sending, and the ${stopper}'s Stop stops the one it shows`, async () => {
    await onFakeClock(async () => {
      let calls = 0;
      const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
        (sessionID, input, bounds) => {
          calls += 1;
          if (calls <= 2) return Promise.reject(verdict);
          bounds.sent?.({
            body: input,
            method: "POST",
            path: `/api/v1/agents/${sessionID}/messages`,
          });
          return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
        }
      );
      const client = signedIn();
      const writes = writesOf(client);
      const name = composeSendKey("draft", "planner-session");
      const atB = replyElsewhere();
      let address: Address = atB;
      const wrapper = ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children);
      const composer = renderHook(
        () =>
          useComposerSend(name, { composeAddress: address, landed: () => {}, refused: () => {} }),
        { wrapper }
      );
      const turns = renderHook(() => useSessionSends("planner-session"), { wrapper });
      const sendAt = async (body: string, replyTo: SentRequest["replyTo"], later: number) => {
        act(() =>
          composer.result.current.send(() => ({
            request: {
              ...agentSend,
              draft: { body, replacement: "" },
              replyTo,
              sendKey: keyMinted(Date.now() + later),
            },
          }))
        );
        await act(settle);
        return composer.result.current.held?.id ?? 0;
      };
      try {
        const rowB = await sendAt("B text", atB.replyTo, 0);
        address = { ...atB, replyTo: null };
        composer.rerender();
        const rowA = await sendAt("A text", null, 1);
        address = atB;
        composer.rerender();
        act(() => {
          writes.retry(rowB);
        });
        await act(async () => {
          for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
            jest.advanceTimersByTime(500);
            await settle();
          }
        });
        expect(writes.rows().map((row) => [row.id, row.status])).toEqual([
          [rowB, "late"],
          [rowA, "refused"],
        ]);
        expect({
          sendingNow: composer.result.current.sendingNow(),
          shown: composer.result.current.held?.id,
        }).toEqual({ sendingNow: true, shown: rowB });
        const turn = turns.result.current.pending.find((each) => each.id === rowB);
        expect(turn?.status).toBe("late");
        act(() => {
          if (stopper === "composer") composer.result.current.stop();
          else if (turn !== undefined) turns.result.current.stop(turn);
        });
        await act(settle);
        expect({
          rows: writes.rows().map((row) => [row.id, row.status]),
          sendingNow: composer.result.current.sendingNow(),
        }).toEqual({
          rows: [
            [rowB, "refused"],
            [rowA, "refused"],
          ],
          sendingNow: false,
        });
        const stopped = writes.rows().find((row) => row.id === rowB);
        expect(stopped?.status === "refused" && stopped.refusal).toBeInstanceOf(SendStoppedError);
        const posted = calls;
        await act(async () => {
          jest.advanceTimersByTime(120_000);
          await settle();
        });
        expect(calls).toBe(posted);
      } finally {
        turns.unmount();
        composer.unmount();
        createAgentMessage.mockRestore();
        writes.clear();
      }
    });
  });
}

for (const how of ["Stop", "Discard"] as const) {
  test(`each session turn under a compose key with two messages not refused acts on its own message: ${how}`, async () => {
    await onFakeClock(async () => {
      const bodies: string[] = [];
      const refusedCalls = how === "Stop" ? 2 : 1;
      const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
        (sessionID, input, bounds) => {
          bodies.push(input.body);
          if (bodies.length <= refusedCalls) return Promise.reject(verdict);
          bounds.sent?.({
            body: input,
            method: "POST",
            path: `/api/v1/agents/${sessionID}/messages`,
          });
          return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
        }
      );
      const client = signedIn();
      const writes = writesOf(client);
      const name = composeSendKey("draft", "planner-session");
      const atB = replyElsewhere();
      let address: Address = atB;
      const wrapper = ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children);
      const composer = renderHook(
        () =>
          useComposerSend(name, { composeAddress: address, landed: () => {}, refused: () => {} }),
        { wrapper }
      );
      const turns = renderHook(() => useSessionSends("planner-session"), { wrapper });
      const sendAt = async (body: string, replyTo: SentRequest["replyTo"], later: number) => {
        act(() =>
          composer.result.current.send(() => ({
            request: {
              ...agentSend,
              draft: { body, replacement: "" },
              replyTo,
              sendKey: keyMinted(Date.now() + later),
            },
          }))
        );
        await act(settle);
        return composer.result.current.held?.id ?? 0;
      };
      const pastDeadline = () =>
        act(async () => {
          for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
            jest.advanceTimersByTime(500);
            await settle();
          }
        });
      const turnOf = (id: number) => turns.result.current.pending.find((each) => each.id === id);
      try {
        const rowB = await sendAt("B text", atB.replyTo, 0);
        address = { ...atB, replyTo: null };
        composer.rerender();
        const rowA = await sendAt("A text", null, 1);
        if (how === "Stop") {
          act(() => {
            writes.retry(rowB);
          });
          await pastDeadline();
          await sendAt("C text", null, 2);
          await pastDeadline();
          const turnB = turnOf(rowB);
          expect(turnB?.status).toBe("late");
          act(() => {
            if (turnB !== undefined) turns.result.current.stop(turnB);
          });
          await act(settle);
          const stopped = writes.rows().find((row) => row.id === rowB);
          expect(stopped?.status === "refused" && stopped.refusal).toBeInstanceOf(SendStoppedError);
          const posted = bodies.length;
          await act(async () => {
            jest.advanceTimersByTime(120_000);
            await settle();
          });
          expect(bodies.slice(posted)).not.toContain("B text");
        } else {
          await pastDeadline();
          act(() => {
            writes.retry(rowB);
          });
          await act(settle);
          const turnB = turnOf(rowB);
          expect(turnB?.status).toBe("waiting");
          act(() => {
            if (turnB !== undefined) turns.result.current.discard(turnB);
          });
          await act(settle);
          expect(writes.rows().some((row) => row.id === rowB)).toBe(false);
          const posted = bodies.length;
          const turnA = turnOf(rowA);
          act(() => {
            if (turnA !== undefined) turns.result.current.stop(turnA);
          });
          await act(async () => {
            await settle();
            jest.advanceTimersByTime(5_000);
            await settle();
          });
          expect(bodies.slice(posted)).not.toContain("B text");
        }
      } finally {
        turns.unmount();
        composer.unmount();
        createAgentMessage.mockRestore();
        writes.clear();
      }
    });
  });
}
