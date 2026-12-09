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

import {
  DEFAULT_MARGIN_WIDTH,
  MARGIN_WIDTH_STEP,
  MIN_MARGIN_WIDTH,
} from "../web/src/features/margin/margin-width";
import { relativeTimeLabel } from "../web/src/features/refs/relative-time";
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
import {
  type Drawn,
  drawnField,
  firstLine,
  holds,
  holdsAt,
  hostWidth,
  NARROWEST,
  type Reading,
  readAtHostWidth,
  SWEPT_WIDTHS,
  WIDEST,
} from "./ask-header-reader";
import {
  ANSWERED_BLOCK,
  ASK_BODY_STACKED,
  ASK_BODY_WIDE,
  asker,
  CARD_BYLINE,
  CARD_HEAD,
  CARD_INSET,
  cardBodyWidths,
  containerWidth,
  DEFAULT_FONT,
  planner,
  resetToPlanner,
  seedAnsweredBlock,
} from "./ask-header-rows";
import { expectRootFont, LARGE_FONT, setDefaultFont, XL } from "./default-font";
import { documentEditor, indexedBlockAsk, marginCard, setSheet } from "./editor";
import { askCard, selectRow } from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { marginResizeHandle } from "./issue-page";
import { sql } from "./psql";
import { settledValue } from "./settled";
import { asUser } from "./users";

/**
 * One ask header, with the same fields, wherever an ask is drawn, and each place
 * keeping its own layout. Each place below draws every state it draws, and each header is swept
 * through its own width, from 216 px to the widest it is drawn at, 4 px at a time, the way a host
 * of that width would draw it: the header reads its own width (`@container`) and nothing else,
 * so a host can only change the header's width. At every step the row asserts seven things of
 * what the page draws:
 *
 * - no drawn part of the header overlaps another;
 * - no drawn part crosses the header's own edge, read from the text's own ranges, clipped where
 *   a box clips it, and never from the box around the text: a time spilling out of a `min-w-0`
 *   box that has shrunk to nothing is drawn outside that box, and the box alone says nothing;
 * - the copy control is on the first line, the line of the row's first part;
 * - every field the header draws there is drawn and visible, a name that truncates keeping at
 *   least 12 px of itself;
 * - the row draws the lines its place's layout draws at that width (`Lines`), so a header
 *   stacked into rows where its place draws one line fails, as a header that never wraps does;
 *   where it draws one line, every part of the row stands on it, each starting above the foot
 *   of every other;
 * - the words of the row's first line - the kind, who asked, the live link's arrow, the time,
 *   the label and the dots between them - stand on one baseline, within a pixel of the first
 *   one's, whatever the height of the boxes beside them;
 * - no line of the row starts or ends on a dot, and no two dots stand side by side with nothing
 *   drawn between them, each line read from what is drawn on it, clipped where a box clips it.
 *
 * Each project sweeps at its own size of control: the desktop's 32 px boxes and the phone's
 * 44 px touch boxes. Every button is a 44 px touch box below `xl` where a pointer is coarse,
 * as on a phone (`web/src/styles.css`). At a 16 px default font `xl` is 1280 px, so the phone
 * sweeps up to 960 px to cover a tablet-width header with the same touch boxes.
 *
 * One row holds the margin card at the widths the margin column draws it at alone, from its own
 * width at a 1280 px window up, for an agent asker with its role control and the widest times a
 * card says in its short form: its byline one line, while a reader changes an answer too.
 * Another narrows the margin column with its own handle down to 280 px and widens it again, for
 * a person asker and an agent asker: the byline one line at every column, the asker's name whole
 * where it fits and cut where it does not.
 *
 * The sweeps read at that 16 px default. Two rows read again at a reader's own 20 px one, set
 * through Chromium's `Page.setFontSizes` and so run under `chromium` alone, where every `rem` is
 * 20 px and every width a header's layout switches at moves with it: the ask body's 20rem
 * (`ASK_BODY_STACKED`) and 32rem (`ASK_BODY_WIDE`), and the one container size `styles.css`'s
 * `@theme` names (`--container-ask-block-line`), all read from `e2e/ask-header-rows.ts`. They
 * read each header just under and at each of those widths alone rather than every width, on both
 * sides of the touch floor, which switches at `xl` and so moves with the font too - at 1279 px,
 * under the shell's compact width at the 16 px default and so under `xl` at 20 px as well, and at
 * `xl` (`XL_SIDES`) - and hold the same seven assertions there.
 *
 * The rows that read headers at the one width a reader meets each at are
 * `e2e/ask-header-at-width.e2e.ts`'s, and hold the same seven assertions there. What the rows of
 * both files share - the session that asks, the answered block they seed, the widths a layout
 * switches at and what a card's and that block's headers draw - is `e2e/ask-header-rows.ts`'s.
 *
 * Each row's failures name the widths they were read at.
 */

test.beforeEach(resetToPlanner);

/** The widths a layout switches at, at a root whose `rem` is `rem` px, just under each and at
 *  it: 20rem of ask body (`ASK_BODY_STACKED`), 32rem, under which the byline's parts wrap
 *  (`ASK_BODY_WIDE`), and the decision block header's container size. */
function switchWidths(rem: number): number[] {
  return [
    (ASK_BODY_STACKED / DEFAULT_FONT) * rem,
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

/** Sweeps the two places a card draws its header at: its frame's head (`CARD_HEAD`) and its
 *  byline (`CARD_BYLINE`), each held to the sweep's seven checks at every width. A card a
 *  decision block hosts draws no head - the block's own frame stands over it (`AskCard`'s
 *  `inBlock`) - so that card is swept by its byline alone. The head draws the kind and the
 *  state, the byline who asked and when, and the copy control stands in the head's "⋯" menu (the
 *  design's Part 2, 9.2 rows 1, 2 and 4). */
async function holdsCard(host: Locator, what: string): Promise<void> {
  const head = host.locator("[data-ask-card-head]").first();
  // Whether a card draws a head is settled by what hosts it, not by a read of its own: a card
  // a decision block hosts draws none, and every other card draws one with its frame.
  if ((await head.count()) > 0) {
    await holds(head, CARD_HEAD, `${what}: the card's head`);
  }
  await holds(host.locator("[data-ask-byline]").first(), CARD_BYLINE, `${what}: the card's byline`);
}

/** An open issue holding every state a card and a record draw, each ask anchored in the spec and
 *  asked by the long-titled session: one waiting on the reader, blocking, so its card draws the
 *  urgency notch; one whose turn the reader's question handed back to the session; one the
 *  reader answered, high, so its record draws the notch too; one the reader resolved; one the
 *  session retracted, whose label is the longest word a resolution draws; and one the reader
 *  declined to answer, through the route the card's **Decline to answer** writes to. */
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
  await indexedBlockAsk(open.key, "yours");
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
  return { ...asks, closed, open };
}

/** Opens a page as alice with its clock held 59 minutes after the seed, so every time a header
 *  draws reads "59 minutes ago", the widest time it draws in its first day. */
async function alicePage(browser: Browser, options: BrowserContextOptions = {}) {
  const alice = await asUser(browser, "alice", options);
  const page = await alice.newPage();
  await page.clock.setFixedTime(Date.now() + 59 * 60_000);
  return { alice, page };
}

/** The card a record turns into while its answerer changes the answer: the card, whose head
 *  names the answered state and which draws no turn. */
async function changing(host: Locator): Promise<Locator> {
  await host.getByRole("button", { name: "Change answer" }).click();
  await expect(host.getByRole("button", { name: "Save answer" })).toBeVisible();
  return host;
}

// SLOW(>=2s): six asks seeded, then the Inbox and the Answers page each loaded once and three
// headers swept through 187 widths each.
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
      const card = await askCard(page, ask.id);
      await holdsCard(card, `the Inbox card, ${state}`);
    }
    // Change answer remains on the existing Answered by you page.
    await page.goto("/answers");
    await page
      .locator(`[data-answer-row="${answered.id}"]`)
      .getByRole("button", { name: "Change answer" })
      .click();
    const card = page.locator(`[data-answer-card="${answered.id}"]`);
    await expect(card.getByRole("button", { name: "Save answer" })).toBeVisible();
    await holdsCard(card, "the Inbox card, answered, while the answer changes");
  } finally {
    await alice.close();
  }
});

/** A question of several sentences, so its words fill every line the card gives them. */
const LONG_QUESTION =
  "The mirror replays the ledger on every cold start, and the replay takes about forty minutes on the largest shard. The budget holds until the window closes, but a second replay inside the same window would overrun it. Should the mirror skip the replay when the ledger has not changed since its last snapshot, or replay it anyway and move the window?";

/** What an ask card's byline draws at each body width a row reads it at
 *  (`firstLineFailures`): each width where the question's words do not stand under the byline
 *  across the body's whole width. `main` also read the bullet's dot beside the line; the card
 *  draws no bullet of its own now - the byline's avatar is the mark of its first line and the
 *  kind stands in the card's head (CR-4; c-fixes row 14; the design's Part 5, 21.2 rule 1) - so
 *  there is no dot to centre. */
interface FirstLineReading {
  readonly words: readonly string[];
}

/**
 * Reads, in the page, an ask card's byline (`node`, its `[data-ask-byline]`) at each body width
 * of `widths`, sizing the ask body as a sweep does (`ask-header-reader.ts`'s `readHeader`) and
 * putting the body's own `style` back afterwards. At each width the byline - the asker's
 * avatar, their name, "· asked" and the time - stands above the question's words, its foot at
 * or above their top, within half a pixel, and the words take the body's whole width, within a
 * pixel. The question is the element the card draws straight under its byline
 * (`ask-body/AskBody.tsx`'s `rest`, where the byline is the first line).
 */
function firstLineFailures(
  node: Element,
  { widths }: { widths: readonly number[] }
): FirstLineReading {
  const line = node as HTMLElement;
  const body = line.closest<HTMLElement>("[data-ask-body]");
  const words = line.nextElementSibling;
  if (!line.matches("[data-ask-byline]") || body == null || words == null) {
    throw new Error("the card draws no byline, body or question");
  }
  // Run in the page by `evaluate`: the body's own style, kept so the sweep can put it back.
  const style = body.getAttribute("style");
  try {
    const placed: string[] = [];
    for (const width of widths) {
      body.style.width = `${width}px`;
      body.style.maxWidth = "none";
      body.style.minWidth = "0px";
      body.style.flex = "none";
      const room = body.getBoundingClientRect().width;
      const taken = words.getBoundingClientRect();
      const over = line.getBoundingClientRect().bottom - taken.top;
      if (Math.abs(taken.width - room) > 1) {
        placed.push(
          `${width} px: the words take ${Math.round(taken.width)} px of the ${Math.round(room)} px body`
        );
      }
      if (over > 0.5) {
        placed.push(
          `${width} px: the byline's foot stands ${over.toFixed(1)} px under the words' top`
        );
      }
    }
    return { words: placed };
  } finally {
    if (style === null) body.removeAttribute("style");
    else body.setAttribute("style", style);
  }
}

/**
 * The Inbox card's byline for a long question, at each width a sweep reads, asked twice: by an
 * agent session with a long name - the long-titled session, acting for alice (" (for alice)",
 * its write made through alice's personal token) - and by a person, bob, whose name is short.
 * At every width the byline stands above the question's words and the words take the body's
 * whole width. Each card's byline holds the sweep's rules at the same widths (`CARD_BYLINE`), and
 * so does the card's head over it (`CARD_HEAD`).
 */
// SLOW(>=2s): two asks seeded, one through a personal token, the Inbox loaded once, and each
// byline read at 187 widths twice: where the question stands, then the sweep's rules.
test("an open ask's byline stands above the question, and the question takes the body's whole width, from 216 px to its widest, for a long and a short asker's name @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long header end" });
  const token = await mintAgentToken("ask-header-sweep", "alice");
  const owned = await createAsk(issue.key, { question: LONG_QUESTION }, { ...asker, token });
  const person = await createAsk(issue.key, { question: LONG_QUESTION }, { login: "bob" });
  const { alice, page } = await alicePage(browser);
  // Where a card's question stands under its byline at each width, then the sweep's rules
  // (`holds`, as `what`); `line` names the card's byline in the messages.
  const holdsFirstLine = async (host: Locator, drawn: Drawn, line: string, what: string) => {
    const byline = host.locator("[data-ask-byline]").first();
    const failures = await byline.evaluate(firstLineFailures, { widths: SWEPT_WIDTHS });
    expect.soft(failures.words, `the Inbox card's question under ${line}`).toEqual([]);
    await holds(byline, drawn, `${what}: the card's byline`);
    await holds(
      host.locator("[data-ask-card-head]").first(),
      CARD_HEAD,
      `${what}: the card's head`
    );
  };
  try {
    await page.goto("/");
    const ownedCard = await askCard(page, owned.id);
    const ownedName = ownedCard.locator("[data-ask-byline] [data-one-line-name]");
    await expect(ownedName).toContainText(`${planner.title} (for alice)`);
    // The agent's name is one line of its own, cut with an ellipsis (`data-one-line-name`),
    // whatever it holds, so the " (for alice)" suffix costs the byline no line and it draws what
    // every card's byline draws (row 25 of this part's Verification).
    await holdsFirstLine(
      ownedCard,
      CARD_BYLINE,
      "its long byline",
      "the Inbox card, a long question asked by a long-named agent"
    );

    const personCard = await askCard(page, person.id);
    await expect(personCard.locator("[data-ask-byline] [data-one-line-name]")).toHaveText("bob");
    await holdsFirstLine(
      personCard,
      CARD_BYLINE,
      "a person's short byline",
      "the Inbox card, a long question asked by a person"
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six asks seeded, the Conversation loaded once, and three headers swept through
// 187 widths each.
test("the compact Inbox card's header holds its layout from 216 px to its widest, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask] of [
      ["waiting on you", yours],
      ["an agent's turn", theirs],
    ] as const) {
      await holdsCard(page.locator(`[data-turn="ask:${ask.id}"]`), `the compact card, ${state}`);
    }
    await holdsCard(
      await changing(page.locator(`[data-turn="ask:${answered.id}"]`)),
      "the compact card, answered, while the answer changes"
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six asks seeded, the issue page loaded once, and three headers swept through 187
// widths each.
test("the margin card's header holds its layout from 216 px to its widest, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}, testInfo) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await setSheet(page, testInfo.project.name, true);
    for (const [state, ask] of [
      ["waiting on you", yours],
      ["an agent's turn", theirs],
    ] as const) {
      await holdsCard(marginCard(page, ask.id), `the margin card, ${state}`);
    }
    await holdsCard(
      await changing(marginCard(page, answered.id)),
      "the margin card, answered, while the answer changes"
    );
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

/**
 * The margin card's byline from its width at a 1280 px window up, at the 16 px default font,
 * for an agent asker with its live link, at each age a card's time says in its short form, and
 * the card's head over it in each state that head draws here. Those are two: the urgency of an
 * open ask, whoever's turn it is, and "Answered" on an answered ask while its answerer changes
 * the answer through the card's own Change answer. A body draws its card, and so this head,
 * only while its ask is open or its answer is being changed (`useAskAnswerForm`'s `completed`),
 * and the server closes no answered ask any other way (`closeAskTx`), so every other state -
 * "Resolved", "Withdrawn", "Retracted", "Declined" - is drawn on a record's own head.
 *
 * The byline is one line at every width here, in both states. `main` drew who asked and when
 * beside the state label and the copy control, and the wider "Answered" label took the time's
 * room there, so its header was two lines while a reader changed an answer. Here the state
 * stands in the card's head and the copy control in that head's "⋯" menu (CR-1; the design's
 * Part 2, 9.2 rows 1 and 4), so neither label touches the byline and that exception is gone.
 */
// SLOW(>=2s): six asks seeded, four backdated and one answered, the issue page loaded once at
// 1280 px, and six bylines swept from the margin's own width.
test("the margin card's byline from its width at a 1280 px window up, for an agent asker with its live link, is one line on an open ask asked just now, 45 minutes, 23 hours, 25 hours and 40 days ago, and one line while a reader changes an answer, whose head says Answered", async ({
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
    /** What every byline this row reads draws, and the width of its body. */
    const drawn = async (card: Locator, createdAt: string, what: string): Promise<number> => {
      const byline = card.locator("[data-ask-byline]").first();
      // The asker is the session, drawn as its name linking to its live conversation
      // (`SessionName`'s inline variant), inside the byline's one-line chip.
      await expect(byline.locator("[data-agent-name]")).toBeVisible();
      // The byline says the time in its long form at every width, and its instant is the ask's:
      // the card says the age in words everywhere (the design's Part 2, 9.2 row 4). Each is a
      // check of its own, so a layout that says otherwise still reports its sweep.
      const time = byline.locator("time");
      await expect.soft(time).toHaveAttribute("datetime", createdAt);
      await expect
        .soft(time)
        .toHaveText(relativeTimeLabel(new Date(createdAt), now, "long") ?? "", {
          useInnerText: true,
        });
      // The margin draws the card's body under 32rem, the one width at which this byline's
      // layout switches (`AskBody`'s `@max-[32rem]/ask-body`). The byline draws no kind, and the
      // card's body stands 16 px inside its frame on each side, as its head does (`AskCard`'s
      // `px-4`; the design's Part 5, 21.2 rule 1), so at the margin's default 384 px it is
      // 317 px. What the row holds it to is that width: the card's frame less its two 16 px
      // content edges, read from the page, so a body narrowed inside its card fails here. The
      // sweep reads it from there up, and the margin card's own row reads it from 216 px.
      const own = await hostWidth(byline, CARD_BYLINE);
      expect(own, `${what}: the margin card's body is under 32rem`).toBeLessThan(ASK_BODY_WIDE);
      const { body, designed } = await cardBodyWidths(card, CARD_INSET.desktop);
      expect(
        Math.abs(body - designed),
        `${what}: the margin card's body is ${body} px, where its frame less its two 16 px content edges is ${designed} px`
      ).toBeLessThanOrEqual(1);
      return Math.floor(own);
    };

    for (const { age, ask } of asks) {
      const card = marginCard(page, ask.id);
      await expect(card.locator("[data-ask-card-head] [data-ask-urgency]")).toBeVisible();
      const byline = card.locator("[data-ask-byline]").first();
      const own = await drawn(card, ask.created_at, `asked ${age}`);
      await holds(byline, CARD_BYLINE, `the margin card asked ${age}, from its ${own} px`, own);
    }

    const card = await changing(marginCard(page, answered.id));
    await expect(card.locator("[data-ask-card-head] [data-ask-state]")).toHaveText("Answered");
    const what = "the margin card while its answer changes";
    const byline = card.locator("[data-ask-byline]").first();
    const own = await drawn(card, answered.created_at, what);
    // At the card's own width: one line. The state stands in the head, so the byline draws
    // what it draws on an open ask - the avatar, the name and the time, each on that line.
    const reading = await readAtHostWidth(byline, CARD_BYLINE);
    expect(reading.failures, `${what}, at its ${own} px`).toEqual([]);
    expect(reading.lines, `${what}: the lines it draws`).toBe(1);
    const name = drawnField(reading, "asker").span;
    const time = drawnField(reading, "time").span;
    expect(
      Math.min(name.bottom, time.bottom) - Math.max(name.top, time.top) > 1,
      `${what}: the time is on the asker's name's line`
    ).toBe(true);
    // From there up, one line (`CARD_BYLINE`).
    await holds(byline, CARD_BYLINE, `${what}, from its ${own} px`, own);
  } finally {
    await alice.close();
  }
});

/** The widest column the narrowed margin's row widens the margin to with its handle: past the
 *  column whose ask body is 32rem (`ASK_BODY_WIDE`), from which the byline's parts stand on one
 *  line, at a 1280 px window. */
const WIDENED_MARGIN = 616;

/**
 * The margin card's byline as the reader sets the margin column's width with its own "Resize
 * margin" handle - ArrowRight narrows it a step (`MARGIN_WIDTH_STEP`, 24 px) down to
 * `MIN_MARGIN_WIDTH`'s 280 px, ArrowLeft widens it - from its default 384 px down to 280 px and
 * from there up past the column whose body is 32rem, at a 1280 px window and the 16 px default
 * font, for a person asker (alice, asked 45 minutes ago) and an agent asker with its live link
 * (asked 23 hours ago). The app keeps the width a reader sets as a preference, so each width is
 * one the margin column draws the card at.
 *
 * At each step the byline holds every check of the sweep at the width the column draws it at,
 * and then its lines: one line at every column, the time whole on it, since it may not shrink
 * below its words (`min-w-fit`, `ask-body/AskBody.tsx`'s `sourceLine`). The name is cut with an
 * ellipsis before anything else gives up width, and never wraps: its whole text stays in the
 * chip, which is what a screen reader reads out (c-fixes row 25, this part's Verification row
 * 25). The state stands in the card's head and the copy control in that head's "⋯" menu (the
 * design's Part 2, 9.2 rows 1 and 4), so neither is read here.
 *
 * Whether every part fits is decided as the layout decides it, from what the parts take. At the
 * default column the byline is one line: the span from its left edge to the time's right edge,
 * with the part of the asker's name the line cut added back, is the width the whole line takes
 * with the name whole, its gaps included, and every part fits a line at least that wide. Within
 * a pixel of it either count is taken, as the two measures round apart.
 */
// SLOW(>=2s): two asks seeded and backdated, the issue page loaded once at 1280 px, and two
// bylines read at each of twenty widths of the margin column.
test("the margin card's byline, as the reader narrows its column to 280 px and widens it again, is one line at every column, the asker's name drawn whole where it fits and cut where it does not, for a person and an agent asker", async ({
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
    const personByline = marginCard(page, person.id).locator("[data-ask-byline]").first();
    const agentByline = marginCard(page, agent.id).locator("[data-ask-byline]").first();
    await expect(personByline.locator("[data-one-line-name]")).toHaveText("alice");
    await expect(agentByline.locator("[data-agent-name]")).toBeVisible();
    const bylines = [
      { byline: personByline, who: "a person" },
      { byline: agentByline, who: "an agent" },
    ] as const;

    // Measure each full line independently of the unused room after its last drawn whole word.
    // Clipped words retain their layout boxes; only the decorative ellipsis is removed.
    // The existing checks still read the original byline at every column.
    const measured: ((typeof bylines)[number] & { needs: number })[] = [];
    for (const entry of bylines) {
      const { byline, who } = entry;
      // The page drew this byline at the default column before the waits above returned.
      const reading = await readAtHostWidth(byline, CARD_BYLINE);
      const what = `the margin card asked by ${who}, at its default ${DEFAULT_MARGIN_WIDTH} px column`;
      expect.soft(reading.failures, what).toEqual([]);
      expect.soft(reading.lines, `${what}: the lines it draws`).toBe(1);
      drawnField(reading, "asker");
      if (reading.row === null) throw new Error(`${what}: the byline draws no row`);
      drawnField(reading, "time");
      // Read until two reads agree: an agent asker's name is the live sessions' read's
      // (`SessionName`), which may answer after `[data-agent-name]` first shows, and the whole
      // line's width moves with it.
      const needs = await settledValue(`${who}'s byline: the width its whole line takes`, () =>
        byline.evaluate((line) => {
          const intrinsic = line.cloneNode(true) as HTMLElement;
          intrinsic.setAttribute("aria-hidden", "true");
          Object.assign(intrinsic.style, {
            position: "fixed",
            left: "0",
            top: "0",
            visibility: "hidden",
            width: "max-content",
            minWidth: "0",
            maxWidth: "none",
            flex: "none",
          });
          const ellipsis = intrinsic.querySelector("[data-name-cut] > [aria-hidden]");
          if (ellipsis !== null) ellipsis.textContent = "";
          try {
            line.after(intrinsic);
            return intrinsic.getBoundingClientRect().width;
          } finally {
            intrinsic.remove();
          }
        })
      );
      measured.push({ ...entry, needs });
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
      for (const { byline, needs, who } of measured) {
        // The column's width is drawn in the render that set the handle's value awaited above.
        const reading = await readAtHostWidth(byline, CARD_BYLINE);
        const body = reading.width;
        const what = `the margin card asked by ${who}, at a ${column} px column, ${body} px of body`;
        expect.soft(reading.failures, what).toEqual([]);
        if (reading.row === null) throw new Error(`${what}: the byline draws no row`);
        const room = reading.row.right - reading.row.left;
        const name = drawnField(reading, "asker");
        // One line at every column (`CARD_BYLINE`), with the time on it: what gives up width
        // is the asker's name, cut with an ellipsis, and only where the whole line does not
        // fit. Within a pixel of the whole line's width either count is the layout's to take.
        expect
          .soft(firstLine(drawnField(reading, "time")), `${what}: the time is on the line`)
          .toBe(0);
        if (Math.abs(needs - room) <= 1) continue;
        expect
          .soft(
            name.drawn >= name.whole - 0.5,
            `${what}: the asker's name is drawn whole on its ${Math.round(room)} px, where the whole line takes ${Math.round(needs)} px`
          )
          .toBe(needs <= room);
      }
    }
  } finally {
    await alice.close();
  }
});

/**
 * The margin card's head and byline while its copy control says "Copied", the 1.5 s after a
 * reader copies the ask's reference, at the default column and at the narrowest the reader can
 * set, at a 1280 px window and the 16 px default font, for a person asker and an agent asker.
 * The copy control stands in the head's "⋯" menu now (the design's Part 2, 9.2 row 2), so the
 * press opens that menu first: "Copied" is the control's own status, inside the menu, and it
 * costs the card no line. While it shows, the head draws as many lines as it drew before the
 * press and every part of it stands where it stood, and the byline, which the menu never
 * touches, holds every check of the sweep at the width the column draws it at.
 *
 * The head's own checks are not read while the menu stands open: the menu is laid out inside
 * the head, over the card, so its panel crosses the head's foot by design, which is what those
 * checks are for.
 */
// SLOW(>=2s): two asks seeded and backdated, the issue page loaded once at 1280 px, and two
// cards read before and after a copy at two widths of the margin column.
test("the margin card's head and byline while its copy control says Copied keep their lines and every part's place, at the default and the narrowest column, for a person and an agent asker", async ({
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
    await expect(
      marginCard(page, person.id).locator("[data-ask-byline] [data-one-line-name]")
    ).toHaveText("alice");
    const cards = [
      { card: marginCard(page, person.id), who: "a person" },
      { card: marginCard(page, agent.id), who: "an agent" },
    ] as const;

    for (const column of [DEFAULT_MARGIN_WIDTH, MIN_MARGIN_WIDTH]) {
      // A key press is a discrete event, which React commits before the event returns, so the
      // value read after each press is the one it set.
      while (Number(await handle.getAttribute("aria-valuenow")) > column) {
        await handle.press("ArrowRight");
      }
      await expect(handle).toHaveAttribute("aria-valuenow", String(column));
      for (const { card, who } of cards) {
        const what = `the margin card asked by ${who}, at a ${column} px column`;
        const head = card.locator("[data-ask-card-head]").first();
        const byline = card.locator("[data-ask-byline]").first();
        const headBefore = await readAtHostWidth(head, CARD_HEAD);
        const bylineBefore = await readAtHostWidth(byline, CARD_BYLINE);
        expect.soft(headBefore.failures, `${what}, its head before the copy`).toEqual([]);
        expect.soft(bylineBefore.failures, `${what}, its byline before the copy`).toEqual([]);
        await head.getByRole("button", { name: /^More/ }).click();
        await head.locator("[data-copy-ref] button").click();
        const copied = head.locator('[data-copy-status="copied"]');
        await expect(copied).toBeVisible();
        // Read in the 1.5 s the status shows: one reading at the column's own width.
        const headAfter = await readAtHostWidth(head, CARD_HEAD);
        const bylineAfter = await readAtHostWidth(byline, CARD_BYLINE);
        await expect(copied).toBeVisible();
        expect.soft(bylineAfter.failures, `${what}, its byline while it says Copied`).toEqual([]);
        expect
          .soft(headAfter.lines, `${what}: the lines its head draws while it says Copied`)
          .toBe(headBefore.lines);
        expect
          .soft(bylineAfter.lines, `${what}: the lines its byline draws while it says Copied`)
          .toBe(bylineBefore.lines);
        for (const [name, field] of Object.entries(headBefore.fields)) {
          const from = field.span;
          const to = headAfter.fields[name]?.span;
          expect
            .soft(
              from == null || to == null
                ? Number.POSITIVE_INFINITY
                : Math.max(
                    Math.abs(to.left - headAfter.head.left - (from.left - headBefore.head.left)),
                    Math.abs(to.top - headAfter.head.top - (from.top - headBefore.head.top))
                  ),
              `${what}: the head's ${name} stands where it stood before the copy`
            )
            .toBeLessThanOrEqual(1);
        }
        await expect(copied).toHaveCount(0);
        await page.keyboard.press("Escape");
      }
    }
  } finally {
    await alice.close();
  }
});

/** The width from which a carded decision block's header holds its three parts on one line:
 *  the urgency pill, `Decision` and the state label, measured at 2026-12-03 on the blocks this
 *  row seeds, with a finger's control heights (the iphone project), which need the most room.
 *  Narrower than that the line wraps, as the design's layout rule has it wrap rather than cut
 *  (Part 5, 21.2). */
const CARDED_BLOCK_ONE_LINE = 288;

/** A decision block's own header where a card under it draws the provenance: the urgency,
 *  `Decision` and the state label. The card a block hosts draws no head of its own, so the
 *  block's header is the one place that names the state (`ask-body/AskHeader.tsx`), and the
 *  three stand on one line from `CARDED_BLOCK_ONE_LINE` up. */
const CARDED_BLOCK: Drawn = {
  fields: {
    decision: "strong",
    state: "[data-ask-state-label]",
    urgency: "[data-dispatch-ask-pill]",
  },
  lines: [
    [CARDED_BLOCK_ONE_LINE, 1, 1],
    [0, 1, 2],
  ],
  row: "header",
};

/** A closed issue's resolved decision block's own header, which names who asked and when above
 *  the question, as every first line does (root R42), where the record under the question says
 *  how it closed and names no asker: the urgency, `Decision`, the state label, who asked, when,
 *  and the "⋯" menu. From `ask-block-line` (36rem of header) they stand on one line; below it
 *  the urgency, `Decision` and the label - on two lines where even those do not fit beside the
 *  menu (`CARDED_BLOCK_ONE_LINE`) - then who asked and when on the next. */
const RESOLVED_BLOCK: Drawn = {
  fields: {
    asked: "[data-dispatch-ask-asked]",
    asker: "[data-dispatch-ask-asked] > [title]",
    decision: "strong",
    more: "[data-ask-more]",
    state: "[data-ask-state-label]",
    time: "[data-dispatch-ask-asked] time",
    urgency: "[data-dispatch-ask-pill]",
  },
  lines: [
    [containerWidth("ask-block-line"), 1, 1],
    [0, 2, 3],
  ],
  row: "header",
};

const BLOCKS =
  'Intro.\n\n:::ask{#yours urgency="blocking" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n\n:::ask{#theirs urgency="high" multiple="false" state="open"}\nWhich mirror?\n\n- Left\n- Right\n:::\n\n:::ask{#answered urgency="high" multiple="false" state="open"}\nShip it?\n\n- Ship\n- Hold\n:::\n\n:::ask{#declined urgency="high" multiple="false" state="open"}\nWho signs?\n\n- Owner\n- Planner\n:::\n';

// SLOW(>=2s): two issues of decision blocks seeded and indexed, each issue page loaded once, and
// eleven headers swept through 187 widths each.
test("a decision block's headers hold their layout from 216 px to their widest, open, answered, declined and resolved, and on a closed issue @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const open = await createIssue({ project: "CORE", spec: BLOCKS, title: "Open blocks" }, asker);
  const theirs = await indexedBlockAsk(open.key, "theirs");
  await createComment(open.key, { ask_id: theirs.id, body: "Which mirror do you mean?" });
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
    for (const [id, state, hosted] of [
      ["yours", "waiting on you", "card"],
      ["theirs", "an agent's turn", "card"],
      ["answered", "answered", "record"],
      ["declined", "declined", "record"],
    ] as const) {
      const block = documentEditor(page).locator(`[data-dispatch-ask-block="${id}"]`);
      await expectHosted(block);
      await holds(
        block.locator("header[data-ask-header]"),
        CARDED_BLOCK,
        `the block's header, ${state}`
      );
      // The card the block hosts draws no head of its own (`AskCard`'s `inBlock`): its byline
      // stands in the block's own header, above the question (root R42), and draws what every
      // byline draws.
      await holds(
        block.locator("[data-ask-block-byline] [data-ask-byline]").first(),
        CARD_BYLINE,
        `the block's ${hosted}, ${state}`
      );
    }

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
    await holds(
      answeredBlock.locator("header[data-ask-header]"),
      ANSWERED_BLOCK,
      "a closed issue's answered block"
    );
    const resolvedBlock = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    // The record draws no badge of its own beside the state: it says in words how the question
    // closed - "Withdrawn when ‹who› closed the issue" for an ask the close withdrew
    // (`refs/AgentName.tsx`'s `resolutionFrame`). A settled ask a block hosts draws neither a
    // head nor a byline of its own: the block's frame stands over it and names the state (the
    // design's Part 2, 9.6; CR-3), and its header names who asked and when above the question,
    // so the block's header is the one header there is to hold, and the record's own words are
    // read above.
    await expect(resolvedBlock.locator("article [data-ask-body]").first()).toContainText(
      /Withdrawn when .+ closed the issue/
    );
    await expect(
      resolvedBlock.locator("article [data-ask-byline], article [data-ask-record-row]"),
      "a closed issue's resolved block's record draws a line of its own"
    ).toHaveCount(0);
    await holds(
      resolvedBlock.locator("header[data-ask-header]"),
      RESOLVED_BLOCK,
      "a closed issue's resolved block's header"
    );
    // Who asked stands above the question, in the block's own header (root R42): nothing under
    // the question's top names the asker again, so a record that named the asker under the
    // question would stand twice and in the wrong place.
    expect(
      await resolvedBlock.evaluate((block, askerId) => {
        const asked = block.querySelector("header[data-ask-header] [data-dispatch-ask-asked]");
        const question = block.querySelector("[data-proof-block-content]");
        if (asked === null || question === null) {
          return ["the block draws no line of who asked, or no question"];
        }
        const top = question.getBoundingClientRect().top;
        const found: string[] = [];
        if (asked.getBoundingClientRect().bottom > top + 1) {
          found.push("who asked stands below the top of the question");
        }
        for (const name of block.querySelectorAll(`[data-agent-name="${askerId}"]`)) {
          if (name.getBoundingClientRect().top >= top) {
            found.push(`the asker is named under the question: "${name.textContent ?? ""}"`);
          }
        }
        return found;
      }, planner.session_id),
      "a closed issue's resolved block names who asked above its question alone"
    ).toEqual([]);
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
      // The record names its state in the card's head, the one place the card names it, and
      // draws no badge of its own under it (CR-1 and CR-3 of
      // dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be).
      await expect(turn.locator("[data-ask-card-head] [data-ask-state]")).toHaveText(label);
      await holdsCard(turn, `the ${state} record`);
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

/** Presses the copy control of a decision block's own header on a page whose copies fail
 *  (`failCopies`), and holds it at the narrowest and the widest width a sweep reads: the
 *  failure's words say the copy failed and hold the header's own reference as text a reader
 *  selects, and the label and the header's one control stand where they stood before the press.
 *
 *  The control is the "⋯" menu, which holds Copy reference since the design's Part 2, 9.4 gave
 *  it the copy icon's place (INFRA-6758's architect, 2026-12-03), so the press opens the menu
 *  first and the failure's words print inside it, over the card, as the card's own head prints
 *  them (`holdsFailedCardCopy`). They take no line of the header. */
async function holdsFailedCopy(header: Locator, drawn: Drawn, what: string): Promise<void> {
  const widths = [NARROWEST, WIDEST] as const;
  const before = await holdsAt(header, drawn, widths, `${what}, before its copy`);
  await header.locator("[data-ask-more]").first().click();
  await header.locator("[data-copy-ref] button").first().click();
  const words = header.locator(FAILED_COPY);
  await expect(words).toContainText("Copy failed");
  const after = await holdsAt(header, drawn, widths, `${what}, its copy failed`);
  // Where each stands in the header, from its top left corner: the press scrolls the header
  // into view, which moves the page under it.
  for (const [index, width] of widths.entries()) {
    const ahead = before[index];
    const behind = after[index];
    for (const name of ["label", "more"]) {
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
  const reference = await header.getAttribute("data-ask-copy");
  expect(reference, `${what}: the header's reference`).not.toBeNull();
  const code = words.locator("code");
  await expect(code).toHaveText(reference ?? "");
  expect(
    await code.evaluate((node) => getComputedStyle(node).userSelect),
    `${what}: the reference is text a reader selects`
  ).not.toBe("none");
}

/** Reads a card's head and byline at their host's width, softly holding each to the reader's
 *  checks before the copy, then presses the card's copy control, which stands in its head's "⋯"
 *  menu (the design's Part 2, 9.2 row 2), so the menu opens first. Returns the two and their
 *  readings before the press. */
async function pressCardCopy(
  card: Locator,
  what: string
): Promise<{
  readonly before: { readonly byline: Reading; readonly head: Reading };
  readonly byline: Locator;
  readonly head: Locator;
}> {
  const head = card.locator("[data-ask-card-head]").first();
  const byline = card.locator("[data-ask-byline]").first();
  const before = {
    byline: await readAtHostWidth(byline, CARD_BYLINE),
    head: await readAtHostWidth(head, CARD_HEAD),
  };
  expect.soft(before.head.failures, `${what}, its head before the copy`).toEqual([]);
  expect.soft(before.byline.failures, `${what}, its byline before the copy`).toEqual([]);
  await head.getByRole("button", { name: /^More/ }).click();
  await head.locator("[data-copy-ref] button").first().click();
  return { before, byline, head };
}

/** Presses a card's copy control, which stands in its head's "⋯" menu (the design's Part 2,
 *  9.2 row 2), on a page whose copies fail (`failCopies`): the failure's words stand in the
 *  menu with the whole reference in them, as text a reader selects, and the card's head and
 *  byline draw the same lines they drew before the press. A card the block hosts draws no head,
 *  and so no copy control of its own: the block's own header holds the one copy control there
 *  (`holdsFailedCopy`). */
async function holdsFailedCardCopy(card: Locator, reference: string, what: string): Promise<void> {
  const { before, byline, head } = await pressCardCopy(card, what);
  const words = head.locator(FAILED_COPY);
  await expect(words).toContainText("Copy failed");
  const after = {
    byline: await readAtHostWidth(byline, CARD_BYLINE),
    head: await readAtHostWidth(head, CARD_HEAD),
  };
  expect.soft(after.byline.failures, `${what}, its byline while its copy failed`).toEqual([]);
  expect
    .soft(after.head.lines, `${what}: the lines its head draws while its copy failed`)
    .toBe(before.head.lines);
  expect
    .soft(after.byline.lines, `${what}: the lines its byline draws while its copy failed`)
    .toBe(before.byline.lines);
  const code = words.locator("code");
  await expect(code).toHaveText(reference);
  expect(
    await code.evaluate((node) => getComputedStyle(node).userSelect),
    `${what}: the reference is text a reader selects`
  ).not.toBe("none");
  await card.page().keyboard.press("Escape");
}

// SLOW(>=2s): six asks and two issues of decision blocks seeded, the Inbox, three issue pages and
// the Conversation each loaded once, and six cards read before and after a copy that fails.
test("a failed copy's words say the whole reference and change no line of the card, in the Inbox card, the margin card, a decision block and the records @phone", async ({
  browser,
}, testInfo) => {
  const { answered, closed, issue, open, resolved, yours } = await seedCopyPlaces();
  const { alice, page } = await alicePage(browser);
  const reference = (key: string, askId: string) => `dispatch://${key}/ask/${askId}`;
  try {
    await failCopies(page);
    await page.goto("/");
    await holdsFailedCardCopy(
      await askCard(page, yours.id),
      reference(issue.key, yours.id),
      "the Inbox card"
    );

    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await setSheet(page, testInfo.project.name, true);
    await holdsFailedCardCopy(
      marginCard(page, yours.id),
      reference(issue.key, yours.id),
      "the margin card"
    );

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
    await holdsFailedCopy(
      answeredBlock.locator("header[data-ask-header]"),
      ANSWERED_BLOCK,
      "a closed issue's answered block"
    );

    await page.goto(`/issues/${open.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expectHosted(block);
    // The block hosts the card under its own header, which holds the one copy control there.
    await expect(block.locator("article [data-ask-card-head]")).toHaveCount(0);

    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask] of [
      ["answered", answered],
      ["resolved", resolved],
    ] as const) {
      await holdsFailedCardCopy(
        page.locator(`[data-turn="ask:${ask.id}"]`),
        reference(issue.key, ask.id),
        `the ${state} record`
      );
    }
  } finally {
    await alice.close();
  }
});

/** Presses `header`'s copy control on a page whose copies land, and holds the header to what it
 *  drew before the press while "Copied" shows: at the width its host draws it and at the
 *  narrowest and the widest width a sweep reads, the same lines and the same box, each field
 *  where it stood, and the reader's checks green, the header's one control on the kind's line
 *  among them; the confirmation is the control's own status in words, beside it in the menu.
 *  The readings are taken in the 1.5 s the status shows, and the row says so if it had gone.
 *  The copy stands in the header's "⋯" menu (the design's Part 2, 9.4), so the press opens the
 *  menu first; the menu's panel is a layer over the page, which the reader reads as none of the
 *  header's parts (`ask-header-reader.ts`). */
async function holdsCopied(header: Locator, drawn: Drawn, what: string): Promise<void> {
  const widths = [NARROWEST, WIDEST] as const;
  const read = async (when: string) => {
    const host = await readAtHostWidth(header, drawn);
    expect.soft(host.failures, `${what}, ${when}, at its host's width`).toEqual([]);
    return [host, ...(await holdsAt(header, drawn, widths, `${what}, ${when}`))];
  };
  const before = await read("before its copy");
  await header.locator("[data-ask-more]").first().click();
  await header.locator("[data-copy-ref] button").first().click();
  const status = header.locator('[data-copy-status="copied"]');
  await expect(status).toHaveText("Copied");
  // Read at once, not waited for: the readings below are taken in the 1.5 s the status shows.
  const said = await status.isVisible();
  const after = await read("while it says Copied");
  await expect(status, `${what}: its readings were taken while it said Copied`).toHaveCount(1);
  // The confirmation is the control's own status in words, beside the control in the menu,
  // whose row has room for words where the header's first line had none (`CopyButton`'s
  // `copiedMark`), as the card's head reads it (`holdsCardCopied`).
  expect.soft(said, `${what}: the copy control says it copied, in words`).toBe(true);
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

/** Presses a card's copy control, which stands in its head's "⋯" menu, on a page whose copies
 *  land, and holds the card to what it drew before the press while "Copied" shows: the same
 *  lines in its head and its byline, and every part of the head where it stood; the
 *  confirmation is "Copied", the control's own status in words beside it in the menu. The
 *  readings are taken in the 1.5 s the status shows, and the row says so if it had gone. */
async function holdsCardCopied(card: Locator, what: string): Promise<void> {
  const { before, byline, head } = await pressCardCopy(card, what);
  const status = head.locator('[data-copy-status="copied"]');
  await expect(status).toHaveText("Copied");
  const after = {
    byline: await readAtHostWidth(byline, CARD_BYLINE),
    head: await readAtHostWidth(head, CARD_HEAD),
  };
  await expect(status, `${what}: its readings were taken while it said Copied`).toHaveCount(1);
  // The confirmation is the control's own status in words, beside the control in the menu,
  // whose row has room for words where the header's first line had none (the design's Part 2,
  // 9.2 row 2).
  await expect
    .soft(status, `${what}: the status stands beside the copy control in the menu`)
    .toBeVisible();
  expect.soft(after.byline.failures, `${what}, its byline while it says Copied`).toEqual([]);
  for (const place of ["byline", "head"] as const) {
    const was = before[place];
    const is = after[place];
    expect
      .soft(is.lines, `${what}: the lines its ${place} draws while it says Copied`)
      .toBe(was.lines);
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
          `${what}: the ${place}'s ${name} stands where it stood before the copy`
        )
        .toBeLessThanOrEqual(1);
    }
  }
  await card.page().keyboard.press("Escape");
}

// SLOW(>=2s): six asks, a person's ask and two issues of decision blocks seeded, the Inbox,
// three issue pages and the Conversation each loaded once, and seven cards read before and
// while a copy confirms.
test("a press of the copy control changes no line of the card and moves no part of it, and confirms in its status beside the control, in the Inbox card, the margin card, a decision block and the records, for a person and an agent asker @phone", async ({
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
    for (const [who, ask] of [
      ["an agent", yours],
      ["a person", person],
    ] as const) {
      await holdsCardCopied(await askCard(page, ask.id), `the Inbox card asked by ${who}`);
    }

    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await setSheet(page, testInfo.project.name, true);
    for (const [who, ask] of [
      ["an agent", yours],
      ["a person", person],
    ] as const) {
      await holdsCardCopied(marginCard(page, ask.id), `the margin card asked by ${who}`);
    }

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
    await holdsCopied(
      answeredBlock.locator("header[data-ask-header]"),
      ANSWERED_BLOCK,
      "a closed issue's answered block"
    );

    await page.goto(`/issues/${open.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expectHosted(block);
    // The block's card draws no head, and so no copy control: the block's header holds the one.
    await expect(block.locator("article [data-ask-card-head]")).toHaveCount(0);

    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask] of [
      ["answered", answered],
      ["resolved", resolved],
    ] as const) {
      await holdsCardCopied(page.locator(`[data-turn="ask:${ask.id}"]`), `the ${state} record`);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one ask seeded and backdated, the issue page loaded once at 1280 px in German, and
// its byline read at each of six widths of the margin column.
test("in German the margin card's byline, as the reader narrows its column to 280 px, holds the sweep's rules on one line, the asker's name on it, for an agent asker", async ({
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
  // The time follows the reader's locale, as `main`'s `Timestamp` does, and German's short form
  // ("vor 23 Std.") is wider than English's: where it does not fit beside the name it moves
  // whole under it, and the name keeps the byline's first line.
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
    const byline = marginCard(page, agent.id).locator("[data-ask-byline]").first();
    // The card says the age in words everywhere, so the byline's time draws its long German
    // form here, not the short one the margin's own line used to carry.
    await expect(byline.locator("time")).toContainText("vor 23 Stunden");
    for (let column = DEFAULT_MARGIN_WIDTH; ; ) {
      const reading = await readAtHostWidth(byline, CARD_BYLINE);
      const what = `the margin card in German, at a ${column} px column`;
      expect.soft(reading.failures, what).toEqual([]);
      expect.soft(reading.lines, `${what}: the lines it draws`).toBe(1);
      expect
        .soft(
          firstLine(drawnField(reading, "asker")),
          `${what}: the asker's name keeps the first line`
        )
        .toBe(0);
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
 *  of the touch floor, fails here rather than passing for this one. The control stands in the
 *  header's "⋯" menu, which the design's Part 2, 9.4 gives the copy icon's place, so the menu
 *  opens first. */
async function readsAtLargeFont(header: Locator, compact: boolean): Promise<void> {
  await expectRootFont(header.page(), LARGE_FONT);
  await header.locator("[data-ask-more]").first().click();
  const copy = header.locator("[data-copy-ref] button").first();
  if (compact) await expect(copy).toHaveCSS("min-height", "44px");
  else await expect(copy).not.toHaveCSS("min-height", "44px");
}

/** Holds a card's head and byline at each of `widths`, as `holdsCard` does at every width. */
async function holdsCardAt(host: Locator, widths: readonly number[], what: string): Promise<void> {
  const head = host.locator("[data-ask-card-head]").first();
  // Whether a card draws a head is settled by what hosts it, as `holdsCard` says above.
  if ((await head.count()) > 0) {
    await holdsAt(head, atRem(CARD_HEAD, LARGE_FONT), widths, `${what}: the card's head`);
  }
  await holdsAt(
    host.locator("[data-ask-byline]").first(),
    atRem(CARD_BYLINE, LARGE_FONT),
    widths,
    `${what}: the card's byline`
  );
}

// SLOW(>=2s): six asks seeded, then on each side of `xl` the Inbox, the Conversation and the
// issue page each loaded once, and eleven cards read at eight widths each.
test("at a 20 px default font the cards' and records' heads and bylines hold their layout just under and at each width it switches at, on both sides of xl", async ({
  browser,
}) => {
  const { answered, declined, issue, resolved, retracted, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser, { hasTouch: true });
  try {
    await setDefaultFont(page, LARGE_FONT);
    const widths = switchWidths(LARGE_FONT);
    // The shell switches to its compact bar under `xl` at the default font in force
    // (`useDialog.ts`'s `COMPACT_VIEWPORT_QUERY`, `(width < 80rem)`): here under
    // `XL * LARGE_FONT`.
    for (const viewport of XL_SIDES) {
      const compact = viewport < XL * LARGE_FONT;
      const at = `at ${viewport} px with a ${LARGE_FONT} px default font`;
      await page.setViewportSize({ height: 900, width: viewport });

      await page.goto("/");
      await expectRootFont(page, LARGE_FONT);
      for (const [state, ask] of [
        ["waiting on you", yours],
        ["an agent's turn", theirs],
      ] as const) {
        // The Inbox draws its list and its reading column from `SPLIT_WIDTH`
        // (`INBOX_PHONE_VIEWPORT_QUERY`, 1024 px, which no default font moves), so both sides
        // of `xl` here are that column, and `askCard` selects the row and reads its card there.
        const host = await askCard(page, ask.id);
        await holdsCardAt(host, widths, `the Inbox card, ${state}, ${at}`);
      }

      await page.goto(`/issues/${issue.key}/conversation`);
      await expectRootFont(page, LARGE_FONT);
      for (const [state, ask] of [
        ["waiting on you", yours],
        ["an agent's turn", theirs],
      ] as const) {
        await holdsCardAt(
          page.locator(`[data-turn="ask:${ask.id}"]`),
          widths,
          `the compact card, ${state}, ${at}`
        );
      }
      for (const [state, ask, label] of [
        ["answered", answered, "Answered"],
        ["resolved", resolved, "Resolved"],
        ["retracted", retracted, "Retracted"],
        ["declined", declined, "Declined"],
      ] as const) {
        const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
        await expect(turn.locator("[data-ask-card-head] [data-ask-state]")).toHaveText(label);
        await holdsCardAt(turn, widths, `the ${state} record, ${at}`);
      }
      await holdsCardAt(
        await changing(page.locator(`[data-turn="ask:${answered.id}"]`)),
        widths,
        `the compact card, answered, while the answer changes, ${at}`
      );

      await page.goto(`/issues/${issue.key}`);
      await expectRootFont(page, LARGE_FONT);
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
        await holdsCardAt(marginCard(page, ask.id), widths, `the margin card, ${state}, ${at}`);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one decision block seeded, answered and its issue closed, then on each side of `xl`
// the issue page loaded once and its block's header read at eight widths.
test("at a 20 px default font a closed issue's answered block's header holds its layout just under and at each width it switches at, on both sides of xl", async ({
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
      await readsAtLargeFont(header, compact);
      await holdsAt(
        header,
        atRem(ANSWERED_BLOCK, LARGE_FONT),
        switchWidths(LARGE_FONT),
        `a closed issue's answered block, at ${viewport} px with a ${LARGE_FONT} px default font`
      );
    }
  } finally {
    await alice.close();
  }
});
