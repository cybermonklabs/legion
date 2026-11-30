import { WRITE_KEY_HEADER } from "@legion/contracts";
import { type CDPSession, expect, type Page, type Request, type Route } from "@playwright/test";

import type { DispatchEvent } from "../web/src/api/types";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { issuePage } from "./issue-page";
import { treePath, treeReadRoute } from "./issue-page-t-tree";
import type { ApiRequests } from "./traffic";

/**
 * The clock, route holds, request/socket watchers, stability checks and refusal timers for
 * `e2e/issue-page-change-time.e2e.ts`.
 *
 * Every timing reading is taken inside the page on `performance.now()`, so no round trip of the
 * Playwright driver is in it. `installChangeClock` registers one init script before the page's
 * first load:
 *
 * - **Key timing (`armKey`, `armTwoKeys`).** A capture-phase `keydown` listener records each armed
 *   press. The frame loop checks each end condition only after an outline DOM mutation follows
 *   that key's own press. The clock records the first eligible frame where the condition holds.
 * - **Requests (`window.fetch` wrapper).** Records every `/api/` request's method, URL, pathname,
 *   `Dispatch-Write-Key` header, `sentAt`, `answeredAt`, `status`, and for `GET …/tree?kind=prose`
 *   responses the node ids that carry a non-null `rank` and numeric `placement_seq`. Resource
 *   Timing `responseEnd` is resolved against `performance.getEntriesByType("resource")`.
 * - **Live socket frames (`window.WebSocket` wrapper).** Records every `type: "event"` frame on
 *   `/ws/live` with its `at`, `type`, `issueKey`, `actor`, `artifactId` and `writeKey`.
 *
 * - **CPU slowdown.** `calibrateCpu` times a fixed loop in a separate `page.evaluate` before each
 *   slowed run. The slowed line reports the ratio to the unthrottled loop at that width.
 *   A ratio below `CPU_RATIO_SHARE` times the requested rate fails the row.
 * - **Refusal & stability loops.** `watchRefusal412FirstEnd`, `watchRefusal412SecondEnd`,
 *   `watchRefusal409` and `expectRowStableFor` run inside `page.evaluate` on
 *   `requestAnimationFrame` so frame-accurate timing and 3 s stability checks pay no driver round
 *   trip and use no fixed sleeps.
 */

/** One `/api/` request recorded by the init script's `fetch` wrapper. */
export interface ClockRequest {
  answeredAt: number | null;
  readonly id: number;
  readonly method: string;
  readonly pathname: string;
  rankedIds: string[] | null;
  readonly search: string;
  readonly sentAt: number;
  status: number | null;
  readonly url: string;
  readonly writeKey: string | null;
}

/** `ClockRequest` with its Resource Timing `responseEnd` resolved. */
export interface ResolvedClockRequest extends ClockRequest {
  readonly responseEnd: number | null;
}

/** One `/ws/live` event frame recorded by the init script's `WebSocket` wrapper. */
export interface ClockFrame {
  readonly actor: {
    readonly act?: unknown;
    readonly id?: string;
    readonly kind?: string;
  } | null;
  readonly artifactId: string | null;
  readonly at: number;
  readonly issueKey: string | null;
  readonly type: DispatchEvent["type"] | "";
  readonly writeKey: string | null;
}

/** What the init script keeps on `window.__dispatchChangeTime`. */
interface ChangeClock {
  arm(chord: string, holds: () => true | string): void;
  armTwo(
    firstChord: string,
    firstHolds: () => true | string,
    secondChord: string,
    secondHolds: () => true | string
  ): void;
  chord: string | null;
  drawnAt: number | null;
  ended: Promise<void>;
  frames: ClockFrame[];
  held: string;
  nextId: number;
  pressAt: number | null;
  requests: ClockRequest[];
  run: number;
  secondChord: string | null;
  secondDrawnAt: number | null;
  secondEnded: Promise<void>;
  secondHeld: string;
  secondPressAt: number | null;
}

declare global {
  interface Window {
    __dispatchChangeTime?: ChangeClock;
  }
}

/** The gate bound for every change and refusal end: 200 ms at the fourth smallest of five runs. */
export const GATE_MS = 200;

/** Minimum measured CPU slowdown as a share of the requested rate. */
const CPU_RATIO_SHARE = 0.75;

/** How many runs each width takes. */
export const RUNS = 5;

/** The quiet window before each press: no request in flight for 2 s. */
const QUIET_MS = 2_000;

/** How long after an answer is released the row must stay unchanged and requests are counted. */
export const ANSWER_WINDOW_MS = 3_000;

/** How long a run waits for its end frame, and for each untimed state, before it fails. */
export const END_MS = 30_000;

/** UUID pattern for `Dispatch-Write-Key` assertions. */
const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/iu;

/** The init script (`installChangeClock`). Runs in the browser, so it closes over nothing here:
 *  the outline's accessible name comes in with the header's, since from 1024 px up Graph also
 *  draws the Contents list, a `role="tree"` of its own, before the outline. */
function changeClock({
  outlineLabel,
  writeKeyHeader,
}: {
  readonly outlineLabel: string;
  readonly writeKeyHeader: string;
}): void {
  const order = ["Alt", "Control", "Meta", "Shift"];
  const chordOf = (key: string, held: readonly string[]): string =>
    [...order.filter((modifier) => held.includes(modifier)), key].join("+");
  const normalizeChord = (chord: string): string => {
    const parts = chord.split("+");
    return chordOf(parts.at(-1) ?? "", parts.slice(0, -1));
  };
  const headerOf = (
    input: RequestInfo | URL,
    init: RequestInit | undefined,
    name: string
  ): string | null => {
    const target = name.toLowerCase();
    const read = (headers: HeadersInit | undefined): string | null => {
      if (headers === undefined) return null;
      if (headers instanceof Headers) return headers.get(name);
      if (Array.isArray(headers)) {
        const hit = headers.find(([key]) => key.toLowerCase() === target);
        return hit?.[1] ?? null;
      }
      for (const [key, value] of Object.entries(headers)) {
        if (key.toLowerCase() === target) return value;
      }
      return null;
    };
    return read(init?.headers) ?? (input instanceof Request ? input.headers.get(name) : null);
  };

  performance.setResourceTimingBufferSize(100_000);

  let outlineChanged = false;
  let secondOutlineChanged = false;
  // Disconnect once all armed presses have opened their gates.
  const recordOutlineChange = (records: MutationRecord[]) => {
    if (records.length === 0) return;
    if (clock.pressAt !== null) outlineChanged = true;
    if (clock.secondPressAt !== null) secondOutlineChanged = true;
    if (outlineChanged && (clock.secondChord === null || secondOutlineChanged)) {
      outlineObserver.disconnect();
    }
  };
  const outlineObserver = new MutationObserver(recordOutlineChange);
  const watchOutline = () => {
    outlineObserver.disconnect();
    outlineChanged = false;
    secondOutlineChanged = false;
    // IssueTree has mounted by the time a press is armed, not when the init script runs.
    const root = [
      ...document.querySelectorAll<HTMLElement>('[data-issue-page] [role="tree"]'),
    ].find((tree) => tree.getAttribute("aria-label") === outlineLabel);
    if (root === undefined) throw new Error("the change clock found no issue outline to observe");
    outlineObserver.observe(root, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
  };

  const clock: ChangeClock = {
    arm: (chord, holds) => {
      watchOutline();
      clock.run += 1;
      const run = clock.run;
      clock.chord = normalizeChord(chord);
      clock.drawnAt = null;
      clock.held = `no press of ${chord} reached the page`;
      clock.pressAt = null;
      clock.secondChord = null;
      clock.secondDrawnAt = null;
      clock.secondHeld = "";
      clock.secondPressAt = null;
      const ended = Promise.withResolvers<void>();
      clock.ended = ended.promise;
      clock.secondEnded = Promise.resolve();
      const frame = () => {
        if (clock.run !== run) return;
        const at = performance.now();
        if (outlineChanged) {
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
    armTwo: (firstChord, firstHolds, secondChord, secondHolds) => {
      watchOutline();
      clock.run += 1;
      const run = clock.run;
      clock.chord = normalizeChord(firstChord);
      clock.secondChord = normalizeChord(secondChord);
      clock.drawnAt = null;
      clock.secondDrawnAt = null;
      clock.held = `no press of ${firstChord} reached the page`;
      clock.secondHeld = `no press of ${secondChord} reached the page`;
      clock.pressAt = null;
      clock.secondPressAt = null;
      const firstEnded = Promise.withResolvers<void>();
      const secondEnded = Promise.withResolvers<void>();
      clock.ended = firstEnded.promise;
      clock.secondEnded = secondEnded.promise;
      const frame = () => {
        if (clock.run !== run) return;
        const at = performance.now();
        if (outlineChanged && clock.drawnAt === null) {
          const answer = firstHolds();
          if (answer === true) {
            clock.drawnAt = at;
            firstEnded.resolve();
          } else {
            clock.held = answer;
          }
        }
        if (secondOutlineChanged && clock.secondDrawnAt === null) {
          const answer = secondHolds();
          if (answer === true) {
            clock.secondDrawnAt = at;
            secondEnded.resolve();
          } else {
            clock.secondHeld = answer;
          }
        }
        if (clock.drawnAt !== null && clock.secondDrawnAt !== null) return;
        requestAnimationFrame(frame);
      };
      requestAnimationFrame(frame);
    },
    chord: null,
    drawnAt: null,
    ended: Promise.resolve(),
    frames: [],
    held: "no key was armed",
    nextId: 0,
    pressAt: null,
    requests: [],
    run: 0,
    secondChord: null,
    secondDrawnAt: null,
    secondEnded: Promise.resolve(),
    secondHeld: "",
    secondPressAt: null,
  };
  window.__dispatchChangeTime = clock;

  window.addEventListener(
    "keydown",
    (event) => {
      const held = order.filter((modifier) => event.getModifierState(modifier));
      const pressed = chordOf(event.key, held);
      if (clock.chord !== null && clock.pressAt === null && pressed === clock.chord) {
        const at = performance.now();
        // Ignore records queued before the press, even if the callback has not run yet.
        outlineObserver.takeRecords();
        clock.pressAt = at;
        clock.held = `no outline change after ${pressed}`;
        return;
      }
      if (
        clock.secondChord !== null &&
        clock.pressAt !== null &&
        clock.secondPressAt === null &&
        pressed === clock.secondChord
      ) {
        const at = performance.now();
        // Pending records can count for the first press, but not for the second.
        recordOutlineChange(outlineObserver.takeRecords());
        clock.secondPressAt = at;
        clock.secondHeld = `no outline change after ${pressed}`;
      }
    },
    { capture: true }
  );

  const send = window.fetch;
  const wrapped = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const sentAt = performance.now();
    const answer = send.call(window, input, init);
    const request = input instanceof Request ? input : undefined;
    const method = (init?.method ?? request?.method ?? "GET").toUpperCase();
    const url = new URL(request?.url ?? String(input), location.href);
    if (url.pathname.startsWith("/api/")) {
      clock.nextId += 1;
      const record: ClockRequest = {
        answeredAt: null,
        id: clock.nextId,
        method,
        pathname: url.pathname,
        rankedIds: null,
        search: url.search,
        sentAt,
        status: null,
        url: url.href,
        writeKey: headerOf(input, init, writeKeyHeader),
      };
      clock.requests.push(record);
      const isProse =
        method === "GET" &&
        /^\/api\/v1\/issues\/[^/]+\/tree$/.test(url.pathname) &&
        url.searchParams.get("kind") === "prose";
      void answer.then(
        (response) => {
          record.answeredAt = performance.now();
          record.status = response.status;
          if (isProse && response.status === 200) {
            void response
              .clone()
              .json()
              .then(
                (body: {
                  nodes?: readonly {
                    id?: string;
                    placement_seq?: unknown;
                    rank?: unknown;
                  }[];
                }) => {
                  const ids: string[] = [];
                  for (const node of body.nodes ?? []) {
                    if (
                      typeof node.id === "string" &&
                      node.rank !== null &&
                      node.rank !== undefined &&
                      typeof node.placement_seq === "number"
                    ) {
                      ids.push(node.id);
                    }
                  }
                  record.rankedIds = ids;
                },
                () => undefined
              );
          }
        },
        () => undefined
      );
    }
    return answer;
  };
  window.fetch = wrapped as typeof window.fetch;

  const NativeWebSocket = window.WebSocket;
  class TrackedWebSocket extends NativeWebSocket {
    constructor(url: string | URL, protocols?: string | string[]) {
      super(url, protocols);
      try {
        const parsed = new URL(String(url), location.href);
        if (parsed.pathname === "/ws/live") {
          this.addEventListener("message", (event) => {
            try {
              const frame = JSON.parse(String(event.data)) as {
                event?: {
                  actor?: { act?: unknown; id?: string; kind?: string };
                  issue_key?: string | null;
                  payload?: { artifact_id?: string };
                  type?: DispatchEvent["type"];
                  write_key?: string;
                };
                type?: string;
              };
              if (frame.type !== "event" || frame.event === undefined) return;
              clock.frames.push({
                actor: frame.event.actor ?? null,
                artifactId: frame.event.payload?.artifact_id ?? null,
                at: performance.now(),
                issueKey: frame.event.issue_key ?? null,
                type: frame.event.type ?? "",
                writeKey: frame.event.write_key ?? null,
              });
            } catch {
              // Ignore non-JSON frames.
            }
          });
        }
      } catch {
        // Ignore unparseable URLs.
      }
    }
  }
  window.WebSocket = TrackedWebSocket;
}

/** Installs the change clock and the request and socket recorders before navigation. */
export async function installChangeClock(page: Page): Promise<void> {
  await page.addInitScript(changeClock, {
    outlineLabel: CONTROL_LABELS.tree,
    writeKeyHeader: WRITE_KEY_HEADER,
  });
}

/** Plain string arguments handed into an `EndTest`. */
export type EndArg = Readonly<Record<string, string>>;

/** A DOM predicate checked on frames after an outline mutation follows the press. Must close over nothing. */
export type EndTest = (arg: EndArg) => () => true | string;

/** Arms `chord` and starts the frame loop testing `end(arg)`. */
async function armKey(page: Page, chord: string, end: EndTest, arg: EndArg): Promise<void> {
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

/** Arms two chords pressed back-to-back with no pause between them. */
async function armTwoKeys(
  page: Page,
  firstChord: string,
  firstEnd: EndTest,
  firstArg: EndArg,
  secondChord: string,
  secondEnd: EndTest,
  secondArg: EndArg
): Promise<void> {
  const firstHolds = await page.evaluateHandle(firstEnd, firstArg);
  const secondHolds = await page.evaluateHandle(secondEnd, secondArg);
  try {
    await page.evaluate(
      ({ firstChord, firstHolds, secondChord, secondHolds }) => {
        const clock = window.__dispatchChangeTime;
        if (clock === undefined) {
          throw new Error(
            "the change clock is not installed: installChangeClock runs before the load"
          );
        }
        clock.armTwo(firstChord, firstHolds, secondChord, secondHolds);
      },
      { firstChord, firstHolds, secondChord, secondHolds }
    );
  } finally {
    await firstHolds.dispose();
    await secondHolds.dispose();
  }
}

/** Evaluates `end(arg)` once right now. */
export async function endReading(page: Page, end: EndTest, arg: EndArg): Promise<true | string> {
  const holds = await page.evaluateHandle(end, arg);
  try {
    return await holds.evaluate((test) => test());
  } finally {
    await holds.dispose();
  }
}

/** One timed press in ms from the key press. */
export interface KeyReading {
  readonly drawnAt: number;
  readonly pressAt: number;
  readonly pressToDrawn: number;
}

/** Two timed back-to-back presses in ms. */
export interface TwoKeyReading {
  readonly first: KeyReading;
  readonly second: KeyReading;
}

function readClock(page: Page): Promise<KeyReading> {
  return page.evaluate(() => {
    const clock = window.__dispatchChangeTime;
    const pressAt = clock?.pressAt ?? null;
    const drawnAt = clock?.drawnAt ?? null;
    if (clock === undefined || pressAt === null || drawnAt === null) {
      throw new Error("the change clock holds no press and end frame to read");
    }
    return {
      drawnAt,
      pressAt,
      pressToDrawn: drawnAt - pressAt,
    };
  });
}

/**
 * Presses `chord` and times the first frame where `end` holds (`EndTest`).
 * Fails with `failMessage` if that frame does not arrive within `END_MS` (with any route hold in place).
 */
export async function timeKey(
  page: Page,
  chord: string,
  end: EndTest,
  arg: EndArg,
  what: string,
  failMessage?: string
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
  const outcome = await ended;
  expect(
    outcome,
    failMessage === undefined
      ? `${what}: no frame drew the change within ${END_MS} ms`
      : `${failMessage} (${what})`
  ).toBe("drawn");
  return readClock(page);
}

/**
 * Presses `firstChord` and `secondChord` with no pause between them and reads both times.
 * Fails with `failMessage` if either end frame does not arrive within `END_MS`.
 */
export async function timeTwoKeys(
  page: Page,
  firstChord: string,
  firstEnd: EndTest,
  firstArg: EndArg,
  secondChord: string,
  secondEnd: EndTest,
  secondArg: EndArg,
  what: string,
  failMessage = "the row is drawn at its new place before the answer"
): Promise<TwoKeyReading> {
  await armTwoKeys(page, firstChord, firstEnd, firstArg, secondChord, secondEnd, secondArg);
  const ended = page.evaluate(async (ms) => {
    const clock = window.__dispatchChangeTime;
    if (clock === undefined) return "the change clock is not installed";
    const late = Promise.withResolvers<string>();
    const timer = setTimeout(
      () => late.resolve(`first: ${clock.held}; second: ${clock.secondHeld}`),
      ms
    );
    const answer = await Promise.race([
      Promise.all([clock.ended, clock.secondEnded]).then(() => "drawn"),
      late.promise,
    ]);
    clearTimeout(timer);
    return answer;
  }, END_MS);
  await page.keyboard.press(firstChord);
  await page.keyboard.press(secondChord);
  expect(await ended, `${failMessage} (${what})`).toBe("drawn");
  return page.evaluate(() => {
    const clock = window.__dispatchChangeTime;
    if (
      clock === undefined ||
      clock.pressAt === null ||
      clock.drawnAt === null ||
      clock.secondPressAt === null ||
      clock.secondDrawnAt === null
    ) {
      throw new Error("the change clock holds no two-key readings");
    }
    return {
      first: {
        drawnAt: clock.drawnAt,
        pressAt: clock.pressAt,
        pressToDrawn: clock.drawnAt - clock.pressAt,
      },
      second: {
        drawnAt: clock.secondDrawnAt,
        pressAt: clock.secondPressAt,
        pressToDrawn: clock.secondDrawnAt - clock.secondPressAt,
      },
    };
  });
}

// ---------------------------------------------------------------------------------------------
// Route holds (never unrouted; pass through once released so route.continue never races).
// ---------------------------------------------------------------------------------------------

export interface RouteHold {
  readonly hold: () => void;
  readonly release: () => Promise<void>;
}

/** Holds every request matching `matches` for which `holds` returns true while active. */
async function installRouteHold(
  page: Page,
  matches: (url: URL) => boolean,
  holds: (request: Request) => boolean
): Promise<RouteHold> {
  let active = false;
  const held: Route[] = [];
  await page.route(matches, async (route) => {
    if (active && holds(route.request())) {
      held.push(route);
      return;
    }
    await route.continue();
  });
  return {
    hold: () => {
      active = true;
    },
    release: async () => {
      active = false;
      const pending = held.splice(0, held.length);
      for (const route of pending) await route.continue();
    },
  };
}

/** Holds every `PATCH` and non-dry-run `DELETE` to `/api/v1/issues/{key}/nodes/*` while active. */
export function installNodeWriteHold(page: Page, key: string): Promise<RouteHold> {
  const prefix = `/api/v1/issues/${encodeURIComponent(key)}/nodes/`;
  return installRouteHold(
    page,
    (url) => url.pathname.startsWith(prefix),
    (request) => {
      const method = request.method();
      return (
        method === "PATCH" ||
        (method === "DELETE" && new URL(request.url()).searchParams.get("dry_run") !== "true")
      );
    }
  );
}

/** Holds every `GET /api/v1/issues/{key}/tree?kind=prose` while active. */
export function installProseReadHold(page: Page, key: string): Promise<RouteHold> {
  const isTree = treeReadRoute(key);
  return installRouteHold(
    page,
    (url) => isTree(url) && url.searchParams.get("kind") === "prose",
    (request) => request.method() === "GET"
  );
}

/** Holds every Graph outline read (`GET /api/v1/issues/{key}/tree` with no `view` and no `kind`). */
export function installOutlineReadHold(page: Page, key: string): Promise<RouteHold> {
  const isTree = treeReadRoute(key);
  return installRouteHold(
    page,
    (url) => isTree(url) && !url.searchParams.has("view") && !url.searchParams.has("kind"),
    (request) => request.method() === "GET"
  );
}

// ---------------------------------------------------------------------------------------------
// Request & socket frame windows.
// ---------------------------------------------------------------------------------------------

export interface WindowMark {
  readonly frameIndex: number;
  readonly requestId: number;
}

/** Captures the current request and live-frame cursors in the page. */
export function markWindow(page: Page): Promise<WindowMark> {
  return page.evaluate(() => {
    const clock = window.__dispatchChangeTime;
    if (clock === undefined) throw new Error("the change clock is not installed");
    return { frameIndex: clock.frames.length, requestId: clock.nextId };
  });
}

/** Reads every `/api/` request (with Resource Timing `responseEnd`) and `/ws/live` event frame
 *  recorded since `mark`. */
export function readWindow(
  page: Page,
  mark: WindowMark
): Promise<{ readonly frames: ClockFrame[]; readonly requests: ResolvedClockRequest[] }> {
  return page.evaluate(({ frameIndex, requestId }) => {
    const clock = window.__dispatchChangeTime;
    if (clock === undefined) throw new Error("the change clock is not installed");
    const entries = performance
      .getEntriesByType("resource")
      .filter(
        (entry): entry is PerformanceResourceTiming => entry instanceof PerformanceResourceTiming
      );
    const used = new Set<PerformanceResourceTiming>();
    const requests: ResolvedClockRequest[] = clock.requests
      .filter((request) => request.id > requestId)
      .map((request) => {
        const match = entries.find(
          (entry) =>
            !used.has(entry) && entry.name === request.url && entry.startTime >= request.sentAt - 2
        );
        if (match !== undefined) used.add(match);
        return { ...request, responseEnd: match?.responseEnd ?? null };
      });
    return {
      frames: clock.frames.slice(frameIndex),
      requests,
    };
  }, mark);
}

/** Classification of `/api/v1/issues/{key}/tree` GET requests in a window. */
export interface TreeRequestBreakdown {
  readonly all: readonly ResolvedClockRequest[];
  readonly decisions: readonly ResolvedClockRequest[];
  readonly outlines: readonly ResolvedClockRequest[];
  readonly prose: readonly ResolvedClockRequest[];
  readonly views: readonly ResolvedClockRequest[];
}

/** Splits every `GET /api/v1/issues/{key}/tree` request in `requests` by its query. */
export function classifyTreeRequests(
  requests: readonly ResolvedClockRequest[],
  key: string
): TreeRequestBreakdown {
  const path = treePath(key);
  const all = requests.filter((request) => request.method === "GET" && request.pathname === path);
  const decisions: ResolvedClockRequest[] = [];
  const outlines: ResolvedClockRequest[] = [];
  const prose: ResolvedClockRequest[] = [];
  const views: ResolvedClockRequest[] = [];
  for (const request of all) {
    const params = new URLSearchParams(request.search);
    const view = params.get("view");
    const kind = params.get("kind");
    if (view === "decisions") decisions.push(request);
    else if (view !== null) views.push(request);
    else if (kind === "prose") prose.push(request);
    else outlines.push(request);
  }
  return { all, decisions, outlines, prose, views };
}

/** Removes read marks (`PUT /api/v1/me/…`) and any `GET /api/v1/me/replies` or `GET /api/v1/me/state`
 *  after one, which are not a change's requests. */
export function withoutReadMarks(
  requests: readonly ResolvedClockRequest[]
): ResolvedClockRequest[] {
  let marked = false;
  return requests.filter((request) => {
    if (request.method === "PUT" && request.pathname.startsWith("/api/v1/me/")) {
      marked = true;
      return false;
    }
    if (
      marked &&
      request.method === "GET" &&
      (request.pathname === "/api/v1/me/replies" || request.pathname === "/api/v1/me/state")
    ) {
      return false;
    }
    return true;
  });
}

/** Asserts that `write` carries a UUID `Dispatch-Write-Key` and that every `/ws/live` event frame
 *  of `key` that the change caused carries that value as `write_key`. */
export function expectWriteKey(
  write: ResolvedClockRequest | undefined,
  frames: readonly ClockFrame[],
  key: string,
  what: string,
  requireEvent = false
): void {
  expect(write, `${what}: no node write recorded`).toBeDefined();
  const writeKey = write?.writeKey ?? "";
  expect(writeKey, `${what}: Dispatch-Write-Key is missing or not a UUID`).toMatch(UUID_PATTERN);
  const issueEvents = frames.filter(
    (frame) =>
      frame.issueKey === key &&
      (frame.type === "artifact.version" ||
        frame.type === "ask.edited" ||
        frame.type === "artifact.approved")
  );
  if (requireEvent) {
    expect(
      issueEvents.length,
      `${what}: expected at least one /ws/live event frame for the change`
    ).toBeGreaterThan(0);
  }
  for (const frame of issueEvents) {
    expect(
      frame.writeKey,
      `${what}: /ws/live ${frame.type} event carried write_key=${String(frame.writeKey)}, expected ${writeKey}`
    ).toBe(writeKey);
  }
}

// ---------------------------------------------------------------------------------------------
// Quiet window, 3 s post-answer stability check, and refusal timing loops.
// ---------------------------------------------------------------------------------------------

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

/**
 * Watches row `readId` on every animation frame for `ms` (default 3,000 ms) inside the page and
 * fails if its `aria-level`, the row immediately before it, or its bounding box changes.
 */
export async function expectRowStableFor(
  page: Page,
  readId: string,
  what: string,
  ms = ANSWER_WINDOW_MS
): Promise<void> {
  const drift = await page.evaluate(
    async ({ ms, readId }) => {
      const snapshot = () => {
        const root = document.querySelector("[data-issue-page]") ?? document;
        const rows = [...root.querySelectorAll("[data-node-row]")];
        const index = rows.findIndex((row) => row.getAttribute("data-node-read-id") === readId);
        if (index === -1) return null;
        const row = rows[index];
        if (row === undefined) return null;
        const rect = row.getBoundingClientRect();
        return {
          before: rows[index - 1]?.getAttribute("data-node-read-id") ?? null,
          height: rect.height,
          left: rect.left,
          level: row.getAttribute("aria-level"),
          top: rect.top,
          width: rect.width,
        };
      };
      const start = performance.now();
      const first = snapshot();
      if (first === null) return `row ${readId} not drawn at start of stability window`;
      const done = Promise.withResolvers<string | null>();
      const tick = () => {
        const now = snapshot();
        if (now === null) {
          done.resolve(`row ${readId} disappeared during stability window`);
          return;
        }
        if (now.level !== first.level) {
          done.resolve(`aria-level changed from ${first.level} to ${now.level}`);
          return;
        }
        if (now.before !== first.before) {
          done.resolve(`row before changed from ${first.before} to ${now.before}`);
          return;
        }
        if (
          Math.abs(now.top - first.top) > 0.5 ||
          Math.abs(now.left - first.left) > 0.5 ||
          Math.abs(now.width - first.width) > 0.5 ||
          Math.abs(now.height - first.height) > 0.5
        ) {
          done.resolve(
            `box changed from (${first.left.toFixed(1)},${first.top.toFixed(1)},${first.width.toFixed(1)}x${first.height.toFixed(1)}) to (${now.left.toFixed(1)},${now.top.toFixed(1)},${now.width.toFixed(1)}x${now.height.toFixed(1)})`
          );
          return;
        }
        if (performance.now() - start >= ms) {
          done.resolve(null);
          return;
        }
        requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
      return done.promise;
    },
    { ms, readId }
  );
  expect(drift, `${what}: row changed within ${ms} ms after answer`).toBeNull();
}

/** Waits `ms` inside the page using `requestAnimationFrame` (for a post-answer request window
 *  after a Delete where the deleted row itself is gone). */
export async function waitAnswerWindow(page: Page, ms = ANSWER_WINDOW_MS): Promise<void> {
  await page.evaluate((duration) => {
    const done = Promise.withResolvers<void>();
    const start = performance.now();
    const tick = () => {
      if (performance.now() - start >= duration) done.resolve();
      else requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
    return done.promise;
  }, ms);
}

/** Watches in-page frames for the first end of a 412 refusal: `moved` back at its held place
 *  (same level as `anchor`, right after `anchor`), focused, and showing both `refusedText` and
 *  `droppedText` in its status line. Resolves with `drawnAt` or an error string. */
export function watchRefusal412FirstEnd(
  page: Page,
  args: {
    readonly anchor: string;
    readonly droppedText: string;
    readonly moved: string;
    readonly refusedText: string;
  }
): Promise<{ readonly drawnAt: number } | { readonly error: string }> {
  return page.evaluate(
    ({ anchor, droppedText, moved, refusedText, timeoutMs }) => {
      const done = Promise.withResolvers<
        { readonly drawnAt: number } | { readonly error: string }
      >();
      const start = performance.now();
      let last = "no frame checked yet";
      const tick = () => {
        const at = performance.now();
        const root = document.querySelector("[data-issue-page]") ?? document;
        const rows = [...root.querySelectorAll("[data-node-row]")];
        const idOf = (row: Element | undefined) => row?.getAttribute("data-node-read-id") ?? null;
        const a = rows.findIndex((row) => idOf(row) === anchor);
        const m = rows.findIndex((row) => idOf(row) === moved);
        const level = (row: Element | undefined) => Number(row?.getAttribute("aria-level") ?? "");
        if (a !== -1 && m !== -1) {
          const aLevel = level(rows[a]);
          const mLevel = level(rows[m]);
          const before = rows.slice(0, m).reverse();
          const prev = idOf(before.find((row) => level(row) <= mLevel));
          const focused = document.activeElement;
          const onRow =
            focused instanceof Element &&
            idOf(focused.closest("[data-node-row]") ?? undefined) === moved;
          const status = rows[m]?.querySelector('[role="status"]')?.textContent ?? "";
          const hasLine = status.includes(refusedText) && status.includes(droppedText);
          if (mLevel === aLevel && prev === anchor && onRow && hasLine) {
            done.resolve({ drawnAt: at });
            return;
          }
          last = `mLevel=${mLevel} aLevel=${aLevel} prev=${prev} onRow=${onRow} status=${JSON.stringify(status)}`;
        } else {
          last = `anchor(${a}) moved(${m}) missing`;
        }
        if (at - start >= timeoutMs) {
          done.resolve({ error: last });
          return;
        }
        requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
      return done.promise;
    },
    { ...args, timeoutMs: END_MS }
  );
}

/** Watches in-page frames for the second end of a 412 refusal: `moved` indented under
 *  `serverParent`, counting every place change between the start of the watch and that frame. */
export function watchRefusal412SecondEnd(
  page: Page,
  args: { readonly moved: string; readonly serverParent: string }
): Promise<
  { readonly drawnAt: number; readonly transitions: number } | { readonly error: string }
> {
  return page.evaluate(
    ({ moved, serverParent, timeoutMs }) => {
      const done = Promise.withResolvers<
        { readonly drawnAt: number; readonly transitions: number } | { readonly error: string }
      >();
      const start = performance.now();
      let prevPlace: string | null = null;
      let transitions = 0;
      let last = "no frame checked yet";
      const tick = () => {
        const at = performance.now();
        const root = document.querySelector("[data-issue-page]") ?? document;
        const rows = [...root.querySelectorAll("[data-node-row]")];
        const idOf = (row: Element | undefined) => row?.getAttribute("data-node-read-id") ?? null;
        const p = rows.findIndex((row) => idOf(row) === serverParent);
        const m = rows.findIndex((row) => idOf(row) === moved);
        const level = (row: Element | undefined) => Number(row?.getAttribute("aria-level") ?? "");
        if (p !== -1 && m !== -1) {
          const pLevel = level(rows[p]);
          const mLevel = level(rows[m]);
          const before = rows.slice(0, m).reverse();
          const lower = idOf(before.find((row) => level(row) < mLevel));
          const prev = idOf(before.find((row) => level(row) <= mLevel));
          const place = `${mLevel}:${lower}:${prev}`;
          if (prevPlace === null) prevPlace = place;
          else if (place !== prevPlace) {
            transitions += 1;
            prevPlace = place;
          }
          if (mLevel === pLevel + 1 && lower === serverParent) {
            done.resolve({ drawnAt: at, transitions });
            return;
          }
          last = `mLevel=${mLevel} pLevel=${pLevel} lower=${lower} transitions=${transitions}`;
        } else {
          last = `serverParent(${p}) moved(${m}) missing`;
        }
        if (at - start >= timeoutMs) {
          done.resolve({ error: last });
          return;
        }
        requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
      return done.promise;
    },
    { ...args, timeoutMs: END_MS }
  );
}

/** Watches in-page frames for a `409 DELETE_COUNT_MOVED` recovery: after the 409 DELETE after
 *  `sinceRequestId` lands, `restoredId` is drawn again and the confirm dialog is open with
 *  `confirmText`. The confirm is read by its own name (`confirmTitle`, its `aria-label`): below
 *  1024 px the page draws Details as a dialog of its own, which stands in the document whether
 *  it is open or not, and a read of the first `[role="dialog"]` would find that one. */
export function watchRefusal409(
  page: Page,
  args: {
    readonly confirmText: string;
    readonly confirmTitle: string;
    readonly restoredId: string;
    readonly sinceRequestId: number;
  }
): Promise<{ readonly drawnAt: number } | { readonly error: string }> {
  return page.evaluate(
    ({ confirmText, confirmTitle, restoredId, sinceRequestId, timeoutMs }) => {
      const done = Promise.withResolvers<
        { readonly drawnAt: number } | { readonly error: string }
      >();
      const start = performance.now();
      let last = "no frame checked yet";
      const tick = () => {
        const at = performance.now();
        const clock = window.__dispatchChangeTime;
        const refused = clock?.requests.some(
          (request) =>
            request.id > sinceRequestId && request.method === "DELETE" && request.status === 409
        );
        const root = document.querySelector("[data-issue-page]") ?? document;
        const restored =
          root.querySelector(`[data-node-row][data-node-read-id="${CSS.escape(restoredId)}"]`) !==
          null;
        const dialog = document.querySelector(`[role="dialog"][aria-label="${confirmTitle}"]`);
        const text = dialog?.textContent ?? "";
        if (refused === true && restored && dialog !== null && text.includes(confirmText)) {
          done.resolve({ drawnAt: at });
          return;
        }
        last = `refused=${String(refused)} restored=${restored} dialog=${dialog !== null} text=${JSON.stringify(text.slice(0, 80))}`;
        if (at - start >= timeoutMs) {
          done.resolve({ error: last });
          return;
        }
        requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
      return done.promise;
    },
    { ...args, timeoutMs: END_MS }
  );
}
// ---------------------------------------------------------------------------------------------
// End tests for the frame loop.
// ---------------------------------------------------------------------------------------------

/** Two rows by their read ids: `above` stands before `below` in the page's order. */
export type RowPair = { readonly above: string; readonly below: string };

/** The rows of `ids` in the order Graph currently draws them. */
export function rowOrder(page: Page, ids: readonly string[]): Promise<string[]> {
  return issuePage(page).evaluate((root, wanted) => {
    const rows = [...root.querySelectorAll("[data-node-row]")].map((row) =>
      row.getAttribute("data-node-read-id")
    );
    return [...wanted].sort((a, b) => rows.indexOf(a) - rows.indexOf(b));
  }, ids);
}

/** The two rows of `ids` as the page orders them, read once both are drawn. */
export async function pairOrder(page: Page, ids: readonly [string, string]): Promise<RowPair> {
  const [above, below] = await rowOrder(page, ids);
  return { above: above ?? ids[0], below: below ?? ids[1] };
}

/**
 * Tests the end of a move of `moved` relative to `anchor`:
 * - `shape: "indented"`: `moved` is at `level(anchor) + 1`, nearest row above at a lower level
 *   is `anchor`;
 * - `shape: "after"`: `moved` is at `level(anchor)`, nearest row above at `<= level` is `anchor`;
 * - `shape: "before"`: `moved` is at `level(anchor)`, nearest row below at `<= level` is `anchor`.
 * `focus`: `"caret"` (focused contenteditable inside `moved`), `"row"` (focused element is inside
 * `moved` or `moved` itself), or `"any"` (no focus check).
 */
export const moveTest: EndTest =
  ({ anchor, focus, moved, shape }) =>
  () => {
    const root = document.querySelector("[data-issue-page]") ?? document;
    const rows = [...root.querySelectorAll("[data-node-row]")];
    const idOf = (row: Element | undefined) => row?.getAttribute("data-node-read-id") ?? null;
    const a = rows.findIndex((row) => idOf(row) === anchor);
    const m = rows.findIndex((row) => idOf(row) === moved);
    if (a === -1 || m === -1) {
      return `anchor(${a}) moved(${m}) missing`;
    }
    const level = (row: Element | undefined) => Number(row?.getAttribute("aria-level") ?? "");
    const aLevel = level(rows[a]);
    const mLevel = level(rows[m]);
    const before = rows.slice(0, m).reverse();
    const after = rows.slice(m + 1);
    const lower = idOf(before.find((row) => level(row) < mLevel));
    const prevAtOrLower = idOf(before.find((row) => level(row) <= mLevel));
    const nextAtOrLower = idOf(after.find((row) => level(row) <= mLevel));
    const focused = document.activeElement;
    const inCaret =
      focused instanceof HTMLElement &&
      focused.isContentEditable &&
      idOf(focused.closest("[data-node-row]") ?? undefined) === moved;
    const onRow =
      focused instanceof Element && idOf(focused.closest("[data-node-row]") ?? undefined) === moved;
    const focusOk = focus === "any" ? true : focus === "caret" ? inCaret : onRow;
    let placeOk = false;
    if (shape === "indented") placeOk = mLevel === aLevel + 1 && lower === anchor;
    else if (shape === "after") placeOk = mLevel === aLevel && prevAtOrLower === anchor;
    else if (shape === "before") placeOk = mLevel === aLevel && nextAtOrLower === anchor;
    if (placeOk && focusOk) return true;
    return (
      `shape=${shape} mLevel=${mLevel} aLevel=${aLevel} lower=${lower} prev=${prevAtOrLower} ` +
      `next=${nextAtOrLower} focus=${focus} inCaret=${inCaret} onRow=${onRow}`
    );
  };

/**
 * Tests Tab on an unplaced new row (`nodeId` via `data-node-id`) indenting under `anchor`
 * (via `data-node-read-id`), with the caret still in `nodeId`: in its words, or, where
 * `fieldAttr` is given, in the field the row draws at its pick (the element carrying that
 * attribute), which is all a pick whose room is held can draw.
 */
export const unplacedIndentTest: EndTest =
  ({ anchor, fieldAttr, nodeId }) =>
  () => {
    const byField = fieldAttr !== undefined;
    const root = document.querySelector("[data-issue-page]") ?? document;
    const rows = [...root.querySelectorAll("[data-node-row]")];
    const readIdOf = (el: Element | undefined) => el?.getAttribute("data-node-read-id") ?? null;
    const nodeIdOf = (el: Element | undefined) => el?.getAttribute("data-node-id") ?? null;
    const a = rows.findIndex((row) => readIdOf(row) === anchor);
    const m = rows.findIndex((row) => nodeIdOf(row) === nodeId);
    if (a === -1 || m === -1)
      return `anchor(${a}) ${byField ? "new row" : "unplaced"}(${m}) missing`;
    const level = (el: Element | undefined) => Number(el?.getAttribute("aria-level") ?? "");
    const aLevel = level(rows[a]);
    const mLevel = level(rows[m]);
    const before = rows.slice(0, m).reverse();
    const lower = readIdOf(before.find((el) => level(el) < mLevel));
    const focused = document.activeElement;
    const inCaret =
      focused instanceof HTMLElement &&
      (byField ? focused.hasAttribute(fieldAttr) : focused.isContentEditable) &&
      nodeIdOf(focused.closest("[data-node-row]") ?? undefined) === nodeId;
    if (mLevel === aLevel + 1 && lower === anchor && inCaret) return true;
    return `mLevel=${mLevel} aLevel=${aLevel} lower=${lower} ${byField ? "inField" : "inCaret"}=${inCaret}`;
  };

/**
 * Tests the end of Delete from the confirm: no `[data-node-row][data-node-read-id="${gone}"]`
 * in the document, the confirm closed, and focus on a `[data-node-row]`. The confirm is read by
 * its own name (`confirmTitle`, its `aria-label`): below 1024 px the page draws Details as a
 * dialog of its own, which stands in the document whether it is open or not, so a read of any
 * `[role="dialog"]` would never see the confirm close.
 */
export const deleteTest: EndTest =
  ({ confirmTitle, gone }) =>
  () => {
    const root = document.querySelector("[data-issue-page]") ?? document;
    const rows = [...root.querySelectorAll("[data-node-row]")];
    if (rows.some((row) => row.getAttribute("data-node-read-id") === gone)) {
      return `row ${gone} is still drawn`;
    }
    if (document.querySelector(`[role="dialog"][aria-label="${confirmTitle}"]`) !== null) {
      return "the confirm is still open";
    }
    const focused = document.activeElement;
    const focusedRow = focused instanceof Element ? focused.closest("[data-node-row]") : null;
    if (focusedRow === null) return `focus is not on a row (${focused?.tagName ?? "none"})`;
    return true;
  };

// ---------------------------------------------------------------------------------------------
// Setup helpers and CDP CPU throttling.
// ---------------------------------------------------------------------------------------------

/** Times the same fixed loop for the baseline and for every slowed run. */
async function calibrateCpu(page: Page): Promise<number> {
  const { ms } = await page.evaluate(() => {
    let sum = 0;
    const start = performance.now();
    for (let i = 0; i < 3e6; i += 1) sum += Math.sqrt(i);
    return { ms: performance.now() - start, sum };
  });
  return ms;
}

export interface CpuThrottle {
  readonly baselineMs: number;
  readonly cdp: CDPSession;
  readonly page: Page;
  readonly rate: number;
}

/** Takes one unthrottled baseline at the current width for a slowed row. */
export async function cpuThrottleAtWidth(
  page: Page,
  cdp: CDPSession | undefined,
  rate: number
): Promise<CpuThrottle | undefined> {
  if (cdp === undefined) return undefined;
  const baselineMs = await calibrateCpu(page);
  expect(baselineMs, "the unthrottled CPU loop took no measurable time").toBeGreaterThan(0);
  return { baselineMs, cdp, page, rate };
}

/** Calibrates once before the timed act while Chromium is throttled.
 * A ratio below `CPU_RATIO_SHARE` times the requested rate fails the row without suppressing
 * its readings.
 * Resets the rate to 1 after the act. */
export async function withCpuThrottle<T>(
  throttle: CpuThrottle | undefined,
  what: string,
  action: () => Promise<T>
): Promise<{ readonly reading: T; readonly ratio: number | null }> {
  if (throttle === undefined) return { reading: await action(), ratio: null };
  const { baselineMs, cdp, page, rate } = throttle;
  await cdp.send("Emulation.setCPUThrottlingRate", { rate });
  try {
    const ratio = (await calibrateCpu(page)) / baselineMs;
    expect
      .soft(ratio, `${what}: the requested ${rate}x CPU slowdown was not in force`)
      .toBeGreaterThanOrEqual(CPU_RATIO_SHARE * rate);
    return { reading: await action(), ratio };
  } finally {
    await cdp.send("Emulation.setCPUThrottlingRate", { rate: 1 });
  }
}

// ---------------------------------------------------------------------------------------------
// Statistics and log formatting.
// ---------------------------------------------------------------------------------------------

function inMs(value: number | null): string {
  return value === null ? "none" : `${value.toFixed(1)} ms`;
}

/** Sorted readings and the fourth smallest of five (or null where fewer than four exist). */
interface Spread {
  readonly fourth: number | null;
  readonly sorted: readonly number[];
}

function spreadOf(values: readonly (number | null)[]): Spread {
  const sorted = values.filter((value): value is number => value !== null).sort((a, b) => a - b);
  return { fourth: sorted[3] ?? null, sorted };
}

/** Formats five readings of one width as `[12.3, 14.1, ...] (4th 18.2 ms)`. */
function formatSpread(values: readonly number[]): string {
  const { fourth, sorted } = spreadOf(values);
  return `[${sorted.map((value) => value.toFixed(1)).join(", ")}] (4th ${inMs(fourth)})`;
}

/** Prints all ten gate readings (desktop + phone) and asserts each width's 4th smallest <= 200 ms. */
export function assertGateSpread(
  change: string,
  desktop: readonly number[],
  phone: readonly number[]
): void {
  console.log(
    `change-time gate ${change}: 1440x900 ${formatSpread(desktop)}; 390x844 ${formatSpread(phone)}`
  );
  for (const [width, values] of [
    ["1440x900", desktop],
    ["390x844", phone],
  ] as const) {
    const { fourth } = spreadOf(values);
    expect(fourth, `${change} at ${width}: fewer than 4 readings`).not.toBeNull();
    expect(
      fourth ?? Number.POSITIVE_INFINITY,
      `${change} at ${width}: 4th smallest ${inMs(fourth)} exceeds ${GATE_MS} ms`
    ).toBeLessThanOrEqual(GATE_MS);
  }
}

export interface PressSample {
  readonly ms: number;
  readonly ratio: number | null;
}

function formatSlowedSpread(samples: readonly PressSample[]): string {
  const { fourth } = spreadOf(samples.map(({ ms }) => ms));
  const paired = samples.map(({ ms, ratio }) => {
    if (ratio === null) throw new Error("a slowed reading has no CPU ratio");
    return `${ms.toFixed(1)} @ ${ratio.toFixed(2)}x`;
  });
  return `[${paired.join(", ")}] (4th ${inMs(fourth)})`;
}

/** Prints each slowed reading beside its measured CPU ratio, in run order.
 * The ratio is checked before the press. The latency has no bound in the slowed rows. */
export function logSlowedSpread(
  change: string,
  desktop: readonly PressSample[],
  phone: readonly PressSample[]
): void {
  console.log(
    `slowed, recorded, not gated | ${change}: 1440x900 (2x) ${formatSlowedSpread(desktop)}; 390x844 (4x) ${formatSlowedSpread(phone)}`
  );
}

/** The words an owed act's readings are recorded in: the heading that says the act is recorded
 *  and gated nowhere, since with no row of the outline memoized at this base each press renders
 *  every drawn row. The bound holds at the head whose base memoizes them. */
const OWED_HEADING = "change-time owed, recorded, not gated";

/** Prints the ten readings of an owed act and asserts nothing of them. */
export function logOwedSpread(
  change: string,
  desktop: readonly number[],
  phone: readonly number[]
): void {
  console.log(
    `${OWED_HEADING} | ${change}: 1440x900 ${formatSpread(desktop)}; 390x844 ${formatSpread(phone)}`
  );
}
