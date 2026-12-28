/** @stack real */

import type { AskOption } from "../web/src/api/types";
import { createIssue, getArtifactText } from "./api";
import {
  askNow,
  asTester,
  BLOCK,
  badgeOf,
  DEFINING_PARAGRAPH,
  FIRST_LINE,
  keptRewrite,
  OPTIONS,
  openSurface,
  PROJECT,
  REF_LINE,
  RUN_LINK,
  rewriteRule,
  rewriteText,
  type Seeded,
  seedProject,
  seedSurface,
} from "./ask-card";
import { indexedBlockAsk } from "./editor";
import { releaseModelCalls, resetFakeModel, setModelRules } from "./fake-model-helpers";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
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

async function seedBlock(): Promise<Seeded> {
  const options = OPTIONS.map((option) => `- ${option.label}: ${option.description}`).join("\n");
  const spec = `# Flip audit\n\n${DEFINING_PARAGRAPH}\n\n:::ask{#${BLOCK} urgency="high" multiple="false"}\n${questionOf(PARAGRAPHS)}\n\n${options}\n:::\n`;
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

async function longerDescription(askId: string): Promise<string> {
  const ask = await askNow(askId);
  const [first, second] = ask.options ?? [];
  if (first === undefined || second === undefined)
    throw new Error("the ask has fewer than two options");
  const options: AskOption[] = [
    first,
    { ...second, description: `${second.description ?? ""}${LONGER}`.trim() },
  ];
  return rewriteText(rewritten(await recordedBody(askId)), options, ask.multiple);
}

async function relabelled(askId: string, change = rewritten): Promise<string> {
  const ask = await askNow(askId);
  const [first, second] = ask.options ?? [];
  if (first === undefined || second === undefined)
    throw new Error("the ask has fewer than two options");
  const options: AskOption[] = [first, { ...second, label: `${second.label} now` }];
  return rewriteText(change(await recordedBody(askId)), options, ask.multiple);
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

async function openPlace(page: Page, place: Place, seeded: Seeded): Promise<Opened> {
  const cardOf = `[data-ask-card="${seeded.askId}"]`;
  if (place === "ask in no document") {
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
  await openSurface(page, place === "reading pane" ? "reading pane" : "decision block", seeded);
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
  const height = place === "ask in no document" ? VIEWPORT.height : BLOCK_VIEWPORT.height;
  expect(placed.options.bottom, "the options are in view").toBeLessThanOrEqual(height);
  if (place !== "ask in no document") {
    expect(placed.question, "the question's top is above the window").toBeLessThan(0);
  }
  await expect(option).toBeFocused();
}

interface Sample {
  readonly t: number;
  readonly options: number | null;
  readonly answer: number | null;
  readonly scrollY: number;
  readonly pane: number | null;
  readonly question: number | null;
  readonly height: number | null;
  readonly content: number | null;
  readonly holder: number | null;
  readonly asked: string;
  readonly visible: string;
  readonly original: boolean;
  readonly badge: string | null;
  readonly live: string | null;
  readonly busy: string | null;
  readonly focusKept: boolean;
  readonly margin: boolean;
  readonly wording: string | null;
}

declare global {
  interface Window {
    __placeSamples?: Sample[];
    __reducedAt?: { readonly nextFrame: number; readonly sample: Sample };
  }
}

function startSampler(
  page: Page,
  opened: Opened,
  askId: string,
  watchPreference = false
): Promise<void> {
  return page.evaluate(
    ({ askId, cardSelector, frameSelector, marker, watchPreference }) => {
      const samples: Sample[] = [];
      window.__placeSamples = samples;
      const focused = document.activeElement;
      const tenths = (value: number) => Math.round(value * 10) / 10;
      const topOf = (element: Element | null | undefined) =>
        element == null ? null : tenths(element.getBoundingClientRect().top);
      const read = (t: number): Sample => {
        const frame = document.querySelector(frameSelector);
        const card = document.querySelector(cardSelector);
        const options = [...(card?.querySelectorAll("fieldset") ?? [])].find(
          (set) => set.querySelector("[data-ask-option]") !== null
        );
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
        const holderBox = (frame ?? card)?.getBoundingClientRect();
        const copies = [...document.querySelectorAll(`[data-ask-card="${askId}"]`)].filter(
          (copy) => copy !== card && !(frame?.contains(copy) ?? false)
        );
        return {
          answer: topOf(card?.querySelector("[data-ask-answer]")),
          asked:
            (inBlock && !original ? "" : (slot?.textContent?.trim() ?? "")) ||
            (card?.querySelector("[data-ask-question]")?.textContent?.trim() ?? ""),
          badge: (frame ?? card)?.querySelector("[data-ask-rewrite]")?.textContent ?? null,
          busy: slot?.getAttribute("aria-busy") ?? null,
          content: text == null ? null : tenths(text.getBoundingClientRect().height),
          focusKept: document.activeElement === focused,
          height: box === undefined ? null : tenths(box.height),
          holder: holderBox === undefined ? null : tenths(holderBox.top + scrolled),
          live: slot?.getAttribute("aria-live") ?? null,
          margin: copies.some((copy) => copy.textContent?.includes(marker) ?? false),
          options: topOf(options),
          original,
          pane: pane === null ? null : pane.scrollTop,
          question: box === undefined ? null : tenths(box.top + scrolled),
          wording: slot?.getAttribute("data-ask-wording") ?? null,
          visible: shown?.textContent?.trim() ?? "",
          scrollY: window.scrollY,
          t,
        };
      };
      const sample = (t: number) => {
        samples.push(read(t));
        requestAnimationFrame(sample);
      };
      if (watchPreference) {
        matchMedia("(prefers-reduced-motion: reduce)").addEventListener(
          "change",
          (event) => {
            if (event.matches) {
              window.__reducedAt = { nextFrame: samples.length, sample: read(performance.now()) };
            }
          },
          { once: true }
        );
      }
      return new Promise<void>((resolve) =>
        requestAnimationFrame((t) => {
          sample(t);
          requestAnimationFrame(() => resolve());
        })
      );
    },
    {
      askId,
      cardSelector: opened.cardSelector,
      frameSelector: opened.frameSelector,
      marker: MARKER,
      watchPreference,
    }
  );
}

async function samplesOf(page: Page): Promise<Sample[]> {
  const samples = await page.evaluate(() => window.__placeSamples ?? []);
  expect(samples.length, "the sampler recorded frames").toBeGreaterThan(30);
  return samples;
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
  measures: readonly Measure[]
): Move[] {
  const before = samples[index - 1];
  const after = samples[index];
  if (before === undefined || after === undefined) return [];
  return measures.flatMap((measure) => {
    const from = before[measure];
    const to = after[measure];
    if (from === null || to === null) return [];
    const at = Math.round(after.t - (samples[0]?.t ?? after.t));
    return [{ at, measure, px: Math.round((to - from) * 10) / 10 }];
  });
}

function largestMove(
  samples: readonly Sample[],
  from: number,
  to: number,
  measures: readonly Measure[]
): Move {
  let largest: Move = { at: 0, measure: measures[0] ?? "options", px: 0 };
  for (let index = Math.max(from, 1); index <= to; index += 1) {
    for (const move of movesInto(samples, index, measures)) {
      if (Math.abs(move.px) > Math.abs(largest.px)) largest = move;
    }
  }
  return largest;
}

function gapMove(samples: readonly Sample[], index: number): number {
  const gap = (sample: Sample | undefined): number | null =>
    sample === undefined || sample.options === null || sample.question === null
      ? null
      : sample.options - sample.question + sample.scrollY + (sample.pane ?? 0);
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

function firstWordsAt(samples: readonly Sample[]): number {
  const baseline = samples[0]?.asked ?? "";
  const index = samples.findIndex((sample) => sample.asked !== "" && sample.asked !== baseline);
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
}

function heightChanges(samples: readonly Sample[], last: number): HeightChange[] {
  const runs: HeightChange[] = [];
  let steps: number[] = [];
  const close = () => {
    if (steps.length > 0) runs.push({ px: steps.reduce((sum, step) => sum + step, 0), steps });
    steps = [];
  };
  for (let index = 1; index <= last; index += 1) {
    const [move] = movesInto(samples, index, ["height"]);
    const retargeted = [index, index - 1].some(
      (at) => at >= 1 && samples[at]?.content !== samples[at - 1]?.content
    );
    if (retargeted) close();
    if (move !== undefined && Math.abs(move.px) > 0.5) steps.push(move.px);
    else close();
  }
  close();
  return runs;
}

function easesOut(steps: readonly number[]): boolean {
  return steps.every(
    (step, index) => index < 1 || Math.abs(step) <= Math.abs(steps[index - 1] ?? 0) + STILL_PX
  );
}

function expectRefusalHandBack(
  samples: readonly Sample[],
  ended: number,
  replaced: number,
  last: number
): void {
  const initial = samples[0];
  const draft = samples[replaced - 1];
  const saved = samples[replaced];
  const final = samples[last];
  if (initial?.height == null || draft?.height == null || saved?.height == null || !final) {
    throw new Error("The sampler missed the original, draft or saved question area");
  }
  expect(draft.visible, "the taller draft was drawn until hand-back").toContain(MARKER);
  expect(saved.visible, "hand-back draws the original wording").toBe(initial.visible);
  expect(final.visible, "the saved wording stays visible").toBe(initial.visible);
  expect(
    Math.abs(saved.height - initial.height),
    "the saved area returns to its original height"
  ).toBeLessThanOrEqual(STILL_PX);
  const delta = saved.height - draft.height;
  expect(delta, "the draft area was taller than the saved question").toBeLessThan(-STILL_PX);

  for (const control of ["options", "answer"] as const) {
    const offset = (row: Sample | undefined): number => {
      if (row?.[control] == null || row.question == null) {
        throw new Error(`The sampler missed the question or ${control}`);
      }
      return row[control] - row.question + row.scrollY + (row.pane ?? 0);
    };
    const moves = samples.slice(ended, last + 1).flatMap((row, index) => {
      const at = ended + index;
      const px = offset(row) - offset(samples[at - 1]);
      return Math.abs(px) > STILL_PX ? [{ at, px }] : [];
    });
    expect(moves.map(({ at }) => at), `${control} moved exactly once at hand-back`).toStrictEqual([
      replaced,
    ]);
    expect(
      Math.abs((moves[0]?.px ?? 0) - delta),
      `${control} followed the measured height change`
    ).toBeLessThanOrEqual(STILL_PX);
    expect(
      Math.abs(offset(final) - offset(initial)),
      `${control} returned to its original place`
    ).toBeLessThanOrEqual(STILL_PX);
  }
}

test("the ease check refuses a change whose steps grow", () => {
  expect(easesOut([8, 1, 16, 2])).toBe(false);
  expect(easesOut([1, 16, 12, 8, 4])).toBe(false);
  expect(easesOut([16, 12, 8, 4, 1])).toBe(true);
  expect(easesOut([7, 6, 4, 2, 1])).toBe(true);
});

async function pressRewrite(page: Page, askId: string): Promise<void> {
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${askId}/rewrites`
  );
  await page.keyboard.press("r");
  expect((await answered).status()).toBe(202);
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
  readonly reduced: boolean;
  readonly margin: boolean;
  readonly end: string;
  readonly movesOnce?: boolean;
}

const UNMEASURABLE_GAP_MS = 50;

function expectMeasured(samples: readonly Sample[], last: number): void {
  const gaps = samples
    .slice(1, last + 1)
    .map((sample, index) => ({
      at: Math.round(sample.t - (samples[0]?.t ?? sample.t)),
      ms: Math.round(sample.t - (samples[index]?.t ?? sample.t)),
    }))
    .filter((gap) => gap.ms > UNMEASURABLE_GAP_MS);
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

function expectNoJump(samples: readonly Sample[], last: number, expected: Expected): void {
  expectMeasured(samples, last);
  const firstWords = firstWordsAt(samples);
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
  const replaced = expected.inBlock
    ? handBackAt(samples, firstWords)
    : savedWordingAt(samples, firstWords);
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
    const moved = samples
      .map((_, index) => index)
      .filter(
        (index) => index >= ended && index <= last && Math.abs(gapMove(samples, index)) > STILL_PX
      );
    test.info().annotations.push({
      description: moved
        .map(
          (index) =>
            `${gapMove(samples, index)} px at ${Math.round((samples[index]?.t ?? 0) - (samples[0]?.t ?? 0))} ms`
        )
        .join(", "),
      type: "frames that move what is below the question",
    });
    expect(
      moved.filter((index) => index !== replaced),
      `from the end, what is below the question moves in the frames ${moved.join(", ")}, and the saved wording is drawn in frame ${replaced}`
    ).toStrictEqual([]);
    if (expected.movesOnce) expectRefusalHandBack(samples, ended, replaced, last);
  } else {
    const replace = noted(
      "move in the frame of the saved wording",
      largestMove(samples, replaced, replaced, ALL)
    );
    expect(
      Math.abs(replace.px),
      `the frame of the saved wording moves ${replace.measure} by ${replace.px} px`
    ).toBeLessThanOrEqual(STILL_PX);
    if (!expected.inBlock) {
      const handOver = samples
        .map((_, index) => index)
        .filter(
          (index) =>
            index >= replaced &&
            index <= last &&
            Math.abs(movesInto(samples, index, ["height"])[0]?.px ?? 0) > STILL_PX
        );
      expect(
        handOver.length,
        "the card's own drawing is a different height from the draft's, so the hand-over changes the place's height"
      ).toBeGreaterThan(0);
    }
    const largest = noted("largest one-frame move", largestMove(samples, 1, last, ALL));
    expect(
      Math.abs(largest.px),
      `the largest one-frame move is ${largest.px} px of ${largest.measure}, ${largest.at} ms after sampling began`
    ).toBeLessThanOrEqual(STEP_PX);
    for (const change of changes) {
      if (Math.abs(change.px) > STEP_PX) {
        expect(
          change.steps.length,
          `a ${change.px} px change of height takes at least 3 frames`
        ).toBeGreaterThanOrEqual(3);
      }
      expect(easesOut(change.steps), `the steps ${change.steps.join(", ")} never grow`).toBe(true);
    }
  }
  const drawing = samples[firstWords];
  expect(drawing?.live, "the draft's region is a polite live region").toBe("polite");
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
      busy: index >= saved ? null : "true",
      content: 300,
      focusKept: true,
      height: 300 - (index >= saved + 1 ? 4 : 0) + (index >= saved + 40 ? 6 : 0),
      holder: 100,
      live: "polite",
      margin: false,
      options: 400 + moved,
      original: false,
      pane: null,
      question: 200,
      scrollY: 0,
      t: index * 16.7,
      visible: after ? "the saved question" : "the rewritten question",
      wording: after ? "saved" : "shown",
    };
  });
}

test("the rows catch a move in the frame that draws the saved wording", () => {
  const still: Expected = { end: "Rewritten", inBlock: false, margin: false, reduced: false };
  expect(() => expectNoJump(drawnSamples(0), 500, still)).not.toThrow();
  expect(() => expectNoJump(drawnSamples(10), 500, still)).toThrow(/saved wording/);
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

test("a reading that missed frames is reported, not passed", () => {
  const still: Expected = { end: "Rewritten", inBlock: false, margin: false, reduced: false };
  expect(() => expectNoJump(stalledSamples(0), 500, still)).toThrow(/measures nothing/);
  expect(() => expectNoJump(stalledSamples(33), 500, still)).toThrow(/measures nothing/);
  expect(() => expectNoJump(drawnSamples(0), 500, still)).not.toThrow();
});

async function seedPlace(place: Place): Promise<Seeded> {
  if (place !== "ask in no document") return seedBlock();
  return seedSurface("reading pane", {
    question: `${FIRST_LINE}\n${PARAGRAPHS[0]}\n\n${PARAGRAPHS[2]}\nThe run that found it: ${RUN_LINK}\n${REF_LINE}`,
  });
}

const ROWS = [
  { place: "document page", reduced: false },
  { place: "reading pane", reduced: false },
  { place: "ask in no document", reduced: false },
  { place: "document page", reduced: true },
] as const satisfies readonly { place: Place; reduced: boolean }[];

for (const { place, reduced } of ROWS) {
  // SLOW(>=2s): a 1 s wait, a rewrite in 50 ms pieces, and every frame to 1 s after it applies.
  test(`a question keeps its place through a Rewrite: ${place}${reduced ? ", reduced motion" : ""}`, async ({
    browser,
  }) => {
    await seedProject();
    const inBlock = place !== "ask in no document";
    const seeded = await seedPlace(place);
    const question = await recordedBody(seeded.askId);
    expect(question.length, "the seeded question is long").toBeGreaterThan(inBlock ? 1_000 : 500);
    expect(rewritten(question).length, "the rewrite is longer").toBeGreaterThan(question.length);
    const reply = inBlock
      ? await longerDescription(seeded.askId)
      : await keptRewrite(seeded.askId, rewritten);
    await setModelRules([rewriteRule(reply, { chunkMs: 50, delayMs: 1_000 })]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    try {
      const page = await alice.newPage();
      if (reduced) await page.emulateMedia({ reducedMotion: "reduce" });
      const opened = await openPlace(page, place, seeded);
      await placeBeforePress(page, opened, place);
      await startSampler(page, opened, seeded.askId);
      await pressRewrite(page, seeded.askId);
      await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
      await page.waitForTimeout(AFTER_END_MS + 200);

      const samples = await samplesOf(page);
      const applied = samples.findIndex((sample) => sample.badge === "Rewritten");
      const last = lastIndexBy(samples, (samples[applied]?.t ?? 0) + AFTER_END_MS);
      expectNoJump(samples, last, {
        end: "Rewritten",
        inBlock,
        margin: place === "document page",
        reduced,
      });
      for (const [index, paragraph] of REWRITTEN_PARAGRAPHS.entries()) {
        if (question.includes(PARAGRAPHS[index] ?? "")) {
          await expect(opened.question).toContainText(paragraph);
        }
      }
      if (inBlock) {
        await expect(
          opened.card.getByRole("radio", { name: new RegExp(LONGER.trim().slice(0, 40)) })
        ).toHaveCount(1);
        expect((await getArtifactText(seeded.artifactId)).markdown).toContain(
          REWRITTEN_PARAGRAPHS[1]
        );
      }
    } finally {
      await alice.close();
    }
  });
}

for (const { reduced, sameQuestion } of [
  { reduced: false, sameQuestion: false },
  { reduced: true, sameQuestion: false },
  { reduced: true, sameQuestion: true },
]) {
  const suffix = sameQuestion ? ", only an option changed" : reduced ? ", reduced motion" : "";
  // SLOW(>=2s): a rewrite in 50 ms pieces that Dispatch refuses, and every frame to 1 s after.
  test(`a decision block's question keeps its place when a streamed Rewrite is refused${suffix}`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedBlock();
    const before = await getArtifactText(seeded.artifactId);
    const reply = await relabelled(seeded.askId, sameQuestion ? (question) => question : rewritten);
    await setModelRules([rewriteRule(reply, { chunkMs: 50, delayMs: 1_000 })]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    try {
      const page = await alice.newPage();
      if (reduced) await page.emulateMedia({ reducedMotion: "reduce" });
      const opened = await openPlace(page, "document page", seeded);
      await placeBeforePress(page, opened, "document page");
      await startSampler(page, opened, seeded.askId);
      await pressRewrite(page, seeded.askId);
      await expect(badgeOf(opened.frame)).toHaveText("Rewrite failed", { timeout: 30_000 });
      await page.waitForTimeout(AFTER_END_MS + 200);

      const samples = await samplesOf(page);
      const failed = samples.findIndex((sample) => sample.badge === "Rewrite failed");
      const last = lastIndexBy(samples, (samples[failed]?.t ?? 0) + AFTER_END_MS);
      if (reduced && !sameQuestion) {
        await test.info().attach("reduced-motion-refusal-frames", {
          body: JSON.stringify(samples),
          contentType: "application/json",
        });
        const handBack = handBackAt(samples, firstWordsAt(samples));
        const wrongAnswerDelta = samples.map((sample, index) => ({
          ...sample,
          answer: sample.answer === null || index < handBack ? sample.answer : sample.answer - 10,
        }));
        expect(() => expectRefusalHandBack(wrongAnswerDelta, failed, handBack, last)).toThrow(
          /answer followed the measured height change/
        );
      }
      expectNoJump(samples, last, {
        end: "Rewrite failed",
        inBlock: true,
        margin: false,
        movesOnce: reduced && !sameQuestion,
        reduced,
      });
      if (sameQuestion) {
        const move = noted(
          "largest step when only the refused option changed",
          largestMove(samples, 1, last, ALL)
        );
        expect(Math.abs(move.px)).toBeLessThanOrEqual(STILL_PX);
      }

      for (const paragraph of PARAGRAPHS) await expect(opened.question).toContainText(paragraph);
      await expect(opened.frame).not.toHaveAttribute("data-ask-original", "");
      expect((await getArtifactText(seeded.artifactId)).markdown).toBe(before.markdown);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): switch preferences only after recording actual draft growth.
test("turning reduced motion on stops an active decision height change", async ({ browser }) => {
  await seedProject();
  const seeded = await seedBlock();
  await setModelRules([rewriteRule(await relabelled(seeded.askId), { chunkMs: 50, delayMs: 1_000 })]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await startSampler(page, opened, seeded.askId, true);
    await pressRewrite(page, seeded.askId);
    await page.waitForFunction(() => {
      const rows = window.__placeSamples;
      const before = rows?.at(-2);
      const current = rows?.at(-1);
      return (
        before?.height != null &&
        current?.height != null &&
        current.content != null &&
        current.original &&
        current.badge === "Rewriting…" &&
        current.height - before.height > 0.5 &&
        current.content - current.height > 2
      );
    });
    await page.emulateMedia({ reducedMotion: "reduce" });
    await expect(badgeOf(opened.frame)).toHaveText("Rewrite failed", { timeout: 30_000 });
    await expect(opened.question).toBeVisible();
    await page.waitForTimeout(AFTER_END_MS + 200);
    const samples = await samplesOf(page);
    const changed = await page.evaluate(() => window.__reducedAt);
    if (changed === undefined || changed.nextFrame < 3 || changed.nextFrame >= samples.length) {
      throw new Error("The sampler missed the preference change");
    }
    const { nextFrame, sample: atChange } = changed;
    expect(atChange.original, "the preference changed while the draft was still drawn").toBe(true);
    const before = samples[nextFrame - 1];
    expect(
      (before?.content ?? 0) - (before?.height ?? 0),
      "the ease had more height to cover"
    ).toBeGreaterThan(1);
    expect(largestMove(samples, nextFrame - 3, nextFrame - 1, ["height"]).px).toBeGreaterThan(0.5);
    expectMeasured(samples, samples.length - 1);
    const after = [atChange, ...samples.slice(nextFrame)];
    await test.info().attach("reduced-motion-change-frames", {
      body: JSON.stringify({ changed, samples }),
      contentType: "application/json",
    });
    expect(
      after.every(
        (row) =>
          row.height !== null && row.question !== null && row.options !== null && row.answer !== null
      )
    ).toBe(true);
    expect(
      Math.abs(largestMove(after, 1, after.length - 1, ALL).px),
      "the preference change held the question and both controls in place"
    ).toBeLessThanOrEqual(STILL_PX);
    expect(samples.at(-1)?.visible).toBe(samples[0]?.visible);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): interrupt the hand-back as soon as the completed badge appears.
test("the original wording toggle interrupts a decision block hand-back", async ({ browser }) => {
  await seedProject();
  const seeded = await seedBlock();
  await setModelRules([rewriteRule(await longerDescription(seeded.askId), { chunkMs: 50 })]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await opened.frame.evaluate((frame) => {
      const watch = new MutationObserver(() => {
        if (
          !frame.hasAttribute("data-ask-original") ||
          !frame.querySelector('[data-ask-rewrite="rewritten"]')
        ) return;
        watch.disconnect();
        document.activeElement?.dispatchEvent(
          new KeyboardEvent("keydown", { key: "w", bubbles: true })
        );
      });
      watch.observe(frame, { attributes: true, childList: true, subtree: true });
    });
    await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Original");
    const slot = opened.frame.locator("[data-dispatch-ask-question] [data-ask-question]");
    for (const paragraph of PARAGRAPHS) await expect(slot).toContainText(paragraph);
    await expect
      .poll(() => slot.evaluate((node) => node.scrollHeight - node.clientHeight))
      .toBeLessThanOrEqual(STILL_PX);
    await page.keyboard.press("w");
    await expect(opened.question).toBeVisible();
    await expect(opened.question).toContainText(MARKER);
    await expect(opened.frame).not.toHaveAttribute("data-ask-original", "");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the second press uses a separate stream before the first hand-back ends.
test("a second accepted Rewrite draws only the second run's draft", async ({ browser }) => {
  await seedProject();
  const seeded = await seedBlock();
  const second = "The second audit now checks each row in the ledger.";
  const first = await longerDescription(seeded.askId);
  const next = first.replace(MARKER, second);
  const split = next.indexOf(second);
  expect(split).toBeGreaterThan(0);
  const rule = rewriteRule(next);
  await setModelRules([rewriteRule(first, { chunkMs: 50 })]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    let streams = 0;
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === `/api/v1/asks/${seeded.askId}/rewrites/stream`) streams++;
    });
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await startSampler(page, opened, seeded.askId);
    await pressRewrite(page, seeded.askId);
    const slot = opened.frame.locator("[data-dispatch-ask-question]");
    await expect(slot).toContainText(MARKER);
    await setModelRules([{ ...rule, reply: { ...rule.reply, pauseAfter: split + second.length } }]);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await expect(opened.frame).toHaveAttribute("data-ask-original", "");
    await pressRewrite(page, seeded.askId);
    await expect(slot).toContainText(second);
    await expect(slot).not.toContainText(MARKER);
    expect(streams).toBe(2);
    expect(await releaseModelCalls()).toBe(1);
    await expect(opened.question).toBeVisible();
    await expect(opened.question).toContainText(second);
    expect((await getArtifactText(seeded.artifactId)).markdown).toContain(second);
    await test.info().attach("two-rewrite-frames", {
      body: JSON.stringify({ streams, samples: await samplesOf(page) }),
      contentType: "application/json",
    });
  } finally {
    await resetFakeModel();
    await alice.close();
  }
});
// SLOW(>=2s): a card is opened and nothing is pressed, and every frame is read for 9 s.
test("a card with no Rewrite draws its question once and never moves", async ({ browser }) => {
  await seedProject();
  const seeded = await seedPlace("ask in no document");
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "ask in no document", seeded);
    await placeBeforePress(page, opened, "ask in no document");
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
