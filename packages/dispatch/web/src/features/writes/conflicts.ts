import { ApiError, apiErrorCodeIn } from "../../api/client";

const CONFLICT_WORDS: Readonly<Record<string, string>> = {
  ADVANCES_REVISION: "Not saved because another person changed it",
  PRIORITY_CHANGED: "Not saved because another person changed it",
  PRIORITY_EXISTS: "Not saved because a priority with that id already exists",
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

export function conflictWords(refusal: unknown): string | undefined {
  if (isApprovalReviewMoved(refusal))
    return "Not saved because the approval or its document reviews changed";
  return isConflict(refusal) ? CONFLICT_WORDS[refusal.code ?? ""] : undefined;
}
