/** @stack real scratch: reads the sender's badge and the gap before High on the real card */
import { readFileSync } from "node:fs";

import { type FakeSession, setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { dragDividerTo, inboxPane, readingViewOf, selectRow } from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { hasReadingPane } from "./reading-pane";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const FAMILY = "Sender Badge Emoji";
const FONT = readFileSync(
  new URL("./fonts/noto-emoji/NotoColorEmoji-subset.ttf", import.meta.url)
).toString("base64");

const SENDERS = [
  { badge: "🚦", id: sessionIds.planner, kind: "icon", title: "🚦 SIGNAL: relay watcher" },
  { badge: "LI", id: sessionIds.tester, kind: "plain", title: "Lease index" },
  { badge: "MW", id: sessionIds.reviewer, kind: "wide MW", title: "Mirror Watcher" },
  { badge: "WW", id: sessionIds.observer, kind: "wide WW", title: "Window Warden" },
] as const;

const SIZES = [
  { height: 844, touch: true, width: 390 },
  { height: 900, touch: false, width: 1024 },
  { height: 900, touch: false, width: 1440 },
] as const;

async function drawIcons(page: Page): Promise<void> {
  await page.addInitScript(
    ({ data, family }) => {
      const bytes = Uint8Array.from(atob(data), (character) => character.charCodeAt(0));
      document.fonts.add(new FontFace(family, bytes));
      const sheet = new CSSStyleSheet();
      sheet.replaceSync(`:root { font-family: var(--font-sans), "${family}"; }`);
      document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
    },
    { data: FONT, family: FAMILY }
  );
}

function readBadge(badge: HTMLElement) {
  const box = badge.getBoundingClientRect();
  const range = document.createRange();
  range.selectNodeContents(badge);
  const text = range.getBoundingClientRect();
  const style = getComputedStyle(badge);
  const pen = document.createElement("canvas").getContext("2d");
  if (pen === null) throw new Error("no canvas");
  pen.font = `${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
  const ink = pen.measureText(badge.textContent ?? "");
  const middle = text.left + text.width / 2;
  const inkLeft = middle - ink.width / 2 - ink.actualBoundingBoxLeft;
  const inkRight = middle - ink.width / 2 + ink.actualBoundingBoxRight;
  const two = (value: number) => Math.round(value * 100) / 100;
  return {
    cutAdvance: two(Math.max(0, box.left - text.left, text.right - box.right)),
    cutInk: two(Math.max(0, box.left - inkLeft, inkRight - box.right)),
    font: pen.font.slice(0, 60),
    height: two(box.height),
    inkWidth: two(inkRight - inkLeft),
    lines: new Set([...range.getClientRects()].map((rect) => Math.round(rect.top))).size,
    nodes: [...badge.childNodes].map((node) => node.nodeName),
    overflow: style.overflowX,
    textBottomPast: two(Math.max(0, text.bottom - box.bottom)),
    textTopPast: two(Math.max(0, box.top - text.top)),
    textWidth: two(text.width),
    width: two(box.width),
    words: badge.textContent ?? "",
  };
}

async function readAt(badge: Locator, where: string, expected: string, size: number, picture: string) {
  await expect(badge, `${where}: the badge`).toBeVisible();
  const read = await badge.evaluate(readBadge);
  console.log(`BADGE ${JSON.stringify({ where, ...read })}`);
  await badge.screenshot({ path: picture });
  expect.soft(read.words, `${where}: it holds one thing`).toBe(expected);
  expect.soft(read.lines, `${where}: on one line`).toBe(1);
  expect.soft([read.width, read.height], `${where}: its size`).toEqual([size, size]);
  expect.soft(read.cutInk, `${where}: px of a letter cut at the side`).toBeLessThanOrEqual(0.25);
  expect.soft(read.textBottomPast, `${where}: px cut below`).toBeLessThanOrEqual(0.5);
}

for (const { height, touch, width } of SIZES) {
  for (const { badge, id, kind, title } of SENDERS) {
    // SLOW(>=2s): a question, a comment and a conversation from one sender, each read on its page.
    test(`scratch: the badge of a sender, ${kind}, ${width} px`, async ({ browser }, testInfo) => {
      test.setTimeout(90_000);
      const session: FakeSession = { ...THREAD_SESSION, session_id: id, title };
      const user = await asUser(browser, "alice", {
        deviceScaleFactor: 4,
        hasTouch: touch,
        isMobile: touch,
        viewport: { height, width },
      });
      try {
        await setLiveSessions([session]);
        await createProject({ key: "CORE", name: "Core" });
        const issue = await createIssue({ project: "CORE", title: "Replay budget" });
        const ask = await createAsk(
          issue.key,
          { question: "How far back does a replay go?" },
          asSession(session)
        );
        const root = await seedCommentThread(
          issue.key,
          "Which window suits the replay?",
          "Two hours from tonight.",
          session
        );
        await createComment(issue.key, { body: "A comment on the issue." }, asSession(session));
        const page = await user.newPage();
        await drawIcons(page);
        await holdReadMarks(page);
        await page.goto("/");
        for (const [row, item] of [
          [ask.id, "question"],
          [replyRowId(root), "comment"],
        ] as const) {
          await selectRow(page, row);
          const scope = hasReadingPane(page) ? inboxPane(page) : readingViewOf(page, row);
          const line = scope
            .locator("[data-ask-byline], p, span")
            .filter({ has: page.getByRole("link", { exact: true, name: title }) })
            .filter({ has: page.locator("[data-ask-avatar]") })
            .last();
          const where = `Inbox ${item}, ${kind}, ${width} px`;
          await readAt(
            line.locator("[data-ask-avatar]").first(),
            where,
            badge,
            20,
            testInfo.outputPath(`${item}-${kind.replace(" ", "-")}-${width}.png`)
          );
          await scope.locator("article").first().screenshot({
            path: testInfo.outputPath(`card-${item}-${kind.replace(" ", "-")}-${width}.png`),
          });
        }
        await page.goto(`/issues/${issue.key}/conversation`);
        await expect(page.getByText("A comment on the issue.").first()).toBeVisible();
        const thread = page.getByText("1 reply").first();
        await expect(thread).toBeVisible();
        await page.getByText("Expand thread", { exact: true }).nth(1).click();
        await expect(page.getByText("Two hours from tonight.").first()).toBeVisible();
        const big = page.locator("span.h-8.w-8[aria-hidden='true']").filter({ hasText: badge });
        await readAt(
          big.first(),
          `Conversation, ${kind}, ${width} px`,
          badge,
          32,
          testInfo.outputPath(`conversation-${kind.replace(" ", "-")}-${width}.png`)
        );
      } finally {
        await user.close();
      }
    });
  }
}

function readGap(head: Element, source: string) {
  const priority = head.querySelector("[data-ask-head-priority]");
  const urgency = head.querySelector("[data-ask-head-urgency]");
  const controls = head.querySelector("[data-ask-head-controls]");
  const link = [...(priority?.querySelectorAll("a") ?? [])].find(
    (anchor) => anchor.textContent?.trim() === source
  );
  if (!urgency || !controls || link === undefined) throw new Error("the head lacks a part");
  const edges = (element: Element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const boxes = [...range.getClientRects()].filter((rect) => rect.width > 1);
    return { bottom: Math.max(...boxes.map((one) => one.bottom)), left: Math.min(...boxes.map((one) => one.left)), right: Math.max(...boxes.map((one) => one.right)), top: Math.min(...boxes.map((one) => one.top)) };
  };
  const from = edges(link);
  const to = edges(urgency);
  return {
    card: head.closest("article")?.getBoundingClientRect().width ?? 0,
    gap: Math.round((to.left - from.right) * 100) / 100,
    headGap: Number.parseFloat(getComputedStyle(controls).columnGap),
    oneLine: Math.min(from.bottom, to.bottom) > Math.max(from.top, to.top),
  };
}

// SLOW(>=2s): an issue under a P1 parent, its card read at two set widths.
test("scratch: the gap before High with the card 800 and 480 px wide", async ({ page }, testInfo) => {
  test.setTimeout(90_000);
  await holdReadMarks(page);
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ priority: 1, project: "CORE", title: "Rotate every signing key" });
  const child = await createIssue({ parent: parent.key, project: "CORE", title: "Revoke the token" });
  const ask = await createAsk(
    child.key,
    { question: "Revoke the token tonight?", urgency: "high" },
    asSession(THREAD_SESSION)
  );
  for (const [width, window] of [
    [800, 1800],
    [480, 1100],
  ] as const) {
    await page.setViewportSize({ height: 900, width: window });
    await page.goto("/");
    await selectRow(page, ask.id);
    const card = inboxPane(page).locator("article").first();
    await expect(card).toBeVisible();
    for (let turn = 0; turn < 6; turn += 1) {
      const drawn = (await card.boundingBox())?.width ?? 0;
      if (Math.abs(drawn - width) <= 0.5) break;
      const divider = await page.getByTestId("inbox-pane-divider").boundingBox();
      if (divider === null) throw new Error("no divider");
      await dragDividerTo(page, divider.x + divider.width / 2 + drawn - width);
    }
    const head = card.locator("[data-ask-card-head]").filter({ visible: true }).first();
    await expect(head.locator("[data-ask-head-urgency]")).toHaveText("High");
    const read = await head.evaluate(readGap, parent.key);
    console.log(`GAP ${JSON.stringify({ asked: width, ...read })}`);
    await head.screenshot({ path: testInfo.outputPath(`gap-${width}.png`) });
    expect.soft(Math.abs(read.card - width), `the card stands at ${width} px`).toBeLessThanOrEqual(1);
    expect.soft(read.oneLine, `${width} px: one line`).toBe(true);
    expect.soft(read.gap, `${width} px: the gap before High`).toBeCloseTo(read.headGap, 0);
  }
});
