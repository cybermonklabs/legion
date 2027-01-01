/** @stack real */

import type { Ask, AskOption, AskRewriteAnswer } from "../web/src/api/types";
import { createIssue, getArtifactText, latestVersion, resolveAsk } from "./api";
import {
  askNow,
  asTester,
  BLOCK,
  badgeOf,
  DEFINING_PARAGRAPH,
  FIRST_LINE,
  fixtureQuestion,
  keptRewrite,
  OPTIONS,
  openSurface,
  PICTURE_LINE,
  PROJECT,
  REF_LINE,
  RUN_LINK,
  rewriteRule,
  rewriteText,
  type Seeded,
  seedProject,
  seedSurface,
} from "./ask-card";
import {
  type HeightMotion,
  heightTransitionFrames,
  movementWithHeightTransition,
  observeAskHeight,
} from "./ask-card-height";
import { indexedBlockAsk, selectEditorQuote } from "./editor";
import { releaseModelCalls, resetFakeModel, setModelRules } from "./fake-model-helpers";
import { holdRequests } from "./held-press";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Request, type Response, test } from "./test";
import { asUser } from "./users";

const PARAGRAPHS = [
  "The flip audit compares each ledger row with its mirror before a move, and it stops the move when a row and its mirror disagree. Today it runs after the nightly export, so a move that starts while the export is still writing is checked against rows that are up to an hour old, and a stale row can pass the check.",
  "Two teams read the result of the audit. The ledger team wants the audit to run first, because a stopped move costs little to start again and a bad move costs a day to undo. The export team wants the move to run first, because the export holds a lock on the ledger and an audit that waits for that lock can miss its window. Both teams agree that the audit must see every row once.",
  "Should the flip audit run before the ledger moves, or should the move go first and the audit check it after the export lets go of its lock? The second way keeps the export on time but lets a bad move stand until the audit reaches it, which on a busy night can be the next morning.",
] as const;

const REWRITTEN_PARAGRAPHS = [
  "Before any ledger row moves, the flip audit compares that row with its mirror, and it stops the move when the two disagree. At present the audit runs only after the nightly export ends, so a move that starts while the export is still writing is checked against rows that can be as much as an hour old, and a stale row can then pass the check without anyone noticing.",
  "Two teams depend on what the audit finds. The ledger team asks for the audit to run first: a move that the audit stops costs little to start again, while a bad move that goes through can take a full day to undo. The export team asks for the move to run first: the export holds a lock on the ledger, and an audit that has to wait for that lock can miss the window it was given. Both teams agree that the audit has to see every row once.",
  "So the choice is this: should the flip audit run before the ledger moves, or should the move go first and the audit check it once the export lets go of its lock? The second way keeps the export on its schedule, but it lets a bad move stand until the audit reaches that row, which on a busy night can be the next morning.",
] as const;

const VIEWPORT = { height: 900, width: 1440 };
const BLOCK_VIEWPORT = { ...VIEWPORT, height: 840 };
const STEP_PX = 16;
const STILL_PX = 1;
const AFTER_END_MS = 5_000;
const DRAWING_MS = 9_000;

function questionOf(paragraphs: readonly string[]): string {
  const [first, second, third] = paragraphs;
  return `${FIRST_LINE}\n${first}\n\n${second}\n\n${third}\nThe run that found it: ${RUN_LINK}\n${REF_LINE}`;
}

async function seedBlock(question = questionOf(PARAGRAPHS), beforeBlock = ""): Promise<Seeded> {
  const options = OPTIONS.map((option) => `- ${option.label}: ${option.description}`).join("\n");
  const spec = `# Flip audit\n\n${DEFINING_PARAGRAPH}\n\n${beforeBlock}:::ask{#${BLOCK} urgency="high" multiple="false"}\n${question}\n\n${options}\n:::\n`;
  const issue = await createIssue(
    { assignee: "alice", force: true, project: PROJECT, spec, title: "Flip audit" },
    asTester
  );
  const ask = await indexedBlockAsk(issue.key, BLOCK);
  return { artifactId: issue.primary_artifact_id, askId: ask.id, issueKey: issue.key };
}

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

const LONGER = " It also says when the team that loses this choice hears of it, and from whom.";

async function longerDescription(askId: string, question = rewritten): Promise<string> {
  const ask = await askNow(askId);
  const [first, second] = ask.options ?? [];
  if (first === undefined || second === undefined)
    throw new Error("the ask has fewer than two options");
  const options: AskOption[] = [
    first,
    { ...second, description: `${second.description ?? ""}${LONGER}`.trim() },
  ];
  return rewriteText(question(await recordedBody(askId)), options, ask.multiple);
}

async function relabelled(askId: string, question = rewritten): Promise<string> {
  const ask = await askNow(askId);
  const [first, second] = ask.options ?? [];
  if (first === undefined || second === undefined)
    throw new Error("the ask has fewer than two options");
  const options: AskOption[] = [first, { ...second, label: `${second.label} now` }];
  return rewriteText(question(await recordedBody(askId)), options, ask.multiple);
}

async function recordedBody(askId: string): Promise<string> {
  const text = JSON.parse(await keptRewrite(askId, (question) => question)) as { body: string };
  return text.body;
}

type Place = "document page" | "reading pane" | "ask in no document";

interface Opened {
  readonly frame: Locator;
  readonly card: Locator;
  readonly frameSelector: string;
  readonly cardSelector: string;
  readonly question: Locator;
}

async function openPlace(
  page: Page,
  place: Place,
  seeded: Seeded,
  paneItem = seeded
): Promise<Opened> {
  const cardOf = `[data-ask-card="${seeded.askId}"]`;
  if (place === "ask in no document" || (place === "reading pane" && paneItem === seeded)) {
    await openSurface(page, "reading pane", seeded);
    const cardSelector = `[data-testid="inbox-pane"] ${cardOf}`;
    const card = page.locator(cardSelector);
    await expect(card, "the reading pane draws the ask's card").toHaveCount(1);
    return {
      card,
      cardSelector,
      frame: card,
      frameSelector: cardSelector,
      question: card.locator("[data-ask-question]"),
    };
  }
  const blockFrame = `[data-proof-block-type="ask"]:has(${cardOf})`;
  const frameSelector =
    place === "reading pane" ? `[data-testid="inbox-pane"] ${blockFrame}` : blockFrame;
  await openSurface(page, place === "reading pane" ? "reading pane" : "decision block", paneItem);
  await page.setViewportSize(BLOCK_VIEWPORT);
  const frame = page.locator(frameSelector);
  await expect(frame, `the ${place} draws the decision block`).toHaveCount(1);
  return {
    card: frame.locator(cardOf),
    cardSelector: `${frameSelector} ${cardOf}`,
    frame,
    frameSelector,
    question: frame.locator("[data-proof-block-content]"),
  };
}

async function placeBeforePress(page: Page, opened: Opened, place: Place): Promise<void> {
  const option = opened.card.locator("[data-ask-option]").first();
  await option.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
  await expect(option).toBeFocused();
  const options = opened.card
    .locator("fieldset")
    .filter({ has: page.locator("[data-ask-option]") });
  await options.evaluate((element) => element.scrollIntoView({ block: "center" }));
  const placed = await settledValue("the card's place before the press", async () => ({
    options: await options.evaluate((element) => {
      const rect = element.getBoundingClientRect();
      return { bottom: Math.round(rect.bottom), top: Math.round(rect.top) };
    }),
    question: await opened.question.evaluate((element) =>
      Math.round(element.getBoundingClientRect().top)
    ),
  }));
  expect(placed.options.top, "the options are in view").toBeGreaterThanOrEqual(0);
  expect(placed.options.bottom, "the options are in view").toBeLessThanOrEqual(VIEWPORT.height);
  if (place === "document page") {
    expect(placed.question, "the question's top is above the window").toBeLessThan(0);
  }
  await expect(option).toBeFocused();
}

interface Sample {
  readonly t: number;
  readonly options: number | null;
  readonly optionsHeight?: number;
  readonly optionWords?: string;
  readonly rich?: boolean;
  readonly answer: number | null;
  readonly answerCaret?: number | null;
  readonly scrollY: number;
  readonly pane: number | null;
  readonly question: number | null;
  readonly height: number | null;
  readonly heightMotion?: HeightMotion;
  readonly content: number | null;
  readonly holder: number | null;
  readonly asked: string;
  readonly visible: string;
  readonly original: boolean;
  readonly badge: string | null;
  readonly busy: string | null;
  readonly focusKept: boolean;
  readonly reduced: boolean;
  readonly margin: boolean;
  readonly wording: string | null;
}

declare global {
  interface Window {
    __placeSamples?: Sample[];
  }
}

async function startSampler(page: Page, opened: Opened, askId: string): Promise<void> {
  await observeAskHeight(page);
  return page.evaluate(
    ({ askId, cardSelector, frameSelector, marker, runLink, failedPicture }) => {
      const samples: Sample[] = [];
      window.__placeSamples = samples;
      const focused = document.activeElement;
      const tenths = (value: number) => Math.round(value * 10) / 10;
      const topOf = (element: Element | null | undefined) =>
        element == null ? null : tenths(element.getBoundingClientRect().top);
      const sample = (t: number) => {
        const frame = document.querySelector(frameSelector);
        const card = document.querySelector(cardSelector);
        const options = [...(card?.querySelectorAll("fieldset") ?? [])].find(
          (set) => set.querySelector("[data-ask-option]") !== null
        );
        const answer = card?.querySelector("[data-ask-answer]");
        const inBlock = frame !== card;
        const slot = inBlock
          ? frame?.querySelector("[data-dispatch-ask-question] [data-ask-question]")
          : card?.querySelector("[data-ask-question]");
        const pane = document.querySelector('[data-testid="inbox-pane-scroller"]');
        const original = inBlock && (frame?.hasAttribute("data-ask-original") ?? false);
        const shown =
          !inBlock || original ? slot : frame?.querySelector(":scope > [data-proof-block-content]");
        const box = shown?.getBoundingClientRect();
        const text = original || !inBlock ? shown?.firstElementChild : shown;
        const scrolled = window.scrollY + (pane?.scrollTop ?? 0);
        const holder = frame ?? card;
        const holderBox = holder?.getBoundingClientRect();
        const holderScrolled = pane?.contains(holder) ? scrolled : window.scrollY;
        const copies = [...document.querySelectorAll(`[data-ask-card="${askId}"]`)].filter(
          (copy) => copy !== card && !(frame?.contains(copy) ?? false)
        );
        const chart = shown?.querySelector<HTMLImageElement>('img[alt="Flip rate"]');
        const failed = shown?.querySelector<HTMLImageElement>(`img[alt="${failedPicture}"]`);
        const rich =
          chart !== null &&
          chart !== undefined &&
          chart.getBoundingClientRect().height > 0 &&
          chart.naturalWidth > 0 &&
          failed?.complete === true &&
          failed.naturalWidth === 0 &&
          shown?.querySelector(`a[href="${runLink}"]`)?.textContent === "audit report" &&
          shown.querySelector("code")?.textContent === "flip-audit";
        samples.push({
          answer: topOf(answer),
          answerCaret:
            answer instanceof HTMLTextAreaElement &&
            document.activeElement === answer &&
            answer.selectionStart === answer.selectionEnd
              ? answer.selectionStart
              : null,
          asked:
            (inBlock && !original ? "" : (slot?.textContent?.trim() ?? "")) ||
            (card?.querySelector("[data-ask-question]")?.textContent?.trim() ?? ""),
          badge: (frame ?? card)?.querySelector("[data-ask-rewrite]")?.textContent ?? null,
          busy: slot?.getAttribute("aria-busy") ?? null,
          content: text == null ? null : tenths(text.getBoundingClientRect().height),
          focusKept: document.activeElement === focused,
          height: box === undefined ? null : tenths(box.height),
          heightMotion: inBlock ? undefined : window.__askHeightMotion(shown ?? undefined),
          holder: holderBox === undefined ? null : tenths(holderBox.top + holderScrolled),
          margin: copies.some((copy) => copy.textContent?.includes(marker) ?? false),
          optionWords: options?.textContent ?? "",
          options: topOf(options),
          optionsHeight:
            options === undefined ? undefined : tenths(options.getBoundingClientRect().height),
          original,
          pane: pane === null ? null : pane.scrollTop,
          reduced: matchMedia("(prefers-reduced-motion: reduce)").matches,
          question: box === undefined ? null : tenths(box.top + scrolled),
          rich,
          wording: slot?.getAttribute("data-ask-wording") ?? null,
          scrollY: window.scrollY,
          t,
          visible: box && box.height > 0 ? (shown?.textContent?.trim() ?? "") : "",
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
    {
      askId,
      failedPicture: FAILED_PICTURE_CAPTION,
      runLink: RUN_LINK,
      cardSelector: opened.cardSelector,
      frameSelector: opened.frameSelector,
      marker: MARKER,
    }
  );
}

async function samplesOf(page: Page): Promise<Sample[]> {
  const samples = await page.evaluate(() => window.__placeSamples ?? []);
  expect(samples.length, "the sampler recorded a baseline and later frames").toBeGreaterThan(1);
  return samples;
}

async function samplesAfterBadge(page: Page, badge: string): Promise<Sample[]> {
  await page.waitForFunction(
    ({ badge, windowMs }) => {
      const samples = window.__placeSamples ?? [];
      const end = samples.find((sample) => sample.badge === badge);
      const last = samples.at(-1);
      return end !== undefined && last !== undefined && last.t > end.t + windowMs;
    },
    { badge, windowMs: AFTER_END_MS }
  );
  return samplesOf(page);
}

type Measure = "options" | "answer" | "scrollY" | "pane" | "question" | "height" | "holder";

interface Move {
  readonly at: number;
  readonly measure: Measure;
  readonly px: number;
}

function movesInto(
  samples: readonly Sample[],
  index: number,
  measures: readonly Measure[],
  measureTransition = false
): Move[] {
  const before = samples[index - 1];
  const after = samples[index];
  if (before === undefined || after === undefined) return [];
  return measures.flatMap((measure) => {
    const from = before[measure];
    const to = after[measure];
    if (from === null || to === null) return [];
    const at = Math.round(after.t - (samples[0]?.t ?? after.t));
    const px = to - from;
    const canFollowHeight = measure === "height" || measure === "answer" || measure === "options";
    const step =
      measureTransition && canFollowHeight && after.heightMotion !== undefined
        ? movementWithHeightTransition(px, after.heightMotion)
        : px;
    return [{ at, measure, px: Math.round(step * 10) / 10 }];
  });
}

function largestMove(
  samples: readonly Sample[],
  from: number,
  to: number,
  measures: readonly Measure[],
  measureTransition = false
): Move {
  let largest: Move = { at: 0, measure: measures[0] ?? "options", px: 0 };
  for (let index = Math.max(from, 1); index <= to; index += 1) {
    for (const move of movesInto(samples, index, measures, measureTransition)) {
      if (Math.abs(move.px) > Math.abs(largest.px)) largest = move;
    }
  }
  return largest;
}

function gapMove(samples: readonly Sample[], index: number, measure: "options" | "answer"): number {
  const gap = (sample: Sample | undefined): number | null =>
    sample === undefined || sample[measure] === null || sample.question === null
      ? null
      : sample[measure] - sample.question + sample.scrollY + (sample.pane ?? 0);
  const from = gap(samples[index - 1]);
  const to = gap(samples[index]);
  return from === null || to === null ? 0 : Math.round((to - from) * 10) / 10;
}

function noted(name: string, move: Move): Move {
  test.info().annotations.push({
    description: `${move.px} px of ${move.measure}, ${move.at} ms after sampling began`,
    type: name,
  });
  return move;
}

function firstWordsAt(samples: readonly Sample[], marker?: string): number {
  const baseline = samples[0]?.visible ?? "";
  if (marker !== undefined) expect(baseline).not.toContain(marker);
  const index = samples.findIndex(
    (sample) =>
      sample.busy === "true" &&
      (marker === undefined
        ? sample.asked !== "" && sample.asked !== baseline
        : sample.asked.includes(marker))
  );
  expect(index, "a frame drew the draft's first words").toBeGreaterThan(0);
  return index;
}

function savedWordingAt(samples: readonly Sample[], after: number): number {
  const drawing = samples.findIndex(
    (sample, index) => index >= after && sample.wording === "shown"
  );
  expect(drawing, "the card drew a wording of its own").toBeGreaterThanOrEqual(0);
  const index = samples.findIndex((sample, at) => at > drawing && sample.wording === "saved");
  expect(index, "a frame drew the saved wording in the card").toBeGreaterThan(0);
  return index;
}

function handBackAt(samples: readonly Sample[], after: number): number {
  const drafting = samples.findIndex((sample, index) => index >= after && sample.original);
  expect(drafting, "the block's own text was hidden for the draft").toBeGreaterThanOrEqual(0);
  const index = samples.findIndex((sample, at) => at > drafting && !sample.original);
  expect(index, "a frame gave the block's own text back").toBeGreaterThan(0);
  return index;
}

function lastIndexBy(samples: readonly Sample[], until: number): number {
  let index = 0;
  while (index + 1 < samples.length && (samples[index + 1]?.t ?? Infinity) <= until) index += 1;
  expect(samples[samples.length - 1]?.t ?? 0, "the sampler ran past the window").toBeGreaterThan(
    until
  );
  return index;
}

interface HeightChange {
  readonly steps: number[];
  readonly px: number;
  readonly frames: number;
}

function heightChanges(samples: readonly Sample[], last: number): HeightChange[] {
  const runs: HeightChange[] = [];
  let steps: number[] = [];
  let px = 0;
  let frames = 0;
  const close = () => {
    if (steps.length > 0) runs.push({ px, steps, frames });
    steps = [];
    px = 0;
    frames = 0;
  };
  for (let index = 1; index <= last; index += 1) {
    const before = samples[index - 1];
    const after = samples[index];
    if (before?.height == null || after?.height == null) {
      close();
      continue;
    }
    if (after.content !== before.content) close();
    const change = after.height - before.height;
    if (Math.abs(change) <= 0.5) {
      close();
      continue;
    }
    const elapsedFrames = heightTransitionFrames(after.heightMotion?.elapsedMs ?? 0);
    const step =
      after.heightMotion === undefined
        ? change
        : movementWithHeightTransition(change, after.heightMotion);
    steps.push(Math.round(step * 10) / 10);
    px += change;
    frames += elapsedFrames;
  }
  close();
  return runs;
}

function easesOut(steps: readonly number[]): boolean {
  return steps.every(
    (step, index) => index < 1 || Math.abs(step) <= Math.abs(steps[index - 1] ?? 0) + STILL_PX
  );
}

test("the ease check rejects growth after the first changed natural-height frame", () => {
  const expected: Expected = { end: "Rewritten", inBlock: false, margin: false, reduced: false };
  const frames = (heights: readonly number[], retargeted: boolean) =>
    drawnSamples(0).map((sample, index) => ({
      ...sample,
      content: retargeted && index >= 122 ? 270 : 300,
      height: heights[Math.max(0, index - 120)] ?? heights.at(-1) ?? 300,
    }));
  expect(() => expectNoJump(frames([300, 292, 286, 282, 280], true), 500, expected)).not.toThrow();
  expect(() => expectNoJump(frames([300, 292, 291, 275, 273], false), 500, expected)).toThrow(
    /never grow/
  );
  expect(() => expectNoJump(frames([300, 292, 291, 275, 273, 272], true), 500, expected)).toThrow(
    /never grow/
  );
});

test("the reduced-motion check catches later movement of Answer alone", () => {
  const expected: Expected = { end: "Rewritten", inBlock: false, margin: false, reduced: true };
  const still = drawnSamples(0).map((sample) => ({ ...sample, height: 300, reduced: true }));
  expect(() => expectNoJump(still, 500, expected)).not.toThrow();
  const shifted = still.map((sample, index) =>
    index < 161 ? sample : { ...sample, answer: (sample.answer ?? 0) + 5 }
  );
  expect(largestMove(shifted, 161, 161, ALL)).toMatchObject({ measure: "answer", px: 5 });
  expect(() => expectNoJump(shifted, 500, expected)).toThrow(/below the question/);
});

async function holdDraftAt(page: Page, askId: string, marker: string): Promise<void> {
  await page.addInitScript(
    ({ id, through }) => {
      const networkFetch = window.fetch.bind(window);
      const fetchWithHeldDraft = async (...request: Parameters<typeof fetch>) => {
        const response = await networkFetch(...request);
        if (
          response.body === null ||
          new URL(response.url, location.href).pathname !== `/api/v2/asks/${id}/rewrites/stream`
        ) {
          return response;
        }
        let pending = "";
        let shown = false;
        const stream = response.body
          .pipeThrough(new TextDecoderStream())
          .pipeThrough(
            new TransformStream<string, string>({
              transform(chunk, controller) {
                const events = (pending + chunk).split("\n\n");
                pending = events.pop() ?? "";
                for (const event of events) {
                  if (event.startsWith("event: draft\n")) {
                    if (shown) continue;
                    shown = event.includes(through);
                  }
                  controller.enqueue(`${event}\n\n`);
                }
              },
            })
          )
          .pipeThrough(new TextEncoderStream());
        return new Response(stream, { headers: response.headers, status: response.status });
      };
      window.fetch = Object.assign(fetchWithHeldDraft, { preconnect: window.fetch.preconnect });
    },
    { id: askId, through: marker }
  );
}

async function pressRewrite(page: Page, askId: string): Promise<string> {
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v2/asks/${askId}/rewrites`
  );
  await page.keyboard.press("r");
  const response = await answered;
  expect(response.status()).toBe(202);
  const answer = (await response.json()) as AskRewriteAnswer;
  expect(answer).toMatchObject({ ask_id: askId, rewrite: { state: "rewriting" }, started: true });
  expect(answer.rewrite.at).toBeTruthy();
  return answer.rewrite.at;
}

const ALL: readonly Measure[] = [
  "options",
  "answer",
  "scrollY",
  "pane",
  "question",
  "height",
  "holder",
];
const MARKER = "Before any ledger row moves";

interface Expected {
  readonly inBlock: boolean;
  readonly decision?: boolean;
  readonly reduced: boolean;
  readonly margin: boolean;
  readonly end: string;
  readonly firstWords?: string;
  readonly movesOnce?: boolean;
}

function expectReducedReflow(
  samples: readonly Sample[],
  ended: number,
  last: number,
  replaced: number,
  movesOnce = false
): void {
  const moved: number[] = [];
  for (let index = ended; index <= last; index += 1) {
    const options = gapMove(samples, index, "options");
    const answer = gapMove(samples, index, "answer");
    if (Math.abs(options) <= STILL_PX && Math.abs(answer) <= STILL_PX) continue;
    moved.push(index);
    test.info().annotations.push({
      description: `frame ${index}, Options ${options} px, Answer ${answer} px`,
      type: "move below the question",
    });
  }
  expect(
    moved.filter((index) => index !== replaced),
    `from the end, what is below the question moves in the frames ${moved.join(", ")}, and the saved wording is drawn in frame ${replaced}`
  ).toStrictEqual([]);
  if (movesOnce) {
    expect(moved, "what is below the question moves once in the saved frame").toStrictEqual([
      replaced,
    ]);
  }
}

function expectNoJump(samples: readonly Sample[], last: number, expected: Expected): void {
  expect(
    samples
      .slice(0, last + 1)
      .every(
        (sample) =>
          sample.height !== null &&
          sample.height > 0 &&
          sample.question !== null &&
          sample.holder !== null &&
          sample.options !== null &&
          sample.answer !== null
      ),
    "each frame measures the real question and both controls"
  ).toBe(true);
  const firstWords = firstWordsAt(samples, expected.firstWords);
  const ended = samples.findIndex((sample) => sample.badge === expected.end);
  expect(ended, `a frame drew the ${expected.end} badge`).toBeGreaterThan(firstWords);
  const first = noted(
    "move in the frame of the first draft words",
    largestMove(samples, firstWords, firstWords, ALL)
  );
  expect(
    Math.abs(first.px),
    `the frame of the first draft words moves ${first.measure} by ${first.px} px`
  ).toBeLessThanOrEqual(STILL_PX);
  const receiptPaint =
    expected.inBlock && expected.reduced
      ? samples.findIndex((sample, index) => index >= ended && sample.wording === "saved")
      : -1;
  const replaced = expected.inBlock
    ? receiptPaint >= 0
      ? receiptPaint
      : handBackAt(samples, firstWords)
    : savedWordingAt(samples, firstWords);
  expect(replaced).toBeLessThan(last);
  expect(samples[replaced]?.visible, "the saved question is drawn at hand-back").not.toBe("");
  const above: readonly Measure[] = ["question", "holder"];
  const top = noted(
    "largest move of the question's top and above",
    largestMove(samples, 1, last, above)
  );
  expect(
    Math.abs(top.px),
    `${top.measure} moves ${top.px} px, ${top.at} ms after sampling began`
  ).toBeLessThanOrEqual(STILL_PX);
  const changes = heightChanges(samples, last);
  test.info().annotations.push({
    description: changes.map((change) => change.steps.join(" ")).join(" | "),
    type: "steps of each change of the question's height",
  });
  if (expected.reduced) {
    for (const change of changes) {
      expect(change.steps.length, `a ${change.px} px change of height is whole in one frame`).toBe(
        1
      );
    }
    expectReducedReflow(samples, ended, last, replaced, expected.movesOnce);
  } else {
    const replace = noted(
      "move in the frame of the saved wording",
      largestMove(samples, replaced, replaced, ALL)
    );
    expect(
      Math.abs(replace.px),
      `the frame of the saved wording moves ${replace.measure} by ${replace.px} px`
    ).toBeLessThanOrEqual(STILL_PX);
    if (!expected.inBlock && expected.decision !== true) {
      const peak = Math.max(
        ...samples.slice(firstWords, replaced).map((sample) => sample.height ?? 0)
      );
      expect(
        peak - (samples[last]?.height ?? peak),
        "the card shrinks from its draft slot to the saved question"
      ).toBeGreaterThan(STILL_PX);
    }
    const largest = noted("largest movement per step", largestMove(samples, 1, last, ALL, true));
    expect(
      Math.abs(largest.px),
      `the largest movement per step is ${largest.px} px of ${largest.measure}, ${largest.at} ms after sampling began`
    ).toBeLessThanOrEqual(STEP_PX);
    for (const change of changes) {
      if (Math.abs(change.px) > STEP_PX) {
        expect(
          change.frames,
          `a ${change.px} px change of height takes at least 3 frames`
        ).toBeGreaterThanOrEqual(3);
      }
      expect(easesOut(change.steps), `the steps ${change.steps.join(", ")} never grow`).toBe(true);
    }
  }
  const drawing = samples[firstWords];
  expect(drawing?.busy, "the draft's region is busy while the words come").toBe("true");
  expect(samples[last]?.busy ?? null, "the region is not busy once the text settles").toBeNull();
  const lost = samples.findIndex((sample, index) => index <= last && !sample.focusKept);
  expect(lost, "the focus stays on the reader's option through the draft and the end").toBe(-1);
  if (expected.margin) {
    expect(
      samples.some((sample, index) => index < ended && sample.margin),
      "the margin's card shows the draft's words before the end"
    ).toBe(true);
  }
}

function drawnSamples(move: number): Sample[] {
  const frames = 540;
  const saved = 120;
  return Array.from({ length: frames }, (_, index) => {
    const after = index >= saved;
    const moved = index >= saved ? move : 0;
    return {
      answer: 600 + moved,
      asked: index < 10 ? "the agent's question" : "the rewritten question",
      badge: index >= saved - 5 ? "Rewritten" : "Rewriting…",
      busy: index < 10 || index >= saved ? null : "true",
      content: 300,
      focusKept: true,
      height: 300 - (index >= saved + 1 ? 4 : 0) - (index >= saved + 40 ? 6 : 0),
      holder: 100,
      margin: false,
      options: 400 + moved,
      original: false,
      pane: null,
      question: 200,
      reduced: false,
      scrollY: 0,
      t: index * 16.7,
      visible:
        index < 10
          ? "the agent's question"
          : after
            ? "the saved question"
            : "the rewritten question",
      wording: after ? "saved" : "shown",
    };
  });
}

test("the rows catch a move in the frame that draws the saved wording", () => {
  const still: Expected = { end: "Rewritten", inBlock: false, margin: false, reduced: false };
  expect(() => expectNoJump(drawnSamples(0), 500, still)).not.toThrow();
  expect(() => expectNoJump(drawnSamples(10), 500, still)).toThrow(/saved wording/);
});

test("the saved-wording check catches the pane moving with the controls still", () => {
  const expected: Expected = { end: "Rewritten", inBlock: false, margin: false, reduced: false };
  const frames = drawnSamples(0).map((sample) => ({ ...sample, pane: 9 }));
  const saved = savedWordingAt(frames, 10);
  expect(() => expectNoJump(frames, 500, expected)).not.toThrow();
  const shifted = frames.map((sample, index) => (index < saved ? sample : { ...sample, pane: 6 }));
  expect(largestMove(shifted, saved, saved, ALL)).toMatchObject({ measure: "pane", px: -3 });
  expect(() => expectNoJump(shifted, 500, expected)).toThrow();
});

test("first words are sampled before the next piece and only while drafting", () => {
  const frames = drawnSamples(0)
    .slice(0, 4)
    .map((sample, index) => ({
      ...sample,
      asked:
        [
          "Original question",
          "Original question",
          "Mirror-check.",
          "Mirror-check. The mirror agrees.",
        ][index] ?? "",
      busy: index < 2 ? null : "true",
      visible: index === 0 ? "Original question" : sample.visible,
    }));
  expect(firstWordsAt(frames, "Mirror-check.")).toBe(2);
});

function stalledSamples(jump: number): Sample[] {
  const samples = drawnSamples(0);
  const stall = 200;
  const gap = 133;
  return samples.map((sample, index) => ({
    ...sample,
    answer: (sample.answer ?? 0) + (index >= stall ? jump : 0),
    options: (sample.options ?? 0) + (index >= stall ? jump : 0),
    t: sample.t + (index >= stall ? gap : 0),
  }));
}

test("the placement check distinguishes jumps from easing across a gap", () => {
  const still: Expected = { end: "Rewritten", inBlock: false, margin: false, reduced: false };
  expect(() => expectNoJump(stalledSamples(33), 500, still)).toThrow(/largest movement/);
  expect(() => expectNoJump(stalledSamples(0), 500, still)).not.toThrow();
  const transition = stalledSamples(-33).map((sample, index) => ({
    ...sample,
    height: (sample.height ?? 0) - (index >= 200 ? 33 : 0),
    heightMotion: index === 200 ? { elapsedMs: 150, pixels: -33 } : undefined,
  }));
  const shiftedControl = transition.map((sample, index) =>
    index < 200 ? sample : { ...sample, answer: (sample.answer ?? 0) + 28 }
  );
  expect(() => expectNoJump(shiftedControl, 500, still)).toThrow(/largest movement/);
  const cancelled = transition.map((sample, index) =>
    index === 200 ? { ...sample, heightMotion: { elapsedMs: 33, pixels: -6 } } : sample
  );
  expect(() => expectNoJump(cancelled, 500, still)).toThrow(/largest movement/);
  expect(() => expectNoJump(transition, 500, still)).not.toThrow();
});

const PLAIN_BACKGROUND = PARAGRAPHS[0];
const PLAIN_CODE = "flip-audit";

async function seedPlace(place: Place): Promise<Seeded> {
  if (place !== "ask in no document") return seedBlock();
  const question = `${PLAIN_BACKGROUND}\n\n${PARAGRAPHS[2]} The command is \`${PLAIN_CODE}\`.`;
  expect(
    fixtureQuestion(question).length,
    "the actual POST wording fits the UTF-16 cap"
  ).toBeLessThanOrEqual(1_000);
  return seedSurface("reading pane", { question });
}

async function expectPlainQuestionDetails(question: Locator): Promise<void> {
  await expect(question.locator("code")).toHaveText(PLAIN_CODE);
  await expect(question.locator(`a[href="${RUN_LINK}"]`)).toBeVisible();
  await expect(question.getByRole("img", { name: "Flip rate" })).toHaveAttribute(
    "src",
    /^data:image\/png/
  );
}

const ROWS = [
  { place: "document page", reduced: false },
  { place: "reading pane", reduced: false },
  { place: "ask in no document", reduced: false },
  { place: "document page", reduced: true },
] as const satisfies readonly { place: Place; reduced: boolean }[];

for (const { place, reduced } of ROWS) {
  // SLOW(>=2s): stream the rewrite and read the card through settlement.
  test(`a question keeps its place through a Rewrite: ${place}${reduced ? ", reduced motion" : ""}`, async ({
    browser,
  }) => {
    await seedProject();
    const decision = place !== "ask in no document";
    const seeded = await seedPlace(place);
    const question = await recordedBody(seeded.askId);
    expect(question.length, "the seeded question is long").toBeGreaterThan(decision ? 1_000 : 500);
    const firstWord = "Mirror-check.";
    const plainRewrite = (body: string) =>
      rewritten(body.replace(`${PLAIN_BACKGROUND}\n\n`, `${firstWord}\n\n`));
    if (decision) {
      expect(rewritten(question).length, "the decision rewrite is longer").toBeGreaterThan(
        question.length
      );
    }
    const reply = decision
      ? await longerDescription(seeded.askId, (body) => `${firstWord}\n\n${rewritten(body)}`)
      : await keptRewrite(seeded.askId, plainRewrite);
    await setModelRules([rewriteRule(reply, { chunkMs: 50, delayMs: 1_000 })]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    try {
      const page = await alice.newPage();
      if (reduced) await page.emulateMedia({ reducedMotion: "reduce" });
      const opened = await openPlace(page, place, seeded);
      await placeBeforePress(page, opened, place);
      if (!decision) await expectPlainQuestionDetails(opened.question);
      await startSampler(page, opened, seeded.askId);
      await pressRewrite(page, seeded.askId);
      await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
      const samples = await samplesAfterBadge(page, "Rewritten");
      const applied = samples.findIndex((sample) => sample.badge === "Rewritten");
      const last = lastIndexBy(samples, (samples[applied]?.t ?? 0) + AFTER_END_MS);
      expectNoJump(samples, last, {
        decision,
        end: "Rewritten",
        firstWords: firstWord,
        inBlock: place === "document page",
        margin: place === "document page",
        reduced,
      });
      const expectedQuestion = decision ? rewritten(question) : plainRewrite(question);
      for (const [index, paragraph] of REWRITTEN_PARAGRAPHS.entries()) {
        if (expectedQuestion.includes(paragraph)) {
          await expect(opened.question).toContainText(paragraph);
        } else if (question.includes(PARAGRAPHS[index] ?? "")) {
          await expect(opened.question).not.toContainText(paragraph);
        }
      }
      if (decision) {
        await expect(
          opened.card.getByRole("radio", { name: new RegExp(LONGER.trim().slice(0, 40)) })
        ).toHaveCount(1);
        expect((await getArtifactText(seeded.artifactId)).markdown).toContain(
          REWRITTEN_PARAGRAPHS[1]
        );
      } else {
        await expect(opened.question).not.toContainText(PLAIN_BACKGROUND);
        await expectPlainQuestionDetails(opened.question);
      }
    } finally {
      await alice.close();
    }
  });
}

for (const reduced of [false, true]) {
  // SLOW(>=2s): stream a rewrite that Dispatch refuses and read through the return to original.
  test(`a decision block's question keeps its place when a streamed Rewrite is refused${reduced ? ", reduced motion" : ""}`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedBlock();
    const before = await getArtifactText(seeded.artifactId);
    const firstWord = "Mirror-check.";
    await setModelRules([
      rewriteRule(await relabelled(seeded.askId, (body) => `${firstWord}\n\n${rewritten(body)}`), {
        chunkMs: 50,
        delayMs: 1_000,
      }),
    ]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    try {
      const page = await alice.newPage();
      if (reduced) await page.emulateMedia({ reducedMotion: "reduce" });
      const opened = await openPlace(page, "document page", seeded);
      await placeBeforePress(page, opened, "document page");
      await startSampler(page, opened, seeded.askId);
      await pressRewrite(page, seeded.askId);
      await expect(badgeOf(opened.frame)).toHaveText("Rewrite failed", { timeout: 30_000 });
      const samples = await samplesAfterBadge(page, "Rewrite failed");
      const failed = samples.findIndex((sample) => sample.badge === "Rewrite failed");
      const last = lastIndexBy(samples, (samples[failed]?.t ?? 0) + AFTER_END_MS);
      expectNoJump(samples, last, {
        end: "Rewrite failed",
        firstWords: firstWord,
        inBlock: true,
        margin: false,
        movesOnce: reduced,
        reduced,
      });

      for (const paragraph of PARAGRAPHS) await expect(opened.question).toContainText(paragraph);
      await expect(opened.frame).not.toHaveAttribute("data-ask-original", "");
      expect((await getArtifactText(seeded.artifactId)).markdown).toBe(before.markdown);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a card is opened and nothing is pressed, and every frame is read for 9 s.
test("a card with no Rewrite draws its question once and never moves", async ({ browser }) => {
  await seedProject();
  const seeded = await seedPlace("ask in no document");
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "ask in no document", seeded);
    await placeBeforePress(page, opened, "ask in no document");
    await expectPlainQuestionDetails(opened.question);
    await startSampler(page, opened, seeded.askId);
    await page.waitForTimeout(DRAWING_MS);
    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, (samples[0]?.t ?? 0) + DRAWING_MS - 500);
    const largest = noted(
      "largest one-frame move with no Rewrite",
      largestMove(samples, 1, last, ALL)
    );
    expect(
      Math.abs(largest.px),
      `with no Rewrite, ${largest.measure} moves ${largest.px} px in one frame, ${largest.at} ms after the card was drawn`
    ).toBeLessThanOrEqual(STILL_PX);
  } finally {
    await alice.close();
  }
});

async function holdEditorMessages(page: Page, artifactId: string) {
  let holding = false;
  const messages: (() => void)[] = [];
  await page.routeWebSocket(
    (url) => url.pathname === `/ws/doc/${artifactId}`,
    (socket) => {
      const server = socket.connectToServer();
      server.onMessage((message) => {
        if (holding) messages.push(() => socket.send(message));
        else socket.send(message);
      });
    }
  );
  return {
    hold: () => {
      holding = true;
    },
    queued: () => messages.length,
    release: () => {
      holding = false;
      for (const send of messages.splice(0)) send();
    },
  };
}

async function allowNullDraft(page: Page, askId: string): Promise<void> {
  await page.addInitScript((id) => {
    const networkFetch = window.fetch.bind(window);
    const fetchWithNullDraft = async (...request: Parameters<typeof fetch>) => {
      const response = await networkFetch(...request);
      if (
        response.body === null ||
        new URL(response.url, location.href).pathname !== `/api/v2/asks/${id}/rewrites/stream`
      ) {
        return response;
      }
      let reset: () => void;
      const stream = response.body.pipeThrough(
        new TransformStream<Uint8Array, Uint8Array>({
          start(controller) {
            reset = () =>
              controller.enqueue(new TextEncoder().encode("event: draft\ndata: null\n\n"));
            document.addEventListener("test-reset-rewrite-draft", reset, { once: true });
          },
          flush() {
            document.removeEventListener("test-reset-rewrite-draft", reset);
          },
        })
      );
      return new Response(stream, { headers: response.headers, status: response.status });
    };
    window.fetch = Object.assign(fetchWithNullDraft, { preconnect: window.fetch.preconnect });
  }, askId);
}

// SLOW(>=2s): a held editor update separates the completed badge, toggle and hand-back.
test("the original toggle works before the editor receives the saved Rewrite", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  await setModelRules([rewriteRule(await longerDescription(seeded.askId), { chunkMs: 50 })]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const editor = await holdEditorMessages(page, seeded.artifactId);
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await page.route(
      (url) =>
        url.pathname === `/api/v1/artifacts/${seeded.artifactId}/text` &&
        url.searchParams.has("blocks"),
      (route) => route.fulfill({ status: 503 })
    );
    editor.hold();
    await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await expect.poll(editor.queued).toBeGreaterThan(0);
    const slot = opened.frame.locator("[data-dispatch-ask-question] [data-ask-question]");
    await expect(slot).toContainText(MARKER);
    await expect(opened.question).toContainText(PARAGRAPHS[0]);
    await expect(opened.question).toBeHidden();
    await page.keyboard.press("w");
    await expect(badgeOf(opened.frame)).toHaveText("Original");
    for (const text of PARAGRAPHS) await expect(slot).toContainText(text);
    await expect
      .poll(() => slot.evaluate((box) => box.scrollHeight - box.clientHeight))
      .toBeLessThanOrEqual(STILL_PX);
    await page.keyboard.press("w");
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten");
    await expect(opened.question).toBeHidden();
    editor.release();
    await expect(opened.question).toContainText(MARKER);
    await expect(opened.question).toBeVisible();
    await expect(slot).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

const FAILED_PICTURE_CAPTION = "Unreadable flip chart";
const FAILED_PICTURE = `![${FAILED_PICTURE_CAPTION}](data:image/png;base64,AA==)`;

for (const scenario of [
  "reduced motion",
  "a motion switch",
  "reduced motion without a draft",
  "an option-only Rewrite",
  "a taller saved decision",
] as const) {
  const switchMotion = scenario === "a motion switch";
  const optionsOnly = scenario === "an option-only Rewrite";
  const taller = scenario === "a taller saved decision";
  const noDraft = scenario === "reduced motion without a draft" || optionsOnly || taller;
  // SLOW(>=2s): the model and editor are released separately to sample the settled and hand-back paints.
  test(`a rich decision and reflowing options hand back together with ${scenario}`, async ({
    browser,
  }) => {
    await seedProject();
    const details = `Read the [audit report](${RUN_LINK}) and run \`flip-audit\`.`;
    const original = questionOf(PARAGRAPHS).replace(`The run that found it: ${RUN_LINK}`, details);
    const seeded = await seedBlock(`${original}\n${PICTURE_LINE}\n${FAILED_PICTURE}`);
    const before = await askNow(seeded.askId);
    const [first, second] = before.options ?? [];
    if (first === undefined || second === undefined) throw new Error("the question has no options");
    const savedWords = "The mirror must match the current export.";
    const firstSaved = "Keep the export running until the mirror matches.";
    const shorter = `${FIRST_LINE}\n${MARKER}, check the mirror. ${savedWords}\n${details}\n${REF_LINE}\n${PICTURE_LINE}\n${FAILED_PICTURE}`;
    const long = `${second.description ?? ""}${LONGER.repeat(4)}`;
    const saved = optionsOnly
      ? await recordedBody(seeded.askId)
      : taller
        ? `${shorter}\n\n${PARAGRAPHS.join("\n\n")}\n\n${REWRITTEN_PARAGRAPHS.join("\n\n")}`
        : shorter;
    const reply = rewriteText(
      saved,
      [
        switchMotion ? { ...first, description: firstSaved } : first,
        { ...second, description: long },
      ],
      before.multiple
    );
    const marker = optionsOnly ? PARAGRAPHS[0] : MARKER;
    const pauseAfter = reply.indexOf(marker) + marker.length;
    expect(pauseAfter).toBeGreaterThan(marker.length);
    const rule = rewriteRule(reply, { delayMs: 500 });
    await setModelRules([{ ...rule, reply: { ...rule.reply, pauseAfter } }]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    const resumeStream = Promise.withResolvers<void>();
    try {
      const page = await alice.newPage();
      const editor = await holdEditorMessages(page, seeded.artifactId);
      let requestedStream = false;
      if (noDraft) {
        await page.route(
          (url) => url.pathname === `/api/v2/asks/${seeded.askId}/rewrites/stream`,
          async (route) => {
            requestedStream = true;
            await resumeStream.promise;
            await route.continue().catch(() => undefined);
          }
        );
      } else {
        await holdDraftAt(page, seeded.askId, marker);
      }
      if (!switchMotion) await page.emulateMedia({ reducedMotion: "reduce" });
      const opened = await openPlace(page, "document page", seeded);
      await expect(opened.question.getByRole("img", { name: "Flip rate" })).toBeVisible();
      await expect(opened.question.getByRole("link", { name: "audit report" })).toHaveAttribute(
        "href",
        RUN_LINK
      );
      await expect(opened.question.locator("code")).toHaveText("flip-audit");
      const answer = opened.card.locator("[data-ask-answer]");
      await answer.fill("Keep these notes while the question is rewritten.");
      const composer = await answer.elementHandle();
      await placeBeforePress(page, opened, "document page");
      if (switchMotion) {
        await page.setViewportSize({ ...BLOCK_VIEWPORT, height: 1_200 });
        await opened.question.evaluate((node) =>
          window.scrollTo({
            top: window.scrollY + node.getBoundingClientRect().top - 115,
            behavior: "instant",
          })
        );
        await expect(opened.question).toBeInViewport({ ratio: 1 });
        await expect(answer).toBeInViewport({ ratio: 1 });
      }
      await startSampler(page, opened, seeded.askId);
      editor.hold();
      await pressRewrite(page, seeded.askId);
      const slot = opened.frame.locator("[data-dispatch-ask-question] [data-ask-question]");
      if (noDraft) {
        await expect.poll(() => requestedStream).toBe(true);
        await expect(slot).toHaveCount(0);
      } else {
        await expect(slot).toContainText(marker);
      }
      const caret = 12;
      if (switchMotion) {
        await answer.evaluate((field: HTMLTextAreaElement, offset) => {
          field.focus({ preventScroll: true });
          field.setSelectionRange(offset, offset);
        }, caret);
        await expect(answer).toBeFocused();
        await page.emulateMedia({ reducedMotion: "reduce" });
      }
      await expect
        .poll(releaseModelCalls, { message: "the real model response reaches its hold" })
        .toBe(1);
      await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
      resumeStream.resolve();
      await expect.poll(editor.queued).toBeGreaterThan(0);
      await expect(opened.question).toBeHidden();
      await expect(slot).toContainText(marker);
      const assertRich = async (scope: Locator) => {
        await expect(scope.getByRole("img", { name: "Flip rate" })).toBeVisible();
        const failed = scope.getByRole("img", { name: FAILED_PICTURE_CAPTION });
        await expect(failed).toHaveAttribute("src", "data:image/png;base64,AA==");
        await expect
          .poll(() =>
            failed.evaluate((image: HTMLImageElement) => image.complete && image.naturalWidth === 0)
          )
          .toBe(true);
        await expect(scope.getByRole("link", { name: "audit report" })).toHaveAttribute(
          "href",
          RUN_LINK
        );
        await expect(scope.locator("code")).toHaveText("flip-audit");
      };
      await assertRich(slot);
      await expect
        .poll(() =>
          page.evaluate(
            ({ optionsOnly, long, savedWords }) =>
              window.__placeSamples?.some((sample) =>
                optionsOnly
                  ? sample.optionWords?.includes(long)
                  : sample.visible.includes(savedWords)
              ) ?? false,
            { long, optionsOnly, savedWords }
          )
        )
        .toBe(true);
      expect(await answer.evaluate((node, original) => node === original, composer)).toBe(true);
      if (switchMotion) {
        const shortOption = opened.card.getByText(firstSaved, { exact: true });
        const longOption = opened.card.getByText(long, { exact: true });
        await expect(slot).toBeVisible();
        await expect(slot).toContainText(savedWords);
        await expect(shortOption).toBeVisible();
        await expect(longOption).toBeVisible();
        await expect(opened.question).not.toContainText(savedWords);
        const beforeSwitch = (await samplesOf(page)).length;
        await page.emulateMedia({ reducedMotion: "no-preference" });
        await expect
          .poll(() =>
            page.evaluate(
              (from) =>
                window.__placeSamples
                  ?.slice(from)
                  .filter((sample) => !sample.reduced && sample.original).length ?? 0,
              beforeSwitch
            )
          )
          .toBeGreaterThanOrEqual(3);
        await expect(
          shortOption,
          "the saved first description stays visible after the motion switch"
        ).toBeVisible();
        await expect(
          longOption,
          "the saved second description stays visible after the motion switch"
        ).toBeVisible();
        await expect(opened.question).toBeHidden();
        await expect(opened.question).not.toContainText(savedWords);
      }
      const heldFrames = (await samplesOf(page)).length;
      editor.release();
      await expect(slot).toHaveCount(0);
      await expect(opened.question).toContainText(marker);
      await assertRich(opened.question);
      await expect(opened.card.getByText(long)).toBeVisible();
      expect(await answer.evaluate((node, original) => node === original, composer)).toBe(true);
      await expect(answer).toHaveValue("Keep these notes while the question is rewritten.");

      await page.waitForFunction((from) => {
        const samples = window.__placeSamples ?? [];
        const returned = samples.find((sample, index) => index >= from && !sample.original);
        const last = samples.at(-1);
        return returned !== undefined && last !== undefined && last.t > returned.t + 1_000;
      }, heldFrames);
      const samples = await samplesOf(page);
      const rewritten = samples.findIndex((sample) => sample.badge === "Rewritten");
      expect(rewritten).toBeGreaterThan(1);
      const replaced = samples.findIndex((sample) =>
        optionsOnly ? sample.optionWords?.includes(long) : sample.visible.includes(savedWords)
      );
      expect(
        replaced,
        "the distinct saved wording first appears at settlement"
      ).toBeGreaterThanOrEqual(rewritten);
      expect(replaced, "the saved words are sampled while the room update is held").toBeLessThan(
        heldFrames
      );
      const handedBack = handBackAt(samples, rewritten);
      expect(handedBack).toBeGreaterThanOrEqual(heldFrames);
      const last = lastIndexBy(samples, (samples[handedBack]?.t ?? 0) + 1_000);
      expectReducedReflow(samples, rewritten, last, replaced, true);
      const after = samples[replaced];
      const preceding = samples[replaced - 1];
      expect(after?.reduced).toBe(true);
      if (!optionsOnly) {
        const delta = (after?.height ?? 0) - (preceding?.height ?? 0);
        expect(taller ? delta : -delta).toBeGreaterThan(16);
      }
      expect((after?.optionsHeight ?? 0) - (preceding?.optionsHeight ?? Infinity)).toBeGreaterThan(
        16
      );
      expect(Math.abs((after?.answer ?? 0) - (preceding?.answer ?? 0))).toBeGreaterThan(STILL_PX);
      const reflows = samples.slice(rewritten, last + 1).flatMap((sample, index) => {
        const at = rewritten + index;
        const previous = samples[at - 1];
        return Math.abs((sample.optionsHeight ?? 0) - (previous?.optionsHeight ?? 0)) > STILL_PX
          ? [at]
          : [];
      });
      expect(reflows, "options reflow only when the saved wording first appears").toStrictEqual([
        replaced,
      ]);
      expect(
        samples.slice(replaced + 1, last + 1).every((sample) => {
          const height = sample.height;
          return (
            height !== null && after?.height != null && Math.abs(height - after.height) <= STILL_PX
          );
        }),
        "question height stays fixed through hand-back and after it"
      ).toBe(true);
      if (switchMotion) {
        if (preceding?.question == null || after?.question == null) {
          throw new Error("the question must be drawn in both saved-frame samples");
        }
        const beforeTop = preceding.question - preceding.scrollY;
        const savedTop = after.question - after.scrollY;
        expect(beforeTop, "the question top is visible before the saved frame").toBeGreaterThan(0);
        expect(
          Math.abs(savedTop - beforeTop),
          "the question top stays in place on screen when the shorter wording appears"
        ).toBeLessThanOrEqual(STILL_PX);
        expect(
          Math.abs(largestMove(samples, replaced + 1, last, ["scrollY"]).px),
          "the page does not scroll after the saved frame"
        ).toBeLessThanOrEqual(STILL_PX);
        const settled = samples.slice(replaced, last + 1);
        expect(
          settled.every(
            (sample) =>
              sample.optionWords?.includes(firstSaved) && sample.optionWords.includes(long)
          ),
          "both saved descriptions stay drawn in every frame through hand-back"
        ).toBe(true);
        expect(
          Math.abs(largestMove(samples, replaced + 1, last, ["question", "options", "answer"]).px),
          "the question and controls keep their positions after the saved frame"
        ).toBeLessThanOrEqual(STILL_PX);
        expect(
          settled.every((sample) => sample.answerCaret === caret),
          "the answer composer keeps focus and its caret through hand-back"
        ).toBe(true);
      }
      for (const sample of samples.slice(replaced, last + 1)) expect(sample.rich).toBe(true);
      if (switchMotion) {
        const heldRange = await page.evaluate(
          () => document.documentElement.scrollHeight - document.documentElement.clientHeight
        );
        await page.mouse.move(16, 600);
        await page.mouse.wheel(0, -heldRange - 100);
        await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
        await expect
          .poll(() =>
            page.evaluate(
              () => document.documentElement.scrollHeight - document.documentElement.clientHeight
            )
          )
          .toBeLessThan(heldRange - STILL_PX);
      }
      if (!switchMotion && !optionsOnly && !noDraft) {
        await page.reload();
        const reopened = await openPlace(page, "document page", seeded);
        await badgeOf(reopened.frame).click();
        await expect(badgeOf(reopened.frame)).toHaveText("Original");
        const originalSlot = reopened.frame.locator(
          "[data-dispatch-ask-question] [data-ask-question]"
        );
        await expect(originalSlot).toContainText(PARAGRAPHS[0]);
        await assertRich(originalSlot);
      }
    } finally {
      resumeStream.resolve();
      await resetFakeModel();
      await alice.close();
    }
  });
}

interface SavedQuestionFrame {
  readonly t: number;
  readonly attached: number;
  readonly attachedFirst: string | null;
  readonly attachedLast: string | null;
  readonly displayed: number;
  readonly inEditor: boolean;
  readonly visible: string;
  readonly questionHeight: number;
  readonly lastParagraphBottom: number | null;
  readonly descriptions: readonly string[];
  readonly optionsTop: number;
  readonly optionsGap: number;
  readonly optionsHeight: number;
  readonly answerTop: number;
  readonly answerGap: number;
  readonly answerCaret: number | null;
}

declare global {
  interface Window {
    __savedQuestionFrames?: SavedQuestionFrame[];
    __savedQuestionBatch?: {
      readonly frames: readonly SavedQuestionFrame[];
      readonly continuedTo: number;
    };
  }
}

function observeSavedQuestionBatch(
  page: Page,
  opened: Opened,
  first: string,
  last: string
): Promise<SavedQuestionFrame> {
  return page.evaluate(
    ({ frameSelector, cardSelector, first, last }) => {
      const frame = document.querySelector(frameSelector);
      const card = document.querySelector(cardSelector);
      const answer = card?.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
      const options = card?.querySelector("fieldset:has([data-ask-option])");
      if (frame == null || answer == null || options == null) {
        throw new Error("The mounted decision has no question frame, options or Answer field.");
      }
      const markdownBody = ":is(.dispatch-markdown, [data-ask-saved-body])";
      const attachment = () =>
        Array.from(
          frame.querySelectorAll(
            `:scope > [data-dispatch-ask-question] > :is([data-ask-question], [data-ask-saved-question]) ${markdownBody}`
          )
        ).find((body) => body.firstElementChild?.textContent === first);
      const read = (t: number): SavedQuestionFrame => {
        const target = attachment();
        const drawing = frame.querySelector<HTMLElement>(
          ":scope > [data-dispatch-ask-question] > [data-ask-question]"
        );
        const editor = frame.querySelector<HTMLElement>(":scope > [data-proof-block-content]");
        const question = (drawing ?? editor)?.checkVisibility({ visibilityProperty: true })
          ? (drawing ?? editor)
          : null;
        const body = question?.querySelector<HTMLElement>(markdownBody) ?? question;
        const paragraphs = body?.querySelectorAll(":scope > p");
        const lastParagraph = paragraphs?.[paragraphs.length - 1]?.getBoundingClientRect();
        const questionRect = question?.getBoundingClientRect();
        const optionsRect = options.getBoundingClientRect();
        const frameTop = frame.getBoundingClientRect().top;
        const answerTop = answer.getBoundingClientRect().top;
        return {
          t,
          attached: target?.querySelectorAll(":scope > p").length ?? 0,
          attachedFirst: target?.firstElementChild?.textContent ?? null,
          attachedLast: target?.lastElementChild?.textContent ?? null,
          displayed: paragraphs?.length ?? 0,
          inEditor: question !== null && question === editor,
          visible: body?.innerText.trim() ?? "",
          questionHeight: questionRect?.height ?? 0,
          lastParagraphBottom:
            questionRect !== undefined && lastParagraph !== undefined && lastParagraph.height > 0
              ? lastParagraph.bottom - questionRect.top
              : null,
          descriptions: Array.from(options.querySelectorAll("label:has([data-ask-option])")).map(
            (row) =>
              row
                .querySelector<HTMLElement>(
                  "[data-ask-option-description], :scope > span.min-w-0 > span + span"
                )
                ?.innerText.trim() ?? ""
          ),
          optionsTop: optionsRect.top,
          optionsGap: optionsRect.top - frameTop,
          optionsHeight: optionsRect.height,
          answerTop,
          answerGap: answerTop - frameTop,
          answerCaret:
            document.activeElement === answer && answer.selectionStart === answer.selectionEnd
              ? answer.selectionStart
              : null,
        };
      };
      const frames: SavedQuestionFrame[] = [];
      window.__savedQuestionFrames = frames;
      let settledEditorFrames = 0;
      const sample = (t: number) => {
        const current = read(t);
        frames.push(current);
        settledEditorFrames =
          current.inEditor && current.displayed === 260 && current.visible.includes(last)
            ? settledEditorFrames + 1
            : 0;
        if (settledEditorFrames < 3) {
          requestAnimationFrame(sample);
        }
      };
      requestAnimationFrame(sample);

      const browserWindow: Window = window;
      const schedule = browserWindow.setTimeout.bind(browserWindow);
      const clear = browserWindow.clearTimeout.bind(browserWindow);
      browserWindow.setTimeout = (callback, delay, ...args) => {
        const target = delay === 0 && typeof callback === "function" ? attachment() : undefined;
        if (target?.childElementCount !== 250 || typeof callback !== "function") {
          return schedule(callback, delay, ...args);
        }
        browserWindow.setTimeout = schedule;
        let cancelled = false;
        const handle = schedule(() => {
          requestAnimationFrame((start) => {
            const initial = read(start);
            requestAnimationFrame((end) => {
              const next = read(end);
              schedule(() => {
                browserWindow.clearTimeout = clear;
                if (cancelled) return;
                Reflect.apply(callback, window, args);
                window.__savedQuestionBatch = {
                  frames: [initial, next],
                  continuedTo: target.querySelectorAll(":scope > p").length,
                };
              }, 0);
            });
          });
        }, 0);
        browserWindow.clearTimeout = (timer) => {
          if (timer === handle) {
            cancelled = true;
            browserWindow.clearTimeout = clear;
          }
          clear(timer);
        };
        return handle;
      };
      return read(performance.now());
    },
    { frameSelector: opened.frameSelector, cardSelector: opened.cardSelector, first, last }
  );
}

// SLOW(>=2s): a real saved Rewrite attaches in two batches while the editor update is held.
test("a mounted decision holds saved geometry through question DOM batches", async ({
  browser,
}, testInfo) => {
  await seedProject();
  const original = "Should the audit run before the ledger moves?";
  const seeded = await seedBlock(original);
  const first = "Before the move, check each ledger row.";
  const last = "Use the final mirror count to decide.";
  const saved = [first, ...Array.from({ length: 258 }, () => "Q."), last].join("\n\n");
  const descriptions = [
    "Audit every row against the export mirror.",
    `Check the mirror after the ledger moves.${LONGER.repeat(4)}`,
  ];
  const options = (await askNow(seeded.askId)).options ?? [];
  expect(options.map(({ label }) => label)).toEqual(OPTIONS.map(({ label }) => label));
  const reply = rewriteText(
    saved,
    options.map((option, index) => ({ ...option, description: descriptions[index] }))
  );
  const rule = rewriteRule(reply);
  await setModelRules([
    { ...rule, reply: { ...rule.reply, pauseAfter: reply.indexOf(first) + first.length } },
  ]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  const resumeStream = Promise.withResolvers<void>();
  try {
    const page = await alice.newPage();
    const room = await holdEditorMessages(page, seeded.artifactId);
    let requestedStream = false;
    await page.route(
      (url) => url.pathname === `/api/v2/asks/${seeded.askId}/rewrites/stream`,
      async (route) => {
        requestedStream = true;
        await resumeStream.promise;
        await route.continue().catch(() => undefined);
      }
    );
    await page.emulateMedia({ reducedMotion: "reduce" });
    const opened = await openPlace(page, "document page", seeded);
    await expect(opened.question).toContainText(original);
    const slot = opened.frame.locator("[data-dispatch-ask-question] > [data-ask-question]");
    const answer = opened.card.locator("[data-ask-answer]");
    const notes = "Keep these audit notes.";
    const caret = 12;
    await answer.fill(notes);
    const composer = await answer.elementHandle();
    await opened.card
      .locator("[data-ask-option]")
      .first()
      .evaluate((element: HTMLElement) => element.focus({ preventScroll: true }));
    room.hold();
    const at = await pressRewrite(page, seeded.askId);
    await expect.poll(() => requestedStream).toBe(true);
    await expect(slot).toHaveCount(0);
    await answer.evaluate((field: HTMLTextAreaElement, offset) => {
      field.focus({ preventScroll: true });
      field.setSelectionRange(offset, offset);
    }, caret);
    const before = await observeSavedQuestionBatch(page, opened, first, last);
    expect(before).toMatchObject({
      answerCaret: caret,
      attached: 0,
      displayed: 1,
      visible: original,
      descriptions: options.map(({ description }) => description),
    });
    await expect
      .poll(releaseModelCalls, { message: "the real model response reaches its hold" })
      .toBe(1);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await expect.poll(room.queued).toBeGreaterThan(0);
    await expect
      .poll(() => page.evaluate(() => window.__savedQuestionBatch?.continuedTo), {
        message: "the intercepted timer attaches the final ten paragraphs to the same body",
      })
      .toBe(260);
    await expect
      .poll(() =>
        page.evaluate(
          (last) =>
            window.__savedQuestionFrames?.some(
              (frame) => frame.displayed === 260 && frame.visible.includes(last)
            ),
          last
        )
      )
      .toBe(true);
    const { batch, frames } = await page.evaluate(() => ({
      batch: window.__savedQuestionBatch,
      frames: window.__savedQuestionFrames ?? [],
    }));
    await testInfo.attach("forced saved-question DOM batch frames", {
      body: JSON.stringify({ before, batch, frames }, null, 2),
      contentType: "application/json",
    });
    expect(batch?.frames).toMatchObject([
      { attached: 250, attachedFirst: first, attachedLast: "Q." },
      { attached: 250, attachedFirst: first, attachedLast: "Q." },
    ]);
    const [initial, next] = batch?.frames ?? [];
    expect(next?.t ?? 0, "the held batch spans two real frames").toBeGreaterThan(
      initial?.t ?? Infinity
    );
    const firstForcedFrame = frames.findIndex(({ t }) => t === initial?.t);
    expect(
      firstForcedFrame,
      "the continuous sampler observes the forced frames"
    ).toBeGreaterThanOrEqual(0);
    expect(frames[firstForcedFrame + 1]?.t).toBe(next?.t);
    const shown = frames.findIndex(({ visible }) => visible.includes(first));
    expect(shown, "saved wording appears in the sampled frames").toBeGreaterThanOrEqual(0);
    const full = frames[shown];
    if (full === undefined) throw new Error("The sampler did not record displayed saved wording.");
    expect(
      full,
      "the first visible saved words arrive with the complete question and descriptions"
    ).toMatchObject({
      displayed: 260,
      inEditor: false,
      attachedLast: last,
      descriptions,
      answerCaret: caret,
    });
    expect(full.visible).toContain(last);
    expect(
      full.lastParagraphBottom ?? Infinity,
      "the first saved drawing fits the last paragraph in its visible box"
    ).toBeLessThanOrEqual(full.questionHeight + STILL_PX);
    expect(shown, "both forced frames precede the visible saved question").toBeGreaterThan(
      firstForcedFrame + 1
    );
    for (const held of frames.slice(0, shown)) {
      expect(held).toMatchObject({
        displayed: before.displayed,
        visible: original,
        descriptions: before.descriptions,
        answerCaret: caret,
      });
      for (const key of [
        "questionHeight",
        "optionsTop",
        "optionsGap",
        "optionsHeight",
        "answerTop",
        "answerGap",
      ] as const) {
        expect(
          Math.abs(held[key] - before[key]),
          `${key} stays fixed during the hold`
        ).toBeLessThanOrEqual(STILL_PX);
      }
    }
    expect(full.questionHeight - before.questionHeight).toBeGreaterThan(STEP_PX);
    expect(full.optionsGap - before.optionsGap).toBeGreaterThan(STEP_PX);
    expect(full.optionsHeight - before.optionsHeight).toBeGreaterThan(STILL_PX);
    expect(full.answerGap - before.answerGap).toBeGreaterThan(full.optionsGap - before.optionsGap);
    await expect(slot).toBeVisible();
    await expect(opened.question).toHaveCount(1);
    await expect(opened.question).toBeHidden();
    await expect(opened.question).toContainText(original);
    await expect(opened.question).not.toContainText(last);
    const savedAsk = await askNow(seeded.askId);
    expect(savedAsk.rewrite?.block_receipt?.run_at).toBe(at);
    expect(savedAsk.options?.map(({ id }) => id)).toEqual(options.map(({ id }) => id));
    room.release();
    await expect(opened.question).toBeVisible();
    await expect(opened.question).toContainText(last);
    await expect(slot).toHaveCount(0);
    for (const description of descriptions) {
      await expect(opened.card.getByText(description)).toBeVisible();
    }
    expect(await answer.evaluate((node, original) => node === original, composer)).toBe(true);
    await expect(answer).toHaveValue(notes);
    await expect(answer).toBeFocused();
    await expect
      .poll(
        () =>
          page.evaluate(
            (last) =>
              window.__savedQuestionFrames
                ?.slice(-3)
                .filter(
                  (frame) =>
                    frame.inEditor && frame.displayed === 260 && frame.visible.includes(last)
                ).length ?? 0,
            last
          ),
        { message: "the sampler records three complete frames from the live editor" }
      )
      .toBe(3);
    const settled = await page.evaluate(
      (start) => window.__savedQuestionFrames?.slice(start) ?? [],
      shown
    );
    await testInfo.attach("saved question through editor hand-back", {
      body: JSON.stringify(settled, null, 2),
      contentType: "application/json",
    });
    const handBack = settled.findIndex(({ inEditor }) => inEditor);
    expect(handBack, "the editor takes over after the saved drawing was visible").toBeGreaterThan(
      0
    );
    expect(settled.slice(handBack)).toHaveLength(3);
    for (const [index, sample] of settled.entries()) {
      expect(sample).toMatchObject({
        answerCaret: caret,
        displayed: 260,
        descriptions,
        inEditor: index >= handBack,
      });
      expect(sample.visible).toContain(first);
      expect(sample.visible).toContain(last);
      expect(
        sample.lastParagraphBottom ?? Infinity,
        "the visible question box contains the laid-out last paragraph"
      ).toBeLessThanOrEqual(sample.questionHeight + STILL_PX);
      for (const key of ["questionHeight", "optionsGap", "optionsHeight", "answerGap"] as const) {
        expect(
          Math.abs(sample[key] - full[key]),
          `${key} stays fixed during editor hand-back`
        ).toBeLessThanOrEqual(STILL_PX);
      }
    }
  } finally {
    resumeStream.resolve();
    await resetFakeModel();
    await alice.close();
  }
});

// SLOW(>=2s): two real Rewrites with the second Ask read and room delivery separated.
for (const round of [1, 2, 3])
  test(`a mounted decision draws the later settled Rewrite while its room update is held, probe ${round}`, async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  await setModelRules([rewriteRule(await longerDescription(seeded.askId), { chunkMs: 50 })]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const seen: [number, string][] = [];
    let logging = false;
    const t0 = Date.now();
    const note = (line: string) => {
      if (logging) seen.push([Date.now() - t0, line]);
    };
    const path = (url: string) => url.replace(/^[a-z]+:\/\/[^/]+/, "");
    page.on("request", (r) => note(`req ${r.method()} ${path(r.url())}`));
    page.on("requestfinished", (r) => note(`fin ${r.method()} ${path(r.url())}`));
    page.on("websocket", (ws) => {
      ws.on("framereceived", (frame) =>
        note(
          `ws ${path(ws.url())} ${typeof frame.payload === "string" ? frame.payload.slice(0, 400) : `bytes ${frame.payload.length}`}`
        )
      );
    });
    const room = await holdEditorMessages(page, seeded.artifactId);
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    const first = await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Rewriting…");
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    const slot = opened.frame.locator("[data-dispatch-ask-question] [data-ask-question]");
    await expect(opened.question).toContainText(MARKER);
    await expect(opened.question).toBeVisible();
    await expect(slot).toHaveCount(0);

    const later = "The later audit uses the export's closing tally.";
    await setModelRules([
      rewriteRule(await keptRewrite(seeded.askId, (body) => body.replace(MARKER, later)), {
        chunkMs: 50,
      }),
    ]);
    const secondPage = await alice.newPage();
    const other = await openPlace(secondPage, "document page", seeded);
    await placeBeforePress(secondPage, other, "document page");
    const asksUrl = new RegExp(`/api/v[12]/issues/${seeded.issueKey}/asks(?:\\?|$)`);
    // Each ask event also has the page read the ask itself again (["ask-thread", id]), and that
    // read carries the later receipt as well: both wait, so the slot can learn it from neither.
    const askUrl = new RegExp(`/api/v[12]/asks/${seeded.askId}(?:\\?|$)`);
    const reads = await holdRequests(page, "GET", asksUrl);
    const askReads = await holdRequests(page, "GET", askUrl);
    let second: string;
    let settledRead: Promise<Response>;
    await page.evaluate((origin) => {
      const into = window as unknown as { __slotSeen?: [number, string][] };
      const lines: [number, string][] = [];
      into.__slotSeen = lines;
      let last = "";
      const check = () => {
        const found = document.querySelectorAll("[data-dispatch-ask-question] [data-ask-question]");
        const badge = document.querySelector("[data-ask-rewrite]")?.getAttribute("data-ask-rewrite") ?? "-";
        const now = `slot ${found.length} badge ${badge} ${(found[0]?.textContent ?? "").slice(0, 90)}`;
        if (now !== last) lines.push([Date.now() - origin, now]);
        last = now;
      };
      check();
      new MutationObserver(check).observe(document.body, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
    }, t0);
    logging = true;
    room.hold();
    try {
      second = await pressRewrite(secondPage, seeded.askId);
      expect(second).not.toBe(first);
      await expect.poll(reads.count).toBeGreaterThan(0);
      await expect
        .poll(async () => (await askNow(seeded.askId)).rewrite?.block_receipt?.run_at)
        .toBe(second);
      await expect.poll(room.queued).toBeGreaterThan(0);
      await expect(badgeOf(opened.frame)).toHaveText("Rewritten");
      await expect(opened.question).toContainText(MARKER);
      try {
        await expect(slot).toHaveCount(0, { timeout: 5_000 });
      } catch (error) {
        const slotSeen = await page.evaluate(
          () => (window as unknown as { __slotSeen?: [number, string][] }).__slotSeen ?? []
        );
        const all = [...seen, ...slotSeen].sort((a, b) => a[0] - b[0]);
        throw new Error(
          `PROBE first=${first} second=${second} held asks=${reads.count()} ask=${askReads.count()}\n${all.map(([at, line]) => `${at} ${line}`).join("\n")}\n${String(error).slice(0, 300)}`
        );
      }
      settledRead = page.waitForResponse(
        (response) =>
          response.ok() && response.request().method() === "GET" && asksUrl.test(response.url())
      );
    } finally {
      await reads.release();
      await askReads.release();
    }

    const read = (await (await settledRead).json()) as Ask[] | { threads?: Ask[] };
    const rows = Array.isArray(read) ? read : (read.threads ?? []);
    const settled = rows.find((ask) => ask.id === seeded.askId);
    expect(settled?.rewrite?.block_receipt?.run_at).toBe(second);

    await expect(
      slot,
      "the held room is covered by the later accepted run's receipt"
    ).toContainText(later);
    await expect(opened.question).toBeHidden();
    await expect(opened.question).toContainText(MARKER);
    room.release();
    await expect(opened.question).toContainText(later);
    await expect(opened.question).toBeVisible();
    await expect(slot).toHaveCount(0);
  } finally {
    await resetFakeModel();
    await alice.close();
  }
});

// SLOW(>=2s): Rewrite, edit a link through the live editor, then reopen the document.
test("a margin question follows a same-label link edit after Rewrite and reopen", async ({
  browser,
}) => {
  await seedProject();
  const label = "audit report";
  const originalUrl = "https://example.com/audit/original";
  const editedUrl = "https://example.com/audit/edited";
  const seeded = await seedBlock(`${questionOf(PARAGRAPHS)}\nRead the [${label}](${originalUrl}).`);
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId, rewritten))]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "document page", seeded);
    const margin = page.locator(`[data-margin-item="${seeded.askId}"] [data-ask-question]`);
    const editorLink = opened.question.getByRole("link", { exact: true, name: label });
    const marginLink = margin.getByRole("link", { exact: true, name: label });
    await placeBeforePress(page, opened, "document page");
    await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await expect(editorLink).toBeVisible();
    await expect(opened.question).toContainText(MARKER);
    await expect(editorLink).toHaveAttribute("href", originalUrl);
    await expect(marginLink).toHaveAttribute("href", originalUrl);
    const before = await askNow(seeded.askId);
    expect(before.rewrite?.block_receipt?.saved).toContain(MARKER);
    expect(before.rewrite?.block_receipt?.saved).toContain(originalUrl);

    await selectEditorQuote(page, label);
    await page.keyboard.press("ControlOrMeta+k");
    const linkBox = page.getByRole("dialog", { name: "Link address", exact: true });
    const address = linkBox.getByLabel("Address", { exact: true });
    await expect(address).toHaveValue(originalUrl);
    await address.fill(editedUrl);
    await linkBox.getByRole("button", { name: "Apply", exact: true }).click();
    await expect(editorLink).toHaveAttribute("href", editedUrl);
    await expect
      .poll(async () => (await getArtifactText(seeded.artifactId)).markdown)
      .toContain(`[${label}](${editedUrl})`);
    const after = await askNow(seeded.askId);
    expect(after.rewrite?.at).toBe(before.rewrite?.at);
    expect(after.question).toBe(before.question);
    await expect(marginLink).toHaveAttribute("href", editedUrl);

    const reopened = await openSurface(page, "margin", seeded);
    await expect(reopened.question.getByRole("link", { exact: true, name: label })).toHaveAttribute(
      "href",
      editedUrl
    );
  } finally {
    await resetFakeModel();
    await alice.close();
  }
});

for (const refused of [false, true]) {
  // SLOW(>=2s): two model responses, with the second held while the reader types.
  test(`retry holds the grown question and the old stream cannot draw the new run${refused ? " after a refusal" : ""}`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedBlock(
      questionOf(PARAGRAPHS).replace(
        `The run that found it: ${RUN_LINK}`,
        `Read the [audit report](${RUN_LINK}).`
      )
    );
    const taller = `\n\n${PARAGRAPHS[1]}\n\n${PARAGRAPHS[2]}`;
    const lengthen = (body: string) =>
      rewritten(body).replace(REWRITTEN_PARAGRAPHS[1], REWRITTEN_PARAGRAPHS[1] + taller);
    const phrase = "The second audit now checks each row in the ledger.";
    const afterRefusal = refused
      ? await keptRewrite(seeded.askId, (body) => rewritten(body).replace(MARKER, phrase))
      : undefined;
    const firstReply = refused
      ? await relabelled(seeded.askId, lengthen)
      : await keptRewrite(seeded.askId, lengthen);
    await setModelRules([rewriteRule(firstReply, { chunkMs: 50 })]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    try {
      const page = await alice.newPage();
      if (!refused) await allowNullDraft(page, seeded.askId);
      const editor = await holdEditorMessages(page, seeded.artifactId);
      const opened = await openPlace(page, "document page", seeded);
      const answerDraft = opened.card.locator("[data-ask-answer]");
      await answerDraft.fill("Check the ledger export before deciding.");
      await placeBeforePress(page, opened, "document page");
      await startSampler(page, opened, seeded.askId);
      editor.hold();
      const first = await pressRewrite(page, seeded.askId);
      await expect(badgeOf(opened.frame)).toHaveText(refused ? "Rewrite failed" : "Rewritten", {
        timeout: 30_000,
      });
      const slot = opened.frame.locator("[data-dispatch-ask-question] [data-ask-question]");
      if (!refused) {
        await expect.poll(editor.queued).toBeGreaterThan(0);
        await expect(slot).toContainText(MARKER);
        await expect(opened.question).toBeHidden();
        await expect(opened.question).not.toContainText(MARKER);
        await expect
          .poll(() => slot.evaluate((box) => box.scrollHeight - box.clientHeight))
          .toBeLessThanOrEqual(STILL_PX);
      }
      const secondReply =
        afterRefusal ??
        (await keptRewrite(seeded.askId, (body) =>
          body.replace(taller, "").replace(MARKER, phrase)
        ));
      const pauseAfter = secondReply.indexOf(phrase) + phrase.length;
      expect(pauseAfter).toBeGreaterThan(phrase.length);
      const rule = rewriteRule(secondReply, { delayMs: 1_000 });
      await setModelRules([{ ...rule, reply: { ...rule.reply, pauseAfter } }]);
      const before = await samplesOf(page);
      const tall = before.at(-1)?.height ?? 0;
      expect(
        tall - (before[0]?.height ?? 0),
        "the first run grew the real question"
      ).toBeGreaterThan(STEP_PX);
      const second = await pressRewrite(page, seeded.askId);
      expect(second).not.toBe(first);
      await expect(slot).toContainText(phrase);
      await expect(badgeOf(opened.frame)).toHaveText("Rewriting…");
      const keptAnswer = "Check the ledger export before deciding. Confirm the mirror count too.";
      await answerDraft.press("Control+End");
      await answerDraft.pressSequentially(" Confirm the mirror count too.");
      await expect(answerDraft).toHaveValue(keptAnswer);
      await answerDraft.evaluate((field: HTMLTextAreaElement) => field.setSelectionRange(12, 18));
      const stale = await page.evaluate(
        async ({ askId, at }) => {
          const response = await fetch(
            `/api/v2/asks/${askId}/rewrites/stream?at=${encodeURIComponent(at)}`
          );
          const reader = response.body?.getReader();
          if (!reader) throw new Error("the Rewrite stream has no body");
          const decoder = new TextDecoder();
          let frame = "";
          try {
            while (!frame.includes("\n\n")) {
              const part = await reader.read();
              if (part.done) break;
              frame += decoder.decode(part.value, { stream: true });
            }
          } finally {
            await reader.cancel();
          }
          return { frame, status: response.status };
        },
        { askId: seeded.askId, at: first }
      );
      expect(stale).toEqual({ status: 200, frame: "event: end\ndata: {}\n\n" });
      editor.release();
      await expect(slot).toContainText(phrase);
      await expect(slot).not.toContainText(MARKER);
      await expect(answerDraft).toHaveValue(keptAnswer);
      const samples = await samplesOf(page);
      const retryAt = samples.findIndex(
        (sample, index) => index >= before.length && sample.badge === "Rewriting…"
      );
      expect(retryAt, "the sampler saw the second press before its held draft").toBeGreaterThan(0);
      const duringRetry = samples.slice(retryAt);
      if (refused) {
        expect(duringRetry[0]?.asked).toContain(PARAGRAPHS[0]);
        expect(duringRetry.some((sample) => sample.asked.includes(MARKER))).toBe(false);
        expect((duringRetry[0]?.height ?? 0) - (before[0]?.height ?? 0)).toBeGreaterThan(STEP_PX);
      }
      expect(duringRetry.length).toBeGreaterThan(1);
      const heldHeight = refused ? (duringRetry[0]?.height ?? Infinity) : tall;
      for (const sample of duringRetry)
        expect(sample.height ?? 0).toBeGreaterThanOrEqual(heldHeight - STILL_PX);
      if (!refused) {
        const height = await slot.evaluate((element) => element.getBoundingClientRect().height);
        await page.evaluate(() => document.dispatchEvent(new Event("test-reset-rewrite-draft")));
        await expect(slot).toHaveText("");
        expect(
          await slot.evaluate((element) => element.getBoundingClientRect().height)
        ).toBeGreaterThanOrEqual(height - STILL_PX);
        await expect(answerDraft).toHaveValue(keptAnswer);
      }
      expect(await releaseModelCalls()).toBe(1);
      await expect(opened.question).toContainText(phrase);
      await expect(opened.question).toBeVisible();
      await expect(answerDraft).toHaveValue(keptAnswer);
      await expect(answerDraft).toBeFocused();
      expect(
        await answerDraft.evaluate((field: HTMLTextAreaElement) => [
          field.selectionStart,
          field.selectionEnd,
        ])
      ).toEqual([12, 18]);
      expect((await getArtifactText(seeded.artifactId)).markdown).toContain(phrase);
      await badgeOf(opened.frame).click();
      await expect(badgeOf(opened.frame)).toHaveText("Original");
      await expect(slot).toContainText(refused ? PARAGRAPHS[0] : MARKER);
      await expect(slot).not.toContainText(phrase);
      await expect(slot.getByRole("link", { name: "audit report" })).toHaveAttribute(
        "href",
        RUN_LINK
      );
    } finally {
      await resetFakeModel();
      await alice.close();
    }
  });
}

const PANE_SCROLLER = '[data-testid="inbox-pane-scroller"]';
const BLOCK_QUESTION = ":scope > [data-dispatch-ask-question] > [data-ask-question]";

function mountedBlock(place: "document page" | "reading pane"): string {
  return `${place === "reading pane" ? `${PANE_SCROLLER} ` : ""}[data-dispatch-ask-block="${BLOCK}"]`;
}

interface MountedRewriteFrame {
  readonly t: number;
  readonly stage: string;
  readonly rewritten: boolean;
  readonly address: string;
  readonly mounted: boolean;
  readonly source: "portal" | "editor" | null;
  readonly busy: boolean;
  readonly paintedWords: boolean;
  readonly portalAttached: boolean;
  readonly normalMotion: boolean;
  readonly anchorTop: number | null;
  readonly questionTop: number | null;
  readonly questionHeight: number | null;
  readonly optionsTop: number | null;
  readonly answerTop: number | null;
  readonly scrollTop: number | null;
  readonly scrollMax: number | null;
}

declare global {
  interface Window {
    __mountedRewrite?: { stage: string; frames: MountedRewriteFrame[]; savedAt?: number };
  }
}

function observeMountedRewrite(
  page: Page,
  place: "document page" | "reading pane",
  words: string
): Promise<void> {
  return page.evaluate(
    ({ blockSelector, paneSelector, questionSelector, words }) => {
      const block = document.querySelector<HTMLElement>(blockSelector);
      const documentRoot = block?.closest(".dispatch-doc");
      const scroller = paneSelector
        ? document.querySelector<HTMLElement>(paneSelector)
        : document.scrollingElement;
      if (documentRoot == null || scroller === null || !scroller.contains(documentRoot)) {
        throw new Error("The decision document is outside the intended scroller.");
      }
      const address = () => location.pathname + location.search;
      const originalAddress = address();
      const frames: MountedRewriteFrame[] = [];
      const observation = { stage: "before Rewrite", frames };
      window.__mountedRewrite = observation;
      const topOf = (node: Element | null | undefined) => node?.getBoundingClientRect().top ?? null;
      const sample = (t: number) => {
        const mounted =
          address() === originalAddress &&
          documentRoot.isConnected &&
          scroller.contains(documentRoot);
        const frame = mounted ? documentRoot.querySelector(blockSelector) : null;
        const portal = frame?.querySelector<HTMLElement>(questionSelector) ?? null;
        const editor =
          frame?.querySelector<HTMLElement>(":scope > [data-proof-block-content]") ?? null;
        const shown = [portal, editor].find((node) =>
          node?.checkVisibility({ opacityProperty: true, visibilityProperty: true })
        );
        const box = shown?.getBoundingClientRect();
        const port = paneSelector ? scroller.getBoundingClientRect() : null;
        let paintedWords = false;
        if (shown && box && shown.textContent?.includes(words)) {
          const walker = document.createTreeWalker(shown, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            const start = node.textContent?.indexOf(words) ?? -1;
            if (start < 0) continue;
            const range = document.createRange();
            range.setStart(node, start);
            range.setEnd(node, start + words.length);
            paintedWords = Array.from(range.getClientRects()).some(
              (rect) =>
                rect.height > 0 &&
                rect.bottom > Math.max(0, box.top, port?.top ?? 0) &&
                rect.top < Math.min(innerHeight, box.bottom, port?.bottom ?? innerHeight)
            );
            if (paintedWords) break;
          }
        }
        frames.push({
          t,
          stage: observation.stage,
          rewritten: frame?.textContent?.includes("Rewritten") ?? false,
          address: address(),
          mounted,
          source: shown ? (shown === portal ? "portal" : "editor") : null,
          portalAttached: portal !== null,
          busy: portal?.getAttribute("aria-busy") === "true",
          paintedWords,
          normalMotion: !matchMedia("(prefers-reduced-motion: reduce)").matches,
          anchorTop: topOf(frame),
          questionTop: box?.top ?? null,
          questionHeight: box?.height ?? null,
          optionsTop: topOf(frame?.querySelector("fieldset:has([data-ask-option])")),
          answerTop: topOf(frame?.querySelector("[data-ask-answer]")),
          scrollTop: scroller.isConnected ? scroller.scrollTop : null,
          scrollMax: scroller.isConnected ? scroller.scrollHeight - scroller.clientHeight : null,
        });
        requestAnimationFrame(sample);
      };
      const first = Promise.withResolvers<void>();
      requestAnimationFrame((t) => {
        sample(t);
        first.resolve();
      });
      return first.promise;
    },
    {
      blockSelector: mountedBlock(place),
      paneSelector: place === "reading pane" ? PANE_SCROLLER : null,
      questionSelector: BLOCK_QUESTION,
      words,
    }
  );
}

function markMountedRewrite(page: Page, stage: string): Promise<void> {
  return page.evaluate((stage) => {
    if (window.__mountedRewrite === undefined) throw new Error("The frame sampler was lost.");
    window.__mountedRewrite.stage = stage;
  }, stage);
}

function mountedRewriteFrames(page: Page): Promise<MountedRewriteFrame[]> {
  return page.evaluate(() => window.__mountedRewrite?.frames ?? []);
}

async function attachMountedRewrite(
  page: Page,
  name: string,
  marker: string,
  frames?: MountedRewriteFrame[]
): Promise<void> {
  await test.info().attach(name, {
    body: JSON.stringify({
      address: page.url(),
      marker,
      frames: frames ?? (await mountedRewriteFrames(page)),
    }),
    contentType: "application/json",
  });
}

function expectMountedPlacement(
  before: MountedRewriteFrame,
  after: MountedRewriteFrame,
  keys: readonly (
    | "anchorTop"
    | "questionTop"
    | "questionHeight"
    | "optionsTop"
    | "answerTop"
    | "scrollTop"
  )[],
  label: string
): void {
  for (const key of keys) {
    const from = before[key];
    const to = after[key];
    if (from === null || to === null) throw new Error(`${label} did not measure ${key}.`);
    expect(Math.abs(to - from), `${label} moved ${key} by ${to - from} px`).toBeLessThanOrEqual(
      STILL_PX
    );
  }
}

async function wheelMountedDecision(
  page: Page,
  place: "document page" | "reading pane",
  delta: number
): Promise<void> {
  if (place === "reading pane") {
    const port = await page.locator(PANE_SCROLLER).boundingBox();
    if (port === null) throw new Error("The reading pane has no scrollport.");
    await page.mouse.move(port.x + port.width - 24, port.y + port.height / 2);
  } else {
    await page.mouse.move(16, 600);
  }
  await page.mouse.wheel(0, delta);
}

const OTHER_DECISION = "audit-count";
const INTERRUPTION_LEAD = `${Array.from({ length: 16 }, () => PARAGRAPHS[1]).join("\n\n")}\n\n`;
const HELD_DRAFT_END = "The ledger mirror still needs a final comparison.";

for (const { action, place, fits } of [
  { action: "Answer", place: "document page", fits: false },
  { action: "Close", place: "reading pane", fits: false },
  { action: "Close", place: "reading pane", fits: true },
] as const) {
  // SLOW(>=2s): scroll to the bottom of a grown draft held by the real model and interrupt it.
  test(`${action} gives a running decision Rewrite back to the editor${fits ? " in a fitting reading pane" : ""}`, async ({
    browser,
  }) => {
    await seedProject();
    const otherOptions = fits
      ? "- Yesterday: The count of yesterday.\n- Today: The count of today."
      : OPTIONS.map((option) => `- ${option.label}: ${option.description}`).join("\n");
    const otherDecision = `:::ask{#${OTHER_DECISION} urgency="high" multiple="false"}\nWhich mirror count should the ledger team compare?\n\n${otherOptions}\n:::\n\n`;
    const seeded = await seedBlock(
      questionOf(PARAGRAPHS),
      otherDecision + (fits ? "" : INTERRUPTION_LEAD)
    );
    const paneItem =
      place === "reading pane"
        ? { ...seeded, askId: (await indexedBlockAsk(seeded.issueKey, OTHER_DECISION)).id }
        : seeded;
    const added = fits
      ? Array.from({ length: 9 }, () => PARAGRAPHS[1]).join("\n\n")
      : `${PARAGRAPHS[1]}\n\n${PARAGRAPHS[2]}`;
    const reply = await longerDescription(
      seeded.askId,
      (question) =>
        `${rewritten(question)}\n\n${added}\n\n${HELD_DRAFT_END}\n\nKeep this comparison with the audit.`
    );
    const pauseAfter = reply.indexOf(HELD_DRAFT_END) + HELD_DRAFT_END.length;
    expect(pauseAfter).toBeGreaterThan(HELD_DRAFT_END.length);
    const rule = rewriteRule(reply);
    await setModelRules([{ ...rule, reply: { ...rule.reply, pauseAfter } }]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    const page = await alice.newPage();
    let beforeReload: MountedRewriteFrame[] | undefined;
    try {
      const readPath = `/api/v1/me/documents/${seeded.artifactId}/read`;
      const readNotice = page
        .getByRole("status")
        .filter({ hasText: /^Changed since you last read/ });
      const openingVersion =
        place === "document page" ? await latestVersion(seeded.artifactId) : undefined;
      const openingRead =
        openingVersion === undefined
          ? undefined
          : page.waitForResponse(
              (response) =>
                response.request().method() === "PUT" &&
                new URL(response.url()).pathname === readPath &&
                response.request().postDataJSON().version === openingVersion
            );
      const [opened, markedOpening] = await Promise.all([
        openPlace(page, place, seeded, paneItem),
        openingRead,
      ]);
      if (markedOpening) {
        expect(markedOpening.ok(), "the opening read mark completed").toBe(true);
        expect(await markedOpening.json()).toMatchObject({ version: openingVersion });
      }
      await page.setViewportSize({ ...BLOCK_VIEWPORT, height: fits ? 1_800 : 1_400 });
      const frame = page.locator(mountedBlock(place));
      const content = frame.locator(":scope > [data-proof-block-content]");
      const portal = frame.locator(BLOCK_QUESTION);
      const option = opened.card.locator("[data-ask-option]").first();
      const submit = opened.card.locator("[data-ask-action]");
      const openDecisions = page.getByRole("navigation", { name: "Open decisions" });
      if (place === "document page") await expect(openDecisions).toContainText("2 open decisions");
      await expect(content).toHaveCount(1);
      await expect(content).toBeVisible();
      await option.evaluate((element: HTMLElement) => element.focus({ preventScroll: true }));
      await expect(option).toBeFocused();
      await observeMountedRewrite(page, place, HELD_DRAFT_END);
      const original = (await mountedRewriteFrames(page))[0];
      if (original?.questionHeight == null || original.scrollMax == null) {
        throw new Error("The sampler missed the original question or its scroll range.");
      }
      await markMountedRewrite(page, "stream the held draft");
      await pressRewrite(page, seeded.askId);
      await expect(portal).toContainText(MARKER);
      await expect(portal).toContainText(HELD_DRAFT_END);
      await expect(content).toBeHidden();
      const words = "Keep the ledger mirror count with the decision.";
      if (!fits) {
        const answerDraft = opened.card.locator("[data-ask-answer]");
        await answerDraft.fill(words);
        if (action === "Answer") await option.check();
        await answerDraft.evaluate((field: HTMLTextAreaElement) => {
          field.focus({ preventScroll: true });
          field.setSelectionRange(9, 15);
        });
        await expect(answerDraft).toBeFocused();
        expect(
          await answerDraft.evaluate((field: HTMLTextAreaElement) => [
            field.selectionStart,
            field.selectionEnd,
          ])
        ).toEqual([9, 15]);
      }
      await expect
        .poll(() => portal.evaluate((box) => box.scrollHeight - box.clientHeight), {
          timeout: DRAWING_MS,
        })
        .toBeLessThanOrEqual(STILL_PX);
      await markMountedRewrite(page, "scroll through the held draft");
      await wheelMountedDecision(page, place, 10_000);
      await page.waitForFunction(
        ({ range, height, growth, still }) => {
          const frames = window.__mountedRewrite?.frames.slice(-3) ?? [];
          return (
            frames.length === 3 &&
            frames.every(
              (frame) =>
                frame.stage === "scroll through the held draft" &&
                frame.mounted &&
                frame.source === "portal" &&
                frame.busy &&
                frame.paintedWords &&
                (frame.questionHeight ?? 0) > height + growth &&
                (frame.scrollTop ?? 0) > range + growth &&
                Math.abs((frame.scrollMax ?? Infinity) - (frame.scrollTop ?? 0)) <= still
            )
          );
        },
        {
          range: original.scrollMax,
          height: original.questionHeight,
          growth: STEP_PX,
          still: STILL_PX,
        }
      );
      if (action === "Answer") await expect(submit).toBeInViewport({ ratio: 1 });
      await markMountedRewrite(page, action);
      if (action === "Answer") {
        await submit.click();
      } else {
        await resolveAsk(
          seeded.askId,
          { kind: "resolved", reason: "Decided elsewhere." },
          asTester
        );
      }
      await page.waitForFunction(() => {
        const frames = window.__mountedRewrite?.frames.slice(-3) ?? [];
        return (
          frames.length === 3 &&
          frames.every(
            (frame) => !frame.mounted || (!frame.portalAttached && frame.source === "editor")
          )
        );
      });
      const frames = await mountedRewriteFrames(page);
      const start = frames.findIndex((frame) => frame.stage === action);
      const handBack = frames.findIndex(
        (frame, index) => index >= start && (!frame.mounted || !frame.portalAttached)
      );
      expect(start, "the sampler saw the interruption").toBeGreaterThan(0);
      expect(handBack, "the sampler saw the removal of the portal drawing").toBeGreaterThanOrEqual(
        start
      );
      const before = frames[start - 1];
      if (before?.scrollTop == null || before.scrollMax == null) {
        throw new Error("The sampler missed the pre-interruption scroll offset or range.");
      }
      expect(before).toMatchObject({
        busy: true,
        mounted: true,
        paintedWords: true,
        source: "portal",
      });
      expect(
        Math.abs(before.scrollMax - before.scrollTop),
        "the draft is still at the scrollport's end when the interruption starts"
      ).toBeLessThanOrEqual(STILL_PX);
      const transition = frames.slice(start - 1, handBack + 3);
      expect(transition.length).toBeGreaterThanOrEqual(handBack - start + 4);
      expect(
        transition.every((frame) => frame.mounted),
        `${action} leaves the same ${place} document and scroller mounted`
      ).toBe(true);
      expect(frames[handBack], "editor wording is laid out on the removal frame").toMatchObject({
        portalAttached: false,
        source: "editor",
      });
      for (const frame of transition.slice(1)) {
        expectMountedPlacement(before, frame, ["anchorTop", "questionTop", "scrollTop"], action);
      }
      await expect(portal).toHaveCount(0);
      await expect(content).toHaveCount(1);
      await expect(content).toBeVisible();
      await expect
        .poll(async () => (await askNow(seeded.askId)).state)
        .toBe(action === "Answer" ? "answered" : "resolved");
      if (action === "Answer") {
        expect((await askNow(seeded.askId)).answer?.text).toBe(words);
        await expect(openDecisions).toContainText("1 open decision");
      } else if (!fits) {
        await expect(page.getByText(words, { exact: true }).first()).toBeVisible();
      }
      expect(await releaseModelCalls()).toBe(1);
      await expect
        .poll(async () => (await askNow(seeded.askId)).rewrite?.state)
        .not.toBe("rewriting");
      await expect(content).toBeVisible();
      for (const text of PARAGRAPHS) await expect(content).toContainText(text);
      expect((await getArtifactText(seeded.artifactId)).markdown).not.toContain(MARKER);

      const scrollHost = place === "reading pane" ? PANE_SCROLLER : "body";
      const spacer = page.locator(
        `${scrollHost} > div[aria-hidden="true"][style*="overflow-anchor: none"]`
      );
      await expect(spacer, "the held offset needs a temporary scroll spacer").toHaveCount(1);
      expect(await spacer.evaluate((node) => node.getBoundingClientRect().height)).toBeGreaterThan(
        0
      );

      await markMountedRewrite(page, "measure the natural range after scrolling back");
      await wheelMountedDecision(page, place, -10_000);
      await expect
        .poll(() => page.evaluate(() => window.__mountedRewrite?.frames.at(-1)?.scrollTop))
        .toBe(0);
      await expect(spacer, `${action} releases the temporary scroll range`).toHaveCount(0);
      const record = frame.locator(`[data-ask-record="${seeded.askId}"]`);
      const recordText = action === "Answer" ? words : "Decided elsewhere.";
      await expect(record).toBeVisible();
      await expect(record).toContainText(recordText);
      const natural = await settledValue(`${place} range after teardown`, async () => {
        const current = await page.evaluate(() => window.__mountedRewrite?.frames.at(-1));
        if (current?.mounted !== true || current.scrollMax === null) {
          throw new Error("The sampler lost the document before measuring the natural range.");
        }
        return current.scrollMax;
      });
      expect(
        before.scrollTop - natural,
        "the held offset exceeds the post-teardown range"
      ).toBeGreaterThan(STEP_PX);
      const rangeOfPage = () =>
        frame.evaluate(
          (block, paneSelector) => {
            const port = paneSelector
              ? block.closest(paneSelector)
              : block.ownerDocument.scrollingElement;
            if (port === null) throw new Error("The settled document has no scrollport.");
            return port.scrollHeight - port.clientHeight;
          },
          place === "reading pane" ? PANE_SCROLLER : null
        );
      expect(await rangeOfPage(), "the original scroller keeps the settled range").toBe(natural);
      beforeReload = await mountedRewriteFrames(page);
      if (place === "document page") {
        await expect(readNotice).toHaveCount(0);
        const version = await latestVersion(seeded.artifactId);
        const waitOnReload = (matches: (response: Response) => boolean) => {
          const newRequests = new WeakSet<Request>();
          const remember = (request: Request) => newRequests.add(request);
          const begin = (frame: ReturnType<Page["mainFrame"]>) => {
            if (frame !== page.mainFrame()) return;
            page.off("framenavigated", begin);
            page.on("request", remember);
          };
          page.on("framenavigated", begin);
          return page
            .waitForResponse((response) => newRequests.has(response.request()) && matches(response))
            .finally(() => {
              page.off("framenavigated", begin);
              page.off("request", remember);
            });
        };
        // Let the page itself mark the settled version before measuring a reload.
        const [marked] = await Promise.all([
          waitOnReload(
            (response) =>
              response.request().method() === "PUT" &&
              new URL(response.url()).pathname === readPath &&
              response.request().postDataJSON().version === version
          ),
          page.reload(),
        ]);
        expect(marked.ok(), "the settled version was marked as read").toBe(true);
        expect(await marked.json()).toMatchObject({ version });
        const afterReload = (matches: (url: URL) => boolean) =>
          waitOnReload(
            (response) => response.request().method() === "GET" && matches(new URL(response.url()))
          );
        const [read, blocks, parts] = await Promise.all([
          afterReload((url) => url.pathname === readPath),
          afterReload((url) => url.pathname === `/api/v1/artifacts/${seeded.artifactId}/blocks`),
          afterReload(
            (url) =>
              url.pathname === "/api/v1/references" &&
              url.searchParams.get("kind") === "part_of" &&
              url.searchParams.get("to") === `dispatch://${seeded.issueKey}/spec`
          ),
          page.reload(),
        ]);
        expect(read.ok() && blocks.ok() && parts.ok()).toBe(true);
        expect(await read.json()).toMatchObject({ version });
        await Promise.all([blocks.body(), parts.body()]);
      } else {
        await page.reload();
      }
      await expect(content).toBeVisible();
      await expect(portal).toHaveCount(0);
      for (const text of PARAGRAPHS) await expect(content).toContainText(text);
      await expect(record).toBeVisible();
      await expect(record).toContainText(recordText);
      const settledRange = await settledValue(`${place} range after reload`, async () => {
        if (place === "document page") await expect(readNotice).toHaveCount(0);
        return rangeOfPage();
      });
      await test.info().attach(`${action} ${place} settled ranges`, {
        body: JSON.stringify({ beforeReload: natural, afterReload: settledRange }),
        contentType: "application/json",
      });
      if (fits) expect(settledRange, "the settled fixture fits the reading pane").toBe(0);
      expect(natural, "the settled range matches the same page after reload").toBe(settledRange);
    } finally {
      try {
        await attachMountedRewrite(
          page,
          `${action} ${place} interruption frames`,
          HELD_DRAFT_END,
          beforeReload
        );
      } finally {
        await resetFakeModel();
        await alice.close();
      }
    }
  });
}

// SLOW(>=2s): the real document has to settle after the model adds a line to the second option.
test("a decision hands the question back within one second when an option grows", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  const reply = await longerDescription(seeded.askId, rewritten);
  const pauseAfter = reply.indexOf(MARKER) + MARKER.length;
  expect(pauseAfter).toBeGreaterThan(MARKER.length);
  const rule = rewriteRule(reply);
  await setModelRules([{ ...rule, reply: { ...rule.reply, pauseAfter } }]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  const page = await alice.newPage();
  try {
    await page.emulateMedia({ reducedMotion: "no-preference" });
    const opened = await openPlace(page, "document page", seeded);
    await page.setViewportSize({ ...BLOCK_VIEWPORT, height: 1_200 });
    const options = opened.card.locator("fieldset:has([data-ask-option])");
    const oldHeight = await options.evaluate((box) => box.getBoundingClientRect().height);
    await opened.card
      .locator("[data-ask-option]")
      .first()
      .evaluate((element: HTMLElement) => element.focus({ preventScroll: true }));
    const portal = opened.frame.locator(BLOCK_QUESTION);
    const badge = badgeOf(opened.frame);
    await observeMountedRewrite(page, "document page", MARKER);
    await opened.frame.evaluate((frame) => {
      const observation = window.__mountedRewrite;
      if (observation === undefined) throw new Error("The frame sampler was not installed.");
      const watch = new MutationObserver(() => {
        if (frame.textContent?.includes("Rewritten")) {
          observation.savedAt = performance.now();
          watch.disconnect();
        }
      });
      watch.observe(frame, { childList: true, subtree: true, characterData: true });
    });
    await pressRewrite(page, seeded.askId);
    await expect(portal).toBeVisible();
    await expect(portal).toContainText(MARKER);
    await expect(badge).toHaveText("Rewriting…");
    await expect
      .poll(releaseModelCalls, { message: "the streamed Rewrite waits for its last words" })
      .toBe(1);
    await expect(badge).toHaveText("Rewritten", { timeout: 30_000 });
    await page.waitForFunction(() => {
      const observation = window.__mountedRewrite;
      const current = observation?.frames.at(-1);
      return (
        observation?.savedAt !== undefined &&
        current?.rewritten === true &&
        current.t >= observation.savedAt &&
        current.source === "editor" &&
        !current.portalAttached
      );
    });
    const saved = await page.evaluate(() => window.__mountedRewrite?.savedAt);
    const frames = await mountedRewriteFrames(page);
    const held = frames.find((frame) => frame.busy && frame.source === "portal");
    const editor = frames.find(
      (frame) =>
        saved !== undefined &&
        frame.t >= saved &&
        frame.rewritten &&
        frame.source === "editor" &&
        !frame.portalAttached
    );
    if (held === undefined || saved === undefined || editor === undefined || held.t >= saved)
      throw new Error("The sampler missed the active draft, saved badge or editor hand-back.");
    expect(await options.evaluate((box) => box.getBoundingClientRect().height)).toBeGreaterThan(
      oldHeight + STILL_PX
    );
    expect(
      editor.t - saved,
      "the editor takes over within one second of the saved badge"
    ).toBeLessThan(1_000);
  } finally {
    try {
      await attachMountedRewrite(page, "option growth hand-back frames", MARKER);
    } finally {
      await resetFakeModel();
      await alice.close();
    }
  }
});

// SLOW(>=2s): pause a draft and hold the document room through the first visible saved wording.
test("normal motion keeps decision placement on the first saved paint and editor hand-back", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  const savedWords = "use the final mirror count to decide";
  const reply = await keptRewrite(
    seeded.askId,
    (question) =>
      `${rewritten(question).replace(
        REWRITTEN_PARAGRAPHS[0],
        `${MARKER}, ${savedWords}. ${PARAGRAPHS[0]}`
      )}\n\n${PARAGRAPHS[1]}\n\n${PARAGRAPHS[2]}`
  );
  const pauseAfter = reply.indexOf(MARKER) + MARKER.length;
  expect(pauseAfter).toBeGreaterThan(MARKER.length);
  const rule = rewriteRule(reply);
  await setModelRules([{ ...rule, reply: { ...rule.reply, pauseAfter } }]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  const page = await alice.newPage();
  try {
    const room = await holdEditorMessages(page, seeded.artifactId);
    await holdDraftAt(page, seeded.askId, MARKER);
    await page.emulateMedia({ reducedMotion: "no-preference" });
    const opened = await openPlace(page, "document page", seeded);
    await page.setViewportSize({ ...BLOCK_VIEWPORT, height: 1_200 });
    const frame = page.locator(mountedBlock("document page"));
    const portal = frame.locator(BLOCK_QUESTION);
    const option = opened.card.locator("[data-ask-option]").first();
    await option.evaluate((element: HTMLElement) => element.focus({ preventScroll: true }));
    await expect(option).toBeFocused();
    await opened.question.evaluate((node) =>
      window.scrollTo({
        top: Math.max(0, window.scrollY + node.getBoundingClientRect().top - 115),
        behavior: "instant",
      })
    );
    await expect(opened.question).toBeInViewport({ ratio: 1 });
    await expect(opened.card.locator("[data-ask-answer]")).toBeInViewport({ ratio: 1 });
    await observeMountedRewrite(page, "document page", savedWords);
    room.hold();
    const at = await pressRewrite(page, seeded.askId);
    await expect(portal).toBeVisible();
    await expect(portal).toContainText(MARKER);
    await expect(portal).not.toContainText(savedWords);
    await page.waitForFunction(() => {
      const current = window.__mountedRewrite?.frames.at(-1);
      return current?.busy && current.source === "portal" && !current.paintedWords;
    });
    await markMountedRewrite(page, "finish the model while the room is held");
    expect(await releaseModelCalls()).toBe(1);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await expect.poll(room.queued).toBeGreaterThan(0);
    await page.waitForFunction(() =>
      window.__mountedRewrite?.frames.some((frame) => frame.paintedWords)
    );
    await expect(portal).toBeVisible();
    await expect(opened.question).toHaveCount(1);
    await expect(opened.question).toBeHidden();
    await expect(opened.question).not.toContainText(savedWords);
    const saved = await askNow(seeded.askId);
    expect(saved.rewrite?.block_receipt?.run_at).toBe(at);
    expect(saved.rewrite?.block_receipt?.saved).toContain(savedWords);

    await markMountedRewrite(page, "deliver the held room update");
    room.release();
    await expect(opened.question).toBeVisible();
    await expect(opened.question).toContainText(savedWords);
    await expect(portal).toHaveCount(0);
    await expect(option).toBeFocused();
    await page.waitForFunction(() => {
      const frames = window.__mountedRewrite?.frames.slice(-3) ?? [];
      return (
        frames.length === 3 &&
        frames.every((frame) => frame.source === "editor" && frame.paintedWords)
      );
    });
    const frames = await mountedRewriteFrames(page);
    const modelReleased = frames.findIndex(
      (frame) => frame.stage === "finish the model while the room is held"
    );
    const firstSaved = frames.findIndex((frame) => frame.paintedWords);
    expect(modelReleased).toBeGreaterThan(0);
    expect(firstSaved, "a frame painted the distinct saved wording").toBeGreaterThanOrEqual(
      modelReleased
    );
    const handBack = frames.findIndex(
      (frame, index) => index > firstSaved && frame.source === "editor"
    );
    expect(handBack, "the live editor takes over in a later frame").toBeGreaterThan(firstSaved);
    const beforeSaved = frames[firstSaved - 1];
    const firstPaint = frames[firstSaved];
    const beforeHandBack = frames[handBack - 1];
    const editorPaint = frames[handBack];
    if (!beforeSaved || !firstPaint || !beforeHandBack || !editorPaint) {
      throw new Error("The sampler missed a frame on either side of the two transitions.");
    }
    expect(firstPaint).toMatchObject({
      paintedWords: true,
      portalAttached: true,
      source: "portal",
      stage: "finish the model while the room is held",
    });
    expect(beforeSaved).toMatchObject({ paintedWords: false, source: "portal" });
    expect(beforeHandBack).toMatchObject({ paintedWords: true, source: "portal" });
    expect(editorPaint).toMatchObject({
      paintedWords: true,
      portalAttached: false,
      source: "editor",
      stage: "deliver the held room update",
    });
    const settled = frames.slice(modelReleased - 1, handBack + 3);
    expect(settled.length).toBeGreaterThanOrEqual(handBack - modelReleased + 4);
    expect(settled.every((frame) => frame.normalMotion && frame.mounted)).toBe(true);
    expect(
      frames.slice(firstSaved, handBack + 3).every((frame) => frame.paintedWords),
      "the saved words stay visible through hand-back"
    ).toBe(true);
    expect(
      (editorPaint.questionHeight ?? 0) - (beforeSaved.questionHeight ?? Infinity),
      "the saved question needs more height than the held draft"
    ).toBeGreaterThan(STEP_PX);
    const positions = [
      "anchorTop",
      "questionTop",
      "questionHeight",
      "optionsTop",
      "answerTop",
      "scrollTop",
    ] as const;
    expectMountedPlacement(beforeSaved, firstPaint, positions, "first visible saved wording");
    expectMountedPlacement(beforeHandBack, editorPaint, positions, "editor hand-back");
  } finally {
    try {
      await attachMountedRewrite(
        page,
        "normal-motion saved wording and editor hand-back frames",
        savedWords
      );
    } finally {
      await resetFakeModel();
      await alice.close();
    }
  }
});

// SLOW(>=2s): the model holds a tall draft while the browser changes its motion preference.
test("changing the motion preference stops the decision question's active ease", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  const body = await keptRewrite(seeded.askId, (question) =>
    rewritten(question).replace(
      REWRITTEN_PARAGRAPHS[1],
      `${REWRITTEN_PARAGRAPHS[1]}\n\n${PARAGRAPHS[1]}`
    )
  );
  const pauseAfter = body.lastIndexOf(PARAGRAPHS[1]) + PARAGRAPHS[1].length;
  expect(pauseAfter).toBeGreaterThan(PARAGRAPHS[1].length);
  const rule = rewriteRule(body);
  await setModelRules([{ ...rule, reply: { ...rule.reply, pauseAfter } }]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await startSampler(page, opened, seeded.askId);
    await pressRewrite(page, seeded.askId);
    await page.waitForFunction(() => {
      const samples = window.__placeSamples ?? [];
      const before = samples.at(-2);
      const current = samples.at(-1);
      return (
        before?.height != null &&
        current?.height != null &&
        current.content != null &&
        current.original &&
        current.badge === "Rewriting…" &&
        current.height - before.height > 0.5 &&
        current.content - current.height > 16
      );
    });
    await page.emulateMedia({ reducedMotion: "reduce" });
    await page.waitForFunction(() => {
      const current = window.__placeSamples?.at(-1);
      return (
        current?.reduced &&
        current.height !== null &&
        current.content !== null &&
        Math.abs(current.height - current.content) <= 1
      );
    });
    await page.waitForFunction(() => {
      const samples = window.__placeSamples ?? [];
      const firstReduced = samples.findIndex((sample) => sample.reduced);
      return firstReduced > 0 && samples.length > 30 && samples.length - firstReduced >= 16;
    });
    const samples = await samplesOf(page);
    const changed = samples.findIndex((sample) => sample.reduced);
    expect(changed).toBeGreaterThan(0);
    expect(
      Math.abs((samples[changed]?.height ?? Infinity) - (samples[changed]?.content ?? 0)),
      "the first reduced-motion frame is already at the current target"
    ).toBeLessThanOrEqual(STILL_PX);
    const movedAfter = heightChanges(samples.slice(changed - 1), samples.length - changed);
    expect(movedAfter.flatMap(({ steps }) => steps).length).toBeLessThanOrEqual(1);
    expect(
      Math.abs(largestMove(samples, changed, samples.length - 1, ["question", "holder"]).px)
    ).toBeLessThanOrEqual(STILL_PX);
    expect(await releaseModelCalls()).toBe(1);
    await expect(opened.question).toBeVisible();
  } finally {
    await resetFakeModel();
    await alice.close();
  }
});
