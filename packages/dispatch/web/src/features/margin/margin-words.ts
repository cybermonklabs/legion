export const MARGIN_ASKS_FAILED = "Could not load this document's asks.";
export const MARGIN_COMMENTS_FAILED = "Could not load this document's comments.";
export const MARGIN_LOAD_FAILED = "Could not load this issue's margin.";
export const MARGIN_ACTION_FAILED = "Could not save this action.";
export const MARGIN_SAVING = "Saving…";
export const SELECT_AFTER_SENDING = "Still sending this one. Select the text again once it's sent.";
export const DELETED_EDIT_WORDS = {
  kept: "This comment was deleted, and Dispatch saves no edit of a deleted comment. Your unsaved edit is kept in this browser.",
  copied: "Your edit is copied.",
  copyFailed:
    "Your edit was not copied: this browser refused the clipboard. It is still kept here.",
} as const;

/** What the composer says when its kind cannot change. */
export const KIND_SWITCH_REFUSALS = {
  missing:
    "That highlight is gone from the document. Close this composer and select the text again.",
  unmarkable:
    "A suggestion needs whole words inside one table cell. Comment or ask about this selection instead, or close this composer and select again.",
} as const;

export function marginKeptDraftLead(label: string, what?: string): string {
  return `You wrote this draft${what === undefined ? "" : ` as ${what},`} for the words “${label}”. It is kept here, and offered in the next compose you open on this document:`;
}
