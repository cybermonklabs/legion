/** @stack real each range ends in a dismiss, a restore or a snooze the server takes and the list
 *  reads again; a thread arrives live inside a run, and another tab's dismiss reaches the open
 *  page */
import type { MyRepliesResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  dismissInbox,
  patchIssue,
} from "./api";
import { isDismissedPage, pageIds, seedDismissedThreads } from "./dismissed-seed";
import { listTrigger, openFilterPanel, pickFromList } from "./filters";
import { describeFocus, frameAndTask, holdsFocus, tabTo } from "./focus";
import { drawer } from "./inbox-drawer";
import { pressDone } from "./inbox-filter";
import {
  DONE,
  inboxList,
  inboxPane,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import {
  asSession,
  replyRowId,
  seedBulkReplyThreads,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { bandHeadings, drawnIds } from "./inbox-view";
import { showLoadedRow } from "./inbox-window";
import { READING_PANE_WIDTH } from "./reading-pane";
import { type BrowserContext, expect, type Locator, type Page, type Request, test } from "./test";
import { asUser } from "./users";

const DISMISS_PATH = "/api/v1/me/inbox/dismiss";

const SNOOZE_PATH = /^\/api\/v1\/me\/asks\/([^/]+)\/snooze$/;

async function inboxPage(
  context: BrowserContext,
  address = "/",
  width = READING_PANE_WIDTH
): Promise<Page> {
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width });
  await page.goto(address);
  return page;
}

async function dismissedPage(
  context: BrowserContext,
  count: number,
  width = READING_PANE_WIDTH
): Promise<{ page: Page; loaded: string[] }> {
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width });
  const read = page.waitForResponse((response) => isDismissedPage(response));
  await page.goto("/?show=dismissed");
  const loaded = pageIds((await (await read).json()) as MyRepliesResponse);
  expect(loaded).toHaveLength(count);
  await expect(row(page, loaded[0] ?? "")).toBeVisible();
  return { loaded, page };
}

async function pickLoadedRow(page: Page, loaded: readonly string[], id: string): Promise<void> {
  await showLoadedRow(page, loaded, id);
  await expect(inboxPane(page)).toBeVisible();
  await row(page, id).locator("time").first().click();
  await expect(row(page, id)).toHaveAttribute("data-inbox-selected", "true");
  await page.mouse.move(0, 0);
}

function rows(within: Page | Locator): Locator {
  return inboxList(within).locator("[data-inbox-row]");
}

function row(page: Page, id: string): Locator {
  return inboxList(page).locator(`[data-inbox-row="${id}"]`);
}

function mark(page: Page, id: string): Locator {
  return row(page, id).getByRole("checkbox");
}

function markedIds(within: Page | Locator): Promise<string[]> {
  return rows(within).evaluateAll((nodes) =>
    nodes
      .filter((node) =>
        node.querySelector(
          'input[type="checkbox"]:not([aria-hidden="true"]):checked, button[role="checkbox"][aria-checked="true"]'
        )
      )
      .map((node) => node.getAttribute("data-inbox-row") ?? "")
  );
}

function bar(page: Page): Locator {
  return page.getByRole("toolbar", { name: "Selected rows" });
}

async function expectCount(page: Page, count: number): Promise<void> {
  await expect(bar(page).getByText(`${count} selected`, { exact: true })).toBeVisible();
}

async function barCount(page: Page): Promise<number | null> {
  if ((await bar(page).count()) === 0) return null;
  const counted = /(\d+) selected/.exec((await bar(page).textContent()) ?? "");
  return counted === null ? null : Number(counted[1]);
}

function watchDismisses(page: Page): Request[] {
  const posted: Request[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === DISMISS_PATH) {
      posted.push(request);
    }
  });
  return posted;
}

async function namedByPress(page: Page, press: () => Promise<void>): Promise<string[]> {
  const sent = page.waitForRequest(
    (request) => request.method() === "POST" && new URL(request.url()).pathname === DISMISS_PATH
  );
  await press();
  const request = await sent;
  await (await request.response())?.finished();
  const body: { threads?: string[] } = request.postDataJSON();
  return body.threads ?? [];
}

function scrollPositions(page: Page): Promise<{ list: number; window: number }> {
  return inboxList(page).evaluate((list) => ({ list: list.scrollTop, window: window.scrollY }));
}

function markInSight(page: Page, id: string): Promise<boolean> {
  return mark(page, id).evaluate((box) => {
    const list = box.closest('[data-testid="inbox-list"]');
    if (list === null) return false;
    const seen = list.getBoundingClientRect();
    const drawn = box.getBoundingClientRect();
    return drawn.top >= seen.top && drawn.bottom <= seen.bottom;
  });
}

function firstMarkInSight(page: Page): Promise<string | undefined> {
  return inboxList(page).evaluate((list) => {
    const seen = list.getBoundingClientRect();
    return [...list.querySelectorAll<HTMLElement>("[data-inbox-row]")].find((node) => {
      const box = node
        .querySelector('input[type="checkbox"]:not([aria-hidden="true"]), button[role="checkbox"]')
        ?.getBoundingClientRect();
      return box !== undefined && box.top >= seen.top && box.bottom <= seen.bottom;
    })?.dataset.inboxRow;
  });
}

const CUT_PX = 4;

const EDGE_SLACK_PX = 1;

const FOOT_PADDING_PX = 80;

type SightPart = "checkbox" | "row";

interface Sight {
  readonly bottom: number;
  readonly cutAbove: number;
  readonly cutBelow: number;
  readonly part: SightPart;
  readonly seenBottom: number;
  readonly seenTop: number;
  readonly top: number;
}

async function sightOf(page: Page, id: string, part: SightPart, up = 0): Promise<Sight> {
  const read = part === "row" ? row(page, id) : mark(page, id);
  const { bottom, seenBottom, seenTop, top } = await read.evaluate((box, by) => {
    const list = box.closest('[data-testid="inbox-list"]');
    if (list === null) throw new Error("the element is not in the Inbox list");
    const seen = list.getBoundingClientRect();
    const drawn = box.getBoundingClientRect();
    return {
      bottom: drawn.bottom - by,
      seenBottom: Math.min(seen.bottom, window.innerHeight),
      seenTop: Math.max(seen.top, 0),
      top: drawn.top - by,
    };
  }, up);
  return {
    bottom,
    cutAbove: Math.max(0, seenTop - top),
    cutBelow: Math.max(0, bottom - seenBottom),
    part,
    seenBottom,
    seenTop,
    top,
  };
}

function wholeInSight(sight: Sight): boolean {
  return sight.cutAbove <= EDGE_SLACK_PX && sight.cutBelow <= EDGE_SLACK_PX;
}

function sightWords(sight: Sight): string {
  return `the ${sight.part} stands from ${sight.top} to ${sight.bottom} px in the list's visible box from ${sight.seenTop} to ${sight.seenBottom} px, cut by ${sight.cutAbove} px at the top and by ${sight.cutBelow} px at the bottom`;
}

function rowsBelowSight(page: Page): Promise<string[]> {
  return inboxList(page).evaluate((list) => {
    const bottom = Math.min(list.getBoundingClientRect().bottom, window.innerHeight);
    return [...list.querySelectorAll<HTMLElement>("[data-inbox-row]")]
      .filter((node) => node.getBoundingClientRect().top >= bottom)
      .map((node) => node.dataset.inboxRow ?? "");
  });
}

function spaceOf(page: Page, first: string, after: string): Promise<number> {
  return inboxList(page).evaluate(
    (list, ids) => {
      const top = (id: string) =>
        list.querySelector(`[data-inbox-row="${id}"]`)?.getBoundingClientRect().top ?? Number.NaN;
      return top(ids.after) - top(ids.first);
    },
    { after, first }
  );
}

function listRoom(page: Page): Promise<{ above: number; below: number }> {
  return inboxList(page).evaluate((list) => ({
    above: list.scrollTop,
    below: list.scrollHeight - list.clientHeight - list.scrollTop,
  }));
}

async function selectWithKeys(page: Page, ids: readonly string[], to: number): Promise<void> {
  const from = ids.indexOf((await selectedRow(page).getAttribute("data-inbox-row")) ?? "");
  for (let at = from; at !== to; at += to > from ? 1 : -1) {
    await page.keyboard.press(to > from ? "j" : "k");
  }
  await expect(row(page, ids[to] ?? "")).toHaveAttribute("data-inbox-selected", "true");
}

type FocusKind = "body" | "checkbox" | "empty" | "other" | "row" | "stop";

async function focusWords(page: Page, order: readonly string[] = []): Promise<string> {
  const { inRow, kind } = await page.evaluate((): { inRow: string | null; kind: FocusKind } => {
    const active = document.activeElement;
    const inRow = active?.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? null;
    if (!(active instanceof HTMLElement) || active === document.body) {
      return { inRow, kind: "body" };
    }
    if (active.hasAttribute("data-inbox-row")) return { inRow, kind: "row" };
    if (inRow !== null && active.matches('input[type="checkbox"], [role="checkbox"]')) {
      return { inRow, kind: "checkbox" };
    }
    if (active.hasAttribute("data-inbox-empty")) return { inRow, kind: "empty" };
    if (active.dataset.testid === "inbox-list") return { inRow, kind: "stop" };
    return { inRow, kind: "other" };
  });
  const at = inRow === null ? -1 : order.indexOf(inRow);
  const which = at === -1 ? "a row" : `row ${at + 1}`;
  const words: Record<FocusKind, string> = {
    body: "the page's body",
    checkbox: `the checkbox of ${which}`,
    empty: "the list's empty message",
    other: inRow === null ? "an element in no row" : `an element inside ${which}`,
    row: `${which}'s own row`,
    stop: "the list's own stop",
  };
  return `${words[kind]} (${await describeFocus(page)})`;
}

const ROOT_WORDS = /^Select (Mirror root \d+)$/;

async function rootWords(page: Page, id: string, what: string): Promise<string> {
  const words = ROOT_WORDS.exec((await mark(page, id).getAttribute("aria-label")) ?? "")?.[1] ?? "";
  expect(words, `${what} draws its thread's root`).not.toBe("");
  return words;
}

async function expectSelected(page: Page, id: string, what: string): Promise<void> {
  const current = await inboxList(page)
    .locator('[data-inbox-row][aria-current="true"]')
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
  expect(current, `${what} (${id}) is the one row that reads as selected (aria-current)`).toEqual([
    id,
  ]);
  const words = await rootWords(page, id, what);
  await expect(
    inboxPane(page).locator("[data-inbox-thread-subject]"),
    `the reading pane shows ${what}'s thread`
  ).toHaveText(words);
}

function pressesOf(posted: readonly Request[]): { restore: boolean; threads: string[] }[] {
  return posted.map((request) => {
    const body: { restore?: boolean; threads?: string[] } = request.postDataJSON();
    return { restore: body.restore === true, threads: [...(body.threads ?? [])].sort() };
  });
}

async function markListEnd(
  page: Page,
  loaded: string[]
): Promise<{ drawn: string[]; landing: string; range: string[] }> {
  await expect(page).toHaveURL(/[?&]show=done(&|$)/);
  const drawn = loaded;
  expect(drawn.length, "the list loads at least five rows").toBeGreaterThanOrEqual(5);
  await showLoadedRow(page, loaded, loaded.at(-1) ?? "");
  const range = loaded.slice(-3);
  await mark(page, range[2] ?? "").click();
  await mark(page, range[0] ?? "").click({ modifiers: ["Shift"] });
  await page.mouse.move(0, 0);
  await expectCount(page, range.length);
  expect(await markedIds(page)).toEqual(range);
  await expect(
    bar(page).getByRole("button", { name: "Move to Inbox selected threads" }),
    "Done's bar offers Move to Inbox"
  ).toHaveCount(1);
  await expect(
    bar(page).getByRole("button", { name: "Dismiss selected threads" }),
    "Done's bar offers no Dismiss"
  ).toHaveCount(0);
  return { drawn, landing: drawn.at(-4) ?? "", range };
}

// SLOW(>=2s): a Dismiss, three snoozes and a Move to Inbox over ten seeded rows, then 300
test("a shift-click selects the drawn rows between two checkboxes", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const lease = await createIssue({ project: "CORE", title: "Lease handover" });
  await patchIssue(lease.key, { priority: 1 });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 3, issueKey: lease.key, prefix: "Lease" });
  await seedBulkReplyThreads({ count: 3, issueKey: mirror.key, olderThan: 1, prefix: "Mirror" });
  const canary = await createIssue({ project: "CORE", title: "Canary rollout" });
  await patchIssue(canary.key, { priority: 3 });
  const asks = [
    (await createAsk(canary.key, { question: "Ship the canary today?" }, asSession())).id,
  ];
  const amid = replyRowId(await seedCommentThread(canary.key, "Who holds the pager?", "I do."));
  asks.push((await createAsk(canary.key, { question: "Widen it tomorrow?" }, asSession())).id);
  asks.push((await createAsk(canary.key, { question: "Roll it back?" }, asSession())).id);

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const dismisses = watchDismisses(page);
    await expect(rows(page)).toHaveCount(10);
    expect(await bandHeadings(page)).toEqual(["P1 (3)", "P2 (3)", "P3 (4)"]);
    const drawn = await drawnIds(inboxList(page));

    const run = drawn.slice(1, 5);
    await mark(page, drawn[1] ?? "").click();
    await expectCount(page, 1);
    await mark(page, drawn[4] ?? "").click({ modifiers: ["Shift"] });
    await expect.poll(() => markedIds(page)).toEqual(run);
    await expectCount(page, run.length);

    const named = await namedByPress(page, () =>
      bar(page).getByRole("button", { name: "Dismiss selected threads" }).click()
    );
    expect([...named].sort()).toEqual([...run].sort());
    expect(dismisses).toHaveLength(1);
    await expect(rows(page)).toHaveCount(drawn.length - run.length);
    expect(await drawnIds(inboxList(page))).toEqual(drawn.filter((id) => !run.includes(id)));

    const band = drawn.slice(6);
    expect(band).toEqual([asks[2], asks[1], amid, asks[0]]);
    const snoozed: string[] = [];
    page.on("request", (request) => {
      const ask = SNOOZE_PATH.exec(new URL(request.url()).pathname)?.[1];
      if (request.method() === "PUT" && ask !== undefined) snoozed.push(ask);
    });
    await mark(page, band[0] ?? "").click();
    await mark(page, band[3] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, band.length);
    expect(await markedIds(page)).toEqual(band);
    await pickFromList(listTrigger(bar(page), "Snooze selected asks"), "Tomorrow");
    for (const ask of asks) await expect(row(page, ask)).toHaveCount(0);
    await expectCount(page, 1);
    expect([...snoozed].sort()).toEqual([...asks].sort());
    expect(dismisses).toHaveLength(1);
    await bar(page).getByRole("button", { name: "Clear selection" }).click();

    await pressDone(page, "done");
    await expect(page).toHaveURL(/[?&]show=done(&|$)/);
    await expect(rows(page)).toHaveCount(run.length);
    const loaded = await drawnIds(inboxList(page));
    const back = loaded.slice(0, 3);
    await mark(page, loaded[0] ?? "").click();
    await mark(page, loaded[2] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, back.length);
    expect(await markedIds(page)).toEqual(back);
    const restored = await namedByPress(page, () =>
      bar(page).getByRole("button", { name: "Move to Inbox selected threads" }).click()
    );
    expect([...restored].sort()).toEqual([...back].sort());
    expect(dismisses).toHaveLength(2);
    await expect(rows(page)).toHaveCount(loaded.length - back.length);
    await pressDone(page, "inbox");
    for (const id of back) await expect(row(page, id)).toBeVisible();

    const drill = await createIssue({ project: "CORE", title: "Dismissed drill" });
    await seedDismissedThreads({ count: 300, issueKey: drill.key, prefix: "Drill" });
    const firstPage = page.waitForResponse((response) => isDismissedPage(response));
    await page.goto("/?show=dismissed");
    await expect(page).toHaveURL(/[?&]show=done(&|$)/);
    const loadedIds = pageIds((await (await firstPage).json()) as MyRepliesResponse);
    expect(loadedIds).toHaveLength(200);
    await expect(rows(page).first()).toHaveAttribute("aria-setsize", String(loadedIds.length));
    const span = loadedIds.slice(0, 150);
    const spanFirst = span[0] ?? "";
    const spanLast = span.at(-1) ?? "";
    await expect(row(page, spanFirst)).toBeVisible();
    await mark(page, spanFirst).click();
    await expectCount(page, 1);
    await showLoadedRow(page, loadedIds, spanLast);
    await expect(row(page, spanLast)).toBeInViewport();
    await expect(row(page, spanFirst), "the range anchor is no longer drawn").toHaveCount(0);
    await mark(page, spanLast).click({ modifiers: ["Shift"] });
    await expect
      .poll(() => barCount(page), {
        message: `the bar counts the run of ${span.length} loaded rows`,
      })
      .toBe(span.length);
    const drawnSpan = await drawnIds(inboxList(page));
    expect(await markedIds(page)).toEqual(drawnSpan.filter((id) => span.includes(id)));
    const moved = await namedByPress(page, () =>
      bar(page).getByRole("button", { name: "Move to Inbox selected threads" }).click()
    );
    expect([...moved].sort()).toEqual([...span].sort());
    expect(dismisses).toHaveLength(3);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): fourteen seeded rows ranged by thirteen shift-clicks, a filter set and cleared, a
test("the anchor of a range is the row marked last without the shift key", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  const backup = await createIssue({ project: "CORE", title: "Backup window" });
  await patchIssue(backup.key, { priority: 3 });
  await seedBulkReplyThreads({ count: 8, issueKey: mirror.key, prefix: "Mirror" });
  await seedBulkReplyThreads({ count: 6, issueKey: backup.key, olderThan: 20, prefix: "Backup" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pageErrors: string[] = [];
    page.on("pageerror", (error) => pageErrors.push(`${error.name}: ${error.message}`));
    await page.setViewportSize({ height: 900, width: READING_PANE_WIDTH });
    await page.goto("/");
    await expect(rows(page)).toHaveCount(14);
    const drawn = await drawnIds(inboxList(page));
    const at = (n: number) => drawn[n - 1] ?? "";
    const rowsFrom = (first: number, last: number) => drawn.slice(first - 1, last);
    const clear = () => bar(page).getByRole("button", { name: "Clear selection" }).click();

    await mark(page, at(2)).click();
    await mark(page, at(9)).click({ modifiers: ["Shift"] });
    await expectCount(page, 8);
    await mark(page, at(5)).click({ modifiers: ["Shift"] });
    await expectCount(page, 4);
    expect(await markedIds(page)).toEqual(rowsFrom(2, 5));
    await clear();

    await selectRow(page, at(12));
    await page.mouse.move(0, 0);
    await page.keyboard.press("x");
    await expectCount(page, 1);
    await mark(page, at(2)).click();
    await mark(page, at(9)).click({ modifiers: ["Shift"] });
    await expectCount(page, 9);
    await mark(page, at(5)).click({ modifiers: ["Shift"] });
    await expectCount(page, 5);
    expect(await markedIds(page)).toEqual([...rowsFrom(2, 5), at(12)]);

    await mark(page, at(12)).click({ modifiers: ["Shift"] });
    await expect(bar(page)).toHaveCount(0);
    expect(await markedIds(page)).toEqual([]);

    await selectRow(page, at(6));
    await page.mouse.move(0, 0);
    await page.keyboard.press("x");
    await mark(page, at(8)).click({ modifiers: ["Shift"] });
    await expectCount(page, 3);
    expect(await markedIds(page)).toEqual(rowsFrom(6, 8));
    await mark(page, at(7)).click();
    await expectCount(page, 2);
    await mark(page, at(4)).click({ modifiers: ["Shift"] });
    await expectCount(page, 5);
    expect(await markedIds(page)).toEqual(rowsFrom(4, 8));

    await clear();
    await mark(page, at(9)).click({ modifiers: ["Shift"] });
    await expectCount(page, 1);
    expect(await markedIds(page)).toEqual([at(9)]);

    await bar(page).getByRole("button", { name: "Select all" }).click();
    await page.mouse.move(0, 0);
    await expect(bar(page)).toContainText("Every row selected");
    expect(await markedIds(page)).toEqual(drawn);
    await mark(page, at(3)).click({ modifiers: ["Shift"] });
    await expectCount(page, drawn.length - 1);
    expect(await markedIds(page)).toEqual(drawn.filter((id) => id !== at(3)));
    await mark(page, at(6)).click({ modifiers: ["Shift"] });
    await expectCount(page, drawn.length - 4);
    expect(await markedIds(page)).toEqual(drawn.filter((id) => !rowsFrom(3, 6).includes(id)));
    await clear();

    const alerts = page.getByRole("alert");
    const plantedAlert = await page.evaluateHandle(() => {
      const element = document.createElement("div");
      element.setAttribute("role", "alert");
      element.textContent = "Range selection alert probe";
      document.body.append(element);
      return element;
    });
    await expect(alerts, "the page's alert locator finds a planted alert").toHaveCount(1);
    await plantedAlert.evaluate((element) => element.remove());
    await plantedAlert.dispose();
    await mark(page, at(3)).click();
    await openFilterPanel(page);
    await page.getByRole("button", { name: "Filter by priority" }).click();
    await page
      .getByRole("listbox", { name: "Priority options" })
      .getByRole("option", { name: /^P3\b/ })
      .click();
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: "Filter" })).toHaveCount(0);
    await expect(rows(page)).toHaveCount(6);
    const filtered = await drawnIds(inboxList(page));
    expect(filtered.length).toBeGreaterThan(1);
    expect(filtered.length).toBeLessThan(drawn.length);
    expect(filtered).not.toContain(at(3));
    await mark(page, filtered[1] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, 1);
    await mark(page, filtered[3] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, 3);
    expect(await markedIds(page)).toEqual(filtered.slice(1, 4));
    await expect(alerts, "no alert after changing the range with the anchor hidden").toHaveCount(0);
    await openFilterPanel(page);
    const clearingPanel = page.getByRole("dialog", { name: "Filter" });
    await clearingPanel.getByRole("button", { name: "Clear filters" }).click();
    await page.keyboard.press("Escape");
    await expect(clearingPanel).toHaveCount(0);
    await expect(rows(page)).toHaveCount(drawn.length);
    await clear();

    await mark(page, at(7)).click();
    const arrived = replyRowId(
      await seedCommentThread(backup.key, "Backup root new", "Backup reply new")
    );
    await expect(rows(page)).toHaveCount(drawn.length + 1);
    const withArrival = await drawnIds(inboxList(page));
    expect(withArrival.indexOf(arrived)).toBe(withArrival.indexOf(at(8)) + 1);
    await mark(page, at(10)).click({ modifiers: ["Shift"] });
    const counted = [at(7), at(8), arrived, at(9), at(10)];
    await expectCount(page, counted.length);
    expect(await markedIds(page)).toEqual(counted);
    const named = await namedByPress(page, () =>
      bar(page).getByRole("button", { name: "Dismiss selected threads" }).click()
    );
    expect([...named].sort()).toEqual([...counted].sort());
    await expect(rows(page)).toHaveCount(withArrival.length - counted.length);

    const left = await drawnIds(inboxList(page));
    const [anchor, , held, , hand] = left;
    if (anchor === undefined || held === undefined || hand === undefined) {
      throw new Error(`the list draws too few rows: ${left.join(", ")}`);
    }
    await mark(page, held).click();
    await mark(page, anchor).click();
    await expectCount(page, 2);
    await selectRow(page, hand);
    await page.mouse.move(0, 0);
    await page.keyboard.press("Escape");
    await expect(page.locator("body")).toBeFocused();
    await row(page, held).locator("time").first().hover();
    const other = await inboxPage(alice);
    await selectRow(other, held);
    await other.locator(`[data-inbox-dismiss="${held}"]`).first().click();
    await expect(row(other, held)).toHaveCount(0);
    await other.close();
    await expectCount(page, 1);
    await expect(row(page, held)).toBeVisible();
    await page.keyboard.press("Shift+X");
    const run = left.slice(0, 5).filter((id) => id !== held);
    await expectCount(page, run.length);
    expect(await markedIds(page)).toEqual(run);
    await expect(row(page, held)).toBeVisible();
    expect(pageErrors, "uncaught page errors during range selection").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 300 threads seeded in one statement and drawn by five presses of Show more, then
test("one Dismiss over a range of 300 rows is one request", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 300, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const dismisses = watchDismisses(page);
    await expect(rows(page)).toHaveCount(50);
    for (let shown = 100; shown <= 300; shown += 50) {
      await page.locator('[data-inbox-show-more="P2"]').click();
      await expect(rows(page)).toHaveCount(shown);
    }
    expect(await bandHeadings(page)).toEqual(["P2 (300)"]);
    const drawn = await drawnIds(inboxList(page));
    await mark(page, drawn[0] ?? "").click();
    await mark(page, drawn[299] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, 300);
    const named = await namedByPress(page, () =>
      bar(page).getByRole("button", { name: "Dismiss selected threads" }).click()
    );
    expect(named).toHaveLength(300);
    expect([...named].sort()).toEqual([...drawn].sort());
    await expect(rows(page)).toHaveCount(0);
    expect(dismisses).toHaveLength(1);

    const lease = await createIssue({ project: "CORE", title: "Lease handover" });
    await patchIssue(lease.key, { priority: 1 });
    await seedBulkReplyThreads({ count: 60, issueKey: lease.key, prefix: "Lease" });
    const ask = (await createAsk(mirror.key, { question: "Hold the mirror?" }, asSession())).id;
    await seedBulkReplyThreads({ count: 3, issueKey: mirror.key, olderThan: 700, prefix: "Late" });
    const backup = await createIssue({ project: "CORE", title: "Backup window" });
    await patchIssue(backup.key, { priority: 3 });
    await seedBulkReplyThreads({ count: 4, issueKey: backup.key, prefix: "Backup" });
    await page.reload();
    await expect(rows(page)).toHaveCount(50 + 4 + 4);
    await page.route("**/api/v1/me/asks/*/snooze", () => undefined);
    await selectRow(page, ask);
    await pickFromList(page.locator("[data-inbox-snooze]").first(), "Tomorrow");
    await inboxList(page)
      .getByRole("button", { name: /^P2 \(/ })
      .click();
    expect(await bandHeadings(page)).toEqual(["P1 (60)", "P2 (4)", "P3 (4)"]);
    await expect(rows(page)).toHaveCount(50 + 1 + 4);
    await expect(row(page, ask)).toBeVisible();
    const across = await drawnIds(inboxList(page));
    await mark(page, across[0] ?? "").click();
    await mark(page, across.at(-1) ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, across.length);
    expect(await markedIds(page)).toEqual(across);
    expect(across).toContain(ask);
    await page.locator('[data-inbox-show-more="P1"]').click();
    await expect(rows(page)).toHaveCount(across.length + 10);
    await inboxList(page)
      .getByRole("button", { name: /^P2 \(/ })
      .click();
    await expect(rows(page)).toHaveCount(across.length + 10 + 3);
    expect(await markedIds(page)).toEqual(across);
    await expectCount(page, across.length);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): ten seeded rows ranged from the keyboard in four ways, and the help and the palette
test("the keyboard makes the same range from the anchor", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 10, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    await expect(rows(page)).toHaveCount(10);
    const drawn = await drawnIds(inboxList(page));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[0] ?? "");
    const spoken = page.locator("[data-inbox-selection-count]");
    await expect(spoken).toHaveCount(1);
    await expect(spoken).toHaveAttribute("role", "status");
    await expect(spoken).toHaveText("");
    await page.mouse.move(0, 0);
    await page.locator("body").focus();

    await selectWithKeys(page, drawn, 1);
    await page.keyboard.press("x");
    await selectWithKeys(page, drawn, 6);
    await page.keyboard.press("Shift+X");
    await expectCount(page, 6);
    expect(await markedIds(page)).toEqual(drawn.slice(1, 7));
    await expect(spoken).toHaveText("6 rows selected");
    await expect(page.getByText("6 selected", { exact: true })).toHaveCount(1);

    await selectWithKeys(page, drawn, 1);
    for (let pressed = 0; pressed < 3; pressed += 1) await page.keyboard.press("Shift+J");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[4] ?? "");
    await expectCount(page, 4);
    expect(await markedIds(page)).toEqual(drawn.slice(1, 5));
    await page.keyboard.press("Shift+K");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[3] ?? "");
    await expectCount(page, 3);
    expect(await markedIds(page)).toEqual(drawn.slice(1, 4));
    await expect(spoken).toHaveText("3 rows selected");

    await page.locator("body").focus();
    await page.keyboard.press("?");
    const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    const inbox = help.getByRole("region", { name: "Inbox" });
    for (const [label, key] of [
      [
        "Select or deselect the rows from the last one marked or unmarked without Shift to the selected row",
        "Shift+X",
      ],
      ["Next row, taking the range to it", "Shift+J"],
      ["Previous row, taking the range to it", "Shift+K"],
    ] as const) {
      await expect(
        inbox.getByRole("listitem").filter({ hasText: label }).locator("kbd")
      ).toHaveText([key]);
    }
    await page.keyboard.press("Escape");
    await expect(help).toHaveCount(0);
    await page.locator("body").focus();
    await page.keyboard.press("Control+k");
    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    await expect(actions).toBeVisible();
    await expect(actions.getByRole("option", { name: "Search asks" })).toHaveCount(1);
    for (const label of [
      "Select or deselect the selected row",
      "Select or deselect the rows from the last one marked or unmarked without Shift to the selected row",
      "Next row, taking the range to it",
      "Previous row, taking the range to it",
    ]) {
      await expect(actions.getByRole("option", { name: label })).toHaveCount(0);
    }
    await page.keyboard.press("Escape");
    await bar(page).getByRole("button", { name: "Clear selection" }).click();
    await page.mouse.move(0, 0);
    await expect(spoken).toHaveText("");

    await page.locator("body").focus();
    await page.keyboard.press("Shift+J");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[4] ?? "");
    await expect(bar(page)).toHaveCount(0);
    expect(await markedIds(page)).toEqual([]);
    await mark(page, drawn[7] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, 1);
    expect(await markedIds(page)).toEqual([drawn[7]]);
    await bar(page).getByRole("button", { name: "Clear selection" }).click();
    await page.mouse.move(0, 0);
    await expect(bar(page)).toHaveCount(0);

    await mark(page, drawn[1] ?? "").focus();
    await page.keyboard.press("Space");
    await expectCount(page, 1);
    await mark(page, drawn[6] ?? "").focus();
    await page.keyboard.press("Shift+Space");
    await expectCount(page, 6);
    expect(await markedIds(page)).toEqual(drawn.slice(1, 7));
  } finally {
    await alice.close();
  }
});
// SLOW(>=2s): six seeded reply threads, two runs marked and moved by key, and one Clear between.
test("Shift+K back onto the anchor, or at the list's top, keeps the anchor's own mark", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 6, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    await expect(rows(page)).toHaveCount(6);
    const drawn = await drawnIds(inboxList(page));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[0] ?? "");
    await page.mouse.move(0, 0);
    await page.locator("body").focus();

    await selectWithKeys(page, drawn, 1);
    await page.keyboard.press("x");
    await expectCount(page, 1);
    await page.keyboard.press("Shift+J");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[2] ?? "");
    await expectCount(page, 2);
    expect(await markedIds(page)).toEqual(drawn.slice(1, 3));
    await page.keyboard.press("Shift+K");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[1] ?? "");
    await expect.poll(() => markedIds(page)).toEqual([drawn[1]]);
    await expectCount(page, 1);
    await bar(page).getByRole("button", { name: "Clear selection" }).click();
    await page.mouse.move(0, 0);
    await expect(bar(page)).toHaveCount(0);

    await page.locator("body").focus();
    await selectWithKeys(page, drawn, 0);
    await page.keyboard.press("x");
    await expectCount(page, 1);
    await page.keyboard.press("Shift+K");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[0] ?? "");
    await expect.poll(() => markedIds(page)).toEqual([drawn[0]]);
    await expectCount(page, 1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): twelve seeded rows drawn as cards in the drawer, a shift-click ten rows down, then a
test("a shift-click selects no text and keeps the focus on its checkbox", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 12, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice, "/agents", READING_PANE_WIDTH - 256);
    await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("i");
    await expect(drawer(page)).toBeVisible();
    await expect(rows(page)).toHaveCount(12);
    const drawn = await drawnIds(inboxList(page));
    const selectedText = () => page.evaluate(() => window.getSelection()?.toString() ?? "");

    const words = row(page, drawn[2] ?? "")
      .getByRole("paragraph")
      .filter({ hasText: /^Mirror root \d+$/ });

    await mark(page, drawn[0] ?? "").click();
    await words.click();
    const caretInWords = await words.evaluate((element) => {
      const selection = window.getSelection();
      const anchor = selection?.anchorNode;
      return (
        selection?.isCollapsed && anchor?.nodeType === Node.TEXT_NODE && element.contains(anchor)
      );
    });
    expect(caretInWords, "the plain click leaves a collapsed caret in the third row's quote").toBe(
      true
    );
    await mark(page, drawn[10] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, 11);
    expect(await selectedText(), "the page's selected text").toBe("");
    expect(
      await holdsFocus(mark(page, drawn[10] ?? "")),
      `the shift-clicked checkbox holds the focus; the focus is on ${await describeFocus(page)}`
    ).toBe(true);

    await words.scrollIntoViewIfNeeded();
    const box = await words.boundingBox();
    if (box === null) throw new Error("the row's quoted words are not drawn");
    await page.mouse.move(box.x + 1, box.y + box.height / 2);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width - 1, box.y + box.height / 2, { steps: 5 });
    await page.mouse.up();
    expect(await selectedText(), "the text a drag across the row's words selects").toBe(
      (await words.textContent()) ?? ""
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): twelve seeded rows, a range of six made and dismissed from the keyboard, then a
test("a range Dismiss hands the focus to a row that stays", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 12, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    await expect(rows(page)).toHaveCount(12);
    const drawn = await drawnIds(inboxList(page));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[0] ?? "");
    await page.mouse.move(0, 0);
    await page.locator("body").focus();

    await selectWithKeys(page, drawn, 2);
    await page.keyboard.press("x");
    await selectWithKeys(page, drawn, 7);
    await page.keyboard.press("Shift+X");
    await expectCount(page, 6);
    expect(await markedIds(page), "the range is rows 3 to 8").toEqual(drawn.slice(2, 8));
    const dismiss = bar(page).getByRole("button", { name: "Dismiss selected threads" });
    await tabTo(page, dismiss, "the bar's Dismiss", 80);
    const place = drawn[8] ?? "";
    const space = await spaceOf(page, drawn[2] ?? "", place);
    const coming = await sightOf(page, place, "row", space);
    expect(
      wholeInSight(coming),
      `once the six have gone, row 9 stands whole in the list's visible box; ${sightWords(coming)}`
    ).toBe(true);
    const before = await scrollPositions(page);
    await page.keyboard.press("Enter");
    for (const id of drawn.slice(2, 8)) await expect(row(page, id)).toHaveCount(0);

    await frameAndTask(page);
    expect(await drawnIds(inboxList(page))).toEqual([...drawn.slice(0, 2), ...drawn.slice(8)]);
    expect(
      await holdsFocus(row(page, place)),
      `the focus is on row 9's own row (${place}), not on its checkbox; it is on ${await focusWords(page, drawn)}`
    ).toBe(true);
    await expectSelected(page, place, "row 9");
    expect(
      await scrollPositions(page),
      "the list's and the window's scroll, which a landing on row 9 in sight leaves as they were"
    ).toEqual(before);

    const [kept, gone] = [drawn[9] ?? "", drawn[10] ?? ""];
    await mark(page, kept).click();
    await mark(page, gone).click();
    await expectCount(page, 2);
    await expect(mark(page, gone)).toBeFocused();
    const standing = await drawnIds(inboxList(page));
    const still = await scrollPositions(page);
    const other = await inboxPage(alice);
    await selectRow(other, gone);
    await other.locator(`[data-inbox-dismiss="${gone}"]`).first().click();
    await expect(row(other, gone)).toHaveCount(0);
    await other.close();
    await expectCount(page, 1);
    await frameAndTask(page);
    expect(await drawnIds(inboxList(page)), "the held row is drawn in its place").toEqual(standing);
    expect(
      await holdsFocus(mark(page, gone)),
      `the focus stays on the held row's checkbox; it is on ${await describeFocus(page)}`
    ).toBe(true);
    expect(await scrollPositions(page)).toEqual(still);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): thirty-two dismissed threads seeded and Done loaded, a range of four
test("a range action whose rows stood above the view hands the focus to the row after them and shows it whole", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  const count = 32;
  await seedDismissedThreads({ count, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const { page, loaded: drawn } = await dismissedPage(alice, count);
    const dismisses = watchDismisses(page);
    const box = inboxList(page);
    expect(drawn.length, "the Dismissed list loads at least ten rows").toBeGreaterThanOrEqual(10);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[0] ?? "");
    const range = drawn.slice(0, 4);
    const landing = drawn[4] ?? "";
    await mark(page, range[0] ?? "").click();
    await mark(page, range[3] ?? "").click({ modifiers: ["Shift"] });
    await page.mouse.move(0, 0);
    await expectCount(page, 4);
    expect(await markedIds(page)).toEqual(range);
    await expect(
      bar(page).getByRole("button", { name: "Move to Inbox selected threads" }),
      "Done's bar offers Move to Inbox"
    ).toHaveCount(1);

    const space = await spaceOf(page, range[0] ?? "", landing);
    expect(space, `the four take ${space} px of the list`).toBeGreaterThan(0);
    const placing = await sightOf(page, landing, "row");
    await box.evaluate(
      (list, by) => {
        list.scrollTop += by;
      },
      placing.top - (placing.seenTop - CUT_PX)
    );
    await frameAndTask(page);
    const above = await box.evaluate((list) => {
      const top = Math.max(list.getBoundingClientRect().top, 0);
      return [...list.querySelectorAll<HTMLElement>("[data-inbox-row]")]
        .filter((node) => node.getBoundingClientRect().bottom <= top)
        .map((node) => node.dataset.inboxRow ?? "");
    });
    expect(
      above,
      "the four, the selected row among them, and no other row stand wholly above the view"
    ).toEqual(range);
    const now = await sightOf(page, landing, "row");
    expect(
      Math.abs(now.cutAbove - CUT_PX),
      `the row after the four stands cut by the list's top edge by ${CUT_PX} px; ${sightWords(now)}`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    const coming = await sightOf(page, landing, "row", space);
    const cut = coming.cutAbove;
    expect(
      coming.bottom,
      `once the four have gone, the row after them stands wholly above the view, its top edge ${cut} px above the view's; ${sightWords(coming)}`
    ).toBeLessThanOrEqual(coming.seenTop);
    const room = await listRoom(page);
    expect(
      room.below,
      `the list can scroll ${room.below} px further down, at least the ${space} px the four take`
    ).toBeGreaterThanOrEqual(space);
    expect(
      room.above,
      `the list is scrolled ${room.above} px from its top, at least the cut of ${cut} px`
    ).toBeGreaterThanOrEqual(cut - EDGE_SLACK_PX);
    const before = await scrollPositions(page);
    await bar(page).getByRole("button", { name: "Move to Inbox selected threads" }).click();
    for (const id of range) await expect(row(page, id)).toHaveCount(0);
    await frameAndTask(page);

    expect(
      await holdsFocus(row(page, landing)),
      `the focus is on the row after the four (${landing}); it is on ${await focusWords(page, drawn)}`
    ).toBe(true);
    await expectSelected(page, landing, "the row after the four");
    const shown = await sightOf(page, landing, "row");
    expect(
      wholeInSight(shown),
      `the row after the four stands whole in the list's visible box, shown by a scroll up of the cut of ${cut} px read before the press; ${sightWords(shown)}`
    ).toBe(true);
    expect(
      Math.abs(shown.top - shown.seenTop),
      `the row after the four stands with its top edge at the view's top edge; ${sightWords(shown)}`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    const after = await scrollPositions(page);
    expect(
      Math.abs(before.list - after.list - cut),
      `the list scrolled up by ${before.list - after.list} px, from ${before.list} to ${after.list}; want the cut of ${cut} px and no more`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    expect(after.window, `the window's scroll, ${before.window} before the press`).toBe(
      before.window
    );
    await expect
      .poll(() => pressesOf(dismisses), {
        message: "one press of Move to Inbox put the four back",
      })
      .toEqual([{ restore: true, threads: [...range].sort() }]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): thirty-two dismissed threads seeded and Done loaded, its last three
test("a range action on the list's last rows hands the focus to the row before them and shows it whole", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  const count = 32;
  await seedDismissedThreads({ count, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const { page, loaded } = await dismissedPage(alice, count);
    const dismisses = watchDismisses(page);
    const { landing, range } = await markListEnd(page, loaded);

    const placing = await sightOf(page, landing, "row");
    await inboxList(page).evaluate(
      (list, by) => {
        list.scrollTop += by;
      },
      placing.bottom - (placing.seenBottom + CUT_PX)
    );
    await frameAndTask(page);
    const cut = await sightOf(page, landing, "row");
    expect(
      Math.abs(cut.cutBelow - CUT_PX),
      `the row before the three stands cut by the list's bottom edge by ${CUT_PX} px; ${sightWords(cut)}`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    expect(
      await rowsBelowSight(page),
      "the three, and no other row, stand wholly below the view"
    ).toEqual(range);
    const freed = (await sightOf(page, range.at(-1) ?? "", "row")).bottom - cut.bottom;
    const room = await listRoom(page);
    expect(
      room.below - freed,
      `once the three have gone, and their ${freed} px with them, the list can scroll ${room.below - freed} px further down, at least the cut of ${cut.cutBelow} px`
    ).toBeGreaterThanOrEqual(cut.cutBelow - EDGE_SLACK_PX);
    const before = await scrollPositions(page);
    await bar(page).getByRole("button", { name: "Move to Inbox selected threads" }).click();
    for (const id of range) await expect(row(page, id)).toHaveCount(0);
    await frameAndTask(page);

    expect(
      await holdsFocus(row(page, landing)),
      `the focus is on the row before the three (${landing}); it is on ${await focusWords(page)}`
    ).toBe(true);
    await expectSelected(page, landing, "the row before the three");
    const shown = await sightOf(page, landing, "row");
    expect(
      wholeInSight(shown),
      `the row before the three stands whole in the list's visible box, shown by a scroll down of the cut of ${cut.cutBelow} px read before the press; ${sightWords(shown)}`
    ).toBe(true);
    expect(
      Math.abs(shown.bottom - shown.seenBottom),
      `the row before the three stands with its bottom edge at the view's bottom edge; ${sightWords(shown)}`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    const after = await scrollPositions(page);
    expect(
      Math.abs(after.list - before.list - cut.cutBelow),
      `the list scrolled down by ${after.list - before.list} px, from ${before.list} to ${after.list}; want the cut of ${cut.cutBelow} px and no more`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    expect(after.window, `the window's scroll, ${before.window} before the press`).toBe(
      before.window
    );
    await expect
      .poll(() => pressesOf(dismisses), {
        message: "one press of Move to Inbox put the three back",
      })
      .toEqual([{ restore: true, threads: [...range].sort() }]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): forty seeded rows, one marked, the list scrolled back to its top and Clear
test("the return to the row marked last takes the least scroll to its checkbox", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  const count = 40;
  await seedBulkReplyThreads({ count, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    await expect(rows(page)).toHaveCount(count);
    const drawn = await drawnIds(inboxList(page));

    const marked = drawn[20] ?? "";
    await mark(page, marked).click();
    await page.mouse.move(0, 0);
    await expectCount(page, 1);
    await inboxList(page).evaluate((list) => {
      list.scrollTop = 0;
    });
    await frameAndTask(page);
    const below = await rowsBelowSight(page);
    expect(
      drawn.slice(20).filter((id) => !below.includes(id)),
      "row 21 and every row after it stand wholly below the view; these do not"
    ).toEqual([]);

    const standing = await drawnIds(inboxList(page));
    const before = await scrollPositions(page);
    await bar(page).getByRole("button", { name: "Clear selection" }).click();
    await expect(bar(page)).toHaveCount(0);
    await frameAndTask(page);
    expect(await drawnIds(inboxList(page)), "Clear selection took no row away").toEqual(standing);
    expect(
      await holdsFocus(mark(page, marked)),
      `the focus is on row 21's checkbox, the row marked last; it is on ${await describeFocus(page)}`
    ).toBe(true);
    const shown = await sightOf(page, marked, "checkbox");
    expect(
      wholeInSight(shown),
      `row 21's checkbox stands whole in the list's visible box; ${sightWords(shown)}`
    ).toBe(true);
    expect(
      Math.abs(shown.bottom - shown.seenBottom),
      `row 21's checkbox stands with its bottom edge at the view's bottom edge; ${sightWords(shown)}`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    const after = await scrollPositions(page);
    expect(after.window, `the window's scroll, ${before.window} before the press`).toBe(
      before.window
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): thirty-two dismissed threads seeded and Done loaded, its last three
test("a range action whose next row stands wholly out of sight lands on that row and shows it whole", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  const count = 32;
  await seedDismissedThreads({ count, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const { page, loaded } = await dismissedPage(alice, count);
    const dismisses = watchDismisses(page);
    const { drawn, landing, range } = await markListEnd(page, loaded);
    const previous = drawn.at(-5) ?? "";

    const placing = await sightOf(page, landing, "row");
    const height = placing.bottom - placing.top;
    await inboxList(page).evaluate(
      (list, by) => {
        list.scrollTop += by;
      },
      placing.top - (placing.seenBottom + height + CUT_PX)
    );
    await frameAndTask(page);
    const out = await sightOf(page, landing, "row");
    expect(
      out.top - out.seenBottom,
      `the row before the three stands wholly below the view, its top edge at least its own height of ${height} px below the view's bottom edge; ${sightWords(out)}`
    ).toBeGreaterThanOrEqual(height);
    const near = await sightOf(page, previous, "row");
    expect(
      near.top < near.seenBottom && near.bottom > near.seenTop,
      `the row before the landing row (${previous}) stands in sight; ${sightWords(near)}`
    ).toBe(true);
    expect(
      await rowsBelowSight(page),
      "the landing row and the three, and no other row, stand wholly below the view"
    ).toEqual([landing, ...range]);
    const freed = (await sightOf(page, range.at(-1) ?? "", "row")).bottom - out.bottom;
    const room = await listRoom(page);
    expect(
      room.below - freed,
      `once the three have gone, and their ${freed} px with them, the list can scroll ${room.below - freed} px further down, at least the cut of ${out.cutBelow} px`
    ).toBeGreaterThanOrEqual(out.cutBelow - EDGE_SLACK_PX);
    const before = await scrollPositions(page);
    await bar(page).getByRole("button", { name: "Move to Inbox selected threads" }).click();
    for (const id of range) await expect(row(page, id)).toHaveCount(0);
    await frameAndTask(page);

    expect(
      await holdsFocus(row(page, landing)),
      `the focus is on the row before the three (${landing}), which stood wholly out of sight, and not on a row in sight such as ${previous}; it is on ${await focusWords(page)}`
    ).toBe(true);
    await expectSelected(page, landing, "the row before the three");
    const shown = await sightOf(page, landing, "row");
    expect(
      wholeInSight(shown),
      `the row before the three stands whole in the list's visible box, shown by a scroll down of the cut of ${out.cutBelow} px read before the press; ${sightWords(shown)}`
    ).toBe(true);
    expect(
      Math.abs(shown.bottom - shown.seenBottom),
      `the row before the three stands with its bottom edge at the view's bottom edge; ${sightWords(shown)}`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    const after = await scrollPositions(page);
    expect(after.window, `the window's scroll, ${before.window} before the press`).toBe(
      before.window
    );
    await expect
      .poll(() => pressesOf(dismisses), {
        message: "one press of Move to Inbox put the three back",
      })
      .toEqual([{ restore: true, threads: [...range].sort() }]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): sixteen seeded short rows at 390x664, two marked, the window scrolled, one Dismiss
test("at 390 px a landing the press leaves cut at the window's foot scrolls by the cut alone", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  let count = 16;
  await seedBulkReplyThreads({ count, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const phone = { height: 664, width: 390 };
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto("/");
    await expect(rows(page)).toHaveCount(count);
    const [firstTop, secondTop] = await rows(page).evaluateAll((nodes) =>
      nodes.slice(0, 2).map((node) => node.getBoundingClientRect().top)
    );
    const pitch = (secondTop ?? 0) - (firstTop ?? 0);
    expect(pitch, "the rows stand one under another").toBeGreaterThan(0);
    const landingAt = Math.max(
      11,
      Math.ceil((phone.height + CUT_PX + EDGE_SLACK_PX - (firstTop ?? 0)) / pitch) + 2
    );
    const wanted = landingAt + Math.ceil(phone.height / pitch) + 2;
    if (wanted > count) {
      await seedBulkReplyThreads({
        count: wanted - count,
        issueKey: mirror.key,
        olderThan: 2 * count + 2,
        prefix: "Mirror later",
      });
      count = wanted;
      await page.reload();
      await expect(rows(page)).toHaveCount(count);
    }
    const drawn = await drawnIds(inboxList(page));
    expect(
      await page.evaluate(() => getComputedStyle(document.documentElement).scrollPaddingBottom),
      "the page's scroll padding at its foot"
    ).toBe(`${FOOT_PADDING_PX}px`);

    const above = drawn[0] ?? "";
    const last = drawn[landingAt - 1] ?? "";
    const landing = drawn[landingAt] ?? "";
    await mark(page, above).click();
    await page.mouse.move(0, 0);
    await expectCount(page, 1);
    await row(page, last).focus();
    await page.keyboard.press("x");
    await expectCount(page, 2);
    expect(await markedIds(page)).toEqual([above, last]);
    const up = (await spaceOf(page, above, drawn[1] ?? "")) + (await spaceOf(page, last, landing));
    expect(up, `the two marks take ${up} px of the page`).toBeGreaterThan(0);

    const placing = await sightOf(page, landing, "row", up);
    const scroll = placing.bottom - (phone.height + CUT_PX + EDGE_SLACK_PX);
    await page.evaluate((by) => window.scrollBy(0, by), scroll);
    await frameAndTask(page);
    const coming = await sightOf(page, landing, "row", up);
    expect(
      coming.seenBottom,
      `the list reaches below the window, so the window's bottom edge cuts row 12; ${sightWords(coming)}`
    ).toBe(phone.height);
    expect(
      coming.cutBelow,
      `once both have gone, row 12 stands cut by the window's bottom edge by at least ${CUT_PX} px; ${sightWords(coming)}`
    ).toBeGreaterThanOrEqual(CUT_PX);
    expect(
      coming.top,
      `once both have gone, part of row 12 stands in sight above the window's bottom edge; ${sightWords(coming)}`
    ).toBeLessThan(coming.seenBottom);
    const aboveFoot = await row(page, above).evaluate((box) => box.getBoundingClientRect().bottom);
    expect(
      aboveFoot,
      "the first row stands wholly above the window: its bottom edge, in px from the window's top"
    ).toBeLessThanOrEqual(0);
    expect(
      (await rowsBelowSight(page))[0],
      "row 11, the row marked last, is the first row wholly below the window"
    ).toBe(last);
    const room = await page.evaluate(
      () => document.documentElement.scrollHeight - window.innerHeight - window.scrollY
    );
    expect(
      room - up,
      `once both have gone the window can scroll ${room - up} px further, more than the cut and the ${FOOT_PADDING_PX} px foot padding`
    ).toBeGreaterThan(coming.cutBelow + FOOT_PADDING_PX);
    const before = await scrollPositions(page);
    await bar(page).getByRole("button", { name: "Dismiss selected threads" }).click();
    await page.mouse.move(0, 0);
    for (const id of [above, last]) await expect(row(page, id)).toHaveCount(0);
    await frameAndTask(page);

    expect(
      await drawnIds(inboxList(page)),
      "the press took the two marks away and no other row"
    ).toEqual(drawn.filter((id) => id !== above && id !== last));
    expect(
      await holdsFocus(row(page, landing)),
      `the focus is on row 12's own row (${landing}), the row after the two, and not on its checkbox; it is on ${await focusWords(page, drawn)}`
    ).toBe(true);
    const shown = await sightOf(page, landing, "row");
    expect(
      wholeInSight(shown),
      `row 12 stands whole in the window, shown by a scroll down of the cut of ${coming.cutBelow} px read before the press; ${sightWords(shown)}`
    ).toBe(true);
    const after = await scrollPositions(page);
    expect(
      Math.abs(after.window - before.window - coming.cutBelow),
      `the window scrolled down by ${after.window - before.window} px, from ${before.window} to ${after.window}; want the cut of ${coming.cutBelow} px alone, where a scroll that kept the ${FOOT_PADDING_PX} px foot padding goes ${coming.cutBelow + FOOT_PADDING_PX} px`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    expect(
      Math.abs(shown.bottom - shown.seenBottom),
      `row 12 stands with its bottom edge at the window's bottom edge; ${sightWords(shown)}`
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);

    await expect(
      inboxList(page).locator("[data-inbox-row][aria-current]"),
      "a row carries aria-current at 390 px, where no row is drawn as selected"
    ).toHaveCount(0);
    await page.keyboard.press("x");
    await expectCount(page, 1);
    expect(
      await markedIds(page),
      "x marks row 12, the row that holds the focus, and no other row"
    ).toEqual([landing]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): twelve seeded rows, rows 10 and 12 marked around an unmarked row 11, and one
test("a range action with an unmarked row between its last rows hands the focus to that row", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 12, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    await expect(rows(page)).toHaveCount(12);
    const drawn = await drawnIds(inboxList(page));

    const [tenth, eleventh, twelfth] = [drawn[9] ?? "", drawn[10] ?? "", drawn[11] ?? ""];
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", drawn[0] ?? "");
    await mark(page, tenth).click();
    await mark(page, twelfth).click();
    await expectCount(page, 2);
    expect(await markedIds(page), "rows 10 and 12 are marked, and row 11 is not").toEqual([
      tenth,
      twelfth,
    ]);
    await bar(page).getByRole("button", { name: "Dismiss selected threads" }).click();
    for (const id of [tenth, twelfth]) await expect(row(page, id)).toHaveCount(0);
    await frameAndTask(page);

    expect(
      await drawnIds(inboxList(page)),
      "the press took rows 10 and 12 away and no other row"
    ).toEqual(drawn.filter((id) => id !== tenth && id !== twelfth));
    expect(
      await holdsFocus(row(page, eleventh)),
      `the focus is on row 11's own row (${eleventh}), the nearest row before row 12 that the press did not act on, and not on row 9, the row before the first row it acted on; it is on ${await focusWords(page, drawn)}`
    ).toBe(true);
    await expectSelected(page, eleventh, "row 11");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three dismissed threads seeded and Done loaded, all three marked, one
test("a range action that leaves no row hands the focus to the list's empty message", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  const count = 3;
  await seedDismissedThreads({ count, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice, DONE);
    await expect(rows(page)).toHaveCount(count);
    const drawn = await drawnIds(inboxList(page));
    const empty = inboxList(page).locator("[data-inbox-empty]");
    const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(empty, "the view draws no empty message while it lists rows").toHaveCount(0);
    await expect(help).toHaveCount(0);
    await mark(page, drawn[0] ?? "").click();
    await mark(page, drawn[2] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, count);
    expect(await markedIds(page), "every row of the view is marked").toEqual(drawn);
    await bar(page).getByRole("button", { name: "Move to Inbox selected threads" }).click();
    await expect(rows(page)).toHaveCount(0);
    await frameAndTask(page);

    expect(await empty.allTextContents(), "the view draws its one empty message").toEqual([
      "Nothing here yet. The threads you dismiss and the asks you answer come here.",
    ]);
    expect(
      await holdsFocus(empty),
      `the focus is on the list's empty message; it is on ${await focusWords(page, drawn)}`
    ).toBe(true);
    await page.keyboard.press("?");
    await expect(help, "? opens the shortcut help from the empty message").toBeVisible();
    await expect(
      help.getByRole("region", { name: "Inbox" }),
      "the shortcut help lists the Inbox's keys"
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): four seeded rows at 390x664, row 2's reading view opened, marked and dismissed, then
test("at 390 px a range action that takes the row the reading view shows hands the focus to the view of the next item", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  const count = 4;
  await seedBulkReplyThreads({ count, issueKey: mirror.key, prefix: "Mirror" });
  const lease = await createIssue({ project: "CORE", title: "Lease handover" });
  await seedBulkReplyThreads({ count: 1, issueKey: lease.key, login: "bob", prefix: "Lease" });
  const phone = { height: 664, width: 390 };

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto("/");
    await expect(rows(page)).toHaveCount(count);
    const drawn = await drawnIds(inboxList(page));
    const [second, third] = [drawn[1] ?? "", drawn[2] ?? ""];
    const thirdWords = await rootWords(page, third, "row 3");

    await selectRow(page, second);
    await page.mouse.move(0, 0);
    await expect(inboxList(page), "the list is hidden under the reading view").toBeHidden();
    await page.keyboard.press("x");
    await expectCount(page, 1);
    expect(await markedIds(page), "row 2 alone is marked").toEqual([second]);
    await bar(page).getByRole("button", { name: "More selection actions" }).click();
    await page
      .getByRole("dialog", { name: "More selection actions" })
      .getByRole("button", { name: "Dismiss selected threads" })
      .click();
    await expect(row(page, second)).toHaveCount(0);
    await frameAndTask(page);

    expect(await drawnIds(inboxList(page)), "the press took row 2 away and no other row").toEqual(
      drawn.filter((id) => id !== second)
    );
    expect(
      await readingView(page).evaluateAll((nodes) =>
        nodes.map((node) => node.getAttribute("data-inbox-reading-row") ?? "")
      ),
      `the reading view reads row 3 (${third}), the row after row 2`
    ).toEqual([third]);
    expect(
      await holdsFocus(paneScroller(page)),
      `the focus is on the reading view's scroll area; it is on ${await focusWords(page, drawn)}`
    ).toBe(true);
    await expect(
      readingView(page).locator("[data-inbox-thread-subject]"),
      "the reading view shows row 3's thread"
    ).toHaveText(thirdWords);
  } finally {
    await alice.close();
  }

  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    await page.setViewportSize(phone);
    await page.goto("/");
    await expect(rows(page), "bob's Inbox lists his one thread and nothing else").toHaveCount(1);
    const only = (await drawnIds(inboxList(page)))[0] ?? "";
    const empty = inboxList(page).locator("[data-inbox-empty]");

    await selectRow(page, only);
    await page.mouse.move(0, 0);
    await page.keyboard.press("x");
    await expectCount(page, 1);
    expect(await markedIds(page), "bob's one row is marked").toEqual([only]);
    await bar(page).getByRole("button", { name: "More selection actions" }).click();
    await page
      .getByRole("dialog", { name: "More selection actions" })
      .getByRole("button", { name: "Dismiss selected threads" })
      .click();
    await expect(row(page, only)).toHaveCount(0);
    await frameAndTask(page);

    await expect(readingView(page), "the page draws a reading view with no item left").toHaveCount(
      0
    );
    await expect(page, "the address still names the item though no item is left").not.toHaveURL(
      /[?&]item=/
    );
    expect(await empty.count(), "the list draws its one empty message").toBe(1);
    expect(
      await holdsFocus(empty),
      `the focus is on the list's empty message; it is on ${await focusWords(page, [only])}`
    ).toBe(true);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): eight seeded rows, the Agents page loaded and the drawer opened over it, then one
test("the drawer makes the same range by click and by key", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 8, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: READING_PANE_WIDTH });
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("i");
    const peek = drawer(page);
    const listed = rows(peek);
    await expect(listed).toHaveCount(8);
    const drawn = await drawnIds(inboxList(peek));
    const box = (id: string) => peek.locator(`[data-inbox-row="${id}"]`).getByRole("checkbox");
    const peekBar = peek.getByRole("toolbar", { name: "Selected rows" });

    await box(drawn[1] ?? "").click();
    await box(drawn[4] ?? "").click({ modifiers: ["Shift"] });
    await expect(peekBar.getByText("4 selected", { exact: true })).toBeVisible();
    expect(await markedIds(peek)).toEqual(drawn.slice(1, 5));
    await peekBar.getByRole("button", { name: "Clear selection" }).click();
    await page.mouse.move(0, 0);
    await expect(peekBar).toHaveCount(0);

    await peek.locator(`[data-inbox-row="${drawn[1]}"]`).focus();
    await page.keyboard.press("x");
    await page.keyboard.press("j");
    await page.keyboard.press("j");
    await expect(peek.locator(`[data-inbox-row="${drawn[3]}"]`)).toBeFocused();
    await page.keyboard.press("Shift+X");
    await expect(peekBar.getByText("3 selected", { exact: true })).toBeVisible();
    await page.keyboard.press("Shift+J");
    await expect(peek.locator(`[data-inbox-row="${drawn[4]}"]`)).toBeFocused();
    await expect(peekBar.getByText("4 selected", { exact: true })).toBeVisible();
    expect(await markedIds(peek)).toEqual(drawn.slice(1, 5));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): forty seeded rows, three Clear presses, and a dismissal from a second tab.
test("the bar's return keeps the row marked last, or takes the first row in sight with no mark", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const mirror = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(mirror.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 40, issueKey: mirror.key, prefix: "Mirror" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    await expect(rows(page)).toHaveCount(40);
    const drawn = await drawnIds(inboxList(page));
    const list = inboxList(page);

    await mark(page, drawn[1] ?? "").click();
    await mark(page, drawn[29] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, 29);
    expect(await markInSight(page, drawn[1] ?? ""), "row 2 is out of sight").toBe(false);
    await bar(page).getByRole("button", { name: "Clear selection" }).click();
    await expect(bar(page)).toHaveCount(0);
    await frameAndTask(page);
    expect(
      await holdsFocus(mark(page, drawn[1] ?? "")),
      `the focus is on row 2's checkbox; it is on ${await describeFocus(page)}`
    ).toBe(true);
    expect(await markInSight(page, drawn[1] ?? ""), "row 2 is in sight").toBe(true);

    const anchorless = drawn[4] ?? "";
    const clear = bar(page).getByRole("button", { name: "Clear selection" });
    await mark(page, anchorless).click({ modifiers: ["Shift"] });
    await expectCount(page, 1);
    await clear.click();
    await expect(bar(page)).toHaveCount(0);
    await expect(mark(page, anchorless)).toBeFocused();

    await mark(page, anchorless).click({ modifiers: ["Shift"] });
    await expectCount(page, 1);
    await bar(page).getByRole("button", { name: "Select all" }).click();
    await page.mouse.move(0, 0);
    await expect(bar(page)).toContainText("Every row selected");
    await frameAndTask(page);
    await clear.focus();
    const other = await inboxPage(alice);
    await selectRow(other, anchorless);
    await other.locator(`[data-inbox-dismiss="${anchorless}"]`).first().click();
    await expect(row(other, anchorless)).toHaveCount(0);
    await other.close();
    await expect(row(page, anchorless)).toHaveCount(0);

    const placing = await sightOf(page, drawn[19] ?? "", "row");
    await list.evaluate((node, by) => {
      node.scrollTop += by;
    }, placing.top - placing.seenTop);
    await frameAndTask(page);
    const before = await scrollPositions(page);
    const firstInSight = (await firstMarkInSight(page)) ?? "";
    expect(
      drawn.indexOf(firstInSight),
      "the first row in sight is below the list's top"
    ).toBeGreaterThan(0);
    await expect(mark(page, firstInSight)).toBeChecked();
    await clear.click();
    await expect(bar(page)).toHaveCount(0);
    await frameAndTask(page);
    expect(
      await holdsFocus(mark(page, firstInSight)),
      `the focus is on the first row in sight; it is on ${await describeFocus(page)}`
    ).toBe(true);
    expect(await scrollPositions(page)).toEqual(before);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 120 dismissed threads, measured window boundaries, and two focus/scroll landings.
test("beside the reading column, j from the focused selected row that the Dismissed window draws last selects and focuses the next loaded row and shows it whole at the bottom edge of the list", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const bulk = await createIssue({ project: "CORE", title: "Window focus" });
  await seedDismissedThreads({ count: 79, issueKey: bulk.key, prefix: "Window" });
  const quote = "the mirror keeps the last lease";
  const issue = await createIssue({
    project: "CORE",
    spec: `On a cold start, ${quote}.`,
    title: "Anchored window focus",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote },
    body: "Which lease survives?",
  });
  const blockId = root.anchor?.block_id;
  expect(blockId).toBeTruthy();
  await createComment(issue.key, { body: "The last one.", reply_to: root.id }, asSession());
  expect(
    (await dismissInbox({ dismiss_through: new Date().toISOString(), issue: issue.key })).dismissed
  ).toBe(1);
  await Promise.all(
    Array.from({ length: 40 }, (_, at) =>
      seedCommentThread(bulk.key, `Recent window ${at + 1}`, "The lease is kept.")
    )
  );
  expect(
    (await dismissInbox({ dismiss_through: new Date().toISOString(), issue: bulk.key })).dismissed
  ).toBe(40);

  const reader = await asUser(browser, "alice");
  try {
    const { loaded, page } = await dismissedPage(reader, 120);
    const anchoredId = replyRowId(root.id);
    const anchoredAt = loaded.indexOf(anchoredId);
    expect(anchoredAt).toBeGreaterThan(25);
    expect(anchoredAt).toBeLessThan(loaded.length - 1);
    const list = inboxList(page);
    await showLoadedRow(page, loaded, loaded[anchoredAt + 12] ?? "");
    await list.evaluate((node) => {
      node.scrollTop = 0;
    });
    await frameAndTask(page);
    const boundary = (await drawnIds(list)).at(-1) ?? "";
    const at = loaded.indexOf(boundary);
    const next = loaded[at + 1] ?? "";
    expect(at).toBeGreaterThan(0);
    expect(next).not.toBe("");
    const initial = await scrollPositions(page);
    await selectRow(page, boundary);
    await page.mouse.move(0, 0);
    await list.evaluate((node, top) => {
      node.scrollTop = top;
    }, initial.list);
    await frameAndTask(page);
    await row(page, boundary).evaluate((node) => node.focus({ preventScroll: true }));
    expect((await drawnIds(list)).at(-1)).toBe(boundary);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", boundary);
    await expect(row(page, boundary)).toBeFocused();
    await expect(row(page, next)).toHaveCount(0);
    const before = await scrollPositions(page);
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", next);
    await expect(row(page, next)).toBeFocused();
    await frameAndTask(page);
    const shown = await sightOf(page, next, "row");
    expect(wholeInSight(shown), sightWords(shown)).toBe(true);
    expect(Math.abs(shown.bottom - shown.seenBottom), sightWords(shown)).toBeLessThanOrEqual(
      EDGE_SLACK_PX
    );
    const after = await scrollPositions(page);
    expect(after.window).toBe(before.window);
    expect(after.list).toBeGreaterThan(before.list);

    await pickLoadedRow(page, loaded, anchoredId);
    const anchorView = inboxPane(page).locator(`[data-dispatch-thread-anchor="${blockId}"]`);
    await expect(anchorView).toBeVisible();
    const oldScroller = await paneScroller(page).elementHandle();
    if (oldScroller === null) throw new Error("the document column has no scroller");
    await paneScroller(page).focus();
    const measured = await rows(page).evaluateAll((nodes) => {
      const last = nodes.at(-1);
      const previous = nodes.at(-2);
      if (last === undefined || previous === undefined) throw new Error("expected measured rows");
      return {
        last: last.getAttribute("data-inbox-row") ?? "",
        stride: last.getBoundingClientRect().top - previous.getBoundingClientRect().top,
      };
    });
    const pastAnchor = loaded.indexOf(measured.last) - anchoredAt;
    expect(pastAnchor).toBeGreaterThan(0);
    await list.evaluate((node, by) => {
      node.scrollTop -= by;
    }, pastAnchor * measured.stride);
    await frameAndTask(page);
    expect((await drawnIds(list)).at(-1)).toBe(anchoredId);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", anchoredId);
    await expect(paneScroller(page)).toBeFocused();
    const plainId = loaded[anchoredAt + 1] ?? "";
    await expect(row(page, plainId)).toHaveCount(0);
    const columnBefore = await scrollPositions(page);
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", plainId);
    await expect(row(page, plainId)).toBeFocused();
    expect(await oldScroller.evaluate((node) => node.isConnected)).toBe(false);
    await expect(anchorView).toHaveCount(0);
    await frameAndTask(page);
    const columnShown = await sightOf(page, plainId, "row");
    expect(wholeInSight(columnShown), sightWords(columnShown)).toBe(true);
    expect(
      Math.abs(columnShown.bottom - columnShown.seenBottom),
      sightWords(columnShown)
    ).toBeLessThanOrEqual(EDGE_SLACK_PX);
    const columnAfter = await scrollPositions(page);
    expect(columnAfter.window).toBe(columnBefore.window);
    expect(columnAfter.list).toBeGreaterThan(columnBefore.list);
  } finally {
    await reader.close();
  }
});

// SLOW(>=2s): a real document thread and 60 dismissed rows, then a same-task Escape and step.
test("Escape then a step before the Dismissed window draws keeps the latest row focus across a pane swap", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const bulk = await createIssue({ project: "CORE", title: "Parked window focus" });
  await seedDismissedThreads({ count: 60, issueKey: bulk.key, prefix: "Parked" });
  const quote = "one window before the lease ends";
  const issue = await createIssue({
    project: "CORE",
    spec: `Replay ${quote}.`,
    title: "Document window focus",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote },
    body: "Which replay window?",
  });
  const blockId = root.anchor?.block_id;
  expect(blockId).toBeTruthy();
  await createComment(issue.key, { body: "The last one.", reply_to: root.id }, asSession());
  expect(
    (await dismissInbox({ dismiss_through: new Date().toISOString(), issue: issue.key })).dismissed
  ).toBe(1);

  const reader = await asUser(browser, "alice");
  try {
    const { loaded, page } = await dismissedPage(reader, 61);
    const anchoredId = replyRowId(root.id);
    const at = loaded.indexOf(anchoredId);
    expect(at).toBeGreaterThanOrEqual(0);
    const next = loaded[at + 1] ?? loaded[at - 1] ?? "";
    const key = at + 1 < loaded.length ? "j" : "k";
    expect(next).not.toBe("");
    expect(next).not.toBe(anchoredId);
    await pickLoadedRow(page, loaded, anchoredId);
    const anchorView = inboxPane(page).locator(`[data-dispatch-thread-anchor="${blockId}"]`);
    await expect(anchorView).toBeVisible();
    await paneScroller(page).focus();
    const oldScroller = await paneScroller(page).elementHandle();
    if (oldScroller === null) throw new Error("the anchored column has no scroller");
    await showLoadedRow(page, loaded, loaded[Math.floor(loaded.length / 2)] ?? "");
    await expect(row(page, anchoredId)).toHaveCount(0);
    await expect(row(page, next)).toHaveCount(0);
    await expect(paneScroller(page)).toBeFocused();
    const before = await scrollPositions(page);
    const pending = await page.evaluate(
      ({ anchoredId, key, next }) => {
        for (const press of ["Escape", key]) {
          document.activeElement?.dispatchEvent(
            new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: press })
          );
        }
        const list = document.querySelector('[data-testid="inbox-list"]');
        return {
          atOwnStop: document.activeElement === list,
          originUndrawn: list?.querySelector(`[data-inbox-row="${anchoredId}"]`) === null,
          targetUndrawn: list?.querySelector(`[data-inbox-row="${next}"]`) === null,
        };
      },
      { anchoredId, key, next }
    );
    expect(pending).toEqual({ atOwnStop: true, originUndrawn: true, targetUndrawn: true });
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", next);
    await expect(row(page, next)).toBeFocused();
    expect(
      await oldScroller.evaluate((node) => node.isConnected),
      "the anchored-to-plain setup must disconnect the old scroller"
    ).toBe(false);
    await expect(anchorView).toHaveCount(0);
    await frameAndTask(page);
    const shown = await sightOf(page, next, "row");
    expect(wholeInSight(shown), sightWords(shown)).toBe(true);
    expect(Math.abs(shown.top - shown.seenTop), sightWords(shown)).toBeLessThanOrEqual(
      EDGE_SLACK_PX
    );
    const after = await scrollPositions(page);
    expect(after.window).toBe(before.window);
    expect(after.list).toBeLessThan(before.list);
  } finally {
    await reader.close();
  }
});

for (const width of [1000, READING_PANE_WIDTH]) {
  // SLOW(>=2s): a loaded Dismissed range crosses the drawn boundary, contracts, then restores.
  test(`${width === 1000 ? "" : "beside the reading column, "}Shift+J draws its next row before extending the range, and Shift+K contracts it`, async ({
    browser,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Window range" });
    await seedDismissedThreads({ count: 120, issueKey: issue.key, prefix: "Window" });
    const alice = await asUser(browser, "alice");
    try {
      const { page, loaded } = await dismissedPage(alice, 120, width);
      await mark(page, loaded[0] ?? "").click();
      await page.mouse.move(0, 0);
      await expectCount(page, 1);
      await frameAndTask(page);
      const boundary = (await drawnIds(inboxList(page))).at(-1) ?? "";
      const at = loaded.indexOf(boundary);
      expect(at).toBeGreaterThan(0);
      const destination = loaded[at + 1] ?? "";
      expect(destination).not.toBe("");
      await expect(row(page, destination)).toHaveCount(0);
      if (width === READING_PANE_WIDTH) {
        const before = await scrollPositions(page);
        await selectRow(page, boundary);
        await page.mouse.move(0, 0);
        await inboxList(page).evaluate((node, top) => {
          node.scrollTop = top;
        }, before.list);
        await frameAndTask(page);
        expect((await drawnIds(inboxList(page))).at(-1)).toBe(boundary);
        await expect(row(page, destination)).toHaveCount(0);
      }
      await row(page, boundary).evaluate((node) => node.focus({ preventScroll: true }));
      await page.keyboard.press("Shift+J");
      await expect(row(page, destination)).toBeFocused();
      await expectCount(page, at + 2);
      const visible = await drawnIds(inboxList(page));
      const extended = loaded.slice(0, at + 2);
      expect(await markedIds(page)).toEqual(visible.filter((id) => extended.includes(id)));

      await page.keyboard.press("Shift+K");
      await expect(row(page, boundary)).toBeFocused();
      await expectCount(page, at + 1);
      await expect(mark(page, destination)).not.toBeChecked();
      const restored = await namedByPress(page, () =>
        bar(page).getByRole("button", { name: "Move to Inbox selected threads" }).click()
      );
      expect([...restored].sort()).toEqual(loaded.slice(0, at + 1).sort());
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a Move to Inbox names a row outside the window, without a reading column to draw it.
test("a range action draws and focuses its named destination outside the Dismissed window", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Window action" });
  await seedDismissedThreads({ count: 120, issueKey: issue.key, prefix: "Window" });
  const alice = await asUser(browser, "alice");
  try {
    const { page, loaded } = await dismissedPage(alice, 120, 1000);
    const range = loaded.slice(0, 4);
    const destination = loaded[4] ?? "";
    await mark(page, range[0] ?? "").click();
    await mark(page, range[3] ?? "").click({ modifiers: ["Shift"] });
    await expectCount(page, 4);
    expect(await markedIds(page)).toEqual(range);
    await showLoadedRow(page, loaded, loaded[90] ?? "");
    await expect(row(page, destination)).toHaveCount(0);

    const restored = await namedByPress(page, () =>
      bar(page).getByRole("button", { name: "Move to Inbox selected threads" }).click()
    );
    expect([...restored].sort()).toEqual([...range].sort());
    await expect(row(page, destination)).toBeFocused();
    await expect(row(page, destination)).toBeInViewport({ ratio: 1 });
    await expect(readingView(page)).toHaveCount(0);
    for (const id of range) await expect(row(page, id)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
