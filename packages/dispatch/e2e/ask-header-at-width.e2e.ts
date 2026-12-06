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
} from "./api";
import { drawnField, firstLine, lastLine, readAtHostWidth } from "./ask-header-reader";
import {
  ANSWERED_BLOCK,
  ASK_BODY_WIDE,
  asker,
  CARD_BYLINE,
  CARD_HEAD,
  CARD_INSET,
  cardBodyWidths,
  planner,
  resetToPlanner,
  seedAnsweredBlock,
} from "./ask-header-rows";
import { documentEditor, marginCard } from "./editor";
import { askCard, inboxPane } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { marginSection } from "./issue-page-h";
import { sessionIds } from "./session-ids";
import { asUser } from "./users";

/**
 * Ask headers read at the one width a reader meets each at, beside
 * `e2e/ask-header-sweep.e2e.ts`, which sweeps each header through its own widths. The header rows
 * read through the same reader (`readHeader`, `e2e/ask-header-reader.ts`, which holds what every
 * header row of both files reads with and no row) a sweep reads each of its widths with: the Inbox
 * card at 1280 px, the margin card beside a 1280 px document, the Inbox card on an iPhone 13, a
 * closed issue's answered block at 1280, 1024, 768 and 390 px, and that block's own card in the
 * Inbox's narrowest reading pane, where the pane draws the ask as the one card and the block's
 * header is no part of it. Each holds there the seven assertions that file's head names, and what
 * that width draws: the layout the row's width picks, the line each part stands on, and the
 * block's height against `main`'s. The one row that reads no header, "on a phone the empty
 * Request changes reason box and the empty answer box are each two of their lines tall", reads
 * the content height of the empty reason box, which the issue page's sidebar opens, and of the
 * empty answer box in the Inbox, on an iPhone 13, against two of each box's lines. What the rows
 * of both files share is `e2e/ask-header-rows.ts`'s.
 */

test.beforeEach(resetToPlanner);

/** Where a read-only decision block's header puts its parts at the width its host draws it, read
 *  as every sweep reads them: the lines they stand on, whether who asked shares the label's line
 *  or takes one under it, whether "Answered by" follows the header's one control or takes a line
 *  under it, and the header's own height. And what is drawn rather than the boxes around it: a
 *  line too narrow for its parts drew the time past the end of who asked's own box, over that
 *  control, and pushed it past the header's edge.
 *
 *  The header's one control is its "⋯" menu, which holds Copy reference and the session's copy
 *  handles: the design's Part 2, 9.4 gives the menu the copy icon's own place, so the icon no
 *  longer stands beside it (INFRA-6758's architect, 2026-12-03). Each check below is the one it
 *  was, read of that control. */
async function blockLayout(header: Locator) {
  const reading = await readAtHostWidth(header, ANSWERED_BLOCK);
  const answered = drawnField(reading, "answered");
  const asked = drawnField(reading, "asked");
  const more = drawnField(reading, "more");
  const label = drawnField(reading, "label");
  const time = drawnField(reading, "time");
  const { head } = reading;
  return {
    answeredAfterMore: answered.lines.includes(firstLine(label))
      ? answered.span.left >= more.span.right
      : firstLine(answered) > Math.max(lastLine(more), lastLine(label)),
    answeredUnderAsked: firstLine(answered) > lastLine(asked),
    askedOnLabelRow: asked.lines.includes(firstLine(label)),
    failures: reading.failures,
    height: Math.round(head.bottom - head.top),
    moreAtRightEnd: Math.abs(head.right - more.span.right) <= 1,
    moreInsideHeader: more.span.left >= head.left - 1 && more.span.right <= head.right + 1,
    moreOnLabelRow: more.lines.includes(firstLine(label)),
    rows: reading.lines,
    timeClearOfMore:
      !time.lines.some((line) => more.lines.includes(line)) ||
      time.span.right <= more.span.left + 1,
    timeInsideHeader: time.span.right <= head.right + 1,
  };
}

/** What the block header's two layouts hold wherever they are drawn: none of the seven failures,
 *  the time clear of the header's control and both inside the header, the control on the
 *  label's line. */
const BLOCK_HEADER_DRAWN = {
  failures: [],
  moreInsideHeader: true,
  moreOnLabelRow: true,
  timeClearOfMore: true,
  timeInsideHeader: true,
} as const;

/** From `ASK_BLOCK_LINE` of header: one line, who asked on the label's line, "Answered by" after
 *  the header's control or under the line. */
const BLOCK_HEADER_LINE = {
  ...BLOCK_HEADER_DRAWN,
  answeredAfterMore: true,
  askedOnLabelRow: true,
} as const;

/** Below `ASK_BLOCK_LINE` of header: rows, the control at the end of the label's, who asked
 *  under it and "Answered by" under that. */
const BLOCK_HEADER_ROWS = {
  ...BLOCK_HEADER_DRAWN,
  answeredUnderAsked: true,
  askedOnLabelRow: false,
  moreAtRightEnd: true,
} as const;

/**
 * The read-only block's header at each width this row reads it at, for this seed. The rows at
 * 1280, 1024 and 768 px are those of the header with no state label, measured on `main`: this
 * seed, its page clock pinned as this row pins it, counted as this row counts rows, on a build
 * of that tree served by its own harness. There it was 80 px in three rows in the 491 px column
 * 1280 px leaves beside the margin (the urgency and `Decision`; who asked, when and the copy
 * control; who answered), 44 px in one row in the 939 px column at 1024, and 68 px in two in
 * the 683 px column at 768.
 *
 * The heights below are this tree's, each under `main`'s at the same width (`MAIN_BLOCK_HEIGHT`
 * holds it to that): the header's one control is the "⋯" menu now, at the design language's own
 * 28 px rather than the copy control's 44 px touch box, so the rows are shorter while their
 * count is unchanged (the design's Part 2, 9.4; Part 5, 21.2 rule 3; INFRA-6758's architect,
 * 2026-12-03). The row runs with touch on, so the 44 px touch floor applies to every button
 * below 1280 px that is not a design control (`web/src/styles.css`). A label that makes the
 * header taller, or pushes "Answered by" to a row of its own at 1024, fails it. A phone's
 * 305 px header is held to its rows alone: `main` wrapped who asked onto two lines there,
 * 112 px to these rows' 92.
 *
 * The time is the one part of this seed whose width moves, so the row pins it: at 1024 the one
 * row leaves 70 px to spare on `main` and more here, and a time as wide as "5 minutes ago"
 * puts "Answered by" on a row of its own on both. The family the text is drawn in is pinned
 * too: the browser image the suite runs in answers `sans-serif` as DejaVu Sans, as the runner
 * did (`.github/docker/browser.Dockerfile`), and so do the machines these figures were read on.
 */
const BLOCK_HEADER_AT: Readonly<Record<number, Record<string, unknown>>> = {
  390: { ...BLOCK_HEADER_ROWS, rows: 3 },
  768: { ...BLOCK_HEADER_LINE, height: 52, rows: 2 },
  1024: { ...BLOCK_HEADER_LINE, height: 28, rows: 1 },
  1280: { ...BLOCK_HEADER_ROWS, height: 76, rows: 3 },
};

/** What `main` drew at each of those widths, which this header is held under. */
const MAIN_BLOCK_HEIGHT: Readonly<Record<number, number>> = { 768: 68, 1024: 44, 1280: 80 };

test("a read-only decision block's header is one wrapping row where its line fits and rows of their own where it does not, no taller than main's from 768 to 1280 px @phone", async ({
  browser,
}) => {
  const { answeredAt, issue } = await seedAnsweredBlock();
  await patchIssue(issue.key, { status: "done" });
  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    // The page's `Date` is held at the moment the server says the block was answered, its
    // timers left running, so both of the header's times read "just now" however long the row
    // takes, whatever the page's clock says against the server's: the width of each time is
    // part of what the row measures (`BLOCK_HEADER_AT`).
    await page.clock.setFixedTime(answeredAt);
    await page.goto(`/issues/${issue.key}`);
    const header = documentEditor(page).locator(
      '[data-dispatch-ask-block="decide"] header[data-ask-header]'
    );
    await expect(header.locator("[data-dispatch-ask-answered]")).toBeVisible();
    await expect(header.locator("time")).toHaveText(["just now", "just now"]);
    const viewport = page.viewportSize();
    if (viewport === null) throw new Error("the page has no viewport");
    // The header picks its layout by its own width, not the viewport's. A desktop project reads
    // it from 1280 down to a phone's 390 px, a phone project at its own width.
    const widths = viewport.width < 768 ? [viewport.width] : [1280, 1024, 768, 390];
    for (const width of widths) {
      const expected = BLOCK_HEADER_AT[width];
      if (expected === undefined) throw new Error(`no layout is written down for ${width} px`);
      await page.setViewportSize({ height: viewport.height, width });
      // Each width is one reported check of the row, so a run names every width whose layout
      // moved rather than stopping at the first. The poll keeps the height of its last reading,
      // which the check below holds: nothing changes the page between the two.
      let height = Number.NaN;
      await expect.soft
        .poll(
          async () => {
            const layout = await blockLayout(header);
            height = layout.height;
            return layout;
          },
          { message: `the block header's rows at ${width} px` }
        )
        .toMatchObject(expected);
      // And no taller than `main` drew it at that width, which is what the row's name says.
      const main = MAIN_BLOCK_HEIGHT[width];
      if (main !== undefined) {
        expect
          .soft(height, `the block header at ${width} px against main`)
          .toBeLessThanOrEqual(main);
      }
    }
    // A name the row cuts is still there whole, in the tooltip of the part that truncates.
    await expect(header.locator("[data-dispatch-ask-asked] > [title]")).toHaveAttribute(
      "title",
      new RegExp(`^${planner.title} · `)
    );
  } finally {
    await alice.close();
  }
});

test("a closed issue's answered block in the narrowest reading pane draws its card's head and byline whole, with the copy control inside the head", async ({
  browser,
}) => {
  const { blockAsk, issue } = await seedAnsweredBlock();
  // The asker's reply under the reader's answer keeps the ask's thread in the reader's Inbox as
  // a Reply row after the close, and the pane opens a decision block's thread in its document.
  await createComment(issue.key, { ask_id: blockAsk.id, body: "Left it is." }, asker);
  await patchIssue(issue.key, { status: "done" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The pane shows from 1024 px (`SPLIT_WIDTH`); at 1280 px the divider reaches its 480 px floor.
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto("/");
    const row = page.locator(`[data-inbox-row="${replyRowId(blockAsk.id)}"]`);
    await row.locator("time").first().click();
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
    // The reader drags the line between the list and the pane as far right as it goes, where
    // the pane is at its narrowest. The divider measures the list in px now, from 320 px to
    // whatever the window leaves beside the pane's 480 px floor (`PaneDivider`'s
    // `LIST_MIN_WIDTH`, `PANE_MIN_WIDTH`), so the drag's end is the divider's own widest.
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
    // The widest the divider says is its own bound, drawn with it and left where it was by the
    // drag above, which moved the handle rather than the room the list may take.
    const widest = await divider.getAttribute("aria-valuemax");
    if (widest === null) throw new Error("the pane divider says no widest list width");
    await expect(divider).toHaveAttribute("aria-valuenow", widest);
    // The pane draws the block's ask as the one card (`inbox/ReadingPane.tsx`): its frame head
    // carries the kind, the state and the "⋯" menu that holds the copy control, and the byline
    // under it who asked and when (the design's Part 2, 9.2 rows 1 to 4). The block's own
    // header, which drew all of that on `main`, is no part of the pane's card. The narrowest
    // pane is where a header had to draw the time over the copy control and push the control
    // past its own edge; the seven checks of each row say neither happens.
    const card = inboxPane(page).locator(`[data-ask-card="${blockAsk.id}"]`);
    const head = await readAtHostWidth(card.locator("[data-ask-card-head]").first(), CARD_HEAD);
    expect(head.failures, "the card's head in the narrowest reading pane").toEqual([]);
    const byline = await cardLine(card);
    expect(byline.failures, "the card's byline in the narrowest reading pane").toEqual([]);
    await copyControlInMenu(card, "the copy control stands in the head's menu");
  } finally {
    await alice.close();
  }
});

/** The session whose ask the card rows leave waiting on the reader, under a name short enough to
 *  draw whole on a phone's line. */
const shortPlanner: FakeSession = { ...planner, title: "Planner" };

/** The long-titled session whose ask the card rows hand back to it: its name is the turn an
 *  agent holds, the one part of the card's line that gives up width. */
const ledger: FakeSession = {
  ...planner,
  dir: "/workspaces/ledger",
  session_id: sessionIds.tester,
};

/** Two anchored asks on one issue's spec: the short-titled planner's, waiting on the reader, and
 *  the long-titled session's, whose turn the reader's question handed back to it. */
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
      { ask: yours, asker: shortPlanner, turn: "Waiting on you" },
      { ask: theirs, asker: ledger, turn: `Waiting on ${ledger.title}` },
    ],
  };
}

/** An ask card's byline at the width its host draws it, read as every sweep reads it: the width
 *  of its ask body, the one condition that picks its layout (`CARD_BYLINE`: the line above the
 *  question's words at every width, its time in its long form, its parts wrapping under
 *  `ASK_BODY_WIDE`), the viewport's width, which does not pick it and which a row reads
 *  only to say which reader it stands for, and whether the asker's name is drawn whole. The
 *  copy control is no part of this line: it stands in the card's head, inside its "⋯" menu
 *  (the design's Part 2, 9.2 rows 2 and 4), and the row reads it there. */
async function cardLine(card: Locator) {
  const viewport = card.page().viewportSize();
  if (viewport === null) throw new Error("the page has no viewport");
  const reading = await readAtHostWidth(card.locator("[data-ask-byline]").first(), CARD_BYLINE);
  const asker = drawnField(reading, "asker");
  if (reading.row === null) {
    throw new Error(`the card draws no byline: ${reading.failures.join("; ")}`);
  }
  return {
    askerWhole: asker.drawn >= asker.whole - 0.5,
    body: reading.width,
    failures: reading.failures,
    viewport: viewport.width,
  };
}

/** The copy control of `card`, which stands in its head's "⋯" menu: the row opens the menu and
 *  reads the control there, then closes it again. */
async function copyControlInMenu(card: Locator, what: string): Promise<void> {
  const head = card.locator("[data-ask-card-head]").first();
  await head.getByRole("button", { name: /^More/ }).click();
  await expect(head.locator("[data-copy-ref] button"), what).toBeVisible();
  await card.page().keyboard.press("Escape");
}

test("the Inbox card's copy control is in its head's menu and its byline stands above the question, whoever's turn it is", async ({
  browser,
}) => {
  const { turns } = await seedTurns();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    for (const { ask, turn } of turns) {
      const card = await askCard(page, ask.id);
      await expect(card.getByTestId(`turn-${ask.id}`)).toContainText(turn);
      const line = await cardLine(card);
      expect(line.failures, `${turn}: the Inbox card's byline at its own width`).toEqual([]);
      // The reading pane at 1280 px draws an ask body under `ASK_BODY_WIDE`, the byline above
      // the question's words; the copy control stands in the head's "⋯" menu at every width
      // the sweeps read (`ask-header-sweep.e2e.ts`).
      await copyControlInMenu(card, `${turn}: the copy control is in the head's menu`);
    }
  } finally {
    await alice.close();
  }
});

test("the margin card's copy control is in its head's menu and its byline stands above the question's words, whoever's turn it is", async ({
  browser,
}) => {
  const { issue, turns } = await seedTurns();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    for (const { ask, turn } of turns) {
      const card = marginCard(page, ask.id);
      await expect(card.getByTestId(`turn-${ask.id}`)).toContainText(turn);
      const line = await cardLine(card);
      expect(line.failures, `${turn}: the margin card's byline at its own width`).toEqual([]);
      // The margin: an ask body under `ASK_BODY_WIDE`, the byline above the question's words.
      // The viewport check does not pick that layout; it says this row reads the margin as a
      // desktop reader does, at `md` or wider.
      expect(line.viewport, `${turn}: the viewport is md or wider`).toBeGreaterThanOrEqual(768);
      expect(line.body, `${turn}: the margin card's body is under 32rem`).toBeLessThan(
        ASK_BODY_WIDE
      );
      await copyControlInMenu(card, `${turn}: the copy control is in the head's menu`);
    }
  } finally {
    await alice.close();
  }
});

/** The text box `field` as it is drawn before it holds anything: its content box's height, read
 *  from its border box, and its line height, both in px. */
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

test("on a phone the Inbox card's copy control is in its head's menu, the asker's name is drawn whole and the answer box is two lines tall, whoever's turn it is @phone", async ({
  browser,
}) => {
  const { turns } = await seedTurns();
  const alice = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await alice.newPage();
    await page.goto("/");
    for (const { ask, asker: author, turn } of turns) {
      const card = await askCard(page, ask.id);
      await expect(card.getByTestId(`turn-${ask.id}`)).toContainText(turn);
      const line = await cardLine(card);
      expect(line.failures, `${turn}: the phone card's byline at its own width`).toEqual([]);
      // A phone: the byline above the question's words, on one line at the body's width. The
      // viewport check does not pick that layout; it says this row reads the card as a phone
      // does. The byline draws no kind and switches at no width but 32rem, and the card fills
      // the phone's width, its body 12 px inside its frame on each side as its head is
      // (`AskCard`'s `max-md:px-3`; the design's Part 5, 21.2 rule 1): 364 px at 390 px. The
      // row holds it to that width, the card's frame less its two 12 px content edges read from
      // the page, so a body narrowed inside its card fails here.
      expect(line.viewport, `${turn}: the viewport is under md`).toBeLessThan(768);
      const { body, designed } = await cardBodyWidths(card, CARD_INSET.phone);
      expect(
        Math.abs(body - designed),
        `${turn}: the phone card's body is ${body} px, where its frame less its two 12 px content edges is ${designed} px`
      ).toBeLessThanOrEqual(1);
      await copyControlInMenu(card, `${turn}: the copy control is in the head's menu`);
      await expect(card.locator("[data-ask-byline] [data-one-line-name]")).toContainText(
        author.title
      );
      // A name that fits its line is drawn whole. The agent's own title does not fit a phone's
      // line beside the time, so it is cut there, and its tooltip holds it whole.
      if (author === ledger) continue;
      expect(line.askerWhole, `${turn}: the asker's name is not cut short`).toBe(true);
    }
    // The answer box draws two of its lines, its placeholder's two at a phone's width: the touch
    // floor's 44 px (`web/src/styles.css`) is one line, which cut the placeholder mid-line.
    for (const { ask, turn } of turns) {
      const box = await textBox((await askCard(page, ask.id)).locator("[data-ask-answer]"));
      expect(box.line, `${turn}: the answer box has no line height in px`).toBeGreaterThan(0);
      expect(
        box.content,
        `${turn}: the answer box is under two of its lines tall`
      ).toBeGreaterThanOrEqual(2 * box.line - 0.5);
    }
  } finally {
    await alice.close();
  }
});

// The two boxes that grow with their text (`growingField`) are two of their lines tall when empty
// on a phone, in Chromium and in WebKit: the touch floor and `field-sizing: content` would draw the
// reason box, which has no placeholder, one line tall.
test("on a phone the empty Request changes reason box and the empty answer box are each two of their lines tall @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
  // The request the sidebar's Review group draws Approve and Request changes for.
  await requestApproval(issue.primary_artifact_id, {}, asker);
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
    // The Request changes dialog is the issue page's now: its Approve and Request changes stand
    // in the sidebar's Review group (the design's Part 2, 11.2), where the header drew them, and
    // the card in the Inbox answers an open request with its own two controls and no dialog
    // (`ask-body/AskBody.tsx`'s `approvalActions`). Below 761 px the groups stand after the body
    // and nothing folds them away.
    await page.goto(`/issues/${issue.key}`);
    await marginSection(page, "Review")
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
