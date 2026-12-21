/** @stack real
 *  Every state a header is swept in is one the server derives from the row's own seeded writes -
 *  the agent's turn the reader's reply hands back, the decision blocks' asks indexed out of the
 *  spec, and the ask a closed issue's close resolves - and the margin card's and the decision
 *  block's headers are drawn inside the live document, whose Yjs socket no recording replays. */
import {
  type Browser,
  type BrowserContextOptions,
  expect,
  type Locator,
  type Page,
  test,
} from "@playwright/test";
import { relativeTimeLabel } from "../web/src/components/list/relative-time";
import {
  DEFAULT_MARGIN_WIDTH,
  MARGIN_WIDTH_STEP,
  MIN_MARGIN_WIDTH,
} from "../web/src/features/margin/margin-width";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  declineAsk,
  getAsk,
  mintAgentToken,
  patchIssue,
  resolveAsk,
} from "./api";
import { expectHosted } from "./ask-blocks-rows";
import type { Drawn } from "./ask-header-geometry";
import {
  drawnField,
  holds,
  holdsAt,
  holdsTogether,
  hostWidth,
  NARROWEST,
  readAtHostWidth,
  type Sweep,
  WIDEST,
} from "./ask-header-reader";
import {
  ANSWERED_BLOCK,
  ASK_BODY_WIDE,
  asker,
  containerWidth,
  DEFAULT_FONT,
  planner,
  resetToPlanner,
  seedAnsweredBlock,
} from "./ask-header-rows";
import { expectRootFont, LARGE_FONT, setDefaultFont, XL } from "./default-font";
import { documentEditor, indexedBlockAsk, marginCard, setSheet } from "./editor";
import { askCard, DONE, pressChangeAnswer, readingView } from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { marginResizeHandle } from "./issue-page";
import { sql } from "./psql";
import { asUser } from "./users";

/**
 * One ask header, with the same fields, wherever an ask is drawn, and each place
 * keeping its own layout. Each place below draws every state it draws, and each header is swept
 * through its own width, from 216 px to the widest it is drawn at, 4 px at a time, the way a host
 * of that width would draw it: the header reads its own width (`@container`) and nothing else,
 * so a host can only change the header's width. At every step the row checks what the page draws:
 *
 * - no drawn part of the header overlaps another;
 * - no drawn part crosses the header's own edge, read from the text's own ranges, clipped where
 *   a box clips it, and never from the box around the text: a time spilling out of a `min-w-0`
 *   box that has shrunk to nothing is drawn outside that box, and the box alone says nothing;
 * - the copy control shares a line with the row's topmost drawn part, not its first DOM part;
 * - every field the header draws there is drawn and visible, a name that truncates keeping at
 *   least 12 px of itself;
 * - the row draws the lines its place's layout draws at that width (`Lines`), so a header
 *   stacked into rows where its place draws one line fails, as a header that never wraps does;
 *   where it draws one line, every part of the row stands on it, each starting above the foot
 *   of every other;
 * - text runs sharing a line with the row's first measured text run stand on that run's
 *   baseline, within a pixel, whatever the height of the boxes beside them;
 * - no line of the row starts or ends on a dot, and no two dots stand side by side with nothing
 *   drawn between them, each line read from what is drawn on it, clipped where a box clips it;
 *
 * On a framed card, the issue and right-aligned kind lead; the named controls stay together,
 * then the byline shows who asked and when. Copy is in More, not beside the byline. A document
 * block keeps its own editor header and places the live byline before the question.
 *
 * The margin rows sweep every age from its actual width at 1280 px, and also resize the actual
 * column down to 280 px and back up. The frame and byline must fit at every step.
 *
 * Each project sweeps at its own control size. The phone sweeps up to 960 px to include
 * tablet-width headers with the same touch targets.
 *
 * The sweeps use a 16 px default font. Two rows also read a 20 px default set through
 * Chromium's `Page.setFontSizes`. They read just under and at the 20rem sample, the
 * byline's 32rem time-format switch, the decision block's line switch and the card head's
 * 44rem switch, on both sides of `xl` (`XL_SIDES`).
 *
 * The rows that read headers at the one width a reader meets each at are
 * `e2e/ask-header-at-width.e2e.ts`'s. Both files use the session, answered-block seed and
 * breakpoint definitions in `e2e/ask-header-rows.ts`.
 *
 * Each row's failures name the widths they were read at.
 */

test.beforeEach(resetToPlanner);

/** A narrow body sample in rem, not a layout breakpoint. */
const NARROW_BODY_SAMPLE_REM = 20;

/** Just under and at the narrow body sample and each layout switch, at a root whose `rem` is
 *  `rem` px: 32rem of ask body and the decision block header's container size. */
function headerWidths(rem: number): number[] {
  return [
    NARROW_BODY_SAMPLE_REM * rem,
    (ASK_BODY_WIDE / DEFAULT_FONT) * rem,
    containerWidth("ask-block-line", rem),
  ].flatMap((width) => [width - 1, width]);
}

/** What `drawn` draws at a root whose `rem` is `rem` px rather than the browser's own: each band
 *  of its lines starts where its container size does, and a container size is a size in `rem`. */
function atRem(drawn: Drawn, rem: number): Drawn {
  return {
    ...drawn,
    lines: drawn.lines?.map(
      ([from, least, most]) => [(from / DEFAULT_FONT) * rem, least, most] as const
    ),
  };
}

/** The answered and resolved records' own parts (`RecordAskHeader`). */
const BLOCK_RECORD: Drawn = {
  fields: {
    asker: "[data-ask-record-row] [data-agent-name]",
    time: "[data-ask-record-row] time",
  },
  row: "[data-ask-record-row]",
};

const FRAME_HEAD = "[data-ask-card-head]";
const BYLINE = "[data-ask-byline]";
const ASKER_NAME = "[data-ask-asker-name]";
const ASKER_CONTROL = "[data-byline-name] button[aria-expanded]";
const LIVE_LINK = '[data-byline-name] a[aria-label^="Open live conversation"]';
const HEAD_MORE = "[data-ask-more]";
const COPY = "[data-copy-ref] button";
const CARD_FRAME = "[data-ask-card]";
const BLOCK_FRAME = "[data-dispatch-ask-block]";

function frameHead(host: Locator): Locator {
  return host.locator(FRAME_HEAD).first();
}

function byline(host: Locator): Locator {
  return host.locator(BYLINE).first();
}

async function blockByline(block: Locator): Promise<Locator> {
  const line = block.locator(
    `:scope > [data-dispatch-ask-header] > [data-ask-block-byline] > ${BYLINE}`
  );
  await expect(line).toHaveCount(1);
  await expect(line.locator("time")).toHaveAttribute("datetime", /.+/);
  return line;
}

function headFields(settled = false): Drawn {
  return {
    fields: {
      kind: "[data-ask-kind]",
      "kind mark": "[data-ask-glyph]",
      more: HEAD_MORE,
      priority: "[data-ask-head-priority] button",
      status: "[data-ask-head-status]",
      ...(settled
        ? { label: "[data-ask-head-status] [data-ask-state]" }
        : { urgency: "[data-ask-head-urgency]" }),
    },
    lines: [[0, 1, 2]],
    row: FRAME_HEAD,
    sized: CARD_FRAME,
  };
}

/** A framed card's provenance is below its head; a live block puts it below the editor's head. */
function bylineFields(person = false, inBlock = false): Drawn {
  return {
    fields: {
      asked: "[data-byline-asked]",
      asker: ASKER_NAME,
      avatar: "[data-ask-avatar]",
      time: "[data-byline-time] time",
      ...(person ? {} : { "live link": LIVE_LINK }),
    },
    row: "[data-byline-line]",
    sized: inBlock ? undefined : CARD_FRAME,
  };
}

function frameSweeps(
  host: Locator,
  what: string,
  { from, person, settled }: { from?: number; person?: boolean; settled?: boolean } = {}
): Sweep[] {
  return [
    { drawn: headFields(settled), from, header: frameHead(host), what: `${what}: head` },
    { drawn: bylineFields(person), from, header: byline(host), what: `${what}: byline` },
  ];
}

async function changing(host: Locator): Promise<Locator> {
  await host.getByRole("button", { name: "Change answer" }).click();
  await expect(host.getByRole("button", { name: "Save answer" })).toBeVisible();
  return host;
}

/** Reads related boxes at the same frame width without resizing the page or changing the menu. */
function frameBoxes<Name extends string>(
  head: Locator,
  widths: readonly number[],
  fields: Readonly<Record<Name, string>>
) {
  const input: { fields: Readonly<Record<string, string>>; widths: readonly number[] } = {
    fields,
    widths,
  };
  return head.evaluate((element, { widths, fields }) => {
    const card = element.closest<HTMLElement>("[data-ask-card], [data-dispatch-ask-block]");
    if (card === null) throw new Error("the head has no card or decision block");
    const boxes = Object.entries(fields).map(([name, selector]) => {
      const part = card.querySelector(selector);
      if (part === null) throw new Error(`the card draws no ${name} (${selector})`);
      return [name, part] as const;
    });
    const read = (width: number | null) => {
      if (width !== null) {
        card.style.width = `${width}px`;
        card.style.maxWidth = "none";
        card.style.minWidth = "0px";
        card.style.flex = "none";
      }
      return Object.fromEntries(
        boxes.map(([name, part]) => {
          const { bottom, height, left, right, top, width } = part.getBoundingClientRect();
          if (width === 0 || height === 0) throw new Error(`the card hides ${name}`);
          return [name, { bottom, height, left, right, top, width }];
        })
      ) as Record<
        Name,
        {
          bottom: number;
          height: number;
          left: number;
          right: number;
          top: number;
          width: number;
        }
      >;
    };
    const style = card.getAttribute("style");
    try {
      return [read(null), ...widths.map(read)];
    } finally {
      if (style === null) card.removeAttribute("style");
      else card.setAttribute("style", style);
    }
  }, input);
}

async function holdsQuestion(host: Locator, what: string, person = false): Promise<void> {
  await holdsTogether(frameSweeps(host, what, { person }));
  const head = frameHead(host);
  // The card and byline sweep already settled the open row at its host width.
  const phoneStrip = (await readingView(host.page()).count()) > 0;
  const issue = head.locator("[data-ask-head-issue]");
  if (phoneStrip) await expect(issue).toHaveCount(0);
  else await expect(issue).toBeVisible();
  // Read the drawn host's width to include it in the geometry sweep.
  const widest = Math.max(WIDEST, Math.round(await hostWidth(head, headFields())));
  const widths: number[] = [];
  for (let width = NARROWEST; width < widest; width += 4) widths.push(width);
  widths.push(widest);
  // The open card is already visible; each requested width is measured in place.
  const readings = await frameBoxes(head, widths, {
    byline: BYLINE,
    controls: "[data-ask-head-controls]",
    head: FRAME_HEAD,
    kind: "[data-ask-kind]",
    question: "[data-ask-card-words]",
  });
  const padding = await head.evaluate((node) =>
    Number.parseFloat(getComputedStyle(node).paddingRight)
  );
  for (const [index, { byline, controls, head, kind, question }] of readings.entries()) {
    const at = `${what}, at ${index === 0 ? "its host width" : `${widths[index - 1]} px`}`;
    expect
      .soft(byline.top, `${at}: the byline is below the head`)
      .toBeGreaterThanOrEqual(head.bottom - 1);
    expect
      .soft(question.top, `${at}: the question is below the byline`)
      .toBeGreaterThanOrEqual(byline.bottom - 1);
    expect
      .soft(Math.abs(question.width - byline.width), `${at}: the question takes the body width`)
      .toBeLessThanOrEqual(1);
    expect
      .soft(Math.abs(kind.right - (head.right - padding)), `${at}: the kind aligns right`)
      .toBeLessThanOrEqual(1);
    expect
      .soft(kind.top, `${at}: the kind is in the head's first row`)
      .toBeLessThanOrEqual(head.top + 12);
    if (!phoneStrip && head.width < 44 * DEFAULT_FONT) {
      expect
        .soft(controls.top, `${at}: controls follow the issue and kind row`)
        .toBeGreaterThanOrEqual(kind.bottom - 1);
    } else {
      expect
        .soft(
          Math.min(controls.bottom, kind.bottom) - Math.max(controls.top, kind.top),
          `${at}: controls and kind share the top row`
        )
        .toBeGreaterThan(1);
    }
  }
  await expect(host.locator("[data-ask-bullet]")).toHaveCount(0);
}

async function readsFrame(
  host: Locator,
  what: string,
  person = false,
  settled = false,
  line = byline(host)
) {
  const head = await readAtHostWidth(frameHead(host), headFields(settled));
  const provenance = await readAtHostWidth(line, bylineFields(person));
  expect.soft(head.failures, `${what}: head`).toEqual([]);
  expect.soft(provenance.failures, `${what}: byline`).toEqual([]);
  expect
    .soft(provenance.head.top, `${what}: provenance follows the head`)
    .toBeGreaterThanOrEqual(head.head.bottom - 1);
  const state = drawnField(head, "status");
  const more = drawnField(head, "more");
  expect.soft(more.lines, `${what}: More stays on the status line`).toEqual(state.lines);
  const asked = drawnField(provenance, "asked");
  const time = drawnField(provenance, "time");
  const name = drawnField(provenance, "asker");
  if (asked.span.top >= name.span.bottom - 1) {
    expect
      .soft(Math.abs(asked.span.left - name.span.left), `${what}: asked starts the next line`)
      .toBeLessThanOrEqual(1);
  } else {
    expect
      .soft(asked.span.left, `${what}: asked follows the name on the same line`)
      .toBeGreaterThanOrEqual(name.span.right - 1);
  }
  expect
    .soft(time.span.left, `${what}: the time follows asked`)
    .toBeGreaterThanOrEqual(asked.span.right - 1);
  expect.soft(time.lines, `${what}: the time stays beside asked`).toEqual(asked.lines);
  expect.soft(time.textLines, `${what}: the time fits on one line`).toBe(1);
  return provenance;
}
/** An open issue holding every state a card and a record draw, each ask anchored in the spec and
 *  asked by the long-titled session: one waiting on the reader, blocking, whose open card draws
 *  an urgency accent and no notch; one whose turn the reader's question handed back to the
 *  session; one the reader answered, high, whose record draws the notch; one the reader resolved;
 *  one the session retracted, whose label is the longest word a resolution draws; and one the
 *  reader declined to answer, through the route the card's **Decline to answer** writes to. */
async function seedAsks() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start, and the budget holds until the window closes. The owner signs the release.\n",
    title: "Header sweep",
  });
  const anchored = (quote: string) => ({ artifact: "spec", quote });
  const yours = await createAsk(
    issue.key,
    {
      anchor: anchored("replays the ledger"),
      question: "Does a cold start replay the ledger?",
      urgency: "blocking",
    },
    asker
  );
  const theirs = await createAsk(
    issue.key,
    { anchor: anchored("cold start"), question: "Which mirror keeps the budget?", urgency: "high" },
    asker
  );
  await createComment(issue.key, { ask_id: theirs.id, body: "Which mirror do you mean?" });
  await expect
    .poll(() => getAsk(theirs.id), { intervals: [50, 50, 100, 200, 500] })
    .toMatchObject({ ask: { waiting_on: "agent" } });
  const answered = await createAsk(
    issue.key,
    { anchor: anchored("the budget holds"), question: "Does the budget hold?", urgency: "high" },
    asker
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: "It holds." });
  const resolved = await createAsk(
    issue.key,
    { anchor: anchored("the window closes"), question: "Should the window close?" },
    asker
  );
  await resolveAsk(resolved.id, { kind: "resolved", reason: "Decided elsewhere." });
  const retracted = await createAsk(
    issue.key,
    { anchor: anchored("The mirror"), question: "Is the mirror the ledger?" },
    asker
  );
  await resolveAsk(retracted.id, { kind: "retracted", reason: "Superseded." }, asker);
  const declined = await createAsk(
    issue.key,
    { anchor: anchored("The owner signs"), question: "Who signs the release?" },
    asker
  );
  await declineAsk(declined.id, { note: "Ask the release owner." });
  return { answered, declined, issue, resolved, retracted, theirs, yours };
}

/** Every place a header draws a copy control, seeded for the rows that press it: `seedAsks`'
 *  issue, whose asks the Inbox, the margin and the Conversation draw, and two issues of decision
 *  blocks - an open one, whose `yours` block hosts a card, and a closed one, whose answered block
 *  draws its own header. */
async function seedCopyPlaces() {
  const asks = await seedAsks();
  const open = await createIssue({ project: "CORE", spec: BLOCKS, title: "Open blocks" }, asker);
  const openBlock = await indexedBlockAsk(open.key, "yours");
  const closed = await createIssue(
    { project: "CORE", spec: BLOCKS, title: "Closed blocks" },
    asker
  );
  const closedAnswered = await indexedBlockAsk(closed.key, "answered");
  await answerAsk(closedAnswered.id, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "Ship it.",
  });
  await patchIssue(closed.key, { status: "done" });
  return { ...asks, closed, open, openBlock };
}

/** Opens a page as alice with its clock held 59 minutes after the seed, so every time a header
 *  draws reads "59 minutes ago", the widest time it draws in its first day. */
async function alicePage(browser: Browser, options: BrowserContextOptions = {}) {
  const alice = await asUser(browser, "alice", options);
  const page = await alice.newPage();
  await page.clock.setFixedTime(Date.now() + 59 * 60_000);
  return { alice, page };
}

// SLOW(>=2s): six asks seeded, then the Inbox and Done each loaded once and three headers swept
// through 187 widths each.
test("the Inbox card's header holds its layout from 216 px to its widest, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}) => {
  const { answered, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto("/");
    for (const [state, ask] of [
      ["waiting on you", yours],
      ["an agent's turn", theirs],
    ] as const) {
      await holdsTogether(frameSweeps(await askCard(page, ask.id), `the Inbox card, ${state}`));
    }
    await page.goto(DONE);
    const card = await pressChangeAnswer(page, answered.id);
    await expect(card.getByRole("button", { name: "Save answer" })).toBeVisible();
    await holdsTogether(
      frameSweeps(card, "the Inbox card, answered, while the answer changes", { settled: true })
    );
  } finally {
    await alice.close();
  }
});

/** A question of several sentences, so its words fill every line the card gives them. */
const LONG_QUESTION =
  "The mirror replays the ledger on every cold start, and the replay takes about forty minutes on the largest shard. The budget holds until the window closes, but a second replay inside the same window would overrun it. Should the mirror skip the replay when the ledger has not changed since its last snapshot, or replay it anyway and move the window?";

/** One long question from a session acting for Alice and one from Bob. The right-aligned
 *  kind, attribution, live link and question width are checked across the sweep. */
// SLOW(>=2s): two asks seeded, one through a personal token, the Inbox loaded once, and each
// header swept once through its 187 widths, its first line read at each of them.
test("an open ask's header line stands above the question, and the question takes the row's whole width, from 216 px to its widest, for a long and a short header end @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long header end" });
  const token = await mintAgentToken("ask-header-sweep", "alice");
  const owned = await createAsk(issue.key, { question: LONG_QUESTION }, { ...asker, token });
  const person = await createAsk(issue.key, { question: LONG_QUESTION }, { login: "bob" });
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto("/");
    const ownedCard = await askCard(page, owned.id);
    const asked = byline(ownedCard);
    await expect(asked.locator(ASKER_CONTROL)).toBeVisible();
    await expect(asked).toContainText(`${planner.title} (for alice)`);
    await expect(asked.locator(LIVE_LINK)).toBeVisible();
    await holdsQuestion(ownedCard, "the Inbox card, a long question asked by a long-named agent");

    const personCard = await askCard(page, person.id);
    await expect(byline(personCard).locator(ASKER_NAME)).toHaveText("bob");
    await expect(byline(personCard).locator(LIVE_LINK)).toHaveCount(0);
    await holdsQuestion(personCard, "the Inbox card, a long question asked by a person", true);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six asks seeded, the Conversation loaded once, and three headers swept together
// through 187 widths.
test("the compact Inbox card's header holds its layout from 216 px to its widest, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    // The three cards stand on the page at once, each in a turn of its own, so they are swept
    // together once the answered one is changing its answer.
    const changed = await changing(page.locator(`[data-turn="ask:${answered.id}"]`));
    await holdsTogether([
      ...(
        [
          ["waiting on you", yours],
          ["an agent's turn", theirs],
        ] as const
      ).flatMap(([state, ask]) =>
        frameSweeps(page.locator(`[data-turn="ask:${ask.id}"]`), `the compact card, ${state}`)
      ),
      ...frameSweeps(changed, "the compact card, answered, while the answer changes", {
        settled: true,
      }),
    ]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six asks seeded, the issue page loaded once, and three headers swept together
// through 187 widths.
test("the margin card's header holds its layout from 216 px to its widest, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}, testInfo) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await setSheet(page, testInfo.project.name, true);
    // The margin stacks the three cards at once, so they are swept together once the answered
    // one is changing its answer.
    const changed = await changing(marginCard(page, answered.id));
    await holdsTogether([
      ...(
        [
          ["waiting on you", yours],
          ["an agent's turn", theirs],
        ] as const
      ).flatMap(([state, ask]) =>
        frameSweeps(marginCard(page, ask.id), `the margin card, ${state}`)
      ),
      ...frameSweeps(changed, "the margin card, answered, while the answer changes", {
        settled: true,
      }),
    ]);
  } finally {
    await alice.close();
  }
});

/** The ages the margin's long-time row seeds its open asks at, each anchored in its own words:
 *  just now, and backdated to two-digit minutes and hours, one day and the month before, the
 *  widest a time says in its first hour, its first day, its first month and its first year. A
 *  margin card's body is under 32rem, where the time says its short form - "just now", "45m
 *  ago", "23h ago", "1d ago" and "1mo ago" - and at 32rem and wider the long form says "just
 *  now", "45 minutes ago", "23 hours ago", "yesterday" and "last month". */
const AGES = [
  { age: "just now", interval: null, quote: "cold start" },
  { age: "45 minutes ago", interval: "45 minutes", quote: "replays the ledger" },
  { age: "23 hours ago", interval: "23 hours", quote: "the budget holds" },
  { age: "25 hours ago", interval: "25 hours", quote: "the window closes" },
  { age: "40 days ago", interval: "40 days", quote: "The owner signs" },
] as const;

/** Holds the margin's actual narrow layout, short ages and settled-state label before sweeping
 *  each card from its own width. An open card has no redundant state pill. */
// SLOW(>=2s): six asks seeded, four backdated and one answered, the issue page loaded once at
// 1280 px, and six headers swept together from the margin's own width.
test("the margin card's header from its width at a 1280 px window up keeps its controls first and provenance in order on open asks of every age and while an answer changes", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start, and the budget holds until the window closes. The owner signs the release.\n",
    title: "Margin header",
  });
  const asks = [];
  for (const { age, interval, quote } of AGES) {
    const { id } = await createAsk(
      issue.key,
      { anchor: { artifact: "spec", quote }, question: `Who decides ${quote}?` },
      asker
    );
    if (interval !== null) {
      await sql(`update asks set created_at = now() - interval '${interval}' where id = '${id}'`);
    }
    const { ask } = await getAsk(id);
    asks.push({ age, ask });
  }
  // Answered by alice, the reader, so the card offers her Change answer.
  const answered = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "The mirror" }, question: "Which mirror?" },
    asker
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: "The left one." });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The page's clock is held where the backdating left it, so each time says its age exactly.
    const now = Date.now();
    await page.clock.setFixedTime(now);
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await expectRootFont(page, DEFAULT_FONT);
    const atAge = async (host: Locator, createdAt: string, what: string, settled = false) => {
      const provenance = byline(host);
      await expect(provenance.locator(ASKER_CONTROL)).toBeVisible();
      await expect(provenance.locator(LIVE_LINK)).toBeVisible();
      const time = provenance.locator("time");
      await expect.soft(time).toHaveAttribute("datetime", createdAt);
      await expect
        .soft(time)
        .toHaveText(relativeTimeLabel(new Date(createdAt), now, "short") ?? "", {
          useInnerText: true,
        });
      const reading = await readsFrame(host, what, false, settled);
      expect(
        reading.head.right - reading.head.left,
        `${what}: the byline is under 32rem`
      ).toBeLessThan(ASK_BODY_WIDE);
      return Math.floor(reading.width);
    };

    // The margin stacks all six cards at once, so their headers are swept together, each from
    // its own width, once each is read where its host draws it.
    const sweeps: Sweep[] = [];
    for (const { age, ask } of asks) {
      const host = marginCard(page, ask.id);
      const head = frameHead(host);
      await expect(head.locator("[data-ask-head-urgency]")).toBeVisible();
      await expect(head.locator("[data-ask-head-status] [data-ask-state]")).toHaveCount(0);
      const what = `the margin card asked ${age}`;
      const from = await atAge(host, ask.created_at, what);
      sweeps.push(...frameSweeps(host, what, { from }));
    }

    const host = await changing(marginCard(page, answered.id));
    await expect(frameHead(host).locator('[data-ask-state="answered"]')).toHaveText("Answered");
    const what = "the margin card while its answer changes";
    const from = await atAge(host, answered.created_at, what, true);
    await holdsTogether([...sweeps, ...frameSweeps(host, what, { from, settled: true })]);
  } finally {
    await alice.close();
  }
});

/** The widest column the narrowed margin's row widens the margin to with its handle: past the
 *  column whose ask body is 32rem (`ASK_BODY_WIDE`), from which the line's time says its long
 *  form, at a 1280 px window. */
const WIDENED_MARGIN = 616;

/** Resize the real margin from 384 px down to 280 px and up past the byline's 32rem switch.
 *  The accepted byline may wrap a long name, not clip the name or detach the age from it.
 *  At the wider columns, once the full group fits, the name must again use one line. */
// SLOW(>=2s): two asks seeded and backdated, the issue page loaded once at 1280 px, and two
// headers read at each of twenty widths of the margin column.
test("the margin card's header, as the reader narrows its column to 280 px and widens it again, keeps its ordered groups and fits person and agent names", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start, and the budget holds until the window closes.\n",
    title: "Narrowed margin",
  });
  const agent = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "replays the ledger" }, question: "Who replays it?" },
    asker
  );
  await sql(`update asks set created_at = now() - interval '23 hours' where id = '${agent.id}'`);
  const person = await createAsk(issue.key, {
    anchor: { artifact: "spec", quote: "the budget holds" },
    question: "Which budget?",
  });
  await sql(`update asks set created_at = now() - interval '45 minutes' where id = '${person.id}'`);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now());
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await expectRootFont(page, DEFAULT_FONT);
    const handle = marginResizeHandle(page);
    await expect(handle).toHaveAttribute("aria-valuenow", String(DEFAULT_MARGIN_WIDTH));
    const personCard = marginCard(page, person.id);
    const agentCard = marginCard(page, agent.id);
    await expect(byline(personCard).locator(ASKER_NAME)).toHaveText("alice");
    await expect(byline(personCard).locator(LIVE_LINK)).toHaveCount(0);
    await expect(byline(agentCard).locator(ASKER_CONTROL)).toBeVisible();
    await expect(byline(agentCard).locator(LIVE_LINK)).toBeVisible();
    await expect(byline(agentCard).locator(ASKER_NAME)).toHaveAttribute(
      "title",
      `${planner.title} · ${planner.session_id}`
    );
    const cards = [
      { host: personCard, person: true, who: "a person" },
      { host: agentCard, person: false, who: "an agent" },
    ];

    for (const { host, person, who } of cards) {
      const what = `the margin card asked by ${who}, at its default ${DEFAULT_MARGIN_WIDTH} px column`;
      const reading = await readsFrame(host, what, person);
      expect(
        reading.head.right - reading.head.left,
        `${what}: the byline is under 32rem`
      ).toBeLessThan(ASK_BODY_WIDE);
    }

    // Down to the narrowest column one step at a time, then up past the widest the row reads.
    const columns: { column: number; key: "ArrowLeft" | "ArrowRight" }[] = [];
    for (let column = DEFAULT_MARGIN_WIDTH; column > MIN_MARGIN_WIDTH; ) {
      column = Math.max(column - MARGIN_WIDTH_STEP, MIN_MARGIN_WIDTH);
      columns.push({ column, key: "ArrowRight" });
    }
    for (let column = MIN_MARGIN_WIDTH; column < WIDENED_MARGIN; ) {
      column += MARGIN_WIDTH_STEP;
      columns.push({ column, key: "ArrowLeft" });
    }
    for (const { column, key } of columns) {
      await handle.press(key);
      await expect(handle).toHaveAttribute("aria-valuenow", String(column));
      for (const { host, person, who } of cards) {
        const what = `the margin card asked by ${who}, at a ${column} px column`;
        const reading = await readsFrame(host, what, person);
        const name = drawnField(reading, "asker");
        expect
          .soft(name.drawn, `${what}: the complete asker's name is drawn`)
          .toBeGreaterThanOrEqual(name.whole - 0.5);
        if (person || column === WIDENED_MARGIN) {
          expect.soft(name.textLines, `${what}: the name fits on one line`).toBe(1);
        }
      }
    }
  } finally {
    await alice.close();
  }
});

/** A copy from More keeps the margin card's layout at the default and the minimum column. */
// SLOW(>=2s): two asks seeded and backdated, the issue page loaded once at 1280 px, and two
// headers read before and after a copy at two widths of the margin column.
test("the margin card's header while its copy control says Copied keeps its lines, at the default and the narrowest column, for a person and an agent asker", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start, and the budget holds until the window closes.\n",
    title: "Copied margin",
  });
  const agent = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "replays the ledger" }, question: "Who replays it?" },
    asker
  );
  await sql(`update asks set created_at = now() - interval '23 hours' where id = '${agent.id}'`);
  const person = await createAsk(issue.key, {
    anchor: { artifact: "spec", quote: "the budget holds" },
    question: "Which budget?",
  });
  await sql(`update asks set created_at = now() - interval '45 minutes' where id = '${person.id}'`);
  const alice = await asUser(browser, "alice", {
    permissions: ["clipboard-read", "clipboard-write"],
  });
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now());
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await expectRootFont(page, DEFAULT_FONT);
    const handle = marginResizeHandle(page);
    await expect(handle).toHaveAttribute("aria-valuenow", String(DEFAULT_MARGIN_WIDTH));
    const personCard = marginCard(page, person.id);
    const agentCard = marginCard(page, agent.id);
    await expect(byline(personCard).locator(ASKER_NAME)).toHaveText("alice");
    await expect(byline(agentCard).locator(ASKER_CONTROL)).toBeVisible();
    const cards = [
      { host: personCard, person: true, who: "a person" },
      { host: agentCard, person: false, who: "an agent" },
    ];

    for (const column of [DEFAULT_MARGIN_WIDTH, MIN_MARGIN_WIDTH]) {
      // A key press is a discrete event, which React commits before the event returns, so the
      // value read after each press is the one it set.
      while (Number(await handle.getAttribute("aria-valuenow")) > column) {
        await handle.press("ArrowRight");
      }
      await expect(handle).toHaveAttribute("aria-valuenow", String(column));
      for (const { host, person, who } of cards) {
        const what = `the margin card asked by ${who}, at a ${column} px column`;
        await holdsMenuCopy(host, what, { person, widths: [] });
        await expect(frameHead(host).locator(COPIED)).toHaveCount(0);
        await frameHead(host).locator(HEAD_MORE).click();
      }
    }
  } finally {
    await alice.close();
  }
});

/** A read-only decision block's header above its resolution record: the urgency and
 * `Decision`, on one line at every width. */
const CARDED_BLOCK: Drawn = {
  fields: { decision: "strong", urgency: "[data-dispatch-ask-pill]" },
  lines: [[0, 1, 1]],
  row: "header",
};

const RECORD_ANCHOR = "[data-ask-anchor]";

function settledSweeps(turn: Locator, what: string): Sweep[] {
  return [
    ...frameSweeps(turn, what, { settled: true }),
    {
      drawn: { fields: { quote: "blockquote" }, row: RECORD_ANCHOR, sized: CARD_FRAME },
      header: turn.locator(RECORD_ANCHOR).first(),
      what: `${what}: source quote`,
    },
  ];
}

const BLOCKS =
  'Intro.\n\n:::ask{#yours urgency="blocking" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n\n:::ask{#theirs urgency="high" multiple="false" state="open"}\nWhich mirror?\n\n- Left\n- Right\n:::\n\n:::ask{#answered urgency="high" multiple="false" state="open"}\nShip it?\n\n- Ship\n- Hold\n:::\n\n:::ask{#declined urgency="high" multiple="false" state="open"}\nWho signs?\n\n- Owner\n- Planner\n:::\n';

// SLOW(>=2s): two issues of decision blocks seeded and indexed, each issue page loaded once, and
// eleven headers swept through 187 widths, those of each page together.
test("a decision block's headers hold their layout from 216 px to their widest, open, answered, declined and resolved, and on a closed issue @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const open = await createIssue({ project: "CORE", spec: BLOCKS, title: "Open blocks" }, asker);
  const yours = await indexedBlockAsk(open.key, "yours");
  const theirs = await indexedBlockAsk(open.key, "theirs");
  const reply = await createComment(open.key, {
    ask_id: theirs.id,
    body: "Which mirror do you mean?",
  });
  const answered = await indexedBlockAsk(open.key, "answered");
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"], text: "Ship it." });
  const declined = await indexedBlockAsk(open.key, "declined");
  await declineAsk(declined.id, { note: "Ask the release owner." });
  // A closed issue's answered block draws its own header; its resolved block, whose close
  // resolved its ask, draws the resolution's record under a carded header.
  const closed = await createIssue(
    { project: "CORE", spec: BLOCKS, title: "Closed blocks" },
    asker
  );
  const closedAnswered = await indexedBlockAsk(closed.key, "answered");
  await answerAsk(closedAnswered.id, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "Ship it.",
  });
  await indexedBlockAsk(closed.key, "yours");
  await patchIssue(closed.key, { status: "done" });
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${open.key}`);
    // The four blocks stand on the page at once, each with its own header and the card or record
    // under it, so all eight headers are swept together.
    const openSweeps: Sweep[] = [];
    for (const [id, ask, state, label] of [
      ["yours", yours, "waiting on you", "Open"],
      ["theirs", theirs, "an agent's turn", "Open"],
      ["answered", answered, "answered", "Answered"],
      ["declined", declined, "declined", "Declined"],
    ] as const) {
      const block = documentEditor(page).locator(`[data-dispatch-ask-block="${id}"]`);
      await expectHosted(block);
      const header = block.locator("header[data-ask-header]");
      const head = frameHead(block);
      const settled = label !== "Open";
      if (settled) {
        await expect(head.locator("[data-ask-head-status] [data-ask-state]")).toHaveText(label);
      } else {
        await expect(header).toHaveAttribute("data-ask-state", "open");
      }
      const name = `Copy reference dispatch://${open.key}/ask/${ask.id}`;
      await head.locator(HEAD_MORE).click();
      await expect(block.getByRole("menuitem", { name, exact: true })).toHaveCount(1);
      await expect(header.getByRole("menuitem", { name, exact: true })).toBeVisible();
      await head.locator(HEAD_MORE).click();
      if (id === "theirs") {
        await expect(
          block.getByRole("button", {
            exact: true,
            name: `Copy reference dispatch://${open.key}/comment/${reply.id}`,
          })
        ).toHaveCount(1);
      }
      openSweeps.push(
        {
          drawn: { ...headFields(settled), sized: BLOCK_FRAME },
          header: head,
          what: `the block's header, ${state}`,
        },
        {
          drawn: { ...bylineFields(false, true), sized: BLOCK_FRAME },
          header: await blockByline(block),
          what: `the block's byline, ${state}`,
        }
      );
    }
    await holdsTogether(openSweeps);

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
    const resolvedBlock = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expect(resolvedBlock.locator("header [data-ask-state-label]")).toHaveText("Resolved");
    await expect(resolvedBlock.locator("[data-ask-record-row]")).toContainText("Withdrawn");
    await holdsTogether([
      {
        drawn: ANSWERED_BLOCK,
        header: answeredBlock.locator("header[data-ask-header]"),
        what: "a closed issue's answered block",
      },
      {
        drawn: CARDED_BLOCK,
        header: resolvedBlock.locator("header[data-ask-header]"),
        what: "a closed issue's resolved block's header",
      },
      {
        drawn: BLOCK_RECORD,
        header: resolvedBlock.locator("article [data-ask-header]").first(),
        what: "a closed issue's resolved block's record",
      },
    ]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six asks seeded, the Conversation loaded once, and four records swept through 187
// widths each.
test("the answered, resolved, retracted and declined records' headers hold their layout from 216 px to their widest @phone", async ({
  browser,
}) => {
  const { answered, declined, issue, resolved, retracted } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask, label] of [
      ["answered", answered, "Answered"],
      ["resolved", resolved, "Resolved"],
      ["retracted", retracted, "Retracted"],
      ["declined", declined, "Declined"],
    ] as const) {
      const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
      await expect(frameHead(turn).locator("[data-ask-state]")).toHaveText(label);
      await holdsTogether(settledSweeps(turn, `the ${state} record`));
    }
  } finally {
    await alice.close();
  }
});

/** Makes both of the page's copy paths refuse - the Clipboard API and `execCommand("copy")`
 *  (`web/src/lib/clipboard.ts`) - so that a press of a copy control reports a failure, whose
 *  words print the whole reference for the reader to select. */
async function failCopies(page: Page): Promise<void> {
  await page.addInitScript(() => {
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: () => Promise.reject(new Error("refused")) },
    });
    document.execCommand = () => false;
  });
}

/** The failed copy's words, `CopyButton`'s status in its failed state. */
const FAILED_COPY = '[data-copy-status="failed"]';
const COPIED = '[data-copy-status="copied"]';

async function expectSelectableReference(words: Locator, reference: string, what: string) {
  const code = words.locator("code");
  await expect(code).toHaveText(reference);
  expect(
    await code.evaluate((node) => getComputedStyle(node).userSelect),
    `${what}: the reference is text a reader selects`
  ).not.toBe("none");
}

/** The open More menu owns copy feedback; neither success nor failure moves the card underneath. */
async function holdsMenuCopy(
  host: Locator,
  what: string,
  {
    fails = false,
    nativeBlock = false,
    person = false,
    settled = false,
    widths = [NARROWEST, WIDEST],
  }: {
    fails?: boolean;
    nativeBlock?: boolean;
    person?: boolean;
    settled?: boolean;
    widths?: readonly number[];
  } = {}
) {
  const line = nativeBlock ? await blockByline(host) : byline(host);
  const beforeByline = await readsFrame(host, what, person, settled, line);
  if (widths.length !== 0) {
    if (nativeBlock) {
      await holdsAt(frameHead(host), { ...headFields(settled), sized: BLOCK_FRAME }, widths, what);
      await holds(
        line,
        { ...bylineFields(person, true), sized: BLOCK_FRAME },
        `${what}: the decision block's byline`
      );
    } else {
      const sweeps = settled ? settledSweeps(host, what) : frameSweeps(host, what, { person });
      for (const { header, drawn, what } of sweeps) await holdsAt(header, drawn, widths, what);
    }
  }
  const head = frameHead(host);
  await head.locator(HEAD_MORE).click();
  const menu = head.locator("[data-ask-more-menu]");
  const reference = await head.getAttribute("data-ask-copy");
  expect(reference, `${what}: the head's reference`).not.toBeNull();
  const copy = menu.getByRole("menuitem", { name: `Copy reference ${reference}`, exact: true });
  await expect(copy).toBeVisible();
  const fields = {
    ...headFields(settled).fields,
    ...bylineFields(person).fields,
    head: FRAME_HEAD,
    byline: BYLINE,
    copy: "[data-ask-more-menu] [data-copy-ref] button",
  };
  // The open menu and visible copy button establish the baseline before the press.
  const before = await frameBoxes(head, widths, fields);
  await copy.click();
  const feedback = menu.locator(fails ? FAILED_COPY : COPIED);
  if (fails) {
    await expect(feedback).toContainText("Copy failed");
    await expectSelectableReference(feedback, reference ?? "", what);
    // The displayed refusal is settled; these boxes measure its fit at each width.
    const positions = await frameBoxes(head, widths, {
      copy: fields.copy,
      failure: `[data-ask-more-menu] ${FAILED_COPY}`,
      menu: "[data-ask-more-menu]",
    });
    for (const [index, { copy, failure, menu }] of positions.entries()) {
      const at = index === 0 ? "its host width" : `${widths[index - 1]} px`;
      expect
        .soft(failure.top, `${what} at ${at}: failure has its own row below copy`)
        .toBeGreaterThanOrEqual(copy.bottom - 1);
      expect
        .soft(failure.bottom, `${what} at ${at}: the failure fits inside More`)
        .toBeLessThanOrEqual(menu.bottom + 1);
      expect
        .soft(failure.left, `${what} at ${at}: the failure fits the menu's left edge`)
        .toBeGreaterThanOrEqual(menu.left - 1);
      expect
        .soft(failure.right, `${what} at ${at}: the failure fits the menu's right edge`)
        .toBeLessThanOrEqual(menu.right + 1);
    }
  } else {
    await expect(feedback).toHaveText("Copied");
    await expect(copy.locator("[data-copy-mark]")).toBeVisible();
  }
  const after = await frameBoxes(head, widths, fields);
  const afterByline = await readAtHostWidth(line, bylineFields(person));
  expect.soft(afterByline.failures, `${what}: byline during copy feedback`).toEqual([]);
  expect
    .soft(afterByline.lines, `${what}: copy feedback adds no byline line`)
    .toBe(beforeByline.lines);
  await expect(feedback, `${what}: feedback was still present when measured`).toHaveCount(1);
  for (const [index, was] of before.entries()) {
    const is = after[index];
    if (is === undefined) throw new Error(`${what}: no layout reading after copy`);
    const afterFields: Readonly<Record<string, typeof is.head>> = is;
    const at = index === 0 ? "its host width" : `${widths[index - 1]} px`;
    for (const [name, from] of Object.entries(was)) {
      const to = afterFields[name];
      const movement =
        to === undefined
          ? Infinity
          : Math.max(
              Math.abs(to.left - is.head.left - (from.left - was.head.left)),
              Math.abs(to.top - is.head.top - (from.top - was.head.top)),
              Math.abs(to.width - from.width),
              Math.abs(to.height - from.height)
            );
      expect
        .soft(movement, `${what} at ${at}: ${name} stays in place during copy feedback`)
        .toBeLessThanOrEqual(1);
    }
  }
}

/** Presses `header`'s copy control on a page whose copies fail (`failCopies`), and holds it at
 *  the narrowest and the widest width a sweep reads: the failure's words stand on a line of
 *  their own under the copy control's line, inside the header and over no part of it
 *  (`Drawn.alone`, and the reader's own checks); the label and the copy control stand where they
 *  stood before the press; and the reference in the words is the header's own, as text a reader
 *  selects. */
async function holdsFailedCopy(header: Locator, drawn: Drawn, what: string): Promise<void> {
  const widths = [NARROWEST, WIDEST] as const;
  const before = await holdsAt(header, drawn, widths, `${what}, before its copy`);
  await header.locator(HEAD_MORE).click();
  const copy = header.getByRole("menuitem", { name: /^Copy reference / });
  const copyBox = { copy: "[data-ask-more-menu] [data-copy-ref] button" };
  await expect(copy).toBeVisible();
  // The visible menu item is the baseline before the clipboard refusal.
  const beforeCopy = await frameBoxes(header, widths, copyBox);
  await copy.click();
  const words = header.locator(FAILED_COPY);
  await expect(words).toContainText("Copy failed");
  const after = await holdsAt(header, drawn, widths, `${what}, its copy failed`);
  // The refusal is visible and measured at both widths before comparing its boxes.
  const afterCopy = await frameBoxes(header, widths, {
    ...copyBox,
    failure: `[data-ask-more-menu] ${FAILED_COPY}`,
    menu: "[data-ask-more-menu]",
  });
  for (const [index, positions] of afterCopy.entries()) {
    const { copy: button, failure, menu } = positions;
    const prior = beforeCopy[index]?.copy;
    const at = index === 0 ? "its host width" : `${widths[index - 1]} px`;
    if (prior === undefined) throw new Error(`${what}: no initial copy box at ${at}`);
    expect
      .soft(failure.top, `${what} at ${at}: failure lies below copy`)
      .toBeGreaterThanOrEqual(button.bottom - 1);
    expect
      .soft(failure.bottom, `${what} at ${at}: failure fits below`)
      .toBeLessThanOrEqual(menu.bottom + 1);
    expect
      .soft(failure.left, `${what} at ${at}: failure fits on the left`)
      .toBeGreaterThanOrEqual(menu.left - 1);
    expect
      .soft(failure.right, `${what} at ${at}: failure fits on the right`)
      .toBeLessThanOrEqual(menu.right + 1);
    expect
      .soft(
        Math.max(Math.abs(prior.left - button.left), Math.abs(prior.top - button.top)),
        `${what} at ${at}: copy stays in place`
      )
      .toBeLessThanOrEqual(1);
  }
  // Where each stands in the header, from its top left corner: the press scrolls the header
  // into view, which moves the page under it.
  for (const [index, width] of widths.entries()) {
    const ahead = before[index];
    const behind = after[index];
    for (const name of ["label", "copy"]) {
      const was = ahead?.fields[name]?.span;
      const is = behind?.fields[name]?.span;
      expect
        .soft(
          ahead === undefined || behind === undefined || was == null || is == null
            ? Number.POSITIVE_INFINITY
            : Math.max(
                Math.abs(is.left - behind.head.left - (was.left - ahead.head.left)),
                Math.abs(is.top - behind.head.top - (was.top - ahead.head.top))
              ),
          `${what} at ${width} px: the ${name} stands where it stood before the copy`
        )
        .toBeLessThanOrEqual(1);
    }
  }
  // The open header stood through the sweep, so read its unchanged reference.
  const reference = await header.getAttribute("data-ask-copy");
  expect(reference, `${what}: the header's reference`).not.toBeNull();
  await expectSelectableReference(words, reference ?? "", what);
}

// SLOW(>=2s): six asks and two issues of decision blocks seeded, the Inbox, three issue pages and
// the Conversation each loaded once, and six headers read at two widths before and after a copy
// that fails.
test("a failed copy's words stand on a line of their own under the header's first line, inside the header, with the reference selectable, in the Inbox card, the margin card, a decision block and the records @phone", async ({
  browser,
}, testInfo) => {
  const { answered, closed, issue, open, openBlock, resolved, yours } = await seedCopyPlaces();
  const { alice, page } = await alicePage(browser);
  try {
    await failCopies(page);
    await page.goto("/");
    const card = await askCard(page, yours.id);
    await holdsMenuCopy(card, "the Inbox card", { fails: true });

    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await setSheet(page, testInfo.project.name, true);
    await holdsMenuCopy(marginCard(page, yours.id), "the margin card", { fails: true });

    await page.goto(`/issues/${open.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expectHosted(block);
    await expect(frameHead(block)).toHaveAttribute(
      "data-ask-copy",
      `dispatch://${open.key}/ask/${openBlock.id}`
    );
    await holdsMenuCopy(block, "a decision block's card", { fails: true, nativeBlock: true });

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
    await holdsFailedCopy(
      answeredBlock.locator("header[data-ask-header]"),
      ANSWERED_BLOCK,
      "a closed issue's answered block"
    );

    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask] of [
      ["answered", answered],
      ["resolved", resolved],
    ] as const) {
      await holdsMenuCopy(page.locator(`[data-turn="ask:${ask.id}"]`), `the ${state} record`, {
        fails: true,
        settled: true,
      });
    }
  } finally {
    await alice.close();
  }
});

/** Presses `header`'s copy control on a page whose copies land, and holds the header to what it
 *  drew before the press while "Copied" shows: at the width its host draws it and at the
 *  narrowest and the widest width a sweep reads, the same lines and the same box, each field
 *  where it stood, and the reader's checks green, the copy control on the kind's line among
 *  them; the confirmation is the check mark in the control's own box, and "Copied" its status.
 *  The readings are taken in the 1.5 s the status shows, and the row says so if it had gone. */
async function holdsCopied(header: Locator, drawn: Drawn, what: string): Promise<void> {
  await header.locator(HEAD_MORE).click();
  const widths = [NARROWEST, WIDEST] as const;
  const read = async (when: string) => {
    const host = await readAtHostWidth(header, drawn);
    expect.soft(host.failures, `${what}, ${when}, at its host's width`).toEqual([]);
    return [host, ...(await holdsAt(header, drawn, widths, `${what}, ${when}`))];
  };
  const before = await read("before its copy");
  const copy = header.getByRole("menuitem", { name: /^Copy reference / });
  const copyBox = {
    copy: "[data-ask-more-menu] [data-copy-ref] button",
    head: "header[data-ask-header]",
  };
  await expect(copy).toBeVisible();
  // The visible copy item and header provide the baseline before the press.
  const beforeCopy = await frameBoxes(header, widths, copyBox);
  await copy.click();
  const status = header.locator('[data-copy-status="copied"]');
  await expect(status).toHaveText("Copied");
  // Read at once, not waited for: the readings below are taken in the 1.5 s the status shows,
  // whether or not the control draws its mark.
  const marked = await header.locator("[data-copy-ref] button [data-copy-mark]").isVisible();
  const after = await read("while it says Copied");
  // Copied is already shown; this samples the native block before the feedback expires.
  const afterCopy = await frameBoxes(header, widths, copyBox);
  for (const [index, { copy: to, head }] of afterCopy.entries()) {
    const from = beforeCopy[index];
    if (from === undefined) throw new Error(`${what}: no initial copy box`);
    expect
      .soft(
        Math.max(
          Math.abs(to.left - head.left - (from.copy.left - from.head.left)),
          Math.abs(to.top - head.top - (from.copy.top - from.head.top)),
          Math.abs(to.width - from.copy.width),
          Math.abs(to.height - from.copy.height)
        ),
        `${what}: the copy button stays in place`
      )
      .toBeLessThanOrEqual(1);
  }
  await expect(status, `${what}: its readings were taken while it said Copied`).toHaveCount(1);
  expect
    .soft(marked, `${what}: the copy control draws its check mark while it says Copied`)
    .toBe(true);
  for (const [index, was] of before.entries()) {
    const is = after[index];
    const at = index === 0 ? "its host's width" : `${widths[index - 1]} px`;
    if (is === undefined) continue;
    expect
      .soft(is.lines, `${what} at ${at}: the lines it draws while it says Copied`)
      .toBe(was.lines);
    expect
      .soft(
        Math.abs(is.head.bottom - is.head.top - (was.head.bottom - was.head.top)),
        `${what} at ${at}: the header's height while it says Copied`
      )
      .toBeLessThanOrEqual(1);
    for (const [name, field] of Object.entries(was.fields)) {
      const from = field.span;
      const to = is.fields[name]?.span;
      expect
        .soft(
          from == null || to == null
            ? Number.POSITIVE_INFINITY
            : Math.max(
                Math.abs(to.left - is.head.left - (from.left - was.head.left)),
                Math.abs(to.top - is.head.top - (from.top - was.head.top)),
                Math.abs(to.right - to.left - (from.right - from.left))
              ),
          `${what} at ${at}: the ${name} stands where it stood before the copy`
        )
        .toBeLessThanOrEqual(1);
    }
  }
}

// SLOW(>=2s): six asks, a person's ask and two issues of decision blocks seeded, the Inbox,
// three issue pages and the Conversation each loaded once, and eight headers read at three
// widths before and while a copy confirms.
test("a press of the copy control changes no line of the header and moves no part of it, and confirms in the control's own box, in the Inbox card, the margin card, a decision block and the records, for a person and an agent asker @phone", async ({
  browser,
}, testInfo) => {
  const { answered, closed, issue, open, resolved, yours } = await seedCopyPlaces();
  const person = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "the release" },
      question: "Who keeps the release notes?",
    },
    { login: "bob" }
  );
  // Chromium writes the clipboard only once it is granted; WebKit and Firefox take no such grant,
  // and write it on the press's own gesture.
  const { alice, page } = await alicePage(
    browser,
    browser.browserType().name() === "chromium"
      ? { permissions: ["clipboard-read", "clipboard-write"] }
      : {}
  );
  try {
    await page.goto("/");
    for (const [who, ask, isPerson] of [
      ["an agent", yours, false],
      ["a person", person, true],
    ] as const) {
      await holdsMenuCopy(await askCard(page, ask.id), `the Inbox card asked by ${who}`, {
        person: isPerson,
      });
    }

    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await setSheet(page, testInfo.project.name, true);
    for (const [who, ask, isPerson] of [
      ["an agent", yours, false],
      ["a person", person, true],
    ] as const) {
      await holdsMenuCopy(marginCard(page, ask.id), `the margin card asked by ${who}`, {
        person: isPerson,
      });
    }

    await page.goto(`/issues/${open.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expectHosted(block);
    await holdsMenuCopy(block, "a decision block's card", { nativeBlock: true });

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
    await holdsCopied(
      answeredBlock.locator("header[data-ask-header]"),
      ANSWERED_BLOCK,
      "a closed issue's answered block"
    );

    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask] of [
      ["answered", answered],
      ["resolved", resolved],
    ] as const) {
      await holdsMenuCopy(page.locator(`[data-turn="ask:${ask.id}"]`), `the ${state} record`, {
        settled: true,
      });
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one ask seeded and backdated, the issue page loaded once at 1280 px in German, and
// its header read at each of six widths of the margin column.
test("in German the margin card's header, as the reader narrows its column to 280 px, keeps the localized age with the asker below the controls", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start.\n",
    title: "German margin",
  });
  const agent = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "replays the ledger" }, question: "Who replays it?" },
    asker
  );
  await sql(`update asks set created_at = now() - interval '23 hours' where id = '${agent.id}'`);
  // German's short time ("vor 23 Std.") is wider than English's.
  const alice = await asUser(browser, "alice", { locale: "de-DE" });
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now());
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await expectRootFont(page, DEFAULT_FONT);
    const handle = marginResizeHandle(page);
    await expect(handle).toHaveAttribute("aria-valuenow", String(DEFAULT_MARGIN_WIDTH));
    const host = marginCard(page, agent.id);
    await expect(byline(host).locator("time")).toContainText("vor 23 Std.", { useInnerText: true });
    for (let column = DEFAULT_MARGIN_WIDTH; ; ) {
      const what = `the margin card in German, at a ${column} px column`;
      const reading = await readsFrame(host, what);
      expect(
        reading.head.right - reading.head.left,
        `${what}: the byline is under 32rem`
      ).toBeLessThan(ASK_BODY_WIDE);
      const name = drawnField(reading, "asker");
      expect
        .soft(name.drawn, `${what}: the complete asker name is drawn`)
        .toBeGreaterThanOrEqual(name.whole - 0.5);
      if (column === MIN_MARGIN_WIDTH) break;
      column = Math.max(column - MARGIN_WIDTH_STEP, MIN_MARGIN_WIDTH);
      await handle.press("ArrowRight");
      await expect(handle).toHaveAttribute("aria-valuenow", String(column));
    }
  } finally {
    await alice.close();
  }
});

/** The rows run with touch on at two viewport widths: one pixel under the shell's compact
 *  width at the 16 px default (`COMPACT_VIEWPORT_WIDTH`), which is also under `xl` at
 *  `LARGE_FONT`, and at `xl`. With a coarse pointer (touch), the 44 px touch floor applies
 *  under `xl` and outranks each control's own size. At `xl` each control draws its own box. */
const XL_SIDES = [COMPACT_VIEWPORT_WIDTH - 1, XL * LARGE_FONT] as const;

/** Checks that the touch-enabled rows draw the root at `LARGE_FONT` and the copy control
 *  at 44 px under `xl`, where the coarse pointer triggers the touch floor. At `xl` the copy
 *  control draws its own box. A row that read at the browser's own size, or on the other side
 *  of the touch floor, fails here rather than passing for this one. */
async function readsAtLargeFont(header: Locator, compact: boolean): Promise<void> {
  await expectRootFont(header.page(), LARGE_FONT);
  const copy = header.locator(COPY).first();
  await expect(copy).toBeVisible();
  if (compact) await expect(copy).toHaveCSS("min-height", "44px");
  else await expect(copy).not.toHaveCSS("min-height", "44px");
}

async function holdsFrameAtLargeFont(
  host: Locator,
  what: string,
  widths: readonly number[],
  compact: boolean,
  state: "open" | "changing" | "record" = "open"
) {
  const head = frameHead(host);
  const more = head.locator(HEAD_MORE);
  await more.click();
  await readsAtLargeFont(head.locator("[data-ask-more-menu]"), compact);
  await more.click();
  const sweeps =
    state === "record"
      ? settledSweeps(host, what)
      : frameSweeps(host, what, { settled: state === "changing" });
  for (const { header, drawn, what } of sweeps) await holdsAt(header, drawn, widths, what);
}

// SLOW(>=2s): six asks seeded, then on each side of `xl` the Inbox, the Conversation and the
// issue page each loaded once, and eleven headers read at the narrow sample and switch widths.
test("at a 20 px default font the cards' and records' headers hold their layout at a narrow sample and just under and at each layout switch, on both sides of xl", async ({
  browser,
}) => {
  const { answered, declined, issue, resolved, retracted, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser, { hasTouch: true });
  try {
    await setDefaultFont(page, LARGE_FONT);
    const headSwitch = 44 * LARGE_FONT;
    const widths = [...headerWidths(LARGE_FONT), headSwitch - 1, headSwitch];
    // The shell switches to its compact bar under `xl` at the default font in force
    // (`useDialog.ts`'s `COMPACT_VIEWPORT_QUERY`, `(width < 80rem)`), as the touch floor does:
    // here under `XL * LARGE_FONT`.
    for (const viewport of XL_SIDES) {
      const compact = viewport < XL * LARGE_FONT;
      const at = `at ${viewport} px with a ${LARGE_FONT} px default font`;
      await page.setViewportSize({ height: 900, width: viewport });

      await page.goto("/");
      for (const [state, ask] of [
        ["waiting on you", yours],
        ["an agent's turn", theirs],
      ] as const) {
        // The Inbox splits in pixels, so both sides of xl at this font draw its reading column.
        const host = await askCard(page, ask.id);
        await holdsFrameAtLargeFont(host, `the Inbox card, ${state}, ${at}`, widths, compact);
      }

      await page.goto(`/issues/${issue.key}/conversation`);
      for (const [state, ask] of [
        ["waiting on you", yours],
        ["an agent's turn", theirs],
      ] as const) {
        const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
        await holdsFrameAtLargeFont(turn, `the compact card, ${state}, ${at}`, widths, compact);
      }
      for (const [state, ask, label] of [
        ["answered", answered, "Answered"],
        ["resolved", resolved, "Resolved"],
        ["retracted", retracted, "Retracted"],
        ["declined", declined, "Declined"],
      ] as const) {
        const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
        await expect(frameHead(turn).locator("[data-ask-state]")).toHaveText(label);
        await holdsFrameAtLargeFont(turn, `the ${state} record, ${at}`, widths, compact, "record");
      }
      await holdsFrameAtLargeFont(
        await changing(page.locator(`[data-turn="ask:${answered.id}"]`)),
        `the compact card, answered, while the answer changes, ${at}`,
        widths,
        compact,
        "changing"
      );

      await page.goto(`/issues/${issue.key}`);
      await page.getByRole("tab", { name: "Spec" }).click();
      // Under `xl` the margin is the review sheet over the document, drawn shut until the reader
      // opens it; from `xl` it is the column beside the document.
      if (compact) {
        const sheet = page.getByTestId("margin-sheet");
        await expect(sheet).toHaveAttribute("data-expanded", "false");
        await page.getByRole("button", { name: /^Open review panel/ }).click();
        await expect(sheet).toHaveAttribute("data-expanded", "true");
      }
      for (const [state, ask] of [
        ["waiting on you", yours],
        ["an agent's turn", theirs],
      ] as const) {
        await holdsFrameAtLargeFont(
          marginCard(page, ask.id),
          `the margin card, ${state}, ${at}`,
          widths,
          compact
        );
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one decision block seeded, answered and its issue closed, then on each side of `xl`
// the issue page loaded once and its block's header read at the narrow sample and switch widths.
test("at a 20 px default font a closed issue's answered block's header holds its layout at a narrow sample and just under and at each layout switch, on both sides of xl", async ({
  browser,
}) => {
  const { issue } = await seedAnsweredBlock();
  await patchIssue(issue.key, { status: "done" });
  const { alice, page } = await alicePage(browser, { hasTouch: true });
  try {
    await setDefaultFont(page, LARGE_FONT);
    // The shell switches to its compact bar under `xl` at the default font in force
    // (`useDialog.ts`'s `COMPACT_VIEWPORT_QUERY`, `(width < 80rem)`), as the touch floor does:
    // here under `XL * LARGE_FONT`.
    for (const viewport of XL_SIDES) {
      const compact = viewport < XL * LARGE_FONT;
      await page.setViewportSize({ height: 900, width: viewport });
      await page.goto(`/issues/${issue.key}`);
      const header = documentEditor(page).locator(
        '[data-dispatch-ask-block="decide"] header[data-ask-header]'
      );
      await expect(header.locator("[data-dispatch-ask-answered]")).toBeVisible();
      await header.locator(HEAD_MORE).click();
      await readsAtLargeFont(header, compact);
      await header.locator(HEAD_MORE).click();
      await holdsAt(
        header,
        atRem(ANSWERED_BLOCK, LARGE_FONT),
        headerWidths(LARGE_FONT),
        `a closed issue's answered block, at ${viewport} px with a ${LARGE_FONT} px default font`
      );
    }
  } finally {
    await alice.close();
  }
});
