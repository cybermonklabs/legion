import { expect, type Page } from "@playwright/test";

interface WatchedCall {
  readonly url: string;
  readonly sent: number;
  answered?: number;
  failed?: number;
}

interface ArmedAct {
  readonly calls: number;
  readonly presses: number;
  region?: number;
  rows?: number;
  counted?: number;
}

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

export interface ActReadings {
  readonly click: number;
  readonly region: number;
  readonly sent: number;
  readonly answered: number;
  readonly rows: number;
  readonly counted: number | undefined;
}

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
    window.fetch = watching as typeof window.fetch;
  }, route);
}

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

interface ActSnapshot {
  readonly answered: number | null;
  readonly click: number | null;
  readonly counted: number | null;
  readonly failed: number | null;
  readonly region: number | null;
  readonly rows: number | null;
  readonly sent: number | null;
  readonly watching: string;
}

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
