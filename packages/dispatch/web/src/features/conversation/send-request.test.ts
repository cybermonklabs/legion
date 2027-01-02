import { beforeAll, expect, spyOn, test } from "bun:test";

import { ApiError, api, commentBodyRequest, isPreconditionFailed } from "../../api/client";
import { draftParties } from "../refs/draft-party-markdown";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendExpiredError, SendInterruptedError, SendStoppedError } from "../writes/keyed-write";
import { keptRefusal, refusalFrom } from "../writes/write-storage";
import { pickedDeliveryOf } from "./composer-request";
import {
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

test("a picked way of delivery holds only while the refused send is unedited", () => {
  expect(pickedDeliveryOf(refused, () => shown())).toBe("aside");
  expect(pickedDeliveryOf(refused, () => shown({ body: "Status please, now" }))).toBeUndefined();
  expect(pickedDeliveryOf(undefined, () => shown())).toBeUndefined();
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
  const anew = refusalFrom(
    keptRefusal(new SendInterruptedError()),
    refused.sendKey,
    null,
    Date.now(),
    "elsewhere"
  );
  expect({
    anewMessage: sameAddressSendNote(refused, anew),
    comment: sameAddressSendNote(comment, stopped),
    expiredComment: sameAddressSendNote(comment, expired),
    expiredMessage: sameAddressSendNote(refused, expired),
    message: sameAddressSendNote(refused, stopped),
  }).toEqual({
    anewMessage:
      "Sending this text again makes a new message. If the first message arrived, the same text " +
      "can be delivered twice. If you close this dialog without discarding, find this send in " +
      "the recipient's session.",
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
        stopped: error instanceof SendStoppedError ? error.message : undefined,
      })
    );
  try {
    saveCommentBody.mockResolvedValueOnce({ saved: true });
    const landed = await ended(sendAttempt(sent, null)({ key: sent.sendKey }));
    saveCommentBody.mockRejectedValueOnce(stale);
    getCommentBody.mockResolvedValueOnce(answer(" Beta "));
    const lostAnswer = await ended(sendAttempt(sent, null)({ key: sent.sendKey }));
    saveCommentBody.mockRejectedValueOnce(stale);
    getCommentBody.mockResolvedValueOnce(answer("Gamma"));
    const otherSave = await ended(sendAttempt(sent, null)({ key: sent.sendKey }));
    saveCommentBody.mockRejectedValueOnce(stale);
    getCommentBody.mockRejectedValueOnce(new Error("down"));
    const readFailed = await ended(sendAttempt(sent, null)({ key: sent.sendKey }));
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
      otherSave: { refused: true, stopped: undefined },
      readFailed: {
        refused: false,
        stopped:
          "Dispatch has not confirmed this change: it may have been made. Retry sends it again. " +
          "If you retry within 24 hours of the first try, Dispatch makes this change only once. " +
          "After 24 hours, a Retry is a new write, so check first that nobody has made a newer " +
          "change.",
      },
      reads: 3,
      saves: [request, request, request, request],
    });
  } finally {
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit's Retry after Stop trying keeps its key and If-Match while its text is the same, and other text goes under a new key", () => {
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
  const changed = { ...readSince, draft: { body: "Gamma", replacement: "" } };
  const anew = requestFor(stopped, new SendStoppedError(), changed);
  expect(anew).toEqual({ ...changed, sendKey: anew.sendKey });
  expect(anew.sendKey).not.toBe(stopped.sendKey);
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
    await sendAttempt(sent, null)(bounds);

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
    await sendAttempt(
      {
        ...refused,
        draft: { body, replacement: "" },
        owner: { issueKey: "CORE-1", kind: "issue" },
        pickedDelivery: "aside",
      },
      null
    )({ key: "send-1" });
    expect(createComment.mock.calls).toStrictEqual([
      ["CORE-1", { anchor: undefined, body, delivery: "aside" }, { key: "send-1" }],
    ]);
  } finally {
    createComment.mockRestore();
  }
});

test("an address quoted on the line of /btw is no recipient, and the comment asks for a delivery only if its own words name one", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  try {
    const quote = "> dispatch://agent/quoted-session asked for this.\n\n";
    const unaddressed = `${quote}Any objection?`;
    const addressed = `${quote}[@Planner](dispatch://agent/planner-session) any objection?`;
    for (const body of [unaddressed, addressed]) {
      await sendAttempt(
        {
          ...refused,
          draft: { body: `/btw ${body}`, replacement: "" },
          owner: { issueKey: "CORE-1", kind: "issue" },
          pickedDelivery: undefined,
        },
        null
      )({ key: "send-1" });
    }
    expect(createComment.mock.calls.map(([, input]) => input)).toStrictEqual([
      { anchor: undefined, body: unaddressed },
      { anchor: undefined, body: addressed, delivery: "btw" },
    ]);
    expect(draftParties(`/btw ${unaddressed}`).targets).toEqual([]);
    expect(draftParties(`/btw ${addressed}`).targets).toEqual(["session:planner-session"]);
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
    await sendAttempt(reply("ask"), null)({ key: "send-ask" });
    await sendAttempt(reply("comment"), null)({ key: "send-comment" });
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

test("an ask's question goes as written", async () => {
  const createAsk = spyOn(api, "createAsk").mockResolvedValue(undefined as never);
  try {
    for (const body of [CODE, LIST]) {
      await sendAttempt(
        {
          ...refused,
          draft: { body, replacement: "" },
          kind: "ask",
          owner: { issueKey: "CORE-1", kind: "issue" },
          pickedDelivery: undefined,
        },
        null
      )({ key: "send-ask" });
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
