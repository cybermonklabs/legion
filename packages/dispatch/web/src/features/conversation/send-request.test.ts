import { beforeAll, expect, spyOn, test } from "bun:test";

import {
  ApiError,
  api,
  commentBodyRequest,
  isPreconditionFailed,
  type WriteRequest,
} from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendExpiredError, SendInterruptedError, SendStoppedError } from "../writes/keyed-write";
import { type ComposerSend, composerSend } from "./held-sends";
import {
  checkKeptEdit,
  KeptEditNotHeldError,
  KeptEditUncheckedError,
  readsAs,
  requestFor,
  type SentEdit,
  type SentRequest,
  sameAddressSendNote,
  saveCommentEdit,
  sendAttempt,
} from "./send-request";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const refused: SentRequest = {
  anchor: undefined,
  ask: { multiple: false, options: [], urgency: "med" },
  draft: { body: "Status please", replacement: "" },
  edit: undefined,
  kind: "comment",
  owner: { kind: "session", sessionId: "planner-session" },
  pickedDelivery: "aside",
  plainDelivery: "steer",
  replyTo: null,
  sendKey: "send-1",
};

function shown(draft: Partial<SentRequest["draft"]> = {}): Omit<SentRequest, "sendKey"> {
  const { sendKey: _key, pickedDelivery: _picked, ...rest } = refused;
  return { ...rest, draft: { ...refused.draft, ...draft } };
}

const verdict = new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" });

function heldTo(etag: string): SentEdit {
  return {
    base: "Alpha",
    blocks: undefined,
    id: "comment-1",
    ifMatch: etag,
    save: saveCommentEdit,
  };
}

test("an unedited Retry after Stop trying or an interrupted reload is the refused request, key and all", () => {
  for (const refusal of [new SendStoppedError(), new SendInterruptedError()]) {
    expect(requestFor(refused, refusal, shown())).toBe(refused);
  }
});

test("an edited Retry after Stop trying keeps the key only while the wire message is the same", () => {
  const stopped = new SendStoppedError();
  const sameWire = requestFor(refused, stopped, {
    ...shown({ replacement: "The replacement it would suggest" }),
    pickedDelivery: "aside",
  });
  expect(sameWire.sendKey).toBe("send-1");

  const otherWords = requestFor(refused, stopped, shown({ body: "Status please, now" }));
  expect(otherWords.sendKey).not.toBe("send-1");
  expect(otherWords.draft.body).toBe("Status please, now");
});

test("a Retry after Dispatch's refusal goes under a new key, unedited or not", () => {
  const unedited = requestFor(refused, verdict, shown());
  expect(unedited.sendKey).not.toBe("send-1");
  expect({ ...unedited, sendKey: "send-1" }).toEqual(refused);

  const edited = requestFor(refused, verdict, shown({ body: "Status please, now" }));
  expect(edited.sendKey).not.toBe("send-1");
  expect(edited.pickedDelivery).toBeUndefined();
});

test("a comment's Retry after Dispatch's refusal is the request the composer shows now", () => {
  const comment: SentRequest = {
    ...refused,
    owner: { issueKey: "CORE-1", kind: "issue" },
    pickedDelivery: undefined,
  };
  const next = { ...shown(), owner: comment.owner, plainDelivery: "aside" as const };
  const retried = requestFor(comment, verdict, next);
  expect(retried.plainDelivery).toBe("aside");
  expect(retried.sendKey).not.toBe("send-1");
  expect(requestFor(undefined, undefined, next).sendKey).not.toBe("send-1");
});

test("an earlier Compose send says what sending it again does in its kind's words: a comment posted, a message delivered", () => {
  const comment: SentRequest = { ...refused, owner: { issueKey: "CORE-1", kind: "issue" } };
  const stopped = new SendStoppedError();
  const expired = new SendExpiredError();
  expect({
    comment: sameAddressSendNote(comment, stopped),
    expiredComment: sameAddressSendNote(comment, expired),
    expiredMessage: sameAddressSendNote(refused, expired),
    message: sameAddressSendNote(refused, stopped),
  }).toEqual({
    comment:
      "Send this exact text here within 24 hours of the first attempt to reuse the original key. " +
      "After that, sending it again makes a new comment. If the first comment was posted, the same " +
      "text can be posted twice. If you close this dialog without discarding, find this send in " +
      "Pending changes.",
    expiredComment:
      "Its key has already expired (24 hours old or more). Sending this text again makes a new " +
      "comment. If the first comment was posted, the same text can be posted twice. If you close " +
      "this dialog without discarding, find this send in Pending changes.",
    expiredMessage:
      "Its key has already expired (24 hours old or more). Sending this text again makes a new " +
      "message. If the first message arrived, the same text can be delivered twice. If you close " +
      "this dialog without discarding, find this send in the recipient's session.",
    message:
      "Send this exact text here within 24 hours of the first attempt to reuse the original key. " +
      "After that, sending it again makes a new message. If the first message arrived, the same " +
      "text can be delivered twice. If you close this dialog without discarding, find this send in " +
      "the recipient's session.",
  });
});

test("an edit an older build kept only reads the comment, and a press over it is a new save held to the editor's read", async () => {
  const answer = (body: string) => ({
    answer: { blocks: [], body, id: "comment-1", indexed: false },
    etag: '"4"',
  });
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(undefined);
  const getCommentBody = spyOn(api, "getCommentBody");
  const kept: SentRequest = {
    ...refused,
    draft: { body: "Beta", replacement: "" },
    edit: { base: "Alpha", id: "comment-1", olderBuild: true, save: saveCommentEdit },
    owner: { issueKey: "CORE-1", kind: "issue" },
    pickedDelivery: undefined,
  };
  const takenUp: ComposerSend = {
    draft: { ask: kept.ask, draft: kept.draft },
    mutationKey: ["comment-edit", "comment-1"],
    request: kept,
    restored: true,
    rowKey: kept.sendKey,
  };
  const oldRoute: WriteRequest = {
    body: { body: "Beta" },
    method: "PATCH",
    path: "/api/v1/comments/comment-1",
  };
  const { sendKey: _key, ...shownEdit } = kept;
  const composed: Omit<SentRequest, "sendKey"> = {
    ...shownEdit,
    edit: heldTo('"4"'),
  };
  const attempt = composerSend.resume?.(takenUp, oldRoute);
  if (attempt === undefined) throw new Error("expected the store to make the kept edit");
  const attemptKept = () =>
    attempt({ key: "send-2" }).then(
      (value) => ({ made: value }),
      (error: unknown) => ({
        notHeld: error instanceof KeptEditNotHeldError,
        unchecked: error instanceof KeptEditUncheckedError,
      })
    );
  try {
    getCommentBody.mockResolvedValueOnce(answer("Alpha"));
    const notHeld = await attemptKept();
    getCommentBody.mockRejectedValueOnce(new Error("down"));
    const unchecked = await attemptKept();
    getCommentBody.mockResolvedValueOnce(answer("Beta\r\n"));
    const made = await attemptKept();
    const presses = [
      new KeptEditNotHeldError(),
      new KeptEditUncheckedError(new Error("down")),
      new SendStoppedError(),
    ].map((refusal) => requestFor(kept, refusal, composed));
    const [taken] = presses;
    if (taken === undefined) throw new Error("expected the press over the kept edit");
    await sendAttempt(taken)({ key: taken.sendKey });
    expect({
      attempts: [notHeld, unchecked, made],
      keys: presses.map((press) => press.sendKey === "send-1"),
      presses: presses.map(({ sendKey: _sendKey, ...press }) => press),
      reads: getCommentBody.mock.calls.length,
      saves: saveCommentBody.mock.calls.map(([request]) => request),
    }).toEqual({
      attempts: [
        { notHeld: true, unchecked: false },
        { notHeld: false, unchecked: true },
        { made: answer("Beta\r\n").answer },
      ],
      keys: [false, false, false],
      presses: [composed, composed, composed],
      reads: 3,
      saves: [commentBodyRequest("comment-1", { body: "Beta" }, '"4"')],
    });
  } finally {
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("a save of an edit is a PUT held to its If-Match, and a stale If-Match reads the comment to tell a lost answer from another save", async () => {
  const stale = new ApiError(409, { code: "PRECONDITION_FAILED", error: "stale If-Match" });
  const answer = (body: string) => ({
    answer: { blocks: [], body, id: "comment-1", indexed: false },
    etag: '"5"',
  });
  const saveCommentBody = spyOn(api, "saveCommentBody");
  const getCommentBody = spyOn(api, "getCommentBody");
  const sent: SentRequest = {
    ...refused,
    draft: { body: " Beta ", replacement: "" },
    edit: {
      base: "Alpha",
      blocks: [{ from: 0, id: "b1" }],
      id: "comment-1",
      ifMatch: '"4"',
      save: saveCommentEdit,
    },
    owner: { issueKey: "CORE-1", kind: "issue" },
    pickedDelivery: undefined,
  };
  const ended = (pending: Promise<unknown>) =>
    pending.then(
      (value) => ({ made: value }),
      (error: unknown) => ({
        refused: isPreconditionFailed(error),
        stopped: error instanceof SendStoppedError,
      })
    );
  try {
    saveCommentBody.mockResolvedValueOnce({ saved: true });
    const landed = await ended(sendAttempt(sent)({ key: sent.sendKey }));
    saveCommentBody.mockRejectedValueOnce(stale);
    getCommentBody.mockResolvedValueOnce(answer(" Beta "));
    const lostAnswer = await ended(sendAttempt(sent)({ key: sent.sendKey }));
    saveCommentBody.mockRejectedValueOnce(stale);
    getCommentBody.mockResolvedValueOnce(answer("Gamma"));
    const otherSave = await ended(sendAttempt(sent)({ key: sent.sendKey }));
    saveCommentBody.mockRejectedValueOnce(stale);
    getCommentBody.mockRejectedValueOnce(new Error("down"));
    const readFailed = await ended(sendAttempt(sent)({ key: sent.sendKey }));
    const request = commentBodyRequest(
      "comment-1",
      { blocks: [{ from: 0, id: "b1" }], body: " Beta " },
      '"4"'
    );
    expect({
      landed,
      lostAnswer,
      otherSave,
      readFailed,
      reads: getCommentBody.mock.calls.length,
      saves: saveCommentBody.mock.calls.map(([made]) => made),
    }).toEqual({
      landed: { made: { saved: true } },
      lostAnswer: { made: answer(" Beta ").answer },
      otherSave: { refused: true, stopped: false },
      readFailed: { refused: false, stopped: true },
      reads: 3,
      saves: [request, request, request, request],
    });
  } finally {
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit's unedited Retry after Stop trying keeps the If-Match its press read", () => {
  const stopped: SentRequest = {
    ...refused,
    draft: { body: "Beta", replacement: "" },
    edit: heldTo('"4"'),
    owner: { issueKey: "CORE-1", kind: "issue" },
    pickedDelivery: undefined,
  };
  const { sendKey: _key, ...shownEdit } = stopped;
  const readSince: Omit<SentRequest, "sendKey"> = {
    ...shownEdit,
    edit: heldTo('"5"'),
  };
  expect(requestFor(stopped, new SendStoppedError(), readSince)).toBe(stopped);
});

test("a comment on a statement is sent with its quote and no occurrence", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  try {
    const quote = "The box stays at the foot of the screen while the outline scrolls.";
    const sent: SentRequest = {
      ...refused,
      draft: { body: "Even on a phone?", replacement: "" },
      owner: { issueKey: "CORE-1", kind: "issue" },
      pickedDelivery: undefined,
      statement: { artifact: "core-1-spec", quote, row: "core-1-spec#b-r1" },
    };
    const bounds = { key: sent.sendKey };
    await sendAttempt(sent)(bounds);

    expect(createComment.mock.calls).toStrictEqual([
      ["CORE-1", { anchor: { artifact: "core-1-spec", quote }, body: "Even on a phone?" }, bounds],
    ]);
  } finally {
    createComment.mockRestore();
  }
});

test("an explicit comment mode leaves a delivery command in the body", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  try {
    const body = "/btw [@Planner](dispatch://agent/planner-session) Check the cache.";
    await sendAttempt({
      ...refused,
      draft: { body, replacement: "" },
      owner: { issueKey: "CORE-1", kind: "issue" },
      pickedDelivery: "aside",
    })({ key: "send-1" });
    expect(createComment.mock.calls).toStrictEqual([
      ["CORE-1", { anchor: undefined, body, delivery: "aside" }, { key: "send-1" }],
    ]);
  } finally {
    createComment.mockRestore();
  }
});

test("a reply under an ask names the ask by ask_id and no reply_to, and a reply to a comment names reply_to", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  try {
    const reply = (parentKind: "ask" | "comment"): SentRequest => ({
      ...refused,
      owner: { issueKey: "CORE-1", kind: "issue" },
      pickedDelivery: undefined,
      replyTo: {
        actor: { id: "alice", kind: "user" },
        excerpt: "",
        id: `${parentKind}-1`,
        parentKind,
      },
    });
    await sendAttempt(reply("ask"))({ key: "send-ask" });
    await sendAttempt(reply("comment"))({ key: "send-comment" });
    expect(createComment.mock.calls.map(([issueKey, input]) => [issueKey, input])).toStrictEqual([
      ["CORE-1", { ask_id: "ask-1", body: "Status please" }],
      ["CORE-1", { body: "Status please", reply_to: "comment-1" }],
    ]);
  } finally {
    createComment.mockRestore();
  }
});

const CODE = "\n    code\n1) b  \n";
const LIST = "   - a\n   - b";

test("a save of an edit sends its text as written", async () => {
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(undefined);
  try {
    for (const body of [CODE, LIST]) {
      const sent: SentRequest = {
        ...refused,
        draft: { body, replacement: "" },
        edit: heldTo('"4"'),
        owner: { issueKey: "CORE-1", kind: "issue" },
        pickedDelivery: undefined,
      };
      await sendAttempt(sent)({ key: sent.sendKey });
    }
    expect(saveCommentBody.mock.calls.map(([request]) => request)).toEqual([
      commentBodyRequest("comment-1", { body: CODE }, '"4"'),
      commentBodyRequest("comment-1", { body: LIST }, '"4"'),
    ]);
  } finally {
    saveCommentBody.mockRestore();
  }
});

test("an ask's question goes as written", async () => {
  const createAsk = spyOn(api, "createAsk").mockResolvedValue(undefined as never);
  try {
    for (const body of [CODE, LIST]) {
      await sendAttempt({
        ...refused,
        draft: { body, replacement: "" },
        kind: "ask",
        owner: { issueKey: "CORE-1", kind: "issue" },
        pickedDelivery: undefined,
      })({ key: "send-ask" });
    }
    expect(createAsk.mock.calls.map(([issueKey, input]) => [issueKey, input.question])).toEqual([
      ["CORE-1", CODE],
      ["CORE-1", LIST],
    ]);
  } finally {
    createAsk.mockRestore();
  }
});

test("a comment reads as an edit only where the two are the same text with line feeds alone", () => {
  expect({
    asWritten: readsAs(CODE, CODE),
    crlf: readsAs("Alpha\r\n\r\nBeta", "Alpha\n\nBeta"),
    indented: readsAs("new", "    new"),
    lineFeedAtEnd: readsAs("new", "new\n"),
  }).toEqual({ asWritten: true, crlf: true, indented: false, lineFeedAtEnd: false });
});

test("an older build's kept edit is held where the comment is that edit trimmed, and refused where it is another body", async () => {
  const answer = (body: string) => ({
    answer: { blocks: [], body, id: "comment-1", indexed: false },
    etag: '"4"',
  });
  const getCommentBody = spyOn(api, "getCommentBody");
  const checked = (body: string) => {
    getCommentBody.mockResolvedValueOnce(answer(body));
    return checkKeptEdit("comment-1", "    new\n")().then(
      (made) => ({ made }),
      (error: unknown) => ({ notHeld: error instanceof KeptEditNotHeldError })
    );
  };
  try {
    expect({ held: await checked("new"), other: await checked("old") }).toEqual({
      held: { made: answer("new").answer },
      other: { notHeld: true },
    });
  } finally {
    getCommentBody.mockRestore();
  }
});
