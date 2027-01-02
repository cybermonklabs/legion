import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { signedInClient } from "../../__tests__/reloaded-write";
import { ApiError } from "../../api/client";
import { discardWrite } from "../writes/discard-write";
import "../../writes.generated";
import { writesOf } from "../writes/useWrites";
import { plainWrite } from "../writes/write-kind";
import type { Writes } from "../writes/write-store";
import {
  answerDraft,
  answerDraftsSignedIn,
  markAnswerQuestionBack,
  resetAnswerDrafts,
  setAnswerDraft,
  useAnswerQuestionBack,
} from "./answer-drafts";

const ASK = "ask-with-no-form";
const WORDS = "Which region?";

function questionBack(): string | undefined {
  const { result, unmount } = renderHook(() => useAnswerQuestionBack(ASK));
  unmount();
  return result.current;
}

async function askedBack(answer: () => Promise<unknown>): Promise<Writes> {
  const writes = writesOf(signedInClient());
  resetAnswerDrafts();
  answerDraftsSignedIn("alice");
  setAnswerDraft(ASK, WORDS);
  markAnswerQuestionBack(ASK, WORDS);
  await writes
    .run({
      detail: null,
      kind: plainWrite,
      label: "Question back",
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

test("a question back that lands while no form of its ask is drawn leaves no words in the answer box", async () => {
  const writes = await askedBack(() => Promise.resolve({}));
  try {
    expect({ questionBack: questionBack(), text: answerDraft(ASK) }).toEqual({
      questionBack: undefined,
      text: "",
    });
  } finally {
    writes.clear();
  }
});

test("Discard on a refused question back leaves its words in the answer box as an answer", async () => {
  const writes = await askedBack(() =>
    Promise.reject(new ApiError(422, { code: "COMMENT_INVALID", error: "no" }))
  );
  try {
    const refused = writes.rows().find((write) => write.status === "refused");
    if (refused === undefined) throw new Error("no refused question back");
    expect(questionBack()).toBe(WORDS);
    expect(discardWrite(writes, refused)).toBe(true);
    expect({ questionBack: questionBack(), text: answerDraft(ASK) }).toEqual({
      questionBack: "",
      text: WORDS,
    });
  } finally {
    writes.clear();
  }
});
