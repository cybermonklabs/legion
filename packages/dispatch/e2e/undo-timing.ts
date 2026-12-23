import type { JSHandle } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { resetDatabase } from "./reset";
import { type Browser, type BrowserContext, expect, type Locator, type Page } from "./test";
import { pressKey, type Reading } from "./undo-reading";
import { asUser } from "./users";

export const RUN_PAUSE = 500;

export type ClaimedRun = readonly [first: number, last: number];

export type InputTimes = readonly (readonly number[])[];

export function longestPause(inputs: InputTimes, claimed: readonly ClaimedRun[]): number {
  let longest = 0;
  for (const [first, last] of claimed) {
    const steps = inputs.slice(first, last + 1);
    if (steps.length !== last - first + 1 || steps.some((step) => step.length === 0)) {
      throw new Error(`a step from ${first} to ${last} of a claimed run made no input`);
    }
    const times = steps.flat();
    for (let index = 1; index < times.length; index += 1) {
      longest = Math.max(longest, times[index] - times[index - 1]);
    }
  }
  return longest;
}

const SCENARIO_TRIES = 3;

export async function withinRunPause<T extends { readonly inputs: InputTimes }>(
  browser: Browser,
  page: Page,
  claimed: readonly ClaimedRun[],
  scenario: (page: Page) => Promise<T>,
  afterRuns?: (typed: T) => Promise<void>
): Promise<T> {
  const pauses: number[] = [];
  let context: BrowserContext | undefined;
  let current = page;
  try {
    for (let play = 0; play < SCENARIO_TRIES; play += 1) {
      if (play > 0) {
        if (context === undefined) await current.close();
        else await context.close();
        await resetDatabase();
        context = await asUser(browser, "alice");
        current = await context.newPage();
      }
      const typed = await scenario(current);
      const longest = longestPause(typed.inputs, claimed);
      if (longest <= RUN_PAUSE) {
        await afterRuns?.(typed);
        return typed;
      }
      pauses.push(longest);
    }
  } finally {
    await context?.close();
  }
  throw new Error(
    `no play of ${SCENARIO_TRIES} typed its runs with each input within ${RUN_PAUSE} ms of the one before: ${pauses.join(", ")} ms`
  );
}

const LANDING_KEYS = "fghijklmnopqrstuvwxy".repeat(3);

export async function typeWhileLanding(page: Page, land: () => Promise<void>): Promise<string> {
  let finished = false;
  const landing = land().finally(() => {
    finished = true;
  });
  const typing = (async () => {
    let typed = "";
    for (const letter of LANDING_KEYS) {
      if (finished) return typed;
      await page.keyboard.type(letter, { delay: 50 });
      typed += letter;
    }
    if (finished) return typed;
    throw new Error(`the change had not landed after ${LANDING_KEYS.length} keys`);
  })();
  const [changed, typed] = await Promise.allSettled([landing, typing]);
  if (changed.status === "rejected") throw changed.reason;
  if (typed.status === "rejected") throw typed.reason;
  return typed.value;
}

interface TimedKeys {
  readonly inputs: InputTimes;
  readonly readings: readonly Reading[];
}

interface InputClock {
  readonly node: HTMLTextAreaElement;
  readonly read: () => {
    readonly box: Reading;
    readonly focused: boolean;
    readonly made: number[];
  };
  readonly stop: () => void;
  readonly times: number[];
}

export function inputClock(field: Locator): Promise<JSHandle<InputClock>> {
  return field.evaluateHandle((node): InputClock => {
    if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    const times: number[] = [];
    let pressed: KeyboardEvent | undefined;
    const down = (event: Event) => {
      pressed = event instanceof KeyboardEvent ? event : undefined;
    };
    const up = () => {
      pressed = undefined;
    };
    const record = (event: Event) => {
      const key = pressed !== undefined && !pressed.defaultPrevented ? pressed : undefined;
      pressed = undefined;
      times.push(performance.timeOrigin + (key ?? event).timeStamp);
    };
    const listeners = [
      ["keydown", down],
      ["keyup", up],
      ["input", record],
    ] as const;
    for (const [type, listener] of listeners) node.addEventListener(type, listener, true);
    const stop = () => {
      for (const [type, listener] of listeners) node.removeEventListener(type, listener, true);
    };
    const read = () => ({
      box: { end: node.selectionEnd, start: node.selectionStart, value: node.value },
      focused: node.ownerDocument.activeElement === node,
      made: times.splice(0),
    });
    return { node, read, stop, times };
  });
}

export async function readTimedKeys(
  page: Page,
  field: Locator,
  keys: readonly string[]
): Promise<TimedKeys> {
  const clock = await inputClock(field);
  const inputs: number[][] = [];
  const readings: Reading[] = [];
  for (const key of keys) {
    await pressKey(page, key);
    const { box, made } = await clock.evaluate(({ read }) => read());
    inputs.push(made);
    readings.push(box);
  }
  await clock.evaluate(({ stop }) => stop());
  await clock.dispose();
  return { inputs, readings };
}

export async function shows(locator: Locator): Promise<void> {
  await expect.poll(() => locator.isVisible(), { intervals: [16] }).toBe(true);
}

export async function hides(locator: Locator): Promise<void> {
  await expect.poll(() => locator.isVisible(), { intervals: [16] }).toBe(false);
}

export async function settled(
  check: (within: { timeout: number }) => Promise<unknown>
): Promise<void> {
  await expect(async () => {
    await check({ timeout: 50 });
  }).toPass({ intervals: [16], timeout: expectTimeout });
}

interface QueuedKey {
  readonly key: string;
  readonly taken: number;
  readonly typed: number;
}

export async function queuedKeys(page: Page, field: Locator) {
  const seen = await field.evaluateHandle((node) => {
    const keys: QueuedKey[] = [];
    node.addEventListener("keydown", (event) => {
      if (event instanceof KeyboardEvent) {
        keys.push({ key: event.key, taken: performance.now(), typed: event.timeStamp });
      }
    });
    return keys;
  });
  const cdp = await page.context().newCDPSession(page);
  return {
    read: async (keys: readonly string[]): Promise<QueuedKey[]> => {
      const found = await seen.evaluate(
        (all, wanted) => wanted.map((key) => all.find((entry) => entry.key === key)),
        keys
      );
      return found.map((entry, index) => {
        if (entry === undefined) throw new Error(`${keys[index]} made no keydown`);
        return entry;
      });
    },
    type: (key: string, at = Date.now()): Promise<unknown>[] => {
      const code = `Key${key.toUpperCase()}`;
      const windowsVirtualKeyCode = key.toUpperCase().charCodeAt(0);
      const timestamp = at / 1000;
      return [
        cdp.send("Input.dispatchKeyEvent", {
          code,
          key,
          text: key,
          timestamp,
          type: "keyDown",
          unmodifiedText: key,
          windowsVirtualKeyCode,
        }),
        cdp.send("Input.dispatchKeyEvent", {
          code,
          key,
          timestamp,
          type: "keyUp",
          windowsVirtualKeyCode,
        }),
      ];
    },
  };
}

export async function beginBusyPage(
  page: Page,
  ms: number
): Promise<{ readonly ended: Promise<void> }> {
  const began = Promise.withResolvers<void>();
  await page.exposeFunction("__dispatchBusyPageStarted", () => began.resolve());
  const ended = page.evaluate((busy) => {
    const start = performance.now();
    const report = Reflect.get(window, "__dispatchBusyPageStarted") as () => Promise<void>;
    void report();
    while (performance.now() - start < busy) {}
  }, ms);
  await Promise.race([
    began.promise,
    ended.then(() => {
      throw new Error("the busy page task completed before its start reached the input driver");
    }),
  ]);
  return { ended };
}
