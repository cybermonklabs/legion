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
  figuresOf,
  type Miss,
  type Press,
  pressEnded,
  reportFigures,
} from "./model-aid-latency-lib";
import { expect, type Page, type TestInfo, test } from "./test";

test.describe.configure({ retries: 0 });

const PRESSES = Number(process.env.MODEL_AID_PRESSES ?? "3");
if (!Number.isInteger(PRESSES) || PRESSES < 1) {
  throw new Error(
    `MODEL_AID_PRESSES is ${process.env.MODEL_AID_PRESSES}: give a whole number from 1`
  );
}

const OWN_MODEL = Boolean(process.env.DISPATCH_REWRITE_DEFINE_MODEL_KIND);

const STAND_IN_GAP_MS = 1_000;

const PIECE_MS = 150;
const SIDE_REPLY_PIECE_MS = 1;

const BARS: Record<"define" | "rewrite", Bars> = {
  define: { firstWordMs: 5_000, wholeMs: 20_000 },
  rewrite: { firstWordMs: 5_000, wholeMs: 20_000 },
};

const PRESS_LIMIT_MS = 90_000;

const STAND_IN_DELAY_MS = 500;

const WORDS = "flip audit";
const MEANING = "The check that compares each ledger row with its mirror before the ledger moves.";
const SIDE_ANSWER = "The flip audit is the nightly check of the ledger's mirror.";

const INSTRUCTIONS = "shorter, keep the term flip audit";

const REWRITE_WATCH: AnswerWatch = {
  failed: { selector: '[data-ask-rewrite="failed"]' },
  whole: '[data-ask-rewrite="rewritten"]',
  words: "[data-ask-question]",
};

const DEFINE_WATCH: AnswerWatch = {
  failed: { selector: "[data-define-popover]", text: "could not define" },
  whole: '[data-define-popover]:not(:has([role="status"][aria-label^="Defining"]))',
  words: "[data-define-popover] [data-definition-meaning]",
};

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

async function seedRecord(): Promise<Seeded> {
  const seeded = await seedSurface("reading pane");
  for (let index = 1; index <= 9; index++) {
    await createComment(seeded.issueKey, { ask_id: seeded.askId, body: note(index) }, asTester);
  }
  return seeded;
}

interface Measured {
  readonly press: Press;
  readonly standIn?: { readonly calledMs: number; readonly drawnMs: number };
}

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

async function pressRewrite(page: Page, hand: Hand, instructions?: string): Promise<Press> {
  await hand.grab();
  if (instructions !== undefined) {
    await page.keyboard.press("Shift+R");
    const field = hand.card.locator("[data-rewrite-instructions-field]");
    await expect(field).toBeFocused();
    await field.fill(instructions);
  }
  await armPress(page, hand.card, REWRITE_WATCH);
  await page.keyboard.press(instructions === undefined ? "r" : "Enter");
  return pressEnded(page, PRESS_LIMIT_MS);
}

async function measureRewrite(
  page: Page,
  seeded: Seeded,
  variant: "live" | "unresponsive" | "with instructions"
): Promise<Measured> {
  const instructions = variant === "with instructions" ? INSTRUCTIONS : undefined;
  if (!OWN_MODEL) {
    const answer = await keptRewrite(seeded.askId);
    const replies = [
      rewriteRule(instructions === undefined ? answer : withKept(answer), {
        chunkMs: PIECE_MS,
        delayMs: STAND_IN_DELAY_MS,
        ...(instructions === undefined ? {} : { contains: instructed(instructions) }),
      }),
    ];
    if (variant === "live") {
      replies.unshift(
        rewriteRule(answer, {
          chunkMs: SIDE_REPLY_PIECE_MS,
          contains: SIDE_ANSWER,
          delayMs: STAND_IN_DELAY_MS,
        })
      );
    }
    await setModelRules(replies);
    await forgetModelRequests();
  }
  const hand = await openSurface(page, "reading pane", seeded);
  const press = await pressRewrite(page, hand, instructions);
  return { press, standIn: OWN_MODEL ? undefined : await standInGaps(press, REWRITE_PROMPT) };
}

async function pressRewriteLive(page: Page, answered: Set<string>): Promise<Measured> {
  const measured = await measureRewrite(page, await seedRecord(), "live");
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
  await replyToMessageDelivery(question, { attempt: 1, body: "An unrelated answer." }, tester);
  if (!OWN_MODEL) {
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

interface Judged {
  readonly failed: number;
  readonly misses: readonly Miss[];
}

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
  return { failed: figures.failed, misses };
}

const CALLED = "the stand-in's call after the press";
const DRAWN = "the words after the stand-in began its reply";

function expectMet(judged: Judged): void {
  expect(judged.failed, "a press failed").toBe(0);
  expect(judged.misses).toEqual([]);
}

// SLOW(>=2s): MODEL_AID_PRESSES Rewrites, each of a fresh ask whose asking session answers its side
// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
test("Rewrite with an unresponsive asking session shows its rewrite at the model's speed", async ({
  page,
}, testInfo) => {
  await seedProject();
  await setLiveSessions([TESTER]);
  await setSessionState(TESTER.session_id, "unresponsive");
  expectMet(
    await measureRow(testInfo, "rewrite, unresponsive session", "rewrite", PRESSES, async () =>
      measureRewrite(page, await seedRecord(), "unresponsive")
    )
  );
});

// SLOW(>=2s): MODEL_AID_PRESSES Rewrites with instructions, each of a fresh ask whose asking
test("Rewrite with instructions shows its rewrite at the model's speed", async ({
  page,
}, testInfo) => {
  await seedProject();
  await setLiveSessions([TESTER]);
  await setSessionState(TESTER.session_id, "unresponsive");
  expectMet(
    await measureRow(testInfo, "rewrite with instructions", "rewrite", PRESSES, async () =>
      measureRewrite(page, await seedRecord(), "with instructions")
    )
  );
});

// SLOW(>=2s): MODEL_AID_PRESSES Defines, each of words of a fresh ask.
// If this test fails because it is brittle, delete it.
test("Define shows its meaning at the model's speed", async ({ page }, testInfo) => {
  await seedProject();
  const judged = await measureRow(testInfo, "define", "define", PRESSES, async () => {
    const seeded = await seedRecord();
    if (!OWN_MODEL) {
      const rule = defineRule(WORDS, MEANING, [(await definingBlockLink(seeded)).link]);
      await setModelRules([
        { ...rule, reply: { ...rule.reply, chunkMs: PIECE_MS, delayMs: STAND_IN_DELAY_MS } },
      ]);
      await forgetModelRequests();
    }
    const hand = await openSurface(page, "reading pane", seeded);
    await hand.grab();
    await selectWords(hand.question, WORDS);
    await armPress(page, undefined, DEFINE_WATCH);
    await page.keyboard.press("d");
    const press = await pressEnded(page, PRESS_LIMIT_MS);
    if (!OWN_MODEL && press.outcome === "shown") {
      expect(press.firstWordMs, "the meaning appears before the completed reply").toBeLessThan(
        press.wholeMs
      );
    }
    await page.keyboard.press("Escape");
    return { press, standIn: OWN_MODEL ? undefined : await standInGaps(press, DEFINE_PROMPT) };
  });
  expectMet(judged);
});
