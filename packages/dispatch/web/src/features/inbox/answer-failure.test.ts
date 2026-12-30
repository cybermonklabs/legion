import { expect, test } from "bun:test";

import { specFormRefusal } from "../../__tests__/spec-form-fixture";
import { ApiError } from "../../api/client";
import { leftOpenBy } from "../writes/keyed-write";
import { answerFailure } from "./answer-failure";

const DOUBT = "Dispatch has not confirmed your answer: it may have been saved.";

test.each([
  {
    after: "The answer changed since you opened it; here is the current one.",
    code: "ASK_ANSWER_CHANGED",
  },
  { after: "Only the person who answered can change this answer.", code: "NOT_ANSWERER" },
  {
    after: "An approval is a review; record a new review on the document.",
    code: "ASK_APPROVAL_REVIEW",
  },
  {
    after: "This ask was already answered, so the last try was not saved.",
    code: "ASK_CLOSED",
  },
  { after: "This ask was closed, so the last try was not saved.", code: "ASK_RESOLVED" },
  { after: "The last try was not saved, because the question changed.", code: "ASK_EDITED" },
  { after: "the document is too large", code: "CAP_EXCEEDED" },
  {
    after: `${specFormRefusal().refusal}\nTo send these findings to the author, choose Answer.`,
    code: "SPEC_FORM",
  },
])("after a doubt, $code says both and offers no Retry", ({ after, code }) => {
  const error =
    code === "SPEC_FORM"
      ? specFormRefusal()
      : new ApiError(409, { code, error: "the document is too large" });
  const decided = answerFailure({ error, method: "POST" });
  expect(decided.retryable).toBe(false);
  expect(decided.message).not.toContain(DOUBT);
  expect(answerFailure({ error: leftOpenBy(error, "elsewhere"), method: "POST" })).toEqual({
    message: `${DOUBT} ${after}`,
    retryable: false,
  });
});
