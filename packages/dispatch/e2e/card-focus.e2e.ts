/** @stack real each row reads the keyboard focus on a real Inbox, drawer or Threads tab: after an item opens, after a real write lands, after Escape shuts a head menu, as the window narrows, and along the card head's Tab order */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { openAgents, setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { listTrigger } from "./filters";
import { describeFocus, holdsFocus } from "./focus";
import {
  askControls,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  readingViewOf,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { pressOnceTheShellListens } from "./keyboard";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { settledState } from "./settled";
import { expect, type Locator, type Page, test } from "./test";

const QUESTION = "Ship the lease handover?";
const NEXT_QUESTION = "Which mirror keeps the ledger?";
const ROOT = "Who holds the pager tonight?";
const MY_REPLY = "Then I take it from six.";
const REASON = "Name the rollback step.";
const SEND = /^(Send|Sending…)$/;

type Surface = "pane 1440" | "pane 1024" | "phone" | "drawer" | "Threads 1440" | "Threads 1024";
type Act = "Answer" | "Reply" | "Approve" | "Request changes";

interface Item {
  readonly id: string;
  readonly key: string;
  readonly record: string;
}

const WIDTH: Record<Surface, number> = {
  drawer: 1440,
  "pane 1024": 1024,
  "pane 1440": 1440,
  phone: 390,
  "Threads 1024": 1024,
  "Threads 1440": 1440,
};

const NAMED: Record<Surface, string> = {
  drawer: "in the Inbox drawer at 1440 px",
  "pane 1024": "in the Inbox reading pane at 1024 px",
  "pane 1440": "in the Inbox reading pane at 1440 px",
  phone: "on a phone",
  "Threads 1024": "in an issue's Threads tab at 1024 px",
  "Threads 1440": "in an issue's Threads tab at 1440 px",
};

const HEAD_PARTS: Record<Surface, readonly string[]> = {
  drawer: ["[data-ask-card-head]", "[data-inbox-card-identity]", "[data-inbox-card-actions]"],
  "pane 1024": [
    "[data-testid='inbox-pane'] [data-ask-card-head]",
    "[data-testid='inbox-pane'] header",
    "[data-inbox-reading-bar]",
  ],
  "pane 1440": [
    "[data-testid='inbox-pane'] [data-ask-card-head]",
    "[data-testid='inbox-pane'] header",
    "[data-inbox-reading-bar]",
  ],
  phone: ["[data-inbox-reading-bar]", "[data-testid='inbox-reading-view'] [data-ask-card-head]"],
  "Threads 1024": [
    "#issue-threads-panel [data-testid='inbox-pane'] [data-ask-card-head]",
    "#issue-threads-panel [data-testid='inbox-pane'] header",
  ],
  "Threads 1440": [
    "#issue-threads-panel [data-testid='inbox-pane'] [data-ask-card-head]",
    "#issue-threads-panel [data-testid='inbox-pane'] header",
  ],
};

function titled(surface: Surface, words: string): string {
  return `${NAMED[surface]} ${words}${surface === "phone" ? " @phone-only" : ""}`;
}

async function seedProject(): Promise<void> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
}

async function seedNext(): Promise<Item> {
  const issue = await createIssue({ project: "CORE", title: "Replay mirror" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: NEXT_QUESTION },
    asSession()
  );
  return { id: ask.id, key: issue.key, record: ask.id };
}

async function seedItem(kind: "approval" | "question" | "thread"): Promise<Item> {
  const issue = await createIssue({
    project: "CORE",
    spec: "# Lease handover\n\nThe mirror hands the lease back.\n",
    title: "Lease handover",
  });
  await patchIssue(issue.key, { priority: 1 });
  if (kind === "thread") {
    const thread = await seedCommentThread(issue.key, ROOT, "I do, until six.");
    return { id: replyRowId(thread), key: issue.key, record: thread };
  }
  if (kind === "approval") {
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, {}, asSession())
    );
    return { id: ask.id, key: issue.key, record: ask.id };
  }
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: QUESTION },
    asSession()
  );
  return { id: ask.id, key: issue.key, record: ask.id };
}

function shownText(scope: Locator, text: string): Locator {
  return scope.getByText(text).filter({ visible: true }).first();
}

function drawerOf(page: Page): Locator {
  return page.getByRole("dialog", { name: "Inbox" });
}

function threadsPane(page: Page): Locator {
  return page.locator("#issue-threads-panel [data-testid='inbox-pane']").filter({ visible: true });
}

async function openDrawer(page: Page): Promise<void> {
  await openAgents(page);
  await pressOnceTheShellListens(page, "i");
  await expect(drawerOf(page), "the Inbox drawer").toBeVisible();
}

async function open(page: Page, surface: Surface, item: Item): Promise<Locator> {
  if (surface !== "phone") await page.setViewportSize({ height: 900, width: WIDTH[surface] });
  if (surface === "drawer") {
    await openDrawer(page);
    const card = drawerOf(page).locator(`[data-inbox-row="${item.id}"]`);
    await expect(card, "the item's card in the drawer").toBeVisible();
    return card;
  }
  if (surface === "Threads 1440" || surface === "Threads 1024") {
    await page.goto(
      `${buildIssuePath({ key: item.key, kind: "threads", record: item.record })}?threads=1`
    );
    const pane = threadsPane(page);
    await expect(pane, "the open thread beside the Threads list").toBeVisible();
    return pane;
  }
  await page.goto("/");
  await selectRow(page, item.id);
  return surface === "phone" ? readingView(page) : inboxPane(page);
}

async function settledFocus(page: Page): Promise<string> {
  let last = "";
  await expect
    .poll(
      async () => {
        const now = await describeFocus(page);
        const same = now === last;
        last = now;
        return same;
      },
      { intervals: [300], message: "the focus keeps moving", timeout: 6000 }
    )
    .toBe(true);
  return last;
}

async function expectFocusOn(page: Page, place: Locator, name: string): Promise<void> {
  const where = await settledFocus(page);
  await expect(place, `${name} is on the screen; the focus is on ${where}`).toBeVisible({
    timeout: 2000,
  });
  expect(await holdsFocus(place), `the focus stands on ${name}; it is on ${where}`).toBe(true);
}

function writePath(act: Act, item: Item): RegExp {
  if (act === "Reply") return new RegExp(`/api/v1/issues/${item.key}/comments$`);
  if (act === "Request changes" || act === "Approve") {
    return new RegExp(`/api/v1/(asks/${item.id}/answer|artifacts/[^/]+/reviews)$`);
  }
  return new RegExp(`/api/v1/asks/${item.id}/answer$`);
}

async function headScope(page: Page, surface: Surface, item: Item, card: Locator) {
  return surface === "phone" || surface === "pane 1440" || surface === "pane 1024"
    ? askControls(page, item.id)
    : card;
}

async function readyAct(
  page: Page,
  surface: Surface,
  act: Act,
  item: Item,
  card: Locator
): Promise<Locator> {
  if (act === "Answer") {
    await card.getByRole("radio", { exact: true, name: "Ship" }).check();
    return card.getByRole("button", { exact: true, name: "Answer" });
  }
  if (act === "Reply") {
    await card.getByRole("textbox", { name: "Reply" }).fill(MY_REPLY);
    return card.getByRole("button", { name: SEND });
  }
  if (answersByOption(surface)) {
    await card
      .getByRole("radio", { name: act === "Approve" ? /^Approve/ : /^Request changes/ })
      .check();
    if (act === "Request changes") await card.getByLabel("Reason (required)").fill(REASON);
    return card.getByRole("button", { exact: true, name: "Answer" });
  }
  const scope = await headScope(page, surface, item, card);
  if (act === "Approve") {
    const approve = scope
      .getByRole("button", { exact: true, name: "Approve" })
      .and(scope.locator("[data-approval-request-approve]"));
    await expect(approve, "Approve").toBeVisible();
    await expect(approve).not.toHaveAttribute("aria-disabled", "true");
    return approve;
  }
  await scope.getByRole("button", { exact: true, name: "Request changes" }).first().press("Enter");
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  const inline = scope.getByRole("textbox", { exact: true, name: "Reason (required)" });
  const form = await settledState("the Request changes form", [
    ["dialog", dialog],
    ["inline", inline],
  ]);
  if (form === "dialog") {
    await dialog.getByRole("textbox").fill(REASON);
    return dialog.getByRole("button", { exact: true, name: "Request changes" });
  }
  await inline.fill(REASON);
  return scope.getByRole("button", { exact: true, name: "Send request for changes" });
}

async function pressAndLand(page: Page, control: Locator, path: RegExp): Promise<void> {
  await expect(control, "the act's control").toBeVisible();
  await control.focus();
  await expect(control, "the act's control takes the focus").toBeFocused();
  const written = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" && path.test(new URL(response.url()).pathname)
  );
  await page.keyboard.press("Enter");
  const response = await written;
  expect(response.ok(), `the write answers ${response.status()}`).toBe(true);
}

const LANDINGS: readonly (readonly [Surface, Act])[] = [
  ["pane 1440", "Approve"],
  ["pane 1440", "Request changes"],
  ["pane 1024", "Reply"],
  ["phone", "Answer"],
  ["phone", "Reply"],
  ["phone", "Approve"],
  ["phone", "Request changes"],
  ["drawer", "Answer"],
  ["drawer", "Reply"],
  ["drawer", "Approve"],
  ["drawer", "Request changes"],
  ["Threads 1440", "Answer"],
  ["Threads 1440", "Reply"],
  ["Threads 1440", "Approve"],
  ["Threads 1440", "Request changes"],
  ["Threads 1024", "Answer"],
  ["Threads 1024", "Reply"],
  ["Threads 1024", "Approve"],
  ["Threads 1024", "Request changes"],
];

function answersByOption(surface: Surface): boolean {
  return surface === "drawer" || surface.startsWith("Threads");
}

function actWords(surface: Surface, act: Act): string {
  if ((act === "Approve" || act === "Request changes") && answersByOption(surface)) {
    return `${act} chosen and Answer pressed from the keyboard`;
  }
  return `${act} pressed from the keyboard`;
}

function landingWords(surface: Surface, act: Act): string {
  if (act === "Reply") return "keeps the focus on Send";
  if (surface === "drawer") return "puts the focus on the next card's Select box";
  if (surface.startsWith("Threads")) return "puts the focus on the thread's body";
  return "puts the focus on the next item's body";
}

for (const [surface, act] of LANDINGS) {
  // SLOW(>=2s): two items seeded, one opened and its act written by the keyboard through the real server.
  test(
    titled(surface, `${actWords(surface, act)} ${landingWords(surface, act)} once its write lands`),
    async ({ page }) => {
      await seedProject();
      const next = await seedNext();
      const item = await seedItem(
        act === "Reply" ? "thread" : act === "Answer" ? "question" : "approval"
      );
      const card = await open(page, surface, item);
      const control = await readyAct(page, surface, act, item, card);
      await pressAndLand(page, control, writePath(act, item));
      const inInbox = !surface.startsWith("Threads");
      if (act === "Reply") {
        await expect(
          card.getByRole("textbox", { name: "Reply" }),
          "the sent box empties"
        ).toHaveValue("");
        await expect(shownText(card, MY_REPLY), "the reply is drawn").toBeVisible();
        await expectFocusOn(page, card.getByRole("button", { name: SEND }), "the reply's Send");
        return;
      }
      if (inInbox) {
        await expect(inboxRow(page, item.id), "the item leaves the Inbox").toHaveCount(0);
      }
      if (surface === "drawer") {
        await expectFocusOn(
          page,
          drawerOf(page)
            .locator(`[data-inbox-row="${next.id}"]`)
            .getByRole("checkbox", { name: `Select ${next.key}: ${NEXT_QUESTION}` }),
          "the next card's Select box"
        );
        return;
      }
      if (!inInbox) {
        await expectFocusOn(
          page,
          threadsPane(page).getByTestId("inbox-pane-scroller"),
          "the thread's body"
        );
        return;
      }
      if (surface === "phone") await expect(readingViewOf(page, next.id)).toBeVisible();
      else await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", next.id);
      await expectFocusOn(page, paneScroller(page), "the next item's body");
    }
  );
}

type Menu = "priority" | "Snooze" | "recipients";

function menuTrigger(scope: Locator, card: Locator, menu: Menu, key: string): Locator {
  if (menu === "priority") return listTrigger(scope, `Priority of ${key}`);
  if (menu === "Snooze") return listTrigger(scope, new RegExp(`^Snooze ${key}\\b`));
  return card
    .getByRole("button", { name: /^Reaches \d/ })
    .or(card.getByRole("button", { exact: true, name: THREAD_SESSION.title }));
}

for (const surface of ["pane 1440", "drawer", "phone"] as const) {
  for (const menu of ["priority", "Snooze", "recipients"] as const) {
    // SLOW(>=2s): one question seeded and opened, then its menu opened and shut from the keyboard.
    test(
      titled(
        surface,
        `Escape shuts the card's ${menu} menu and gives the focus back to the control that opened it`
      ),
      async ({ page }) => {
        await seedProject();
        const item = await seedItem("question");
        const card = await open(page, surface, item);
        const scope = menu === "recipients" ? card : await headScope(page, surface, item, card);
        const trigger = menuTrigger(scope, card, menu, item.key);
        await expect(trigger, `the ${menu} control`).toBeVisible();
        await trigger.focus();
        await expect(trigger).toBeFocused();
        await page.keyboard.press("Enter");
        await expect(trigger, `Enter opens the ${menu} menu`).toHaveAttribute(
          "aria-expanded",
          "true"
        );
        await page.keyboard.press("Escape");
        await expect(trigger, `Escape shuts the ${menu} menu`).toHaveAttribute(
          "aria-expanded",
          "false"
        );
        await expectFocusOn(page, trigger, `the ${menu} control`);
        if (surface === "drawer")
          await expect(drawerOf(page), "the drawer stays open").toBeVisible();
        else if (surface === "phone") await expect(readingViewOf(page, item.id)).toBeVisible();
        else await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item.id);
      }
    );
  }
}

for (const surface of ["pane 1440", "pane 1024"] as const) {
  // SLOW(>=2s): two questions seeded and one opened from its row.
  test(
    titled(
      surface,
      "a click on a row opens its item with the focus kept on the row, and l moves it to the item's body"
    ),
    async ({ page }) => {
      await seedProject();
      await seedNext();
      const item = await seedItem("question");
      await open(page, surface, item);
      await expect(shownText(inboxPane(page), QUESTION)).toBeVisible();
      await expectFocusOn(page, inboxRow(page, item.id), "the opened row");
      await page.keyboard.press("l");
      await expectFocusOn(page, paneScroller(page), "the item's body");
    }
  );
}

// SLOW(>=2s): two questions seeded and the drawer opened over the Agents page.
test("the Inbox drawer opens with the focus on its Close, and j moves it to the first card", async ({
  page,
}) => {
  await seedProject();
  await seedNext();
  await seedItem("question");
  await page.setViewportSize({ height: 900, width: 1440 });
  await openDrawer(page);
  await expectFocusOn(
    page,
    drawerOf(page).getByRole("button", { exact: true, name: "Close" }),
    "the drawer's Close"
  );
  await page.keyboard.press("j");
  await expectFocusOn(
    page,
    drawerOf(page).locator("[data-inbox-row]").first(),
    "the first card's row"
  );
});

for (const surface of ["Threads 1440", "Threads 1024"] as const) {
  // SLOW(>=2s): one question and one comment thread seeded on one issue, and the question opened from its row.
  test(
    titled(
      surface,
      "a click on a thread's row opens it beside the list with the focus kept on the row"
    ),
    async ({ page }) => {
      await seedProject();
      const item = await seedItem("question");
      await seedCommentThread(item.key, ROOT, "I do, until six.");
      await page.setViewportSize({ height: 900, width: WIDTH[surface] });
      await page.goto(`${buildIssuePath({ key: item.key, kind: "threads" })}?threads=1`);
      const row = page
        .getByRole("list", { name: "Threads" })
        .locator(`[data-inbox-row="${item.id}"]`)
        .filter({ visible: true });
      await row.locator("time").first().click();
      await expect(shownText(threadsPane(page), QUESTION)).toBeVisible();
      await expectFocusOn(page, row, "the opened thread's row");
    }
  );
}

interface Stop {
  readonly at: number;
  readonly name: string;
}

function markHeadStops(scope: Locator, parts: readonly string[]): Promise<Stop[]> {
  return scope.evaluate((root, selectors) => {
    for (const old of document.querySelectorAll<HTMLElement>("[data-cs66-stop]")) {
      delete old.dataset.cs66Stop;
    }
    const seen = new Set<HTMLElement>();
    for (const selector of selectors) {
      const part = root.querySelector(selector);
      if (part === null) continue;
      for (const control of part.querySelectorAll<HTMLElement>(
        "a[href], button, input, select, textarea, summary, [tabindex]"
      )) {
        if (control.matches(":disabled") || control.tabIndex < 0) continue;
        if (control.closest("[inert], [hidden]") !== null) continue;
        const box = control.getBoundingClientRect();
        if (box.width === 0 || box.height === 0) continue;
        if (!control.checkVisibility({ visibilityProperty: true })) continue;
        seen.add(control);
      }
    }
    const byTop = [...seen].sort(
      (a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top
    );
    const lines: HTMLElement[][] = [];
    let bottom = Number.NEGATIVE_INFINITY;
    for (const control of byTop) {
      const box = control.getBoundingClientRect();
      const line = lines.at(-1);
      if (line === undefined || box.top >= bottom - 2) {
        lines.push([control]);
        bottom = box.bottom;
      } else {
        line.push(control);
        bottom = Math.max(bottom, box.bottom);
      }
    }
    const ordered = lines.flatMap((line) =>
      line.sort((a, b) => a.getBoundingClientRect().left - b.getBoundingClientRect().left)
    );
    return ordered.map((control, at) => {
      control.dataset.cs66Stop = String(at);
      const name = control.getAttribute("aria-label") ?? control.innerText;
      return { at, name: name.replace(/\s+/g, " ").trim().slice(0, 60) || control.tagName };
    });
  }, parts);
}

function focusedStop(page: Page): Promise<{ at: number; name: string; scroller: boolean }> {
  return page.evaluate(() => {
    const active = document.activeElement;
    if (!(active instanceof HTMLElement)) return { at: -1, name: "nothing", scroller: false };
    const mark = active.dataset.cs66Stop;
    const name = (active.getAttribute("aria-label") ?? active.innerText)
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 50);
    return {
      at: mark === undefined ? -1 : Number(mark),
      name: `${active.tagName.toLowerCase()} ${name}`,
      scroller: active.dataset.testid === "inbox-pane-scroller",
    };
  });
}

async function walkHead(page: Page, stops: readonly Stop[], key: "Tab" | "Shift+Tab") {
  const last = key === "Tab" ? stops.length - 1 : 0;
  const reached: string[] = [];
  const strays: string[] = [];
  for (let pressed = 0; pressed < stops.length + 4; pressed += 1) {
    await page.keyboard.press(key);
    const focused = await focusedStop(page);
    if (focused.at >= 0) reached.push(`${focused.at}: ${stops[focused.at]?.name}`);
    else if (!focused.scroller) {
      strays.push(`after ${reached.at(-1) ?? "the first"}: ${focused.name}`);
    }
    if (focused.at === last) break;
  }
  return { reached, strays };
}

async function expectHeadOrder(page: Page, scope: Locator, parts: readonly string[]) {
  const stops = await markHeadStops(scope, parts);
  expect(stops.length, "the head draws more than one control").toBeGreaterThan(1);
  const label = (stop: Stop) => `${stop.at}: ${stop.name}`;
  await page.locator("[data-cs66-stop='0']").focus();
  expect((await focusedStop(page)).at, "the head's first control takes the focus").toBe(0);
  const forward = await walkHead(page, stops, "Tab");
  expect(forward.reached, "Tab walks the head's controls in their order on the screen").toEqual(
    stops.slice(1).map(label)
  );
  expect(forward.strays, "Tab stays in the head from its first control to its last").toEqual([]);
  const back = await walkHead(page, stops, "Shift+Tab");
  expect(back.reached, "Shift+Tab walks the head's controls back").toEqual(
    stops.slice(0, -1).reverse().map(label)
  );
  expect(back.strays, "Shift+Tab stays in the head from its last control to its first").toEqual([]);
}

for (const surface of [
  "pane 1440",
  "pane 1024",
  "phone",
  "drawer",
  "Threads 1440",
  "Threads 1024",
] as const) {
  // SLOW(>=2s): one question seeded and opened, then its head walked by Tab and Shift+Tab.
  test(
    titled(
      surface,
      "Tab and Shift+Tab walk the card head's controls in their order on the screen, each once"
    ),
    async ({ page }) => {
      await seedProject();
      const item = await seedItem("question");
      const card = await open(page, surface, item);
      await expect(shownText(card, QUESTION)).toBeVisible();
      await expectHeadOrder(
        page,
        surface === "drawer" ? card : page.locator("body"),
        HEAD_PARTS[surface]
      );
    }
  );
}

async function headNames(scope: Locator, parts: readonly string[]): Promise<string[]> {
  return (await markHeadStops(scope, parts)).map((stop) => stop.name);
}

async function seedUnassigned(): Promise<Item> {
  const item = await seedItem("question");
  await sql(`UPDATE issues SET assignee = '' WHERE key = ${sqlLiteral(item.key)}`);
  return item;
}

// SLOW(>=2s): one question on an issue nobody holds, its head read at 1279 and 1024 px.
test("in the Inbox reading pane the card head draws the same controls at 1279 and 1024 px, so no focused head control moves into More between them", async ({
  page,
}) => {
  await seedProject();
  const item = await seedUnassigned();
  await page.setViewportSize({ height: 900, width: 1279 });
  await page.goto("/?assignee=unassigned");
  await selectRow(page, item.id);
  await expect(shownText(inboxPane(page), QUESTION)).toBeVisible();
  const wide = await headNames(page.locator("body"), HEAD_PARTS["pane 1024"]);
  await page.setViewportSize({ height: 900, width: 1024 });
  await expect(shownText(inboxPane(page), QUESTION)).toBeVisible();
  await expect.poll(() => headNames(page.locator("body"), HEAD_PARTS["pane 1024"])).toEqual(wide);
});

// SLOW(>=2s): one question seeded, its drawer card's head read at three window widths.
test("the Inbox drawer's card head draws the same controls at 1440, 1100 and 900 px, so no focused head control moves into More as the window narrows", async ({
  page,
}) => {
  await seedProject();
  const item = await seedItem("question");
  const card = await open(page, "drawer", item);
  const wide = await headNames(card, HEAD_PARTS.drawer);
  for (const width of [1100, 900]) {
    await page.setViewportSize({ height: 900, width });
    await expect.poll(() => headNames(card, HEAD_PARTS.drawer)).toEqual(wide);
  }
});

// SLOW(>=2s): one question on an issue nobody holds, opened on a phone held sideways and then upright.
test("on a phone the opened item's head draws the same controls held sideways at 844 by 390 px and upright at 390 by 844 px, so no focused head control moves into More as it turns @phone-only", async ({
  page,
}) => {
  await seedProject();
  const item = await seedUnassigned();
  await page.setViewportSize({ height: 390, width: 844 });
  await page.goto("/?assignee=unassigned");
  await selectRow(page, item.id);
  await expect(shownText(readingView(page), QUESTION)).toBeVisible();
  const sideways = await headNames(page.locator("body"), HEAD_PARTS.phone);
  await page.setViewportSize({ height: 844, width: 390 });
  await expect.poll(() => headNames(page.locator("body"), HEAD_PARTS.phone)).toEqual(sideways);
});
