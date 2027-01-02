import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { Comment, CommentWithTrees } from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import type { AgentCommentRow } from "@legion/contracts/dispatch-api-v2";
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
  type KeptTab,
  keptTab,
  keyMinted,
  pressedLongAgo,
  UnloadTarget,
} from "../../__tests__/kept-sends-harness";
import { lostThenRefused } from "../../__tests__/late-endings";
import { ApiError, api, commentBodyRequest, NetworkError } from "../../api/client";
import { agentCommentsQuery } from "../../api/queries";
import { armHeldControl, pressOfWrite } from "../../components/focus-place";
import { useSending } from "../../hooks/useSending";
import { INBOX_THREAD_SEND } from "../inbox/inbox-row";
import { loadDraftParties } from "../refs/draft-party-reader";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import {
  endedWithoutVerdict,
  FIRST_BACKOFF_MS,
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
} from "../writes/keyed-write";
import { KEPT_SEND_RESUME_MS, type KeptState } from "../writes/write-storage";
import { editBlocks } from "./block-spans";
import {
  composerSend,
  type HeldSend,
  type HeldSendOutcome,
  type HeldSends,
  heldSends,
  stoppable,
} from "./held-sends";
import { agentKey, agentSend, heldOf, request, signedIn, verdict } from "./held-sends-fixture";
import { PendingSendTurn } from "./PendingSendTurn";
import { SendMovedError, type SentRequest, saveCommentEdit } from "./send-request";
import { unsentDraftsOf } from "./unsent-drafts";
import { type SessionSends, useSessionSends } from "./useSessionSends";

beforeAll(async () => {
  await warmMarkdownRenderer();
  await loadDraftParties();
});

const sentPost = {
  body: "Status please",
  deliveries: [],
  id: "message-1",
} as unknown as CommentWithTrees;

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
  const path = "/api/v2/issues/CORE-1/comments";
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

test("a send that lands, with or without its answer, refreshes its session", async () => {
  for (const answer of [
    () => Promise.resolve(sentPost),
    () => Promise.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" })),
  ]) {
    const client = signedIn();
    const invalidate = spyOn(client, "invalidateQueries");
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementationOnce(answer);
    const { held } = heldOf(keptTab(), client);
    const outcomes: string[] = [];
    const stop = held.onOutcome((outcome) => outcomes.push(outcome.kind));
    try {
      held.send(agentKey, agentSend);
      await waitFor(() => expect(held.get(agentKey)).toBeUndefined());
      expect(outcomes).toEqual(["landed"]);
      expect(invalidate).toHaveBeenCalledWith({
        queryKey: agentCommentsQuery("planner-session").queryKey,
      });
    } finally {
      stop();
      createDirectPost.mockRestore();
    }
  }
});

for (const kind of ["comment", "message"] as const) {
  test(`a held ${kind} reply sent from the Inbox refreshes the thread's root read after its composer left`, async () => {
    const client = signedIn();
    const { held } = heldOf(keptTab(), client);
    const answer = Promise.withResolvers<never>();
    const send = spyOn(api, "createComment").mockReturnValue(answer.promise);
    const observer = new QueryObserver(client, {
      queryKey: commentQuery("root").queryKey,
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
  const conversation = agentCommentsQuery("planner-session");
  client.setQueryData(conversation.queryKey, []);
  const reread = Promise.withResolvers<AgentCommentRow[]>();
  const listAgentComments = spyOn(api, "listAgentComments").mockReturnValue(reread.promise);
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue(sentPost);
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
    expect(listAgentComments).toHaveBeenCalledTimes(1);
    expect(read).toBe(false);
    reread.resolve([]);
    await settle();
    expect(read).toBe(true);
  } finally {
    disarm();
    send.remove();
    stop();
    reading();
    createDirectPost.mockRestore();
    listAgentComments.mockRestore();
  }
});

test("a refusal survives a reload with the draft written over it, until it is discarded", async () => {
  const tab = keptTab();
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValueOnce(verdict);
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
    expect(createDirectPost).toHaveBeenCalledTimes(1);
    expect(after.discard(agentKey)).toBe(true);
    expect(tab.kept("send-1")).toBeUndefined();
  } finally {
    createDirectPost.mockRestore();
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
  const createDirectPost = spyOn(api, "createDirectPost").mockReturnValue(
    Promise.withResolvers<CommentWithTrees>().promise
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
    expect(createDirectPost.mock.calls.at(-1)?.[1]).toEqual({
      body: "Status please",
      delivery: "aside",
      reply_to: "message-9",
    });
    expect(createDirectPost.mock.calls.at(-1)?.[2]?.key).toBe("send-9");
  } finally {
    createDirectPost.mockRestore();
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
  const answer = Promise.withResolvers<CommentWithTrees>();
  const createDirectPost = spyOn(api, "createDirectPost").mockReturnValueOnce(answer.promise);
  const { held } = heldOf(keptTab(), signedIn(), unload);
  try {
    expect(unload.asks()).toBe(false);
    held.send(agentKey, agentSend);
    expect(unload.asks()).toBe(true);
    answer.resolve(sentPost);
    await waitFor(() => expect(unload.asks()).toBe(false));
  } finally {
    createDirectPost.mockRestore();
  }
});

test("a send pressed offline is tried, goes late, holds its name, and lands", async () => {
  const online = onlineManager.isOnline();
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
    new NetworkError("/api/v2/agents/planner-session/comments", new TypeError("Failed to fetch"))
  );
  const client = signedIn();
  const { held } = heldOf(keptTab(), client);
  try {
    onlineManager.setOnline(false);
    await onFakeClock(async () => {
      held.send(agentKey, agentSend);
      await settle();
      expect(createDirectPost).toHaveBeenCalledTimes(1);
      expect(client.isMutating({ mutationKey: agentKey })).toBe(1);
      for (let left = SEND_DEADLINE_MS; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.get(agentKey)?.status).toBe("late");
      expect(stoppable(held.get(agentKey))).toBe(true);
      expect(client.isMutating({ mutationKey: agentKey })).toBe(1);

      createDirectPost.mockResolvedValueOnce(sentPost);
      onlineManager.setOnline(true);
      for (let left = 31_000; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.get(agentKey)).toBeUndefined();
      expect(client.isMutating({ mutationKey: agentKey })).toBe(0);
    });
    expect(new Set(createDirectPost.mock.calls.map(([, , bounds]) => bounds?.key)).size).toBe(1);
  } finally {
    onlineManager.setOnline(online);
    createDirectPost.mockRestore();
  }
});

test("a session's sends are one line, shown and acted on from every surface of it", async () => {
  await onFakeClock(async () => {
    const client = signedIn();
    const bodies: string[] = [];
    const first = Promise.withResolvers<CommentWithTrees>();
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      (_session, input) => {
        bodies.push(input.body);
        return input.body === "one"
          ? first.promise
          : Promise.withResolvers<CommentWithTrees>().promise;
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
      expect(createDirectPost.mock.calls.every(([session]) => session === "planner-session")).toBe(
        true
      );
    } finally {
      live.unmount();
      row.unmount();
      rowHold.unmount();
      createDirectPost.mockRestore();
    }
  });
});

test("a late send can be stopped, and its Retry goes under its key", async () => {
  await onFakeClock(async () => {
    const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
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
      const calls = createDirectPost.mock.calls.length;
      jest.advanceTimersByTime(30 * 60_000);
      await settle();
      expect(createDirectPost).toHaveBeenCalledTimes(calls);

      createDirectPost.mockResolvedValue(sentPost);
      retryHeld(held, agentKey);
      await settle();
      expect(createDirectPost).toHaveBeenCalledTimes(calls + 1);
      expect(createDirectPost.mock.calls.at(-1)?.[2].key).toBe(agentSend.sendKey);
      expect(held.get(agentKey)).toBeUndefined();
    } finally {
      createDirectPost.mockRestore();
    }
  });
});

test("a message that may have arrived keeps its doubt when it is sent again unchanged, and an edited one starts without it", async () => {
  await onFakeClock(async () => {
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      lostThenRefused("/api/v2/agents/planner-session/comments")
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
        tries: createDirectPost.mock.calls.length,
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
      createDirectPost.mockRestore();
    }
  });
});

test("a message that may have arrived keeps its doubt through a Retry, a stop and a second Retry under the same key", async () => {
  await onFakeClock(async () => {
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      lostThenRefused("/api/v2/agents/planner-session/comments")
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

      createDirectPost.mockImplementation(down);
      retryHeld(held, agentKey);
      await pastTheDeadline();
      expect(held.stop(agentKey)).toBe(true);
      await settle();
      const second = held.get(agentKey)?.request.sendKey;
      expect(second).not.toBe(agentSend.sendKey);
      expect(doubted()).toBe(true);

      createDirectPost.mockRejectedValue(
        new ApiError(403, { code: "FORBIDDEN", error: "not yours" })
      );
      retryHeld(held, agentKey);
      await settle();
      expect(createDirectPost.mock.calls.at(-1)?.[2].key).toBe(second);
      expect(doubted()).toBe(true);
    } finally {
      createDirectPost.mockRestore();
    }
  });
});

test("a comment that may have been posted says where it may be once it is carried to another issue", async () => {
  await onFakeClock(async () => {
    const createComment = spyOn(api, "createComment").mockImplementation(
      lostThenRefused("/api/v2/issues/CORE-1/comments")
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

function postsAnswered(answer: () => Promise<CommentWithTrees>) {
  const keys: string[] = [];
  const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
    (sessionID, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v2/agents/${sessionID}/comments` });
      keys.push(bounds.key);
      return answer();
    }
  );
  return { createDirectPost, keys };
}

const down = () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));

const unanswered = () => Promise.withResolvers<CommentWithTrees>().promise;

async function pastTheDeadline(): Promise<void> {
  for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
    jest.advanceTimersByTime(500);
    await settle();
  }
}

test("unknown outcome: a message past its deadline says on its turn that it is still sending, and once stopped that Dispatch has not confirmed it", async () => {
  await onFakeClock(async () => {
    const { createDirectPost } = postsAnswered(down);
    const { held } = heldOf();
    const sends = { discard: () => {}, retry: () => {}, stop: () => void held.stop(agentKey) };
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
      createDirectPost.mockRestore();
    }
  });
});

test("unknown outcome: a message a reload interrupted after its request went out is not confirmed, and its Retry keeps its key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    let answer: () => Promise<CommentWithTrees> = unanswered;
    const { createDirectPost, keys } = postsAnswered(() => answer());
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

      answer = () => Promise.resolve(sentPost);
      retryHeld(held, agentKey);
      await settle();
      expect(resumed?.request.sendKey).toBe("send-1");
      expect(keys).toEqual(["send-1", "send-1"]);
      expect(held.get(agentKey)).toBeUndefined();
    } finally {
      createDirectPost.mockRestore();
      tab.close();
    }
  });
});

test("a comment an earlier build sent to an older address is retried under its key as it went out and as it goes now, and goes to a new destination under a new key", async () => {
  const name: MutationKey = ["conversation-composer", "CORE-1"];
  const retried = async (movedTo?: string) => {
    const tab = keptTab();
    const createComment = spyOn(api, "createComment").mockImplementation((key, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v1/issues/${key}/comments` });
      return Promise.withResolvers<CommentWithTrees>().promise;
    });
    try {
      heldOf(tab).held.send(name, request);
      await settle();
    } finally {
      createComment.mockRestore();
    }
    pressedLongAgo(tab, "send-0");
    const send = spyOn(api, "send").mockResolvedValue({});
    try {
      const { held, writes } = heldOf(tab);
      writes.resume("alice");
      await settle();
      const resumed = held.get(name);
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendStoppedError);
      expect(send).not.toHaveBeenCalled();
      if (movedTo !== undefined) {
        held.carry(name, request, {
          owner: { issueKey: movedTo, kind: "issue" },
          replyTo: null,
        });
      }
      retryHeld(held, name);
      await settle();
      expect(held.get(name)).toBeUndefined();
      expect(send).toHaveBeenCalledTimes(1);
      const [wire, bounds] = send.mock.calls[0] ?? [];
      return { key: bounds?.key, wire };
    } finally {
      send.mockRestore();
      tab.close();
    }
  };

  await onFakeClock(async () => {
    expect(await retried()).toEqual({
      key: "send-0",
      wire: {
        body: { body: "Held" },
        method: "POST",
        path: "/api/v2/issues/CORE-1/comments",
        sentAs: {
          key: "send-0",
          request: {
            body: { body: "Held" },
            method: "POST",
            path: "/api/v1/issues/CORE-1/comments",
          },
        },
      },
    });
    const moved = await retried("CORE-2");
    expect(moved.wire).toMatchObject({ body: { body: "Held" }, method: "POST" });
    expect(moved.wire?.path).toBe("/api/v2/issues/CORE-2/comments");
    expect(moved.key).not.toBe("send-0");
  });
});

test("a base tab's message whose route has ended is not sent again, and its text stands in its box as one that may have been delivered", async () => {
  const send = spyOn(api, "send").mockRejectedValue(
    new ApiError(410, { code: "API_V1_ENDED", error: "ended" }, undefined, undefined, true)
  );
  const tab = keptTab();
  try {
    await onFakeClock(async () => {
      keptByBaseTab(tab, agentSend, agentKey, {
        carried: "POST",
        request: { body: BASE_MESSAGE_BODY, method: "POST", path: BASE_MESSAGE_PATH },
      });
      const { held, writes } = heldOf(tab);
      writes.resume("alice");
      await settle();
      expect(send.mock.calls.map(([{ path }]) => path)).toEqual([BASE_MESSAGE_PATH]);
      const kept = held.get(agentKey);
      expect(kept?.draft.draft.body).toBe("Status please");
      expect(kept?.status === "refused" && endedWithoutVerdict(kept.refusal)).toBe(true);
    });
  } finally {
    send.mockRestore();
    tab.close();
  }
});

test("nothing went out: a message a reload interrupted while it waited its turn says it was not sent", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const { createDirectPost, keys } = postsAnswered(unanswered);
    const waitingKey: MutationKey = ["agent-live", "planner-session"];
    const waiting: SentRequest = {
      ...agentSend,
      draft: { body: "And then this", replacement: "" },
      sendKey: "send-waiting",
    };
    const sends = { discard: () => {}, retry: () => {}, stop: () => {} };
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
      createDirectPost.mockRestore();
      tab.close();
    }
  });
});

test("a send held for a sign-out in another tab says so, and goes on once released", async () => {
  await onFakeClock(async () => {
    const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
      new NetworkError("/api/v2/agents/planner-session/comments", new TypeError("Failed to fetch"))
    );
    const { held, writes } = heldOf();
    const sends = { discard: () => {}, retry: () => {}, stop: () => {} };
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
      const calls = createDirectPost.mock.calls.length;
      jest.advanceTimersByTime(10_000);
      await settle();
      expect(createDirectPost).toHaveBeenCalledTimes(calls);

      writes.release("alice");
      await settle();
      const going = held.get(agentKey);
      expect(going?.signingOutElsewhere).toBe(false);
      expect(createDirectPost.mock.calls.length).toBeGreaterThan(calls);
      const again = heldTurn(going as HeldSend, sends);
      expect(again.getByRole("status").textContent).toBe("Sending…");
      again.unmount();
    } finally {
      createDirectPost.mockRestore();
    }
  });
});

test("a send whose key has run out says so on its turn, with Retry and Discard", async () => {
  await onFakeClock(async () => {
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v2/agents/${sessionID}/comments`,
        });
        return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      }
    );
    const { held } = heldOf();
    const sends = { discard: () => {}, retry: () => {}, stop: () => {} };
    try {
      held.send(agentKey, {
        ...agentSend,
        sendKey: keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS),
      });
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await settle();
      expect(held.get(agentKey)?.status).toBe("refused");
      expect(createDirectPost).toHaveBeenCalledTimes(1);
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
      createDirectPost.mockRestore();
    }
  });
});

test("a send re-pressed under its key sends nothing under it after a reload", async () => {
  const waitingOutTheKey = async (reload: boolean) => {
    const tab = keptTab();
    const ahead = Promise.withResolvers<CommentWithTrees>();
    const keys: string[] = [];
    const sendKey = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 2 * SEND_DEADLINE_MS);
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v2/agents/${sessionID}/comments`,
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
      else ahead.resolve(sentPost);
      await settle();
      const refused = page.held.get(agentKey);
      retryHeld(page.held, agentKey);
      await settle();
      ahead.resolve(sentPost);
      await settle();
      return { kept, refused, sentAfterTheWait: sentUnderIt() - beforeTheWait };
    } finally {
      createDirectPost.mockRestore();
      tab.close();
    }
  };

  await onFakeClock(async () => {
    for (const reload of [false, true]) {
      const { kept, refused, sentAfterTheWait } = await waitingOutTheKey(reload);
      expect(sentAfterTheWait).toBe(0);
      expect(refused?.status === "refused" && refused.refusal).toBeInstanceOf(SendExpiredError);
      expect(kept).toMatchObject({ carried: "POST", request: null, sent: false });
    }
  });
});

function keptByBaseTab(
  tab: KeptTab,
  sent: SentRequest,
  mutationKey: MutationKey,
  {
    carried,
    longAgo = false,
    request = null,
    state = { status: "sending" },
  }: {
    readonly carried: "POST" | null;
    readonly longAgo?: boolean;
    readonly request?: { body: unknown; method: "POST"; path: string } | null;
    readonly state?: KeptState;
  }
): void {
  const { anchor: _anchor, edit: _edit, ...rest } = sent;
  tab.storage.setItem(
    `dispatch.write:${sent.sendKey}`,
    JSON.stringify({
      carried,
      detail: {
        draft: { ask: sent.ask, draft: sent.draft },
        mutationKey,
        request: { ...rest, asWritten: true, edit: null },
      },
      key: sent.sendKey,
      keyed: true,
      kind: "composer",
      label: "Message",
      login: "alice",
      made: "delivered",
      presentation: "composer",
      pressedAt: longAgo ? Date.now() - KEPT_SEND_RESUME_MS - 1 : Date.now(),
      request,
      sent: request !== null && carried !== null,
      state,
      target: sent.owner.kind === "session" ? `session:${sent.owner.sessionId}` : null,
      version: 1,
    })
  );
}

function requestsSent() {
  const sent: { body: unknown; key: string; path: string }[] = [];
  const send = spyOn(api, "send").mockImplementation((request, bounds) => {
    bounds.sent?.(request);
    sent.push({ body: request.body, key: bounds.key, path: request.path });
    return Promise.withResolvers<never>().promise;
  });
  return { send, sent };
}

const BASE_MESSAGE_PATH = "/api/v1/agents/planner-session/messages";
const BASE_MESSAGE_BODY = { body: "Status please", delivery: "steer" };

test("a base tab's kept message whose key carried a request resumes on its message route as it went out, and one whose key carried nothing goes on the direct-post route", async () => {
  const { send, sent } = requestsSent();
  const went = keptTab();
  const waited = keptTab();
  try {
    keptByBaseTab(went, agentSend, agentKey, {
      carried: "POST",
      request: { body: BASE_MESSAGE_BODY, method: "POST", path: BASE_MESSAGE_PATH },
    });
    heldOf(went).writes.resume("alice");
    await settle();
    expect(sent).toEqual([{ body: BASE_MESSAGE_BODY, key: "send-1", path: BASE_MESSAGE_PATH }]);

    sent.length = 0;
    keptByBaseTab(waited, agentSend, agentKey, {
      carried: null,
      request: { body: BASE_MESSAGE_BODY, method: "POST", path: BASE_MESSAGE_PATH },
      state: { status: "queued" },
    });
    heldOf(waited).writes.resume("alice");
    await settle();
    expect(sent).toEqual([
      {
        body: { body: "Status please", delivery: "steer" },
        key: "send-1",
        path: "/api/v2/agents/planner-session/comments",
      },
    ]);
  } finally {
    send.mockRestore();
    went.close();
    waited.close();
  }
});

test("a base tab's Retry kept with nothing sent under a key that carried a message goes on the message route rebuilt from its record", async () => {
  const { send, sent } = requestsSent();
  const tab = keptTab();
  try {
    keptByBaseTab(tab, agentSend, agentKey, { carried: "POST", state: { status: "queued" } });
    heldOf(tab).writes.resume("alice");
    await settle();
    expect(sent).toEqual([{ body: BASE_MESSAGE_BODY, key: "send-1", path: BASE_MESSAGE_PATH }]);
  } finally {
    send.mockRestore();
    tab.close();
  }
});

test("a base tab's message kept past the resume window comes back not confirmed, and its Retry goes on its message route under its key", async () => {
  const { send, sent } = requestsSent();
  const tab = keptTab();
  try {
    keptByBaseTab(tab, agentSend, agentKey, {
      carried: "POST",
      longAgo: true,
      request: { body: BASE_MESSAGE_BODY, method: "POST", path: BASE_MESSAGE_PATH },
    });
    const { held, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    const resumed = held.get(agentKey);
    expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendStoppedError);
    expect(sent).toEqual([]);

    retryHeld(held, agentKey);
    await settle();
    expect(sent).toEqual([{ body: BASE_MESSAGE_BODY, key: "send-1", path: BASE_MESSAGE_PATH }]);
  } finally {
    send.mockRestore();
    tab.close();
  }
});

test("a base tab's message that first went out as a direct post goes on the direct-post route again on Retry", async () => {
  const { send, sent } = requestsSent();
  const tab = keptTab();
  const direct = {
    body: BASE_MESSAGE_BODY,
    key: "send-1",
    path: "/api/v2/agents/planner-session/comments",
  };
  try {
    keptByBaseTab(tab, agentSend, agentKey, {
      carried: null,
      request: { body: BASE_MESSAGE_BODY, method: "POST", path: BASE_MESSAGE_PATH },
      state: { status: "queued" },
    });
    heldOf(tab).writes.resume("alice");
    await settle();
    expect(sent).toEqual([direct]);

    pressedLongAgo(tab, "send-1");
    const { held, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    retryHeld(held, agentKey);
    await settle();
    expect(sent).toEqual([direct, direct]);
  } finally {
    send.mockRestore();
    tab.close();
  }
});

test("a base tab's kept message reply goes on the message route where its key carried one, and else as a comment reply that mentions the thread's target", async () => {
  const reply: SentRequest = {
    ...request,
    draft: { body: "/aside Is it in?", replacement: "" },
    replyTo: {
      actor: { id: "planner-session", kind: "session", origin: { session_title: "Planner" } },
      excerpt: "Shipped.",
      id: "message-9",
      parentKind: "message",
      thread: { delivery: "btw", target: "session:planner-session" },
    },
    sendKey: "send-reply",
  };
  const name: MutationKey = ["conversation-composer", "CORE-1"];
  const { send, sent } = requestsSent();
  const carried = keptTab();
  const unsent = keptTab();
  try {
    keptByBaseTab(carried, reply, name, { carried: "POST", state: { status: "queued" } });
    heldOf(carried).writes.resume("alice");
    await settle();
    expect(sent).toEqual([
      {
        body: {
          body: "Is it in?",
          delivery: "aside",
          in_reply_to: "message-9",
          target: "session:planner-session",
        },
        key: "send-reply",
        path: "/api/v1/issues/CORE-1/messages",
      },
    ]);

    sent.length = 0;
    keptByBaseTab(unsent, reply, name, { carried: null, state: { status: "queued" } });
    heldOf(unsent).writes.resume("alice");
    await settle();
    expect(sent).toEqual([
      {
        body: {
          body: "Is it in?",
          delivery: "aside",
          mentions: [{ target: "session:planner-session" }],
          reply_to: "message-9",
        },
        key: "send-reply",
        path: "/api/v2/issues/CORE-1/comments",
      },
    ]);
  } finally {
    send.mockRestore();
    carried.close();
    unsent.close();
  }
});

test("this build's direct post kept past the resume window retries on the direct-post route under its key", async () => {
  const { send, sent } = requestsSent();
  const tab = keptTab();
  try {
    heldOf(tab).held.send(agentKey, agentSend);
    await settle();
    expect(tab.kept("send-1")).toMatchObject({ carried: "POST", sent: true });
    pressedLongAgo(tab, "send-1");

    const { held, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    retryHeld(held, agentKey);
    await settle();
    const direct = "/api/v2/agents/planner-session/comments";
    expect(sent.map(({ key, path }) => ({ key, path }))).toEqual([
      { key: "send-1", path: direct },
      { key: "send-1", path: direct },
    ]);
  } finally {
    send.mockRestore();
    tab.close();
  }
});

test("this build's reply into an agent thread kept past the resume window retries with the thread's mention under its key", async () => {
  const reply: SentRequest = {
    ...request,
    draft: { body: "/btw Is it in?", replacement: "" },
    replyTo: {
      actor: { id: "planner-session", kind: "session", origin: { session_title: "Planner" } },
      excerpt: "Shipped.",
      id: "comment-9",
      parentKind: "comment",
      thread: { delivery: "steer", target: "session:planner-session" },
    },
    sendKey: "send-thread",
  };
  const name: MutationKey = ["conversation-composer", "CORE-1"];
  const { send, sent } = requestsSent();
  const tab = keptTab();
  try {
    heldOf(tab).held.send(name, reply);
    await settle();
    expect(tab.kept("send-thread")).toMatchObject({ carried: "POST", sent: true });
    pressedLongAgo(tab, "send-thread");

    const { held, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    retryHeld(held, name);
    await settle();
    const comment = {
      body: {
        body: "Is it in?",
        delivery: "btw",
        mentions: [{ target: "session:planner-session" }],
        reply_to: "comment-9",
      },
      key: "send-thread",
      path: "/api/v2/issues/CORE-1/comments",
    };
    expect(sent).toEqual([comment, comment]);
  } finally {
    send.mockRestore();
    tab.close();
  }
});
