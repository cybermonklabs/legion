import { ApiError, apiErrorCodeIn } from "../../api/client";

export const NEWER_WORDS_IN_ROW = "NEWER_WORDS_IN_ROW";

const CONFLICT_WORDS: Readonly<Record<string, string>> = {
  ADVANCES_REVISION: "Not saved because another person changed it",
  ANSWER_NOT_CURRENT: "Not saved because a newer answer replaced the one it was for",
  [NEWER_WORDS_IN_ROW]: "Not saved because newer words stand in the row",
  PRIORITY_CHANGED: "Not saved because another person changed it",
  PRIORITY_EXISTS: "Not saved because a priority with that id already exists",
  REVIEW_VERSION_MOVED: "Not saved because a newer version of the document was saved",
};

const CONFLICT_CODES: ReadonlySet<string> = new Set(Object.keys(CONFLICT_WORDS));

export function isConflict(refusal: unknown): refusal is ApiError {
  return apiErrorCodeIn(refusal, CONFLICT_CODES) && refusal.status === 409;
}

export function isApprovalReviewMoved(refusal: unknown): boolean {
  return (
    refusal instanceof ApiError && refusal.status === 409 && refusal.code === "REVIEW_VERSION_MOVED"
  );
}

export function conflictWords(
  refusal: unknown,
  needsFreshApprovalReviews = false
): string | undefined {
  if (needsFreshApprovalReviews && isApprovalReviewMoved(refusal)) {
    return "Not saved because the approval or its document reviews changed";
  }
  return isConflict(refusal) ? CONFLICT_WORDS[refusal.code ?? ""] : undefined;
}
