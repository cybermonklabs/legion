/** @stack real each row replays a session's turns into an open live view over the relay, and one
 *  loads pages of earlier turns through the history route */
import { AGENT_STREAM_TRANSCRIPT_SEQ } from "@legion/contracts";
import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import {
  denseAnswers,
  type Landed,
  LOADS,
  landEarlierPage,
  landingAnswers,
  type MessageFrame,
  messageFrame,
  partWord,
  seedDenseTargets,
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
  // Soft and Chromium's alone: WebKit's times are only attached, and a slow load still leaves the
  // place, the replay and the find checked.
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

// SLOW(>=2s): eight issues with their comments and documents made, a replay of 200 messages dense
// with references and a page of 200 more, the page loaded and landed ten times once the turns near
// the reader have read the records it names, each landing read frame by frame until its near turns
// are drawn in full.
test("200 earlier turns dense with references land in one frame, named from what the turns near the reader read, the ninth smallest of ten loads within 200 ms of its read in Chromium, each turn holding all its words and the turn at the top of the screen keeping its place within a line @webkit", async ({
  browserName,
  page,
}) => {
  test.setTimeout(300_000);
  const id = "01a0e0c1-0000-7000-8000-0000000d0e5e";
  const at = Date.parse("2026-12-22T12:00:00Z");
  const targets = await seedDenseTargets();
  const earlier = denseAnswers(1, 200, targets);
  const replayed = denseAnswers(201, 200, targets);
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
  const named = async () => {
    await expect(view.locator('[data-message-id] a[aria-label^="CORE-"]').first()).toBeVisible();
    await expect(
      view.getByRole("link", { exact: true, name: targets.projectDocument.name }).first()
    ).toBeVisible();
  };
  const readings: Landed[] = [];
  for (let load = 0; load < LOADS; load++) {
    const landed = await landEarlierPage(page, id, cursor, earlier, replayed[199].turn, named);
    console.log(
      `c-reasoning-kept (6) dense load ${load + 1}: ${JSON.stringify({ ...landed, texts: undefined, moves: undefined })}`
    );
    readings.push(landed);
  }
  const times = readings.map(({ landedIn }) => landedIn);
  const sorted = [...times].sort((left, right) => left - right);
  const warm = times.slice(1).sort((left, right) => left - right);
  const figures = {
    cold: times[0],
    ninthSmallest: sorted[8],
    times,
    warmMedian: warm[Math.floor(warm.length / 2)],
    warmNinthSmallest: warm[7],
  };
  console.log(`c-reasoning-kept (6) dense: ${JSON.stringify(figures)}`);
  await test.info().attach("c-reasoning-kept (6) dense", {
    body: JSON.stringify(figures, null, 2),
    contentType: "application/json",
  });

  const words = (text: string) => [...new Set(text.split(/[^A-Za-z0-9]+/))].filter(Boolean);
  for (const [load, reading] of readings.entries()) {
    expect(reading.allAtOnce, `load ${load + 1}: every turn of the page lands in one change`).toBe(
      true
    );
    const missing = earlier.flatMap(({ answer, reasoning, refs, turn }, index) => {
      const text = reading.texts?.[index] ?? "";
      const prose = [...refs]
        .sort((left, right) => right.length - left.length)
        .reduce((written, ref) => written.replaceAll(ref, " "), `${reasoning}\n${answer}`);
      const lost = words(prose).filter((word) => !text.includes(word));
      return lost.length === 0 ? [] : [{ lost: lost.slice(0, 5), turn }];
    });
    expect(missing, `load ${load + 1}: each turn of the page holds all its words`).toEqual([]);
    const unnamed = earlier
      .filter((_, index) => {
        const text = reading.texts?.[index] ?? "";
        const { address, name } = targets.projectDocument;
        return !text.includes(name) || text.includes(address);
      })
      .map(({ turn }) => turn);
    expect(
      unnamed,
      `load ${load + 1}: each held turn names the project document from the page's cache`
    ).toEqual([]);
    expect(
      reading.farthest,
      `load ${load + 1}: px the top turn moved, against one line`
    ).toBeLessThanOrEqual(reading.line);
  }
  if (browserName === "chromium") {
    expect
      .soft(
        figures.ninthSmallest,
        "the ninth smallest of the loads' ms from the history read's responseEnd to the page's frame"
      )
      .toBeLessThanOrEqual(200);
  }
});

function laterAnswers(count: number, from: number, at: number): MessageFrame[] {
  return Array.from({ length: count }, (_, index) =>
    messageFrame(from + index, "assistant", `a-later-${index}`, at + (index + 1) * 60_000, [
      { text: `Answer ${index}.`, type: "text" },
    ])
  );
}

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

/** Waits two frames: a turn holding the selection is laid out as on screen
 *  (`content-visibility: auto`). */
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

const WIDE_WORDS = Array.from({ length: 24 }, () => "WMWMWM MWMWMW").join(" ");

function laterWord(index: number): string {
  return `Later-${index}:`;
}

function swappingTurns(count: number, at: number, first = 0): MessageFrame[] {
  return Array.from({ length: count }, (_, offset) => {
    const index = first + offset;
    return messageFrame(index + 1, "assistant", `a-swap-${index}`, at + index * 60_000, [
      {
        text: `Turn ${index} weighs **two** paths.\n\n- the first reads the cache\n- the second reads the log\n\n${WIDE_WORDS}`,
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
      {
        text: `${laterWord(index)} the log path stays as the fallback for a cold start, and the run that reads it writes its own counters, so the next turn compares the two paths on the same numbers before it changes either.`,
        type: "text",
      },
    ]);
  });
}

function shortAnswers(count: number, at: number): MessageFrame[] {
  return Array.from({ length: count }, (_, index) =>
    messageFrame(index + 1, "assistant", `a-short-${index}`, at + index * 60_000, [
      { text: `Answer ${index}: the relay carries this turn to the viewer.`, type: "text" },
    ])
  );
}

interface SwapRead {
  done: boolean;
  heldAtEnd: number;
  heldAtWheel: number;
  laidAtWheel: number;
  readonly frames: { line: boolean; move: number; scrollTop: number }[];
  tallerThanEstimate: boolean | null;
}

declare global {
  interface Window {
    laidAhead?: number;
    laidBoxes?: WeakSet<Node>;
    swapRead?: SwapRead;
  }
}

async function countLaidAhead(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const laid = new WeakSet<Node>();
    window.laidAhead = 0;
    window.laidBoxes = laid;
    new MutationObserver((records) => {
      for (const { target } of records) {
        if (laid.has(target)) continue;
        laid.add(target);
        window.laidAhead = (window.laidAhead ?? 0) + 1;
      }
    }).observe(document, { attributeFilter: ["data-held-layout"], subtree: true });
  });
}

/** Until every held box is laid out the thread grows, and a view at the live end follows it,
 *  which a fling read from the live end would count as its own. */
async function expectLaidOutAhead(thread: Locator): Promise<void> {
  await expect
    .poll(
      () =>
        thread.evaluate((scroller) =>
          [...scroller.querySelectorAll("[data-turn-held]")].every(
            (box) => window.laidBoxes?.has(box) === true
          )
        ),
      { message: "every held turn is laid out ahead of the reader" }
    )
    .toBe(true);
}

/** The index of the frame the reader's scroll ended in, of frames read one a frame: WebKit
 *  animates a scroll and can draw one frame that moves it nothing before it moves on, so the
 *  scroll ends before two still frames, as the page ends it (`readers-scroll.ts`). */
function scrollEnd(frames: readonly { scrollTop: number }[]): number {
  const still = (index: number) => frames[index]?.scrollTop === frames[index - 1]?.scrollTop;
  return frames.findIndex((_, index) => still(index + 1) && still(index + 2));
}

async function flingToLaterAnswer(
  page: Page,
  thread: Locator
): Promise<{
  away: number;
  delta: number;
  end: number;
  lineInLaterPart: boolean;
  read: SwapRead;
}> {
  const delta = await thread.evaluate((scroller) => {
    const turns = () =>
      [...scroller.querySelectorAll<HTMLElement>("[data-message-id]")].filter(
        (turn) => turn.parentElement?.closest("[data-message-id]") === null
      );
    const wordTop = (turn: Element | undefined, word: string): number => {
      if (turn === undefined) return Number.NaN;
      const walk = document.createTreeWalker(turn, NodeFilter.SHOW_TEXT);
      for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
        const at = node.textContent?.indexOf(word) ?? -1;
        if (at < 0) continue;
        const range = document.createRange();
        range.setStart(node, at);
        range.setEnd(node, at + word.length);
        return range.getBoundingClientRect().top;
      }
      return Number.NaN;
    };
    const box = scroller.getBoundingClientRect();
    const reading = box.top + box.height / 3;
    const tracked = turns()
      .filter((turn) => turn.hasAttribute("data-turn-held"))
      .at(-1);
    const id = tracked?.getAttribute("data-message-id") ?? "";
    const word = `Later-${id.replace("a-swap-", "")}:`;
    const before = wordTop(tracked, word);
    if (tracked === undefined || Number.isNaN(before)) {
      throw new Error("no held turn holds a later answer");
    }
    const delta = Math.round(before + 4 - reading);
    const estimate = Number.parseFloat(
      tracked.style.containIntrinsicBlockSize.split(" ").at(-1) ?? ""
    );
    const parts = Math.max(
      ...[...tracked.children].map((part) => part.getBoundingClientRect().bottom)
    );
    const read: SwapRead = {
      done: false,
      frames: [],
      heldAtEnd: -1,
      heldAtWheel: -1,
      laidAtWheel: -1,
      tallerThanEstimate: parts - tracked.getBoundingClientRect().top > estimate,
    };
    window.swapRead = read;
    const first = scroller.scrollTop;
    let began: number | undefined;
    const sample = () => {
      const scrolled = scroller.scrollTop;
      const turn = turns().find((each) => each.getAttribute("data-message-id") === id);
      if (began === undefined && scrolled !== first) {
        began = performance.now();
        read.laidAtWheel = window.laidAhead ?? -1;
        read.heldAtWheel = turns().filter((each) => each.hasAttribute("data-turn-held")).length;
      }
      if (began !== undefined) {
        // Not a hit test, which lands on a held turn's own box while the browser skips its
        // contents as it comes on screen.
        const answer = turn?.querySelector('[data-turn-part="3"]')?.getBoundingClientRect();
        read.frames.push({
          line: answer !== undefined && answer.top <= reading && reading < answer.bottom,
          move: wordTop(turn, word) - (before - delta),
          scrollTop: scrolled,
        });
        const held = turns().filter((each) => {
          const { bottom, top } = each.getBoundingClientRect();
          return each.hasAttribute("data-turn-held") && bottom > box.top && top < box.bottom;
        });
        if (performance.now() - began > 2_500) {
          read.heldAtEnd = held.length;
          read.done = true;
          return;
        }
      }
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
    return delta;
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
  let nearest = Number.POSITIVE_INFINITY;
  let away = 0;
  for (const { move } of read.frames) {
    away = Math.max(away, Math.abs(move) - nearest);
    nearest = Math.min(nearest, Math.abs(move));
  }
  const ended = scrollEnd(read.frames);
  return {
    away,
    delta,
    end: Math.abs(read.frames.at(-1)?.move ?? Number.NaN),
    lineInLaterPart: read.frames[ended]?.line === true,
    read,
  };
}

// SLOW(>=2s): 120 turns, each laid out ahead of the reader, a fling of the thread and its frames
// read for 2.5 s.
test("a fling that brings a later part of a held turn taller than its estimate to the reading line travels its delta within one line, the words there moving away from where it puts them by no more than a line in any painted frame as the turns are laid out and swap to their full forms @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await countLaidAhead(page);
  const frames = swappingTurns(120, Date.parse("2026-12-23T10:00:00Z"));
  const view = await openFrames(page, "01a0e0c1-0000-7000-8000-0000000a0e12", frames);
  const thread = view.getByTestId("agent-thread");
  await expectSettledNear(thread);
  await expectLaidOutAhead(thread);
  const { away, delta, end, lineInLaterPart, read } = await flingToLaterAnswer(page, thread);
  console.log(
    `words at the reading line across the fling: ${JSON.stringify({ away, delta, end, heldAtEnd: read.heldAtEnd, lineInLaterPart, tallerThanEstimate: read.tallerThanEstimate })}`
  );
  expect(lineInLaterPart, "the reading line runs through the later answer").toBe(true);
  expect(read.tallerThanEstimate, "the turn is taller than its held estimate").toBe(true);
  expect(read.heldAtEnd, "the held turns on screen swapped to their full forms").toBe(0);
  expect(
    end,
    "px the words stand from where the fling's delta puts them, against one line"
  ).toBeLessThanOrEqual(20);
  expect(
    away,
    "px the words moved away from where the fling puts them in a painted frame, against one line"
  ).toBeLessThanOrEqual(20);
});

// SLOW(>=2s): a replay of 2,000 turns, which the page draws in one commit and lays out ahead for
// seconds after, a fling of the thread right after it lands and its frames read for 2.5 s.
test("a fling right after a long thread lands, before the held turns it passes are all laid out ahead of the reader, brings the later part of a held turn taller than its estimate to the reading line and settles the words there within one line of where its delta puts them @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await countLaidAhead(page);
  const id = "01a0e0c1-0000-7000-8000-0000000a0e16";
  const at = Date.parse("2026-12-23T13:00:00Z");
  const frames = [...shortAnswers(1_880, at), ...swappingTurns(120, at, 1_880)];
  await setLiveSessions([sessionOf("Oh My Pi", id)]);
  await publishAgentStreamFrame(id, { frames, session_id: id, v: 1 }, "replay");
  await page.goto(`/agents/${id}/live`);
  const view = frontLiveView(page);
  // In the page at each frame, so the fling comes in the first frames after the thread lands,
  // not after a visibility wait's polling.
  await page.waitForFunction(
    (newest) => document.querySelector(`[data-message-id="${newest}"]`) !== null,
    frames.at(-1)?.message.id,
    { polling: "raf", timeout: 60_000 }
  );
  const { away, delta, end, lineInLaterPart, read } = await flingToLaterAnswer(
    page,
    view.getByTestId("agent-thread")
  );
  console.log(
    `words at the reading line across a fling right after the thread lands: ${JSON.stringify({ away, delta, end, heldAtEnd: read.heldAtEnd, heldAtWheel: read.heldAtWheel, laidAtWheel: read.laidAtWheel, lineInLaterPart, tallerThanEstimate: read.tallerThanEstimate })}`
  );
  expect(
    read.laidAtWheel,
    "held boxes laid out ahead as the fling begins, against the held turns"
  ).toBeLessThan(read.heldAtWheel);
  expect(lineInLaterPart, "the reading line runs through the later answer").toBe(true);
  expect(read.tallerThanEstimate, "the turn is taller than its held estimate").toBe(true);
  expect(read.heldAtEnd, "the held turns on screen swapped to their full forms").toBe(0);
  expect(
    end,
    "px the words stand from where the fling's delta puts them once it has ended, against one line"
  ).toBeLessThanOrEqual(20);
});

function sectionWord(index: number): string {
  return `Bird-${index}:`;
}

function longAnswerTurn(at: number): MessageFrame {
  const sections = Array.from(
    { length: 24 },
    (_, index) =>
      `**${index + 1}. The bird of section ${index + 1}**\n\n${sectionWord(index)} it waits in the shallows for an hour before it strikes, and the \`strike\` takes a tenth of a second. It nests in colonies near the water, where each pair keeps the same nest from one spring to the next. Its call carries across the marsh at dawn, and the colony answers it.`
  );
  return messageFrame(1, "assistant", "a-long", at, [
    { text: "Weighing **which** birds to list.\n\n- the waders\n- the divers", type: "reasoning" },
    { text: `## Birds\n\n${sections.join("\n\n")}`, type: "text" },
  ]);
}

interface DeepRead {
  done: boolean;
  readonly frames: {
    held: boolean;
    line: boolean;
    pending: boolean;
    scrollTop: number;
    top: number;
  }[];
}

declare global {
  interface Window {
    deepRead?: DeepRead;
  }
}

// SLOW(>=2s): 121 turns, a fling of the thread and its frames read for 2.5 s.
test("a fling that lands the reading line deep in a held turn's long answer keeps the words at that line within one line of where the held form drew them, through the frames its full form waits for its formatting and once it has formatted @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const at = Date.parse("2026-12-23T12:00:00Z");
  const view = await openFrames(page, "01a0e0c1-0000-7000-8000-0000000a0e15", [
    longAnswerTurn(at),
    ...laterAnswers(120, 2, at),
  ]);
  const thread = view.getByTestId("agent-thread");
  await expectSettledNear(thread);
  const words = Array.from({ length: 24 }, (_, index) => sectionWord(index));
  const delta = await thread.evaluate(
    (scroller, { depth, words }) => {
      const turnOf = () => scroller.querySelector<HTMLElement>('[data-message-id="a-long"]');
      const wordTop = (turn: Element | null, word: string): number => {
        if (turn === null) return Number.NaN;
        const walk = document.createTreeWalker(
          turn,
          NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT,
          (node) =>
            !(node instanceof Element)
              ? NodeFilter.FILTER_ACCEPT
              : node.hasAttribute("hidden")
                ? NodeFilter.FILTER_REJECT
                : NodeFilter.FILTER_SKIP
        );
        for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
          const found = node.textContent?.indexOf(word) ?? -1;
          if (found < 0) continue;
          const range = document.createRange();
          range.setStart(node, found);
          range.setEnd(node, found + word.length);
          return range.getBoundingClientRect().top;
        }
        return Number.NaN;
      };
      const box = scroller.getBoundingClientRect();
      const reading = box.top + box.height / 3;
      const held = turnOf();
      if (held === null || !held.hasAttribute("data-turn-held")) {
        throw new Error("the long answer's turn is not held");
      }
      const turnTop = held.getBoundingClientRect().top;
      const word = words.find((each) => wordTop(held, each) - turnTop >= depth);
      if (word === undefined) throw new Error(`no section starts ${depth} px into the turn`);
      const read: DeepRead = { done: false, frames: [] };
      window.deepRead = read;
      const first = scroller.scrollTop;
      let began: number | undefined;
      const sample = () => {
        const scrolled = scroller.scrollTop;
        if (began === undefined && scrolled !== first) began = performance.now();
        if (began !== undefined) {
          const turn = turnOf();
          // Not a hit test, which lands on a held turn's own box while the browser skips its
          // contents as it comes on screen.
          const answer = turn?.querySelector('[data-turn-part="1"]')?.getBoundingClientRect();
          read.frames.push({
            held: turn?.hasAttribute("data-turn-held") ?? false,
            line: answer !== undefined && answer.top <= reading && reading < answer.bottom,
            pending: turn?.querySelector('[data-turn-part="1"] [data-markdown-pending]') != null,
            scrollTop: scrolled,
            top: wordTop(turn, word) - box.top,
          });
          if (performance.now() - began > 2_500) {
            read.done = true;
            return;
          }
        }
        requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
      return Math.round(wordTop(held, word) + 4 - reading);
    },
    { depth: 1_200, words }
  );
  const box = await thread.boundingBox();
  if (box === null) throw new Error("the thread is not drawn");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, delta);
  await expect
    .poll(() => page.evaluate(() => window.deepRead?.done === true), { timeout: 15_000 })
    .toBe(true);
  const read = await page.evaluate(() => window.deepRead);
  if (read === undefined) throw new Error("the page records no deep fling");
  const ended = scrollEnd(read.frames);
  const after = read.frames.slice(ended);
  const heldTop = after[0]?.top ?? Number.NaN;
  const farthest = Math.max(...after.map(({ top }) => Math.abs(top - heldTop)));
  console.log(
    `words deep in a long answer across its swap: ${JSON.stringify({ delta, farthest, frames: after.map(({ held, pending, top }) => `${held ? "h" : pending ? "p" : "f"}${Math.round(top)}`).join(" ") })}`
  );
  expect(after[0]?.line, "the reading line runs through the long answer").toBe(true);
  expect(after[0]?.held, "the turn is held in the frame the scroll ended in").toBe(true);
  expect(
    after.some(({ held, pending }) => !held && pending),
    "a frame of the full form waits for its answer's formatting"
  ).toBe(true);
  expect(after.at(-1), "the answer has formatted").toMatchObject({ held: false, pending: false });
  expect(
    farthest,
    "px the words at the reading line moved from where the held form drew them, against one line"
  ).toBeLessThanOrEqual(20);
});

interface LandingRead {
  done: boolean;
  readonly frames: { at: number; scrollTop: number }[];
  readonly held: boolean;
}

declare global {
  interface Window {
    landingRead?: LandingRead;
  }
}

/** From the frame this fling lands in to the next, in one pod: main's web (c1b4caa7) 161-302 ms
 *  in WebKit and 33 ms in Chromium; this view 163-244 ms in WebKit while the Jump to latest
 *  button's first mount laid the thread's column out again, 42-50 ms since. */
const LANDING_GAP_MS: Record<string, number> = { chromium: 50, webkit: 150 };

// SLOW(>=2s): a replay of 2,000 turns laid out ahead of the reader, a deep fling of the thread and
// its frames read for 1.5 s.
test("a deep fling into a held long answer above 2,000 turns draws the next frame after the one it lands in as soon as main's web does, in both engines @webkit", async ({
  browserName,
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await countLaidAhead(page);
  const at = Date.parse("2026-12-23T15:00:00Z");
  const view = await openFrames(page, "01a0e0c1-0000-7000-8000-0000000a0e19", [
    longAnswerTurn(at),
    ...laterAnswers(1_999, 2, at),
  ]);
  const thread = view.getByTestId("agent-thread");
  await expectSettledNear(thread);
  await expectLaidOutAhead(thread);
  const delta = await thread.evaluate((scroller) => {
    const turn = scroller.querySelector('[data-message-id="a-long"]');
    if (turn === null) throw new Error("the thread draws no long answer");
    const box = scroller.getBoundingClientRect();
    const read: LandingRead = {
      done: false,
      frames: [],
      held: turn.hasAttribute("data-turn-held"),
    };
    window.landingRead = read;
    const since = performance.now();
    const sample = (time: number) => {
      read.frames.push({ at: time, scrollTop: scroller.scrollTop });
      if (time - since > 1_500) {
        read.done = true;
        return;
      }
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
    return Math.round(turn.getBoundingClientRect().top + 1_200 - (box.top + box.height / 3));
  });
  const box = await thread.boundingBox();
  if (box === null) throw new Error("the thread is not drawn");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, delta);
  await expect
    .poll(() => page.evaluate(() => window.landingRead?.done === true), { timeout: 15_000 })
    .toBe(true);
  const read = await page.evaluate(() => window.landingRead);
  if (read === undefined) throw new Error("the page records no landing");
  const landing = read.frames.findIndex(({ scrollTop }) => scrollTop !== read.frames[0]?.scrollTop);
  const gap = (read.frames[landing + 1]?.at ?? Number.NaN) - (read.frames[landing]?.at ?? 0);
  console.log(`landing of a deep fling: ${JSON.stringify({ delta, gap: Math.round(gap) })}`);
  expect(read.held, "the long answer's turn is held as the fling begins").toBe(true);
  expect(landing, "a frame the fling lands in").toBeGreaterThan(0);
  expect(
    gap,
    "ms from the frame the fling lands in to the next, against main's web on the same fling"
  ).toBeLessThanOrEqual(LANDING_GAP_MS[browserName] ?? 0);
});

interface JumpRead {
  done: boolean;
  heldAtEnd: number;
  readonly moves: number[];
  readonly turn: string;
}

declare global {
  interface Window {
    jumpRead?: JumpRead;
  }
}

for (const { block, by, session } of [
  { block: "start", by: "a link", session: "01a0e0c1-0000-7000-8000-0000000a0e13" },
  { block: "center", by: "a find", session: "01a0e0c1-0000-7000-8000-0000000a0e14" },
] as const) {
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
      // A find selects the match it brings to the screen.
      const match = document.createTreeWalker(target, NodeFilter.SHOW_TEXT).nextNode();
      if (block === "center" && match !== null)
        getSelection()?.setBaseAndExtent(match, 0, match, 1);
      target.scrollIntoView({ block });
      const at = target.getBoundingClientRect().top;
      const since = performance.now();
      const sample = () => {
        const now = turns().find((turn) => turn.getAttribute("data-message-id") === id);
        read.moves.push((now?.getBoundingClientRect().top ?? Number.NaN) - at);
        if (performance.now() - since > 2_000) {
          const box = scroller.getBoundingClientRect();
          // The turn that holds a find's selection stays held while it holds it.
          read.heldAtEnd = turns().filter((turn) => {
            const { bottom, top } = turn.getBoundingClientRect();
            const holdsTheMatch = block === "center" && turn === now;
            return (
              !holdsTheMatch &&
              turn.hasAttribute("data-turn-held") &&
              bottom > box.top &&
              top < box.bottom
            );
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

const KESTREL_WORD = "Kestrelquill";

function kestrelTurn(at: number): MessageFrame {
  return messageFrame(61, "assistant", "a-kestrel", at, [
    { text: `## ${KESTREL_WORD}\n\n- it hovers\n- it stoops\n- it eats on the wing`, type: "text" },
  ]);
}

interface ShortJumpRead {
  done: boolean;
  heldAtEnd: number;
  lineInTurn: boolean;
  readonly moves: number[];
  /** How much the turn the reading line fell in grew as it swapped. */
  readingTurnGrew: number;
}

declare global {
  interface Window {
    shortJumpRead?: ShortJumpRead;
  }
}

// SLOW(>=2s): 121 turns, a jump and its frames read for 2 s.
test("a find that selects a word in a short held turn and brings it to the middle of the screen keeps that turn within one line of where it put it as the turns around it swap to their full forms, though the reading line falls in the taller turn above it @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const at = Date.parse("2026-12-23T14:00:00Z");
  const view = await openFrames(page, "01a0e0c1-0000-7000-8000-0000000a0e18", [
    ...swappingTurns(60, at),
    kestrelTurn(at + 60 * 60_000 + 30_000),
    ...swappingTurns(60, at, 61),
  ]);
  const thread = view.getByTestId("agent-thread");
  await expectSettledNear(thread);
  await thread.evaluate((scroller, word) => {
    const turns = () =>
      [...scroller.querySelectorAll<HTMLElement>("[data-message-id]")].filter(
        (turn) => turn.parentElement?.closest("[data-message-id]") === null
      );
    const turnOf = (id: string) => turns().find((turn) => turn.dataset.messageId === id);
    const target = turnOf("a-kestrel");
    if (target === undefined || !target.hasAttribute("data-turn-held")) {
      throw new Error("the short turn is not held");
    }
    const walk = document.createTreeWalker(target, NodeFilter.SHOW_TEXT);
    let match: Node | null = walk.nextNode();
    while (match !== null && !(match.textContent ?? "").includes(word)) match = walk.nextNode();
    if (match === null) throw new Error("the short turn holds no match");
    const start = (match.textContent ?? "").indexOf(word);
    getSelection()?.setBaseAndExtent(match, start, match, start + word.length);
    target.scrollIntoView({ block: "center" });
    const box = scroller.getBoundingClientRect();
    const reading = box.top + box.height / 3;
    const { bottom, top } = target.getBoundingClientRect();
    const readingTurn = turns().find((turn) => {
      const drawn = turn.getBoundingClientRect();
      return drawn.top <= reading && reading < drawn.bottom;
    });
    const readingId = readingTurn?.dataset.messageId ?? "";
    const readingHeight = readingTurn?.getBoundingClientRect().height ?? Number.NaN;
    const read: ShortJumpRead = {
      done: false,
      heldAtEnd: -1,
      lineInTurn: top <= reading && reading < bottom,
      moves: [],
      readingTurnGrew: Number.NaN,
    };
    window.shortJumpRead = read;
    const since = performance.now();
    const sample = () => {
      read.moves.push((turnOf("a-kestrel")?.getBoundingClientRect().top ?? Number.NaN) - top);
      if (performance.now() - since > 2_000) {
        read.readingTurnGrew =
          (turnOf(readingId)?.getBoundingClientRect().height ?? Number.NaN) - readingHeight;
        // The turn that holds the find's selection stays held while it holds it.
        read.heldAtEnd = turns().filter((turn) => {
          const drawn = turn.getBoundingClientRect();
          return (
            turn.dataset.messageId !== "a-kestrel" &&
            turn.hasAttribute("data-turn-held") &&
            drawn.bottom > box.top &&
            drawn.top < box.bottom
          );
        }).length;
        read.done = true;
        return;
      }
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  }, KESTREL_WORD);
  await expect
    .poll(() => page.evaluate(() => window.shortJumpRead?.done === true), { timeout: 15_000 })
    .toBe(true);
  const read = await page.evaluate(() => window.shortJumpRead);
  if (read === undefined) throw new Error("the page records no jump");
  const farthest = Math.max(...read.moves.map((move) => Math.abs(move)));
  console.log(
    `jump to a short turn by a find: ${JSON.stringify({ farthest, heldAtEnd: read.heldAtEnd, lineInTurn: read.lineInTurn, readingTurnGrew: read.readingTurnGrew })}`
  );
  expect(read.lineInTurn, "the reading line falls in the short turn").toBe(false);
  expect(
    read.readingTurnGrew,
    "px the turn at the reading line grew as it swapped, against one line"
  ).toBeGreaterThan(20);
  expect(read.heldAtEnd, "the held turns around it on screen swapped to their full forms").toBe(0);
  expect(
    farthest,
    "px the short turn moved from where the find put it, against one line"
  ).toBeLessThanOrEqual(20);
});
