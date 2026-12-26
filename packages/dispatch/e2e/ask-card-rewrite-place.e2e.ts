/** @stack real */

import type { AskOption } from "../web/src/api/types";
import { changeIssueStatus, createIssue, editAsk, getArtifactText } from "./api";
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
import { setModelRules } from "./fake-model-helpers";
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

async function relabelled(askId: string): Promise<string> {
  const ask = await askNow(askId);
  const [first, second] = ask.options ?? [];
  if (first === undefined || second === undefined)
    throw new Error("the ask has fewer than two options");
  const options: AskOption[] = [first, { ...second, label: `${second.label} now` }];
  return rewriteText(rewritten(await recordedBody(askId)), options, ask.multiple);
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
  readonly original: boolean;
  readonly badge: string | null;
  readonly live: string | null;
  readonly busy: string | null;
  readonly focusKept: boolean;
  readonly margin: boolean;
  readonly wording: string | null;
  readonly inlineHeight: string;
  readonly inlineTransition: string;
  readonly editor: number | null;
  readonly editorMeasured: "drawn" | "hidden, measured" | "hidden, not measured" | "none";
  readonly slotHere: boolean;
}

declare global {
  interface Window {
    __placeSamples?: Sample[];
  }
}

function startSampler(
  page: Page,
  opened: Opened,
  askId: string,
  measureHiddenEditor = false
): Promise<void> {
  return page.evaluate(
    ({ askId, cardSelector, frameSelector, marker, measureHidden }) => {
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
        const placeStyle = (inBlock ? slot : null) as HTMLElement | null | undefined;
        const editorText = inBlock
          ? frame?.querySelector(":scope > [data-proof-block-content]")
          : null;
        const drawnBottom = (element: Element): number => {
          const top = element.getBoundingClientRect().top;
          let bottom = top;
          for (const child of element.children) {
            const childBox = child.getBoundingClientRect();
            if (childBox.height > 0) bottom = Math.max(bottom, childBox.bottom);
          }
          return tenths(bottom - top);
        };
        let editor: number | null = null;
        let editorMeasured: Sample["editorMeasured"] = "none";
        if (editorText != null && frame instanceof HTMLElement) {
          if (!original) {
            editor = drawnBottom(editorText);
            editorMeasured = "drawn";
          } else if (measureHidden && slot != null) {
            frame.style.setProperty(
              "--ask-measure-width",
              `${slot.getBoundingClientRect().width}px`
            );
            frame.setAttribute("data-ask-measure", "");
            editor = drawnBottom(editorText);
            frame.removeAttribute("data-ask-measure");
            frame.style.removeProperty("--ask-measure-width");
            editorMeasured = "hidden, measured";
          } else {
            editorMeasured = "hidden, not measured";
          }
        }
        samples.push({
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
          inlineHeight: placeStyle?.style.height ?? "",
          inlineTransition: placeStyle?.style.transition ?? "",
          editor,
          editorMeasured,
          slotHere: frame?.querySelector("[data-dispatch-ask-question]") != null,
          scrollY: window.scrollY,
          t,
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
      cardSelector: opened.cardSelector,
      frameSelector: opened.frameSelector,
      marker: MARKER,
      measureHidden: measureHiddenEditor,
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
    if (expected.movesOnce) {
      expect(
        moved,
        `a saved wording shorter than the draft moves what is below once, in frame ${replaced}`
      ).toStrictEqual([replaced]);
    }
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
      editor: null,
      editorMeasured: "none",
      focusKept: true,
      height: 300 - (index >= saved + 1 ? 4 : 0) + (index >= saved + 40 ? 6 : 0),
      holder: 100,
      inlineHeight: "",
      inlineTransition: "",
      slotHere: true,
      live: "polite",
      margin: false,
      options: 400 + moved,
      original: false,
      pane: null,
      question: 200,
      scrollY: 0,
      t: index * 16.7,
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
      await startSampler(page, opened, seeded.askId, reduced);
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

for (const reduced of [false, true]) {
  // SLOW(>=2s): a rewrite in 50 ms pieces that Dispatch refuses, and every frame to 1 s after.
  test(`a decision block's question keeps its place when a streamed Rewrite is refused${reduced ? ", reduced motion" : ""}`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedBlock();
    const before = await getArtifactText(seeded.artifactId);
    await setModelRules([
      rewriteRule(await relabelled(seeded.askId), { chunkMs: 50, delayMs: 1_000 }),
    ]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    try {
      const page = await alice.newPage();
      if (reduced) await page.emulateMedia({ reducedMotion: "reduce" });
      const opened = await openPlace(page, "document page", seeded);
      await placeBeforePress(page, opened, "document page");
      await startSampler(page, opened, seeded.askId, true);
      await pressRewrite(page, seeded.askId);
      await expect(badgeOf(opened.frame)).toHaveText("Rewrite failed", { timeout: 30_000 });
      await page.waitForTimeout(AFTER_END_MS + 200);

      const samples = await samplesOf(page);
      const failed = samples.findIndex((sample) => sample.badge === "Rewrite failed");
      const last = lastIndexBy(samples, (samples[failed]?.t ?? 0) + AFTER_END_MS);
      expectNoJump(samples, last, {
        end: "Rewrite failed",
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

const BELOW: readonly Measure[] = ["options", "answer", "scrollY", "pane"];
const HOLD_BOUND_MS = 1_000;
const LATE_TEXT_MS = 1_600;

function belowBound(samples: readonly Sample[], last: number, name: string): Move {
  const move = noted(name, largestMove(samples, 1, last, BELOW));
  expect(
    Math.abs(move.px),
    `what is below the question moves ${move.px} px of ${move.measure} in one frame, ${move.at} ms after sampling began`
  ).toBeLessThanOrEqual(STEP_PX);
  return move;
}

function movedBelow(px: number, at: number): Sample[] {
  const samples = drawnSamples(0);
  return samples.map((sample, index) =>
    index < at
      ? sample
      : { ...sample, answer: (sample.answer ?? 0) + px, options: (sample.options ?? 0) + px }
  );
}

test("the below-the-question bound refuses a jump and passes a still page", () => {
  expect(() => belowBound(drawnSamples(0), 500, "control, still")).not.toThrow();
  expect(() => belowBound(movedBelow(24, 200), 500, "control, jumped")).toThrow(/24 px of/);
  expect(() => belowBound(movedBelow(8, 200), 500, "control, eased")).not.toThrow();
});

function stepsAcross(samples: readonly Sample[], last: number, name: string): HeightChange[] {
  const changes = heightChanges(samples, last);
  test.info().annotations.push({
    description: changes.map((change) => `${change.px} px: ${change.steps.join(" ")}`).join(" | "),
    type: name,
  });
  return changes;
}

async function heldDraft(opened: Opened): Promise<void> {
  await expect(opened.frame, "the block's own text is hidden for the draft").toHaveAttribute(
    "data-ask-original",
    /.*/,
    { timeout: 30_000 }
  );
}

async function editorBack(opened: Opened): Promise<void> {
  await expect(opened.frame, "the editor's text is visible again").not.toHaveAttribute(
    "data-ask-original",
    /.*/,
    { timeout: 30_000 }
  );
  await expect(opened.question, "the editor draws the question").toBeVisible();
}

function fitsItsPlace(samples: readonly Sample[], last: number): void {
  const settled = samples[last];
  test.info().annotations.push({
    description: `${settled?.content} px of text inside a place of ${settled?.height} px`,
    type: "the question's text against its place once it settles",
  });
  expect(
    settled?.content ?? 0,
    `the question's text is cut off by its place: ${settled?.content} px inside ${settled?.height} px`
  ).toBeLessThanOrEqual((settled?.height ?? 0) + STILL_PX);
}

async function openHeldBlock(
  page: Page,
  seeded: Seeded
): Promise<{ opened: Opened; place: Place }> {
  const place: Place = "document page";
  const opened = await openPlace(page, place, seeded);
  await placeBeforePress(page, opened, place);
  await startSampler(page, opened, seeded.askId);
  await pressRewrite(page, seeded.askId);
  await heldDraft(opened);
  return { opened, place };
}

async function blockRule(seeded: Seeded): Promise<void> {
  await setModelRules([
    rewriteRule(await longerDescription(seeded.askId), { chunkMs: 50, delayMs: 1_000 }),
  ]);
}

// SLOW(>=2s): a Rewrite held at a block, then `w` while the drawn words are still held.
test("w during the hold leaves the editor visible and the question inside its place", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const { opened } = await openHeldBlock(page, seeded);
    await page.keyboard.press("w");
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS);
    await editorBack(opened);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, (samples[0]?.t ?? 0) + AFTER_END_MS);
    expectMeasured(samples, last);
    stepsAcross(samples, last, "steps of each change of the question's height");
    belowBound(samples, last, "largest one-frame move below the question after w");
    fitsItsPlace(samples, last);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a Rewrite held at a block whose issue is closed mid-hold, so the slot's portal goes.
test("losing the question slot during the hold leaves the editor visible", async ({ browser }) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const { opened } = await openHeldBlock(page, seeded);
    await changeIssueStatus(seeded.issueKey, { status: "done" }, { login: "alice" });
    await expect(
      opened.frame.locator("[data-dispatch-ask-question]"),
      "closing the issue takes the question slot away"
    ).toHaveCount(0, { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS);
    await editorBack(opened);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, (samples[0]?.t ?? 0) + AFTER_END_MS);
    const gone = samples.findIndex((sample, index) => index > 0 && !sample.slotHere);
    const start = samples[0]?.t ?? 0;
    test.info().annotations.push({
      description:
        gone < 0
          ? "no frame read the slot gone"
          : `frame ${gone}, ${Math.round((samples[gone]?.t ?? 0) - start)} ms; editor text ${
              samples[gone]?.original ? "still hidden" : "visible"
            } in that frame`,
      type: "the frame the slot left the page",
    });
    expectMeasured(samples, last);
    stepsAcross(samples, last, "steps of each change of the question's height");
    belowBound(samples, last, "largest one-frame move below the question after the slot went");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the editor's wording is held back past the bound, so the re-aim fires.
test("a late editor hurries the ease and still moves nothing below the question", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    let late = false;
    await page.route("**/api/v1/**/text**", async (route) => {
      if (late) await new Promise((wake) => setTimeout(wake, LATE_TEXT_MS));
      await route.continue();
    });
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await startSampler(page, opened, seeded.askId);
    late = true;
    await pressRewrite(page, seeded.askId);
    await heldDraft(opened);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS + LATE_TEXT_MS);
    await editorBack(opened);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, (samples[0]?.t ?? 0) + AFTER_END_MS + LATE_TEXT_MS);
    expectMeasured(samples, last);
    const held = samples.findIndex((sample) => sample.original);
    expect(held, "a frame held the draft's words").toBeGreaterThanOrEqual(0);
    const changes = stepsAcross(samples, last, "steps across the re-aim");
    const hurried = changes.filter((change) => change.steps.length > 1);
    test.info().annotations.push({
      description: `${hurried.length} eased change(s) after a hold of ${HOLD_BOUND_MS} ms or more`,
      type: "changes that the re-aim eased rather than snapped",
    });
    belowBound(samples, last, "largest one-frame move below the question across the re-aim");
    for (const change of changes) {
      expect(easesOut(change.steps), `the steps ${change.steps.join(", ")} never grow`).toBe(true);
    }
    fitsItsPlace(samples, last);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two presses on one ask, the second while the first is still held.
test("a second press during the hold opens its own stream and draws its own words", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const streams: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (request.method() === "GET" && path.endsWith(`/asks/${seeded.askId}/rewrites/stream`))
        streams.push(request.url());
    });
    const { opened } = await openHeldBlock(page, seeded);
    await setModelRules([
      rewriteRule(await relabelled(seeded.askId), { chunkMs: 50, delayMs: 1_000 }),
    ]);
    await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS);
    await editorBack(opened);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, (samples[0]?.t ?? 0) + AFTER_END_MS);
    expectMeasured(samples, last);
    test.info().annotations.push({
      description: `${streams.length} stream request(s) for two presses`,
      type: "one stream per press",
    });
    expect(streams.length, "each press opens its own draft stream").toBe(2);
    belowBound(samples, last, "largest one-frame move below the question across two presses");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the reader answers through the block's own card while the drawn words are held.
test("an answer during the hold ends it and moves nothing after", async ({ browser }) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const { opened } = await openHeldBlock(page, seeded);
    await opened.frame.getByRole("radio").first().check();
    const answered = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/asks/${seeded.askId}/answer`
    );
    await opened.frame.getByRole("button", { exact: true, name: "Answer" }).click();
    const reply = await answered;
    test.info().annotations.push({
      description: `${reply.status()}`,
      type: "the answer request's status",
    });
    expect(reply.ok(), "the block's own Answer button records the answer").toBe(true);
    await page.waitForTimeout(AFTER_END_MS);
    await editorBack(opened);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, (samples[0]?.t ?? 0) + AFTER_END_MS);
    expectMeasured(samples, last);
    stepsAcross(samples, last, "steps of each change of the question's height");
    belowBound(samples, last, "largest one-frame move below the question after the answer");
    const ended = samples.findIndex((sample, index) => index > 0 && !sample.original);
    expect(ended, "a frame gave the editor its text back").toBeGreaterThan(0);
    const after = noted(
      "largest one-frame move after the hold ended",
      largestMove(samples, ended + 2, last, ALL)
    );
    expect(
      Math.abs(after.px),
      `after the hold ended ${after.measure} moves ${after.px} px, ${after.at} ms after sampling began`
    ).toBeLessThanOrEqual(STEP_PX);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the reader leaves the page while the drawn words are still held.
test("closing the page during the hold leaves the editor's text settled", async ({ browser }) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    await openHeldBlock(page, seeded);
    const samples = await samplesOf(page);
    const held = samples.filter((sample) => sample.original).length;
    expect(held, "the draft's words were held before the page closed").toBeGreaterThan(0);
    await page.goto("/");
    await expect(
      page.locator('[data-testid="inbox-pane"], [data-testid="inbox-list"]')
    ).toHaveCount(1, { timeout: 30_000 });
    const again = await openPlace(page, "document page", seeded);
    await editorBack(again);
    await expect(again.question, "the editor holds the settled wording").toContainText(
      REWRITTEN_PARAGRAPHS[0] ?? ""
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): stillness is turned on after the draft has started, not at entry.
test("reduced motion turned on mid-run lands the move and the saved wording together", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await startSampler(page, opened, seeded.askId);
    await pressRewrite(page, seeded.askId);
    await heldDraft(opened);
    await page.emulateMedia({ reducedMotion: "reduce" });
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS);
    await editorBack(opened);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, (samples[0]?.t ?? 0) + AFTER_END_MS);
    expectMeasured(samples, last);
    const firstWords = firstWordsAt(samples);
    const replaced = handBackAt(samples, firstWords);
    const moved = samples
      .map((_, index) => index)
      .filter((index) => index <= last && Math.abs(gapMove(samples, index)) > STILL_PX);
    test.info().annotations.push({
      description: `frames ${moved.join(", ") || "none"}, the hand-back in frame ${replaced}`,
      type: "frames that move what is below the question, against the hand-back",
    });
    stepsAcross(samples, last, "steps of each change of the question's height");
    expect(
      moved.filter((index) => index !== replaced),
      `what is below the question moves in the frames ${moved.join(", ")}, and the editor takes its text back in frame ${replaced}`
    ).toStrictEqual([]);
    belowBound(samples, last, "largest one-frame move below the question under stillness");
  } finally {
    await alice.close();
  }
});

const FIRST_RUN_WORDS = REWRITTEN_PARAGRAPHS[0].slice(0, 40);
const SECOND_RUN_PARAGRAPH =
  "On the second pass the audit check is said once more: every ledger row is compared with its mirror before it moves, a mismatch stops the move, and a stale row can no longer pass, because the check now waits for the export to finish writing.";
const SECOND_RUN_WORDS = SECOND_RUN_PARAGRAPH.slice(0, 40);

function secondRun(question: string): string {
  const first = REWRITTEN_PARAGRAPHS[0];
  if (!question.includes(first)) throw new Error("the first run's words are not in the question");
  return question.replace(first, () => SECOND_RUN_PARAGRAPH);
}

// SLOW(>=2s): two accepted runs of one ask, the second pressed as soon as the first is Rewritten.
test("two accepted runs read one stream each, and the second never draws the first run's words", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  const first = await keptRewrite(seeded.askId, rewritten);
  const second = await keptRewrite(seeded.askId, (question) => secondRun(rewritten(question)));
  await setModelRules([
    rewriteRule(second, {
      chunkMs: 50,
      contains: REWRITTEN_PARAGRAPHS[0].slice(0, 60),
      delayMs: 1_000,
    }),
    rewriteRule(first, { chunkMs: 50, contains: PARAGRAPHS[0].slice(0, 60), delayMs: 1_000 }),
  ]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const streams: { opened: number; ended: number | null }[] = [];
    const path = `/api/v1/asks/${seeded.askId}/rewrites/stream`;
    page.on("request", (request) => {
      if (request.method() === "GET" && new URL(request.url()).pathname === path)
        streams.push({ ended: null, opened: Date.now() });
    });
    const ended = (request: { method(): string; url(): string }) => {
      if (request.method() !== "GET" || new URL(request.url()).pathname !== path) return;
      const open = streams.find((stream) => stream.ended === null);
      if (open !== undefined) open.ended = Date.now();
    };
    page.on("requestfinished", ended);
    page.on("requestfailed", ended);
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await startSampler(page, opened, seeded.askId);
    await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    const secondPressed = Date.now();
    await pressRewrite(page, seeded.askId);
    await expect(opened.frame).toContainText(SECOND_RUN_WORDS, { timeout: 30_000 });
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, samples[samples.length - 1]?.t ?? 0);
    expectMeasured(samples, last);
    const firstClosed = streams[0]?.ended ?? null;
    test.info().annotations.push({
      description: `${streams.length} stream request(s); the first run's stream ${
        firstClosed === null
          ? "never finished"
          : `finished ${firstClosed - secondPressed} ms after the second press began`
      }`,
      type: "stream requests per run",
    });
    expect(streams.length, "each accepted run opens its own draft stream").toBe(2);
    const secondDrawn = samples.findIndex((sample) => sample.asked.includes(SECOND_RUN_WORDS));
    expect(secondDrawn, "a frame drew the second run's words").toBeGreaterThan(0);
    const stale = samples.findIndex(
      (sample, index) => index > secondDrawn && sample.asked.includes(FIRST_RUN_WORDS)
    );
    test.info().annotations.push({
      description:
        stale < 0
          ? `none, from frame ${secondDrawn}`
          : `frame ${stale}, after the second run's words in frame ${secondDrawn}`,
      type: "a frame that drew the first run's words after the second run's",
    });
    expect(stale, "no frame after the second run's words draws the first run's words").toBe(-1);
    belowBound(samples, last, "largest one-frame move below the question across both runs");
  } finally {
    await alice.close();
  }
});

const ADDED_SENTENCE =
  "The agent added this sentence after the Rewrite had begun to settle, so the question grows while its place eases.";

// SLOW(>=2s): the question's own text changes after the hand-back has begun.
test("an editor whose text changes after the animation starts moves nothing below in one frame", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await startSampler(page, opened, seeded.askId);
    await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    const now = await askNow(seeded.askId);
    await editAsk(seeded.askId, { question: `${now.question}\n\n${ADDED_SENTENCE}` }, asTester);
    await expect(opened.frame).toContainText(ADDED_SENTENCE.slice(0, 40), { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS);
    await editorBack(opened);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, samples[samples.length - 1]?.t ?? 0);
    expectMeasured(samples, last);
    stepsAcross(samples, last, "steps of each change of the question's height");
    const top = noted(
      "largest move of the question's top and above",
      largestMove(samples, 1, last, ["question", "holder"])
    );
    expect(
      Math.abs(top.px),
      `${top.measure} moves ${top.px} px, ${top.at} ms after sampling began`
    ).toBeLessThanOrEqual(STILL_PX);
    belowBound(samples, last, "largest one-frame move below the question after the edit");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): `w` switches the wording in place as soon as the badge says Rewritten.
test("w right after Rewritten switches the wording in place and moves nothing below in one frame", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedBlock();
  await blockRule(seeded);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened, "document page");
    await startSampler(page, opened, seeded.askId);
    await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
    await page.keyboard.press("w");
    await expect(opened.frame).toContainText(PARAGRAPHS[0].slice(0, 40), { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS);

    const samples = await samplesOf(page);
    const last = lastIndexBy(samples, samples[samples.length - 1]?.t ?? 0);
    expectMeasured(samples, last);
    stepsAcross(samples, last, "steps of each change of the question's height");
    const top = noted(
      "largest move of the question's top and above",
      largestMove(samples, 1, last, ["question", "holder"])
    );
    expect(
      Math.abs(top.px),
      `${top.measure} moves ${top.px} px, ${top.at} ms after sampling began`
    ).toBeLessThanOrEqual(STILL_PX);
    belowBound(samples, last, "largest one-frame move below the question after w");
    fitsItsPlace(samples, last);
  } finally {
    await alice.close();
  }
});
