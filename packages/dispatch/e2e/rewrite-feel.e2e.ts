/** @stack real The server runs the rewrite through the stand-in model, writes its draft to the
 *  database and streams it to the page, and the side question goes through the fake Envoy; the row
 *  records what the page draws at each frame and each piece of the stream it reads. */

import { readFileSync, writeFileSync } from "node:fs";

import type { AskOption } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import { createIssue, replyToMessageDelivery } from "./api";
import {
  askNow,
  asTester,
  BLOCK,
  badgeOf,
  DEFINING_PARAGRAPH,
  fixtureQuestion,
  framesTo,
  keptRewrite,
  openSurface,
  PICTURE_LINE,
  PROJECT,
  REWRITE_PROMPT,
  rewriteCalls,
  rewriteRule,
  type Seeded,
  seedProject,
  TESTER,
  tester,
} from "./ask-card";
import { indexedBlockAsk } from "./editor";
import { modelRequests, setModelRules } from "./fake-model-helpers";
import { inboxPane } from "./inbox-pane";
import { type FeelLog, recordFeel } from "./rewrite-feel-page";
import { expect, test } from "./test";
import { asUser } from "./users";

interface Wording {
  readonly body: string;
  readonly options: readonly AskOption[];
}

interface Texts {
  readonly original: Wording;
  readonly first: Wording;
  readonly refined: Wording;
}

const VIEWPORT = { height: 900, width: 1440 };

// Production's model, read from the run's server log and the gateway: its first piece about 7 s
// after the call, then pieces about 50 ms apart.
const FIRST_CALL = { chunkMs: 50, delayMs: 7_000 };
const REFINE_CALL = { chunkMs: 50, delayMs: 7_000 };
const SIDE_ANSWER_AFTER_MS = 20_000;
const CONTROL_AFTER_MS = 15_000;

const SIDE_ANSWER =
  "A giver is the program that hands an agent its rights: the launcher at sign-in, or the parent agent.";

const SURFACES = ["reading pane", "decision block"] as const;

// Production's question has no picture line. With this switch the seeded question leaves the
// fixture's picture out; the replies are made from the recorded question, so they leave it out
// too, as a rewrite that drops a kept picture would be refused.
const NO_PICTURE = process.env.DISPATCH_E2E_REWRITE_FEEL_NO_PICTURE === "1";

function productionTexts(): Texts {
  const path = process.env.DISPATCH_E2E_REWRITE_FEEL_TEXTS;
  if (path === undefined || path === "") {
    throw new Error(
      "DISPATCH_E2E_REWRITE_FEEL_TEXTS names no file: give it the JSON of the texts to rewrite " +
        "(original, first_rewrite, refined and each one's _options)"
    );
  }
  const raw = JSON.parse(readFileSync(path, "utf8")) as Record<string, unknown>;
  const wording = (body: string, options: string): Wording => ({
    body: raw[body] as string,
    options: raw[options] as AskOption[],
  });
  return {
    first: wording("first_rewrite", "first_rewrite_options"),
    original: wording("original", "original_options"),
    refined: wording("refined", "refined_options"),
  };
}

/** A sentence of `text` that no other text holds, which tells the drawn wordings apart. */
function ownSentence(text: string, others: readonly string[]): string {
  const sentence = text
    .split(/(?<=[.?!])\s+/u)
    .find(
      (candidate) => candidate.length > 30 && others.every((other) => !other.includes(candidate))
    );
  if (sentence === undefined) throw new Error(`no sentence of ${JSON.stringify(text)} is its own`);
  return sentence;
}

/** Both surfaces show one decision block's ask: production's question is over the 1,000-character
 *  cap of an ask written through the API, and production's ask was a decision block, which the
 *  Inbox's reading pane shows in its document. */
async function seed(original: Wording): Promise<Seeded> {
  const optionLines = original.options.map((option) => `- ${option.label}: ${option.description}`);
  const spec = [
    `# Flip audit\n\n${DEFINING_PARAGRAPH}\n`,
    `:::ask{#${BLOCK} urgency="high" multiple="false"}`,
    NO_PICTURE
      ? `${fixtureQuestion(original.body).replace(`\n${PICTURE_LINE}`, "")}\n`
      : `${fixtureQuestion(original.body)}\n`,
    ...optionLines,
    ":::\n",
  ].join("\n");
  const issue = await createIssue(
    { assignee: "alice", force: true, project: PROJECT, spec, title: "Flip audit" },
    asTester
  );
  const ask = await indexedBlockAsk(issue.key, BLOCK);
  return { artifactId: issue.primary_artifact_id, askId: ask.id, issueKey: issue.key };
}

async function modelReply(askId: string, from: Wording, to: Wording): Promise<string> {
  const labels = (await askNow(askId)).options?.map((option) => option.label) ?? [];
  expect(labels, "the seeded ask holds the texts' options").toEqual(
    to.options.map((option) => option.label)
  );
  return keptRewrite(
    askId,
    (question) => {
      if (!question.includes(from.body)) {
        throw new Error(
          `the recorded question does not hold the seeded text: ${JSON.stringify(question)}`
        );
      }
      if (NO_PICTURE && question.includes(PICTURE_LINE)) {
        throw new Error(
          `the recorded question holds the picture line: ${JSON.stringify(question)}`
        );
      }
      return question.replace(from.body, () => to.body);
    },
    (option) => to.options.find((wanted) => wanted.label === option.label)?.description
  );
}

async function sideQuestions(): Promise<string[]> {
  return (await framesTo(TESTER.session_id))
    .filter((frame) => frame.actor.kind === "system")
    .map((frame) => frame.id);
}

function fromPress(log: FeelLog, wallMs: number | undefined): number | null {
  if (wallMs === undefined || log.press === null) return null;
  return wallMs - log.timeOrigin - log.press;
}

/** Each page time of the log, made relative to the press, which is the log's zero. */
function pressZeroed(log: FeelLog): Record<string, unknown> {
  const press = log.press ?? 0;
  const at = (value: unknown) => (typeof value === "number" ? value - press : value);
  const zeroed = (entries: readonly Record<string, unknown>[], keys: readonly string[]) =>
    entries.map((entry) =>
      Object.fromEntries(
        Object.entries(entry).map(([key, value]) => [key, keys.includes(key) ? at(value) : value])
      )
    );
  return {
    flash: log.flash === null ? null : zeroed([log.flash], ["on", "off"])[0],
    frames: zeroed(log.frames, ["t"]),
    loafs: zeroed(log.loafs, ["t", "renderStart", "styleAndLayoutStart"]),
    longFrames: zeroed(log.longFrames, ["t"]),
    marks: zeroed(log.marks, ["t"]),
    layouts: zeroed(log.layouts, ["t"]),
    paints: zeroed(log.paints, ["t", "render", "load", "taggedAt"]),
    controls: zeroed(log.controls, ["at"]),
    shifts: zeroed(log.shifts, ["t"]),
    streams: log.streams.map((stream) => ({
      ...zeroed([stream], ["startedAt", "headersAt", "endedAt"])[0],
      pieces: zeroed(stream.pieces as Record<string, unknown>[], ["t"]),
    })),
  };
}

for (const surface of SURFACES) {
  // SLOW(>=2s): production's timing: the model's first piece 7 s after each call, the side
  // question answered 20 s after the first rewrite settles, and the video of all of it.
  test(`rewrite feel on the ${surface}: the video, the page's frames and the draft stream of one press`, async ({
    browser,
  }, testInfo) => {
    test.setTimeout(300_000);
    const texts = productionTexts();
    const slug = surface.replace(/\s+/gu, "-");
    const firstShown = ownSentence(texts.first.body, [texts.original.body, texts.refined.body]);
    const refinedShown = ownSentence(texts.refined.body, [texts.original.body, texts.first.body]);
    const originalShown = ownSentence(texts.original.body, [texts.first.body, texts.refined.body]);

    await seedProject();
    const seeded = await seed(texts.original);
    await setLiveSessions([TESTER]);
    await setModelRules([
      rewriteRule(await modelReply(seeded.askId, texts.original, texts.refined), {
        ...REFINE_CALL,
        contains: SIDE_ANSWER,
      }),
      rewriteRule(await modelReply(seeded.askId, texts.original, texts.first), {
        ...FIRST_CALL,
        contains: REWRITE_PROMPT,
      }),
    ]);

    const context = await asUser(browser, "alice", {
      recordVideo: { dir: testInfo.outputPath("video"), size: VIEWPORT },
      viewport: VIEWPORT,
    });
    await context.addInitScript(recordFeel);
    const page = await context.newPage();
    const videoStartedAt = Date.now();
    const video = page.video();
    const wall: Record<string, number> = {};
    try {
      const hand = await openSurface(page, surface, seeded);
      const region = surface === "reading pane" ? inboxPane(page) : hand.frame;
      await expect(region).toContainText(originalShown);
      const option = hand.card.locator("[data-ask-option]").first();
      await option.focus();
      await expect(option).toBeFocused();
      await page.evaluate(
        (card) => window.__feel?.start(card),
        `[data-ask-card="${seeded.askId}"]`
      );
      await page.waitForTimeout(1_000);

      const posted = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/asks/${seeded.askId}/rewrites`
      );
      await page.keyboard.press("r");
      expect((await posted).status()).toBe(202);
      wall.posted = Date.now();

      await expect(badgeOf(region)).toHaveText("Rewritten", { timeout: 40_000 });
      wall.rewrittenSeen = Date.now();
      await expect(region).toContainText(firstShown);
      await expect.poll(sideQuestions, { timeout: 20_000 }).toHaveLength(1);
      const [question] = await sideQuestions();
      wall.sideQuestionSeen = Date.now();
      // A square drawn while nothing else changes shows whether the page still paints then.
      await page.waitForTimeout(Math.max(0, wall.rewrittenSeen + CONTROL_AFTER_MS - Date.now()));
      wall.controlMarked = Date.now();
      await page.evaluate(() => window.__feel?.mark("control"));
      await page.waitForTimeout(
        Math.max(0, wall.rewrittenSeen + SIDE_ANSWER_AFTER_MS - Date.now())
      );
      wall.sideAnswered = Date.now();
      await replyToMessageDelivery(question ?? "", { attempt: 1, body: SIDE_ANSWER }, tester);
      await expect(region).toContainText(refinedShown, { timeout: 60_000 });
      wall.refinedSeen = Date.now();
      await page.waitForTimeout(3_000);

      const calls = await rewriteCalls();
      expect(calls, "one call for the rewrite and one for its refine").toHaveLength(2);
      expect(calls[0]?.text).not.toContain(SIDE_ANSWER);
      expect(calls[1]?.text).toContain(SIDE_ANSWER);
      const log = await page.evaluate(() => window.__feel?.read());
      if (log === undefined) throw new Error("the page holds no frame log");
      expect(log.press, "the log saw the press").not.toBeNull();
      expect(log.streams.length, "the page read the draft stream").toBeGreaterThan(0);

      const requests = (await modelRequests()).filter((request) =>
        request.text.includes(REWRITE_PROMPT)
      );
      const zeroed = pressZeroed(log);
      writeFileSync(testInfo.outputPath(`frames-${slug}.json`), JSON.stringify(zeroed.frames));
      writeFileSync(testInfo.outputPath(`stream-${slug}.json`), JSON.stringify(zeroed.streams));
      writeFileSync(
        testInfo.outputPath(`run-${slug}.json`),
        JSON.stringify(
          {
            askId: seeded.askId,
            calls: {
              first: FIRST_CALL,
              refine: REFINE_CALL,
              sideAnswerAfterMs: SIDE_ANSWER_AFTER_MS,
            },
            commit: process.env.DISPATCH_E2E_REWRITE_FEEL_COMMIT ?? null,
            controls: zeroed.controls,
            flash: zeroed.flash,
            layouts: zeroed.layouts,
            loafs: zeroed.loafs,
            longFrames: zeroed.longFrames,
            marks: zeroed.marks,
            model: requests.map((request) => ({
              answered: fromPress(log, request.answeredAt),
              firstPiece: fromPress(log, request.firstPieceAt),
              received: fromPress(log, request.receivedAt),
              refine: request.text.includes(SIDE_ANSWER),
              stream: request.stream,
            })),
            node: Object.fromEntries(
              Object.entries(wall).map(([key, value]) => [key, fromPress(log, value)])
            ),
            noPicture: NO_PICTURE,
            press: log.press,
            scroller: log.scroller,
            shifts: zeroed.shifts,
            surface,
            timeOrigin: log.timeOrigin,
            videoStartedAt,
            viewport: VIEWPORT,
            wordings: { first: firstShown, original: originalShown, refined: refinedShown },
          },
          null,
          1
        )
      );
    } finally {
      await context.close();
      await video?.saveAs(testInfo.outputPath(`rewrite-${slug}.webm`));
    }
  });
}
