/**
 * The helpers that only the rows of `e2e/issue-page-threads.e2e.ts` read (dispatch://INFRA-5704):
 * the contract between those rows and the Threads view, the seed, the reads that say what each row
 * expects, and the readers of what the view draws.
 *
 * The rows were written before INFRA-5704's view existed, and Threads' reviewed design
 * (dispatch://INFRA-6935) changed the rows whose reading it changed: the bar's switch of the four
 * choices, pages with the shared `Pager`, one column below a 1,304 px column, the row's kind,
 * state and authors, the record's fold, order and one box, and New thread in the bar. This file
 * imports only modules that exist on `main`: nothing under `features/issue-page/threads/` and not
 * the view's words file. Every word and selector it reads is a literal constant under "The
 * contract" below.
 *
 * Each row derives what it expects from the server's records, read through the API with the reads
 * the view sends, and never from a count written here. The oracles below hold the spec's rules
 * (R3 to R8) over those reads: which records a thread gives, the order and the pages of each
 * choice, and the count of new writes of each row.
 */

import { randomUUID } from "node:crypto";
import type {
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  DispatchEvent,
  IssueCollaborators,
  MessageThreadPage,
} from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";

import { routeUrl } from "../web/src/api/paths";
import type {
  Actor,
  Agent,
  CommentWithTrees,
  MessageWithTrees,
  MyReplyRow,
} from "../web/src/api/types";
import { CONTROL } from "../web/src/components/control-names";
import { isDecisionAsk } from "../web/src/features/inbox/ask-decision";
import { agentRoleWord } from "../web/src/features/issue-page/agent-role";
import { isViewer } from "../web/src/features/refs/actor";
import { partyOfAddress } from "../web/src/features/refs/party-mention";
import { mentionOptions, stoppedRoleOptions } from "../web/src/features/refs/party-options";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { type FakeSession, legionAgentEntry, setLegionAgents, setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  deleteComment,
  getIssue,
  getIssueEvents,
  getMyState,
  listAgents,
  listMyReplies,
  putIssueState,
  replyToCommentBlock,
  replyToMessageBlock,
  resolveAsk,
  userHeaders,
} from "./api";
import { literal } from "./dashboard-support";
import { control } from "./filters";
import { issuePage, presetChooser, presetMenu, presetRow } from "./issue-page";
import { expandedState, settledState } from "./settled";

// =============================================================================================
// The contract between these rows and the Threads view
// =============================================================================================
//
// The rows read the Threads view only through the words and the selectors below. The view's code
// and its words file (`features/issue-page/page-words-threads.ts`) draw each of them exactly as it
// is written here. Each constant says which element carries it. Where a role and an accessible
// name can name a thing, the rows read it so. Where a role cannot, they read a `data-` attribute.
//
// The page's own convention holds inside the view: the view's words carry `data-page-chrome`, and
// every value that is no word of the page stands inside an element that carries
// `data-author-text` (`page-structure.ts`). Such a value is an entry's text, a name, a role token,
// a key, a count, or a session's directory. Every time stands inside a `time` element.

/** The view's name. From 1280 px up it names the view row's toggle `button` (`aria-pressed`),
 *  whose `[data-preset-name]` reads it. Below 1280 px it starts the name of the one control's
 *  menu `radio`. The control stands right after Decisions. The view itself is a `region` (a
 *  `section` with `aria-label`) of the same name inside `[data-issue-page]`, which holds the
 *  list column and, while a record or New thread is open, the record column. */
export const THREADS = "Threads";

/** The view's token: the address `/issues/<KEY>/threads`, and the value of the view row's count
 *  `[data-preset-count="threads"]`, which holds the number alone. */
export const THREADS_TOKEN = "threads";

/** The words after the control's count (R1). The count's element stands in the signal that
 *  `IssuePresets.tsx` draws, so from 1280 px up the toggle's accessible description is
 *  `<N> with new replies to you`, and below 1280 px the menu item's accessible name is
 *  `Threads <N> with new replies to you`. Neither the count nor these words are drawn at 0. */
export const NEW_REPLIES = "with new replies to you";

/** The four choices (R2; dispatch://INFRA-6935, content CH-1 and CH-9): the parts of the bar's
 *  switch, a `group` named `THREAD_LIST` whose parts are `button`s carrying `aria-pressed`, each
 *  named its word (`choiceName`), Waiting on me's with its count after it ("Waiting on me 3")
 *  while it counts a row, in the order of `CHOICE_ORDER`. One is pressed at a time. On a phone
 *  the switch stands in the panel `THREAD_OPTIONS` opens, and the phone's bar names the choice that
 *  is on (`SELECTORS.phoneChoice`). A press writes the choice into the address (`?choice=`, content
 *  CH-5). While the address names no choice, Threads opens on All: content CH-2 opens on All where
 *  opening on Waiting on me would read a thread for each of its rows (plan check 14). */
export const CHOICES = {
  agents: "Agents",
  all: "All",
  mine: "Mine",
  waiting: "Waiting on me",
} as const;

/** The order the choices are drawn in, left to right (content CH-1). */
export const CHOICE_ORDER = ["waiting", "mine", "all", "agents"] as const;

export type Choice = (typeof CHOICE_ORDER)[number];

/** The accessible name of `choice`'s part of the switch: its word, and Waiting on me's count after
 *  it while it counts a row. */
export function choiceName(choice: Choice): RegExp {
  return new RegExp(`^${literal(CHOICES[choice])}( \\d+)?$`);
}

/** The name of the bar's switch of the four choices (content CH-9). */
export const THREAD_LIST = "Thread list";

/** On a phone, the bar's `button` named exactly this, which opens a `dialog` of the same name
 *  holding the switch, Filter and View (content PH-2). */
export const THREAD_OPTIONS = "Thread options";

/** The bar's one main action (content SF-1, NEW-1): a `button` named exactly this, which carries
 *  `data-control="bar-action"` and stands in the list column, in the bar's line and in the phone's
 *  bar alike. It opens New thread in the record column. */
export const NEW_THREAD = "New thread";

/** The list's pages (content PG-1 to PG-8): the shared `Pager` (`data-control="pager"`) under the
 *  rows, `PAGE_ROWS` rows a page, each page in place of the one before it. Its count line reads
 *  `Threads <from>–<to> of <N>`: the rows of the page shown, and N every row the choice holds,
 *  which is the rows read and each route's `remaining` for All, Mine and Agents, and the rows of
 *  `me/replies` for Waiting on me. "Page <p> of <q>" says where the page shown stands, and
 *  "‹ Previous" and "Next ›" step to the page before it and after it. A route's next page is read
 *  once the reader steps to a page that needs it, and never earlier. */
export const PAGER_COUNT = /^Threads (\d+)–(\d+) of (\d+)$/;
export const PAGE_LINE = /^Page (\d+) of (\d+)$/;
export const PREVIOUS_PAGE = "‹ Previous";
export const NEXT_PAGE = "Next ›";
export const PAGE_ROWS = 20;

/** The Legion daemon's name, wherever a row or an entry names its session
 *  (`legion-daemon:<PROJECT>`): these words, a middle dot, and the project's key (`daemonName`).
 *  The page never draws the session's id there. */
export const DAEMON_WORDS = "Legion daemon";

/** The Legion daemon's whole name on `project`'s issues. */
export function daemonName(project: string): string {
  return `${DAEMON_WORDS} · ${project}`;
}

/** The words of a record's kind (R7; content ROW-1, QR-1), which `[data-thread-kind]` draws and
 *  its `title` holds whole. The kind is read from the record's root entry: the thread's root, or
 *  for a record that a reply with a quote begins, that reply. An ask reads as the card names it:
 *  an approval request by its `kind`, a decision where it carries `block_id` and
 *  `block_artifact`, else a question. A message whose root entry targets an agent reads
 *  `Message to <agent>`: the role's token for `role:<token>`, and for `session:<id>` that
 *  session's name as the row names its authors. An agent's untargeted root reads `Note`, and any
 *  other message, such as a record that a reply with a quote begins, `Message`. */
export const KIND_WORDS = {
  approval: "Approval request",
  comment: "Comment",
  decision: "Decision",
  message: "Message",
  messageTo: "Message to",
  note: "Note",
  question: "Question",
  text: "Comment on text",
} as const;

/** The state a row draws after its kind in `[data-thread-state]`, and a record's head in its own
 *  (content ROW-2, GONE-1, TEXT-4, POST-5): an open ask "Waiting on you" where its turn is the
 *  reader's, else "Open"; a settled ask how it closed, or for an answered approval request where
 *  its documents stand; a comment thread on a deleted block, resolved, or on text that changed. A
 *  message draws none. */
export const STATE_WORDS = {
  answered: "Answered",
  approved: "Approved",
  changed: "Text changed",
  changes: "Changes requested",
  declined: "Declined",
  deleted: "On deleted text",
  open: "Open",
  resolved: "Resolved",
  retracted: "Retracted",
  waiting: "Waiting on you",
  withdrawn: "Withdrawn",
} as const;

/** The words a row's state (`SELECTORS.state`) and an opened record's head (`SELECTORS.gone`)
 *  draw for a record on text that is gone (R7, R8; content GONE-1): a block deleted from its
 *  document, and a node deleted in Graph once dispatch://INFRA-1253's node anchor is on the base.
 */
export const GONE_NODE = STATE_WORDS.deleted;

/** The words of a record's link to its node (R8), which the element `SELECTORS.nodeLink` names
 *  holds exactly. */
export const OPEN_IN_CONVERSATION = "Open in Conversation";

/** The narrowest view in which an opened record or New thread stands beside the list (content
 *  LS-4, LS-9), split by the shared divider, a `separator`. In a narrower view Threads shows one
 *  column at a time (content section 14): the record or New thread in the list's place. */
export const SPLIT_FROM = 1304;

/** Where Threads shows one column, the `button` over an opened record and over New thread, named
 *  exactly this, which returns to the list (content PH-4). */
export const BACK_TO_LIST = "Back to the list";

/** The line the record column draws for `/threads/<id>` whose id names no record of the issue
 *  (R12): a `p` inside `[data-thread-main]` holding exactly these words. */
export const NOT_FOUND_LINE = "This issue holds no thread at this address.";

/** New thread's chooser (R10; spec R4, content NEW-4 to NEW-15): `AgentRecipientList`'s single
 *  choice, labelled exactly this. Its trigger is a `button` named this and then what it shows,
 *  "Choose an agent" or the chosen agent's name; its open list is a `listbox` named
 *  `<CHOOSER> options` holding one `option` per agent, named by the agent's name and then its
 *  state, the chosen one `aria-selected="true"`. The rows read it through the chooser's locators
 *  of `e2e/threads-design.ts`. */
export const CHOOSER = "Agent";

/** The chooser's filter: the shared `SearchBox` at the head of its open list, a `combobox` named
 *  exactly this, which holds the caret as New thread opens (content NEW-5). The chooser lists only
 *  the agents whose name holds what it holds. */
export const CHOOSER_FILTER = "Filter agents";

/** New thread's box in message mode: a `textbox` named exactly this. It offers no `@` (R11). */
export const NEW_THREAD_BOX = "Message";

/** New thread's box in post mode (content NEW-3, NEW-17): a comment box, a `textbox` named exactly
 *  this, which offers `@` (content BOX-6). The mode is a press on New thread's `button` named
 *  "Post on the issue". */
export const POST_BOX = "Post";

/** The box of an opened record (R9; content BOX-1, U4): one at a time, at its foot next to the
 *  newest reply, or under the entry whose Reply opened it: a `textbox` named exactly this. A
 *  comment record's and a settled ask's box is a `MentionComposer` box with the picker, and a
 *  message record's box offers no `@`. */
export const REPLY_BOX = "Reply";

/** New thread's `button` that sends, named exactly this, disabled until an agent is chosen and
 *  the box holds words (content NEW-17). A record's box sends with `REPLY` (content BOX-7). */
export const SEND = "Send";

/** Each entry's control that opens a box under it, and the `button` that sends a record's box
 *  (content REC-9, BOX-7): named exactly this. On a phone an entry's Reply draws its mark alone,
 *  its word still its name. */
export const REPLY = "Reply";

/** The control on the reader's own comment that opens its words to edit: a `button` named
 *  exactly this, its mark beside its word, and on a phone its mark alone, its word still its name
 *  (content REC-9). No message carries it. */
export const EDIT = "Edit";

/** The fold over an opened record's earlier replies (content U3, REC-8): a `button` named
 *  `Show <N> earlier replies` (`Show 1 earlier reply`), with ` (<M> new)` after it where M of them
 *  are unread, and named `SHOW_FEWER` once they show. */
export const EARLIER_REPLIES = /^Show \d+ earlier repl(?:y|ies)(?: \(\d+ new\))?$/;
export const SHOW_FEWER = "Show fewer replies";

/** The fold's name while `count` replies fold, `unread` of them unread. */
export function earlierReplies(count: number, unread: number): string {
  const words = `Show ${count} earlier ${count === 1 ? "reply" : "replies"}`;
  return unread === 0 ? words : `${words} (${unread} new)`;
}

/** The order control on an opened record's thread head, `[data-thread-head]` (content U3,
 *  REC-7): a `button` named by the order that is on, Oldest first by default, which a press turns
 *  over. */
export const THREAD_ORDER = {
  newest: "Thread order: Newest first",
  oldest: "Thread order: Oldest first",
} as const;

/** The selectors the rows read where no role names the element. */
export const SELECTORS = {
  /** The list's head, which holds the bar: its switch of the four choices, and its controls. */
  choices: "[data-thread-choices]",
  /** The list column: the bar, the rows of the page shown in their order, and the `Pager`. With
   *  nothing open it takes the view's whole width. Beside a record (`SPLIT_FROM`) it stands at the
   *  left of the record column; in one column a record or New thread stands in its place. */
  list: "[data-thread-list]",
  /** One row, whose value is its record's id: the ask's id, the id of a comment thread's first
   *  comment or of a message thread's root, or the id of the reply with a quote that begins the
   *  record. It holds exactly one `a`, whose `href` is `/issues/<KEY>/threads/<record id>` with
   *  the address's query. The row of the open record carries `aria-current="true"` (ROW-13). */
  row: "[data-thread-row]",
  /** The row's kind, the words of `KIND_WORDS`, with the whole kind in its `title`: a long agent's
   *  name is cut at a word. */
  kind: "[data-thread-kind]",
  /** The row's state, the words of `STATE_WORDS`, absent where the row has none. */
  state: "[data-thread-state]",
  /** The row's first line: the root entry's text up to its first line break, cut in script at a
   *  word with `…` (U+2026) where it runs past two lines of the row, with the whole line in its
   *  `title`. No `text-overflow` and no `line-clamp` cut it, and it does not scroll. */
  firstLine: "[data-thread-first-line]",
  /** The record's first author (content ROW-8): an avatar and the name, the whole name in its
   *  `title`. Authors are named each once, in the order of their first entry: a person by login,
   *  an agent by its session's title, the Legion daemon by `daemonName`. */
  person: "[data-thread-person]",
  /** Each author after the first, up to two, as an avatar alone, its name in its `title`. */
  avatar: "[data-thread-avatar]",
  /** After the third author, `+<N>`: how many authors it does not draw. */
  more: "[data-thread-more]",
  /** The row's last activity: the `time` inside `[data-thread-activity]` whose `datetime` is
   *  the record's last activity (`Timestamp`). */
  activity: "[data-thread-activity] time[datetime]",
  /** The row's count of new writes (R7): its text is the number, or the number and `+`, such as
   *  `3+`. A row with no counted write draws no such element. */
  mark: "[data-thread-mark]",
  /** An opened record's head state where its text is gone, the words of `GONE_NODE`. */
  gone: "[data-thread-gone]",
  /** The record column, drawn only while a record or New thread is open (content ST-6): an
   *  opened record, New thread, or the line of a record that cannot be drawn. */
  main: "[data-thread-main]",
  /** The opened record, whose value is the record's id. */
  record: "[data-thread-record]",
  /** Above a record on text's root, the words it quotes: the anchor's quote, or the quote of the
   *  reply that begins the record. */
  quote: "[data-thread-quote]",
  /** One entry of the opened record, whose value is the entry's id and whose `data-depth` is its
   *  depth: 0 for the record's root, and one more than the entry it answers for a reply. Entries
   *  are siblings in document order, each reply after the entry it answers and that entry's
   *  earlier replies, and each reply stands to the right of the entry it answers. Each holds its
   *  author's name, a `time` whose `datetime` is its creation, its whole words, and `REPLY`. A
   *  question's record is the ask card (`[data-ask-card]`), whose replies are `[data-reply]`. */
  entry: "[data-thread-entry]",
  /** One box of the opened record or of New thread: `foot` for the box next to a record's newest
   *  reply, the id of the entry it answers for a box under an entry, and `new` for New thread's
   *  box. */
  box: "[data-thread-box]",
  /** New thread, in the record column, with its chooser and its box. */
  newThread: "[data-new-thread]",
  /** A record on text's link to its node where a view draws it, holding the words of
   *  `OPEN_IN_CONVERSATION`: for a quoting reply's record, its quoted post in Conversation. The
   *  link of a comment anchored on text is owed until dispatch://INFRA-1253's node anchor is on
   *  the base. */
  nodeLink: "[data-thread-node-link]",
  /** On a phone, Threads' one bar (content PH-2), and in its name place the choice that is on,
   *  with Waiting on me's count while it is on. */
  phoneBar: "[data-threads-phone-bar]",
  phoneChoice: "[data-threads-phone-choice]",
} as const;

/** `/issues/<key>/threads`, with `id` the record's own address, and with `choice` the choice the
 *  address names. */
export function threadsPath(key: string, id?: string, choice?: Choice): string {
  const path = id === undefined ? `/issues/${key}/threads` : `/issues/${key}/threads/${id}`;
  return choice === undefined ? path : `${path}?choice=${choice}`;
}

/** A page address that ends with `path`, the address's query after it or none. */
export function atAddress(path: string): RegExp {
  return new RegExp(`${literal(path)}(\\?[^#]*)?$`);
}

/** The view row's Threads toggle, from 1280 px up. */
export function threadsToggle(page: Page): Locator {
  return presetRow(page).getByRole("button", { exact: true, name: THREADS });
}

/** The one control's menu choice for Threads, below 1280 px, while the menu is open. */
export function threadsMenuItem(page: Page): Locator {
  return presetMenu(page).getByRole("radio", { name: new RegExp(`^${THREADS}( |$)`) });
}

/** The count the Threads control draws, in either shape of the row. */
export function threadsCount(page: Page): Locator {
  return presetRow(page).locator(`[data-preset-count="${THREADS_TOKEN}"]`);
}

/** The Threads view. */
export function threadsView(page: Page): Locator {
  return issuePage(page).getByRole("region", { exact: true, name: THREADS });
}

/** The list column. */
export function threadsList(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.list);
}

/** The record column. */
export function threadsMain(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.main);
}

/** The divider between the list and an opened record, where they stand side by side. */
export function threadsDivider(page: Page): Locator {
  return threadsView(page).getByRole("separator");
}

/** Threads' one bar on a phone, and the choice its name place names. */
export function phoneBar(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.phoneBar);
}
export function phoneChoice(page: Page): Locator {
  return phoneBar(page).locator(SELECTORS.phoneChoice);
}

/** The panel "Thread options" opens on a phone. */
export function phoneOptions(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: THREAD_OPTIONS });
}

/** The bar's switch of the four choices, wherever it stands: in the bar's line, or on a phone in
 *  the panel "Thread options" opens. */
export function choiceSwitch(page: Page): Locator {
  return threadsView(page)
    .getByRole("group", { exact: true, name: THREAD_LIST })
    .or(phoneOptions(page).getByRole("group", { exact: true, name: THREAD_LIST }));
}

/** One choice's part of the switch. */
export function choiceButton(page: Page, choice: Choice): Locator {
  return choiceSwitch(page).getByRole("button", { name: choiceName(choice) });
}

/** Every row the list draws, in order. */
export function threadRows(page: Page): Locator {
  return threadsList(page).locator(SELECTORS.row);
}

/** The row of the record `id`. */
export function threadRow(page: Page, id: string): Locator {
  return threadsList(page).locator(`${SELECTORS.row}[data-thread-row="${id}"]`);
}

/** The list's `Pager`. */
export function threadsPager(page: Page): Locator {
  return control(threadsList(page), CONTROL.pager);
}

/** The opened record. */
export function openedRecord(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.record);
}

/** The entry `id` of the opened record. */
export function recordEntry(page: Page, id: string): Locator {
  return openedRecord(page).locator(`${SELECTORS.entry}[data-thread-entry="${id}"]`);
}

/** The box `which` of the opened record: `foot`, or the id of the entry it answers. */
export function recordBox(page: Page, which: string): Locator {
  return openedRecord(page).locator(`${SELECTORS.box}[data-thread-box="${which}"]`);
}

/** The fold over the opened record's earlier replies, while they fold. */
export function foldControl(page: Page): Locator {
  return openedRecord(page).getByRole("button", { name: EARLIER_REPLIES });
}

/** The order control of the opened record's thread head, named by the order `on`. */
export function orderControl(page: Page, on: keyof typeof THREAD_ORDER): Locator {
  return openedRecord(page)
    .locator("[data-thread-head]")
    .getByRole("button", { exact: true, name: THREAD_ORDER[on] });
}

/** New thread, opened. */
export function newThreadPanel(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.newThread);
}

/** The control that returns to the list where Threads shows one column. */
export function backToList(page: Page): Locator {
  return threadsView(page).getByRole("button", { exact: true, name: BACK_TO_LIST });
}

// =============================================================================================
// The seed
// =============================================================================================

/** The person every row signs in as: `phase` (`e2e/issue-page.ts`) signs alice in. */
export const READER = "alice";

/** Another person, who begins two message threads and replies to the reader's post. */
export const OTHER = "bob";

/** The agent that plans the issue: it replies, asks, writes a note and writes on the spec. */
export const PLANNER: Actor = {
  id: "threads-planner",
  kind: "session",
  origin: { session_title: "Planner (threads)" },
};

/** The agent that reviews: it begins the thread between agents and replies. */
export const REVIEWER: Actor = {
  id: "threads-reviewer",
  kind: "session",
  origin: { session_title: "Reviewer (threads)" },
};

/** The agent that answers one block of the reader's message with a quote. */
export const TESTER: Actor = {
  id: "threads-tester",
  kind: "session",
  origin: { session_title: "Tester (threads)" },
};

/** The bearer options that write as `actor`. */
function as(actor: Actor) {
  return { actor, as: "agent" as const };
}

/** The Legion project token the fake registry's entries are written under (`roleToken`). */
const LEGION_TOKEN = "threadslegion";

/** The sentences of the seeded issue's spec that its comments on text quote. */
const QUOTES = {
  agentText: "counts what is new",
  filler: [
    "reads three routes",
    "names who is in the thread",
    "opens the whole thread",
    "keeps the pages it drew",
  ],
  text: "merges them by last activity",
} as const;

const SPEC_TEXT = [
  ":::requirement{#r1}",
  "The list reads three routes and merges them by last activity.",
  ":::",
  "",
  ":::requirement{#r2}",
  "Each row names who is in the thread and counts what is new.",
  ":::",
  "",
  ":::requirement{#r3}",
  "A press opens the whole thread, and the list keeps the pages it drew.",
  ":::",
  "",
].join("\n");

/** The first line of the second message thread's root: longer than the two lines a row draws at
 *  every width, so the row cuts it at a word with an ellipsis (R7, the design's ROW-6). A row at
 *  1440 px draws a 277-character line whole in two lines, so the line holds two such sentences. */
export const LONG_FIRST_LINE =
  "This first line runs well past the width of any row the list can draw, because a row shows " +
  "the first line of its root and cuts it at a word with an ellipsis where the line is longer " +
  "than the row, so a reader sees where the words stop and that more of them follow in the thread. " +
  "It goes on past the second line of the widest row too, since a row draws at most two lines of " +
  "its first line and cuts the rest at a word, so this line is cut at every width the rows read.";

/** What one filler of the seed is: a comment the reader writes, a comment the planner writes on
 *  the spec's text, a question the planner asks and the reader answers, or a message the reader
 *  sends to the planner's role. */
type Filler = "ask" | "comment" | "message" | "text";

/** The fillers written before the main threads, between them and the reader's last read of the
 *  issue, and after: the three routes interleave in time, so no route's first page holds All's
 *  first 20 threads alone, All draws three pages, and the planner's comments on text stand on
 *  All's second page (row 12). */
const FILLERS = {
  after: ["message", "comment", "ask", "comment", "text", "message", "comment", "ask", "comment"],
  before: [
    "comment",
    "ask",
    "message",
    "comment",
    "ask",
    "message",
    "comment",
    "ask",
    "message",
    "comment",
    "text",
    "message",
    "comment",
    "ask",
    "comment",
    "text",
    "message",
    "ask",
    "comment",
    "message",
  ],
  between: ["comment", "ask", "message", "text", "comment", "ask", "message", "comment", "ask"],
} as const satisfies Record<string, readonly Filler[]>;

/** What `seedThreads` wrote, by the ids the rows read. */
export interface ThreadsSeed {
  readonly key: string;
  readonly project: string;
  /** The second issue, where more than 200 events stand after the reader's last read. */
  readonly second: { readonly key: string; readonly note: string } | null;
  readonly messages: {
    /** The first message thread: the reader's message to the planner's role. */
    readonly first: string;
    /** The planner's reply to it, and the reader's reply to that reply. */
    readonly firstAgentReply: string;
    readonly firstPersonReply: string;
    /** The planner's two replies after the reader last read the thread. */
    readonly firstLate: readonly [string, string];
    /** The second: the reader began it and wrote last, after the first's last reply. */
    readonly second: string;
    /** The third: another person began it, and the agent replied after the reader's last read. */
    readonly third: string;
    /** The fourth: another person began it, and the reader wrote last. */
    readonly fourth: string;
    /** The agent's note: a root with no target that no person answered. */
    readonly note: string;
    /** The thread between agents, and the planner's reply in it. */
    readonly agents: string;
    readonly agentsReply: string;
    /** The thread the Legion daemon began. */
    readonly daemon: string;
    /** The reader's message whose block the tester answers with a quote, and that reply. */
    readonly quoting: string;
    readonly quotingReply: string;
  };
  readonly comments: {
    /** The reader's remark, with the planner's and the daemon's replies. */
    readonly remark: string;
    /** The reader's comment on the spec's text, the planner's reply, and the reviewer's reply
     *  with a quote of that reply, which joins the record on text. */
    readonly text: string;
    readonly textReply: string;
    readonly textQuote: string;
    /** The reviewer's comment on the spec's text that no person wrote in. */
    readonly agentText: string;
    /** The two comments agents wrote to each other with no anchor. */
    readonly agentsTalk: string;
    /** The planner's status note with no anchor. */
    readonly status: string;
    /** The reader's post, the other person's reply, the planner's reply with a quote of the
     *  post's second block, and the reviewer's comment that answers that reply. */
    readonly post: string;
    readonly postReply: string;
    readonly postQuote: string;
    readonly postAnswer: string;
    /** A reply the reader wrote and deleted. */
    readonly deleted: string;
    /** The oldest comment thread but the post: it stands past the comment route's first page. */
    readonly oldestFiller: string;
  };
  readonly asks: {
    /** The open question that waits on the reader, and the reader's reply in its thread. */
    readonly open: string;
    readonly openReply: string;
    /** With `resolved` alone, else null: the planner's question that the reader wrote in, whose
     *  newest reply, the planner's, is older than the replies in the reader's remark, and which
     *  the planner resolved after them (row 3). */
    readonly resolved: string | null;
    /** The settled question with replies. */
    readonly settled: string;
  };
  /** Every name and key a row may draw: the people's logins, each agent's title and role word,
   *  the project's key and the issues' keys. */
  readonly names: readonly string[];
}

/** One filler, as `FILLERS` names it, the `index`th of the seed. Answers its thread's id. */
async function writeFiller(key: string, kind: Filler, index: number): Promise<string> {
  const n = index + 1;
  switch (kind) {
    case "comment":
      return (await createComment(key, { body: `Filler comment ${n} on the list.` })).id;
    case "text":
      return (
        await createComment(
          key,
          {
            anchor: { artifact: "spec", quote: QUOTES.filler[index % QUOTES.filler.length] ?? "" },
            body: `Filler note ${n} on the spec's words.`,
          },
          as(PLANNER)
        )
      ).id;
    case "ask": {
      const ask = await createAsk(key, { question: `Filler question ${n}?` }, as(PLANNER));
      await answerAsk(ask.id, {
        expected_edited_at: null,
        selected: [],
        text: `Filler answer ${n}.`,
      });
      return ask.id;
    }
    case "message":
      return (
        await createMessage(key, {
          body: `Filler message ${n} to the planner.`,
          delivery: "aside",
          target: "role:planner",
        })
      ).id;
  }
}

/** Writes `kinds` in order, numbered from `from`. Answers each thread's id. */
async function writeFillers(
  key: string,
  kinds: readonly Filler[],
  from: number
): Promise<string[]> {
  const ids: string[] = [];
  for (const [at, kind] of kinds.entries()) ids.push(await writeFiller(key, kind, from + at));
  return ids;
}

/** How many events the second issue holds after the reader's last read of it: more than the
 *  200 newest the events read answers (R7's "+"). */
const PAST_TWO_HUNDRED = 205;

/** The second issue: an agent's note the reader last read before more than 200 events, then a
 *  thread of agents alone with no anchor that writes those events, then a reply in the note's
 *  thread, which the reader did not write in. */
async function seedSecondIssue(
  project: string
): Promise<{ readonly key: string; readonly note: string }> {
  const issue = await createIssue({ project, title: "Threads past the newest 200 events" });
  const note = await createMessage(
    issue.key,
    { body: "The second issue's note to its people." },
    as(PLANNER)
  );
  await putIssueState(issue.key, { last_read_seq: (await getIssue(issue.key)).last_seq });
  const root = await createComment(
    issue.key,
    { body: "The event log of this issue." },
    as(REVIEWER)
  );
  for (let at = 1; at < PAST_TWO_HUNDRED; at += 10) {
    await Promise.all(
      Array.from({ length: Math.min(10, PAST_TWO_HUNDRED - at) }, (_unused, step) =>
        createComment(
          issue.key,
          { body: `Event ${at + step} of the log.`, reply_to: root.id },
          as(REVIEWER)
        )
      )
    );
  }
  await createMessage(
    issue.key,
    { body: "A reply after the newest 200 events began.", in_reply_to: note.id },
    as(REVIEWER)
  );
  return { key: issue.key, note: note.id };
}

/** Row 3's question: the planner asks it, the reader writes in it, and the planner answers the
 *  reader there. Answers the ask's id; `seedThreads` has the planner resolve it later. */
async function writeResolvedQuestion(key: string): Promise<string> {
  const question = await createAsk(
    key,
    { question: "Does a resolved question keep its place in Waiting on me?" },
    as(PLANNER)
  );
  await createComment(key, { ask_id: question.id, body: "By its reply or by its resolution?" });
  await createComment(
    key,
    { ask_id: question.id, body: "By its newest reply, as the route orders it." },
    as(PLANNER)
  );
  return question.id;
}

/**
 * The Verification document's "The seed", with its quoting message reply (R8), written through the
 * routes a person and an agent write through, in an order that sets each thread's last activity
 * and the reader's last read of the issue where the rows need them. The project's key is fresh,
 * as `mainHolds` in `e2e/dashboard-seed.ts` makes one, so no row depends on another's records.
 * With `second`, the second issue too (rows 4 and 10). With `resolved`, a question the reader
 * wrote in that the planner resolves after the replies in the reader's remark (row 3).
 */
export async function seedThreads(
  options: { readonly resolved?: boolean; readonly second?: boolean } = {}
): Promise<ThreadsSeed> {
  const project = `P${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
  const daemon: Actor = { id: `legion-daemon:${project}`, kind: "session" };
  await createProject({ key: project, name: "Threads" });
  const issue = await createIssue({ project, spec: SPEC_TEXT, title: "Threads of one issue" });
  const key = issue.key;

  // The post comes first, so its thread is the oldest comment thread and stands past the comment
  // route's first page (row 15 looks a reply that begins a record up). The planner's reply quotes
  // the post's second block, and the reviewer answers that reply.
  const post = await createComment(key, {
    body: "The list reads three routes.\n\nEach route answers twenty threads at a time.",
  });
  const postReply = await createComment(
    key,
    { body: "Twenty is the size the server holds to.", reply_to: post.id },
    { login: OTHER }
  );
  const postQuote = await replyToCommentBlock(
    key,
    post.id,
    "b2",
    { body: "Why twenty and not fifty?", occurrence: 0, quote: "twenty threads" },
    as(PLANNER)
  );
  const postAnswer = await createComment(
    key,
    { body: "Fifty would not fit the first screen.", reply_to: postQuote.id },
    as(REVIEWER)
  );

  // The first filler is a comment of the reader's, and a reply the reader writes and deletes
  // follows it at once: the server counts a deleted entry's time in its thread's last activity,
  // so the thread stays the oldest comment thread but the post, past the route's first page.
  const oldestFiller = await writeFiller(key, FILLERS.before[0], 0);
  const deleted = await createComment(key, {
    body: "A reply the reader takes back.",
    reply_to: oldestFiller,
  });
  await deleteComment(deleted.id);
  let written = 1;
  written += (await writeFillers(key, FILLERS.before.slice(1), written)).length;

  // The threads no person wrote in, and the agents' posts with no anchor.
  const note = await createMessage(
    key,
    { body: "The planner reads the spec before it writes the plan." },
    as(PLANNER)
  );
  const agentsTalk = await createComment(
    key,
    { body: "The plan needs one more task." },
    as(REVIEWER)
  );
  await createComment(key, { body: "Added it.", reply_to: agentsTalk.id }, as(PLANNER));
  const status = await createComment(key, { body: "Status: the plan is written." }, as(PLANNER));
  const agents = await createMessage(
    key,
    { body: "Which reads does the list send?", delivery: "aside", target: `session:${PLANNER.id}` },
    as(REVIEWER)
  );
  const agentsReply = await createMessage(
    key,
    { body: "Three pages and the events.", in_reply_to: agents.id },
    as(PLANNER)
  );
  const agentText = await createComment(
    key,
    {
      anchor: { artifact: "spec", quote: QUOTES.agentText },
      body: "This count needs the events read.",
    },
    as(REVIEWER)
  );

  // The settled question with replies.
  const settled = await createAsk(
    key,
    { question: "Does the list keep its pages on a refresh?" },
    as(PLANNER)
  );
  await answerAsk(settled.id, {
    expected_edited_at: null,
    selected: [],
    text: "Yes, every page stays.",
  });
  await createComment(key, { ask_id: settled.id, body: "Noted." }, as(PLANNER));
  await createComment(key, { ask_id: settled.id, body: "Thank you." });

  // The fourth message thread: the other person began it, and the reader wrote last.
  const fourth = await createMessage(
    key,
    { body: "Does Agents list the agents' notes?", delivery: "aside", target: "role:planner" },
    { login: OTHER }
  );
  const fourthReply = await createMessage(
    key,
    { body: "No, only the threads between agents.", in_reply_to: fourth.id },
    as(PLANNER)
  );
  await createMessage(key, {
    body: "Good, that keeps it short.",
    in_reply_to: fourthReply.id,
  });

  // The reader's comment on the spec's text, the planner's reply, and the reviewer's reply that
  // quotes that reply, which joins the record on text (R8).
  const text = await createComment(key, {
    anchor: { artifact: "spec", quote: QUOTES.text },
    body: "Is a tie broken by the id?",
  });
  const textReply = await createComment(
    key,
    { body: "Yes, the larger id comes first.", reply_to: text.id },
    as(PLANNER)
  );
  const textQuote = await replyToCommentBlock(
    key,
    textReply.id,
    "b1",
    { body: "Which id, the root's?", occurrence: 0, quote: "larger id" },
    as(REVIEWER)
  );

  // The first message thread, up to the reader's reply.
  const first = await createMessage(key, {
    body: "Can the list show who is in each thread?",
    delivery: "aside",
    target: "role:planner",
  });
  const firstAgentReply = await createMessage(
    key,
    { body: "Yes, each author once.", in_reply_to: first.id },
    as(PLANNER)
  );
  const firstPersonReply = await createMessage(key, {
    body: "In the order they first wrote?",
    in_reply_to: firstAgentReply.id,
  });

  // The open question that waits on the reader, whose thread the reader wrote in.
  const open = await createAsk(
    key,
    { question: "Should Waiting on me leave out the daemon's threads?" },
    as(PLANNER)
  );
  const openReply = await createComment(key, {
    ask_id: open.id,
    body: "Which threads does it begin?",
  });

  // The third message thread, begun by the other person.
  const third = await createMessage(
    key,
    { body: "How many rows does a page draw?", delivery: "aside", target: "role:reviewer" },
    { login: OTHER }
  );

  const between = await writeFillers(key, FILLERS.between, written);
  written += between.length;

  // The reader's last read of the issue.
  await putIssueState(key, { last_read_seq: (await getIssue(key)).last_seq });

  await createMessage(key, { body: "Twenty rows.", in_reply_to: third.id }, as(REVIEWER));
  await createComment(key, { ask_id: open.id, body: "The ones its session begins." }, as(PLANNER));
  const firstLate = [
    (
      await createMessage(
        key,
        { body: "Yes, in that order.", in_reply_to: firstPersonReply.id },
        as(PLANNER)
      )
    ).id,
    (
      await createMessage(
        key,
        { body: "And each name once.", in_reply_to: firstPersonReply.id },
        as(PLANNER)
      )
    ).id,
  ] as const;

  // The Legion daemon's thread, which the reader replied in and an agent replied after.
  const daemonRoot = await createMessage(key, { body: "Planning started." }, as(daemon));
  await createMessage(key, { body: "Thank you.", in_reply_to: daemonRoot.id });
  await createMessage(
    key,
    { body: "The plan is on its way.", in_reply_to: daemonRoot.id },
    as(PLANNER)
  );

  // With `resolved`, the question the reader wrote in, whose newest reply, the planner's, stands
  // before the replies in the reader's remark below.
  const resolved = options.resolved === true ? await writeResolvedQuestion(key) : null;

  // The reader's remark, with the planner's reply and the daemon's.
  const remark = await createComment(key, {
    body: "The list should name the daemon by its project.",
  });
  await createComment(
    key,
    { body: "It names it by its words and the key.", reply_to: remark.id },
    as(PLANNER)
  );
  await createComment(key, { body: "Noted.", reply_to: remark.id }, as(daemon));

  // The planner resolves that question after the remark's newest reply: `me/replies` places it
  // by its own newest reply, below the remark, and its resolution makes its last activity newer.
  if (resolved !== null) {
    await resolveAsk(resolved, { kind: "resolved", reason: "Settled in the remark." }, as(PLANNER));
  }

  // The second message thread: the reader wrote last, after the first thread's last reply.
  const second = await createMessage(key, {
    body: `${LONG_FIRST_LINE}\n\nThe rest of the message.`,
    delivery: "aside",
    target: "role:reviewer",
  });
  const secondReply = await createMessage(
    key,
    { body: "Agreed.", in_reply_to: second.id },
    as(REVIEWER)
  );
  await createMessage(key, { body: "Then I will write it so.", in_reply_to: secondReply.id });

  // The reader's message whose second block the tester answers with a quote (R8).
  const quoting = await createMessage(key, {
    body: "The row draws its first line.\n\nThe line is cut at a word with an ellipsis.",
    delivery: "aside",
    target: "role:tester",
  });
  const quotingReply = await replyToMessageBlock(
    key,
    quoting.id,
    "b2",
    { body: "Cut where, at the row's edge?", occurrence: 0, quote: "cut at a word" },
    as(TESTER)
  );

  await writeFillers(key, FILLERS.after, written);

  const secondIssue = options.second === true ? await seedSecondIssue(project) : null;
  const titles = [PLANNER, REVIEWER, TESTER].map((agent) => agent.origin?.session_title ?? "");
  return {
    asks: { open: open.id, openReply: openReply.id, resolved, settled: settled.id },
    comments: {
      agentText: agentText.id,
      agentsTalk: agentsTalk.id,
      deleted: deleted.id,
      oldestFiller,
      post: post.id,
      postAnswer: postAnswer.id,
      postQuote: postQuote.id,
      postReply: postReply.id,
      remark: remark.id,
      status: status.id,
      text: text.id,
      textQuote: textQuote.id,
      textReply: textReply.id,
    },
    key,
    messages: {
      agents: agents.id,
      agentsReply: agentsReply.id,
      daemon: daemonRoot.id,
      first: first.id,
      firstAgentReply: firstAgentReply.id,
      firstLate,
      firstPersonReply: firstPersonReply.id,
      fourth: fourth.id,
      note: note.id,
      quoting: quoting.id,
      quotingReply: quotingReply.id,
      second: second.id,
      third: third.id,
    },
    names: [
      READER,
      OTHER,
      ...titles,
      ...titles.map(agentRoleWord),
      "planner",
      "reviewer",
      "tester",
      project,
      key,
      ...(secondIssue === null ? [] : [secondIssue.key]),
      DAEMON_WORDS,
    ],
    project,
    second: secondIssue,
  };
}

/** The planner as a live session holding its role, which takes every delivery mode, as the
 *  fake Envoy registry lists it (`setLiveSessions`). */
export const LIVE_PLANNER: FakeSession = {
  capabilities: ["steer", "aside", "btw"],
  dir: "/workspaces/planner",
  roles: ["planner"],
  session_id: PLANNER.id,
  title: PLANNER.origin?.session_title ?? PLANNER.id,
};

/** The parties of New thread's chooser and of the `@` picker: the planner live, holding its
 *  role, and the reviewer's Legion role on the issue, which no live session holds (R10). The
 *  registry is the fake Envoy's, which the harness gives every row. */
export async function seedParties(seed: ThreadsSeed): Promise<void> {
  await setLiveSessions([{ ...LIVE_PLANNER, last_seen: Date.now() - 5_000 }]);
  await setLegionAgents([
    legionAgentEntry({
      issue: seed.key,
      legionProject: LEGION_TOKEN,
      role: "reviewer",
      sessionId: REVIEWER.id,
      startedAt: new Date(Date.now() - 60_000).toISOString(),
    }),
  ]);
}

// =============================================================================================
// What the server holds, read as the view reads it
// =============================================================================================

/** One GET under the reader's session, its answer read as `T`. */
export async function readAs<T>(path: string, login: string = READER): Promise<T> {
  const response = await fetch(new URL(path, baseUrl), { headers: await userHeaders(login) });
  if (!response.ok) {
    throw new Error(`GET ${path} failed: ${response.status} ${await response.text()}`);
  }
  return (await response.json()) as T;
}

/** The three routes All and Mine read (R3, R4); Agents reads `messages` alone (R5). */
export type Route = "asks" | "comments" | "messages";

/** One entry of a record: a comment, a message, an ask, or an ask's answer or resolution. */
export interface Entry {
  readonly id: string;
  readonly author: Actor;
  readonly at: string;
  /** The entry this one answers, or null for the thread's root. */
  readonly answers: string | null;
  readonly body: string;
  /** The words of the block it quotes, for a reply with a quote (`reply_block.quote`). */
  readonly quote: string | null;
  readonly target: string | null;
  /** Whether the server's triggers count its writer as one who wrote in the thread: every entry
   *  but an ask's resolution (R7). */
  readonly joins: boolean;
  /** The state a record's row draws where this entry is the record's root (`STATE_WORDS`): an
   *  ask's, and a comment's as its anchor and its resolution give it; null for any other. */
  readonly state: string | null;
}

/** One record of R8: a thread, or the part of it that a reply with a quote begins. */
export interface ThreadRecord {
  /** The record's id: its address `/threads/<id>` and its row's `data-thread-row`. */
  readonly id: string;
  readonly threadId: string;
  readonly route: Route;
  readonly kind: "ask" | "comment" | "message";
  readonly onText: boolean;
  /** The words quoted above its root, for a record on text. */
  readonly quote: string | null;
  readonly root: Entry;
  /** Every entry of the record, oldest first, its root among them. */
  readonly entries: readonly Entry[];
  /** The ids an event names for an entry of the record (R7). */
  readonly ids: ReadonlySet<string>;
  /** The newest time of the record's own entries; for a whole thread, its `last_activity_at`. */
  readonly lastActivity: string;
}

/** One thread of a route's page, with its records. */
export interface ServerThread {
  readonly id: string;
  readonly route: Route;
  readonly lastActivity: string;
  /** Its records, newest first, as All draws them together at the thread's place (R3). */
  readonly records: readonly ThreadRecord[];
  /** Every entry of the thread, oldest first. */
  readonly entries: readonly Entry[];
  /** Whether it is an open ask that waits on the reader (R7). */
  readonly waitsOnReader: boolean;
  /** An ask's kind as the card names it (`KIND_WORDS`); null for a comment or a message thread. */
  readonly askKind: "approval" | "decision" | "question" | null;
}

/** One page of a route, as the view reads it. */
export interface RoutePage {
  readonly threads: readonly ServerThread[];
  readonly before: string | null;
  readonly remaining: number;
}

/** The text of a reply's quote, or null where it quotes nothing. */
function quoteOf(block: { readonly quote?: string } | null): string | null {
  const quote = block?.quote ?? "";
  return quote === "" ? null : quote;
}

/** The records of one thread by R8's rule (decision 469): a reply with a quote begins a record of
 *  its own unless the entry it answers is in a record on text already, which it then joins, and
 *  every entry that answers an entry of a record is in that record. */
function recordsOf(
  thread: Pick<ServerThread, "id" | "lastActivity" | "route">,
  kind: ThreadRecord["kind"],
  root: Entry,
  replies: readonly Entry[],
  rootQuote: string | null
): { records: ThreadRecord[]; entries: Entry[] } {
  const entries = [root, ...[...replies].sort((one, two) => compareTimestamps(one.at, two.at))];
  const built = new Map<string, { entries: Entry[]; onText: boolean; quote: string | null }>();
  const recordOf = new Map<string, string>();
  built.set(root.id, { entries: [root], onText: rootQuote !== null, quote: rootQuote });
  recordOf.set(root.id, root.id);
  for (const entry of entries.slice(1)) {
    const parent = recordOf.get(entry.answers ?? root.id) ?? root.id;
    const parentRecord = built.get(parent);
    if (entry.quote !== null && parentRecord?.onText !== true) {
      built.set(entry.id, { entries: [entry], onText: true, quote: entry.quote });
      recordOf.set(entry.id, entry.id);
    } else {
      parentRecord?.entries.push(entry);
      recordOf.set(entry.id, parent);
    }
  }
  const whole = built.size === 1;
  const records = [...built].map(([id, record]): ThreadRecord => {
    const newest = record.entries.reduce(
      (latest, entry) => (compareTimestamps(entry.at, latest) > 0 ? entry.at : latest),
      record.entries[0]?.at ?? thread.lastActivity
    );
    return {
      entries: record.entries,
      id,
      ids: new Set(record.entries.map((entry) => entry.id)),
      kind,
      lastActivity: whole ? thread.lastActivity : newest,
      onText: record.onText,
      quote: record.quote,
      root: record.entries[0] ?? root,
      route: thread.route,
      threadId: thread.id,
    };
  });
  records.sort(
    (one, two) =>
      compareTimestamps(two.lastActivity, one.lastActivity) || (two.id > one.id ? 1 : -1)
  );
  return { entries, records };
}

/** The state a comment thread's row draws (content ROW-2, GONE-1, TEXT-4, POST-5), as the
 *  comment that is its record's root gives it: on a deleted block, resolved, or on text that
 *  changed while its block stands. */
function commentState(comment: CommentWithTrees): string | null {
  if (comment.anchor?.block_deleted === true) return STATE_WORDS.deleted;
  if (comment.resolved) return STATE_WORDS.resolved;
  if (comment.anchor?.orphaned === true && comment.anchor.block_deleted === false) {
    return STATE_WORDS.changed;
  }
  return null;
}

/** The state an ask's row draws (content ROW-2): open, whose turn it is; resolved, how; an
 *  answered approval request, where its documents stand ("Request changes" is the option the
 *  approval's answer picks to ask for changes); any other answered ask, answered. */
function askState(row: AskThreadRow, reader: string): string {
  if (row.state === "open") {
    return row.waiting_on_person === reader ? STATE_WORDS.waiting : STATE_WORDS.open;
  }
  if (row.state === "resolved") {
    const how = row.resolution?.kind;
    return how === "declined" || how === "retracted" || how === "withdrawn"
      ? STATE_WORDS[how]
      : STATE_WORDS.resolved;
  }
  if (row.kind === "approval") {
    return row.answer?.selected?.includes("Request changes") === true
      ? STATE_WORDS.changes
      : STATE_WORDS.approved;
  }
  return STATE_WORDS.answered;
}

function commentEntry(comment: CommentWithTrees, root: string | null): Entry {
  return {
    answers: root === null ? null : (comment.answers ?? root),
    at: comment.created_at,
    author: comment.author,
    body: comment.body,
    id: comment.id,
    joins: true,
    quote: quoteOf(comment.reply_block),
    state: commentState(comment),
    target: null,
  };
}

function messageEntry(message: MessageWithTrees): Entry {
  return {
    answers: message.in_reply_to,
    at: message.created_at,
    author: message.author,
    body: message.body,
    id: message.id,
    joins: true,
    quote: quoteOf(message.reply_block),
    state: null,
    target: message.target,
  };
}

/** The query a page read of the comments or messages route takes. */
interface PageQuery {
  readonly author?: string;
  readonly before?: string;
  readonly person?: "in" | "none";
}

/** One page of `route` of `key`, as All, Mine and Agents read it: `order=activity`, `limit=20`,
 *  and for comments and messages `person` (R3 to R5); asks carry `thread=1`. */
export async function readRoutePage(
  key: string,
  route: Route,
  query: PageQuery,
  reader: string = READER
): Promise<RoutePage> {
  const shared = { author: query.author, before: query.before, limit: 20, order: "activity" };
  if (route === "comments") {
    const page = await readAs<CommentThreadPage>(
      routeUrl("/api/v1/issues/{key}/comments", { key }, { ...shared, person: query.person }),
      reader
    );
    return {
      before: page.before,
      remaining: page.remaining,
      threads: (page.threads ?? []).map((row) => {
        const thread = { id: row.comment.id, lastActivity: row.last_activity_at, route };
        const built = recordsOf(
          thread,
          "comment",
          commentEntry(row.comment, null),
          (row.replies ?? []).map((reply) => commentEntry(reply, row.comment.id)),
          row.comment.anchor?.quote ?? null
        );
        return { ...thread, ...built, askKind: null, waitsOnReader: false };
      }),
    };
  }
  if (route === "messages") {
    const page = await readAs<MessageThreadPage>(
      routeUrl("/api/v1/issues/{key}/messages", { key }, { ...shared, person: query.person }),
      reader
    );
    return {
      before: page.before,
      remaining: page.remaining,
      threads: (page.threads ?? []).map((row) => {
        const thread = { id: row.message.id, lastActivity: row.last_activity_at, route };
        const built = recordsOf(
          thread,
          "message",
          messageEntry(row.message),
          (row.replies ?? []).map(messageEntry),
          null
        );
        return { ...thread, ...built, askKind: null, waitsOnReader: false };
      }),
    };
  }
  const page = await readAs<AskThreadPage>(
    routeUrl("/api/v1/issues/{key}/asks", { key }, { ...shared, thread: "1" }),
    reader
  );
  return {
    before: page.before,
    remaining: page.remaining,
    threads: (page.threads ?? []).map((row) => {
      const thread = { id: row.id, lastActivity: row.last_activity_at, route };
      const root: Entry = {
        answers: null,
        at: row.created_at,
        author: row.author,
        body: row.question,
        id: row.id,
        joins: true,
        quote: null,
        state: askState(row, reader),
        target: null,
      };
      const replies: Entry[] = (row.thread?.replies ?? []).map((reply) =>
        commentEntry(reply, row.id)
      );
      if (row.answer !== null) {
        replies.push({
          answers: row.id,
          at: row.answer.at,
          author: { id: row.answer.user, kind: "user" },
          body: row.answer.text ?? "",
          id: `${row.id}#answer`,
          joins: true,
          quote: null,
          state: null,
          target: null,
        });
      }
      if (row.resolution !== undefined) {
        replies.push({
          answers: row.id,
          at: row.resolution.at,
          author: row.resolution.actor,
          body: row.resolution.reason,
          id: `${row.id}#resolution`,
          joins: false,
          quote: null,
          state: null,
          target: null,
        });
      }
      const built = recordsOf(thread, "ask", root, replies, row.anchor?.quote ?? null);
      return {
        ...thread,
        ...built,
        askKind:
          row.kind === "approval" ? "approval" : isDecisionAsk(row) ? "decision" : "question",
        waitsOnReader: row.state === "open" && row.waiting_on_person === reader,
      };
    }),
  };
}

/** One page a choice draws: its rows, and the number of rows the `Pager`'s count line says the
 *  choice holds while it shows this page. */
export interface ChoicePage {
  readonly rows: readonly ThreadRecord[];
  readonly count: number;
}

/** The `Pager`'s count line of each of `pages`, the first page's first (content PG-2): `Threads
 *  <from>–<to> of <N>`, the page's first row numbered from where the pages before it end. */
export function countLines(pages: readonly ChoicePage[]): string[] {
  return pages.map((one, at) => {
    const from = at * PAGE_ROWS + 1;
    return `Threads ${from}–${from + one.rows.length - 1} of ${one.count}`;
  });
}

/** A route as a choice reads it: its first page, then the page from each `before`. */
type RouteReader = (before: string | undefined) => Promise<RoutePage>;

/** Orders records as All does (R3): the newest thread first, the larger id first on the same
 *  time, and a thread's records together at its place, the newest first. */
function allOrder(
  one: { readonly record: ThreadRecord; readonly thread: ServerThread },
  two: { readonly record: ThreadRecord; readonly thread: ServerThread }
): number {
  return (
    compareTimestamps(two.thread.lastActivity, one.thread.lastActivity) ||
    (two.thread.id === one.thread.id
      ? compareTimestamps(two.record.lastActivity, one.record.lastActivity) ||
        (two.record.id > one.record.id ? 1 : -1)
      : two.thread.id > one.thread.id
        ? 1
        : -1)
  );
}

/** Every page a choice that merges `routes` draws, by R3's rule: each route's first page read
 *  when the choice opens, the records `keep` holds merged in All's order, 20 rows a page, and
 *  before each next page, the next page of each route whose rows read and not drawn are fewer
 *  than 20 and whose `before` is not null. The count while a page shows is the rows drawn on it
 *  and the pages before it, the rows read and not drawn, and each route's `remaining`. */
async function mergedPages(
  routes: readonly RouteReader[],
  keep: (record: ThreadRecord, thread: ServerThread) => boolean
): Promise<ChoicePage[]> {
  type Row = { readonly record: ThreadRecord; readonly thread: ServerThread };
  const state = await Promise.all(
    routes.map(async (read) => ({ page: await read(undefined), read, rows: [] as Row[] }))
  );
  const take = (route: (typeof state)[number]) => {
    for (const thread of route.page.threads) {
      for (const record of thread.records) {
        if (keep(record, thread)) route.rows.push({ record, thread });
      }
    }
  };
  for (const route of state) take(route);
  const drawn = new Set<string>();
  const pages: ChoicePage[] = [];
  for (;;) {
    const undrawn = state
      .flatMap((route) => route.rows)
      .filter((row) => !drawn.has(row.record.id))
      .sort(allOrder);
    const rows = undrawn.slice(0, 20).map((row) => row.record);
    for (const record of rows) drawn.add(record.id);
    const left =
      undrawn.length - rows.length + state.reduce((sum, route) => sum + route.page.remaining, 0);
    pages.push({ count: drawn.size + left, rows });
    if (left === 0 || rows.length === 0) return pages;
    for (const route of state) {
      const waiting = route.rows.filter((row) => !drawn.has(row.record.id)).length;
      if (waiting < 20 && route.page.before !== null) {
        route.page = await route.read(route.page.before);
        take(route);
      }
    }
  }
}

/** All's three routes, as the view reads them for `reader`, with `author` for Mine. */
function threeRoutes(key: string, author?: string): RouteReader[] {
  return [
    (before) => readRoutePage(key, "comments", { author, before, person: "in" }),
    (before) => readRoutePage(key, "messages", { author, before, person: "in" }),
    (before) => readRoutePage(key, "asks", { author, before }),
  ];
}

/** Every page of All (R3). */
export function allPages(key: string): Promise<ChoicePage[]> {
  return mergedPages(threeRoutes(key), () => true);
}

/** Every page of Mine (R4): the three pages with `author=` the reader, and of their records only
 *  those that hold an entry the reader wrote, left out before the rows are taken. */
export function minePages(key: string, reader: string = READER): Promise<ChoicePage[]> {
  return mergedPages(threeRoutes(key, reader), (record) =>
    record.entries.some((entry) => isViewer(entry.author, reader))
  );
}

/** Every page of Agents (R5): `messages?person=none` alone. */
export function agentsPages(key: string): Promise<ChoicePage[]> {
  return mergedPages(
    [(before) => readRoutePage(key, "messages", { before, person: "none" })],
    () => true
  );
}

/** Every thread of All, by its id, read from every page of the three routes. */
export async function allThreads(key: string): Promise<ReadonlyMap<string, ServerThread>> {
  const threads = new Map<string, ServerThread>();
  for (const route of threeRoutes(key)) {
    for (let page = await route(undefined); ; page = await route(page.before ?? undefined)) {
      for (const thread of page.threads) threads.set(thread.id, thread);
      if (page.before === null) break;
    }
  }
  return threads;
}

/** The first page of each of All's routes: the pages the view holds once All has opened. */
export async function allFirstPages(key: string): Promise<ReadonlySet<string>> {
  const pages = await Promise.all(threeRoutes(key).map((route) => route(undefined)));
  return new Set(pages.flatMap((page) => page.threads.map((thread) => thread.id)));
}

/** Whether `author` is the Legion daemon's session of `project` (R6, R13). */
export function isDaemon(author: Actor | undefined, project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

/** The rows of Waiting on me (R6): `me/replies?issue=<KEY>&state=unread` with no `limit`, less
 *  each row the Legion daemon began, in the route's order, and each page's records, 20 route
 *  rows a page, each row's records together, the newest first. The `Pager` counts the route's
 *  rows on every page. */
export async function waitingPages(
  key: string,
  project: string
): Promise<{ readonly rows: readonly MyReplyRow[]; readonly pages: readonly ChoicePage[] }> {
  const threads = await allThreads(key);
  const rows = ((await listMyReplies({ issue: key, state: "unread" })).rows ?? []).filter(
    (row) => !isDaemon(row.root_author, project)
  );
  const pages: ChoicePage[] = [];
  for (let at = 0; at === 0 || at < rows.length; at += 20) {
    const page = rows.slice(at, at + 20);
    pages.push({
      count: rows.length,
      rows: page.flatMap((row) => threads.get(row.thread_id)?.records ?? []),
    });
  }
  return { pages, rows };
}

/** What the count of R7 is read from: the reader's unread threads, the reader's last read of the
 *  issue, and the issue's newest 200 events. */
export interface MarkReads {
  readonly reader: string;
  readonly replies: readonly MyReplyRow[];
  readonly lastReadSeq: number;
  readonly events: readonly DispatchEvent[];
}

/** R7's three reads, as the view sends them. */
export async function markReads(key: string, reader: string = READER): Promise<MarkReads> {
  const [replies, state, events] = await Promise.all([
    listMyReplies({ issue: key, state: "unread" }),
    getMyState(reader),
    getIssueEvents(key, { limit: 200, order: "desc" }),
  ]);
  return {
    events,
    lastReadSeq: state[key]?.last_read_seq ?? 0,
    reader,
    replies: replies.rows ?? [],
  };
}

/** The event types that are writes of an entry (R7): a comment, a delivered comment
 *  reply, a message, an agent's reply message, an ask, its answer and its resolution. An edit, a
 *  delivery and an acceptance name the same ids and are no writes. */
export const WRITE_EVENTS: Readonly<Record<string, true>> = {
  "ask.answered": true,
  "ask.opened": true,
  "ask.resolved": true,
  "comment.answered": true,
  "comment.created": true,
  "message.answered": true,
  "message.created": true,
};

/** The id of the entry an event names: an ask's, a comment's or a message's `payload.id`. */
function eventEntry(event: DispatchEvent): string | undefined {
  const payload: unknown = event.payload;
  if (typeof payload !== "object" || payload === null || !("id" in payload)) return undefined;
  return typeof payload.id === "string" ? payload.id : undefined;
}

/** The mark of R7 a row of `record` draws, or null for none: for a record whose thread the reader
 *  wrote in, its writes past the `read_through` of the thread's `me/replies` row, 0 where the read
 *  lists none; for any other record and for the open ask that waits on the reader, its writes
 *  whose events stand past `last_read_seq` among the newest 200, with "+" where that read holds
 *  200 events all past it. A write of the reader is never counted. */
export function markOf(
  record: ThreadRecord,
  thread: ServerThread,
  reads: MarkReads
): string | null {
  const wroteIn = thread.entries.some(
    (entry) => entry.joins && isViewer(entry.author, reads.reader)
  );
  if (wroteIn && !thread.waitsOnReader) {
    const row = reads.replies.find((one) => one.thread_id === record.threadId);
    if (row?.read_through === undefined) return null;
    const through = row.read_through;
    const count = record.entries.filter(
      (entry) => !isViewer(entry.author, reads.reader) && compareTimestamps(entry.at, through) > 0
    ).length;
    return count === 0 ? null : String(count);
  }
  const count = reads.events.filter((event) => {
    const entry = eventEntry(event);
    return (
      event.seq > reads.lastReadSeq &&
      WRITE_EVENTS[event.type] === true &&
      !isViewer(event.actor, reads.reader) &&
      entry !== undefined &&
      record.ids.has(entry)
    );
  }).length;
  const oldest = reads.events.reduce(
    (low, event) => Math.min(low, event.seq),
    Number.POSITIVE_INFINITY
  );
  const plus = reads.events.length === 200 && oldest > reads.lastReadSeq && oldest > 1;
  return count === 0 ? null : `${count}${plus ? "+" : ""}`;
}

/** The entries of `record` the reader has not read, by the rule its row's mark counts them
 *  (`markOf`): what its opened record keeps out of its fold and marks with the unread dot. */
export function unreadOf(
  record: ThreadRecord,
  thread: ServerThread,
  reads: MarkReads
): ReadonlySet<string> {
  const wroteIn = thread.entries.some(
    (entry) => entry.joins && isViewer(entry.author, reads.reader)
  );
  if (wroteIn && !thread.waitsOnReader) {
    const through = reads.replies.find((one) => one.thread_id === record.threadId)?.read_through;
    if (through === undefined) return new Set();
    return new Set(
      record.entries
        .filter(
          (entry) =>
            !isViewer(entry.author, reads.reader) && compareTimestamps(entry.at, through) > 0
        )
        .map((entry) => entry.id)
    );
  }
  const unread = new Set<string>();
  for (const event of reads.events) {
    const entry = eventEntry(event);
    if (
      event.seq > reads.lastReadSeq &&
      WRITE_EVENTS[event.type] === true &&
      !isViewer(event.actor, reads.reader) &&
      entry !== undefined &&
      record.ids.has(entry)
    ) {
      unread.add(entry);
    }
  }
  return unread;
}

/** An opened record's fold at rest (content U3, REC-8), its replies read oldest first: the two
 *  newest show, and from the oldest unread reply among the newest five on, every reply does; the
 *  rest fold. Answers the ids of the replies shown, oldest first, how many fold, and how many of
 *  those are unread. */
export function recordFold(
  record: ThreadRecord,
  unread: ReadonlySet<string>
): { readonly shown: readonly string[]; readonly folded: number; readonly foldedUnread: number } {
  const replies = record.entries.slice(1).map((entry) => entry.id);
  let shown = Math.min(2, replies.length);
  const firstUnread = replies.findIndex((id, at) => at >= replies.length - 5 && unread.has(id));
  if (firstUnread !== -1) shown = Math.max(shown, replies.length - firstUnread);
  const folded = replies.slice(0, replies.length - shown);
  return {
    folded: folded.length,
    foldedUnread: folded.filter((id) => unread.has(id)).length,
    shown: replies.slice(replies.length - shown),
  };
}

/** The name the page gives an author (R7, root R9; content U1, ROW-8): a person by login, the
 *  Legion daemon by `daemonName`, and an agent by its session's title, which the seeds stamp on
 *  every write of theirs and the agent registry lists alike. */
export function authorName(actor: Actor, project: string): string {
  if (isDaemon(actor, project)) return daemonName(project);
  if (actor.kind === "session") return actor.origin?.session_title ?? actor.id;
  return actor.id;
}

/** The name of the agent a message's target names, as the row names it. */
function targetName(target: string, thread: ServerThread, project: string): string {
  const party = partyOfAddress(target);
  if (party?.kind === "role") return party.role;
  const id = party?.kind === "agent-session" ? party.session : target;
  const author = thread.entries.find(
    (entry) => entry.author.kind === "session" && entry.author.id === id
  )?.author;
  return authorName(author ?? { id, kind: "session" }, project);
}

/** What one row draws (R7; content ROW-1 to ROW-8), as the server's records say it. */
export interface ExpectedRow {
  readonly id: string;
  readonly href: string;
  readonly kind: string;
  readonly state: string | null;
  readonly firstLine: string;
  /** Every author, each once, in the order of their first entry. */
  readonly people: readonly string[];
  readonly activity: string;
  readonly mark: string | null;
}

/** The row R7 draws for `record` of `thread` on issue `key` of `project`. */
export function expectedRow(
  record: ThreadRecord,
  thread: ServerThread,
  reads: MarkReads,
  key: string,
  project: string
): ExpectedRow {
  const target = record.root.target;
  const kind =
    record.kind === "ask"
      ? KIND_WORDS[thread.askKind ?? "question"]
      : record.kind === "comment"
        ? record.onText
          ? KIND_WORDS.text
          : KIND_WORDS.comment
        : target !== null
          ? `${KIND_WORDS.messageTo} ${targetName(target, thread, project)}`
          : record.root.author.kind === "session" && record.root.answers === null
            ? KIND_WORDS.note
            : KIND_WORDS.message;
  // Each author once by who wrote, not by the name: two sessions of one title are two authors.
  const authors = new Map<string, string>();
  for (const entry of record.entries) {
    const who = `${entry.author.kind}:${entry.author.id}`;
    if (!authors.has(who)) authors.set(who, authorName(entry.author, project));
  }
  return {
    activity: record.lastActivity,
    firstLine: (record.root.body.split("\n")[0] ?? "").trim(),
    href: threadsPath(key, record.id),
    id: record.id,
    kind,
    mark: markOf(record, thread, reads),
    people: [...authors.values()],
    state: record.root.state,
  };
}

/** The parties the `@` picker offers on `main`, read from the same two reads the picker sends,
 *  every one of which New thread's chooser offers too (R10; spec R4): each party's target, the
 *  delivery its capabilities give, its title as the picker writes it, and the name of the
 *  session that is the party or holds its role, which names its option in New thread's chooser. */
export async function chooserParties(key: string): Promise<
  readonly {
    readonly target: string;
    readonly title: string;
    readonly holder: string;
    readonly capabilities: readonly string[];
  }[]
> {
  const agents: Agent[] = await listAgents();
  const collaborators = await readAs<IssueCollaborators>(
    routeUrl("/api/v1/issues/{key}/collaborators", { key })
  );
  const text = { sessionText: (id: string, title: string | undefined) => title ?? id };
  return [
    ...mentionOptions(agents, text),
    ...stoppedRoleOptions(agents, collaborators.agents ?? [], text),
  ].map((option) => ({
    capabilities: option.capabilities,
    holder: option.holder,
    target: option.target,
    title: option.title,
  }));
}

// =============================================================================================
// What the view draws
// =============================================================================================

/** One row as the list draws it. */
export interface DrawnRow {
  readonly id: string;
  readonly hrefs: readonly string[];
  /** The kind as the row draws it, and whole as its `title` holds it. */
  readonly kind: string;
  readonly kindWhole: string;
  readonly state: string | null;
  readonly firstLine: string;
  /** The first line whole, as its `title` holds it. */
  readonly firstLineWhole: string;
  /** The first author's name and each avatar's after it, as their `title`s hold them. */
  readonly people: readonly string[];
  /** The `+N` after the avatars, or null where the row draws none. */
  readonly more: string | null;
  readonly activity: string | null;
  readonly mark: string | null;
  /** Whether the row is marked as the open record's (content ROW-13). */
  readonly current: boolean;
}

/** Every row the list draws, in order. */
export function drawnRows(page: Page): Promise<DrawnRow[]> {
  return threadsList(page).evaluate((list, selectors) => {
    const text = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    const shown = (element: Element | null) => (element === null ? null : text(element));
    return [...list.querySelectorAll(selectors.row)].map((row) => ({
      activity: row.querySelector(selectors.activity)?.getAttribute("datetime") ?? null,
      current: row.getAttribute("aria-current") === "true",
      firstLine: text(row.querySelector(selectors.firstLine)),
      firstLineWhole: row.querySelector(selectors.firstLine)?.getAttribute("title") ?? "",
      hrefs: [...row.querySelectorAll("a")].map((link) => link.getAttribute("href") ?? ""),
      id: row.getAttribute("data-thread-row") ?? "",
      kind: text(row.querySelector(selectors.kind)),
      kindWhole: row.querySelector(selectors.kind)?.getAttribute("title") ?? "",
      mark: shown(row.querySelector(selectors.mark)),
      more: shown(row.querySelector(selectors.more)),
      people: [...row.querySelectorAll(`${selectors.person}, ${selectors.avatar}`)].map(
        (author) => author.getAttribute("title") ?? text(author)
      ),
      state: shown(row.querySelector(selectors.state)),
    }));
  }, SELECTORS);
}

/** Fails unless the view row draws the Threads control, then presses it in the shape the row has
 *  at this width: its toggle from 1280 px up, and its item of the one control's menu below. */
export async function pressThreads(page: Page): Promise<void> {
  await presetRow(page).waitFor();
  // The view row is mounted and chooses toggles or one chooser synchronously from viewport width.
  if ((await presetChooser(page).count()) > 0) {
    await presetChooser(page).click();
    await expect(threadsMenuItem(page), "the view row's menu holds no Threads").toHaveCount(1);
    await threadsMenuItem(page).click();
    return;
  }
  await expect(threadsToggle(page), "the view row draws no control named Threads").toHaveCount(1);
  await threadsToggle(page).click();
}

/** Fails unless the page draws the Threads view with its list. */
export async function expectThreadsDrawn(page: Page, where: string): Promise<void> {
  await expect(threadsView(page), `${where} draws no Threads view`).toBeVisible();
}

/** Opens `/threads`, or `/threads/<id>`, and fails unless the page draws Threads. */
export async function loadThreads(page: Page, key: string, id?: string): Promise<void> {
  await page.goto(threadsPath(key, id));
  await expect(issuePage(page), `${threadsPath(key, id)} drew no [data-issue-page]`).toHaveCount(1);
  await expectThreadsDrawn(page, threadsPath(key, id));
}

/** Which form the bar has taken: its line, or on a phone Threads' one bar (content PH-2). */
function barForm(page: Page): Promise<"line" | "phone"> {
  return settledState("the bar's form", [
    ["phone", phoneBar(page)],
    ["line", control(threadsList(page), CONTROL.controlRow)],
  ]);
}

/** Fails unless `choice` is the one choice on (content CH-9, PH-2): its part of the switch pressed
 *  in the bar's line, or on a phone the choice the bar's name place names. */
export async function expectChoiceOn(page: Page, choice: Choice, where: string): Promise<void> {
  if ((await barForm(page)) === "line") {
    await expect(
      choiceButton(page, choice),
      `${where}: the switch does not mark ${CHOICES[choice]}`
    ).toHaveAttribute("aria-pressed", "true");
    return;
  }
  await expect(phoneChoice(page), `${where}: the bar does not name ${CHOICES[choice]}`).toHaveText(
    choiceName(choice)
  );
}

/** Presses `choice`'s part of the switch, in the bar's line or, on a phone, in the panel "Thread
 *  options" opens, which is shut again after it, and fails unless it is the one choice on. */
export async function pickChoice(page: Page, choice: Choice): Promise<void> {
  const form = await barForm(page);
  const options = phoneBar(page).getByRole("button", { exact: true, name: THREAD_OPTIONS });
  if (form === "phone" && (await expandedState(THREAD_OPTIONS, options)) === "shut") {
    await options.click();
  }
  await expect(
    choiceButton(page, choice),
    `Threads draws no choice ${CHOICES[choice]}`
  ).toHaveCount(1);
  await choiceButton(page, choice).click();
  if (form === "phone" && (await expandedState(THREAD_OPTIONS, options)) === "open") {
    await page.keyboard.press("Escape");
    await expect(phoneOptions(page), `${THREAD_OPTIONS} does not shut`).toHaveCount(0);
  }
  await expectChoiceOn(page, choice, `the press on ${CHOICES[choice]}`);
}

/** Fails unless the list draws rows, and answers how many. */
export async function expectRowsDrawn(page: Page, where: string): Promise<number> {
  await expect(threadRows(page).first(), `${where} draws no row`).toBeVisible();
  return threadRows(page).count();
}

/** The `Pager`'s two lines once both show: its count line, and the page shown of how many. */
export async function shownPage(
  page: Page,
  where: string
): Promise<{ readonly count: string; readonly page: number; readonly pages: number }> {
  const count = threadsPager(page).getByText(PAGER_COUNT);
  const place = threadsPager(page).getByText(PAGE_LINE);
  await expect(count, `${where}: the Pager draws no count line`).toBeVisible();
  await expect(place, `${where}: the Pager does not say which page it shows`).toBeVisible();
  // The waits above drew both lines, which one render of the page shown writes together.
  const [line, at] = await Promise.all([count.textContent(), place.textContent()]);
  const read = PAGE_LINE.exec((at ?? "").replace(/\s+/g, " ").trim());
  if (read === null) throw new Error(`${where}: the Pager names no page`);
  return {
    count: (line ?? "").replace(/\s+/g, " ").trim(),
    page: Number(read[1]),
    pages: Number(read[2]),
  };
}

/** Steps the list to the page after the one shown, or the one before it, and fails unless the
 *  `Pager` then shows that page. */
export async function turnPage(
  page: Page,
  step: typeof NEXT_PAGE | typeof PREVIOUS_PAGE,
  where: string
): Promise<void> {
  const before = await shownPage(page, where);
  const to = step === NEXT_PAGE ? before.page + 1 : before.page - 1;
  await threadsPager(page).getByRole("button", { exact: true, name: step }).click();
  await expect(
    threadsPager(page).getByText(PAGE_LINE),
    `${where}: "${step}" does not show page ${to}`
  ).toHaveText(new RegExp(`^Page ${to} of \\d+$`));
}

/** Draws every page of the choice that is on, from the page shown, one press of "Next ›" for
 *  each page after it (content PG-1 to PG-5). Each page replaces the one before it, so a page's
 *  rows are every row the list draws while it shows. Answers each page's row ids and count line,
 *  and every row drawn, page after page. */
export async function drawEveryPage(
  page: Page,
  where: string
): Promise<{
  readonly pages: string[][];
  readonly counts: string[];
  readonly rows: DrawnRow[];
}> {
  const pages: string[][] = [];
  const counts: string[] = [];
  const rows: DrawnRow[] = [];
  await expectRowsDrawn(page, where);
  for (;;) {
    const shown = await shownPage(page, where);
    const drawn = await drawnRows(page);
    pages.push(drawn.map((row) => row.id));
    counts.push(shown.count);
    rows.push(...drawn);
    if (shown.page >= shown.pages) return { counts, pages, rows };
    await turnPage(page, NEXT_PAGE, where);
  }
}

/** Brings the list on screen with a record open: where Threads shows one column (a view under
 *  `SPLIT_FROM`), by "Back to the list", and where the list stands beside the record, as it is. */
export async function showList(page: Page): Promise<void> {
  const layout = await settledState("the layout of an open record", [
    ["split", threadsDivider(page)],
    ["one column", backToList(page)],
  ]);
  if (layout === "one column") await backToList(page).click();
  await expect(threadsList(page), "the list does not come on screen").toBeVisible();
}

/** Presses the row of `id` and fails unless the record opens at its own address. */
export async function openRow(page: Page, key: string, id: string): Promise<void> {
  const row = threadRow(page, id);
  await expect(row, `the list draws no row of ${id}`).toHaveCount(1);
  await row.getByRole("link").click();
  await expect(page).toHaveURL(atAddress(threadsPath(key, id)));
  await expect(openedRecord(page), `the row of ${id} opened no record`).toHaveAttribute(
    "data-thread-record",
    id
  );
}

/** One entry of the opened record as drawn. */
export interface DrawnEntry {
  readonly id: string;
  readonly depth: number;
  readonly left: number;
  readonly text: string;
  readonly time: string | null;
  readonly edit: boolean;
}

/** Every entry of the opened record, in document order. */
export function drawnEntries(page: Page): Promise<DrawnEntry[]> {
  return openedRecord(page).evaluate(
    (record, { edit, entry }) =>
      [...record.querySelectorAll(entry)].map((element) => ({
        depth: Number(element.getAttribute("data-depth")),
        edit: [...element.querySelectorAll("button")].some(
          (button) => (button.textContent ?? "").trim() === edit
        ),
        id: element.getAttribute("data-thread-entry") ?? "",
        left: element.getBoundingClientRect().left,
        text: (element.textContent ?? "").replace(/\s+/g, " ").trim(),
        time: element.querySelector("time")?.getAttribute("datetime") ?? null,
      })),
    { edit: EDIT, entry: SELECTORS.entry }
  );
}

/** Whether `drawn` is `whole` cut at a word with an ellipsis, or `whole` itself. */
export function cutAtWord(drawn: string, whole: string): boolean {
  if (drawn === whole) return true;
  if (!drawn.endsWith("…")) return false;
  const stem = drawn.slice(0, -1).trimEnd();
  return stem.length > 0 && whole.startsWith(stem) && /\s/.test(whole.charAt(stem.length));
}
