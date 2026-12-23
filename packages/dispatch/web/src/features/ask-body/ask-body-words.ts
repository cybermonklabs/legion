/**
 * The ask body's words (dispatch://INFRA-5702/spec#b-r-two-lists): every word the ask body draws,
 * and the card around it (`inbox/AskCard.tsx`), the same on every surface. Each part reads its
 * words from here, so a test, a browser spec and a part read one list, and the issue page's list
 * can take this one in.
 *
 * Each table is frozen, and so is each pair in it. A pair is the words on either side of a value
 * the part draws between them (`before`, `after`). A part adds the spaces and the marks between
 * its words and its values (` · `, `.`) where it draws them.
 *
 * Two tables are other files', and this list reads them where they are (`ASK_SHARED_WORDS`): how
 * a closed question was closed, `refs/actor.ts`'s `ASK_RESOLUTION_WORDS`, which the issue page's
 * list reads too, and each urgency's word, `components/list/urgency-words.ts`'s `URGENCY_LABELS`. So does one
 * word: an empty box's refusal, which every box that sends a draft shares
 * (`inbox/draft-store.ts`).
 *
 * This file, as every file under `features/ask-body/`, imports no file under
 * `features/issue-page/` (R22).
 */
import { URGENCY_LABELS } from "../../components/list/urgency-words";
import { EMPTY_DRAFT_REFUSAL } from "../inbox/draft-store";
import { ASK_RESOLUTION_WORDS } from "../refs/actor";
import { stillSendingText } from "../writes/write-words";

export const ASK_CARD_WORDS = Object.freeze({
  copy_id: "ID",
  copy_id_what: "session ID",
  copy_title: "title",
  copy_title_what: "session title",
  copy_tmux_what: "tmux target",
  unsent_answer:
    "This question closed before you sent your answer, so it was not sent. Your text is here to copy.",
  urgency: "Urgency:",
} as const);

export const ASK_LINE_WORDS = Object.freeze({
  asked: "asked",
  asked_by: "Asked by",
  kind: "question",
  malformed: "Malformed",
  state: Object.freeze({
    answered: "Answered",
    closed: "Closed",
    open: "Open",
    resolved: ASK_RESOLUTION_WORDS.resolved,
  } as const),
  urgency: Object.freeze({
    blocking: URGENCY_LABELS.blocking,
    high: URGENCY_LABELS.high,
  } as const),
  waiting_on: "Waiting on",
} as const);

export const ASK_APPROVAL_WORDS = Object.freeze({
  approved: Object.freeze({ at_version: "Approved at version", by: "by", on: "on" } as const),
  diff_failed: "Could not load versions to compare.",
  diff_loading: "Loading versions to compare…",
  hide_diff: "Hide diff",
  requested: "Approval requested",
  show_diff: "Show diff",
  version: "version",
} as const);

export const ASK_LINK_WORDS = Object.freeze({
  open_in_document: "Open in document",
  text_changed: "Text changed",
  view_original: "View original text",
} as const);

export const ASK_FORM_WORDS = Object.freeze({
  answer: "Answer",
  answer_anyway: "Answer with it anyway",
  answering: "Answering…",
  ask_back: "Ask back",
  ask_back_instead: "Ask back instead",
  cancel: "Cancel",
  changed:
    "This question changed while you were answering. Review the latest wording and confirm your answer again; your draft text is still here.",
  clarification_failed: "Could not send your clarification.",
  options: "Answer options",
  other: "Other",
  placeholder: Object.freeze({
    add_note: "Add a note (optional)",
    ask_back: "Ask a question back",
    note: "Note (optional)",
    own_words: "Answer in your own words",
    why: "Why?",
  } as const),
  reason_hint: "Add a reason to send",
  question_shaped: "Your answer reads as a question",
  refused: Object.freeze({
    answer: "Pick an option or write an answer.",
    empty: EMPTY_DRAFT_REFUSAL,
    question_back:
      "Your question back was not sent, or Dispatch has not confirmed it. Retry it, or change the words to send them as your answer.",
    question_back_no_retry:
      "Your question back may not have been sent. Ask back to send it again, or change the words to send them as your answer.",
  } as const),
  reason_required: "Reason (required)",
  save_answer: "Save answer",
  saving: "Saving…",
  sending: "Sending…",
  stopped: Object.freeze({
    answer: "your answer",
    answer_done: "saved",
    answer_late: stillSendingText("answer", "saved"),
    closed: "The question has closed, and the record above shows how.",
    clarification: "your clarification",
    clarification_done: "sent",
  } as const),
  your_answer: "Your answer",
} as const);

export const ASK_HAND_ON_WORDS = Object.freeze({
  asked_of: "Asked of",
  asked_of_nobody: "Asked of nobody",
  assignee: "(the issue's assignee)",
  failed: "Could not hand this question on.",
  hand_to: "Hand this question to",
  handed_on_by: "handed on by",
  handing_on: "Handing on…",
  nobody: "Nobody",
} as const);

export const ASK_MENU_WORDS = Object.freeze({
  ask_back: "Ask back",
  ask_back_held: "The card is still sending",
  ask_back_uploading: "A picture is still uploading",
  decline: "Decline to answer",
  define: "Define selected words",
  define_refused: "Select words in the question first",
  hand_on: "Hand this question to…",
  hand_on_refused: "The question is being handed on",
  rewrite: "Rewrite",
  rewrite_refused: "A rewrite is running",
} as const);

export const ASK_DECLINE_WORDS = Object.freeze({
  again: "Pressing Decline to answer again sends a new decline.",
  cancel: "Cancel",
  character: "character",
  characters: "characters",
  decline: "Decline to answer",
  declining: "Declining…",
  explained: "The question closes with no answer, and the agent that asked decides without one",
  failed: "Could not decline this question. Try again.",
  left: "left",
  note: "Note (optional)",
  stopped: Object.freeze({ done: "made", what: "your decline" } as const),
} as const);

export const ASK_RECORD_WORDS = Object.freeze({
  answered_by: "Answered by",
  asked: "Asked",
  change_answer: "Change answer",
  changed: "Changed",
  earlier_answer: "Show 1 earlier answer",
  earlier_answers: Object.freeze({ after: "earlier answers", before: "Show" } as const),
  edited: "Edited",
  options: "Options",
  other: "Other",
  previous_version: "Show 1 previous version",
  previous_versions: Object.freeze({ after: "previous versions", before: "Show" } as const),
  reworded_by: "Reworded by",
  option_selected: "Selected",
} as const);

export const ASK_SHARED_WORDS = Object.freeze({
  resolution: ASK_RESOLUTION_WORDS,
  urgency: URGENCY_LABELS,
} as const);
