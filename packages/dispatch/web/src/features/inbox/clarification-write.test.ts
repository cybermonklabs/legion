import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { signedInClient } from "../../__tests__/reloaded-write";
import { ApiError } from "../../api/client";
import { discardWrite } from "../writes/discard-write";
import "../writes/kinds";
import { writesOf } from "../writes/useWrites";
import { plainWrite } from "../writes/write-kind";
import type { Writes } from "../writes/write-store";
import {
  answerDraft,
  answerDraftsSignedIn,
  markAnswerReply,
  resetAnswerDrafts,
  setAnswerDraft,
  useAnswerReply,
} from "./answer-drafts";

const ASK = "ask-with-no-form";
const WORDS = "Which region?";

function draftReply(): string | undefined {
  const { result, unmount } = renderHook(() => useAnswerReply(ASK));
  unmount();
  return result.current;
}

async function replied(answer: () => Promise<unknown>): Promise<Writes> {
  const writes = writesOf(signedInClient());
  resetAnswerDrafts();
  answerDraftsSignedIn("alice");
  setAnswerDraft(ASK, WORDS);
  markAnswerReply(ASK, WORDS);
  await writes
    .run({
      detail: null,
      kind: plainWrite,
      label: "Reply",
      made: "sent",
      method: "POST",
      presentation: "indicator",
      subject: `clarification:${ASK}`,
      write: (bounds) => {
        bounds.sent?.({
          body: { ask_id: ASK, body: WORDS },
          method: "POST",
          path: "/api/v1/issues/CORE-1/comments",
        });
        return answer();
      },
    })
    .catch(() => undefined);
  return writes;
}

test("an ask reply that lands while no form of its ask is drawn leaves no words in the answer box", async () => {
  const writes = await replied(() => Promise.resolve({}));
  try {
    expect({ reply: draftReply(), text: answerDraft(ASK) }).toEqual({
      reply: undefined,
      text: "",
    });
  } finally {
    writes.clear();
  }
});

test("Discard on a refused ask reply leaves its words in the answer box as an answer", async () => {
  const writes = await replied(() =>
    Promise.reject(new ApiError(422, { code: "COMMENT_INVALID", error: "no" }))
  );
  try {
    const refused = writes.rows().find((write) => write.status === "refused");
    if (refused === undefined) throw new Error("no refused ask reply");
    expect(draftReply()).toBe(WORDS);
    expect(discardWrite(writes, refused)).toBe(true);
    expect({ reply: draftReply(), text: answerDraft(ASK) }).toEqual({
      reply: "",
      text: WORDS,
    });
  } finally {
    writes.clear();
  }
});
