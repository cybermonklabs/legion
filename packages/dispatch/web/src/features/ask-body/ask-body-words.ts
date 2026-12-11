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
 * list reads too, and each urgency's word, `inbox/ask-urgency.ts`'s `URGENCY_LABELS`. So does one
 * word: an empty box's refusal, which every box that sends a draft shares
 * (`inbox/draft-store.ts`).
 *
 * This file, as every file under `features/ask-body/`, imports no file under
 * `features/issue-page/` (R22).
 */
import { URGENCY_LABELS } from "../inbox/ask-urgency";
import { EMPTY_DRAFT_REFUSAL } from "../inbox/draft-store";
import { UNNAMED_AGENT } from "../refs/AgentName";
import { ASK_RESOLUTION_WORDS } from "../refs/actor";
import { stillSendingText } from "../writes/write-words";

/** The card's own words, around the body: its name for a screen reader, the state its head
 *  names once an ask is settled, the box that keeps an answer the reader could not send, the
 *  session's copy handles, its word for a session with no title, and what it calls a question
 *  of a project's document. */
export const ASK_CARD_WORDS = Object.freeze({
  /** The state of an answered ask, which its head names once (`inbox/AskFrameHead.tsx`'s
   *  `askStateWord`): a settled ask that was closed rather than answered is named by how it
   *  closed (`ASK_SHARED_WORDS.resolution`). The card draws no badge of its own beside it
   *  (dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be, CR-1 and CR-3). */
  answered: "Answered",
  /** An answered approval's state. The head adds its reviewed version, "Approved v19", or says
   *  "Changes requested", consistently with its row. */
  approved_version: "Approved",
  changes_requested: "Changes requested",
  copy_id: "ID",
  copy_id_what: "session ID",
  copy_title: "title",
  copy_title_what: "session title",
  copy_tmux_what: "tmux target",
  /** After a project document's name, where the card names what the question belongs to (the
   *  design's Part 2, 9.2 row 2). */
  project_document: "Project document",
  /** A session nothing names, in place of its short id (the design's Part 2, 9.2 row 4): the
   *  one word every surface says it by (`refs/AgentName.tsx`'s `UNNAMED_AGENT`). */
  unnamed_agent: UNNAMED_AGENT,
  unsent_answer:
    "This question closed before you sent your answer, so it was not sent. Your text is here to copy.",
  /** Before the urgency's word, in the card's name: "Urgency: High". */
  urgency: "Urgency:",
} as const);

/** The word the card's head draws for each kind, beside its mark (the design's Part 2, 9.2
 *  row 1; `inbox/AskFrameHead.tsx`'s `KindLabel`). It stands here, with the card's other words,
 *  so a reader of the words - a browser row among them - names them without loading the head. */
export const ASK_KIND_WORDS = Object.freeze({
  approval: "Approval request",
  decision: "Decision",
  question: "Question",
} as const);

/** The body's first line and the line under it: the kind of every ask, who asked, the label of
 *  where the ask stands, and whose turn it is. The header draws the same asker and label on a
 *  record and on a decision block's own header (`AskHeader.tsx`).
 *  A body with no frame head also draws the urgency when its caller requests kindWords. */
export const ASK_LINE_WORDS = Object.freeze({
  /** The asker of a block ask the server indexed with no author. */
  asked: "asked",
  /** Before the asker on a decision block's own header: "Asked by planner". */
  asked_by: "Asked by",
  /** The kind of every ask, on the first line above the question: the new issue page's one word
   *  for an ask (`NODE_TYPE_NAMES.ask` in `issue-page/page-words.ts`). */
  kind: "question",
  /** A decision block's urgency mark where the block cannot be answered as written. */
  malformed: "Malformed",
  /** The state label of every header (`askStateLabel`): a resolved ask's names how it was
   *  resolved (`ASK_RESOLUTION_WORDS`), where it is known. */
  state: Object.freeze({
    answered: "Answered",
    closed: "Closed",
    open: "Open",
    resolved: ASK_RESOLUTION_WORDS.resolved,
  } as const),
  waiting_on: "Waiting on",
  you: "you",
} as const);

/** An approval request's words: its mark, its document's link, and the approval it follows. */
export const ASK_APPROVAL_WORDS = Object.freeze({
  /** Between the last two documents one request covers: "spec.md, version 19 and
   *  verification.md, version 3". */
  and: "and",
  /** "Approved at version N on <date> by <who>", with no full stop at its end. */
  approved: Object.freeze({ at_version: "Approved at version", by: "by", on: "on" } as const),
  /** While the reader's Approve is out. */
  approving: "Approving…",
  diff_failed: "Could not load versions to compare.",
  diff_loading: "Loading versions to compare…",
  /** Dispatch's `ASK_EDITED` on an approval request: a document of the request has a version the
   *  reader was not shown, so nothing was approved (`inbox/ApprovalRequestReview.tsx` draws the
   *  same words where the request's own state says it). */
  edited:
    "Nothing was approved: a document of this request changed after it was drawn here. Read the versions it names now, then approve again.",
  hide_diff: "Hide diff",
  requested: "Approval requested",
  /** The quiet third send of an open approval's one note box, which posts the note as a plain
   *  reply and approves nothing: a reader who has a question about the request answers neither
   *  Approve nor Request changes to ask it (the accepted root R37, "one box"; step 9's review,
   *  fix 6, and INFRA-6758's architect's ruling of 2026-12-03). */
  reply: "Reply",
  /** While that reply is out. */
  replying: "Replying…",
  /** The press that sends a request for changes, once the reader has picked it and written the
   *  reason (the design's Part 2, 9.2 row 10d). */
  send_changes: "Send request for changes",
  show_diff: "Show diff",
  /** What a late, stopped or kept answer of an approval request says of it, in the request's own
   *  words (`stillSendingText`, `stoppedNote`, `keptNote`): the card's Approve and request for
   *  changes are the request's answer, which the reading column's Approve said this way before
   *  the card answered requests there. */
  stopped: Object.freeze({
    done: "recorded",
    late: stillSendingText("approval", "recorded"),
    what: "your approval",
  } as const),
  /** Between the document's name and its number: "Spec, version 3". */
  version: "version",
} as const);

/** The links to where an ask stands: its block, and the text an anchored ask quotes. */
export const ASK_LINK_WORDS = Object.freeze({
  open_in_document: "Open in document",
  text_changed: "Text changed",
  view_original: "View original text",
} as const);

/** The form an open ask is answered in: its options, its box, and its actions. */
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
  /** Inside the answer box, at its foot, saying what sends it (the design's Part 2, 9.2 row
   *  10b). The design writes it with a full stop; the page's own word rule keeps a sentence
   *  out of what it draws unasked (`issue-page/page-words.test.ts`, "what the page draws
   *  unasked holds no sentence"), so the hint is the words alone. */
  key_sends: "Ctrl/⌘+Enter sends",
  options: "Answer options",
  other: "Other",
  placeholder: Object.freeze({
    add_note: "Add a note (optional)",
    /** The box's placeholder, and its name, while the action asks a question back: the menu's
     *  or `b`'s Ask back, and an ask that offers options while none is picked. */
    ask_back: "Ask a question back",
    /** The box's placeholder, and its name, on an approval with Approve picked. */
    note: "Note (optional)",
    own_words: "Answer in your own words",
    why: "Why?",
  } as const),
  /** Under the control that sends a request for changes, while its reason is empty (the
   *  design's Part 2, 9.2 row 10d). */
  reason_hint: "Add a reason to send the request for changes",
  question_shaped: "Your answer reads as a question",
  /** Why a send refuses the draft as it stands, as the button's description from the start and,
   *  after the reader presses it or its Ctrl/Cmd+Enter, on a line under the box:
   *  Answer's where no option is picked and no words are written, and
   *  Ask back's where the box is empty, which every box that sends a draft refuses with
   *  (`inbox/draft-store.ts`'s `EMPTY_DRAFT_REFUSAL`). Being answers to a press, they are
   *  `ASK_BODY_ANSWERS`' (`issue-page/page-words-dashboard.ts`). */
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
  /** What a late or stopped write says of the answer and the question back (`stillSendingText`,
   *  `stoppedNote`), and of an answer stopped as the question closed. */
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

/** Who an open ask waits on, and the control that hands it on. */
export const ASK_HAND_ON_WORDS = Object.freeze({
  asked_of: "Asked of",
  asked_of_nobody: "Asked of nobody",
  /** After the assignee's login among the people: "ada (the issue's assignee)". */
  assignee: "(the issue's assignee)",
  failed: "Could not hand this question on.",
  hand_to: "Hand this question to",
  handed_on_by: "handed on by",
  handing_on: "Handing on…",
  /** The row that heads the people, which no pick takes. */
  nobody: "Nobody",
  /** The card's turn when the ask is asked of nobody, before "Asked of nobody" (design 9.2
   *  row 9). */
  waiting_on_a_person: "Waiting on a person",
} as const);

/** The card's split button: its menu, which holds every action of the card but the one the
 *  button itself presses, each item's key, and why an item cannot run now. */
export const ASK_MENU_WORDS = Object.freeze({
  ask_back: "Ask back",
  /** Why Ask back waits: the card's answer or question back is still out, which holds every send
   *  of the card. */
  ask_back_held: "The card is still sending",
  /** Why Ask back waits: a picture pasted into the box is still uploading, which the line under
   *  the box says too (`ArtifactUpload`'s status). */
  ask_back_uploading: "A picture is still uploading",
  decline: "Decline to answer",
  define: "Define selected words",
  /** Why Define cannot run: no words of the question are selected. */
  define_refused: "Select words in the question first",
  hand_on: "Hand this question to…",
  /** Why Hand this question to… cannot run: a hand-on of the question is out. */
  hand_on_refused: "The question is being handed on",
  rewrite: "Rewrite",
  /** Why Rewrite cannot run: one is running. */
  rewrite_refused: "A rewrite is running",
} as const);

/** Decline to answer, and the dialog it opens. */
export const ASK_DECLINE_WORDS = Object.freeze({
  again: "Pressing Decline to answer again sends a new decline.",
  cancel: "Cancel",
  /** "1 character left", "12 characters left". */
  character: "character",
  characters: "characters",
  decline: "Decline to answer",
  declining: "Declining…",
  explained: "The question closes with no answer, and the agent that asked decides without one",
  failed: "Could not decline this question. Try again.",
  left: "left",
  note: "Note (optional)",
  /** What a stopped decline says of itself (`stoppedWriteNote`). */
  stopped: Object.freeze({ done: "made", what: "your decline" } as const),
} as const);

/** The thread's head over an ask's replies (`inbox/AskThread.tsx`): how many replies it holds,
 *  and the order control's two words, which the Inbox's View menu and Threads draw too
 *  (`threads/thread-order.ts`'s `THREAD_ORDER_LABELS` reads them here, so the words the page
 *  draws stand in one list). A thread drawn folded says the count with what follows it. */
export const ASK_THREAD_WORDS = Object.freeze({
  newest_first: "Newest first",
  oldest_first: "Oldest first",
  /** "1 reply": the count, then this word. */
  reply: "reply",
  /** "3 replies": the count, then this word. */
  replies: "replies",
  /** "3 replies, then the answer", the folded thread's own control. */
  then_the_answer: ", then the answer",
} as const);

/** The word for `count` replies: the head draws the count itself, as a value of its own. */
export function repliesWord(count: number): string {
  return count === 1 ? ASK_THREAD_WORDS.reply : ASK_THREAD_WORDS.replies;
}

/** How many replies a thread holds, in one run: the count, then the word for it. */
export function repliesCount(count: number): string {
  return `${count} ${repliesWord(count)}`;
}

/** A settled ask's record: its answer and the earlier ones, its options, how it closed, and the
 *  question's earlier wordings. */
export const ASK_RECORD_WORDS = Object.freeze({
  answered_by: "Answered by",
  asked: "Asked",
  change_answer: "Change answer",
  changed: "Changed",
  earlier_answer: "Show 1 earlier answer",
  /** "Show 3 earlier answers". */
  earlier_answers: Object.freeze({ after: "earlier answers", before: "Show" } as const),
  edited: "Edited",
  options: "Options",
  other: "Other",
  previous_version: "Show 1 previous version",
  /** "Show 3 previous versions". */
  previous_versions: Object.freeze({ after: "previous versions", before: "Show" } as const),
  reworded_by: "Reworded by",
  /** The tick of a chosen option, for a screen reader. */
  option_selected: "Selected",
} as const);

/** The words of the card's own Snooze (`inbox/SnoozeControl.tsx`), which every surface that
 *  draws the card draws with it - the Inbox's rows and its pane head, and the head of the card
 *  on the new issue page and its Dashboard (the design's Part 2, 9.2 row 3). `label` is the row
 *  the control names, which the host gives. */
export const ASK_SNOOZE_WORDS = Object.freeze({
  /** Before the moment a snoozed ask comes back: "Back in 13 hours". */
  back: "Back",
  /** While the write that ends a snooze is out. */
  ending: "Un-snoozing…",
  /** The refusal, around the row the control names: "Could not snooze HAC-1." */
  refusal: Object.freeze({ after: ".", before: "Could not snooze" } as const),
  /** The control that opens the presets, and its own name, before the row's: "Snooze HAC-1". */
  snooze: "Snooze",
  /** While the write that starts a snooze is out. */
  starting: "Snoozing…",
  /** Where a phone's head holds Snooze's clock alone, the snooze in words before its moment:
   *  "Snoozed: back in 13 hours" (the design's Part 2, 9.2 row 3). */
  snoozed_back: "Snoozed: back",
  /** A snooze with no moment, which only the reader ends. */
  until_cleared: "Snoozed until you clear it",
  /** The control that ends a snooze, and its own name, before the row's. */
  un_snooze: "Un-snooze",
} as const);

/** The tables of other files this list reads where they are: how a closed question was closed,
 *  and each urgency's word. */
export const ASK_SHARED_WORDS = Object.freeze({
  resolution: ASK_RESOLUTION_WORDS,
  urgency: URGENCY_LABELS,
} as const);
