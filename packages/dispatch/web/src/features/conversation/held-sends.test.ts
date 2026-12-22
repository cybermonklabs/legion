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
import { agentCommentsQuery } from "../../api/queries";
import type { Comment, CommentWithTrees } from "../../api/types";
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

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const sentPost = {
  body: "Status please",
  deliveries: [],
  id: "message-1",
} as unknown as CommentWithTrees;

/** The ETag of the comment's body the edit's editor read, which its save is held to. */
const READ_ETAG = '"3"';

/** A comment edit's send, as a composer whose host gave it no save of its own builds one: held to
 *  the ETag its editor read (`READ_ETAG`), with the ids its press worked out from the blocks the
 *  editor followed through the edit under that ETag, and the default save. */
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

/** What `editSend` saves: a `PUT` of its body with the ids its press carried, held to the ETag its
 *  editor read. */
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

/** Retries the refused send `store` holds under `mutationKey` through the one body every surface
 *  that offers a Retry goes through (`HeldSends.retry`), so these rows exercise what the session
 *  row's Retry and the margin's own re-send both carry. */
function retryHeld(store: HeldSends, mutationKey: MutationKey): void {
  if (store.get(mutationKey)?.status !== "refused") {
    throw new Error(`no refused send under ${String(mutationKey)}`);
  }
  store.retry(mutationKey);
}

// A composer holds one draft: a send under a name that is out refuses another, a refused one gives
// way to the next, and Discard drops a refusal but never a send still out.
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

// A send that lands refreshes what it wrote whether or not a composer is mounted: for a message to
// one session, that session's conversation. One Dispatch made with no answer to give lands the
// same way, with no refusal.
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

// A refusal survives a reload with what the reader wrote over it, its request whole, until it is
// discarded.
test("a refusal survives a reload with the draft written over it, until it is discarded", async () => {
  const tab = keptTab();
  const refused = new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValueOnce(refused);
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
    expect(createDirectPost).toHaveBeenCalledTimes(1);
    expect(after.discard(agentKey)).toBe(true);
    expect(tab.kept("send-1")).toBeUndefined();
  } finally {
    createDirectPost.mockRestore();
    tab.close();
  }
});

// A keep of what a refused send holds already - the same text and the same ask, built afresh as
// a composer builds each keep - writes nothing: it tells no listener of the store and leaves the
// entry as it was. A composer keeps its draft a short wait after it mounts, so one that mounts
// over a refusal keeps that very draft, and everything that reads the store would draw again for
// no change. A keep of a changed draft still writes it and tells them.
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

// A reply to a thread is resumed whole: the reply it answers and the mode it was picked in, so a
// reload sends the same message to the same place.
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

// A comment edit's save is one PUT held to the ETag its editor read, with the ids the editor
// followed through it under that ETag. The page reloads before Dispatch answers and comes back
// later than a write is made again on its own, so the save shows stopped. A PUT goes under no
// key, so its Retry makes the same request again: the same If-Match and the same ids, never a
// precondition read since, which could put the edit over a body its reader never saw.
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

// The request is kept from the press as the send's own data, so every reload keeps it again:
// after two reloads, and after a reload that interrupts a Retry already out, the tab holds the
// request the first save sent, and the next Retry sends it.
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

// The store's save of an edit that does not trim its body sends the text as the reader wrote it:
// a trim would read the indented code it opens with as a paragraph. This build trims its own edits
// (`composeRequest`); a save that does not is an edit a later build kept marked as written, which
// this build resumes as written.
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

/** An edit's text with whitespace at both ends, which the build before this one saved trimmed. */
const WRITTEN = "  \nAlpha\n\nBeta \n\n";

/** `editSend` under `sendKey`, saving `WRITTEN` with the ids its press carried at `blocks`. */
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

/** Writes the send `tab` keeps under `key` again as the build before this one kept it: without
 *  the mark of a send that goes as written (`asWritten`), which that build never wrote. */
function keptByTheBuildBefore(tab: KeptTab, key: string): void {
  const kept = tab.kept(key) as { detail: { request: Record<string, unknown> } };
  const { asWritten: _mark, ...request } = kept.detail.request;
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...kept, detail: { ...kept.detail, request } })
  );
}

/** The mark of a send that goes as written on the send `tab` keeps under `key`, if any. */
function markOf(tab: KeptTab, key: string): unknown {
  // The record as this build's keep writes it (`keptComposerSend`).
  const kept = tab.kept(key) as { detail: { request: { asWritten?: unknown } } };
  return kept.detail.request.asWritten;
}

// The build before this one saved an edit's text trimmed, and measured the ids its save carried in
// that trimmed text, as this build does. Its record lacks the mark of a send that goes as written,
// so a reload makes its save again trimmed with the ids it kept, and keeps its record again
// without the mark. A save kept marked as written - a later build's - goes again as written, with
// the ids it kept: a release may send edits as written once its rollback target resumes them so.
test("a reload makes a save the build before kept again trimmed with the ids it kept, and one kept marked as written as written", async () => {
  const tab = keptTab();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const sends = {
    // Alpha and Beta's starts in the text trimmed, and in the text as written.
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
    // Refused, so the take-up keeps each record again.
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

// A save that landed and lost its answer meets the revision it wrote on its next attempt, which
// Dispatch refuses 409, and the read that follows tells its own landing from another save's. The
// build before this one saved the text trimmed, so a reload of its record reads the trimmed text
// as that save, which ends as made. A record kept marked as written of the same text saved it as
// written, so the trimmed text is another save's, and the save is refused.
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

// The build before this one sent an ask's question trimmed. An ask it kept that Dispatch refused
// is sent again by its Retry as that build would send it, trimmed, and one this build kept goes
// as written.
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

/** A kept edit as the build before every save carried a revision reads it (git c3c2dfd1), and
 *  so as a page of a build that saved edits over `PATCH /api/v1/comments/{id}` loaded over this
 *  tab - a rollback, or that build's assets still cached - reads it: the comment's id alone, or
 *  the comment with the body the edit was written over and, where its press carried them, the
 *  block ids at their revision. A send whose edit it cannot read it drops, the reader's draft
 *  with it. */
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

// Every save of an edit this build keeps is held to the ETag its editor read, under a name the
// editor of a build that saved edits over the old route never looks under: a page of that build
// loaded over the tab never takes it up as an edit of its own, whose Save or Retry would make it a
// save over the old route, and the record still reads as one of that build's, so that page keeps
// the reader's edit rather than dropping the send. The request is kept from the press, its If-Match
// with it, and the record keeps that If-Match and the ids beside its edit, where that build's keep
// leaves them (`KeptEditSave`). This build reads each back as the edit it was, held to the same
// ETag - none as an edit an older build kept, which only reads the comment - and a reload makes
// the save again as the very request it went out as, its If-Match and its body byte for byte.
test("a kept save of an edit is held to its If-Match under a name the build before's editor never takes up, and a reload makes it again as it went out", async () => {
  const tab = keptTab();
  // Each save goes through the client's own `send`, which tells its request as it goes out
  // (`WriteBounds.sent`), and Dispatch never answers it. What goes out under each send's key is
  // its method, its path, its If-Match and its body as `send` writes it (`JSON.stringify`).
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
        // That build's editor takes up an edit kept under its own name, or one that begins with it.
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
      // What each first save sent, which the reload sent again, byte for byte.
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

/** A read of comment `comment-1`'s body (`getCommentBody`) that finds it holding `body`. */
const bodyRead = (body: string) => ({
  answer: { blocks: [], body, id: "comment-1", indexed: false },
  etag: '"4"',
});

/** A page that took up an edit an older page kept (`takenUpAsOlderPage`): the tab it was loaded
 *  over, its held sends, what became of each, and how it ends with its tab. */
interface TakenUp {
  readonly close: () => void;
  readonly held: HeldSends;
  readonly outcomes: readonly HeldSendOutcome[];
  readonly tab: KeptTab;
}

/** How a page of a build that saved edits over the old route may have left an edit's save it
 *  sent: out, stopped by the reader, or out but pressed longer ago than a reload makes a write
 *  again on its own (`KEPT_SEND_RESUME_MS`). */
function leftByOlderPage(): readonly (readonly [string, KeptState, number])[] {
  return [
    ["out", { status: "sending" }, Date.now()],
    ["stopped", { refusal: { kind: "stopped" }, status: "refused" }, Date.now()],
    ["out, pressed long ago", { status: "sending" }, Date.now() - KEPT_SEND_RESUME_MS - 1],
  ];
}

/** A tab a page of a build that saved edits over `PATCH /api/v1/comments/{id}` kept `editSend`
 *  in, sent under its key, and went: under its composer's own name, as a write its composer
 *  shows, its edit as `edit` - written over "Alpha", with no If-Match beside it, or the comment's
 *  id alone - and its PATCH out, pressed at `pressedAt`. `state` is where it stood when that page
 *  went. Its draft is `visible`, the text the reader last held: the body its save sent unless they
 *  wrote over the save's refusal. */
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
  // That page is gone: nothing of it tries its save again, or keeps it again, from here on.
  older.writes.clear();
  // That build kept no save of an edit beside it (`KeptEditSave`).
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

/** `editSend` as a page of a build that saved edits over the old route keeps it
 *  (`olderPageTab`), taken up by a page loaded over that tab (`takenUpIn`). */
async function takenUpAsOlderPage(state: KeptState, pressedAt = Date.now()): Promise<TakenUp> {
  return takenUpIn(await olderPageTab(state, pressedAt));
}

/** A page loaded over `tab` takes up what it keeps, and its `outcomes` say what became of it. */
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

/** The edits the writes `tab` keeps hold, as kept. */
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

/** The shapes the build a rollback serves reads a kept write by, as that build wrote them (`main`
 *  at 9fbb3afe18c0): the entry (`keptEntryShape` in its `write-storage.ts`, with the request,
 *  state and refusal shapes it names) and a composer's record (`keptComposerSend` and
 *  `keptRequest` in its `held-sends.ts`, its edit `editTheBuildBeforeReads` above). That build
 *  forgets, as it loads, an entry one of them refuses, and shows nothing of it (`Writes.resume`
 *  there). Each reads the fields it names and reads past every other. The shapes of a request's
 *  anchor, ask, draft, kind, owner, reply, mentions and statement are this build's, which hold
 *  byte for byte what 9fbb3afe's `held-sends.ts` holds. */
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

/** Every PUT of a comment's body this file's rows below send goes through the client's own
 *  `send`, which tells its request as it goes out (`WriteBounds.sent`) and answers what `answer`
 *  answers: never, unless a row says otherwise. */
function bodySaves(answer: () => Promise<never> = () => Promise.withResolvers<never>().promise) {
  return spyOn(api, "send").mockImplementation((request, bounds) => {
    bounds.sent?.(request);
    return answer();
  });
}

// A save of an edit held to the body its editor read is kept as a write Pending changes shows
// (`indicator`), so that the build before this one, whose editors never take it up
// (`HELD_EDIT_NAME`), lists it in its Pending changes after a reload of the same tab, with Retry
// and Discard, rather than on no screen; and its whole record is one that build's shapes read, so
// that build does not forget it as it loads. Here it is its editor's write as it always was, at
// its press and once a reload has taken it up again, and Pending changes lists neither.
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
      // What the tab keeps, every field of it.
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
      // The press's, and the reload's again, as it went out.
      saves: [editPut, editPut],
      shownHere: { pressed: ["composer"], reloaded: ["composer"] },
      takenUp: editSend.edit,
    });
  } finally {
    send.mockRestore();
    tab.close();
  }
});

/** A kept save of `editSend`'s, as the rows below read it and write it again. */
interface KeptSave {
  readonly detail: {
    readonly request: { readonly edit: Record<string, unknown> } & Record<string, unknown>;
  } & Record<string, unknown>;
  readonly [field: string]: unknown;
}

/** Presses `editSend`'s save in a page of `tab`, its PUT out and never answered (`bodySaves`), and
 *  answers what the tab keeps of it, as that page kept it. The page is then gone: nothing of it
 *  tries the save again or keeps it again. */
async function keptSaveIn(tab: KeptTab): Promise<KeptSave> {
  const page = heldOf(tab);
  page.held.send(editKey, editSend);
  await settle();
  const save = tab.kept("send-edit") as KeptSave;
  page.writes.clear();
  return save;
}

/** `save`, a save of `editSend`'s as this build keeps it, as the build before this one (`main` at
 *  9fbb3afe18c0) writes it again once a reload took it up there and Dispatch answered its Retry
 *  `refusal`, pressed at `pressedAt`. That build's take-up spreads the kept request and builds the
 *  edit again from `base`, `carried` and `id` (`restoredRequest` and `restoredEdit` there), and its
 *  keep spreads that request again and builds the edit as `{base, carried, id}` (`keptRequestOf`
 *  there): every other field of the edit is gone, and every other field of the request stays. It
 *  writes the entry again with the fields it knows (`#keep` there, with no `made`), the request it
 *  sent as it read it (`keptRequest` there, a spread), and the name it read the write under. */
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

/** What a server of this build answers a save of a comment's body that sends no If-Match, as a
 *  page keeps it. */
const PRECONDITION_REQUIRED: KeptRefusal = {
  code: "PRECONDITION_REQUIRED",
  kind: "api",
  message: "If-Match is required",
  status: 400,
};

/** A read of `comment-1`'s body as another session left it, under the ETag a read answers now. */
const changedRead = { ...bodyRead("Gamma"), etag: '"9"' };

// A rollback took the save up in the build before this one. That build's API client sends no
// If-Match with any write, so that build's Retry sent the PUT with none, which a server of this
// build refused 400 PRECONDITION_REQUIRED. That build wrote the record again as it keeps one: its
// keep spreads the kept request, so the If-Match the request keeps beside the edit stays, and it
// builds the edit again as `{base, carried, id}`, with no If-Match (`rewrittenByTheBuildBefore`).
// Another session has changed the comment's body since. A page of this build loaded over the tab
// reads that refusal as no verdict on the save, which this build never sent so, and makes the save
// again at once, in its editor, held to the ETag the edit was made against and carrying the ids its
// press carried, both as the record kept them: never the newer ETag a read of the comment answers.
// Dispatch refuses it 409 PRECONDITION_FAILED, the edit waits beside the newer body, and the
// record is kept again as the build before lists it, its ETag beside the edit still.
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
      // The read the save makes once Dispatch has refused it, to tell its own landing apart.
      reads: [["comment-1"]],
      refusal: changed,
      // The take-up's, held to the ETag the edit was made against, with its press's ids.
      saves: [editPut],
    });
  } finally {
    getCommentBody.mockRestore();
    send.mockRestore();
    tab.close();
  }
});

// As above, but the page loads longer after that Retry than a reload makes a write again on its
// own (`KEPT_SEND_RESUME_MS`). The refusal the build before was answered is still no verdict on
// the save: the save comes back as this build's own does that a reload interrupted after its PUT
// went out - not confirmed, in its editor, for Retry or Discard - never as refused for want of an
// If-Match, and nothing goes out as it is taken up. Its Retry sends the PUT held to the ETag its
// edit was made against, with its press's ids, as the record kept them.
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
    // This build's own save, which a reload interrupted while its PUT was out, as long ago:
    // `keptSaveIn` clears the page, and its kept entry with it, so the record goes back first.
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

// A save whose record keeps no ETag beside its edit - a build wrote it again and kept none - is an
// edit with no revision: this build never sends it again, under its key or any other, and takes
// it up as it takes up an edit an older page kept, reading the comment instead. Where the comment
// holds the edit the save ends as made and its record goes; otherwise the edit waits beside the
// comment, and its record stands as it was kept.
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

// A record a build kept before those ids were kept holds its edit as the comment's id alone. It
// still restores. That build saved over the old route, which held its save to no body, so the
// edit is never saved again: even pressed long ago, the page that takes it up reads the comment,
// sends nothing, and where the comment does not hold the edit offers it beside the comment
// (`KeptEditNotHeldError`).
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
      // The first save of the older page's own tab, before that page went: none since.
      saves: saveCommentBody.mock.calls.length,
      waits: held?.status === "refused" && held.refusal instanceof KeptEditNotHeldError,
    }).toEqual({ edit: "comment-1", read: [["comment-1"]], saves: 1, waits: true });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

// A page of a build that saved edits over the old route saved an edit, and was reloaded
// meanwhile. The comment holds the edit: the save landed. The page loaded next reads the comment
// as it takes the edit up, however the older page left it - out, stopped, or pressed longer ago
// than a reload makes a write again on its own - sends nothing, and ends the save as made, with
// that read as its answer. The record the older page kept goes with it, so no reload takes the
// edit up again.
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
      // Each the first save of its own tab, before the older page went: none since.
      saves: [editPut, editPut, editPut],
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

// A record an older page kept can hold two texts: the body its save sent (`request.draft`), and a
// later one the reader wrote over that save's refusal (`detail.draft`), the text they last held.
// Where the comment holds only the body the save sent, the later text is not saved: the attempted
// body landing is no reason to let it go. The edit waits beside the comment with the later text
// whole, nothing is sent, and the record stays as that page kept it, through a reload too.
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
      // The first save of the older page's own tab, before that page went: none since.
      saves: [editPut],
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

// The same save, which did not land: the comment still holds the body the edit was written over.
// The old route held that save to no body, so nothing is sent, and the edit waits beside the
// comment (`KeptEditNotHeldError`, no refusal of Dispatch's), however the older page left it, each
// read as the page takes it up. A Retry of it reads the comment again for the same write and sends
// nothing either, and the tab keeps the edit once, as that page kept it. Discard drops it with the
// record the older page kept, so a reload takes nothing up. A read that fails ends the take-up
// with that failure (`KeptEditUncheckedError`), and the edit stays one an older page kept: a
// reload takes it up with a read again, and sends nothing. Least of all the PATCH that page kept,
// with whatever it carried beside the body: no request of the record goes out again as it was.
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
      // Still an edit an older page kept: no If-Match.
      keptAfterFailure: [{ base: "Alpha", id: "comment-1" }],
      keptAfterRetry: [{ base: "Alpha", id: "comment-1" }],
      // One as each page took its edit up, one for the Retry, the failed one, and the reload's.
      reads: 6,
      replayed: [],
      retried: true,
      // Each the first save of its own tab, before the older page went: none since.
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

// The reader's Use my edit puts an edit an older page kept back in the field, and their Save is a
// new save held to the body the editor read, under a key of its own, which takes the place of the
// kept edit. That page's record is the reader's text until the new save's own record is kept: a
// storage that refuses the new record leaves that page's record byte for byte, and a reload takes
// the kept edit up again, beside the comment; one that keeps it lets that page's record go, and a
// reload makes the new save again as it went out, held to the same If-Match.
test("a Save over an edit an older page kept takes that page's record's place only once the storage keeps the new save", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Alpha"));
  const pages: TakenUp[] = [];
  const name = "dispatch.write:send-edit";
  // The new save, held to the ETag of the read the editor made once the reader took the edit up.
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
        // The press, and the reload's again, as it went out.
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

// A page whose storage refuses every write takes up an edit an older page kept, and its read of
// the comment fails, or runs past its deadline, is stopped by the reader and then fails. That
// page's save went out over the old route, so nothing is sent, and the record it kept is the only
// copy of the reader's edit: it stays as it was kept, while the read is out and after it ends. The
// page loaded next, with its storage back, takes the same edit up and reads the comment again.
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
        // The read as each page took the edit up, and the read after each reload.
        reads: 4,
        // Each the first save of its own tab, before the older page went: none since.
        saves: [editPut, editPut],
      });
    } finally {
      for (const page of pages) page.close();
      getCommentBody.mockRestore();
      saveCommentBody.mockRestore();
    }
  });
});

// A page takes up an edit an older page kept, and its read of the comment fails. The reader
// presses Check again in the composer while the page's storage refuses every write: the store
// reads the comment again for the write it holds, as Pending changes' Check again does, rather
// than making a send of its own in its place, so the record that page kept stays as it was kept.
// The page loaded next, with its storage back, takes the same edit up, and nothing is sent.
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
      // As the page took the edit up, at Check again, and after the reload.
      reads: 3,
      // The first save of the older page's own tab, before that page went: none since.
      saves: [editPut],
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

// The reader writes over an edit an older page kept, which waits beside the comment: a composer
// keeps what is typed over that refusal only once the reader took the edit back into the field
// with Use my edit (`useKeptDrafts`). Where the storage keeps the change, it is kept in place of
// that page's record, which goes, and a reload takes up the changed edit, still only to read. Where
// the storage refuses it, the change is the page's alone: that page's record stays as it was kept,
// so a reload takes up the edit it holds, and nothing says the change was kept.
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
      // The first save of each older page's own tab, before that page went: none since.
      saves: [editPut, editPut],
    });
  } finally {
    for (const page of pages) page.close();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

// A comment on a statement keeps the statement's row beside its document and its words across a
// reload, so the issue page's box that mounts again over the send lands the comment on that row.
// A record whose statement is no statement - a document that is no string, or no row - is
// dropped as every malformed record is, rather than restored and sent again with an anchor the
// server cannot read, or held on a statement the page cannot land on.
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
  // The statement each malformed record holds, by its send's key, written over what was kept.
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
    // Each press went out once, and no dropped record went out again.
    expect(createComment).toHaveBeenCalledTimes(3);
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

// A reply the issue page's box sent keeps the mentions the box wrote in front of its draft, so a
// box that mounts again over the send after a reload takes those out when the reply ends, and no
// link the reader wrote; the request goes out with the body alone. A record kept before the box
// kept them holds none and loads with none. A record whose mentions are not mentions - a target
// that is no string - is dropped as every malformed record is, rather than restored for the box
// to read.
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
    // The record without mentions is the shape a build that kept none wrote.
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
    // Each press went out once, with the body alone: the mentions are the page's own.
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

// What the reader writes over a refused reply is kept with the mentions its box holds then
// (`HeldDraft.seeds`): those still at the front of the draft as the box wrote them. They go into
// the request, so a box that mounts again over the send after a reload takes out those and no
// others. A keep that carries none - the reader deleted the box's link and wrote their own at the
// front - leaves the request no mention of the box's, and the draft is kept as the reader wrote
// it, with no mention of its own. A keep that carries no mentions at all - every other
// composer's - leaves the request none either: a missing list and an empty one are both none.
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

// A keep by the issue page's box over a refused reply writes nothing where the request holds its
// mentions already, none and an empty list being alike: it tells no listener of the store and
// leaves the entry as it was. The same draft kept with other mentions still writes them, as the
// draft's own change does ("a keep of the draft a refused send holds already writes nothing, and
// a changed one writes it", above, holds the draft and the ask).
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

// The reader's own move off a refused reply - the box's own end of it - carries the send to the
// issue with none of the mentions the box wrote for that reply (`carriedTo`), as it carries a
// send off a statement on none. A box that mounts again over the send, after a reload too, then
// has none to take out of the draft, which answers no reply.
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

// A record the build before this one wrote keeps a `mentions` array beside a body holding only
// the cosmetic `@Planner` that build drew. A mention is a reference now, so each of those is
// written back into the body as the party link naming it: the draft reads as who it addresses
// and resends to them, where dropping the array would deliver it to nobody.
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
        // A span the reader has since edited is their prose, and a target naming no party is
        // mentioned by nothing: both keep the words the body holds.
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
    // Each old `@Name` comes back as the party's mention, which reads as its current name.
    const restored = "[@Planner](dispatch://agent/planner-session) please look, @Gone.";
    expect(after.get(key)?.request.draft.body).toBe(restored);
    expect(after.get(key)?.draft.draft.body).toBe(restored);
  } finally {
    createComment.mockRestore();
    tab.close();
  }
});

/** The body a send comes back with when the record kept beside it holds `mentions`: the draft is
 *  seeded, its record rewritten as the build before this one wrote it, and the send put back far
 *  enough that the page does not make it again. The request's body and the composer's are the
 *  same restore, so the caller reads one and the test reads both. */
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

// What a record holds is read back as a record, not as a draft this build wrote: a kept mention
// is rewritten only where its target is a delivery route and its offsets are a span of the body.
// A target of no route's form is written into the body as it stands, and `slice` reads a
// negative or fractional offset as a span of its own, so either puts Markdown of the record's
// choosing - a link to another site - into a body a resumed send (`wire === null`) then sends.
// Only same-origin script writes this storage, so there is no exploit path; the body is held to
// the rule all the same.
test("a kept mention is rewritten only for a delivery route at a span of the body", async () => {
  const tab = keptTab();
  const createComment = spyOn(api, "createComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  try {
    const body = "@Planner @Ghost please look.";
    const hostile = await restoredBody(tab, ["conversation", "CORE-1"], "send-bad", body, [
      // A target that closes the link it is written into and opens one of its own.
      { end: 8, start: 0, target: "session:x) [y](https://evil.example", text: "Planner" },
      // A fraction is no offset, and `slice` truncates it to one that names `@Ghost`.
      { end: 15.5, start: 9.5, target: "session:planner-session", text: "Ghost" },
    ]);
    expect(hostile).toEqual({ draft: body, request: body });

    // A negative pair `slice` counts from the end of the body, where it names `@Away` whole.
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

// A kept mention whose name holds a formatting character is written back as a pick writes it,
// the name as literal words, so the restored draft's link is the mention it was and reads as the
// party's current name rather than as words formatted in part.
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

// A closed tab loses what sessionStorage keeps, so while a send has no verdict the page asks to
// confirm leaving, and only then.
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

// A send pressed while the browser is offline is tried, not parked: its own retries wait out the
// network, it goes late at its deadline - where Stop trying is offered - and a host's hold on its
// name counts it the whole time (`useSending`), until it lands once the network is back.
test("a send pressed offline is tried, goes late, holds its name, and lands", async () => {
  const online = onlineManager.isOnline();
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
    new NetworkError("/api/v1/agents/planner-session/comments", new TypeError("Failed to fetch"))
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

// A send to a session belongs to that session, not the surface that made it: its live view and its
// Agents row read the session's sends from the one store, share its press-order line, and Retry or
// Discard from either acts on the same write. Two presses on the live view and one on the row go
// out in press order, each once, and the row's Retry of a refused live-view message is that
// message's.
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
      // One out, the rest waiting their turn behind it, in press order, on both surfaces.
      expect(bodies).toEqual(["one"]);
      expect(live.result.current.pending.map((send) => send.draft.draft.body)).toEqual([
        "one",
        "two",
        "Status please",
      ]);
      expect(row.result.current.pending).toEqual(live.result.current.pending);
      // The row's own composer is held for its own send, not for the live view's.
      expect(rowHold.result.current.sending).toBe(true);

      first.reject(verdict);
      await act(settle);
      expect(bodies).toEqual(["one", "two"]);
      const refused = row.result.current.pending.find((send) => send.status === "refused");
      expect(refused?.draft.draft.body).toBe("one");

      // Retry from the row sends the live view's message, at the back of the line.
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

// A message the person discards while it waits behind an earlier one never goes out, so its Send
// press is no run that waited: it gives no over-bound mark at its bound.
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
  const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
    () => Promise.withResolvers<CommentWithTrees>().promise
  );
  const path = "/agents/planner-session/live";
  try {
    // This visit starts no first-screen watcher: no load or press opened it.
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
      expect(createDirectPost).toHaveBeenCalledTimes(1);
      expect(mark).not.toHaveBeenCalled();
    } finally {
      live.unmount();
    }
  } finally {
    createDirectPost.mockRestore();
    identifyBrowserUser(undefined);
    screen.restore();
  }
});

/** Runs `body` on the live view of `planner-session`, under RUM's caught marks (`mark`) and the
 *  held clock (`now`, `runFrame`; `mockFirstScreen`): the person presses Send on the view at
 *  100 ms, and the send goes through the session's sends, the write store and the API client's
 *  transport, which answers its first attempt `503` and its automatic retry under the same key,
 *  1 s later, with what `retry` gives. `body` runs once that retry is out. */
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
  const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
    (sessionID, input, bounds) => transport.createDirectPost(sessionID, input, bounds)
  );
  const path = "/agents/planner-session/live";
  try {
    // This visit starts no first-screen watcher: no load or press opened it.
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
      // Both attempts went out timed for the press.
      expect(timed).toEqual(["1", "1"]);
      await body({ front, mark: screen.mark, now: screen.now, runFrame: screen.runFrame });
    } finally {
      live.unmount();
    }
  } finally {
    createDirectPost.mockRestore();
    identifyBrowserUser(undefined);
    screen.restore();
  }
}

// A Send whose attempt fails is made again under its key, and each attempt is timed for its
// press: a failed attempt ends no run. Dispatch's refusal of a retry ends the write, and with it
// the run, so the press gives no mark; a retry still out at the bound is named there as pending.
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
                    request_route: "/api/v1/agents/{session_id}/comments",
                  },
                ],
              ]
        );
      }
    );
  }
);

// The retry's answer lands the write, and the store's end of it leaves the press, whose answer an
// attempt took, watching for its result: once the live view draws the person's saved turn, the
// press sends one measured mark, timed from the press, that names the retry by its timing ID, or
// by its route and the replay, with the attempts and the retry's own request time.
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
        // The live view draws the person's saved turn.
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
              request_route: "/api/v1/agents/{session_id}/comments",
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

// Stop trying on a late send lets the attempt in flight answer and makes none after it; the send
// is then refused stopped, and its Retry goes under the same key.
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

/** A held send's turn, as the live view draws it: under a query client, since the draft is drawn
 *  through the plain-text projection, which names what the draft references. */
function heldTurn(held: HeldSend, sends: Pick<SessionSends, "discard" | "retry" | "stop">) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    createElement(QueryClientProvider, { client }, createElement(PendingSendTurn, { held, sends }))
  );
}

/** What a message's send says once it ended without Dispatch's verdict after its request went
 *  out - the reader stopped it, or a reload interrupted it then: Dispatch has not confirmed it, it
 *  may have been delivered, and what its Retry does. */
const MESSAGE_NOT_CONFIRMED =
  "Dispatch has not confirmed your message: it may have been delivered. Retry sends it again. " +
  "If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a " +
  "Retry is a new write, and it can be delivered twice.";

/** Answers every post to a session with `answer`, each attempt telling its request before
 *  anything goes out, as `api.createDirectPost` does, so the store knows its key carried one;
 *  `keys` are the keys the attempts went under, in order. */
function postsAnswered(answer: () => Promise<CommentWithTrees>) {
  const keys: string[] = [];
  const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
    (sessionID, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v1/agents/${sessionID}/comments` });
      keys.push(bounds.key);
      return answer();
    }
  );
  return { createDirectPost, keys };
}

/** Dispatch down: an answer that is no verdict, so the send is tried again under its key. */
const down = () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));

/** No answer at all: the request is out, and the page goes before Dispatch answers it. */
const unanswered = () => Promise.withResolvers<CommentWithTrees>().promise;

/** Moves the fake clock past a send's deadline in half-second steps, so each retry it waits out
 *  goes out on its way. */
async function pastTheDeadline(): Promise<void> {
  for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
    jest.advanceTimersByTime(500);
    await settle();
  }
}

// A message past its deadline is still Dispatch's to decide and still tried under its key: its
// turn says so and offers Stop trying, never Retry. Once the reader stops it there it may have
// been delivered, and the turn says Dispatch has not confirmed it and what its Retry does.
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

// Stopped, the message may have been delivered: it is refused as stopped, in words that say so,
// and its Retry asks Dispatch again under the key its request went out under - the one the send
// records - which Dispatch answers with what that first request did.
test("unknown outcome: a message the reader stopped is not confirmed, and its Retry goes under the key it went out under", async () => {
  await onFakeClock(async () => {
    let answer: () => Promise<CommentWithTrees> = down;
    const { createDirectPost, keys } = postsAnswered(() => answer());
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

      answer = () => Promise.resolve(sentPost);
      const tried = keys.length;
      retryHeld(held, agentKey);
      await settle();
      expect(keys.length).toBe(tried + 1);
      expect(stopped?.request.sendKey).toBe(agentSend.sendKey);
      expect(new Set(keys)).toEqual(new Set([agentSend.sendKey]));
      expect(held.get(agentKey)).toBeUndefined();
    } finally {
      createDirectPost.mockRestore();
    }
  });
});

// A reload that interrupted a message after its request went out leaves it as unknown as one the
// reader stopped: pressed longer ago than a page makes one again on its own, it comes back
// refused as stopped, in the same words - never as not sent - and its Retry goes under its key.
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

// A message waiting its turn behind another to the same session has sent nothing when a reload
// comes. Pressed longer ago than a page makes one again on its own, it alone comes back not sent,
// in a message's words and with what its Retry does, on its turn too; nothing of it went out.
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
      // The send ahead of it went out, so it comes back not confirmed, never not sent.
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

// W51. A message the person's sign-out in another tab holds says so on its pending turn, and its
// trying goes on once that tab's hold lifts.
test("a send held for a sign-out in another tab says so, and goes on once released", async () => {
  await onFakeClock(async () => {
    const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
      new NetworkError("/api/v1/agents/planner-session/comments", new TypeError("Failed to fetch"))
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

// A message under a key Dispatch has forgotten is never sent under it again. The key counts
// only once something has gone out under it - this attempt tells its request as
// `api.createDirectPost` does, then ends without Dispatch's verdict - so the attempt that
// would follow is the one the spent key stops: the pending turn says so in the refusal's own
// words - a Retry of it is a new message, which can be delivered a second time - and offers
// Retry and Discard, as a stopped send's turn does.
test("a send whose key has run out says so on its turn, with Retry and Discard", async () => {
  await onFakeClock(async () => {
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v1/agents/${sessionID}/comments`,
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
      // The first attempt ended without Dispatch's verdict, so the send waits its first backoff;
      // the attempt the spent key stops is the one after that wait.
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

// A Retry under the refused send's key is a press of its own: the entry that carried the first
// request is gone (`Writes.supersede`), and the one that replaces it has sent nothing and holds
// no request of its own, so nothing in that entry says its key has already carried a message. The
// store keeps what the key carried beside the write (`KeptWrite.carried`), so a page a reload
// brings back decides as the page that pressed it does: a Retry still waiting its turn when the
// key runs out comes back expired in both, and the Retry of that goes under a key of its own.
// Nothing goes out under the key Dispatch has forgotten either way.
test("a send re-pressed under its key sends nothing under it after a reload", async () => {
  /** The session's line holds one send that is out, `Ahead`, while the stopped send's Retry waits
   *  its turn under the key its first request went out under; the key then runs out. `reload`
   *  takes the page away and brings it back before that Retry's turn comes. Answers what the tab
   *  kept for the Retry, how it came back, and the keys every attempt after the stop went out
   *  under. */
  const waitingOutTheKey = async (reload: boolean) => {
    const tab = keptTab();
    const ahead = Promise.withResolvers<CommentWithTrees>();
    const keys: string[] = [];
    const sendKey = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 2 * SEND_DEADLINE_MS);
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      (sessionID, input, bounds) => {
        // Every attempt tells its request before anything goes out, as `api.createDirectPost`
        // does: that is how the key is known to have carried one.
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v1/agents/${sessionID}/comments`,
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
      // Dispatch forgets the key while the Retry waits its turn behind `Ahead`.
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
      // Nothing went out under the key Dispatch has forgotten: not on the Retry's turn, and not
      // on the Retry the reader pressed over that refusal, which goes under a key of its own.
      expect(sentAfterTheWait).toBe(0);
      expect(refused?.status === "refused" && refused.refusal).toBeInstanceOf(SendExpiredError);
      // The Retry is kept as a write that has sent nothing and holds no request of its own, and
      // with the method its key carried all the same.
      expect(kept).toMatchObject({ carried: "POST", request: null, sent: false });
    }
  });
});

/** A composer's send an open tab of the build before this one kept, as that build writes it: a
 *  record with none of this build's marks, its key having carried `carried` (`null` where no
 *  request went out under it), holding `request` as the request it went out or will go out as
 *  (`null` for a write re-pressed under that key, which has sent nothing of its own), pressed
 *  just now or `longAgo`, standing as `state` says. */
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

/** Every request the page sends, as the client's one `send` tells it, its key and its path,
 *  answered never. */
function requestsSent() {
  const sent: { body: unknown; key: string; path: string }[] = [];
  const send = spyOn(api, "send").mockImplementation((request, bounds) => {
    bounds.sent?.(request);
    sent.push({ body: request.body, key: bounds.key, path: request.path });
    return Promise.withResolvers<never>().promise;
  });
  return { send, sent };
}

/** The base tab's direct message the rows below keep: `Status please` to `planner-session`. */
const BASE_MESSAGE_PATH = "/api/v1/agents/planner-session/messages";
const BASE_MESSAGE_BODY = { body: "Status please", delivery: "steer" };

// A send an open tab of the build before kept is decided by what its key has carried, which only
// a message route can have carried for it: one whose request went out resumes on that route as
// it went out, so its key answers with the first post; one that went out nothing goes on the
// direct-post route, as this build's own does.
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
    // A send waiting its turn is kept with the request it is planned as, a message route's.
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
        path: "/api/v1/agents/planner-session/comments",
      },
    ]);
  } finally {
    send.mockRestore();
    went.close();
    waited.close();
  }
});

// A base tab's Retry re-pressed under the key of the send it replaced is kept with nothing sent
// and no request of its own, while its key has carried that send's message-route request: it
// goes on that route, its request rebuilt from the record, never on the comment route, where
// Dispatch would refuse the key as one that names another request (422 KEY_REUSED).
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

// A base tab's send that went out longer before the reload than a page makes one again on its
// own comes back not confirmed, and the person's Retry under its key goes on the message route,
// rebuilt from the record, as it went out.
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

// A reply a base tab kept in an issue's message thread goes where its key decides too: on the
// message route rebuilt from its record where the key carried a request, and otherwise as a
// comment reply that names the thread's target as its one mention, in the mode its record holds.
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
        path: "/api/v1/issues/CORE-1/comments",
      },
    ]);
  } finally {
    send.mockRestore();
    carried.close();
    unsent.close();
  }
});

// This build's own direct post goes on the direct-post route whatever its key carried: a Retry
// under its key after a reload past the resume window stays there, since a message route would
// answer that key 422 KEY_REUSED.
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
    const direct = "/api/v1/agents/planner-session/comments";
    expect(sent.map(({ key, path }) => ({ key, path }))).toEqual([
      { key: "send-1", path: direct },
      { key: "send-1", path: direct },
    ]);
  } finally {
    send.mockRestore();
    tab.close();
  }
});

// This build's reply into an agent thread names the root's one mention beside its words, and its
// kept record keeps that mention, so the Retry a reload offers past the resume window sends the
// same comment reply under its key: the mention, the mode its leading `/btw` picked, and the words
// without the command.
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
      path: "/api/v1/issues/CORE-1/comments",
    };
    expect(sent).toEqual([comment, comment]);
  } finally {
    send.mockRestore();
    tab.close();
  }
});
