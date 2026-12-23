/** @stack real
 *  Every header it reads is in a state the server derives from the row's own seeded writes - the
 *  agent's turn the reader's reply hands back, and a decision block's ask indexed out of the spec
 *  and answered on an issue the row closes - and the margin card's and the decision block's
 *  headers are drawn inside the live document, whose Yjs socket no recording replays. */
import { devices, expect, type Locator, test } from "@playwright/test";

import { type FakeSession, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import {
  drawnField,
  expectNarrowCard,
  firstLine,
  lastLine,
  readAtHostWidth,
} from "./ask-header-reader";
import {
  ANSWERED_BLOCK,
  ASK_BODY_WIDE,
  asker,
  CARD_HEADER,
  planner,
  resetToPlanner,
  seedAnsweredBlock,
} from "./ask-header-rows";
import { documentEditor, marginCard } from "./editor";
import { askCard, headControls, inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { sessionIds } from "./session-ids";
import { asUser } from "./users";

test.beforeEach(resetToPlanner);

async function blockLayout(header: Locator) {
  const reading = await readAtHostWidth(header, ANSWERED_BLOCK);
  const answered = drawnField(reading, "answered");
  const asked = drawnField(reading, "asked");
  const copy = drawnField(reading, "copy");
  const label = drawnField(reading, "label");
  const time = drawnField(reading, "time");
  const { head } = reading;
  return {
    answeredAfterCopy: answered.lines.includes(firstLine(label))
      ? answered.span.left >= copy.span.right
      : firstLine(answered) > Math.max(lastLine(copy), lastLine(label)),
    answeredUnderAsked: firstLine(answered) > lastLine(asked),
    askedOnLabelRow: asked.lines.includes(firstLine(label)),
    copyAtRightEnd: Math.abs(head.right - copy.span.right) <= 1,
    copyInsideHeader: copy.span.left >= head.left - 1 && copy.span.right <= head.right + 1,
    copyOnLabelRow: copy.lines.includes(firstLine(label)),
    failures: reading.failures,
    height: Math.round(head.bottom - head.top),
    rows: reading.lines,
    timeClearOfCopy:
      !time.lines.some((line) => copy.lines.includes(line)) ||
      time.span.right <= copy.span.left + 1,
    timeInsideHeader: time.span.right <= head.right + 1,
  };
}

const BLOCK_HEADER_DRAWN = {
  copyInsideHeader: true,
  copyOnLabelRow: true,
  failures: [],
  timeClearOfCopy: true,
  timeInsideHeader: true,
} as const;

const BLOCK_HEADER_LINE = {
  ...BLOCK_HEADER_DRAWN,
  answeredAfterCopy: true,
  askedOnLabelRow: true,
} as const;

const BLOCK_HEADER_ROWS = {
  ...BLOCK_HEADER_DRAWN,
  answeredUnderAsked: true,
  askedOnLabelRow: false,
  copyAtRightEnd: true,
} as const;

const BLOCK_HEADER_AT: Readonly<Record<number, Record<string, unknown>>> = {
  390: { ...BLOCK_HEADER_ROWS, rows: 3 },
  768: { ...BLOCK_HEADER_LINE, height: 68, rows: 2 },
  1024: { ...BLOCK_HEADER_LINE, height: 44, rows: 1 },
  1280: { ...BLOCK_HEADER_ROWS, height: 80, rows: 3 },
};

test("a read-only decision block's header is one wrapping row where its line fits and rows of their own where it does not, as tall as main's from 768 to 1280 px @phone", async ({
  browser,
}) => {
  const { answeredAt, issue } = await seedAnsweredBlock();
  await patchIssue(issue.key, { status: "done" });
  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(answeredAt);
    await page.goto(`/issues/${issue.key}`);
    const header = documentEditor(page).locator(
      '[data-dispatch-ask-block="decide"] header[data-ask-header]'
    );
    await expect(header.locator("[data-dispatch-ask-answered]")).toBeVisible();
    await expect(header.locator("time")).toHaveText(["just now", "just now"]);
    const viewport = page.viewportSize();
    if (viewport === null) throw new Error("the page has no viewport");
    const widths = viewport.width < 768 ? [viewport.width] : [1280, 1024, 768, 390];
    for (const width of widths) {
      const expected = BLOCK_HEADER_AT[width];
      if (expected === undefined) throw new Error(`no layout is written down for ${width} px`);
      await page.setViewportSize({ height: viewport.height, width });
      await expect
        .poll(() => blockLayout(header), {
          message: `the block header's rows at ${width} px`,
        })
        .toMatchObject(expected);
    }
    await expect(header.locator("[data-dispatch-ask-asked] > [title]")).toHaveAttribute(
      "title",
      new RegExp(`^${planner.title} · `)
    );
  } finally {
    await alice.close();
  }
});

test("a closed issue's answered block in the narrowest reading pane draws its time clear of its copy control, and the control inside its header", async ({
  browser,
}) => {
  const { blockAsk, issue } = await seedAnsweredBlock();
  await createComment(issue.key, { ask_id: blockAsk.id, body: "Left it is." }, asker);
  await patchIssue(issue.key, { status: "done" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto("/");
    const row = page.locator(`[data-inbox-row="${replyRowId(blockAsk.id)}"]`);
    await row.locator("time").first().click();
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
    const divider = page.getByTestId("inbox-pane-divider");
    await expect(divider).toBeVisible();
    // The wait above drew the divider, and a drawn element has a box.
    const line = await divider.boundingBox();
    if (line === null) throw new Error("the Inbox draws no pane divider");
    const y = line.y + line.height / 2;
    await page.mouse.move(line.x + line.width / 2, y);
    await page.mouse.down();
    await page.mouse.move(1279, y, { steps: 5 });
    await page.mouse.up();
    await expect(divider).toHaveAttribute("aria-valuenow", "30");
    const header = inboxPane(page).locator(
      '[data-dispatch-ask-block="decide"] header[data-ask-header]'
    );
    await expect(header.locator("[data-dispatch-ask-answered]")).toBeVisible();
    await expect
      .poll(() => blockLayout(header), {
        message: "the block header in the narrowest reading pane",
      })
      .toMatchObject(BLOCK_HEADER_ROWS);
  } finally {
    await alice.close();
  }
});

const shortPlanner: FakeSession = { ...planner, title: "Planner" };

const ledger: FakeSession = {
  ...planner,
  dir: "/workspaces/ledger",
  session_id: sessionIds.tester,
};

async function seedTurns() {
  await setLiveSessions([shortPlanner, ledger]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start.\n",
    title: "Copy control",
  });
  const yours = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "replays the ledger" },
      question: "Does a cold start replay the ledger?",
    },
    asker
  );
  const theirs = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "cold start" },
      question: "Which mirror keeps the budget?",
    },
    asSession(ledger)
  );
  await createComment(issue.key, { ask_id: theirs.id, body: "Which mirror do you mean?" });
  await expect
    .poll(() => getAsk(theirs.id), { intervals: [50, 50, 100, 200, 500] })
    .toMatchObject({ ask: { waiting_on: "agent" } });
  return {
    issue,
    turns: [
      { ask: yours, asker: shortPlanner, name: "the reader's turn", turn: null },
      {
        ask: theirs,
        asker: ledger,
        name: `${ledger.title}'s turn`,
        turn: `Waiting on ${ledger.title}`,
      },
    ],
  };
}

async function expectTurnLine(
  card: Locator,
  { ask, name, turn }: { ask: { id: string }; name: string; turn: string | null }
): Promise<void> {
  const line = card.getByTestId(`turn-${ask.id}`);
  if (turn !== null) {
    await expect(line, `${name}: the card's turn line`).toContainText(turn);
    return;
  }
  await expect(card.locator("[data-ask-header]").first()).toBeVisible();
  await expect(line, `${name}: the card draws a turn line on the reader's own turn`).toHaveCount(0);
}

async function cardLine(card: Locator, name: string) {
  await expect(card.locator("[data-ask-header] [data-copy-ref] button")).toBeVisible();
  const viewport = card.page().viewportSize();
  if (viewport === null) throw new Error("the page has no viewport");
  const reading = await readAtHostWidth(card.locator("[data-ask-header]").first(), {
    ...CARD_HEADER,
    fields: { ...CARD_HEADER.fields, name: `[data-ask-card-asked] [title="${name}"]` },
  });
  const copy = drawnField(reading, "copy");
  const label = drawnField(reading, "label");
  const asker = drawnField(reading, "name");
  if (reading.row === null) {
    throw new Error(`the card draws no first line's end: ${reading.failures.join("; ")}`);
  }
  if (reading.width < ASK_BODY_WIDE) {
    expectNarrowCard(reading, name);
  }
  return {
    askerWhole: asker.drawn >= asker.whole - 0.5,
    body: reading.width,
    copyOnLabelLine: copy.lines.includes(firstLine(label)),
    failures: reading.failures,
    viewport: viewport.width,
  };
}

test("the Inbox card's copy control is on the label's line at the end of its first line, whoever's turn it is", async ({
  browser,
}) => {
  const { turns } = await seedTurns();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    for (const entry of turns) {
      const { ask, asker: author, name } = entry;
      const card = await askCard(page, ask.id);
      await expectTurnLine(card, entry);
      const line = await cardLine(card, `${author.title} · ${author.session_id}`);
      expect(line.failures, `${name}: the Inbox card's header at its own width`).toEqual([]);
      expect(line.copyOnLabelLine, `${name}: the copy control is on the label's line`).toBe(true);
    }
  } finally {
    await alice.close();
  }
});

test("the margin card's copy control is on the label's line, above the question's words, whoever's turn it is", async ({
  browser,
}) => {
  const { issue, turns } = await seedTurns();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    for (const entry of turns) {
      const { ask, asker: author, name } = entry;
      const card = marginCard(page, ask.id);
      await expectTurnLine(card, entry);
      const line = await cardLine(card, `${author.title} · ${author.session_id}`);
      expect(line.failures, `${name}: the margin card's header at its own width`).toEqual([]);
      expect(line.viewport, `${name}: the viewport is md or wider`).toBeGreaterThanOrEqual(768);
      expect(line.body, `${name}: the margin card's body is under 32rem`).toBeLessThan(
        ASK_BODY_WIDE
      );
      expect(line.copyOnLabelLine, `${name}: the copy control is on the label's line`).toBe(true);
    }
  } finally {
    await alice.close();
  }
});

async function textBox(field: Locator): Promise<{ content: number; line: number }> {
  return field.evaluate((box) => {
    const style = getComputedStyle(box);
    const edges = ["borderTopWidth", "borderBottomWidth", "paddingTop", "paddingBottom"] as const;
    const around = edges.reduce((sum, edge) => sum + Number.parseFloat(style[edge]), 0);
    return {
      content: box.getBoundingClientRect().height - around,
      line: Number.parseFloat(style.lineHeight),
    };
  });
}

test("on a phone the Inbox card's copy control is on the label's line above the question's words, the asker's name is drawn whole and the answer box is two lines tall, whoever's turn it is @phone", async ({
  browser,
}) => {
  const { turns } = await seedTurns();
  const alice = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await alice.newPage();
    await page.goto("/");
    for (const entry of turns) {
      const { ask, asker: author, name } = entry;
      const card = await askCard(page, ask.id);
      await expectTurnLine(card, entry);
      const title = `${author.title} · ${author.session_id}`;
      const line = await cardLine(card, title);
      expect(line.failures, `${name}: the phone card's header at its own width`).toEqual([]);
      expect(line.viewport, `${name}: the viewport is under md`).toBeLessThan(768);
      expect(line.body, `${name}: the phone card's body is under 32rem`).toBeLessThan(
        ASK_BODY_WIDE
      );
      expect(line.copyOnLabelLine, `${name}: the copy control is on the label's line`).toBe(true);
      await expect(card.locator(`[data-ask-header] [title="${title}"]`)).toHaveText(author.title);
      if (author === ledger) continue;
      expect(line.askerWhole, `${name}: the asker's name is not cut short`).toBe(true);
    }
    for (const { ask, name } of turns) {
      const box = await textBox((await askCard(page, ask.id)).locator("[data-ask-answer]"));
      expect(box.line, `${name}: the answer box has no line height in px`).toBeGreaterThan(0);
      expect(
        box.content,
        `${name}: the answer box is under two of its lines tall`
      ).toBeGreaterThanOrEqual(2 * box.line - 0.5);
    }
  } finally {
    await alice.close();
  }
});

test("on a phone the empty Request changes reason box and the empty answer box are each two of their lines tall @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
  const requested = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, asker));
  const question = await createAsk(
    issue.key,
    { question: "Does a cold start replay the ledger?" },
    asker
  );
  const alice = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const answer = await textBox((await askCard(page, question.id)).locator("[data-ask-answer]"));
    await selectRow(page, requested.ask.id);
    await (await headControls(page))
      .getByRole("button", { exact: true, name: "Request changes" })
      .click();
    const reason = await textBox(
      page.getByRole("dialog", { name: "Request changes" }).getByLabel("Reason")
    );
    for (const [name, box] of [
      ["the answer box", answer],
      ["the reason box", reason],
    ] as const) {
      expect(box.line, `${name} has no line height in px`).toBeGreaterThan(0);
      expect(box.content, `${name} is under two of its lines tall`).toBeGreaterThanOrEqual(
        2 * box.line - 0.5
      );
    }
  } finally {
    await alice.close();
  }
});
