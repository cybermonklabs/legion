import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import {
  type MutationKey,
  onlineManager,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import {
  type KeptTab,
  keptTab,
  keyMinted,
  pressedLongAgo,
  UnloadTarget,
} from "../../__tests__/kept-sends-harness";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { ApiError, api, NetworkError } from "../../api/client";
import { agentMessagesQuery } from "../../api/queries";
import type { Comment, CommentRead, CommentWithTrees, Message } from "../../api/types";
import { useSending } from "../../hooks/useSending";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  FIRST_BACKOFF_MS,
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
} from "../writes/keyed-write";
import { shape } from "../writes/tab-storage";
import { KEPT_SEND_RESUME_MS, type KeptState } from "../writes/write-storage";
import { carriedIdsOf } from "./block-spans";
import {
  type HeldSend,
  type HeldSendOutcome,
  type HeldSends,
  heldSends,
  stoppable,
} from "./held-sends";
import { agentKey, agentSend, heldOf, request, signedIn, verdict } from "./held-sends-fixture";
import { PendingSendTurn } from "./PendingSendTurn";
import {
  KeptEditNotHeldError,
  KeptEditUncheckedError,
  type SentRequest,
  saveCommentEdit,
} from "./send-request";
import { type SessionSends, useSessionSends } from "./useSessionSends";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const sentMessage = {
  body: "Status please",
  deliveries: [],
  id: "message-1",
} as unknown as Message;

/** A comment edit's send, as a composer whose host gave it no save of its own builds one: the
 *  ids its press worked out from the blocks the editor followed through the edit, and the
 *  default save. */
const editSend: SentRequest = {
  ...request,
  draft: { body: "Alpha\n\nBeta", replacement: "" },
  edit: {
    carried: carriedIdsOf(
      {
        revision: 3,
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
    save: saveCommentEdit,
  },
  sendKey: "send-edit",
};

const editKey: MutationKey = ["comment-composer", "comment-1"];

const editBody = editSend.draft.body;

/** What `editSend` PATCHes: its body, and the ids its press carried at their revision. */
const editPatch = {
  base_revision: 3,
  blocks: [
    { from: 0, id: "b1" },
    { from: 7, id: "b2" },
  ],
  body: editBody,
};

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

// A refusal survives a reload with what the reader wrote over it, its request whole, until it is
// discarded.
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

// A comment edit's first save carries the ids the editor followed through it, at the
// revision the blocks route answered. The page reloads before Dispatch answers and comes back
// later than a send is made again on its own, so the send shows refused and its Retry goes under
// its own key - and Dispatch judges a key by the body it was first used for. So the retried save
// sends that first body: the same ids, at the same revision, under the same key.
test("a comment edit retried after a reload sends the body its first save sent", async () => {
  const tab = keptTab();
  const editComment = spyOn(api, "editComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  try {
    heldOf(tab).held.send(editKey, editSend);
    await settle();
    expect(editComment.mock.calls).toEqual([["comment-1", editPatch, keyedAttempt]]);
    expect(editComment.mock.calls[0]?.[2]?.key).toBe("send-edit");
    pressedLongAgo(tab, "send-edit");

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    retryHeld(after, editKey);
    await settle();
    expect(editComment.mock.calls).toEqual([
      ["comment-1", editPatch, keyedAttempt],
      ["comment-1", editPatch, keyedAttempt],
    ]);
    expect(editComment.mock.calls[1]?.[2]?.key).toBe("send-edit");
  } finally {
    editComment.mockRestore();
    tab.close();
  }
});

// The ids are kept as the send's own data, so every reload keeps them again: after two reloads,
// and after a reload that interrupts a Retry already out, the next Retry under the send's key
// still sends the body its first save sent.
test("a comment edit keeps its ids through two reloads and through a reload that interrupts its Retry", async () => {
  const tab = keptTab();
  const editComment = spyOn(api, "editComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  try {
    heldOf(tab).held.send(editKey, editSend);
    await settle();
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
    retryHeld(third.held, editKey);
    await settle();
    expect(editComment.mock.calls).toEqual([
      ["comment-1", editPatch, keyedAttempt],
      ["comment-1", editPatch, keyedAttempt],
      ["comment-1", editPatch, keyedAttempt],
    ]);
    expect(editComment.mock.calls.map((call) => call[2]?.key)).toEqual([
      "send-edit",
      "send-edit",
      "send-edit",
    ]);
  } finally {
    editComment.mockRestore();
    tab.close();
  }
});

/** A read of the whole of comment `comment-1` (`getComment`) that finds it holding `body`. */
const commentRead = (body: string) => ({
  comment: { body, id: "comment-1" } as CommentWithTrees,
  replies: [],
});

// A record the build before those ids were kept wrote holds its edit as the comment's id alone.
// It still restores. That build's save carried no revision, so the edit is never saved again:
// even pressed long ago, the page that takes it up reads the comment, sends nothing, and where the
// comment does not hold the edit offers it beside the comment (`KeptEditNotHeldError`).
test("a send kept with its edit as a bare comment id still restores", async () => {
  const tab = keptTab();
  const editComment = spyOn(api, "editComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead("Alpha"));
  try {
    heldOf(tab).held.send(editKey, editSend);
    await settle();
    const kept = tab.kept("send-edit") as { detail: { request: Record<string, unknown> } };
    tab.storage.setItem(
      "dispatch.write:send-edit",
      JSON.stringify({
        ...kept,
        detail: { ...kept.detail, request: { ...kept.detail.request, edit: "comment-1" } },
      })
    );
    pressedLongAgo(tab, "send-edit");

    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    const held = after.get(editKey);
    expect({
      edit: held?.request.edit?.id,
      read: getComment.mock.calls,
      saves: editComment.mock.calls.length,
      waits: held?.status === "refused" && held.refusal instanceof KeptEditNotHeldError,
    }).toEqual({ edit: "comment-1", read: [["comment-1"]], saves: 1, waits: true });
  } finally {
    getComment.mockRestore();
    editComment.mockRestore();
    tab.close();
  }
});

/** A page that took up an edit an older page kept (`takenUpAsOlderPage`): the tab it was loaded
 *  over, its held sends, what became of each, and how it ends with its tab. */
interface TakenUp {
  readonly close: () => void;
  readonly held: HeldSends;
  readonly outcomes: readonly HeldSendOutcome[];
  readonly tab: KeptTab;
}

/** How a page of the build before every save carried a revision may have left an edit's save it
 *  sent: out, stopped by the reader, or out but pressed longer ago than a reload makes a write
 *  again on its own (`KEPT_SEND_RESUME_MS`). */
function leftByOlderPage(): readonly (readonly [string, KeptState, number])[] {
  return [
    ["out", { status: "sending" }, Date.now()],
    ["stopped", { refusal: { kind: "stopped" }, status: "refused" }, Date.now()],
    ["out, pressed long ago", { status: "sending" }, Date.now() - KEPT_SEND_RESUME_MS - 1],
  ];
}

/** A tab a page of the build before every save carried a revision kept `editSend` in, sent under
 *  its key, and went: its edit written over "Alpha" with no revision (`carried`), and its PATCH out
 *  with none, pressed at `pressedAt`. `state` is where it stood when that page went. */
async function olderPageTab(state: KeptState, pressedAt = Date.now()): Promise<KeptTab> {
  const tab = keptTab();
  const older = heldOf(tab);
  older.held.send(editKey, editSend);
  await settle();
  const kept = tab.kept("send-edit") as { detail: { request: Record<string, unknown> } };
  // That page is gone: nothing of it tries its save again, or keeps it again, from here on.
  older.writes.clear();
  tab.storage.setItem(
    "dispatch.write:send-edit",
    JSON.stringify({
      ...kept,
      carried: "PATCH",
      detail: {
        ...kept.detail,
        request: { ...kept.detail.request, edit: { base: "Alpha", id: "comment-1" } },
      },
      pressedAt,
      request: { body: { body: editBody }, method: "PATCH", path: "/api/v1/comments/comment-1" },
      sent: true,
      state,
    })
  );
  return tab;
}

/** `editSend` as a page of the build before every save carried a revision keeps it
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

// A page of the build before every save carried a revision saved an edit with none, and was
// reloaded meanwhile. The comment holds the edit: the save landed. The page loaded next reads the
// comment as it takes the edit up, however the older page left it - out, stopped, or pressed
// longer ago than a reload makes a write again on its own - sends nothing, and ends the save as
// made, with that read as its answer. The record the older page kept goes with it, so no reload
// takes the edit up again.
test("an edit an older page kept, whose save went out with no revision, ends as made with no request where the comment holds it", async () => {
  const editComment = spyOn(api, "editComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const read = commentRead(editBody);
  const getComment = spyOn(api, "getComment").mockResolvedValue(read);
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
        outcome.answer === read.comment &&
        page.held.get(editKey) === undefined
          ? "made, with the read for its answer"
          : outcome;
      kept[left] = keptEdits(page.tab);
    }
    expect({
      ended,
      kept,
      reads: getComment.mock.calls.length,
      saves: editComment.mock.calls.map(([, input]) => input),
    }).toEqual({
      ended: {
        out: "made, with the read for its answer",
        "out, pressed long ago": "made, with the read for its answer",
        stopped: "made, with the read for its answer",
      },
      kept: { out: [], "out, pressed long ago": [], stopped: [] },
      reads: 3,
      // Each the first save of its own tab, at its revision: none since.
      saves: [editPatch, editPatch, editPatch],
    });
  } finally {
    for (const page of pages) page.close();
    getComment.mockRestore();
    editComment.mockRestore();
  }
});

// The same save, which did not land: the comment still holds the body the edit was written over.
// That request does not say which body the reader read, so nothing is sent, and the edit waits
// beside the comment (`KeptEditNotHeldError`, no refusal of Dispatch's), however the older page
// left it, each read as the page takes it up. A Retry of it reads the comment again for the same
// write and sends nothing either, and the tab keeps the edit once, as that page kept it. Discard
// drops it with the record the older page kept, so a reload takes nothing up. A read that fails
// ends the take-up with that failure (`KeptEditUncheckedError`), and the edit stays one an older
// page kept: a reload takes it up with a read again, and sends nothing.
test("an edit an older page kept, whose save went out with no revision, is never sent again where the comment does not hold it", async () => {
  const editComment = spyOn(api, "editComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead("Alpha"));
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

    getComment.mockRejectedValueOnce(new ApiError(503, { error: "The read failed" }));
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
      reads: getComment.mock.calls.length,
      retried,
      saves: editComment.mock.calls.map(([, input]) => input),
      takenUpAfterDiscard: afterDiscard.held.get(editKey),
      waits,
    }).toEqual({
      afterReload: true,
      discarded: true,
      failure: "Couldn't read this comment to check whether the edit was saved. Nothing was sent.",
      keptAfterDiscard: [],
      // Still an edit an older page kept: no revision, not even `null`.
      keptAfterFailure: [{ base: "Alpha", id: "comment-1" }],
      keptAfterRetry: [{ base: "Alpha", id: "comment-1" }],
      // One as each page took its edit up, one for the Retry, the failed one, and the reload's.
      reads: 6,
      retried: true,
      // Each the first save of its own tab, at its revision: none since.
      saves: [editPatch, editPatch, editPatch, editPatch],
      takenUpAfterDiscard: undefined,
      waits: { out: true, "out, pressed long ago": true, stopped: true },
    });
  } finally {
    for (const page of pages) page.close();
    getComment.mockRestore();
    editComment.mockRestore();
  }
});

// An edit whose editor read no revision is this build's own: its save reads the comment and saves
// at the revision read where the comment still holds the body the edit was written over. It is
// kept as one (`revision: null`), so a reload takes it up as this build's, not as an older page's,
// and its Retry under its key reads and saves the same way.
test("an edit whose editor read no revision is kept as one, and its Retry after a reload reads the comment and saves at the revision read", async () => {
  const tab = keptTab();
  const editComment = spyOn(api, "editComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const commentRevision = spyOn(api, "commentRevision").mockResolvedValue({
    body: "Alpha",
    revision: 3,
  });
  const unread: SentRequest = {
    ...editSend,
    edit: { base: "Alpha", carried: undefined, id: "comment-1", save: saveCommentEdit },
  };
  try {
    heldOf(tab).held.send(editKey, unread);
    await settle();
    const kept = tab.kept("send-edit") as { detail: { request: { edit: unknown } } };
    pressedLongAgo(tab, "send-edit");
    const { held: after, writes } = heldOf(tab);
    writes.resume("alice");
    await settle();
    retryHeld(after, editKey);
    await settle();
    expect({
      kept: kept.detail.request.edit,
      reads: commentRevision.mock.calls.length,
      saves: editComment.mock.calls.map(([, input, bounds]) => [input, bounds?.key]),
    }).toEqual({
      kept: { base: "Alpha", id: "comment-1", revision: null },
      reads: 2,
      saves: [
        [{ base_revision: 3, body: editBody }, "send-edit"],
        [{ base_revision: 3, body: editBody }, "send-edit"],
      ],
    });
  } finally {
    commentRevision.mockRestore();
    editComment.mockRestore();
    tab.close();
  }
});

// A page whose storage refuses every write takes up an edit an older page kept, and its read of
// the comment fails, or runs past its deadline, is stopped by the reader and then fails. That
// page's save went out with no revision, so nothing is sent, and the record it kept is the only
// copy of the reader's edit: it stays as it was kept, while the read is out and after it ends. The
// page loaded next, with its storage back, takes the same edit up and reads the comment again.
test("an edit an older page kept stays kept through a take-up whose storage refuses every write and whose read fails or is stopped", async () => {
  await onFakeClock(async () => {
    const editComment = spyOn(api, "editComment").mockReturnValue(
      Promise.withResolvers<Comment>().promise
    );
    const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead("Alpha"));
    const pages: TakenUp[] = [];
    try {
      const ended: Record<string, unknown> = {};
      for (const ends of ["fails", "is stopped"] as const) {
        const tab = await olderPageTab({ status: "sending" });
        const keptByOlderPage = tab.storage.getItem("dispatch.write:send-edit");
        const refusing = spyOn(tab.storage, "setItem").mockImplementation(() => {
          throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
        });
        const read = Promise.withResolvers<CommentRead>();
        getComment.mockReturnValueOnce(read.promise);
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
        reads: getComment.mock.calls.length,
        saves: editComment.mock.calls.map(([, input]) => input),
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
        // Each the first save of its own tab, at its revision: none since.
        saves: [editPatch, editPatch],
      });
    } finally {
      for (const page of pages) page.close();
      getComment.mockRestore();
      editComment.mockRestore();
    }
  });
});

/** A kept edit as the build before every save carried a revision reads it (git c3c2dfd1), and
 *  so as a page of that build loaded over this tab - a rollback, or that build's assets still
 *  cached - reads it: the comment's id alone, or the comment with the body the edit was written
 *  over and, where its press carried them, the block ids at their revision. A send whose edit it
 *  cannot read it drops, the reader's draft with it. */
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

// Every kept edit this build writes is one the build before it reads: block ids at their revision
// in that build's own shape, and a revision without them, or none read, in a field beside them
// that build reads past. A page of that build loaded over the tab keeps the reader's edit rather
// than dropping the send. This build reads each back as the edit it was - none as an edit an older
// build kept (`olderBuild`), which only reads the comment - and a save that went out is made again
// as the very request it went out as: the same bytes, under the same key.
test("a kept edit with block ids, with a revision alone, or with none read is one the build before reads, and a reload sends its save again as it went out", async () => {
  const tab = keptTab();
  // Each save goes through the client's own `editComment`, whose request is told as it goes out
  // (`WriteBounds.sent`), as `send` tells it, and Dispatch never answers it. What goes out under
  // each key is its method, its path and its body as `send` writes it (`JSON.stringify`).
  const wires: Record<string, string[]> = {};
  const send = spyOn(api, "send").mockImplementation((request, bounds) => {
    bounds.sent?.(request);
    const wire = `${request.method} ${request.path} ${JSON.stringify(request.body)}`;
    wires[bounds.key] ??= [];
    wires[bounds.key].push(wire);
    return Promise.withResolvers<never>().promise;
  });
  const commentRevision = spyOn(api, "commentRevision").mockResolvedValue({
    body: "Alpha",
    revision: 3,
  });
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead("Alpha"));
  const revisionOnly = { base_revision: 3 };
  const patched = "PATCH /api/v1/comments/comment-1";
  const edits: Record<string, NonNullable<SentRequest["edit"]>> = {
    "send-ids": { carried: editSend.edit?.carried, id: "comment-1", save: saveCommentEdit },
    "send-revision": {
      base: "Alpha",
      carried: revisionOnly,
      id: "comment-1",
      save: saveCommentEdit,
    },
    "send-unread": { base: "Alpha", carried: undefined, id: "comment-1", save: saveCommentEdit },
  };
  const nameOf = (sendKey: string): MutationKey => ["comment-composer", sendKey];
  try {
    const before = heldOf(tab).held;
    for (const [sendKey, edit] of Object.entries(edits)) {
      before.send(nameOf(sendKey), { ...editSend, edit, sendKey });
    }
    await settle();
    const kept: Record<string, unknown> = {};
    const readable: Record<string, boolean> = {};
    for (const sendKey of Object.keys(edits)) {
      const record = tab.kept(sendKey) as { detail: { request: { edit: unknown } } };
      const { edit } = record.detail.request;
      kept[sendKey] = edit;
      readable[sendKey] = editTheBuildBeforeReads(edit);
    }

    const after = heldOf(tab);
    after.writes.resume("alice");
    await settle();
    const restored: Record<string, unknown> = {};
    const resent: Record<string, unknown> = {};
    for (const sendKey of Object.keys(edits)) {
      const edit = after.held.get(nameOf(sendKey))?.request.edit;
      restored[sendKey] = { carried: edit?.carried, olderBuild: edit?.olderBuild };
      const [first, again, ...more] = wires[sendKey] ?? [];
      resent[sendKey] =
        first !== undefined && again === first && more.length === 0 ? first : wires[sendKey];
    }
    expect({
      checks: getComment.mock.calls.length,
      kept,
      readable,
      reads: commentRevision.mock.calls.length,
      resent,
      restored,
    }).toEqual({
      checks: 0,
      kept: {
        "send-ids": {
          carried: { base_revision: editPatch.base_revision, blocks: editPatch.blocks },
          id: "comment-1",
        },
        "send-revision": { base: "Alpha", id: "comment-1", revision: 3 },
        "send-unread": { base: "Alpha", id: "comment-1", revision: null },
      },
      readable: { "send-ids": true, "send-revision": true, "send-unread": true },
      // The unread edit's first save read the revision; the reload sends what that save sent.
      reads: 1,
      // What each first save sent under its key, which the reload sent again under that key,
      // byte for byte.
      resent: {
        "send-ids": `${patched} ${JSON.stringify({ body: editBody, ...editSend.edit?.carried })}`,
        "send-revision": `${patched} ${JSON.stringify({ body: editBody, ...revisionOnly })}`,
        "send-unread": `${patched} ${JSON.stringify({ body: editBody, ...revisionOnly })}`,
      },
      restored: {
        "send-ids": { carried: editSend.edit?.carried, olderBuild: undefined },
        "send-revision": { carried: revisionOnly, olderBuild: undefined },
        "send-unread": { carried: undefined, olderBuild: undefined },
      },
    });
  } finally {
    getComment.mockRestore();
    commentRevision.mockRestore();
    send.mockRestore();
    tab.close();
  }
});

// A page takes up an edit an older page kept, and its read of the comment fails. The reader
// presses Check again in the composer while the page's storage refuses every write: the store
// reads the comment again for the write it holds, as Pending changes' Check again does, rather
// than making a send of its own in its place, so the record that page kept stays as it was kept.
// The page loaded next, with its storage back, takes the same edit up, and nothing is sent.
test("the composer's Check again of an edit an older page kept leaves that page's record whole while the storage refuses every write", async () => {
  const editComment = spyOn(api, "editComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const getComment = spyOn(api, "getComment")
    .mockRejectedValueOnce(new ApiError(503, { error: "The read failed" }))
    .mockRejectedValueOnce(new ApiError(503, { error: "The read failed again" }))
    .mockResolvedValue(commentRead("Alpha"));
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
      reads: getComment.mock.calls.length,
      reloaded:
        taken?.status === "refused" &&
        taken.refusal instanceof KeptEditNotHeldError &&
        taken.draft.draft.body === editBody &&
        taken.request.edit?.olderBuild === true
          ? "waits beside the comment, the reader's edit whole"
          : taken,
      saves: editComment.mock.calls.map(([, input]) => input),
    }).toEqual({
      checked: "KeptEditUncheckedError",
      failed: "KeptEditUncheckedError",
      keptAfterCheck: true,
      reloaded: "waits beside the comment, the reader's edit whole",
      // As the page took the edit up, at Check again, and after the reload.
      reads: 3,
      // The first save of the older page's own tab: none since.
      saves: [editPatch],
    });
  } finally {
    for (const page of pages) page.close();
    getComment.mockRestore();
    editComment.mockRestore();
  }
});

// The reader writes over an edit an older page kept, which waits beside the comment. Where the
// storage keeps the change, it is kept in place of that page's record, which goes, and a reload
// takes up the changed edit. Where the storage refuses it, the change is the page's alone: that
// page's record stays as it was kept, so a reload takes up the edit it holds, and nothing says the
// change was kept.
test("a change written over an edit an older page kept replaces that page's record only once the storage keeps the change", async () => {
  const editComment = spyOn(api, "editComment").mockReturnValue(
    Promise.withResolvers<Comment>().promise
  );
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead("Alpha"));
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
    expect({ ended, saves: editComment.mock.calls.map(([, input]) => input) }).toEqual({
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
      // The first save of each older page's own tab: none since.
      saves: [editPatch, editPatch],
    });
  } finally {
    for (const page of pages) page.close();
    getComment.mockRestore();
    editComment.mockRestore();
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

// A send pressed while the browser is offline is tried, not parked: its own retries wait out the
// network, it goes late at its deadline - where Stop trying is offered - and a host's hold on its
// name counts it the whole time (`useSending`), until it lands once the network is back.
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

// A send to a session belongs to that session, not the surface that made it: its live view and its
// Agents row read the session's sends from the one store, share its press-order line, and Retry or
// Discard from either acts on the same write. Two presses on the live view and one on the row go
// out in press order, each once, and the row's Retry of a refused live-view message is that
// message's.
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

// Stop trying on a late send lets the attempt in flight answer and makes none after it; the send
// is then refused stopped, and its Retry goes under the same key.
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

/** Answers every message to a session with `answer`, each attempt telling its request before
 *  anything goes out, as `api.createAgentMessage` does, so the store knows its key carried one;
 *  `keys` are the keys the attempts went under, in order. */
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

/** Dispatch down: an answer that is no verdict, so the send is tried again under its key. */
const down = () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));

/** No answer at all: the request is out, and the page goes before Dispatch answers it. */
const unanswered = () => Promise.withResolvers<Message>().promise;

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

// Stopped, the message may have been delivered: it is refused as stopped, in words that say so,
// and its Retry asks Dispatch again under the key its request went out under - the one the send
// records - which Dispatch answers with what that first request did.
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

// A reload that interrupted a message after its request went out leaves it as unknown as one the
// reader stopped: pressed longer ago than a page makes one again on its own, it comes back
// refused as stopped, in the same words - never as not sent - and its Retry goes under its key.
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

// A message waiting its turn behind another to the same session has sent nothing when a reload
// comes. Pressed longer ago than a page makes one again on its own, it alone comes back not sent,
// in a message's words and with what its Retry does, on its turn too; nothing of it went out.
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
      // The send ahead of it went out, so it comes back not confirmed, never not sent.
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

// W51. A message the person's sign-out in another tab holds says so on its pending turn, and its
// trying goes on once that tab's hold lifts.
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

// A message under a key Dispatch has forgotten is never sent under it again. The key counts
// only once something has gone out under it - this attempt tells its request as
// `api.createAgentMessage` does, then ends without Dispatch's verdict - so the attempt that
// would follow is the one the spent key stops: the pending turn says so in the refusal's own
// words - a Retry of it is a new message, which can be delivered a second time - and offers
// Retry and Discard, as a stopped send's turn does.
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
      // The first attempt ended without Dispatch's verdict, so the send waits its first backoff;
      // the attempt the spent key stops is the one after that wait.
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
    const ahead = Promise.withResolvers<Message>();
    const keys: string[] = [];
    const sendKey = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 2 * SEND_DEADLINE_MS);
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (sessionID, input, bounds) => {
        // Every attempt tells its request before anything goes out, as `api.createAgentMessage`
        // does: that is how the key is known to have carried one.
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
      // Dispatch forgets the key while the Retry waits its turn behind `Ahead`.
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
