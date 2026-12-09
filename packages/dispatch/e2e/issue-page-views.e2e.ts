/** @stack real every row reads, on the real server, a tree of the largest real issues' counts that
 *  the seed writes through the API and waits on until the server's reads hold it; F1 to F6 have
 *  another session change or delete a node through the API while the page is open, so the live
 *  update and the refetch it starts must reach the page */
/*
 * INFRA-6968's browser rows: A1 to A29, A31 and A32 of the design's part 8 (A30 is in
 * `issue-page-acts.multiprocess.e2e.ts`) - the new issue page's
 * Conversation with its Outline and Contents, Spec, Verification, Plan and Decisions, at every
 * width, on a seed of the largest real issues' counts (`issue-page-views-seed.ts`), by touch or
 * with a mouse as each row names - F1 to F6 of check `c-focus` (plan Task 11's state table,
 * spec R4), where the focus goes when what holds it leaves, and B1 to B5 of check
 * `c-contents-back` (plan v22, fault (d)), where the browser's Back goes after a press of a
 * Contents entry (B1, B2) and of a line of a view's index (B3 to B5). Each row fails at this part's base on `main` on its own rule, but A10, A15,
 * A20, A16, F2, F4 and F6, and A17's row of a cold load of Threads or Dashboard, which guard what
 * the base already does; A17 is one row for each line of the design's part 3.3, and A28 is one
 * row for each line of part 5's table of the view row's counts.
 *
 * What these rows read
 * ====================
 *
 * Every role, name, `data-` attribute and address below is one the base does not draw, or draws
 * under another rule, with the design part that draws it. The build draws exactly these.
 *
 * - `button` "Outline" (`CONTROL_LABELS.outline`): the first control of the view row
 *   `[data-filter-row]` wherever the Contents pane does not stand, under every view, with its
 *   16 px icon and its word, which it keeps above about 322 px (parts 3.1 and 5). The base draws
 *   it below 1024 px on Conversation and the four filters, after the view control. Until the
 *   frame in which the row draws its controls (part 5) the row holds no control, this one
 *   included (A5 reads it in that frame).
 * - The view row's view controls (A28): the children of `[data-testid="issue-presets"]` - one
 *   toggle each of the seven views from 1280 px, the one control below it - each drawing its
 *   name and its count, nothing more (root R2, version 194), so each box is its words and the
 *   same padding, and the gaps between them are equal. The band the row stands in publishes its
 *   height as `--issue-view-row-height` on the document element, which A28 reads at every frame
 *   (`recordViewRow`, `e2e/issue-page-views.ts`) with each control's box and words. Threads'
 *   view draws one header line at its top, "N with new replies to you" (root R37, version 194),
 *   from the count its control draws.
 * - `button` "Filter", "Filter · <state word>" while a state is on, "Filter: <state word>" in its
 *   icon form: the view row's one Filter control, at its right end, at every width (part 5).
 * - `dialog` "Filter": the Filter control's menu, holding `searchbox` "Filter" (today's words
 *   box, b.1 #8) and one `radio` for each state, named by the state's word and then its count,
 *   and `radio` "All". Spec's states: Met, Not met, Unknown, No check. Verification's: Failed,
 *   No result, Out of date, Passed, Retracted, Cannot tell, Could not read, Met, Not met,
 *   Unknown (part 5). `t f` opens it with the caret in its words box at every width (part 3.3).
 * - `?state=<token>` on a view's address: the state the Filter menu has on, written by a press on
 *   a state and read at a load, as `?q=` holds the words. The tokens are the page's own:
 *   `NODE_STATE_WORDS.check`'s (`failed`, `unreadable`, ...) and a statement's (`met`,
 *   `not_met`, `unknown`, `no_check`) (part 5).
 * - The Contents pane `[data-testid="issue-contents"]` beside every view from 1024 px, 25 % of
 *   the window within 280 and 420 px and 280 px while Details is open, giving way to the Outline
 *   control while the column beside it would keep less than 600 px; the Outline sheet
 *   `[data-testid="issue-outline-sheet"]` from the screen's top (top 0), the whole screen below
 *   600 px and 400 px from the left over a shade from 600 to 1023 px. Each is one scroller from
 *   its head to its foot, and its head's control (Close, or Hide) is inside it (parts 3, 3.2).
 *   Under a view that draws none (Threads, Dashboard), the pane that has stood in the load stays
 *   in the document, by its own test id, out of the column's flow, with `visibility: hidden`,
 *   `content-visibility: hidden` and `inert`, its Contents landmark out of the accessibility tree
 *   and no node of it at the centre of its box (`elementFromPoint`); a cold load of either draws
 *   none at all (part 3.2). A press of a view that draws it shows it again with its scroll and its
 *   folds, drawn at the address the press shows: Decisions' index lists the parts the view's
 *   header counts there (`[data-index-part="count"]` beside `[data-decisions-header-part]`), and
 *   the current mark is on the line of the reader's place. `contentsPane` (`e2e/issue-page.ts`)
 *   is the pane that is shown.
 * - `button` "Hide" in the pane's head; the pane stays hidden across loads until the Outline
 *   control shows it again (parts 3, 3.3).
 * - The sections' heading lines in the pane and the sheet: `button`s with `aria-expanded` named
 *   "In short" (`CONTROL_LABELS.in_short`, in the pane from 1024 px), "Statements" (Spec's
 *   index), "Checks" (Verification's), "Parts" (Decisions') and "Contents"
 *   (`CONTROL_LABELS.contents`). Below 1024 px, and wherever the pane is hidden or gave way, In
 *   short stands above the view's first row, `[data-testid="issue-three-things"]` as the base
 *   marks it, under the same `button` "In short", which folds it for the load (parts 3.2, 5.2).
 * - `[data-index-entry="<group id>"]` on each entry of a view's index, a `link` to its group. A
 *   group id is a statement's node id (`<spec slug>#b-<block>`), `no-statement` for the checks
 *   that serve none, or a Decisions part's token (`open_questions`, `review`, `yours`, `others`,
 *   `agents`) (part 3.2).
 * - The current mark, `aria-selected="true"`, on the Contents entry of the row at the top of the
 *   content column, which the scroller keeps in view (part 3.2). The base marks the entry of the
 *   focused node.
 * - `[data-heading-line="<group id>"]`: the heading line under the view row, stuck to its bottom,
 *   naming the group whose rows are at the column's top: Conversation's first-level node (its
 *   node id), Spec's statement and Steps' step once its first line has scrolled above, and each
 *   Verification group's and Decisions part's own heading, which sticks while its group is on the
 *   screen. Inside it, `[data-heading-press]`, the `button` whose press opens the sheet or
 *   scrolls the pane to the group's entry (parts 5, 5.1, 5.2, 5.3, 5.5, 5.6).
 * - `[data-group="<group id>"]` around one Verification group (its heading, its checks, its pages'
 *   control and its last line) and one Decisions part (parts 5.3, 5.6).
 * - `button` "<n> more" in a group of more than 50 rows, which draws the next 50 (part 5, root
 *   R40); the covered statement's group's last line "83 checks of child issues, not drawn here",
 *   and its heading's counts "… 83 in child issues" (part 5.3).
 * - `[data-view-header]` on each view's header, which counts what the view holds:
 *   Verification's "150 checks of this issue · <n> of 44 statements covered"; Decisions' count of
 *   each part, each a `link` (parts 5, 5.3, 5.6).
 * - In a Spec statement's row, its state's word (Met, Not met, Unknown, No check) and its checks'
 *   `link` "143 checks (83 in child issues) · …" (part 5.2).
 * - `[data-decision-line="<decision's node id>"]` inside a statement's row, under its text, one
 *   for each decision that
 *   shaped it, focusable, holding who decided, the question, the answer's first sentence in
 *   quotes or "chose" and the option, an agent's first line, "Unsure", the state's word, the day,
 *   "Changed since", "Author unknown" and the link "whole answer" or "whole decision"; its focus
 *   draws the whole answer or the agent's whole text under it (part 5.2).
 * - In each row of Plan's chart, at every width, `[data-plan-label]` on its one-line label and
 *   `[data-plan-track]` on its track cell, at most 16 characters ("No estimate", "after 12",
 *   an issue's key); no dashed box (part 5.5).
 * - `[data-other-parents]`: the one line of links of a row's other parents, "Also under …",
 *   which wraps (part 5.1); a statement is named by its number alone, its first words in the
 *   link's accessible name, and a parent with no number by its chip name. Each link stands on its
 *   own, so by touch A1 reads it as a target of part 4's last row, as it reads the links of
 *   `STANDALONE_LINKS` (`e2e/issue-page-views.ts`): the chips of a row's trail, Decisions' header
 *   counts, a check's "Also serves", the statements an opened chart row serves and the statement
 *   a step's line under Plan's Steps names. A link inside the words of a node, an answer or a
 *   decision's line is left as it is (`IN_A_SENTENCE`). A link that stands on its own adds no
 *   height beyond its words: A1 by touch and A2 with a mouse hold its box to the larger of the
 *   page's control height and its words' own line boxes, and each of those line boxes clear of
 *   the other targets of its row, its kind tag among them (`heightFailures`, `LinkWords`). A22
 *   reads the squares of the seven other parents of one step (no two overlap, at most two lines
 *   at 390 px) and, on the seed's check of four statements drawn under its first, the link that
 *   names its second statement by its number, the statement's first words in its accessible
 *   name, its square clear of the row's other targets; no decision under two questions, which
 *   `main`'s model cannot hold since `e8ab7618` (design part 2); and, in Steps by touch, the link
 *   of the seed's step whose statement's first line wraps past two lines (`WRAPPING_WORDS`).
 * - Conversation: every level drawn at every width, a child's words at least 16 px right of its
 *   parent's (24 px in a column of 480 px or more), and `button` "Fold" or "Unfold"
 *   (`CONTROL_LABELS.fold`, `unfold`) on every row that holds rows (part 5.1).
 * - The 44 px hit area of part 4: `elementFromPoint` at each corner of the 44 px square centred
 *   on a control, 1 px inside, answers the control, by touch; a list line (a Contents or index
 *   entry, a menu item, a Filter state, a chart row, a row of In short `[data-brief-row]`) is
 *   32 px with a mouse and 44 px by touch. With a layer open over the page - the Outline sheet,
 *   the view menu, the Filter menu - A1 and A2 read that layer's controls and lines alone.
 * - The address a press of a Contents entry writes (B1 by touch from the Outline sheet at
 *   390×844, B2 with a mouse from the pane at 1440×900; plan v22, check `c-contents-back`): one
 *   history entry, pushed, whose address names the entry's node in a form the page reads
 *   (`issue-address.ts`'s `issueAddress`; for a thread, the item its own id names, as
 *   `?comment=<id>` does), so the browser's Back comes back to the issue's Conversation at the
 *   address and the focused row of before the press, and Forward to the entry's. The base's
 *   press focuses the node and writes no entry, so its Back leaves the issue. A press of a line
 *   of a view's index writes one too (B3 to B5 by touch from the Outline sheet at 390×844): the
 *   address of the line's group - a statement's `#b-` block on the Spec view's own address (B3),
 *   a part of Decisions' fixed `#part-<part>` (B4), Verification's `#no-statement` (B5) - so Back
 *   keeps the reader on the view at the place of before the press, and Forward brings the group
 *   to the column's top by an address that names it, which a cold load of it lands on too (A17).
 * - Where Back leaves the reader once something changed (B10 to B13, check `c-contents-back`,
 *   the design's part 3.3 at version 98): the row the focus is in, by its node and the group
 *   `[data-group]` it is drawn in, a check drawn under two statements being two drawings, and its
 *   top on the screen, against the reader's row at the press; another session's writes through
 *   the API while the reader is at the entry (`e2e/issue-page-back.ts`); the pane's Hide, a
 *   row's `button` "Fold", Contents' `button` "Focus branch" and its `aria-pressed`, Decisions'
 *   foot `[data-decisions-foot] button` and its `aria-expanded`, a check's own facts
 *   `[data-node-body]` and its row's `aria-expanded`, `?q=` and `?state=`; and, with the Outline
 *   sheet open at Back, each focus a row takes while the sheet stands open.
 *
 * What these rows read that the base draws, which the build keeps: `[data-issue-page]`,
 * `[data-filter-row]`, `[data-node-row]` with `data-node-id`, `data-node-type`, `aria-level` and
 * `data-node-state`, `[data-node-words]`, `[data-node-chip]`, the tree named "Issue tree",
 * `[data-contents-entry]` and `[data-contents-line]`, the view bodies `[data-spec-body]`,
 * `[data-verification-body]`, `[data-plan-body]` and `[data-decisions-body]`, a check's
 * `[data-verification-check-words]` that opens its facts, the facts' `dl` of `dt` and `dd` and
 * the command `[data-node-command]`, `[data-plan-chart]`, `[data-plan-link]` on each line of what
 * a step needs, `button` "Steps", `[data-page-chrome]`, the view control `button[aria-haspopup=
 * "menu"]` below 1280 px and the toggles above (`pickPreset`), Close in the sheet's head, a
 * focused row's line of acts `[data-row-acts]` and each act `[data-row-act]` (A24), a cut's
 * control `[data-node-more]`, which A25 reads the absence of, and the rail
 * `[data-testid="icon-rail"]` (A26); for the focus rows, the header's Approve and its document's
 * chip `[data-approval-artifact]` (`approval-chip-box.ts`), a Decisions part
 * `[data-decisions-part]` (read beside the build's `[data-group]`) and its entries' Keep
 * `button[data-row-action="keep"]`, and a failed read's line `[data-failed-read]` with its Retry
 * inside Verification's `[data-verification-unreadable="<read>"]`; for B1 and B2, the Outline
 * control below 1024 px, the Outline sheet and the pane by the test ids above, which the base
 * draws on Conversation too, a press on `[data-contents-entry]`, the row whose focus
 * `?comment=<id>` lands on, and `history.length`.
 *
 * The inventory (A16). The recorder row, which runs only under `RECORD_VIEWS_INVENTORY=1`, reads
 * each state of `INVENTORY_STATES` at 390×844 and 1440×900 and prints one JSON document between
 * `VIEWS-INVENTORY-BEGIN` and `VIEWS-INVENTORY-END`, with the commit it read (`git rev-parse
 * HEAD`) in its header, and writes it under the row's output directory too: a Job keeps no file,
 * and the fixture is written from the log. The check row always reads the base's fixture,
 * `fixtures/issue-page-views-inventory.json`. It also reads `fixtures/issue-page-views-inventory-
 * n.json` when the checkout holds N's `web/src/features/issue-page/VersionControl.tsx`.
 * N's stock nine logical states observe the Version trigger alone. The version picker, Name
 * version and Copy reference remain covered by N's `e2e/issue-page-n-documents.ts` rows.
 *
 * The first screen (A29; root R43, design part 3.4, plan Task 12). It slows the processor four
 * times (`withSlowedProcessor`) and reads the page's own recorder (`recordActs`,
 * `e2e/issue-page-views.ts`): the frame whose DOM first held the view row's controls and the
 * view's first rows in the viewport, the frame after it that had them on the screen, the `longtask`
 * and `layout-shift` entries and the rows' tops. A30, which compares the acts' times with the
 * base's (check `c-acts`), is in `e2e/issue-page-acts.multiprocess.e2e.ts`; it reads only marks
 * that `main` draws as well, and takes its acts through `takeActs` of `e2e/issue-page-views.ts`.
 */

import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import { readFile, writeFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import {
  type ConsoleMessage,
  expect,
  type Locator,
  type Page,
  type WebSocket as PageSocket,
  type Route,
  test,
} from "@playwright/test";
import { agentRoleWord } from "../web/src/features/issue-page/agent-role";
import { drawnLine, firstLineOf } from "../web/src/features/issue-page/first-line";
import { issueAddress, presetPath } from "../web/src/features/issue-page/issue-address";
import { shortDay } from "../web/src/features/issue-page/node-time";
import {
  CONTROL_LABELS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  PLAN_WORDS,
  PRESET_NAMES,
  SPEC_WORDS,
  VERIFICATION_WORDS,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { parseIssuePath } from "../web/src/features/refs/page-routes";
import { compareTimestamps } from "../web/src/lib/timestamps";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  editArtifact,
  editAsk,
  getAsk,
  getIssueDecisions,
  listComments,
  listMyReplies,
  patchIssue,
  requestApproval,
  reviewArtifact,
} from "./api";
import { expectTimeout } from "./expect-timeout";
import { asPlanner, PLANNER, PLANNER_TITLE } from "./issue-layout-seed-support";
import {
  checkBlockId,
  planTaskBlockId,
  requirementBlockId,
  specBlockRef,
} from "./issue-layout-seed-text";
import {
  closeDetails,
  contentsPane,
  expectRowsDrawn,
  gotoIssue,
  issuePage,
  openDetails,
  outlineSheet,
  presetChooser,
  presetMenu,
} from "./issue-page";
import {
  answerAsOther,
  askQuestions,
  type BlockPlace,
  blockOf,
  commentAsOther,
  type Drawing,
  drawingName,
  drawnCount,
  firstDrawing,
  landingFailure,
  type OwnRows,
  offScreen,
  ownRows,
  type Placed,
  pitchOf,
  pressRow,
  questionNode,
  type RowsReading,
  readRows,
  recordPass,
  rowsOfGroup,
  sameDrawing,
  scrollPast,
  type Written,
  watchFocusBehindSheet,
  writeChecks,
  writeDecisions,
  writeStatements,
} from "./issue-page-back";
import { focusedNodeId, pickPreset } from "./issue-page-i";
import { threadsView } from "./issue-page-threads";
import { TYPEFACE, typefaceStatuses } from "./issue-page-typeface";
import {
  ACTS_SIZES,
  boxFailures,
  type ControlTarget,
  contentsEntry,
  controlTargets,
  DESKTOP,
  decisionGaps,
  drawnNeedLines,
  drawnStatementsAndChecks,
  EVERY_SIZE,
  entryLines,
  everyFilterControl,
  factsReading,
  filterControl,
  filterMenu,
  findLastWord,
  firstDrawn,
  framesAfterTypeface,
  framesFromMark,
  group,
  headingLine,
  headingReading,
  headingsInView,
  heightFailures,
  hideControl,
  holdReads,
  INVENTORY_STATES,
  indentPairs,
  indexEntry,
  inShort,
  LANDSCAPE_TABLET,
  landingFailures,
  lastRowFrame,
  listLines,
  loadCold,
  loadFailures,
  MOUSE_SIZES,
  markViewRow,
  mergeInventories,
  moveFailures,
  NO_STATEMENT_GROUP,
  notCarried,
  openView,
  otherParentLinks,
  otherParentsLines,
  outlineControl,
  PART_SIX_PRESSES,
  type PageReading,
  PHONE,
  pressChord,
  type RowFrame,
  readInventory,
  readViewControl,
  recordActs,
  recordViewRow,
  rowEdges,
  rowOf,
  rowStood,
  rowsWithoutFold,
  SECTIONS,
  SEED_ROWS_MS,
  STANDALONE_LINKS,
  STATE_WORDS,
  type StatedLineReading,
  type StateInventory,
  scrollDocumentTo,
  scrollersOf,
  scrollRoom,
  scrollRowToTop,
  sectionHeading,
  settleAfter,
  settledChart,
  settledTop,
  shownEntries,
  sidewaysRoom,
  sizeName,
  stateChoice,
  statedLineReadings,
  stateKey,
  stillFailures,
  stuckBands,
  TOUCH_SIZES,
  tallStandings,
  textBoxCount,
  threadsHeaderCounts,
  turnWheel,
  VIEW_BODIES,
  VIEWS,
  type View,
  type ViewSize,
  type ViewsInventory,
  viewControlsOf,
  viewHeader,
  viewRow,
  viewRowReading,
  viewRowRecord,
  viewRowWidths,
  withSlowedProcessor,
  withViews,
  wordChanges,
  wordsBox,
  wordsOf,
} from "./issue-page-views";
import {
  checkWords,
  DECISIONS,
  expectSeedRead,
  type FocusIssue,
  HASH_OPENING,
  LANDING_QUESTION,
  LANDING_QUESTION_REWORDED,
  LONG_COMMENT_LAST_WORD,
  LONG_DECISION_LAST_WORD,
  LONG_LAST_WORD,
  OTHER_PERSON,
  SECOND_READER,
  statementWords,
  VIEWS_PROJECT,
  VIEWS_READER,
  VIEWS_SIZES,
  type ViewsSeed,
  viewsSeedOnce,
  WORD_ENDS_OPENING,
  WRAPPING_WORDS,
  writeFocusIssue,
  writeViewsCopy,
} from "./issue-page-views-seed";
import { settledState, settledValue } from "./settled";
import { touchDrag } from "./touch";
import { expectLoadSettled, watchApiRequests } from "./traffic";

// The rows share one seed of the design's part 2 sizes, which costs minutes to write
// (`issue-page-views-seed.ts`'s head says why it is written in a `beforeAll`). The file sets no
// mode: a `describe` that runs in `serial` or `default` mode is one unit of the sharded lane,
// and these rows take about half an hour, more than a leg's guard holds
// (.github/workflows/dispatch-browser.yaml). Under a `beforeAll`, Playwright 1.64.1 packs a
// fully parallel file's rows into one group for each worker (`createTestGroups`,
// playwright/lib/runner/index.js:2421-2423 and :2443-2450), and a worker runs its group's rows
// in turn, so each group reads the seed, or writes it, once, and no row of another file empties
// its database between two rows of the group.

// The trace keeps the config's mode, its screenshots and its sources, and takes no snapshot.
// The trace takes a snapshot of the whole DOM at each call of a row: a seed of 2,244 rows makes
// each snapshot a walk of every row, and a wait that polls the page calls `page.evaluate` every
// 100 to 500 ms. A profile of a cold load of the seed's Conversation in a builds Job (4 CPUs, at
// 2cb39720) gave Playwright's `captureSnapshot` 16.6 s of the load's 33 s at 1440 px and 29.6 s
// of 52.5 s at 390 px, more than the page's own work, so the rows timed the trace and the chunks
// of rows waited behind it. A failure keeps its screenshots and Playwright's `error-context.md`.
test.use({ trace: { mode: "retain-on-first-failure", snapshots: false } });

let written: ViewsSeed | undefined;

test.beforeAll(async () => {
  // The whole seed of part 2 through the API, results and comments included, waited on until
  // each check stands as seeded; a worker that finds it whole reads it in seconds.
  test.setTimeout(1_200_000);
  written = await viewsSeedOnce();
});

function seeded(): ViewsSeed {
  return expectSeedRead(written);
}

/** What A1 and A2 read in each state: every control of part 4's first row, every list line, and
 *  each menu the design draws that the page does not, which the row names among its failures. */
interface ControlsRead {
  /** Each control and link that stands on its own (`controlTargets`), with the state it was read
   *  in. */
  readonly controls: (ControlTarget & { readonly state: string })[];
  readonly lines: { readonly height: number; readonly line: string; readonly state: string }[];
  readonly missing: string[];
}

/** The layers A1's states open over the page, each of which covers the page's controls under it:
 *  the Outline sheet below 1024 px, and the view menu below 1280 px and the Filter menu, each the
 *  shared display menu's dialog, the view menu's named as the row is (`presetMenu`). */
const LAYERS = {
  filter: '[role="dialog"]',
  menu: `[role="dialog"][aria-label="${CONTROL_LABELS.presets}"]`,
  sheet: '[data-testid="issue-outline-sheet"]',
} as const;

/** The state A1 and A2 read the box at the foot of Conversation in, with the caret in it, and the
 *  words of its two controls of part 4's first row: Send, and the Question chip (a kind's chip,
 *  with Comment beside it). Each is drawn 28 px tall with a mouse and 36 px by touch, with a 44 px
 *  hit area by touch (part 4; the architect's answer, point 3). */
const COMPOSER_STATE = "Conversation's box with the caret in it";
const COMPOSER_CONTROLS = [CONTROL_LABELS.send, CONTROL_LABELS.composer_question] as const;

/** Whether `one`, as `controlTargets` reads it, is one of the box's two: a control inside the box
 *  (`[data-issue-composer]`) named by one of their words. The Question chip draws its mark, "?",
 *  before its word, so its name is "?Question" and the word is looked for in the name, not at its
 *  start. */
function isComposerControl(one: { readonly composer: boolean; readonly control: string }): boolean {
  return one.composer && COMPOSER_CONTROLS.some((word) => one.control.includes(word));
}

/** Reads every control and list line of A1's states at `size`: Conversation with the pane or the
 *  Outline sheet open, Spec, Verification with a check's facts open, Plan's chart and Steps,
 *  Decisions, and the view menu and the Filter menu each of them opens. In a state with a layer
 *  open, only the layer's own controls and lines are read: the layer covers the page's controls
 *  under it, so an `elementFromPoint` at their corners answers the layer, and each of them is read
 *  in the state the layer opened from, which draws the same page without it. */
async function readEveryControl(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize
): Promise<ControlsRead> {
  const read: ControlsRead = { controls: [], lines: [], missing: [] };
  const take = async (state: string, layer?: string, withLines = true) => {
    const controls = await controlTargets(page, layer === undefined ? undefined : [layer]);
    // A chart row opened in place is one line of a list that is taller than the list's line: the
    // state that opens one reads its controls alone, and the state before it its lines.
    const lines = withLines ? await listLines(page, layer) : [];
    // A menu holds lines of its list (part 4's fourth row) and no control of the first; the
    // Filter menu holds its words box (part 4's third row) too, and Conversation's, which has no
    // state to offer (part 5), holds that box alone, so a text box counts as what stands there.
    const boxes = layer === undefined ? 0 : await textBoxCount(page, layer);
    expect(
      controls.length + lines.length + boxes,
      `no control of part 4's first row, no text box and no list line stands in ${state} at ${sizeName(size)}`
    ).toBeGreaterThan(0);
    read.controls.push(...controls.map((control) => ({ ...control, state })));
    read.lines.push(...lines.map((line) => ({ ...line, state })));
  };
  const menus = async (view: View) => {
    if (size.width < 1280) {
      const chooser = presetChooser(page);
      await expect(chooser, `the view row draws no view control at ${sizeName(size)}`).toHaveCount(
        1
      );
      await chooser.click();
      await expect(presetMenu(page), `the view menu did not open on ${view}`).toBeVisible();
      await take(`${view}'s view menu`, LAYERS.menu);
      await page.keyboard.press("Escape");
      await expect(presetMenu(page)).toHaveCount(0);
    }
    // The Filter control is part 5's; where the page draws none, the row names it and reads the
    // heights of every other state rather than stopping at the first view.
    const filter = await settledState(`${view}'s Filter control`, [
      ["drawn", filterControl(page)],
      ["none", viewRow(page)],
    ]);
    if (filter === "none") {
      read.missing.push(`${sizeName(size)}, ${view}: the view row draws no Filter control to open`);
      return;
    }
    await filterControl(page).click();
    await expect(filterMenu(page), `the Filter menu did not open on ${view}`).toBeVisible();
    await take(`${view}'s Filter menu`, LAYERS.filter);
    await page.keyboard.press("Escape");
    await expect(filterMenu(page)).toHaveCount(0);
  };
  /** Notes in `read.missing` each of `wanted` that no control read in `state` is, so that a read
   *  which finds nothing of what part 4 names does not pass for one that found it fine. */
  const requireRead = (
    state: string,
    what: string,
    found: (one: ControlsRead["controls"][number]) => boolean
  ) => {
    if (!read.controls.some((one) => one.state === state && found(one))) {
      read.missing.push(`${sizeName(size)}, ${state}: A1 and A2 read no ${what}`);
    }
  };
  await openView(page, seed, "conversation");
  if (size.width >= 1024)
    await expect(contentsPane(page), `the pane does not stand at ${sizeName(size)}`).toBeVisible();
  await take("Conversation");
  // The box at the foot of Conversation: its Send and its Question chip are controls of part 4's
  // first row. By touch below 761 px a kind's chip stands only once the box holds the caret
  // (`pageComposer.chip`), so the caret is put in it for the read, and the page's control height
  // and hit area are read on both.
  await page.locator("[data-issue-composer] textarea").first().focus();
  await take(COMPOSER_STATE);
  for (const word of COMPOSER_CONTROLS) {
    requireRead(
      COMPOSER_STATE,
      `control named "${word}", a control of the box at the foot of Conversation`,
      (one) => one.composer && one.control.includes(word)
    );
  }
  await page.locator("[data-issue-composer] textarea").first().blur();
  // Each group of links that stands on its own, in a state that draws one (part 4's last row): a
  // row's other parents and the chips of a row's trail in Conversation.
  requireRead(
    "Conversation",
    "link of a chip in a row's trail, or of a row's other parents",
    (one) => one.link === "chip"
  );
  if (size.width < 1024) {
    await outlineControl(page).click();
    await expect(
      outlineSheet(page),
      `the Outline sheet did not open at ${sizeName(size)}`
    ).toBeVisible();
    await take("the Outline sheet", LAYERS.sheet);
    await page.keyboard.press("Escape");
    await expect(outlineSheet(page)).toHaveCount(0);
  }
  await menus("conversation");
  await openView(page, seed, "spec");
  await take("Spec");
  await menus("spec");
  await openView(page, seed, "verification");
  requireRead("Spec", "link", () => true);
  const words = rowOf(page, seed.command).locator("[data-verification-check-words]").first();
  await expect(words, "the long command's check draws no words to press").toHaveCount(1);
  await settleAfter(page, () => words.click());
  await take("Verification with a check's facts open");
  requireRead(
    "Verification with a check's facts open",
    'link of a check\'s "Also serves"',
    (one) => one.link === "also-serves"
  );
  await menus("verification");
  await openView(page, seed, "plan");
  await take("Plan's chart");
  // A press on a chart row opens it in place, with the statements it serves as links.
  const opened = page.locator(
    `[data-issue-page] [data-plan-chart] [data-node-row][data-node-id="${seed.needing}"]`
  );
  await expect(opened, "Plan's chart draws no row of the step that needs another").toHaveCount(1);
  await settleAfter(page, () => opened.click());
  await take("Plan's chart with a step opened", undefined, false);
  requireRead(
    "Plan's chart with a step opened",
    "link of a statement the opened chart row serves",
    (one) => one.link === "serves"
  );
  await settleAfter(page, () =>
    issuePage(page).getByRole("button", { exact: true, name: PLAN_WORDS.steps }).click()
  );
  await take("Plan's Steps");
  requireRead(
    "Plan's Steps",
    "link of the statement a step's line names",
    (one) => one.link === "parent"
  );
  await menus("plan");
  await openView(page, seed, "decisions");
  await take("Decisions");
  requireRead("Decisions", "count of Decisions' header", (one) => one.link === "count");
  await menus("decisions");
  return read;
}

/**
 * The controls of a focused row's line of acts (`[data-row-act]`, `[data-row-copy]`: Reply, Copy
 * reference) as A1 reads them with the line held above the box at the foot: how many there are,
 * and each corner of the 44 px square centred on each, 1 px inside, at which `elementFromPoint`
 * answers neither the control nor a node inside it (as `controlTargets` reads every other
 * control). The line stands just above the box (A24), and the bottom 4 px of each square stood
 * under the box when the line's foot was the control's own.
 */
function heldLineCorners(row: Locator): Promise<{ controls: number; missed: readonly string[] }> {
  return settledValue("the corners of the held line's controls", () =>
    row.evaluate((element) => {
      const missed: string[] = [];
      const controls = [
        ...element.querySelectorAll<HTMLElement>(
          "[data-row-acts] [data-row-act], [data-row-acts] [data-row-copy]"
        ),
      ];
      for (const control of controls) {
        const box = control.getBoundingClientRect();
        const x = box.left + box.width / 2;
        const y = box.top + box.height / 2;
        for (const [corner, cx, cy] of [
          ["top left", x - 21, y - 21],
          ["top right", x + 21, y - 21],
          ["bottom left", x - 21, y + 21],
          ["bottom right", x + 21, y + 21],
        ] as const) {
          const hit = document.elementFromPoint(cx, cy);
          if (hit === null || !control.contains(hit)) {
            missed.push(`"${(control.textContent ?? "").trim()}" ${corner}`);
          }
        }
      }
      return { controls: controls.length, missed };
    })
  );
}

// SLOW(>=2s): the views seed, then at four sizes eight loads of the page, each of its menus
// opened, and every control brought on screen and measured.
test("A1 by touch, every control of part 4's first row is at most 36 px tall and its 44 px square is its own @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of TOUCH_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      const read = await readEveryControl(page, seed, size);
      failures.push(...read.missing);
      for (const one of read.controls) {
        for (const failure of heightFailures(one, 36))
          failures.push(`${sizeName(size)}, ${one.state}: ${failure}`);
        // The box's Send and Question chip are drawn at the page's control height, 36 px by
        // touch, and not under it: the preview read them 24 px tall with a mouse at 1440.
        if (one.state === COMPOSER_STATE && isComposerControl(one) && one.height < 35.5)
          failures.push(
            `${sizeName(size)}, ${one.state}: ${one.control} is ${one.height} px tall, not the page's 36 px by touch`
          );
        if (one.missed.length > 0) {
          failures.push(
            `${sizeName(size)}, ${one.state}: ${one.control} has no hit area at its ${one.missed.join(", ")}`
          );
        }
      }
      // The line of acts of a focused row taller than the screen is held above the box at the
      // foot, and the whole 44 px square of each control stands clear of the box (part 4).
      await openView(page, seed, "conversation");
      const long = rowOf(page, seed.comments.mine).first();
      await expect(
        long,
        `Conversation draws no row of the reader's long thread at ${sizeName(size)}`
      ).toHaveCount(1);
      await long.focus();
      const held = await heldLineCorners(long);
      if (held.controls === 0)
        failures.push(
          `${sizeName(size)}: the focused long row draws no control in its line of acts`
        );
      for (const corner of held.missed) {
        failures.push(`${sizeName(size)}, the held line of acts: ${corner} has no hit area`);
      }
    });
  }
  // The architect's ruling 7: the Filter menu takes the height its lines need, to the room
  // between its trigger and the screen's foot less 8 px. With the view row at the top of the
  // screen at 390×844 by touch, it shows its words box, All and all ten of Verification's states,
  // with nothing scrolled inside it.
  await withViews(browser, seed, PHONE, async (page) => {
    await openView(page, seed, "verification");
    await scrollDocumentTo(page, (await scrollRoom(page)) / 2);
    await settleAfter(page, () => filterControl(page).click());
    await expect(filterMenu(page), "the Filter menu did not open at 390×844").toBeVisible();
    const menu = await settledValue("the Filter menu's box", () =>
      filterMenu(page).evaluate((box) => ({
        bottom: Math.round(box.getBoundingClientRect().bottom),
        rowBottom: Math.round(
          document.querySelector("[data-filter-row]")?.getBoundingClientRect().bottom ?? 0
        ),
        scrolls: box.scrollHeight > box.clientHeight + 1,
        window: window.innerHeight,
      }))
    );
    if (menu.rowBottom > menu.window / 4)
      failures.push(
        `390×844: the view row is not at the top of the screen: ${JSON.stringify(menu)}`
      );
    if (menu.scrolls || menu.bottom > menu.window - 8 + 1)
      failures.push(
        `390×844: the Filter menu scrolls inside or runs past the screen's foot less 8 px: ${JSON.stringify(menu)}`
      );
    for (const [name, line] of [
      ["its words box", wordsBox(page)],
      ...[VERIFICATION_WORDS.all, ...STATE_WORDS.verification].map(
        (word) => [`"${word}"`, stateChoice(page, word)] as const
      ),
    ] as const) {
      await expect(
        line,
        `390×844: the Filter menu does not show ${name} whole on the screen`
      ).toBeInViewport({ ratio: 1 });
    }
  });
  expect(
    failures,
    `controls over 36 px tall or without their 44 px hit area, links taller than their words or with words under another target, or a Filter menu cut short:\n${failures.join("\n")}`
  ).toEqual([]);
});

// SLOW(>=2s): the views seed, then at three sizes eight loads of the page, each of its menus
// opened, and every control and list line brought on screen and measured.
test("A2 with a mouse, every control is at most 28 px tall and a list line at most 32 px @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of MOUSE_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      const read = await readEveryControl(page, seed, size);
      failures.push(...read.missing);
      for (const one of read.controls) {
        for (const failure of heightFailures(one, 28))
          failures.push(`${sizeName(size)}, ${one.state}: ${failure}`);
        // The box's Send and Question chip are drawn at the page's control height, 28 px with a
        // mouse, and not under it: the preview read them 24 px tall at 1440.
        if (one.state === COMPOSER_STATE && isComposerControl(one) && one.height < 27.5)
          failures.push(
            `${sizeName(size)}, ${one.state}: ${one.control} is ${one.height} px tall, not the page's 28 px with a mouse`
          );
      }
      for (const line of read.lines) {
        if (line.height > 32)
          failures.push(
            `${sizeName(size)}, ${line.state}: the list line ${line.line} is ${line.height} px tall`
          );
      }
    });
  }
  expect(
    failures,
    `controls over 28 px, links taller than their words or with words under another target, or list lines over 32 px:\n${failures.join("\n")}`
  ).toEqual([]);
});

/** The Contents pane where it stands, else the Outline sheet opened by the Outline control, with
 *  the name of its head's control. */
async function outlineScope(page: Page, size: ViewSize): Promise<{ head: string; scope: Locator }> {
  if (size.width >= 1024) {
    await expect(contentsPane(page), `the pane does not stand at ${sizeName(size)}`).toBeVisible();
    return { head: "Hide", scope: contentsPane(page) };
  }
  await expect(
    outlineControl(page),
    `the view row draws no Outline control at ${sizeName(size)}`
  ).toBeVisible();
  await settleAfter(page, () => outlineControl(page).click());
  await expect(
    outlineSheet(page),
    `the Outline sheet did not open at ${sizeName(size)}`
  ).toBeVisible();
  return { head: CONTROL_LABELS.close, scope: outlineSheet(page) };
}

// SLOW(>=2s): the views seed, then at four sizes by touch Conversation loaded, its pane read or
// its sheet opened, and each control inside a Contents entry that holds others brought on screen
// and measured. A1 reads no control inside a line of a list (`LIST_LINES`), so it never reads the
// fold control a Contents entry that holds others draws inside its line. Part 4 gives a line of
// a list one target, the line, with no second target in its height, and a row's fold control a
// 36 px box with a 44 px hit area centred on it, by touch: the row passes where such an entry
// draws no control of its own, or where each control it draws has its own 44 px square. The
// tester read, on the preview's copy of INFRA-481 at ca42139b, a fold control 16 by 36 px with no
// hit area inside each such 44 px entry, in the sheet at 390 and 900 px and in the pane at
// 1024 px, whose 44 px square met nothing at its left corners and the entry's own words at its
// right ones.
test("A1 by touch, a Contents entry that holds others draws no second target in its line, or one at most 36 px tall whose 44 px square is its own, in the sheet and the pane @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of TOUCH_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      await openView(page, seed, "conversation");
      const { scope } = await outlineScope(page, size);
      // One read is the state: openView and outlineScope wait until the outline and its list have drawn every row.
      const read = await scope.evaluate(async (root) => {
        const out: { entry: string; height: number; missed: string[] }[] = [];
        const holders = [
          ...root.querySelectorAll<HTMLElement>("[data-contents-entry][aria-expanded]"),
        ].filter((entry) => entry.checkVisibility({ visibilityProperty: true }));
        const folds = holders.flatMap((entry) =>
          [...entry.querySelectorAll<HTMLElement>("button, a[href], input")].filter(
            (control) => control.closest("[data-contents-entry]") === entry
          )
        );
        for (const fold of folds) {
          if (!fold.checkVisibility({ visibilityProperty: true })) continue;
          fold.scrollIntoView({ block: "center", inline: "nearest" });
          for (let frame = 0; frame < 2; frame += 1) {
            const drawn = Promise.withResolvers<void>();
            requestAnimationFrame(() => drawn.resolve());
            await drawn.promise;
          }
          const box = fold.getBoundingClientRect();
          if (box.width === 0 || box.height === 0) continue;
          const x = box.left + box.width / 2;
          const y = box.top + box.height / 2;
          const missed: string[] = [];
          for (const [corner, cx, cy] of [
            ["top left", x - 21, y - 21],
            ["top right", x + 21, y - 21],
            ["bottom left", x - 21, y + 21],
            ["bottom right", x + 21, y + 21],
          ] as const) {
            const hit = document.elementFromPoint(cx, cy);
            if (hit !== null && (hit === fold || fold.contains(hit))) continue;
            missed.push(
              `${corner} (${hit === null ? "nothing" : `${hit.tagName.toLowerCase()} "${(hit.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 30)}"`})`
            );
          }
          const entry = fold.closest<HTMLElement>("[data-contents-entry]");
          out.push({
            entry: `${fold.getAttribute("aria-label") ?? "a control"} of "${(entry?.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40)}"`,
            height: Math.round(box.height * 10) / 10,
            missed,
          });
        }
        return { controls: out, holders: holders.length };
      });
      if (read.holders === 0)
        failures.push(
          `${sizeName(size)}: the Contents list draws no entry that holds others, so nothing was read`
        );
      for (const one of read.controls) {
        if (one.height > 36)
          failures.push(`${sizeName(size)}: the ${one.entry} is ${one.height} px tall`);
        if (one.missed.length > 0)
          failures.push(
            `${sizeName(size)}: the ${one.entry} has no hit area at its ${one.missed.join(", ")}`
          );
      }
    });
  }
  expect(
    failures,
    `Contents fold controls over 36 px tall or without their 44 px hit area:\n${failures.join("\n")}`
  ).toEqual([]);
});

/** A3's sizes, each with the entries its pane or sheet shows at least under one section heading
 *  (A3's number for the size). */
const A3_SIZES: readonly (readonly [ViewSize, number])[] = [
  [PHONE, 15],
  [{ height: 1024, touch: true, width: 768 }, 20],
  [{ height: 768, touch: true, width: 1024 }, 11],
  [DESKTOP, 20],
];

/**
 * The entries the pane or the sheet shows at least where `headings` section heading lines stand
 * in view: A3's number for the size less one for each heading past the first (part 3.2, the
 * architect's answer, dispatch://INFRA-6968/comment/e623c34c-4397-45e9-b182-6f82cd129200, point
 * 1). Under a view whose index is short, the index's heading and Contents' both stand in view,
 * and the reader keeps the name of each section, so the pane holds one line fewer: 10 on
 * Decisions at 1024×768 by touch, 19 on INFRA-481's Verification and Decisions at 1440×900.
 * The bound is read for every view and every size from the headings the pane or the sheet draws
 * in view, so a pane that holds one line fewer than it gives fails the row.
 */
function entriesBound(least: number, headings: number): number {
  return least - Math.max(0, headings - 1);
}

// SLOW(>=2s): the views seed, then at four sizes three loads of the page, the sheet opened or
// the pane read, and every entry and scroller of it read.
test("A3 the pane or the sheet is one scroller and shows its entries whole, the current one among them @views", async ({
  browser,
}) => {
  test.setTimeout(900_000);
  const seed = seeded();
  for (const [size, least] of A3_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      for (const [place, comment] of [
        ["near the list's start", seed.comments.early],
        ["near the list's end", seed.comments.late],
      ] as const) {
        await openView(page, seed, "conversation", { search: `?comment=${comment}` });
        const { head, scope } = await outlineScope(page, size);
        const scrollers = await scrollersOf(scope, head);
        expect(
          scrollers.filter((one) => !one.holdsHead),
          `at ${where}, with the current entry ${place}, an element inside the pane or the sheet scrolls on its own: ${JSON.stringify(scrollers)}`
        ).toEqual([]);
        const shown = await shownEntries(scope);
        const headings = await headingsInView(scope);
        expect(
          headings,
          `at ${where}, opened from Conversation with the current entry ${place}, no section heading stands in view`
        ).toBeGreaterThan(0);
        expect(
          shown.shown.length,
          `at ${where}, opened from Conversation with the current entry ${place}, it shows ${shown.shown.length} entries whole under ${headings} section headings`
        ).toBeGreaterThanOrEqual(entriesBound(least, headings));
        expect(
          shown.current,
          `at ${where}, the current entry is not the thread the address names (${place})`
        ).toBe(comment);
        expect(
          shown.shown,
          `at ${where}, the current entry ${place} is not among those it shows`
        ).toContain(comment);
        // The architect's ruling 4: each entry is one line at every width, and where it draws
        // its first line cut, its accessible name holds the whole of it.
        for (const entry of await entryLines(scope)) {
          expect(entry.lines, `at ${where}, the entry ${entry.id} takes ${entry.lines} lines`).toBe(
            1
          );
          if (entry.named === null) continue;
          expect(
            entry.named.startsWith(entry.drawn.replace(/…$/u, "")) && entry.named !== entry.drawn,
            `at ${where}, the entry ${entry.id} draws "${entry.drawn}" but names "${entry.named}"`
          ).toBe(true);
        }
      }
      if (size.width === 1024) await expectEntryCuts(page, seed);
      // The architect's ruling 1: under a view with an index, the reader's place is the index
      // line of the group at the column's top, and a cold load of a view puts its first group
      // there, so the pane or the sheet opens at the index's first line, which carries the
      // current mark, the sheet with the focus on it. The architect's answer, point 1: A3 reads
      // every view that has an index, Spec, Verification and Decisions, and its bound is A3's
      // number less one for each section heading past the first in view.
      for (const view of ["spec", "verification", "decisions"] as const) {
        await openView(page, seed, view);
        const { scope: indexed } = await outlineScope(page, size);
        const first = (await entryLines(indexed))[0]?.id ?? "";
        expect(
          first,
          `at ${where}, opened from ${view}, the pane or the sheet draws no entry`
        ).not.toBe("");
        if (view === "spec") {
          expect(first, `at ${where}, Spec's index does not open on its first statement`).toBe(
            seed.statements[0] ?? ""
          );
        }
        const shown = await shownEntries(indexed);
        const headings = await headingsInView(indexed);
        expect(
          headings,
          `at ${where}, opened from ${view}, no section heading stands in view`
        ).toBeGreaterThan(0);
        expect(
          shown.shown.length,
          `at ${where}, opened from ${view}, the index's and Contents' entries show ${shown.shown.length} whole under ${headings} section headings`
        ).toBeGreaterThanOrEqual(entriesBound(least, headings));
        expect(
          shown.current,
          `at ${where}, opened from a cold load of ${view}, the current mark is not on the index's first line alone`
        ).toBe(first);
        expect(shown.shown, `at ${where}, ${view}'s index's first line is not in view`).toContain(
          first
        );
        if (size.width < 1024) {
          await expect(
            indexEntry(indexed, first),
            `at ${where}, the sheet opened from ${view} does not hold the focus on the index's first line`
          ).toBeFocused();
        }
      }
    });
  }
});

/** The words of `text` up to each of its word ends, as `Intl.Segmenter` gives them (UAX #29),
 *  where a line drawn cut may stop. */
function wordEnds(text: string): ReadonlySet<string> {
  const ends = new Set<string>();
  for (const { index, segment } of new Intl.Segmenter(undefined, { granularity: "word" }).segment(
    text
  )) {
    if (segment.trim() !== "") ends.add(text.slice(0, index + segment.length));
  }
  return ends;
}

/**
 * The two cuts of an entry's one line in the 280 px pane at 1024×768, where an entry keeps
 * about 200 px of text (the architect's ruling 4): the seed's thread whose first word, a
 * 40-character commit hash, has no word end inside that room is cut at the room's end, inside
 * the hash, with "…"; and its thread that opens `theorem-labs/agent-infra#4693` is cut at a word
 * end of its words, "theorem-labs/agent-…" where the room ends inside the first word. Each names
 * its whole first line.
 */
async function expectEntryCuts(page: Page, seed: ViewsSeed): Promise<void> {
  const entries = await entryLines(contentsPane(page));
  const read = (id: string) => entries.find((entry) => entry.id === id);
  const hash = read(seed.comments.hash);
  const hashWord = HASH_OPENING.split(" ")[0] ?? "";
  expect(hash?.drawn, "the commit hash's entry is not cut at the room's end").toMatch(/…$/u);
  expect(
    hashWord.startsWith(hash?.drawn.replace(/…$/u, "") ?? "") &&
      (hash?.drawn.length ?? 0) <= hashWord.length,
    `the commit hash's entry draws "${hash?.drawn}", not a cut inside the hash`
  ).toBe(true);
  expect(hash?.named, "the commit hash's entry does not name its whole first line").toBe(
    HASH_OPENING
  );
  const words = read(seed.comments.wordEnds);
  const cut = words?.drawn.replace(/…$/u, "") ?? "";
  expect(words?.drawn, "the theorem-labs entry is not cut").toMatch(/…$/u);
  expect(
    wordEnds(WORD_ENDS_OPENING).has(cut),
    `the theorem-labs entry draws "${words?.drawn}", which ends at no word end of its words`
  ).toBe(true);
  expect(words?.named, "the theorem-labs entry does not name its whole first line").toBe(
    WORD_ENDS_OPENING
  );
}

// SLOW(>=2s): the views seed, then at four widths a load of the page and Details opened.
test("A4 the Contents pane is 25 % of the window within 280 and 420 px, 280 px with Details open @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const sizes: readonly ViewSize[] = [
    LANDSCAPE_TABLET,
    DESKTOP,
    { height: 1080, touch: false, width: 1920 },
    { height: 2160, touch: false, width: 3840 },
  ];
  for (const size of sizes) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      await openView(page, seed, "conversation");
      await expect(contentsPane(page), `the pane does not stand at ${where}`).toBeVisible();
      const width = Math.min(420, Math.max(280, size.width * 0.25));
      const drawn = (await contentsPane(page).boundingBox())?.width ?? 0;
      expect(
        Math.abs(drawn - width),
        `the pane is ${drawn} px wide at ${where}, not ${width} px`
      ).toBeLessThanOrEqual(1);
      const rooms = await settledValue("the room each entry's words have", () =>
        contentsPane(page).evaluate((root) =>
          [...root.querySelectorAll<HTMLElement>('[data-contents-entry][aria-level="1"]')]
            .filter((entry) => entry.checkVisibility())
            .map((entry) => {
              const line = entry.querySelector("[data-contents-line]");
              return line === null
                ? 0
                : entry.getBoundingClientRect().right - line.getBoundingClientRect().left;
            })
        )
      );
      expect(rooms.length, `the pane draws no first-level entry at ${where}`).toBeGreaterThan(0);
      expect(
        Math.min(...rooms),
        `an entry's words have less than 200 px at ${where}`
      ).toBeGreaterThanOrEqual(200);
      // Details beside the column leaves it 600 px from 1404 px up (part 3), where the pane stays.
      if (size.width >= 1404) {
        await openDetails(page);
        await expect(
          contentsPane(page),
          `the pane gave way with Details open at ${where}`
        ).toBeVisible();
        const narrowed = (await contentsPane(page).boundingBox())?.width ?? 0;
        expect(
          Math.abs(narrowed - 280),
          `the pane is ${narrowed} px wide with Details open at ${where}`
        ).toBeLessThanOrEqual(1);
        await closeDetails(page);
      }
      // The architect's rulings 2 and 3: the 200 px are a Contents entry's; an index line keeps
      // at least a third of its room for its first line, beside its number and its parts.
      for (const view of ["spec", "verification"] as const) {
        await openView(page, seed, view);
        const lines = await statedLineReadings(contentsPane(page), "[data-index-entry]");
        expect(lines.length, `the ${view} index draws no line at ${where}`).toBeGreaterThan(0);
        for (const line of lines) {
          // A first line drawn whole needs no room past its own words; one drawn cut keeps its
          // third, less the pixels each box is laid out to.
          if (!line.cut) continue;
          expect(
            line.wordsRoom,
            `the ${view} index line ${line.id} keeps ${line.wordsRoom} px of its ${line.room} for its words at ${where}`
          ).toBeGreaterThanOrEqual(line.room / 3 - 2);
        }
      }
    });
  }
});

/** Fails unless the Outline control is the view row's first control, holds its word and stands
 *  inside the screen. */
async function expectOutlineFirst(page: Page, where: string): Promise<void> {
  const row = await viewRowReading(page);
  expect(
    row.controls[0],
    `the view row's first control is not the Outline control ${where}: ${JSON.stringify(row.controls)}`
  ).toBe(CONTROL_LABELS.outline);
  // Waited for as the assertion it stands for would, so a row that never draws the word fails
  // with the widths the fit rule read (`IssuePresets.tsx`'s `nextGiven`) at that moment.
  const holds = await outlineControl(page)
    .filter({ hasText: CONTROL_LABELS.outline })
    .waitFor({ timeout: expectTimeout })
    .then(
      () => true,
      () => false
    );
  const widths = holds ? "" : `: ${JSON.stringify(await viewRowWidths(page))}`;
  expect(holds, `the Outline control does not hold the word "Outline" ${where}${widths}`).toBe(
    true
  );
  const box = await settledValue("the Outline control's box", () =>
    outlineControl(page).evaluate((control) => {
      const drawn = control.getBoundingClientRect();
      return {
        bottom: drawn.bottom,
        height: window.innerHeight,
        left: drawn.left,
        right: drawn.right,
        top: drawn.top,
        width: window.innerWidth,
      };
    })
  );
  expect(
    box.top >= 0 && box.left >= 0 && box.bottom <= box.height && box.right <= box.width,
    `the Outline control stands outside the screen ${where}: ${JSON.stringify(box)}`
  ).toBe(true);
}

/** Fails unless the first control of the view row, in the frame in which the row draws its
 *  controls (design part 5), is the Outline control with its word and inside the screen: until
 *  that frame the row holds no control, the Outline control included, so this is the first frame
 *  that can show it. The frame is read from the recorder (`recordViewRow`), which the row turns on
 *  before the load. */
async function expectOutlineInFirstFrame(page: Page, where: string): Promise<void> {
  const record = await viewRowRecord(page);
  const drawn = firstDrawn(record.frames);
  expect(drawn, `the view row drew no control ${where}`).toBeDefined();
  const [first] = drawn?.controls ?? [];
  const words = drawn?.controls.map((control) => control.words.join(" "));
  expect(
    first?.words.join(" "),
    `in the frame in which the view row draws its controls, its first control is not the Outline control ${where}: ${JSON.stringify(words)}`
  ).toBe(CONTROL_LABELS.outline);
  const screen = drawn?.window ?? { height: 0, width: 0 };
  const inside =
    first !== undefined &&
    first.top >= 0 &&
    first.left >= 0 &&
    first.top + first.height <= screen.height &&
    first.left + first.width <= screen.width;
  expect(
    inside,
    `in the frame in which the view row draws its controls, the Outline control stands outside the screen ${where}: ${JSON.stringify({ first, screen })}`
  ).toBe(true);
}

// SLOW(>=2s): the views seed, then at four widths three loads of the page, each read on a cold
// load and after a scroll of three screens, and at 1440 px the pane hidden and the page loaded
// again.
test("A5 the Outline control is the view row's first control, holds its word and stays on the screen @views", async ({
  browser,
}) => {
  test.setTimeout(900_000);
  const seed = seeded();
  const sizes: readonly ViewSize[] = [
    PHONE,
    { height: 900, touch: true, width: 600 },
    { height: 1024, touch: true, width: 768 },
    { height: 1000, touch: true, width: 900 },
  ];
  for (const size of sizes) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      for (const [view, search, state] of [
        ["conversation", "", "with no state on"],
        ["verification", "", "with no state on"],
        ["verification", "?state=unreadable", 'with "Could not read" on'],
      ] as const) {
        const where = `on ${view} ${state} at ${sizeName(size)}`;
        await openView(page, seed, view, { search });
        await expectOutlineInFirstFrame(page, `${where}, on a cold load`);
        await scrollDocumentTo(page, size.height * 3);
        await expectOutlineFirst(page, `${where}, after a scroll of three screens`);
      }
    });
  }
  await withViews(browser, seed, DESKTOP, async (page) => {
    await recordViewRow(page);
    await openView(page, seed, "conversation");
    await expect(hideControl(page), "the pane draws no Hide at 1440×900").toBeVisible();
    await hideControl(page).click();
    await openView(page, seed, "conversation");
    await expectOutlineInFirstFrame(page, "with the pane hidden at 1440×900, on a cold load");
    await scrollDocumentTo(page, DESKTOP.height * 3);
    await expectOutlineFirst(
      page,
      "with the pane hidden at 1440×900, after a scroll of three screens"
    );
  });
});

// SLOW(>=2s): the views seed, then at seven sizes a load of Plan's chart, scrolled and read row by
// row.
test("A6 Plan's chart draws one line a step at every size, with a track cell that says why a step has no bar @views", async ({
  browser,
}) => {
  test.setTimeout(900_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of EVERY_SIZE) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      await openView(page, seed, "plan");
      const first = seed.steps[0] ?? "";
      await scrollRowToTop(page, first);
      const chart = await settledChart(page);
      expect(chart.rows.length, `Plan's chart draws no row at ${where}`).toBe(
        VIEWS_SIZES.planSteps
      );
      const tallest = size.touch ? 44 : 32;
      for (const row of chart.rows) {
        if (row.height > tallest)
          failures.push(`${where}: the chart row of ${row.id} is ${row.height} px tall`);
        if (row.labelLines !== 1)
          failures.push(`${where}: the label of ${row.id} takes ${row.labelLines} lines`);
        const track = row.track ?? "";
        if (!/^(?:No estimate|after .+|[A-Z]+-\d+)$/.test(track) || track.length > 16) {
          failures.push(`${where}: the track cell of ${row.id} says ${JSON.stringify(row.track)}`);
        }
      }
      if (chart.dashed > 0) failures.push(`${where}: the chart draws ${chart.dashed} dashed boxes`);
      const band = await settledValue("the view row's bottom", () =>
        viewRow(page).evaluate((row) => row.getBoundingClientRect().bottom)
      );
      const inScreen = chart.rows.filter(
        (row) => row.top >= band - 1 && row.bottom <= size.height + 1
      ).length;
      const least = size.width === 1440 ? 22 : size.width === 390 ? 15 : 0;
      if (inScreen < least)
        failures.push(`${where}: ${inScreen} rows stand in the screen, not ${least}`);
    });
  }
  expect(failures, `Plan's chart:\n${failures.join("\n")}`).toEqual([]);
});

// SLOW(>=2s): the views seed, then at two sizes a load of Decisions and every pair of its entries
// read: the space between the two entries' boxes, and the line the next entry's `::before` draws
// in it (`decisionGaps`).
test("A7 Decisions sets each entry 24 px from the next with a 1 px line between, and its header counts each part @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      await openView(page, seed, "decisions");
      const gaps = await decisionGaps(page);
      expect(gaps.length, `Decisions draws no two entries in one part at ${where}`).toBeGreaterThan(
        0
      );
      // Each half of the rule is read whether or not the other holds, so a failure names both.
      expect
        .soft(
          gaps
            .filter((gap) => gap.space < 24 || gap.lineFault !== null)
            .map(
              (gap) =>
                `${gap.between}: ${gap.space} px${gap.lineFault === null ? "" : `, ${gap.lineFault}`}`
            ),
          `entries of Decisions stand closer than 24 px or with no 1 px line between them at ${where}`
        )
        .toEqual([]);
      const parts = await settledValue("Decisions' parts", () =>
        page.evaluate(() =>
          [
            ...document.querySelectorAll(
              "[data-issue-page] [data-decisions-body] :is([data-group], [data-decisions-part])"
            ),
          ].map(
            (part) => part.getAttribute("data-group") ?? part.getAttribute("data-decisions-part")
          )
        )
      );
      expect(parts.length, `Decisions draws no part at ${where}`).toBeGreaterThan(0);
      await expect.soft(viewHeader(page), `Decisions draws no header at ${where}`).toHaveCount(1);
      const counts = viewHeader(page).getByRole("link").filter({ hasText: /\d/ });
      await expect
        .soft(
          counts,
          `Decisions' header does not count each of its ${parts.length} parts at ${where}`
        )
        .toHaveCount(parts.length);
      // Each link reads as its count, a space and its part's words, with a mouse and by touch:
      // by touch the link is a flex box (`pageLinkTarget`), which draws no space that stands alone
      // between two boxes, so a link of one box for the count and one for the words read
      // "53yours", 0 px between them, and its text without its space ("53\nyours").
      const links = await settledValue(`the words of Decisions' header links at ${where}`, () =>
        viewHeader(page)
          .locator("[data-decisions-header-part]")
          .evaluateAll((elements) =>
            elements.map((element) => {
              const link = element as HTMLElement;
              const pieces: Text[] = [];
              const walker = document.createTreeWalker(link, NodeFilter.SHOW_TEXT);
              for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
                if ((node.textContent ?? "").trim() !== "") pieces.push(node as Text);
              }
              const boxOf = (piece: Text) => {
                const range = document.createRange();
                range.selectNodeContents(piece);
                return range.getBoundingClientRect();
              };
              const [count, words] = pieces;
              const before = count === undefined ? undefined : boxOf(count);
              const after = words === undefined ? undefined : boxOf(words);
              // Where the words stand on the count's line, the drawn space between the two; none
              // is read where the words wrap to a line of their own, which is a break a reader
              // hears as a space.
              const gap =
                before === undefined || after === undefined
                  ? null
                  : Math.abs(after.top - before.top) < before.height / 2
                    ? Math.round((after.left - before.right) * 10) / 10
                    : null;
              return {
                count: count?.textContent ?? "",
                gap,
                part: link.getAttribute("data-decisions-header-part") ?? "",
                pieces: pieces.length,
                text: link.innerText,
                words: words?.textContent ?? "",
              };
            })
          )
      );
      expect(links.length, `Decisions' header draws no link to a part at ${where}`).toBeGreaterThan(
        0
      );
      expect
        .soft(
          links.filter((link) => link.pieces !== 2).map((link) => link.part),
          `a header link of Decisions does not hold one count and one run of the part's words at ${where}`
        )
        .toEqual([]);
      expect
        .soft(
          links
            .filter((link) => link.text !== `${link.count} ${link.words}`)
            .map((link) => `${link.part}: ${JSON.stringify(link.text)}`),
          `a header link of Decisions does not read as its count, a space and the part's words at ${where}`
        )
        .toEqual([]);
      expect
        .soft(
          links
            .filter((link) => link.gap !== null && link.gap < 2)
            .map((link) => `${link.part}: ${link.gap} px`),
          `the words of a header link of Decisions stand less than 2 px from its count at ${where}`
        )
        .toEqual([]);
    });
  }
});

// SLOW(>=2s): the views seed, then at four widths four loads of the views, Plan switched to
// Steps, and every row's box read.
test("A8 each row of Spec, Verification, Steps and Decisions takes the column's whole width, none beside another @views", async ({
  browser,
}) => {
  test.setTimeout(900_000);
  const seed = seeded();
  const failures: string[] = [];
  const sizes: readonly ViewSize[] = [
    PHONE,
    LANDSCAPE_TABLET,
    DESKTOP,
    { height: 2160, touch: false, width: 3840 },
  ];
  for (const size of sizes) {
    await withViews(browser, seed, size, async (page) => {
      for (const view of ["spec", "verification", "plan", "decisions"] as const) {
        const where = `${view === "plan" ? "Steps" : view} at ${size.width} px`;
        await openView(page, seed, view);
        if (view === "plan") {
          await settleAfter(page, () =>
            issuePage(page).getByRole("button", { exact: true, name: PLAN_WORDS.steps }).click()
          );
        }
        const rows = await rowEdges(page, VIEW_BODIES[view]);
        expect(rows.length, `${where} draws no row`).toBeGreaterThan(0);
        // A row of level L starts at the column's left edge plus at most L - 1 indents of 24 px,
        // the largest indent any view draws (part 5.1): a row drawn in a second or third column
        // beside another starts far past that. Ends short of the right edge are counted per view,
        // so they do not bury the failure's first lines.
        const lefts = new Map<number, number>();
        const short: { readonly id: string; readonly px: number }[] = [];
        for (const row of rows) {
          const indent = (row.level - 1) * 24;
          if (row.left - row.column.left > indent + 1) {
            failures.push(
              `${where}: ${row.id} (level ${row.level}) starts ${Math.round(row.left - row.column.left)} px right of the column's left edge, past its level's ${indent} px`
            );
          }
          if (row.left < row.column.left - 1)
            failures.push(`${where}: ${row.id} starts left of the column`);
          if (Math.abs(row.right - row.column.right) > 1) {
            short.push({ id: row.id, px: Math.round((row.column.right - row.right) * 10) / 10 });
          }
          const level = lefts.get(row.level);
          if (level === undefined) lefts.set(row.level, row.left);
          else if (Math.abs(level - row.left) > 1) {
            failures.push(
              `${where}: ${row.id} starts ${Math.round(row.left - level)} px off the other rows of level ${row.level}`
            );
          }
        }
        if (short.length > 0) {
          failures.push(
            `${where}: ${short.length} rows do not end at the column's right edge, the first ${short[0]?.id} by ${short[0]?.px} px`
          );
        }
        // A statement's state and checks' link stand at the right end of its first line, one
        // line tall, so its words wrap under them at the row's whole width from the second line
        // on and no column stays empty beside them (part 5.2, survey S2).
        if (view === "spec") {
          for (const tall of await tallStandings(page)) {
            failures.push(`${where}: the state and checks of ${tall} stand beside two lines`);
          }
        }
        for (const [at, row] of rows.entries()) {
          for (const other of rows.slice(at + 1)) {
            if (other.inside.includes(row.id) || row.inside.includes(other.id)) continue;
            if (Math.min(row.bottom, other.bottom) - Math.max(row.top, other.top) > 1) {
              failures.push(`${where}: ${row.id} and ${other.id} stand side by side`);
            }
          }
        }
      }
    });
  }
  expect(
    failures,
    `rows that do not take the column's width alone:\n${failures.join("\n")}`
  ).toEqual([]);
});

/** A9's places in each view: the page's middle, then rows of the seed by their node ids, each
 *  with the group whose next page is drawn first where the row stands past the group's first 50
 *  (part 5's pages, row A18). */
function headingPlaces(
  seed: ViewsSeed,
  view: View
): readonly (readonly [string, string | null, string?])[] {
  const middle = ["the page's middle", null] as const;
  switch (view) {
    case "conversation":
      return [
        middle,
        ["a question", seed.asks.open],
        ["a reply three levels down", seed.comments.deep[2] ?? ""],
        ["a statement", seed.statements[20] ?? ""],
        ["a check", seed.checks[100]?.id ?? ""],
        ["a plan step", seed.unserving],
        ["a child issue", seed.children[1] ?? ""],
      ];
    case "spec":
      return [
        middle,
        ["statement 10", seed.statements[9] ?? ""],
        ["the long statement", seed.long],
        ["statement 40", seed.statements[39] ?? ""],
      ];
    case "verification":
      return [
        middle,
        ["the covered statement's checks", seed.checks[30]?.id ?? ""],
        ["a check of no statement", seed.checks[100]?.id ?? ""],
        // The 85th check of "Serve no statement", which stands behind its "35 more" (A18).
        ["the last checks of no statement", seed.checks[144]?.id ?? "", NO_STATEMENT_GROUP],
      ];
    case "plan":
      return [
        middle,
        ["step 20", seed.steps[19] ?? ""],
        ["step 40", seed.steps[39] ?? ""],
        ["step 60", seed.steps[59] ?? ""],
      ];
    case "decisions":
      return [
        middle,
        ["an open question", seed.asks.open],
        ["the reader's answer", seed.decisions.answered],
        ["bob's answer", seed.decisions.chose],
      ];
  }
}

/**
 * What a press that brings a Decisions part to the top leaves (part 5.6, row A9): the part's
 * heading stands at the view row's foot, within 1 px, so that the heading line under the row names
 * it and, where the pane stands, the current mark is on its index line. The part may stand lower
 * only where the page ends before it can scroll that far. A part brought to the top and then
 * placed whole under the heading line stood 30 px under the row by touch and 18 px with a mouse,
 * and the line named the part before it. `pressed` says what was pressed, for the failure.
 */
async function expectPartAtTheTop(
  page: Page,
  size: ViewSize,
  part: string,
  where: string,
  pressed: string
): Promise<void> {
  const stood = await settledValue(`where ${part} stands after ${pressed} was pressed`, () =>
    page.evaluate((id) => {
      const edge =
        document.querySelector("[data-issue-page] [data-filter-row]")?.getBoundingClientRect()
          .bottom ?? 0;
      const top =
        document
          .querySelector(
            `[data-issue-page] [data-group="${CSS.escape(id)}"] [data-decisions-heading]`
          )
          ?.getBoundingClientRect().top ?? null;
      return {
        atEnd: window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1,
        edge,
        top,
      };
    }, part)
  );
  expect(stood.top, `Decisions draws no heading for the part ${part} at ${where}`).not.toBeNull();
  if (stood.atEnd && (stood.top ?? 0) > stood.edge + 1) return;
  expect(
    Math.abs((stood.top ?? Number.POSITIVE_INFINITY) - stood.edge),
    `the press on ${pressed} left the part's heading off the view row's foot at ${where}: ${JSON.stringify(stood)}`
  ).toBeLessThanOrEqual(1);
  const heading = await headingReading(page, "decisions");
  expect(
    heading.stuck.map((line) => line.id),
    `the heading line does not name ${part} after the press on ${pressed} at ${where}`
  ).toEqual([part]);
  if (size.width >= 1024) {
    const shown = await shownEntries(contentsPane(page));
    expect(
      shown.current,
      `the current mark is not on ${part}'s index line after the press on ${pressed} at ${where}`
    ).toBe(part);
  }
}

/**
 * A9's return to the page's top before its next press, as a reader makes it: a turn of the wheel
 * over the column first, which ends the hold the last press's landing keeps on its part
 * (`spec-filter/hold-where-it-stands.ts`, ended by `READER_ACTS` and by no scroll a script makes),
 * then the page put at 0 px. The turn goes up after a landing, which can leave no room below it,
 * and down where the page already stands at its top.
 */
async function wheelBackToTheTop(page: Page, size: ViewSize, before: string): Promise<void> {
  const scrolled = await settledValue(`the page's scroll before ${before}`, () =>
    page.evaluate(() => window.scrollY)
  );
  expect(
    await scrollRoom(page),
    `Decisions has no room for the reader's wheel before ${before}`
  ).toBeGreaterThan(1);
  const columnX = await page.getByTestId("issue-column").evaluate((column) => {
    const box = column.getBoundingClientRect();
    return box.left + box.width / 2;
  });
  await page.mouse.move(columnX, size.height / 2);
  await page.mouse.wheel(0, scrolled > 0 ? -1 : 1);
  await expect
    .poll(() => page.evaluate(() => window.scrollY), {
      message: `the reader's wheel did not scroll before ${before}`,
    })
    .not.toBe(scrolled);
  await settledValue(`the page's scroll once the wheel before ${before} has stopped`, () =>
    page.evaluate(() => window.scrollY)
  );
  await scrollDocumentTo(page, 0);
}

/**
 * A9's press on each part's link in Decisions' header (part 5.6): `expectPartAtTheTop`. Pressed
 * from the page's top, as a reader reads the header, by the screen's point, with a tap by touch.
 * The page goes back to its top before each press but the first by the reader's wheel
 * (`wheelBackToTheTop`).
 */
async function expectPartLinksAtTheTop(page: Page, size: ViewSize, where: string): Promise<void> {
  const parts = await settledValue("Decisions' header links", () =>
    page.evaluate(() =>
      [
        ...document.querySelectorAll(
          "[data-issue-page] [data-view-header] [data-decisions-header-part]"
        ),
      ].map((link) => link.getAttribute("data-decisions-header-part") ?? "")
    )
  );
  expect(parts.length, `Decisions' header draws no link to a part at ${where}`).toBeGreaterThan(0);
  for (const [index, part] of parts.entries()) {
    if (index > 0) await wheelBackToTheTop(page, size, `the header link of ${part} at ${where}`);
    else await scrollDocumentTo(page, 0);
    const link = viewHeader(page).locator(`[data-decisions-header-part="${part}"]`);
    const at = await settledValue(`the header link of ${part} as the screen shows it`, () =>
      link.evaluate((element) => {
        const box = element.getBoundingClientRect();
        return { x: box.left + box.width / 2, y: box.top + box.height / 2 };
      })
    );
    await settleAfter(page, () =>
      size.touch ? page.touchscreen.tap(at.x, at.y) : page.mouse.click(at.x, at.y)
    );
    // The press writes the part's fixed address, `#part-<part>` (part 5.6).
    expect(
      new URL(page.url()).hash,
      `the press on the link of ${part} wrote no #part-${part} at ${where}`
    ).toBe(`#part-${part}`);
    await expectPartAtTheTop(page, size, part, where, `the link of ${part}`);
  }
}

/**
 * A9's press on each line of Decisions' index in the pane or the sheet (part 3.3): the part is
 * left as a press on its link in the header leaves it, `expectPartAtTheTop`. The part's first row
 * takes the press's focus as a view's opening focus, which places no row of its own: a row placed
 * whole under the heading line left the part under the view row and the line naming the part
 * before it. Pressed by the line's own point, with a tap by touch, from the page's top, the sheet
 * opened again for each, the page put back at its top by the reader's wheel (`wheelBackToTheTop`).
 */
async function expectPartIndexLinesAtTheTop(
  page: Page,
  size: ViewSize,
  where: string
): Promise<void> {
  // The page at its top, loaded: the pane stands, or the sheet is opened (by the Outline control,
  // once for each press, since a press closes it).
  let scope = (await outlineScope(page, size)).scope;
  const parts = await settledValue("Decisions' index lines", () =>
    scope.evaluate((root) =>
      [...root.querySelectorAll("[data-index-entry]")].map(
        (line) => line.getAttribute("data-index-entry") ?? ""
      )
    )
  );
  expect(parts.length, `Decisions' index draws no line for a part at ${where}`).toBeGreaterThan(0);
  for (const [at, part] of parts.entries()) {
    if (at > 0) {
      await wheelBackToTheTop(page, size, `the index line of ${part} at ${where}`);
      scope = (await outlineScope(page, size)).scope;
    }
    const line = indexEntry(scope, part);
    await settleAfter(page, () => (size.touch ? line.tap() : line.click()));
    await expectPartAtTheTop(page, size, part, where, `the index line of ${part}`);
  }
}

// SLOW(>=2s): the views seed, then at two sizes five views each scrolled to four to seven places,
// its heading line read and pressed there, and the pane or the sheet read after each press.
test("A9 the heading line under the view row names the group at the column's top and its press reaches the group's entry @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const view of VIEWS) {
        for (const [place, row, paged] of headingPlaces(seed, view)) {
          const where = `${view === "plan" ? "Steps" : view} at ${place}, ${sizeName(size)}`;
          await openView(page, seed, view);
          if (view === "plan") {
            await settleAfter(page, () =>
              issuePage(page).getByRole("button", { exact: true, name: PLAN_WORDS.steps }).click()
            );
          }
          if (row === null) await scrollDocumentTo(page, (await scrollRoom(page)) / 2);
          else {
            if (paged !== undefined) {
              const more = group(page, paged).getByRole("button", { name: /^\d+ more$/ });
              await expect(
                more,
                `the group of ${where} draws no control for its rest`
              ).toBeVisible();
              await settleAfter(page, () => more.click());
            }
            await scrollRowToTop(page, row);
          }
          const heading = await headingReading(page, view);
          expect(heading.expected, `no row stands at the column's top in ${where}`).not.toBeNull();
          expect(
            heading.stuck.map((line) => line.id),
            `the heading line under the view row does not name the group at the column's top in ${where}`
          ).toEqual([heading.expected]);
          // Plan has no index: its chart is one line a step already (part 3.2), so a step's
          // heading line names it and has no entry to bring.
          if (view === "plan") continue;
          const named = heading.expected ?? "";
          // Where the next group's first line has pushed the line up under the view row (part 5),
          // the line is leaving the screen, and near the push's end its press stands wholly under
          // the row with only the line's padding and rule below it: at Verification's middle at
          // 390 px the line stood 44 px up, its press's foot at the hanger's top, the next group's
          // line 3 px under the row's edge. The press is read where the line stands at rest, the
          // page scrolled back by the push, as A1 reads it (`controlTargets`), and the line must
          // still name the same group there.
          const pushed = await settledValue("how far the heading line is pushed", () =>
            // The line is the first element that carries its group's id: a block inside it, such
            // as Verification's group's own line, carries it too.
            headingLine(page, named)
              .first()
              .evaluate((line) => {
                const shift = /translateY\((-?[\d.]+)px\)/.exec(
                  (line as HTMLElement).style.transform
                );
                return shift === null ? 0 : Number(shift[1]);
              })
          );
          if (pushed < 0) {
            await scrollDocumentTo(
              page,
              (await settledValue("the page's scroll", () => page.evaluate(() => window.scrollY))) +
                pushed
            );
            const atRest = await headingReading(page, view);
            expect(
              atRest.stuck.map((line) => line.id),
              `the heading line no longer names ${named} once the page is scrolled back by its push in ${where}`
            ).toEqual([named]);
          }
          // The press lands where the screen shows the line, as a reader's tap does, at a point of
          // the screen: the next group's line pushes it up under the view row (part 5), where its
          // button's middle is hidden, and a locator's click first scrolls its element into view,
          // which for this line, hung from the sticky row inside the page's scroll padding, moved
          // the page 396 px at the end of Spec's scroll with no call of the page's own.
          const press = headingLine(page, named).locator("[data-heading-press]").first();
          const at = await settledValue("the heading line's press as the screen shows it", () =>
            press.evaluate((button) => {
              const box = button.getBoundingClientRect();
              const clip =
                button.closest("[data-heading-line]")?.parentElement?.getBoundingClientRect().top ??
                box.top;
              const top = Math.max(box.top, clip);
              return {
                shown: box.bottom - top,
                x: box.left + box.width / 2,
                y: (top + box.bottom) / 2,
              };
            })
          );
          expect(
            at.shown,
            `the heading line's press is hidden under the view row in ${where}`
          ).toBeGreaterThan(0);
          // The press opens the sheet or shows the pane, and moves no page the reader sees (part
          // 5.1): the row at the column's top before it (`headingReading`'s rule) stands where it
          // stood on the screen after it. A change off the screen moves nothing the reader sees:
          // a check whose facts opened with the focus shuts them as the focus goes into the sheet,
          // and at the end of the page's scroll the browser takes that height off the scroll.
          // The page's scroll and height are read beside it only to say what moved.
          const pageScroll = (row?: string) =>
            settledValue("the row at the column's top", () =>
              page.evaluate((id) => {
                const band =
                  document
                    .querySelector("[data-issue-page] [data-filter-row]")
                    ?.getBoundingClientRect().bottom ?? 0;
                const seen =
                  id === undefined
                    ? [
                        ...document.querySelectorAll<HTMLElement>(
                          "[data-issue-page] [data-node-row]"
                        ),
                      ]
                        .filter(
                          (one) =>
                            one.closest('[data-testid="issue-contents"], [data-heading-line]') ===
                            null
                        )
                        .find((one) => one.getBoundingClientRect().bottom > band + 1)
                    : document.querySelector<HTMLElement>(
                        `[data-issue-page] [data-node-row][data-node-id="${CSS.escape(id)}"]`
                      );
                return {
                  height: document.documentElement.scrollHeight,
                  row: seen?.getAttribute("data-node-id") ?? null,
                  scroll: Math.round(window.scrollY),
                  top:
                    seen === null || seen === undefined
                      ? null
                      : Math.round(seen.getBoundingClientRect().top),
                };
              }, row)
            );
          const before = await pageScroll();
          expect(before.row, `no row stands at the column's top in ${where}`).not.toBeNull();
          await settleAfter(page, () =>
            size.touch ? page.touchscreen.tap(at.x, at.y) : page.mouse.click(at.x, at.y)
          );
          const scope = size.width >= 1024 ? contentsPane(page) : outlineSheet(page);
          await expect(
            scope,
            `the heading line's press shows no pane or sheet in ${where}`
          ).toBeVisible();
          const after = await pageScroll(before.row ?? "");
          expect(
            after.top,
            `the heading line's press moved the page in ${where}: ${JSON.stringify({ after, before })}`
          ).toBe(before.top);
          const entry =
            view === "conversation"
              ? await settledValue("the nearest Contents entry", () =>
                  page.evaluate((node) => {
                    const ids = new Set(
                      [...document.querySelectorAll("[data-contents-entry]")].map((one) =>
                        one.getAttribute("data-contents-entry")
                      )
                    );
                    const rows = [
                      ...document.querySelectorAll("[data-issue-page] [data-node-row]"),
                    ].map((one) => one.getAttribute("data-node-id"));
                    for (let at = rows.indexOf(node); at >= 0; at -= 1)
                      if (ids.has(rows[at] ?? null)) return rows[at] ?? null;
                    return null;
                  }, named)
                )
              : named;
          expect(
            entry,
            `no Contents entry stands at or before ${named} in ${where}`
          ).not.toBeNull();
          const shown = await shownEntries(scope);
          expect(
            shown.shown,
            `the heading line's press does not bring the entry of ${named} into view in ${where}`
          ).toContain(entry);
          if (view === "conversation") continue;
          // The architect's ruling 1: under a view with an index, the reader's place is the index
          // line of the group at the column's top, the line the press brought into view, and no
          // Contents entry carries the mark.
          expect(
            shown.current,
            `the current mark is not on ${named}'s index line alone in ${where}`
          ).toBe(named);
          // The sheet opened by the Outline control, after a scroll to the page's middle, has
          // that line in view and the focus on it.
          if (size.width < 1024 && row === null) {
            await page.keyboard.press("Escape");
            await expect(outlineSheet(page), `the sheet did not close in ${where}`).toBeHidden();
            // Part 3.3: the sheet closed by Escape leaves the focus on the Outline control,
            // whatever opened it, so the page does not move under the reader.
            await expect(
              outlineControl(page),
              `Escape left the focus off the Outline control in ${where}`
            ).toBeFocused();
            await settleAfter(page, () => outlineControl(page).click());
            const opened = await shownEntries(outlineSheet(page));
            expect(
              opened.shown,
              `the sheet the Outline control opened does not show ${named}'s line in ${where}`
            ).toContain(named);
            await expect(
              indexEntry(outlineSheet(page), named),
              `the sheet the Outline control opened does not hold the focus on ${named}'s line in ${where}`
            ).toBeFocused();
          }
        }
        // A press on a part's link in Decisions' header, and one on a line of its index, lands
        // the part at the column's top.
        if (view === "decisions") {
          await openView(page, seed, view);
          await expectPartLinksAtTheTop(page, size, `${view}, ${sizeName(size)}`);
          await openView(page, seed, view);
          await expectPartIndexLinesAtTheTop(page, size, `${view}, ${sizeName(size)}`);
        }
      }
    });
  }
});

// SLOW(>=2s): the views seed, then at two sizes two loads of the page and every statement and
// check read.
test("A10 Spec and Verification draw the same statements and checks in the same order at 390 and at 1440 px @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const drawn = new Map<string, string[]>();
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const view of ["spec", "verification"] as const) {
        await openView(page, seed, view);
        const ids = await drawnStatementsAndChecks(page);
        expect(
          ids.length,
          `${view} draws no statement or check at ${sizeName(size)}`
        ).toBeGreaterThan(0);
        drawn.set(`${view} ${size.width}`, ids);
      }
    });
  }
  const spec = drawn.get("spec 390") ?? [];
  expect(
    seed.statements.every((statement) => spec.includes(statement)),
    "Spec at 390 px does not draw each of the seed's 44 statements"
  ).toBe(true);
  expect(
    drawn.get("spec 1440"),
    "Spec draws other statements, or another order, at 1440 px than at 390 px"
  ).toEqual(spec);
  expect(
    drawn.get("verification 1440"),
    "Verification draws other statements and checks, or another order, at 1440 px than at 390 px"
  ).toEqual(drawn.get("verification 390"));
});

// SLOW(>=2s): the views seed, then the issue's address loaded at 390 px and the view menu
// pressed to Conversation.
test("A11 at 390 px a row three levels down is in the page after the view menu and Conversation @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    await gotoIssue(page, `/issues/${seed.key}`, SEED_ROWS_MS);
    await pickPreset(page, "Conversation");
    const deep = rowOf(page, seed.comments.deep[2] ?? "");
    await expect(
      deep,
      "the reply three levels down is not in the page after two presses"
    ).toHaveCount(1);
    await expect(deep).toHaveAttribute("aria-level", "3");
  });
});

// SLOW(>=2s): the views seed, then Spec and Verification loaded at 1440 px and read whole.
test("A12 a statement and a check each stand whole in one place: the statement in Spec, the check in Verification @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await openView(page, seed, "spec");
    const spec = await wordsOf(page.locator("[data-issue-page] [data-spec-body]"));
    expect(spec, "Spec does not draw the long statement whole").toContain(LONG_LAST_WORD);
    expect(spec, "Spec draws a check's words").not.toContain(checkWords(1));
    await expect(
      rowOf(page, seed.long),
      "Spec's long statement does not say it has no check"
    ).toContainText("No check");
    await expect(
      rowOf(page, seed.covered),
      "Spec's covered statement draws no state's word"
    ).toContainText(
      new RegExp(
        `\\b(?:${[VERIFICATION_WORDS.states.met, VERIFICATION_WORDS.states.not_met, VERIFICATION_WORDS.states.unknown].join("|")})\\b`
      )
    );
    // Enter in a statement's row opens its editor at the text's whole width, under the state and
    // the checks' link that float at the end of its first line (part 5.2): beside them it was a
    // column 10 px wide at 390 px, and 252 to 558 px in a row of 604 to 925 px.
    const covered = rowOf(page, seed.covered).first();
    await covered.focus();
    await covered.press("Enter");
    await expect(
      covered.locator('[contenteditable="true"]').first(),
      "Enter opened no editor in Spec's covered statement"
    ).toBeFocused();
    const editor = await settledValue("the editor's box against the statement's words", () =>
      covered.evaluate((row) => {
        const words = row.querySelector("[data-node-words]")?.getBoundingClientRect();
        const box = row.querySelector("[data-editor-box]")?.getBoundingClientRect();
        const standing = row.querySelector("[data-spec-standing]")?.getBoundingClientRect();
        return {
          box: box === undefined ? null : { left: box.left, top: box.top, width: box.width },
          standing: standing === undefined ? null : { bottom: standing.bottom },
          words: words === undefined ? null : { left: words.left, width: words.width },
        };
      })
    );
    expect(
      editor.box !== null && editor.words !== null && editor.standing !== null,
      `Spec's covered statement draws no editor box, words or state: ${JSON.stringify(editor)}`
    ).toBe(true);
    expect
      .soft(
        Math.abs((editor.box?.width ?? 0) - (editor.words?.width ?? 0)) <= 1 &&
          Math.abs((editor.box?.left ?? 0) - (editor.words?.left ?? 0)) <= 1,
        `the editor is not at the statement's whole width: ${JSON.stringify(editor)}`
      )
      .toBe(true);
    expect
      .soft(
        (editor.box?.top ?? 0) >= (editor.standing?.bottom ?? Number.POSITIVE_INFINITY) - 1,
        `the editor stands beside the statement's state and checks' link, not under them: ${JSON.stringify(editor)}`
      )
      .toBe(true);
    await page.keyboard.press("Escape");
    await openView(page, seed, "verification");
    const verification = await wordsOf(page.locator("[data-issue-page] [data-verification-body]"));
    expect(verification, "Verification draws the long statement's whole text").not.toContain(
      LONG_LAST_WORD
    );
    expect(verification, "Verification does not hold the long statement's first line").toContain(
      "Statement 3 of the views"
    );
    expect(verification, "Verification does not draw a check's words").toContain(checkWords(1));
    const commits = await wordsOf(
      page.locator('[data-issue-page] [data-node-row][data-node-type="check"]')
    );
    expect(commits, "a check's row names a commit").not.toMatch(/\b(?:a{7,40}|b{7,40})\b/);
  });
});

// SLOW(>=2s): the views seed, then at two sizes Verification and Spec loaded, read at their cold
// load and at their middle, the Filter menu opened and a state pressed, and the index read.
test("A13 one Filter control in the view row holds the words box and the states; the header and headings count both sets @views", async ({
  browser,
}) => {
  test.setTimeout(900_000);
  const seed = seeded();
  for (const size of [DESKTOP, PHONE]) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      for (const view of ["verification", "spec"] as const) {
        await openView(page, seed, view);
        for (const place of ["at a cold load", "at the page's middle"]) {
          if (place !== "at a cold load")
            await scrollDocumentTo(page, (await scrollRoom(page)) / 2);
          await expect(
            everyFilterControl(page).filter({ visible: true }),
            `${view} ${place} at ${where} draws other than one Filter control`
          ).toHaveCount(1);
          await expect(
            filterControl(page),
            `${view}'s Filter control ${place} at ${where} is not in the view row`
          ).toBeVisible();
        }
        await filterControl(page).click();
        await expect(
          filterMenu(page),
          `${view}'s Filter control opens no menu at ${where}`
        ).toBeVisible();
        await expect(
          wordsBox(page),
          `${view}'s Filter menu holds no words box at ${where}`
        ).toBeVisible();
        for (const word of [VERIFICATION_WORDS.all, ...STATE_WORDS[view]]) {
          await expect(
            stateChoice(page, word),
            `${view}'s Filter menu holds no state "${word}" at ${where}`
          ).toBeVisible();
        }
        if (view === "verification") {
          // The menu's "All" counts the checks the view draws with no state on, the number the
          // header says, "150 checks of this issue": each check once, and those that serve none
          // (the architect's ruling, design version 64). Counted as the statements it said "All
          // 44" over a header of 150 checks. Both are read as the reader reads them, the menu's
          // line and the header's words, and the header's is the seed's own number, so two
          // counts that agree on nothing cannot pass.
          const allWords = await settledValue(`the menu's "All" at ${where}`, () =>
            stateChoice(page, VERIFICATION_WORDS.all).evaluate(
              (choice) =>
                (choice.closest("label") ?? choice).textContent?.replace(/\s+/gu, " ").trim() ?? ""
            )
          );
          const ownWords = await settledValue(`the header's count of checks at ${where}`, () =>
            viewHeader(page)
              .locator("[data-verification-own]")
              .evaluate((own) => (own.textContent ?? "").replace(/\s+/gu, " ").trim())
          );
          const numberIn = (words: string) =>
            Number(/\d[\d,]*/u.exec(words)?.[0]?.replace(/,/gu, ""));
          expect(
            numberIn(ownWords),
            `Verification's header counts "${ownWords}", not the seed's ${VIEWS_SIZES.ownChecks} checks at ${where}`
          ).toBe(VIEWS_SIZES.ownChecks);
          expect(
            numberIn(allWords),
            `Verification's Filter menu says "${allWords}" where its header says "${ownWords}": "All" counts the checks, not the ${VIEWS_SIZES.statements} statements, at ${where}`
          ).toBe(numberIn(ownWords));
          await settleAfter(page, () => stateChoice(page, NODE_STATE_WORDS.check.failed).click());
          expect(
            new URL(page.url()).searchParams.get("state"),
            `"Failed" wrote no state into the address at ${where}`
          ).toBe("failed");
          const states = await settledValue("the checks drawn under Failed", () =>
            page.evaluate(() =>
              [
                ...document.querySelectorAll(
                  '[data-issue-page] [data-verification-body] [data-node-row][data-node-type="check"]'
                ),
              ]
                .filter((row) => row.checkVisibility())
                .map((row) => ({
                  heading:
                    row.closest("[data-group]")?.querySelector("[data-heading-line]") != null,
                  state: row.getAttribute("data-node-state"),
                }))
            )
          );
          expect(states.length, `"Failed" leaves no check at ${where}`).toBeGreaterThan(0);
          expect(
            states.filter((one) => one.state !== "failed" || !one.heading),
            `"Failed" leaves checks of other states, or out of their statements' groups, at ${where}`
          ).toEqual([]);
          // The architect's ruling 8: with "Cannot tell" on, the header alone says what is shown,
          // the Filter control names the state, and each statement's group heading counts its
          // own checks in that state, in its own words, and repeats none of the header's.
          await settleAfter(page, () => stateChoice(page, NODE_STATE_WORDS.check.unmarked).click());
          await page.keyboard.press("Escape");
          await expect(
            viewRow(page).getByRole("button", {
              name: new RegExp(`^Filter(?: · |: )${NODE_STATE_WORDS.check.unmarked}$`),
            }),
            `the Filter control does not name "Cannot tell" at ${where}`
          ).toBeVisible();
          const under = await settledValue("the words of what is shown and the headings", () =>
            page.evaluate((loose) => {
              const text = (element: Element) =>
                (element.textContent ?? "").replace(/\s+/g, " ").trim();
              return {
                headings: [
                  ...document.querySelectorAll(
                    "[data-issue-page] [data-verification-body] [data-heading-line]"
                  ),
                ]
                  .filter((heading) => heading.getAttribute("data-heading-line") !== loose)
                  .map((heading) => ({
                    counts: text(heading.querySelector("[data-heading-counts]") ?? heading),
                    whole: text(heading),
                  })),
                shown: [...document.querySelectorAll("[data-issue-page] [data-filter-shown]")].map(
                  (line) => ({
                    inHeader: line.closest("[data-view-header]") !== null,
                    words: text(line),
                  })
                ),
              };
            }, NO_STATEMENT_GROUP)
          );
          const header = `${VERIFICATION_WORDS.of} ${VIEWS_SIZES.ownChecks} ${VERIFICATION_WORDS.check_many}: ${NODE_STATE_WORDS.check.unmarked}`;
          expect(
            under.shown,
            `with "Cannot tell" on, the words of what is shown stand other than in the header alone at ${where}`
          ).toEqual([
            { inHeader: true, words: expect.stringMatching(new RegExp(`^\\d+ ${header}$`)) },
          ]);
          expect(
            under.headings.length,
            `"Cannot tell" leaves no group at ${where}`
          ).toBeGreaterThan(0);
          for (const heading of under.headings) {
            expect(
              heading.counts,
              `a group heading does not count its own checks in "Cannot tell" alone at ${where}`
            ).toMatch(new RegExp(`^\\d+ ${VERIFICATION_WORDS.counted.unmarked}$`));
            expect(
              heading.whole,
              `a group heading repeats the header's words at ${where}`
            ).not.toContain(header);
          }
          await openView(page, seed, "verification");
          await expect(
            viewHeader(page),
            `Verification's header does not count its checks "of this issue" at ${where}`
          ).toContainText(`${VIEWS_SIZES.ownChecks} checks of this issue`);
          await expect(
            viewHeader(page),
            `Verification's header does not count the statements covered at ${where}`
          ).toContainText(`of ${VIEWS_SIZES.statements} statements covered`);
          await expect(
            headingLine(page, seed.covered),
            `the covered statement's group heading does not name its children's checks at ${where}`
          ).toContainText(`${VIEWS_SIZES.childChecks} in child issues`);
          const scope = size.width >= 1024 ? contentsPane(page) : outlineSheet(page);
          if (size.width < 1024) await settleAfter(page, () => outlineControl(page).click());
          await expect(
            sectionHeading(scope, SECTIONS.index.verification),
            `the Checks index has no heading at ${where}`
          ).toBeVisible();
          for (const statement of seed.statements) {
            await expect(
              indexEntry(scope, statement),
              `the Checks index does not list ${statement} at ${where}`
            ).toHaveCount(1);
          }
          // The covered statement's line draws its checks' counts by state after its number and
          // before its words (the architect's rulings 2 and 3), each a number and the state's
          // word as a count reads it ("2 failed"); where the line has no room for all of them
          // they give way from the last into the line's accessible name, where the first is read.
          const countWords = Object.values(VERIFICATION_WORDS.counted).join("|");
          await expect(
            indexEntry(scope, seed.covered).locator("[data-index-part]").first(),
            `the Checks index gives the covered statement no count by state at ${where}`
          ).toHaveText(new RegExp(`^\\d+ (?:${countWords})$`));
          await expect(
            indexEntry(scope, NO_STATEMENT_GROUP),
            `the Checks index has no last line for the checks of no statement at ${where}`
          ).toContainText(String(VIEWS_SIZES.looseChecks));
        } else {
          await page.keyboard.press("Escape");
          await expect(
            rowOf(page, seed.covered).getByRole("link", {
              name: /^143 checks \(83 in child issues\)/,
            }),
            `Spec's check link on the covered statement does not name both sets at ${where}`
          ).toBeVisible();
        }
      }
    });
  }
});

/** Waits until the landing issue's page has landed on its last question, at the page's end. */
async function landed(page: Page, seed: ViewsSeed): Promise<number> {
  await openView(page, seed, "conversation", { key: seed.landing.key });
  await expect
    .poll(() => focusedNodeId(page), { message: "the page did not land on its last question" })
    .toBe(seed.landing.question);
  const top = await settledValue("where the page landed", () =>
    page.evaluate(() => window.scrollY)
  );
  expect(top, "the landing put the question at the page's top, not at its end").toBeGreaterThan(0);
  return top;
}

/**
 * The agent who asked the landing issue's last question puts it in other words through the API,
 * as another session does while the reader reads, and waits until the page has redrawn its row
 * and gone quiet. The words go between the short and the long form, so the row's height changes
 * on every run over the same database. It is how the base moves the page back after the
 * reader's own scroll (survey C1): `holdOnScreen` lets go at the reader's first act
 * (`reader-acts.ts`), but the focused row places itself again whenever its own size changes
 * (`NodeRow.tsx`'s `useRowOnScreen`, a `ResizeObserver` on the row), whatever the reader did
 * since - design part 5.1: after the first scroll, wheel, touch or key, the page does not move
 * back to it.
 */
async function rewordLandingQuestion(page: Page, seed: ViewsSeed): Promise<void> {
  const asked = (await getAsk(seed.landing.question)).ask.question;
  const words = asked === LANDING_QUESTION ? LANDING_QUESTION_REWORDED : LANDING_QUESTION;
  await settleAfter(page, async () => {
    await editAsk(seed.landing.question, { question: words }, asPlanner);
    await expect(
      rowOf(page, seed.landing.question).first(),
      "the landing question's row did not take its new words"
    ).toContainText(words);
  });
}

// SLOW(>=2s): the views seed, then the landing issue loaded, scrolled to its top, its question
// reworded by the agent through the API, and waited on until its reads went quiet.
test("A14 on a page that lands at its end, a scroll to the top stays at the top @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    const top = await landed(page, seed);
    await settleAfter(page, async () => {
      await page.mouse.move(DESKTOP.width / 2, DESKTOP.height / 2);
      await page.mouse.wheel(0, -top - DESKTOP.height);
    });
    await rewordLandingQuestion(page, seed);
    const after = await settledValue("where the page stands after the scroll", () =>
      page.evaluate(() => window.scrollY)
    );
    expect(after, "the page moved back after the reader scrolled to its top").toBeLessThanOrEqual(
      1
    );
  });
});

// SLOW(>=2s): the views seed, then at eight sizes five loads of the views, and at 320 and 390 px
// the view row read with no state on and with "Could not read" on.
test("A15 no view scrolls sideways, and at 320 and 390 px the view row is one line that cuts no word @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [...EVERY_SIZE, { height: 640, touch: true, width: 320 }]) {
    await withViews(browser, seed, size, async (page) => {
      for (const view of VIEWS) {
        const states =
          size.width <= 390 && view === "verification" ? ["", "?state=unreadable"] : [""];
        for (const search of states) {
          const where = `${view}${search === "" ? "" : ' with "Could not read" on'} at ${sizeName(size)}`;
          await openView(page, seed, view, { search });
          const room = await sidewaysRoom(page);
          if (room > 0) failures.push(`${where}: the page scrolls ${room} px sideways`);
          if (size.width > 390) continue;
          const row = await viewRowReading(page);
          if (row.controls.length === 0) failures.push(`${where}: the view row draws no control`);
          if (row.lines !== 1) failures.push(`${where}: the view row takes ${row.lines} lines`);
          if (row.overflow > 1)
            failures.push(`${where}: the view row runs ${row.overflow} px past its edge`);
          if (row.cut.length > 0)
            failures.push(`${where}: the view row cuts ${JSON.stringify(row.cut)}`);
        }
      }
    });
  }
  expect(
    failures,
    `views that scroll sideways or a view row that is not one whole line:\n${failures.join("\n")}`
  ).toEqual([]);
});

/** The fixture of the base's inventory, and part N's beside it (the file's head). */
const FIXTURES = {
  base: fileURLToPath(new URL("./fixtures/issue-page-views-inventory.json", import.meta.url)),
  n: fileURLToPath(new URL("./fixtures/issue-page-views-inventory-n.json", import.meta.url)),
} as const;

/** The fixtures' `notes`: the rule by which A16 reads a recording against another view's page,
 *  and its sources. The recorder writes it into each recording. */
const INVENTORY_NOTES = [
  "A16 reads a recording against another view's page by what the recording drew,",
  "one rule for the base's inventory and N's.",
  "At 390×844 each recording holds exactly one button with a view's name,",
  "since the old view chooser names the view it draws.",
  `Where that button reads "${PRESET_NAMES.spec}"`,
  `and the state is not ${PRESET_NAMES.spec}'s own,`,
  "A16 reads the recording against the head's Spec page too,",
  "and BASE_PRESS_WENT_TO is keyed by that reading.",
  "At 1440×900 every recording holds every view's name, so the rule applies to no state there.",
  "No address is recorded.",
  "Sources: dispatch://INFRA-6968/comment/9abe432f-94dc-4a49-a599-bcc11e230e2f and",
  "dispatch://INFRA-6968/comment/96886b93-fb21-4003-839c-b0ce99cb31d5.",
].join(" ");

/** Reads a guard as an assertion, as N's recorder reads its own: a value it does not understand
 *  fails the row rather than being taken for "no". */
function guard(name: string, purpose: string): boolean {
  const value = process.env[name] ?? "";
  expect(
    ["", "1"],
    `${name} is "${value}": set it to 1 to ${purpose}, or leave it unset`
  ).toContain(value);
  return value === "1";
}

/** The sizes the inventory is read at. */
const INVENTORY_SIZES: readonly ViewSize[] = [PHONE, DESKTOP];

/** The view whose page a recording is read against, by the name on the recording's one
 *  view-name button (`recordedView`), where that view is not the state's own: the press took the
 *  reader there, and the recording holds that view's page under the state's name. At 760 px and
 *  below the base drew Plan's chart as a card for each step, and a press of a card opened Spec, so
 *  the base's "plan with a chart row pressed at 390×844" holds "Spec" and is Spec's page. N's
 *  head draws the old Plan, so N's recording of that state is Spec's page too. Design part 6's
 *  row "f.1 at 760 px and below: a card for each step → the chart's row, and the row opened in
 *  place" moves the card: the press opens the row in place, whose statements are links to Spec,
 *  so what a recording drew after its press is read against what the head's Spec draws, one
 *  press away. The fixtures hold no address, so the map is keyed by what the recording drew, one
 *  rule for the base's inventory and N's (`INVENTORY_NOTES`; the architect's rulings,
 *  dispatch://INFRA-6968/comment/96886b93-fb21-4003-839c-b0ce99cb31d5 and
 *  dispatch://INFRA-6968/comment/9abe432f-94dc-4a49-a599-bcc11e230e2f). */
const BASE_PRESS_WENT_TO: Readonly<Record<string, View>> = {
  [PRESET_NAMES.spec]: "spec",
};

/** The name on a recording's one view-name button, since the fixtures hold no address: at
 *  390×844 the view chooser of the base and of N's head is one button named for the view it
 *  draws. Undefined where the recording holds none or several, as each recording at 1440×900
 *  holds every view's name, so the rule of `BASE_PRESS_WENT_TO` applies to no state there. */
function recordedView(held: StateInventory): string | undefined {
  const names: readonly string[] = Object.values(PRESET_NAMES);
  const named = held.controls.filter((one) => one.role === "button" && names.includes(one.name));
  return named.length === 1 ? named[0]?.name : undefined;
}

// SLOW(>=2s): the views seed, then at two sizes every state of every view loaded and read whole
// once the page has stopped changing.
test("A16 records each view's controls, links and words, at 390×844 and 1440×900, for the inventory @views", async ({
  browser,
}, testInfo) => {
  // A recorder, not a check: it reads the page it runs on, so it runs only where a person asks it
  // to record (the file's head).
  test.skip(
    !guard("RECORD_VIEWS_INVENTORY", "record the views' inventory"),
    "set RECORD_VIEWS_INVENTORY=1 to record the inventory"
  );
  test.setTimeout(1_800_000);
  const seed = seeded();
  const commit = execFileSync("git", ["rev-parse", "HEAD"], {
    cwd: fileURLToPath(new URL(".", import.meta.url)),
    encoding: "utf8",
  }).trim();
  expect(commit, "git rev-parse HEAD answered no commit").toMatch(/^[0-9a-f]{40}$/);
  const states: Record<string, StateInventory> = {};
  for (const size of INVENTORY_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      for (const state of INVENTORY_STATES) {
        await openView(page, seed, state.view);
        if (!(await state.open(page, seed))) continue;
        const { controls, links, words } = await readInventory(page);
        expect(controls.length, `${stateKey(state, size)} offers no control`).toBeGreaterThan(0);
        states[stateKey(state, size)] = { controls, links, words };
      }
    });
  }
  const fixture: ViewsInventory = {
    commit,
    notes: INVENTORY_NOTES,
    recordedAt: new Date().toISOString(),
    states,
  };
  const printed = JSON.stringify(fixture, null, 1);
  console.log("VIEWS-INVENTORY-BEGIN");
  for (const line of printed.split("\n")) console.log(line);
  console.log("VIEWS-INVENTORY-END");
  await writeFile(testInfo.outputPath("issue-page-views-inventory.json"), `${printed}\n`);
});

// A count is data, not a control: each recorded name and line of words is matched with its
// numbers read as any number ("Waiting on you (82)" by "Waiting on you (81)", "Inbox 81" by
// "Inbox 80"), since the seed's state, and the focus rows' issues, move those counts between a
// recording and a reading. A link is matched by its address, whatever its name says. A control
// the page no longer draws still fails by name: "7 earlier results" is lost where no
// "N earlier results" stands at all (`notCarried`).
// SLOW(>=2s): the views seed, then at two sizes every recorded state loaded once as it is and
// once for each press of part 5 and part 6, and read whole after each place of each press.
test("A16 each control, link and word the views held at the base is in the page or one press away @views", async ({
  browser,
}) => {
  test.setTimeout(1_800_000);
  const seed = seeded();
  const inventories: [string, ViewsInventory][] = [];
  const read = async (name: string, path: string) => {
    const text = await readFile(path, "utf8").catch(() => null);
    expect(
      text,
      `the ${name} inventory ${path} is missing: record it (RECORD_VIEWS_INVENTORY=1)`
    ).not.toBeNull();
    inventories.push([name, JSON.parse(text ?? "{}") as ViewsInventory]);
  };
  await read("base", FIXTURES.base);
  if (existsSync(new URL("../web/src/features/issue-page/VersionControl.tsx", import.meta.url))) {
    await read("N", FIXTURES.n);
  }
  console.log(`A16 read inventories: ${inventories.map(([name]) => name).join(", ")}`);
  for (const [name, inventory] of inventories) {
    if (name !== "N") continue;
    console.log(`A16 N inventory commit: ${inventory.commit}`);
    console.log(
      "A16 N inventory scope: the stock nine logical states observe the Version trigger alone. " +
        "The version picker, Name version and Copy reference remain covered by N's own " +
        "e2e/issue-page-n-documents.ts rows."
    );
  }
  const lost: string[] = [];
  /** The recordings the "went to Spec" rule applies to, for the row's output. */
  const wentReadings: string[] = [];
  /** What the page offers in `view`'s state `open`, as it is and after each place of each press
   *  (`PART_SIX_PRESSES`); none where the state draws nothing. The state is loaded again before
   *  each press but the first, which presses the page the state's own reading was read on, and
   *  for no press whose place the state does not draw (`target`), which presses nothing there. */
  const readState = async (
    page: Page,
    view: View,
    open: (page: Page, seed: ViewsSeed) => Promise<boolean>
  ): Promise<PageReading[]> => {
    const readings: PageReading[] = [];
    await openView(page, seed, view);
    if (!(await open(page, seed))) return readings;
    readings.push(await readInventory(page));
    const pressing: (typeof PART_SIX_PRESSES)[number][] = [];
    for (const press of PART_SIX_PRESSES) {
      const target = press.target?.(page);
      const drawn =
        target === undefined
          ? "drawn"
          : await settledState(`the place of ${press.name}`, [
              ["drawn", target],
              ["none", viewRow(page)],
            ]);
      if (drawn === "drawn") pressing.push(press);
    }
    for (const [index, press] of pressing.entries()) {
      if (index > 0) {
        await openView(page, seed, view);
        if (!(await open(page, seed))) continue;
      }
      for (let at = 0; await press.press(page, at); at += 1) {
        readings.push(await readInventory(page));
      }
    }
    return readings;
  };
  /** Each view's loaded state, read once at each size: the state's own row and a press of
   *  another state that went to the view (`BASE_PRESS_WENT_TO`) read the same page. */
  let loaded = new Map<View, PageReading[]>();
  const readLoaded = async (page: Page, view: View): Promise<PageReading[]> => {
    const held = loaded.get(view);
    if (held !== undefined) return held;
    const read = await readState(page, view, async () => true);
    loaded.set(view, read);
    return read;
  };
  for (const size of INVENTORY_SIZES) {
    loaded = new Map();
    await withViews(browser, seed, size, async (page) => {
      for (const state of INVENTORY_STATES) {
        const key = stateKey(state, size);
        const recorded = inventories.flatMap(([name, inventory]) => {
          const held = inventory.states[key];
          return held === undefined ? [] : [[name, held] as const];
        });
        if (recorded.length === 0) continue;
        await keepNewReply(seed);
        const readings =
          state.name === "loaded"
            ? await readLoaded(page, state.view)
            : await readState(page, state.view, state.open);
        // Where a recording's one view-name button names another view than the state's own, the
        // press took the reader there, and the recording holds that view's page under this
        // state's name: what the head draws there, one press away from the state, is read for
        // that recording, the base's or N's (`BASE_PRESS_WENT_TO`, keyed by the button's name).
        for (const [name, held] of recorded) {
          const button = recordedView(held);
          const went = button === undefined ? undefined : BASE_PRESS_WENT_TO[button];
          const wentThere = went !== undefined && went !== state.view;
          if (wentThere) {
            wentReadings.push(
              `${name} "${key}" (its one view-name button reads "${button}"; dispatch://INFRA-6968/comment/9abe432f-94dc-4a49-a599-bcc11e230e2f)`
            );
          }
          const against = wentThere ? [...readings, ...(await readLoaded(page, went))] : readings;
          if (against.length === 0) {
            lost.push(`${name} inventory, ${key}: the page draws nothing of this state`);
            continue;
          }
          const merged = mergeInventories(against);
          const reading: PageReading = { ...merged, header: against.some((one) => one.header) };
          lost.push(...notCarried(held, reading, `${name} inventory, ${key}`));
        }
      }
    });
  }
  // The "went to Spec" rule and its source, named in the row's output.
  for (const line of wentReadings.length === 0 ? ["none"] : wentReadings) {
    console.log(`A16 went-to-Spec readings: ${line}`);
  }
  for (const [name, inventory] of inventories) {
    const known = new Set(
      INVENTORY_SIZES.flatMap((size) => INVENTORY_STATES.map((state) => stateKey(state, size)))
    );
    const unread = Object.keys(inventory.states).filter((key) => !known.has(key));
    expect(unread, `the ${name} inventory records states this row cannot open`).toEqual([]);
  }
  expect(
    lost,
    `what the views held at the base and no longer offer within one press:\n${lost.join("\n")}`
  ).toEqual([]);
});

/**
 * Leaves the seed's reader a thread with a reply they have not read, as the recordings had: the
 * Threads control in the view row draws "N with new replies to you" while one waits, and nothing
 * after its name where none does (dispatch://INFRA-5704/spec#b-r-control). Every row before A16
 * reads the seed as its reader, and the outline marks a thread read once the row of its newest
 * reply has been on the screen for a second (`outline-thread-read.tsx`): drawn at every level at
 * every width (design part 5.1), the rows' pages read each of the reader's threads, so by A16
 * none waited and the words were in no page (builds Job e2e-rows-c762g: 78 marks before A16, none
 * of the reader's replies unread in it). Where none waits, a planner's reply to the reader's last
 * plain thread, which no state of A16 brings on the screen, makes one wait again.
 */
async function keepNewReply(seed: ViewsSeed): Promise<void> {
  const waiting = await listMyReplies({ issue: seed.key });
  if ((waiting.rows ?? []).length > 0) return;
  await createComment(
    seed.key,
    { body: "A new reply to the reader's last thread.", reply_to: seed.comments.late },
    asPlanner
  );
}

// The lines of the design's part 3.3, one row each.

// SLOW(>=2s): the views seed, then Conversation loaded at 1440 px and scrolled to a thread near
// the outline's end. The thread is thirty before the reader's last, which a scroll brings to the
// column's top: the last never comes up so far, and the row at the column's top is then another
// (design part 3.2: the mark stands on the entry of the row at the column's top, at the page's
// end too, as the heading line names that row's node, part 5.1).
test("A17 a scroll moves the current mark to the entry of the row at the column's top, in the pane's view @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await openView(page, seed, "conversation");
    await expect(contentsPane(page), "the pane does not stand at 1440×900").toBeVisible();
    await scrollRowToTop(page, seed.comments.nearEnd);
    await expect
      .poll(
        async () => {
          const shown = await shownEntries(contentsPane(page));
          return { current: shown.current, shown: shown.shown.includes(seed.comments.nearEnd) };
        },
        {
          message:
            "after a scroll the current mark is not on the entry of the row at the column's top, in the pane's view",
        }
      )
      .toEqual({ current: seed.comments.nearEnd, shown: true });
  });
});

// SLOW(>=2s): the views seed, then Conversation loaded at 390 px and the Outline sheet opened.
test("A17 a press on the Outline control opens the sheet from the top of the screen, the focus on the current entry @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    await openView(page, seed, "conversation", { search: `?comment=${seed.comments.late}` });
    await settleAfter(page, () => outlineControl(page).click());
    await expect(outlineSheet(page), "the Outline control opened no sheet").toBeVisible();
    const sheetTop = (await outlineSheet(page).boundingBox())?.y ?? Number.NaN;
    expect(
      Math.abs(sheetTop),
      "the sheet does not stand from the top of the screen"
    ).toBeLessThanOrEqual(1);
    await expect(
      inShort(page).and(outlineSheet(page).locator("*")),
      "below 1024 px the sheet holds In short"
    ).toHaveCount(0);
    await expect(
      contentsEntry(outlineSheet(page), seed.comments.late),
      "the focus is not on the current entry"
    ).toBeFocused();
  });
});

// SLOW(>=2s): the views seed, then Conversation loaded at 390 px, the sheet opened and an entry
// pressed.
test("A17 a press on an entry closes the sheet and puts the outline at the entry's row, the focus on that row @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    await openView(page, seed, "conversation");
    await settleAfter(page, () => outlineControl(page).click());
    // The reader's thread under an open question stands a level down in the outline, its entry
    // under the question's: below 1024 px the base's `goToNode` zooms the outline to the entry's
    // parent (`IssueTree.tsx`, the one-node-at-a-time reading), so the outline is not at the
    // entry's row but at its question alone. An entry of the first level zooms to the issue,
    // which hides nothing, and would hold whatever the outline does.
    await settleAfter(page, () => contentsEntry(outlineSheet(page), seed.comments.nested).click());
    await expect(outlineSheet(page), "the sheet stayed open after a press on an entry").toHaveCount(
      0
    );
    await expect
      .poll(() => focusedNodeId(page), { message: "the focus is not on the entry's row" })
      .toBe(seed.comments.nested);
    // The whole outline, every level drawn, is at the entry's row: a thread of another branch is
    // still in the page.
    await expect(
      rowOf(page, seed.comments.late),
      "the outline is zoomed into the entry's branch, not at its row"
    ).toHaveCount(1);
    const top = await settledTop(rowOf(page, seed.comments.nested));
    expect(
      top !== null && top >= 0 && top < PHONE.height,
      "the entry's row is not on the screen"
    ).toBe(true);
  });
});

// SLOW(>=2s): the views seed, then at three sizes each of two views loaded cold at the fixed address
// of one of its groups, and the group's place read once its first row took the focus.
test("A17 a cold load of /verification#no-statement and of /decisions#part-yours lands on the group, its heading at the view row's foot @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  for (const size of [PHONE, LANDSCAPE_TABLET, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const [view, group, fragment] of [
        ["verification", NO_STATEMENT_GROUP, "#no-statement"],
        ["decisions", "yours", "#part-yours"],
      ] as const) {
        await openView(page, seed, view, { search: fragment });
        expect(
          new URL(page.url()).hash,
          `a load of ${view} at ${sizeName(size)} lost the fragment of ${group}`
        ).toBe(fragment);
        await expectGroupAtTheTop(
          page,
          view,
          group,
          `after a cold load of ${fragment} at ${sizeName(size)}`
        );
      }
    });
  }
});

// SLOW(>=2s): the views seed, then at two sizes Verification loaded, the pane read or the sheet
// opened, and its "Serve no statement" index line pressed.
test("A17 a press on Verification's \"Serve no statement\" index line lands the group at the view row's foot and writes #no-statement @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      await openView(page, seed, "verification");
      const { scope } = await outlineScope(page, size);
      const line = indexEntry(scope, NO_STATEMENT_GROUP);
      await settleAfter(page, () => (size.touch ? line.tap() : line.click()));
      await expect(
        page,
        `the press of "Serve no statement" wrote no #no-statement at ${sizeName(size)}`
      ).toHaveURL((url) =>
        namesGroup(url, seed, "verification", NO_STATEMENT_GROUP, "#no-statement")
      );
      await expectGroupAtTheTop(
        page,
        "verification",
        NO_STATEMENT_GROUP,
        `after the press of "Serve no statement" at ${sizeName(size)}`
      );
    });
  }
});

// SLOW(>=2s): the views seed, then the sheet opened and closed three ways, at 390 px and at
// 1024 px with Details open.
test("A17 Escape, Close or a press on the shade closes the sheet and leaves the focus on the Outline control @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    await openView(page, seed, "conversation");
    for (const close of ["Escape", "Close"] as const) {
      await outlineControl(page).click();
      await expect(outlineSheet(page)).toBeVisible();
      if (close === "Escape") await page.keyboard.press("Escape");
      else
        await outlineSheet(page)
          .getByRole("button", { exact: true, name: CONTROL_LABELS.close })
          .click();
      await expect(outlineSheet(page), `${close} left the sheet open`).toHaveCount(0);
      await expect(
        outlineControl(page),
        `${close} left the focus off the Outline control`
      ).toBeFocused();
    }
  });
  await withViews(browser, seed, LANDSCAPE_TABLET, async (page) => {
    await openView(page, seed, "conversation");
    await openDetails(page);
    await expect(
      outlineControl(page),
      "with Details open at 1024 px the pane gave way to no Outline control"
    ).toBeVisible();
    await outlineControl(page).click();
    const drawn = await outlineSheet(page).boundingBox();
    expect(drawn, "the Outline control opened no side sheet at 1024 px").not.toBeNull();
    await page.mouse.click((drawn?.x ?? 0) + (drawn?.width ?? 0) + 40, LANDSCAPE_TABLET.height / 2);
    await expect(outlineSheet(page), "a press on the shade left the sheet open").toHaveCount(0);
    await expect(
      outlineControl(page),
      "a press on the shade left the focus off the Outline control"
    ).toBeFocused();
  });
});

/** Fails unless the pane is gone, the Outline control stands first in the view row and In short
 *  stands above the view's first row, outside the pane. */
async function expectPaneGaveWay(page: Page, where: string): Promise<void> {
  await expect(contentsPane(page), `the pane still stands ${where}`).toBeHidden();
  await expectOutlineFirst(page, where);
  await expect(inShort(page), `In short is not drawn ${where}`).toBeVisible();
  const order = await settledValue("In short against the view's first row", () =>
    page.evaluate(() => {
      const brief = document.querySelector('[data-testid="issue-three-things"]');
      const first = [...document.querySelectorAll("[data-issue-page] [data-node-row]")].find(
        (row) => row.closest('[data-testid="issue-three-things"]') === null && row.checkVisibility()
      );
      return {
        above:
          brief !== null &&
          first !== undefined &&
          brief.getBoundingClientRect().bottom <= first.getBoundingClientRect().top + 1,
      };
    })
  );
  expect(order.above, `In short does not stand above the view's first row ${where}`).toBe(true);
}

// SLOW(>=2s): the views seed, then Conversation loaded at 1024 px and Details opened.
test("A17 Details opening where the column would keep less than 600 px makes the pane give way to the Outline control @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, LANDSCAPE_TABLET, async (page) => {
    await openView(page, seed, "conversation");
    await expect(
      contentsPane(page),
      "the pane does not stand at 1024×768 with Details closed"
    ).toBeVisible();
    await openDetails(page);
    await expectPaneGaveWay(page, "with Details open at 1024×768");
  });
});

/** The pane's line of the reader's place, the one line that carries the current mark (the
 *  architect's ruling 1). */
function paneLine(page: Page): Locator {
  return contentsPane(page).locator(
    '[data-contents-entry][aria-selected="true"], [data-index-entry][aria-current="location"]'
  );
}

// SLOW(>=2s): the views seed, then Conversation loaded at 1024 px and Details opened and closed.
test("A17 Details closing brings the pane back with In short in it @views", async ({ browser }) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, LANDSCAPE_TABLET, async (page) => {
    // At a thread's address, so a Contents entry is the reader's place.
    await openView(page, seed, "conversation", { search: `?comment=${seed.comments.early}` });
    await openDetails(page);
    await expect(
      contentsPane(page),
      "the pane did not give way to Details at 1024×768"
    ).toBeHidden();
    await closeDetails(page);
    await expect(
      contentsPane(page),
      "the pane did not stand again once Details closed"
    ).toBeVisible();
    await expect(
      contentsPane(page).getByTestId("issue-three-things"),
      "In short is not in the pane again"
    ).toBeVisible();
    // The reader's close opened the pane: the focus is on its line of the reader's place.
    await expect(
      paneLine(page),
      "Details closing left the pane's line without the focus"
    ).toBeFocused();
  });
});

// SLOW(>=2s): the views seed, then at 1024 and 1440 px Conversation and Spec loaded.
test("A17 at a load the pane's line of the reader's place is in view and the focus is where the view puts it, not in the pane @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  for (const size of [LANDSCAPE_TABLET, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const [view, search, line] of [
        ["conversation", `?comment=${seed.comments.early}`, seed.comments.early],
        ["spec", "", seed.statements[0] ?? ""],
      ] as const) {
        const where = `${view} at ${sizeName(size)}`;
        await openView(page, seed, view, { search });
        const shown = await shownEntries(contentsPane(page));
        expect(shown.current, `the pane's mark is not on the reader's place in ${where}`).toBe(
          line
        );
        expect(
          shown.shown,
          `the pane's line of the reader's place is not in view in ${where}`
        ).toContain(line);
        const inPane = await settledValue("where the focus is", () =>
          page.evaluate(
            () => document.activeElement?.closest('[data-testid="issue-contents"]') != null
          )
        );
        expect(inPane, `a load put the focus in the pane in ${where}`).toBe(false);
      }
    });
  }
});

/** Loads Conversation at 1440 px and hides the pane by its Hide. */
async function hidePane(page: Page, seed: ViewsSeed): Promise<void> {
  await openView(page, seed, "conversation");
  await expect(hideControl(page), "the pane draws no Hide at 1440×900").toBeVisible();
  await hideControl(page).click();
}

// SLOW(>=2s): the views seed, then Conversation loaded at 1440 px and the pane hidden.
test("A17 Hide takes the pane away, puts the Outline control first and In short above the view's first row @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await hidePane(page, seed);
    await expectPaneGaveWay(page, "once Hide was pressed at 1440×900");
  });
});

// SLOW(>=2s): the views seed, then Conversation loaded at 1440 px, the pane hidden and the page
// loaded again.
test("A17 a pane the reader hid stays hidden across a reload @views", async ({ browser }) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await hidePane(page, seed);
    await openView(page, seed, "conversation");
    await expect(
      outlineControl(page),
      "the reload drew no Outline control in the hidden pane's place"
    ).toBeVisible();
    await expect(
      contentsPane(page),
      "the pane the reader hid stands again after a reload"
    ).toBeHidden();
  });
});

// SLOW(>=2s): the views seed, then Conversation loaded at 1440 px, the pane hidden, shown by the
// Outline control and the page loaded again.
test("A17 the Outline control shows the hidden pane again, and the choice is kept as shown @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await hidePane(page, seed);
    // At a thread's address, so a Contents entry is the reader's place.
    await openView(page, seed, "conversation", { search: `?comment=${seed.comments.early}` });
    await outlineControl(page).click();
    await expect(
      contentsPane(page),
      "the Outline control did not show the pane again"
    ).toBeVisible();
    // The reader opened the pane: the focus is on its line of the reader's place.
    await expect(
      paneLine(page),
      "the pane the Outline control showed holds no focus on its line of the reader's place"
    ).toBeFocused();
    await openView(page, seed, "conversation");
    await expect(
      contentsPane(page),
      "the choice to show the pane was not kept across a reload"
    ).toBeVisible();
  });
});

/** The pane's own scroll, its scroller's `scrollTop`, once two reads a poll apart agree. */
function paneScroll(page: Page, what: string): Promise<number> {
  return settledValue(what, () =>
    contentsPane(page).evaluate((pane) => Math.round(pane.scrollTop))
  );
}

/** The content column's left edge and width (`[data-testid="issue-column"]`), once two reads a
 *  poll apart agree. */
function columnEdges(
  page: Page,
  what: string
): Promise<{ readonly left: number; readonly width: number }> {
  return settledValue(what, () =>
    page.getByTestId("issue-column").evaluate((column) => {
      const { left, width } = column.getBoundingClientRect();
      return { left, width };
    })
  );
}

/** One of Decisions' parts as a line of the page counts it: its token and its count. */
interface PartCount {
  readonly count: string;
  readonly part: string;
}

/** Decisions' parts as the view's header counts them, each of its links
 *  (`[data-decisions-header-part]`) by its part and the count it draws, and as `pane`'s index
 *  lists them, each of its lines (`[data-index-entry]`) by its part and its count
 *  (`[data-index-part="count"]`), in the order each draws them, once two reads a poll apart
 *  agree. */
function decisionsParts(
  pane: Locator
): Promise<{ readonly counted: readonly PartCount[]; readonly indexed: readonly PartCount[] }> {
  return settledValue("Decisions' parts in the view's header and in the pane's index", () =>
    pane.evaluate((root) => ({
      counted: [
        ...document.querySelectorAll(
          "[data-issue-page] [data-view-header] [data-decisions-header-part]"
        ),
      ].map((link) => ({
        count: (link.querySelector("[data-author-text]")?.textContent ?? "").replace(/\D/g, ""),
        part: link.getAttribute("data-decisions-header-part") ?? "",
      })),
      indexed: [...root.querySelectorAll("[data-index-entry]")].map((line) => ({
        count: (line.querySelector('[data-index-part="count"]')?.textContent ?? "").replace(
          /\D/g,
          ""
        ),
        part: line.getAttribute("data-index-entry") ?? "",
      })),
    }))
  );
}

// SLOW(>=2s): the views seed, then Threads loaded cold at 1440 px and its column read, Decisions
// loaded with its agents part on, an entry of the pane folded and the pane turned by the wheel to
// In short, then Threads pressed and Decisions pressed.
test("A17 a press of Threads under Decisions leaves the pane in the document, hidden and out of the column's flow, and a press of Decisions shows it again with its scroll and its folds, drawn at the address the press shows @views", async ({
  browser,
}) => {
  // The pane hidden under Threads draws nothing again and reads the address it stood at
  // (`contents-frame.tsx`'s `HeldWhileHidden`, `useStoodAt`); shown again, it draws once, at the
  // address then shown, with its scroll and its folds kept (the architect's ruling,
  // dispatch://INFRA-6968/comment/fd26e606-661d-4bc4-bf6f-3d099d4d8dd9). Decisions is loaded with
  // its agents part on (`?state=agents`), which a press of a view does not carry: the press keeps
  // the words (`?q=`) alone (`IssuePresets.tsx`'s `press`). So the press of Decisions after
  // Threads shows `/decisions`, whose index lists every part, where the pane hid with that one
  // part: drawn at the address it hid at, it lists and marks the agents part alone.
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    // Threads' column at a cold load, where no pane has stood: the room it takes with no pane
    // beside it.
    const traffic = watchApiRequests(page);
    await gotoIssue(page, presetPath(seed.key, "threads"));
    await expectLoadSettled(traffic);
    await expect(threadsView(page), "a cold load of Threads drew no Threads view").toBeVisible();
    const cold = await columnEdges(page, "Threads' column at a cold load");
    await openView(page, seed, "decisions", { search: "?state=agents" });
    const pane = contentsPane(page);
    await expect(pane, "the pane does not stand under Decisions at 1440×900").toBeVisible();
    const opened = await paneScroll(page, "the pane's scroll as it opened");
    const narrowed = await decisionsParts(pane);
    expect(
      narrowed.counted.map(({ part }) => part),
      "Decisions' header at ?state=agents does not count the agents part alone"
    ).toEqual(["agents"]);
    expect(
      narrowed.indexed,
      "the pane's index under Decisions at ?state=agents does not list the part the view's header counts"
    ).toEqual(narrowed.counted);
    // The pane's landmark, as the accessibility tree names it: here once, and under Threads none.
    const landmark = page.getByRole("complementary", {
      exact: true,
      name: CONTROL_LABELS.contents,
    });
    await expect(
      landmark,
      "the pane under Decisions is not the one Contents landmark of the accessibility tree"
    ).toHaveCount(1);
    // The pane's first Contents entry that holds entries, folded by its fold control: the list's
    // folds are its own state (`IssueContents.tsx`'s `ContentsList`), which a pane taken out of
    // the document and drawn again has lost.
    const holder = pane.locator("[data-contents-entry][aria-expanded]").first();
    await expect(
      holder,
      "the pane's first Contents entry that holds entries is not open under Decisions"
    ).toHaveAttribute("aria-expanded", "true");
    await holder.getByRole("button", { exact: true, name: CONTROL_LABELS.fold }).click();
    await expect(holder, "its fold control did not fold the entry").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    // The reader's wheel over the pane turns the pane's own scroller, away from where it opened,
    // to the middle of In short, its first section. The index under it, which the press of
    // Decisions draws anew for the address it shows, then stands below all the reader sees, so
    // nothing the reader sees moves as the pane shows again, and no keeping of what is in view,
    // the page's (`IssueContents.tsx`'s `useScrollerPlace`) or the browser's, turns the scroller.
    const toInShort = await settledValue("where In short's middle stands in the pane", () =>
      pane.evaluate((scroller) => {
        const section = scroller.querySelector('[data-testid="issue-three-things"]');
        if (section === null) return null;
        const box = section.getBoundingClientRect();
        const top = scroller.getBoundingClientRect().top + scroller.clientTop;
        return Math.round(box.top + box.height / 2 - top);
      })
    );
    expect(toInShort, "the pane under Decisions holds no In short").not.toBeNull();
    await pane.hover();
    await page.mouse.wheel(0, toInShort ?? 0);
    const scrolled = await paneScroll(page, "the pane's scroll after the wheel");
    expect(scrolled, "the wheel over the pane did not turn it from where it opened").not.toBe(
      opened
    );
    await settleAfter(page, () => pickPreset(page, PRESET_NAMES.threads));
    await expect(threadsView(page), "the press of Threads drew no Threads view").toBeVisible();
    // The pane's own mark, shown or hidden: `contentsPane` is the one shown.
    const kept = page.getByTestId("issue-contents");
    await expect(kept, "the press of Threads took the pane out of the document").toHaveCount(1);
    await expect(kept, "the pane under Threads is still shown").toBeHidden();
    await expect(
      kept,
      "the pane under Threads has no `content-visibility: hidden`, so the browser renders what it holds"
    ).toHaveCSS("content-visibility", "hidden");
    await expect(
      kept,
      "the pane under Threads is not inert: it stays in the tab order and the accessibility tree, and takes presses"
    ).toHaveJSProperty("inert", true);
    await expect(
      landmark,
      "the hidden pane's Contents landmark is still in the accessibility tree under Threads"
    ).toHaveCount(0);
    expect(
      await kept.evaluate((hidden) => {
        const box = hidden.getBoundingClientRect();
        const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
        return hit !== null && hidden.contains(hit);
      }),
      "document.elementFromPoint at the centre of the hidden pane's box answers a node of the pane, so it takes presses under Threads"
    ).toBe(false);
    expect(
      await columnEdges(page, "Threads' column after the press of Threads"),
      "Threads' column beside the hidden pane does not take the room it takes at a cold load of Threads: the pane still stands in the column's flow"
    ).toEqual(cold);
    await settleAfter(page, () => pickPreset(page, PRESET_NAMES.decisions));
    await expect(pane, "the press of Decisions did not show the pane again").toBeVisible();
    await expect(
      holder,
      "the pane shown again under Decisions opened the entry the reader folded"
    ).toHaveAttribute("aria-expanded", "false");
    expect(
      await paneScroll(page, "the pane's scroll once it is shown again"),
      `the pane shown again under Decisions does not stand where the reader scrolled it, ${scrolled} px down`
    ).toBe(scrolled);
    // Shown again, the pane draws at the address the press shows, with no part on: its index
    // lists every part the view's header counts there, with its count, and its current mark is
    // on the line of the reader's place, the group the heading line names, else, at the view's
    // top, the index's first line.
    const shown = await decisionsParts(pane);
    expect(
      shown.counted.length,
      "the press of Decisions shows an address whose header counts no part but the agents part, so the pane has no other index to draw"
    ).toBeGreaterThan(1);
    expect(
      shown.indexed,
      "the pane shown again under Decisions does not list the parts the view's header counts at the address the press shows: it draws the address it was hidden at"
    ).toEqual(shown.counted);
    const heading = await headingReading(page, "decisions");
    expect(
      (await shownEntries(pane)).current,
      "the pane shown again under Decisions does not mark the line of the reader's place at the address the press shows"
    ).toBe(heading.stuck[0]?.id ?? shown.counted[0]?.part);
  });
});

// SLOW(>=2s): the views seed, then Threads and Dashboard each loaded cold at 1440 px.
test("A17 a cold load of Threads or of Dashboard, no view that draws the pane opened yet, ends with no pane in the document, hidden or not @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    // The pane's own mark, shown or hidden, which the row above sees match the pane hidden under
    // Threads.
    const anyPane = page.getByTestId("issue-contents");
    for (const [preset, view] of [
      ["threads", threadsView(page)],
      ["dashboard", issuePage(page).locator("[data-dashboard]")],
    ] as const) {
      const where = `a cold load of ${PRESET_NAMES[preset]} at 1440×900`;
      const traffic = watchApiRequests(page);
      await gotoIssue(page, presetPath(seed.key, preset));
      await expectLoadSettled(traffic);
      await expect(view, `${where} drew no ${PRESET_NAMES[preset]} view`).toBeVisible();
      await expect(
        anyPane,
        `${where}, with no view that draws the pane opened yet, put the pane in the document`
      ).toHaveCount(0);
    }
  });
});

// SLOW(>=2s): the views seed, then Decisions loaded at 1440 px, Details opened and a row focused,
// then Threads pressed by the pointer.
test("A17 a press of Threads from a focused Decisions row leaves Details on the issue's own facts, not the row's @views", async ({
  browser,
}) => {
  // The press takes the focus off the view it leaves before it navigates (`tree-focus.ts`'s
  // `leaveTheView`), so the view's own blur clears the node Details draws, as `focused-node.tsx`'s
  // rule says for a focus that leaves the tree for anywhere but Details, and Threads sets none:
  // "The row you are on" (root R14) then names no row that is off the screen (this issue's
  // architect, dispatch://INFRA-6968/comment/c0a8b785-5d4e-4e81-9b2c-0570db13a647).
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await openView(page, seed, "decisions");
    await openDetails(page);
    const row = issuePage(page).locator("[data-decisions-body] [data-node-row]").first();
    await expect(row, "Decisions draws no row at 1440×900").toHaveCount(1);
    await row.focus();
    const node = await focusedNodeId(page);
    expect(node, "the focus is on no Decisions row").not.toBeNull();
    const facts = page.getByTestId("desktop-margin-shell").getByTestId("focused-node-facts");
    await expect(facts, "Details draws no facts of the focused Decisions row").toHaveAttribute(
      "data-focused-node",
      node ?? ""
    );
    await settleAfter(page, () => pickPreset(page, PRESET_NAMES.threads));
    await expect(threadsView(page), "the press of Threads drew no Threads view").toBeVisible();
    await expect(
      facts,
      "Details still draws the facts of the Decisions row the press left, not the issue's own"
    ).toHaveAttribute("data-focused-node", seed.key);
  });
});

// SLOW(>=2s): the views seed, then Decisions loaded at 1440 px, Details opened and a row focused,
// then Threads opened by its chord.
test("A17 t t from a focused Decisions row leaves Details on the issue's own facts, as a press of Threads does @views", async ({
  browser,
}) => {
  // The chord takes the focus off the view it leaves before it navigates, as the pointer's press
  // does (`useIssueKeymap.ts`, `tree-focus.ts`'s `leaveTheView`): one move, one end state, by any
  // device (this issue's architect,
  // dispatch://INFRA-6968/comment/332a2c70-472a-45ac-a1b9-b8eb663cf730). Without it the commit
  // took the focused row out, React ran no blur of the view, and Details kept the row's facts.
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await openView(page, seed, "decisions");
    await openDetails(page);
    const row = issuePage(page).locator("[data-decisions-body] [data-node-row]").first();
    await expect(row, "Decisions draws no row at 1440×900").toHaveCount(1);
    await row.focus();
    const node = await focusedNodeId(page);
    expect(node, "the focus is on no Decisions row").not.toBeNull();
    const facts = page.getByTestId("desktop-margin-shell").getByTestId("focused-node-facts");
    await expect(facts, "Details draws no facts of the focused Decisions row").toHaveAttribute(
      "data-focused-node",
      node ?? ""
    );
    await settleAfter(page, () => pressChord(page, ["t", "t"]));
    await expect(threadsView(page), "t t drew no Threads view").toBeVisible();
    await expect(
      facts,
      "Details still draws the facts of the Decisions row t t left, not the issue's own"
    ).toHaveAttribute("data-focused-node", seed.key);
  });
});

// SLOW(>=2s): the views seed, then Conversation loaded at 1440 px, In short folded and the view
// switched to Spec and back.
test("A17 In short folded stays folded across a move to another view and back, in the load @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await openView(page, seed, "conversation");
    const heading = sectionHeading(contentsPane(page), SECTIONS.in_short);
    await expect(heading, "the pane's In short has no heading line to fold").toBeVisible();
    await heading.click();
    await expect(heading).toHaveAttribute("aria-expanded", "false");
    await pickPreset(page, "Spec");
    await pickPreset(page, "Conversation");
    await expect(
      sectionHeading(contentsPane(page), SECTIONS.in_short),
      "In short opened again after a move to Spec and back"
    ).toHaveAttribute("aria-expanded", "false");
  });
});

// SLOW(>=2s): the views seed, then at three sizes two views loaded and `t f` pressed.
test("A17 t f opens the Filter menu with the caret in its words box, at every width @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  for (const size of [LANDSCAPE_TABLET, DESKTOP, PHONE]) {
    await withViews(browser, seed, size, async (page) => {
      for (const view of ["conversation", "verification"] as const) {
        await openView(page, seed, view);
        await expect(filterMenu(page)).toHaveCount(0);
        await pressChord(page, ["t", "f"]);
        await expect(
          filterMenu(page),
          `t f opened no Filter menu on ${view} at ${sizeName(size)}`
        ).toBeVisible();
        await expect(
          wordsBox(page),
          `t f left the caret out of the words box on ${view} at ${sizeName(size)}`
        ).toBeFocused();
      }
    });
  }
});

// SLOW(>=2s): the views seed, then at three sizes the landing issue loaded and scrolled by wheel,
// key and touch, its question reworded by the agent, each waited on until the reads went quiet.
test("A17 once the landing put its row on the screen, the page stays where the reader scrolled @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const gestures: readonly (readonly [ViewSize, string, (page: Page) => Promise<void>])[] = [
    [DESKTOP, "a wheel", (page) => page.mouse.wheel(0, -600)],
    [LANDSCAPE_TABLET, "a key", (page) => page.keyboard.press("PageUp")],
    [PHONE, "a finger", (page) => touchDrag(page, { x: 195, y: 300 }, { x: 195, y: 700 }, 0)],
  ];
  for (const [size, gesture, scroll] of gestures) {
    await withViews(browser, seed, size, async (page) => {
      const landedAt = await landed(page, seed);
      await page.mouse.move(size.width / 2, size.height / 2);
      await settleAfter(page, () => scroll(page));
      const scrolled = await settledValue("where the reader scrolled", () =>
        page.evaluate(() => window.scrollY)
      );
      expect(scrolled, `${gesture} at ${sizeName(size)} did not scroll the page up`).toBeLessThan(
        landedAt - 100
      );
      await rewordLandingQuestion(page, seed);
      const later = await settledValue("where the page stands later", () =>
        page.evaluate(() => window.scrollY)
      );
      expect(
        Math.abs(later - scrolled),
        `the page moved back toward its landing after ${gesture} at ${sizeName(size)}`
      ).toBeLessThanOrEqual(1);
    });
  }
});

// SLOW(>=2s): the views seed, then Verification loaded at 1440 px, its groups read, scrolled and
// their pages drawn.
test("A18 a group of more than 50 checks draws 50 under its sticking heading and a control draws the rest @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    await openView(page, seed, "verification");
    const checksOf = (id: string) =>
      group(page, id).locator('[data-node-row][data-node-type="check"]');
    await expect(
      checksOf(seed.covered),
      "the covered statement's group does not draw 50 of its 60 checks"
    ).toHaveCount(50);
    await expect(
      group(page, seed.covered),
      "the covered group's last line does not count its children's checks"
    ).toContainText(`${VIEWS_SIZES.childChecks} checks of child issues, not drawn here`);
    await scrollRowToTop(page, seed.checks[25]?.id ?? "");
    const heading = await headingReading(page, "verification");
    expect(
      heading.stuck.map((line) => line.id),
      "the covered group's heading does not stay under the view row"
    ).toEqual([seed.covered]);
    const rest = group(page, seed.covered).getByRole("button", { exact: true, name: "10 more" });
    await expect(rest, 'the covered group draws no "10 more"').toBeVisible();
    await settleAfter(page, () => rest.click());
    await expect(
      checksOf(seed.covered),
      '"10 more" did not draw the rest of the group'
    ).toHaveCount(60);
    await expect(
      checksOf(NO_STATEMENT_GROUP),
      '"Serve no statement" does not draw 50 of its 85 checks'
    ).toHaveCount(50);
    await expect(
      group(page, NO_STATEMENT_GROUP).getByRole("button", { exact: true, name: "35 more" }),
      '"Serve no statement" draws no "35 more"'
    ).toBeVisible();
  });
});

/** How many levels an indent grows through: "the indent ... stops growing after six levels"
 *  (design part 5.1, root R16; part 3.2 for an entry), so a row of the seventh level, as the
 *  seed's thread under an open question reaches (the question, then its six levels of comments),
 *  stands at the sixth's indent, and A19's pairs are the ones within the six. */
const INDENT_LEVELS = 6;

// SLOW(>=2s): the views seed, then at two sizes Conversation loaded at a deep thread, its rows and
// the pane's or the sheet's entries read.
test("A19 a child stands to the right of its parent and each row that holds rows draws its fold control @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      await openView(page, seed, "conversation", {
        search: `?comment=${seed.comments.deep.at(-1)}`,
      });
      const tree = issuePage(page).getByRole("tree", { exact: true, name: CONTROL_LABELS.tree });
      const rows = await indentPairs(tree, "[data-node-row]", "[data-node-words]");
      expect(rows.length, `the outline draws no row under another at ${where}`).toBeGreaterThan(0);
      expect(
        rows
          .filter(
            (pair) =>
              pair.childLevel <= INDENT_LEVELS &&
              pair.childLeft - pair.parentLeft < (pair.column >= 480 ? 24 : 16)
          )
          .map(
            (pair) =>
              `${pair.child} starts ${Math.round(pair.childLeft - pair.parentLeft)} px right of ${pair.parent}`
          ),
        `a row of the outline stands too little right of its parent at ${where}`
      ).toEqual([]);
      expect(
        await rowsWithoutFold(tree, "[data-node-row]"),
        `rows of the outline that hold rows draw no fold control at ${where}`
      ).toEqual([]);
      const { scope } = await outlineScope(page, size);
      const entries = await indentPairs(scope, "[data-contents-entry]", "[data-contents-line]");
      expect(entries.length, `Contents draws no entry under another at ${where}`).toBeGreaterThan(
        0
      );
      expect(
        entries
          .filter(
            (pair) => pair.childLevel <= INDENT_LEVELS && pair.childLeft - pair.parentLeft < 16
          )
          .map(
            (pair) =>
              `${pair.child} starts ${Math.round(pair.childLeft - pair.parentLeft)} px right of ${pair.parent}`
          ),
        `a Contents entry stands too little right of its parent at ${where}`
      ).toEqual([]);
      expect(
        await rowsWithoutFold(scope, "[data-contents-entry]"),
        `Contents entries that hold entries draw no fold control at ${where}`
      ).toEqual([]);
    });
  }
});

// SLOW(>=2s): the views seed, then at seven sizes five loads of the views, each scrolled to its
// middle and read.
test("A20 what stays at the top of the screen, with the box at its foot, takes at most 35 % of its height @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of EVERY_SIZE) {
    await withViews(browser, seed, size, async (page) => {
      for (const view of VIEWS) {
        await openView(page, seed, view);
        await scrollDocumentTo(page, (await scrollRoom(page)) / 2);
        const bands = await stuckBands(page);
        if (bands.top + bands.foot > bands.height * 0.35) {
          failures.push(
            `${view} at ${sizeName(size)}: ${bands.top} px at the top and ${bands.foot} px at the foot of ${bands.height} px`
          );
        }
      }
    });
  }
  expect(
    failures,
    `views whose stuck bands take more than 35 % of the screen:\n${failures.join("\n")}`
  ).toEqual([]);
});

/** One tied decision's line in Spec: the statement it stands under and what it holds. */
interface DecisionLine {
  readonly decision: string;
  readonly holds: readonly string[];
  readonly statement: string;
}

/** What each tied decision's line in Spec holds, by the statement it stands under: the seed's
 *  own words, read from no page (a name of its own, since `issue-page-j.ts`'s `decisionLines`
 *  reads the page). */
function seededDecisionLines(seed: ViewsSeed): readonly DecisionLine[] {
  const statement = (index: number) => seed.statements[index - 1] ?? "";
  const day = shortDay(seed.writtenAt);
  const d = DECISIONS;
  // The seed writes each agent decision as the planner (`seedDecisions`, `asPlanner`), and the
  // decisions read names that session as its decider, so the line names it by its role's word, as
  // a row names an agent (`agent-role.ts`). A decision with no decider says "Author unknown":
  // `SpecFilterBody.drawn.test.tsx` holds that line, with `decided_by: null` written out.
  const agent = [
    SPEC_WORDS.said_agent,
    agentRoleWord(PLANNER_TITLE),
    SPEC_WORDS.whole_decision,
    day,
  ];
  return [
    ...d.answered.statements.map((index) => ({
      decision: seed.decisions.answered,
      holds: [
        SPEC_WORDS.said_you,
        d.answered.question,
        `“${d.answered.answer.split(". ")[0]}.”`,
        SPEC_WORDS.whole_answer,
        day,
      ],
      statement: statement(index),
    })),
    {
      decision: seed.decisions.chose,
      holds: [
        SPEC_WORDS.said_person,
        d.chose.question,
        SPEC_WORDS.chose,
        d.chose.option,
        SPEC_WORDS.whole_answer,
        day,
      ],
      statement: statement(d.chose.statements[0]),
    },
    ...d.waiting.statements.map((index) => ({
      decision: seed.decisions.waiting,
      holds: [
        ...agent,
        d.waiting.heading,
        // The agent's text's first sentence, which is its reason's: the decisions read holds no
        // reason of an agent's apart from its words (design part 5.2, row A21).
        d.waiting.firstSentence,
        NODE_STATE_WORDS.decision.waiting_review,
        ...(statement(index) === seed.changedSince ? [SPEC_WORDS.changed_since] : []),
      ],
      statement: statement(index),
    })),
    {
      decision: seed.decisions.kept,
      holds: [...agent, d.kept.heading, NODE_STATE_WORDS.decision.kept, "alice"],
      statement: statement(d.kept.statements[0]),
    },
    {
      decision: seed.decisions.changed,
      holds: [...agent, d.changed.heading, NODE_STATE_WORDS.decision.change_requested],
      statement: statement(d.changed.statements[0]),
    },
    {
      decision: seed.decisions.unsure,
      holds: [...agent, d.unsure.heading, CONTROL_LABELS.unsure],
      statement: statement(d.unsure.statements[0]),
    },
  ];
}

// SLOW(>=2s): the views seed, then Spec loaded at 1440 px, its decision lines read and two of them
// focused, and Decisions loaded and read whole.
test("A21 each decision has one place: its line in Spec holds its parts, its whole words stand in Decisions and under a focused line @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    // The decisions read names the planner as the decider of each agent decision the seed wrote,
    // which is what the lines below name.
    const agentBlocks = [
      seed.decisions.waiting,
      seed.decisions.kept,
      seed.decisions.changed,
      seed.decisions.unsure,
    ].map(blockOf);
    const entries = (await getIssueDecisions(seed.key)).entries ?? [];
    expect(
      agentBlocks.map((block) => {
        const by = entries.find((one) => one.document?.block_id === block)?.decided_by;
        return by === null || by === undefined
          ? null
          : { id: by.id, kind: by.kind, title: by.title };
      }),
      "the decisions read does not name the planner as the decider of the seed's agent decisions"
    ).toEqual(agentBlocks.map(() => ({ id: PLANNER, kind: "session", title: PLANNER_TITLE })));
    await openView(page, seed, "spec");
    for (const line of seededDecisionLines(seed)) {
      const drawn = rowOf(page, line.statement).locator(`[data-decision-line="${line.decision}"]`);
      await expect(drawn, `${line.statement} draws no line for ${line.decision}`).toHaveCount(1);
      for (const part of line.holds) {
        await expect(
          drawn,
          `the line of ${line.decision} under ${line.statement} does not hold "${part}"`
        ).toContainText(part);
      }
      if (line.statement !== seed.changedSince && line.decision === seed.decisions.waiting) {
        await expect(
          drawn,
          `the line under ${line.statement} says "Changed since" of a statement that did not change`
        ).not.toContainText(SPEC_WORDS.changed_since);
      }
    }
    const statement = (index: number) => seed.statements[index - 1] ?? "";
    await expect(
      rowOf(page, statement(18)).locator("[data-decision-line]"),
      "statement 18 does not draw both decisions that shaped it"
    ).toHaveCount(2);
    await expect(
      rowOf(page, statement(DECISIONS.replaced.statements[0])).locator("[data-decision-line]"),
      "the replaced decision draws a line"
    ).toHaveCount(0);
    const body = page.locator("[data-issue-page] [data-spec-body]");
    const wholeAnswer = DECISIONS.answered.answer.split(". ")[1] ?? "";
    for (const [kind, whole] of [
      ["answered", wholeAnswer],
      ["waiting", DECISIONS.waiting.rest],
    ] as const) {
      expect(
        await wordsOf(body),
        `Spec draws the ${kind} decision's whole words with no line focused`
      ).not.toContain(whole);
      const line = rowOf(page, statement(DECISIONS[kind].statements[0])).locator(
        `[data-decision-line="${seed.decisions[kind]}"]`
      );
      await line.focus();
      await expect(
        line.locator(".."),
        `the focused line of the ${kind} decision draws no whole words under it`
      ).toContainText(whole);
    }
    await openView(page, seed, "decisions");
    const decisions = await wordsOf(page.locator("[data-issue-page] [data-decisions-body]"));
    for (const whole of [
      DECISIONS.answered.answer,
      DECISIONS.waiting.rest,
      DECISIONS.kept.rest,
      DECISIONS.changed.words,
    ]) {
      expect(decisions, `Decisions does not draw "${whole}" whole`).toContain(whole);
    }
    // The architect's ruling 5: "whole decision ›" and "whole answer ›" open Decisions with the
    // focus on that decision's entry, in view, by one entry of the reader's history, and Back
    // returns to Spec with the statement in view. Decisions draws every entry of a part on this
    // build, with no pages, so an entry past the 50th is drawn as every other is.
    for (const [kind, index] of [
      ["waiting", DECISIONS.waiting.statements[0]],
      ["answered", DECISIONS.answered.statements[0]],
    ] as const) {
      await openView(page, seed, "spec");
      const under = statement(index);
      const link = rowOf(page, under)
        .locator(`[data-decision-line="${seed.decisions[kind]}"]`)
        .locator("[data-spec-whole]");
      await link.scrollIntoViewIfNeeded();
      const before = await page.evaluate(() => history.length);
      await settleAfter(page, () => link.click());
      expect(
        new URL(page.url()).pathname.endsWith("/decisions"),
        `the ${kind} decision's link did not open Decisions: ${page.url()}`
      ).toBe(true);
      // A person's decision is their answered question's entry.
      const entry = rowOf(page, seed.decisions[kind]);
      await expect(entry, `the ${kind} decision's entry does not hold the focus`).toBeFocused();
      await expect(entry, `the ${kind} decision's entry is not in view`).toBeInViewport();
      // Whole under all that stays at the top: the view row, and the heading line under it, which
      // hid the landed entry's first 27 px on the preview at 76aa3845.
      const clear = await settledValue(`where the ${kind} decision's entry landed`, () =>
        entry.evaluate((row) => {
          const stays = [
            document.querySelector("[data-issue-page] [data-filter-row]"),
            ...document.querySelectorAll("[data-issue-page] [data-heading-line]"),
          ].reduce(
            (bottom, band) =>
              band === null || !band.checkVisibility()
                ? bottom
                : Math.max(bottom, band.getBoundingClientRect().bottom),
            0
          );
          return Math.round(row.getBoundingClientRect().top - stays);
        })
      );
      expect(
        clear,
        `the ${kind} decision's entry landed under what stays at the top`
      ).toBeGreaterThanOrEqual(0);
      expect(
        await page.evaluate(() => history.length),
        `the ${kind} decision's link did not write one history entry`
      ).toBe(before + 1);
      await settleAfter(page, async () => {
        await page.goBack();
      });
      expect(
        new URL(page.url()).pathname.endsWith("/spec"),
        `Back from the ${kind} decision did not return to Spec: ${page.url()}`
      ).toBe(true);
      await expect(
        rowOf(page, under),
        `Back from the ${kind} decision did not bring its statement into view`
      ).toBeInViewport();
    }
  });
});

/** Fails unless each of `lines`, the lines that say a state of one place at one size, follows
 *  the architect's rulings 2 and 3: one for each of the seed's statements; the number and the
 *  state word or the counts whole before the first line, which keeps at least a third of the
 *  line, its padding counted, where it is cut; the counts that give way gone from the end, a "…"
 *  after the last drawn; and the line's text, which its accessible name is read from, holding
 *  every count. */
function expectStatedLines(lines: readonly StatedLineReading[], where: string): void {
  expect(lines.length, `${where} draws no line that says a state for each statement`).toBe(
    VIEWS_SIZES.statements
  );
  for (const line of lines) {
    const at = `${line.id} in ${where}`;
    expect(
      line.inOrder,
      `the number and the parts do not stand before the first line of ${at}`
    ).toBe(true);
    if (line.cut) {
      expect(
        line.wordsRoom,
        `the first line of ${at} keeps ${line.wordsRoom} px of its ${line.width}`
      ).toBeGreaterThanOrEqual(line.width / 3 - 1);
    }
    expect(line.drawn, `the parts of ${at} do not give way from the end`).toEqual(
      line.all.slice(0, line.drawn.length)
    );
    expect(line.more, `the "…" after the parts of ${at} does not say that some gave way`).toBe(
      line.drawn.length < line.all.length
    );
    for (const part of line.all) {
      expect(line.text, `the text of ${at} does not hold "${part}"`).toContain(part);
    }
  }
}

// SLOW(>=2s): the views seed, then at three sizes Verification and Spec loaded, each with its
// pane or its sheet read, and every group heading and index line read.
test("A27 a line that says a state keeps its number and its state words whole before a first line of at least a third @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  for (const size of [PHONE, LANDSCAPE_TABLET, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      for (const view of ["verification", "spec"] as const) {
        await openView(page, seed, view);
        if (view === "verification") {
          expectStatedLines(
            await statedLineReadings(
              issuePage(page),
              "[data-verification-body] [data-heading-line]"
            ),
            `Verification's group headings at ${where}`
          );
        }
        const { scope } = await outlineScope(page, size);
        const index = await statedLineReadings(scope, "[data-index-entry]");
        expectStatedLines(index, `the ${view} index at ${where}`);
        if (view === "spec") {
          const lefts = index.map((line) => line.wordsLeft);
          expect(
            Math.max(...lefts) - Math.min(...lefts),
            `the first lines of Spec's index do not start at one x at ${where}`
          ).toBeLessThanOrEqual(1);
        }
      }
    });
  }
});

/** The row of node `id` in Conversation at 390 px, a level down under the row of `under`, named
 *  `named` in a failure. Where the page draws that level it is read as drawn; where it draws one
 *  level alone (the base's `NARROW_LEVELS` below 1024 px), the reader reaches it as the base lets
 *  them, by zooming into `under` with `.`, so the row is read on either page. Answers the row and
 *  whether the zoom was taken, which leaves the page zoomed into `under`. */
async function rowUnder(
  page: Page,
  id: string,
  under: string,
  what: string,
  named: string
): Promise<{ readonly row: Locator; readonly zoomed: boolean }> {
  const row = rowOf(page, id).first();
  const parent = rowOf(page, under).first();
  const reached = await settledState(`${what} under ${named}`, [
    ["drawn", row],
    ["under its statement", parent],
  ]);
  if (reached === "under its statement") {
    await parent.focus();
    await settleAfter(page, () => page.keyboard.press("."));
    await expect(row, `the zoom into ${named} draws no row of ${what}`).toHaveCount(1);
  }
  return { row, zoomed: reached === "under its statement" };
}

/** What a row's controls and links that stand on their own are found by, for A22. */
const ROW_TARGETS = `button, [role="button"], [role="switch"], [role="checkbox"], [role="tab"], ${Object.values(STANDALONE_LINKS).join(", ")}`;

/** The other targets of `row` that the 44 px square of the link of its other parents that
 *  draws `words` overlaps (A22, part 4's last row): each control and link that stands on its
 *  own in the row (`ROW_TARGETS`) by its own 44 px square, and the row's kind tag by its drawn
 *  box, each named with the overlap. A square is a box grown to at least 44 px each way about
 *  its middle, as `otherParentLinks` reads it. Null where the row draws no such link. */
function squareOverlapsInRow(row: Locator, words: string): Promise<readonly string[] | null> {
  return settledValue(`what the square of the other parent "${words}" overlaps`, () =>
    row.evaluateAll(
      (elements, { tag, targets, wanted }) => {
        const element = elements.find((one) => one.checkVisibility());
        const text = (one: Element) => (one.textContent ?? "").replace(/\s+/g, " ").trim();
        const links = element?.querySelectorAll<HTMLElement>("[data-other-parents] a") ?? [];
        const link = [...links].find((one) => text(one) === wanted);
        if (element === undefined || link === undefined) return null;
        const square = (box: DOMRect) => {
          const across = Math.max(box.width, 44) / 2;
          const down = Math.max(box.height, 44) / 2;
          const x = box.left + box.width / 2;
          const y = box.top + box.height / 2;
          return { bottom: y + down, left: x - across, right: x + across, top: y - down };
        };
        const own = square(link.getBoundingClientRect());
        const others = element.querySelectorAll<HTMLElement>(`${targets}, ${tag}`);
        return [...others].flatMap((other) => {
          if (other === link || other.contains(link) || link.contains(other)) return [];
          if (other.closest("[data-node-row]") !== element || !other.checkVisibility()) return [];
          const box = other.getBoundingClientRect();
          if (box.width === 0 || box.height === 0) return [];
          const tagged = other.matches(tag);
          const area = tagged ? box : square(box);
          const wide = Math.min(own.right, area.right) - Math.max(own.left, area.left);
          const tall = Math.min(own.bottom, area.bottom) - Math.max(own.top, area.top);
          // Areas that meet along an edge overlap by nothing; 0.5 px is the layout's rounding.
          if (wide <= 0.5 || tall <= 0.5) return [];
          const name = (other.getAttribute("aria-label") ?? text(other)).slice(0, 40);
          const role = other.getAttribute("role") ?? other.localName;
          return [
            `${tagged ? "kind tag" : role} "${name}", by ${Math.round(wide)} by ${Math.round(tall)} px`,
          ];
        });
      },
      { tag: "[data-node-tag]", targets: ROW_TARGETS, wanted: words }
    )
  );
}

// SLOW(>=2s): the views seed, then at 390 px Conversation, Plan, Verification and Spec loaded,
// a chart row pressed, a check's facts opened and In short folded.
test("A22 at 390 px other parents stand in two lines, a focused step draws its own needs, facts break no word, In short folds @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    await openView(page, seed, "conversation");
    // The step stands a level down, under statement 20 (`rowUnder`).
    const { row: step, zoomed } = await rowUnder(
      page,
      seed.sevenParents,
      seed.statements[19] ?? "",
      "the seven-parents step",
      "statement 20"
    );
    const parents = await otherParentsLines(step);
    expect
      .soft(parents, "the row of the step with seven other parents draws no line of them (C6)")
      .not.toBeNull();
    expect
      .soft(parents?.links, "the line of other parents does not link each of the seven (C6)")
      .toBe(seed.otherParents.length);
    expect
      .soft(parents?.lines ?? 99, "the seven other parents take more than two lines (C6)")
      .toBeLessThanOrEqual(2);
    // Part 4's last row, the architect's correction: each of the seven is a link that stands on
    // its own, so by touch its 44 px square is its own, and no two of them overlap; a statement
    // is named by its number alone, with its first words in the link's accessible name.
    const squares = await otherParentLinks(step);
    expect
      .soft(
        squares?.overlaps ?? ["the row draws no line of other parents"],
        "the 44 px squares of two of the seven other parents overlap (C6, part 4)"
      )
      .toEqual([]);
    expect
      .soft(
        squares?.links.map((link) => link.words),
        "each of the seven other parents is not named by its statement's number alone (part 5.1)"
      )
      .toEqual(seed.otherParents.map((id) => String(seed.statements.indexOf(id) + 1)));
    expect
      .soft(
        squares?.links.filter(
          (link) =>
            !(link.name.startsWith(`${link.words} `) && link.name.length > link.words.length + 1)
        ),
        "an other parent's link names its number and no first words (part 5.1)"
      )
      .toEqual([]);
    // A check under a second statement it serves (design part 2, row A22): the seed's check of
    // four statements, drawn under the first, names the second among its other parents by the
    // statement's number alone, the statement's first words in the link's accessible name, and
    // by touch the link's 44 px square overlaps no other target of its row (part 4's last row,
    // part 5.1). A22 holds no decision under two questions, which `main`'s model cannot hold
    // since `e8ab7618` (dispatch://INFRA-6968/comment/942b1961-5ac0-41a4-b216-f7d83d6fc736).
    const [under, second] = seed.fourServed.statements;
    const number = seed.statements.indexOf(second ?? "") + 1;
    if (zoomed) await openView(page, seed, "conversation");
    const { row: fourServedRow } = await rowUnder(
      page,
      seed.fourServed.check,
      under ?? "",
      "the check of four statements",
      `statement ${seed.statements.indexOf(under ?? "") + 1}`
    );
    const named = (await otherParentLinks(fourServedRow))?.links.find(
      (link) => link.words === String(number)
    );
    expect
      .soft(
        named,
        `the check of four statements does not name its second statement by its number, ${number}, among its other parents (part 5.1)`
      )
      .toBeDefined();
    const opening = statementWords(number).split(" ").slice(0, 5).join(" ");
    expect
      .soft(
        named?.name.startsWith(`${number} ${opening}`),
        `the link to the check's second statement is named "${named?.name}", not its number and its first words, "${number} ${opening}" (part 5.1)`
      )
      .toBe(true);
    expect
      .soft(
        (await squareOverlapsInRow(fourServedRow, String(number))) ?? [
          "the row draws no such link",
        ],
        "by touch the 44 px square of the link to the check's second statement overlaps another target of its row (part 4's last row)"
      )
      .toEqual([]);

    await openView(page, seed, "plan");
    const needing = page.locator(
      `[data-issue-page] [data-plan-chart] [data-node-row][data-node-id="${seed.needing}"]`
    );
    await expect(needing, "Plan's chart draws no row of the step that needs another").toHaveCount(
      1
    );
    await settleAfter(page, () => needing.click());
    const lines = await drawnNeedLines(page);
    expect
      .soft(lines.length, "a focused chart row draws no line of what it needs (P4)")
      .toBeGreaterThan(0);
    expect
      .soft(
        lines.filter((line) => !line.split(" ").includes(seed.needing)),
        "the chart draws lines of rows that are not focused (P4)"
      )
      .toEqual([]);

    await openView(page, seed, "verification");
    const check = rowOf(page, seed.command);
    await settleAfter(page, () => check.locator("[data-verification-check-words]").first().click());
    const facts = await factsReading(check);
    expect.soft(facts.factWidths.length, "the check's facts are not drawn (V5)").toBeGreaterThan(0);
    expect
      .soft(
        facts.factsBeside,
        "a fact stands beside its name rather than on a line of its own (V5)"
      )
      .toBe(0);
    expect
      .soft(Math.min(...facts.factWidths), "a fact's line is less than 300 px wide (V5)")
      .toBeGreaterThanOrEqual(300);
    expect.soft(facts.breaksInWords, "the command's code breaks a word (V5)").toEqual([]);

    await openView(page, seed, "spec");
    const brief = sectionHeading(issuePage(page), SECTIONS.in_short);
    await expect(
      brief,
      "In short has no heading line to fold above Spec's first row (S6)"
    ).toBeVisible();
    await brief.click();
    await expect(brief).toHaveAttribute("aria-expanded", "false");
    const first = await settledTop(rowOf(page, seed.statements[0] ?? ""));
    expect
      .soft(
        first !== null && first < PHONE.height,
        "with In short folded, Spec's first statement is not in the first screen (S6)"
      )
      .toBe(true);
    await pickPreset(page, "Verification");
    const heading = await settledTop(
      page.locator("[data-issue-page] [data-group] [data-heading-line]")
    );
    expect
      .soft(
        heading !== null && heading < PHONE.height,
        "with In short folded, Verification's first group heading is not in the first screen (V2)"
      )
      .toBe(true);
  });
});

/** A statement whose first line wraps over three lines of a step's line of links at 390 px. */
const WRAPPING_STATEMENT =
  "A step's line of links under Plan's Steps names this statement by a first line long enough to wrap, three lines at 390 px, so the line's last words stand where the step's kind mark starts.";

// SLOW(>=2s): an issue of one statement and one plan step written, then Plan's Steps loaded at
// 390 px and at 600 px by touch, and every run of words of the step's row read by its boxes.
// The tester read, on the preview's copy of INFRA-1196 at ca42139b (and of INFRA-481), the kind
// mark "plan task" of a step whose line of links ends in a statement wrapped over three lines
// drawn over that statement's last line ("it is off for…"), 8 by 15 px at 390 px and 8 by 5 px at
// 600 px by touch, in 2 of the 34 steps of each issue; with a mouse no run overlaps.
test("A22 by touch, a step under Plan's Steps draws no word over another where its line of links wraps @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  const issue = await createIssue({
    force: true,
    project: VIEWS_PROJECT,
    spec: `:::requirement{#${requirementBlockId(1)}}\n${WRAPPING_STATEMENT}\n:::\n`,
    title: "A22: a step's line of links that wraps",
  });
  await patchIssue(issue.key, { assignee: VIEWS_READER });
  await createIssueArtifact(issue.key, {
    content: `How the row is built.\n\n:::plan_task{#${planTaskBlockId(1)} serves="${specBlockRef(issue.key, requirementBlockId(1))}"}\nThe one step of the row is one task of the build.\n:::\n`,
    name: "plan.md",
  });
  for (const size of [PHONE, { height: 900, touch: true, width: 600 }]) {
    await withViews(browser, seed, size, async (page) => {
      await openView(page, seed, "plan", { key: issue.key });
      await settleAfter(page, () =>
        issuePage(page).getByRole("button", { exact: true, name: PLAN_WORDS.steps }).tap()
      );
      const read = await issuePage(page).evaluate((root) => {
        const overlaps: string[] = [];
        let wrapped = 0;
        for (const row of root.querySelectorAll<HTMLElement>("[data-node-row]")) {
          const runs: { element: Element; rect: DOMRect; words: string }[] = [];
          const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
          for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
            const element = text.parentElement;
            if ((text.textContent ?? "").trim() === "" || element === null) continue;
            if (!element.checkVisibility({ visibilityProperty: true })) continue;
            const range = document.createRange();
            range.selectNodeContents(text);
            const rects = [...range.getClientRects()].filter((r) => r.width > 2 && r.height > 2);
            // A link's words that run over more than one line: the statement of the step's line.
            if (element.closest("a[href]") !== null && rects.length > 1) wrapped += 1;
            for (const rect of rects) {
              runs.push({ element, rect, words: (text.textContent ?? "").trim().slice(0, 30) });
            }
          }
          for (const [at, one] of runs.entries()) {
            for (const other of runs.slice(at + 1)) {
              if (one.element.contains(other.element) || other.element.contains(one.element))
                continue;
              const wide =
                Math.min(one.rect.right, other.rect.right) -
                Math.max(one.rect.left, other.rect.left);
              const tall =
                Math.min(one.rect.bottom, other.rect.bottom) -
                Math.max(one.rect.top, other.rect.top);
              if (wide > 3 && tall > 3)
                overlaps.push(
                  `"${one.words}" and "${other.words}" overlap by ${Math.round(wide)} by ${Math.round(tall)} px`
                );
            }
          }
        }
        return { overlaps, wrapped };
      });
      expect(
        read.wrapped,
        `at ${sizeName(size)}, the step's line of links draws the statement on one line, so nothing was read`
      ).toBeGreaterThan(0);
      expect(
        read.overlaps,
        `at ${sizeName(size)}, words of the step's row stand over each other`
      ).toEqual([]);
    });
  }
});

// The design's part 8, A22 (version 86), on the seed's own step whose statement's first line wraps
// past two lines in Steps at 390×844 (`WRAPPING_WORDS`; the architect's ruling,
// dispatch://INFRA-6968/comment/4b97977e-6529-4a50-8335-5d8a40758dee): by touch the link draws
// the statement's whole first line as R1 gives it, with no line clamp and no further cut, and no
// line box of its words runs under another target of the row, the kind tag "plan task" among
// them. The link and the row are read as A1 reads every link that stands on its own
// (`controlTargets`, `LinkWords`). Its negative control is the link held at 36 px, whose last line
// then runs under the kind tag on the line under it.
// SLOW(>=2s): the views seed, then Plan loaded at 390 px by touch, Steps pressed, and the link of
// the step brought to the middle of the screen and read.
test("A22 by touch, the seed's step whose statement's first line wraps past two lines draws that whole line in Steps, none of its words under another target of the row @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  // R1's first line of the statement, as every one line of a node is drawn (`useNodeLine`): its
  // first sentence, past 100 characters, cut at a word with "…".
  const firstLine = drawnLine(firstLineOf(WRAPPING_WORDS));
  await withViews(browser, seed, PHONE, async (page) => {
    await openView(page, seed, "plan");
    await settleAfter(page, () =>
      issuePage(page).getByRole("button", { exact: true, name: PLAN_WORDS.steps }).tap()
    );
    const row = `[data-issue-page] [data-node-row][data-node-id="${seed.wrapping}"]`;
    await expect(
      page.locator(row),
      "Steps draws no row of the step whose statement's first line wraps"
    ).toHaveCount(1);
    const links = (await controlTargets(page, [row])).filter((one) => one.link === "parent");
    expect(
      links,
      "the step's line of links draws no one link to the statement it serves"
    ).toHaveLength(1);
    const words = links[0]?.words;
    expect
      .soft(words?.text, "the link does not draw its statement's whole first line (R1)")
      .toBe(firstLine);
    expect
      .soft(
        words?.lines ?? 0,
        "the link's words take two lines or fewer at 390×844, so the row reads no wrap past two lines"
      )
      .toBeGreaterThanOrEqual(3);
    expect.soft(words?.clamped, "a line clamp holds the link's words").toBe(false);
    expect
      .soft(words?.hidden, "a line of the link's words is not drawn where it stands")
      .toEqual([]);
    expect
      .soft(words?.targets ?? [], "the row's kind tag is not read as a target of the row")
      .toContain(`kind tag "${NODE_TYPE_NAMES.plan_task}"`);
    expect
      .soft(words?.overlaps, "a line box of the link's words runs under another target of the row")
      .toEqual([]);
  });
});

// SLOW(>=2s): the views seed, then at two sizes each view loaded cold and opened again from the
// view row with Conversation scrolled to its middle, and the landing issue loaded.
test("A23 a view opens at the top from the view row and at a cold load, and Conversation lands on the question that waits on the reader @views", async ({
  browser,
}) => {
  test.setTimeout(900_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    // The second reader, on whom no question of the seed waits, so every view opens at its top.
    await withViews(
      browser,
      seed,
      size,
      async (page) => {
        for (const view of VIEWS) {
          await openView(page, seed, view);
          const cold = await settledValue("the window's scroll after a cold load", () =>
            page.evaluate(() => window.scrollY)
          );
          if (cold !== 0)
            failures.push(`${view} at ${sizeName(size)}: a cold load opens ${cold} px down`);
          // The focus the view gives itself as it opens draws no ring before a key is pressed: the
          // reader asked for none, and Verification drew a 2 px ring around its header at every
          // load. Read two frames after the load settled, once the stage has placed the focus.
          const ring = await settledValue("the focus ring after a cold load", () =>
            page.evaluate(async () => {
              for (let frame = 0; frame < 2; frame += 1) {
                const drawn = Promise.withResolvers<void>();
                requestAnimationFrame(() => drawn.resolve());
                await drawn.promise;
              }
              const active = document.activeElement;
              if (!(active instanceof HTMLElement) || active === document.body) return null;
              if (!active.matches(":focus-visible")) return null;
              const style = getComputedStyle(active);
              return style.outlineStyle !== "none" && Number.parseFloat(style.outlineWidth) > 0
                ? `${active.tagName.toLowerCase()}${active.getAttribute("role") === null ? "" : `[role=${active.getAttribute("role")}]`} (${style.outlineWidth} ${style.outlineStyle})`
                : null;
            })
          );
          if (ring !== null)
            failures.push(
              `${view} at ${sizeName(size)}: a cold load draws a focus ring on ${ring} before a key was pressed`
            );
          if (view === "conversation") continue;
          await openView(page, seed, "conversation");
          await scrollDocumentTo(page, (await scrollRoom(page)) / 2);
          await settleAfter(page, () => pickPreset(page, PRESET_NAMES[view]));
          const pressed = await settledValue("the window's scroll after the view row's press", () =>
            page.evaluate(() => window.scrollY)
          );
          if (pressed !== 0)
            failures.push(
              `${view} at ${sizeName(size)}: the view row's press opens it ${pressed} px down`
            );
        }
      },
      SECOND_READER
    );
    // The seed's own reader, on whom the landing issue's last question waits (root R7, A14).
    await withViews(browser, seed, size, async (page) => {
      await landed(page, seed);
      const top = await settledTop(rowOf(page, seed.landing.question));
      if (top === null || top < 0 || top >= size.height) {
        failures.push(
          `the landing issue at ${sizeName(size)}: the question that waits on the reader is not on the screen`
        );
      }
    });
  }
  expect(
    failures,
    `views that do not open at the top or open with a focus ring, or a landing off its question:\n${failures.join("\n")}`
  ).toEqual([]);
});

/** Where a focused row's line of acts stands against the box at the screen's foot (A24): the
 *  line's box, each act no press reaches where it is drawn, the foot box's top, and each other
 *  control of the row that stands under the line or the box. */
interface ActsReading {
  readonly acts: { readonly bottom: number; readonly top: number } | null;
  readonly covered: readonly string[];
  readonly footTop: number | null;
  readonly row: { readonly bottom: number; readonly wordsBottom: number };
  readonly unpressed: readonly string[];
}

function actsReading(row: Locator): Promise<ActsReading> {
  return settledValue("the held line of acts", () =>
    row.evaluate((element) => {
      const foot = [...document.querySelectorAll<HTMLElement>("body *")].find((one) => {
        const style = getComputedStyle(one);
        return (
          (style.position === "sticky" || style.position === "fixed") &&
          one.getBoundingClientRect().top >= window.innerHeight / 2 &&
          one.querySelector('textarea, input, [contenteditable="true"]') !== null &&
          !element.contains(one)
        );
      });
      const footBox = foot?.getBoundingClientRect() ?? null;
      const line = element.querySelector<HTMLElement>("[data-row-acts]");
      const lineBox =
        line === null || !line.checkVisibility() ? null : line.getBoundingClientRect();
      const unpressed = [...element.querySelectorAll<HTMLElement>("[data-row-act]")]
        .filter((act) => {
          const box = act.getBoundingClientRect();
          const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
          return hit === null || !act.contains(hit);
        })
        .map((act) => act.getAttribute("data-row-act") ?? "");
      const overlaps = (box: DOMRect, over: DOMRect | null) =>
        over !== null && box.bottom > over.top + 1 && box.top < over.bottom - 1;
      const covered = [
        ...element.querySelectorAll<HTMLElement>("button, a, input, textarea, select"),
      ]
        .filter(
          (control) =>
            control.closest("[data-row-acts]") === null &&
            control.checkVisibility() &&
            (overlaps(control.getBoundingClientRect(), lineBox) ||
              overlaps(control.getBoundingClientRect(), footBox))
        )
        // What stands over each control at its centre is named, so a failure says its cause: the
        // tag and the first `data-` attribute (or the `role`) of the element the browser's own hit
        // test finds there.
        .map((control) => {
          const name = (control.getAttribute("aria-label") ?? control.textContent ?? "")
            .trim()
            .slice(0, 40);
          const box = control.getBoundingClientRect();
          const over = document.elementFromPoint(
            box.left + box.width / 2,
            box.top + box.height / 2
          );
          if (over === null) return `"${name}" under nothing: its centre is off the screen`;
          if (control.contains(over)) return `"${name}" with its centre on top`;
          const mark = over.getAttributeNames().find((attribute) => attribute.startsWith("data-"));
          const role = over.getAttribute("role");
          const how = mark ?? (role === null ? null : `role="${role}"`);
          return `"${name}" under ${over.tagName.toLowerCase()}${how === null ? "" : `[${how}]`}`;
        });
      const words = element.querySelector("[data-node-words]")?.getBoundingClientRect();
      return {
        acts: lineBox === null ? null : { bottom: lineBox.bottom, top: lineBox.top },
        covered,
        footTop: footBox === null ? null : footBox.top,
        row: { bottom: element.getBoundingClientRect().bottom, wordsBottom: words?.bottom ?? 0 },
        unpressed,
      };
    })
  );
}

// SLOW(>=2s): the views seed, then at two sizes Conversation loaded, a row longer than the screen
// focused, edited and walked by `f`, and a short row focused at the box's edge.
test("A24 a focused row's line of acts stays just above the box at the foot, presses where it is drawn and covers no control @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      await openView(page, seed, "conversation");
      // The reader's own long thread: drawn whole at the base, which cuts no person's words, so
      // its focused row is taller than the screen on either page.
      const long = rowOf(page, seed.comments.mine).first();
      await expect(
        long,
        `Conversation draws no row of the reader's long thread at ${where}`
      ).toHaveCount(1);
      await long.focus();
      const held = await actsReading(long);
      expect(held.footTop, `Conversation draws no box at the foot at ${where}`).not.toBeNull();
      expect(held.acts, `the focused long row draws no line of acts at ${where}`).not.toBeNull();
      const footTop = held.footTop ?? 0;
      const actsBottom = held.acts?.bottom ?? Number.POSITIVE_INFINITY;
      expect
        .soft(actsBottom, `the line of acts runs under the box at the foot at ${where}`)
        .toBeLessThanOrEqual(footTop + 1);
      expect
        .soft(
          actsBottom,
          `the line of acts does not stand just above the box at the foot at ${where}`
        )
        .toBeGreaterThanOrEqual(footTop - 16);
      expect
        .soft(held.unpressed, `acts of the held line that a press does not reach at ${where}`)
        .toEqual([]);

      await long.press("f");
      const stop = await settledValue("where `f` left the focus", () =>
        page.evaluate(() => {
          const active = document.activeElement;
          const box = active?.getBoundingClientRect();
          return active === null || box === undefined ? null : { bottom: box.bottom, top: box.top };
        })
      );
      const band = await stuckBands(page);
      const clearOf = Math.min(held.acts?.top ?? footTop, footTop);
      expect
        .soft(
          stop !== null && stop.top >= band.top - 1 && stop.bottom <= clearOf + 1,
          `the control \`f\` focused is not clear of the line of acts and the box at the foot at ${where}: ${JSON.stringify(stop)}`
        )
        .toBe(true);

      // Enter puts the caret in a row's own text where it lives, its block of a document
      // (`useTreeKeymap.ts`'s `tree-edit`); the reader's own comment is edited in the box at the
      // foot (`outline-writer.tsx`'s `edit`), so on her thread's row Enter opens no editor, at
      // the base as here. The row whose editor is read is the statement of 12,000 words, a
      // block of the spec and taller than the screen as her thread is.
      const statement = rowOf(page, seed.long).first();
      await expect(
        statement,
        `Conversation draws no row of the long statement at ${where}`
      ).toHaveCount(1);
      await statement.focus();
      // What the document's room said, and what the page logged, from the key on: in two of four
      // runs of part 3 (at 29d2a97e and fc64ca7d) Enter drew no editor within 15 s while the
      // room's socket stood open, and nothing on the server told a lost key from a room that
      // never answered. A failure names what the page saw.
      const room = { received: 0, sent: 0 };
      const logged: string[] = [];
      const onSocket = (socket: PageSocket) => {
        if (!socket.url().includes("/ws/doc/")) return;
        socket.on("framesent", () => {
          room.sent += 1;
        });
        socket.on("framereceived", () => {
          room.received += 1;
        });
      };
      const onConsole = (message: ConsoleMessage) => {
        if (message.type() === "error" || message.type() === "warning") {
          logged.push(`${message.type()}: ${message.text().slice(0, 160)}`);
        }
      };
      page.on("websocket", onSocket);
      page.on("console", onConsole);
      // The main thread's long tasks from the key on: in the run at 9f20b04d the read after the
      // bound found the editor in the row and focused, the room and the server silent on any
      // fault, so a task that held the thread across the bound would have starved its polls. A
      // failure names those tasks, when the read after the bound ran, and when the editor came.
      const pressedAt = await page.evaluate(() => {
        const seen: { duration: number; start: number }[] = [];
        const observer = new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            seen.push({ duration: entry.duration, start: entry.startTime });
          }
        });
        observer.observe({ type: "longtask" });
        Object.assign(window, { __a24Tasks: { observer, seen } });
        return performance.now();
      });
      await statement.press("Enter");
      try {
        // Opening the 12,000-word statement's editor on the views seed can pass the 15 s default
        // expect timeout on gVisor (Job e2e-rows-lqzc8 at 03493d19: 2/3 passed under 15 s; on the
        // other repeat the editor was already focused at 18.0 s); A30 holds Enter's speed against
        // the base.
        await expect(statement.locator('[contenteditable="true"]').first()).toBeFocused({
          timeout: SEED_ROWS_MS,
        });
      } catch (error) {
        // This read fills the words of the error that follows and no later step branches on it,
        // so the instant it is read at is safe: it is the page as the bound found it.
        const held = await statement.evaluate((row) => {
          const active = document.activeElement;
          const own = active?.closest<HTMLElement>("[data-node-row]");
          return {
            active: `${active?.tagName.toLowerCase() ?? "none"}${active?.getAttribute("role") ? `[role=${active.getAttribute("role")}]` : ""} in ${own?.dataset.nodeId ?? "no row"}`,
            at: performance.now(),
            box: row.querySelectorAll("[data-editor-box]").length,
            editable: row.querySelectorAll('[contenteditable="true"]').length,
            proseMirror: row.querySelectorAll(".ProseMirror").length,
            readOnly: row.querySelectorAll('.ProseMirror[contenteditable="false"]').length,
          };
        });
        const came = await statement
          .locator('[contenteditable="true"]')
          .first()
          .waitFor({ state: "attached", timeout: 45_000 })
          .then(() => page.evaluate(() => performance.now()))
          .catch(() => undefined);
        const tasks = await page.evaluate(
          () =>
            (window as unknown as { __a24Tasks?: { seen: { duration: number; start: number }[] } })
              .__a24Tasks?.seen ?? []
        );
        const longest = [...tasks]
          .sort((one, other) => other.duration - one.duration)
          .slice(0, 4)
          .map((task) => `${Math.round(task.duration)} ms at ${Math.round(task.start - pressedAt)}`)
          .join(", ");
        const total = Math.round(tasks.reduce((sum, task) => sum + task.duration, 0));
        throw new Error(
          `Enter opened no editor in the long statement's row at ${where}: the focus is on ${held.active}; the row holds ${held.box} editor box, ${held.proseMirror} editor, ${held.readOnly} of them read-only, ${held.editable} editable element; the document's room socket sent ${room.sent} frames and received ${room.received}; the page logged ${logged.length === 0 ? "no error" : logged.slice(0, 6).join(" | ")}; the read after the bound ran ${Math.round(held.at - pressedAt)} ms after the key; the editor ${came === undefined ? "had not come 45 s after that read" : `came ${Math.round(came - pressedAt)} ms after the key`}; the main thread held ${tasks.length} long tasks from the key, ${total} ms in all, the longest ${longest === "" ? "none" : longest}`,
          { cause: error }
        );
      } finally {
        page.off("websocket", onSocket);
        page.off("console", onConsole);
        await page.evaluate(() => {
          (
            window as unknown as { __a24Tasks?: { observer: PerformanceObserver } }
          ).__a24Tasks?.observer.disconnect();
        });
      }
      const editing = await actsReading(statement);
      expect
        .soft(
          editing.covered,
          `controls of the edited row stand under the line of acts or the box at the foot at ${where}`
        )
        .toEqual([]);
      await page.keyboard.press("Escape");

      const short = rowOf(page, seed.comments.short).first();
      await short.focus();
      await page.evaluate(
        async ({ id, foot }) => {
          const row = document.querySelector(`[data-node-row][data-node-id="${CSS.escape(id)}"]`);
          if (row === null) return;
          window.scrollBy(0, row.getBoundingClientRect().bottom - (foot - 2));
          const drawn = Promise.withResolvers<void>();
          requestAnimationFrame(() => requestAnimationFrame(() => drawn.resolve()));
          await drawn.promise;
        },
        { foot: footTop, id: seed.comments.short }
      );
      const own = await actsReading(short);
      expect
        .soft(
          own.acts !== null &&
            own.acts.top >= own.row.wordsBottom - 1 &&
            own.acts.bottom <= own.row.bottom + 1,
          `a row that ends at the box does not keep its line of acts in its own place at ${where}: ${JSON.stringify(own)}`
        )
        .toBe(true);
    });
  }
});

/** Whether a row draws its text whole (A25): its cut's controls, every box of its text that clips
 *  what it holds, and whether its text holds `last`. */
function wholeReading(
  row: Locator,
  last: string
): Promise<{ clipped: number; ends: boolean; more: number }> {
  return settledValue("a row's whole text", () =>
    row.evaluate((element, last) => {
      const text = [...element.querySelectorAll<HTMLElement>("[data-node-words]")];
      const clipped = text
        .flatMap((words) => [words, ...words.querySelectorAll<HTMLElement>("*")])
        .filter(
          (box) =>
            getComputedStyle(box).overflowY !== "visible" && box.scrollHeight > box.clientHeight + 1
        ).length;
      return {
        clipped,
        ends: ((element as HTMLElement).innerText ?? "").includes(last),
        more: element.querySelectorAll("[data-node-more]").length,
      };
    }, last)
  );
}

// SLOW(>=2s): the views seed, then at two sizes Conversation, Spec and Decisions loaded and their
// longest texts read whole.
test("A25 each node's whole text is drawn: no cut, no clamp, its last word on the page @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      const texts: readonly (readonly [View, string, string, string])[] = [
        ["conversation", seed.long, LONG_LAST_WORD, "the agent's statement of 12,000 words"],
        ["conversation", seed.comments.long, LONG_COMMENT_LAST_WORD, "the longest agent's comment"],
        ["spec", seed.long, LONG_LAST_WORD, "the agent's statement of 12,000 words"],
        ["decisions", seed.decisions.kept, LONG_DECISION_LAST_WORD, "the longest agent's decision"],
      ];
      // Each view is loaded once: the two texts of Conversation are read on one load.
      let opened: View | undefined;
      for (const [view, id, last, what] of texts) {
        if (view !== opened) await openView(page, seed, view);
        opened = view;
        const row = rowOf(page, id).first();
        await expect(row, `${view} draws no row of ${what} at ${sizeName(size)}`).toHaveCount(1);
        const whole = await wholeReading(row, last);
        const where = `${what} in ${view} at ${sizeName(size)}`;
        if (whole.more > 0) failures.push(`${where}: a "more · N words" control cuts it`);
        if (whole.clipped > 0)
          failures.push(`${where}: ${whole.clipped} boxes of its text clip it`);
        if (!whole.ends) failures.push(`${where}: its last word "${last}" is not on the page`);
      }
    });
  }
  expect(failures, `texts the views do not draw whole:\n${failures.join("\n")}`).toEqual([]);
});

// SLOW(>=2s): the views seed, then at two sizes each view loaded and its column measured.
test("A26 each view's column is the window less the rail, the insets and the pane, with no width of its own @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const failures: string[] = [];
  const sizes: readonly ViewSize[] = [
    { height: 1080, touch: false, width: 1920 },
    { height: 2160, touch: false, width: 3840 },
  ];
  for (const size of sizes) {
    await withViews(browser, seed, size, async (page) => {
      for (const view of VIEWS) {
        await openView(page, seed, view);
        const column =
          view === "conversation" ? '[role="tree"][aria-label="Issue tree"]' : VIEW_BODIES[view];
        const measured = await settledValue(`${view}'s column`, () =>
          page.evaluate((column) => {
            const width = (selector: string) => {
              const element = document.querySelector<HTMLElement>(selector);
              return element === null || !element.checkVisibility({ visibilityProperty: true })
                ? 0
                : element.getBoundingClientRect().width;
            };
            return {
              column: width(`[data-issue-page] ${column}`),
              pane: width('[data-testid="issue-contents"]'),
              rail: width('[data-testid="icon-rail"]'),
              window: window.innerWidth,
            };
          }, column)
        );
        // The page's inset is 28 px at each side from 768 px, and 28 px stand between the pane
        // and the column (part 3).
        const expected =
          measured.window - measured.rail - 56 - (measured.pane > 0 ? measured.pane + 28 : 0);
        if (Math.abs(measured.column - expected) > 1) {
          failures.push(
            `${view} at ${sizeName(size)}: its column is ${Math.round(measured.column)} px wide, not ${Math.round(expected)} px`
          );
        }
      }
    });
  }
  expect(failures, `views whose column keeps a width of its own:\n${failures.join("\n")}`).toEqual(
    []
  );
});

// Rows F1 to F6, check `c-focus` (plan Task 11's state table, spec R4): where the focus goes when
// what holds it leaves the page. A control the reader's own act takes away hands the focus on, as
// each place of the base does (the header's keeper, decision 216; Decisions' list, decision 110;
// a failed read's line, decisions 207 and 214). A control another session's change takes away
// leaves the focus on the page's body and the page where it stands: the reader did nothing, so
// nothing of the page moves under them. Each row writes a small issue of its own
// (`writeFocusIssue`), since each changes what it reads.

/** Where the focus rests once the page has settled, and where the page stands: `body` where the
 *  page's body holds it, else the element that does, by its tag and the words it is named by. */
function focusAtRest(page: Page): Promise<{ readonly at: string; readonly scroll: number }> {
  return settledValue("where the focus rests", () =>
    page.evaluate(() => {
      const active = document.activeElement;
      const at =
        active === null || active === document.body
          ? "body"
          : `${active.tagName.toLowerCase()} "${(active.getAttribute("aria-label") ?? active.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 60)}"`;
      return { at, scroll: Math.round(window.scrollY) };
    })
  );
}

/** The header's Approve of the focus issue's spec, whose approval request waits on the reader. */
async function headerApprove(page: Page, seed: ViewsSeed, issue: FocusIssue): Promise<Locator> {
  await requestApproval(issue.specArtifactId, { summary: "Read it." });
  await openView(page, seed, "conversation", { key: issue.key });
  const approve = page
    .locator("[data-issue-page] header[data-issue-header]")
    .getByRole("button", { exact: true, name: "Approve" });
  await expect(approve, "the header draws no Approve while the spec's request waits").toBeVisible();
  await approve.focus();
  await expect(approve, "the header's Approve took no focus").toBeFocused();
  return approve;
}

// SLOW(>=2s): a focus issue written, an approval asked, one load of its page, and another
// reader's approval written and waited on until the header redraws.
test("F1 a header control another session's change takes away leaves the focus on the body, the page where it stands @views", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = seeded();
  const issue = await writeFocusIssue("F1: another session answers the request");
  await withViews(browser, seed, DESKTOP, async (page) => {
    const approve = await headerApprove(page, seed, issue);
    const before = await focusAtRest(page);
    await settleAfter(page, async () => {
      await reviewArtifact(issue.specArtifactId, { state: "approved" }, { login: OTHER_PERSON });
      await expect(approve, "the header still draws Approve once bob answered").toHaveCount(0);
    });
    const after = await focusAtRest(page);
    expect(after.at, "another session's change moved the focus off the page's body").toBe("body");
    expect(after.scroll, "another session's change moved the page").toBe(before.scroll);
  });
});

// SLOW(>=2s): a focus issue written, an approval asked, one load of its page, and the reader's
// Approve pressed and waited on until the header redraws.
test("F2 a header control the reader's own act takes away hands the focus to the keeper's fallback in the header @views", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = seeded();
  const issue = await writeFocusIssue("F2: the reader answers the request");
  await withViews(browser, seed, DESKTOP, async (page) => {
    const approve = await headerApprove(page, seed, issue);
    await settleAfter(page, async () => {
      await approve.click();
      await expect(approve, "the header still draws Approve once the reader approved").toHaveCount(
        0
      );
    });
    // The keeper's first fallback for an action of a chip's box is that chip (decision 216).
    await expect(
      page.locator(`[data-issue-page] header [data-approval-artifact="${issue.specArtifactId}"]`),
      `the reader's Approve left the focus on ${(await focusAtRest(page)).at}, not on the spec's chip`
    ).toBeFocused();
  });
});

/** The ids of the review list's entries, in the order Decisions draws them: its part named
 *  `review`, as the build groups it or as the base parts it. */
function reviewList(page: Page): Promise<string[]> {
  return settledValue("the review list", () =>
    page.evaluate(() =>
      [
        ...document.querySelectorAll(
          '[data-issue-page] [data-decisions-body] :is([data-group="review"], [data-decisions-part="review"]) [data-node-row]'
        ),
      ].map((row) => row.getAttribute("data-node-id") ?? "")
    )
  );
}

// SLOW(>=2s): a focus issue written, one load of its Decisions, and another session's delete of
// a decision written and waited on until the list redraws.
test("F3 a decision another session deletes leaves the focus on the body, the page where it stands @views", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = seeded();
  const issue = await writeFocusIssue("F3: another session deletes a decision");
  await withViews(browser, seed, DESKTOP, async (page) => {
    await openView(page, seed, "decisions", { key: issue.key });
    const listed = await reviewList(page);
    expect(listed.length, "the review list does not hold the issue's three decisions").toBe(3);
    const focused = listed[0] ?? "";
    const row = rowOf(page, focused).first();
    await row.focus();
    await expect(row, "the decision took no focus").toBeFocused();
    const before = await focusAtRest(page);
    const at = issue.decisions.indexOf(focused);
    await settleAfter(page, async () => {
      await editArtifact(
        issue.specArtifactId,
        {
          ops: [{ block: issue.decisionBlocks[at] ?? "", op: "delete" }],
        },
        asPlanner
      );
      await expect(row, "the deleted decision is still drawn").toHaveCount(0);
    });
    const after = await focusAtRest(page);
    expect(after.at, "another session's delete moved the focus off the page's body").toBe("body");
    expect(after.scroll, "another session's delete moved the page").toBe(before.scroll);
  });
});

// SLOW(>=2s): a focus issue written, one load of its Decisions, and the reader's Keep pressed and
// waited on until the list redraws.
test("F4 a decision the reader keeps out of the review list hands the focus to the decision after it @views", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = seeded();
  const issue = await writeFocusIssue("F4: the reader keeps a decision");
  await withViews(browser, seed, DESKTOP, async (page) => {
    await openView(page, seed, "decisions", { key: issue.key });
    const listed = await reviewList(page);
    expect(listed.length, "the review list does not hold the issue's three decisions").toBe(3);
    const [kept = "", after = ""] = listed;
    const row = rowOf(page, kept).first();
    await row.focus();
    await settleAfter(page, async () => {
      await row.locator('button[data-row-action="keep"]').click();
      await expect
        .poll(() => reviewList(page), { message: "Keep did not take the decision out of the list" })
        .not.toContain(kept);
    });
    await expect
      .poll(() => focusedNodeId(page), {
        message: "Keep did not hand the focus to the decision that stood after it",
      })
      .toBe(after);
  });
});

/** A failed read's Retry in Verification's line for `read` (`coverage`, `results`). */
function retryOf(page: Page, read: string): Locator {
  return page.locator(
    `[data-issue-page] [data-verification-unreadable="${read}"] [data-failed-read] button`
  );
}

/** Refuses `read` of the focus issue with a server error until the answer `refuses` returns is
 *  called, which lets the read answer again. */
async function refuseRead(page: Page, key: string, read: string): Promise<() => Promise<void>> {
  const address = `**/api/v1/issues/${key}/${read}`;
  const refuse = (route: Route) =>
    route.fulfill({ json: { code: "INTERNAL", error: "boom" }, status: 500 });
  await page.route(address, refuse);
  return () => page.unroute(address, refuse);
}

// SLOW(>=2s): a focus issue written, one load of its Verification with a read refused until its
// line stands, and another session's edit written and waited on until the line leaves.
test("F5 a failed read's line that a refetch nobody asked for takes away leaves the focus on the body @views", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = seeded();
  const issue = await writeFocusIssue("F5: a refetch answers a failed read");
  await withViews(browser, seed, DESKTOP, async (page) => {
    const lift = await refuseRead(page, issue.key, "coverage");
    await openView(page, seed, "verification", { key: issue.key });
    const retry = retryOf(page, "coverage");
    await expect(retry, "Verification draws no line for its refused coverage read").toBeVisible();
    await retry.focus();
    await expect(retry).toBeFocused();
    const before = await focusAtRest(page);
    await lift();
    // A version of one of the issue's documents refreshes its coverage read (`event-refresh.ts`),
    // which now answers, and the line leaves with nobody's press.
    await settleAfter(page, async () => {
      await editArtifact(
        issue.specArtifactId,
        {
          ops: [
            {
              find: "Statement 3 of the focus rows holds.",
              op: "replace",
              with: "Statement 3 of the focus rows holds, as written again.",
            },
          ],
        },
        asPlanner
      );
      await expect(retry, "the coverage read's line stayed once the read answered").toHaveCount(0);
    });
    const after = await focusAtRest(page);
    expect(after.at, "the line the refetch took away handed the focus on").toBe("body");
    expect(after.scroll, "the line the refetch took away moved the page").toBe(before.scroll);
  });
});

// SLOW(>=2s): a focus issue written, one load of its Verification with two reads refused until
// their lines stand, and the first Retry pressed and waited on until its line leaves.
test("F6 a failed read's line the reader's Retry takes away hands the focus to the next failed read's Retry @views", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = seeded();
  const issue = await writeFocusIssue("F6: the reader retries a failed read");
  await withViews(browser, seed, DESKTOP, async (page) => {
    const liftCoverage = await refuseRead(page, issue.key, "coverage");
    await refuseRead(page, issue.key, "results");
    await openView(page, seed, "verification", { key: issue.key });
    const coverage = retryOf(page, "coverage");
    const results = retryOf(page, "results");
    await expect(
      coverage,
      "Verification draws no line for its refused coverage read"
    ).toBeVisible();
    await expect(results, "Verification draws no line for its refused results read").toBeVisible();
    await coverage.focus();
    await liftCoverage();
    await settleAfter(page, async () => {
      await coverage.click();
      await expect(coverage, "the coverage read's line stayed once its Retry answered").toHaveCount(
        0
      );
    });
    await expect(
      results,
      `the Retry that answered left the focus on ${(await focusAtRest(page)).at}, not on the next failed read's Retry`
    ).toBeFocused();
  });
});

// Rows B1 and B2, check `c-contents-back` (plan v22, fault (d)): a press of a Contents entry
// writes one history entry, whose address names the entry's node in a form the page reads, so the
// browser's Back keeps the reader on the issue's Conversation, at the address and the row of
// before the press, and Forward brings the entry's node back. "The row of before" is the row the
// reader had: the address's row, the page's very top where they left it at 0 px, and the row at
// the column's top where they scrolled away from the row the page focused
// (`expectBackToReadersPlace`). Back now also gives that row back where it stood, its top within
// 4 px of its top before the press, as B9 reads: Back puts the reader's row at its recorded top
// (design part 3.3; the architect's ruling,
// dispatch://INFRA-6968/comment/b421325f-5c21-42b5-8388-1ef919cfba66). The base's press focuses
// the node and writes no entry, so its Back leaves the issue. Each row reaches the press at the
// base too, through the base's own Outline control, sheet, pane and entries, and fails there on
// the history's length.

/** Whether `url` opens the seed's issue on Conversation at thread `id`, read as the page reads an
 *  address (`issue-address.ts`'s `issueAddress`). A thread's node id is its first comment's own
 *  id, so the one target that names it is that item: `?comment=<id>`, or the comment's own
 *  route. */
function namesThread(url: URL, seed: ViewsSeed, id: string): boolean {
  const route = parseIssuePath(url.pathname, url.search);
  if (route === undefined || route.key !== seed.key) return false;
  const { preset, target } = issueAddress(route, url.search, url.hash, seed.slugs.spec);
  return preset === "conversation" && target?.kind === "item" && target.id === id;
}

/** How far, in px, the reader's row may stand from its place before the press once Back gives it
 *  back (the architect's ruling, dispatch://INFRA-6968/comment/2b0f160d-63d1-4808-b34a-a9d08a398fa8). */
const BACK_PLACE_PX = 4;

/** The top and the foot of `locator`'s first element on the screen, or null where the page draws
 *  none, read as `settledTop` reads a top. */
function settledBox(locator: Locator): Promise<{ bottom: number; top: number } | null> {
  return settledValue("where an element stands and ends", () =>
    locator.evaluateAll((elements) => {
      const first = elements.find((element) => element.checkVisibility());
      if (first === undefined) return null;
      const { bottom, top } = first.getBoundingClientRect();
      return { bottom, top };
    })
  );
}

/** Fails unless the focus is on the row of node `id` and the row's top stands on the screen.
 *  Where `before` is given, the row's top before the press (null where none was drawn), as the
 *  Back checks of B1, B2 and B6 give it, the top must also stand within `BACK_PLACE_PX` of it, as
 *  B9 reads, and a row that covers the whole screen, its top above the screen and its foot below
 *  it, counts as on the screen too. Back gives the reader's row back at its recorded top (design
 *  part 3.3), so a row that covered the screen at the press covers it again, its top far above.
 *  The rule without `before` held the old landing, which put a tall row's start at the column's
 *  top and moved the reader about 25,000 px at 390 px. With the 4 px clause beside it, the
 *  covering case lets through only the landing the design asks for (the architect's ruling,
 *  dispatch://INFRA-6968/comment/b421325f-5c21-42b5-8388-1ef919cfba66). */
async function expectRowHeld(
  page: Page,
  size: ViewSize,
  id: string,
  when: string,
  before?: number | null
): Promise<void> {
  await expect
    .poll(() => focusedNodeId(page), { message: `${when}, the focus is not on the row of ${id}` })
    .toBe(id);
  if (before === undefined) {
    const top = await settledTop(rowOf(page, id));
    expect(
      top !== null && top >= 0 && top < size.height,
      `${when}, the row of ${id} is not on the screen (its top: ${top})`
    ).toBe(true);
    return;
  }
  const box = await settledBox(rowOf(page, id));
  const top = box?.top ?? null;
  const foot = box?.bottom ?? null;
  const topShown = top !== null && top >= 0 && top < size.height;
  const covers = top !== null && foot !== null && top < 0 && foot > size.height;
  expect(
    topShown || covers,
    `${when}, the row of ${id} is not on the screen (its top: ${top}, its foot: ${foot})`
  ).toBe(true);
  expect(
    top !== null && before !== null && Math.abs(top - before) <= BACK_PLACE_PX,
    `${when}, the row of ${id} stands at ${top} px, more than ${BACK_PLACE_PX} px from ${before} px, its top before the press`
  ).toBe(true);
}

/**
 * Check `c-contents-back` around one press of the Contents entry of thread `entry`. Conversation
 * is loaded on the reader's thread near the outline's start, whose row the address puts the focus
 * on; `open` brings up the sheet or the pane the entry stands in and answers it, and `press`
 * presses the entry as the size's pointer does. The press writes one history entry, whose address
 * names the entry's node; Back comes back to the issue's Conversation, at the address and the row
 * of before the press, its top within `BACK_PLACE_PX` of where it stood; Forward brings the
 * entry's node back, its row the one the focus is on.
 */
async function expectBackAroundEntry(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  entry: string,
  open: () => Promise<Locator>,
  press: (target: Locator) => Promise<void>
): Promise<void> {
  const where = sizeName(size);
  const from = seed.comments.early;
  await openView(page, seed, "conversation", { search: `?comment=${from}` });
  await expect
    .poll(() => focusedNodeId(page), {
      message: `at ${where}, the address of the reader's thread left the focus off its row`,
    })
    .toBe(from);
  const fromTop = await settledTop(rowOf(page, from));
  const scope = await open();
  const historyLength = () => page.evaluate(() => window.history.length);
  const before = { address: page.url(), history: await historyLength() };
  await settleAfter(page, () => press(contentsEntry(scope, entry)));
  await expect
    .poll(historyLength, {
      message: `at ${where}, the press of a Contents entry wrote no history entry, or more than one`,
    })
    .toBe(before.history + 1);
  await expect(
    page,
    `at ${where}, the address the press wrote does not name the entry's node`
  ).toHaveURL((url) => namesThread(url, seed, entry));
  await settleAfter(page, async () => {
    await page.goBack();
  });
  await expect(
    page,
    `at ${where}, Back did not keep the reader on the issue's Conversation at the address of before the press`
  ).toHaveURL(before.address);
  await expectRowHeld(page, size, from, `at ${where}, after Back`, fromTop);
  await settleAfter(page, async () => {
    await page.goForward();
  });
  await expect(
    page,
    `at ${where}, Forward did not come back to the address of the entry's node`
  ).toHaveURL((url) => namesThread(url, seed, entry));
  await expectRowHeld(page, size, entry, `at ${where}, after Forward`);
}

/** The node id of the row at the column's top: the first row of the content column that reaches
 *  below the view row's lower edge, as the page's watch of the reader's place reads it
 *  (`current-point.ts`'s `placeOnScreen`, at an address that names no node). */
function rowAtColumnTop(page: Page): Promise<string | null> {
  return settledValue("the row at the column's top", () =>
    page.evaluate(() => {
      const edge =
        document.querySelector("[data-issue-page] [data-filter-row]")?.getBoundingClientRect()
          .bottom ?? 0;
      const row = [...document.querySelectorAll<HTMLElement>("[data-issue-page] [data-node-row]")]
        .filter(
          (one) => one.closest('[data-testid="issue-contents"], [data-heading-line]') === null
        )
        .find((one) => one.getBoundingClientRect().bottom > edge + 1);
      return row?.getAttribute("data-node-id") ?? null;
    })
  );
}

/** The reader's own act on a row: a press, by touch or with a mouse as `size` gives, on the
 *  words of the first row that stands wholly on the screen 40 px or more below the view row,
 *  among `ids` where they are given, at a point of its own text that no link or button holds,
 *  so the press puts the focus on that row and opens nothing. Answers the row's node id, or null
 *  where no such row stands. */
async function pressRowWords(
  page: Page,
  size: ViewSize,
  ids?: readonly string[]
): Promise<string | null> {
  // One read is the state: openView drew every row, no scroll is smooth, so each box stands still.
  const point = await page.evaluate((among) => {
    const edge =
      document.querySelector("[data-issue-page] [data-filter-row]")?.getBoundingClientRect()
        .bottom ?? 0;
    for (const row of document.querySelectorAll<HTMLElement>("[data-issue-page] [data-node-row]")) {
      const id = row.getAttribute("data-node-id") ?? "";
      if (row.closest('[data-testid="issue-contents"], [data-heading-line]') !== null) continue;
      if (among !== null && !among.includes(id)) continue;
      const box = row.getBoundingClientRect();
      if (box.top < edge + 40 || box.top > window.innerHeight - 80) continue;
      const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
      for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
        const owner = text.parentElement;
        if ((text.textContent ?? "").trim().length < 3 || owner === null) continue;
        if (owner.closest("a, button") !== null || owner.closest("[data-node-row]") !== row)
          continue;
        const range = document.createRange();
        range.selectNodeContents(text);
        const line = range.getClientRects()[0];
        if (line === undefined || line.width < 8 || line.bottom > window.innerHeight - 8) continue;
        return { id, x: line.left + 4, y: line.top + line.height / 2 };
      }
    }
    return null;
  }, ids ?? null);
  if (point === null) return null;
  await settleAfter(page, async () => {
    if (size.touch) await page.touchscreen.tap(point.x, point.y);
    else await page.mouse.click(point.x, point.y);
  });
  return point.id;
}

/**
 * Check `c-contents-back` from where the reader had the page, at Conversation's own address,
 * which names no node, so the page opened with the focus on its first row: at the page's very
 * top, where Back gives the top back, and scrolled to the page's middle with that focus left far
 * above, where Back comes back to the row at the column's top, the row the reader had, and not to
 * the focused one, and gives it back where it stood, its top within `BACK_PLACE_PX` of its top
 * before the press (the architect's ruling,
 * dispatch://INFRA-6968/comment/b421325f-5c21-42b5-8388-1ef919cfba66). On the preview at 76aa3845
 * Back from the top gave 595 px at 390 px, 196 px at 768 and 36 px at 1024, and Back from 2,048 to
 * 5,400 px down gave the first row at every width.
 */
async function expectBackToReadersPlace(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  entry: string,
  open: () => Promise<Locator>,
  press: (target: Locator) => Promise<void>
): Promise<void> {
  const where = sizeName(size);
  for (const middle of [false, true]) {
    const place = middle ? "the page's middle" : "the page's top";
    await openView(page, seed, "conversation");
    // A turn of the wheel first, the reader's own act, which ends whatever the page's opening
    // holds on the screen - the question it lands on where one waits on the reader - as the
    // reader's own scroll does; then the page put where the case reads it.
    await turnWheel(page);
    await scrollDocumentTo(page, middle ? (await scrollRoom(page)) / 2 : 0);
    const had = middle ? await rowAtColumnTop(page) : null;
    if (middle) {
      expect(had, `at ${where}, no row stands at the column's top at ${place}`).not.toBeNull();
    }
    const hadTop = had === null ? null : await settledTop(rowOf(page, had));
    const scope = await open();
    await settleAfter(page, () => press(contentsEntry(scope, entry)));
    await expect(
      page,
      `at ${where}, the press of a Contents entry at ${place} wrote no address of its node`
    ).toHaveURL((url) => namesThread(url, seed, entry));
    await settleAfter(page, async () => {
      await page.goBack();
    });
    if (had === null) {
      const top = await settledValue("where Back left the page", () =>
        page.evaluate(() => window.scrollY)
      );
      expect(top, `at ${where}, Back from ${place} did not give the top back`).toBe(0);
    } else {
      await expectRowHeld(page, size, had, `at ${where}, after Back from ${place}`, hadTop);
    }
  }
}

/** Opens the Outline sheet by a tap on the Outline control at 390×844, and answers it. */
function openSheet(page: Page): () => Promise<Locator> {
  return async () => {
    await expect(
      outlineControl(page),
      "the view row draws no Outline control at 390×844"
    ).toBeVisible();
    await settleAfter(page, () => outlineControl(page).tap());
    await expect(
      outlineSheet(page),
      "the Outline control opened no sheet at 390×844"
    ).toBeVisible();
    return outlineSheet(page);
  };
}

// SLOW(>=2s): the views seed, then Conversation loaded at 390 px on a thread and twice at its own
// address, at its top and at its middle, the Outline sheet tapped open and an entry tapped, and
// the browser's Back and Forward, each waited on until the page's reads went quiet.
test("B1 by touch, an entry tapped in the Outline sheet writes one history entry: Back returns to the row before it, Forward to the entry @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    // The reader's thread under an open question, a level down in the outline, as A17 presses.
    for (const check of [expectBackAroundEntry, expectBackToReadersPlace]) {
      await check(page, seed, PHONE, seed.comments.nested, openSheet(page), (target) =>
        target.tap()
      );
    }
  });
});

// SLOW(>=2s): the views seed, then Conversation loaded at 1440 px on a thread and twice at its
// own address, at its top and at its middle, an entry of the pane clicked, and the browser's Back
// and Forward, each waited on until the page's reads went quiet.
test("B2 with a mouse, an entry clicked in the pane writes one history entry: Back returns to the row before it, Forward to the entry @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, DESKTOP, async (page) => {
    // The reader's thread under an open question, a level down in the outline, as B1 and A17
    // press: the base's pane draws its entry, where it draws none of the last thread's
    // (`comments.late`, builds Job e2e-rows-bh5ff at main's a7b18b02).
    for (const check of [expectBackAroundEntry, expectBackToReadersPlace]) {
      await check(
        page,
        seed,
        DESKTOP,
        seed.comments.nested,
        async () => (await outlineScope(page, DESKTOP)).scope,
        (target) => target.click()
      );
    }
  });
});

// Rows B3 to B5, check `c-contents-back` as Verification versions 9, 12 and 13 widen it (the
// architect's answers on the preview's finding 1, dispatch://INFRA-6968/comment/e623c34c-4397-
// 45e9-b182-6f82cd129200 and dispatch://INFRA-6968/comment/664ce442-770e-4658-9639-570d7e51d40c):
// a press of a line of a view's index writes one history entry too, whose address names the line's
// group, so from an Outline sheet at 390 px Back keeps the reader on the view, at the address and
// the place of before the press, and Forward brings the group back to the column's top by an
// address that names it: a statement's `#b-` block (B3, Spec), a part of Decisions' `#part-<part>`
// (B4) and Verification's "Serve no statement" `#no-statement` (B5). The base's press scrolls the
// group and writes no entry, so its Back leaves the issue; the rows reach the press at the base
// too, through the base's own Outline control, sheet and index lines, and fail there on the
// history's length. Their negative controls are the head with the press's history entry taken out
// (`runs/neg-index-push.patch`), and with each fixed fragment taken out of the address the press
// writes (`runs/neg-part-yours.patch` for B4, `runs/neg-no-statement.patch` for B5): then the
// length stands and the address does not name the group.

/** Whether `url` opens the seed's issue on Spec at the block of statement `id`, read as the page
 *  reads an address (`issue-address.ts`'s `issueAddress`): the `#b-` fragment of the Spec view's
 *  own address (`blockPath`). */
function namesStatement(url: URL, seed: ViewsSeed, id: string): boolean {
  const route = parseIssuePath(url.pathname, url.search);
  if (route === undefined || route.key !== seed.key) return false;
  const { preset, target } = issueAddress(route, url.search, url.hash, seed.slugs.spec);
  return (
    preset === "spec" && target?.kind === "block" && blockNodeId(seed.slugs.spec, target.id) === id
  );
}

/** Whether `url` opens the seed's issue on `view` at `group` by `fragment`, its fixed one
 *  (`partPath`, `noStatementPath`), read as the page reads an address. */
function namesGroup(
  url: URL,
  seed: ViewsSeed,
  view: "decisions" | "verification",
  group: string,
  fragment: string
): boolean {
  const route = parseIssuePath(url.pathname, url.search);
  if (route === undefined || route.key !== seed.key) return false;
  const address = issueAddress(route, url.search, url.hash, seed.slugs.spec);
  return address.preset === view && address.group === group && url.hash === fragment;
}

/** Fails unless the row of node `id` stands at the column's top: its top at the view row's foot,
 *  within 2 px, where the page is long enough to scroll it so far (`placeInView`'s block start
 *  under `scroll-padding-top`). */
async function expectRowAtTheTop(page: Page, id: string, when: string): Promise<void> {
  const stood = await settledValue(`where the row of ${id} stands ${when}`, () =>
    page.evaluate((node) => {
      const edge =
        document.querySelector("[data-issue-page] [data-filter-row]")?.getBoundingClientRect()
          .bottom ?? 0;
      const row = document.querySelector(
        `[data-issue-page] [data-node-row][data-node-id="${CSS.escape(node)}"]`
      );
      return {
        atEnd: window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1,
        edge,
        top: row?.getBoundingClientRect().top ?? null,
      };
    }, id)
  );
  expect(stood.top, `${when}, the view draws no row of ${id}`).not.toBeNull();
  if (stood.atEnd && (stood.top ?? 0) > stood.edge + 2) return;
  expect(
    Math.abs((stood.top ?? Number.POSITIVE_INFINITY) - stood.edge),
    `${when}, the row of ${id} is not at the column's top: ${JSON.stringify(stood)}`
  ).toBeLessThanOrEqual(2);
}

/** Fails unless the group `id` of `view` stands at the column's top: its top at the view row's
 *  foot, within 2 px, where the page is long enough to scroll it so far, the heading line under
 *  the row names it (`headingAt`: the group whose first line stands at or above the foot), and the
 *  group's first row, the one the landing focused, stands clear of that line: the row starts at or
 *  below the line's foot, within a pixel, and the middle of its first line answers an element of
 *  the row and not the line's press (WCAG 2.2's 2.4.11, a focused row not hidden). A part's
 *  heading 18 px tall, with the first entry 26 px under the part's top, left the entry's first
 *  line under the line by touch, where the line is 49 px tall. */
async function expectGroupAtTheTop(
  page: Page,
  view: "decisions" | "verification",
  id: string,
  when: string
): Promise<void> {
  // The landing's focus is on the group's first row once it has placed the group.
  await expect
    .poll(
      () =>
        page.evaluate(
          () =>
            document.activeElement
              ?.closest("[data-issue-page] [data-group]")
              ?.getAttribute("data-group") ?? null
        ),
      { message: `${when}, the focus is not on a row of the group ${id}` }
    )
    .toBe(id);
  const stood = await settledValue(`where the group ${id} stands ${when}`, () =>
    page.evaluate((group) => {
      const edge =
        document.querySelector("[data-issue-page] [data-filter-row]")?.getBoundingClientRect()
          .bottom ?? 0;
      const box = document.querySelector(`[data-issue-page] [data-group="${CSS.escape(group)}"]`);
      return {
        atEnd: window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1,
        edge,
        top: box?.getBoundingClientRect().top ?? null,
      };
    }, id)
  );
  expect(stood.top, `${when}, ${view} draws no group ${id}`).not.toBeNull();
  if (stood.atEnd && (stood.top ?? 0) > stood.edge + 2) return;
  expect(
    Math.abs((stood.top ?? Number.POSITIVE_INFINITY) - stood.edge),
    `${when}, the group ${id} is not at the column's top: ${JSON.stringify(stood)}`
  ).toBeLessThanOrEqual(2);
  const heading = await headingReading(page, view);
  expect(
    heading.stuck.map((line) => line.id),
    `${when}, the heading line does not name the group ${id}`
  ).toEqual([id]);
  const clear = await settledValue(
    `where the first row of the group ${id} stands against the heading line ${when}`,
    () =>
      page.evaluate((bodies) => {
        const row = document.activeElement?.closest<HTMLElement>("[data-node-row]") ?? null;
        // The line hung under the view row: the one outside the views' bodies, where each
        // group's own heading carries the same mark.
        const line =
          [...document.querySelectorAll<HTMLElement>("[data-issue-page] [data-heading-line]")].find(
            (one) => one.closest(bodies) === null && one.checkVisibility()
          ) ?? null;
        /** The first line of the row's first words: the box of its first drawn text. */
        const firstLine = (within: HTMLElement) => {
          const walker = document.createTreeWalker(within, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            if ((node.textContent ?? "").trim() === "") continue;
            if (node.parentElement?.checkVisibility() !== true) continue;
            const range = document.createRange();
            range.selectNodeContents(node);
            const [text] = range.getClientRects();
            if (text !== undefined && text.width > 0 && text.height >= 8) return text;
          }
          return null;
        };
        const text = row === null ? null : firstLine(row);
        const point =
          text === null ? null : { x: text.left + text.width / 2, y: text.top + text.height / 2 };
        const hit = point === null ? null : document.elementFromPoint(point.x, point.y);
        return {
          answer:
            hit === null
              ? null
              : `${hit.tagName.toLowerCase()}${[...hit.attributes]
                  .filter((attribute) => attribute.name.startsWith("data-"))
                  .map((attribute) => `[${attribute.name}]`)
                  .join("")}`,
          inside: row?.contains(hit) === true,
          lineBottom: line?.getBoundingClientRect().bottom ?? null,
          point,
          row: row?.getAttribute("data-node-id") ?? null,
          rowTop: row?.getBoundingClientRect().top ?? null,
        };
      }, Object.values(VIEW_BODIES).join(", "))
  );
  expect(clear.row, `${when}, the focus is on no row of the group ${id}`).not.toBeNull();
  expect(clear.lineBottom, `${when}, no heading line stands under the view row`).not.toBeNull();
  expect(clear.point, `${when}, the first row of the group ${id} draws no text`).not.toBeNull();
  expect
    .soft(
      clear.inside,
      `${when}, the middle of the first line of the row ${clear.row} of the group ${id} is under ${clear.answer}: ${JSON.stringify(clear)}`
    )
    .toBe(true);
  expect
    .soft(
      (clear.lineBottom ?? Number.POSITIVE_INFINITY) - (clear.rowTop ?? Number.NEGATIVE_INFINITY),
      `${when}, the first row ${clear.row} of the group ${id} starts above the heading line's foot: ${JSON.stringify(clear)}`
    )
    .toBeLessThanOrEqual(1);
}

/**
 * Check `c-contents-back` around one press of the index line `line` of `view`, at 390×844 by touch
 * from the Outline sheet: the view loaded and scrolled to its middle, where the reader has a place
 * of their own and not the page's top. The press writes one history entry whose address `names`;
 * the group stands at the column's top (`atTheTop`); Back comes back to the address and the row at
 * the column's top of before the press, on the view; and Forward comes back to the address that
 * names the group, with the group at the column's top again.
 */
async function expectIndexPressWritesOneEntry(
  page: Page,
  seed: ViewsSeed,
  view: "decisions" | "spec" | "verification",
  line: string,
  names: (url: URL) => boolean,
  atTheTop: (when: string) => Promise<void>
): Promise<void> {
  await openView(page, seed, view);
  // A turn of the wheel first, the reader's own act, which ends whatever the page's opening holds
  // on the screen; then the page put at its middle.
  await turnWheel(page);
  await scrollDocumentTo(page, (await scrollRoom(page)) / 2);
  const had = await rowAtColumnTop(page);
  expect(had, `no row stands at the column's top at ${view}'s middle`).not.toBeNull();
  const sheet = await openSheet(page)();
  const historyLength = () => page.evaluate(() => window.history.length);
  const before = { address: page.url(), history: await historyLength() };
  await settleAfter(page, () => indexEntry(sheet, line).tap());
  await expect
    .poll(historyLength, {
      message: "the press of an index line wrote no history entry, or more than one",
    })
    .toBe(before.history + 1);
  await expect(page, "the address the press wrote does not name the line's group").toHaveURL(names);
  await atTheTop("after the press");
  await settleAfter(page, async () => {
    await page.goBack();
  });
  await expect(
    page,
    `Back did not keep the reader on ${view} at the address of before the press`
  ).toHaveURL(before.address);
  await expect(
    page.locator(`[data-issue-page] [data-${view}-body]`),
    `Back left ${view}`
  ).toBeVisible();
  expect(
    await rowAtColumnTop(page),
    "Back did not give the reader the place they had before the press"
  ).toBe(had);
  await settleAfter(page, async () => {
    await page.goForward();
  });
  await expect(
    page,
    "Forward did not come back to the address that names the line's group"
  ).toHaveURL(names);
  await atTheTop("after Forward");
}

// SLOW(>=2s): the views seed, then Spec loaded at 390 px, scrolled to its middle, the Outline sheet
// tapped open and an index line tapped, and the browser's Back and Forward, each waited on until the
// page's reads went quiet.
test("B3 by touch, an index line tapped in Spec's Outline sheet writes one history entry: Back keeps the reader on Spec before it, Forward brings the statement's group to the column's top @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    // A line that is not the first.
    const pressed = seed.statements[5] ?? "";
    await expectIndexPressWritesOneEntry(
      page,
      seed,
      "spec",
      pressed,
      (url) => namesStatement(url, seed, pressed),
      (when) => expectRowAtTheTop(page, pressed, when)
    );
  });
});

// SLOW(>=2s): the views seed, then Spec loaded at 390 px and at 1440 px, each scrolled to its
// middle, an index line pressed in the sheet or the pane, and the browser's Back.
// B3 to B5 read after Back the row at the column's top alone, and B1 and B2 the focus too: Back
// from a Contents entry gives the focus back to the row the reader had. The tester read, on the
// preview's copy of INFRA-1196 at ca42139b, Back from an index line put the page back at its place
// and left the focus on the pressed statement's row, 7,837 px above the screen at 390 px and
// 8,484 px at 1440 px, so the reader's next ArrowDown took the page 8,400 px back up to the
// statement after it. Back gives the row the reader had back at its place too, its top within
// 4 px of its top before the press, as B9 reads (the architect's ruling,
// dispatch://INFRA-6968/comment/b421325f-5c21-42b5-8388-1ef919cfba66).
test("B6 an index line pressed in Spec's sheet by touch or its pane with a mouse: Back gives the focus back to the row the reader had, on the screen, as Back from a Contents entry does @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  const pressed = seed.statements[5] ?? "";
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      await openView(page, seed, "spec");
      await turnWheel(page);
      await scrollDocumentTo(page, (await scrollRoom(page)) / 2);
      const had = await rowAtColumnTop(page);
      expect(
        had,
        `at ${sizeName(size)}, no row stands at the column's top at Spec's middle`
      ).not.toBeNull();
      const before = await settledTop(rowOf(page, had ?? ""));
      if (size.touch) {
        const sheet = await openSheet(page)();
        await settleAfter(page, () => indexEntry(sheet, pressed).tap());
      } else {
        await settleAfter(page, () => indexEntry(contentsPane(page), pressed).click());
      }
      await expect(
        page,
        `at ${sizeName(size)}, the press wrote no address of the statement's group`
      ).toHaveURL((url) => namesStatement(url, seed, pressed));
      await settleAfter(page, async () => {
        await page.goBack();
      });
      await expectRowHeld(
        page,
        size,
        had ?? "",
        `at ${sizeName(size)}, after Back from Spec's middle`,
        before
      );
    });
  }
});

// SLOW(>=2s): the views seed, then Verification loaded at 390 px and at 1440 px, each scrolled to
// the covered statement's 26th check, 200 px below the view row, a check's row pressed by the
// reader, the index's last line pressed in the sheet or
// the pane, and the browser's Back. B6 reads Spec, whose rows are statements. In Verification the
// reader's rows are checks: the tester read, on the preview's copy of INFRA-1196 at a8fe45bb, that
// Back from an index line put the focus on the statement at the column's top and not on the check
// the reader had pressed, and moved the page 1,214 px at 390 px and 105 px at 1440 px, which left
// that check's row off the screen, 1,883 px from the top at 390 px and 924 px at 1440 px.
test("B7 an index line pressed in Verification's sheet by touch or its pane with a mouse, after the reader put the focus on a check's row: Back gives the focus back to that check's row, on the screen @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  const checks = seed.checks.map((one) => one.id);
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      await openView(page, seed, "verification");
      await turnWheel(page);
      // At the seed's middle no check's row stood on the screen (Job e2e-rows-2xlbc at a8fe45bb),
      // so the reader stands among the covered statement's checks, its heading stuck under the
      // view row as the reader scrolls its group.
      await scrollRowToTop(page, seed.checks[25]?.id ?? "");
      await page.evaluate(() => window.scrollBy(0, -200));
      const had = await pressRowWords(page, size, checks);
      expect(
        had,
        `at ${where}, no check's row stands on the screen among the covered statement's checks`
      ).not.toBeNull();
      await expect
        .poll(() => focusedNodeId(page), {
          message: `at ${where}, the reader's press on the check's row put no focus on it`,
        })
        .toBe(had);
      const before = page.url();
      if (size.touch) {
        const sheet = await openSheet(page)();
        await settleAfter(page, () => sheet.locator("[data-index-entry]").last().tap());
      } else {
        await settleAfter(page, () =>
          contentsPane(page).locator("[data-index-entry]").last().click()
        );
      }
      await expect(page, `at ${where}, the press of the index line wrote no address`).not.toHaveURL(
        before
      );
      await settleAfter(page, async () => {
        await page.goBack();
      });
      await expectRowHeld(
        page,
        size,
        had ?? "",
        `at ${where}, after Back from Verification's middle`
      );
    });
  }
});

// SLOW(>=2s): the views seed, then Decisions loaded at 390 px and at 1440 px, each scrolled to its
// middle, a row pressed by the reader, the "yours" index line pressed in the sheet or the pane,
// and the browser's Back, Forward and Back again. B4 reads one Back and one Forward. The tester
// read, on the preview's copy of INFRA-1196 at a8fe45bb, that the first Back gave the reader's row
// its focus, but the second Back, to the same entry of the history, left the focus on the part's
// first decision that Forward had focused, 21,279 px above the screen at 1440 px, so the reader's
// next ArrowDown took the page about 20,000 px up.
test('B8 the "yours" index line pressed in Decisions\' sheet by touch or its pane with a mouse: Back, Forward and Back again give the focus back to the row the reader had, on the screen @views', async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      const where = sizeName(size);
      await openView(page, seed, "decisions");
      await turnWheel(page);
      await scrollDocumentTo(page, (await scrollRoom(page)) / 2);
      const had = await pressRowWords(page, size);
      expect(had, `at ${where}, no row stands on the screen at Decisions' middle`).not.toBeNull();
      await expect
        .poll(() => focusedNodeId(page), {
          message: `at ${where}, the reader's press on the row put no focus on it`,
        })
        .toBe(had);
      if (size.touch) {
        const sheet = await openSheet(page)();
        await settleAfter(page, () => indexEntry(sheet, "yours").tap());
      } else {
        await settleAfter(page, () => indexEntry(contentsPane(page), "yours").click());
      }
      await expect(page, `at ${where}, the press wrote no address of the "yours" part`).toHaveURL(
        (url) => namesGroup(url, seed, "decisions", "yours", "#part-yours")
      );
      await settleAfter(page, async () => {
        await page.goBack();
      });
      await expectRowHeld(page, size, had ?? "", `at ${where}, after Back`);
      await settleAfter(page, async () => {
        await page.goForward();
      });
      await settleAfter(page, async () => {
        await page.goBack();
      });
      await expectRowHeld(page, size, had ?? "", `at ${where}, after Back, Forward and Back again`);
    });
  }
});

/** For B9, each view's reader's row and press: where the page is put before the reader presses a
 *  row's words, which rows the press may take, and the line of the sheet or the pane pressed. */
const BACK_PLACES: readonly {
  readonly view: "conversation" | "decisions" | "spec" | "verification";
  readonly put: (page: Page, seed: ViewsSeed) => Promise<void>;
  readonly rows: (seed: ViewsSeed) => readonly string[] | undefined;
  readonly line: (scope: Locator, seed: ViewsSeed) => Locator;
}[] = [
  {
    // At 390 px no statement's row stood wholly on the screen at the seed's middle (Job
    // e2e-rows-bslnn), so a known statement's row is put 200 px below the view row.
    view: "spec",
    put: async (page, seed) => {
      await scrollRowToTop(page, seed.statements[10] ?? "");
      await page.evaluate(() => window.scrollBy(0, -200));
    },
    rows: (seed) => seed.statements,
    line: (scope, seed) => indexEntry(scope, seed.statements[5] ?? ""),
  },
  {
    // At the seed's middle no check's row stands on the screen, as B7 reads.
    view: "verification",
    put: async (page, seed) => {
      await scrollRowToTop(page, seed.checks[25]?.id ?? "");
      await page.evaluate(() => window.scrollBy(0, -200));
    },
    rows: (seed) => seed.checks.map((one) => one.id),
    line: (scope) => scope.locator("[data-index-entry]").last(),
  },
  {
    view: "decisions",
    put: async (page) => scrollDocumentTo(page, (await scrollRoom(page)) / 2),
    rows: () => undefined,
    line: (scope) => indexEntry(scope, "yours"),
  },
  {
    // At 390 px no row stood wholly on the screen at the seed's middle (Job e2e-rows-bh5cb), so
    // the thread of one short line is put 200 px below the view row.
    view: "conversation",
    put: async (page, seed) => {
      await scrollRowToTop(page, seed.comments.short);
      await page.evaluate(() => window.scrollBy(0, -200));
    },
    rows: (seed) => [seed.comments.short],
    line: (scope, seed) => contentsEntry(scope, seed.comments.nested),
  },
];

// SLOW(>=2s): the views seed, then each of Spec, Verification, Decisions and Conversation loaded at
// 390 px and at 1440 px, a row pressed by the reader near the column's middle, a line of the index
// or a Contents entry pressed in the sheet or the pane, then Back, and Forward and Back twice more.
// B6 to B8 read the focus and that the row is on the screen. The tester read, on the preview's
// copies of INFRA-1196 and INFRA-481 at 1e1f1121, that in Decisions each Back moved the page by a
// fixed amount, so the reader's row came back lower on the screen each time (INFRA-1196 at 390 px:
// 109 px before the press, then 303, 497 and 691 px; INFRA-481 at 1440 px: 167 px, then 333, 499,
// 665 and 831 px), while Spec, Verification and Conversation gave it back at the same place.
test("B9 in Spec, Verification, Decisions and Conversation, by touch from the sheet and with a mouse from the pane: after each of three Backs the row the reader had has the focus and stands where it stood on the screen before the press @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const place of BACK_PLACES) {
        const where = `${place.view} at ${sizeName(size)}`;
        await openView(page, seed, place.view);
        await turnWheel(page);
        await place.put(page, seed);
        const had = await pressRowWords(page, size, place.rows(seed));
        expect(had, `${where}: no row stands on the screen for the reader to press`).not.toBeNull();
        await expect
          .poll(() => focusedNodeId(page), {
            message: `${where}: the reader's press on the row put no focus on it`,
          })
          .toBe(had);
        const before = await settledTop(rowOf(page, had ?? ""));
        const scope = size.touch ? await openSheet(page)() : contentsPane(page);
        await settleAfter(page, async () => {
          const line = place.line(scope, seed);
          if (size.touch) await line.tap();
          else await line.click();
        });
        const tops: (number | null)[] = [];
        for (let back = 1; back <= 3; back += 1) {
          if (back > 1) {
            await settleAfter(page, async () => {
              await page.goForward();
            });
          }
          await settleAfter(page, async () => {
            await page.goBack();
          });
          await expectRowHeld(page, size, had ?? "", `${where}, after Back ${back}`);
          tops.push(await settledTop(rowOf(page, had ?? "")));
        }
        const moved = tops.findIndex(
          (top) => top === null || before === null || Math.abs(top - before) > BACK_PLACE_PX
        );
        if (moved >= 0) {
          failures.push(
            `${where}: the reader's row stood at ${before} px before the press, and at ${tops.join(", ")} px after Backs 1 to 3; Back ${moved + 1} first moved it ${(tops[moved] ?? 0) - (before ?? 0)} px`
          );
        }
      }
    });
  }
  expect(failures, "a Back gave the reader's row back off the place it stood:").toEqual([]);
});

// Rows B10 to B13 (the design's part 8 at version 98; plan version 102's Task 3; check
// `c-contents-back`; the architect's ruling,
// dispatch://INFRA-6968/comment/34642418-8cf1-488a-82f7-5cb18f5e8f18): B9's steps - the
// reader's row R focused near the column's middle and its top read, a press of a line of the
// index or of a Contents entry in the sheet by touch or in the pane with a mouse, then Back -
// with what changes while the reader is at the entry the press wrote (B10), the place the reader
// leaves last after a Back (B11), R gone at Back (B12) and the Outline sheet open at Back (B13).
// Each case is read on its own and named in its row's failures with its view, its size and what
// it changed, R, the drawing the focus took and the tops read; a change that changes nothing
// above R fails its own setup, so each landing a row reads follows a change. The readers and the
// writes are `e2e/issue-page-back.ts`'s, which says what a row writes and where: on the seed,
// only blocks a row adds and takes back; what cannot be taken back, on a copy of the seed's
// parent the row writes for itself. Their negative control is `7614b4ed`'s page, the head before
// the fix, over this head's server and these fixtures (the architect's record,
// dispatch://INFRA-6968/comment/8426ba83-6d7e-47e2-9339-cae210c715e1): its Back gives R the
// offset the browser restores, or the column's top where that leaves R's top off the screen,
// lands on a check's first drawing, focuses R again after the reader moved on, focuses the row
// the press landed on where R is gone, and focuses R behind an open sheet.

/** One view's place for a row of B10 to B13: `reach` puts the page where the reader presses a
 *  row's words, the view loaded, and answers the rows the press may take (undefined: any), and
 *  `line` is the line of the sheet or the pane the reader presses. */
interface BackPlace {
  readonly view: "conversation" | "decisions" | "spec" | "verification";
  readonly reach: (page: Page, seed: ViewsSeed) => Promise<readonly string[] | undefined>;
  readonly line: (scope: Locator, seed: ViewsSeed) => Locator;
}

/** B9's place in `view` (`BACK_PLACES`). */
function b9Place(view: BackPlace["view"]): BackPlace {
  const place = BACK_PLACES.find((one) => one.view === view);
  if (place === undefined) throw new Error(`B9 holds no place in ${view}`);
  return {
    line: place.line,
    reach: async (page, seed) => {
      await place.put(page, seed);
      return place.rows(seed);
    },
    view,
  };
}

/** Verification's place for B10's writes: R among the checks that serve no statement, 200 px
 *  under the view row, and the index's first line, the covered statement's group, so every
 *  statement's group but the reader's stands above R. B9's R stands in the covered statement's
 *  group, which draws 50 checks, where 2,000 px of checks above R would take it off the group's
 *  first page. */
const LOOSE_CHECKS: BackPlace = {
  line: (scope) => scope.locator("[data-index-entry]").first(),
  reach: async (page, seed) => {
    await scrollRowToTop(page, seed.checks[69]?.id ?? "");
    await page.evaluate(() => window.scrollBy(0, -200));
    return seed.checks.slice(60, 145).map((one) => one.id);
  },
  view: "verification",
};

/** Decisions' place for B10's writes: R the middle entry of the reader's decisions, 200 px under
 *  the view row, and the open questions' index line, so the open questions and the decisions that
 *  wait for review stand above R. B9's R stands at the view's middle, among the open questions. */
const YOURS: BackPlace = {
  line: (scope) => indexEntry(scope, "open_questions"),
  reach: async (page) => {
    const yours = await rowsOfGroup(page, "yours");
    const had = yours[Math.floor(yours.length / 2)] ?? "";
    await scrollRowToTop(page, had);
    await page.evaluate(() => window.scrollBy(0, -200));
    return [had];
  },
  view: "decisions",
};

/** How many entries the reader's history holds. */
function historyLength(page: Page): Promise<number> {
  return page.evaluate(() => window.history.length);
}

/** Loads `place`'s view of `seed`, puts the page where the place says and presses a row's words
 *  as B9 does (`pressRowWords`), and answers R, the row the press focused, where it stands. */
async function reachRow(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  place: BackPlace,
  where: string
): Promise<Placed> {
  await openView(page, seed, place.view, { key: seed.key });
  await turnWheel(page);
  const pressed = await pressRowWords(page, size, await place.reach(page, seed));
  expect(pressed, `${where}: no row stands on the screen for the reader to press`).not.toBeNull();
  await expect
    .poll(() => focusedNodeId(page), {
      message: `${where}: the reader's press on the row put no focus on it`,
    })
    .toBe(pressed);
  const { focused } = await readRows(page, null);
  expect(focused, `${where}: the focus is in no row of the view`).not.toBeNull();
  return focused as Placed;
}

/** The reader's press of `line` in the sheet by touch or in the pane with a mouse, which writes
 *  the entry the reader goes Back from; answers the row the press put the focus on, the other
 *  entry's row, where it put it on one. If given, `beforeChoice` runs after the phone sheet
 *  settles and immediately before the Contents/index choice (before the click on desktop). */
async function pressAway(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  line: BackPlace["line"],
  beforeChoice?: () => Promise<void>
): Promise<Placed | null> {
  const scope = size.touch ? await openSheet(page)() : contentsPane(page);
  if (beforeChoice !== undefined) await beforeChoice();
  await settleAfter(page, async () => {
    if (size.touch) await line(scope, seed).tap();
    else await line(scope, seed).click();
  });
  return (await readRows(page, null)).focused;
}

/** Back, then Forward and Back twice more, as B9 goes, each Back read for R (`had`) with the
 *  focus at the top it stood at the press, within B9's 4 px (`BACK_PLACE_PX`); answers each Back
 *  that does not land it so, named with `where`. */
async function threeBacks(page: Page, had: Placed, where: string): Promise<string[]> {
  const failures: string[] = [];
  for (let back = 1; back <= 3; back += 1) {
    if (back > 1) {
      await settleAfter(page, async () => {
        await page.goForward();
      });
    }
    await settleAfter(page, async () => {
      await page.goBack();
    });
    const { focused } = await readRows(page, had);
    const failure = landingFailure(focused, had, had.top, BACK_PLACE_PX);
    if (failure !== undefined) failures.push(`${where}, after Back ${back}: ${failure}`);
  }
  return failures;
}

/** Where a change of B10 is made: at the entry the press wrote, with R (`had`) as it stood at the
 *  press and the view's rows around R as they stand at the entry before the change (`there`). */
interface AwayAt {
  readonly page: Page;
  readonly seed: ViewsSeed;
  readonly size: ViewSize;
  readonly had: Placed;
  readonly there: RowsReading;
  readonly where: string;
}

/** A change made while the reader is at the entry (B10): `prepare` writes, before the view loads,
 *  what the change then takes away; `apply` makes the change and fails the case's setup, naming
 *  it, unless it changed what stands above R; `undo` takes back what it wrote on the seed. */
interface AwayChange {
  readonly name: string;
  readonly prepare?: () => Promise<void>;
  readonly apply: (at: AwayAt) => Promise<void>;
  readonly undo?: () => Promise<void>;
}

/** R's row as the page draws it after a change, and how far the change moved R's top in the
 *  document; fails the case's setup where the page no longer draws R. */
async function movedBy(at: AwayAt): Promise<{ readonly moved: number; readonly now: RowsReading }> {
  const now = await readRows(at.page, at.had);
  expect(now.drawing, `${at.where}: the change took R off the page`).not.toBeNull();
  return { moved: Math.round((now.drawing?.docTop ?? 0) - (at.there.drawing?.docTop ?? 0)), now };
}

/** Another session's write of about `target` px of rows above R: `pitch` reads the room one row
 *  of the write's kind takes in the view, and `write` writes as many rows as `target` px takes,
 *  so the growth is the page's own measure and no count of lines. */
function grown(
  name: string,
  target: number,
  pitch: (page: Page) => Promise<number>,
  write: (count: number) => Promise<Written>
): AwayChange {
  let written: Written | undefined;
  return {
    apply: async (at) => {
      const room = await pitch(at.page);
      expect(room, `${at.where}: one row of the write takes ${room} px`).toBeGreaterThan(0);
      const count = Math.ceil(target / room);
      await settleAfter(at.page, async () => {
        written = await write(count);
        const nodes = written.nodes;
        await expect
          .poll(() => drawnCount(at.page, nodes), {
            message: `${at.where}: the page does not draw the ${count} rows another session wrote`,
            timeout: SEED_ROWS_MS,
          })
          .toBe(count);
      });
      const { moved, now } = await movedBy(at);
      expect(
        now.above - at.there.above,
        `${at.where}: the ${count} rows another session wrote do not stand above R`
      ).toBe(count);
      expect(
        moved >= target * 0.75 && moved <= target * 2,
        `${at.where}: ${count} rows of ${room} px moved R ${moved} px down the document, not about ${target} px`
      ).toBe(true);
    },
    name,
    undo: async () => {
      await written?.remove?.();
    },
  };
}

/** Another session's delete of rows above R, which `write` writes before the view loads. */
function deletedAbove(name: string, write: () => Promise<Written>): AwayChange {
  const rows = ownRows(write);
  return {
    apply: async (at) => {
      const nodes = rows.nodes();
      await expect
        .poll(() => drawnCount(at.page, nodes), {
          message: `${at.where}: the page does not draw the rows another session deletes`,
        })
        .toBe(nodes.length);
      await settleAfter(at.page, async () => {
        await rows.takeBack();
        await expect
          .poll(() => drawnCount(at.page, nodes), {
            message: `${at.where}: the page still draws the rows another session deleted`,
            timeout: SEED_ROWS_MS,
          })
          .toBe(0);
      });
      const { moved, now } = await movedBy(at);
      expect(
        at.there.above - now.above,
        `${at.where}: the rows another session deleted did not stand above R`
      ).toBe(nodes.length);
      expect(moved, `${at.where}: the delete did not move R up the document`).toBeLessThan(
        -2 * BACK_PLACE_PX
      );
    },
    name,
    prepare: rows.prepare,
    undo: rows.takeBack,
  };
}

/** The reader's Hide of the pane at the entry, at 1440×900: the column widens, and In short
 *  stands above the view's first row (the design's part 3.3). */
const PANE_HIDDEN: AwayChange = {
  apply: async (at) => {
    await expect(hideControl(at.page), `${at.where}: the pane draws no Hide`).toBeVisible();
    await settleAfter(at.page, () => hideControl(at.page).click());
    await expect(contentsPane(at.page), `${at.where}: Hide left the pane standing`).toHaveCount(0);
    const { moved, now } = await movedBy(at);
    const brief = await settledTop(inShort(at.page));
    expect(
      brief !== null && brief < (now.drawing?.top ?? Number.NEGATIVE_INFINITY),
      `${at.where}: In short stands nowhere above R once the pane is hidden (${brief} px)`
    ).toBe(true);
    expect(
      Math.abs(moved),
      `${at.where}: hiding the pane did not move R in the document`
    ).toBeGreaterThan(2 * BACK_PLACE_PX);
  },
  name: "the pane hidden by its Hide",
};

/** The reader's fold, at the entry, of the entry's thread, which stands above R. */
const THREAD_FOLDED: AwayChange = {
  apply: async (at) => {
    const fold = rowOf(at.page, at.seed.comments.nested)
      .first()
      .getByRole("button", { exact: true, name: CONTROL_LABELS.fold })
      .first();
    await expect(fold, `${at.where}: the entry's thread draws no Fold`).toBeVisible();
    await settleAfter(at.page, async () => {
      if (at.size.touch) await fold.tap();
      else await fold.click();
    });
    const { moved, now } = await movedBy(at);
    expect(now.above, `${at.where}: the fold took no row above R away`).toBeLessThan(
      at.there.above
    );
    expect(moved, `${at.where}: the fold did not move R up the document`).toBeLessThan(
      -2 * BACK_PLACE_PX
    );
  },
  name: "the entry's thread folded by its Fold",
};

/** The reader's Focus branch, at the entry, in the sheet by touch or the pane with a mouse, which
 *  draws the entry's branch alone, and R outside it; the sheet is closed again before Back. */
const BRANCH_FOCUSED: AwayChange = {
  apply: async (at) => {
    const scope = at.size.touch ? await openSheet(at.page)() : contentsPane(at.page);
    const branch = scope.getByRole("button", { exact: true, name: CONTROL_LABELS.focus_branch });
    await settleAfter(at.page, async () => {
      if (at.size.touch) await branch.tap();
      else await branch.click();
    });
    await expect(branch, `${at.where}: Focus branch is not on`).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    if (at.size.touch) {
      await settleAfter(at.page, () => at.page.keyboard.press("Escape"));
      await expect(outlineSheet(at.page), `${at.where}: Escape left the sheet open`).toBeHidden();
    }
    const { drawing } = await readRows(at.page, at.had);
    expect(drawing, `${at.where}: the branch Focus branch draws holds R`).toBeNull();
  },
  name: "Focus branch on at the entry, R outside the branch",
};

/** B10's case of `change` in `place`'s view of `seed` at `size`: R pressed, the place's line
 *  pressed, the change made at the entry, then three Backs; answers each Back that does not give
 *  R back at its top with the focus on it. */
async function awayFailures(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  place: BackPlace,
  change: AwayChange
): Promise<string[]> {
  const where = `${place.view} at ${sizeName(size)}, ${change.name}`;
  try {
    await change.prepare?.();
    const had = await reachRow(page, seed, size, place, where);
    await pressAway(page, seed, size, place.line);
    const there = await readRows(page, had);
    expect(there.drawing, `${where}: the page draws no R at the entry`).not.toBeNull();
    const entries = await historyLength(page);
    await change.apply({ had, page, seed, size, there, where });
    expect(await historyLength(page), `${where}: the change wrote an entry of the history`).toBe(
      entries
    );
    return await threeBacks(page, had, `${where}, R ${drawingName(had)} at ${had.top} px`);
  } finally {
    await change.undo?.();
  }
}

/** B10's writes of another session on the seed's own Spec and Verification, each taken back
 *  where its case ends: about 200 px and about 2,000 px of statements, and of checks, above R,
 *  and a delete of statements, and of checks, above R. Statements go before statement 5, above
 *  B9's R and the statement whose index line the reader presses; checks go to the groups of
 *  statements 2, 4, 5 and 6 in turn, which hold one check each, so none of them reaches a group's
 *  second page. */
function seedWrites(seed: ViewsSeed): readonly (readonly [BackPlace, AwayChange])[] {
  const statements = (count: number) =>
    writeStatements(
      seed,
      { before: `block:${requirementBlockId(5)}` },
      Array.from(
        { length: count },
        (_unused, at) => `Statement ${at + 1} of another session stands on a row of its own.`
      )
    );
  const checks = (count: number) =>
    writeChecks(
      seed,
      { before: `block:${checkBlockId(146)}` },
      Array.from({ length: count }, (_unused, at) => ({
        serves: [2, 4, 5, 6][at % 4] ?? 2,
        words: `Check ${at + 1} of another session holds its own state.`,
      }))
    );
  // The room a plain statement of the seed takes, and a check of the seed's with no result, as
  // the write's own do: a check with results draws its latest one under its words.
  const statementPitch = (page: Page) =>
    pitchOf(page, seed.statements[34] ?? "", seed.statements[35] ?? "");
  const checkPitch = (page: Page) =>
    pitchOf(page, seed.checks[76]?.id ?? "", seed.checks[77]?.id ?? "");
  const spec = b9Place("spec");
  return [
    [
      spec,
      grown("another session's 200 px of statements above R", 200, statementPitch, statements),
    ],
    [
      spec,
      grown("another session's 2,000 px of statements above R", 2_000, statementPitch, statements),
    ],
    [spec, deletedAbove("another session's delete of statements above R", () => statements(3))],
    [LOOSE_CHECKS, grown("another session's 200 px of checks above R", 200, checkPitch, checks)],
    [
      LOOSE_CHECKS,
      grown("another session's 2,000 px of checks above R", 2_000, checkPitch, checks),
    ],
    [LOOSE_CHECKS, deletedAbove("another session's delete of checks above R", () => checks(3))],
  ];
}

/** B10's writes of another session on the copy of the seed's parent (`writeViewsCopy`), which
 *  cannot be taken back: about 200 px and about 2,000 px of open questions above R in Decisions
 *  and of replies in an earlier thread above R in Conversation; and a delete of decisions that
 *  wait for review above R in Decisions, and of statements above R in Conversation. The comments'
 *  creation times and ids give the root order, as `orderConversation` orders them. Each size
 *  replies in two roots of its own among the first four suitable roots. R is B9's short root
 *  where those four precede it, else the fifth suitable root. B9 itself stays unchanged. */
async function copyWrites(
  copy: ViewsSeed,
  size: ViewSize
): Promise<readonly (readonly [BackPlace, AwayChange])[]> {
  const token = `back${crypto.randomUUID().slice(0, 8)}`;
  const roots = (await listComments(copy.key))
    .filter(
      (comment) =>
        comment.reply_to === null &&
        comment.ask_id === null &&
        comment.answers === null &&
        /^Thread \d+ of the reader opens here\.$/.test(comment.body)
    )
    .sort(
      (one, other) =>
        compareTimestamps(one.created_at, other.created_at) || one.id.localeCompare(other.id)
    );
  const shortAt = roots.findIndex((root) => root.id === copy.comments.short);
  expect(
    shortAt,
    `${copy.key}: the comments read holds no short root of B9`
  ).toBeGreaterThanOrEqual(0);
  const r = roots[Math.max(4, shortAt)];
  expect(r, `${copy.key}: no short root has four suitable roots before it`).toBeDefined();
  const [near, far] = roots.slice(size.touch ? 0 : 2, size.touch ? 2 : 4).map((root) => root.id);
  const asks = (count: number) =>
    askQuestions(
      copy,
      Array.from(
        { length: count },
        (_unused, at) => `Which way does part ${at + 1} of ${token} go?`
      )
    );
  const replies = (to: string) => async (count: number) => {
    const bodies = Array.from(
      { length: count },
      (_unused, at) => `Reply ${at + 1} of the other person in the thread.`
    );
    return { nodes: (await commentAsOther(copy, bodies, to)).nodes };
  };
  const askPitch = async (page: Page) => {
    const open = await rowsOfGroup(page, "open_questions");
    return pitchOf(page, open[10] ?? "", open[11] ?? "");
  };
  const replyPitch = (page: Page) =>
    pitchOf(page, copy.comments.deep[2] ?? "", copy.comments.deep[3] ?? "");
  const decisions = () =>
    writeDecisions(copy, [`Decision 1 of ${token}`, `Decision 2 of ${token}`], 20);
  const statements = () =>
    writeStatements(
      copy,
      { before: `block:${requirementBlockId(11)}` },
      [1, 2, 3].map((at) => `Statement ${at} of another session stands on a row of its own.`)
    );
  const conversation: BackPlace = {
    line: b9Place("conversation").line,
    reach: async (page) => [await underTheRow(page, r?.id ?? "")],
    view: "conversation",
  };
  return [
    [YOURS, grown("another session's 200 px of open questions above R", 200, askPitch, asks)],
    [YOURS, grown("another session's 2,000 px of open questions above R", 2_000, askPitch, asks)],
    [YOURS, deletedAbove("another session's delete of decisions above R", decisions)],
    [
      conversation,
      grown(
        "another person's 200 px of replies in a thread above R",
        200,
        replyPitch,
        replies(near ?? "")
      ),
    ],
    [
      conversation,
      grown(
        "another person's 2,000 px of replies in a thread above R",
        2_000,
        replyPitch,
        replies(far ?? "")
      ),
    ],
    [conversation, deletedAbove("another session's delete of statements above R", statements)],
  ];
}

// SLOW(>=2s): the views seed, then at 390 px and at 1440 px Spec and Verification each loaded six
// times, a row pressed near the column's middle, a line of the index pressed in the sheet or the
// pane, another session's write or delete through the API waited on until the page drew it, and
// Back, Forward, Back, Forward and Back, each waited on until the page's reads went quiet.
test("B10 in Spec and Verification, another session's write of about 200 px and about 2,000 px above R, or its delete above R, while the reader is at the entry: after each of three Backs R has the focus within 4 px of its top at the press @views", async ({
  browser,
}) => {
  test.setTimeout(1_800_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const [place, change] of seedWrites(seed)) {
        failures.push(...(await awayFailures(page, seed, size, place, change)));
      }
    });
  }
  expect(failures, "a Back gave R back off its place after a change above it:").toEqual([]);
});

// SLOW(>=2s): a copy of the seed's parent written, then at 390 px and at 1440 px Decisions and
// Conversation each loaded three times, a row pressed near the column's middle, a line of the
// index or a Contents entry pressed, another session's write or delete through the API waited on
// until the page drew it, and Back, Forward, Back, Forward and Back.
test("B10 in Decisions and Conversation, another session's open questions or replies of about 200 px and about 2,000 px above R, or its delete above R, while the reader is at the entry: after each of three Backs R has the focus within 4 px of its top at the press @views", async ({
  browser,
}) => {
  test.setTimeout(2_400_000);
  const seed = seeded();
  const copy = await writeViewsCopy("B10: the views copy another session writes on");
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const [place, change] of await copyWrites(copy, size)) {
        failures.push(...(await awayFailures(page, copy, size, place, change)));
      }
    });
  }
  expect(failures, "a Back gave R back off its place after a change above it:").toEqual([]);
});

// SLOW(>=2s): the views seed, then at 1440 px each of the four views loaded, a row pressed, a
// line of the index or a Contents entry pressed and the pane hidden; and at 390 px and at 1440 px
// Conversation loaded twice, a row pressed, a Contents entry pressed, and the entry's thread
// folded or Focus branch turned on; then Back, Forward, Back, Forward and Back.
test("B10 the reader's own change at the entry - the pane hidden at 1440 px in each view, and in Conversation a fold above R or Focus branch with R outside it: after each of three Backs R has the focus within 4 px of its top at the press @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const view of ["spec", "verification", "decisions", "conversation"] as const) {
    // A context of its own each, since the page keeps the pane hidden for the reader.
    await withViews(browser, seed, DESKTOP, async (page) => {
      failures.push(...(await awayFailures(page, seed, DESKTOP, b9Place(view), PANE_HIDDEN)));
    });
  }
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const change of [THREAD_FOLDED, BRANCH_FOCUSED]) {
        failures.push(...(await awayFailures(page, seed, size, b9Place("conversation"), change)));
      }
    });
  }
  expect(failures, "a Back gave R back off its place after the reader's change:").toEqual([]);
});

/** How far above the column's top a tall R's top stands at the press (case 7e of the
 *  implementer's list, which B10 names). */
const TALL_ABOVE = 300;

/** A check's own facts, which its focus draws, under its row: a press there keeps them drawn,
 *  where a press on the check's words or its results shuts them. */
const CHECK_FACTS = ":scope > [data-node-body]";

/** Presses R's real words, within `within` where given, to focus the first drawing of node `id`,
 *  then scrolls inside that still-focused row until its top stands `TALL_ABOVE` px above the
 *  column's top. Answers R at that departure place, failing unless the focus and top hold. */
async function tallRow(
  page: Page,
  size: ViewSize,
  id: string,
  within: string | undefined,
  where: string
): Promise<Placed> {
  const drawing = await firstDrawing(page, id);
  expect(drawing, `${where}: the view draws no row of ${id}`).not.toBeNull();
  const r = drawing as Drawing;
  await scrollRowToTop(page, id);
  const pressed = await pressRow(page, size, r, within === undefined ? {} : { within });
  expect(pressed, `${where}: R draws no words on the screen to press`).not.toBeNull();
  expect(
    sameDrawing((await readRows(page, r)).focused, r),
    `${where}: the press put no focus on R`
  ).toBe(true);
  await scrollRowToTop(page, id);
  await page.evaluate((by) => window.scrollBy(0, by), TALL_ABOVE);
  const reading = await readRows(page, r);
  expect(sameDrawing(reading.focused, r), `${where}: the scroll moved the focus off R`).toBe(true);
  const top = reading.focused?.top ?? Number.NaN;
  expect(
    Math.abs(reading.edge - TALL_ABOVE - top),
    `${where}: R's top stands at ${top} px at the press, not about ${TALL_ABOVE} px above the column's top at ${reading.edge} px`
  ).toBeLessThanOrEqual(60);
  return reading.focused as Placed;
}

/** Puts the drawing of the seed's check of four statements under its second statement, R, on the
 *  screen with its drawing under its first statement above it, then presses R's words.
 *  Both drawings must stand on the screen. Answers R, or the press's failure with its actual
 *  focused drawing, so only this case's Backs are omitted when the press missed. */
async function laterDrawing(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  where: string
): Promise<Placed | string> {
  const check = seed.checks[149]?.id ?? "";
  const first = seed.statements[6] ?? "";
  const earlier: Drawing = { group: first, id: check };
  const later: Drawing = { group: seed.statements[7] ?? "", id: check };
  await scrollRowToTop(page, first);
  await page.evaluate(() => window.scrollBy(0, -200));
  expect(
    await pressRow(page, size, later),
    `${where}: the later drawing draws no words on the screen to press`
  ).not.toBeNull();
  const reading = await readRows(page, earlier);
  const top = reading.drawing?.top ?? Number.NaN;
  expect(
    top >= reading.edge && top < reading.height,
    `${where}: the earlier drawing's top stands off the screen at the press, at ${top} px`
  ).toBe(true);
  if (!sameDrawing(reading.focused, later)) {
    return `${where}, press: the focus is on ${drawingName(reading.focused)}, not on the later drawing ${drawingName(later)}`;
  }
  return reading.focused as Placed;
}

/** B10's case of R's own drawing in `view` at `size`: `hold` asserts the setup and presses R.
 *  A press failure is returned without this case's Backs. Otherwise, press B9's line of the
 *  view and read three Backs. */
async function drawingFailures(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  view: BackPlace["view"],
  name: string,
  hold: (where: string) => Promise<Placed | string>
): Promise<string[]> {
  const where = `${view} at ${sizeName(size)}, ${name}`;
  await openView(page, seed, view);
  await turnWheel(page);
  const had = await hold(where);
  if (typeof had === "string") return [had];
  await pressAway(page, seed, size, b9Place(view).line);
  return threeBacks(page, had, `${where}, R ${drawingName(had)} at ${had.top} px`);
}

/** The seed's check with the long command, its facts opened by a press of its words, then held
 *  as a tall R (`tallRow`), pressed in its facts, which keeps them drawn. */
async function openedCommand(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  where: string
): Promise<Placed> {
  const words = rowOf(page, seed.command).locator("[data-verification-check-words]").first();
  await settleAfter(page, async () => {
    if (size.touch) await words.tap();
    else await words.click();
  });
  await expect(rowOf(page, seed.command), `${where}: R's facts are shut`).toHaveAttribute(
    "aria-expanded",
    "true"
  );
  return tallRow(page, size, seed.command, CHECK_FACTS, where);
}

// SLOW(>=2s): the views seed, then at 390 px and at 1440 px Verification loaded at the check of
// four statements, and each view loaded at its tallest row, its words or facts pressed to focus
// it, then scrolled to put its top 300 px above the column's top, a line of the index or a Contents
// entry pressed, then Back, Forward, Back, Forward and Back.
test("B10 R's own drawing: in Verification the later of a check's two drawings, the earlier on the screen, and in each view a tall R whose top stands 300 px above the column's top: after each of three Backs that drawing has the focus within 4 px of its top at the press @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  const tall: readonly (readonly [BackPlace["view"], string, string])[] = [
    ["spec", seed.long, "R the statement of 12,000 words, 300 px above"],
    ["conversation", seed.comments.long, "R the agent's long comment, 300 px above"],
    ["decisions", seed.decisions.kept, "R the decision of 600 words, 300 px above"],
  ];
  const twoDrawings = "R the later of a check's two drawings, the earlier on the screen";
  const command = "R the check with the long command, its facts open, 300 px above";
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      const later = (where: string) => laterDrawing(page, seed, size, where);
      failures.push(
        ...(await drawingFailures(page, seed, size, "verification", twoDrawings, later))
      );
      for (const [view, id, name] of tall) {
        const hold = (where: string) => tallRow(page, size, id, undefined, where);
        failures.push(...(await drawingFailures(page, seed, size, view, name, hold)));
      }
      const opened = (where: string) => openedCommand(page, seed, size, where);
      failures.push(...(await drawingFailures(page, seed, size, "verification", command, opened)));
    });
  }
  expect(failures, "a press or a Back did not give R's own drawing at its place:").toEqual([]);
});

/** B11's case in `place`'s view of `seed` at `size`: R pressed, the line pressed and Back; then
 *  the reader's scroll that takes R off the screen (`scrolled`), or a press on another row X; then
 *  Forward and Back. Answers what is wrong with where the second Back left the focus: the place
 *  the reader left last - X, or the row at the column's top - with its top where it stood, and not
 *  R. */
async function lastPlaceFailures(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  place: BackPlace,
  scrolled: boolean
): Promise<string[]> {
  const moved = scrolled ? "R scrolled off the screen" : "the focus moved to another row";
  const where = `${place.view} at ${sizeName(size)}, ${moved} after Back`;
  const had = await reachRow(page, seed, size, place, where);
  await pressAway(page, seed, size, place.line);
  await settleAfter(page, async () => {
    await page.goBack();
  });
  let left: Placed | null;
  if (scrolled) {
    await scrollPast(page, size, had);
    const reading = await readRows(page, had);
    expect(sameDrawing(reading.focused, had), `${where}: the scroll moved the focus off R`).toBe(
      true
    );
    left = reading.atTop;
  } else {
    const other = await pressRow(page, size, had, { another: true });
    expect(other, `${where}: no other row stands on the screen to press`).not.toBeNull();
    const reading = await readRows(page, other);
    expect(
      sameDrawing(reading.focused, other),
      `${where}: the press put no focus on ${drawingName(other)}`
    ).toBe(true);
    left = reading.focused;
  }
  expect(left, `${where}: no row stands at the column's top`).not.toBeNull();
  const last = left as Placed;
  await settleAfter(page, async () => {
    await page.goForward();
  });
  await settleAfter(page, async () => {
    await page.goBack();
  });
  const back = await readRows(page, had);
  const named = `${where}, R ${drawingName(had)}, the place left ${drawingName(last)} at ${last.top} px`;
  const failures: string[] = [];
  const failure = landingFailure(back.focused, last, last.top, BACK_PLACE_PX);
  if (failure !== undefined) failures.push(`${named}, after Forward and Back: ${failure}`);
  if (sameDrawing(back.focused, had)) {
    failures.push(`${named}, after Forward and Back: the focus is on R again`);
  }
  if (scrolled && back.drawing !== null && !offScreen(back.drawing, back)) {
    failures.push(
      `${named}, after Forward and Back: R is back on the screen, at ${back.drawing.top} px`
    );
  }
  return failures;
}

// SLOW(>=2s): the views seed, then at 390 px and at 1440 px each of the four views loaded twice, a
// row pressed, a line of the index or a Contents entry pressed, Back, a scroll or a press on
// another row, then Forward and Back.
test("B11 in Spec, Verification, Decisions and Conversation, by touch and with a mouse: after a Back, the reader's scroll that takes R off the screen or press on another row X, then Forward and Back give back the place the reader left last - X, or the row at the column's top - with the focus at its top, and do not pull R back @views", async ({
  browser,
}) => {
  test.setTimeout(1_800_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const view of ["spec", "verification", "decisions", "conversation"] as const) {
        for (const scrolled of [true, false]) {
          failures.push(...(await lastPlaceFailures(page, seed, size, b9Place(view), scrolled)));
        }
      }
    });
  }
  expect(failures, "a second Back did not give back the place the reader left last:").toEqual([]);
});

/** One case of B12: R, a row the case reaches, taken out of the view by another session's or
 *  another person's write while the reader is at the entry. */
interface GoneCase {
  readonly name: string;
  readonly view: BackPlace["view"];
  /** What follows the view's path: the words filter or the state filter the case reads under, or
   *  nothing. */
  readonly search: string;
  /** Where Back lands once R is gone: the row after R in the view's order, the one before it, or,
   *  with no row of the view left, the column's top and the view's opening focus. */
  readonly lands: "after" | "before" | "none";
  /** An explicit range fixture: the recorded top is reachable, or beyond the range's end.
   *  Cases without this field keep their existing recorded-top assertions. */
  readonly range?: "room" | "end";
  /** What the case writes before the view loads. */
  readonly prepare?: () => Promise<void>;
  /** Puts the page where the reader presses R, the view loaded, and answers R's node. */
  readonly reach: (page: Page, size: ViewSize) => Promise<string>;
  /** The line of the sheet or the pane the reader presses. */
  readonly line: (scope: Locator) => Locator;
  /** The write that takes R out of the view. */
  readonly remove: () => Promise<void>;
  /** Takes back what the case wrote where the case did not. */
  readonly undo?: () => Promise<void>;
}

/** Puts the row of `id` 200 px under the view row, as B9 puts its rows, and answers `id`. */
async function underTheRow(page: Page, id: string): Promise<string> {
  await scrollRowToTop(page, id);
  await page.evaluate(() => window.scrollBy(0, -200));
  return id;
}

/** Scrolls the page to its end, and answers `id`. */
async function atTheEnd(page: Page, id: string): Promise<string> {
  await scrollDocumentTo(page, await scrollRoom(page));
  return id;
}

/** Unfolds Decisions' foot by the reader's press and reads its rows in their drawn order. */
async function unfoldedFoot(page: Page, size: ViewSize): Promise<string[]> {
  const foot = page.locator("[data-issue-page] [data-decisions-foot] button");
  await settleAfter(page, async () => {
    if (size.touch) await foot.tap();
    else await foot.click();
  });
  await expect(foot, "the foot's control did not unfold it").toHaveAttribute(
    "aria-expanded",
    "true"
  );
  return rowsOfGroup(page, "agents");
}

/** The node of the one row `rows` wrote. */
function ownNode(rows: OwnRows): string {
  return rows.nodes()[0] ?? "";
}

/** B12's case `gone` in `seed` at `size`: R pressed, the Contents/index line chosen, R taken out
 *  of the view, then Back. Answers what is wrong with where Back left the focus: the row after R,
 *  else the one before it, focused with its top at R's top just before the Contents/index choice
 *  (after the phone sheet settles), or at the range's end for the explicit no-room case, with
 *  the replacement row visible and focused. With no row of the view left, require the column's
 *  top and its opening focus. Never focus the other entry's row. */
async function goneFailures(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  gone: GoneCase
): Promise<string[]> {
  const where = `${gone.view} at ${sizeName(size)}, ${gone.name}`;
  try {
    await gone.prepare?.();
    await openView(page, seed, gone.view, { key: seed.key, search: gone.search });
    if ((await scrollRoom(page)) > 1) await turnWheel(page);
    const drawing = await firstDrawing(page, await gone.reach(page, size));
    expect(drawing, `${where}: the view draws no R`).not.toBeNull();
    const r = drawing as Drawing;
    expect(
      await pressRow(page, size, r),
      `${where}: R draws no words on the screen`
    ).not.toBeNull();
    const reading = await readRows(page, r);
    expect(sameDrawing(reading.focused, r), `${where}: the press put no focus on R`).toBe(true);
    const had = reading.focused as Placed;
    const expected =
      gone.lands === "after" ? reading.after : gone.lands === "before" ? reading.before : null;
    if (gone.lands !== "none") {
      expect(expected, `${where}: the view draws no row ${gone.lands} R`).not.toBeNull();
    }
    let returnTop = Number.NaN;
    const entry = await pressAway(
      page,
      seed,
      size,
      (scope) => gone.line(scope),
      async () => {
        const leaving = (await readRows(page, r)).drawing;
        expect(
          leaving,
          `${where}: the view draws no R before the Contents/index choice`
        ).not.toBeNull();
        returnTop = (leaving as Placed).top;
      }
    );
    expect(
      sameDrawing(entry, expected),
      `${where}: the other entry's row is the row Back must focus, so the case cannot tell them apart`
    ).toBe(false);
    if (gone.lands === "before" && gone.range !== "end" && expected !== null) {
      // R is the view's last row, so the page ends under it: the row before it reaches R's top once
      // R is gone only where it is no shorter than R, as R stands at the entry.
      const previous = (await readRows(page, expected)).drawing;
      const leaving = (await readRows(page, r)).drawing;
      const before = Math.round((previous?.bottom ?? 0) - (previous?.top ?? 0));
      const own = Math.round((leaving?.bottom ?? 0) - (leaving?.top ?? 0));
      expect(
        before + BACK_PLACE_PX,
        `${where}: the row before R, ${before} px tall, is shorter than R, ${own} px, so the page holds no room to put it at R's top`
      ).toBeGreaterThanOrEqual(own);
    }
    await settleAfter(page, async () => {
      await gone.remove();
      await expect
        .poll(() => drawnCount(page, [had.id]), {
          message: `${where}: the page still draws R after it was taken out`,
          timeout: SEED_ROWS_MS,
        })
        .toBe(0);
    });
    if (gone.range !== undefined && expected !== null) {
      const replacement = (await readRows(page, expected)).drawing;
      expect(replacement, `${where}: the replacement row is gone before Back`).not.toBeNull();
      const wanted = (replacement?.docTop ?? Number.NaN) - returnTop;
      const end = Math.max(0, await scrollRoom(page));
      if (gone.range === "end") {
        expect(
          wanted - end,
          `${where}: the replacement needs scroll ${wanted} px for R's ${returnTop} px top before the Contents/index choice, but the range ends at ${end} px`
        ).toBeGreaterThan(BACK_PLACE_PX);
      } else {
        expect(
          wanted >= 0 && wanted <= end,
          `${where}: the replacement needs scroll ${wanted} px for R's ${returnTop} px top before the Contents/index choice, outside the range 0 to ${end} px`
        ).toBe(true);
      }
    }
    await settleAfter(page, async () => {
      await page.goBack();
    });
    const named = `${where}, R ${drawingName(had)} at ${returnTop} px before the Contents/index choice, after Back`;
    if (expected !== null) {
      const back = await readRows(page, expected);
      if (gone.range === "end") {
        const failures: string[] = [];
        const end = Math.max(0, await scrollRoom(page));
        if (Math.abs(back.scroll - end) > 1) {
          failures.push(`${named}: the scroll is ${back.scroll} px, not at its end of ${end} px`);
        }
        if (back.drawing === null || offScreen(back.drawing, back)) {
          failures.push(`${named}: the preceding row ${drawingName(expected)} is off the screen`);
        }
        if (!sameDrawing(back.focused, expected)) {
          failures.push(
            `${named}: the focus is on ${drawingName(back.focused)}, not on the preceding row ${drawingName(expected)}`
          );
        }
        if (sameDrawing(back.focused, entry)) {
          failures.push(`${named}: the focus is on the other entry's row, ${drawingName(entry)}`);
        }
        return failures;
      }
      const failure = landingFailure(back.focused, expected, returnTop, BACK_PLACE_PX);
      const other = sameDrawing(back.focused, entry) ? ", the other entry's row" : "";
      return failure === undefined ? [] : [`${named}: ${failure}${other}`];
    }
    const back = await focusAtRest(page);
    const { focused } = await readRows(page, null);
    await openView(page, seed, gone.view, { key: seed.key, search: gone.search });
    const opening = await focusAtRest(page);
    const failures: string[] = [];
    if (back.scroll > 1) {
      failures.push(
        `${named} with no row of the view left: the page stands ${back.scroll} px down`
      );
    }
    if (back.at !== opening.at) {
      failures.push(
        `${named} with no row of the view left: the focus is on ${back.at}, not on ${opening.at}, where a load of the address puts it`
      );
    }
    if (sameDrawing(focused, entry)) {
      failures.push(`${named}: the focus is on the other entry's row, ${drawingName(entry)}`);
    }
    return failures;
  } finally {
    await gone.undo?.();
  }
}

/** A word no row of the seed holds, for the words filter of one case. */
function ownWord(): string {
  return `back${crypto.randomUUID().slice(0, 8)}`;
}

/** B12's cases in Spec on the seed: R a statement another session wrote and deletes - among the
 *  statements, the last of them, and the one the words filter leaves. R's words are short, so R
 *  stands no taller than the statement before it, which takes R's top where R was last. */
function specGone(seed: ViewsSeed): readonly GoneCase[] {
  const statement = (at: BlockPlace, word: string) =>
    ownRows(() => writeStatements(seed, at, [`Statement ${word} holds.`]));
  const next = statement({ before: `block:${requirementBlockId(11)}` }, ownWord());
  const last = statement({ after: `block:${requirementBlockId(44)}` }, ownWord());
  const word = ownWord();
  const alone = statement({ before: `block:${requirementBlockId(11)}` }, word);
  const line = (scope: Locator) => indexEntry(scope, seed.statements[5] ?? "");
  return [
    {
      lands: "after",
      line,
      name: "R, a statement, deleted by another session",
      prepare: next.prepare,
      reach: (page) => underTheRow(page, ownNode(next)),
      remove: next.takeBack,
      search: "",
      undo: next.takeBack,
      view: "spec",
    },
    {
      lands: "before",
      line,
      name: "R, the last statement, deleted by another session",
      prepare: last.prepare,
      reach: (page) => atTheEnd(page, ownNode(last)),
      remove: last.takeBack,
      search: "",
      undo: last.takeBack,
      view: "spec",
    },
    {
      lands: "none",
      line: (scope) => indexEntry(scope, ownNode(alone)),
      name: "R, the one statement the words filter leaves, deleted by another session",
      prepare: alone.prepare,
      reach: async () => ownNode(alone),
      remove: alone.takeBack,
      search: `?q=${word}`,
      undo: alone.takeBack,
      view: "spec",
    },
  ];
}

/** B12's cases in Verification on the seed: R a check another session wrote, deleted, or put out
 *  of the No result filter by a pass another session records - among the covered statement's
 *  checks, the last check the filter leaves, and the one the words filter leaves. */
function verificationGone(seed: ViewsSeed): readonly GoneCase[] {
  const check = (at: BlockPlace, serves: number | null, words: string) =>
    ownRows(() => writeChecks(seed, at, [{ serves, words }]));
  const short = () => `Check ${ownWord()} of another session holds its state.`;
  const noResult = "?state=no-result";
  const end = { after: "end" } as const;
  // Where R is the last check the filter leaves, another session's check stands before it, which
  // the filter leaves too: R's facts stay drawn once the reader's press opened them, so the check
  // before it holds words enough to stand taller than R, and so to take R's top once R is gone.
  const lastOfTwo = () => {
    const filler = Array.from({ length: 300 }, (_unused, at) => `word${at}`).join(" ");
    const before = check(end, null, `${short()} ${filler}`);
    const rows = check(end, null, short());
    return {
      prepare: async () => {
        await before.prepare();
        await rows.prepare();
      },
      rows,
      undo: async () => {
        await rows.takeBack();
        await before.takeBack();
      },
    };
  };
  const deletedNext = check({ before: `block:${checkBlockId(26)}` }, 1, short());
  const deletedLast = lastOfTwo();
  const deletedWord = ownWord();
  const deletedAlone = check(
    { before: `block:${checkBlockId(146)}` },
    2,
    `Check ${deletedWord} of another session holds its state.`
  );
  const passedNext = check({ before: `block:${checkBlockId(21)}` }, 1, short());
  const passedLast = lastOfTwo();
  const passedWord = ownWord();
  const passedAlone = check(
    { before: `block:${checkBlockId(146)}` },
    2,
    `Check ${passedWord} of another session holds its state.`
  );
  const first = (scope: Locator) => scope.locator("[data-index-entry]").first();
  const last = (scope: Locator) => scope.locator("[data-index-entry]").last();
  const deleted = (rows: OwnRows) => ({
    prepare: rows.prepare,
    remove: rows.takeBack,
    undo: rows.takeBack,
    view: "verification" as const,
  });
  const passed = (rows: OwnRows) => ({
    prepare: rows.prepare,
    remove: () => recordPass(seed, ownNode(rows)),
    undo: rows.takeBack,
    view: "verification" as const,
  });
  return [
    {
      ...deleted(deletedNext),
      lands: "after",
      line: last,
      name: "R, a check, deleted by another session",
      reach: (page) => underTheRow(page, ownNode(deletedNext)),
      search: "",
    },
    {
      lands: "before",
      line: first,
      name: "R, the last check the No result filter leaves, deleted by another session",
      prepare: deletedLast.prepare,
      reach: (page) => atTheEnd(page, ownNode(deletedLast.rows)),
      remove: deletedLast.rows.takeBack,
      search: noResult,
      undo: deletedLast.undo,
      view: "verification",
    },
    {
      ...deleted(deletedAlone),
      lands: "none",
      line: first,
      name: "R, the one check the words filter leaves, deleted by another session",
      reach: async () => ownNode(deletedAlone),
      search: `?q=${deletedWord}`,
    },
    {
      ...passed(passedNext),
      lands: "after",
      line: last,
      name: "R, a check, put out of the No result filter by another session's pass",
      reach: (page) => underTheRow(page, ownNode(passedNext)),
      search: noResult,
    },
    {
      lands: "before",
      line: first,
      name: "R, the last check the No result filter leaves, put out of it by another session's pass",
      prepare: passedLast.prepare,
      reach: (page) => atTheEnd(page, ownNode(passedLast.rows)),
      remove: () => recordPass(seed, ownNode(passedLast.rows)),
      search: noResult,
      undo: passedLast.undo,
      view: "verification",
    },
    {
      ...passed(passedAlone),
      lands: "none",
      line: first,
      name: "R, the one check the No result and words filters leave, put out by another session's pass",
      reach: async () => ownNode(passedAlone),
      search: `${noResult}&q=${passedWord}`,
    },
  ];
}

/** B12's cases in Decisions on the copy of the seed's parent: R a decision another session wrote,
 *  deleted - the first that waits for review, a tall final decision the unfolded foot draws with
 *  no room for its short predecessor at R's top, a short final decision with that room, and the
 *  one the words filter leaves - and R an open question another person answers under the open
 *  questions' filter. Each size writes its own range fixtures and answers its own asks. */
async function decisionsGone(copy: ViewsSeed, size: ViewSize): Promise<readonly GoneCase[]> {
  const decision = (word: string) =>
    ownRows(() => writeDecisions(copy, [`Decision ${word} of another session`], 20));
  const next = decision(ownWord());
  const word = ownWord();
  const alone = decision(word);
  const roomWord = ownWord();
  const endWord = ownWord();
  const filler = Array.from({ length: 300 }, (_unused, at) => `word${at}`).join(" ");
  // Untied decisions go to the foot, newest first, so each range fixture writes its R first and
  // what precedes R after it. The room fixture's short R goes before its two long supports, either
  // of which can be the tall predecessor; the no-room fixture's tall R goes before its one short
  // predecessor. Each case asserts its foot's membership and R's final place without relying on
  // the order of decisions written at the same time.
  const roomLast = ownRows(() => writeDecisions(copy, [`Decision ${roomWord} last`], null));
  const room = ownRows(() =>
    writeDecisions(
      copy,
      [`Decision ${roomWord} first ${filler}`, `Decision ${roomWord} preceding ${filler}`],
      null
    )
  );
  // The press focuses the tall R, and the page places a focused row whose top stands above the
  // band under it (`NodeRow.tsx`'s `useRowOnScreen`), so R's recorded top is the band's, however
  // tall R is. The words filter leaves the foot's two decisions alone, and a page that short
  // stands at the column's minimum height, a screen high (`IssueOutlinePage.tsx`), whose spare
  // scroll lets the predecessor reach R's top at 1440 px (102 px wanted, 128 px of range, with R
  // of 300 words and of 2,400). A long decision tied to a statement, which the filter also leaves
  // and the view draws above the foot, keeps the page longer than that minimum once R is gone.
  // The reader leaves by the review part's line, which lands on that long decision: the agents'
  // line lands on the foot's first row, R's predecessor, the very row Back must focus.
  const endLast = ownRows(() => writeDecisions(copy, [`Decision ${endWord} last ${filler}`], null));
  const endBefore = ownRows(() => writeDecisions(copy, [`Decision ${endWord} preceding`], null));
  const endFiller = Array.from({ length: 2400 }, (_unused, at) => `word${at}`).join(" ");
  const endAbove = ownRows(() =>
    writeDecisions(copy, [`Decision ${endWord} above the foot ${endFiller}`], 20)
  );
  const [among, only] = size.touch ? [90, 100] : [91, 101];
  const question = (part: number) => `Which way does part ${part} of the views go?`;
  const answered = await questionNode(copy, question(among));
  const unique = await questionNode(copy, question(only));
  const yours = (scope: Locator) => indexEntry(scope, "yours");
  const open = (scope: Locator) => indexEntry(scope, "open_questions");
  const openOnly = "?state=open_questions";
  let openLast = "";
  return [
    {
      lands: "after",
      line: yours,
      name: "R, a decision waiting for review, deleted by another session",
      prepare: next.prepare,
      reach: (page) => underTheRow(page, ownNode(next)),
      remove: next.takeBack,
      search: "",
      undo: next.takeBack,
      view: "decisions",
    },
    {
      lands: "before",
      line: (scope) => indexEntry(scope, "review"),
      name: "R, a tall final decision the unfolded foot draws, deleted with no room for its short predecessor at R's top",
      prepare: async () => {
        await endLast.prepare();
        await endBefore.prepare();
        await endAbove.prepare();
      },
      range: "end",
      reach: async (page, at) => {
        const rows = await unfoldedFoot(page, at);
        expect(
          [...rows].sort(),
          "the no-room fixture's foot does not hold exactly its two decisions"
        ).toEqual([...endLast.nodes(), ...endBefore.nodes()].sort());
        expect(rows.at(-1), "the no-room fixture's tall R is not the final row").toBe(
          ownNode(endLast)
        );
        return atTheEnd(page, ownNode(endLast));
      },
      remove: endLast.takeBack,
      search: `?q=${endWord}`,
      undo: async () => {
        try {
          await endAbove.takeBack();
        } finally {
          try {
            await endBefore.takeBack();
          } finally {
            await endLast.takeBack();
          }
        }
      },
      view: "decisions",
    },
    {
      lands: "before",
      line: (scope) => indexEntry(scope, "agents"),
      name: "R, a short final decision the unfolded foot draws, deleted with room for its predecessor at R's top",
      prepare: async () => {
        await roomLast.prepare();
        await room.prepare();
      },
      range: "room",
      reach: async (page, at) => {
        const rows = await unfoldedFoot(page, at);
        expect(
          [...rows].sort(),
          "the room fixture's foot does not hold exactly its three decisions"
        ).toEqual([...room.nodes(), ...roomLast.nodes()].sort());
        expect(rows.at(-1), "the room fixture's short R is not the final row").toBe(
          ownNode(roomLast)
        );
        return atTheEnd(page, ownNode(roomLast));
      },
      remove: roomLast.takeBack,
      search: `?q=${roomWord}`,
      undo: async () => {
        try {
          await room.takeBack();
        } finally {
          await roomLast.takeBack();
        }
      },
      view: "decisions",
    },
    {
      lands: "none",
      line: (scope) => indexEntry(scope, "review"),
      name: "R, the one decision the words filter leaves, deleted by another session",
      prepare: alone.prepare,
      reach: async () => ownNode(alone),
      remove: alone.takeBack,
      search: `?q=${word}`,
      undo: alone.takeBack,
      view: "decisions",
    },
    {
      lands: "after",
      line: open,
      name: "R, an open question, answered by another person under the open questions' filter",
      reach: (page) => underTheRow(page, answered),
      remove: () => answerAsOther(copy, answered),
      search: openOnly,
      view: "decisions",
    },
    {
      lands: "before",
      line: open,
      name: "R, the last open question, answered by another person under the open questions' filter",
      reach: async (page) => {
        openLast = (await rowsOfGroup(page, "open_questions")).at(-1) ?? "";
        return atTheEnd(page, openLast);
      },
      remove: () => answerAsOther(copy, openLast),
      search: openOnly,
      view: "decisions",
    },
    {
      lands: "none",
      line: open,
      name: "R, the one open question the words filter leaves, answered by another person",
      reach: async () => unique,
      remove: () => answerAsOther(copy, unique),
      search: `${openOnly}&q=${encodeURIComponent(`part ${only} of`)}`,
      view: "decisions",
    },
  ];
}

/** The words each of the reader's plain threads holds ("Thread 4 of the reader opens here."), by
 *  which the words filter leaves those threads and the other person's note that holds them too. */
const READERS_THREADS = "of the reader opens here";

/** B12's cases in Conversation on the copy of the seed's parent: R a statement another session
 *  wrote and deletes; R the other person's note, the last row the words filter leaves, which they
 *  delete; and R the other person's reply under the entry's thread, the one row the words filter
 *  leaves, which they delete. A deleted comment keeps its row as its deleted line, which holds
 *  none of its words, so it is out of a view the words filter narrows. The note is one short
 *  line, as the reader's thread before it is, which takes R's top once R is gone. */
function conversationGone(copy: ViewsSeed): readonly GoneCase[] {
  const statement = ownRows(() =>
    writeStatements(copy, { before: `block:${requirementBlockId(11)}` }, [
      `Statement ${ownWord()} of another session stands on a row of its own.`,
    ])
  );
  const note = ownRows(() => commentAsOther(copy, [`${ownWord()} ${READERS_THREADS}.`]));
  const word = ownWord();
  const reply = ownRows(() =>
    commentAsOther(copy, [`The other person's reply ${word}.`], copy.comments.nested)
  );
  const line = (scope: Locator) => contentsEntry(scope, copy.comments.nested);
  return [
    {
      lands: "after",
      line,
      name: "R, a statement, deleted by another session",
      prepare: statement.prepare,
      reach: (page) => underTheRow(page, ownNode(statement)),
      remove: statement.takeBack,
      search: "",
      undo: statement.takeBack,
      view: "conversation",
    },
    {
      lands: "before",
      line,
      name: "R, the last row the words filter leaves, deleted by another person",
      prepare: note.prepare,
      reach: (page) => atTheEnd(page, ownNode(note)),
      remove: note.takeBack,
      search: `?q=${encodeURIComponent(READERS_THREADS)}`,
      undo: note.takeBack,
      view: "conversation",
    },
    {
      lands: "none",
      line,
      name: "R, the one reply the words filter leaves, deleted by another person",
      prepare: reply.prepare,
      reach: (page) => underTheRow(page, ownNode(reply)),
      remove: reply.takeBack,
      search: `?q=${word}`,
      undo: reply.takeBack,
      view: "conversation",
    },
  ];
}

// SLOW(>=2s): the views seed, then at 390 px and at 1440 px Spec loaded three times and
// Verification six, each after another session's write through the API, a row pressed, a line of
// the index pressed, the row deleted or a result recorded through the API and waited on until the
// page drew it, Back, and where no row is left a load of the address.
test("B12 in Spec and Verification, R deleted by another session, or in Verification put out of the state filter by another session's result, while the reader is at the entry: Back focuses the next row at R's top, else the row before it, else the column's top and the view's opening focus, and never the other entry's row @views", async ({
  browser,
}) => {
  test.setTimeout(1_800_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const gone of [...specGone(seed), ...verificationGone(seed)]) {
        failures.push(...(await goneFailures(page, seed, size, gone)));
      }
    });
  }
  expect(failures, "Back did not land where R stood once R was gone:").toEqual([]);
});

// SLOW(>=2s): a copy of the seed's parent written, then at 390 px and at 1440 px Decisions loaded
// seven times and Conversation three, a row pressed, a line of the index or a Contents entry
// pressed, the row deleted or the question answered through the API and waited on until the page
// drew it, Back, and where no row is left a load of the address.
test("B12 in Decisions and Conversation, R deleted by another session or another person, or in Decisions put out of the state filter by another person's answer, while the reader is at the entry: Back focuses the next row at R's top, else the row before it, else the column's top and the view's opening focus, and never the other entry's row @views", async ({
  browser,
}) => {
  test.setTimeout(2_400_000);
  const seed = seeded();
  const copy = await writeViewsCopy("B12: the views copy another session writes on");
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      for (const gone of [...(await decisionsGone(copy, size)), ...conversationGone(copy)]) {
        failures.push(...(await goneFailures(page, copy, size, gone)));
      }
    });
  }
  expect(failures, "Back did not land where R stood once R was gone:").toEqual([]);
});

// SLOW(>=2s): the views seed, then at 390 px each of the four views loaded, a row pressed, a line
// of the index or a Contents entry tapped in the sheet, the sheet opened again, and Back.
test("B13 by touch, the Outline sheet opened again at the entry: its opening writes no history entry, and Back closes it before R has the focus at its top, with no row focused behind the open sheet @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const failures: string[] = [];
  await withViews(browser, seed, PHONE, async (page) => {
    for (const view of ["spec", "verification", "decisions", "conversation"] as const) {
      const place = b9Place(view);
      const where = `${view} at ${sizeName(PHONE)}, the sheet open at Back`;
      const had = await reachRow(page, seed, PHONE, place, where);
      await pressAway(page, seed, PHONE, place.line);
      const entries = await settledValue("how many entries the history holds", () =>
        historyLength(page)
      );
      await openSheet(page)();
      const opened = await settledValue("how many entries the history holds", () =>
        historyLength(page)
      );
      const behindTheSheet = await watchFocusBehindSheet(page);
      await settleAfter(page, async () => {
        await page.goBack();
      });
      const sheet = await settledValue("whether the Outline sheet stands open", () =>
        outlineSheet(page).isVisible()
      );
      const back = await readRows(page, had);
      const behind = await behindTheSheet();
      const named = `${where}, R ${drawingName(had)} at ${had.top} px`;
      if (opened !== entries) {
        failures.push(`${named}: opening the sheet at the entry wrote ${opened - entries} entries`);
      }
      if (sheet) failures.push(`${named}: Back left the Outline sheet open`);
      if (behind.length > 0) {
        failures.push(`${named}: Back focused ${behind.join(", ")} behind the open sheet`);
      }
      const failure = landingFailure(back.focused, had, had.top, BACK_PLACE_PX);
      if (failure !== undefined) failures.push(`${named}, after Back: ${failure}`);
    }
  });
  expect(failures, "Back with the Outline sheet open did not close it and land R:").toEqual([]);
});

// SLOW(>=2s): the views seed, then Decisions loaded at 390 px, scrolled to its middle, the Outline
// sheet tapped open and the "yours" index line tapped, and the browser's Back and Forward.
test("B4 by touch, the \"yours\" index line tapped in Decisions' Outline sheet writes one history entry at #part-yours: Back keeps the reader on Decisions before it, Forward brings the part back to the column's top @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    await expectIndexPressWritesOneEntry(
      page,
      seed,
      "decisions",
      "yours",
      (url) => namesGroup(url, seed, "decisions", "yours", "#part-yours"),
      (when) => expectGroupAtTheTop(page, "decisions", "yours", when)
    );
  });
});

// SLOW(>=2s): the views seed, then Verification loaded at 390 px, scrolled to its middle, the
// Outline sheet tapped open and the "Serve no statement" index line tapped, and the browser's Back
// and Forward.
test("B5 by touch, the \"Serve no statement\" index line tapped in Verification's Outline sheet writes one history entry at #no-statement: Back keeps the reader on Verification before it, Forward brings the group back to the column's top @views", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seed = seeded();
  await withViews(browser, seed, PHONE, async (page) => {
    await expectIndexPressWritesOneEntry(
      page,
      seed,
      "verification",
      NO_STATEMENT_GROUP,
      (url) => namesGroup(url, seed, "verification", NO_STATEMENT_GROUP, "#no-statement"),
      (when) => expectGroupAtTheTop(page, "verification", NO_STATEMENT_GROUP, when)
    );
  });
});

// Row A28 (design part 5's table "The view row's counts, state by state", root R2 version 194):
// each view control draws its name and its count and nothing more, so each is as wide as its
// name and count and the gaps between them are equal; the row draws as the table says, one
// `test` a line, each read in every frame from the frame after the row's typeface has arrived.
// The recorder (`recordViewRow`, `e2e/issue-page-views.ts`) notes each control's box and words,
// the band's height and the view's rows at every animation frame from the load, and the rows
// assert on that record. A row that holds the page's reads out holds them with a route (`holdReads`)
// rather than racing them, and one that needs a read to fail refuses its route as F5 and F6 do.
// They fail at the base, where `SIGNAL_ROOM` keeps each filter control wider than its words, the
// controls draw their added words and the row draws its controls from the first paint.

/** A28's sizes: 768×1024 and 1024×768 by touch, 1440×900 and 3840×2160 with a mouse. */
const A28_SIZES: readonly ViewSize[] = [
  { height: 1024, touch: true, width: 768 },
  { height: 768, touch: true, width: 1024 },
  { height: 900, touch: false, width: 1440 },
  { height: 2160, touch: false, width: 3840 },
];

/** The filters, whose controls draw a count once the tree's reads have answered. */
const COUNTED_VIEWS: readonly string[] = [
  PRESET_NAMES.spec,
  PRESET_NAMES.verification,
  PRESET_NAMES.plan,
  PRESET_NAMES.decisions,
];

/** The reads the tree's rows come from, one of which held keeps the rest of the page waiting,
 *  and the read behind Threads' count. */
function treeReads(key: string): string {
  return `**/api/v1/issues/${key}/comments*`;
}
const WAITING_READ = "**/api/v1/me/replies*";

/** The words of the view controls in a frame, for a failure. */
function controlWords(frame: RowFrame | undefined): string {
  return JSON.stringify(frame?.controls.map((control) => control.words.join(" ")) ?? []);
}

/** The count the control named `name` draws in the newest frame, undefined where it draws none
 *  or the row draws no such control. */
async function countOf(page: Page, name: string): Promise<string | undefined> {
  const frame = await lastRowFrame(page);
  const control =
    frame === undefined ? undefined : viewControlsOf(frame).find((one) => one.words[0] === name);
  return control === undefined ? undefined : readViewControl(control).count;
}

// SLOW(>=2s): the views seed, then at four sizes five loads of a view with the comments read held,
// the row read frame by frame while the read is out, and the read let go.
test("A28 a cold load of Conversation or a filter, its reads still out, draws the row's line at its height with no control @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of A28_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      for (const view of VIEWS) {
        const where = `${view} at ${sizeName(size)}`;
        const release = await holdReads(page, [treeReads(seed.key)]);
        const traffic = watchApiRequests(page);
        try {
          await gotoIssue(page, presetPath(seed.key, view), SEED_ROWS_MS);
          await expect
            .poll(() => rowStood(page), {
              message: `${where}: the row's line never stood, with the typeface arrived, while the comments read was held`,
            })
            .toBe(true);
          await markViewRow(page, "released");
        } finally {
          release();
        }
        await expectLoadSettled(traffic);
        // The record is read once the page has drawn its rows, as `openView` waits for them: the
        // outline draws them in chunks after the reads (`useRowChunks.ts`), each chunk a frame the
        // recorder keeps, so a record read while they still came never stood still for two reads
        // a poll apart (Jobs e2e-rows-c4qh6 at `b5bb2770` and e2e-rows-jvhgd at `beb4d3f7`).
        await expect(
          viewRow(page).locator("a, button").first(),
          `${where}: the view row drew no control once the reads answered`
        ).toBeVisible({ timeout: SEED_ROWS_MS });
        await expectRowsDrawn(page, SEED_ROWS_MS);
        const record = await viewRowRecord(page);
        const frames = framesAfterTypeface(record);
        const released = record.marks.find((mark) => mark.label === "released")?.at ?? 0;
        const held = frames.filter((frame) => frame.at <= released);
        const final = frames.at(-1);
        if (held.every((frame) => frame.height === null)) {
          failures.push(`${where}: the row's line stood in no frame while the reads were out`);
        }
        const holding = held.find((frame) => frame.controls.length > 0);
        if (holding !== undefined) {
          failures.push(
            `${where}: the row held ${controlWords(holding)} in frame ${holding.at} while the reads were out`
          );
        }
        if (final === undefined || final.controls.length === 0) {
          failures.push(`${where}: the row drew no control once the reads answered`);
        }
        const wrong = held.find(
          (frame) => frame.height !== null && Math.abs(frame.height - (final?.height ?? 0)) > 1
        );
        if (wrong !== undefined) {
          failures.push(
            `${where}: the row's line was ${wrong.height} px tall with no control and ${final?.height} px with its controls`
          );
        }
      }
    });
  }
  expect(
    failures,
    `a view row that holds a control while its reads are out, or changes its height when they answer:\n${failures.join("\n")}`
  ).toEqual([]);
});

// SLOW(>=2s): the views seed, then at four sizes five cold loads of a view, the row read frame by
// frame from the typeface on.
test("A28 once the reads of Conversation or a filter answer, every control draws in one frame with its count, in the frame of the view's first rows, and no left edge moves after @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of A28_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      for (const view of VIEWS) {
        const where = `${view} at ${sizeName(size)}`;
        await openView(page, seed, view);
        const record = await viewRowRecord(page);
        const frames = framesAfterTypeface(record);
        failures.push(...boxFailures(frames, where));
        const first = firstDrawn(record.frames);
        const rows = record.frames.find((frame) => frame.rows > 0);
        const typeface = record.frames.find((frame) => frame.fonts);
        if (first === undefined || rows === undefined || typeface === undefined) {
          failures.push(
            `${where}: the row drew no control, or the view drew no rows, or the typeface never arrived (${controlWords(first)}, rows ${rows?.at}, typeface ${typeface?.at})`
          );
          continue;
        }
        if (first.at < rows.at) {
          failures.push(
            `${where}: the row drew ${controlWords(first)} in frame ${first.at}, before the view's first rows in frame ${rows.at}`
          );
        } else if (first.at < typeface.at) {
          failures.push(
            `${where}: the row drew its controls in frame ${first.at}, before the typeface arrived in frame ${typeface.at}`
          );
        } else if (typeface.at < rows.at && first.at !== rows.at) {
          failures.push(
            `${where}: the row drew its controls in frame ${first.at}, the view's first rows in frame ${rows.at}, the typeface having arrived in frame ${typeface.at}`
          );
        }
        const drawn = firstDrawn(frames);
        if (drawn === undefined) continue;
        const unnamed = viewControlsOf(drawn).filter(
          (control) =>
            COUNTED_VIEWS.includes(control.words[0] ?? "") &&
            readViewControl(control).count === undefined
        );
        if (unnamed.length > 0) {
          failures.push(
            `${where}: in frame ${drawn.at}, the controls ${JSON.stringify(unnamed.map((control) => control.words[0]))} draw no count: ${controlWords(drawn)}`
          );
        }
        // Threads' count, whose read the view's rows do not wait for, may come after that frame:
        // it is the last view control, so it moves no other control's left edge.
        failures.push(...stillFailures(frames, drawn, where, [PRESET_NAMES.threads]));
      }
    });
  }
  expect(
    failures,
    `a view row that draws its controls other than in one frame with their counts, in the frame of the view's first rows, or moves after:\n${failures.join("\n")}`
  ).toEqual([]);
});

// SLOW(>=2s): the views seed, then at four sizes two cold loads of a view with the tree's reads and
// the waiting read held, the row read frame by frame while they are out, and the reads let go.
test("A28 a cold load of Dashboard or Threads draws the controls with their names alone at the first paint @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of A28_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      for (const preset of ["dashboard", "threads"] as const) {
        const where = `${preset} at ${sizeName(size)}`;
        const release = await holdReads(page, [treeReads(seed.key), WAITING_READ]);
        const traffic = watchApiRequests(page);
        try {
          await gotoIssue(page, presetPath(seed.key, preset), SEED_ROWS_MS);
          await expect
            .poll(() => rowStood(page), {
              message: `${where}: the row's line never stood, with the typeface arrived, while the reads were held`,
            })
            .toBe(true);
          await markViewRow(page, "released");
        } finally {
          release();
        }
        await expectLoadSettled(traffic);
        const record = await viewRowRecord(page);
        const paint = record.frames.find((frame) => frame.height !== null);
        if (paint === undefined || viewControlsOf(paint).length === 0) {
          failures.push(
            `${where}: the row drew no control in the frame of its first paint (frame ${paint?.at}: ${controlWords(paint)})`
          );
        }
        const released = record.marks.find((mark) => mark.label === "released")?.at ?? 0;
        const held = framesAfterTypeface(record).filter((frame) => frame.at <= released);
        for (const frame of [...(paint === undefined ? [] : [paint]), ...held]) {
          const counted = viewControlsOf(frame).filter((control) => control.words.length !== 1);
          if (counted.length > 0) {
            failures.push(
              `${where}: in frame ${frame.at} the controls ${JSON.stringify(counted.map((control) => control.words.join(" ")))} draw more than their names while the reads are out`
            );
            break;
          }
        }
        failures.push(...boxFailures(held, where));
      }
    });
  }
  expect(
    failures,
    `controls of Dashboard or Threads that draw other than their names alone at the first paint, each as wide as its name:\n${failures.join("\n")}`
  ).toEqual([]);
});

// SLOW(>=2s): the views seed, then at four sizes two cold loads of a view with the reads held until
// the names alone have stood, then let go, the row read frame by frame; Threads' header is read.
// The rows share one seed and one reader, and every row that draws the outline with the reader's
// newest reply on the screen reads that thread (`outline-thread-read.tsx`), so which rows ran
// before this one, in which worker, decides whether a reply waits for the reader. The row leaves
// the reader one before each load (`keepNewReply`, as A16 does), so Threads' count is the same
// in any order the rows run in.
test("A28 the names alone under Dashboard or Threads get every count in one frame, each control after the first that gains one moves once and none moves after @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of A28_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      for (const preset of ["dashboard", "threads"] as const) {
        const where = `${preset} at ${sizeName(size)}`;
        await keepNewReply(seed);
        const release = await holdReads(page, [treeReads(seed.key), WAITING_READ]);
        const traffic = watchApiRequests(page);
        try {
          await gotoIssue(page, presetPath(seed.key, preset), SEED_ROWS_MS);
          await expect
            .poll(() => rowStood(page), {
              message: `${where}: the row's line never stood, with the typeface arrived, while the reads were held`,
            })
            .toBe(true);
          await markViewRow(page, "released");
        } finally {
          release();
        }
        await expectLoadSettled(traffic);
        const record = await viewRowRecord(page);
        failures.push(...boxFailures(framesAfterTypeface(record), where));
        const frames = framesFromMark(record, "released");
        const [before] = frames;
        const last = frames.at(-1);
        if (before === undefined || last === undefined) {
          failures.push(`${where}: no frame was recorded after the reads were let go`);
          continue;
        }
        const named = viewControlsOf(before).filter((control) => control.words.length !== 1);
        if (named.length > 0) {
          failures.push(
            `${where}: the controls ${JSON.stringify(named.map((control) => control.words.join(" ")))} draw more than their names before the reads answer`
          );
        }
        // Dashboard draws no count of its own, so below 1280 px, where its one control is its
        // name, no count comes.
        const counts = viewControlsOf(last).filter(
          (control) => readViewControl(control).count !== undefined
        );
        if (counts.length > 0) {
          const changes = wordChanges(frames);
          if (changes.length !== 1) {
            failures.push(
              `${where}: the counts came in ${changes.length} frames (${changes.map((frame) => frame.at).join(", ")}), not one: ${controlWords(last)}`
            );
          }
          const [coming] = changes;
          if (coming !== undefined && controlWords(coming) !== controlWords(last)) {
            failures.push(
              `${where}: the counts came in frame ${coming.at} as ${controlWords(coming)}, and stand as ${controlWords(last)}`
            );
          }
          failures.push(...moveFailures(frames, where));
          failures.push(...stillFailures(frames, coming ?? before, where));
        }
        if (preset === "threads") {
          const control = viewControlsOf(last).find((one) => one.words[0] === PRESET_NAMES.threads);
          const count = control === undefined ? undefined : readViewControl(control).count;
          const headers = await threadsHeaderCounts(page);
          if (count === undefined) {
            failures.push(
              `${where}: the Threads control draws no count, where its header counts ${JSON.stringify(headers)} with new replies to you`
            );
          } else if (headers.length !== 1) {
            failures.push(
              `${where}: Threads' view draws ${headers.length} header lines "N with new replies to you", not one, beside a control that counts ${count}`
            );
          } else if (headers[0] !== Number(count.replace(/,/g, ""))) {
            failures.push(
              `${where}: Threads' header counts ${headers[0]} with new replies to you, and its control counts ${count}`
            );
          }
        }
      }
    });
  }
  expect(
    failures,
    `a view row whose counts do not come in one frame under Dashboard or Threads, or move a control more than once, or a Threads header that differs from its control:\n${failures.join("\n")}`
  ).toEqual([]);
});

// SLOW(>=2s): the views seed, then at four sizes a load of Verification with its coverage read
// refused, the row read frame by frame, and the failed read's line looked for.
test("A28 with one read failing and the others answering, every control draws in the same frame, the failed read's controls with their names alone, and its line stands @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of A28_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      const where = `verification, its coverage read refused, at ${sizeName(size)}`;
      await refuseRead(page, seed.key, "coverage");
      await openView(page, seed, "verification");
      await expect(
        retryOf(page, "coverage"),
        `${where}: Verification draws no line for its refused coverage read`
      ).toBeVisible();
      const record = await viewRowRecord(page);
      const frames = framesAfterTypeface(record);
      failures.push(...boxFailures(frames, where));
      const drawn = firstDrawn(frames);
      const last = frames.at(-1);
      if (drawn === undefined || last === undefined) {
        failures.push(`${where}: the row drew no control`);
        return;
      }
      const verification = viewControlsOf(last).find(
        (control) => control.words[0] === PRESET_NAMES.verification
      );
      if (verification === undefined || readViewControl(verification).count !== undefined) {
        failures.push(
          `${where}: the Verification control draws ${JSON.stringify(verification?.words.join(" "))}, not its name alone, beside the failed read's line`
        );
      }
      // Every control draws in one frame: the controls of the frame the row drew in are the
      // controls it keeps, each where it stood, and none gains a count after it but Threads'.
      failures.push(...stillFailures(frames, drawn, where, [PRESET_NAMES.threads]));
    });
  }
  expect(
    failures,
    `a view row that draws its controls in more than one frame with a failed read, or draws a count the failed read gives:\n${failures.join("\n")}`
  ).toEqual([]);
});

/** A small issue of the reader's own with nine statements, for the row that writes a tenth while
 *  the page is open: its Spec count goes from one digit to two. */
async function writeCountedIssue(title: string): Promise<{ key: string; specArtifactId: string }> {
  const statement = (index: number) =>
    `:::requirement{#${requirementBlockId(index)}}\nStatement ${index} of the counted issue holds.\n:::`;
  const issue = await createIssue({
    force: true,
    project: VIEWS_PROJECT,
    spec: `${Array.from({ length: 9 }, (_unused, at) => statement(at + 1)).join("\n\n")}\n`,
    title,
  });
  await patchIssue(issue.key, { assignee: VIEWS_READER });
  return { key: issue.key, specArtifactId: issue.primary_artifact_id ?? "" };
}

// SLOW(>=2s): at four sizes an issue of nine statements written and loaded on Spec, and another
// session's write of a tenth waited on until the Spec control counts it.
test("A28 another session's write through the API that changes one count gives that control its name and new count and moves only the controls after it, once @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of A28_SIZES) {
    const issue = await writeCountedIssue(
      `A28: another session writes a statement at ${size.width}`
    );
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      const where = `spec at ${sizeName(size)}, a tenth statement written`;
      await openView(page, seed, "spec", { key: issue.key });
      await expect
        .poll(() => countOf(page, PRESET_NAMES.spec), {
          message: `${where}: the Spec control does not count the nine statements`,
        })
        .toBe("9");
      await markViewRow(page, "before");
      await settleAfter(page, async () => {
        await editArtifact(
          issue.specArtifactId,
          {
            ops: [
              {
                after: "end",
                markdown: `:::requirement{#${requirementBlockId(10)}}\nStatement 10 of the counted issue holds.\n:::`,
                op: "insert",
              },
            ],
          },
          asPlanner
        );
      });
      await expect
        .poll(() => countOf(page, PRESET_NAMES.spec), {
          message: `${where}: the Spec control does not count the tenth statement`,
        })
        .toBe("10");
      const record = await viewRowRecord(page);
      const frames = framesFromMark(record, "before");
      failures.push(...boxFailures(frames, where));
      failures.push(...moveFailures(frames, where));
    });
  }
  expect(
    failures,
    `a view row whose control does not take its new count as its box, or that moves a control more than once:\n${failures.join("\n")}`
  ).toEqual([]);
});

// SLOW(>=2s): the views seed, then at four sizes a load of Spec and a words box filled with the
// words of one statement, waited on until the Spec control counts it alone.
test("A28 the words box narrowing a count gives that control its name and new count and moves only the controls after it, once @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of A28_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      const where = `spec at ${sizeName(size)}, the words box narrowed`;
      await openView(page, seed, "spec");
      await expect
        .poll(() => countOf(page, PRESET_NAMES.spec), {
          message: `${where}: the Spec control does not count the seed's 44 statements`,
        })
        .toBe(String(seeded().statements.length));
      await filterControl(page).click();
      await expect(wordsBox(page), `${where}: the Filter menu holds no words box`).toBeVisible();
      await markViewRow(page, "typed");
      await settleAfter(page, () => wordsBox(page).fill("Statement 12 of"));
      await expect
        .poll(() => countOf(page, PRESET_NAMES.spec), {
          message: `${where}: the Spec control does not count the one statement that holds the words`,
        })
        .toBe("1");
      const record = await viewRowRecord(page);
      const frames = framesFromMark(record, "typed");
      failures.push(...boxFailures(frames, where));
      failures.push(...moveFailures(frames, where));
    });
  }
  expect(
    failures,
    `a view row whose control does not take its narrowed count as its box, or that moves a control more than once:\n${failures.join("\n")}`
  ).toEqual([]);
});

// SLOW(>=2s): the views seed, then at four sizes a load of Verification with its coverage read
// refused, the refusal lifted and the Retry pressed, the row read frame by frame.
test("A28 the reader's Retry of a failed read brings its counts in one frame and moves each of their controls and the controls after them once @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of A28_SIZES) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      const where = `verification, its coverage read retried, at ${sizeName(size)}`;
      const lift = await refuseRead(page, seed.key, "coverage");
      await openView(page, seed, "verification");
      const retry = retryOf(page, "coverage");
      await expect(
        retry,
        `${where}: Verification draws no line for its refused read`
      ).toBeVisible();
      const bare = await viewRowRecord(page);
      const standing = framesAfterTypeface(bare).at(-1);
      if (
        standing === undefined ||
        !viewControlsOf(standing).some(
          (control) =>
            COUNTED_VIEWS.includes(control.words[0] ?? "") &&
            readViewControl(control).count === undefined
        )
      ) {
        failures.push(
          `${where}: no filter control draws its name alone beside the failed read's line: ${controlWords(standing)}`
        );
      }
      await lift();
      await markViewRow(page, "retry");
      await settleAfter(page, async () => {
        await retry.click();
        await expect(retry, `${where}: the line stayed once its Retry answered`).toHaveCount(0);
      });
      const record = await viewRowRecord(page);
      const frames = framesFromMark(record, "retry");
      const last = frames.at(-1);
      const changes = wordChanges(frames);
      if (changes.length !== 1) {
        failures.push(
          `${where}: the counts came in ${changes.length} frames (${changes.map((frame) => frame.at).join(", ")}), not one: ${controlWords(last)}`
        );
      }
      const [coming] = changes;
      if (coming !== undefined && controlWords(coming) !== controlWords(last)) {
        failures.push(
          `${where}: the counts came in frame ${coming.at} as ${controlWords(coming)}, and stand as ${controlWords(last)}`
        );
      }
      failures.push(...boxFailures(frames, where));
      failures.push(...moveFailures(frames, where));
    });
  }
  expect(
    failures,
    `a view row whose counts do not come in one frame after the Retry, or that moves a control more than once:\n${failures.join("\n")}`
  ).toEqual([]);
});

// Row A31 (design part 5 and its row in part 8; the architect's rulings,
// dispatch://INFRA-6968/comment/bb279c52-6355-471d-9c3b-2e3e26af0822 and, for clause 2,
// dispatch://INFRA-6968/comment/20fba640-bf0c-43bd-a658-451b1f415bdb): the page's typeface holds
// the first frame only until 2 s after the navigation's start (`performance.timeOrigin`). Root R43
// asks for the first screen within 2.5 s of it, and a wait with no bound breaks that on any slow
// network: with the file held 15 s on the preview, the head drew no control of the view row and
// no row until 16.4 s, where `main` drew both at 0.95 s in the fallback face. The row has two
// forms (check `c-layout`, Verification version 30,
// dispatch://INFRA-6968/artifact/verification-md@v30, and version 31 for the untimed form's hold,
// dispatch://INFRA-6968/artifact/verification-md@v31, on
// dispatch://INFRA-6968/comment/54bd4b4c-5239-4df5-b77b-7e277d99bfab). Each loads each view cold
// on the views seed, at 1440×900 with a mouse and 390×844 by touch, in one context, with the
// typeface's file held in the page (`holdTypeface`), and reads the view row's recorder
// (`recordViewRow`, `e2e/issue-page-views.ts`), each frame with its time from the navigation's
// start (`RowFrame.time`).
//
// The untimed form runs wherever the other `@views` rows run, in the shared Job and in CI's
// browser suite, and holds no time that a machine's speed moves: it lets the file through at the
// load's first frame with the view row's controls and the view's rows (`RELEASE_AT_FIRST_FRAME`),
// and holds that this frame is in the fallback face and came before the file went on, and that
// the typeface comes in a later frame. It fails where no such frame has drawn 60 s after the
// navigation's start with the file still held.
//
// The timed form adds clause 2, on three cold loads of each view with the file let through and
// three with it held until the page's own clock reads 6 s and the load has drawn its first frame
// (`RELEASE_PAST_BOUND`). Clause 2 compares medians of three loads on each side: one held load
// against one unheld load compared two first renders whose own spread on this seed is up to
// 0.4 s, and the first render after the page's last read is A30's to hold against `main`, not
// this row's (the first clause 2 measured it, 0.4 to 0.8 s on this seed, Job e2e-rows-8nvtw).
// The timed form times cold loads, so it runs only in a builds Job alone on its node, which sets
// `VIEWS_A31_ALONE_ON_NODE` (the architect's ruling,
// dispatch://INFRA-6968/comment/20908f84-f33d-4bf8-a9fc-d273a4be0b46): on a shared node the
// unheld loads took 3.7 to 7.2 s and the row measured the node (Job e2e-rows-pf7rr). Elsewhere,
// in CI's browser suite and in the shared `@views` Job, it skips, as A30 skips without its base.
// The lone Job's grep takes both forms.
//
// The negative control of both is the commit before the bound (`94e7b2dd`), whose first frame
// waits for the typeface with no bound: no row draws while the file is held, so the untimed
// form's hold lets the file go at 60 s and the form fails, and the timed form's held loads draw
// their first frame only once the file is let through, in the typeface.

/** Whether this run is the builds Job alone on its node that A31's timed form times its loads
 *  in. */
const A31_ALONE_ON_NODE = (process.env.VIEWS_A31_ALONE_ON_NODE ?? "") !== "";

/** The typeface's file, which the build emits from `styles.css`'s `@font-face` for "Dispatch
 *  Inter" under `/assets/`, its name followed by a hash. */
const TYPEFACE_FILE = "**/InterVariable-subset*.woff2";

/** How long after the navigation's start the first frame waits for the typeface at most, in ms. */
const TYPEFACE_BOUND_MS = 2_000;

/** When `holdTypeface` lets a held request of the typeface's file go on to the server, in ms from
 *  the navigation's start on the page's own clock (`performance.now()`): once the clock reads
 *  `floor` and the view row's recorder holds a frame with the view row's controls and the view's
 *  rows in the fallback face, or at `cap` whatever the page drew. A release before that frame
 *  would let the typeface arrive first, and on a slow machine a correct build would draw that
 *  frame in the typeface (design version 90, A31). */
interface TypefaceRelease {
  /** The earliest the file goes on. */
  readonly floor: number;
  /** The latest: a load that has drawn no such frame by then (the commit before the bound, which
   *  waits for the typeface) has its file let through, so it ends and the row reads a first frame
   *  drawn after the file went on. */
  readonly cap: number;
}

/** The untimed form's rule (Verification version 31): the file goes on at the load's first frame
 *  with the view row's controls and the view's rows in the fallback face, whenever the machine
 *  draws it, and at 60 s at the latest, where the row fails. */
const RELEASE_AT_FIRST_FRAME: TypefaceRelease = { cap: 60_000, floor: 0 };

/** The timed form's rule: the file goes on once the page's clock reads 6 s, well past the bound,
 *  and the load has drawn its first frame, and at 20 s at the latest. */
const RELEASE_PAST_BOUND: TypefaceRelease = { cap: 20_000, floor: 6_000 };

/** How long after the later of the bound and the unheld loads' median first frame the held loads'
 *  median first frame may come, in ms. */
const FIRST_FRAME_WITHIN_MS = 200;

/** How many cold loads A31's timed form takes of each view at each size, with the typeface's file
 *  let through and with it held. */
const LOADS_EACH_WAY = 3;

/** A route that holds the typeface's file (`holdTypeface`). */
interface TypefaceHold {
  /** Whether it holds the file's requests now: with it off, each goes on at once. */
  holding: boolean;
  /** How many requests it has held, so a row knows a held load asked for the file and had it
   *  held. */
  held(): number;
  /** When it let each held request go on, in ms on the requesting page's clock, rounded as
   *  `RowFrame.time` is, in the order they went: a request dropped before its release keeps
   *  none. */
  readonly letThrough: readonly number[];
  /** The rule it lets a held request go on by. */
  readonly release: TypefaceRelease;
  /** Aborts every held request still waiting for its release. A row calls it right before it
   *  navigates: a request of the document it leaves is no load's the row reads, and its wait
   *  polls the frame, whose next document's clock starts again at 0. */
  dropPending(): void;
}

/** Holds each request of the typeface's file, while `holding` is on, until `release` lets it go
 *  on to the server or the row drops it (`dropPending`), and keeps the time it went at. */
async function holdTypeface(page: Page, release: TypefaceRelease): Promise<TypefaceHold> {
  let held = 0;
  const letThrough: number[] = [];
  // The signal that drops the requests held now; each drop starts a new one for those to come.
  let drop = Promise.withResolvers<void>();
  const hold: TypefaceHold = {
    dropPending: () => {
      drop.resolve();
      drop = Promise.withResolvers<void>();
    },
    held: () => held,
    holding: false,
    letThrough,
    release,
  };
  await page.route(TYPEFACE_FILE, async (route) => {
    if (hold.holding) {
      held += 1;
      const dropped = drop.promise.then(() => "dropped" as const);
      const wait = route
        .request()
        .frame()
        .waitForFunction(
          ({ cap, floor }) => {
            // The time the file goes on at, rounded as the recorder rounds a frame's, or 0,
            // which is falsy and keeps the wait polling.
            const now = Math.round(performance.now() * 100) / 100;
            if (now >= cap) return now;
            if (now < floor) return 0;
            return window.__rowRecord?.frames.some(
              (frame) => !frame.fonts && frame.controls.length > 0 && frame.rows > 0
            ) === true
              ? now
              : 0;
          },
          release,
          // The page's clock ends the wait at `cap`; the context's 45 s for an action would end
          // the untimed form's 60 s hold before it.
          { timeout: 2 * release.cap }
        );
      // A dropped request leaves its wait polling the next document until it ends, and how it
      // ends, a timeout or a closed page, concerns no load.
      wait.catch(() => undefined);
      const went = await Promise.race([wait, dropped]);
      // The row navigated on while this request was held: it is no load's the row reads, so it
      // keeps no release; the browser may have dropped it with its document already, so its
      // abort may find nothing left to answer.
      if (went === "dropped") {
        await route.abort().catch(() => undefined);
        return;
      }
      letThrough.push(await went.jsonValue());
    }
    await route.fallback();
  });
  return hold;
}

/** What a cold load of a view drew (`typefaceLoad`), read once the typeface had arrived. */
interface TypefaceLoad {
  /** The first frame that took the typeface. */
  readonly arrived: RowFrame | undefined;
  /** The first frame that held both the view row's controls and the view's rows. */
  readonly both: RowFrame | undefined;
  /** The first frame that held either. */
  readonly either: RowFrame | undefined;
}

/** How long a load's wait for the typeface lasts past the latest its file may be held, in ms: the
 *  file's fetch once let through, with room to spare, so no wait of the load ends while the file
 *  may still be held. */
const TYPEFACE_AFTER_HOLD_MS = 30_000;

/** One cold load of `view` for A31 under `hold`, its frames read once the typeface has arrived
 *  and the page has drawn its rows. Right before it navigates it drops every request of the file
 *  `hold` still holds, which belongs to the document it leaves. Until the typeface has arrived
 *  the load waits for nothing else: the load event waits for a held file, and the file may be
 *  held up to the release's cap where `hold` is holding. It waits for no quiet page at all: A31
 *  reads no load's cost, each load is a new document with a recorder of its own, and the next
 *  navigation ends whatever this one left in flight; a quiet page's 30 s wait
 *  (`expectLoadSettled`, which `openView` makes) failed a load whose file was held to the cap. */
async function typefaceLoad(
  page: Page,
  seed: ViewsSeed,
  view: View,
  hold: TypefaceHold,
  where: string
): Promise<TypefaceLoad> {
  const heldUpTo = hold.holding ? hold.release.cap : 0;
  hold.dropPending();
  await page.goto(presetPath(seed.key, view), { waitUntil: "commit" });
  // The typeface arrives only once the route lets its file go, at `heldUpTo` at the latest. The
  // wait reads the face's own status: `document.fonts.check` answers true in a document whose
  // stylesheet has not declared the face yet, as right after the commit, which ended a held load
  // before its file went on (each view after the first, in a builds Job at bf13ade1).
  await expect
    .poll(() => typefaceStatuses(page), {
      message: `${where}: the ${TYPEFACE} face did not stand loaded once its file was let through`,
      timeout: heldUpTo + TYPEFACE_AFTER_HOLD_MS,
    })
    .toEqual(["loaded"]);
  // With the file through, the page draws the view row's controls and the view's rows (a page
  // that waits for the typeface only now), and the outline draws the rest of its rows: the row
  // waits for those frames, not for a quiet page, since it reads frames and no load's cost.
  await expect
    .poll(
      () =>
        page.evaluate(
          () =>
            window.__rowRecord?.frames.some(
              (frame) => frame.controls.length > 0 && frame.rows > 0
            ) === true
        ),
      {
        message: `${where}: the view row's recorder held no frame with both the view row's controls and the view's rows within ${SEED_ROWS_MS} ms of the typeface's arrival`,
        timeout: SEED_ROWS_MS,
      }
    )
    .toBe(true);
  await expectRowsDrawn(page, SEED_ROWS_MS);
  const { frames } = await viewRowRecord(page);
  return {
    arrived: frames.find((frame) => frame.fonts),
    both: frames.find((frame) => frame.controls.length > 0 && frame.rows > 0),
    either: frames.find((frame) => frame.controls.length > 0 || frame.rows > 0),
  };
}

/** A cold load with the typeface's file held (`heldLoad`). */
interface HeldLoad extends TypefaceLoad {
  /** Whether the load asked for the file and the route held it. */
  readonly held: boolean;
  /** When the route let the load's first held request go on, in ms on the page's clock. */
  readonly letThrough: number | undefined;
}

/** One cold load of `view` while `hold` holds the typeface's file. */
async function heldLoad(
  page: Page,
  seed: ViewsSeed,
  view: View,
  hold: TypefaceHold,
  where: string
): Promise<HeldLoad> {
  const heldBefore = hold.held();
  const wentBefore = hold.letThrough.length;
  const load = await typefaceLoad(page, seed, view, hold, where);
  return { ...load, held: hold.held() > heldBefore, letThrough: hold.letThrough[wentBefore] };
}

/** A31's clauses 1, 3 and 4 on a held load under `release`: a frame holds both the view row's
 *  controls and the view's rows, and none holds either before it; that frame is in the fallback
 *  face and came before the file was let through; the typeface comes in a later frame, after the
 *  file went on. */
function heldLoadFailures(load: HeldLoad, release: TypefaceRelease, where: string): string[] {
  const { arrived, both, either, letThrough } = load;
  if (!load.held) {
    return [
      `${where}: the load asked for no file the row could hold (${TYPEFACE_FILE}), so the typeface was never held back`,
    ];
  }
  if (both === undefined) {
    return [
      `${where}: no frame held both the view row's controls and the view's rows; the first that held either was frame ${either?.at} at ${either?.time} ms, with ${either?.controls.length ?? 0} controls and ${either?.rows ?? 0} rows`,
    ];
  }
  if (letThrough === undefined) {
    return [`${where}: the typeface arrived, though the row let no held request of its file go on`];
  }
  const failures: string[] = [];
  if (either !== undefined && either.at < both.at) {
    failures.push(
      `${where}: frame ${either.at} at ${either.time} ms held ${either.controls.length} of the view row's controls and ${either.rows} of the view's rows, before frame ${both.at} at ${both.time} ms held both`
    );
  }
  const face = both.fonts ? "the typeface" : "the fallback face";
  if (both.time > letThrough && letThrough >= release.cap) {
    failures.push(
      `${where}: no frame held the view row's controls and the view's rows in the fallback face within ${release.cap} ms of the navigation's start, with the typeface's file held; the row let the file go at ${letThrough} ms, and frame ${both.at} drew both at ${both.time} ms in ${face}`
    );
  } else if (both.time > letThrough) {
    failures.push(
      `${where}: frame ${both.at} drew the view row's controls and the view's rows at ${both.time} ms in ${face}, after the row let the typeface's file go at ${letThrough} ms`
    );
  } else if (both.fonts) {
    failures.push(
      `${where}: frame ${both.at} at ${both.time} ms drew the view row's controls and the view's rows in the typeface, not in the fallback face, though its file was held until ${letThrough} ms`
    );
  }
  if (arrived === undefined || arrived.at <= both.at) {
    failures.push(
      `${where}: no frame after frame ${both.at} at ${both.time} ms took the typeface; it arrived in frame ${arrived?.at} at ${arrived?.time} ms`
    );
  } else if (arrived.time < letThrough) {
    failures.push(
      `${where}: the typeface arrived in frame ${arrived.at} at ${arrived.time} ms, before the row let its file go at ${letThrough} ms`
    );
  }
  return failures;
}

/** The middle of `values` once sorted, the mean of the two middle ones for an even count. */
function median(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1
    ? (sorted[middle] ?? 0)
    : ((sorted[middle - 1] ?? 0) + (sorted[middle] ?? 0)) / 2;
}

// SLOW(>=2s): the views seed, then at two sizes a cold load of each of five views with the
// typeface's file held until the load's first frame with the view row's controls and the view's
// rows, each load ending soon after that frame, the row read frame by frame.
test("A31 untimed: with the typeface's file held until the view row's controls and the view's rows have drawn, a cold load of Conversation or a filter draws them in one frame in the fallback face before the file is let through, and the page draws in the typeface after it @views", async ({
  browser,
}) => {
  // Ten loads, each up to 60 s with its file held where the page draws nothing without it.
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [DESKTOP, PHONE]) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      const hold = await holdTypeface(page, RELEASE_AT_FIRST_FRAME);
      hold.holding = true;
      try {
        for (const view of VIEWS) {
          const where = `${view} at ${sizeName(size)}`;
          const load = await heldLoad(page, seed, view, hold, where);
          failures.push(...heldLoadFailures(load, RELEASE_AT_FIRST_FRAME, where));
        }
      } finally {
        await page.unrouteAll({ behavior: "ignoreErrors" });
      }
    });
  }
  expect(
    failures,
    `a cold load with the typeface's file held whose first frame draws the view row's controls and the view's rows apart, or in the typeface, or only once the file was let through, or that never takes the typeface:\n${failures.join("\n")}`
  ).toEqual([]);
});

// SLOW(>=2s): the views seed, then at two sizes six cold loads of each of five views, three with
// the typeface's file held until 6 s after the navigation's start and the load's first frame, the
// row read frame by frame.
test("A31 timed: with the typeface's file held well past 2 s after the navigation's start, a cold load of Conversation or a filter draws the view row's controls and the view's rows in one frame in the fallback face, then the typeface, the held loads' median first frame within 200 ms of the later of that bound and the unheld loads' median @views", async ({
  browser,
}) => {
  test.skip(
    !A31_ALONE_ON_NODE,
    "VIEWS_A31_ALONE_ON_NODE is not set: A31's timed form times cold loads and runs only in a builds Job alone on its node, and a skip is no pass"
  );
  test.setTimeout(1_800_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [DESKTOP, PHONE]) {
    await withViews(browser, seed, size, async (page) => {
      await recordViewRow(page);
      const hold = await holdTypeface(page, RELEASE_PAST_BOUND);
      try {
        for (const view of VIEWS) {
          const unheld: number[] = [];
          const held: number[] = [];
          hold.holding = false;
          for (let at = 1; at <= LOADS_EACH_WAY; at += 1) {
            const where = `${view} at ${sizeName(size)}, unheld load ${at}`;
            const { both } = await typefaceLoad(page, seed, view, hold, where);
            if (both === undefined) {
              failures.push(
                `${where}: no frame held both the view row's controls and the view's rows`
              );
            } else unheld.push(both.time);
          }
          hold.holding = true;
          for (let at = 1; at <= LOADS_EACH_WAY; at += 1) {
            const where = `${view} at ${sizeName(size)}, held load ${at}`;
            const load = await heldLoad(page, seed, view, hold, where);
            failures.push(...heldLoadFailures(load, RELEASE_PAST_BOUND, where));
            if (load.held && load.both !== undefined) held.push(load.both.time);
          }
          const where = `${view} at ${sizeName(size)}`;
          // Each view's first frames, for the record of the row's spread on this seed.
          console.log(
            `A31 ${where}: first frames unheld ${unheld.join(", ")} ms, held ${held.join(", ")} ms`
          );
          if (unheld.length === LOADS_EACH_WAY && held.length === LOADS_EACH_WAY) {
            const due = Math.max(TYPEFACE_BOUND_MS, median(unheld)) + FIRST_FRAME_WITHIN_MS;
            if (median(held) > due) {
              failures.push(
                `${where}: the held loads' median first frame, ${median(held)} ms (${held.join(", ")}), came past ${due} ms: ${FIRST_FRAME_WITHIN_MS} ms after the later of the bound, ${TYPEFACE_BOUND_MS} ms, and the unheld loads' median first frame, ${median(unheld)} ms (${unheld.join(", ")})`
              );
            }
          }
        }
      } finally {
        await page.unrouteAll({ behavior: "ignoreErrors" });
      }
    });
  }
  expect(
    failures,
    `a cold load with the typeface's file held past the bound whose first frame draws the view row's controls and the view's rows apart, or in the typeface, or that never takes the typeface, or whose held loads' median first frame comes more than ${FIRST_FRAME_WITHIN_MS} ms after the later of the bound and the unheld loads' median:\n${failures.join("\n")}`
  ).toEqual([]);
});

// A29 slows the processor four times (CDP's `Emulation.setCPUThrottlingRate`, set on a session of
// the page before each navigation it times) and reads each load from the page's own recorder
// (`recordActs`, `e2e/issue-page-views.ts`): the animation frame that first held the thing timed,
// and the frame after it, which had it on the screen. It runs on the seed at 1440×900 with a mouse
// and 390×844 by touch (`ACTS_SIZES`). It holds what the part is designed to meet whatever `main`
// does, with no time of the first screen and no bound on a task (this issue's architect,
// dispatch://INFRA-6968, plan version 60). A30, which holds the times against the base's, is in
// `e2e/issue-page-acts.multiprocess.e2e.ts`.

// SLOW(>=2s): the views seed, then at two sizes a cold load of each of five views and of the
// landing issue's Conversation with the processor slowed four times, each read to the load's end.
test("A29 at a cold load with the processor slowed four times, the layout shift is at most 0.1, no row moves, the landing row is in view, every row is drawn within the load's bound and find-in-page finds the last row @views", async ({
  browser,
}) => {
  test.setTimeout(1_200_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of ACTS_SIZES) {
    // The seed's own reader, as every row reads: the parent opens at its top for her (no question
    // of the parent waits on her), and the landing issue lands on its last question (root R7).
    await withViews(browser, seed, size, async (page) => {
      await recordActs(page);
      await withSlowedProcessor(page, async () => {
        // Plan opens on its chart (`/plan`), which is the view's first rows.
        for (const view of VIEWS) {
          const where = `${view} at ${sizeName(size)}`;
          const record = await loadCold(page, presetPath(seed.key, view));
          failures.push(...loadFailures(record, await findLastWord(page), where));
        }
        const landing = await loadCold(page, presetPath(seed.landing.key, "conversation"));
        failures.push(
          ...landingFailures(
            landing,
            seed.landing.question,
            `conversation of the landing issue at ${sizeName(size)}`
          )
        );
      });
    });
  }
  expect(
    failures,
    `views whose layout shifts or whose rows move, whose landing row is out of view, whose rows are not all drawn within the load's bound, or whose last row find-in-page does not find, at a cold load with the processor slowed four times:\n${failures.join("\n")}`
  ).toEqual([]);
});

// Row A32 (the design's part 8 at version 104, plan version 114's Task 3; open case 2b of part
// 3.3; the architect's rulings, dispatch://INFRA-6968/comment/37b74da9-a2ed-4bd5-8f13-da0d63ed0e72
// and dispatch://INFRA-6968/comment/a5d5eb73-df0e-44de-a006-2a9bb3de6062): between two of the
// page's reads, another session's one write lands above and below the reader's row R in Spec,
// and adds above R as much as it takes below it, so the body keeps its height. R is statement 11,
// a statement of the group with no parent and not its first. The write adds a statement that
// becomes the first of R's group and deletes one of the same words, which the row wrote below R.
// Once the page has drawn it, the element that had the focus still has it, R is the element it
// was, R's top is within 4 px of where it stood, and the page's `window.scrollBy` calls from the
// write to the read add up to what changed above R, the added statement's height: that sum is the
// hold's own move (`hold-where-it-stands.ts`), which keeps R in place. Its negative control is the
// head before the fix, `8d0e4d7f`. At `abd2353a` the group was drawn again under a new key and R
// with it, the focus fell to the page's body, and R's new element brought itself on screen by a
// scroll of 40,171 px at 390×844 and 16,815 px at 1440×900 (Job `e2e-rows-6scgd`). The reader
// presses R's state word, outside its words: a press on a statement's words puts the caret in
// them (`issue-page-j.e2e.ts`), and a row being edited starts no hold.

/** How far, in px, R may stand from its top before the write once the page has drawn it, and the
 *  page's scrolls from what changed above R (row A32). */
const WRITE_PLACE_PX = 4;

/** The key on the page's window under which `recordWindowScrolls` keeps each scroll's move. */
const WINDOW_SCROLLS = "a32WindowScrolls";

/** Puts a recorder on the page's `window.scrollBy` (row A32): each call's move down the page, its
 *  `top` or its `y`, goes into a list on the window, and the browser's own scroll still runs. The
 *  page reads `window.scrollBy` at each scroll it makes (`readers-place.ts`'s `moveTheBox`), so
 *  every scroll from here on goes through the recorder. */
async function recordWindowScrolls(page: Page): Promise<void> {
  await page.evaluate((key) => {
    const moves: number[] = [];
    Reflect.set(window, key, moves);
    const native = window.scrollBy.bind(window);
    window.scrollBy = ((x?: ScrollToOptions | number, y?: number) => {
      if (typeof x === "number") {
        moves.push(y ?? 0);
        native(x, y ?? 0);
      } else {
        moves.push(x?.top ?? 0);
        native(x);
      }
    }) as typeof window.scrollBy;
  }, WINDOW_SCROLLS);
}

/** How far the page's `window.scrollBy` calls have moved it down since `recordWindowScrolls`, in
 *  px, once two reads a poll apart agree; NaN where the page holds no recorder. */
function windowScrollsSum(page: Page): Promise<number> {
  return settledValue("the page's window.scrollBy calls since the recorder went on", () =>
    page.evaluate((key) => {
      const moves: unknown = Reflect.get(window, key);
      return Array.isArray(moves)
        ? Math.round(moves.reduce((sum: number, move: unknown) => sum + Number(move), 0))
        : Number.NaN;
    }, WINDOW_SCROLLS)
  );
}

/** A group of Spec's statements as row A32 reads it: whether it stands under a parent, and the
 *  node of each of its statements, in their order. */
interface SpecGroupReading {
  readonly parented: boolean;
  readonly statements: readonly string[];
}

/** The group of Spec's statements that draws the statement `id`, once two reads a poll apart
 *  agree; null where Spec draws no statement of `id`. */
function specGroupHolding(page: Page, id: string): Promise<SpecGroupReading | null> {
  return settledValue(`the group of Spec's statements that holds ${id}`, () =>
    page.evaluate((node) => {
      const row = document.querySelector(
        `[data-spec-body] [data-spec-statement][data-node-id="${CSS.escape(node)}"]`
      );
      const group = row?.closest("[data-spec-group]");
      if (group === null || group === undefined) return null;
      const statements = group.querySelectorAll("[data-spec-statement]");
      return {
        parented: group.hasAttribute("data-parent-id"),
        statements: [...statements].map((one) => one.getAttribute("data-node-id") ?? ""),
      };
    }, id)
  );
}

/** Row A32 in `seed`'s Spec at `size`: a statement written below R, R pressed, and another
 *  session's one write that adds a statement first in R's group and deletes that one. Answers
 *  each of the row's four clauses that does not hold, named with the size; a setup that does not
 *  hold - no R, no press, a write never drawn - fails at once. */
async function equalWriteFailures(page: Page, seed: ViewsSeed, size: ViewSize): Promise<string[]> {
  const where = `spec at ${sizeName(size)}`;
  const id = seed.statements[10] ?? "";
  const words = `Statement ${ownWord()} of another session stands on a row of its own.`;
  const belowR = { after: `block:${requirementBlockId(30)}` };
  const own: { above?: Written; below?: Written } = {};
  try {
    await openView(page, seed, "spec", { key: seed.key });
    await settleAfter(page, async () => {
      own.below = await writeStatements(seed, belowR, [words]);
      const nodes = own.below.nodes;
      await expect
        .poll(() => drawnCount(page, nodes), {
          message: `${where}: the page does not draw the statement another session wrote below R`,
          timeout: SEED_ROWS_MS,
        })
        .toBe(1);
    });
    const below = own.below?.nodes[0] ?? "";
    await turnWheel(page);
    const drawing = await firstDrawing(page, await underTheRow(page, id));
    expect(drawing, `${where}: the view draws no R`).not.toBeNull();
    const r = drawing as Drawing;
    const group = await specGroupHolding(page, id);
    const statements = group?.statements ?? [];
    expect(
      group?.parented,
      `${where}: R stands in no group of the statements that hang under no parent`
    ).toBe(false);
    expect(
      statements.indexOf(id),
      `${where}: R stands first in its group of statements, or in no group`
    ).toBeGreaterThan(0);
    expect(
      statements.indexOf(below),
      `${where}: the statement another session deletes does not stand below R in R's group`
    ).toBeGreaterThan(statements.indexOf(id));
    expect(
      await pressRow(page, size, r, { within: "[data-spec-state]" }),
      `${where}: R draws no state word on the screen to press`
    ).not.toBeNull();
    const pressed = await readRows(page, r);
    expect(sameDrawing(pressed.focused, r), `${where}: the press put no focus on R`).toBe(true);
    expect(
      pressed.drawing !== null && !offScreen(pressed.drawing, pressed),
      `${where}: R does not stand on the screen once the reader has pressed it`
    ).toBe(true);
    await recordWindowScrolls(page);
    const held = await page.evaluateHandle(
      (node) => ({
        focused: document.activeElement,
        row: document.querySelector(
          `[data-spec-body] [data-spec-statement][data-node-id="${CSS.escape(node)}"]`
        ),
      }),
      id
    );
    const before = await readRows(page, r);
    const aboveR = { before: `block:${blockOf(statements[0] ?? "")}` };
    await settleAfter(page, async () => {
      own.above = await writeStatements(seed, aboveR, [words], [below]);
      const nodes = own.above.nodes;
      await expect
        .poll(async () => [await drawnCount(page, nodes), await drawnCount(page, [below])], {
          message: `${where}: the page does not draw the write's statement above R and its delete`,
          timeout: SEED_ROWS_MS,
        })
        .toEqual([1, 0]);
    });
    const after = await readRows(page, r);
    const kept = await settledValue("the focus and R's element after the write", () =>
      held.evaluate((had, node) => {
        const active = document.activeElement;
        const holder = active?.closest("[data-node-row]")?.getAttribute("data-node-id");
        const row = document.querySelector(
          `[data-spec-body] [data-spec-statement][data-node-id="${CSS.escape(node)}"]`
        );
        return {
          focus: had.focused?.isConnected === true && active === had.focused,
          now: holder ?? active?.tagName ?? "nothing",
          row: had.row?.isConnected === true && row === had.row,
        };
      }, id)
    );
    await held.dispose();
    const scrolled = await windowScrollsSum(page);
    const above = own.above?.nodes[0] ?? "";
    const now = await specGroupHolding(page, id);
    expect(
      now?.statements[0],
      `${where}: the statement another session wrote does not stand first in R's group`
    ).toBe(above);
    expect(after.drawing, `${where}: the write took R off the page`).not.toBeNull();
    const moved = Math.round((after.drawing?.docTop ?? 0) - (before.drawing?.docTop ?? 0));
    const pitch = await pitchOf(page, above, now?.statements[1] ?? "");
    // What changed above R is the added statement's room, give or take a line of a statement the
    // write numbered anew: each statement above R takes the number after its own, and a wider
    // number can wrap its first line.
    expect(
      moved > 0 && moved < 2 * pitch,
      `${where}: the write moved R ${moved} px down the document, not about the ${pitch} px its statement above R takes`
    ).toBe(true);
    const named = `${where}, R ${drawingName(r)}`;
    const shift = Math.round(((after.drawing?.top ?? 0) - (before.drawing?.top ?? 0)) * 10) / 10;
    const failures: string[] = [];
    if (!kept.focus) {
      failures.push(
        `${named}: the element that had the focus before the write lost it, to ${kept.now}`
      );
    }
    if (!kept.row) {
      failures.push(`${named}: R was drawn again: the element it had before the write is gone`);
    }
    if (Math.abs(shift) > WRITE_PLACE_PX) {
      failures.push(
        `${named}: R stood at ${before.drawing?.top} px before the write and at ${after.drawing?.top} px after it, ${shift} px off`
      );
    }
    if (Math.abs(scrolled - moved) > WRITE_PLACE_PX) {
      failures.push(
        `${named}: the page's window.scrollBy calls from the write to the read add up to ${scrolled} px, and what changed above R is ${moved} px`
      );
    }
    return failures;
  } finally {
    await own.above?.remove?.();
    await own.below?.remove?.();
  }
}

// SLOW(>=2s): the views seed, then at 390 px and at 1440 px Spec loaded, a statement written below
// R and waited on until the page drew it, R pressed, and another session's one write that adds a
// statement above R and deletes that one, waited on until the page drew it.
test("A32 in Spec, by touch and with a mouse, another session's one write of equal height lands above and below R, a statement added first in R's group and one of the same words deleted below R: the element that had the focus keeps it, R is not drawn again, R's top stays within 4 px and the page's window.scrollBy calls add up to the added statement's height @views", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const seed = seeded();
  const failures: string[] = [];
  for (const size of [PHONE, DESKTOP]) {
    await withViews(browser, seed, size, async (page) => {
      failures.push(...(await equalWriteFailures(page, seed, size)));
    });
  }
  expect(failures, "a write of equal height around R moved R or drew it again:").toEqual([]);
});
