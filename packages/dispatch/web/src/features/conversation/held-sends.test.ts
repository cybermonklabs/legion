import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import {
  DELIVERY_CAPABILITIES,
  IDEMPOTENCY_KEY_TTL_MS,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import {
  type MutationKey,
  onlineManager,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { mockFirstScreen } from "../../__tests__/first-screen-timing";
import {
  type KeptTab,
  keptTab,
  keyMinted,
  pressedLongAgo,
  UnloadTarget,
} from "../../__tests__/kept-sends-harness";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { ApiError, api, commentBodyRequest, createApiClient, NetworkError } from "../../api/client";
import { agentMessagesQuery } from "../../api/queries";
import type { Comment, Message } from "../../api/types";
import { useSending } from "../../hooks/useSending";
import { identifyBrowserUser, startBrowserVisit } from "../../lib/browser-timings";
import type { rumMark } from "../../lib/rum";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  FIRST_BACKOFF_MS,
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
} from "../writes/keyed-write";
import { shape } from "../writes/tab-storage";
import { KEPT_SEND_RESUME_MS, type KeptRefusal, type KeptState } from "../writes/write-storage";
import type { Writes } from "../writes/write-store";
import { editBlocks } from "./block-spans";
import {
  type HeldSend,
  type HeldSendOutcome,
  type HeldSends,
  heldSends,
  keptAnchor,
  keptAsk,
  keptDraft,
  keptKind,
  keptOwner,
  keptReplyTo,
  keptSeeds,
  keptStatement,
  stoppable,
} from "./held-sends";
import { agentKey, agentSend, heldOf, request, signedIn, verdict } from "./held-sends-fixture";
import { PendingSendTurn } from "./PendingSendTurn";
import {
  KeptEditNotHeldError,
  KeptEditUncheckedError,
  type SentEdit,
  type SentRequest,
  saveCommentEdit,
} from "./send-request";
import { type SessionSends, useSessionSends } from "./useSessionSends";

beforeAll(async () => {
  await warmMarkdownRenderer();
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

test("a refusal survives a reload with the draft written over it, until it is discarded", async () => {
  const tab = keptTab();
  const refused = new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValueOnce(refused);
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
      code: "KEY_REUSED",
      status: 422,
    });
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
    expect(after.discard(agentKey)).toBe(true);
    expect(tab.kept("send-1")).toBeUndefined();
  } finally {
    createAgentMessage.mockRestore();
    tab.close();
  }
});

test("a keep of the draft a refused send holds already writes nothing, and a changed one writes it", async () => {
  const tab = keptTab();
  const createAsk = spyOn(api, "createAsk").mockRejectedValue(verdict);
  const asked: SentRequest = {
    ...request,
    ask: {
      multiple: true,
      options: [{ description: "Before the cut", label: "Ship it" }, { label: "Hold it" }],
      urgency: "high",
    },
    draft: { body: "Ship the relay?", replacement: "" },
    kind: "ask",
    sendKey: "send-ask",
  };
  const name: MutationKey = ["conversation-composer", "CORE-1"];
  const changed = { ask: asked.ask, draft: { body: "Ship the relay today?", replacement: "" } };
  const told = jest.fn();
  const store = heldOf(tab).held;
  const stop = store.subscribe(told);
  try {
    store.send(name, asked);
    await waitFor(() => expect(store.get(name)?.status).toBe("refused"));
    const refused = store.get(name);
    told.mockClear();
    store.keep(name, {
      ask: { ...asked.ask, options: asked.ask.options.map((option) => ({ ...option })) },
      draft: { ...asked.draft },
    });
    expect(told).not.toHaveBeenCalled();
    expect(store.get(name)).toBe(refused);

    store.keep(name, changed);
    expect(told).toHaveBeenCalledTimes(1);
    expect(store.get(name)).toMatchObject({ draft: changed, status: "refused" });
    const kept = tab.kept("send-ask") as { detail: { draft: object } };
    expect(kept.detail.draft).toEqual(changed);
  } finally {
    stop();
    createAsk.mockRestore();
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

test("a comment edit retried after a reload sends the request its first save sent", async () => {
  const tab = keptTab();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  try {
    heldOf(tab).held.send(editKey, editSend);
    await settle();
    expect(saveCommentBody.mock.calls).toEqual([[editPut, keyedAttempt]]);
    pressedLongAgo(tab, "send-edit");

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    retryHeld(after, editKey);
    await settle();
    expect(saveCommentBody.mock.calls).toEqual([
      [editPut, keyedAttempt],
      [editPut, keyedAttempt],
    ]);
  } finally {
    saveCommentBody.mockRestore();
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

test("a comment edit's save that does not trim its body sends its text as written", async () => {
  const tab = keptTab();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const code = "\n    code\n1) b  \n";
  const edit: SentEdit = {
    base: "Alpha",
    blocks: undefined,
    id: "comment-1",
    ifMatch: READ_ETAG,
    save: saveCommentEdit,
  };
  try {
    heldOf(tab).held.send(editKey, { ...editSend, draft: { body: code, replacement: "" }, edit });
    await settle();
    expect(saveCommentBody.mock.calls).toEqual([
      [commentBodyRequest("comment-1", { body: code }, READ_ETAG), keyedAttempt],
    ]);
  } finally {
    saveCommentBody.mockRestore();
    tab.close();
  }
});

const WRITTEN = "  \nAlpha\n\nBeta \n\n";

function writtenSend(
  sendKey: string,
  blocks: { from: number; id: string }[] | undefined
): SentRequest {
  const edit: SentEdit = {
    base: "Alpha",
    blocks,
    id: "comment-1",
    ifMatch: READ_ETAG,
    save: saveCommentEdit,
  };
  return { ...editSend, draft: { body: WRITTEN, replacement: "" }, edit, sendKey };
}

function keptByTheBuildBefore(tab: KeptTab, key: string): void {
  const kept = tab.kept(key) as { detail: { request: Record<string, unknown> } };
  const { asWritten: _mark, ...request } = kept.detail.request;
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...kept, detail: { ...kept.detail, request } })
  );
}

function markOf(tab: KeptTab, key: string): unknown {
  const kept = tab.kept(key) as { detail: { request: { asWritten?: unknown } } };
  return kept.detail.request.asWritten;
}

test("a reload makes a save the build before kept again trimmed with the ids it kept, and one kept marked as written as written", async () => {
  const tab = keptTab();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const sends = {
    "send-before": writtenSend("send-before", [
      { from: 0, id: "b1" },
      { from: 7, id: "b2" },
    ]),
    "send-this": writtenSend("send-this", [
      { from: 3, id: "b1" },
      { from: 10, id: "b2" },
    ]),
  };
  try {
    const pressed = heldOf(tab).held;
    for (const [sendKey, sent] of Object.entries(sends)) {
      pressed.send(["comment-composer", sendKey], sent);
    }
    await settle();
    keptByTheBuildBefore(tab, "send-before");
    saveCommentBody.mockReset();
    saveCommentBody.mockRejectedValue(new ApiError(422, { code: "INVALID", error: "no" }));
    heldOf(tab).writes.resume("alice");
    await settle();
    expect({
      marks: { "send-before": markOf(tab, "send-before"), "send-this": markOf(tab, "send-this") },
      saves: saveCommentBody.mock.calls.map(([made]) => made),
    }).toEqual({
      marks: { "send-before": undefined, "send-this": true },
      saves: [
        commentBodyRequest(
          "comment-1",
          { blocks: [...(sends["send-before"].edit?.blocks ?? [])], body: WRITTEN.trim() },
          READ_ETAG
        ),
        commentBodyRequest(
          "comment-1",
          { blocks: [...(sends["send-this"].edit?.blocks ?? [])], body: WRITTEN },
          READ_ETAG
        ),
      ],
    });
  } finally {
    saveCommentBody.mockRestore();
    tab.close();
  }
});

test("a 409 on a save the build before kept reads the trimmed text it saved as that save, and on one kept marked as written as another's", async () => {
  const tab = keptTab();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead(WRITTEN.trim()));
  try {
    const pressed = heldOf(tab).held;
    for (const sendKey of ["send-before", "send-this"]) {
      pressed.send(["comment-composer", sendKey], writtenSend(sendKey, undefined));
    }
    await settle();
    keptByTheBuildBefore(tab, "send-before");
    saveCommentBody.mockRejectedValue(
      new ApiError(409, { code: "PRECONDITION_FAILED", error: "the comment changed" })
    );
    const page = heldOf(tab);
    const outcomes: Record<string, string> = {};
    const stop = page.held.onOutcome((outcome) => {
      outcomes[outcome.send.request.sendKey] = outcome.kind;
    });
    page.writes.resume("alice");
    await settle();
    stop();
    expect(outcomes).toEqual({ "send-before": "landed", "send-this": "refused" });
  } finally {
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
    tab.close();
  }
});

test("a Retry of a refused ask the build before kept sends its question trimmed, and of one this build kept as written", async () => {
  const tab = keptTab();
  const createAsk = spyOn(api, "createAsk")
    .mockRejectedValueOnce(new ApiError(422, { code: "INVALID", error: "no" }))
    .mockRejectedValueOnce(new ApiError(422, { code: "INVALID", error: "no" }))
    .mockReturnValue(Promise.withResolvers<never>().promise);
  const question = "  Which way?\n";
  const nameOf = (sendKey: string): MutationKey => ["comment-composer", sendKey];
  try {
    const pressed = heldOf(tab).held;
    for (const sendKey of ["ask-before", "ask-this"]) {
      pressed.send(nameOf(sendKey), {
        ...request,
        draft: { body: question, replacement: "" },
        kind: "ask",
        sendKey,
      });
    }
    await settle();
    keptByTheBuildBefore(tab, "ask-before");
    const page = heldOf(tab);
    page.writes.resume("alice");
    await settle();
    for (const sendKey of ["ask-before", "ask-this"]) retryHeld(page.held, nameOf(sendKey));
    await settle();
    expect(createAsk.mock.calls.slice(2).map(([, input]) => input.question)).toEqual([
      question.trim(),
      question,
    ]);
  } finally {
    createAsk.mockRestore();
    tab.close();
  }
});

const editTheBuildBeforeReads = shape.either(
  shape.string,
  shape.record({
    base: shape.optional(shape.string),
    carried: shape.optional(
      shape.record({
        base_revision: shape.number,
        blocks: shape.array(shape.record({ from: shape.number, id: shape.string })),
      })
    ),
    id: shape.string,
  })
);

test("a kept save of an edit is held to its If-Match under a name the build before's editor never takes up, and a reload makes it again as it went out", async () => {
  const tab = keptTab();
  const wires: Record<string, string[]> = {};
  const send = spyOn(api, "send").mockImplementation((request, bounds) => {
    bounds.sent?.(request);
    const { body, ifMatch, method, path } = request;
    wires[bounds.key] ??= [];
    wires[bounds.key].push(`${method} ${path} ${ifMatch} ${JSON.stringify(body)}`);
    return Promise.withResolvers<never>().promise;
  });
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Alpha"));
  const { edit: withIds } = editSend;
  if (withIds === undefined) throw new Error("expected the edit editSend saves");
  const edits: Record<string, SentEdit> = {
    "send-ids": withIds,
    "send-unindexed": { ...withIds, blocks: undefined },
  };
  const unindexedPut = commentBodyRequest("comment-1", { body: editBody }, READ_ETAG);
  const nameOf = (sendKey: string): MutationKey => ["comment-composer", sendKey];
  try {
    const before = heldOf(tab).held;
    for (const [sendKey, edit] of Object.entries(edits)) {
      before.send(nameOf(sendKey), { ...editSend, edit, sendKey });
    }
    await settle();
    const kept: Record<string, unknown> = {};
    for (const sendKey of Object.keys(edits)) {
      const record = tab.kept(sendKey) as {
        detail: {
          mutationKey: readonly unknown[];
          request: { edit: unknown; editSave?: unknown };
        };
        request: unknown;
      };
      const { mutationKey, request: sent } = record.detail;
      kept[sendKey] = {
        edit: sent.edit,
        editSave: sent.editSave,
        foundByTheBuildBefore: nameOf(sendKey).every((part, at) => mutationKey[at] === part),
        readable: editTheBuildBeforeReads(sent.edit),
        request: record.request,
      };
    }

    const after = heldOf(tab);
    after.writes.resume("alice");
    await settle();
    const restored: Record<string, unknown> = {};
    const resent: Record<string, unknown> = {};
    for (const sendKey of Object.keys(edits)) {
      const edit = after.held.get(nameOf(sendKey))?.request.edit;
      restored[sendKey] = {
        blocks: edit?.blocks,
        ifMatch: edit?.ifMatch,
        olderBuild: edit?.olderBuild,
      };
      const [first, again, ...more] = wires[sendKey] ?? [];
      resent[sendKey] =
        first !== undefined && again === first && more.length === 0 ? first : wires[sendKey];
    }
    const put = `PUT /api/v2/comments/comment-1/body ${READ_ETAG}`;
    expect({ checks: getCommentBody.mock.calls.length, kept, resent, restored }).toEqual({
      checks: 0,
      kept: {
        "send-ids": {
          edit: { base: "Alpha", id: "comment-1" },
          editSave: { blocks: withIds.blocks, ifMatch: READ_ETAG },
          foundByTheBuildBefore: false,
          readable: true,
          request: editPut,
        },
        "send-unindexed": {
          edit: { base: "Alpha", id: "comment-1" },
          editSave: { ifMatch: READ_ETAG },
          foundByTheBuildBefore: false,
          readable: true,
          request: unindexedPut,
        },
      },
      resent: {
        "send-ids": `${put} ${JSON.stringify(editPut.body)}`,
        "send-unindexed": `${put} ${JSON.stringify(unindexedPut.body)}`,
      },
      restored: {
        "send-ids": { blocks: withIds.blocks, ifMatch: READ_ETAG, olderBuild: undefined },
        "send-unindexed": { blocks: undefined, ifMatch: READ_ETAG, olderBuild: undefined },
      },
    });
  } finally {
    getCommentBody.mockRestore();
    send.mockRestore();
    tab.close();
  }
});

const bodyRead = (body: string) => ({
  answer: { blocks: [], body, id: "comment-1", indexed: false },
  etag: '"4"',
});

interface TakenUp {
  readonly close: () => void;
  readonly held: HeldSends;
  readonly outcomes: readonly HeldSendOutcome[];
  readonly tab: KeptTab;
}

function leftByOlderPage(): readonly (readonly [string, KeptState, number])[] {
  return [
    ["out", { status: "sending" }, Date.now()],
    ["stopped", { refusal: { kind: "stopped" }, status: "refused" }, Date.now()],
    ["out, pressed long ago", { status: "sending" }, Date.now() - KEPT_SEND_RESUME_MS - 1],
  ];
}

async function olderPageTab(
  state: KeptState,
  pressedAt = Date.now(),
  edit: unknown = { base: "Alpha", id: "comment-1" },
  visible = editBody
): Promise<KeptTab> {
  const tab = keptTab();
  const older = heldOf(tab);
  older.held.send(editKey, editSend);
  await settle();
  const kept = tab.kept("send-edit") as {
    detail: {
      draft: { draft: Record<string, unknown> };
      mutationKey: readonly unknown[];
      request: Record<string, unknown>;
    };
  };
  older.writes.clear();
  const { editSave: _save, ...request } = kept.detail.request;
  tab.storage.setItem(
    "dispatch.write:send-edit",
    JSON.stringify({
      ...kept,
      carried: "PATCH",
      detail: {
        ...kept.detail,
        draft: { ...kept.detail.draft, draft: { ...kept.detail.draft.draft, body: visible } },
        mutationKey: kept.detail.mutationKey.slice(1),
        request: { ...request, edit },
      },
      keyed: true,
      presentation: "composer",
      pressedAt,
      request: { body: { body: editBody }, method: "PATCH", path: "/api/v1/comments/comment-1" },
      sent: true,
      state,
    })
  );
  return tab;
}

async function takenUpAsOlderPage(state: KeptState, pressedAt = Date.now()): Promise<TakenUp> {
  return takenUpIn(await olderPageTab(state, pressedAt));
}

async function takenUpIn(tab: KeptTab): Promise<TakenUp> {
  const page = heldOf(tab);
  const outcomes: HeldSendOutcome[] = [];
  const stopHearing = page.held.onOutcome((outcome) => outcomes.push(outcome));
  page.writes.resume("alice");
  await settle();
  return {
    close: () => {
      stopHearing();
      tab.close();
    },
    held: page.held,
    outcomes,
    tab,
  };
}

function keptEdits(tab: KeptTab): unknown[] {
  const edits: unknown[] = [];
  for (let index = 0; index < tab.storage.length; index++) {
    const name = tab.storage.key(index);
    if (name?.startsWith("dispatch.write:") !== true) continue;
    const kept = tab.kept(name.slice("dispatch.write:".length)) as {
      detail: { request: { edit: unknown } };
    };
    edits.push(kept.detail.request.edit);
  }
  return edits;
}

const methodTheBuildBeforeReads = shape.oneOf("DELETE", "PATCH", "POST", "PUT");
const wireTheBuildBeforeReads = {
  messageSource: shape.optional(shape.oneOf(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)),
  method: methodTheBuildBeforeReads,
  path: shape.string,
};
const entryTheBuildBeforeReads = shape.record({
  carried: shape.optional(shape.nullable(methodTheBuildBeforeReads)),
  detail: shape.unknown,
  issue: shape.optional(shape.nullable(shape.string)),
  key: shape.string,
  keyed: shape.optional(shape.boolean),
  kind: shape.string,
  label: shape.string,
  login: shape.string,
  presentation: shape.oneOf("composer", "indicator", "quiet"),
  pressedAt: shape.number,
  request: shape.nullable(
    shape.either(
      shape.record({
        ...wireTheBuildBeforeReads,
        form: shape.array(
          shape.either(
            shape.record({ name: shape.string, value: shape.string }),
            shape.record({ file: shape.oneOf(true), name: shape.string })
          )
        ),
      }),
      shape.record({ ...wireTheBuildBeforeReads, body: shape.unknown })
    )
  ),
  sent: shape.boolean,
  state: shape.either(
    shape.record({ status: shape.oneOf("queued", "sending") }),
    shape.record({ status: shape.oneOf("late"), stopping: shape.boolean }),
    shape.record({
      refusal: shape.either(
        shape.record({ kind: shape.oneOf("interrupted", "stopped") }),
        shape.record({
          code: shape.nullable(shape.string),
          kind: shape.oneOf("api"),
          message: shape.string,
          status: shape.number,
        }),
        shape.record({ kind: shape.oneOf("error"), message: shape.string })
      ),
      status: shape.oneOf("refused"),
    })
  ),
  target: shape.nullable(shape.string),
  version: shape.oneOf(1),
});
const deliveryTheBuildBeforeReads = shape.oneOf(...DELIVERY_CAPABILITIES);
const requestTheBuildBeforeReads = shape.record({
  anchor: shape.optional(keptAnchor),
  ask: keptAsk,
  draft: keptDraft,
  edit: shape.nullable(editTheBuildBeforeReads),
  kind: keptKind,
  messageSource: shape.optional(shape.oneOf(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)),
  owner: keptOwner,
  pickedDelivery: shape.optional(deliveryTheBuildBeforeReads),
  plainDelivery: deliveryTheBuildBeforeReads,
  replyTo: shape.nullable(keptReplyTo),
  seeds: shape.optional(keptSeeds),
  sendKey: shape.string,
  statement: shape.optional(keptStatement),
});
const composerSendTheBuildBeforeReads = shape.record({
  draft: shape.record({ ask: keptAsk, draft: keptDraft }),
  mutationKey: shape.array(shape.string),
  request: requestTheBuildBeforeReads,
  rowKey: shape.optional(shape.string),
  stoppedSend: shape.optional(requestTheBuildBeforeReads),
});

function bodySaves(answer: () => Promise<never> = () => Promise.withResolvers<never>().promise) {
  return spyOn(api, "send").mockImplementation((request, bounds) => {
    bounds.sent?.(request);
    return answer();
  });
}

test("a kept save of an edit is kept as a write the build before lists in its Pending changes, in a record every shape of that build reads, and stays its editor's here", async () => {
  const tab = keptTab();
  const send = bodySaves();
  try {
    const page = heldOf(tab);
    page.held.send(editKey, editSend);
    await settle();
    const record = tab.kept("send-edit") as { readonly detail: unknown } & Record<string, unknown>;
    const pressed = page.writes.rows().map((row) => row.presentation);
    const reloaded = heldOf(tab);
    reloaded.writes.resume("alice");
    await settle();
    const ask = { multiple: false, options: [], urgency: "med" };
    const draft = { body: editBody, replacement: "" };
    const blocks = [
      { from: 0, id: "b1" },
      { from: 7, id: "b2" },
    ];
    expect({
      readByTheBuildBefore: {
        entry: entryTheBuildBeforeReads(record),
        record: composerSendTheBuildBeforeReads(record.detail),
      },
      record,
      saves: send.mock.calls.map(([made]) => made),
      shownHere: {
        pressed,
        reloaded: reloaded.writes.rows().map((row) => row.presentation),
      },
      takenUp: reloaded.held.get(editKey)?.request.edit,
    }).toEqual({
      readByTheBuildBefore: { entry: true, record: true },
      record: {
        carried: "PUT",
        detail: {
          draft: { ask, draft },
          mutationKey: ["comment-body-save", "comment-composer", "comment-1"],
          request: {
            asWritten: true,
            ask,
            draft,
            edit: { base: "Alpha", id: "comment-1" },
            editSave: { blocks, ifMatch: READ_ETAG },
            kind: "comment",
            owner: { issueKey: "CORE-1", kind: "issue" },
            plainDelivery: "steer",
            replyTo: null,
            sendKey: "send-edit",
          },
        },
        issue: "CORE-1",
        key: "send-edit",
        keyed: false,
        kind: "composer",
        label: "Comment",
        login: "alice",
        made: "posted",
        presentation: "indicator",
        pressedAt: expect.any(Number),
        request: {
          body: { blocks, body: editBody },
          ifMatch: READ_ETAG,
          method: "PUT",
          path: "/api/v2/comments/comment-1/body",
        },
        sent: true,
        state: { status: "sending" },
        target: null,
        version: 1,
      },
      saves: [editPut, editPut],
      shownHere: { pressed: ["composer"], reloaded: ["composer"] },
      takenUp: editSend.edit,
    });
  } finally {
    send.mockRestore();
    tab.close();
  }
});

interface KeptSave {
  readonly detail: {
    readonly request: { readonly edit: Record<string, unknown> } & Record<string, unknown>;
  } & Record<string, unknown>;
  readonly [field: string]: unknown;
}

async function keptSaveIn(tab: KeptTab): Promise<KeptSave> {
  const page = heldOf(tab);
  page.held.send(editKey, editSend);
  await settle();
  const save = tab.kept("send-edit") as KeptSave;
  page.writes.clear();
  return save;
}

function rewrittenByTheBuildBefore(
  save: KeptSave,
  refusal: KeptRefusal,
  pressedAt: number
): KeptSave {
  const { detail, made: _made, ...entry } = save;
  const { edit, ...request } = detail.request;
  return {
    ...entry,
    detail: {
      ...detail,
      request: { ...request, edit: { base: edit.base, carried: edit.carried, id: edit.id } },
    },
    pressedAt,
    state: { refusal, status: "refused" },
  };
}

const PRECONDITION_REQUIRED: KeptRefusal = {
  code: "PRECONDITION_REQUIRED",
  kind: "api",
  message: "If-Match is required",
  status: 400,
};

const changedRead = { ...bodyRead("Gamma"), etag: '"9"' };

test("a save the build before wrote again after Dispatch refused its Retry for want of If-Match is made again by a reload, held to the ETag its edit was made against", async () => {
  const tab = keptTab();
  const changed = new ApiError(409, { code: "PRECONDITION_FAILED", error: "the comment changed" });
  let answer = (): Promise<never> => Promise.withResolvers<never>().promise;
  const send = bodySaves(() => answer());
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(changedRead);
  try {
    const save = await keptSaveIn(tab);
    tab.storage.setItem(
      "dispatch.write:send-edit",
      JSON.stringify(rewrittenByTheBuildBefore(save, PRECONDITION_REQUIRED, Date.now()))
    );
    answer = () => Promise.reject(changed);
    const page = heldOf(tab);
    page.writes.resume("alice");
    await settle();
    const held = page.held.get(editKey);
    expect({
      kept: tab.kept("send-edit"),
      presentation: page.writes.rows().map((row) => row.presentation),
      reads: getCommentBody.mock.calls,
      refusal: held?.status === "refused" ? held.refusal : held?.status,
      saves: send.mock.calls.slice(1).map(([made]) => made),
    }).toEqual({
      kept: expect.objectContaining({
        detail: expect.objectContaining({
          request: expect.objectContaining({
            editSave: { blocks: editSend.edit?.blocks, ifMatch: READ_ETAG },
          }),
        }),
        presentation: "indicator",
        state: expect.objectContaining({
          refusal: expect.objectContaining({ code: "PRECONDITION_FAILED", status: 409 }),
        }),
      }),
      presentation: ["composer"],
      reads: [["comment-1"]],
      refusal: changed,
      saves: [editPut],
    });
  } finally {
    getCommentBody.mockRestore();
    send.mockRestore();
    tab.close();
  }
});

test("a save the build before wrote again after Dispatch refused its Retry for want of If-Match comes back past the window not confirmed, and its Retry is held to the ETag its edit was made against", async () => {
  const tabs = { own: keptTab(), rewritten: keptTab() };
  const send = bodySaves();
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(changedRead);
  try {
    const longAgo = Date.now() - KEPT_SEND_RESUME_MS - 1;
    const rewritten = await keptSaveIn(tabs.rewritten);
    tabs.rewritten.storage.setItem(
      "dispatch.write:send-edit",
      JSON.stringify(rewrittenByTheBuildBefore(rewritten, PRECONDITION_REQUIRED, longAgo))
    );
    const ownSave = await keptSaveIn(tabs.own);
    tabs.own.storage.setItem("dispatch.write:send-edit", JSON.stringify(ownSave));
    pressedLongAgo(tabs.own, "send-edit");
    const pressed = send.mock.calls.length;

    const pages = { own: heldOf(tabs.own), rewritten: heldOf(tabs.rewritten) };
    for (const page of Object.values(pages)) page.writes.resume("alice");
    await settle();
    const shown = ({ held, writes }: { readonly held: HeldSends; readonly writes: Writes }) => {
      const save: HeldSend | undefined = held.get(editKey);
      const refusal = save?.status === "refused" ? save.refusal : undefined;
      return {
        ifMatch: save?.request.edit?.ifMatch,
        notConfirmed: refusal instanceof SendStoppedError && !(refusal instanceof ApiError),
        presentation: writes.rows().map((row) => row.presentation),
        words: refusal?.message,
      };
    };
    const own = shown(pages.own);
    const taken = shown(pages.rewritten);
    const atTakeUp = send.mock.calls.length;
    retryHeld(pages.rewritten.held, editKey);
    await settle();
    expect({
      own,
      reads: getCommentBody.mock.calls.length,
      retried: send.mock.calls.slice(atTakeUp).map(([made]) => made),
      sentAtTakeUp: atTakeUp - pressed,
      taken,
    }).toEqual({
      own: { ifMatch: READ_ETAG, notConfirmed: true, presentation: ["composer"], words: own.words },
      reads: 0,
      retried: [editPut],
      sentAtTakeUp: 0,
      taken: own,
    });
    expect(own.words).toEqual(expect.any(String));
  } finally {
    getCommentBody.mockRestore();
    send.mockRestore();
    tabs.own.close();
    tabs.rewritten.close();
  }
});

test("a kept save whose record holds no ETag is never sent again, and is read as an edit an older page kept", async () => {
  const send = bodySaves();
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Alpha"));
  const name = "dispatch.write:send-edit";
  const pages: TakenUp[] = [];
  try {
    const ended: Record<string, unknown> = {};
    for (const [comment, body] of [
      ["holds the edit", editBody],
      ["holds the body it was written over", "Alpha"],
    ] as const) {
      const tab = keptTab();
      const save = await keptSaveIn(tab);
      const { editSave: _save, ...request } = save.detail.request;
      const bytes = JSON.stringify({ ...save, detail: { ...save.detail, request } });
      tab.storage.setItem(name, bytes);
      getCommentBody.mockResolvedValueOnce(bodyRead(body));
      const pressed = send.mock.calls.length;
      const page = await takenUpIn(tab);
      pages.push(page);
      const held = page.held.get(editKey);
      const kept = tab.storage.getItem(name);
      ended[comment] = {
        kept: kept === bytes ? "as it was kept" : kept,
        landed: page.outcomes.some((outcome) => outcome.kind === "landed"),
        olderBuild: held?.request.edit?.olderBuild,
        sent: send.mock.calls.length - pressed,
        waits: held?.status === "refused" && held.refusal instanceof KeptEditNotHeldError,
      };
    }
    expect({ ended, reads: getCommentBody.mock.calls.length }).toEqual({
      ended: {
        "holds the body it was written over": {
          kept: "as it was kept",
          landed: false,
          olderBuild: true,
          sent: 0,
          waits: true,
        },
        "holds the edit": {
          kept: null,
          landed: true,
          olderBuild: undefined,
          sent: 0,
          waits: false,
        },
      },
      reads: 2,
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    send.mockRestore();
  }
});

test("a send kept with its edit as a bare comment id still restores", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Alpha"));
  const pages: TakenUp[] = [];
  try {
    const longAgo = Date.now() - KEPT_SEND_RESUME_MS - 1;
    const page = await takenUpIn(await olderPageTab({ status: "sending" }, longAgo, "comment-1"));
    pages.push(page);
    const held = page.held.get(editKey);
    expect({
      edit: held?.request.edit?.id,
      read: getCommentBody.mock.calls,
      saves: saveCommentBody.mock.calls.length,
      waits: held?.status === "refused" && held.refusal instanceof KeptEditNotHeldError,
    }).toEqual({ edit: "comment-1", read: [["comment-1"]], saves: 1, waits: true });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit an older page kept, whose save went out over the old route, ends as made with no request where the comment holds it", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const read = bodyRead(editBody);
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(read);
  const pages: TakenUp[] = [];
  try {
    const ended: Record<string, unknown> = {};
    const kept: Record<string, unknown[]> = {};
    for (const [left, state, pressedAt] of leftByOlderPage()) {
      const page = await takenUpAsOlderPage(state, pressedAt);
      pages.push(page);
      const [outcome] = page.outcomes;
      ended[left] =
        outcome?.kind === "landed" &&
        outcome.answer === read.answer &&
        page.held.get(editKey) === undefined
          ? "made, with the read for its answer"
          : outcome;
      kept[left] = keptEdits(page.tab);
    }
    expect({
      ended,
      kept,
      reads: getCommentBody.mock.calls.length,
      saves: saveCommentBody.mock.calls.map(([made]) => made),
    }).toEqual({
      ended: {
        out: "made, with the read for its answer",
        "out, pressed long ago": "made, with the read for its answer",
        stopped: "made, with the read for its answer",
      },
      kept: { out: [], "out, pressed long ago": [], stopped: [] },
      reads: 3,
      saves: [editPut, editPut, editPut],
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit an older page kept and wrote over waits with the later text where the comment holds only the body its save sent", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead(editBody));
  const later = "Alpha\n\nBeta, as the reader wrote it over the refusal";
  const name = "dispatch.write:send-edit";
  const pages: TakenUp[] = [];
  try {
    const stopped: KeptState = { refusal: { kind: "stopped" }, status: "refused" };
    const tab = await olderPageTab(stopped, Date.now(), { base: "Alpha", id: "comment-1" }, later);
    const keptByOlderPage = tab.storage.getItem(name);
    const ended: unknown[] = [];
    for (let load = 0; load < 2; load += 1) {
      const page = await takenUpIn(tab);
      pages.push(page);
      const held = page.held.get(editKey);
      ended.push({
        kept: tab.storage.getItem(name) === keptByOlderPage,
        landed: page.outcomes.some((outcome) => outcome.kind === "landed"),
        text: held?.draft.draft.body,
        waits: held?.status === "refused" && held.refusal instanceof KeptEditNotHeldError,
      });
    }
    const waiting = { kept: true, landed: false, text: later, waits: true };
    expect({
      ended,
      reads: getCommentBody.mock.calls.length,
      saves: saveCommentBody.mock.calls.map(([made]) => made),
    }).toEqual({
      ended: [waiting, waiting],
      reads: 2,
      saves: [editPut],
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit an older page kept, whose save went out over the old route, is never sent again where the comment does not hold it", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const replayed = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Alpha"));
  const pages: TakenUp[] = [];
  const refusalIn = (held: HeldSends) => {
    const send = held.get(editKey);
    return send?.status === "refused" ? send.refusal : undefined;
  };
  try {
    const waits: Record<string, boolean> = {};
    for (const [left, state, pressedAt] of leftByOlderPage()) {
      const page = await takenUpAsOlderPage(state, pressedAt);
      pages.push(page);
      waits[left] = refusalIn(page.held) instanceof KeptEditNotHeldError;
    }
    const [out, stopped] = pages;
    if (out === undefined || stopped === undefined) {
      throw new Error("expected the pages that took up the out and the stopped save");
    }
    retryHeld(out.held, editKey);
    await settle();
    const retried = refusalIn(out.held) instanceof KeptEditNotHeldError;
    const keptAfterRetry = keptEdits(out.tab);
    const discarded = stopped.held.discard(editKey);
    const keptAfterDiscard = keptEdits(stopped.tab);
    const afterDiscard = heldOf(stopped.tab);
    afterDiscard.writes.resume("alice");
    await settle();

    getCommentBody.mockRejectedValueOnce(new ApiError(503, { error: "The read failed" }));
    const failed = await takenUpAsOlderPage({ status: "sending" });
    pages.push(failed);
    const failure = refusalIn(failed.held);
    const keptAfterFailure = keptEdits(failed.tab);
    const again = heldOf(failed.tab);
    again.writes.resume("alice");
    await settle();

    expect({
      afterReload: refusalIn(again.held) instanceof KeptEditNotHeldError,
      discarded,
      failure: failure instanceof KeptEditUncheckedError ? failure.message : failure,
      keptAfterDiscard,
      keptAfterFailure,
      keptAfterRetry,
      reads: getCommentBody.mock.calls.length,
      replayed: replayed.mock.calls,
      retried,
      saves: saveCommentBody.mock.calls.map(([made]) => made),
      takenUpAfterDiscard: afterDiscard.held.get(editKey),
      waits,
    }).toEqual({
      afterReload: true,
      discarded: true,
      failure: "Couldn't read this comment to check whether the edit was saved. Nothing was sent.",
      keptAfterDiscard: [],
      keptAfterFailure: [{ base: "Alpha", id: "comment-1" }],
      keptAfterRetry: [{ base: "Alpha", id: "comment-1" }],
      reads: 6,
      replayed: [],
      retried: true,
      saves: [editPut, editPut, editPut, editPut],
      takenUpAfterDiscard: undefined,
      waits: { out: true, "out, pressed long ago": true, stopped: true },
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    replayed.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("a Save over an edit an older page kept takes that page's record's place only once the storage keeps the new save", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Alpha"));
  const pages: TakenUp[] = [];
  const name = "dispatch.write:send-edit";
  const press: SentRequest = {
    ...editSend,
    edit: {
      base: "Alpha",
      blocks: undefined,
      id: "comment-1",
      ifMatch: '"4"',
      save: saveCommentEdit,
    },
    sendKey: "send-new",
  };
  const newPut = commentBodyRequest("comment-1", { body: editBody }, '"4"');
  try {
    const ended: Record<string, unknown> = {};
    for (const storage of ["refuses", "keeps"] as const) {
      const page = await takenUpAsOlderPage({ status: "sending" });
      pages.push(page);
      const { tab } = page;
      const keptByOlderPage = tab.storage.getItem(name);
      const waited = page.held.get(editKey);
      const refusing = spyOn(tab.storage, "setItem");
      if (storage === "refuses") {
        refusing.mockImplementation(() => {
          throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
        });
      }
      const before = saveCommentBody.mock.calls.length;
      const sent = page.held.send(editKey, press);
      await settle();
      const olderPageRecord =
        tab.storage.getItem(name) === keptByOlderPage ? "as that page kept it" : "gone";
      refusing.mockRestore();

      const reloaded = await takenUpIn(tab);
      pages.push(reloaded);
      const taken = reloaded.held.get(editKey);
      ended[storage] = {
        olderPageRecord,
        reloaded:
          taken?.status === "refused" && taken.refusal instanceof KeptEditNotHeldError
            ? "the edit the older page kept, beside the comment"
            : taken !== undefined && taken.status !== "refused"
              ? { ifMatch: taken.request.edit?.ifMatch, out: taken.request.sendKey }
              : taken,
        saves: saveCommentBody.mock.calls.slice(before).map(([made]) => made),
        sent,
        waited: waited?.status === "refused" && waited.refusal instanceof KeptEditNotHeldError,
      };
    }
    expect(ended).toEqual({
      keeps: {
        olderPageRecord: "gone",
        reloaded: { ifMatch: '"4"', out: "send-new" },
        saves: [newPut, newPut],
        sent: true,
        waited: true,
      },
      refuses: {
        olderPageRecord: "as that page kept it",
        reloaded: "the edit the older page kept, beside the comment",
        saves: [newPut],
        sent: true,
        waited: true,
      },
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit an older page kept stays kept through a take-up whose storage refuses every write and whose read fails or is stopped", async () => {
  await onFakeClock(async () => {
    const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
      Promise.withResolvers<never>().promise
    );
    const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Alpha"));
    const pages: TakenUp[] = [];
    try {
      const ended: Record<string, unknown> = {};
      for (const ends of ["fails", "is stopped"] as const) {
        const tab = await olderPageTab({ status: "sending" });
        const keptByOlderPage = tab.storage.getItem("dispatch.write:send-edit");
        const refusing = spyOn(tab.storage, "setItem").mockImplementation(() => {
          throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
        });
        const read = Promise.withResolvers<Awaited<ReturnType<typeof api.getCommentBody>>>();
        getCommentBody.mockReturnValueOnce(read.promise);
        const page = await takenUpIn(tab);
        pages.push(page);
        const keptWhileOut = tab.storage.getItem("dispatch.write:send-edit") === keptByOlderPage;
        let stopped = false;
        if (ends === "is stopped") {
          await pastTheDeadline();
          stopped = page.held.stop(editKey);
        }
        read.reject(new ApiError(503, { error: "The read failed" }));
        await settle();
        const send = page.held.get(editKey);
        const keptAfterRead = tab.storage.getItem("dispatch.write:send-edit") === keptByOlderPage;
        refusing.mockRestore();

        const reloaded = await takenUpIn(tab);
        pages.push(reloaded);
        const taken = reloaded.held.get(editKey);
        ended[ends] = {
          keptAfterRead,
          keptWhileOut,
          refusal: send?.status === "refused" ? send.refusal.name : send?.status,
          reloaded:
            taken?.status === "refused" &&
            taken.refusal instanceof KeptEditNotHeldError &&
            taken.draft.draft.body === editBody &&
            taken.request.edit?.olderBuild === true
              ? "waits beside the comment, the reader's edit whole"
              : taken,
          stopped,
        };
      }
      expect({
        ended,
        reads: getCommentBody.mock.calls.length,
        saves: saveCommentBody.mock.calls.map(([made]) => made),
      }).toEqual({
        ended: {
          fails: {
            keptAfterRead: true,
            keptWhileOut: true,
            refusal: "KeptEditUncheckedError",
            reloaded: "waits beside the comment, the reader's edit whole",
            stopped: false,
          },
          "is stopped": {
            keptAfterRead: true,
            keptWhileOut: true,
            refusal: "KeptEditUncheckedError",
            reloaded: "waits beside the comment, the reader's edit whole",
            stopped: true,
          },
        },
        reads: 4,
        saves: [editPut, editPut],
      });
    } finally {
      for (const page of pages) page.close();
      getCommentBody.mockRestore();
      saveCommentBody.mockRestore();
    }
  });
});

test("the composer's Check again of an edit an older page kept leaves that page's record whole while the storage refuses every write", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const getCommentBody = spyOn(api, "getCommentBody")
    .mockRejectedValueOnce(new ApiError(503, { error: "The read failed" }))
    .mockRejectedValueOnce(new ApiError(503, { error: "The read failed again" }))
    .mockResolvedValue(bodyRead("Alpha"));
  const pages: TakenUp[] = [];
  const name = "dispatch.write:send-edit";
  try {
    const tab = await olderPageTab({ status: "sending" });
    const keptByOlderPage = tab.storage.getItem(name);
    const page = await takenUpIn(tab);
    pages.push(page);
    const failed = page.held.get(editKey);
    const refusing = spyOn(tab.storage, "setItem").mockImplementation(() => {
      throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
    });
    retryHeld(page.held, editKey);
    await settle();
    const checked = page.held.get(editKey);
    const keptAfterCheck = tab.storage.getItem(name) === keptByOlderPage;
    refusing.mockRestore();

    const reloaded = await takenUpIn(tab);
    pages.push(reloaded);
    const taken = reloaded.held.get(editKey);
    expect({
      checked: checked?.status === "refused" ? checked.refusal.name : checked?.status,
      failed: failed?.status === "refused" ? failed.refusal.name : failed?.status,
      keptAfterCheck,
      reads: getCommentBody.mock.calls.length,
      reloaded:
        taken?.status === "refused" &&
        taken.refusal instanceof KeptEditNotHeldError &&
        taken.draft.draft.body === editBody &&
        taken.request.edit?.olderBuild === true
          ? "waits beside the comment, the reader's edit whole"
          : taken,
      saves: saveCommentBody.mock.calls.map(([made]) => made),
    }).toEqual({
      checked: "KeptEditUncheckedError",
      failed: "KeptEditUncheckedError",
      keptAfterCheck: true,
      reloaded: "waits beside the comment, the reader's edit whole",
      reads: 3,
      saves: [editPut],
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("a change written over an edit an older page kept replaces that page's record only once the storage keeps the change", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Alpha"));
  const pages: TakenUp[] = [];
  const name = "dispatch.write:send-edit";
  const rewritten = "Alpha\n\nBeta, as the reader wrote it over";
  try {
    const ended: Record<string, unknown> = {};
    for (const storage of ["refuses", "keeps"] as const) {
      const page = await takenUpAsOlderPage({ status: "sending" });
      pages.push(page);
      const { tab } = page;
      const keptByOlderPage = tab.storage.getItem(name);
      const refusing = spyOn(tab.storage, "setItem");
      if (storage === "refuses") {
        refusing.mockImplementation(() => {
          throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
        });
      }
      page.held.keep(editKey, { ask: editSend.ask, draft: { body: rewritten, replacement: "" } });
      const inPage = page.held.get(editKey)?.draft.draft.body;
      const olderPageRecord = tab.storage.getItem(name) === keptByOlderPage;
      const records = keptEdits(tab).length;
      refusing.mockRestore();

      const reloaded = await takenUpIn(tab);
      pages.push(reloaded);
      const taken = reloaded.held.get(editKey);
      ended[storage] = {
        inPage: inPage === rewritten ? "the change" : inPage,
        olderPageRecord,
        records,
        reloaded:
          taken?.status === "refused" && taken.refusal instanceof KeptEditNotHeldError
            ? taken.draft.draft.body === rewritten
              ? "the change"
              : taken.draft.draft.body === editBody
                ? "the edit the older page kept"
                : taken.draft.draft.body
            : taken,
      };
    }
    expect({ ended, saves: saveCommentBody.mock.calls.map(([made]) => made) }).toEqual({
      ended: {
        keeps: {
          inPage: "the change",
          olderPageRecord: false,
          records: 1,
          reloaded: "the change",
        },
        refuses: {
          inPage: "the change",
          olderPageRecord: true,
          records: 1,
          reloaded: "the edit the older page kept",
        },
      },
      saves: [editPut, editPut],
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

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

test("a keep of the mentions a refused reply holds already writes nothing, and the same draft with other mentions writes them", async () => {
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
  const held = { ask: reply.ask, draft: reply.draft };
  const others = [
    { target: "session:other-session", text: "[@Other](dispatch://agent/other-session)" },
  ];
  const told = jest.fn();
  const store = heldOf(tab).held;
  const stop = store.subscribe(told);
  try {
    store.send(keyOf("send-seeded"), { ...reply, seeds, sendKey: "send-seeded" });
    store.send(keyOf("send-unseeded"), { ...reply, sendKey: "send-unseeded" });
    await waitFor(() => expect(store.get(keyOf("send-seeded"))?.status).toBe("refused"));
    await waitFor(() => expect(store.get(keyOf("send-unseeded"))?.status).toBe("refused"));
    const seeded = store.get(keyOf("send-seeded"));
    const unseeded = store.get(keyOf("send-unseeded"));
    told.mockClear();
    store.keep(keyOf("send-seeded"), { ...held, seeds });
    store.keep(keyOf("send-unseeded"), { ...held, seeds: [] });
    expect(told).not.toHaveBeenCalled();
    expect(store.get(keyOf("send-seeded"))).toBe(seeded);
    expect(store.get(keyOf("send-unseeded"))).toBe(unseeded);

    store.keep(keyOf("send-seeded"), { ...held, seeds: others });
    expect(told).toHaveBeenCalledTimes(1);
    expect(store.get(keyOf("send-seeded"))).toMatchObject({ draft: held, status: "refused" });
    expect(store.get(keyOf("send-seeded"))?.request.seeds).toEqual(others);
    const kept = tab.kept("send-seeded") as { detail: { request: { seeds?: unknown } } };
    expect(kept.detail.request.seeds).toEqual(others);
  } finally {
    stop();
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

test("a send kept with the old build's mentions restores them as the mentions that name them", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const key: MutationKey = ["conversation", "CORE-1"];
  const seeded: SentRequest = {
    ...request,
    draft: { body: "@Planner please look, @Gone.", replacement: "" },
    sendKey: "send-old",
  };
  try {
    heldOf(tab).held.send(key, seeded);
    await settle();
    const kept = tab.kept("send-old") as {
      detail: { draft: { draft: object }; request: { draft: object } };
    };
    const withMentions = (draft: object) => ({
      ...draft,
      mentions: [
        { end: 8, start: 0, target: "session:planner-session", text: "Planner" },
        { end: 27, start: 22, target: "session:gone", text: "Away" },
      ],
    });
    tab.storage.setItem(
      "dispatch.write:send-old",
      JSON.stringify({
        ...kept,
        detail: {
          ...kept.detail,
          draft: { ...kept.detail.draft, draft: withMentions(kept.detail.draft.draft) },
          request: { ...kept.detail.request, draft: withMentions(kept.detail.request.draft) },
        },
      })
    );
    pressedLongAgo(tab, "send-old");

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    const restored = "[@Planner](dispatch://agent/planner-session) please look, @Gone.";
    expect(after.get(key)?.request.draft.body).toBe(restored);
    expect(after.get(key)?.draft.draft.body).toBe(restored);
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

async function restoredBody(
  tab: KeptTab,
  key: MutationKey,
  sendKey: string,
  body: string,
  mentions: readonly object[]
): Promise<{ draft: string | undefined; request: string | undefined }> {
  heldOf(tab).held.send(key, { ...request, draft: { body, replacement: "" }, sendKey });
  await settle();
  const kept = tab.kept(sendKey) as {
    detail: { draft: { draft: object }; request: { draft: object } };
  };
  const withMentions = (draft: object) => ({ ...draft, mentions });
  tab.storage.setItem(
    `dispatch.write:${sendKey}`,
    JSON.stringify({
      ...kept,
      detail: {
        ...kept.detail,
        draft: { ...kept.detail.draft, draft: withMentions(kept.detail.draft.draft) },
        request: { ...kept.detail.request, draft: withMentions(kept.detail.request.draft) },
      },
    })
  );
  pressedLongAgo(tab, sendKey);

  const { held: after, writes } = heldOf(tab);
  writes.resume("alice");
  await settle();
  return {
    draft: after.get(key)?.draft.draft.body,
    request: after.get(key)?.request.draft.body,
  };
}

test("a kept mention is rewritten only for a delivery route at a span of the body", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  try {
    const body = "@Planner @Ghost please look.";
    const hostile = await restoredBody(tab, ["conversation", "CORE-1"], "send-bad", body, [
      { end: 8, start: 0, target: "session:x) [y](https://evil.example", text: "Planner" },
      { end: 15.5, start: 9.5, target: "session:planner-session", text: "Ghost" },
    ]);
    expect(hostile).toEqual({ draft: body, request: body });

    const away = "@Away is away.";
    const negative = await restoredBody(tab, ["conversation", "CORE-2"], "send-neg", away, [
      { end: -9, start: -14, target: "session:planner-session", text: "Away" },
    ]);
    expect(negative).toEqual({ draft: away, request: away });
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

test("a kept mention whose name holds formatting characters is rewritten with the name escaped", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  try {
    const restored = await restoredBody(
      tab,
      ["conversation", "CORE-1"],
      "send-formatted",
      "@fix *the* cache please look.",
      [{ end: 16, start: 0, target: "session:planner-session", text: "fix *the* cache" }]
    );
    const written = "[@fix \\*the\\* cache](dispatch://agent/planner-session) please look.";
    expect(restored).toEqual({ draft: written, request: written });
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

test("a live Send discarded while it waits its turn gives no timing mark at its bound", async () => {
  const main = document.createElement("main");
  main.id = "main-content";
  const front = document.createElement("section");
  front.dataset.front = "true";
  front.dataset.sessionId = "planner-session";
  main.append(front);
  const screen = mockFirstScreen(main);
  const { mark, now } = screen;
  const client = signedIn();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    () => Promise.withResolvers<Message>().promise
  );
  const path = "/agents/planner-session/live";
  try {
    identifyBrowserUser(undefined);
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    history.replaceState(null, "", path);
    startBrowserVisit(path, "/agents/:sessionId/live", "live", undefined);
    const live = renderHook(() => useSessionSends("planner-session"), {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    });
    try {
      now.mockReturnValue(100);
      const press = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      Object.defineProperty(press, "isTrusted", { value: true });
      Object.defineProperty(press, "timeStamp", { value: 100 });
      act(() => {
        live.result.current.send(["agent-live", "planner-session"], "one", "steer");
        live.result.current.send(["agent-live", "planner-session"], "two", "steer", press);
      });
      await act(settle);
      const waiting = live.result.current.pending.find((send) => send.draft.draft.body === "two");
      if (waiting === undefined) throw new Error("The second Send is not held");
      expect(waiting.status).toBe("waiting");
      act(() => live.result.current.discard(waiting));
      now.mockReturnValue(15_100);
      act(() => jest.advanceTimersByTime(15_000));
      expect(createAgentMessage).toHaveBeenCalledTimes(1);
      expect(mark).not.toHaveBeenCalled();
    } finally {
      live.unmount();
    }
  } finally {
    createAgentMessage.mockRestore();
    identifyBrowserUser(undefined);
    screen.restore();
  }
});

async function withRetriedSend(
  retry: () => Promise<Response>,
  body: (page: {
    readonly front: HTMLElement;
    readonly mark: Mock<typeof rumMark>;
    readonly now: Mock<() => number>;
    readonly runFrame: (at: number) => void;
  }) => Promise<void>
): Promise<void> {
  const main = document.createElement("main");
  main.id = "main-content";
  const front = document.createElement("section");
  front.dataset.front = "true";
  front.dataset.sessionId = "planner-session";
  main.append(front);
  const screen = mockFirstScreen(main);
  const client = signedIn();
  const timed: (string | null)[] = [];
  const transport = createApiClient(async (_input, init) => {
    timed.push(new Headers(init?.headers).get(DISPATCH_TIMING_HEADER));
    if (timed.length === 1) {
      return Response.json({ code: "UNAVAILABLE", error: "down" }, { status: 503 });
    }
    return retry();
  });
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (sessionID, input, bounds) => transport.createAgentMessage(sessionID, input, bounds)
  );
  const path = "/agents/planner-session/live";
  try {
    identifyBrowserUser(undefined);
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    history.replaceState(null, "", path);
    startBrowserVisit(path, "/agents/:sessionId/live", "live", undefined);
    const live = renderHook(() => useSessionSends("planner-session"), {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    });
    try {
      screen.now.mockReturnValue(100);
      const press = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      Object.defineProperty(press, "isTrusted", { value: true });
      Object.defineProperty(press, "target", { value: front });
      Object.defineProperty(press, "timeStamp", { value: 100 });
      act(() => {
        live.result.current.send(["agent-live", "planner-session"], "one", "steer", press);
      });
      await act(settle);
      expect(timed).toEqual(["1"]);
      screen.now.mockReturnValue(100 + FIRST_BACKOFF_MS);
      await act(async () => {
        jest.advanceTimersByTime(FIRST_BACKOFF_MS);
        await settle();
      });
      expect(timed).toEqual(["1", "1"]);
      await body({ front, mark: screen.mark, now: screen.now, runFrame: screen.runFrame });
    } finally {
      live.unmount();
    }
  } finally {
    createAgentMessage.mockRestore();
    identifyBrowserUser(undefined);
    screen.restore();
  }
}

test.each(["refused", "still out"] as const)(
  "a live Send whose first attempt fails and whose retry is %s sends an over-bound mark only while its write is tried",
  async (retry) => {
    await withRetriedSend(
      () =>
        retry === "refused"
          ? Promise.resolve(
              Response.json({ code: "COMMENT_INPUT", error: "the body is empty" }, { status: 400 })
            )
          : Promise.withResolvers<Response>().promise,
      async ({ mark, now }) => {
        now.mockReturnValue(15_100);
        await act(async () => {
          jest.advanceTimersByTime(15_000 - FIRST_BACKOFF_MS);
          await settle();
        });
        expect(mark.mock.calls).toEqual(
          retry === "refused"
            ? []
            : [
                [
                  "dispatch.agent-live.send",
                  {
                    over_bound_ms: 15_000,
                    press_to_mark_ms: 15_000,
                    request_pending: true,
                    request_route: "/api/v1/agents/{session_id}/messages",
                  },
                ],
              ]
        );
      }
    );
  }
);

test.each(["with its timing ID", "as Dispatch's replay"] as const)(
  "a live Send whose first attempt fails and whose retry is answered %s sends one measured mark from its press",
  async (answered) => {
    const message = "00000000-0000-4000-8000-000000000041";
    const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
    const answer = Promise.withResolvers<Response>();
    await withRetriedSend(
      () => answer.promise,
      async ({ front, mark, now, runFrame }) => {
        now.mockReturnValue(1_400);
        await act(async () => {
          answer.resolve(
            Response.json(
              { body: "one", deliveries: [], id: message },
              {
                headers:
                  answered === "with its timing ID"
                    ? { [DISPATCH_TIMING_ID_HEADER]: timingId }
                    : { [IDEMPOTENCY_REPLAYED_HEADER]: "?1" },
                status: 201,
              }
            )
          );
          await settle();
        });
        expect(mark.mock.calls.map(([name]) => name)).toEqual(["dispatch.send"]);
        const row = document.createElement("div");
        row.dataset.agentTurn = "user";
        row.dataset.messageId = `dispatch:${message}`;
        const text = document.createElement("p");
        text.setAttribute("elementtiming", "agent-live-content");
        text.textContent = "one";
        text.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
        row.append(text);
        front.append(row);
        runFrame(1_500);
        runFrame(1_516);
        expect(mark.mock.calls).toEqual([
          [
            "dispatch.send",
            {
              message_id: message,
              request_attempts: 2,
              send_view: "/agents/:sessionId/live",
            },
          ],
          [
            "dispatch.agent-live.send",
            {
              duration_ms: 1_416,
              press_to_mark_ms: 1_416,
              render_bound_ms: 16,
              render_source: "frame_bound",
              request_attempts: 2,
              request_ms: 300,
              request_route: "/api/v1/agents/{session_id}/messages",
              ...(answered === "with its timing ID"
                ? { request_id: timingId }
                : { request_replayed: true }),
            },
          ],
        ]);
        now.mockReturnValue(20_000);
        await act(async () => {
          jest.advanceTimersByTime(20_000);
          await settle();
        });
        expect(mark).toHaveBeenCalledTimes(2);
      }
    );
  }
);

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
      createAgentMessage.mockRestore();
    }
  });
});

test("unknown outcome: a message the reader stopped is not confirmed, and its Retry goes under the key it went out under", async () => {
  await onFakeClock(async () => {
    let answer: () => Promise<Message> = down;
    const { createAgentMessage, keys } = messagesAnswered(() => answer());
    const { held } = heldOf();
    try {
      held.send(agentKey, agentSend);
      await pastTheDeadline();
      expect(held.stop(agentKey)).toBe(true);
      jest.advanceTimersByTime(60_000);
      await settle();
      const stopped = held.get(agentKey);
      const refusal = stopped?.status === "refused" ? stopped.refusal : undefined;
      expect(refusal).toBeInstanceOf(SendStoppedError);
      expect(refusal?.message).toBe(MESSAGE_NOT_CONFIRMED);

      answer = () => Promise.resolve(sentMessage);
      const tried = keys.length;
      retryHeld(held, agentKey);
      await settle();
      expect(keys.length).toBe(tried + 1);
      expect(stopped?.request.sendKey).toBe(agentSend.sendKey);
      expect(new Set(keys)).toEqual(new Set([agentSend.sendKey]));
      expect(held.get(agentKey)).toBeUndefined();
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
      expect(kept).toMatchObject({ carried: "POST", request: null, sent: false });
    }
  });
});
