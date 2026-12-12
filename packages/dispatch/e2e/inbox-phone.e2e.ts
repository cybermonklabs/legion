/** @stack real
 * The Inbox page on a phone (`PhoneInboxBar`, `PhoneReadingView`): how much of the screen the
 * list and an opened item give to their words, what holds still, and how the page's one bar and
 * an item's one strip reach every control by touch and by key. Each row runs at a phone's whole
 * screen in `iphone` and `webkit-iphone`, not at desktop width (`@phone-only`), but two: a `@phone`
 * row that sets 1440 and 390 px itself outside `iphone`, and a `@firefox` row that sets a short
 * phone's screen itself.
 */
import { CONTROL } from "../web/src/components/control-names";
import { ASK_CARD_WORDS } from "../web/src/features/ask-body/ask-body-words";
import { DONE_WORDS } from "../web/src/features/inbox/done-words";
import { TYPE_LABELS } from "../web/src/features/inbox/grouping";
import {
  createAsk,
  createIssue,
  createProject,
  requestApproval,
  resolveAsk,
  withOpenedAsk,
} from "./api";
import { control } from "./filters";
import { expectStillOnBody, scrollOffsets } from "./frames";
import {
  assigneeValue,
  hidePhoneOptions,
  inboxSearchBox,
  openFilterFields,
  phoneOptions,
} from "./inbox-filter";
import {
  backToList,
  headControls,
  inboxRow,
  openPageControl,
  paneScroller,
  readingView,
  selectRow,
} from "./inbox-pane";
import { replyRowId, seedCommentThread } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { modKey } from "./keyboard-palette";
import { keyboardFollowsFocus, PHONE_KEYBOARD } from "./phone-keyboard";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { PHONE_ASK_BODY_TOP } from "./table-controls";
import { type BrowserContext, expect, type Locator, type Page, type TestInfo, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const session = {
  actor: {
    kind: "session" as const,
    id: "e2e-session",
    origin: { session_title: "e2e-session-title", tmux: "dispatch:1.2" },
  },
  as: "agent" as const,
};

/** A phone's whole screen, as a person holds one: `iphone`'s own page is the 664 px a browser's
 *  bars leave of it. */
const PHONE_SCREEN = { height: 844, width: 390 };
/** How far down a phone's screen the Inbox's first row's content may start. */
const CONTENT_STARTS_BY = 56;
/** How far below the foot of an opened card's head its own words may start: the design's 12 px
 *  step (Part 5, 21.2 rule 2), which `PHONE_ASK_BODY_TOP` counts under the reading view's strip
 *  and the card's one head line. */
const ITEM_HEAD_GAP = 12;

/** Where an opened question's own content starts on the screen: the top of its card's body,
 *  and how far that stands under the foot of the card's head. */
async function bodyUnderHead(card: Locator): Promise<{ gap: number; top: number }> {
  const head = await edges(card.locator("[data-ask-card-head]").first());
  const body = await edges(card.locator("[data-ask-body]").first());
  return { gap: body.top - head.bottom, top: body.top };
}
/** The most of a phone's screen the Inbox may hold still, top and foot together: one strip of one
 *  control's height. */
const FROZEN_AT_MOST = 44;
/** The opened item's one scroller, which moves its words and its box (`PANE_SCROLLER_SELECTOR`). */
const ITEM_SCROLLER = '[data-testid="inbox-pane-scroller"]';
/** The Inbox's one read, which the shell's count and the page share. */
const INBOX_READ = /\/api\/v1\/inbox(\?|$)/;

/** Where an element's edges are on the screen. */
function edges(locator: Locator): Promise<{ bottom: number; top: number }> {
  return locator.evaluate((element) => {
    const box = element.getBoundingClientRect();
    return { bottom: box.bottom, top: box.top };
  });
}

/**
 * Two numbers of the screen as the reader sees it, read in one pass:
 *
 * - `wordsTop`: where the first thing `locator` draws starts, the top of its highest line of
 *   words or its highest picture rather than its box's edge, so a row's padding is not its
 *   content.
 * - `heldStill`: how much of the screen, from its top to `visible`, holds still while the reader
 *   scrolls: each drawn element that is fixed or sticky, and each one that is neither in
 *   `scroller`, the box that moves the content, nor round it, as a bar over that box is. With no
 *   `scroller` the page itself scrolls, and only fixed and sticky elements hold still.
 *
 * Neither counts what a reader cannot see: a transparent or hidden element, or a box Tailwind's
 * `sr-only` cuts to nothing with `clip` or `clip-path` (as `layout-measure.ts` reads it), such as
 * the shell's Skip to content, a 44 px touch target until it is focused.
 */
function screenNumbers(
  locator: Locator,
  scroller: string | null,
  visible: number
): Promise<{ heldStill: number; wordsTop: number }> {
  return locator.evaluate(
    (root, { scrollerSelector, height }) => {
      const unseen = (element: Element | null): boolean => {
        for (let at = element; at !== null; at = at.parentElement) {
          const style = getComputedStyle(at);
          if (style.visibility !== "visible" || style.opacity === "0") return true;
          if (style.clip === "rect(0px, 0px, 0px, 0px)" || style.clipPath === "inset(50%)") {
            return true;
          }
        }
        return false;
      };

      let wordsTop = Number.POSITIVE_INFINITY;
      const walker = document.createTreeWalker(
        root,
        NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT
      );
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        let box: DOMRect;
        if (node instanceof Text) {
          if (node.data.trim() === "" || unseen(node.parentElement)) continue;
          const range = document.createRange();
          range.selectNodeContents(node);
          box = range.getBoundingClientRect();
        } else if (
          node instanceof SVGSVGElement ||
          node instanceof HTMLImageElement ||
          node instanceof HTMLInputElement
        ) {
          if (unseen(node)) continue;
          box = node.getBoundingClientRect();
        } else {
          continue;
        }
        if (box.width > 0 && box.height > 0) wordsTop = Math.min(wordsTop, box.top);
      }

      const moving = scrollerSelector === null ? null : document.querySelector(scrollerSelector);
      const spans: [number, number][] = [];
      for (const element of document.body.querySelectorAll("*")) {
        const box = element.getBoundingClientRect();
        const top = Math.max(0, box.top);
        const bottom = Math.min(height, box.bottom);
        if (bottom <= top || box.width === 0) continue;
        const { position } = getComputedStyle(element);
        const stuck = position === "fixed" || position === "sticky";
        const outside = moving !== null && !element.contains(moving) && !moving.contains(element);
        if ((stuck || outside) && !unseen(element)) spans.push([top, bottom]);
      }
      spans.sort((one, other) => one[0] - other[0]);
      let heldStill = 0;
      let end = 0;
      for (const [top, bottom] of spans) {
        if (bottom <= end) continue;
        heldStill += bottom - Math.max(top, end);
        end = bottom;
      }
      return { heldStill, wordsTop };
    },
    { height: visible, scrollerSelector: scroller }
  );
}

/** Writes a row's measured numbers into its results and its log, also when a limit fails, so a
 *  failure says by how much. */
async function recordNumbers(testInfo: TestInfo, numbers: Record<string, number>): Promise<void> {
  const body = JSON.stringify(numbers);
  console.log(`phone numbers: ${testInfo.title}: ${body}`);
  await testInfo.attach("phone-numbers", { body, contentType: "application/json" });
}

/** A new page of `user`'s at a phone's whole screen. */
async function phonePage(user: BrowserContext): Promise<Page> {
  const page = await user.newPage();
  await page.setViewportSize(PHONE_SCREEN);
  return page;
}

/** A phone's page on the Inbox at `path`, once its list draws `rows` rows. */
async function openPhoneInbox(user: BrowserContext, path = "/", rows = 3): Promise<Page> {
  const page = await phonePage(user);
  await page.goto(path);
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows);
  return page;
}

/** Two questions and a reply on a phone's screen: a short one, an urgent one long enough to
 *  scroll, and a comment thread. */
async function seedPhoneInbox(): Promise<{
  longFirstLine: string;
  longId: string;
  shortId: string;
  shortQuestion: string;
  thread: string;
}> {
  await createProject({ key: "CORE", name: "Core" });
  const lease = await createIssue({ project: "CORE", title: "Lease handover" });
  const shortQuestion = "Ship the lease handover before the freeze, or hold it for the audit?";
  const short = await createAsk(lease.key, { question: shortQuestion }, session);
  const replay = await createIssue({ project: "CORE", title: "Replay budget" });
  const longFirstLine = "How far back does a replay go, and what does it read first?";
  const notes = Array.from(
    { length: 12 },
    (_, index) =>
      `Note ${index + 1}: the replay reads the ledger, then the mirror, and each keeps a clock of its own that drifts.`
  );
  const long = await createAsk(
    replay.key,
    { question: [longFirstLine, ...notes].join("\n\n"), urgency: "high" },
    session
  );
  const thread = replyRowId(
    await seedCommentThread(
      replay.key,
      "Which window suits the replay?",
      "Two hours from tonight, after the freeze lifts."
    )
  );
  return { longFirstLine, longId: long.id, shortId: short.id, shortQuestion, thread };
}

// The phone's list: its first row's content starts within 56 px of the screen's top, nothing
// holds still, and one bar of 44 px holds the page's name, Inbox search and Inbox options. Search
// opens its box in that bar and gives the focus back to its control as it closes, and the options
// open Filter, Mark all read and View under it; neither shows until it is pressed. A row names
// who wrote on its first line and shows what they wrote under it: a question's row the question,
// a thread's row the reply. The numbers are read first, before any check of the design.
// SLOW(>=2s): two questions and a thread seeded, then the bar's two controls opened and closed.
test("on a phone the Inbox lists its first row within 56 px of the top, under one bar of 44 px that holds Search and Options @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  try {
    const page = await openPhoneInbox(alice);
    const rows = page.locator("[data-inbox-row]");
    await page.screenshot({ path: testInfo.outputPath("phone-inbox-list.png") });
    const list = await screenNumbers(rows.first(), null, PHONE_SCREEN.height);
    numbers.firstRowContentTop = list.wordsTop;
    numbers.heldStill = list.heldStill;
    expect.soft(numbers.firstRowContentTop).toBeLessThanOrEqual(CONTENT_STARTS_BY);
    expect.soft(numbers.heldStill).toBeLessThanOrEqual(FROZEN_AT_MOST);

    const bar = page.locator("[data-inbox-phone-bar]");
    await expect(bar).toBeVisible();
    await expect(page.locator("header:visible")).toHaveCount(1);
    const barEdges = await edges(bar);
    numbers.barHeight = barEdges.bottom - barEdges.top;
    expect(numbers.barHeight).toBeLessThanOrEqual(FROZEN_AT_MOST);
    await expect(inboxSearchBox(page)).toHaveCount(0);
    for (const name of ["Filter", "Mark all read", "View"]) {
      await expect(page.getByRole("button", { exact: true, name })).toBeHidden();
    }

    const askRow = inboxRow(page, seed.shortId);
    await expect(askRow).toContainText("e2e-session-title");
    await expect(askRow.locator("[data-inbox-row-text]")).toContainText(seed.shortQuestion);
    const threadRow = inboxRow(page, seed.thread);
    // The head names the session: its title where the registry holds one, else the page's word
    // for a session with no title, never its id (root R22; step 9's review, fix 25).
    await expect(threadRow.locator("[data-inbox-row-head]")).toContainText(
      ASK_CARD_WORDS.unnamed_agent
    );
    await expect(threadRow.locator("[data-inbox-row-text]")).toContainText(
      "Two hours from tonight, after the freeze lifts."
    );
    await assertPageFits(page);

    // Inbox search opens its box in the bar, which stays one line, and closes it again, the
    // focus back on Inbox search.
    const search = bar.getByRole("button", { exact: true, name: "Inbox search" });
    await search.click();
    await expect(inboxSearchBox(page)).toBeFocused();
    const searching = await edges(bar);
    expect(searching.bottom - searching.top).toBeLessThanOrEqual(FROZEN_AT_MOST);
    await bar.getByRole("button", { exact: true, name: "Close search" }).click();
    await expect(inboxSearchBox(page)).toHaveCount(0);
    await expect(search).toBeFocused();

    // Inbox options holds the bar's fields and controls under it, as one field list (the panels
    // design, 9): Done first, then the Filter fields under their heading, then View's groups.
    const options = bar.getByRole("button", { exact: true, name: "Inbox options" });
    await options.click();
    const sheet = phoneOptions(page);
    await expect(sheet.locator("[data-done-control]")).toHaveText(new RegExp(DONE_WORDS.name));
    for (const name of ["Filter by priority", "Filter by assignee"]) {
      await expect(sheet.getByRole("button", { exact: true, name })).toBeVisible();
    }
    for (const name of ["Filter", "List", "Threads"]) {
      await expect(sheet.getByRole("group", { exact: true, name })).toBeVisible();
    }
    await options.click();
    await expect(sheet).toHaveCount(0);
  } finally {
    await recordNumbers(testInfo, numbers);
    await alice.close();
  }
});

// The phone's opened item: the card's body starts within 92 px of the screen's top, an urgent
// question's too, and at most one strip of 44 px holds still, top and foot together. The strip
// slides away as the item scrolls down, so nothing holds still then, and comes back as it scrolls
// up. The arrows step through the rows in the list's order, and the card's own frame head holds
// the item's controls. The numbers are read first, before any check of the design.
// SLOW(>=2s): two questions and a thread seeded, then three opened items, two scrolls and the
// arrows through all three.
test("on a phone an opened item's card body starts within 92 px of the top, under one strip of 44 px that slides away on scroll @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  try {
    const page = await openPhoneInbox(alice);
    const view = readingView(page);

    await selectRow(page, seed.shortId);
    const shortCard = view.getByTestId(`ask-${seed.shortId}`);
    const shortWords = shortCard.getByText(seed.shortQuestion);
    await expect(shortWords).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("phone-inbox-question.png") });
    const opened = await screenNumbers(shortWords, ITEM_SCROLLER, PHONE_SCREEN.height);
    numbers.questionTop = opened.wordsTop;
    numbers.heldStill = opened.heldStill;
    // The card's words start just under its head: the strip, the head's one line and the
    // design's 12 px step are all that stands over them (Verification v25).
    const shortBody = await bodyUnderHead(shortCard);
    numbers.questionBodyTop = shortBody.top;
    numbers.questionBodyUnderHead = shortBody.gap;
    expect.soft(shortBody.gap).toBeLessThanOrEqual(ITEM_HEAD_GAP);
    expect.soft(shortBody.top).toBeLessThanOrEqual(PHONE_ASK_BODY_TOP);
    expect.soft(numbers.heldStill).toBeLessThanOrEqual(FROZEN_AT_MOST);
    await expect(page.getByRole("heading", { exact: true, level: 1, name: "Inbox" })).toHaveCount(
      0
    );
    await expect(view.getByRole("checkbox", { name: /^Select / })).toHaveCount(0);
    await assertPageFits(page);

    // An urgent question's content starts as high, and its urgency is a word in the card's own
    // actions line under the question - "High", as the design writes each urgency (design v7,
    // Part 2, 9.2 row 1): on a phone the card draws its own actions rather than the strip above
    // it (c-fixes row 3), so the strip holds the kind, the title and the item's place alone.
    await selectRow(page, seed.longId);
    const longCard = view.getByTestId(`ask-${seed.longId}`);
    const longWords = longCard.getByText(seed.longFirstLine);
    await expect(longWords).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("phone-inbox-urgent-question.png") });
    numbers.urgentQuestionTop = (
      await screenNumbers(longWords, ITEM_SCROLLER, PHONE_SCREEN.height)
    ).wordsTop;
    const urgentBody = await bodyUnderHead(longCard);
    numbers.urgentQuestionBodyTop = urgentBody.top;
    expect.soft(urgentBody.gap).toBeLessThanOrEqual(ITEM_HEAD_GAP);
    expect.soft(urgentBody.top).toBeLessThanOrEqual(PHONE_ASK_BODY_TOP);
    await expect(longCard.locator("[data-ask-card-actions] [data-ask-urgency]")).toHaveText("High");
    const strip = view.locator("[data-inbox-reading-bar]");
    await expect(strip).toBeVisible();
    await expect(strip).not.toContainText("HIGH");
    await expect(longCard).toHaveAccessibleName("Urgency: High");
    const stripEdges = await edges(strip);
    numbers.stripHeight = stripEdges.bottom - stripEdges.top;
    expect(numbers.stripHeight).toBeLessThanOrEqual(FROZEN_AT_MOST);

    // Down, the strip slides away and nothing of the screen holds still; up, it comes back. The
    // view hides the strip only after a real reader input in the body (`READER_MOVES`), so a tap
    // on the question arms it on both phone engines (mobile WebKit has no `mouse.wheel`), and
    // scrolling the pane's scroller exercises the real displacement, hide, and reverse reveal
    // (`inbox/PhoneReadingView.tsx`).
    const scroller = paneScroller(page);
    await longWords.tap();
    const scrolledDown = await scroller.evaluate((element) => {
      const before = element.scrollTop;
      element.scrollBy(0, 400);
      return element.scrollTop - before;
    });
    expect(scrolledDown).toBeGreaterThan(FROZEN_AT_MOST);
    await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
    await expect.poll(async () => (await edges(strip)).bottom).toBeLessThanOrEqual(0);
    numbers.heldStillScrolledDown = (
      await screenNumbers(view, ITEM_SCROLLER, PHONE_SCREEN.height)
    ).heldStill;
    expect(numbers.heldStillScrolledDown).toBe(0);
    await page.screenshot({ path: testInfo.outputPath("phone-inbox-scrolled-down.png") });
    const scrolledUp = await scroller.evaluate((element) => {
      const before = element.scrollTop;
      element.scrollBy(0, -120);
      return before - element.scrollTop;
    });
    expect(scrolledUp).toBeGreaterThan(4);
    await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
    await expect.poll(async () => (await edges(strip)).top).toBe(0);

    // The arrows step through the rows in the order the list draws them, each in place.
    const order = await drawnIds(page);
    const next = strip.getByRole("button", { exact: true, name: "Next item" });
    const previous = strip.getByRole("button", { exact: true, name: "Previous item" });
    for (const id of order.slice(order.indexOf(seed.longId) + 1)) {
      await next.click();
      await expect(view).toHaveAttribute("data-inbox-reading-row", id);
    }
    await expect(next).toBeDisabled();
    for (const id of order.slice(0, -1).reverse()) {
      await previous.click();
      await expect(view).toHaveAttribute("data-inbox-reading-row", id);
    }
    await expect(previous).toBeDisabled();

    // A thread's controls stand in its card's frame head, over the thread (10.3 row 1).
    await selectRow(page, seed.thread);
    await page.screenshot({ path: testInfo.outputPath("phone-inbox-thread.png") });
    const controls = await headControls(page);
    await expect(controls.locator(`[data-inbox-dismiss="${seed.thread}"]`)).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("phone-inbox-thread-more.png") });
  } finally {
    await recordNumbers(testInfo, numbers);
    await alice.close();
  }
});

// The phone's opened item with the keyboard up: at most one strip of 44 px holds still, the
// card's body starts within 56 px of the top, and the question and answer box stay above the
// keyboard. The numbers are read before the limits are checked.
// SLOW(>=2s): two questions and a thread seeded, then one item opened and typed in.
test("on a phone with the keyboard up an opened item holds at most 44 px still and keeps its question and box above the keyboard @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  try {
    const page = await openPhoneInbox(alice);
    await selectRow(page, seed.shortId);
    const card = readingView(page).getByTestId(`ask-${seed.shortId}`);
    const box = card.getByRole("textbox", { name: "Your answer" });
    await expect(box).toBeVisible();

    const above = PHONE_SCREEN.height - PHONE_KEYBOARD;
    await keyboardFollowsFocus(page, above);
    await box.click();
    await box.pressSequentially("Hold it for the audit.");
    await expect.poll(async () => (await edges(box)).bottom).toBeLessThanOrEqual(above);
    await page.screenshot({
      clip: { height: above, width: PHONE_SCREEN.width, x: 0, y: 0 },
      path: testInfo.outputPath("phone-inbox-keyboard.png"),
    });
    const words = card.getByText(seed.shortQuestion);
    const typing = await screenNumbers(words, ITEM_SCROLLER, above);
    numbers.visibleHeight = above;
    numbers.heldStill = typing.heldStill;
    numbers.questionTop = typing.wordsTop;
    numbers.questionBottom = (await edges(words)).bottom;
    numbers.boxBottom = (await edges(box)).bottom;
    expect.soft(numbers.heldStill).toBeLessThanOrEqual(FROZEN_AT_MOST);
    expect.soft(numbers.questionTop).toBeGreaterThanOrEqual(numbers.heldStill);
    const openedBody = await bodyUnderHead(card);
    numbers.questionBodyTop = openedBody.top;
    expect.soft(openedBody.gap).toBeLessThanOrEqual(ITEM_HEAD_GAP);
    expect.soft(openedBody.top).toBeLessThanOrEqual(PHONE_ASK_BODY_TOP);
    expect.soft(numbers.questionBottom).toBeLessThanOrEqual(above);
    expect.soft(numbers.boxBottom).toBeLessThanOrEqual(above);
  } finally {
    await recordNumbers(testInfo, numbers);
    await alice.close();
  }
});

// The shell draws no bar of its own over the phone's Inbox, whose own bar holds the control that
// opens the navigation. While the Inbox's read is out, and once it has failed, that bar is not
// drawn, so the shell keeps its own: the navigation is one tap away whatever the Inbox's state.
test("on a phone the navigation is one tap away while the Inbox loads and after its read fails @phone @phone-only", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await phonePage(alice);
    const failing = Promise.withResolvers<void>();
    await page.route(INBOX_READ, async (route) => {
      await failing.promise;
      await route.fulfill({
        body: JSON.stringify({ code: "INTERNAL", error: "The Inbox is down." }),
        contentType: "application/json",
        status: 500,
      });
    });
    await page.goto("/");
    const navigation = page.getByRole("button", { name: /^(Menu|Open navigation)$/ });
    await expect(page.getByLabel("Loading your inbox")).toBeVisible();
    await expect(navigation).toBeVisible();

    failing.resolve();
    await expect(page.getByText("Could not load your inbox.")).toBeVisible();
    await expect(navigation).toBeVisible();
    await navigation.click();
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

// An address-narrowed list counts the filters on Inbox options while it is closed. No chip stands
// under the bar, and none in the sheet either: each narrowing stands in its own field there (the
// panels design, F14). Taking them off there leaves the search text alone.
test("on a phone a narrowed Inbox counts its filters on Inbox options and shows each in its field @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(
      alice,
      `/?agent=${session.actor.id}&assignee=everyone&type=question&q=replay`,
      1
    );
    const rows = page.locator("[data-inbox-row]");
    await expect(inboxRow(page, seed.longId)).toBeVisible();
    const options = page.getByRole("button", { exact: true, name: "Inbox options" });
    await expect(options).toHaveAttribute("aria-expanded", "false");
    await expect(options).toHaveAccessibleDescription("3 active filters");
    await expect(control(page, CONTROL.chip)).toHaveCount(0);
    const clear = page.getByRole("button", { exact: true, name: "Clear filters" });
    await expect(clear).toHaveCount(0);
    const panel = await openFilterFields(page);
    // The agent's row with its ×, Type reading Question and Assignee Everyone, and Clear filters
    // at the foot of the fields (F12), where the bar draws none on a phone.
    await expect(control(panel, CONTROL.chip)).toHaveCount(0);
    await expect(panel.locator("[data-inbox-agent-row]")).toBeVisible();
    const type = panel.getByRole("button", { exact: true, name: "Filter by type" });
    await expect(type).toContainText("Question");
    await expect(assigneeValue(page)).toHaveText("Everyone");
    await expect(panel.getByRole("button", { exact: true, name: "Clear filters" })).toHaveCount(1);

    // Type is unticked in its field; the agent goes by its row's ×, and the sheet stays open;
    // Clear filters takes the assignee back to the reader's own, and goes with the last narrowing.
    await type.click();
    await page
      .getByRole("listbox", { name: "Type options" })
      .getByRole("option", { name: /^Question,/ })
      .click();
    await expect(type).toContainText("Any");
    await panel.getByRole("button", { exact: true, name: "Remove agent filter" }).click();
    await expect(page).not.toHaveURL(/[?&]agent=/);
    await expect(panel.locator("[data-inbox-agent-row]")).toHaveCount(0);
    await panel.getByRole("button", { exact: true, name: "Clear filters" }).click();
    await expect(assigneeValue(page)).toHaveText("You");
    await expect(clear).toHaveCount(0);
    // The Type choices stay open through both removals. Close that field, then the sheet.
    const choices = page.getByRole("listbox", { name: "Type options" });
    await expect(choices).toBeVisible();
    await type.click();
    await expect(choices).toHaveCount(0);
    await expect(panel).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
    await hidePhoneOptions(page);
    await expect(options).toHaveAccessibleDescription("");
    await expect(control(page, CONTROL.chip)).toHaveCount(0);
    await expect(rows).toHaveCount(2);
    await expect(inboxRow(page, seed.thread)).toBeVisible();
    await expect(inboxSearchBox(page)).toHaveValue("replay");
    const address = new URL(page.url()).searchParams;
    expect([...address.keys()]).toEqual(["q"]);
    expect(address.get("q")).toBe("replay");
  } finally {
    await alice.close();
  }
});

// A search the address brings opens the bar's box. Emptying it keeps the box, with the focus in
// it, so a phone's keyboard stays up and the next keys are typed rather than read as the Inbox's
// own keys; only Close search shuts it.
test("on a phone emptying a search the address brought keeps the search box open with the focus in it @phone @phone-only", async ({
  browser,
}) => {
  await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/?q=lease", 1);
    const box = inboxSearchBox(page);
    await expect(box).toHaveValue("lease");
    await box.click();
    await box.fill("");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    await expect(box).toBeFocused();
    await page.keyboard.type("replay");
    await expect(box).toHaveValue("replay");

    await page
      .locator("[data-inbox-phone-bar]")
      .getByRole("button", { exact: true, name: "Close search" })
      .click();
    await expect(box).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// The strip comes before the item, so the focus and a screen reader reach Back and the arrows
// first: Shift+Tab from the item's scroller, where opening a row leaves the focus, lands on the
// strip's last control. With the strip slid away, the focus brings it back and keeps it there.
// The view draws no More: its panel would hold nothing, since the card's own frame head carries
// every control of the item (the design's Part 2, 9.4; step 9's review, fix 5).
// SLOW(>=2s): two questions and a thread seeded, then one item scrolled and walked by key.
test("on a phone an opened item's strip comes first in the focus order and stays while its control holds the focus @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    await selectRow(page, seed.longId);
    const view = readingView(page);
    const strip = view.locator("[data-inbox-reading-bar]");
    await expect(strip, "the opened item's strip").toBeVisible();
    await expect(
      strip.getByRole("button", { exact: true, name: "More" }),
      "the strip draws a More"
    ).toHaveCount(0);
    const last = strip.getByRole("button", { exact: true, name: "Next item" });
    await expect(paneScroller(page)).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(last).toBeFocused();

    // Slid away under a scroll, the strip comes back for the focus and stays while it holds it:
    // the view brings it back on `focus-within`, by its own place rather than by the mark it
    // carries while a scroll has hidden it (`inbox/PhoneReadingView.tsx`).
    await paneScroller(page).evaluate((scroller) => scroller.scrollBy(0, 400));
    await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
    await last.focus();
    await expect.poll(async () => (await edges(strip)).top).toBe(0);
  } finally {
    await alice.close();
  }
});

// The Inbox's keys reach what they name on a phone: `f` opens the bar's search with the focus in
// it, and `h`, from a question's row or from its opened item, puts the focus on the question's
// Snooze, in the card's own frame head, on the screen. The title's "opens More" is from when the
// reading view's More held that Snooze; the view draws no More now.
// SLOW(>=2s): two questions and a thread seeded, then the keys from the list and the item.
test("on a phone f opens the search and h opens More at the question's Snooze @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    await page.locator("body").focus();
    await page.keyboard.press("f");
    await expect(inboxSearchBox(page)).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(inboxSearchBox(page)).not.toBeFocused();

    const view = readingView(page);
    const snooze = view.locator("[data-inbox-snooze]");
    // From the question's row: its item opens at its Snooze.
    await inboxRow(page, seed.shortId).focus();
    await page.keyboard.press("h");
    await expect(view).toHaveAttribute("data-inbox-reading-row", seed.shortId);
    await expect(snooze).toBeFocused();
    await expect(snooze).toBeVisible();

    // From the opened item: the same Snooze.
    await backToList(page);
    await selectRow(page, seed.longId);
    await expect(paneScroller(page)).toBeFocused();
    await page.keyboard.press("h");
    await expect(snooze).toBeFocused();
    await expect(snooze).toBeVisible();
  } finally {
    await alice.close();
  }
});

// The search bar `$mod+k` opened under an open panel of the item lost its first Escape to that
// panel and stayed open. The bar opening from outside closes every shared panel first - a
// Snooze's list among them - and its own Escape then closes the bar alone, with the focus back
// on the control the list belongs to, not on the body. The item's controls are the card's own
// frame head now, and the view draws no More for a panel that would hold nothing (the design's
// Part 2, 9.4; step 9's review, fix 5), so the head's Snooze is where the panel stands.
// SLOW(>=2s): a question seeded, then its Snooze opened twice under the bar's key.
test("on a phone the search bar's key over an open Snooze list closes the list first, and the bar's Escape closes the bar alone with the focus on Snooze @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Lease handover" });
  const ask = await createAsk(issue.key, { question: "Ship the handover?" }, session);
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/", 1);
    await selectRow(page, ask.id);
    const strip = readingView(page).locator("[data-inbox-reading-bar]");
    await expect(strip, "the opened item's strip").toBeVisible();
    await expect(
      strip.getByRole("button", { exact: true, name: "More" }),
      "the strip draws a More"
    ).toHaveCount(0);
    const snooze = readingView(page).locator("[data-inbox-snooze]");
    const list = page.getByRole("listbox", { name: /^Snooze .* options$/ });
    const bar = page.getByRole("dialog", { name: "Search" });
    const mod = await modKey(page);
    for (const from of ["the head's Snooze", "a Snooze's open list"] as const) {
      if (from === "the head's Snooze") {
        await snooze.focus();
      } else {
        await snooze.click();
        await expect(list).toBeVisible();
      }
      await page.keyboard.press(`${mod}+k`);
      await expect(bar).toBeVisible();
      await expect(
        list,
        `from ${from}: the bar opened and left the list open under it`
      ).toHaveCount(0);

      await page.keyboard.press("Escape");
      await expect(bar, `from ${from}: the bar's Escape left the bar open`).toHaveCount(0);
      await expect(
        snooze,
        `from ${from}: the bar's Escape left the focus off Snooze`
      ).toBeFocused();
    }
  } finally {
    await alice.close();
  }
});

// An open approval request asked of the reader is answered in the card, with one note box: the
// chip carries no actions while a document of the request waits (`ApprovalState`'s
// `showActions`; step 9's review, fix 6), so Request changes is the card's own answer control
// and the reason it needs is that one box (`ask-body/AskBody.tsx`'s `approvalActions`), not a
// dialog over the item. The press asks for the reason with the focus in it, the form's own
// Cancel takes the reason back and leaves the item open, and the reason sent answers the
// request: the chip no longer says the request awaits this reader.
// SLOW(>=2s): a document's approval requested, then its item's Request changes pressed.
test("on a phone Request changes in the card asks for its reason, which Cancel takes back and the send answers the request with @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
  const requested = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/", 1);
    await selectRow(page, requested.ask.id);
    const card = readingView(page).locator("[data-ask-card]").first();
    const request = card.getByRole("button", { exact: true, name: "Request changes" });
    await request.click();
    const reason = card.getByLabel("Reason (required)");
    await expect(reason, "Request changes asked for no reason").toBeFocused();

    await card.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(reason, "Cancel left the reason asked for").toHaveCount(0);
    await expect(card, "Cancel closed the item under it").toBeVisible();

    await request.click();
    await reason.fill("Needs another pass");
    await card.getByRole("button", { exact: true, name: "Send request for changes" }).click();
    await expect(reason, "the sent request left its reason asked for").toHaveCount(0);
    await expect(
      card.getByRole("button", { name: /^Awaiting approval/ }),
      "the request still awaits this reader after the changes were asked for"
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// The approval chip opens its dialog over the item, and Request changes opens the card's own
// note box: an open request asked of the reader is answered in the card, so the chip carries no
// actions and Request changes is the card's answer control (`ApprovalState`'s `showActions`;
// step 9's review, fix 6). Safari focuses no button a pointer presses, so the focus stayed where
// it was as either opened: the chip's dialog gave it back to nowhere rather than to the chip,
// and Request changes left it off the reason it asks for. Each control takes the focus to what
// it opens - the chip's dialog, which its Escape hands back to the chip, and the card's reason
// box, which Cancel takes back. The row presses each as Safari does, its mousedown taking no
// focus. Both stand in the request's own card (`ApprovalState`; the design's Part 2, 9.4 and
// 9.6 row 4).
// SLOW(>=2s): a document's approval requested, then the chip's dialog and the card's note box
// opened from it and closed.
test("on a phone the approval chip and Request changes, pressed as Safari presses them, take the focus to what each opens @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
  const requested = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/", 1);
    await selectRow(page, requested.ask.id);
    const card = readingView(page).locator("[data-ask-card]").first();
    // The chip first: its Escape leaves the focus on the chip, where Request changes' own press
    // must still move it.
    const chip = card.getByRole("button", { name: /^Awaiting approval/ });
    await chip.evaluate((button) =>
      button.addEventListener("mousedown", (event) => event.preventDefault())
    );
    await chip.click();
    const reviews = page.getByRole("dialog", { name: "Reviews" });
    await expect(reviews).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(reviews).toHaveCount(0);
    await expect(chip, "Reviews' Escape left the focus off the chip that opened it").toBeFocused();

    const request = card.getByRole("button", { exact: true, name: "Request changes" });
    await request.evaluate((button) =>
      button.addEventListener("mousedown", (event) => event.preventDefault())
    );
    await request.click();
    const reason = card.getByLabel("Reason (required)");
    await expect(reason, "Request changes asked for no reason").toBeFocused();
    await card.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(reason, "Cancel left the reason asked for").toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// A row held in its opened view past the list - the reader is typing an answer when the server
// takes the question away - stands where it stood: the arrows are enabled exactly where a step
// moves. Held as the last row, it has no next row, and its previous row is the one above it.
// SLOW(>=2s): two questions and a thread seeded, then one answer typed and its question withdrawn.
test("on a phone a question withdrawn while the reader answers it keeps its place: no next item after the last row @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    const order = await drawnIds(page);
    const last = order[order.length - 1] ?? "";
    expect([seed.shortId, seed.longId]).toContain(last);

    await selectRow(page, last);
    const view = readingView(page);
    const card = view.getByTestId(`ask-${last}`);
    await card.locator("[data-ask-answer]").fill("Only on a cold start.");
    await resolveAsk(last, { kind: "retracted", reason: "Answered on another issue." }, session);
    // The state stands once, in the card's head (CR-1, CR-3).
    await expect(view.locator(`[data-ask-card="${last}"] [data-ask-state]`)).toBeVisible();
    await expect(view).toHaveAttribute("data-inbox-reading-row", last);

    const strip = view.locator("[data-inbox-reading-bar]");
    await expect(strip.getByRole("button", { exact: true, name: "Next item" })).toBeDisabled();
    const previous = strip.getByRole("button", { exact: true, name: "Previous item" });
    await expect(previous).toBeEnabled();
    await previous.click();
    await expect(view).toHaveAttribute("data-inbox-reading-row", order[order.length - 2] ?? "");
  } finally {
    await alice.close();
  }
});

test("removing the agent while Type is open keeps the Filter usable and every row at its height @phone", async ({
  page,
}) => {
  const seed = await seedPhoneInbox();
  for (const width of test.info().project.name === "iphone" ? [390] : [1440, 390]) {
    await page.setViewportSize({ height: 844, width });
    await page.goto(`/?agent=${session.actor.id}&assignee=everyone&type=question&q=replay`);
    await expect(inboxRow(page, seed.longId)).toBeVisible();
    const panel = await openFilterFields(page);
    const type = panel.getByRole("button", { exact: true, name: "Filter by type" });
    await type.click();
    const choices = page.getByRole("listbox", { name: "Type options" });
    const question = choices.getByRole("option", { name: /^Question,/ });
    await expect(question, `${width}px: Type options, shown once Type is pressed`).toBeVisible();
    await question.click();
    await expect(type).toContainText("Any");
    await expect(choices).toBeVisible();
    await panel.getByRole("button", { exact: true, name: "Remove agent filter" }).click();
    await expect(page).not.toHaveURL(/[?&]agent=/);
    await expect(panel.locator("[data-inbox-agent-row]")).toHaveCount(0);
    await expect(choices).toBeVisible();
    await expect(choices.getByRole("option")).toHaveCount(Object.keys(TYPE_LABELS).length);
    const height = await page.evaluate(() => (matchMedia("(pointer: coarse)").matches ? 36 : 28));
    // The agent filter's rows were waited out above, and every other Filter row was drawn with
    // the panel, so the set of rows this loop walks no longer changes.
    for (const row of await panel.locator("[data-field-row]").all()) {
      await expect
        .poll(() => row.evaluate((node) => node.getBoundingClientRect().height), {
          message: `${width}px: a Filter row shrank when the agent was removed`,
        })
        .toBeCloseTo(height, 1);
    }
    await panel.getByRole("button", { exact: true, name: "Clear filters" }).click();
    await expect(assigneeValue(page)).toHaveText("You");
    await expect(page.getByText("Something went wrong in this page.")).toHaveCount(0);
    await type.click();
    await expect(choices).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
    await expect(inboxSearchBox(page)).toHaveValue("replay");
    await expect(inboxRow(page, seed.thread)).toBeVisible();
  }
});

/** A short phone window: a phone 360 px wide held sideways, 640 by 360, with its page zoomed to
 *  200%, leaves 320 by 180 CSS px. There an opened question's card, whose frame head holds the
 *  item's controls, runs past the reading view's one scroller under the strip. */
const SHORT_PHONE_SCREEN = { height: 180, width: 320 };

// @firefox: the engine makes a box that scrolls a Tab stop of its own,
// holding controls or not. On a phone an opened item's head controls stand in its card's frame
// head, inside the reading view's one scroller, which scrolls once the card runs past it on a
// short screen. The view draws no More, whose panel would hold nothing (the design's Part 2,
// 9.4): the head's "⋯" menu holds Open page and the copy controls instead. The row walks every
// Tab stop with that menu open, so the walk reads both boxes the item's controls can scroll in:
// the scroller and the menu's panel.
// SLOW(>=2s): two questions and a thread seeded, one item opened at a short phone's window, its
// head's "⋯" menu opened and every Tab stop of the page walked.
test("an opened phone Inbox item taller than a short screen makes no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    await page.setViewportSize(SHORT_PHONE_SCREEN);
    await selectRow(page, seed.shortId);
    const controls = await headControls(page);
    const strip = readingView(page).locator("[data-inbox-reading-bar]");
    await expect(strip, "the opened item's strip").toBeVisible();
    await expect(
      strip.getByRole("button", { exact: true, name: "More" }),
      "the strip draws a More"
    ).toHaveCount(0);
    await expect(
      paneScroller(page).locator("[data-ask-card-head]").first(),
      "the reading view's scroller does not hold the card's head"
    ).toBeVisible();
    await expectRunsPast(paneScroller(page), "the reading view's scroller at 320 by 180", {
      axis: "y",
    });

    // The menu is opened before the walk and read open after it, so the walk crosses its panel.
    await openPageControl(page);
    const more = controls.locator("[data-ask-more]").first();
    const menu = controls.locator("[data-ask-more-menu]").first();
    await expect(more, "the head's ⋯ menu did not open").toHaveAttribute("aria-expanded", "true");
    await expect(
      menu.getByRole("link", { exact: true, name: "Open page" }),
      "the open menu does not show Open page"
    ).toBeVisible();
    const stops = await walkTabStops(page, { bound: 300 });
    await expect(more, "the menu shut in the Tab walk").toHaveAttribute("aria-expanded", "true");
    expectNoUnnamedScrollStop({ "phone Inbox item at 320 by 180": stops });
  } finally {
    await alice.close();
  }
});

// While a row is marked, the selection bar stands in the opened item's strip's place and holds the
// item's controls. Another session withdraws the marked question through the server's API, with
// no press or key of the reader's live: the selection empties, and the bar goes with the item's
// Back that held the focus, as the strip comes back with its own. That going is no act of the
// reader's, so the focus stays on the page's body and nothing scrolls, as
// `components/focus-place.ts` answers every such loss. The question marked is not the one opened,
// whose going would close the view.
// SLOW(>=2s): two questions and a thread seeded, one marked and another opened, then a withdrawal.
test("on a phone a marked question another session withdraws takes the selection bar from the focus on its Back, and the focus stays on the body with nothing scrolled @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await inboxRow(page, seed.shortId).getByRole("checkbox").check();
    await expect(bar).toContainText("1 selected");
    await selectRow(page, seed.longId);
    await expect(readingView(page).locator("[data-inbox-reading-bar]")).toHaveCount(0);
    // Focused by the page's own call, not by a press: no press of the reader's is armed.
    const back = bar.getByRole("button", { exact: true, name: "Back to the Inbox list" });
    await back.focus();
    await expect(back).toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await resolveAsk(
      seed.shortId,
      { kind: "retracted", reason: "Answered on another issue." },
      session
    );
    await expect(inboxRow(page, seed.shortId)).toHaveCount(0);
    await expect(bar).toHaveCount(0);
    await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", seed.longId);
    await expect(
      readingView(page)
        .locator("[data-inbox-reading-bar]")
        .getByRole("button", { exact: true, name: "Back to the Inbox list" }),
      "the bar's going drew no strip with its Back"
    ).toBeVisible();
    await expectStillOnBody(page, offsets, before, "the selection bar went with the withdrawn row");
  } finally {
    await alice.close();
  }
});

// The page's own call puts the focus on the open question's Back, and another session withdraws
// that question: the list comes back saying the item left, with the focus on the body and the list
// and the window where they stood before the question was opened (`components/focus-place.ts`'s
// doc has the rule).
// SLOW(>=2s): two questions and a thread seeded, one opened, then its withdrawal.
test("on a phone an open question another session withdraws brings the list back with the focus on the body and nothing scrolled @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    // Read with the list drawn, so the boxes held are the list's and the window, which the view's
    // going brings back.
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    await selectRow(page, seed.shortId);
    // Focused by the page's own call, not by a press: no press of the reader's is armed.
    const back = readingView(page)
      .locator("[data-inbox-reading-bar]")
      .getByRole("button", { exact: true, name: "Back to the Inbox list" });
    await back.focus();
    await expect(back).toBeFocused();

    await resolveAsk(
      seed.shortId,
      { kind: "retracted", reason: "Answered on another issue." },
      session
    );
    await expect(readingView(page)).toHaveCount(0);
    await expect(page.getByText("This item left your Inbox.")).toBeVisible();
    await expect(inboxRow(page, seed.shortId)).toHaveCount(0);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
    await expectStillOnBody(page, offsets, before, "the open question's view went with it");
  } finally {
    await alice.close();
  }
});
