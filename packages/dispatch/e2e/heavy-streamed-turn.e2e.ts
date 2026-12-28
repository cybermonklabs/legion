/** @stack real a long turn streaming over the live relay */
import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { expectSettled, looseTextLength, markdownBody } from "./heavy-bodies-page";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

declare global {
  interface Window {
    __heavyStreamPartBuilt?: number;
    __heavyStreamSamples?: StreamSample[];
    __heavyStreamTurnEnded?: () => void;
  }
}

function probed(variable: string, shipped: number): number {
  const given = process.env[variable];
  if (given === undefined || given === "") {
    return shipped;
  }
  const value = Number(given);
  if (!Number.isInteger(value) || value <= 0) {
    throw new Error(
      `${variable} must be a positive whole number of its own unit, not ${JSON.stringify(given)}`
    );
  }
  return value;
}

const streamedParagraphs = probed("DISPATCH_STREAM_PROBE_PARAGRAPHS", 4_000);
const streamedFrames = 60;
const streamedFrameGapMs = probed("DISPATCH_STREAM_PROBE_FRAME_MS", 80);
const wholeTurnParagraphs = streamedParagraphs + streamedFrames + 1;

const looseTextIsAFrame = 100;

const streamingSession: FakeSession = {
  capabilities: ["steer"],
  dir: "/workspaces/streaming",
  machine_id: "streaming-host",
  roles: [],
  session_id: "019a1c07-6d4b-7e80-bf39-4a1b5c8d9e07",
  title: "A session mid-turn",
};

interface StreamSample {
  readonly at: number;
  readonly blocks: number;
  readonly grew: boolean;
  readonly paintedFrom: number;
  readonly raw: number;
  readonly streaming: boolean;
}

function streamedBody(count: number): string {
  return Array.from({ length: count }, (_, index) => `paragraph ${index}`).join("\n\n");
}

function turnFrame(seq: number, paragraphs: number, streaming: boolean): Record<string, unknown> {
  return {
    kind: "message",
    message: {
      at: 1_000,
      id: "a-turn-a-reader-opened-while-it-streamed",
      parts: [{ text: streamedBody(paragraphs), type: "text" }],
      role: "assistant",
      streaming,
    },
    seq,
    v: 1,
  };
}

async function recordTheStreamedTurn(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const samples: StreamSample[] = [];
    let streaming = true;
    window.__heavyStreamPartBuilt = 0;
    window.__heavyStreamSamples = samples;
    window.__heavyStreamTurnEnded = () => {
      streaming = false;
    };
    let watched: Element | undefined;
    let held = 0;
    let paintedFrom = 0;
    const take = (records: MutationRecord[]): void => {
      const turns = document.querySelectorAll('[data-testid="agent-message-assistant"]');
      const body = turns[turns.length - 1]?.querySelector(".dispatch-markdown") ?? null;
      if (body === null) {
        return;
      }
      if (body !== watched) {
        watched = body;
        held = 0;
        paintedFrom = 0;
      }
      let added = 0;
      let removed = 0;
      for (const record of records) {
        if (record.target !== body) {
          continue;
        }
        added += record.addedNodes.length;
        removed += record.removedNodes.length;
      }
      const at = Date.now();
      const grew = added > 0 && removed === 0 && held > 0;
      if (added > 0 && !grew) {
        paintedFrom = at;
      }
      let raw = 0;
      for (const child of body.childNodes) {
        if (child.nodeType === Node.TEXT_NODE) {
          raw += child.textContent?.length ?? 0;
        }
      }
      const blocks = body.querySelectorAll("p, li").length;
      samples.push({ at, blocks, grew, paintedFrom, raw, streaming });
      if (grew && streaming) {
        window.__heavyStreamPartBuilt = (window.__heavyStreamPartBuilt ?? 0) + 1;
      }
      held = blocks;
    };
    new MutationObserver(take).observe(document, {
      characterData: true,
      childList: true,
      subtree: true,
    });
  });
}

function sleepUntil(at: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, Math.max(0, at - Date.now()));
  return promise;
}

async function aPaintOfTheTurnIsPartWayThrough(page: Page): Promise<string> {
  let reached = "";
  await expect
    .poll(
      async () => {
        reached = await page.evaluate(() => {
          if ((window.__heavyStreamPartBuilt ?? 0) > 0) {
            return "a paint of it was part-way through";
          }
          const turns = document.querySelectorAll('[data-testid="agent-message-assistant"]');
          const body = turns[turns.length - 1]?.querySelector(".dispatch-markdown") ?? null;
          const painted = body !== null && body.querySelector("p") !== null;
          if (painted && !body.hasAttribute("data-markdown-pending")) {
            return "it was painted whole, so no paint of it can be caught part-way";
          }
          return "";
        });
        return reached;
      },
      {
        intervals: [16],
        message: "the page never got part-way through a paint of the turn",
        timeout: 0,
      }
    )
    .not.toBe("");
  return reached;
}

// SLOW(>=2s): the stream is the measurement. The row waits for the page to be part-way through
test("a reader who opens the live view while a long turn streams is never shown a frame's text in front of the body @webkit @firefox", async ({
  browser,
}) => {
  test.setTimeout(100_000);

  const session = streamingSession.session_id;
  await setLiveSessions([streamingSession]);
  await publishAgentStreamFrame(
    session,
    { frames: [turnFrame(1, streamedParagraphs, true)], session_id: session, v: 1 },
    "replay"
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await recordTheStreamedTurn(page);
    await page.goto(`/agents/${session}/live`);
    const turns = page.getByTestId("agent-message-assistant");
    await expect
      .poll(() => turns.count(), {
        intervals: [16],
        message: "the turn never reached the page",
        timeout: 0,
      })
      .toBe(1);
    const turn = turns.last();

    const reachedAt = Date.now();
    const reached = await aPaintOfTheTurnIsPartWayThrough(page);
    test.info().annotations.push({
      description: `${reached}, ${Date.now() - reachedAt} ms after the turn was in the page`,
      type: "before the first frame of the stream",
    });

    await new Promise((resolve) => setTimeout(resolve, 500));
    const publishedAt: number[] = [];
    const firstFrameAt = Date.now();
    for (let frame = 0; frame < streamedFrames; frame += 1) {
      await sleepUntil(firstFrameAt + frame * streamedFrameGapMs);
      await publishAgentStreamFrame(
        session,
        turnFrame(frame + 2, streamedParagraphs + frame + 1, true)
      );
      publishedAt.push(Date.now());
    }
    await page.evaluate(() => window.__heavyStreamTurnEnded?.());
    await publishAgentStreamFrame(
      session,
      turnFrame(streamedFrames + 2, wholeTurnParagraphs, false)
    );

    const body = markdownBody(turn);
    await expect
      .poll(
        () =>
          turn.locator('[data-testid="agent-message-running"], [data-markdown-pending]').count(),
        { message: "the page never finished drawing the turn", timeout: 0 }
      )
      .toBe(0);
    await expect(body.locator("p")).toHaveCount(wholeTurnParagraphs);
    await expectSettled(turn);
    expect(
      await looseTextLength(body),
      "the turn ended with text of its own standing beside the body's blocks"
    ).toBe(0);

    const samples = await page.evaluate(() => window.__heavyStreamSamples ?? []);
    const inFront = samples.filter((sample) => sample.blocks > 0 && sample.raw > looseTextIsAFrame);
    const partBuilt = samples.filter(
      (sample) => sample.streaming && sample.grew && sample.blocks <= streamedParagraphs
    );
    const framesInside = partBuilt.filter((sample) =>
      publishedAt.some((at) => at > sample.paintedFrom && at < sample.at)
    );
    test.info().annotations.push({
      description:
        `${samples.length} samples, ${partBuilt.length} of them a batch landing in a part-built ` +
        `body mid-stream, ${framesInside.length} of those with a frame published inside that ` +
        `paint`,
      type: "recorded while the turn streamed",
    });
    const worst = inFront.reduce((held, sample) => (sample.raw > held.raw ? sample : held), {
      at: 0,
      blocks: 0,
      grew: false,
      paintedFrom: 0,
      raw: 0,
      streaming: false,
    } satisfies StreamSample);
    expect(
      inFront.length,
      `the reader saw the frame's raw text in front of a body already holding blocks: ` +
        `${inFront.length} of ${samples.length} recorded samples held both, the widest ` +
        `${worst.raw} characters in front of ${worst.blocks} blocks`
    ).toBe(0);
    expect(
      partBuilt.length,
      `no paint of this turn ran across tasks, so this row measured none of the window it is ` +
        `about: no batch landed in a body already holding blocks in ${samples.length} recorded ` +
        `samples, at ${streamedParagraphs} paragraphs and ${streamedFrameGapMs} ms a frame`
    ).toBeGreaterThan(0);
    expect(
      framesInside.length,
      `no frame was published while a paint was part-way through, so this row measured none of ` +
        `the window it is about: none of ${partBuilt.length} part-built samples in ` +
        `${samples.length} recorded ones followed a frame published into its own paint, at ` +
        `${streamedParagraphs} paragraphs and ${streamedFrameGapMs} ms a frame`
    ).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

const workerChunk = /markdown-parse\.worker[^/]*\.js(\?.*)?$/;

const refusedChunkParagraphs = Math.ceil(markdownWorkerThreshold / "paragraph 0\n\n".length) + 50;

// SLOW(>=2s): with the worker's chunk refused, the turn is parsed and painted on the page's own
test("a long streamed turn still ends formatted when the parse worker's chunk cannot load", async ({
  browser,
}) => {
  const session = streamingSession.session_id;
  await setLiveSessions([streamingSession]);
  await publishAgentStreamFrame(
    session,
    { frames: [turnFrame(1, refusedChunkParagraphs, false)], session_id: session, v: 1 },
    "replay"
  );

  const alice = await asUser(browser, "alice");
  try {
    let asked = false;
    await alice.route(workerChunk, async (route) => {
      asked = true;
      await route.abort();
    });
    const page = await alice.newPage();
    await page.goto(`/agents/${session}/live`);
    const turns = page.getByTestId("agent-message-assistant");
    await expect(turns).toHaveCount(1);
    const turn = turns.last();
    await expect(markdownBody(turn).locator("p")).toHaveCount(refusedChunkParagraphs);
    await expectSettled(turn);
    expect(
      asked,
      "the page never asked for a markdown-parse.worker chunk, so none was refused"
    ).toBe(true);
  } finally {
    await alice.close();
  }
});
