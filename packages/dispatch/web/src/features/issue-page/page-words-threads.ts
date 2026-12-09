/**
 * Threads' words (dispatch://INFRA-5704/spec#b-r-words, dispatch://INFRA-6935 content U7 and
 * section 16.2). `page-words-parts.ts` joins them into `page-words.ts`.
 *
 * - `add` holds Threads' new keys for the tables of `page-words.ts`. Key them by the table's
 *   name, and nest them as the table is: `add: { CONTROL_LABELS: { load_older: "Load older" } }`.
 * - A table of Threads' own is a named export of this file. Make it with `freeze` from
 *   `./page-structure`. List it in `unasked` if the page draws it on load, or in `answers` if
 *   the page draws it only after an act of the reader. `page-words.ts` exports it again.
 * - Put a new key for a table of this file in this file, from any pull request.
 * - Import nothing from `page-words.ts`, not even a type. Import only the type `PartWords` from
 *   `./page-words-parts`, and values from `./page-structure`. A value import from
 *   `page-words.ts` or `./page-words-parts` makes an import cycle.
 *
 * Threads draws some words that the page's tables hold already, and reads them there rather than
 * from a second copy here: Reply, Edit, Send and Retry (`CONTROL_LABELS`). Its name is
 * `PRESET_NAMES`' own, which takes keys only in `page-words.ts`. The shared controls of the list's
 * bar and its `Pager` draw some words of their own, "+1 more" and "Page 2 of 44" among them; the
 * words they draw in Threads are declared here too (`THREADS_WORDS.pager`), so every word the view
 * draws is a declared word of the page.
 *
 * Every sentence Threads draws is in a table of `page-words.ts` through `add`: the lines that say
 * a place holds nothing in `EMPTY_STATE_LINES`, and its answers in `ANSWER_LINES`. So
 * `page-words.test.ts` reads each of them by the rule of its table. A sentence with a value of
 * the reader's inside it is a table of this file's own, its words before and after the value
 * (`THREADS_ANSWERS`).
 */
import { freeze } from "./page-structure";
import type { PartWords } from "./page-words-parts";

/** Threads' own words outside the text of an entry (R2, R7, R10; content sections 4 to 7, 13 to
 *  15): the list's bar and its controls, its pages, the frame round a record, the kind of each
 *  record, who the Legion daemon is, and New thread's chooser and box. */
export const THREADS_WORDS = freeze({
  /** The four choices, the parts of the bar's switch, drawn in the order Waiting on me, Mine, All
   *  and Agents (content CH-1). */
  choices: {
    agents: "Agents",
    all: "All",
    mine: "Mine",
    waiting: "Waiting on me",
  },
  /** Waiting on me's part where the bar has no room for its whole label (content CH-9): it
   *  draws "Waiting · N". */
  waiting_short: "Waiting",
  /** The name of the switch of the four choices (content CH-9). */
  choice_list: "Thread list",
  /** The bar's search box, its name and its hint, and on a phone the control that opens it
   *  (content SF-2, PH-2). */
  search: "Search threads",
  /** On a phone, the control after the open search box that empties it and closes it (PH-2). */
  close_search: "Close search",
  /** On a phone, the control that opens the panel of the switch, Filter and View (PH-2). */
  options: "Thread options",
  /** The description of "Thread options" while fields of Filter narrow the list: "2 active
   *  filters", as the Inbox's "Inbox options" says it (PH-2). */
  active_filters: {
    one: "active filter",
    many: "active filters",
  },
  /** The bar's Filter, and its three fields (content SF-4 to SF-7). */
  filter: "Filter",
  fields: {
    kind: "Kind",
    state: "State",
    with: "With",
  },
  /** The search box of each field's list (content SF-5). */
  field_search: {
    kind: "Search kinds",
    state: "Search states",
    with: "Search people and agents",
  },
  /** The kinds the Kind field lists, in its order (content SF-5). */
  kind_filters: {
    question: "Question",
    approval: "Approval request",
    decision: "Decision",
    comment: "Comment",
    text: "Comment on text",
    message: "Message",
    note: "Note",
  },
  /** The states the State field lists, in its order (content SF-6). */
  state_filters: {
    open: "Open",
    answered: "Answered",
    closed: "Closed without an answer",
  },
  /** After the states on State's chip, since a state narrows the asks alone (content SF-6):
   *  "State: Open, asks only". */
  asks_only: "asks only",
  /** The bar's View, its three sections and their choices (content SF-9). */
  view: "View",
  sort_by: "Sort by",
  sorts: {
    activity: "Last activity",
    started: "Started",
  },
  sort_order: "Sort order",
  sort_orders: {
    newest: "Newest first",
    oldest: "Oldest first",
  },
  thread_order: "Thread order",
  /** The bar's one main action, which opens New thread (content NEW-1, R10). */
  new_thread: "New thread",
  /** The `Pager`'s count, "Threads 21–40 of 880", and the words it draws itself (content PG-2). */
  pager: {
    count: "Threads",
    of: "of",
    previous: "‹ Previous",
    page: "Page",
    next: "Next ›",
  },
  /** The line the rows stand in while their first page reads (content ST-1), and the one the
   *  record stands in while its thread reads (ST-2). */
  loading_list: "Loading threads…",
  loading_record: "Loading the thread…",
  /** With waits for the issue's agents before it offers the complete list (SF-7). */
  loading_people: "Loading people and agents…",
  /** The control a line that a search empties holds, which empties the search (content ST-13),
   *  and the one a line that the filters empty holds, which takes every filter off (ST-14). */
  clear_search: "Clear search",
  clear_filters: "Clear filters",
  /** The name of the line between the list and the record, which sets the list's width (content
   *  LS-4). */
  divider: "Resize the thread list",
  /** Where Threads shows one column, above an opened record and above New thread: the control that
   *  returns to the list, and the two that open the record before and after it in the list
   *  (content PH-4). */
  back_to_list: "Back to the list",
  previous_thread: "Previous thread",
  next_thread: "Next thread",
  /** What the page's list of keys names Escape by while a record or New thread is open: with no
   *  caret in a box it closes it and returns to the list (R12). */
  close_record: "Close the thread and return to the list",
  /** The line that names a record's kind on its row (R7): a question, a comment, a comment on
   *  text, and a message. A message whose root targets an agent reads `message_to` and then the
   *  agent. */
  kinds: {
    ask: "Question",
    comment: "Comment",
    message: "Message",
    message_to: "Message to",
    text: "Comment on text",
  },
  /** The row's states beside the card's own (content ROW-2, GONE-1 and TEXT-4). How an ask was
   *  closed is `refs/actor.ts`'s `ASK_RESOLUTION_WORDS` and an open ask's urgency is
   *  `inbox/ask-urgency.ts`'s `URGENCY_LABELS`, which the row reads as the card does: the page
   *  declares each of those once, and "Retracted" is a check state's word that only
   *  `NODE_STATE_WORDS` may say. */
  row_states: {
    open: "Open",
    answered: "Answered",
    waiting: "Waiting on you",
    approved: "Approved",
    changes: "Changes requested",
    deleted: "On deleted text",
    changed: "Text changed",
  },
  row_reply: "reply",
  row_replies: "replies",
  row_in: "in",
  row_spec: "spec",
  /** The Legion daemon's name, which the page draws for its session `legion-daemon:<PROJECT>`,
   *  with the project's key after it (R7). */
  daemon: "Legion daemon",
  /** Under the words a record on text quotes: the link to its node where a view draws that node
   *  (R8). A record that a reply with a quote begins links to the post that reply answers, which
   *  Conversation draws. */
  open_in_conversation: "Open in Conversation",
  /** New thread's chooser of the agent (spec R4, content NEW-4, NEW-6, NEW-13 and NEW-17): its
   *  label, which reads "Agent (optional)" in post mode, where a post may name no agent; the words
   *  its trigger shows before a pick; the name and placeholder of its filter; and the line its
   *  list draws while the agent registry is read. */
  chooser: "Agent",
  chooser_optional: "Agent (optional)",
  choose_agent: "Choose an agent",
  chooser_filter: "Filter agents",
  loading_agents: "Loading agents…",
  /** New thread's two-way choice and the name of its group (content NEW-3): a message to the
   *  chosen agent, or a post on the issue. */
  writes: "What New thread writes",
  write_message: "Message to the agent",
  write_post: "Post on the issue",
  /** In post mode, the line under the two-way choice that says where the words go (content
   *  NEW-3): "On the issue", or "On the issue, naming" and then the chosen agent. */
  on_issue: "On the issue",
  on_issue_naming: "On the issue, naming",
  /** New thread's box: "Message" for a message to the chosen agent (R10), "Post" for a post on the
   *  issue (content NEW-17, BOX-3). */
  message_box: "Message",
  post_box: "Post",
  /** Opened records share the card's frame and reply words (REC, BOX, U2 to U5). */
  unread: "Unread",
  newest_reply: "Go to the newest reply",
  in_reply_to: "in reply to",
  in_thread: "In this thread:",
  source_to: "to",
  whole_quote: "Show the whole quote",
  fewer_quote: "Show less",
  /** The fold over a record's earlier replies (content U3, REC-8), as the shared
   *  `EarlierReplies` draws it in Threads: "Show 3 earlier replies" ("Show 1 earlier reply"),
   *  "(1 new)" after it where folded replies are unread, and "Show fewer replies" once they show.
   *  The control draws these words itself, as the `Pager` does its own, so they are declared here
   *  for every word the view draws to be a declared word of the page. */
  fold: {
    show: "Show",
    earlier_one: "earlier reply",
    earlier_many: "earlier replies",
    unread: "new",
    fewer: "Show fewer replies",
  },
  original_text: "View original text",
  open_document: "Open in document",
  open_live: "Open live conversation",
  more: "More",
  copy_reference: "Copy reference",
  resolve: "Resolve",
  reopen: "Reopen",
  resolved_by: "Resolved by",
  dismiss: "Dismiss",
  restore_inbox: "Move to Inbox",
  inbox_loading: "Loading the thread's Inbox state…",
  box: {
    key_sends: "Ctrl/⌘+Enter sends",
    replying: "Replying…",
    to: "To",
  },
  agent_states: {
    running: "Running",
    "not-running": "Not running",
    unresponsive: "Unresponsive",
    unknown: "State not known",
  },
} as const);

/** What Threads says in answer to a search of the reader's (content ST-13): "No thread of this
 *  issue holds" and the words they typed, then the full stop. */
export const THREADS_ANSWERS = freeze({
  no_match: {
    before: "No thread of this issue holds ",
    after: ".",
  },
  /** What New thread's chooser says where its search matches the name of no agent (content
   *  NEW-14): "No agent's name holds" and the words typed, then the full stop. */
  no_agent: {
    before: "No agent's name holds ",
    after: ".",
  },
} as const);

// The lists are typed as the join reads them (`PartWords`): two parts with tables of their own
// give `WORD_FILES.flatMap` two element types it cannot join, so each holds `unknown`.
const UNASKED: readonly unknown[] = [THREADS_WORDS];
const ANSWERS: readonly unknown[] = [THREADS_ANSWERS];

export default {
  add: {
    ANSWER_LINES: {
      /** A failed read of an opened thread's Inbox state, beside Retry. */
      threads_inbox_unreadable: "Could not read the thread's Inbox state.",
      /** The shared comment-action queue's default refusal. */
      threads_action_failed: "Could not save this action.",
      /** The address of a reply in an opened untargeted note (content NOTE-3). */
      threads_no_agent: "A reply here is sent to no agent.",
      /** A page of the list that failed, beside its Retry (content ST-7): the comments', the
       *  messages' or the questions' page. */
      threads_unreadable: "Could not load the threads.",
      /** A page of the list that failed while a search narrows it, beside its Retry (ST-15). */
      threads_search_unreadable: "Could not search the threads.",
      /** The read of the threads with new replies to the reader (`me/replies`) that failed,
       *  beside its Retry (ST-7a): Waiting on me's rows and its count, and the marks. */
      threads_replies_unreadable: "Could not read the threads with new replies to you.",
      /** The read of the reader's login that failed, beside its Retry (ST-7b): Mine, the marks and
       *  whose turn an open ask is. */
      threads_login_unreadable: "Could not read who you are.",
      /** With's issue-agents read failed or could not read the Legion registry (SF-7). Retry
       *  reads the list again instead of silently offering an incomplete list. */
      threads_people_unreadable: "Could not load the people and agents.",
      /** The reads of the reader's state and the issue's events that failed, beside its Retry
       *  (ST-7c): the rows stand with no mark. */
      threads_marks_unreadable: "Could not read which replies are new.",
      /** One record's read that failed, beside its Retry (ST-10). */
      threads_record_unreadable: "Could not load the thread.",
      /** A build that answers a thread page with the route's bare list, as one from before the
       *  pages does while a release rolls out (`threadPageNotOffered`), beside its Retry (ST-8). */
      threads_older_build:
        "The server that answered cannot list threads yet, because a new release is in progress.",
      /** What the record column says for `/threads/<id>` whose id names no record of the issue
       *  (R12, ST-9). It answers an address the reader followed, as part L's lines for an address
       *  the outline cannot find do (`ADDRESS_FALLBACK_WORDS`). */
      threads_not_found: "This issue holds no thread at this address.",
      /** What a box that writes a reply to a message says beside its Retry where its send failed
       *  and Dispatch gave no words of its own, as for a lost connection (R9). */
      threads_reply_not_sent: "Could not post your reply.",
      /** What New thread's box, which writes a new thread's first message, says there (R10). */
      threads_message_not_sent: "Could not send the message.",
      /** What a box that writes a message says before its send, where the live session its
       *  message goes to advertises no delivery mode, as `plainDelivery`'s contract and a
       *  message box on `main` (`MentionComposer`) say (R10): New thread's, once the reader
       *  chose the agent, and each box of an opened record. */
      threads_no_delivery:
        "This agent advertises no delivery mode, so a message sent to it records a failed attempt.",
      /** The agent registry's read that failed under New thread's chooser (content NEW-15), with
       *  `threads_agents_retry` after it and no Retry: the shell's one poller reads the registry
       *  again every 15 seconds by itself. */
      threads_agents_unreadable: "Could not load the agents.",
      threads_agents_retry: "The list tries again every 15 seconds.",
    },
    EMPTY_STATE_LINES: {
      /** All, where the issue holds no thread that All lists (R3, content ST-3). */
      threads: "This issue has no threads yet.",
      /** Mine, where no thread of the issue holds a write of the reader's (R4, ST-4). */
      threads_mine: "No thread of this issue holds anything you wrote.",
      /** Waiting on me, where no thread the reader wrote in holds a write they have not read
       *  (R6, ST-4). */
      threads_waiting: "No thread waits on you.",
      /** Agents, where the issue holds no thread between agents (R5, ST-5). */
      threads_agents: "No thread of this issue is between agents alone.",
      /** Any choice whose filters leave no row (content ST-14). */
      threads_filtered: "No thread matches these filters.",
      /** A field's list of Filter whose search matches no value (content SF-5 to SF-7). */
      threads_no_kind: "No kind matches.",
      threads_no_state: "No state matches.",
      threads_no_person: "No person or agent matches.",
      /** New thread's chooser, where the agent registry lists no agent and the issue records no
       *  role (content NEW-13 to NEW-15): the words the Inbox's recipient list says there. */
      threads_no_agents: "No agent is connected.",
    },
    FILTER_SIGNAL_WORDS: {
      /** After the number of the rows of Waiting on me, on the Threads control (R1). */
      new_replies: "with new replies to you",
    },
  },
  unasked: UNASKED,
  answers: ANSWERS,
} as const satisfies PartWords;
