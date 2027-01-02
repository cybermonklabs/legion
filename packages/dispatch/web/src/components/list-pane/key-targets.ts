export function usable(selector: string): string {
  return `${selector}:not([aria-disabled="true"], :disabled)`;
}

export const APPROVE_MARK = { "data-approval-request-approve": "" } as const;
export const APPROVE_SELECTOR = "[data-approval-request-approve]";
export const APPROVE_READING_MARK = { ...APPROVE_MARK, "data-approval-reading": "" } as const;
export const APPROVAL_READING_SELECTOR = "[data-approval-reading]";

export const REQUEST_CHANGES_MARK = { "data-ask-request-changes": "" } as const;
export const REQUEST_CHANGES_SELECTOR = "[data-ask-request-changes]";
