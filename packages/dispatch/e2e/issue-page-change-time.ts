import { expect, type Page } from "@playwright/test";

import { issuePage } from "./issue-page";
import {
  caretInARow,
  caretRowReadId,
  EDIT_LABELS,
  expectOffered,
  menuEntry,
  type NodeRequest,
  nodeWrites,
  nthWrite,
  openRowMenu,
} from "./issue-page-r";
import type { ApiRequests } from "./traffic";

/**
 * The clock the rows of `e2e/issue-page-change-time.e2e.ts` read Graph's changes with: the time
 * from a key press to the first frame that draws what the key changed, and where in that time
 * the server's answer reached the page.
 *
 * Every reading is the page's own `performance.now()`, taken in the page, so no round trip of
 * the test driver is in it. `installChangeClock` adds one init script before the page's first
 * load, so it runs before any script of the page, on every document of the page:
 *
 * - **The key.** A `keydown` listener on `window`, in the capture phase, so it runs before every
 *   handler of the page, records the time of the one key the row arms and of no other, once
 *   (`armKey`: a page global names the chord just before the press).
 * - **The answer.** A wrapper of `window.fetch`: for a `PATCH` of a node's own route,
 *   `/api/v1/issues/{key}/nodes/{id}`, it attaches the first `.then` to the promise `fetch`
 *   returned, before the page's script has it, records the time there - the time the answer
 *   reached the page's script - and gives the page that same promise. The `PATCH`'s `responseEnd`
 *   in the page's Resource Timing entry is read beside it, for reference: the time the answer's
 *   last byte arrived.
 * - **The end frame.** A `requestAnimationFrame` loop, started as the key is armed, records the
 *   time at the first frame after the press whose DOM holds the end the row names (`EndTest`),
 *   taken at the frame's start, before the test runs.
 *
 * The quiet window a row waits out before each press is `traffic.ts`'s `quietFor`: nothing in
 * flight but the live socket, for `QUIET_MS`.
 */

/** One node `PATCH` the page sent after a key was armed, as the fetch wrapper saw it. */
interface ClockWrite {
  /** `performance.now()` in the first callback on the answer, or null until it came. */
  answeredAt: number | null;
  readonly path: string;
  /** `performance.now()` right before the page's call reached `fetch`. */
  readonly sentAt: number;
  status: number | null;
  /** The request's absolute URL, which its Resource Timing entry is named by. */
  readonly url: string;
}

/** What the init script keeps on `window.__dispatchChangeTime`. */
interface ChangeClock {
  /** Arms `chord` and starts the frame loop that tests `holds` at each frame after its press. */
  arm(chord: string, holds: () => true | string): void;
  /** The armed chord, its modifiers in one order (`Alt`, `Control`, `Meta`, `Shift`). */
  chord: string | null;
  /** `performance.now()` at the start of the first frame after the press that held the end. */
  drawnAt: number | null;
  /** Settles at the end frame. */
  ended: Promise<void>;
  /** What the last frame's test answered, or why no frame tested yet, for the failure. */
  held: string;
  /** The armed key event's own `timeStamp`, so a reader sees how late the listener ran. */
  keyAt: number | null;
  /** `performance.now()` in the listener, as the armed key reached the page. */
  pressAt: number | null;
  /** The number of the last arm, which ends the frame loop of every arm before it. */
  run: number;
  writes: ClockWrite[];
}

declare global {
  interface Window {
    __dispatchChangeTime?: ChangeClock;
  }
}

/** The quiet window before each press: no request in flight for 2 s. */
export const QUIET_MS = 2_000;

/** How long a run waits for its end frame, and for each untimed state, before it fails. */
export const END_MS = 30_000;

/** How long a new block takes to be indexed and placed: the block index reads a room write on
 *  the tree artifact's version, and the page's `PATCH` follows the read that holds its rank. */
const PLACED_MS = 90_000;

/** The init script (`installChangeClock`). It runs in the page, so it uses nothing of this
 *  module. */
function changeClock(): void {
  const order = ["Alt", "Control", "Meta", "Shift"];
  const chordOf = (key: string, held: readonly string[]): string =>
    [...order.filter((modifier) => held.includes(modifier)), key].join("+");
  // Resource Timing keeps 250 entries by default and drops every later one, and a page's load
  // and its reads can pass that before the timed press: a dropped entry reads as no
  // `responseEnd`.
  performance.setResourceTimingBufferSize(100_000);
  const clock: ChangeClock = {
    arm: (chord, holds) => {
      clock.run += 1;
      const run = clock.run;
      const parts = chord.split("+");
      clock.chord = chordOf(parts.at(-1) ?? "", parts.slice(0, -1));
      clock.drawnAt = null;
      clock.held = `no press of ${chord} reached the page`;
      clock.keyAt = null;
      clock.pressAt = null;
      clock.writes = [];
      const ended = Promise.withResolvers<void>();
      clock.ended = ended.promise;
      const frame = () => {
        if (clock.run !== run) return;
        const at = performance.now();
        if (clock.pressAt !== null) {
          const answer = holds();
          if (answer === true) {
            clock.drawnAt = at;
            ended.resolve();
            return;
          }
          clock.held = answer;
        }
        requestAnimationFrame(frame);
      };
      requestAnimationFrame(frame);
    },
    chord: null,
    drawnAt: null,
    ended: Promise.resolve(),
    held: "no key was armed",
    keyAt: null,
    pressAt: null,
    run: 0,
    writes: [],
  };
  window.__dispatchChangeTime = clock;
  window.addEventListener(
    "keydown",
    (event) => {
      if (clock.chord === null || clock.pressAt !== null) return;
      const held = order.filter((modifier) => event.getModifierState(modifier));
      if (chordOf(event.key, held) !== clock.chord) return;
      clock.pressAt = performance.now();
      clock.keyAt = event.timeStamp;
    },
    { capture: true }
  );
  const nodeRoute = /^\/api\/v1\/issues\/[^/]+\/nodes\/[^/]+$/;
  const send = window.fetch;
  const wrapped = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const sentAt = performance.now();
    const answer = send.call(window, input, init);
    const request = input instanceof Request ? input : undefined;
    const method = (init?.method ?? request?.method ?? "GET").toUpperCase();
    const url = new URL(request?.url ?? String(input), location.href);
    if (method === "PATCH" && nodeRoute.test(url.pathname)) {
      const write: ClockWrite = {
        answeredAt: null,
        path: url.pathname,
        sentAt,
        status: null,
        url: url.href,
      };
      clock.writes.push(write);
      // The first callback on the answer, attached before the page's script has the promise.
      void answer.then(
        (response) => {
          write.answeredAt = performance.now();
          write.status = response.status;
        },
        () => undefined
      );
    }
    return answer;
  };
  // Bun's types give `fetch` a `preconnect` that the browser's `fetch` has not.
  window.fetch = wrapped as typeof window.fetch;
}

/** Adds the change clock to `page`. Call it before the page's first load: an init script runs
 *  from the next document on. */
export async function installChangeClock(page: Page): Promise<void> {
  await page.addInitScript(changeClock);
}

/** What an `EndTest` is handed: plain data, the read ids it reads the outline by. */
export type EndArg = Readonly<Record<string, string>>;

/**
 * The end of a change, as the page tests it: given `arg`, it answers a test the frame loop puts
 * to the DOM at each frame, which answers `true` where the end holds and otherwise what the DOM
 * holds instead, for the failure. It runs in the page, so it closes over nothing of this module.
 */
export type EndTest = (arg: EndArg) => () => true | string;

/** Arms `chord`: the next press of it is the run's start, and the frame loop tests `end` at each
 *  frame after that press until it holds. */
export async function armKey(page: Page, chord: string, end: EndTest, arg: EndArg): Promise<void> {
  const holds = await page.evaluateHandle(end, arg);
  try {
    await page.evaluate(
      ({ chord, holds }) => {
        const clock = window.__dispatchChangeTime;
        if (clock === undefined) {
          throw new Error(
            "the change clock is not installed: installChangeClock runs before the load"
          );
        }
        clock.arm(chord, holds);
      },
      { chord, holds }
    );
  } finally {
    await holds.dispose();
  }
}

/** What `end` answers of the page now, given `arg`: `true`, or what the DOM holds instead. */
export async function endReading(page: Page, end: EndTest, arg: EndArg): Promise<true | string> {
  const holds = await page.evaluateHandle(end, arg);
  try {
    return await holds.evaluate((test) => test());
  } finally {
    await holds.dispose();
  }
}

/** One timed press, each time in ms from the press as the page's listener read it. */
export interface KeyReading {
  /** When the node `PATCH`'s answer reached the page's script, or null where the page sent no
   *  such `PATCH` after the press, or its answer never came. */
  readonly answerAt: number | null;
  /** The redraw: from that answer to the end frame, or null where `answerAt` is. */
  readonly answerToDrawn: number | null;
  /** How long after the key event's own `timeStamp` the listener ran. */
  readonly keyLag: number;
  /** The `PATCH`'s path, or null where the page sent none after the press. */
  readonly patch: string | null;
  /** From the press to the end frame. */
  readonly pressToDrawn: number;
  /** When the `PATCH`'s answer arrived, by its Resource Timing `responseEnd`, or null where the
   *  page holds no entry of it. */
  readonly responseEndAt: number | null;
  /** The `PATCH`'s answer's status, or null where no answer came. */
  readonly status: number | null;
}

/** The readings of the run the clock ended. */
function readClock(page: Page): Promise<KeyReading> {
  return page.evaluate(() => {
    const clock = window.__dispatchChangeTime;
    const pressAt = clock?.pressAt ?? null;
    const drawnAt = clock?.drawnAt ?? null;
    const keyAt = clock?.keyAt ?? null;
    if (clock === undefined || pressAt === null || drawnAt === null || keyAt === null) {
      throw new Error("the change clock holds no press and end frame to read");
    }
    const write = clock.writes.find((sent) => sent.sentAt >= pressAt);
    const answeredAt = write?.answeredAt ?? null;
    // An entry starts as the request does, which is after the wrapper read `sentAt`; the 1 ms is
    // for the coarse clock, and an earlier write of the same node is seconds before.
    const entry =
      write === undefined
        ? undefined
        : performance
            .getEntriesByType("resource")
            .find((sent) => sent.name === write.url && sent.startTime >= write.sentAt - 1);
    return {
      answerAt: answeredAt === null ? null : answeredAt - pressAt,
      answerToDrawn: answeredAt === null ? null : drawnAt - answeredAt,
      keyLag: pressAt - keyAt,
      patch: write?.path ?? null,
      pressToDrawn: drawnAt - pressAt,
      responseEndAt:
        entry instanceof PerformanceResourceTiming ? entry.responseEnd - pressAt : null,
      status: write?.status ?? null,
    };
  });
}

/**
 * Presses `chord` and reads the time to the first frame where `end` holds. The key is armed
 * right before the press, and the end frame is awaited in the page by one call sent before the
 * press rather than polled, so the driver adds no reads of its own while the page draws the
 * change. `what` names the run, for the failure, which says what the DOM held at the last frame
 * tested.
 */
export async function timeKey(
  page: Page,
  chord: string,
  end: EndTest,
  arg: EndArg,
  what: string
): Promise<KeyReading> {
  await armKey(page, chord, end, arg);
  const ended = page.evaluate(async (ms) => {
    const clock = window.__dispatchChangeTime;
    if (clock === undefined) return "the change clock is not installed";
    const late = Promise.withResolvers<string>();
    const timer = setTimeout(() => late.resolve(clock.held), ms);
    const answer = await Promise.race([clock.ended.then(() => "drawn"), late.promise]);
    clearTimeout(timer);
    return answer;
  }, END_MS);
  await page.keyboard.press(chord);
  expect(await ended, `${what}: no frame drew the change within ${END_MS} ms`).toBe("drawn");
  return readClock(page);
}

/** Waits until nothing but the live socket has been in flight for `QUIET_MS`. */
export async function untilQuiet(traffic: ApiRequests, what: string): Promise<void> {
  await expect
    .poll(() => traffic.quietFor(QUIET_MS), {
      intervals: [100],
      message: `${what}: the page never went quiet for ${QUIET_MS} ms`,
      timeout: END_MS,
    })
    .toBe(true);
}

/** Two rows by their read ids: `above` stands before `below` in the page's order. */
export type RowPair = { readonly above: string; readonly below: string };

/** The two rows of `ids` as the page orders them, read once both are drawn. */
export function pairOrder(page: Page, ids: readonly [string, string]): Promise<RowPair> {
  return issuePage(page).evaluate((root, [one, other]) => {
    const rows = [...root.querySelectorAll("[data-node-row]")].map((row) =>
      row.getAttribute("data-node-read-id")
    );
    return rows.indexOf(one) < rows.indexOf(other)
      ? { above: one, below: other }
      : { above: other, below: one };
  }, ids);
}

/**
 * Where row B (`below`) stands against row A (`above`) in the outline, by the tree's own
 * `aria-level`, tested at each frame. `shape` is the end it holds:
 *
 * - `indented`, the end of an Indent of B: B's `aria-level` is A's plus one, the nearest row above
 *   B at a lower level is A, and the focused element is a contenteditable whose innermost row is
 *   B's - the caret kept in B's text;
 * - `beside`: B stands at A's level and the nearest row above B at its level or lower is A, so B
 *   is A's next sibling with no row between them.
 */
export const pairTest: EndTest =
  ({ above, below, shape }) =>
  () => {
    const root = document.querySelector("[data-issue-page]") ?? document;
    const rows = [...root.querySelectorAll("[data-node-row]")];
    const idOf = (row: Element | undefined) => row?.getAttribute("data-node-read-id") ?? null;
    const name = (id: string | null) =>
      id === above ? "A" : id === below ? "B" : id === null ? "none" : id;
    const a = rows.findIndex((row) => idOf(row) === above);
    const b = rows.findIndex((row) => idOf(row) === below);
    if (a === -1 || b === -1) {
      return `${a === -1 ? "no row of A" : "a row of A"} and ${b === -1 ? "no row of B" : "a row of B"} drawn`;
    }
    const level = (row: Element | undefined) => Number(row?.getAttribute("aria-level") ?? "");
    const aLevel = level(rows[a]);
    const bLevel = level(rows[b]);
    const before = rows.slice(0, b).reverse();
    const lower = idOf(before.find((row) => level(row) < bLevel));
    const atOrLower = idOf(before.find((row) => level(row) <= bLevel));
    const focused = document.activeElement;
    const caret =
      focused instanceof HTMLElement && focused.isContentEditable
        ? idOf(focused.closest("[data-node-row]") ?? undefined)
        : undefined;
    const holds =
      shape === "indented"
        ? bLevel === aLevel + 1 && lower === above && caret === below
        : bLevel === aLevel && atOrLower === above;
    if (holds) return true;
    const caretWords = caret === undefined ? "in no row's text" : `in ${name(caret)}'s text`;
    return (
      `B at aria-level ${bLevel} and A at ${aLevel}; above B, the nearest row at a lower level ` +
      `is ${name(lower)} and the nearest at B's level or lower is ${name(atOrLower)}; the caret ` +
      `is ${caretWords}`
    );
  };

/**
 * Makes a new row under the focused node from its menu's New row under, types `words` in it,
 * leaves its text with Escape, and waits until the page's `PATCH` that places the new block, the
 * write after those `sent` held as the row was made, has been taken. Answers the new node's read
 * id, the `{id}` that `PATCH` names.
 */
export async function newRowUnder(
  page: Page,
  sent: readonly NodeRequest[],
  words: string,
  what: string
): Promise<string> {
  const from = nodeWrites(sent).length;
  await openRowMenu(page, "press", what);
  await expectOffered(page, EDIT_LABELS.edit_new_under, `New row under is grey on ${what}`);
  await menuEntry(page, EDIT_LABELS.edit_new_under).click();
  await expect
    .poll(async () => ({ inRow: await caretInARow(page), readId: await caretRowReadId(page) }), {
      message: `New row under on ${what} puts the caret in no new row`,
    })
    .toEqual({ inRow: true, readId: null });
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");
  const placed = await nthWrite(
    sent,
    from + 1,
    `the page sends no PATCH that places the new row under ${what}`,
    PLACED_MS
  );
  expect(
    (await placed.answer)?.status,
    `the PATCH that places the new row under ${what} is refused`
  ).toBe(200);
  return placed.id;
}

/** `value` in ms to one decimal, or `none`. */
function inMs(value: number | null): string {
  return value === null ? "none" : `${value.toFixed(1)} ms`;
}

/** One run's line of the log: `<label> run <n>: press->drawn 912.4 ms, answer->drawn 81.0 ms,
 *  answer at 831.4 ms, responseEnd at 820.2 ms`, each `none` where the page gave no reading. */
export function runLine(label: string, run: number, reading: KeyReading): string {
  return (
    `${label} run ${run}: press->drawn ${inMs(reading.pressToDrawn)}, ` +
    `answer->drawn ${inMs(reading.answerToDrawn)}, answer at ${inMs(reading.answerAt)}, ` +
    `responseEnd at ${inMs(reading.responseEndAt)}`
  );
}

/** One measure over a width's runs: its readings, smallest first, and the fourth smallest of
 *  them, the statistic the study this repeats reads five runs by, or null where fewer than four
 *  runs gave a reading. */
export interface Spread {
  readonly fourth: number | null;
  readonly sorted: readonly number[];
}

/** The spread of `values`, one per run, null where a run gave no reading. */
export function spreadOf(values: readonly (number | null)[]): Spread {
  const sorted = values.filter((value) => value !== null).sort((a, b) => a - b);
  return { fourth: sorted[3] ?? null, sorted };
}

/** One width's line of the log: `<label> summary: press->drawn [812.0, 850.3, 912.4, 950.1,
 *  990.2] 4th 950.1 ms; answer->drawn [..] 4th 90.3 ms`, each list the runs' readings sorted. */
export function summaryLine(label: string, readings: readonly KeyReading[]): string {
  const measures = [
    ["press->drawn", spreadOf(readings.map((reading) => reading.pressToDrawn))],
    ["answer->drawn", spreadOf(readings.map((reading) => reading.answerToDrawn))],
  ] as const;
  const words = measures.map(
    ([measure, { fourth, sorted }]) =>
      `${measure} [${sorted.map((value) => value.toFixed(1)).join(", ")}] 4th ${inMs(fourth)}`
  );
  return `${label} summary: ${words.join("; ")}`;
}
