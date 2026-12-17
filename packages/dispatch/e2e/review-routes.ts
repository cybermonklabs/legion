/** The pages the review layers open, one row per page: the router path it stands for, the URL to
 *  open against `e2e/review-seed.ts`'s corpus, and the locator that says the page is drawn. Two
 *  layers read it - an accessibility pass and a containerised visual review - so the count of
 *  pages each covers is a program's answer rather than a sentence in a plan, and
 *  `e2e/__tests__/review-routes.test.ts` holds every row to the router's route list, `ROUTES` in
 *  `web/src/route-data.ts`, the redirect's included: a page the router adds is reviewed or
 *  excluded with a reason, never silently unreviewed.
 *
 *  Each reviewed entry also names its review states: each dialog, menu, drawer, picker or
 *  disclosure a person opens on the page, with the presses that open it, the element that shows it
 *  open and the openers it stands for, or the reason the page has none. `scannedRouteStates` lists
 *  the settled page and each state of every scanned entry, one row of the scan each
 *  (`e2e/accessibility.e2e.ts`), and `e2e/review-state-open.ts` opens them.
 *
 *  This module holds data, locators, the states and the presses they make, the waits built from
 *  the locators (`waitForRouteSettled`, and its first half, `waitForRouteDrawn`), and the two
 *  sources `waitForRouteSettled` reads requests in flight from, each saying what answers its page:
 *  `listedRequests`, Playwright's own list, for a real server, and `trackDocumentRequests`, which
 *  opens a CDP session on the test's own page, for routes. The visual review runs in a container
 *  that carries no `psql` binary, and a bun unit test imports this module, so its value imports
 *  reach no `./psql`, `./seed` or `./delivery-seed`.
 *  A state's server and model preparation goes through `ReviewWrites`, which
 *  `e2e/review-state-open.ts` implements. */
import { createHash } from "node:crypto";

import { expect, type Locator, type Page, type Request, type Response } from "@playwright/test";

import { CONTROL, PICKER, pickerFieldSelector } from "../web/src/components/control-names";
import type { MenuItemId } from "./ask-card";
import { mouseDrag } from "./board-drag";
import { chartReading, clickShape, FAILURE_501 } from "./delivery-chart";
import { control, controlRow, displayTrigger } from "./filters";
import { inboxList, inboxPane, inboxRow, paneScroller, selectedRow } from "./inbox-pane";
import { FRONT_LIVE_VIEW, frontLiveView } from "./live-views";
import { settledState } from "./settled";
import type { WalkRoutePath } from "./two-builds-routes";

/** The ids the review layers' seed makes, which a route's path is built from. */
export interface ReviewSeed {
  readonly issue: string;
  readonly project: string;
  /** A machine of the seeded registry, which `/machines/:machine` is opened on. */
  readonly machine: string;
  /** The login whose `/people/:login` page is opened: the person every human write of the
   *  corpus is made as, so their page lists what they wrote rather than its empty state. */
  readonly person: string;
  readonly broadcast: string;
  readonly projectDocumentSlug: string;
  readonly issueArtifactSlug: string;
  /** The priority `/priorities/:id` is opened on: the first of the thirteen `e2e/review-seed.ts`
   *  writes, which carries work in flight under it and work in backlog under it, so both pages
   *  draw rows rather than the sentence a deployment that has written no priority draws. */
  readonly priority: string;
  /** The `from=…&to=…` query string, without the leading "?". */
  readonly deliveryQuery: string;
  /** The `?at=` value the Pipeline page pins its seven days to. */
  readonly pipelineAt: string;
  /** The read marks the seed wrote before any row (`markWhatTheShotPagesRead`), which the visual
   *  rows' guard lets a page write again only exactly as they stand (`e2e/visual-guard.ts`). */
  readonly readMarks: SeededReadMarks;
}

/** The read marks a seed wrote: each session's replies marked read, by session id, and each
 *  document's read version, by document id. A page's write of a mark is a repeat that moves
 *  nothing only when it names replies the seed marked and the version the seed wrote. */
export interface SeededReadMarks {
  readonly agents: Readonly<Record<string, readonly string[]>>;
  readonly documents: Readonly<Record<string, number>>;
}

/** The seed the containerised visual review reads, which is `e2e/visual-seed.ts`'s output. A
 *  type of its own because a shot row that silently skipped its clock pin would bring back the
 *  minute-boundary drift the pin exists to remove, and that shows up only as baselines
 *  differing late in a run. */
export interface VisualSeed extends ReviewSeed {
  /** When `e2e/visual-seed.ts` finished writing this corpus, ISO 8601. The visual rows pin
   *  their page clock a little after it, so every relative label the pages draw reads the same
   *  on every run. */
  readonly seededAt: string;
}

/** Which layer reads an entry: the accessibility scan, the desktop shot, and the phone shot -
 *  the same page again in the `visual-phone` project, for the pages a phone width rearranges
 *  (`phoneShotRoutes` below). */
export type ReviewLayer = "scan" | "shoot" | "shoot-phone";

/** What a state's `open` may ask of the server: written through the server's interfaces by
 *  `e2e/review-state-open.ts`, so this module still reaches no `./psql`, `./seed` or
 *  `./delivery-seed`. */
export interface ReviewWrites {
  /** Creates an issue of priority 0 and an ask on it as an agent session, which the Inbox
   *  bands above every row of the corpus (`inbox-stability.e2e.ts:254-288`). */
  askAboveTheCorpus(question: string): Promise<{ readonly askId: string }>;
  /** Requests an approval of the issue's primary document (`api.ts` `requestApproval`). */
  requestSpecApproval(issueKey: string): Promise<void>;
  /** The extra data one entry needs: see `prepare` below. */
  prepareAgentLive(): Promise<void>;
  prepareAgentArtifact(): Promise<void>;
  prepareArchitecture(): Promise<void>;
  /** A picture in the seeded spec, so the Spec tab's editor draws one that opens the lightbox. */
  specPicture(seed: ReviewSeed): Promise<void>;
  /** A second version of the seeded issue artifact, so its page draws "Show comparison". */
  secondArtifactVersion(seed: ReviewSeed): Promise<void>;
  /** A session watching the seeded issue (fake Envoy's interests, `agents.ts` `setInterests`,
   *  as `followers.e2e.ts:109-150` does), so an ask card's Recipients list holds a
   *  "Via issue subscription" row with its Unsubscribe. */
  issueWatcher(seed: ReviewSeed): Promise<void>;
  /** A session following the seeded issue's margin ask (`followAsk`, `e2e/api.ts`), which a
   *  person asked, so its Recipients list holds a session follower with its "Unfollow". */
  askFollower(seed: ReviewSeed): Promise<void>;
  /** Scripts a successful rewrite, keeping the ask's options and document markup. */
  prepareAskRewrite(askId: string): Promise<{ original: string; rewritten: string }>;
  /** Answers a live asker's side question and waits for the rewrite to finish. */
  finishAskRewrite(askId: string): Promise<void>;
  /** Scripts Define's record answer; the browser still opens the real popover. */
  prepareAskDefinition(words: string, meaning: string, link: string): Promise<void>;
  /** Answers Define's side question, where the asking session is live. */
  finishAskDefinition(id: string): Promise<void>;
  /** An answered, successfully rewritten question for the Answers change card's badge states. */
  rewrittenAnswer(seed: ReviewSeed): Promise<void>;
  /** A root comment and a reply on the seeded issue (`createComment`, as `workspace.ts` writes
   *  them on another issue). */
  commentThread(seed: ReviewSeed): Promise<void>;
  /** One `implement` handoff on the seeded issue (`createHandoff`, as `e2e/handoffs.e2e.ts`). */
  handoff(seed: ReviewSeed): Promise<void>;
  /** A comment anchored to the seeded spec, so the margin draws its card and its Reply box
   *  (`createComment` with `anchor`, as `e2e/margin-composer-hold.e2e.ts:283-286`). */
  marginComment(seed: ReviewSeed): Promise<void>;
  /** Two epics of CORE, "Source epic" and "Target epic", each labelled `epic`, and an open child
   *  under "Source epic", written as `e2e/issues-table.e2e.ts:290-294` writes them, so the issues
   *  table draws epic groups, "Epic actions ▾" and a target for "Move" that is not in work. */
  epics(seed: ReviewSeed): Promise<void>;
  /** Answers `GET /api/v1/dashboard/builds` with another build's entry chunk on `page`, as
   *  `foot-floats.ts`'s `routeFloats` does, so a window focus shows the update notice. */
  anotherBuildLive(page: Page): Promise<void>;
  /** A session watching the seeded project document (fake Envoy's interests on
   *  `notifications.dispatch.document.CORE.<slug>.>`, `subscribers.go`), so its page draws
   *  `SubscribedAgents` with an "Unsubscribe". */
  documentWatcher(seed: ReviewSeed): Promise<void>;
}

export interface ReviewState {
  /** Unique within its entry, never "settled"; a row's title and an `A11Y` line carry it. */
  readonly name: string;
  /** Data this state alone needs (a watcher, epics, a picture), written through the server's
   *  interfaces before the page loads and after the entry's `prepare`, in this state's row only
   *  (each row starts from a fresh database). */
  readonly prepare?: (writes: ReviewWrites, seed: ReviewSeed) => Promise<void>;
  /** Opens the state from the settled page with key presses and clicks, and with server writes
   *  only where the state is about data that arrives (the live row, the approval request). */
  readonly open: (page: Page, context: { seed: ReviewSeed; writes: ReviewWrites }) => Promise<void>;
  /** The element whose presence shows the state open, read before each scheme's scan.
   *  A persistent state's witness must still match after Tab moves focus.
   *  A focus-only witness is valid only when that Tab also closes the state. */
  readonly opened: (page: Page) => Locator;
  /** CSS selectors of the openers this state stands for: the one it presses, and others of the
   *  same component, each with a comment that says why it is the same. `{ none }` for a state
   *  that presses no element the opener inventory reads (a server write, a window event, a key,
   *  typed text, a click on a row, a canvas or a picture, a choice in a native select, a drag):
   *  the reason says how it opens, and the state credits no opener. */
  readonly covers: readonly [string, ...string[]] | { readonly none: string };
  /** Entries on which `covers` also counts, for a state of a part every one of them draws.
   *  Absent: its own entry only. */
  readonly coversOn?: "every-route" | readonly string[];
  /** Requires focus inside the witness when the state opens.
   *  `holdRouteState` verifies this before each scan or walk. */
  readonly focusInWitness?: true;
  /** The popup components this state opens, by their path under `web/src` (for example
   *  `features/ask-body/DeclineControl.tsx`), read by `review-state-components.test.ts`. */
  readonly opens: readonly string[];
  /** The button this state presses to open a dialog of `opens`: a trigger whose `dialogTriggers`
   *  entry is a `button` or `submit` that `presses`, so it carries `aria-haspopup="dialog"`.
   *  `open` presses it through `pressTrigger`, which reads that mark before the press. Absent for
   *  a state that opens no dialog, or that presses an unmarked trigger (a row, a canvas, a
   *  picture, a select, a drag), whose entry says why. */
  readonly trigger?: (page: Page) => Locator;
}

/** One trigger of a dialog that a state opens, read by `review-state-components.test.ts`. */
export interface DialogTrigger {
  /** The dialog component, by its path under `web/src`, as a state's `opens` names it. */
  readonly dialog: string;
  /** The file under `web/src` that draws the trigger, or binds its key. */
  readonly file: string;
  /** A literal of the trigger in `file` (its label, its key binding, or its handler's name):
   *  for a `button` or `submit`, the one JSX element whose opening tag or text holds it, or the
   *  one typed SplitButtonItem descriptor passed to the split menu in that file. */
  readonly text: string;
  /** A `button` or `submit` carries `aria-haspopup="dialog"`; every other kind carries none. */
  readonly kind:
    | "button"
    | "submit"
    | "key"
    | "palette-option"
    | "row"
    | "canvas"
    | "picture"
    | "select"
    | "drag"
    | "preference";
  /** `<entry>/<state>` keys of `scannedRouteStates`: one state for each container that draws
   *  this trigger's dialog from it. */
  readonly states: readonly [string, ...string[]];
  /** Each of `states` presses this trigger. */
  readonly presses: boolean;
  /** Why the trigger carries no mark, or why its states open the dialog another way. Required
   *  where `kind` is neither `button` nor `submit`, or `presses` is false. */
  readonly reason?: string;
}

export type ReviewRoute =
  | {
      readonly kind: "reviewed";
      /** The entry's own name, which a row's title and a snapshot's file name are built from. */
      readonly name: string;
      /** The router path this entry stands for, exactly as `ROUTES` (`web/src/route-data.ts`)
       *  writes it: typed as that list's own paths (`WalkRoutePath`), so a pattern no router
       *  route has is a compile error and `e2e/__tests__/review-routes.test.ts` is left the
       *  direction no type can express - that every router route is covered. */
      readonly pattern: WalkRoutePath;
      readonly path: (seed: ReviewSeed) => string;
      /** Everything whose content has to be on the screen before this page has settled, one
       *  locator per fact: a page draws in parts, and the part that arrives last is not always the
       *  part a heading proves. Each row's comment says what each of its locators proves, and
       *  `waitForRouteSettled` is what every layer waits on, never one of these alone; the sweep
       *  of boxes that scroll waits on its first half, `waitForRouteDrawn`, which reads them all. */
      readonly ready: (page: Page) => readonly Locator[];
      readonly layers: readonly ReviewLayer[];
      /** Whether the settled page draws a fixed or sticky part of its own: one inside the
       *  route's content (`#main-content`) or its margin column (`#review-margin`), with a box
       *  that is not empty (each `issue-*` page's sticky margin, `issue-conversation`'s sticky
       *  composer, `project-document`'s margin and the pinned cells of the five table pages).
       *  The scan's settled row reads it off the page and fails where it differs, and a shared
       *  state is named on an entry that has one wherever an entry it covers has one. */
      readonly ownFixedParts: boolean;
      /** Data this entry alone needs, written through the server's interfaces after the corpus
       *  is seeded and before the page loads, in each of its rows. */
      readonly prepare?: (writes: ReviewWrites, seed: ReviewSeed) => Promise<void>;
      /** The page's review states, each a row of the scan of its own (`scannedRouteStates`), or
       *  why the page has none, in a sentence a reviewer can judge. */
      readonly states: readonly [ReviewState, ...ReviewState[]] | { readonly none: string };
    }
  | {
      readonly kind: "excluded";
      readonly name: string;
      readonly pattern: WalkRoutePath;
      readonly reason: string;
    };

/** The scan and the desktop shot, which is every reviewed page unless its row says otherwise.
 *  A row that is shot on a phone too spreads this and adds `"shoot-phone"`. */
const bothLayers: readonly ReviewLayer[] = ["scan", "shoot"];

/** The width from which the shell draws its wide layout - the Inbox's reading pane beside the
 *  list, the document margin as a column rather than a bottom sheet. Two rows below branch on
 *  it, so the number lives here and a change to the breakpoint is one edit. */
const WIDE_LAYOUT_MIN_PX = 1280;

/** Whether `page`'s viewport is wide enough for that layout, which decides what a row has to
 *  wait for: the phone projects draw neither of the two elements above. */
function wideLayout(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) >= WIDE_LAYOUT_MIN_PX;
}

/** An opened approval request drawn in the Inbox: its document's text under the request's
 *  question (`ApprovalBody`, `web/src/features/inbox/ReadingPane.tsx`). The document's read
 *  brings the request's state with it, in the column's head from 768 px and in the item below
 *  it, and the text is drawn after both. */
export function inboxApprovalDrawn(page: Page): Locator {
  return page
    .getByTestId("inbox-pane")
    .filter({ has: page.getByTestId("pane-approval-question") })
    .getByRole("article", { exact: true, name: "Document" })
    .filter({ hasText: /\S/ });
}

/** A document drawn: its connection dot once its socket is up, its editor, and the mark of its
 *  finished build. The dot's accessible name is its `title`
 *  (`web/src/features/doc/ConnectionDot.tsx`), which reads "connected" only in that state, so it
 *  matches nothing while the page still draws "Connecting to the document…"; it is drawn in the
 *  document's header, so it proves the header is on the screen as well as connected. The editor
 *  carries its role and name from `web/src/features/doc/editor.ts` before its build, but its root
 *  stays hidden until the build's first batch shows it, so the named textbox proves only that the
 *  document's first blocks are on the screen: later batches may still be building. The
 *  document's article carries `data-document-drawn="true"` (`DOCUMENT_DRAWN_ATTRIBUTE`,
 *  `web/src/features/doc/ProofDocument.tsx`) only once `createEditor` has answered its handle,
 *  after the build's last batch, so the article with that mark proves every block is built;
 *  `openDocument` (`./document-pages`) waits for the same mark. The dot and the editor are
 *  spelled here rather than imported from `./editor`, which locates the same two: `./editor`
 *  reaches no `./psql`, so the container rule would allow it, but it pulls
 *  `@hocuspocus/provider`, `lib0` and `web/src/api/live-socket` - and so React and
 *  @tanstack/react-query - into a module of data and locators that a bun unit test imports. */
function documentDrawn(page: Page): readonly Locator[] {
  return [
    page.getByRole("status", { name: "connected" }),
    page.getByRole("textbox", { name: "Document editor" }),
    page
      .getByRole("article", { exact: true, name: "Document" })
      .and(page.locator('[data-document-drawn="true"]')),
  ];
}

/** Presses `trigger`, a button that opens a dialog, once it is drawn and carries
 *  `aria-haspopup="dialog"`. The mark is read before the press, so a trigger that lost it fails
 *  its state before anything opens: the opener rows read the mark to know the button opens a
 *  dialog. Every state that names a `trigger` presses it through this. */
async function pressTrigger(trigger: Locator): Promise<void> {
  await expect(trigger, "a button that opens a dialog says so").toHaveAttribute(
    "aria-haspopup",
    "dialog"
  );
  await trigger.click();
}

/** A state's `open` and `trigger` as one fact, for a state whose whole open is one press of its
 *  dialog trigger: `open` presses `trigger` through `pressTrigger`. */
function pressing(trigger: (page: Page) => Locator): Pick<ReviewState, "open" | "trigger"> {
  return {
    open: async (page) => {
      await pressTrigger(trigger(page));
    },
    trigger,
  };
}

/** The top of `locator`'s box in the viewport, as `getBoundingClientRect()` reads it. */
function topOf(locator: Locator): Promise<number> {
  return locator.evaluate((element) => element.getBoundingClientRect().top);
}

/** The question `inbox/live-row-above`'s write asks: words no row of the corpus holds, so its
 *  witness finds the row by them before each scheme's scan. */
const LIVE_QUESTION = "Hold the release until the late fix lands?";

/** The list element `inbox/live-row-above` saw before its write, kept on the page's window: a
 *  reload loses the window's value, and a list drawn again is another element. */
type LiveListMark = { reviewLiveList?: Element };

/** The band toggle `inbox/band-folded` folded on each page, by its accessible name: the state
 *  reads it off the page as it folds the band, and its witness reads it again before each
 *  scheme's scan. */
const foldedBands = new WeakMap<Page, string>();

/** The toggle of the band `inbox/band-folded` folded on `page`, while it reads folded. */
function foldedBandToggle(page: Page): Locator {
  const name = foldedBands.get(page);
  if (name === undefined) throw new Error("inbox/band-folded: no band was folded on this page");
  return inboxList(page).getByRole("button", { exact: true, expanded: false, name });
}

/** The question of the reviewer's ask on the OPS issue `e2e/workspace.ts` writes, a session's
 *  open question with no options, so its card answers in a text box. */
const ROTATION_QUESTION = "Rotate the token before or after the deploy?";

/** The draft `inbox/answer-box-with-text` types, which holds no `@`, `#` or `[[`, so no picker
 *  opens over it. */
const ANSWER_DRAFT = "After the deploy, once the new build is serving.";

/** The reading column's answer box. */
function answerBox(page: Page): Locator {
  return inboxPane(page).getByRole("textbox", { exact: true, name: "Your answer" });
}

/** The question of alice's ask block in the seeded spec (`e2e/workspace.ts`'s workflow issue, the
 *  seed's `issue`), a person's ask, which the Inbox lists for her to answer and its reading
 *  column draws inside that document: the card of the seeded issue, whose Recipients list a
 *  watcher of that issue joins (`ReviewWrites.issueWatcher`). */
const SIGN_IN_QUESTION = "Which sign-in path?";

/** Picks `row` of the Inbox list as the pointer does, by a click on its age, as `selectRow`
 *  (`e2e/inbox-pane.ts`) picks one by its id, which `ReviewSeed` does not hold. */
async function pickRow(row: Locator): Promise<void> {
  await row.locator("time").first().click();
  await expect(row).toHaveAttribute("data-inbox-selected", "true");
}

/** Picks the row of the ask whose words hold `words`, and waits for the reading column to draw
 *  that ask's card, found by the ask's id the row carries: the card of an ask block stands in
 *  its document under the question rather than around it. */
async function paneCardOf(page: Page, words: string): Promise<Locator> {
  const row = inboxList(page).locator("[data-inbox-row]").filter({ hasText: words });
  await pickRow(row);
  const askId = await row.getAttribute("data-inbox-row");
  const card = inboxPane(page).locator(`article[data-ask-card="${askId}"]`);
  await expect(card).toBeVisible();
  return card;
}

/** A card's asker control (`AskAsker.tsx`); its panel is portalled outside the card. */
const ASKER_TRIGGER = '[data-ask-card-row] button[data-control="panel-trigger"]';

/** The one asker popover open on the page, identified by the Recipients it contains. */
function askerPanel(page: Page): Locator {
  return page.getByRole("dialog").filter({
    has: page.getByRole("region", { exact: true, name: "Recipients" }),
  });
}

/** Opens the card's marked asker control and waits for its portalled popover. */
async function openAsker(card: Locator): Promise<void> {
  const trigger = card.locator(ASKER_TRIGGER);
  await pressTrigger(trigger);
  await expect(trigger).toHaveAttribute("aria-expanded", "true");
  await expect(askerPanel(card.page())).toBeVisible();
}

/** A session follower's Unfollow, in the portalled asker popover (`AskRecipients.tsx`). */
function askUnfollowButton(page: Page): Locator {
  return askerPanel(page)
    .getByRole("list", { exact: true, name: "Followers" })
    .getByRole("button", { exact: true, name: "Unfollow" })
    .first();
}

/** A subscriber's Unsubscribe, in that same popover. */
function askUnsubscribeButton(page: Page): Locator {
  return askerPanel(page)
    .getByRole("list", { name: /^Via (issue|document) subscription$/ })
    .getByRole("button", { exact: true, name: "Unsubscribe" })
    .first();
}

/** These controls live in the portalled popover, not under a card's container. Each container's
 *  state below presses its own asker before it presses one of these controls. */
const ASK_UNFOLLOW =
  '[role="dialog"] section[aria-label="Recipients"] ul[aria-label="Followers"] button[aria-haspopup="dialog"]';
const ASK_UNSUBSCRIBE =
  '[role="dialog"] section[aria-label="Recipients"] ul[aria-label^="Via "][aria-label$=" subscription"] button[aria-haspopup="dialog"]';

/** The split menu is portalled too; only its chevron stands in the card. */
const ASK_MENU_BUTTON = "button[data-ask-menu-button]";
const askMenuItemSelector = (item: MenuItemId) =>
  `[data-ask-menu] button[data-ask-menu-item="${item}"]`;

function askMenuItem(page: Page, item: MenuItemId): Locator {
  return page.locator(askMenuItemSelector(item));
}

function askMenu(page: Page): Locator {
  return page.getByRole("menu", { exact: true, name: "More actions" });
}

/** Checks the native menu mark before opening, just as `pressTrigger` checks dialog marks. */
async function openAskMenu(card: Locator): Promise<void> {
  const trigger = card.locator(ASK_MENU_BUTTON).first();
  await expect(trigger).toHaveAttribute("aria-haspopup", "menu");
  await trigger.click();
  await expect(trigger).toHaveAttribute("aria-expanded", "true");
  await expect(askMenu(card.page())).toBeVisible();
}

/** Opens Decline through the menuitem, which carries its own dialog mark. */
async function openAskDecline(card: Locator): Promise<void> {
  await openAskMenu(card);
  await pressTrigger(askMenuItem(card.page(), "decline"));
}

/** The container-specific card and any action needed to draw it (the drawer or change card). */
interface AskCardStateHost {
  readonly card: (page: Page) => Locator;
  readonly scope: string;
  readonly prefix?: string;
  readonly coversOn?: ReviewState["coversOn"];
  readonly enter?: (page: Page) => Promise<unknown>;
  readonly prepare?: ReviewState["prepare"];
}

const paneAskHost: AskCardStateHost = {
  card: (page) => inboxPane(page).locator("article[data-ask-card]").first(),
  scope: '[data-testid="inbox-pane"] article[data-ask-card]',
};

const drawerAskHost: AskCardStateHost = {
  card: (page) => inboxDrawer(page).locator("article[data-ask-card]").first(),
  coversOn: "every-route",
  enter: openInboxDrawer,
  prefix: "drawer-",
  scope: '[data-testid="inbox-drawer"] article[data-ask-card]',
};

/** The menu's Hand this question to… opens a PeoplePicker dialog. */
function handOnState(host: AskCardStateHost): ReviewState {
  return {
    covers: [askMenuItemSelector("hand-on")],
    coversOn: host.coversOn,
    focusInWitness: true,
    name: `${host.prefix ?? ""}hand-on-open`,
    open: async (page) => {
      await host.enter?.(page);
      await openAskMenu(host.card(page));
      await pressTrigger(askMenuItem(page, "hand-on"));
      await expect(page.locator('[data-ask-hand-on-person="alice"]')).toBeVisible();
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Hand this question to" }),
    opens: ["components/SplitButton.tsx", "components/PeoplePicker.tsx"],
    trigger: (page) => askMenuItem(page, "hand-on"),
  };
}

/** Each container opens its Decline dialog through More actions. */
function declineState(host: AskCardStateHost): ReviewState {
  return {
    covers: [askMenuItemSelector("decline")],
    coversOn: host.coversOn,
    name: `${host.prefix ?? ""}decline-open`,
    open: async (page) => {
      await host.enter?.(page);
      await openAskDecline(host.card(page));
    },
    opened: (page) =>
      host.card(page).getByRole("dialog", { exact: true, name: "Decline to answer" }),
    opens: ["components/SplitButton.tsx", "features/ask-body/DeclineControl.tsx"],
    trigger: (page) => askMenuItem(page, "decline"),
  };
}

/** The asker panel has two witnesses: Recipients, and a session's copy handles beside it.
 *  Each inventory state opens the panel through its marked PanelTrigger. */
function askerState(host: AskCardStateHost, name: string, handles = false): ReviewState {
  return {
    covers: [`${host.scope} ${ASKER_TRIGGER}`],
    coversOn: host.coversOn,
    focusInWitness: true,
    name,
    open: async (page) => {
      await host.enter?.(page);
      await openAsker(host.card(page));
    },
    opened: (page) =>
      handles
        ? askerPanel(page).filter({ has: page.getByRole("button", { name: /^Copy session ID/ }) })
        : askerPanel(page),
    opens: ["components/PanelTrigger.tsx"],
    prepare: host.prepare,
    trigger: (page) => host.card(page).locator(ASKER_TRIGGER),
  };
}

/** Unfollow and Unsubscribe open their confirmation inside the asker popover. */
function recipientRemovalState(
  host: AskCardStateHost,
  action: "unfollow" | "unsubscribe"
): ReviewState {
  const trigger = action === "unfollow" ? askUnfollowButton : askUnsubscribeButton;
  const label = action === "unfollow" ? "Unfollow" : "Unsubscribe";
  return {
    covers: [action === "unfollow" ? ASK_UNFOLLOW : ASK_UNSUBSCRIBE],
    coversOn: host.coversOn,
    name: `${host.prefix ?? ""}${action}-open`,
    open: async (page) => {
      await host.enter?.(page);
      await openAsker(host.card(page));
      await pressTrigger(trigger(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: label }),
    opens: ["components/PanelTrigger.tsx", "features/issue/UnsubscribeDialog.tsx"],
    prepare: host.prepare,
    trigger,
  };
}

/** Selects words inside the body, as `ask-card.ts`'s `selectWords` does. A decision block draws
 *  its question outside the body, so Define's menu reads an option's words there instead. This
 *  stays browser-only: `ask-card.ts` also imports the server's seed helpers. */
async function selectAskWords(card: Locator): Promise<string> {
  const text = card.locator("[data-ask-question], label:has([data-ask-option])").first();
  await expect(text).toBeVisible();
  await text.scrollIntoViewIfNeeded();
  return text.evaluate((root) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const found = /\S+(?:\s+\S+)?/u.exec(node.textContent ?? "");
      if (found === null) continue;
      const range = document.createRange();
      range.setStart(node, found.index);
      range.setEnd(node, found.index + found[0].length);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      return found[0].replace(/\s+/gu, " ");
    }
    throw new Error("the ask body holds no words to define");
  });
}

const REVIEW_DEFINITION = "The selected words identify the subject of this question.";
export const REVIEW_REWRITE_QUESTION = "Which sign-in path should the browser use?";
const REVIEW_REWRITTEN_QUESTION = "Which sign-in path should the browser use for this review?";

/** Words `ask-back-open` types into a card's box: a question, so an ask that offers no options
 *  puts them to the question-shaped choice, and with no `@`, `#` or `[[`, so no picker opens. */
export const REVIEW_QUESTION_BACK = "Which deploy window should this follow?";

/** The card's open question back, while its box holds the reader's words. An ask that offers
 *  options, with none picked, names its box for the question back and keeps its action at
 *  Ask back, which takes the words (`useAskCardMenu`'s `asksBack`); an ask that offers none holds
 *  Answer's question-shaped words in the choice whose first action is Ask back instead
 *  (`useAskAnswerForm`'s `questionChoice`). Both are the form's state, drawn whatever holds the
 *  focus: the action's name and enabled state, and the choice, change only with the words or a
 *  pick. */
function openQuestionBack(card: Locator): Locator {
  const page = card.page();
  const sendable = card
    .filter({
      has: page.getByRole("textbox", { exact: true, name: "Ask a question back" }),
    })
    .filter({
      has: page.locator('[data-ask-action]:not([aria-disabled="true"])').filter({
        hasText: /^Ask back$/u,
      }),
    });
  return sendable.or(
    card.getByRole("group", { exact: true, name: "Your answer reads as a question" })
  );
}

/** The settled definition, including a settled agent answer wherever Define asked a live session. */
function definedAsk(page: Page): Locator {
  return page.locator("[data-define-popover]").filter({ hasText: REVIEW_DEFINITION });
}

async function finishDefinition(
  page: Page,
  writes: ReviewWrites,
  response: Promise<Response>
): Promise<void> {
  const result = await response;
  expect(result.status()).toBe(201);
  const definition: { id: string } = await result.json();
  expect(typeof definition.id).toBe("string");
  await writes.finishAskDefinition(definition.id);
  await expect(definedAsk(page)).toBeVisible();
  await expect(definedAsk(page).getByRole("status")).toHaveCount(0);
}

/** The wording on screen: a plain card's question, or its decision block's content hole.
 *  Original replaces that hole with a question inside the card, so neither state reads hidden
 *  document text as evidence of what the reader sees. */
function displayedAskQuestion(card: Locator): Locator {
  return card
    .locator("[data-ask-question]:visible")
    .or(
      card
        .locator('xpath=ancestor::*[@data-proof-block-type="ask"][1]')
        .locator(":scope > [data-proof-block-content]:visible")
    );
}

/** Menu, successful Define, Ask back, and both settled rewrite views, once per card container.
 *  Dialog menuitems cover their own portalled buttons; the menu state covers only its chevron. */
function askCardActionStates(host: AskCardStateHost): readonly ReviewState[] {
  const { card, coversOn, enter, prefix = "", scope } = host;
  const rewritten = (page: Page, original: boolean) =>
    card(page).filter({
      has: page.locator(
        `button[data-ask-rewrite="${original ? "original" : "rewritten"}"][aria-pressed="${original}"]`
      ),
    });
  return [
    {
      covers: [`${scope} ${ASK_MENU_BUTTON}`],
      coversOn,
      focusInWitness: true,
      name: `${prefix}menu-open`,
      open: async (page) => {
        await enter?.(page);
        await openAskMenu(card(page));
      },
      opened: askMenu,
      opens: ["components/SplitButton.tsx"],
    },
    {
      covers: [askMenuItemSelector("define")],
      coversOn,
      name: `${prefix}define-open`,
      open: async (page, { seed, writes }) => {
        await enter?.(page);
        await card(page).locator(ASK_MENU_BUTTON).first().focus();
        const words = await selectAskWords(card(page));
        await writes.prepareAskDefinition(
          words,
          REVIEW_DEFINITION,
          `dispatch://${seed.issue}/spec`
        );
        await openAskMenu(card(page));
        const response = page.waitForResponse(
          (result) =>
            result.request().method() === "POST" &&
            new URL(result.url()).pathname === "/api/v1/definitions"
        );
        await pressTrigger(askMenuItem(page, "define"));
        await finishDefinition(page, writes, response);
      },
      opened: definedAsk,
      opens: ["components/SplitButton.tsx", "features/inbox/DefinePopover.tsx"],
      trigger: (page) => askMenuItem(page, "define"),
    },
    {
      covers: {
        none: "Typed words open it, and on an ask with no options Answer's press of them: the split button's action, which no opener mark carries.",
      },
      coversOn,
      // The question back is the form's state: moving the focus leaves it open.
      focusInWitness: true,
      name: `${prefix}ask-back-open`,
      open: async (page) => {
        await enter?.(page);
        const root = card(page);
        const field = root.locator("[data-ask-answer]");
        const action = root.locator("[data-ask-action]");
        // The action reads Ask back on an ask that offers options while none is picked, and
        // Answer on one that offers none (`useAskCardMenu`'s `asksBack`).
        const offers = await settledState(`${prefix}ask-back-open: the card's action`, [
          ["options", action.filter({ hasText: /^Ask back$/u })],
          ["no options", action.filter({ hasText: /^Answer$/u })],
        ]);
        await field.fill(REVIEW_QUESTION_BACK);
        await expect(field).toHaveValue(REVIEW_QUESTION_BACK);
        if (offers === "no options") {
          await action.click();
          await expect(
            root.getByRole("button", { exact: true, name: "Ask back instead" })
          ).toBeFocused();
        } else {
          await expect(field).toBeFocused();
        }
        await expect(openQuestionBack(root)).toBeVisible();
      },
      opened: (page) => openQuestionBack(card(page)),
      opens: [],
    },
    ...[false, true].map(
      (original): ReviewState => ({
        covers: {
          none: "Rewrite and its Rewritten/Original toggle change the wording in place and carry no popup mark.",
        },
        coversOn,
        name: `${prefix}${original ? "original" : "rewritten"}-view`,
        open: async (page, { writes }) => {
          await enter?.(page);
          const root = card(page);
          // AskCard.tsx renders its article with the ask's fixed id.
          // WaitingList.tsx's li never gains that attribute, so null is final there.
          const cardId = await root.getAttribute("data-ask-card");
          // WaitingList.tsx keys each question li by its ask id, fixing its test id at creation.
          const dashboardTestId = cardId === null ? await root.getAttribute("data-testid") : null;
          const askId = cardId ?? dashboardTestId?.replace(/^dashboard-item-question-/u, "");
          expect(askId).toBeTruthy();
          const wording = await writes.prepareAskRewrite(askId ?? "");
          await openAskMenu(root);
          await askMenuItem(page, "rewrite").click();
          await writes.finishAskRewrite(askId ?? "");
          const badge = root.locator('[data-ask-rewrite="rewritten"]');
          await expect(badge).toHaveAttribute("aria-pressed", "false");
          await expect(displayedAskQuestion(root)).toBeVisible();
          await expect(displayedAskQuestion(root)).toContainText(wording.rewritten);
          await badge.click();
          await expect(displayedAskQuestion(root)).toBeVisible();
          await expect(displayedAskQuestion(root)).toContainText(wording.original);
          if (!original) {
            await root.locator('[data-ask-rewrite="original"]').click();
            await expect(displayedAskQuestion(root)).toBeVisible();
            await expect(displayedAskQuestion(root)).toContainText(wording.rewritten);
          }
        },
        opened: (page) => rewritten(page, original),
        opens: ["components/SplitButton.tsx"],
      })
    ),
  ];
}

/** The piece of a selector that matches a field the reference picker opens in
 *  (`pickerFieldSelector`), which every reference field below holds. */
const REFERENCES_FIELD = pickerFieldSelector(PICKER.references);

/** The reading column's answer/question-back field (`AskBody.tsx`, `MentionField.tsx`), whose
 *  accessible name follows the current pick while `data-ask-answer` keeps its ownership. */
const PANE_ANSWER_FIELD = `[data-testid="inbox-pane"] textarea[data-ask-answer]${REFERENCES_FIELD}`;

/** The note field of the decline dialog the reading column's card draws in place
 *  (`DeclineControl.tsx`, `MentionField.tsx`). */
const PANE_DECLINE_NOTE_FIELD = `[data-testid="inbox-pane"] [role="dialog"][aria-label="Decline to answer"] textarea${REFERENCES_FIELD}`;

/** The reply box of the thread the reading column draws for a Reply row (`ThreadBody.tsx`,
 *  `MentionComposer.tsx`'s inline box, named "Reply"). */
const PANE_THREAD_REPLY_FIELD = `[data-testid="inbox-pane"] [data-inbox-thread] textarea[aria-label="Reply"]${REFERENCES_FIELD}`;

/** The composer of the thread the reading column draws for an Agent row, a message the reader
 *  sent a session (`ThreadBody.tsx`'s `AgentThreadBody`, `AgentMessageComposer.tsx`). */
const PANE_AGENT_THREAD_FIELD = `[data-testid="inbox-pane"] [data-inbox-agent-composer] textarea${REFERENCES_FIELD}`;

/** The reading column head's pickers, its Priority and its Snooze (`ReadingPaneHead.tsx`). */
const PANE_HEAD_PICKER = '[data-testid="inbox-pane"] > header button[aria-haspopup="listbox"]';

/** The Inbox page's control row (`Inbox.tsx`, `ControlRow`): its search box, its Filter and its
 *  View. The drawer draws another, `project-issues`'s. */
function inboxControlRow(page: Page): Locator {
  return page.locator('#main-content [data-control="control-row"]');
}

/** The Inbox page's one Filter (`Inbox.tsx`, `PanelTrigger`), carrying `aria-haspopup="dialog"`. */
function inboxFilterButton(page: Page): Locator {
  return inboxControlRow(page).locator('button[data-control="panel-trigger"]');
}

/** The View item among More's items, where a control row that sets the narrow display rule
 *  (`narrowDisplayInMore`: the Inbox's and its drawer's) holds its display menu below 640 px of its
 *  width (`ControlRow`, `MoreMenu.tsx`). More's panel stands on the page's body
 *  (`AnchoredPanel`), so the item is found under the menu and not under the row. */
const MORE_VIEW_ITEM = '[role="menu"][aria-label="More"] button[data-control="display-menu"]';

/** The open menu of a control row's More (`MoreMenu.tsx`), on the page's body. */
function moreMenu(page: Page): Locator {
  return page.getByRole("menu", { exact: true, name: "More" });
}

/** The Inbox page's View (`Inbox.tsx`, `DisplayMenu`), carrying `aria-haspopup="dialog"`: in the
 *  row's line where the row is 640 px wide or wider, else among its More's items
 *  (`MORE_VIEW_ITEM`), which `displayTrigger` (`e2e/filters.ts`) opens first. */
function inboxViewButton(page: Page): Locator {
  return inboxControlRow(page)
    .locator('button[data-control="display-menu"]')
    .or(page.locator(MORE_VIEW_ITEM));
}

/** The Inbox page's More (`MoreMenu.tsx`, a `PanelTrigger` carrying `aria-haspopup="dialog"`),
 *  drawn while it holds an item: Mark all read while a row is unread, and the View below 640 px
 *  of the row's width. */
function inboxMoreButton(page: Page): Locator {
  return control(inboxControlRow(page), CONTROL.moreMenu);
}

/** The Inbox page's New message (`Inbox.tsx`'s main action, `BarAction`), carrying
 *  `aria-haspopup="dialog"`: its words, or below 640 px of the row's width its glyph alone,
 *  named by them. */
function inboxNewMessageButton(page: Page): Locator {
  return inboxControlRow(page).getByRole("button", { exact: true, name: "New message" });
}

/** The compose dialog New message opens (`ComposeDialog.tsx`). */
function composeDialog(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: "New message" });
}

/** The action `label` of the control row inside `scope`: its button in the row's line, else its
 *  item among More's items, which this opens first, since below 640 px of the row's width every
 *  action moves there (`ControlRow`), as `barAction` (`e2e/filters.ts`) finds one page-wide. */
async function barActionIn(scope: Locator, label: string): Promise<Locator> {
  const row = controlRow(scope);
  const button = row.getByRole("button", { exact: true, name: label });
  const more = control(row, CONTROL.moreMenu);
  const place = await settledState(`the row's ${label}`, [
    ["line", button],
    ["More", more],
  ]);
  if (place === "line") return button;
  await pressTrigger(more);
  return moreMenu(scope.page()).getByRole("menuitem", { exact: true, name: label });
}

/** Opens the shortcut list with `?` from a focus outside every field, which would take the key
 *  as typed text: the Agents page's search field, the live view's message box. */
async function shortcutsFromNoField(page: Page): Promise<void> {
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  await page.keyboard.press("?");
}

/** The shortcut list as the agent workspace draws it, with its "Agent workspace" section, the
 *  workspace's keys (`ShortcutHelp.tsx`, `MountedLiveViews.tsx`, `OpenAgentsColumn.tsx`). */
function workspaceShortcuts(page: Page): Locator {
  return page
    .getByRole("dialog", { exact: true, name: "Keyboard shortcuts" })
    .filter({ has: page.getByRole("region", { exact: true, name: "Agent workspace" }) });
}

/** Every field of an open Inbox Filter panel (`Inbox.tsx`): the one `MultiSelect`, each named
 *  "Filter by …", in the panel `PanelTrigger` portals to the body, on the page and in the drawer
 *  alike. */
const INBOX_FILTER_FIELD =
  '[role="dialog"][aria-label="Filter"] button[aria-haspopup="listbox"][aria-label^="Filter by "]';

/** The rail's Search button (`app.tsx`, `RailButton`). Its `aria-keyshortcuts` names the one key
 *  that opens the palette on the reader's platform, `Meta+K` on a Mac and `Control+K` elsewhere,
 *  so the selector matches its end, which either platform's value holds; the rail's other
 *  shortcut, New issue's, is `C`. */
const RAIL_SEARCH_BUTTON = '[data-testid="app-shell"] aside button[aria-keyshortcuts$="+K"]';

/** The Search palette (`SearchPalette.tsx`) opened from the rail's Search button (`app.tsx`,
 *  `RailButton`). The state covers that button and the palette's own combobox input, expanded
 *  while the palette shows rows rather than opening a second popup; `coversOn` names the pages
 *  whose palette is this one. */
function searchOpenState(shared: Pick<ReviewState, "coversOn"> = {}): ReviewState {
  return {
    covers: [
      RAIL_SEARCH_BUTTON,
      '[role="dialog"][aria-label="Search"] input[role="combobox"][aria-controls="search-results"]',
    ],
    ...shared,
    name: "search-open",
    ...pressing(railSearchButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Search" }),
    opens: ["features/search/SearchPalette.tsx"],
  };
}

/** The shortcut list (`ShortcutHelp.tsx`) opened with the `?` key (`app.tsx`), which presses no
 *  element the opener inventory reads. `coversOn` names the pages whose list is this one; a page
 *  whose list differs from the generic one names its own `open` and witness. */
function shortcutsOpenState(
  own: Partial<Pick<ReviewState, "coversOn" | "open" | "opened">> = {}
): ReviewState {
  return {
    covers: {
      none: "Opened with the `?` key (`app.tsx`), which presses no element the opener inventory reads.",
    },
    name: "shortcuts-open",
    open: async (page) => {
      await page.keyboard.press("?");
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Keyboard shortcuts" }),
    opens: ["features/shell/ShortcutHelp.tsx"],
    ...own,
  };
}

/** The Inbox page's states: a live row landing above the reader's, a folded band, the reading
 *  column open and an answer box with text, then the control row's, the reading column's ask
 *  card's and its fields', and the palette and shortcut list as the Inbox draws them. */
const inboxStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    covers: {
      none: "Opened by a server write: an ask that arrives over the live socket, which no element of the page presses.",
    },
    name: "live-row-above",
    // The reader's row, then the write, then the row it lands: above the reader's, in the same
    // list element of the same document, with the reader's row still the selected one.
    open: async (page, { writes }) => {
      const reading = selectedRow(page);
      await expect(reading).toBeVisible();
      const readingId = await reading.getAttribute("data-inbox-row");
      await inboxList(page).evaluate((list) => {
        (window as unknown as LiveListMark).reviewLiveList = list;
      });
      const { askId } = await writes.askAboveTheCorpus(LIVE_QUESTION);
      const arrived = inboxRow(page, askId);
      await expect(arrived).toBeAttached();
      await expect
        .poll(async () => (await topOf(arrived)) < (await topOf(selectedRow(page))), {
          message: "the live row lands above the reader's row",
        })
        .toBe(true);
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", readingId ?? "");
      await expect
        .poll(
          () =>
            inboxList(page).evaluate(
              (list) => (window as unknown as LiveListMark).reviewLiveList === list
            ),
          { message: "the Inbox list the live row landed in is the one the reader read" }
        )
        .toBe(true);
    },
    opened: (page) =>
      inboxList(page).locator("[data-inbox-row]").filter({ hasText: LIVE_QUESTION }),
    opens: [],
  },
  {
    // Every band toggle of the list is the one `DisclosureToggle` `InboxGroups.tsx` draws over
    // each band, so folding one stands for each.
    covers: ['[data-testid="inbox-list"] h2 button[aria-expanded]'],
    name: "band-folded",
    // The first open band, read by its toggle's name and by the band its rows carry
    // (`data-inbox-group`); Enter on that toggle folds it, and its rows leave the list.
    open: async (page) => {
      const toggle = inboxList(page).locator('h2 button[aria-expanded="true"]').first();
      await expect(toggle).toBeVisible();
      const name = ((await toggle.textContent()) ?? "").trim();
      const band = await toggle.evaluate(
        (button) => button.closest("li")?.nextElementSibling?.getAttribute("data-inbox-group") ?? ""
      );
      const rows = inboxList(page).locator(`[data-inbox-group="${band}"]`);
      await expect(
        rows.first(),
        `the band ${name} draws its rows before it is folded`
      ).toBeVisible();
      foldedBands.set(page, name);
      await inboxList(page).getByRole("button", { exact: true, name }).press("Enter");
      await expect(foldedBandToggle(page)).toBeVisible();
      await expect(rows).toHaveCount(0);
    },
    opened: foldedBandToggle,
    opens: [],
  },
  {
    covers: {
      none: "Opened with the keys j and l, which move the selection and the focus and press no element.",
    },
    focusInWitness: true,
    name: "reading-pane-open",
    // `j` selects the next row, which the column then shows (the address names what it shows,
    // `?item=`), and `l` hands the column's scroller the focus.
    open: async (page) => {
      const before = await selectedRow(page).getAttribute("data-inbox-row");
      await page.keyboard.press("j");
      await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", before ?? "");
      const moved = (await selectedRow(page).getAttribute("data-inbox-row")) ?? "";
      await expect
        .poll(() => new URL(page.url()).searchParams.get("item"), {
          message: "the reading column shows the row j selected",
        })
        .toBe(moved);
      await page.keyboard.press("l");
      await expect(paneScroller(page)).toBeFocused();
    },
    // Moving focus does not close the pane.
    opened: paneScroller,
    opens: [],
  },
  {
    covers: {
      none: "Opened with a click on a row, Enter and typed text, none of which presses an opener.",
    },
    focusInWitness: true,
    name: "answer-box-with-text",
    // The row is picked by its words, as `selectRow` (`e2e/inbox-pane.ts`) picks one by its id: a
    // click on its age. Enter then puts the focus in the column's answer box.
    open: async (page) => {
      await paneCardOf(page, ROTATION_QUESTION);
      await page.keyboard.press("Enter");
      await expect(answerBox(page)).toBeFocused();
      await page.keyboard.type(ANSWER_DRAFT);
      await expect(answerBox(page)).toHaveValue(ANSWER_DRAFT);
    },
    // useAskAnswerForm keeps this draft by ask ID, independent of focus.
    // MentionField blur closes the picker, not the form.
    opened: answerBox,
    opens: [],
  },

  // --- The control row (`Inbox.tsx`, `ControlRow`) ---
  {
    // The row's one Filter (`PanelTrigger`), whose panel holds the five fields.
    covers: ['#main-content [data-control="control-row"] button[data-control="panel-trigger"]'],
    name: "filter-open",
    ...pressing(inboxFilterButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Filter" }),
    opens: ["components/PanelTrigger.tsx"],
  },
  multiSelectState({
    // Every field of the open Filter panel (Type, Urgency, Priority, Project, Assignee) is the
    // same `MultiSelect` (`Inbox.tsx`'s `renderFilterControls`).
    covers: [INBOX_FILTER_FIELD],
    name: "filter-picker-open",
    open: async (page) => {
      await pressTrigger(inboxFilterButton(page));
      const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
      await expect(panel).toBeVisible();
      await openMultiSelect(page, page.locator(INBOX_FILTER_FIELD).first());
    },
  }),
  {
    // The row's one View (`DisplayMenu`): in the row's line from 640 px of its width, else the
    // same trigger as an item of its More (`MoreMenu.tsx`).
    covers: [
      '#main-content [data-control="control-row"] button[data-control="display-menu"]',
      MORE_VIEW_ITEM,
    ],
    name: "view-menu-open",
    open: async (page) => {
      await pressTrigger(await displayTrigger(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "View" }),
    opens: ["components/PanelTrigger.tsx"],
    trigger: inboxViewButton,
  },
  {
    // The row's one More (`MoreMenu.tsx`): Mark all read while a row is unread, and the View below
    // 640 px of the row's width.
    covers: ['#main-content [data-control="control-row"] button[data-control="more-menu"]'],
    name: "more-open",
    ...pressing(inboxMoreButton),
    opened: moreMenu,
    opens: ["components/PanelTrigger.tsx", "components/MoreMenu.tsx"],
  },
  {
    // The row's main action, New message (`Inbox.tsx`, `BarAction`), the one action of the row
    // that opens a dialog. The dialog's Recipients list is the same as the drawer's, which
    // `project-issues/drawer-compose-recipients-open` opens.
    covers: [
      '#main-content [data-control="control-row"] button[data-control="bar-action"][aria-haspopup="dialog"]',
    ],
    name: "compose-open",
    ...pressing(inboxNewMessageButton),
    opened: composeDialog,
    opens: ["features/inbox/ComposeDialog.tsx"],
  },

  // --- The reading column's head (`ReadingPaneHead.tsx`) ---
  multiSelectState({
    // The head's Priority (`PriorityControl.tsx`) and Snooze (`SnoozeControl.tsx`): each the
    // one `MultiSelect`, a single pick.
    covers: [PANE_HEAD_PICKER],
    name: "pane-head-picker-open",
    // The Priority of the question the column shows at settle.
    open: async (page) => {
      await openMultiSelect(page, page.locator(PANE_HEAD_PICKER).first());
    },
  }),

  // --- The reading column's ask card (`AskCard.tsx`, `AskBody.tsx`, `AskRecipients.tsx`) ---
  ...askCardActionStates(paneAskHost),
  askerState(paneAskHost, "recipients-open"),
  handOnState(paneAskHost),
  askerState(
    { ...paneAskHost, enter: (page) => paneCardOf(page, ROTATION_QUESTION) },
    "askers-open",
    true
  ),
  declineState(paneAskHost),
  {
    covers: [ASK_UNFOLLOW],
    name: "unfollow-open",
    open: async (page) => {
      await openAsker(await paneCardOf(page, ROTATION_QUESTION));
      await pressTrigger(askUnfollowButton(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Unfollow" }),
    opens: ["components/PanelTrigger.tsx", "features/issue/UnsubscribeDialog.tsx"],
    trigger: askUnfollowButton,
  },
  {
    covers: [ASK_UNSUBSCRIBE],
    name: "unsubscribe-open",
    open: async (page) => {
      await openAsker(await paneCardOf(page, SIGN_IN_QUESTION));
      await pressTrigger(askUnsubscribeButton(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Unsubscribe" }),
    opens: ["components/PanelTrigger.tsx", "features/issue/UnsubscribeDialog.tsx"],
    prepare: (writes, seed) => writes.issueWatcher(seed),
    trigger: askUnsubscribeButton,
  },

  // --- The reading column's reference pickers ---
  referencePickerState({
    // Every ask card's answer field in the reading column (`AskBody.tsx`, `MentionField.tsx`).
    field: PANE_ANSWER_FIELD,
    name: "answer-ref-picker-open",
    // On the card the column shows at settle.
    open: async (page) => {
      await openRefPickerByTyping(page.locator(PANE_ANSWER_FIELD).first());
    },
  }),
  referencePickerState({
    // The decline dialog's note field in the reading column (`DeclineControl.tsx`,
    // `MentionField.tsx`).
    field: PANE_DECLINE_NOTE_FIELD,
    name: "decline-ref-picker-open",
    open: async (page) => {
      await openAskDecline(inboxPane(page).locator("article[data-ask-card]").first());
      await openRefPickerByTyping(page.locator(PANE_DECLINE_NOTE_FIELD));
    },
  }),
  referencePickerState({
    // Every Reply row's thread reply box in the reading column (`ThreadBody.tsx`,
    // `MentionComposer.tsx`).
    field: PANE_THREAD_REPLY_FIELD,
    name: "thread-reply-ref-picker-open",
    // The corpus's first Reply row.
    open: async (page) => {
      await pickRow(inboxList(page).locator('[data-inbox-row^="reply:"]').first());
      await openRefPickerByTyping(page.locator(PANE_THREAD_REPLY_FIELD).first());
    },
  }),
  referencePickerState({
    // Every Agent row's thread composer in the reading column, the message box of the session the
    // reader wrote to (`ThreadBody.tsx`'s `AgentThreadBody`, `AgentMessageComposer.tsx`): another
    // component than a Reply row's inline reply box, so a state of its own.
    field: PANE_AGENT_THREAD_FIELD,
    name: "agent-thread-reply-ref-picker-open",
    // The corpus's first Agent row, a message alice sent a session, which answered it.
    open: async (page) => {
      await pickRow(inboxList(page).locator('[data-inbox-row^="agent:"]').first());
      await openRefPickerByTyping(page.locator(PANE_AGENT_THREAD_FIELD).first());
    },
  }),

  // --- The palette and the shortcut list as the Inbox draws them ---
  searchOpenState(),
  shortcutsOpenState(),
];

/** The issue header's approval chip once an approval is requested (`ApprovalChip.tsx`,
 *  `IssueHeader.tsx`). */
function specApprovalChip(page: Page): Locator {
  return page
    .getByTestId("issue-state")
    .getByRole("button", { exact: true, name: "Awaiting approval" });
}

/** The issue header's "Request changes", drawn beside its approval chip once an approval is
 *  requested (`ApprovalChip.tsx`, `IssueHeader.tsx`). */
function requestChangesButton(page: Page): Locator {
  return page
    .getByTestId("issue-state")
    .getByRole("button", { exact: true, name: "Request changes" });
}

/** The Spec toolbar's "Name version" trigger (`SpecToolbar.tsx`, visible text "Name"). */
function specNameVersionButton(page: Page): Locator {
  return page.getByRole("button", { exact: true, name: "Name version" });
}

/** The Spec tab margin's decision card (`margin/DecisionCard.tsx`). */
function marginDecisionCard(page: Page): Locator {
  return page.locator('#review-margin article[data-margin-item][aria-label^="Decision: "]').first();
}

/** The Change toggle of the Spec tab margin's decision card (`DecisionCard.tsx`). */
function marginDecisionChangeButton(page: Page): Locator {
  return marginDecisionCard(page).getByRole("button", { exact: true, name: "Change" });
}

/** The ask card hosted inside a decision block of the document editor (`AskBlockCard.tsx`). */
function docAskCard(page: Page): Locator {
  return page
    .locator('article[aria-label="Document"] [data-dispatch-ask-block] article[data-ask-card]')
    .first();
}

/** The other issue document tabs whose shortcut list and embedded document ask block are the same
 *  as `issue-spec`'s. */
const OTHER_DOCUMENT_TABS: readonly string[] = [
  "issue-artifact",
  "issue-plan",
  "issue-verification",
];

const docAskHost: AskCardStateHost = {
  card: docAskCard,
  coversOn: OTHER_DOCUMENT_TABS,
  prefix: "doc-",
  scope: 'article[aria-label="Document"] [data-dispatch-ask-block] article[data-ask-card]',
};

/** The other issue document tabs whose document editor reference picker `issue-spec`'s
 *  `editor-ref-picker-open` covers (`issue-artifact` names its own `editor-ref-picker-open`). */
const SPEC_EDITOR_TABS: readonly string[] = ["issue-plan", "issue-verification"];

/** The document editor's contenteditable field (`ProofDocument.tsx`, `DocumentRefPicker.tsx`). */
const DOCUMENT_EDITOR_FIELD = `article[aria-label="Document"] [role="textbox"][aria-label="Document editor"]${REFERENCES_FIELD}`;

/** The document editor's one block control (`@legion/proof-editor`'s `outliner-controls.ts`): a
 *  button the editor draws beside the document, outside the editable. It serves the block under
 *  the pointer, else the editor's caret block while the editable or the control holds the focus
 *  or, in a document that takes no edit, while the page's selection is inside the document: in
 *  the Inbox's reading column a focused box of the question's card inside the document is enough
 *  to draw it. Beside a heading whose section holds more than the heading, or a list item that
 *  holds more than its first block, it is that block's fold, "Fold block" or "Unfold block" with
 *  `aria-expanded`, which this names. Beside any other block of a document that takes edits it is
 *  "Move block", with no `aria-expanded`, which the opener inventory does not read; a document
 *  that takes no edit draws it only as a fold. */
const DOCUMENT_BLOCK_FOLD =
  'article[aria-label="Document"] .proof-outline-controls > button[aria-expanded]';

/** The entries other than `issue-spec` whose pages draw a document through `ProofDocument`, and so
 *  draw its editor's block control (`DOCUMENT_BLOCK_FOLD`) the same: the other issue document
 *  tabs, the project document's page, and the Inbox, whose reading column draws the live document
 *  of a question written as a decision block, or of a thread in a document (`PaneDocument.tsx`).
 *  The state is named on `issue-spec`, which draws fixed or sticky parts of its own, as every page
 *  it covers but the Inbox does (`ownFixedParts`). */
const BLOCK_FOLD_DOCUMENTS: readonly string[] = [
  ...OTHER_DOCUMENT_TABS,
  "inbox",
  "project-document",
];

/** The reason field of the Request changes dialog (`ApprovalChip.tsx`, `MentionField.tsx`). */
const REQUEST_CHANGES_REASON_FIELD = `[role="dialog"][aria-label="Request changes"] textarea[aria-label="Reason"]${REFERENCES_FIELD}`;

/** The Change form's field in the Spec tab's margin decision card (`margin/DecisionCard.tsx`,
 *  `DecisionCard.tsx`, `MentionField.tsx`). */
const MARGIN_DECISION_CHANGE_FIELD = `#review-margin article[data-margin-item][aria-label^="Decision: "] form[aria-label^="Change "] textarea${REFERENCES_FIELD}`;

/** The answer/question-back field of an editor ask block (`AskBlockCard.tsx`). */
const DOC_ANSWER_FIELD = `article[aria-label="Document"] [data-dispatch-ask-block] article[data-ask-card] textarea[data-ask-answer]${REFERENCES_FIELD}`;

/** The note field of the decline dialog drawn in place inside a document editor ask block card
 *  (`AskBlockCard.tsx`, `DeclineControl.tsx`). */
const DOC_DECLINE_NOTE_FIELD = `article[aria-label="Document"] [data-dispatch-ask-block] [role="dialog"][aria-label="Decline to answer"] textarea${REFERENCES_FIELD}`;

/** The words of the spec block the seeded decision shaped (`e2e/review-seed.ts`), which its
 *  card in the margin names once the reference graph has answered. */
const SHAPED_BLOCK_WORDS = "One command, a seeded corpus, a signed-in browser.";

/** The heading of the seeded spec (`e2e/workspace.ts`'s workflow issue), whose section holds the
 *  paragraph `SHAPED_BLOCK_WORDS` and the decision block after it, to the document's end. */
const SPEC_HEADING = "Local testing workflow";

/** The spec's heading while the editor folds its section: a block after it carries the mark the
 *  fold puts on each block it hides, beside `hidden="until-found"` (`data-outline-hidden`,
 *  `OUTLINE_HIDDEN_ATTR` in `@legion/proof-editor`'s `fold-anchor.ts`). The section runs to the
 *  document's end, so any hidden block after the heading is one its fold hides. */
function foldedSpecHeading(page: Page): Locator {
  return page
    .getByRole("article", { exact: true, name: "Document" })
    .getByRole("heading", { level: 1, name: SPEC_HEADING })
    .and(page.locator("h1:has(~ [data-outline-hidden])"));
}

/** The Spec tab's states: its version list, its header's Request changes and reviews, its
 *  margin's askers and the margin shown again, its toolbar Name version, picture lightbox, its
 *  document editor's block fold, margin decision card, document-tabs shortcut list, ask block
 *  card, and each reference picker it hosts. */
const issueSpecStates: readonly [ReviewState, ...ReviewState[]] = [
  multiSelectState({
    // The Spec toolbar's one version list in the tab row (`SpecToolbar.tsx`, `MultiSelect`).
    covers: ['[data-testid="issue-tabs"] button[aria-haspopup="listbox"]'],
    name: "version-picker-open",
    open: async (page) => {
      await openMultiSelect(
        page,
        page.getByTestId("issue-tabs").locator('button[aria-haspopup="listbox"]')
      );
    },
  }),
  {
    // The header's Request changes: the dialog trigger that follows the approval chip, itself a
    // dialog trigger (of "Reviews", `issue-spec/header-reviews-open`), among the chip's buttons.
    covers: [
      '[data-testid="issue-state"] button[aria-haspopup="dialog"] ~ button[aria-haspopup="dialog"]',
    ],
    name: "request-changes-open",
    // The request is data that arrives: the header draws the chip and its actions once the
    // approval is requested. The dialog is left open with nothing submitted.
    open: async (page, { seed, writes }) => {
      await writes.requestSpecApproval(seed.issue);
      await expect(requestChangesButton(page)).toBeVisible();
      await pressTrigger(requestChangesButton(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Request changes" }),
    opens: ["features/doc/ApprovalChip.tsx"],
    trigger: requestChangesButton,
  },
  {
    // The header's approval chip ("Awaiting approval"), the first child inside ApprovalChip's
    // wrapper in `issue-state`, which opens the Reviews dialog (`ApprovalChip.tsx`).
    covers: ['[data-testid="issue-state"] > div > button[aria-haspopup="dialog"]:first-child'],
    name: "header-reviews-open",
    // The request is data that arrives: the header draws the chip once the approval is requested.
    open: async (page, { seed, writes }) => {
      await writes.requestSpecApproval(seed.issue);
      await expect(specApprovalChip(page)).toBeVisible();
      await pressTrigger(specApprovalChip(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Reviews" }),
    opens: ["features/doc/ApprovalChip.tsx"],
    trigger: specApprovalChip,
  },
  {
    // The approval request supplies a session asker beside the person's existing margin ask.
    covers: [`#review-margin ${ASKER_TRIGGER}`],
    focusInWitness: true,
    name: "margin-askers-open",
    open: async (page, { seed, writes }) => {
      await writes.requestSpecApproval(seed.issue);
      await pressTrigger(issueMargin(page).locator(ASKER_TRIGGER).filter({ hasText: "Planner" }));
    },
    opened: (page) =>
      askerPanel(page).filter({ has: page.getByRole("button", { name: /^Copy session ID/ }) }),
    opens: ["components/PanelTrigger.tsx"],
    trigger: (page) => issueMargin(page).locator(ASKER_TRIGGER).filter({ hasText: "Planner" }),
  },
  {
    covers: [
      'button[aria-label="Hide margin"]',
      '[data-testid="margin-rail"] button[aria-label="Show margin"]',
    ],
    name: "margin-open",
    // Hidden, then shown again: the margin drawn anew with the Spec tab's own Decisions card.
    open: async (page) => {
      await page.getByRole("button", { exact: true, name: "Hide margin" }).click();
      await expect(
        page.getByRole("complementary", { exact: true, name: "Review margin" })
      ).toBeHidden();
      await page
        .getByTestId("margin-rail")
        .getByRole("button", { exact: true, name: "Show margin" })
        .click();
    },
    opened: (page) =>
      page
        .getByRole("complementary", { exact: true, name: "Review margin" })
        .locator("[data-margin-item] [data-decision-statements]")
        .getByText(SHAPED_BLOCK_WORDS),
    opens: [],
  },
  {
    // The Spec toolbar's "Name version" trigger (`SpecToolbar.tsx`, visible text "Name").
    covers: ['button[aria-haspopup="dialog"][aria-label="Name version"]'],
    name: "name-version-open",
    ...pressing(specNameVersionButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Name this version" }),
    opens: ["features/doc/NameVersionDialog.tsx"],
  },
  {
    covers: {
      none: "Opened by a plain click on a picture inside the document editor (`picture-view.ts`), which carries no ARIA popup attribute.",
    },
    name: "picture-open",
    open: async (page) => {
      const picture = page
        .getByRole("textbox", { name: "Document editor" })
        .getByRole("img", { exact: true, name: "shot.png" });
      await expect(picture).toBeVisible();
      await expect
        .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth), {
          message: "the spec's picture has loaded its pixels before opening the lightbox",
        })
        .toBeGreaterThan(0);
      await picture.click();
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "shot.png" }),
    opens: ["features/refs/picture-lightbox.ts"],
    prepare: (writes, seed) => writes.specPicture(seed),
  },
  {
    // The document editor's block control (`DOCUMENT_BLOCK_FOLD`) as the fold of the spec's
    // heading. It is one control of the editor `ProofDocument` draws, so each page of
    // `BLOCK_FOLD_DOCUMENTS` draws it the same.
    covers: [DOCUMENT_BLOCK_FOLD],
    coversOn: BLOCK_FOLD_DOCUMENTS,
    name: "block-folded",
    // A click on the heading puts the caret and the pointer on it, so the control serves the
    // heading, and no caret stands inside the section: a fold that would hide the caret opens
    // again. The control's press folds the section, which the control then reads as folded: the
    // heading stays, and the paragraph and the decision block under it are hidden until found.
    open: async (page) => {
      const spec = page.getByRole("article", { exact: true, name: "Document" });
      const heading = spec.getByRole("heading", { level: 1, name: SPEC_HEADING });
      await expect(heading).toBeVisible();
      await heading.click();
      const fold = page.locator(DOCUMENT_BLOCK_FOLD);
      await expect(fold).toBeVisible();
      await expect(fold).toHaveAccessibleName("Fold block");
      await expect(fold).toHaveAttribute("aria-expanded", "true");
      await fold.click();
      await expect(fold).toHaveAccessibleName("Unfold block");
      await expect(fold).toHaveAttribute("aria-expanded", "false");
      await expect(spec.getByText(SHAPED_BLOCK_WORDS)).toBeHidden();
      await expect(docAskCard(page)).toBeHidden();
    },
    // The fold is the editor's own state, not the focus's or the pointer's: Tab moves neither the
    // caret into the section nor the fold, so the folded heading stays drawn.
    opened: foldedSpecHeading,
    opens: [],
  },
  {
    // Every decision card's "Change" toggle in the Spec tab's margin (`margin/DecisionCard.tsx`,
    // `DecisionCard.tsx`).
    covers: [
      '#review-margin article[data-margin-item][aria-label^="Decision: "] button[aria-expanded]',
    ],
    name: "decision-change-open",
    open: async (page) => {
      await marginDecisionChangeButton(page).click();
    },
    opened: (page) => marginDecisionCard(page).getByRole("form", { name: /^Change / }),
    opens: [],
  },
  shortcutsOpenState({ coversOn: OTHER_DOCUMENT_TABS }),
  ...askCardActionStates(docAskHost),
  askerState(
    { ...docAskHost, prepare: (writes, seed) => writes.askFollower(seed) },
    "doc-recipients-open"
  ),
  declineState(docAskHost),
  handOnState(docAskHost),
  recipientRemovalState(
    { ...docAskHost, prepare: (writes, seed) => writes.askFollower(seed) },
    "unfollow"
  ),
  recipientRemovalState(
    { ...docAskHost, prepare: (writes, seed) => writes.issueWatcher(seed) },
    "unsubscribe"
  ),
  referencePickerState({
    // The document editor's contenteditable field (`ProofDocument.tsx`, `DocumentRefPicker.tsx`),
    // drawn the same in the Plan and Verification tabs' tab panels.
    coversOn: SPEC_EDITOR_TABS,
    field: DOCUMENT_EDITOR_FIELD,
    name: "editor-ref-picker-open",
    open: async (page) => {
      const field = page.locator(DOCUMENT_EDITOR_FIELD);
      await expect(field).toBeVisible();
      await field.getByText(SHAPED_BLOCK_WORDS).click();
      await page.keyboard.type(" @");
    },
  }),
  referencePickerState({
    // The reason field inside the Request changes dialog (`ApprovalChip.tsx`, `MentionField.tsx`).
    field: REQUEST_CHANGES_REASON_FIELD,
    name: "request-changes-ref-picker-open",
    open: async (page, { seed, writes }) => {
      await writes.requestSpecApproval(seed.issue);
      await expect(requestChangesButton(page)).toBeVisible();
      await pressTrigger(requestChangesButton(page));
      await openRefPickerByTyping(page.locator(REQUEST_CHANGES_REASON_FIELD));
    },
  }),
  referencePickerState({
    // The Change form's field inside the Spec margin's decision card (`margin/DecisionCard.tsx`,
    // `DecisionCard.tsx`, `MentionField.tsx`).
    field: MARGIN_DECISION_CHANGE_FIELD,
    name: "decision-change-ref-picker-open",
    open: async (page) => {
      await marginDecisionChangeButton(page).click();
      await openRefPickerByTyping(page.locator(MARGIN_DECISION_CHANGE_FIELD));
    },
  }),
  referencePickerState({
    // The note field of the decline dialog drawn inside a document ask block card
    // (`AskBlockCard.tsx`, `DeclineControl.tsx`).
    coversOn: OTHER_DOCUMENT_TABS,
    field: DOC_DECLINE_NOTE_FIELD,
    name: "doc-decline-ref-picker-open",
    open: async (page) => {
      await openAskDecline(docAskCard(page));
      await openRefPickerByTyping(page.locator(DOC_DECLINE_NOTE_FIELD));
    },
  }),
  referencePickerState({
    // The answer field of an ask block card inside the document editor (`AskBlockCard.tsx`,
    // `AskBody.tsx`).
    coversOn: OTHER_DOCUMENT_TABS,
    field: DOC_ANSWER_FIELD,
    name: "doc-answer-ref-picker-open",
    open: async (page) => {
      await openRefPickerByTyping(page.locator(DOC_ANSWER_FIELD));
    },
  }),
];
/** The `MultiSelect` panel id a state opened on each page, read from the trigger's `aria-controls`
 *  so the state's witness locates that exact portalled `AnchoredPanel` on `document.body`. */
const openMultiSelectIds = new WeakMap<Page, string>();

/** Opens a `MultiSelect` from `trigger` and remembers the panel id its `aria-controls` names. */
async function openMultiSelect(page: Page, trigger: Locator): Promise<void> {
  await expect(trigger).toBeVisible();
  await trigger.click();
  await expect(trigger).toHaveAttribute("aria-expanded", "true");
  await expect(trigger).toHaveAttribute("aria-controls", /.+/);
  const panelId = (await trigger.getAttribute("aria-controls")) ?? "";
  openMultiSelectIds.set(page, panelId);
}

/** The `MultiSelect` panel `openMultiSelect` opened on `page`, a `MultiSelect` state's witness. */
function openedMultiSelectPanel(page: Page): Locator {
  const panelId = openMultiSelectIds.get(page);
  if (panelId === undefined) {
    throw new Error("no MultiSelect panel was opened on this page");
  }
  return page.locator(`[id="${panelId}"]`);
}

/** A state whose `open` opens a `MultiSelect` through `openMultiSelect`: its witness is the
 *  panel that open remembered (`openedMultiSelectPanel`). */
function multiSelectState(state: Omit<ReviewState, "opened" | "opens">): ReviewState {
  return { ...state, opened: openedMultiSelectPanel, opens: ["components/MultiSelect.tsx"] };
}

/** The rail's Search button (`RAIL_SEARCH_BUTTON`), carrying `aria-haspopup="dialog"`. */
function railSearchButton(page: Page): Locator {
  return page.locator(RAIL_SEARCH_BUTTON);
}

/** The rail's New issue button (`app.tsx`, `RailButton`), carrying `aria-haspopup="dialog"`. */
function railNewIssueButton(page: Page): Locator {
  return page.getByTestId("app-shell").locator('aside button[aria-keyshortcuts="C"]');
}

/** The rail's Peek button beside Inbox (`Sidebar.tsx`), carrying `aria-haspopup="dialog"`. */
function railPeekButton(page: Page): Locator {
  return page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("button", { exact: true, name: "Peek at the inbox without leaving this page" });
}

/** The Inbox drawer (`InboxDrawer.tsx`). */
function inboxDrawer(page: Page): Locator {
  return page.getByTestId("inbox-drawer");
}

/** Opens the Inbox drawer from the rail's Peek button and waits for its rows to be drawn. */
async function openInboxDrawer(page: Page): Promise<Locator> {
  await pressTrigger(railPeekButton(page));
  const drawer = inboxDrawer(page);
  await expect(drawer).toBeVisible();
  await expect(drawer.locator("[data-inbox-row]").first()).toBeVisible();
  return drawer;
}

/** The Filter of the Inbox drawer's control row (`Inbox.tsx`, `PanelTrigger`). */
function drawerFilterButton(page: Page): Locator {
  return inboxDrawer(page).locator(
    '[data-control="control-row"] button[data-control="panel-trigger"]'
  );
}

/** The View of the Inbox drawer's control row (`Inbox.tsx`, `DisplayMenu`): among its More's
 *  items (`MORE_VIEW_ITEM`), since the drawer is at most 28rem wide, narrower than 640 px, or in
 *  the row's line on a wider drawer. */
function drawerViewButton(page: Page): Locator {
  return inboxDrawer(page)
    .locator('button[data-control="display-menu"]')
    .or(page.locator(MORE_VIEW_ITEM));
}

/** The More of the Inbox drawer's control row (`MoreMenu.tsx`, a `PanelTrigger`). */
function drawerMoreButton(page: Page): Locator {
  return control(controlRow(inboxDrawer(page)), CONTROL.moreMenu);
}

/** The New message of the Inbox drawer's control row (`Inbox.tsx`'s main action, `BarAction`),
 *  its glyph alone, named by its words. */
function drawerNewMessageButton(page: Page): Locator {
  return controlRow(inboxDrawer(page)).getByRole("button", { exact: true, name: "New message" });
}

/** The band toggle `project-issues/drawer-band-folded` folded on each page, by exact name. */
const foldedDrawerBands = new WeakMap<Page, string>();

/** The folded band toggle in the Inbox drawer. */
function foldedDrawerBandToggle(page: Page): Locator {
  const name = foldedDrawerBands.get(page);
  if (name === undefined) {
    throw new Error("project-issues/drawer-band-folded: no band was folded on this page");
  }
  return inboxDrawer(page)
    .getByTestId("inbox-list")
    .getByRole("button", { exact: true, expanded: false, name });
}

/** The Filters trigger in `#project-issues-panel` (shared by List and Board control rows). */
function projectFiltersButton(page: Page): Locator {
  return page
    .locator(
      '#project-issues-panel [data-control="control-row"] button[data-control="panel-trigger"]'
    )
    .first();
}

/** The issues table's View trigger (`DisplayMenu.tsx`). */
function issuesViewButton(page: Page): Locator {
  return page.locator('#project-issues-panel button[data-control="display-menu"]');
}

/** Groups the issues table by `choice` via the View menu and closes the menu. */
async function groupIssuesBy(page: Page, choice: string): Promise<void> {
  await pressTrigger(issuesViewButton(page));
  const menu = page.getByRole("dialog", { exact: true, name: "View" });
  await expect(menu).toBeVisible();
  await menu.getByRole("radio", { exact: true, name: choice }).check();
  await page.keyboard.press("Escape");
  await expect(menu).toBeHidden();
}

/** Selects `inWorkKey` (in progress, `workspace.ts`) and the first other visible row so the
 *  selection bar opens with two selected issues. */
async function selectTwoIssues(page: Page, inWorkKey: string): Promise<Locator> {
  const table = page.locator("#project-issues-panel");
  const inWorkRow = table.locator(`tr[data-issue-row="${inWorkKey}"]`);
  await inWorkRow.getByRole("checkbox").check();
  const otherRow = table.locator(`tr[data-issue-row]:not([data-issue-row="${inWorkKey}"])`).first();
  await otherRow.getByRole("checkbox").check();
  const bar = page.getByRole("toolbar", { exact: true, name: "Selected issues" });
  await expect(bar).toBeVisible();
  await expect(bar).toContainText("2 selected");
  return bar;
}

/** The "Source epic" group row's "Epic actions ▾" trigger (`issues-table-rows.tsx`). */
function sourceEpicActionsButton(page: Page): Locator {
  return page
    .locator("#project-issues-panel")
    .getByRole("row")
    .filter({ has: page.getByRole("button", { name: /Source epic/ }) })
    .getByRole("button", { exact: true, name: "Epic actions ▾" });
}

/** Groups the issues table by Epic and opens "Source epic"'s Epic actions panel. */
async function openSourceEpicActions(page: Page): Promise<Locator> {
  await groupIssuesBy(page, "Epic");
  const trigger = sourceEpicActionsButton(page);
  await pressTrigger(trigger);
  const panel = page.getByRole("dialog", { exact: true, name: "Epic actions ▾" });
  await expect(panel).toBeVisible();
  return panel;
}

/** Switches `project-issues` to the Board view and waits for the board region. */
async function openBoardView(page: Page): Promise<Locator> {
  await page.getByRole("button", { exact: true, name: "Board" }).click();
  const board = page.getByRole("region", { exact: true, name: "Project board" });
  await expect(board).toBeVisible();
  return board;
}

/** Opens the reference picker in `field` by focusing it and typing ` @`, leaving nothing
 *  submitted. */
async function openRefPickerByTyping(field: Locator): Promise<void> {
  await expect(field).toBeVisible();
  await field.focus();
  await field.pressSequentially(" @");
}

/** The other three issues-table pages whose Filters and View dialogs are the same as
 *  `project-issues`'s. */
const OTHER_ISSUES_TABLES: readonly string[] = [
  "priorities-in-flight",
  "priorities-backlog",
  "priority",
];

/** The table pages that draw the same `Pager` component as `project-issues`. */
const OTHER_PAGED_TABLES: readonly string[] = [...OTHER_ISSUES_TABLES, "priorities"];

/** The answer/question-back field of an open ask card in the drawer (`AskBody.tsx`,
 *  `MentionField.tsx`). */
const DRAWER_ANSWER_FIELD = `[data-testid="inbox-drawer"] textarea[data-ask-answer]${REFERENCES_FIELD}`;

/** The decline dialog's note field inside the Inbox drawer (`DeclineControl.tsx`,
 *  `MentionField.tsx`). */
const DRAWER_DECLINE_NOTE_FIELD = `[data-testid="inbox-drawer"] [role="dialog"][aria-label="Decline to answer"] textarea${REFERENCES_FIELD}`;

/** The Reply field of a thread card inside the Inbox drawer (`ThreadRowCard.tsx`,
 *  `MentionComposer.tsx`). */
const DRAWER_THREAD_REPLY_FIELD = `[data-testid="inbox-drawer"] [data-inbox-thread-card] textarea${REFERENCES_FIELD}`;

/** The Create issue dialog's "Spec (optional)" field (`CreateIssueDialog.tsx`,
 *  `MentionField.tsx`). */
const CREATE_ISSUE_SPEC_FIELD = `[role="dialog"][aria-label="Create issue"] textarea${REFERENCES_FIELD}`;

/** The Create issue dialog's Project list (`CreateIssueDialog.tsx`, a single-pick `MultiSelect`),
 *  the dialog's one listbox opener. */
const CREATE_ISSUE_PROJECT_PICKER =
  '[role="dialog"][aria-label="Create issue"] button[aria-haspopup="listbox"]';

/** Opens the Create issue dialog from the rail's New issue button and waits for it. */
async function openCreateIssue(page: Page): Promise<Locator> {
  await pressTrigger(railNewIssueButton(page));
  const dialog = page.getByRole("dialog", { exact: true, name: "Create issue" });
  await expect(dialog).toBeVisible();
  return dialog;
}

/** The Priority list's trigger wherever an issue's row or card draws it, by the mark
 *  `PriorityControl.tsx` sets on it (`PRIORITY_TRIGGER_SELECTOR`), which no other control
 *  carries. */
const PRIORITY_TRIGGER = "button[data-issue-priority]";

/** Every issue row's Priority in `project-issues`'s table (`issues-table-columns.tsx`'s Priority
 *  cell, `PriorityControl.tsx`). */
const LIST_ROW_PRIORITY = `#project-issues-panel [data-control="data-table"] tr[data-issue-row] ${PRIORITY_TRIGGER}`;

/** Every board card's Priority (`IssueBoard.tsx`'s `IssueCard`, `PriorityControl.tsx`). */
const BOARD_CARD_PRIORITY = `#project-issues-panel [data-board-card] ${PRIORITY_TRIGGER}`;

/** Every group heading line's fold toggle in `project-issues`'s table (`DataTableGroupRow`,
 *  `DataTable.tsx`): the first control of a line that spans the table's columns, before the
 *  group's own slot (an epic's link and its Epic actions). An issue's row spans no columns and
 *  carries no hand-off mark, so none of its controls is one. */
const GROUP_ROW_TOGGLE =
  '#project-issues-panel [data-control="data-table"] tr[data-hand-off-container][data-index] > td[colspan] > div > button[aria-expanded]:first-child';

/** The seeded issue's card in the board's In progress column: `workspace.ts`'s workflow issue,
 *  a parent in progress, whose Priority opens and which a drag can move. */
function seededIssueCard(page: Page, seed: ReviewSeed): Locator {
  return page
    .getByRole("region", { exact: true, name: "In progress" })
    .getByRole("article", { name: `${seed.issue} Local testing workflow for Dispatch` });
}

/** The `project-issues` states: host of the shell's shared parts (`coversOn: "every-route"`),
 *  host of the issues table's Filters, View and Pager, this page's own palette, shortcut list,
 *  columns, rows' and cards' Priority, grouping, selection, epic flows, board states and
 *  reference pickers. */
const projectIssuesStates: readonly [ReviewState, ...ReviewState[]] = [
  // --- Shell (`coversOn: "every-route"`) ---
  {
    // The rail's "New issue c" button on every page (`app.tsx`, `RailButton`).
    covers: ['[data-testid="app-shell"] aside button[aria-keyshortcuts="C"]'],
    coversOn: "every-route",
    name: "create-issue-open",
    ...pressing(railNewIssueButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Create issue" }),
    opens: ["features/issue/CreateIssueDialog.tsx"],
  },
  multiSelectState({
    // The Create issue dialog's Project list, whichever page's rail opened the dialog.
    covers: [CREATE_ISSUE_PROJECT_PICKER],
    coversOn: "every-route",
    name: "create-issue-project-picker-open",
    open: async (page) => {
      await openCreateIssue(page);
      await openMultiSelect(page, page.locator(CREATE_ISSUE_PROJECT_PICKER));
    },
  }),
  {
    // The rail's Peek button on every page that draws it (`Sidebar.tsx`; `inbox` draws none).
    covers: [
      'nav[aria-label="Navigation"] button[aria-label="Peek at the inbox without leaving this page"]',
    ],
    coversOn: "every-route",
    name: "inbox-drawer-open",
    open: async (page) => {
      await openInboxDrawer(page);
    },
    opened: inboxDrawer,
    opens: ["features/inbox/InboxDrawer.tsx"],
    trigger: railPeekButton,
  },
  {
    // The Filter trigger of the control row inside the Inbox drawer (`Inbox.tsx`, `PanelTrigger`).
    covers: [
      '[data-testid="inbox-drawer"] [data-control="control-row"] button[data-control="panel-trigger"]',
    ],
    coversOn: "every-route",
    name: "drawer-filter-open",
    open: async (page) => {
      await openInboxDrawer(page);
      await pressTrigger(drawerFilterButton(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Filter" }),
    opens: ["components/PanelTrigger.tsx"],
    trigger: drawerFilterButton,
  },
  multiSelectState({
    covers: [
      // Every field of the drawer's open Filter panel (Type, Urgency, Priority, Project,
      // Assignee) is the same `MultiSelect` component (`Inbox.tsx`).
      INBOX_FILTER_FIELD,
      // The search combobox inside any open `MultiSelect` panel (`MultiSelect.tsx`): rendered
      // with `aria-expanded="true"` only while its listbox is already open, never a separate
      // popup opener.
      'input[role="combobox"][aria-autocomplete="list"][aria-expanded="true"]',
    ],
    coversOn: "every-route",
    name: "drawer-filter-picker-open",
    open: async (page) => {
      await openInboxDrawer(page);
      await pressTrigger(drawerFilterButton(page));
      const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
      await expect(panel).toBeVisible();
      await openMultiSelect(page, page.locator(INBOX_FILTER_FIELD).first());
    },
  }),
  {
    // The View of the control row inside the Inbox drawer (`Inbox.tsx`, `DisplayMenu`): an item
    // of the row's More, or in the row's line on a drawer 640 px wide or wider.
    covers: ['[data-testid="inbox-drawer"] button[data-control="display-menu"]', MORE_VIEW_ITEM],
    coversOn: "every-route",
    name: "drawer-view-menu-open",
    open: async (page) => {
      await openInboxDrawer(page);
      await pressTrigger(await displayTrigger(page, "View", inboxDrawer(page)));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "View" }),
    opens: ["components/PanelTrigger.tsx"],
    trigger: drawerViewButton,
  },
  {
    // The More of the control row inside the Inbox drawer (`MoreMenu.tsx`): its View and Mark all
    // read.
    covers: [
      '[data-testid="inbox-drawer"] [data-control="control-row"] button[data-control="more-menu"]',
    ],
    coversOn: "every-route",
    name: "drawer-more-open",
    open: async (page) => {
      await openInboxDrawer(page);
      await pressTrigger(drawerMoreButton(page));
    },
    opened: moreMenu,
    opens: ["components/PanelTrigger.tsx", "components/MoreMenu.tsx"],
    trigger: drawerMoreButton,
  },
  {
    // The New message of the control row inside the Inbox drawer (`Inbox.tsx`'s main action,
    // `BarAction`), the one action of the row that opens a dialog.
    covers: [
      '[data-testid="inbox-drawer"] [data-control="control-row"] button[data-control="bar-action"][aria-haspopup="dialog"]',
    ],
    coversOn: "every-route",
    name: "drawer-compose-open",
    open: async (page) => {
      await openInboxDrawer(page);
      await pressTrigger(drawerNewMessageButton(page));
    },
    opened: composeDialog,
    opens: ["features/inbox/ComposeDialog.tsx"],
    trigger: drawerNewMessageButton,
  },
  multiSelectState({
    // The compose dialog's one Recipients list (`ComposeDialog.tsx`, `AgentRecipientList`, a
    // `MultiSelect`): the same dialog, drawn fixed over the page, whichever New message opened it,
    // the Inbox page's or the drawer's.
    covers: ['[role="dialog"][aria-label="New message"] button[aria-haspopup="listbox"]'],
    coversOn: "every-route",
    name: "drawer-compose-recipients-open",
    open: async (page) => {
      await openInboxDrawer(page);
      await pressTrigger(drawerNewMessageButton(page));
      await openMultiSelect(
        page,
        composeDialog(page).getByRole("button", { exact: true, name: "Recipients" })
      );
    },
  }),
  {
    // Every band toggle inside the Inbox drawer is the same `DisclosureToggle` (`InboxGroups.tsx`).
    covers: ['[data-testid="inbox-drawer"] [data-testid="inbox-list"] h2 button[aria-expanded]'],
    coversOn: "every-route",
    name: "drawer-band-folded",
    open: async (page) => {
      const drawer = await openInboxDrawer(page);
      const list = drawer.getByTestId("inbox-list");
      const toggle = list.locator('h2 button[aria-expanded="true"]').first();
      await expect(toggle).toBeVisible();
      const name = ((await toggle.textContent()) ?? "").trim();
      foldedDrawerBands.set(page, name);
      await list.getByRole("button", { exact: true, name }).press("Enter");
    },
    opened: foldedDrawerBandToggle,
    opens: [],
  },
  ...askCardActionStates(drawerAskHost),
  askerState(drawerAskHost, "drawer-recipients-open"),
  askerState(
    {
      ...drawerAskHost,
      // The reviewer authored this seeded ask as a session; the first drawer card may be
      // alice's document decision, which has no session handles.
      card: (page) =>
        inboxDrawer(page).locator("article[data-ask-card]").filter({ hasText: ROTATION_QUESTION }),
    },
    "drawer-askers-open",
    true
  ),
  declineState(drawerAskHost),
  multiSelectState({
    // Every card's Priority and Snooze in the Inbox drawer (`Inbox.tsx`'s card actions,
    // `PriorityControl.tsx`, `SnoozeControl.tsx`): each the one `MultiSelect`.
    covers: [
      '[data-testid="inbox-drawer"] [data-inbox-card-actions] button[aria-haspopup="listbox"]',
    ],
    coversOn: "every-route",
    name: "drawer-card-picker-open",
    // The first card's Priority.
    open: async (page) => {
      const drawer = await openInboxDrawer(page);
      await openMultiSelect(
        page,
        drawer.locator('[data-inbox-card-actions] button[aria-haspopup="listbox"]').first()
      );
    },
  }),
  handOnState(drawerAskHost),
  recipientRemovalState(
    {
      ...drawerAskHost,
      card: (page) =>
        inboxDrawer(page).locator("article[data-ask-card]").filter({ hasText: ROTATION_QUESTION }),
    },
    "unfollow"
  ),
  recipientRemovalState(
    {
      ...drawerAskHost,
      card: (page) =>
        inboxDrawer(page).locator("article[data-ask-card]").filter({ hasText: SIGN_IN_QUESTION }),
      prepare: (writes, seed) => writes.issueWatcher(seed),
    },
    "unsubscribe"
  ),
  {
    // The rail's pinned-agents disclosure on every page (`Sidebar.tsx`,
    // `aria-controls="rail-pinned-agents"`).
    covers: ['nav[aria-label="Navigation"] button[aria-controls="rail-pinned-agents"]'],
    coversOn: "every-route",
    name: "pinned-agents-folded",
    open: async (page) => {
      await page
        .getByRole("navigation", { name: "Navigation" })
        .getByRole("button", { exact: true, name: "Hide pinned agents" })
        .click();
    },
    opened: (page) =>
      page
        .getByRole("navigation", { name: "Navigation" })
        .getByRole("button", { exact: true, expanded: false, name: "Show pinned agents" }),
    opens: [],
  },
  {
    // The rail's Hide sidebar button and collapsed rail's Show sidebar button (`Sidebar.tsx`,
    // `app.tsx`).
    covers: ['button[aria-label="Hide sidebar"]', 'button[aria-label="Show sidebar"]'],
    coversOn: "every-route",
    name: "sidebar-hidden",
    open: async (page) => {
      await page.getByRole("button", { exact: true, name: "Hide sidebar" }).click();
    },
    opened: (page) => page.getByRole("button", { exact: true, name: "Show sidebar" }),
    opens: [],
  },
  {
    // The Search palette's Filter trigger on every page (`SearchPalette.tsx`, `PanelTrigger`).
    covers: ['[role="dialog"][aria-label="Search"] button[data-control="panel-trigger"]'],
    coversOn: "every-route",
    name: "search-filter-open",
    open: async (page) => {
      await pressTrigger(railSearchButton(page));
      const palette = page.getByRole("dialog", { exact: true, name: "Search" });
      await expect(palette).toBeVisible();
      await pressTrigger(palette.getByRole("button", { exact: true, name: "Filter" }));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Filter" }),
    opens: ["components/PanelTrigger.tsx"],
    trigger: (page) =>
      page
        .getByRole("dialog", { exact: true, name: "Search" })
        .getByRole("button", { exact: true, name: "Filter" }),
  },
  multiSelectState({
    // Both MultiSelect triggers inside the Search palette's Filter dialog (Project and Status,
    // `SearchPalette.tsx`) are the same `MultiSelect` component.
    covers: ['[role="dialog"][aria-label="Filter"] button[aria-haspopup="listbox"]'],
    coversOn: "every-route",
    name: "search-filter-picker-open",
    open: async (page) => {
      await pressTrigger(railSearchButton(page));
      const palette = page.getByRole("dialog", { exact: true, name: "Search" });
      await expect(palette).toBeVisible();
      await pressTrigger(palette.getByRole("button", { exact: true, name: "Filter" }));
      const filterDialog = page.getByRole("dialog", { exact: true, name: "Filter" });
      await expect(filterDialog).toBeVisible();
      await openMultiSelect(page, filterDialog.locator('button[aria-haspopup="listbox"]').first());
    },
  }),
  {
    covers: {
      none: "Opened by a window focus event after the builds endpoint reports another live build; no element of the page is pressed.",
    },
    coversOn: "every-route",
    name: "update-notice-shown",
    open: async (page, { writes }) => {
      await writes.anotherBuildLive(page);
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    },
    opened: (page) => page.getByRole("status", { name: "A new version is available" }),
    opens: [],
  },

  // --- Reference pickers in the shell (`coversOn: "every-route"`) ---
  referencePickerState({
    // Every open ask card's answer/question-back field inside the Inbox drawer (`AskBody.tsx`,
    // `MentionField.tsx`).
    coversOn: "every-route",
    field: DRAWER_ANSWER_FIELD,
    name: "drawer-answer-ref-picker-open",
    open: async (page) => {
      await openInboxDrawer(page);
      await openRefPickerByTyping(page.locator(DRAWER_ANSWER_FIELD).first());
    },
  }),
  referencePickerState({
    // The decline dialog's "Note (optional)" field inside the Inbox drawer (`DeclineControl.tsx`,
    // `MentionField.tsx`).
    coversOn: "every-route",
    field: DRAWER_DECLINE_NOTE_FIELD,
    name: "drawer-decline-ref-picker-open",
    open: async (page) => {
      const drawer = await openInboxDrawer(page);
      await openAskDecline(drawer.locator("article[data-ask-card]").first());
      const dialog = drawer.getByRole("dialog", { exact: true, name: "Decline to answer" });
      await expect(dialog).toBeVisible();
      await openRefPickerByTyping(dialog.locator(`textarea${REFERENCES_FIELD}`));
    },
  }),
  referencePickerState({
    // The Reply field on every thread card inside the Inbox drawer (`ThreadRowCard.tsx`,
    // `ThreadBody.tsx`, `MentionComposer.tsx`).
    coversOn: "every-route",
    field: DRAWER_THREAD_REPLY_FIELD,
    name: "drawer-thread-reply-ref-picker-open",
    open: async (page) => {
      const drawer = await openInboxDrawer(page);
      await openRefPickerByTyping(
        drawer.locator(`[data-inbox-thread-card] textarea${REFERENCES_FIELD}`).first()
      );
    },
  }),
  referencePickerState({
    // The Create issue dialog's "Spec (optional)" field (`CreateIssueDialog.tsx`,
    // `MentionField.tsx`).
    coversOn: "every-route",
    field: CREATE_ISSUE_SPEC_FIELD,
    name: "create-issue-ref-picker-open",
    open: async (page) => {
      const dialog = await openCreateIssue(page);
      await openRefPickerByTyping(dialog.locator(`textarea${REFERENCES_FIELD}`));
    },
  }),

  // --- Palette and shortcut list as `project-issues` draws them ---
  searchOpenState(),
  shortcutsOpenState(),

  // --- Shared issues table controls ---
  {
    // The issues table's "Filters · N" trigger (`issues-table-page.tsx`, `PanelTrigger`).
    covers: [
      '[data-table-frame] [data-control="control-row"] button[data-control="panel-trigger"]',
    ],
    coversOn: OTHER_ISSUES_TABLES,
    name: "filters-open",
    ...pressing(projectFiltersButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Filters" }),
    opens: ["components/PanelTrigger.tsx"],
  },
  {
    // The issues table's "View" trigger (`DisplayMenu.tsx`, `PanelTrigger`).
    covers: ['[data-table-frame] button[data-control="display-menu"]'],
    coversOn: OTHER_ISSUES_TABLES,
    name: "view-open",
    ...pressing(issuesViewButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "View" }),
    opens: ["components/PanelTrigger.tsx"],
  },
  multiSelectState({
    // The pager's "N per page" single-choice `MultiSelect` (`Pager.tsx`).
    covers: ['[data-control="pager"] button[aria-haspopup="listbox"]'],
    coversOn: OTHER_PAGED_TABLES,
    name: "page-size-open",
    open: async (page) => {
      await openMultiSelect(
        page,
        page.locator('#project-issues-panel [data-control="pager"] button[aria-haspopup="listbox"]')
      );
    },
  }),

  // --- `project-issues`'s own columns: the Columns dialog, the text column filters (Key,
  // Title) and the multi-select column filters (Priority, Queue, Status, Epic, Assignee, Created
  // by, Labels, Claimed by, Open asks, Created) ---
  ...tableColumnStates("#project-issues-panel"),

  // --- `project-issues`'s own rows' Priority, grouping, selection, epic and board states ---
  multiSelectState({
    // Every issue row's Priority is the one single-pick `MultiSelect` (`PriorityControl.tsx`); a
    // Done row's is held (`aria-disabled`), so its press opens nothing.
    covers: [LIST_ROW_PRIORITY],
    name: "row-priority-picker-open",
    // The seeded issue's row, in progress, so its Priority opens.
    open: async (page, { seed }) => {
      await openMultiSelect(
        page,
        page.locator(`#project-issues-panel tr[data-issue-row="${seed.issue}"] ${PRIORITY_TRIGGER}`)
      );
    },
  }),
  {
    // Every group heading line's toggle in the table is `DataTableGroupRow` (`DataTable.tsx`).
    covers: [GROUP_ROW_TOGGLE],
    name: "group-row-folded",
    open: async (page) => {
      await groupIssuesBy(page, "Status");
      const toggle = page.locator(`${GROUP_ROW_TOGGLE}[aria-expanded="true"]`).first();
      await expect(toggle).toBeVisible();
      await toggle.click();
    },
    opened: (page) => page.locator(`${GROUP_ROW_TOGGLE}[aria-expanded="false"]`).first(),
    opens: [],
  },
  {
    covers: {
      none: "Opened by ticking two row checkboxes (`IssuesTable.tsx`), which press no opener element.",
    },
    name: "rows-selected",
    open: async (page, { seed }) => {
      await selectTwoIssues(page, seed.issue);
    },
    opened: (page) =>
      page
        .getByRole("toolbar", { exact: true, name: "Selected issues" })
        .filter({ hasText: "2 selected" }),
    opens: [],
  },
  multiSelectState({
    // The selection bar's "Move to epic" single-choice `MultiSelect` (`issues-table-page.tsx`).
    covers: ['[data-control="selection-bar"] button[aria-haspopup="listbox"]'],
    // The other table hosts mount the same IssueTableSelection (`IssuesTable.tsx`).
    coversOn: OTHER_ISSUES_TABLES,
    name: "epic-picker-open",
    open: async (page, { seed }) => {
      const bar = await selectTwoIssues(page, seed.issue);
      await openMultiSelect(page, bar.locator('button[aria-haspopup="listbox"]'));
    },
  }),
  {
    covers: [
      // The selection bar's "Move" trigger, immediately after "Move to epic"
      // (`issues-table-page.tsx`).
      '[data-control="selection-bar"] button[aria-haspopup="listbox"] + button[aria-haspopup="dialog"]',
      // The selection bar's "Start next" trigger (`issues-table-page.tsx`): same `ConfirmDialog`
      // mount in `IssuesTable.tsx`.
      '[data-control="selection-bar"] > div > button[aria-haspopup="dialog"]',
      // The create call's "Create epic" submit inside `EpicNameDialog` (`IssuesTable.tsx`): same
      // `ConfirmDialog` mount when a selected issue is in work.
      'form[role="dialog"][aria-label="Name the new epic"] button[type="submit"][aria-haspopup="dialog"]',
      // The interrupted-action "Finish" and duplicate-epic "Create anyway" triggers
      // (`IssuesTable.tsx`): same `ConfirmDialog` mount.
      'section[aria-label="Interrupted table action"] button[aria-haspopup="dialog"]',
      '#project-issues-panel [role="alert"] button[aria-haspopup="dialog"]',
    ],
    // The other table hosts mount the same IssueTableSelection and ConfirmDialog.
    coversOn: OTHER_ISSUES_TABLES,
    name: "move-to-epic-open",
    open: async (page, { seed }) => {
      const bar = await selectTwoIssues(page, seed.issue);
      await openMultiSelect(page, bar.locator('button[aria-haspopup="listbox"]'));
      await page.getByRole("option", { exact: true, name: "Target epic" }).click();
      await pressTrigger(bar.getByRole("button", { exact: true, name: "Move" }));
    },
    opened: (page) => page.getByRole("dialog", { name: /^Move [A-Z]+-\d+ into work too\?$/ }),
    opens: ["features/project/ConfirmDialog.tsx"],
    prepare: (writes, seed) => writes.epics(seed),
    trigger: (page) =>
      page
        .getByRole("toolbar", { exact: true, name: "Selected issues" })
        .getByRole("button", { exact: true, name: "Move" }),
  },
  {
    // The selection bar's "New epic from these" trigger, right after "Take out of epic"
    // (`issues-table-page.tsx`).
    covers: [
      '[data-control="selection-bar"] span > button:not([aria-haspopup]) + button[aria-haspopup="dialog"]',
    ],
    name: "new-epic-open",
    open: async (page, { seed }) => {
      const bar = await selectTwoIssues(page, seed.issue);
      await pressTrigger(bar.getByRole("button", { exact: true, name: "New epic from these" }));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Name the new epic" }),
    opens: ["features/project/EpicNameDialog.tsx"],
    trigger: (page) =>
      page
        .getByRole("toolbar", { exact: true, name: "Selected issues" })
        .getByRole("button", { exact: true, name: "New epic from these" }),
  },
  {
    // Every epic group row's "Epic actions ▾" trigger (`issues-table-rows.tsx`, `PanelTrigger`).
    covers: [
      '#project-issues-panel [data-control="data-table"] tr[data-index] td button[data-control="panel-trigger"]',
    ],
    name: "epic-actions-open",
    open: async (page) => {
      await openSourceEpicActions(page);
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Epic actions ▾" }),
    opens: ["components/PanelTrigger.tsx"],
    prepare: (writes, seed) => writes.epics(seed),
    trigger: sourceEpicActionsButton,
  },
  multiSelectState({
    // The "Merge into another epic" `MultiSelect` inside the Epic actions panel
    // (`issues-table-rows.tsx`).
    covers: ['[role="dialog"][aria-label="Epic actions ▾"] button[aria-haspopup="listbox"]'],
    name: "merge-target-picker-open",
    open: async (page) => {
      const panel = await openSourceEpicActions(page);
      await openMultiSelect(page, panel.locator('button[aria-haspopup="listbox"]'));
    },
    prepare: (writes, seed) => writes.epics(seed),
  }),
  {
    // The "Rename" button inside the Epic actions panel (`issues-table-rows.tsx`, first dialog
    // button in that panel).
    covers: [
      '[role="dialog"][aria-label="Epic actions ▾"] > .contents > button[aria-haspopup="dialog"]:first-of-type',
    ],
    name: "rename-epic-open",
    open: async (page) => {
      const panel = await openSourceEpicActions(page);
      await pressTrigger(panel.getByRole("button", { exact: true, name: "Rename" }));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Rename the epic" }),
    opens: ["features/project/EpicNameDialog.tsx"],
    prepare: (writes, seed) => writes.epics(seed),
    trigger: (page) =>
      page
        .getByRole("dialog", { exact: true, name: "Epic actions ▾" })
        .getByRole("button", { exact: true, name: "Rename" }),
  },
  {
    // The "Merge…" button inside the Epic actions panel (`issues-table-rows.tsx`, last dialog
    // button in that panel).
    covers: [
      '[role="dialog"][aria-label="Epic actions ▾"] > .contents > button[aria-haspopup="dialog"]:last-of-type',
    ],
    name: "merge-epic-confirm-open",
    open: async (page) => {
      const panel = await openSourceEpicActions(page);
      await openMultiSelect(page, panel.locator('button[aria-haspopup="listbox"]'));
      await page.getByRole("option", { exact: true, name: "Target epic" }).click();
      await pressTrigger(panel.getByRole("button", { exact: true, name: "Merge…" }));
    },
    opened: (page) =>
      page.getByRole("dialog", {
        name: /^(?:Merge this epic\?|Move [A-Z]+-\d+ into work too\?)$/,
      }),
    opens: ["features/project/ConfirmDialog.tsx"],
    prepare: (writes, seed) => writes.epics(seed),
    trigger: (page) =>
      page
        .getByRole("dialog", { exact: true, name: "Epic actions ▾" })
        .getByRole("button", { exact: true, name: "Merge…" }),
  },
  {
    covers: {
      none: "Opened by pressing the List/Board toggle (`aria-pressed`, `ProjectPage.tsx`), which is not an opener element.",
    },
    name: "board-view",
    open: async (page) => {
      await openBoardView(page);
    },
    opened: (page) => page.getByRole("region", { exact: true, name: "Project board" }),
    opens: [],
  },
  multiSelectState({
    // Every board card's Priority is the one single-pick `MultiSelect` (`PriorityControl.tsx`); a
    // Done card's is held (`aria-disabled`), so its press opens nothing.
    covers: [BOARD_CARD_PRIORITY],
    name: "board-priority-picker-open",
    open: async (page, { seed }) => {
      await openBoardView(page);
      await openMultiSelect(page, seededIssueCard(page, seed).locator(PRIORITY_TRIGGER));
    },
  }),
  {
    // The board's "Filters · N" trigger (`IssueBoard.tsx`, `PanelTrigger`).
    covers: [
      '#project-issues-panel > [data-control="control-row"] button[data-control="panel-trigger"]',
    ],
    name: "board-filters-open",
    open: async (page) => {
      await openBoardView(page);
      await pressTrigger(projectFiltersButton(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Filters" }),
    opens: ["components/PanelTrigger.tsx"],
    trigger: projectFiltersButton,
  },
  multiSelectState({
    // The "Labels" `MultiSelect` inside the board's Filters panel (`IssueBoard.tsx`).
    covers: ['[role="dialog"][aria-label="Filters"] button[aria-haspopup="listbox"]'],
    name: "board-labels-picker-open",
    open: async (page) => {
      await openBoardView(page);
      await pressTrigger(projectFiltersButton(page));
      const panel = page.getByRole("dialog", { exact: true, name: "Filters" });
      await expect(panel).toBeVisible();
      await openMultiSelect(page, panel.locator('button[aria-haspopup="listbox"]'));
    },
  }),
  {
    covers: {
      none: "Opened by dragging a parent card to Done (`IssueBoard.tsx`), which presses no opener element.",
    },
    name: "board-parent-status-open",
    open: async (page, { seed }) => {
      await openBoardView(page);
      await mouseDrag(
        page,
        seededIssueCard(page, seed),
        page.getByRole("region", { name: "Done (collapsed)" })
      );
    },
    opened: (page) => page.getByRole("dialog", { name: /^Move [A-Z]+-\d+ to Done\?$/ }),
    opens: ["features/issue/parent-status/ParentStatusDialog.tsx"],
  },
];

/** Every `issue-*` entry but `issue-conversation`: the pages that draw the issue header, the
 *  issue margin and the issue palette as `issue-conversation` draws them, so the states of those
 *  parts name each in their `coversOn`. */
const OTHER_ISSUE_PAGES: readonly string[] = [
  "issue-dashboard",
  "issue-spec",
  "issue-children",
  "issue-artifacts",
  "issue-activity",
  "issue-plan",
  "issue-steps",
  "issue-verification",
  "issue-decisions",
  "issue-collaborators",
  "issue-artifact",
];

/** The issue tabs whose shortcut list is `issue-conversation`'s; the document tabs' list is
 *  `issue-spec`'s. */
const ISSUE_SHORTCUT_PAGES: readonly string[] = [
  "issue-activity",
  "issue-artifacts",
  "issue-children",
  "issue-collaborators",
  "issue-dashboard",
  "issue-decisions",
  "issue-steps",
];

/** Opens the issue header's Details - the disclosure after the header's actions
 *  (`HeaderDetails.tsx`) - and waits for its panel, which is hidden while it is shut. */
async function openIssueDetails(page: Page): Promise<Locator> {
  await page
    .getByTestId("issue-header")
    .locator('[data-testid="issue-actions"] + button[aria-expanded]')
    .click();
  const details = page.getByTestId("issue-details");
  await expect(details).toBeVisible();
  return details;
}

/** The Details row of `id` (`HeaderDetails.tsx`'s `issue-details-<id>`). */
function issueDetailsRow(page: Page, id: string): Locator {
  return page.getByTestId("issue-details").getByTestId(`issue-details-${id}`);
}

/** The Referenced by panel inside `scope` once its read has answered (`ReferencedBy.tsx` draws
 *  "Loading references…" until then), so a scan reads the list and not its loading line. */
function answeredReferencedBy(scope: Locator): Locator {
  return scope
    .getByRole("region", { exact: true, name: "Referenced by" })
    .filter({ hasNotText: "Loading references…" });
}

/** The header's "Close issue" (`IssueHeader.tsx`), a trigger of the parent-status question. */
function closeIssueButton(page: Page): Locator {
  return page
    .getByTestId("issue-actions")
    .getByRole("button", { exact: true, name: "Close issue" });
}

/** The watcher's "Unsubscribe" in the header's Subscribed agents (`SubscribedAgents.tsx`). */
function headerUnsubscribeButton(page: Page): Locator {
  return page
    .getByTestId("issue-details")
    .getByRole("region", { exact: true, name: "Subscribed agents" })
    .getByRole("button", { exact: true, name: "Unsubscribe" })
    .first();
}

/** The margin column (`MarginSheet.tsx`) an issue tab draws, and the project document page draws
 *  the same. */
function issueMargin(page: Page): Locator {
  return page.locator("#review-margin");
}

/** The ask card the margin draws: on an issue tab the seeded spec's ask block, a person's
 *  question; on the project document the runbook's ask, the tester's (`e2e/workspace.ts`). */
function marginAskCard(page: Page): Locator {
  return issueMargin(page).locator("article[data-ask-card]").first();
}

/** The Conversation list's turns (`ConversationTab.tsx`). */
const CONVERSATION_TURNS = 'ol[aria-label="Conversation turns"]';

/** The comment turn of the thread `ReviewWrites.commentThread` writes, by its root's words. */
function commentThreadTurn(page: Page): Locator {
  return page
    .locator(`${CONVERSATION_TURNS} > li[data-turn^="comment:"]`)
    .filter({ hasText: "Reviewing the route table." });
}

/** The ask card the Conversation list draws as a turn of its own, compact. */
function turnAskCard(page: Page): Locator {
  return page
    .locator(`${CONVERSATION_TURNS} > li[data-turn^="ask:"] article[data-ask-card]`)
    .first();
}

const marginAskHost: AskCardStateHost = {
  card: marginAskCard,
  coversOn: OTHER_ISSUE_PAGES,
  prefix: "margin-",
  scope: "#review-margin article[data-ask-card]",
};

const turnAskHost: AskCardStateHost = {
  card: turnAskCard,
  prefix: "turn-",
  scope: `${CONVERSATION_TURNS} > li[data-turn^="ask:"] article[data-ask-card]`,
};

const projectDocumentAskHost: AskCardStateHost = {
  card: marginAskCard,
  scope: "#review-margin article[data-ask-card]",
};

/** The focused element `field` names, matched only while the reference picker shows: the
 *  witness of a reference picker state. */
function focusedWhileReferencesShow(page: Page, field: string): Locator {
  return page.locator(`html:has([role="grid"][aria-label="References"]) ${field}:focus`);
}

/** A state whose `open` opens the reference picker (`RefPickerList.tsx`) in the field `field`
 *  selects: the opener it covers, with `alsoCovers`, the other openers it stands for. The picker
 *  closes as the focus leaves the field, so the witness is the field focused while the picker
 *  shows. */
function referencePickerState(state: {
  readonly alsoCovers?: readonly [string, ...string[]];
  readonly coversOn?: ReviewState["coversOn"];
  readonly field: string;
  readonly name: string;
  readonly open: ReviewState["open"];
  readonly prepare?: ReviewState["prepare"];
}): ReviewState {
  const { alsoCovers = [], field, ...own } = state;
  return {
    ...own,
    covers: [field, ...alsoCovers],
    focusInWitness: true,
    opened: (page) => focusedWhileReferencesShow(page, field),
    opens: ["features/refs/RefPickerList.tsx"],
  };
}

/** The margin ask card's answer/question-back field. */
const MARGIN_ANSWER_FIELD = `#review-margin article[data-ask-card] textarea[data-ask-answer]${REFERENCES_FIELD}`;

/** The note field of the decline dialog the margin ask card draws in place. */
const MARGIN_DECLINE_NOTE_FIELD = `#review-margin [role="dialog"][aria-label="Decline to answer"] textarea${REFERENCES_FIELD}`;

/** The Reply field of a comment thread's card in the issue margin (`ThreadCard.tsx`). */
const MARGIN_COMMENT_REPLY_FIELD = `#review-margin article[data-testid^="margin-comment-"] textarea[aria-label="Reply"]${REFERENCES_FIELD}`;

/** The Reply field of a comment turn's thread in the Conversation list (`ThreadCard.tsx`). */
const TURN_THREAD_REPLY_FIELD = `${CONVERSATION_TURNS} > li[data-turn^="comment:"] textarea[aria-label="Reply"]${REFERENCES_FIELD}`;

/** The docked Conversation composer's field (`MentionComposer.tsx`). */
const COMPOSER_FIELD = `form[aria-label="Comment composer"] textarea[aria-label="Comment"]${REFERENCES_FIELD}`;

/** The Conversation list's ask card's answer/question-back field. */
const TURN_ANSWER_FIELD = `${CONVERSATION_TURNS} > li[data-turn^="ask:"] textarea[data-ask-answer]${REFERENCES_FIELD}`;

/** The note field of the decline dialog the Conversation list's ask card draws in place. */
const TURN_DECLINE_NOTE_FIELD = `${CONVERSATION_TURNS} > li[data-turn^="ask:"] [role="dialog"][aria-label="Decline to answer"] textarea${REFERENCES_FIELD}`;

/** The `issue-conversation` states: host of the issue header and the issue margin as every issue
 *  tab draws them, of the palette as the issue tabs draw it and of the shortcut list of the
 *  tabs that are no document, then its own Conversation list's and composer's. */
const issueConversationStates: readonly [ReviewState, ...ReviewState[]] = [
  // --- The issue header (`coversOn` every other `issue-*` entry) ---
  {
    // The header's one Details disclosure (`HeaderDetails.tsx`), after its actions.
    covers: ['[data-testid="issue-header"] [data-testid="issue-actions"] + button[aria-expanded]'],
    coversOn: OTHER_ISSUE_PAGES,
    name: "details-open",
    open: async (page) => {
      await openIssueDetails(page);
    },
    opened: (page) => page.getByTestId("issue-details"),
    opens: [],
  },
  multiSelectState({
    // A picker of the Details panel is the one `MultiSelect`, and the corpus draws one there,
    // Advances' "Edit priorities" (`IssuePriorityLine.tsx`): Labels stands outside the panel
    // (`labels-picker-open`), and Components draws no picker in a project with no architecture
    // source (`IssueComponentsLine.tsx`).
    covers: ['[data-testid="issue-details"] button[aria-haspopup="listbox"]'],
    coversOn: OTHER_ISSUE_PAGES,
    name: "details-picker-open",
    open: async (page) => {
      await openIssueDetails(page);
      await openMultiSelect(
        page,
        issueDetailsRow(page, "advances").getByRole("button", {
          exact: true,
          name: "Edit priorities",
        })
      );
    },
  }),
  multiSelectState({
    // The header's Status, Priority and Assignee (`IssueHeader.tsx`'s `issue-state` row,
    // `PriorityControl.tsx`, `AssigneeControl.tsx`): each the one `MultiSelect`, a single pick.
    covers: ['[data-testid="issue-state"] button[aria-haspopup="listbox"]'],
    coversOn: OTHER_ISSUE_PAGES,
    name: "state-picker-open",
    // The Status, the row's first.
    open: async (page) => {
      await openMultiSelect(
        page,
        page.getByTestId("issue-state").locator('button[aria-haspopup="listbox"]').first()
      );
    },
  }),
  multiSelectState({
    // The header's "Edit labels" `MultiSelect` (`IssueLabels.tsx`).
    covers: [
      '[data-testid="issue-header"] [data-testid="issue-labels"] button[aria-haspopup="listbox"]',
    ],
    coversOn: OTHER_ISSUE_PAGES,
    name: "labels-picker-open",
    open: async (page) => {
      await openMultiSelect(
        page,
        page
          .getByTestId("issue-header")
          .getByTestId("issue-labels")
          .getByRole("button", { exact: true, name: "Edit labels" })
      );
    },
  }),
  {
    // The Subscribers row's disclosure in Details (`IssueHeader.tsx`).
    covers: ['[data-testid="issue-details-subscribers"] button[aria-expanded]'],
    coversOn: OTHER_ISSUE_PAGES,
    name: "subscribers-open",
    open: async (page) => {
      await openIssueDetails(page);
      await issueDetailsRow(page, "subscribers").getByRole("button").click();
    },
    // The corpus subscribes no session to the issue, so the open disclosure draws no list
    // (`SubscribedAgents` draws none for nobody); `header-unsubscribe-open` draws one.
    opened: (page) =>
      issueDetailsRow(page, "subscribers").getByRole("button", {
        expanded: true,
        name: /^Subscribers/,
      }),
    opens: [],
  },
  {
    // The Referenced by row's disclosure in Details (`IssueHeader.tsx`).
    covers: ['[data-testid="issue-details-referenced-by"] button[aria-expanded]'],
    coversOn: OTHER_ISSUE_PAGES,
    name: "referenced-by-open",
    open: async (page) => {
      await openIssueDetails(page);
      await issueDetailsRow(page, "referenced-by").getByRole("button").click();
    },
    opened: (page) => answeredReferencedBy(page.getByTestId("issue-details")),
    opens: [],
  },
  {
    // The watcher's "Unsubscribe" in the header's Subscribed agents (`SubscribedAgents.tsx`), the
    // one trigger each subscriber row draws.
    covers: [
      '[data-testid="issue-details"] section[aria-label="Subscribed agents"] button[aria-haspopup="dialog"]',
    ],
    coversOn: OTHER_ISSUE_PAGES,
    name: "header-unsubscribe-open",
    open: async (page) => {
      await openIssueDetails(page);
      await issueDetailsRow(page, "subscribers").getByRole("button").click();
      await pressTrigger(headerUnsubscribeButton(page));
    },
    opened: (page) =>
      page.getByTestId("issue-details").getByRole("dialog", { exact: true, name: "Unsubscribe" }),
    opens: ["features/issue/UnsubscribeDialog.tsx"],
    prepare: (writes, seed) => writes.issueWatcher(seed),
    trigger: headerUnsubscribeButton,
  },
  {
    covers: [
      // The header's "Close issue" (`IssueHeader.tsx`), which asks what the open children do.
      '[data-testid="issue-header"] [data-testid="issue-actions"] button[aria-haspopup="dialog"]',
      // A closed issue's "Reopen issue", which opens the same dialog in the same mount
      // (`IssueStatusNotes.tsx`).
      '[data-testid="issue-header"] button[aria-label="Reopen issue"]',
    ],
    coversOn: OTHER_ISSUE_PAGES,
    name: "parent-status-open",
    // The dry run refuses the move, since the seeded issue has open children, so the question
    // opens before any write; it is left unanswered.
    ...pressing(closeIssueButton),
    opened: (page) => page.getByRole("dialog", { name: /^Move [A-Z]+-\d+ to Done\?$/ }),
    opens: ["features/issue/parent-status/ParentStatusDialog.tsx"],
  },

  // --- The issue margin (`coversOn` every other `issue-*` entry) ---
  {
    covers: [
      // The margin's Hide, and the collapsed margin's Show (`Margin.tsx`), as `issue-spec`'s
      // `margin-open` names them.
      'button[aria-label="Hide margin"]',
      '[data-testid="margin-rail"] button[aria-label="Show margin"]',
    ],
    coversOn: OTHER_ISSUE_PAGES,
    name: "margin-hidden",
    open: async (page) => {
      await page.getByRole("button", { exact: true, name: "Hide margin" }).click();
    },
    opened: (page) =>
      page.getByTestId("margin-rail").getByRole("button", { exact: true, name: "Show margin" }),
    opens: [],
  },
  ...askCardActionStates(marginAskHost),
  handOnState(marginAskHost),
  askerState(
    { ...marginAskHost, prepare: (writes, seed) => writes.askFollower(seed) },
    "margin-recipients-open"
  ),
  recipientRemovalState(
    { ...marginAskHost, prepare: (writes, seed) => writes.askFollower(seed) },
    "unfollow"
  ),
  recipientRemovalState(
    { ...marginAskHost, prepare: (writes, seed) => writes.issueWatcher(seed) },
    "unsubscribe"
  ),
  declineState(marginAskHost),
  referencePickerState({
    coversOn: OTHER_ISSUE_PAGES,
    // Every margin ask's same AskBody/MentionField, including an approval request's reason
    // after Request changes is picked; its name changes, but data-ask-answer does not.
    field: MARGIN_ANSWER_FIELD,
    name: "margin-answer-ref-picker-open",
    open: async (page) => {
      await openRefPickerByTyping(page.locator(MARGIN_ANSWER_FIELD));
    },
  }),
  referencePickerState({
    // The note field of the margin's decline dialog (`DeclineControl.tsx`, `MentionField.tsx`).
    coversOn: OTHER_ISSUE_PAGES,
    field: MARGIN_DECLINE_NOTE_FIELD,
    name: "margin-decline-ref-picker-open",
    open: async (page) => {
      await openAskDecline(marginAskCard(page));
      await openRefPickerByTyping(page.locator(MARGIN_DECLINE_NOTE_FIELD));
    },
  }),
  referencePickerState({
    alsoCovers: [
      // The Reply field's card, which carries its thread's expanded state (`ThreadCard.tsx`'s
      // `aria-expanded`), and its collapsed preview, the button that opens the thread and draws
      // the Reply field, which this state presses first.
      '#review-margin article[data-testid^="margin-comment-"]',
      '#review-margin article[data-testid^="margin-comment-"] > button[aria-expanded]',
    ],
    coversOn: OTHER_ISSUE_PAGES,
    // The Reply field of a comment thread's card in the margin (`ThreadCard.tsx`).
    field: MARGIN_COMMENT_REPLY_FIELD,
    name: "margin-comment-ref-picker-open",
    open: async (page) => {
      await issueMargin(page)
        .locator('article[data-testid^="margin-comment-"]')
        .filter({ hasText: "About the corpus" })
        .locator(":scope > button[aria-expanded]")
        .click();
      await openRefPickerByTyping(page.locator(MARGIN_COMMENT_REPLY_FIELD));
    },
    prepare: (writes, seed) => writes.marginComment(seed),
  }),

  // --- The palette as the issue tabs draw it, and the shortcut list of the other tabs ---
  searchOpenState({ coversOn: OTHER_ISSUE_PAGES }),
  shortcutsOpenState({ coversOn: ISSUE_SHORTCUT_PAGES }),

  // --- The Conversation list's own ---
  {
    covers: [
      // Every comment turn's "Expand thread" (`ConversationCards.tsx`'s `CommentTurn`).
      `${CONVERSATION_TURNS} > li[data-turn^="comment:"] > div > button[aria-expanded]`,
      // The turn's thread card, which carries the same expanded state, and the card's collapsed
      // preview, a button that opens the same thread (`ThreadCard.tsx`).
      `${CONVERSATION_TURNS} > li[data-turn^="comment:"] article[data-testid^="margin-comment-"]`,
      `${CONVERSATION_TURNS} > li[data-turn^="comment:"] article[data-testid^="margin-comment-"] > button[aria-expanded]`,
    ],
    name: "thread-expanded",
    open: async (page) => {
      await commentThreadTurn(page)
        .getByRole("button", { exact: true, name: "Expand thread" })
        .click();
    },
    opened: (page) =>
      commentThreadTurn(page).getByRole("button", {
        exact: true,
        expanded: true,
        name: "Collapse thread",
      }),
    opens: [],
    prepare: (writes, seed) => writes.commentThread(seed),
  },
  {
    // Every handoff turn's "Show fields" (`HandoffTurn.tsx`'s `HandoffTurn`).
    covers: [`${CONVERSATION_TURNS} > li[data-turn^="handoff:"] button[aria-expanded]`],
    name: "fields-shown",
    open: async (page) => {
      await page
        .locator(`${CONVERSATION_TURNS} > li[data-turn^="handoff:"]`)
        .getByRole("button", { exact: true, name: "Show fields" })
        .click();
    },
    opened: (page) =>
      page
        .locator(`${CONVERSATION_TURNS} > li[data-turn^="handoff:"] [data-handoff-field]`)
        .first(),
    opens: [],
    prepare: (writes, seed) => writes.handoff(seed),
  },
  ...askCardActionStates(turnAskHost),
  askerState(
    { ...turnAskHost, prepare: (writes, seed) => writes.askFollower(seed) },
    "turn-recipients-open"
  ),
  declineState(turnAskHost),
  handOnState(turnAskHost),
  recipientRemovalState(
    { ...turnAskHost, prepare: (writes, seed) => writes.askFollower(seed) },
    "unfollow"
  ),
  recipientRemovalState(
    { ...turnAskHost, prepare: (writes, seed) => writes.issueWatcher(seed) },
    "unsubscribe"
  ),

  // --- Reference pickers of the Conversation list and its composer ---
  referencePickerState({
    // The docked composer's "Comment" field (`MentionComposer.tsx`, `MentionField.tsx`).
    field: COMPOSER_FIELD,
    name: "composer-ref-picker-open",
    open: async (page) => {
      await openRefPickerByTyping(page.locator(COMPOSER_FIELD));
    },
  }),
  referencePickerState({
    // The Reply field of an expanded comment turn's thread (`ThreadCard.tsx`,
    // `MentionComposer.tsx`), a container of its own beside the margin's thread cards.
    field: TURN_THREAD_REPLY_FIELD,
    name: "turn-thread-reply-ref-picker-open",
    open: async (page) => {
      await commentThreadTurn(page)
        .getByRole("button", { exact: true, name: "Expand thread" })
        .click();
      await openRefPickerByTyping(page.locator(TURN_THREAD_REPLY_FIELD));
    },
    prepare: (writes, seed) => writes.commentThread(seed),
  }),
  referencePickerState({
    // The Conversation list's ask card's answer field (`AskBody.tsx`, `MentionField.tsx`).
    field: TURN_ANSWER_FIELD,
    name: "turn-answer-ref-picker-open",
    open: async (page) => {
      await openRefPickerByTyping(page.locator(TURN_ANSWER_FIELD));
    },
  }),
  referencePickerState({
    // The note field of the Conversation list's decline dialog (`DeclineControl.tsx`).
    field: TURN_DECLINE_NOTE_FIELD,
    name: "turn-decline-ref-picker-open",
    open: async (page) => {
      await openAskDecline(turnAskCard(page));
      await openRefPickerByTyping(page.locator(TURN_DECLINE_NOTE_FIELD));
    },
  }),
];

/** The waiting list's open question, the item the corpus draws there (`DashboardAskBody.tsx`). */
const WAITING_QUESTION =
  '#issue-dashboard-panel section[aria-label="Waiting on you"] li[data-testid^="dashboard-item-question-"]';

const waitingAskHost: AskCardStateHost = {
  card: (page) => page.locator(WAITING_QUESTION).first(),
  prefix: "waiting-",
  scope: WAITING_QUESTION,
};

/** The waiting question's answer/question-back field. */
const WAITING_ANSWER_FIELD = `${WAITING_QUESTION} textarea[data-ask-answer]${REFERENCES_FIELD}`;

/** The note field of the decline dialog the waiting question draws in place. */
const WAITING_DECLINE_NOTE_FIELD = `${WAITING_QUESTION} [role="dialog"][aria-label="Decline to answer"] textarea${REFERENCES_FIELD}`;

/** The Dashboard's states: its tiles and its waiting list's openers. */
const issueDashboardStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    // Every tile of Progress is the one `Tile` toggle (`ProgressTiles.tsx`).
    covers: ['#issue-dashboard-panel section[aria-label="Progress"] button[aria-expanded]'],
    name: "tiles-open",
    // Checks passed. Every tile of the corpus counts 0, so its list draws no entry and the
    // witness is the toggle that reads open.
    open: async (page) => {
      await page
        .locator("#issue-dashboard-panel")
        .getByRole("region", { exact: true, name: "Progress" })
        .getByRole("button", { name: /^Checks passed/ })
        .click();
    },
    opened: (page) =>
      page
        .locator("#issue-dashboard-panel")
        .getByRole("region", { exact: true, name: "Progress" })
        .getByRole("button", { expanded: true, name: /^Checks passed/ }),
    opens: [],
  },
  ...askCardActionStates(waitingAskHost),
  declineState(waitingAskHost),
  handOnState(waitingAskHost),
  askerState(
    { ...waitingAskHost, prepare: (writes, seed) => writes.askFollower(seed) },
    "waiting-recipients-open"
  ),
  recipientRemovalState(
    { ...waitingAskHost, prepare: (writes, seed) => writes.askFollower(seed) },
    "unfollow"
  ),
  recipientRemovalState(
    { ...waitingAskHost, prepare: (writes, seed) => writes.issueWatcher(seed) },
    "unsubscribe"
  ),
  referencePickerState({
    // The waiting question's answer field (`AskBody.tsx`, `MentionField.tsx`): the one reference
    // field the corpus draws in the waiting list, which holds no decision or thread item.
    field: WAITING_ANSWER_FIELD,
    name: "waiting-ref-picker-open",
    open: async (page) => {
      await openRefPickerByTyping(page.locator(WAITING_ANSWER_FIELD));
    },
  }),
  referencePickerState({
    // The note field of the waiting question's decline dialog (`DeclineControl.tsx`).
    field: WAITING_DECLINE_NOTE_FIELD,
    name: "waiting-decline-ref-picker-open",
    open: async (page) => {
      await openAskDecline(page.locator(WAITING_QUESTION).first());
      await openRefPickerByTyping(page.locator(WAITING_DECLINE_NOTE_FIELD));
    },
  }),
];

/** The Decisions tab's review section's decision card's "Change" (`DecisionCard.tsx`). */
function decisionChangeButton(page: Page): Locator {
  return page
    .locator("#issue-decisions-panel li[data-decision]")
    .getByRole("button", { exact: true, name: "Change" })
    .first();
}

/** The Change form's field (`DecisionCard.tsx`'s `ChangeForm`, `MentionField.tsx`). */
const DECISION_CHANGE_FIELD = `#issue-decisions-panel li[data-decision] form[aria-label^="Change "] textarea${REFERENCES_FIELD}`;

/** The Decisions tab's states: its review section's Change and the field of its form. */
const issueDecisionsStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    // Every decision card's "Change" in the tab (`DecisionCard.tsx`'s `DecisionActs`).
    covers: ["#issue-decisions-panel li[data-decision] button[aria-expanded]"],
    name: "decision-change-open",
    open: async (page) => {
      await decisionChangeButton(page).click();
    },
    opened: (page) =>
      page
        .locator("#issue-decisions-panel li[data-decision]")
        .getByRole("form", { name: /^Change / }),
    opens: [],
  },
  referencePickerState({
    field: DECISION_CHANGE_FIELD,
    name: "decision-change-ref-picker-open",
    open: async (page) => {
      await decisionChangeButton(page).click();
      await openRefPickerByTyping(page.locator(DECISION_CHANGE_FIELD));
    },
  }),
];

/** The plan document's row's approval chip on the Artifacts tab (`ArtifactsTab.tsx`). */
function artifactsPlanChip(page: Page): Locator {
  return page
    .locator("#issue-artifacts-panel")
    .getByTestId("artifact-plan-md")
    .getByRole("button", { name: /^Approved by plan review v\d+$/ });
}

/** The More of the Artifacts tab's control row (`ArtifactsTab.tsx`, `MoreMenu.tsx`). */
function artifactsMoreButton(page: Page): Locator {
  return control(controlRow(page.locator("#issue-artifacts-panel")), CONTROL.moreMenu);
}

/** The Artifacts tab's states: its New document, its row's More and its approval chips. */
const issueArtifactsStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    covers: {
      none: "Opened with New document (`ArtifactsTab.tsx`, `CreateDocument.tsx`), an action of the tab's control row (`BarAction`) that carries no aria-expanded or aria-haspopup, so the opener inventory reads no element of it.",
    },
    name: "new-document-open",
    // In the row's line, or among its More's items below 640 px of the row's width.
    open: async (page) => {
      await (await barActionIn(page.locator("#issue-artifacts-panel"), "New document")).click();
    },
    opened: (page) =>
      page
        .locator("#issue-artifacts-panel")
        .getByRole("form", { exact: true, name: "New document" }),
    opens: [],
  },
  {
    // The tab's control row's More (`MoreMenu.tsx`), which holds New document and Upload below
    // 640 px of the row's width, as the row beside the issue margin is at 1280 px.
    covers: [
      '#issue-artifacts-panel [data-control="control-row"] button[data-control="more-menu"]',
    ],
    name: "more-open",
    ...pressing(artifactsMoreButton),
    opened: moreMenu,
    opens: ["components/PanelTrigger.tsx", "components/MoreMenu.tsx"],
  },
  {
    // Every document row's approval chip (`ArtifactsTab.tsx`, `ApprovalChip.tsx`).
    covers: ['#issue-artifacts-panel li[data-testid^="artifact-"] button[aria-haspopup="dialog"]'],
    name: "reviews-open",
    ...pressing(artifactsPlanChip),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Reviews" }),
    opens: ["features/doc/ApprovalChip.tsx"],
  },
];

/** The Plan tab's approval chip (`PlanTab.tsx`). */
function planChip(page: Page): Locator {
  return page
    .getByTestId("plan-approval")
    .getByRole("button", { name: /^Approved by plan review v\d+$/ });
}

/** Presses the Referenced by of the first block of `blockTestId` on a document tab
 *  (`ReferencedBy.tsx`'s `BlockReferences`). */
async function openBlockReferences(page: Page, blockTestId: string): Promise<void> {
  await page
    .getByTestId(blockTestId)
    .first()
    .getByRole("button", { exact: true, name: "Referenced by" })
    .click();
}

/** The Plan tab's states: its approval chip, and a plan task's Referenced by. */
const issuePlanStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    // The tab's approval chip (`PlanTab.tsx`, `ApprovalChip.tsx`).
    covers: ['[data-testid="plan-approval"] button[aria-haspopup="dialog"]'],
    name: "reviews-open",
    ...pressing(planChip),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Reviews" }),
    opens: ["features/doc/ApprovalChip.tsx"],
  },
  {
    // Every plan task's Referenced by (`PlanTab.tsx`, `BlockReferences`). Not `coversOn`
    // `issue-verification`: opened there, the first check's panel drew "Nothing references this
    // yet." where the first task's drew its list of references (`ariaSnapshot()` of each), so
    // that tab names the state of its own.
    covers: ['[data-testid="plan-task"] button[aria-controls][aria-expanded]'],
    name: "document-referenced-by-open",
    open: async (page) => {
      await openBlockReferences(page, "plan-task");
    },
    opened: (page) => answeredReferencedBy(page.getByTestId("plan-task").first()),
    opens: [],
  },
];

/** The Verification tab's state: a check's Referenced by, which draws another panel than the Plan
 *  tab's (`issuePlanStates`). */
const issueVerificationStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    // Every verification check's Referenced by (`VerificationTab.tsx`, `BlockReferences`).
    covers: ['[data-testid="verification-check"] button[aria-controls][aria-expanded]'],
    name: "document-referenced-by-open",
    open: async (page) => {
      await openBlockReferences(page, "verification-check");
    },
    opened: (page) => answeredReferencedBy(page.getByTestId("verification-check").first()),
    opens: [],
  },
];
/** The artifact header's "Name version" trigger (`ArtifactHeader.tsx`). */
function artifactNameVersionButton(page: Page): Locator {
  return page
    .getByTestId("artifact-header")
    .getByRole("button", { exact: true, name: "Name version" });
}

/** The `issue-artifact` states: its document header (Remove, no project link) and `ArtifactDetails`
 *  (Versions, Compare versions, Referenced by), the global reference hover card host
 *  (`reference-card-open`), and its document editor's reference picker. */
const issueArtifactStates: readonly [ReviewState, ...ReviewState[]] = [
  multiSelectState({
    // The header's one version list, "Version Current" (`ArtifactHeader.tsx`, `MultiSelect`).
    covers: ['[data-testid="artifact-header"] button[aria-haspopup="listbox"]'],
    name: "version-options-open",
    open: async (page) => {
      await openMultiSelect(
        page,
        page
          .getByTestId("artifact-header")
          .getByRole("button", { exact: true, name: "Version Current" })
      );
    },
  }),
  {
    // The header's "Name version" trigger (`ArtifactHeader.tsx`, `NameVersionDialog.tsx`).
    covers: ['[data-testid="artifact-header"] button[aria-haspopup="dialog"]'],
    name: "name-version-open",
    ...pressing(artifactNameVersionButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Name this version" }),
    opens: ["features/doc/NameVersionDialog.tsx"],
  },
  {
    covers: {
      none: "Opened with Correct title (`DocumentWayBack.tsx`, `TitleForm.tsx`), a button that its form replaces and that carries no aria-expanded or aria-haspopup, so the opener inventory reads no element of it.",
    },
    name: "correct-title-open",
    open: async (page) => {
      await page
        .getByTestId("artifact-header")
        .getByRole("button", { exact: true, name: "Correct title" })
        .click();
    },
    opened: (page) =>
      page.getByTestId("artifact-header").getByRole("form", { exact: true, name: "Correct title" }),
    opens: [],
  },
  {
    // The Versions section's one "Show all versions" toggle (`ArtifactDetails.tsx`), drawn where
    // an unnamed version exists beside a named one (v1 is unnamed; v2 is named by `prepare`).
    covers: ['section[aria-label^="Versions for "] button[aria-expanded]'],
    name: "all-versions-open",
    open: async (page) => {
      await page
        .getByRole("region", { name: /^Versions for / })
        .getByRole("button", { exact: true, expanded: false, name: "Show all versions" })
        .click();
    },
    opened: (page) =>
      page.getByRole("region", { name: /^Versions for / }).getByRole("button", {
        exact: true,
        expanded: true,
        name: "Show named versions",
      }),
    opens: [],
  },
  {
    // The Compare versions section's "Show comparison" toggle (`ArtifactDetails.tsx`), drawn once
    // `prepare` writes a second version.
    covers: ['section[aria-label^="Compare versions for "] button[aria-expanded]'],
    name: "comparison-open",
    open: async (page) => {
      await page
        .getByRole("region", { name: /^Compare versions for / })
        .getByRole("button", { exact: true, expanded: false, name: "Show comparison" })
        .click();
    },
    opened: (page) =>
      page.getByRole("region", { name: /^Compare versions for / }).getByTestId("change-view"),
    opens: [],
  },
  multiSelectState({
    // Both From and To version pickers inside Compare versions are the same `CompareVersionSelect`
    // (`ArtifactDetails.tsx`, `MultiSelect.tsx`).
    covers: ['section[aria-label^="Compare versions for "] button[aria-haspopup="listbox"]'],
    name: "compare-picker-open",
    open: async (page) => {
      const section = page.getByRole("region", { name: /^Compare versions for / });
      await section
        .getByRole("button", { exact: true, expanded: false, name: "Show comparison" })
        .click();
      await openMultiSelect(page, section.locator('button[aria-haspopup="listbox"]').first());
    },
  }),
  {
    covers: {
      none: "Opened by keyboard focus on a reference link (`RefPreview.tsx`), which carries no ARIA popup or disclosure attribute.",
    },
    focusInWitness: true,
    name: "reference-card-open",
    // Keyboard focus (`:focus-visible`) opens the hover card without a hover delay
    // (`RefPreview.tsx`), so Tab puts the page in keyboard-navigation mode before focusing the
    // first inbound reference link under Referenced by.
    open: async (page) => {
      const link = page.locator('section[aria-label="Referenced by"] a[data-dispatch-ref]').first();
      await expect(link).toBeVisible();
      await page.mouse.move(0, 0);
      await page.keyboard.press("Tab");
      await link.focus();
      await expect(page.locator("#ref-preview")).toBeVisible();
    },
    opened: (page) =>
      page.locator(
        'html:has(#ref-preview) section[aria-label="Referenced by"] a[data-dispatch-ref]:focus'
      ),
    opens: [],
  },
  {
    // Every clamped excerpt's "Show more" / "Show less" disclosure inside Referenced by
    // (`ReferencedBy.tsx`'s `Excerpt`), drawn for the two verification checks citing
    // `requirements.md`.
    covers: ['section[aria-label="Referenced by"] li button[aria-expanded]'],
    name: "excerpt-expanded",
    open: async (page) => {
      const toggle = page
        .locator('section[aria-label="Referenced by"]')
        .getByRole("button", { exact: true, expanded: false, name: "Show more" })
        .first();
      await expect(toggle).toBeVisible();
      await toggle.click();
    },
    opened: (page) =>
      page
        .locator('section[aria-label="Referenced by"]')
        .getByRole("button", { exact: true, expanded: true, name: "Show less" })
        .first(),
    opens: [],
  },
  referencePickerState({
    // The artifact page's document editor (`ProofDocument.tsx`, `DocumentRefPicker.tsx`).
    field: DOCUMENT_EDITOR_FIELD,
    name: "editor-ref-picker-open",
    open: async (page) => {
      const field = page.locator(DOCUMENT_EDITOR_FIELD);
      await expect(field).toBeVisible();
      await field.getByRole("heading", { name: "What the review layers open" }).click();
      await page.keyboard.type(" @");
    },
  }),
];

/** Every page whose palette is the generic palette `priority/search-open` hosts.
 *  `agent-workspace`, with no agent open, enables none of the workspace's actions
 *  (`MountedLiveViews.tsx`, `OpenAgentsColumn.tsx`), so its palette offers the generic rows;
 *  `agent-live`, whose open view enables some, names its own. */
const GENERIC_PALETTE_PAGES: readonly string[] = [
  "answers",
  "agent-artifact",
  "agent-workspace",
  "broadcast",
  "broadcasts",
  "credentials-machine",
  "delivery",
  "machine",
  "machines",
  "not-found",
  "person",
  "pipeline",
  "priorities",
  "priorities-in-flight",
  "priorities-backlog",
  "settings",
];

/** Every page whose shortcut list is the generic list `answers/shortcuts-open` hosts.
 *  `agent-live` and `agent-workspace` list the workspace's keys in a section of their own
 *  (`workspaceShortcuts`), so each names its own. */
const GENERIC_SHORTCUT_PAGES: readonly string[] = [
  "agent-artifact",
  "broadcast",
  "broadcasts",
  "credentials-machine",
  "delivery",
  "machine",
  "machines",
  "not-found",
  "person",
  "pipeline",
  "settings",
];

/** The three per-table column states (Columns dialog, text column filter dialog, multi-select
 *  column filter listbox) scoped to `scope`, shared by `project-issues`, `priority`,
 *  `priorities`, `priorities-in-flight` and `priorities-backlog`. */
function tableColumnStates(scope: string): readonly [ReviewState, ReviewState, ReviewState] {
  const columnsTrigger = `${scope} button[data-control="columns-menu"]`;
  const dialogFilterTrigger = `${scope} button[data-control="column-filter"][aria-haspopup="dialog"]`;
  const listboxFilterTrigger = `${scope} button[data-control="column-filter"][aria-haspopup="listbox"]`;
  return [
    {
      // The table's "Columns" trigger (`ColumnsMenu.tsx`, `PanelTrigger`).
      covers: [columnsTrigger],
      name: "columns-open",
      ...pressing((page) => page.locator(columnsTrigger)),
      opened: (page) => page.getByRole("dialog", { exact: true, name: "Columns" }),
      opens: ["components/PanelTrigger.tsx"],
    },
    {
      // Every text-column filter funnel in this table is the same `PanelTrigger`
      // (`ColumnFilter.tsx`).
      covers: [dialogFilterTrigger],
      name: "column-filter-dialog-open",
      ...pressing((page) => page.locator(dialogFilterTrigger).first()),
      opened: (page) => page.getByRole("dialog", { name: /^Filter / }),
      opens: ["components/PanelTrigger.tsx"],
    },
    multiSelectState({
      // Every multi-select column filter funnel in this table is the same `MultiSelect`
      // (`ColumnFilter.tsx`).
      covers: [listboxFilterTrigger],
      name: "column-filter-listbox-open",
      open: async (page) => {
        await openMultiSelect(page, page.locator(listboxFilterTrigger).first());
      },
    }),
  ];
}

/** The Change answer card's answer field on `/answers` (`AnswersPage.tsx`, `AskBody.tsx`,
 *  `MentionField.tsx`). */
const ANSWERS_CHANGE_FIELD = `section[aria-label="Answered by you"] article[data-ask-card] textarea${REFERENCES_FIELD}`;

/** The change-mode ask card on `/answers` (`AnswersPage.tsx`, `AskCard.tsx`). */
function answersChangeCard(page: Page): Locator {
  return page.locator('section[aria-label="Answered by you"] article[data-ask-card]').first();
}

/** Opens the first changeable answer row's change-mode card on `/answers` and waits for its card. */
async function openChangeAnswer(page: Page): Promise<Locator> {
  await page
    .locator('section[aria-label="Answered by you"]')
    .getByRole("button", { exact: true, name: "Change answer" })
    .first()
    .click();
  const card = answersChangeCard(page);
  await expect(card).toBeVisible();
  return card;
}

/** Opens the state-specific answered rewrite, not whichever older answer happens to sort first. */
async function openRewrittenAnswer(page: Page): Promise<void> {
  await page
    .locator("li[data-answer-row]")
    .filter({ hasText: REVIEW_REWRITTEN_QUESTION })
    .getByRole("button", { exact: true, name: "Change answer" })
    .click();
  await expect(answersChangeCard(page)).toBeVisible();
}

/** The Answers page's states: host of the generic shortcut list (`coversOn` every page that draws
 *  it), plus its Change answer form, that card's own disclosures/Unfollow and its reference
 *  picker. */
const answersStates: readonly [ReviewState, ...ReviewState[]] = [
  shortcutsOpenState({ coversOn: GENERIC_SHORTCUT_PAGES }),
  {
    covers: {
      none: 'Opened with "Change answer" (`AnswersPage.tsx`), a button that unmounts once the change card opens and carries no aria-expanded or aria-haspopup.',
    },
    name: "change-answer-open",
    open: async (page) => {
      await openChangeAnswer(page);
    },
    opened: (page) => answersChangeCard(page).locator("form").first(),
    opens: [],
  },
  askerState(
    {
      card: answersChangeCard,
      enter: openChangeAnswer,
      scope: 'section[aria-label="Answered by you"] article[data-ask-card]',
    },
    "change-answer-askers-open",
    true
  ),
  askerState(
    {
      card: answersChangeCard,
      enter: openChangeAnswer,
      scope: 'section[aria-label="Answered by you"] article[data-ask-card]',
    },
    "change-answer-recipients-open"
  ),
  recipientRemovalState(
    {
      card: answersChangeCard,
      enter: openChangeAnswer,
      prefix: "change-answer-",
      scope: 'section[aria-label="Answered by you"] article[data-ask-card]',
    },
    "unfollow"
  ),
  recipientRemovalState(
    {
      card: answersChangeCard,
      enter: openRewrittenAnswer,
      prefix: "change-answer-",
      prepare: async (writes, seed) => {
        await writes.rewrittenAnswer(seed);
        await writes.issueWatcher(seed);
      },
      scope: 'section[aria-label="Answered by you"] article[data-ask-card]',
    },
    "unsubscribe"
  ),
  {
    // Changing an answered question draws Save answer/Cancel, not the open ask's split menu.
    covers: {
      none: "Define is opened with the card's d key after selecting its question's words.",
    },
    name: "change-answer-define-open",
    open: async (page, { seed, writes }) => {
      const card = await openChangeAnswer(page);
      await card.locator(ASKER_TRIGGER).focus();
      const words = await selectAskWords(card);
      await writes.prepareAskDefinition(words, REVIEW_DEFINITION, `dispatch://${seed.issue}/spec`);
      const response = page.waitForResponse(
        (result) =>
          result.request().method() === "POST" &&
          new URL(result.url()).pathname === "/api/v1/definitions"
      );
      await page.keyboard.press("d");
      await finishDefinition(page, writes, response);
    },
    opened: definedAsk,
    opens: ["features/inbox/DefinePopover.tsx"],
  },
  ...[false, true].map(
    (original): ReviewState => ({
      covers: {
        none: "Change answer shows an existing rewrite; its Rewritten/Original toggle has no popup mark.",
      },
      name: `change-answer-${original ? "original" : "rewritten"}-view`,
      open: async (page) => {
        await openRewrittenAnswer(page);
        const card = answersChangeCard(page);
        await expect(card.locator('[data-ask-rewrite="rewritten"]')).toHaveAttribute(
          "aria-pressed",
          "false"
        );
        await expect(card).toContainText(REVIEW_REWRITTEN_QUESTION);
        await card.locator('[data-ask-rewrite="rewritten"]').click();
        await expect(card).toContainText(REVIEW_REWRITE_QUESTION);
        if (!original) {
          await card.locator('[data-ask-rewrite="original"]').click();
          await expect(card).toContainText(REVIEW_REWRITTEN_QUESTION);
        }
      },
      opened: (page) =>
        answersChangeCard(page).filter({
          has: page.locator(
            `button[data-ask-rewrite="${original ? "original" : "rewritten"}"][aria-pressed="${original}"]`
          ),
        }),
      opens: [],
      prepare: (writes, seed) => writes.rewrittenAnswer(seed),
    })
  ),
  referencePickerState({
    // The Change answer card's answer field (`AnswersPage.tsx`, `AskBody.tsx`, `MentionField.tsx`).
    field: ANSWERS_CHANGE_FIELD,
    name: "change-answer-ref-picker-open",
    open: async (page) => {
      await openChangeAnswer(page);
      await openRefPickerByTyping(page.locator(ANSWERS_CHANGE_FIELD).first());
    },
  }),
];

/** The Agents page's list (`AgentsPage.tsx`): its filter bar, its selection header, its rows and
 *  its broadcast composer all stand in it. */
const AGENTS_REGION = 'section[aria-label="Agents"]';

/** The Agents page's "Filter · N" (`AgentsPage.tsx`'s `AgentFilterBar`, `PanelTrigger`). */
function agentsFilterButton(page: Page): Locator {
  return page.locator(
    `${AGENTS_REGION} [data-control="control-row"] button[data-control="panel-trigger"]`
  );
}

/** Opens the Agents page's Filter panel from its trigger and waits for the Filter dialog. */
async function openAgentsFilterPanel(page: Page): Promise<Locator> {
  await pressTrigger(agentsFilterButton(page));
  const dialog = page.getByRole("dialog", { exact: true, name: "Filter" });
  await expect(dialog).toBeVisible();
  return dialog;
}

/** The group heading `agents/group-folded` folded on each page, by its test id. */
const foldedAgentGroups = new WeakMap<Page, string>();

/** The heading of the group `agents/group-folded` folded on `page`, while it reads folded. */
function foldedAgentGroupToggle(page: Page): Locator {
  const testId = foldedAgentGroups.get(page);
  if (testId === undefined)
    throw new Error("agents/group-folded: no group was folded on this page");
  return page.locator(`${AGENTS_REGION} button[data-testid="${testId}"][aria-expanded="false"]`);
}

/** The session whose card an `agents` state opened on each page. */
const openedAgentCards = new WeakMap<Page, string>();

/** The card an `agents` state opened on `page`. */
function openedAgentCard(page: Page): Locator {
  const session = openedAgentCards.get(page);
  if (session === undefined) throw new Error("agents: no agent card was opened on this page");
  return page.locator(`${AGENTS_REGION} [data-agent-row="${session}"]`);
}

/** The composer's field of an open agent card (`AgentMessageComposer.tsx`, `MentionComposer.tsx`). */
const CARD_COMPOSER_FIELD = `${AGENTS_REGION} [data-agent-row] [data-agent-composer] textarea${REFERENCES_FIELD}`;

/** The broadcast composer's field (`AgentsPage.tsx`'s `BroadcastComposer`, `MentionField.tsx`). */
const BROADCAST_FIELD = `${AGENTS_REGION} section[aria-label="Broadcast"] textarea${REFERENCES_FIELD}`;

/** Opens the first drawn agent's card by its name toggle (`AgentsPage.tsx`'s `AgentRow`) and
 *  waits for its composer. The list is windowed, so the row is one the window drew and did not
 *  keep hidden (`shownAgentRows` in `e2e/agents.ts`). */
async function openAgentCard(page: Page): Promise<Locator> {
  const row = page.locator(`${AGENTS_REGION} [data-agent-row]:not([hidden])`).first();
  await expect(row).toBeVisible();
  openedAgentCards.set(page, (await row.getAttribute("data-agent-row")) ?? "");
  const card = openedAgentCard(page);
  const toggle = card.locator("button[data-agent-toggle]");
  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  await expect(card.locator("[data-agent-composer] textarea").first()).toBeVisible();
  return card;
}

/** Selects every matching agent with the list's select-all checkbox and waits for the
 *  broadcast composer it draws. */
async function selectAllAgents(page: Page): Promise<Locator> {
  await page
    .locator(AGENTS_REGION)
    .getByRole("checkbox", { exact: true, name: "Select all matching agents" })
    .check();
  const broadcast = page.getByRole("region", { exact: true, name: "Broadcast" });
  await expect(broadcast).toBeVisible();
  return broadcast;
}

/** The Agents page's states: its Filter panel, its group folds, an agent's card with its Issue
 *  list and its composer's picker, the broadcast composer with its Delivery mode and its picker,
 *  and the palette and shortcut list as this page draws them. */
const agentsStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    // The filter bar's one "Filter · N" (`AgentFilterBar`, `PanelTrigger`).
    covers: [`${AGENTS_REGION} [data-control="control-row"] button[data-control="panel-trigger"]`],
    name: "filter-open",
    open: async (page) => {
      await openAgentsFilterPanel(page);
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Filter" }),
    opens: ["components/PanelTrigger.tsx"],
    trigger: agentsFilterButton,
  },
  multiSelectState({
    // Each of the Filter panel's three lists (Group, Machine, Role) is the same `MultiSelect`
    // (`AgentFilterBar`).
    covers: [
      '[role="dialog"][aria-label="Filter"] button[aria-haspopup="listbox"][aria-label^="Filter by "]',
    ],
    name: "filter-picker-open",
    open: async (page) => {
      const dialog = await openAgentsFilterPanel(page);
      await openMultiSelect(page, dialog.locator('button[aria-haspopup="listbox"]').first());
    },
  }),
  {
    // Every group's heading is the one `GroupHeading` toggle (`AgentsPage.tsx`).
    covers: [`${AGENTS_REGION} button[data-testid^="agents-group-toggle-"]`],
    name: "group-folded",
    // The first open group, read by its heading's test id and by the group its rows carry
    // (`data-agent-section`); a press folds it, and its rows leave the list.
    open: async (page) => {
      const toggle = page
        .locator(
          `${AGENTS_REGION} button[data-testid^="agents-group-toggle-"][aria-expanded="true"]`
        )
        .first();
      await expect(toggle).toBeVisible();
      const testId = (await toggle.getAttribute("data-testid")) ?? "";
      const group = testId.replace(/^agents-group-toggle-/u, "");
      const rows = page.locator(
        `${AGENTS_REGION} [data-agent-row][data-agent-section="${group}"]:not([hidden])`
      );
      await expect(
        rows.first(),
        `the group ${group} draws its rows before it is folded`
      ).toBeVisible();
      foldedAgentGroups.set(page, testId);
      await page.locator(`${AGENTS_REGION} button[data-testid="${testId}"]`).click();
      await expect(foldedAgentGroupToggle(page)).toBeVisible();
      await expect(rows).toHaveCount(0);
    },
    opened: foldedAgentGroupToggle,
    opens: [],
  },
  {
    // Every agent's name toggle is the one `AgentRow` toggle, which opens its card's details.
    covers: [`${AGENTS_REGION} [data-agent-row] button[data-agent-toggle]`],
    name: "agent-card-open",
    open: async (page) => {
      await openAgentCard(page);
    },
    opened: (page) => openedAgentCard(page).locator("[data-agent-composer]"),
    opens: [],
  },
  multiSelectState({
    // Every open card's Issue list is the one `MultiSelect` `AgentMessageComposer` draws.
    covers: [
      `${AGENTS_REGION} [data-agent-row] [data-agent-composer] button[data-agent-issue-picker]`,
    ],
    name: "issue-picker-open",
    open: async (page) => {
      const card = await openAgentCard(page);
      await openMultiSelect(page, card.locator("button[data-agent-issue-picker]"));
    },
  }),
  {
    covers: {
      none: "Opened with the select-all checkbox (`SelectionHeader`), a checkbox that carries no aria-expanded or aria-haspopup, so the opener inventory reads no element of it.",
    },
    name: "all-agents-selected",
    // The checkbox keeps the focus in the selection header, and the region that shows the state
    // open is drawn apart, under the list, so the walk starts from the start of the page.
    open: async (page) => {
      await selectAllAgents(page);
    },
    opened: (page) => page.getByRole("region", { exact: true, name: "Broadcast" }),
    opens: [],
  },
  multiSelectState({
    // The broadcast composer's one Delivery mode list, a single-choice `MultiSelect`.
    covers: [`${AGENTS_REGION} section[aria-label="Broadcast"] button[aria-haspopup="listbox"]`],
    name: "delivery-mode-open",
    open: async (page) => {
      const broadcast = await selectAllAgents(page);
      await openMultiSelect(page, broadcast.locator('button[aria-haspopup="listbox"]'));
    },
  }),

  // --- The reference pickers ---
  referencePickerState({
    // Every open card's composer field (`AgentMessageComposer.tsx`, `MentionComposer.tsx`).
    field: CARD_COMPOSER_FIELD,
    name: "card-composer-ref-picker-open",
    open: async (page) => {
      const card = await openAgentCard(page);
      await openRefPickerByTyping(
        card.locator(`[data-agent-composer] textarea${REFERENCES_FIELD}`).first()
      );
    },
  }),
  referencePickerState({
    // The broadcast composer's one field (`BroadcastComposer`, `MentionField.tsx`).
    field: BROADCAST_FIELD,
    name: "broadcast-ref-picker-open",
    open: async (page) => {
      await selectAllAgents(page);
      await openRefPickerByTyping(page.locator(BROADCAST_FIELD));
    },
  }),

  // --- The palette and the shortcut list as this page draws them ---
  // The rail's Search button is pressed since `/` here focuses the page's own search field.
  searchOpenState(),
  shortcutsOpenState({
    // From a focus outside the page's search field. The list differs from the generic one
    // `answers/shortcuts-open` hosts by its Agents section, the page's own keys
    // (`features/agents/keyboard.ts`), which the witness holds.
    open: shortcutsFromNoField,
    opened: (page) =>
      page
        .getByRole("dialog", { exact: true, name: "Keyboard shortcuts" })
        .filter({ has: page.getByRole("region", { exact: true, name: "Agents" }) }),
  }),
];

/** The Priority page's description editor (`PriorityPage.tsx`, `PriorityDescription.tsx`). */
const PRIORITY_DESCRIPTION_FIELD = `section[aria-label="Description"] ${REFERENCES_FIELD}`;

/** The `priority` states: host of the generic palette and of the table pages' shortcut list, its
 *  work table's own columns, its description disclosure and its description editor's reference
 *  picker. */
const priorityStates: readonly [ReviewState, ...ReviewState[]] = [
  searchOpenState({ coversOn: GENERIC_PALETTE_PAGES }),
  shortcutsOpenState({ coversOn: ["priorities-in-flight", "priorities-backlog"] }),
  ...tableColumnStates('section[aria-label="Work advancing this priority"]'),
  {
    // The Description section's DisclosureToggle (`PriorityPage.tsx`), drawn expanded at settle.
    covers: ['section[aria-label="Description"] > button[aria-expanded]'],
    name: "description-folded",
    open: async (page) => {
      await page
        .locator('section[aria-label="Description"]')
        .getByRole("button", { exact: true, name: "Description" })
        .click();
    },
    opened: (page) =>
      page
        .locator('section[aria-label="Description"]')
        .getByRole("button", { exact: true, expanded: false, name: "Description, closed" }),
    opens: [],
  },
  referencePickerState({
    // The priority description's Proof editor (`PriorityDescription.tsx`, `DocumentRefPicker.tsx`).
    field: PRIORITY_DESCRIPTION_FIELD,
    name: "description-ref-picker-open",
    open: async (page) => {
      const field = page.locator(PRIORITY_DESCRIPTION_FIELD);
      await expect(field).toBeVisible();
      await field.click();
      await field.pressSequentially(" @");
    },
  }),
];

/** The Priorities table's View trigger (`PrioritiesTable.tsx`, `DisplayMenu.tsx`). */
function prioritiesViewButton(page: Page): Locator {
  return page.locator('#priorities-order-panel button[data-control="display-menu"]');
}

/** The description editor inside an opened priority row (`priorities-columns.tsx`,
 *  `PriorityDescription.tsx`). */
const PRIORITIES_ROW_DESCRIPTION_FIELD = `#priorities-order-panel tr[data-priority-row] ${REFERENCES_FIELD}`;

/** The `priorities` states: its own shortcut list, its View and Columns dialogs, its column
 *  filters, an opened priority row and the New priority form. */
const prioritiesStates: readonly [ReviewState, ...ReviewState[]] = [
  shortcutsOpenState(),
  {
    // The priorities table's "View" trigger (`priority-table-controls.tsx`, `DisplayMenu.tsx`).
    covers: ['#priorities-order-panel button[data-control="display-menu"]'],
    name: "view-open",
    ...pressing(prioritiesViewButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "View" }),
    opens: ["components/PanelTrigger.tsx"],
  },
  ...tableColumnStates("#priorities-order-panel"),
  {
    // Every priority row's "Open #n …" disclosure (`priorities-columns.tsx`'s `OrderCell`).
    covers: ["#priorities-order-panel tr[data-priority-row] td button[aria-expanded]"],
    name: "row-open",
    open: async (page) => {
      await page
        .locator('#priorities-order-panel tr[data-priority-row] td button[aria-expanded="false"]')
        .first()
        .click();
    },
    opened: (page) => page.locator(PRIORITIES_ROW_DESCRIPTION_FIELD).first(),
    opens: [],
  },
  referencePickerState({
    // The opened priority row's Proof editor (`priorities-columns.tsx`, `PriorityDescription.tsx`,
    // `DocumentRefPicker.tsx`).
    field: PRIORITIES_ROW_DESCRIPTION_FIELD,
    name: "row-description-ref-picker-open",
    open: async (page) => {
      await page
        .locator('#priorities-order-panel tr[data-priority-row] td button[aria-expanded="false"]')
        .first()
        .click();
      const field = page.locator(PRIORITIES_ROW_DESCRIPTION_FIELD).first();
      await expect(field).toBeVisible();
      await field.click();
      await field.pressSequentially(" @");
    },
  }),
  {
    covers: {
      none: 'Opened with "New priority" (`NewPriority.tsx`), an action of the table\'s control row (`BarAction`) that carries no aria-expanded or aria-haspopup, so the opener inventory reads no element of it.',
    },
    name: "new-priority-open",
    // In the row's line, or among its More's items below 640 px of the row's width.
    open: async (page) => {
      await (await barActionIn(page.locator("#priorities-order-panel"), "New priority")).click();
    },
    opened: (page) =>
      page.locator("#priorities-order-panel").getByRole("form", {
        exact: true,
        name: "New priority",
      }),
    opens: [],
  },
];

/** The `priorities-in-flight` states: its table's own columns. */
const prioritiesInFlightStates: readonly [ReviewState, ...ReviewState[]] =
  tableColumnStates("#priorities-none-panel");

/** The `priorities-backlog` states: its table's own columns. */
const prioritiesBacklogStates: readonly [ReviewState, ...ReviewState[]] = tableColumnStates(
  "#priorities-backlog-panel"
);

/** The Settings page's state: its shared `MultiSelect` pickers. */
const settingsStates: readonly [ReviewState, ...ReviewState[]] = [
  multiSelectState({
    // Every listbox picker on Settings ("Default assignee", "Default assignee of KEY", "Source
    // project", "Legion project", which read "alice" and "Choose a project" on the review
    // corpus) is the same `MultiSelect` component (`ProjectsSection.tsx`,
    // `ArchitectureSourcesSection.tsx`, `LegionDaemonsSection.tsx`).
    covers: ['#main-content button[aria-haspopup="listbox"]'],
    name: "assignee-picker-open",
    open: async (page) => {
      await openMultiSelect(
        page,
        page.locator('#main-content button[aria-haspopup="listbox"]').first()
      );
    },
  }),
];

/** The Delivery page's "Filter · N" trigger (`DeliveryPage.tsx`, `PanelTrigger`). */
function deliveryFilterButton(page: Page): Locator {
  return page.locator(
    '#main-content [data-control="control-row"] button[data-control="panel-trigger"]'
  );
}

/** The "Edit groups" trigger inside Delivery's Filter dialog (`DeliveryPage.tsx`). */
function deliveryEditGroupsButton(page: Page): Locator {
  return page
    .getByRole("dialog", { exact: true, name: "Filter" })
    .getByRole("button", { exact: true, name: "Edit groups" });
}

/** Opens Delivery's Filter panel from its trigger and waits for the Filter dialog. */
async function openDeliveryFilterPanel(page: Page): Promise<Locator> {
  await pressTrigger(deliveryFilterButton(page));
  const dialog = page.getByRole("dialog", { exact: true, name: "Filter" });
  await expect(dialog).toBeVisible();
  return dialog;
}

/** Switches Delivery from Timeline to List and waits for pull request rows. */
async function openDeliveryList(page: Page): Promise<Locator> {
  await page.getByRole("button", { exact: true, name: "List" }).click();
  const rows = page.locator("tbody tr[data-pr-row]");
  await expect(rows.first()).toBeVisible();
  return rows;
}

/** Run #500's "deployed, open deploy run #500" trigger in Delivery's List (`PRList.tsx`):
 *  `review-seed.ts` also seeds `seedPipelineRows` whose run #601 falls outside the 2024-06-01
 *  timeline window, so pressing run #500 opens the full deploy details dialog
 *  (`e2e/delivery.e2e.ts`). */
function deliveryDeployDetailsButton(page: Page): Locator {
  return page.getByRole("button", { exact: true, name: "deployed, open deploy run #500" });
}

/** The Delivery page's states: Filter, its facets and Repository picker, Session groups editor,
 *  Window and Color merges by pickers, Definitions disclosure, and PR, deploy and failure
 *  drill-down dialogs. */
const deliveryStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    // The control row's "Filter · N" trigger (`DeliveryPage.tsx`, `PanelTrigger`).
    covers: ['#main-content [data-control="control-row"] button[data-control="panel-trigger"]'],
    name: "filter-open",
    ...pressing(deliveryFilterButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Filter" }),
    opens: ["components/PanelTrigger.tsx"],
  },
  multiSelectState({
    // Every non-Repository facet inside the Filter panel is the same `Facet` (`MultiSelect`)
    // component (`DeliveryPage.tsx`).
    covers: [
      '[role="dialog"][aria-label="Filter"] button[aria-haspopup="listbox"]:not([aria-label^="Repository:"])',
    ],
    name: "facet-picker-open",
    open: async (page) => {
      const dialog = await openDeliveryFilterPanel(page);
      await openMultiSelect(
        page,
        dialog.locator('button[aria-haspopup="listbox"]:not([aria-label^="Repository:"])').first()
      );
    },
  }),
  multiSelectState({
    // The Repository facet inside the Filter panel (`DeliveryPage.tsx`, `MultiSelect`).
    covers: [
      '[role="dialog"][aria-label="Filter"] button[aria-haspopup="listbox"][aria-label^="Repository:"]',
    ],
    name: "repository-picker-open",
    open: async (page) => {
      const dialog = await openDeliveryFilterPanel(page);
      await openMultiSelect(page, dialog.getByRole("button", { name: /^Repository:/ }));
    },
  }),
  {
    // The "Edit groups" trigger inside the Filter panel (`DeliveryPage.tsx`,
    // `SessionGroupsEditor.tsx`).
    covers: ['[role="dialog"][aria-label="Filter"] button[aria-haspopup="dialog"]'],
    name: "groups-editor-open",
    open: async (page) => {
      await openDeliveryFilterPanel(page);
      await pressTrigger(deliveryEditGroupsButton(page));
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Session groups" }),
    opens: ["features/delivery/SessionGroupsEditor.tsx"],
    trigger: deliveryEditGroupsButton,
  },
  multiSelectState({
    // The Window single-choice `MultiSelect` (`WindowControl.tsx`).
    covers: ["#main-content button[data-delivery-window]"],
    name: "window-open",
    open: async (page) => {
      await openMultiSelect(page, page.locator("#main-content button[data-delivery-window]"));
    },
  }),
  multiSelectState({
    // The "Color merges by" single-choice `MultiSelect` (`DeliveryPage.tsx`).
    covers: [
      '#main-content span[aria-hidden="true"] + span[hidden] + button[aria-haspopup="listbox"]:not([data-delivery-window])',
    ],
    name: "color-by-open",
    open: async (page) => {
      await openMultiSelect(page, page.getByRole("button", { name: /^Color merges by\b/ }));
    },
  }),
  {
    // The "Definitions & alternatives" disclosure (`MeasuresPanel.tsx`, `DisclosureToggle`).
    covers: ['[data-testid="measures-strip"] + div > button[aria-expanded]'],
    name: "definitions-open",
    open: async (page) => {
      await page.getByRole("button", { exact: true, name: "Definitions & alternatives" }).click();
    },
    opened: (page) =>
      page
        .locator("#main-content")
        .getByRole("table", { exact: true, name: "Per day (UTC), newest first" }),
    opens: [],
  },
  multiSelectState({
    // Every column-filter funnel in Delivery's List mode (Issue, Parent agent, Author, Deployed,
    // Rework) is the same `ColumnFilter` (`MultiSelect`) component (`PRList.tsx`).
    covers: [
      '[data-testid="delivery-pr-list"] button[data-control="column-filter"][aria-haspopup="listbox"]',
    ],
    name: "list-column-filter-open",
    open: async (page) => {
      await openDeliveryList(page);
      await openMultiSelect(
        page,
        page
          .locator(
            '[data-testid="delivery-pr-list"] button[data-control="column-filter"][aria-haspopup="listbox"]'
          )
          .first()
      );
    },
  }),
  {
    covers: {
      none: "Opened by switching to List and clicking a pull request row (`tr[data-pr-row]`, `PRList.tsx`), which is a table row and carries no opener attribute.",
    },
    name: "pr-details-open",
    open: async (page) => {
      const rows = await openDeliveryList(page);
      await rows.first().click();
    },
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Details" }),
    opens: ["features/delivery/DrillDown.tsx"],
  },
  {
    // Every deployed pull request row's deploy run button (`PRList.tsx`'s `Deployed`,
    // `DrillDown.tsx`).
    covers: ['tbody tr[data-pr-row] button[aria-haspopup="dialog"]'],
    name: "deploy-details-open",
    open: async (page) => {
      await openDeliveryList(page);
      await pressTrigger(deliveryDeployDetailsButton(page));
    },
    opened: (page) =>
      page
        .getByRole("dialog", { exact: true, name: "Details" })
        .filter({ has: page.getByRole("heading", { exact: true, name: "Deploy: run #500" }) }),
    opens: ["features/delivery/DrillDown.tsx"],
    trigger: deliveryDeployDetailsButton,
  },
  {
    covers: {
      none: "Opened by clicking run 501's failure triangle on the timeline canvas (`Timeline.tsx`), which has no element the opener inventory reads.",
    },
    name: "failure-details-open",
    open: async (page) => {
      await page.getByTestId("delivery-chart").scrollIntoViewIfNeeded();
      await expect
        .poll(async () => {
          const reading = await chartReading(page, FAILURE_501);
          return {
            painted: reading?.position != null,
            tookItsHost: reading?.tookItsHost === true,
          };
        })
        .toEqual({ painted: true, tookItsHost: true });
      await clickShape(page, FAILURE_501);
    },
    opened: (page) =>
      page.getByRole("dialog", { exact: true, name: "Details" }).filter({
        has: page.getByRole("heading", { exact: true, name: "Pipeline failure: run #501" }),
      }),
    opens: ["features/delivery/DrillDown.tsx"],
  },
];

/** The live view's "What the message box does" (`MessageBoxHelp.tsx`), which carries
 *  `aria-haspopup="dialog"`. */
function agentHelpButton(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-help");
}

/** The live view's context ring (`ContextRing.tsx`), drawn once the session has reported how full
 *  its window is, which carries `aria-haspopup="dialog"`. */
function contextRingButton(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-context-ring");
}

/** The live view's message box (`AgentThread.tsx`), one field that opens two pickers: by the
 *  picker each selector names it for, as the opener rows read a picker field once per picker. */
const AGENT_REFERENCES_FIELD = `${FRONT_LIVE_VIEW} textarea[data-agent-message]${REFERENCES_FIELD}`;
const AGENT_SLASH_COMMANDS_FIELD = `${FRONT_LIVE_VIEW} textarea[data-agent-message]${pickerFieldSelector(PICKER.slashCommands)}`;

/** The `agent-live` states: the live view's own openers, each drawn by the replay
 *  `ReviewWrites.prepareAgentLive` publishes, and its palette and shortcut list, which hold the
 *  agent workspace's keys that the open view enables. */
const agentLiveStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    // The live view's one question mark under the message box (`MessageBoxHelp.tsx`).
    covers: [`${FRONT_LIVE_VIEW} button[data-testid="agent-help"]`],
    name: "help-open",
    ...pressing(agentHelpButton),
    opened: (page) =>
      frontLiveView(page).getByRole("dialog", { exact: true, name: "What the message box does" }),
    opens: ["features/agent-view/MessageBoxHelp.tsx"],
  },
  {
    // The live view's one context ring, beside the question mark (`ContextRing.tsx`).
    covers: [`${FRONT_LIVE_VIEW} button[data-testid="agent-context-ring"]`],
    name: "context-open",
    ...pressing(contextRingButton),
    opened: (page) =>
      frontLiveView(page).getByRole("dialog", { exact: true, name: "Context window" }),
    opens: ["components/ContextRing.tsx"],
  },
  {
    // Every tool call's fold (`AgentThread.tsx`'s `ToolCall`): one component, drawn for each call
    // a turn holds.
    covers: [`${FRONT_LIVE_VIEW} [data-testid="agent-tool-call"] > button[aria-expanded]`],
    name: "tool-call-open",
    open: async (page) => {
      await frontLiveView(page).getByTestId("agent-tool-call").getByRole("button").click();
    },
    opened: (page) => frontLiveView(page).getByTestId("agent-tool-result"),
    opens: [],
  },
  {
    // The message box's references (`ReferenceTriggers.tsx`), which a typed `@` opens.
    covers: [AGENT_REFERENCES_FIELD],
    focusInWitness: true,
    name: "message-ref-picker-open",
    open: async (page) => {
      await openRefPickerByTyping(page.locator(AGENT_REFERENCES_FIELD));
    },
    opened: (page) => focusedWhileReferencesShow(page, AGENT_REFERENCES_FIELD),
    opens: ["features/agent-view/ReferenceTriggers.tsx"],
  },
  {
    // The same box's slash commands (`AgentThread.tsx`'s `SlashCommands`), which a `/` at the
    // start of the message opens, as `e2e/agent-view.e2e.ts` opens them.
    covers: [AGENT_SLASH_COMMANDS_FIELD],
    focusInWitness: true,
    name: "slash-commands-open",
    open: async (page) => {
      const field = page.locator(AGENT_SLASH_COMMANDS_FIELD);
      await expect(field).toBeVisible();
      await field.focus();
      await field.pressSequentially("/");
    },
    opened: (page) =>
      page.locator(
        `html:has([role="listbox"][aria-label="Slash commands"]) ${AGENT_SLASH_COMMANDS_FIELD}:focus`
      ),
    opens: ["features/agent-view/AgentThread.tsx"],
  },

  // --- The palette and the shortcut list as the live view draws them ---
  // The palette differs from the generic one `priority/search-open` hosts by the workspace's
  // actions the open view enables, "Close active pane" and "Focus left pane"
  // (`MountedLiveViews.tsx`).
  searchOpenState(),
  shortcutsOpenState({
    // From a focus outside the message box. The list differs from the generic one
    // `answers/shortcuts-open` hosts by its Agent workspace section, which the witness holds.
    open: shortcutsFromNoField,
    opened: workspaceShortcuts,
  }),
];

/** The `agent-workspace` states: its shortcut list. With no agent open the page draws no opener
 *  of its own at 1280 px: the Open agents column's Collapse and its resize handle open nothing,
 *  and the column's sheet (`OpenAgentsColumn.tsx`) is drawn only below 1280 px. Its palette is
 *  the generic one, `priority/search-open`. */
const agentWorkspaceStates: readonly [ReviewState, ...ReviewState[]] = [
  shortcutsOpenState({
    // From a focus outside every field. The list holds the Agent workspace section as
    // `agent-live/shortcuts-open`'s does, but with each of its keys muted while no agent is open
    // (`ShortcutHelp.tsx`), so it is a list of its own.
    open: shortcutsFromNoField,
    opened: workspaceShortcuts,
  }),
];

/** The `agent-artifact` states: its document header, which no other page draws the same (an
 *  agent link, and no Correct title, Remove or Name version), and its Versions section. Its
 *  picture has no click handler (`ArtifactBlobView`), so it opens nothing and the
 *  settled row scans it; its palette and shortcut list are the generic ones. */
const agentArtifactStates: readonly [ReviewState, ...ReviewState[]] = [
  multiSelectState({
    // The header's one version list, "Version Current" (`ArtifactHeader.tsx`, `MultiSelect`).
    covers: ['[data-testid="artifact-header"] button[aria-haspopup="listbox"]'],
    name: "version-options-open",
    open: async (page) => {
      await openMultiSelect(
        page,
        page
          .getByTestId("artifact-header")
          .getByRole("button", { exact: true, name: "Version Current" })
      );
    },
  }),
  {
    // The Versions section's one "Show all versions" (`ArtifactDetails.tsx`), drawn where a
    // version is unnamed, as the picture `uploadAgentPicture` sends is.
    covers: ['section[aria-label^="Versions for "] button[aria-expanded]'],
    name: "all-versions-open",
    open: async (page) => {
      await page
        .getByRole("region", { name: /^Versions for / })
        .getByRole("button", { exact: true, expanded: false, name: "Show all versions" })
        .click();
    },
    opened: (page) =>
      page.getByRole("region", { name: /^Versions for / }).getByRole("button", {
        exact: true,
        expanded: true,
        name: "Show named versions",
      }),
    opens: [],
  },
];

/** The details of the component a state of `project-architecture` opened
 *  (`ComponentDetails.tsx`). */
function componentDetails(page: Page): Locator {
  return page.getByTestId("component-details");
}

/** Opens the details of Web, the review model's leaf, by its keys (`ArchitecturePage.tsx`): `j`
 *  focuses the first row, Dispatch, and `o` opens its children, which puts the focus on their
 *  first row, Web, a row with no children, where `o` opens its details. */
async function openWebDetails(page: Page): Promise<Locator> {
  await page.keyboard.press("j");
  await expect(page.locator('article[data-component-row="dispatch"]')).toBeFocused();
  await page.keyboard.press("o");
  await expect(page.locator('article[data-component-row="web"]')).toBeFocused();
  await page.keyboard.press("o");
  const details = componentDetails(page);
  await expect(details.getByRole("heading", { exact: true, level: 2, name: "Web" })).toBeVisible();
  return details;
}

/** The Unassigned list (`AttachmentLists.tsx`). */
function unassignedList(page: Page): Locator {
  return page.getByTestId("unassigned-list");
}

/** Opens the Unassigned list from the scope line's "N unassigned" and waits for the row of the
 *  issue `ReviewWrites.prepareArchitecture` leaves unattached. */
async function openUnassigned(page: Page): Promise<Locator> {
  await page
    .getByTestId("architecture-scope")
    .getByRole("button", { name: /^\d+ unassigned$/ })
    .click();
  const row = unassignedList(page)
    .locator('li[data-testid^="attachment-"]')
    .filter({ hasText: REVIEW_UNATTACHED_TITLE });
  await expect(row).toBeVisible();
  return row;
}

/** The reason field an unassigned row's "Not architectural…" opens (`AttachmentLists.tsx`,
 *  `MentionField.tsx`). */
const ARCHITECTURE_REASON_FIELD = `[data-testid="unassigned-list"] textarea${REFERENCES_FIELD}`;

/** The `project-architecture` states: its palette and shortcut list, which no other page draws
 *  the same, and the openers of the component details and the Unassigned list, which the page
 *  draws only once a state opens them. */
const projectArchitectureStates: readonly [ReviewState, ...ReviewState[]] = [
  searchOpenState(),
  shortcutsOpenState(),
  {
    covers: {
      none: "Opened with the keys `j` and `o` (`ArchitecturePage.tsx`), which press no element the opener inventory reads.",
    },
    name: "component-open",
    open: async (page) => {
      await openWebDetails(page);
    },
    opened: (page) =>
      componentDetails(page).filter({
        has: page.getByRole("heading", { exact: true, level: 2, name: "Web" }),
      }),
    opens: [],
  },
  {
    // The details' one "Show N done" (`ComponentDetails.tsx`, `DisclosureToggle`), the only
    // disclosure of the section outside its work rows.
    covers: ['[data-testid="component-details"] > div > button[aria-expanded]'],
    name: "done-shown",
    open: async (page) => {
      const details = await openWebDetails(page);
      await details.getByRole("button", { expanded: false, name: /^Show \d+ done$/ }).click();
    },
    opened: (page) =>
      componentDetails(page).getByRole("list", { exact: true, name: "Done work on Web" }),
    opens: [],
  },
  {
    // Every work row's "Expand children of KEY" (`ComponentDetails.tsx`'s `WorkRow`): one
    // component, drawn for each issue of the details' work.
    covers: [
      '[data-testid="component-details"] li[data-testid^="work-"] > div > button[aria-expanded]',
    ],
    name: "children-expanded",
    // The seeded issue's row, whose one child the review corpus writes.
    open: async (page) => {
      const details = await openWebDetails(page);
      await details
        .locator('li[data-testid^="work-"]')
        .filter({ hasText: "Local testing workflow for Dispatch" })
        .getByRole("button", { expanded: false, name: /^Expand children of / })
        .click();
    },
    opened: (page) =>
      componentDetails(page)
        .getByRole("list", { name: /^Children of [A-Z]+-\d+$/ })
        .filter({ hasText: "Seed the local corpus" }),
    opens: [],
  },
  {
    covers: {
      none: 'Opened by the scope line\'s "N unassigned" (`ArchitecturePage.tsx`), a toggle button (`aria-pressed`) that is not an opener element.',
    },
    name: "view-open",
    open: async (page) => {
      await openUnassigned(page);
    },
    opened: (page) =>
      unassignedList(page)
        .locator('li[data-testid^="attachment-"]')
        .filter({ hasText: REVIEW_UNATTACHED_TITLE }),
    opens: [],
  },
  {
    // Every unassigned row's "Not architectural…" (`AttachmentLists.tsx`'s `UnassignedRow`).
    covers: ['[data-testid="unassigned-list"] button[aria-expanded]'],
    name: "reason-open",
    open: async (page) => {
      const row = await openUnassigned(page);
      await row.getByRole("button", { exact: true, name: "Not architectural…" }).click();
    },
    opened: (page) =>
      unassignedList(page).getByRole("textbox", { name: /^Why [A-Z]+-\d+ is not architectural$/ }),
    opens: [],
  },
  multiSelectState({
    // Every unassigned row's "Attach to… components for KEY" (`ComponentPicker.tsx`, `MultiSelect`).
    covers: ['[data-testid="unassigned-list"] button[aria-haspopup="listbox"]'],
    name: "components-picker-open",
    open: async (page) => {
      const row = await openUnassigned(page);
      await openMultiSelect(page, row.locator('button[aria-haspopup="listbox"]'));
    },
  }),
  referencePickerState({
    // The reason field of every unassigned row (`AttachmentLists.tsx`, `MentionField.tsx`).
    field: ARCHITECTURE_REASON_FIELD,
    name: "reason-ref-picker-open",
    open: async (page) => {
      const row = await openUnassigned(page);
      await row.getByRole("button", { exact: true, name: "Not architectural…" }).click();
      await openRefPickerByTyping(page.locator(ARCHITECTURE_REASON_FIELD));
    },
  }),
];

/** The `project-documents` states: its New document, and the palette and shortcut list as this
 *  page draws them. It has no `reviews-open`, since its list draws no approval chip: it lists
 *  the project's own documents (`DocumentList.tsx`, `listProjectArtifacts` with `unlinked`), and
 *  the corpus's one, the runbook, carries no approval. */
const projectDocumentsStates: readonly [ReviewState, ...ReviewState[]] = [
  {
    covers: {
      none: "Opened with New document (`CreateDocument.tsx`), a button that its form replaces and that carries no aria-expanded or aria-haspopup, so the opener inventory reads no element of it.",
    },
    name: "new-document-open",
    open: async (page) => {
      await page
        .locator("#project-documents-panel")
        .getByRole("button", { exact: true, name: "New document" })
        .click();
    },
    opened: (page) =>
      page
        .locator("#project-documents-panel")
        .getByRole("form", { exact: true, name: "New document" }),
    opens: [],
  },
  searchOpenState(),
  shortcutsOpenState(),
];

/** The words of the runbook's one paragraph (`e2e/workspace.ts`), which the project document's
 *  editor states click into or select. */
const RUNBOOK_WORDS = "Restart, reseed, reopen the signed-in URL.";

/** The watcher's "Unsubscribe" in the project document's Subscribed agents (`DocumentPage.tsx`,
 *  `SubscribedAgents.tsx`). */
function documentUnsubscribeButton(page: Page): Locator {
  return page
    .locator("#main-content")
    .getByRole("region", { exact: true, name: "Subscribed agents" })
    .getByRole("button", { exact: true, name: "Unsubscribe" })
    .first();
}

/** The field of the composer the margin opens for a selection of the document
 *  (`CommentsTab.tsx`'s `MarginComposerSlot`, `MentionComposer.tsx`, `MentionField.tsx`). */
const DOCUMENT_COMPOSER_FIELD = `#review-margin [data-margin-composer] form[aria-label="Comment composer"] textarea${REFERENCES_FIELD}`;

/** The `project-document` states: its document header (a "Project CORE" link, no Remove, no
 *  `ArtifactDetails`), its Subscribed agents, its margin's ask card, a margin of another page than
 *  the issue's, the palette and shortcut list as this page draws them, and the reference picker
 *  of its editor, of its ask card's two fields and of the margin's composer. Its
 *  `ReferencedBy` is a section open at settle (`DocumentPage.tsx`), which the settled row scans,
 *  and draws no opener there. */
const projectDocumentStates: readonly [ReviewState, ...ReviewState[]] = [
  // --- The document header (`ArtifactHeader.tsx`) ---
  multiSelectState({
    // The header's one version list, "Version Current" (`ArtifactHeader.tsx`, `MultiSelect`).
    covers: ['[data-testid="artifact-header"] button[aria-haspopup="listbox"]'],
    name: "version-options-open",
    open: async (page) => {
      await openMultiSelect(
        page,
        page
          .getByTestId("artifact-header")
          .getByRole("button", { exact: true, name: "Version Current" })
      );
    },
  }),
  {
    // The header's "Name version" trigger, its one dialog trigger: the runbook carries no
    // approval, so the header draws no approval chip (`ArtifactHeader.tsx`).
    covers: ['[data-testid="artifact-header"] button[aria-haspopup="dialog"]'],
    name: "name-version-open",
    ...pressing(artifactNameVersionButton),
    opened: (page) => page.getByRole("dialog", { exact: true, name: "Name this version" }),
    opens: ["features/doc/NameVersionDialog.tsx"],
  },
  {
    covers: {
      none: "Opened with Correct title (`DocumentWayBack.tsx`, `TitleForm.tsx`), a button that its form replaces and that carries no aria-expanded or aria-haspopup, so the opener inventory reads no element of it.",
    },
    name: "correct-title-open",
    open: async (page) => {
      await page
        .getByTestId("artifact-header")
        .getByRole("button", { exact: true, name: "Correct title" })
        .click();
    },
    opened: (page) =>
      page.getByTestId("artifact-header").getByRole("form", { exact: true, name: "Correct title" }),
    opens: [],
  },
  {
    // Each subscriber's "Unsubscribe" in the document's Subscribed agents, the one trigger each
    // subscriber row draws (`SubscribedAgents.tsx`).
    covers: [
      '#main-content section[aria-label="Subscribed agents"] button[aria-haspopup="dialog"]',
    ],
    name: "document-unsubscribe-open",
    // The watcher `prepare` writes hears the runbook, so the page lists it. The dialog is left
    // open with nothing confirmed.
    ...pressing(documentUnsubscribeButton),
    opened: (page) =>
      page
        .locator("#main-content")
        .getByRole("region", { exact: true, name: "Subscribed agents" })
        .getByRole("dialog", { exact: true, name: "Unsubscribe" }),
    opens: ["features/issue/UnsubscribeDialog.tsx"],
    prepare: (writes, seed) => writes.documentWatcher(seed),
  },

  // --- The margin's ask card (`AskCard.tsx`, `AskBody.tsx`, `AskRecipients.tsx`) ---
  ...askCardActionStates(projectDocumentAskHost),
  askerState(projectDocumentAskHost, "recipients-open"),
  askerState(projectDocumentAskHost, "askers-open", true),
  recipientRemovalState(projectDocumentAskHost, "unfollow"),
  recipientRemovalState(
    { ...projectDocumentAskHost, prepare: (writes, seed) => writes.documentWatcher(seed) },
    "unsubscribe"
  ),
  declineState(projectDocumentAskHost),
  handOnState(projectDocumentAskHost),

  // --- The palette and the shortcut list as this page draws them ---
  searchOpenState(),
  shortcutsOpenState(),

  // --- The reference pickers ---
  referencePickerState({
    // The page's document editor (`ProofDocument.tsx`, `DocumentRefPicker.tsx`).
    field: DOCUMENT_EDITOR_FIELD,
    name: "editor-ref-picker-open",
    open: async (page) => {
      const field = page.locator(DOCUMENT_EDITOR_FIELD);
      await expect(field).toBeVisible();
      await field.getByText(RUNBOOK_WORDS).click();
      await page.keyboard.type(" @");
    },
  }),
  referencePickerState({
    // The margin ask card's answer field (`AskBody.tsx`, `MentionField.tsx`).
    field: MARGIN_ANSWER_FIELD,
    name: "answer-ref-picker-open",
    open: async (page) => {
      await openRefPickerByTyping(page.locator(MARGIN_ANSWER_FIELD));
    },
  }),
  referencePickerState({
    // The note field of the margin's decline dialog (`DeclineControl.tsx`, `MentionField.tsx`).
    field: MARGIN_DECLINE_NOTE_FIELD,
    name: "decline-ref-picker-open",
    open: async (page) => {
      await openAskDecline(marginAskCard(page));
      await openRefPickerByTyping(page.locator(MARGIN_DECLINE_NOTE_FIELD));
    },
  }),
  referencePickerState({
    // Every field of the margin's composer: a selection's Comment, Suggest or Ask opens the one
    // `MarginComposerSlot`, whose fields are each a `MentionField` (`CommentsTab.tsx`).
    field: DOCUMENT_COMPOSER_FIELD,
    name: "comment-ref-picker-open",
    // Three clicks select the runbook's paragraph, as a person's triple click does; the editor
    // then draws its selection bar beside it (`dispatch-action-bar.ts`), whose Comment opens the
    // margin's composer (`ProofDocument.tsx`'s `onMarkAction`). Nothing is sent.
    open: async (page) => {
      const field = page.locator(DOCUMENT_EDITOR_FIELD);
      await expect(field).toBeVisible();
      await field.getByText(RUNBOOK_WORDS).click({ clickCount: 3 });
      const bar = page.locator(".dispatch-action-bar");
      await expect(bar).toBeInViewport();
      await bar.getByRole("button", { exact: true, name: "Comment" }).click();
      await openRefPickerByTyping(page.locator(DOCUMENT_COMPOSER_FIELD));
    },
  }),
];

/** Which entries' states stand for the shared parts a page with no opener of its own draws: the
 *  shell, the generic palette and the generic shortcut list. */
const GENERIC_PARTS =
  'The shell it draws is `project-issues`\'s states (`coversOn: "every-route"`), its palette ' +
  "`priority`'s `search-open` and its shortcut list `answers`'s `shortcuts-open`.";

/** The same for an issue tab with no opener of its own. */
const ISSUE_PARTS =
  "The issue header, the issue margin and the issue palette it draws are `issue-conversation`'s " +
  "states, which name every `issue-*` entry in their `coversOn`";

const NO_OPENER_OF_ITS_OWN = "No opener of its own at 1280 px in the review corpus.";

const ISSUE_TAB_HEADER_ONLY =
  "No opener of its own at 1280 px: on the layout stress seed, it drew only the issue " +
  'header\'s and the margin\'s ("Details", "Edit labels", "+3, show all 13 labels", "Reaches 6").';

export const reviewRoutes: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "inbox",
    ownFixedParts: false,
    path: () => "/",
    pattern: "/",
    // The page's own heading, and - where the reader's column is drawn at all - the control
    // the column's head offers only once its document is drawn and placed at the block the row
    // is about ("Skip to the answer", `web/src/features/inbox/PaneDocument.tsx`). The column
    // waits `DOCUMENT_SETTLE_MS` before it reads its document, so a page read on the heading
    // alone caught the head without that control in one run of the drift probe and with it in
    // the next. The column shows from the wide layout's width and nowhere narrower
    // (`READING_PANE_QUERY`, `web/src/features/shell/useDialog.ts`): below it the Inbox lists
    // short rows and opens none by itself, so the phone row has nothing there to wait for. A
    // phone's heading is its one bar's name, with the Inbox count after it, and a phone draws no
    // heading over a row the reader opened, where the view's Back stands. An approval request the
    // reader opens in the column offers no Skip to the answer; it has settled once it is drawn
    // (`inboxApprovalDrawn`).
    ready: (page) => {
      const heading = page.getByRole("heading", { level: 1, name: /^Inbox( \d+)?$/ });
      const wideEnoughForPane = wideLayout(page);
      return wideEnoughForPane
        ? [
            heading,
            page.getByRole("button", { name: "Skip to the answer" }).or(inboxApprovalDrawn(page)),
          ]
        : [
            heading
              .or(page.getByRole("button", { exact: true, name: "Back to the Inbox list" }))
              .first(),
          ];
    },
    states: inboxStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "answers",
    ownFixedParts: false,
    path: () => "/answers",
    pattern: "/answers",
    ready: (page) => [page.getByRole("heading", { name: "Answered by you" })],
    states: answersStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "agents",
    ownFixedParts: false,
    path: () => "/agents",
    pattern: "/agents",
    // Exact: the page draws `<section aria-label="Agents empty state">` inside the region when
    // the registry holds nobody, and a substring match would then find two.
    ready: (page) => [page.getByRole("region", { exact: true, name: "Agents" })],
    states: agentsStates,
  },
  {
    kind: "reviewed",
    // The scan covers the standalone empty state. Browser workspace checks drive the shared
    // layout with live conversations in both panes and at the phone width.
    layers: ["scan"],
    name: "agent-workspace",
    ownFixedParts: false,
    path: () => "/agents/workspace",
    pattern: "/agents/workspace",
    ready: (page) => [page.getByText("Open an agent from Agents or the sidebar.")],
    states: agentWorkspaceStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "broadcasts",
    ownFixedParts: false,
    path: () => "/agents/broadcasts",
    pattern: "/agents/broadcasts",
    ready: (page) => [page.getByRole("region", { name: "Broadcasts" })],
    states: { none: `No opener of its own: BroadcastsPage imports none. ${GENERIC_PARTS}` },
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "broadcast",
    ownFixedParts: false,
    path: (seed) => `/agents/broadcasts/${seed.broadcast}`,
    pattern: "/agents/broadcasts/:id",
    ready: (page) => [page.getByRole("region", { name: "Broadcast" })],
    states: { none: `No opener of its own: BroadcastPage imports none. ${GENERIC_PARTS}` },
  },
  {
    kind: "reviewed",
    // Not shot: its content arrives over a live socket as stream frames and the view scrolls as
    // they land, so no two shots would read the same page (e2e/agent-view.e2e.ts). A scan reads
    // the DOM once the replay's turns are drawn, and the replay has no frame after it.
    layers: ["scan"],
    name: "agent-live",
    ownFixedParts: false,
    path: () => `/agents/${REVIEW_AGENT_SESSION}/live`,
    pattern: "/agents/:sessionId/live",
    prepare: (writes) => writes.prepareAgentLive(),
    // The assistant turn of the replay `prepareAgentLive` publishes, by its own words, so a page
    // that drew no turn has not settled; and the context ring, which the replay's `context`
    // frame draws, a frame of its own that can land after the turn.
    ready: (page) => [
      frontLiveView(page)
        .getByTestId("agent-message-assistant")
        .filter({ hasText: REVIEW_AGENT_REPLY }),
      contextRingButton(page).filter({ hasText: /\d+%/ }),
    ],
    states: agentLiveStates,
  },
  {
    kind: "reviewed",
    // Not shot: no baseline exists, and a baseline comes only from the pinned container.
    layers: ["scan"],
    name: "agent-artifact",
    ownFixedParts: false,
    path: () => `/agents/${REVIEW_AGENT_SESSION}/artifacts/${REVIEW_AGENT_PICTURE_SLUG}`,
    pattern: "/agents/:sessionId/artifacts/:slug",
    prepare: (writes) => writes.prepareAgentArtifact(),
    // The file's heading and its picture, both drawn from the artifact's own read, which
    // `prepareAgentArtifact` uploaded: a page that drew the loading line or "Artifact not found"
    // has neither.
    ready: (page) => [
      page.getByRole("heading", { exact: true, name: REVIEW_AGENT_PICTURE }),
      page.getByRole("img", { exact: true, name: `${REVIEW_AGENT_PICTURE} version 1` }),
    ],
    states: agentArtifactStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-dashboard",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/dashboard`,
    pattern: "/issues/:key/*",
    // Inside the tab's panel, which the page draws only once a reader opens the tab
    // (`web/src/features/issue/IssuePage.tsx`): the count of what waits, drawn once the reads its
    // items come from have answered; the tiles, drawn once the issue's read has
    // (`web/src/features/dashboard/DashboardTab.tsx`); and the Checks passed tile's whole, which
    // is 0 until the check results answer and then the seed's checks, which neither of the other
    // two waits for. The tiles' own lists are named by a later read still, and are shut here.
    ready: (page) => {
      const panel = page.locator("#issue-dashboard-panel");
      return [
        panel.getByTestId("dashboard-waiting-count"),
        panel.getByRole("region", { exact: true, name: "Progress" }),
        panel.locator('[role="meter"][aria-label="Checks passed"]:not([aria-valuemax="0"])'),
      ];
    },
    states: issueDashboardStates,
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "issue-spec",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/spec`,
    pattern: "/issues/:key/*",
    // Two facts, each of which one run of the drift probe caught this page without.
    //
    // The document, drawn (`documentDrawn`): its header here is the spec's own toolbar
    // (`SpecToolbar.tsx`), which is drawn with the document.
    //
    // And the margin's decision card with the block its decision shaped named by that block's
    // own words. The card arrives with the decisions view, after the document; its preview
    // then holds the reference as the reader wrote it (`dispatch://CORE-1/spec#b-<uuid>`)
    // until the reference graph answers, and the words replace it
    // (`web/src/features/refs/MarkdownPreview.tsx`). Both states were shot. The words are the
    // spec block `e2e/review-seed.ts` points the decision at.
    //
    // The margin is a column beside the document at the wide layout's width and a bottom sheet
    // below it, shut until a button opens it (`web/src/features/margin/MarginSheet.tsx`), so the
    // card is on the screen at a desktop width and nowhere narrower. The phone row of this page
    // waits on the document alone, as the Inbox row waits on its heading alone.
    ready: (page) => {
      const wideEnoughForMargin = wideLayout(page);
      return wideEnoughForMargin
        ? [
            ...documentDrawn(page),
            page
              .locator("[data-margin-item] [data-decision-statements]")
              .getByText(SHAPED_BLOCK_WORDS),
          ]
        : documentDrawn(page);
    },
    states: issueSpecStates,
  },
  {
    kind: "reviewed",
    // Not shot: what this page draws last is a turn that reaches it over the live socket
    // rather than with the first read, so the page is sometimes 1280x905 where the baseline
    // is 1280x925, carrying the `Jump to latest` pill a settled view does not - measured in
    // one container run of five of one tree (42479821620), and a size mismatch is a
    // difference no pixel bound can absorb. It is the same race the phone copy of this page
    // was taken out of the shot set for. The binding the shots of it carried - the docked
    // composer's `SURFACE`, in both schemes - is read off the live element by the kept row of
    // `e2e/theme.stub.e2e.ts` instead, which is a stronger claim than a snapshot made. A scan
    // reads the DOM and does not care which turns have landed, so this page keeps that layer.
    layers: ["scan"],
    name: "issue-conversation",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/conversation`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.getByRole("list", { name: "Conversation turns" })],
    states: issueConversationStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-children",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/children`,
    pattern: "/issues/:key/*",
    // Inside the tab's panel, which is in the DOM while another tab is open: the first row of the
    // list of children, read in that list alone and never in the map above it; and the map's first
    // card, which its own chunk draws once the map's read has answered, after the list.
    ready: (page) => {
      const panel = page.locator("#issue-children-panel");
      return [
        panel.locator(":scope > ul > li").first(),
        panel.getByTestId("issue-map").locator("[data-map-card]").first(),
      ];
    },
    states: {
      none: `${NO_OPENER_OF_ITS_OWN} ${ISSUE_PARTS}, and so is the issue tabs' shortcut list.`,
    },
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-artifacts",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/artifacts`,
    pattern: "/issues/:key/*",
    // The primary document's row. An issue's spec is `spec.md` under the slug `spec`
    // (`issue_create.go`), so the row's test id is `artifact-spec`.
    ready: (page) => [page.getByTestId("artifact-spec")],
    states: issueArtifactsStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-activity",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/activity`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.getByRole("list", { name: "Issue activity" })],
    states: {
      none: `${NO_OPENER_OF_ITS_OWN} ${ISSUE_PARTS}, and so is the issue tabs' shortcut list.`,
    },
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-plan",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/plan`,
    pattern: "/issues/:key/*",
    // The Needs pointer of the second task, drawn as the block's own words once the reference
    // graph answers them and as the reference's short form ("CORE-1 plan-md block") until then
    // (`web/src/features/plan/PlanTab.tsx`'s `BlockLink`, `refs/routes.ts`'s `shortForm`). The
    // tab's own test id is drawn before that answer, which is why the probe read the chip in
    // one run and the title in the other. The words are the plan task `e2e/review-seed.ts`
    // writes, so a change to that corpus fails this row rather than a baseline. And the status
    // mark the editor draws before the bare issue key the plan's first line writes ("How CORE-1
    // is built."), as the issue-verification row reads it.
    ready: (page) => [
      page.getByTestId("plan-task-needs").getByRole("link", { name: "Write the route table." }),
      page.getByTestId("plan-tab").locator("a.dispatch-reference svg[data-status-glyph]"),
    ],
    states: issuePlanStates,
  },
  {
    kind: "reviewed",
    // Not shot: no baseline exists, and a baseline comes only from the pinned container.
    layers: ["scan"],
    name: "issue-steps",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/steps`,
    pattern: "/issues/:key/*",
    // The tab's answer, inside its panel: the seeded issue has run no step in Legion, so the
    // steps read answers no task and the tab draws its empty state, where it drew "Loading
    // steps…" until then (`web/src/features/steps/StepsTab.tsx`).
    ready: (page) => [
      page
        .locator("#issue-steps-panel")
        .getByRole("region", { exact: true, name: "Steps empty state" }),
    ],
    states: {
      none: `${ISSUE_TAB_HEADER_ONLY} ${ISSUE_PARTS}, and so is the issue tabs' shortcut list.`,
    },
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-verification",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/verification`,
    pattern: "/issues/:key/*",
    // The status mark the editor draws, with the key, over the bare issue key its document's
    // first line writes ("How CORE-1 is proved."): the key's own characters are hidden and the
    // mark and the key are drawn in their place once `issueSummaryQuery` answers with the issue's
    // status (`proof-editor`'s `reference-decorations.ts`,
    // `web/src/features/doc/document-references.tsx`). The tab's own test id is drawn with the
    // empty document, so a page read on it alone is shot with the bare key or with the mark; this
    // waits for the document and that answer together.
    ready: (page) => [
      page.getByTestId("verification-tab").locator("a.dispatch-reference svg[data-status-glyph]"),
    ],
    // Its one opener of its own. The issue header, the issue margin and the issue palette it
    // draws are `issue-conversation`'s states, which name it in their `coversOn`; its shortcut
    // list is `issue-spec`'s `shortcuts-open`, and its editor's reference picker `issue-spec`'s
    // `editor-ref-picker-open`.
    states: issueVerificationStates,
  },
  {
    kind: "reviewed",
    // Not shot: under "Shaped:" the panel intentionally draws each shaped block link as
    // `Block <id>` (`DecisionsPanel.tsx`, #3125), never by the block's words. That id is a
    // minted UUID fresh in every seeded corpus; a mask does not hold it either, since a uuid is
    // a fixed count of characters and not a fixed width, so the painted rectangle moves with the
    // glyphs. Three container runs measured it at 153, 781 and 794 pixels. A scan reads the DOM
    // and does not care, so this page is reviewed by that layer alone.
    layers: ["scan"],
    name: "issue-decisions",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/decisions`,
    pattern: "/issues/:key/*",
    // The panel's region, and the link to the spec block the decision shaped once the
    // reference graph has answered. Until it does, the shared decision card draws the statement
    // by its fallback word, and waiting for the spec block's words settles the card with no
    // mask, because the words are the spec block `e2e/review-seed.ts` names.
    ready: (page) => [
      page.getByRole("region", { name: "Waiting for your review" }),
      page.locator("[data-decision-statements]").getByRole("link", { name: SHAPED_BLOCK_WORDS }),
    ],
    states: issueDecisionsStates,
  },
  {
    kind: "reviewed",
    // Not shot: no baseline exists, and a baseline comes only from the pinned container.
    layers: ["scan"],
    name: "issue-collaborators",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/collaborators`,
    pattern: "/issues/:key/*",
    // The tab's answer, inside its panel: its People, drawn once the collaborators read has
    // answered, where the tab drew "Loading collaborators…" until then
    // (`web/src/features/issue/CollaboratorsTab.tsx`); the seeded issue's assignee is one of them.
    ready: (page) => [
      page
        .locator("#issue-collaborators-panel")
        .getByRole("region", { exact: true, name: "People" })
        .getByRole("listitem")
        .first(),
    ],
    states: {
      none: `${ISSUE_TAB_HEADER_ONLY} ${ISSUE_PARTS}, and so is the issue tabs' shortcut list.`,
    },
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-artifact",
    ownFixedParts: true,
    path: (seed) => `/issues/${seed.issue}/artifacts/${seed.issueArtifactSlug}`,
    pattern: "/issues/:key/*",
    prepare: (writes, seed) => writes.secondArtifactVersion(seed),
    // The document, drawn (`documentDrawn`): `artifact-header` is drawn while the editor still
    // says "Connecting to the document…", and `ArtifactHeader.tsx` draws the dot inside that
    // header.
    ready: documentDrawn,
    states: issueArtifactStates,
  },
  // `/priorities` draws one table at a time, on one of three tabs the address names (`?tab=`,
  // `web/src/features/priorities/PrioritiesPage.tsx`), so each tab is an entry of its own. The
  // page's own heading is on the screen while the priorities read is still out, over `Loading
  // priorities`, and a fault's tab stands over its table while that fault list's own issue
  // listing is still out, so each entry waits for a row the seed wrote: the first priority of
  // the order, the issue active under no priority, and the issue in backlog that advances one.
  // Each fault list is the Issues table, named by the label the page passes it with " table"
  // after it (`features/project/IssuesTable.tsx`). The rows are `e2e/review-seed.ts`'s, so a
  // change to that corpus fails these entries rather than a baseline.
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "priorities",
    ownFixedParts: true,
    path: () => "/priorities",
    pattern: "/priorities",
    ready: (page) => [
      page.getByRole("table", { name: "Priorities table" }).getByRole("row", { name: /^#1 / }),
    ],
    states: prioritiesStates,
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "priorities-in-flight",
    ownFixedParts: true,
    path: () => "/priorities?tab=none",
    pattern: "/priorities",
    ready: (page) => [
      page
        .getByRole("table", { exact: true, name: "Active under no priority table" })
        .getByRole("row", { name: /Broadcast recipients keep their send order/ }),
    ],
    states: prioritiesInFlightStates,
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "priorities-backlog",
    ownFixedParts: true,
    path: () => "/priorities?tab=backlog",
    pattern: "/priorities",
    ready: (page) => [
      page
        .getByRole("table", { exact: true, name: "Priority work in backlog or icebox table" })
        .getByRole("row", { name: /Agents page freshness folds/ }),
    ],
    states: prioritiesBacklogStates,
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "priority",
    ownFixedParts: true,
    path: (seed) => `/priorities/${seed.priority}`,
    pattern: "/priorities/:id",
    // The title's heading in the page's header, which is drawn with the priority itself and not
    // with the skeleton; the margin's first act, which arrives with the history read beside it
    // rather than with the page; and the work table's row for the in-flight issue the seed places
    // under this priority, which is a second read again (`advancesIssuesQuery`). A page read on
    // the title alone would be a page whose margin and whose work are both still empty boxes.
    ready: (page) => [
      page.getByTestId("priority-header").getByRole("heading", { level: 1 }),
      page.getByRole("complementary", { name: "Margin" }).getByRole("listitem").first(),
      page
        .getByRole("table", { name: "Priority issues table" })
        .getByRole("row", { name: /Local testing workflow for Dispatch/ }),
    ],
    states: priorityStates,
  },
  {
    kind: "reviewed",
    // Not shot: each row carries an unread dot when the issue's `last_seq` is above the
    // reader's own `last_read_seq` (`UnreadDot.tsx`), and opening an issue's pages marks them
    // read - which the rows before this one do, to the very issue this list names. Whether
    // that write has landed by the time this page's read-state query answers is a race, and
    // the dot is 36 counted pixels: present in three container runs of one tree (42476315586,
    // 42476318547, 42478599706) and absent in two more of the same tree (42478603064,
    // 42478605733), in both schemes, against the same baseline. It is the third page of this
    // set whose difference is a per-reader marker racing the capture, and like the other two
    // it keeps its scan, which reads the DOM and does not care.
    layers: ["scan"],
    name: "project-issues",
    ownFixedParts: true,
    path: (seed) => `/projects/${seed.project}/issues`,
    pattern: "/projects/:key/issues",
    ready: (page) => [page.locator("#project-issues-panel tr[data-issue-row]").first()],
    states: projectIssuesStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "project-documents",
    ownFixedParts: false,
    path: (seed) => `/projects/${seed.project}/documents`,
    pattern: "/projects/:key/documents",
    ready: (page) => [page.locator("#project-documents-panel").getByRole("listitem").first()],
    states: projectDocumentsStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "project-document",
    ownFixedParts: true,
    path: (seed) => `/projects/${seed.project}/documents/${seed.projectDocumentSlug}`,
    pattern: "/projects/:key/documents/:slug",
    // The document, drawn (`documentDrawn`): this page draws the issue-artifact row's
    // `ArtifactHeader` over the same editor. It did not drift in the probe's two runs, which says
    // its socket was up both times, not that it must be - the race is the one the other two rows
    // lost, so the row is held to the same proof rather than to its luck.
    ready: documentDrawn,
    states: projectDocumentStates,
  },
  // Last of the project's pages, so the architecture source its `prepare` writes reaches no other
  // page of a foot-sweep row: `project`'s alias stays `project-issues` in every other row.
  {
    kind: "reviewed",
    // Not shot: no baseline exists, and a baseline comes only from the pinned container.
    layers: ["scan"],
    name: "project-architecture",
    ownFixedParts: false,
    path: (seed) => `/projects/${seed.project}/architecture`,
    pattern: "/projects/:key/architecture",
    prepare: (writes) => writes.prepareArchitecture(),
    // The source line once the import that `prepareArchitecture` synced is read back - its
    // repository and branch, and the commit the model came from, which a page that has not read
    // the source draws as "never synced" - and the model's one root component.
    ready: (page) => [
      page
        .getByTestId("architecture-source")
        .filter({ hasText: `${REVIEW_ARCHITECTURE_REPO}/main` })
        .filter({ hasText: `at ${REVIEW_ARCHITECTURE_COMMIT.slice(0, 8)}` }),
      page
        .getByRole("list", { exact: true, name: "Components" })
        .getByRole("article", { name: /^Dispatch, / }),
    ],
    states: projectArchitectureStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "settings",
    ownFixedParts: false,
    path: () => "/settings",
    pattern: "/settings",
    // The mint form's Set P0 box, which Settings draws only once `GET /api/v1/whoami` has
    // answered that the person holds `p0` (`web/src/features/settings/AgentTokensSection.tsx`).
    // The page's heading is drawn while that read is still out, so without this a run can shoot
    // the page before the box and another after it, against the same baseline.
    ready: (page) => [
      page.getByRole("heading", { level: 1, name: "Settings" }),
      page.getByRole("checkbox", { name: "Set P0 (new token)" }),
    ],
    states: settingsStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "delivery",
    ownFixedParts: false,
    path: (seed) => `/delivery?${seed.deliveryQuery}`,
    pattern: "/delivery",
    // The chart's own canvas, which ECharts creates only once the timeline query has answered
    // (`web/src/features/delivery/Timeline.tsx:550`, as `e2e/two-builds.multiprocess.e2e.ts`
    // locates it). The page's heading is drawn while that query is still pending, under
    // "Loading delivery timeline…" (`DeliveryPage.tsx:446`), and that is the whole page the
    // probe found missing in one run: the measure cards, the facets and the chart all wait on
    // the same answer.
    ready: (page) => [page.getByTestId("delivery-chart").locator("canvas").first()],
    states: deliveryStates,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "pipeline",
    ownFixedParts: false,
    path: (seed) => `/pipeline?at=${seed.pipelineAt}`,
    pattern: "/pipeline",
    ready: (page) => [page.getByRole("heading", { level: 1, name: "Pipeline" })],
    states: { none: `${NO_OPENER_OF_ITS_OWN} ${GENERIC_PARTS}` },
  },
  {
    kind: "reviewed",
    // Shot in light and dark as well as scanned, which is what `c-person-page` requires of the
    // page this child adds: a scan reads the DOM, so a page drawn wrongly passes it. The two
    // baselines under `e2e/__screenshots__/visual/` were written by the `visual` job's own
    // container, the only renderer whose pixels this comparison is ever against.
    layers: bothLayers,
    name: "person",
    ownFixedParts: false,
    path: (seed) => `/people/${encodeURIComponent(seed.person)}`,
    pattern: "/people/:login",
    // The page's own region, exact because the empty state draws
    // `<section aria-label="Person empty state">` inside it and a substring match would then
    // find two (the agents row reads its region for the same reason). And one row's own words,
    // which is what says the store answered: until it does, `PersonPage.tsx` draws a loading
    // skeleton, and an answer holding nothing draws that empty state - both of which a page
    // read on the region alone would accept. The words are the comment `e2e/workspace.ts`
    // writes as this person, so a change to that corpus fails this row rather than a scan.
    ready: (page) => [
      page.getByRole("region", { exact: true, name: "Person" }),
      page
        .getByRole("list", { name: "Person nodes" })
        .getByText("Thanks - the order the sender ticked is the whole point."),
    ],
    states: { none: `${NO_OPENER_OF_ITS_OWN} ${GENERIC_PARTS}` },
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "not-found",
    ownFixedParts: false,
    path: () => "/no-such-page",
    pattern: "*",
    ready: (page) => [page.getByRole("heading", { name: "Page not found" })],
    states: { none: `${NO_OPENER_OF_ITS_OWN} ${GENERIC_PARTS}` },
  },
  {
    kind: "excluded",
    name: "project",
    pattern: "/projects/:key",
    reason:
      "With no architecture source it redirects to /projects/:key/issues, which the " +
      "`project-issues` entry already reviews (e2e/architecture.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "unsent-edits",
    pattern: "/unsent-edits",
    reason:
      "It lists only the edits this browser saved and could not send, which a review browser " +
      "starts with none of, so it would show its empty state alone; the rows that fill it " +
      "review the page (e2e/kept-edits.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "unsent-edits-document",
    pattern: "/unsent-edits/:artifactId",
    reason:
      "The same page narrowed to one document's saved edits, which a review browser holds none " +
      "of (e2e/kept-edits.e2e.ts).",
  },
  // The three pages below are scanned and not shot. Each was excluded whole until the first run
  // of the two layers, and each of its reasons argues only against the shot: a scan reads the
  // DOM, which none of registry freshness, a tmux layout or a blinking probe changes. So they
  // carry `layers: ["scan"]`, which is what that field is for, and the reason each is not shot
  // stays beside it.
  {
    kind: "reviewed",
    // Not shot: its rows are built from the live registry's freshness, which moves between runs
    // (e2e/workspace.ts's note on which sessions age).
    layers: ["scan"],
    name: "machines",
    ownFixedParts: false,
    path: () => "/machines",
    pattern: "/machines",
    ready: (page) => [page.getByTestId("machines-page")],
    states: { none: `${NO_OPENER_OF_ITS_OWN} ${GENERIC_PARTS}` },
  },
  {
    kind: "reviewed",
    // Not shot: the page draws a pixel layout computed from a tmux layout string, and the seed
    // carries none, so what it draws is the line that says so (e2e/machines.e2e.ts).
    layers: ["scan"],
    name: "machine",
    ownFixedParts: false,
    path: (seed) => `/machines/${encodeURIComponent(seed.machine)}`,
    pattern: "/machines/:machine",
    // Scoped to the page's own root: the shell draws a heading too in the fallback it shows while
    // this lazy page loads (`IssuePageFallback`, web/src/app.tsx), and `MachinePage` draws its
    // root only once the registry has answered.
    ready: (page) => [page.getByTestId("machine-page").getByRole("heading", { level: 1 })],
    states: { none: `${NO_OPENER_OF_ITS_OWN} ${GENERIC_PARTS}` },
  },
  {
    kind: "excluded",
    name: "credentials",
    pattern: "/credentials/*",
    reason:
      "It draws InboxPage, the same component as `inbox` (the inbox entry of ROUTES, web/src/route-data.ts).",
  },
  {
    kind: "excluded",
    name: "replies",
    pattern: "/replies",
    reason:
      "It redirects to the Inbox's Reply rows, which `inbox` draws (the replies entry of ROUTES, web/src/route-data.ts).",
  },
  {
    kind: "reviewed",
    // Not shot: its one non-trivial state is a capability probe that is briefly out, which is
    // what a comparison would flake on (e2e/machine-login.e2e.ts).
    layers: ["scan"],
    name: "credentials-machine",
    ownFixedParts: false,
    path: () => "/credentials/machine",
    pattern: "/credentials/machine",
    ready: (page) => [page.getByLabel("Code shown on the machine")],
    states: { none: `${NO_OPENER_OF_ITS_OWN} ${GENERIC_PARTS}` },
  },
];

/** A row of `reviewRoutes` that is reviewed rather than excluded, which is what every list
 *  below holds and what the two layers' rows are built from. */
export type ReviewedRoute = Extract<ReviewRoute, { kind: "reviewed" }>;

/** Every reviewed row, the page each review layer may open: `e2e/csp.e2e.ts` opens each one. */
export const reviewedRoutes: readonly ReviewedRoute[] = reviewRoutes.filter(
  (route): route is ReviewedRoute => route.kind === "reviewed"
);

export const scannedRoutes: readonly ReviewedRoute[] = reviewedRoutes.filter((route) =>
  route.layers.includes("scan")
);

export const shotRoutes: readonly ReviewedRoute[] = reviewedRoutes.filter((route) =>
  route.layers.includes("shoot")
);

/** The routes a phone viewport draws differently, the rows `e2e/visual.e2e.ts` tags `@phone`
 *  and the `visual-phone` project runs. Derived from the layer each entry carries, as
 *  `shotRoutes` is, so a page joins this set by saying so in its own row.
 *
 *  A phone width is one under 768 px (`packages/dispatch/e2e/README.md`, "Projects"), where
 *  the shell hides the sidebar behind the navigation drawer and shows the compact top bar. That
 *  alone changes every page, so the entries that carry `shoot-phone` are those whose own content
 *  the width rearranges rather than only its frame: the Inbox becomes the compact row list with
 *  no reading pane beside it, the Spec's margin becomes a bottom sheet rather than a column
 *  beside the document, and every page of the priorities draws its table for a phone. The
 *  Priorities tab's toolbar stacks its search box over its controls, each at the 44 px a phone's
 *  target takes, and its table draws each priority as its place beside one cell, which names
 *  the owner, the three counts and the newest event under the title; each fault tab's table
 *  keeps the key and the title pinned, the title's filter under its words and the title whole,
 *  and scrolls its other columns sideways under them; and a priority's own page stands its work
 *  table, drawn the same way, under its description, with the margin's entries below it.
 *
 *  An issue's Conversation belongs in that company and is deliberately absent. At a phone width
 *  it draws a floating "Jump to latest" pill counting what has arrived since the reader last
 *  looked, and whether the seeded reply has arrived by the moment of capture is a race with the
 *  live socket: one container run shot "Jump to latest" and the next "Jump to latest - 1 new",
 *  which moved the card above it and differed by 15,776 pixels. Waiting for the pill would be
 *  waiting for that race to go one way. The desktop row of the same page is not shot either: a
 *  turn arriving over the live socket changes its height there (its entry above says so). */
export const phoneShotRoutes: readonly ReviewedRoute[] = reviewedRoutes.filter((route) =>
  route.layers.includes("shoot-phone")
);

/** One row of the scan: an entry's settled page (no `state`) or one of its states, keyed
 *  `<entry>` or `<entry>/<state>`, the key a row's attachment, an exclusion's route state and the
 *  stale check name it by. */
export interface ScannedRouteState {
  readonly route: ReviewedRoute;
  readonly state?: ReviewState;
  readonly key: string;
}

/** The states `route` names: none where it says why it has none. */
function statesOf(route: ReviewedRoute): readonly ReviewState[] {
  return "none" in route.states ? [] : route.states;
}

/** The route states the scan reads, one row each: every scanned entry's settled page, then each
 *  of its states. */
export const scannedRouteStates: readonly ScannedRouteState[] = scannedRoutes.flatMap((route) => [
  { key: route.name, route },
  ...statesOf(route).map((state) => ({ key: `${route.name}/${state.name}`, route, state })),
]);

/** The selectors of the openers that count on `route`: those of its own states, and those of
 *  every other entry's state whose `coversOn` names it or is `"every-route"`. A `{ none }` state
 *  credits none. The opener rows read each in the browser, where one that does not parse throws
 *  and fails the row. */
export function routeStateCovers(route: ReviewedRoute): readonly string[] {
  return reviewedRoutes.flatMap((host) =>
    statesOf(host)
      .filter(
        ({ coversOn }) =>
          host === route || coversOn === "every-route" || (coversOn ?? []).includes(route.name)
      )
      .flatMap(({ covers }) => ("none" in covers ? [] : covers))
  );
}

/** The popup components under `web/src` that no state opens, each with why:
 *  `e2e/__tests__/review-state-components.test.ts` holds every file that draws a popup to a
 *  state's `opens` or to this list. */
export const notReviewedPopups: Readonly<Record<string, string>> = {
  "app.tsx":
    "Its dialog is the Navigation drawer, drawn only below 1280 px or on the opt-in new issue " +
    "page, and the scan's `chromium` project is 1280 px wide.",
  "components/ControlRow.tsx":
    'Its dialog opens from the "+N" chip, drawn only where a control row\'s chips overflow the ' +
    "row, which no scanned page draws at 1280 px in the review corpus; the chip carries " +
    '`aria-haspopup="dialog"`, so the opener rows fail on the page that first draws it.',
  "features/agent-view/OpenAgentsColumn.tsx":
    "Its dialog is the compact Open agents sheet, drawn only below 1280 px " +
    "(`COMPACT_VIEWPORT_QUERY`), and the scan's `chromium` project is 1280 px wide.",
  "features/conversation/ConversationTab.tsx":
    "Its dialog is the phone's thread view (`phoneThread`), drawn only below 1280 px.",
  "features/issue-page/IssueAddMenu.tsx":
    "It belongs to the opt-in new issue page, which no route of the review table draws.",
  "features/issue-page/contents-frame.tsx":
    "It belongs to the opt-in new issue page, which no route of the review table draws.",
  "features/issue-page/threads/NewThread.tsx":
    "It belongs to the opt-in new issue page, which no route of the review table draws.",
  "features/margin/Margin.tsx":
    "Its `aria-modal` holds only on the phone's Details sheet, drawn only below 1280 px.",
  "features/margin/MarginSheet.tsx":
    "Its dialogs are the compact sheet and the phone's thread view, drawn only below 1280 px.",
};

/** Every `search-open`: the palette as each page that draws it its own way draws it. Each presses
 *  the rail's Search. */
const SEARCH_OPEN_STATES: readonly [string, ...string[]] = [
  "inbox/search-open",
  "agents/search-open",
  "agent-live/search-open",
  "issue-conversation/search-open",
  "project-issues/search-open",
  "priority/search-open",
  "project-documents/search-open",
  "project-document/search-open",
  "project-architecture/search-open",
];

/** Every `shortcuts-open`: the generic shortcut list (`answers`'s) and the list of each page that
 *  draws its own, each named where that page's list differs from the generic one. */
const SHORTCUTS_OPEN_STATES: readonly [string, ...string[]] = [
  "answers/shortcuts-open",
  "inbox/shortcuts-open",
  "agents/shortcuts-open",
  "agent-live/shortcuts-open",
  "agent-workspace/shortcuts-open",
  "issue-conversation/shortcuts-open",
  "issue-spec/shortcuts-open",
  "priorities/shortcuts-open",
  "priority/shortcuts-open",
  "project-issues/shortcuts-open",
  "project-documents/shortcuts-open",
  "project-document/shortcuts-open",
  "project-architecture/shortcuts-open",
];

/** The reason of a trigger whose dialog `project-issues/move-to-epic-open` opens from "Move". */
const SAME_CONFIRM_AS_MOVE =
  'No: the same dialog in the same mount (`IssuesTable.tsx`) as "Move"; ' +
  "`project-issues/move-to-epic-open`'s `covers` names it as an opener of the same component.";

/** Every trigger of each dialog that a state opens, one entry each. A dialog of
 *  `notReviewedPopups` has none. A `button` or `submit` carries `aria-haspopup="dialog"`, which
 *  `e2e/__tests__/review-state-components.test.ts` reads on its JSX element and the opener rows
 *  read on the page; every other kind is no button and says why it carries none. */
export const dialogTriggers: readonly DialogTrigger[] = [
  {
    dialog: "components/PanelTrigger.tsx",
    file: "components/ColumnFilter.tsx",
    kind: "button",
    presses: true,
    states: [
      "project-issues/column-filter-dialog-open",
      "priorities/column-filter-dialog-open",
      "priority/column-filter-dialog-open",
      "priorities-in-flight/column-filter-dialog-open",
      "priorities-backlog/column-filter-dialog-open",
    ],
    text: "title={named}",
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "components/ColumnsMenu.tsx",
    kind: "button",
    presses: true,
    states: [
      "project-issues/columns-open",
      "priorities/columns-open",
      "priority/columns-open",
      "priorities-in-flight/columns-open",
      "priorities-backlog/columns-open",
    ],
    text: 'label="Columns"',
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "components/DisplayMenu.tsx",
    kind: "button",
    presses: true,
    states: [
      "project-issues/view-open",
      "priorities/view-open",
      "inbox/view-menu-open",
      "project-issues/drawer-view-menu-open",
    ],
    text: "control={CONTROL.displayMenu}",
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/project/issues-table-page.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/filters-open"],
    text: 'label: "Filters"',
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/project/issues-table-rows.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/epic-actions-open"],
    text: 'label="Epic actions ▾"',
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/project/IssueBoard.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/board-filters-open"],
    text: "onOpenChange: openFilterPanel",
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/project/IssueBoard.tsx",
    kind: "preference",
    presses: false,
    reason:
      "No: the panel opens itself, without the focus, where a filter is active and the stored " +
      'preference is not "collapsed"; it is the same panel the board\'s button opens.',
    states: ["project-issues/board-filters-open"],
    text: '"project.issue-filters"',
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/agents/AgentsPage.tsx",
    kind: "button",
    presses: true,
    states: ["agents/filter-open"],
    text: "onOpenChange: setFilterOpen",
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/delivery/DeliveryPage.tsx",
    kind: "button",
    presses: true,
    states: ["delivery/filter-open"],
    text: "onOpenChange: setPanelOpen",
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/inbox/Inbox.tsx",
    kind: "button",
    presses: true,
    states: ["inbox/filter-open", "project-issues/drawer-filter-open"],
    text: "onOpenChange: setFilterOpen",
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "components/MoreMenu.tsx",
    kind: "button",
    presses: true,
    states: ["inbox/more-open", "project-issues/drawer-more-open", "issue-artifacts/more-open"],
    text: "control={CONTROL.moreMenu}",
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/search/SearchPalette.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/search-filter-open"],
    text: "trigger={{ ...narrowing",
  },
  {
    dialog: "components/ContextRing.tsx",
    file: "components/ContextRing.tsx",
    kind: "button",
    presses: true,
    states: ["agent-live/context-open"],
    text: 'data-testid="agent-context-ring"',
  },
  {
    dialog: "features/agent-view/MessageBoxHelp.tsx",
    file: "features/agent-view/MessageBoxHelp.tsx",
    kind: "button",
    presses: true,
    states: ["agent-live/help-open"],
    text: 'data-testid="agent-help"',
  },
  {
    dialog: "features/ask-body/DeclineControl.tsx",
    file: "features/ask-body/useAskCardMenu.tsx",
    kind: "button",
    presses: true,
    states: [
      "inbox/decline-open",
      "project-issues/drawer-decline-open",
      "issue-conversation/margin-decline-open",
      "issue-conversation/turn-decline-open",
      "issue-spec/doc-decline-open",
      "project-document/decline-open",
      "issue-dashboard/waiting-decline-open",
    ],
    text: 'id: "decline"',
  },
  {
    dialog: "components/PeoplePicker.tsx",
    file: "features/ask-body/useAskCardMenu.tsx",
    kind: "button",
    presses: true,
    states: [
      "inbox/hand-on-open",
      "project-issues/drawer-hand-on-open",
      "issue-conversation/margin-hand-on-open",
      "issue-conversation/turn-hand-on-open",
      "issue-spec/doc-hand-on-open",
      "project-document/hand-on-open",
      "issue-dashboard/waiting-hand-on-open",
    ],
    text: 'id: "hand-on"',
  },
  {
    dialog: "features/inbox/DefinePopover.tsx",
    file: "features/ask-body/useAskCardMenu.tsx",
    kind: "button",
    presses: true,
    states: [
      "inbox/define-open",
      "project-issues/drawer-define-open",
      "issue-conversation/margin-define-open",
      "issue-conversation/turn-define-open",
      "issue-spec/doc-define-open",
      "project-document/define-open",
      "issue-dashboard/waiting-define-open",
    ],
    text: 'id: "define"',
  },
  {
    dialog: "features/inbox/DefinePopover.tsx",
    file: "features/inbox/ask-card-keys.ts",
    kind: "key",
    presses: true,
    reason:
      "The answered change card has no split menu. Select its words and press d to open Define.",
    states: ["answers/change-answer-define-open"],
    text: 'keys: "d"',
  },
  {
    dialog: "components/PanelTrigger.tsx",
    file: "features/ask-body/AskAsker.tsx",
    kind: "button",
    presses: true,
    states: [
      "inbox/askers-open",
      "inbox/recipients-open",
      "project-issues/drawer-askers-open",
      "project-issues/drawer-recipients-open",
      "issue-conversation/margin-recipients-open",
      "issue-conversation/turn-recipients-open",
      "issue-spec/margin-askers-open",
      "issue-spec/doc-recipients-open",
      "issue-dashboard/waiting-recipients-open",
      "project-document/askers-open",
      "project-document/recipients-open",
      "answers/change-answer-askers-open",
      "answers/change-answer-recipients-open",
    ],
    text: "panelLabel={tooltips ? askerTitle",
  },
  {
    dialog: "features/delivery/DrillDown.tsx",
    file: "features/delivery/PRList.tsx",
    kind: "row",
    presses: true,
    reason:
      "Pressed: a click on the first row. No mark: a table row is no button (WAI-ARIA 1.2 gives " +
      "`row` no `aria-haspopup`), and it takes no Tab stop (`tabIndex={-1}`).",
    states: ["delivery/pr-details-open"],
    text: "data-pr-row={row.original.pr.id}",
  },
  {
    dialog: "features/delivery/DrillDown.tsx",
    file: "features/delivery/PRList.tsx",
    kind: "key",
    presses: false,
    reason:
      "No: a key, no element; it clicks the row's `data-pr-open` cell, which opens the same " +
      "dialog as the row.",
    states: ["delivery/pr-details-open"],
    text: 'keys: "o"',
  },
  {
    dialog: "features/delivery/DrillDown.tsx",
    file: "features/delivery/PRList.tsx",
    kind: "key",
    presses: false,
    reason: "No: a key on a focused row, no element; the same dialog as the row.",
    states: ["delivery/pr-details-open"],
    text: 'keys: "Enter"',
  },
  {
    dialog: "features/delivery/DrillDown.tsx",
    file: "features/delivery/PRList.tsx",
    kind: "button",
    presses: true,
    states: ["delivery/deploy-details-open"],
    text: "onSelectRun(runId)",
  },
  {
    dialog: "features/delivery/DrillDown.tsx",
    file: "features/delivery/Timeline.tsx",
    kind: "canvas",
    presses: false,
    reason:
      "No: a canvas has no element to mark; the list's row and its deploy run button open the " +
      "same dialog in the same mount (`DeliveryPage.tsx`).",
    states: ["delivery/pr-details-open", "delivery/deploy-details-open"],
    text: 'instance.on("click"',
  },
  {
    dialog: "features/delivery/DrillDown.tsx",
    file: "features/delivery/Timeline.tsx",
    kind: "canvas",
    presses: true,
    reason:
      "Pressed: `clickShape` on the failure of run 501. No mark: a canvas has no element, and " +
      "the list draws no failure.",
    states: ["delivery/failure-details-open"],
    text: 'instance.on("click"',
  },
  {
    dialog: "features/delivery/SessionGroupsEditor.tsx",
    file: "features/delivery/DeliveryPage.tsx",
    kind: "button",
    presses: true,
    states: ["delivery/groups-editor-open"],
    text: "onClick={() => setEditingGroups(true)}",
  },
  {
    dialog: "features/doc/ApprovalChip.tsx",
    file: "features/doc/ApprovalChip.tsx",
    kind: "button",
    presses: true,
    states: [
      "issue-plan/reviews-open",
      "issue-artifacts/reviews-open",
      "issue-spec/header-reviews-open",
    ],
    text: "setReviewsOpen(true)",
  },
  {
    dialog: "features/doc/ApprovalChip.tsx",
    file: "features/doc/ApprovalChip.tsx",
    kind: "button",
    presses: true,
    states: ["issue-spec/request-changes-open"],
    text: "requestChangesPress.onClick()",
  },
  {
    dialog: "features/doc/NameVersionDialog.tsx",
    file: "features/issue/SpecToolbar.tsx",
    kind: "button",
    presses: true,
    states: ["issue-spec/name-version-open"],
    text: 'aria-label="Name version"',
  },
  {
    dialog: "features/doc/NameVersionDialog.tsx",
    file: "features/artifacts/ArtifactHeader.tsx",
    kind: "button",
    presses: true,
    states: ["issue-artifact/name-version-open", "project-document/name-version-open"],
    text: "toolbar.requestNamedVersion",
  },
  {
    dialog: "features/inbox/InboxDrawer.tsx",
    file: "features/sidebar/Sidebar.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/inbox-drawer-open"],
    text: 'aria-label="Peek at the inbox without leaving this page"',
  },
  {
    dialog: "features/inbox/InboxDrawer.tsx",
    file: "app.tsx",
    kind: "key",
    presses: false,
    reason: 'No: a key and an option of the palette, no button; the same dialog as "Peek".',
    states: ["project-issues/inbox-drawer-open"],
    text: 'keys: "i"',
  },
  {
    dialog: "features/inbox/InboxDrawer.tsx",
    file: "app.tsx",
    kind: "button",
    presses: false,
    reason:
      "No: the compact header's Peek is drawn only below 1280 px, where no scan row runs; the " +
      "same dialog as the rail's Peek.",
    states: ["project-issues/inbox-drawer-open"],
    text: 'aria-label="Peek at the inbox without leaving this page"',
  },
  {
    dialog: "features/inbox/ComposeDialog.tsx",
    file: "features/inbox/Inbox.tsx",
    kind: "button",
    presses: true,
    states: ["inbox/compose-open", "project-issues/drawer-compose-open"],
    text: 'label: "New message"',
  },
  {
    dialog: "features/inbox/ComposeDialog.tsx",
    file: "features/inbox/Inbox.tsx",
    kind: "key",
    presses: false,
    reason:
      "No: a key and an option of the palette, no button; the same dialog in the same mount as " +
      '"New message".',
    states: ["inbox/compose-open", "project-issues/drawer-compose-open"],
    text: 'id: "compose"',
  },
  {
    dialog: "features/issue/CreateIssueDialog.tsx",
    file: "app.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/create-issue-open"],
    text: 'label="New issue"',
  },
  {
    dialog: "features/issue/CreateIssueDialog.tsx",
    file: "app.tsx",
    kind: "key",
    presses: false,
    reason: 'No: a key and an option of the palette, no button; the same dialog as "New issue".',
    states: ["project-issues/create-issue-open"],
    text: 'keys: "c"',
  },
  {
    dialog: "features/issue/UnsubscribeDialog.tsx",
    file: "features/inbox/AskRecipients.tsx",
    kind: "button",
    presses: true,
    states: [
      "answers/change-answer-unfollow-open",
      "inbox/unfollow-open",
      "project-issues/drawer-unfollow-open",
      "issue-conversation/margin-unfollow-open",
      "issue-conversation/turn-unfollow-open",
      "issue-spec/doc-unfollow-open",
      "issue-dashboard/waiting-unfollow-open",
      "project-document/unfollow-open",
    ],
    text: 'setConfirming({ kind: "follower"',
  },
  {
    dialog: "features/issue/UnsubscribeDialog.tsx",
    file: "features/inbox/AskRecipients.tsx",
    kind: "button",
    presses: true,
    states: [
      "inbox/unsubscribe-open",
      "answers/change-answer-unsubscribe-open",
      "project-issues/drawer-unsubscribe-open",
      "issue-conversation/margin-unsubscribe-open",
      "issue-conversation/turn-unsubscribe-open",
      "issue-spec/doc-unsubscribe-open",
      "issue-dashboard/waiting-unsubscribe-open",
      "project-document/unsubscribe-open",
    ],
    text: 'setConfirming({ kind: "subscriber"',
  },
  {
    dialog: "features/issue/UnsubscribeDialog.tsx",
    file: "features/issue/SubscribedAgents.tsx",
    kind: "button",
    presses: true,
    states: [
      "issue-conversation/header-unsubscribe-open",
      "project-document/document-unsubscribe-open",
    ],
    text: "onClick={() => setConfirming(subscriber)}",
  },
  {
    dialog: "features/issue/parent-status/ParentStatusDialog.tsx",
    file: "features/issue/IssueHeader.tsx",
    kind: "button",
    presses: true,
    states: ["issue-conversation/parent-status-open"],
    text: 'aria-label={pendingStatus === "done" ? "Close issue — Closing…" : "Close issue"}',
  },
  {
    dialog: "features/issue/parent-status/ParentStatusDialog.tsx",
    file: "features/issue/IssueHeader.tsx",
    kind: "button",
    presses: false,
    reason:
      "No: drawn only on a closed issue, and no scanned issue page is closed; the same dialog " +
      'in the same mount as "Close issue".',
    states: ["issue-conversation/parent-status-open"],
    text: 'aria-label={pendingStatus === "backlog" ? "Reopen issue — Reopening…" : "Reopen issue"}',
  },
  {
    dialog: "features/issue/parent-status/ParentStatusDialog.tsx",
    file: "features/issue/IssueHeader.tsx",
    kind: "select",
    presses: false,
    reason:
      "No: a pick in the Status list, the shared `MultiSelect`'s single pick: an option of a " +
      "listbox and no button, which asks only where Dispatch's dry run refuses the move, in the " +
      'same dialog as "Close issue".',
    states: ["issue-conversation/parent-status-open"],
    text: 'label="Status"',
  },
  {
    dialog: "features/issue/parent-status/ParentStatusDialog.tsx",
    file: "features/issue/IssueHeader.tsx",
    kind: "palette-option",
    presses: false,
    reason:
      "No: an option of the palette's listbox, no button, which asks only where the dry run " +
      'refuses the move, in the same dialog as "Close issue".',
    states: ["issue-conversation/parent-status-open"],
    text: 'label: "Close issue"',
  },
  {
    dialog: "features/issue/parent-status/ParentStatusDialog.tsx",
    file: "features/issue/IssueHeader.tsx",
    kind: "palette-option",
    presses: false,
    reason:
      "No: an option of the palette's listbox, offered only on a closed issue, which no " +
      'scanned issue page is; the same dialog as "Close issue".',
    states: ["issue-conversation/parent-status-open"],
    text: 'label: "Reopen issue"',
  },
  {
    dialog: "features/issue/parent-status/ParentStatusDialog.tsx",
    file: "features/project/IssueBoard.tsx",
    kind: "drag",
    presses: true,
    reason:
      'Pressed: from `board-view`, the seeded parent\'s card dragged to "Done (collapsed)". No ' +
      "mark: a drag, which asks only where the dry run refuses; the board mounts its own dialog, " +
      "another container than the header's, so the state is its own.",
    states: ["project-issues/board-parent-status-open"],
    text: "onDragEnd={onDragEnd}",
  },
  {
    dialog: "features/issue/parent-status/ParentStatusDialog.tsx",
    file: "features/project/IssueBoard.tsx",
    kind: "key",
    presses: false,
    reason: "No: a key on a focused card, no element; the same dialog as the drag.",
    states: ["project-issues/board-parent-status-open"],
    text: 'keys: "Shift+L"',
  },
  {
    dialog: "features/issue/parent-status/ParentStatusDialog.tsx",
    file: "features/project/IssueBoard.tsx",
    kind: "key",
    presses: false,
    reason: "No: a key on a focused card, no element; the same dialog as the drag.",
    states: ["project-issues/board-parent-status-open"],
    text: 'keys: "Shift+H"',
  },
  {
    dialog: "features/project/ConfirmDialog.tsx",
    file: "features/project/issues-table-rows.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/merge-epic-confirm-open"],
    text: "onMerge(target, actionsRef.current)",
  },
  {
    dialog: "features/project/ConfirmDialog.tsx",
    file: "features/project/issues-table-page.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/move-to-epic-open"],
    text: "void moveTo(selectedKeys, into)",
  },
  {
    dialog: "features/project/ConfirmDialog.tsx",
    file: "features/project/issues-table-page.tsx",
    kind: "button",
    presses: false,
    reason: SAME_CONFIRM_AS_MOVE,
    states: ["project-issues/move-to-epic-open"],
    text: "startNext(selectedKeys, selectedKeys.length > table.getRowModel().rows.length)",
  },
  {
    dialog: "features/project/ConfirmDialog.tsx",
    file: "features/project/IssuesTable.tsx",
    kind: "submit",
    presses: false,
    reason: SAME_CONFIRM_AS_MOVE,
    states: ["project-issues/move-to-epic-open"],
    text: 'submitLabel="Create epic"',
  },
  {
    dialog: "features/project/ConfirmDialog.tsx",
    file: "features/project/IssuesTable.tsx",
    kind: "button",
    presses: false,
    reason: SAME_CONFIRM_AS_MOVE,
    states: ["project-issues/move-to-epic-open"],
    text: "void newEpic(duplicateEpic.keys",
  },
  {
    dialog: "features/project/ConfirmDialog.tsx",
    file: "features/project/IssuesTable.tsx",
    kind: "button",
    presses: false,
    reason: SAME_CONFIRM_AS_MOVE,
    states: ["project-issues/move-to-epic-open"],
    text: "onClick={finish}",
  },
  {
    dialog: "features/project/EpicNameDialog.tsx",
    file: "features/project/issues-table-page.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/new-epic-open"],
    text: "void newEpic(selectedKeys)",
  },
  {
    dialog: "features/project/EpicNameDialog.tsx",
    file: "features/project/issues-table-rows.tsx",
    kind: "button",
    presses: true,
    states: ["project-issues/rename-epic-open"],
    text: "onRename();",
  },
  {
    dialog: "features/search/SearchPalette.tsx",
    file: "app.tsx",
    kind: "button",
    presses: true,
    states: SEARCH_OPEN_STATES,
    text: 'ariaKeyshortcuts={MOD_KEY_LABEL === "⌘" ? "Meta+K" : "Control+K"}',
  },
  {
    dialog: "features/search/SearchPalette.tsx",
    file: "app.tsx",
    kind: "key",
    presses: false,
    reason: "No: a key, no element; it opens the same bar as the rail's Search (`setBarOpen`).",
    states: SEARCH_OPEN_STATES,
    text: 'keys: "$mod+k"',
  },
  {
    dialog: "features/search/SearchPalette.tsx",
    file: "app.tsx",
    kind: "key",
    presses: false,
    reason: "No: a key, no element; it opens the same bar as the rail's Search (`setBarOpen`).",
    states: SEARCH_OPEN_STATES,
    text: 'keys: "/"',
  },
  {
    dialog: "features/search/SearchPalette.tsx",
    file: "app.tsx",
    kind: "key",
    presses: false,
    reason: "No: keys, no element; they open the same bar as the rail's Search (`setBarOpen`).",
    states: SEARCH_OPEN_STATES,
    text: 'keys: "g p"',
  },
  {
    dialog: "features/shell/ShortcutHelp.tsx",
    file: "app.tsx",
    kind: "key",
    presses: true,
    reason: "Pressed: a key, `?`, which no button stands for.",
    states: SHORTCUTS_OPEN_STATES,
    text: 'keys: "?"',
  },
  {
    dialog: "features/shell/ShortcutHelp.tsx",
    file: "features/search/SearchPalette.tsx",
    kind: "palette-option",
    presses: false,
    reason:
      'No: the palette option "Keyboard shortcuts", an option of a listbox and no button; the ' +
      "same dialog as `?`.",
    states: SHORTCUTS_OPEN_STATES,
    text: "search-option-action-",
  },
  {
    dialog: "features/refs/picture-lightbox.ts",
    file: "features/doc/picture-view.ts",
    kind: "picture",
    presses: true,
    reason: "Pressed: a click on the picture in the editor. No mark: a picture, no button.",
    states: ["issue-spec/picture-open"],
    text: "openPictureLightbox(document, src, picture.caption)",
  },
  {
    dialog: "features/refs/picture-lightbox.ts",
    file: "features/refs/DispatchPicture.tsx",
    kind: "picture",
    presses: false,
    reason:
      "No: a picture, no button; `openPictureLightbox` builds the same `<dialog>` on " +
      "`document.body` whoever calls it.",
    states: ["issue-spec/picture-open"],
    text: "openPictureLightbox(element.ownerDocument, src, caption)",
  },
];

/** The agent session the entries `agent-live` and `agent-artifact` open, which
 *  `ReviewWrites.prepareAgentLive` and `prepareAgentArtifact` write: a UUID, which Dispatch's
 *  agent routes require, of its own, since the relay's replay is process-global and a session
 *  another spec seeded would carry that spec's frames. */
export const REVIEW_AGENT_SESSION = "01a07681-0a07-7000-8000-000000000001";

/** The words the replay `prepareAgentLive` publishes opens its assistant message with. */
export const REVIEW_AGENT_REPLY = "Reading the route table before the scan.";

/** The picture `prepareAgentArtifact` uploads to that session, and the slug it lands at. */
export const REVIEW_AGENT_PICTURE = "review-shot.png";
export const REVIEW_AGENT_PICTURE_SLUG = "review-shot-png";

/** The fake GitHub repository `prepareArchitecture` serves CORE's architecture model from. */
export const REVIEW_ARCHITECTURE_REPO = "legion/review-architecture";

/** The architecture model that repository holds: one component the corpus's work is attached to,
 *  Web, under a parent, Dispatch, as `e2e/architecture.e2e.ts`'s model nests Web under Platform. */
export const REVIEW_ARCHITECTURE_MODEL: Readonly<Record<string, string>> = {
  "dispatch.md": "---\ntitle: Dispatch\n---\nThe issue tracker and its dashboard.\n",
  "web.md":
    "---\ntitle: Web\nparent: dispatch\npaths: [packages/dispatch/web]\n---\nThe dashboard.\n",
};

/** The commit the fake GitHub answers for that model (`commitFor` in `e2e/fake-github.ts`): the
 *  SHA-1 of its files, which the page's source line names by its first 8 characters once the
 *  import is read back. */
const REVIEW_ARCHITECTURE_COMMIT = createHash("sha1")
  .update(JSON.stringify(REVIEW_ARCHITECTURE_MODEL))
  .digest("hex");

/** The corpus's one issue `prepareArchitecture` leaves unattached, so the Unassigned list draws
 *  it (`e2e/workspace.ts`). */
export const REVIEW_UNATTACHED_TITLE = "Snooze an Inbox row until tomorrow";

/** The route group of `route`: the first segment of the router path it stands for, so the pages
 *  of one part of the dashboard share a row; the catch-all route `*` is a group of its own. */
export function routeGroup(route: ReviewedRoute): string {
  return route.pattern.split("/")[1] ?? route.pattern;
}

/** Every reviewed route of `reviewRoutes`, in rows of at most `perRow`, in the list's order: a
 *  group's routes (`routeGroup`) share a row, consecutive groups share one while they fit, and a
 *  group larger than a row is split into rows of its own, whose last part may share the next
 *  group's row. No route is left out. */
export function routeRows(perRow: number): ReviewedRoute[][] {
  const groups = new Map<string, ReviewedRoute[]>();
  for (const route of reviewedRoutes) {
    const group = routeGroup(route);
    groups.set(group, [...(groups.get(group) ?? []), route]);
  }
  const rows: ReviewedRoute[][] = [];
  for (const group of groups.values()) {
    for (let start = 0; start < group.length; start += perRow) {
      const part = group.slice(start, start + perRow);
      const last = rows.at(-1);
      if (last !== undefined && last.length + part.length <= perRow) last.push(...part);
      else rows.push(part);
    }
  }
  return rows;
}

/** Waits until `route`'s page has settled, which is more than drawn.
 *
 *  A page that drew is a page whose first frame reached the screen. A page that settled is one
 *  that has stopped changing on its own. Between the two, a document's socket is still
 *  connecting, a query is still pending behind a heading that is already up, a reference chip
 *  still reads as the short form of what it points at, and a Markdown body still holds its own
 *  source while the parse worker formats it - and every one of those redraws the page with no
 *  reader touching it. Three pages were read in that gap by two runs of the same corpus
 *  ninety seconds apart, and the two runs disagreed about all of their text; each row above now
 *  names everything its page draws only once its data is in, which is the half of this wait
 *  that is a route's own.
 *
 *  The other half is page-wide and belongs to no row. No element may be left carrying
 *  `data-markdown-pending`, the mark a body wears while the parse worker owes its formatting
 *  (`web/src/features/refs/MarkdownBody.tsx`, `MarkdownPreview.tsx`). A body that long holds its
 *  own literal text until the answer lands, so a page read in between is a page of unformatted
 *  source, and it is cheap to rule out for every row at once rather than to argue per row about
 *  which bodies cross the threshold. And the shell's one Inbox number must be final, which every
 *  page draws and no row names; what tells a final number depends on what answers the page
 *  (below).
 *
 *  Both layers wait on this, and for the same reason. The visual one would otherwise commit a
 *  baseline of a state that lasted a few hundred milliseconds and compare every later run
 *  against it. The accessibility one would otherwise scan that same state: a scan of a
 *  half-resolved page reports findings about a page no reader sees - the contrast of a
 *  skeleton, the name of a chip that is about to be replaced - and misses the findings of the
 *  page a reader does read.
 *
 *  `requests` is where the page's requests in flight are read from, and its type says what
 *  answers the page, which chooses the rest of the wait. A page a real server answers
 *  (`listedRequests`: the shots, the scan and the foot sweep) waits for the ring an artifact
 *  header draws for 2 s after a link lands on its artifact (`ArtifactHeader.tsx`'s
 *  `highlighted`) to go: a shot inside those 2 s draws it and one after does not. The ring is
 *  counted page-wide, as the pending mark is, because most pages draw no artifact header, and an
 *  assertion on the header itself would wait for one to exist. And it waits for the Inbox number
 *  to hold one value for `INBOX_COUNT_QUIET_MS`, with nothing that moves it in flight
 *  (`waitForInboxCountQuiet`): there a write moves the number through a socket event, after a
 *  gap that no request and no mark shows. A page answered from routes (`trackDocumentRequests`:
 *  the layout rows, which measure geometry, and the settle row of
 *  `e2e/layout-measure.stub.e2e.ts`, which times this wait) waits for neither: not for the ring,
 *  a shadow that moves no box, and not for a window, but until no element carries the mark the
 *  app puts on the number while a read of it is out, with nothing that moves the number in
 *  flight (`waitForInboxCountUnmarked`). */
export async function waitForRouteSettled(
  page: Page,
  route: Pick<ReviewedRoute, "ready">,
  requests: PageRequests
): Promise<void> {
  await waitForRouteDrawn(page, route);
  switch (requests.answers) {
    case "routes":
      await waitForInboxCountUnmarked(page, requests.inFlight);
      return;
    case "server":
      await expect(page.locator('[data-testid="artifact-header"].ring-2')).toHaveCount(0);
      await waitForInboxCountQuiet(page, requests.inFlight);
      return;
    default:
      throw new Error(
        `no Inbox wait for the requests of ${JSON.stringify(requests satisfies never)}`
      );
  }
}

/** Waits until `route`'s page has drawn everything its row names (`ready`) and no element carries
 *  `data-markdown-pending`: the first half of `waitForRouteSettled`, which waits on this before
 *  the artifact header's ring and the Inbox number. A reader that reads neither of those two waits
 *  on this alone: the sweep of `e2e/scroll-box-names.e2e.ts`, which reads each box that scrolls,
 *  its role and its name. The ring is a shadow and the number is a link's words; neither adds,
 *  removes or names a box that scrolls, so the number's quiet window would hold the sweep half a
 *  second a page for nothing it reads. */
export async function waitForRouteDrawn(
  page: Page,
  route: Pick<ReviewedRoute, "ready">
): Promise<void> {
  for (const locator of route.ready(page)) {
    await expect(locator).toBeVisible();
  }
  await expect(page.locator("[data-markdown-pending]")).toHaveCount(0);
}

/** How long the Inbox number of a page a real server answers has to hold one value, with nothing
 *  it is read from in flight, before the page counts as settled. There the write that moves it
 *  reaches the rail as a refetch the live socket's event starts (`user_agent_state.updated`,
 *  `web/src/api/event-refresh.ts`), so there is a gap after the write has answered and before the
 *  next read is sent, in which no request is out and the number is not marked; this window has
 *  to be longer than that gap, which is tens of milliseconds over a local socket. */
const INBOX_COUNT_QUIET_MS = 500;

/** The mark the app puts on every element that draws the shell's Inbox number while a read the
 *  number adds up is being fetched (`useDrawnInboxCount`,
 *  `web/src/features/inbox/useInboxCount.ts`), as `data-markdown-pending` marks a body whose
 *  formatting is owed. */
const INBOX_COUNT_PENDING = "[data-inbox-count-pending]";

/** Whether a request to `url` feeds the shell's one Inbox number
 *  (`web/src/features/inbox/useInboxCount.ts`) or moves it. The reads are its three parts: the
 *  count of the asks waiting on the viewer (`GET /api/v1/me/asks/waiting-count`, asked once
 *  `/auth/whoami` says the viewer is a person), the pending credential requests the viewer may
 *  still decide, and the unread total of `GET /api/v1/me/replies`. No page's number reads the
 *  Inbox's own list (`GET /api/v1/inbox`), which only the Inbox page and its drawer read. The
 *  writes are the viewer's own read state under `/api/v1/me/`: the broadcast page's read mark
 *  (`PUT /api/v1/me/agents/{session}/state`, `useMarkShownRepliesRead` in
 *  `web/src/features/agents/unread.ts`) is one, and the reads under that prefix, the waiting
 *  count among them, answer the number too. */
function feedsInboxCount(url: string): boolean {
  const { pathname } = new URL(url);
  return (
    pathname === "/api/v1/credential-requests" ||
    pathname === "/auth/whoami" ||
    pathname.startsWith("/api/v1/me/")
  );
}

/** The URLs of the requests a page has in flight that feed the Inbox number. A source may leave
 *  out a request `feedsInboxCount` rejects, since the wait reads no other. */
type InFlightRequests = () => Promise<readonly string[]>;

/** The requests of a page a real server answers (`listedRequests`), whose Inbox number is waited
 *  for by its quiet window (`waitForInboxCountQuiet`). */
interface ServerAnsweredRequests {
  readonly answers: "server";
  readonly inFlight: InFlightRequests;
}

/** The requests of a page answered from routes (`trackDocumentRequests`), whose Inbox number is
 *  waited for by its mark (`waitForInboxCountUnmarked`). */
export interface RouteAnsweredRequests {
  readonly answers: "routes";
  readonly inFlight: InFlightRequests;
}

/** A page's requests in flight, and what answers them: `waitForRouteSettled` chooses the Inbox
 *  wait by `answers`, so a source that does not say what answers its page is refused by the
 *  compiler rather than handed one of the two waits. */
type PageRequests = RouteAnsweredRequests | ServerAnsweredRequests;

/** The requests of `page.requests()` - the page's latest hundred, which holds every request
 *  recent enough to still be waiting - that can still answer: the ones the page's current
 *  document sent (`requestsOfThisDocument`), each until Playwright has heard that it ended
 *  (`stillAnswering`). The source of a page a real server answers.
 *
 *  `stillAnswering` asks Playwright's server about a request it has not heard the end of, so only
 *  the requests the wait reads are asked: a page draws a hundred of them and reads the Inbox
 *  number through four. */
export function listedRequests(page: Page): ServerAnsweredRequests {
  return {
    answers: "server",
    inFlight: async () => {
      const waiting: string[] = [];
      // Every request is asked, not only those up to the first still in flight, so the next poll
      // has heard of each one that has already ended.
      for (const request of await requestsOfThisDocument(page)) {
        if (feedsInboxCount(request.url()) && stillAnswering(request)) waiting.push(request.url());
      }
      return waiting;
    },
  };
}

/** Starts reading `page`'s requests by the document that sent them, for a page whose answers come
 *  from routes, and answers the requests in flight that the document the page shows now sent.
 *  Call it before the page's first load: a request sent before it is not seen. Chromium only: it
 *  opens a CDP session on the page.
 *
 *  A page whose answers come from routes needs it (the layout rows, `e2e/layout-check.ts`, and
 *  `e2e/layout-measure.stub.e2e.ts`). Such a page can replace its document on its own after the
 *  load - the app reloads when a lazy chunk fails to download
 *  (`features/shell/DeploymentResilience.tsx`), which a network change on a busy host provokes -
 *  and a request a route held when its document went stays in `page.requests()` for ever, with
 *  neither an answer nor a failure, so a wait that read `listedRequests` would never settle. The
 *  document that sent a request (its `loaderId`) is what tells them apart, and only Chromium's
 *  own events carry it. */
export async function trackDocumentRequests(page: Page): Promise<RouteAnsweredRequests> {
  const cdp = await page.context().newCDPSession(page);
  const inFlight = new Map<string, { readonly document: string; readonly url: string }>();
  let shown = "";
  cdp.on("Network.requestWillBeSent", (event) => {
    inFlight.set(event.requestId, { document: event.loaderId, url: event.request.url });
  });
  cdp.on("Network.loadingFinished", (event) => inFlight.delete(event.requestId));
  cdp.on("Network.loadingFailed", (event) => inFlight.delete(event.requestId));
  cdp.on("Page.frameNavigated", (event) => {
    if (event.frame.parentId === undefined) shown = event.frame.loaderId;
  });
  await cdp.send("Network.enable");
  await cdp.send("Page.enable");
  shown = (await cdp.send("Page.getFrameTree")).frameTree.frame.loaderId;
  return {
    answers: "routes",
    inFlight: async () =>
      [...inFlight.values()].filter((sent) => sent.document === shown).map((sent) => sent.url),
  };
}

/** The rail's Inbox entry, the link whose text carries the shell's one Inbox number from the wide
 *  layout up (`Sidebar.tsx`). Below that width the rail is not drawn and this matches nothing.
 *  The quiet wait below reads the number through it, and the visual review masks it
 *  (e2e/visual.e2e.ts says why). */
export function railInboxLink(page: Page): Locator {
  return page.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name: /^Inbox/ });
}

/** The compact top bar's Inbox badge, which carries the shell's one Inbox number below the wide
 *  layout (`web/src/app.tsx`), where the rail is not drawn. From the wide layout up the top bar is
 *  not drawn and this matches nothing. The quiet wait below reads the number through it, and the
 *  visual review masks it as it masks the rail's entry (e2e/visual.e2e.ts says why). */
export function topBarInboxBadge(page: Page): Locator {
  return page
    .locator("header")
    .first()
    .getByText(/^Inbox( \d+)?$/);
}

/** Waits until the Inbox number of a page a real server answers has settled: none of the requests
 *  that feed it or move it is still waiting for its answer, and the number has then held one
 *  value for `INBOX_COUNT_QUIET_MS`. The number is read where this width draws it, through the
 *  rail's entry from the wide layout up and the first header's below (`railInboxLink`,
 *  `topBarInboxBadge`). It is the sum of reads that answer on their own time, so a page whose own
 *  content has settled can still draw a count that is about to change.
 *
 *  A stable value alone is not enough, because a value can hold for any window while the read
 *  that will change it is in flight; an idle network alone is not enough either, because the
 *  refetch a write causes is sent only once the socket's event arrives, and nothing marks the
 *  number before that refetch starts. So both are asked for, and the window restarts whenever
 *  either fails. The requests in flight come from `inFlight`. */
async function waitForInboxCountQuiet(page: Page, inFlight: InFlightRequests): Promise<void> {
  const count = wideLayout(page) ? railInboxLink(page) : topBarInboxBadge(page);
  let held: string | undefined;
  let heldSince = Date.now();
  await expect
    .poll(
      async () => {
        const waiting = (await inFlight()).some(feedsInboxCount);
        const reading = (await count.allTextContents()).join(" | ");
        if (waiting || reading !== held) {
          held = reading;
          heldSince = Date.now();
        }
        return Date.now() - heldSince;
      },
      {
        intervals: [100],
        message: `the Inbox number did not hold one value for ${INBOX_COUNT_QUIET_MS}ms with none of its requests in flight`,
      }
    )
    .toBeGreaterThanOrEqual(INBOX_COUNT_QUIET_MS);
}

/** Waits until the Inbox number of a page answered from routes is final: no element carries the
 *  pending mark (`INBOX_COUNT_PENDING`) and none of the requests that feed the number or move it
 *  is in flight, both read in each of two polls in a row, with no window.
 *
 *  The app marks every element that draws the number from TanStack Query's own fetch state
 *  (`useDrawnInboxCount`): from the render that starts a read's fetch, or, for a refetch started
 *  outside a render, from the render a scheduler tick after it starts; and it takes the mark away
 *  in the commit that draws the number those reads answered. The marked elements are the rail's
 *  Inbox link (`Sidebar.tsx`, whose placeholder is marked too while the rail is still to draw the
 *  link), the compact top bar's badge (`web/src/app.tsx`) and the Inbox's own bar on a phone
 *  (`PhoneInboxBar.tsx`), so the mark is read wherever a width draws the number. The new issue
 *  page's icon rail (`IconRail.tsx`) holds the number only in its Inbox link's accessible name,
 *  which draws nothing and moves no layout, so it carries no mark and this wait does not read it.
 *
 *  Such a page needs no window. The quiet window stands for the gap between a write's answer and
 *  the refetch its socket event starts, and on a replay no such event follows a write: the frames
 *  of the page's sockets are a recording's, sent as the page connects and subscribes and in
 *  answer to its own frames (`e2e/layout-sockets.ts`). So the number changes only through a
 *  read: a first read, a refetch or the credential list's poll. A recording run reaches the
 *  harness itself, and is the one run of these rows in which a write's event can come after this
 *  wait.
 *
 *  The requests in flight are still read, because a write under `/api/v1/me/` that moves the
 *  number is no read and marks nothing while it is out. They are read before the mark: a read
 *  whose end the tracker has heard of keeps its mark until the app has drawn the number it
 *  answered, so the mark, read last, holds the wait through that render. The requests in flight
 *  come from `inFlight`.
 *
 *  One final reading is not enough. A refetch started outside a render sends its request in the
 *  tick before its mark is drawn, and the tracker may not have heard of that request yet, so a
 *  poll inside that tick reads nothing in flight and nothing marked. The next poll comes at least
 *  one interval later (20 ms or more), longer than that tick and than the tracker's latency, so
 *  it reads the request or the mark; the wait answers only on two final readings in a row. */
async function waitForInboxCountUnmarked(page: Page, inFlight: InFlightRequests): Promise<void> {
  const marked = page.locator(INBOX_COUNT_PENDING);
  let finalBefore = false;
  await expect
    .poll(
      async () => {
        const waiting = (await inFlight()).filter(feedsInboxCount);
        if (waiting.length > 0) {
          finalBefore = false;
          return `in flight: ${waiting.join(", ")}`;
        }
        const count = await marked.count();
        if (count > 0) {
          finalBefore = false;
          return `${count} element(s) marked ${INBOX_COUNT_PENDING}`;
        }
        if (!finalBefore) {
          finalBefore = true;
          return "final once";
        }
        return "final";
      },
      {
        // Short at first, so a number that is final early is read early, then every 100 ms.
        intervals: [20, 50, 100],
        message: `the Inbox number stayed marked ${INBOX_COUNT_PENDING}, or a request that feeds it stayed in flight`,
      }
    )
    .toBe("final");
}

/** The requests of `page.requests()`'s list, in the order they were sent, that the document
 *  `page` shows now sent: those after the last navigation request of its main frame. A request
 *  sent before that belongs to a document that is gone, so it can no longer answer, and nothing
 *  may say so: Chromium can cancel a request of a document being replaced with neither
 *  `requestfinished` nor `requestfailed` (e2e/two-builds.multiprocess.e2e.ts met it), and a
 *  request no one reports ended would hold `stillAnswering`, and this wait, for ever. The app's
 *  own history navigations send no navigation request and keep their document, so the requests
 *  sent around them stay this document's. */
async function requestsOfThisDocument(page: Page): Promise<readonly Request[]> {
  const requests = await page.requests();
  const mainFrame = page.mainFrame();
  let first = 0;
  for (const [index, request] of requests.entries()) {
    if (request.isNavigationRequest() && request.frame() === mainFrame) first = index + 1;
  }
  return requests.slice(first);
}

/** Each request `stillAnswering` has asked Playwright's server about: false until the server
 *  has reported its end, and true after. */
const endedOnServer = new WeakMap<Request, boolean>();

/** Whether `request` can still answer: neither its response nor its failure has come.
 *
 *  Its own `existingResponse()` and `failure()` do not say so on their own. Measured in
 *  Playwright 1.64.1, a `Request` records its failure only if the test already held that object,
 *  or something listened for `requestfailed`, when it failed: Playwright's server sends the
 *  failure of no other request, and `page.requests()` hands a request over with the response it
 *  has but never with its failure. So a read the page aborted before this wait first listed it
 *  read as neither answered nor failed for as long as it stayed among the page's latest hundred,
 *  and the wait never saw its quiet window: 20 of 20 aborted `/api/v1/inbox` reads read back with
 *  neither, and on `/answers` one read aborted in the page failed this wait after 15,131 ms where
 *  a `requestfailed` listener let it settle in 935 ms. (A read cut off by a navigation away, which
 *  `openWithFloats` (e2e/foot-floats.ts) makes two of per route, belongs to a document that is
 *  gone: `requestsOfThisDocument` leaves it out, and it never reaches this function.) The server
 *  does hold the end: `request.response()` answers at once with the response of an answered
 *  request and with null for a failed one. So each request that shows neither is asked once, and
 *  it counts as in flight until that answer comes. The wait asks every such request of a poll in
 *  that poll, so however many of them have already ended, they cost it one poll. Asking needs no
 *  listener installed before the page opens, so every layer that waits here is covered as it
 *  stands. */
function stillAnswering(request: Request): boolean {
  if (request.existingResponse() !== null || request.failure() !== null) return false;
  const ended = endedOnServer.get(request);
  if (ended === true) return false;
  if (ended === undefined) {
    endedOnServer.set(request, false);
    const end = () => {
      endedOnServer.set(request, true);
    };
    // Rejected only once the page has closed, which ends the request too.
    void request.response().then(end, end);
  }
  return true;
}
