export const AGENT_LIST_REFILLING = "The agent list is refilling. Try again in a moment.";
export const COPIED_TEXT = "Copied";
export const COPY_FAILED_SELECT_TEXT = "Copy failed - select the text";
export const COPY_FAILED_PREFIX = "Copy failed - ";
export const RETRY_TEXT = "Retry";

export function copyFailedText(label: string): string {
  return `${COPY_FAILED_PREFIX}${label}`;
}

/** A message displayed as supplied by the server or by the host that owns the region. */
export function suppliedMessage(reason: string): string {
  return reason;
}

/** The card and the issue page use the same name for each way an ask closed. */
export const ASK_RESOLUTION_WORDS = {
  declined: "Declined",
  resolved: "Resolved",
  retracted: "Retracted",
  withdrawn: "Withdrawn",
} as const;

/** The Inbox's dimension filters supply no error state to MultiSelect. */
export const NO_ANNOUNCEMENT = "";
