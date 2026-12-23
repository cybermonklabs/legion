/** A turn of the agent live view far from the reader, in its held form: a page of earlier turns
 *  that lands whole, a held call and a held turn's words at a phone's width and past their
 *  estimate, and the reader's line kept as a fling or a jump brings held turns near.
 *  @stack real each row replays a session's turns into an open live view over the relay, and one
 *  loads pages of earlier turns through the history route */
import { AGENT_STREAM_TRANSCRIPT_SEQ } from "@legion/contracts";
import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import {
  type Landed,
  LOADS,
  landEarlierPage,
  landingAnswers,
  type MessageFrame,
  messageFrame,
  partWord,
  sessionOf,
} from "./agent-reasoning-landing";
import { setLiveSessions } from "./agents";
import { publishAgentStreamFrame, publishAgentStreamHistory } from "./api";
import { expectSettledNear } from "./held-turns";
import { frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";

// SLOW(>=2s): a replay of 200 messages and a page of 200 more near the stream's byte limit, the
// page loaded and landed ten times, each landing read frame by frame until its near turns are
// drawn in full, a find and a read of the accessibility tree.
test("a page of 200 earlier turns lands in one frame, the ninth smallest of ten loads within 200 ms of its read in Chromium, each turn holding all its words, the turn at the top of the screen keeps its place within a line as the page lands and its near turns are drawn in full, and the browser's find and the accessibility tree reach a word only a held turn holds @webkit", async ({
  browserName,
  page,
}) => {
  test.setTimeout(300_000);
  const id = "01a0e0c1-0000-7000-8000-0000000a0e0c";
  const at = Date.parse("2026-12-22T12:00:00Z");
  const earlier = landingAnswers(1, 200);
  const replayed = landingAnswers(201, 200);
  for (const { reasoning } of [...earlier, ...replayed]) {
    expect(reasoning.length).toBeLessThan(markdownWorkerThreshold);
  }
  const frameOf = ({ answer, reasoning, turn }: (typeof earlier)[number], index: number) =>
    messageFrame(index + 1, "assistant", turn, at + index * 20_000, [
      { text: reasoning, type: "reasoning" },
      { text: answer, type: "text" },
    ]);
  const cursor = `before ${replayed[0].turn}`;
  await setLiveSessions([sessionOf("Oh My Pi", id)]);
  await publishAgentStreamHistory(
    id,
    cursor,
    earlier.map((answer, index) => ({
      ...frameOf(answer, index),
      seq: AGENT_STREAM_TRANSCRIPT_SEQ,
    }))
  );
  await publishAgentStreamFrame(
    id,
    {
      earlier: cursor,
      frames: replayed.map((answer, index) => frameOf(answer, 200 + index)),
      session_id: id,
      v: 1,
    },
    "replay"
  );
  const view = frontLiveView(page);
  const readings: Landed[] = [];
  for (let load = 0; load < LOADS; load++) {
    const landed = await landEarlierPage(page, id, cursor, earlier, replayed[199].turn);
    console.log(
      `c-reasoning-kept (6) load ${load + 1}: ${JSON.stringify({ ...landed, texts: undefined, moves: undefined })}`
    );
    readings.push(landed);
  }
  const times = readings.map(({ landedIn }) => landedIn).sort((left, right) => left - right);
  await test.info().attach("c-reasoning-kept (6)", {
    body: JSON.stringify({ ninthSmallest: times[8], times }, null, 2),
    contentType: "application/json",
  });

  const words = (text: string) => [...new Set(text.split(/[^A-Za-z0-9]+/))].filter(Boolean);
  for (const [load, reading] of readings.entries()) {
    expect(reading.allAtOnce, `load ${load + 1}: every turn of the page lands in one change`).toBe(
      true
    );
    const missing = earlier.flatMap(({ answer, reasoning, turn }, index) => {
      const text = reading.texts?.[index] ?? "";
      const lost = words(`${reasoning}\n${answer}`).filter((word) => !text.includes(word));
      return lost.length === 0 ? [] : [{ lost: lost.slice(0, 5), turn }];
    });
    expect(missing, `load ${load + 1}: each turn of the page holds all its words`).toEqual([]);
    expect(
      reading.farthest,
      `load ${load + 1}: px the top turn moved, against one line`
    ).toBeLessThanOrEqual(reading.line);
  }
  // The bound is c-reasoning-kept (6)'s, read in one browser; WebKit's times are attached for
  // the record. Soft, so a slow load still leaves the place, the replay and the find checked.
  if (browserName === "chromium") {
    expect
      .soft(
        times[8],
        "the ninth smallest of the loads' ms from the history read's responseEnd to the page's frame"
      )
      .toBeLessThanOrEqual(200);
  }
  for (const { turn } of replayed) {
    await expect(view.locator(`[data-message-id="${turn}"]`)).toHaveCount(1);
  }

  // The browser's find from the top of the document, as a reader's find in the page starts.
  const found = await page.evaluate((word) => {
    getSelection()?.removeAllRanges();
    const hit = (window as Window & { find?: (text: string) => boolean }).find?.(word);
    const anchor = getSelection()?.anchorNode ?? null;
    const turn = (anchor instanceof Element ? anchor : anchor?.parentElement)?.closest(
      "[data-message-id]"
    );
    return {
      found: hit === true,
      held: turn?.hasAttribute("data-turn-held") ?? false,
      turn: turn?.getAttribute("data-message-id") ?? null,
    };
  }, partWord(1));
  expect(found, "find reaches the word of a turn still held").toEqual({
    found: true,
    held: true,
    turn: earlier[0].turn,
  });
  const heldTurn = view.locator(`[data-message-id="${earlier[0].turn}"][data-turn-held]`);
  expect(
    await heldTurn.ariaSnapshot(),
    "the accessibility tree holds the word of a turn still held"
  ).toContain(partWord(1));
});

/** `count` short answers after `at`, enough that what comes before them is held far from the
 *  reader at the live end. */
function laterAnswers(count: number, from: number, at: number): MessageFrame[] {
  return Array.from({ length: count }, (_, index) =>
    messageFrame(from + index, "assistant", `a-later-${index}`, at + (index + 1) * 60_000, [
      { text: `Answer ${index}.`, type: "text" },
    ])
  );
}

/** Opens a live view on `frames` at the page's viewport, and answers it once its newest turn is
 *  drawn. */
async function openFrames(page: Page, id: string, frames: MessageFrame[]): Promise<Locator> {
  await setLiveSessions([sessionOf("Oh My Pi", id)]);
  await publishAgentStreamFrame(id, { frames, session_id: id, v: 1 }, "replay");
  await page.goto(`/agents/${id}/live`);
  const view = frontLiveView(page);
  const newest = frames.at(-1);
  if (newest === undefined) throw new Error("no frame to open");
  await expect(view.locator(`[data-message-id="${newest.message.id}"]`)).toBeVisible();
  return view;
}

/** Puts the document's selection around `turn`'s words, as a find's match does, and waits two
 *  frames: a turn holding the selection is laid out as on screen (`content-visibility: auto`) and
 *  stays in its held form while it does. */
async function selectIn(turn: Locator): Promise<void> {
  await turn.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    getSelection()?.removeAllRanges();
    getSelection()?.addRange(range);
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
}

test("a held call stays one line at a phone's width, cut to the line, and the turn it stands in shows its last line", async ({
  page,
}) => {
  await page.setViewportSize({ height: 844, width: 390 });
  const at = Date.parse("2026-12-23T08:00:00Z");
  const view = await openFrames(page, "01a0e0c1-0000-7000-8000-0000000a0e10", [
    messageFrame(1, "assistant", "a-call", at, [
      { text: "Running the rows.", type: "text" },
      {
        argsText: "{}",
        kind: "execute",
        status: "completed",
        title: "bun test packages/dispatch/web/src/features/agent-view/held-text.test.ts",
        toolCallId: "call-1",
        toolName: "bash",
        type: "tool-call",
      },
      { text: "The last line of the turn.", type: "text" },
    ]),
    ...laterAnswers(120, 2, at),
  ]);
  const held = view.locator('[data-message-id="a-call"][data-turn-held]');
  await expect(held).toBeAttached();
  await selectIn(held);
  const read = await held.evaluate((turn) => {
    const call = [...turn.querySelectorAll("p")].find((line) =>
      line.textContent?.startsWith("Run ·")
    );
    const last = [...turn.querySelectorAll("[data-markdown-pending]")].at(-1);
    if (call === undefined || last === undefined) throw new Error("the held turn draws no call");
    return {
      callHeight: call.getBoundingClientRect().height,
      held: turn.hasAttribute("data-turn-held"),
      lastBottom: last.getBoundingClientRect().bottom,
      line: Number.parseFloat(getComputedStyle(call).lineHeight),
      turnBottom: turn.getBoundingClientRect().bottom,
    };
  });
  console.log(`held call line at 390 px: ${JSON.stringify(read)}`);
  expect(read.held).toBe(true);
  expect(read.callHeight, "the call's line, against one line").toBeLessThanOrEqual(read.line * 1.5);
  expect(read.lastBottom, "the turn's last line, against the turn's bottom").toBeLessThanOrEqual(
    read.turnBottom + 0.5
  );
});

test("a held turn whose words take more lines than its estimate shows every line: its box is at least as tall as what it holds", async ({
  page,
}) => {
  const at = Date.parse("2026-12-23T09:00:00Z");
  // Wide glyphs, which the estimate counts at Latin text's width.
  const wide = "宽字形的长文本".repeat(80);
  const view = await openFrames(page, "01a0e0c1-0000-7000-8000-0000000a0e11", [
    messageFrame(1, "user", "u-wide", at, [{ text: wide, type: "text" }]),
    ...laterAnswers(120, 2, at),
  ]);
  const held = view.locator('[data-message-id="u-wide"][data-turn-held]');
  await expect(held).toBeAttached();
  await selectIn(held);
  const read = await held.evaluate((turn) => ({
    box: turn.getBoundingClientRect().height,
    held: turn.hasAttribute("data-turn-held"),
    holds: turn.firstElementChild?.getBoundingClientRect().height ?? Number.NaN,
  }));
  console.log(`held box against what it holds: ${JSON.stringify(read)}`);
  expect(read.held).toBe(true);
  expect(read.box + 0.5, "the held turn's box, against the bubble it holds").toBeGreaterThanOrEqual(
    read.holds
  );
});

/** `count` turns that change height as they swap from their held form to their full one, from
 *  `at` on: reasoning, an answer in Markdown and a call. */
function swappingTurns(count: number, at: number): MessageFrame[] {
  return Array.from({ length: count }, (_, index) =>
    messageFrame(index + 1, "assistant", `a-swap-${index}`, at + index * 60_000, [
      {
        text: `Turn ${index} weighs **two** paths.\n\n- the first reads the cache\n- the second reads the log`,
        type: "reasoning",
      },
      {
        text: `## Turn ${index}\n\nThe \`cache\` path wins:\n\n1. it is warm\n2. it is near`,
        type: "text",
      },
      {
        argsText: "{}",
        kind: "execute",
        status: "completed",
        title: `bun test step-${index}.test.ts`,
        toolCallId: `call-${index}`,
        toolName: "bash",
        type: "tool-call",
      },
    ])
  );
}

/** What the page records of the turns' swap after a fling: the turn at the reading line, a third
 *  down the thread, at the first frame the reader's scroll has stopped with held turns on screen,
 *  how far its top moved from there at each frame, and how many turns on screen are still held at
 *  the end. WebKit animates a wheel's scroll over several frames, and the turn moving with the
 *  reader's own scroll is no move of the swap's. */
interface SwapRead {
  done: boolean;
  heldAtEnd: number;
  readonly moves: number[];
  track: string | null;
}

declare global {
  interface Window {
    /** The swap after a fling, as the page records it. */
    swapRead?: SwapRead;
  }
}

// SLOW(>=2s): 120 turns, a fling of the thread and its frames read for 2.5 s.
test("a fling that brings held turns near keeps the turn at the reading line within one line as they swap to their full forms @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const frames = swappingTurns(120, Date.parse("2026-12-23T10:00:00Z"));
  const view = await openFrames(page, "01a0e0c1-0000-7000-8000-0000000a0e12", frames);
  const thread = view.getByTestId("agent-thread");
  await expectSettledNear(thread);
  // The fling that brings the newest held turn to the reading line, as a reader's does.
  const delta = await thread.evaluate((scroller) => {
    const box = scroller.getBoundingClientRect();
    const newestHeld = [...scroller.querySelectorAll("[data-turn-held]")].at(-1);
    if (newestHeld === undefined) throw new Error("no turn is held");
    return Math.round(newestHeld.getBoundingClientRect().top + 40 - (box.top + box.height / 3));
  });
  await thread.evaluate((scroller) => {
    const read: SwapRead = { done: false, heldAtEnd: -1, moves: [], track: null };
    window.swapRead = read;
    const first = scroller.scrollTop;
    let last = first;
    let base: number | undefined;
    let since = 0;
    const turns = () =>
      [...scroller.querySelectorAll<HTMLElement>("[data-message-id]")].filter(
        (turn) => turn.parentElement?.closest("[data-message-id]") === null
      );
    const sample = () => {
      const box = scroller.getBoundingClientRect();
      const reading = box.top + box.height / 3;
      const scrolled = scroller.scrollTop;
      const stopped = scrolled === last;
      last = scrolled;
      const onScreen = turns().filter((turn) => {
        const { bottom, top } = turn.getBoundingClientRect();
        return bottom > box.top && top < box.bottom;
      });
      if (
        read.track === null &&
        stopped &&
        scrolled !== first &&
        onScreen.some((turn) => turn.hasAttribute("data-turn-held"))
      ) {
        const at = onScreen.find((turn) => {
          const { bottom, top } = turn.getBoundingClientRect();
          return top <= reading && bottom > reading;
        });
        read.track = at?.getAttribute("data-message-id") ?? null;
        since = performance.now();
      }
      if (read.track !== null) {
        const tracked = turns().find((turn) => turn.getAttribute("data-message-id") === read.track);
        const top = (tracked?.getBoundingClientRect().top ?? Number.NaN) - box.top;
        base ??= top;
        read.moves.push(top - base);
        if (performance.now() - since > 2_500) {
          read.heldAtEnd = onScreen.filter((turn) => turn.hasAttribute("data-turn-held")).length;
          read.done = true;
          return;
        }
      }
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  });
  const box = await thread.boundingBox();
  if (box === null) throw new Error("the thread is not drawn");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, delta);
  await expect
    .poll(() => page.evaluate(() => window.swapRead?.done === true), { timeout: 15_000 })
    .toBe(true);
  const read = await page.evaluate(() => window.swapRead);
  if (read === undefined) throw new Error("the page records no swap");
  console.log(
    `reading line across the swap: ${JSON.stringify({ farthest: Math.max(...read.moves.map((move) => Math.abs(move))), heldAtEnd: read.heldAtEnd, track: read.track })}`
  );
  expect(
    read.track,
    "a turn stood at the reading line as held turns came on screen"
  ).not.toBeNull();
  expect(read.heldAtEnd, "the held turns on screen swapped to their full forms").toBe(0);
  expect(
    Math.max(...read.moves.map((move) => Math.abs(move))),
    "px the turn at the reading line moved across the swap, against one line"
  ).toBeLessThanOrEqual(20);
});

/** What the page records of a jump to a held turn: the turn, how far its top moved at each frame
 *  from where the jump put it, and how many turns on screen are still held at the end. */
interface JumpRead {
  done: boolean;
  heldAtEnd: number;
  readonly moves: number[];
  readonly turn: string;
}

declare global {
  interface Window {
    /** The jump to a held turn, as the page records it. */
    jumpRead?: JumpRead;
  }
}

for (const { block, by, session } of [
  { block: "start", by: "a link", session: "01a0e0c1-0000-7000-8000-0000000a0e13" },
  { block: "center", by: "a find", session: "01a0e0c1-0000-7000-8000-0000000a0e14" },
] as const) {
  // The jump lands on a layout of held boxes at their estimates, which are first laid out at their
  // own heights and then swap to their full forms; the thread has no browser scroll anchoring, so
  // only the follow hook's holds keep the turn where the jump put it.
  // SLOW(>=2s): 120 turns, a jump and its frames read for 2 s.
  test(`a jump that puts a turn among held turns that never came near at the ${block} of the screen, as ${by} does, keeps the turn within one line of where the jump put it as the turns around it are first laid out and swap to their full forms @webkit`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    const frames = swappingTurns(120, Date.parse("2026-12-23T11:00:00Z"));
    const view = await openFrames(page, session, frames);
    const thread = view.getByTestId("agent-thread");
    await expectSettledNear(thread);
    await thread.evaluate((scroller, block) => {
      const turns = () =>
        [...scroller.querySelectorAll<HTMLElement>("[data-message-id]")].filter(
          (turn) => turn.parentElement?.closest("[data-message-id]") === null
        );
      const aim = scroller.getBoundingClientRect().top - 10 * scroller.clientHeight;
      const distance = (turn: HTMLElement) => Math.abs(turn.getBoundingClientRect().top - aim);
      const target = turns()
        .filter((turn) => turn.hasAttribute("data-turn-held"))
        .reduce((best, turn) => (distance(turn) < distance(best) ? turn : best));
      const id = target.getAttribute("data-message-id") ?? "";
      const read: JumpRead = { done: false, heldAtEnd: -1, moves: [], turn: id };
      window.jumpRead = read;
      target.scrollIntoView({ block });
      const at = target.getBoundingClientRect().top;
      const since = performance.now();
      const sample = () => {
        const now = turns().find((turn) => turn.getAttribute("data-message-id") === id);
        read.moves.push((now?.getBoundingClientRect().top ?? Number.NaN) - at);
        if (performance.now() - since > 2_000) {
          const box = scroller.getBoundingClientRect();
          read.heldAtEnd = turns().filter((turn) => {
            const { bottom, top } = turn.getBoundingClientRect();
            return turn.hasAttribute("data-turn-held") && bottom > box.top && top < box.bottom;
          }).length;
          read.done = true;
          return;
        }
        requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    }, block);
    await expect
      .poll(() => page.evaluate(() => window.jumpRead?.done === true), { timeout: 15_000 })
      .toBe(true);
    const read = await page.evaluate(() => window.jumpRead);
    if (read === undefined) throw new Error("the page records no jump");
    const farthest = Math.max(...read.moves.map((move) => Math.abs(move)));
    console.log(
      `jump ${block}: ${JSON.stringify({ farthest, heldAtEnd: read.heldAtEnd, turn: read.turn })}`
    );
    expect(read.heldAtEnd, "the held turns on screen swapped to their full forms").toBe(0);
    expect(
      farthest,
      "px the turn moved from where the jump put it, against one line"
    ).toBeLessThanOrEqual(20);
  });
}
