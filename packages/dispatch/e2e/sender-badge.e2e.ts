/** @stack real scratch: reads the sender's badge and the gap before High on the real card */
import { readFileSync } from "node:fs";

import { agentRow, type FakeSession, setLiveSessions } from "./agents";
import { createAsk, createIssue, createMessage, createProject } from "./api";
import { inboxPane, readingViewOf, selectRow } from "./inbox-pane";
import {
  asSession,
  holdReadMarks,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { hasReadingPane } from "./reading-pane";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const FAMILY = "Sender Badge Emoji";
const FONT = readFileSync(
  new URL("./fonts/noto-emoji/NotoColorEmoji-subset.ttf", import.meta.url)
).toString("base64");

const SENDERS = [
  {
    id: sessionIds.planner,
    kind: "icon",
    large: "🚦",
    small: "🚦",
    title: "🚦 SIGNAL: relay watcher",
  },
  { id: sessionIds.tester, kind: "plain", large: "LI", small: "LI", title: "Lease index" },
  { id: sessionIds.reviewer, kind: "wide MW", large: "MW", small: "M", title: "Mirror Watcher" },
  { id: sessionIds.observer, kind: "wide WW", large: "WW", small: "W", title: "Window Warden" },
  {
    id: sessionIds.planner,
    kind: "ring W",
    large: "W\u030AW\u030A",
    small: "W\u030A",
    title: "W\u030Aide W\u030Aater",
  },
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
  const text = badge.firstChild;
  if (!(text instanceof Text)) throw new Error(`no letters in ${badge.outerHTML}`);
  const box = badge.getBoundingClientRect();
  const characters = [...new Intl.Segmenter().segment(text.data)].map(({ index, segment }) => {
    const range = document.createRange();
    range.setStart(text, index);
    range.setEnd(text, index + segment.length);
    return { rect: range.getBoundingClientRect(), segment };
  });
  const drawn = characters.filter(({ rect }) => rect.top < box.bottom);
  const two = (value: number) => Math.round(value * 100) / 100;
  const left = Math.min(...drawn.map(({ rect }) => rect.left));
  const right = Math.max(...drawn.map(({ rect }) => rect.right));
  return {
    cut: two(Math.max(0, box.left - left, right - box.right)),
    drawn: drawn.map(({ segment }) => segment).join(""),
    font: getComputedStyle(badge).fontSize,
    height: two(box.height),
    textWidth: two(right - left),
    width: two(box.width),
  };
}

async function readAt(
  badge: Locator,
  where: string,
  expected: string,
  size: number,
  picture: string
) {
  await expect(badge, `${where}: the badge`).toBeVisible();
  const read = await badge.evaluate(readBadge);
  console.log(`BADGE ${JSON.stringify({ where, ...read })}`);
  await badge.screenshot({ path: picture });
  expect.soft(read.drawn, `${where}: it draws`).toBe(expected);
  expect.soft([read.width, read.height], `${where}: its size`).toEqual([size, size]);
  expect.soft(read.cut, `${where}: px cut at the side`).toBeLessThanOrEqual(0.1);
  expect.soft(read.font, `${where}: its type`).toBe("12px");
}

for (const { height, touch, width } of SIZES) {
  for (const { id, kind, large, small, title } of SENDERS) {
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
        await createMessage(issue.key, { body: "A message on the issue." }, asSession(session));
        const asked = await createMessage(issue.key, {
          body: "Can this ship?",
          delivery: "btw",
          target: `session:${id}`,
        });
        await createMessage(
          issue.key,
          { body: "Once the build is green.", in_reply_to: asked.id },
          asSession(session)
        );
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
            .filter({ has: page.locator("[data-person-avatar]") })
            .last();
          const where = `Inbox ${item}, ${kind}, ${width} px`;
          await readAt(
            line.locator("[data-person-avatar]").first(),
            where,
            small,
            20,
            testInfo.outputPath(`${item}-${kind.replace(" ", "-")}-${width}.png`)
          );
          await scope
            .locator("article")
            .first()
            .screenshot({
              path: testInfo.outputPath(`card-${item}-${kind.replace(" ", "-")}-${width}.png`),
            });
        }
        await page.goto(`/issues/${issue.key}/conversation`);
        await expect(page.getByText("A message on the issue.").first()).toBeVisible();
        const big = page
          .locator("[data-turn]")
          .filter({ hasText: "A message on the issue." })
          .locator("[data-person-avatar]");
        await readAt(
          big.first(),
          `Conversation, ${kind}, ${width} px`,
          large,
          32,
          testInfo.outputPath(`conversation-${kind.replace(" ", "-")}-${width}.png`)
        );
        await page.goto("/agents");
        const card = agentRow(page, id);
        await card.getByRole("button", { exact: true, name: title }).click();
        await expect(card.getByText("Once the build is green.").first()).toBeVisible();
        await readAt(
          card
            .locator("[data-turn]")
            .filter({ hasText: "Once the build is green." })
            .locator("[data-person-avatar]")
            .last(),
          `Agents page, ${kind}, ${width} px`,
          large,
          32,
          testInfo.outputPath(`agents-${kind.replace(" ", "-")}-${width}.png`)
        );
      } finally {
        await user.close();
      }
    });
  }
}
