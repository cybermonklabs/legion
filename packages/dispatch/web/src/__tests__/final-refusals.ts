import { ApiError } from "../api/client";
import { specFormRefusal } from "./spec-form-fixture";

const refused = (status: number, code: string) => () =>
  new ApiError(status, { code, error: `Dispatch answers ${code}` });

export const FINAL_REFUSALS: readonly {
  readonly code: string;
  readonly refusal: () => ApiError;
}[] = [
  ...(
    [
      [409, "ALREADY_ACTIONED"],
      [409, "ASK_ANSWER_CHANGED"],
      [409, "ASK_ANSWERED"],
      [409, "ASK_APPROVAL_REVIEW"],
      [409, "ASK_CLOSED"],
      [409, "ASK_EDITED"],
      [409, "ASK_NOT_DECLINABLE"],
      [409, "ASK_NOT_OPEN"],
      [409, "ASK_RESOLVED"],
      [413, "CAP_EXCEEDED"],
      [400, "INVALID_ANSWER"],
      [400, "INVALID_ASK_BLOCK"],
      [400, "INVALID_MARKDOWN"],
      [400, "INVALID_OP"],
      [409, "ISSUE_CLOSED"],
      [403, "NOT_ANSWERER"],
      [409, "POSSIBLE_DUPLICATE"],
      [409, "PRECONDITION_FAILED"],
      [400, "PROJECTS_REQUIRED"],
      [400, "SNOOZE_INPUT"],
      [400, "TOKEN_PROJECTS_INPUT"],
    ] as const
  ).map(([status, code]) => ({ code, refusal: refused(status, code) })),
  { code: "SPEC_FORM", refusal: specFormRefusal },
];
