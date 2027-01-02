/** @stack real Issues, the board and Inbox draw each list part's mark from the issues, asks and
 *  claims this file seeds through Dispatch */

import type { Ask, Comment, Issue } from "@legion/contracts";
import { PRIORITY_SCHEDULING } from "@legion/contracts/dispatch-tools-constants";
import { CONTROL } from "../web/src/components/control-names";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  getIssue,
  listMyReplies,
  mintAgentToken,
  patchIssue,
  resolveAsk,
} from "./api";
import { failTooltip, holdTooltip, holdTooltipRequest, missingDescriptions } from "./cold-tooltip";
import { designFindings } from "./design-audits";
import { control, controlRow } from "./filters";
import { drawer } from "./inbox-drawer";
import {
  backToList,
  headControls,
  inboxList,
  inboxPane,
  openAnswered,
  readingView,
  readingViewOf,
  selectRow,
} from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { openInboxDrawer } from "./pick-writes";
import { hasReadingPane, isPhone } from "./reading-pane";
import { sessionIds } from "./session-ids";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const DESKTOP = { height: 900, width: 1440 } as const;

const DAY_MS = 24 * 60 * 60 * 1000;
const CLOCK_SPAN_MS = 3 * DAY_MS + 60 * 60 * 1000;
const LONG_AGE = new Intl.RelativeTimeFormat("en-US", { numeric: "auto" });
const SHORT_AGE = new Intl.RelativeTimeFormat("en-US", { numeric: "always", style: "narrow" });

function expectedAgeWords(at: string, clock: number, form: "compact" | "long" | "short"): string {
  const days = (clock - Date.parse(at)) / DAY_MS;
  if (form === "compact") return `${Math.floor(days)}d`;
  return (form === "long" ? LONG_AGE : SHORT_AGE).format(-Math.round(days), "day");
}

const HOLDERS = {
  inherits: {
    capabilities: ["aside", "btw", "steer"],
    roles: [],
    session_id: sessionIds.observer,
    title: "Quartz builder",
  },
  own: {
    capabilities: ["aside", "btw", "steer"],
    roles: [],
    session_id: sessionIds.tester,
    title: "Lantern builder",
  },
} as const satisfies Record<string, FakeSession>;

const READER = "alice";

type Side = keyof typeof HOLDERS;
const SIDES: readonly Side[] = ["own", "inherits"];

const STATUS = {
  inherits: { status: "todo", words: "Todo" },
  own: { status: "in_progress", words: "In progress" },
} as const satisfies Record<Side, { status: string; words: string }>;

const LABELS = { inherits: ["gamma"], own: ["alpha", "beta"] } as const;

const FULL_COLUMNS = [
  ["triage", "Triage"],
  ["backlog", "Backlog"],
  ["todo", "Todo"],
  ["in_progress", "In progress"],
  ["testing", "Testing"],
  ["needs_review", "Needs review"],
  ["retro", "Retro"],
] as const;
const RAILS = [
  ["icebox", "Icebox"],
  ["done", "Done"],
] as const;

interface SeededThread {
  readonly root: Comment;
  readonly reply: Comment;
}

interface Seeded {
  readonly parent: Issue;
  readonly issues: Readonly<Record<Side, Issue>>;
  readonly asks: Readonly<Record<Side, Ask>>;
  readonly threads: Readonly<Record<Side, SeededThread>>;
  readonly clock: number;
}

interface SeededRecord {
  readonly ask: Ask;
  readonly state: "answered" | "resolved";
  readonly urgency: "high" | "blocking";
}

const URGENCY_WORDS = { blocking: "Blocking", high: "High" } as const;

async function seedSide(
  side: Side,
  key: string,
  token: string
): Promise<{ ask: Ask; thread: SeededThread }> {
  const holder = HOLDERS[side];
  await patchIssue(key, { status: STATUS[side].status });
  await claimIssue(key, {
    actor: { id: holder.session_id, kind: "session", origin: { session_title: holder.title } },
    as: "agent",
    token,
  });
  const ask = await createAsk(
    key,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: `Ship the ${side} work now?`,
      urgency: "high",
    },
    asSession(holder)
  );
  const root = await createComment(key, { body: `How far is the ${side} work?` });
  const reply = await createComment(
    key,
    { body: `The ${side} work is half done.`, reply_to: root.id },
    asSession()
  );
  return { ask, thread: { reply, root } };
}

async function seedMatrix(): Promise<Seeded> {
  await setLiveSessions([HOLDERS.own, HOLDERS.inherits, THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ priority: 0, project: "CORE", title: "Harbor roadmap" });
  const own = await createIssue({
    labels: [...LABELS.own],
    priority: 1,
    project: "CORE",
    title: "Lantern rollout",
  });
  const inherits = await createIssue({
    labels: [...LABELS.inherits],
    parent: parent.key,
    project: "CORE",
    title: "Quartz migration",
  });
  const token = await mintAgentToken("list-parts", READER);
  const seededOwn = await seedSide("own", own.key, token);
  const seededInherits = await seedSide("inherits", inherits.key, token);
  const issues = { inherits: await getIssue(inherits.key), own: await getIssue(own.key) };
  const instants = [
    ...SIDES.flatMap((side) => [issues[side].created_at, issues[side].updated_at]),
    ...SIDES.flatMap((side) => issues[side].claim?.at ?? []),
    ...[seededOwn, seededInherits].flatMap(({ ask, thread }) => [
      ask.created_at,
      thread.reply.created_at,
    ]),
  ];
  return {
    asks: { inherits: seededInherits.ask, own: seededOwn.ask },
    clock: Math.max(...instants.map((at) => Date.parse(at))) + CLOCK_SPAN_MS,
    issues,
    parent: await getIssue(parent.key),
    threads: { inherits: seededInherits.thread, own: seededOwn.thread },
  };
}

async function seedRecords(): Promise<{
  readonly clock: number;
  readonly records: readonly SeededRecord[];
}> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Completed rollout questions" });
  const records: SeededRecord[] = [];
  for (const urgency of ["high", "blocking"] as const) {
    for (const state of ["answered", "resolved"] as const) {
      const ask = await createAsk(
        issue.key,
        {
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: `Ship the ${urgency} work (${state})?`,
          urgency,
        },
        asSession()
      );
      if (state === "answered") {
        await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
      } else {
        await createComment(issue.key, { ask_id: ask.id, body: "Has this been decided?" });
        await resolveAsk(ask.id, { kind: "resolved", reason: "Decided in the rollout review." });
      }
      await createComment(
        issue.key,
        { ask_id: ask.id, body: `The ${urgency} ${state} decision is recorded.` },
        asSession()
      );
      expect((await getAsk(ask.id)).ask).toMatchObject({ state, urgency });
      records.push({ ask, state, urgency });
    }
  }
  const replies = await listMyReplies({ state: "inbox" }, { login: READER });
  expect(replies.rows).toEqual(
    expect.arrayContaining(
      records.map(({ ask }) => expect.objectContaining({ kind: "ask", thread_id: ask.id }))
    )
  );
  return {
    clock: Math.max(...records.map(({ ask }) => Date.parse(ask.created_at))) + CLOCK_SPAN_MS,
    records,
  };
}

async function readerPage(context: BrowserContext, clock?: number): Promise<Page> {
  const page = await context.newPage();
  if (clock !== undefined) await page.clock.install({ time: new Date(clock) });
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  return page;
}

function localeTime(page: Page, at: string): Promise<string> {
  return page.evaluate((instant) => new Date(instant).toLocaleString(), at);
}

function listForm(scope: Locator | Page, part: string, form: string): Locator {
  return scope.locator(`[data-list-part="${part}"][data-list-form="${form}"]`);
}

async function expectExposed(locator: Locator, lines: readonly string[]): Promise<void> {
  await expect.poll(() => locator.ariaSnapshot()).toBe(lines.join("\n"));
}

async function expectDecorative(locator: Locator): Promise<void> {
  await expect(locator).toBeVisible();
  await expect(locator).toHaveAttribute("aria-hidden", "true");
  await expectExposed(locator, [""]);
}

async function expectAge(
  time: Locator,
  at: string,
  words: string,
  described: boolean
): Promise<void> {
  await expect(time).toHaveJSProperty("tagName", "TIME");
  await expect(time).toHaveJSProperty("dateTime", at);
  await expectExposed(time, [`- time: ${words}`]);
  await expect(time).toHaveAccessibleDescription(
    described ? await localeTime(time.page(), at) : ""
  );
}

function inheritedWords(seeded: Seeded): string {
  return `P0, from ${seeded.parent.key}`;
}

function priorityControlWords(seeded: Seeded, side: Side): string {
  const levelWords = PRIORITY_SCHEDULING.trim();
  return side === "own" ? levelWords : `${inheritedWords(seeded)}. ${levelWords}`;
}

async function expectPriorityControl(
  scope: Locator,
  seeded: Seeded,
  side: Side,
  form: "control" | "design" = "control"
): Promise<void> {
  const key = seeded.issues[side].key;
  const control = listForm(scope, "priority", form);
  const trigger = control.locator("[data-issue-priority]");
  const words = priorityControlWords(seeded, side);
  const wordsLine = `- text: ${JSON.stringify(words)}`;
  await expect(trigger).toHaveRole("button");
  await expect(trigger).toHaveAccessibleDescription(words);
  if (side === "own") {
    await expect(trigger).toHaveAccessibleName(`Priority level of ${key} P1`);
    await expectExposed(control, [`- button "Priority level of ${key} P1": P1`, wordsLine]);
    return;
  }
  await expect(trigger).toHaveAccessibleName(`Priority level of ${key} P0`);
  await expectExposed(control, [
    `- button "Priority level of ${key} P0": P0`,
    "- text: · from",
    `- link "${seeded.parent.key}":`,
    `  - /url: /issues/${seeded.parent.key}`,
    wordsLine,
  ]);
}

async function expectPriorityTag(scope: Locator, seeded: Seeded, side: Side): Promise<void> {
  const tag = listForm(scope, "priority", "tag");
  if (side === "own") {
    await expect(tag).toHaveAccessibleName("");
    await expectExposed(tag, ["- text: P1"]);
    return;
  }
  await expect(tag).toHaveRole("img");
  await expect(tag).toHaveAccessibleName(inheritedWords(seeded));
  await expect(tag).toHaveAccessibleDescription(inheritedWords(seeded));
  await expectExposed(tag, [`- img "${inheritedWords(seeded)}": P0`]);
}

async function expectHolderChip(scope: Locator, seeded: Seeded, side: Side): Promise<void> {
  const holder = HOLDERS[side];
  const claim = seeded.issues[side].claim;
  if (claim === null || claim === undefined) throw new Error(`${side} was seeded unclaimed`);
  const chip = listForm(scope, "holder", "chip");
  const words = expectedAgeWords(claim.at, seeded.clock, "long");
  await expect(chip).toHaveAttribute(
    "title",
    `Claimed by ${holder.title} (for ${READER}) · since ${await localeTime(chip.page(), claim.at)}. A claim marks who is implementing this issue, so two agents never take the same work.`
  );
  await expectExposed(chip, [
    "- text: Claimed by",
    '- img "Running"',
    `- link "${holder.title}":`,
    `  - /url: /agents/${holder.session_id}/live`,
    `- text: (for ${READER})`,
    `- time: ${words}`,
  ]);
  await expectAge(listForm(chip, "age", "relative"), claim.at, words, true);
}

async function expectLabelsGroup(scope: Locator, side: Side): Promise<void> {
  const group = listForm(scope, "labels", "group");
  await expect(group).toHaveJSProperty("tagName", "DIV");
  await expect(group).toHaveAccessibleName("");
  await expectExposed(group, [`- text: ${LABELS[side].join(" ")}`]);
}

async function expectStatusPill(scope: Locator, words: string): Promise<void> {
  const pill = listForm(scope, "status", "pill");
  await expectExposed(pill, [`- text: ${words}`]);
  await expectDecorative(pill.locator("span:has(> svg)"));
}

async function expectAskCard(scope: Locator, seeded: Seeded, side: Side): Promise<Locator> {
  const card = scope.locator(`[data-ask-card="${seeded.asks[side].id}"]`);
  await expect(card).toHaveRole("article");
  await expect(card).toHaveAccessibleName("Urgency: High");
  const word = listForm(card.locator("[data-ask-card-head]"), "urgency", "head");
  await expect(word).toHaveAttribute("data-ask-urgency", "high");
  await expectExposed(word, [`- 'img "Urgency: High"': High`]);
  await expect(listForm(card, "urgency", "notch")).toHaveCount(0);
  return card;
}

async function expectRecordRead(record: Locator, seeded: SeededRecord): Promise<void> {
  await expect(record).toHaveCount(1);
  await expect(record).toBeVisible();
  await expect(record).toHaveRole("article");
  await expect(record).toContainText(seeded.ask.question);
  const header = record.locator("[data-ask-header]");
  await expect(header).toHaveAttribute("data-ask-state", seeded.state);
  await expect(header).toHaveAttribute("data-ask-urgency", seeded.urgency);
}

async function expectRecordHeadNamesNoUrgency(
  card: Locator,
  record: Locator,
  seeded: SeededRecord,
  clock: number,
  age: "long" | "short",
  strip?: Locator
): Promise<void> {
  await expectRecordRead(record, seeded);
  await expectAge(
    listForm(
      record.locator("xpath=..").locator("[data-ask-byline] [data-byline-time]"),
      "age",
      "relative"
    ),
    seeded.ask.created_at,
    expectedAgeWords(seeded.ask.created_at, clock, age),
    true
  );
  const head = card.locator("[data-ask-card-head]");
  if (seeded.state === "answered") {
    await expect(
      head.locator("[data-ask-state]"),
      "the head names no end word while the card shows the answer"
    ).toHaveCount(0);
  } else {
    await expect(head.locator("[data-ask-state]"), "the head names the ask's state").toBeVisible();
  }
  await expect(
    listForm(head, "urgency", "head"),
    "a completed ask's head names no urgency"
  ).toHaveCount(0);
  await expect(
    card.locator(`xpath=descendant-or-self::*[@data-ask-card="${seeded.ask.id}"]`).first(),
    "the card keeps the urgency in its name"
  ).toHaveAttribute("aria-label", `Urgency: ${URGENCY_WORDS[seeded.urgency]}`);
  await expect(listForm(card, "urgency", "notch")).toHaveCount(0);
  if (strip !== undefined) await expect(listForm(strip, "urgency", "notch")).toHaveCount(0);
}

async function expectRecordNotch(record: Locator, seeded: SeededRecord): Promise<void> {
  await expectRecordRead(record, seeded);
  const notch = listForm(record, "urgency", "notch");
  await expect(notch).toHaveCount(1);
  await expect(notch).toHaveAttribute("data-ask-urgency-notch", "");
  await expect(notch).toHaveText(URGENCY_WORDS[seeded.urgency]);
  await expectDecorative(notch);
  await expect
    .poll(() =>
      notch.evaluate((mark) => {
        const frame = mark.closest("[data-ask-record]")?.getBoundingClientRect();
        const bounds = mark.getBoundingClientRect();
        return frame !== undefined && bounds.top < frame.top && bounds.bottom > frame.top;
      })
    )
    .toBe(true);
}

async function expectAskHeaderAge(
  card: Locator,
  seeded: Seeded,
  side: Side,
  form: "long" | "short"
): Promise<void> {
  const at = seeded.asks[side].created_at;
  await expectAge(
    listForm(card.locator("[data-ask-byline] [data-byline-time]"), "age", "relative"),
    at,
    expectedAgeWords(at, seeded.clock, form),
    true
  );
}

async function openIssuesTab(page: Page): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await page.getByRole("button", { exact: true, name: "Columns" }).click();
  const columns = page.getByRole("dialog", { name: "Columns" });
  await columns.getByText("Updated", { exact: true }).click();
  await expect(columns.getByRole("checkbox", { exact: true, name: "Updated" })).toBeChecked();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("columnheader", { name: /^Updated/ })).toBeVisible();
  await expect(page.getByRole("columnheader", { name: /^Created(?! by)/ })).toBeVisible();
}

async function openBoard(page: Page): Promise<Locator> {
  await page.goto("/projects/CORE");
  await page.getByRole("button", { exact: true, name: "Board" }).click();
  const board = page.getByRole("region", { name: "Project board" });
  await expect(board).toBeVisible();
  return board;
}

async function openBoardCard(board: Locator, side: Side, key: string): Promise<Locator> {
  const column = board.getByRole("region", { exact: true, name: STATUS[side].words });
  await column.scrollIntoViewIfNeeded();
  return column.locator(`[data-list-part="issue-card"][data-board-card="${key}"]`);
}

function inboxListFrame(scope: Locator | Page): Locator {
  return inboxList(scope).and(scope.locator('[data-list-part="list-frame"]'));
}

async function openDrawer(page: Page): Promise<Locator> {
  await page.goto("/agents");
  await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
  await openInboxDrawer(page);
  return drawer(page);
}

function rowFrame(scope: Locator, id: string): Locator {
  return scope.locator(`[data-list-part="inbox-row-frame"][data-inbox-row="${id}"]`);
}

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the Issues tab.
test("Issues tab draws the status, priority, holder, labels and both ages of an own and an inherited row from the list parts @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await openIssuesTab(page);
    for (const side of SIDES) {
      const issue = seeded.issues[side];
      const row = page.locator(`[data-list-part="issue-row"][data-issue-row="${issue.key}"]`);
      await expectStatusPill(row, STATUS[side].words);
      await expectPriorityControl(row, seeded, side);
      await expectHolderChip(row, seeded, side);
      await expectLabelsGroup(row, side);
      const ages = listForm(row, "age", "relative");
      await expect(ages).toHaveCount(3);
      for (const [index, at] of [issue.created_at, issue.updated_at].entries()) {
        await expectAge(ages.nth(index + 1), at, expectedAgeWords(at, seeded.clock, "long"), true);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the whole board.
test("Board column heads draw each full column's status pill, its rings icon hidden, and the rails draw Icebox and Done @phone", async ({
  browser,
}) => {
  await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice);
    const board = await openBoard(page);
    await expect(board.getByTestId("board-column-header")).toHaveCount(FULL_COLUMNS.length);
    await expect(board.getByTestId("board-column-rail")).toHaveCount(RAILS.length);
    for (const [status, words] of FULL_COLUMNS) {
      await expectStatusPill(
        board.locator(`[data-board-column="${status}"] [data-testid="board-column-header"]`),
        words
      );
    }
    for (const [status, words] of RAILS) {
      await expectExposed(
        listForm(board.locator(`[data-board-column="${status}"]`), "status", "rail"),
        [`- text: ${words}`]
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads four pages.
test("The tables, the board and the Inbox's rows draw the card's corner, and the lanes' headings and an issue's status their words as typed", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const corners = async (boxes: Locator) => {
      await expect(boxes.first()).toBeVisible();
      expect(
        await boxes.evaluateAll((all) => [
          ...new Set(all.map((box) => getComputedStyle(box).borderRadius)),
        ])
      ).toEqual(["8px"]);
    };
    await openIssuesTab(page);
    await corners(page.getByTestId("issues-table-scroll"));

    const board = await openBoard(page);
    await corners(board.locator('[data-list-part="issue-card"]'));
    await corners(board.getByTestId("board-column-header"));
    await corners(board.getByText("Nothing here"));
    await page.getByRole("button", { name: "Show lanes" }).click();
    await expect(page.getByRole("region", { name: "P0 lane" })).toBeVisible();
    expect(
      await designFindings(page, 'section[aria-label$=" lane"] > h2', "type"),
      "the lanes' headings"
    ).toEqual([]);

    await page.goto(`/issues/${seeded.issues.own.key}`);
    const status = page.locator('[data-list-form="select-pill"] button');
    await expect(status).toHaveText("In progress");
    await expect(status, "the issue's status").toHaveCSS("letter-spacing", "normal");
    await expect(status.locator('svg[data-status-glyph="in_progress"]')).toBeVisible();
    expect(
      await designFindings(page, '[data-list-part="status"]', "type"),
      "the issue's status"
    ).toEqual([]);

    await page.goto("/");
    await corners(page.locator('[data-list-part="inbox-row-frame"]'));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the board's two cards.
test("Board cards draw own and inherited priority, the holder and the labels from the list parts @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const board = await openBoard(page);
    for (const side of SIDES) {
      const card = await openBoardCard(board, side, seeded.issues[side].key);
      await expectPriorityControl(card, seeded, side);
      await expectHolderChip(card, seeded, side);
      await expectLabelsGroup(card, side);
      await expect(listForm(card, "age", "relative")).toHaveCount(1);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the Inbox page's list.
test("Inbox short ask rows draw the priority tag, the urgency badge and one compact native time @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await page.goto("/");
    const list = inboxListFrame(page);
    for (const side of SIDES) {
      const ask = seeded.asks[side];
      const row = rowFrame(list, ask.id);
      await expectPriorityTag(row, seeded, side);
      await expectExposed(listForm(row, "urgency", "badge"), ["- text: High"]);
      await expect(row.locator("time")).toHaveCount(1);
      await expectAge(
        listForm(row, "age", "compact"),
        ask.created_at,
        expectedAgeWords(ask.created_at, seeded.clock, "compact"),
        false
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds an inherited priority on an Inbox row, then uses both tooltip triggers.
test("the Inbox priority tooltip dismisses without moving focus from its tag", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await page.goto("/");
    const row = rowFrame(inboxListFrame(page), seeded.asks.inherits.id);
    const tag = listForm(row, "priority", "tag");
    const words = inheritedWords(seeded);
    const tooltip = page.getByRole("tooltip").filter({ hasText: words });
    await expect(tag).toHaveAccessibleName(words);
    await page.keyboard.press("Tab");
    await tag.focus();
    await expect(tooltip).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(tooltip).toHaveCount(0);
    await expect(tag).toBeFocused();

    await tag.hover();
    await expect(tooltip).toBeVisible();
    const tagBox = await tag.boundingBox();
    const tooltipBox = await tooltip.boundingBox();
    if (tagBox === null || tooltipBox === null) throw new Error("the tooltip or tag is not drawn");
    const below = tooltipBox.y > tagBox.y;
    const gapTop = below ? tagBox.y + tagBox.height : tooltipBox.y + tooltipBox.height;
    const gapBottom = below ? tooltipBox.y : tagBox.y;
    expect(gapBottom).toBeGreaterThan(gapTop);
    await page.mouse.move(tagBox.x + tagBox.width / 2, (gapTop + gapBottom) / 2);
    await page.clock.runFor(300);
    await expect(tooltip).toBeVisible();
    await tooltip.hover();
    await expect(tooltip).toBeVisible();
    await page.mouse.move(0, 0);
    await expect(tooltip).toHaveCount(0);
    await expect(tag).toBeFocused();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the Inbox page's list.
test("Inbox short thread rows draw the priority tag and one relative native time @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await page.goto("/");
    const list = inboxListFrame(page);
    for (const side of SIDES) {
      const { reply, root } = seeded.threads[side];
      const row = rowFrame(list, replyRowId(root.id));
      await expectPriorityTag(row, seeded, side);
      await expect(listForm(row, "urgency", "badge")).toHaveCount(0);
      await expect(row.locator("time")).toHaveCount(1);
      await expectAge(
        listForm(row, "age", "relative"),
        reply.created_at,
        expectedAgeWords(reply.created_at, seeded.clock, "long"),
        true
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then opens the Inbox drawer.
test("Inbox drawer ask cards draw the priority control, the urgency word in the head, and the ask header's age @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const inbox = await openDrawer(page);
    for (const side of SIDES) {
      const row = rowFrame(inboxListFrame(inbox), seeded.asks[side].id);
      await expectPriorityControl(row, seeded, side, "design");
      const card = await expectAskCard(row, seeded, side);
      await expectAskHeaderAge(card, seeded, side, "short");
      await expect(row.locator("time")).toHaveCount(1);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then opens the Inbox drawer.
test("Inbox drawer thread cards draw the priority tag and the relative ages @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const inbox = await openDrawer(page);
    for (const side of SIDES) {
      const { reply, root } = seeded.threads[side];
      const card = rowFrame(inboxListFrame(inbox), replyRowId(root.id)).locator(
        "[data-inbox-thread-card]"
      );
      await expectPriorityControl(card, seeded, side, "design");
      const ages = listForm(card, "age", "relative");
      await expect(ages).toHaveCount(3);
      for (const [index, at] of [reply.created_at, root.created_at, reply.created_at].entries()) {
        await expectAge(ages.nth(index), at, expectedAgeWords(at, seeded.clock, "long"), true);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then opens each ask in the Inbox.
test("Inbox reading pane and phone reading view draw each ask's priority control, urgency and header age @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const split = hasReadingPane(page);
    if (split) await page.setViewportSize({ ...DESKTOP, width: 1024 });
    await page.goto("/");
    for (const side of SIDES) {
      const id = seeded.asks[side].id;
      await selectRow(page, id);
      const card = await expectAskCard(inboxPane(page), seeded, side);
      await expectAskHeaderAge(card, seeded, side, "short");
      if (split) {
        await page.setViewportSize({ ...DESKTOP, width: 1920 });
        await expectAskHeaderAge(card, seeded, side, "long");
        await page.setViewportSize({ ...DESKTOP, width: 1024 });
      } else {
        await expect(listForm(readingView(page), "urgency", "notch")).toHaveCount(0);
      }
      await expectPriorityControl(await headControls(page), seeded, side, "design");
      await expect(listForm(inboxPane(page), "urgency", "badge")).toHaveCount(0);
      if (isPhone(page)) await backToList(page);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds four completed ask threads, then reads their records in the Inbox drawer.
test("Inbox drawer completed high and blocking ask cards name no urgency in the head band, keep it in the card's name, and draw no notch @phone", async ({
  browser,
}) => {
  const seeded = await seedRecords();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await holdReadMarks(page);
    const inbox = await openDrawer(page);
    for (const record of seeded.records) {
      const row = rowFrame(inboxListFrame(inbox), replyRowId(record.ask.id));
      await expect(row).toHaveCount(1);
      const card = row.locator("[data-inbox-thread-card]");
      await expectRecordHeadNamesNoUrgency(
        card,
        card.locator(`[data-ask-record="${record.ask.id}"]`),
        record,
        seeded.clock,
        "short"
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds four completed ask threads, then opens each in the Inbox pane or phone view, and the answered ones in Done.
test("Inbox reading pane, phone reading view and Done name no urgency in a completed high and blocking ask's head band, keep it in the card's name, and draw no notch on the card or the strip @phone", async ({
  browser,
}) => {
  const seeded = await seedRecords();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await holdReadMarks(page);
    const age = isPhone(page) ? "short" : "long";
    await page.goto("/");
    for (const record of seeded.records) {
      const id = replyRowId(record.ask.id);
      await expect(rowFrame(inboxListFrame(page), id)).toHaveCount(1);
      await selectRow(page, id);
      const card = inboxPane(page).locator(
        `[data-inbox-thread="${record.ask.id}"] [data-ask-card="${record.ask.id}"]`
      );
      const strip = isPhone(page)
        ? readingViewOf(page, id).locator("[data-inbox-reading-bar]")
        : undefined;
      if (strip !== undefined) await expect(strip).toBeVisible();
      await expectRecordHeadNamesNoUrgency(
        card,
        card.locator(`[data-ask-record="${record.ask.id}"]`),
        record,
        seeded.clock,
        age,
        strip
      );
    }
    for (const record of seeded.records.filter(({ state }) => state === "answered")) {
      await openAnswered(page, record.ask.id);
      const card = inboxPane(page).locator(`[data-ask-card="${record.ask.id}"]`);
      await expectRecordHeadNamesNoUrgency(
        card,
        card.locator(`[data-ask-record="${record.ask.id}"]`),
        record,
        seeded.clock,
        age,
        isPhone(page) ? readingView(page).locator("[data-inbox-reading-bar]") : undefined
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds four completed ask threads, then reads their records on the issue's conversation.
test("The issue page's conversation draws a completed high and blocking ask record's decorative urgency notch above the record's own frame @phone", async ({
  browser,
}) => {
  const seeded = await seedRecords();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await page.goto(`/issues/${seeded.records[0]?.ask.issue_key}/conversation`);
    for (const record of seeded.records) {
      const turn = page.locator(`[data-turn="ask:${record.ask.id}"]`);
      await turn.scrollIntoViewIfNeeded();
      await expectRecordNotch(turn.locator(`[data-ask-record="${record.ask.id}"]`), record);
      await expect(turn.locator("[data-ask-card-head]")).toHaveCount(0);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads four views.
test("Every view marks its control row and its rows with their list parts @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice);
    const controls = controlRow(page).and(page.locator('[data-list-part="controls"]'));
    await openIssuesTab(page);
    await expect(controls).toHaveCount(1);
    await expect(
      control(page, CONTROL.dataTable).and(page.locator('[data-list-part="list-frame"]'))
    ).toHaveCount(1);
    for (const side of SIDES) {
      await expect(
        page.locator(`[data-list-part="issue-row"][data-issue-row="${seeded.issues[side].key}"]`)
      ).toHaveCount(1);
    }

    const board = await openBoard(page);
    await expect(controls).toHaveCount(1);
    for (const side of SIDES) {
      await expect(await openBoardCard(board, side, seeded.issues[side].key)).toHaveCount(1);
    }

    await page.goto("/");
    const list = inboxListFrame(page);
    await expect(controls).toHaveCount(1);
    for (const side of SIDES) {
      await expect(rowFrame(list, seeded.asks[side].id)).toHaveCount(1);
      await expect(rowFrame(list, replyRowId(seeded.threads[side].root.id))).toHaveCount(1);
    }

    const inbox = await openDrawer(page);
    await expect(controlRow(inbox).and(inbox.locator('[data-list-part="controls"]'))).toHaveCount(
      1
    );
    const drawerList = inboxListFrame(inbox);
    for (const side of SIDES) {
      await expect(rowFrame(drawerList, seeded.asks[side].id)).toHaveCount(1);
      await expect(rowFrame(drawerList, replyRowId(seeded.threads[side].root.id))).toHaveCount(1);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then waits on a live priority change.
test("Inbox drawer holds an editing card and keeps its answer field mounted after release @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice);
    const inbox = await openDrawer(page);
    const row = rowFrame(inboxListFrame(inbox), seeded.asks.own.id);
    await expect(inbox.locator('[data-inbox-row][data-inbox-group="P0"]')).toHaveCount(2);
    await expect(inbox.locator('[data-inbox-row][data-inbox-group="P1"]')).toHaveCount(2);
    await expect(row).toHaveAttribute("data-inbox-group", "P1");

    const card = row.locator(`[data-ask-card="${seeded.asks.own.id}"]`);
    const ship = card.getByRole("radio", { exact: true, name: "Ship" });
    const answer = card.getByRole("textbox", { name: "Your answer" });
    await ship.check();
    await answer.click();
    await answer.fill("Ship after the audit");
    await expect(answer).toBeFocused();
    const originalAnswer = await answer.elementHandle();
    if (originalAnswer === null) {
      throw new Error("the editing card has no answer field");
    }

    await patchIssue(seeded.issues.own.key, { priority: 0 }, { login: "bob" });
    await expect(
      listForm(row, "priority", "design").locator("[data-issue-priority]")
    ).toHaveAccessibleName(`Priority level of ${seeded.issues.own.key} P0`);
    await expect(row).toHaveAttribute("data-inbox-group", "P1");
    await expect(answer).toHaveValue("Ship after the audit");
    await expect(ship).toBeChecked();
    await expect(answer).toBeFocused();
    expect(await originalAnswer.evaluate((node) => node.isConnected)).toBe(true);

    await page.mouse.move(0, 0);
    await inbox.getByRole("button", { exact: true, name: "Close" }).focus();
    await expect(row).toHaveAttribute("data-inbox-group", "P0");
    expect(await originalAnswer.evaluate((node) => node.isConnected)).toBe(true);
    await expect(answer).toHaveValue("Ship after the audit");
    await expect(ship).toBeChecked();
  } finally {
    await alice.close();
  }
});

test("a suspended popup leaves inherited priority Escape available", async ({ browser }) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice);
    const checkEscape = await holdTooltip(page);
    await page.goto("/");
    const row = rowFrame(inboxListFrame(page), seeded.asks.inherits.id);
    const tag = listForm(row, "priority", "tag");
    await expect(tag).toHaveAccessibleName(inheritedWords(seeded));
    await page.keyboard.press("Tab");
    await tag.focus();
    await tag.hover();
    await checkEscape(tag, row);
    await page.mouse.move(0, 0);
    await tag.focus();
    await tag.hover();
    const tooltip = page.getByRole("tooltip").filter({ hasText: inheritedWords(seeded) });
    await expect(tooltip).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(tooltip).toHaveCount(0);
    await expect(tag).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(row).toBeFocused();
  } finally {
    await alice.close();
  }
});

test("Escape reaches the focused row while a hovered priority's tooltip loads", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const popup = await holdTooltipRequest(page);
    await page.goto("/");
    const row = rowFrame(inboxListFrame(page), seeded.asks.inherits.id);
    const tag = listForm(row, "priority", "tag");
    await expect(tag).toHaveAccessibleName(inheritedWords(seeded));
    await row.focus();
    await tag.hover();
    await popup.held;
    await page.clock.runFor(300);
    await expect(row).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(row, "Escape clears the focused row").not.toBeFocused();
    popup.release();
    await page.evaluate((src) => import(src), await popup.finished);
    await page.clock.runFor(1_000);
    await expect(page.getByRole("tooltip")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a priority's tooltip that cannot load leaves the page and its keys as they were", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    let loads = 0;
    page.on("load", () => {
      loads++;
    });
    await page.addInitScript(() => {
      window.addEventListener("vite:preloadError", () => {
        document.documentElement.setAttribute("data-reload-asked", "true");
      });
    });
    const popup = await failTooltip(page);
    await page.goto("/");
    const row = rowFrame(inboxListFrame(page), seeded.asks.inherits.id);
    const tag = listForm(row, "priority", "tag");
    await expect(tag).toHaveAccessibleName(inheritedWords(seeded));
    await page.keyboard.press("Tab");
    await tag.focus();
    await page.evaluate((src) => import(src).catch(() => undefined), await popup.failed);
    await page.clock.runFor(1_000);
    await expect(tag).toBeFocused();
    await expect(page.getByRole("tooltip")).toHaveCount(0);
    expect(await missingDescriptions(tag), "unresolved descriptions after a failed load").toEqual(
      []
    );
    await page.keyboard.press("Escape");
    await expect(row).toBeFocused();
    await expect(page.locator("html")).not.toHaveAttribute("data-reload-asked");
    expect(loads, "page loads").toBe(1);
  } finally {
    await alice.close();
  }
});
