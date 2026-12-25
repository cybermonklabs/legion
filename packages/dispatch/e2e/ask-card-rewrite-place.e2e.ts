/** @stack real The server rewrites a decision block's question through the stand-in, streams the
 *  draft to the page and applies or refuses the rewrite; the rows sample, on every frame, where
 *  the card's options, its answer box and the page's scroll stand while the question is drawn
 *  again. */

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
const AFTER_END_MS = 1_000;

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
  PARAGRAPHS.forEach((paragraph, index) => {
    if (!text.includes(paragraph)) {
      throw new Error(
        `the recorded question lacks paragraph ${index + 1}: ${JSON.stringify(text)}`
      );
    }
    text = text.replace(paragraph, () => REWRITTEN_PARAGRAPHS[index] ?? paragraph);
  });
  return text;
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

type Place = "document page" | "reading pane";

interface Opened {
  readonly frame: Locator;
  readonly card: Locator;
  readonly frameSelector: string;
}

async function openPlace(page: Page, place: Place, seeded: Seeded): Promise<Opened> {
  const blockFrame = `[data-proof-block-type="ask"]:has([data-ask-card="${seeded.askId}"])`;
  const frameSelector =
    place === "reading pane" ? `[data-testid="inbox-pane"] ${blockFrame}` : blockFrame;
  await openSurface(page, place === "reading pane" ? "reading pane" : "decision block", seeded);
  const frame = page.locator(frameSelector);
  await expect(frame, `the ${place} draws the decision block`).toHaveCount(1);
  return { card: frame.locator(`[data-ask-card="${seeded.askId}"]`), frame, frameSelector };
}

async function placeBeforePress(page: Page, { card, frame }: Opened): Promise<void> {
  const option = card.locator("[data-ask-option]").first();
  await option.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
  await expect(option).toBeFocused();
  const options = card.locator("fieldset").filter({ has: page.locator("[data-ask-option]") });
  await options.evaluate((element) => element.scrollIntoView({ block: "center" }));
  const placed = await settledValue("the card's place before the press", async () => ({
    options: await options.evaluate((element) => {
      const rect = element.getBoundingClientRect();
      return { bottom: Math.round(rect.bottom), top: Math.round(rect.top) };
    }),
    question: await frame
      .locator("[data-proof-block-content]")
      .evaluate((element) => Math.round(element.getBoundingClientRect().top)),
  }));
  expect(placed.options.top, "the options are in view").toBeGreaterThanOrEqual(0);
  expect(placed.options.bottom, "the options are in view").toBeLessThanOrEqual(VIEWPORT.height);
  expect(placed.question, "the question's top is above the window").toBeLessThan(0);
  await expect(option).toBeFocused();
}

interface Sample {
  readonly t: number;
  readonly options: number | null;
  readonly answer: number | null;
  readonly scrollY: number;
  readonly pane: number | null;
  readonly asked: string;
  readonly original: boolean;
  readonly badge: string | null;
}

declare global {
  interface Window {
    __placeSamples?: Sample[];
  }
}

function startSampler(page: Page, frameSelector: string): Promise<void> {
  return page.evaluate((selector) => {
    const samples: Sample[] = [];
    window.__placeSamples = samples;
    const topOf = (element: Element | null | undefined) =>
      element == null ? null : Math.round(element.getBoundingClientRect().top * 10) / 10;
    const sample = (t: number) => {
      const frame = document.querySelector(selector);
      const card = frame?.querySelector("[data-ask-card]");
      const options = [...(card?.querySelectorAll("fieldset") ?? [])].find(
        (set) => set.querySelector("[data-ask-option]") !== null
      );
      const slot = frame?.querySelector("[data-dispatch-ask-question] [data-ask-question]");
      const slotText = slot?.textContent?.trim() ?? "";
      const pane = document.querySelector('[data-testid="inbox-pane-scroller"]');
      samples.push({
        answer: topOf(card?.querySelector("[data-ask-answer]")),
        asked:
          slotText !== ""
            ? slotText
            : (card?.querySelector("[data-ask-question]")?.textContent?.trim() ?? ""),
        badge: frame?.querySelector("[data-ask-rewrite]")?.textContent ?? null,
        options: topOf(options),
        original: frame?.hasAttribute("data-ask-original") ?? false,
        pane: pane === null ? null : pane.scrollTop,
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
  }, frameSelector);
}

async function samplesOf(page: Page): Promise<Sample[]> {
  const samples = await page.evaluate(() => window.__placeSamples ?? []);
  expect(samples.length, "the sampler recorded frames").toBeGreaterThan(30);
  return samples;
}

type Measure = "options" | "answer" | "scrollY" | "pane";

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

async function pressRewrite(page: Page, askId: string): Promise<void> {
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${askId}/rewrites`
  );
  await page.keyboard.press("r");
  expect((await answered).status()).toBe(202);
}

const ALL: readonly Measure[] = ["options", "answer", "scrollY", "pane"];
const CARD: readonly Measure[] = ["options", "answer"];

for (const place of ["document page", "reading pane"] as const) {
  // SLOW(>=2s): the stand-in holds the rewrite 1 s and writes it in 50 ms pieces, and the row
  // samples every frame from the press until a second after the rewrite applies.
  test(`a decision block's question keeps its place through a Rewrite on the ${place}`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedBlock();
    const question = await recordedBody(seeded.askId);
    expect(question.length, "the seeded question is about 1,100 characters").toBeGreaterThan(1_000);
    const reply = rewritten(question);
    expect(reply.length, "the rewrite is longer than the question").toBeGreaterThan(1_200);
    await setModelRules([
      rewriteRule(await keptRewrite(seeded.askId, rewritten), { chunkMs: 50, delayMs: 1_000 }),
    ]);
    const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
    try {
      const page = await alice.newPage();
      const opened = await openPlace(page, place, seeded);
      await placeBeforePress(page, opened);
      await startSampler(page, opened.frameSelector);
      await pressRewrite(page, seeded.askId);
      await expect(badgeOf(opened.frame)).toHaveText("Rewritten", { timeout: 30_000 });
      await page.waitForTimeout(AFTER_END_MS + 200);

      const samples = await samplesOf(page);
      const applied = samples.findIndex((sample) => sample.badge === "Rewritten");
      expect(applied, "a frame drew the Rewritten badge").toBeGreaterThan(0);
      const last = lastIndexBy(samples, (samples[applied]?.t ?? 0) + AFTER_END_MS);
      const largest = noted("largest one-frame move", largestMove(samples, 1, last, ALL));
      expect(
        Math.abs(largest.px),
        `the largest one-frame move is ${largest.px} px of ${largest.measure}, ${largest.at} ms after sampling began`
      ).toBeLessThanOrEqual(STEP_PX);
      const firstWords = firstWordsAt(samples);
      const handBack = handBackAt(samples, firstWords);
      for (const [name, index] of [
        ["the first draft words", firstWords],
        ["the block's own text coming back", handBack],
      ] as const) {
        const move = noted(`move in the frame of ${name}`, largestMove(samples, index, index, ALL));
        expect(
          Math.abs(move.px),
          `the frame of ${name} moves ${move.measure} by ${move.px} px`
        ).toBeLessThanOrEqual(STILL_PX);
      }

      const block = opened.frame.locator("[data-proof-block-content]");
      for (const paragraph of REWRITTEN_PARAGRAPHS) await expect(block).toContainText(paragraph);
      await expect(badgeOf(opened.frame)).toHaveText("Rewritten");
      expect((await getArtifactText(seeded.artifactId)).markdown).toContain(
        REWRITTEN_PARAGRAPHS[1]
      );
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): the stand-in writes a rewrite in 50 ms pieces that Dispatch then refuses for its
// changed option label, and the row samples every frame until a second after the refusal.
test("a decision block's question keeps its place when a streamed Rewrite is refused", async ({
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
    const opened = await openPlace(page, "document page", seeded);
    await placeBeforePress(page, opened);
    await startSampler(page, opened.frameSelector);
    await pressRewrite(page, seeded.askId);
    await expect(badgeOf(opened.frame)).toHaveText("Rewrite failed", { timeout: 30_000 });
    await page.waitForTimeout(AFTER_END_MS + 200);

    const samples = await samplesOf(page);
    const failed = samples.findIndex((sample) => sample.badge === "Rewrite failed");
    expect(failed, "a frame drew the Rewrite failed badge").toBeGreaterThan(0);
    const last = lastIndexBy(samples, (samples[failed]?.t ?? 0) + AFTER_END_MS);
    const firstWords = firstWordsAt(samples);
    const largest = noted("largest one-frame move", largestMove(samples, firstWords, last, CARD));
    expect(
      Math.abs(largest.px),
      `the largest one-frame move is ${largest.px} px of ${largest.measure}, ${largest.at} ms after sampling began`
    ).toBeLessThanOrEqual(STEP_PX);

    const block = opened.frame.locator("[data-proof-block-content]");
    for (const paragraph of PARAGRAPHS) await expect(block).toContainText(paragraph);
    await expect(opened.frame).not.toHaveAttribute("data-ask-original", "");
    expect((await getArtifactText(seeded.artifactId)).markdown).toBe(before.markdown);
  } finally {
    await alice.close();
  }
});
