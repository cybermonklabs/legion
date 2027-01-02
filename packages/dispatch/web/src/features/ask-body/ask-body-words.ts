import { URGENCY_LABELS } from "../../components/list/urgency-words";
import { ASK_RESOLUTION_WORDS } from "../refs/actor";
import { EMPTY_DRAFT_REFUSAL } from "../writes/draft-store";
import { stillSendingText } from "../writes/write-words";

export const ASK_CARD_WORDS = Object.freeze({
  copy_id: "ID",
  copy_id_what: "session ID",
  copy_title: "title",
  copy_title_what: "session title",
  copy_tmux_what: "tmux target",
  unsent_after_answer:
    "Your answer was recorded with the words you sent. The words you changed after that were not sent. Your text is here to copy.",
  unsent_answer:
    "This question closed before you sent your answer, so it was not sent. Your text is here to copy.",
  urgency: "Urgency:",
} as const);

export const ASK_LINE_WORDS = Object.freeze({
  asked: "asked",
  asked_by: "Asked by",
  decision: "Decision",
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
  and: "and",
  approval: "your approval",
  approval_done: "recorded",
  approved: Object.freeze({ at_version: "Approved at version", by: "by", on: "on" } as const),
  diff_failed: "Could not load versions to compare.",
  diff_loading: "Loading versions to compare…",
  hide_diff: "Hide diff",
  refused: Object.freeze({
    reply:
      "Your reply was not sent, or Dispatch has not confirmed it. Retry it, or change the words before you send them.",
    reply_no_retry:
      "Your reply may not have been sent. Reply to send it again, or change the words before you send them.",
  } as const),
  reply: "Reply",
  replying: "Replying…",
  request_changes: "Request changes",
  requested: "Approval requested",
  send_changes: "Send request for changes",
  send_changes_short: "Send",
  send_changes_rest: " request for changes",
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
  answer_refused: Object.freeze({
    no_pick: "Pick an option first.",
    no_words: "Write your answer first.",
  } as const),
  reply_instead: "Reply instead",
  cancel: "Cancel",
  changed:
    "This question changed while you were answering. Review the latest wording and confirm your answer again; your draft text is still here.",
  clarification_failed: "Could not send your reply.",
  clear_selection: "Clear selection",
  options: "Answer options",
  other: "Other",
  placeholder: Object.freeze({
    add_note: "Add a note (optional)",
    note: "Note (optional)",
    own_words: "Answer in your own words",
    reply_or_answer: "Write a reply or an answer",
    why: "Why?",
  } as const),
  reason_hint: "Add a reason to send",
  question_shaped: "Your answer reads as a question",
  refused: Object.freeze({
    empty: EMPTY_DRAFT_REFUSAL,
    reply:
      "Your reply was not sent, or Dispatch has not confirmed it. Retry it, or change the words to send them as your answer.",
    reply_no_retry:
      "Your reply may not have been sent. Press Reply to send it again, or change the words to send them as your answer.",
  } as const),
  reply: "Reply",
  reply_or_answer: "Reply or answer",
  reason_required: "Reason (required)",
  selection_cleared: "Selection cleared.",
  save_answer: "Save answer",
  saving: "Saving…",
  sending: "Sending…",
  stopped: Object.freeze({
    answer: "your answer",
    answer_done: "saved",
    answer_late: stillSendingText("answer", "saved"),
    closed: "The question has closed, and the record above shows how.",
    clarification: "your reply",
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
  decline: "Decline to answer",
  define: "Define selected words",
  define_refused: "Select words in the question first",
  hand_on: "Hand this question to…",
  hand_on_refused: "The question is being handed on",
  rewrite: "Rewrite",
  rewrite_refused: "A rewrite is running",
  rewrite_with_instructions: "Rewrite with instructions…",
} as const);

export const REWRITE_INSTRUCTIONS_WORDS = Object.freeze({
  choices: [
    { id: "shorter", instructions: "Make it shorter.", label: "Shorter" },
    { id: "plainer", instructions: "Use plainer words.", label: "Plainer" },
    {
      id: "detail",
      instructions: "Add the detail the reader needs to answer.",
      label: "More detail",
    },
  ],
  empty: "Type an instruction or pick a choice",
  label: "Rewrite with instructions",
  placeholder: "Describe the change, for example: shorter, keep the term lease mirror",
  too_long: "Instructions hold at most 2,000 characters",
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
  stopped: Object.freeze({
    done: "made",
    late: stillSendingText("decline", "made"),
    what: "your decline",
  } as const),
} as const);

export const ASK_RECORD_WORDS = Object.freeze({
  answered: "answered",
  answered_again: "Answered again",
  answered_by: "Answered by",
  approved: "approved",
  asked: "Asked",
  change_answer: "Change answer",
  changed: "Changed",
  chose: "chose",
  chosen: "Chosen",
  earlier_answer: "Show 1 earlier answer",
  earlier_answers: Object.freeze({ after: "earlier answers", before: "Show" } as const),
  edited: "Edited",
  not_chosen: "Not chosen",
  of: "of",
  options: "Options",
  other: "Other",
  previous_version: "Show 1 previous version",
  previous_versions: Object.freeze({ after: "previous versions", before: "Show" } as const),
  requested_changes: "requested changes",
  reworded_by: "Reworded by",
  option_selected: "Selected",
  take_back: Object.freeze({
    answer: Object.freeze({
      failed: "Could not take back your answer.",
      label: "Take back answer",
      taken: "Answer taken back",
      what: "your answer",
    } as const),
    approval: Object.freeze({
      failed: "Could not take back your approval.",
      label: "Take back approval",
      taken: "Approval taken back",
      what: "your approval",
    } as const),
    change_request: Object.freeze({
      failed: "Could not take back your change request.",
      label: "Take back change request",
      taken: "Change request taken back",
      what: "your change request",
    } as const),
  } as const),
  taken_back_on: "taken back",
  taking_back: "Taking back…",
  stopped: Object.freeze({ done: "taken back" } as const),
  you: "You",
} as const);

export const ASK_SHARED_WORDS = Object.freeze({
  resolution: ASK_RESOLUTION_WORDS,
  urgency: URGENCY_LABELS,
} as const);
