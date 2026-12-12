/**
 * The header and the ask card in the reviewed design (c-fixes and
 * c-quality): one row for each clause of R2 (rows 1 to 8, including the chosen priority/urgency
 * colour and status icon set), row 9 and row 10 on the Inbox's reading column, the row that the
 * audits open every surface of R1, the eight audits of the design's Part 5 (22.3) and the control
 * of the spacing audit's one exemption, the two rows that the header's refusals are the page's
 * word list's, the four inventory rows of Parts 1 and 2, one test for each member, the five rows
 * of the builds and the case of the header's count, and the states with timing that the part
 * adds, one test for each. Each row seeds its own (`header-ask-card-seed.ts`) and reads with a
 * mouse at 1440, 1024 and 390 px unless it names fewer; a row that reads with a finger opens a
 * context with touch.
 * Each row and audit that reads 390 px carries `@phone`, and the `iphone` project reads it at
 * 390 px alone, with touch (`widths`).
 * @stack real each row seeds its issues, questions and approval requests through the server and
 * reads back through the API what the header's controls and the ask card write: the issue's
 * status, priority, title and blockers, and the answer each question records
 */
import type { MyRepliesResponse } from "../web/src/api/types";
import { CONTROL } from "../web/src/components/control-names";
import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_DECLINE_WORDS,
  ASK_FORM_WORDS,
  ASK_HAND_ON_WORDS,
  ASK_KIND_WORDS,
  ASK_LINE_WORDS,
  ASK_LINK_WORDS,
  ASK_MENU_WORDS,
  ASK_RECORD_WORDS,
  ASK_SHARED_WORDS,
  ASK_SNOOZE_WORDS,
} from "../web/src/features/ask-body/ask-body-words";
import { URGENCY_LABELS } from "../web/src/features/inbox/ask-urgency";
import { TYPE_LABELS } from "../web/src/features/inbox/grouping";
import { blockedByControlName } from "../web/src/features/issue-page/details-names";
import { CRUMB_TITLE_LIMIT } from "../web/src/features/issue-page/IssueIdentityRow";
import { CONDENSED_AFTER } from "../web/src/features/issue-page/identity-block";
import { chipWords } from "../web/src/features/issue-page/node-row-chip";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import {
  BLOCKED_BY_REFUSALS,
  CONTROL_LABELS,
  STATE_LINES,
} from "../web/src/features/issue-page/page-words";
import { issueStatuses, statusLabel } from "../web/src/features/project/board-model";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import { framePageInset, frameRailOffset } from "../web/src/theme/shell-classes";
import { answerAsk, getArtifact, getAsk, getIssue, patchIssue } from "./api";
import { drawnField, readAtHostWidth, readBylineName } from "./ask-header-reader";
import { CARD_BYLINE } from "./ask-header-rows";
import { recordClipboard } from "./clipboard";
import { pageIds } from "./dismissed-seed";
import { documentEditor, marginCard } from "./editor";
import { listOf, listTrigger, pickFromList } from "./filters";
import { frameAndTask } from "./focus";
import { nextFrames, settledScrollTop } from "./frames";
import { handTo } from "./hand-on";
import {
  AGENT_TITLES,
  ANCHOR_QUOTE,
  ANSWER_NOTE,
  BLOCK_ASK_SESSION,
  CARD_STATES,
  type CardCase,
  type CardShapes,
  type CardStateName,
  type CardStateSeed,
  DESCRIBED_OPTIONS,
  forgetSeedProject,
  HEADER_STATES,
  type HeaderCase,
  type HeaderStateSeed,
  KEY_ENDED_TITLE,
  LONG_QUESTION,
  LONG_TITLE,
  OPTIONS,
  type OpenAskSeed,
  QUESTION,
  type R1Seeds,
  retractAsk,
  SETTLED_NOTE,
  SETTLED_WORDS,
  SHORT_QUESTION,
  seedAnchoredAsk,
  seedAnswerActs,
  seedAnsweredOptions,
  seedAnsweredQuestion,
  seedAnsweredThread,
  seedApprovalOfTwo,
  seedApprovalOnALongDashboard,
  seedApprovalWithReplies,
  seedBlockedBy,
  seedBoxAndBylines,
  seedCardShapes,
  seedCardState,
  seedChildRows,
  seedClaimedIssue,
  seedClosedIssue,
  seedDecisionBlock,
  seedDecisionsCards,
  seedEachStatus,
  seedEightOptions,
  seedFiveItems,
  seedGatedApprovals,
  seedGatedChild,
  seedGatedRequestOfTwo,
  seedGatedTree,
  seedHandOnInFlight,
  seedHeaderDocumentComment,
  seedHeaderState,
  seedHoverRefs,
  seedInheritedRepository,
  seedIssueAndParent,
  seedKeyNamedAsks,
  seedListOfThree,
  seedLongApproval,
  seedLongClaim,
  seedLongIssueTitle,
  seedLongParentTitle,
  seedLongRealDocument,
  seedMarginCards,
  seedNamedAgents,
  seedOpenAsk,
  seedPhoneRowColumns,
  seedProjectDocumentAsk,
  seedR1Shapes,
  seedReferenceInProse,
  seedReplyRow,
  seedReviewStates,
  seedRootIssue,
  seedRootWithLinks,
  seedRowKinds,
  seedSettledBlockOfClosedIssue,
  seedSettledCards,
  seedSidebarUnits,
  seedSwipeItems,
  seedThreadRows,
  seedThreeOpenQuestions,
  seedTurnLines,
  seedWideKeyParent,
  seedWideStripApproval,
  TALL_DOCUMENT_STEPS,
  WORDS_AFTER_REFERENCE,
} from "./header-ask-card-seed";
import { openDrawerRow } from "./inbox-drawer";
import { openFilterFields } from "./inbox-filter";
import {
  backToList,
  dragDividerTo,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { holdReadMarks, replyRowId } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { issueSidebar, marginShell, sidebarFold } from "./issue-page";
import {
  focusRow,
  focusThePage,
  nodeRow,
  nodeRows,
  openBlockDocument,
  rowAct,
} from "./issue-page-g";
import { answerTo, keptAges, keptWrites, pendingWrites, watchWrites } from "./keyed-writes";
import { measureHeaderFrame } from "./layout-issue-measure";
import { judgeHeaderFrame } from "./layout-judges";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { settledState, settledValue } from "./settled";
import {
  chromium,
  expect,
  type Locator,
  type Page,
  type Request,
  type Response,
  test,
} from "./test";
import { touchDrag } from "./touch";
import { assertPageFits } from "./unclipped";
import { signIn } from "./users";

test.beforeEach(() => forgetSeedProject());

/** Row 1's constant (the plan's "Row 1's constants"), measured with a mouse at
 *  9b7295235366023c83ece606751a76d75612dd6c, the merge commit on `main` (#6384), on
 *  the seed `seedOpenAsk({ replies: 0 })`.
 *  `head`: the space from the top of the Inbox item's surface (the reading view below the
 *  Inbox's split, else the pane) to the top of the ask body, 52 px at 390 px with touch too.
 *  The Inbox's Filter, View and search box belong to its separately scoped control bar, so the
 *  row reads neither them nor their heights on `main` (spec v8 R4). */
const MAIN = {
  head: { 390: 52, 1024: 128, 1440: 100 },
} as const;

/** The design language's control height for a width (Part 3, 15.1). */
function controlHeight(width: number): number {
  return width < 768 ? 36 : 28;
}

const WIDTHS = [1440, 1024, 390] as const;

/** The widths a row reads in the running project: the three with a mouse, and on the `iphone`
 *  project, which takes the rows tagged `@phone`, the phone's 390 px alone, with touch
 *  (c-fixes: each row at 390 px is tagged `@phone`). No row of this file
 *  carries `@pr`: the pull-request lane is at its cap of real-stack rows
 *  (`e2e/__tests__/pull-request-lane.test.ts`; Verification v11). */
function widths(): readonly (typeof WIDTHS)[number][] {
  return inboxWidths(WIDTHS);
}

async function at(page: Page, width: number): Promise<void> {
  await page.setViewportSize({ height: 900, width });
}

/** Goes to the issue page at `address` and waits until it draws its title. */
async function gotoIssuePage(page: Page, address: string): Promise<void> {
  await page.goto(address);
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
}

/** What the Inbox draws while its own read is out (`inbox/Inbox.tsx`): a status by this name,
 *  in place of the list. Until that read answers the page holds no row of any ask. */
const INBOX_LOADING = "Loading your inbox";

/** How long the Inbox's own read is given to answer. A run four workers wide shares one
 *  four-core runner between four stacks, and that read has taken longer to answer there than
 *  the 15 s an expectation waits: row 18's `[iphone]` reading ended at 15 s on a page drawing
 *  nothing but "Loading your inbox" (`logs/infra-6758-e2e-a28-rows-5q68n.log`), and row 12's
 *  the same way before it. The wait ends the moment the read answers, so a run that is not
 *  loaded pays nothing for it; what follows it keeps the expectation's own 15 s, now spent on
 *  what the page draws rather than on a read that had not come back. */
const INBOX_READ_WAIT = 60_000;

/** Waits until the Inbox's own read has answered: the status it draws while that read is out
 *  (`INBOX_LOADING`) is gone, within `INBOX_READ_WAIT`. */
async function expectInboxRead(page: Page, message: string): Promise<void> {
  await expect(page.getByRole("status", { name: INBOX_LOADING }), message).toHaveCount(0, {
    timeout: INBOX_READ_WAIT,
  });
}

/** The page's own completed Inbox read after a write response, as
 *  `inbox-answer-dismisses.e2e.ts`'s `inboxReadAfter` observes it. Register before the press;
 *  only a request started after `after` resolves answers this observer. The response lets the
 *  caller check which rows the page's refresh actually carries. */
function inboxReadAfter(page: Page, after: Promise<unknown>): Promise<Response> {
  let asking = false;
  void after.then(() => {
    asking = true;
  });
  const read = Promise.withResolvers<Response>();
  const inboxRead = (request: Request) => {
    const url = new URL(request.url());
    if (
      asking &&
      request.method() === "GET" &&
      url.pathname === "/api/v1/me/replies" &&
      url.searchParams.get("state") === "inbox"
    ) {
      page.off("request", inboxRead);
      void request.response().then(async (response) => {
        if (response === null) {
          read.reject(new Error("the Inbox read has no response"));
          return;
        }
        await response.finished();
        read.resolve(response);
      });
    }
  };
  page.on("request", inboxRead);
  return read.promise;
}

/** How long the first look for the opened item waits before the opening reads the list again:
 *  past the time a list that holds it takes to draw it, and a small part of the row's budget
 *  where it does not (`openInboxAt`). */
const FIRST_LOOK = 5_000;

/** Opens the Inbox on `askId` as the page draws it, at any width: the address names the item,
 *  and where the page draws no reading column beside its list, so `opened` does not stand once
 *  the page has read, the row is pressed to open it in place of the list. `opened` is what
 *  stands once the item is open. */
async function openInboxAt(page: Page, askId: string, opened: Locator): Promise<void> {
  await page.goto(`/?item=${askId}&assignee=everyone`);
  const row = inboxRow(page, askId).filter({ visible: true }).first();
  // Below the reading column's width the address opens the item in place of the list, which
  // stays in the page hidden, so whichever of the two is drawn stands first.
  const drawn = row.or(opened).first();
  // The list's own read is what every row of the Inbox stands on, so the wait follows it: a
  // row cannot be drawn before it answers, and waiting for the row instead spends the whole
  // wait on a page that is still loading.
  await expectInboxRead(page, "the Inbox's own read answers");
  // A read that answered without this ask in it: the Inbox's list of a just-written ask has
  // come back without it under a run four workers wide, and no later event brings it, so the
  // row waited out its whole budget on a list that would never hold it (row 18's `[iphone]`
  // reading, `logs/infra-6758-e2e-a28-rows-5q68n.log`, and row 18's `[chromium]` one,
  // `logs/infra-6758-e2e-whole2-z5xts.log`). One reload asks for the list again, and the wait
  // follows that read; a page that drew the item at once reloads nothing.
  const appeared = await drawn
    .waitFor({ state: "visible", timeout: FIRST_LOOK })
    .then(() => true)
    .catch(() => false);
  if (!appeared) {
    await page.reload();
    await expectInboxRead(page, "the Inbox's read answers after the reload");
  }
  await expect(drawn).toBeVisible();
  await page.waitForLoadState("networkidle");
  // The row is drawn and the page has gone quiet, so one read says whether opening it landed;
  // a row that did not open is pressed again here, and the wait below holds either way.
  if (!(await opened.isVisible())) await row.locator("time").first().click();
  await expect(opened).toBeVisible();
}

/** Opens the Inbox on the question `askId`, its card drawn. */
async function openInboxItem(page: Page, askId: string): Promise<void> {
  await openInboxAt(
    page,
    askId,
    page.locator(`[data-ask-card="${askId}"] [data-ask-body]`).first()
  );
}

/** The space above the ask body: from the item's surface (the reading view below 1280 px, the
 *  pane above it, or a Threads record) to the top of the body. */
async function headSpace(page: Page, askId: string): Promise<number> {
  return page.evaluate((id) => {
    const top = (selector: string) => document.querySelector(selector)?.getBoundingClientRect().top;
    const surface =
      top('[data-testid="inbox-reading-view"]') ??
      top("[data-thread-record]") ??
      top('[data-testid="inbox-pane"]') ??
      top(`[data-ask-card="${id}"]`) ??
      0;
    const body = top(`[data-ask-card="${id}"] [data-ask-body]`) ?? 0;
    return body - surface;
  }, askId);
}

/** The card's head, first line: from the top of the head to the foot of the row of controls the
 *  kind stands on - the kind, the urgency, the priority, Snooze and "⋯". It is what ruling 3
 *  holds Threads' record to ("within 1 px of the card's head in the Inbox at that width"): the
 *  Inbox's head draws the issue under that line (the design's 9.2 row 2) and the head in Threads
 *  draws none, since the page is that issue (9.1), so the whole heads differ by the issue's line
 *  and this is the line both hosts draw. */
async function headFirstLine(page: Page, askId: string): Promise<number> {
  return page.evaluate((id) => {
    const head = document.querySelector(`[data-ask-card="${id}"] [data-ask-card-head]`);
    if (head === null) return Number.NaN;
    const boxes = [...head.children].map((child) => child.getBoundingClientRect());
    const first = boxes[0];
    if (first === undefined) return Number.NaN;
    // The head wraps, so its first line is every child whose top is the first child's.
    const line = boxes.filter((box) => Math.abs(box.top - first.top) <= 1);
    return Math.max(...line.map((box) => box.bottom)) - head.getBoundingClientRect().top;
  }, askId);
}

/** The card's own head, wherever the card stands: from the top of the card's frame to the top
 *  of its ask body, with nothing of the surface above the frame counted. */
async function cardHeadSpace(page: Page, askId: string): Promise<number> {
  return page.evaluate((id) => {
    const card = document.querySelector(`[data-ask-card="${id}"]`);
    const body = card?.querySelector("[data-ask-body]") ?? null;
    if (card === null || body === null) return Number.NaN;
    return body.getBoundingClientRect().top - card.getBoundingClientRect().top;
  }, askId);
}

/** What the issue's line costs the card's head where the head draws it on a line of its own:
 *  the box of the head's child that holds the issue unit, with the row gap the head sets above
 *  it. Zero where the issue stands on the head's first line, and zero where the head draws no
 *  issue at all, as the head in Threads does not (the design's 9.1). */
async function headIssueLine(page: Page, askId: string): Promise<number> {
  return page.evaluate((id) => {
    const head = document.querySelector(`[data-ask-card="${id}"] [data-ask-card-head]`);
    const unit = head?.querySelector("[data-issue-unit]") ?? null;
    if (head === null || unit === null) return 0;
    const first = head.children[0]?.getBoundingClientRect();
    const own = [...head.children].find((child) => child.contains(unit))?.getBoundingClientRect();
    if (first === undefined || own === undefined || Math.abs(own.top - first.top) <= 1) return 0;
    return own.height + (Number.parseFloat(getComputedStyle(head).rowGap) || 0);
  }, askId);
}

/** The space the phone's reading view leaves above the card's body: its 44 px strip, the card's
 *  one 36 px head line and the 12 px between that head and the body (the design's Part 5, 21.2
 *  rule 2; Verification v25). `main`'s 52 px at that width was measured
 *  with no head over the card, which the owner's finding of 16:03Z puts there (row 15). */
const PHONE_HEAD = 92;

/** How far below the window's top the words of the card's own head line stand, and how far its
 *  card's body: the words are read from what is painted - every text run the head draws, the
 *  shortest of their tops - rather than from a box, since a box may stand higher than the words
 *  in it, and a reader reads the words (Verification v65). The surface is the card's frame head
 *  (`[data-ask-card-head]`), never the phone's strip over it: the strip names the item, and the
 *  card's own head is what Verification v65 holds to 56 px.
 *  `null` where the page draws no such card.
 */
async function headWordsAndBodyTop(
  page: Page,
  askId: string
): Promise<{ body: number; words: number } | null> {
  return page.evaluate((id) => {
    const card = document.querySelector(`[data-ask-card="${id}"]`);
    const body = card?.querySelector("[data-ask-body]") ?? null;
    const surface = card?.querySelector("[data-ask-card-head]") ?? null;
    if (body === null || surface === null) return null;
    const bodyTop = body.getBoundingClientRect().top;
    const range = document.createRange();
    const walker = document.createTreeWalker(surface, NodeFilter.SHOW_TEXT);
    let words = Number.POSITIVE_INFINITY;
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      if (parent === null || (node.textContent ?? "").trim() === "") continue;
      // What a screen reader alone reads stands in a 1 px box that clips it (`sr-only`).
      const own = parent.getBoundingClientRect();
      if (own.width <= 1 && own.height <= 1) continue;
      range.selectNodeContents(node);
      for (const rect of range.getClientRects()) {
        if (rect.width <= 0 || rect.height <= 0 || rect.top >= bodyTop - 1) continue;
        words = Math.min(words, rect.top);
      }
    }
    return { body: bodyTop, words: words === Number.POSITIVE_INFINITY ? bodyTop : words };
  }, askId);
}

test("row 1: the card's head is lower than on main @phone", async ({ page }) => {
  // With replies, `main` draws the thread above the ask body, so the space above the body would
  // count the thread; with none, both sides measure the head alone (the plan's "Row 1's
  // constants").
  const seed = await seedOpenAsk({ replies: 0 });
  const inboxHead: Partial<Record<(typeof WIDTHS)[number], number>> = {};
  const inboxHeadLine: Partial<Record<(typeof WIDTHS)[number], number>> = {};
  const inboxCardHead: Partial<Record<(typeof WIDTHS)[number], number>> = {};
  const inboxIssueLine: Partial<Record<(typeof WIDTHS)[number], number>> = {};
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const head = await headSpace(page, seed.askId);
    if (width === 390) {
      // At 390 px the strip and the card's one head line stand over the body, so the space
      // above it is read against their own bound (Verification v25).
      expect(head, "the head at 390 px").toBeLessThanOrEqual(PHONE_HEAD);
    } else {
      expect(head, `the head at ${width} px`).toBeLessThan(MAIN.head[width]);
    }
    // Lower than main's, and not below the design language's smallest control height at that
    // width: the head holds a line of controls, and a head under one of them hides it.
    expect(head, `the head at ${width} px`).toBeGreaterThanOrEqual(controlHeight(width));
    inboxHead[width] = head;
    inboxHeadLine[width] = await headFirstLine(page, seed.askId);
    inboxCardHead[width] = await cardHeadSpace(page, seed.askId);
    inboxIssueLine[width] = await headIssueLine(page, seed.askId);
  }
  // Threads at 1440 and 1024 px (ruling 3; Verification v32): build (b) draws a
  // question's record as the card, whose head - from the top of the record, which is the top of
  // the card, to the top of the card's ask body - is below main's Inbox head at the same width,
  // whose first line of controls is within 1 px of that line in the Inbox at that width
  // (`headFirstLine`), and which is itself within 1 px of the Inbox card's head less the line
  // the Inbox's head gives the issue (`cardHeadSpace` less `headIssueLine`, both read in this
  // run). The whole heads are not read against each other as they stand: the Inbox's draws the
  // issue on a line under the controls (the design's 9.2 row 2) and the record's draws none,
  // since the page is that issue (9.1). The phone project reads no Threads.
  for (const width of widths().filter((each) => each !== 390)) {
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
    const body = page
      .locator(`[data-thread-record] [data-ask-card="${seed.askId}"] [data-ask-body]`)
      .first();
    await expect(body, `the Threads record draws the card at ${width} px`).toBeVisible();
    const threadsHead = await body.evaluate(
      (element) =>
        element.getBoundingClientRect().top -
        (element.closest("[data-thread-record]")?.getBoundingClientRect().top ?? 0)
    );
    expect(threadsHead, `the Threads head at ${width} px`).toBeLessThan(MAIN.head[width]);
    const threadsLine = await headFirstLine(page, seed.askId);
    expect(
      Math.abs(threadsLine - (inboxHeadLine[width] ?? Number.NaN)),
      `the Threads head's first line at ${width} px, beside the Inbox's ${inboxHeadLine[width]} px`
    ).toBeLessThanOrEqual(1);
    const withoutIssueLine =
      (inboxCardHead[width] ?? Number.NaN) - (inboxIssueLine[width] ?? Number.NaN);
    expect(
      Math.abs(threadsHead - withoutIssueLine),
      `the Threads head at ${width} px, beside the Inbox card's head of ${inboxCardHead[width]} px less its issue line of ${inboxIssueLine[width]} px`
    ).toBeLessThanOrEqual(1);
  }
});

test("row 2: the header title is drawn at the page title size @phone", async ({ page }) => {
  const key = await seedRootIssue();
  for (const address of [`/issues/${key}`, `/issues/${key}?issue_page=new`]) {
    // The widths of this run: the project's own name decides them, never the page.
    for (const width of widths()) {
      await at(page, width);
      await page.goto(address);
      const title = page.getByRole("heading", { level: 1 }).first();
      await expect(title).toBeVisible();
      // Read as assertions that retry, so a heading the page draws again (the sidebar's slot
      // mounting) is read once it stands.
      await expect(title, `${address} at ${width}`).toHaveCSS("font-size", "20px");
      await expect(title, `${address} at ${width}`).toHaveCSS("line-height", "28px");
      await expect(title, `${address} at ${width}`).toHaveCSS("font-weight", "600");
    }
  }
});

test("row 3: priority and urgency stand side by side in the card @phone", async ({ page }) => {
  const seed = await seedOpenAsk({ priority: 1, urgency: "high" });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    await openInboxItem(page, seed.askId);
    // On a phone the card's own actions line holds the urgency word and then the priority, so
    // the two stand side by side in one place of the card (R2's heights); from 768 px up the
    // card's head holds them.
    const card = page.locator(`[data-ask-card="${seed.askId}"]`);
    const line = width < 768 ? card.locator("[data-ask-card-actions]") : card;
    const urgencyWord = line.locator("[data-ask-urgency]");
    const priorityControl = line.locator("[data-ask-priority]");
    await expect(urgencyWord, `the urgency at ${width}`).toBeVisible();
    await expect(priorityControl, `the priority at ${width}`).toBeVisible();
    // The two waits above drew the urgency and the priority, and a drawn control has a box.
    const urgency = await urgencyWord.boundingBox();
    // The same waits drew this one, whose box is read beside the urgency's.
    const priority = await priorityControl.boundingBox();
    expect(urgency).not.toBeNull();
    expect(priority).not.toBeNull();
    if (urgency === null || priority === null) return;
    const middle = (box: { y: number; height: number }) => box.y + box.height / 2;
    expect(
      Math.abs(middle(urgency) - middle(priority)),
      `one line at ${width}`
    ).toBeLessThanOrEqual(2);
    const gap = priority.x - (urgency.x + urgency.width);
    expect(gap, `adjacent at ${width}`).toBeGreaterThanOrEqual(0);
    expect(gap, `one spacing step at ${width}`).toBeLessThanOrEqual(8);
  }
});

test("row 4: each issue status draws one compact icon with no word @phone", async ({ page }) => {
  // The rings icons at each of three widths, each of the eight questions opened on its own:
  // the card's issue unit and the compact row draw the same set, its name and no word beside it.
  // Twenty-four openings and three page loads beside them exceed one row's usual few loads.
  test.setTimeout(240_000);
  const seeded = await seedEachStatus();
  const set = "rings";
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    const shapes = new Map<string, string>();
    // The done issue comes last (`STATUSES`): its header is read after the Inbox's rows.
    for (const { askId, issueKey, status } of seeded) {
      let icon: Locator;
      if (askId === undefined) {
        // A done issue closes its asks, so its status is read on its own page's header.
        await page.goto(`/issues/${issueKey}`);
        icon = page.locator("[data-header-status] [data-status-icon]").first();
      } else {
        await openInboxItem(page, askId);
        // The row's own mark: the rings icon, the status's words as its name, and no word beside it.
        const mark = page
          .locator(`[data-inbox-row="${askId}"] [data-inbox-status]`)
          .filter({ visible: true });
        if ((await settledValue(`the row's mark at ${width}`, () => mark.count())) > 0) {
          const rowIcon = mark.locator(`[data-status-icon="${status}"]`);
          await expect(rowIcon, `the row at ${width}: ${status}`).toHaveAttribute(
            "data-status-icon-set",
            set
          );
          await expect(rowIcon).toHaveAttribute("aria-label", statusLabel(status as never));
          expect(
            await rowIcon.evaluate(
              (svg) =>
                svg.parentElement?.textContent?.replace(svg.textContent ?? "", "").trim() ?? ""
            ),
            `the row at ${width}: ${status} draws no word`
          ).toBe("");
        }
        // Below 768 px the issue stands once, in the strip of the reading view over the card,
        // and from that width up in the card's own head, so the unit is read where it is drawn.
        icon = (width < 768 ? readingView(page) : page.locator(`[data-ask-card="${askId}"]`))
          .locator(`[data-issue-unit] [data-status-icon="${status}"]`)
          .first();
      }
      await expect(icon, `${set} at ${width}: ${status}`).toBeVisible();
      await expect(icon).toHaveAttribute("data-status-icon-set", set);
      await expect(icon).toHaveAttribute("aria-label", statusLabel(status as never));
      const { beside, shape } = await icon.evaluate((svg) => ({
        // No word beside it: the icon's own box holds the only copy of the word, as its name,
        // so what its parent draws apart from the icon names no status.
        beside: svg.parentElement?.textContent?.replace(svg.textContent ?? "", "") ?? "",
        shape: svg.innerHTML.replace(/<title>.*?<\/title>/, ""),
      }));
      shapes.set(status, shape);
      expect(beside, `${set} at ${width}: ${status} draws no word`).not.toContain(
        statusLabel(status as never)
      );
    }
    expect(new Set(shapes.values()).size, `${set} at ${width}: no two statuses share an icon`).toBe(
      9
    );
  }
});

test("row 5: an approval in the Inbox shows its thread under the request @phone", async ({
  page,
}) => {
  const seed = await seedApprovalWithReplies(3);
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    // An approval request draws no ask card: the pane draws its request and its document, so the
    // row is opened and the pane waited for.
    await openInboxAt(page, seed.askId, page.getByTestId("pane-approval-question"));
    const pane = inboxPane(page);
    const thread = pane.getByTestId(`thread-${seed.askId}`);
    await expect(thread, `the thread at ${width}`).toBeVisible();
    await expect(thread.locator("[data-reply]")).toHaveCount(2);
    await expect(thread.locator("[data-thread-order]")).toBeVisible();
    await expect(thread.getByRole("button", { name: /Show 1 earlier reply/ })).toBeVisible();
    const request = await pane.getByTestId("pane-approval-question").boundingBox();
    const replies = await thread.boundingBox();
    expect((replies?.y ?? 0) > (request?.y ?? 0), `under the request at ${width}`).toBe(true);
  }
});

/** The parts of a page the audits hold to the design language (the plan's implementing round 1,
 *  step 1; the design's Part 5, 22.3): the whole header, the whole card, the sidebar and the
 *  Inbox rows; besides them the parts the audits read before (the card's head, its thread's
 *  head, the header's status) and every design control wherever it stands. The Inbox's bar and
 *  its phone bar belong to the separately scoped control bar, so the audits do not read them
 *  (spec v8 R4, c-quality). */
const ROOTS = [
  "[data-issue-header]",
  "[data-ask-card]",
  "[data-issue-sidebar]",
  "[data-inbox-row]",
  "[data-ask-card-head]",
  "[data-thread-head]",
  "[data-header-status]",
  ".ds-control",
] as const;

const AUDITED = ROOTS.join(", ");

/** What the audits count as a control: each a person presses or types into. */
const CONTROLS = "button, a[role='button'], select, input, [role='button']";

/** Besides the audited parts, the places the glue check reads for a space the words hold and the
 *  layout drew as none: the approval link's "spec.md, version 22" inside a card, and the
 *  Dashboard's "Show the next five · 29 left". Below 80 rem under a finger every link and button
 *  is an inline flex box (`styles.css`), which drops the edge spaces of each child of it, and
 *  both lines lost theirs (the triage's item 24). The check reads them for that loss alone, so
 *  they are no roots: the other audits read the parts `ROOTS` names. */
const GLUED_PARTS = "[data-ask-approval-link], [data-dashboard-more]";

/** Besides the audited parts, the places the text-size check reads: the Dashboard's own group
 *  headings, the count of what waits on the reader and each tile's numeral. The Dashboard drew
 *  that count at 30 px, its heading at 16 px and a tile's numeral at 24 px - a fourth and a
 *  fifth size beside the design language's 12, 14 and 20 (the design's Part 3, 15.1, and Part 5,
 *  21.2 rule 4; the triage's item 46). No audit read them, since the Dashboard is not the card,
 *  the header, the sidebar or an Inbox row. They are no roots: the other audits read the parts
 *  `ROOTS` names. */
const TYPED_PARTS = "[data-dashboard-heading], [data-dashboard-tile-count]";

/** Every control the height audit and the press-square audit read: each design control, each
 *  control inside the roots that is not one, so a control the part did not restyle is read
 *  too, and today's comment composer's own send. That send stands in no root - the composer is
 *  neither the card nor the header - and it was drawn 36 px tall on a desktop against the
 *  design language's 28 px, with no reading of these audits over it (the triage's item 29; the
 *  design's Part 5, 21.2 rule 3). It is named here as well as by its class, so a build that
 *  takes the design control off it is still read. Below 768 px it is the phone's 36 px with
 *  the 44 px press square `styles.css` gives a design control, which is the rule every other
 *  control is read by. The composer's other controls are
 *  its own part's and are read nowhere here. */
const COMPOSER_SEND = '[data-comment-composer] button[type="submit"]';

const AUDITED_CONTROLS = [
  ".ds-control",
  COMPOSER_SEND,
  ...ROOTS.flatMap((root) => [`${root} :is(${CONTROLS})`, `${root}:is(${CONTROLS})`]),
].join(", ");

/** Every control the press-square audit reads: those above, the phone reading view's strip
 *  - Back and the item's steps - and the asker's name in the card's
 *  byline, the link to its live view that takes a press square of its own under a finger
 *  (`styles.css`'s `data-byline-name`). The strip is no part of the height audit's roots (it is
 *  the separately scoped control bar), but its squares stand over the card's head below it, so
 *  a head control whose square reaches into one of theirs is named as an overlap here rather
 *  than only as a press that lands on the strip.
 *  The name is a link and no control of the height audit, which holds a control to the design's
 *  heights; its square is read here like every other. */
const PRESSED_CONTROLS = `${AUDITED_CONTROLS}, [data-inbox-reading-bar] :is(${CONTROLS}), [data-byline-name] a.dispatch-inline-link`;

/** The design's one icon size (Part 5, 21.2 rule 3), which a checkbox or a radio is held to. */
const MARK_SIZE = 16;

/** What draws a mark rather than words: an icon, a picture, a checkbox and a radio. */
const MARKS = "svg, img, [role='img'], input[type='checkbox'], input[type='radio']";

/** Each drawn control that `selector` names, with the size of its box: a select laid invisibly
 *  over a design control's box (`ds-overlay`) is that box, and a field inside a design control's
 *  label (the Inbox's search box) is the label, which carries the box. A control a screen reader
 *  alone reaches stands in a 1 px box (`sr-only`) and draws nothing, so it is not read.
 *
 *  A checkbox or a radio (`mark`) is read by its own box: it is a mark beside its words, not a box
 *  of a control's height, so the audit holds it to the design's one icon size, 16 by 16 px (Part
 *  5, rule 3), and not to the control height, which would draw a 28 px tick box beside a 14 px
 *  line of words. Its hit target is still read with touch (`hitTargetsOf`), where a press on its
 *  label counts.
 *
 *  A capped group's "+N" control (`CappedGroup`, marked `data-layout-more`) is a 44 px press box
 *  around the pill it draws, which is the box of the control's height: the audit reads the pill,
 *  and the press-square audit still reads the press box around it.
 *
 *  A control inside an `inert` subtree that draws nothing is a copy the page lays out only to
 *  measure, and no control a reader meets: the byline lays out every state of the rewrite badge
 *  at once, invisible, inert and out of the accessibility tree (`inbox/RewriteBadge.tsx`'s
 *  `RewriteBadgeSizes`), and none of its buttons takes the focus or a press. So a box is passed
 *  over where it stands inside an `inert` subtree and also draws nothing: its computed
 *  `visibility` is not `visible`, or it or a box above it up to the subtree's root draws at
 *  opacity 0, or its own box is empty. `visibility` is inherited, and a box under a hidden one
 *  that sets it back to `visible` is drawn, so the box's own value is read; opacity is not
 *  inherited, and any box between hides what it holds, so each is read. `inert` alone is not
 *  enough: a control made inert while it still shows is one a reader sees, and it is read. The
 *  spacing walk (`findings`) and the press-square audit (`hitTargetsOf`) pass over the same
 *  boxes, each with its own copy of the test, since each runs in the page. */
async function controlsOf(page: Page, selector: string) {
  return page.evaluate((controls) => {
    const unseenInert = (element: Element) => {
      const root = element.closest("[inert]");
      if (root === null) return false;
      const box = element.getBoundingClientRect();
      if (box.width === 0 || box.height === 0) return true;
      if (getComputedStyle(element).visibility !== "visible") return true;
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        if (Number(getComputedStyle(at).opacity) === 0) return true;
        if (at === root) break;
      }
      return false;
    };
    return [...document.querySelectorAll<HTMLElement>(controls)]
      .filter((element) => {
        const own = element.getBoundingClientRect();
        return (
          element.tagName !== "LABEL" &&
          element.getClientRects().length > 0 &&
          (own.width > 1 || own.height > 1) &&
          !unseenInert(element)
        );
      })
      .map((element) => {
        const mark =
          element instanceof HTMLInputElement &&
          (element.type === "checkbox" || element.type === "radio");
        const pill =
          element.matches("button[data-layout-more], [data-layout-more] > button") &&
          element.firstElementChild instanceof HTMLElement
            ? element.firstElementChild
            : null;
        const box = (
          mark
            ? element
            : pill !== null
              ? pill
              : element.classList.contains("ds-overlay")
                ? (element.parentElement ?? element)
                : (element.closest<HTMLElement>("label.ds-control") ?? element)
        ).getBoundingClientRect();
        const label =
          element.getAttribute("aria-label") ??
          (mark ? element.closest("label") : element)?.textContent?.trim();
        const tag = mark
          ? `input[type=${(element as HTMLInputElement).type}]`
          : element.tagName.toLowerCase();
        return {
          height: Math.round(box.height),
          mark,
          name: `${tag} "${(label ?? "").slice(0, 30)}"`,
          width: Math.round(box.width),
        };
      });
  }, selector);
}

/** Every control `selector` names whose press square - the square a finger is owed (Part 5,
 *  22.3) - is not its own 44 by 44 px, read as the page draws it:
 *
 *  - the square is the control's `::after` box, which `styles.css` draws over the control and
 *    which takes no room in the layout, read from `getComputedStyle(element, "::after")` and
 *    placed in the control's padding box, inside any border it draws, as the browser places
 *    it, together with the control's own box: a press on the control itself is one it answers
 *    wherever the `::after` does not reach, and an `::after` drawn for something else - an
 *    icon, a rule - takes nothing away. A control that draws no `::after`
 *    - a replaced element, a native select laid over a design control's box - is its own box,
 *    and a field inside a design control's label takes the label's square, as the Inbox's
 *    search box and an option's radio do;
 *  - the square is at least 44 by 44 px and holds the control's drawn box;
 *  - a press on each of the square's four corners, just inside the arc its own `border-radius`
 *    draws there, and on the middle of each of its four edges lands on the control or inside
 *    it - on the box that carries the square or on what that box holds, never on a box that
 *    only holds the control, where a press is one the control never hears. That covers every
 *    point the old probe pressed on a centred square - 21 px each way from its centre - and
 *    four more;
 *  - no two squares of controls that share their nearest scroller overlap by a pixel or more:
 *    a press in the overlap goes to whichever of the two is drawn over the other, and the one
 *    under it loses that part of the square a finger is owed. A pair in two scrollers is left
 *    to the presses, which say whether each control can still be pressed where it stands. The
 *    reading view's head and the strip over it stand in different layers and share one pixel
 *    by design (`styles.css`: the head's square starts one pixel above the strip's foot),
 *    which their own check holds them to. Two squares of one control - a field and the label
 *    around it - are one square, not two. The pass reads every control the window shows at the
 *    moment it runs, before any of them is scrolled into the middle of the window.
 *
 *  Each control is brought to the middle of the window before its presses: a press can only
 *  land on a point the window shows, and on a phone the sidebar stands after the body. A
 *  control under an open dialog (the Inbox drawer) takes no press while the dialog stands over
 *  it, so it is not read there. A control inside an `inert` subtree that draws nothing is a copy
 *  laid out only to measure, which takes no press, and is not read either (`controlsOf`). */
async function hitTargetsOf(page: Page, selector: string): Promise<string[]> {
  return page.evaluate((controls) => {
    const findings: string[] = [];
    const dialog = document.querySelector('[aria-modal="true"]');
    const named = (element: Element) =>
      `${element.tagName.toLowerCase()} "${(element.getAttribute("aria-label") ?? element.textContent?.trim() ?? "").slice(0, 40)}"`;
    /** The box every part of a press area stands in. */
    const around = (parts: readonly DOMRect[]) => {
      const left = Math.min(...parts.map((part) => part.left));
      const top = Math.min(...parts.map((part) => part.top));
      return new DOMRect(
        left,
        top,
        Math.max(...parts.map((part) => part.right)) - left,
        Math.max(...parts.map((part) => part.bottom)) - top
      );
    };
    /** The element whose press square answers for a control: the box around a field or a native
     *  select carries it, since neither draws an `::after` of its own - a design control's
     *  label, or the box marked `ds-press` (`styles.css`). */
    const ownerOf = (element: Element) =>
      element.closest("label.ds-control, .ds-press") ?? element.closest("label") ?? element;
    /** The press square of `owner`, in the window's own coordinates. */
    const squareOf = (owner: Element) => {
      const box = owner.getBoundingClientRect();
      const parts = [box];
      const after = getComputedStyle(owner, "::after");
      if (after.content !== "none" && after.position === "absolute") {
        // The square is laid in the control's padding box, its containing block: the control is
        // `position: relative` wherever it draws a square, and an absolutely positioned box is
        // placed inside its containing block's border. So a control drawn in a border places
        // its square that border's width in from its own box, and each length a percentage
        // gives is a share of the padding box, not of the box the control draws.
        const own = getComputedStyle(owner);
        const leftBorder = Number.parseFloat(own.borderLeftWidth) || 0;
        const topBorder = Number.parseFloat(own.borderTopWidth) || 0;
        const padding = new DOMRect(
          box.left + leftBorder,
          box.top + topBorder,
          box.width - leftBorder - (Number.parseFloat(own.borderRightWidth) || 0),
          box.height - topBorder - (Number.parseFloat(own.borderBottomWidth) || 0)
        );
        const px = (value: string, whole: number) =>
          value.endsWith("%") ? (Number.parseFloat(value) / 100) * whole : Number.parseFloat(value);
        const width = px(after.width, padding.width);
        const height = px(after.height, padding.height);
        if (Number.isFinite(width) && Number.isFinite(height)) {
          const left =
            after.left !== "auto"
              ? padding.left + px(after.left, padding.width)
              : after.right !== "auto"
                ? padding.right - px(after.right, padding.width) - width
                : padding.left;
          const top =
            after.top !== "auto"
              ? padding.top + px(after.top, padding.height)
              : after.bottom !== "auto"
                ? padding.bottom - px(after.bottom, padding.height) - height
                : padding.top;
          // `translate(-50%, -50%)` centres the square on that place; the computed transform is
          // a matrix whose last two numbers are the move in px, each percentage of it already
          // taken of the square's own size.
          const [moveX, moveY] = /^matrix\(([^)]*)\)$/.exec(after.transform)
            ? after.transform.slice("matrix(".length, -1).split(",").map(Number).slice(4)
            : [0, 0];
          parts.push(new DOMRect(left + (moveX ?? 0), top + (moveY ?? 0), width, height));
        }
      }
      // A native control laid invisibly over a design control's box takes the presses on that
      // box, and `styles.css` holds it to 44 px under a finger (`ds-overlay`): the box's press
      // square is that one's.
      const overlay = owner.querySelector(":scope > .ds-overlay");
      if (overlay !== null) parts.push(overlay.getBoundingClientRect());
      // The press area takes the control's own box with it: the box answers a press of its own
      // wherever neither reaches, and an `::after` drawn for something else - an icon, a rule -
      // is no smaller press area than the control it stands in.
      return around(parts);
    };
    /** The nearest box that scrolls what stands in `element`, or the window itself: a box
     *  that clips what it draws, and a layer over the page (a `fixed` box) wherever one
     *  stands between. Two squares in one scroller hold one layout, whatever the reader
     *  scrolls; two in different scrollers move apart as either scrolls. */
    const scrollerOf = (element: Element) => {
      for (let at = element.parentElement; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.position === "fixed") return document.documentElement;
        if (!/^visible visible$/.test(`${style.overflowX} ${style.overflowY}`)) return at;
      }
      return document.documentElement;
    };
    /** The bar docked over the page that `element` stands in, or null where it stands in the
     *  page itself: its nearest `position: fixed` or `position: sticky` box. At 390 px under
     *  touch today's Conversation docks its composer in a fixed one, over the list, and the
     *  card's answer block is docked over the card's own words by a sticky one
     *  (`inbox/AskThread.tsx`'s `pinnedBlock`). A bar stays where it is while the reader
     *  scrolls and the page under it moves, so a control of the page and a control of a bar
     *  hold no one layout: what says whether each can be pressed where it is owed is whether
     *  the list can bring the page's control clear of the bar, which is read below
     *  (M15e: a sticky dock covers the words under it exactly as a fixed one does). */
    const layerOf = (element: Element): Element | null => {
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        const position = getComputedStyle(at).position;
        if (position === "fixed" || position === "sticky") return at;
      }
      return null;
    };
    // A box inside an `inert` subtree that draws nothing, as `controlsOf` passes over it.
    const unseenInert = (element: Element) => {
      const root = element.closest("[inert]");
      if (root === null) return false;
      const box = element.getBoundingClientRect();
      if (box.width === 0 || box.height === 0) return true;
      if (getComputedStyle(element).visibility !== "visible") return true;
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        if (Number(getComputedStyle(at).opacity) === 0) return true;
        if (at === root) break;
      }
      return false;
    };
    const read = [...document.querySelectorAll<HTMLElement>(controls)].filter(
      (element) =>
        element.tagName !== "LABEL" &&
        element.getClientRects().length > 0 &&
        (dialog === null || dialog.contains(element)) &&
        !unseenInert(element)
    );
    // Every square as the window shows them now, for the overlap below: a control scrolled into
    // the middle of the window for its presses would be read in another place than its
    // neighbours.
    const squares = read
      .map((element) => {
        const owner = ownerOf(element);
        return {
          element,
          layer: layerOf(element),
          owner,
          scroller: scrollerOf(element),
          square: squareOf(owner),
        };
      })
      .filter(({ element }) => {
        const box = element.getBoundingClientRect();
        return box.bottom > 0 && box.top < window.innerHeight;
      });
    // The two lines that stand one under the other at a fixed distance: the phone reading
    // view's strip, which lies over the item, and the frame head of the card right under it.
    // Their squares may share the one pixel `styles.css` gives them and no more (the head's
    // square starts one pixel above the strip's foot); the two stand in different layers, so
    // this pair is read by itself.
    const lines = (one: Element, other: Element) =>
      (one.closest("[data-inbox-reading-bar]") !== null &&
        other.closest("[data-ask-card-head]") !== null) ||
      (other.closest("[data-inbox-reading-bar]") !== null &&
        one.closest("[data-ask-card-head]") !== null);
    // Every other pair that shares its nearest scroller stands in one layout, and its squares
    // may not overlap at all: a press in the overlap goes to whichever of the two is drawn
    // over the other, and the one under it loses the part of its square a finger is owed
    // (Part 5, 22.3). A pair in two
    // scrollers moves with whichever the reader scrolls - a control scrolled under a strip is
    // covered by it, not clashing with it - and the presses below are what say whether each
    // control can still be pressed where it is owed. Two squares of one control - a field and
    // the label around it, a clear control inside the box that carries its square - are one
    // square, not two.
    for (const [at, one] of squares.entries()) {
      for (const other of squares.slice(at + 1)) {
        const across =
          Math.min(one.square.right, other.square.right) -
          Math.max(one.square.left, other.square.left);
        const down =
          Math.min(one.square.bottom, other.square.bottom) -
          Math.max(one.square.top, other.square.top);
        const overlap = `${named(one.element)} and ${named(other.element)}: their press squares overlap by ${Math.round(across)} by ${Math.round(down)} px`;
        if (lines(one.element, other.element)) {
          if (across > 1 && down > 1) findings.push(overlap);
          continue;
        }
        if (
          one.owner === other.owner ||
          one.owner.contains(other.owner) ||
          other.owner.contains(one.owner) ||
          one.scroller !== other.scroller ||
          // One of the two stands in a bar docked over the page and the other in the page:
          // the reader's scroll moves one and not the other, so the two hold no one layout and
          // the pair is read by the rule below instead.
          (one.layer === null) !== (other.layer === null)
        ) {
          continue;
        }
        if (across >= 1 && down >= 1) findings.push(overlap);
      }
    }
    // Every bar docked over the page, with the room it takes: its own box and the press
    // squares of the controls in it, since a square may hang past the bar's own edge.
    const bars = [...new Set(squares.map(({ layer }) => layer))]
      .filter((layer): layer is Element => layer !== null)
      .map((layer) => ({
        box: around([
          layer.getBoundingClientRect(),
          ...squares.filter((one) => one.layer === layer).map((one) => one.square),
        ]),
        layer,
      }));
    // A control of the page that stands under a docked bar is read where the reader can press
    // it: the list is scrolled until the
    // control stands clear of the bar, and its press square is read there. It fails where the
    // list cannot bring it clear - where the list keeps no room at its end for the bar, the
    // control under it can never be pressed, and no scroll of the reader's gives it back.
    for (const { element, layer, owner } of squares) {
      if (layer !== null) continue;
      for (const bar of bars) {
        if (bar.layer.contains(element)) continue;
        const under = () => {
          const square = squareOf(owner);
          return (
            Math.min(square.right, bar.box.right) - Math.max(square.left, bar.box.left) >= 1 &&
            Math.min(square.bottom, bar.box.bottom) - Math.max(square.top, bar.box.top) >= 1
          );
        };
        if (!under()) continue;
        element.scrollIntoView({ block: "center", inline: "nearest" });
        if (under()) {
          findings.push(
            `${named(element)}: ${named(bar.layer)} is docked over it and no scroll of the list brings its press square clear of that bar`
          );
        }
      }
    }
    for (const element of read) {
      element.scrollIntoView({ block: "center", inline: "nearest" });
      const owner = ownerOf(element);
      const square = squareOf(owner);
      const box = element.getBoundingClientRect();
      if (square.width < 43.5 || square.height < 43.5) {
        findings.push(
          `${named(element)}: its press square is ${Math.round(square.width)} by ${Math.round(square.height)} px, under 44 by 44`
        );
        continue;
      }
      if (
        box.left < square.left - 0.5 ||
        box.right > square.right + 0.5 ||
        box.top < square.top - 0.5 ||
        box.bottom > square.bottom + 0.5
      ) {
        findings.push(`${named(element)}: its press square does not hold the box it draws`);
        continue;
      }
      const middleX = (square.left + square.right) / 2;
      const middleY = (square.top + square.bottom) / 2;
      // A rounded corner is no part of a press area: a press inside its arc lands on whatever
      // stands under it, which is the browser's own reading of the shape and not a fault of
      // the layout. Each corner is pressed on its own 45° line, just inside that arc: the arc
      // of a radius `r` stands `r × (1 − 1/√2)` in from each edge there, and the press stands
      // one pixel further in. A corner with no radius keeps the one pixel. The
      // radius is the square's own - the box's that carries it where the square is that box,
      // as an option's label is its radio's square, the `::after`'s where the square is the one
      // it draws - held to half the square, as a browser holds a radius that would run past the
      // middle of the box.
      const ownerBox = owner.getBoundingClientRect();
      const ownBox = square.width <= ownerBox.width + 0.5 && square.height <= ownerBox.height + 0.5;
      const edges = getComputedStyle(owner, ownBox ? undefined : "::after");
      const cornerInset = (corner: string) => {
        const radius = Number.parseFloat(edges.getPropertyValue(`border-${corner}-radius`));
        const held = Math.min(
          Number.isFinite(radius) ? radius : 0,
          square.width / 2,
          square.height / 2
        );
        return held * (1 - 1 / Math.SQRT2) + 1;
      };
      const topLeft = cornerInset("top-left");
      const topRight = cornerInset("top-right");
      const bottomLeft = cornerInset("bottom-left");
      const bottomRight = cornerInset("bottom-right");
      for (const [x, y] of [
        [square.left + topLeft, square.top + topLeft],
        [square.right - topRight, square.top + topRight],
        [square.left + bottomLeft, square.bottom - bottomLeft],
        [square.right - bottomRight, square.bottom - bottomRight],
        [middleX, square.top + 1],
        [middleX, square.bottom - 1],
        [square.left + 1, middleY],
        [square.right - 1, middleY],
      ]) {
        const hit = document.elementFromPoint(x, y);
        // The press is the control's where it lands on the box that carries the square or on
        // what that box holds; a box around the control that answers it - a row, a column, the
        // page - takes the press for itself, and the control never hears it.
        if (hit === null || !owner.contains(hit)) {
          findings.push(
            `${named(element)}: a press at ${Math.round(x)},${Math.round(y)} in its press square (${Math.round(square.left)},${Math.round(square.top)} ${Math.round(square.width)} by ${Math.round(square.height)} px) lands on ${hit === null ? "nothing" : named(hit)} and misses it`
          );
        }
      }
    }
    return findings;
  }, selector);
}

/** No page scrolls sideways (`assertPageFits`), and no part of the header, the card or the
 *  sidebar stands past the window's edge: an ancestor that clips its overflow hides such a box
 *  rather than let the page scroll, so the page's scroll alone does not show it. A box cut
 *  inside one of these parts, by an ancestor of its own there that stands within the window (a
 *  truncated title, whose whole text is its tooltip), is a cut line, not an overflow. The
 *  Inbox's bar is the separately scoped control bar, which these rules do not read (R4). */
async function assertFits(page: Page): Promise<void> {
  await assertPageFits(page);
  const past = await page.evaluate(() => {
    const width = document.documentElement.clientWidth;
    const inside = (box: DOMRect) => box.left >= -1 && box.right <= width + 1;
    const found: string[] = [];
    const roots = document.querySelectorAll<HTMLElement>(
      "[data-issue-header], [data-ask-card], [data-issue-sidebar]"
    );
    for (const root of roots) {
      for (const element of [root, ...root.querySelectorAll<HTMLElement>("*")]) {
        const box = element.getBoundingClientRect();
        if (box.width === 0 || box.height === 0 || inside(box)) continue;
        let clipped = false;
        for (
          let up = element.parentElement;
          up !== null && root.contains(up);
          up = up.parentElement
        ) {
          if (getComputedStyle(up).overflowX !== "visible" && inside(up.getBoundingClientRect())) {
            clipped = true;
            break;
          }
        }
        if (!clipped) {
          found.push(`${element.tagName} from ${Math.round(box.left)} to ${Math.round(box.right)}`);
        }
      }
    }
    return found.slice(0, 10);
  });
  expect(past, `${page.url()}: boxes past the window's edge`).toEqual([]);
}

test("row 6: at 1024 px the header and the card fit", async ({ browser }) => {
  const seeds = await seedR1Shapes();
  for (const touch of [false, true]) {
    const context = await browser.newContext({
      hasTouch: touch,
      viewport: { height: 900, width: 1024 },
    });
    await signIn(context, "alice");
    const page = await context.newPage();
    try {
      for (const address of [`/issues/${seeds.root}`, `/issues/${seeds.root}?issue_page=new`]) {
        await gotoIssuePage(page, address);
        await assertFits(page);
      }
      await openInboxItem(page, seeds.question.askId);
      await assertFits(page);
      // The page has settled above (`assertFits` waits on it), so one pass reads its controls.
      for (const control of await controlsOf(page, ".ds-control")) {
        expect(control.height, `${control.name} with touch ${touch}`).toBe(28);
      }
      if (touch) expect(await hitTargetsOf(page, ".ds-control")).toEqual([]);
    } finally {
      await context.close();
    }
  }
});

/** The priority and urgency colour held by row 7, independent of product defaults: Blocking
 *  uses the palette's failed red, while P0, P1 and High stay neutral in the page's ink. */
const EXPECTED_PRIORITY_COLOUR = "grey";

type PriorityColourLevel = "blocking" | "high" | "p0" | "p1";
type PaletteColourToken = "--color-page-failed" | "--color-page-ink";

const PRIORITY_COLOUR_TOKENS: Readonly<
  Record<typeof EXPECTED_PRIORITY_COLOUR, Readonly<Record<PriorityColourLevel, PaletteColourToken>>>
> = {
  grey: {
    blocking: "--color-page-failed",
    high: "--color-page-ink",
    p0: "--color-page-ink",
    p1: "--color-page-ink",
  },
};

/** The status icon set held by row 8, independent of product defaults (`StatusGlyph` draws
 *  `data-testid="status-icon-<set>-<status>"`). */
const EXPECTED_STATUS_ICON_SET = "rings";

interface MeasuredColour {
  readonly blue: number;
  readonly green: number;
  readonly raw: string;
  readonly red: number;
  readonly rgb: string;
  readonly spread: number;
}

/** Maximum sRGB channel spread for a neutral grey colour (matches row 51's neutrality bound). */
const NEUTRAL_CHANNEL_SPREAD = 12;

/** Reads the computed text colour of `part` and the design palette token `token` declared on
 *  `:root`, painting each onto a 1x1 canvas so both compare in sRGB regardless of CSS syntax. */
async function readDrawnAndTokenColour(
  part: Locator,
  token: PaletteColourToken,
  named: string
): Promise<{ readonly drawn: MeasuredColour; readonly expected: MeasuredColour }> {
  await expect(part, named).toBeVisible();
  return part.evaluate((node, cssToken) => {
    const toRgb = (cssColour: string) => {
      const canvas = document.createElement("canvas");
      canvas.width = 1;
      canvas.height = 1;
      const paint = canvas.getContext("2d");
      if (paint === null) return null;
      paint.fillStyle = "#010203";
      paint.fillStyle = cssColour;
      if (paint.fillStyle === "#010203") {
        paint.fillStyle = "#fefdfc";
        paint.fillStyle = cssColour;
        if (paint.fillStyle === "#fefdfc") return null;
      }
      paint.fillRect(0, 0, 1, 1);
      const [red = 0, green = 0, blue = 0] = paint.getImageData(0, 0, 1, 1).data;
      return {
        blue,
        green,
        raw: cssColour,
        red,
        rgb: `rgb(${red}, ${green}, ${blue})`,
        spread: Math.max(red, green, blue) - Math.min(red, green, blue),
      };
    };
    const declared = getComputedStyle(document.documentElement).getPropertyValue(cssToken).trim();
    if (declared === "") {
      throw new Error(`the page defines no ${cssToken}`);
    }
    const probe = document.createElement("span");
    probe.style.color = `var(${cssToken})`;
    document.body.append(probe);
    const tokenCss = getComputedStyle(probe).color;
    probe.remove();
    const nodeCss = getComputedStyle(node).color;
    const drawn = toRgb(nodeCss);
    const expected = toRgb(tokenCss);
    if (drawn === null) {
      throw new Error(`could not measure drawn colour ${nodeCss}`);
    }
    if (expected === null) {
      throw new Error(`could not measure token ${cssToken} (${tokenCss})`);
    }
    return { drawn, expected };
  }, token);
}

/** Asserts that `part`'s computed text colour matches the palette token for `level` under
 *  `EXPECTED_PRIORITY_COLOUR`, and enforces the neutral-vs-chromatic distinction (Blocking is
 *  always red; P0, P1 and High carry no hue of their own). */
async function expectPriorityOrUrgencyColour(
  part: Locator,
  level: PriorityColourLevel,
  named: string
): Promise<void> {
  const token = PRIORITY_COLOUR_TOKENS[EXPECTED_PRIORITY_COLOUR][level];
  const { drawn, expected } = await readDrawnAndTokenColour(part, token, named);
  expect(
    drawn.rgb,
    `${named}: expected ${EXPECTED_PRIORITY_COLOUR} ${level} colour ${token} (${expected.rgb}), got ${drawn.rgb} (${drawn.raw})`
  ).toBe(expected.rgb);
  if (token === "--color-page-ink") {
    expect(
      drawn.spread,
      `${named}: neutral ${level} colour ${drawn.rgb} carries a hue of its own`
    ).toBeLessThanOrEqual(NEUTRAL_CHANNEL_SPREAD);
  } else {
    expect(
      drawn.spread,
      `${named}: chromatic ${level} colour ${drawn.rgb} lost its hue`
    ).toBeGreaterThan(NEUTRAL_CHANNEL_SPREAD);
    expect(
      drawn.red > drawn.green && drawn.red > drawn.blue,
      `${named}: ${token} (${drawn.rgb}) is red or orange dominant`
    ).toBe(true);
  }
}

// SLOW(>=2s): two asks seeded, then Inbox cards and issue headers read at three widths.
test("row 7: priority and urgency carry the colour he chose @phone", async ({ page }) => {
  test.slow();
  const blockingP0 = await seedOpenAsk({
    priority: 0,
    replies: 0,
    title: "Blocking question at P0 for priority and urgency colour",
    urgency: "blocking",
  });
  const highP1 = await seedOpenAsk({
    priority: 1,
    replies: 0,
    title: "High urgency question at P1 for priority and urgency colour",
    urgency: "high",
  });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    // Blocking and P0 in the ask card head (UrgencyWord card place and PriorityControl design).
    await openInboxItem(page, blockingP0.askId);
    expect(
      await page.evaluate(() => window.localStorage.getItem("dispatch.prototype.colour")),
      `at ${width} px: no localStorage override masks the shipped colour`
    ).toBeNull();
    const blockingHead = cardHead(inboxCard(page, blockingP0.askId), "inbox", width);
    const blockingUrgency = blockingHead.locator('[data-ask-urgency="blocking"]').first();
    await expect(blockingUrgency, `card Blocking urgency at ${width} px`).toHaveText(
      URGENCY_LABELS.blocking
    );
    await expectPriorityOrUrgencyColour(
      blockingUrgency,
      "blocking",
      `card Blocking urgency at ${width} px`
    );
    const p0Control = blockingHead
      .locator('[data-ask-priority] [data-priority-control="0"]')
      .first();
    await expectPriorityOrUrgencyColour(
      drawnWords(p0Control, "P0"),
      "p0",
      `card P0 priority at ${width} px`
    );
    await expectPriorityOrUrgencyColour(
      p0Control.locator("svg").first(),
      "p0",
      `card P0 urgent mark at ${width} px`
    );

    // High and P1 in the ask card head.
    await openInboxItem(page, highP1.askId);
    const highHead = cardHead(inboxCard(page, highP1.askId), "inbox", width);
    const highUrgency = highHead.locator('[data-ask-urgency="high"]').first();
    await expect(highUrgency, `card High urgency at ${width} px`).toHaveText(URGENCY_LABELS.high);
    await expectPriorityOrUrgencyColour(highUrgency, "high", `card High urgency at ${width} px`);
    const p1Control = highHead.locator('[data-ask-priority] [data-priority-control="1"]').first();
    await expectPriorityOrUrgencyColour(
      drawnWords(p1Control, "P1"),
      "p1",
      `card P1 priority at ${width} px`
    );

    // P0 and P1 in today's issue header (PriorityEditor design variant).
    for (const [level, label, issueKey] of [
      ["p0", "P0", blockingP0.issueKey],
      ["p1", "P1", highP1.issueKey],
    ] as const) {
      await gotoIssuePage(page, `/issues/${issueKey}`);
      const headerPriority = page
        .locator(`[data-issue-header] [data-priority-control="${level.slice(1)}"]`)
        .first();
      await expectPriorityOrUrgencyColour(
        drawnWords(headerPriority, label),
        level,
        `header ${label} priority at ${width} px`
      );
      if (level === "p0") {
        await expectPriorityOrUrgencyColour(
          headerPriority.locator("svg").first(),
          "p0",
          `header P0 urgent mark at ${width} px`
        );
      }
    }
  }
});

// SLOW(>=2s): nine statuses seeded, then eight Inbox cards and a header read at three widths.
test("row 8: the status icons are the set he chose @phone", async ({ page }) => {
  test.slow();
  const seeded = await seedEachStatus();
  expect(
    seeded.map(({ status }) => status),
    "seedEachStatus covers every real issue status"
  ).toEqual([...issueStatuses]);
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    const shapes = new Map<string, string>();
    let checkedStorage = false;
    for (const { askId, issueKey, status } of seeded) {
      const expectedTestId = `status-icon-${EXPECTED_STATUS_ICON_SET}-${status}`;
      let icon: Locator;
      if (askId === undefined) {
        await gotoIssuePage(page, `/issues/${issueKey}`);
        icon = page.locator(`[data-header-status] [data-status-icon="${status}"]`).first();
      } else {
        await openInboxItem(page, askId);
        if (!checkedStorage) {
          expect(
            await page.evaluate(() =>
              window.localStorage.getItem("dispatch.prototype.statusIcons")
            ),
            `at ${width} px: no localStorage override masks the shipped icon set`
          ).toBeNull();
          checkedStorage = true;
        }
        const mark = page
          .locator(`[data-inbox-row="${askId}"] [data-inbox-status]`)
          .filter({ visible: true });
        if ((await settledValue(`the row's mark at ${width}`, () => mark.count())) > 0) {
          const rowIcon = mark.locator(`[data-status-icon="${status}"]`).first();
          await expect(
            rowIcon,
            `row icon at ${width} px: ${status} uses ${EXPECTED_STATUS_ICON_SET}`
          ).toHaveAttribute("data-testid", expectedTestId);
          await expect(rowIcon, `row icon at ${width} px: ${status} label`).toHaveAttribute(
            "aria-label",
            statusLabel(status as never)
          );
        }
        icon = (width < 768 ? readingView(page) : page.locator(`[data-ask-card="${askId}"]`))
          .locator(`[data-issue-unit] [data-status-icon="${status}"]`)
          .first();
      }
      await expect(icon, `at ${width} px: ${status} icon is drawn`).toBeVisible();
      await expect(
        icon,
        `at ${width} px: ${status} renders ${EXPECTED_STATUS_ICON_SET}`
      ).toHaveAttribute("data-testid", expectedTestId);
      await expect(icon, `at ${width} px: ${status} label`).toHaveAttribute(
        "aria-label",
        statusLabel(status as never)
      );
      const shape = await icon.evaluate((svg) => svg.innerHTML.replace(/<title>.*?<\/title>/, ""));
      shapes.set(status, shape);
    }
    expect(
      new Set(shapes.values()).size,
      `at ${width} px: every status in ${EXPECTED_STATUS_ICON_SET} has a distinct icon`
    ).toBe(issueStatuses.length);
  }
});

/** Row 9's question, three sentences long, so the words the card draws fill more than one line
 *  at every width it is read at. */
const THREE_SENTENCES =
  "The mirror has drifted from the ledger twice this month. A replay would cost the eastern region a whole day of its writes. Do we replay it now, or wait for the next freeze?";

/** The Inbox widths rows 9 and 10 read (Verification v15, row 9):
 *  a phone's, the phone layout at its widest, the split width itself,
 *  and the four desktop widths up to 2560 px. */
const ROW_9_WIDTHS = [390, PHONE_LAYOUT_WIDTH, SPLIT_WIDTH, 1146, 1440, 1920, 2560] as const;
const ROW_10_WIDTHS = [390, SPLIT_WIDTH, 1146, 1440, 1920, 2560] as const;

/** The widths such a row reads in the running project: all of them with a mouse, and on the
 *  `iphone` project, which takes the rows tagged `@phone`, the phone's 390 px alone, with touch
 *  (`widths`). */
function inboxWidths<Width extends number>(all: readonly Width[]): readonly (Width | 390)[] {
  return test.info().project.name === "iphone" ? [390] : all;
}

/** The two widths of a row that leaves the middle one out: 1440 and 390 px with a mouse, and on
 *  the `iphone` project 390 px alone, with touch (`inboxWidths`). */
function outerWidths(): readonly (1440 | 390)[] {
  return inboxWidths([1440, 390]);
}

/** The box of `part`, which must be drawn. */
async function boxOf(part: Locator, named: string) {
  // The caller waited for this part to be drawn, and a drawn element has a box; the line below
  // says so where it has none.
  const box = await part.boundingBox();
  if (box === null) throw new Error(`${named} is not drawn`);
  return box;
}

test("row 9: at each Inbox width the question keeps at least half the card's width @phone", async ({
  page,
}) => {
  // The Inbox opened and read at seven widths.
  test.slow();
  const seed = await seedOpenAsk({ question: THREE_SENTENCES });
  for (const width of inboxWidths(ROW_9_WIDTHS)) {
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const card = page.locator(`[data-ask-card="${seed.askId}"]`).first();
    const body = card.locator("[data-ask-body]").first();
    const question = body.getByText(THREE_SENTENCES, { exact: true }).first();
    // The line that names who asked and when, which stands above the question (`AskBody`): the
    // line holding the ask's time, as the first-line rows of `ask-body-today.e2e.ts` read it.
    const asker = firstLineOf(card);
    for (const part of [card, question, asker]) await expect(part).toBeVisible();
    const cardBox = await boxOf(card, `the card at ${width} px`);
    const questionBox = await boxOf(question, `the question at ${width} px`);
    const askerBox = await boxOf(asker, `the asker's line at ${width} px`);
    expect(
      questionBox.width,
      `the question at ${width} px, in a card ${Math.round(cardBox.width)} px wide`
    ).toBeGreaterThanOrEqual(cardBox.width / 2);
    expect(
      askerBox.y + askerBox.height,
      `the asker's line at ${width} px stands above the question, which starts at ${Math.round(questionBox.y)} px`
    ).toBeLessThanOrEqual(questionBox.y + 1);
  }
});

/** How far the card's own edges stand inside the room the column it stands in gives it: the
 *  column's content box, inside the column's own padding, narrowed by the padding, the border
 *  and the scrollbar of each box the column draws the card in. A card that fills the column
 *  stands 0 px from each. */
async function cardEdgesIn(
  page: Page,
  askId: string,
  column: string
): Promise<{ left: number; right: number }> {
  return page.evaluate(
    ({ columnSelector, id }) => {
      const card = document.querySelector(`[data-ask-card="${id}"]`);
      const held = card?.closest(columnSelector) ?? null;
      if (card === null || held === null) {
        throw new Error(`no card of ${id} stands in ${columnSelector}`);
      }
      // A box's content box: `clientWidth` leaves out its borders and its scrollbar, and its
      // padding leaves out the room it keeps for itself.
      const room = (element: Element) => {
        const style = getComputedStyle(element);
        const edge = element.getBoundingClientRect().left + element.clientLeft;
        return {
          left: edge + Number.parseFloat(style.paddingLeft),
          right: edge + element.clientWidth - Number.parseFloat(style.paddingRight),
        };
      };
      let left = Number.NEGATIVE_INFINITY;
      let right = Number.POSITIVE_INFINITY;
      for (let up = card.parentElement; up !== null; up = up.parentElement) {
        const own = room(up);
        left = Math.max(left, own.left);
        right = Math.min(right, own.right);
        if (up === held) break;
      }
      const box = card.getBoundingClientRect();
      return { left: box.left - left, right: right - box.right };
    },
    { columnSelector: column, id: askId }
  );
}

/** The card's two edges stand within a pixel of the content box of the column it stands in. */
async function expectCardFillsColumn(
  page: Page,
  askId: string,
  column: string,
  named: string
): Promise<void> {
  const edges = await cardEdgesIn(page, askId, column);
  expect(
    Math.abs(edges.left),
    `${named}: the card's left edge stands ${Math.round(edges.left)} px inside the column's content box`
  ).toBeLessThanOrEqual(1);
  expect(
    Math.abs(edges.right),
    `${named}: the card's right edge stands ${Math.round(edges.right)} px inside the column's content box`
  ).toBeLessThanOrEqual(1);
}

/** The Inbox's reading column, which the pane and, below the split width, the reading view are
 *  the one column of. */
const INBOX_COLUMN = '[data-testid="inbox-pane"]';

/** Every other surface the card stands on, and the column each draws it in: the element the
 *  surface inventory names there (`surfaces`), which the card fills within its own padding
 *  (Verification v26 row 10). Threads and the new page's Dashboard draw the card once builds
 *  (b) and (a) do. */
const CARD_COLUMNS: readonly { ask: (seeds: R1Seeds) => string; column: string; name: string }[] = [
  { ask: (seeds) => seeds.question.askId, column: "[data-thread-record]", name: "Threads" },
  { ask: (seeds) => seeds.question.askId, column: "[data-turn]", name: "today's Conversation" },
  {
    ask: (seeds) => seeds.question.askId,
    column: '[data-testid^="dashboard-item-"]',
    name: "today's Dashboard",
  },
  {
    ask: (seeds) => seeds.question.askId,
    column: '[data-testid^="dashboard-item-"]',
    name: "the new page's Dashboard",
  },
  {
    ask: (seeds) => seeds.anchored.askId,
    column: "[data-margin-item]",
    name: "a document's comments margin",
  },
  {
    ask: (seeds) => seeds.decision.askId,
    column: "[data-dispatch-ask-block]",
    name: "an ask block in a document",
  },
];

test("row 10: the card takes the whole width of the column it stands in @phone", async ({
  page,
}) => {
  // The Inbox opened and read at six widths, and at two divider places besides; then six more
  // surfaces at three widths each.
  test.setTimeout(300_000);
  const seed = await seedOpenAsk();
  for (const width of inboxWidths(ROW_10_WIDTHS)) {
    await at(page, width);
    await openInboxItem(page, seed.askId);
    await expectCardFillsColumn(page, seed.askId, INBOX_COLUMN, `at ${width} px`);
    // The reader's own divider place is read at 1440 px: the card follows the pane to each end
    // of a drag, where R7 keeps the list 320 px and the pane 480 px wide.
    if (width !== 1440) continue;
    await page.getByTestId("inbox-pane-divider").dblclick();
    for (const [place, x] of [
      ["the window's left edge", 0],
      ["the window's right edge", width - 1],
    ] as const) {
      await dragDividerTo(page, x);
      await expectCardFillsColumn(
        page,
        seed.askId,
        INBOX_COLUMN,
        `at ${width} px with the divider dragged to ${place}`
      );
    }
  }
  // No column of the app chooses a width for the card: on every other surface it fills the
  // column it stands in too (the owner's words of 2026-11-30 19:45Z and 20:04Z; Verification
  // v26 row 10). The phone project reads the Inbox's own widths alone: these surfaces are read
  // from 1024 px up.
  if (test.info().project.name === "iphone") return;
  const shapes = await seedR1Shapes();
  const drawnBy = surfaces(page, shapes);
  for (const { ask, column, name } of CARD_COLUMNS) {
    const surface = drawnBy.find((each) => each.name === name);
    if (surface === undefined) throw new Error(`no surface named ${name}`);
    for (const width of [1024, 1440, 2560]) {
      await at(page, width);
      await settle(page, surface);
      const card = page.locator(`[data-ask-card="${ask(shapes)}"]`).filter({ visible: true });
      await expect(card.first(), `${name} at ${width} px: the card`).toBeVisible();
      await expectCardFillsColumn(page, ask(shapes), column, `${name} at ${width} px`);
    }
  }
});

/** Each part of `parts` that does not stand under the one before it, read in one pass over
 *  their boxes. A part that is not drawn at the moment of the pass is a fault of its own, not
 *  a throw: the pass is made again while the card lays itself out (`expectStacked`). */
async function stackFaults(parts: readonly (readonly [string, Locator])[]): Promise<string[]> {
  const faults: string[] = [];
  const boxes: { bottom: number; name: string; top: number }[] = [];
  for (const [name, part] of parts) {
    // A part not drawn at this moment is a fault of its own and no wait: the pass is made again
    // while the card lays itself out (`expectStacked`).
    const box = await part.boundingBox();
    if (box === null) {
      faults.push(`${name} is not drawn`);
      continue;
    }
    boxes.push({ bottom: box.y + box.height, name, top: box.y });
  }
  for (let at = 1; at < boxes.length; at += 1) {
    const above = boxes[at - 1];
    const below = boxes[at];
    if (above === undefined || below === undefined) continue;
    if (below.top < above.bottom - 1) {
      faults.push(
        `${below.name} does not stand under ${above.name}, which ends at ${Math.round(above.bottom)} px`
      );
    }
  }
  return faults;
}

/** The parts of a card, in the order they must stand: each is drawn, and each stands at or
 *  under the top of the one before it.
 *
 *  Their boxes are read again until one pass over them all finds no fault: a card lays itself
 *  out as its question's words and its thread arrive, and boxes read a moment apart across
 *  that are no reading of the card. A run four workers wide read the open question's options
 *  11 px above the foot of its question that way, and the same card alone was in order
 *  (`logs/infra-6758-e2e-a27-rows-9sqq9.log`, row 12). A card that really draws one part over
 *  another never agrees, and its fault stands at the end of the wait. */
async function expectStacked(
  parts: readonly (readonly [string, Locator])[],
  named: string
): Promise<void> {
  for (const [name, part] of parts) {
    await expect(part, `${named}: ${name}`).toBeVisible();
  }
  await expect
    .poll(() => stackFaults(parts), { message: `${named}: the card's parts, in order` })
    .toEqual([]);
}

/** The open card's turn line, as the accepted card at `d49eae81` draws it
 *  (`ask-body/AskTurnLine.tsx`; Verification v94, row 12). */
interface TurnReading {
  /** The turn's label (`turn-‹ask›`): "Waiting on ‹who›" where the question waits on somebody
   *  who is not the reader, "Handing on…" while a hand-on is out whoever's turn it is, and null on
   *  the reader's own turn, which draws no label. */
  readonly label: string | null;
  /** Who last handed the question on, which the line names with when ("handed on by ‹who›
   *  ‹t›") whoever's turn it is, alone on the reader's own turn; null where no hand-on is stored,
   *  or one is out. */
  readonly handedOnBy: string | null;
}

/** The reader's own turn, with no hand-on stored: the card draws no turn line at all. */
const OWN_TURN: TurnReading = { handedOnBy: null, label: null };

/** The turn line of the card `card` of `askId` that `reading` names, as a part `expectStacked`
 *  reads: its label, or where it draws none, who handed the question on. Null where the card
 *  draws no line. */
function turnLineOf(card: Locator, askId: string, reading: TurnReading): Locator | null {
  if (reading.label === null && reading.handedOnBy === null) return null;
  return card.locator(`[data-testid="turn-${askId}"], [data-ask-handed-on]`).first();
}

/** Checks that the menu the card's split button opens ("More actions", `useAskCardMenu`) holds
 *  Hand this question to…: the card hands its question on from there, and draws no control for it
 *  in a turn line (the card accepted at `d49eae81`). It opens the menu and closes it again. */
async function expectHandOnInMenu(
  page: Page,
  card: Locator,
  named: string,
  check: typeof expect = expect
): Promise<void> {
  const more = card.locator("[data-ask-menu-button]").first();
  await check(more, `${named}: the card's More actions`).toBeVisible();
  // A soft read above waited for the control; this says whether that wait held.
  if (!(await more.isVisible())) return;
  await more.click();
  const menu = page.locator("[data-ask-menu]");
  await check(
    menu.locator('[data-ask-menu-item="hand-on"]'),
    `${named}: Hand this question to… in the card's menu`
  ).toContainText(ASK_MENU_WORDS.hand_on);
  await page.keyboard.press("Escape");
  await check(menu, `${named}: the card's menu closes`).toHaveCount(0);
}

/** Checks what the open card `card` of `askId` draws for whose turn it is against `reading`: the
 *  label or none, who handed it on and when or nobody, never "Asked of" (the card accepted at
 *  `d49eae81` draws no such label), and Hand on in the card's menu. */
async function expectTurnLine(
  page: Page,
  card: Locator,
  askId: string,
  reading: TurnReading,
  named: string,
  check: typeof expect = expect
): Promise<void> {
  const label = card.getByTestId(`turn-${askId}`);
  if (reading.label === null) {
    await check(label, `${named}: no turn label on the reader's own turn`).toHaveCount(0);
  } else {
    await check(label, `${named}: whose turn it is`).toContainText(reading.label);
  }
  const handedOn = card.locator("[data-ask-handed-on]");
  if (reading.handedOnBy === null) {
    await check(handedOn, `${named}: no hand-on named`).toHaveCount(0);
  } else {
    await check(handedOn, `${named}: who handed it on`).toContainText(
      `${ASK_HAND_ON_WORDS.handed_on_by} ${reading.handedOnBy}`
    );
    await check(handedOn.locator("time"), `${named}: when it was handed on`).toBeVisible();
  }
  await check(card.getByText(/^Asked of\b/), `${named}: no "Asked of"`).toHaveCount(0);
  await expectHandOnInMenu(page, card, named, check);
}

/** Checks the answer line of an open question that offers options while no option is picked:
 *  the card's split action asks back until an option is picked, so the card draws no Answer,
 *  one Ask back (that action, with no second one beside it) and one Decline to answer
 *  (`useAskCardMenu`'s `asksBack`; `AskBody.test.tsx`, "on a question that offers options the
 *  action reads Ask back until an option is picked"). */
async function expectNoAnswerBeforePick(
  card: Locator,
  named: string,
  check: typeof expect = expect
): Promise<void> {
  for (const [name, count] of [
    [ASK_FORM_WORDS.answer, 0],
    [ASK_FORM_WORDS.ask_back, 1],
    [ASK_DECLINE_WORDS.decline, 1],
  ] as const) {
    await check(
      card.getByRole("button", { exact: true, name }),
      `${named}: ${count === 0 ? "no" : "one"} ${name} before a pick`
    ).toHaveCount(count);
  }
}

/** Picks the first option of the open question `askId` in `card` with a press on its radio, as
 *  the reader picks it, and checks that the pick sends no answer: it makes the card's action
 *  Answer, and the answer goes only when the reader presses it. */
async function pickFirstOption(
  page: Page,
  card: Locator,
  askId: string,
  named: string,
  check: typeof expect = expect
): Promise<void> {
  const sent = watchWrites(page, "POST", `/api/v1/asks/${askId}/answer`);
  const option = card.locator("[data-ask-option]").first();
  await check(option, `${named}: the first option`).toBeVisible();
  // A soft read above waited for the option; this says whether that wait held.
  if (!(await option.isVisible())) return;
  await option.click();
  await check(option, `${named}: the first option, picked`).toBeChecked();
  // One frame and one task after the pick, a write the press started has gone out.
  await frameAndTask(page);
  check(sent, `${named}: the pick sends no answer`).toEqual([]);
}

/** The card the Inbox's reading column draws for `askId`. */
function inboxCard(page: Page, askId: string): Locator {
  return page.locator(`[data-ask-card="${askId}"]`).filter({ visible: true }).first();
}

/** Every ask body the page draws stands inside a card that draws the new head: the old card
 *  drew the body with no frame of its own around it (c-fixes row 11). */
async function expectEveryBodyInACard(page: Page, named: string): Promise<void> {
  const loose = await page.evaluate(() =>
    [...document.querySelectorAll("[data-ask-body]")]
      .filter((body) => {
        if (body.getClientRects().length === 0) return false;
        const card = body.closest("[data-ask-card]");
        return card === null || card.querySelector("[data-ask-card-head]") === null;
      })
      .map((body) => body.textContent?.trim().slice(0, 40) ?? "")
  );
  expect(loose, `${named}: an ask body drawn outside the new card`).toEqual([]);
}

test("row 11: every open question in the Inbox draws the new card @phone", async ({ page }) => {
  // Three questions opened in turn at each of two widths.
  test.slow();
  const seed = await seedThreeOpenQuestions();
  const made = [
    ["the route dispatch ask uses", seed.toldAskId],
    ["a document's ask block", seed.blockAskId],
    ["a load's own seeding", seed.loadedAskId],
  ] as const;
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [way, askId] of made) {
      const named = `${way} at ${width} px`;
      await openInboxItem(page, askId);
      const card = inboxCard(page, askId);
      const head = card.locator("[data-ask-card-head]").first();
      await expect(head, `${named}: the card's head`).toBeVisible();
      const kind = head.locator("[data-ask-kind]").first();
      const urgency = head.locator("[data-ask-urgency]").first();
      // The issue stands once: at 390 px in the reading view's strip over the card, which
      // carries the item's issue in place of its title, and in the card's head at every other
      // width (Verification v25).
      const issue =
        width < 768
          ? page.locator("[data-inbox-reading-title]").first()
          : head.locator("[data-issue-unit]").first();
      for (const [part, what] of [
        [kind, "the kind"],
        [urgency, "the urgency"],
        [issue, "the issue"],
      ] as const) {
        await expect(part, `${named}: ${what}`).toBeVisible();
      }
      await expect(issue, `${named}: the issue names its key`).toContainText(seed.issueKey);
      // The kind and the urgency stand on the head's first line; the issue stands on that line,
      // where the head is too narrow on a line of its own under it, and at 390 px over the card
      // in the strip.
      const kindBox = await boxOf(kind, `${named}: the kind`);
      const urgencyBox = await boxOf(urgency, `${named}: the urgency`);
      expect(
        Math.abs(urgencyBox.y - kindBox.y),
        `${named}: the urgency stands on the head's first line, beside the kind`
      ).toBeLessThanOrEqual(2);
      if (width >= 768) {
        const issueBox = await boxOf(issue, `${named}: the issue`);
        expect(
          issueBox.y,
          `${named}: the issue stands on the head's first line or under it`
        ).toBeGreaterThanOrEqual(kindBox.y - 2);
      }
      await expectEveryBodyInACard(page, named);
    }
  }
});

/** The thread order the card reads in, set through the thread's own control. */
async function readInOrder(card: Locator, order: "newest" | "oldest", named: string) {
  const control = card.locator("[data-thread-order]").first();
  await expect(control, `${named}: the thread's order control`).toBeVisible();
  // The wait above drew the control, so this reads the order it stands at.
  if ((await control.getAttribute("data-thread-order")) !== order) await control.click();
  await expect(control, `${named}: the thread reads ${order} first`).toHaveAttribute(
    "data-thread-order",
    order
  );
}

/** The maximum gap beside the newest reply is 24 px. In Newest first it starts at the whole
 *  box-and-controls group's bottom; in Oldest first it ends at the writing field's top.
 *  Nothing unrelated may stand in that gap. */
const BESIDE = 24;

/** The box the reader writes in, as it stands in the card: the answer box of an open question
 *  (`[data-ask-answer]`), and the thread's own reply box once the question is settled. */
function writingBoxOf(card: Locator, settled: boolean): Locator {
  return settled
    ? card.getByRole("textbox", { name: "Reply" }).first()
    : card.locator("[data-ask-answer]").first();
}

/** A settled card's reply box's own send, Reply, which submits the box's form
 *  (`AskReplyComposer`). Threads also draws a Reply under each reply's words, a plain button
 *  that opens a box under that reply, so the send is told from those by its submit type. */
function replySendOf(card: Locator): Locator {
  return card
    .getByRole("button", { exact: true, name: "Reply" })
    .and(card.locator('[type="submit"]'));
}

/** The newest reply as the card draws it: the box that holds its byline and its words, which
 *  the box the reader writes in stands next to (`[data-reply]`). The words alone would leave the
 *  reply's own byline standing in the room between the two under Newest first. */
function replyBoxOf(card: Locator, words: string): Locator {
  return card.locator("[data-reply]").filter({ hasText: words }).first();
}

/** Checks the box and its complete controls footer beside the newest reply. Geometry failures
 *  are soft so a source reversion is read on every host; missing parts still stop the row. */
async function expectBoxBesideNewest(
  card: Locator,
  box: readonly [string, Locator],
  reply: Locator,
  order: "oldest" | "newest",
  named: string
) {
  const foot = card.locator("[data-ask-composer-foot]");
  await expect(foot, `${named}: the box's one controls footer`).toHaveCount(1);
  const boxBox = await boxOf(box[1], `${named}: ${box[0]}`);
  const footBox = await boxOf(foot, `${named}: the box's complete controls footer`);
  const replyBox = await boxOf(reply, `${named}: the newest reply`);
  expect
    .soft(footBox.y, `${named}: the controls footer stands below the writing field`)
    .toBeGreaterThanOrEqual(boxBox.y + boxBox.height);
  const gap =
    order === "oldest"
      ? boxBox.y - (replyBox.y + replyBox.height)
      : replyBox.y - (footBox.y + footBox.height);
  const edge = order === "oldest" ? box[0] : "the box-and-controls group";
  expect
    .soft(gap, `${named}: ${edge} and the newest reply do not overlap or reverse order`)
    .toBeGreaterThanOrEqual(0);
  expect
    .soft(gap, `${named}: ${edge} stands ${Math.round(gap)} px from the newest reply`)
    .toBeLessThanOrEqual(BESIDE);
  const bands: readonly (readonly [string, Locator])[] =
    order === "oldest"
      ? [["the newest reply", reply], box]
      : [
          ["the box's controls footer", foot],
          ["the newest reply", reply],
        ];
  expect
    .soft(await drawnBetween(card, bands), `${named}: nothing unrelated stands beside the group`)
    .toEqual([]);
  return { boxBox, replyBox };
}

/** What the card draws between each part of `parts` and the next, other than the parts
 *  themselves and the boxes that hold them, read in one layout: whatever has a box in the band
 *  from a part's foot to the next part's top, or from its top where it holds the next part (the
 *  Replies section and its head). */
async function drawnBetween(
  card: Locator,
  parts: readonly (readonly [string, Locator])[]
): Promise<string[]> {
  const nodes = await Promise.all(parts.map(([, part]) => part.elementHandle()));
  const drawn = await card.evaluate((root, elements) => {
    const found: { at: number; what: string }[] = [];
    for (let at = 1; at < elements.length; at += 1) {
      const above = elements[at - 1];
      const below = elements[at];
      if (above === undefined || below === undefined) continue;
      const holds = above.contains(below);
      const edges = above.getBoundingClientRect();
      const top = holds ? edges.top : edges.bottom;
      const foot = below.getBoundingClientRect().top;
      const band = [...root.querySelectorAll("*")]
        .filter(
          (element) =>
            !element.contains(above) &&
            !element.contains(below) &&
            !below.contains(element) &&
            (holds || !above.contains(element))
        )
        .filter((element) => {
          const box = element.getBoundingClientRect();
          return (
            box.width > 0 &&
            box.height > 0 &&
            Math.min(box.bottom, foot) - Math.max(box.top, top) > 0.5
          );
        })
        .map(
          (element) =>
            `${element.tagName.toLowerCase()} "${(element.textContent ?? "").trim().slice(0, 30)}"`
        );
      found.push(...band.map((what) => ({ at, what })));
    }
    return found;
  }, nodes);
  return drawn.map(
    ({ at, what }) => `${what} stands between ${parts[at - 1]?.[0]} and ${parts[at]?.[0]}`
  );
}

/** Checks a reply box drawn behind its own Write a reply (`inbox/AskThreadDisclosure.tsx`, where
 *  the issue page's Conversation draws a settled question's thread collapsed): the box is that
 *  control and the composer it opens, which stands directly under it with nothing between them.
 *  Under Oldest first the Replies section's head and its replies come first, and the newest
 *  reply, whose words are `words`, is followed directly by the pair: the control's top within
 *  `BESIDE` under the reply's foot. Under Newest first the pair is followed directly by the
 *  Replies section (`inbox/AskThread.tsx`'s `AskThread`), which keeps its rule, padding and head
 *  (`threads/ThreadHead.tsx`) over the newest reply: the section's top border within `BESIDE`
 *  under the composer's foot (Verification v101's row 12). */
async function expectDisclosureBesideNewest(
  card: Locator,
  words: string,
  order: "oldest" | "newest",
  named: string
): Promise<void> {
  const disclosure = card.getByRole("button", { exact: true, name: "Write a reply" });
  await expect(disclosure, `${named}: Write a reply, open`).toHaveAttribute(
    "aria-expanded",
    "true"
  );
  // AskThreadDisclosure always links this button to its composer's stable useId.
  // Expansion has settled, so a missing aria-controls is a structural fault, not loading.
  const composerId = await disclosure.getAttribute("aria-controls");
  if (composerId === null) throw new Error(`${named}: Write a reply names no composer it opens`);
  const composer = card.locator(`[id="${composerId}"]`);
  await expect(composer, `${named}: the composer Write a reply opens`).toBeVisible();
  const send = composer.getByRole("button", { exact: true, name: "Reply" });
  await expect(send, `${named}: the disclosed composer's one Reply send`).toHaveCount(1);
  await expectStacked(
    [
      ["the reply box", writingBoxOf(composer, true)],
      ["Reply", send],
    ],
    named
  );
  const region = card.getByRole("region", { exact: true, name: "Replies" });
  const thread = region.and(card.locator("[data-ask-thread]"));
  await expect(thread, `${named}: the Replies section`).toHaveCount(1);
  const head = thread.locator("[data-thread-head]");
  await expect(head, `${named}: the Replies section's head`).toHaveCount(1);
  const reply = replyBoxOf(thread, words);
  const listed: readonly (readonly [string, Locator])[] =
    order === "oldest"
      ? [
          ["the Replies section's head", head],
          ["the newest reply", reply],
          ["Write a reply", disclosure],
          ["its composer", composer],
        ]
      : [
          ["Write a reply", disclosure],
          ["its composer", composer],
          ["the Replies section's head", head],
          ["the newest reply", reply],
        ];
  await expectStacked(listed, named);
  const disclosureBox = await boxOf(disclosure, `${named}: Write a reply`);
  const composerBox = await boxOf(composer, `${named}: the composer`);
  const replyBox = await boxOf(reply, `${named}: the newest reply`);
  expect(composerBox.y, `${named}: the composer stands under Write a reply`).toBeGreaterThanOrEqual(
    disclosureBox.y + disclosureBox.height - 1
  );
  // Nothing else stands between the listed parts: under Oldest first the older replies stand
  // between the head and the newest reply, as the thread's own, so the band read starts at the
  // newest reply; under Newest first the Replies section's top border is read between the
  // composer and the section's head.
  const bands: readonly (readonly [string, Locator])[] =
    order === "oldest"
      ? [
          ["the newest reply", reply],
          ["Write a reply", disclosure],
          ["its composer", composer],
        ]
      : [
          ["Write a reply", disclosure],
          ["its composer", composer],
          ["the Replies section", thread],
          ["the Replies section's head", head],
          ["the newest reply", reply],
        ];
  expect(
    await drawnBetween(card, bands),
    `${named}: what stands between the reply box's parts and the thread`
  ).toEqual([]);
  if (order === "oldest") {
    const gap = disclosureBox.y - (replyBox.y + replyBox.height);
    expect(
      gap,
      `${named}: the newest reply ends before the disclosure group starts`
    ).toBeGreaterThanOrEqual(0);
    expect(
      gap,
      `${named}: the reply box, Write a reply and its composer, stands ${Math.round(gap)} px from the newest reply`
    ).toBeLessThanOrEqual(BESIDE);
    return;
  }
  // The Replies section stands under the composer, its top border within `BESIDE` of it.
  await expectStacked(
    [
      ["its composer", composer],
      ["the Replies section", thread],
    ],
    named
  );
  const threadBox = await boxOf(thread, `${named}: the Replies section`);
  const gap = threadBox.y - (composerBox.y + composerBox.height);
  expect(
    gap,
    `${named}: the disclosure group ends before the Replies section starts`
  ).toBeGreaterThanOrEqual(0);
  expect(
    gap,
    `${named}: the Replies section's top border stands ${Math.round(gap)} px under the composer`
  ).toBeLessThanOrEqual(BESIDE);
}

test("row 12: the card draws the question, its options, the thread and then the box @phone", async ({
  page,
}) => {
  // Open questions on the five places, each in both orders - the one handed to bob on four,
  // and absent from her Dashboard - plus a hand-on held in each place. Each open question offers
  // options, so its card draws no Answer until the reader picks one (`readCard`). Each Inbox
  // layout also reads and replies to its own settled question, then reads that reply in Threads;
  // each issue page place reads a settled question of its own; and the approval request is read
  // everywhere.
  test.slow();
  const open = await seedOpenAsk({ replies: 3 });
  const turns = await seedTurnLines();
  const newestReply = "Reply 3: the floor was measured again this week.";
  /** The other open questions, each with the turn line it draws (Verification v94's row 12): the
   *  reader's own turn after bob handed it back, which names who handed it on and when alone,
   *  and her question handed to bob, which names him and who handed it on. */
  const otherTurns: readonly (readonly [OpenAskSeed, TurnReading])[] = [
    [turns.handedBack, { handedOnBy: "bob", label: null }],
    [turns.othersTurn, { handedOnBy: "alice", label: `${ASK_LINE_WORDS.waiting_on} bob` }],
  ];
  /** The open questions whose first option the row has picked in this tab (`readCard`). */
  const picked = new Set<string>();
  /** Reads one card whole, in both thread orders: the open question's parts, with the turn line
   *  `turn` names, or the settled question's record and its reply box. `disclosure` is a place
   *  that draws a settled question's reply box behind its own Write a reply, opened already,
   *  whose box is that control and its composer (`expectDisclosureBesideNewest`).
   *
   *  An open question is read in both orders before a pick: no Answer, one Ask back and one
   *  Decline to answer (`expectNoAnswerBeforePick`). Its first option is then picked, which sends
   *  nothing (`pickFirstOption`), and its parts are read in both orders after the pick. A pick is
   *  the ask's draft, which the tab keeps for every card of the ask, on every page and through a
   *  reload (`inbox/answer-drafts.ts`), and no press takes back the pick of a single choice. So
   *  the reading before a pick runs at the first place that reads the question (`picked`), and
   *  every later place draws the pick made there. */
  const readCard = async (
    askId: string,
    where: string,
    turn: TurnReading = OWN_TURN,
    settledHere = false,
    disclosure = false
  ): Promise<void> => {
    const card = inboxCard(page, askId);
    if (!settledHere) {
      if (!picked.has(askId)) {
        for (const order of ["oldest", "newest"] as const) {
          const named = `${where}, the open question, ${order} first`;
          await readInOrder(card, order, named);
          await expectNoAnswerBeforePick(card, named);
        }
      }
      await pickFirstOption(page, card, askId, `${where}, the open question`);
      picked.add(askId);
    }
    for (const order of ["oldest", "newest"] as const) {
      const named = `${where}, ${settledHere ? "the settled question" : "the open question"}, ${order} first`;
      await readInOrder(card, order, named);
      const first: readonly [string, Locator] = settledHere
        ? ["the record", card.getByText(ASK_RECORD_WORDS.answered_by).first()]
        : ["the question", card.getByText(QUESTION, { exact: true }).first()];
      const box: readonly [string, Locator] = [
        settledHere ? "the reply box" : "the answer box",
        writingBoxOf(card, settledHere),
      ];
      const newest: readonly [string, Locator] = [
        "the newest reply",
        card.getByText(newestReply, { exact: true }).first(),
      ];
      const options: readonly [string, Locator] = [
        "its options",
        card.locator("[data-ask-options]").first(),
      ];
      // Whose turn it is stays after the options and above the thread in both orders.
      // It never separates the composer group from the newest reply. The reader's own turn
      // with no stored hand-on draws no line.
      const line = turnLineOf(card, askId, turn);
      const turnParts: (readonly [string, Locator])[] =
        line === null ? [] : [["whose turn it is", line]];
      const thread = order === "oldest" ? [newest, box] : [box, newest];
      await expectStacked(
        settledHere ? [first, ...thread] : [first, options, ...turnParts, ...thread],
        named
      );
      // The writing field and its controls form one group beside the newest reply. The reply's
      // byline and padding belong to the reply, so measure its whole box (`replyBoxOf`).
      if (settledHere && disclosure) {
        await expectDisclosureBesideNewest(card, newestReply, order, named);
        continue;
      }
      const { boxBox, replyBox } = await expectBoxBesideNewest(
        card,
        box,
        replyBoxOf(card, newestReply),
        order,
        named
      );
      // Every send stays under its field, and in Newest first every control ends before replies.
      const controls: readonly (readonly [string, Locator])[] = settledHere
        ? [["Reply", replySendOf(card)]]
        : [
            [
              ASK_FORM_WORDS.answer,
              card.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }),
            ],
            [
              ASK_FORM_WORDS.ask_back,
              card.getByRole("button", { exact: true, name: ASK_FORM_WORDS.ask_back }),
            ],
            [
              ASK_DECLINE_WORDS.decline,
              card.getByRole("button", { exact: true, name: ASK_DECLINE_WORDS.decline }),
            ],
          ];
      for (const [what, control] of controls) {
        await expect(control, `${named}: one ${what} control`).toHaveCount(1);
        await expect(control.first(), `${named}: ${what} under the box`).toBeVisible();
        const own = await boxOf(control.first(), `${named}: ${what}`);
        expect
          .soft(own.y, `${named}: ${what} stands under the box`)
          .toBeGreaterThanOrEqual(boxBox.y + boxBox.height);
        if (order === "newest") {
          expect
            .soft(own.y + own.height, `${named}: ${what} ends before the newest reply`)
            .toBeLessThanOrEqual(replyBox.y);
        }
      }
      if (settledHere) continue;
      // Decline stands in the answer line with Ask back and Answer, as the card accepted at
      // `d49eae81` draws it (`AskBody`'s `answerControls`, `[data-ask-box-controls]`). At 390 px
      // the line may wrap, with Ask back and Answer keeping its right end (Verification v85's
      // row 23; critic v7's fault 2), so the row reads which line each stands in, not one row of
      // pixels.
      const answerLine = boxControlsOf(card);
      for (const what of [
        ASK_DECLINE_WORDS.decline,
        ASK_FORM_WORDS.ask_back,
        ASK_FORM_WORDS.answer,
      ]) {
        await expect(
          answerLine.getByRole("button", { exact: true, name: what }),
          `${named}: ${what} in the answer line`
        ).toHaveCount(1);
      }
    }
    // The turn line's words, and Hand on in the card's menu, once for the card: neither moves
    // with the thread's order.
    if (!settledHere) await expectTurnLine(page, card, askId, turn, `${where}, the open question`);
  };
  /** Reads an open question whose hand-on is out, in the place `openAt` opens it: its label reads
   *  "Handing on…" whoever's turn it is, where the turn line stands (Verification v94's row 12).
   *  The hand-on is pressed in the card, as a reader makes it, and held until the card is read;
   *  each place reads a question of its own, since a hand-on let go lands. */
  const readHandingOn = async (
    where: string,
    openAt: (seed: OpenAskSeed) => Promise<void>
  ): Promise<void> => {
    const flying = await seedHandOnInFlight(`The mirror's window, handed on in ${where}`);
    await openAt(flying);
    const held = Promise.withResolvers<void>();
    await page.route(`**/api/v1/asks/${flying.askId}/asked-of`, async (route) => {
      await held.promise;
      await route.continue().catch(() => undefined);
    });
    try {
      await handTo(inboxCard(page, flying.askId), "bob");
      await readCard(flying.askId, where, {
        handedOnBy: null,
        label: ASK_HAND_ON_WORDS.handing_on,
      });
    } finally {
      held.resolve();
    }
  };
  /** Reads the settled record, thread and box in both orders in this Inbox layout, then sends
   *  from that box. The reader's own reply keeps its thread in the Inbox, drawn read, until
   *  somebody else writes (Verification v103, row 12): register the page's Inbox-read observer
   *  before the press, await the successful write and its completed Inbox read, and a render
   *  turn, before checking that the Reply row stays or opening Threads
   *  (`inbox-answer-dismisses.e2e.ts`). Threads then draws that same reply newest, beside the
   *  box, in both orders (Verification v96, row 12). Each layout takes its own question, so the
   *  next layout does not read this layout's reply in the thread it reads. */
  const readSettledInInbox = async (where: string): Promise<void> => {
    const settled = await seedAnsweredThread();
    await openCard(page, "inbox", settled, replyRowId(settled.askId));
    await readCard(settled.askId, where, OWN_TURN, true);
    const card = inboxCard(page, settled.askId);
    await readInOrder(card, "oldest", `${where}: the reply sent from the box`);
    const sent = `The cap moved on Tuesday, so this is settled (${where}).`;
    await writingBoxOf(card, true).fill(sent);
    const answered = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/issues/${settled.issueKey}/comments`
    );
    const refreshed = inboxReadAfter(page, answered);
    await replySendOf(card).click();
    const response = await answered;
    expect(response.ok(), `${where}: the reply is accepted`).toBe(true);
    await response.finished();
    const inbox = await refreshed;
    expect(inbox.ok(), `${where}: the Inbox's post-send read succeeds`).toBe(true);
    const rows = pageIds((await inbox.json()) as MyRepliesResponse);
    await frameAndTask(page);
    expect(rows, `${where}: the completed Inbox read keeps the Reply row`).toContain(
      replyRowId(settled.askId)
    );
    const kept = inboxRow(page, replyRowId(settled.askId));
    await expect(kept, `${where}: the Reply row stays in the Inbox`).toHaveCount(1);
    // At 390 px the reading view stands over the list, which stays mounted but hidden, so the
    // row's Unread mark is read with `includeHidden`: without it a hidden row shows no mark.
    await expect(
      kept.getByRole("img", { exact: true, includeHidden: true, name: "Unread" }),
      `${where}: the Reply row is drawn read`
    ).toHaveCount(0);
    const { replies } = await getAsk(settled.askId);
    if (replies === null) {
      throw new Error(`${where}: the read of ${settled.askId} after the send carries no replies`);
    }
    const stored = replies.filter((reply) => reply.body === sent);
    expect(stored, `${where}: the sent reply is stored once`).toHaveLength(1);
    await page.goto(`/issues/${settled.issueKey}/threads/${settled.askId}?issue_page=new`);
    await page.waitForLoadState("networkidle");
    const threadCard = inboxCard(page, settled.askId);
    for (const order of ["oldest", "newest"] as const) {
      const named = `Threads after the send from ${where}, ${order} first`;
      await readInOrder(threadCard, order, named);
      const drawn = replyBoxOf(threadCard, sent);
      await expect(drawn, `${named}: the Inbox-sent reply is drawn`).toBeVisible();
      const replies = threadCard.locator("[data-reply]");
      await expect(
        order === "oldest" ? replies.last() : replies.first(),
        `${named}: the Inbox-sent reply is newest`
      ).toContainText(sent);
      await expectBoxBesideNewest(
        threadCard,
        ["the reply box", writingBoxOf(threadCard, true)],
        drawn,
        order,
        named
      );
    }
  };
  /** Reads the open question `askId` with words in its answer box, in both orders, as `readCard`
   *  reads it empty: the box and its controls beside the newest reply. Below 768 px the send
   *  hint stands on its own line under the box, and while the box holds words it hides its
   *  words and keeps that line, so the group keeps the room the empty box has. The words are
   *  taken out after, so every later place draws the box empty. */
  const readWithWords = async (askId: string, where: string): Promise<void> => {
    const card = inboxCard(page, askId);
    const box = writingBoxOf(card, false);
    await box.fill("The floor was measured again.");
    for (const order of ["oldest", "newest"] as const) {
      const named = `${where}, the open question with words in its box, ${order} first`;
      await readInOrder(card, order, named);
      await expectBoxBesideNewest(
        card,
        ["the answer box", box],
        replyBoxOf(card, newestReply),
        order,
        named
      );
    }
    await box.fill("");
  };
  // The `iphone` project reads the row at 390 px alone (the file's head): the reading view's
  // cards, and none of the readings at 1440 px.
  const desk = test.info().project.name !== "iphone";
  if (desk) {
    await at(page, 1440);
    await openInboxItem(page, open.askId);
    await readCard(open.askId, "the Inbox's reading pane at 1440 px");
    for (const [seed, turn] of otherTurns) {
      await openInboxItem(page, seed.askId);
      await readCard(seed.askId, "the Inbox's reading pane at 1440 px", turn);
    }
    await readHandingOn("the Inbox's reading pane at 1440 px", (seed) =>
      openInboxItem(page, seed.askId)
    );
    await readSettledInInbox("the Inbox's reading pane at 1440 px");
  }
  // The reading view at 390 px and the issue page's Conversation draw the same order; Threads
  // and Dashboard draw it once builds (b) and (a) make their question the card.
  await at(page, 390);
  await openInboxItem(page, open.askId);
  await readCard(open.askId, "the Inbox's reading view at 390 px");
  await readWithWords(open.askId, "the Inbox's reading view at 390 px");
  for (const [seed, turn] of otherTurns) {
    await openInboxItem(page, seed.askId);
    await readCard(seed.askId, "the Inbox's reading view at 390 px", turn);
  }
  await readHandingOn("the Inbox's reading view at 390 px", (seed) =>
    openInboxItem(page, seed.askId)
  );
  await readSettledInInbox("the Inbox's reading view at 390 px");
  // The approval request is read in the same places and orders: request, then its document in
  // the Inbox only, then the thread. The note box and its controls follow the replies in Oldest
  // first and precede them in Newest first. At 390 px they stay in the item's flow.
  const approval = await seedApprovalWithReplies(3);
  // The words `seedApprovalWithReplies` writes under the request, which are not the question
  // thread's: a reply of this seed reads "Reply 3 on the request."
  const approvalReply = "Reply 3 on the request.";
  /** Reads the approval request's card in both orders. `inInbox` is the Inbox's reading column,
   *  whose card names its question `pane-approval-question`; every other place names it by the
   *  body's own mark (`AskBody`'s `data-ask-question`, the same element). */
  const readApproval = async (where: string, inInbox = true): Promise<void> => {
    const card = inboxCard(page, approval.askId);
    for (const order of ["oldest", "newest"] as const) {
      const named = `${where}, the approval request, ${order} first`;
      await readInOrder(card, order, named);
      const request: readonly [string, Locator] = [
        "the request",
        inInbox
          ? card.getByTestId("pane-approval-question")
          : card.locator("[data-ask-question]").first(),
      ];
      const document: readonly [string, Locator] = [
        "its document",
        card.locator("[data-approval-panel]").first(),
      ];
      const box: readonly [string, Locator] = [
        "the note box",
        card.locator("[data-ask-answer]").first(),
      ];
      const newest: readonly [string, Locator] = [
        "the newest reply",
        card.getByText(approvalReply, { exact: true }).first(),
      ];
      const thread = order === "oldest" ? [newest, box] : [box, newest];
      // The request waits on the reader, so the card draws no turn line over the thread here
      // (`AskTurnLine`, as the card accepted at `d49eae81` draws it; Verification v94's row 12).
      await expectStacked(inInbox ? [request, document, ...thread] : [request, ...thread], named);
      // One box, not two: the note Approve and Request changes carry is the whole of what the
      // reader writes in, and a second, empty reply box stood beside it (the accepted root
      // R37; step 9's review, fix 6).
      await expect(card.locator("textarea"), `${named}: the card's one box`).toHaveCount(1);
      const { boxBox, replyBox } = await expectBoxBesideNewest(
        card,
        box,
        replyBoxOf(card, approvalReply),
        order,
        named
      );
      // Approve and the request for changes stand under the box, in the thread's slot with it,
      // and nowhere else: not in the pane's head.
      for (const name of ["Approve", "Request changes"]) {
        const control = card.getByRole("button", { exact: true, name }).first();
        await expect(control, `${named}: ${name} in the card`).toBeVisible();
        const own = await boxOf(control, `${named}: ${name}`);
        expect
          .soft(own.y, `${named}: ${name} stands under the box`)
          .toBeGreaterThanOrEqual(boxBox.y + boxBox.height);
        if (order === "newest") {
          expect
            .soft(own.y + own.height, `${named}: ${name} ends before the newest reply`)
            .toBeLessThanOrEqual(replyBox.y);
        }
        await expect(
          page.locator(`[data-testid="inbox-pane"] > header >> text="${name}"`),
          `${named}: ${name} stands in the pane's head`
        ).toHaveCount(0);
      }
    }
    await expectTurnLine(page, card, approval.askId, OWN_TURN, `${where}, the approval request`);
  };
  if (desk) {
    await at(page, 1440);
    await openInboxAt(page, approval.askId, page.getByTestId("pane-approval-question"));
    await readApproval("the Inbox's reading pane at 1440 px");
  }
  await at(page, 390);
  await openInboxAt(page, approval.askId, page.getByTestId("pane-approval-question"));
  await readApproval("the Inbox's reading view at 390 px");
  if (!desk) return;
  await at(page, 1440);
  /** The issue page's places at 1440 px, each opened on its own question.
   *  Dashboard lists a question only while it waits on the reader (`readersTurn` in
   *  `dashboard/useWaitingItems.ts`). A question handed to bob has no item in that list. */
  const issuePlaces: readonly {
    readonly address: (seed: OpenAskSeed) => string;
    readonly listsOthersTurn: boolean;
    /** Whether a settled question's reply box stands behind the card's own Write a reply: the
     *  Conversation draws each card's thread collapsed (`ConversationTab.tsx`,
     *  `thread="collapsed"`; `inbox/AskThreadDisclosure.tsx`). */
    readonly replyBehindDisclosure: boolean;
    readonly where: string;
  }[] = [
    {
      address: (seed) => `/issues/${seed.issueKey}/conversation`,
      listsOthersTurn: true,
      replyBehindDisclosure: true,
      where: "the issue page's Conversation at 1440 px",
    },
    {
      address: (seed) => `/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`,
      listsOthersTurn: true,
      replyBehindDisclosure: false,
      where: "Threads at 1440 px",
    },
    {
      address: (seed) => `/issues/${seed.issueKey}/dashboard?issue_page=new`,
      listsOthersTurn: false,
      replyBehindDisclosure: false,
      where: "the new page's Dashboard at 1440 px",
    },
  ];
  for (const { address, listsOthersTurn, replyBehindDisclosure, where } of issuePlaces) {
    const openAt = async (seed: OpenAskSeed): Promise<void> => {
      await page.goto(address(seed));
      await page.waitForLoadState("networkidle");
    };
    await openAt(open);
    await readCard(open.askId, where);
    for (const [seed, turn] of otherTurns) {
      await openAt(seed);
      if (seed === turns.othersTurn && !listsOthersTurn) {
        // The count stands once every read the list is made of has answered, so the list it
        // heads is the whole of what waits on the reader.
        await expect(
          page.getByTestId("dashboard-waiting-count"),
          `${where}: the list of what waits on the reader, on the issue of the question handed to bob`
        ).toBeVisible();
        await expect(
          page.getByTestId(`dashboard-item-question-${seed.askId}`),
          `${where}: the question handed to bob, listed as waiting on the reader`
        ).toHaveCount(0);
        continue;
      }
      await readCard(seed.askId, where, turn);
    }
    await readHandingOn(where, openAt);
    // The settled question, a fresh one for each place: a read marks its thread read, and
    // Dashboard lists a settled question only while a reply in it waits unread
    // (`dashboard/ThreadItem.tsx`'s `AskThreadItem`; `seedAnsweredThread`).
    const settled = await seedAnsweredThread();
    await openAt(settled);
    // Where the reply box stands behind Write a reply, the reader opens it there, as before
    // writing a reply; the card's order and the box's place are read once it is open.
    if (replyBehindDisclosure) {
      await inboxCard(page, settled.askId)
        .getByRole("button", { exact: true, name: "Write a reply" })
        .click();
    }
    await readCard(settled.askId, where, OWN_TURN, true, replyBehindDisclosure);
    if (replyBehindDisclosure) {
      // A reply sent from that box is drawn there: the newest reply, next to Write a reply and
      // its composer, in both orders. The issue page keeps its card after the reader's own write,
      // as no Inbox does.
      const card = inboxCard(page, settled.askId);
      const sent = `The cap moved on Tuesday, so this is settled (${where}).`;
      const answered = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/issues/${settled.issueKey}/comments`
      );
      await writingBoxOf(card, true).fill(sent);
      await card.getByRole("button", { exact: true, name: "Reply" }).click();
      expect((await answered).ok(), `${where}: the reply from Write a reply is accepted`).toBe(
        true
      );
      for (const order of ["oldest", "newest"] as const) {
        const named = `${where}, the reply sent from Write a reply, ${order} first`;
        await readInOrder(card, order, named);
        const drawn = replyBoxOf(card, sent);
        await expect(drawn, `${named}: the sent reply is drawn`).toBeVisible();
        const replies = card.locator("[data-reply]");
        await expect(
          order === "oldest" ? replies.last() : replies.first(),
          `${named}: the sent reply is newest`
        ).toContainText(sent);
        await expectDisclosureBesideNewest(card, sent, order, named);
      }
    }
    // The approval request, which waits on the reader, so every place lists it.
    await openAt(approval);
    await readApproval(where, false);
  }
});

/** The card's first line: the line that holds the ask's time, as the first-line rows of
 *  `ask-body-today.e2e.ts` read it. */
function firstLineOf(card: Locator): Locator {
  return card
    .locator("[data-ask-body] time")
    .first()
    .locator("xpath=ancestor::*[self::p or self::div][1]");
}

test("row 13: the card draws its kind once @phone", async ({ page }) => {
  // Three asks on six surfaces.
  test.slow();
  const question = await seedOpenAsk({ replies: 1 });
  const approval = await seedApprovalWithReplies(1);
  const decision = await seedDecisionBlock({ replies: 1 });
  const asks = [
    [question, ASK_KIND_WORDS.question, "the open question"],
    [approval, ASK_KIND_WORDS.approval, "the approval request"],
    [decision, ASK_KIND_WORDS.decision, "the decision block's ask"],
  ] as const;
  /** The kind is drawn once in the head and the first line together, in the head; the first
   *  line holds the asker and the time, above the question and at its left edge. */
  const readCard = async (card: Locator, word: string, named: string): Promise<void> => {
    const head = card.locator("[data-ask-card-head]").first();
    await expect(head, `${named}: the card's head`).toBeVisible();
    await expect(head.locator("[data-ask-kind]").first(), `${named}: the kind`).toContainText(word);
    const line = firstLineOf(card);
    await expect(line, `${named}: the first line`).toBeVisible();
    expect(
      (await line.innerText()).includes(word),
      `${named}: the first line draws the kind a second time`
    ).toBe(false);
    await expect(
      line.locator("time").first(),
      `${named}: the time in the first line`
    ).toBeVisible();
    const lineBox = await boxOf(line, `${named}: the first line`);
    const body = card.locator("[data-ask-body]").first();
    const bodyBox = await boxOf(body, `${named}: the ask body`);
    expect(
      Math.abs(lineBox.x - bodyBox.x),
      `${named}: the first line starts at the question's left edge`
    ).toBeLessThanOrEqual(2);
    const headBox = await boxOf(head, `${named}: the card's head`);
    expect(lineBox.y, `${named}: the first line stands under the head`).toBeGreaterThanOrEqual(
      headBox.y + headBox.height - 1
    );
  };
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [seed, word, what] of asks) {
      await openInboxAt(
        page,
        seed.askId,
        page.locator(`[data-ask-card="${seed.askId}"] [data-ask-card-head]`).first()
      );
      await readCard(inboxCard(page, seed.askId), word, `${what} in the Inbox at ${width} px`);
    }
  }
  // The Inbox drawer, Threads, the Conversation and Dashboard, each at 1440 px: a surface whose
  // head a later build draws fails here until it does.
  if (test.info().project.name === "iphone") return;
  await at(page, 1440);
  await page.goto(`/issues/${question.issueKey}`);
  await page.waitForLoadState("networkidle");
  await page.keyboard.press("i");
  const drawer = page.locator('[data-testid="inbox-drawer"]');
  await expect(drawer.locator("[data-inbox-row]").first()).toBeVisible();
  // The drawer draws one open row, the card, and its closed rows as short rows with their mark
  // checkboxes (the design's 9.1; row 58), so the question's own row is opened first.
  await openDrawerRow(page, question.askId);
  await readCard(
    drawer.locator(`[data-ask-card="${question.askId}"]`).first(),
    ASK_KIND_WORDS.question,
    "the open question in the Inbox drawer"
  );
  // Today's Dashboard draws the approval request as the card with its head (plan step 7: "Today's
  // Dashboard draws the same card", root R39), so Verification's row 13 reads it as every other
  // surface that draws the head: the kind once, in the head, and the first line holds the asker
  // and the time. "question" never stands beside the approval's own kind.
  await page.goto(`/issues/${approval.issueKey}/dashboard`);
  await page.waitForLoadState("networkidle");
  const waiting = page.getByTestId(`dashboard-item-approval-${approval.askId}`);
  await expect(waiting, "the approval request on today's Dashboard").toBeVisible();
  const dashboardCard = waiting.locator(`[data-ask-card="${approval.askId}"]`).first();
  await readCard(
    dashboardCard,
    ASK_KIND_WORDS.approval,
    "the approval request on today's Dashboard"
  );
  expect(
    (await firstLineOf(dashboardCard).innerText()).toLowerCase().includes(ASK_LINE_WORDS.kind),
    `today's Dashboard: "${ASK_LINE_WORDS.kind}" stands beside the approval's own kind`
  ).toBe(false);
  for (const [address, where] of [
    [`/issues/${question.issueKey}/conversation`, "the issue page's Conversation"],
    [`/issues/${question.issueKey}/threads/${question.askId}?issue_page=new`, "Threads"],
    [`/issues/${question.issueKey}/dashboard?issue_page=new`, "the new page's Dashboard"],
  ] as const) {
    await page.goto(address);
    await page.waitForLoadState("networkidle");
    await readCard(
      inboxCard(page, question.askId),
      ASK_KIND_WORDS.question,
      `the open question on ${where}`
    );
  }
});

/** Where the words of the card's body start, against the card's own content edge, and where its
 *  bullet stands: both read in the page, so the card's padding is read as it is drawn. */
async function wordsAtContentEdge(page: Page, askId: string) {
  return page.evaluate((id) => {
    const card = document.querySelector(`[data-ask-card="${id}"]`);
    const body = card?.querySelector("[data-ask-body]");
    if (card === null || body === null || body === undefined) {
      throw new Error("the card draws no ask body");
    }
    const padded = body.parentElement;
    if (padded === null) throw new Error("the ask body stands in no box of the card's");
    const style = getComputedStyle(padded);
    const contentLeft =
      padded.getBoundingClientRect().left +
      padded.clientLeft +
      Number.parseFloat(style.paddingLeft);
    // The column the body's words stand in: the box beside the bullet, which every surface
    // draws (`expectWholeColumn` in `ask-body-today.e2e.ts` reads the same one).
    const bullet = card.querySelector("[data-ask-bullet]");
    const column = bullet?.nextElementSibling ?? body;
    const bulletBox = bullet?.getBoundingClientRect();
    return {
      bullet:
        bulletBox === undefined
          ? null
          : { left: bulletBox.left, right: bulletBox.right, width: bulletBox.width },
      cardLeft: card.getBoundingClientRect().left,
      contentLeft,
      wordsLeft: column.getBoundingClientRect().left,
    };
  }, askId);
}

/** Every ghost control of the card that starts a line, by its words and by how far their left
 *  edge stands from the card's content edge: a control whose box begins within one spacing step
 *  of that edge is one that starts its line, and its own 8 px of padding stood its words inside
 *  the question's (step 9's review, fix 18). The head's controls are the head's own line, not
 *  the body's, so they are not read here. */
async function ghostControlsAtEdge(
  page: Page,
  askId: string,
  contentLeft: number
): Promise<{ off: number; words: string }[]> {
  return page.evaluate(
    ({ edge, id }) => {
      const card = document.querySelector(`[data-ask-card="${id}"]`);
      const body = card?.querySelector("[data-ask-body]") ?? null;
      if (body === null) return [];
      const range = document.createRange();
      const found: { off: number; words: string }[] = [];
      for (const control of body.querySelectorAll(".ds-control")) {
        const box = control.getBoundingClientRect();
        if (box.width <= 1 || box.height <= 1 || box.left > edge + 24) continue;
        let left = Number.POSITIVE_INFINITY;
        let words = "";
        const walker = document.createTreeWalker(control, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          if ((node.textContent ?? "").trim() === "") continue;
          range.selectNodeContents(node);
          for (const rect of range.getClientRects()) {
            if (rect.width <= 0 || rect.height <= 0 || rect.left >= left) continue;
            left = rect.left;
            words = (node.textContent ?? "").trim().slice(0, 24);
          }
        }
        if (left === Number.POSITIVE_INFINITY) continue;
        found.push({ off: Math.round(left - edge), words });
      }
      return found;
    },
    { edge: contentLeft, id: askId }
  );
}

test("row 14: the question's words start at the card's content edge @phone", async ({ page }) => {
  // Two asks at five widths, in the Inbox and on the issue page.
  test.slow();
  const question = await seedOpenAsk();
  // The approval is read on the issue page at 1440 px alone, which the `iphone` project leaves
  // out, so that project seeds none.
  const approval = test.info().project.name === "iphone" ? null : await seedApprovalWithReplies(1);
  for (const width of inboxWidths([390, SPLIT_WIDTH, 1146, 1440, 2560])) {
    await at(page, width);
    for (const [seed, what] of [[question, "the open question"]] as const) {
      const named = `${what} at ${width} px`;
      await openInboxAt(
        page,
        seed.askId,
        page.locator(`[data-ask-card="${seed.askId}"] [data-ask-body]`).first()
      );
      // The card's body is drawn (`openInboxAt` waited for it), so this reads where its words
      // stand at this width.
      const place = await wordsAtContentEdge(page, seed.askId);
      expect(
        Math.abs(place.wordsLeft - place.contentLeft),
        `${named}: the words start ${Math.round(place.wordsLeft - place.contentLeft)} px right of the card's content edge`
      ).toBeLessThanOrEqual(1);
      // A ghost control that starts a line - Reaches N, Show N earlier replies, Change answer -
      // begins its words on that same edge: its own padding hangs outside it (step 9's review,
      // fix 18; the design's Part 5, 21.2 rule 1). Whose turn it is is no control: the card
      // draws no line for the reader's own turn, and its words where the turn is another's
      // (`ask-body/AskTurnLine.tsx`).
      const inset = (await ghostControlsAtEdge(page, seed.askId, place.contentLeft)).filter(
        ({ off }) => Math.abs(off) > 1
      );
      expect(
        inset.map(({ off, words }) => `"${words}" ${off} px`),
        `${named}: ghost controls that start a line, away from the card's content edge`
      ).toEqual([]);
      if (place.bullet === null) continue;
      expect(
        place.bullet.right,
        `${named}: the bullet stands in the card's padding, left of its content edge`
      ).toBeLessThanOrEqual(place.contentLeft + 1);
      expect(
        place.bullet.left,
        `${named}: the bullet stands inside the card's own edge`
      ).toBeGreaterThanOrEqual(place.cardLeft - 1);
    }
  }
  // The same card on the issue page's Conversation, where it takes that column's whole width as
  // it does everywhere (row 10), and the approval request's card there: in the Inbox the
  // approval is still the approval pane, whose card build (c) draws.
  if (approval === null) return;
  await at(page, 1440);
  for (const [seed, what] of [
    [question, "the open question"],
    [approval, "the approval request"],
  ] as const) {
    await page.goto(`/issues/${seed.issueKey}/conversation`);
    await page.waitForLoadState("networkidle");
    await expect(inboxCard(page, seed.askId)).toBeVisible();
    const onPage = await wordsAtContentEdge(page, seed.askId);
    expect(
      Math.abs(onPage.wordsLeft - onPage.contentLeft),
      `${what} on the issue page's Conversation: the words start at the card's content edge`
    ).toBeLessThanOrEqual(1);
  }
});

test("row 15: on a phone Priority and Snooze stay in the card's head @phone", async ({ page }) => {
  const seed = await seedOpenAsk({ priority: 1 });
  for (const width of inboxWidths([390, SPLIT_WIDTH - 2])) {
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const card = inboxCard(page, seed.askId);
    const head = card.locator("[data-ask-card-head]").first();
    const named = `the card in the Inbox at ${width} px`;
    await expect(head, `${named}: the card's head`).toBeVisible();
    for (const [what, selector] of [
      ["the priority", "[data-ask-priority]"],
      ["Snooze", "[data-inbox-snooze]"],
    ] as const) {
      await expect(
        head.locator(selector).first(),
        `${named}: ${what} stands in the card's head`
      ).toBeVisible();
      expect(
        await card
          .locator(
            `:is([data-ask-body], [data-ask-card-actions]:not([data-ask-card-head])) ${selector}`
          )
          .count(),
        `${named}: ${what} stands under the question or at the card's foot`
      ).toBe(0);
    }
    // The head, with them in it, stands over the first line and the question.
    const headBox = await boxOf(head, `${named}: the card's head`);
    const lineBox = await boxOf(firstLineOf(card), `${named}: the first line`);
    expect(lineBox.y, `${named}: the head stands over the first line`).toBeGreaterThanOrEqual(
      headBox.y + headBox.height - 1
    );
    // At 390 px in the reading view the head is that one line and no more: the kind, the
    // urgency, the priority, Snooze and "⋯" stand on it, each at the phone's 36 px control
    // height, and the issue stands over the card in the strip (Verification v25).
    // Assign to me stands in the card's own "⋯" where the line has no room
    // for it, and never under the question.
    if (width === 390) {
      const onTheLine = [
        ["the kind", "[data-ask-kind]"],
        ["the urgency", "[data-ask-urgency]"],
        ["the priority", "[data-ask-priority]"],
        // Snooze is read by the box the reader sees, not by the native select laid invisibly
        // over it: under a finger that select is the 44 px target, centred on the box
        // (`styles.css`, `select.ds-control.ds-overlay`).
        ["Snooze", "span:has(> [data-inbox-snooze])"],
        ["⋯", "button[data-ask-more]"],
      ] as const;
      const kindBox = await boxOf(head.locator("[data-ask-kind]").first(), `${named}: the kind`);
      for (const [what, selector] of onTheLine) {
        const control = head.locator(selector).first();
        await expect(control, `${named}: ${what} in the card's head`).toBeVisible();
        const box = await boxOf(control, `${named}: ${what}`);
        expect(
          Math.abs(box.y - kindBox.y),
          `${named}: ${what} stands on the head's one line, beside the kind`
        ).toBeLessThanOrEqual(2);
        expect(
          Math.round(box.height),
          `${named}: ${what} is ${Math.round(box.height)} px tall, not the phone's 36 px`
        ).toBe(36);
      }
      expect(
        Math.round(headBox.height),
        `${named}: the head is ${Math.round(headBox.height)} px tall, not one 36 px line`
      ).toBe(36);
      await expect(
        head.locator("[data-issue-unit]"),
        `${named}: the issue stands in the strip, not in the head`
      ).toHaveCount(0);
      // The reader's eye reaches the item's first words at once: at 390 px the words of the
      // card's own head line start at most 56 px below the window's top, and the card's body
      // at most 92 px below it (the accepted root R42; Verification v65). The
      // strip over the card is 44 px and its controls fill it; the head's own controls carry
      // press squares that start at the strip's foot rather than being centred on them
      // (`styles.css`), so the head's line stands under the strip with no two squares
      // overlapping and its words still reach 56 px. Both numbers stand in the failure, so a
      // run says where the head went.
      const top = await headWordsAndBodyTop(page, seed.askId);
      expect(top, `${named}: the item's words and its body`).not.toBeNull();
      const reading = `the item's first words start ${Math.round(top?.words ?? Number.NaN)} px below the window's top, and the card's body ${Math.round(top?.body ?? Number.NaN)} px below it`;
      expect(Math.round(top?.words ?? Number.NaN), `${named}: ${reading}`).toBeLessThanOrEqual(56);
      expect(Math.round(top?.body ?? Number.NaN), `${named}: ${reading}`).toBeLessThanOrEqual(
        PHONE_HEAD
      );
    }
  }
  // The drawer's card at 390 px draws the same head.
  await at(page, 390);
  await page.goto(`/issues/${seed.issueKey}`);
  await page.waitForLoadState("networkidle");
  await page.keyboard.press("i");
  // The drawer's open row is its card; its closed rows are short rows (the design's 9.1; row
  // 58).
  await openDrawerRow(page, seed.askId);
  const drawerCard = page
    .locator(`[data-testid="inbox-drawer"] [data-ask-card="${seed.askId}"]`)
    .first();
  const drawerHead = drawerCard.locator("[data-ask-card-head]").first();
  await expect(drawerHead, "the drawer's card at 390 px: its head").toBeVisible();
  await expect(
    drawerHead.locator("[data-ask-priority]").first(),
    "the drawer's card at 390 px: the priority in its head"
  ).toBeVisible();
  await expect(
    drawerHead.locator("[data-inbox-snooze]").first(),
    "the drawer's card at 390 px: Snooze in its head"
  ).toBeVisible();
});

/** An issue title of 160 characters, of whole words, as row 16 reads one. */
const TITLE_160 = `${"The mirror's nightly window over the ledger's eastern cap ".repeat(3).slice(0, 159)}X`;

/** How a head or a phone's strip draws an issue: the title's box, whether it is cut, its
 *  tooltip, and the key beside it with whether that key is cut. `unit` is the issue as one
 *  unit - the card head's `[data-issue-unit]`, or the link the reading view's strip carries -
 *  whose last element is the title itself and whose element before it is the key. A key is cut
 *  where its own box clips its words, or where its box stands past the link's right edge, above
 *  its top or below its foot: the strip's link is a wrapping line that clips each line it wraps
 *  onto past its own box (`strip-text.tsx`'s `stripTextLine`), so a key moved there is in the
 *  page and drawn nowhere. */
async function titleOf(unit: Locator) {
  return unit.evaluate((element) => {
    const link = element.querySelector("a") ?? element;
    const title = link.lastElementChild ?? link;
    const box = title.getBoundingClientRect();
    const line = Number.parseFloat(getComputedStyle(title).lineHeight);
    const keyNode = link.children.length < 2 ? null : link.children[link.children.length - 2];
    return {
      cut: title.scrollHeight > title.clientHeight + 1 || title.scrollWidth > title.clientWidth + 1,
      head:
        element.closest("[data-ask-card-head], [data-inbox-reading-bar]")?.getBoundingClientRect()
          .width ?? 0,
      height: box.height,
      key:
        keyNode === null
          ? null
          : {
              cut:
                keyNode.scrollWidth > keyNode.clientWidth + 1 ||
                keyNode.getBoundingClientRect().right > link.getBoundingClientRect().right + 1 ||
                keyNode.getBoundingClientRect().top < link.getBoundingClientRect().top - 1 ||
                keyNode.getBoundingClientRect().bottom > link.getBoundingClientRect().bottom + 1,
              text: (keyNode.textContent ?? "").trim(),
            },
      line: Number.isNaN(line) ? 24 : line,
      tooltip: link.getAttribute("title") ?? title.getAttribute("title") ?? "",
      width: box.width,
    };
  });
}

test("row 16: the issue's title in the card's head never wraps into a column @phone", async ({
  page,
}) => {
  // Three questions at five widths, in the pane, the reading view and the drawer.
  test.slow();
  // Each question has words of its own, so the Inbox lists three rows the reader tells apart.
  const short = await seedOpenAsk({
    question: "Does the ledger's cap move this week?",
    title: "The ledger's cap",
  });
  const long = await seedOpenAsk({
    question: "Which window does the mirror copy in?",
    title: TITLE_160,
  });
  const longest = await seedOpenAsk({
    question: "Who holds the eastern region's replay?",
    title: LONG_TITLE,
  });
  for (const width of inboxWidths([390, SPLIT_WIDTH, 1146, 1440, 2560])) {
    await at(page, width);
    for (const [seed, title, what] of [
      [short, "The ledger's cap", "the short title"],
      [long, TITLE_160, "the title of 160 characters"],
      [longest, LONG_TITLE, "the title of 1,000 characters"],
    ] as const) {
      const named = `${what} at ${width} px`;
      await openInboxAt(
        page,
        seed.askId,
        page.locator(`[data-ask-card="${seed.askId}"] [data-ask-card-head]`).first()
      );
      // The issue stands in the card's head, and at 390 px in the reading view's strip over the
      // card, which carries it in the title's place (Verification v25). Either way it is one
      // line, cut after a whole word, with the whole key and title as its tooltip.
      const inStrip = width < 768;
      const unit = inStrip
        ? page.locator("[data-inbox-reading-title]").first()
        : inboxCard(page, seed.askId).locator("[data-ask-card-head] [data-issue-unit]").first();
      const drawn = await titleOf(unit);
      expect(
        drawn.height,
        `${named}: the title's box is ${Math.round(drawn.height)} px tall, more than its one line of ${Math.round(drawn.line)} px`
      ).toBeLessThanOrEqual(drawn.line + 2);
      // The key is drawn whole at every width, and only the title is cut (c-fixes row 16).
      expect(drawn.key?.text, `${named}: the key, drawn whole`).toBe(seed.issueKey);
      expect(drawn.key?.cut, `${named}: the key is cut`).toBe(false);
      expect(drawn.tooltip, `${named}: the whole key and title as the link's tooltip`).toContain(
        title
      );
      expect(drawn.tooltip, `${named}: the key in the link's tooltip`).toContain(seed.issueKey);
      if (what === "the short title") continue;
      // A title too long for its line is cut; in the card's head the line it is cut to is never
      // narrower than half the head, where the strip shares its line with four controls. At
      // 2560 px that line holds the whole 160-character title, so only the 1,000-character one
      // is too long for it there.
      if (width < 2560 || what === "the title of 1,000 characters") {
        expect(drawn.cut, `${named}: a title too long for its line is cut with "…"`).toBe(true);
      }
      if (inStrip) continue;
      expect(
        drawn.width,
        `${named}: the title's box is ${Math.round(drawn.width)} px wide, under half the head's ${Math.round(drawn.head)} px`
      ).toBeGreaterThanOrEqual(drawn.head / 2 - 1);
    }
  }
});

// Row 19 of Verification v29, "a thread's card and a message's card draw their kind, and their
// head does not repeat the first message": PreviewSmoke read both cards with no kind at all and
// a bold head over the thread holding the first message word for word. The design's Part
// 2, 10.3, gives the two cards one frame: its head holds the kind, the issue line or the
// session, and the controls (row 1), and the thread under it holds every message (row 2).

/** The kind each thread card draws ("Comment", "Agent message"): the Inbox's own words for a
 *  row's type (`inbox/grouping.ts`'s `TYPE_LABELS`). */
const THREAD_KINDS = { agent: TYPE_LABELS.agent, reply: TYPE_LABELS.comment };

// SLOW(>=2s): two threads seeded, then each opened in the Inbox and its reading view at two widths.
test("row 19: a thread's card and a message's card draw their kind once @phone", async ({
  page,
}) => {
  // Two threads, each in the pane and in the reading view.
  test.slow();
  const seed = await seedThreadRows();
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [thread, kind, what] of [
      [seed.reply, THREAD_KINDS.reply, "the reply thread"],
      [seed.agent, THREAD_KINDS.agent, "the agent message thread"],
    ] as const) {
      const named = `${what} in the Inbox at ${width} px`;
      await openInboxAt(
        page,
        thread.rowId,
        inboxPane(page).locator("[data-inbox-pane-body]").first()
      );
      // The kind stands where the reader sees it with no menu opened: in the card's head, and
      // below the split width in the strip over it, where the card's kind stands (row 15).
      const surface = width < SPLIT_WIDTH ? readingView(page) : inboxPane(page);
      const kinds = surface.locator("[data-inbox-kind]").filter({ visible: true });
      await expect(kinds, `${named}: the kind, drawn once`).toHaveCount(1);
      await expect(kinds.first(), `${named}: "${kind}"`).toContainText(kind);
      // No line over the thread repeats its first message: the bold head that held it is the
      // fault PreviewSmoke read, and the thread itself draws that message once.
      expect(
        (await inboxPane(page).innerText()).split(thread.first).length - 1,
        `${named}: the first message stands once in the card`
      ).toBe(1);
    }
  }
});

// Row 20 of Verification v29, "an answered question's record keeps each option's description
// whole": the record keeps the option descriptions, as R4 drops
// no field Parts 1 and 2 hold. The record draws each option with its whole description, and
// marks the one the reader picked with "✓".
test("row 20: an answered question's record keeps each option's description whole @phone", async ({
  page,
}) => {
  // One record on three surfaces, at two widths.
  test.slow();
  const seed = await seedAnsweredOptions();
  /** Each option of the record `where`: its whole description, and the "✓" on the picked one
   *  alone. */
  const readRecord = async (record: Locator, named: string): Promise<void> => {
    await expect(record, `${named}: the record`).toBeVisible();
    for (const option of DESCRIBED_OPTIONS) {
      const line = record.locator("li").filter({ hasText: option.label }).first();
      await expect(line, `${named}: "${option.label}" with its whole description`).toContainText(
        option.description
      );
      const picked = option.label === seed.picked;
      expect(
        (await line.innerText()).includes("✓"),
        `${named}: "${option.label}" ${picked ? "is the picked option and carries no ✓" : "carries a ✓ and was not picked"}`
      ).toBe(picked);
    }
  };
  for (const width of outerWidths()) {
    await at(page, width);
    // The row the Inbox lists the answered question as: its own while the Inbox keeps the ask,
    // else the reader's Reply row, whose body is the ask's own card (`inbox/ThreadBody.tsx`).
    await openInboxAt(
      page,
      seed.rowId,
      page.locator(`[data-ask-card="${seed.askId}"] [data-ask-body]`).first()
    );
    await readRecord(inboxCard(page, seed.askId), `the Inbox's reading pane at ${width} px`);
    // Today's issue page draws the record in the ask's card; the new page's Conversation draws
    // it in the ask's own row of the outline.
    await page.goto(`/issues/${seed.issueKey}/conversation`);
    await page.waitForLoadState("networkidle");
    await readRecord(inboxCard(page, seed.askId), `today's issue page at ${width} px`);
    await page.goto(`/issues/${seed.issueKey}/conversation?issue_page=new`);
    await page.waitForLoadState("networkidle");
    await readRecord(
      page.locator(`[data-node-id="${seed.askId}"]`).first(),
      `the new page's Conversation at ${width} px`
    );
  }
});

/** Whether anything the card draws is cut: a `line-clamp-*` class, or a box that hides what
 *  does not fit in it. A box whose overflow is visible hides nothing, so only a box that clips
 *  is a fault, and each one names its classes so the cut can be found (`inbox-threads.e2e.ts`
 *  reads a reply the same way). A box drawn one pixel tall is a label for assistive tech alone
 *  (`sr-only`): no reader sees its words, so it cuts none. */
async function cutParts(card: Locator): Promise<string[]> {
  return card.evaluate((node) => {
    const faults: string[] = [];
    for (const element of [node, ...node.querySelectorAll("*")]) {
      if (!(element instanceof HTMLElement)) continue;
      if (element.clientHeight <= 1) continue;
      if (/\bline-clamp-/.test(element.className)) faults.push(`clamped: ${element.tagName}`);
      const clips = getComputedStyle(element).overflowY !== "visible";
      if (clips && element.scrollHeight > element.clientHeight + 1) {
        faults.push(
          `cut: ${element.tagName}.${element.className} ${element.scrollHeight} > ${element.clientHeight}`
        );
      }
    }
    return faults;
  });
}

// Verification v29 row 17 (c-fixes row 17): on the new page both controls wrote nothing - they
// set the page writer's answer and no control of the page sent it. Verification v38 adds the
// pick made on the Conversation row itself, which N's tester's round 6 found was sent by no
// control either.
test("row 17: Answer and Change answer on the new page send the answer @phone", async ({
  page,
}) => {
  // Two views and two picks on the row at each width, each answering a question of its own: a
  // question closes once it is answered, so no later pass can answer the same one again.
  test.slow();
  const views = ["conversation", "decisions"] as const;
  // How the reader picks an option on the open question's Conversation row itself: a press on
  // the option, and the key its number names, which is `1` for the first option
  // (`issue-page/useTreeKeymap.ts`'s `tree-option`).
  const picks = [
    { by: "a press", option: OPTIONS[1] },
    { by: "the key 1", option: OPTIONS[0] },
  ] as const;
  const sizes = outerWidths();
  const seed = await seedAnswerActs(sizes.length * (views.length + picks.length));
  let pass = 0;
  for (const width of sizes) {
    await at(page, width);
    for (const view of views) {
      const openAskId = seed.openAskIds[pass] ?? "";
      const answeredAskId = seed.answeredAskIds[pass] ?? "";
      pass += 1;
      const named = (what: string) => `${view} at ${width} px: ${what}`;
      await page.goto(`/issues/${seed.issueKey}/${view}?issue_page=new`);
      await expect(nodeRows(page).first(), named("the view's rows")).toBeVisible();
      await page.waitForLoadState("networkidle");

      // Answer opens the card's answer: in Conversation the row's own control opens it, and in
      // the Decisions view the row is the card already.
      const openRow = nodeRow(page, openAskId).first();
      await expect(openRow, named("the open question's row")).toBeVisible();
      if (view === "conversation") {
        await focusRow(page, openAskId);
        await rowAct(openRow, "answer").click();
      }
      const openCard = openRow.locator(`[data-ask-card="${openAskId}"]`).first();
      await expect(openCard, named("the card's answer, open")).toBeVisible();
      await openCard.getByText(OPTIONS[1], { exact: true }).first().click();
      await openCard.locator("textarea[data-ask-answer]").first().fill(ANSWER_NOTE);
      await openCard.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }).click();
      // The answer's one write sets its words and its option together, so the read that holds
      // the words holds the option picked too.
      let selected: readonly string[] = [];
      await expect
        .poll(
          async () => {
            const answer = (await getAsk(openAskId)).ask.answer;
            selected = answer?.selected ?? [];
            return answer?.text ?? null;
          },
          { message: named("the server holds the answer as written") }
        )
        .toBe(ANSWER_NOTE);
      expect(selected, named("the server holds the option picked")).toEqual([OPTIONS[1]]);
      await expect(openRow, named("the row draws the answer")).toContainText(ANSWER_NOTE);

      // Change answer opens the settled answer for change, and its save writes it.
      const answeredRow = nodeRow(page, answeredAskId).first();
      await expect(answeredRow, named("the answered question's row")).toBeVisible();
      if (view === "conversation") {
        await focusRow(page, answeredAskId);
        await rowAct(answeredRow, "change-answer").click();
      } else {
        await answeredRow
          .getByRole("button", { exact: true, name: ASK_RECORD_WORDS.change_answer })
          .click();
      }
      const answeredCard = answeredRow.locator(`[data-ask-card="${answeredAskId}"]`).first();
      const save = answeredCard.getByRole("button", {
        exact: true,
        name: ASK_FORM_WORDS.save_answer,
      });
      await expect(save, named("the settled answer, open for change")).toBeVisible();
      await expect(
        answeredCard.locator("textarea[data-ask-answer]").first(),
        named("the settled note, in the box")
      ).toHaveValue(SETTLED_NOTE);
      await answeredCard.getByText(OPTIONS[1], { exact: true }).first().click();
      await save.click();
      await expect
        .poll(async () => (await getAsk(answeredAskId)).ask.answer?.selected ?? [], {
          message: named("the server holds the other option"),
        })
        .toEqual([OPTIONS[1]]);
      await expect(answeredRow, named("the row draws the changed answer")).toContainText(
        OPTIONS[1]
      );
    }

    // The option picked on the open question's Conversation row itself, before Answer opens the
    // card: the pick the row made is the one the card sends. The row draws each option as a
    // control (`NodeRow.tsx`'s `NodeOptions`) and holds the pick in the page's writer, which
    // Answer carries into the card (`outline-writer.tsx`, `AskRowCard.tsx`).
    for (const { by, option } of picks) {
      const askId = seed.openAskIds[pass] ?? "";
      pass += 1;
      const named = (what: string) => `the row's pick by ${by} at ${width} px: ${what}`;
      await page.goto(`/issues/${seed.issueKey}/conversation?issue_page=new`);
      await expect(nodeRows(page).first(), named("the view's rows")).toBeVisible();
      await page.waitForLoadState("networkidle");
      const row = nodeRow(page, askId).first();
      await expect(row, named("the open question's row")).toBeVisible();
      await focusRow(page, askId);
      const picked = row.locator(`[data-pick-option="${option}"]`).first();
      if (by === "a press") {
        await picked.click();
      } else {
        await page.keyboard.press("1");
      }
      await expect(picked, named("the option, picked on the row")).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      await rowAct(row, "answer").click();
      const card = row.locator(`[data-ask-card="${askId}"]`).first();
      await expect(card, named("the card's answer, open")).toBeVisible();
      await card.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }).click();
      await expect
        .poll(async () => (await getAsk(askId)).ask.answer?.selected ?? [], {
          message: named("the server holds the option picked on the row"),
        })
        .toEqual([option]);
      // The issue's priority leaves the digits to the question the reader stands on
      // (`issue-page/useHeaderKeys.ts`), so the key that picked an option wrote no priority.
      expect(
        (await getIssue(seed.issueKey)).priority,
        named("the issue's priority, as the seed set it")
      ).toBe(1);
    }
  }
});

// Verification v29 row 21 (the owner's finding of 2026-11-30 22:49Z): "The decisions are all cut
// off ... I would expect the decisions to be shown the same way that they are, like the same
// card that you would see in your inbox."
test("row 21: the Decisions view draws each question as the card, whole @phone", async ({
  page,
}) => {
  // Three cards at two widths, each read whole.
  test.slow();
  const seed = await seedDecisionsCards();
  const paragraphs = LONG_QUESTION.split("\n\n");
  for (const width of outerWidths()) {
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/decisions?issue_page=new`);
    await expect(nodeRows(page).first()).toBeVisible();
    await page.waitForLoadState("networkidle");
    const named = (what: string) => `the Decisions view at ${width} px: ${what}`;
    for (const [what, askId] of [
      ["the open question", seed.openAskId],
      ["the answered question", seed.answeredAskId],
      ["the long question", seed.longAskId],
    ] as const) {
      const row = nodeRow(page, askId).first();
      const card = row.locator(`[data-ask-card="${askId}"]`).first();
      await expect(card, named(`${what} is drawn as the card`)).toBeVisible();
      // The head the Inbox's reading pane draws, without the issue line: the page is that issue
      // (the design's 9.1).
      const head = card.locator("[data-ask-card-head]").first();
      await expect(head.locator("[data-ask-kind]").first(), named(`${what}: its kind`)).toHaveText(
        /Question/
      );
      // The urgency while the question is open, the state once it is answered, and Snooze only
      // while it is open: a settled ask is neither urgent nor deferrable (CR-1 and CR-5,
      // row 22). Snooze stands in an open card's head wherever it stands (the design's 9.2
      // row 1): the new page's host hands it the same write the Inbox's Snooze makes
      // (`AskRowCard.tsx`).
      if (askId === seed.answeredAskId) {
        await expect(
          head.locator("[data-ask-state]").first(),
          named(`${what}: its state`)
        ).toHaveText(ASK_CARD_WORDS.answered);
        await expect(
          head.locator("[data-ask-urgency]"),
          named(`${what}: no urgency once it is answered`)
        ).toHaveCount(0);
        await expect(
          head.locator("[data-inbox-snooze]"),
          named(`${what}: no Snooze once it is answered`)
        ).toHaveCount(0);
      } else {
        await expect(
          head.locator("[data-ask-urgency]").first(),
          named(`${what}: its urgency`)
        ).toBeVisible();
        await expect(
          head.locator("[data-inbox-snooze]").first(),
          named(`${what}: Snooze`)
        ).toBeVisible();
      }
      // The issue's priority in the head needs the priority an Inbox row carries, which an
      // ask's own read does not hold; the head draws it where its host knows it.
      await expect(card.locator("[data-issue-unit]"), named(`${what}: no issue line`)).toHaveCount(
        0
      );
      // Nothing of the card is cut: no line clamp, and no box whose text runs past it.
      expect(await cutParts(card), named(`${what}: what is cut`)).toEqual([]);
      // The row draws the card and no cut row of its own.
      await expect(
        row.locator("[data-node-words]"),
        named(`${what}: no row of words beside the card`)
      ).toHaveCount(0);
    }
    // The open question: its options, its three replies and the box that answers it.
    const open = nodeRow(page, seed.openAskId).locator(`[data-ask-card="${seed.openAskId}"]`);
    await expect(
      open.locator("[data-ask-options]").first(),
      named("the open question's options")
    ).toBeVisible();
    await expect(
      open.locator("[data-thread-head]").first(),
      named('the open question\'s "3 replies"')
    ).toContainText("3 replies");
    await expect(
      open.locator("textarea[data-ask-answer]").first(),
      named("the open question's box")
    ).toBeVisible();
    // Answer stands once an option is picked: until then the card's split action asks back
    // (`expectNoAnswerBeforePick`). So the first option is picked, which sends nothing
    // (`pickFirstOption`). A pick is the ask's draft, which the tab keeps for every card of the
    // ask (`inbox/answer-drafts.ts`), so at the next width the view draws it picked already, and
    // a press on a radio already picked keeps it picked.
    await pickFirstOption(page, open, seed.openAskId, named("the open question"));
    await expect(
      open.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }),
      named("the open question's Answer")
    ).toBeVisible();
    // The answered question: its record, with the option it picked marked, and Change answer.
    const answered = nodeRow(page, seed.answeredAskId).locator(
      `[data-ask-card="${seed.answeredAskId}"]`
    );
    await expect(
      answered.locator('[data-selected="true"]', { hasText: OPTIONS[0] }).first(),
      named("the answered question's picked option")
    ).toContainText("✓");
    await expect(
      answered.getByRole("button", { exact: true, name: ASK_RECORD_WORDS.change_answer }),
      named("the answered question's Change answer")
    ).toBeVisible();
    // The long question, whole: its first paragraph and its last are both drawn.
    const long = nodeRow(page, seed.longAskId).locator(`[data-ask-card="${seed.longAskId}"]`);
    for (const paragraph of [paragraphs[0] ?? "", paragraphs.at(-1) ?? ""]) {
      await expect(long, named("the long question, whole")).toContainText(paragraph);
    }
    // Every card of the view is one width. The row's rail stands under the card rather than
    // beside it, so no card is only as wide as that row's own rail left it: one card stood
    // about 20 px narrower than its neighbours, and its edge and its "⋯" stepped in
    // (`decisions-2947-1440x900-whole-7.png`; the triage's item 21; the design's Part 5, 21.2
    // rules 1 and 2).
    const cardWidths = await page
      .locator("[data-node-row] [data-ask-card]")
      .evaluateAll((cards) => cards.map((card) => Math.round(card.getBoundingClientRect().width)));
    expect(
      [...new Set(cardWidths)],
      named(`the width of each card the view draws, ${cardWidths.join(", ")}`)
    ).toHaveLength(1);
    // The row's own acts under each card, once its row holds the focus. The open question's card
    // answers it and holds no Reply of its own, so the row draws its Reply under the card and
    // nothing else: Answer, Change answer and the copy handles are the card's. The answered
    // question's card holds its own Reply (`inbox/AskThread.tsx`'s `AskReplyComposer`), so the
    // row draws no act under it and the reader meets one Reply, the card's. The row's Reply and
    // the card's carry the one name, "Reply", so one count of the name reads both.
    const openRow = await focusRow(page, seed.openAskId);
    await expect(
      rowAct(openRow, "reply"),
      named("the open question's row: its Reply under the card")
    ).toHaveCount(1);
    await expect(
      openRow.locator("[data-row-act]"),
      named("the open question's row: Reply, and no other act")
    ).toHaveCount(1);
    await expect(
      openRow.locator("[data-row-copy]"),
      named("the open question's row: no Copy reference")
    ).toHaveCount(0);
    await expect(
      open.getByRole("button", { exact: true, name: "Reply" }),
      named("the open question's card: no Reply of its own")
    ).toHaveCount(0);
    const answeredRow = await focusRow(page, seed.answeredAskId);
    await expect(
      answered.getByRole("button", { exact: true, name: "Reply" }),
      named("the answered question's card: its own Reply")
    ).toHaveCount(1);
    await expect(
      answeredRow.getByRole("button", { exact: true, name: "Reply" }),
      named("the answered question's row: one Reply in all, the card's")
    ).toHaveCount(1);
    await expect(
      answeredRow.locator("[data-row-act]"),
      named("the answered question's row: no act under the card")
    ).toHaveCount(0);
    await expect(
      answeredRow.locator("[data-row-copy]"),
      named("the answered question's row: no Copy reference")
    ).toHaveCount(0);
  }
});

// ---------------------------------------------------------------------------
// Rows 22 and 23 (the c-fixes of Verification v30): the accepted card requirements
// CR-1 to CR-10 and critic v7's fault 2.
// ---------------------------------------------------------------------------

/** How a part of the card is drawn, as the browser computes it: what these rows hold one
 *  part's words to another's (CR-2, CR-6, CR-10). */
interface DrawnType {
  readonly colour: string;
  readonly size: string;
  readonly weight: string;
}

async function typeOf(part: Locator, named: string): Promise<DrawnType> {
  await expect(part, named).toBeVisible();
  return part.evaluate((element) => {
    const style = getComputedStyle(element);
    return { colour: style.color, size: style.fontSize, weight: style.fontWeight };
  });
}

/** The element that draws `words` inside `root`: the deepest one that holds them, which is
 *  where their size, weight and colour are set. */
function drawnWords(root: Locator, words: string): Locator {
  return root.getByText(words, { exact: true }).last();
}

/** Every fill or rule drawn between `root` and the element that holds `words`, `root`'s own
 *  frame left out: the panel a settled record drew around its question (CR-2). */
async function panelsAround(root: Locator, words: string): Promise<string[]> {
  return root.evaluate((element, wanted) => {
    const holder = [element, ...element.querySelectorAll("*")]
      .filter((each) => (each.textContent ?? "").includes(wanted))
      .at(-1);
    if (holder === undefined) return [`no element holds "${wanted}"`];
    const found: string[] = [];
    for (
      let node: Element | null = holder;
      node !== null && node !== element;
      node = node.parentElement
    ) {
      const style = getComputedStyle(node);
      const tag = node.tagName.toLowerCase();
      if (style.backgroundColor !== "rgba(0, 0, 0, 0)" && style.backgroundColor !== "transparent") {
        found.push(`${tag} is filled ${style.backgroundColor}`);
      }
      if (
        Number.parseFloat(style.borderTopWidth) > 0 ||
        Number.parseFloat(style.borderLeftWidth) > 0
      ) {
        found.push(`${tag} draws a rule`);
      }
    }
    return found;
  }, words);
}

/** One settled card row 22 reads: the word its head says, and the reason its record draws under
 *  the sentence that names who settled it, where it has one. */
interface SettledCard {
  readonly named: string;
  readonly reason?: string;
  readonly rowId: string;
  readonly seed: OpenAskSeed;
  readonly word: string;
}

test("row 22: a settled ask names its state once and draws one body @phone", async ({ page }) => {
  // Eight asks seeded, and each opened at each width and let go quiet before it is read.
  test.slow();
  test.setTimeout(300_000);
  const seeds = await seedSettledCards();
  const settled: readonly SettledCard[] = [
    {
      named: "the answered question",
      rowId: replyRowId(seeds.answered.askId),
      seed: seeds.answered,
      word: ASK_CARD_WORDS.answered,
    },
    {
      named: "the declined question",
      reason: SETTLED_WORDS.declined,
      rowId: replyRowId(seeds.declined.askId),
      seed: seeds.declined,
      word: ASK_SHARED_WORDS.resolution.declined,
    },
    {
      named: "the retracted question",
      reason: SETTLED_WORDS.retracted,
      rowId: replyRowId(seeds.retracted.askId),
      seed: seeds.retracted,
      word: ASK_SHARED_WORDS.resolution.retracted,
    },
    {
      named: "the resolved question",
      reason: SETTLED_WORDS.resolved,
      rowId: replyRowId(seeds.resolved.askId),
      seed: seeds.resolved,
      word: ASK_SHARED_WORDS.resolution.resolved,
    },
    {
      named: "the withdrawn question",
      rowId: replyRowId(seeds.withdrawn.askId),
      seed: seeds.withdrawn,
      word: ASK_SHARED_WORDS.resolution.withdrawn,
    },
    {
      named: "the resolved decision",
      reason: SETTLED_WORDS.resolved,
      rowId: replyRowId(seeds.decision.askId),
      seed: seeds.decision,
      word: ASK_SHARED_WORDS.resolution.resolved,
    },
  ];
  for (const [index, width] of outerWidths().entries()) {
    await at(page, width);
    const where = `at ${width} px`;
    // Urgency and Snooze stand while the ask is open, and go as it closes under the reader:
    // the card the question settles in is the one place both can be read in each state (CR-5).
    // Each width retracts a question of its own, since a retraction stands.
    const closing = seeds.closing[index] ?? seeds.closing[0];
    if (closing !== undefined) {
      const closingCard = await openCard(page, "inbox", closing, closing.askId);
      await expect(
        closingCard.locator("[data-ask-urgency]").first(),
        `the question that closes ${where}: its urgency while it is open`
      ).toBeVisible();
      await expect(
        closingCard.locator("[data-inbox-snooze]").first(),
        `the question that closes ${where}: Snooze while it is open`
      ).toBeVisible();
      // The reader is writing an answer as the question closes, so the column keeps the card
      // where they are (`inbox-reading-pane.e2e.ts`): the head is read in both states on the
      // one card.
      await closingCard.locator("[data-ask-answer]").first().fill("Only on a cold start.");
      await retractAsk(closing.askId);
      await expect(
        closingCard.locator("[data-ask-card-head] [data-ask-state]").first(),
        `the question that closes ${where}: its head names the state`
      ).toHaveText(ASK_SHARED_WORDS.resolution.retracted, { timeout: LIVE_WAIT });
      await expect(
        closingCard.locator("[data-ask-urgency]"),
        `the question that closes ${where}: no urgency once it closed`
      ).toHaveCount(0);
      await expect(
        closingCard.locator("[data-inbox-snooze]"),
        `the question that closes ${where}: no Snooze once it closed`
      ).toHaveCount(0);
    }
    // The open question the settled ones are read against: its question's own type, and the
    // quiet controls this row holds to the ink (CR-6).
    const open = await openCard(page, "inbox", seeds.open, seeds.open.askId);
    const openType = await typeOf(
      drawnWords(open, QUESTION),
      `the open question ${where}: its words`
    );
    await expect(
      open.locator("[data-ask-urgency]").first(),
      `the open question ${where}: its urgency stands while it is open`
    ).toBeVisible();
    await expect(
      open.locator("[data-inbox-snooze]").first(),
      `the open question ${where}: Snooze stands while it is open`
    ).toBeVisible();
    for (const [what, control] of [
      [
        ASK_DECLINE_WORDS.decline,
        open.getByRole("button", { exact: true, name: ASK_DECLINE_WORDS.decline }).first(),
      ],
      ["Referenced by (1)", open.getByRole("button", { name: /^Referenced by \(1\)$/ }).first()],
      ["the fold over the earlier replies", foldOf(open)],
    ] as const) {
      const drawn = await typeOf(control, `the open question ${where}: ${what}`);
      expect(drawn.colour, `the open question ${where}: ${what} draws in the ink`).toBe(
        openType.colour
      );
    }
    for (const card of settled) {
      const named = `${card.named} ${where}`;
      const settledCard = await openCard(page, "inbox", card.seed, card.rowId);
      // The state once, in the head, and no pill or badge anywhere else in the card (CR-1,
      // CR-3). The sentence that says how it closed holds the word inside a longer line, so
      // the head's own word is the only element the state stands alone in.
      await expect(
        settledCard.locator("[data-ask-card-head] [data-ask-state]").first(),
        `${named}: the head names its state`
      ).toHaveText(card.word);
      await expect(
        settledCard.getByTestId("ask-resolution-badge"),
        `${named}: no state badge in the body`
      ).toHaveCount(0);
      await expect(
        settledCard.getByText(card.word, { exact: true }),
        `${named}: the state stands once`
      ).toHaveCount(1);
      // Neither urgency nor Snooze on a settled ask (CR-5).
      await expect(settledCard.locator("[data-ask-urgency]"), `${named}: no urgency`).toHaveCount(
        0
      );
      await expect(settledCard.locator("[data-inbox-snooze]"), `${named}: no Snooze`).toHaveCount(
        0
      );
      // One body: no panel or fill around the question, and the question drawn as an open
      // one's (CR-2). A decision block's ask keeps its question in its block, so only the
      // questions the card draws itself are read.
      if (card.seed !== seeds.decision) {
        expect(
          await panelsAround(settledCard, QUESTION),
          `${named}: no panel around its question`
        ).toEqual([]);
        expect(
          await typeOf(drawnWords(settledCard, QUESTION), `${named}: its question`),
          `${named}: its question is drawn as an open one's`
        ).toEqual(openType);
      }
      // The reason as text of the body's size, on its own line under the sentence, with no
      // dash before it (CR-7).
      if (card.reason !== undefined) {
        const reason = settledCard.locator("[data-ask-reason]").first();
        await expect(reason, `${named}: its reason`).toContainText(card.reason);
        const drawn = await typeOf(reason, `${named}: its reason`);
        expect(drawn.size, `${named}: the reason is the body's size`).toBe(openType.size);
        const sentence = settledCard
          .locator("p")
          .filter({ hasText: new RegExp(`^${ASK_RECORD_WORDS.asked} `) })
          .first();
        await expect(sentence, `${named}: the sentence that names who settled it`).toBeVisible();
        expect(
          (await sentence.textContent()) ?? "",
          `${named}: the sentence holds neither the reason nor a dash before it`
        ).not.toContain(card.reason);
        const [above, below] = [
          await boxOf(sentence, `${named}: the sentence`),
          await boxOf(reason, `${named}: the reason`),
        ];
        expect(below.y, `${named}: the reason stands under the sentence`).toBeGreaterThanOrEqual(
          above.y + above.height - 1
        );
      }
    }
    // The declined question once more, in a host whose head snoozes. The Inbox opens each
    // settled ask above from its Reply row, whose card `ThreadPane` draws with a head that is
    // handed no `snoozes` (`sections.ts`: nothing snoozes a thread), so "no Snooze" there holds
    // whatever the head's own gate says of a settled ask. Threads hands its head `snoozes`
    // (`ThreadRecord.tsx`) and draws Snooze on an open question there ("Threads draws a
    // question as the card"), so on its record the head's own gate is what keeps Snooze off a
    // settled ask (CR-5).
    const record = `the declined question on its Threads record ${where}`;
    await page.goto(
      `/issues/${seeds.declined.issueKey}/threads/${seeds.declined.askId}?issue_page=new`
    );
    await expect(
      page.locator("[data-thread-record]").first(),
      `${record}: the record`
    ).toBeVisible();
    await page.waitForLoadState("networkidle");
    const recordHead = page
      .locator(`[data-thread-record] [data-ask-card="${seeds.declined.askId}"]`)
      .filter({ visible: true })
      .first()
      .locator("[data-ask-card-head]")
      .first();
    await expect(
      recordHead.locator("[data-ask-state]").first(),
      `${record}: the head names its state`
    ).toHaveText(ASK_SHARED_WORDS.resolution.declined);
    await expect(recordHead.locator("[data-inbox-snooze]"), `${record}: no Snooze`).toHaveCount(0);
    // The answered question's picked option: its ✓ alone, with no box and no fill (CR-3), and
    // Change answer as a quiet control in the ink (CR-6).
    const answered = await openCard(
      page,
      "inbox",
      seeds.answered,
      replyRowId(seeds.answered.askId)
    );
    const picked = answered.locator('li[data-selected="true"]').first();
    await expect(picked, `the answered question ${where}: its picked option`).toContainText("✓");
    expect(
      await picked.evaluate((option) => {
        const style = getComputedStyle(option);
        return [
          style.backgroundColor === "rgba(0, 0, 0, 0)" ? "" : `filled ${style.backgroundColor}`,
          Number.parseFloat(style.borderTopWidth) > 0 ? "boxed" : "",
        ].filter((found) => found !== "");
      }),
      `the answered question ${where}: the picked option's ✓ stands alone`
    ).toEqual([]);
    const changeAnswer = await typeOf(
      answered.getByRole("button", { exact: true, name: ASK_RECORD_WORDS.change_answer }),
      `the answered question ${where}: Change answer`
    );
    expect(
      changeAnswer.colour,
      `the answered question ${where}: Change answer draws in the ink`
    ).toBe(openType.colour);
    // An approval's documents are links, in the link colour and not in the ink (CR-10).
    const approval = await openCard(
      page,
      "inbox",
      seeds.approval,
      replyRowId(seeds.approval.askId)
    );
    const document = await typeOf(
      approval.getByRole("link", { name: /spec\.md/ }).first(),
      `the approved request ${where}: the document it covered`
    );
    expect(
      document.colour,
      `the approved request ${where}: its document draws in the link colour, not the ink`
    ).not.toBe(openType.colour);
  }
});

/** The box's one line of controls (`AskBody`'s `answerControls`; CR-8). */
function boxControlsOf(card: Locator): Locator {
  return card.locator("[data-ask-box-controls]").first();
}

test("row 23: the card's box and its bylines @phone", async ({ page }) => {
  // Two asks, each opened at each width and read whole.
  test.slow();
  const seeds = await seedBoxAndBylines();
  for (const width of outerWidths()) {
    await at(page, width);
    const where = `at ${width} px`;
    for (const [what, seed, rowId] of [
      ["the open question", seeds.open, seeds.open.askId],
      ["the settled question", seeds.settled, replyRowId(seeds.settled.askId)],
    ] as const) {
      const named = `${what} ${where}`;
      const card = await openCard(page, "inbox", seed, rowId);
      // The asker's line is a byline: an avatar at the content edge, the name with its live
      // state, then "· asked ‹age›", and no blue dot beside it (CR-4).
      const byline = card.locator("[data-ask-byline]").first();
      await expect(byline, `${named}: the asker's byline`).toBeVisible();
      // "· asked ‹age›", read in the byline's own marks: its parts stand side by side with no
      // space between them in its text, where a pattern for the word "asked" finds no word. The
      // dot stands before the word in `[data-byline-asked]`. The age after it is the text the
      // time in `[data-byline-time]` draws: where tooltips are drawn that time holds a long and
      // a short form of the age and hides one of them at any width (`AskBody.tsx`'s
      // `BylineTime`), and its text holds both.
      const asked = byline.locator("[data-byline-asked]").first();
      await expect(asked, `${named}: "· asked"`).toHaveText(
        new RegExp(`^·\\s*${ASK_LINE_WORDS.asked}$`)
      );
      await expect(
        byline.locator("[data-byline-asked] ~ * [data-byline-time] time[datetime]").first(),
        `${named}: "‹age›" after "asked"`
      ).toHaveText(/\S/, { useInnerText: true });
      await expect(byline.locator("time").first(), `${named}: when it was asked`).toBeVisible();
      const avatar = await boxOf(
        byline.locator(":scope > span").first(),
        `${named}: the asker's avatar`
      );
      expect(Math.round(avatar.width), `${named}: the avatar is the design's 20 px mark`).toBe(20);
      await expect(
        byline.locator('[role="img"][aria-label]').first(),
        `${named}: the asker's live state`
      ).toHaveAttribute("aria-label", /^(Running|Not running|Unresponsive|Running state unknown)/);
      await expect(
        card.locator("[data-ask-bullet]"),
        `${named}: no blue dot beside the byline`
      ).toHaveCount(0);
      // Each reply: its avatar, its name and its age, with no indent and no fill, in time
      // order (CR-4).
      await readInOrder(card, "oldest", named);
      const replies = card.locator("[data-reply]");
      await expect(replies.first(), `${named}: its replies`).toBeVisible();
      // The wait above drew the replies, so one pass reads the rows the card has drawn.
      const drawn = await replies.evaluateAll((rows) =>
        rows.map((row) => {
          const style = getComputedStyle(row);
          return {
            at: row.querySelector("time")?.getAttribute("datetime") ?? "",
            avatar: row.querySelector("span[aria-hidden='true']")?.getBoundingClientRect().width,
            fill: style.backgroundColor,
            left: style.paddingLeft,
          };
        })
      );
      for (const [index, reply] of drawn.entries()) {
        expect(reply.fill, `${named}: reply ${index + 1} draws no fill`).toBe("rgba(0, 0, 0, 0)");
        expect(reply.left, `${named}: reply ${index + 1} stands at no indent`).toBe("0px");
        expect(reply.at, `${named}: reply ${index + 1} says its age`).not.toBe("");
        expect(
          Math.round(reply.avatar ?? 0),
          `${named}: reply ${index + 1} draws its author's avatar`
        ).toBe(20);
      }
      expect(
        drawn.map((reply) => reply.at),
        `${named}: the replies stand in time order`
      ).toEqual([...drawn.map((reply) => reply.at)].sort());
      // The order control beside "N replies", not at the other end of the head (CR-9).
      const count = await boxOf(
        card.locator("[data-thread-head] span").first(),
        `${named}: "N replies"`
      );
      const order = await boxOf(
        card.locator("[data-thread-order]").first(),
        `${named}: the order control`
      );
      expect(
        order.x - (count.x + count.width),
        `${named}: the order control stands beside "N replies"`
      ).toBeLessThanOrEqual(BESIDE);
      // One box: the field, then one line with what the box reaches at its left and what sends
      // it at its right (CR-8).
      const settledHere = seed === seeds.settled;
      // Answer stands once an option is picked: until then the card's split action asks back
      // (`expectNoAnswerBeforePick`). So the open question's first option is picked, which sends
      // nothing (`pickFirstOption`), before its box and controls are read. The pick opens no
      // field of its own: only an approval's Request changes asks for a reason, so the box after
      // the pick is the answer box it was before, and the card still draws one box. A pick is
      // the ask's draft, which the tab keeps for every card of the ask
      // (`inbox/answer-drafts.ts`), so at the next width the card draws it picked already, and a
      // press on a radio already picked keeps it picked.
      if (!settledHere) await pickFirstOption(page, card, seed.askId, named);
      const box = writingBoxOf(card, settledHere);
      await expect(box, `${named}: the box`).toBeVisible();
      await expect(card.getByRole("textbox"), `${named}: the card draws one box`).toHaveCount(1);
      const send = card
        .getByRole("button", {
          exact: true,
          name: settledHere ? "Reply" : ASK_FORM_WORDS.answer,
        })
        .first();
      const reaches = card.getByRole("button", { name: /^Reaches \d+/ }).first();
      // A reply's line is the innermost box that holds what the reply reaches and Reply: Reply
      // stands in a `contents` wrapper of its own, which draws no box (`AskThread`'s `send`).
      const line = settledHere
        ? card
            .locator("div")
            .filter({ has: page.getByRole("button", { name: /^Reaches \d+/ }) })
            .filter({ has: page.getByRole("button", { exact: true, name: "Reply" }) })
            .last()
        : boxControlsOf(card);
      // What sends an open question is the card's split button: Answer, a rule and the chevron
      // of its menu, "More actions" (`components/SplitButton.tsx`), so the control's own box is
      // what keeps the line's right end, with Answer at its left. A reply sends by Reply alone.
      const sender = settledHere
        ? send
        : send.locator(`xpath=ancestor::*[@data-control="${CONTROL.splitButton}"][1]`);
      const [lineBox, reachesBox, sendBox, senderBox, fieldBox] = [
        await boxOf(line, `${named}: the box's line of controls`),
        await boxOf(reaches, `${named}: Reaches N`),
        await boxOf(send, `${named}: what sends the box`),
        await boxOf(sender, `${named}: the control that sends the box`),
        await boxOf(box, `${named}: the box's field`),
      ];
      expect(lineBox.y, `${named}: the line stands under the field`).toBeGreaterThanOrEqual(
        fieldBox.y + fieldBox.height - 1
      );
      expect(reachesBox.x, `${named}: Reaches N stands at the line's left`).toBeLessThan(sendBox.x);
      expect(
        lineBox.x + lineBox.width - (senderBox.x + senderBox.width),
        `${named}: what sends the box keeps the line's right end`
      ).toBeLessThanOrEqual(1);
      // No control word twice in the box.
      for (const word of settledHere
        ? ["Reply"]
        : [ASK_FORM_WORDS.answer, ASK_FORM_WORDS.ask_back, ASK_DECLINE_WORDS.decline]) {
        await expect(
          card.getByRole("button", { exact: true, name: word }),
          `${named}: "${word}" stands once`
        ).toHaveCount(1);
      }
      if (settledHere) continue;
      // The four controls of an open question's box: Reaches N and Decline to answer at the
      // left, Ask back and Answer at the right. On a phone Decline is its mark alone, named by
      // its tooltip, so the four hold one line; where they still wrap, Ask back and Answer keep
      // the right end (critic v7's fault 2).
      const decline = card
        .getByRole("button", { exact: true, name: ASK_DECLINE_WORDS.decline })
        .first();
      const askBack = card
        .getByRole("button", { exact: true, name: ASK_FORM_WORDS.ask_back })
        .first();
      const declineBox = await boxOf(decline, `${named}: Decline to answer`);
      const askBackBox = await boxOf(askBack, `${named}: Ask back`);
      expect(declineBox.x, `${named}: Decline to answer stands at the line's left`).toBeLessThan(
        askBackBox.x
      );
      expect(askBackBox.x, `${named}: Ask back stands before Answer`).toBeLessThan(sendBox.x);
      if (width >= 768) continue;
      await expect(decline, `${named}: Decline to answer is named by its tooltip`).toHaveAttribute(
        "title",
        ASK_DECLINE_WORDS.decline
      );
      expect(
        (await decline.innerText()).trim(),
        `${named}: on a phone Decline to answer is its mark alone`
      ).toBe("");
      expect(
        (Math.abs(reachesBox.y - sendBox.y) <= 1 && Math.abs(declineBox.y - sendBox.y) <= 1) ||
          lineBox.x + lineBox.width - (senderBox.x + senderBox.width) <= 1,
        `${named}: the four controls hold one line, or Ask back and Answer keep the right end`
      ).toBe(true);
    }
  }
});

// The owner's finding of 2026-11-30 01:39Z, item 4 (plan v10): on a phone the card's own actions
// stand in the card. The reading view draws no More beside them: the column's own head holds
// nothing now, since the card's frame head carries the issue, Open page and the copy handles
// (the design's Part 2, 9.4; step 9's review, fix 5), so the view draws no More whose panel would
// hold nothing for the reader to press.
test("on a phone the card holds its own actions and the view draws no More @phone", async ({
  page,
}) => {
  const title = "The mirror waits a week behind the ledger";
  const seed = await seedOpenAsk({ replies: 2, title });
  await at(page, 390);
  await openInboxItem(page, seed.askId);
  const card = page.locator(`[data-ask-card="${seed.askId}"]`);
  const actions = card.locator("[data-ask-card-actions]");
  await expect(actions, "the card's own actions stand in the card").toBeVisible();
  await expect(actions.locator("[data-ask-priority]")).toBeVisible();
  await expect(actions.locator("[data-inbox-snooze]")).toBeVisible();
  const strip = readingView(page).locator("[data-inbox-reading-bar]");
  await expect(strip, "the reading view's strip").toBeVisible();
  await expect(
    strip.getByRole("button", { exact: true, name: "More" }),
    "the strip draws a More"
  ).toHaveCount(0);
  // What that More held is the card's own "⋯", which repeats neither the title nor the
  // controls standing beside it on the head's line.
  await actions.getByRole("button", { name: /^More for / }).click();
  const menu = card.locator("[data-ask-more-menu]");
  await expect(menu).toBeVisible();
  await expect(menu, "the card's menu repeats the title").not.toContainText(title);
  await expect(
    menu.locator("[data-inbox-snooze]"),
    "the card's menu holds its own Snooze"
  ).toHaveCount(0);
  await expect(
    menu.locator("[data-ask-priority]"),
    "the card's menu holds its own priority"
  ).toHaveCount(0);
});

// Fix 30 of step 9's review: at 390 px the reading view's menu drew its first row outside its
// own panel - "Open page" started left of the panel's left edge, and the strip's back arrow was
// cut the same way (`menu-reading-view-more-390x844-menu.png`; the design's Part 5, 21.2 rules
// 1, 9 and 10). Every row of the menu, and every control of the strip over it, stands wholly
// inside its own panel and inside the window. The menu is the card's own "⋯" now: the view
// draws no More, since the column's head holds nothing (step 9's review, fix 5).
test("row 36: at 390 px the card's menu and the view's strip stand inside the window @phone", async ({
  page,
}) => {
  const seed = await seedOpenAsk({ replies: 1 });
  await at(page, 390);
  await openInboxItem(page, seed.askId);
  const card = page.locator(`[data-ask-card="${seed.askId}"]`);
  await card.getByRole("button", { name: /^More for / }).click();
  const menu = card.locator("[data-ask-more-menu]");
  await expect(menu, "the card's menu").toBeVisible();
  const outside = await page.evaluate(() => {
    const window_ = { left: 0, right: document.documentElement.clientWidth };
    const panel = document.querySelector("[data-ask-more-menu]:not([hidden])");
    const strip = document.querySelector("[data-inbox-reading-bar]");
    if (panel === null || strip === null) return ["the panel or the strip is not drawn"];
    const found: string[] = [];
    const read = (part: Element, box: DOMRect, named: string) => {
      for (const child of part.querySelectorAll("*")) {
        const own = child.getBoundingClientRect();
        if (own.width <= 1 || own.height <= 1) continue;
        // A control's 44 px press square is drawn by an `::after` that takes no room and no
        // ink (`styles.css`), so each element is read by its own box.
        const words = (child.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 24);
        if (own.left < box.left - 1 || own.right > box.right + 1) {
          found.push(
            `${named}: "${words}" stands at ${Math.round(own.left)}..${Math.round(own.right)} px, outside ${Math.round(box.left)}..${Math.round(box.right)}`
          );
        }
        if (own.left < window_.left - 1 || own.right > window_.right + 1) {
          found.push(
            `${named}: "${words}" stands outside the window at ${Math.round(own.left)}..${Math.round(own.right)} px`
          );
        }
      }
    };
    read(panel, panel.getBoundingClientRect(), "the card's menu");
    read(strip, strip.getBoundingClientRect(), "the strip");
    return found;
  });
  expect(outside, "the card's menu rows and the strip's controls, inside their own boxes").toEqual(
    []
  );
});

/** The head's badges that overlap its title: each drawn element of `head` that is neither the
 *  title, nor inside it, nor around it, whose box shares more than a pixel with the title's drawn
 *  words. The words are read where they are drawn, cut to the boxes that clip them on their way
 *  up to the head, so a title that runs past its own box under a badge is read there too. */
async function overTheTitle(page: Page, head: string, title: string): Promise<string[]> {
  return page.evaluate(
    ({ headSelector, titleSelector }) => {
      const root = document.querySelector(headSelector);
      const titleNode = root?.querySelector(titleSelector);
      if (root === null || root === undefined || titleNode === null || titleNode === undefined) {
        return [`no ${titleSelector} in ${headSelector}`];
      }
      const clips: DOMRect[] = [];
      for (let up: Element | null = titleNode; up !== null && up !== root; up = up.parentElement) {
        if (getComputedStyle(up).overflowX !== "visible") clips.push(up.getBoundingClientRect());
      }
      const words = document.createRange();
      words.selectNodeContents(titleNode);
      const drawn = [...words.getClientRects()].map((rect) => {
        let { bottom, left, right, top } = rect;
        for (const clip of clips) {
          left = Math.max(left, clip.left);
          right = Math.min(right, clip.right);
          top = Math.max(top, clip.top);
          bottom = Math.min(bottom, clip.bottom);
        }
        return { bottom, left, right, top };
      });
      const found: string[] = [];
      for (const element of root.querySelectorAll<HTMLElement>("*")) {
        if (element === titleNode || titleNode.contains(element) || element.contains(titleNode)) {
          continue;
        }
        if (element.getClientRects().length === 0) continue;
        const box = element.getBoundingClientRect();
        const over = drawn.some(
          (part) =>
            Math.min(box.right, part.right) - Math.max(box.left, part.left) > 1 &&
            Math.min(box.bottom, part.bottom) - Math.max(box.top, part.top) > 1
        );
        if (over)
          found.push(`${element.tagName} "${element.textContent?.trim().slice(0, 30) ?? ""}"`);
      }
      return found;
    },
    { headSelector: head, titleSelector: title }
  );
}

// The owner's finding of 2026-11-30 01:39Z, item 5 (plan v10): at every width no badge of the
// head, the approval's state among them, stands over the title.
test("no badge of the head overlaps the title @phone", async ({ page }) => {
  const question = await seedOpenAsk({ priority: 1, urgency: "high" });
  const approval = await seedApprovalWithReplies(1);
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    for (const seed of [question, approval]) {
      const isApproval = seed === approval;
      await openInboxAt(
        page,
        seed.askId,
        isApproval
          ? page.getByTestId("pane-approval-question")
          : page.locator(`[data-ask-card="${seed.askId}"] [data-ask-body]`).first()
      );
      // A phone's strip holds the title and the marks; on a wider screen the card's own frame
      // head holds it, an approval's as well: the column draws no head line of its own over the
      // card any more (the design's Part 2, 9.4; step 9's review, fix 5).
      const [head, title] =
        width < 768
          ? ["[data-inbox-reading-bar]", "[data-inbox-reading-title]"]
          : [`[data-ask-card="${seed.askId}"] [data-ask-card-head]`, "[data-issue-unit]"];
      await expect(page.locator(`${head} ${title}`).first()).toBeVisible();
      await page.waitForLoadState("networkidle");
      expect(
        await overTheTitle(page, head, title),
        `${isApproval ? "the approval" : "the question"} at ${width}`
      ).toEqual([]);
    }
  }
});

/** The spacing scale (the design's Part 3, 15.1): every gap, padding and margin of the audited
 *  parts is one of these, but for the boxes the shell owns (`SHELL_BOXES`). 2 px is none of them:
 *  the design allows it only to set a 16 px mark level with the first 20 px line of the words
 *  beside it (Part 5, 21.2 rule 2), which the spacing check reads apart (`findings`). */
const SCALE = [0, 4, 8, 12, 16, 24, 32];

/** The boxes of the new issue page that the shell owns, which the spacing check leaves out: the
 *  page's inset (`framePageInset`), the inline padding the page frame P resolves once for every
 *  box of the page - 14 px below a 48rem frame and 24 px from it - and the rail's room
 *  (`frameRailOffset`), the start margin by which a box of P keeps clear of the icon rail, 56 px
 *  where the shell draws the rail. Neither is a step a part of the page chooses. Each is left out
 *  only on a box that carries its class, and only in the properties that class sets: `px-` the
 *  left and right padding, and `ms-` the start margin, the left one on this left-to-right page. */
const SHELL_BOXES: readonly { readonly className: string; readonly sets: readonly string[] }[] = [
  { className: framePageInset, sets: ["paddingLeft", "paddingRight"] },
  { className: frameRailOffset, sets: ["marginLeft"] },
];

/** The steps the spacing check's sidebar reading rounds the room under a label to: the scale
 *  that reading was written against, 2 px among them, so it rounds each room as it did. */
const ROOM_STEPS = [0, 2, 4, 8, 12, 16, 24, 32];

const SIZES = ["12px", "14px", "20px"];

/** One landmark of a surface: the element the plan's surface inventory names there, drawn (the
 *  default), or only in the page (`attached`: today's sidebar, folded to a line from 761 to
 *  1279 px, an accepted departure of the rulings), or in the window (`in view`: a document
 *  opened at its block). */
interface Landmark {
  selector: string;
  state?: "attached" | "in view";
}

/** One surface the audits read: how it is opened, its landmarks at a width, and the rows of the
 *  Inbox it draws there. */
interface Surface {
  /** Whether the glue check alone reads this surface: the Dashboard of real length, as it opens
   *  and with its next five shown, is here for the words its control and its approval link glue
   *  (the triage's item 24), and the parts the other audits read - a card's head, a control's
   *  height, a box's content - they read on R1's fourteen surfaces and the Inbox's two more
   *  lists, where each is this part's to answer for. */
  glueOnly?: boolean;
  landmarks: (width: number) => Landmark[];
  name: string;
  /** Opens the surface at the window's width, and waits for what today's page draws there. */
  open: () => Promise<void>;
  /** The rows of the Inbox the surface draws at a width, by the id each is drawn under
   *  (`data-inbox-row`): every row its list holds, which the audits read whole (`findings`).
   *  None where it draws no list. */
  rows?: (width: number) => readonly string[];
}

/** The name of R1's Inbox list among the surfaces: the list the overflow audit reads the phone
 *  Reply row's cut name on with a finger (`readCutAgentName`). */
const INBOX_LIST = "the Inbox list";

/** Every surface of R1 (the plan's surface inventory), as `seedR1Shapes` made them, and beside
 *  them the Inbox's list grouped by nothing and Done, the two lists that draw what R1's list
 *  does not - a row's priority tag, and a row of Done; each audit reads them all, and the
 *  inventory row holds each to its landmarks. A card's landmark is its head inside it, which
 *  asserts both: below 768 px the Inbox's reading view draws the card's own actions line as its
 *  head, the strip above holding the kind and the title (R2's heights), and an ask block's card
 *  draws no head, since the block's own frame draws the kind and the question (the design's
 *  9.1). */
function surfaces(page: Page, seeds: R1Seeds): Surface[] {
  const {
    anchored,
    approval,
    approvalOfTwo,
    decision,
    done,
    listed,
    longDashboard,
    question,
    root,
  } = seeds;
  const head = "[data-ask-card-head]";
  const paneHead = (card: string, width: number) =>
    `${card} :is(${width < 768 ? `${head}, [data-ask-card-actions]` : head})`;
  const sidebar = (width: number): Landmark[] =>
    width > 760 && width < 1280
      ? [
          { selector: "[data-issue-sidebar]", state: "attached" },
          { selector: "[data-sidebar-fold]" },
        ]
      : [{ selector: "[data-issue-sidebar]" }];
  const pane = '[data-testid="inbox-pane"]';
  const block = `[data-dispatch-ask-block="${decision.blockId}"]`;
  const questionRow = `[data-inbox-row="${question.askId}"]`;
  /** Opens the Inbox's list at `address`, and waits until it draws `row`. */
  const inboxList = (address: string, row: string) => async () => {
    await page.goto(address);
    await expect(page.locator(row).filter({ visible: true }).first()).toBeVisible();
  };
  // The list beside the reading pane: from the split width, where the page draws the two side by
  // side; below it the item opens in place of the list, which then draws no row.
  const besideThePane = (width: number) => (width < SPLIT_WIDTH ? [] : listed);
  return [
    {
      landmarks: () => [{ selector: "[data-inbox-row]" }],
      name: INBOX_LIST,
      open: inboxList("/?assignee=everyone", questionRow),
      rows: () => listed,
    },
    {
      // The same list grouped by nothing. A list grouped by priority, as the Inbox opens, says
      // the priority in its bands and draws no row's tag (`RowPriorityTag`), so this one alone
      // draws the tag the audits read on a row; the phone's rows draw none.
      landmarks: (width) => [
        { selector: "[data-inbox-row]" },
        ...(width < SPLIT_WIDTH ? [] : [{ selector: "[data-inbox-priority]" }]),
      ],
      name: "the Inbox list grouped by nothing",
      open: inboxList("/?assignee=everyone&group=none", questionRow),
      rows: () => listed,
    },
    {
      // Done: a row for each ask the reader replied to, saying how it got there.
      landmarks: () => [{ selector: "[data-inbox-row]" }],
      name: "Done",
      open: inboxList("/?show=done&assignee=everyone", "[data-inbox-row]"),
      rows: () => done,
    },
    {
      landmarks: (width) => [{ selector: paneHead(`[data-ask-card="${question.askId}"]`, width) }],
      name: "the reading pane on a question",
      open: () => openInboxItem(page, question.askId),
      rows: besideThePane,
    },
    // An approval request stands in the card's frame, with its head, once build (c) draws it so.
    ...[approval, approvalOfTwo].map(
      (seed, index): Surface => ({
        landmarks: (width) => [
          {
            selector: paneHead(
              `[data-ask-card="${seed.askId}"]:has([data-testid="pane-approval-question"])`,
              width
            ),
          },
        ],
        name:
          index === 0
            ? "the reading pane on an approval"
            : "the reading pane on an approval of two documents",
        open: () => openInboxAt(page, seed.askId, page.getByTestId("pane-approval-question")),
        rows: besideThePane,
      })
    ),
    {
      landmarks: () => [{ selector: `${pane} ${block}`, state: "in view" }],
      name: "the reading pane on a decision block",
      open: () => openInboxAt(page, decision.askId, page.locator(`${pane} ${block}`).first()),
      rows: besideThePane,
    },
    {
      landmarks: () => [{ selector: `[data-testid="inbox-drawer"] [data-ask-card] ${head}` }],
      name: "the Inbox drawer",
      open: async () => {
        await gotoIssuePage(page, `/issues/${root}`);
        await page.waitForLoadState("networkidle");
        await page.keyboard.press("i");
        await expect(
          page.locator('[data-testid="inbox-drawer"] [data-inbox-row]').first()
        ).toBeVisible();
        // One row of the drawer is open as the card, and the audits read that card's head; the
        // rest are short rows with their mark checkboxes (the design's 9.1; row 58).
        await openDrawerRow(page, question.askId);
      },
      // The drawer lists what the Inbox lists, at every width.
      rows: () => listed,
    },
    {
      landmarks: () => [
        { selector: `[data-thread-record] [data-ask-card="${question.askId}"] ${head}` },
      ],
      name: "Threads",
      open: async () => {
        await page.goto(`/issues/${question.issueKey}/threads/${question.askId}?issue_page=new`);
        await expect(page.locator("[data-thread-record]").first()).toBeVisible();
      },
    },
    {
      landmarks: (width) => [{ selector: "[data-issue-header]" }, ...sidebar(width)],
      name: "today's issue page",
      open: () => gotoIssuePage(page, `/issues/${root}`),
    },
    {
      landmarks: () => [
        { selector: "[data-issue-header]" },
        { selector: `[data-ask-card="${question.askId}"] ${head}` },
      ],
      name: "today's Conversation",
      open: () => gotoIssuePage(page, `/issues/${question.issueKey}/conversation`),
    },
    {
      landmarks: (width) => [{ selector: "[data-issue-header]" }, ...sidebar(width)],
      name: "the new issue page",
      open: () => gotoIssuePage(page, `/issues/${root}?issue_page=new`),
    },
    ...["", "?issue_page=new"].map(
      (query): Surface => ({
        // Inside Dashboard's own list item: from 1280 px today's page draws the same question's
        // card in its comments margin too, which is not Dashboard's.
        landmarks: () => [
          {
            selector: `[data-testid^="dashboard-item-"] [data-ask-card="${question.askId}"] ${head}`,
          },
        ],
        name: query === "" ? "today's Dashboard" : "the new page's Dashboard",
        open: () => gotoIssuePage(page, `/issues/${question.issueKey}/dashboard${query}`),
      })
    ),
    {
      landmarks: () => [
        { selector: `[data-margin-item="${anchored.askId}"] [data-ask-card] ${head}` },
      ],
      name: "a document's comments margin",
      open: async () => {
        await gotoIssuePage(page, `/issues/${anchored.issueKey}/spec`);
        await expect(page.locator(`[data-margin-item="${anchored.askId}"]`).first()).toBeAttached();
        // Below 1280 px the margin is a sheet at the foot of the screen, folded until the reader
        // opens it with its toggle; from 1280 px up it is a column, with no toggle.
        const sheet = page.getByTestId("margin-sheet");
        const toggle = sheet.getByRole("button", { name: /^Open review panel/ });
        // Whether the margin draws a toggle is the width's own answer: a folded sheet below
        // 1280 px, a column with none above it.
        if ((await toggle.count()) > 0) {
          await toggle.click();
          await expect(sheet).toHaveAttribute("data-expanded", "true");
        }
      },
    },
    {
      // A Dashboard of real length: more waits on the reader there than
      // the list draws at once (`seedApprovalOnALongDashboard` hands its eight questions to
      // her), so it draws "Show the next five · N left" under the items. That control and the
      // approval link are the two places of these surfaces where the page's own words meet a
      // value, and below 80 rem under a finger their edge spaces were drawn as none (the
      // triage's item 24), which the glue check reads here and on the surface after this one.
      // The control itself is the landmark: without it the surface holds nothing this check is
      // here for.
      glueOnly: true,
      landmarks: () => [{ selector: "[data-dashboard-more]" }],
      name: "a Dashboard of real length",
      open: () => gotoIssuePage(page, `/issues/${longDashboard.issueKey}/dashboard?issue_page=new`),
    },
    {
      // The same Dashboard with its next five shown, for the approval link, "spec.md, version
      // 1": the request is the oldest of the nine items the list draws newest first
      // (`dashboard/useWaitingItems.ts`), so the first five leave it out. Only a card inside
      // `NoTooltips` draws the document's name and its number each in an element of its own
      // (`ask-body/ask-text.tsx`'s `authored`), so only there can the link's flex box drop the
      // space after ", version"; elsewhere the three are text beside each other, and this
      // request is the one approval these surfaces draw inside `NoTooltips`. The link itself is
      // the landmark.
      glueOnly: true,
      landmarks: () => [
        {
          selector: `[data-testid="dashboard-item-approval-${longDashboard.askId}"] [data-ask-approval-link]`,
        },
      ],
      name: "a Dashboard of real length, its next five shown",
      open: async () => {
        await gotoIssuePage(page, `/issues/${longDashboard.issueKey}/dashboard?issue_page=new`);
        await page.locator("[data-dashboard-more]").first().click();
      },
    },
    {
      landmarks: () => [{ selector: `${block} [data-ask-card]` }],
      name: "an ask block in a document",
      open: async () => {
        await page.goto(`/issues/${decision.issueKey}/artifacts/${decision.documentSlug}`);
        await expect(page.locator(block).first()).toBeVisible();
      },
    },
  ];
}

/** Opens `surface` and waits until the page has gone quiet, so that what it draws is read whole:
 *  a page still loading draws neither the header nor the card, and so holds no box to read. */
async function settle(page: Page, surface: Surface): Promise<void> {
  await surface.open();
  await page.waitForLoadState("networkidle");
}

/** How long a surface that has loaded and gone quiet is given to draw a landmark: one it has not
 *  drawn by then it does not draw, and each landmark a build has still to draw would otherwise
 *  hold the row for the whole of an expectation's wait. */
const LANDMARK_WAIT = 3_000;

test("audit: the audits open every surface of R1 @phone", async ({ page }) => {
  // Eighteen surfaces at each of three widths, each loaded and let go quiet, and each landmark a
  // build has still to draw waits LANDMARK_WAIT: five times the work of a row of the budget.
  test.setTimeout(300_000);
  const seeds = await seedR1Shapes();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    for (const surface of surfaces(page, seeds)) {
      await settle(page, surface);
      for (const { selector, state } of surface.landmarks(width)) {
        const named = `${surface.name} at ${width} px: ${selector}`;
        if (state === "attached") {
          const landmark = page.locator(selector).first();
          await expect.soft(landmark, named).toBeAttached({ timeout: LANDMARK_WAIT });
          continue;
        }
        // A page may hold a copy it does not draw (a fold, a sheet), so the drawn copy is read.
        const landmark = page.locator(selector).filter({ visible: true }).first();
        if (state === "in view") {
          await expect.soft(landmark, named).toBeInViewport({ timeout: LANDMARK_WAIT });
        } else {
          await expect.soft(landmark, named).toBeVisible({ timeout: LANDMARK_WAIT });
        }
      }
    }
  }
});

/** A script check of the design's Part 5 (22.3) that reads every element of the audited parts. */
type ScriptCheck = "dots" | "glued" | "icons" | "overflow" | "spacing" | "type";

/** What `check` finds off the design language in the parts the audits read (`AUDITED`, and
 *  `GLUED_PARTS` for the glue check): one line for each element, naming it, the part of the page
 *  it stands in and the value it breaks the rule with; the same line found more than once says
 *  how many times. Each of `rows`, the rows of the Inbox the surface's list holds
 *  (`Surface.rows`), that the page does not draw is a line too: a row left out is one no check
 *  reads. */
async function findings(
  page: Page,
  check: ScriptCheck,
  rows: readonly string[] = []
): Promise<string[]> {
  return page.evaluate(
    ({
      check,
      controls,
      glued,
      listed,
      markSize,
      marks,
      roomSteps,
      roots,
      scale,
      shellBoxes,
      sizes,
      typed,
    }) => {
      const counts = new Map<string, number>();
      const report = (line: string) => counts.set(line, (counts.get(line) ?? 0) + 1);
      // What a screen reader alone reads stands in a 1 px box that clips it (`sr-only`): it is in
      // the page but draws nothing, and nor does anything inside it.
      const hidden = new Map<Element, boolean>();
      const clipped = (element: Element | null): boolean => {
        if (element === null) return false;
        const known = hidden.get(element);
        if (known !== undefined) return known;
        const box = element.getBoundingClientRect();
        const own =
          box.width <= 1 && box.height <= 1 && getComputedStyle(element).overflow !== "visible";
        const answer = own || clipped(element.parentElement);
        hidden.set(element, answer);
        return answer;
      };
      const drawn = (element: Element) => element.getClientRects().length > 0 && !clipped(element);
      const parts = [
        "[data-ask-card-head]",
        "[data-ask-card-actions]",
        "[data-thread-head]",
        "[data-reply]",
        "[data-sidebar-row]",
        "[data-inbox-row]",
        "[data-header-status]",
        "[data-issue-header]",
        "[data-issue-sidebar]",
        "[data-ask-body]",
        "[data-ask-card]",
      ];
      const partsSelector = parts.join(", ");
      // An element as the reader of a failure finds it: its tag, its first two data, role or
      // label attributes (else its first classes), its first words, and the part it stands in.
      const nameOf = (element: Element) => {
        const marks = [...element.attributes]
          .filter(
            ({ name }) => name.startsWith("data-") || name === "role" || name === "aria-label"
          )
          .slice(0, 2)
          .map(({ name, value }) =>
            value === "" ? `[${name}]` : `[${name}="${value.slice(0, 24)}"]`
          )
          .join("");
        const classes =
          marks === ""
            ? [...element.classList]
                .slice(0, 3)
                .map((token) => `.${token}`)
                .join("")
            : "";
        const words = (element.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 32);
        const part = element.parentElement?.closest(partsSelector);
        const partName = parts.find((selector) => part?.matches(selector) === true);
        return `${element.tagName.toLowerCase()}${marks}${classes}${words === "" ? "" : ` "${words}"`}${partName === undefined ? "" : ` in ${partName}`}`;
      };
      const tops = [...document.querySelectorAll(roots)].filter(
        (root) => (root.parentElement?.closest(roots) ?? null) === null
      );
      const elements = new Set<Element>();
      for (const root of tops) {
        elements.add(root);
        for (const element of root.querySelectorAll("*")) elements.add(element);
      }
      const range = document.createRange();

      const read = new Set(
        [...elements]
          .filter((element) => element.matches("[data-inbox-row]") && drawn(element))
          .map((row) => row.getAttribute("data-inbox-row"))
      );
      for (const id of listed) {
        if (!read.has(id)) report(`[data-inbox-row="${id}"]: a row the list holds, not drawn`);
      }

      if (check === "spacing") {
        const properties = [
          ["paddingTop", ""],
          ["paddingRight", ""],
          ["paddingBottom", ""],
          ["paddingLeft", ""],
          ["marginTop", "t"],
          ["marginRight", "r"],
          ["marginBottom", "b"],
          ["marginLeft", "l"],
          ["columnGap", ""],
          ["rowGap", ""],
        ] as const;
        // The one 2 px the design allows (Part 5, 21.2 rule 2): a 16 px mark set 2 px down by
        // its top margin or padding, in a row whose items stand at the start, so it stands level
        // with the first 20 px line of the words beside it. A 2 px anywhere else aligns no mark,
        // and is off the scale as every other value is.
        const alignsAMark = (element: Element, property: string) => {
          if (property !== "marginTop" && property !== "paddingTop") return false;
          if (!element.matches(marks)) return false;
          const box = element.getBoundingClientRect();
          if (Math.round(box.width) !== markSize || Math.round(box.height) !== markSize) {
            return false;
          }
          const row = element.parentElement;
          if (row === null) return false;
          const line = getComputedStyle(row);
          const own = getComputedStyle(element).alignSelf;
          const align = own === "auto" || own === "normal" ? line.alignItems : own;
          if (!line.display.includes("flex") || line.flexDirection !== "row") return false;
          if (align !== "flex-start" && align !== "start") return false;
          return [...row.children].some(
            (beside) =>
              beside !== element && drawn(beside) && getComputedStyle(beside).lineHeight === "20px"
          );
        };
        // A box inside an `inert` subtree that draws nothing is a copy laid out only to measure,
        // whose gaps and padding no reader sees, as `controlsOf` passes over it.
        const unseenInert = (element: Element) => {
          const root = element.closest("[inert]");
          if (root === null) return false;
          const box = element.getBoundingClientRect();
          if (box.width === 0 || box.height === 0) return true;
          if (getComputedStyle(element).visibility !== "visible") return true;
          for (let at: Element | null = element; at !== null; at = at.parentElement) {
            if (Number(getComputedStyle(at).opacity) === 0) return true;
            if (at === root) break;
          }
          return false;
        };
        for (const element of elements) {
          if (!drawn(element) || unseenInert(element)) continue;
          const style = getComputedStyle(element);
          for (const [property, side] of properties) {
            // A margin Tailwind sets to `auto` pushes the element to the line's end: its used
            // width is the room left, not a step of the scale.
            const auto =
              side !== "" &&
              (element.classList.contains(`m${side}-auto`) ||
                element.classList.contains(`m${side === "l" || side === "r" ? "x" : "y"}-auto`));
            const value = style[property];
            // The boxes the shell owns (`shellBoxes`): on a box that carries the page's inset or
            // the rail's room, the properties that class sets hold the shell's value and are left
            // out. Every other property of that box, and those properties of every other box,
            // are read.
            const shells = shellBoxes.some(
              ({ className, sets }) =>
                sets.includes(property) &&
                className.split(" ").every((token) => element.classList.contains(token))
            );
            if (auto || value === "normal" || value === "auto" || shells) continue;
            const step = Math.abs(Math.round(Number.parseFloat(value)));
            if (scale.includes(step) || (step === 2 && alignsAMark(element, property))) continue;
            report(`${nameOf(element)}: ${property} ${value}`);
          }
        }
        // The room a reader sees between a sidebar row's label and its value where the value
        // stands under it (below 761 px): from the label's box to the first line of the value's
        // words. Rows of one kind take one gap (the design's Part 5, 21.2 rule 2), and these
        // took two - about 6 px under a value of plain words and about 16 px under one holding
        // a control, whose box is taller than its words (the triage's item 41). Read on the
        // rows whose value is one line, which is what the verdict compared ("Due date" and
        // "None" against "Checklist" and "None"); a value that wraps starts at its box's top
        // whatever stands in it.
        const rooms: { name: string; room: number }[] = [];
        for (const element of elements) {
          if (!element.matches("[data-sidebar-row]") || !drawn(element)) continue;
          const label = element.firstElementChild;
          const value = element.lastElementChild;
          if (label === null || value === null || label === value) continue;
          const labelBox = label.getBoundingClientRect();
          // Beside its label, not under it: the two-column row every width above 760 px draws.
          if (value.getBoundingClientRect().top < labelBox.bottom) continue;
          const lines: DOMRect[] = [];
          const walker = document.createTreeWalker(value, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            const words = node.textContent ?? "";
            const parent = node.parentElement;
            if (words.trim() === "" || parent === null || !drawn(parent)) continue;
            range.setStart(node, words.length - words.trimStart().length);
            range.setEnd(node, words.trimEnd().length);
            for (const rect of range.getClientRects()) {
              if (rect.width > 0 && rect.height > 0) lines.push(rect);
            }
          }
          const first = lines.at(0);
          if (first === undefined) continue;
          if (lines.some((rect) => Math.abs(rect.top - first.top) > 2)) continue;
          rooms.push({
            name: nameOf(element),
            room: Math.round(first.top - labelBox.bottom),
          });
        }
        // The step each room stands on, within the 4 px that the half-leading of a line box and
        // the label's own line move it - half of the scale's smallest step: every row of the
        // list takes one step, and a row farther than that from its own stands on no step of
        // the scale at all. Under a value of plain words the room was a step of 4 and under one
        // holding a control a step of 16, which is the two kinds the verdict read.
        const stepOf = (room: number) =>
          roomSteps.reduce(
            (best, each) => (Math.abs(each - room) < Math.abs(best - room) ? each : best),
            roomSteps[0] ?? 0
          );
        const steps = new Set(rooms.map(({ room }) => stepOf(room)));
        if (steps.size > 1 || rooms.some(({ room }) => Math.abs(stepOf(room) - room) > 4)) {
          for (const { name, room } of rooms) report(`${name}: ${room} px under its label`);
        }
      }

      if (check === "type") {
        // Besides the audited parts, the Dashboard's own headings, its count and its tiles'
        // numerals (`typed`): they stood at 30, 24 and 16 px, a fourth and a fifth size beside
        // the design language's three (the triage's item 46). They are no roots: the other
        // audits read the parts `ROOTS` names.
        for (const part of document.querySelectorAll(typed)) {
          if (part.closest(roots) !== null) continue;
          elements.add(part);
          for (const inside of part.querySelectorAll("*")) elements.add(inside);
        }

        // A field draws its value and its placeholder in its own size, which no text node of
        // the page holds, so the check below never read one: the answer box and the version
        // select stood at 16 px below 1280 px under a mouse (the triage's item 62). It is read
        // by its own size. Under a finger below 80 rem a field keeps the 16 px floor
        // `styles.css` gives it, the guard that keeps a phone's browser from zooming into it
        // as it takes the focus, and that size is the field's own there.
        const zoomFloor = matchMedia("(width < 80rem) and (any-pointer: coarse)").matches;
        // An input that draws a mark or a button rather than words a reader types.
        const unworded = [
          "button",
          "checkbox",
          "color",
          "file",
          "hidden",
          "image",
          "radio",
          "range",
          "reset",
          "submit",
        ];
        for (const element of elements) {
          if (element.matches("input, select, textarea")) {
            if (element instanceof HTMLInputElement && unworded.includes(element.type)) continue;
            if (!drawn(element)) continue;
            const { fontSize } = getComputedStyle(element);
            if (!sizes.includes(fontSize) && !(zoomFloor && fontSize === "16px")) {
              report(`${nameOf(element)}: font-size ${fontSize}`);
            }
            continue;
          }
          const text = [...element.childNodes].some(
            (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
          );
          if (!text || !drawn(element)) continue;
          const style = getComputedStyle(element);
          if (!sizes.includes(style.fontSize)) {
            report(`${nameOf(element)}: font-size ${style.fontSize}`);
          }
          // No word of the design language is drawn in capitals (the design's Part 3, 15.1):
          // the margin's section headings and the Dashboard's were set in them by their style,
          // which no reading of these audits held them to (the triage's item 46).
          if (style.textTransform === "uppercase") {
            report(`${nameOf(element)}: drawn in capitals`);
          }
        }
      }

      if (check === "icons") {
        for (const element of elements) {
          if (!(element instanceof SVGSVGElement) || element.ownerSVGElement !== null) continue;
          if (!drawn(element)) continue;
          const box = element.getBoundingClientRect();
          const width = Math.round(box.width);
          const height = Math.round(box.height);
          // Rule 1's named marks: the 20 px kind mark and an avatar.
          const named =
            width === 20 &&
            height === 20 &&
            element.closest("[data-ask-kind], [data-avatar], [class*='avatar' i]") !== null;
          if ((width !== 16 || height !== 16) && !named) {
            report(`${nameOf(element)}: ${width} by ${height} px`);
          }
        }
      }

      if (check === "glued") {
        // A space, or a punctuation mark: "·", "…", a comma, a bracket, a dash.
        const spaced = /[\s\p{P}]/u;
        // The audited parts, and beside them the places `GLUED_PARTS` names that stand outside
        // them: the Dashboard's "Show the next five" is drawn under the list, in no root.
        const walked = [...tops];
        for (const part of document.querySelectorAll(glued)) {
          if (part.closest(roots) === null) walked.push(part);
        }
        for (const root of walked) {
          let before: { node: Node; rect: DOMRect; text: string } | undefined;
          const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            const text = node.textContent ?? "";
            const parent = node.parentElement;
            if (text.trim() === "" || parent === null || !drawn(parent)) continue;
            if (parent.closest("svg, option, script, style, textarea") !== null) continue;
            // The words themselves, without the white space at their edges: a space that is
            // drawn stands in the gap between two runs' ink, and one the layout dropped
            // leaves no gap at all (the junction rule below).
            range.setStart(node, text.length - text.trimStart().length);
            range.setEnd(node, text.trimEnd().length);
            const rects = [...range.getClientRects()].filter(
              (rect) => rect.width > 0 && rect.height > 0
            );
            const first = rects.at(0);
            const last = rects.at(-1);
            if (first === undefined || last === undefined) continue;
            // Two text nodes side by side in one element draw one run of words (React writes
            // `P{priority}` as "P" and "1"): two runs meet only at an element's edge.
            if (before !== undefined && node.previousSibling !== before.node) {
              const gap = first.left - before.rect.right;
              const shared =
                Math.min(first.bottom, before.rect.bottom) - Math.max(first.top, before.rect.top);
              const oneLine = shared > Math.min(first.height, before.rect.height) / 2;
              // A space the words hold at a join, drawn as none: a flex item drops the white
              // space at its own edges, and below 80 rem under a finger every link and button
              // is one (`styles.css`). The card's byline lost the spaces between the key,
              // "asked" and the time on every surface (step 9's review, fix 2), the approval link
              // "spec.md, version22" and the Dashboard's control "Show the next five· 29 left"
              // (the triage's item 24). The words say there is a space there, so one must be
              // drawn - by the space itself, or by the gap the line gives its parts. The same
              // loss stands elsewhere on these surfaces (an approval's documents, a thread's
              // "N replies", a reply's own byline), each its own fix, so the rule reads these
              // parts until they are made.
              const held =
                parent.closest(`[data-ask-byline], ${glued}`) !== null &&
                (/\s$/u.test(before.text) || /^\s/u.test(text));
              if (oneLine && Math.abs(gap) < 2 && held) {
                report(
                  `"${before.text.trim().slice(-24)}" and "${text.trim().slice(0, 24)}" hold a space between them that is drawn ${gap.toFixed(1)} px wide: ${nameOf(parent)}`
                );
              } else if (
                oneLine &&
                Math.abs(gap) < 2 &&
                !spaced.test(before.text.slice(-1)) &&
                !spaced.test(text.charAt(0))
              ) {
                report(
                  `"${before.text.trim().slice(-24)}" and "${text.trim().slice(0, 24)}" drawn ${gap.toFixed(1)} px apart: ${nameOf(parent)}`
                );
              }
            }
            before = { node, rect: last, text };
          }
        }
      }

      if (check === "dots") {
        // The source line of each ask body and of an approval, each reply's byline and each
        // sidebar value. A body's source line and a reply's byline are the line that holds its
        // time; a body's own time stands outside the replies of its thread.
        const lines = new Set<Element>();
        for (const element of elements) {
          if (element.matches("[data-approval-source]")) lines.add(element);
          // A settled record's sentence, "Asked ‹age› · Answered by ‹who› ‹age›" or how it
          // closed: a line of the card's that holds ages and "·", which the readings below
          // passed over.
          if (element.matches("[data-ask-record-meta]")) lines.add(element);
          if (element.matches("[data-sidebar-row]") && element.lastElementChild !== null) {
            lines.add(element.lastElementChild);
          }
          if (element.matches("[data-reply], [data-ask-body]")) {
            const reply = element.matches("[data-reply]");
            const time = [...element.querySelectorAll("time")].find(
              (each) => reply || each.closest("[data-reply]") === null
            );
            const line = time?.closest("p, div");
            if (line !== null && line !== undefined && element.contains(line)) lines.add(line);
          }
        }
        for (const line of lines) {
          const characters: { character: string; rect: DOMRect }[] = [];
          const walker = document.createTreeWalker(line, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            const parent = node.parentElement;
            if (parent === null || parent.closest("svg") !== null || !drawn(parent)) continue;
            const text = node.textContent ?? "";
            for (let index = 0; index < text.length; index += 1) {
              if (text.charAt(index).trim() === "") continue;
              range.setStart(node, index);
              range.setEnd(node, index + 1);
              const rect = [...range.getClientRects()].find(
                (each) => each.width > 0 && each.height > 0
              );
              if (rect !== undefined) characters.push({ character: text.charAt(index), rect });
            }
          }
          // The line boxes: the characters whose middles stand within 6 px of each other.
          const boxes: { members: typeof characters; middle: number }[] = [];
          for (const each of characters) {
            const middle = each.rect.top + each.rect.height / 2;
            const box = boxes.find((candidate) => Math.abs(candidate.middle - middle) < 6);
            if (box === undefined) boxes.push({ members: [each], middle });
            else box.members.push(each);
          }
          boxes.sort((one, other) => one.middle - other.middle);
          for (const [index, { members }] of boxes.entries()) {
            members.sort((one, other) => one.rect.left - other.rect.left);
            if (members.at(0)?.character === "·") {
              report(`${nameOf(line)}: line ${index + 1} starts with "·"`);
            }
            if (members.at(-1)?.character === "·") {
              report(`${nameOf(line)}: line ${index + 1} ends with "·"`);
            }
          }
          // The ages read here are the card's, not the sidebar's exact-date values.
          if (line.closest("[data-ask-card]") === null) continue;
          // No age of the line breaks inside itself: "7 hours" over "ago" on a phone.
          for (const time of line.querySelectorAll("time")) {
            if (!drawn(time)) continue;
            range.selectNodeContents(time);
            const tops = new Set(
              [...range.getClientRects()]
                .filter((rect) => rect.width > 0 && rect.height > 0)
                .map((rect) => Math.round(rect.top))
            );
            if (tops.size > 1) report(`${nameOf(line)}: its age breaks over ${tops.size} lines`);
          }
        }
      }

      if (check === "overflow") {
        // The approval head's controls keep one row at a phone width. A host may draw
        // its issue or its snooze explanation below that row; those are not controls of it.
        if (document.documentElement.clientWidth < 768) {
          for (const head of document.querySelectorAll("[data-ask-card-head]")) {
            const kind = head.querySelector('[data-ask-kind="approval"]');
            if (kind === null || !drawn(kind)) continue;
            const row = [
              kind,
              ...head.querySelectorAll(
                "[data-ask-state], [data-ask-urgency], [data-ask-priority], [data-inbox-snooze], [data-ask-more]"
              ),
            ].filter(drawn);
            const top = kind.getBoundingClientRect().top;
            if (row.some((part) => Math.abs(part.getBoundingClientRect().top - top) > 1)) {
              report(`${nameOf(head)}: approval head controls occupy more than one row`);
            }
          }
        }
        // An open status trigger keeps its mark and chevron on one line and inside its
        // box. A closed status is a value without a button or chevron, so it is not read here.
        for (const trigger of document.querySelectorAll("[data-header-status] button")) {
          if (!drawn(trigger)) continue;
          const icons = [...trigger.querySelectorAll("svg")];
          if (icons.length !== 2) {
            report(
              `${nameOf(trigger)}: status trigger needs its mark and chevron, found ${icons.length}`
            );
            continue;
          }
          const [mark, chevron] = icons.map((icon) => icon.getBoundingClientRect());
          if (mark === undefined || chevron === undefined) continue;
          const box = trigger.getBoundingClientRect();
          const centered =
            Math.abs((mark.top + mark.bottom - chevron.top - chevron.bottom) / 2) <= 1;
          const contained = [mark, chevron].every(
            (icon) =>
              icon.left >= box.left - 1 &&
              icon.right <= box.right + 1 &&
              icon.top >= box.top - 1 &&
              icon.bottom <= box.bottom + 1
          );
          if (!centered || mark.right > chevron.left || !contained) {
            report(
              `${nameOf(trigger)}: status mark and chevron must share one centered line inside the trigger`
            );
          }
        }
        // The painted fragments of an inline code chip keep the card's content inset,
        // not just the viewport. A fragment's own side padding counts as paint.
        for (const code of document.querySelectorAll("[data-ask-card] .dispatch-markdown code")) {
          if (code.closest("pre") !== null || !drawn(code)) continue;
          const card = code.closest("[data-ask-card]");
          if (card === null) continue;
          const box = card.getBoundingClientRect();
          const pad = Number.parseFloat(getComputedStyle(code).getPropertyValue("--ask-card-pad"));
          if (!Number.isFinite(pad)) continue;
          for (const fragment of code.getClientRects()) {
            if (
              fragment.left < box.left + 1 + pad - 1 ||
              fragment.right > box.right - 1 - pad + 1
            ) {
              report(`${nameOf(code)}: inline code paints into the card's ${pad} px content inset`);
            }
          }
        }
        // How far right what an element draws reaches: its drawn children, their own drawn
        // content where they let it overflow, and its words. The scroll width counts a design
        // control's touch target too, an invisible `::after` of at least 44 by 44 px centred on
        // it (styles.css), which draws nothing, so the reach is read from what is drawn.
        const reach = (element: Element): number => {
          let right = Number.NEGATIVE_INFINITY;
          for (const child of element.childNodes) {
            if (child instanceof Element) {
              const contents = getComputedStyle(child).display === "contents";
              if (!contents && !drawn(child)) continue;
              if (!contents) right = Math.max(right, child.getBoundingClientRect().right);
              if (child instanceof SVGElement) continue;
              if (contents || getComputedStyle(child).overflowX === "visible") {
                right = Math.max(right, reach(child));
              }
            } else if (
              child.nodeType === Node.TEXT_NODE &&
              (child.textContent ?? "").trim() !== ""
            ) {
              range.selectNodeContents(child);
              for (const rect of range.getClientRects()) right = Math.max(right, rect.right);
            }
          }
          return right;
        };
        // A finger has no hover, so a tooltip gives a cut line back to nobody who reads with one:
        // under touch (`any-pointer: coarse`, the `iphone` project) a cut line gives its words to
        // assistive technology instead, in the accessibility tree of the row that holds it
        // (rule 4).
        const touch = matchMedia("(any-pointer: coarse)").matches;
        // What a screen reader says in place of the words an element holds: its label, where the
        // element is a control, a link, an image or a heading. Elsewhere - a list item, a
        // landmark, a group - a label names the part, and the words inside it are read too.
        const relabelled = [
          "a[href], button, input, select, textarea, summary, img, h1, h2, h3, h4, h5, h6",
          ...[
            "button",
            "checkbox",
            "heading",
            "img",
            "link",
            "menuitem",
            "menuitemcheckbox",
            "menuitemradio",
            "option",
            "radio",
            "switch",
            "tab",
            "treeitem",
          ].map((role) => `[role='${role}']`),
        ].join(", ");
        // The words of `node` in the accessibility tree: none under `aria-hidden` or in what is
        // not drawn at all, and an element's label where it stands in place of what it holds.
        const heard = (node: Node): string => {
          if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? "";
          if (!(node instanceof Element) || node.getAttribute("aria-hidden") === "true") return "";
          const { display, visibility } = getComputedStyle(node);
          if (display === "none" || visibility === "hidden") return "";
          const labelledBy = node.getAttribute("aria-labelledby");
          const label =
            labelledBy === null
              ? node.getAttribute("aria-label")
              : labelledBy
                  .split(/\s+/)
                  .map((id) => document.getElementById(id)?.textContent ?? "")
                  .join(" ");
          if (label !== null && label.trim() !== "" && node.matches(relabelled)) {
            return ` ${label} `;
          }
          return [...node.childNodes].map(heard).join("");
        };
        const rowParts = parts.join(", ");
        // Whether a cut line gives its whole words back to its reader: with a pointer as a
        // tooltip, on the line itself, around it, or on what it holds; under touch in the
        // accessibility tree of the row that holds it, wherever in that row they stand.
        const givenBack = (element: Element, words: string): boolean => {
          if (touch) {
            const row = element.closest(rowParts) ?? element.closest(roots) ?? element;
            return (
              row.closest("[aria-hidden='true']") === null &&
              heard(row).replace(/\s+/g, " ").includes(words)
            );
          }
          return [element.closest("[title]"), ...element.querySelectorAll("[title]")].some((each) =>
            (each?.getAttribute("title") ?? "").replace(/\s+/g, " ").includes(words)
          );
        };
        for (const element of elements) {
          if (element instanceof SVGElement || !drawn(element)) continue;
          if (element.scrollWidth - element.clientWidth <= 1) continue;
          const edge = element.getBoundingClientRect().left + element.clientLeft;
          const over = Math.round(reach(element) - (edge + element.clientWidth));
          if (over <= 1) continue;
          const style = getComputedStyle(element);
          // A cut line: it ends in "…", and gives its whole words back (rule 4).
          const words = (element.textContent ?? "").replace(/\s+/g, " ").trim();
          const cut =
            style.textOverflow === "ellipsis" && style.overflowX !== "visible" && words !== "";
          if (cut && givenBack(element, words)) continue;
          // A code block that scrolls in its own box (rule 10).
          const code = element.closest("pre");
          if (code !== null && ["auto", "scroll"].includes(getComputedStyle(code).overflowX)) {
            continue;
          }
          // A head row may lend its last control the 8 px optical margin of rule 1, no more.
          const last = [...element.querySelectorAll(controls)].filter(drawn).at(-1);
          if (over <= 8 && last !== undefined) {
            const lastRight = Math.max(last.getBoundingClientRect().right, reach(last));
            if (lastRight >= edge + element.clientWidth + over - 0.5) continue;
          }
          report(
            `${nameOf(element)}: draws ${over} px past its box ${element.clientWidth} px wide${
              cut && touch ? ", cut, with its words not in its row's accessibility tree" : ""
            }`
          );
        }
      }

      const found = [...counts].map(([line, count]) =>
        count === 1 ? line : `${line} (${count} times)`
      );
      return found.length > 40 ? [...found.slice(0, 40), `and ${found.length - 40} more`] : found;
    },
    {
      check,
      controls: CONTROLS,
      glued: GLUED_PARTS,
      listed: rows,
      markSize: MARK_SIZE,
      marks: MARKS,
      roomSteps: ROOM_STEPS,
      roots: AUDITED,
      scale: SCALE,
      shellBoxes: SHELL_BOXES,
      sizes: SIZES,
      typed: TYPED_PARTS,
    }
  );
}

/** The phone's Reply row of R1's seeds, on the Inbox list the overflow audit has just read with a
 *  finger at 390 px: its line one gives way in the name of the agent that replied, beside the
 *  issue's key, and a finger has no hover, so the name's tooltip shows nothing there. The seed
 *  lists that agent under a title too long for the line (`seedThreadRows`), since the compact
 *  row leaves a short one whole. The name ends in an ellipsis where it is cut, and the row gives
 *  the whole name to assistive technology: its accessibility tree holds it (rule 4). */
async function readCutAgentName(page: Page, reply: R1Seeds["reply"]): Promise<void> {
  const row = inboxRow(page, reply.rowId).filter({ visible: true }).first();
  await expect(row, "the phone Reply row is drawn").toBeVisible();
  const softly = expect.configure({ soft: true });
  const name = row.locator("[data-agent-name] [data-name-cut]").first();
  await softly
    .poll(
      () =>
        name.evaluate((run) => ({
          cut: run.scrollWidth > run.clientWidth,
          ending: getComputedStyle(run).textOverflow,
          words: (run.textContent ?? "").trim(),
        })),
      {
        message: `the phone Reply row at 390 px: the name "${reply.name}" is cut, and ends in an ellipsis`,
      }
    )
    .toEqual({ cut: true, ending: "ellipsis", words: reply.name });
  await softly
    .poll(() => row.ariaSnapshot(), {
      message: `the phone Reply row at 390 px: its accessibility tree holds the agent's whole name "${reply.name}"`,
    })
    .toContain(reply.name);
}

/** The script checks that read every element of the audited parts: c-quality's gap and text-size
 *  audits, and the four of the plan's "Part 5's script checks, all of them". */
const SCRIPT_CHECKS = [
  ["audit: every gap and padding is on the spacing scale", "spacing"],
  ["audit: every text size is one of the design language's", "type"],
  ["audit: every icon is 16 px", "icons"],
  ["audit: no two words are drawn with no space between them", "glued"],
  ["audit: no byline line starts or ends with a middle dot", "dots"],
  ["audit: no box's content runs past its own box", "overflow"],
] as const;

for (const width of WIDTHS) {
  // The audits at 390 px run on the phone project too, with touch (c-quality: "with touch at
  // 390 px").
  const tags = width === 390 ? " @phone" : "";
  test(`audit: every control's height is the design language's control height for its width at ${width}${tags}`, async ({
    page,
  }) => {
    // R1's fourteen surfaces and the Inbox's two more lists, each loaded and let go quiet before
    // it is read; the glue check's own two more are not among them (`Surface.glueOnly`).
    test.slow();
    const seeds = await seedR1Shapes();
    await at(page, width);
    const touch = test.info().project.use.hasTouch === true;
    for (const surface of surfaces(page, seeds)) {
      if (surface.glueOnly === true) continue;
      await settle(page, surface);
      const off = (await controlsOf(page, AUDITED_CONTROLS))
        .filter((control) =>
          control.mark
            ? control.width !== MARK_SIZE || control.height !== MARK_SIZE
            : control.height !== controlHeight(width)
        )
        .map((control) =>
          control.mark
            ? `${control.name}: ${control.width} by ${control.height} px`
            : `${control.name}: ${control.height} px`
        );
      expect
        .soft(
          off,
          `${surface.name} at ${width} px: controls not ${controlHeight(width)} px tall, and checkboxes and radios not ${MARK_SIZE} by ${MARK_SIZE} px`
        )
        .toEqual([]);
      // With touch, each control's hit target is read apart: at least 44 by 44 px.
      if (touch) {
        expect
          .soft(
            await hitTargetsOf(page, PRESSED_CONTROLS),
            `${surface.name} at ${width} px: presses beside a control that miss it`
          )
          .toEqual([]);
      }
    }
  });

  for (const [title, check] of SCRIPT_CHECKS) {
    test(`${title} at ${width}${tags}`, async ({ page }) => {
      // R1's fourteen surfaces and the Inbox's two more lists, and for the glue check its own two
      // more beside them, each loaded and let go quiet before it is read.
      test.slow();
      const seeds = await seedR1Shapes();
      await at(page, width);
      const touch = test.info().project.use.hasTouch === true;
      for (const surface of surfaces(page, seeds)) {
        if (surface.glueOnly === true && check !== "glued") continue;
        await settle(page, surface);
        expect
          .soft(
            await findings(page, check, surface.rows?.(width)),
            `${surface.name} at ${width} px`
          )
          .toEqual([]);
        // With touch, the phone Reply row's cut name is read apart on the list just read: its
        // way back is its row's accessibility tree, not a tooltip.
        if (check === "overflow" && width === 390 && touch && surface.name === INBOX_LIST) {
          await readCutAgentName(page, seeds.reply);
        }
      }
    });
  }

  // The control of the spacing check's one exemption (`SHELL_BOXES`). The new page's title, a box
  // of its header that carries neither of the shell's classes, given 14 px of its own - the
  // page's inset below 48rem, which the check leaves out where the shell sets it - as its left
  // padding and its left margin, is still found off the scale in both, and nothing else of the
  // page is.
  // SLOW(>=2s): a root issue and two children seeded, then the new page loaded and let go quiet.
  test(`audit: the spacing check leaves out the shell's inset and rail room and nothing else at ${width}${tags}`, async ({
    page,
  }) => {
    const key = await seedRootIssue();
    await at(page, width);
    await gotoIssuePage(page, `/issues/${key}?issue_page=new`);
    await page.waitForLoadState("networkidle");
    const title = page.locator("[data-issue-header] h1");
    await expect(title, "the new page's header draws one title").toHaveCount(1);
    expect(
      await title.evaluate(
        (element, shell) =>
          shell
            .map(({ className }) => className)
            .filter((className) =>
              className.split(" ").every((token) => element.classList.contains(token))
            ),
        SHELL_BOXES
      ),
      "the title carries a class of the shell's boxes, which the check leaves out"
    ).toEqual([]);
    await title.evaluate((element) => {
      element.style.paddingLeft = "14px";
      element.style.marginLeft = "14px";
    });
    expect(
      await findings(page, "spacing"),
      `the new issue page at ${width} px, its title given 14 px of left padding and margin`
    ).toEqual(
      ["paddingLeft", "marginLeft"].map((property) =>
        expect.stringMatching(new RegExp(`^h1\\b.* in \\[data-issue-header\\]: ${property} 14px$`))
      )
    );
  });

  test(`audit: no surface scrolls sideways at ${width}${tags}`, async ({ page }) => {
    // R1's fourteen surfaces and the Inbox's two more lists, each loaded and let go quiet before
    // it is read.
    test.slow();
    const seeds = await seedR1Shapes();
    await at(page, width);
    for (const surface of surfaces(page, seeds)) {
      if (surface.glueOnly === true) continue;
      await settle(page, surface);
      await assertFits(page);
    }
  });
}

test("the header failure to pin draws the word list sentence", async ({ page }) => {
  const key = await seedRootIssue();
  await at(page, 1440);
  await page.route(`**/api/v1/me/issues/${key}/state`, (route) =>
    route.request().method() === "PUT"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
      : route.continue()
  );
  await gotoIssuePage(page, `/issues/${key}?issue_page=new`);
  await page.getByRole("button", { name: CONTROL_LABELS.issue_actions }).first().click();
  await page.locator('button[data-issue-action="pin"]').first().click();
  await expect(page.getByText(STATE_LINES.header_pin_failed, { exact: true })).toBeVisible();
});

test("the header failure to update the issue draws the word list sentence", async ({ page }) => {
  const key = await seedRootIssue();
  await at(page, 1440);
  await page.route(`**/api/v1/issues/${key}`, (route) =>
    route.request().method() === "PATCH"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
      : route.continue()
  );
  await gotoIssuePage(page, `/issues/${key}?issue_page=new`);
  // A title's write, which the header says refused in its own line; a status pick alone rolls
  // back in its control instead.
  await page.getByRole("button", { name: CONTROL_LABELS.edit_title }).first().click();
  const title = page.getByRole("textbox", { name: "Issue title" });
  await title.fill("A title the server refuses");
  await title.press("Enter");
  await expect(page.getByText(STATE_LINES.header_update_failed, { exact: true })).toBeVisible();
});

// ---------------------------------------------------------------------------
// The inventory rows (the plan's "What Parts 1 and 2 hold that the builds touch"). R4: "No field,
// state, action, kind or place that Parts 1 and 2 hold is dropped." Each list of the plan is a
// row, and each member of it a test of its own, which seeds its own data and asserts the
// member's landmark or words inside the redesigned surface. A member the product does not draw
// yet fails its case: the rows stand before the builds that draw them (the plan's implementing
// round 1, step 1). A member the harness cannot seed has no case: the implementer's handoff
// names it, and the content reviewer reads it on the preview.
// ---------------------------------------------------------------------------

/** The widths the inventory reads: a desktop's, and a phone's, which carries `@phone`. */
const INVENTORY_WIDTHS = [1440, 390] as const;

/** The inventory's expectations: each soft, so a case names every member it misses, and each
 *  given `LANDMARK_WAIT`, since it reads a surface that has loaded and gone quiet. */
const soft = expect.configure({ soft: true, timeout: LANDMARK_WAIT });

/** How long a case waits for what a live event redraws: a write of the agent's, read back. */
const LIVE_WAIT = 15_000;

/** Where a card stands for the inventory: the Inbox's pane (its reading view below the pane's
 *  width), or the new issue page's Dashboard. */
type CardHost = "dashboard" | "inbox";

const CARD_HOSTS: readonly CardHost[] = ["inbox", "dashboard"];

const HOST_NAMES: Record<CardHost, string> = {
  dashboard: "the new page's Dashboard",
  inbox: "the Inbox pane",
};

/** Opens the card of `seed` in `host` at the window's width, waits until the page is quiet, and
 *  answers the card. The Inbox opens the row `rowId`: the ask's own, or `reply:<id>`, the Reply
 *  row of a settled ask the reader took part in. */
async function openCard(
  page: Page,
  host: CardHost,
  seed: OpenAskSeed,
  rowId = seed.askId
): Promise<Locator> {
  if (host === "inbox") {
    await openInboxAt(
      page,
      rowId,
      page
        .locator(
          `[data-inbox-reading-row="${rowId}"], [data-inbox-row="${rowId}"][data-inbox-selected="true"]`
        )
        .filter({ visible: true })
        .first()
    );
  } else {
    await gotoIssuePage(page, `/issues/${seed.issueKey}/dashboard?issue_page=new`);
  }
  await page.waitForLoadState("networkidle");
  return page.locator(`[data-ask-card="${seed.askId}"]`).filter({ visible: true }).first();
}

/** The card's head. Below 768 px the Inbox's reading view draws the card's own actions line as
 *  its head, the strip above it holding the kind mark and the title (R2's heights). */
function cardHead(card: Locator, host: CardHost, width: number): Locator {
  return card
    .locator(
      host === "inbox" && width < 768
        ? ":is([data-ask-card-head], [data-ask-card-actions])"
        : "[data-ask-card-head]"
    )
    .first();
}

/** Where a member that R2 put in a phone's strip or its More is looked for: below 768 px in the
 *  Inbox, the reading view around the card, which holds the strip; the card everywhere else. The
 *  plan's R2 heights kept the kind mark and the title in the strip, and Open page and the copy
 *  handles in the view's More. The view draws no More now, and its strip no kind mark, so inside
 *  the view the kind mark, Open page and the copy handles are found in the card's own frame head
 *  and its "⋯". */
function stripScope(page: Page, card: Locator, host: CardHost, width: number): Locator {
  return host === "inbox" && width < 768 ? readingView(page) : card;
}

/** Whether the card stands in its frame, with its head: the first thing each case asserts of a
 *  card. A card the surface does not draw is read no further, so its case names that, and not
 *  each member the missing card holds. */
async function framed(card: Locator, head: Locator, named: string): Promise<boolean> {
  await soft(card, `${named}: the card's frame, [data-ask-card]`).toBeVisible();
  // The soft read above waited for the card; this says whether that wait held, so a check that
  // failed leaves the rest of the surface unread rather than throwing here.
  if (!(await card.isVisible())) return false;
  await soft(head, `${named}: the card's head`).toBeVisible();
  return true;
}

/** What cuts `words` inside `root`: a line clamp, an ellipsis, or a box that clips what it holds,
 *  from the deepest element that holds them up to `root`. */
async function cutsOf(root: Locator, words: string): Promise<string[]> {
  return root.evaluate((element, wanted) => {
    const holder = [element, ...element.querySelectorAll("*")]
      .filter((each) => (each.textContent ?? "").includes(wanted))
      .at(-1);
    if (holder === undefined) return [`no element holds "${wanted}"`];
    const found: string[] = [];
    for (
      let node: Element | null = holder;
      node !== null && node !== element.parentElement;
      node = node.parentElement
    ) {
      const style = getComputedStyle(node);
      const tag = node.tagName.toLowerCase();
      if (style.webkitLineClamp !== "none" || style.textOverflow === "ellipsis") {
        found.push(`${tag} cuts it with a line clamp or an ellipsis`);
      }
      if (
        (style.overflowY !== "visible" && node.scrollHeight > node.clientHeight + 1) ||
        (style.overflowX !== "visible" && node.scrollWidth > node.clientWidth + 1)
      ) {
        found.push(
          `${tag} clips ${node.scrollWidth} by ${node.scrollHeight} px in ${node.clientWidth} by ${node.clientHeight}`
        );
      }
    }
    return found;
  }, words);
}

/** Whether `upper` stands above `lower` on the screen. */
async function above(upper: Locator, lower: Locator): Promise<boolean> {
  const [one, other] = [await upper.boundingBox(), await lower.boundingBox()];
  return one !== null && other !== null && one.y + one.height <= other.y + 1;
}

/** The thread's fold, while replies are folded behind it or after it opened. */
function foldOf(card: Locator): Locator {
  return card.getByRole("button", { name: /^Show (\d+ earlier repl|fewer repl)/ }).first();
}

// ---------------------------------------------------------------------------
// Row: "inventory: the card holds each field of Part 2" (design 9.2 rows 1 to 12, 9.3): each
// field of the plan's card-fields table on an open question with three replies, a settled one,
// an approval request and a decision block ask, in the Inbox pane and on the new page's
// Dashboard, at 1440 and 390 px.
// ---------------------------------------------------------------------------

/** A shape of the card that the field row reads (`seedCardShapes`). */
type CardShape = keyof CardShapes;

/** The word of each shape's kind, which its head names (design 9.2 row 1). */
const KIND_WORDS: Record<CardShape, string> = {
  anchored: ASK_KIND_WORDS.question,
  approval: ASK_KIND_WORDS.approval,
  decision: ASK_KIND_WORDS.decision,
  question: ASK_KIND_WORDS.question,
  settled: ASK_KIND_WORDS.question,
};

/** The shapes each field is read on (the plan's card-fields row). */
const SHAPES: readonly CardShape[] = ["question", "settled", "approval", "decision"];

/** The open ones: a settled ask draws its record in place of what answers it. */
const OPEN_SHAPES: readonly CardShape[] = ["question", "approval", "decision"];

interface FieldContext {
  readonly card: Locator;
  readonly host: CardHost;
  readonly named: string;
  readonly page: Page;
  /** Where the field is looked for: the card, or `stripScope` for a member R2 put in a phone's
   *  strip or its More (`CardField.strip`). */
  readonly scope: Locator;
  readonly seed: OpenAskSeed;
  readonly shape: CardShape;
  /** The width the inventory reads at: a member R2 moves below 768 px is read where it stands
   *  there (Assign to me, in the card's own "⋯"). */
  readonly width: number;
}

/** The record a settled ask draws where its answer stood, read in `root`: the option picked,
 *  marked; "Asked ‹t› · Answered by ‹who› ‹t›"; and Change answer. */
async function settledRecordWords(root: Locator, named: string): Promise<void> {
  await soft(
    root.locator('[data-selected="true"]', { hasText: OPTIONS[0] }).first(),
    `${named}: the option picked, marked`
  ).toContainText("✓");
  await soft(
    root.getByText(/Asked .+ · Answered by /).first(),
    `${named}: "Asked ‹t› · Answered by ‹who› ‹t›"`
  ).toBeVisible();
  await soft(
    root.getByRole("button", { exact: true, name: ASK_RECORD_WORDS.change_answer }),
    `${named}: Change answer`
  ).toBeVisible();
}

interface CardField {
  readonly name: string;
  readonly shapes: readonly CardShape[];
  /** The hosts that draw it; both where it names none. */
  readonly hosts?: readonly CardHost[];
  /** A member R2 put in a phone's strip or its More, outside the card (`stripScope`, which says
   *  where each stands now). */
  readonly strip?: boolean;
  readonly check: (context: FieldContext) => Promise<void>;
}

const CARD_FIELDS: readonly CardField[] = [
  {
    check: ({ named, scope, shape }) =>
      soft(scope.locator("[data-ask-kind]").first(), named).toContainText(KIND_WORDS[shape]),
    name: "the kind, with its mark",
    shapes: SHAPES,
    strip: true,
  },
  {
    check: ({ named, scope }) =>
      soft(scope.locator("[data-ask-urgency]").first(), named).toHaveAttribute(
        "aria-label",
        /^Urgency: (Blocking|High|Medium|Low)$/
      ),
    // The urgency stands while the ask is open: a settled one names its state in its place
    // (CR-5, row 22).
    name: "the urgency",
    shapes: OPEN_SHAPES,
  },
  {
    check: ({ named, scope }) =>
      soft(scope.locator("[data-ask-state]").first(), named).toHaveText(ASK_CARD_WORDS.answered),
    // What stands in the urgency's place once the ask is settled, and the one place the card
    // names the state (CR-1, row 22).
    name: "the state of a settled ask, in its head",
    shapes: ["settled"],
  },
  {
    check: async ({ host, named, page, scope, width }) => {
      const assign = scope.getByRole("button", { exact: true, name: "Assign to me" });
      // At 390 px in the Inbox the card's head is one 36 px line with no room for it, so it
      // stands in the card's own "⋯" menu (Verification v25); everywhere else it stands in the
      // head itself.
      if (host === "inbox" && width < 768) {
        const more = scope.locator("[data-ask-card-head] button[data-ask-more]").first();
        await soft(more, `${named}: the card's "⋯"`).toBeVisible();
        // The soft read above waited for the "⋯"; this says whether that wait held.
        if (!(await more.isVisible())) return;
        await more.click();
        await soft(assign, `${named}: in the card's "⋯" menu`).toBeVisible();
        await page.keyboard.press("Escape");
        return;
      }
      await soft(assign, named).toBeVisible();
    },
    name: "Assign to me, while nobody holds the issue",
    shapes: OPEN_SHAPES,
  },
  {
    check: ({ named, scope }) =>
      soft(scope.locator("[data-inbox-snooze]").first(), named).toBeVisible(),
    hosts: ["inbox"],
    name: "Snooze",
    shapes: OPEN_SHAPES,
  },
  {
    check: async ({ host, named, page, scope }) => {
      const more = scope.locator("[data-ask-card-head] button[data-ask-more]").first();
      await soft(more, `${named}: the control`).toBeVisible();
      // The soft read above waited for the control; this says whether that wait held.
      if (!(await more.isVisible())) return;
      await more.click();
      const menu = page.locator("[data-ask-more-menu]").filter({ visible: true }).first();
      await soft(menu, `${named}: its menu, opened by its press`).toBeVisible();
      // Open page is the Inbox's: on the issue's own page the card opens no page.
      if (host === "inbox") {
        await soft(
          menu.getByRole("link", { exact: true, name: "Open page" }),
          `${named}: Open page`
        ).toBeVisible();
      }
      await soft(
        menu.getByRole("button", { name: /^Copy reference/ }).first(),
        `${named}: Copy reference`
      ).toBeVisible();
      await page.keyboard.press("Escape");
    },
    name: "⋯, with Open page and Copy reference",
    shapes: SHAPES,
    strip: true,
  },
  {
    check: async ({ named, scope, seed }) => {
      const { title } = await getIssue(seed.issueKey);
      const unit = scope.locator(`[data-issue-unit="${seed.issueKey}"]`).first();
      await soft(unit, named).toBeVisible();
      await soft(unit.locator("[data-status-icon]"), `${named}: its status icon`).toBeVisible();
      await soft(unit, `${named}: its key`).toContainText(seed.issueKey);
      await soft(unit, `${named}: its title`).toContainText(title.slice(0, 40));
    },
    hosts: ["inbox"],
    name: "the issue as one unit, in the Inbox's hosts",
    shapes: SHAPES,
    strip: true,
  },
  {
    check: async ({ named, page, scope }) => {
      const priority = scope.locator("[data-ask-priority]").first();
      await soft(priority, named).toBeVisible();
      // The pick is the shared list's single pick since #3729: its options stand in the panel
      // its trigger opens, where a native menu's `option` elements stood.
      const trigger = priority.getByRole("button").first();
      await trigger.click();
      await soft(
        listOf(trigger).getByRole("option", { name: "Unset" }),
        `${named}: the list it opens holds Unset`
      ).toHaveCount(1);
      await page.keyboard.press("Escape");
    },
    name: "the priority, the control that changes it",
    shapes: SHAPES,
  },
  {
    // The byline, read part by part in its own marks: the asker's name in `[data-byline-asker]`,
    // the word "asked" alone in `[data-byline-asked]` (after the dot it draws hidden from a
    // screen reader), and in `[data-byline-time]` a `time` whose `datetime` is a date. Each seed
    // is asked by a session with no title, which acts for nobody, so the name is the word for
    // an agent nothing names: the card's own in the Inbox (`AskAgent`'s `unnamedAs`), the page's
    // inside the new page's `NoTooltips` (`drawnSessionName`). The marks are read, and not the
    // line's text, because they stand side by side with no space between them: the line's text
    // runs "An agent·askedjust now", where a pattern for the word "asked" finds no word.
    check: async ({ host, named, page, scope }) => {
      const asker =
        host === "dashboard" ? CONTROL_LABELS.unnamed_author : ASK_CARD_WORDS.unnamed_agent;
      const byline = scope
        .locator("[data-ask-byline]")
        .filter({ visible: true })
        .filter({ has: page.locator("[data-byline-asker]").getByText(asker, { exact: true }) })
        .filter({
          has: page.locator("[data-byline-asked]", {
            hasText: new RegExp(`^\\W*${ASK_LINE_WORDS.asked}$`),
          }),
        })
        .filter({ has: page.locator('[data-byline-time] time[datetime]:not([datetime=""])') })
        .first();
      await soft(byline, named).toBeVisible();
      // The soft read above waited for the byline; this says whether that wait held.
      if (!(await byline.isVisible())) return;
      const at = await byline.locator("[data-byline-time] time").first().getAttribute("datetime");
      expect.soft(Date.parse(at ?? ""), `${named}: its time's datetime, a date`).not.toBeNaN();
    },
    name: "who asked, for whom, and when",
    shapes: SHAPES,
  },
  {
    check: async ({ card, named, seed }) => {
      const { question } = (await getAsk(seed.askId)).ask;
      const words = (question.split("\n")[0] ?? "").slice(0, 60);
      await soft(card, named).toContainText(words);
      // The soft read above waited for the words; this says whether that wait held.
      if (!((await card.textContent()) ?? "").includes(words)) return;
      expect.soft(await cutsOf(card, words), `${named}: nothing cuts it`).toEqual([]);
    },
    name: "the question, whole",
    shapes: SHAPES,
  },
  {
    check: async ({ named, scope, seed, shape }) => {
      if (shape === "anchored") {
        await soft(
          scope.locator("blockquote", { hasText: ANCHOR_QUOTE }).first(),
          `${named}: the quote`
        ).toBeVisible();
        await soft(
          scope
            .locator(`a[href*="/issues/${seed.issueKey}/spec"]`)
            .filter({ visible: true })
            .first(),
          `${named}: its document's link`
        ).toBeVisible();
      } else if (shape === "decision") {
        await soft(
          scope.getByRole("link", { exact: true, name: ASK_LINK_WORDS.open_in_document }),
          named
        ).toBeVisible();
      } else {
        await soft(scope, `${named}: the document and the version it covers`).toContainText(
          /spec\.md(,? version | v)2/
        );
      }
    },
    name: "what it is about",
    shapes: ["anchored", "decision", "approval"],
  },
  {
    check: async ({ named, scope }) => {
      // Each shape's thread holds three replies (`seedCardShapes`).
      await soft(
        scope.locator("[data-thread-head]").first(),
        `${named}: "3 replies"`
      ).toContainText("3 replies");
      await soft(
        scope.locator("[data-thread-order]").first(),
        `${named}: the order control`
      ).toBeVisible();
      await soft(scope.locator("[data-reply]").first(), `${named}: a reply`).toBeVisible();
      // The two newest show, and an unread one beyond them too; what is left folds (design 9.2
      // row 8a), so either all three show, or two do under the fold.
      const shown = await scope.locator("[data-reply]").count();
      const folded = await scope.getByRole("button", { name: /^Show 1 earlier reply/ }).count();
      expect
        .soft(
          shown === 3 || (shown === 2 && folded === 1),
          `${named}: the fold, with ${shown} replies shown`
        )
        .toBe(true);
      await soft(
        scope.locator("[data-reply]:not(:has(time))"),
        `${named}: each reply's byline`
      ).toHaveCount(0);
    },
    name: "the thread",
    shapes: SHAPES,
  },
  {
    // Each open shape waits on the reader, and nobody handed it on. The accepted card at
    // `d49eae81` draws no own-turn line or "Asked of", and hands the question on from its menu
    // (`AskTurnLine`, `useAskCardMenu`).
    check: ({ named, page, scope, seed }) =>
      expectTurnLine(page, scope, seed.askId, OWN_TURN, named, soft),
    name: "no turn line on the reader's own turn, and Hand on in the card's menu",
    shapes: OPEN_SHAPES,
  },
  {
    // An approval request's Approve and Request changes, with no Other. A question's options,
    // Other and the box, and its answer line on each side of a pick: the split action asks back
    // until an option is picked, so before the pick the card draws no Answer, one Ask back and
    // one Decline to answer, and after a pick of its first option, which sends nothing, Answer,
    // Ask back and Decline to answer. A pick is the ask's draft, which the tab keeps for every
    // card of the ask (`inbox/answer-drafts.ts`), and no press takes back the pick of a single
    // choice: the first host a case opens each ask in (`CARD_HOSTS`) reads the card before the
    // pick, and the host read after it draws the pick made there.
    check: async ({ host, named, page, scope, seed, shape }) => {
      const button = (name: string) => scope.getByRole("button", { exact: true, name }).first();
      if (shape === "approval") {
        for (const name of ["Approve", "Request changes"]) {
          await soft(button(name), `${named}: ${name}`).toBeVisible();
        }
        await soft(
          scope.getByText(ASK_FORM_WORDS.other, { exact: true }),
          `${named}: no Other on an approval`
        ).toHaveCount(0);
      } else {
        await soft(scope.locator("[data-ask-option]"), `${named}: the options`).toHaveCount(2);
        await soft(
          scope.getByText(ASK_FORM_WORDS.other, { exact: true }).first(),
          `${named}: Other`
        ).toBeVisible();
        await soft(scope.locator("[data-ask-answer]").first(), `${named}: the box`).toBeVisible();
        if (host === CARD_HOSTS[0]) await expectNoAnswerBeforePick(scope, named, soft);
        await pickFirstOption(page, scope, seed.askId, named, soft);
        for (const name of [
          ASK_FORM_WORDS.answer,
          ASK_FORM_WORDS.ask_back,
          ASK_DECLINE_WORDS.decline,
        ]) {
          await soft(button(name), `${named}: ${name}`).toBeVisible();
        }
      }
      await soft(
        scope.getByRole("button", { name: /^Reaches \d+/ }).first(),
        `${named}: Reaches N`
      ).toBeVisible();
    },
    name: "the answer controls",
    shapes: OPEN_SHAPES,
  },
  {
    check: ({ named, scope }) =>
      // "Referenced by (N)", the count in brackets, a quiet control in the ink (the design's
      // 9.2 row 11; step 9's review, fix 29; CR-6, row 22).
      soft(scope.getByRole("button", { name: /^Referenced by \(1\)$/ }), named).toBeVisible(),
    name: "Referenced by",
    shapes: ["question"],
  },
  {
    check: ({ named, scope }) => settledRecordWords(scope, named),
    name: "a settled ask's record",
    shapes: ["settled"],
  },
];

for (const field of CARD_FIELDS) {
  for (const width of INVENTORY_WIDTHS) {
    const tags = width === 390 ? " @phone" : "";
    test(`inventory: the card holds each field of Part 2: ${field.name} at ${width}${tags}`, async ({
      page,
    }) => {
      // Five asks seeded, and each opened in up to two hosts, each let go quiet before it is
      // read.
      test.slow();
      const seeds = await seedCardShapes();
      await at(page, width);
      // The settled ask's thread is unread, and the Dashboard lists only unread threads: the
      // Inbox, read first, marks it read once it has been on screen for a second, so the read
      // marks are held and the Dashboard read after it still holds the thread's card.
      await holdReadMarks(page);
      for (const host of field.hosts ?? CARD_HOSTS) {
        for (const shape of field.shapes) {
          const seed = seeds[shape];
          const named = `${field.name}: the ${shape} ask in ${HOST_NAMES[host]} at ${width} px`;
          const card = await openCard(
            page,
            host,
            seed,
            shape === "settled" ? replyRowId(seed.askId) : seed.askId
          );
          if (!(await framed(card, cardHead(card, host, width), named))) continue;
          const scope = field.strip === true ? stripScope(page, card, host, width) : card;
          await field.check({ card, host, named, page, scope, seed, shape, width });
        }
      }
    });
  }
}

// ---------------------------------------------------------------------------
// Row: "inventory: the card draws each of its states in its frame" (design 9.5): each state of
// the plan's card-states table, seeded by `seedCardState`, in the Inbox pane, or on the new
// page's Dashboard for a settled ask, at 1440 and 390 px; each asserts the card's head and the
// state's words of design 9.2 and 9.5 inside the card.
// ---------------------------------------------------------------------------

interface StateContext {
  readonly card: Locator;
  readonly named: string;
  readonly page: Page;
  readonly seed: CardStateSeed;
  /** Where a member R2 puts in a phone's strip is looked for (`stripScope`). */
  readonly strip: Locator;
  readonly width: number;
}

interface StateCase {
  /** What the case sets up before its card opens: the clock a write's deadline is read by. */
  readonly prepare?: (page: Page) => Promise<void>;
  readonly words: (context: StateContext) => Promise<void>;
}

/** Picks the question's first option and presses Answer. */
async function answerFirstOption(card: Locator): Promise<void> {
  await card.getByText(OPTIONS[0], { exact: true }).first().click();
  await card.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }).click();
}

/** The answer route of the ask `seed`, which a case holds or refuses. */
function answerRoute(seed: OpenAskSeed): string {
  return `**/api/v1/asks/${seed.askId}/answer`;
}

/** Dispatch's refusal of an approval for the form of The Spec, as a SPEC_FORM body carries it. */
const SPEC_FORM_FINDING = "The ledger's first statement names no requirement it serves.";
const SPEC_FORM_REFUSAL = `Dispatch refused this approval, because 1 text breaks the form of The Spec.\n- ${SPEC_FORM_FINDING}`;

/** The words of a kind in the card's head (design 9.2 row 1). */
function kindCase(word: string): StateCase {
  return {
    words: ({ named, strip }) =>
      soft(strip.locator("[data-ask-kind]").first(), named).toContainText(word),
  };
}

/** How many replies a thread state's card says it holds, and how many it draws. */
function threadCase(count: number, drawn: number, fold: RegExp | null): StateCase {
  return {
    words: async ({ card, named }) => {
      await soft(
        card.locator("[data-thread-head]").first(),
        `${named}: "${count} ${count === 1 ? "reply" : "replies"}"`
      ).toContainText(`${count} ${count === 1 ? "reply" : "replies"}`);
      await soft(card.locator("[data-reply]"), `${named}: the replies drawn`).toHaveCount(drawn);
      if (fold === null) {
        await soft(foldOf(card), `${named}: no fold`).toHaveCount(0);
      } else {
        await soft(foldOf(card), `${named}: the fold`).toHaveText(fold);
      }
    },
  };
}

const CARD_STATE_CASES: Record<CardCase, StateCase> = {
  "waiting on you": {
    // The reader's own turn has no turn line or "Asked of", and Hand on stays in the menu
    // (`AskTurnLine`, `useAskCardMenu`, as the accepted card at `d49eae81` draws them).
    words: ({ card, named, page, seed }) =>
      expectTurnLine(page, card, seed.askId, OWN_TURN, named, soft),
  },
  "waiting on an agent": {
    words: async ({ card, named }) => {
      await soft(card, `${named}: "Waiting on ‹agent›"`).toContainText(/Waiting on (?!you\b)\S/);
      await soft(card.getByText(/^Asked of\b/), `${named}: no "Asked of"`).toHaveCount(0);
    },
  },
  "waiting on another person": {
    words: ({ card, named }) => soft(card, named).toContainText("Waiting on bob"),
  },
  "handed on": {
    // Read by bob, whom alice handed it to: his own turn, so the line names who handed it on and
    // when alone, with no turn label (`AskTurnLine`, as the card accepted at `d49eae81` draws it).
    words: ({ card, named, page, seed }) =>
      expectTurnLine(page, card, seed.askId, { handedOnBy: "alice", label: null }, named, soft),
  },
  "snoozed for a time": {
    // On a phone the head's first line holds the clock alone, so a line of its own says it.
    words: ({ card, named, width }) =>
      soft(
        card.getByText(width < 768 ? /^Snoozed: back in / : /^Back /).first(),
        named
      ).toBeVisible(),
  },
  "snoozed until cleared": {
    words: ({ card, named }) =>
      soft(
        card.getByText(ASK_SNOOZE_WORDS.until_cleared, { exact: true }).first(),
        named
      ).toBeVisible(),
  },
  sending: {
    words: async ({ card, named, page, seed }) => {
      const held = Promise.withResolvers<void>();
      await page.route(answerRoute(seed), async (route) => {
        await held.promise;
        await route.continue().catch(() => undefined);
      });
      try {
        await answerFirstOption(card);
        await soft(card, `${named}: "Answering…"`).toContainText(ASK_FORM_WORDS.answering);
      } finally {
        held.resolve();
      }
    },
  },
  "refused, the question changed": {
    words: async ({ card, named, page, seed }) => {
      await page.route(answerRoute(seed), (route) =>
        route.fulfill({
          json: { code: "ASK_EDITED", error: "The question changed since it was read." },
          status: 409,
        })
      );
      await answerFirstOption(card);
      await soft(card, named).toContainText(ASK_FORM_WORDS.changed);
    },
  },
  "refused, the ask closed": {
    // The agent closes the question while the reader's answer is on its way, so the press is
    // made on the open card and Dispatch refuses it as closed.
    words: async ({ card, named, page, seed }) => {
      await page.route(answerRoute(seed), async (route) => {
        await retractAsk(seed.askId);
        await route.continue().catch(() => undefined);
      });
      await answerFirstOption(card);
      await soft(card, `${named}: the refusal`).toContainText(
        "This ask was closed, so your answer was not saved.",
        { timeout: LIVE_WAIT }
      );
      await soft(card, `${named}: the record says how it closed`).toContainText(
        ASK_SHARED_WORDS.resolution.retracted,
        { timeout: LIVE_WAIT }
      );
    },
  },
  "a stopped write": {
    // The write's deadline is read by the page's clock, which the case moves past it.
    prepare: (page) => page.clock.install(),
    words: async ({ card, named, page, seed }) => {
      await page.route(answerRoute(seed), (route) => route.abort("failed"));
      await answerFirstOption(card);
      await page.clock.fastForward(SEND_DEADLINE_MS + 1);
      const stop = pendingWrites(page)
        .getByRole("button", { exact: true, name: "Stop trying" })
        .first();
      await soft(stop, `${named}: the shell's Stop trying`).toBeVisible({ timeout: LIVE_WAIT });
      // The soft read above waited for Stop trying; this says whether that wait held.
      if (!(await stop.isVisible())) return;
      await stop.click();
      await soft(card, `${named}: the stopped write's words`).toContainText(
        "Dispatch has not confirmed your answer: it may have been saved."
      );
      await soft(
        card.getByRole("button", { exact: true, name: "Retry" }).first(),
        `${named}: Retry`
      ).toBeVisible();
    },
  },
  "the unsent answer": {
    words: async ({ card, named, seed }) => {
      const text = "Hold until the vendor's offers settle next week.";
      await card.locator("[data-ask-answer]").first().fill(text);
      await retractAsk(seed.askId);
      await soft(card, `${named}: why it was not sent`).toContainText(
        ASK_CARD_WORDS.unsent_answer,
        { timeout: LIVE_WAIT }
      );
      await soft(card, `${named}: the reader's words`).toContainText(text);
    },
  },
  answered: {
    words: ({ card, named }) => settledRecordWords(card, named),
  },
  "answered and changed": {
    words: async ({ card, named }) => {
      await soft(card, `${named}: "Changed ‹t›"`).toContainText(ASK_RECORD_WORDS.changed);
      await soft(
        card.getByRole("button", { name: ASK_RECORD_WORDS.earlier_answer }),
        `${named}: the earlier answer, one press away`
      ).toBeVisible();
    },
  },
  // Each settled state stands once, in the card's head (`[data-ask-state]`), and the body says
  // how it closed in words: the record draws no badge of its own (CR-1 and CR-3, row 22).
  declined: {
    words: async ({ card, named }) => {
      await soft(
        card.locator("[data-ask-state]").first(),
        `${named}: its state, in the head`
      ).toHaveText(ASK_SHARED_WORDS.resolution.declined);
      await soft(card, `${named}: the note, whole`).toContainText(SETTLED_WORDS.declined);
    },
  },
  retracted: {
    words: async ({ card, named }) => {
      await soft(
        card.locator("[data-ask-state]").first(),
        `${named}: its state, in the head`
      ).toHaveText(ASK_SHARED_WORDS.resolution.retracted);
      await soft(card, `${named}: "Retracted by ‹agent›"`).toContainText(/Retracted by \S/);
      await soft(card, `${named}: the reason, whole`).toContainText(SETTLED_WORDS.retracted);
    },
  },
  "resolved with a reason": {
    words: async ({ card, named }) => {
      await soft(
        card.locator("[data-ask-state]").first(),
        `${named}: its state, in the head`
      ).toHaveText(ASK_SHARED_WORDS.resolution.resolved);
      await soft(card, `${named}: "Resolved by ‹agent›"`).toContainText(/Resolved by \S/);
      await soft(card, `${named}: the reason, whole`).toContainText(SETTLED_WORDS.resolved);
    },
  },
  withdrawn: {
    words: async ({ card, named }) => {
      await soft(
        card.locator("[data-ask-state]").first(),
        `${named}: its state, in the head`
      ).toHaveText(ASK_SHARED_WORDS.resolution.withdrawn);
      await soft(card, `${named}: "Withdrawn when ‹who› closed the issue"`).toContainText(
        /Withdrawn when \S.* closed the issue/
      );
    },
  },
  "approval awaiting": {
    words: async ({ card, named, strip }) => {
      await soft(strip.locator("[data-ask-kind]").first(), `${named}: the kind`).toContainText(
        ASK_KIND_WORDS.approval
      );
      await soft(card, `${named}: "Awaiting approval"`).toContainText("Awaiting approval");
    },
  },
  // The triage's item 17 (CIA 5, VIA 18, BLOCKING): an answered approval drew "Awaiting
  // approval" with a live Approve and an outlined Request changes while its own head read
  // "Answered" (`dashboard-6366-new-1440x900-whole-13.png`). A settled request's record stands
  // in place of the controls (the design's Part 2, 9.2 row 12 and 9.6 rows 2 and 5; 21.2
  // rule 8).
  "approval approved": {
    words: async ({ card, named }) => {
      await soft(card, named).toContainText(/Approved v1(?!\d)/);
      await soft(
        card,
        `${named}: nothing says the request still awaits the reader`
      ).not.toContainText("Awaiting approval");
      for (const act of ["Approve", "Request changes"]) {
        await soft(
          card.getByRole("button", { exact: true, name: act }),
          `${named}: the answered request draws no live ${act}`
        ).toHaveCount(0);
      }
    },
  },
  "approval changes requested": {
    words: ({ card, named }) => soft(card, named).toContainText("Changes requested"),
  },
  "approval changed since": {
    words: async ({ card, named }) => {
      await soft(card, named).toContainText(/Approved v1 · changed since/);
      await soft(
        card.getByRole("button", { name: /^Approve v2$/ }),
        `${named}: Approve v2`
      ).toBeVisible();
    },
  },
  // A version written since a request moves the open request to that version (the server's
  // `docs.MoveApprovalAsk`), and the card draws it as the request it now is: its documents name
  // that version, and Approve answers it. The design's Part 2, 9.6 row 5 draws it as a request
  // back with its agent instead, with no Approve; the card keeps the server's behaviour, so neither
  // "Back with the agent" nor "Nothing waits on you" stands beside a working Approve.
  "approval moved": {
    words: async ({ card, named }) => {
      const moved = card
        .locator("[data-request-document]")
        .filter({ hasText: "verification.md" })
        .first();
      await soft(
        moved,
        `${named}: the Verification document at the version written since`
      ).toContainText("verification.md v2");
      // The state stands once: the chip over the line says the request awaits the reader, and
      // the line names the document and the version it covers (the design's Part 2, 9.6 row
      // 2; step 9's review, fix 21).
      await soft(
        card.locator("[data-approval-state]").first(),
        `${named}: that version awaits the reader`
      ).toContainText("Awaiting approval");
      await soft(
        card.getByRole("button", { exact: true, name: "Approve" }).first(),
        `${named}: Approve`
      ).toBeVisible();
      await soft(card, `${named}: no request back with its agent`).not.toContainText(
        "Back with the agent"
      );
      await soft(card, `${named}: nothing says that nothing waits on the reader`).not.toContainText(
        "Nothing waits on you"
      );
    },
  },
  "approval refused with findings": {
    words: async ({ card, named, page, seed }) => {
      await page.route(answerRoute(seed), (route) =>
        route.fulfill({
          json: {
            changes_reason: SPEC_FORM_FINDING,
            code: "SPEC_FORM",
            error: SPEC_FORM_REFUSAL,
            refusal: SPEC_FORM_REFUSAL,
          },
          status: 409,
        })
      );
      const approve = card.getByRole("button", { exact: true, name: "Approve" }).first();
      await soft(approve, `${named}: Approve`).toBeVisible();
      // The soft read above waited for Approve; this says whether that wait held.
      if (!(await approve.isVisible())) return;
      await approve.click();
      await soft(card, `${named}: the findings`).toContainText(SPEC_FORM_FINDING);
      await soft(card, `${named}: the next step`).toContainText(
        "To send these findings to the author, choose Send request for changes."
      );
      await soft(
        card.getByRole("button", { exact: true, name: "Send request for changes" }),
        `${named}: Send request for changes`
      ).toBeVisible();
    },
  },
  "a question": kindCase(ASK_KIND_WORDS.question),
  "an approval request": kindCase(ASK_KIND_WORDS.approval),
  "a decision block ask": kindCase(ASK_KIND_WORDS.decision),
  "no replies": {
    words: async ({ card, named }) => {
      await soft(card.locator("[data-reply]"), `${named}: no reply`).toHaveCount(0);
      await soft(card.locator("[data-thread-head]"), `${named}: no thread head`).toHaveCount(0);
    },
  },
  "one reply": threadCase(1, 1, null),
  "two replies": threadCase(2, 2, null),
  "more than two, folded": threadCase(5, 2, /^Show 3 earlier replies$/),
  "folded with an unread reply": threadCase(8, 5, /^Show \d+ earlier replies \(\d+ new\)$/),
  opened: {
    words: async ({ card, named }) => {
      const fold = foldOf(card);
      await soft(fold, `${named}: the fold`).toBeVisible();
      // The soft read above waited for the fold; this says whether that wait held.
      if (!(await fold.isVisible())) return;
      await fold.click();
      await soft(card.locator("[data-reply]"), `${named}: every reply`).toHaveCount(5);
      await soft(fold, `${named}: "Show fewer replies"`).toHaveText(/^Show fewer replies$/);
    },
  },
  "oldest first": {
    words: async ({ card, named }) => {
      const replies = card.locator("[data-reply]");
      await soft(card.locator("[data-thread-order]").first(), `${named}: the order`).toHaveText(
        /Oldest first/
      );
      await soft(replies.first(), `${named}: the older reply first`).toContainText("Reply 4:");
      await soft(replies.last(), `${named}: the newest reply last`).toContainText("Reply 5:");
      expect
        .soft(
          await above(foldOf(card), replies.first()),
          `${named}: the fold under the thread's head`
        )
        .toBe(true);
    },
  },
  "newest first": {
    words: async ({ card, named }) => {
      const order = card.locator("[data-thread-order]").first();
      const replies = card.locator("[data-reply]");
      await soft(order, `${named}: the order control`).toBeVisible();
      // The soft read above waited for the order control; this says whether that wait held.
      if (!(await order.isVisible())) return;
      await order.click();
      await soft(order, `${named}: the order`).toHaveText(/Newest first/);
      await soft(replies.first(), `${named}: the newest reply first`).toContainText("Reply 5:");
      expect
        .soft(await above(replies.last(), foldOf(card)), `${named}: the fold at the end`)
        .toBe(true);
    },
  },
  "a short question": {
    words: async ({ card, named }) => {
      await soft(card, `${named}: the question, whole`).toContainText(SHORT_QUESTION);
      await soft(card.locator("[data-ask-option]"), `${named}: no option`).toHaveCount(0);
      await soft(
        card.locator("[data-ask-answer]").first(),
        `${named}: the answer box alone`
      ).toBeVisible();
    },
  },
  "eight options": {
    words: async ({ card, named }) => {
      await soft(card.locator("[data-ask-option]"), `${named}: eight options`).toHaveCount(8);
      await soft(
        card.getByText(ASK_FORM_WORDS.other, { exact: true }).first(),
        `${named}: Other`
      ).toBeVisible();
    },
  },
  "a 1,000-character issue title": {
    words: async ({ named, page, seed, strip }) => {
      const unit = strip.locator(`[data-issue-unit="${seed.issueKey}"]`).first();
      await soft(unit, `${named}: the issue as one unit`).toBeVisible();
      // The soft read above waited for the issue unit; this says whether that wait held.
      if (!(await unit.isVisible())) return;
      await soft(unit, `${named}: the whole title is its tooltip`).toHaveAttribute(
        "title",
        `${seed.issueKey} ${LONG_TITLE}`
      );
      const box = await unit.boundingBox();
      expect
        .soft((box?.x ?? 0) + (box?.width ?? 0), `${named}: the unit stands in the window`)
        .toBeLessThanOrEqual((page.viewportSize()?.width ?? 0) + 1);
    },
  },
  "a session with no title": {
    words: async ({ card, named, seed }) => {
      await soft(card, `${named}: named "An agent"`).toContainText("An agent");
      if (seed.session !== undefined) {
        await soft(card, `${named}: never named by its id`).not.toContainText(
          seed.session.slice(0, 8)
        );
      }
    },
  },
  "a project-document ask": {
    words: async ({ named, seed, strip }) => {
      const head = strip.locator("[data-ask-card-head], [data-inbox-reading-bar]").first();
      for (const words of [
        seed.document?.project ?? "",
        seed.document?.name ?? "",
        "Project document",
      ]) {
        await soft(head, `${named}: "${words}"`).toContainText(words);
      }
    },
  },
};

/** One test of the card-states row for `name` at each inventory width. */
function cardStateTests(name: CardStateName): void {
  for (const width of INVENTORY_WIDTHS) {
    const tags = width === 390 ? " @phone" : "";
    test(`inventory: the card draws each of its states in its frame: ${name} at ${width}${tags}`, async ({
      page,
    }) => {
      // Up to eight asks seeded, and each opened, acted on and let go quiet before it is read.
      test.slow();
      const seeds = await seedCardState(name);
      await at(page, width);
      for (const seed of seeds) {
        const state = CARD_STATE_CASES[seed.state];
        await state.prepare?.(page);
        const named = `${seed.state} in ${HOST_NAMES[seed.host]} at ${width} px`;
        const card = await openCard(page, seed.host, seed, seed.rowId);
        if (!(await framed(card, cardHead(card, seed.host, width), named))) continue;
        await state.words({
          card,
          named,
          page,
          seed,
          strip: stripScope(page, card, seed.host, width),
          width,
        });
      }
    });
  }
}

for (const name of CARD_STATES) {
  if (name === "handed on") continue;
  cardStateTests(name);
}

test.describe(() => {
  // A question handed on is read by the person it went to.
  test.use({ signedIn: "bob" });
  cardStateTests("handed on");
});

// ---------------------------------------------------------------------------
// Row: "inventory: the header and the sidebar hold each field and state of Part 2" (design 11.1,
// 11.2, 11.6): each member of the plan's header table, seeded by `seedHeaderState`, on today's
// page and the new page, at 1440 and 390 px. Its last member, a refused write, is held by the two
// word-list rows above: "the header failure to pin draws the word list sentence" and "the header
// failure to update the issue draws the word list sentence".
// ---------------------------------------------------------------------------

/** The sidebar's groups and each group's fields, in the design's order (Part 2, 11.2); each group
 *  shows even when its values are empty. History is the new page's: on today's page the Activity
 *  tab keeps it. */
const SIDEBAR_FIELDS: readonly (readonly [string, readonly string[]])[] = [
  ["People", ["Assignee", "Claimed by", "Messages go to", "Collaborators"]],
  ["Labels", []],
  [
    "Where it sits",
    // The day the issue is due stands beside the children's progress; `main` drew it in the
    // Details panel this sidebar stands in place of.
    ["Advances", "Children", "All under it", "Due date", "Checklist", "Blocked by", "Blocks"],
  ],
  ["Review", []],
  ["Code", ["Pull requests", "Links", "Repository", "Components", "Files and documents"]],
  ["About", ["Opened by", "Updated"]],
  ["History", []],
];

interface HeaderContext {
  readonly header: Locator;
  readonly named: string;
  readonly newPage: boolean;
  readonly page: Page;
  readonly seed: HeaderStateSeed;
  readonly sidebar: Locator;
  readonly width: number;
}

/** The header's one pull request (design 11.1 row 5), as it is drawn: at 760 px and below the
 *  header draws it after the title, its copy in the state line hidden. */
function pullOf(header: Locator): Locator {
  return header.locator("[data-header-pull-request]").filter({ visible: true }).first();
}

/** The header's pull request's state word ("Open", "Merged"), drawn on its own beside the
 *  number and the title. */
function stateOf(header: Locator, words: RegExp): Locator {
  return pullOf(header).getByText(words).first();
}

/** The header's tree: the line that ends in the issue's key and the control that copies it,
 *  whose direct child that control is. Today's page names it a navigation, "Tree"; the new
 *  page draws it as a line of the header with no name. */
function treeOf(header: Locator): Locator {
  return header.locator(":is(nav, div):has(> [data-copy-ref])").first();
}

/** The chevron that says a control opens a list (`ChevronDownIcon`), found by its one path. */
const CHEVRON_PATH = "M4.5 6.25 8 9.75l3.5-3.5";
const CHEVRON = `svg:has(> path[d="${CHEVRON_PATH}"])`;

/** A control of the header's status or priority that takes a press: one neither disabled nor
 *  held, which `MultiSelect` marks on its trigger as `aria-disabled`. */
const LIVE_STATE_CONTROL = [
  '[data-header-status] :is(button, select):enabled:not([aria-disabled="true"])',
  '[data-issue-priority]:enabled:not([aria-disabled="true"])',
].join(", ");

/** A list of the sidebar's that shows its first entries and then "+N": 10 from 768 px up, 3 on
 *  a phone (design 11.2). */
async function capped(list: Locator, total: number, named: string, width: number): Promise<void> {
  const more = total - (width < 768 ? 3 : 10);
  await soft(list, named).toBeVisible();
  await soft(
    list.getByText(`+${more}`, { exact: true }).first(),
    `${named}: "+${more}"`
  ).toBeVisible();
}

/** The sidebar's row `label`. */
function sidebarRow(sidebar: Locator, label: string): Locator {
  return sidebar.locator(`[data-sidebar-row="${label}"]`).first();
}

/** The sidebar's group `name`. */
function sidebarGroup(sidebar: Locator, name: string): Locator {
  return sidebar.locator(`[data-sidebar-group="${name}"]`).first();
}

/** Opens the sidebar's groups where the width folds them to one line (761 to 1279 px, the
 *  design's 11.2), and says whether it pressed the fold open. */
async function openSidebarFold(page: Page): Promise<boolean> {
  const fold = sidebarFold(page);
  // The fold is the width's own control, drawn with the page and by no read of this one's, and
  // its groups are open only where a row opened them: one answer says both.
  if ((await fold.count()) > 0 && (await fold.getAttribute("aria-expanded")) !== "true") {
    await fold.click();
    return true;
  }
  return false;
}

/** The sidebar's Review group once it has landed: it holds its place with a line saying it is
 *  loading until what stands above it has landed (row 26), so it is read once that line has
 *  gone. */
async function landedReviewGroup(page: Page, named: string): Promise<Locator> {
  const review = page.locator('[data-issue-sidebar] [data-testid="issue-review"]').first();
  await expect(review, `${named}: the sidebar's Review group`).toBeVisible();
  await expect(
    review.locator("[data-approval-loading]"),
    `${named}: the Review group has landed`
  ).toHaveCount(0);
  return review;
}

/** What the header says waits on the reader, or whose turn it is, in the words both issue pages
 *  draw: "Waiting on you · 1", "Waiting on agents · 1" (the design's 11.1 row 6; step 9's
 *  review, fix 24, where today's page drew brackets and counted other items). */
function waitingWords(label: string, count: number): string {
  return `${label} · ${count}`;
}

const HEADER_CASES: Record<HeaderCase, (context: HeaderContext) => Promise<void>> = {
  "every field": async ({ header, named, seed }) => {
    const tree = treeOf(header);
    await soft(tree, `${named}: the tree`).toBeVisible();
    for (const words of ["HAC", seed.parent?.key ?? "", seed.parent?.title ?? "", seed.issueKey]) {
      await soft(tree, `${named}: the tree names "${words}"`).toContainText(words);
    }
    await soft(tree.locator("[data-copy-ref]"), `${named}: the tree's copy control`).toHaveCount(1);
    await soft(header.getByRole("heading", { level: 1 }).first(), `${named}: the title`).toHaveText(
      seed.title ?? ""
    );
    await soft(
      header.locator("[data-header-status]").first(),
      `${named}: the status`
    ).toBeVisible();
    await soft(
      header.getByText("P1", { exact: true }).first(),
      `${named}: the priority`
    ).toBeVisible();
    await soft(pullOf(header), `${named}: the pull request`).toContainText(String(seed.pull));
    await soft(stateOf(header, /^open$/i), `${named}: its state`).toBeVisible();
    await soft(header, `${named}: what waits on the reader`).toContainText(
      waitingWords(PROPERTY_LABELS.waiting_on_you, 1)
    );
    await soft(
      header.getByRole("button", { name: /^(Pin|Unpin) issue$/ }),
      `${named}: Pin`
    ).toBeVisible();
    await soft(
      header.getByRole("button", { exact: true, name: "Close issue" }),
      `${named}: Close issue`
    ).toBeVisible();
    await soft(
      header.getByRole("button", { name: /^(More|Issue actions)$/ }).first(),
      `${named}: "⋯"`
    ).toBeVisible();
  },
  "every group": async ({ named, newPage, sidebar }) => {
    for (const [group, fields] of SIDEBAR_FIELDS) {
      if (group === "History" && !newPage) continue;
      const box = sidebar.locator(`[data-sidebar-group="${group}"]`).first();
      await soft(box, `${named}: the group ${group}`).toBeVisible();
      for (const field of fields) {
        await soft(
          box.locator(`[data-sidebar-row="${field}"]`),
          `${named}: ${group}, ${field}`
        ).toBeVisible();
      }
    }
  },
  "no parent": async ({ header, named, seed }) => {
    const tree = treeOf(header);
    await soft(tree, `${named}: the tree`).toContainText(seed.issueKey);
    await soft(tree.locator('a[href^="/issues/"]'), `${named}: no ancestor`).toHaveCount(0);
  },
  "11 levels": async ({ header, named, seed }) => {
    const tree = treeOf(header);
    await soft(tree, `${named}: the parent's title`).toContainText(seed.parent?.title ?? "");
    await soft(tree.getByText(/^… \d+ more$/).first(), `${named}: "… N more"`).toBeVisible();
  },
  "no priority": ({ header, named }) => soft(header, named).toContainText("No priority"),
  "own priority": ({ header, named }) =>
    soft(header.getByText("P2", { exact: true }).first(), named).toBeVisible(),
  "inherited priority": ({ header, named, seed }) =>
    soft(header, named).toContainText(new RegExp(`P1\\s*·\\s*from ${seed.parent?.key ?? ""}`)),
  "no pull request": ({ header, named }) =>
    soft(header.locator("[data-header-pull-request]"), named).toHaveCount(0),
  "one open": async ({ header, named, seed }) => {
    await soft(pullOf(header), `${named}: its number`).toContainText(String(seed.pull));
    await soft(stateOf(header, /^open$/i), `${named}: its state`).toBeVisible();
  },
  merged: async ({ header, named, seed }) => {
    await soft(pullOf(header), `${named}: its number`).toContainText(String(seed.pull));
    await soft(stateOf(header, /^merged$/i), `${named}: its state`).toBeVisible();
  },
  "more than one": ({ header, named }) => soft(pullOf(header), named).toContainText("+1 more"),
  "no state read": async ({ header, named, seed }) => {
    await soft(pullOf(header), `${named}: its number`).toContainText(String(seed.pull));
    await soft(stateOf(header, /^(open|merged|closed|draft)$/i), `${named}: no state`).toHaveCount(
      0
    );
  },
  "waiting on you": ({ header, named }) =>
    soft(header, named).toContainText(waitingWords(PROPERTY_LABELS.waiting_on_you, 1)),
  "waiting on agents": ({ header, named }) =>
    soft(header, named).toContainText(waitingWords(PROPERTY_LABELS.waiting_on_agents, 1)),
  "nothing waits": ({ header, named }) => soft(header, named).not.toContainText(/Waiting on/),
  "claimed and running": async ({ named, seed, sidebar }) => {
    const row = sidebarRow(sidebar, "Claimed by");
    await soft(row, `${named}: the agent`).toContainText(seed.session?.title ?? "");
    await soft(
      row.getByRole("img", { name: "Running" }).first(),
      `${named}: its live state`
    ).toBeVisible();
    await soft(
      row.getByRole("button", { name: /^Release/ }).first(),
      `${named}: Release`
    ).toBeVisible();
  },
  "not running": ({ named, sidebar }) =>
    soft(sidebarRow(sidebar, "Claimed by"), named).toContainText(/not running/i),
  unresponsive: ({ named, sidebar }) =>
    soft(sidebarRow(sidebar, "Claimed by"), named).toContainText(/unresponsive/i),
  "not claimed": async ({ named, sidebar }) => {
    const row = sidebarRow(sidebar, "Claimed by");
    await soft(row, `${named}: the row`).toBeVisible();
    await soft(row.getByRole("button", { name: /^Release/ }), `${named}: no Release`).toHaveCount(
      0
    );
  },
  "not requested": ({ named, sidebar }) =>
    soft(sidebarGroup(sidebar, "Review"), named).toContainText("Not requested"),
  awaiting: ({ named, sidebar }) =>
    soft(sidebarGroup(sidebar, "Review"), named).toContainText("Awaiting approval"),
  approved: ({ named, sidebar }) =>
    soft(sidebarGroup(sidebar, "Review"), named).toContainText(/Approved v1(?!\d)/),
  "changes requested": ({ named, sidebar }) =>
    soft(sidebarGroup(sidebar, "Review"), named).toContainText("Changes requested"),
  "changed since": ({ named, sidebar }) =>
    soft(sidebarGroup(sidebar, "Review"), named).toContainText(/Approved v1 · changed since/),
  open: async ({ header, named }) => {
    await soft(
      header.getByRole("button", { exact: true, name: "Close issue" }),
      `${named}: Close issue`
    ).toBeVisible();
    await soft(header.getByRole("button", { name: /^Reopen/ }), `${named}: no Reopen`).toHaveCount(
      0
    );
    await soft(
      header.locator(LIVE_STATE_CONTROL),
      `${named}: the status and priority take a press`
    ).toHaveCount(2);
  },
  closed: async ({ header, named }) => {
    await soft(header, `${named}: "This issue is closed."`).toContainText("This issue is closed.");
    await soft(
      header.getByRole("button", { name: /^Reopen/ }).first(),
      `${named}: Reopen`
    ).toBeVisible();
    await soft(
      header.getByRole("button", { exact: true, name: "Close issue" }),
      `${named}: no Close issue`
    ).toHaveCount(0);
    // The status and the priority are values to read, with Reopen the one act (the design's
    // 11.1 rows 3 and 4): both are drawn, neither takes a press, and the priority draws no
    // chevron, as the status draws none.
    const status = header.locator("[data-header-status]").first();
    const priority = header.locator("[data-issue-priority]").first();
    await soft(status, `${named}: the status`).toBeVisible();
    await soft(priority, `${named}: the priority`).toBeVisible();
    await soft(
      header.locator(LIVE_STATE_CONTROL),
      `${named}: no status or priority control`
    ).toHaveCount(0);
    await soft(priority.locator(CHEVRON), `${named}: no chevron on the priority`).toHaveCount(0);
  },
  "reaches nobody": ({ header, named }) =>
    soft(header, named).toContainText("Messages on this issue reach nobody"),
  "holder unresponsive": ({ named, sidebar }) =>
    soft(sidebarRow(sidebar, "Messages go to"), named).toContainText("Unresponsive, still reached"),
  "reach unknown": ({ named, sidebar }) =>
    soft(sidebarRow(sidebar, "Messages go to"), named).toContainText("Route reach unknown"),
  "1,000-character title": async ({ header, named, width }) => {
    const title = header.getByRole("heading", { level: 1 }).first();
    await soft(title, `${named}: the title, whole`).toHaveText(LONG_TITLE);
    expect
      .soft(await cutsOf(header, LONG_TITLE.slice(0, 60)), `${named}: nothing cuts it`)
      .toEqual([]);
    // At 760 px and below the status stands before the title (design 11.1, "Order").
    if (width <= 760) {
      expect
        .soft(
          await above(header.locator("[data-header-status]").first(), title),
          `${named}: the status before the title`
        )
        .toBe(true);
    }
  },
  "20 labels": ({ named, sidebar, width }) =>
    capped(sidebarGroup(sidebar, "Labels"), 20, named, width),
  "20 blockers": ({ named, sidebar, width }) =>
    capped(sidebarRow(sidebar, "Blocked by"), 20, named, width),
  "blocks 20": ({ named, sidebar, width }) =>
    capped(sidebarRow(sidebar, "Blocks"), 20, named, width),
};

for (const name of HEADER_STATES) {
  for (const width of INVENTORY_WIDTHS) {
    const tags = width === 390 ? " @phone" : "";
    test(`inventory: the header and the sidebar hold each field and state of Part 2: ${name} at ${width}${tags}`, async ({
      page,
    }) => {
      // Up to five issues, each opened on two pages and let go quiet before it is read.
      test.slow();
      const seeds = await seedHeaderState(name);
      await at(page, width);
      for (const [query, newPage] of [
        ["", false],
        ["?issue_page=new", true],
      ] as const) {
        for (const seed of seeds) {
          await seed.before?.();
          await gotoIssuePage(page, `/issues/${seed.issueKey}${query}`);
          await page.waitForLoadState("networkidle");
          const named = `${seed.state} on ${newPage ? "the new page" : "today's page"} at ${width} px`;
          const header = page.locator("[data-issue-header]").first();
          await soft(header, `${named}: the header`).toBeVisible();
          await HEADER_CASES[seed.state]({
            header,
            named,
            newPage,
            page,
            seed,
            sidebar: issueSidebar(page),
            width,
          });
        }
      }
    });
  }
}

// ---------------------------------------------------------------------------
// Row: "keys: each key of the card, the list and the header acts on the redesigned surfaces"
// (design 9.8, 10.5, 11.5): each key of the plan's keys table, at 1440 px with a keyboard, but
// Shift+M, which acts below 1280 px alone and is read at 1024 px.
// ---------------------------------------------------------------------------

/** Opens the Inbox at 1440 px on the question `seed`, its card drawn, and takes the focus off
 *  every control, where a reader who has pressed no key stands. */
async function cardForKeys(page: Page, seed: OpenAskSeed): Promise<Locator> {
  await at(page, 1440);
  const card = await openCard(page, "inbox", seed);
  await expect(card).toBeVisible();
  await focusThePage(page);
  return card;
}

const KEYS_ROW =
  "keys: each key of the card, the list and the header acts on the redesigned surfaces";

test(`${KEYS_ROW}: Enter at 1440`, async ({ page }) => {
  const card = await cardForKeys(page, await seedOpenAsk());
  await page.keyboard.press("Enter");
  const box = card.locator("[data-ask-answer]").first();
  await soft(box, "Enter puts the caret in the answer box").toBeFocused();
  await soft(box, "the answer box is in view").toBeInViewport();
});

test(`${KEYS_ROW}: 1 to 8 at 1440`, async ({ page }) => {
  const card = await cardForKeys(page, await seedEightOptions());
  const options = card.locator("[data-ask-option]");
  await expect(options).toHaveCount(8);
  for (let number = 1; number <= 8; number += 1) {
    await focusThePage(page);
    await page.keyboard.press(String(number));
    await soft(options.nth(number - 1), `${number} picks option ${number}`).toBeChecked();
  }
});

test(`${KEYS_ROW}: Ctrl/⌘+Enter at 1440`, async ({ page }) => {
  const seed = await seedOpenAsk();
  const card = await cardForKeys(page, seed);
  const box = card.locator("[data-ask-answer]").first();
  // An answer to a question with options picks one; the words go with it.
  await card.getByText(OPTIONS[0], { exact: true }).first().click();
  await box.fill("Hold until the vendor's offers settle next week.");
  const sent = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${seed.askId}/answer`
  );
  await box.press("ControlOrMeta+Enter");
  expect((await sent).ok(), "Ctrl/⌘+Enter sends the answer").toBe(true);
  await soft
    .poll(async () => (await getAsk(seed.askId)).ask.state, "the answer is recorded")
    .toBe("answered");
});

test(`${KEYS_ROW}: h at 1440`, async ({ page }) => {
  const card = await cardForKeys(page, await seedOpenAsk());
  await page.keyboard.press("h");
  // Snooze is a select, whose menu is the browser's: the key hands it the focus, where the next
  // key opens its menu.
  await soft(card.locator("[data-inbox-snooze]").first(), "h opens Snooze").toBeFocused();
});

test(`${KEYS_ROW}: o at 1440`, async ({ page }) => {
  const seed = await seedOpenAsk();
  await cardForKeys(page, seed);
  await page.keyboard.press("o");
  await soft(page, "o opens the issue page").toHaveURL(
    new RegExp(`/issues/${seed.issueKey}(/|\\?|$)`)
  );
});

test(`${KEYS_ROW}: y at 1440`, async ({ page }) => {
  const copied = await recordClipboard(page);
  const seed = await seedOpenAsk();
  await cardForKeys(page, seed);
  await page.keyboard.press("y");
  await soft
    .poll(copied, "y copies the ask's reference")
    .toContain(`dispatch://${seed.issueKey}/ask/${seed.askId}`);
});

test(`${KEYS_ROW}: page keys inside a card at 1440`, async ({ page }) => {
  const seed = await seedOpenAsk({ title: "The ledger's question the keys stay out of" });
  await seedOpenAsk({ title: "The ledger's question below it" });
  const card = await cardForKeys(page, seed);
  const box = card.locator("[data-ask-answer]").first();
  await box.click();
  await page.keyboard.press("j");
  await soft(box, "j in the answer box types j").toHaveValue("j");
  await soft(selectedRow(page), "j in the answer box moves no row").toHaveAttribute(
    "data-inbox-row",
    seed.askId
  );
});

test(`${KEYS_ROW}: j, k, l, x, e, f, Escape, i at 1440`, async ({ page }) => {
  const { asks, thread } = await seedListOfThree();
  await at(page, 1440);
  await page.goto("/?assignee=everyone");
  const rows = page.locator("[data-inbox-row]").filter({ visible: true });
  await expect(rows).toHaveCount(3);
  await page.waitForLoadState("networkidle");
  const order = await rows.evaluateAll((nodes) =>
    nodes.map((node) => node.getAttribute("data-inbox-row") ?? "")
  );
  const [first = "", second = ""] = order;
  const firstRow = inboxRow(page, first).filter({ visible: true }).first();
  await selectRow(page, first);
  await firstRow.focus();
  await page.keyboard.press("j");
  await soft(selectedRow(page), "j moves to the next row").toHaveAttribute(
    "data-inbox-row",
    second
  );
  await page.keyboard.press("k");
  await soft(selectedRow(page), "k moves back").toHaveAttribute("data-inbox-row", first);
  await firstRow.focus();
  await page.keyboard.press("l");
  await soft(paneScroller(page), "l moves into the pane").toBeFocused();
  await page.keyboard.press("Escape");
  await soft(firstRow, "Escape steps back to the row").toBeFocused();
  await page.keyboard.press("x");
  await soft(firstRow.getByRole("checkbox"), "x marks the row").toBeChecked();
  await page.keyboard.press("x");
  await soft(firstRow.getByRole("checkbox"), "x again clears it").not.toBeChecked();
  const threadRow = replyRowId(thread.askId);
  await selectRow(page, threadRow);
  await focusThePage(page);
  await page.keyboard.press("e");
  await soft(inboxRow(page, threadRow), "e dismisses the thread").toHaveCount(0);
  await focusThePage(page);
  await page.keyboard.press("f");
  const search = page.locator("input[aria-label='Search asks']").first();
  await soft(search, "f puts the caret in the search box").toBeFocused();
  await page.keyboard.press("Escape");
  await soft(search, "Escape leaves the search box").not.toBeFocused();
  // `i` is the drawer's, which opens over another page.
  await gotoIssuePage(page, `/issues/${asks[0]?.issueKey ?? ""}`);
  await page.waitForLoadState("networkidle");
  await focusThePage(page);
  const drawer = page.getByTestId("inbox-drawer");
  await page.keyboard.press("i");
  await soft(drawer, "i opens the drawer").toBeVisible();
  await page.keyboard.press("i");
  await soft(drawer, "i closes the drawer").toBeHidden();
});

test(`${KEYS_ROW}: e, s, p, 0 to 3, Shift+P, a, Shift+R, Escape at 1440`, async ({ page }) => {
  // The spec at version 2 waits on the reader's approval, so a and Shift+R have a request to act
  // on.
  const seed = await seedApprovalWithReplies(0);
  await at(page, 1440);
  await gotoIssuePage(page, `/issues/${seed.issueKey}?issue_page=new`);
  await page.waitForLoadState("networkidle");
  const header = page.locator("[data-issue-header]").first();
  await focusThePage(page);
  await page.keyboard.press("e");
  const titleBox = page.getByRole("textbox", { name: "Issue title" });
  await soft(titleBox, "e edits the title").toBeFocused();
  await page.keyboard.press("Escape");
  await soft(titleBox, "Escape leaves the title as it was").toHaveCount(0);
  for (const [key, control] of [
    ["s", listTrigger(header, "Status")],
    ["p", listTrigger(header, `Priority of ${seed.issueKey}`)],
  ] as const) {
    await focusThePage(page);
    await page.keyboard.press(key);
    await soft(control, `${key} puts the focus on its control`).toBeFocused();
    await page.keyboard.press("Escape");
    await soft(control, `Escape backs out of the control ${key} focused`).not.toBeFocused();
  }
  for (const priority of [0, 1, 2, 3]) {
    await focusThePage(page);
    await page.keyboard.press(String(priority));
    await soft
      .poll(async () => (await getIssue(seed.issueKey)).priority, `${priority} sets P${priority}`)
      .toBe(priority);
  }
  await focusThePage(page);
  const pinned = page
    .waitForRequest(
      (request) =>
        request.method() === "PUT" &&
        new URL(request.url()).pathname === `/api/v1/me/issues/${seed.issueKey}/state` &&
        "pinned" in (request.postDataJSON() ?? {}),
      { timeout: LANDMARK_WAIT }
    )
    .then(
      () => true,
      () => false
    );
  await page.keyboard.press("Shift+P");
  expect.soft(await pinned, "Shift+P pins the issue").toBe(true);
  // a and Shift+R act on the focused approval request, in the sidebar's Review group.
  const request = page
    .locator("[data-issue-sidebar] [data-sidebar-group='Review'] :is(button, [role='button'])")
    .first();
  await soft(request, "the sidebar's Review group draws the approval request").toBeVisible();
  // The soft read above waited for the request; this says whether that wait held.
  if (!(await request.isVisible())) return;
  await request.focus();
  await page.keyboard.press("Shift+R");
  await soft(
    page.getByRole("textbox", { name: /Reason|Why/ }).first(),
    "Shift+R opens Request changes"
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await request.focus();
  const approved = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      /\/api\/v1\/(asks\/[^/]+\/answer|artifacts\/[^/]+\/reviews)$/.test(
        new URL(response.url()).pathname
      ),
    { timeout: LANDMARK_WAIT }
  );
  await page.keyboard.press("a");
  expect
    .soft((await approved.catch(() => null))?.ok() ?? false, "a approves the request")
    .toBe(true);
});

test(`${KEYS_ROW}: Shift+M at 1024`, async ({ page }) => {
  // Below 1280 px the sidebar stands folded under the header, and Shift+M opens and closes it
  // (design 11.5: it opened Details).
  const key = await seedRootIssue();
  await at(page, 1024);
  await gotoIssuePage(page, `/issues/${key}?issue_page=new`);
  await page.waitForLoadState("networkidle");
  const sidebar = issueSidebar(page);
  await focusThePage(page);
  await page.keyboard.press("Shift+M");
  await soft(sidebar, "Shift+M opens the sidebar").toBeVisible();
  await focusThePage(page);
  await page.keyboard.press("Shift+M");
  await soft(sidebar, "Shift+M closes it").toBeHidden();
});

// ---------------------------------------------------------------------------
// The rows of the builds (the plan's "The rows of the builds and of R1's places"): the Inbox's
// approval pane (build c), Threads' record of a question (build b), the new page's header and
// sidebar and Dashboard's card (build a), and today's sidebar (the small fixes), each with the
// table's seed, reads and asserts at the widths it names. Each is written before its build, and
// fails where the build is not done.
// ---------------------------------------------------------------------------

/** The document an approval's panel draws, by the version it shows. */
function documentVersion(scope: Locator, version: number): Locator {
  return scope.getByRole("region", { name: `Document version ${version}` });
}

/** A block the earlier approval's diff draws as changed since that approval (`ChangeView`'s
 *  `data-change`). */
const DIFF_CHANGE = '[data-change]:not([data-change="unchanged"])';

/** The approval panel's version control (the design's 9.6 row 3: a "Version N" control that
 *  reaches every version), a select named by the version it shows, as the card's other pickers
 *  (Snooze, the priority) are selects. */
function versionControl(scope: Locator): Locator {
  return scope.getByRole("combobox", { name: /^Version\b/ }).first();
}

/** The version control's choice of `version`, however it words the number ("Version 2", "v2"). */
function versionChoice(control: Locator, version: number): Locator {
  return control.locator("option", { hasText: new RegExp(`(?<!\\d)${version}(?!\\d)`) });
}

/** Picks `version` in the version control, which lists it once. */
async function pickVersion(control: Locator, version: number): Promise<void> {
  await expect(control, "the version control").toBeVisible();
  const choice = versionChoice(control, version);
  await expect(choice, `the version control lists version ${version}`).toHaveCount(1);
  await control.selectOption({ label: ((await choice.textContent()) ?? "").trim() });
}

/** Asserts that each of `controls` the pane draws stands after `thread`, under its end: the
 *  design puts Approve and Request changes after the discussion (9.6 row 4), and the pane's own
 *  head draws neither (9.4). One at least is drawn. */
async function expectAfterThread(thread: Locator, controls: Locator, named: string): Promise<void> {
  const drawn = controls.filter({ visible: true });
  await expect(drawn.first(), `${named}: drawn`).toBeVisible();
  // The wait above drew the first of them, so one pass reads the set the page has drawn.
  for (const control of await drawn.all()) {
    expect(await above(thread, control), `${named}: after the thread`).toBe(true);
  }
}

test("the approval pane draws the source line, the earlier approval, a tab for each document, the version control and the next change @phone", async ({
  page,
}) => {
  // Three widths, each with the diff opened and the tabs, the version control and Next change
  // read.
  test.slow();
  const seed = await seedApprovalOfTwo();
  const { approved } = ASK_APPROVAL_WORDS;
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    await openInboxAt(page, seed.askId, page.getByTestId("pane-approval-question"));
    const pane = inboxPane(page);
    const named = (what: string) => `${what} at ${width} px`;
    // Who asked, and "asked ‹age›" with its time (the design's 9.2 row 4 and 9.6 row 1), read in
    // the byline's own marks, as the inventory's "who asked, for whom, and when" reads them: the
    // asker's name, the word "asked" after its dot and the time stand side by side with no space
    // between them in the line's text. The seed asks as a session with no title, which the Inbox
    // names by the card's word for it (`AskAgent`'s `unnamedAs`).
    const asker = ASK_CARD_WORDS.unnamed_agent;
    await expect(
      pane
        .locator("[data-ask-byline]")
        .filter({ visible: true })
        .filter({ has: page.locator("[data-byline-asker]").getByText(asker, { exact: true }) })
        .filter({
          has: page.locator("[data-byline-asked]", {
            hasText: new RegExp(`^\\W*${ASK_LINE_WORDS.asked}$`),
          }),
        })
        .filter({ has: page.locator("[data-byline-time] time[datetime]") })
        .first(),
      named("the source line")
    ).toBeVisible();
    await expect(pane, named("the earlier approval")).toContainText(
      new RegExp(`${approved.at_version} 1 ${approved.on} \\S+ ${approved.by} \\S`)
    );
    await pane
      .getByRole("button", { exact: true, name: ASK_APPROVAL_WORDS.show_diff })
      .first()
      .click();
    await expect(
      pane.getByTestId("change-view").locator(DIFF_CHANGE).first(),
      named("Show diff draws the diff")
    ).toBeVisible();
    for (const name of ["spec.md v2", "verification.md v1"]) {
      await expect(
        pane.getByRole("tab", { exact: true, name }),
        named(`the tab ${name}`)
      ).toBeVisible();
    }
    const version = versionControl(pane);
    await expect(version, named("the version control")).toBeVisible();
    for (const number of [1, 2]) {
      await expect(
        versionChoice(version, number),
        named(`the version control lists version ${number}`)
      ).toHaveCount(1);
    }
    await expect(pane, named("the marking line")).toContainText("1 change since v1");
    // "Next change" stands in the document's own head, beside the marking line that counts what
    // it steps, never on a loose line over the card (the design's Part 2, 9.6 row 3; step 9's
    // review, fix 5; `inbox-pane-scroll.e2e.ts` and `inbox-reading-pane.e2e.ts` press it there
    // too).
    await pane
      .locator("[data-approval-marking]")
      .getByRole("button", { exact: true, name: "Next change" })
      .click();
    await expect(
      pane.locator(".dispatch-change-block").first(),
      named("Next change brings the marked block into view")
    ).toBeInViewport();
    // The thread, as row 5 reads it.
    const thread = pane.getByTestId(`thread-${seed.askId}`);
    await expect(thread, named("the thread")).toBeVisible();
    for (const name of ["Approve", "Request changes"]) {
      await expectAfterThread(thread, pane.getByRole("button", { exact: true, name }), named(name));
    }
  }
});

test("Threads draws a question as the card @phone", async ({ page }) => {
  const seed = await seedOpenAsk({ replies: 3 });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
    await expect(page.locator("[data-thread-record]").first()).toBeVisible();
    await page.waitForLoadState("networkidle");
    const named = (what: string) => `Threads at ${width} px: ${what}`;
    const card = page
      .locator(`[data-thread-record] [data-ask-card="${seed.askId}"]`)
      .filter({ visible: true })
      .first();
    await expect(card, named("the record draws the card")).toBeVisible();
    const head = card.locator("[data-ask-card-head]").first();
    await expect(head, named("its head")).toBeVisible();
    await expect(head.locator("[data-ask-kind]").first(), named("the kind")).toContainText(
      ASK_KIND_WORDS.question
    );
    await expect(head.locator("[data-ask-urgency]").first(), named("the urgency")).toHaveAttribute(
      "aria-label",
      "Urgency: High"
    );
    await expect(head.locator("[data-ask-priority]").first(), named("the priority")).toBeVisible();
    await expect(head.locator("[data-inbox-snooze]").first(), named("Snooze")).toBeVisible();
    await expect(
      head.getByRole("button", { exact: true, name: "More" }),
      named('"⋯"')
    ).toBeVisible();
    // The page is the question's issue, so the card names no issue (the design's 9.1).
    await expect(card.locator("[data-issue-unit]"), named("no issue line")).toHaveCount(0);
    await expect(card.locator("[data-thread-head]").first(), named('"3 replies"')).toContainText(
      "3 replies"
    );
    await expect(
      card.locator("[data-thread-order]").first(),
      named("the order control")
    ).toBeVisible();
    await expect(
      card.getByRole("button", { name: /^Show 1 earlier reply/ }),
      named('"Show 1 earlier reply"')
    ).toBeVisible();
    await expect(
      card.getByRole("button", { name: /^Reaches \d+/ }).first(),
      named("Reaches")
    ).toBeVisible();
  }
});

test("the new page's header and sidebar hold the design's fields @phone", async ({ page }) => {
  const seed = await seedRootWithLinks();
  const groups = SIDEBAR_FIELDS.map(([group]) => group);
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    await gotoIssuePage(page, `/issues/${seed.issueKey}?issue_page=new`);
    await page.waitForLoadState("networkidle");
    const named = (what: string) => `the new page at ${width} px: ${what}`;
    const header = page.locator("[data-issue-header]").first();
    await expect(
      header.getByRole("button", { name: /^(Pin|Unpin) issue$/ }),
      named("Pin")
    ).toBeVisible();
    await expect(
      header.getByRole("button", { exact: true, name: CONTROL_LABELS.close_issue }),
      named("Close issue")
    ).toBeVisible();
    await expect(
      header.getByRole("button", { name: /^(More|Issue actions)$/ }).first(),
      named('"⋯"')
    ).toBeVisible();
    // The priority says it opens a list, as the status beside it does: the header drew "P1"
    // with no chevron at all, so it read as a closed issue's value next to a status that has
    // one (the design's Part 2, 11.1 row 4, and Part 5, 22.8 fault 7; the triage's item 56).
    const chevrons = async (control: Locator): Promise<number> =>
      control.evaluate(
        (node, path) => node.querySelectorAll(`path[d="${path}"]`).length,
        CHEVRON_PATH
      );
    const priority = header.locator("[data-issue-priority]").first();
    await expect(priority, named("the header's priority control")).toBeVisible();
    expect(await chevrons(priority), named("the chevron on the header's priority")).toBe(1);
    expect(
      await chevrons(header.locator("[data-header-status] button").first()),
      named("the chevron on the header's status")
    ).toBe(1);
    const group = (name: string) =>
      page
        .locator(`[data-issue-sidebar] [data-sidebar-group="${name}"]`)
        .filter({ visible: true })
        .first();
    if (width >= 1280) {
      for (const name of groups) {
        await expect(group(name), named(`the group ${name}`)).toBeVisible();
      }
    } else if (width > 760) {
      // From 761 to 1279 px the sidebar stands under the header, folded to the line of its
      // groups' names (the design's 11.2; ruling 7's accepted departure).
      const fold = page.locator("[data-sidebar-fold]").filter({ visible: true }).first();
      await expect(fold, named("the folded line")).toBeVisible();
      for (const name of groups) {
        await expect(fold, named(`the folded line names ${name}`)).toContainText(name);
      }
    } else {
      // At 760 px and below the sidebar stands after the body (the design's 11.2). The bare
      // address opens Dashboard, and the column no longer carries `data-issue-body`: that is
      // the body's own mark, which tells it from a view drawn in its place
      // (`IssueOutlinePage.tsx`), so the body here is Dashboard's own (`data-dashboard`).
      const body = page.locator("[data-dashboard]").first();
      await expect(body, named("the body")).toBeVisible();
      for (const name of groups) {
        await expect(group(name), named(`the group ${name}`)).toBeVisible();
        expect(await above(body, group(name)), named(`the group ${name} after the body`)).toBe(
          true
        );
      }
    }
    await expect(
      page.getByRole("button", { exact: true, name: CONTROL_LABELS.details }),
      named("no Details control")
    ).toHaveCount(0);
  }
});

test("Dashboard draws the ask card @phone", async ({ page }) => {
  // Two items on two pages at each of three widths: twelve pages, each let go quiet.
  test.slow();
  const question = await seedOpenAsk({ replies: 3 });
  const approval = await seedApprovalWithReplies(2);
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    for (const [seed, kind, replies] of [
      [question, "the question", 3],
      [approval, "the approval", 2],
    ] as const) {
      for (const [query, where] of [
        ["", "today's Dashboard"],
        ["?issue_page=new", "the new page's Dashboard"],
      ] as const) {
        await gotoIssuePage(page, `/issues/${seed.issueKey}/dashboard${query}`);
        await page.waitForLoadState("networkidle");
        const named = (what: string) => `${where} at ${width} px, ${kind}: ${what}`;
        // The item of Dashboard's list: from 1280 px today's page draws the same question's card
        // in its comments margin too, which is not Dashboard's.
        const card = page
          .locator(`[data-testid^="dashboard-item-"] [data-ask-card="${seed.askId}"]`)
          .filter({ visible: true })
          .first();
        await expect(card, named("the card")).toBeVisible();
        await expect(card.locator("[data-ask-card-head]").first(), named("its head")).toBeVisible();
        await expect(card.locator("[data-thread-head]").first(), named("its thread")).toContainText(
          `${replies} replies`
        );
        await expect(
          card.getByRole("button", { name: /^Reaches \d+/ }).first(),
          named("Reaches")
        ).toBeVisible();
      }
    }
  }
});

/** Every `method` request the page sends to `path`, or to a path it matches, from now on, in the
 *  order it sends them. */
function requestsTo(
  page: Page,
  method: string,
  path: string | ((path: string) => boolean)
): readonly Request[] {
  const matches = typeof path === "string" ? (each: string) => each === path : path;
  const sent: Request[] = [];
  page.on("request", (request) => {
    if (request.method() === method && matches(new URL(request.url()).pathname)) {
      sent.push(request);
    }
  });
  return sent;
}

/** The route the sidebar's Collaborators reads, today's Collaborators tab's (ruling 4). */
function collaboratorsPath(issueKey: string): string {
  return `/api/v1/issues/${issueKey}/collaborators`;
}

/** Opens today's page of `issueKey` at 1440 px, and answers its sidebar's Collaborators row. */
async function collaboratorsRow(page: Page, issueKey: string): Promise<Locator> {
  await at(page, 1440);
  await gotoIssuePage(page, `/issues/${issueKey}`);
  const row = sidebarRow(issueSidebar(page), "Collaborators");
  await expect(row, "the sidebar's Collaborators").toBeVisible();
  return row;
}

/** Asserts that the Collaborators row lists each person the route's answer names, with the
 *  count of everyone it names. */
async function expectCollaboratorsListed(row: Locator, answered: Response): Promise<void> {
  const read = (await answered.json()) as {
    agents?: readonly unknown[] | null;
    people?: readonly { login: string }[] | null;
  };
  const people = read.people ?? [];
  expect(people.length, "a person worked the issue").toBeGreaterThan(0);
  for (const { login } of people) {
    await expect(row, `the list names ${login}`).toContainText(login);
  }
  await expect(row, "the list's count").toContainText(
    String(people.length + (read.agents ?? []).length)
  );
}

test("today's sidebar holds Blocks, All under it and Collaborators", async ({ page }) => {
  const seed = await seedRootWithLinks();
  const path = collaboratorsPath(seed.issueKey);
  const reads = requestsTo(page, "GET", path);
  const row = await collaboratorsRow(page, seed.issueKey);
  await page.waitForLoadState("networkidle");
  const sidebar = issueSidebar(page);
  await expect(sidebarRow(sidebar, "Blocks"), "Blocks names the blocked issue").toContainText(
    seed.blocked
  );
  await expect(
    sidebarRow(sidebar, "All under it"),
    "All under it reads the subtree's counts"
  ).toContainText(`${seed.underIt.done} of ${seed.underIt.total} done`);
  expect(reads.length, "Collaborators reads nothing while it is not pressed").toBe(0);
  const answered = page.waitForResponse((response) => new URL(response.url()).pathname === path);
  await row.getByRole("button").first().click();
  await expectCollaboratorsListed(row, await answered);
  expect(reads.length, "the press reads the collaborators once").toBe(1);
});

test("the header's count of what waits is one item for each approval request: both issue pages read Waiting on you · 1", async ({
  page,
}) => {
  // One request that covers spec.md and verification.md (the plan's trace, under its table).
  const seed = await seedApprovalOfTwo();
  await at(page, 1440);
  for (const [query, where] of [
    ["", "today's page"],
    ["?issue_page=new", "the new page"],
  ] as const) {
    await gotoIssuePage(page, `/issues/${seed.issueKey}${query}`);
    await page.waitForLoadState("networkidle");
    await expect(page.locator("[data-issue-header]").first(), where).toContainText(
      waitingWords(PROPERTY_LABELS.waiting_on_you, 1)
    );
  }
});

// ---------------------------------------------------------------------------
// The states with timing that this part adds (the plan's two tables of them): each its own case,
// named by its control, its state and the event, at 1440 px. A case holds the read or the write
// it times with `gate`, and counts the requests the table counts with `requestsTo`.
// ---------------------------------------------------------------------------

/** What a gated route does with each request it takes: holds it until the gate is set otherwise,
 *  answers it with `failure`, or lets it go on to the server. */
type GateMode = "fail" | "hold" | "pass";

/** A failure of the server's, which the page's reads ask again twice before they say it. */
const SERVER_FAILURE = {
  code: "INTERNAL",
  error: "The row's gate failed this request.",
  status: 500,
};

/** A gated route: `set` says what it does with each request from then on, a request it holds
 *  included. */
interface Gate {
  set(mode: GateMode): void;
}

/** Routes each `method` request to a path `matches` takes through a gate, in `mode` to start. */
async function gate(
  page: Page,
  method: string,
  matches: (path: string) => boolean,
  mode: GateMode,
  failure: { code: string; error: string; status: number } = SERVER_FAILURE
): Promise<Gate> {
  let current = mode;
  let open = Promise.withResolvers<void>();
  if (mode !== "hold") open.resolve();
  await page.route(
    (url) => matches(url.pathname),
    async (route) => {
      if (route.request().method() !== method) return route.fallback();
      await open.promise;
      if (current === "fail") {
        return route.fulfill({
          json: { code: failure.code, error: failure.error },
          status: failure.status,
        });
      }
      await route.continue().catch(() => undefined);
    }
  );
  return {
    set(next) {
      current = next;
      if (next === "hold") {
        open = Promise.withResolvers<void>();
      } else {
        open.resolve();
      }
    },
  };
}

/** The words the Collaborators control draws while its read is out, and once it failed (the
 *  plan's first table of the states with timing). */
const COLLABORATORS_WORDS = { failed: "Could not load the collaborators.", loading: "Loading…" };

test("Collaborators: not read, the page loads: the control alone and no request", async ({
  page,
}) => {
  const seed = await seedRootWithLinks();
  const reads = requestsTo(page, "GET", collaboratorsPath(seed.issueKey));
  const row = await collaboratorsRow(page, seed.issueKey);
  await page.waitForLoadState("networkidle");
  await expect(row.getByRole("button"), "the control").toHaveCount(1);
  await expect(row.getByRole("link"), "no count and no list").toHaveCount(0);
  expect(reads.length, "no request to the collaborators route").toBe(0);
});

test("Collaborators: not read, a press: the one control says it is busy, Loading… beside it and one request", async ({
  page,
}) => {
  const seed = await seedRootWithLinks();
  const path = collaboratorsPath(seed.issueKey);
  const read = await gate(page, "GET", (each) => each === path, "hold");
  const reads = requestsTo(page, "GET", path);
  const row = await collaboratorsRow(page, seed.issueKey);
  await row.getByRole("button").first().click();
  await expect(row, `"${COLLABORATORS_WORDS.loading}"`).toContainText(COLLABORATORS_WORDS.loading);
  // The sidebar keeps one control through every state, so a key's focus stays on it: while the
  // read is out the control stays where it stood and says it is busy, rather than going and
  // dropping that focus to the page (`CollaboratorsValue`).
  await expect(row.getByRole("button"), "the one control stays").toHaveCount(1);
  await expect(row.getByRole("button").first(), "it says it is busy").toHaveAttribute(
    "aria-busy",
    "true"
  );
  await expect.poll(() => reads.length, "one request").toBe(1);
  read.set("pass");
  // Once the read lands the same control draws the count, and the list opens under it.
  await expect(row.getByRole("button").first(), "the count").toHaveAttribute(
    "aria-label",
    /^Collaborators \d+$/
  );
  await expect(row.getByRole("button").first(), "the list is open").toHaveAttribute(
    "aria-expanded",
    "true"
  );
});

test("Collaborators: loading, the read answers: the list with its count", async ({ page }) => {
  const seed = await seedRootWithLinks();
  const path = collaboratorsPath(seed.issueKey);
  const read = await gate(page, "GET", (each) => each === path, "hold");
  const reads = requestsTo(page, "GET", path);
  const row = await collaboratorsRow(page, seed.issueKey);
  await row.getByRole("button").first().click();
  await expect.poll(() => reads.length, "the read is out").toBe(1);
  const answered = page.waitForResponse((response) => new URL(response.url()).pathname === path);
  read.set("pass");
  await expectCollaboratorsListed(row, await answered);
});

test("Collaborators: loading, the read fails: Could not load the collaborators. with Retry", async ({
  page,
}) => {
  const seed = await seedRootWithLinks();
  const path = collaboratorsPath(seed.issueKey);
  const read = await gate(page, "GET", (each) => each === path, "hold");
  const reads = requestsTo(page, "GET", path);
  const row = await collaboratorsRow(page, seed.issueKey);
  await row.getByRole("button").first().click();
  await expect.poll(() => reads.length, "the read is out").toBe(1);
  read.set("fail");
  await expect(row, `"${COLLABORATORS_WORDS.failed}"`).toContainText(COLLABORATORS_WORDS.failed);
  await expect(row.getByRole("button", { exact: true, name: "Retry" }), "with Retry").toBeVisible();
});

test("Collaborators: failed, Retry: one request again and Loading…", async ({ page }) => {
  const seed = await seedRootWithLinks();
  const path = collaboratorsPath(seed.issueKey);
  const read = await gate(page, "GET", (each) => each === path, "fail");
  const reads = requestsTo(page, "GET", path);
  const row = await collaboratorsRow(page, seed.issueKey);
  await row.getByRole("button").first().click();
  const retry = row.getByRole("button", { exact: true, name: "Retry" });
  await expect(retry, "the read failed, with Retry").toBeVisible();
  read.set("hold");
  const before = reads.length;
  await retry.click();
  await expect.poll(() => reads.length - before, "one request again").toBe(1);
  await expect(row, `"${COLLABORATORS_WORDS.loading}"`).toContainText(COLLABORATORS_WORDS.loading);
  read.set("pass");
});

/** Opens the Inbox at 1440 px on the approval request `askId`, its request drawn, and answers the
 *  pane. It does not wait for the page to go quiet: a case that holds a read keeps it busy. */
async function openApproval(page: Page, askId: string): Promise<Locator> {
  await at(page, 1440);
  await page.goto(`/?item=${askId}&assignee=everyone`);
  await expect(page.getByTestId("pane-approval-question"), "the request").toBeVisible();
  return inboxPane(page);
}

/** The path of the read of version `version` of the document `artifactId`. */
function versionPath(artifactId: string, version: number): string {
  return `/api/v1/artifacts/${artifactId}/versions/${version}`;
}

const VERSION_CONTROL = "the approval pane's version control";

test(`${VERSION_CONTROL}: showing v3, a pick of v2: the panel marks v2 against the earlier approval and the marking line names v2`, async ({
  page,
}) => {
  const seed = await seedLongApproval({ versions: 3 });
  const pane = await openApproval(page, seed.askId);
  await expect(documentVersion(pane, 3), "the panel shows v3").toBeVisible();
  await pickVersion(versionControl(pane), 2);
  await expect(documentVersion(pane, 2), "the panel shows v2").toBeVisible();
  await expect(
    pane.locator(".dispatch-change-block").first(),
    "v2's change since the approved v1, marked"
  ).toBeVisible();
  const marking = pane.locator("[data-approval-marking]");
  await expect(marking, "the marking line names v2").toContainText(/\bv2\b/);
  await expect(marking, "against the earlier approval, of v1").toContainText(/since v1\b/);
});

test(`${VERSION_CONTROL}: loading v2, the read fails: the panel keeps v3 and says the read failed with Retry`, async ({
  page,
}) => {
  const seed = await seedLongApproval({ versions: 3 });
  const path = versionPath(seed.specId, 2);
  const read = await gate(page, "GET", (each) => each === path, "hold");
  const reads = requestsTo(page, "GET", path);
  const pane = await openApproval(page, seed.askId);
  await expect(documentVersion(pane, 3), "the panel shows v3").toBeVisible();
  await pickVersion(versionControl(pane), 2);
  await expect.poll(() => reads.length, "the read of v2 is out").toBeGreaterThan(0);
  read.set("fail");
  await expect(
    pane
      .getByText(/^Could not\b/)
      .filter({ visible: true })
      .first(),
    "says the read failed"
  ).toBeVisible();
  await expect(
    pane.getByRole("button", { exact: true, name: "Retry" }).first(),
    "with Retry"
  ).toBeVisible();
  await expect(documentVersion(pane, 3), "the panel keeps v3").toBeVisible();
});

/** The place the approval's answer takes in a card that holds a document (the design's Part 4,
 *  9.6 row 4): the Inbox's reading column pins it at the foot of the column, so a reader at the
 *  top of a document taller than the screen reaches it with no scroll. With no reply the note
 *  box and the two controls stand in that pinned block; with replies the box keeps its place
 *  beside the newest reply in both thread orders (c-fixes row 12) and the jump to them
 *  stands pinned in its place, until the discussion is on screen. */
const APPROVAL_FOOT = "row 18: a long approval's answer is in reach from its top";

/** Scrolls the pane by `delta` px with the mouse wheel over its middle, as a reader does. */
async function wheelInPane(page: Page, delta: number): Promise<void> {
  // The caller waited for the pane, and a drawn scroller has a box; the throw below says so
  // where it has none.
  const box = await paneScroller(page).boundingBox();
  if (box === null) throw new Error("the pane's scroller is not drawn");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, delta);
}

/** Opens the approval `askId` at `width` with its request drawn: at 1440 px in the reading
 *  column beside the list, at 390 px in the reading view that takes the list's place. */
async function openApprovalAt(page: Page, askId: string, width: number): Promise<Locator> {
  await at(page, width);
  await openInboxAt(page, askId, page.getByTestId("pane-approval-question"));
  return inboxPane(page);
}

/** What answers an approval request beside its note box. */
const APPROVAL_CONTROLS = ["Approve", "Request changes"] as const;

/** The document the pane draws, over the 100,000 px row 18 seeds (`TALL_DOCUMENT_STEPS`): a
 *  reader of this card starts above a document taller than a hundred screens. */
async function expectTallDocument(pane: Locator, named: string): Promise<void> {
  const document = documentVersion(pane, 2);
  await expect(document, `${named}: the document`).toBeVisible();
  // The editor draws its blocks as it mounts them, so the height is polled: what the row needs
  // is the drawn document, over 100,000 px of it.
  await expect
    .poll(
      async () => Math.round((await document.boundingBox())?.height ?? 0),
      `${named}: the document is not drawn over 100,000 px tall`
    )
    .toBeGreaterThan(100_000);
}

/** The kind in the card's head and nowhere else in the pane ("✓ Approval request"), which row
 *  13 reads on every surface and row 18 reads on this long one. */
async function expectKindOnce(pane: Locator, named: string): Promise<void> {
  await expect(
    pane.locator("[data-ask-card-head] [data-ask-kind]").first(),
    `${named}: "${ASK_KIND_WORDS.approval}" in the card's head`
  ).toContainText(ASK_KIND_WORDS.approval);
  await expect(pane.locator("[data-ask-kind]"), `${named}: the kind, once`).toHaveCount(1);
}

/** Reads that the card's own "⋯" in the phone's reading view does not hold what answers the
 *  approval, opened and closed in turn (PreviewSmoke's smoke-inbox-approval-more-menu-390-png,
 *  where Approve and Request changes stand behind "⋯"). The card draws its "⋯" at every width:
 *  its frame head holds it whenever the menu has an item (`AskFrameHead.tsx`'s `AskMoreMenu`),
 *  and an approval a session asked always has one, the session's Copy ID. So the row asserts
 *  that the "⋯" is drawn before it opens it, and fails where it is not. */
async function expectNotBehindAMenu(page: Page, named: string): Promise<void> {
  const opener = page.locator("[data-ask-more]").filter({ visible: true }).first();
  await expect(opener, `${named}: the card's ⋯ is drawn`).toBeVisible();
  await opener.click();
  const menu = page.locator("[data-ask-more-menu]").first();
  await expect(menu, `${named}: the card's ⋯ opens`).toBeVisible();
  for (const name of APPROVAL_CONTROLS) {
    await expect(
      menu.getByRole("button", { exact: true, name }),
      `${named}: the card's ⋯ holds ${name}`
    ).toHaveCount(0);
  }
  await expect(
    menu.locator("[data-ask-answer]"),
    `${named}: the card's ⋯ holds the note box`
  ).toHaveCount(0);
  await opener.click();
  await expect(menu, `${named}: the card's ⋯ closes again`).toBeHidden();
}

// Row 18 of Verification v29, "a long approval's answer is in reach from its top": the card that
// holds a document over 100,000 px tall pins what answers it at the foot of the column (the
// design's Part 4, 9.6 row 4), and draws the kind once in its head. With no reply the box and
// the two controls stand there, in view with no scroll; with replies the jump to them stands
// there instead, and a press on it brings the discussion and those controls into view. At 390 px
// none of them stands behind the card's "⋯".
test(`${APPROVAL_FOOT}: no replies, the pane opens: Approve, Request changes and the note box stand pinned at its foot @phone`, async ({
  page,
}) => {
  // A document of three thousand blocks, drawn at two widths.
  test.slow();
  const seed = await seedLongApproval({ replies: 0, steps: TALL_DOCUMENT_STEPS });
  for (const width of outerWidths()) {
    const named = `the approval in the Inbox at ${width} px`;
    const pane = await openApprovalAt(page, seed.askId, width);
    await expectTallDocument(pane, named);
    await expectKindOnce(pane, named);
    const pinned = pane.locator("[data-ask-pinned-answer]").first();
    await expect(pinned, `${named}: the answer pinned at the pane's foot`).toBeInViewport();
    for (const name of APPROVAL_CONTROLS) {
      await expect(
        pinned.getByRole("button", { exact: true, name }),
        `${named}: ${name} at the pane's foot`
      ).toBeInViewport();
    }
    await expect(
      pinned.locator("[data-ask-answer]").first(),
      `${named}: the note box at the pane's foot`
    ).toBeInViewport();
    if (width === 390) {
      await expectNotBehindAMenu(page, named);
      continue;
    }
    // It stays there while the document scrolls under it.
    const before = (await pinned.boundingBox())?.y ?? 0;
    await wheelInPane(page, 400);
    await expect
      .poll(
        () => paneScroller(page).evaluate((scroller) => scroller.scrollTop),
        `${named}: the document scrolls`
      )
      .toBeGreaterThan(0);
    expect(
      Math.abs(((await pinned.boundingBox())?.y ?? 0) - before),
      `${named}: the answer keeps the pane's foot while the document scrolls`
    ).toBeLessThanOrEqual(2);
  }
});

test(`${APPROVAL_FOOT}: replies below the screen, the pane opens: the jump to them stands at its foot @phone`, async ({
  page,
}) => {
  // The same document, drawn at two widths.
  test.slow();
  const seed = await seedLongApproval({ replies: 3, steps: TALL_DOCUMENT_STEPS });
  for (const width of outerWidths()) {
    const named = `the approval in the Inbox at ${width} px`;
    const pane = await openApprovalAt(page, seed.askId, width);
    await expectTallDocument(pane, named);
    await expectKindOnce(pane, named);
    const thread = pane.getByTestId(`thread-${seed.askId}`);
    await expect(thread, `${named}: the replies`).toBeAttached();
    await expect(thread, `${named}: the replies stand below the screen`).not.toBeInViewport();
    const jump = pane.getByRole("button", { name: /replies, then the answer$/ }).first();
    await expect(jump, `${named}: the jump to them at the pane's foot`).toBeInViewport();
    if (width === 390) await expectNotBehindAMenu(page, named);
    await jump.click();
    await expect(thread, `${named}: the discussion comes into view`).toBeInViewport();
    for (const name of APPROVAL_CONTROLS) {
      await expect(
        pane.getByRole("button", { exact: true, name }).first(),
        `${named}: ${name} comes into view with it`
      ).toBeInViewport();
    }
    await expect(jump, `${named}: the jump goes once the discussion is on screen`).toHaveCount(0);
  }
});

const TABS = "the approval pane's tabs";

/** The id of the document named `name` that the approval request `askId` covers. */
async function coveredDocument(askId: string, name: string): Promise<string> {
  const covered = (await getAsk(askId)).ask.approval?.documents ?? [];
  const document = covered.find((each) => each.name === name);
  if (document === undefined) throw new Error(`${askId} covers no ${name}`);
  return document.artifact_id;
}

test(`${TABS}: showing spec.md, a press on the verification.md tab: it says it loads, then draws that document with its own marking line`, async ({
  page,
}) => {
  const seed = await seedApprovalOfTwo();
  const verification = await coveredDocument(seed.askId, "verification.md");
  const reads = await gate(
    page,
    "GET",
    (path) => path.startsWith(`/api/v1/artifacts/${verification}`),
    "hold"
  );
  const pane = await openApproval(page, seed.askId);
  await expect(documentVersion(pane, 2), "the panel shows spec.md v2").toBeVisible();
  await pane.getByRole("tab", { exact: true, name: "verification.md v1" }).click();
  await expect(
    pane.getByRole("status", { name: /verification\.md/ }),
    "it says it loads"
  ).toBeVisible();
  reads.set("pass");
  await expect(documentVersion(pane, 1), "then it draws verification.md v1").toBeVisible();
  await expect(pane.locator("[data-approval-marking]"), "with its own marking line").toContainText(
    "verification.md"
  );
});

test(`${TABS}: loading the other document, the read fails: the panel keeps the tab it showed and says the read failed with Retry`, async ({
  page,
}) => {
  const seed = await seedApprovalOfTwo();
  const verification = await coveredDocument(seed.askId, "verification.md");
  const underVerification = (path: string) => path.startsWith(`/api/v1/artifacts/${verification}`);
  const read = await gate(page, "GET", underVerification, "hold");
  const reads = requestsTo(page, "GET", underVerification);
  const pane = await openApproval(page, seed.askId);
  await expect(documentVersion(pane, 2), "the panel shows spec.md v2").toBeVisible();
  await pane.getByRole("tab", { exact: true, name: "verification.md v1" }).click();
  await expect.poll(() => reads.length, "the other document's read is out").toBeGreaterThan(0);
  read.set("fail");
  await expect(
    pane
      .getByText(/^Could not\b/)
      .filter({ visible: true })
      .first(),
    "says the read failed"
  ).toBeVisible();
  await expect(
    pane.getByRole("button", { exact: true, name: "Retry" }).first(),
    "with Retry"
  ).toBeVisible();
  await expect(
    pane.getByRole("tab", { exact: true, name: "spec.md v2" }),
    "keeps the tab it showed"
  ).toHaveAttribute("aria-selected", "true");
  await expect(documentVersion(pane, 2), "and its document").toBeVisible();
});

test(`Show diff: closed, a press: ${ASK_APPROVAL_WORDS.diff_loading}, then the diff and Hide diff`, async ({
  page,
}) => {
  const seed = await seedApprovalOfTwo();
  const spec = await coveredDocument(seed.askId, "spec.md");
  // The version a person approved, which the diff reads against the request's: the pane reads it
  // too, under the same key, to mark the changes, so it is held from the first read.
  const read = await gate(page, "GET", (path) => path === versionPath(spec, 1), "hold");
  const pane = await openApproval(page, seed.askId);
  await pane
    .getByRole("button", { exact: true, name: ASK_APPROVAL_WORDS.show_diff })
    .first()
    .click();
  await expect(
    pane.getByText(ASK_APPROVAL_WORDS.diff_loading, { exact: true }),
    `"${ASK_APPROVAL_WORDS.diff_loading}"`
  ).toBeVisible();
  read.set("pass");
  await expect(
    pane.getByTestId("change-view").locator(DIFF_CHANGE).first(),
    "then the diff"
  ).toBeVisible();
  await expect(
    pane.getByRole("button", { exact: true, name: ASK_APPROVAL_WORDS.hide_diff }).first(),
    `"${ASK_APPROVAL_WORDS.hide_diff}"`
  ).toBeVisible();
});

test(`Show diff: loading, the read fails: ${ASK_APPROVAL_WORDS.diff_failed}`, async ({ page }) => {
  const seed = await seedApprovalOfTwo();
  const spec = await coveredDocument(seed.askId, "spec.md");
  const path = versionPath(spec, 1);
  const read = await gate(page, "GET", (each) => each === path, "hold");
  const reads = requestsTo(page, "GET", path);
  const pane = await openApproval(page, seed.askId);
  await pane
    .getByRole("button", { exact: true, name: ASK_APPROVAL_WORDS.show_diff })
    .first()
    .click();
  await expect.poll(() => reads.length, "the approved version's read is out").toBeGreaterThan(0);
  read.set("fail");
  await expect(
    pane.getByText(ASK_APPROVAL_WORDS.diff_failed, { exact: true }),
    `"${ASK_APPROVAL_WORDS.diff_failed}"`
  ).toBeVisible();
});

const HEADER_MENU = "the header's ⋯";

/** Opens today's page of `issueKey` at 1440 px, lets it go quiet, and answers its header. */
async function todaysHeader(page: Page, issueKey: string): Promise<Locator> {
  await at(page, 1440);
  await gotoIssuePage(page, `/issues/${issueKey}`);
  await page.waitForLoadState("networkidle");
  return page.locator("[data-issue-header]").first();
}

/** Sets the parent from the header's "⋯": Set the parent opens the parent's picker, which takes
 *  `parent`. */
async function pickParent(page: Page, header: Locator, parent: string): Promise<void> {
  await header
    .getByRole("button", { name: /^(More|Issue actions)$/ })
    .first()
    .click();
  await header.getByRole("button", { exact: true, name: "Set the parent" }).click();
  const picker = page.getByRole("textbox", { exact: true, name: "Parent" });
  await expect(picker, "the picker open").toBeVisible();
  await picker.fill(parent);
  await picker.press("Enter");
}

test(`${HEADER_MENU}, Set the parent: the picker open, a pick: the parent writes and the tree draws it once the write answers`, async ({
  page,
}) => {
  const seed = await seedIssueAndParent();
  const path = `/api/v1/issues/${seed.issueKey}`;
  const write = await gate(page, "PATCH", (each) => each === path, "hold");
  const header = await todaysHeader(page, seed.issueKey);
  const writes = requestsTo(page, "PATCH", path);
  await pickParent(page, header, seed.parent.key);
  await expect.poll(() => writes.length, "the parent writes").toBe(1);
  expect(writes[0]?.postDataJSON(), "the write names the parent").toMatchObject({
    parent: seed.parent.key,
  });
  const tree = treeOf(header);
  await expect(tree, "the tree").toBeVisible();
  await expect(tree, "the tree waits for the write's answer").not.toContainText(seed.parent.key);
  write.set("pass");
  await expect(tree, "the tree draws the parent once the write answers").toContainText(
    seed.parent.key
  );
  await expect(tree, "with the parent's title").toContainText(seed.parent.title);
});

/** Dispatch's refusal of the parent, which the header's refusal line says after its field. */
const PARENT_REFUSAL = "You may not move this issue under another.";

test(`${HEADER_MENU}, Set the parent: writing, the write is refused: the header's refusal line named by its field, with Retry`, async ({
  page,
}) => {
  const seed = await seedIssueAndParent();
  const path = `/api/v1/issues/${seed.issueKey}`;
  const write = await gate(page, "PATCH", (each) => each === path, "hold", {
    code: "FORBIDDEN",
    error: PARENT_REFUSAL,
    status: 403,
  });
  const header = await todaysHeader(page, seed.issueKey);
  const writes = requestsTo(page, "PATCH", path);
  await pickParent(page, header, seed.parent.key);
  await expect.poll(() => writes.length, "the parent's write is out").toBe(1);
  write.set("fail");
  // Named by its field as the header names a refusal of the sidebar's ("Repository: …", the
  // design's 11.6).
  await expect(header, "the refusal line, named by its field").toContainText(
    `Parent: ${PARENT_REFUSAL}`
  );
  await expect(
    header.getByRole("button", { exact: true, name: "Retry" }),
    "with Retry"
  ).toBeVisible();
});

// The architect's ruling 4 (`plan-now.md:43`): "The header's '⋯' menu holds Set the parent and
// Copy reference", which the design's 11.3 reads the same way. At `10aa9ce0` the new page's
// menu held Set the parent and Agents following alone (`menu-header-more-1440x900-menu.png`;
// `IssueIdentityRow.tsx` passed no `extra`), so the row reads both pages now: today's, which
// it always read, and the new page beside it.
test(`${HEADER_MENU}, Copy reference: closed, a press: the reference copied and the copy control's own feedback`, async ({
  page,
}) => {
  const copied = await recordClipboard(page);
  const key = await seedRootIssue();
  for (const [where, address] of [
    ["today's page", undefined],
    ["the new page", `/issues/${key}?issue_page=new`],
  ] as const) {
    const header =
      address === undefined
        ? await todaysHeader(page, key)
        : await (async () => {
            await gotoIssuePage(page, address);
            await page.waitForLoadState("networkidle");
            return page.locator('[data-testid="issue-header"]').first();
          })();
    const copy = header.getByRole("button", {
      exact: true,
      name: `Copy reference dispatch://${key}`,
    });
    await expect(copy, `${where}: the menu is closed`).toBeHidden();
    await header
      .getByRole("button", { name: /^(More|Issue actions)$/ })
      .first()
      .click();
    // The menu, open, holds Copy reference: read before the press, so a menu without it says
    // so in its own words rather than in a press that waits for a control nothing draws.
    await expect(copy, `${where}: Copy reference stands in the open menu`).toBeVisible();
    await copy.click();
    await expect.poll(copied, `${where}: the reference copied`).toContain(`dispatch://${key}`);
    // Copy reference says "Copied" in its own place, on both pages (`CopyButton`).
    await expect(
      header.getByText("Copied", { exact: true }),
      `${where}: its own feedback`
    ).toBeVisible();
  }
});

/** Whether `picker`'s list stands open. Each of the header's picks is the shared list's trigger
 *  since #3729, a button of the page that says so with `aria-expanded`; a native `<select>`,
 *  which said so by matching `:open` alone - the browser's own widget, no element of the page -
 *  is read the same way, since it carries `aria-expanded` nowhere and matches neither. */
function listOpen(picker: Locator): Promise<boolean> {
  return picker.evaluate(
    (node) => node.getAttribute("aria-expanded") === "true" || node.matches(":open")
  );
}

// Verification v38 row 24: N's tester's round 6 found Escape closed the new page header's
// Status and Priority lists but not the Assignee list, which this part draws in the sidebar's
// People group (the design's 11.2 and 11.7).
//
// Each pick is the shared list's trigger, a button since #3729 (`listTrigger`): the first Escape
// closes its list and keeps the focus on the trigger, which is what the reader is owed, and the
// second Escape, with the list closed, backs out of the control, which is what it is for (the
// design's 11.5). On `main`'s hook that key knows the header's two pickers alone, so the
// sidebar's Assignee holds the reader with no way out but the pointer or Tab.
test("row 24: Escape closes each list of the new page's header @phone", async ({ page }) => {
  const key = await seedRootIssue();
  for (const width of outerWidths()) {
    await at(page, width);
    await gotoIssuePage(page, `/issues/${key}?issue_page=new`);
    await page.waitForLoadState("networkidle");
    const header = page.locator("[data-issue-header]").first();
    const sidebar = issueSidebar(page);
    for (const [what, control] of [
      // Each pick is the shared list's trigger, a button since #3729 (`listTrigger`).
      ["the header's Status", listTrigger(header, PROPERTY_LABELS.status)],
      ["the header's Priority", listTrigger(header, `Priority of ${key}`)],
      ["the sidebar's Assignee", listTrigger(sidebar, `Assignee of ${key}`)],
    ] as const) {
      const picker = control.first();
      const named = (read: string) => `${what} at ${width} px: ${read}`;
      await expect(picker, named("the control")).toBeVisible();
      await picker.click();
      await expect
        .poll(() => listOpen(picker), { message: named("its list, opened by a press") })
        .toBe(true);
      await page.keyboard.press("Escape");
      await expect
        .poll(() => listOpen(picker), { message: named("its list, closed by Escape") })
        .toBe(false);
      await expect(picker, named("the focus, back on the control that opened it")).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(picker, named("Escape with the list closed backs out of it")).not.toBeFocused();
    }
  }
});

/** What row 25 reads of an agent's name inside the turn line's chip, which holds it to one
 *  line: how many lines the name's own text takes, the whole text it carries, and the box that
 *  cuts it - the first box above the name, inside the card, that clips what runs past it - with
 *  how that box cuts, whether the name runs past it and whether the box itself stays inside the
 *  card.
 *
 *  The lines are counted off the text's own rectangles, one per line box, so a name on two
 *  lines reads as two whatever the box around it is; rectangles whose tops stand within 6 px
 *  of each other are one line, which is what the state mark drawn beside the name takes. */
async function agentChip(name: Locator) {
  return name.evaluate((node) => {
    const rects: DOMRect[] = [];
    const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
    for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
      if ((text.textContent ?? "").trim() === "") continue;
      const range = document.createRange();
      range.selectNodeContents(text);
      rects.push(...range.getClientRects());
    }
    const tops = rects.map((rect) => rect.top).sort((first, second) => first - second);
    const lines = tops.filter(
      (top, index) => index === 0 || top - (tops[index - 1] ?? 0) > 6
    ).length;
    let box: HTMLElement | null = node.parentElement;
    while (
      box !== null &&
      !box.hasAttribute("data-ask-card") &&
      getComputedStyle(box).overflowX === "visible"
    ) {
      box = box.parentElement;
    }
    const style = box === null ? null : getComputedStyle(box);
    const card = node.closest("[data-ask-card]");
    return {
      cut: box === null ? false : box.scrollWidth > box.clientWidth + 1,
      ellipsis: style?.textOverflow ?? "none",
      inTheCard:
        box === null || card === null
          ? false
          : box.getBoundingClientRect().right <= card.getBoundingClientRect().right + 1,
      lines,
      nowrap: style?.whiteSpace === "nowrap" || style?.whiteSpace === "pre",
      text: node.textContent ?? "",
    };
  });
}

/** Holds the byline's asker name in `card` to Verification v104's rule, as rows 25 and 63 read
 *  it: the name is drawn whole and never cut, with no ellipsis and none of its text clipped by
 *  its box; where it takes more than one line, each break falls between whole words, never
 *  inside a word or the issue key, and each wrapped line starts at the byline's 28 px text
 *  indent; and its link is named by the whole name, `title`. */
async function expectBylineNameWhole(card: Locator, named: string, title: string): Promise<void> {
  const says = (read: string) => `${named}: ${read}`;
  const byline = card.locator("[data-ask-byline]").first();
  const name = byline.locator("[data-agent-name]").first();
  await expect(name, says("the name")).toBeVisible();
  const read = await readBylineName(byline);
  expect(
    read.breaks,
    says("each line of the name breaks between whole words, never inside a word or the issue key")
  ).toEqual([]);
  expect(read.cut, says("nothing in the asker's box draws an ellipsis or clamps it")).toEqual([]);
  const reading = await readAtHostWidth(byline, CARD_BYLINE);
  const asker = drawnField(reading, "asker");
  expect(
    asker.drawn,
    says("the name's whole text is drawn, none of it clipped by its box")
  ).toBeGreaterThanOrEqual(asker.whole - 0.5);
  expect(
    reading.failures,
    says("the shared reader: the asker whole, each wrapped line at the 28 px indent")
  ).toEqual([]);
  await expect(
    name.getByRole("link").first(),
    says("the name's accessible name is the whole name")
  ).toHaveAccessibleName(title);
}

// Verification v104 row 25: at 390 px the byline's asker name is drawn whole and never cut;
// where the run does not fit, it wraps only between whole words at the 28 px indent, never
// inside a word or the issue key. The turn line's chip, the agent the question waits on, which
// Verification calls the Asked of chip, keeps its one-line cut. A Legion role's title holds an
// issue key, so a break inside it reads as another issue.
test("row 25: at 390 px the byline draws an agent's name whole, wrapping between words, and the turn's chip cuts it on one line @phone @phone-only", async ({
  page,
}) => {
  // Five surfaces, seven cards, each let go quiet before it is read.
  test.slow();
  const seed = await seedNamedAgents();
  await at(page, 390);
  /** Reads every chip of `card` that names an agent. The byline's, who asked, draws the whole
   *  name and wraps it between words (`expectBylineNameWhole`). The turn's, the agent the
   *  question waits on, which the card's turn line names over its thread, "Waiting on ‹agent›"
   *  (`ask-body/AskTurnLine.tsx`), holds the name to one line and cuts it with an ellipsis.
   *  `turn` is the title that chip names, or undefined where the question waits on the reader
   *  and the card draws no turn line. */
  const readChips = async (
    card: Locator,
    askId: string,
    where: string,
    titles: { byline: string; turn?: string }
  ): Promise<void> => {
    await expect(card, `${where}: the card`).toBeVisible();
    await expectBylineNameWhole(card, `${where}, the byline's chip`, titles.byline);
    if (titles.turn === undefined) return;
    const named = (read: string) => `${where}, the turn's chip: ${read}`;
    const drawn = card.locator(`[data-testid="turn-${askId}"] [data-agent-name]`).first();
    await expect(drawn, named("the name")).toBeVisible();
    const read = await agentChip(drawn);
    expect(read.lines, named(`the name stands on ${read.lines} lines`)).toBe(1);
    expect(read.nowrap, named("its box holds it on one line")).toBe(true);
    expect(read.ellipsis, named("what does not fit is cut with an ellipsis")).toBe("ellipsis");
    expect(read.inTheCard, named("the chip stays inside the card")).toBe(true);
    expect(read.text, named("the whole name is the chip's own text")).toContain(titles.turn);
  };
  const both = { byline: AGENT_TITLES.askedBack, turn: AGENT_TITLES.askedBack };
  const open = { byline: AGENT_TITLES.open };

  // The Inbox's reading view, which at 390 px is the whole page.
  for (const [askId, titles] of [
    [seed.askedBackAskId, both],
    [seed.openAskId, open],
  ] as const) {
    await openInboxItem(page, askId);
    await readChips(inboxCard(page, askId), askId, "the Inbox's reading view", titles);
  }

  // The Inbox's drawer, opened over the issue page by `i`: it lists what waits on the reader.
  await gotoIssuePage(page, `/issues/${seed.issueKey}?issue_page=new`);
  await page.waitForLoadState("networkidle");
  await focusThePage(page);
  await page.keyboard.press("i");
  // The drawer's open row is its card; its closed rows are short rows (the design's 9.1; row
  // 58).
  await openDrawerRow(page, seed.openAskId);
  await readChips(
    page.locator(`[data-testid="inbox-drawer"] [data-ask-card="${seed.openAskId}"]`).first(),
    seed.openAskId,
    "the Inbox's drawer",
    open
  );

  // Threads, where the record draws the question as the card.
  await page.goto(`/issues/${seed.issueKey}/threads/${seed.askedBackAskId}?issue_page=new`);
  await expect(page.locator("[data-thread-record]").first()).toBeVisible();
  await page.waitForLoadState("networkidle");
  await readChips(
    page
      .locator(`[data-thread-record] [data-ask-card="${seed.askedBackAskId}"]`)
      .filter({ visible: true })
      .first(),
    seed.askedBackAskId,
    "Threads",
    both
  );

  // The issue page's Conversation, where Answer opens the question's own card on its row.
  await page.goto(`/issues/${seed.issueKey}/conversation?issue_page=new`);
  await expect(nodeRows(page).first()).toBeVisible();
  await page.waitForLoadState("networkidle");
  for (const [askId, titles] of [
    [seed.askedBackAskId, both],
    [seed.openAskId, open],
  ] as const) {
    const row = nodeRow(page, askId).first();
    await expect(row, `the Conversation: the question's row`).toBeVisible();
    await focusRow(page, askId);
    await rowAct(row, "answer").click();
    await readChips(
      row.locator(`[data-ask-card="${askId}"]`).first(),
      askId,
      "the issue page's Conversation",
      titles
    );
  }

  // Dashboard's list, which draws the ask card for what waits on the reader.
  await gotoIssuePage(page, `/issues/${seed.issueKey}/dashboard?issue_page=new`);
  await page.waitForLoadState("networkidle");
  await readChips(
    page
      .locator(`[data-testid^="dashboard-item-"] [data-ask-card="${seed.openAskId}"]`)
      .filter({ visible: true })
      .first(),
    seed.openAskId,
    "Dashboard",
    open
  );
});

/** The windows the swipe row reads: a phone's whole screen, and the phone layout at its widest,
 *  2 px below the split width, where the page draws no reading column and the item's own strip
 *  carries Previous and Next (Verification v35). Each is opened with touch on.
 *
 *  `gesture` is the window whose swipes the browser itself answered, with the overscroll back
 *  gesture that took the reader out of the opened item: those run in the full Chromium, since
 *  the headless shell the projects launch makes no such gesture and would read a page that
 *  still had the fault as a pass (Verification v48, c-swipe). */
const SWIPE_WINDOWS = [
  { gesture: false, height: 844, width: 390 },
  { gesture: true, height: 768, width: PHONE_LAYOUT_WIDTH },
] as const;

/** Swipes one finger `way` across the middle of the opened item, from one side of it to the
 *  other: real touch through Chromium's own input (`e2e/touch.ts`), so the browser's own
 *  scrolling runs under it as it does under a reader's thumb. The middle of the item is the
 *  question's words at every item the row opens: the code block and the table it seeds stand at
 *  the foot of one question, below the fold (`seedSwipeItems`). */
async function swipeItem(page: Page, way: "left" | "right"): Promise<void> {
  const box = await boxOf(paneScroller(page), "the opened item");
  const down = box.y + box.height / 2;
  const near = box.x + 40;
  const far = box.x + box.width - 40;
  const [from, to] = way === "left" ? [far, near] : [near, far];
  await touchDrag(page, { x: from, y: down }, { x: to, y: down }, 0);
}

/** Scrolls the opened item down with a thumb: 320 px up the screen, with the 60 px across that
 *  a thumb's arc carries with it, which is no swipe (`SWIPE_SLOPE`). */
async function scrollItemByThumb(page: Page): Promise<void> {
  const box = await boxOf(paneScroller(page), "the opened item");
  const across = box.x + box.width / 2;
  const down = box.y + box.height * 0.8;
  await touchDrag(page, { x: across, y: down }, { x: across - 60, y: down - 320 }, 0);
}

/** Pans one finger sideways inside `block`, from near its right edge to near its left. */
async function panBlock(page: Page, block: Locator, named: string): Promise<void> {
  const box = await boxOf(block, named);
  const down = box.y + box.height / 2;
  await touchDrag(page, { x: box.x + box.width - 8, y: down }, { x: box.x + 8, y: down }, 0);
}

// In the Inbox's phone layout a horizontal swipe on an opened item opens the item
// beside it (spec v10 R10, c-swipe): a swipe to the left the next, a swipe to the right
// the previous, as Previous and
// Next do; a vertical scroll opens no other item; and a sideways scroll inside a code block or
// a table scrolls that block and opens no other item.
//
// Each window is a desktop Chromium context with touch on and no mobile mode, which is what a
// tri-fold phone's browser is at 1022 px: there Chromium read a swipe to the right as its own
// back gesture, and the page left the Inbox for `/` and then for `about:blank`
// (fault 2). One swipe to
// the right made two navigations there, the page's own to the previous item and the browser's
// to `/`. So every swipe
// reads what the page did: the item it opened, the address it settled at, and every navigation
// of the main frame between the finger landing and the page settling, which must be that one
// item's and no other.
//
// Sequence A opens an item by its address and swipes left, left, right, right; sequence B opens
// a reply by its address and swipes right. Both run at the split width less 2 px in the full
// Chromium, because the headless shell makes no overscroll back gesture at all and would read
// a page that still had the fault as a pass (Verification v48, c-swipe).
// SLOW(>=2s): five items seeded, then two windows, each opened, swiped through five times,
// stepped with Previous and Next, scrolled with a thumb and panned inside its code block and
// its table.
test("a swipe on an opened item opens the next or the previous item @phone", async ({
  baseURL,
  browser,
}) => {
  test.slow();
  const seed = await seedSwipeItems();
  for (const size of SWIPE_WINDOWS) {
    const named = `${size.width}x${size.height}`;
    // The full Chromium this window asks for, launched for it and closed with its context.
    const own = size.gesture ? await chromium.launch({ channel: "chromium" }) : undefined;
    const context = await (own ?? browser).newContext({
      baseURL,
      hasTouch: true,
      viewport: { height: size.height, width: size.width },
    });
    await signIn(context, "alice");
    const page = await context.newPage();
    try {
      await page.goto("/?assignee=everyone");
      await expectInboxRead(page, `${named}: the Inbox's own read answers`);
      await expect(
        page.locator("[data-inbox-row]"),
        `${named}: the five questions and the two reply threads the row seeded`
      ).toHaveCount(7);
      const drawn = await drawnIds(page);
      const [, , third, fourth, fifth] = drawn;
      // The two reply rows in the order the list draws them, which is what makes sequence B's
      // swipe a swipe to the right: the reader goes back from the later row to the one above
      // it, as the owner went back to the reply he had read.
      const [earlierReply, laterReply] = [...seed.replies].sort(
        (left, right) => drawn.indexOf(left) - drawn.indexOf(right)
      );
      if (earlierReply === undefined || laterReply === undefined) {
        throw new Error("the row seeded no two replies");
      }
      expect(
        drawn.indexOf(laterReply) - drawn.indexOf(earlierReply),
        `${named}: the two reply rows stand next to each other in the list`
      ).toBe(1);
      const view = readingView(page);
      /** The Inbox's address as the row reads it: the path and the item it has open. */
      const addressOf = (url: string) => {
        const address = new URL(url);
        return `${address.pathname}?item=${address.searchParams.get("item")}`;
      };
      const opened = async (what: string, id: string) => {
        await expect(view, `${named}: ${what}`).toHaveAttribute("data-inbox-reading-row", id);
        expect(
          addressOf(page.url()),
          `${named}: ${what}, and the address is the Inbox's with it open`
        ).toBe(`/?item=${id}`);
      };
      /** Swipes `way` and reads what the page did: every navigation of the main frame it made,
       *  the item it opened, and the address it settled at. One swipe is one navigation, to
       *  the item it opens: at `f12ea708` a swipe to the right at 1022 px made two, the second
       *  of them to `/`, which took the reader out of the item they had just opened.
       *
       *  The navigations are read first, and whatever the settling threw is thrown after them:
       *  a navigation of the browser's own ends the page's execution context, and the error
       *  that lands then is a helper's, where the addresses the page went to are the reading
       *  that says what happened. */
      const swipeTo = async (way: "left" | "right", what: string, id: string) => {
        const addresses: string[] = [];
        const record = (frame: { url: () => string }) => {
          if (frame !== page.mainFrame()) return;
          addresses.push(frame.url());
        };
        page.on("framenavigated", record);
        let settling: unknown;
        try {
          await swipeItem(page, way);
          // Answers at once where the page stayed, and at the new document where it did not.
          await page.waitForLoadState("domcontentloaded");
          await nextFrames(page);
          await opened(what, id);
          await nextFrames(page);
        } catch (error) {
          settling = error;
        }
        // The navigation that failed the reading lands a moment later: it is waited for and
        // recorded before the reading below, so the row names where the browser went.
        if (settling !== undefined) {
          await page.waitForEvent("framenavigated", { timeout: FIRST_LOOK }).catch(() => undefined);
        }
        await page.waitForLoadState("load").catch(() => undefined);
        page.off("framenavigated", record);
        expect(
          addresses.map(addressOf),
          `${named}: ${what}, in one navigation and no other`
        ).toEqual([`/?item=${id}`]);
        if (settling !== undefined) {
          throw new Error(
            `${named}: ${what}: the page went to ${JSON.stringify(addresses)} and stands at ${page.url()}; the reading after the swipe said: ${String(settling)}`
          );
        }
        expect(
          addressOf(page.url()),
          `${named}: ${what}, and the address it settles at is that item's`
        ).toBe(`/?item=${id}`);
      };

      // Sequence A. Opened by its own address, as a link to the item opens it and as the owner
      // opened his: the entry the view stands on is then the address's own, with nothing of
      // the list under it, which is the entry `leaveView` answers by clearing `?item=`
      // (`inbox/pane-selection.ts`).
      await page.goto(`/?item=${third}&assignee=everyone`);
      await opened("the third item is open", third);

      // No sideways overscroll leaves the item or the page: it is what keeps the browser's own
      // back gesture off a swipe in a window with touch that it does not read as a phone's
      // (fault 2). A browser that runs no such gesture draws the same addresses either way, so
      // the guard is read as well as its answer.
      expect(
        await page.evaluate(() => ({
          root: getComputedStyle(document.documentElement).overscrollBehaviorX,
          scroller: (() => {
            const scroller = document.querySelector('[data-testid="inbox-pane-scroller"]');
            return scroller === null
              ? "no scroller"
              : getComputedStyle(scroller).overscrollBehaviorX;
          })(),
        })),
        `${named}: neither the root nor the item's scroller passes a sideways swipe to the browser`
      ).toEqual({ root: "none", scroller: "none" });
      // The scroller's own `touch-action` is the guard that holds the browser off before the
      // finger has travelled far enough across for the page to read the move as a swipe
      // (`swipe-between-items.ts`'s `SWIPE_READ`). Each swipe below passes that in its first
      // move, which the page then takes from the browser with or without the guard, so the
      // guard is read here as it stands.
      expect(
        await paneScroller(page).evaluate((scroller) => getComputedStyle(scroller).touchAction),
        `${named}: the item's scroller leaves no sideways pan to the browser`
      ).toBe("pan-y pinch-zoom");
      await swipeTo("left", "a swipe to the left opens the next item", fourth);
      await swipeTo("left", "a second swipe to the left opens the item after it", fifth);
      await swipeTo("right", "a swipe to the right opens the previous item", fourth);
      await swipeTo("right", "a second swipe to the right opens the third item again", third);

      // The strip's own two controls open the items the swipes opened.
      const strip = view.locator("[data-inbox-reading-bar]");
      const press = (name: "Next item" | "Previous item") =>
        strip.getByRole("button", { exact: true, name }).click();
      await press("Next item");
      await opened("Next opens the item a swipe to the left opens", fourth);
      await press("Next item");
      await opened("Next opens the item the second swipe to the left opened", fifth);
      await press("Previous item");
      await press("Previous item");
      await opened("Previous opens the items the swipes to the right open", third);

      // A scroll of the reader's own moves the item and opens nothing. It is read on a
      // question, which every seeded one is taller than the screen: a reply thread's own view
      // can be shorter than the screen, and a thumb moves nothing there. The item it opened is
      // read first, two frames after the finger lifted: a step the handler took wrongly has
      // been drawn by then, and it also puts the item back at its top, which the reading of
      // the scroll below would then fail on instead.
      await page.goto(`/?item=${seed.wide.askId}&assignee=everyone`);
      await opened("the item whose question holds the wide blocks is open", seed.wide.askId);
      await scrollItemByThumb(page);
      await nextFrames(page);
      await opened("a scroll down opens no other item", seed.wide.askId);
      expect(
        await settledScrollTop(paneScroller(page)),
        `${named}: the thumb scrolled the item down`
      ).toBeGreaterThan(0);

      // A pan inside a block that holds more across than its box shows moves that block, opens
      // no other item and makes no navigation: the block keeps its own sideways pan under a
      // finger, and the swipe is not read inside one (`inbox/swipe-between-items.ts`'s
      // `pansSideways`). A code block and a table, which R10 names together (c-swipe v52).
      const wideBlocks = [
        ["the code block", inboxCard(page, seed.wide.askId).locator("pre").first()],
        ["the table", inboxCard(page, seed.wide.askId).locator("table").first()],
      ] as const;
      for (const [what, block] of wideBlocks) {
        await block.scrollIntoViewIfNeeded();
        expect(
          await block.evaluate((node) => node.scrollWidth - node.clientWidth),
          `${named}: ${what} holds more across than its box shows`
        ).toBeGreaterThan(0);
        const went: string[] = [];
        const record = (frame: { url: () => string }) => {
          if (frame === page.mainFrame()) went.push(addressOf(frame.url()));
        };
        page.on("framenavigated", record);
        try {
          await panBlock(page, block, what);
          await nextFrames(page);
          await opened(`a pan inside ${what} opens no other item`, seed.wide.askId);
        } finally {
          page.off("framenavigated", record);
        }
        expect(went, `${named}: a pan inside ${what} makes no navigation`).toEqual([]);
        expect(
          await block.evaluate((node) => node.scrollLeft),
          `${named}: the pan scrolled ${what}`
        ).toBeGreaterThan(0);
      }

      // Sequence B, the owner's own case (c-swipe v46 and v48): two reply threads of the
      // default Inbox, no filter and no view. The one the list draws first is opened by its
      // own address, so its read mark lands on it; the read mark drops a reply from the unread
      // state of `GET /api/v1/me/replies` (`replies.go`'s `myRepliesUnread`).
      // Then the row under it is
      // opened, and the reader goes back up to the read one by a swipe to the right and by
      // Previous: each is one navigation, to that reply's own `?item=`, and the page settles
      // there, never at `/`.
      await page.goto(`/?item=${earlierReply}&assignee=everyone`);
      await opened("the reply the list draws first is open", earlierReply);
      // Its read mark has landed once the unread state of the reader's replies no longer holds
      // it: the state the Inbox's count reads, and the one the architect read it leaving.
      await expect
        .poll(
          async () => {
            const answer = await page.request.get("/api/v1/me/replies?kind=reply");
            const read = (await answer.json()) as { rows: { thread_id: string }[] | null };
            return (read.rows ?? []).some((row) => earlierReply.endsWith(row.thread_id));
          },
          {
            message: `${named}: the read reply's own mark has dropped it from the unread replies`,
            timeout: INBOX_READ_WAIT,
          }
        )
        .toBe(false);
      // The list keeps it: the Inbox reads its threads in the state that answers what is in the
      // Inbox, read or not (`inboxThreadsQuery`'s `state: "inbox"`), so the row the reader has
      // open is still a row of the list and the view is still on it.
      await opened("the read reply is still open once its mark has landed", earlierReply);
      // Back to the list first, as the owner was when he opened his reply: the entry under the
      // one the reader opens next is then the Inbox's own, so a browser that takes the swipe
      // as its back gesture leaves the item for the Inbox with nothing open, which is what the
      // owner saw (`/`).
      await page.goto("/?assignee=everyone");
      await page.goto(`/?item=${laterReply}&assignee=everyone`);
      await opened("the reply under it is open", laterReply);
      await swipeTo("right", "a swipe back to the reply the reader read opens it", earlierReply);
      await page.goto(`/?item=${laterReply}&assignee=everyone`);
      await opened("the reply under it is open again", laterReply);
      await readingView(page)
        .locator("[data-inbox-reading-bar]")
        .getByRole("button", { exact: true, name: "Previous item" })
        .click();
      await opened("Previous opens the reply the reader read", earlierReply);
    } finally {
      await context.close();
      await own?.close();
    }
  }
});

/** One control row 26 watches, and how a watcher in the page finds it: the buttons `selector`
 *  matches, and where `words` is given the one whose words are exactly those. The selector names
 *  the block the control stands in on each surface - the state in the card, the sidebar's Review
 *  group on an issue page - and a page draws one of those blocks and not the other, so one
 *  watcher reads every surface. */
interface WatchedControl {
  readonly selector: string;
  readonly words?: string;
}

/** A box as the page drew it, with the words it held then: a control that stands after another
 *  on one line moves when that one's words change width, which the reading of the state chip
 *  beside the failure says. */
interface DrawnBox {
  readonly height: number;
  readonly text: string;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** One box of the chain from a watched control up to the page: what it is, the box it took and,
 *  where it scrolls what it holds, how far it had scrolled and the width its own scrollbar
 *  takes from the room it lays its content out in. A control moves when a box above it moves,
 *  scrolls, or is laid out in another width, so the chain is the reading that says which one
 *  did. */
interface ChainBox {
  readonly bar: number;
  readonly height: number;
  readonly name: string;
  readonly scrollLeft: number;
  readonly scrollTop: number;
  readonly scrolls: boolean;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** What the watcher read of one control at one frame: the moment of the reading, down the page's
 *  own clock, the chain of boxes from the control up to the page, and the blocks drawn above it
 *  in its column - every box that stands before one of that chain and ends above the control,
 *  which is what holds it where it is down the column. */
interface PlaceRead {
  readonly above: readonly string[];
  readonly at: number;
  readonly chain: readonly ChainBox[];
}

/** One thing the page read, as the browser timed it: what asked for it, its path, and the
 *  moment its bytes were in. A control that moves moves because something landed - a read, or
 *  the code of a part of the page the browser fetches after the first paint - so the row prints
 *  what landed between its two readings. */
interface LandedRead {
  readonly at: number;
  readonly kind: string;
  readonly path: string;
}

/** What the watcher kept for one control over one load: where it stood at the first frame that
 *  drew it, where it stands at the last frame read, the farthest it has stood from its first
 *  place since, and the width the page had to lay it out in at each of the two readings - a
 *  scrollbar coming or going changes that width and moves every column with it, which is the
 *  page's room and no control's place. The two readings that say why it moved come with them:
 *  the one taken at the first frame that drew it, and the one at the frame it stood farthest
 *  from there, which is the same reading where it never moved. */
interface ControlTrack {
  readonly farthestPlace: PlaceRead;
  readonly first: DrawnBox;
  readonly firstPlace: PlaceRead;
  readonly firstRoom: number;
  readonly last: DrawnBox;
  readonly lastRoom: number;
  readonly moved: number;
}

/** Spec R2's three controls of an approval request, found on every surface that draws them: the
 *  request's state chip, which is the first button of the block that holds the state, and the
 *  two that answer it, each found by its own words. Each selector names the one block of each
 *  surface the control stands in - the card in the Inbox's reading pane, the sidebar's Review
 *  group on an issue page - and a page draws one of those blocks and not the other, so no
 *  reading is of another surface's copy of the control. */
const APPROVAL_CONTROL_WATCH: Record<string, WatchedControl> = {
  Approve: {
    selector:
      '[data-testid="inbox-pane"] [data-ask-box-controls] button, [data-testid="issue-review"] button',
    words: "Approve",
  },
  "Request changes": {
    selector:
      '[data-testid="inbox-pane"] [data-ask-box-controls] button, [data-testid="issue-review"] button',
    words: "Request changes",
  },
  "the state chip": {
    selector:
      '[data-testid="inbox-pane"] [data-approval-state] button, [data-testid="issue-review"] button',
  },
};

// What row 26's init script keeps on the page's window.
declare global {
  interface Window {
    /** Everything the page read, in the order the browser timed it in (`watchForMoves`). */
    __approvalLanded?: LandedRead[];
    /** Where each watched control was first drawn, where it stands and how far it has moved
     *  since, kept frame by frame from the page's first (`watchForMoves`). */
    __approvalTracks?: Record<string, ControlTrack>;
  }
}

/**
 * Watches each control of `controls` every frame, through every load: a control that is first
 * drawn in one place and then flows to another is the fault row 26 reads, so the watch keeps
 * where each stood when it was first drawn and the farthest it has moved from there. An init
 * script, so a reload watches again from its own first frame.
 *
 * Nothing is forgiven: a place read once is the place the control keeps, whatever moves it -
 * a read landing, the page's own type swapping from its fallback, a box above it growing
 * (Verification v40). Each surface draws its controls only once their place and their width
 * are settled, which is what makes that bound one a page can keep.
 *
 * With each place it keeps the reading that says what moved it: the chain of boxes the control
 * hangs from, each with its box, its scroll and the width its scrollbar takes, and the blocks
 * drawn above it in its column, read at the first frame that drew the control and again at the
 * frame it stood farthest from there. Those two readings cost a walk of the page each, and
 * only on a frame that moved the control, so the watch stays a watch and not a load of its own.
 */
async function watchForMoves(page: Page, controls: Record<string, WatchedControl>): Promise<void> {
  await page.addInitScript((watched: Record<string, WatchedControl>) => {
    const tracks: Record<string, ControlTrack> = {};
    window.__approvalTracks = tracks;
    // Everything the page reads, by the browser's own timings: the reads its code sends, and
    // the code of a part of the page the browser fetches after the first paint - the margin's
    // own (`web/src/features/margin/MarginColumn.tsx`), which is where today's issue page draws
    // the sidebar these controls stand in.
    const landed: LandedRead[] = [];
    window.__approvalLanded = landed;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        if (!(entry instanceof PerformanceResourceTiming)) continue;
        landed.push({
          at: Math.round(entry.responseEnd),
          kind: entry.initiatorType,
          path: new URL(entry.name, location.href).pathname,
        });
      }
    }).observe({ buffered: true, type: "resource" });
    // What a box is, for the reading: its tag, with the attributes a page names its own boxes
    // by, which is what tells the page's own column from the margin's.
    const nameOf = (element: Element) =>
      `${element.tagName.toLowerCase()}${[...element.attributes]
        .filter((attribute) => attribute.name === "id" || attribute.name.startsWith("data-"))
        .map((attribute) =>
          attribute.value === ""
            ? `[${attribute.name}]`
            : `[${attribute.name}=${attribute.value.slice(0, 24)}]`
        )
        .join("")}`;
    const chainBoxOf = (element: Element): ChainBox => {
      const rect = element.getBoundingClientRect();
      const style = getComputedStyle(element);
      const borders =
        Number.parseFloat(style.borderLeftWidth) + Number.parseFloat(style.borderRightWidth);
      const across = element instanceof HTMLElement ? element.offsetWidth : rect.width;
      return {
        bar: Math.round(across - element.clientWidth - borders),
        height: Math.round(rect.height),
        name: nameOf(element),
        scrollLeft: Math.round(element.scrollLeft),
        scrollTop: Math.round(element.scrollTop),
        scrolls: element.scrollHeight > element.clientHeight + 1,
        width: Math.round(rect.width),
        x: Math.round(rect.x),
        y: Math.round(rect.y),
      };
    };
    const placeRead = (drawn: Element, box: DrawnBox): PlaceRead => {
      const chain: ChainBox[] = [];
      const above: string[] = [];
      // The blocks above it are read up to the box that scrolls its column and no further: what
      // stands above that box is another column's, and carries this control nowhere.
      let inTheColumn = true;
      for (let step: Element | null = drawn; step !== null; step = step.parentElement) {
        const read = chainBoxOf(step);
        chain.push(read);
        if (inTheColumn) {
          for (
            let before = step.previousElementSibling;
            before !== null;
            before = before.previousElementSibling
          ) {
            const rect = before.getBoundingClientRect();
            if (rect.width === 0 || rect.height === 0 || rect.bottom > box.y + 1) continue;
            above.push(
              `${nameOf(before)} ${Math.round(rect.width)}x${Math.round(rect.height)} at (${Math.round(rect.x)}, ${Math.round(rect.y)})`
            );
          }
        }
        if (read.scrolls) inTheColumn = false;
      }
      return { above, at: Math.round(performance.now()), chain };
    };
    const read = () => {
      const room = document.documentElement.clientWidth;
      // Approve and Request changes share a selector, so each selector is looked up once a
      // frame: nothing changes the page inside one frame's callback.
      const found = new Map<string, Element[]>();
      for (const [name, { selector, words }] of Object.entries(watched)) {
        let all = found.get(selector);
        if (all === undefined) {
          all = [...document.querySelectorAll(selector)];
          found.set(selector, all);
        }
        const drawn = all.find(
          (each) => words === undefined || (each.textContent ?? "").trim() === words
        );
        if (drawn === undefined) continue;
        const rect = drawn.getBoundingClientRect();
        // A control the page holds but draws nowhere - the sidebar's groups while the window
        // folds them - has no place to keep.
        if (rect.width === 0 && rect.height === 0) continue;
        const box = {
          height: rect.height,
          text: (drawn.textContent ?? "").trim(),
          width: rect.width,
          x: rect.x,
          y: rect.y,
        };
        const kept = tracks[name];
        if (kept === undefined) {
          const place = placeRead(drawn, box);
          tracks[name] = {
            farthestPlace: place,
            first: box,
            firstPlace: place,
            firstRoom: room,
            last: box,
            lastRoom: room,
            moved: 0,
          };
          continue;
        }
        const moved = Math.max(Math.abs(box.x - kept.first.x), Math.abs(box.y - kept.first.y));
        tracks[name] = {
          farthestPlace: moved > kept.moved ? placeRead(drawn, box) : kept.farthestPlace,
          first: kept.first,
          firstPlace: kept.firstPlace,
          firstRoom: kept.firstRoom,
          last: box,
          lastRoom: room,
          moved: Math.max(kept.moved, moved),
        };
      }
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  }, controls);
}

/** What the watcher kept of this load: each control's track, and everything the page read. */
function tracksOf(
  page: Page
): Promise<{ landed: LandedRead[]; tracks: Record<string, ControlTrack | undefined> }> {
  return page.evaluate(() => ({
    landed: window.__approvalLanded ?? [],
    tracks: window.__approvalTracks ?? {},
  }));
}

/** Where a box stood at one reading, to the whole pixel. */
function placeOf(box: DrawnBox): string {
  return `(${Math.round(box.x)}, ${Math.round(box.y)})`;
}

/** Checks that each control the watch reads (`APPROVAL_CONTROL_WATCH`) was drawn and moved at
 *  most a pixel from where it was first drawn; `describe` says where it stood, for the
 *  failure's message. */
function expectControlsHeld(
  named: string,
  tracks: Record<string, ControlTrack | undefined>,
  describe: (control: string, track: ControlTrack) => string
): void {
  for (const control of Object.keys(APPROVAL_CONTROL_WATCH)) {
    const track = tracks[control];
    if (track === undefined) throw new Error(`${named}: ${control} was never drawn`);
    expect(track.moved, describe(control, track)).toBeLessThanOrEqual(1);
  }
}

/** One reading of where a control hung, as one line: the chain from the control out to the
 *  page, each box with the room it took, and a box that scrolls with its scroll and the width
 *  its scrollbar takes from that room. */
function chainWords(chain: readonly ChainBox[]): string {
  return chain
    .map(
      (box) =>
        `${box.name} ${box.width}x${box.height} at (${box.x}, ${box.y})${
          box.scrolls
            ? ` scrolled to ${box.scrollTop},${box.scrollLeft} with a bar of ${box.bar} px`
            : ""
        }`
    )
    .join(" < ");
}

/** Why a control moved, in the two readings the watcher kept of it and what landed between
 *  them: where it hung when it was first drawn, where it hung when it stood farthest from
 *  there, what was drawn above it in its column at each, and every read and every piece of the
 *  page's own code that landed in between. */
function whatMovedIt(track: ControlTrack, landed: readonly LandedRead[]): string {
  const between = landed
    .filter((read) => read.at >= track.firstPlace.at && read.at <= track.farthestPlace.at)
    .map((read) => `${read.kind} ${read.path} at ${read.at} ms`);
  return [
    `\n    first drawn at ${track.firstPlace.at} ms in ${chainWords(track.firstPlace.chain)}`,
    `    with ${JSON.stringify(track.firstPlace.above)} above it in its column`,
    `    farthest at ${track.farthestPlace.at} ms in ${chainWords(track.farthestPlace.chain)}`,
    `    with ${JSON.stringify(track.farthestPlace.above)} above it in its column`,
    `    and ${JSON.stringify(between)} landing between the two readings`,
  ].join("\n");
}

/** One surface row 26 loads an approval request on. */
interface ApprovalSurface {
  readonly address: (seed: OpenAskSeed) => string;
  /** Where the three controls stand on it: the card in the Inbox's reading pane, the sidebar's
   *  Review group on either issue page. */
  readonly inTheCard: boolean;
  /** Whether the sidebar it draws those controls in stands at the head of the margin's column,
   *  whose code the browser fetches after the first paint (`MARGIN_CODE`): today's issue page's
   *  does, and the row holds that code back there to read the page in the state it leaves it in.
   *  The new page draws its sidebar in a slot of its own, and its own code is loaded with the
   *  margin's, so holding that code back would leave the whole page undrawn and read nothing. */
  readonly inTheMargin: boolean;
  readonly name: string;
}

const APPROVAL_SURFACES: readonly ApprovalSurface[] = [
  {
    address: (seed) => `/?item=${seed.askId}&assignee=everyone`,
    inTheCard: true,
    inTheMargin: false,
    name: "the Inbox's reading pane",
  },
  {
    address: (seed) => `/issues/${seed.issueKey}`,
    inTheCard: false,
    inTheMargin: true,
    name: "today's issue page",
  },
  {
    address: (seed) => `/issues/${seed.issueKey}?issue_page=new`,
    inTheCard: false,
    inTheMargin: false,
    name: "the new issue page",
  },
];

/** Opens the sidebar where the window folds it to one line of its group names (from 761 to
 *  1279 px, the design's 11.2, an accepted departure): the groups stay mounted while folded and
 *  are drawn nowhere, so the Review group has no place to keep until the fold is open. */
async function openFoldedSidebar(page: Page, named: string): Promise<void> {
  const fold = page.locator("[data-sidebar-fold]").first();
  const state = await settledState(`${named}: the sidebar`, [
    ["folded", fold.and(page.locator('[data-sidebar-fold="folded"]'))],
    ["open", fold.and(page.locator('[data-sidebar-fold="open"]'))],
    ["whole", page.locator("[data-issue-sidebar]")],
  ]);
  if (state !== "folded") return;
  await fold.getByRole("button").first().click();
  await expect(
    page.locator('[data-sidebar-fold="open"]').first(),
    `${named}: the fold opens`
  ).toBeVisible();
}

/** The largest step of the design's spacing scale (Part 3, 15.1), which is the most the card
 *  leaves between a block and the one drawn right after it. */
const CARD_BLOCK_STEP = 32;

/** How the approval's state follows the question in the card (design 9.6 row 2): the space
 *  between the foot of the last line of words above it and the state's top, what that block is,
 *  and everything else of the card drawn in the band between them, which must be nothing.
 *
 *  The block above the state is the question, or the one line of the request's own heading the
 *  card draws under it - the link naming the document the request covers and its version
 *  (`data-ask-approval-link`, `ask-body/AskBody.tsx`), which belongs to the question and not to
 *  the state. The foot is read from the lines of words rather than from the block's box: a
 *  paragraph's own bottom margin falls outside that box. */
async function aboveTheState(
  page: Page
): Promise<{ above: string; between: string[]; gap: number }> {
  return page.evaluate(() => {
    const question = document.querySelector('[data-testid="pane-approval-question"]');
    const state = document.querySelector("[data-approval-state]");
    if (question === null || state === null) {
      throw new Error("the card draws the question and the approval's state");
    }
    const card = question.closest("[data-ask-card]") ?? document.body;
    const link = card.querySelector("[data-ask-approval-link]");
    const above = link ?? question;
    // The foot of its last line of words: a range over a block's text gives one rect for each
    // line it draws.
    const lines = document.createRange();
    lines.selectNodeContents(above);
    const drawn = [...lines.getClientRects()].filter((rect) => rect.height > 0);
    const foot = drawn[drawn.length - 1]?.bottom ?? above.getBoundingClientRect().bottom;
    const top = state.getBoundingClientRect().top;
    const between = [...card.querySelectorAll("*")]
      .filter(
        (element) =>
          !element.contains(above) &&
          !element.contains(state) &&
          !above.contains(element) &&
          !state.contains(element) &&
          element !== above
      )
      .filter((element) => {
        const box = element.getBoundingClientRect();
        return box.width > 0 && box.height > 0 && box.top >= foot - 1 && box.bottom <= top + 1;
      })
      .map(
        (element) =>
          `<${element.tagName.toLowerCase()} class="${element.getAttribute("class") ?? ""}">`
      );
    return {
      above: link === null ? "the question" : "the link to the document the request covers",
      between,
      gap: top - foot,
    };
  });
}

/** The three controls where the surface draws them, which is what spec R2 names: in the card the
 *  state chip stands in the block right after the question and the two answers in the answer
 *  controls, pinned to the pane's foot while there is no reply and under the document and the
 *  thread with replies; on an issue page all three stand in the sidebar's Review group. */
async function expectApprovalPlaces(
  page: Page,
  surface: ApprovalSurface,
  seed: OpenAskSeed,
  replies: number,
  named: string
): Promise<void> {
  if (!surface.inTheCard) {
    const review = page.locator('[data-testid="issue-review"]').first();
    await expect(review, `${named}: the sidebar's Review group`).toBeVisible();
    await expect(
      review.locator("button").first(),
      `${named}: the state chip in the Review group`
    ).toBeVisible();
    for (const name of APPROVAL_CONTROLS) {
      await expect(
        review.getByRole("button", { name: new RegExp(`^${name}\\b`) }).first(),
        `${named}: ${name} in the Review group`
      ).toBeVisible();
    }
    return;
  }
  const pane = inboxPane(page);
  const state = await boxOf(pane.locator("[data-approval-state]").first(), `${named}: the state`);
  const controls = pane.locator("[data-ask-box-controls]").first();
  for (const name of APPROVAL_CONTROLS) {
    await expect(
      controls.getByRole("button", { exact: true, name }),
      `${named}: ${name} in the answer controls`
    ).toBeVisible();
  }
  const panel = await boxOf(
    pane.locator("[data-approval-panel]").first(),
    `${named}: the document`
  );
  // Right after the question (design 9.6 row 2): the state follows the last line of the block
  // above it - the question, or the request's own line naming the document it covers - with
  // nothing of the card drawn between them and within one step of the design's scale, and it
  // stands over the document the card holds.
  const after = await aboveTheState(page);
  expect(
    after.between,
    `${named}: what the card draws between ${after.above} and the state`
  ).toEqual([]);
  expect(
    after.gap,
    `${named}: the state stands ${after.gap} px under the last line of ${after.above}`
  ).toBeGreaterThanOrEqual(0);
  expect(
    after.gap,
    `${named}: the state stands ${after.gap} px under the last line of ${after.above}`
  ).toBeLessThanOrEqual(CARD_BLOCK_STEP);
  expect(
    panel.y - (state.y + state.height),
    `${named}: the state stands over the document the card holds`
  ).toBeGreaterThanOrEqual(0);
  if (replies === 0) {
    const pinned = pane.locator("[data-ask-pinned-answer]").first();
    await expect(
      pinned.locator("[data-ask-box-controls]").first(),
      `${named}: the answer controls pinned at the pane's foot`
    ).toBeVisible();
    const foot = await boxOf(pinned, `${named}: the pinned foot`);
    const column = await boxOf(paneScroller(page), `${named}: the pane's scroller`);
    // A card shorter than the pane has no foot to be pinned to: the block stands where it is
    // drawn, under the card, which is its place there too. Where the card is taller, the block
    // sticks at the foot of the column, as row 18 reads it over a document of 100,000 px.
    const overflows = await paneScroller(page).evaluate(
      (scroller) => scroller.scrollHeight > scroller.clientHeight + 1
    );
    if (overflows) {
      expect(
        Math.abs(foot.y + foot.height - (column.y + column.height)),
        `${named}: the pinned foot stands at the foot of the pane`
      ).toBeLessThanOrEqual(2);
    }
    return;
  }
  const thread = await boxOf(page.getByTestId(`thread-${seed.askId}`), `${named}: the thread`);
  const line = await boxOf(controls, `${named}: the answer controls`);
  expect(
    thread.y - (panel.y + panel.height),
    `${named}: the thread stands under the document`
  ).toBeGreaterThanOrEqual(-1);
  expect(
    line.y - (thread.y + thread.height),
    `${named}: the answer controls stand under the thread`
  ).toBeGreaterThanOrEqual(-1);
}

const ROW_26 = "row 26: an approval's controls do not move after a load";

/** The margin's own code, which the browser fetches after the page's first paint
 *  (`web/src/features/margin/MarginColumn.tsx`, one `import()` behind a Suspense). Today's
 *  issue page draws its sidebar - the approval's state, Approve and Request changes in it - at
 *  the head of the margin's column, so a page that draws that sidebar before this code lands
 *  draws it in its own column and has the margin take it away a frame later. Row 26 holds the
 *  code back on purpose, so it reads that state on every run rather than on the runs a loaded
 *  machine put it in. */
const MARGIN_CODE = /\/assets\/margin[-.][^/]*\.js$/i;

// Row 26 of Verification v39, "an approval's controls do not move after a load".
// Approve, the approved-version label and Request changes each stand in the place spec R2
// names and hold it: the box drawn in the first frame
// is the box it stands in once the page has settled, with the page's reads held back and then
// released, so every read lands under a drawn page.
// SLOW(>=2s): two requests seeded, then three surfaces at each width, each loaded twice with its
// reads held and released.
test(`${ROW_26} @phone`, async ({ page }) => {
  // Thirty-six loads under a mouse, twelve on the phone, each watched frame by frame.
  test.slow();
  test.setTimeout(600_000);
  const seeds = [
    { replies: 0, seed: await seedApprovalWithReplies(0) },
    { replies: 3, seed: await seedApprovalWithReplies(3) },
  ];
  await watchForMoves(page, APPROVAL_CONTROL_WATCH);
  const reads = await gate(page, "GET", (path) => path.startsWith("/api/v1/"), "pass");
  const marginCode = await gate(page, "GET", (path) => MARGIN_CODE.test(path), "pass");
  // Every piece of code the page asks the server for, so a run on a build that names the
  // margin's chunk otherwise says which names it did ask for rather than reading a page
  // nothing was held back from.
  const codeAsked: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (path.endsWith(".js")) codeAsked.push(path);
  });
  for (const { replies, seed } of seeds) {
    const asked = replies === 0 ? "with no reply" : "with three replies";
    for (const surface of APPROVAL_SURFACES) {
      // The widths of this run: the project's own name decides them, never the page.
      for (const width of widths()) {
        await at(page, width);
        for (const load of ["loaded", "loaded again"]) {
          const named = `${surface.name}, the request ${asked}, at ${width} px, ${load}`;
          // Held back over the page's first frames, so the page draws what it has before its
          // reads answer, and released with the page on the screen.
          reads.set("hold");
          // The margin's own code with them, on the one surface whose sidebar stands in the
          // margin's column: held until the page has drawn its own body, so the sidebar's place
          // is read on a page that has already drawn, which is row 26's fault at `929e82fb` -
          // the sidebar drawn in the page's own column, then taken into the margin's.
          if (surface.inTheMargin) marginCode.set("hold");
          const codeAskedBefore = codeAsked.length;
          if (load === "loaded") await page.goto(surface.address(seed));
          else await page.reload();
          await nextFrames(page);
          reads.set("pass");
          // The body's own box at the frame it was first drawn in, where the margin's code is
          // still held: the page is laid out in what is left of the window beside the margin's
          // column, so a column that takes no room until its code lands leaves the body a
          // column too wide and narrows it when it does (Verification v57). Read on today's
          // page at 1440 px, the width the margin keeps a column at.
          const bodyReads = surface.inTheMargin && width === 1440;
          let bodyFirst: { readonly width: number; readonly x: number } | undefined;
          if (surface.inTheMargin) {
            // The page's own body, which the reads just released draw: the header it draws its
            // title in. Everything the page can draw without the margin stands before the
            // margin's code is let through.
            await expect(
              page.locator("[data-issue-header]").first(),
              `${named}: the page's own body`
            ).toBeVisible({ timeout: INBOX_READ_WAIT });
            await nextFrames(page);
            if (bodyReads) {
              bodyFirst = await boxOf(page.getByTestId("main-content"), `${named}: the body`);
            }
            const codeThisLoad = codeAsked.slice(codeAskedBefore);
            expect(
              codeThisLoad.filter((path) => MARGIN_CODE.test(path)).length,
              `${named}: the load asked the server for the margin's own code, of ${JSON.stringify(codeThisLoad)}`
            ).toBeGreaterThan(0);
            marginCode.set("pass");
          }
          if (!surface.inTheCard) await openFoldedSidebar(page, named);
          const scope = surface.inTheCard
            ? inboxPane(page)
            : page.locator('[data-testid="issue-review"]').first();
          for (const name of APPROVAL_CONTROLS) {
            await expect(
              scope.getByRole("button", { name: new RegExp(`^${name}\\b`) }).first(),
              `${named}: ${name} is drawn`
            ).toBeVisible({ timeout: INBOX_READ_WAIT });
          }
          await page.waitForLoadState("networkidle");
          await nextFrames(page);
          const { landed, tracks } = await tracksOf(page);
          // What stands before a control on its line, for one that moved sideways: the chip's
          // words and the width they took at each of the two readings.
          const chip = tracks["the state chip"];
          const before =
            chip === undefined
              ? ""
              : `; the state chip was "${chip.first.text}" ${Math.round(chip.first.width)} px wide and is "${chip.last.text}" ${Math.round(chip.last.width)} px`;
          expectControlsHeld(
            named,
            tracks,
            (control, track) =>
              `${named}: ${control} was first drawn at ${placeOf(track.first)} in ${track.firstRoom} px of room and stands at ${placeOf(track.last)} in ${track.lastRoom} px${before}${whatMovedIt(track, landed)}`
          );
          if (bodyFirst !== undefined) {
            // The body stands where it was drawn: the margin's column keeps its room while its
            // code loads, so nothing of the page is laid out in a window it does not keep
            // (Verification v57). At `b959aba2` the body was 384 px wider until that code
            // landed and then narrowed, which moved every line of it.
            const bodyNow = await boxOf(page.getByTestId("main-content"), `${named}: the body`);
            const edges = `the body was drawn from ${Math.round(bodyFirst.x)} to ${Math.round(bodyFirst.x + bodyFirst.width)} px and stands from ${Math.round(bodyNow.x)} to ${Math.round(bodyNow.x + bodyNow.width)} px`;
            expect(
              Math.abs(bodyNow.x - bodyFirst.x),
              `${named}: the body's left edge held, where ${edges}`
            ).toBeLessThanOrEqual(1);
            expect(
              Math.abs(bodyNow.x + bodyNow.width - (bodyFirst.x + bodyFirst.width)),
              `${named}: the body's right edge held, where ${edges}`
            ).toBeLessThanOrEqual(1);
          }
          await expectApprovalPlaces(page, surface, seed, replies, named);
        }
      }
    }
  }
});

/** The read the Dashboard's list of what waits on the reader is built from: the issue's asks,
 *  read once with `issueAsksQuery` (`state=all`), whose `select` keeps the open rows
 *  (`dashboard/useWaitingItems.ts`). The list draws nothing until that read has
 *  answered, and fills the column it stands in when it does. Row 26 holds it back to put the
 *  page in the state where the Review group's place is still
 *  to be filled from above, on every run rather than on the runs a loaded machine put it in. */
const WAITING_READ = /^\/api\/v1\/issues\/[^/]+\/asks$/;

/** The new issue page, the surface row 26's Dashboard readings load. */
const NEW_ISSUE_PAGE = APPROVAL_SURFACES[2];

/** Root R43's bound for what stands on the first screen: 2.5 s of the navigation. Where the
 *  Review group stands on that screen - from 761 px up, beside the body rather than after it -
 *  its wait for a page with no read out ends there, whatever the page is still reading
 *  (Verification v58; `IssueSidebarGroups.tsx`'s `FIRST_SCREEN_LIMIT_MS`). */
const FIRST_SCREEN_MS = 2_500;

/** How long the row waits for the group that bound holds: far longer than the bound, so a group
 *  that is never drawn is read as one drawn past the bound rather than as a row that ran out of
 *  patience. */
const FIRST_SCREEN_WAIT = 15_000;

/** How long the row gives the page to go quiet on the network before it takes its last
 *  reading. */
const SETTLE_WAIT = 15_000;

// Row 26's third reading (Verification v55): the same three controls on an issue whose
// Dashboard is of real length, on the new page. At 390 px the sidebar stands after the body
// (the design's 11.2), so everything the Dashboard draws stands above the group: at `929e82fb`
// Approve was first drawn at y 2,375 and stood at 12,542 once the Dashboard's list
// had filled, with no scroll.
// The row holds that list's own read back over the page's first frames, so the group is read in
// that state on every run.
// SLOW(>=2s): an issue of nine asks seeded, then two widths, each loaded twice.
test(`${ROW_26}, an issue whose Dashboard is of real length @phone`, async ({ page }) => {
  test.slow();
  test.setTimeout(600_000);
  const seed = await seedApprovalOnALongDashboard();
  await watchForMoves(page, APPROVAL_CONTROL_WATCH);
  const reads = await gate(page, "GET", (path) => path.startsWith("/api/v1/"), "pass");
  // After the reads' own gate, so this narrower route takes the list's read first: Playwright
  // offers a request to the handlers in the order their routes were made, newest first.
  const waiting = await gate(page, "GET", (path) => WAITING_READ.test(path), "pass");
  // The phone's width, where the sidebar stands after the body and the whole Dashboard stands
  // above the Review group, and 1440 px, where the group stands in a column of its own beside
  // it (Verification v55); the `iphone` project reads the phone's width, with touch.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const load of ["loaded", "loaded again"]) {
      const named = `the new issue page on a Dashboard of real length, at ${width} px, ${load}`;
      reads.set("hold");
      waiting.set("hold");
      if (load === "loaded") await page.goto(NEW_ISSUE_PAGE.address(seed));
      else await page.reload();
      await nextFrames(page);
      // Every read but the Dashboard's list, so the page draws its body and the sidebar with
      // the column above the group still to fill.
      reads.set("pass");
      const review = page.locator('[data-testid="issue-review"]').first();
      await expect(review, `${named}: the sidebar's Review group`).toBeVisible({
        timeout: INBOX_READ_WAIT,
      });
      await expect(
        review.locator("[data-approval-loading]").or(review.getByRole("button")).first(),
        `${named}: the group holds its place while the Dashboard's list is still to come`
      ).toBeVisible({ timeout: INBOX_READ_WAIT });
      if (width === 1440) {
        // The group stands on the first screen at this width, so it is drawn within root R43's
        // 2.5 s of the navigation whatever the page is still reading: the Dashboard's list is
        // still held back here, and its own wait ends at that bound (Verification v58). The
        // wait below is the row's own patience, far longer than the bound, so a group that is
        // never drawn fails on the bound's words and not on a timeout of its own.
        for (const name of APPROVAL_CONTROLS) {
          await expect(
            review.getByRole("button", { name: new RegExp(`^${name}\\b`) }).first(),
            `${named}: ${name} is drawn within root R43's ${FIRST_SCREEN_MS} ms of the navigation, with the Dashboard's list still to come`
          ).toBeVisible({ timeout: FIRST_SCREEN_WAIT });
        }
        // The watch reads the page frame by frame, so the frame that drew the controls is read
        // before what it holds is asked for.
        await nextFrames(page);
        const drawn: Record<string, ControlTrack | undefined> = await page.evaluate(
          () => window.__approvalTracks ?? {}
        );
        for (const control of Object.keys(APPROVAL_CONTROL_WATCH)) {
          const track = drawn[control];
          if (track === undefined) throw new Error(`${named}: ${control} was never drawn`);
          expect(
            track.firstPlace.at,
            `${named}: ${control} was drawn ${track.firstPlace.at} ms after the navigation, with the Dashboard's list still to come`
          ).toBeLessThanOrEqual(FIRST_SCREEN_MS);
        }
      }
      // The list now, which fills the column above the group in one go.
      waiting.set("pass");
      await expect(
        page.getByTestId("dashboard-waiting-count"),
        `${named}: the Dashboard's list of what waits`
      ).toBeVisible({ timeout: INBOX_READ_WAIT });
      for (const name of APPROVAL_CONTROLS) {
        await expect(
          review.getByRole("button", { name: new RegExp(`^${name}\\b`) }).first(),
          `${named}: ${name} is drawn`
        ).toBeVisible({ timeout: INBOX_READ_WAIT });
      }
      // The page's own quiet, bounded: a page that never stops reading - one whose read is
      // sent again every 300 ms, as the seventh control's is - never goes quiet on the
      // network, and what the watcher holds is every frame since each control was first drawn,
      // not this moment alone.
      await page.waitForLoadState("networkidle", { timeout: SETTLE_WAIT }).catch(() => undefined);
      await nextFrames(page);
      const { landed, tracks } = await tracksOf(page);
      expectControlsHeld(
        named,
        tracks,
        (control, track) =>
          `${named}: ${control} was first drawn at ${placeOf(track.first)} in ${track.firstRoom} px of room and stands at ${placeOf(track.last)} in ${track.lastRoom} px${whatMovedIt(track, landed)}`
      );
      await expectApprovalPlaces(page, NEW_ISSUE_PAGE, seed, 0, named);
    }
  }
});

// Row 26's fourth reading (Verification v56): a group drawn only once
// what stands above it has landed must say so. A reader who jumps to the Review group before
// then - by the `#` of the group, which is what a link to it carries - finds its place with a
// line saying it is loading in the group's own box, and not an empty place.
// SLOW(>=2s): an issue of nine asks seeded, then one load with the Dashboard's list held back.
test(`${ROW_26}, the Review group says it is loading until what stands above it has landed @phone`, async ({
  page,
}) => {
  test.slow();
  test.setTimeout(300_000);
  const seed = await seedApprovalOnALongDashboard();
  const reads = await gate(page, "GET", (path) => path.startsWith("/api/v1/"), "pass");
  const waiting = await gate(page, "GET", (path) => WAITING_READ.test(path), "pass");
  const named = "the new issue page on a Dashboard of real length, at 390 px, loaded";
  await at(page, 390);
  reads.set("hold");
  waiting.set("hold");
  await page.goto(NEW_ISSUE_PAGE.address(seed));
  await nextFrames(page);
  reads.set("pass");
  await expect(
    page.locator('[data-testid="issue-column"]').first(),
    `${named}: the page's own column`
  ).toBeVisible({ timeout: INBOX_READ_WAIT });
  // The reader jumps to the group, as a link to it does, while the Dashboard's list is still
  // to come.
  await page.evaluate(() => {
    window.location.hash = "issue-sidebar-review";
  });
  await nextFrames(page);
  const review = page.locator('[data-testid="issue-review"]').first();
  const loading = review.locator("[data-approval-loading]").first();
  await expect(
    loading,
    `${named}: the group's own box holds the line saying it is loading`
  ).toBeVisible({ timeout: INBOX_READ_WAIT });
  await expect(
    loading,
    `${named}: the reader who jumped to the group is looking at that line`
  ).toBeInViewport();
  const place = await boxOf(review, `${named}: the group's box`);
  expect(
    place.height,
    `${named}: the group's place is ${place.height} px tall, not empty`
  ).toBeGreaterThan(0);
  // The list lands, and the controls take the place the line held.
  waiting.set("pass");
  for (const name of APPROVAL_CONTROLS) {
    await expect(
      review.getByRole("button", { name: new RegExp(`^${name}\\b`) }).first(),
      `${named}: ${name} stands where the line stood`
    ).toBeVisible({ timeout: INBOX_READ_WAIT });
  }
  await expect(loading, `${named}: the line is gone once the controls are drawn`).toHaveCount(0);
});

/** Whether the picture of the document's first section has loaded: `complete` with a size of
 *  its own, which is what the browser knows only once the bytes are in. That picture alone,
 *  because a document's pictures load as the reader reaches them (`loading="lazy"`) and the
 *  rest of this one stand thousands of pixels below the window; the first stands on the first
 *  screen at every width, so its bytes are the ones that land while the reader watches. */
async function firstPictureLoaded(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const picture = document.querySelector<HTMLImageElement>("[data-dispatch-doc-picture] img");
    return picture?.complete === true && picture.naturalWidth > 0;
  });
}

/**
 * Every reference title the pane draws: the title's own box, the boxes of its lines, where the
 * words before it end and where the words after it begin, and whether its own box cuts its
 * words. With the pane's scroller: its content box, how much more it holds across than that box
 * shows, and what stands past its right edge, which is what such an overflow is made of.
 */
async function referenceTitlesOf(page: Page) {
  return page.evaluate(() => {
    const pane = document.querySelector('[data-testid="inbox-pane"]');
    const scroller = document.querySelector('[data-testid="inbox-pane-scroller"]');
    if (pane === null || scroller === null) return null;
    const round = (value: number) => Math.round(value * 10) / 10;
    // Which drawing of the document panel this reading is of, and how wide that panel stands.
    // The window change at the split width swaps the Inbox's layout, and the panel can be
    // mounted again and draw its references afresh; a panel drawn again carries a number of
    // its own, since the mark is written once per element and a new element has none.
    const counters = window as unknown as { dispatchPanelMarks?: number };
    const panelNode = document.querySelector<HTMLElement>("[data-approval-panel]");
    if (panelNode !== null && panelNode.dataset.readMark === undefined) {
      counters.dispatchPanelMarks = (counters.dispatchPanelMarks ?? 0) + 1;
      panelNode.dataset.readMark = String(counters.dispatchPanelMarks);
    }
    const editorNode = document.querySelector<HTMLElement>(".milkdown");
    const panel =
      panelNode === null
        ? null
        : {
            drawing: panelNode.dataset.readMark ?? "none",
            editor: editorNode === null ? -1 : round(editorNode.clientWidth),
            width: round(panelNode.clientWidth),
          };
    // The blocks the stored texts are drawn in, numbered in the order they are met, so the
    // addresses of one paragraph are told from another's in the reading below.
    const blocks = new Map<Element, number>();
    const titles = [...pane.querySelectorAll<HTMLElement>(".dispatch-reference")].flatMap(
      (title) => {
        const box = title.getBoundingClientRect();
        // A title in a part of the page that draws nothing has no place to read.
        if (box.width === 0 && box.height === 0) return [];
        const held = title.closest(".dispatch-reference-text") ?? title.nextElementSibling;
        const stored = held?.classList.contains("dispatch-reference-text") === true ? held : null;
        // Where the words before the stored text end, which says whether the title was pushed
        // onto a line of its own. A title drawn as the stored text's own sibling rather than
        // inside it stands between the two, and it is the words before that one that say where
        // the line above ended.
        let words = stored === null ? null : stored.previousSibling;
        while (
          words !== null &&
          words instanceof Element &&
          words.classList.contains("dispatch-reference")
        ) {
          words = words.previousSibling;
        }
        const lastBoxOf = (node: Node) => {
          const range = document.createRange();
          range.selectNodeContents(node);
          return [...range.getClientRects()].filter((rect) => rect.width > 0);
        };
        let before: { right: number; top: number } | null = null;
        if (words !== null) {
          const ends = lastBoxOf(words).at(-1);
          if (ends !== undefined) before = { right: round(ends.right), top: round(ends.top) };
        }
        // Where every line of the block the reference is drawn in begins: a title drawn there
        // was pushed off the line above, which is the reach the row holds.
        const block = stored === null ? title.parentElement : stored.parentElement;
        let lineStart: number | null = null;
        let blockWidth = -1;
        let inBlock = -1;
        if (block !== null) {
          const around = block.getBoundingClientRect();
          const padding = Number.parseFloat(getComputedStyle(block).paddingLeft) || 0;
          lineStart = round(around.left + block.clientLeft + padding);
          blockWidth = round(block.clientWidth);
          inBlock = blocks.get(block) ?? blocks.size;
          blocks.set(block, inBlock);
        }
        return [
          {
            before,
            blockWidth,
            // How much of the title's words its own box holds back: a box that cuts its words
            // holds more across than it shows. An inline box cuts nothing and reports both as
            // 0, which is the drawing the design asks for; the box that cut the key was an
            // inline block with `overflow: hidden` (`proof-editor`'s lib.css).
            cut: round(title.scrollWidth - title.clientWidth),
            down: round(box.top + box.height / 2),
            inBlock,
            left: round(box.left),
            lineStart,
            right: round(box.right),
            text: (stored?.textContent ?? "").slice(0, 48),
            top: round(box.top),
            words: (title.textContent ?? "").slice(0, 48),
          },
        ];
      }
    );
    // The block that holds the most addresses, which is the seed's own run of them
    // (`wrappingReferences`), and where its lines are actually drawn: a range over its
    // contents answers one box a line, so a reading in which no address starts a line says
    // whether the lines begin where the block's content box does.
    const held = new Map<Element, number>();
    for (const [block] of blocks) held.set(block, 0);
    for (const node of pane.querySelectorAll(".dispatch-reference-text")) {
      const block = node.parentElement;
      if (block !== null && held.has(block)) held.set(block, (held.get(block) ?? 0) + 1);
    }
    const crowdedBlock = [...held.entries()].sort((left, right) => right[1] - left[1])[0]?.[0];
    let runLines: { left: number; right: number; top: number }[] = [];
    let runWords = "";
    let runSpans: number[] = [];
    if (crowdedBlock !== undefined) {
      const over = document.createRange();
      over.selectNodeContents(crowdedBlock);
      runLines = [...over.getClientRects()]
        .filter((rect) => rect.width > 0)
        .map((rect) => ({
          left: round(rect.left),
          right: round(rect.right),
          top: round(rect.top),
        }))
        .slice(0, 24);
      runWords = (crowdedBlock.textContent ?? "").slice(0, 260);
      runSpans = [...crowdedBlock.querySelectorAll(".dispatch-reference-text")].map(
        (node) => (node.textContent ?? "").length
      );
    }

    // The content box of the scroller, which is what its own overflow is measured against, and,
    // where it holds more than it shows, what carries that: a box inside it that holds more
    // across than it shows and does not cut it, and a run of text that hangs out of a box that
    // does not cut it either - a word too long for its line, which no element's box holds. The
    // search is made only where there is an overflow to name, since it reads the style of every
    // box of the document.
    const column = scroller.getBoundingClientRect();
    const content = { left: column.left + scroller.clientLeft, width: scroller.clientWidth };
    const edge = content.left + content.width;
    const overflow = scroller.scrollWidth - scroller.clientWidth;
    const named = (element: Element) =>
      `${element.tagName.toLowerCase()}.${element.className.toString().slice(0, 32)}`;
    const cut = (node: Node) => {
      let element = node instanceof Element ? node : node.parentElement;
      for (; element !== null && element !== scroller; element = element.parentElement) {
        if (getComputedStyle(element).overflowX !== "visible") return true;
      }
      return false;
    };
    const widest: { name: string; over: number; text: string }[] = [];
    if (overflow > 1) {
      for (const element of scroller.querySelectorAll("*")) {
        const over = element.scrollWidth - element.clientWidth;
        if (over <= 1 || getComputedStyle(element).overflowX !== "visible") continue;
        widest.push({
          name: `${named(element)} holds`,
          over,
          text: (element.textContent ?? "").trim().slice(0, 32),
        });
      }
      const walker = document.createTreeWalker(scroller, NodeFilter.SHOW_TEXT);
      const run = document.createRange();
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        run.selectNodeContents(node);
        const over = Math.max(...[...run.getClientRects()].map((box) => box.right - edge), -1);
        if (over <= 1 || cut(node)) continue;
        widest.push({
          name: `text in ${node.parentElement === null ? "none" : named(node.parentElement)}`,
          over: round(over),
          text: (node.textContent ?? "").trim().slice(0, 32),
        });
      }
    }
    return {
      column: { left: round(content.left), right: round(edge) },
      overflow,
      panel,
      past: widest.sort((left, right) => right.over - left.over).slice(0, 6),
      runLines,
      runSpans,
      runWords,
      titles,
    };
  });
}

/**
 * Each reference title of the pane is drawn whole, in the document's own flow, inside the pane,
 * and the pane's scroller holds no more across than its box shows: a title left at its static
 * place stood past the pane's edge and made the scroller 105 to 250 px wider than its box,
 * and a title laid over
 * the stored address was cut inside its key and left a blank where it was the shorter of the
 * two (the triage's item 1). So: no title's own box holds back any of its words, and the words
 * after a title begin where the title's last line ends.
 *
 * The seed's own reach is read with them: at least one title starts a line below the words
 * before it, which is the line the stored address was pushed onto, so the reading is of the
 * fault and not of a document in which nothing wrapped.
 *
 * The reach is read by the line a title is drawn at the start of, and not by comparing its box
 * with the box of the words before it. Read the second way at 1022 px, the row failed on its
 * reach in one run of five with every box the same as in the four that passed
 * (`logs/infra-6758-e2e-rwhole-mx4tk.log`, `logs/infra-6758-e2e-t-r26-vbsmw.log`): where the
 * line breaks at the space between two references, that space is drawn as a box of its own on
 * the line below, so the words before and the reference pushed down read as one line.
 *
 * The layout is read once it has settled all the same: a window change lays the document out
 * again at the new width, over more frames than the two a viewport change is followed by, and a
 * webfont that lands later moves the same lines. `settledValue` answers the reading two reads a
 * poll apart agree on, so the assertions below are of the settled layout and no weaker for it.
 */
async function expectReferenceTitlesPlaced(page: Page, named: string): Promise<void> {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  const read = await settledValue(`${named}: the pane's reference titles`, () =>
    referenceTitlesOf(page)
  );
  if (read === null) throw new Error(`${named}: the pane drew no scroller`);
  expect(
    read.titles.length,
    `${named}: the document draws its references as titles`
  ).toBeGreaterThan(0);
  // The overflow first: it is what a title left at its static place does to the pane, and the
  // reading that names the fault row 26 holds.
  expect(
    read.overflow,
    `${named}: the pane's scroller holds ${read.overflow} px more across than its box shows, with ${JSON.stringify(read.past)} past its edge`
  ).toBeLessThanOrEqual(1);
  expect(
    read.titles.filter((title) => title.cut > 1).map((title) => `${title.words} cut ${title.cut}`),
    `${named}: each title's own box draws the whole of its words`
  ).toEqual([]);
  // The blank a title out of the flow left before the words after it is row 68's reading, on
  // a document whose references are the row's own: a reference whose title stands for fewer
  // characters than the candidate holds keeps the rest drawn as stored text
  // (`ReferenceTarget.length`), and in this document a comment's address keeps 169 px of its
  // id after the title, which is drawn and no blank at all.
  expect(
    read.titles.filter(
      (title) => title.left < read.column.left - 1 || title.right > read.column.right + 1
    ),
    `${named}: each title stands inside the pane`
  ).toEqual([]);
  /** Whether this title is drawn at the start of a line of its own block. */
  const startsLine = (title: (typeof read.titles)[number]) =>
    title.lineStart !== null && title.left - title.lineStart <= 2;
  const wrapped = read.titles.filter(
    (title) => title.before !== null && title.before.top < title.top - 2 && startsLine(title)
  );
  // The seed's own run of references, which is the block that holds the most of them
  // (`wrappingReferences`): where each is drawn, where its block's lines begin and how wide
  // that block stands, with the drawing of the panel they were read in. A reading in which
  // none of these starts a line says which of the two it was: a document drawn in a narrower
  // block than the pane, or a block as wide as the pane whose lines break elsewhere.
  const inBlocks = new Map<number, (typeof read.titles)[number][]>();
  for (const title of read.titles) {
    const block = inBlocks.get(title.inBlock) ?? [];
    block.push(title);
    inBlocks.set(title.inBlock, block);
  }
  const crowded = [...inBlocks.values()].sort((left, right) => right.length - left.length)[0] ?? [];
  const run = crowded.map((title) => ({
    at: title.left,
    block: title.blockWidth,
    lineStart: title.lineStart,
    text: title.text.slice(0, 24),
    titleWidth: Math.round((title.right - title.left) * 10) / 10,
    top: title.top,
  }));
  const starting = read.titles.filter(startsLine).length;
  expect(
    wrapped.length,
    `${named}: at least one title starts a line below the words before it, of ${read.titles.length} titles read in a column of ${read.column.right - read.column.left} px, ${starting} of them at the start of a line; the panel was ${JSON.stringify(read.panel)}, that block holds ${JSON.stringify(read.runWords)} with stored runs of ${JSON.stringify(read.runSpans)} characters, its own lines ran ${JSON.stringify(read.runLines)} and its ${run.length} titles stood ${JSON.stringify(run)}`
  ).toBeGreaterThan(0);
}

// Row 26's second reading (Verification v41): the same three controls over a long document
// shaped as a real one, whose pictures and references draw late. On an "approval
// after an earlier approval" the document above the controls grew by 218 px at 1440, 53 to
// 58 px at 1022 and 552 px at 390, between 0.7 and 1.3 s after the first drawing, with the
// reader's scroll at nothing (fault 3). The row holds title reads until the editor has scanned
// its references, then reads
// the document from its first visible frame. Its titles must already be in the text flow at
// that frame; pictures still take the height reserved before their bytes land. The same watch
// keeps the controls' first boxes, so neither the document nor the controls get a fresh start
// after late content arrives.
// SLOW(>=2s): a document of 120 sections, three pictures and three references, loaded twice at
// each width.
test(`${ROW_26}, the long document whose pictures draw late @phone`, async ({ page }) => {
  test.slow();
  test.setTimeout(600_000);
  const seed = await seedLongRealDocument();
  await watchForMoves(page, {
    ...APPROVAL_CONTROL_WATCH,
    "the document": { selector: "[data-approval-panel] .milkdown" },
  });
  const slugs = seed.pictures.map((reference) => reference.split("/").pop() ?? "");
  const bytes = await gate(
    page,
    "GET",
    (path) => slugs.some((slug) => path.includes(`/${slug.replace(/@v\d+$/, "")}/versions/`)),
    "hold"
  );
  // Each title is its reference's own read, not one batch: an issue and a document of it read
  // the issue's summary, and a comment reads the comment (`refs/reference-target.ts`). The
  // document's own reads are the other issue's, so holding these holds the titles alone.
  const titles = await gate(
    page,
    "GET",
    (path) =>
      path === `/api/v1/issues/${seed.cited.issueKey}/summary` ||
      path.startsWith("/api/v1/comments/"),
    "hold"
  );
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    await at(page, width);
    for (const load of ["loaded", "loaded again"]) {
      const named = `the long document at ${width} px, ${load}`;
      bytes.set("hold");
      titles.set("hold");
      const titleAsked = page.waitForRequest(
        (request) =>
          new URL(request.url()).pathname === `/api/v1/issues/${seed.cited.issueKey}/summary`
      );
      if (load === "loaded") await page.goto(`/?item=${seed.askId}&assignee=everyone`);
      else await page.reload();
      const pane = inboxPane(page);
      // A title request proves the current editor's scan has reached its references. A broken
      // early reveal has visible frames here, which the document's height track must retain.
      await titleAsked;
      // Change widgets can also alter the first layout. Wait for their application while title
      // reads are held; the early-reveal control must then have a visible untitled frame.
      await expect(
        pane.locator("[data-approval-panel] .dispatch-change-block").first(),
        `${named}: the version's change decorations have been applied`
      ).toBeAttached({ timeout: INBOX_READ_WAIT });
      await nextFrames(page);
      titles.set("pass");
      const document = pane.locator("[data-approval-panel] .milkdown").first();
      await expect(document, `${named}: the document is visible with its titles in`).toBeVisible({
        timeout: INBOX_READ_WAIT,
      });
      for (const name of APPROVAL_CONTROLS) {
        await expect(
          pane
            .locator("[data-ask-box-controls]")
            .first()
            .getByRole("button", { exact: true, name }),
          `${named}: ${name} is drawn with the pictures still out`
        ).toBeVisible({ timeout: INBOX_READ_WAIT });
      }
      // Keep the first boxes, including any frame a faulty early reveal drew before its titles.
      await expect
        .poll(
          () =>
            page.evaluate(
              (names) =>
                names.filter((name) => window.__approvalTracks?.[name] !== undefined).length,
              Object.keys(APPROVAL_CONTROL_WATCH)
            ),
          {
            message: `${named}: the watch holds where each of the three controls was first drawn`,
            timeout: INBOX_READ_WAIT,
          }
        )
        .toBe(Object.keys(APPROVAL_CONTROL_WATCH).length);
      await nextFrames(page);
      // The first visible frame, not a fresh reading after the titles landed. An early reveal
      // changes this height when the titles rewrap the document, even if controls waited.
      const first = (await tracksOf(page)).tracks["the document"];
      if (first === undefined) throw new Error(`${named}: the document was never drawn`);
      const documentWas = Math.round(first.first.height);
      const panel = pane.locator("[data-approval-panel]").first();
      const panelWas = Math.round((await boxOf(panel, `${named}: the document panel`)).height);
      bytes.set("pass");
      await expect
        .poll(() => firstPictureLoaded(page), {
          message: `${named}: the picture of the document's first section has loaded`,
          timeout: INBOX_READ_WAIT,
        })
        .toBe(true);
      await expect(
        page.locator("[data-dispatch-doc-picture] img").first(),
        `${named}: the document draws the picture of its first section`
      ).toBeVisible();
      // The references the document holds are drawn as their targets' titles: the issue each
      // step sits under reads as its key and its title, which is far wider than the key the
      // document holds.
      await expect(
        pane.locator(".dispatch-reference").first(),
        `${named}: the document draws its references as their titles`
      ).toBeVisible({ timeout: INBOX_READ_WAIT });
      // The title's own words, read off the element: the mark and the key stand in a span of
      // the title's own (`proof-editor`'s `titleWidget`), so a text selector would answer that
      // span rather than the title it is part of.
      await expect
        .poll(
          async () =>
            (await pane.locator(".dispatch-reference").allTextContents()).some((words) =>
              words.trim().startsWith(seed.cited.issueKey)
            ),
          {
            message: `${named}: the issue the steps sit under reads as its key and its title`,
            timeout: INBOX_READ_WAIT,
          }
        )
        .toBe(true);
      await page.waitForLoadState("networkidle");
      await nextFrames(page);
      const documentIs = Math.round((await boxOf(document, `${named}: the document`)).height);
      expect(
        documentIs,
        `${named}: the document stood ${documentWas} px tall at its first visible frame and stands ${documentIs} px tall with its pictures and titles in`
      ).toBe(documentWas);
      const panelIs = Math.round((await boxOf(panel, `${named}: the document panel`)).height);
      expect(
        panelIs,
        `${named}: the document panel stood ${panelWas} px tall before its pictures landed and stands ${panelIs} px tall with them in`
      ).toBe(panelWas);
      const { landed, tracks } = await tracksOf(page);
      expectControlsHeld(
        named,
        tracks,
        (control, track) =>
          `${named}: ${control} was first drawn at ${placeOf(track.first)} and stands at ${placeOf(track.last)}, with the document's pictures landing between the two readings${whatMovedIt(track, landed)}`
      );
      // Each title stands in the document's flow, inside the pane, with nothing reaching past
      // its edge. Read at the phone layout's widest window as well as at the split width.
      for (const read of width === SPLIT_WIDTH ? [SPLIT_WIDTH, PHONE_LAYOUT_WIDTH] : [width]) {
        if (read !== width) {
          await at(page, read);
          await nextFrames(page);
        }
        await expectReferenceTitlesPlaced(page, `${named}, read at ${read} px`);
      }
      if (width === SPLIT_WIDTH) {
        await at(page, width);
        await nextFrames(page);
      }
    }
  }
});

/** The windows row 27 reads the Inbox's middle widths in, each with touch on, as a reader's
 *  tablet and small laptop have it (spec R2 v12): the split width itself, in the window the
 *  owner used, and 1180x820. */
const MIDDLE_WINDOWS = [
  { height: 768, width: SPLIT_WIDTH },
  { height: 820, width: 1180 },
] as const;

/** How far below the window's top the opened item's card and the list's first row may start at
 *  the middle widths (spec R2 v12). On `main` the head took 300 px of a 1024x768 window and the
 *  card started at 309 px (fault 1). */
const MIDDLE_HEAD_FLOOR = 128;

/** Every control of the Inbox's head: the search box, the bar's own controls, the Blocked
 *  control and the link, whichever of them the head draws. No popover of the bar is open, so
 *  nothing of theirs is read. */
const HEAD_CONTROLS = "[data-inbox-bar] :is(button, a, input)";

/** Each control of the head as it is drawn: its own box and a name for the reading that says
 *  which control it is. The bar's look is #6908's: a control paints the design language's
 *  control height for the width - 28 px with a mouse, 36 px with a finger (Part 3, 15.1) - and
 *  the bar hangs a 44 px press square off it that takes no room in the line
 *  (`--bar-control-target`, `styles.css`). */
async function headControlsOf(page: Page) {
  return page.evaluate((selector) => {
    return [...document.querySelectorAll<HTMLElement>(selector)]
      .filter((element) => element.getClientRects().length > 0)
      .map((element) => {
        const box = element.getBoundingClientRect();
        return {
          bottom: Math.round(box.bottom),
          centre: Math.round(box.top + box.height / 2),
          height: Math.round(box.height),
          name: `${element.tagName.toLowerCase()} "${(element.getAttribute("aria-label") ?? element.textContent ?? "").trim().slice(0, 24)}"`,
          top: Math.round(box.top),
          width: Math.round(box.width),
        };
      });
  }, HEAD_CONTROLS);
}

/** Where a press a reader makes inside one head control's press square lands on another control.
 *
 *  The bar gives each of its controls a 44 px square (`::after`, `--bar-control-target`), wider
 *  than the control it hangs off, so two squares in one row may reach over each other. That
 *  overlap is no fault in itself: what a finger is owed is lost only where a press inside one
 *  control's square is answered by its neighbour. So each pair whose squares overlap is pressed
 *  at the points of the overlap - its four corners and its middle - and each press is read with
 *  `document.elementFromPoint`, the way the press-square audit reads its own (`hitTargetsOf`). A
 *  press answered by a box that holds both controls - the bar itself - is neither control's and
 *  takes nothing from either. */
async function headPressFaults(page: Page): Promise<string[]> {
  return page.evaluate((selector) => {
    const named = (element: Element) =>
      `${element.tagName.toLowerCase()} "${(element.getAttribute("aria-label") ?? element.textContent ?? "").trim().slice(0, 24)}"`;
    /** The square a finger is owed: the control's own box and the `::after` the bar hangs off
     *  it, centred on the control, whichever reaches further each way. */
    const squareOf = (element: HTMLElement) => {
      const box = element.getBoundingClientRect();
      const after = getComputedStyle(element, "::after");
      if (after.content === "none") return box;
      const width = Math.max(box.width, Number.parseFloat(after.width) || 0);
      const height = Math.max(box.height, Number.parseFloat(after.height) || 0);
      return new DOMRect(
        box.left + box.width / 2 - width / 2,
        box.top + box.height / 2 - height / 2,
        width,
        height
      );
    };
    const squares = [...document.querySelectorAll<HTMLElement>(selector)]
      .filter((element) => element.getClientRects().length > 0)
      .map((element) => ({ element, square: squareOf(element) }));
    const findings: string[] = [];
    for (const [at, one] of squares.entries()) {
      for (const other of squares.slice(at + 1)) {
        // A control drawn inside another - a field inside its label - is one control, not two.
        if (one.element.contains(other.element) || other.element.contains(one.element)) continue;
        const left = Math.max(one.square.left, other.square.left);
        const right = Math.min(one.square.right, other.square.right);
        const top = Math.max(one.square.top, other.square.top);
        const bottom = Math.min(one.square.bottom, other.square.bottom);
        if (right - left < 1 || bottom - top < 1) continue;
        for (const [x, y] of [
          [left + 0.5, top + 0.5],
          [right - 0.5, top + 0.5],
          [left + 0.5, bottom - 0.5],
          [right - 0.5, bottom - 0.5],
          [(left + right) / 2, (top + bottom) / 2],
        ]) {
          const hit = document.elementFromPoint(x as number, y as number);
          if (hit === null) continue;
          for (const [pressed, neighbour] of [
            [one, other],
            [other, one],
          ] as const) {
            const onNeighbour = neighbour.element.contains(hit) || hit.contains(neighbour.element);
            const onItself = pressed.element.contains(hit) || hit.contains(pressed.element);
            if (onNeighbour && !onItself) {
              findings.push(
                `${named(pressed.element)}: a press at ${Math.round(x as number)},${Math.round(y as number)} inside its own press square lands on ${named(neighbour.element)}`
              );
            }
          }
        }
      }
    }
    return [...new Set(findings)];
  }, HEAD_CONTROLS);
}

// Row 27 of Verification v41, "from the split width to 1279 px the Inbox's head is one row"
// (spec R2 v12):
// at the middle widths the page draws no title of its own, the search box and the Inbox's
// controls stand on one row with the Blocked line a control in it, and the opened item's card
// and the list's first row each start within 128 px of the window's top.
// SLOW(>=2s): two windows, each with an item open and every control of the head read.
test("row 27: from the split width to 1279 px the Inbox's head is one row", async ({ browser }) => {
  test.slow();
  const open = await seedOpenAsk({
    question: THREE_SENTENCES,
    title: "Hold the ledger's cost under its monthly cap",
  });
  await seedOpenAsk({ title: "Move the mirror's window an hour later" });
  for (const size of MIDDLE_WINDOWS) {
    const named = `${size.width}x${size.height}`;
    const context = await browser.newContext({ hasTouch: true, viewport: size });
    await signIn(context, "alice");
    const page = await context.newPage();
    try {
      await page.goto(`/?item=${open.askId}`);
      await expectInboxRead(page, `${named}: the Inbox's own read answers`);
      const card = page.locator(`[data-ask-card="${open.askId}"]`).first();
      await expect(card, `${named}: the opened item's card`).toBeVisible({
        timeout: INBOX_READ_WAIT,
      });
      await page.waitForLoadState("networkidle");
      await nextFrames(page);

      // The card and the list's first row start within 128 px of the window's top, which is
      // what the one-row head is for: on `main`'s head the card started at 309 px of a
      // 1024x768 window.
      const controls = await headControlsOf(page);
      const headFoot = Math.max(...controls.map((control) => control.bottom));
      const cardTop = Math.round((await boxOf(card, `${named}: the card`)).y);
      const firstRow = Math.round(
        (
          await boxOf(
            page.locator("[data-inbox-row]").filter({ visible: true }).first(),
            `${named}: the list's first row`
          )
        ).y
      );
      expect(
        cardTop,
        `${named}: the opened item's card starts ${cardTop} px below the window's top, under a head whose row ends at ${headFoot} px`
      ).toBeLessThanOrEqual(MIDDLE_HEAD_FLOOR);
      expect(
        firstRow,
        `${named}: the list's first row starts ${firstRow} px below the window's top, under a head whose row ends at ${headFoot} px`
      ).toBeLessThanOrEqual(MIDDLE_HEAD_FLOOR);

      // No page title: the shell's top bar already says Inbox, and the head draws no heading.
      await expect(
        page.getByRole("heading", { name: "Inbox" }),
        `${named}: the head draws no page title`
      ).toHaveCount(0);

      // The search box, the Inbox's controls and the Blocked control, all on one row.
      const drawn = controls
        .map((control) => `${control.name} at ${control.top}, centred on ${control.centre}`)
        .join(", ");
      expect(
        controls.some((control) => control.name.includes("Search asks")),
        `${named}: the search box stands in the head's one row, which holds ${drawn}`
      ).toBe(true);
      expect(
        controls.some((control) => control.name.includes("Blocked on you")),
        `${named}: the Blocked line is a control of that row, which holds ${drawn}`
      ).toBe(true);
      // One row, read on the line the controls are centred on rather than on their top edges:
      // the bar centres controls of its own heights on one line - its buttons at 28 px or
      // 36 px, its search box's field over the 44 px its finger target takes, the link at
      // 44 px - so one row is one centre line, and two rows would be two (`ControlRow`).
      expect(
        [...new Set(controls.map((control) => control.centre))].length,
        `${named}: the head's controls stand on one row: ${drawn}`
      ).toBe(1);

      // The bar's look is #6908's: each control paints the design language's control height for
      // this width (Part 3, 15.1), and the bar hangs a 44 px press square off it
      // (`--bar-control-target`). A square that reaches over a neighbour's is no fault in
      // itself; a press inside one control's square that another control answers is, since that
      // control loses the part of the square a finger is owed (Part 5, 22.3).
      expect(
        controls
          .filter((control) => control.height < controlHeight(size.width))
          .map((control) => `${control.name} ${control.width}x${control.height}`),
        `${named}: every control of the head paints at least the design's ${controlHeight(size.width)} px control height`
      ).toEqual([]);
      expect(
        await headPressFaults(page),
        `${named}: a press inside one control's press square lands on another control`
      ).toEqual([]);
    } finally {
      await context.close();
    }
  }
});

// Row 28 of Verification v41, "on the new page the breadcrumb keeps ⋯, Pin and Close issue on
// its line": with a parent whose title is 200 characters long, the row one of the header laid
// that title out whole, the row wrapped, and "⋯" fell to a line of its own above the title
// (read at 1024 px). The title is cut with an ellipsis now, and the whole of it stands in
// the crumb's link, in its name, which opens the parent's page: no element of this page carries
// a tooltip (root R6; Verification v60, which rewrote this row's tooltip clause).
test("row 28: on the new page the breadcrumb keeps the header's controls on its line", async ({
  page,
}) => {
  const seed = await seedLongParentTitle();
  for (const width of [1024, 1440]) {
    const named = `the new page at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}?issue_page=new`);
    const header = page.locator('[data-testid="issue-header"]').first();
    const title = page.getByRole("heading", { level: 1 }).first();
    await expect(title, `${named}: the page's title`).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);

    // The parent's title, cut with an ellipsis, whole in the crumb's link's name, and that link
    // opens the parent's page.
    const crumb = header.locator("[data-breadcrumb-title]").first();
    await expect(crumb, `${named}: the parent's title in the breadcrumb`).toBeVisible();
    expect(
      await crumb.evaluate((node) => node.closest("a")?.getAttribute("title") ?? null),
      `${named}: the crumb's link carries no tooltip`
    ).toBeNull();
    expect(
      await crumb.evaluate((node) => node.getAttribute("title")),
      `${named}: the crumb carries no tooltip`
    ).toBeNull();
    const crumbLink = header.locator("a:has([data-breadcrumb-title])").first();
    await expect(
      crumbLink,
      `${named}: the whole of the parent's title stands in the crumb's link's name`
    ).toHaveAccessibleName(`${seed.parent.key} ${seed.parent.title}`);
    await expect(crumbLink, `${named}: the crumb's link opens the parent's page`).toHaveAttribute(
      "href",
      new RegExp(`/issues/${seed.parent.key}(?:$|[?#])`)
    );
    // The cut is the page's own, at a word and never inside one: at `10aa9ce0` the CSS cut it
    // was ended mid-word, "…copies only the iss…" (`header-481-new-1440x900-whole-1.png`; the
    // design's Part 5, 21.2 rule 4). The words drawn are a mark of the title, hidden from
    // assistive technology, and the whole title stands in the link's name, read above.
    const cut = await crumb.evaluate((node) => ({
      hidden: node.getAttribute("aria-hidden"),
      lines: Math.round(node.getBoundingClientRect().height / 18),
      whole: node.textContent ?? "",
    }));
    expect(cut.whole, `${named}: the words the crumb draws`).toBe(
      chipWords(seed.parent.title, CRUMB_TITLE_LIMIT)
    );
    expect(cut.whole.endsWith("…"), `${named}: the cut ends in an ellipsis`).toBe(true);
    expect(
      cut.whole.length,
      `${named}: the crumb draws less than the whole title, "${cut.whole}"`
    ).toBeLessThan(seed.parent.title.length);
    // The cut ends after a whole word: what stands before the ellipsis is a run of the title's
    // own first words, and the character the title goes on with where that run ends is no
    // letter or digit - a space, or the mark that ended the last word, which `chipWords` drops
    // before its ellipsis.
    const kept = cut.whole.slice(0, -1);
    expect(
      seed.parent.title.startsWith(kept),
      `${named}: the words drawn are the title's own first words, "${kept}"`
    ).toBe(true);
    expect(
      /[\p{L}\p{N}]/u.test(seed.parent.title.charAt(kept.length)),
      `${named}: the title goes on with "${seed.parent.title.charAt(kept.length)}" where the cut ends, so no word is cut`
    ).toBe(false);
    expect(cut.hidden, `${named}: the cut words are hidden from assistive technology`).toBe("true");
    expect(cut.lines, `${named}: the crumb stands on one line`).toBe(1);

    // "⋯", Pin and Close issue on the breadcrumb's line, above the title.
    const crumbBox = await boxOf(crumb, `${named}: the crumb`);
    const titleBox = await boxOf(title, `${named}: the page's title`);
    const middle = crumbBox.y + crumbBox.height / 2;
    for (const [what, control] of [
      ["Pin", header.locator('[data-issue-action="pin"]').first()],
      ["Close issue", header.locator('[data-issue-action="close"]').first()],
      ["⋯", header.getByRole("button", { name: /^(More|Issue actions)$/ }).first()],
    ] as const) {
      await expect(control, `${named}: ${what}`).toBeVisible();
      const box = await boxOf(control, `${named}: ${what}`);
      expect(
        Math.abs(box.y + box.height / 2 - middle),
        `${named}: ${what} stands on the breadcrumb's line, its centre at ${Math.round(box.y + box.height / 2)} px against the crumb's ${Math.round(middle)} px`
      ).toBeLessThanOrEqual(2);
      expect(
        box.y + box.height,
        `${named}: ${what} stands above the title, which starts at ${Math.round(titleBox.y)} px`
      ).toBeLessThanOrEqual(titleBox.y + 1);
    }
  }
});

// Rows 29, 30 and 31 of Verification v53 hold what the owner found lost against `main` on the
// preview of `019accc8`. Each reads this part
// alone: after the merge `main` is this part, so a row that built `main` beside it would compare
// the part with itself. What `main` did is held here as what the rows assert - the step the keys
// take in row 29, and the heights `main`'s own build measured in row 31 - from the Job that ran
// the two builds side by side at `main`'s `9286c1c0`.

/** Row 29's widths: a phone's, two widths of the phone layout, the split width, the widest
 *  middle width and a desktop's. On the `iphone` project the row reads 390 px alone, where that
 *  project gives it touch. */
const ROW_29_WIDTHS = [390, 820, 1022, SPLIT_WIDTH, 1180, 1440] as const;

/** The widths row 29 reads with touch on, where the reader places the focus by a tap: the two
 *  widths of the phone layout, since the owner's own device has a coarse pointer. */
const ROW_29_TOUCH_WIDTHS = [820, 1022] as const;

/** The widths row 29 reads with a click inside the opened item before the keys: the two that
 *  draw the reading column beside the list, where `probe-jk3` read the
 *  pane scrolling 253 px and no item opening. */
const ROW_29_CLICK_WIDTHS = [1180, 1440] as const;

/** What a key left behind. */
interface KeyReading {
  /** The item the address names open, or null where it names none. */
  readonly item: string | null;
  /** The row holding the focus, by its own id, or null where no row holds it. */
  readonly focused: string | null;
  /** Every scroll offset of the page added up: what a key that only scrolls moves. */
  readonly scroll: number;
}

/** The item of the list a reading stands on: the one the address opens, or the one whose row
 *  holds the focus where the layout opens none. */
function landed(reading: KeyReading): string | null {
  return reading.item ?? reading.focused;
}

/** Where the reader stands: which item is open, which row holds the focus, and how far the page
 *  has been scrolled. The scroll is one number over every box of the page, so a reading taken
 *  after the page redrew is still comparable with the one before it. */
function keyReading(page: Page): Promise<KeyReading> {
  return page.evaluate(() => {
    const active = document.activeElement;
    const row = active === null ? null : active.closest<HTMLElement>("[data-inbox-row]");
    const root = document.scrollingElement;
    let scroll = (root?.scrollTop ?? 0) + (root?.scrollLeft ?? 0);
    for (const node of document.querySelectorAll("*")) scroll += node.scrollTop + node.scrollLeft;
    return {
      focused: row?.dataset.inboxRow ?? null,
      item: new URL(location.href).searchParams.get("item"),
      scroll,
    };
  });
}

/** One reading of the keys: where the reader stood before them, and after `j` and after `k`,
 *  with the rows the list drew. */
interface KeySteps {
  readonly before: KeyReading;
  readonly j: KeyReading;
  readonly k: KeyReading;
  readonly order: readonly string[];
}

/** One state the keys are read in: which item is open, and where the reader is standing when
 *  they press. */
interface KeyState {
  /** The item the address opens, or undefined for the list alone. */
  readonly openId?: string;
  /** Where the reader stands: on the list's first row, where the load left them, in the reading
   *  pane's own scroller (the focus stop `l` moves to, and where the phone layout's view lands
   *  them), on the row a tap opened, or in the opened item's own words, where a click leaves
   *  the page with no row and no scroller holding the focus. */
  readonly start:
    | "the list's first row"
    | "where the load leaves it"
    | "the reading pane"
    | "a tap on the list's first row"
    | "a click in the item's words";
}

/** Opens the Inbox's list at `width`, with the item `openId` open where one is named, and waits
 *  until its own read has answered, its rows are drawn and the page has gone quiet. */
async function openInboxList(
  page: Page,
  width: number,
  named: string,
  openId?: string
): Promise<void> {
  await at(page, width);
  await page.goto(`/?assignee=everyone${openId === undefined ? "" : `&item=${openId}`}`);
  await expectInboxRead(page, `${named}: the Inbox's own read answers`);
  await expect(
    page.locator("[data-inbox-row]").first(),
    `${named}: the list draws its rows`
  ).toBeAttached({ timeout: INBOX_READ_WAIT });
  await page.waitForLoadState("networkidle");
  await nextFrames(page);
}

/** Opens the Inbox at `width` in `state` and presses `j` and then `k`, reading where the reader
 *  stands at each step.
 *
 *  With no item open the reader is put on the list's first row first, as a reader who has
 *  clicked or tabbed into the list stands: a step is read from the row the reader is on, and a
 *  list nothing in is focused has no such row. */
async function inboxKeys(
  page: Page,
  width: number,
  state: KeyState,
  named: string
): Promise<KeySteps> {
  const openId = state.openId;
  await openInboxList(page, width, named, openId);
  if (state.start === "the list's first row") {
    await page.locator("[data-inbox-row]").filter({ visible: true }).first().focus();
    await nextFrames(page);
  }
  if (state.start === "a tap on the list's first row") {
    await page.locator("[data-inbox-row]").filter({ visible: true }).first().tap();
    await expect
      .poll(() => new URL(page.url()).searchParams.get("item"), {
        message: `${named}: the tap opens the row's own item`,
        timeout: INBOX_READ_WAIT,
      })
      .not.toBeNull();
    await nextFrames(page);
  }
  if (state.start === "the reading pane") {
    const scroller = paneScroller(page).filter({ visible: true }).first();
    await expect(scroller, `${named}: the reading pane's scroller`).toBeVisible();
    await scroller.focus();
    await nextFrames(page);
  }
  if (state.start === "a click in the item's words") {
    if (openId === undefined) throw new Error(`${named}: the click needs an item open`);
    // The card's own words, near their top left: plain text, which takes no focus of its own,
    // so the page is left with neither a row nor the pane's scroller focused - where the
    // architect's probe saw the keys scroll instead of stepping.
    const words = inboxCard(page, openId).locator(".dispatch-markdown").first();
    await expect(words, `${named}: the opened item's words`).toBeVisible();
    await words.click({ position: { x: 8, y: 8 } });
    await nextFrames(page);
  }
  const order = await drawnIds(page);
  const before = await keyReading(page);
  const after: KeyReading[] = [];
  for (const key of ["j", "k"]) {
    await page.keyboard.press(key);
    // Two reads of two frames each: the handler, the render React queues for it and the address
    // the step writes are all done within them.
    await nextFrames(page);
    await nextFrames(page);
    after.push(await keyReading(page));
  }
  const [j, k] = after;
  if (j === undefined || k === undefined) throw new Error(`${named}: the keys were not read`);
  return { before, j, k, order };
}

// Row 29, "j and k do in the Inbox what they do on main": the owner's words of 2026-12-02
// 16:28Z, "J and k on the live site move up and down an item in an inbox, but on this site, it
// doesn't. It just scrolls the thing." `j` takes the reader one row down the list and `k` one
// row back up, at every width and in every state - the list alone, an item open with the focus
// where the load left it, the focus in the reading pane's own scroller, the focus placed by a
// tap, and a click inside the opened item - and neither key scrolls the list or the pane
// instead.
//
// Which of the two ways the Inbox shows where the reader now stands is the layout's, not the
// keys': from the split width the reading column is drawn beside the list, where a step opens
// the item it lands on, and below it the list alone draws, where a step with an item open opens
// the next one and a step with none moves the focus to its row (c-two-layouts, R7).
// SLOW(>=2s): six widths and three states, then two widths with touch and two with a click.
test("row 29: j and k do in the Inbox what they do on main @phone", async ({
  baseURL,
  browser,
  page,
}) => {
  test.slow();
  await seedFiveItems();
  const phone = test.info().project.name === "iphone";
  // The list's own order, read once: the item the row opens is the first of it, so a step down
  // the list has a row to land on from every state.
  await at(page, 1440);
  await page.goto("/?assignee=everyone");
  await expectInboxRead(page, "the Inbox's own read answers");
  await expect(page.locator("[data-inbox-row]").first(), "the list draws its rows").toBeAttached({
    timeout: INBOX_READ_WAIT,
  });
  // The list drew its rows above, so this reads the first of the rows it drew.
  const openId = (await drawnIds(page))[0];
  if (openId === undefined) throw new Error("the list drew no row");
  /** Presses `j` and `k` in `state` at `width` and reads what each took: the row of the list the
   *  step landed on, and whether anything scrolled in its place. */
  const readKeys = async (keysPage: Page, width: number, state: KeyState): Promise<void> => {
    const named = `${width} px, ${state.openId === undefined ? "with no item open" : "with an item open"}, the reader on ${state.start}`;
    const steps = await inboxKeys(keysPage, width, state, named);
    const standsOn = (reading: KeyReading) => {
      // `reading` is a step already taken from the page by `inboxKeys`, so this reads a record
      // in hand and no live state: nothing here can be waiting on a frame.
      const id = landed(reading);
      return id === null ? -1 : steps.order.indexOf(id);
    };
    const at = standsOn(steps.before);
    expect(
      at,
      `${named}: the reader stands on a row of the list before the keys`
    ).toBeGreaterThanOrEqual(0);
    expect(
      at + 1,
      `${named}: the row the reader stands on, row ${at} of ${steps.order.length}, has a row under it`
    ).toBeLessThan(steps.order.length);
    const wanted = { j: at + 1, k: at } as const;
    for (const key of ["j", "k"] as const) {
      const reading = steps[key];
      const want = steps.order[wanted[key]];
      expect(
        landed(reading),
        `${named}: ${key} takes the reader to row ${wanted[key]} of ${steps.order.length}, ${want}; the reader stands on row ${standsOn(reading)}, ${landed(reading) ?? "no row"}`
      ).toBe(want);
      // Where the reading column is drawn, and wherever an item is already open, the step opens
      // the item it lands on; with the list alone and nothing open, it moves the focus to that
      // item's row and opens none.
      if (width >= SPLIT_WIDTH || steps.before.item !== null) {
        expect(reading.item, `${named}: ${key} opens the item it lands on`).toBe(want);
      } else {
        expect(
          [reading.focused, reading.item],
          `${named}: ${key} moves the focus to that item's row and opens no item`
        ).toEqual([want, null]);
      }
      const scrolled = Math.round(Math.abs(reading.scroll - steps.before.scroll));
      expect(
        scrolled,
        `${named}: ${key} steps rather than scrolling; the page scrolled ${scrolled} px under it`
      ).toBeLessThanOrEqual(1);
    }
  };
  for (const width of phone ? [390] : ROW_29_WIDTHS) {
    // Three states: the list alone with the reader on its first row, the opened item where the
    // load leaves the focus, and the opened item with the reader in the reading pane's own
    // scroller - the focus stop `l` moves to, and the place a scroller that ate the keys would
    // hide in.
    const states: readonly KeyState[] = [
      { start: "the list's first row" },
      { openId, start: "where the load leaves it" },
      { openId, start: "the reading pane" },
    ];
    for (const state of states) await readKeys(page, width, state);
  }
  if (phone) return;
  // A click inside the opened item leaves neither a row nor the pane's scroller focused, and
  // the keys step all the same (Verification v53, row 29).
  for (const width of ROW_29_CLICK_WIDTHS) {
    await readKeys(page, width, { openId, start: "a click in the item's words" });
  }
  // The same keys with touch on, the focus placed by a tap: the owner reads his Inbox on a
  // device with a coarse pointer. The project's own context has no touch at these widths, so
  // the reading takes a context of its own.
  const context = await browser.newContext({
    baseURL,
    hasTouch: true,
    viewport: { height: 900, width: ROW_29_TOUCH_WIDTHS[0] },
  });
  await signIn(context, "alice");
  const touchPage = await context.newPage();
  try {
    for (const width of ROW_29_TOUCH_WIDTHS) {
      await readKeys(touchPage, width, { start: "a tap on the list's first row" });
    }
  } finally {
    await context.close();
  }
});

/** Row 30's widths: the Inbox's middle widths, from the phone layout to the last width below
 *  1280 px, where the owner read the card broken into columns. */
const ROW_30_WIDTHS = [820, 1022, SPLIT_WIDTH, 1180, 1279] as const;

/** The least width any part of a hover card may be drawn at (Verification v49, row 30). */
const CARD_PART_FLOOR = 160;

/** The card's content box and each part it lays out in it. */
interface CardLayout {
  /** The left edge of the card's content box, inside its own padding. */
  readonly left: number;
  /** The width of that box. */
  readonly content: number;
  readonly parts: readonly {
    readonly name: string;
    readonly left: number;
    readonly width: number;
  }[];
}

/** What the open hover card draws: its content box, and each part it holds, by the words that
 *  part opens with. The card wraps its content in one link to the target where the target has a
 *  page (`refs/RefPreview.tsx`), so the parts are that link's children, or the card's own where
 *  it draws no link. */
function cardLayout(card: Locator): Promise<CardLayout> {
  return card.evaluate((node) => {
    const style = getComputedStyle(node);
    const box = node.getBoundingClientRect();
    const children = [...node.children];
    const holder = children.length === 1 && children[0] !== undefined ? children[0] : node;
    // The content box: the card's own box less its border and its padding, which is the width
    // its parts are laid out across.
    const inset = (side: "Left" | "Right") =>
      Number.parseFloat(style[`padding${side}`]) + Number.parseFloat(style[`border${side}Width`]);
    return {
      content: box.width - inset("Left") - inset("Right"),
      left: box.left + inset("Left"),
      // A card whose content is one run of text - an agent's, which draws its name and nothing
      // else - holds no part of its own, and the holder is read as that one part.
      parts: (holder.children.length > 0 ? [...holder.children] : [holder]).map((part) => {
        const partBox = part.getBoundingClientRect();
        return {
          left: partBox.left,
          name: `${part.tagName.toLowerCase()} "${(part.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40)}"`,
          width: partBox.width,
        };
      }),
    };
  });
}

// Row 30, "the hover card at the middle width draws its title whole": the owner's words of
// 2026-12-02 16:28Z, "the title is compressed into this one tiny little column ... the hover
// card seems to be broken up into three columns", with "It doesn't do that on the large view".
// The card is one link wrapping its whole content, and below 1280 px with a coarse pointer the
// 44 px floor gave every link `display: inline-flex`, which laid the card's heading, its pills
// and its body out side by side. Each reference the Inbox's rows and its reading pane draw is
// hovered at each middle width, with a mouse and with touch on.
// SLOW(>=2s): two pointers, five widths and five hovers at each.
test("row 30: the hover card at the middle width draws its title whole", async ({ browser }) => {
  test.slow();
  const seed = await seedHoverRefs();
  for (const touch of [false, true]) {
    const pointer = touch ? "with touch on" : "with a mouse";
    const context = await browser.newContext({ hasTouch: touch });
    await signIn(context, "alice");
    const page = await context.newPage();
    try {
      for (const width of ROW_30_WIDTHS) {
        await at(page, width);
        // Below the split width the item's own view stands in the list's place, so the issue
        // key its row draws is out of reach there and the pane's own references stand for it.
        await openInboxItem(page, seed.askId);
        await nextFrames(page);
        const key = page
          .locator("[data-inbox-row] [data-inbox-owner]")
          .filter({ visible: true })
          .first();
        // Whether a row draws its issue key is the width's own answer, and the frames above
        // have landed, so this reads what the list drew.
        const rowDrawsKey = (await key.count()) > 0;
        const hovers = [
          ...(rowDrawsKey ? [{ kind: "the issue key of its Inbox row", where: key }] : []),
          ...seed.references.map(({ address, kind }) => ({
            kind: `${kind} in the reading pane`,
            where: page
              .locator(`[data-dispatch-ref="${address}"]`)
              .filter({ visible: true })
              .first(),
          })),
        ];
        for (const { kind, where } of hovers) {
          const named = `${width} px ${pointer}, ${kind}`;
          await expect(where, `${named}: the reference`).toBeVisible();
          await where.scrollIntoViewIfNeeded();
          await where.hover();
          const card = page.getByRole("tooltip");
          await expect(card, `${named}: the card opens`).toBeVisible();
          await nextFrames(page);
          const layout = await cardLayout(card);
          const drawn = layout.parts
            .map(
              (part) =>
                `${part.name} at ${Math.round(part.left)} px, ${Math.round(part.width)} px wide`
            )
            .join("; ");
          const columns = layout.parts.filter((part) => part.left > layout.left + 2);
          expect(
            columns.map((part) => part.name),
            `${named}: the card draws its parts in one column, in a content box ${Math.round(layout.content)} px wide starting at ${Math.round(layout.left)} px; it drew ${drawn}`
          ).toEqual([]);
          expect(
            layout.parts.filter((part) => part.width < CARD_PART_FLOOR).map((part) => part.name),
            `${named}: no part of the card is narrower than ${CARD_PART_FLOOR} px; it drew ${drawn}`
          ).toEqual([]);
          const heading = layout.parts[0];
          expect(
            heading === undefined ? 0 : Math.round(heading.width),
            `${named}: the card's title is laid out across its whole content box, ${Math.round(layout.content)} px wide; it drew ${drawn}`
          ).toBeGreaterThanOrEqual(Math.floor(layout.content) - 1);
          // The next hover opens a card of its own, so this one is taken away first.
          await page.keyboard.press("Escape");
          await expect(card, `${named}: the card closes`).toHaveCount(0);
        }
      }
    } finally {
      await context.close();
    }
  }
});

/** Row 31's widths: the Inbox's middle widths, two below the split width and two from it. */
const ROW_31_WIDTHS = [820, 1022, SPLIT_WIDTH, 1180] as const;

/** What `main`'s own list drew a row of each kind at, in pixels, at every width row 31 reads:
 *  78 px for an ask and 102 px for a thread, the same at 820, 1022, 1024 and 1180 px. The Job
 *  that ran `main`'s build beside this part's on one seed and one database measured them at
 *  `main`'s `9286c1c0` (`logs/infra-6758-e2e-rows2931b-j57xq.log`). After the merge `main`
 *  is this part, so the heights are held here rather than measured again in the run.
 *
 *  Verification v53 lets a row below the split width pass `main`'s height where R9's own parts
 *  need it, and asks the row to name the height they take. They need none: that Job read 72 px
 *  at 820 and 1022 px and 51 to 62 px from the split width up, under `main`'s own at every
 *  width. So the row holds every width to these heights and takes no exception. */
const MAIN_ROW_HEIGHTS: Readonly<Record<string, number>> = {
  "a decision block's question": 78,
  "a question": 78,
  "a question on a document": 78,
  "a reply thread": 102,
  "an agent message": 102,
  "an approval request": 78,
};

/** Each listed row's height, by its own id. */
function rowHeights(page: Page): Promise<Record<string, number>> {
  return page.evaluate(() => {
    const heights: Record<string, number> = {};
    for (const row of document.querySelectorAll<HTMLElement>("[data-inbox-row]")) {
      const id = row.dataset.inboxRow;
      if (id !== undefined && row.getClientRects().length > 0) {
        heights[id] = row.getBoundingClientRect().height;
      }
    }
    return heights;
  });
}

/** Opens the Inbox list at `width` and reads every row's height. */
async function listHeights(
  page: Page,
  width: number,
  named: string
): Promise<Record<string, number>> {
  await openInboxList(page, width, named);
  return rowHeights(page);
}

// Row 31, "an Inbox row is no taller than main's": the owner's words of 2026-12-02 16:28Z,
// "each item seems to take up more vertical space". One row of each kind `list-row.ts` lists is
// seeded once and read at each middle width, against the height `main`'s own build drew that
// kind at (`MAIN_ROW_HEIGHTS`).
// SLOW(>=2s): four widths, with six rows read at each.
test("row 31: an Inbox row is no taller than main's", async ({ page }) => {
  test.slow();
  const seed = await seedRowKinds();
  for (const width of ROW_31_WIDTHS) {
    const part = await listHeights(page, width, `this part at ${width} px`);
    for (const { id, kind } of seed.rows) {
      const named = `${kind} at ${width} px`;
      const onMain = MAIN_ROW_HEIGHTS[kind];
      if (onMain === undefined) throw new Error(`${named}: main's own height for it is unread`);
      const here = part[id] ?? 0;
      expect(here, `${named}: this part's list draws the row`).toBeGreaterThan(0);
      expect(
        Math.round(here),
        `${named}: the row is ${Math.round(here)} px tall against main's ${onMain} px`
      ).toBeLessThanOrEqual(onMain);
    }
  }
});

/** How `line` (`IssueKeyLine`) draws its status word: the word, each word of it that stands on
 *  more than one line, whether any of it stands past the entry's box, and whether the key leaves
 *  its first word room to start on the key's line but not to end there. Null for no word. */
function statusWordOf(
  line: Locator
): Promise<{ broken: string[]; crowded: boolean; outside: boolean; words: string } | null> {
  return line.evaluate((link) => {
    const key = link.querySelector("[data-issue-key]");
    const status = key?.nextElementSibling;
    const text = status?.firstChild;
    const entry = key?.parentElement;
    if (key == null || status == null || entry == null || !(text instanceof Text)) return null;
    const range = document.createRange();
    /** The boxes the status's characters `from` to `to` are drawn in: one for each line. */
    const boxes = (from: number, to: number) => {
      range.setStart(text, from);
      range.setEnd(text, to);
      return [...range.getClientRects()].filter((rect) => rect.width > 0);
    };
    const words: { from: number; to: number; word: string }[] = [];
    const pattern = /\S+/g;
    for (let found = pattern.exec(text.data); found !== null; found = pattern.exec(text.data)) {
      words.push({ from: found.index, to: found.index + found[0].length, word: found[0] });
    }
    const first = words[0];
    if (first === undefined) return null;
    // The width of the first word's first letter, and of the whole word over every line it is on.
    const [letter, whole] = [first.from + 1, first.to].map((to) =>
      boxes(first.from, to).reduce((sum, rect) => sum + rect.width, 0)
    );
    const box = entry.getBoundingClientRect();
    const style = getComputedStyle(status);
    // What the key's line leaves the status: from the key's end and the status's opening margin
    // to the entry's edge.
    const room =
      box.right - key.getBoundingClientRect().right - Number.parseFloat(style.marginLeft);
    const closing = words.length === 1 ? Number.parseFloat(style.marginRight) : 0;
    return {
      broken: words
        .map(({ from, to, word }) => ({ lines: boxes(from, to).length, word }))
        .filter(({ lines }) => lines !== 1)
        .map(({ lines, word }) => `"${word}" stands on ${lines} lines`),
      crowded: letter <= room && whole + closing > room,
      outside: boxes(0, text.length).some(
        (rect) => rect.left < box.left - 1 || rect.right > box.right + 1
      ),
      words: text.data,
    };
  });
}

// Row 32 of Verification v59, "the sidebar's Blocked by and Blocks draw each issue with its
// title, and Blocked by keeps its editor". At `8e696223` both rows
// drew each issue by its key alone and Blocked by had no editor at all, against root R13 - "what
// blocks it and what it blocks with each blocker's title", and "nothing becomes read-only" - and
// against the design's 11.2, which draws "each issue by its status, key, status word and title,
// 10 then '+N'", and 11.3, which lists Blocked by among the fields whose editor is one press
// from the field itself.
// SLOW(>=2s): five issues seeded, then the sidebar read at three widths on the new page and at
// one on today's, with two saves through the editor and one refused list.
test("row 32: the sidebar's Blocked by and Blocks draw each issue with its title, and Blocked by keeps its editor", async ({
  page,
}) => {
  test.slow();
  const seed = await seedBlockedBy();
  /** One row of the sidebar, by the label it stands under. */
  const row = (label: string) => issueSidebar(page).locator(`[data-sidebar-row="${label}"]`);

  for (const [where, address] of [
    ["the new page", `/issues/${seed.issueKey}?issue_page=new`],
    ["today's page", `/issues/${seed.issueKey}`],
  ] as const) {
    for (const width of where === "the new page" ? [1440, 1024, 390] : [1440]) {
      const named = `${where} at ${width} px`;
      await at(page, width);
      await gotoIssuePage(page, address);
      await openSidebarFold(page);
      // The readings below measure drawn words, so they wait for the page's own face.
      await page.evaluate(() => document.fonts.ready.then(() => undefined));
      /** The issues whose key leaves their status word too little room to end on its line. */
      const crowded: string[] = [];

      // Each issue it waits on, and the one it blocks: its status as the page's one icon, its
      // key, its status word and its whole title, all in one link to the issue.
      for (const [label, issues] of [
        [PROPERTY_LABELS.blocked_by, seed.blockers],
        [PROPERTY_LABELS.blocks, [seed.blocked]],
      ] as const) {
        for (const issue of issues) {
          const line = row(label).locator(`[data-sidebar-issue="${issue.key}"]`);
          await expect(line, `${named}: ${label} draws ${issue.key}`).toBeVisible();
          await expect(
            line.locator("svg[data-status-icon]"),
            `${named}: ${issue.key} is drawn with its status`
          ).toHaveAttribute("data-status-icon", issue.status);
          await expect(
            line,
            `${named}: ${issue.key} is drawn with its status word and its whole title`
          ).toContainText(statusLabel(issue.status as Parameters<typeof statusLabel>[0]));
          await expect(line, `${named}: ${issue.key}'s title is whole`).toContainText(issue.title);
          await expect(line, `${named}: ${issue.key} links to its own page`).toHaveAttribute(
            "href",
            new RegExp(`/issues/${issue.key}(?:$|[?#])`)
          );
          // The status word moves as one unit and no word of it breaks; a status of several
          // words may wrap at its spaces, inside the entry.
          const status = await settledValue(`${named}: ${issue.key}'s status word`, () =>
            statusWordOf(line)
          );
          expect(status?.words, `${named}: ${issue.key}'s status word after its key`).toBe(
            statusLabel(issue.status as Parameters<typeof statusLabel>[0])
          );
          expect(
            status?.broken,
            `${named}: a word of ${issue.key}'s status breaks inside itself`
          ).toEqual([]);
          expect(
            status?.outside,
            `${named}: ${issue.key}'s status word stands past its entry`
          ).toBe(false);
          if (status?.crowded === true) crowded.push(issue.key);
        }
      }
      // The seed's wide keys crowd some status word at 1440 px on the new page, so the readings
      // above can see a word break.
      if (where === "the new page" && width === 1440) {
        expect(crowded, `${named}: no key leaves its status word too little room`).not.toEqual([]);
      }
    }
  }

  // Blocked by's own control opens its editor, and a third blocker saves through it.
  await at(page, 1440);
  await gotoIssuePage(page, `/issues/${seed.issueKey}?issue_page=new`);
  const blockedBy = row(PROPERTY_LABELS.blocked_by);
  const editor = blockedBy.getByRole("textbox", { name: `Issues ${seed.issueKey} waits on` });
  const editorTrigger = blockedBy.getByRole("button", {
    name: blockedByControlName(seed.issueKey, 2),
  });
  await expect(editorTrigger, "Blocked by retains its editor control").toBeVisible();
  await editorTrigger.click();
  await expect(editor, "Blocked by's control opened no editor").toBeFocused();
  const keys = seed.blockers.map((blocker) => blocker.key);
  await editor.fill([...keys, seed.spare].join(" "));
  await blockedBy.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }).click();
  await expect
    .poll(async () => (await getIssue(seed.issueKey)).blocked_by, {
      message: "the third blocker was not saved",
    })
    .toEqual([...keys, seed.spare]);
  await expect(
    blockedBy.locator(`[data-sidebar-issue="${seed.spare}"]`),
    "the row does not draw the blocker the editor added"
  ).toBeVisible();

  // And one removed through it.
  await blockedBy.getByRole("button", { name: blockedByControlName(seed.issueKey, 3) }).click();
  await editor.fill(keys.join(" "));
  await blockedBy.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }).click();
  await expect
    .poll(async () => (await getIssue(seed.issueKey)).blocked_by, {
      message: "the blocker the editor removed was not saved away",
    })
    .toEqual(keys);
  await expect(
    blockedBy.locator(`[data-sidebar-issue="${seed.spare}"]`),
    "the row still draws the blocker the editor removed"
  ).toHaveCount(0);

  // A key no issue answers to is refused in the row, in the page's own sentence, with the keys
  // the reader typed still in the box (`BLOCKED_BY_REFUSALS`).
  await blockedBy.getByRole("button", { name: blockedByControlName(seed.issueKey, 2) }).click();
  await editor.fill([...keys, "HAC-99999"].join(" "));
  await blockedBy.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }).click();
  await expect(blockedBy.getByRole("alert"), "the refusal is not said in the row").toContainText(
    `${BLOCKED_BY_REFUSALS.not_found.before}HAC-99999${BLOCKED_BY_REFUSALS.not_found.after}`
  );
  await expect(editor, "the refused list left the box").toHaveValue(
    [...keys, "HAC-99999"].join(" ")
  );
});

// Row 33 of Verification v60, "no element of the new page's header or sidebar carries a tooltip"
// (root R6, "no element of the page, outside the application's shell, carries a tooltip").
// At `8e696223` four
// elements of the new page carried a `title`: the header's status, the breadcrumb's parent
// title (row 28 reads that one), the sidebar's Release and its Opened by. What each said is in
// its control's own words or in its accessible name now. Today's issue page keeps its tooltips:
// R6 does not bind it.
test("row 33: no element of the new page's header or sidebar carries a tooltip", async ({
  page,
}) => {
  test.slow();
  const seed = await seedClaimedIssue();
  for (const width of [1440, 1024, 390]) {
    const named = `the new page at ${width} px`;
    await at(page, width);
    await gotoIssuePage(page, `/issues/${seed.issueKey}?issue_page=new`);
    await openSidebarFold(page);
    const sidebar = issueSidebar(page);
    await expect(sidebar, `${named}: the sidebar is drawn`).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);

    for (const [what, scope] of [
      ["the header", page.locator('[data-testid="issue-header"]').first()],
      ["the sidebar", sidebar],
    ] as const) {
      expect(
        await scope.evaluate((root) =>
          [...root.querySelectorAll("[title]")].map(
            (node) => `${node.tagName.toLowerCase()} ${node.getAttribute("title") ?? ""}`
          )
        ),
        `${named}: no element of ${what} carries a tooltip`
      ).toEqual([]);
    }

    // The status's word is in its control's own name, where its tooltip said it.
    const status = listTrigger(
      page.locator('[data-testid="issue-header"]').first(),
      PROPERTY_LABELS.status
    ).first();
    await expect(status, `${named}: the status control`).toBeVisible();
    await expect(
      status,
      `${named}: the status's word stands in its control's name`
    ).toHaveAccessibleName(new RegExp(statusLabel(seed.status)));

    // Release says what its tooltip said, in its name; Opened by says it in its own words.
    const release = sidebar.getByRole("button", { name: /^Release\b/ });
    await expect(release, `${named}: the claim's Release`).toBeVisible();
    await expect(
      release,
      `${named}: Release's name says what its tooltip said`
    ).toHaveAccessibleName(/another agent can take the issue/);
    await expect(
      sidebar.locator('[data-sidebar-row="Opened by"]'),
      `${named}: Opened by draws who opened the issue`
    ).toContainText(seed.openedBy);
  }

  // Today's issue page keeps its tooltips: R6 does not bind it.
  await at(page, 1440);
  await gotoIssuePage(page, `/issues/${seed.issueKey}`);
  await page.waitForLoadState("networkidle");
  await expect(
    issueSidebar(page).locator("[title]").first(),
    "today's page keeps the tooltips of its sidebar"
  ).toBeAttached();
});

// Row 34 of Verification v62, "the Review group keeps today's Approve and Request changes".
// At `8e696223` the group
// drew the two controls only while the document's approval was `awaiting` or `stale`, so an
// approved document and one whose reviewer asked for changes offered neither, against root R13
// ("Every control the page offers today it keeps … and nothing becomes read-only") and R31. The
// rule here is today's page's own (`IssueHeader.tsx` on `main`): every approval that is not a
// draft keeps the two controls, and a draft keeps them while a request of its issue is open.
// What the chip draws for a state is today's too: it draws nothing at all for a draft, and no
// Approve for a document approved at its latest version (`doc/ApprovalChip.tsx`), so the draft
// draws neither control and the approved document draws Request changes alone.
// SLOW(>=2s): seven issues seeded, each read on both pages at two widths.
test("row 34: the sidebar's Review group draws the controls of every approval state @phone", async ({
  page,
}) => {
  test.slow();
  const states = await seedReviewStates();
  // 1440 px and 390 px, which the row names; on the `iphone` project, 390 px alone.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", (key: string) => `/issues/${key}?issue_page=new`],
      ["today's page", (key: string) => `/issues/${key}`],
    ] as const) {
      for (const state of states) {
        const named = `${where} at ${width} px, ${state.named}`;
        await gotoIssuePage(page, address(state.issueKey));
        const review = await landedReviewGroup(page, named);

        if (state.chip === null) {
          await expect(
            review,
            `${named}: the group says the document has been asked about`
          ).toContainText("Not requested");
        } else {
          await expect(
            review.locator("button").first(),
            `${named}: the state chip names the state`
          ).toHaveText(state.chip);
        }

        for (const [name, drawn] of [
          ["Approve", state.approve],
          ["Request changes", state.requestChanges],
        ] as const) {
          const control = review.getByRole("button", { name: new RegExp(`^${name}\\b`) }).first();
          if (drawn) {
            await expect(control, `${named}: ${name} stands in the Review group`).toBeVisible();
          } else {
            await expect(control, `${named}: ${name} is in the Review group`).toHaveCount(0);
          }
        }
      }
    }
  }
});

// Row 35 of Verification v62, "on the new page Shift+M names and does what the page does".
// At `8e696223` the new
// page's frame still bound Shift+M as "Open or close Details" at every width (`app.tsx`), beside
// the page's own binding for the sidebar's groups from 761 to 1279 px, so the list of keys named
// a panel the design took away (11.4, "The Details panel, closed by default… Every field it held
// has a place above") and the key opened a drawer where the groups are always drawn. The frame
// binds none now: Shift+M is the sidebar's key alone (the design's 11.5).
test("row 35: on the new page Shift+M is the sidebar's key, and the list of keys says so @phone", async ({
  page,
}) => {
  const key = await seedRootIssue();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the new page at ${width} px`;
    await at(page, width);
    await gotoIssuePage(page, `/issues/${key}?issue_page=new`);

    // The list of keys names Details' key nowhere, and names Shift+M by what the page does with
    // it: the sidebar's groups.
    await page.keyboard.press("?");
    const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(keys, `${named}: the list of keys`).toBeVisible();
    const lines = await keys.evaluate((dialog) =>
      [...dialog.querySelectorAll("li[data-enabled]")].map((line) => ({
        keys: [...line.querySelectorAll("kbd")]
          .map((token) => (token.textContent ?? "").trim())
          .join(" "),
        label: (line.querySelector("span")?.textContent ?? "").trim(),
      }))
    );
    expect(
      lines.map((line) => line.label),
      `${named}: the list of keys names Details' own key`
    ).not.toContain("Open or close Details");
    expect(
      lines.filter((line) => line.keys === "Shift+M").map((line) => line.label),
      `${named}: Shift+M in the list of keys`
    ).toEqual([CONTROL_LABELS.issue_properties]);
    await page.keyboard.press("Escape");
    await expect(keys, `${named}: the list of keys closed`).toBeHidden();

    const fold = page.locator("[data-sidebar-fold] > button[aria-controls]");
    const sidebar = page.locator("[data-issue-sidebar]").first();
    if (width === 1024) {
      // Where the page folds the groups to one line, the key opens them and closes them again.
      await expect(fold, `${named}: the groups are folded to one line`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      await page.keyboard.press("Shift+M");
      await expect(fold, `${named}: Shift+M opened the groups`).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(sidebar, `${named}: the groups are drawn`).toBeVisible();
      await page.keyboard.press("Shift+M");
      await expect(fold, `${named}: Shift+M closed the groups again`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      continue;
    }

    // Where they are always drawn, the key opens no drawer and leaves the focus where it was.
    // The focus is on a row of the page before the press, and the element holding it is marked,
    // so what the row reads after it is the element itself and not its kind.
    await expect(fold, `${named}: the page folds no group away`).toHaveCount(0);
    await focusThePage(page);
    await page.evaluate(() => document.activeElement?.setAttribute("data-key-held-focus", ""));
    await page.keyboard.press("Shift+M");
    await nextFrames(page);
    await expect(
      page.getByTestId("desktop-margin-shell"),
      `${named}: Shift+M opened a drawer`
    ).toBeHidden();
    await expect(sidebar, `${named}: the groups are drawn`).toBeVisible();
    expect(
      await page.evaluate(
        () => document.activeElement?.hasAttribute("data-key-held-focus") ?? false
      ),
      `${named}: Shift+M moved the focus`
    ).toBe(true);
  }
});

// Step 9's review, fix 15: a closed issue's status is a value and no control. The page drew it
// as a select with a chevron, disabled, which says a menu opens where none does - a regression
// against `main` (the design's 11.1 row 3, and 22.9's fault 9). The word is the status's own,
// for a screen reader, since the mark alone carries it on the screen.
test("row 37: a closed issue's status draws no chevron and no menu, and says its word @phone", async ({
  page,
}) => {
  const closed = await seedClosedIssue();
  expect(closed, "no closed issue was seeded").toBeDefined();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the new page at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${closed.issueKey}?issue_page=new`);
    const status = page.locator("[data-header-status]").first();
    await expect(status, `${named}: the closed issue's status`).toBeVisible();
    expect(
      await status.locator("select").count(),
      `${named}: the closed status draws a menu of its own`
    ).toBe(0);
    // Its mark and nothing else: a second shape there is the chevron this fix takes away.
    expect(
      await status.locator("svg").count(),
      `${named}: the shapes the closed status draws`
    ).toBe(1);
    // The box draws the mark's own glyph beside the word, so the word is read inside it.
    await expect(status, `${named}: the closed status says its word`).toContainText(
      `${PROPERTY_LABELS.status} ${statusLabel("done")}`
    );
  }
});

// Step 9's review, fix 8: the header's "⋯" menu opens inside the window. Its control stands at
// the right end of the header, and a panel hung from that control's left ran past the window's
// right edge from 761 px up, where the panel is placed against the control rather than spanning
// the screen.
test("row 38: the header's ⋯ menu opens inside the window @phone", async ({ page }) => {
  const key = await seedRootIssue();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the new page at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${key}?issue_page=new`);
    const more = page
      .getByTestId("issue-header")
      .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions });
    await more.click();
    const panel = page.locator(`[id="${await more.getAttribute("aria-controls")}"]`);
    await expect(panel, `${named}: the menu is open`).toBeVisible();
    // The panel and every row in it: a panel inside the window whose rows run past its right
    // edge says nothing the reader can press there.
    const edges = await panel.evaluate((element) => {
      const boxes = [element, ...element.querySelectorAll("a, button")].map((part) => {
        const rect = part.getBoundingClientRect();
        return { left: rect.left, right: rect.right };
      });
      return {
        left: Math.min(...boxes.map((rect) => rect.left)),
        right: Math.max(...boxes.map((rect) => rect.right)),
      };
    });
    expect(Math.round(edges.right), `${named}: the menu's right edge`).toBeLessThanOrEqual(width);
    expect(Math.round(edges.left), `${named}: the menu's left edge`).toBeGreaterThanOrEqual(0);
  }
});

// Step 9's review, fix 19: the sidebar's About says who opened the issue and when, where it said
// who alone and the reader had to read the history for the day (the design's 11.2, About).
test("row 39: the sidebar's About names who opened the issue and when", async ({ page }) => {
  const key = await seedRootIssue();
  await at(page, 1440);
  await page.goto(`/issues/${key}?issue_page=new`);
  const opened = page.locator('[data-sidebar-row="Opened by"]');
  await expect(opened, "the About group's Opened by row").toBeVisible();
  await expect(opened, "Opened by names nobody").not.toHaveText(/^Opened by\s*$/u);
  await expect(opened.locator("time"), "Opened by says no day").toHaveCount(1);
});

// Step 9's review, fix 1: at 1024 px the new page's Conversation drew the Contents pane over the
// thread - two columns of text painted on one another, neither readable - because the row that
// holds the pane and the body turned into a row of columns at 1280 px while the pane is drawn
// from 1024 px up (`page-frame.tsx`'s `useContentsPaneFit`). The rules are 21.2's 10 (no
// text is covered) and 1 (one grid), and the spec's R2 for this width.
test("row 40: at 1024 px the Contents pane stands beside the Conversation, never over it", async ({
  page,
}) => {
  const key = await seedRootIssue();
  await at(page, 1024);
  await page.goto(`/issues/${key}/conversation?issue_page=new`);
  const pane = page.getByTestId("issue-contents");
  const column = page.getByTestId("issue-column");
  await expect(pane, "the Contents pane is drawn at 1024 px").toBeVisible();
  await expect(column, "the body's column is drawn").toBeVisible();
  // Each edge is read off the drawn element itself, so no reading of the page decides a path
  // here: the row asserts the two numbers (`e2e/__tests__/zero-wait-probes.test.ts`).
  const [paneRight, columnLeft] = await Promise.all([
    pane.evaluate((element) => element.getBoundingClientRect().right),
    column.evaluate((element) => element.getBoundingClientRect().left),
  ]);
  expect(
    Math.round(paneRight),
    "the pane's right edge stands over the body column"
  ).toBeLessThanOrEqual(Math.round(columnLeft));
});

// SLOW(>=2s): ten ask cards, each written through the API one at a time, are what makes the
// conversation taller than the screen; with fewer the newest card is on screen and the page
// draws no pill at all (`use-follow-latest.ts`), which is the state this row cannot read.
// Step 9's review, fix 9: the pill rides the Conversation's own column. `fixed right-6` stood it
// against the window, over the sidebar's Review group at 1440 px, where Request changes is, and
// over the words of a card at the narrower widths (the design's 21.2 rule 10).
test("row 41: Jump to latest stands inside the Conversation's column and over no sidebar @phone", async ({
  page,
}) => {
  const seed = await seedAnswerActs(5);
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `today's page at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" }).first();
    await expect(turns, `${named}: the conversation's turns`).toBeVisible();
    // The pill stands while the newest card is off the screen. The conversation draws its
    // newest card first (`use-follow-latest.ts`'s `NEWEST_TURN_SELECTOR`), so the reader who
    // has not followed it is the one who has read down to its oldest card: bringing that card
    // into view carries the newest off whichever box scrolls them.
    await turns.locator("[data-turn]").last().scrollIntoViewIfNeeded();
    const jump = page.getByTestId("jump-to-latest");
    await expect(jump, `${named}: Jump to latest`).toBeVisible();
    const [pillRight, columnRight] = await Promise.all([
      jump.evaluate((element) => element.getBoundingClientRect().right),
      turns.evaluate((element) => element.getBoundingClientRect().right),
    ]);
    expect(
      Math.round(pillRight),
      `${named}: the pill's right edge stands past the column's`
    ).toBeLessThanOrEqual(Math.round(columnRight) + 1);
    if (width !== 1440) continue;
    // Where the margin is a column of its own, the sidebar's groups stand in it: the pill is
    // left of its left edge, so it covers none of them.
    const sheetLeft = await page
      .getByTestId("margin-sheet")
      .evaluate((element) => element.getBoundingClientRect().left);
    expect(
      Math.round(pillRight),
      `${named}: the pill stands over the margin's column`
    ).toBeLessThanOrEqual(Math.round(sheetLeft));
  }
});

// Step 9's review, fix 10: the sidebar's "Messages go to" names where a person's answers,
// comments and messages go beside the route (the design's 11.2, People). It said the route
// alone, so a reader of an issue with a claim and no route read "No route" and nothing of the
// agent that would get their words.
test("row 42: the sidebar's Messages go to names the claim's copy and the spec's agents", async ({
  page,
}) => {
  const claimed = await seedClaimedIssue();
  const unclaimed = await seedRootIssue();
  await at(page, 1440);
  for (const [issueKey, mark, words] of [
    [claimed.issueKey, "claim", STATE_LINES.route_claim_copy],
    [unclaimed, "none", STATE_LINES.route_goes_to_spec],
  ] as const) {
    await page.goto(`/issues/${issueKey}?issue_page=new`);
    const row = page.locator('[data-sidebar-row="Messages go to"]').first();
    await expect(row, `${issueKey}: the Messages go to row`).toBeVisible();
    await expect(
      row.locator(`[data-route-goes="${mark}"]`),
      `${issueKey}: where its words go`
    ).toHaveText(words);
  }
});

// Step 9's review, fix 11: the sidebar's "Claimed by" is the row's label and then its value, on
// either issue page (the design's 11.2, People). Today's page drew a pill there that said
// "Claimed by" again after the row's own label, cut the holder inside its issue key, and left a
// "·" alone at the end of a line (the design's 21.2 rules 4 and 5, 22.9's fault 10; c-fixes row
// 25).
test("row 43: today's sidebar draws the claim as the row's value, uncut, with no orphaned ·", async ({
  page,
}) => {
  const seed = await seedLongClaim();
  await at(page, 1440);
  await page.goto(`/issues/${seed.issueKey}`);
  const row = page.locator('[data-sidebar-row="Claimed by"]').first();
  const claim = row.getByTestId("issue-claim");
  await expect(claim, "the sidebar's claim").toBeVisible();
  await expect(claim, "the claim says Claimed by after the row's own label").not.toContainText(
    "Claimed by"
  );
  await expect(claim, "the claim names its holder").toContainText("HAC-2397");
  // No part of the value is cut: a name cut with an ellipsis loses the end of the issue key,
  // which is what names the agent's own issue.
  expect(
    await row.evaluate((element) =>
      [...element.querySelectorAll<HTMLElement>("*")]
        .filter(
          (part) =>
            getComputedStyle(part).textOverflow === "ellipsis" &&
            part.scrollWidth > part.clientWidth + 1
        )
        .map((part) => part.textContent ?? "")
    ),
    "a part of the claim is cut with an ellipsis"
  ).toEqual([]);
  // Each divider the chip draws - a "·" of its own, between the holder, the age and what the
  // liveness adds - keeps the words on both sides of it: on its line there is drawn text
  // before it and after it, so no line ends with "·" and none starts with "· not running".
  // The holder's own title keeps its " · " by `AgentName`'s rule, inside one run of words.
  expect(
    await claim.evaluate((element) => {
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      const boxes: { left: number; right: number; top: number; words: string }[] = [];
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const words = node.textContent ?? "";
        if (words.trim() === "") continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        for (const rect of range.getClientRects()) {
          boxes.push({ left: rect.left, right: rect.right, top: Math.round(rect.top), words });
        }
      }
      const online = (box: { top: number }, other: { top: number }) =>
        Math.abs(box.top - other.top) <= 1;
      return boxes
        .filter((box) => box.words.trim() === "·")
        .filter(
          (dot) =>
            !boxes.some((box) => box !== dot && online(box, dot) && box.right <= dot.left + 1) ||
            !boxes.some((box) => box !== dot && online(box, dot) && box.left >= dot.right - 1)
        )
        .map((dot) => `a line of the claim begins or ends at "${dot.words.trim()}"`);
    }),
    "the claim leaves a · alone on a line"
  ).toEqual([]);
  // The issue key the holder's title ends in is one run, which never breaks inside itself: the
  // row wraps between the role's words and keeps " · HAC-2397" whole. The Claimed by row drew
  // "INFRA-" over "4869" (`sidebar-1196-new-1440x900-whole-2.png`; the triage's item 25; the
  // design's Part 2, 9.3, and Part 5, 22.4 fault 3).
  expect(
    await claim.evaluate((element) => {
      const key = element.querySelector("[data-name-key]");
      if (key === null) return "the holder's name draws no key of its own";
      const range = document.createRange();
      range.selectNodeContents(key);
      const lines = [...range.getClientRects()].filter((rect) => rect.width > 0).length;
      return lines === 1 ? "" : `the key stands on ${lines} lines: ${key.textContent ?? ""}`;
    }),
    "the claim breaks inside the issue key its holder's title ends in"
  ).toBe("");
});

// Step 9's review, fix 13: the sidebar's Review group names every gated document of the tree,
// not the spec alone, and says what the tree waits on. The group drew one approval, so a reader
// of a gated issue could not see that its Verification stands in the gate too, nor that the
// tree under it is held (the design's 11.2, Review).
test("row 44: the sidebar's Review group names each gated document and the step the tree waits on", async ({
  page,
}) => {
  const { issueKey } = await seedGatedTree();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", `/issues/${issueKey}?issue_page=new`],
      ["today's page", `/issues/${issueKey}`],
    ] as const) {
      const named = `${where} at ${width} px`;
      await gotoIssuePage(page, address);
      const review = await landedReviewGroup(page, named);
      // One line for each step of the issue's own gates: the spec's approval first, then each
      // other gated document in the order the read answers them - the route's step order,
      // `criteria` - by the name the page draws for the document that step reviews. The read
      // answers the spec last, and drawn in that order the group put Verification above Spec,
      // which 11.2 Review puts the other way about (`sidebar-1196-new-1440x900-whole-2.png`;
      // `issue/gated-steps.ts`'s `specFirst`).
      expect(
        await review
          .locator("[data-approval-step]")
          .evaluateAll((steps) => steps.map((step) => step.getAttribute("data-approval-step"))),
        `${named}: the gated documents the group names, the spec's step first`
      ).toEqual(["spec", "criteria"]);
      await expect(
        review.locator('[data-approval-step="criteria"]'),
        `${named}: the Verification step names its document`
      ).toContainText("Verification");
      // The tree is held on `criteria` alone, and that document is not approved, so the sentence
      // stands under it and under no other step.
      await expect(
        review.locator('[data-approval-step-waits="criteria"]'),
        `${named}: what the tree waits on`
      ).toHaveText(STATE_LINES.tree_waits);
      await expect(
        review.locator('[data-approval-step-waits="spec"]'),
        `${named}: the spec, which holds no tree, says the tree waits on it`
      ).toHaveCount(0);
    }
  }
});

// Step 9's review, fix 7, "at 390 px the header's own acts stand on the tree's line, each as its
// mark": it read the phone header of both pages and found the tree
// stacked onto four to six rows, with a "›" alone on one of them, the parent's key glued to its
// title, that title cut inside a word, and Pin, "Close issue" and the "⋯" fallen onto a row of
// their own under it (`header-481-today-390x844-whole-1.png`, `issue-481-new-390x844.png`). The
// design's 390 px pictures draw one row: the parent's key, the issue's key and the copy control,
// with the acts at its right end as marks, and neither the project nor the parent's title
// (Part 2, 11.1 rows 1 and 9; Part 4, 18.1; Part 5, 21.2 rules 2, 4, 9 and 10). The whole title
// stays in the crumb's link's name, after its key and a space, so a reader who cannot see it is
// told it; row 28 reads the widths that draw it.
test("row 45: at 390 px the header's acts stand on the tree's line as marks, on both pages @phone", async ({
  page,
}) => {
  // Two trees: the seed project's own keys, and a project whose key is as wide as the
  // pictures', using nine-character keys. The row read the narrow pair as fitting while
  // the pictures showed the wide one wrapping, the copy control on a line of its own
  // (`header-481-new-390x844-whole-1.png`), so it reads both now.
  const seeds = [await seedLongParentTitle(), await seedWideKeyParent()];
  await at(page, 390);
  for (const seed of seeds) {
    for (const [where, address] of [
      ["today's page", `/issues/${seed.issueKey}`],
      ["the new page", `/issues/${seed.issueKey}?issue_page=new`],
    ] as const) {
      const named = `${where} at 390 px on ${seed.parent.key}`;
      await page.goto(address);
      await expect(
        page.getByRole("heading", { level: 1 }).first(),
        `${named}: the page's title`
      ).toBeVisible();
      await page.waitForLoadState("networkidle");
      await nextFrames(page);
      const header = page.locator('[data-testid="issue-header"]').first();
      const row = header.locator('[data-testid="issue-identity"]').first();
      await expect(row, `${named}: the header's first row`).toBeVisible();
      const rowBox = await boxOf(row, `${named}: the header's first row`);

      // The parent's key and its whole title, a space between them, in the crumb's link's name;
      // the title itself is drawn nowhere at this width, so no word of it is cut.
      const crumbLink = row.locator("a:has([data-breadcrumb-title])").first();
      await expect(
        crumbLink,
        `${named}: the parent's crumb names its key and its whole title, parted by a space`
      ).toHaveAccessibleName(`${seed.parent.key} ${seed.parent.title}`);
      expect(
        await row
          .locator("[data-breadcrumb-title]")
          .first()
          .evaluate((node) => Math.round(node.getBoundingClientRect().width)),
        `${named}: the parent's title is drawn nowhere at this width`
      ).toBeLessThanOrEqual(1);

      // The row is one line: 36 px, the phone's control height, and never two of them. A row of
      // two lines is what the review found, with the acts or a lone "›" on the second.
      expect(
        Math.round(rowBox.height),
        `${named}: the header's first row stands on one line, ${Math.round(rowBox.height)} px tall`
      ).toBeLessThanOrEqual(44);

      // Pin, Close issue and the "⋯": each its mark alone, on the row's own line, named.
      const middle = rowBox.y + rowBox.height / 2;
      for (const [what, control] of [
        ["Pin", row.getByRole("button", { name: /^(Pin|Unpin) issue$/ })],
        ["Close issue", row.getByRole("button", { exact: true, name: "Close issue" })],
        ["⋯", row.getByRole("button", { name: /^(More|Issue actions)$/ })],
      ] as const) {
        const act = control.first();
        await expect(act, `${named}: ${what}`).toBeVisible();
        const box = await boxOf(act, `${named}: ${what}`);
        expect(
          Math.abs(box.y + box.height / 2 - middle),
          `${named}: ${what} stands on the row's line, its centre at ${Math.round(box.y + box.height / 2)} px against the row's ${Math.round(middle)} px`
        ).toBeLessThanOrEqual(2);
        expect(
          Math.round(box.width),
          `${named}: ${what} is drawn as its mark, ${Math.round(box.width)} px wide`
        ).toBeLessThanOrEqual(44);
        expect(
          Math.round(box.height),
          `${named}: ${what} keeps the phone's control height, ${Math.round(box.height)} px tall`
        ).toBeGreaterThanOrEqual(36);
      }

      // Under a finger each of them keeps the 44 px press square (Part 5, 22.3), which the
      // hit-target audit reads over the whole page.
      if (test.info().project.name === "iphone") {
        expect(
          await hitTargetsOf(page, '[data-testid="issue-identity"] .ds-control'),
          `${named}: a press 21 px each way from each act's centre lands on it`
        ).toEqual([]);
      }
    }
  }
});

// Step 9's review, fix 22, "the sidebar draws no doubled rule and the room above Referenced by
// is a step of the spacing scale": it read the sidebar and found two
// rules about 16 px apart and an empty band above "Referenced by"
// (`sidebar-1196-new-1440x900-whole-2.png` and its 1024 and 390 px twins). The room a reader
// sees above "Referenced by" on the new page was 36 px - the outline's own 12 px under its last
// row (`IssueTree.tsx`'s `mb-3`) and the 24 px of the foot's own - and 36 px is no step of the
// spacing scale (the design's Part 3, 15.1; Part 5, 21.2 rule 2). A group's rule parts it from
// the next and stands alone: two rules a few pixels apart read as one thick divider, which
// rule 8 ("borders only where they separate") bans.
test("row 46: the sidebar's rules stand alone and Referenced by keeps the scale's room @phone", async ({
  page,
}) => {
  const key = await seedRootIssue();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${key}/conversation?issue_page=new`);
    await expect(
      page.getByRole("heading", { level: 1 }).first(),
      `${named}: the page's title`
    ).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);
    // Where the width folds the groups to one line, the line is opened first (the design's
    // 11.2).
    if (await openSidebarFold(page)) await nextFrames(page);
    await expect(
      page.locator("[data-issue-sidebar] [data-sidebar-group]").first(),
      `${named}: the sidebar's groups`
    ).toBeVisible();

    // The room above "Referenced by": from the foot of what the page draws last above it to the
    // top of its own box, a step of the spacing scale. Above 760 px that is the outline's last
    // row - the wrapper it stands in is 12 px taller than that row (`IssueTree.tsx`'s `mb-3`),
    // so the room a reader sees is the wrapper's own 12 px and the foot's margin together; at
    // 760 px and below the sidebar stands after the body (the design's 11.2) and the page's
    // foot is under it, so the room is measured from the sidebar's own foot (the triage's
    // item 42, the assertion moved with the place).
    const roomAboveReferences = async (): Promise<number | null> =>
      page.evaluate(() => {
        const refs = document.querySelector<HTMLElement>("[data-issue-references]");
        if (refs === null) return null;
        const top = refs.getBoundingClientRect().top;
        const above = [
          ...document.querySelectorAll<HTMLElement>(
            '[data-testid="issue-column"] [data-node-row], [data-issue-sidebar], [data-decisions-body]'
          ),
        ]
          .map((element) => element.getBoundingClientRect().bottom)
          .filter((bottom) => bottom <= top + 1);
        if (above.length === 0) return null;
        return Math.round(top - Math.max(...above));
      });
    expect(await roomAboveReferences(), `${named}: the room above Referenced by, in pixels`).toBe(
      24
    );

    // The same room under the Decisions view, where the list's own foot margin was 120 px and
    // left an empty band of about 160 px above "Referenced by" (the triage's item 42,
    // `decisions-2947-390x844-whole-34.png`).
    await page.goto(`/issues/${key}/decisions?issue_page=new`);
    await expect(
      page.locator("[data-decisions-body]").first(),
      `${named}: the Decisions view`
    ).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);
    expect(
      await roomAboveReferences(),
      `${named}: the room above Referenced by under the Decisions view, in pixels`
    ).toBe(24);
    // At 390 px the page's foot stands under the sidebar, which the design puts after the body
    // (11.2, 11.3): in the body's column it came between the body and the sidebar.
    if (width <= 760) {
      const order = await page.evaluate(() => {
        const refs = document.querySelector<HTMLElement>("[data-issue-references]");
        const sidebar = document.querySelector<HTMLElement>("[data-issue-sidebar]");
        if (refs === null || sidebar === null) return null;
        return Math.round(
          refs.getBoundingClientRect().top - sidebar.getBoundingClientRect().bottom
        );
      });
      expect(
        order,
        `${named}: Referenced by stands under the sidebar, not above it`
      ).toBeGreaterThanOrEqual(0);
    }
    // Back on the outline, with the groups opened again where this width folds them away: the
    // reading under this one walks the rules the sidebar draws, and a fold closed by the two
    // loads above would leave it nothing to walk.
    await page.goto(`/issues/${key}/conversation?issue_page=new`);
    await expect(
      page.getByRole("heading", { level: 1 }).first(),
      `${named}: the page's title, back on the outline`
    ).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);
    if (await openSidebarFold(page)) await nextFrames(page);
    await expect(
      page.locator("[data-issue-sidebar] [data-sidebar-group]").first(),
      `${named}: the sidebar's groups, back on the outline`
    ).toBeVisible();
    // No rule of the sidebar is doubled: every rule it draws across a group stands at least a
    // step of the scale from the next.
    const doubled = await page.evaluate(() => {
      const found: { at: number; named: string }[] = [];
      for (const sidebar of document.querySelectorAll<HTMLElement>("[data-issue-sidebar]")) {
        const wide = sidebar.getBoundingClientRect().width;
        for (const node of sidebar.querySelectorAll("*")) {
          if (!(node instanceof HTMLElement)) continue;
          const style = getComputedStyle(node);
          const box = node.getBoundingClientRect();
          // A rule parts the groups: it runs the sidebar's own width. A control's border is no
          // rule, and its own look is fix 17's.
          if (box.width < wide - 1 || box.height === 0) continue;
          const name = `${node.getAttribute("data-sidebar-group") ?? node.tagName}`;
          const over = Number.parseFloat(style.borderTopWidth);
          const under = Number.parseFloat(style.borderBottomWidth);
          if (over > 0 && style.borderTopStyle !== "none") {
            found.push({ at: Math.round(box.top), named: `${name} top` });
          }
          if (under > 0 && style.borderBottomStyle !== "none") {
            found.push({ at: Math.round(box.bottom), named: `${name} bottom` });
          }
        }
      }
      found.sort((one, other) => one.at - other.at);
      const close: string[] = [];
      for (let index = 1; index < found.length; index += 1) {
        const one = found[index - 1];
        const other = found[index];
        if (one === undefined || other === undefined) continue;
        if (other.at - one.at < 8) {
          close.push(`${one.named} at ${one.at} px and ${other.named} at ${other.at} px`);
        }
      }
      return close;
    });
    expect(doubled, `${named}: rules of the sidebar that stand together`).toEqual([]);
  }
});

/** Whether `control` is drawn as a ghost: no rule of its own, and no fill but the ground it
 *  stands on (the design's Part 5, 21.2 rule 3). An outlined or filled control answers with the
 *  words that say which, so a failing row names what it found. */
async function ghostFaults(control: Locator, named: string): Promise<string[]> {
  return control.evaluate((node, name) => {
    const clear = (colour: string) => /,\s*0\)$/.test(colour) || colour === "transparent";
    const ground = (from: Element): string => {
      let parent = from.parentElement;
      while (parent !== null) {
        const fill = getComputedStyle(parent).backgroundColor;
        if (!clear(fill)) return fill;
        parent = parent.parentElement;
      }
      return "rgba(0, 0, 0, 0)";
    };
    const style = getComputedStyle(node);
    const found: string[] = [];
    const widths = [
      style.borderTopWidth,
      style.borderRightWidth,
      style.borderBottomWidth,
      style.borderLeftWidth,
    ].map((width) => Number.parseFloat(width));
    if (style.borderStyle !== "none" && widths.some((width) => width > 0.5)) {
      found.push(`${name} draws a rule of ${widths.join("/")} px`);
    }
    const fill = style.backgroundColor;
    if (!clear(fill) && fill !== ground(node)) {
      found.push(`${name} is filled ${fill} on ${ground(node)}`);
    }
    return found;
  }, named);
}

// Step 9's review, fix 26, "the block ask loses the session's copy handles, and keeps `main`'s
// blue edge, fill and MEDIUM pill": a question inside a document drew no head, so the chevron on
// the asker's name that held Copy ID, Copy title and the tmux target was gone and no press
// reached them - a loss against `main`, which drew that chevron - and the block still carried
// the 4 px blue left edge, the pale blue fill and a filled blue upper-case "MEDIUM"
// (`doc-block-ask-linux1622-*`, `doc-boot-test-envs-1440x900-whole-20.png`). The design gives
// the "⋯" menu the copy icon's own place (Part 2, 9.3 row 12 and 9.4) and says the urgency as
// the head's word on the card's own neutral frame (Part 5, 21.2 rules 7 and 8).
test("row 47: the block ask's head holds the session's copy handles, and the block keeps the card's neutral frame @phone", async ({
  page,
}) => {
  const copied = await recordClipboard(page);
  const seed = await seedDecisionBlock({ handles: true, replies: 0 });
  const block = page.locator(`[data-dispatch-ask-block="${seed.blockId}"]`).first();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the block at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/artifacts/${seed.documentSlug}`);
    await expect(block, `${named}: the block`).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);

    // (1) The head's "⋯", and one press from the asking session's three copy handles, each
    // writing its own value: the handles a reader reaches nowhere else on this surface.
    const more = block.locator("[data-ask-more]").first();
    await expect(more, `${named}: the head's ⋯`).toBeVisible();
    await more.click();
    await expect(
      block.locator("[data-ask-more-menu]").first(),
      `${named}: the panel one press opens`
    ).toBeVisible();
    for (const [what, value] of [
      [ASK_CARD_WORDS.copy_id_what, seed.sessionId],
      [ASK_CARD_WORDS.copy_title_what, BLOCK_ASK_SESSION.title],
      [ASK_CARD_WORDS.copy_tmux_what, BLOCK_ASK_SESSION.tmux],
    ] as const) {
      const handle = block.getByRole("button", { exact: true, name: `Copy ${what} ${value}` });
      await expect(handle, `${named}: the menu's Copy ${what}`).toBeVisible();
      await handle.click();
      expect(await copied(), `${named}: what Copy ${what} wrote`).toContain(value);
    }

    // (2) No part of the block draws the 4 px blue left edge or the pale blue fill: the block's
    // own frame draws a hairline at most, and nothing inside it draws an edge of the width the
    // accent had. The parts a card draws rules with - a quoted passage's 2 px rule, a session's
    // state mark - are no accent and stand under that width.
    const frame = await block.evaluate((node) => {
      const clear = (colour: string) => /,\s*0\)$/.test(colour) || colour === "transparent";
      const thick: string[] = [];
      for (const part of [node, ...node.querySelectorAll("*")]) {
        const style = getComputedStyle(part);
        const left = Number.parseFloat(style.borderLeftWidth);
        if (style.borderLeftStyle !== "none" && left > (part === node ? 1 : 2)) {
          thick.push(`${part.tagName.toLowerCase()} draws a ${left} px left edge`);
        }
      }
      let behind = node.parentElement;
      while (behind !== null && clear(getComputedStyle(behind).backgroundColor)) {
        behind = behind.parentElement;
      }
      const fill = getComputedStyle(node).backgroundColor;
      return {
        onTheGround:
          clear(fill) || fill === (behind === null ? "" : getComputedStyle(behind).backgroundColor),
        thick,
      };
    });
    expect(frame.thick, `${named}: left edges thicker than a hairline`).toEqual([]);
    expect(frame.onTheGround, `${named}: the block's frame takes no tint of its own`).toBe(true);

    // (3) The urgency stands as the head's word, in its own tone, with no filled upper-case
    // pill behind it.
    const urgency = block.locator("[data-dispatch-ask-pill]").first();
    await expect(urgency, `${named}: the urgency's word`).toHaveText(ASK_SHARED_WORDS.urgency.med);
    expect(
      await urgency.evaluate((node) => {
        const style = getComputedStyle(node);
        return { fill: style.backgroundColor, letters: style.textTransform };
      }),
      `${named}: the urgency is a word, not a filled pill`
    ).toEqual({ fill: "rgba(0, 0, 0, 0)", letters: "none" });
  }
});

// Step 9's review, fix 17, "button styles across the card and the sidebar": Release was a filled
// grey-blue button and Pin, Close issue and the "⋯" were outlined among ghost controls, so a
// header of equal, competing buttons stood where the design keeps one filled primary, one
// outlined secondary beside it and ghost everywhere else (rule 3;
// `menu-header-more-1440x900-menu.png`, every `sidebar-*` tile). The control heights are the
// audit's ("audit: every control's height is the design language's control height for its
// width"); this row reads the styles alone.
test("row 48: the header's acts and the sidebar's Release are ghost controls @phone", async ({
  page,
}) => {
  const { issueKey: key } = await seedClaimedIssue();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    const named = `the new page at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${key}?issue_page=new`);
    await expect(
      page.getByRole("heading", { level: 1 }).first(),
      `${named}: the page's title`
    ).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);
    const header = page.locator('[data-testid="issue-header"]').first();
    const found: string[] = [];
    for (const [what, control] of [
      ["Pin", header.getByRole("button", { name: /^(Pin|Unpin) issue$/ })],
      ["Close issue", header.getByRole("button", { exact: true, name: "Close issue" })],
      ["the ⋯", header.getByRole("button", { name: /^(More|Issue actions)$/ })],
    ] as const) {
      const act = control.first();
      await expect(act, `${named}: ${what}`).toBeVisible();
      found.push(...(await ghostFaults(act, what)));
    }
    // The sidebar's Release, which the claim's row draws.
    const release = page.locator("[data-issue-sidebar]").getByRole("button", { name: /^Release/ });
    await expect(release.first(), `${named}: the sidebar's Release`).toBeVisible();
    found.push(...(await ghostFaults(release.first(), "Release")));
    expect(found, `${named}: controls the design draws ghost that are not`).toEqual([]);
  }
});

// Step 9's review, fix 25, "a session with no title is named by its id outside the card":
// "session:01a1dd49…" stood in Inbox rows, in a retracted record, in a Referenced by row and in
// the Reaches list, because the card's word for a session nothing names was scoped to the framed
// card alone (`inbox-list-390x844.png`, `menu-card-reaches-1440x900-menu.png`). The design's
// 9.2 row 4 (root R22) names a session the same way everywhere: "A session with no title is
// never named by its id".
test("row 49: a session with no title is named by the page's word, never by its id @phone", async ({
  page,
}) => {
  // The block's asking session gives itself no title, so every place that names it falls back
  // to its short address unless the page's own word stands there. The Inbox narrowed to that
  // session names it in its filter chip, or its Agent field, whatever the list holds.
  const seed = await seedDecisionBlock({ replies: 2 });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the Inbox at ${width} px`;
    await at(page, width);
    await page.goto(`/?agent=${seed.sessionId}&assignee=everyone`);
    // From 1280 px the head draws its own line and the narrowing's chips stand in it. Below that
    // width the head is #6908's one control bar, whose Filter fields name the agent the list is
    // narrowed to in their Agent row (the panels design, 4.3 and F7; on a phone the fields stand
    // in Inbox options, which `openFilterFields` opens), so the reader opens Filter to see it.
    const chip =
      width < 1280
        ? (await openFilterFields(page)).locator("[data-inbox-agent-row]")
        : page.getByText(`Asks from ${ASK_CARD_WORDS.unnamed_agent}`).first();
    await expect(chip, `${named}: the agent the list is narrowed to`).toBeVisible();
    await expect(chip).toContainText(ASK_CARD_WORDS.unnamed_agent);
    await page.waitForLoadState("networkidle");
    // And no part of the page draws a session's address in place of a name.
    const addresses = await page.evaluate(() => {
      const found: string[] = [];
      const parts = document.querySelectorAll<HTMLElement>("[data-inbox-row], header");
      for (const node of parts) {
        const words = node.innerText;
        if (/session:[0-9a-z-]/i.test(words)) found.push(words.slice(0, 80));
      }
      return found;
    });
    expect(addresses, `${named}: what names a session by its address`).toEqual([]);
  }
});

// Step 9's review, fix 29, "small sidebar wording": Advances drew a bare "+" on today's page
// where the design says "Add a priority" when the issue advances none, and Children drew an
// empty value where its neighbours say "None" (`issue-1196-today-1440x900.png`,
// `dashboard-2947-1440x900.png`; the design's 11.2, "Every group shows even when a value is
// empty"). The sidebar is one component, so both pages draw the same words.
test("row 50: the sidebar says Add a priority and None where a row has no value @phone", async ({
  page,
}) => {
  // An issue of its own, which advances nothing and has no child under it.
  const { issueKey: key } = await seedOpenAsk({ replies: 0 });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", `/issues/${key}?issue_page=new`],
      ["today's page", `/issues/${key}`],
    ] as const) {
      const named = `${where} at ${width} px`;
      await page.goto(address);
      await expect(
        page.getByRole("heading", { level: 1 }).first(),
        `${named}: the page's title`
      ).toBeVisible();
      await page.waitForLoadState("networkidle");
      const sidebar = issueSidebar(page);
      await expect(
        sidebar.locator("[data-sidebar-group]").first(),
        `${named}: the sidebar's groups`
      ).toBeVisible();
      // Advances: the control says what it does and is named after its words and the issue.
      const advances = sidebar.getByRole("button", {
        exact: true,
        name: `${CONTROL_LABELS.add_priority} ${CONTROL_LABELS.control_name_to} ${key}`,
      });
      await expect(advances.first(), `${named}: the Advances row's control`).toHaveText(
        CONTROL_LABELS.add_priority
      );
      // Children: an issue with none says so, where the row was left blank.
      await expect(
        sidebarRow(sidebar, "Children"),
        `${named}: the Children row of an issue with none`
      ).toContainText("None");
    }
  }
});

// Step 9's review, fix 32, "colour outside its one job": "This issue is closed." sat on a yellow
// fill, where yellow says an issue in progress or in review and nothing else (rule 7;
// `dashboard-2947-1440x900.png` and its 1024 and 390 px twins; the design's 15, "the closed line
// is neutral"). The children's bar is fix 12's row's; this row reads the banner, on both pages.
test("row 51: a closed issue's line stands on a neutral surface, never a yellow fill @phone", async ({
  page,
}) => {
  // A closed issue, as row 37 reads one.
  const key = (await seedClosedIssue()).issueKey;
  expect(key, "no closed issue was seeded").toBeDefined();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", `/issues/${key}?issue_page=new`],
      ["today's page", `/issues/${key}`],
    ] as const) {
      const named = `${where} at ${width} px`;
      await page.goto(address);
      await expect(
        page.getByRole("heading", { level: 1 }).first(),
        `${named}: the page's title`
      ).toBeVisible();
      await page.waitForLoadState("networkidle");
      const line = page
        .locator('[data-testid="issue-header"]')
        .getByText(STATE_LINES.closed)
        .first();
      await expect(line, `${named}: the closed line`).toBeVisible();
      // Its fill is neutral: no hue of its own. A yellow fill reads as an issue in progress.
      // A computed colour comes back in whatever syntax its token is written in - `oklch()` for
      // the page's own palette - so it is painted once and read back in sRGB, where the spread
      // of the three channels says how far from grey it is.
      const fill = await line.evaluate((node) => {
        const box = node.closest("p,div") ?? node;
        const read = getComputedStyle(box).backgroundColor;
        const canvas = document.createElement("canvas");
        canvas.width = 1;
        canvas.height = 1;
        const paint = canvas.getContext("2d");
        if (paint === null) return { read, spread: -1 };
        // A syntax the canvas does not take leaves the fill as it was, which this reads as a
        // failure to measure rather than as a neutral colour.
        paint.fillStyle = "#ff0000";
        paint.fillStyle = read;
        if (paint.fillStyle === "#ff0000") return { read, spread: -1 };
        paint.fillRect(0, 0, 1, 1);
        const [red = 0, green = 0, blue = 0] = paint.getImageData(0, 0, 1, 1).data;
        return { read, spread: Math.max(red, green, blue) - Math.min(red, green, blue) };
      });
      expect(
        fill.spread,
        `${named}: the closed line's fill ${fill.read} was not measured`
      ).toBeGreaterThanOrEqual(0);
      expect(
        fill.spread,
        `${named}: the closed line's fill ${fill.read} carries a hue of its own`
      ).toBeLessThanOrEqual(12);
    }
  }
});

// Step 9's review, fix 3, "what the question is about stands above the byline and the
// question": the anchored quote with its document link was the card's first child, over who
// asked (`margin-anchored-1196-*`, `inbox-list-1440x900.png`, every `drawer-*` picture). The
// accepted root R37 and the design's 9.2 orders 4, 5 and 6 give one order: the question, then
// what it is about, then the options.
test("row 52: what a question is about stands under the question and under the byline @phone", async ({
  page,
}) => {
  const seed = await seedAnchoredAsk();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the reading pane at ${width} px`;
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const card = inboxCard(page, seed.askId);
    const about = card.locator("[data-ask-about]").first();
    await expect(about, `${named}: what the question is about`).toBeVisible();
    for (const [what, part] of [
      ["the byline", card.locator("[data-ask-byline]").first()],
      ["the question", card.locator("[data-ask-question]").first()],
    ] as const) {
      expect(
        await above(part, about),
        `${named}: ${what} stands above what the question is about`
      ).toBe(true);
    }
  }
});

// Step 9's review, fix 31, "a question's options are not on the 28 px indent and stair-step":
// A, B and C started at about 480, 489 and 487 px, because the ✓ took its glyph's width and its
// spacer took none (`ask-declined-481-threads-*`, the `decisions-2947` card tiles; the design's
// Part 5, 21.2 rules 1 and 6). The mark's column is one width for every row, chosen or not, so
// every option's words start on one x.
test("row 53: a record's options start their words on one column @phone", async ({ page }) => {
  // An answered question is no Inbox item, so its record is read where a settled ask stands:
  // its own Threads page, which draws the card with its record (`surfaces`, "Threads").
  const seed = await seedAnsweredQuestion(0);
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the record at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
    await expect(
      page.locator("[data-thread-record]").first(),
      `${named}: the thread's record`
    ).toBeVisible();
    await page.waitForLoadState("networkidle");
    const card = page.locator(`[data-ask-card="${seed.askId}"]`).first();
    const options = card.locator("li[data-selected]");
    await expect(options.first(), `${named}: the record's options`).toBeVisible();
    expect(await options.count(), `${named}: how many options the record draws`).toBe(
      OPTIONS.length
    );
    const starts = await options.evaluateAll((rows) =>
      rows.map((row) => {
        const words = row.lastElementChild ?? row;
        return Math.round(words.getBoundingClientRect().left);
      })
    );
    expect(
      [...new Set(starts)],
      `${named}: the x each option's words start at, ${starts.join(", ")}`
    ).toHaveLength(1);
    // That one column is the design's named indent: the 20 px mark column, then 8 px, from the
    // card's own content edge. The record's words stood 20 px in and a choosable option's 41
    // (`inbox-question-1440x900.png`, `decisions-2947-1440x900-whole-5.png`; the triage's
    // item 34; the design's Part 5, 21.2 rule 1).
    const edge = (await wordsAtContentEdge(page, seed.askId)).contentLeft;
    expect(
      Math.round((starts[0] ?? 0) - edge),
      `${named}: the options' words stand ${Math.round((starts[0] ?? 0) - edge)} px inside the card's content edge`
    ).toBe(28);
  }
});

// Step 9's review, fix 33, "the answer box omits Ctrl/⌘+Enter sends": the design's 9.2 row 10b
// keeps that hint in today's box, and no card drew it (the `drawer-*` pictures,
// `inbox-question-pane-*`). The key itself is `${KEYS_ROW}`'s; this row reads that the box says
// so.
test("row 54: the answer box says which keys send it @phone", async ({ page }) => {
  const seed = await seedOpenAsk({ replies: 0 });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the open question at ${width} px`;
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const card = inboxCard(page, seed.askId);
    await expect(
      card.locator("[data-send-hint]").first(),
      `${named}: the hint in the answer box`
    ).toHaveText(ASK_FORM_WORDS.key_sends);
  }
});

// Step 9's review, visual issue a #7, "the agent name sits about 12 px right of the person's
// name because a ring mark sits between avatar and name" (rules 1, 5 and 6; seen on every tile
// with a thread). A byline draws the author's avatar, so the state mark follows the name there
// and both start on the column the avatar leaves.
test("row 55: in a thread an agent's name and a person's start on one column @phone", async ({
  page,
}) => {
  const seed = await seedOpenAsk({ replies: 2 });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the thread at ${width} px`;
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const card = inboxCard(page, seed.askId);
    const bylines = card.locator("[data-reply-byline]");
    await expect(bylines.first(), `${named}: the thread's bylines`).toBeVisible();
    expect(await bylines.count(), `${named}: how many replies the thread draws`).toBe(2);
    // Where each name's first letter is drawn, not where its byline's box starts: the state
    // mark is drawn inside that box, so a mark before the name moves the name alone.
    const starts = await bylines.evaluateAll((rows) =>
      rows.map((row) => {
        const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
        let node = walker.nextNode();
        while (node !== null && (node.textContent ?? "").trim() === "") node = walker.nextNode();
        if (node === null) return -1;
        const range = document.createRange();
        range.selectNodeContents(node);
        return Math.round(range.getBoundingClientRect().left);
      })
    );
    expect(starts, `${named}: a byline that draws no name`).not.toContain(-1);
    expect(
      Math.abs((starts[0] ?? 0) - (starts[1] ?? 0)),
      `${named}: the two names start at ${starts.join(" and ")} px`
    ).toBeLessThanOrEqual(1);
  }
});

// Step 9's review, fix 16, "the Inbox list repeats the band's priority on every row, and its
// columns do not line up": under the band "P0 (47)" every row still carried a "P0" tag, and
// because each mark took only its own width the issue started at a different x in every row
// (`inbox-question-pane-1440x900.png`, read: keys at x≈473, 490, 523 and 403). The design's
// 10.1 row 2 gives the list one rule: the band says the priority where the list is grouped by
// it, and "the priority, the urgency and the issue stand on the same columns in every row".
// A band says it only where the list draws its heading: on a phone and at the middle widths the
// first band draws none, so that the list's first row starts within 128 px of the window's top
// (row 27), and its rows say their priority themselves, beside their urgency, while the band
// under it draws its heading at every width and its rows still repeat nothing.
test("row 56: grouped by priority, the band says it and every row's issue starts on one column @phone", async ({
  page,
}) => {
  // Three open questions on one issue, which carries P1: the band says the priority and the
  // three rows wear urgencies of different widths, so a row whose marks keep no column would
  // start its issue somewhere else. One more question, on an issue at P2, stands in a second
  // band under the first.
  await seedThreeOpenQuestions();
  await seedOpenAsk({
    priority: 2,
    title: "Move the mirror's window an hour later after the cutover",
    urgency: "low",
  });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the Inbox at ${width} px`;
    await at(page, width);
    await page.goto("/?group=priority&assignee=everyone");
    await expectInboxRead(page, `${named}: the Inbox's own read answers`);
    const rows = page.locator("[data-inbox-row]").filter({ visible: true });
    await expect(rows.first(), `${named}: the list's rows`).toBeVisible();
    await expect(
      page.locator('[data-inbox-row][data-inbox-group="P2"]').filter({ visible: true }),
      `${named}: the P2 question's row`
    ).toHaveCount(1);
    await page.waitForLoadState("networkidle");
    await nextFrames(page);

    // Each band heading of the list, by its words ("P1 (4)"), and each row: its band, its box,
    // where its key, its priority's column and its urgency's column start, and each priority tag
    // it wears.
    const read = await page.evaluate(() => {
      const list = document.querySelector('[data-testid="inbox-list"]');
      if (list === null) throw new Error("the page draws no Inbox list");
      const headings = Array.from(list.querySelectorAll("h2"), (heading) => ({
        drawn: heading.getClientRects().length > 0,
        words: (heading.textContent ?? "").trim(),
      }));
      const rows = Array.from(list.querySelectorAll("[data-inbox-row]"), (row) => {
        const leftOf = (selector: string) => {
          const part = row.querySelector(selector);
          return part === null ? null : Math.round(part.getBoundingClientRect().left);
        };
        const tags = Array.from(row.querySelectorAll("[data-inbox-priority]"), (tag) => {
          // Beside the urgency: in the priority's column, which the urgency's column follows, and
          // ending where that column starts.
          const next = tag.closest("[data-inbox-priority-column]")?.nextElementSibling ?? null;
          const box = tag.getBoundingClientRect();
          return {
            besideUrgency:
              next !== null &&
              next.hasAttribute("data-inbox-urgency-column") &&
              box.width > 0 &&
              box.right <= next.getBoundingClientRect().left + 1,
            level: tag.getAttribute("data-inbox-priority"),
            words: (tag.textContent ?? "").trim(),
          };
        });
        const key = row.querySelector("[data-inbox-key]");
        const keyBox = key?.getBoundingClientRect();
        const box = row.getBoundingClientRect();
        return {
          band: row.getAttribute("data-inbox-group") ?? "",
          drawn: row.getClientRects().length > 0,
          height: Math.round(box.height),
          id: row.getAttribute("data-inbox-row") ?? "",
          key:
            key === null || keyBox === undefined || keyBox.width === 0
              ? null
              : Math.round(keyBox.left),
          priority: leftOf("[data-inbox-priority-column]"),
          tags,
          top: Math.round(box.top),
          urgency: leftOf("[data-inbox-urgency-column]"),
        };
      });
      return { headings, rows };
    });
    const listed = read.rows.filter((row) => row.drawn);
    // The bands whose heading the list draws, by the heading's words: "P1 (4)" heads P1.
    const headed = new Set<string>();
    for (const heading of read.headings) {
      const band = /^(P\d) \(\d+\)$/.exec(heading.words)?.[1];
      if (heading.drawn && band !== undefined) headed.add(band);
    }

    // The seed's two bands: the three questions' P1 first, and the one question's P2 under it.
    expect(listed[0]?.band, `${named}: the band of the list's first row`).toBe("P1");
    expect(
      listed.filter((row) => row.band === "P1").length,
      `${named}: the rows the P1 band draws`
    ).toBeGreaterThanOrEqual(3);
    expect(
      listed.filter((row) => row.band === "P2").length,
      `${named}: the rows the P2 band draws`
    ).toBe(1);
    // From 1280 px every band draws its heading. Below it, on a phone and at the middle widths
    // (`INBOX_TIGHT_HEAD_QUERY`), the first band draws none, and the band under it still does.
    const firstHeaded = width >= 1280;
    expect(headed.has("P1"), `${named}: the P1 band's heading`).toBe(firstHeaded);
    expect(headed.has("P2"), `${named}: the P2 band's heading`).toBe(true);
    // A row under its band's heading repeats none of the priority the heading says; a row under
    // no heading says its own, beside its urgency.
    for (const row of listed) {
      const where = `${named}: the ${row.band} row ${row.id}`;
      if (headed.has(row.band)) {
        expect(row.tags, `${where}, under its band's heading`).toEqual([]);
      } else {
        expect(row.tags, `${where}, under no heading`).toEqual([
          { besideUrgency: true, level: row.band, words: row.band },
        ]);
      }
    }

    // Every row is one 56 px row, with a tag or without, and on a phone and at the middle widths
    // the list's first row starts within 128 px of the window's top, which is why the first band
    // draws no heading there.
    expect(
      listed.filter((row) => row.height !== 56).map((row) => `${row.id} at ${row.height} px`),
      `${named}: the rows that are not 56 px tall`
    ).toEqual([]);
    if (!firstHeaded) {
      const top = listed[0]?.top ?? Number.NaN;
      expect(
        top,
        `${named}: the list's first row starts ${top} px below the window's top`
      ).toBeLessThanOrEqual(MIDDLE_HEAD_FLOOR);
    }

    // Every row's issue starts on one column, whatever marks the row before it wore: each mark
    // keeps its column's width whether or not the row carries it, at every width (the compact
    // rows of spec R9 and R15). The key, the priority's column and the urgency's column after it
    // are read in each drawn row.
    const starts = {
      key: listed.flatMap((row) => (row.key === null ? [] : [row.key])),
      priority: listed.map((row) => row.priority),
      urgency: listed.map((row) => row.urgency),
    };
    expect(starts.key.length, `${named}: how many rows the list drew`).toBeGreaterThanOrEqual(2);
    expect(
      [...new Set(starts.key)],
      `${named}: the x each row's issue starts at, ${starts.key.join(", ")}`
    ).toHaveLength(1);
    for (const part of ["priority", "urgency"] as const) {
      const columns = starts[part];
      expect(columns, `${named}: a row that draws no ${part} column`).not.toContain(null);
      expect(
        [...new Set(columns)],
        `${named}: the x each row's ${part} column starts at, ${columns.join(", ")}`
      ).toHaveLength(1);
    }
  }
});

// Step 9's review, visual issue a #8, "phone layout": at 390 px Dashboard drew every card
// inside three frames - the panel around the whole of Dashboard, the list item's own frame and
// the card's own - with their edges at about 16, 33 and 46 px, which left a text column of
// about 265 px of 390 (every 390 px picture of `dashboard-1196-new`, `dashboard-481-new`,
// `dashboard-6366-new` and `dashboard-2947`; the design's 21.2 rules 1, 8 and 9). One card's
// chrome, not three: the page's own column is the one inset over the window's edge, the card's
// own content edge the one inset inside it, and nothing of Dashboard's nests between them.
test("row 57: at 390 px a Dashboard card's words start one card inset inside the page @phone", async ({
  page,
}) => {
  const seed = await seedOpenAsk({ replies: 0 });
  // Both hosts of the one list (`dashboard/WaitingList.tsx`): today's page's first tab, and the
  // new page's opening view.
  for (const [address, where] of [
    [`/issues/${seed.issueKey}/dashboard`, "today's page"],
    [`/issues/${seed.issueKey}/dashboard?issue_page=new`, "the new page"],
  ] as const) {
    const named = `Dashboard on ${where} at 390 px`;
    await at(page, 390);
    await page.goto(address);
    const card = page.locator(`[data-testid^="dashboard-item-"] [data-ask-card="${seed.askId}"]`);
    await expect(card, `${named}: the question's card in the list`).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);
    const nesting = await card.evaluate((node) => {
      const main = node.closest("main");
      if (main === null) throw new Error("the card stands in no main");
      // The page's own column, which carries the page's inset: today's page draws it as
      // `<main>`'s own padding, the new page as the issue's column inside it
      // (`issue-page/IssueOutlinePage.tsx`). Every box between that column and the card draws a
      // frame Dashboard nests inside the page's own.
      const frames: string[] = [];
      let column: Element = main;
      for (let box = node.parentElement; box !== null && box !== main; box = box.parentElement) {
        if (box.dataset.testid === "issue-column") {
          column = box;
          break;
        }
        const style = getComputedStyle(box);
        const inset =
          Number.parseFloat(style.paddingLeft) + Number.parseFloat(style.borderLeftWidth);
        if (inset > 0) frames.push(`${box.tagName.toLowerCase()} ${Math.round(inset)} px`);
      }
      const style = getComputedStyle(column);
      const body = node.querySelector("[data-ask-body]");
      if (body === null) throw new Error("the card draws no ask body");
      return {
        columnLeft:
          column.getBoundingClientRect().left +
          column.clientLeft +
          Number.parseFloat(style.paddingLeft),
        frames,
        textWidth: body.getBoundingClientRect().width,
      };
    });
    expect(
      nesting.frames,
      `${named}: the boxes that nest between the page's column and the card`
    ).toEqual([]);
    // One card inset: the card's own 12 px content edge and the 1 px of its frame, which is the
    // whole of what stands between the page's column and the words. The name is the words' own,
    // not `inset`, which the box walk above binds inside its own evaluate.
    const wordsInset =
      Math.round((await wordsAtContentEdge(page, seed.askId)).wordsLeft) -
      Math.round(nesting.columnLeft);
    expect(
      wordsInset,
      `${named}: the card's words start ${wordsInset} px inside the page's column, against one card inset`
    ).toBeLessThanOrEqual(16);
    expect(
      Math.round(nesting.textWidth),
      `${named}: the card's text column is ${Math.round(nesting.textWidth)} px of 390`
    ).toBeGreaterThanOrEqual(300);
  }
});

// Row 58, the drawer's mark checkbox (Verification v68). The
// design's 9.1 takes the checkbox off the open row alone: "The open row draws no mark
// checkbox… The checkbox comes back when the row closes, one press away". At `eaf689bd` the
// drawer drew every row as an open card, so no row drew one and the bulk bar counted nothing
// the drawer showed, which is a loss against `main`, whose drawer rows all carried it.
test("row 58: the drawer's closed rows draw the mark checkbox and its open row draws none @phone", async ({
  page,
}) => {
  const asks = await seedThreeOpenQuestions();
  const first = asks.toldAskId;
  const second = asks.loadedAskId;
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    const named = `the drawer at ${width} px`;
    await at(page, width);
    await gotoIssuePage(page, `/issues/${asks.issueKey}`);
    await page.waitForLoadState("networkidle");
    await focusThePage(page);
    await page.keyboard.press("i");
    const drawer = page.getByTestId("inbox-drawer");
    await expect(drawer, `${named}: the drawer`).toBeVisible();
    const row = (id: string) => drawer.locator(`[data-inbox-row="${id}"]`).first();
    const check = (id: string) => row(id).getByRole("checkbox").first();

    // Every row is closed, so every row draws its checkbox and none draws a card.
    await expect(check(first), `${named}: the first row's mark checkbox`).toBeVisible();
    await expect(check(second), `${named}: the second row's mark checkbox`).toBeVisible();
    await expect(
      drawer.locator("[data-ask-card]"),
      `${named}: no row is open as a card until one is pressed`
    ).toHaveCount(0);

    // A press marks a row, and the bulk bar counts it.
    await check(first).click();
    await expect(check(first), `${named}: the row the press marked`).toBeChecked();
    await expect(
      drawer.getByText("1 selected", { exact: true }),
      `${named}: the bulk bar counts the marked row`
    ).toBeVisible();
    await check(first).click();
    await expect(check(first), `${named}: the row, unmarked again`).not.toBeChecked();

    // The open row is the card, and draws no checkbox of its own.
    await openDrawerRow(page, second);
    await expect(
      row(second).locator(`[data-ask-card="${second}"]`).first(),
      `${named}: the open row draws the question's card`
    ).toBeVisible();
    await expect(check(second), `${named}: the open row draws no mark checkbox`).toHaveCount(0);
    await expect(check(first), `${named}: a row left closed keeps its mark checkbox`).toBeVisible();

    // Closing it brings its checkbox back.
    await row(second).locator("[data-ask-byline]").first().click();
    await expect(
      check(second),
      `${named}: the row, closed again, draws its mark checkbox`
    ).toBeVisible();
    await expect(
      drawer.locator("[data-ask-card]"),
      `${named}: no card stands in the drawer once the row closes`
    ).toHaveCount(0);
  }
});

// c-fixes, Verification v100: a phone row keeps the same write notes as the wide row, under its
// two-line block. Each comparison reads the same write in the same tab at 1440 px and at
// 390 px with touch; changing the width neither reloads nor writes the data.
// @phone-only: the row supplies its own 1440 px reading, so the phone project runs both halves.
// SLOW(>=2s): six held writes, their refusals, two row Retries and an interrupted write's reload.
test("c-fixes v100: phone write notes match the wide list through sends and refusals @phone @phone-only", async ({
  baseURL,
  browser,
}) => {
  const { asks, thread } = await seedListOfThree();
  expect(asks, "the seed holds two open questions").toHaveLength(2);
  const [question, other] = asks;
  if (question === undefined || other === undefined)
    throw new Error("two open questions are needed");
  expect((await getAsk(thread.askId)).ask.state, "the Reply row belongs to a settled ask").toBe(
    "answered"
  );
  const cases: {
    name: string;
    seed: OpenAskSeed;
    row: string;
    method: "POST" | "PUT";
    path: string;
    code: string;
    reason: string;
    out: string;
    rowControl?: "hand-on" | "snooze";
    press: (page: Page, card: Locator) => Promise<void>;
  }[] = [
    {
      code: "CAP_EXCEEDED",
      method: "POST",
      name: "answer",
      out: "Answering…",
      path: `/api/v1/asks/${question.askId}/answer`,
      press: (_page, card) => answerFirstOption(card),
      reason: "The answer's document would be too large to load.",
      row: question.askId,
      seed: question,
    },
    {
      code: "DECLINE_INVALID",
      method: "POST",
      name: "decline",
      out: "Declining…",
      path: `/api/v1/asks/${question.askId}/decline`,
      press: async (page, card) => {
        await card.getByRole("button", { exact: true, name: ASK_DECLINE_WORDS.decline }).tap();
        const dialog = page.getByRole("dialog", { exact: true, name: ASK_DECLINE_WORDS.decline });
        await dialog
          .getByRole("textbox", { name: ASK_DECLINE_WORDS.note })
          .fill("Not mine to say.");
        await dialog.getByRole("button", { exact: true, name: ASK_DECLINE_WORDS.decline }).tap();
      },
      reason: "Dispatch refused this decline.",
      row: question.askId,
      seed: question,
    },
    {
      code: "COMMENT_INVALID",
      method: "POST",
      name: "question back",
      out: "Asking back…",
      path: `/api/v1/issues/${question.issueKey}/comments`,
      press: async (_page, card) => {
        await card.locator("[data-ask-answer]").fill("Which reading decides the cap?");
        await card.getByRole("button", { exact: true, name: ASK_FORM_WORDS.ask_back }).tap();
      },
      reason: "Dispatch refused this question back.",
      row: question.askId,
      seed: question,
    },
    {
      code: "INVALID_SNOOZE",
      method: "PUT",
      name: "snooze",
      out: "Snoozing…",
      path: `/api/v1/me/asks/${question.askId}/snooze`,
      press: (_page, card) =>
        pickFromList(listTrigger(card, new RegExp(`^Snooze ${question.issueKey}\\b`)), "Tomorrow"),
      reason: "snoozed_until must be in the future",
      row: question.askId,
      rowControl: "snooze",
      seed: question,
    },
    {
      code: "ASK_NOT_OPEN",
      method: "PUT",
      name: "hand-on",
      out: "Handing on…",
      path: `/api/v1/asks/${question.askId}/asked-of`,
      press: (_page, card) => handTo(card, "bob"),
      reason: "only open asks may be handed to another person",
      row: question.askId,
      rowControl: "hand-on",
      seed: question,
    },
    {
      code: "COMMENT_INVALID",
      method: "POST",
      name: "reply",
      out: "Replying…",
      path: `/api/v1/issues/${thread.issueKey}/comments`,
      press: async (_page, card) => {
        await card
          .getByRole("textbox", { exact: true, name: "Reply" })
          .fill("Please keep the cap.");
        await card.getByRole("button", { exact: true, name: "Reply" }).tap();
      },
      reason: "Dispatch refused this reply.",
      row: replyRowId(thread.askId),
      seed: thread,
    },
  ];
  const notesOf = (row: Locator) =>
    row.locator(":scope > :not([data-inbox-phone-row]):not([data-inbox-compact-row])");
  const readNote = async (row: Locator) => ({
    alerts: await row.getByRole("alert").allTextContents(),
    controls: await Promise.all(
      (await row.getByRole("button").or(row.getByRole("combobox")).all()).map((control) =>
        control.ariaSnapshot()
      )
    ),
    text: (await notesOf(row).allTextContents()).map((words) => words.replace(/\s+/g, " ").trim()),
  });
  const readPhoneBoxes = (row: Locator) =>
    row.evaluate((node) => {
      const block = node.querySelector("[data-inbox-phone-row]");
      if (block === null) throw new Error("the phone row has no two-line block");
      const box = block.getBoundingClientRect();
      const head = block.querySelector("[data-inbox-row-head]")?.getBoundingClientRect();
      const text = block.querySelector('[data-inbox-row-line="two"]')?.getBoundingClientRect();
      if (head === undefined || text === undefined) {
        throw new Error("the phone row has no head line or text line");
      }
      return {
        block: box.height,
        headTop: head.top - box.top,
        lineGap: text.top - head.bottom,
        textBottom: text.bottom - box.top,
        noteTops: [...node.children]
          .filter((child) => child !== block)
          .map((child) => child.getBoundingClientRect().top - box.bottom),
        row: node.getBoundingClientRect().height,
      };
    });
  const expectPhoneBlock = (
    boxes: Awaited<ReturnType<typeof readPhoneBoxes>>,
    named: string,
    withNote: boolean
  ) => {
    expect(boxes.block, `${named}: the two lines stay one 56 px block`).toBe(56);
    expect(boxes.headTop, `${named}: the head line stays inside the block`).toBeGreaterThanOrEqual(
      0
    );
    expect(boxes.lineGap, `${named}: the text line stands below the head`).toBeGreaterThanOrEqual(
      0
    );
    expect(boxes.textBottom, `${named}: the text line stays inside the block`).toBeLessThanOrEqual(
      56
    );
    if (withNote) {
      expect(boxes.noteTops.length, `${named}: a note stands under the block`).toBeGreaterThan(0);
      for (const top of boxes.noteTops) {
        expect(top, `${named}: each note starts below the 56 px block`).toBeGreaterThanOrEqual(0);
      }
      expect(boxes.row, `${named}: the note is outside the bounded two-line block`).toBeGreaterThan(
        56
      );
    } else {
      expect(boxes.row, `${named}: a row with no write out or refused is exactly 56 px`).toBe(56);
      expect(boxes.noteTops, `${named}: the clean row draws no write note`).toEqual([]);
    }
  };

  const phoneList = async (page: Page, row: Locator) => {
    await at(page, 390);
    await expect(row.locator("[data-inbox-phone-row]")).toBeAttached();
    const shown = await settledState("the phone's opened item or list after the width change", [
      ["opened", readingView(page)],
      ["list", page.getByTestId("inbox-list")],
    ]);
    if (shown === "opened") await backToList(page);
    await expect(row).toBeVisible();
  };

  for (const each of cases) {
    // Mobile mode is off so changing to 1440 px reads that CSS width, not a mobile layout
    // viewport. Touch stays on at both widths, including the phone's 390 px reading.
    const context = await browser.newContext({
      baseURL,
      hasTouch: true,
      isMobile: false,
      viewport: { height: 900, width: 390 },
    });
    const first = Promise.withResolvers<void>();
    const retry = Promise.withResolvers<void>();
    try {
      await signIn(context, "alice");
      const page = await context.newPage();
      const named = each.name;
      await page.goto("/?assignee=everyone&group=none");
      await expectInboxRead(page, `${named}: the Inbox read answers`);
      await expect(page.locator("[data-inbox-row]"), `${named}: the seed's three rows`).toHaveCount(
        3
      );
      expect(
        await page.evaluate(() => ({
          touch: matchMedia("(any-pointer: coarse)").matches && navigator.maxTouchPoints > 0,
          width: innerWidth,
        })),
        `${named}: the phone reading is 390 px with touch`
      ).toEqual({ touch: true, width: 390 });
      const clean = inboxRow(page, other.askId);
      await expect(clean, `${named}: the untouched question is in the list`).toBeVisible();
      expectPhoneBlock(await readPhoneBoxes(clean), `${named}, untouched`, false);
      await expect(
        clean.getByRole("button"),
        `${named}: the clean row holds no button`
      ).toHaveCount(0);
      const sent = watchWrites(page, each.method, each.path);
      let requests = 0;
      await page.route(`**${each.path}`, async (route) => {
        if (route.request().method() !== each.method) return route.fallback();
        requests += 1;
        await (requests === 1 ? first.promise : retry.promise);
        await route
          .fulfill({ json: { code: each.code, error: each.reason }, status: 422 })
          .catch(() => undefined);
      });
      await selectRow(page, each.row);
      const card = inboxCard(page, each.seed.askId);
      await expect(card, `${named}: the row opens its own card`).toBeVisible();
      await each.press(page, card);
      await expect.poll(() => sent.length, { message: `${named}: its request is held` }).toBe(1);
      // Decline's modal holds its Cancel while the request is out. Browser Back leaves the
      // opened item's history entry and unmounts the dialog, as Back from the reading strip
      // does for the other five writes.
      if (each.name === "decline") {
        await page.goBack();
        await expect(readingView(page)).toHaveCount(0);
      } else {
        await backToList(page);
      }
      await expect(
        card,
        `${named}: its card is gone before Dispatch refuses the write`
      ).toHaveCount(0);
      const row = inboxRow(page, each.row);
      const compare = async (state: "out" | "refused") => {
        await at(page, 1440);
        await selectRow(page, other.askId);
        await expect(row.locator("[data-inbox-compact-row]")).toBeVisible();
        if (state === "out") {
          await expect(row.getByText(each.out, { exact: true })).toBeVisible();
          await expect(row.getByRole("alert")).toHaveCount(0);
        } else {
          await expect(row.getByRole("alert")).toHaveCount(1);
        }
        const wide = await readNote(row);
        await phoneList(page, row);
        if (state === "refused") {
          await expect(
            row.getByRole("alert"),
            `${named}: the phone row draws Dispatch's refusal as its one alert`
          ).toHaveCount(1);
        }
        return { boxes: await readPhoneBoxes(row), phone: await readNote(row), wide };
      };
      // Read the out state now, but compare it after the refusal's alert assertion. The omission
      // control must reach and fail that alert assertion, not stop at an earlier missing out line.
      const out = await compare("out");
      const refused = answerTo(page, each.method, each.path);
      first.resolve();
      expect((await refused).status(), `${named}: Dispatch refuses the held request`).toBe(422);
      const failure = await compare("refused");
      expect(
        out.phone,
        `${named}: the phone out line and controls match the observed wide row`
      ).toEqual(out.wide);
      expect(
        failure.phone,
        `${named}: the phone refusal and control names match the wide row`
      ).toEqual(failure.wide);
      expectPhoneBlock(out.boxes, `${named}, out`, true);
      expectPhoneBlock(failure.boxes, `${named}, refused`, true);
      await expect(
        row.getByText(each.out, { exact: true }),
        `${named}: no out line replaces the refusal`
      ).toHaveCount(0);
      if (each.rowControl !== undefined) {
        const control =
          each.rowControl === "snooze"
            ? row.locator("[data-inbox-snooze]")
            : row
                .locator(`[data-ask-hand-on="${each.seed.askId}"]`)
                .getByRole("button", { name: "Hand this question to" });
        await expect(control, `${named}: the phone row keeps the wide row's control`).toBeVisible();
        const again = row.getByRole("button", { exact: true, name: "Retry" });
        await expect(again, `${named}: its control keeps Retry`).toBeVisible();
        const before = sent.length;
        await again.tap();
        await expect
          .poll(() => sent.length, { message: `${named}: the row's Retry sends its write again` })
          .toBe(before + 1);
        expect(sent.at(-1)?.input, `${named}: Retry sends the same input`).toEqual(sent[0]?.input);
        const refusedAgain = answerTo(page, each.method, each.path);
        retry.resolve();
        expect((await refusedAgain).status()).toBe(422);
        await expect(row.getByRole("alert")).toHaveCount(1);
      }
    } finally {
      first.resolve();
      retry.resolve();
      await context.close();
    }
  }

  // A real interrupted answer, rather than a fabricated storage entry: the tab keeps each
  // unanswered attempt, passes its own resume window, and reloads before its own Retry.
  const context = await browser.newContext({
    baseURL,
    hasTouch: true,
    isMobile: false,
    viewport: { height: 900, width: 390 },
  });
  const release = Promise.withResolvers<void>();
  try {
    await signIn(context, "alice");
    const page = await context.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const path = `/api/v1/asks/${question.askId}/answer`;
    const sent = watchWrites(page, "POST", path);
    const reason = "The kept answer's document would be too large to load.";
    let retrying = false;
    await page.route(`**${path}`, async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      if (!retrying) return route.abort("internetdisconnected");
      await release.promise;
      await route
        .fulfill({ json: { code: "CAP_EXCEEDED", error: reason }, status: 422 })
        .catch(() => undefined);
    });
    await page.clock.install();
    await page.goto("/?assignee=everyone&group=none");
    await expectInboxRead(page, "kept answer: the Inbox read answers");
    await selectRow(page, question.askId);
    const card = inboxCard(page, question.askId);
    await answerFirstOption(card);
    await expect
      .poll(() => sent.length, { message: "the original answer went out" })
      .toBeGreaterThan(0);
    await expect.poll(() => keptWrites(page), { message: "the tab keeps the answer" }).toBe(1);
    await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
    await expect
      .poll(async () => (await keptAges(page))[0]?.age, {
        message: "the answer is older than a reload resumes on its own",
      })
      .toBeGreaterThan(KEPT_SEND_RESUME_MS);
    await page.reload();
    await expect(card.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
    await expect(card.getByRole("alert"), "a reload's kept note is not an alert").toHaveCount(0);
    const before = sent.length;
    retrying = true;
    await card.getByRole("button", { exact: true, name: "Retry" }).tap();
    await expect
      .poll(() => sent.length, { message: "the reloaded card retries the kept answer" })
      .toBe(before + 1);
    expect(sent.at(-1)?.key, "the kept Retry uses the original Idempotency-Key").toEqual(
      sent[0]?.key
    );
    expect(sent[0]?.key, "the original answer has an Idempotency-Key").toEqual(expect.any(String));
    await backToList(page);
    await expect(card, "the kept Retry's card is gone before its refusal").toHaveCount(0);
    const row = inboxRow(page, question.askId);
    await at(page, 1440);
    await selectRow(page, other.askId);
    const widePending = await readNote(row);
    await phoneList(page, row);
    expect(
      await readNote(row),
      "the phone matches the wide row while the kept answer's own Retry is held"
    ).toEqual(widePending);
    await expect(
      row.getByText("Answering…", { exact: true }),
      "the kept answer's own Retry adds no out line to the phone row"
    ).toHaveCount(0);
    const refused = answerTo(page, "POST", path);
    release.resolve();
    expect((await refused).status(), "Dispatch refuses the kept answer's own Retry").toBe(422);
    await expect(
      row.getByRole("alert"),
      "kept answer: the phone row draws the own Retry's refusal as its one alert"
    ).toHaveText(reason);
    const phoneRefusal = await readNote(row);
    expectPhoneBlock(await readPhoneBoxes(row), "kept answer, refused own Retry", true);
    await expect(
      pendingWrites(page).getByRole("alert"),
      "Pending changes does not announce the same refusal again"
    ).toHaveCount(0);
    await at(page, 1440);
    await selectRow(page, other.askId);
    await expect(row.getByRole("alert")).toHaveCount(1);
    expect(
      phoneRefusal,
      "the phone's refused own Retry matches the observed wide row's text, alert and controls"
    ).toEqual(await readNote(row));
    await expect(
      row.getByText("Answering…", { exact: true }),
      "no out line replaces the kept Retry's refusal"
    ).toHaveCount(0);
  } finally {
    release.resolve();
    await context.close();
  }
});

// Row 59, the Review group's Request changes on an approved gated document
// (`verdict-content-issue-b.md`, `sidebar-1196-new-1440x900-whole-2.png`): at `10aa9ce0` the
// new page drew the two controls only for a document whose approval request waited on the
// reader, so a gated issue whose documents were all approved offered neither, and nothing in
// the group reached the Request changes dialog. `main`'s new page drew them for the issue's
// primary document wherever no request waited (`IssueMargin.tsx` on `main`,
// `actions={!approvalWaits}`), and today's page draws them; the design keeps the chip and its
// dialog in the Review group (the design's 11.2, Review; 9.4 row 2).
test("row 59: the Review group keeps Request changes on a gated issue whose spec is approved @phone", async ({
  page,
}) => {
  const { issueKey } = await seedGatedApprovals();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", `/issues/${issueKey}?issue_page=new`],
      ["today's page", `/issues/${issueKey}`],
    ] as const) {
      const named = `${where} at ${width} px`;
      await gotoIssuePage(page, address);
      const review = await landedReviewGroup(page, named);
      const spec = review.locator('[data-approval-step="spec"]').first();
      await expect(spec, `${named}: the Spec step`).toBeVisible();
      await expect(
        spec.getByRole("button", { name: /^Request changes\b/ }).first(),
        `${named}: Request changes stands beside the approved spec`
      ).toBeVisible();
      // The chip draws no Approve for a document approved at its latest version, as today's
      // page does not (`doc/ApprovalChip.tsx`; row 34).
      await expect(
        spec.getByRole("button", { name: /^Approve\b/ }),
        `${named}: an approved document offers no Approve`
      ).toHaveCount(0);
    }
  }
});

// Row 60, where the Repository comes from (`doc-boot-test-envs-390x844-whole-41.png`): today's
// sidebar drew the inherited repository as a grey placeholder inside its box and said nowhere
// that it came from the project, because `RepoControl.tsx` drew those words on the new page
// alone and kept them in a screen-reader span on today's. The design's 11.2, Code, gives the
// row "from KEY" and "from the project" wherever it is drawn.
test("row 60: the sidebar says where an inherited repository comes from, on both pages @phone", async ({
  page,
}) => {
  const { issueKey } = await seedInheritedRepository();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", `/issues/${issueKey}?issue_page=new`],
      ["today's page", `/issues/${issueKey}`],
    ] as const) {
      const named = `${where} at ${width} px`;
      await gotoIssuePage(page, address);
      const repository = page
        .locator('[data-issue-sidebar] [data-sidebar-row="Repository"]')
        .first();
      await expect(repository, `${named}: the sidebar's Repository row`).toBeVisible();
      await expect(
        repository.locator("[data-repo-inherited]").first(),
        `${named}: the row says where the repository comes from`
      ).toHaveText(CONTROL_LABELS.repository_inherited);
    }
  }
});

// Row 61, a settled record's agent (`doc-boot-test-envs-1440x900-whole-19.png`,
// `-390x844-whole-36.png`): the record read "Retracted by session:01a1dd49…" under a byline
// that read "An agent", and the avatar beside that byline drew "S", the first letter of the
// session's address. The design's 9.2 rows 4 and 12 name a session the one way everywhere, and
// give an avatar with no emoji and no initial the neutral agent glyph.
test("row 61: a settled record names an untitled session by the card's word, and its avatar is the agent glyph @phone", async ({
  page,
}) => {
  const seed = await seedDecisionBlock({ replies: 1 });
  await retractAsk(seed.askId);
  // Threads, where the record draws the retracted question as the card, with its state, the
  // line that says who retracted it and the byline above it (row 25 reads the same surface). A
  // block in the document's own text reads its own attributes, which a retraction of the ask
  // row never changes, so the record stands here.
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    const named = `Threads at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
    const record = page.locator("[data-thread-record]").first();
    await expect(record, `${named}: the question's record`).toBeVisible();
    await page.waitForLoadState("networkidle");
    const card = record
      .locator(`[data-ask-card="${seed.askId}"]`)
      .filter({ visible: true })
      .first();
    await expect(card, `${named}: the settled question's card`).toBeVisible();
    // The card's head says the state in its own words (`AskFrameHead`), and the record under
    // the question says who retracted it, which is the line this row reads.
    await expect(card, `${named}: the record names the session by the card's word`).toContainText(
      `Retracted by ${ASK_CARD_WORDS.unnamed_agent}`
    );
    expect(
      await card.evaluate((node) => (node as HTMLElement).innerText),
      `${named}: nothing in the card names a session by its address`
    ).not.toMatch(/session:[0-9a-z-]/i);
    const avatar = card.locator("[data-ask-avatar]").first();
    await expect(avatar, `${named}: the byline's avatar`).toBeVisible();
    await expect(
      avatar,
      `${named}: a session nothing names draws the neutral agent glyph`
    ).toHaveText("✦");
  }
});

// The triage's item 5 (VI 3 and 24): at 390 px "the key stands at a different x on each row and
// ages are not right-aligned" — the key at about x 368 on one row and 376 on the next, and
// "1h" and "2 hours ago" ending in different places (`inbox-list-390x844-whole-6.png`). The
// design's Part 2, 10.1 row 2 stands the row's marks on columns, and Part 5, 21.2 rule 6 holds
// ages right-aligned. `PhoneRows.tsx` is this part's own file, and `main`'s row gave the name
// the slack, so this part made `main`'s row worse. The seed (`seedPhoneRowColumns`) lists row
// 31's rows, whose texts each fill line two, and two rows more whose texts are a few words, so
// an age is read after a short text as well as after a long one; and those two rows stand on
// one issue, under two writers' names of different lengths, so one key is drawn on two rows.
test("row 62: at 390 px every phone Inbox row's key starts on one column and every age ends on one @phone", async ({
  page,
}) => {
  const rows = await seedPhoneRowColumns();
  await at(page, 390);
  await page.goto("/?assignee=everyone");
  await expect(page.locator("[data-inbox-row]").first(), "the Inbox's rows").toBeVisible();
  // The short rows draw their few words whole: the line has room after each of them.
  for (const { id, text } of rows.short) {
    await expect(
      inboxRow(page, id).filter({ visible: true }).first().locator("[data-inbox-row-text]"),
      `the row ${id}: its short text, whole`
    ).toHaveText(text);
  }
  await page.waitForLoadState("networkidle");
  await nextFrames(page);
  // The list has drawn, the network is quiet and two frames have passed, so one instant's
  // boxes are the layout this row reads rather than a frame the page is still placing. The key
  // stands on the row's line one (`[data-inbox-row-head]`) and the age at its line two's end
  // (spec R9).
  const read = await page.evaluate(() => {
    const aged: string[] = [];
    const ages: number[] = [];
    const keys: Record<string, number[]> = {};
    const rows: string[] = [];
    for (const head of document.querySelectorAll<HTMLElement>("[data-inbox-row-head]")) {
      const row = head.closest("[data-inbox-row]");
      const id = row?.getAttribute("data-inbox-row") ?? "";
      rows.push(id);
      const age = row?.querySelector("[data-inbox-row-age]") ?? null;
      if (age !== null) {
        ages.push(Math.round(age.getBoundingClientRect().right));
        aged.push(id);
      }
      const key = head.querySelector("[data-inbox-owner]");
      if (key === null) continue;
      const words = (key.textContent ?? "").trim();
      const seen = keys[words] ?? [];
      seen.push(Math.round(key.getBoundingClientRect().left));
      keys[words] = seen;
    }
    return { aged, ages, keys, rows };
  });
  // The ages read below include the short rows' and the long rows': an age after a text that
  // leaves room ends on the others' column only where the text takes that room.
  expect(
    rows.short.filter(({ id }) => read.aged.includes(id)).map(({ id }) => id),
    "the short rows' ages are read"
  ).toEqual(rows.short.map(({ id }) => id));
  expect(
    rows.rows.filter(({ id }) => read.aged.includes(id)).length,
    "the long rows' ages are read"
  ).toBeGreaterThan(0);
  expect(read.ages.length, `how many rows the list drew: ${read.ages.join(", ")}`).toBeGreaterThan(
    1
  );
  expect([...new Set(read.ages)], `the x each row's age ends at, ${read.ages.join(", ")}`).toEqual([
    read.ages[0],
  ]);
  // The seed's one key drawn on two rows, so the column reading below reads a key drawn twice.
  expect(
    read.keys[rows.repeatedKey] ?? [],
    `the rows that draw "${rows.repeatedKey}", the short rows' one issue`
  ).toHaveLength(2);
  // One key drawn on two rows starts on one column: what follows it keeps a column of its own,
  // so the name's length never moves it.
  for (const [words, starts] of Object.entries(read.keys)) {
    if (starts.length < 2) continue;
    expect([...new Set(starts)], `the x "${words}" starts at, ${starts.join(", ")}`).toHaveLength(
      1
    );
  }
  // The seed's rows the list drew, read at the instant above: each of its items is one the list
  // draws, so a list that drew one row or none fails here.
  const drawnSeedRows = rows.rows.filter(({ id }) => read.rows.includes(id));
  expect(drawnSeedRows.length, "the seed drew its rows").toBeGreaterThan(1);
});

// The triage's item 12 (CDM 1, CIA 1, CTA 2, VIA 9, VDM 3, VTB1 10, all BLOCKING): a byline cut
// inside the issue key its role's title ends in reads as another issue
// (`doc-block-ask-linux1622-390x844.png`, `margin-anchored-1196-1440x900.png`). The design's
// 9.2 row 4 ("The name is never cut") and Verification v104 row 25 hold it: the byline draws the
// name whole and never cuts it, and where the name wraps, it wraps only between whole words and
// never inside the issue key, which stands in a run of its own (`refs/SessionName.tsx`'s
// `splitKeyTail`). Row 25 reads the chips at 390 px; this reads the two surfaces the pictures
// name, the block's byline on a phone and the margin's card at 1440 px.
test("row 63: a byline draws an agent's name whole, wrapping only between its words and never inside its key @phone", async ({
  page,
}) => {
  const seed = await seedKeyNamedAsks();
  /** What the byline's name draws: the whole name, the key apart from the role's words, and the
   *  name held whole, wrapped only between its words (`expectBylineNameWhole`). */
  const readName = async (card: Locator, named: string) => {
    const name = card.locator("[data-ask-byline] [data-agent-name]").first();
    await expect(name, `${named}: the byline's name`).toBeVisible();
    // The name has drawn and the card above it is still, so one instant's boxes are the layout
    // this row reads: nothing under the name is waiting on a read of its own.
    const read = await name.evaluate((node) => {
      const key = node.querySelector("[data-name-key]");
      const box = (part: Element | null) =>
        part === null ? null : { clientWidth: part.clientWidth, scrollWidth: part.scrollWidth };
      return {
        key: key === null ? null : (key.textContent ?? ""),
        keyBox: box(key),
        whole: node.textContent ?? "",
      };
    });
    expect(read.whole, `${named}: the whole name is the byline's own text`).toContain(
      KEY_ENDED_TITLE
    );
    expect(read.key, `${named}: the key stands apart from the words that give way`).toBe(
      " · HAC-1196"
    );
    expect(
      read.keyBox === null ? 0 : read.keyBox.scrollWidth - read.keyBox.clientWidth,
      `${named}: the key is drawn whole, never cut`
    ).toBeLessThanOrEqual(1);
    await expectBylineNameWhole(card, named, KEY_ENDED_TITLE);
  };

  // The margin's card on the Spec view at 1440 px, where the picture showed a cut issue key.
  await at(page, 1440);
  await gotoIssuePage(page, `/issues/${seed.issueKey}/spec`);
  await page.waitForLoadState("networkidle");
  await readName(
    page.locator(`[data-margin-item="${seed.anchoredAskId}"]`).first(),
    "the margin's card at 1440 px"
  );

  // The block ask's byline in a document at 390 px, where the picture read "INFRA-…".
  await at(page, 390);
  await page.goto(`/issues/${seed.issueKey}/artifacts/${seed.documentSlug}`);
  await expect(
    page.locator(`[data-dispatch-ask-block="${seed.blockId}"]`).first(),
    "the document's ask block"
  ).toBeVisible();
  await page.waitForLoadState("networkidle");
  await readName(
    page.locator(`[data-dispatch-ask-block="${seed.blockId}"]`).first(),
    "the block's byline at 390 px"
  );
});

// The triage's item 6 (CIB 1, CTB2 1, both BLOCKING): once the header scrolls away the band
// kept the whole tree row and then the whole title, "68 px tall at 1440 and 96 px tall at
// 1024, where the title wraps onto two lines", so "a 1,000-character title would fill the
// screen, which the change exists to prevent" (`sidebar-1196-new-1440x900-whole-2.png`,
// `threads-1196-1024x768-whole-2.png`). The design's 11.1, the paragraph under the table: a
// slim band keeps the key and the title on one line, cut. `main` clamped the title to two
// lines; this part took the clamp off without building the band, so the band is this part's to
// build. The whole title stays in the heading's own text, which a reader reaches by scrolling
// back up and a screen reader reads where it stands: no element of this page carries a tooltip
// (root R6, row 33).
test("row 64: once the header scrolls away the band is one line of the key and the cut title", async ({
  page,
}) => {
  const seed = await seedLongIssueTitle();
  // The widths the band stands at: 760 px and below the whole header scrolls away instead.
  for (const width of [1440, 1024]) {
    const named = `the new page at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/conversation?issue_page=new`);
    await expect(
      page.getByRole("heading", { level: 1 }).first(),
      `${named}: the page's title`
    ).toBeVisible();
    await page.waitForLoadState("networkidle");
    const band = page.locator("[data-identity-block]").first();
    await expect(band, `${named}: the header's own block`).toBeVisible();

    // At the page's top the header is whole: the tree names the project and the title wraps.
    const whole = await boxOf(band, `${named}: the header at the page's top`);
    expect(
      Math.round(whole.height),
      `${named}: the header at the top is taller than one line, ${Math.round(whole.height)} px`
    ).toBeGreaterThan(44);

    // Scrolled past 40 px the band stays, and it is one line.
    await page.mouse.wheel(0, 400);
    await expect(
      page.locator('[data-issue-header][data-condensed="true"]').first(),
      `${named}: the header says it has condensed`
    ).toBeAttached();
    await nextFrames(page);
    const slim = await boxOf(band, `${named}: the band that stays`);
    expect(
      Math.round(slim.height),
      `${named}: the band stands on one line, ${Math.round(slim.height)} px tall`
    ).toBeLessThanOrEqual(44);

    const read = await band.evaluate((node) => {
      const heading = node.querySelector("h1");
      return {
        crumbs: node.querySelectorAll("[data-breadcrumb-title]").length,
        cut: heading === null ? false : heading.scrollWidth > heading.clientWidth + 1,
        key: (node.textContent ?? "").includes("HAC-"),
        title: heading?.textContent ?? "",
      };
    });
    expect(read.key, `${named}: the band names the issue's key`).toBe(true);
    expect(read.title, `${named}: the band's heading carries the whole title`).toContain(
      seed.title
    );
    expect(read.cut, `${named}: the title is cut, never drawn whole in the band`).toBe(true);
    expect(read.crumbs, `${named}: the band draws no ancestor's title`).toBe(0);
  }
});

// The triage's item 4 (VIA 24) asked for one row: "Today's tab bar wraps onto 2 rows (1440 px)
// and 3 rows (390 px), detaching active underline" (`issue-481-today-1440x900.png`,
// `sidebar-1196-today-1440x900-whole-2.png`). One row held eleven tabs only by scrolling inside
// itself, and beside the sidebar and the review margin the bar is 374 to 688 px wide for 941 px
// of tabs, so it scrolled at every width: `packages/dispatch/web/src/AGENTS.md`'s rule 4 lets
// nothing but a code block, a picture, a data table or the board scroll sideways, and a look fix
// does not override it. The bar wraps where one row
// cannot hold its tabs, as `main`'s does, and the row holds `main`'s rule in place of one row:
// every tab lies inside the tab list and the window, and neither the bar nor the page scrolls
// sideways, with the review margin open and closed. The bar still takes the page's whole width
// above the body (`IssuePage.tsx`), so it wraps no sooner than `main`'s did.
test("row 65: today's issue tab bar holds every tab inside itself and the window, with nothing scrolling sideways, with the review margin open and closed", async ({
  page,
}) => {
  const seed = await seedMarginCards();
  for (const width of [360, 1024, 1440]) {
    const named = `today's issue page at ${width} px`;
    await at(page, width);
    await gotoIssuePage(page, `/issues/${seed.issueKey}/spec`);
    await page.waitForLoadState("networkidle");
    await nextFrames(page);
    const rail = page.getByTestId("margin-rail");
    // The margin opens as the reader left it, a stored choice the page reads before its first
    // drawing, and the network and two frames have settled above, so one read names it.
    const railed = (await rail.count()) > 0;
    await expectTabsInside(
      page,
      `${named}, the review margin ${railed ? "collapsed to its rail" : "as the page opens"}`
    );
    if (width >= 1280) {
      // From 1280 px the margin is a column beside the body, and Shift+M collapses it to its
      // rail or opens it again, which gives the bar the other of its two widths.
      await page.locator("body").focus();
      await page.keyboard.press("Shift+M");
      await expect(rail, `${named}: Shift+M did not move the margin`).toHaveCount(railed ? 0 : 1);
      await nextFrames(page);
      await expectTabsInside(
        page,
        `${named}, the review margin ${railed ? "open" : "collapsed to its rail"}`
      );
    } else {
      // Below 1280 px the margin is a sheet at the foot of the screen, opened by its own control.
      const sheet = page.getByTestId("margin-sheet");
      await sheet
        .getByRole("button", { name: /^Open review panel/ })
        .first()
        .click();
      await expect(
        sheet.getByRole("button", { name: /^Close review panel/ }).first(),
        `${named}: the review panel did not open`
      ).toBeVisible();
      await nextFrames(page);
      await expectTabsInside(page, `${named}, the review panel open`);
    }
  }
});

/** Today's issue tab bar under `main`'s rule (row 65): every tab inside the tab list and the
 *  window, and neither the bar nor the page scrolling sideways. */
async function expectTabsInside(page: Page, named: string): Promise<void> {
  const read = await page.evaluate(() => {
    const bar = document.querySelector<HTMLElement>('[role="tablist"][aria-label="Issue detail"]');
    if (bar === null) return null;
    const box = bar.getBoundingClientRect();
    const viewport = document.documentElement.clientWidth;
    const tabs = [...bar.querySelectorAll<HTMLElement>('[role="tab"]')];
    return {
      barScrolls: bar.scrollWidth > bar.clientWidth + 0.5,
      outside: tabs
        .filter((tab) => {
          const edge = tab.getBoundingClientRect();
          return (
            edge.left < Math.max(box.left, 0) - 0.5 ||
            edge.right > Math.min(box.right, viewport) + 0.5
          );
        })
        .map((tab) => tab.textContent ?? ""),
      pageScrolls: document.documentElement.scrollWidth > viewport,
      tabs: tabs.length,
    };
  });
  expect(read, `${named}: the page draws no tab bar`).not.toBeNull();
  expect(read?.tabs, `${named}: how many tabs the bar drew`).toBeGreaterThan(4);
  expect(read?.outside, `${named}: tabs outside the tab list or the window`).toEqual([]);
  expect(read?.barScrolls, `${named}: the tab bar scrolls sideways`).toBe(false);
  expect(read?.pageScrolls, `${named}: the page scrolls sideways`).toBe(false);
}

// The triage's item 14 (CDM 3, VDM 5, BLOCKING): "the margin card runs past the window's right
// edge, which cuts the question and pushes its '⋯' menu and its Answer button off the screen"
// (`margin-anchored-1196-390x844.png`: the card's border and "…anchored to a quote o" cut at
// the right edge). The design's Part 5, 21.2 rule 10 (nothing is cut without its whole text
// reachable, and no page scrolls sideways) and Part 2, 9.2 rows 5 and 10c. The sheet itself is
// its own sideways scroller (`margin/MarginSheet.tsx`: `overflow-y-auto` makes `overflow-x`
// auto), so the page does not scroll and the overflow shows only as a cut.
test("row 66: at 390 px the margin's card and its controls stand inside the window @phone", async ({
  page,
}) => {
  const seed = await seedMarginCards();
  await at(page, 390);
  await gotoIssuePage(page, `/issues/${seed.issueKey}/spec`);
  await page.waitForLoadState("networkidle");
  // The phone's margin is a sheet at the foot of the screen, opened by its own control.
  const sheet = page.getByTestId("margin-sheet");
  const opener = sheet.getByRole("button", { name: /^Open review panel/ });
  // The opener comes with the margin itself, which loads after the page (`MarginColumn.tsx`'s
  // lazy `Margin`), and the margin's stand-in draws none at a phone's width; the card stays in
  // the page but hidden while the sheet is shut (`margin/MarginSheet.tsx`). So the row waits for
  // the opener, presses it, and reads the card once the sheet says it is open.
  await expect(opener.first(), "the sheet's opener").toBeVisible();
  await opener.first().click();
  await expect(sheet, "the sheet, opened by its opener").toHaveAttribute("data-expanded", "true");
  const card = page.locator(`[data-margin-item="${seed.askId}"]`).first();
  await expect(card, "the margin's card").toBeVisible();
  // The settled card stands under it, as the picture's margin holds two.
  await expect(
    page.locator(`[data-margin-item="${seed.decidedAskId}"]`).first(),
    "the margin's settled card"
  ).toBeAttached();
  // The card's Answer, which the picture's card pushed off the screen, stands once an option is
  // picked: until then the card's split action asks back (`expectNoAnswerBeforePick`). So the
  // first option is picked, which sends nothing (`pickFirstOption`), before the card is read,
  // and every read below reads the card with Answer drawn beside Ask back.
  await pickFirstOption(page, card, seed.askId, "the margin's card");
  await page.waitForLoadState("networkidle");
  await nextFrames(page);

  const read = await card.evaluate((node) => {
    const window = document.documentElement.clientWidth;
    // A part as a reader finds it: its tag, its first classes, its own data marks and its
    // first words, so a failure says which part of the card runs past the window.
    const named = (part: Element) => {
      const marks = [...part.attributes]
        .filter(({ name }) => name.startsWith("data-"))
        .slice(0, 2)
        .map(({ name, value }) =>
          value === "" ? `[${name}]` : `[${name}="${value.slice(0, 16)}"]`
        )
        .join("");
      const words = (part.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
      return `${part.tagName.toLowerCase()}.${(part.className || "").toString().slice(0, 40)}${marks}${words === "" ? "" : ` "${words}"`}`;
    };
    const past: string[] = [];
    // The sheet the card stands in and how much more it holds across than it shows: a sheet
    // that scrolls sideways is the fault, whether or not the card's own box runs past the
    // window (the triage's item 14).
    const sheet = node.closest('[data-testid="margin-sheet"]');
    const widest: string[] = [];
    if (sheet !== null && sheet.scrollWidth - sheet.clientWidth > 1) {
      for (const part of sheet.querySelectorAll("*")) {
        const over = Math.round(part.getBoundingClientRect().right) - window;
        if (over > 1) widest.push(`${named(part)} ends ${over} px past the window`);
      }
    }
    // What a box holds past the window is drawn there only where nothing between it and the
    // card cuts it: a line the card clips with its own ellipsis (`truncate`) keeps a box as
    // wide as its whole text and draws none of it past the cut (the design's Part 5, 21.2
    // rule 4), as the turn line's Asked-of chip does with an agent's name.
    const clipped = (part: Element): boolean => {
      for (let box = part.parentElement; box !== null; box = box.parentElement) {
        const style = getComputedStyle(box);
        if (
          style.overflowX !== "visible" &&
          Math.round(box.getBoundingClientRect().right) <= window + 1
        ) {
          return true;
        }
        if (box === node) break;
      }
      return false;
    };
    for (const part of [node, ...node.querySelectorAll("*")]) {
      const box = part.getBoundingClientRect();
      if (box.width > 0 && Math.round(box.right) > window + 1 && !clipped(part)) {
        past.push(`${named(part)} ends at ${Math.round(box.right)}`);
      }
    }
    return {
      cardRight: Math.round(node.getBoundingClientRect().right),
      past: past.slice(0, 6),
      sheetOver: sheet === null ? -1 : sheet.scrollWidth - sheet.clientWidth,
      widest: widest.slice(0, 8),
      window,
    };
  });
  expect(
    read.cardRight,
    `the card ends at ${read.cardRight} px against the window's ${read.window} px`
  ).toBeLessThanOrEqual(read.window);
  expect(
    read.past,
    `what the card draws past the window's edge, with ${JSON.stringify(read.widest)} in a sheet holding ${read.sheetOver} px more across than it shows`
  ).toEqual([]);
  // The sheet holds no more across than it shows: a reader never scrolls a page sideways
  // (21.2 rule 10).
  expect(
    read.sheetOver,
    `the sheet holds ${read.sheetOver} px more across than it shows, with ${JSON.stringify(read.widest)} past the window`
  ).toBeLessThanOrEqual(1);

  // The acts the overflow pushed out of reach stand inside the window.
  for (const [what, control] of [
    ["the card's ⋯", card.getByRole("button", { name: /^More\b/ })],
    ["Ask back", card.getByRole("button", { exact: true, name: ASK_FORM_WORDS.ask_back })],
    ["Answer", card.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer })],
  ] as const) {
    const act = control.first();
    await expect(act, `${what} stands in the card`).toBeVisible();
    const box = await boxOf(act, what);
    expect(
      Math.round(box.x + box.width),
      `${what} ends at ${Math.round(box.x + box.width)} px against the window's ${read.window} px`
    ).toBeLessThanOrEqual(read.window);
  }
});

// The triage's item 13, the half row 61 does not reach: the record's line and the reference's
// title. A block in a document reads its own attributes, so a retraction of the ask row shows
// there only on a closed issue's current document (`doc/ProofDocument.tsx`'s
// `rowResolution={isClosed}`), which is the surface the pictures read the retractor and
// the referenced comment's author as a raw session address on
// (`doc-boot-test-envs-1440x900-whole-19.png`, `-390x844-whole-36.png`). The design's 9.2
// rows 4 and 12: a session with no title is never named by its id, and the same rule names it
// everywhere.
test("row 67: a closed issue's settled block names its session by the card's word, in its record and in its reference @phone", async ({
  page,
}) => {
  const seed = await seedSettledBlockOfClosedIssue();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    const named = `the closed issue's document at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/artifacts/${seed.documentSlug}`);
    const block = page.locator(`[data-dispatch-ask-block="${seed.blockId}"]`).first();
    await expect(block, `${named}: the settled block`).toBeVisible();
    await page.waitForLoadState("networkidle");
    await nextFrames(page);
    await expect(block, `${named}: the record names the session by the card's word`).toContainText(
      `Retracted by ${ASK_CARD_WORDS.unnamed_agent}`
    );
    // The reason's reference names the comment by its author, who is that same session.
    await expect(
      block,
      `${named}: the reference's title names the comment's author by the same word`
    ).toContainText(`comment by ${ASK_CARD_WORDS.unnamed_agent}`);
    expect(
      await block.evaluate((node) => (node as HTMLElement).innerText),
      `${named}: nothing in the block names a session by its address`
    ).not.toMatch(/session:[0-9a-z-]/i);
  }
});

// The triage's item 1 (VIA 1, VI 11, CI 11, VDM 3 and 4; BLOCKING, and a loss against `main`):
// "Inline issue/file links on today's Spec page collide with text, leave 45-250 px phantom
// gaps, and clip at edges", with references cut inside their keys.
// The title was laid over the stored
// address out of the flow and held to that address's width, so a title longer than the address
// was cut inside its key, a shorter one left the rest of the address blank, and a box measured
// before the line rewrapped stood over the words after it. The design's 21.2 rules 4, 5 and 10
// and 22.4 fault 3 ("A key … never break[s]"). The title stands in the document's own flow now
// (`proof-editor`'s `lib.css` and `reference-decorations.ts`), so the row reads it where a
// reader sees it, on both surfaces a document is read on.
test("row 68: a document's reference stands in its own box and covers no other word @phone", async ({
  page,
}) => {
  const seed = await seedReferenceInProse();
  const surfaces = [
    {
      address: `/issues/${seed.issueKey}/spec`,
      name: "today's Spec view",
      root: () => documentEditor(page),
    },
    {
      address: `/?item=${seed.askId}&assignee=everyone`,
      name: "the approval's document in the Inbox",
      root: () => inboxPane(page).locator("[data-approval-panel]").first(),
    },
  ] as const;
  // The widths of this run: the project's own name decides them, never the page. 1024 px draws
  // the same document in the same editor as 1440 px, so the two ends of the scale are read.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const surface of surfaces) {
      const named = `${surface.name} at ${width} px`;
      await page.goto(surface.address);
      const root = surface.root();
      await expect(root, `${named}: the document's words`).toContainText(WORDS_AFTER_REFERENCE, {
        timeout: INBOX_READ_WAIT,
      });
      // Both references are drawn as their targets' titles: the issue's, whose title is far
      // longer than the address stored for it, and the project document's, whose title is far
      // shorter than its own.
      for (const words of [seed.target.key, seed.document.name]) {
        await expect(
          root.locator(".dispatch-reference").filter({ hasText: words }).first(),
          `${named}: the reference drawn as ${words}`
        ).toBeVisible({ timeout: INBOX_READ_WAIT });
      }
      await page.waitForLoadState("networkidle");
      await nextFrames(page);
      const read = await root.evaluate((node) => {
        const round = (value: number) => Math.round(value * 10) / 10;
        const boxesOf = (target: Node) => {
          const range = document.createRange();
          range.selectNodeContents(target);
          return [...range.getClientRects()].filter((rect) => rect.width > 0 && rect.height > 0);
        };
        const column = node.getBoundingClientRect();
        const cut: string[] = [];
        const gaps: string[] = [];
        const outside: string[] = [];
        const over: string[] = [];
        const drawn: string[] = [];
        for (const title of node.querySelectorAll<HTMLElement>(".dispatch-reference")) {
          const own = [...title.getClientRects()].filter((rect) => rect.width > 0);
          if (own.length === 0) continue;
          const words = (title.textContent ?? "").trim();
          drawn.push(words);
          // A box that holds more across than it shows cuts its own words, which is how
          // a key was cut inside itself. An inline box cuts nothing and reports both as 0.
          const held = title.scrollWidth - title.clientWidth;
          if (held > 1) cut.push(`${words} holds ${round(held)} px its box does not show`);
          // The stored address, which the document keeps and draws nowhere.
          const beside = title.nextElementSibling;
          const stored =
            title.closest(".dispatch-reference-text") ??
            (beside?.classList.contains("dispatch-reference-text") === true ? beside : null);
          const block = (stored ?? title).parentElement;
          // Every word of the block the title is drawn in that is neither the title's own nor
          // the stored address: no box of the title stands over any of them.
          if (block !== null) {
            const walk = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
            for (let text = walk.nextNode(); text !== null; text = walk.nextNode()) {
              const parent = text.parentElement;
              if (parent === null) continue;
              if (parent.closest(".dispatch-reference") === title) continue;
              if (parent.closest(".dispatch-reference-text") !== null) continue;
              for (const other of boxesOf(text)) {
                for (const mine of own) {
                  const across =
                    Math.min(mine.right, other.right) - Math.max(mine.left, other.left);
                  const down = Math.min(mine.bottom, other.bottom) - Math.max(mine.top, other.top);
                  if (across > 1 && down > 1) {
                    over.push(
                      `${words} is drawn over ${JSON.stringify((text.textContent ?? "").slice(0, 24))}`
                    );
                  }
                }
              }
            }
          }
          // The words after the reference begin where the title's own line ends: the space
          // between them is drawn with those words, so a title in the flow leaves no room of
          // its own, and a title laid over its address left the rest of that address blank.
          const next = (stored ?? title).nextSibling;
          const starts = next === null ? undefined : boxesOf(next)[0];
          const line =
            starts === undefined
              ? undefined
              : own.find((rect) => Math.abs(rect.top - starts.top) <= 2);
          if (starts !== undefined && line !== undefined && starts.left - line.right > 8) {
            gaps.push(`${words} leaves ${round(starts.left - line.right)} px before the words`);
          }
          for (const mine of own) {
            if (mine.right > column.right + 1 || mine.left < column.left - 1) {
              outside.push(`${words} is drawn from ${round(mine.left)} to ${round(mine.right)}`);
            }
          }
        }
        return {
          column: { left: round(column.left), right: round(column.right) },
          cut,
          drawn,
          gaps,
          outside,
          over,
        };
      });
      expect(
        read.drawn.length,
        `${named}: the references the document draws as titles, ${JSON.stringify(read.drawn)}`
      ).toBeGreaterThanOrEqual(2);
      expect(read.cut, `${named}: each title's own box draws the whole of its words`).toEqual([]);
      expect(read.over, `${named}: no title is drawn over another word`).toEqual([]);
      expect(
        read.gaps,
        `${named}: the words after each reference begin where its title ends`
      ).toEqual([]);
      expect(
        read.outside,
        `${named}: each title stands inside the document's column, ${JSON.stringify(read.column)}`
      ).toEqual([]);
    }
  }
});

// The triage's item 3 (CDM 5, CI 1, VDM 6, VI 8; BLOCKING, and a loss against `main`): "the
// issue stands only in the strip, squeezed into a column about 55 px wide … Neither the key
// nor the title can be read", and "the card's head takes two rows … the body starts about
// 146 px down, against the 92 px bound" (`menu-reading-view-more-390x844-menu.png`: "Ph…" /
// "IN…" / "◐" in a column beside the "Map-ci-scripts-docs v1" pill; head row 1 "Approval
// request High P1", row 2 the clock and "⋯" alone). c-fixes rows 1, 15 and 16, and
// `root-differences.md`'s "root R42": no third line stands above the card's body.
//
// The strip's own room is the reading: the issue's key is drawn whole, on one line, with the
// marks beside it giving way first; and the card's head keeps the one line that rows 1 and 15
// hold it to. Read on the item the pictures read - a project key as wide as theirs, a long
// title, a P1 priority and a document whose name fills the strip's pill.
test("row 69: at 390 px the reading view's strip draws the issue's key whole and the card's head keeps one line @phone", async ({
  page,
}) => {
  const seed = await seedWideStripApproval();
  await at(page, 390);
  const card = page.locator("[data-ask-body]").first();
  await openInboxAt(page, seed.askId, card);
  await expect(card, "the card").toBeVisible({ timeout: INBOX_READ_WAIT });
  // The accepted card at `d49eae81` draws the approval column with no head
  // (`ReadingPane.tsx`, `head={null}`). The strip carries no approval mark, so the row waits
  // for the open item's issue there.
  await expect(
    page.locator("[data-inbox-reading-bar] [data-issue-unit]").first(),
    "the open item's issue in the strip"
  ).toBeVisible({ timeout: INBOX_READ_WAIT });
  await page.waitForLoadState("networkidle");
  await nextFrames(page);
  const read = await page.evaluate(() => {
    const round = (value: number) => Math.round(value * 10) / 10;
    const boxOf = (element: Element) => {
      const box = element.getBoundingClientRect();
      return `${Math.round(box.x)}..${Math.round(box.right)} by ${Math.round(box.height)}`;
    };
    const strip = document.querySelector("[data-inbox-reading-bar]");
    const head = document.querySelector("[data-ask-card-head]");
    const unit = document.querySelector<HTMLElement>("[data-issue-unit]");
    // Every run of words the unit draws: the status's own, the key's and the title's. The key
    // stands whole among them, or not at all.
    const runs = [...(unit?.querySelectorAll("span") ?? [])].map((part) =>
      (part.textContent ?? "").trim()
    );
    // The boxes of the parts the unit draws - its status, its key and its title - in its order.
    const parts = [...(unit?.children ?? [])]
      .map((part) => part.getBoundingClientRect())
      .filter((box) => box.width > 0);
    return {
      head:
        head === null
          ? null
          : {
              box: boxOf(head),
              rows: [
                ...new Set(
                  [...head.children]
                    .filter((part) => part.getBoundingClientRect().width > 0)
                    .map((part) => Math.round(part.getBoundingClientRect().top))
                ),
              ],
              what: [...head.children].map(
                (part) => `${(part.textContent ?? "").trim().slice(0, 20) || "·"} ${boxOf(part)}`
              ),
            },
      strip:
        strip === null
          ? null
          : {
              box: boxOf(strip),
              what: [...strip.children].map(
                (part) => `${(part.textContent ?? "").trim().slice(0, 20) || "·"} ${boxOf(part)}`
              ),
            },
      unit:
        unit === null
          ? null
          : {
              box: boxOf(unit),
              // The runs of words the unit draws, the key's among them.
              runs,
              // One line: the unit is a wrapping line (`strip-text.tsx`'s `stripTextLine`), and
              // a part it cannot hold moves onto a line of its own above the one it draws. Two
              // parts share a line where their boxes overlap down the page, as the status's 16 px
              // mark beside 20 px words does; a part that overlaps none before it starts a line.
              // The link's own client rects are one flex box's one rect, whatever its parts do.
              lines: parts.filter(
                (box, index) =>
                  !parts
                    .slice(0, index)
                    .some((other) => box.top < other.bottom - 1 && other.top < box.bottom - 1)
              ).length,
              what: [...unit.children].map(
                (part) =>
                  `${(part.textContent ?? "").trim().slice(0, 20) || "·"} ${boxOf(part)} from ${Math.round(part.getBoundingClientRect().top)}`
              ),
              width: round(unit.getBoundingClientRect().width),
            },
      window: document.documentElement.clientWidth,
    };
  });
  // The key as the strip draws it: its own box against the issue's, as row 16 reads it
  // (`titleOf`). Its words stand in the unit's runs whether the strip draws them or clips them.
  const { key } = await titleOf(page.locator("[data-inbox-reading-title]").first());
  const drawn = `the strip drew ${JSON.stringify(read.strip)}, the issue ${JSON.stringify(read.unit?.what)} and the head ${JSON.stringify(read.head)}`;
  expect(read.unit, `the strip draws the open item's issue; ${drawn}`).not.toBeNull();
  expect(read.unit?.runs, `the strip draws the issue's key whole; ${drawn}`).toContain(
    seed.issueKey
  );
  expect(key?.text, `the strip draws the issue's key whole; ${drawn}`).toBe(seed.issueKey);
  expect(key?.cut, `the strip draws the issue's key whole; ${drawn}`).toBe(false);
  expect(read.unit?.lines, `the issue stands on one line of the strip; ${drawn}`).toBe(1);
  expect(read.head?.rows.length, `the card's head stands on one row; ${drawn}`).toBe(1);
});

// Row 70: a child with gates of its own. Root spec v200 R31 draws gated steps only
// "on a root issue of a project that gates steps", and one chip "on every other issue".
// Root Verification v136 says "every child carries the one chip".
// The child's Review group therefore draws its spec's chip and no step for its own gates.
// Its root, in the same gated project, reads the steps (`issue/gated-steps.ts`).
test("row 70: the Review group of an issue that is not its project's root draws the one chip and no gated step, whatever gates it carries", async ({
  page,
}) => {
  const { issueKey, parentKey } = await seedGatedChild();
  await at(page, 1440);
  await gotoIssuePage(page, `/issues/${parentKey}?issue_page=new`);
  const root = await landedReviewGroup(page, "the new page at 1440 px on the root");
  expect(
    await root
      .locator("[data-approval-step]")
      .evaluateAll((steps) => steps.map((step) => step.getAttribute("data-approval-step"))),
    "the new page at 1440 px on the root: the gated steps of the root above the child"
  ).toEqual(["spec", "criteria"]);
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", `/issues/${issueKey}?issue_page=new`],
      ["today's page", `/issues/${issueKey}`],
    ] as const) {
      const named = `${where} at ${width} px on the child`;
      await gotoIssuePage(page, address);
      const review = await landedReviewGroup(page, named);
      expect(
        await review
          .locator("[data-approval-step]")
          .evaluateAll((steps) => steps.map((step) => step.getAttribute("data-approval-step"))),
        `${named}: the gated steps the group names`
      ).toEqual([]);
      await expect(
        review.locator("[data-approval-step-waits]"),
        `${named}: a step that says the tree waits on it`
      ).toHaveCount(0);
      // The one chip, for the child's spec, whose approval request waits.
      const chip = review.locator('button[aria-haspopup="dialog"]');
      await expect(chip, `${named}: the one chip`).toHaveCount(1);
      await expect(chip, `${named}: the chip says the spec's state`).toHaveText(
        "Awaiting approval"
      );
    }
  }
});

// The triage's item 15 (CTA 1, BLOCKING; CTA 4): "An open card on today's Conversation has no
// Snooze in its head", and no priority beside it either
// (`conversation-1196-today-1440x900.png`: "? Question Low ⋯" with nothing between them). The
// design's Part 2, 9.2 rows 1 and 2, and 9.1, which leaves out only the issue's own line on
// the issue's page.
test("row 71: an open card on today's Conversation draws Snooze and the issue's priority in its head @phone", async ({
  page,
}) => {
  const open = await seedOpenAsk({ replies: 1 });
  await patchIssue(open.issueKey, { priority: 1 });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    const named = `today's Conversation at ${width} px`;
    await at(page, width);
    await page.goto(`/issues/${open.issueKey}/conversation`);
    const card = page.locator(`[data-ask-card="${open.askId}"]`).first();
    await expect(card, `${named}: the question's card`).toBeVisible({ timeout: INBOX_READ_WAIT });
    const head = card.locator("[data-ask-card-head]").first();
    await expect(head, `${named}: the card's head`).toBeVisible();
    await expect(head.locator("[data-inbox-snooze]"), `${named}: Snooze`).toHaveCount(1);
    await expect(head.locator("[data-ask-priority]"), `${named}: the issue's priority`).toHaveCount(
      1
    );
    // The issue stands in the page's own header, so the card's head draws no issue line of
    // its own (the design's 9.1).
    await expect(
      head.locator("[data-issue-unit]"),
      `${named}: the head draws no issue line on the issue's own page`
    ).toHaveCount(0);
  }
});

// The triage's item 16 (CTA 3, BLOCKING): "A settled decision block ask ('◆ Decision') draws
// no 'Open in document'" (`ask-withdrawn-6251-1440x900.png`: the record and its reason, with
// no link to the document the question was written in). The design's Part 2, 9.2 row 6: what
// the question is about stands under it, "'Open in document' for a block ask", settled as
// well as open.
test("row 72: a settled block ask draws Open in document @phone", async ({ page }) => {
  const seed = await seedSettledBlockOfClosedIssue();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    const named = `the settled block ask at ${width} px`;
    await at(page, width);
    // The question's own Threads record, away from the document the block stands in, which is
    // where the link is of use: inside the block the reader is already at it, so the block's
    // own card draws none.
    await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
    const card = page.locator(`[data-ask-card="${seed.askId}"]`).first();
    await expect(card, `${named}: the settled question's card`).toBeVisible({
      timeout: INBOX_READ_WAIT,
    });
    const link = card.getByRole("link", { name: ASK_LINK_WORDS.open_in_document }).first();
    await expect(link, `${named}: Open in document`).toBeVisible();
    await expect(link, `${named}: where Open in document goes`).toHaveAttribute(
      "href",
      new RegExp(`/issues/${seed.issueKey}/artifacts/${seed.documentSlug}`)
    );
  }
});

// The triage's item 23 (VIA 8 and VTA HINT, BLOCKING): at 390 px "Ctrl/⌘+Enter sends" was drawn
// across the answer box's placeholder - "ask a question back" crossing the hint's words
// (`conversation-1196-today-390x844-whole-2.png`). The design's Part 2, 9.2 row 10b keeps the
// hint inside the box's own frame and 21.2 rule 10 keeps nothing over another's words: from
// 768 px up the placeholder takes one line of the two-row box and the hint stands in the corner
// it leaves; at 390 px the placeholder takes both rows, so the hint stands under the box.
test("row 73: the answer box's hint never stands over its placeholder @phone", async ({ page }) => {
  const seed = await seedOpenAsk({ replies: 0 });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of widths()) {
    const named = `the open question at ${width} px`;
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const card = inboxCard(page, seed.askId);
    await expect(
      card.locator("[data-send-hint]").first(),
      `${named}: the hint in the answer box`
    ).toHaveText(ASK_FORM_WORDS.key_sends);
    // The two boxes as they are drawn: the hint's own, and the box it belongs to.
    const place = await card.evaluate((root) => {
      const hint = root.querySelector("[data-send-hint]")?.getBoundingClientRect();
      const box = root.querySelector("[data-ask-answer]")?.getBoundingClientRect();
      if (hint === undefined || box === undefined) return undefined;
      const edge = (one: DOMRect, other: DOMRect) => ({
        across: Math.min(one.right, other.right) - Math.max(one.left, other.left),
        down: Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top),
      });
      const shared = edge(hint, box);
      const said = (rect: DOMRect) =>
        `${Math.round(rect.left)}..${Math.round(rect.right)} by ${Math.round(rect.top)}..${Math.round(rect.bottom)}`;
      return {
        inside:
          hint.left >= box.left - 1 &&
          hint.right <= box.right + 1 &&
          hint.top >= box.top - 1 &&
          hint.bottom <= box.bottom + 1,
        over: shared.across > 1 && shared.down > 1,
        where: `the hint at ${said(hint)}, the box at ${said(box)}`,
      };
    });
    if (place === undefined) throw new Error(`${named}: the answer box and its hint are drawn`);
    if (width < 768) {
      expect(
        place.over,
        `${named}: the hint is drawn over the box, where the placeholder's words stand; ${place.where}`
      ).toBe(false);
    } else {
      expect(
        place.inside,
        `${named}: the hint stands in the box's own corner; ${place.where}`
      ).toBe(true);
    }
  }
});

// The triage's items 38 and 25 (VIA 20, VIB 5, VIB 2, VIA 11, BLOCKING): the sidebar's Parent
// drew a bare key with no status mark and no title (`issue-481-today-1440x900.png`),
// a blocker's key broke inside itself - "INFRA-" over "4869" - and the pull request's number
// broke after its "#" - "cybermonklabs/legion#" over "2813"
// (`sidebar-1196-new-1440x900-whole-2.png`). The design's Part 5, 21.2 rule 5: "An issue is
// its status mark, key and title, as one link … A pull request is its state mark, repository
// and number, and title, as one link"; 22.4 fault 3: "A key, a date, a version and a short
// code chip never break". Both pages draw this sidebar, so the row reads both.
// SLOW(>=2s): both pages loaded at each width, waiting for network idle and measuring sidebar
// key and pull request geometry.
test("row 74: the sidebar draws its parent as one issue, and no key or pull request number breaks inside itself @phone", async ({
  page,
}) => {
  const seed = await seedSidebarUnits();
  // The widths of this run: the project's own name decides them, never the page. From 761 to
  // 1279 px the sidebar is folded to the line of its groups' names (the design's 11.2; ruling
  // 7's accepted departure), where it draws no row to read, so 1024 px is left out, as row 44
  // leaves it out.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", `/issues/${seed.issueKey}?issue_page=new`],
      ["today's page", `/issues/${seed.issueKey}`],
    ] as const) {
      const named = `${where} at ${width} px`;
      await gotoIssuePage(page, address);
      await page.waitForLoadState("networkidle");
      const sidebar = page.locator("[data-issue-sidebar]").filter({ visible: true }).first();
      // The parent is one link: its status mark, its key and its title, in that order, where
      // the row drew the key alone with "Edit" beside it.
      const parent = sidebar.locator(`[data-sidebar-issue="${seed.parent.key}"]`).first();
      await expect(parent, `${named}: the parent as one link`).toBeVisible();
      await expect(parent, `${named}: the parent's title`).toContainText(seed.parent.title);
      await expect(
        parent.locator("svg[data-status-icon]").first(),
        `${named}: the parent's status mark`
      ).toBeVisible();
      // Every key the sidebar draws - the parent's and the blocker's - stands on one line, and
      // so does the pull request's number: a run drawn on two lines was cut inside itself.
      const broken = await sidebar.evaluate((root) =>
        [...root.querySelectorAll("[data-issue-key], [data-pr-number]")]
          .filter((run) => run.getClientRects().length > 0)
          .map((run) => {
            const range = document.createRange();
            range.selectNodeContents(run);
            const lines = [...range.getClientRects()].filter((rect) => rect.width > 0).length;
            return { lines, words: (run.textContent ?? "").trim() };
          })
          .filter(({ lines }) => lines !== 1)
          .map(({ lines, words }) => `"${words}" stands on ${lines} lines`)
      );
      expect(broken, `${named}: a key or a pull request number breaks inside itself`).toEqual([]);
      await expect(
        sidebar.locator(`[data-sidebar-issue="${seed.blocker.key}"]`).first(),
        `${named}: the blocker as one link`
      ).toContainText(seed.blocker.title);
      // The pull request reads as one unit on both pages. The new page draws its number as a
      // run of its own, which the reading above holds to one line; today's page draws the
      // repository and the number as one unbreakable run (`GitHubLink.tsx`'s `shrink-0`), so
      // there the words themselves are what the row reads.
      await expect(
        sidebar,
        `${named}: the pull request as its repository and its number`
      ).toContainText(`${seed.pull.repository}#${seed.pull.number}`);
      if (where === "the new page") {
        await expect(
          sidebar.locator("[data-pr-number]").first(),
          `${named}: the pull request's number as its own run`
        ).toHaveText(`#${seed.pull.number}`);
      }
    }
  }
});

// Row 75, the Review group's chips (`threads-481-390x844-whole-5.png`,
// `sidebar-1196-today-1440x900-whole-2.png`; the triage's items 39 and 40): where one request
// covered two documents, every chip of the group held the whole sentence "Awaiting approval of
// spec.md v22 and verification.md v1" and wrapped it over two centred lines inside its one-line
// border, and each step's chip began wherever its own label ended, so the three stair-stepped
// across the group. The design's 22.4 fault 17 gives the chip the state alone - "The chip says
// 'Awaiting approval'; the documents follow as plain text", which this group does by naming each
// step and its document itself - and 21.2 rule 6 puts the same field of every row on one column.
test("row 75: the Review group's chip says the state alone, and every step's chip starts on one column @phone", async ({
  page,
}) => {
  const { issueKey } = await seedGatedRequestOfTwo();
  // The widths of this run: the project's own name decides them, never the page. From 761 to
  // 1279 px the sidebar is folded to its groups' line, which rows 44 and 74 leave out too.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [where, address] of [
      ["the new page", `/issues/${issueKey}?issue_page=new`],
      ["today's page", `/issues/${issueKey}`],
    ] as const) {
      const named = `${where} at ${width} px`;
      await gotoIssuePage(page, address);
      await page.waitForLoadState("networkidle");
      const review = await landedReviewGroup(page, named);
      // The two documents the one request covers, which are the gate's two, each draw a chip.
      const chips = review.locator('[data-approval-step] button[aria-haspopup="dialog"]');
      await expect(chips, `${named}: the chips the group draws`).toHaveCount(2);
      expect(
        (await chips.allInnerTexts()).map((words) => words.replace(/\s+/g, " ").trim()),
        `${named}: the words each chip says`
      ).toEqual(["Awaiting approval", "Awaiting approval"]);
      // One line of the design language's control height: a chip holding the sentence wrapped
      // its words onto a second line inside the one-line border.
      const tall = await chips.evaluateAll(
        (nodes, height) =>
          nodes
            .map((node) => ({
              drawn: Math.round(node.getBoundingClientRect().height),
              words: (node.textContent ?? "").trim(),
            }))
            .filter((chip) => chip.drawn > height + 1)
            .map((chip) => `"${chip.words}" stands ${chip.drawn} px tall`),
        controlHeight(width)
      );
      expect(tall, `${named}: chips taller than one line`).toEqual([]);
      // Each step's state begins on the column its label sets, whatever that label is.
      const columns = await review.locator("[data-approval-step]").evaluateAll((steps) =>
        steps.map((step) => {
          const value = step.children.item(1);
          return value === null ? -1 : Math.round(value.getBoundingClientRect().left);
        })
      );
      expect(
        [...new Set(columns)],
        `${named}: the x each step's state starts at, ${columns.join(", ")}`
      ).toHaveLength(1);
    }
  }
});

// Row 76, a child issue's row in the outline (`conversation-6366-new-1440x900-whole-2.png`; the
// triage's item 54): the row read "title, then status word, then the key at the end, with no
// status mark". An issue is its status mark, its key and its title, in that order (the design's
// 21.2 rule 5), with the status in a word after the key, which one mark cannot say on its own
// (22.9 fault 1). The key is the row's one link, as it was as the row's tag, and it stands once.
test("row 76: a child's row draws its status mark, its key and then its title @phone", async ({
  page,
}) => {
  const seed = await seedChildRows();
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    const named = `at ${width} px`;
    await at(page, width);
    await gotoIssuePage(page, `/issues/${seed.issueKey}/conversation?issue_page=new`);
    await page.waitForLoadState("networkidle");
    for (const child of [seed.running, seed.blocked]) {
      const row = page
        .locator("[data-node-row]")
        .filter({ has: page.locator(`[data-child-key]`, { hasText: child.key }) })
        .first();
      await expect(row, `${named}: the row for ${child.key}`).toBeVisible();
      // The page has loaded and gone quiet above, so the boxes this read takes are the frame
      // the row means to read: one answer gives the mark, the key and the title together.
      const parts = await row.evaluate((node) => {
        const lead = node.querySelector("[data-child-lead]");
        const mark = lead?.querySelector("svg") ?? null;
        const key = lead?.querySelector("[data-child-key]") ?? null;
        const title = lead?.nextElementSibling ?? null;
        // The first line box each part is drawn in: a title that wraps stands in a box as wide
        // as the words' column, which begins at the row's own edge, and the line the title
        // starts on is what the reader reads after the key.
        const box = (element: Element | null) => {
          if (element === null) return { bottom: -1, left: -1, top: -1 };
          const read = element.getClientRects().item(0) ?? element.getBoundingClientRect();
          return {
            bottom: Math.round(read.bottom),
            left: Math.round(read.left),
            top: Math.round(read.top),
          };
        };
        const labels = ["the status mark", "its key", "its title"];
        return {
          key: box(key),
          keys: node.querySelectorAll("[data-child-key]").length,
          lead: (lead?.textContent ?? "").replace(/\s+/g, " ").trim(),
          mark: box(mark),
          missing: [mark, key, title]
            .map((part, index) => (part === null ? labels[index] : ""))
            .filter((part) => part !== ""),
          title: box(title),
          words: (title?.textContent ?? "").trim(),
        };
      });
      expect(
        parts.missing,
        `${named}: what ${child.key}'s row does not draw before its title`
      ).toEqual([]);
      expect(
        parts.lead,
        `${named}: ${child.key} names its key and its status before its title`
      ).toContain(child.key);
      expect(parts.keys, `${named}: ${child.key} draws its key once`).toBe(1);
      expect(parts.words, `${named}: ${child.key} draws its title after its key`).toBe(child.title);
      // The reader's own order: the mark then the key on the row's first line, and the title
      // after the key on that line or on a line under it, where a long one wraps.
      const order: string[] = [];
      // Two parts stand on one line where their boxes meet across it: a 16 px mark set on the
      // line of 14 px words sits lower than their box's top, and by how much is the browser's
      // own (the mark reads 10 px lower under WebKit than under Chromium).
      const onOneLine = (one: typeof parts.mark, other: typeof parts.key) =>
        one.top < other.bottom - 1 && other.top < one.bottom - 1;
      if (!onOneLine(parts.mark, parts.key) || parts.mark.left >= parts.key.left) {
        order.push(
          `the mark stands at ${parts.mark.left},${parts.mark.top} and the key at ${parts.key.left},${parts.key.top}`
        );
      }
      if (
        parts.title.top < parts.key.top - 2 ||
        (onOneLine(parts.title, parts.key) && parts.title.left <= parts.key.left)
      ) {
        order.push(
          `the key stands at ${parts.key.left},${parts.key.top} and the title at ${parts.title.left},${parts.title.top}`
        );
      }
      expect(
        order,
        `${named}: ${child.key} draws its mark, its key and its title in that order`
      ).toEqual([]);
    }
  }
});

// The triage's item 71 (CIA; CTA 14): "The card's priority is a live control" on a closed issue
// (`ask-withdrawn-6251-1440x900.png`: "P1 ⌄" on the card, where the header over it reads the
// priority as a value). The design's Part 2, 11.1 row 4: on a closed issue the priority is a
// value to read. The card's head holds it as the header does - `aria-disabled`, so it keeps the
// reader's focus, and a press opens no list - on today's Conversation and on the question's
// Threads record, the two places of the issue's own page that draw the card with its head.
test("row 77: on a closed issue the card's priority is a value to read, and a press opens no list @phone", async ({
  page,
}) => {
  const seed = await seedOpenAsk({ replies: 0 });
  // The close withdraws the open question, whose record the card then draws under its head.
  await patchIssue(seed.issueKey, { status: "done" });
  // The widths of this run: the project's own name decides them, never the page.
  for (const width of outerWidths()) {
    await at(page, width);
    for (const [place, address] of [
      ["today's Conversation", `/issues/${seed.issueKey}/conversation`],
      ["the Threads record", `/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`],
    ] as const) {
      const named = `${place} at ${width} px`;
      await page.goto(address);
      const card = page.locator(`[data-ask-card="${seed.askId}"]`).first();
      await expect(card, `${named}: the withdrawn question's card`).toBeVisible({
        timeout: INBOX_READ_WAIT,
      });
      const priority = card.locator("[data-ask-card-head] [data-ask-priority] button").first();
      await expect(priority, `${named}: the card's priority`).toBeVisible();
      await expect(priority, `${named}: the priority is held on a closed issue`).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      // A held control fails Playwright's own wait for an enabled one (`aria-disabled`), so
      // the press is made without it: a click at the control's centre, then Enter on it.
      await priority.click({ force: true });
      await expect(priority, `${named}: a click on the priority opens no list`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      await priority.focus();
      await page.keyboard.press("Enter");
      await expect(priority, `${named}: Enter on the priority opens no list`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      await expect(
        page.getByRole("listbox", { name: `Priority of ${seed.issueKey}` }),
        `${named}: the priority's list`
      ).toHaveCount(0);
    }
  }
});

// The triage's item 70 (CIA; CTA 8) and CR-21, which this part took: "an approval request that
// covers two documents (`spec.md` v19 and `verification.md` v3) links `spec.md`
// alone", on its open card and on its record once it is settled (`AskApprovalLink`, which both
// draw). The card names each document the one request covers, as a link to that document.
test("row 78: an approval of two documents links both, on its open card and on its settled record @phone", async ({
  page,
}) => {
  const seed = await seedApprovalOfTwo();
  const covered = (await getAsk(seed.askId)).ask.approval?.documents ?? [];
  const documents = await Promise.all(
    covered.map(async (document) => ({
      name: `${document.name}, ${ASK_APPROVAL_WORDS.version} ${document.version}`,
      slug: (await getArtifact(document.artifact_id)).slug,
    }))
  );
  expect(documents.length, "the request covers two documents").toBe(2);
  /** Reads the card on the question's own Threads record at each width of this run. */
  const linksBoth = async (state: string) => {
    // The widths of this run: the project's own name decides them, never the page.
    for (const width of outerWidths()) {
      const named = `the ${state} approval at ${width} px`;
      await at(page, width);
      await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
      const card = page.locator(`[data-ask-card="${seed.askId}"]`).first();
      await expect(card, `${named}: the request's card`).toBeVisible({ timeout: INBOX_READ_WAIT });
      for (const document of documents) {
        // By its words: below 80 rem under a finger a link is an inline flex box (`styles.css`),
        // and its name is read from its parts there.
        const link = card.locator("a[data-ask-approval-link]").filter({ hasText: document.name });
        await expect(link, `${named}: the link to ${document.name}`).toBeVisible();
        await expect(link, `${named}: where ${document.name} goes`).toHaveAttribute(
          "href",
          new RegExp(`/${document.slug}(?:[/?#]|$)`)
        );
      }
    }
  };
  await linksBoth("open");
  await answerAsk(seed.askId, { expected_edited_at: null, selected: ["Approve"] });
  await linksBoth("settled");
});

// The Inbox list's item 6 (VI 25): "a copy icon on every row". The compact row of spec R15 holds
// no Copy reference at all: the open item's head holds it, in its "⋯" menu, and it stays one
// press away there - the menu opens on a press and lists it - while no row draws a copy icon,
// at rest, under the pointer, holding the focus or selected.
test("row 79: no row draws a Copy reference, and the open item's head holds it in its menu", async ({
  page,
}) => {
  const { open, thread } = await seedReplyRow();
  await at(page, 1440);
  await page.goto("/");
  const rowOf = (id: string) => inboxRow(page, id).first();
  await expect(rowOf(open.askId), "the open question's row").toBeVisible({
    timeout: INBOX_READ_WAIT,
  });
  await selectRow(page, open.askId);
  const row = rowOf(replyRowId(thread.askId));
  const copies = page.locator("[data-inbox-row] [data-copy-ref], [data-inbox-row] [data-row-copy]");
  await page.mouse.move(0, 0);
  await expect(copies, "a row that is not selected, at rest").toHaveCount(0);
  await row.hover();
  await expect(copies, "the row under the pointer").toHaveCount(0);
  await row.focus();
  await expect(copies, "the row that holds the focus").toHaveCount(0);
  await selectRow(page, replyRowId(thread.askId));
  await expect(copies, "the selected row").toHaveCount(0);
  // The open thread's head: its "⋯" menu opens on a press and lists Copy reference.
  const head = inboxPane(page).locator("[data-ask-card-head]").first();
  await head.locator("button[data-ask-more]").click();
  await expect(
    page.locator("[data-ask-more-menu]:not([hidden]) [data-copy-ref] button"),
    "the open item's head's menu holds Copy reference"
  ).toBeVisible();
});

// The Inbox list's item 2: "Reply rows draw their issue with no status mark, so their issue
// starts about 24 px left of the ask rows'". The replies read carries the issue's status now, and
// the reply row draws it as the one icon before the key, as an ask row does,
// and an unread thread's dot keeps a slot every row keeps, so the keys of both kinds of row
// stand on one column.
test("row 80: a reply row draws its issue's status mark, and its key stands on the ask rows' column", async ({
  page,
}) => {
  const { open, thread } = await seedReplyRow();
  await at(page, 1440);
  await page.goto("/");
  const ask = inboxRow(page, open.askId).first();
  const reply = inboxRow(page, replyRowId(thread.askId)).first();
  await expect(ask, "the open question's row").toBeVisible({ timeout: INBOX_READ_WAIT });
  await expect(reply, "the reader's thread's row").toBeVisible();
  await expect(
    reply.locator('[data-inbox-status] [role="img"]'),
    "the reply row's status mark"
  ).toHaveCount(1);
  /** Where the row's issue key starts, after its status mark. */
  const keyAt = (row: Locator) =>
    row
      .locator("[data-inbox-key]")
      .first()
      .evaluate((key) => key.getBoundingClientRect().left);
  const [askKey, replyKey] = [await keyAt(ask), await keyAt(reply)];
  expect(
    Math.abs(replyKey - askKey),
    `the reply row's key at ${replyKey} px, the ask row's at ${askKey} px`
  ).toBeLessThanOrEqual(1);
});

// The document's head lost main's owner link: its words stood in a span that opened nothing.
// SLOW(>=2s): a real project document and ask seeded, then Inbox-to-document navigation at two widths.
test("row 81: the Inbox card's document-name link opens its document with the ask open", async ({
  page,
}) => {
  const seed = await seedProjectDocumentAsk();
  const { ask } = await getAsk(seed.askId);
  expect(seed.document.kind, "the owner is a document").toBe("doc");
  expect(seed.document.issue_key, "the document belongs to no issue").toBeNull();
  expect(ask.issue_key, "the question belongs to no issue").toBeNull();
  expect(ask.artifact_id, "the question belongs to this project document").toBe(seed.document.id);
  const { name, project, slug } = seed.document;
  const address = `/projects/${project}/documents/${slug}?ask=${seed.askId}`;
  const label = `${project} ${name} · ${ASK_CARD_WORDS.project_document}`;
  for (const width of [1440, 1024]) {
    const named = `the document's head at ${width} px`;
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const head = cardHead(inboxCard(page, seed.askId), "inbox", width);
    await expect(head, `${named}: the question's own head`).toBeVisible();
    await expect(head, `${named}: the document label`).toContainText(label, {
      useInnerText: true,
    });
    const link = head.getByRole("link", { exact: true, name: label });
    await expect(link, `${named}: the document name is a link`).toBeVisible();
    await expect(link, `${named}: the ask's document destination`).toHaveAttribute("href", address);
    await link.click();
    await expect(page, `${named}: the document opens on this ask`).toHaveURL(address);
    await expect(documentEditor(page), `${named}: the document is drawn`).toBeVisible();
    const sheet = page.getByTestId("margin-sheet");
    const toggle = sheet.getByRole("button", { name: /^Open review panel/ });
    const state = await settledState(`${named}: the document's review panel`, [
      ["column", page.getByRole("complementary", { exact: true, name: "Review margin" })],
      ["open", sheet.and(page.locator('[data-expanded="true"]'))],
      ["shut", toggle],
    ]);
    if (state === "shut") {
      await toggle.click();
      await expect(sheet).toHaveAttribute("data-expanded", "true");
    }
    const opened = marginCard(page, seed.askId).and(sheet.locator("[data-margin-item]"));
    await expect(opened, `${named}: this ask is selected in the document`).toHaveAttribute(
      "aria-current",
      "true"
    );
    await expect(opened, `${named}: the open ask is on screen`).toBeInViewport();
  }
});

/** Where row 82 leaves the page, in px down the document: just past `CONDENSED_AFTER`, between,
 *  and 94 px. A band that gave back room in the page's flow as it turned slim moved the page back
 *  up to `CONDENSED_AFTER` px or less from each of them, where the whole band is at least that
 *  much taller than the slim one, which the row asserts. */
const BAND_RESTING_PLACES = [41, 60, 94] as const;

/** How long row 82 watches each place: at least this many frames and at least this long, both,
 *  so a band that turns at every frame and one that turns only after a read or a timer are both
 *  seen turning. The band's turn to slim, on the scroll's own event a frame or two after it, is
 *  waited for within as many frames. */
const BAND_WATCH = { frames: 30, ms: 1_000 } as const;

/** What `watchThePageLeftAt` read: every place the page stood at and every shape the band took
 *  (its `data-condensed`), in the order first read, and how many frames and how long it watched
 *  the band's shape. */
interface BandWatch {
  readonly condensed: readonly string[];
  readonly frames: number;
  readonly ms: number;
  readonly scrollY: readonly number[];
}

/** Leaves the page `place` px down the document, as a reader's scroll that stops there does, and
 *  reads the page's place at each frame from then on and the band's shape at each frame from its
 *  turn to slim until `BAND_WATCH` has run. The page reads both itself, in the call that scrolls
 *  it, so no frame goes unread. */
function watchThePageLeftAt(page: Page, place: number): Promise<BandWatch> {
  return page.evaluate(
    async ({ frames, ms, top }) => {
      const header = document.querySelector("[data-issue-page] [data-issue-header]");
      const condensed = new Set<string>();
      const scrollY = new Set<number>();
      const nextFrame = async () => {
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => drawn.resolve());
        await drawn.promise;
        scrollY.add(window.scrollY);
        return header?.getAttribute("data-condensed") ?? "no header";
      };
      window.scrollTo(0, top);
      scrollY.add(window.scrollY);
      let shape = await nextFrame();
      for (let waited = 1; shape !== "true" && waited < frames; waited += 1) {
        shape = await nextFrame();
      }
      condensed.add(shape);
      const start = performance.now();
      let seen = 0;
      while (seen < frames || performance.now() - start < ms) {
        condensed.add(await nextFrame());
        seen += 1;
      }
      return {
        condensed: [...condensed],
        frames: seen,
        ms: Math.round(performance.now() - start),
        scrollY: [...scrollY],
      };
    },
    { ...BAND_WATCH, top: place }
  );
}

/** Leaves the page `top` px down the document, as a reader's scroll that stops there does. */
function leavePageAt(page: Page, top: number): Promise<void> {
  return page.evaluate((y) => window.scrollTo(0, y), top);
}

/** How far down the document `part` starts, in px, wherever the page stands. */
function documentTop(part: Locator): Promise<number> {
  return part.evaluate((element) => element.getBoundingClientRect().top + window.scrollY);
}

// Once the page has scrolled past `CONDENSED_AFTER` the band draws one line (row 64), and it
// keeps its whole height in the page's flow while it does (`useIdentityBlock`). A band that gave
// that room back moved the page under the reader, and the browser's scroll anchoring scrolled the
// page back by as much: from a page left less than that far past `CONDENSED_AFTER`, back up to
// `CONDENSED_AFTER` px or less, where the band drew whole and moved the page down again, so the
// band turned slim and whole without end, or came to rest whole at the page's top. At 1088 px
// the page is left at 41, 60 and 94 px, each from its top: the page holds the place it was left
// at, and the band holds its slim shape through 30 frames and 1 s, and the properties line under
// the band stands where it stood under the whole band. At the page's end the band still stands
// at the window's top, and a window narrowed while the band is slim keeps the room the band draws
// whole at the new width.
// SLOW(>=2s): a long title seeded, then three places watched for 1 s each, the page's end and a
// window narrowed under the slim band.
test("row 82: at 1088 px the band holds one shape and the page holds still wherever the reader leaves it past 40 px", async ({
  page,
}) => {
  const seed = await seedLongIssueTitle();
  const named = "the new page at 1088 px";
  await at(page, 1088);
  await page.goto(`/issues/${seed.issueKey}/conversation?issue_page=new`);
  await expect(
    page.getByRole("heading", { level: 1 }).first(),
    `${named}: the page's title`
  ).toBeVisible();
  await page.waitForLoadState("networkidle");
  const band = page.locator("[data-identity-block]").first();
  const properties = page
    .locator('[data-issue-header] [data-testid="issue-state-actions"]')
    .first();
  const shape = (condensed: boolean) =>
    page.locator(`[data-issue-header][data-condensed="${condensed}"]`).first();
  await expect(band, `${named}: the header's own block`).toBeVisible();
  await expect(properties, `${named}: the properties line under the block`).toBeVisible();
  await expect(shape(false), `${named}: the band is whole at the page's top`).toBeAttached();
  const whole = await boxOf(band, `${named}: the whole band`);
  const underWhole = await documentTop(properties);
  const reach = await page.evaluate(
    () => document.documentElement.scrollHeight - window.innerHeight
  );
  expect(
    reach,
    `${named}: the page scrolls past the whole band's foot, ${Math.round(whole.y + whole.height)} px`
  ).toBeGreaterThan(whole.y + whole.height);

  for (const place of BAND_RESTING_PLACES) {
    const left = `${named}, left at ${place} px`;
    await leavePageAt(page, 0);
    await expect(shape(false), `${left}: the band is whole at the page's top first`).toBeAttached();
    await nextFrames(page);
    const watched = await watchThePageLeftAt(page, place);
    expect(watched.scrollY, `${left}: every place the page stood at`).toEqual([place]);
    expect(
      watched.condensed,
      `${left}: every shape the band took from its turn to slim, over ${watched.frames} frames and ${watched.ms} ms`
    ).toEqual(["true"]);
    expect(watched.frames, `${left}: the frames watched`).toBeGreaterThanOrEqual(BAND_WATCH.frames);
    expect(watched.ms, `${left}: the time watched, in ms`).toBeGreaterThanOrEqual(BAND_WATCH.ms);
    const slim = await boxOf(band, `${left}: the slim band`);
    expect(
      Math.round(slim.height),
      `${left}: the band is one line, ${Math.round(slim.height)} px tall`
    ).toBeLessThanOrEqual(44);
    expect(
      whole.height - slim.height + CONDENSED_AFTER,
      `${left}: the whole band, ${Math.round(whole.height)} px, is taller than the slim one by at least how far this place lies past ${CONDENSED_AFTER} px`
    ).toBeGreaterThanOrEqual(place);
    expect(
      Math.abs((await documentTop(properties)) - underWhole),
      `${left}: the properties line stands where it stood under the whole band`
    ).toBeLessThanOrEqual(1);
  }

  await leavePageAt(page, reach);
  await expect(shape(true), `${named}, at the page's end: the band is slim`).toBeAttached();
  expect(
    await settledScrollTop(page),
    `${named}: the page reached its end, past the whole band's foot`
  ).toBeGreaterThan(whole.y + whole.height);
  const stuck = await boxOf(band, `${named}, at the page's end: the band`);
  expect(
    Math.abs(stuck.y),
    `${named}, at the page's end: the band stands at the window's top, at ${Math.round(stuck.y)} px`
  ).toBeLessThanOrEqual(1);

  const narrower = "the page narrowed to 800 px under the slim band";
  await at(page, 800);
  await settledScrollTop(page);
  await expect(shape(true), `${narrower}: the band stays slim`).toBeAttached();
  await nextFrames(page);
  const underSlim = await documentTop(properties);
  await leavePageAt(page, 0);
  await expect(shape(false), `${narrower}: the band is whole at the page's top`).toBeAttached();
  await nextFrames(page);
  const wholeNarrower = await boxOf(band, `${narrower}: the whole band`);
  expect(
    Math.abs(wholeNarrower.height - whole.height),
    `${narrower}: the whole band is ${Math.round(wholeNarrower.height)} px tall against ${Math.round(whole.height)} px at 1088 px`
  ).toBeGreaterThan(1);
  expect(
    Math.abs(underSlim - (await documentTop(properties))),
    `${narrower}: the properties line stood under the slim band where it stands under the whole band`
  ).toBeLessThanOrEqual(1);
});

// The gate line's chip on an approval of two documents: every point the press-square audit
// samples in the chip's square (`hitTargetsOf`: each corner and each edge's middle, 1 px inside
// the chip's box with its `::after` laid in the chip's padding box, as the browser lays it) is
// pressed, and each press must open the chip's own Reviews dialog - the chip takes the press,
// not an element that only holds it. And the square must not reach over the request's state
// block under the gate lines by a pixel. On the iphone project at 390 px, a 36 px chip; on
// chromium at 1024 px with touch on, a 28 px chip whose square hangs 8 px past its box.
// SLOW(>=2s): an approval of two documents seeded, then eight presses that open Reviews.
test("a gate chip's advertised press square opens Reviews at every sampled point @phone", async ({
  browser,
  page,
}) => {
  test.slow();
  const seed = await seedApprovalOfTwo();
  const phone = test.info().project.name === "iphone";
  const named = phone ? "iphone at 390 px" : "chromium at 1024 px with touch";
  const context = phone
    ? null
    : await browser.newContext({ hasTouch: true, viewport: { height: 900, width: 1024 } });
  try {
    if (context !== null) await signIn(context, "alice");
    const on = context === null ? page : await context.newPage();
    await openInboxAt(on, seed.askId, on.getByTestId("pane-approval-question"));
    const chip = on
      .locator(`[data-ask-card="${seed.askId}"] [data-inbox-approval-line]`)
      .getByRole("button", { name: /^Awaiting approval/ })
      .filter({ visible: true })
      .first();
    await expect(chip, `${named}: the gate line's chip`).toBeVisible();
    const reviews = on.getByRole("dialog", { name: "Reviews" });
    /** The chip's square as the audit reads it, the points it presses there, and how far the
     *  square reaches over the request's state block. */
    const sampled = () =>
      chip.evaluate((button) => {
        button.scrollIntoView({ block: "center", inline: "nearest" });
        const box = button.getBoundingClientRect();
        const after = getComputedStyle(button, "::after");
        const parts = [box];
        if (after.content !== "none" && after.position === "absolute") {
          // Laid in the padding box, inside the chip's border, each percentage a share of it.
          const own = getComputedStyle(button);
          const leftBorder = Number.parseFloat(own.borderLeftWidth) || 0;
          const topBorder = Number.parseFloat(own.borderTopWidth) || 0;
          const padding = new DOMRect(
            box.left + leftBorder,
            box.top + topBorder,
            box.width - leftBorder - (Number.parseFloat(own.borderRightWidth) || 0),
            box.height - topBorder - (Number.parseFloat(own.borderBottomWidth) || 0)
          );
          const px = (value: string, whole: number) =>
            value.endsWith("%")
              ? (Number.parseFloat(value) / 100) * whole
              : Number.parseFloat(value);
          const [moveX, moveY] = /^matrix\(([^)]*)\)$/.exec(after.transform)
            ? after.transform.slice("matrix(".length, -1).split(",").map(Number).slice(4)
            : [0, 0];
          parts.push(
            new DOMRect(
              padding.left + px(after.left, padding.width) + (moveX ?? 0),
              padding.top + px(after.top, padding.height) + (moveY ?? 0),
              px(after.width, padding.width),
              px(after.height, padding.height)
            )
          );
        }
        const left = Math.min(...parts.map((part) => part.left));
        const top = Math.min(...parts.map((part) => part.top));
        const right = Math.max(...parts.map((part) => part.right));
        const bottom = Math.max(...parts.map((part) => part.bottom));
        const middleX = (left + right) / 2;
        const middleY = (top + bottom) / 2;
        const state = button
          .closest("[data-ask-card]")
          ?.querySelector("[data-approval-state]")
          ?.getBoundingClientRect();
        const across =
          state === undefined ? 0 : Math.min(right, state.right) - Math.max(left, state.left);
        const down =
          state === undefined ? 0 : Math.min(bottom, state.bottom) - Math.max(top, state.top);
        return {
          over: across >= 1 && down >= 1 ? `${Math.round(across)} by ${Math.round(down)} px` : null,
          points: [
            [left + 1, top + 1],
            [right - 1, top + 1],
            [left + 1, bottom - 1],
            [right - 1, bottom - 1],
            [middleX, top + 1],
            [middleX, bottom - 1],
            [left + 1, middleY],
            [right - 1, middleY],
          ] as [number, number][],
          square: `${left.toFixed(2)},${top.toFixed(2)} ${(right - left).toFixed(2)} by ${(bottom - top).toFixed(2)} px`,
        };
      });
    // Every sample returns eight points, so late layout cannot make this loop skip presses.
    // Each press samples its current point again before clicking it.
    const first = await sampled();
    expect
      .soft(
        first.over,
        `${named}: the chip's square (${first.square}) reaches over the state block`
      )
      .toBeNull();
    for (let index = 0; index < first.points.length; index += 1) {
      const { points, square } = await sampled();
      const [x, y] = points[index] as [number, number];
      const hit = await on.evaluate(
        ([atX, atY]) => {
          const element = document.elementFromPoint(atX, atY);
          return element === null
            ? "nothing"
            : `${element.tagName.toLowerCase()} "${(element.getAttribute("aria-label") ?? element.textContent ?? "").trim().slice(0, 40)}"`;
        },
        [x, y] as const
      );
      const address = on.url();
      await on.mouse.click(x, y);
      const opened = await reviews
        .waitFor({ state: "visible", timeout: 3_000 })
        .then(() => true)
        .catch(() => false);
      expect
        .soft(
          opened,
          `${named}: a press at ${x.toFixed(2)},${y.toFixed(2)} in the chip's square (${square}), on ${hit}, opens its Reviews`
        )
        .toBe(true);
      if (opened) {
        await on.keyboard.press("Escape");
        await expect(reviews, `${named}: Escape closes Reviews`).toHaveCount(0);
      } else if (on.url() !== address) {
        await openInboxAt(on, seed.askId, on.getByTestId("pane-approval-question"));
      }
    }
  } finally {
    await context?.close();
  }
});

/** Opens the document-comment drawer and reads the header at the 516 px page frame it leaves. */
async function openHeaderCommentDrawer(
  page: Page,
  documentComment: {
    readonly commentId: string;
    readonly markId: string;
    readonly nodeId: string;
  },
  {
    address,
    named,
    touch,
    width,
  }: { address: string; named: string; touch: boolean; width: number }
): Promise<void> {
  // The document is drawn by editing its task, as in the layout routes' anchored-comment
  // case. Press its persisted mark, not the property sidebar's fold, to open the drawer.
  const drawn = await openBlockDocument(
    page,
    documentComment.nodeId,
    `${named}: editing the task draws its document`
  );
  const mark = drawn.locator(`[data-id="${documentComment.markId}"]`).first();
  await expect(mark, `${named}: the comment's persisted mark is drawn`).toBeVisible();
  if (touch) await mark.tap();
  else await mark.click();
  const drawer = marginShell(page);
  await expect(drawer, `${named}: the document mark opens the comment drawer`).toBeVisible();
  await expect(
    drawer.locator(`[data-margin-item="${documentComment.commentId}"]`),
    `${named}: the drawer holds the anchored comment`
  ).toBeVisible();
  await page
    .locator("[data-issue-header]")
    .getByRole("heading", { level: 1 })
    .scrollIntoViewIfNeeded();
  await nextFrames(page);
  const drawerBox = await boxOf(drawer, `${named}: the comment drawer`);
  expect(drawerBox.width, `${named}: the drawer keeps its default 384 px width`).toBe(384);
  const frame = await boxOf(page.locator("[data-page-frame]"), `${named}: page frame P`);
  expect(frame.width, `${named}: the drawer leaves a 516 px page frame P`).toBe(516);
  // The layout rows' broad header reading (`judgeHeaderFrame`) at this same P. It is soft,
  // so a failed reading still leaves this row's native geometry and press checks to run.
  const broad = judgeHeaderFrame(
    {
      route: address,
      state: touch ? "comment-drawer-open-touch" : "comment-drawer-open-mouse",
      width,
    },
    await page.evaluate(measureHeaderFrame)
  );
  expect
    .soft(
      broad.map(({ message }) => message),
      `${named}: the header's labels, icons, tree, heights, padding and gap follow P`
    )
    .toEqual([]);
}

// The PR link keeps its native anchor and destination; only that destination's HTTP response
// is supplied locally. Its top two pixels are the strip a 36 px Edit title covered below a
// one-line title in the narrow layout. At 761 px the state controls precede the PR, so the same
// top-strip press also guards that boundary without assuming a horizontal overlap there.
// At 900 px the document-comment drawer at its default width leaves a 516 px page frame P.
// SLOW(>=2s): a document and anchored comment seeded, then two pointer contexts, eight widths,
// the drawer opened on both loads at 900 px, native link navigations and three title edits.
test("title editing and its pull request keep separate press targets", async ({
  baseURL,
  browser,
}) => {
  test.slow();
  const seeds = await seedHeaderState("each field of the header");
  expect(seeds, "one open issue with a short title and one pull request").toHaveLength(1);
  const seed = seeds[0];
  if (seed === undefined || seed.title === undefined) {
    throw new Error("the header seed has no issue title");
  }
  const title = seed.title;
  const links = (await getIssue(seed.issueKey)).external_links ?? [];
  expect(links, "the issue has exactly one stored pull request link").toHaveLength(1);
  const href = links[0]?.url;
  if (href === undefined) throw new Error("the header seed has no pull request address");
  expect(href, "the stored link is the seeded GitHub pull request").toMatch(
    /^https:\/\/github\.com\/acme\/hac-ledger-[^/]+\/pull\/21$/
  );
  const documentComment = await seedHeaderDocumentComment(seed.issueKey);

  for (const touch of [false, true]) {
    const context = await browser.newContext({ baseURL, hasTouch: touch });
    try {
      await signIn(context, "alice");
      await context.route(href, (route) =>
        route.fulfill({
          body: '<!doctype html><link rel="icon" href="data:,"><h1>Pull request destination</h1>',
          contentType: "text/html",
        })
      );
      const page = await context.newPage();
      for (const width of [760, 761, 767, 768, 900, 1279, 1280, 1440]) {
        const named = `${width} px with ${touch ? "touch" : "a mouse"}`;
        const address =
          width === 900
            ? `/issues/${seed.issueKey}/conversation?issue_page=new`
            : `/issues/${seed.issueKey}?issue_page=new`;
        const openPage = async () => {
          await gotoIssuePage(page, address);
          if (width !== 900) return;
          await openHeaderCommentDrawer(page, documentComment, { address, named, touch, width });
        };
        await at(page, width);
        await openPage();
        await page.evaluate(() => document.fonts.ready.then(() => undefined));
        await nextFrames(page);
        const header = page.locator("[data-issue-header]");
        const heading = header.getByRole("heading", { level: 1 });
        const edit = header.getByRole("button", { exact: true, name: CONTROL_LABELS.edit_title });
        const editor = header.getByRole("textbox", { exact: true, name: "Issue title" });
        const link = pullOf(header).getByRole("link");
        const destination = page.getByRole("heading", {
          exact: true,
          name: "Pull request destination",
        });
        await expect(heading, `${named}: the seeded title`).toHaveText(title);
        await expect(edit, `${named}: one native Edit title button`).toHaveAttribute(
          "type",
          "button"
        );
        await expect(link, `${named}: one native PR anchor`).toHaveCount(1);
        await expect(link, `${named}: the anchor keeps its stored destination`).toHaveAttribute(
          "href",
          href
        );
        await expect(link, `${named}: the PR has finished drawing its state`).toContainText("Open");
        await expect(link, `${named}: the PR has finished drawing its checks`).toContainText(
          "success"
        );
        const titleBox = await boxOf(heading, `${named}: the title`);
        expect(titleBox.height, `${named}: the seeded title occupies one 30 px line`).toBe(30);
        const editBox = await boxOf(edit, `${named}: Edit title`);
        const linkBox = await boxOf(link, `${named}: the PR link`);
        // Include the whole coarse-pointer square, laid in the button's padding box, rather
        // than only its border box. No width limit applies to that square's media query.
        const target = await edit.evaluate((button) => {
          const box = button.getBoundingClientRect();
          let { left, top, right, bottom } = box;
          const after = getComputedStyle(button, "::after");
          if (after.content !== "none" && after.position === "absolute") {
            const own = getComputedStyle(button);
            const leftBorder = Number.parseFloat(own.borderLeftWidth) || 0;
            const topBorder = Number.parseFloat(own.borderTopWidth) || 0;
            const paddingWidth =
              box.width - leftBorder - (Number.parseFloat(own.borderRightWidth) || 0);
            const paddingHeight =
              box.height - topBorder - (Number.parseFloat(own.borderBottomWidth) || 0);
            const px = (value: string, whole: number) =>
              value.endsWith("%")
                ? (Number.parseFloat(value) / 100) * whole
                : Number.parseFloat(value);
            const transform = new DOMMatrixReadOnly(
              after.transform === "none" ? undefined : after.transform
            );
            const squareLeft = box.left + leftBorder + px(after.left, paddingWidth) + transform.m41;
            const squareTop = box.top + topBorder + px(after.top, paddingHeight) + transform.m42;
            left = Math.min(left, squareLeft);
            top = Math.min(top, squareTop);
            right = Math.max(right, squareLeft + px(after.width, paddingWidth));
            bottom = Math.max(bottom, squareTop + px(after.height, paddingHeight));
          }
          return { bottom, left, right, top };
        });
        const across =
          Math.min(target.right, linkBox.x + linkBox.width) - Math.max(target.left, linkBox.x);
        const down =
          Math.min(target.bottom, linkBox.y + linkBox.height) - Math.max(target.top, linkBox.y);
        // Both checks are soft so restoring the old spacing reports the geometry and the
        // swallowed real press independently, even though that press opens the title editor.
        expect
          .soft(
            across > 0 && down > 0 ? { across, down } : null,
            `${named}: Edit title's press target does not intersect the pull request link`
          )
          .toBeNull();
        const stripLeft = Math.max(editBox.x, linkBox.x);
        const stripRight = Math.min(editBox.x + editBox.width, linkBox.x + linkBox.width);
        const x =
          stripRight > stripLeft
            ? (stripLeft + stripRight) / 2
            : linkBox.x + Math.min(16, linkBox.width / 2);
        if (touch) await page.touchscreen.tap(x, linkBox.y + 1);
        else await page.mouse.click(x, linkBox.y + 1);
        const outcome = await settledState(`${named}: the strip press's actual result`, [
          ["pull request destination", destination],
          ["title editor", editor],
        ]);
        expect
          .soft(
            outcome,
            `${named}: a real press in the pull request's former overlapped strip follows its link`
          )
          .toBe("pull request destination");
        if (outcome === "pull request destination") {
          await expect(
            page,
            `${named}: the native anchor navigated to its stored address`
          ).toHaveURL(href);
        }
        // Reload even after a swallowed press, so the mutation cannot prevent the remaining
        // native mouse/touch and keyboard checks from running on the real issue page.
        await openPage();
        for (const activation of ["Edit title", "the title's words", "Enter"] as const) {
          if (activation === "Enter") {
            await edit.focus();
            await expect(edit, `${named}: Edit title holds the keyboard focus`).toBeFocused();
            await expect(editor, `${named}: focus alone does not start an edit`).toHaveCount(0);
            await page.keyboard.press("Enter");
          } else {
            const box = await boxOf(
              activation === "Edit title" ? edit : heading,
              `${named}: ${activation}`
            );
            const pressX =
              box.x + (activation === "Edit title" ? box.width / 2 : Math.min(60, box.width / 2));
            const pressY = box.y + box.height / 2;
            if (touch) await page.touchscreen.tap(pressX, pressY);
            else await page.mouse.click(pressX, pressY);
          }
          await expect(editor, `${named}: ${activation} opens the title editor`).toBeFocused();
          await expect(editor, `${named}: the editor holds the title`).toHaveValue(title);
          await page.keyboard.press("Escape");
          await expect(editor, `${named}: Escape ends that edit`).toHaveCount(0);
        }
        await link.focus();
        await expect(link, `${named}: the native PR anchor holds the keyboard focus`).toBeFocused();
        await expect(editor, `${named}: focusing the link does not edit the title`).toHaveCount(0);
        await page.keyboard.press("Enter");
        await expect(page, `${named}: Enter follows the PR anchor normally`).toHaveURL(href);
        await expect(destination, `${named}: Enter reaches the PR destination`).toBeVisible();
      }
    } finally {
      await context.close();
    }
  }
});

/** How many "›" marks the header's tree `tree` draws before its crumb `crumb`: the project's own
 *  where the tree draws the project, and none where the crumb comes first. */
async function marksBefore(tree: Locator, crumb: Locator): Promise<number> {
  const left = (await boxOf(crumb, "the parent crumb")).x;
  return tree.evaluate(
    (nav, edge) =>
      [...nav.querySelectorAll('[aria-hidden="true"]')].filter((mark) => {
        const box = mark.getBoundingClientRect();
        return mark.textContent?.trim() === "›" && box.width > 0 && box.right <= edge;
      }).length,
    left
  );
}

// Today's header at 390 px under a finger draws its tree as the parent's key, the issue's key and
// the copy control, with neither the project nor its "›" (the design's Part 2, 11.1 row 1; Part
// 4, 18.1), and its priority draws the chevron the status beside it draws (Part 5, 22.8 fault 7).
// The touch floor in `styles.css` sets every link's display outside any cascade layer, where it
// outranks a layered utility, so the project's link is read with touch on. The same link and
// chevron are read drawn with a mouse at 1440 px, so neither half passes on a part the page no
// longer draws. An open card's head at 390 px keeps its one line and draws no chevron (row 69).
// SLOW(>=2s): two seeds, then today's page with touch at 390 px and with a mouse at 1440 px, and
// the Inbox at 390 px.
test("today's header draws no project crumb under a finger at 390 px, and its priority keeps its chevron at every width while the card's head drops it @phone", async ({
  baseURL,
  browser,
}) => {
  // One after the other: the first seed makes the project the second writes into.
  const [seed] = await seedHeaderState("each field of the header");
  const parent = seed?.parent;
  if (seed === undefined || parent === undefined) {
    throw new Error("the header seed has no issue under a parent");
  }
  const { project } = await getIssue(seed.issueKey);
  const card = await seedOpenAsk();
  for (const [width, touch] of [
    [390, true],
    [1440, false],
  ] as const) {
    const named = (what: string) =>
      `today's page at ${width} px with ${touch ? "touch" : "a mouse"}: ${what}`;
    // Mobile mode is off so each project reads the window's own CSS width, and touch alone sets
    // the pointer the page's media queries read.
    const context = await browser.newContext({
      baseURL,
      hasTouch: touch,
      isMobile: false,
      viewport: { height: 900, width },
    });
    try {
      await signIn(context, "alice");
      const page = await context.newPage();
      await gotoIssuePage(page, `/issues/${seed.issueKey}`);
      const header = page.locator("[data-issue-header]").first();
      const tree = header.locator("[data-header-tree]");
      const crumb = tree.getByRole("link", { name: new RegExp(`^${parent.key}( |$)`) });
      // Read by its words rather than its role, which leaves out a link that is not drawn.
      const projectLink = tree.locator("a").filter({ hasText: new RegExp(`^${project}$`) });
      await expect(crumb, named("the parent's key")).toBeVisible();
      await expect(
        tree.getByText(seed.issueKey, { exact: true }),
        named("the issue's key")
      ).toBeVisible();
      // The link is in the page at both widths, so what is read below is whether it is drawn.
      await expect(projectLink, named("the project's link in the tree")).toHaveCount(1);
      if (touch) {
        await expect(projectLink, named("no project link")).toBeHidden();
        await expect
          .poll(() => marksBefore(tree, crumb), named('no "›" before the parent'))
          .toBe(0);
      } else {
        await expect(projectLink, named("the project's link")).toBeVisible();
        await expect
          .poll(() => marksBefore(tree, crumb), named('the "›" after the project'))
          .toBe(1);
      }
      await expect(
        header.locator(`[data-issue-priority] ${CHEVRON}`),
        named("the chevron on the priority")
      ).toBeVisible();
      if (touch) {
        await openInboxItem(page, card.askId);
        const head = inboxCard(page, card.askId).locator("[data-ask-card-head]");
        const priority = head.locator("[data-ask-priority]");
        await expect(priority, "the card's head at 390 px: the priority").toBeVisible();
        // The open card's priority still asks, so its chevron is in the page; the head's one
        // line leaves it undrawn.
        const chevron = priority.locator(CHEVRON);
        await expect(chevron, "the card's head at 390 px: its priority's chevron").toHaveCount(1);
        await expect(chevron, "the card's head at 390 px draws no chevron").toBeHidden();
      }
    } finally {
      await context.close();
    }
  }
});
