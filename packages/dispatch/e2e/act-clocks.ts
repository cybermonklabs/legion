/** Root R43's three clocks of one act, read on the page's own `performance.now()`: how long the
 *  page takes to show that it took a click, to send the read the click asks for, and to draw that
 *  read's rows once it answers.
 *
 *  Every reading is taken inside the page, so none of them carries the time Playwright's own
 *  protocol spends between the test and the browser:
 *
 *  - the click: a `pointerdown` listener in the capture phase of the window, which hears the press
 *    before any handler of the page does;
 *  - the region drawn: the first frame (the `requestAnimationFrame` after a mutation of the
 *    document) in which the element the row names is in the document;
 *  - the read sent and answered: `window.fetch`, wrapped by an init script before any script of
 *    the page runs, records when it is called for the route the row names and when the promise it
 *    hands the page resolves, which is before the page's own handler of that answer runs;
 *  - the rows drawn: the first frame after that answer in which the region holds a row (an entry
 *    of a card's list);
 *  - and, where the row names its words, the first frame in which a control of the region reads
 *    them: the new page's "Show more (N left)", whose number comes from a read of its own.
 *
 *  `installActClocks` runs before the page loads, `armActClocks` before the click, and
 *  `readActClocks` after it, once every reading the row armed has been taken. Nothing here runs
 *  on import. */
import { expect, type Page } from "@playwright/test";

/** One read of the watched route, as the wrapped `fetch` saw it. */
interface WatchedCall {
  readonly url: string;
  readonly sent: number;
  answered?: number;
  failed?: number;
}

/** What one arming watches for, and what it has read so far. Each reading is taken once. */
interface ArmedAct {
  /** How many presses and reads were already recorded when the row armed: the act's are after. */
  readonly calls: number;
  readonly presses: number;
  region?: number;
  rows?: number;
  counted?: number;
}

/** The clocks' own state on the page's window. */
interface ActClockState {
  readonly route: string;
  readonly calls: WatchedCall[];
  readonly presses: number[];
  armed?: ArmedAct;
  disconnect?: () => void;
}

declare global {
  interface Window {
    __actClocks?: ActClockState;
  }
}

/** The readings of one act, each a `performance.now()` of the page, in milliseconds. `counted` is
 *  undefined where the row armed no words to wait for. */
export interface ActReadings {
  readonly click: number;
  readonly region: number;
  readonly sent: number;
  readonly answered: number;
  readonly rows: number;
  readonly counted: number | undefined;
}

/** Records every press and every call of `fetch` for `route` (a pathname) on every document the
 *  page loads from now on. */
export async function installActClocks(page: Page, route: string): Promise<void> {
  await page.addInitScript((watched: string) => {
    const state: ActClockState = { calls: [], presses: [], route: watched };
    window.__actClocks = state;
    window.addEventListener("pointerdown", () => state.presses.push(performance.now()), {
      capture: true,
    });
    const original = window.fetch;
    const watching = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      const sent = performance.now();
      const answer = original.call(window, input, init);
      const address =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      const url = new URL(address, window.location.href);
      if (url.pathname === watched) {
        const call: WatchedCall = { sent, url: url.href };
        state.calls.push(call);
        answer.then(
          () => {
            call.answered = performance.now();
          },
          () => {
            call.failed = performance.now();
          }
        );
      }
      return answer;
    };
    // The DOM's `fetch` carries no member a page calls; the type the suite reads it by is Bun's.
    window.fetch = watching as typeof window.fetch;
  }, route);
}

/** Arms the clocks for the next press: `region` is the selector of the element the act draws,
 *  and `counted`, where it is given, the words of the control the first frame of which is read
 *  too. A mutation of the document asks for the next frame, and that frame reads whatever it
 *  finds then; the observer stops once every reading is taken. */
export async function armActClocks(
  page: Page,
  region: string,
  counted: RegExp | undefined
): Promise<void> {
  await page.evaluate(
    ({ selector, words }) => {
      const state = window.__actClocks;
      if (state === undefined) {
        throw new Error("the page holds no act clocks: installActClocks runs before it loads");
      }
      state.disconnect?.();
      state.disconnect = undefined;
      const counting = words === null ? undefined : new RegExp(words, "u");
      const armed: ArmedAct = { calls: state.calls.length, presses: state.presses.length };
      state.armed = armed;
      let framing = false;
      const observer = new MutationObserver(() => {
        if (framing) return;
        framing = true;
        requestAnimationFrame(() => {
          framing = false;
          if (state.armed !== armed) return;
          const now = performance.now();
          if (state.presses[armed.presses] === undefined) return;
          const drawn = document.querySelector(selector);
          if (drawn === null) return;
          armed.region ??= now;
          if (armed.rows === undefined && state.calls[armed.calls]?.answered !== undefined) {
            if (drawn.querySelector("li li") !== null) armed.rows = now;
          }
          if (counting !== undefined && armed.counted === undefined) {
            const controls = [...drawn.querySelectorAll("button")];
            if (controls.some((control) => counting.test(control.textContent?.trim() ?? ""))) {
              armed.counted = now;
            }
          }
          const done =
            armed.region !== undefined &&
            armed.rows !== undefined &&
            (counting === undefined || armed.counted !== undefined);
          if (done) {
            observer.disconnect();
            state.disconnect = undefined;
          }
        });
      });
      state.disconnect = () => observer.disconnect();
      observer.observe(document, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
    },
    { selector: region, words: counted === undefined ? null : counted.source }
  );
}

/** What the page has read of the act armed last, each reading null until it is taken. */
interface ActSnapshot {
  readonly answered: number | null;
  readonly click: number | null;
  readonly counted: number | null;
  readonly failed: number | null;
  readonly region: number | null;
  readonly rows: number | null;
  readonly sent: number | null;
  /** The route the wrapped `fetch` watches. */
  readonly watching: string;
}

/** The readings of the act armed last, once every one of them is taken; `what` names the act for
 *  the failure, which says which readings are missing. */
export async function readActClocks(page: Page, what: string): Promise<ActReadings> {
  const snapshotActClocks = (): Promise<ActSnapshot | undefined> =>
    page.evaluate(() => {
      const state = window.__actClocks;
      const armed = state?.armed;
      if (state === undefined || armed === undefined) return undefined;
      const call = state.calls[armed.calls];
      return {
        answered: call?.answered ?? null,
        click: state.presses[armed.presses] ?? null,
        counted: armed.counted ?? null,
        failed: call?.failed ?? null,
        region: armed.region ?? null,
        rows: armed.rows ?? null,
        sent: call?.sent ?? null,
        watching: state.route,
      };
    });
  let readings: ActSnapshot | undefined;
  await expect
    .poll(
      async () => {
        readings = await snapshotActClocks();
        if (readings === undefined) return ["the clocks were never armed"];
        if (readings.failed !== null) return [`the read of ${readings.watching} failed`];
        return Object.entries(readings)
          .filter(([name, value]) => value === null && name !== "failed" && name !== "counted")
          .map(([name]) => name);
      },
      { message: `${what}: readings the page never took`, timeout: 30_000 }
    )
    .toEqual([]);
  // A poll whose row has already ended passes without reading, and leaves no readings behind.
  const taken = readings;
  if (taken === undefined || taken.failed !== null) {
    throw new Error(`${what}: the act's readings were never taken`);
  }
  const number = (value: number | null, name: string): number => {
    if (value === null) throw new Error(`${what}: the page took no ${name}`);
    return value;
  };
  return {
    answered: number(taken.answered, "answer"),
    click: number(taken.click, "click"),
    counted: taken.counted ?? undefined,
    region: number(taken.region, "frame of the region"),
    rows: number(taken.rows, "frame of the rows"),
    sent: number(taken.sent, "read"),
  };
}

/** Waits until the frame of the counted words is read, for an act armed with them, and answers
 *  its time from the click. */
export async function readCountTime(page: Page, what: string): Promise<number> {
  await expect
    .poll(
      () =>
        page.evaluate(() => {
          const armed = window.__actClocks?.armed;
          return armed?.counted !== undefined;
        }),
      { message: `${what}: the control never drew its count`, timeout: 30_000 }
    )
    .toBe(true);
  const readings = await readActClocks(page, what);
  if (readings.counted === undefined) {
    throw new Error(`${what}: the act was armed with no words to count`);
  }
  return readings.counted - readings.click;
}
