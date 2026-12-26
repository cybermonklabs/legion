import { TEST_HOOKS } from "../api/query-activity";

declare global {
  interface Window {
    __inboxReviewDiagnostic?: (kind: string, detail?: unknown) => void;
  }
}

export function noteInboxReview(kind: string, detail?: unknown): void {
  if (TEST_HOOKS) window.__inboxReviewDiagnostic?.(kind, detail);
}
