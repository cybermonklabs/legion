/** @stack real Done lists answered asks and dismissed threads, with filters, answer
 *  changes, agreement marks and pagination read against a real server. */
import { INBOX_DISMISSED_PAGE } from "@legion/contracts";
import { devices, type Frame } from "@playwright/test";

import { setLiveSessions } from "./agents";
import { answerAsk, createAsk, createIssue, createProject, getAsk, listMyReplies } from "./api";
import { coveredPresses } from "./design-audits";
import { seedDismissedThreads } from "./dismissed-seed";
import {
  answerEvents,
  type DoneItems,
  HOLD,
  type Mark,
  marksOn,
  PROXY_SESSION,
  SHIP,
  seedCensus,
  seedDoneItems,
  seedDoneMembers,
  seedLabeledAnswers,
} from "./done-seed";
import { optionsSheet } from "./filters";
import { blankPlaces, withFontlessPage } from "./fontless";
import {
  closeAssigneeFilter,
  hidePhoneOptions,
  openAssigneeFilter,
  openFilterFields,
  pickAssignee,
  searchInbox,
  showPhoneOptions,
} from "./inbox-filter";
import {
  backToList,
  centreRow,
  inboxList,
  inboxPane,
  listScrollTop,
  paneScroller,
  readingView,
  selectRow,
} from "./inbox-pane";
import { seedBulkReplyThreads, THREAD_SESSION } from "./inbox-threads";
import { drawnIds, openField } from "./inbox-view";
import { loadedDoneIds, showLoadedRow } from "./inbox-window";
import { sql } from "./psql";
import { hasItemStrip, hasReadingPane, isPhone, SPLIT_WIDTH } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { setExpanded, settledState, settledValue } from "./settled";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { touchDrag } from "./touch";
import { asUser, withAlice } from "./users";

interface Size {
  readonly height: number;
  readonly width: number;
}

const WIDE: Size = { height: 900, width: 1440 };
const SPLIT: Size = { height: 900, width: SPLIT_WIDTH };
const TABLET: Size = { height: 1024, width: 768 };
const PHONE: Size = { height: 844, width: 390 };

function sizeOf(size: Size): string {
  return `${size.width}x${size.height}`;
}

const WORDS = {
  answered: "Answered",
  changed: "Answer changed",
  change: "Change answer",
  throughToken: "answered through your token",
  agentFilter: /^An agent, through your token/,
  approval: "An approval request's answer can't be changed",
  closed: "Closed, so it can't be changed",
  reopened: "Open again: answer it from the Inbox",
  replaced: "Changed since",
} as const;

const ROW_MARKERS = ["data-inbox-row-head", "data-inbox-row-context"] as const;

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

function row(page: Page, id: string): Locator {
  return inboxList(page).locator(`[data-inbox-row="${id}"]`);
}

const handledOf = (item: Locator) => item.locator("[data-done-handled]");
const agreeOf = (item: Locator) => item.locator("button[data-done-agree]");
const changeOf = (item: Locator) => item.locator("button[data-done-change]");
const reasonOf = (item: Locator) => item.locator("[data-done-unchangeable]");
const actLineOf = (item: Locator) => item.locator("[data-done-act-line]");
const actedOf = (item: Locator) => item.locator("[data-inbox-row-head] > time");

function answerCard(page: Page, askId: string): Locator {
  return inboxPane(page).locator(`[data-answer-card="${askId}"]`);
}

async function pressDone(page: Page, at: string, shows: "done" | "inbox"): Promise<void> {
  await showPhoneOptions(page);
  const head = page.locator("[data-inbox-head]");
  const inMore = !isPhone(page) && hasItemStrip(page);
  const more = head.getByRole("button", { exact: true, name: "More" });
  if (inMore) await setExpanded("the Inbox's More menu", more, "open");
  const control = inMore
    ? page
        .getByRole("menu", { name: "More" })
        .getByRole("menuitemcheckbox", { exact: true, name: "Done" })
    : (isPhone(page) ? page.getByRole("dialog", { name: "Inbox options" }) : head).locator(
        "[data-done-control]"
      );
  await expect(control, `${at}: a control in the Inbox's head opens Done`).toBeVisible();
  await control.click();
  await expect(
    control,
    `${at}: the Done control is ${shows === "done" ? "pressed while Done" : "not pressed while the Inbox"} shows`
  ).toHaveAttribute(inMore ? "aria-checked" : "aria-pressed", shows === "done" ? "true" : "false");
  if (inMore) await setExpanded("the Inbox's More menu", more, "shut");
  await expect
    .poll(() => new URL(page.url()).searchParams.get("show"), {
      message: `${at}: the address says ${shows === "done" ? "Done (?show=done)" : "the Inbox"}`,
    })
    .toBe(shows === "done" ? "done" : null);
  await hidePhoneOptions(page);
}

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

async function takeInHand(page: Page, id: string): Promise<void> {
  if (hasReadingPane(page)) {
    await selectRow(page, id);
    return;
  }
  await row(page, id).focus();
  await expect(row(page, id)).toBeFocused();
}

async function listPlace(page: Page): Promise<{ order: string[]; scroll: number }> {
  return {
    order: await drawnIds(inboxList(page)),
    scroll: Math.round(await listScrollTop(page)),
  };
}

async function actedBefore(page: Page, askId: string, what: string): Promise<string> {
  const at = await actedOf(row(page, askId)).getAttribute("datetime");
  if (at === null) throw new Error(`${what}: the row draws no time of the reader's last act`);
  return at;
}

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

const walkedRows = new WeakMap<Page, readonly string[]>();

const watchedPages = new WeakSet<Page>();

async function walkDone(page: Page, expected?: number): Promise<string[]> {
  if (!watchedPages.has(page)) {
    watchedPages.add(page);
    page.on("load", () => walkedRows.delete(page));
  }
  const ids = await test.step("walk Done's loaded list", () => loadedDoneIds(page, expected));
  walkedRows.set(page, ids);
  return ids;
}

async function showDoneRow(page: Page, id: string): Promise<void> {
  await showLoadedRow(page, walkedRows.get(page) ?? (await walkDone(page)), id);
}

function watchPagesLeft(page: Page): string[] {
  const left: string[] = [];
  page.on("framenavigated", (frame: Frame) => {
    if (frame === page.mainFrame() && new URL(frame.url()).pathname !== "/") left.push(frame.url());
  });
  return left;
}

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

async function saveChange(card: Locator, label: string): Promise<void> {
  await card.getByRole("radio", { exact: true, name: label }).check();
  await card.getByRole("button", { exact: true, name: "Save answer" }).click();
  await expect(card.getByRole("button", { exact: true, name: "Save answer" })).toHaveCount(0);
}

async function expectMarks(askId: string, want: readonly Mark[], message: string): Promise<void> {
  await expect.poll(() => marksOn(askId), { message }).toEqual(want);
}

// SLOW(>=2s): seven answered asks (one through a settled spec), two personal tokens, a dismissed
async function doneItems(browser: Browser, size: Size): Promise<void> {
  test.setTimeout(240_000);
  const at = `done items at ${sizeOf(size)}`;
  const seed: DoneItems = await seedDoneItems();
  const name = (id: string) => seed.names.get(id) ?? "a filler thread";
  const { context, page } = await aliceAt(browser, size);
  try {
    await page.goto("/");
    await pressDone(page, at, "done");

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
    await expect(
      inboxPane(page).getByTestId(`ask-${seed.reopened}`),
      `${at}: the Inbox's reading pane draws the question with its card (AskCard)`
    ).toBeVisible();
    await leaveReadingView(page);
    await pressDone(page, at, "done");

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
    for (const id of [seed.browser, seed.proxy, seed.helper, seed.changed, seed.approval]) {
      await showDoneRow(page, id);
      await expect(agreeOf(row(page, id)), `${at}: ${name(id)}: offers Agree`).toHaveCount(1);
    }
    for (const id of [seed.closed, seed.reopened]) {
      await showDoneRow(page, id);
      await expect(agreeOf(row(page, id)), `${at}: ${name(id)}: offers no Agree`).toHaveCount(0);
    }

    const answered = [
      seed.browser,
      seed.proxy,
      seed.helper,
      seed.changed,
      seed.reopened,
      seed.closed,
      seed.approval,
    ];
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
    await row(page, seed.browser).locator("[data-copy-ref] button").focus();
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
    await expect(
      agreeOf(row(page, seed.browser)),
      `${at}: the browser answer: Agree takes a press again`
    ).not.toHaveAttribute("aria-disabled");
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
    const beforeAgree = walkedRows.get(page) ?? [];
    expect(
      await walkDone(page, beforeAgree.length),
      `${at}: after the presses of Agree Done lists every loaded row once, in its order`
    ).toEqual(beforeAgree);
    await changeAndKeepPlace(page, seed, seed.proxy, proxyEvent, at, {
      prepare: () => takeInHand(page, seed.proxy),
      press: () => page.keyboard.press("r"),
    });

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

    await pointerChange(page, seed, seed.changed, at);
    const beforeSave = walkedRows.get(page) ?? [];
    expect(
      await walkDone(page, beforeSave.length),
      `${at}: after the pointer save Done lists every loaded row once, in its order`
    ).toEqual(beforeSave);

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

// SLOW(>=2s): a whole Done seed, then one answered card opened at 1440 px.
test("the answered card's act line and record stand at the card body's inset", async ({
  browser,
}) => {
  const items = await seedDoneItems();
  const { context, page } = await aliceAt(browser, WIDE);
  try {
    await page.goto("/?show=done");
    await selectRow(page, items.changed);
    const card = answerCard(page, items.changed);
    await expect(card.locator("[data-ask-body]").first()).toBeVisible();
    await expect(agreeOf(card)).toBeVisible();
    await expect(card.locator("[data-done-record] h3")).toBeVisible();
    const insets = await card.evaluate((node) => {
      const boxOf = (selector: string) => node.querySelector(selector)?.getBoundingClientRect();
      const body = boxOf("[data-ask-body]");
      const act = node.querySelector("[data-done-act-line]")?.firstElementChild;
      const record = boxOf("[data-done-record]");
      const heading = boxOf("[data-done-record] h3");
      if (body === undefined || act == null || record === undefined || heading === undefined)
        throw new Error("the answered card draws no body, act line or record");
      return {
        act: act.getBoundingClientRect().left - body.left,
        heading: heading.left - body.left,
        recordLeft: record.left - body.left,
        recordRight: record.right - body.right,
      };
    });
    expect(insets, "the act line and the record keep the card body's inset").toEqual({
      act: 0,
      heading: 0,
      recordLeft: 0,
      recordRight: 0,
    });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a whole Done seed, then one answered card opened at 1440 px.
test("the answered card draws no replies rule while it holds no reply", async ({ browser }) => {
  const items = await seedDoneItems();
  const { context, page } = await aliceAt(browser, WIDE);
  try {
    await page.goto("/?show=done");
    await selectRow(page, items.browser);
    const card = answerCard(page, items.browser);
    await expect(agreeOf(card)).toBeVisible();
    const replies = await card.evaluate((node) => {
      const section = node.querySelector("[data-ask-thread]");
      if (section == null) throw new Error("the answered card draws no replies section");
      return {
        borderTop: getComputedStyle(section).borderTopWidth,
        height: Math.round(section.getBoundingClientRect().height),
        reply: node.querySelector("[data-held-foot] textarea") !== null,
      };
    });
    expect(replies, "an empty replies section draws no rule and takes no room").toEqual({
      borderTop: "0px",
      height: 0,
      reply: true,
    });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): c-done-items at one width; `doneItems` says what it costs.
// If this test fails because it is brittle, delete it.
test("done items at 1440x900", async ({ browser }) => {
  await doneItems(browser, WIDE);
});

// SLOW(>=2s): c-done-items at one width; `doneItems` says what it costs.
// If this test fails because it is brittle, delete it.
test("done items at 1024x900, the reading column's width", async ({ browser }) => {
  await doneItems(browser, SPLIT);
});

// SLOW(>=2s): c-done-items at one width; `doneItems` says what it costs.
// If this test fails because it is brittle, delete it.
test("done items at 768x1024", async ({ browser }) => {
  await doneItems(browser, TABLET);
});

// SLOW(>=2s): c-done-items at one width; `doneItems` says what it costs.
// If this test fails because it is brittle, delete it.
test("done items at 390x844 @phone @phone-only", async ({ browser }) => {
  await doneItems(browser, PHONE);
});

async function assignTo(page: Page, pick: string, untick: string): Promise<void> {
  await openAssigneeFilter(page);
  await pickAssignee(page, pick);
  await pickAssignee(page, untick);
  await closeAssigneeFilter(page);
  await hidePhoneOptions(page);
}

// SLOW(>=2s): two answered asks and a session's reply seeded, then Done read under three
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
// If this test fails because it is brittle, delete it.
test("done members at 1440x900", async ({ browser }) => {
  await doneMembers(browser, WIDE);
});

// If this test fails because it is brittle, delete it.
test("done members at 390x844 @phone @phone-only", async ({ browser }) => {
  await doneMembers(browser, PHONE);
});

// SLOW(>=2s): two questions asked and answered through the server, then Done drawn once.
test("no press square of an answered row's Agree and Change answer covers the row's links", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Release train" });
  const answered: string[] = [];
  for (const question of ["Which release path?", "Which colour?"]) {
    const ask = await createAsk(issue.key, {
      options: [{ label: SHIP }, { label: HOLD }],
      question,
    });
    await answerAsk(ask.id, { expected_edited_at: null, selected: [SHIP] });
    answered.push(ask.id);
  }
  const { context, page } = await aliceAt(browser, WIDE, { hasTouch: true });
  try {
    await page.goto("/?show=done");
    for (const id of answered) {
      await expect(agreeOf(row(page, id))).toBeVisible();
      await expect(changeOf(row(page, id))).toBeInViewport({ ratio: 1 });
      expect(await coveredPresses(page, `[data-inbox-row="${id}"]`), `the row of ${id}`).toEqual(
        []
      );
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): one question asked and answered through the server, in a second Chromium launched with no font, where text has no size, so its clicks are dispatched.
test("Done, Agreed, New message and the More menu's Done draw their signs in a browser that has no font installed", async ({
  baseURL,
  browserName,
  channel,
  headless,
  launchOptions,
  playwright,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Release train" });
  const ask = await createAsk(issue.key, {
    options: [{ label: SHIP }, { label: HOLD }],
    question: "Which release path?",
  });
  await answerAsk(ask.id, { expected_edited_at: null, selected: [SHIP] });
  const launch = { baseURL, browserName, channel, headless, launchOptions, playwright };
  await withFontlessPage(launch, testInfo, WIDE, async (page) => {
    await page.goto("/?show=done");
    const agree = agreeOf(row(page, ask.id));
    await expect(agree).not.toHaveAttribute("aria-disabled", "true");
    await agree.dispatchEvent("click");
    await expect(agree).toHaveAttribute("aria-pressed", "true");
    await expect(agree).not.toHaveAttribute("aria-disabled", "true");
    const wide = await blankPlaces([
      ["Done at 1440 px", page.locator("[data-inbox-head] [data-done-control]")],
      ["Agreed at 1440 px", agree],
      [
        "New message at 1440 px",
        page.locator("[data-inbox-head]").getByRole("button", { exact: true, name: "New message" }),
      ],
    ]);
    await page.setViewportSize(SPLIT);
    await setExpanded(
      "the Inbox's More menu",
      page.locator("[data-inbox-head]").getByRole("button", { exact: true, name: "More" }),
      "open"
    );
    const narrow = await blankPlaces([
      [
        "Done in the More menu at 1024 px",
        page
          .getByRole("menu", { name: "More" })
          .getByRole("menuitemcheckbox", { exact: true, name: "Done" }),
      ],
    ]);
    expect(
      [...wide, ...narrow],
      "the controls whose sign draws nothing without a system font"
    ).toEqual([]);
  });
});

// If this test fails because it is brittle, delete it.
test("Done's Show more reaches the next answers and dismissed threads, even after an empty search result", async ({
  browser,
}) => {
  test.setTimeout(420_000);
  const seed = await seedCensus();
  const { context, page } = await aliceAt(browser, WIDE);
  try {
    await page.goto("/?show=dismissed");
    await expect(page).toHaveURL(/[?&]show=done(?:&|$)/);
    await expect(row(page, seed.threads[0] ?? "")).toBeVisible();
    const showMore = page.locator('[data-inbox-show-more="done"]');
    const loaded = async () =>
      Number(
        await inboxList(page).locator("[data-inbox-row]").first().getAttribute("aria-setsize")
      );
    for (const next of ["answers", "dismissed"] as const) {
      const before = await settledValue("Done's loaded row count", loaded);
      const read = page.waitForRequest((request) => {
        const url = new URL(request.url());
        return next === "answers"
          ? url.pathname === "/api/v2/me/answers" && url.searchParams.get("offset") === "50"
          : url.pathname === "/api/v2/me/threads" &&
              url.searchParams.get("state") === "dismissed" &&
              url.searchParams.has("before");
      });
      await expect(showMore).toHaveText("Show more");
      await showMore.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
      await page.keyboard.press("Enter");
      await read;
      await expect.poll(loaded).toBeGreaterThan(before);
    }
    expect(await walkDone(page, seed.total)).toHaveLength(seed.total);
    await expect(showMore).toHaveCount(0);

    await page.goto("/?show=done");
    await expect(row(page, seed.threads[0] ?? "")).toBeVisible();
    await searchInbox(page, "oldest");
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(0);
    await expect(showMore).toHaveText("Show more");
    await showMore.click();
    await expect(row(page, seed.oldest)).toBeVisible();
  } finally {
    await context.close();
  }
});

for (const size of [WIDE, PHONE]) {
  test(`at ${size.width} px Done's Show more gives the focus to the first new row when its last page comes`, async ({
    browser,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
    await seedBulkReplyThreads({
      count: INBOX_DISMISSED_PAGE + 1,
      issueKey: issue.key,
      prefix: "Mirror",
    });
    await sql(
      `UPDATE user_threads SET dismissed_at = now() WHERE issue_key = ${sqlLiteral(issue.key)}`
    );
    const { context, page } = await aliceAt(browser, size);
    try {
      await page.goto("/?show=done");
      const more = page.locator('[data-inbox-show-more="done"]');
      await expect(more).toHaveText("Show more");
      await expect(inboxList(page).locator("[data-inbox-row]").first()).toHaveAttribute(
        "aria-setsize",
        String(INBOX_DISMISSED_PAGE)
      );
      await more.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
      await page.keyboard.press("Enter");
      await expect(more, "the last page takes Show more away").toHaveCount(0);
      const focused = page.locator(":focus");
      await expect(focused, "the focus is on the first new row").toHaveAttribute(
        "aria-posinset",
        String(INBOX_DISMISSED_PAGE + 1)
      );
      await expect(focused).toHaveAttribute("data-inbox-row", /.+/u);
    } finally {
      await context.close();
    }
  });
}

test("Done's last page leaves the list where the reader scrolled it while the page was held, by the wheel beside the reading pane and by touch on a phone, and the focus stays on a row @phone", async ({
  browser,
}, testInfo) => {
  const phone = testInfo.project.use.hasTouch === true;
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
  await seedBulkReplyThreads({
    count: INBOX_DISMISSED_PAGE + 1,
    issueKey: issue.key,
    prefix: "Mirror",
  });
  await sql(
    `UPDATE user_threads SET dismissed_at = now() WHERE issue_key = ${sqlLiteral(issue.key)}`
  );
  const { context, page } = phone
    ? await aliceAt(browser, { height: 664, width: 390 }, { hasTouch: true, isMobile: true })
    : await aliceAt(browser, WIDE);
  const held = Promise.withResolvers<void>();
  const asked = Promise.withResolvers<void>();
  let reads = 0;
  try {
    await page.route(
      (url) =>
        url.pathname === "/api/v2/me/threads" &&
        url.searchParams.get("state") === "dismissed" &&
        url.searchParams.has("before"),
      async (route) => {
        reads += 1;
        asked.resolve();
        await held.promise;
        await route.continue();
      }
    );
    await page.goto("/?show=done");
    const rows = inboxList(page).locator("[data-inbox-row]");
    const more = page.locator('[data-inbox-show-more="done"]');
    await expect(rows.first()).toHaveAttribute("aria-setsize", String(INBOX_DISMISSED_PAGE));
    const place = () => listScrollTop(page);
    const start = await settledValue("the list's place before the press", place);
    await more.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
    await page.keyboard.press("Enter");
    await asked.promise;
    await expect(more).toHaveText("Loading…");
    if (phone) {
      await touchDrag(page, { x: 195, y: 520 }, { x: 195, y: 180 }, 0);
    } else {
      await inboxList(page).hover({ position: { x: 100, y: 100 } });
      await page.mouse.wheel(0, 530);
    }
    await expect.poll(place).toBeGreaterThan(start + 100);
    const taken = await settledValue("the place the reader took the list to", place);
    await expect(more).toBeFocused();
    held.resolve();
    await expect(more, "the last page takes Show more away").toHaveCount(0);
    await expect(rows.first()).toHaveAttribute("aria-setsize", String(INBOX_DISMISSED_PAGE + 1));
    expect(
      await settledValue("the list's place after the last page", place),
      "the last page leaves the list where the reader took it"
    ).toBe(taken);
    await expect(
      page.locator(":focus").locator("xpath=ancestor-or-self::*[@data-inbox-row]"),
      "the focus stays on a row of the list"
    ).toHaveCount(1);
    expect(reads, "one read of the last page").toBe(1);
  } finally {
    held.resolve();
    await context.close();
  }
});

test("Done's last page gives the first new row the focus and leaves the list where the reader scrolled it, when the list draws that row below its view beside the reading pane", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
  await seedBulkReplyThreads({
    count: INBOX_DISMISSED_PAGE + 1,
    issueKey: issue.key,
    prefix: "Mirror",
  });
  await sql(
    `UPDATE user_threads SET dismissed_at = now() WHERE issue_key = ${sqlLiteral(issue.key)}`
  );
  const { context, page } = await aliceAt(browser, WIDE);
  const held = Promise.withResolvers<void>();
  const asked = Promise.withResolvers<void>();
  try {
    await page.route(
      (url) =>
        url.pathname === "/api/v2/me/threads" &&
        url.searchParams.get("state") === "dismissed" &&
        url.searchParams.has("before"),
      async (route) => {
        asked.resolve();
        await held.promise;
        await route.continue();
      }
    );
    await page.goto("/?show=done");
    const rows = inboxList(page).locator("[data-inbox-row]");
    const more = page.locator('[data-inbox-show-more="done"]');
    await expect(rows.first()).toHaveAttribute("aria-setsize", String(INBOX_DISMISSED_PAGE));
    const place = () => listScrollTop(page);
    const belowView = (element: Locator) =>
      element.evaluate((node) => {
        const list = document.querySelector('[data-testid="inbox-list"]');
        return list === null
          ? Number.NaN
          : node.getBoundingClientRect().top - list.getBoundingClientRect().bottom;
      });
    const stride = await rows.evaluateAll(
      ([first, second]) =>
        (second?.getBoundingClientRect().top ?? 0) - (first?.getBoundingClientRect().top ?? 0)
    );
    expect(stride, "SETUP: the rows stand apart").toBeGreaterThan(0);
    await more.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
    await page.keyboard.press("Enter");
    await asked.promise;
    await expect(more).toHaveText("Loading…");
    await inboxList(page).hover({ position: { x: 100, y: 100 } });
    await page.mouse.wheel(0, (await belowView(more)) - 3 * stride);
    const taken = await settledValue("the place the reader took the list to", place);
    const gap = await belowView(more);
    expect(gap, "SETUP: Show more is below the list's view").toBeGreaterThan(0);
    expect(gap, "SETUP: Show more is within the rows the list draws").toBeLessThan(6 * stride);
    await expect(more).toBeFocused();
    held.resolve();
    await expect(more, "the last page takes Show more away").toHaveCount(0);
    await expect(rows.first()).toHaveAttribute("aria-setsize", String(INBOX_DISMISSED_PAGE + 1));
    expect(
      await settledValue("the list's place after the last page", place),
      "the last page leaves the list where the reader took it"
    ).toBe(taken);
    await expect(
      page.locator(":focus").locator("xpath=ancestor-or-self::*[@data-inbox-row]"),
      "the first new row has the focus"
    ).toHaveAttribute("aria-posinset", String(INBOX_DISMISSED_PAGE + 1));
    expect(
      await belowView(rows.last()),
      "SETUP: the list draws the first new row below its view"
    ).toBeGreaterThan(0);
  } finally {
    held.resolve();
    await context.close();
  }
});

for (const by of ["wheel", "touch"] as const) {
  test(`Done's last page leaves the page where the reader scrolled it by ${by}, after a resize from beside the reading pane to a phone's width while the page was held`, async ({
    browser,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
    await seedBulkReplyThreads({
      count: INBOX_DISMISSED_PAGE + 1,
      issueKey: issue.key,
      prefix: "Mirror",
    });
    await sql(
      `UPDATE user_threads SET dismissed_at = now() WHERE issue_key = ${sqlLiteral(issue.key)}`
    );
    const { context, page } = await aliceAt(
      browser,
      WIDE,
      by === "touch" ? { hasTouch: true } : {}
    );
    const held = Promise.withResolvers<void>();
    const asked = Promise.withResolvers<void>();
    try {
      await page.route(
        (url) =>
          url.pathname === "/api/v2/me/threads" &&
          url.searchParams.get("state") === "dismissed" &&
          url.searchParams.has("before"),
        async (route) => {
          asked.resolve();
          await held.promise;
          await route.continue();
        }
      );
      await page.goto("/?show=done");
      const rows = inboxList(page).locator("[data-inbox-row]");
      const more = page.locator('[data-inbox-show-more="done"]');
      await expect(rows.first()).toHaveAttribute("aria-setsize", String(INBOX_DISMISSED_PAGE));
      await more.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
      await page.keyboard.press("Enter");
      await asked.promise;
      await expect(more).toHaveText("Loading…");
      await page.setViewportSize({ height: 844, width: 390 });
      await expect(more).toBeFocused();
      const pageTop = () => page.evaluate(() => window.scrollY);
      const start = await settledValue("the page's place after the resize", pageTop);
      if (by === "touch") {
        await touchDrag(page, { x: 195, y: 620 }, { x: 195, y: 280 }, 0);
      } else {
        await inboxList(page).hover({ position: { x: 100, y: 100 } });
        await page.mouse.wheel(0, 530);
      }
      await expect.poll(pageTop).toBeGreaterThan(start + 200);
      const taken = await settledValue("the place the reader took the page to", pageTop);
      await expect(more).toBeFocused();
      held.resolve();
      await expect(more, "the last page takes Show more away").toHaveCount(0);
      await expect(rows.first()).toHaveAttribute("aria-setsize", String(INBOX_DISMISSED_PAGE + 1));
      expect(
        await settledValue("the page's place after the last page", pageTop),
        "the last page leaves the page where the reader took it"
      ).toBe(taken);
      await expect(
        page.locator(":focus").locator("xpath=ancestor-or-self::*[@data-inbox-row]"),
        "the focus stays on a row of the list"
      ).toHaveCount(1);
    } finally {
      held.resolve();
      await context.close();
    }
  });
}

async function doneLabelOptions(page: Page): Promise<Locator> {
  const fields = await openFilterFields(page);
  await setExpanded(
    "the Labels filter",
    fields.getByRole("button", { exact: true, name: "Filter by label" }),
    "open"
  );
  const options = page.getByRole("listbox", { name: "Labels options" });
  await expect(options).toHaveCount(1);
  return options;
}

const doneShown = (page: Page) => drawnIds(inboxList(page));

// SLOW(>=2s): fifty-two answers seeded, Done read at 1440 px by the field and by the address, then on a phone by touch.
test("Done's Labels field finds the answer under a label that stands past Done's first page, and says what to clear when nothing matches, at 1440 px and at 390 px by touch", async ({
  browser,
}) => {
  const seed = await seedLabeledAnswers();
  const { context, page } = await aliceAt(browser, WIDE);
  try {
    await page.goto("/?show=done");
    await expect(row(page, seed.newest)).toBeVisible();
    const options = await doneLabelOptions(page);
    await expect(
      options.getByRole("option"),
      "1440 px: the labels of Done's first page, with no count beside them"
    ).toHaveText(["ops"]);
    await options.getByRole("option", { name: /^ops$/i }).click();
    await expect(page).toHaveURL(/[?&]label=ops(&|$)/);
    await expect
      .poll(() => doneShown(page), {
        message: "1440 px: under ops, the newest answer and the one past Done's first page",
      })
      .toEqual([seed.newest, seed.beyond]);
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");

    await page.goto("/?show=done&label=frontend");
    await expect
      .poll(() => doneShown(page), {
        message: "1440 px: under Frontend, in any case, only the answer past Done's first page",
      })
      .toEqual([seed.beyond]);

    await page.goto("/?show=done&label=frontend&label=missing");
    await expect(
      page.getByRole("region", { name: "Inbox empty state" }),
      "1440 px: no answer carries Frontend and missing"
    ).toContainText("Nothing matches these filters");
  } finally {
    await context.close();
  }

  await withAlice(
    browser,
    async (phone) => {
      await phone.goto("/?show=done");
      await expect(row(phone, seed.newest)).toBeVisible();
      await phone.getByRole("button", { exact: true, name: "Inbox options" }).tap();
      await optionsSheet(phone).getByRole("button", { exact: true, name: "Filter by label" }).tap();
      const list = phone.getByRole("listbox", { name: "Labels options" });
      await list.getByRole("option", { name: /^ops$/i }).tap();
      await expect(phone).toHaveURL(/[?&]label=ops(&|$)/);
      await expect
        .poll(() => doneShown(phone), {
          message: "390 px: under ops, the newest answer and the one past Done's first page",
        })
        .toEqual([seed.newest, seed.beyond]);
    },
    devices["iPhone 13"]
  );
});

// SLOW(>=2s): fifty-two answers seeded and Done read once at 1440 px through answers stripped of their labels.
test("Done on an older server, whose rows carry no labels, offers no Labels field, sends no label=, and lists its rows as before, with a label in the address too", async ({
  browser,
}) => {
  const seed = await seedLabeledAnswers();
  const { context, page } = await aliceAt(browser, WIDE);
  const labeled: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname.startsWith("/api/") && url.searchParams.has("label")) {
      labeled.push(`${url.pathname}${url.search}`);
    }
  });
  for (const address of ["**/api/v2/me/answers**", "**/api/v2/me/threads**"]) {
    await page.route(address, async (route) => {
      const response = await route.fetch();
      const body: { items?: Record<string, unknown>[] | null } = await response.json();
      const items = (body.items ?? []).map(({ labels: _older, ...item }) => item);
      await route.fulfill({ json: { ...body, items }, response });
    });
  }
  try {
    await page.goto("/?show=done&label=ops");
    await expect(row(page, seed.newest)).toBeVisible();
    await expect(
      inboxList(page).locator("[data-inbox-row]").first(),
      "the first page of answers, as before, with the label in the address set aside"
    ).toHaveAttribute("aria-setsize", "50");
    const fields = await openFilterFields(page);
    await expect(fields.getByRole("button", { name: "Filter by label" })).toHaveCount(0);
    expect(labeled, "no read sent label=").toEqual([]);
  } finally {
    await context.close();
  }
});

test("beside the reading pane, End takes Done's list to its last row, and the focus stays in the list when the row it was on stops being drawn", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger freeze" });
  await seedDismissedThreads({ count: 60, issueKey: issue.key, prefix: "Ledger" });
  const { context, page } = await aliceAt(browser, WIDE);
  try {
    await page.goto("/?show=done");
    const list = inboxList(page);
    const rows = list.locator("[data-inbox-row]");
    await expect(rows.first()).toHaveAttribute("aria-setsize", "60");
    await rows.first().focus();
    const place = () => list.evaluate((box) => box.scrollTop);
    let before = await settledValue("the list's place", place);
    for (let press = 0; press < 4; press += 1) {
      await page.keyboard.press("End");
      const after = await settledValue("the list's place after End", place);
      if (after === before) break;
      before = after;
    }
    expect(
      await list.evaluate((box) => box.contains(document.activeElement)),
      "the focus stays in the list"
    ).toBe(true);
    expect(
      await list.evaluate((box) => box.scrollHeight - box.clientHeight - box.scrollTop),
      "End takes the list to its end"
    ).toBeLessThan(1);
    const last = list.locator('[data-inbox-row][aria-posinset="60"]');
    expect(
      await last.evaluate((node) => {
        const box = node.closest('[data-testid="inbox-list"]')?.getBoundingClientRect();
        const own = node.getBoundingClientRect();
        return box !== undefined && own.top >= box.top && own.bottom <= box.bottom;
      }),
      "the list's last row stands whole in view"
    ).toBe(true);
  } finally {
    await context.close();
  }
});
