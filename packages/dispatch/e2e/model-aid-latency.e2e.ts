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

const BARS: Record<"define" | "rewrite", Bars> = {
  define: { firstWordMs: 20_000, wholeMs: 20_000 },
  rewrite: { firstWordMs: 5_000, wholeMs: 20_000 },
};

const PRESS_LIMIT_MS = 90_000;

const STAND_IN_DELAY_MS = 500;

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

async function pressRewrite(page: Page, hand: Hand, limitMs: number): Promise<Press> {
  await hand.grab();
  await armPress(page, hand.card, REWRITE_WATCH);
  await page.keyboard.press("r");
  return pressEnded(page, limitMs);
}

interface RewritePress {
  readonly beforePress?: () => void;
  readonly delayMs?: number;
  readonly limitMs?: number;
}

async function measureRewrite(
  page: Page,
  seeded: Seeded,
  {
    beforePress = () => {},
    delayMs = STAND_IN_DELAY_MS,
    limitMs = PRESS_LIMIT_MS,
  }: RewritePress = {}
): Promise<Measured> {
  if (!OWN_MODEL) {
    await setModelRules([
      rewriteRule(await keptRewrite(seeded.askId), { chunkMs: PIECE_MS, delayMs }),
    ]);
    await forgetModelRequests();
  }
  const hand = await openSurface(page, "reading pane", seeded);
  beforePress();
  const press = await pressRewrite(page, hand, limitMs);
  return { press, standIn: OWN_MODEL ? undefined : await standInGaps(press, REWRITE_PROMPT) };
}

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
  readonly presses: readonly Press[];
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
  expect(judged.presses).toMatchObject([
    { failedMs: 2_000, outcome: "failed", timedOut: true },
    { outcome: "shown" },
  ]);
});

// SLOW(>=2s): MODEL_AID_PRESSES Rewrites, each of a fresh ask whose asking session answers its side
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
