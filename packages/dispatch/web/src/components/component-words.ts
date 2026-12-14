export const AGENT_LIST_REFILLING = "The agent list is refilling. Try again in a moment.";
export const COPIED_TEXT = "Copied";
export const COPY_FAILED_SELECT_TEXT = "Copy failed - select the text";
export const COPY_FAILED_PREFIX = "Copy failed - ";
export const RETRY_TEXT = "Retry";

/** The word for each way an ask is closed: the badge the card draws and the verb of its
 *  resolution line (`askResolutionBadge`), which the new issue page's words read too
 *  (`NODE_STATE_WORDS.ask`). `document_deleted` is an ask the delete of its document withdrew,
 *  which the document's restore opens again, apart from one the close of its issue withdrew
 *  (`withdrawn`), which the issue's reopen opens. */
export const ASK_RESOLUTION_WORDS = {
  declined: "Declined",
  document_deleted: "Withdrawn: its document was deleted",
  resolved: "Resolved",
  retracted: "Retracted",
  withdrawn: "Withdrawn",
} as const;
