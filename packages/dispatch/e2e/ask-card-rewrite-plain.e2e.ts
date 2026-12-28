/** @stack real */

import {
  badgeOf,
  keptRewrite,
  rewriteRule,
  type Seeded,
  type Surface,
  seedProject,
  seedSurface,
} from "./ask-card";
import { setModelRules } from "./fake-model-helpers";
import { drawer, peekTrigger } from "./inbox-drawer";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const FIRST_NEW_PHRASE = "Before any ledger row moves";

const VIEWPORT = { height: 900, width: 1440 };
const STEP_PX = 16;
const STILL_FRAMES = 4;
const STILL_PX = 1;
const AFTER_END_MS = 3_000;
const DRAWING_MS = 9_000;
const SIDE_MS = 300;
const UNMEASURABLE_GAP_MS = 50;

const PARAGRAPHS = [
  "The flip audit compares each ledger row with its mirror before a move, and it stops the move when a row and its mirror disagree. Today it runs after the nightly export, so a move that starts while the export is still writing is checked against rows that are up to an hour old, and a stale row can pass the check.",
  "Should the flip audit run before the ledger moves, or should the move go first and the audit check it after the export lets go of its lock? The second way keeps the export on time but lets a bad move stand until the audit reaches it, which on a busy night can be the next morning.",
] as const;

const REWRITTEN_PARAGRAPHS = [
  "Before any ledger row moves, the flip audit compares that row with its mirror, and it stops the move when the two disagree. At present the audit runs only after the nightly export ends, so a move that starts while the export is still writing is checked against rows that can be as much as an hour old, and a stale row can then pass the check without anyone noticing it was never fresh.",
  "So the choice is this: should the flip audit run before the ledger moves, or should the move go first and the audit check it once the export has let go of its lock? The second way keeps the export on its schedule, but it lets a bad move stand until the audit reaches that row, which on a busy night will not be before the next morning.",
] as const;

function rewritten(question: string): string {
  let text = question;
  let replaced = 0;
  PARAGRAPHS.forEach((paragraph, index) => {
    if (!text.includes(paragraph)) return;
    text = text.replace(paragraph, () => REWRITTEN_PARAGRAPHS[index] ?? paragraph);
    replaced += 1;
  });
  if (replaced === 0)
    throw new Error(`the recorded question holds no seeded paragraph: ${JSON.stringify(text)}`);
  return text;
}

async function seedCard(): Promise<Seeded> {
  return seedSurface("reading pane", { question: PARAGRAPHS.join("\n\n") });
}

interface Opened {
  readonly card: Locator;
  readonly cardSelector: string;
  readonly question: Locator;
}

async function openPlain(page: Page, surface: Surface, seeded: Seeded): Promise<Opened> {
  const cardOf = `[data-ask-card="${seeded.askId}"]`;
  if (surface === "reading pane") {
    await page.goto(`/?item=${seeded.askId}`);
    const cardSelector = `[data-testid="inbox-pane"] ${cardOf}`;
    const card = page.locator(cardSelector);
    await expect(card, "the reading pane draws the ask's card").toBeVisible();
    return { card, cardSelector, question: card.locator("[data-ask-question]") };
  }
  await page.goto(`/issues/${seeded.issueKey}/conversation`);
  const cardSelector = `[data-turn] ${cardOf}`;
  const card = page.locator(cardSelector);
  await expect(card, "the conversation tab draws the ask's card").toBeVisible();
  return { card, cardSelector, question: card.locator("[data-ask-question]") };
}

async function placeBeforePress(page: Page, opened: Opened): Promise<void> {
  const option = opened.card.locator("[data-ask-option]").first();
  await option.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
  await expect(option).toBeFocused();
  const options = opened.card
    .locator("fieldset")
    .filter({ has: page.locator("[data-ask-option]") });
  await options.evaluate((element) => element.scrollIntoView({ block: "center" }));
  const top = await options.evaluate((element) => Math.round(element.getBoundingClientRect().top));
  expect(top, "the options are in view").toBeGreaterThanOrEqual(0);
  expect(top, "the options are in view").toBeLessThanOrEqual(VIEWPORT.height);
  await expect(option).toBeFocused();
  await stillBeforePress(opened);
}

async function stillBeforePress(opened: Opened): Promise<void> {
  await opened.question.evaluate((element, frames) => {
    const { promise, reject, resolve } = Promise.withResolvers<void>();
    let last = Number.NaN;
    let same = 0;
    let read = 0;
    const step = () => {
      const height = element.getBoundingClientRect().height;
      same = Math.abs(height - last) < 0.5 ? same + 1 : 0;
      last = height;
      read += 1;
      if (same >= frames) resolve();
      else if (read > 180) {
        reject(new Error(`the question's height never settled: ${height} px over ${read} frames`));
      } else requestAnimationFrame(step);
    };
    requestAnimationFrame(step);
    return promise;
  }, STILL_FRAMES);
}

interface Sample {
  readonly t: number;
  readonly question: number | null;
  readonly height: number | null;
  readonly drawing: number | null;
  readonly options: number | null;
  readonly answer: number | null;
  readonly scrollY: number;
  readonly pane: number;
  readonly asked: string;
  readonly phraseVisible?: boolean;
  readonly badge: string | null;
  readonly wording: string | null;
  readonly busy: string | null;
  readonly live: string | null;
  readonly focusKept: boolean;
}

declare global {
  interface Window {
    __plainSamples?: Sample[];
    __plainPressAt?: number;
  }
}

function startSampler(page: Page, opened: Opened): Promise<void> {
  return page.evaluate(
    ({ cardSelector, phrase }) => {
      const samples: Sample[] = [];
      window.__plainSamples = samples;
      window.addEventListener("keydown", (event) => {
        if (event.key === "r") window.__plainPressAt = performance.now();
      }, true);
      const phraseInView = (question: Element | undefined | null, viewport: Element | null) => {
        if (!question || !question.textContent?.includes(phrase)) return false;
        if (!question.checkVisibility({ opacityProperty: true, visibilityProperty: true })) {
          return false;
        }
        const box = question.getBoundingClientRect();
        const pane = viewport?.getBoundingClientRect();
        const clip = {
          top: Math.max(0, box.top, pane?.top ?? 0),
          bottom: Math.min(window.innerHeight, box.bottom, pane?.bottom ?? window.innerHeight),
          left: Math.max(0, box.left, pane?.left ?? 0),
          right: Math.min(window.innerWidth, box.right, pane?.right ?? window.innerWidth),
        };
        const nodes = document.createTreeWalker(question, NodeFilter.SHOW_TEXT);
        for (let node = nodes.nextNode(); node !== null; node = nodes.nextNode()) {
          const offset = node.textContent?.indexOf(phrase) ?? -1;
          if (offset < 0) continue;
          const range = document.createRange();
          range.setStart(node, offset);
          range.setEnd(node, offset + phrase.length);
          const rects = Array.from(range.getClientRects());
          return rects.length > 0 && rects.every((rect) =>
            rect.top >= clip.top && rect.bottom <= clip.bottom &&
            rect.left >= clip.left && rect.right <= clip.right
          );
        }
        return false;
      };
      const focused = document.activeElement;
      const tenths = (value: number) => Math.round(value * 10) / 10;
      const sample = (t: number) => {
        const card = document.querySelector(cardSelector);
        const question = card?.querySelector("[data-ask-question]");
        const options = [...(card?.querySelectorAll("fieldset") ?? [])].find(
          (set) => set.querySelector("[data-ask-option]") !== null
        );
        const answer = card?.querySelector("[data-ask-answer]");
        const pane = document.querySelector('[data-testid="inbox-pane-scroller"]');
        const paneTop = pane?.scrollTop ?? 0;
        const down = window.scrollY + paneTop;
        const pageTop = (element: Element | null | undefined) =>
          element == null ? null : tenths(element.getBoundingClientRect().top + down);
        const box = question?.getBoundingClientRect();
        samples.push({
          answer: pageTop(answer),
          asked: question?.textContent?.trim() ?? "",
          badge: card?.querySelector("[data-ask-rewrite]")?.textContent ?? null,
          busy: question?.getAttribute("aria-busy") ?? null,
          focusKept: document.activeElement === focused,
          drawing:
            question?.firstElementChild == null
              ? null
              : tenths(question.firstElementChild.getBoundingClientRect().height),
          height: box === undefined ? null : tenths(box.height),
          live: question?.getAttribute("aria-live") ?? null,
          options: pageTop(options),
          pane: paneTop,
          phraseVisible: phraseInView(
            question,
            question?.closest('[data-testid="inbox-pane-scroller"]') ?? null
          ),
          question: box === undefined ? null : tenths(box.top + down),
          scrollY: window.scrollY,
          t,
          wording: question?.getAttribute("data-ask-wording") ?? null,
        });
        requestAnimationFrame(sample);
      };
      return new Promise<void>((resolve) =>
        requestAnimationFrame((t) => {
          sample(t);
          requestAnimationFrame(() => resolve());
        })
      );
    },
    { cardSelector: opened.cardSelector, phrase: FIRST_NEW_PHRASE }
  );
}

async function samplesOf(page: Page): Promise<Sample[]> {
  const samples = await page.evaluate(() => window.__plainSamples ?? []);
  expect(samples.length, "the sampler recorded frames").toBeGreaterThan(30);
  return samples;
}

type Measure = "question" | "options" | "answer" | "height" | "drawing";

function oneMove(samples: readonly Sample[], index: number, measure: Measure): number | null {
  const before = samples[index - 1];
  const after = samples[index];
  if (before === undefined || after === undefined) return null;
  const from = before[measure];
  const to = after[measure];
  if (from === null || to === null) return null;
  return Math.round((to - from) * 10) / 10;
}

function largestMove(
  samples: readonly Sample[],
  from: number,
  to: number,
  measures: readonly Measure[]
): { at: number; measure: Measure; px: number } {
  let largest = { at: 0, measure: measures[0] ?? "question", px: 0 };
  for (let index = Math.max(from, 1); index <= to; index += 1) {
    for (const measure of measures) {
      const px = oneMove(samples, index, measure);
      if (px !== null && Math.abs(px) > Math.abs(largest.px)) {
        largest = { at: Math.round((samples[index]?.t ?? 0) - (samples[0]?.t ?? 0)), measure, px };
      }
    }
  }
  return largest;
}

function expectMeasured(samples: readonly Sample[], from: number, to: number): void {
  const gaps: { at: number; ms: number }[] = [];
  for (let index = from + 1; index <= to; index += 1) {
    const ms = Math.round((samples[index]?.t ?? 0) - (samples[index - 1]?.t ?? 0));
    if (ms > UNMEASURABLE_GAP_MS)
      gaps.push({ at: Math.round((samples[index]?.t ?? 0) - (samples[0]?.t ?? 0)), ms });
  }
  test.info().annotations.push({
    description: gaps.map((gap) => `${gap.ms} ms at ${gap.at} ms`).join(", ") || "none",
    type: "gaps the reading missed",
  });
  expect(
    gaps,
    `the reading missed frames, so this run measures nothing: ${gaps
      .map((gap) => `${gap.ms} ms at ${gap.at} ms`)
      .join(", ")}`
  ).toStrictEqual([]);
}

function firstWordsAt(samples: readonly Sample[]): number {
  const baseline = samples[0]?.asked ?? "";
  const index = samples.findIndex((sample) => sample.asked !== "" && sample.asked !== baseline);
  expect(index, "a frame drew the draft's first words").toBeGreaterThan(0);
  return index;
}

function savedWordingAt(samples: readonly Sample[], after: number): number {
  const marked = samples.some((sample) => sample.wording !== null);
  if (marked) {
    const drawing = samples.findIndex(
      (sample, index) => index >= after && sample.wording === "shown"
    );
    expect(drawing, "the card drew a wording of its own").toBeGreaterThanOrEqual(0);
    const index = samples.findIndex((sample, at) => at > drawing && sample.wording === "saved");
    expect(index, "a frame drew the saved wording in the card").toBeGreaterThan(0);
    return index;
  }
  const last = samples.at(-1)?.asked ?? "";
  expect(last, "the card ended with a question drawn").not.toBe("");
  const index = samples.findIndex((sample, at) => at >= after && sample.asked === last);
  expect(index, "a frame drew the question's last wording").toBeGreaterThan(0);
  return index;
}

interface Step {
  readonly px: number;
  readonly ms: number;
}

interface HeightRun {
  readonly steps: Step[];
  readonly px: number;
}

function heightChanges(samples: readonly Sample[], from: number, to: number): HeightRun[] {
  const runs: HeightRun[] = [];
  let steps: Step[] = [];
  const close = () => {
    if (steps.length > 0) {
      runs.push({ px: steps.reduce((sum, step) => sum + step.px, 0), steps });
    }
    steps = [];
  };
  for (let index = Math.max(from, 1); index <= to; index += 1) {
    if (Math.abs(oneMove(samples, index, "drawing") ?? 0) > 0.5) close();
    const move = oneMove(samples, index, "height");
    const ms = (samples[index]?.t ?? 0) - (samples[index - 1]?.t ?? 0);
    if (move !== null && Math.abs(move) > 0.5 && ms > 0) steps.push({ ms, px: move });
    else close();
  }
  close();
  return runs;
}

function speed(step: Step | undefined): number {
  return step === undefined ? 0 : Math.abs(step.px) / step.ms;
}

const FASTER_PX_PER_MS = STILL_PX / 16.7;

function easesOut(steps: readonly Step[]): boolean {
  const grew = steps
    .map((step, index) => ({ index, speed: speed(step) }))
    .filter(
      ({ index, speed: now }) => index >= 1 && now > speed(steps[index - 1]) + FASTER_PX_PER_MS
    );
  if (grew.length > 1) return false;
  const [opening] = grew;
  if (opening === undefined) return true;
  return opening.index === 1 && opening.speed <= speed(steps[opening.index + 1]) + FASTER_PX_PER_MS;
}

function distinctLengths(samples: readonly Sample[], from: number, to: number): number {
  const lengths = new Set<number>();
  for (let index = from; index <= to; index += 1) {
    const asked = samples[index]?.asked ?? "";
    if (asked !== "") lengths.add(asked.length);
  }
  return lengths.size;
}

function sideBefore(samples: readonly Sample[], saved: number): number {
  const until = (samples[saved]?.t ?? 0) - SIDE_MS;
  let index = saved;
  while (index > 0 && (samples[index]?.t ?? Number.POSITIVE_INFINITY) > until) index -= 1;
  return index;
}

function sideAfter(samples: readonly Sample[], saved: number): number {
  const until = (samples[saved]?.t ?? 0) + SIDE_MS;
  let index = saved;
  while (index + 1 < samples.length && (samples[index]?.t ?? Infinity) < until) index += 1;
  return index;
}

function stationaryWindow(samples: readonly Sample[], applied: number): { lo: number; hi: number } {
  const firstWords = firstWordsAt(samples);
  const saved = savedWordingAt(samples, firstWords);
  const lo = sideBefore(samples, saved);
  const hi = sideAfter(samples, saved);
  expect(
    (samples[saved]?.t ?? 0) - (samples[lo]?.t ?? 0),
    "the interval before the saved wording spans at least 300 ms"
  ).toBeGreaterThanOrEqual(SIDE_MS);
  expect(
    (samples[hi]?.t ?? 0) - (samples[saved]?.t ?? 0),
    "the interval after the saved wording spans at least 300 ms"
  ).toBeGreaterThanOrEqual(SIDE_MS);
  expect(applied, "the badge reached Rewritten within the window").toBeGreaterThanOrEqual(
    firstWords
  );
  return { lo, hi };
}

function expectStationary(samples: readonly Sample[], applied: number): void {
  const { lo, hi } = stationaryWindow(samples, applied);
  expectMeasured(samples, lo, hi);
  const top = largestMove(samples, lo + 1, hi, ["question"]);
  test.info().annotations.push({
    description: `${top.px} px of ${top.measure}, ${top.at} ms after sampling began`,
    type: "largest move of the question's top in the interval",
  });
  expect(
    Math.abs(top.px),
    `the question's top moves ${top.px} px, ${top.at} ms after sampling began`
  ).toBeLessThanOrEqual(STILL_PX);
  const below = largestMove(samples, lo + 1, hi, ["options", "answer"]);
  test.info().annotations.push({
    description: `${below.px} px of ${below.measure}, ${below.at} ms after sampling began`,
    type: "largest move below the question in the interval",
  });
  expect(
    Math.abs(below.px),
    `what is below the question moves ${below.px} px of ${below.measure} in one frame`
  ).toBeLessThanOrEqual(STEP_PX);
  expectMeasured(samples, 1, samples.length - 1);
  const overRun = largestMove(samples, 1, samples.length - 1, ["options", "answer"]);
  test.info().annotations.push({
    description: `${overRun.px} px of ${overRun.measure} at ${overRun.at} ms`,
    type: "largest one-frame move below the question over the whole run",
  });
  expect(
    Math.abs(overRun.px),
    `over the whole run, what is below the question moves ${overRun.px} px of ${overRun.measure} in one frame`
  ).toBeLessThanOrEqual(STEP_PX);
  const topOverRun = largestMove(samples, 1, samples.length - 1, ["question"]);
  expect(
    Math.abs(topOverRun.px),
    `over the whole run, the question's top moves ${topOverRun.px} px in one frame`
  ).toBeLessThanOrEqual(STILL_PX);
  const unread = samples
    .slice(1, samples.length)
    .filter(
      (sample) => sample.options === null || sample.answer === null || sample.question === null
    );
  expect(
    unread.length,
    `${unread.length} frames read no options, answer box or question, so they measure nothing`
  ).toBe(0);
  for (const [name, at] of [
    ["the first draft words", firstWordsAt(samples)],
    ["the saved wording", savedWordingAt(samples, firstWordsAt(samples))],
  ] as const) {
    const move = largestMove(samples, at, at, ["options", "answer", "question"]);
    test.info().annotations.push({
      description: `${move.px} px of ${move.measure}`,
      type: `move in the frame of ${name}`,
    });
    expect(
      Math.abs(move.px),
      `the frame of ${name} moves ${move.measure} by ${move.px} px`
    ).toBeLessThanOrEqual(STILL_PX);
  }
  const changes = heightChanges(samples, 1, samples.length - 1);
  test.info().annotations.push({
    description:
      changes.map((change) => change.steps.map((step) => step.px).join(" ")).join(" | ") || "none",
    type: "steps of each change of the question's height",
  });
  expect(
    changes.length,
    "the question's height changed while the words came, so the ease is exercised"
  ).toBeGreaterThan(0);
  for (const change of changes)
    expect(
      easesOut(change.steps),
      `the steps ${change.steps.map((step) => `${step.px} px in ${Math.round(step.ms)} ms`).join(", ")} never grow`
    ).toBe(true);
  const grew = distinctLengths(samples, firstWordsAt(samples), hi);
  test.info().annotations.push({
    description: `${grew} distinct text lengths`,
    type: "distinct text lengths of the draft",
  });
  expect(
    grew,
    "the card drew the rewrite's words as they streamed, not only at the end"
  ).toBeGreaterThan(2);
  const drawing = samples[firstWordsAt(samples)];
  expect(drawing?.live, "the draft's region is a polite live region").toBe("polite");
  expect(drawing?.busy, "the draft's region is busy while the words come").toBe("true");
  expect(samples[hi]?.busy ?? null, "the region is not busy once the text settles").toBeNull();
  const lost = samples.findIndex((sample, index) => index <= hi && !sample.focusKept);
  expect(lost, "the focus stays on the reader's option through the draft and the end").toBe(-1);
}

function lastIndexBy(samples: readonly Sample[], until: number): number {
  let index = 0;
  while (index + 1 < samples.length && (samples[index + 1]?.t ?? Infinity) <= until) index += 1;
  expect(samples[samples.length - 1]?.t ?? 0, "the sampler ran past the window").toBeGreaterThan(
    until
  );
  return index;
}

async function pressRewrite(page: Page, askId: string): Promise<void> {
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${askId}/rewrites`
  );
  await page.keyboard.press("r");
  expect((await answered).status()).toBe(202);
}

function countStreams(page: Page, askId: string): () => number {
  let reads = 0;
  page.on("request", (request) => {
    if (
      request.method() === "GET" &&
      new URL(request.url()).pathname === `/api/v1/asks/${askId}/rewrites/stream`
    )
      reads += 1;
  });
  return () => reads;
}

function drawnSamples(move: number): Sample[] {
  const frames = 360;
  const saved = 120;
  return Array.from({ length: frames }, (_, index) => {
    const after = index >= saved;
    const moved = after ? move : 0;
    return {
      answer: 600 + moved,
      asked: index < 10 ? "ask" : `ask ${"word ".repeat(Math.min(index, 40))}`,
      badge: index >= saved - 5 ? "Rewritten" : "Rewriting…",
      busy: after ? null : "true",
      drawing: 300 + Math.min(index, 40),
      focusKept: true,
      height: 300 - (index >= saved + 1 ? 4 : 0) + (index >= saved + 20 ? 6 : 0),
      live: "polite",
      options: 400 + moved,
      pane: 0,
      question: 200,
      scrollY: 0,
      t: index * 16.7,
      wording: after ? "saved" : "shown",
    };
  });
}

function shrunkSamples(): Sample[] {
  const samples = drawnSamples(0);
  const shrink = 130;
  return samples.map((sample, index) =>
    index >= shrink ? { ...sample, question: (sample.question ?? 0) - 24 } : sample
  );
}

function jumpedSamples(jump: number): Sample[] {
  const samples = drawnSamples(0);
  const at = 130;
  return samples.map((sample, index) =>
    index >= at
      ? { ...sample, answer: (sample.answer ?? 0) + jump, options: (sample.options ?? 0) + jump }
      : sample
  );
}

function stalledSamples(gap: number): Sample[] {
  const samples = drawnSamples(0);
  const at = 130;
  return samples.map((sample, index) => (index >= at ? { ...sample, t: sample.t + gap } : sample));
}

function heldSamples(steps: readonly number[], retargetAt: number): Sample[] {
  const samples = drawnSamples(0);
  const start = 20;
  let height = samples[0]?.height ?? 300;
  let drawing = samples[0]?.drawing ?? 300;
  return samples.map((sample, index) => {
    const step = steps[index - start];
    if (step !== undefined) height += step;
    if (index === retargetAt) drawing += 40;
    return { ...sample, drawing, height };
  });
}

test("the per-frame rule passes a smooth draft and fails a shrink or a jump", () => {
  expect(() => expectStationary(drawnSamples(0), 115)).not.toThrow();
  expect(() => expectStationary(shrunkSamples(), 115)).toThrow(/question's top moves/);
  expect(() => expectStationary(jumpedSamples(24), 115)).toThrow(/below the question moves/);
  expect(() => expectStationary(stalledSamples(133), 115)).toThrow(/measures nothing/);
});

test("one change of the drawing's height starts one ease, not two", () => {
  const accelerating = [1, 16, 12, 8, 4];
  expect(() => expectStationary(heldSamples(accelerating, -1), 115)).toThrow(/never grow/);
  expect(() => expectStationary(heldSamples(accelerating, 20), 115)).toThrow(/never grow/);
  expect(() => expectStationary(heldSamples([6, 5.4, 4.8, 4.1, 3.2], 20), 115)).not.toThrow();
});

for (const surface of ["reading pane", "conversation"] as const) {
  // SLOW(>=2s): a rewrite in 50 ms pieces, and every frame to 3 s after it applies.
  test(`a plain card keeps its question in place through a Rewrite: ${surface}`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedCard();
    const reply = await keptRewrite(seeded.askId, rewritten);
    await setModelRules([rewriteRule(reply, { chunkMs: 50, delayMs: 1_000 })]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    try {
      const page = await alice.newPage();
      const opened = await openPlain(page, surface, seeded);
      await placeBeforePress(page, opened);
      await startSampler(page, opened);
      await pressRewrite(page, seeded.askId);
      await expect(badgeOf(opened.card)).toHaveText("Rewritten", { timeout: 30_000 });
      await page.waitForTimeout(AFTER_END_MS + 200);

      const samples = await samplesOf(page);
      const applied = samples.findIndex((sample) => sample.badge === "Rewritten");
      lastIndexBy(samples, (samples[applied]?.t ?? 0) + AFTER_END_MS);
      expectStationary(samples, applied);
      const pressedAt = await page.evaluate(() => window.__plainPressAt);
      if (pressedAt === undefined) throw new Error("The sampler missed the Rewrite keypress");
      await test.info().attach("plain-rewrite-frames", {
        body: JSON.stringify({ pressedAt, samples }),
        contentType: "application/json",
      });
      const maxGap = Math.max(...samples.slice(1).map(
        (sample, index) => sample.t - samples[index]!.t
      ));
      expect(maxGap, "the raw animation clock missed no interval over 50 ms").toBeLessThanOrEqual(50);
      const newPhrase = samples.findIndex((sample) => sample.phraseVisible);
      expect(samples[0]?.asked).not.toContain(FIRST_NEW_PHRASE);
      expect(newPhrase, "a distinct phrase was visible in the streamed draft").toBeGreaterThan(0);
      expect(newPhrase).toBeLessThan(applied);
      expect((samples[newPhrase]?.t ?? 0) - pressedAt).toBeGreaterThan(0);
      const move = largestMove(samples, newPhrase, newPhrase, ["options", "answer", "question"]);
      expect(Math.abs(move.px), "first visible new phrase frame").toBeLessThanOrEqual(STILL_PX);
      for (const [index, paragraph] of REWRITTEN_PARAGRAPHS.entries()) {
        if (PARAGRAPHS[index] !== undefined) await expect(opened.question).toContainText(paragraph);
      }
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a card is opened and nothing is pressed, and every frame is read for 9 s.
test("a plain card with no Rewrite draws its question once and never moves", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedCard();
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlain(page, "reading pane", seeded);
    await placeBeforePress(page, opened);
    await startSampler(page, opened);
    await page.waitForTimeout(DRAWING_MS);
    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, (samples[0]?.t ?? 0) + DRAWING_MS - 500);
    expectMeasured(samples, 0, last);
    const largest = largestMove(samples, 1, last, ["question"]);
    test.info().annotations.push({
      description: `${largest.px} px of ${largest.measure}, ${largest.at} ms after the card was drawn`,
      type: "largest one-frame move with no Rewrite",
    });
    expect(
      Math.abs(largest.px),
      `with no Rewrite, the question moves ${largest.px} px in one frame, ${largest.at} ms after the card was drawn`
    ).toBeLessThanOrEqual(STILL_PX);
    expect(distinctLengths(samples, 0, last), "the question's text is drawn once").toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a rewrite in 50 ms pieces, and the stream requests one press opens.
test("a plain card opens one draft stream per press", async ({ browser }) => {
  await seedProject();
  const seeded = await seedCard();
  const reply = await keptRewrite(seeded.askId, rewritten);
  await setModelRules([rewriteRule(reply, { chunkMs: 50, delayMs: 1_000 })]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const streams = countStreams(page, seeded.askId);
    const opened = await openPlain(page, "reading pane", seeded);
    await placeBeforePress(page, opened);
    await pressRewrite(page, seeded.askId);
    await expect(opened.question).toContainText(REWRITTEN_PARAGRAPHS[0].slice(0, 60), {
      timeout: 30_000,
    });
    const grew = await page.evaluate(
      ({ askId, words }) =>
        [...document.querySelectorAll(`[data-ask-card="${askId}"] [data-ask-question]`)].some(
          (question) => (question.textContent ?? "").includes(words)
        ),
      { askId: seeded.askId, words: REWRITTEN_PARAGRAPHS[0].slice(0, 20) }
    );
    await expect(badgeOf(opened.card)).toHaveText("Rewritten", { timeout: 30_000 });
    const count = streams();
    test.info().annotations.push({
      description: `${count} stream requests for one press`,
      type: "one stream per press",
    });
    expect(grew, "the card drew the draft's words before the end").toBe(true);
    expect(count, "a press opens one draft stream").toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a rewrite in 50 ms pieces, read by two cards of the same ask on one page.
test("every card of one ask on a page reads one draft stream", async ({ browser }) => {
  await seedProject();
  const seeded = await seedCard();
  const reply = await keptRewrite(seeded.askId, rewritten);
  await setModelRules([rewriteRule(reply, { chunkMs: 50, delayMs: 1_000 })]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const streams = countStreams(page, seeded.askId);
    await page.goto(`/issues/${seeded.issueKey}/conversation`);
    const onPage = page.locator(`[data-ask-card="${seeded.askId}"]`);
    await expect(onPage.first(), "the conversation tab draws the ask's card").toBeVisible();
    await peekTrigger(page).click();
    const peeked = drawer(page).locator(`[data-ask-card="${seeded.askId}"]`);
    await expect(peeked, "the drawer draws the same ask again").toBeVisible();
    const copies = page.locator(`[data-ask-card="${seeded.askId}"]`);
    const shownCards = await copies.count();
    expect(shownCards, "the page draws the ask in more than one card").toBeGreaterThanOrEqual(2);

    const option = peeked.locator("[data-ask-option]").first();
    await option.focus();
    await expect(option).toBeFocused();
    await pressRewrite(page, seeded.askId);
    const words = REWRITTEN_PARAGRAPHS[0].slice(0, 40);
    await expect(peeked.locator("[data-ask-question]")).toContainText(words, { timeout: 30_000 });
    const drawnInAll = await page.evaluate(
      ({ askId, shown }) =>
        [...document.querySelectorAll(`[data-ask-card="${askId}"] [data-ask-question]`)].filter(
          (question) => (question.textContent ?? "").includes(shown)
        ).length,
      { askId: seeded.askId, shown: words }
    );
    const count = streams();
    test.info().annotations.push({
      description: `${count} stream requests for ${shownCards} cards of the ask`,
      type: "one stream for every card",
    });
    test.info().annotations.push({
      description: `${drawnInAll} of ${shownCards} cards drew the draft's words`,
      type: "cards drawing the draft",
    });
    expect(count, "every card of one ask reads one draft stream").toBe(1);
    expect(drawnInAll, "every card draws the draft as it streams").toBe(shownCards);
  } finally {
    await alice.close();
  }
});
