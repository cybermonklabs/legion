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
 * prints with the others.
 *
 * Three rows are controls. One holds every read that can carry the words back by the bar and 5 s
 * more, and passes only when the press shows its words and misses that bar, so the file passes
 * only where the bar can fail. One draws words into a hidden element and shows them later, and
 * passes only when the measure counts them from the frame that shows them. One shows nothing, and
 * passes only when the press ends as a failed one that timed out.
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
 *  after its reply the page may draw the words. A reply alone would not do: a run that waits for
 *  an answer before it calls the model gets its reply as late, and draws its words as soon after. */
const STAND_IN_GAP_MS = 1_000;

/** With a model of the caller's own: each aid's bars. Both draw their answer whole, so its first
 *  word is the whole answer: Rewrite's first word at most 15 s, and every whole answer at most
 *  20 s. */
const BARS: Record<"define" | "rewrite", Bars> = {
  define: { firstWordMs: 20_000, wholeMs: 20_000 },
  rewrite: { firstWordMs: 15_000, wholeMs: 20_000 },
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
 *  got its call and how long after the stand-in's reply the page drew its words. */
interface Measured {
  readonly press: Press;
  readonly standIn?: { readonly calledMs: number; readonly drawnMs: number };
}

/** With the stand-in: the two gaps of a shown press (`Measured.standIn`), read from the first call
 *  of `prompt` since the last forget. */
async function standInGaps(press: Press, prompt: string): Promise<Measured["standIn"]> {
  if (press.outcome !== "shown") return undefined;
  const call = (await modelRequests()).find((request) => request.text.includes(prompt));
  expect(call?.answeredAt, `the stand-in answered no call of ${prompt}`).toBeDefined();
  return {
    calledMs: Math.round((call?.receivedAt ?? 0) - press.pressedAt),
    drawnMs: Math.round(press.wordsAt - (call?.answeredAt ?? 0)),
  };
}

/** Presses `r` on the card in hand, and measures the press. */
async function pressRewrite(page: Page, hand: Hand): Promise<Press> {
  await hand.grab();
  await armPress(page, hand.card, REWRITE_WATCH);
  await page.keyboard.press("r");
  return pressEnded(page, PRESS_LIMIT_MS);
}

/** A fresh ask's Rewrite on the reading pane, measured, with the stand-in's rewrite scripted where
 *  the stand-in answers; `beforePress` runs once the card is drawn, right before the press. */
async function measureRewrite(
  page: Page,
  seeded: Seeded,
  beforePress: () => void = () => {}
): Promise<Measured> {
  if (!OWN_MODEL) {
    await setModelRules([
      rewriteRule(await keptRewrite(seeded.askId), { delayMs: STAND_IN_DELAY_MS }),
    ]);
    await forgetModelRequests();
  }
  const hand = await openSurface(page, "reading pane", seeded);
  beforePress();
  const press = await pressRewrite(page, hand);
  return { press, standIn: OWN_MODEL ? undefined : await standInGaps(press, REWRITE_PROMPT) };
}

/** A row's presses as the page drew them, and the bars they missed. */
interface Judged {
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
  if (OWN_MODEL) return { failed: figures.failed, misses: barsMissed(figures, BARS[aid]) };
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
  return { failed: figures.failed, misses };
}

const CALLED = "the stand-in's call after the press";
const DRAWN = "the words after the stand-in's reply";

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
    measureRewrite(page, await seedRecord(), held.start)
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

// SLOW(>=2s): the press is given 2 s to show anything, and shows nothing.
test("the control: a press that shows nothing within its limit ends as a failed press that timed out", async ({
  page,
}) => {
  await page.setContent(
    "<main><p data-words>Before</p><p data-whole hidden>Whole</p><p data-failed hidden></p></main>"
  );
  await armPress(page, undefined, {
    failed: { selector: "[data-failed]" },
    whole: "[data-whole]",
    words: "[data-words]",
  });
  await page.keyboard.press("d");
  // A Define whose model call stalls past the row's limit draws nothing, as this page does.
  expect(await pressEnded(page, 2_000)).toEqual({
    failedMs: 2_000,
    outcome: "failed",
    timedOut: true,
  });
});

// SLOW(>=2s): MODEL_AID_PRESSES Rewrites, each of a fresh ask whose asking session answers its side
// question once the card shows the rewrite.
test("Rewrite with a live asking session shows its rewrite at the model's speed", async ({
  page,
}, testInfo) => {
  await seedProject();
  await setLiveSessions([TESTER]);
  const answered = new Set<string>();
  const judged = await measureRow(
    testInfo,
    "rewrite, live session",
    "rewrite",
    PRESSES,
    async () => {
      const measured = await measureRewrite(page, await seedRecord());
      // The asking session answers late, once the card shows the rewrite.
      let question: string | undefined;
      await expect
        .poll(async () => {
          question = (await framesTo(TESTER.session_id)).find(
            (frame) => frame.actor.kind === "system" && !answered.has(frame.id)
          )?.id;
          return question;
        })
        .toBeDefined();
      if (question === undefined) throw new Error("the asking session got no side question");
      answered.add(question);
      await replyToMessageDelivery(question, { attempt: 1, body: SIDE_ANSWER }, tester);
      if (!OWN_MODEL) {
        // The answer's refine calls the stand-in too; the next press counts its calls from its own.
        await expect
          .poll(
            async () =>
              (await modelRequests()).filter(
                (request) => request.text.includes(SIDE_ANSWER) && request.answeredAt !== undefined
              ).length
          )
          .toBe(1);
      }
      return measured;
    }
  );
  expectMet(judged);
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
