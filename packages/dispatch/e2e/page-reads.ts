/**
 * The lab's reading of a view's first load (dispatch://INFRA-5939, R1 to R3): every `/api/` and
 * `/auth/` answer's decoded body and every `/ws/live` frame, read from the Chrome DevTools
 * Protocol apart from the app's own record (`web/src/lib/first-load.ts`), and the first screen
 * from Element Timing by the panel rule. A load ends once no read has been in flight for 1,500 ms
 * and its first screen has drawn, or at 15 s, the rule the app's record ends by. A view's reading
 * is the fourth smallest of five cold loads, each in a context of its own.
 */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import type { BrowserContext, CDPSession, Page } from "@playwright/test";

const FIRST_LOAD_QUIET_MS = 1_500;
const FIRST_LOAD_CAP_MS = 15_000;
import { FIRST_LOAD_BYTES_BOUND, FIRST_SCREEN_BOUND_MS } from "../web/src/lib/timing-contract";

/** The most one act may take, from its event's `timeStamp` to its result's frame. */
export const PRESS_BOUND_MS = 200;
/** The most layout shift a load may have. */
export const LAYOUT_SHIFT_BOUND = 0.1;
/** Cold loads per view, and which of their readings, smallest first, is the view's. */
export const LOADS = 5;
const READING_RANK = 4;
const POLL_MS = 100;

/** One API answer or live frame's share of a load. */
export interface PageReadTotals {
  total: number;
  json: number;
  socket: number;
  refetch: number;
  reads: number;
  requests: { method: string; path: string; bytes: number }[];
}

function counted(url: string): { path: string; search: string } | undefined {
  const { pathname, search } = new URL(url);
  return pathname.startsWith("/api/") || pathname.startsWith("/auth/")
    ? { path: pathname, search }
    : undefined;
}

/** What the network gave one load, from the DevTools Protocol's events: each answer's decoded
 *  bytes as they arrive (`Network.dataReceived`), a repeated path each time, and the payload of
 *  each frame of `/ws/live`. `refetch` is the part that answered a path already answered. */
export class PageReadLedger {
  readonly #pending = new Map<string, { method: string; path: string; bytes: number }>();
  readonly #done: { method: string; path: string; bytes: number }[] = [];
  readonly #sockets = new Set<string>();
  #socketBytes = 0;
  #lastEnded: number | undefined;

  request(id: string, url: string, method: string, at: number): void {
    const read = counted(url);
    if (read === undefined) return;
    this.#pending.set(id, { bytes: 0, method, path: `${read.path}${read.search}` });
    this.#lastEnded ??= at;
  }

  data(id: string, bytes: number): void {
    const read = this.#pending.get(id);
    if (read !== undefined) read.bytes += bytes;
  }

  finished(id: string, at: number): void {
    const read = this.#pending.get(id);
    if (read === undefined) return;
    this.#pending.delete(id);
    this.#done.push(read);
    this.#lastEnded = at;
  }

  failed(id: string, at: number): void {
    this.finished(id, at);
  }

  socket(id: string, url: string): void {
    if (new URL(url).pathname === "/ws/live") this.#sockets.add(id);
  }

  frame(id: string, bytes: number): void {
    if (this.#sockets.has(id)) this.#socketBytes += bytes;
  }

  inFlight(): number {
    return this.#pending.size;
  }

  lastEnded(): number | undefined {
    return this.#lastEnded;
  }

  totals(): PageReadTotals {
    const answered = new Set<string>();
    let json = 0;
    let refetch = 0;
    for (const read of this.#done) {
      json += read.bytes;
      if (answered.has(read.path)) refetch += read.bytes;
      answered.add(read.path);
    }
    return {
      json,
      reads: this.#done.length,
      refetch,
      requests: this.#done.map(({ bytes, method, path }) => ({ bytes, method, path })),
      socket: this.#socketBytes,
      total: json + this.#socketBytes,
    };
  }
}

/** An Element Timing paint as the page saw it: its identifier, when it painted, and whether its
 *  element lay inside the active tab panel then. */
export interface PanelPaint {
  identifier: string;
  at: number;
  inPanel: boolean;
}

const HEADER = "issue-page-content";
const PANEL_MARKS = [
  "issue-panel-content",
  "issue-panel-empty",
  "issue-page-content",
  "issue-page-row",
];
const BOARD_MARKS = ["board-card", "board-empty"];

/** The first screen from `start`: the later of the header's paint and the first panel paint at or
 *  after `start` (the Board: its first card's or its empty state's), or null with no panel paint. */
export function firstScreenOf(
  view: "issue" | "board",
  paints: readonly PanelPaint[],
  start: number
): number | null {
  if (view === "board") {
    const board = paints.find(
      (paint) => BOARD_MARKS.includes(paint.identifier) && paint.at >= start
    );
    return board === undefined ? null : board.at - start;
  }
  const header = paints.find((paint) => paint.identifier === HEADER && !paint.inPanel);
  const panel = paints.find(
    (paint) => paint.inPanel && PANEL_MARKS.includes(paint.identifier) && paint.at >= start
  );
  if (panel === undefined) return null;
  return Math.max(panel.at, header?.at ?? panel.at) - start;
}

/** One view's reading: its bytes, its reads, and its times in milliseconds. */
export interface PageReading extends Omit<PageReadTotals, "requests"> {
  view: string;
  trigger: "navigation" | "press";
  width: number;
  firstScreenMs: number | null;
  /** False for an act that opens no panel, such as the label picker's popover: its reading is
   *  judged by its bytes and its press alone. */
  drawsPanel?: boolean;
  lcpMs: number | null;
  inpMs: number | null;
  cls: number | null;
}

export type PageVerdict = "PASS" | "FAIL" | "UNKNOWN";

/** The verdict line of a reading. A reading that read nothing, drew no first screen or, for a
 *  press, saw no press frame is `UNKNOWN`. `held` makes a broken bound fail the row;
 *  `timesAdvisory` judges bytes and movement alone, for a run off CI's runner. */
export function judgeReading(
  reading: PageReading,
  options: { held: boolean; timesAdvisory?: boolean }
): { verdict: PageVerdict; fails: boolean; line: string; broken: string[] } {
  const broken: string[] = [];
  if (reading.total > FIRST_LOAD_BYTES_BOUND) broken.push("total");
  if (reading.cls !== null && reading.cls > LAYOUT_SHIFT_BOUND) broken.push("cls");
  if (options.timesAdvisory !== true) {
    if (reading.firstScreenMs !== null && reading.firstScreenMs > FIRST_SCREEN_BOUND_MS) {
      broken.push("first_screen_ms");
    }
    if (reading.inpMs !== null && reading.inpMs > PRESS_BOUND_MS) broken.push("inp_ms");
  }
  const unknown =
    reading.reads === 0 ||
    (reading.drawsPanel !== false && reading.firstScreenMs === null) ||
    (reading.trigger === "press" && reading.inpMs === null);
  const verdict: PageVerdict = unknown ? "UNKNOWN" : broken.length > 0 ? "FAIL" : "PASS";
  const shown = (value: number | null) => (value === null ? "none" : String(Math.round(value)));
  const line = [
    `page-reads view=${reading.view}`,
    `trigger=${reading.trigger}`,
    `width=${reading.width}`,
    `total=${reading.total}`,
    `json=${reading.json}`,
    `socket=${reading.socket}`,
    `refetch=${reading.refetch}`,
    `reads=${reading.reads}`,
    `first_screen_ms=${shown(reading.firstScreenMs)}`,
    `lcp_ms=${shown(reading.lcpMs)}`,
    `inp_ms=${shown(reading.inpMs)}`,
    `cls=${reading.cls === null ? "none" : reading.cls.toFixed(3)}`,
    `verdict=${verdict}`,
  ].join(" ");
  return { broken, fails: options.held && verdict !== "PASS", line, verdict };
}

/** What the page's own observers keep, installed before any script of the app runs. */
interface PageSide {
  paints: PanelPaint[];
  lcp: number[];
  shifts: { at: number; value: number; sources?: string[] }[];
  events: { at: number; duration: number; interactionId: number }[];
  lastPress: number | undefined;
}

declare global {
  interface Window {
    __pageReads?: PageSide;
  }
}

function installObservers(): void {
  const side: PageSide = { events: [], lastPress: undefined, lcp: [], paints: [], shifts: [] };
  window.__pageReads = side;
  const observe = (
    type: string,
    take: (entry: PerformanceEntry & Record<string, unknown>) => void
  ) => {
    if (!PerformanceObserver.supportedEntryTypes.includes(type)) return;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries())
        take(entry as PerformanceEntry & Record<string, unknown>);
    }).observe({ buffered: true, type, ...(type === "event" ? { durationThreshold: 16 } : {}) });
  };
  observe("element", (entry) => {
    const element = entry.element as Element | null;
    if (element === null) return;
    const panel = element.closest<HTMLElement>('[role="tabpanel"]');
    side.paints.push({
      at: (entry.renderTime as number) || (entry.loadTime as number),
      identifier: entry.identifier as string,
      inPanel: panel !== null && !panel.hidden,
    });
  });
  observe("largest-contentful-paint", (entry) => side.lcp.push(entry.startTime));
  observe("layout-shift", (entry) => {
    if (entry.hadRecentInput !== true) {
      const sources = ((entry.sources as { node: Node | null; previousRect: DOMRectReadOnly; currentRect: DOMRectReadOnly }[] | undefined) ?? []).map((source) => {
        const node = source.node instanceof Element ? source.node : source.node?.parentElement ?? null;
        const turn = node?.closest("[data-turn]")?.getAttribute("data-turn");
        const label = node?.closest("[aria-label]")?.getAttribute("aria-label");
        return `${node?.tagName ?? "?"}${turn ? ` turn=${turn}` : ""}${label ? ` in=${label}` : ""} ${Math.round(source.previousRect.y)}->${Math.round(source.currentRect.y)} h=${Math.round(source.currentRect.height)}`;
      });
      side.shifts.push({ at: entry.startTime, sources, value: entry.value as number });
    }
  });
  observe("event", (entry) => {
    const interactionId = entry.interactionId as number;
    if (interactionId > 0)
      side.events.push({ at: entry.startTime, duration: entry.duration, interactionId });
  });
  const frames: { at: number; rows: string[] }[] = [];
  Reflect.set(window, "__labFrames", frames);
  const snap = (at: number) => {
    const rows: string[] = [];
    const composer = document.querySelector('[aria-label="Comment composer"]');
    if (composer !== null) {
      const box = composer.getBoundingClientRect();
      rows.push(`composer ${Math.round(box.top)}+${Math.round(box.height)}`);
    }
    const status = document.querySelector('[role="tabpanel"]:not([hidden]) [role="status"]');
    if (status !== null) rows.push(`status ${Math.round(status.getBoundingClientRect().top)} "${status.textContent ?? ""}"`);
    for (const turn of document.querySelectorAll<HTMLElement>("[data-turn]")) {
      const box = turn.getBoundingClientRect();
      if (box.top > 1200) break;
      rows.push(`${turn.dataset.turn}${turn.hasAttribute("data-turn-deferred") ? "~" : ""} ${Math.round(box.top)}+${Math.round(box.height)}`);
    }
    frames.push({ at: Math.round(at), rows });
  };
  const tick = (at: number) => {
    snap(at);
    if (at < 6000) requestAnimationFrame(tick);
  };
  requestAnimationFrame(tick);
  for (const type of ["pointerdown", "keydown"]) {
    window.addEventListener(
      type,
      (event) => {
        if (event.isTrusted) side.lastPress = event.timeStamp;
      },
      true
    );
  }
}

/** Cumulative layout shift as Core Web Vitals reads it: the largest window of shifts less than
 *  1 s apart and at most 5 s long. */
export function cumulativeShift(shifts: readonly { at: number; value: number }[]): number {
  let largest = 0;
  let window = 0;
  let first = 0;
  let last = Number.NEGATIVE_INFINITY;
  for (const shift of shifts) {
    if (shift.at - last >= 1_000 || shift.at - first >= 5_000) {
      window = 0;
      first = shift.at;
    }
    window += shift.value;
    last = shift.at;
    largest = Math.max(largest, window);
  }
  return largest;
}

/** Records one page's network from now on through the DevTools Protocol. */
export async function recordPageReads(page: Page): Promise<{
  ledger: PageReadLedger;
  cdp: CDPSession;
}> {
  const cdp = await page.context().newCDPSession(page);
  const ledger = new PageReadLedger();
  const now = () => performance.now();
  cdp.on("Network.requestWillBeSent", (event) => {
    ledger.request(event.requestId, event.request.url, event.request.method, now());
  });
  cdp.on("Network.dataReceived", (event) => ledger.data(event.requestId, event.dataLength));
  cdp.on("Network.loadingFinished", (event) => ledger.finished(event.requestId, now()));
  cdp.on("Network.loadingFailed", (event) => ledger.failed(event.requestId, now()));
  cdp.on("Network.webSocketCreated", (event) => ledger.socket(event.requestId, event.url));
  cdp.on("Network.webSocketFrameReceived", (event) => {
    const { opcode, payloadData } = event.response;
    ledger.frame(
      event.requestId,
      opcode === 2 ? Buffer.from(payloadData, "base64").byteLength : Buffer.byteLength(payloadData)
    );
  });
  await cdp.send("Network.enable");
  await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
  return { cdp, ledger };
}

async function pageSide(page: Page): Promise<PageSide> {
  const side = await page.evaluate(() => window.__pageReads);
  if (side === undefined) throw new Error("the page's observers are not installed");
  return side;
}

/** Waits until no read has been in flight for 1,500 ms and the first screen has drawn from
 *  `start` (page time), or 15 s from when it began. */
async function settle(
  page: Page,
  ledger: PageReadLedger,
  view: "issue" | "board",
  start: number
): Promise<PageSide> {
  const began = performance.now();
  for (;;) {
    const side = await pageSide(page);
    const now = performance.now();
    const quiet =
      ledger.inFlight() === 0 && now - (ledger.lastEnded() ?? began) >= FIRST_LOAD_QUIET_MS;
    if (
      (quiet && firstScreenOf(view, side.paints, start) !== null) ||
      now - began >= FIRST_LOAD_CAP_MS
    ) {
      return side;
    }
    await page.waitForTimeout(POLL_MS);
  }
}

/** How one view is loaded: from its address, or by a press on a page already settled. */
export interface FirstLoadPlan {
  view: string;
  kind: "issue" | "board";
  url: string;
  width: number;
  /** A new context, signed in and holding any preference the view reads, for each cold load. */
  newContext: () => Promise<BrowserContext>;
  cpuRate: number;
  /** For a view a press opens: the act on the page at `url`, once its load has ended, or, with
   *  `pressDuringLoad`, as soon as its address has answered. */
  press?: (page: Page) => Promise<void>;
  pressDuringLoad?: boolean;
  /** False for an act that opens no panel (`PageReading.drawsPanel`). */
  drawsPanel?: boolean;
  /** Routes the load installs on its page before it starts, such as a held answer. */
  prepare?: (page: Page) => Promise<void>;
  /** Literal values of the seed to write as placeholders in the request list. */
  placeholders?: readonly (readonly [string, string])[];
}

/** One cold load's reading in a new context. */
export async function readOneLoad(
  plan: FirstLoadPlan
): Promise<PageReading & { requests: PageReadTotals["requests"] }> {
  const context = await plan.newContext();
  try {
    await context.addInitScript(installObservers);
    const page = await context.newPage();
    await plan.prepare?.(page);
    const { cdp, ledger: loading } = await recordPageReads(page);
    await cdp.send("Emulation.setCPUThrottlingRate", { rate: plan.cpuRate });
    await page.goto(plan.url);
    let ledger = loading;
    let start = 0;
    let side =
      plan.press !== undefined && plan.pressDuringLoad === true
        ? await pageSide(page)
        : await settle(page, loading, plan.kind, 0);
    if (plan.press !== undefined) {
      const { cdp: pressCdp, ledger: pressed } = await recordPageReads(page);
      const profileTo = process.env.LAB_PROFILE_VIEW === plan.view ? process.env.LAB_PROFILE_DIR : undefined;
      let markAt: number | undefined;
      if (profileTo !== undefined) {
        await pressCdp.send("Profiler.enable");
        await pressCdp.send("Profiler.setSamplingInterval", { interval: 200 });
        await pressCdp.send("Profiler.start");
        markAt = await page.evaluate(() => {
          const at = performance.now();
          (function labProfileMark() {
            const end = performance.now() + 3;
            while (performance.now() < end) {}
          })();
          return at;
        });
      }
      await plan.press(page);
      start = (await pageSide(page)).lastPress ?? Number.NaN;
      ledger = pressed;
      side = await settle(page, pressed, plan.kind, start);
      if (profileTo !== undefined) {
        const { profile } = await pressCdp.send("Profiler.stop");
        mkdirSync(profileTo, { recursive: true });
        const presses = side.events.filter((event) => event.at >= start - 1);
        const name = `${plan.view}-${plan.width}-${Date.now()}`;
        writeFileSync(join(profileTo, `${name}.cpuprofile`), JSON.stringify(profile));
        writeFileSync(
          join(profileTo, `${name}.json`),
          JSON.stringify({ events: presses, lastPress: start, markAt, profileStartTime: profile.startTime })
        );
      }
    }
    if (plan.view.includes("late-answer")) {
      const frames = (await page.evaluate(() => Reflect.get(window, "__labFrames"))) as { at: number; rows: string[] }[];
      for (const shift of side.shifts) {
        const before = frames.filter((frame) => frame.at <= shift.at).at(-1);
        const after = frames.find((frame) => frame.at > shift.at);
        console.log(`LAB frames before=${before?.at} ${JSON.stringify(before?.rows ?? [])}`);
        console.log(`LAB frames after=${after?.at} ${JSON.stringify(after?.rows ?? [])}`);
        console.log(`LAB shift view=${plan.view} width=${plan.width} at=${Math.round(shift.at)} value=${shift.value.toFixed(4)} sources=${JSON.stringify(shift.sources ?? [])}`);
      }
    }
    const totals = ledger.totals();
    const presses = side.events.filter((event) => event.at >= start - 1);
    return {
      ...totals,
      cls: cumulativeShift(side.shifts.filter((shift) => shift.at >= start)),
      firstScreenMs: Number.isNaN(start) ? null : firstScreenOf(plan.kind, side.paints, start),
      inpMs:
        plan.press === undefined || presses.length === 0
          ? null
          : Math.max(...presses.map((event) => event.duration)),
      lcpMs: plan.press !== undefined || side.lcp.length === 0 ? null : (side.lcp.at(-1) as number),
      trigger: plan.press === undefined ? "navigation" : "press",
      view: plan.view,
      width: plan.width,
    };
  } finally {
    await context.close();
  }
}

/** The `rank`th smallest of `values`, a missing value counting as the largest. */
function ranked(values: readonly (number | null)[], rank: number): number | null {
  const sorted = [...values].sort(
    (a, b) => (a ?? Number.POSITIVE_INFINITY) - (b ?? Number.POSITIVE_INFINITY)
  );
  return sorted[rank - 1] ?? null;
}

/** A view's reading over `LOADS` cold loads: each figure the fourth smallest of its five. It
 *  writes the first load's request list to `test-results/page-reads/<view>.json`, each literal
 *  of `placeholders` written as its placeholder. */
export async function readFirstLoad(plan: FirstLoadPlan, outputDir: string): Promise<PageReading> {
  const loads: Awaited<ReturnType<typeof readOneLoad>>[] = [];
  for (let load = 0; load < LOADS; load += 1) loads.push(await readOneLoad(plan));
  const pick = (figure: (load: PageReading) => number | null) =>
    ranked(loads.map(figure), READING_RANK);
  const requests = (loads[0]?.requests ?? []).map(({ bytes, method, path }) => ({
    bytes,
    method,
    path: (plan.placeholders ?? []).reduce(
      (written, [literal, placeholder]) => written.replaceAll(literal, placeholder),
      path
    ),
  }));
  const directory = join(outputDir, "page-reads");
  mkdirSync(directory, { recursive: true });
  writeFileSync(join(directory, `${plan.view}.json`), `${JSON.stringify(requests, null, 2)}\n`);
  const largest = requests
    .toSorted((a, b) => b.bytes - a.bytes)
    .slice(0, 12)
    .map(({ bytes, method, path }) => `${bytes} ${method} ${path.split("?")[0]}${path.includes("?") ? `?${path.split("?")[1]?.slice(0, 80)}` : ""}`);
  console.log(`page-reads largest view=${plan.view} ${JSON.stringify(largest)}`);
  return {
    cls: pick((load) => load.cls),
    drawsPanel: plan.drawsPanel,
    firstScreenMs: pick((load) => load.firstScreenMs),
    inpMs: pick((load) => load.inpMs),
    json: pick((load) => load.json) ?? 0,
    lcpMs: pick((load) => load.lcpMs),
    reads: pick((load) => load.reads) ?? 0,
    refetch: pick((load) => load.refetch) ?? 0,
    socket: pick((load) => load.socket) ?? 0,
    total: pick((load) => load.total) ?? 0,
    trigger: plan.press === undefined ? "navigation" : "press",
    view: plan.view,
    width: plan.width,
  };
}
