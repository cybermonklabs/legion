import { expect, test } from "bun:test";

import { specFormRefusal } from "../../__tests__/spec-form-fixture";
import { ApiError } from "../../api/client";
import { leftOpenBy } from "../writes/keyed-write";
import { refusalFrom } from "../writes/write-storage";
import { answerFailure, takeBackFailure } from "./answer-failure";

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
    plain: "This ask was already answered, so your answer was not saved.",
  },
  {
    after: "This ask was closed, so the last try was not saved.",
    code: "ASK_RESOLVED",
    plain: "This ask was closed, so your answer was not saved.",
  },
  {
    after: "The last try was not saved, because the question changed.",
    code: "ASK_EDITED",
    plain: "Your answer was not saved, because the question changed.",
  },
  { after: "the document is too large", code: "CAP_EXCEEDED" },
  {
    after: `${specFormRefusal().refusal}\nTo send these findings to the author, choose Answer.`,
    code: "SPEC_FORM",
  },
])("$code offers no Retry, and after a doubt says both", ({ after, code, plain = after }) => {
  const error =
    code === "SPEC_FORM"
      ? specFormRefusal()
      : new ApiError(409, { code, error: "the document is too large" });
  expect(answerFailure({ error, method: "POST" })).toEqual({ message: plain, retryable: false });
  expect(answerFailure({ error: leftOpenBy(error, "elsewhere"), method: "POST" })).toEqual({
    message: `${DOUBT} ${after}`,
    retryable: false,
  });
});

test("findings name Answer as the next step only while Request changes is chosen", () => {
  const error = specFormRefusal();
  expect(answerFailure({ asksChanges: false, error, method: undefined }).message).toBe(
    error.refusal ?? ""
  );
});

test("findings that main's build kept with their message alone are said by that message", () => {
  const { message } = specFormRefusal();
  const stored = refusalFrom(
    { code: "SPEC_FORM", kind: "api", message, status: 422 },
    "a-key",
    { method: "POST", path: "/api/v1/asks/ask-1/answer" },
    Date.now()
  );
  expect(answerFailure({ error: stored, method: "POST" })).toEqual({ message, retryable: false });
});

test.each([
  [403, "NOT_ANSWERER", "Only the person who answered can take back this answer."],
  [409, "ASK_RESOLVED", "This ask was closed, so its answer stands."],
  [409, "ISSUE_CLOSED", "This ask's issue is closed, so its answer stands."],
  [409, "ASK_ANSWER_CHANGED", "The answer changed since you opened it; here is the current one."],
] as const)("a take-back refused %i %s says why", (status, code, reason) => {
  const error = new ApiError(status, { code, error: "refused" });
  expect(takeBackFailure({ error, method: "PUT" }).message).toBe(reason);
});
