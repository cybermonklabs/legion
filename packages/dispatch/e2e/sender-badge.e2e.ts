/** @stack real
 *  The badge beside an author's name holds what the server's session titles give, in the Inbox
 *  and in an issue's Threads tab: an approval, a comment thread and an ask's reply, each from a
 *  session whose title opens with an icon and from one whose title is words.
 *  The card's head reads the priority the server answers an issue takes from its parent. */
import { readFileSync } from "node:fs";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { type FakeSession, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, requestApproval } from "./api";
import { inboxPane, readingViewOf, selectRow } from "./inbox-pane";
import {
  asSession,
  holdReadMarks,
  replyRowId,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { hasReadingPane } from "./reading-pane";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const ICON_FAMILY = "Sender Badge Emoji";
const ICON_FONT = readFileSync(
  new URL("./fonts/noto-emoji/NotoColorEmoji-subset.ttf", import.meta.url)
).toString("base64");

const ICON_LED: FakeSession = {
  ...THREAD_SESSION,
  session_id: sessionIds.planner,
  title: "🚦 SIGNAL: relay watcher",
};
const WORDS_ONLY: FakeSession = {
  ...THREAD_SESSION,
  session_id: sessionIds.reviewer,
  title: "Mirror Watcher",
};

const AUTHORS = [
  { badge: "🚦", name: ICON_LED.title },
  { badge: "MW", name: WORDS_ONLY.title },
  { badge: "A", name: "alice" },
] as const;

const WIDTHS = [390, 1024, 1440] as const;

const SLACK = 0.5;

const CLIPS = ["clip", "hidden"];

interface BadgeReading {
  readonly aria: string | null;
  readonly below: number | null;
  readonly box: { readonly bottom: number; readonly top: number };
  readonly client: number;
  readonly line: string;
  readonly lines: number;
  readonly overflow: readonly [x: string, y: string];
  readonly scroll: number;
  readonly text: { readonly bottom: number; readonly top: number; readonly width: number };
  readonly words: string;
}

interface Seeded {
  readonly approval: string;
  readonly ask: string;
  readonly issue: string;
  readonly root: string;
  readonly session: FakeSession;
}

function threadsAt(key: string, record: string): string {
  return `${buildIssuePath({ key, kind: "threads", record })}?threads=1`;
}

function threadsPane(page: Page): Locator {
  return page.locator("#issue-threads-panel [data-testid='inbox-pane']");
}

async function drawIcons(page: Page): Promise<void> {
  await page.addInitScript(
    ({ data, family }) => {
      const bytes = Uint8Array.from(atob(data), (character) => character.charCodeAt(0));
      document.fonts.add(new FontFace(family, bytes));
      const sheet = new CSSStyleSheet();
      sheet.replaceSync(`:root { font-family: var(--font-sans), "${family}"; }`);
      document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
    },
    { data: ICON_FONT, family: ICON_FAMILY }
  );
}

async function expectIconFace(page: Page): Promise<void> {
  const faces = await page.evaluate(
    async (family) => (await document.fonts.load(`12px "${family}"`, "🚦")).length,
    ICON_FAMILY
  );
  expect(faces, `the page draws 🚦 in ${ICON_FAMILY}`).toBe(1);
}

async function seedAuthor(session: FakeSession, title: string, line: string): Promise<Seeded> {
  const issue = await createIssue({
    project: "CORE",
    spec: `# ${title}\n\n${line}`,
    title,
  });
  const approval = await requestApproval(
    issue.primary_artifact_id,
    { summary: "The replay draft." },
    asSession(session)
  );
  if (approval.ask === null) throw new Error("the approval request recorded no ask");
  const root = await seedCommentThread(
    issue.key,
    "How far back does a replay go?",
    "One hour, then it gives up.",
    session
  );
  const ask = await seedAskThread(
    issue.key,
    "Ship the replay change?",
    "Shipping it tonight.",
    session
  );
  return { approval: approval.ask.id, ask, issue: issue.key, root, session };
}

function readBadges(root: Element): BadgeReading[] {
  return [...root.querySelectorAll<HTMLElement>("[data-person-avatar]")]
    .filter((badge) => badge.checkVisibility())
    .map((badge) => {
      const text = document.createRange();
      text.selectNodeContents(badge);
      const rects = [...text.getClientRects()]
        .filter((rect) => rect.width > 0 && rect.height > 0)
        .sort((one, other) => one.top - other.top);
      let lines = 0;
      let foot = Number.NEGATIVE_INFINITY;
      for (const rect of rects) {
        if (rect.top >= foot - 1) lines += 1;
        foot = Math.max(foot, rect.bottom);
      }
      const line = badge.closest("[data-ask-byline], p");
      let below: number | null = null;
      for (
        let next = line?.nextElementSibling ?? null;
        next !== null && below === null;
        next = next.nextElementSibling
      ) {
        const words = document.createRange();
        words.selectNodeContents(next);
        const first = [...words.getClientRects()].find((rect) => rect.width > 0 && rect.height > 0);
        below = first?.top ?? null;
      }
      const box = badge.getBoundingClientRect();
      const bounds = text.getBoundingClientRect();
      const style = getComputedStyle(badge);
      return {
        aria: badge.getAttribute("aria-hidden"),
        below,
        box: { bottom: box.bottom, top: box.top },
        client: badge.clientHeight,
        line: line?.textContent ?? "",
        lines,
        overflow: [style.overflowX, style.overflowY] as const,
        scroll: badge.scrollHeight,
        text: { bottom: bounds.bottom, top: bounds.top, width: bounds.width },
        words: badge.textContent ?? "",
      };
    });
}

async function holdsBadges(
  page: Page,
  scope: Locator,
  author: FakeSession,
  what: string
): Promise<void> {
  await expect(
    scope.getByRole("link", { exact: true, name: author.title }).first(),
    `${what}: the author's whole title, icon and all, names the author`
  ).toBeVisible();
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    const at = `${what}, ${colorScheme}`;
    const readings = await scope.evaluate(readBadges);
    expect(
      readings.filter(({ line }) => line.includes(author.title)).length,
      `${at}: the badges beside ${author.title}`
    ).toBeGreaterThan(0);
    for (const reading of readings) {
      const who = AUTHORS.find(({ name }) => reading.line.includes(name));
      if (who === undefined) throw new Error(`${at}: a badge beside "${reading.line}"`);
      const { box, text } = reading;
      const beside = `${at}: the badge beside ${who.name}`;
      expect.soft(reading.aria, `${beside} is hidden from assistive technology`).toBe("true");
      expect.soft(reading.words, `${beside} holds`).toBe(who.badge);
      expect.soft(CLIPS, `${beside} clips its text across`).toContain(reading.overflow[0]);
      expect.soft(CLIPS, `${beside} clips its text down`).toContain(reading.overflow[1]);
      expect.soft(reading.lines, `${beside}: the lines its text takes`).toBe(1);
      expect.soft(reading.scroll, `${beside} holds one line`).toBeLessThanOrEqual(reading.client);
      expect.soft(text.top, `${beside}: its text's top`).toBeGreaterThanOrEqual(box.top - SLACK);
      expect
        .soft(text.bottom, `${beside}: its text's foot`)
        .toBeLessThanOrEqual(box.bottom + SLACK);
      expect.soft(reading.below, `${beside}: the message below it`).not.toBeNull();
      expect
        .soft(text.bottom, `${beside}: its text's foot stays above the message below it`)
        .toBeLessThanOrEqual((reading.below ?? Number.NEGATIVE_INFINITY) + SLACK);
      if (who.badge === "🚦") {
        expect.soft(text.width, `${beside}: 🚦 drawn in ${ICON_FAMILY}`).toBeGreaterThanOrEqual(14);
      }
    }
  }
  await page.emulateMedia({ colorScheme: "light" });
}

for (const width of WIDTHS) {
  // SLOW(>=2s): six items seeded, then each read in the Inbox and the Threads tab in both themes
  test(`the badge beside an author holds the icon alone or two letters on one line and clips them, in the Inbox and the Threads tab at ${width} px${width === 390 ? " @phone" : ""}`, async ({
    page,
  }) => {
    await drawIcons(page);
    await holdReadMarks(page);
    await setLiveSessions([ICON_LED, WORDS_ONLY]);
    await createProject({ key: "CORE", name: "Core" });
    const seeded = [
      await seedAuthor(ICON_LED, "Replay budget", "A replay stops after one hour of history."),
      await seedAuthor(WORDS_ONLY, "Mirror snapshot", "Each copy writes a snapshot before reads."),
    ];
    await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(6);
    await expectIconFace(page);
    for (const { approval, ask, root, session } of seeded) {
      for (const [row, item] of [
        [approval, "approval"],
        [replyRowId(root), "comment thread"],
        [replyRowId(ask), "ask's reply"],
      ] as const) {
        await selectRow(page, row);
        const scope = hasReadingPane(page) ? inboxPane(page) : readingViewOf(page, row);
        await holdsBadges(
          page,
          scope,
          session,
          `the Inbox's ${item} from ${session.title} at ${width} px`
        );
      }
    }
    for (const { approval, ask, issue, root, session } of seeded) {
      for (const [record, item] of [
        [approval, "approval"],
        [root, "comment thread"],
        [ask, "ask's reply"],
      ] as const) {
        await page.goto(threadsAt(issue, record));
        await holdsBadges(
          page,
          threadsPane(page),
          session,
          `the Threads tab's ${item} from ${session.title} at ${width} px`
        );
      }
    }
  });
}

interface GapReading {
  readonly before: string;
  readonly container: number;
  readonly gap: number;
  readonly headGap: number;
  readonly overlap: number;
}

function readGap(head: Element, source: string): GapReading {
  const controls = head.querySelector("[data-ask-head-controls]");
  const priority = controls?.querySelector("[data-ask-head-priority]");
  const urgency = controls?.querySelector<HTMLElement>("[data-ask-head-urgency]");
  const link = [...(priority?.querySelectorAll("a") ?? [])].find(
    (anchor) => anchor.textContent?.trim() === source
  );
  if (!controls || !urgency || link === undefined) {
    throw new Error(`the head draws no ${source} before its urgency`);
  }
  const shown = (root: Node) =>
    document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
      acceptNode: (node) =>
        node.nodeValue?.trim() &&
        node.parentElement?.checkVisibility() &&
        !node.parentElement.closest(".sr-only")
          ? NodeFilter.FILTER_ACCEPT
          : NodeFilter.FILTER_REJECT,
    });
  const lineBoxes = (element: Element) => {
    const boxes: DOMRect[] = [];
    const words = shown(element);
    for (let node = words.nextNode(); node !== null; node = words.nextNode()) {
      const range = document.createRange();
      range.selectNodeContents(node);
      boxes.push(...[...range.getClientRects()].filter((rect) => rect.width > 0));
    }
    return boxes;
  };
  let before = "";
  const all = shown(controls);
  for (let node = all.nextNode(); node !== null; node = all.nextNode()) {
    if (urgency.contains(node)) break;
    before = node.nodeValue?.trim() ?? "";
  }
  let box: Element | null = controls;
  while (box !== null && !getComputedStyle(box).containerName.split(" ").includes("askhead")) {
    box = box.parentElement;
  }
  const padded = box === null ? null : getComputedStyle(box);
  const sourceText = lineBoxes(link).at(-1);
  const urgencyText = lineBoxes(urgency)[0];
  if (sourceText === undefined || urgencyText === undefined) {
    throw new Error(`the head draws no words for ${source} or its urgency`);
  }
  const shared =
    Math.min(sourceText.bottom, urgencyText.bottom) - Math.max(sourceText.top, urgencyText.top);
  return {
    before,
    container:
      box === null || padded === null
        ? 0
        : box.clientWidth -
          Number.parseFloat(padded.paddingLeft) -
          Number.parseFloat(padded.paddingRight),
    gap: urgencyText.left - sourceText.right,
    headGap: Number.parseFloat(getComputedStyle(controls).columnGap),
    overlap: shared / Math.min(sourceText.height, urgencyText.height),
  };
}

// SLOW(>=2s): an issue under a P1 parent and its ask seeded, then its card read at four widths in the Inbox and the Threads tab.
test("the inherited priority's source keeps the head's gap before High, in the Inbox and the Threads tab, at 390, 1024, 1440 and 1728 px", async ({
  page,
}) => {
  await holdReadMarks(page);
  await setLiveSessions([WORDS_ONLY]);
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({
    priority: 1,
    project: "CORE",
    title: "Rotate every signing key",
  });
  const child = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: "Revoke the leaked deploy token",
  });
  const ask = await createAsk(
    child.key,
    { question: "Revoke the token tonight?", urgency: "high" },
    asSession(WORDS_ONLY)
  );
  const steps = new Set<string>();
  const numbers: Record<string, GapReading> = {};
  for (const width of [...WIDTHS, 1728]) {
    await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
    await page.goto("/");
    await selectRow(page, ask.id);
    const inbox = hasReadingPane(page) ? inboxPane(page) : readingViewOf(page, ask.id);
    for (const [place, scope] of [
      ["Inbox", inbox],
      ["Threads tab", threadsPane(page)],
    ] as const) {
      if (place === "Threads tab") await page.goto(threadsAt(child.key, ask.id));
      const head = scope.locator("[data-ask-card-head]").filter({ visible: true }).first();
      await expect(
        head.locator("[data-ask-head-urgency]"),
        `the ${place}'s head at ${width} px: its urgency`
      ).toHaveText("High");
      const reading = await head.evaluate(readGap, parent.key);
      const at = `the ${place}'s head at ${width} px`;
      const step = width < 768 ? "phone" : reading.container < 592 ? "tight" : "wide";
      steps.add(step);
      numbers[`${place} ${width}`] = reading;
      expect.soft(reading.before, `${at}: the words directly before High`).toBe(parent.key);
      expect
        .soft(reading.overlap, `${at}: ${parent.key} and High on one line`)
        .toBeGreaterThan(0.5);
      expect
        .soft(reading.gap, `${at} (${step}): the space between ${parent.key} and High`)
        .toBeCloseTo(reading.headGap, 0);
    }
  }
  console.log(`gap numbers: ${JSON.stringify(numbers)}`);
  expect([...steps].sort(), "the head's width steps the rows read").toEqual([
    "phone",
    "tight",
    "wide",
  ]);
});
