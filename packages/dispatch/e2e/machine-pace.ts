import { type Browser, type BrowserContext, expect } from "@playwright/test";

import { settlesWithin } from "./settled";

declare global {
  interface Window {
    __plantedSink?: number;
  }
}

/** The list the pace draws: as many cards, and as many per step, as the largest Conversation
 *  draws, so the pace takes the kinds of work that draw takes on the main thread and none of the
 *  product's code, which a change under test would slow together with the draw this is the ruler
 *  for. */
const PACE_CARDS = 1_280;
const PACE_STEP = 15;
/** Draws per reading: a scheduler pause in one of them moves the median little. */
export const PACE_DRAWS = 3;
const PACE_BODY = "word ".repeat(200);

/** The guard cannot depend on CI's pace before that pace is measured. It detects hangs only;
 *  no row's limit is derived from it. */
export const PACE_HANG_GUARD_MS = 30_000;

export const PLANT_LOOP_ITERATIONS = 10_000_000;

/** A deadline with what it was sized for, so a call past it says why it had that long, which a
 *  bare timeout would not. */
export interface Deadline {
  readonly ms: number;
  readonly sizedFor: string;
}

const PACE_HANG_GUARD: Deadline = {
  ms: PACE_HANG_GUARD_MS,
  sizedFor: `${PACE_HANG_GUARD_MS} ms, a fixed guard against a stopped pace page`,
};

/** Each call under its deadline: past it, the row fails with the call, its time, the deadline and
 *  what the deadline was sized for. */
export async function bounded<T>(what: string, call: Promise<T>, deadline: Deadline): Promise<T> {
  const started = performance.now();
  const outcome = await settlesWithin(call, deadline.ms);
  if (outcome.state === "finished") return outcome.value;
  if (outcome.state === "failed") throw outcome.error;
  expect(
    outcome.state,
    `${what} took ${Math.round(performance.now() - started)} ms with no answer, past its deadline of ${Math.round(deadline.ms)} ms, sized as ${deadline.sizedFor}`
  ).toBe("finished");
  throw new Error(`${what} did not answer`);
}

/** A context opened under a deadline. One that opens after it is closed when it does, so no page
 *  outlives the row that gave up on it. */
export async function openWithin(
  what: string,
  opening: Promise<BrowserContext>,
  deadline: Deadline
): Promise<BrowserContext> {
  const started = performance.now();
  const outcome = await settlesWithin(opening, deadline.ms);
  if (outcome.state === "finished") return outcome.value;
  void opening.then(
    (late) => settlesWithin(late.close(), deadline.ms),
    () => undefined
  );
  expect(
    outcome.state,
    `${what} took ${Math.round(performance.now() - started)} ms with no answer, past its deadline of ${Math.round(deadline.ms)} ms, sized as ${deadline.sizedFor}`
  ).toBe("finished");
  throw new Error(`${what} did not answer`);
}

/** A context's close under its deadline. A close that fails or does not answer can leave a page
 *  open into the next reading, so it fails the row by name. The judgment is soft because the close
 *  runs in a `finally`: a thrown error there would take the place of a failure the row has already
 *  recorded or thrown, and the close must only add to it. */
export async function closeWithin(
  what: string,
  context: BrowserContext,
  deadline: Deadline
): Promise<boolean> {
  const started = performance.now();
  const outcome = await settlesWithin(context.close(), deadline.ms);
  const how =
    outcome.state === "failed"
      ? `failed (${String(outcome.error)})`
      : `took ${Math.round(performance.now() - started)} ms`;
  expect
    .soft(
      outcome.state,
      `${what}'s close ${how}, against its deadline of ${Math.round(deadline.ms)} ms, sized as ${deadline.sizedFor}`
    )
    .toBe("finished");
  return outcome.state === "finished";
}

/** One draw of the pace's list, in the page. Each step yields through a message rather than a
 *  zero-delay timer: nested timers wait at least 4 ms after the fifth (the HTML Standard's
 *  nesting rule), a wait no CPU shortens, so the pace would read a slow machine as less slow. */
async function drawPaceList({ body, cards, step }: { body: string; cards: number; step: number }) {
  const channel = new MessageChannel();
  const nextTask = () => {
    const next = Promise.withResolvers<void>();
    channel.port1.onmessage = () => next.resolve();
    channel.port2.postMessage(null);
    return next.promise;
  };
  // readPace installs this list before calling into the page.
  const list = document.querySelector("ol") as HTMLOListElement;
  const start = performance.now();
  for (let at = 0; at < cards; at += step) {
    await nextTask();
    for (let n = at; n < Math.min(at + step, cards); n += 1) {
      const card = document.createElement("li");
      card.innerHTML = `<header><b>Person ${n % 7}</b> <time>${n}</time></header><p>${body}${n}</p><footer><button>Reply</button><button>Pin</button><button>Copy</button></footer>`;
      list.append(card);
    }
    // Style and layout inside the step, as a commit's are before the browser paints.
    list.getBoundingClientRect();
  }
  const ms = performance.now() - start;
  list.replaceChildren();
  channel.port1.close();
  channel.port2.close();
  return ms;
}

const PACE_LIST = { body: PACE_BODY, cards: PACE_CARDS, step: PACE_STEP };

/** The same loop and outer sum as the plants use, so its time can size their iteration counts. */
function timePlantedLoop(count: number): number {
  let plantedSink = 0;
  function plantedWork(iterations: number): void {
    for (let i = 0; i < iterations; i += 1) plantedSink = (plantedSink * 31 + i) | 0;
    // Where the page can read it, so the compiler cannot drop the loop as dead code.
    window.__plantedSink = plantedSink;
  }
  const started = performance.now();
  plantedWork(count);
  return performance.now() - started;
}

export type PaceReading =
  | { readonly kind: "step"; readonly step: string; readonly ms: number }
  | { readonly kind: "pace"; readonly draw: number; readonly ms: number }
  | { readonly kind: "loop"; readonly iterations: number; readonly ms: number };

/** Each reading is reported immediately, so a later hang cannot hide completed draws. */
export async function readPace(
  browser: Browser,
  onReading: (reading: PaceReading) => void,
  { loop = false }: { readonly loop?: boolean } = {}
): Promise<number[]> {
  const timed = async <T>(call: string, run: () => Promise<T>): Promise<T> => {
    const started = performance.now();
    try {
      return await bounded(`the pace's ${call}`, run(), PACE_HANG_GUARD);
    } finally {
      onReading({ kind: "step", ms: performance.now() - started, step: call });
    }
  };
  const opening = performance.now();
  const context = await openWithin(
    "the pace's newContext",
    browser.newContext({ viewport: { height: 900, width: 1_440 } }),
    PACE_HANG_GUARD
  ).finally(() => {
    onReading({ kind: "step", ms: performance.now() - opening, step: "newContext" });
  });
  const draws: number[] = [];
  let closed = false;
  try {
    const page = await timed("newPage", () => context.newPage());
    await timed("setContent", () => page.setContent("<!doctype html><title>pace</title><ol></ol>"));
    for (let index = 1; index <= PACE_DRAWS; index += 1) {
      const ms = await timed(`draw ${index}`, () => page.evaluate(drawPaceList, PACE_LIST));
      draws.push(ms);
      onReading({ draw: index, kind: "pace", ms });
    }
    if (loop) {
      const ms = await timed("plants' loop", () =>
        page.evaluate(timePlantedLoop, PLANT_LOOP_ITERATIONS)
      );
      onReading({ iterations: PLANT_LOOP_ITERATIONS, kind: "loop", ms });
    }
  } finally {
    const closing = performance.now();
    try {
      closed = await closeWithin("the pace's context", context, PACE_HANG_GUARD);
    } finally {
      onReading({ kind: "step", ms: performance.now() - closing, step: "close" });
    }
  }
  if (!closed) throw new Error("the pace's context did not close; no complete pace reading");
  return draws;
}
