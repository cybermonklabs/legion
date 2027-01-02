/** @stack real
 *  the rows write the head's issue, its parent, its pull request, what waits on the reader and its
 *  subscribed agents through the server, and read the head of the new issue page at the widths
 *  where its layout changes */

import { assigneeControlName } from "../web/src/features/issue/AssigneeControl";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  STATE_LINES,
} from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import { issueStatuses, statusLabel } from "../web/src/lib/issue-status";
import { getUnsubscribeCalls, setInterests, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getIssue,
  getMyState,
  listMyReplies,
  patchIssue,
  requestApproval,
} from "./api";
import { countOf, waitingOf } from "./dashboard-support";
import { listTrigger } from "./filters";
import { nextFrames } from "./frames";
import { closeDetails, gotoIssue, issuePage, openDetails, phase } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import {
  actionsControl,
  actionsMenu,
  asAgent,
  editTitleButton,
  expectHeaderDrawn,
  HEADER_PROJECT,
  type HeaderSeed,
  IPHONE_13,
  identityBand,
  issueHeader,
  lineOrder,
  MEASURED_TITLE,
  priorityTrigger,
  propertiesLine,
  seedHeader,
  TWENTY_LABELS,
  viewportAt,
  waitingCount,
} from "./issue-page-p";
import { settledPlace } from "./issue-views";
import { expectPageLanded } from "./one-issue-page-landed";
import { readPresses } from "./press-areas";
import { PULL_REQUEST_REPOSITORY, writePullRequestHead } from "./pull-request-heads";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const WIDTHS = [1440, 1280, 1279, 1024, 761, 760, 390] as const;

const PARENT_TITLE =
  "The parent of the header's issue, whose title is long enough that the path above the head has to cut it";

const PULL_REQUEST_URL = `https://github.com/${PULL_REQUEST_REPOSITORY}/pull/101`;

const LONGEST_TITLE = "A title that runs to the longest length the server takes. "
  .repeat(18)
  .slice(0, 999)
  .concat(".");

const FOLLOWING_WORDS = "Agents following";

const UNSUBSCRIBE_REQUESTED = "Unsubscribe requested";

const LEAVING = { session_id: "e2e-head-leaving", title: "Leaving (e2e)" };

const STAYING = { session_id: "e2e-head-staying", title: "Staying (e2e)" };

const TITLE_EDITOR = "Issue title";

function phoneHead(width: number): boolean {
  return width <= 760;
}

function drawerNavigation(width: number): boolean {
  return width < 768;
}

async function seedHead(): Promise<HeaderSeed> {
  const seeded = await seedHeader();
  await patchIssue(seeded.parentKey, { title: PARENT_TITLE });
  await patchIssue(seeded.key, {
    labels: ["dispatch", "layout", "redesign"],
    title: MEASURED_TITLE,
  });
  await writePullRequestHead({
    event: "2026-11-10T10:00:00Z",
    issue: seeded.key,
    number: 101,
    state: "open",
    url: PULL_REQUEST_URL,
  });
  return seeded;
}

async function seedLongHead(): Promise<HeaderSeed> {
  const seeded = await seedHead();
  for (let turn = 1; turn <= 24; turn += 1) {
    await createComment(seeded.key, {
      body: `Turn ${turn} of the conversation under the head.\n\n${"A line that makes the turn tall enough for the page to scroll well past the head.\n\n".repeat(12)}`,
    });
  }
  return seeded;
}

function escaped(words: string): string {
  return words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function identityRow(page: Page): Locator {
  return issueHeader(page).getByTestId("issue-identity");
}

function headPath(page: Page): Locator {
  return issueHeader(page).getByTestId("issue-path");
}

function parentLink(page: Page, parentKey: string): Locator {
  return headPath(page).getByRole("link", { name: new RegExp(`^${parentKey}\\b`) });
}

function copyKeyControl(page: Page, key: string): Locator {
  return headPath(page).getByRole("button", { name: new RegExp(`^Copy issue key ${key}\\b`) });
}

function pinControl(page: Page): Locator {
  return identityRow(page).locator('[data-issue-action="pin"]');
}

function closeControl(page: Page): Locator {
  return identityRow(page).locator('[data-issue-action="close"]');
}

function reopenControl(page: Page): Locator {
  return issueHeader(page).locator('[data-issue-action="reopen"]');
}

function headDetails(page: Page): Locator {
  return identityRow(page).getByTestId("issue-details-control");
}

function statusControl(page: Page): Locator {
  return issueHeader(page).locator('[role="combobox"][data-list-part="status"]');
}

function stateRow(page: Page): Locator {
  return issueHeader(page).getByTestId("issue-head-state");
}

function heading(page: Page): Locator {
  return issueHeader(page).getByRole("heading", { level: 1 });
}

function pullRequestLink(page: Page): Locator {
  return issueHeader(page).getByTestId("issue-pull-request");
}

function navigationControl(page: Page): Locator {
  return identityRow(page).getByRole("button", { exact: true, name: "Open navigation" });
}

function titleEditor(page: Page): Locator {
  return issueHeader(page).getByRole("textbox", { name: TITLE_EDITOR });
}

function followingBox(page: Page): Locator {
  return issueHeader(page).getByTestId("issue-following");
}

function subscribedList(page: Page): Locator {
  return followingBox(page).getByRole("region", { exact: true, name: "Subscribed agents" });
}

async function openHead(page: Page, path: string, width: number): Promise<void> {
  await page.setViewportSize(viewportAt(width));
  await gotoIssue(page, path);
  await expectHeaderDrawn(page);
  await expect(page.locator("[data-turn]").first(), `${path} draws no turn`).toBeVisible();
  await settledPlace(page);
  await page.evaluate(() => window.scrollTo(0, 0));
}

async function settleHead(page: Page, seeded: HeaderSeed): Promise<void> {
  await expect(
    parentLink(page, seeded.parentKey),
    "the path never read its parent's title"
  ).toHaveAccessibleName(new RegExp(escaped(PARENT_TITLE)));
  await expect(waitingCount(page), "the head never counted what waits").toBeVisible();
  await expect(pullRequestLink(page), "the head draws no pull request").toBeVisible();
}

async function openSettled(page: Page, seeded: HeaderSeed, width: number): Promise<void> {
  await openHead(page, `/issues/${seeded.key}/conversation`, width);
  await settleHead(page, seeded);
  await expectPageLanded(page);
}

interface Box {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

async function boxOf(part: Locator, what: string): Promise<Box> {
  const read = await part.boundingBox();
  if (read === null) throw new Error(`${what} is not drawn`);
  return {
    bottom: read.y + read.height,
    height: read.height,
    left: read.x,
    right: read.x + read.width,
    top: read.y,
  };
}

interface TitleDrawing {
  readonly clamp: string;
  readonly clientHeight: number;
  readonly clientWidth: number;
  readonly outside: number;
  readonly scrollHeight: number;
  readonly scrollWidth: number;
  readonly words: string;
}

function titleDrawing(title: Locator): Promise<TitleDrawing> {
  return title.evaluate((node) => {
    const element = node as HTMLElement;
    const box = element.getBoundingClientRect();
    const range = document.createRange();
    range.selectNodeContents(element);
    const outside = [...range.getClientRects()].filter(
      (rect) =>
        rect.width > 0 &&
        (rect.left < box.left - 1 ||
          rect.right > box.right + 1 ||
          rect.top < box.top - 1 ||
          rect.bottom > box.bottom + 1)
    ).length;
    return {
      clamp: getComputedStyle(element).webkitLineClamp,
      clientHeight: element.clientHeight,
      clientWidth: element.clientWidth,
      outside,
      scrollHeight: element.scrollHeight,
      scrollWidth: element.scrollWidth,
      words: (element.textContent ?? "").replaceAll("\u200b", ""),
    };
  });
}

function titleCut(drawing: TitleDrawing): string[] {
  return [
    ...(drawing.clamp === "none" || drawing.clamp === "" ? [] : [`a clamp of ${drawing.clamp}`]),
    ...(drawing.scrollHeight > drawing.clientHeight + 1
      ? [`${drawing.scrollHeight} px of words in a box ${drawing.clientHeight} px high`]
      : []),
    ...(drawing.scrollWidth > drawing.clientWidth + 1
      ? [`${drawing.scrollWidth} px of words in a box ${drawing.clientWidth} px wide`]
      : []),
    ...(drawing.outside > 0 ? [`${drawing.outside} runs of words drawn outside the box`] : []),
  ];
}

async function expectTitleWhole(page: Page, words: string, where: string): Promise<void> {
  await expect(heading(page)).toHaveText(words);
  const drawing = await titleDrawing(heading(page));
  expect(drawing.words, `the title's words ${where}`).toBe(words);
  expect(titleCut(drawing), `the title is cut ${where}`).toEqual([]);
}

function pathLines(page: Page): Promise<number> {
  return headPath(page).evaluate((path) => {
    const rows: { bottom: number; top: number }[] = [];
    for (const part of path.querySelectorAll("*")) {
      const box = part.getBoundingClientRect();
      if (box.width <= 1 || box.height <= 1 || part.children.length > 0) continue;
      const middle = (box.top + box.bottom) / 2;
      if (!rows.some((row) => middle >= row.top && middle <= row.bottom)) {
        rows.push({ bottom: box.bottom, top: box.top });
      }
    }
    return rows.length;
  });
}

function firstLineHeight(width: number): number | null {
  if (width >= 1024) return 36;
  if (width > 760) return 44;
  return null;
}

async function expectFirstLineInPlace(
  page: Page,
  seeded: HeaderSeed,
  width: number
): Promise<void> {
  const at = `at ${width} px`;
  const phone = phoneHead(width);
  const parts: [string, Locator][] = [];
  if (drawerNavigation(width)) parts.push(["Open navigation", navigationControl(page)]);
  else {
    await expect(navigationControl(page), `the first line draws Open navigation ${at}`).toHaveCount(
      0
    );
  }
  parts.push(["the path", headPath(page)], ["Pin", pinControl(page)]);
  parts.push(["Close issue", closeControl(page)]);
  parts.push(["Details", headDetails(page)]);
  parts.push(["Issue actions", actionsControl(page)]);
  const row = await boxOf(identityRow(page), `the first line ${at}`);
  const window = page.viewportSize()?.width ?? width;
  let right = Number.NEGATIVE_INFINITY;
  for (const [name, part] of parts) {
    await expect(part, `${name} is not drawn in the first line ${at}`).toBeVisible();
    const box = await boxOf(part, `${name} ${at}`);
    expect(box.left, `${name} does not follow the part before it ${at}`).toBeGreaterThanOrEqual(
      right - 0.5
    );
    const middle = box.top + box.height / 2;
    expect(
      middle >= row.top - 0.5 && middle <= row.bottom + 0.5,
      `${name} stands off the first line ${at}`
    ).toBe(true);
    expect(box.right, `${name} runs out of the window ${at}`).toBeLessThanOrEqual(window + 0.5);
    right = box.right;
  }
  expect(await pathLines(page), `the path takes more than one line ${at}`).toBe(1);
  const height = firstLineHeight(width);
  if (height !== null) {
    const block = await boxOf(identityBand(page), `the first line's block ${at}`);
    expect(
      Math.abs(block.height - height),
      `the first line's block is ${block.height} px high ${at}`
    ).toBeLessThanOrEqual(1);
  }
  const project = headPath(page).getByText(HEADER_PROJECT, { exact: true });
  const parentTitle = headPath(page).locator("[data-path-title]");
  await expect(parentLink(page, seeded.parentKey), `the path draws no parent ${at}`).toBeVisible();
  await expect(
    headPath(page).getByText(seeded.key, { exact: true }),
    `the path draws no key ${at}`
  ).toBeVisible();
  const copyKey = copyKeyControl(page, seeded.key);
  if (phone) {
    await expect(copyKey, `the path draws a Copy ${at}`).toBeHidden();
    await expect(project, `the path draws the project ${at}`).toBeHidden();
    await expect(parentTitle, `the path draws the parent's title ${at}`).toBeHidden();
    await expect(pinControl(page), `Pin is no icon ${at}`).toHaveText("");
    await expect(closeControl(page), `Close issue is no icon ${at}`).toHaveText("");
  } else {
    await expect(copyKey, `the path draws no Copy ${at}`).toBeVisible();
    await expect(project, `the path draws no project ${at}`).toBeVisible();
    await expect(parentTitle, `the path draws no parent's title ${at}`).toBeVisible();
    await expect(pinControl(page), `Pin has no words ${at}`).toHaveText(CONTROL_LABELS.pin);
    await expect(closeControl(page), `Close issue has no words ${at}`).toHaveText(
      CONTROL_LABELS.close_issue
    );
    for (const [name, part] of [
      ["Pin", pinControl(page)],
      ["Close issue", closeControl(page)],
      ["Details", headDetails(page)],
    ] as const) {
      expect(
        await part.evaluate((control) => getComputedStyle(control).fontSize),
        `${name}'s words are not 14 px ${at}`
      ).toBe("14px");
    }
    await expectOpenGrounds(page, at);
  }
  await expect(pinControl(page)).toHaveAccessibleName(CONTROL_LABELS.pin_issue);
  await expect(closeControl(page)).toHaveAccessibleName(CONTROL_LABELS.close_issue);
  expect(
    await identityBand(page).evaluate((band) => getComputedStyle(band).position),
    `the first line sticks or scrolls at the wrong widths, ${at}`
  ).toBe(phone ? "static" : "sticky");
}

const LINE_PARTS = [
  { name: "status", selector: '[data-list-part="status"]' },
  { name: "priority", selector: '[data-list-part="priority"]' },
  { name: "pull request", selector: '[data-testid="issue-pull-request"]' },
  { name: "count", selector: '[data-testid="issue-whose-turn"]' },
];

const NO_GROUND = "rgba(0, 0, 0, 0)";

function groundOf(control: Locator): Promise<string> {
  return control.evaluate((element) => getComputedStyle(element).backgroundColor);
}

async function expectOpenGrounds(page: Page, at: string): Promise<void> {
  await page.mouse.move(0, 0);
  await openDetails(page);
  await expect(headDetails(page), `Details does not read open ${at}`).toHaveAttribute(
    "aria-expanded",
    "true"
  );
  await expect
    .poll(() => groundOf(headDetails(page)), {
      message: `Details draws no ground while Details is open ${at}`,
    })
    .not.toBe(NO_GROUND);
  await closeDetails(page);
  await actionsControl(page).focus();
  await page.keyboard.press("Enter");
  await expect(actionsControl(page), `"⋯" does not read open ${at}`).toHaveAttribute(
    "aria-expanded",
    "true"
  );
  await expect
    .poll(() => groundOf(actionsControl(page)), {
      message: `"⋯" draws no ground while its menu is open ${at}`,
    })
    .not.toBe(NO_GROUND);
  await page.keyboard.press("Escape");
  await expect(actionsControl(page), `"⋯" stays open after Escape ${at}`).toHaveAttribute(
    "aria-expanded",
    "false"
  );
}

async function expectUnderTheLine(page: Page, width: number): Promise<void> {
  const at = `at ${width} px`;
  const line = await boxOf(identityBand(page), `the first line ${at}`);
  const title = await boxOf(heading(page), `the title ${at}`);
  const properties = await boxOf(propertiesLine(page), `the properties row ${at}`);
  if (phoneHead(width)) {
    await expect(stateRow(page), `no state row above the title ${at}`).toBeVisible();
    for (const [name, part] of [
      ["the status", stateRow(page).locator('[role="combobox"][data-list-part="status"]')],
      ["the priority", stateRow(page).locator('[data-list-part="priority"]').first()],
      ["the count", stateRow(page).getByTestId("issue-whose-turn")],
    ] as const) {
      await expect(part, `${name} is not in the state row ${at}`).toBeVisible();
    }
    const state = await boxOf(stateRow(page), `the state row ${at}`);
    expect(state.top, `the state row is not under the first line ${at}`).toBeGreaterThanOrEqual(
      line.bottom - 0.5
    );
    expect(state.bottom, `the state row is not above the title ${at}`).toBeLessThanOrEqual(
      title.top + 1
    );
    expect(
      await lineOrder(page, LINE_PARTS),
      `the properties row holds more than the pull request ${at}`
    ).toEqual(["pull request"]);
  } else {
    await expect(stateRow(page), `a state row above the title ${at}`).toHaveCount(0);
    expect(title.top, `the title is not under the first line ${at}`).toBeGreaterThanOrEqual(
      line.bottom - 2
    );
    expect(
      await lineOrder(page, LINE_PARTS),
      `the properties row's parts are out of order ${at}`
    ).toEqual(["status", "priority", "pull request", "count"]);
  }
  expect(properties.top, `the properties row is not under the title ${at}`).toBeGreaterThanOrEqual(
    title.bottom - 1
  );
  await expect(statusControl(page), `the status draws words ${at}`).toHaveAccessibleName(
    `${PROPERTY_LABELS.status} In progress`
  );
  await expectTitleWhole(page, MEASURED_TITLE, at);
}

// SLOW(>=2s): three loads of the seeded head, one at each width, then a load with the longest title
test("every part of the head stands where the design puts it, and the title is whole, at 1440, 1280 and 390 px", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedHead, async (page, seeded) => {
    for (const width of [1440, 1280, 390]) {
      await openSettled(page, seeded, width);
      await expectFirstLineInPlace(page, seeded, width);
      await expectUnderTheLine(page, width);
    }

    for (const [name, css] of [
      [
        "an ellipsis",
        "[data-issue-header] h1 { white-space: nowrap !important; overflow: hidden !important; text-overflow: ellipsis !important; }",
      ],
      [
        "a clamp of two lines",
        "[data-issue-header] h1 { display: -webkit-box !important; -webkit-box-orient: vertical !important; -webkit-line-clamp: 2 !important; overflow: hidden !important; }",
      ],
    ] as const) {
      const style = await page.addStyleTag({ content: css });
      await nextFrames(page);
      expect(
        titleCut(await titleDrawing(heading(page))),
        `the check of a whole title passes a title cut by ${name}`
      ).not.toEqual([]);
      await style.evaluate((node) => (node as Element).remove());
    }

    await openSettled(page, seeded, 1440);
    const wrapped = await page.addStyleTag({
      content:
        '[data-testid="issue-path"] { flex-wrap: wrap !important; max-width: 160px !important; }',
    });
    await nextFrames(page);
    expect(
      await pathLines(page),
      "the check of one line passes a path on two lines"
    ).toBeGreaterThan(1);
    await wrapped.evaluate((node) => (node as Element).remove());

    expect(LONGEST_TITLE.length, "the longest title is not the server's longest").toBe(1_000);
    await patchIssue(seeded.key, { title: LONGEST_TITLE });
    expect((await getIssue(seeded.key)).title).toBe(LONGEST_TITLE);
    await openSettled(page, seeded, 1280);
    await expectTitleWhole(page, LONGEST_TITLE, "with 1,000 letters at 1280 px");
    const window = page.viewportSize() ?? viewportAt(1280);
    for (const [name, part] of [
      ["the status", statusControl(page)],
      ["the pull request", pullRequestLink(page)],
      ["Pin", pinControl(page)],
      ["Issue actions", actionsControl(page)],
    ] as const) {
      const box = await boxOf(part, `${name} under the longest title`);
      expect(
        box.left >= 0 && box.top >= 0 && box.right <= window.width && box.bottom <= window.height,
        `${name} is outside the window under the longest title: ${JSON.stringify(box)}`
      ).toBe(true);
    }
  });
});

declare global {
  interface Window {
    __headTops?: { line: number; properties: number; scrolled: number; title: number }[];
  }
}

function recordHeadTops(): void {
  const tops: NonNullable<Window["__headTops"]> = [];
  window.__headTops = tops;
  const read = () => {
    const header = document.querySelector("[data-issue-page] header[data-issue-header]");
    const line = header?.querySelector("[data-identity-block]");
    const title = header?.querySelector("h1");
    const properties = header?.querySelector('[data-testid="issue-state-actions"]');
    if (line && title && properties) {
      tops.push({
        line: line.getBoundingClientRect().top + window.scrollY,
        properties: properties.getBoundingClientRect().top + window.scrollY,
        scrolled: window.scrollY,
        title: title.getBoundingClientRect().top + window.scrollY,
      });
    }
    requestAnimationFrame(read);
  };
  requestAnimationFrame(read);
}

interface HeldReads {
  readonly asked: () => number;
  readonly release: () => void;
}

async function holdReads(page: Page, paths: readonly string[]): Promise<HeldReads> {
  const gate = Promise.withResolvers<void>();
  let asked = 0;
  await page.route(
    (url) => paths.includes(url.pathname),
    async (route) => {
      if (route.request().method() === "GET") {
        asked += 1;
        await gate.promise;
      }
      await route.fallback();
    }
  );
  return { asked: () => asked, release: () => gate.resolve() };
}

// SLOW(>=2s): seven loads of the seeded head, each held on its reads and let go
test("the head does not move while its reads come in, at every width", async ({ browser }) => {
  test.setTimeout(240_000);
  await phase(browser, seedHead, async (page, seeded) => {
    await page.addInitScript(recordHeadTops);
    for (const width of WIDTHS) {
      const at = `at ${width} px`;
      await page.goto("about:blank");
      await page.unrouteAll({ behavior: "wait" });
      await page.setViewportSize(viewportAt(width));
      const issueRead = await holdReads(page, [`/api/v1/issues/${seeded.key}`]);
      const laterReads = await holdReads(page, [
        `/api/v1/issues/${seeded.parentKey}`,
        "/api/v1/me/replies",
        `/api/v1/issues/${seeded.key}/decisions`,
      ]);
      const opened = page.goto(`/issues/${seeded.key}/spec`);
      await expect
        .poll(issueRead.asked, { message: `the page never read the issue ${at}` })
        .toBeGreaterThan(0);
      await expect(
        issueHeader(page),
        `the head is drawn before its issue is read ${at}`
      ).toHaveCount(0);
      issueRead.release();
      await opened;
      await expect(heading(page), `the head is not drawn ${at}`).toBeVisible();
      await nextFrames(page);
      const drawnBeforeLater = await page.evaluate(() => window.__headTops?.length ?? 0);
      expect(
        drawnBeforeLater,
        `no frame of the head was drawn before its later reads ${at}`
      ).toBeGreaterThan(0);
      laterReads.release();
      await settleHead(page, seeded);
      await page.waitForTimeout(1_000);
      expect(
        laterReads.asked(),
        `UNKNOWN: the page read none of the reads the row holds ${at}`
      ).toBeGreaterThan(0);
      const tops = await page.evaluate(() => window.__headTops ?? []);
      const last = tops.at(-1);
      if (last === undefined) throw new Error(`UNKNOWN: no frame of the head was read ${at}`);
      const moved = tops
        .map((frame, index) => ({ ...frame, index }))
        .filter(
          (frame) =>
            Math.abs(frame.line - last.line) > 0.5 ||
            Math.abs(frame.title - last.title) > 0.5 ||
            Math.abs(frame.properties - last.properties) > 0.5
        );
      expect(
        moved.slice(0, 3),
        `the head moved between its first frame and its settled one ${at}, settled at ${JSON.stringify(last)} after ${tops.length} frames`
      ).toEqual([]);
    }
  });
});

async function touchContext(browser: Browser): Promise<BrowserContext> {
  const context = await asUser(browser, "alice", { hasTouch: true, viewport: IPHONE_13 });
  await withIssuePage(context, "alice");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await context.route(/^https:\/\/github\.com\//, (route) =>
    route.fulfill({ body: "<title>pull request</title>", contentType: "text/html" })
  );
  return context;
}

function clipboardText(page: Page): Promise<string> {
  return page.evaluate(() => navigator.clipboard.readText());
}

async function statusOf(key: string): Promise<string> {
  return (await getIssue(key)).status;
}

// SLOW(>=2s): a load at 390 px by touch, a tap on each control of the head and the read of its act
test("at 390 px by touch each control of the head takes a tap and does its act", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const seeded = await seedHead();
  const context = await touchContext(browser);
  try {
    const page = await context.newPage();
    await openSettled(page, seeded, IPHONE_13.width);

    await navigationControl(page).tap();
    const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
    await expect(navigation, "a tap on Open navigation opened no navigation").toBeVisible();
    await page.keyboard.press("Escape");
    await expect(navigation).toBeHidden();

    await pinControl(page).tap();
    await expect(pinControl(page)).toHaveAccessibleName(CONTROL_LABELS.unpin_issue);
    await expect
      .poll(async () => (await getMyState())[seeded.key]?.pinned ?? false, {
        message: "a tap on Pin pinned nothing",
      })
      .toBe(true);
    await pinControl(page).tap();
    await expect(pinControl(page)).toHaveAccessibleName(CONTROL_LABELS.pin_issue);
    await expect.poll(async () => (await getMyState())[seeded.key]?.pinned ?? false).toBe(false);

    await actionsControl(page).tap();
    await expect(actionsMenu(page), "a tap on Issue actions opened no menu").toBeVisible();
    await actionsMenu(page)
      .getByRole("menuitem", { exact: true, name: CONTROL_LABELS.copy_reference })
      .tap();
    await expect
      .poll(() => clipboardText(page), { message: "Copy reference copied no reference" })
      .toBe(buildDispatchReference({ key: seeded.key, kind: "issue" }));

    await statusControl(page).tap();
    await page.getByRole("option", { exact: true, name: statusLabel("todo") }).tap();
    await expect
      .poll(() => statusOf(seeded.key), { message: "a tap on Todo set no status" })
      .toBe("todo");

    await priorityTrigger(page, seeded.key).tap();
    await page.getByRole("option", { name: /^P2\b/ }).first().tap();
    await expect
      .poll(async () => (await getIssue(seeded.key)).priority, {
        message: "a tap on P2 set no priority",
      })
      .toBe(2);

    await editTitleButton(page).tap();
    await expect(titleEditor(page), "a tap on the title opened no editor").toBeFocused();
    await page.keyboard.press("Escape");
    await expect(titleEditor(page)).toHaveCount(0);

    const popup = page.waitForEvent("popup");
    await pullRequestLink(page).tap();
    const opened = await popup;
    expect(opened.url(), "a tap on the pull request opened another address").toBe(PULL_REQUEST_URL);
    await opened.close();

    await waitingCount(page).tap();
    await expect(page, "a tap on the count did not open Dashboard").toHaveURL(
      new RegExp(`/issues/${seeded.key}/dashboard$`)
    );
    await openSettled(page, seeded, IPHONE_13.width);

    await parentLink(page, seeded.parentKey).tap();
    await expect(page, "a tap on the parent did not open it").toHaveURL(
      new RegExp(`/issues/${seeded.parentKey}(/[a-z]+)?$`)
    );
    await openSettled(page, seeded, IPHONE_13.width);

    for (const child of seeded.childKeys) {
      if ((await getIssue(child)).status !== "done") await patchIssue(child, { status: "done" });
    }

    await openSettled(page, seeded, IPHONE_13.width);

    await expect(closeControl(page), "Close issue is held at 390 px").toBeEnabled();
    await closeControl(page).tap();
    await expect
      .poll(() => statusOf(seeded.key), { message: "a tap on Close issue closed nothing" })
      .toBe("done");
    await reopenControl(page).tap();
    await expect
      .poll(() => statusOf(seeded.key), { message: "a tap on Reopen reopened nothing" })
      .toBe("backlog");
  } finally {
    await context.close();
  }
});

function identityHeight(page: Page): Promise<number> {
  return page.evaluate(() =>
    Number.parseFloat(
      getComputedStyle(document.documentElement).getPropertyValue("--issue-identity-height")
    )
  );
}

async function scrollTitleUnderTheLine(page: Page): Promise<void> {
  const place = await page.evaluate(() => {
    const header = document.querySelector("[data-issue-page] header[data-issue-header]");
    const line = header?.querySelector("[data-identity-block]")?.getBoundingClientRect();
    const title = header?.querySelector("h1")?.getBoundingClientRect();
    if (line === undefined || title === undefined) return null;
    return window.scrollY + title.bottom - line.height + 4;
  });
  if (place === null) throw new Error("the head draws no first line or no title");
  await page.evaluate((y) => window.scrollTo(0, y), place);
  await nextFrames(page);
}

// SLOW(>=2s): two loads of a long conversation, each scrolled down and back up
test("scrolled past the title, the first line shows the key and the title on one line and keeps its height", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedLongHead, async (page, seeded) => {
    for (const width of [1440, 1024]) {
      const at = `at ${width} px`;
      await openSettled(page, seeded, width);
      const scrolledTitle = identityRow(page).locator("[data-scrolled-title]");
      const pathLayer = headPath(page).locator("xpath=..");
      await expect(scrolledTitle, `the scrolled title is drawn at the top ${at}`).toHaveAttribute(
        "data-scrolled-title",
        "hidden"
      );
      await expect(headPath(page)).toBeVisible();
      await expect(pathLayer).not.toHaveAttribute("inert", /.*/);
      const before = await boxOf(identityBand(page), `the first line ${at}`);
      expect(
        Math.abs((await identityHeight(page)) - before.height),
        `--issue-identity-height is not the first line's height at the top ${at}`
      ).toBeLessThanOrEqual(0.5);

      await scrollTitleUnderTheLine(page);
      expect(
        await page.evaluate(() => window.scrollY),
        `UNKNOWN: the page did not scroll ${at}`
      ).toBeGreaterThan(0);
      await expect(
        scrolledTitle,
        `the title passed under the first line and stayed out of it ${at}`
      ).toHaveAttribute("data-scrolled-title", "shown");
      await expect(scrolledTitle).toHaveText(`${seeded.key}${MEASURED_TITLE}`);
      const oneLine = await scrolledTitle.evaluate((layer) => {
        const words = layer.lastElementChild;
        if (words === null) return { lines: 0, overflow: "", wrap: "" };
        const range = document.createRange();
        range.selectNodeContents(words);
        const tops = new Set([...range.getClientRects()].map((rect) => Math.round(rect.top)));
        const style = getComputedStyle(words);
        return { lines: tops.size, overflow: style.textOverflow, wrap: style.whiteSpace };
      });
      expect(oneLine, `the scrolled title is not one line cut by an ellipsis ${at}`).toEqual({
        lines: 1,
        overflow: "ellipsis",
        wrap: "nowrap",
      });
      await expect(
        headPath(page),
        `the path stays drawn under the scrolled title ${at}`
      ).toBeHidden();
      await expect(pathLayer).toHaveAttribute("aria-hidden", "true");
      await expect(pathLayer).toHaveAttribute("inert", /.*/);
      const after = await boxOf(identityBand(page), `the scrolled first line ${at}`);
      expect(
        Math.abs(after.height - before.height),
        `the first line changed its height ${at}`
      ).toBeLessThanOrEqual(0.5);
      expect(
        Math.abs((await identityHeight(page)) - after.height),
        `--issue-identity-height is not the first line's height when scrolled ${at}`
      ).toBeLessThanOrEqual(0.5);

      await page.evaluate(() => window.scrollTo(0, 0));
      await nextFrames(page);
      await expect(scrolledTitle, `the path did not come back ${at}`).toHaveAttribute(
        "data-scrolled-title",
        "hidden"
      );
      await expect(headPath(page)).toBeVisible();
      await expect(pathLayer).not.toHaveAttribute("inert", /.*/);
    }
  });
});

async function expectInViewUnderTheLine(
  page: Page,
  part: Locator,
  name: string,
  at: string
): Promise<void> {
  const line = await boxOf(identityBand(page), `the first line ${at}`);
  const box = await boxOf(part, `${name} ${at}`);
  const height = page.viewportSize()?.height ?? 900;
  expect(
    box.top >= line.bottom - 1.5 && box.bottom <= height + 0.5,
    `${name} is not in view under the first line ${at}: ${JSON.stringify({ box, line: line.bottom })}`
  ).toBe(true);
}

async function scrollAndLeaveFocus(page: Page): Promise<void> {
  await page.evaluate(() => {
    (document.activeElement as HTMLElement | null)?.blur();
    window.scrollTo(0, 800);
  });
  await nextFrames(page);
  expect(
    await page.evaluate(() => window.scrollY),
    "UNKNOWN: the page did not scroll well past the head"
  ).toBeGreaterThanOrEqual(600);
}

// SLOW(>=2s): two loads of a long conversation, each scrolled 800 px before each of three keys
test("s, p and e from a page scrolled up to 800 px bring the status, the priority and the title's editor into view under the first line", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedLongHead, async (page, seeded) => {
    for (const width of [1440, 1024]) {
      const at = `at ${width} px`;
      await openSettled(page, seeded, width);

      await scrollAndLeaveFocus(page);
      await page.keyboard.press("s");
      await expect(statusControl(page), `s did not focus the status ${at}`).toBeFocused();
      await expectInViewUnderTheLine(page, statusControl(page), "the status", at);

      await scrollAndLeaveFocus(page);
      await page.keyboard.press("p");
      const priority = priorityTrigger(page, seeded.key);
      await expect(priority, `p did not focus the priority ${at}`).toBeFocused();
      await expectInViewUnderTheLine(page, priority, "the priority", at);

      await scrollAndLeaveFocus(page);
      await page.keyboard.press("e");
      await expect(titleEditor(page), `e did not open the title's editor ${at}`).toBeFocused();
      await expectInViewUnderTheLine(page, titleEditor(page), "the title's editor", at);
      await page.keyboard.press("Escape");
      await expect(titleEditor(page)).toHaveCount(0);
    }
  });
});

// SLOW(>=2s): a load at each of two widths, with the navigation opened and closed
test("the open navigation lies over the head's first line, and its Close takes a press", async ({
  browser,
}) => {
  await phase(browser, seedHead, async (page, seeded) => {
    for (const width of [1440, 1024]) {
      const at = `at ${width} px`;
      await openSettled(page, seeded, width);
      await page.getByRole("button", { exact: true, name: "Open navigation" }).click();
      const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
      await expect(navigation, `no navigation opened ${at}`).toBeVisible();
      await navigation
        .getByRole("button", { exact: true, name: "Close navigation" })
        .click({ timeout: 10_000 });
      await expect(navigation, `the navigation stayed open ${at}`).toHaveCount(0);
    }
  });
});

async function seedFollowedHead(): Promise<HeaderSeed> {
  const seeded = await seedHead();
  await setLiveSessions([LEAVING, STAYING]);
  await setInterests(
    [LEAVING, STAYING].map(({ session_id }) => ({
      session_id,
      topics: [
        `notifications.dispatch.issue.${seeded.key}`,
        `notifications.dispatch.issue.${seeded.key}.>`,
      ],
    }))
  );
  return seeded;
}

function agentRow(page: Page, title: string): Locator {
  return subscribedList(page).getByRole("listitem").filter({ hasText: title });
}

function unsubscribeOf(page: Page, title: string): Locator {
  return agentRow(page, title).getByRole("button", { exact: true, name: "Unsubscribe" });
}

async function confirmUnsubscribe(page: Page, title: string): Promise<void> {
  await unsubscribeOf(page, title).click();
  const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
  await expect(dialog, "Unsubscribe asked for no Confirm").toBeVisible();
  await dialog.getByRole("button", { exact: true, name: "Confirm" }).click();
  await expect(dialog).toHaveCount(0);
}

// SLOW(>=2s): two loads, a held read of the subscribed agents, an unsubscribe and its read back
test("Agents following in the head's menu shows no number until the agents are read, lists them, and Unsubscribe requests one's end", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedFollowedHead, async (page, seeded) => {
    const read = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === `/api/v2/issues/${seeded.key}/subscribers`,
      async (route) => {
        if (route.request().method() === "GET") await read.promise;
        await route.fallback();
      }
    );
    const following = actionsMenu(page).getByRole("menuitem").filter({ hasText: FOLLOWING_WORDS });
    await openHead(page, `/issues/${seeded.key}/conversation`, 1440);
    await actionsControl(page).click();
    await expect(following, "the menu counts the agents before it read them").toHaveText(
      FOLLOWING_WORDS
    );
    await following.click();
    read.resolve();
    for (const { title } of [LEAVING, STAYING]) {
      await expect(
        subscribedList(page).getByText(title, { exact: true }),
        `${title} is not listed`
      ).toBeVisible();
    }
    await actionsControl(page).click();
    await expect(following, "the menu does not count the two agents it read").toHaveText(
      `${FOLLOWING_WORDS} (2)`
    );
    await page.keyboard.press("Escape");

    await confirmUnsubscribe(page, LEAVING.title);
    await expect(
      agentRow(page, LEAVING.title).getByText(UNSUBSCRIBE_REQUESTED, { exact: true })
    ).toBeVisible();
    await expect
      .poll(
        async () =>
          (await getUnsubscribeCalls()).some((call) => call.session_id === LEAVING.session_id),
        { message: "the unsubscribe never reached the agent's listener" }
      )
      .toBe(true);

    await openHead(page, `/issues/${seeded.key}/conversation`, 1440);
    await actionsControl(page).click();
    await following.click();
    await expect(
      agentRow(page, LEAVING.title).getByText(UNSUBSCRIBE_REQUESTED, { exact: true }),
      "the unsubscribe does not read back after a reload"
    ).toBeVisible();
    await expect(unsubscribeOf(page, LEAVING.title)).toHaveCount(0);
    await expect(unsubscribeOf(page, STAYING.title)).toBeVisible();
  });
});

async function awaitUnreadThreads(key: string, threads: readonly string[]): Promise<void> {
  await expect
    .poll(
      async () => {
        const rows = (await listMyReplies({ issue: key, state: "unread" })).rows ?? [];
        return threads.every((thread) => rows.some((row) => row.thread_id === thread));
      },
      { message: `${key}'s threads never read as unread`, timeout: 20_000 }
    )
    .toBe(true);
}

async function seedWaitingIssue(title: string): Promise<{ key: string; spec: string }> {
  await createProject({ key: HEADER_PROJECT, name: "Header" });
  const issue = await createIssue({
    force: true,
    project: HEADER_PROJECT,
    spec: ":::requirement{#r1}\nThe count says what waits.\n:::\n",
    title,
  });
  await patchIssue(issue.key, { assignee: "alice", labels: ["dispatch"] });
  await createAsk(issue.key, { question: "Which width does it read first?" }, asAgent);
  return { key: issue.key, spec: issue.primary_artifact_id ?? "" };
}

async function seedThreeKindsWaiting(): Promise<{ readonly key: string }> {
  const { key, spec } = await seedWaitingIssue("A question, an approval and a reply wait");
  await requestApproval(spec, {}, asAgent);
  await expect
    .poll(
      async () =>
        ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.id === spec)?.approval
          ?.state,
      { message: "the approval request never read as awaiting", timeout: 20_000 }
    )
    .toBe("awaiting");
  const comment = await createComment(key, { body: "Does the count hold this thread?" });
  await createComment(
    key,
    { body: "It holds it until you read it.", reply_to: comment.id },
    asAgent
  );
  await awaitUnreadThreads(key, [comment.id]);
  expect(
    ((await getIssue(key)).open_asks ?? []).filter((ask) => ask.state === "open").length,
    "the issue holds another number of open asks than its question and its approval request"
  ).toBe(2);
  return { key };
}

async function expectCountOpensDashboard(
  page: Page,
  key: string,
  at: string,
  query = ""
): Promise<number> {
  const words = (await waitingCount(page).textContent()) ?? "";
  const counted = /^Waiting on you · (\d+)$/.exec(words.trim());
  expect(counted, `the count reads "${words}" ${at}`).not.toBeNull();
  const count = Number(counted?.[1]);
  await waitingCount(page).click();
  await expect(page, `the count did not open Dashboard ${at}`).toHaveURL(
    new RegExp(`/issues/${key}/dashboard${escaped(query)}$`)
  );
  const waiting = waitingOf(issuePage(page));
  await expect(countOf(waiting), `Dashboard's count is not the head's ${at}`).toHaveText(
    String(count)
  );
  await expect(waiting, `Dashboard's list is out of view ${at}`).toBeInViewport();
  return count;
}

test("with the new page asked for in the address alone, Waiting on you · N over a question, an approval request and a reply opens Dashboard at that list and keeps the address's ask", async ({
  browser,
}) => {
  const { key } = await seedThreeKindsWaiting();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openHead(page, `/issues/${key}/conversation?issue_page=new`, 1440);
    expect(
      await page.evaluate(() =>
        Object.keys(localStorage).filter((name) => name.startsWith("dispatch.issue.page"))
      ),
      "UNKNOWN: the reader holds a stored choice of page"
    ).toEqual([]);
    await expect(waitingCount(page)).toHaveText(`${PROPERTY_LABELS.waiting_on_you} · 3`);
    await expectCountOpensDashboard(page, key, "with the address's ask", "?issue_page=new");
    await expect(issuePage(page), "Dashboard left the new page").toHaveCount(1);
  } finally {
    await context.close();
  }
});

const STATUS_NAME = new RegExp(
  `^${PROPERTY_LABELS.status} (${issueStatuses.map((status) => statusLabel(status)).join("|")})$`
);

const LABELS_EDITOR_NAME = /^(Edit labels|Add label\b)/;

function fieldEditors(page: Page, key: string): [string, Locator][] {
  return [
    [
      "title",
      page
        .getByRole("button", { exact: true, name: CONTROL_LABELS.edit_title })
        .or(page.getByRole("textbox", { name: TITLE_EDITOR })),
    ],
    [
      "status",
      page
        .getByRole("combobox", { name: STATUS_NAME })
        .or(page.getByRole("button", { name: STATUS_NAME })),
    ],
    ["priority", listTrigger(page, `Priority of ${key}`)],
    ["assignee", listTrigger(page, assigneeControlName(key))],
    ["labels", page.getByRole("button", { name: LABELS_EDITOR_NAME })],
    [
      "parent",
      page
        .getByRole("button", { exact: true, name: CONTROL_LABELS.edit_parent })
        .or(page.getByRole("button", { exact: true, name: CONTROL_LABELS.set_parent }))
        .or(page.getByRole("textbox", { exact: true, name: PROPERTY_LABELS.parent })),
    ],
    [
      "route",
      page
        .getByRole("button", { name: /^Messages default to\b/ })
        .or(page.getByRole("textbox", { exact: true, name: PROPERTY_LABELS.route })),
    ],
  ];
}

async function editorsOfEachField(page: Page, key: string): Promise<Record<string, string[]>> {
  const found: Record<string, string[]> = {};
  for (const [field, editors] of fieldEditors(page, key)) {
    found[field] = await editors.evaluateAll((all) =>
      all.map((editor) => editor.getAttribute("aria-label") ?? editor.textContent?.trim() ?? "")
    );
  }
  return found;
}

function labelsEditorHoldsFocus(editor: Locator): Promise<boolean> {
  return editor.evaluate((control) => {
    const panelId = control.getAttribute("aria-controls");
    const panel = panelId === null ? null : document.getElementById(panelId);
    return document.activeElement === control || (panel?.contains(document.activeElement) ?? false);
  });
}

async function seedManyLabels(): Promise<HeaderSeed> {
  const seeded = await seedHead();
  await patchIssue(seeded.key, { labels: [...TWENTY_LABELS] });
  return seeded;
}

// SLOW(>=2s): a load of the head with 20 labels and Details open, a control put in and taken out, and one move of the focus
test("with Details open at 1440 px each field has one editor on the page, and l reaches the drawer's labels editor", async ({
  browser,
}) => {
  await phase(browser, seedManyLabels, async (page, seeded) => {
    await openHead(page, `/issues/${seeded.key}/conversation`, 1440);
    await openDetails(page);
    await expect(
      detailsRow(page, PROPERTY_LABELS.route),
      "Details drew no route row"
    ).toBeVisible();
    const found = await editorsOfEachField(page, seeded.key);
    expect(
      Object.fromEntries(Object.entries(found).map(([field, names]) => [field, names.length])),
      `the editors of each field on the page: ${JSON.stringify(found)}`
    ).toEqual({ assignee: 1, labels: 1, parent: 1, priority: 1, route: 1, status: 1, title: 1 });
    const labelsEditor = detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
      name: LABELS_EDITOR_NAME,
    });
    await expect(labelsEditor, "the labels' one editor is not in Details").toHaveCount(1);

    const copied = await statusControl(page).evaluate((status) => {
      const copy = status.cloneNode(true) as HTMLElement;
      copy.dataset.e2eCopy = "";
      document.querySelector("aside[data-details]")?.append(copy);
      return copy.isConnected;
    });
    expect(copied, "UNKNOWN: the second status select was not put in Details").toBe(true);
    expect(
      (await editorsOfEachField(page, seeded.key)).status?.length,
      "the count of editors passes a second status select"
    ).toBe(2);
    await page.evaluate(() => document.querySelector("[data-e2e-copy]")?.remove());

    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.keyboard.press("l");
    await expect
      .poll(() => labelsEditorHoldsFocus(labelsEditor), {
        message: "l did not move the focus to the drawer's labels editor",
      })
      .toBe(true);
    await page.keyboard.press("Escape");
  });
});

const SAVED_BEFORE_CLOSE = "A title saved before the close";

async function seedLoneIssue(): Promise<{ readonly key: string }> {
  await createProject({ key: HEADER_PROJECT, name: "Header" });
  const issue = await createIssue({
    force: true,
    project: HEADER_PROJECT,
    title: "Close it while its title is saved",
  });
  await createComment(issue.key, { body: "The close waits for the title." });
  return { key: issue.key };
}

// SLOW(>=2s): a load, a title save held at the server, a press of Close issue, then the read of the issue
test("Close issue pressed while the title is being saved reads Closing…, and the close goes once that save has ended", async ({
  browser,
}) => {
  await phase(browser, seedLoneIssue, async (page, { key }) => {
    await openHead(page, `/issues/${key}/conversation`, 1440);
    const patched: string[] = [];
    const release = Promise.withResolvers<void>();
    await page.route(`**/api/v1/issues/${key}`, async (route) => {
      const request = route.request();
      if (request.method() === "PATCH") {
        const body = (request.postDataJSON() ?? {}) as Record<string, unknown>;
        patched.push(Object.keys(body).join());
        if ("title" in body) await release.promise;
      }
      await route.continue();
    });

    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.keyboard.press("e");
    await expect(titleEditor(page), "e did not open the title's editor").toBeFocused();
    await titleEditor(page).fill(SAVED_BEFORE_CLOSE);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => patched, { message: "the title's save was not sent" })
      .toEqual(["title"]);

    await expect(
      closeControl(page),
      "Close issue refuses a press while the title is being saved"
    ).not.toHaveAttribute("aria-disabled", "true");
    await closeControl(page).click();
    await expect(
      closeControl(page),
      "Close issue pressed during the title's save was not kept"
    ).toHaveText(ANSWER_LINES.saving_close);
    await nextFrames(page);
    expect(patched, "the close left while the title's save was held").toEqual(["title"]);

    release.resolve();
    await expect
      .poll(() => patched, { message: "the close did not go once the title's save had ended" })
      .toEqual(["title", "status"]);
    await expect
      .poll(async () => {
        const read = await getIssue(key);
        return [read.title, read.status];
      })
      .toEqual([SAVED_BEFORE_CLOSE, "done"]);
    await expect(issueHeader(page).getByText(STATE_LINES.closed)).toBeVisible();
    await expect(heading(page)).toHaveText(SAVED_BEFORE_CLOSE);
  });
});

// SLOW(>=2s): a seeded issue with a pull request, a touch sign-in and five viewport reads of the header's real targets.
test("by touch the header's pull request has a 44 px target that lies over no neighbour, and Edit title clears the row under it, at 360, 390, 768, 1280 and 1440 px", async ({
  browser,
}, testInfo) => {
  const seeded = await seedHead();
  const context = await asUser(browser, "alice", { hasTouch: true });
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  try {
    for (const width of [360, 390, 768, 1280, 1440]) {
      await openSettled(page, seeded, width);
      const pull = (
        await readPresses(pullRequestLink(page), { least: { height: 44, width: 44 } })
      )[0];
      expect(pull, `the pull request target was not read at ${width} px`).toBeDefined();
      if (pull !== undefined) {
        expect
          .soft(pull.faults, `what the pull request's target lies over at ${width} px`)
          .toEqual([]);
        expect
          .soft(pull.press.width, `the pull request target width at ${width} px`)
          .toBeGreaterThanOrEqual(44);
        expect
          .soft(pull.press.height, `the pull request target height at ${width} px`)
          .toBeGreaterThanOrEqual(44);
        expect
          .soft(pull.free.width, `the pull request's free target width at ${width} px`)
          .toBeGreaterThanOrEqual(44);
        expect
          .soft(pull.free.height, `the pull request's free target height at ${width} px`)
          .toBeGreaterThanOrEqual(44);
      }
      await expect(
        issueHeader(page).getByRole("button", {
          name: assigneeControlName(seeded.key),
          exact: false,
        }),
        `the head draws an Assignee at ${width} px; it stands in Details`
      ).toHaveCount(0);
      const title = await editTitleButton(page).boundingBox();
      const under = await issueHeader(page)
        .getByTestId("issue-state-actions")
        .locator("a, button")
        .filter({ visible: true })
        .all();
      const row = await Promise.all(under.map((control) => control.boundingBox()));
      expect(title, `Edit title was not drawn at ${width} px`).not.toBeNull();
      expect(row, `no control stands under the title at ${width} px`).not.toHaveLength(0);
      for (const control of row) {
        expect(control, `a control under the title was not drawn at ${width} px`).not.toBeNull();
        if (title === null || control === null) continue;
        const across =
          Math.min(title.x + title.width, control.x + control.width) - Math.max(title.x, control.x);
        const down =
          Math.min(title.y + title.height, control.y + control.height) -
          Math.max(title.y, control.y);
        expect
          .soft(
            Math.min(across, down),
            `Edit title overlaps a control under it at ${width} px: ${JSON.stringify(control)}`
          )
          .toBeLessThanOrEqual(0);
      }
      await testInfo.attach(`header-touch-${width}`, {
        body: JSON.stringify({ pull, row, title, width }),
        contentType: "application/json",
      });
    }
  } finally {
    await context.close();
  }
});
