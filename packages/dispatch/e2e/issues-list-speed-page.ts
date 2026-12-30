import { Buffer } from "node:buffer";
import { setTimeout as sleep } from "node:timers/promises";

import { expect, type CDPSession, type Page } from "@playwright/test";
import { settledValue } from "./settled";
import { LOADS, nearestRank, type Visit } from "./issues-list-speed";
import { expectQueriesSettled, isLiveSocket, watchApiRequests } from "./traffic";

export interface SpeedEventReading {
  readonly started: boolean;
  readonly events: number;
}

declare global {
  interface Window {
    __dispatchSpeedEvents?: SpeedEventReading;
  }
}

export async function watchSpeedEvents(page: Page, after = 0) {
  await page.addInitScript((since) => {
    const reading = { started: false, events: 0 };
    const ids = new Set<string>();
    const boundary = BigInt(since);
    window.__dispatchSpeedEvents = reading;
    window.__dispatchObserveEventFeed = (id) => {
      if (id === undefined) {
        reading.started = true;
      } else if (BigInt(id) > boundary) {
        ids.add(id);
        reading.events = ids.size;
      }
    };
  }, after);
  return () =>
    page.evaluate(() => {
      const reading = window.__dispatchSpeedEvents;
      if (reading === undefined) throw new Error("The page has no live event observer");
      return reading;
    });
}

export function expectLiveEvents(delivered: SpeedEventReading, after = 0): void {
  expect(delivered.started, "the measured tab subscribed to the real event stream").toBe(true);
  expect(delivered.events, "the measured tab received new live events").toBeGreaterThan(after);
}

export async function observeLiveEvents(read: () => Promise<SpeedEventReading>): Promise<SpeedEventReading> {
  await expect.poll(async () => (await read()).events, {
    message: "the measured tab received new live events",
    timeout: 5_000,
  }).toBeGreaterThan(0);
  const delivered = await read();
  expectLiveEvents(delivered);
  return delivered;
}

export type Presses = "all" | "view" | "none";

export async function pressAfterLoad(
  page: Page,
  presses: Presses,
  hold?: { arm(): void; finished(): Promise<void> },
  beforeView?: () => void
): Promise<Record<string, PressReading>> {
  const timed: Record<string, PressReading> = {};
  if (presses === "all") {
    const [first, second, third] = await settledRowKeys(page);
    if (first === undefined || second === undefined || third === undefined) {
      throw new Error("the first screen holds fewer than three rows");
    }
    const point = await pointOutsideLinks(page, first);
    if (point === undefined) throw new Error(`the row ${first} has no point outside its links`);
    timed.click = await timePress(
      page,
      { type: "pointerdown" },
      { key: first, kind: "focus" },
      () => page.mouse.click(point.x, point.y)
    );
    timed.j = await timePress(
      page,
      { key: "j", type: "keydown" },
      { key: second, kind: "focus" },
      () => page.keyboard.press("j")
    );
    timed.shiftJ = await timePress(
      page,
      { key: "J", shiftKey: true, type: "keydown" },
      { above: third, below: second, kind: "order" },
      () => page.keyboard.press("Shift+J")
    );
  }
  if (presses !== "none") {
    const before = await settledRowKeys(page);
    const button = page.getByRole("group", { name: "Issues view" })
      .getByRole("button", { exact: true, name: "Triage" });
    timed.view = await timePress(
      page,
      { type: "pointerdown" },
      { before, kind: "view", name: "Triage" },
      async () => {
        beforeView?.();
        hold?.arm();
        await button.click();
      }
    );
    await hold?.finished();
  }
  return timed;
}

/** The effect whose first frame ends a press. */
type PressEffect =
  | { readonly kind: "focus"; readonly key: string }
  | { readonly kind: "order"; readonly above: string; readonly below: string }
  | { readonly kind: "view"; readonly name: string; readonly before: readonly string[] };

/** The event a press is timed from. */
interface PressTrigger {
  readonly type: "keydown" | "pointerdown";
  readonly key?: string;
  readonly shiftKey?: boolean;
}

/** What the page answers for one armed press. */
interface PressAnswer {
  readonly ms: number | null;
  readonly frameMs?: number;
  readonly timeStamp?: number;
  readonly problem?: string;
}

/** What a press answered: the milliseconds from its event's `timeStamp` to the task after the
 *  first frame that showed its effect, or null with the reason; the same to that frame's own
 *  callback; and the Event Timing duration of its event where Chromium reported one, a reading
 *  beside it. */
export interface PressReading extends PressAnswer {
  readonly eventTimingMs?: number;
}

/** One load as the page timed it, from the navigation's start. */
export interface LoadReading {
  readonly elementTimingMs: number | null;
  readonly lcpMs: number | null;
  readonly cls: number;
  readonly rowsDrawn: boolean;
}

interface ArmedPress {
  readonly trigger: PressTrigger;
  readonly effect: PressEffect;
  readonly timeoutMs: number;
}

/** The state the probes keep in the page. */
interface SpeedProbes {
  readonly elements: { readonly renderTime: number; readonly loadTime: number }[];
  readonly paints: number[];
  readonly shifts: { readonly value: number; readonly startTime: number }[];
  readonly events: {
    readonly name: string;
    readonly startTime: number;
    readonly duration: number;
  }[];
  arm(press: ArmedPress): void;
  pressed(): Promise<PressAnswer>;
}

declare global {
  interface Window {
    /** The probes of check c-fast (`e2e/issues-list-speed-page.ts`). */
    __issuesListSpeed?: SpeedProbes;
  }
}

/** Installs the probes before any script of the page runs: every document `page` loads from now
 *  on carries them. */
export async function installProbes(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const observe = (type: string, take: (entry: PerformanceEntry) => void): void => {
      try {
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) take(entry);
        }).observe({ buffered: true, durationThreshold: 16, type } as PerformanceObserverInit);
      } catch {
        // An entry type this engine does not report leaves its reading empty, which the row
        // reads as a missing measurement rather than as a pass.
      }
    };
    const shown = (element: Element | null | undefined): element is Element =>
      element instanceof Element &&
      element.checkVisibility({ opacityProperty: true, visibilityProperty: true });
    const rowKeys = (): string[] =>
      [...document.querySelectorAll("[data-issue-row]")]
        .filter(shown)
        .map((row) => row.getAttribute("data-issue-row") ?? "");
    const effectShows = (effect: PressEffect): boolean => {
      if (effect.kind === "focus") {
        const row = document.activeElement?.closest("[data-issue-row]");
        return shown(row) && row.getAttribute("data-issue-row") === effect.key;
      }
      if (effect.kind === "order") {
        const keys = rowKeys();
        const at = keys.indexOf(effect.above);
        return at !== -1 && keys[at + 1] === effect.below;
      }
      const chip = [...document.querySelectorAll('[aria-label="Issues view"] [aria-pressed="true"]')].find(
        (element) =>
          (element.getAttribute("aria-label") ?? element.textContent ?? "").trim() ===
            effect.name && shown(element)
      );
      if (chip === undefined) return false;
      const loading = [...document.querySelectorAll('[role="status"][aria-busy="true"]')].some(
        shown
      );
      const keys = rowKeys();
      return loading || (keys.length > 0 && keys.join(" ") !== effect.before.join(" "));
    };

    let armed:
      | {
          readonly press: ArmedPress;
          readonly promise: Promise<PressAnswer>;
          readonly resolve: (answer: PressAnswer) => void;
          timeStamp?: number;
        }
      | undefined;
    const probes: SpeedProbes = {
      arm(press) {
        const completion = Promise.withResolvers<PressAnswer>();
        const deadline = setTimeout(
          () => completion.resolve({ ms: null, problem: "the press produced no result frame" }),
          press.timeoutMs
        );
        armed = {
          press,
          promise: completion.promise,
          resolve(answer) {
            clearTimeout(deadline);
            completion.resolve(answer);
          },
        };
      },
      elements: [],
      events: [],
      paints: [],
      pressed() {
        return armed?.promise ?? Promise.resolve({ ms: null, problem: "no press armed" });
      },
      shifts: [],
    };
    window.__issuesListSpeed = probes;

    observe("element", (entry) => {
      if (!("identifier" in entry) || entry.identifier !== "issues-list-first-row") return;
      const renderTime = "renderTime" in entry ? Number(entry.renderTime) : 0;
      const loadTime = "loadTime" in entry ? Number(entry.loadTime) : 0;
      probes.elements.push({ loadTime, renderTime });
    });
    observe("largest-contentful-paint", (entry) => probes.paints.push(entry.startTime));
    observe("layout-shift", (entry) => {
      if ("hadRecentInput" in entry && entry.hadRecentInput === true) return;
      const value = "value" in entry ? Number(entry.value) : 0;
      probes.shifts.push({ startTime: entry.startTime, value });
    });
    observe("event", (entry) =>
      probes.events.push({ duration: entry.duration, name: entry.name, startTime: entry.startTime })
    );

    const check = (): void => {
      const current = armed;
      if (current?.timeStamp === undefined) return;
      const since = current.timeStamp;
      if (performance.now() - since > current.press.timeoutMs) {
        current.resolve({ ms: null, problem: "no frame showed the effect", timeStamp: since });
        return;
      }
      if (!effectShows(current.press.effect)) {
        requestAnimationFrame(check);
        return;
      }
      const frameMs = performance.now() - since;
      const after = new MessageChannel();
      after.port1.onmessage = () => {
        after.port1.close();
        after.port2.close();
        current.resolve({ frameMs, ms: performance.now() - since, timeStamp: since });
      };
      after.port2.postMessage(0);
    };
    const onPress = (event: Event): void => {
      const current = armed;
      if (current === undefined || current.timeStamp !== undefined) return;
      const trigger = current.press.trigger;
      if (event.type !== trigger.type) return;
      if (event instanceof KeyboardEvent) {
        if (event.key !== trigger.key || event.shiftKey !== (trigger.shiftKey ?? false)) return;
      }
      current.timeStamp = event.timeStamp;
      requestAnimationFrame(check);
    };
    window.addEventListener("keydown", onPress, { capture: true });
    window.addEventListener("pointerdown", onPress, { capture: true });
  });
}

/** The rows the page shows, in order, read once two reads a poll apart agree. */
export function settledRowKeys(page: Page): Promise<string[]> {
  return settledValue("the rows of /issues", () =>
    // The rows the page shows now; settledValue reads them until two reads agree.
    page.evaluate(() =>
      [...document.querySelectorAll("[data-issue-row]")]
        .filter((row) => row.checkVisibility({ opacityProperty: true, visibilityProperty: true }))
        .map((row) => row.getAttribute("data-issue-row") ?? "")
    )
  );
}

/** Waits up to `waitMs` for the first row to draw, then reads the load's entries once two reads
 *  a poll apart agree: the first row's Element Timing (null where the load gave none, which
 *  counts as a failure), the largest contentful paint before any press, and the cumulative
 *  layout shift by web-vitals' session windows (1 s gaps, 5 s at most). */
export async function measureLoad(page: Page, waitMs: number): Promise<LoadReading> {
  let rowsDrawn = true;
  try {
    await page.locator("[data-issue-row]").first().waitFor({ state: "visible", timeout: waitMs });
  } catch {
    rowsDrawn = false;
  }
  const entries = await settledValue("the load's paint entries", () =>
    // The observers' entries now; settledValue reads them until two reads agree.
    page.evaluate(() => {
      const probes = window.__issuesListSpeed;
      return {
        elements: probes?.elements ?? [],
        paints: probes?.paints ?? [],
        shifts: probes?.shifts ?? [],
      };
    })
  );
  const first = entries.elements[0];
  let cls = 0;
  let session = 0;
  let sessionStart = Number.NEGATIVE_INFINITY;
  let previous = Number.NEGATIVE_INFINITY;
  for (const shift of entries.shifts) {
    if (shift.startTime - previous > 1_000 || shift.startTime - sessionStart > 5_000) {
      session = 0;
      sessionStart = shift.startTime;
    }
    session += shift.value;
    previous = shift.startTime;
    cls = Math.max(cls, session);
  }
  return {
    cls,
    elementTimingMs: first === undefined ? null : first.renderTime || first.loadTime,
    lcpMs: entries.paints.length === 0 ? null : entries.paints[entries.paints.length - 1],
    rowsDrawn,
  };
}

/** Times one press: arms the probe for `trigger` and `effect`, runs `act`, which makes the press,
 *  and answers what the page timed. An effect no frame shows within `timeoutMs` is a press with
 *  no time, which fails its bound. */
export async function timePress(
  page: Page,
  trigger: PressTrigger,
  effect: PressEffect,
  act: () => Promise<void>,
  timeoutMs = 10_000
): Promise<PressReading> {
  // Arming reads nothing back: it sets the probe that the press's own event starts.
  await page.evaluate((press: ArmedPress) => window.__issuesListSpeed?.arm(press), {
    effect,
    timeoutMs,
    trigger,
  });
  await act();
  // The press's answer, which the page gives once a frame shows the effect or its bound ends.
  return page.evaluate(async (type: PressTrigger["type"]) => {
    const probes = window.__issuesListSpeed;
    if (probes === undefined) return { ms: null, problem: "the page holds no probes" };
    const answer = await probes.pressed();
    const timing = probes.events.find(
      (entry) =>
        entry.name === type &&
        answer.timeStamp !== undefined &&
        Math.abs(entry.startTime - answer.timeStamp) < 1
    );
    return { ...answer, eventTimingMs: timing?.duration };
  }, trigger.type);
}

/** A point inside the row of `key` that no link or control covers, so a click there is a
 *  click on the row outside its links; undefined where the row has none. */
export function pointOutsideLinks(
  page: Page,
  key: string
): Promise<{ readonly x: number; readonly y: number } | undefined> {
  // The row's place now, which the press that follows clicks at.
  return page.evaluate((key: string) => {
    const row = document.querySelector(`[data-issue-row="${CSS.escape(key)}"]`);
    if (row === null) return undefined;
    const box = row.getBoundingClientRect();
    const y = box.top + box.height / 2;
    for (let x = box.right - 4; x > box.left; x -= 8) {
      const hit = document.elementFromPoint(x, y);
      if (hit === null || !row.contains(hit)) continue;
      if (hit.closest('a, button, input, select, textarea, [role="button"], [role="link"]'))
        continue;
      return { x, y };
    }
    return undefined;
  }, key);
}

/** Scroll one viewport per frame until the named row enters the W7 table's scroll box.
 *  Rows can grow when their rank explanation arrives. */
export async function scrollListRows(page: Page, rows: number, timeoutMs: number): Promise<void> {
  // The scroll's answer, which the row fails on where the list never grew to the distance.
  const reached = await page.evaluate(
    async ({ rows, timeoutMs }) => {
      const box = document.querySelector('[data-testid="issues-across-scroll"]');
      if (!(box instanceof HTMLElement)) return "no Issues scroll box is drawn";
      const selector = `[data-issue-row][data-index="${rows - 1}"]`;
      const started = performance.now();
      while (performance.now() - started < timeoutMs) {
        const row = box.querySelector(selector)?.getBoundingClientRect();
        const viewport = box.getBoundingClientRect();
        if (row !== undefined && row.top < viewport.bottom && row.bottom > viewport.top) {
          return "reached";
        }
        box.scrollTop += box.clientHeight;
        const frame = Promise.withResolvers<void>();
        requestAnimationFrame(() => frame.resolve());
        await frame.promise;
      }
      return `row index ${rows - 1} never entered the scroll box (scrollTop ${box.scrollTop})`;
    },
    { rows, timeoutMs }
  );
  if (reached !== "reached") throw new Error(`the scroll to row ${rows} failed: ${reached}`);
}

/** The tab's work since it was watched: every request it sent but its live socket's upgrade,
 *  those under `/api/`, its list reads, the bytes it received (every response's encoded length
 *  and every socket frame's payload bytes), and its main thread's busy time (`TaskDuration`). */
export interface Work {
  readonly requests: number;
  readonly apiRequests: number;
  readonly listReads: number;
  readonly bytes: number;
  readonly busyMs: number;
}

export interface WorkSamples {
  readonly loads: readonly (Work & { readonly visit: Visit })[];
}

export function expectWorkReading(work: Work, where: string): void {
  for (const field of ["requests", "apiRequests", "listReads", "bytes", "busyMs"] as const) {
    expect(Number.isFinite(work[field]), `${where}: ${field} is a finite reading`).toBe(true);
    expect(work[field], `${where}: ${field} is nonnegative`).toBeGreaterThanOrEqual(0);
  }
}

export function expectWorkSamples(file: WorkSamples, where: string): void {
  expect(file.loads, `${where}: every load counted, none skipped`).toHaveLength(2 * LOADS);
  for (const visit of ["first", "later"] as const) {
    const loads = file.loads.filter((load) => load.visit === visit);
    expect(loads, `${where}: every ${visit} load counted, none skipped`).toHaveLength(LOADS);
    for (const [index, load] of loads.entries()) {
      expectWorkReading(load, `${where}, ${visit} sample ${index}`);
    }
  }
}

export function compareWork(file: WorkSamples, base: WorkSamples) {
  return (["first", "later"] as const).map((visit) => {
    const current = file.loads.filter((load) => load.visit === visit);
    const today = base.loads.filter((load) => load.visit === visit);
    const median = (loads: readonly Work[], field: "bytes" | "busyMs") =>
      nearestRank(loads.map((load) => load[field]), 0.5);
    const requests = current.map((load) => load.requests).sort((left, right) => left - right);
    const requestsToday = today.map((load) => load.requests).sort((left, right) => left - right);
    const sameRequests =
      requests.length === requestsToday.length &&
      requests.every((count, index) => count === requestsToday[index]);
    const bytesRatio = median(current, "bytes") / median(today, "bytes");
    const busyRatio = median(current, "busyMs") / median(today, "busyMs");
    expect(Number.isFinite(bytesRatio), `${visit}: the bytes ratio is finite`).toBe(true);
    expect(Number.isFinite(busyRatio), `${visit}: the busy-time ratio is finite`).toBe(true);
    return {
      busyRatio,
      bytesRatio,
      requests,
      requestsToday,
      sameRequests,
      visit,
    };
  });
}

export async function measureScrollWork(
  page: Page,
  cdp: CDPSession,
  route: string,
  rows: number,
  waitMs: number,
  ready?: () => Promise<void>
): Promise<Work> {
  const work = await watchWork(page, cdp);
  const traffic = watchApiRequests(page);
  await page.goto(route, { waitUntil: "commit" });
  await expectQueriesSettled(page, traffic, async () => {
    await page.locator("[data-issue-row]").first().waitFor({ state: "visible", timeout: waitMs });
    await ready?.();
    await scrollListRows(page, rows, waitMs);
  });
  return work();
}

/** Starts counting the work of `page` on its R2 session `cdp`, before the page loads anything,
 *  and answers the read of what it did since. */
export async function watchWork(page: Page, cdp: CDPSession): Promise<() => Promise<Work>> {
  let requests = 0;
  let apiRequests = 0;
  let listReads = 0;
  let bytes = 0;
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (isLiveSocket(url)) return;
    requests += 1;
    if (url.pathname.startsWith("/api/")) apiRequests += 1;
    if (url.pathname === "/api/v2/issues") listReads += 1;
  });
  cdp.on("Network.loadingFinished", (event) => {
    bytes += event.encodedDataLength;
  });
  cdp.on("Network.webSocketFrameReceived", (event) => {
    // CDP gives opcode 1 as UTF-8 text and every other opcode as base64.
    bytes += Buffer.byteLength(
      event.response.payloadData,
      event.response.opcode === 1 ? "utf8" : "base64"
    );
  });
  await cdp.send("Performance.enable");
  /** The renderer's main-thread task time so far, in seconds (`TaskDuration`). */
  const taskSeconds = async (): Promise<number> => {
    const { metrics } = await cdp.send("Performance.getMetrics");
    const value = metrics.find((metric) => metric.name === "TaskDuration")?.value;
    if (value === undefined || !Number.isFinite(value) || value < 0) {
      throw new Error("Performance.getMetrics needs a finite, nonnegative TaskDuration");
    }
    return value;
  };
  const before = await taskSeconds();
  return async () => ({
    apiRequests,
    busyMs: ((await taskSeconds()) - before) * 1_000,
    bytes,
    listReads,
    requests,
  });
}

/** Holds the newly selected Triage view's first read for `ms`, before it reaches the server.
 *  A refresh of All cannot consume the hold. `finished` proves that the new view did read. */
export async function holdNextListRead(
  page: Page,
  ms: number
): Promise<{ arm(): void; finished(): Promise<void> }> {
  let armed = false;
  const done = Promise.withResolvers<void>();
  await page.route(
    (url) =>
      url.pathname === "/api/v2/issues" && url.searchParams.getAll("status").includes("triage"),
    async (route) => {
      if (armed) {
        armed = false;
        // The hold is control (e)'s claim itself: the new view's read answers one second late.
        await sleep(ms);
        await route.continue();
        done.resolve();
      } else {
        await route.continue();
      }
    }
  );
  return {
    arm: () => {
      armed = true;
    },
    async finished() {
      const timer = new AbortController();
      // This bounded race detects a cached view or a press that made no new view read. Its timer
      // stops once the race is decided, so no 10 s sleep outlives a read that came.
      const timeout = sleep(10_000, undefined, { signal: timer.signal }).then(() => {
        throw new Error("the changed view sent no held Triage read");
      });
      try {
        await Promise.race([done.promise, timeout]);
      } finally {
        // Promise.race holds a rejection handler on `timeout`, so the abort's rejection is handled.
        timer.abort();
      }
    },
  };
}
