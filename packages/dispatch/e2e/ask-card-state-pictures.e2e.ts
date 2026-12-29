/** @stack real Each state is the server's own: a rewrite the stand-in model holds, the rewrite it
 *  then lands, a rewrite the server refuses, and the reader's answer still out. The run takes a
 *  picture of the card and of its head in every state at 1280 and 390 px, attaches each one, and
 *  reads them against each other: the head's picture keeps its size and the head its place, the
 *  card's picture keeps its size, and the question, the words of the question and the first
 *  option keep their place. */

import { readFileSync } from "node:fs";

import {
  badgeOf,
  type Hand,
  instructed,
  keptRewrite,
  openSurface,
  rewriteRule,
  type Seeded,
  seedProject,
  seedSurface,
  withKept,
} from "./ask-card";
import type { FakeModelRule } from "./fake-model";
import { releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { headBand } from "./head-note";
import { isPhone } from "./reading-pane";
import { expect, type Locator, type Page, type Route, test } from "./test";

const WIDTHS = [1280, 390] as const;

const KEEP = "Keep the term lease mirror.";
const RELABEL = "Rename the options.";

interface Picture {
  readonly name: string;
  readonly width: number;
  readonly height: number;
}

interface Box {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

interface Drawn {
  readonly state: string;
  readonly wording: string;
  readonly card: Picture;
  readonly head: Picture;
  readonly headBox: Box;
  readonly question: Box;
  readonly words: Box;
  readonly option: Box;
}

async function take(name: string, shoot: (file: string) => Promise<unknown>): Promise<Picture> {
  const file = test.info().outputPath(`${name}.png`);
  await shoot(file);
  await test.info().attach(name, { contentType: "image/png", path: file });
  const png = readFileSync(file);
  return {
    height: png.readUInt32BE(20),
    name,
    width: png.readUInt32BE(16),
  };
}

async function boxOf(target: Locator, what: string): Promise<Box> {
  const box = await target.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  return {
    height: Math.round(box.height),
    width: Math.round(box.width),
    x: Math.round(box.x),
    y: Math.round(box.y),
  };
}

function inside(box: Box, card: Box): Box {
  return { height: box.height, width: box.width, x: box.x - card.x, y: box.y - card.y };
}

/** The head band is this card's own: the element carrying `data-ask-card-head` inside it. From
 *  the split width that element lays out as contents and has no box of its own, so the band is
 *  the box its drawn lines take up, which `headBand` reads. */
async function headBoxOf(card: Locator): Promise<Box> {
  const band = await headBand(card);
  return {
    height: Math.round(band.height),
    width: Math.round(band.right - band.left),
    x: Math.round(band.left),
    y: Math.round(band.top),
  };
}

/** Where the question's words themselves start: the box the first drawn line of its text takes
 *  up. The question's own box holds its padding, so a pad planted inside it moves the words and
 *  not the box. */
async function wordsBoxOf(question: Locator): Promise<Box> {
  const drawn = await question.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const line = [...range.getClientRects()].find((rect) => rect.width > 0 && rect.height > 0);
    return line === undefined
      ? null
      : { height: line.height, width: line.width, x: line.left, y: line.top };
  });
  if (drawn === null) throw new Error("the question draws no words");
  return {
    height: Math.round(drawn.height),
    width: Math.round(drawn.width),
    x: Math.round(drawn.x),
    y: Math.round(drawn.y),
  };
}

async function draw(page: Page, hand: Hand, state: string, width: number): Promise<Drawn> {
  const name = `${width}-${state}`;
  const option = hand.card.locator("[data-ask-option]").first();
  const cardBox = await boxOf(hand.card, "the card");
  const headBox = await headBoxOf(hand.card);
  return {
    card: await take(name, (file) =>
      hand.card.screenshot({ animations: "disabled", caret: "hide", path: file, scale: "css" })
    ),
    head: await take(`${name}-head`, (file) =>
      page.screenshot({ animations: "disabled", caret: "hide", clip: headBox, path: file })
    ),
    headBox: inside(headBox, cardBox),
    option: inside(await boxOf(option, "the first option"), cardBox),
    question: inside(await boxOf(hand.question, "the question"), cardBox),
    state,
    wording: `${(await hand.question.textContent()) ?? ""}|${await hand.frame
      .locator("[data-ask-rewrite-rule]:visible")
      .count()}`,
    words: inside(await wordsBoxOf(hand.question), cardBox),
  };
}

async function rules(seeded: Seeded): Promise<FakeModelRule[]> {
  const kept = await keptRewrite(seeded.askId);
  const relabelled = JSON.parse(kept) as { options: { label: string }[] };
  const [first, ...rest] = relabelled.options;
  return [
    rewriteRule(withKept(kept), { contains: instructed(KEEP), held: true }),
    rewriteRule(
      withKept(
        JSON.stringify({ ...relabelled, options: [{ ...first, label: "Go first" }, ...rest] })
      ),
      { contains: instructed(RELABEL) }
    ),
  ];
}

async function instruct(page: Page, hand: Hand, instructions: string): Promise<void> {
  await hand.grab();
  await page.keyboard.press("Shift+R");
  const field = hand.frame.locator("[data-rewrite-instructions-field]");
  await expect(field).toBeFocused();
  await field.fill(instructions);
  await page.keyboard.press("Enter");
}

interface HeldAnswer {
  readonly out: () => boolean;
  readonly release: () => Promise<void>;
}

async function holdTheAnswer(page: Page, askId: string): Promise<HeldAnswer> {
  const path = `**/api/v1/asks/${askId}/answer`;
  let held: Route | undefined;
  await page.route(path, (route) => {
    held = route;
  });
  return {
    out: () => held !== undefined,
    release: async () => {
      await page.unroute(path);
      // Playwright hands an outstanding route on when the route is removed, so the abort is the
      // one this run still owes and may already be answered.
      await held?.abort().catch(() => undefined);
    },
  };
}

function sameSize(drawn: readonly Drawn[], read: (one: Drawn) => Picture): void {
  const [first, ...rest] = drawn;
  if (first === undefined) throw new Error("no state was drawn");
  for (const one of rest) {
    expect(
      { height: read(one).height, width: read(one).width },
      `${read(one).name} is the size of ${read(first).name}`
    ).toEqual({ height: read(first).height, width: read(first).width });
  }
}

for (const width of WIDTHS) {
  // SLOW(>=2s): one seeded ask walked through four states, with a picture of the card and of its
  // head in each.
  test(`the card keeps its head and the place of its question and first option through rewriting, rewritten, failed and a write out at ${width} px`, async ({
    page,
  }) => {
    test.setTimeout(120_000);
    await seedProject();
    const seeded = await seedSurface("reading pane");
    await setModelRules(await rules(seeded));
    await page.setViewportSize({ height: 900, width });
    const hand = await openSurface(
      page,
      "reading pane",
      seeded,
      isPhone(page) ? "phone" : "desktop",
      {
        width,
      }
    );
    const badge = badgeOf(hand.frame);
    const drawn: Drawn[] = [await draw(page, hand, "asked", width)];

    await instruct(page, hand, KEEP);
    await expect(badge).toHaveText("Rewriting…");
    drawn.push(await draw(page, hand, "rewriting", width));

    expect(await releaseModelCalls()).toBeGreaterThan(0);
    await expect(badge).toHaveText("Rewritten", { timeout: 30_000 });
    drawn.push(await draw(page, hand, "rewritten", width));

    await instruct(page, hand, RELABEL);
    await expect(badge).toHaveText("Rewrite failed", { timeout: 30_000 });
    drawn.push(await draw(page, hand, "failed", width));

    const answer = await holdTheAnswer(page, seeded.askId);
    try {
      await hand.card.locator("[data-ask-option]").first().click();
      const send = hand.card.getByRole("button", { exact: true, name: "Answer" });
      if (await send.isVisible()) await send.click();
      await expect.poll(answer.out, { message: "the answer is out" }).toBe(true);
      drawn.push(await draw(page, hand, "write out", width));
    } finally {
      await answer.release();
    }

    expect(drawn.map((one) => one.state)).toEqual([
      "asked",
      "rewriting",
      "rewritten",
      "failed",
      "write out",
    ]);
    sameSize(drawn, (one) => one.head);
    sameSize(drawn, (one) => one.card);
    const [first, ...rest] = drawn;
    if (first === undefined) throw new Error("no state was drawn");
    let compared = 0;
    for (const one of rest) {
      expect(one.headBox, `the head's place in ${one.state}`).toEqual(first.headBox);
      expect(
        { width: one.question.width, x: one.question.x },
        `the question's place in ${one.state}`
      ).toEqual({ width: first.question.width, x: first.question.x });
      expect({ x: one.words.x }, `where the question's words start in ${one.state}`).toEqual({
        x: first.words.x,
      });
      expect(
        { width: one.option.width, x: one.option.x },
        `the first option's place in ${one.state}`
      ).toEqual({ width: first.option.width, x: first.option.x });
    }
    // A state that draws the same words above the question draws them in the same place: the
    // question and the first option do not move while the card's own state changes.
    for (const [at, one] of drawn.entries()) {
      const same = drawn.slice(at + 1).filter((other) => other.wording === one.wording);
      for (const other of same) {
        compared += 1;
        expect(other.question, `the question's box in ${other.state}, not ${one.state}'s`).toEqual(
          one.question
        );
        expect(
          other.words,
          `the box the question's words take up in ${other.state}, not ${one.state}'s`
        ).toEqual(one.words);
        expect(
          other.option,
          `the first option's box in ${other.state}, not ${one.state}'s`
        ).toEqual(one.option);
      }
    }
    expect(compared, "states drawn over the same words, read against each other").toBeGreaterThan(
      0
    );
  });
}
