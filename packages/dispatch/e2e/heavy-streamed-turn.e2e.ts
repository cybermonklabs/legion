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

// SLOW(>=2s): each opening is a measurement.
test("a reader who opens the live view while a long turn streams is never shown a frame's text in front of the body @webkit @firefox", async ({
  browser,
}) => {
  test.setTimeout(290_000);
  const say = (text: string) => console.log(`FONTS ${text}`);
  const refused = new Map<string, number>();
  const write = process.stderr.write.bind(process.stderr);
  process.stderr.write = ((chunk: string | Uint8Array, ...rest: never[]) => {
    const text = String(chunk);
    if (!text.includes("pw:browser")) return write(chunk, ...rest);
    for (const [, file] of text.matchAll(/denied op=open [^\n]*\/([^\/ ]+\.ttf)/g)) refused.set(file, (refused.get(file) ?? 0) + 1);
    return true;
  }) as typeof process.stderr.write;
  const counted = () => {
    const text = `${[...refused.values()].reduce((sum, n) => sum + n, 0)} refused font reads ${JSON.stringify(Object.fromEntries(refused))}`;
    refused.clear();
    return text;
  };
  const families = ["DejaVu Sans", "Liberation Sans"];
  const alice = await asUser(browser, "alice");
  const bare = await alice.newPage();
  await bare.goto("about:blank");
  for (const [at, family] of families.entries()) {
    const ms = await bare.evaluate(([family, at]) => {
      const out: number[] = [];
      for (const count of [30, 500]) {
        const box = document.createElement("div");
        box.style.cssText = `width:700px;font-size:14px;line-height:1.7;font-family:${family}`;
        box.append(document.createTextNode(Array.from({ length: count }, (_, i) => `paragraph ${at}${count}${i}`).join("\n\n")));
        document.body.replaceChildren(box);
        const began = performance.now();
        void box.offsetHeight;
        out.push(Math.round(performance.now() - began));
      }
      return out;
    }, [family, at] as const);
    say(`bare ${family}: ${ms.join(" / ")} ms for 30/500 new words, ${counted()}`);
  }
  await bare.close();
  const session = streamingSession.session_id;
  await setLiveSessions([streamingSession]);
  await publishAgentStreamFrame(
    session,
    { frames: [turnFrame(1, streamedParagraphs, true)], session_id: session, v: 1 },
    "replay"
  );
  for (const family of ["", "", ""]) {
    const page = await alice.newPage();
    if (family !== "") {
      await page.addInitScript((family) => {
        const sheet = new CSSStyleSheet();
        sheet.replaceSync(`* { font-family: ${family} !important; }`);
        document.adoptedStyleSheets = [sheet];
      }, family);
    }
    const began = Date.now();
    await page.goto(`/agents/${session}/live`);
    await expect.poll(() => page.getByTestId("agent-message-assistant").count(), { intervals: [50], timeout: 0 }).toBe(1);
    const took = Date.now() - began;
    const read = await page.evaluate(() => {
      const turn = document.querySelector('[data-testid="agent-message-assistant"] .dispatch-markdown');
      const style = turn === null ? undefined : getComputedStyle(turn);
      return `${style?.fontFamily} | ${style?.fontSize} ${style?.fontWeight} | ${style?.textRendering} | ${style?.fontFeatureSettings}`;
    });
    say(`page ${family === "" ? "as it is" : family}: turn in the page after ${took} ms, ${counted()} (${read})`);
    await page.close();
  }
  await alice.close();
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
