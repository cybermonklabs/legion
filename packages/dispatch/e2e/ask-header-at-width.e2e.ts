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
import { drawnField, firstLine, lastLine, readAtHostWidth } from "./ask-header-reader";
import {
  ANSWERED_BLOCK,
  ASK_BODY_WIDE,
  asker,
  planner,
  resetToPlanner,
  seedAnsweredBlock,
} from "./ask-header-rows";
import { recordClipboard } from "./clipboard";
import { documentEditor, marginCard } from "./editor";
import { askCard, dragDividerTo, headControls, inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { SPLIT_WIDTH } from "./reading-pane";
import { sessionIds } from "./session-ids";
import { asUser } from "./users";

/**
 * Ask headers read at the one width a reader meets each at, beside
 * `e2e/ask-header-sweep.e2e.ts`, which sweeps each header through its own widths. The header rows
 * read through the same reader (`readHeader`, `e2e/ask-header-geometry.ts`, driven by
 * `e2e/ask-header-reader.ts`, which holds what every header row of both files reads with and no
 * row) a sweep reads each of its widths with: the Inbox card at 1280 px, the margin card beside a
 * 1280 px document, the Inbox card on an iPhone 13, a closed issue's answered block at 1280, 1024,
 * 768 and 390 px, and the same block in the Inbox's narrowest reading pane. Each holds there the
 * shared geometry checks that file's head names.
 * The framed cards read their head, provenance and question or record separately. Copy reference
 * lives in the framed head's More menu; the standalone read-only decision block keeps its own
 * inline control and its measured line and height bounds.
 * The four framed case names keep their original replay selectors despite that control move.
 * The one row that reads no header, "on a phone the empty
 * Request changes reason box and the empty answer box are each two of their lines tall", reads
 * the content height of the empty reason box and of the empty answer box on an iPhone 13, against
 * two of each box's lines. What the rows of both files share is `e2e/ask-header-rows.ts`'s.
 */

test.beforeEach(resetToPlanner);

/** Where a read-only decision block's header puts its parts at the width its host draws it, read
 *  as every sweep reads them: the lines they stand on, whether who asked shares the label's line
 *  or takes one under it, whether "Answered by" follows the copy control or takes a line under
 *  it, and the header's own height. And what is drawn rather than the boxes around it: a line too
 *  narrow for its parts drew the time past the end of who asked's own box, over the copy
 *  control, and pushed the control past the header's edge. */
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

/** What the block header's two layouts hold wherever they are drawn: no shared geometry failure,
 *  the time clear of the copy control and both inside the header, the control on the label's
 *  line. */
const BLOCK_HEADER_DRAWN = {
  copyInsideHeader: true,
  copyOnLabelRow: true,
  failures: [],
  timeClearOfCopy: true,
  timeInsideHeader: true,
} as const;

/** From `ASK_BLOCK_LINE` of header: one line, who asked on the label's line, "Answered by" after
 *  the copy control or under the line. */
const BLOCK_HEADER_LINE = {
  ...BLOCK_HEADER_DRAWN,
  answeredAfterCopy: true,
  askedOnLabelRow: true,
} as const;

/** Below `ASK_BLOCK_LINE` of header: rows, the copy control at the end of the label's, who asked
 *  under it and "Answered by" under that. */
const BLOCK_HEADER_ROWS = {
  ...BLOCK_HEADER_DRAWN,
  answeredUnderAsked: true,
  askedOnLabelRow: false,
  copyAtRightEnd: true,
} as const;

/**
 * The read-only block's header at each width this row reads it at, for this seed. The heights
 * and rows at 1280, 1024 and 768 px are those of the header with no state label, measured on
 * `main`: this seed, its page clock pinned as this row pins it, counted as this row counts rows,
 * on a build of that tree served by its own harness. There it was 80 px in three rows in the
 * 491 px column 1280 px leaves beside the margin (the urgency and `Decision`; who asked, when
 * and the copy control; who answered), 44 px in one row in the 939 px column at 1024, and 68
 * px in two in the 683 px column at 768. The row runs with touch on so the 44 px touch floor
 * applies to every button below 1280 px, including the copy control (`web/src/styles.css`).
 * A label that makes the header taller there, or pushes "Answered by" to a row of its own at
 * 1024, fails it. A phone's 305 px header
 * is held to its rows alone: `main` wrapped who asked onto two lines there, 112 px to these
 * rows' 92.
 *
 * The time is the one part of this seed whose width moves, so the row pins it: at 1024 the one
 * row leaves 70 px to spare on `main` and 7 px here, and a time as wide as "5 minutes ago"
 * puts "Answered by" on a row of its own on both. The family the text is drawn in is pinned
 * too: the browser image the suite runs in answers `sans-serif` as DejaVu Sans, as the runner
 * did (`.github/docker/browser.Dockerfile`), and so do the machines these figures were read on.
 */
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
      await expect
        .poll(() => blockLayout(header), {
          message: `the block header's rows at ${width} px`,
        })
        .toMatchObject(expected);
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

test("a closed issue's answered block in the narrowest reading pane draws its time clear of its copy control, and the control inside its header", async ({
  browser,
}) => {
  const { answeredAt, blockAsk, issue } = await seedAnsweredBlock();
  // The asker's reply under the reader's answer keeps the ask's thread in the reader's Inbox as
  // a Reply row after the close, and the pane opens a decision block's thread in its document.
  await createComment(issue.key, { ask_id: blockAsk.id, body: "Left it is." }, asker);
  await patchIssue(issue.key, { status: "done" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    // The pane is narrowest at the split width, where the list gives way first.
    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    await page.goto("/");
    const row = page.locator(`[data-inbox-row="${replyRowId(blockAsk.id)}"]`);
    await row.locator("time").first().click();
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
    // The reader drags the line between the list and the pane as far right as it goes, where
    // the pane keeps its 480 px (`PANE_MIN_WIDTH` in `useInboxLayout.ts`).
    await dragDividerTo(page, SPLIT_WIDTH - 1);
    const divider = page.getByTestId("inbox-pane-divider");
    await expect(divider).toHaveAttribute(
      "aria-valuenow",
      (await divider.getAttribute("aria-valuemax")) ?? "no largest value"
    );
    const card = inboxPane(page).locator(`[data-ask-card="${blockAsk.id}"]`);
    const record = card.locator(`[data-ask-record="${blockAsk.id}"]`);
    const answer = record.locator("[data-ask-record-row]");
    await expect(answer).toContainText("Answered by alice");
    const answeredTime = answer.locator("time");
    await expect(answeredTime).toBeVisible();
    await expect(answeredTime).toHaveAttribute("datetime", answeredAt);
    const options = record.getByRole("list", { exact: true, name: "Options" });
    await expect(options.getByRole("listitem")).toHaveCount(2);
    await expect(options.getByText("Left", { exact: true })).toBeVisible();
    await expect(options.getByText("Right", { exact: true })).toBeVisible();
    await expect(
      options
        .getByRole("listitem")
        .filter({ has: page.getByText("Left", { exact: true }) })
        .getByRole("img", { exact: true, name: "Selected" })
    ).toBeVisible();
    const link = record.getByRole("link", { exact: true, name: "Open in document" });
    await expect(link).toHaveAttribute("href", `/issues/${issue.key}/spec#b-decide`);
    await expect(
      record
        .getByRole("textbox", { exact: true, name: "Document editor" })
        .getByText("Which way?", { exact: true })
    ).toBeVisible();
    await cardCopyAtWidth(card, {
      author: planner,
      at: blockAsk.created_at,
      body: record,
      copied,
      firstControl: record.getByRole("button", { exact: true, name: "Change answer" }),
      kind: "decision",
      reference: `dispatch://${issue.key}/ask/${blockAsk.id}`,
    });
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
 *  the long-titled session's, whose turn the reader's question handed back to it. Each carries the
 *  name its row's messages call it by, and the words of its turn line: none on the reader's own
 *  turn, since the card says whose turn it is only where the turn is not the reader's. */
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

/** Fails unless `card`, its header drawn, draws the turn line of `ask` that `turn` says: none
 *  where it is null, the reader's own turn, else one that reads `turn`. */
async function expectTurnLine(
  card: Locator,
  { ask, name, turn }: { ask: { id: string }; name: string; turn: string | null }
): Promise<void> {
  const line = card.getByTestId(`turn-${ask.id}`);
  if (turn !== null) {
    await expect(line, `${name}: the card's turn line`).toContainText(turn);
    return;
  }
  await expect(card.locator("[data-ask-card-head]")).toBeVisible();
  await expect(line, `${name}: the card draws a turn line on the reader's own turn`).toHaveCount(0);
}

type CardBox = { x: number; y: number; width: number; height: number };

/** Keep layout comparisons in card coordinates: pressing an off-screen menu may scroll a pane
 *  without moving any of its contents relative to the card. */
async function cardBoxes<Name extends string>(
  card: Locator,
  parts: Readonly<Record<Name, Locator>>
): Promise<Readonly<Record<Name, CardBox>>> {
  const frame = await card.boundingBox();
  if (frame === null) throw new Error("the selected ask card is not drawn");
  const boxes = await Promise.all(
    (Object.keys(parts) as Name[]).map(async (name) => {
      const box = await parts[name].boundingBox();
      if (box === null) throw new Error(`the card does not draw ${name}`);
      return [name, { ...box, x: box.x - frame.x, y: box.y - frame.y }] as const;
    })
  );
  return Object.fromEntries(boxes) as Readonly<Record<Name, CardBox>>;
}

function expectUnmoved(
  before: Readonly<Record<string, CardBox>>,
  after: Readonly<Record<string, CardBox>>,
  action: string
): void {
  for (const [name, was] of Object.entries(before)) {
    const is = after[name];
    if (is === undefined) throw new Error(`${action} hid ${name}`);
    for (const edge of ["x", "y", "width", "height"] as const) {
      expect(Math.abs(is[edge] - was[edge]), `${action}: ${name} ${edge}`).toBeLessThanOrEqual(1);
    }
  }
}

/** Check the drawn head, byline and body before opening More, and check their boxes again
 *  while the menu is open and while its Copy reference confirmation is drawn. */
async function cardCopyAtWidth(
  card: Locator,
  {
    at,
    author,
    body,
    copied,
    firstControl,
    kind,
    reference,
  }: {
    at: string;
    author: FakeSession;
    body: Locator;
    copied: () => Promise<string[]>;
    firstControl: Locator;
    kind: "question" | "decision";
    reference: string;
  }
) {
  const head = card.locator(":scope > div > [data-ask-card-head]");
  const more = head
    .locator("[data-ask-more]")
    .and(head.getByRole("button", { name: /^More(?: for .+)?$/ }));
  await expect(more).toBeVisible();
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await expect(head.locator("[data-copy-ref] button").filter({ visible: true })).toHaveCount(0);
  await expect(head.locator("[data-ask-kind]")).toHaveAttribute("data-ask-kind", kind);

  const bodySlot = kind === "question" ? ":scope > div > [data-ask-body]" : ":scope > div";
  const byline = card.locator(`${bodySlot} > [data-ask-byline]`);
  const name = byline.locator("[data-ask-asker-name]");
  await expect(name).toHaveText(author.title);
  await expect(name).toHaveAttribute("title", `${author.title} · ${author.session_id}`);
  const time = byline.locator("[data-byline-time] time");
  await expect(time).toHaveAttribute("datetime", at);
  await expect(time).toBeVisible();
  await expect(body).toBeVisible();
  await expect(firstControl).toBeVisible();

  const headLayout = await readAtHostWidth(head, {
    fields: {
      kind: "[data-ask-kind]",
      more: "[data-ask-more]",
      priority: "[data-ask-head-priority] button",
      status: "[data-ask-head-status]",
      ...(kind === "question" ? { urgency: "[data-ask-head-urgency]" } : {}),
    },
    lines: [[0, 1, 2]],
    row: "[data-ask-card-head]",
    sized: "[data-ask-card]",
  });
  const provenance = await readAtHostWidth(byline, {
    fields: {
      asked: "[data-byline-asked]",
      asker: "[data-ask-asker-name]",
      avatar: "[data-ask-avatar]",
      live: '[data-byline-name] a[aria-label^="Open live conversation"]',
      time: "[data-byline-time] time",
    },
    row: "[data-byline-line]",
  });
  expect(headLayout.failures, "the head's parts fit without overlap").toEqual([]);
  expect(provenance.failures, "the byline's parts fit without overlap").toEqual([]);
  const kindField = drawnField(headLayout, "kind");
  expect(firstLine(kindField), "kind is in the head's first row").toBe(0);
  const moreField = drawnField(headLayout, "more");
  expect(moreField.lines, "More stays on the status line").toEqual(
    drawnField(headLayout, "status").lines
  );
  const asker = drawnField(provenance, "asker");
  const live = drawnField(provenance, "live");
  const asked = drawnField(provenance, "asked");
  const when = drawnField(provenance, "time");
  expect(firstLine(live), "the live control stays with the asker's name").toBe(firstLine(asker));
  if (asked.span.top >= asker.span.bottom - 1) {
    expect(firstLine(asked), "asked takes the next line after the name").toBe(lastLine(asker) + 1);
    expect(
      Math.abs(asked.span.left - asker.span.left),
      "asked aligns with the name"
    ).toBeLessThanOrEqual(1);
  } else {
    expect(asked.span.left, "asked follows the name and live control").toBeGreaterThanOrEqual(
      Math.max(asker.span.right, live.span.right) - 1
    );
  }
  expect(when.lines, "the time stays with asked").toEqual(asked.lines);
  expect(when.textLines, "the time is not cut into two lines").toBe(1);
  expect(when.span.left, "the time is clear of asked").toBeGreaterThanOrEqual(asked.span.right - 1);
  expect(
    Math.min(moreField.span.right, when.span.right) <=
      Math.max(moreField.span.left, when.span.left) + 1 ||
      when.span.top >= moreField.span.bottom - 1,
    "the time is clear of More"
  ).toBe(true);

  const parts = { body, byline, firstControl, head, more, name, time };
  const before = await cardBoxes(card, parts);
  expect(provenance.head.top, "provenance follows the head").toBeGreaterThanOrEqual(
    headLayout.head.bottom - 1
  );
  expect(before.body.y, "the question or record follows provenance").toBeGreaterThanOrEqual(
    before.byline.y + before.byline.height - 1
  );
  expect(
    Math.abs(before.body.width - before.byline.width),
    "the body keeps its full width"
  ).toBeLessThanOrEqual(1);
  await expect(card.locator("[data-ask-bullet]")).toHaveCount(0);

  const writes = await copied();
  await more.click();
  const menu = head.locator("[data-ask-more-menu]");
  const copy = menu.getByRole("menuitem", { exact: true, name: `Copy reference ${reference}` });
  await expect(copy).toBeVisible();
  expectUnmoved(before, await cardBoxes(card, parts), "opening More");
  expect(await copied(), "opening More writes nothing").toEqual(writes);
  const beforeCopy = await cardBoxes(card, { ...parts, copy, menu });
  await copy.click();
  await expect.poll(copied).toEqual([...writes, reference]);
  const feedback = menu.locator('[data-copy-status="copied"]');
  await expect(feedback).toHaveText("Copied");
  await expect(copy.locator("[data-copy-mark]")).toBeVisible();
  expectUnmoved(beforeCopy, await cardBoxes(card, { ...parts, copy, menu }), "copying");
  await expect(feedback).toHaveCount(1);
  await card.page().keyboard.press("Escape");
  await expect(more).toHaveAttribute("aria-expanded", "false");
  return { askerWhole: asker.drawn >= asker.whole - 0.5, bodyWidth: before.byline.width };
}

test("the Inbox card's copy control is on the label's line at the end of its first line, whoever's turn it is", async ({
  browser,
}) => {
  const { issue, turns } = await seedTurns();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto("/");
    for (const entry of turns) {
      const { ask, asker: author } = entry;
      const card = await askCard(page, ask.id);
      await expectTurnLine(card, entry);
      await cardCopyAtWidth(card, {
        author,
        at: ask.created_at,
        body: card.locator("[data-ask-card-words]"),
        copied,
        firstControl: card.locator("[data-ask-answer]"),
        kind: "question",
        reference: `dispatch://${issue.key}/ask/${ask.id}`,
      });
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
    const copied = await recordClipboard(page);
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    for (const entry of turns) {
      const { ask, asker: author, name } = entry;
      const card = marginCard(page, ask.id).locator(`[data-ask-card="${ask.id}"]`);
      await expectTurnLine(card, entry);
      const { bodyWidth } = await cardCopyAtWidth(card, {
        author,
        at: ask.created_at,
        body: card.locator("[data-ask-card-words]"),
        copied,
        firstControl: card.locator("[data-ask-answer]"),
        kind: "question",
        reference: `dispatch://${issue.key}/ask/${ask.id}`,
      });
      expect(bodyWidth, `${name}: the margin card's body is under 32rem`).toBeLessThan(
        ASK_BODY_WIDE
      );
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

test("on a phone the Inbox card's copy control is on the label's line above the question's words, the asker's name is drawn whole and the answer box is two lines tall, whoever's turn it is @phone", async ({
  browser,
}) => {
  const { issue, turns } = await seedTurns();
  const alice = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    await page.goto("/");
    for (const entry of turns) {
      const { ask, asker: author, name } = entry;
      const card = await askCard(page, ask.id);
      await expectTurnLine(card, entry);
      const { askerWhole, bodyWidth } = await cardCopyAtWidth(card, {
        author,
        at: ask.created_at,
        body: card.locator("[data-ask-card-words]"),
        copied,
        firstControl: card.locator("[data-ask-answer]"),
        kind: "question",
        reference: `dispatch://${issue.key}/ask/${ask.id}`,
      });
      expect(bodyWidth, `${name}: the phone card's body is under 32rem`).toBeLessThan(
        ASK_BODY_WIDE
      );
      // The short name fits; the long name keeps its full text and tooltip even where it wraps.
      if (author !== ledger) {
        expect(askerWhole, `${name}: the asker's name is not cut short`).toBe(true);
      }
    }
    // The answer box draws two of its lines, its placeholder's two at a phone's width: the touch
    // floor's 44 px (`web/src/styles.css`) is one line, which cut the placeholder mid-line.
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

// The two boxes that grow with their text (`growingField`) are two of their lines tall when empty
// on a phone, in Chromium and in WebKit: the touch floor and `field-sizing: content` would draw the
// reason box, which has no placeholder, one line tall.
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
