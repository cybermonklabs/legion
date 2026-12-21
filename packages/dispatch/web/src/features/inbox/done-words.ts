/**
 * Every visible word of Done, the Inbox's one view of what the reader handled
 * (dispatch://INFRA-8121/spec, R1 to R4, and its design, dispatch://INFRA-8121/artifact/done-design-md),
 * in one place.
 */
export const DONE_WORDS = {
  /** The view's name: the Done control, the phone bar's title and the page title read it. The
   *  address keeps its own word, `?show=done`. */
  name: "Done",
  /** Done with nothing in it, under no narrowing. */
  empty: "Nothing here yet. The threads you dismiss and the asks you answer come here.",
  /** Done with nothing drawn while a read still has a page to read: the line says nothing of the
   *  rows behind **Show more**, which stands under it. */
  emptyLoaded: "Nothing matches in what is loaded",
  /** The answers read failed: the dismissed threads stand, and this line says what is missing. */
  answersFailed: "Could not load your answers:",
  /** The Dismissed read failed: the answered asks stand, and this line says what is missing. */
  dismissedFailed: "Could not load your dismissed threads:",
  /** A read of the Agree marks failed: the rows stand, each Agree held, and this line says why. */
  marksFailed: "Could not load your Agree marks:",
  /** The page's line once a row the reader was reading leaves Done: a dismissed thread goes back
   *  into the Inbox when someone else replies on it, or when it is moved there elsewhere. */
  left: "This item left Done.",
  /** How each answered ask got to Done, on its row: the reader's newest act on it. */
  handled: {
    answered: "Answered",
    approved: "Approved",
    changed: "Answer changed",
    changes: "Changes requested",
    dismissed: "Dismissed",
    replied: "Replied",
  },
  /** What an answer made through an approve-scoped token of the reader's says after the agent
   *  that made it, on its row (R2: the row says the answer came through a token). */
  forYou: {
    answered: "answered through your token",
    approved: "approved through your token",
    changes: "requested changes through your token",
  },
  /** The words of an approve token's answer whose act names no session the row can draw. */
  anAgent: "An agent",
  /** Agree, the reader's mark of an answer they agree with (R3): its word, and its word while
   *  pressed. */
  agree: "Agree",
  agreed: "Agreed",
  /** Change answer, on a row whose current answer can change (R4). */
  change: "Change answer",
  /** Why a row offers no Change answer, in its place: the Answered by you page's words. */
  unchangeable: {
    approval: "An approval can't be changed",
    changed: "Changed since",
    closed: "Closed, so it can't be changed",
    reopened: "Open again: answer it from the Inbox",
  },
  /** The narrowing of R2, in the Filter panel and on its chip. */
  answeredBy: {
    label: "Answered by",
    agent: "An agent, through your token",
    you: "You",
    chip: { agent: "an agent", you: "you" },
  },
  /** The record of the reader's answers and replies in an opened ask. */
  record: {
    label: "Your answers and replies",
    answered: "You answered",
    approved: "You approved",
    changes: "You requested changes",
    replied: "You replied",
    current: "current",
    agreed: "Agreed",
    loadingAsk: "Loading the ask",
    askFailed: "Could not load the ask:",
  },
} as const;
