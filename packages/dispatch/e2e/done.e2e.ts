/** @stack real Done, the Inbox's one view of the threads a person dismissed and the asks they
 * answered (dispatch://INFRA-8121/spec, R1 to R4), read against a real server: its rows, its
 * reading pane and card, the token mark and the Answered by filter, Agree, Change answer, the
 * Assignee filter's members, and the census of what main's Dismissed view and Answered by you page
 * let a reader do.
 *
 * Three checks of dispatch://INFRA-8121/artifact/verification-md are rows here:
 *
 * - c-done-items: the rows titled `done items at <width>`, at 1440x900, 1024x900 (the split
 *   width, `SPLIT_WIDTH`), 768x1024 (the phone layout) and, in `iphone`, 390x844.
 * - c-done-members: the rows titled `done members at <width>`, at 1440x900 and 390x844.
 * - c-nothing-lost: the census row, at 1440x900.
 *
 * Every row's first assertion is the Done control in the Inbox's head, so the main control (this
 * file on the merge base, where Done does not exist) fails there and nowhere earlier: the seeds
 * (`e2e/done-seed.ts`) and every helper this file imports exist on that commit too. A failure says
 * the width, the row and the assertion.
 */
import type { Frame } from "@playwright/test";

import { getAsk, listMyAnswers, listMyReplies } from "./api";
import {
  answerEvents,
  type Census,
  type DoneItems,
  HOLD,
  type Mark,
  marksOn,
  PROXY_SESSION,
  SHIP,
  seedCensus,
  seedDoneItems,
  seedDoneMembers,
} from "./done-seed";
import { frameAndTask } from "./focus";
import { drawer, peekTrigger } from "./inbox-drawer";
import {
  closeAssigneeFilter,
  hidePhoneOptions,
  inboxSearchBox,
  openAssigneeFilter,
  pickAssignee,
  searchInbox,
  showPhoneOptions,
} from "./inbox-filter";
import {
  backToList,
  centreRow,
  headControls,
  inboxList,
  inboxPane,
  listScrollTop,
  paneScroller,
  readingView,
  readingViewOf,
  selectRow,
} from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { drawnIds, openField } from "./inbox-view";
import { loadedDoneIds, showLoadedRow } from "./inbox-window";
import { hasReadingPane, isPhone, SPLIT_WIDTH } from "./reading-pane";
import { settledState, settledValue } from "./settled";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type TestInfo,
  test,
} from "./test";
import { asUser } from "./users";

/** A screen the rows run at. */
interface Size {
  readonly height: number;
  readonly width: number;
}

const WIDE: Size = { height: 900, width: 1440 };
/** The split width, from which the Inbox draws its reading column (`SPLIT_WIDTH`). */
const SPLIT: Size = { height: 900, width: SPLIT_WIDTH };
const TABLET: Size = { height: 1024, width: 768 };
/** A phone's whole screen: `iphone`'s own page is the 664 px a browser's bars leave of it. */
const PHONE: Size = { height: 844, width: 390 };

function sizeOf(size: Size): string {
  return `${size.width}x${size.height}`;
}

/** The Done words of the design (dispatch://INFRA-8121/artifact/done-design-md), written here
 *  and not imported, so a row reads what the page says rather than what the page says it says. */
const WORDS = {
  answered: "Answered",
  changed: "Answer changed",
  change: "Change answer",
  throughToken: "answered through your token",
  agentFilter: /^An agent, through your token/,
  approval: "An approval can't be changed",
  closed: "Closed, so it can't be changed",
  reopened: "Open again: answer it from the Inbox",
  replaced: "Changed since",
} as const;

/** The markers `ShortRowFrame`, the Inbox's own short row, sets on every row it draws: line one
 *  (Title) and line two (Marks). A row drawn by a component of Done's own carries neither. */
const ROW_MARKERS = ["data-inbox-row-head", "data-inbox-row-context"] as const;

/** alice's page at `size`, with any further context options a row needs. */
async function aliceAt(
  browser: Browser,
  size: Size,
  options: Parameters<Browser["newContext"]>[0] = {}
): Promise<{ context: BrowserContext; page: Page }> {
  const context = await asUser(browser, "alice", { viewport: size, ...options });
  const page = await context.newPage();
  await page.setViewportSize(size);
  return { context, page };
}

/** One row of the list, by the id it is drawn under (`data-inbox-row`). */
function row(page: Page, id: string): Locator {
  return inboxList(page).locator(`[data-inbox-row="${id}"]`);
}

const handledOf = (item: Locator) => item.locator("[data-done-handled]");
const agreeOf = (item: Locator) => item.locator("button[data-done-agree]");
const changeOf = (item: Locator) => item.locator("button[data-done-change]");
const reasonOf = (item: Locator) => item.locator("[data-done-unchangeable]");
const actLineOf = (item: Locator) => item.locator("[data-done-act-line]");
/** The time line two draws: for an answered ask, the reader's newest act on it. */
const actedOf = (item: Locator) => item.locator("[data-inbox-row-age] time");

/** The card an answered ask opens in the reading column, or in the reading view below the split
 *  width. */
function answerCard(page: Page, askId: string): Locator {
  return inboxPane(page).locator(`[data-answer-card="${askId}"]`);
}

/** The Done control where the Inbox's head draws it: in the page's one-row head from the split
 *  width, and in the phone layout first in the panel Inbox options opens. */
function doneControl(page: Page): Locator {
  return isPhone(page)
    ? page.getByRole("dialog", { name: "Inbox options" }).locator("[data-done-control]")
    : page.locator("[data-inbox-head] [data-done-control]");
}

/** Presses the Done control in the Inbox's head, and holds that the page then shows `shows`. */
async function pressDone(page: Page, at: string, shows: "done" | "inbox"): Promise<void> {
  await showPhoneOptions(page);
  const control = doneControl(page);
  await expect(control, `${at}: a control in the Inbox's head opens Done`).toBeVisible();
  await control.click();
  await expect(
    control,
    `${at}: the Done control is ${shows === "done" ? "pressed while Done" : "not pressed while the Inbox"} shows`
  ).toHaveAttribute("aria-pressed", shows === "done" ? "true" : "false");
  await expect
    .poll(() => new URL(page.url()).searchParams.get("show"), {
      message: `${at}: the address says ${shows === "done" ? "Done (?show=done)" : "the Inbox"}`,
    })
    .toBe(shows === "done" ? "done" : null);
  await hidePhoneOptions(page);
}

/** Below the split width, takes the reader from an open reading view back to the list; the
 *  view's strip slides away while the item is scrolled down, so it is brought back first. */
async function leaveReadingView(page: Page): Promise<void> {
  if (hasReadingPane(page)) return;
  const view = readingView(page);
  await expect(view).toBeVisible();
  if (isPhone(page)) {
    const strip = await settledState("the reading view's strip", [
      ["away", view.locator("[data-inbox-reading-bar][data-inbox-strip-hidden]")],
      ["shown", view.locator("[data-inbox-reading-bar]:not([data-inbox-strip-hidden])")],
    ]);
    if (strip === "away") {
      await paneScroller(page).evaluate((scroller) => scroller.scrollBy(0, -8));
      await expect(view.locator("[data-inbox-reading-bar]")).not.toHaveAttribute(
        "data-inbox-strip-hidden",
        ""
      );
    }
  }
  await backToList(page);
}

/** Puts the row in the reader's hand, the row Done's keys act on: from the split width the row
 *  the column shows, which a pick selects; below it the focused row. */
async function takeInHand(page: Page, id: string): Promise<void> {
  if (hasReadingPane(page)) {
    await selectRow(page, id);
    return;
  }
  await row(page, id).focus();
  await expect(row(page, id)).toBeFocused();
}

/** The ids the list draws, top to bottom, and where the box it scrolls in stands. */
async function listPlace(page: Page): Promise<{ order: string[]; scroll: number }> {
  return {
    order: await drawnIds(inboxList(page)),
    scroll: Math.round(await listScrollTop(page)),
  };
}

/** The time the row of `askId` draws as the reader's newest act on it, read before a save. */
async function actedBefore(page: Page, askId: string, what: string): Promise<string> {
  // Read before the save starts, when nothing in flight can move the row's drawn time.
  const at = await actedOf(row(page, askId)).getAttribute("datetime");
  if (at === null) throw new Error(`${what}: the row draws no time of the reader's last act`);
  return at;
}

/** Holds that a save on `askId` left the list at `before`, its place, scroll position and row
 *  order, once the list draws the answers read that holds the save: the row's time then moves off
 *  `acted`. Until then the list draws the read from before the save, which keeps every place
 *  whatever the save does, so a place read then passes for a save that moves the row. */
async function expectPlaceKept(
  page: Page,
  askId: string,
  before: { order: string[]; scroll: number },
  acted: string,
  what: string
): Promise<void> {
  await expect(
    actedOf(row(page, askId)),
    `${what}: after a save the list draws the answers read that holds it`
  ).not.toHaveAttribute("datetime", acted);
  await expect
    .poll(() => listPlace(page), {
      message: `${what}: after a save the list keeps its place, its scroll position and its row order (before: ${JSON.stringify(before)})`,
    })
    .toEqual(before);
}

/** Where a row's act line stands against its line two, read in one pass: under it, starting at
 *  the text's indent, Agree before Change answer, and which of the two the row carries
 *  (`both`, `agree`, `change` or `none`), so a row missing one fails where it should carry both. */
function placement(item: Locator) {
  return item.evaluate((node) => {
    const contextElement = node.querySelector("[data-inbox-row-context]");
    const context = contextElement?.getBoundingClientRect();
    const line = node.querySelector("[data-done-act-line]");
    const first = line?.firstElementChild?.getBoundingClientRect();
    if (context === undefined || contextElement == null || line === null || first === undefined)
      return "no act line";
    const textLeft = context.left + Number.parseFloat(getComputedStyle(contextElement).paddingLeft);
    const agree = line.querySelector("[data-done-agree]")?.getBoundingClientRect();
    const change = line.querySelector("[data-done-change]")?.getBoundingClientRect();
    const controls =
      agree !== undefined && change !== undefined
        ? "both"
        : agree !== undefined
          ? "agree"
          : change !== undefined
            ? "change"
            : "none";
    return {
      agreeFirst: agree === undefined || change === undefined || agree.left < change.left,
      atTextIndent: Math.abs(first.left - textLeft) <= 2,
      underLineTwo: line.getBoundingClientRect().top >= context.bottom - 1,
      controls,
    };
  });
}

/** Each page's loaded Done rows, as its last walk of the whole list read them (`walkDone`). A
 *  document load forgets them, since the list it draws is drawn anew. */
const walkedRows = new WeakMap<Page, readonly string[]>();

/** The pages whose loads `walkDone` already listens for. */
const watchedPages = new WeakSet<Page>();

/** Walks the whole loaded list once (`loadedDoneIds`, which fails on a gap, a duplicate id, a
 *  changed total or a scroll that cannot reach a row) and keeps its ids for `showDoneRow`. A row
 *  walks once for each state of the list: after each document load, on its first `showDoneRow`,
 *  and after each action that changes which rows the list holds, such as a filter. A pointer
 *  save keeps the page, so the row walks once after it to show the list still holds every loaded
 *  row once, in its order; so do the presses of Agree, which mark a row and keep the page, with
 *  one walk after the last of them. A pick, which changes no row of the list, walks nothing. Each
 *  walk is a step of the row, `walk Done's loaded list`, so the row's blob report counts its
 *  walks. */
async function walkDone(page: Page, expected?: number): Promise<string[]> {
  if (!watchedPages.has(page)) {
    watchedPages.add(page);
    page.on("load", () => walkedRows.delete(page));
  }
  const ids = await test.step("walk Done's loaded list", () => loadedDoneIds(page, expected));
  walkedRows.set(page, ids);
  return ids;
}

/** Bring one of the proven loaded rows into the window before operating on its own controls,
 *  from the list's last walk (`walkDone`). */
async function showDoneRow(page: Page, id: string): Promise<void> {
  await showLoadedRow(page, walkedRows.get(page) ?? (await walkDone(page)), id);
}

/** Counts the main frame's navigations away from the Inbox from now on: a Change answer that
 *  opened the ask's own page lands one here, a pushed `?item=` lands none. */
function watchPagesLeft(page: Page): string[] {
  const left: string[] = [];
  page.on("framenavigated", (frame: Frame) => {
    if (frame === page.mainFrame() && new URL(frame.url()).pathname !== "/") left.push(frame.url());
  });
  return left;
}

/** The change form Change answer opened for `askId`, in the Inbox: the card's change mode,
 *  seeded with the current answer, `current`, with no page between. */
async function expectChangeForm(
  page: Page,
  left: readonly string[],
  askId: string,
  what: string,
  current: string = SHIP
): Promise<Locator> {
  const card = answerCard(page, askId);
  await expect(
    card.getByRole("button", { exact: true, name: "Save answer" }),
    `${what}: Change answer opens its form in the Inbox, with no page between`
  ).toBeVisible();
  expect(left, `${what}: Change answer opens its form with no page between`).toEqual([]);
  expect(new URL(page.url()).pathname, `${what}: the address stays the Inbox's`).toBe("/");
  await expect(
    card.getByRole("radio", { exact: true, name: current }),
    `${what}: the change form holds the current answer`
  ).toBeChecked();
  return card;
}

/** Saves `label` in the change form open on `card`, and waits for the form to close. */
async function saveChange(card: Locator, label: string): Promise<void> {
  await card.getByRole("radio", { exact: true, name: label }).check();
  await card.getByRole("button", { exact: true, name: "Save answer" }).click();
  await expect(card.getByRole("button", { exact: true, name: "Save answer" })).toHaveCount(0);
}

/** What `GET /api/v1/me/agreements` holds for `askId`, read until it holds `want`. */
async function expectMarks(askId: string, want: readonly Mark[], message: string): Promise<void> {
  await expect.poll(() => marksOn(askId), { message }).toEqual(want);
}

// SLOW(>=2s): seven answered asks (one through a settled spec), two personal tokens, a dismissed
// thread and ten filler threads, then every claim of c-done-items read in one page at one width:
// two saves of Change answer, a reload and the Answered by filter.
async function doneItems(browser: Browser, size: Size): Promise<void> {
  test.setTimeout(240_000);
  const at = `done items at ${sizeOf(size)}`;
  const seed: DoneItems = await seedDoneItems();
  const name = (id: string) => seed.names.get(id) ?? "a filler thread";
  const { context, page } = await aliceAt(browser, size);
  try {
    await page.goto("/");
    // R1: one control in the Inbox's head opens the one view.
    await pressDone(page, at, "done");

    // The Inbox's own components, read off the Inbox: the question open again is an open
    // question there, drawn by the Inbox's short row, its card in the reading pane.
    await pressDone(page, at, "inbox");
    const openQuestion = row(page, seed.reopened);
    await expect(
      openQuestion,
      `${at}: the question open again is an open question of the Inbox`
    ).toBeVisible();
    for (const marker of ROW_MARKERS) {
      await expect(
        openQuestion.locator(`[${marker}]`),
        `${at}: the Inbox's own row carries ${marker}`
      ).toHaveCount(1);
    }
    await selectRow(page, seed.reopened);
    // AskCard marks itself `data-testid="ask-<id>"` whether it draws an open question or the
    // record of a settled one (`AskCard.tsx`), so that mark is the card's in both views.
    await expect(
      inboxPane(page).getByTestId(`ask-${seed.reopened}`),
      `${at}: the Inbox's reading pane draws the question with its card (AskCard)`
    ).toBeVisible();
    await leaveReadingView(page);
    await pressDone(page, at, "done");

    // Done lists every seeded item, even when its window does not draw all of them together.
    const drawn = await walkDone(page, 18);
    for (const [id, what] of seed.names) {
      await showDoneRow(page, id);
      await expect(row(page, id), `${at}: Done lists ${what}`).toBeVisible();
    }
    expect(
      drawn.length,
      `${at}: Done lists the eight seeded items and the ten filler threads`
    ).toBe(18);
    for (const id of drawn) {
      await showDoneRow(page, id);
      for (const marker of ROW_MARKERS) {
        await expect(
          row(page, id).locator(`[${marker}]`),
          `${at}: ${name(id)}: drawn by the Inbox's own row (${marker}): same components`
        ).toHaveCount(1);
      }
    }

    // R2: the approve-token answer's row says so and names the agent; no other row says it.
    await showDoneRow(page, seed.proxy);
    const tokenWords = row(page, seed.proxy).locator("[data-done-handled][data-done-token]");
    await expect(
      tokenWords,
      `${at}: the approve-token answer: its row says in words that it was answered through a token`
    ).toContainText(WORDS.throughToken);
    await expect(
      tokenWords,
      `${at}: the approve-token answer: its row names the agent that answered`
    ).toContainText(PROXY_SESSION.title);
    await expect
      .poll(
        async () =>
          (
            await inboxList(page)
              .locator("[data-inbox-row]")
              .filter({ hasText: WORDS.throughToken })
              .evaluateAll((nodes) =>
                nodes.map((node) => node.getAttribute("data-inbox-row") ?? "")
              )
          ).map(name),
        {
          message: `${at}: no row but the approve-token answer's says it was answered through a token`,
        }
      )
      .toEqual([seed.names.get(seed.proxy)]);
    await showDoneRow(page, seed.helper);
    await expect(
      handledOf(row(page, seed.helper)),
      `${at}: the token-without-approve answer: its row reads as the reader's own answer`
    ).toHaveText(WORDS.answered);

    // R2: Answered by, An agent, through your token, shows exactly that one row. Which rows a
    // filter keeps is the server's to decide, whatever the width, so it is read at 1440 px alone.
    if (size === WIDE) {
      const choices = await openField(page, "answered by");
      await choices.getByRole("option", { name: WORDS.agentFilter }).click();
      await page.keyboard.press("Escape");
      await expect(choices).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(page.getByRole("dialog", { name: /^Filters?$/ })).toHaveCount(0);
      await hidePhoneOptions(page);
      expect(
        (await walkDone(page, 1)).map(name),
        `${at}: Answered by: an agent shows exactly the approve-token answer's row`
      ).toEqual([seed.names.get(seed.proxy)]);
      const again = await openField(page, "answered by");
      await again.getByRole("option", { name: WORDS.agentFilter }).click();
      await page.keyboard.press("Escape");
      await expect(again).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(page.getByRole("dialog", { name: /^Filters?$/ })).toHaveCount(0);
      await hidePhoneOptions(page);
      expect(
        await walkDone(page, drawn.length),
        `${at}: with Answered by cleared, Done lists every row again, in its order`
      ).toEqual(drawn);
    }

    // R4: the rows that can change offer Change answer; the others say main's reason.
    for (const id of [seed.browser, seed.proxy, seed.helper, seed.changed]) {
      await showDoneRow(page, id);
      await expect(changeOf(row(page, id)), `${at}: ${name(id)}: offers Change answer`).toHaveText(
        WORDS.change
      );
      await expect(reasonOf(row(page, id)), `${at}: ${name(id)}: says no reason`).toHaveCount(0);
    }
    for (const [id, reason] of [
      [seed.approval, WORDS.approval],
      [seed.closed, WORDS.closed],
      [seed.reopened, WORDS.reopened],
    ] as const) {
      await showDoneRow(page, id);
      await expect(
        reasonOf(row(page, id)),
        `${at}: ${name(id)}: main's reason stands in Change answer's place`
      ).toHaveText(reason);
      await expect(
        changeOf(row(page, id)),
        `${at}: ${name(id)}: offers no Change answer`
      ).toHaveCount(0);
    }
    // R3: Agree stands only while the reader's newest answer is the ask's current one.
    for (const id of [seed.browser, seed.proxy, seed.helper, seed.changed, seed.approval]) {
      await showDoneRow(page, id);
      await expect(agreeOf(row(page, id)), `${at}: ${name(id)}: offers Agree`).toHaveCount(1);
    }
    for (const id of [seed.closed, seed.reopened]) {
      await showDoneRow(page, id);
      await expect(agreeOf(row(page, id)), `${at}: ${name(id)}: offers no Agree`).toHaveCount(0);
    }

    // The two controls stand where the design places them, and the view draws no other mark of
    // disagreement: an act line holds Agree and Change answer, or main's reason, and nothing else.
    const answered = [
      seed.browser,
      seed.proxy,
      seed.helper,
      seed.changed,
      seed.reopened,
      seed.closed,
      seed.approval,
    ];
    // Agree stands while the reader's newest answer is current; Change answer where Dispatch
    // changes it; main's reason in its place on the approval, the closed and the reopened question.
    const carries = (id: string) =>
      id === seed.approval ? "agree" : id === seed.closed || id === seed.reopened ? "none" : "both";
    for (const id of answered) {
      await showDoneRow(page, id);
      await expect
        .poll(() => placement(row(page, id)), {
          message: `${at}: ${name(id)}: Agree and Change answer stand on a third line, under line two at the text's indent, Agree first, and the row carries ${carries(id)}`,
        })
        .toEqual({
          agreeFirst: true,
          atTextIndent: true,
          controls: carries(id),
          underLineTwo: true,
        });
      await expect(
        actLineOf(row(page, id)).locator("button:not([data-done-agree]):not([data-done-change])"),
        `${at}: ${name(id)}: the act line draws no control but Agree and Change answer`
      ).toHaveCount(0);
    }
    await expect(
      inboxList(page).getByText(/disagree/i),
      `${at}: Done draws no mark of disagreement`
    ).toHaveCount(0);

    // R1 and R4: the replaced answer, in the record of the changed question's reading pane, which
    // is the Inbox's own pane holding the Inbox's own card.
    await showDoneRow(page, seed.changed);
    await selectRow(page, seed.changed);
    await expect(
      inboxPane(page).getByTestId("inbox-pane-scroller"),
      `${at}: the question whose answer was changed opens in the Inbox's own reading pane (PaneFrame): same components`
    ).toHaveCount(1);
    await expect(
      answerCard(page, seed.changed).getByTestId(`ask-${seed.changed}`),
      `${at}: the question whose answer was changed is drawn with the Inbox's own card (AskCard): same components`
    ).toBeVisible();
    const entries = inboxPane(page).locator(
      `[data-done-record] li[data-answer-row="${seed.changed}"][data-done-entry="answer"]`
    );
    await expect(
      entries,
      `${at}: the changed question's record lists both of the reader's answers`
    ).toHaveCount(2);
    await expect(
      entries.nth(1),
      `${at}: the replaced answer shows main's "${WORDS.replaced}"`
    ).toContainText(WORDS.replaced);
    await expect(entries.nth(0), `${at}: the changed question's current answer`).not.toContainText(
      WORDS.replaced
    );
    await leaveReadingView(page);
    // An answer replaced and then closed, and one replaced and then opened again: the replaced
    // answer still reads "Changed since", as main's Answered by you page drew it.
    for (const id of [seed.closed, seed.reopened]) {
      await showDoneRow(page, id);
      await selectRow(page, id);
      const record = inboxPane(page).locator(
        `[data-done-record] li[data-answer-row="${id}"][data-done-entry="answer"]`
      );
      await expect(record, `${at}: ${name(id)}: its record lists both answers`).toHaveCount(2);
      await expect(
        record.nth(1),
        `${at}: ${name(id)}: the replaced answer still shows main's "${WORDS.replaced}"`
      ).toContainText(WORDS.replaced);
      await leaveReadingView(page);
    }

    // R3: Agree on the browser answer, one press; the mark stands after a reload, the route
    // returns it on that answer's event id, and a second press takes it off. Then the keys.
    const [browserEvent] = await answerEvents(seed.browser);
    if (browserEvent === undefined) throw new Error("the browser answer has no event id");
    await showDoneRow(page, seed.browser);
    await centreRow(row(page, seed.browser));
    await expect(
      agreeOf(row(page, seed.browser)),
      `${at}: the browser answer: Agree is not pressed`
    ).toHaveAttribute("aria-pressed", "false");
    await agreeOf(row(page, seed.browser)).click();
    await expect(
      agreeOf(row(page, seed.browser)),
      `${at}: the browser answer: one press of Agree marks it`
    ).toHaveAttribute("aria-pressed", "true");
    await expectMarks(
      seed.browser,
      [{ change: null, current: true, event: browserEvent }],
      `${at}: the browser answer: the agree route returns the mark on that answer's event_id`
    );
    await page.reload();
    await showDoneRow(page, seed.browser);
    await expect(
      agreeOf(row(page, seed.browser)),
      `${at}: the browser answer: the mark stands after a reload`
    ).toHaveAttribute("aria-pressed", "true");
    await centreRow(row(page, seed.browser));
    await row(page, seed.browser).locator("a[data-inbox-key]").focus();
    await page.keyboard.press("Tab");
    await expect(
      agreeOf(row(page, seed.browser)),
      `${at}: the browser answer: Tab reaches Agree`
    ).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(
      agreeOf(row(page, seed.browser)),
      `${at}: the browser answer: a second press (Enter) takes the mark off`
    ).toHaveAttribute("aria-pressed", "false");
    await expectMarks(
      seed.browser,
      [],
      `${at}: the browser answer: the route holds no mark once it is off`
    );
    await takeInHand(page, seed.browser);
    await page.keyboard.press("a");
    await expect(
      agreeOf(row(page, seed.browser)),
      `${at}: the browser answer: the a key marks it`
    ).toHaveAttribute("aria-pressed", "true");
    await expectMarks(
      seed.browser,
      [{ change: null, current: true, event: browserEvent }],
      `${at}: the browser answer: the a key's mark is on that answer's event_id`
    );

    // R3 and R4 on the approve-token answer, by key: a, then r and a save. The row then draws
    // no mark, the route returns the old mark on the old answer followed by the change, and the
    // list keeps its place.
    const [proxyEvent] = await answerEvents(seed.proxy);
    if (proxyEvent === undefined) throw new Error("the approve-token answer has no event id");
    await showDoneRow(page, seed.proxy);
    await centreRow(row(page, seed.proxy));
    await takeInHand(page, seed.proxy);
    await page.keyboard.press("a");
    await expect(
      agreeOf(row(page, seed.proxy)),
      `${at}: the approve-token answer: the a key marks it`
    ).toHaveAttribute("aria-pressed", "true");
    await expectMarks(
      seed.proxy,
      [{ change: null, current: true, event: proxyEvent }],
      `${at}: the approve-token answer: the route returns the mark on that answer's event_id`
    );
    // The presses of Agree since the last load (Enter, then the a key on each answer) mark rows
    // and keep the page: walk again, so a press that changes the list's rows, their order or the
    // positions it announces fails here, as the walk after the pointer save does for that save.
    const beforeAgree = walkedRows.get(page) ?? [];
    expect(
      await walkDone(page, beforeAgree.length),
      `${at}: after the presses of Agree Done lists every loaded row once, in its order`
    ).toEqual(beforeAgree);
    await changeAndKeepPlace(page, seed, seed.proxy, proxyEvent, at, {
      prepare: () => takeInHand(page, seed.proxy),
      press: () => page.keyboard.press("r"),
    });

    // R3 and R4 on the browser answer, by Tab and Enter from Agree to Change answer.
    await changeAndKeepPlace(page, seed, seed.browser, browserEvent, at, {
      prepare: async () => {
        await agreeOf(row(page, seed.browser)).focus();
        await page.keyboard.press("Tab");
        await expect(
          changeOf(row(page, seed.browser)),
          `${at}: the browser answer: Tab reaches Change answer`
        ).toBeFocused();
      },
      press: () => page.keyboard.press("Enter"),
    });

    // R4 by the pointer, at every width: one click of Change answer on the question whose
    // answer was changed once, its current answer Hold saved back to Ship.
    await pointerChange(page, seed, seed.changed, at);
    // The pointer save keeps the page, so its walk is the one before the save: walk again, so a
    // save that drops or repeats a loaded row outside the window fails here.
    const beforeSave = walkedRows.get(page) ?? [];
    expect(
      await walkDone(page, beforeSave.length),
      `${at}: after the pointer save Done lists every loaded row once, in its order`
    ).toEqual(beforeSave);

    // After both changes the view still draws no mark of disagreement: the changed rows say
    // Answer changed, and their act lines hold Agree and Change answer alone.
    for (const id of [seed.proxy, seed.browser]) {
      await showDoneRow(page, id);
      await expect(
        actLineOf(row(page, id)).locator("button:not([data-done-agree]):not([data-done-change])"),
        `${at}: ${name(id)}: after the change the act line draws no other mark`
      ).toHaveCount(0);
    }
    await expect(
      inboxList(page).getByText(/disagree/i),
      `${at}: after the changes Done draws no mark of disagreement`
    ).toHaveCount(0);

    // R3: a read of the Agree marks that fails says so on the page.
    await page.route(
      (url) => url.pathname === "/api/v1/me/agreements",
      (route) => route.fulfill({ body: "{}", contentType: "application/json", status: 500 })
    );
    await page.reload();
    await expect(
      page.locator("[data-done-marks-failed]"),
      `${at}: a failed read of the Agree marks says so`
    ).toBeVisible();
  } finally {
    await context.close();
  }
}

/** Change answer on `askId`, opened by a key once `prepare` has put the row or the control in
 *  hand, saved as Hold: the form opens with no page between, the server holds the new answer,
 *  the list keeps its place, the row reads Answer changed with no mark, and the route returns
 *  the old mark on `oldEvent` followed by the change. */
async function changeAndKeepPlace(
  page: Page,
  seed: DoneItems,
  askId: string,
  oldEvent: number,
  at: string,
  keys: { readonly prepare: () => Promise<void>; readonly press: () => Promise<void> }
): Promise<void> {
  const what = `${at}: ${seed.names.get(askId)}`;
  await showDoneRow(page, askId);
  await centreRow(row(page, askId));
  await keys.prepare();
  const before = await settledValue(`${what}: the list's place`, () => listPlace(page));
  expect(
    before.scroll,
    `${what}: the list is scrolled when Change answer is pressed`
  ).toBeGreaterThan(0);
  const acted = await actedBefore(page, askId, what);
  const left = watchPagesLeft(page);
  await keys.press();
  const card = await expectChangeForm(page, left, askId, what);
  await saveChange(card, HOLD);
  await expect
    .poll(async () => (await getAsk(askId)).ask.answer?.selected, {
      message: `${what}: after a save the server holds the new answer`,
    })
    .toEqual([HOLD]);
  await leaveReadingView(page);
  await expectPlaceKept(page, askId, before, acted, what);
  await expect(handledOf(row(page, askId)), `${what}: the row reads Answer changed`).toHaveText(
    WORDS.changed
  );
  await expect(
    agreeOf(row(page, askId)),
    `${what}: after Agree and then Change answer the row draws no mark`
  ).toHaveAttribute("aria-pressed", "false");
  // The same from a fresh read of the marks: the page read them before the change, so only a
  // read after it shows where the server keeps the mark - on the answer, or on the ask.
  // Agree holds itself and draws no mark until the marks are read, so the check waits for the
  // page's own read of them first: before it, the control would pass whatever the server holds.
  const marksRead = page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === "/api/v1/me/agreements"
  );
  await page.reload();
  await showDoneRow(page, askId);
  expect((await marksRead).ok(), `${what}: the marks are read after the reload`).toBe(true);
  await expect(agreeOf(row(page, askId))).not.toHaveAttribute("aria-disabled", "true");
  await expect(
    agreeOf(row(page, askId)),
    `${what}: after Agree and then Change answer the row draws no mark, read afresh`
  ).toHaveAttribute("aria-pressed", "false");
  const [newEvent] = await answerEvents(askId);
  if (newEvent === undefined || newEvent === oldEvent) {
    throw new Error(`${what}: the answers read lists no new answer after the save`);
  }
  await expectMarks(
    askId,
    [{ change: newEvent, current: false, event: oldEvent }],
    `${what}: the route returns the old mark on the old answer's event_id, followed by the change`
  );
}

/** Change answer on `askId` pressed once with the pointer, its answer Hold saved back to Ship:
 *  the form opens with no page between, the server holds the new answer, and the list keeps its
 *  place. The keys' presses are `changeAndKeepPlace`'s. */
async function pointerChange(
  page: Page,
  seed: DoneItems,
  askId: string,
  at: string
): Promise<void> {
  const what = `${at}: ${seed.names.get(askId)}, Change answer pressed with the pointer`;
  await showDoneRow(page, askId);
  await centreRow(row(page, askId));
  const before = await settledValue(`${what}: the list's place`, () => listPlace(page));
  expect(
    before.scroll,
    `${what}: the list is scrolled when Change answer is pressed`
  ).toBeGreaterThan(0);
  const acted = await actedBefore(page, askId, what);
  const left = watchPagesLeft(page);
  await changeOf(row(page, askId)).click();
  const card = await expectChangeForm(page, left, askId, what, HOLD);
  await saveChange(card, SHIP);
  await expect
    .poll(async () => (await getAsk(askId)).ask.answer?.selected, {
      message: `${what}: after a save the server holds the new answer`,
    })
    .toEqual([SHIP]);
  await leaveReadingView(page);
  await expectPlaceKept(page, askId, before, acted, what);
}

// SLOW(>=2s): c-done-items at one width; `doneItems` says what it costs.
test("done items at 1440x900", async ({ browser }) => {
  await doneItems(browser, WIDE);
});

// SLOW(>=2s): c-done-items at one width; `doneItems` says what it costs.
test("done items at 1024x900, the split width", async ({ browser }) => {
  await doneItems(browser, SPLIT);
});

// SLOW(>=2s): c-done-items at one width; `doneItems` says what it costs.
test("done items at 768x1024", async ({ browser }) => {
  await doneItems(browser, TABLET);
});

// SLOW(>=2s): c-done-items at one width; `doneItems` says what it costs.
test("done items at 390x844 @phone @phone-only", async ({ browser }) => {
  await doneItems(browser, PHONE);
});

/** Picks the Assignee filter's people as a reader does: ticks `pick`, unticks `untick`, and
 *  closes the popover and its panel. */
async function assignTo(page: Page, pick: string, untick: string): Promise<void> {
  await openAssigneeFilter(page);
  await pickAssignee(page, pick);
  await pickAssignee(page, untick);
  await closeAssigneeFilter(page);
  await hidePhoneOptions(page);
}

// SLOW(>=2s): two answered asks and a session's reply seeded, then Done read under three
// selections of the Assignee filter, each picked in its popover.
async function doneMembers(browser: Browser, size: Size): Promise<void> {
  test.setTimeout(120_000);
  const at = `done members at ${sizeOf(size)}`;
  const seed = await seedDoneMembers();
  const names = async (page: Page) =>
    (await drawnIds(inboxList(page))).map((id) => seed.names.get(id) ?? `the row ${id}`).sort();
  const { context, page } = await aliceAt(browser, size);
  try {
    await page.goto("/");
    await pressDone(page, at, "done");
    await expect
      .poll(() => names(page), {
        message: `${at}: under the Assignee filter's default, You, Done lists the answered ask whose thread is not dismissed and the ask that waits on bob`,
      })
      .toEqual([...seed.names.values()].sort());
    // The thread of the first is not dismissed: it stands in the Inbox as its Reply row.
    const threads = await listMyReplies({ state: "inbox" });
    expect(
      (threads.rows ?? []).some((thread) => thread.thread_id === seed.kept),
      `${at}: the answered ask's thread stands undismissed in alice's Inbox`
    ).toBe(true);

    await assignTo(page, "bob", "alice");
    await expect
      .poll(() => new URL(page.url()).searchParams.getAll("assignee"), {
        message: `${at}: bob alone is picked`,
      })
      .toEqual(["bob"]);
    await expect
      .poll(() => names(page), {
        message: `${at}: with bob alone picked, Done lists the ask that waits on bob`,
      })
      .toEqual([seed.names.get(seed.bobs)]);

    await assignTo(page, "carol", "bob");
    await expect
      .poll(() => new URL(page.url()).searchParams.getAll("assignee"), {
        message: `${at}: carol alone is picked`,
      })
      .toEqual(["carol"]);
    await expect
      .poll(() => names(page), {
        message: `${at}: with carol alone picked, Done hides the ask that waits on bob`,
      })
      .toEqual([]);
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): c-done-members at one width; `doneMembers` says what it costs.
test("done members at 1440x900", async ({ browser }) => {
  await doneMembers(browser, WIDE);
});

// SLOW(>=2s): c-done-members at one width; `doneMembers` says what it costs.
test("done members at 390x844 @phone @phone-only", async ({ browser }) => {
  await doneMembers(browser, PHONE);
});

/** One action of main's Dismissed view or Answered by you page (the inventory of
 *  dispatch://INFRA-6758/artifact/panels-design-md@v10, 3.3 and 3.4, read against main's code at
 *  the merge base 8added0b, and the review of INFRA-8121's Done against that code), and how the
 *  head's Done reaches it. */
interface CensusAction {
  readonly id: string;
  readonly action: string;
  /** Where main draws it, at the merge base. */
  readonly main: string;
  readonly reach: () => Promise<void>;
}

/** A thread back in alice's Inbox: the Inbox's own thread read (`state=inbox`, read or not, less
 *  what she dismissed) lists it. */
async function expectBackInInbox(threadId: string): Promise<void> {
  await expect
    .poll(
      async () =>
        ((await listMyReplies({ state: "inbox" })).rows ?? []).some(
          (thread) => thread.thread_id === threadId
        ),
      { message: `the thread ${threadId} is back in the Inbox` }
    )
    .toBe(true);
}

/** Where the open row's head stands: in the reading pane or view, and on a phone under the
 *  reading view's More, which this opens (`headControls`). */
function headOf(page: Page): Promise<Locator> {
  return isPhone(page) ? headControls(page) : Promise.resolve(inboxPane(page));
}

/** The row the Inbox's keys act on, by its id: the focused row, else the row the reading column
 *  shows (`aria-current`); null when there is none. */
function rowInHand(page: Page): Promise<string | null> {
  return page.evaluate(
    () =>
      document.activeElement?.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ??
      document
        .querySelector('[data-inbox-row][aria-current="true"]')
        ?.getAttribute("data-inbox-row") ??
      null
  );
}

/** Presses the selection bar's Select all: in the bar from the split width, under its More
 *  selection actions in the phone layout. */
async function selectAll(page: Page): Promise<void> {
  const shown = page.getByRole("button", { exact: true, name: "Select all" });
  const folded = page.getByRole("button", { exact: true, name: "More selection actions" });
  const place = await settledState("the selection bar's Select all", [
    ["shown", shown],
    ["folded", folded],
  ]);
  if (place === "folded") await folded.click();
  await shown.click();
}

/** Picks one value of the Filter panel's field `field`, or takes it off, and shuts the panel. */
async function toggleFieldValue(page: Page, field: string, value: RegExp): Promise<void> {
  const options = await openField(page, field);
  await options.getByRole("option", { name: value }).click();
  await page.keyboard.press("Escape");
  await expect(options).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog", { name: /^Filters?$/ })).toHaveCount(0);
  await hidePhoneOptions(page);
}

/** The census of c-nothing-lost: every action of main's Dismissed view and Answered by you page,
 *  each reached on the head's Done. Each starts from Done's own address, so one that fails leaves
 *  the next its own start; the actions that take a thread out of Done each take their own. */
function censusOf(page: Page, seed: Census): CensusAction[] {
  const done = async () => {
    await page.goto("/?show=done");
    await expect(row(page, seed.threads[0] ?? "")).toBeVisible();
  };
  const thread = (index: number) => {
    const id = seed.threads[index];
    const threadId = seed.threadIds[index];
    if (id === undefined || threadId === undefined) {
      throw new Error(`the census seeded no thread ${index}`);
    }
    return { id, threadId };
  };
  const selectThread = async (id: string, hit: "key" | "age" = "key") => {
    if (!isPhone(page)) {
      await selectRow(page, id);
      return;
    }
    const item = row(page, id);
    // Inspect the virtual window now to decide whether to walk it to reach this row.
    if ((await item.count()) === 0) await showDoneRow(page, id);
    const block = item.locator("[data-inbox-phone-row]");
    if (hit === "age") await expect(block).toHaveCSS("height", "56px");
    await block.locator(hit === "age" ? "[data-inbox-row-age] time" : "a[data-inbox-key]").tap();
    await expect(readingViewOf(page, id)).toBeVisible();
    expect(new URL(page.url()).pathname).toBe("/");
  };
  const markThread = async (id: string) => {
    const item = row(page, id);
    if (!isPhone(page)) await item.hover();
    const mark = item.getByRole("checkbox");
    await mark.check();
    await expect(mark).toBeChecked();
  };
  const threadAskRow = replyRowId(seed.threadAsk);
  const showMore = page.locator('[data-inbox-show-more="done"]');
  const record = (askId: string, entry: "answer" | "reply") =>
    inboxPane(page).locator(
      `[data-done-record] li[data-answer-row="${askId}"][data-done-entry="${entry}"]`
    );
  const openDrawer = async () => {
    await page.goto(seed.elsewhere);
    await peekTrigger(page).click();
    const control = drawer(page).locator("[data-done-control]");
    await expect(control).toBeVisible();
    await control.click();
    await expect(control).toHaveAttribute("aria-pressed", "true");
  };
  return [
    {
      action: "the Answered by you link that reaches the page, now the Done control",
      id: "A1",
      main: "features/inbox/Inbox.tsx:1347-1353,3460-3466",
      reach: async () => {
        await page.goto("/");
        await pressDone(page, "A1", "done");
      },
    },
    {
      action: "the page's own address, /answers",
      id: "A2",
      main: "app.tsx:1251; features/answers/AnswersPage.tsx:210",
      reach: async () => {
        await page.goto("/answers");
        await expect.poll(() => new URL(page.url()).searchParams.get("show")).toBe("done");
        await expect(row(page, seed.target)).toBeVisible();
      },
    },
    {
      action: "← Inbox, back to the Inbox",
      id: "A3",
      main: "features/answers/AnswersPage.tsx:252-254",
      reach: async () => {
        await done();
        await pressDone(page, "A3", "inbox");
      },
    },
    {
      action: "the View menu's Show: Dismissed, and its address ?show=dismissed",
      id: "D1",
      main: "features/inbox/Inbox.tsx:3212-3222; features/inbox/inbox-route.ts",
      reach: async () => {
        await page.goto("/?show=dismissed");
        await expect.poll(() => new URL(page.url()).searchParams.get("show")).toBe("done");
        await expect(row(page, thread(0).id)).toBeVisible();
      },
    },
    {
      action: "Copy reference on a dismissed thread's row",
      id: "D4",
      main: "features/inbox/Inbox.tsx:730",
      reach: async () => {
        await done();
        const { id, threadId } = thread(0);
        await expect(row(page, id).locator("[data-copy-ref] button")).toHaveCount(0);
        await selectThread(id, "age");
        await page.evaluate(() => navigator.clipboard.writeText(""));
        await (await headOf(page)).locator("[data-copy-ref] button").first().click();
        await expect
          .poll(() => page.evaluate(() => navigator.clipboard.readText()))
          .toContain(threadId);
      },
    },
    {
      action: "the answer's issue or document, a link to its root",
      id: "A5",
      main: "features/answers/AnswersPage.tsx:110",
      reach: async () => {
        await done();
        const owner = row(page, seed.target)
          .locator("a[data-inbox-key]")
          .filter({ hasText: seed.askIssue })
          .first();
        await expect(owner).toHaveAttribute("href", `/issues/${seed.askIssue}`);
        if (isPhone(page)) {
          const open = readingViewOf(page, seed.target);
          await owner.tap();
          await expect(open).toBeVisible();
          expect(new URL(page.url()).pathname).toBe("/");
          const rootLink = open.locator("[data-inbox-reading-title]").getByRole("link");
          await expect(rootLink).toHaveAttribute("href", `/issues/${seed.askIssue}`);
          await rootLink.tap();
        } else {
          await owner.click();
        }
        await expect.poll(() => new URL(page.url()).pathname).toBe(`/issues/${seed.askIssue}`);
      },
    },
    {
      action: "Show more: the answers read's next page of 50",
      id: "A15",
      main: "features/answers/AnswersPage.tsx:34,214-219,293-297",
      reach: async () => {
        const firstPage = page.waitForResponse((response) => {
          const url = new URL(response.url());
          return (
            url.pathname === "/api/v1/me/answers" && Number(url.searchParams.get("offset")) === 0
          );
        });
        await done();
        const initial = await firstPage;
        expect(initial.status()).toBe(200);
        expect((await initial.json()).rows).toHaveLength(50);
        await expect(row(page, seed.target)).toBeVisible();
        await expect(row(page, seed.oldest)).toHaveCount(0);
        const read = page.waitForResponse((response) => {
          const url = new URL(response.url());
          return url.pathname === "/api/v1/me/answers" && url.searchParams.get("offset") === "50";
        });
        await expect(showMore).toHaveText("Show more");
        await showMore.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
        await page.keyboard.press("Enter");
        expect((await read).status()).toBe(200);
        // The answer is loaded, but the window need not draw it until the reader scrolls to it.
        // Walk overlapping half-viewports so no loaded row can be jumped over.
        await frameAndTask(page);
        for (let step = 0; step < seed.total; step += 1) {
          const drawn = await settledValue("the oldest loaded answer's drawn count", () =>
            row(page, seed.oldest).count()
          );
          if (drawn > 0) break;
          await inboxList(page).evaluate((box, split) => {
            if (window.innerWidth >= split) box.scrollTop += box.clientHeight / 2;
            else window.scrollBy(0, window.innerHeight / 2);
          }, SPLIT_WIDTH);
          await frameAndTask(page);
        }
        await expect(row(page, seed.oldest)).toBeVisible();
      },
    },
    {
      action: "Show 200 more: the Dismissed read's next page",
      id: "D12",
      main: "features/inbox/Inbox.tsx:3910-3925",
      reach: async () => {
        await done();
        const loaded = async () =>
          Number(
            await inboxList(page).locator("[data-inbox-row]").first().getAttribute("aria-setsize")
          );
        for (const next of ["answers", "dismissed"] as const) {
          // The press goes to the read that is behind once the page before it is drawn. Pressed
          // sooner, Show more is still the button of that page: it reads the same read again,
          // or holds the press while that read is out, and the next read is never sent.
          const before = await settledValue("Done's loaded row count", loaded);
          const read = page.waitForRequest((request) => {
            const url = new URL(request.url());
            return next === "answers"
              ? url.pathname === "/api/v1/me/answers" && url.searchParams.get("offset") === "50"
              : url.pathname === "/api/v1/me/replies" &&
                  url.searchParams.get("state") === "dismissed" &&
                  url.searchParams.get("cursor") !== null;
          });
          await expect(showMore).toHaveText("Show more");
          // Scrolling a filled window to its button loads the page automatically. Reach the
          // same fallback by keyboard without scrolling, as main's Dismissed paging proof does.
          await showMore.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
          await page.keyboard.press("Enter");
          await read;
          await expect
            .poll(loaded, { message: `Done drew the ${next} page` })
            .toBeGreaterThan(before);
        }
        expect(await walkDone(page, seed.total)).toHaveLength(seed.total);
        await expect(showMore).toHaveCount(0);
      },
    },
    {
      action: "the search box narrows the list, and emptying it lists every row again",
      id: "D14a",
      main: "features/inbox/Inbox.tsx:1574-1579",
      reach: async () => {
        await done();
        // "options" is in one row's words alone: the census question of eight options.
        await searchInbox(page, "options");
        await expect(row(page, seed.rich)).toBeVisible();
        await expect(row(page, thread(0).id)).toHaveCount(0);
        await searchInbox(page, "");
        await expect(row(page, thread(0).id)).toBeVisible();
      },
    },
    {
      action: "a Filter field narrows the list, and taking its value off lists every row again",
      id: "D14b",
      main: "features/inbox/Inbox.tsx:1574-1579,2984-2988",
      reach: async () => {
        await done();
        await toggleFieldValue(page, "type", /^Comment/);
        await expect(row(page, thread(0).id)).toBeVisible();
        await expect(row(page, seed.target)).toHaveCount(0);
        await toggleFieldValue(page, "type", /^Comment/);
        await expect(row(page, seed.target)).toBeVisible();
      },
    },
    {
      action: "Show more under a narrowing that leaves the loaded pages empty",
      id: "D14c",
      main: "features/inbox/Inbox.tsx:2984-2988,3910-3925",
      reach: async () => {
        await done();
        await searchInbox(page, "oldest");
        await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(0);
        await expect(showMore).toHaveText("Show more");
        await showMore.click();
        await expect(row(page, seed.oldest)).toBeVisible();
      },
    },
    {
      action: "Select all, Clear selection, N selected and Every row selected",
      id: "D11",
      main: "features/inbox/Inbox.tsx:3388-3404",
      reach: async () => {
        await done();
        await markThread(thread(0).id);
        await expect(page.getByText("1 selected", { exact: true })).toBeVisible();
        await selectAll(page);
        await expect(page.getByText("Every row selected", { exact: true })).toBeVisible();
        await page.getByRole("button", { exact: true, name: "Clear selection" }).click();
        await expect(page.getByText("Every row selected", { exact: true })).toHaveCount(0);
      },
    },
    {
      action: "j and k: the next row and the previous row",
      id: "K1",
      main: "features/inbox/Inbox.tsx:2159-2173",
      reach: async () => {
        await done();
        const drawn = await drawnIds(inboxList(page));
        await page.keyboard.press("j");
        await expect.poll(() => rowInHand(page)).not.toBeNull();
        const first = await rowInHand(page);
        const next = drawn[drawn.indexOf(first ?? "") + 1];
        await page.keyboard.press("j");
        await expect.poll(() => rowInHand(page)).toBe(next);
        await page.keyboard.press("k");
        await expect.poll(() => rowInHand(page)).toBe(first);
      },
    },
    {
      action: "x and Shift+X: mark the row in hand, then every row from it to another",
      id: "K2",
      main: "features/inbox/Inbox.tsx:2400-2424",
      reach: async () => {
        await done();
        const marked = inboxList(page).getByRole("checkbox", { checked: true });
        await page.keyboard.press("j");
        await expect.poll(() => rowInHand(page)).not.toBeNull();
        await page.keyboard.press("x");
        await expect(marked).toHaveCount(1);
        await page.keyboard.press("j");
        await page.keyboard.press("j");
        await page.keyboard.press("Shift+X");
        await expect(marked).toHaveCount(3);
      },
    },
    {
      action: "y: copy the reference of the row in hand",
      id: "K3",
      main: "features/inbox/Inbox.tsx:2272-2290",
      reach: async () => {
        await done();
        await page.keyboard.press("j");
        await expect.poll(() => rowInHand(page)).not.toBeNull();
        const inHand = (await rowInHand(page)) ?? "";
        await page.evaluate(() => navigator.clipboard.writeText(""));
        await page.keyboard.press("y");
        await expect
          .poll(() => page.evaluate(() => navigator.clipboard.readText()))
          .toContain(inHand.replace(/^reply:/u, ""));
        if ((page.viewportSize()?.width ?? SPLIT_WIDTH) < SPLIT_WIDTH) {
          await done();
          await row(page, seed.target).focus();
          await page.evaluate(() => navigator.clipboard.writeText(""));
          await page.keyboard.press("y");
          await expect
            .poll(() => page.evaluate(() => navigator.clipboard.readText()), {
              message: "the focused answered row copies its ask reference",
            })
            .toContain(seed.target);
        }
      },
    },
    {
      action: "o: open the shown row's issue, document or thread",
      id: "K4",
      main: "features/inbox/Inbox.tsx:2245-2270",
      reach: async () => {
        await done();
        await selectThread(thread(0).id);
        await page.keyboard.press("o");
        await expect.poll(() => new URL(page.url()).pathname).toMatch(/^\/issues\/CEN-/u);
      },
    },
    {
      action: "f: the search box",
      id: "K5",
      main: "features/inbox/Inbox.tsx:2566-2585",
      reach: async () => {
        await done();
        await page.keyboard.press("f");
        await expect(inboxSearchBox(page)).toBeFocused();
      },
    },
    {
      action: "l: the focus into the reading pane of the shown row",
      id: "K6",
      main: "features/inbox/Inbox.tsx:2370-2398",
      reach: async () => {
        await done();
        await selectThread(thread(0).id);
        await page.evaluate(() => {
          if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
        });
        const focusedInPane = () =>
          inboxPane(page).evaluate((pane) => pane.contains(document.activeElement));
        expect(await focusedInPane()).toBe(false);
        await page.keyboard.press("l");
        await expect.poll(focusedInPane).toBe(true);
      },
    },
    {
      action: "a dismissed thread row's title, a link to the thread",
      id: "K7",
      main: "features/inbox/Inbox.tsx:755-761 (ThreadTitle; below the split width it opens the row)",
      reach: async () => {
        await done();
        const { id, threadId } = thread(0);
        const dismissed = (await listMyReplies({ state: "dismissed" })).rows ?? [];
        const ref = dismissed.find((one) => one.thread_id === threadId)?.ref;
        if (ref === undefined) throw new Error("the Dismissed read names no page of thread 0");
        if (isPhone(page)) {
          // A phone row no longer has a subject link. The key opens the same item, and its
          // opened head retains the original thread destination.
          await selectThread(id);
          const open = (await headOf(page)).getByRole("link", { exact: true, name: "Open page" });
          await expect(open).toHaveAttribute("href", ref);
          await open.tap();
        } else {
          const title = row(page, id).locator("[data-inbox-row-title] a[href]");
          await expect(title).toHaveAttribute("href", ref);
          await title.click();
        }
        await expect
          .poll(() => {
            const url = new URL(page.url());
            return `${url.pathname}${url.search}${url.hash}`;
          })
          .toBe(ref);
      },
    },
    {
      action: "Open page in a dismissed thread's reading pane",
      id: "K8",
      main: "features/inbox/ReadingPaneHead.tsx:185-196",
      reach: async () => {
        await done();
        await selectThread(thread(0).id);
        await (await headOf(page)).getByRole("link", { exact: true, name: "Open page" }).click();
        await expect.poll(() => new URL(page.url()).pathname).toMatch(/^\/issues\/CEN-/u);
      },
    },
    {
      action: "Copy reference in a dismissed thread's reading pane",
      id: "K9",
      main: "features/inbox/ReadingPaneHead.tsx:214",
      reach: async () => {
        await done();
        const { id, threadId } = thread(0);
        await selectThread(id);
        await page.evaluate(() => navigator.clipboard.writeText(""));
        await (await headOf(page)).locator("[data-copy-ref] button").first().click();
        await expect
          .poll(() => page.evaluate(() => navigator.clipboard.readText()))
          .toContain(threadId);
      },
    },
    {
      action: "Open: the ask's own page",
      id: "A11",
      main: "features/answers/AnswersPage.tsx:181-185",
      reach: async () => {
        await done();
        const { rows } = await listMyAnswers({ limit: 200 });
        const ref = (rows ?? []).find((answer) => answer.ask_id === seed.opened)?.ref;
        if (ref === undefined) throw new Error("the answers read names no page of the opened ask");
        await selectRow(page, seed.opened);
        const open = (await headOf(page)).getByRole("link", { exact: true, name: "Open page" });
        await expect(open).toBeVisible();
        await open.click();
        await expect
          .poll(() => {
            const url = new URL(page.url());
            return `${url.pathname}${url.search}`;
          })
          .toBe(ref);
      },
    },
    {
      action:
        "the options an answer chose, in the capped options group (cap 10; the server's cap of 8 options never reaches its +N)",
      id: "A8",
      main: "features/answers/AnswersPage.tsx:127-150",
      reach: async () => {
        await done();
        await selectRow(page, seed.rich);
        const entry = record(seed.rich, "answer");
        await expect(entry.locator('[data-layout-group="options"]')).toBeVisible();
        for (let index = 1; index <= 8; index += 1) {
          await expect(entry.getByText(`Option ${index}`, { exact: true })).toBeVisible();
        }
      },
    },
    {
      action: "a link in the text written with an answer",
      id: "A9",
      main: "features/answers/AnswersPage.tsx:151-160",
      reach: async () => {
        await done();
        await selectRow(page, seed.rich);
        await expect(
          record(seed.rich, "answer").getByRole("link", { name: seed.words.answerLink })
        ).toHaveAttribute("href", "https://example.com/runbook");
      },
    },
    {
      action: "a reply on an ask, with a link in its text",
      id: "A10",
      main: "features/answers/AnswersPage.tsx:163-178",
      reach: async () => {
        await done();
        await selectRow(page, seed.rich);
        await expect(
          record(seed.rich, "reply").getByRole("link", { name: seed.words.replyLink })
        ).toHaveAttribute("href", "https://example.com/rota");
      },
    },
    {
      action: "Change answer on a current answer, which opens the card's change form",
      id: "A12",
      main: "features/answers/AnswersPage.tsx:103-104,186-194",
      reach: async () => {
        await done();
        const change = row(page, seed.target).locator(`button[data-done-change="${seed.target}"]`);
        await expect(change).toBeVisible();
        await change.click();
        await expect(
          answerCard(page, seed.target).getByRole("radio", { exact: true, name: SHIP })
        ).toBeChecked();
      },
    },
    {
      action: "the change itself: AskCard in change mode, saved",
      id: "A13",
      main: "features/answers/AnswersPage.tsx:39-65,221-234,282-289",
      reach: async () => {
        await done();
        await row(page, seed.target).locator(`button[data-done-change="${seed.target}"]`).click();
        await saveChange(answerCard(page, seed.target), HOLD);
        await expect
          .poll(async () => (await getAsk(seed.target)).ask.answer?.selected)
          .toEqual([HOLD]);
      },
    },
    {
      action: "a dismissed ask's thread folds its earlier replies behind Show N earlier replies",
      id: "T3",
      main: "features/inbox/ThreadPane.tsx:202-204; features/inbox/AskThread.tsx:464,549-555",
      reach: async () => {
        await done();
        await selectThread(threadAskRow);
        const replies = inboxPane(page).getByTestId(`thread-${seed.threadAsk}`);
        await replies.getByRole("button", { name: /^Show \d+ earlier repl/u }).click();
        await expect(replies.getByText(seed.words.firstSessionReply)).toBeVisible();
      },
    },
    {
      // Main's Inbox panes give a reply no Edit or Delete of its own (8added0b AskThread.tsx's
      // AskReply holds a Copy reference alone); what they draw of an edit and a deletion is the
      // post's marks (refs/PostMarks.tsx), so those are what the head must still draw.
      action:
        "an edited reply's ' · edited' mark and a deleted reply's mark in a dismissed ask's thread",
      id: "T2",
      main: "features/inbox/AskThread.tsx:69-117 (EditedMark, PostBody's deletion); refs/PostMarks.tsx",
      reach: async () => {
        await done();
        await selectThread(threadAskRow);
        const replies = inboxPane(page).getByTestId(`thread-${seed.threadAsk}`);
        // alice's reply is the thread's first, so the fold over the earlier replies holds it.
        await replies.getByRole("button", { name: /^Show \d+ earlier repl/u }).click();
        const own = replies.locator("li[data-reply]").filter({ hasText: seed.words.ownReply });
        await expect(own).toContainText(/·\s*edited/u);
        await expect(replies.locator("li[data-reply] [data-post-deleted]")).toHaveCount(1);
      },
    },
    {
      action: "Reply in a dismissed ask's thread",
      id: "T1",
      main: "features/inbox/ThreadPane.tsx:202-204; features/inbox/AskThread.tsx:385-405",
      reach: async () => {
        await done();
        await selectThread(threadAskRow);
        const words = "Census reply sent from Done.";
        await inboxPane(page).getByRole("textbox", { name: "Reply" }).fill(words);
        await inboxPane(page).getByRole("button", { exact: true, name: "Reply" }).click();
        await expect
          .poll(async () =>
            ((await getAsk(seed.threadAsk)).replies ?? []).map((reply) => reply.body)
          )
          .toContain(words);
      },
    },
    {
      action: "a dismissed decision block's ask, drawn inside its document",
      id: "T4",
      main: "features/inbox/ThreadPane.tsx:202-204 (AskThreadPane)",
      reach: async () => {
        await done();
        await selectThread(replyRowId(seed.decisionAsk));
        await expect(
          inboxPane(page).locator(`[data-block-id="${seed.decisionBlock}"]`)
        ).toBeVisible();
      },
    },
    {
      action: "Move to Inbox on a dismissed thread's row",
      id: "D5",
      main: "features/inbox/Inbox.tsx:731; features/inbox/DismissControl.tsx:59-102",
      reach: async () => {
        await done();
        const { id, threadId } = thread(1);
        await row(page, id).hover();
        await row(page, id).locator(`[data-inbox-dismiss="${id}"]`).click();
        await expectBackInInbox(threadId);
      },
    },
    {
      action: "Move to Inbox in the reading pane's head",
      id: "D6",
      main: "features/inbox/ReadingPaneHead.tsx:320",
      reach: async () => {
        await done();
        const { id, threadId } = thread(2);
        await selectThread(id);
        await (await headOf(page)).locator(`[data-inbox-dismiss="${id}"]`).click();
        await expectBackInInbox(threadId);
      },
    },
    {
      action: "the e key: Move the thread back to the Inbox",
      id: "D9",
      main: "features/inbox/Inbox.tsx:2445-2453",
      reach: async () => {
        await done();
        const { id, threadId } = thread(3);
        await selectThread(id);
        await page.keyboard.press("e");
        await expectBackInInbox(threadId);
      },
    },
    {
      action: "the selection bar's Move to Inbox on the selected threads",
      id: "D10",
      main: "features/inbox/Inbox.tsx:3241,3304",
      reach: async () => {
        await done();
        const { id, threadId } = thread(4);
        await markThread(id);
        await page.locator("[data-inbox-bulk-dismiss]").click();
        await expectBackInInbox(threadId);
      },
    },
    {
      action: "the drawer's own Inbox-or-Dismissed choice, now its Done control",
      id: "D17",
      main: "features/inbox/InboxDrawer.tsx:15,33",
      reach: async () => {
        await openDrawer();
        await expect(drawer(page).locator(`[data-inbox-row="${thread(0).id}"]`)).toBeVisible();
        expect(new URL(page.url()).pathname).toBe(seed.elsewhere);
      },
    },
    {
      action: "Mark read on the drawer's card",
      id: "D7a",
      main: "features/inbox/ThreadRowCard.tsx:37-62,88-94,97-108",
      reach: async () => {
        await openDrawer();
        const { id, threadId } = thread(0);
        const card = drawer(page).locator(`[data-inbox-row="${id}"]`);
        const read = page.waitForResponse(
          (response) =>
            response.request().method() === "PUT" &&
            new URL(response.url()).pathname === `/api/v1/me/threads/${threadId}/read`
        );
        await card.getByRole("button", { exact: true, name: "Mark read" }).click();
        expect((await read).ok()).toBe(true);
        await expect(card.getByRole("button", { exact: true, name: "Mark read" })).toBeVisible();
      },
    },
    {
      action: "Move to Inbox on the drawer's card",
      id: "D7",
      main: "features/inbox/ThreadRowCard.tsx:95",
      reach: async () => {
        await openDrawer();
        const { id, threadId } = thread(5);
        await drawer(page).locator(`[data-inbox-row="${id}"] [data-inbox-dismiss="${id}"]`).click();
        await expectBackInInbox(threadId);
      },
    },
    {
      action: "Open, Mark read and Move to Inbox on the drawer's card of a dismissed ask's thread",
      id: "T5",
      main: "features/inbox/ThreadRowCard.tsx:81-95",
      reach: async () => {
        await openDrawer();
        const card = drawer(page).locator(`[data-inbox-row="${threadAskRow}"]`);
        await expect(card.getByRole("link", { exact: true, name: "Open" })).toHaveAttribute(
          "href",
          /\S/
        );
        const read = page.waitForResponse(
          (response) =>
            response.request().method() === "PUT" &&
            new URL(response.url()).pathname === `/api/v1/me/threads/${seed.threadAsk}/read`
        );
        await card.getByRole("button", { exact: true, name: "Mark read" }).click();
        expect((await read).ok()).toBe(true);
        await card.locator(`[data-inbox-dismiss="${threadAskRow}"]`).click();
        await expectBackInInbox(seed.threadAsk);
      },
    },
    {
      action: "Select all, then Move to Inbox: every dismissed thread back in the Inbox",
      id: "D10b",
      main: "features/inbox/Inbox.tsx:3241,3304,3388",
      reach: async () => {
        await done();
        await markThread(thread(0).id);
        await selectAll(page);
        await page.locator("[data-inbox-bulk-dismiss]").click();
        await expect
          .poll(async () => ((await listMyReplies({ state: "dismissed" })).rows ?? []).length, {
            message: "every dismissed thread is back in the Inbox",
          })
          .toBe(0);
      },
    },
  ];
}

// SLOW(>=2s): 201 dismissed threads, 54 answered questions and eight dismissed threads seeded,
// then thirty-one actions reached one after another, two pages of each read among them.
async function census(browser: Browser, size: Size, testInfo: TestInfo): Promise<void> {
  test.setTimeout(420_000);
  const at = `c-nothing-lost census at ${sizeOf(size)}`;
  const seed = await seedCensus();
  const { context, page } = await aliceAt(browser, size, {
    hasTouch: size.width < SPLIT_WIDTH,
    permissions: ["clipboard-read", "clipboard-write"],
  });
  try {
    await page.goto("/");
    await pressDone(page, at, "done");
    const missing: string[] = [];
    const lines: string[] = [];
    for (const item of censusOf(page, seed)) {
      await test.step(`${item.id}: ${item.action}`, async () => {
        try {
          await item.reach();
          lines.push(`reached  ${item.id}  ${item.action}  (main: ${item.main})`);
        } catch (error) {
          const why = error instanceof Error ? (error.message.split("\n")[0] ?? "") : String(error);
          missing.push(`${item.id} ${item.action} (main: ${item.main}): ${why}`);
          lines.push(`MISSING  ${item.id}  ${item.action}  (main: ${item.main})\n${String(error)}`);
        }
      });
    }
    await testInfo.attach("census", { body: `${lines.join("\n")}\n`, contentType: "text/plain" });
    expect(
      missing,
      `${at}: these actions of main's Dismissed view and Answered by you page are not reached in Done`
    ).toEqual([]);
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): the census at one width; `census` says what it costs.
test("c-nothing-lost census at 1440x900: every action of main's Dismissed view and Answered by you page is reached in Done", async ({
  browser,
}, testInfo: TestInfo) => {
  await census(browser, WIDE, testInfo);
});

// SLOW(>=2s): the census at one width; `census` says what it costs.
test("c-nothing-lost census at 390x844: every action of main's Dismissed view and Answered by you page is reached in Done @phone @phone-only", async ({
  browser,
}, testInfo: TestInfo) => {
  await census(browser, PHONE, testInfo);
});
