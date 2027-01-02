/** @stack real Each state is the server's own: a rewrite the stand-in model holds, the rewrite it
 *  then lands, a rewrite the server refuses, and the reader's answer still out. The run takes a
 *  picture of the card and of its head in every state at 1440, 1280, 1024 and 390 px, attaches
 *  each one, and reads them against each other: the head's picture keeps its size and the head
 *  its place, the card's picture keeps its size, and the question, the words of the question and
 *  the first option keep their whole box in every state. */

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

const WIDTHS = [1440, 1280, 1024, 390] as const;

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

async function headBoxOf(card: Locator): Promise<Box> {
  const band = await headBand(card);
  return {
    height: Math.round(band.height),
    width: Math.round(band.right - band.left),
    x: Math.round(band.left),
    y: Math.round(band.top),
  };
}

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
  readonly sent: () => number;
}

async function holdTheAnswer(page: Page, askId: string): Promise<HeldAnswer> {
  const path = `**/api/v1/asks/${askId}/answer`;
  let held: Route | undefined;
  let sent = 0;
  await page.route(path, (route) => {
    sent += 1;
    held = route;
  });
  return {
    out: () => held !== undefined,
    release: async () => {
      await page.unroute(path);
      await held?.abort().catch(() => undefined);
    },
    sent: () => sent,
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
  // SLOW(>=2s): one seeded ask walked through four states, each with two pictures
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

    await expect
      .poll(releaseModelCalls, { message: "the held rewrite reaches the stand-in model" })
      .toBeGreaterThan(0);
    await expect(badge).toHaveText("Rewritten", { timeout: 30_000 });
    drawn.push(await draw(page, hand, "rewritten", width));

    await instruct(page, hand, RELABEL);
    await expect(badge).toHaveText("Rewrite failed", { timeout: 30_000 });
    drawn.push(await draw(page, hand, "failed", width));

    const answer = await holdTheAnswer(page, seeded.askId);
    try {
      await hand.card.locator("[data-ask-option]").first().click();
      const send = hand.card.getByRole("button", { exact: true, name: "Answer" });
      const heldLine = page.locator("[data-held-press]");
      await send.click();
      await expect
        .poll(async () => answer.out() || (await heldLine.isVisible()), {
          message: "the first press on Answer is sent, or says why it is not",
        })
        .toBe(true);
      if (!answer.out()) {
        await expect(heldLine).toHaveText(
          "Not sent: the question was edited just as you pressed. Press again to send."
        );
        await expect
          .poll(
            async () => {
              if (!answer.out()) await send.click();
              return answer.out();
            },
            { message: "the answer is out", timeout: 3_000 }
          )
          .toBe(true);
      }
      drawn.push(await draw(page, hand, "write out", width));
      expect(answer.sent(), "the answer went out once").toBe(1);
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
    for (const one of rest) {
      expect(one.headBox, `the head's place in ${one.state}`).toEqual(first.headBox);
      expect(one.question, `the question's box in ${one.state}`).toEqual(first.question);
      expect(one.words, `the box the question's words take up in ${one.state}`).toEqual(
        first.words
      );
      expect(one.option, `the first option's box in ${one.state}`).toEqual(first.option);
    }
  });
}
