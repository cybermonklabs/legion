/**
 * The contract between the browser rows of Threads' reviewed design (dispatch://INFRA-6935,
 * `e2e/threads-design.e2e.ts`) and the view, the seeds those rows write, and the readers of what
 * the view draws.
 *
 * The rows are written before the view. This file, `threads-audit.ts` and the rows are copied
 * alone onto `main` for the run of c-built's rows there, so they import only the harness, the
 * existing e2e helpers and `web/src` modules that exist on `main`: nothing this part adds. Every
 * word they read is a literal below, in the words of the content decision (content v12; its line
 * ids, such as `SF-2`, name the line each word comes from), not an import of the view's words file.
 *
 * ## What the view draws, and how the rows find it
 *
 * The rows find a part by its role and accessible name where one names it, else by a `data-`
 * marker. The view draws each of these exactly so; one the rows read and the view does not draw
 * fails the row that reads it.
 *
 * The view and its two columns:
 * - **The view**: a `region` named "Threads" (a `section` with `aria-label`) inside
 *   `[data-issue-page]`, as today (`threadsView`). Its width is the inner width of the column the
 *   page leaves, `[data-testid="issue-column"]` (content section 15).
 * - **`[data-thread-list]`**: the list column: the bar, the rows, the empty or failed line and the
 *   `Pager` (`threadsList`). With nothing open it takes the view's whole width (`ST-6`); where the
 *   view is under 1,304 px and a record or New thread is open, it is not drawn (section 14).
 * - **`[data-thread-main]`**: the record column, drawn only while a record or New thread is open:
 *   beside the list where the view is 1,304 px or wider, in the list's place below (`LS-4`,
 *   `ST-6`). Nothing open draws no record column and no line in its place (`ST-6`).
 * - Beside the list, each column scrolls in an element of its own (the column itself or one inside
 *   it, `overflow-y: auto`), and the two columns end at one line at the window's foot (`LS-4`).
 * - **The divider** between them in the split: a `separator` (the shared `PaneDivider`) inside the
 *   view (`threadsDivider`).
 *
 * The bar (`SF-1`): `main`'s shared `ControlRow`, `[data-control="control-row"]` inside the list
 * (`threadsBar`), filled with the shared controls, each found by its own `data-control`:
 * - **Search**: `[data-control="search-box"]`, a `searchbox` named "Search threads" (`SF-2`).
 * - **The switch**: `[data-control="segmented-control"]`, a `group` named "Thread list" whose
 *   parts are `button`s with `aria-pressed`, in the order Waiting on me, Mine, All, Agents; Waiting
 *   on me's part is named "Waiting on me N" while it counts N (`CH-1`, `CH-3`, `CH-9`).
 * - **Filter**: `[data-control="panel-trigger"]`, a `button` named "Filter", "Filter · N" while N
 *   fields narrow; its panel is a `dialog` named "Filter" holding three `MultiSelect` triggers named
 *   "Kind", "State" and "With" (`SF-4` to `SF-7`), and no field named "Unread" (`SF-8`). Beside it
 *   in the wide bar, a `button` named "Clear filters" (`SF-4`).
 * - **Chips**: `[data-control="chip"]` in the bar's line, one per narrowing field, reading
 *   "Kind: Question, Decision", "State: Open, asks only", "With: <name>" (`SF-4`, `SF-6`).
 * - **View**: `[data-control="display-menu"]`, a `button` named "View" opening a `dialog` named
 *   "View" with the `group`s "Sort by" (radios "Last activity", "Started"), "Sort order" ("Newest
 *   first", "Oldest first") and "Thread order" ("Oldest first", "Newest first") (`SF-9`).
 * - **New thread**: `[data-control="bar-action"]`, a `button` named "New thread", the bar's one
 *   main action (`NEW-1`).
 * - **On a phone** (`PH-2`): the bar's phone form, with a `button` named "Search threads" that
 *   opens the search box in the choice's place and a `button` named "Close search" after it, and a
 *   `button` named "Thread options" opening the panel that holds the switch, Filter and View.
 *
 * A row (`ROW-1` to `ROW-17`):
 * - **`[data-thread-row="<record id>"]`**: one row, holding one link to
 *   `/issues/<KEY>/threads/<record id>` with the address's query (`threadRow`).
 * - Line one: **`[data-thread-kind]`** (the kind word, `KIND_WORDS`), **`[data-thread-state]`**
 *   (the state word, `ROW-2`, absent where the row has none), **`[data-thread-urgency]`**
 *   (an open ask's urgency, `ROW-3`), **`[data-thread-activity]`** holding a `time[datetime]`
 *   (`ROW-4`), **`[data-thread-mark]`** (the unread count, `ROW-5`).
 * - Line two: **`[data-thread-first-line]`** (`ROW-6`).
 * - Line three: **`[data-thread-meta]`** holding **`[data-thread-person]`** (the first author's
 *   avatar and name), **`[data-thread-avatar]`** (each other author's avatar alone),
 *   **`[data-thread-more]`** ("+N"), **`[data-thread-replies]`** ("N replies") and
 *   **`[data-thread-where]`** ("in <document>") (`ROW-7`, `ROW-8`, `ROW-10`).
 *
 * The pages (`PG-1` to `PG-8`): `main`'s shared `Pager`, `[data-control="pager"]` inside the list
 * (`threadsPager`), whose count reads "Threads 21–40 of 880" (`PAGER_COUNT`), with `button`s named
 * "‹ Previous" and "Next ›" and the words "Page 2 of 44"; 20 rows a page.
 *
 * The empty lines (`ST-3` to `ST-5`, `ST-13`, `ST-14`): **`[data-thread-empty]`** inside the list
 * holds the line and its own control: "No thread of this issue holds <words>." with a `button`
 * named "Clear search", and "No thread matches these filters." with a `button` named "Clear
 * filters" in every form of the bar (`threadsEmpty`).
 *
 * The opened record (section 8):
 * - **`[data-thread-record="<record id>"]`**: the record, inside the record column (`openedRecord`).
 * - **The frame's head**: **`[data-thread-record-head]`** for Threads' own records, holding
 *   `[data-thread-kind]` and `[data-thread-state]`; for an ask, the card's own head,
 *   `[data-ask-card-head]` holding `[data-ask-kind]` and `[data-ask-state]` (`REC-1`, `recordHead`).
 * - **`[data-thread-quote]`**: the quote above a record on text (`REC-5`).
 * - **`[data-thread-entry="<entry id>"]`**, with `data-depth`: one entry (`REC-9`).
 * - **The thread's head**: the shared `ThreadHead`, `[data-thread-head]`, with its order control,
 *   a `button` named "Thread order: Oldest first" or "Thread order: Newest first" (`REC-7`, `U3`).
 * - **The box**: one `textbox` in the record (`U4`, `BOX-1`); in Threads' own records the box is
 *   **`[data-thread-box]`** holding a `textbox` named "Reply" and its send, a `button` named
 *   "Reply" (`BOX-7`); for an open ask it is the card's answer box, `[data-ask-answer]` (`ASK-4`);
 *   for a settled ask the card's reply box, a `textbox` named "Reply" (`ASK-7`).
 * - The fold: a `button` named "Show N earlier replies" (with " (M new)" where folded replies are
 *   unread) above or below the replies (`U3`, `REC-8`); a quote longer than six lines, a
 *   `button` named "Show the whole quote" (`REC-5`); on each entry of a comment or message
 *   thread a `button` named "Reply", which opens a `[data-thread-box="<entry id>"]` under it
 *   (`REC-9`, `REC-13`); an open approval request's `button` named "Approve" (`ASK-12`).
 * - In one column, a strip with `button`s named "Back to the list", "Previous thread" and "Next
 *   thread" (`PH-4`).
 *
 * New thread (section 11): **`[data-new-thread]`** in the record column (`newThreadPanel`), in the
 * card's frame under its head band "New thread":
 * - its chooser, `AgentRecipientList`'s single-choice form (spec R4), **`[data-agent-choice]`**
 *   (`chooserForm`), which draws the shared `MultiSelect` in single mode: under the label "Agent",
 *   a trigger `button` named "Agent" and then what it shows ("Choose an agent" before a pick, the
 *   agent's name after), "Agent (optional)" in post mode (`NEW-4`, `NEW-6`, `NEW-17`); its open
 *   list, portalled out of New thread and standing open as New thread opens, a `listbox` named
 *   "Agent options" under its filter, the shared `SearchBox` (`[data-control="search-box"]`), a
 *   `combobox` named "Filter agents" that holds the caret on open (`NEW-5`) and names the
 *   highlighted option in `aria-activedescendant`; one `option` per agent, named by the agent's
 *   name and then its state, "Running" or "Not running" (`NEW-7`, `NEW-9`), whose id ends with
 *   `-option-` and its address, encoded (`chooserOptionId`); the chosen option
 *   `aria-selected="true"` and drawn with its mark, "✓" (`NEW-11`); in its list "No agent's name
 *   holds <words>.", "Loading agents…" and "Could not load the agents. The list tries again every
 *   15 seconds." (`NEW-13` to `NEW-15`); ArrowDown and ArrowUp in the filter walk the options,
 *   Enter chooses, and one Tab from the filter puts the focus in the box;
 * - the two-way choice, a `radio` or a `button` named "Message to the agent" and one named "Post
 *   on the issue" (`NEW-3`), and in post mode the line "On the issue" or "On the issue, naming
 *   <agent>";
 * - its box, a `textbox` named "Message" ("Post" in post mode), the line "To <agent>" beside its
 *   send ("To <role token>" for a role no live session holds), and the send, a `button` named
 *   "Send", which reads "Sending…" while it sends and draws "Could not send the message." where it
 *   is refused (`BOX-5`, `NEW-17`, `NEW-19`).
 *
 * The Inbox's compose dialog, which the rows of c-picker read as `main` draws it: a `dialog` named
 * "New message" that the Inbox bar's `button` "New message" opens, holding `AgentRecipientList`'s
 * default form, a trigger `button` named "Recipients" whose list is a `listbox` named "Recipients
 * options" with `aria-multiselectable="true"`, its search `MultiSelect`'s own `combobox` named
 * "Search agents", and one `option` per live session, named by its title.
 *
 * The states' lines (section 13, `STATE_LINES`): each in the list column for the list's states
 * ("Loading threads…", "Could not load the threads.", "Could not read which replies are new.",
 * "Could not read who you are.", "Could not read the threads with new replies to you.", "Could not
 * search the threads.", the older build's line), and in the record column for a record's
 * ("Loading the thread…", "Could not load the thread.", "This issue holds no thread at this
 * address.", "Could not post your reply."). A record's first three stand in the card's frame
 * under its head band drawn empty, **`[data-thread-record-state="<state>"]`** with the state
 * `loading`, `failed` or `missing`, which is no record (`recordStateFrame`). The views force them
 * through the page's own requests (`installFaults`): the list's pages are
 * `GET /api/v1/issues/<KEY>/{comments,messages,asks}` with `order=activity` (a search adds `q`);
 * a record the pages do not hold reads
 * `GET /api/v1/{comments,messages,asks}/<id>` or `/api/v1/issues/<KEY>/messages/<id>`; the marks
 * read `GET /api/v1/me/state` and `/api/v1/issues/<KEY>/events`; Waiting on me reads
 * `/api/v1/me/replies`; the login `/auth/whoami`; New thread's agents `/api/v1/agents`.
 *
 * The audit (`threads-audit.ts`) reads an avatar as `[data-avatar]` (or a class holding
 * "avatar"), which it holds to no icon size, a first line's most lines from its `--clamp`
 * property (2 where it sets none), and leaves the card's answer options, `[data-ask-option]`, to
 * INFRA-6758's own audit of the card.
 *
 * The address (content `CH-5`, `SF-11`; `web/src/features/refs/threads-route.test.ts` states it):
 * `choice` (`waiting`, `mine`, `all`, `agents`), `q`, `kind`, `state`, `with`, `sort` (`started`)
 * and `order` (`oldest`), each absent while it holds its default (`ADDRESS`).
 *
 * ## What the design rows and the state table read besides
 *
 * The rows "the design: …" and "the state table: …" (plan lines 93-103 and 138-163) read the parts
 * above and these, each the view's to draw so:
 * - **The open record's row** carries `aria-current="true"` on its `[data-thread-row]` wherever the
 *   list shows it (`ROW-13`).
 * - **An author's avatar**, on a row's `[data-thread-person]` and on an entry, is the ask card's
 *   own, `AskAvatar` (`[data-ask-avatar]`, 20 px; an agent's a square tile of its initials), so one
 *   agent has one face on the page (the task text of plan v21, CR-23), not `U1`'s tile.
 * - **A cut** (`ROW-6`, `ROW-7`, `U5`): `[data-thread-first-line]` draws its words cut in script,
 *   ending in "…" where they are cut, with the whole first line in its `title`; `[data-thread-where]`
 *   reads "in <document>" and, where the name is cut, holds the whole name in its `title`.
 * - **The record's source line** (`REC-4`): `[data-thread-source]`, on one line.
 * - **An entry** (`REC-9`, `REC-10`): inside its `[data-thread-entry]`, its author's avatar
 *   (`[data-ask-avatar]`) on the entry's edge; then, while the reader has not read it, its dot,
 *   an `img` named "Unread", as the card's replies draw it (`features/inbox/AskThread.tsx`); then
 *   `[data-thread-byline]` (the name, the age as a `time`, "· edited", and the entry's quiet
 *   `button`s Reply and Edit on that line); under the byline the entry's words,
 *   `[data-thread-words]`, 28 px in from the avatar's left edge. A reply's entry stands one named
 *   indent, 28 px, in from the entry it answers. Once the earlier replies show, the fold reads
 *   "Show fewer replies" (`U3`).
 * - **The jump to the newest reply** (plan line 141): `[data-thread-jump]`, a `button` the record
 *   draws while a reply that landed stands below the screen, whose press brings that reply into
 *   view. The content decision names no words for it, so the rows read it by its marker alone.
 * - **A refused reply** (`BOX-12`): in the box, "Could not post your reply." once, with a `button`
 *   named "Retry", and the box's send held (`disabled` or `aria-disabled="true"`) while it stands.
 * - **On a phone** (`PH-2`): Threads' one bar, `[data-threads-phone-bar]`, holds in its name place
 *   `[data-threads-phone-choice]` (the choice that is on, with Waiting on me's count while it is
 *   on), then the `button`s "Search threads", "Thread options" and "New thread"; "Thread options"
 *   opens a `dialog` named "Thread options" that holds the switch, Filter and View.
 * - **Comments on changed and on deleted text** (`TEXT-4`, `GONE-1`, `GONE-3`): the record of one
 *   whose words changed draws "Text changed" and a `button` named "View original text"; one on
 *   deleted text reads "On deleted text" in its row's and its head's `[data-thread-state]` and draws
 *   no "Open in document".
 * - **The divider** (`LS-4`): the shared `PaneDivider`'s `separator`, under a preference key of
 *   Threads' own: a drag sets the list's width, never under its 632 px floor nor leaving the record
 *   under 636 px; a reload keeps it; a double-click sets it back to its default, 904 px, or a third
 *   of the column where that is wider.
 * - **The words** (`U7`): every text node the view draws outside `[data-author-text]` and `time`,
 *   and every placeholder, is a word of `DECLARED_WORDS` (`page-words.ts`), a number, or a word of
 *   a name, key or title the data holds.
 */

import { randomUUID } from "node:crypto";
import { deflateSync } from "node:zlib";
import type { AskThreadPage, CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Request,
  type Response,
  type TestInfo,
} from "@playwright/test";

import { type Result, routeUrl } from "../web/src/api/paths";
import type { Actor, Agent } from "../web/src/api/types";
import { CONTROL } from "../web/src/components/control-names";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { asLegionSession, type FakeSession, issueRoleToken, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  declineAsk,
  editArtifact,
  getComment,
  handAskOn,
  listMyReplies,
  patchIssue,
  putIssueRoleHolders,
  replyToCommentBlock,
  replyToMessageBlock,
  requestApproval,
  resolveAsk,
  resolveComment,
  uploadIssueFile,
  withOpenedAsk,
} from "./api";
import { literal } from "./dashboard-support";
import { indexedBlockAsk } from "./editor";
import {
  control,
  controlRow,
  listOf,
  listTrigger,
  openDisplayMenu,
  openFilterPanel,
} from "./filters";
import { focusAfterStaleness } from "./inbox-pane-scroll";
import { issuePage, viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { CHOOSER_FILTER, pressThreads, readAs } from "./issue-page-threads";
import { expandedState, settledState, settledValue } from "./settled";
import {
  type ApiRequests,
  apiRoute,
  expectLoadSettled,
  type RouteCount,
  watchApiRequests,
} from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

// =============================================================================================
// The words the rows read, as the content decision words them
// =============================================================================================

/** The view's name: its region's and its control's (`TC-1`). */
export const THREADS = "Threads";

/** The bar's search box (`SF-2`). */
export const SEARCH_THREADS = "Search threads";

/** The switch of the four choices (`CH-9`). */
export const THREAD_LIST = "Thread list";

/** The four choices, in the switch's order (`CH-1`). */
export const CHOICES = {
  waiting: "Waiting on me",
  mine: "Mine",
  all: "All",
  agents: "Agents",
} as const;

export type Choice = keyof typeof CHOICES;

/** The bar's other controls (`SF-1`, `SF-4`, `SF-9`, `NEW-1`). */
export const FILTER = "Filter";
export const CLEAR_FILTERS = "Clear filters";
export const VIEW = "View";
export const NEW_THREAD = "New thread";

/** The phone form's controls (`PH-2`). */
export const THREAD_OPTIONS = "Thread options";
export const CLOSE_SEARCH = "Close search";

/** The search's empty line and its control (`ST-13`). */
export function noMatchLine(words: string): string {
  return `No thread of this issue holds ${words}.`;
}
export const CLEAR_SEARCH = "Clear search";

/** The filters' empty line (`ST-14`). */
export const NO_FILTER_MATCH = "No thread matches these filters.";

/** The `Pager`'s count line, "Threads 21–40 of 880" (`PG-2`). */
export const PAGER_COUNT = /^Threads (\d+)–(\d+) of (\d+)$/;
export const PREVIOUS_PAGE = "‹ Previous";
export const NEXT_PAGE = "Next ›";

/** Rows a page (`PG-1`). */
export const PAGE_ROWS = 20;

/** The kinds of a thread, as the row and the head name them (`ROW-1`, `MSG-1`, `NOTE-1`,
 *  `ASK-1`, `ASK-13`). A message to an agent reads "Message to" and then the agent. */
export const KIND_WORDS = {
  comment: "Comment",
  text: "Comment on text",
  message: "Message to",
  note: "Note",
  question: "Question",
  approval: "Approval request",
  decision: "Decision",
} as const;

export type ThreadKind = keyof typeof KIND_WORDS;

/** The kinds as Filter's Kind field lists them (`SF-5`), in its order. */
export const KIND_FILTER_WORDS: Readonly<Record<ThreadKind, string>> = {
  question: "Question",
  approval: "Approval request",
  decision: "Decision",
  comment: "Comment",
  text: "Comment on text",
  message: "Message",
  note: "Note",
};

/** The three states of Filter's State field, which reads the asks route alone (`SF-6`). */
export const STATE_FILTER_WORDS = {
  open: "Open",
  answered: "Answered",
  closed: "Closed without an answer",
} as const;

export type AskStateFilter = keyof typeof STATE_FILTER_WORDS;

/** The state words a row and a head draw (`ROW-2`, `GONE-1`, `ASK-7` to `ASK-11`). */
export const STATE_WORDS = {
  answered: "Answered",
  declined: "Declined",
  retracted: "Retracted",
  resolved: "Resolved",
  withdrawn: "Withdrawn",
  deleted: "On deleted text",
  waiting: "Waiting on you",
  open: "Open",
} as const;

/** View's sections and their choices (`SF-9`). */
export const SORT_BY = {
  section: "Sort by",
  activity: "Last activity",
  started: "Started",
} as const;
export const SORT_ORDER = {
  section: "Sort order",
  newest: "Newest first",
  oldest: "Oldest first",
} as const;
export const THREAD_ORDER_SECTION = "Thread order";

/**
 * Opens the Inbox's View row of `section` in `menu` unless it is open. The Inbox's View is a field
 * list (`DisplayMenu`'s `layout="fields"`), whose choices stand under a row only once that row is
 * open, as INFRA-6758's own rows read it (`inbox-filter-view.e2e.ts`). Written here, not imported
 * from `filters.ts`, so the `c-built:` rows still load at `main`, where that helper is not.
 */
export async function openInboxViewRow(menu: Locator, section: string): Promise<void> {
  const row = menu
    .locator("[data-field-row][aria-expanded]")
    .filter({ has: menu.page().getByText(section, { exact: true }) });
  if ((await expandedState(`the View's ${section} row`, row)) === "shut") await row.click();
}

/** A record's thread order control, as the shared thread head names it (`REC-7`). */
export const THREAD_ORDER_CONTROL = /^Thread order: (Oldest first|Newest first)$/;

/** The record's box and its send (`BOX-3`, `BOX-7`), and New thread's (`NEW-17`). */
export const REPLY = "Reply";
export const MESSAGE = "Message";
export const SEND = "Send";

/** One column's strip over a record (`PH-4`). */
export const BACK_TO_LIST = "Back to the list";
export const PREVIOUS_THREAD = "Previous thread";
export const NEXT_THREAD = "Next thread";

/** New thread's chooser (`NEW-4`, `NEW-6`, `NEW-9`, `NEW-14`). */
export const CHOOSER = "Agent";
export const CHOOSE_AN_AGENT = "Choose an agent";
export const MESSAGE_MODE = "Message to the agent";
export const POST_MODE = "Post on the issue";

/** The state an option of the chooser names after the agent's name (`NEW-9`). */
export const AGENT_STATES = { notRunning: "Not running", running: "Running" } as const;

/** The mark the chosen option carries at its end (`NEW-11`). */
export const CHOSEN_MARK = "✓";

/** An option of the chooser by its accessible name: the agent's name, then its state (`NEW-9`). */
export function chooserOptionName(name: string, state: keyof typeof AGENT_STATES): string {
  return `${name}, ${AGENT_STATES[state]}`;
}

/** The Inbox's compose dialog, in `main`'s own words (`features/inbox/ComposeDialog.tsx`,
 *  `features/agents/AgentRecipientList.tsx`): the bar's action and the dialog's name, its
 *  recipient list's label and that list's search. */
export const NEW_MESSAGE = "New message";
export const RECIPIENTS = "Recipients";
export const SEARCH_AGENTS = "Search agents";

/** The line at the left of a message box's send (`BOX-5`, `MSG-4`). */
export function toAgent(name: string): string {
  return `To ${name}`;
}

/** A note's box says where a reply goes (`NOTE-3`). */
export const NOTE_BOX_LINE = "A reply here is sent to no agent.";

/** The address's query parameters (`threads-route.test.ts`). */
export const ADDRESS = {
  choice: "choice",
  q: "q",
  kind: "kind",
  state: "state",
  with: "with",
  sort: "sort",
  order: "order",
} as const;

export type AddressQuery = Partial<Record<keyof typeof ADDRESS, string>>;

/** The widths of R1 with the window heights the layouts are drawn at (content section 15). */
export const R1_SIZES = [
  { height: 844, width: 390 },
  { height: 768, width: 1024 },
  { height: 900, width: 1146 },
  { height: 900, width: 1440 },
  { height: 1440, width: 2560 },
  { height: 2160, width: 3840 },
] as const;

/** The code's boundaries the width row reads beside R1's widths: the shell's and the page's
 *  breakpoints on each side, and the width where the split first comes (plan line 91). */
export const BOUNDARY_WIDTHS = [320, 767, 768, 1023, 1279, 1280, 1920] as const;

/** The narrowest column the list and the record stand side by side in (`LS-4`). */
export const SPLIT_FROM = 1304;

/** The narrowest an opened record is from a 1024 px window up: today's at 1146 px (`LS-4`). */
export const RECORD_FLOOR = 636;

// =============================================================================================
// Locators
// =============================================================================================

/** The view. */
export function threadsView(page: Page): Locator {
  return issuePage(page).getByRole("region", { exact: true, name: THREADS });
}

/** The column the page leaves the view (`IssueOutlinePage.tsx`). */
export function issueColumn(page: Page): Locator {
  return page.getByTestId("issue-column");
}

/** The list column. */
export function threadsList(page: Page): Locator {
  return threadsView(page).locator("[data-thread-list]");
}

/** The record column, drawn only while a record or New thread is open. */
export function recordColumn(page: Page): Locator {
  return threadsView(page).locator("[data-thread-main]");
}

/** What the record column draws while it has no record to draw (`ST-2`, `ST-9`, `ST-10`). */
export type RecordState = "failed" | "loading" | "missing";

/** The card's frame the record column draws its line in while it has no record to draw, its head
 *  band empty (the layouts' `record-loading`, `record-missing`, `record-failed`). It is no record:
 *  `openedRecord`, `recordHead` and `recordTextboxes` never find it. */
export function recordStateFrame(page: Page, state: RecordState): Locator {
  return recordColumn(page).locator(`[data-thread-record-state="${state}"]`);
}

/** The divider between the list and the record in the split. */
export function threadsDivider(page: Page): Locator {
  return threadsView(page).getByRole("separator");
}

/** The bar: `main`'s `ControlRow`. */
export function threadsBar(page: Page): Locator {
  return control(threadsList(page), CONTROL.controlRow);
}

/** The bar's search box. */
export function searchBox(page: Page): Locator {
  return threadsView(page).getByRole("searchbox", { exact: true, name: SEARCH_THREADS });
}

/** The switch of the four choices. */
export function choiceSwitch(page: Page): Locator {
  return threadsView(page).getByRole("group", { exact: true, name: THREAD_LIST });
}

/** One part of the switch: its name is its word, and Waiting on me's its word and its count. */
export function choicePart(page: Page, choice: Choice): Locator {
  return choiceSwitch(page).getByRole("button", {
    name: new RegExp(`^${literal(CHOICES[choice])}( \\d+)?$`),
  });
}

/** The bar's Filter trigger, "Filter" or "Filter · N". */
export function filterTrigger(page: Page): Locator {
  return control(threadsBar(page), CONTROL.panelTrigger);
}

/** The chip that reads `words`, either in the bar's line or in its shared more-chips panel.
 *  The panel is portalled outside the bar, and each chip stands in only one of those places. */
export function filterChip(page: Page, words: string): Locator {
  const morePanel = page.getByRole("dialog", { name: /^\d+ more filters?$/ });
  return control(threadsBar(page), CONTROL.chip)
    .or(control(morePanel, CONTROL.chip))
    .filter({ hasText: words });
}

/** Reveals a chip before reading or pressing it (SF-4). At widths where the shared bar keeps it
 *  behind "+N more", open that panel rather than requiring a chip to fit in the bar's line. */
export async function openFilterChip(page: Page, words: string): Promise<Locator> {
  const chip = filterChip(page, words);
  const more = threadsBar(page).getByRole("button", { name: /^\d+ more filters?$/ });
  const place = await settledState(`the chip "${words}"`, [
    ["line-or-panel", chip],
    ["more", more],
  ]);
  if (place === "more") await more.click();
  await expect(chip, `the whole chip "${words}"`).toBeVisible();
  return chip;
}

/** The bar's × beside Filter, in its wide layout. */
export function clearFiltersButton(page: Page): Locator {
  return threadsBar(page).getByRole("button", { exact: true, name: CLEAR_FILTERS });
}

/** The bar's New thread. */
export function newThreadButton(page: Page): Locator {
  return control(threadsView(page), CONTROL.barAction).and(
    page.getByRole("button", { exact: true, name: NEW_THREAD })
  );
}

/** The list's `Pager`. */
export function threadsPager(page: Page): Locator {
  return control(threadsList(page), CONTROL.pager);
}

/** The list's empty line, with its own control. */
export function threadsEmpty(page: Page): Locator {
  return threadsList(page).locator("[data-thread-empty]");
}

/** Every row the list draws, in order. */
export function threadRows(page: Page): Locator {
  return threadsList(page).locator("[data-thread-row]");
}

/** The row of the record `id`. */
export function threadRow(page: Page, id: string): Locator {
  return threadsList(page).locator(`[data-thread-row="${id}"]`);
}

/** The opened record. */
export function openedRecord(page: Page): Locator {
  return threadsView(page).locator("[data-thread-record]");
}

/** The opened record's frame head: Threads' own, or the ask card's. */
export function recordHead(page: Page): Locator {
  return openedRecord(page).locator("[data-thread-record-head], [data-ask-card-head]").first();
}

/** The kind word and the state word of a frame head. */
export function headKind(head: Locator): Locator {
  return head.locator("[data-thread-kind], [data-ask-kind]").first();
}
export function headState(head: Locator): Locator {
  return head.locator("[data-thread-state], [data-ask-state]");
}

/** Every text box of the opened record: the record's one box (`U4`). */
export function recordTextboxes(page: Page): Locator {
  return openedRecord(page).getByRole("textbox");
}

/** The opened record's thread order control (`REC-7`). */
export function threadOrderControl(page: Page): Locator {
  return openedRecord(page)
    .locator("[data-thread-head]")
    .getByRole("button", { name: THREAD_ORDER_CONTROL });
}

/** New thread, opened. */
export function newThreadPanel(page: Page): Locator {
  return threadsView(page).locator("[data-new-thread]");
}

/** New thread's chooser trigger: "Agent" and what it shows, or "Agent (optional)". */
export function chooserTrigger(page: Page): Locator {
  return listTrigger(newThreadPanel(page), /^Agent( \(optional\))?( |$)/);
}

/** New thread's chooser list, open: a `listbox` named "Agent options". */
export function chooserList(page: Page): Locator {
  return page.getByRole("listbox", { exact: true, name: `${CHOOSER} options` });
}

/** The chooser's filter, the shared `SearchBox`: a `combobox` named "Filter agents". */
export function chooserSearch(page: Page): Locator {
  return page.getByRole("combobox", { exact: true, name: CHOOSER_FILTER });
}

/** One agent's option in the chooser's open list: named by the agent's name, then its detail. */
export function chooserOption(page: Page, name: string): Locator {
  return chooserList(page).getByRole("option", { name: new RegExp(`^${literal(name)}(,|$)`) });
}

/** New thread's chooser by `AgentRecipientList`'s own mark of its single-choice form, which no
 *  `MultiSelect` drawn in its place carries (spec R4). */
export function chooserForm(page: Page): Locator {
  return newThreadPanel(page).locator("[data-agent-choice]");
}

/** The id of the chooser's option whose address is `target`: it ends with `-option-` and the
 *  address, encoded (`MultiSelect`'s `optionId`). */
export function chooserOptionId(target: string): RegExp {
  return new RegExp(`-option-${literal(encodeURIComponent(target))}$`);
}

/** One option of the chooser's open list, read through its role: its accessible name (the
 *  agent's name and its state), its address (the end of its id) and its `aria-selected`. */
export interface ChooserOptionReading {
  readonly name: string;
  readonly selected: boolean;
  readonly target: string;
}

/** Every option of the chooser's open list, in its order, once two reads a poll apart agree. A
 *  list still loading holds none, so a caller first waits for the options it reads. */
export function chooserOptions(page: Page): Promise<ChooserOptionReading[]> {
  return settledValue("the chooser's options", () =>
    chooserList(page)
      .getByRole("option")
      .evaluateAll((options) =>
        options.map((option) => {
          const at = option.id.lastIndexOf("-option-");
          return {
            name: option.getAttribute("aria-label") ?? (option.textContent ?? "").trim(),
            selected: option.getAttribute("aria-selected") === "true",
            target: at < 0 ? "" : decodeURIComponent(option.id.slice(at + "-option-".length)),
          };
        })
      )
  );
}

/** The Inbox bar's New message, which opens the compose dialog. */
export function newMessageButton(page: Page): Locator {
  return controlRow(page).getByRole("button", { exact: true, name: NEW_MESSAGE });
}

/** The Inbox's compose dialog. */
export function composeDialog(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: NEW_MESSAGE });
}

/** The compose dialog's recipient list, open: a `listbox` named "Recipients options". */
export function recipientsList(page: Page): Locator {
  return page.getByRole("listbox", { exact: true, name: `${RECIPIENTS} options` });
}

/** The recipient list's search, `MultiSelect`'s own: a `combobox` named "Search agents". */
export function recipientsSearch(page: Page): Locator {
  return page.getByRole("combobox", { exact: true, name: SEARCH_AGENTS });
}

// =============================================================================================
// Addresses, and opening the view
// =============================================================================================

/** `/issues/<key>/threads`, with `id` the record's own address, and the list's query. */
export function threadsPath(key: string, id?: string, query: AddressQuery = {}): string {
  const path = id === undefined ? `/issues/${key}/threads` : `/issues/${key}/threads/${id}`;
  const search = new URLSearchParams();
  for (const [name, value] of Object.entries(query)) {
    if (value !== undefined) search.set(ADDRESS[name as keyof typeof ADDRESS], value);
  }
  const written = search.toString();
  return written === "" ? path : `${path}?${written}`;
}

/** The address's query, read from the page's URL. */
export function addressQuery(page: Page): AddressQuery {
  const url = new URL(page.url());
  const query: AddressQuery = {};
  for (const name of Object.keys(ADDRESS) as (keyof typeof ADDRESS)[]) {
    const value = url.searchParams.get(ADDRESS[name]);
    if (value !== null) query[name] = value;
  }
  return query;
}

/** Fails unless the page's address holds exactly `query` and the path `path`. */
export async function expectAddress(page: Page, path: string, query: AddressQuery): Promise<void> {
  await expect
    .poll(
      () => {
        const url = new URL(page.url());
        return { path: url.pathname, query: addressQuery(page) };
      },
      { message: `the address is ${path} with ${JSON.stringify(query)}` }
    )
    .toEqual({ path, query });
}

/** The size a case reads at: R1's window heights at R1's widths, the suite's own at the others. */
export function sizeAt(width: number): { readonly height: number; readonly width: number } {
  return R1_SIZES.find((size) => size.width === width) ?? viewportAt(width);
}

/** A page signed in as the reader with the new issue page on, at `width`, with a coarse pointer
 *  where `coarse` says so. The project's own `page` is used where its pointer is the one asked
 *  for, and a context of its own otherwise, which `close` shuts. */
export async function threadsPageAt(
  fixtures: { readonly browser: Browser; readonly context: BrowserContext; readonly page: Page },
  info: TestInfo,
  width: number,
  coarse = false
): Promise<{ readonly close: () => Promise<void>; readonly page: Page }> {
  const touch = info.project.use.hasTouch === true;
  const size = sizeAt(width);
  if (touch === coarse) {
    await withIssuePage(fixtures.context, READER);
    await fixtures.page.setViewportSize(size);
    return { close: async () => {}, page: fixtures.page };
  }
  const context = await asUser(fixtures.browser, READER, { hasTouch: coarse, viewport: size });
  await withIssuePage(context, READER);
  return { close: () => context.close(), page: await context.newPage() };
}

/** Fails unless the page's pointer is the one the case emulates (plan line 104). */
export async function expectPointer(page: Page, coarse: boolean): Promise<void> {
  const matches = await page.evaluate(() => matchMedia("(pointer: coarse)").matches);
  expect(matches, `the page's pointer is ${coarse ? "coarse" : "fine"}`).toBe(coarse);
}

/** Opens `path` and fails unless the page draws the view. */
export async function gotoThreads(page: Page, path: string): Promise<void> {
  await page.goto(path);
  await expect(threadsView(page), `${path} draws no Threads view`).toBeVisible();
}

/** Fails unless the list draws its first rows, and answers how many. */
export async function expectRows(page: Page, where: string): Promise<number> {
  await expect(threadRows(page).first(), `${where}: the list draws no row`).toBeVisible();
  return (await drawnRowIds(page)).length;
}

// =============================================================================================
// What the view draws
// =============================================================================================

/** The ids of the rows the list draws, in order, once two reads agree. */
export function drawnRowIds(page: Page): Promise<string[]> {
  return settledValue("the list's rows", () =>
    threadRows(page).evaluateAll((rows) =>
      rows.map((row) => row.getAttribute("data-thread-row") ?? "")
    )
  );
}

/** The `Pager`'s count line, read once it shows. */
export async function pagerCount(
  page: Page
): Promise<{ readonly from: number; readonly of: number; readonly to: number }> {
  const count = threadsPager(page).getByText(PAGER_COUNT);
  await expect(count, "the Pager draws no count line").toBeVisible();
  // The wait above drew the count line, whose words are the page's count of that page.
  const read = PAGER_COUNT.exec((await count.textContent())?.trim() ?? "");
  if (read === null) throw new Error("the Pager's count line reads no count");
  return { from: Number(read[1]), of: Number(read[3]), to: Number(read[2]) };
}

/** Fails unless the `Pager` counts `of` threads from its first page. */
export async function expectCount(page: Page, of: number, where: string): Promise<void> {
  await expect(
    threadsPager(page).getByText(PAGER_COUNT),
    `${where}: the Pager's count line`
  ).toHaveText(`Threads ${of === 0 ? 0 : 1}–${Math.min(PAGE_ROWS, of)} of ${of}`);
}

/** Every row id of every page of the list that is on, from its first page: one press of Next for
 *  each page after it. */
export async function everyPageIds(page: Page, where: string): Promise<string[]> {
  const ids: string[] = [];
  const first = await pagerCount(page);
  const pages = Math.ceil(first.of / PAGE_ROWS);
  for (let index = 0; index < pages; index += 1) {
    if (index > 0) {
      await threadsPager(page).getByRole("button", { exact: true, name: NEXT_PAGE }).click();
      await expect(
        threadsPager(page).getByText(PAGER_COUNT),
        `${where}: page ${index + 1}`
      ).toHaveText(
        `Threads ${index * PAGE_ROWS + 1}–${Math.min((index + 1) * PAGE_ROWS, first.of)} of ${first.of}`
      );
    }
    ids.push(...(await drawnRowIds(page)));
  }
  return ids;
}

/** Opens Filter's panel and picks `words` in its field `field`, each once, then shuts the list.
 *  Answers the panel, which stays open. */
export async function pickFilter(
  page: Page,
  field: "Kind" | "State" | "With",
  words: readonly string[]
): Promise<Locator> {
  const panel = await openFilterPanel(page, threadsView(page));
  const trigger = listTrigger(panel, field);
  await trigger.click();
  const list = listOf(trigger);
  for (const word of words) {
    await list.getByRole("option", { name: new RegExp(`^${literal(word)}(,|$)`) }).click();
  }
  await page.keyboard.press("Escape");
  await expect(list, `${field}'s list shuts`).toHaveCount(0);
  return panel;
}

/** Shuts Filter's panel by its own trigger. */
export async function shutFilterPanel(page: Page): Promise<void> {
  const panel = page.getByRole("dialog", { exact: true, name: FILTER });
  await filterTrigger(page).click();
  await expect(panel, "Filter's panel shuts").toHaveCount(0);
}

/** Picks one sort in View's menu, and shuts it again. */
export async function pickSort(
  page: Page,
  by: "activity" | "started",
  order: "newest" | "oldest"
): Promise<void> {
  const menu = await openDisplayMenu(page, VIEW, threadsView(page));
  await menu
    .getByRole("group", { name: SORT_BY.section })
    .getByRole("radio", { name: SORT_BY[by] })
    .check();
  await menu
    .getByRole("group", { name: SORT_ORDER.section })
    .getByRole("radio", { name: SORT_ORDER[order] })
    .check();
  await control(threadsBar(page), CONTROL.displayMenu).click();
  await expect(menu, "View's menu shuts").toHaveCount(0);
}

// =============================================================================================
// The width rule
// =============================================================================================

/** One column's box and the element it scrolls in, as `columnBoxes` reads them. */
interface ColumnBox {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  /** Whether the column scrolls in an element of its own: the column, or one inside it. */
  readonly ownScroll: boolean;
  readonly width: number;
}

/** What one case of the width rule measures. */
export interface WidthReading {
  readonly column: number;
  readonly innerHeight: number;
  readonly list: ColumnBox | null;
  readonly record: ColumnBox | null;
  readonly root: number;
}

/** Measures the page's column, the view and its two columns. */
export function readWidths(page: Page): Promise<WidthReading> {
  return page.evaluate(() => {
    const column = document.querySelector<HTMLElement>('[data-testid="issue-column"]');
    const root = document.querySelector<HTMLElement>(
      '[data-issue-page] section[aria-label="Threads"]'
    );
    const box = (selector: string) => {
      const element = root?.querySelector<HTMLElement>(selector) ?? null;
      if (element === null || element.getClientRects().length === 0) return null;
      const rect = element.getBoundingClientRect();
      const scrolls = (node: Element) => /(auto|scroll)/.test(getComputedStyle(node).overflowY);
      const ownScroll = scrolls(element) || [...element.querySelectorAll("*")].some(scrolls);
      return {
        bottom: rect.bottom,
        left: rect.left,
        ownScroll,
        right: rect.right,
        width: rect.width,
      };
    };
    const inner =
      column === null
        ? 0
        : column.clientWidth -
          Number.parseFloat(getComputedStyle(column).paddingLeft) -
          Number.parseFloat(getComputedStyle(column).paddingRight);
    return {
      column: inner,
      innerHeight: window.innerHeight,
      list: box("[data-thread-list]"),
      record: box("[data-thread-main]"),
      root: root?.getBoundingClientRect().width ?? 0,
    };
  });
}

/** The scroll of each column (every element in it that scrolls, summed) and of the page, and
 *  whether the list has rows past the foot of the element it scrolls in, read once they have held
 *  still for ten frames: a wheel's scroll lands over frames (`frames.ts`'s `settledScrollTop`). */
function settledScrolls(
  page: Page
): Promise<{ list: number; listOverflows: boolean; record: number; window: number }> {
  return page.evaluate(async () => {
    const root = document.querySelector('[data-issue-page] section[aria-label="Threads"]');
    const scrollers = (selector: string) => {
      const element = root?.querySelector<HTMLElement>(selector);
      if (element === null || element === undefined) return [];
      return [element, ...element.querySelectorAll<HTMLElement>("*")].filter((node) =>
        /(auto|scroll)/.test(getComputedStyle(node).overflowY)
      );
    };
    const read = () => ({
      list: scrollers("[data-thread-list]").reduce((sum, node) => sum + node.scrollTop, 0),
      listOverflows: scrollers("[data-thread-list]").some(
        (node) => node.scrollHeight > node.clientHeight + 1
      ),
      record: scrollers("[data-thread-main]").reduce((sum, node) => sum + node.scrollTop, 0),
      window: window.scrollY,
    });
    let last = read();
    let still = 0;
    for (let frames = 0; still < 10 && frames < 200; frames += 1) {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      setTimeout(drawn.resolve, 100);
      await drawn.promise;
      const now = read();
      still = JSON.stringify(now) === JSON.stringify(last) ? still + 1 : 0;
      last = now;
    }
    if (still < 10) {
      throw new Error(`Threads scrolls did not settle within 200 frames: ${JSON.stringify(last)}`);
    }
    return last;
  });
}

/** One width's line, which a run prints case by case. */
function widthLine(width: number, state: string, reading: WidthReading): string {
  const columnOf = (box: ColumnBox | null) =>
    box === null ? "none" : `${Math.round(box.width)} px`;
  return `width ${width}, ${state}: column ${Math.round(reading.column)} px, Threads ${Math.round(reading.root)} px, list ${columnOf(reading.list)}, record ${columnOf(reading.record)}`;
}

/**
 * The width rule at `width` (plan line 91): with the list open and with `record` open, the view
 * takes the inner width of the column the page leaves, within 1 px; with nothing open there is no
 * record column and the list's width is the view's (`ST-6`); where the column is under 1,304 px an
 * opened record takes the whole column with no list beside it, and from a 1024 px window it is
 * never narrower than 636 px; from a 1,304 px column the list and the record stand side by side,
 * each scrolling in an element of its own, a scroll of either moving it alone, and both ending at
 * one line no lower than the window's foot; and the page does not scroll sideways. Each reading is
 * printed, so a run shows case by case what it measured. Assertions are soft, so a case reports
 * every rule it breaks.
 */
export async function expectThreadsFill(
  page: Page,
  key: string,
  record: string,
  width: number
): Promise<void> {
  await gotoThreads(page, threadsPath(key, undefined, { choice: "all" }));
  await expectRows(page, `width ${width}, nothing open`);
  const listed = await settledValue(`the widths at ${width} px, nothing open`, () =>
    readWidths(page)
  );
  console.log(widthLine(width, "nothing open", listed));
  expect
    .soft(
      Math.abs(listed.root - listed.column),
      `width ${width}, nothing open: Threads ${listed.root} px in a column of ${listed.column} px`
    )
    .toBeLessThanOrEqual(1);
  expect.soft(listed.record, `width ${width}, nothing open: a record column is drawn`).toBeNull();
  expect
    .soft(
      Math.abs((listed.list?.width ?? 0) - listed.root),
      `width ${width}, nothing open: the list is ${listed.list?.width ?? 0} px of Threads' ${listed.root} px`
    )
    .toBeLessThanOrEqual(1);
  await assertPageFits(page);

  await gotoThreads(page, threadsPath(key, record, { choice: "all" }));
  await expect(openedRecord(page), `width ${width}: the record opens`).toBeVisible();
  const opened = await settledValue(`the widths at ${width} px, a record open`, () =>
    readWidths(page)
  );
  console.log(widthLine(width, "a record open", opened));
  expect
    .soft(
      Math.abs(opened.root - opened.column),
      `width ${width}, a record open: Threads ${opened.root} px in a column of ${opened.column} px`
    )
    .toBeLessThanOrEqual(1);
  const recordWidth = opened.record?.width ?? 0;
  if (width >= 1024) {
    expect
      .soft(recordWidth, `width ${width}: the record is ${recordWidth} px`)
      .toBeGreaterThanOrEqual(RECORD_FLOOR);
  }
  if (opened.column < SPLIT_FROM) {
    expect
      .soft(
        opened.list,
        `width ${width}: a list stands beside the record in a ${opened.column} px column`
      )
      .toBeNull();
    expect
      .soft(
        Math.abs(recordWidth - opened.root),
        `width ${width}: the record is ${recordWidth} px of Threads' ${opened.root} px`
      )
      .toBeLessThanOrEqual(1);
  } else {
    expect.soft(opened.list, `width ${width}: no list beside the record`).not.toBeNull();
    const list = opened.list;
    const shown = opened.record;
    if (list !== null && shown !== null) {
      expect
        .soft(list.right, `width ${width}: the list stands left of the record`)
        .toBeLessThanOrEqual(shown.left);
      expect.soft(list.ownScroll, `width ${width}: the list scrolls with the page`).toBe(true);
      expect.soft(shown.ownScroll, `width ${width}: the record scrolls with the page`).toBe(true);
      expect
        .soft(
          Math.abs(list.bottom - shown.bottom),
          `width ${width}: the list ends at ${list.bottom} px and the record at ${shown.bottom} px`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          Math.max(list.bottom, shown.bottom),
          `width ${width}: a column runs past the window's foot`
        )
        .toBeLessThanOrEqual(opened.innerHeight + 1);
      await expectOwnScroll(page, width, shown, list);
    }
  }
  await assertPageFits(page);
}

/** A wheel over the record moves the record alone, and one over the list moves the list alone
 *  where it has rows past its foot to move; neither moves the page (`LS-4`). */
async function expectOwnScroll(
  page: Page,
  width: number,
  record: ColumnBox,
  list: ColumnBox
): Promise<void> {
  const before = await settledScrolls(page);
  await page.mouse.move((record.left + record.right) / 2, (record.bottom * 2) / 3);
  await page.mouse.wheel(0, 600);
  // `settledScrolls` reads once every scroll has held still for ten frames, so it is settled.
  const afterRecord = await settledScrolls(page);
  expect
    .soft(afterRecord.record, `width ${width}: a wheel over the record does not move it`)
    .toBeGreaterThan(before.record);
  expect
    .soft(afterRecord.list, `width ${width}: a wheel over the record moves the list`)
    .toBe(before.list);
  expect
    .soft(afterRecord.window, `width ${width}: a wheel over the record moves the page`)
    .toBe(before.window);
  await page.mouse.move((list.left + list.right) / 2, (list.bottom * 2) / 3);
  await page.mouse.wheel(0, 600);
  const afterList = await settledScrolls(page);
  if (afterRecord.listOverflows) {
    expect
      .soft(afterList.list, `width ${width}: a wheel over the list does not move it`)
      .toBeGreaterThan(afterRecord.list);
  }
  expect
    .soft(afterList.record, `width ${width}: a wheel over the list moves the record`)
    .toBe(afterRecord.record);
  expect
    .soft(afterList.window, `width ${width}: a wheel over the list moves the page`)
    .toBe(afterRecord.window);
}

// =============================================================================================
// The cost of a cold load
// =============================================================================================

/** One request of a cold load under `/api/`: its path and query as sent, its route
 *  (`apiRoute`), and the bytes of the JSON it answered, 0 for an answer that is not JSON. */
export interface LoadRead {
  readonly bytes: number;
  readonly path: string;
  readonly route: string;
}

/** What a set of a cold load's requests cost: how many there were, by route, and the bytes of
 *  the JSON they answered. */
export interface ReadsCost {
  readonly byRoute: readonly RouteCount[];
  readonly jsonBytes: number;
  readonly requests: number;
}

/** What one cold load cost: its requests under `/api/`, the bytes of the JSON they answered, and
 *  the reads of one thread each it sent; and of them, Threads' own reads (`own`), which R40's
 *  bound counts, and every other read with its bytes (`others`), which it does not. */
export interface LoadCost extends ReadsCost {
  /** Threads' own reads, as INFRA-5704's R15 lists them (`isThreadsOwnRead`). */
  readonly own: ReadsCost;
  /** Every other read of the load, in the order the page sent them, with its bytes: the page's
   *  whole-list outline reads (`useOutlineReads`), the shell's and the like. The whole page's
   *  first load is part N's (dispatch://INFRA-3940,
   *  dispatch://INFRA-6935/comment/bd3980fa-e207-442a-8c3a-843b42881dbf), so a row prints them
   *  and counts none. */
  readonly others: readonly LoadRead[];
  /** The requests that read one thread by its id: a comment, a message or an ask. */
  readonly perThread: readonly string[];
}

/** The routes that read one thread by its id. */
const PER_THREAD =
  /^\/api\/v1\/(comments|asks|messages)\/:id$|^\/api\/v1\/issues\/:id\/messages\/:id$/;

/** The three thread page routes; a page read names its `order` (the outline's whole-list reads
 *  of the same routes name none). */
const THREAD_PAGES = /^\/api\/v1\/issues\/:id\/(comments|messages|asks)$/;

/** The routes of Threads' own reads that are Threads' whatever their query: the opened record's
 *  reads and R12's lookups (one thread by its id), the reference names, R7's events, and
 *  `me/replies` and `me/state`, which Threads reads where the page does not hold them. */
const THREADS_OWN =
  /^\/api\/v1\/(comments|asks|messages)\/:id$|^\/api\/v1\/reference-targets$|^\/api\/v1\/issues\/:id\/events$|^\/api\/v1\/me\/(replies|state)$/;

/** Whether `read` is one of Threads' own reads, as INFRA-5704's R15 lists them: the three thread
 *  pages, the opened record's reads, the reference names, R7's events, and `me/replies` and
 *  `me/state` (R40; dispatch://INFRA-6935/comment/bd3980fa-e207-442a-8c3a-843b42881dbf). */
function isThreadsOwnRead(read: LoadRead): boolean {
  if (THREADS_OWN.test(read.route)) return true;
  return (
    THREAD_PAGES.test(read.route) &&
    new URL(read.path, "http://threads.test").searchParams.has("order")
  );
}

/** What `reads` cost together. */
function readsCost(reads: readonly LoadRead[]): ReadsCost {
  const counts = new Map<string, number>();
  for (const read of reads) counts.set(read.route, (counts.get(read.route) ?? 0) + 1);
  return {
    byRoute: [...counts]
      .map(([route, count]) => ({ count, route }))
      .sort((a, b) => b.count - a.count || a.route.localeCompare(b.route)),
    jsonBytes: reads.reduce((sum, read) => sum + read.bytes, 0),
    requests: reads.length,
  };
}

/** Opens `path` in a context of its own, cold, signed in as the reader with the new page on, at
 *  `width` (1440 px where none is named), and answers what the load cost once `ready` holds and
 *  the page has gone quiet. */
export async function coldLoad(
  browser: Browser,
  path: string,
  ready: (page: Page) => Promise<void>,
  width = 1440
): Promise<LoadCost> {
  const context = await asUser(browser, READER, { viewport: sizeAt(width) });
  try {
    await withIssuePage(context, READER);
    const page = await context.newPage();
    const traffic: ApiRequests = watchApiRequests(page);
    // Each request under `/api/` in the order the page sent it, and the bytes of the JSON each
    // answered, so every read is named with its own bytes.
    const sent: Request[] = [];
    const bodies = new Map<Request, Promise<number>>();
    page.on("request", (request: Request) => {
      if (new URL(request.url()).pathname.startsWith("/api/")) sent.push(request);
    });
    page.on("response", (response: Response) => {
      const url = new URL(response.url());
      const type = response.headers()["content-type"] ?? "";
      if (!url.pathname.startsWith("/api/") || !type.includes("json")) return;
      bodies.set(
        response.request(),
        response.body().then(
          (body) => body.length,
          () => 0
        )
      );
    });
    await gotoThreads(page, path);
    await ready(page);
    await expectLoadSettled(traffic);
    const reads = await Promise.all(
      sent.map(async (request): Promise<LoadRead> => {
        const url = new URL(request.url());
        return {
          bytes: (await bodies.get(request)) ?? 0,
          path: `${url.pathname}${url.search}`,
          route: apiRoute(url.pathname),
        };
      })
    );
    return {
      ...readsCost(reads),
      others: reads.filter((read) => !isThreadsOwnRead(read)),
      own: readsCost(reads.filter(isThreadsOwnRead)),
      perThread: reads.filter((read) => PER_THREAD.test(read.route)).map((read) => read.path),
    };
  } finally {
    await context.close();
  }
}

// =============================================================================================
// The seeds: who writes
// =============================================================================================

/** The person every row signs in as. */
export const READER = "alice";

/** Another person, who writes in some threads. */
export const OTHER = "bob";

/** An agent's session, named by its title (`U1`). */
function agent(id: string, title: string): Actor {
  return { id, kind: "session", origin: { session_title: title } };
}

/** The agent that plans: it asks, replies and writes on the spec's text. */
export const PLANNER = agent("tdz-planner", "Planner (threads design)");

/** The agent that reviews. */
export const REVIEWER = agent("tdz-reviewer", "Reviewer (threads design)");

/** The agents that write the issue's notes, in turn. */
export const NOTE_WRITERS: readonly Actor[] = [
  "Builder",
  "Checker",
  "Runner",
  "Watcher",
  "Reporter",
  "Keeper",
].map((name) => agent(`tdz-${name.toLowerCase()}`, `${name} (threads design)`));

/** The options that write as `actor`. */
function as(actor: Actor) {
  return { actor, as: "agent" as const };
}

/** The options that write as person `login`. */
function by(login: string) {
  return { login };
}

/** A project of its own, under a fresh key, so seeds of one row never meet. */
async function freshProject(name: string): Promise<string> {
  const key = `T${randomUUID().replaceAll("-", "").slice(0, 7).toUpperCase()}`;
  await createProject({ key, name });
  return key;
}

/** Counts the requests a seed sends through the harness's routes. */
class Requests {
  count = 0;

  /** Sends `request` and counts it. */
  async send<T>(request: () => Promise<T>): Promise<T> {
    this.count += 1;
    return request();
  }
}

/** `count` sends, ten at a time, each answered in the order of its index: the most writes the
 *  harness's server takes at once from one row without a queue of its own (`scale-seed.ts`). */
async function tenAtATime<T>(count: number, send: (index: number) => Promise<T>): Promise<T[]> {
  const answered: T[] = [];
  for (let start = 0; start < count; start += 10) {
    answered.push(
      ...(await Promise.all(
        Array.from({ length: Math.min(10, count - start) }, (_unused, offset) =>
          send(start + offset)
        )
      ))
    );
  }
  return answered;
}

/** The word a search finds (`SF-2`, counts C17's "migrate"), and one no thread holds (`ST-13`). */
export const SEARCH_WORD = "migrate";
export const NO_MATCH_WORD = "zebra";

/** A sentence that holds the search word. */
const SEARCHED = `We ${SEARCH_WORD} the store in this step.`;

// =============================================================================================
// Reading a seeded issue back
// =============================================================================================

/** One thread of All, as the server reads it back. */
export interface SeededThread {
  readonly id: string;
  readonly kind: ThreadKind;
  /** An ask's state for Filter's State field; null for every other thread. */
  readonly state: AskStateFilter | null;
  readonly startedAt: string;
  readonly lastActivityAt: string;
  /** Who wrote in it: a person by login, an agent by its session id. */
  readonly authors: readonly string[];
  /** The words of every entry: the root, the replies, an ask's options and answer. */
  readonly words: string;
}

/** Who an actor is, as `SeededThread.authors` holds it. */
function authorOf(actor: { readonly id: string } | null | undefined): string {
  return actor?.id ?? "";
}

/** The query every page of the read-back takes. */
const READ_BACK = { limit: 100, order: "activity" } as const;

/**
 * Every thread of All on `key`, read through the three routes the list reads, a hundred a page:
 * each comment thread a person wrote in or on text (`person=in`), each message thread a person
 * wrote in or whose root has no target, and every ask. Answers them with the requests it sent.
 */
export async function readBack(key: string, requests: Requests): Promise<SeededThread[]> {
  const threads: SeededThread[] = [];
  for (let before: string | null | undefined; before !== null; ) {
    const page = await requests.send(() =>
      readAs<CommentThreadPage>(
        routeUrl("/api/v1/issues/{key}/comments", { key }, { ...READ_BACK, before, person: "in" })
      )
    );
    for (const row of page.threads ?? []) {
      const replies = row.replies ?? [];
      threads.push({
        authors: [authorOf(row.comment.author), ...replies.map((reply) => authorOf(reply.author))],
        id: row.comment.id,
        kind: row.comment.anchor === null || row.comment.anchor === undefined ? "comment" : "text",
        lastActivityAt: row.last_activity_at,
        startedAt: row.comment.created_at,
        state: null,
        words: [row.comment.body, ...replies.map((reply) => reply.body)].join("\n"),
      });
    }
    before = page.before;
  }
  for (let before: string | null | undefined; before !== null; ) {
    const page = await requests.send(() =>
      readAs<MessageThreadPage>(
        routeUrl("/api/v1/issues/{key}/messages", { key }, { ...READ_BACK, before, person: "in" })
      )
    );
    for (const row of page.threads ?? []) {
      const replies = row.replies ?? [];
      const note =
        (row.message.target === null || row.message.target === undefined) &&
        row.message.author.kind !== "user";
      threads.push({
        authors: [authorOf(row.message.author), ...replies.map((reply) => authorOf(reply.author))],
        id: row.message.id,
        kind: note ? "note" : "message",
        lastActivityAt: row.last_activity_at,
        startedAt: row.message.created_at,
        state: null,
        words: [row.message.body, ...replies.map((reply) => reply.body)].join("\n"),
      });
    }
    before = page.before;
  }
  for (let before: string | null | undefined; before !== null; ) {
    const page = await requests.send(() =>
      readAs<AskThreadPage>(
        routeUrl("/api/v1/issues/{key}/asks", { key }, { ...READ_BACK, before, thread: "1" })
      )
    );
    for (const row of page.threads ?? []) {
      const replies = row.thread?.replies ?? [];
      const decision = row.block_id !== null && row.block_artifact !== undefined;
      threads.push({
        authors: [
          authorOf(row.author),
          ...replies.map((reply) => authorOf(reply.author)),
          ...(row.answer === null ? [] : [row.answer.user]),
          ...(row.resolution === undefined ? [] : [authorOf(row.resolution.actor)]),
        ],
        id: row.id,
        kind: row.kind === "approval" ? "approval" : decision ? "decision" : "question",
        lastActivityAt: row.last_activity_at,
        startedAt: row.created_at,
        state: row.state === "open" ? "open" : row.resolution === undefined ? "answered" : "closed",
        words: [
          row.question,
          ...(row.options ?? []).map((option) => option.label),
          row.answer?.text ?? "",
          ...replies.map((reply) => reply.body),
        ].join("\n"),
      });
    }
    before = page.before;
  }
  return threads;
}

/** Orders threads by one sort of View's menu (`SF-9`): by their last activity or their start,
 *  newest or oldest first, and on the same time the larger id first under Newest first and the
 *  smaller under Oldest first, as the routes' `dir=asc` turns the time and the id around alike.
 *  Server times carry microseconds, which `Date.parse` drops, so they are compared whole
 *  (`compareTimestamps`). */
export function sortThreads(
  threads: readonly SeededThread[],
  sort: "activity" | "started",
  order: "newest" | "oldest"
): SeededThread[] {
  const time = (thread: SeededThread) =>
    sort === "started" ? thread.startedAt : thread.lastActivityAt;
  const way = order === "newest" ? -1 : 1;
  return [...threads].sort(
    (one, other) =>
      way *
      (compareTimestamps(time(one), time(other)) ||
        (one.id < other.id ? -1 : one.id > other.id ? 1 : 0))
  );
}

/** The ids of `threads` that hold the search's word in any entry. */
export function searchHits(threads: readonly SeededThread[], word: string): Set<string> {
  return new Set(
    threads
      .filter((thread) => thread.words.toLowerCase().includes(word.toLowerCase()))
      .map((thread) => thread.id)
  );
}

// =============================================================================================
// The seed of the largest issue (plan line 108)
// =============================================================================================

/** The split of LINUX-1225's 880 threads in All, by route (record part 6). */
export const LARGEST_SPLIT = { asks: 195, comments: 40, messages: 645 } as const;

/** The threads of All on the largest issue. */
export const LARGEST_THREADS = LARGEST_SPLIT.asks + LARGEST_SPLIT.comments + LARGEST_SPLIT.messages;

/** The entries of INFRA-460's standup: the root and 857 replies (counts C4a). */
export const LONG_THREAD_ENTRIES = 858;

/** The words each of the reply-order threads' three replies holds, naming its place. */
export const ORDER_REPLIES = [1, 2, 3].map((place) => `Reply ${place} of 3 names its place.`);

/** The spec of the largest issue: the sentences its comments on text quote, one a line. */
const LARGEST_QUOTES = Array.from(
  { length: 10 },
  (_unused, index) =>
    `Rule ${String(index + 1).padStart(2, "0")} keeps the ledger in its own column`
);

/** A note of 60 paragraphs, longer than every window the width rows read, so the record column
 *  has words past its foot to scroll. */
export const LONG_NOTE_BODY = Array.from(
  { length: 60 },
  (_unused, index) =>
    `Paragraph ${index + 1} of the long note. The build of the day passed its checks, and the next build waits for the store to settle before it starts.`
).join("\n\n");

/** The decision blocks of the largest issue's spec (`ASK-13`). */
const DECISION_BLOCKS = ["store-window", "cache-size", "copy-order", "retry-rule"] as const;

/** What `seedLargestIssue` wrote. */
export interface LargestIssue {
  readonly key: string;
  /** Every thread of All, read back from the server. */
  readonly threads: readonly SeededThread[];
  /** The ids of Waiting on me's rows: the threads the reader wrote in that hold a write past it. */
  readonly waiting: ReadonlySet<string>;
  /** The four threads the reply-order row reads, each with `ORDER_REPLIES` under its root: the
   *  reader's post, which her Inbox lists, and a comment, a message and an ask of others. */
  readonly order: {
    readonly ask: string;
    readonly comment: string;
    readonly message: string;
    readonly post: string;
  };
  /** The note whose body is `LONG_NOTE_BODY`. */
  readonly longNote: string;
  /** The note of `LONG_THREAD_ENTRIES` entries, where the seed was asked for it. */
  readonly longThread: string | null;
  /** The requests the seed sent through the harness's routes. */
  readonly requests: number;
}

/** One root of the largest issue's first phase, written in the order the interleave gives. */
type Root = () => Promise<string>;

/** The routes in the order the roots are written: each route at its share of the whole, so the
 *  three routes' times interleave as an issue's do, and no route's first page holds All's first
 *  page alone. */
function interleave(counts: Readonly<Record<"asks" | "comments" | "messages", number>>) {
  const total = counts.asks + counts.comments + counts.messages;
  const done = { asks: 0, comments: 0, messages: 0 };
  const order: ("asks" | "comments" | "messages")[] = [];
  for (let index = 0; index < total; index += 1) {
    const next = (["comments", "asks", "messages"] as const).reduce((best, route) =>
      (counts[route] * (index + 1)) / total - done[route] >
      (counts[best] * (index + 1)) / total - done[best]
        ? route
        : best
    );
    done[next] += 1;
    order.push(next);
  }
  return order;
}

/**
 * The largest issue of R1 at its real thread count (plan line 108): 880 threads in All, split as
 * production's LINUX-1225 is, 40 comment threads, 645 message threads and 195 asks, written
 * through the harness's routes ten at a time. Every root is written first, the three routes
 * interleaved, and every reply, answer and close after them, so a thread's start and its last
 * activity order the list differently (`SF-9`). The words hold `SEARCH_WORD` in roots, replies, an
 * ask's question, options and answer (`SF-2`), and the threads hold every kind of Filter's Kind,
 * every state of its State and a person, `OTHER`, for its With (`SF-5` to `SF-7`).
 *
 * - Comments: the reader's post with `ORDER_REPLIES` under it; another person's comment with
 *   them; 23 posts of the reader's, each with the planner's reply after (5 of the replies hold the
 *   word); 5 of the other person's, each with the reviewer's reply (3 hold it); 10 of the planner's
 *   on the spec's text, 4 with the other person's reply (2 hold it).
 * - Messages: the other person's message to the planner with `ORDER_REPLIES`; 5 of the reader's
 *   to the planner, each with its reply (2 hold the word); 639 agents' notes (20 hold it, 5 have
 *   the other person's reply, one has `LONG_NOTE_BODY`, and with `longThread` one has 857 replies).
 *   With `chooserAuthor` the first note is the session `CHOOSER_AGENTS.checker`'s, so New thread's
 *   chooser has an agent who wrote in the issue's threads among the registry's (`NEW-8`); the
 *   counts and the words are the same.
 * - Asks: an answered question with `ORDER_REPLIES`; 165 answered questions (the word in 4
 *   questions, 3 options and 3 answers); 8 open questions handed to the reader, at each urgency; 6
 *   declined, 5 retracted, 4 resolved; 4 decisions, blocks of the spec, 2 of them answered; 2
 *   approval requests of the spec, one answered "Request changes" and one approved.
 *
 * It reads every thread back, fails unless the routes hold 40, 645 and 195, and answers what it
 * wrote with the requests it sent.
 */
export async function seedLargestIssue(
  options: { readonly chooserAuthor?: boolean; readonly longThread?: boolean } = {}
): Promise<LargestIssue> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("The largest issue"));
  const issue = await requests.send(() =>
    createIssue({
      force: true,
      project,
      spec: `# Release\n\n${LARGEST_QUOTES.map((quote) => `${quote}.`).join("\n\n")}\n`,
      title: "The release with the most threads",
    })
  );
  const key = issue.key;
  const spec = issue.primary_artifact_id ?? "";
  if (spec === "") throw new Error(`${key} holds no spec`);

  // The two approval requests come first: the spec's second version is the one approved.
  const firstApproval = withOpenedAsk(
    await requests.send(() => requestApproval(spec, { summary: "The release order." }, as(PLANNER)))
  );
  await requests.send(() =>
    answerAsk(firstApproval.ask.id, {
      expected_edited_at: null,
      selected: ["Request changes"],
      text: "Name the order of the copies.",
    })
  );
  await requests.send(() =>
    editArtifact(
      spec,
      {
        ops: [{ after: "end", markdown: "The copies go in key order.", op: "insert" }],
        summary: "v2",
      },
      as(PLANNER)
    )
  );
  const secondApproval = withOpenedAsk(
    await requests.send(() => requestApproval(spec, { summary: "The copies' order." }, as(PLANNER)))
  );
  await requests.send(() =>
    answerAsk(secondApproval.ask.id, { expected_edited_at: null, selected: ["Approve"] })
  );

  // The four decisions: blocks of the spec, which its third version adds.
  await requests.send(() =>
    editArtifact(
      spec,
      {
        ops: [
          {
            after: "end",
            markdown: DECISION_BLOCKS.flatMap((block, index) => [
              `:::ask{#${block} urgency="med" multiple="false" state="open"}`,
              `Decision ${index + 1}: which way does the release go?`,
              "",
              "- First way: The copies go first.",
              "- Second way: The checks go first.",
              ":::",
              "",
            ]).join("\n"),
            op: "insert",
          },
        ],
        summary: "v3",
      },
      as(PLANNER)
    )
  );
  const decisions: string[] = [];
  for (const block of DECISION_BLOCKS) {
    decisions.push((await requests.send(() => indexedBlockAsk(key, block))).id);
  }

  // The roots, in three lists, then interleaved.
  const order = { ask: "", comment: "", message: "", post: "" };
  const readerPosts: string[] = [];
  const otherPosts: string[] = [];
  const textComments: string[] = [];
  const readerMessages: string[] = [];
  const notes: string[] = [];
  const answered: string[] = [];
  const open: string[] = [];
  const declined: string[] = [];
  const retracted: string[] = [];
  const resolved: string[] = [];
  let longNote = "";
  let longThread: string | null = null;

  const comments: Root[] = [
    async () => {
      order.post = (
        await createComment(key, { body: "The order of the release's replies, the oldest first." })
      ).id;
      return order.post;
    },
    async () => {
      order.comment = (
        await createComment(key, { body: "Which step of the release goes first?" }, by(OTHER))
      ).id;
      return order.comment;
    },
    ...Array.from(
      { length: 23 },
      (_unused, index): Root =>
        async () => {
          const id = (
            await createComment(key, {
              body: `Status post ${index + 1}: the release plan holds this week.`,
            })
          ).id;
          readerPosts.push(id);
          return id;
        }
    ),
    ...Array.from(
      { length: 5 },
      (_unused, index): Root =>
        async () => {
          const id = (
            await createComment(
              key,
              { body: `Question ${index + 1} from the review: does the plan hold?` },
              by(OTHER)
            )
          ).id;
          otherPosts.push(id);
          return id;
        }
    ),
    ...LARGEST_QUOTES.map(
      (quote, index): Root =>
        async () => {
          const id = (
            await createComment(
              key,
              {
                anchor: { artifact: "spec", quote },
                body: `Note ${index + 1} on the spec's words.`,
              },
              as(PLANNER)
            )
          ).id;
          textComments.push(id);
          return id;
        }
    ),
  ];
  const messages: Root[] = [
    async () => {
      order.message = (
        await createMessage(
          key,
          {
            body: "Which reply comes first in this thread?",
            delivery: "aside",
            target: "role:planner",
          },
          by(OTHER)
        )
      ).id;
      return order.message;
    },
    ...Array.from(
      { length: 5 },
      (_unused, index): Root =>
        async () => {
          const id = (
            await createMessage(key, {
              body: `Message ${index + 1} to the planner about the plan.`,
              delivery: "aside",
              target: "role:planner",
            })
          ).id;
          readerMessages.push(id);
          return id;
        }
    ),
    ...Array.from(
      { length: LARGEST_SPLIT.messages - 6 },
      (_unused, index): Root =>
        async () => {
          const named = NOTE_WRITERS[index % NOTE_WRITERS.length] ?? PLANNER;
          const writer = index === 0 && options.chooserAuthor === true ? CHOOSER_AUTHOR : named;
          const body =
            index === 4
              ? LONG_NOTE_BODY
              : `Note ${index + 1} from the ${named.origin?.session_title ?? "agent"}: the build of the day passed.${index % 32 === 0 ? ` ${SEARCHED}` : ""}`;
          const id = (await createMessage(key, { body }, as(writer))).id;
          notes[index] = id;
          if (index === 4) longNote = id;
          return id;
        }
    ),
  ];
  const asks: Root[] = [
    async () => {
      order.ask = (
        await createAsk(
          key,
          {
            options: [{ label: "Keep it" }, { label: "Drop it" }],
            question: "Does the release keep its first step?",
          },
          as(PLANNER)
        )
      ).id;
      return order.ask;
    },
    ...Array.from(
      { length: 165 },
      (_unused, index): Root =>
        async () => {
          const question = `Question ${index + 1}: does the plan keep step ${index + 1}?${index < 4 ? ` ${SEARCHED}` : ""}`;
          const second =
            index >= 4 && index < 7
              ? `${SEARCH_WORD.replace(/^./, (first) => first.toUpperCase())} it first`
              : "Drop it";
          const id = (
            await createAsk(
              key,
              { options: [{ label: "Keep it" }, { label: second }], question },
              as(PLANNER)
            )
          ).id;
          answered[index] = id;
          return id;
        }
    ),
    ...Array.from(
      { length: 8 },
      (_unused, index): Root =>
        async () => {
          const urgency = (["blocking", "high", "med", "low"] as const)[index % 4] ?? "med";
          const id = (
            await createAsk(
              key,
              {
                options: [{ label: "Yes" }, { label: "No" }],
                question: `Open question ${index + 1}: is step ${index + 1} ready?`,
                urgency,
              },
              as(PLANNER)
            )
          ).id;
          open.push(id);
          return id;
        }
    ),
    ...Array.from(
      { length: 6 },
      (_unused, index): Root =>
        async () => {
          const id = (
            await createAsk(
              key,
              { question: `Should step ${index + 1} wait for the review?` },
              as(PLANNER)
            )
          ).id;
          declined.push(id);
          return id;
        }
    ),
    ...Array.from(
      { length: 5 },
      (_unused, index): Root =>
        async () => {
          const id = (
            await createAsk(
              key,
              { question: `Does step ${index + 1} need a second copy?` },
              as(PLANNER)
            )
          ).id;
          retracted.push(id);
          return id;
        }
    ),
    ...Array.from(
      { length: 4 },
      (_unused, index): Root =>
        async () => {
          const id = (
            await createAsk(
              key,
              { question: `Is step ${index + 1} on the right day?` },
              as(PLANNER)
            )
          ).id;
          resolved.push(id);
          return id;
        }
    ),
  ];
  const lists = { asks, comments, messages };
  const written = { asks: decisions.length + 2, comments: 0, messages: 0 };
  const sequence = interleave({
    asks: asks.length,
    comments: comments.length,
    messages: messages.length,
  });
  const next = { asks: 0, comments: 0, messages: 0 };
  const roots = sequence.map((route) => {
    const root = lists[route][next[route]];
    next[route] += 1;
    if (root === undefined)
      throw new Error(`the largest issue has no ${route} root ${next[route]}`);
    written[route] += 1;
    return root;
  });
  await tenAtATime(roots.length, (index) => requests.send(roots[index] ?? (async () => "")));
  if (
    written.asks !== LARGEST_SPLIT.asks ||
    written.comments !== LARGEST_SPLIT.comments ||
    written.messages !== LARGEST_SPLIT.messages
  ) {
    throw new Error(
      `the largest issue's roots are ${JSON.stringify(written)}, not ${JSON.stringify(LARGEST_SPLIT)}`
    );
  }

  // The reply-order threads' replies, one after another, so each stands in its place.
  for (const [index, words] of ORDER_REPLIES.entries()) {
    const writer = index === 1 ? REVIEWER : PLANNER;
    await requests.send(() =>
      createComment(key, { body: words, reply_to: order.post }, as(writer))
    );
    await requests.send(() =>
      createComment(key, { body: words, reply_to: order.comment }, as(writer))
    );
    if (index === 0) {
      await requests.send(() =>
        answerAsk(order.ask, { expected_edited_at: null, selected: ["Keep it"], text: "Keep it." })
      );
    }
    await requests.send(() => createComment(key, { ask_id: order.ask, body: words }, as(writer)));
  }
  // Each answers the root, so the three stand side by side and an order turns them over.
  for (const [index, words] of ORDER_REPLIES.entries()) {
    await requests.send(() =>
      createMessage(
        key,
        { body: words, in_reply_to: order.message },
        index === 1 ? by(OTHER) : as(PLANNER)
      )
    );
  }

  // Every other reply, answer and close, after every root.
  const later: (() => Promise<unknown>)[] = [
    ...readerPosts.map(
      (post, index) => () =>
        createComment(
          key,
          {
            body: `Reply to status post ${index + 1}: noted for the plan.${index < 5 ? ` ${SEARCHED}` : ""}`,
            reply_to: post,
          },
          as(PLANNER)
        )
    ),
    ...otherPosts.map(
      (post, index) => () =>
        createComment(
          key,
          { body: `The plan holds.${index < 3 ? ` ${SEARCHED}` : ""}`, reply_to: post },
          as(REVIEWER)
        )
    ),
    ...textComments
      .slice(0, 4)
      .map(
        (comment, index) => () =>
          createComment(
            key,
            { body: `Read, and agreed.${index < 2 ? ` ${SEARCHED}` : ""}`, reply_to: comment },
            by(OTHER)
          )
      ),
    ...readerMessages.map(
      (message, index) => () =>
        createMessage(
          key,
          { body: `Noted.${index < 2 ? ` ${SEARCHED}` : ""}`, in_reply_to: message },
          as(PLANNER)
        )
    ),
    ...notes
      .slice(10, 15)
      .map(
        (note) => () => createMessage(key, { body: "Thanks, read.", in_reply_to: note }, by(OTHER))
      ),
    ...answered.map(
      (ask, index) => () =>
        answerAsk(ask, {
          expected_edited_at: null,
          selected: ["Keep it"],
          text: `Answer ${index + 1}: keep it.${index >= 7 && index < 10 ? ` ${SEARCHED}` : ""}`,
        })
    ),
    ...decisions
      .slice(0, 2)
      .map((ask) => () => answerAsk(ask, { expected_edited_at: null, selected: ["First way"] })),
    ...open.map((ask) => () => handAskOn(ask, READER)),
    ...declined.map((ask) => () => declineAsk(ask, { note: "The review decides this, not me." })),
    ...retracted.map(
      (ask) => () =>
        resolveAsk(ask, { kind: "retracted", reason: "A newer question asks this." }, as(PLANNER))
    ),
    ...resolved.map(
      (ask) => () =>
        resolveAsk(ask, { kind: "resolved", reason: "The review settled it." }, as(PLANNER))
    ),
  ];
  await tenAtATime(later.length, (index) => requests.send(later[index] ?? (async () => undefined)));

  if (options.longThread === true) {
    longThread = notes[5] ?? null;
    const root = longThread;
    if (root === null) throw new Error("the largest issue holds no note for the long thread");
    const writers = [...NOTE_WRITERS, PLANNER, REVIEWER];
    await tenAtATime(LONG_THREAD_ENTRIES - 1, (index) =>
      requests.send(() =>
        createMessage(
          key,
          { body: `Standup line ${index + 1}: the build is green.`, in_reply_to: root },
          index % 9 === 8 ? by(OTHER) : as(writers[index % writers.length] ?? PLANNER)
        )
      )
    );
  }

  const threads = await readBack(key, requests);
  const routes = {
    asks: threads.filter((thread) => thread.state !== null).length,
    comments: threads.filter((thread) => thread.kind === "comment" || thread.kind === "text")
      .length,
    messages: threads.filter((thread) => thread.kind === "message" || thread.kind === "note")
      .length,
  };
  if (JSON.stringify(routes) !== JSON.stringify(LARGEST_SPLIT)) {
    throw new Error(
      `${key} reads back ${JSON.stringify(routes)} threads, not ${JSON.stringify(LARGEST_SPLIT)}`
    );
  }
  const replies = await requests.send(() => listMyReplies({ issue: key, state: "unread" }));
  const waiting = new Set((replies.rows ?? []).map((row) => row.thread_id));
  console.log(
    `seedLargestIssue ${key}: ${threads.length} threads (${routes.comments} comment, ${routes.messages} message, ${routes.asks} asks), ${waiting.size} waiting on the reader, ${searchHits(threads, SEARCH_WORD).size} holding "${SEARCH_WORD}", ${requests.count} requests`
  );
  return { key, longNote, longThread, order, requests: requests.count, threads, waiting };
}

// =============================================================================================
// One seed per kind of thread (content section 9; plan line 90)
// =============================================================================================

/** The fifteen kinds of R37, in content section 9's order (plan line 90). */
export const KINDS = [
  "post",
  "comment on text",
  "message thread",
  "Note",
  "thread between agents",
  "open question",
  "answered question",
  "declined",
  "withdrawn",
  "retracted",
  "resolved",
  "approval request",
  "decision",
  "comment on a deleted node",
  "record begun by a quoting reply",
] as const;

export type KindCase = (typeof KINDS)[number];

/** What one kind's seed wrote, and what its record draws. */
export interface KindSeed {
  readonly key: string;
  /** The record the case opens. */
  readonly record: string;
  /** The choice whose address opens it: Agents for a thread between agents, else All. */
  readonly choice: Choice;
  /** What the frame's head's kind reads (`headKindLine`): the kind's word (`KIND_WORDS`) whole,
   *  after the card's mark of an ask's kind, and for a message to an agent "Message to" and then
   *  the agent (`MSG-1`). */
  readonly kindWord: RegExp;
  /** The head's state word, or null where the head names none (`REC-1`, `CR-1`). */
  readonly stateWord: string | null;
  /** Whether the one box is the card's answer box, as an open ask's is (`ASK-4`). */
  readonly answerBox: boolean;
  /** Whether the record stands on a closed issue, whose record draws the reply box only where
   *  the issue takes replies (`ASK-9`): at most one box, never two. */
  readonly closedIssue: boolean;
  readonly requests: number;
}

/** A spec of two sentences, each of which a comment on text can quote. */
const KIND_SPEC =
  "# Kinds\n\nThe first rule keeps the copies apart.\n\nThe second rule keeps the checks in order.\n";

/** Polls `GET /api/v1/comments/{id}` until its anchor reads orphaned. */
async function awaitOrphaned(id: string, requests: Requests): Promise<void> {
  await expect
    .poll(async () => (await requests.send(() => getComment(id))).comment.anchor?.orphaned, {
      message: `${id}'s anchor never read orphaned`,
    })
    .toBe(true);
}

/** Polls `GET /api/v1/comments/{id}` until its anchor names the block it stands on, and answers
 *  that block. */
async function awaitAnchorBlock(id: string, requests: Requests): Promise<string> {
  let block = "";
  await expect
    .poll(
      async () => {
        block = (await requests.send(() => getComment(id))).comment.anchor?.block_id ?? "";
        return block;
      },
      { message: `${id}'s anchor never named its block` }
    )
    .not.toBe("");
  return block;
}

/** Writes one kind's thread on an issue of its own (content section 9), with two replies where
 *  the kind takes replies, and answers the record its case opens. */
export async function seedKind(kind: KindCase): Promise<KindSeed> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("Kinds"));
  const issue = await requests.send(() =>
    createIssue({ force: true, project, spec: KIND_SPEC, title: `One ${kind}` })
  );
  const key = issue.key;
  const spec = issue.primary_artifact_id ?? "";
  const seed = (
    record: string,
    kindWord: string,
    stateWord: string | null,
    more: Partial<Pick<KindSeed, "answerBox" | "choice" | "closedIssue">> = {}
  ): KindSeed => ({
    answerBox: more.answerBox ?? false,
    choice: more.choice ?? "all",
    closedIssue: more.closedIssue ?? false,
    key,
    kindWord: headKindLine(kindWord),
    record,
    requests: requests.count,
    stateWord,
  });
  const question = (words: string) =>
    requests.send(() =>
      createAsk(key, { options: [{ label: "Yes" }, { label: "No" }], question: words }, as(PLANNER))
    );
  const reply = (ask: string, words: string) =>
    requests.send(() => createComment(key, { ask_id: ask, body: words }, as(PLANNER)));
  switch (kind) {
    case "post": {
      const post = await requests.send(() =>
        createComment(key, { body: "The copies start at noon." })
      );
      await requests.send(() =>
        createComment(key, { body: "Noted.", reply_to: post.id }, as(PLANNER))
      );
      return seed(post.id, KIND_WORDS.comment, null);
    }
    case "comment on text": {
      const text = await requests.send(() =>
        createComment(key, {
          anchor: { artifact: "spec", quote: "The first rule keeps the copies apart" },
          body: "Apart by key or by day?",
        })
      );
      await requests.send(() =>
        createComment(key, { body: "By key.", reply_to: text.id }, as(PLANNER))
      );
      return seed(text.id, KIND_WORDS.text, null);
    }
    case "message thread": {
      const message = await requests.send(() =>
        createMessage(key, { body: "Start the copies.", delivery: "aside", target: "role:planner" })
      );
      await requests.send(() =>
        createMessage(key, { body: "Started.", in_reply_to: message.id }, as(PLANNER))
      );
      return seed(message.id, KIND_WORDS.message, null);
    }
    case "Note": {
      const note = await requests.send(() =>
        createMessage(key, { body: "The build of the day passed." }, as(PLANNER))
      );
      await requests.send(() => createMessage(key, { body: "Thanks.", in_reply_to: note.id }));
      return seed(note.id, KIND_WORDS.note, null);
    }
    case "thread between agents": {
      const between = await requests.send(() =>
        createMessage(
          key,
          { body: "Which copy goes first?", delivery: "aside", target: `session:${PLANNER.id}` },
          as(REVIEWER)
        )
      );
      await requests.send(() =>
        createMessage(key, { body: "The ledger's.", in_reply_to: between.id }, as(PLANNER))
      );
      return seed(between.id, KIND_WORDS.message, null, { choice: "agents" });
    }
    case "open question": {
      const ask = await question("Do the copies start at noon?");
      await requests.send(() => handAskOn(ask.id, READER));
      return seed(ask.id, KIND_WORDS.question, null, { answerBox: true });
    }
    case "answered question": {
      const ask = await question("Do the checks run first?");
      await requests.send(() => answerAsk(ask.id, { expected_edited_at: null, selected: ["Yes"] }));
      await reply(ask.id, "Thank you.");
      return seed(ask.id, KIND_WORDS.question, STATE_WORDS.answered);
    }
    case "declined": {
      const ask = await question("Does the ledger move this week?");
      await requests.send(() => declineAsk(ask.id, { note: "The review decides this." }));
      return seed(ask.id, KIND_WORDS.question, STATE_WORDS.declined);
    }
    case "withdrawn": {
      const ask = await question("Does the mirror move this week?");
      await requests.send(() => patchIssue(key, { status: "done" }, as(PLANNER)));
      return seed(ask.id, KIND_WORDS.question, STATE_WORDS.withdrawn, { closedIssue: true });
    }
    case "retracted": {
      const ask = await question("Does the cache need a second copy?");
      await requests.send(() =>
        resolveAsk(
          ask.id,
          { kind: "retracted", reason: "A newer question asks this." },
          as(PLANNER)
        )
      );
      return seed(ask.id, KIND_WORDS.question, STATE_WORDS.retracted);
    }
    case "resolved": {
      const ask = await question("Is the copy on the right day?");
      await requests.send(() =>
        resolveAsk(ask.id, { kind: "resolved", reason: "The review settled it." }, as(PLANNER))
      );
      return seed(ask.id, KIND_WORDS.question, STATE_WORDS.resolved);
    }
    case "approval request": {
      const approval = withOpenedAsk(
        await requests.send(() => requestApproval(spec, { summary: "The rules." }, as(PLANNER)))
      );
      await requests.send(() =>
        answerAsk(approval.ask.id, {
          expected_edited_at: null,
          selected: ["Request changes"],
          text: "Name the order of the checks.",
        })
      );
      await reply(approval.ask.id, "I will name it.");
      return seed(approval.ask.id, KIND_WORDS.approval, CHANGES_REQUESTED);
    }
    case "decision": {
      await requests.send(() =>
        createIssueArtifact(
          key,
          {
            content: [
              "# Decision",
              "",
              ':::ask{#copy-day urgency="med" multiple="false" state="open"}',
              "Which day do the copies run?",
              "",
              "- Monday: Before the week's checks.",
              "- Friday: After the week's checks.",
              ":::",
              "",
            ].join("\n"),
            name: "decision.md",
          },
          as(PLANNER)
        )
      );
      const ask = await requests.send(() => indexedBlockAsk(key, "copy-day"));
      await requests.send(() =>
        answerAsk(ask.id, { expected_edited_at: null, selected: ["Monday"] })
      );
      return seed(ask.id, KIND_WORDS.decision, STATE_WORDS.answered);
    }
    case "comment on a deleted node": {
      const text = await requests.send(() =>
        createComment(key, {
          anchor: { artifact: "spec", quote: "The second rule keeps the checks in order" },
          body: "In which order?",
        })
      );
      await requests.send(() =>
        createComment(key, { body: "Key order.", reply_to: text.id }, as(PLANNER))
      );
      const block = await awaitAnchorBlock(text.id, requests);
      await requests.send(() =>
        editArtifact(
          spec,
          { ops: [{ block, op: "delete" }], summary: "The second rule goes" },
          as(PLANNER)
        )
      );
      await awaitOrphaned(text.id, requests);
      return seed(text.id, KIND_WORDS.text, STATE_WORDS.deleted);
    }
    case "record begun by a quoting reply": {
      const post = await requests.send(() =>
        createComment(key, { body: "The copies start at noon.\n\nThe checks start after them." })
      );
      const quoting = await requests.send(() =>
        replyToCommentBlock(
          key,
          post.id,
          "b2",
          { body: "How long after?", occurrence: 0, quote: "checks start after" },
          as(PLANNER)
        )
      );
      await requests.send(() => createComment(key, { body: "An hour.", reply_to: quoting.id }));
      return seed(quoting.id, KIND_WORDS.text, null);
    }
  }
}

// =============================================================================================
// The width rows' issue
// =============================================================================================

/** An issue of two pages of agents' notes and one note of `LONG_NOTE_BODY`, the record the width
 *  rows open: answers its key, that record and the requests it sent. */
export async function seedWidthIssue(): Promise<{ key: string; record: string; requests: number }> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("Widths"));
  const issue = await requests.send(() =>
    createIssue({ force: true, project, title: "The widths" })
  );
  const key = issue.key;
  const record = (
    await requests.send(() => createMessage(key, { body: LONG_NOTE_BODY }, as(PLANNER)))
  ).id;
  await tenAtATime(PAGE_ROWS + 4, (index) =>
    requests.send(() =>
      createMessage(
        key,
        { body: `Note ${index + 1}: the build of the day passed.` },
        as(NOTE_WRITERS[index % NOTE_WRITERS.length] ?? PLANNER)
      )
    )
  );
  return { key, record, requests: requests.count };
}

// =============================================================================================
// The agents' registry
// =============================================================================================

/** The agents the 2,000-agent row seeds: as many as production's registry lists (record 9.3). */
export const MANY_AGENTS = 2000;

/** The name of agent `index` of the registry's `count`, so the last by name is the last seeded. */
export function registryName(index: number): string {
  return `Worker ${String(index + 1).padStart(4, "0")}`;
}

/** A session id the agent routes take: a UUID, unique to `index`. */
function sessionIdOf(index: number): string {
  const hex = (index + 1).toString(16).padStart(12, "0");
  return `019b2c00-0000-7000-8000-${hex}`;
}

/** `count` live sessions in the harness's fake registry, each holding one role of its own and
 *  every delivery mode, named `registryName`. One request. */
async function seedRegistry(count: number): Promise<void> {
  const seen = Date.now() - 5_000;
  await setLiveSessions(
    Array.from(
      { length: count },
      (_unused, index): FakeSession => ({
        capabilities: ["steer", "aside", "btw"],
        dir: `/workspaces/worker-${index + 1}`,
        last_seen: seen,
        roles: [`worker${index + 1}`],
        session_id: sessionIdOf(index),
        title: registryName(index),
      })
    )
  );
}

/**
 * The 2,000-agent row's seed (plan line 106): an issue no agent wrote in, so New thread's list
 * holds the registry's agents alone, and `MANY_AGENTS` live sessions in the harness's fake
 * registry, each holding a role of its own, written in one request. Answers the issue's key and
 * the requests it sent.
 */
export async function seedManyAgents(): Promise<{
  readonly key: string;
  readonly requests: number;
}> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("Agents"));
  const issue = await requests.send(() =>
    createIssue({ force: true, project, title: "New thread among the registry's agents" })
  );
  await requests.send(() => seedRegistry(MANY_AGENTS));
  return { key: issue.key, requests: requests.count };
}

/** The sessions New thread's rows choose among: one holding a role, two holding none, and one
 *  that advertises no delivery mode (`NEW-16`). */
export const CHOOSER_AGENTS = {
  architect: { id: "019b2c01-0000-7000-8000-000000000001", name: "Architect (threads design)" },
  builder: { id: "019b2c01-0000-7000-8000-000000000002", name: "Builder session (threads design)" },
  checker: { id: "019b2c01-0000-7000-8000-000000000003", name: "Checker session (threads design)" },
  quiet: { id: "019b2c01-0000-7000-8000-000000000004", name: "Quiet session (threads design)" },
} as const;

/** The session that writes the largest issue's first note where `seedLargestIssue` is asked for
 *  `chooserAuthor`: `CHOOSER_AGENTS.checker`, so the issue's own agent is one the chooser lists. */
const CHOOSER_AUTHOR = agent(CHOOSER_AGENTS.checker.id, CHOOSER_AGENTS.checker.name);

/** Lists `CHOOSER_AGENTS` live in the fake registry, each last seen `seenAgo` ms ago by its key
 *  (5 s where it names none): a second call with other ages hands the registry's next read new
 *  `last_seen` times. One request. */
export async function seedChooserAgents(
  seenAgo: Partial<Readonly<Record<keyof typeof CHOOSER_AGENTS, number>>> = {}
): Promise<void> {
  const now = Date.now();
  const session = (name: keyof typeof CHOOSER_AGENTS, more: Partial<FakeSession>): FakeSession => ({
    capabilities: ["steer", "aside", "btw"],
    dir: "/workspaces/threads-design",
    last_seen: now - (seenAgo[name] ?? 5_000),
    session_id: CHOOSER_AGENTS[name].id,
    title: CHOOSER_AGENTS[name].name,
    ...more,
  });
  await setLiveSessions([
    session("architect", { roles: ["architect"] }),
    session("builder", {}),
    session("checker", {}),
    session("quiet", { capabilities: [] }),
  ]);
}

/** Reads one message back by its id (`GET /api/v1/messages/{id}`). */
export function readMessage(id: string): Promise<Result<"/api/v1/messages/{id}", "get">> {
  return readAs<Result<"/api/v1/messages/{id}", "get">>(
    routeUrl("/api/v1/messages/{id}", { id }, {})
  );
}

/** The sessions `GET /api/v1/agents` lists, by id, in its order. */
export async function listedSessions(): Promise<string[]> {
  return (await readAs<Agent[]>("/api/v1/agents")).map((listed) => listed.session_id);
}

/** How many live agents of another project c-picker's seed lists (Verification v12, c-picker). */
export const PICKER_OTHERS = 120;

/** The issue's two sessions in c-picker's seed: its live session, and the stopped session the
 *  issue's role holders name for its reviewer. The other project's agents take ids of their own
 *  (`seedPickerAgents`). */
const PICKER_SESSIONS = {
  live: "019b2c02-0000-7000-8000-000000000001",
  vacant: "019b2c02-0000-7000-8000-000000000002",
} as const;

/** One agent of c-picker's seed: its session, the name the chooser draws for it, and the address
 *  its option carries: its role where it holds one (`role:<token>`), else its session. */
export interface PickerAgent {
  readonly id: string;
  readonly name: string;
  readonly target: string;
}

/** c-picker's seed (`seedPickerAgents`). */
export interface PickerAgents {
  /** The issue New thread opens on. */
  readonly key: string;
  /** The live session that took part in the issue (it wrote a note on it), holding no role. */
  readonly live: PickerAgent;
  /** The issue's Legion role, its reviewer, that no live session holds, drawn by the stopped
   *  session its role holders name for it; the box names it by its role token, `token`. */
  readonly vacant: PickerAgent & { readonly token: string };
  /** The 120 live agents of another project, each holding the role of an issue of that project,
   *  whose names sort before the issue's agents', in the order of their names. */
  readonly others: readonly PickerAgent[];
  /** A live agent of that project that only the second listing names (`relistPickerAgents`),
   *  whose name sorts before every other agent's. */
  readonly newcomer: PickerAgent;
  /** The requests the seed sent through the harness's routes. */
  readonly requests: number;
}

/** Lists c-picker's live sessions in the fake registry, each with every delivery mode: the
 *  issue's live session and the other project's agents. The first listing has the issue's session
 *  seen last of all and the other project's agents seen newest first in the order of their names.
 *  The second (`again`) gives each session a new `last_seen`, the other project's agents seen in
 *  the reverse order and the issue's session newest of all, and adds the newcomer: a list ordered
 *  by `last_seen` moves every row on that read. One request. */
async function listPickerAgents(
  seed: Omit<PickerAgents, "requests">,
  again: boolean
): Promise<void> {
  const now = Date.now();
  const count = seed.others.length;
  const session = (one: PickerAgent, seenAgo: number): FakeSession => ({
    capabilities: ["steer", "aside", "btw"],
    dir: "/workspaces/picker",
    last_seen: now - seenAgo,
    roles: one.target.startsWith("role:") ? [one.target.slice("role:".length)] : [],
    session_id: one.id,
    title: one.name,
  });
  await setLiveSessions([
    session(seed.live, again ? 500 : (count + 80) * 1_000),
    ...seed.others.map((one, index) => session(one, (again ? count - index : index + 1) * 1_000)),
    ...(again ? [session(seed.newcomer, 1_000)] : []),
  ]);
}

/** Waits until Dispatch lists exactly `agents`: its copy of the listener's sessions is up to 5 s
 *  old (`listAgents`), and a page that reads it sooner reads the listing before. */
async function untilListed(agents: readonly PickerAgent[], what: string): Promise<void> {
  const wanted = agents.map((one) => one.id).sort();
  await expect
    .poll(async () => (await listedSessions()).sort(), { message: `Dispatch lists ${what}` })
    .toEqual(wanted);
}

/**
 * The seed of c-picker's rows (plan v26, "The rows of c-picker"; Verification v12, c-picker),
 * written through the harness's routes. It writes an issue of a project of its own, and a live
 * agent session that took part in the issue: it wrote a note on it. It gives the issue a Legion
 * role that no live session holds, its reviewer: the issue's role holders name a stopped session
 * for it, as the Legion daemon publishes them (`putIssueRoleHolders`). That session wrote a
 * comment while it held the role, so Dispatch names it by the title that write stamped
 * (`asLegionSession`). It lists 120 live agents of another project in the harness's fake
 * registry, each holding the role of an issue of that project, whose names ("Legion implementer ·
 * …") sort before the issue's ("Legion reviewer · …", "Writer of the issue …"). Each role token
 * is the one Dispatch derives from its issue's key (`issueRoleToken`). Answers their ids, names
 * and addresses once Dispatch lists the live sessions.
 */
export async function seedPickerAgents(): Promise<PickerAgents> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("The issue's agents"));
  const other = await requests.send(() => freshProject("Another project"));
  const issue = await requests.send(() =>
    createIssue({ force: true, project, title: "New thread chooses among the issue's agents" })
  );
  const token = issueRoleToken(issue.key, "reviewer");
  const reviewer = asLegionSession(PICKER_SESSIONS.vacant, "reviewer", issue.key);
  const ofOther = (ordinal: number, role: "architect" | "implementer"): PickerAgent => {
    const otherIssue = `${other}-${String(ordinal).padStart(3, "0")}`;
    return {
      id: `019b2c03-0000-7000-8000-${ordinal.toString(16).padStart(12, "0")}`,
      name: `Legion ${role} · ${otherIssue}`,
      target: `role:${issueRoleToken(otherIssue, role)}`,
    };
  };
  const seed = {
    key: issue.key,
    live: {
      id: PICKER_SESSIONS.live,
      name: "Writer of the issue (picker rows)",
      target: `session:${PICKER_SESSIONS.live}`,
    },
    newcomer: ofOther(PICKER_OTHERS + 1, "architect"),
    others: Array.from({ length: PICKER_OTHERS }, (_unused, index) =>
      ofOther(index + 1, "implementer")
    ).sort((one, two) => one.name.localeCompare(two.name)),
    vacant: {
      id: reviewer.actor.id,
      name: reviewer.actor.origin.session_title,
      target: `role:${token}`,
      token,
    },
  };
  await requests.send(() => listPickerAgents(seed, false));
  await requests.send(() =>
    putIssueRoleHolders(issue.key, [{ role: "reviewer", session: reviewer.actor.id }])
  );
  await requests.send(() =>
    createComment(issue.key, { body: "The review of the build is done." }, reviewer)
  );
  await requests.send(() =>
    createMessage(
      issue.key,
      { body: "The build of the day passed." },
      as(agent(seed.live.id, seed.live.name))
    )
  );
  await untilListed([seed.live, ...seed.others], "the issue's live session and the other agents");
  return { ...seed, requests: requests.count };
}

/** Lists c-picker's sessions again, each with a new `last_seen` and the newcomer among them
 *  (`listPickerAgents`), and answers once Dispatch lists them, so the page's next read of the
 *  registry answers with them. */
export async function relistPickerAgents(seed: PickerAgents): Promise<void> {
  await listPickerAgents(seed, true);
  await untilListed([seed.live, ...seed.others, seed.newcomer], "the newcomer among the agents");
}

// =============================================================================================
// The views of the layouts (layouts v1 section 2; `design-ref/gen/views.json`)
// =============================================================================================

/** A PNG of `width` by `height` pixels, blank: a picture of a screenshot's size. */
function pngOf(width: number, height: number): Uint8Array<ArrayBuffer> {
  const table = Array.from({ length: 256 }, (_unused, index) => {
    let value = index;
    for (let bit = 0; bit < 8; bit += 1)
      value = value & 1 ? 0xed_b8_83_20 ^ (value >>> 1) : value >>> 1;
    return value >>> 0;
  });
  const crc = (bytes: Uint8Array): number => {
    let value = 0xff_ff_ff_ff;
    for (const byte of bytes) value = (table[(value ^ byte) & 0xff] ?? 0) ^ (value >>> 8);
    return (value ^ 0xff_ff_ff_ff) >>> 0;
  };
  const chunk = (name: string, body: Uint8Array): Buffer => {
    const typed = Buffer.concat([Buffer.from(name, "ascii"), Buffer.from(body)]);
    const length = Buffer.alloc(4);
    length.writeUInt32BE(body.length);
    const check = Buffer.alloc(4);
    check.writeUInt32BE(crc(typed));
    return Buffer.concat([length, typed, check]);
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header[8] = 8;
  header[9] = 0;
  return new Uint8Array(
    Buffer.concat([
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
      chunk("IHDR", header),
      chunk("IDAT", deflateSync(Buffer.alloc(height * (width + 1)))),
      chunk("IEND", Buffer.alloc(0)),
    ])
  );
}

/** The pictures the views' records hold, at INFRA-1098's sizes (counts C14): a screenshot and two
 *  strips. */
export const VIEW_PICTURES = [
  { height: 640, name: "screenshot.png", width: 936 },
  { height: 820, name: "strip-a.png", width: 378 },
  { height: 820, name: "strip-b.png", width: 374 },
] as const;

/** The words of the long quote's sentence: more than six lines at every width (`REC-5`). */
const LONG_QUOTE = Array.from(
  { length: 30 },
  (_unused, index) => `clause ${index + 1} of the copy rule holds the ledger and its mirror in step`
).join(" and ");

/** A first line of 3,542 characters, as INFRA-202's longest (`ROW-6`). */
const LONGEST_FIRST_LINE = `${"The first line runs on past every width a row can hold, word after word ".repeat(49)}and ends here.`;

/** What `seedViews` wrote: the issues and the records each view opens. */
export interface ViewsSeed {
  /** The issue most views draw, shaped as INFRA-1196's and LINUX-1225's lists. */
  readonly key: string;
  /** An issue with no thread (`empty`). */
  readonly emptyKey: string;
  /** An issue whose threads are between agents (`agents-203`). */
  readonly agentsKey: string;
  readonly agentsThread: string;
  /** An issue of two agents' notes, which the reader wrote in neither of (`note-4127`). */
  readonly notesKey: string;
  readonly note: string;
  /** A closed issue whose approval request was withdrawn (`withdrawn-1028`). */
  readonly closedKey: string;
  readonly withdrawn: string;
  /** The records of `key` the views open, by name. */
  readonly records: Readonly<Record<ViewRecord, string>>;
  readonly requests: number;
}

/** The records of the views' issue. */
export type ViewRecord =
  | "answeredPicture"
  | "approvalPictures"
  | "askPictures"
  | "changesApproval"
  | "declined"
  | "decision"
  | "foldedPost"
  | "gone"
  | "longFirstLine"
  | "longQuote"
  | "openApproval"
  | "openAsk"
  | "picturePost"
  | "resolvedText"
  | "retracted"
  | "searchHit"
  | "standup"
  | "statusPost"
  | "textThread";

/** The spec of the views' issue: the sentences its comments on text quote. */
const VIEWS_SPEC = [
  "# The views",
  "",
  "The copy rule keeps the ledger apart from its mirror.",
  "",
  `The long rule says that ${LONG_QUOTE}.`,
  "",
  "The resolved rule keeps one copy a day.",
  "",
  "The second resolved rule keeps the checks in order.",
  "",
  "The third resolved rule keeps the mirror quiet at night.",
  "",
  "The rule that goes keeps the old copies.",
  "",
].join("\n");

/**
 * The issues the views of the layouts draw (layouts v1 section 2), at the shapes their records
 * name, with fewer replies where the count changes nothing the audit reads: a fold folds alike
 * past two replies. The views' issue holds more than two pages in All, every kind of record a
 * record view opens, more than 20 rows of Waiting on me (three of them asks), an open ask waiting on the
 * reader, resolved comments on text near the top, threads that hold `SEARCH_WORD` and threads the
 * other person wrote in. Its first thread is the status post, so a record the views open by its
 * address with no page of it read reads it by its own route (`record-loading`).
 */
export async function seedViews(): Promise<ViewsSeed> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("The views"));
  const issue = await requests.send(() =>
    createIssue({ force: true, project, spec: VIEWS_SPEC, title: "The views of the layouts" })
  );
  const key = issue.key;
  const spec = issue.primary_artifact_id ?? "";
  const pictures: string[] = [];
  for (const picture of VIEW_PICTURES) {
    const uploaded = await requests.send(() =>
      uploadIssueFile(key, {
        bytes: pngOf(picture.width, picture.height),
        contentType: "image/png",
        name: picture.name,
      })
    );
    pictures.push(`![${picture.name}](dispatch://${key}/artifact/${uploaded.artifact.slug}@v1)`);
  }
  const [screenshot = "", stripA = "", stripB = ""] = pictures;
  const run = (count: number) =>
    Array.from({ length: count }, (_unused, index) => [screenshot, stripA, stripB][index % 3]).join(
      "\n"
    );
  const replies = async (
    count: number,
    write: (index: number) => Promise<unknown>
  ): Promise<void> => {
    for (let index = 0; index < count; index += 1) await requests.send(() => write(index));
  };
  const comment = (
    body: string,
    more: { reply_to?: string; ask_id?: string } = {},
    who: Parameters<typeof createComment>[2] = {}
  ) => requests.send(() => createComment(key, { body, ...more }, who));
  const askOf = (words: string, more: { urgency?: string } = {}) =>
    requests.send(() =>
      createAsk(
        key,
        { options: [{ label: "Yes" }, { label: "No" }], question: words, ...more },
        as(PLANNER)
      )
    );

  // The status post, the first thread, with replies under the entries they answer.
  const statusPost = await comment("Status: the copies ran, and the checks are next.");
  const statusReply = await comment("Which checks?", { reply_to: statusPost.id }, as(PLANNER));
  await comment("The ledger's.", { reply_to: statusReply.id });
  await comment("Then the mirror's.", { reply_to: statusPost.id }, as(REVIEWER));

  // Fillers, agents' notes, enough for three pages of All, and among them the note whose first
  // line is the longest, after twelve of them: about 48 threads are written after it, so it
  // stands on the list's third page (`first-line-202`).
  const filler = (index: number) =>
    requests.send(() =>
      createMessage(
        key,
        { body: `Note ${index + 1}: the build of the day passed.` },
        as(NOTE_WRITERS[index % NOTE_WRITERS.length] ?? PLANNER)
      )
    );
  await tenAtATime(12, filler);
  const longFirstLine = await requests.send(() =>
    createMessage(key, { body: LONGEST_FIRST_LINE }, as(PLANNER))
  );
  await tenAtATime(12, (index) => filler(index + 12));

  // The standup: a note with replies of many agents and the other person.
  const standup = await requests.send(() =>
    createMessage(key, { body: "Standup of the day." }, as(PLANNER))
  );
  await replies(8, (index) =>
    createMessage(
      key,
      { body: `Standup line ${index + 1}: the build is green.`, in_reply_to: standup.id },
      index === 5 ? by(OTHER) : as(NOTE_WRITERS[index % NOTE_WRITERS.length] ?? PLANNER)
    )
  );

  // Comments on text: one with replies, one with the long quote, one on the rule that goes.
  const anchoredText = await requests.send(() =>
    createComment(key, {
      anchor: { artifact: "spec", quote: "The copy rule keeps the ledger apart from its mirror" },
      body: "Apart by key or by day?",
    })
  );
  await replies(8, (index) =>
    createComment(
      key,
      { body: `Reply ${index + 1} on the copy rule.`, reply_to: anchoredText.id },
      index % 2 === 0 ? as(PLANNER) : by(OTHER)
    )
  );
  const longQuote = await requests.send(() =>
    createComment(
      key,
      {
        anchor: { artifact: "spec", quote: `The long rule says that ${LONG_QUOTE}` },
        body: "This rule is long.",
      },
      as(PLANNER)
    )
  );
  const gone = await requests.send(() =>
    createComment(key, {
      anchor: { artifact: "spec", quote: "The rule that goes keeps the old copies" },
      body: "Do we keep them?",
    })
  );
  await replies(3, (index) =>
    createComment(
      key,
      { body: `Reply ${index + 1} on the old copies.`, reply_to: gone.id },
      as(PLANNER)
    )
  );
  const block = await awaitAnchorBlock(gone.id, requests);
  await requests.send(() =>
    editArtifact(spec, { ops: [{ block, op: "delete" }], summary: "The rule goes" }, as(PLANNER))
  );
  await awaitOrphaned(gone.id, requests);

  // The asks.
  const declined = await askOf("Does the ledger move this week?");
  await requests.send(() => declineAsk(declined.id, { note: "The review decides this." }));
  await replies(4, (index) =>
    createComment(
      key,
      { ask_id: declined.id, body: `Reply ${index + 1} after the decline.` },
      as(PLANNER)
    )
  );
  const retracted = await askOf("Does the cache need a second copy?");
  await replies(4, (index) =>
    createComment(
      key,
      { ask_id: retracted.id, body: `Reply ${index + 1} on the copy.` },
      as(PLANNER)
    )
  );
  await requests.send(() =>
    resolveAsk(
      retracted.id,
      { kind: "retracted", reason: "A newer question asks this." },
      as(PLANNER)
    )
  );
  await requests.send(() =>
    createIssueArtifact(
      key,
      {
        content: [
          "# Decision",
          "",
          ':::ask{#copy-day urgency="med" multiple="false" state="open"}',
          "Which day do the copies run?",
          "",
          "- Monday: Before the week's checks.",
          "- Friday: After the week's checks.",
          ":::",
          "",
        ].join("\n"),
        name: "decision.md",
      },
      as(PLANNER)
    )
  );
  const decision = await requests.send(() => indexedBlockAsk(key, "copy-day"));
  await requests.send(() =>
    resolveAsk(
      decision.id,
      { kind: "resolved", reason: "Monday, as the review said." },
      as(PLANNER)
    )
  );
  const changesApproval = withOpenedAsk(
    await requests.send(() => requestApproval(spec, { summary: "The rules." }, as(PLANNER)))
  );
  await requests.send(() =>
    answerAsk(changesApproval.ask.id, {
      expected_edited_at: null,
      selected: ["Request changes"],
      text: "Name the order.",
    })
  );
  await replies(4, (index) =>
    createComment(
      key,
      { ask_id: changesApproval.ask.id, body: `Reply ${index + 1} on the request.` },
      as(PLANNER)
    )
  );
  await requests.send(() =>
    editArtifact(
      spec,
      { ops: [{ after: "end", markdown: "The order is the key's.", op: "insert" }], summary: "v2" },
      as(PLANNER)
    )
  );
  const approvalPictures = withOpenedAsk(
    await requests.send(() =>
      requestApproval(spec, { summary: "The rules, with the order." }, as(PLANNER))
    )
  );
  await comment(
    `Reply 1 holds four pictures.\n\n${run(4)}`,
    { ask_id: approvalPictures.ask.id },
    as(PLANNER)
  );
  await comment(
    `Reply 2 holds twelve pictures.\n\n${run(12)}`,
    { ask_id: approvalPictures.ask.id },
    as(PLANNER)
  );
  const askPictures = await requests.send(() =>
    createAsk(key, { question: `Which of these pictures is the store?\n\n${run(6)}` }, as(PLANNER))
  );
  await requests.send(() =>
    answerAsk(askPictures.id, { expected_edited_at: null, selected: [], text: "The second." })
  );
  const answeredPicture = await askOf("Which screen shows the store?");
  await requests.send(() =>
    answerAsk(answeredPicture.id, {
      expected_edited_at: null,
      selected: [],
      text: `This one.\n\n${screenshot}`,
    })
  );
  await replies(4, (index) =>
    createComment(
      key,
      { ask_id: answeredPicture.id, body: `Reply ${index + 1} on the screen.` },
      as(PLANNER)
    )
  );

  // Posts: one folded, one with pictures in its earlier replies.
  const foldedPost = await comment("The copies take an hour.");
  await replies(8, (index) =>
    createComment(
      key,
      {
        body: `Reply ${index + 1}: ${index === 7 ? SEARCHED : "the hour holds."}`,
        reply_to: foldedPost.id,
      },
      index % 2 === 0 ? as(PLANNER) : by(OTHER)
    )
  );
  const picturePost = await comment("Screens of the store.", {}, by(OTHER));
  await replies(8, (index) =>
    createComment(
      key,
      {
        body: index < 6 ? `Screen ${index + 1}.\n\n${screenshot}` : `Reply ${index + 1}.`,
        reply_to: picturePost.id,
      },
      as(PLANNER)
    )
  );

  // Waiting on me: 21 rows, each a post of the reader's with the planner's reply after.
  await tenAtATime(18, (index) =>
    requests.send(() => createComment(key, { body: `Post ${index + 1} of the reader's.` }))
  ).then((posts) =>
    tenAtATime(posts.length, (index) =>
      requests.send(() =>
        createComment(
          key,
          {
            body: `Reply to post ${index + 1}.${index < 2 ? ` ${SEARCHED}` : ""}`,
            reply_to: posts[index]?.id ?? "",
          },
          as(PLANNER)
        )
      )
    )
  );
  const searchHit = await requests.send(() =>
    createMessage(key, { body: `The store moves tonight. ${SEARCHED}` }, as(PLANNER))
  );

  // Resolved comments on text, near the top, and the open asks.
  const resolvedText = await requests.send(() =>
    createComment(key, {
      anchor: { artifact: "spec", quote: "The resolved rule keeps one copy a day" },
      body: "One a day?",
    })
  );
  await replies(8, (index) =>
    createComment(
      key,
      { body: `Reply ${index + 1} on the copy a day.`, reply_to: resolvedText.id },
      as(PLANNER)
    )
  );
  await requests.send(() => resolveComment(resolvedText.id));
  for (const quote of [
    "The second resolved rule keeps the checks in order",
    "The third resolved rule keeps the mirror quiet at night",
  ]) {
    const resolved = await requests.send(() =>
      createComment(key, { anchor: { artifact: "spec", quote }, body: "Settled?" }, as(PLANNER))
    );
    await requests.send(() => resolveComment(resolved.id));
  }
  await requests.send(() =>
    editArtifact(
      spec,
      { ops: [{ after: "end", markdown: "The checks run at noon.", op: "insert" }], summary: "v3" },
      as(PLANNER)
    )
  );
  const openApproval = withOpenedAsk(
    await requests.send(() =>
      requestApproval(spec, { summary: "The rules, a third time." }, as(PLANNER))
    )
  );
  await requests.send(() => handAskOn(openApproval.ask.id, READER));
  const openAsk = await askOf("Do the copies start at noon?", { urgency: "med" });
  await replies(6, (index) =>
    createComment(
      key,
      { ask_id: openAsk.id, body: `Reply ${index + 1} on the noon start.` },
      index % 2 === 0 ? {} : as(PLANNER)
    )
  );
  await requests.send(() => handAskOn(openAsk.id, READER));

  // The other issues.
  const emptyKey = (
    await requests.send(() =>
      createIssue({ force: true, project, title: "An issue with no thread" })
    )
  ).key;
  const agentsKey = (
    await requests.send(() => createIssue({ force: true, project, title: "The agents' threads" }))
  ).key;
  const agentsThread = await requests.send(() =>
    createMessage(
      agentsKey,
      { body: "Which copy goes first?", delivery: "aside", target: `session:${PLANNER.id}` },
      as(REVIEWER)
    )
  );
  await requests.send(() =>
    createMessage(agentsKey, { body: "The ledger's.", in_reply_to: agentsThread.id }, as(PLANNER))
  );
  const notesKey = (
    await requests.send(() => createIssue({ force: true, project, title: "Two notes" }))
  ).key;
  const note = await requests.send(() =>
    createMessage(notesKey, { body: "The build of the day passed." }, as(PLANNER))
  );
  await requests.send(() =>
    createMessage(notesKey, { body: "The checks passed too." }, as(REVIEWER))
  );
  const closedIssue = await requests.send(() =>
    createIssue({
      force: true,
      project,
      spec: "# Closed\n\nThe copies are done.\n",
      title: "A closed issue",
    })
  );
  const withdrawn = withOpenedAsk(
    await requests.send(() =>
      requestApproval(
        closedIssue.primary_artifact_id ?? "",
        { summary: "The last copies." },
        as(PLANNER)
      )
    )
  );
  await requests.send(() => patchIssue(closedIssue.key, { status: "done" }, as(PLANNER)));
  await requests.send(() => seedChooserAgents());

  return {
    agentsKey,
    agentsThread: agentsThread.id,
    closedKey: closedIssue.key,
    emptyKey,
    key,
    note: note.id,
    notesKey,
    records: {
      answeredPicture: answeredPicture.id,
      approvalPictures: approvalPictures.ask.id,
      askPictures: askPictures.id,
      changesApproval: changesApproval.ask.id,
      declined: declined.id,
      decision: decision.id,
      foldedPost: foldedPost.id,
      gone: gone.id,
      longFirstLine: longFirstLine.id,
      longQuote: longQuote.id,
      openApproval: openApproval.ask.id,
      openAsk: openAsk.id,
      picturePost: picturePost.id,
      resolvedText: resolvedText.id,
      retracted: retracted.id,
      searchHit: searchHit.id,
      standup: standup.id,
      statusPost: statusPost.id,
      textThread: anchoredText.id,
    },
    requests: requests.count,
    withdrawn: withdrawn.ask.id,
  };
}

/** The lines a view's state draws, in the content's words (sections 11 and 13). */
export const STATE_LINES = {
  agentsFailed: "Could not load the agents. The list tries again every 15 seconds.",
  agentsLoading: "Loading agents…",
  emptyAgents: "No thread of this issue is between agents alone.",
  emptyAll: "This issue has no threads yet.",
  emptyMine: "No thread of this issue holds anything you wrote.",
  emptyWaiting: "No thread waits on you.",
  listFailed: "Could not load the threads.",
  listLoading: "Loading threads…",
  loginFailed: "Could not read who you are.",
  marksFailed: "Could not read which replies are new.",
  messageRefused: "Could not send the message.",
  noDelivery:
    "This agent advertises no delivery mode, so a message sent to it records a failed attempt.",
  olderBuild:
    "The server that answered cannot list threads yet, because a new release is in progress.",
  onTheIssue: "On the issue",
  recordFailed: "Could not load the thread.",
  recordLoading: "Loading the thread…",
  recordMissing: "This issue holds no thread at this address.",
  repliesFailed: "Could not read the threads with new replies to you.",
  replyRefused: "Could not post your reply.",
  searchFailed: "Could not search the threads.",
  sending: "Sending…",
} as const;

/** New thread's chooser's line where nothing matches its search (`NEW-14`). */
export function noAgentMatch(words: string): string {
  return `No agent's name holds ${words}.`;
}

/** Dispatch's verdict on a write it refuses, as a row forces one (content `BOX-12`, `NEW-19`,
 *  `ST-12`): a 400, which the page's write store takes as the refusal it is, so the box draws its
 *  refusal with Retry. A 500 is no refusal but an outage: the store sends the write again under
 *  its key until Dispatch decides it (`web/src/features/writes/keyed-write.ts`,
 *  `writeUnderKey`), so a send a row failed once lands on the attempt after, and one it fails
 *  every time says "Sending…" for as long as the row fails it. */
export const REFUSED_WRITE = {
  json: { code: "INVALID_INPUT", error: "refused by the row" },
  status: 400,
} as const;

/** What a fault makes of the requests it catches: held unanswered, failed with a 500 (an outage,
 *  as a read that could not be made: `ST-7` and the other failed lines), refused with Dispatch's
 *  verdict (`REFUSED_WRITE`), or answered with a bare list, as a build from before the thread
 *  pages answers (`ST-8`). */
export type FaultAnswer = "bare" | "fail" | "hold" | "refuse";

/** One fault a view or a row forces its state with, through the page's own routes. */
export interface Fault {
  /** The requests it catches: their path, and their method (GET where none is named). */
  readonly path: RegExp;
  readonly method?: string;
  /** A further test of the URL, such as a search's `q`. */
  readonly when?: (url: URL) => boolean;
  /** How many matching requests pass before it catches them. */
  readonly after?: number;
  readonly answer: FaultAnswer;
}

/** The three pages of the list (`order=activity` on the comments, messages and asks routes). */
export const PAGE_READS: Omit<Fault, "answer"> = {
  path: /^\/api\/v1\/issues\/[^/]+\/(comments|messages|asks)$/,
  when: (url) => url.searchParams.get("order") === "activity",
};

/** The reads of one thread by its id, which a record opened by its address sends. */
export const RECORD_READS =
  /^\/api\/v1\/(comments|messages|asks)\/[^/]+$|^\/api\/v1\/issues\/[^/]+\/messages\/[^/]+$/;

/** Installs `faults` on `page`'s routes, before the load they act on. */
export async function installFaults(page: Page, faults: readonly Fault[]): Promise<void> {
  for (const fault of faults) {
    let passed = 0;
    await page.route(
      (url) => fault.path.test(url.pathname) && (fault.when?.(url) ?? true),
      async (route) => {
        if (route.request().method() !== (fault.method ?? "GET")) return route.fallback();
        if (passed < (fault.after ?? 0)) {
          passed += 1;
          return route.fallback();
        }
        if (fault.answer === "fail") {
          return route.fulfill({
            json: { code: "INTERNAL", error: "failed by the row" },
            status: 500,
          });
        }
        if (fault.answer === "refuse") return route.fulfill(REFUSED_WRITE);
        if (fault.answer === "bare") return route.fulfill({ json: [], status: 200 });
        // Held: the request stays unanswered until the view's case ends and its routes go.
        return new Promise<void>(() => {});
      }
    );
  }
}

/** Fails the shared login read after the shell has loaded. Threads reuses that read rather
 * than sending a second one at mount, so focus past its freshness starts the failed read. */
export async function failLoginRead(page: Page, key: string): Promise<Locator> {
  await installFaults(page, [{ after: 1, answer: "fail", path: /^\/auth\/whoami$/ }]);
  await page.goto(`/issues/${key}`);
  await pressThreads(page);
  await expect(threadsList(page)).toBeVisible();
  await focusAfterStaleness(page);
  return threadsList(page).getByText(STATE_LINES.loginFailed);
}

/** One view of the layouts, as a case of the audit row reads it. */
export interface ThreadsView {
  /** Its name in the layouts (`design-ref/gen/views.json`). */
  readonly name: string;
  /** Drawn in the dark theme. */
  readonly dark?: boolean;
  /** Brings `page` to the view at `width` from `seed`, and answers what shows once it is drawn. */
  readonly show: (page: Page, seed: ViewsSeed, width: number) => Promise<Locator>;
  /** Puts back a preference the view set, so the next view opens as its own address says. */
  readonly undo?: (page: Page) => Promise<void>;
}

/** Opens the list of `key` under `query` and answers it. */
async function listView(page: Page, key: string, query: AddressQuery): Promise<Locator> {
  await gotoThreads(page, threadsPath(key, undefined, query));
  return threadsList(page);
}

/** Opens the record `id` of `key` and answers it, once drawn. */
async function recordView(
  page: Page,
  key: string,
  id: string,
  query: AddressQuery = { choice: "all" }
): Promise<Locator> {
  await gotoThreads(page, threadsPath(key, id, query));
  await expect(openedRecord(page), `the record ${id} opens`).toBeVisible();
  return openedRecord(page);
}

/** Opens New thread from the list of `key`. */
async function openNewThread(page: Page, key: string): Promise<void> {
  await listView(page, key, { choice: "all" });
  await newThreadButton(page).click();
  await expect(newThreadPanel(page), "New thread opens").toBeVisible();
}

/** Picks `name` in New thread's chooser: its list opens with New thread (`NEW-5`), else a press
 *  of the trigger opens it. */
export async function chooseAgent(page: Page, name: string): Promise<void> {
  const shown = await settledState("New thread's chooser", [
    ["open", chooserList(page)],
    ["shut", chooserTrigger(page)],
  ]);
  if (shown === "shut") await chooserTrigger(page).click();
  await chooserOption(page, name).click();
  await expect(chooserList(page), "the chooser's list shuts on a pick").toHaveCount(0);
}

/** Shuts New thread's chooser list where it stands open, as it does when New thread opens. */
export async function shutChooser(page: Page): Promise<void> {
  const shown = await settledState("New thread's chooser", [
    ["open", chooserList(page)],
    ["shut", chooserTrigger(page)],
  ]);
  if (shown === "shut") return;
  await page.keyboard.press("Escape");
  await expect(chooserList(page), "Escape shuts the chooser's list").toHaveCount(0);
}

/** Writes `words` in New thread's box. */
export async function writeMessage(page: Page, words: string, box = MESSAGE): Promise<void> {
  await newThreadPanel(page).getByRole("textbox", { exact: true, name: box }).fill(words);
}

/** Turns New thread to a post (`NEW-3`). */
export async function postMode(page: Page): Promise<void> {
  const panel = newThreadPanel(page);
  await panel
    .getByRole("radio", { exact: true, name: POST_MODE })
    .or(panel.getByRole("button", { exact: true, name: POST_MODE }))
    .click();
}

/** The words the views type, the owner's kind of message. */
const TYPED = "Start the copies after the checks.";

/** A view's New thread with the architect chosen and words typed (`new-chosen`). */
async function chosenNewThread(page: Page, seed: ViewsSeed): Promise<Locator> {
  await openNewThread(page, seed.key);
  await chooseAgent(page, CHOOSER_AGENTS.architect.name);
  await writeMessage(page, TYPED);
  return newThreadPanel(page).getByText(toAgent(CHOOSER_AGENTS.architect.name));
}

/** Opens the list and presses Next `times` times. */
async function nextPages(
  page: Page,
  key: string,
  times: number,
  query: AddressQuery
): Promise<void> {
  await listView(page, key, query);
  await pagerCount(page);
  for (let press = 0; press < times; press += 1) {
    await threadsPager(page).getByRole("button", { exact: true, name: NEXT_PAGE }).click();
    await expect(
      threadsPager(page).getByText(PAGER_COUNT),
      `page ${press + 2} of the list`
    ).toHaveText(new RegExp(`^Threads ${(press + 1) * PAGE_ROWS + 1}–`));
  }
}

/** Turns the record's thread order over with its own control. */
async function turnOrder(page: Page): Promise<void> {
  await threadOrderControl(page).click();
}

/** Every kind of Filter's Kind but Note (`filter-1225`). */
const NOT_NOTES = "question,approval,decision,comment,text,message";

/** The views of the layouts, in their order (layouts v1 section 2; 73 views). */
export const THREADS_VIEWS: readonly ThreadsView[] = [
  {
    name: "standup",
    show: (page, seed) => recordView(page, seed.key, seed.records.standup),
  },
  {
    name: "standup-newest",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.standup);
      await turnOrder(page);
      return threadOrderControl(page).and(
        page.getByRole("button", { name: `Thread order: ${SORT_ORDER.newest}` })
      );
    },
    undo: turnOrder,
  },
  {
    dark: true,
    name: "standup-dark",
    show: (page, seed) => recordView(page, seed.key, seed.records.standup),
  },
  {
    name: "text-245",
    show: (page, seed) => recordView(page, seed.key, seed.records.textThread),
  },
  {
    name: "quote-3582",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.longQuote);
      return openedRecord(page).getByRole("button", { exact: true, name: "Show the whole quote" });
    },
  },
  {
    name: "pictures-1098",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.approvalPictures);
      const reply = openedRecord(page).getByText("Reply 1 holds four pictures.");
      await reply.scrollIntoViewIfNeeded();
      return reply;
    },
  },
  {
    name: "pictures-1098-run12",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.approvalPictures);
      const reply = openedRecord(page).getByText("Reply 2 holds twelve pictures.");
      await reply.scrollIntoViewIfNeeded();
      return reply;
    },
  },
  {
    name: "pictures-1196",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.picturePost);
      await openedRecord(page)
        .getByRole("button", { name: /^Show \d+ earlier repl/ })
        .click();
      return openedRecord(page).getByText("Screen 1.");
    },
  },
  {
    name: "ask-images-1196",
    show: (page, seed) => recordView(page, seed.key, seed.records.askPictures),
  },
  {
    name: "status-1196",
    show: (page, seed) => recordView(page, seed.key, seed.records.statusPost),
  },
  {
    name: "note-4127",
    show: async (page, seed) => {
      await recordView(page, seed.notesKey, seed.note);
      const line = openedRecord(page).getByText(NOTE_BOX_LINE);
      await line.scrollIntoViewIfNeeded();
      return line;
    },
  },
  {
    name: "resolved-21",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.resolvedText);
      const box = recordTextboxes(page);
      await box.scrollIntoViewIfNeeded();
      return box;
    },
  },
  {
    name: "ask-open-455",
    show: (page, seed) => recordView(page, seed.key, seed.records.openAsk),
  },
  {
    name: "ask-open-455-foot",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.openAsk);
      const answer = openedRecord(page).locator("[data-ask-answer]");
      await answer.scrollIntoViewIfNeeded();
      return answer;
    },
  },
  {
    dark: true,
    name: "ask-open-455-dark",
    show: (page, seed) => recordView(page, seed.key, seed.records.openAsk),
  },
  {
    name: "ask-declined-898",
    show: (page, seed) => recordView(page, seed.key, seed.records.declined),
  },
  {
    name: "approval-455",
    show: (page, seed) => recordView(page, seed.key, seed.records.changesApproval),
  },
  {
    name: "approval-open",
    show: (page, seed) => recordView(page, seed.key, seed.records.openApproval),
  },
  {
    name: "approval-open-foot",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.openApproval);
      const approve = openedRecord(page).getByRole("button", { exact: true, name: "Approve" });
      await approve.scrollIntoViewIfNeeded();
      return approve;
    },
  },
  {
    name: "decision-sami1",
    show: (page, seed) => recordView(page, seed.key, seed.records.decision),
  },
  {
    name: "retracted-sami1",
    show: (page, seed) => recordView(page, seed.key, seed.records.retracted),
  },
  {
    name: "withdrawn-1028",
    show: (page, seed) => recordView(page, seed.closedKey, seed.withdrawn),
  },
  {
    name: "post-178-sami1",
    show: (page, seed) => recordView(page, seed.key, seed.records.foldedPost),
  },
  {
    name: "answered-1196",
    show: (page, seed) => recordView(page, seed.key, seed.records.answeredPicture),
  },
  {
    name: "agents-203",
    show: (page, seed) => recordView(page, seed.agentsKey, seed.agentsThread, { choice: "agents" }),
  },
  {
    name: "gone-6165",
    show: (page, seed) => recordView(page, seed.key, seed.records.gone),
  },
  {
    name: "first-line-202",
    show: async (page, seed) => {
      await nextPages(page, seed.key, 2, { choice: "all" });
      await threadRow(page, seed.records.longFirstLine).getByRole("link").click();
      await expect(openedRecord(page), "the longest first line's record opens").toBeVisible();
      return openedRecord(page);
    },
  },
  {
    name: "paging-898",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all" });
      return threadsPager(page).getByText(PAGER_COUNT);
    },
  },
  {
    name: "waiting",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "waiting" });
      return threadRows(page).first();
    },
  },
  {
    name: "waiting-filter",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "waiting", kind: "question,approval,decision" });
      return threadRows(page).first();
    },
  },
  {
    name: "new-open",
    show: async (page, seed) => {
      await openNewThread(page, seed.key);
      return chooserList(page);
    },
  },
  {
    name: "new-chosen",
    show: (page, seed) => chosenNewThread(page, seed),
  },
  {
    name: "new-nomatch",
    show: async (page, seed) => {
      await openNewThread(page, seed.key);
      await chooserSearch(page).fill(NO_MATCH_WORD);
      return chooserList(page).getByText(noAgentMatch(NO_MATCH_WORD));
    },
  },
  {
    dark: true,
    name: "new-chosen-dark",
    show: (page, seed) => chosenNewThread(page, seed),
  },
  {
    name: "new-post-noagent",
    show: async (page, seed) => {
      await openNewThread(page, seed.key);
      await shutChooser(page);
      await postMode(page);
      await writeMessage(page, TYPED, "Post");
      return newThreadPanel(page).getByText(STATE_LINES.onTheIssue, { exact: true });
    },
  },
  {
    name: "new-loading",
    show: async (page, seed) => {
      await installFaults(page, [{ answer: "hold", path: /^\/api\/v1\/agents$/ }]);
      await openNewThread(page, seed.key);
      return page.getByText(STATE_LINES.agentsLoading);
    },
  },
  {
    name: "new-sending",
    show: async (page, seed) => {
      await installFaults(page, [
        { answer: "hold", method: "POST", path: /^\/api\/v1\/issues\/[^/]+\/messages$/ },
      ]);
      await chosenNewThread(page, seed);
      await newThreadPanel(page).getByRole("button", { exact: true, name: SEND }).click();
      return newThreadPanel(page).getByText(STATE_LINES.sending);
    },
  },
  {
    name: "new-refused",
    show: async (page, seed) => {
      await installFaults(page, [
        { answer: "refuse", method: "POST", path: /^\/api\/v1\/issues\/[^/]+\/messages$/ },
      ]);
      await chosenNewThread(page, seed);
      await newThreadPanel(page).getByRole("button", { exact: true, name: SEND }).click();
      return newThreadPanel(page).getByText(STATE_LINES.messageRefused);
    },
  },
  {
    name: "new-post",
    show: async (page, seed) => {
      await openNewThread(page, seed.key);
      await shutChooser(page);
      await postMode(page);
      await chooseAgent(page, CHOOSER_AGENTS.architect.name);
      await writeMessage(page, TYPED, "Post");
      return newThreadPanel(page).getByText(
        `${STATE_LINES.onTheIssue}, naming ${CHOOSER_AGENTS.architect.name}`
      );
    },
  },
  {
    name: "new-nodelivery",
    show: async (page, seed) => {
      await openNewThread(page, seed.key);
      await chooseAgent(page, CHOOSER_AGENTS.quiet.name);
      return newThreadPanel(page).getByText(STATE_LINES.noDelivery);
    },
  },
  {
    name: "empty",
    show: async (page, seed) => {
      await listView(page, seed.emptyKey, { choice: "all" });
      return threadsEmpty(page).getByText(STATE_LINES.emptyAll);
    },
  },
  {
    name: "loading",
    show: async (page, seed) => {
      await installFaults(page, [{ ...PAGE_READS, answer: "hold" }]);
      await listView(page, seed.key, { choice: "all" });
      return threadsList(page).getByText(STATE_LINES.listLoading);
    },
  },
  {
    name: "failed",
    show: async (page, seed) => {
      await installFaults(page, [{ ...PAGE_READS, answer: "fail" }]);
      await listView(page, seed.key, { choice: "all" });
      return threadsList(page).getByText(STATE_LINES.listFailed);
    },
  },
  {
    name: "marks-failed",
    show: async (page, seed) => {
      await installFaults(page, [
        { answer: "fail", path: /^\/api\/v1\/me\/state$/ },
        { answer: "fail", path: /^\/api\/v1\/issues\/[^/]+\/events$/ },
      ]);
      await listView(page, seed.key, { choice: "all" });
      return threadsList(page).getByText(STATE_LINES.marksFailed);
    },
  },
  {
    name: "new-failed",
    show: async (page, seed) => {
      await installFaults(page, [{ answer: "fail", path: /^\/api\/v1\/agents$/ }]);
      await openNewThread(page, seed.key);
      return page.getByText(STATE_LINES.agentsFailed);
    },
  },
  {
    name: "record-loading",
    show: async (page, seed) => {
      await installFaults(page, [{ answer: "hold", path: RECORD_READS }]);
      await gotoThreads(page, threadsPath(seed.key, seed.records.statusPost, { choice: "all" }));
      return recordColumn(page).getByText(STATE_LINES.recordLoading);
    },
  },
  {
    name: "reply-refused",
    show: async (page, seed) => {
      await installFaults(page, [
        { answer: "refuse", method: "POST", path: /^\/api\/v1\/issues\/[^/]+\/comments$/ },
      ]);
      await recordView(page, seed.key, seed.records.statusPost);
      await recordTextboxes(page).fill(TYPED);
      await openedRecord(page).getByRole("button", { exact: true, name: REPLY }).last().click();
      return openedRecord(page).getByText(STATE_LINES.replyRefused);
    },
  },
  {
    name: "record-missing",
    show: async (page, seed) => {
      await gotoThreads(page, threadsPath(seed.key, randomUUID(), { choice: "all" }));
      return recordColumn(page).getByText(STATE_LINES.recordMissing);
    },
  },
  {
    name: "record-failed",
    show: async (page, seed) => {
      await installFaults(page, [{ answer: "fail", path: RECORD_READS }]);
      await gotoThreads(page, threadsPath(seed.key, seed.records.statusPost, { choice: "all" }));
      return recordColumn(page).getByText(STATE_LINES.recordFailed);
    },
  },
  {
    name: "older-build",
    show: async (page, seed) => {
      await installFaults(page, [{ ...PAGE_READS, answer: "bare" }]);
      await listView(page, seed.key, { choice: "all" });
      return threadsList(page).getByText(STATE_LINES.olderBuild);
    },
  },
  {
    name: "empty-agents",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "agents" });
      return threadsEmpty(page).getByText(STATE_LINES.emptyAgents);
    },
  },
  {
    name: "empty-mine",
    show: async (page, seed) => {
      await listView(page, seed.notesKey, { choice: "mine" });
      return threadsEmpty(page).getByText(STATE_LINES.emptyMine);
    },
  },
  {
    name: "empty-waiting",
    show: async (page, seed) => {
      await listView(page, seed.notesKey, { choice: "waiting" });
      return threadsEmpty(page).getByText(STATE_LINES.emptyWaiting);
    },
  },
  {
    name: "resolved-rows-202",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all" });
      return threadRow(page, seed.records.resolvedText);
    },
  },
  {
    name: "urgency-455",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all" });
      return threadRow(page, seed.records.openAsk);
    },
  },
  {
    name: "login-failed",
    show: (page, seed) => failLoginRead(page, seed.key),
  },
  {
    name: "replies-failed",
    show: async (page, seed) => {
      await installFaults(page, [{ answer: "fail", path: /^\/api\/v1\/me\/replies$/ }]);
      await listView(page, seed.key, { choice: "all" });
      return threadsList(page).getByText(STATE_LINES.repliesFailed);
    },
  },
  {
    name: "reply-under-entry",
    show: async (page, seed) => {
      await recordView(page, seed.key, seed.records.textThread);
      await openedRecord(page)
        .locator("[data-thread-entry]")
        .nth(2)
        .getByRole("button", { exact: true, name: REPLY })
        .click();
      return openedRecord(page).locator('[data-thread-box]:not([data-thread-box="foot"])');
    },
  },
  {
    name: "big-1225",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all" });
      return threadsPager(page).getByText(PAGER_COUNT);
    },
  },
  {
    name: "big-1225-page3",
    show: async (page, seed) => {
      await nextPages(page, seed.key, 2, { choice: "all" });
      return threadRows(page).first();
    },
  },
  {
    name: "search-1225",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all", q: SEARCH_WORD });
      return threadRow(page, seed.records.searchHit);
    },
  },
  {
    name: "search-1225-open",
    show: (page, seed) =>
      recordView(page, seed.key, seed.records.searchHit, { choice: "all", q: SEARCH_WORD }),
  },
  {
    dark: true,
    name: "search-1225-open-dark",
    show: (page, seed) =>
      recordView(page, seed.key, seed.records.searchHit, { choice: "all", q: SEARCH_WORD }),
  },
  {
    name: "search-failed",
    show: async (page, seed) => {
      await installFaults(page, [
        { ...PAGE_READS, answer: "fail", when: (url) => url.searchParams.has(ADDRESS.q) },
      ]);
      await listView(page, seed.key, { choice: "all", q: SEARCH_WORD });
      return threadsList(page).getByText(STATE_LINES.searchFailed);
    },
  },
  {
    name: "filter-1225",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all", kind: NOT_NOTES });
      return threadRows(page).first();
    },
  },
  {
    name: "filter-1225-with",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all", with: OTHER });
      return threadRows(page).first();
    },
  },
  {
    name: "filter-panel-1225",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all" });
      const panel =
        (await barForm(page)) === "phone"
          ? await openPhoneBarDialog(page, FILTER)
          : await openFilterPanel(page, threadsView(page));
      const kind = listTrigger(panel, "Kind");
      await kind.click();
      return listOf(kind);
    },
  },
  {
    name: "filter-1225-open",
    show: (page, seed) =>
      recordView(page, seed.key, seed.records.textThread, { choice: "all", kind: NOT_NOTES }),
  },
  {
    name: "filter-1225-open-floor",
    show: async (page, seed, width) => {
      await recordView(page, seed.key, seed.records.textThread, { choice: "all", kind: NOT_NOTES });
      // The divider stands only in the split, from a 1,304 px column: 2560 and 3840 px of R1.
      if (width >= 2560) {
        const divider = threadsDivider(page);
        await expect(divider, "the split draws its divider").toBeVisible();
        // The wait above drew the divider, so its box stands where the split drew it.
        const box = await divider.boundingBox();
        if (box === null) throw new Error("the divider is not drawn");
        await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
        await page.mouse.down();
        await page.mouse.move(0, box.y + box.height / 2, { steps: 8 });
        await page.mouse.up();
      }
      return openedRecord(page);
    },
  },
  {
    name: "view-menu-1225",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all" });
      return (await barForm(page)) === "phone"
        ? openPhoneBarDialog(page, VIEW)
        : openDisplayMenu(page, VIEW, threadsView(page));
    },
  },
  {
    name: "nomatch-1225",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all", q: NO_MATCH_WORD });
      return threadsEmpty(page).getByText(noMatchLine(NO_MATCH_WORD));
    },
  },
  {
    name: "big-49",
    show: (page, seed) => recordView(page, seed.key, seed.records.askPictures),
  },
  {
    name: "nofilter-49",
    show: async (page, seed) => {
      await listView(page, seed.key, { choice: "all", kind: "decision", state: "open" });
      return threadsEmpty(page).getByText(NO_FILTER_MATCH);
    },
  },
];

/** Brings `page` to `view` at `width`: drops the routes the view before it set, takes the view's
 *  theme, and answers what shows once the view is drawn. */
export async function showView(
  page: Page,
  view: ThreadsView,
  seed: ViewsSeed,
  width: number
): Promise<Locator> {
  await page.unrouteAll({ behavior: "ignoreErrors" });
  await page.emulateMedia({ colorScheme: view.dark === true ? "dark" : "light" });
  const ready = await view.show(page, seed, width);
  await expect(ready, `${view.name} at ${width} px is drawn`).toBeVisible();
  return ready;
}

// =============================================================================================
// The design rows and the state table (plan lines 93-103 and 138-163)
// =============================================================================================

/** The fold's control, "Show N earlier replies" with " (M new)" where folded replies are unread,
 *  and the words it reads once they show (`U3`, `REC-8`). */
export const EARLIER_REPLIES = /^Show (\d+) earlier repl(?:y|ies)(?: \((\d+) new\))?$/;
export const SHOW_FEWER = "Show fewer replies";

/** A quote longer than six lines shows those six and this control (`REC-5`). */
export const WHOLE_QUOTE = "Show the whole quote";

/** The one control of a failed read's line (`ST-7`) and of a refused send's (`BOX-12`). */
export const RETRY = "Retry";

/** An unread entry's dot, named as the ask card's replies name theirs (`AskThread.tsx`). */
export const UNREAD_DOT = "Unread";

/** A comment on text whose words changed, and the link a comment on deleted text goes without
 *  (`TEXT-3`, `TEXT-4`, `GONE-3`). */
export const TEXT_CHANGED = "Text changed";
export const VIEW_ORIGINAL_TEXT = "View original text";
export const OPEN_IN_DOCUMENT = "Open in document";

/** An open ask's urgency on its row, the card's words (`ROW-3`). */
export const URGENCY_WORDS = ["Blocking", "High", "Medium", "Low"] as const;

/** An answered approval request's row state, the card's word for where its documents stand
 *  (`ROW-2`). */
export const APPROVAL_STATE_WORDS = ["Approved", "Changes requested"] as const;

/** The state an approval request answered "Request changes" draws on its row and its head
 *  (`ROW-2`, `ASK-12`). */
const CHANGES_REQUESTED = APPROVAL_STATE_WORDS[1];

/** A settled ask's row state other than Answered (`ROW-2`). */
export const CLOSED_STATE_WORDS = [
  STATE_WORDS.declined,
  STATE_WORDS.retracted,
  STATE_WORDS.resolved,
  STATE_WORDS.withdrawn,
] as const;

/** The language's named indent: an entry's words in from its avatar's left edge, and a reply in
 *  from the entry it answers (`REC-9`, `REC-10`, Part 5 rule 1). */
export const NAMED_INDENT = 28;

/** The height of the card's reply field, which no typing grows (`BOX-3`). */
export const BOX_FIELD_HEIGHT = 96;

/** The list's default width beside a record, and its floor (`LS-4`). */
export const LIST_DEFAULT = 904;
export const LIST_FLOOR = 632;

/** The list's width from which each row's age stands in a column after its kind (`ROW-4`). */
export const AGE_COLUMN_FROM = 1280;

/** A control's height with a fine pointer and with a coarse one (`U8`, `PH-7`). */
export const CONTROL_HEIGHT = { coarse: 36, fine: 28 } as const;

/** Every entry of the opened record, in order. */
export function recordEntries(page: Page): Locator {
  return openedRecord(page).locator("[data-thread-entry]");
}

/** The entry `id` of the opened record. */
export function recordEntry(page: Page, id: string): Locator {
  return openedRecord(page).locator(`[data-thread-entry="${id}"]`);
}

/** The opened record's source line (`REC-4`). */
export function threadSource(page: Page): Locator {
  return openedRecord(page).locator("[data-thread-source]");
}

/** The quote over a record on text (`REC-5`). */
export function recordQuote(page: Page): Locator {
  return openedRecord(page).locator("[data-thread-quote]");
}

/** The fold over the opened record's earlier replies (`U3`). */
export function foldControl(page: Page): Locator {
  return openedRecord(page).getByRole("button", { name: EARLIER_REPLIES });
}

/** The one box of Threads' own records, next to the newest reply, and its send (`BOX-1`,
 *  `BOX-7`). */
export function footBox(page: Page): Locator {
  return openedRecord(page).locator('[data-thread-box="foot"]');
}
export function footSend(page: Page): Locator {
  return footBox(page).getByRole("button", { exact: true, name: REPLY });
}

/** One control of the strip over a record in one column (`PH-4`). */
export function stripControl(
  page: Page,
  name: typeof BACK_TO_LIST | typeof NEXT_THREAD | typeof PREVIOUS_THREAD
): Locator {
  return threadsView(page).getByRole("button", { exact: true, name });
}

/** The jump to the newest reply (plan line 141). */
export function threadJump(page: Page): Locator {
  return openedRecord(page).locator("[data-thread-jump]");
}

/** Threads' one bar on a phone, its name place, and one of its controls (`PH-2`). */
export function phoneBar(page: Page): Locator {
  return threadsView(page).locator("[data-threads-phone-bar]");
}
export function phoneChoice(page: Page): Locator {
  return phoneBar(page).locator("[data-threads-phone-choice]");
}
export function phoneControl(page: Page, name: string): Locator {
  return phoneBar(page).getByRole("button", { exact: true, name });
}

/** The panel "Thread options" opens on a phone, which holds the switch, Filter and View. */
export function phoneOptions(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: THREAD_OPTIONS });
}

/** One part of the switch wherever it stands: in the bar's line, or in the phone's panel. */
export function anyChoicePart(page: Page, choice: Choice): Locator {
  return choiceSwitch(page)
    .or(phoneOptions(page).getByRole("group", { exact: true, name: THREAD_LIST }))
    .getByRole("button", { name: new RegExp(`^${literal(CHOICES[choice])}( \\d+)?$`) });
}

/** Which form the bar has taken: its line, or the phone's one bar. */
export function barForm(page: Page): Promise<"line" | "phone"> {
  return settledState("the bar's form", [
    ["phone", phoneBar(page)],
    ["line", threadsBar(page)],
  ]);
}

/** Opens "Thread options" where it is shut, and returns its panel. */
export async function openPhoneOptions(page: Page): Promise<Locator> {
  const options = phoneControl(page, THREAD_OPTIONS);
  if ((await expandedState(THREAD_OPTIONS, options)) === "shut") await options.click();
  await expect(phoneOptions(page), "Thread options opens").toBeVisible();
  return phoneOptions(page);
}

/** Opens Filter or View from Threads' phone panel, whose controls stand outside the bar. */
async function openPhoneBarDialog(page: Page, name: typeof FILTER | typeof VIEW): Promise<Locator> {
  const options = await openPhoneOptions(page);
  const trigger = control(options, name === FILTER ? CONTROL.panelTrigger : CONTROL.displayMenu);
  if ((await expandedState(name, trigger)) === "shut") await trigger.click();
  const panel = page.getByRole("dialog", { exact: true, name });
  await expect(panel).toBeVisible();
  return panel;
}

/** Turns `choice` on by its part of the switch: in the bar's line, or on a phone in the panel
 *  "Thread options" opens, which is shut again after it. */
export async function pressChoice(page: Page, choice: Choice): Promise<void> {
  const options = phoneControl(page, THREAD_OPTIONS);
  const form = await barForm(page);
  if (form === "phone" && (await expandedState("Thread options", options)) === "shut") {
    await options.click();
  }
  await anyChoicePart(page, choice).click();
  await expect
    .poll(() => new URL(page.url()).searchParams.get(ADDRESS.choice), {
      message: `the address names ${CHOICES[choice]}`,
    })
    .toBe(choice);
  if (form === "phone" && (await expandedState("Thread options", options)) === "open") {
    await page.keyboard.press("Escape");
    await expect(phoneOptions(page), "Thread options shuts").toHaveCount(0);
  }
}

/** Opens the bar's search box: it stands in the bar's line, and on a phone "Search threads" opens
 *  it in the choice's place. */
export async function openSearch(page: Page): Promise<void> {
  if ((await barForm(page)) === "phone") {
    await phoneControl(page, SEARCH_THREADS).click();
  }
  await expect(searchBox(page), "the search box is open").toBeVisible();
}

/** A part of a row or of an entry as the page draws it: its box, its words, its title and its
 *  accessible label. */
export interface DrawnPart {
  readonly bottom: number;
  readonly label: string | null;
  readonly left: number;
  readonly right: number;
  readonly text: string;
  readonly title: string | null;
  readonly top: number;
}

/** One row of the list as `readRows` reads it (`ROW-1` to `ROW-17`). */
export interface RowReading {
  readonly id: string;
  readonly row: DrawnPart;
  /** Whether the row is marked as the open record's (`ROW-13`). */
  readonly current: boolean;
  readonly kind: DrawnPart | null;
  readonly state: DrawnPart | null;
  readonly urgency: DrawnPart | null;
  readonly activity: DrawnPart | null;
  readonly activityTime: string | null;
  readonly mark: DrawnPart | null;
  readonly firstLine: DrawnPart | null;
  /** The lines the first line takes: its height over its line height. */
  readonly firstLineLines: number;
  readonly person: DrawnPart | null;
  /** The ask card's avatar in the first author's part. */
  readonly personAvatar: DrawnPart | null;
  readonly avatars: number;
  readonly more: DrawnPart | null;
  readonly replies: DrawnPart | null;
  readonly where: DrawnPart | null;
  /** The parts of the meta line drawn over one another, by name. */
  readonly overlaps: readonly string[];
}

/** Every row the list draws, each with its parts, once two reads agree. A part the row does not
 *  draw, or draws hidden, reads null. */
export function readRows(page: Page): Promise<RowReading[]> {
  return settledValue("the list's rows and their parts", () =>
    threadRows(page).evaluateAll((rows): RowReading[] => {
      const drawn = (element: Element | null): DrawnPart | null => {
        if (element === null || element.getClientRects().length === 0) return null;
        if (getComputedStyle(element).visibility === "hidden") return null;
        const rect = element.getBoundingClientRect();
        return {
          bottom: rect.bottom,
          label: element.getAttribute("aria-label"),
          left: rect.left,
          right: rect.right,
          text: (element.textContent ?? "").replace(/\s+/g, " ").trim(),
          title: element.getAttribute("title"),
          top: rect.top,
        };
      };
      const none: DrawnPart = {
        bottom: 0,
        label: null,
        left: 0,
        right: 0,
        text: "",
        title: null,
        top: 0,
      };
      const metaNames: readonly (readonly [string, string])[] = [
        ["data-thread-person", "the first author"],
        ["data-thread-avatar", "an avatar"],
        ["data-thread-more", "+N"],
        ["data-thread-replies", "the count of replies"],
        ["data-thread-where", "the document"],
      ];
      const nameOf = (element: Element) =>
        metaNames.find(([attribute]) => element.hasAttribute(attribute))?.[1] ?? "a part";
      return rows.map((row) => {
        const first = row.querySelector("[data-thread-first-line]");
        const firstBox = drawn(first);
        const lineHeight =
          first === null ? 0 : Number.parseFloat(getComputedStyle(first).lineHeight);
        const metas = [
          ...row.querySelectorAll(metaNames.map(([attribute]) => `[${attribute}]`).join(", ")),
        ].filter((element) => drawn(element) !== null);
        const overlaps: string[] = [];
        metas.forEach((one, index) => {
          for (const other of metas.slice(index + 1)) {
            if (one.contains(other) || other.contains(one)) continue;
            const a = one.getBoundingClientRect();
            const b = other.getBoundingClientRect();
            const across = Math.min(a.right, b.right) - Math.max(a.left, b.left);
            const down = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
            if (across > 0.5 && down > 0.5) overlaps.push(`${nameOf(one)} over ${nameOf(other)}`);
          }
        });
        return {
          activity: drawn(row.querySelector("[data-thread-activity]")),
          activityTime:
            row.querySelector("[data-thread-activity] time")?.getAttribute("datetime") ?? null,
          avatars: row.querySelectorAll("[data-thread-avatar]").length,
          current: row.getAttribute("aria-current") === "true",
          firstLine: firstBox,
          firstLineLines:
            firstBox === null || !(lineHeight > 0)
              ? 0
              : Math.round((firstBox.bottom - firstBox.top) / lineHeight),
          id: row.getAttribute("data-thread-row") ?? "",
          kind: drawn(row.querySelector("[data-thread-kind]")),
          mark: drawn(row.querySelector("[data-thread-mark]")),
          more: drawn(row.querySelector("[data-thread-more]")),
          overlaps,
          person: drawn(row.querySelector("[data-thread-person]")),
          personAvatar: drawn(row.querySelector("[data-thread-person] [data-ask-avatar]")),
          replies: drawn(row.querySelector("[data-thread-replies]")),
          row: drawn(row) ?? none,
          state: drawn(row.querySelector("[data-thread-state]")),
          urgency: drawn(row.querySelector("[data-thread-urgency]")),
          where: drawn(row.querySelector("[data-thread-where]")),
        };
      });
    })
  );
}

/** One entry of the opened record as `readEntries` reads it (`REC-9`, `REC-10`). */
export interface EntryReading {
  readonly id: string;
  readonly depth: number;
  readonly entry: DrawnPart;
  readonly avatar: DrawnPart | null;
  /** The unread dot, drawn while the reader has not read the entry. */
  readonly dot: DrawnPart | null;
  readonly byline: DrawnPart | null;
  readonly words: DrawnPart | null;
  /** The entry's own Reply control. */
  readonly reply: DrawnPart | null;
}

/** Every entry the opened record draws, in order, each with its own parts (not those of the
 *  replies under it), once two reads agree. */
export function readEntries(page: Page): Promise<EntryReading[]> {
  return settledValue("the record's entries and their parts", () =>
    recordEntries(page).evaluateAll((entries): EntryReading[] => {
      const drawn = (element: Element | null): DrawnPart | null => {
        if (element === null || element.getClientRects().length === 0) return null;
        if (getComputedStyle(element).visibility === "hidden") return null;
        const rect = element.getBoundingClientRect();
        return {
          bottom: rect.bottom,
          label: element.getAttribute("aria-label"),
          left: rect.left,
          right: rect.right,
          text: (element.textContent ?? "").replace(/\s+/g, " ").trim(),
          title: element.getAttribute("title"),
          top: rect.top,
        };
      };
      const none: DrawnPart = {
        bottom: 0,
        label: null,
        left: 0,
        right: 0,
        text: "",
        title: null,
        top: 0,
      };
      return entries.map((entry) => {
        const own = (selector: string) =>
          [...entry.querySelectorAll(selector)].find(
            (element) => element.closest("[data-thread-entry]") === entry
          ) ?? null;
        const reply =
          [...entry.querySelectorAll("button")].find(
            (button) =>
              button.closest("[data-thread-entry]") === entry &&
              (button.getAttribute("aria-label") ?? button.textContent ?? "").trim() === "Reply"
          ) ?? null;
        return {
          avatar: drawn(own("[data-ask-avatar]")),
          byline: drawn(own("[data-thread-byline]")),
          depth: Number(entry.getAttribute("data-depth") ?? "0"),
          dot: drawn(own('[role="img"][aria-label="Unread"]')),
          entry: drawn(entry) ?? none,
          id: entry.getAttribute("data-thread-entry") ?? "",
          reply: drawn(reply),
          words: drawn(own("[data-thread-words]")),
        };
      });
    })
  );
}

/** A box on the page, read once two reads agree; it fails where the box is not drawn. */
export async function boxOf(
  locator: Locator,
  what: string
): Promise<{
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}> {
  const box = await settledValue(what, () => locator.boundingBox());
  if (box === null) throw new Error(`${what} is not drawn`);
  return box;
}

/** A card's frame as `readRecordFrame` and `readStateFrame` read it. */
export interface CardFrameReading {
  /** The height of the frame's head band. */
  readonly band: number;
  /** The head band's words: its `innerText`, trimmed. */
  readonly bandWords: string;
  /** How far the body's first part stands in from the frame's left edge: the content edge. */
  readonly edge: number;
}

/** The opened record's frame, once two reads agree: its head (`[data-thread-record-head]`) and
 *  its first entry, the root, which stands on the body's content edge. It fails where the record
 *  draws no head of Threads' own or no entry, as an ask's card does. */
export async function readRecordFrame(page: Page): Promise<CardFrameReading> {
  const reading = await settledValue("the opened record's head band and content edge", () =>
    openedRecord(page).evaluate((record): CardFrameReading | null => {
      const head = record.querySelector("[data-thread-record-head]");
      const entry = record.querySelector("[data-thread-entry]");
      if (!(head instanceof HTMLElement) || entry === null) return null;
      return {
        band: head.getBoundingClientRect().height,
        bandWords: head.innerText.trim(),
        edge: entry.getBoundingClientRect().left - record.getBoundingClientRect().left,
      };
    })
  );
  if (reading === null) throw new Error("the opened record draws no head of its own or no entry");
  return reading;
}

/** The record column's `state` frame (`recordStateFrame`), once two reads agree: its first part,
 *  the head band, and the left of `line`'s words in its body. Null where the column draws no
 *  such frame, or draws `line` outside it. */
export function readStateFrame(
  page: Page,
  state: RecordState,
  line: string
): Promise<CardFrameReading | null> {
  return settledValue(`the record column's ${state} frame`, () =>
    recordColumn(page).evaluate(
      (column, wanted): CardFrameReading | null => {
        const frame = column.querySelector(`[data-thread-record-state="${wanted.state}"]`);
        const band = frame?.firstElementChild;
        if (frame === null || !(band instanceof HTMLElement)) return null;
        const texts = document.createTreeWalker(frame, NodeFilter.SHOW_TEXT);
        for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
          if (!(text.textContent ?? "").includes(wanted.line)) continue;
          const words = document.createRange();
          words.selectNodeContents(text);
          return {
            band: band.getBoundingClientRect().height,
            bandWords: band.innerText.trim(),
            edge: words.getBoundingClientRect().left - frame.getBoundingClientRect().left,
          };
        }
        return null;
      },
      { line, state }
    )
  );
}

/** How many lines `locator` takes: its content's height over its line height, once two reads
 *  agree. */
export function linesOf(locator: Locator, what: string): Promise<number> {
  return settledValue(what, () =>
    locator.evaluate((element) => {
      const style = getComputedStyle(element);
      const line =
        Number.parseFloat(style.lineHeight) || Number.parseFloat(style.fontSize) * 1.2 || 1;
      const height =
        element.getBoundingClientRect().height -
        Number.parseFloat(style.paddingTop) -
        Number.parseFloat(style.paddingBottom) -
        Number.parseFloat(style.borderTopWidth) -
        Number.parseFloat(style.borderBottomWidth);
      return Math.round(height / line);
    })
  );
}

/** How many lines a reference's run from its start (its status mark) to the end of `through` (its
 *  key and what joins the key to its title or name) stands on, read from the boxes of a range
 *  over that run: one, since the mark, the key and the joiner never break (`U9`). Answers 0 where
 *  the reference holds no `through`. */
export function referenceRunLines(link: Locator, through: string): Promise<number> {
  return link.evaluate((element, upTo) => {
    const end = (element.textContent ?? "").replaceAll("\u00a0", " ").indexOf(upTo);
    if (end < 0) return 0;
    const range = document.createRange();
    range.setStart(element, 0);
    let remaining = end + upTo.length;
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const length = node.textContent?.length ?? 0;
      if (remaining <= length) {
        range.setEnd(node, remaining);
        break;
      }
      remaining -= length;
    }
    const middles = [...range.getClientRects()]
      .filter((rect) => rect.width > 0 && rect.height > 0)
      .map((rect) => (rect.top + rect.bottom) / 2)
      .sort((one, other) => one - other);
    // Boxes on one line differ by a pixel or two (a mark beside its text); a new line is a step
    // of half a line or more.
    return middles.reduce(
      (lines, middle, index) =>
        index > 0 && middle - (middles[index - 1] ?? middle) >= 8 ? lines + 1 : lines,
      middles.length === 0 ? 0 : 1
    );
  }, through);
}

/**
 * Why `drawn`, a first line or a name as a row draws it, is not `whole` cut by `U5`'s rule, or
 * null where it is: whole with no "…"; or a start of it ending in "…" whose cut falls after a
 * whole word, or inside one word of 16 characters or more that holds no space. The cut ends a
 * line's words, so `drawn` with "…" taken off is a start of `whole`, white space read as one
 * space.
 */
export function cutFault(drawn: string, whole: string): string | null {
  const flat = whole.replace(/\s+/g, " ").trim();
  const shown = drawn.replace(/\s+/g, " ").trim();
  if (!shown.endsWith("…")) {
    return shown === flat ? null : `"${shown}" is neither the whole of "${flat}" nor cut with "…"`;
  }
  const kept = shown.slice(0, -1).trimEnd();
  if (!flat.startsWith(kept)) return `"${shown}" is no start of "${flat}"`;
  if (kept.length >= flat.length) return `"${shown}" ends in "…" with nothing cut`;
  if (flat.charAt(kept.length) === " ") return null;
  const start = kept.lastIndexOf(" ") + 1;
  const after = flat.indexOf(" ", kept.length);
  const word = flat.slice(start, after < 0 ? flat.length : after);
  return word.length >= 16
    ? null
    : `"${shown}" cuts inside "${word}", a word of ${word.length} characters`;
}

/** The page's requests that `path` (and `when`) matches, held until `release`, and then each
 *  sent on as it was; `held` counts those it caught. Install it before the load it acts on. */
export async function gateRequests(
  page: Page,
  method: string,
  path: RegExp,
  when: (url: URL) => boolean = () => true
): Promise<{ readonly held: () => number; readonly release: () => void }> {
  const opened = Promise.withResolvers<void>();
  let held = 0;
  await page.route(
    (url) => path.test(url.pathname) && when(url),
    async (route) => {
      if (route.request().method() !== method) return route.fallback();
      held += 1;
      await opened.promise;
      return route.fallback();
    }
  );
  return { held: () => held, release: () => opened.resolve() };
}

/** Refuses the page's first `method` request to a path `path` matches with Dispatch's verdict
 *  (`REFUSED_WRITE`, never an outage the page would send again on its own) and lets each one
 *  after it through; answers the body of every such request the page sent, in order. */
export async function refuseFirst(
  page: Page,
  method: string,
  path: RegExp
): Promise<{ readonly bodies: readonly string[] }> {
  const bodies: string[] = [];
  await page.route(
    (url) => path.test(url.pathname),
    async (route) => {
      const request = route.request();
      if (request.method() !== method) return route.fallback();
      bodies.push(request.postData() ?? "");
      if (bodies.length > 1) return route.fallback();
      return route.fulfill(REFUSED_WRITE);
    }
  );
  return { bodies };
}

/** What `watchReadMarks` logged on the page's own clock: each read mark the page sent, and the
 *  time each entry first stood three-quarters on screen, by its id. */
export interface ReadLog {
  readonly marks: readonly { readonly at: number; readonly id: string }[];
  readonly seen: Readonly<Record<string, number>>;
}

/** From the next load on, logs each read mark the page sends (`PUT
 *  /api/v1/me/threads/{id}/read`) with the time its own clock reads as it sends it, and the time
 *  each `[data-thread-entry]` first stands three-quarters on screen, so the 1 s rule is read on the
 *  page's installed clock and never with a fixed wait (plan line 142). */
export async function watchReadMarks(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const log: { marks: { at: number; id: string }[]; seen: Record<string, number> } = {
      marks: [],
      seen: {},
    };
    const logged = window as Window & { threadsReadLog?: typeof log };
    logged.threadsReadLog = log;
    const send = window.fetch.bind(window);
    window.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
      const address =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const read = /^\/api\/v1\/me\/threads\/([^/]+)\/read$/.exec(
        new URL(address, location.href).pathname
      );
      if (read !== null && method.toUpperCase() === "PUT") {
        log.marks.push({ at: Date.now(), id: decodeURIComponent(read[1] ?? "") });
      }
      return send(input, init);
    }) as typeof window.fetch;
    const onScreen = new IntersectionObserver(
      (records) => {
        for (const record of records) {
          const id = record.target.getAttribute("data-thread-entry") ?? "";
          if (record.intersectionRatio >= 0.75 && log.seen[id] === undefined) {
            log.seen[id] = Date.now();
          }
        }
      },
      { threshold: [0.75] }
    );
    const watched = new WeakSet<Element>();
    new MutationObserver(() => {
      for (const entry of document.querySelectorAll("[data-thread-entry]")) {
        if (watched.has(entry)) continue;
        watched.add(entry);
        onScreen.observe(entry);
      }
    }).observe(document, { childList: true, subtree: true });
  });
}

/** What `watchReadMarks` has logged since the page's load. */
export function readLog(page: Page): Promise<ReadLog> {
  return page.evaluate(() => {
    const logged = window as Window & {
      threadsReadLog?: { marks: { at: number; id: string }[]; seen: Record<string, number> };
    };
    return {
      marks: [...(logged.threadsReadLog?.marks ?? [])],
      seen: { ...(logged.threadsReadLog?.seen ?? {}) },
    };
  });
}

/** Every text the view draws that is no value (`U7`): each visible text node outside
 *  `[data-author-text]`, `time` and a form field, and each visible placeholder. A field's text is
 *  the reader's own typing, not a word the view draws: React keeps a controlled `textarea`'s
 *  child text equal to its value, so the words typed into New thread's box stood as a text node
 *  of the view ("start", "copies" in the `new-*` views at the merge). */
export function viewWords(page: Page): Promise<string[]> {
  return threadsView(page).evaluate((view) => {
    const found: string[] = [];
    const walker = document.createTreeWalker(view, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      const text = (node.textContent ?? "").replace(/\s+/g, " ").trim();
      if (parent === null || text === "" || !parent.checkVisibility()) continue;
      if (parent.closest("[data-author-text], time, textarea, input") !== null) continue;
      found.push(text);
    }
    for (const field of view.querySelectorAll("[placeholder]")) {
      if (field.checkVisibility()) found.push(field.getAttribute("placeholder") ?? "");
    }
    return found;
  });
}

/** A row's kind (`ROW-1`): one of the kind words whole, "Message" for a person's untargeted
 *  root, or "Message to" and then the agent. */
export const KIND_LINE = new RegExp(
  `^(${[...Object.values(KIND_WORDS).filter((word) => word !== KIND_WORDS.message), "Message"]
    .map(literal)
    .join("|")})$|^${literal(KIND_WORDS.message)} \\S`
);

/** The mark the ask card draws inside its head's kind, before the word (`KindMark` in
 *  `inbox/AskFrameHead.tsx`; `REC-1`: "the kind mark and word"). Threads' own head draws no mark
 *  of text, so its kind reads its word alone. */
const ASK_KIND_MARKS: Readonly<Record<string, string>> = {
  [KIND_WORDS.question]: "?",
  [KIND_WORDS.approval]: "✓",
  [KIND_WORDS.decision]: "◆",
};

/** What a frame head's kind (`headKind`) reads for the kind word `word`: the word whole, after
 *  the kind's own mark where the card draws one; for a message to an agent, "Message to" and then
 *  the agent (`MSG-1`). Another word, no word, or another kind's mark fails it. */
export function headKindLine(word: string): RegExp {
  if (word === KIND_WORDS.message) return new RegExp(`^${literal(word)} \\S`);
  const mark = ASK_KIND_MARKS[word];
  return new RegExp(`^${mark === undefined ? "" : `(?:${literal(mark)})?`}${literal(word)}$`);
}

/** A head's kind (`REC-1`), whichever kind it is: `headKindLine` of each kind word, or
 *  "Message" for a person's untargeted root. */
export const HEAD_KIND_LINE = new RegExp(
  [...Object.values(KIND_WORDS), "Message"].map((word) => headKindLine(word).source).join("|")
);

/** An issue with no thread, in a project of its own (`ST-3` to `ST-5`). */
export async function seedEmptyIssue(): Promise<{
  readonly key: string;
  readonly requests: number;
}> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("Empty"));
  const issue = await requests.send(() =>
    createIssue({ force: true, project, title: "An issue with no thread" })
  );
  return { key: issue.key, requests: requests.count };
}

/** The name of the design issue's document a comment quotes: one word of 16 characters or more,
 *  which a row cuts inside with "…" where it has no room (`ROW-7`, `U5`). */
export const DOCKET_NAME = "weekend-docket-2026-11-07.md";

/** A path of more than 16 characters with no space in it (`U5`). */
const LONG_PATH = "store/ledger/mirror/weekend-docket-2026-11-07/copies-in-key-order.json";

/** The first lines of the design issue's notes (`ROW-6`, `U5`): one whose path a narrow row cuts
 *  inside, one of short words with inner "-" that every width cuts after a whole word, and one
 *  that no width cuts. */
export const DESIGN_LINES = {
  longWord: `The lock on the copies waits for the file ${LONG_PATH} before the checks run, and the store settles for the night before the next build starts.`,
  short: "The build of the day passed.",
  shortWords: `The code-owner of agent-infra keeps 2026-11-28 as the day of the copies, and ${"the copy-rule keeps the ledger and its mirror in step on 2026-11-28 ".repeat(24).trim()}.`,
} as const;

/** The title of the issue the design issue's references name: long enough to wrap in a record. */
export const REFERENCED_TITLE =
  "The order of the copies and of the checks that run after them every night";

/** The records of the design issue (`seedDesignIssue`). */
export type DesignRecord =
  | "agentPost"
  | "crowded"
  | "crowdedNested"
  | "crowdedParent"
  | "daemonNote"
  | "docText"
  | "longQuote"
  | "longWord"
  | "pictures"
  | "picturesRun"
  | "references"
  | "short"
  | "shortWords";

/** What `seedDesignIssue` wrote. */
export interface DesignIssue {
  readonly key: string;
  /** The issue the references name. */
  readonly referenced: string;
  readonly records: Readonly<Record<DesignRecord, string>>;
  readonly requests: number;
}

/**
 * The shapes the design rows read beside the largest issue's counts (plan lines 93-96), on an
 * issue of their own: the first lines of `DESIGN_LINES` (`ROW-6`, `U5`); a note whose first line
 * names another issue by its key with a possessive, its spec address and an ask's address
 * (`U9`); the reader's post with six authors, its replies unread, one of them answering another
 * (`ROW-8`, `REC-9`, `REC-10`); a comment on the text of `DOCKET_NAME` (`ROW-7`); a comment on a
 * quote longer than six lines (`REC-5`); a post whose reply holds a run of pictures, two strips
 * of INFRA-1098's sizes, a screenshot and a strip (`REC-19`); and, in no choice, an agent's post
 * no person answered (`LS-7`) and the Legion daemon's note (`LS-5`).
 */
export async function seedDesignIssue(): Promise<DesignIssue> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("The design"));
  const issue = await requests.send(() =>
    createIssue({
      force: true,
      project,
      spec: `# The design\n\nThe long rule says that ${LONG_QUOTE}.\n`,
      title: "The design's shapes",
    })
  );
  const key = issue.key;
  const referenced = (
    await requests.send(() => createIssue({ force: true, project, title: REFERENCED_TITLE }))
  ).key;
  const referencedAsk = await requests.send(() =>
    createAsk(referenced, { question: "Which copy goes first?" }, as(PLANNER))
  );
  const comment = (
    body: string,
    more: { anchor?: { artifact: string; quote: string }; reply_to?: string } = {},
    who: Parameters<typeof createComment>[2] = {}
  ) => requests.send(() => createComment(key, { body, ...more }, who));
  const note = (body: string, who: Actor = PLANNER) =>
    requests.send(() => createMessage(key, { body }, as(who)));

  // In no choice: the daemon's note and an agent's post no person answered.
  const daemon: Actor = { id: `legion-daemon:${project}`, kind: "session" };
  const daemonNote = await note("Planning started.", daemon);
  const agentPost = await comment("The planner's own record of the plan.", {}, as(PLANNER));
  await comment("Read.", { reply_to: agentPost.id }, as(REVIEWER));

  // The first lines.
  const longWord = await note(DESIGN_LINES.longWord, REVIEWER);
  const shortWords = await note(DESIGN_LINES.shortWords, NOTE_WRITERS[0] ?? PLANNER);
  const short = await note(DESIGN_LINES.short);
  // The row keeps both addresses in its title. Its drawn text may cut at the two-line limit.
  const references = await note(
    `${referenced}'s order: dispatch://${referenced}/spec, dispatch://${referenced}/ask/${referencedAsk.id}.`
  );

  // Comments on text: one on the docket's words, one on a quote of more than six lines.
  const docket = await requests.send(() =>
    createIssueArtifact(
      key,
      {
        content: "# Docket\n\nThe weekend docket keeps the copies of the ledger in key order.\n",
        name: DOCKET_NAME,
      },
      as(PLANNER)
    )
  );
  const docText = await comment("In which order do they go?", {
    anchor: { artifact: docket.artifact.slug, quote: "keeps the copies of the ledger" },
  });
  await comment("In key order.", { reply_to: docText.id }, as(PLANNER));
  const longQuote = await comment("This rule is long.", {
    anchor: { artifact: "spec", quote: `The long rule says that ${LONG_QUOTE}` },
  });

  // A run of pictures in one reply.
  const pictures: string[] = [];
  for (const picture of VIEW_PICTURES) {
    const uploaded = await requests.send(() =>
      uploadIssueFile(key, {
        bytes: pngOf(picture.width, picture.height),
        contentType: "image/png",
        name: picture.name,
      })
    );
    pictures.push(`![${picture.name}](dispatch://${key}/artifact/${uploaded.artifact.slug}@v1)`);
  }
  const [screenshot = "", stripA = "", stripB = ""] = pictures;
  const picturePost = await comment("Screens of the store.", {}, by(OTHER));
  const picturesRun = await comment(
    `Four screens of the store.\n\n${[stripA, stripB, screenshot, stripA].join("\n")}`,
    { reply_to: picturePost.id },
    as(PLANNER)
  );

  // The reader's post with six authors, the newest thread: every reply unread, one answering
  // another.
  const crowded = await comment("Which day do the copies run this week?");
  const crowdedParent = await comment(
    "Monday, before the checks.",
    { reply_to: crowded.id },
    as(PLANNER)
  );
  const crowdedNested = await comment(
    "Monday holds for the mirror too.",
    { reply_to: crowdedParent.id },
    as(REVIEWER)
  );
  await comment("Tuesday suits the review better.", { reply_to: crowded.id }, by(OTHER));
  await comment(
    "The build waits for Monday.",
    { reply_to: crowded.id },
    as(NOTE_WRITERS[0] ?? PLANNER)
  );
  await comment(
    "The checks run after it.",
    { reply_to: crowded.id },
    as(NOTE_WRITERS[1] ?? REVIEWER)
  );
  await comment("Then Monday it is.", { reply_to: crowded.id }, as(PLANNER));

  return {
    key,
    records: {
      agentPost: agentPost.id,
      crowded: crowded.id,
      crowdedNested: crowdedNested.id,
      crowdedParent: crowdedParent.id,
      daemonNote: daemonNote.id,
      docText: docText.id,
      longQuote: longQuote.id,
      longWord: longWord.id,
      pictures: picturePost.id,
      picturesRun: picturesRun.id,
      references: references.id,
      short: short.id,
      shortWords: shortWords.id,
    },
    referenced,
    requests: requests.count,
  };
}

/** The records of the state table's issue (`seedStateIssue`). */
export type StateRecord = "between" | "folded" | "long" | "ordered" | "waiting";

/** What `seedStateIssue` wrote. */
export interface StateIssue {
  readonly key: string;
  readonly records: Readonly<Record<StateRecord, string>>;
  /** The notes that hold `SEARCH_WORD`, oldest first. */
  readonly searched: readonly string[];
  /** Every thread of All, read back from the server. */
  readonly threads: readonly SeededThread[];
  readonly requests: number;
}

/** The notes of the state table's issue, and every how many of them holds `SEARCH_WORD`. */
const STATE_NOTES = 24;
const STATE_SEARCHED_EVERY = 5;

/**
 * The state table's issue (plan lines 138-160), small enough for a row to write in seconds: two
 * pages of All, 28 threads. `STATE_NOTES` agents' notes written one after another, every
 * `STATE_SEARCHED_EVERY`th holding `SEARCH_WORD` (five), then the reader's four threads, newest
 * of all: `waiting`, her message to the planner with its reply; `long`, her post of
 * `LONG_NOTE_BODY` with a reply under it, below the screen; `ordered`, her post with
 * `ORDER_REPLIES`; and `folded`, her post with six replies and her own reply after them, so all
 * are read and the fold stands over five. Waiting on me holds `waiting`, `long` and `ordered`.
 * Beside All, `between`, a thread between two agents, under Agents.
 */
export async function seedStateIssue(): Promise<StateIssue> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("States"));
  const key = (
    await requests.send(() => createIssue({ force: true, project, title: "The states of Threads" }))
  ).key;
  const searched: string[] = [];
  for (let index = 0; index < STATE_NOTES; index += 1) {
    const holds = index % STATE_SEARCHED_EVERY === 0;
    const writer = NOTE_WRITERS[index % NOTE_WRITERS.length] ?? PLANNER;
    const note = await requests.send(() =>
      createMessage(
        key,
        {
          body: `State note ${index + 1}: the build of the day passed.${holds ? ` ${SEARCHED}` : ""}`,
        },
        as(writer)
      )
    );
    if (holds) searched.push(note.id);
  }
  const between = await requests.send(() =>
    createMessage(
      key,
      { body: "Which copy goes first?", delivery: "aside", target: `session:${PLANNER.id}` },
      as(REVIEWER)
    )
  );
  await requests.send(() =>
    createMessage(key, { body: "The ledger's.", in_reply_to: between.id }, as(PLANNER))
  );
  const waiting = await requests.send(() =>
    createMessage(key, {
      body: "Start the copies once the checks pass.",
      delivery: "aside",
      target: "role:planner",
    })
  );
  await requests.send(() =>
    createMessage(key, { body: "Started.", in_reply_to: waiting.id }, as(PLANNER))
  );
  const long = await requests.send(() => createComment(key, { body: LONG_NOTE_BODY }));
  await requests.send(() =>
    createComment(key, { body: "Read to the end.", reply_to: long.id }, as(PLANNER))
  );
  const ordered = await requests.send(() =>
    createComment(key, { body: "The order of the replies, the oldest first." })
  );
  for (const [index, words] of ORDER_REPLIES.entries()) {
    await requests.send(() =>
      createComment(
        key,
        { body: words, reply_to: ordered.id },
        as(index === 1 ? REVIEWER : PLANNER)
      )
    );
  }
  const folded = await requests.send(() =>
    createComment(key, { body: "How long do the copies take?" })
  );
  for (let index = 0; index < 6; index += 1) {
    await requests.send(() =>
      createComment(
        key,
        { body: `Folded reply ${index + 1}: the hour holds.`, reply_to: folded.id },
        index % 2 === 0 ? as(PLANNER) : by(OTHER)
      )
    );
  }
  await requests.send(() => createComment(key, { body: "Read them all.", reply_to: folded.id }));
  const threads = await readBack(key, requests);
  return {
    key,
    records: {
      between: between.id,
      folded: folded.id,
      long: long.id,
      ordered: ordered.id,
      waiting: waiting.id,
    },
    requests: requests.count,
    searched,
    threads,
  };
}

/**
 * The deleted-and-changed row's two issues (plan line 102): on the first, two comments on the
 * spec's text, each with a reply, the block of `deleted` deleted and the words `changed` quotes
 * rewritten, each read back until its anchor is orphaned (`GONE-1`, `TEXT-4`); on the second,
 * `plainKey`, two comments on no text with the same replies, the same page with no anchored
 * thread.
 */
export async function seedGoneAndChanged(): Promise<{
  readonly changed: string;
  readonly deleted: string;
  readonly key: string;
  readonly plainKey: string;
  readonly requests: number;
}> {
  const requests = new Requests();
  const project = await requests.send(() => freshProject("Deleted and changed"));
  const issue = await requests.send(() =>
    createIssue({ force: true, project, spec: KIND_SPEC, title: "Deleted text and changed text" })
  );
  const key = issue.key;
  const spec = issue.primary_artifact_id ?? "";
  if (spec === "") throw new Error(`${key} holds no spec`);
  const deleted = await requests.send(() =>
    createComment(key, {
      anchor: { artifact: "spec", quote: "The first rule keeps the copies apart" },
      body: "Apart by key or by day?",
    })
  );
  const changed = await requests.send(() =>
    createComment(key, {
      anchor: { artifact: "spec", quote: "The second rule keeps the checks in order" },
      body: "In which order?",
    })
  );
  for (const root of [deleted, changed]) {
    await requests.send(() =>
      createComment(key, { body: "By key.", reply_to: root.id }, as(PLANNER))
    );
  }
  const block = await awaitAnchorBlock(deleted.id, requests);
  await requests.send(() =>
    editArtifact(
      spec,
      { ops: [{ block, op: "delete" }], summary: "The first rule goes" },
      as(PLANNER)
    )
  );
  // The changed text is a rewrite that runs past the anchor's edge, its sentence's full stop with
  // it: a replace whose match lies wholly inside an anchor writes its words inside that anchor and
  // keeps it (`docs/edits.go`'s `applyReplace`, `pmdoc.AnchorMarksCovering`, since #1501), so the
  // anchored words alone rewritten never read orphaned. Past the edge the anchor's whole text is
  // written over with no mark, and the anchor reads orphaned while its block stays (TEXT-4).
  await requests.send(() =>
    editArtifact(
      spec,
      {
        ops: [
          {
            find: "The second rule keeps the checks in order.",
            op: "replace",
            with: "The second rule keeps the checks in key order.",
          },
        ],
        summary: "The second rule changes",
      },
      as(PLANNER)
    )
  );
  await awaitOrphaned(deleted.id, requests);
  await awaitOrphaned(changed.id, requests);
  const plainKey = (
    await requests.send(() =>
      createIssue({ force: true, project, spec: KIND_SPEC, title: "Comments on no text" })
    )
  ).key;
  for (const body of ["Apart by key or by day?", "In which order?"]) {
    const root = await requests.send(() => createComment(plainKey, { body }));
    await requests.send(() =>
      createComment(plainKey, { body: "By key.", reply_to: root.id }, as(PLANNER))
    );
  }
  return { changed: changed.id, deleted: deleted.id, key, plainKey, requests: requests.count };
}

/** A message address older than the newest 200 replies. The issue also holds an unrelated
 * conversation of the same kind, so the outline's existing read of the whole conversation caches
 * both. In the quoted record, the addressed reply answers an omitted parent. That record also has
 * a foreign sibling and three omitted replies of its own. So its membership and count need the
 * already cached conversation, not the newest page's incomplete parent chain. `page` holds the
 * ids of the newest 200 replies, as their writes answered. */
export async function seedOldMessageAddress(kind: "thread" | "quote" | "note"): Promise<{
  readonly key: string;
  readonly thread: string;
  readonly record: string;
  readonly target: string;
  readonly foreign?: string;
  readonly page: readonly string[];
  readonly earlier: number;
  readonly replies: number;
}> {
  const { key } = await seedEmptyIssue();
  const reply = async (body: string, to: string, author: Actor) =>
    (await createMessage(key, { body, in_reply_to: to }, as(author))).id;
  const aside =
    kind === "note" ? {} : { delivery: "aside" as const, target: `session:${PLANNER.id}` };
  const unrelated = await createMessage(
    key,
    { body: "An unrelated conversation of the same issue.", ...aside },
    as(REVIEWER)
  );
  await reply("An unrelated reply stays in its own conversation.", unrelated.id, PLANNER);
  const root = await createMessage(
    key,
    {
      body: "The old address names this conversation.\n\nThe old quoted record starts here.",
      ...aside,
    },
    as(REVIEWER)
  );
  const quoted =
    kind !== "quote"
      ? undefined
      : await replyToMessageBlock(
          key,
          root.id,
          "b2",
          { body: "The actual old quote-root.", occurrence: 0, quote: "old quoted record" },
          as(PLANNER)
        );
  const record = quoted?.id ?? root.id;
  let foreign: string | undefined;
  let target: string;
  // The entry the newest 200 replies answer: the root of a thread or a note, and in the quoted
  // record the omitted parent of its addressed reply.
  let answered = root.id;
  if (quoted === undefined) {
    target = await reply("The old addressed reply.", record, REVIEWER);
    await reply("An omitted reply answers the old addressed reply.", target, PLANNER);
  } else {
    // The quote-root is the thread's reply 1, and these are its replies 2 to 6. The addressed
    // reply 5 answers the omitted parent 3. Reply 4 is a foreign sibling under the thread's root.
    await reply("Another omitted quote reply 1.", record, PLANNER);
    answered = await reply("An omitted parent of the addressed reply.", record, PLANNER);
    foreign = await reply("A foreign reply belongs to the first record.", root.id, REVIEWER);
    target = await reply("The old addressed reply.", answered, REVIEWER);
    await reply("Another omitted quote reply 2.", answered, PLANNER);
  }
  const page = await tenAtATime(200, (index) =>
    reply(`Bounded reply ${index + 1} of 200.`, answered, PLANNER)
  );
  return {
    earlier: quoted === undefined ? 1 : 3,
    foreign,
    key,
    page,
    record,
    replies: quoted === undefined ? 202 : 204,
    target,
    thread: root.id,
  };
}
