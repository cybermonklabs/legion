import { expect, type Locator, type Page, type TestInfo } from "@playwright/test";

import { EMPTY_STATE_LINES } from "../web/src/features/issue-page/page-words";
import { COMPACT_VIEWPORT_QUERY, INBOX_SPLIT_WIDTH } from "../web/src/features/shell/useDialog";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  getAsk,
  handAskOn,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import {
  dashboardAskRow,
  type HeadSurface,
  headOrderBoxes,
  STUB_HEAD_SURFACES,
} from "./ask-card-head-surfaces";
import { indexedBlockAsk } from "./editor";
import { openDrawerRow, peekTrigger } from "./inbox-drawer";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import { settledState } from "./settled";

const writer = {
  actor: { id: "e2e-card-head-layout", kind: "session" as const },
  as: "agent" as const,
};
const baselineWriter = {
  actor: { id: "e2e-card-head-baseline", kind: "session" as const },
  as: "agent" as const,
};
const loader = {
  actor: { id: "e2e-card-head-load", kind: "session" as const },
  as: "agent" as const,
};
const SHORT_TITLE = "Ledger cap";
// Exactly 160 characters, all whole words.
const LONG_TITLE = `${"ledger ".repeat(22)}window`;
const MAIN_HEAD = { 1440: 90, 1024: 142, 390: 52 } as const;
// Body top minus reading-surface top, measured with no replies on main at
// 901d96f93991b9c6999a43aac54a545979cc5ac3.
const PHONE_BOUND = 92;
const WIDTHS = [1440, 1024, 390] as const;
const OPTIONS = [{ label: "Ship" }, { label: "Hold" }];
const BLOCK = "head-decision";

interface Seed {
  askId: string;
  issueKey: string;
  title: string;
  documentSlug?: string;
  kind?: "approval";
}

export interface LayoutScene {
  baseline: Seed;
  approval: Seed;
  block: Seed;
  loaded: Seed;
  question: Seed;
  titled: Seed[];
}

export async function seedLayout(): Promise<LayoutScene> {
  // Use the same project, writer and issue as the main measurement.
  await createProject({ key: "HEAD", name: "Head measurement" });
  const baselineIssue = await createIssue({ project: "HEAD", title: "Head measurement issue" });
  await patchIssue(baselineIssue.key, { priority: 1 });
  const baselineAsk = await createAsk(
    baselineIssue.key,
    {
      options: [{ label: "Yes" }, { label: "No" }],
      question: "Should this run?",
      urgency: "high",
    },
    baselineWriter
  );
  await createProject({ default_assignee: "alice", key: "LAYOUT", name: "Card layout" });
  const issue = await createIssue({
    force: true,
    assignee: "alice",
    project: "LAYOUT",
    spec: "# Layout\n\nThe mirror holds its window during the copy.\n",
    title: "The mirror keeps its reading window",
  });
  await patchIssue(issue.key, { priority: 1, status: "in_progress" });
  const question = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "mirror holds its window" },
      options: OPTIONS,
      question: "Should the mirror copy before the window closes?",
      urgency: "high",
    },
    writer
  );
  await handAskOn(question.id, "alice");
  const document = await createIssueArtifact(
    issue.key,
    {
      content: [
        "# Decision",
        "",
        `:::ask{#${BLOCK} urgency="high" multiple="false" state="open"}`,
        "Which image should the mirror use?",
        "",
        "- Shared: One image for every machine.",
        "- Local: Each machine keeps its image.",
        ":::",
        "",
      ].join("\n"),
      name: "mirror-decision.md",
    },
    writer
  );
  const block = await indexedBlockAsk(issue.key, BLOCK);
  const loaded = await createAsk(
    issue.key,
    {
      options: OPTIONS,
      question: "Which window does the seeded load use?",
      urgency: "high",
    },
    loader
  );
  const thread = await createComment(issue.key, { body: "The load's first thread entry." }, loader);
  await createComment(issue.key, { body: "The load's reply.", reply_to: thread.id });
  expect(block.block_id).toBe(BLOCK);
  expect(block.block_artifact?.id).toBe(document.artifact.id);
  const loadedAsk = (await getAsk(loaded.id)).ask;
  expect(loadedAsk.block_id ?? null, "the load-shaped question has no block").toBeNull();
  expect(
    loadedAsk.block_artifact ?? null,
    "the load-shaped question has no block document"
  ).toBeNull();
  expect(
    loadedAsk.asked_of ?? null,
    "the load-shaped question names no asked-of person"
  ).toBeNull();
  for (const id of [question.id, block.id, loaded.id]) {
    expect((await getAsk(id)).ask.waiting_on, `${id} waits on the reader`).toBe("human");
  }

  const review = await createIssue({
    assignee: "alice",
    force: true,
    project: "LAYOUT",
    spec: "# Review\n\nApprove this plan.\n",
    title: "Review the mirror plan",
  });
  await patchIssue(review.key, { priority: 1, status: "in_progress" });
  const approval = withOpenedAsk(await requestApproval(review.primary_artifact_id, {}, writer));
  const titled: Seed[] = [];
  for (const [title, text] of [
    [SHORT_TITLE, "Does the short title fit?"],
    [LONG_TITLE, "Does the long title fit?"],
  ] as const) {
    const owner = await createIssue({ assignee: "alice", force: true, project: "LAYOUT", title });
    await patchIssue(owner.key, { priority: 1, status: "in_progress" });
    const ask = await createAsk(
      owner.key,
      { options: OPTIONS, question: text, urgency: "high" },
      writer
    );
    titled.push({ askId: ask.id, issueKey: owner.key, title });
  }
  return {
    baseline: { askId: baselineAsk.id, issueKey: baselineIssue.key, title: baselineIssue.title },
    approval: {
      askId: approval.ask.id,
      issueKey: review.key,
      kind: "approval",
      title: review.title,
    },
    block: {
      askId: block.id,
      documentSlug: document.artifact.slug,
      issueKey: issue.key,
      title: issue.title,
    },
    loaded: { askId: loaded.id, issueKey: issue.key, title: issue.title },
    question: { askId: question.id, issueKey: issue.key, title: issue.title },
    titled,
  };
}

type Box = { x: number; y: number; width: number; height: number };
type Surface = HeadSurface;

async function box(part: Locator, named: string): Promise<Box> {
  await expect(part, named).toBeVisible();
  // Visibility is already established; this measures the box the assertion is about.
  const result = await part.boundingBox();
  if (result === null) throw new Error(`${named}: no box`);
  return result;
}

async function openInbox(page: Page, seed: Seed, width: number): Promise<Locator> {
  await page.setViewportSize({ width, height: 900 });
  await page.goto("/?assignee=everyone");
  await expect(page.locator(`[data-inbox-row="${seed.askId}"]`).first()).toBeVisible();
  await selectRow(page, seed.askId);
  const found = page.locator(`[data-ask-card="${seed.askId}"]`).filter({ visible: true }).first();
  await expect(found).toBeVisible();
  return found;
}

async function openDrawer(page: Page, seed: Seed, width: number): Promise<Locator> {
  await page.setViewportSize({ width, height: 900 });
  await page.goto(`/issues/${seed.issueKey}`);
  await peekTrigger(page).click();
  const row = await openDrawerRow(page, seed.askId);
  const found = row.locator(`[data-ask-card="${seed.askId}"]`).first();
  await expect(found).toBeVisible();
  return found;
}

async function openSurface(
  page: Page,
  seed: Seed,
  surface: Surface,
  width: number
): Promise<Locator> {
  if (surface === "inbox") return openInbox(page, seed, width);
  if (surface === "drawer") return openDrawer(page, seed, width);
  await page.setViewportSize({ width, height: 900 });
  const issue = `/issues/${seed.issueKey}`;
  const cardSelector = `[data-ask-card="${seed.askId}"]`;
  if (surface === "block") {
    if (seed.documentSlug === undefined) throw new Error("the seeded decision has no document");
    await page.goto(`${issue}/artifacts/${seed.documentSlug}`);
    const frame = page.locator(`[data-dispatch-ask-block="${BLOCK}"]`);
    const hosted = frame.locator(`:scope > [data-dispatch-ask-footer] > ${cardSelector}`);
    await expect(hosted, `${surface} at ${width}: one hosted decision`).toHaveCount(1);
    await expect(hosted, `${surface} at ${width}: hosted decision`).toBeVisible();
    return frame;
  }
  const paths: Record<typeof surface, string> = {
    conversation: "conversation",
    dashboard: "dashboard",
    decisions: "decisions?issue_page=new",
    margin: "spec",
    threads: `threads/${seed.askId}?issue_page=new`,
  };
  await page.goto(`${issue}/${paths[surface]}`);
  let current: Locator;
  if (surface === "margin") {
    const sheet = page.getByTestId("margin-sheet");
    await expect(sheet, `${surface} at ${width}: review margin`).toBeVisible();
    const compact = await page.evaluate(
      (query) => matchMedia(query).matches,
      COMPACT_VIEWPORT_QUERY
    );
    if (compact) {
      const opened = sheet.and(page.getByRole("dialog", { name: "Review panel" }));
      const toggle = sheet.getByRole("button", { name: /^Open review panel/ });
      const state = await settledState("the document's review sheet", [
        ["open", opened],
        ["shut", toggle],
      ]);
      if (state === "shut") await toggle.click();
      await expect(opened).toBeVisible();
      await expect(sheet).toHaveAttribute("data-expanded", "true");
    }
    current = sheet.locator(`[data-margin-item="${seed.askId}"]`).locator(cardSelector);
    await expect(current, `${surface} at ${width}: one margin card`).toHaveCount(1);
  } else if (surface === "dashboard") {
    current = page.locator(dashboardAskRow(seed.askId, seed.kind)).locator(cardSelector);
  } else if (surface === "decisions") {
    current = page.locator(`[data-row-ask-card="${seed.askId}"]`).locator(cardSelector);
  } else if (surface === "threads") {
    current = page.locator(`[data-thread-record="${seed.askId}"]`).locator(cardSelector);
  } else if (surface === "conversation") {
    current = page.locator(`[data-turn="ask:${seed.askId}"]`).locator(cardSelector);
  } else {
    current = page.locator(cardSelector).filter({ visible: true }).first();
  }
  await expect(current, `${surface} at ${width}: the card`).toBeVisible();
  return current;
}

function head(card_: Locator): Locator {
  return card_.locator("[data-ask-card-head]").first();
}

function issuePlace(page: Page, card_: Locator, width: number, surface: Surface): Locator {
  return surface === "inbox" && width < INBOX_SPLIT_WIDTH
    ? readingView(page).locator("[data-inbox-reading-title]").first()
    : head(card_).locator("[data-ask-head-issue]").first();
}

function isBefore(a: Box, b: Box): boolean {
  return a.y < b.y + b.height && b.y < a.y + a.height ? a.x < b.x : a.y < b.y;
}

/** Read all offsets from the same drawing so later viewport movement cancels out. */
async function readHeadSpace(card: Locator, host: string, issueInStrip = false) {
  await expect(card.locator("[data-ask-body]").first()).toBeVisible();
  await expect(card.locator("[data-ask-card-head] [data-inbox-snooze]")).toBeVisible();
  return card.evaluate(
    (frame, { host, issueInStrip }) => {
      const readingSurface = frame.closest(host);
      const body = frame.querySelector("[data-ask-body]");
      const head = frame.querySelector("[data-ask-card-head]");
      if (readingSurface === null || body === null || head === null) {
        throw new Error(`No card body, head or reading surface under ${host}`);
      }
      const box = (root: Element, selector: string) => {
        const rect = root.querySelector(selector)?.getBoundingClientRect();
        if (rect === undefined || rect.width === 0 || rect.height === 0) {
          throw new Error(`No drawn box for ${selector} under ${host}`);
        }
        return rect;
      };
      const priority = box(head, "[data-ask-head-priority]");
      const controls = [
        priority,
        box(head, "[data-ask-head-urgency]"),
        box(head, "[data-ask-head-status]"),
        box(head, "[data-inbox-snooze]"),
        box(head, "[data-ask-more]"),
      ];
      const issue = issueInStrip
        ? box(readingSurface, "[data-inbox-reading-title]")
        : head.querySelector("[data-ask-head-issue]")?.getBoundingClientRect();
      const beside =
        issue !== undefined && issue.top < priority.bottom && priority.top < issue.bottom;
      const issueLine = issueInStrip || issue === undefined || beside ? 0 : priority.top - issue.top;
      return {
        cardSpace: body.getBoundingClientRect().top - frame.getBoundingClientRect().top,
        controlsHeight:
          Math.max(...controls.map((control) => control.bottom)) -
          Math.min(...controls.map((control) => control.top)),
        issueLine,
        kindHeight: box(head, "[data-ask-kind]").height,
        surfaceSpace: body.getBoundingClientRect().top - readingSurface.getBoundingClientRect().top,
      };
    },
    { host, issueInStrip }
  );
}

async function priorityAndUrgency(page: Page, scene: LayoutScene, surfaces: readonly Surface[]) {
  for (const width of WIDTHS)
    for (const surface of surfaces) {
      const seed = surface === "block" ? scene.block : scene.question;
      const named = `row 3 ${surface} at ${width}px`;
      const current = await openSurface(page, seed, surface, width);
      const h = head(current);
      const frame = surface === "inbox" && width < INBOX_SPLIT_WIDTH ? readingView(page) : h;
      await expect(h.locator("[data-ask-head-priority]").first(), named).toContainText("P1");
      await expect(h.locator("[data-ask-head-urgency]").first(), named).toContainText("High");
      await expect(h.locator("[data-ask-head-status]").first(), named).toBeVisible();
      if (surface !== "threads") {
        await expect(issuePlace(page, current, width, surface), named).toBeVisible();
      }
      const { issue, priority, status, urgency } = await headOrderBoxes(frame);
      expect(
        Math.abs(priority.y + priority.height / 2 - urgency.y - urgency.height / 2),
        `${named}: same line`
      ).toBeLessThanOrEqual(2);
      const gap = urgency.x - priority.x - priority.width;
      expect(gap, `${named}: priority precedes urgency`).toBeGreaterThanOrEqual(0);
      expect(gap, `${named}: at most one 8px spacing step`).toBeLessThanOrEqual(8);
      expect(isBefore(urgency, status), `${named}: urgency before status`).toBe(true);
      if (surface === "threads") {
        await expect(
          h.locator("[data-ask-head-issue]"),
          `${named}: issue is in the page head`
        ).toHaveCount(0);
      } else {
        expect(issue !== null && isBefore(issue, priority), `${named}: issue before priority`).toBe(
          true
        );
      }
    }
}

async function contentEdges(current: Locator, questionSelector = "[data-ask-question]") {
  return current.evaluate((frame, selector) => {
    const body = frame.querySelector("[data-ask-body]");
    const question = frame.querySelector(selector);
    const inset = [...frame.children].find((child) => child.contains(body));
    if (!inset || !question) throw new Error("card has no padded question body");
    // The card draws the body's padding on a wrapper below the head, not on the article.
    const frameLeft = frame.getBoundingClientRect().left;
    const padding = [frame, inset].reduce(
      (left, node) => left + (Number.parseFloat(getComputedStyle(node).paddingLeft) || 0),
      0
    );
    const edge = frameLeft + frame.clientLeft + padding;
    const bullet = frame.querySelector("[data-ask-bullet]")?.getBoundingClientRect();
    const walker = document.createTreeWalker(question, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    const words: number[] = [];
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      if (!node.textContent?.trim()) continue;
      const parent = node.parentElement;
      if (!parent || getComputedStyle(parent).visibility !== "visible") continue;
      range.selectNodeContents(node);
      for (const rect of range.getClientRects())
        if (rect.width > 1 && rect.height > 1) words.push(rect.left);
    }
    if (!words.length) throw new Error("the question draws no words");
    return {
      edge,
      frame: frameLeft,
      question: Math.min(...words),
      bullet: bullet ? { left: bullet.left, right: bullet.right } : null,
    };
  }, questionSelector);
}

async function readKindOnce(
  page: Page,
  surface: Surface,
  seed: Seed,
  word: string,
  width: number,
  editorConnected = false
): Promise<void> {
  const named = `row 13 ${word} on ${surface} at ${width}px`;
  const current = await openSurface(page, seed, surface, width);
  const h = head(current);
  const kind = h.locator("[data-ask-kind]");
  await expect(kind, `${named}: one kind mark`).toHaveCount(1);
  await expect(kind, `${named}: kind mark visible`).toBeVisible();
  await expect(kind, `${named}: the ask's own kind`).toContainText(word);
  const line =
    surface === "block"
      ? current.locator(
          ":scope > [data-dispatch-ask-header] > header[data-ask-header] > [data-ask-block-byline] > [data-ask-byline]"
        )
      : current.locator("[data-ask-byline]").first();
  const firstRow = line;
  await expect(firstRow, `${named}: the first line`).toBeVisible();
  await expect(line.locator("time"), `${named}: time`).toBeVisible();
  const headText = await h.innerText();
  const lineText = await firstRow.innerText();
  // Both visible parts are already rendered; this tests whether their DOM scopes overlap.
  const overlaps = await firstRow.evaluate(
    (element) =>
      element.matches("[data-ask-card-head]") ||
      element.closest("[data-ask-card-head]") !== null ||
      element.querySelector("[data-ask-card-head]") !== null
  );
  const allText = overlaps ? headText : `${headText} ${lineText}`;
  const kindPattern =
    word === "Approval request"
      ? /\bApproval request(?:ed)?\b/gi
      : new RegExp(`\\b${word}\\b`, "gi");
  expect((allText.match(kindPattern) ?? []).length, `${named}: kind word occurs once`).toBe(1);
  if (!overlaps) {
    expect(lineText.toLowerCase(), `${named}: kind not repeated in the byline`).not.toContain(
      word.toLowerCase()
    );
  }
  await expect(line.locator("[data-ask-asker-name]").first(), `${named}: the asker`).toBeVisible();
  if (word === "Approval request") {
    expect(allText.toLowerCase(), `${named}: no extra question label`).not.toContain("question");
    if (surface === "inbox" && width === 390) {
      const strip = readingView(page).locator("[data-inbox-reading-bar]");
      await expect(strip.locator("[data-issue-unit]"), `${named}: issue in strip`).toHaveCount(1);
      await expect(h.locator("[data-issue-unit]"), `${named}: no repeated issue`).toHaveCount(0);
      await expect(
        strip.locator("[data-inbox-approval-state], [data-approval-state]"),
        `${named}: no approval chip in strip`
      ).toHaveCount(0);
    }
  }
  const mark = await box(kind, `${named}: kind`);
  const hbox = await box(h, `${named}: head`);
  const rightPadding = await h.evaluate(
    (element) => Number.parseFloat(getComputedStyle(element).paddingRight) || 0
  );
  expect(
    Math.abs(mark.x + mark.width - (hbox.x + hbox.width - rightPadding)),
    `${named}: top-right mark`
  ).toBeLessThanOrEqual(1);
  expect(mark.y, `${named}: mark starts inside the head`).toBeGreaterThanOrEqual(hbox.y - 1);
  expect(mark.y + mark.height, `${named}: mark is on the top line`).toBeLessThanOrEqual(
    hbox.y + 44 + 1
  );
  const editorQuestion = word === "Decision" && (surface === "inbox" || surface === "block");
  // HTTP recordings cover the card head, but do not carry the editor's document socket.
  // The live row below reads the same byline and the decision's real editor content together.
  if (editorQuestion && !editorConnected) return;
  const first = await box(line, `${named}: byline`);
  const blockContent =
    surface === "block"
      ? ":scope > [data-proof-block-content]"
      : `[data-dispatch-ask-block="${BLOCK}"] > [data-proof-block-content]`;
  const questionSelector = editorQuestion
    ? `${blockContent} > p:first-child`
    : "[data-ask-question]";
  const questionPart = editorQuestion
    ? current.locator(questionSelector)
    : current.locator(questionSelector).first();
  const question = await box(questionPart, `${named}: question`);
  if (editorQuestion) {
    await expect(questionPart, `${named}: the editor draws the decision's question`).toHaveText(
      "Which image should the mirror use?"
    );
  }
  expect(first.y + first.height, `${named}: byline above question`).toBeLessThanOrEqual(
    question.y + 1
  );
  // A live decision has no copy of its prompt beside the outer card's byline. Its text
  // starts at the editor block's own padded content edge.
  const left = editorQuestion
    ? (await box(current.locator(blockContent), `${named}: editor block content`)).x
    : first.x;
  expect(
    Math.abs(left - (await contentEdges(current, questionSelector)).question),
    `${named}: question starts at its content edge`
  ).toBeLessThanOrEqual(1);
}

export async function checkLiveDecision(page: Page, info: TestInfo): Promise<void> {
  info.setTimeout(240_000);
  const scene = await seedLayout();
  for (const width of WIDTHS) {
    await readKindOnce(page, "inbox", scene.block, "Decision", width, true);
  }
}

type LayoutArgs = { page: Page; scene: LayoutScene };

export function cardHeadLayoutChecks() {
  return {
    async shorterHead({ page, scene }: LayoutArgs, info: TestInfo) {
      info.setTimeout(240_000);
      for (const width of WIDTHS) {
        const named = `row 1 at ${width}px`;
        const inboxCard = await openInbox(page, scene.baseline, width);
        const phone = width < INBOX_SPLIT_WIDTH;
        await expect(issuePlace(page, inboxCard, width, "inbox"), `${named}: issue`).toBeVisible();
        const inbox = await readHeadSpace(
          inboxCard,
          phone ? '[data-testid="inbox-reading-view"]' : '[data-testid="inbox-pane"]',
          phone
        );
        if (width === 390)
          expect(inbox.surfaceSpace, `${named}: strip and head`).toBeLessThanOrEqual(PHONE_BOUND);
        else
          expect(inbox.surfaceSpace, `${named}: main surface-to-body distance`).toBeLessThan(
            MAIN_HEAD[width]
          );
        expect(inbox.surfaceSpace, `${named}: at least one control height`).toBeGreaterThanOrEqual(
          width < 768 ? 36 : 28
        );
        const threadCard = await openSurface(page, scene.baseline, "threads", width);
        const threads = await readHeadSpace(
          threadCard,
          `[data-thread-record="${scene.baseline.askId}"]`
        );
        info.annotations.push({
          type: `row 1 measurements at ${width}px`,
          description: JSON.stringify({ inbox, threads }),
        });
        if (width !== 390) {
          expect(threads.surfaceSpace, `${named}: Threads below Inbox base`).toBeLessThan(
            MAIN_HEAD[width]
          );
        }
        expect(
          Math.abs(threads.controlsHeight - inbox.controlsHeight),
          `${named}: matching controls line`
        ).toBeLessThanOrEqual(1);
        expect(
          Math.abs(threads.kindHeight - inbox.kindHeight),
          `${named}: matching kind height`
        ).toBeLessThanOrEqual(1);
        expect(
          Math.abs(threads.cardSpace - (inbox.cardSpace - inbox.issueLine)),
          `${named}: Threads head equals Inbox head less issue line (${JSON.stringify({ inbox, threads })})`
        ).toBeLessThanOrEqual(1);
        await expect(
          head(threadCard).locator("[data-ask-head-issue]"),
          `${named}: Threads does not repeat the issue`
        ).toHaveCount(0);
      }
    },
    async priorityBesideUrgency({ page, scene }: LayoutArgs, info: TestInfo) {
      info.setTimeout(240_000);
      await priorityAndUrgency(page, scene, STUB_HEAD_SURFACES);
    },
    async allOpenQuestionsUseCard({ page, scene }: LayoutArgs, info: TestInfo) {
      info.setTimeout(240_000);
      for (const width of [1440, 390])
        for (const [way, seed] of [
          ["dispatch ask route", scene.question],
          ["document block", scene.block],
          ["preview load", scene.loaded],
        ] as const) {
          const named = `row 11 ${way} at ${width}px`;
          const current = await openInbox(page, seed, width);
          const h = head(current);
          await expect(h, `${named}: new card head`).toBeVisible();
          const issue = issuePlace(page, current, width, "inbox");
          await expect(issue, `${named}: issue`).toContainText(seed.issueKey);
          if (width === 390) {
            await expect(
              readingView(page).locator("[data-inbox-reading-title]"),
              `${named}: one issue in strip`
            ).toHaveCount(1);
            await expect(
              h.locator("[data-ask-head-issue]"),
              `${named}: no repeated issue in card`
            ).toHaveCount(0);
          } else {
            await expect(
              h.locator("[data-ask-head-issue]"),
              `${named}: one issue in card`
            ).toHaveCount(1);
          }
          await expect(h.locator("[data-ask-kind]"), `${named}: one kind`).toHaveCount(1);
          await expect(h.locator("[data-ask-head-urgency]"), `${named}: one urgency`).toHaveCount(
            1
          );
          await expect(h.locator("[data-ask-head-priority]"), `${named}: one priority`).toHaveCount(
            1
          );
          await expect(h.locator("[data-ask-head-status]"), `${named}: one status`).toHaveCount(1);
          await expect(issue).toBeVisible();
          await expect(
            current.locator("[data-ask-body]"),
            `${named}: one body inside new card`
          ).toHaveCount(1);
          for (const part of ["priority", "urgency", "status", "kind"]) {
            const selector = part === "kind" ? "[data-ask-kind]" : `[data-ask-head-${part}]`;
            await expect(h.locator(selector), `${named}: ${part} is visible`).toBeVisible();
          }
          // The decision editor can place its section while the card opens. Measure all the
          // visible controls against the same head origin without yielding between boxes.
          const { issueBox, priorityBox, urgencyBox, statusBox, kindBox, headBox, padding } =
            await h.evaluate(
              (element, { id, inStrip }) => {
                if (element.closest("[data-ask-card]")?.getAttribute("data-ask-card") !== id) {
                  throw new Error("the visible head is not the opened ask's own head");
                }
                const origin = element.getBoundingClientRect();
                const read = (root: Element | null, selector: string) => {
                  const parts = root?.querySelectorAll(selector);
                  const part = parts?.item(0);
                  if (parts?.length !== 1 || part == null) {
                    throw new Error(`expected one ${selector}`);
                  }
                  const { x, y, width, height } = part.getBoundingClientRect();
                  if (width === 0 || height === 0) throw new Error(`${selector} has no box`);
                  return { x: x - origin.x, y: y - origin.y, width, height };
                };
                return {
                  issueBox: inStrip
                    ? read(
                        element.closest("[data-inbox-reading-row]"),
                        "[data-inbox-reading-title]"
                      )
                    : read(element, "[data-ask-head-issue]"),
                  priorityBox: read(element, "[data-ask-head-priority]"),
                  urgencyBox: read(element, "[data-ask-head-urgency]"),
                  statusBox: read(element, "[data-ask-head-status]"),
                  kindBox: read(element, "[data-ask-kind]"),
                  headBox: { x: 0, width: origin.width },
                  padding: Number.parseFloat(getComputedStyle(element).paddingRight) || 0,
                };
              },
              { id: seed.askId, inStrip: width === 390 }
            );
          expect(
            Math.abs(kindBox.x + kindBox.width - headBox.x - headBox.width + padding),
            `${named}: kind at right edge`
          ).toBeLessThanOrEqual(1);
          expect(
            isBefore(issueBox, priorityBox),
            `${named}: issue before priority (${JSON.stringify({ issueBox, priorityBox })})`
          ).toBe(true);
          expect(
            isBefore(priorityBox, urgencyBox),
            `${named}: priority before urgency (${JSON.stringify({ priorityBox, urgencyBox })})`
          ).toBe(true);
          expect(
            isBefore(urgencyBox, statusBox),
            `${named}: urgency before status (${JSON.stringify({ urgencyBox, statusBox })})`
          ).toBe(true);
          const loose = await page
            .locator("[data-ask-body]")
            .filter({ visible: true })
            .evaluateAll(
              (bodies) =>
                bodies.filter(
                  (body) => !body.closest("[data-ask-card]")?.querySelector("[data-ask-card-head]")
                ).length
            );
          expect(loose, `${named}: no visible body on the old card path`).toBe(0);
        }
    },
    async kindOnce({ page, scene }: LayoutArgs, info: TestInfo) {
      info.setTimeout(240_000);
      const kinds = [
        [scene.question, "Question"],
        [scene.approval, "Approval request"],
        [scene.block, "Decision"],
      ] as const;
      for (const width of WIDTHS)
        for (const surface of STUB_HEAD_SURFACES)
          for (const [seed, word] of kinds) {
            if (surface === "decisions" && seed.kind === "approval") {
              // The reasoning tree excludes document approvals, not their cards in the other hosts.
              await page.goto(`/issues/${seed.issueKey}/decisions?issue_page=new`);
              const view = page.getByRole("region", { name: "Decisions", exact: true });
              await expect(
                view.getByText(EMPTY_STATE_LINES.decisions, { exact: true })
              ).toBeVisible();
              await expect(view.locator(`[data-row-ask-card="${seed.askId}"]`)).toHaveCount(0);
            } else {
              await readKindOnce(page, surface, seed, word, width);
            }
          }
    },
    async startsAtContentEdge({ page, scene }: LayoutArgs, info: TestInfo) {
      info.setTimeout(240_000);
      for (const width of [390, INBOX_SPLIT_WIDTH, 1146, 1280, 1440, 2560]) {
        for (const surface of ["inbox", "conversation"] as const)
          for (const seed of [scene.question, scene.approval]) {
            const named = `row 14 ${surface}, ${seed.askId} at ${width}px`;
            const current = await openSurface(page, seed, surface, width);
            await expect(current.locator("[data-ask-question]").first(), named).toBeVisible();
            // The question is visible; read the drawn edges to check its position.
            const result = await contentEdges(current);
            expect(
              Math.abs(result.question - result.edge),
              `${named}: question starts at content edge`
            ).toBeLessThanOrEqual(1);
            if (result.bullet !== null) {
              expect(result.bullet.left, `${named}: bullet inside frame`).toBeGreaterThanOrEqual(
                result.frame - 1
              );
              expect(result.bullet.right, `${named}: bullet in padding`).toBeLessThanOrEqual(
                result.edge + 1
              );
            }
          }
      }
    },
    async phoneControlsInHead({ page, scene }: LayoutArgs, info: TestInfo) {
      info.setTimeout(240_000);
      for (const width of [390, INBOX_SPLIT_WIDTH - 2])
        for (const surface of ["inbox", "drawer"] as const) {
          const named = `row 15 ${surface} at ${width}px`;
          const current = await openSurface(page, scene.question, surface, width);
          const h = head(current);
          const headBox = await box(h, `${named}: head`);
          const first = await box(current.locator("[data-ask-byline]").first(), `${named}: byline`);
          const question = await box(
            current.locator("[data-ask-question]").first(),
            `${named}: question`
          );
          for (const selector of ["[data-ask-head-priority]", "[data-inbox-snooze]"]) {
            const control = await box(
              current.locator(selector).filter({ visible: true }).first(),
              `${named}: ${selector}`
            );
            expect(
              control.y,
              `${named}: ${selector} starts inside the head`
            ).toBeGreaterThanOrEqual(headBox.y - 1);
            expect(
              control.y + control.height,
              `${named}: ${selector} ends inside the head`
            ).toBeLessThanOrEqual(headBox.y + headBox.height + 1);
            expect(
              control.y + control.height,
              `${named}: ${selector} before byline`
            ).toBeLessThanOrEqual(first.y + 1);
            expect(
              control.y + control.height,
              `${named}: ${selector} before question`
            ).toBeLessThanOrEqual(question.y + 1);
          }
          if (surface === "inbox" && width === 390) {
            expect(headBox.height, `${named}: one 36px card-head line`).toBeLessThanOrEqual(37);
            expect(
              headBox.height,
              `${named}: head is not smaller than one phone control`
            ).toBeGreaterThanOrEqual(35);
            const lineParts = [
              "[data-ask-head-priority]",
              "[data-ask-head-urgency]",
              "[data-ask-head-status]",
              "[data-inbox-snooze]",
              "[data-ask-more]",
              "[data-ask-kind]",
            ];
            for (const selector of lineParts) {
              const part = await box(h.locator(selector).first(), `${named}: ${selector}`);
              expect(
                part.y,
                `${named}: ${selector} starts on the only head line`
              ).toBeGreaterThanOrEqual(headBox.y - 1);
              expect(
                part.y + part.height,
                `${named}: ${selector} ends on the only head line`
              ).toBeLessThanOrEqual(headBox.y + headBox.height + 1);
            }
            const issue = issuePlace(page, current, width, surface);
            await expect(issue).toContainText(scene.question.issueKey);
            const issueWords = await issue.evaluate((element) => {
              const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
              const range = document.createRange();
              const tops: number[] = [];
              for (let node = walker.nextNode(); node; node = walker.nextNode()) {
                if (!node.textContent?.trim()) continue;
                range.selectNodeContents(node);
                for (const rect of range.getClientRects())
                  if (rect.width > 1 && rect.height > 1) tops.push(rect.top);
              }
              if (!tops.length) throw new Error("the reading strip draws no issue words");
              return Math.min(...tops);
            });
            expect(
              issueWords,
              `${named}: first issue words within 56px of window top`
            ).toBeLessThanOrEqual(56);
            const firstHeadWords = await h.evaluate((element) => {
              const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
              const range = document.createRange();
              const tops: number[] = [];
              for (let node = walker.nextNode(); node; node = walker.nextNode()) {
                if (!node.textContent?.trim()) continue;
                const own = node.parentElement?.getBoundingClientRect();
                if (!own || own.width <= 1 || own.height <= 1) continue;
                range.selectNodeContents(node);
                for (const rect of range.getClientRects())
                  if (rect.width > 1 && rect.height > 1) tops.push(rect.top);
              }
              if (!tops.length) throw new Error("the card head draws no words");
              return Math.min(...tops);
            });
            expect(
              firstHeadWords,
              `${named}: first card-head words within 56px of window top`
            ).toBeLessThanOrEqual(56);
            const body = await box(current.locator("[data-ask-body]").first(), `${named}: body`);
            expect(
              body.y - (headBox.y + headBox.height),
              `${named}: body within 12px of head`
            ).toBeLessThanOrEqual(12);
            expect(body.y, `${named}: body within 92px of window top`).toBeLessThanOrEqual(
              PHONE_BOUND
            );
          }
        }
    },
    async titleOnOneLine({ page, scene }: LayoutArgs, info: TestInfo) {
      info.setTimeout(240_000);
      expect(LONG_TITLE).toHaveLength(160);
      for (const width of [390, INBOX_SPLIT_WIDTH, 1146, 1280, 1440, 2560]) {
        for (const surface of ["inbox", "drawer"] as const)
          for (const seed of scene.titled) {
            const named = `row 16 ${surface}, ${seed.title === SHORT_TITLE ? "short" : "160-character"} title at ${width}px`;
            const current = await openSurface(page, seed, surface, width);
            const unit = issuePlace(page, current, width, surface);
            await expect(unit, `${named}: issue`).toBeVisible();
            // Measure the visible issue unit to decide whether the full title fits.
            const result = await unit.evaluate((element, wholeTitle) => {
              const link = element.matches("a") ? element : element.querySelector("a");
              if (link === null) throw new Error("the issue has no link");
              const walker = document.createTreeWalker(link, NodeFilter.SHOW_TEXT);
              const nodes: Text[] = [];
              for (let node = walker.nextNode(); node; node = walker.nextNode()) {
                if (!node.textContent?.trim() || node.parentElement === null) continue;
                let visible = true;
                for (
                  let parent: Element | null = node.parentElement;
                  parent !== null && link.contains(parent);
                  parent = parent.parentElement
                ) {
                  const bounds = parent.getBoundingClientRect();
                  const style = getComputedStyle(parent);
                  if (
                    style.display === "none" ||
                    style.visibility !== "visible" ||
                    (bounds.width <= 1 && bounds.height <= 1 && style.overflow !== "visible")
                  ) {
                    visible = false;
                    break;
                  }
                }
                if (visible) nodes.push(node as Text);
              }
              const keyNode = nodes[0];
              const titleNode = nodes[1];
              if (keyNode === undefined || titleNode === undefined) {
                throw new Error("the issue link does not draw separate key and title text");
              }
              const key = keyNode.parentElement;
              const titleStart = titleNode.parentElement;
              if (key === null || titleStart === null) {
                throw new Error("the issue key or title has no element");
              }
              let title = titleStart;
              while (
                title.parentElement !== null &&
                title.parentElement !== link &&
                !title.parentElement.contains(keyNode)
              ) {
                title = title.parentElement;
              }
              const range = document.createRange();
              const rectsOf = (node: Text) => {
                range.selectNodeContents(node);
                return [...range.getClientRects()].filter(
                  (rect) => rect.width > 1 && rect.height > 1
                );
              };
              const clipped = (node: Text) => {
                const rects = rectsOf(node);
                for (
                  let parent = node.parentElement;
                  parent !== null && element.contains(parent);
                  parent = parent.parentElement
                ) {
                  const style = getComputedStyle(parent);
                  const bounds = parent.getBoundingClientRect();
                  if (
                    rects.some(
                      (rect) =>
                        (style.overflowX !== "visible" &&
                          (rect.left < bounds.left - 1 || rect.right > bounds.right + 1)) ||
                        (style.overflowY !== "visible" &&
                          (rect.top < bounds.top - 1 || rect.bottom > bounds.bottom + 1))
                    )
                  )
                    return true;
                }
                return false;
              };
              const titleNodes = nodes.slice(1).filter((node) => title.contains(node));
              const titleRects = titleNodes.flatMap(rectsOf);
              const bounds = title.getBoundingClientRect();
              const style = getComputedStyle(titleStart);
              const container =
                element.closest("[data-ask-card-head], [data-inbox-reading-bar]") ?? element;
              const canvas = document.createElement("canvas").getContext("2d");
              if (canvas === null) throw new Error("the browser could not measure the title");
              canvas.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
              const spacing = Number.parseFloat(style.letterSpacing) || 0;
              const naturalWidth =
                canvas.measureText(wholeTitle).width + Math.max(0, wholeTitle.length - 1) * spacing;
              return {
                title: titleNodes
                  .map((node) => node.textContent ?? "")
                  .join("")
                  .trim(),
                tooltip: link.getAttribute("title") ?? title.getAttribute("title") ?? "",
                height: bounds.height,
                line:
                  Number.parseFloat(style.lineHeight) || Number.parseFloat(style.fontSize) * 1.5,
                lines: new Set(titleRects.map((rect) => Math.round(rect.top))).size,
                width: bounds.width,
                naturalWidth,
                available: container.getBoundingClientRect().width,
                overflow: titleNodes.some(clipped),
                key: (keyNode.textContent ?? "").trim(),
                keyCut: clipped(keyNode) || key.scrollWidth > key.clientWidth + 1,
              };
            }, seed.title);
            expect(result.key, `${named}: whole issue key`).toBe(seed.issueKey);
            expect(result.keyCut, `${named}: key not clipped`).toBe(false);
            expect(result.tooltip, `${named}: whole key in tooltip`).toContain(seed.issueKey);
            expect(result.tooltip, `${named}: whole title in tooltip`).toContain(seed.title);
            expect(result.height, `${named}: one line`).toBeLessThanOrEqual(result.line + 1);
            expect(result.lines, `${named}: title text occupies one line`).toBe(1);
            expect(
              result.width,
              `${named}: title is at least half the head`
            ).toBeGreaterThanOrEqual(result.available / 2 - 1);
            expect(result.overflow, `${named}: drawn title is not clipped a second time`).toBe(
              false
            );
            if (result.naturalWidth <= result.width + 1) {
              expect(result.title, `${named}: a title that fits is whole`).toBe(seed.title);
            } else {
              expect(result.title, `${named}: a title that does not fit is cut`).not.toBe(
                seed.title
              );
            }
            if (result.title !== seed.title) {
              expect(result.title, `${named}: a cut title ends in ellipsis`).toMatch(/…$/);
              const prefix = result.title.slice(0, -1).trimEnd();
              expect(prefix.length, `${named}: at least one whole word`).toBeGreaterThan(0);
              expect(seed.title.startsWith(prefix), `${named}: title is a prefix`).toBe(true);
              expect(seed.title[prefix.length], `${named}: cut at a word boundary`).toBe(" ");
            }
            if (!(surface === "inbox" && width < INBOX_SPLIT_WIDTH)) {
              const h = await box(head(current), `${named}: head`);
              if (h.width < 28 * 16) {
                const issue = await box(unit, `${named}: issue`);
                const priority = await box(
                  head(current).locator("[data-ask-head-priority]"),
                  `${named}: priority`
                );
                expect(
                  issue.y + issue.height,
                  `${named}: issue has its own first line`
                ).toBeLessThanOrEqual(priority.y + 1);
              }
            }
          }
      }
    },
    async documentPriority(page: Page, info: TestInfo) {
      info.setTimeout(240_000);
      const scene = await seedLayout();
      await priorityAndUrgency(page, scene, ["margin", "block"]);
    },
    async documentKinds(page: Page, info: TestInfo) {
      info.setTimeout(240_000);
      const scene = await seedLayout();
      for (const width of WIDTHS) {
        await readKindOnce(page, "margin", scene.question, "Question", width);
        await readKindOnce(page, "block", scene.block, "Decision", width, true);
      }
    },
  };
}
