/** @stack real
 * The Inbox's phone navigation, reading controls, keyboard reachability and focus.
 * Phone-only rows use the whole screen; the Firefox Tab-stop row sets a short viewport.
 */
import { CONTROL } from "../web/src/components/control-names";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  requestApproval,
  resolveAsk,
  withOpenedAsk,
} from "./api";
import { designFindings } from "./design-audits";
import { holdFirstRequest } from "./editor";
import { control } from "./filters";
import { describeFocus, frameAndTask, holdsFocus } from "./focus";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { hidePhoneOptions, inboxSearchBox, openFilterFields } from "./inbox-filter";
import {
  backToList,
  expectMarkSquare,
  headControls,
  headMenu,
  inboxPane,
  inboxRow,
  openCardMore,
  paneScroller,
  readingView,
  selectRow,
} from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { modKey } from "./keyboard-palette";
import { keyboardFollowsFocus, PHONE_KEYBOARD } from "./phone-keyboard";
import { inboxRead } from "./pick-writes";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: {
    kind: "session" as const,
    id: "e2e-session",
    origin: { session_title: "e2e-session-title", tmux: "dispatch:1.2" },
  },
  as: "agent" as const,
};

const PHONE_SCREEN = { height: 844, width: 390 };
const SCROLLING_NOTES = 28;
const LONG_NOTE =
  "the replay reads the ledger, then the mirror, and each keeps a clock of its own that drifts.";
const SHORT_NOTE = "the ledger drifts.";

function edges(locator: Locator): Promise<{ bottom: number; top: number }> {
  return locator.evaluate((element) => {
    const box = element.getBoundingClientRect();
    return { bottom: box.bottom, top: box.top };
  });
}

async function phonePage(user: BrowserContext): Promise<Page> {
  const page = await user.newPage();
  await page.setViewportSize(PHONE_SCREEN);
  return page;
}

function moreControl(page: Page): Locator {
  return readingView(page).locator("[data-ask-card-head] [data-ask-more]");
}

async function openPhoneInbox(user: BrowserContext, path = "/", rows = 3): Promise<Page> {
  const page = await phonePage(user);
  await page.goto(path);
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows);
  return page;
}

async function seedPhoneInbox(
  notes = 9,
  note = LONG_NOTE
): Promise<{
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
  const noteLines = Array.from({ length: notes }, (_, index) => `Note ${index + 1}: ${note}`);
  const long = await createAsk(
    replay.key,
    { question: [longFirstLine, ...noteLines].join("\n\n"), urgency: "high" },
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

async function expectOwnCheckBoxPresses(page: Page): Promise<void> {
  const { bottom } = await edges(page.locator("[data-inbox-phone-bar]"));
  const { top } = await edges(page.locator("[data-inbox-row]").first());
  expect(top, "the first row begins where the bar ends").toBe(bottom);
  const rows = await drawnIds(page);
  expect(rows).toHaveLength(2);
  for (const [at, id] of rows.entries()) await expectMarkSquare(page, id, `of row ${at + 1}`);
}

// If this test fails because it is brittle, delete it.
test("on a phone the Inbox lists its first row and returns focus when Search closes @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);

    const bar = page.locator("[data-inbox-phone-bar]");
    await expect(bar).toBeVisible();
    await expect(inboxSearchBox(page)).toHaveCount(0);
    for (const name of ["Filter", "Mark all read", "View"]) {
      await expect(page.getByRole("button", { exact: true, name })).toBeHidden();
    }

    const askRow = inboxRow(page, seed.shortId);
    await expect(askRow).toContainText("e2e-session-title");
    await expect(askRow.locator("[data-inbox-row-text]")).toContainText(seed.shortQuestion);
    await expect(inboxRow(page, seed.thread).locator("[data-inbox-row-text]")).toContainText(
      `${THREAD_SESSION.session_id.slice(0, 8)}`
    );

    const search = bar.getByRole("button", { exact: true, name: "Inbox search" });
    await search.click();
    await expect(inboxSearchBox(page)).toBeFocused();
    await bar.getByRole("button", { exact: true, name: "Close search" }).click();
    await expect(inboxSearchBox(page)).toHaveCount(0);
    await expect(search).toBeFocused();

    const options = bar.getByRole("button", { exact: true, name: "Inbox options" });
    await options.click();
    const sheet = page.getByRole("dialog", { name: "Inbox options" });
    for (const name of ["Filter", "List"]) {
      await expect(sheet.getByRole("group", { exact: true, name })).toBeVisible();
    }
    await expect(
      page
        .getByRole("dialog", { name: "Inbox options" })
        .getByRole("button", { exact: true, name: "Done" })
    ).toHaveAttribute("aria-pressed", "false");
    await options.click();
    await expect(sheet).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions and a thread seeded, then four taps, each after the press audit.
test("the phone Inbox bar's Open navigation, Search, Close search and Options are 36 px, and each takes a tap in 44 px of its own, as does the check box of each row under it @phone @phone-only", async ({
  browser,
}) => {
  await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/?type=question", 2);
    const bar = page.locator("[data-inbox-phone-bar]");
    await expectOwnCheckBoxPresses(page);
    const tapAboveFace = async (name: string) => {
      const button = bar.getByRole("button", { exact: true, name });
      const face = await button.boundingBox();
      if (face === null) throw new Error(`${name} is not drawn`);
      expect({ height: face.height, width: face.width }, name).toEqual({ height: 36, width: 36 });
      expect(await designFindings(page, "[data-inbox-phone-bar]", "presses")).toEqual([]);
      await page.touchscreen.tap(face.x + face.width / 2, face.y - 3);
    };
    await tapAboveFace("Open navigation");
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(bar.getByRole("button", { exact: true, name: "Open navigation" })).toBeFocused();
    await tapAboveFace("Inbox search");
    await expect(inboxSearchBox(page)).toBeFocused();
    await tapAboveFace("Close search");
    await expect(bar.getByRole("button", { exact: true, name: "Inbox search" })).toBeFocused();
    await tapAboveFace("Inbox options");
    await expect(page.getByRole("dialog", { name: "Inbox options" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions and a thread seeded, then the bar read with the search closed and open, and a list without groups.
test("by touch at 820 px the Inbox bar's Open navigation, Search, Close search and Options are 28 px, and no press area covers another, nor the check box of a row right under the bar", async ({
  browser,
}) => {
  await seedPhoneInbox();
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 1000, width: 820 },
  });
  try {
    const page = await alice.newPage();
    await page.goto("/?type=question");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
    const bar = page.locator("[data-inbox-phone-bar]");
    const expectOwnPresses = async (names: readonly string[]) => {
      for (const name of names) {
        const face = await bar.getByRole("button", { exact: true, name }).boundingBox();
        expect({ height: face?.height, width: face?.width }, name).toEqual({
          height: 28,
          width: 28,
        });
      }
      expect(await designFindings(page, "[data-inbox-phone-bar]", "presses")).toEqual([]);
    };
    await expectOwnPresses(["Open navigation", "Inbox search", "Inbox options"]);
    await bar.getByRole("button", { exact: true, name: "Inbox search" }).tap();
    await expect(inboxSearchBox(page)).toBeFocused();
    await expectOwnPresses(["Open navigation", "Close search", "Inbox options"]);

    await page.goto("/?type=question&group=none");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
    await expectOwnCheckBoxPresses(page);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("on a phone an opened item's strip hides on scroll and steps through the list @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox(SCROLLING_NOTES, SHORT_NOTE);
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    const view = readingView(page);

    await selectRow(page, seed.shortId);
    const shortCard = view.getByTestId(`ask-${seed.shortId}`);
    const shortWords = shortCard.getByText(seed.shortQuestion);
    await expect(shortWords).toBeVisible();
    await expect(page.getByRole("heading", { exact: true, level: 1, name: "Inbox" })).toHaveCount(
      0
    );
    await expect(view.getByRole("checkbox", { name: /^Select / })).toHaveCount(0);

    await selectRow(page, seed.longId);
    const longCard = view.getByTestId(`ask-${seed.longId}`);
    const longWords = longCard.getByText(seed.longFirstLine);
    await expect(longWords).toBeVisible();
    const strip = view.locator("[data-inbox-reading-bar]");
    await expect(strip).toBeVisible();
    await expect(strip).not.toContainText("HIGH");
    await expect(view.getByTestId(`ask-${seed.longId}`)).toHaveAccessibleName("Urgency: High");

    await paneScroller(page).evaluate((scroller) => scroller.scrollBy(0, 400));
    await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
    await expect.poll(async () => (await edges(strip)).bottom).toBeLessThanOrEqual(0);
    await paneScroller(page).evaluate((scroller) => scroller.scrollBy(0, -120));
    await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
    await expect.poll(async () => (await edges(strip)).top).toBe(0);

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

    await selectRow(page, seed.thread);
    const controls = await headControls(page);
    await expect(controls.locator(`[data-inbox-dismiss="${seed.thread}"]`)).toBeVisible();
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("on a phone with the keyboard up an opened item keeps its question and answer box above the keyboard @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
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
    await expect(box).toHaveValue("Hold it for the audit.");
    await expect
      .poll(async () => (await edges(card.getByText(seed.shortQuestion))).bottom)
      .toBeLessThanOrEqual(above);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("on a phone the navigation is one tap away while the Inbox loads and after its read fails @phone @phone-only", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await phonePage(alice);
    const failing = Promise.withResolvers<void>();
    await page.route(inboxRead, async (route) => {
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

// If this test fails because it is brittle, delete it.
test("on a phone a narrowed Inbox counts its filters on Inbox options and names and clears each in the Filter group @phone @phone-only", async ({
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
    const type = panel.getByRole("button", { exact: true, name: "Filter by type" });
    const assignee = panel.getByRole("button", { exact: true, name: "Filter by assignee" });
    await expect(type).toHaveText("TypeQuestion");
    await expect(assignee).toHaveText("AssigneeEveryone");

    await type.click();
    await page
      .getByRole("listbox", { name: "Type options" })
      .getByRole("option", { name: /^Question\b/ })
      .click();
    await expect(type).toHaveText("TypeAny");
    await expect(options).toHaveAccessibleDescription("2 active filters");
    const agent = panel.getByRole("button", { name: /^Remove Asks from .* filter$/ });
    await agent.click();
    await expect(agent).toHaveCount(0);
    await expect(options).toHaveAccessibleDescription("1 active filter");
    await panel.getByRole("button", { exact: true, name: "Clear filters" }).click();
    await expect(assignee).toHaveText("AssigneeYou");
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

// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): two questions and a thread seeded, then one item scrolled twice and walked by key.
// If this test fails because it is brittle, delete it.
test("on a phone an opened item's strip comes first in the focus order and stays while More is open @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox(SCROLLING_NOTES, SHORT_NOTE);
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    await selectRow(page, seed.longId);
    const view = readingView(page);
    const strip = view.locator("[data-inbox-reading-bar]");
    const more = moreControl(page);
    const next = strip.getByRole("button", { exact: true, name: "Next item" });
    await expect(paneScroller(page)).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(next, "the strip's last control does not come before the item").toBeFocused();

    await paneScroller(page).evaluate((scroller) => scroller.scrollBy(0, 400));
    await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
    await more.focus();
    await page.keyboard.press("Enter");
    await expect(more).toHaveAttribute("aria-expanded", "true");
    await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
    await expect(headMenu(page)).toBeVisible();
    await expect.poll(async () => (await edges(strip)).top).toBe(0);

    await page.keyboard.press("Escape");
    await expect(headMenu(page)).toBeHidden();
    await paneScroller(page).evaluate((scroller) => scroller.scrollBy(0, 400));
    await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
    await expect(more, "More keeps the focus while the reader scrolls it away").toBeFocused();
    await page.keyboard.press("Enter");
    await expect(headMenu(page)).toBeVisible();
    await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
    await expect.poll(async () => (await edges(strip)).top).toBe(0);
    expect((await edges(more)).top, "More stands under the strip, in sight").toBeGreaterThanOrEqual(
      (await edges(strip)).bottom
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions and a thread seeded, then the keys from the list and the item.
// If this test fails because it is brittle, delete it.
test("on a phone f opens the search and h focuses the question's Snooze without opening More @phone @phone-only", async ({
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
    await inboxRow(page, seed.shortId).focus();
    await page.keyboard.press("h");
    await expect(view).toHaveAttribute("data-inbox-reading-row", seed.shortId);
    await expect(snooze).toBeFocused();
    await expect(snooze).toBeVisible();

    await backToList(page);
    await selectRow(page, seed.longId);
    await expect(paneScroller(page)).toBeFocused();
    await expect(headMenu(page)).toBeHidden();
    await page.keyboard.press("h");
    await expect(snooze).toBeFocused();
    await expect(snooze).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a question seeded, then its More opened twice under the bar's key.
// If this test fails because it is brittle, delete it.
test("on a phone the search bar's key over an open More closes More first, and a Snooze's list beside it, and the bar's Escape closes the bar alone with the focus back on what it closed @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Lease handover" });
  const ask = await createAsk(issue.key, { question: "Ship the handover?" }, session);
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/", 1);
    await selectRow(page, ask.id);
    const more = moreControl(page);
    const menu = headMenu(page);
    const snooze = readingView(page).locator("[data-inbox-snooze]");
    const list = page.getByRole("listbox", { name: /^Snooze .* options$/ });
    const bar = page.getByRole("dialog", { name: "Search" });
    const mod = await modKey(page);
    for (const from of ["More", "a Snooze's list beside More"] as const) {
      const held = from === "More" ? more : snooze;
      if (from === "More") {
        await more.click();
        await expect(more).toHaveAttribute("aria-expanded", "true");
        await expect(menu).toBeVisible();
      } else {
        await snooze.click();
        await expect(list).toBeVisible();
      }
      await page.keyboard.press(`${mod}+k`);
      await expect(bar).toBeVisible();
      await expect(
        more,
        `from ${from}: the bar opened and left More open under it`
      ).toHaveAttribute("aria-expanded", "false");
      await expect(list).toHaveCount(0);

      await page.keyboard.press("Escape");
      await expect(bar, `from ${from}: the bar's Escape left the bar open`).toHaveCount(0);
      await expect(more).toHaveAttribute("aria-expanded", "false");
      await expect(
        held,
        `from ${from}: the bar's Escape left the focus off the control it closed`
      ).toBeFocused();
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a document's approval requested, then its item's Request changes opened in the foot.
// If this test fails because it is brittle, delete it.
test("on a phone Escape in the reason box Request changes opens keeps it with the reader, and its Cancel closes it alone with the focus on Request changes @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
  const requested = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/", 1);
    await selectRow(page, requested.ask.id);
    const foot = readingView(page).locator("[data-held-foot]");
    const request = foot.getByRole("button", { exact: true, name: "Request changes" });
    await request.click();
    const reason = foot.getByRole("textbox", { name: "Reason (required)" });
    await expect(reason).toBeFocused();

    await page.keyboard.press("Escape");
    await expect(reason, "Escape in the reason box took the box away").toBeVisible();
    await expect(reason, "Escape in the reason box took the focus off it").toBeFocused();
    await expect(
      readingView(page),
      "Escape in the reason box took the reader off the item"
    ).toHaveAttribute("data-inbox-reading-row", requested.ask.id);

    await foot.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(reason, "the reason box's Cancel left the box open").toHaveCount(0);
    await expect(
      readingView(page),
      "the reason box's Cancel took the reader off the item"
    ).toHaveAttribute("data-inbox-reading-row", requested.ask.id);
    await expect(
      request,
      "the reason box's Cancel left the focus off Request changes"
    ).toBeFocused();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a document's approval requested, then two of its card's controls pressed and closed.
// If this test fails because it is brittle, delete it.
test("on a phone Reviews in More and Request changes in the foot, pressed as Safari presses them, get the focus back when what they open closes @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
  const requested = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/", 1);
    await selectRow(page, requested.ask.id);
    const more = moreControl(page);
    const foot = readingView(page).locator("[data-held-foot]");

    await more.click();
    const reviews = headMenu(page).getByRole("menuitem", { exact: true, name: "Reviews" });
    await reviews.evaluate((button) =>
      button.addEventListener("mousedown", (event) => event.preventDefault())
    );
    await reviews.click();
    const dialog = page.getByRole("dialog", { name: "Reviews" });
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(
      more,
      "Reviews' Escape left the focus off the control that opened it"
    ).toBeFocused();

    const request = foot.getByRole("button", { exact: true, name: "Request changes" });
    await request.evaluate((button) =>
      button.addEventListener("mousedown", (event) => event.preventDefault())
    );
    await request.click();
    const reason = foot.getByRole("textbox", { name: "Reason (required)" });
    await expect(reason).toBeVisible();
    await foot.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(reason).toHaveCount(0);
    await expect(
      request,
      "the reason box's Cancel left the focus off the control that opened it"
    ).toBeFocused();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions and a thread seeded, then one answer typed and its question withdrawn.
// If this test fails because it is brittle, delete it.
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
    const card = view.locator(`[data-ask-card="${last}"]`);
    await card.locator("[data-ask-answer]").fill("Only on a cold start.");
    await resolveAsk(last, { kind: "retracted", reason: "Answered on another issue." }, session);
    await expect(card.locator("[data-ask-head-status] [data-ask-state]")).toHaveText("Retracted");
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

const SHORT_PHONE_SCREEN = { height: 180, width: 320 };

// SLOW(>=2s): two questions and a thread seeded, one item opened with More at a short phone's
// If this test fails because it is brittle, delete it.
test("the phone Inbox More menu taller than its box makes no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    await page.setViewportSize(SHORT_PHONE_SCREEN);
    await selectRow(page, seed.shortId);
    const controls = await headControls(page);
    const menu = await openCardMore(controls);
    await expect(menu, "More's panel is not drawn").toBeVisible();
    await expect(
      menu.getByRole("menuitem", { exact: true, name: "Open page" }),
      "More's panel does not hold the question's controls"
    ).toHaveCount(1);
    await expectRunsPast(menu, "More at 320 by 180", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 300 });
    expectNoUnnamedScrollStop({ "phone Inbox More at 320 by 180": stops });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions and a thread seeded, one marked and another opened, then a withdrawal.
// If this test fails because it is brittle, delete it.
test("on a phone a marked question another session withdraws takes the selection bar from the focus on its More, and the focus stays on the body with nothing scrolled @phone @phone-only", async ({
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
    const strip = readingView(page).locator("[data-inbox-reading-bar]");
    await expect(strip).toHaveCount(0);
    const more = bar.getByRole("button", { exact: true, name: "More selection actions" });
    await more.focus();
    await expect(more).toBeFocused();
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
    await expect(strip, "the bar's going drew no strip").toBeVisible();
    await expect(
      strip.getByRole("button", { exact: true, name: "Next item" }),
      "the strip came back without the item's controls"
    ).toBeVisible();
    await expectStillOnBody(page, offsets, before, "the selection bar went with the withdrawn row");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a question and a thread seeded, the question marked and the thread opened, a Reply
// If this test fails because it is brittle, delete it.
test("on a phone a marked question another session withdraws while the reader's Reply on the opened thread is held takes the selection bar from the focus on its More, and the focus stays on the body with nothing scrolled @phone @phone-only @webkit", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const question = await createAsk(issue.key, { question: "Ship the canary today?" }, session);
  const thread = replyRowId(
    await seedCommentThread(issue.key, "Who holds the pager?", "I do, until six.")
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice, "/", 2);
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await inboxRow(page, question.id).getByRole("checkbox").check();
    await expect(bar).toContainText("1 selected");
    await selectRow(page, thread);
    await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", thread);
    await expect(bar, "SETUP: the selection bar stands over the opened thread").toHaveCount(1);
    await expect(readingView(page).locator("[data-inbox-reading-bar]")).toHaveCount(0);

    const pane = inboxPane(page);
    await pane.getByRole("textbox", { name: "Reply" }).fill("Then I take it from six.");
    const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
    await expect(send).not.toHaveAttribute("aria-disabled", "true");
    await send.focus();
    const post = await holdFirstRequest(page, new RegExp(`/api/v1/issues/${issue.key}/comments$`), {
      method: "POST",
    });
    await page.keyboard.press("Enter");
    const held = await post.held;
    const committed = await held.fetch();
    try {
      expect(committed.ok(), "SETUP: the server committed the held Reply").toBe(true);
      await expect(send, "SETUP: the Reply is out").toHaveText("Sending…");
      const more = bar.getByRole("button", { exact: true, name: "More selection actions" });
      for (let pressed = 0; pressed < 80 && !(await holdsFocus(more)); pressed += 1) {
        await page.keyboard.press("Shift+Tab");
      }
      expect(
        await holdsFocus(more),
        `SETUP: Shift+Tab reaches the bar's More; the focus is on ${await describeFocus(page)}`
      ).toBe(true);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      await resolveAsk(
        question.id,
        { kind: "retracted", reason: "Answered on another issue." },
        session
      );
      await expect(inboxRow(page, question.id)).toHaveCount(0);
      await expect(bar, "SETUP: the withdrawal took the selection bar away").toHaveCount(0);
      await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", thread);
      const strip = readingView(page).locator("[data-inbox-reading-bar]");
      await expect(strip, "SETUP: the bar's going drew no strip").toBeVisible();
      await expect(
        strip.getByRole("button", { exact: true, name: "Next item" }),
        "SETUP: the strip came back without the item's controls"
      ).toBeVisible();
      await expect(send, "SETUP: the Reply is still out as the bar goes").toHaveText("Sending…");
      await frameAndTask(page);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another session's withdrawal took the selection bar while the reader's Reply was held"
      );
    } finally {
      await held.fulfill({ response: committed });
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions and a thread seeded, one opened, then its withdrawal.
// If this test fails because it is brittle, delete it.
test("on a phone an open question another session withdraws brings the list back with the focus on the body and nothing scrolled @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedPhoneInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await openPhoneInbox(alice);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    await selectRow(page, seed.shortId);
    const more = moreControl(page);
    await more.focus();
    await expect(more).toBeFocused();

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

test("PROBE3 old another session withdraws while the reader's Reply on the opened thread is held takes the selection bar from the focus on its More, and the focus stays on the body with nothing scrolled @phone @phone-only @webkit", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const question = await createAsk(issue.key, { question: "Ship the canary today?" }, session);
  const thread = replyRowId(
    await seedCommentThread(issue.key, "Who holds the pager?", "I do, until six.")
  );
  const alice = await asUser(browser, "alice");
  await alice.route(/\/api\/v1\/comments\//, async (route) => {
      const from = Date.now();
      await new Promise((resolve) => setTimeout(resolve, 1500));
      console.log(`PROBE3 held ${new URL(route.request().url()).pathname} ${Date.now() - from} ms`);
      await route.continue().catch(() => {});
    });
  try {
    const page = await openPhoneInbox(alice, "/", 2);
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await inboxRow(page, question.id).getByRole("checkbox").check();
    await expect(bar).toContainText("1 selected");
    await selectRow(page, thread);
    await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", thread);
    await expect(bar, "SETUP: the selection bar stands over the opened thread").toHaveCount(1);
    await expect(readingView(page).locator("[data-inbox-reading-bar]")).toHaveCount(0);

    const pane = inboxPane(page);
    await pane.getByRole("textbox", { name: "Reply" }).fill("Then I take it from six.");
    const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
    await send.focus();
    const post = await holdFirstRequest(page, new RegExp(`/api/v1/issues/${issue.key}/comments$`), {
      method: "POST",
    });
    await page.keyboard.press("Enter");
    const held = await post.held;
    const committed = await held.fetch();
    try {
      expect(committed.ok(), "SETUP: the server committed the held Reply").toBe(true);
      await expect(send, "SETUP: the Reply is out").toHaveText("Sending…");
      const more = bar.getByRole("button", { exact: true, name: "More selection actions" });
      for (let pressed = 0; pressed < 80 && !(await holdsFocus(more)); pressed += 1) {
        await page.keyboard.press("Shift+Tab");
      }
      expect(
        await holdsFocus(more),
        `SETUP: Shift+Tab reaches the bar's More; the focus is on ${await describeFocus(page)}`
      ).toBe(true);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      await resolveAsk(
        question.id,
        { kind: "retracted", reason: "Answered on another issue." },
        session
      );
      await expect(inboxRow(page, question.id)).toHaveCount(0);
      await expect(bar, "SETUP: the withdrawal took the selection bar away").toHaveCount(0);
      await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", thread);
      const strip = readingView(page).locator("[data-inbox-reading-bar]");
      await expect(strip, "SETUP: the bar's going drew no strip").toBeVisible();
      await expect(
        strip.getByRole("button", { exact: true, name: "Next item" }),
        "SETUP: the strip came back without the item's controls"
      ).toBeVisible();
      await expect(send, "SETUP: the Reply is still out as the bar goes").toHaveText("Sending…");
      await frameAndTask(page);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another session's withdrawal took the selection bar while the reader's Reply was held"
      );
    } finally {
      await held.fulfill({ response: committed });
    }
  } finally {
    await alice.close();
  }
});

test("PROBE3 new another session withdraws while the reader's Reply on the opened thread is held takes the selection bar from the focus on its More, and the focus stays on the body with nothing scrolled @phone @phone-only @webkit", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const question = await createAsk(issue.key, { question: "Ship the canary today?" }, session);
  const thread = replyRowId(
    await seedCommentThread(issue.key, "Who holds the pager?", "I do, until six.")
  );
  const alice = await asUser(browser, "alice");
  await alice.route(/\/api\/v1\/comments\//, async (route) => {
      const from = Date.now();
      await new Promise((resolve) => setTimeout(resolve, 1500));
      console.log(`PROBE3 held ${new URL(route.request().url()).pathname} ${Date.now() - from} ms`);
      await route.continue().catch(() => {});
    });
  try {
    const page = await openPhoneInbox(alice, "/", 2);
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await inboxRow(page, question.id).getByRole("checkbox").check();
    await expect(bar).toContainText("1 selected");
    await selectRow(page, thread);
    await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", thread);
    await expect(bar, "SETUP: the selection bar stands over the opened thread").toHaveCount(1);
    await expect(readingView(page).locator("[data-inbox-reading-bar]")).toHaveCount(0);

    const pane = inboxPane(page);
    await pane.getByRole("textbox", { name: "Reply" }).fill("Then I take it from six.");
    const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
    await expect(send).not.toHaveAttribute("aria-disabled", "true");
    await send.focus();
    const post = await holdFirstRequest(page, new RegExp(`/api/v1/issues/${issue.key}/comments$`), {
      method: "POST",
    });
    await page.keyboard.press("Enter");
    const held = await post.held;
    const committed = await held.fetch();
    try {
      expect(committed.ok(), "SETUP: the server committed the held Reply").toBe(true);
      await expect(send, "SETUP: the Reply is out").toHaveText("Sending…");
      const more = bar.getByRole("button", { exact: true, name: "More selection actions" });
      for (let pressed = 0; pressed < 80 && !(await holdsFocus(more)); pressed += 1) {
        await page.keyboard.press("Shift+Tab");
      }
      expect(
        await holdsFocus(more),
        `SETUP: Shift+Tab reaches the bar's More; the focus is on ${await describeFocus(page)}`
      ).toBe(true);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      await resolveAsk(
        question.id,
        { kind: "retracted", reason: "Answered on another issue." },
        session
      );
      await expect(inboxRow(page, question.id)).toHaveCount(0);
      await expect(bar, "SETUP: the withdrawal took the selection bar away").toHaveCount(0);
      await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", thread);
      const strip = readingView(page).locator("[data-inbox-reading-bar]");
      await expect(strip, "SETUP: the bar's going drew no strip").toBeVisible();
      await expect(
        strip.getByRole("button", { exact: true, name: "Next item" }),
        "SETUP: the strip came back without the item's controls"
      ).toBeVisible();
      await expect(send, "SETUP: the Reply is still out as the bar goes").toHaveText("Sending…");
      await frameAndTask(page);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another session's withdrawal took the selection bar while the reader's Reply was held"
      );
    } finally {
      await held.fulfill({ response: committed });
    }
  } finally {
    await alice.close();
  }
});
