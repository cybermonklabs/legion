/** @stack real Each press is the server's model call, through the stand-in model or, where the
 *  caller gives the server a model group of its own (`e2e/run-server.sh`), through that model; the
 *  side question goes through the fake Envoy; every time is the page's own. */

import { setLiveSessions, setSessionState } from "./agents";
import { createComment, replyToMessageDelivery } from "./api";
import {
  asTester,
  DEFINE_PROMPT,
  defineRule,
  definingBlockLink,
  framesTo,
  type Hand,
  instructed,
  keptRewrite,
  openSurface,
  REWRITE_PROMPT,
  rewriteRule,
  type Seeded,
  seedProject,
  seedSurface,
  selectWords,
  TESTER,
  tester,
  withKept,
} from "./ask-card";
import { forgetModelRequests, modelRequests, setModelRules } from "./fake-model-helpers";
import {
  type AnswerWatch,
  armPress,
  type Bars,
  barsMissed,
  delayWordReads,
  figuresOf,
  type Miss,
  type Press,
  pressEnded,
  reportFigures,
} from "./model-aid-latency-lib";
import { expect, type Page, type TestInfo, test } from "./test";

/**
 * How soon Rewrite and Define show a person their words, measured where the person sees them: from
 * the key that pressed to the first frame that shows the words, on fresh asks whose record is about
 * 13,000 tokens. Each row presses `MODEL_AID_PRESSES` times (3 unless set) and prints each press's
 * first-word and whole-answer milliseconds, its outcome, and the p50 and p90 of the presses that
 * showed words. With the stand-in model the stand-in must get each press's call within 1,000 ms of
 * the press, and the page draw its words within 1,000 ms of the stand-in's reply; with a model
 * group of the caller's own each row must meet its aid's bars. A failed press fails its row, and so
 * does one that shows nothing within `PRESS_LIMIT_MS`, which the row records as timed out and
 * prints with the others. The row of Rewrite with instructions times each press from the Enter
 * that sends instructions typed into the box Shift+R opens, as a person's press is timed.
 *
 * Three rows are controls. One holds every read that can carry the words back by the bar and 5 s
 * more, and passes only when the press shows its words and misses that bar, so the file passes
 * only where the bar can fail. One draws words into a hidden element and shows them later, and
 * passes only when the measure counts them from the frame that shows them. One runs the
 * live-session row with a first Rewrite whose stand-in answer stalls past its limit, and passes
 * only when that press is recorded as timed out and the row measures the next one; it needs the
 * stand-in, so it is skipped with a model group of the caller's own.
 */

// No row is tried again: a slow press measured again until it is fast is not what a person saw.
test.describe.configure({ retries: 0 });

const PRESSES = Number(process.env.MODEL_AID_PRESSES ?? "3");
if (!Number.isInteger(PRESSES) || PRESSES < 1) {
  throw new Error(
    `MODEL_AID_PRESSES is ${process.env.MODEL_AID_PRESSES}: give a whole number from 1`
  );
}

/** Whether the caller gave the server its own Rewrite and Define model group in place of the
 *  stand-in's (`e2e/run-server.sh`). */
const OWN_MODEL = Boolean(process.env.DISPATCH_REWRITE_DEFINE_MODEL_KIND);

/** With the stand-in: how long after the press the stand-in may get the press's call, and how long
 *  after it begins its reply - its first piece, where it writes the reply in pieces - the page may
 *  show the words. A reply alone would not do: a run that waits for an answer before it calls the
 *  model gets its reply as late, and draws its words as soon after. */
const STAND_IN_GAP_MS = 1_000;

/** How long each piece of the stand-in's streamed rewrite waits behind the one before, so that
 *  the page's first word is the draft's rather than the whole answer's. */
const PIECE_MS = 150;

/** With a model of the caller's own: each aid's bars. Rewrite shows the model's draft as it is
 *  written, so its first word is the draft's, at most 5 s; Define still draws its answer whole, so
 *  its first word is the whole answer. Every whole answer is at most 20 s. */
const BARS: Record<"define" | "rewrite", Bars> = {
  define: { firstWordMs: 20_000, wholeMs: 20_000 },
  rewrite: { firstWordMs: 5_000, wholeMs: 20_000 },
};

/** How long a press may show nothing before the row gives up on it: past the side question's 60 s
 *  wait, so a build that waits it out is measured rather than cut off. */
const PRESS_LIMIT_MS = 90_000;

/** How long the stand-in takes to answer each call. */
const STAND_IN_DELAY_MS = 500;

/** The words each Define selects in the question, the meaning the stand-in gives them, and the
 *  answer the asking session sends its side question. */
const WORDS = "flip audit";
const MEANING = "The check that compares each ledger row with its mirror before the ledger moves.";
const SIDE_ANSWER = "The flip audit is the nightly check of the ledger's mirror.";

/** The instructions the row with instructions types into the box before each press. */
const INSTRUCTIONS = "shorter, keep the term flip audit";

const REWRITE_WATCH: AnswerWatch = {
  failed: { selector: '[data-ask-rewrite="failed"]' },
  whole: '[data-ask-rewrite="rewritten"]',
  words: "[data-ask-question]",
};

const DEFINE_WATCH: AnswerWatch = {
  failed: { selector: "[data-define-popover]", text: "could not define" },
  whole: '[data-define-popover]:not(:has([role="status"][aria-label^="Defining"]))',
  words: "[data-define-popover] > p:first-child",
};

/** The asking session's notes on its own question, nine texts of about 3,800 characters: the
 *  record reads each in its thread (cut at 4,000) and again among the writer's texts (cut at
 *  2,000), which makes a record of about 13,000 tokens. */
function note(index: number): string {
  const runs = Array.from(
    { length: 11 },
    (_, run) =>
      `Run ${index}.${run + 1}: the flip audit compared 4,812 ledger rows with their mirror before ` +
      `the move and found ${run + 2} rows whose balance differed by less than one cent; each was ` +
      "a rounding of the nightly currency conversion, which the mirror keeps until its next sync. " +
      "The audit took eleven minutes on the replica and held no lock on the primary."
  );
  return runs.join("\n\n");
}

/** A fresh ask on its own issue, waiting on alice in the reading pane, with the asking session's
 *  nine notes in its thread. */
async function seedRecord(): Promise<Seeded> {
  const seeded = await seedSurface("reading pane");
  for (let index = 1; index <= 9; index++) {
    await createComment(seeded.issueKey, { ask_id: seeded.askId, body: note(index) }, asTester);
  }
  return seeded;
}

/** One press measured: how it ended, and with the stand-in how long after the press the stand-in
 *  got its call and how long after the stand-in began its reply the page drew its words. */
interface Measured {
  readonly press: Press;
  readonly standIn?: { readonly calledMs: number; readonly drawnMs: number };
}

/** With the stand-in: the two gaps of a shown press (`Measured.standIn`), read from the first call
 *  of `prompt` since the last forget. The reply begins at its first piece, where the stand-in
 *  writes it in pieces, and at the answer it returns where it does not. */
async function standInGaps(press: Press, prompt: string): Promise<Measured["standIn"]> {
  if (press.outcome !== "shown") return undefined;
  const call = (await modelRequests()).find((request) => request.text.includes(prompt));
  expect(call?.answeredAt, `the stand-in answered no call of ${prompt}`).toBeDefined();
  const begun = call?.firstPieceAt ?? call?.answeredAt ?? 0;
  return {
    calledMs: Math.round((call?.receivedAt ?? 0) - press.pressedAt),
    drawnMs: Math.round(press.wordsAt - begun),
  };
}

/** Presses `r` on the card in hand, or with `instructions` Enter on them typed into the box that
 *  Shift+R opens, and measures the press, which ends at `limitMs`. The box opens and takes the
 *  words before the press is armed, so the press is the Enter that sends them, as a person's is. */
async function pressRewrite(
  page: Page,
  hand: Hand,
  limitMs: number,
  instructions?: string
): Promise<Press> {
  await hand.grab();
  if (instructions !== undefined) {
    await page.keyboard.press("Shift+R");
    const field = hand.card.locator("[data-rewrite-instructions-field]");
    await expect(field).toBeFocused();
    await field.fill(instructions);
  }
  await armPress(page, hand.card, REWRITE_WATCH);
  await page.keyboard.press(instructions === undefined ? "r" : "Enter");
  return pressEnded(page, limitMs);
}

/** How one Rewrite is pressed: `beforePress` runs once the card is drawn, right before the press;
 *  the stand-in answers after `delayMs` (`STAND_IN_DELAY_MS` unless given), the press ends at
 *  `limitMs` (`PRESS_LIMIT_MS` unless given), and it sends `instructions` where they are given. */
interface RewritePress {
  readonly beforePress?: () => void;
  readonly delayMs?: number;
  readonly instructions?: string;
  readonly limitMs?: number;
}

/** A fresh ask's Rewrite on the reading pane, measured, with the stand-in's rewrite scripted where
 *  the stand-in answers. */
async function measureRewrite(
  page: Page,
  seeded: Seeded,
  {
    beforePress = () => {},
    delayMs = STAND_IN_DELAY_MS,
    instructions,
    limitMs = PRESS_LIMIT_MS,
  }: RewritePress = {}
): Promise<Measured> {
  if (!OWN_MODEL) {
    // A run of instructions must answer with `kept`, and one without must not.
    const answer = await keptRewrite(seeded.askId);
    await setModelRules([
      rewriteRule(instructions === undefined ? answer : withKept(answer), {
        chunkMs: PIECE_MS,
        delayMs,
        ...(instructions === undefined ? {} : { contains: instructed(instructions) }),
      }),
    ]);
    await forgetModelRequests();
  }
  const hand = await openSurface(page, "reading pane", seeded);
  beforePress();
  const press = await pressRewrite(page, hand, limitMs, instructions);
  return { press, standIn: OWN_MODEL ? undefined : await standInGaps(press, REWRITE_PROMPT) };
}

/**
 * One Rewrite of a fresh ask whose asking session is live, which answers its side question once
 * the card shows the rewrite, measured; with the stand-in, the answer's refine is awaited too, so
 * the next press counts its calls from its own. A press that showed no rewrite gets no refine: its
 * side question, where one went out, is left unanswered, and the row goes on to its next press.
 * `answered` holds the side questions the row's presses have taken up.
 */
async function pressRewriteLive(
  page: Page,
  answered: Set<string>,
  how: RewritePress = {}
): Promise<Measured> {
  const measured = await measureRewrite(page, await seedRecord(), how);
  const unanswered = async () =>
    (await framesTo(TESTER.session_id))
      .filter((frame) => frame.actor.kind === "system" && !answered.has(frame.id))
      .map((frame) => frame.id);
  if (measured.press.outcome !== "shown") {
    for (const id of await unanswered()) answered.add(id);
    return measured;
  }
  let question: string | undefined;
  await expect
    .poll(async () => {
      question = (await unanswered()).at(-1);
      return question;
    })
    .toBeDefined();
  if (question === undefined) throw new Error("the asking session got no side question");
  answered.add(question);
  await replyToMessageDelivery(question, { attempt: 1, body: SIDE_ANSWER }, tester);
  if (!OWN_MODEL) {
    // The whole reply, not its first piece: a streamed reply sets `answer` once its last piece
    // has gone out, so the next press counts its calls from its own.
    await expect
      .poll(
        async () =>
          (await modelRequests()).filter(
            (request) => request.text.includes(SIDE_ANSWER) && request.answer !== undefined
          ).length
      )
      .toBe(1);
  }
  return measured;
}

/** A row's presses as the page drew them, how many failed, and the bars they missed. */
interface Judged {
  readonly presses: readonly Press[];
  readonly failed: number;
  readonly misses: readonly Miss[];
}

/**
 * Presses one row's `count` presses one after another, prints its table, and answers how many
 * failed and which bars they missed: with the stand-in, each press's call must reach the stand-in,
 * and its words be drawn after the reply, each within `STAND_IN_GAP_MS`; with the caller's own
 * model, each p90 must meet its aid's bar. Every press is printed before any is judged, so a row
 * that fails still shows its times.
 */
async function measureRow(
  testInfo: TestInfo,
  label: string,
  aid: keyof typeof BARS,
  count: number,
  once: () => Promise<Measured>
): Promise<Judged> {
  test.setTimeout(count * (PRESS_LIMIT_MS + 30_000) + 60_000);
  const measured: Measured[] = [];
  for (let index = 0; index < count; index++) measured.push(await once());
  const figures = figuresOf(measured.map((entry) => entry.press));
  await reportFigures(testInfo, label, figures);
  if (OWN_MODEL) {
    return {
      failed: figures.failed,
      misses: barsMissed(figures, BARS[aid]),
      presses: figures.presses,
    };
  }
  const gaps = measured.map((entry) => entry.standIn);
  console.log(
    `${label}: the stand-in's call after the press, and the words after its reply, ms: ${gaps
      .map((gap) => (gap === undefined ? "-" : `${gap.calledMs}/${gap.drawnMs}`))
      .join(", ")}`
  );
  const misses = gaps.flatMap((gap) =>
    [
      { bar: STAND_IN_GAP_MS, check: CALLED, ms: gap?.calledMs },
      { bar: STAND_IN_GAP_MS, check: DRAWN, ms: gap?.drawnMs },
    ].filter((miss) => miss.ms === undefined || miss.ms > miss.bar)
  );
  return { failed: figures.failed, misses, presses: figures.presses };
}

const CALLED = "the stand-in's call after the press";
const DRAWN = "the words after the stand-in began its reply";

/** Holds a row to its bars: no press failed, and none missed. */
function expectMet(judged: Judged): void {
  expect(judged.failed, "a press failed").toBe(0);
  expect(judged.misses).toEqual([]);
}

// SLOW(>=2s): one Rewrite whose words reach the page 5 s past the bar.
test("the control: words held back past the bar fail it", async ({ page }, testInfo) => {
  await seedProject();
  const held = await delayWordReads(
    page,
    (OWN_MODEL ? BARS.rewrite.firstWordMs : STAND_IN_GAP_MS) + 5_000,
    (path) => /^\/api\/v[12]\/(asks\/|inbox)/.test(path)
  );
  const judged = await measureRow(testInfo, "control", "rewrite", 1, async () =>
    measureRewrite(page, await seedRecord(), { beforePress: held.start })
  );
  // The press showed its words, and missed the bar that the held reads must make it miss.
  expect(judged.failed, "a press failed").toBe(0);
  expect(judged.misses.map((miss) => miss.check)).toContain(OWN_MODEL ? "first-word p90" : DRAWN);
  if (!OWN_MODEL) expect(judged.misses.map((miss) => miss.check)).not.toContain(CALLED);
});

test("the control: words drawn hidden count from the frame that shows them", async ({ page }) => {
  await page.setContent(
    "<main><p data-words>Before</p><p data-whole hidden>Whole</p><p data-failed hidden></p></main>"
  );
  await armPress(page, undefined, {
    failed: { selector: "[data-failed]" },
    whole: "[data-whole]",
    words: "[data-words]",
  });
  await page.keyboard.press("r");
  await page.evaluate(() => {
    const words = document.querySelector<HTMLElement>("[data-words]");
    if (words === null) throw new Error("no words element");
    words.hidden = true;
    words.textContent = "After";
    // The fault the measure must see through: words drawn 400 ms before anything shows them.
    setTimeout(() => {
      words.hidden = false;
      document.querySelector<HTMLElement>("[data-whole]")?.removeAttribute("hidden");
    }, 400);
  });
  const press = await pressEnded(page, 10_000);
  expect(press.outcome).toBe("shown");
  if (press.outcome !== "shown") return;
  expect(press.firstWordMs).toBeGreaterThanOrEqual(400);
  expect(press.wholeMs).toBeGreaterThanOrEqual(400);
});

// SLOW(>=2s): the first Rewrite's stand-in answer stalls 12 s, past the press's 2 s limit.
test("the control: a Rewrite that shows nothing within its limit is recorded as timed out, and the live-session row goes on", async ({
  page,
}, testInfo) => {
  test.skip(
    OWN_MODEL,
    "the stand-in's stalled answer is what keeps the press from showing anything"
  );
  await seedProject();
  await setLiveSessions([TESTER]);
  const answered = new Set<string>();
  const hows: RewritePress[] = [{ delayMs: 12_000, limitMs: 2_000 }, {}];
  let index = 0;
  const judged = await measureRow(
    testInfo,
    "control, timed out",
    "rewrite",
    hows.length,
    async () => pressRewriteLive(page, answered, hows[index++])
  );
  // The row printed both presses: the stalled one timed out, and the next one was measured.
  expect(judged.presses).toMatchObject([
    { failedMs: 2_000, outcome: "failed", timedOut: true },
    { outcome: "shown" },
  ]);
});

// SLOW(>=2s): MODEL_AID_PRESSES Rewrites, each of a fresh ask whose asking session answers its side
// question once the card shows the rewrite.
test("Rewrite with a live asking session shows its rewrite at the model's speed", async ({
  page,
}, testInfo) => {
  await seedProject();
  await setLiveSessions([TESTER]);
  const answered = new Set<string>();
  expectMet(
    await measureRow(testInfo, "rewrite, live session", "rewrite", PRESSES, async () =>
      pressRewriteLive(page, answered)
    )
  );
});

// SLOW(>=2s): MODEL_AID_PRESSES Rewrites, each of a fresh ask whose asking session Envoy reads as
// unresponsive.
test("Rewrite with an unresponsive asking session shows its rewrite at the model's speed", async ({
  page,
}, testInfo) => {
  await seedProject();
  await setLiveSessions([TESTER]);
  await setSessionState(TESTER.session_id, "unresponsive");
  expectMet(
    await measureRow(testInfo, "rewrite, unresponsive session", "rewrite", PRESSES, async () =>
      measureRewrite(page, await seedRecord())
    )
  );
});

// SLOW(>=2s): MODEL_AID_PRESSES Rewrites with instructions, each of a fresh ask whose asking
// session Envoy reads as unresponsive, so that the row with instructions and the one without read
// the same record and wait for nobody.
test("Rewrite with instructions shows its rewrite at the model's speed", async ({
  page,
}, testInfo) => {
  await seedProject();
  await setLiveSessions([TESTER]);
  await setSessionState(TESTER.session_id, "unresponsive");
  expectMet(
    await measureRow(testInfo, "rewrite with instructions", "rewrite", PRESSES, async () =>
      measureRewrite(page, await seedRecord(), { instructions: INSTRUCTIONS })
    )
  );
});

// SLOW(>=2s): MODEL_AID_PRESSES Defines, each of words of a fresh ask.
test("Define shows its meaning at the model's speed", async ({ page }, testInfo) => {
  await seedProject();
  const judged = await measureRow(testInfo, "define", "define", PRESSES, async () => {
    const seeded = await seedRecord();
    if (!OWN_MODEL) {
      const rule = defineRule(WORDS, MEANING, [(await definingBlockLink(seeded)).link]);
      await setModelRules([{ ...rule, reply: { ...rule.reply, delayMs: STAND_IN_DELAY_MS } }]);
      await forgetModelRequests();
    }
    const hand = await openSurface(page, "reading pane", seeded);
    await hand.grab();
    await selectWords(hand.question, WORDS);
    await armPress(page, undefined, DEFINE_WATCH);
    await page.keyboard.press("d");
    const press = await pressEnded(page, PRESS_LIMIT_MS);
    await page.keyboard.press("Escape");
    return { press, standIn: OWN_MODEL ? undefined : await standInGaps(press, DEFINE_PROMPT) };
  });
  expectMet(judged);
});
