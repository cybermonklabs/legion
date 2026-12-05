/**
 * Every visible word of Done, the Inbox's one view of what the reader handled (the panels
 * design, dispatch://INFRA-6758/artifact/panels-design-md, section 6), in one place.
 *
 * The view's name is the first of the design's five questions for the owner (its section 14):
 * `name` is the one word that sets it - the Done control, the phone sheet's row, the phone bar's
 * title, the page title and the command menu's "Go to Done" all read it. The address keeps its
 * own word, `?show=done`.
 */
export const DONE_WORDS = {
  /** The view's name (question 1 of the design's section 14: Done, or Handled, or Archive). */
  name: "Done",
  /** Where the record is read from, for a screen reader while it loads. */
  loading: "Loading your answers",
  /** Done with nothing in it, by either read: what it holds and how a thing gets there. */
  empty: "Nothing here yet. The threads you dismiss and the asks you answer come here.",
  /** One read failed: the other read's rows stand, and this line says which failed. */
  failed: {
    answers: "Could not load your answers.",
    dismissed: "Could not load your dismissed threads.",
  },
  retry: "Retry",
  /** How each item got to Done, on the row's fixed track and at the start of a phone row's text
   *  (the design's 6.3 and 6.4): the newest act of the reader's on it. */
  handled: {
    answered: "Answered",
    approved: "Approved",
    changed: "Answer changed",
    changes: "Changes requested",
    dismissed: "Dismissed",
    replied: "Replied",
  },
  /** A row the Inbox lists too, after its handled word and in its card's head. */
  inInbox: "In Inbox",
  /** Done's own **Show more**, which reads the next page of whichever read is behind. */
  showMore: "Show more",
  /** View's held sections in Done, and why (the design's 5). */
  held: {
    group: "None",
    reason: "Done lists what you handled, newest first.",
    sort: "When you handled it",
  },
  /** The record of the reader's answers and replies in an opened ask (the design's 6.5). */
  record: {
    heading: "Your answers and replies",
    answered: "You answered",
    approved: "You approved",
    changes: "You requested changes",
    replied: "You replied",
    current: "current",
    replaced: "replaced",
    stale: "no longer current",
    edited: "edited",
    deleted: "deleted",
    deletedReply: "This reply was deleted.",
    change: "Change answer",
    /** Why no answer of the record can change, in Change answer's place (A14). */
    unchangeable: {
      approval: "An approval can't be changed",
      closed: "Closed, so it can't be changed",
      reopened: "Open again, so it takes a new answer below.",
    },
    /** The fold over the record's earlier entries, past the newest five. */
    earlier: (count: number) => `Show ${count} earlier`,
    loadingAsk: "Loading the ask",
    askFailed: "Could not load the ask:",
  },
} as const;
