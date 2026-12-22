/** When `textarea-undo.e2e.ts`'s keys were typed, and how soon its next key goes: the longest
 *  pause of one typed run (RUN_PAUSE), each key's inputs timed when it was typed (`inputClock`),
 *  the bounded plays of a row that claims a run whole (`withinRunPause`), letters typed while a
 *  change lands (`typeWhileLanding`), the 16 ms waits that decide the next key (`settled`), and
 *  keys Chromium's DevTools protocol types with their own time while the page is busy
 *  (`queuedKeys`). */
import type { JSHandle } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { resetDatabase } from "./reset";
import { type Browser, type BrowserContext, expect, type Locator, type Page } from "./test";
import { pressKey, type Reading } from "./undo-reading";
import { asUser } from "./users";

/** The longest pause between two keys of one typed run (R1): prosemirror-history's
 *  `newGroupDelay`, by which the box's history groups its inputs, each timed when its key was
 *  typed (`inputClock`). */
export const RUN_PAUSE = 500;

/** A typed run a row claims whole: the indexes of its first and last steps, or keys, both
 *  included. */
export type ClaimedRun = readonly [first: number, last: number];

/** When the inputs of each step, or key, of a row's typing were typed (`inputClock`). */
export type InputTimes = readonly (readonly number[])[];

/** The longest pause, by `inputs`, between two inputs of one of the `claimed` runs: a typed run
 *  (R1) has none longer than RUN_PAUSE. Fails on a claimed step that made no input, since no pause
 *  could be read of it. */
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

/** How many fresh scenarios `withinRunPause` plays before it fails for want of one whose claimed
 *  runs each came within a run's pause. */
const SCENARIO_TRIES = 3;

/** Plays `scenario` until a play types each of its `claimed` runs with no pause longer than
 *  RUN_PAUSE between two inputs, and answers what that play typed. A slower play typed no run by
 *  R1's own terms, so what its undo did shows nothing of R1, and it is read neither as a pass nor
 *  as a fault. The first play is on the row's own page; each later one closes the page before it,
 *  empties the database (`resetDatabase`) and plays on the page of a context of its own signed in
 *  as alice (`asUser`), so its seed, its page and its box's history are all new. `afterRuns`,
 *  where given, goes on with the play whose runs came within the pause, on its page and before
 *  that page's context closes: what a row does after its timed runs that needs them whole. Fails
 *  when none of SCENARIO_TRIES plays does, naming the longest pause of each. */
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

/** What a row types, a letter a key, while it waits for a change to land between two keys. */
const LANDING_KEYS = "fghijklmnopqrstuvwxy".repeat(3);

/** Starts `land` and types at most 60 letters (`LANDING_KEYS.length`) into whatever holds the focus
 *  while the action and its settled page assertions are pending. Answers the letters typed once
 *  both have finished; the caller then types its next key after the observed change. The caller
 *  records input times with `inputClock`, and `withinRunPause` checks the gaps against RUN_PAUSE.
 *  Fails if the change is still pending after the last letter, joining both promises on failure
 *  too, so neither an action nor a key is left running. */
export async function typeWhileLanding(page: Page, land: () => Promise<void>): Promise<string> {
  let finished = false;
  const landing = land().finally(() => {
    finished = true;
  });
  const typing = (async () => {
    let typed = "";
    for (const letter of LANDING_KEYS) {
      if (finished) return typed;
      // Pace real keys so the finite supply covers a server round trip without a typing pause.
      await page.keyboard.type(letter, { delay: 50 });
      typed += letter;
    }
    if (finished) return typed;
    throw new Error(`the change had not landed after ${LANDING_KEYS.length} keys`);
  })();
  // Observe rejection at once; `finished` stops typing after the current key even on failure.
  const [changed, typed] = await Promise.allSettled([landing, typing]);
  if (changed.status === "rejected") throw changed.reason;
  if (typed.status === "rejected") throw typed.reason;
  return typed.value;
}

/** What `readTimedKeys` read: when each key's inputs were typed, and the box after each key. */
interface TimedKeys {
  readonly inputs: InputTimes;
  readonly readings: readonly Reading[];
}

/** What `inputClock` keeps in the page: the box, the times read since the caller last emptied
 *  them, a read of the box, its focus and those times, which it empties, and the listeners'
 *  removal. */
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

/** Times the direct keyboard inputs used in the claimed runs. The first input after the latest
 *  keydown, before keyup, takes that keydown's `timeStamp` if it was not cancelled; any other input
 *  takes its own. Each stamp is converted with the page's fixed time origin. This recorder does
 *  not reproduce `typedTime`'s input matching or focus rules in
 *  `features/conversation/textarea-history.ts`. A busy page can handle keys late; these runs are
 *  timed by when their keys were typed (R1). `times` holds each time read since the caller last
 *  emptied it, `stop` takes the listeners off, and `node` is the box itself, which a row reads
 *  through the handle rather than by looking the box up again: in a large page the look-up's
 *  accessibility query can take longer than a run's pause. */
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

/** Presses each of `keys` as `readKeys` does, reading `field` and when each input the key made
 *  was typed (`inputClock`), in one read. */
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

/** Waits until `locator` shows, read every 16 ms rather than on Playwright's web-first schedule,
 *  whose waits grow to 500 ms: the read decides how soon the row's next key goes. */
export async function shows(locator: Locator): Promise<void> {
  await expect.poll(() => locator.isVisible(), { intervals: [16] }).toBe(true);
}

/** Waits until `locator` no longer shows, read every 16 ms as `shows` reads it: the read decides
 *  how soon the row's next key goes. */
export async function hides(locator: Locator): Promise<void> {
  await expect.poll(() => locator.isVisible(), { intervals: [16] }).toBe(false);
}

/** Runs `check`, a web-first assertion given a short timeout of its own, until it passes, every
 *  16 ms rather than on Playwright's web-first schedule, whose waits grow to 500 ms: the check
 *  decides how soon the row's next key goes. Gives up where the suite's own assertions do. */
export async function settled(
  check: (within: { timeout: number }) => Promise<unknown>
): Promise<void> {
  await expect(async () => {
    await check({ timeout: 50 });
  }).toPass({ intervals: [16], timeout: expectTimeout });
}

/** One key a test types through Chromium's DevTools protocol, and the page's two clocks of it. */
interface QueuedKey {
  readonly key: string;
  /** When the page took the keydown, by `performance.now()`. */
  readonly taken: number;
  /** When the key was typed: the keydown's own `timeStamp`, on the same clock. */
  readonly typed: number;
}

/** Types keys into what holds the page's focus through Chromium's DevTools protocol, each stamped
 *  with when it was sent and none waiting for the page, so keys typed while the page is busy queue
 *  behind it as a person's keys do; and reads each keydown's two clocks off `field`. */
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
    /** The keydown of each of `keys`, in that order. */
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
    /** Sends `key` now, and answers the sends, which settle once the page has taken it. */
    type: (key: string): Promise<unknown>[] => {
      const code = `Key${key.toUpperCase()}`;
      const windowsVirtualKeyCode = key.toUpperCase().charCodeAt(0);
      const timestamp = Date.now() / 1000;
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

/** Holds the page's main thread for `ms`, as a long render holds it; the row does not wait for it
 *  before its next keys. */
export function busyPage(page: Page, ms: number): Promise<void> {
  return page.evaluate((busy) => {
    const start = performance.now();
    while (performance.now() - start < busy) {
      // The page's main thread is held.
    }
  }, ms);
}
