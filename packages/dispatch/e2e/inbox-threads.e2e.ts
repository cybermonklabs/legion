/** @stack real the drawer's own bar is read after a navigation cancels the first agents read, which
 *  a recording answers with the cancelled entry */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { openAgents, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getIssue, patchIssue } from "./api";
import { indexedBlockAsk } from "./editor";
import { listTrigger, openFilterPanel, pickFromList } from "./filters";
import { drawnBox, expectNoteOverTheHead } from "./head-note";
import { headControls, inboxPane, inboxRow, paneScroller, selectRow } from "./inbox-pane";
import { decisionBlock } from "./inbox-reading-pane";
import {
  asSession,
  replyRowId,
  seedAskThread,
  seedCommentThread,
  seedThirteen,
  THREAD_SESSION,
} from "./inbox-threads";
import { pressOnceTheShellListens } from "./keyboard";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

test("the drawer's own bar filters the drawer alone, and the Inbox page keeps its list", async ({
  browser,
}) => {
  await seedThirteen();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/?type=reply");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(7);

    await openAgents(page);
    await page.keyboard.press("i");
    const drawer = page.getByTestId("inbox-drawer");
    await expect(drawer).toBeVisible();
    const drawerRows = drawer.locator("[data-inbox-row]");
    await expect(drawerRows).toHaveCount(13);

    await openFilterPanel(page, drawer);
    await page.getByRole("button", { name: "Filter by type" }).click();
    const options = page.getByRole("listbox", { name: "Type options" });
    await options.getByRole("option", { name: /^Approval, / }).click();
    await expect(drawerRows).toHaveCount(2);
    await expect(page).toHaveURL(/\/agents$/);

    await page.keyboard.press("Escape");
    await drawer.getByRole("button", { name: "Close" }).click();
    await expect(drawer).toHaveCount(0);
    await page.goto("/?type=reply");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(7);
    await expect(page.getByRole("button", { name: "Remove Type: Approval filter" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

const LONG_REPLY = [
  "Here is the whole rollout note, in full.",
  "",
  ...Array.from({ length: 10 }, (_, index) => `- Step ${index + 1} of the mirror replay.`),
  "",
  "```sh",
  ...Array.from({ length: 6 }, (_, index) => `dispatch replay --window ${index + 1}h`),
  "```",
  "",
  "| Window | Attempts |",
  "| --- | --- |",
  ...Array.from({ length: 6 }, (_, index) => `| ${index + 1}h | ${index + 2} |`),
  "",
  ...Array.from({ length: 7 }, (_, index) => `Closing note ${index + 1} on the replay budget.`),
  "",
  "The last line of the reply, which has to be reachable.",
].join("\n");

const LAST_LINE = "The last line of the reply, which has to be reachable.";

async function clampedParts(turn: Locator): Promise<string[]> {
  return turn.evaluate((node) => {
    const faults: string[] = [];
    for (const element of [node, ...node.querySelectorAll("*")]) {
      if (!(element instanceof HTMLElement)) continue;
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

// SLOW(>=2s): it seeds an issue and a thread with a forty-line reply, signs in, loads the Inbox and
test("a long reply shows whole in the reading pane and on a card @phone", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const thread = await seedCommentThread(issue.key, "How far does the replay go?", LONG_REPLY);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(inboxRow(page, replyRowId(thread))).toBeVisible();
    await selectRow(page, replyRowId(thread));
    await expectWholeReply(inboxPane(page).locator("[data-inbox-thread-body]"));

    await openAgents(page);
    await pressOnceTheShellListens(page, "i");
    const drawer = page.getByRole("dialog", { name: "Inbox" });
    await expect(drawer).toBeVisible();
    await expectWholeReply(
      drawer.locator(`[data-inbox-row="${replyRowId(thread)}"] [data-inbox-thread-body]`)
    );
  } finally {
    await alice.close();
  }
});

async function expectWholeReply(body: Locator): Promise<void> {
  await expect(body).toBeVisible();
  const turn = body.locator("[data-inbox-thread-turn]").last();
  await expect(turn.locator("li")).toHaveCount(10);
  await expect(turn.locator("pre")).toHaveCount(1);
  await expect(turn.locator("table")).toHaveCount(1);
  await expect(turn.locator("table td")).toHaveCount(12);
  const last = turn.getByText(LAST_LINE);
  await last.scrollIntoViewIfNeeded();
  await expect(last).toBeInViewport();
  expect(await clampedParts(turn)).toEqual([]);
}

// SLOW(>=2s): open a live issue thread, change its priority, then reload to check the persisted value.
test("an issue thread's expanded Inbox header can change its issue priority @phone", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ priority: 3, project: "CORE", title: "Replay budget" });
  const thread = await seedCommentThread(issue.key, "What is the replay limit?", "Try the mirror.");
  const id = replyRowId(thread);
  for (const [width, previous, next] of [
    [1024, 3, 1],
    [390, 1, 2],
  ] as const) {
    await page.setViewportSize({ height: 900, width });
    await page.goto("/");
    await expect(inboxRow(page, id)).toBeVisible();
    await selectRow(page, id);
    const pane = inboxPane(page);
    const head = (await headControls(page)).locator("[data-ask-card-head]");
    if (width < 1024) {
      const more = page.getByRole("button", { name: "More", exact: true });
      await expect(more).toHaveCount(1);
      await expect(head.locator("[data-ask-more]")).toHaveCount(1);
      await more.click();
      const copy = head
        .locator("[data-ask-more-menu]")
        .getByRole("menuitem", { name: /^Copy reference / });
      await expect(copy).toHaveCount(1);
      await expect(copy).toBeVisible();
    }
    const picker = listTrigger(head, `Priority of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P${previous}`);
    await pickFromList(picker, `P${next}`);
    await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(next);
    await expect(pane.getByText("Try the mirror.")).toBeVisible();
  }
});

// SLOW(>=2s): the drawer loads a real issue thread and writes its new priority.
test("an issue thread's Inbox drawer card can change its issue priority @phone", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ priority: 0, project: "CORE", title: "Mirror lag" });
  await patchIssue(issue.key, { status: "in_progress" });
  const thread = await seedCommentThread(issue.key, "Does the mirror lag?", "Read the checkpoint.");
  await page.setViewportSize({ width: 390, height: 844 });

  await openAgents(page);
  await pressOnceTheShellListens(page, "i");
  const drawer = page.getByRole("dialog", { name: "Inbox" });
  const card = drawer.locator(`[data-inbox-row="${replyRowId(thread)}"]`);
  await expect(card.getByText("Read the checkpoint.")).toBeVisible();
  const head = card.locator("[data-ask-card-head]");
  await expect(head.getByRole("img", { name: /^In progress$/i })).toBeVisible();
  const picker = listTrigger(card, `Priority of ${issue.key}`);
  await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P0`);
  let refused = false;
  await page.route(`**/api/v1/issues/${issue.key}`, async (route) => {
    if (route.request().method() !== "PATCH" || refused) return route.fallback();
    refused = true;
    await route.fulfill({ status: 422, json: { error: "Priority unavailable" } });
  });
  await pickFromList(picker, "P2");
  const retry = card.locator("[data-ask-head-refusal]").getByRole("button", { name: "Retry" });
  await expect(retry).toBeVisible();
  expect(refused).toBe(true);
  expect((await getIssue(issue.key)).priority).toBe(0);
  const headBox = await head.boundingBox();
  if (headBox === null) throw new Error("The drawer card head has no box");
  for (const element of [
    head.getByRole("img", { name: /^In progress$/i }),
    head.locator("[data-ask-kind]"),
    retry,
  ]) {
    const box = await element.boundingBox();
    if (box === null) throw new Error("The status, kind or Retry has no box");
    expect(box.x).toBeGreaterThanOrEqual(headBox.x);
    expect(box.x + box.width).toBeLessThanOrEqual(Math.min(390, headBox.x + headBox.width));
  }
  await retry.click();
  await expect(retry).toHaveCount(0);
  await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(2);
  await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P2`);
  await pickFromList(picker, "P1");
  await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(1);
  await expect(card.getByText("Read the checkpoint.")).toBeVisible();
  await drawer.getByRole("button", { name: "Close" }).click();
  await expect(drawer).toHaveCount(0);
  await expect(page).toHaveURL(/\/agents$/);
});

const LONG_ROOT =
  "Does the mirror fall behind the ledger when a lease is refused twice in one window, and how long does it keep the stale checkpoint before it reads the next one?";
const LONG_REPLY_WORDS =
  "It keeps the stale checkpoint for one full window, then reads the next one from the ledger and drops the refused lease before it retries.";

function wordsUnderRefusal(card: Locator): Promise<{ read: string[]; under: string[] }> {
  return card.evaluate((root) => {
    const note = root.querySelector("[data-ask-head-refusal]");
    if (note === null) throw new Error("the card draws no refusal");
    const box = note.getBoundingClientRect();
    const read: string[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const words = node.textContent?.trim() ?? "";
      const parent = node.parentElement;
      if (words === "" || parent === null) continue;
      if (parent.closest("[data-ask-card-head], [data-ask-more-menu]") !== null) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      if ([...range.getClientRects()].some((rect) => rect.width > 0)) read.push(words);
    }
    const under = [...root.querySelectorAll("a, button, input, textarea")].flatMap((control) => {
      if (control.closest("[data-ask-card-head], [data-ask-more-menu]") !== null) return [];
      const rect = control.getBoundingClientRect();
      const over =
        rect.width > 0 &&
        rect.height > 0 &&
        rect.left < box.right - 1 &&
        rect.right > box.left + 1 &&
        rect.top < box.bottom - 1 &&
        rect.bottom > box.top + 1;
      return over ? [control.textContent?.trim() || control.tagName] : [];
    });
    return { read, under };
  });
}

for (const { host, lines, width } of [
  { host: "Threads tab", lines: 1, width: 1728 },
  { host: "split pane", lines: 1, width: 1024 },
  { host: "drawer", lines: 2, width: 390 },
] as const) {
  // SLOW(>=2s): a real issue thread, its priority write refused once, its More opened over the refusal, then Retry.
  test(`a thread's refused priority in the ${host} at ${width} px lies over the head band, moves no words and leaves More's Copy reference to the press`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ priority: 3, project: "CORE", title: "Mirror lag" });
    const thread = await seedCommentThread(issue.key, LONG_ROOT, LONG_REPLY_WORDS);
    const id = replyRowId(thread);
    let refused = false;
    await page.route(`**/api/v1/issues/${issue.key}`, async (route) => {
      if (route.request().method() !== "PATCH" || refused) return route.fallback();
      refused = true;
      await route.fulfill({ json: { error: "Priority unavailable" }, status: 422 });
    });
    const releaseRead = Promise.withResolvers<void>();
    let readStarted = false;
    if (host === "drawer") {
      page.once("close", () => releaseRead.resolve());
      await page.route(`**/api/v1/me/threads/${thread}/read`, async (route) => {
        if (route.request().method() !== "PUT") return route.fallback();
        readStarted = true;
        await releaseRead.promise;
        await route.continue();
      });
    }
    await page.setViewportSize({ height: 844, width });
    const at = `in the ${host} at ${width} px`;
    let card: Locator;
    if (host !== "drawer") {
      if (host === "split pane") {
        await page.goto("/");
        await selectRow(page, id);
      } else {
        const tab = buildIssuePath({ key: issue.key, kind: "threads", record: thread });
        await page.goto(`${tab}?threads=1`);
      }
      card = await headControls(page);
      await expect(
        card.locator("[data-pane-head-second]"),
        `${at} the pane head stands on ${lines} line(s)`
      ).toHaveCount(lines - 1);
    } else {
      await openAgents(page);
      await pressOnceTheShellListens(page, "i");
      card = page.getByRole("dialog", { name: "Inbox" }).locator(`[data-inbox-row="${id}"]`);
      await expect(card.getByRole("img", { name: "Unread", exact: true }).first()).toBeVisible();
      await expect.poll(() => readStarted, { message: "the real drawer read mark is waiting" }).toBe(true);
    }
    const still = [];
    for (const [what, part] of [
      ["the thread's first words", card.getByText(LONG_ROOT).first()],
      ["the reply", card.getByText(LONG_REPLY_WORDS)],
    ] as const) {
      still.push({ box: await drawnBox(part, `${at} ${what}`), part, what });
    }

    await pickFromList(listTrigger(card, `Priority of ${issue.key}`), "P1");
    const retry = card
      .locator("[data-ask-head-refusal]")
      .getByRole("button", { exact: true, name: "Retry" });
    await expect(retry).toBeVisible();
    expect(refused).toBe(true);
    if (host === "drawer") {
      releaseRead.resolve();
      await expect(card.getByRole("img", { name: "Unread", exact: true })).toHaveCount(0);
    }

    const words = await wordsUnderRefusal(card);
    expect(words.read.join(" "), `${at} the words the check reads`).toContain("Does the mirror");
    expect.soft(words.under, `${at} the controls the refusal stands over`).toEqual([]);
    await expectNoteOverTheHead(page, card, at, still);

    await retry.click();
    await expect(retry).toHaveCount(0);
    await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(1);
  });
}

for (const host of ["split pane", "drawer"] as const) {
  // SLOW(>=2s): a real issue and question, followed by opening and dismissing the card's More.
  test(`an Inbox question in the ${host} has one More with Copy reference`, async ({ page }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const block = "mirror-window";
    const question = "Which checkpoint should we keep?";
    const options = Array.from({ length: 9 }, (_, index) => `Window ${index + 1}`);
    const issue = await createIssue({
      project: "CORE",
      spec: decisionBlock(block, question, options).join("\n"),
      title: "Mirror plan",
    });
    const ask = await indexedBlockAsk(issue.key, block);
    expect(ask.options).toHaveLength(9);
    await page.setViewportSize({ height: 900, width: 1024 });
    await createAsk(issue.key, { question: "What changed in the other reply?" }, asSession());
    let card: Locator;
    if (host === "split pane") {
      await page.goto("/");
      await selectRow(page, ask.id);
      card = inboxPane(page);
    } else {
      await openAgents(page);
      await pressOnceTheShellListens(page, "i");
      card = page.getByRole("dialog", { name: "Inbox" }).locator(`[data-inbox-row="${ask.id}"]`);
    }
    const asked = card.locator("[data-ask-question]").getByText(question, { exact: true });
    await expect(asked).toBeVisible();
    const more = card.locator("[data-ask-card-head] [data-ask-more]");
    await expect(more).toHaveCount(1);
    await expect(more).toBeVisible();
    await expect(more).toHaveRole("button");
    await expect(more).toHaveAccessibleName(
      new RegExp(`^More for ${issue.key}(, ask \\d of \\d)?: Which checkpoint should we keep\\?$`)
    );
    const copy = card.getByRole("menuitem", { name: /^Copy reference / });
    await expect(copy).toHaveCount(0);
    if (host === "split pane") await paneScroller(page).focus();
    else await card.focus();
    await more.evaluate((button) => (button as HTMLButtonElement).click());
    await expect(more).toBeFocused();
    const other = card.getByRole("radio", { name: "Other", exact: true });
    await expect(other).not.toBeChecked();
    await page.keyboard.press("0");
    await expect.soft(other).not.toBeChecked();
    await expect.soft(more).toBeFocused();
    await expect(copy).toHaveCount(1);
    await expect(copy).toBeVisible();
    await copy.focus();
    const openedAddress = page.url();
    await page.keyboard.press("j");
    await expect.soft(page).toHaveURL(openedAddress);
    await page.keyboard.press("k");
    await page.keyboard.press("x");
    await expect.soft(page).toHaveURL(openedAddress);
    await expect.soft(page.getByRole("toolbar", { name: "Selected rows" })).toHaveCount(0);
    await expect.soft(copy).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(copy).toHaveCount(0);
    await expect(more).toBeFocused();
    if (host === "split pane") await paneScroller(page).focus();
    else await card.focus();
    await page.keyboard.press("0");
    await expect(other).toBeChecked();
    await expect(card.locator("[data-ask-answer]")).toBeFocused();
    if (host === "drawer") await page.setViewportSize({ height: 844, width: 390 });
    await page.evaluate(() => {
      navigator.clipboard.writeText = () => Promise.reject(new Error("Clipboard denied"));
      document.execCommand = () => false;
    });
    if (host === "split pane") await paneScroller(page).focus();
    else await card.focus();
    await page.keyboard.press("y");
    const failure = card.locator('[data-copy-status="failed"]');
    await expect(failure).toBeVisible();
    await expect(failure).toContainText(`dispatch://${issue.key}/ask/${ask.id}`);
    await expect(more).toHaveAttribute("aria-expanded", "false");
    await expectCopyFallbackFits(failure);
    await more.click();
    await expect(copy).toBeVisible();
    await expectCopyFallbackFits(failure);
    await page.evaluate(() => {
      document.execCommand = () => {
        document.body.toggleAttribute(
          "data-test-copy-fallback-focused",
          document.activeElement?.hasAttribute("data-copy-fallback") === true
        );
        return false;
      };
    });
    await copy.click();
    await expect(page.locator("body")).toHaveAttribute("data-test-copy-fallback-focused", "");
    await expect(copy).toBeFocused();
    await copy.focus();
    await page.keyboard.press("Tab");
    await expect(copy).toHaveCount(0);
    await expect(more).not.toBeFocused();
    await page.keyboard.press("Escape");
    await expect(more).not.toBeFocused();
    await expect(copy).toHaveCount(0);
  });
}

// SLOW(>=2s): one question seeded and its two-line drawer head read at 390 px.
test("at 390 px the drawer card's kind mark keeps its own height on the issue's line", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror plan" });
  const ask = await createAsk(issue.key, { question: "Which checkpoint?" }, asSession());
  await page.setViewportSize({ height: 844, width: 390 });
  await openAgents(page);
  await pressOnceTheShellListens(page, "i");
  const card = page.getByRole("dialog", { name: "Inbox" }).locator(`[data-inbox-row="${ask.id}"]`);
  const head = card.locator("[data-ask-card-head]").first();
  const kind = head.locator("[data-ask-kind]");
  const issueWords = head.locator("[data-ask-head-issue]");
  await expect(kind, "at 390 px the drawer head draws the kind mark").toBeVisible();
  const [kindBox, wordsBox] = await Promise.all([kind.boundingBox(), issueWords.boundingBox()]);
  if (kindBox === null || wordsBox === null) throw new Error("the drawer head draws no box");
  expect(
    kindBox.height,
    "at 390 px the kind mark keeps the height of its own words"
  ).toBeGreaterThanOrEqual(16);
  expect(
    Math.abs(kindBox.y + kindBox.height / 2 - (wordsBox.y + wordsBox.height / 2)),
    "at 390 px the kind mark stands on the line of the head's issue words"
  ).toBeLessThanOrEqual(2);
});

// SLOW(>=2s): open a real question and refuse its Snooze write before using the menu.
test("Copy reference fits inside a 390 px Inbox drawer after a Snooze refusal", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror plan" });
  const ask = await createAsk(issue.key, { question: "Which checkpoint?" }, asSession());
  await page.setViewportSize({ height: 844, width: 390 });
  await openAgents(page);
  await pressOnceTheShellListens(page, "i");
  const drawer = page.getByRole("dialog", { name: "Inbox" });
  const card = drawer.locator(`[data-inbox-row="${ask.id}"]`);
  await page.route(`**/api/v2/me/marks/ask/${ask.id}`, async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    await route.fulfill({ status: 422, json: { code: "INVALID_SNOOZE", error: "Snooze refused" } });
  });
  await pickFromList(listTrigger(card, /^Snooze /), "Tomorrow");
  await expect(card.getByRole("alert")).toContainText("Snooze refused");
  await card
    .getByRole("button", { exact: true, name: `More for ${issue.key}: Which checkpoint?` })
    .click();
  const copy = card.getByRole("menuitem", { name: /^Copy reference / });
  await expect(copy).toBeVisible();
  const drawerBox = await drawer.boundingBox();
  const copyBox = await copy.boundingBox();
  if (drawerBox === null || copyBox === null)
    throw new Error("The drawer or Copy reference has no box");
  expect(copyBox.x).toBeGreaterThanOrEqual(drawerBox.x);
  expect(copyBox.x + copyBox.width).toBeLessThanOrEqual(
    Math.min(390, drawerBox.x + drawerBox.width)
  );
  await copy.click();
  await expect
    .poll(() => page.evaluate(() => navigator.clipboard.readText()))
    .toBe(`dispatch://${issue.key}/ask/${ask.id}`);
});

async function expectCopyFallbackFits(failure: Locator): Promise<void> {
  const fallback = failure.locator("code");
  await expect(fallback).toBeVisible();
  const visibleReference = await fallback.evaluate((element) => {
    const host = element.closest("[data-ask-card-head], [data-ask-head-refusal]");
    if (host === null)
      throw new Error("Copy feedback is outside the card head and its refusal row");
    const drawnFrames = (part: Element): Element[] =>
      getComputedStyle(part).display === "contents"
        ? [...part.children].flatMap(drawnFrames)
        : [part];
    const boxes = drawnFrames(host).map((part) => part.getBoundingClientRect());
    if (boxes.length === 0) throw new Error("The card head stands around no drawn part");
    const frame = {
      left: Math.min(...boxes.map((box) => box.left)),
      right: Math.max(...boxes.map((box) => box.right)),
    };
    const text = document.createRange();
    text.selectNodeContents(element);
    const lines = [...text.getClientRects()];
    return (
      getComputedStyle(element).userSelect === "all" &&
      lines.length !== 0 &&
      lines.every(
        (line) => line.left >= frame.left && line.right <= Math.min(frame.right, innerWidth)
      )
    );
  });
  expect(visibleReference).toBe(true);
}

for (const host of ["split pane", "drawer"] as const) {
  // SLOW(>=2s): seed a real issue and check the opened card's named controls and geometry.
  test(`an Inbox card in the ${host} leads with priority and status, then the issue`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ priority: 1, project: "CORE", title: "Mirror plan" });
    const ask = await createAsk(
      issue.key,
      { question: "Which checkpoint?", urgency: "high" },
      asSession()
    );
    await page.setViewportSize({ height: 900, width: 1440 });
    let card: Locator;
    if (host === "split pane") {
      await page.goto("/");
      await selectRow(page, ask.id);
      card = inboxPane(page);
    } else {
      await openAgents(page);
      await pressOnceTheShellListens(page, "i");
      card = page.getByRole("dialog", { name: "Inbox" }).locator(`[data-inbox-row="${ask.id}"]`);
    }
    const owner = card.getByRole("link", { exact: true, name: `${issue.key} Mirror plan` });
    await expect(owner).toBeVisible();
    const head = owner.locator("xpath=ancestor::*[@data-ask-card-head][1]");
    const priority = head.getByRole("button", { name: `Priority of ${issue.key} P1` });
    const status = head.getByRole("img", { exact: true, name: "Triage" });
    const kind = head.locator("[data-ask-kind]");
    await expect(priority).toBeVisible();
    const urgency = head.getByText("High", { exact: true });
    await expect(urgency).toBeVisible();
    const [priorityBox, urgencyBox] = await Promise.all([
      priority.boundingBox(),
      urgency.boundingBox(),
    ]);
    if (priorityBox === null || urgencyBox === null)
      throw new Error("Priority or urgency has no box");
    expect(urgencyBox.y).toBeLessThan(priorityBox.y + priorityBox.height);
    expect(urgencyBox.y + urgencyBox.height).toBeGreaterThan(priorityBox.y);
    expect(urgencyBox.x - (priorityBox.x + priorityBox.width)).toBeGreaterThanOrEqual(0);
    expect(urgencyBox.x - (priorityBox.x + priorityBox.width)).toBeLessThanOrEqual(16);
    await expect(status).toBeVisible();
    await expect(kind).toHaveAttribute("data-ask-kind", "question");
    await expect.poll(() => kind.ariaSnapshot()).toBe("- text: Question");
    const gaps = await head.evaluate((element) => {
      const mark = element.querySelector("[data-ask-kind]");
      const line =
        mark === null ? null : mark.closest("[data-pane-head-line] > *, [data-ask-card-head]");
      if (mark === null || line === null)
        throw new Error("The card head draws no line around its kind mark");
      const style = getComputedStyle(line);
      const lineBox = line.getBoundingClientRect();
      const markBox = mark.getBoundingClientRect();
      return {
        right: lineBox.right - Number.parseFloat(style.paddingRight) - markBox.right,
        top: markBox.top - lineBox.top - Number.parseFloat(style.paddingTop),
      };
    });
    expect(gaps.right).toBeGreaterThanOrEqual(0);
    expect(gaps.right).toBeLessThanOrEqual(8);
    expect(gaps.top).toBeGreaterThanOrEqual(0);
    expect(gaps.top).toBeLessThanOrEqual(8);
    const order = await head.evaluate((element) =>
      Array.from(
        element.querySelectorAll("[data-issue-unit], [data-issue-priority], [data-status-glyph]")
      ).map((control) =>
        control.hasAttribute("data-issue-unit")
          ? "issue"
          : control.hasAttribute("data-issue-priority")
            ? "priority"
            : "status"
      )
    );
    expect(order.slice(0, 3)).toEqual(["priority", "status", "issue"]);
  });
}

// SLOW(>=2s): load an ask through its real reply-thread row.
test("the opened reply to a question has one reference action", async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror plan" });
  const question = "Which checkpoint should we keep?";
  const askId = await seedAskThread(issue.key, question, "Keep the morning checkpoint.");
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto(`/?${new URLSearchParams({ item: replyRowId(askId) })}`);
  const card = inboxPane(page);
  await expect(card.getByText("Keep the morning checkpoint.")).toBeVisible();
  const name = `Copy reference dispatch://${issue.key}/ask/${askId}`;
  const copy = card.getByRole("menuitem", { exact: true, name });
  await expect(copy).toHaveCount(0);
  await card.getByRole("button", { exact: true, name: "More" }).click();
  await expect(copy).toHaveCount(1);
  await expect(copy).toBeVisible();
});

// SLOW(>=2s): seed a long issue title and open its question in the split and phone layouts.
test("the Inbox card head keeps the whole issue key and shortens its title at a word", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const title =
    "Replay the corrected mirror checkpoint before the maintenance window so downstream readers can finish reconciling the archived records after the rollout";
  const issue = await createIssue({ project: "CORE", title });
  const question = "Which checkpoint should we keep?";
  const ask = await createAsk(issue.key, { question }, asSession());
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto("/");
  await selectRow(page, ask.id);
  const splitOwner = inboxPane(page).getByRole("link", {
    exact: true,
    name: `${issue.key} ${title}`,
  });
  await expectWordBoundaryTitle(splitOwner, issue.key, title);
  await page.setViewportSize({ height: 844, width: 390 });
  const phoneOwner = page
    .locator("[data-inbox-reading-title]")
    .getByRole("link", { exact: true, name: `${issue.key} ${title}` });
  await expectWordBoundaryTitle(phoneOwner, issue.key, title);
});

async function expectWordBoundaryTitle(owner: Locator, issueKey: string, title: string) {
  await expect(owner).toBeVisible();
  const key = owner.getByText(issueKey, { exact: true });
  await expect(key).toBeVisible();
  const displayed = owner.locator("[data-card-issue-title]");
  await expect(displayed).toHaveText(/…$/);
  const words = (await displayed.textContent())?.trim().slice(0, -1);
  expect(words).toBeTruthy();
  expect(title.startsWith(`${words} `)).toBe(true);
  await expect(owner).toHaveAttribute("title", `${issueKey} ${title}`);
}
