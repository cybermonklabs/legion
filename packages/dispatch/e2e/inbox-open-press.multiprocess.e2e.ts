/** @stack real its claim is the time the real server and the built web app take to answer a
 *  press of each kind of Inbox row over owners as large as production's largest, as the page's own
 *  `dispatch.inbox.open` mark reports it, which no recording can stand in for */

import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type {
  Browser,
  BrowserContext,
  Page,
  Response as PlaywrightResponse,
} from "@playwright/test";
import { RENDER_SOURCE } from "../web/src/lib/timing-contract";
import {
  baseUrl,
  createArtifactComment,
  createComment,
  createMessage,
  getAsk,
  getComment,
  getMessage,
  listAgentMessages,
} from "./api";
import { responseAttributionHeader } from "./harness-processes";
import {
  type AfterEstimate,
  type AskThreadSeen,
  askOfRow,
  BOUND_MS,
  type BoundEvidence,
  type BuildSide,
  COMMENT_KINDS,
  COMMENT_READ,
  DRAWN_THREAD_SCRIPT,
  deferredResponseBody,
  drainResponseBodies,
  type InsertionProbe,
  type InsertionProbeRecord,
  insertionProbePrefix,
  insertionProbeScript,
  LAYOUT_MOVE_SCRIPT,
  LAYOUT_NAMES,
  LAYOUTS,
  type Layout,
  type LayoutMoveRecord,
  type LayoutMoveRecorder,
  MARK_END_SCRIPT,
  MARK_HOLDERS_SCRIPT,
  MARK_PRESSED_SINCE_SCRIPT,
  type MarkEndEntry,
  type Mode,
  PANE_HEAD,
  PANE_HEAD_TIMED,
  PRESS_KINDS,
  type PressKind,
  type PressRecord,
  type PressRow,
  type PressSeed,
  type ProbeRecord,
  type ProbeSetting,
  pressPath,
  REQUIRED_PRESSES,
  RESULT_COUNTS_SCRIPT,
  RESULT_SHOWN_SCRIPT,
  type RecordedSeed,
  type ResourceEntry,
  type ResponseEntry,
  type ResultSnapshot,
  type RunShape,
  readPressure,
  readProxyBody,
  type SeedSize,
  type Sequence,
  seededTextsOf,
  THREAD_FIGURE_KINDS,
  type ThreadRowSeen,
  type ThreadView,
  threadReadsOf,
  threadRowOf,
} from "./inbox-open-press-record";
import {
  type ReaderMarks,
  readerMarks,
  restoreReaderMarks,
  seedInboxOpenPress,
} from "./inbox-open-press-seed";
import { asSession, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { pause } from "./issue-layout-seed-support";
import { sql } from "./psql";
import { test } from "./test";
import { signIn } from "./users";

const out = process.env.INBOX_OPEN_PRESS_OUT;

function namesIn<T extends string>(name: string, value: string, known: readonly T[]): T[] {
  const entries = value.split(",").filter((entry) => entry !== "");
  const unknown = entries.filter((entry) => !(known as readonly string[]).includes(entry));
  if (unknown.length > 0) {
    throw new Error(`${name} names ${unknown.join(", ")}, which are not among ${known.join(", ")}`);
  }
  return entries as T[];
}

const mode = (process.env.INBOX_OPEN_PRESS_MODE || "gate") as Mode;
const probeSetting = (process.env.INBOX_OPEN_PRESS_PROBE || "off") as ProbeSetting;
const seedSize = (process.env.INBOX_OPEN_PRESS_SEED || "production") as SeedSize;
const samples = Number(process.env.INBOX_OPEN_PRESS_SAMPLES || String(REQUIRED_PRESSES));
const kinds = namesIn(
  "INBOX_OPEN_PRESS_KINDS",
  process.env.INBOX_OPEN_PRESS_KINDS || PRESS_KINDS.join(","),
  PRESS_KINDS
);
const layouts = namesIn(
  "INBOX_OPEN_PRESS_LAYOUTS",
  process.env.INBOX_OPEN_PRESS_LAYOUTS || LAYOUT_NAMES.join(","),
  LAYOUT_NAMES
);
if (!["gate", "profile"].includes(mode))
  throw new Error(`INBOX_OPEN_PRESS_MODE ${mode} is not gate or profile`);
if (!["off", "insertion"].includes(probeSetting)) {
  throw new Error(`INBOX_OPEN_PRESS_PROBE ${probeSetting} is not off or insertion`);
}
const probeSide = ((): BuildSide | null => {
  if (probeSetting !== "insertion") return null;
  const side = process.env.TIMING_SIDE;
  if (side !== "candidate" && side !== "base") {
    throw new Error(
      `INBOX_OPEN_PRESS_PROBE=insertion needs TIMING_SIDE candidate or base, not ${side ?? "none"}: the probe tags the elements of that build`
    );
  }
  return side;
})();
if (!["production", "small"].includes(seedSize)) {
  throw new Error(`INBOX_OPEN_PRESS_SEED ${seedSize} is not production or small`);
}
if (!Number.isInteger(samples) || samples < 1) {
  throw new Error(`INBOX_OPEN_PRESS_SAMPLES ${samples} is not a whole number of presses`);
}

const AGENT = "inbox-open-press";
const MARK = "dispatch.inbox.open";
const QUIET_MS = 1_500;
const MARK_GRACE_MS = 3_000;

interface PageState {
  readonly inputs: { type: string; t: number; key: string | null }[];
  readonly resources: ResourceEntry[];
  readonly longTasks: { startTime: number; duration: number }[];
  readonly marks: { at: number; context: Record<string, unknown>; atMark: ResultSnapshot | null }[];
  readonly visibility: { at: number; state: string }[];
  readonly jsonReads: ProbeRecord["jsonReads"][number][];
  target: string | null;
  lastRequest: number;
}
declare global {
  interface Window {
    __press: PageState;
    __snapshot: (selector: string, thread?: boolean) => ResultSnapshot;
    __drawnThread: (result: Element, every: boolean) => ThreadView | null;
    __visible: (element: Element) => boolean;
    __resultShown: (results: readonly Element[], visible: (element: Element) => boolean) => boolean;
    __resultCounts: (results: readonly Element[]) => {
      folded: number;
      standIns: number;
      turns: string[];
    };
    __markEnd: () => MarkEndEntry[];
    __markHolders: (target: string) => Pick<ResultSnapshot, "holders" | "posts">;
    __layoutMoveRecord: LayoutMoveRecorder;
    __probe:
      | {
          found: number | null;
          painted: number | null;
          native: number | null;
          timeline: ResultSnapshot[];
          entries: NonNullable<ProbeRecord["entries"]>[number][];
          stop: boolean;
        }
      | undefined;
    __probeElements: (Element | null)[];
    __insertionProbe?: InsertionProbe;
    __afterEstimate:
      | {
          entries: AfterEstimate["entries"][number][];
          forcedAt: number;
          frame: HTMLElement;
          observer: PerformanceObserver;
        }
      | undefined;
    DD_RUM?: DatadogRum;
  }
}

function instrument(measureJson: boolean): void {
  const state: PageState = {
    inputs: [],
    jsonReads: [],
    lastRequest: performance.now(),
    longTasks: [],
    marks: [],
    resources: [],
    target: null,
    visibility: [],
  };
  window.__press = state;
  document.addEventListener("visibilitychange", () => {
    state.visibility.push({ at: performance.now(), state: document.visibilityState });
  });
  for (const type of ["pointerdown", "click", "keydown"]) {
    addEventListener(
      type,
      (event) => {
        if (!event.isTrusted) return;
        state.inputs.push({
          key: event instanceof KeyboardEvent ? event.key : null,
          t: event.timeStamp,
          type,
        });
      },
      { capture: true }
    );
  }
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries() as PerformanceResourceTiming[]) {
      if (!entry.name.includes("/api/")) continue;
      state.lastRequest = performance.now();
      state.resources.push({
        decodedBodySize: entry.decodedBodySize,
        encodedBodySize: entry.encodedBodySize,
        name: entry.name,
        requestStart: entry.requestStart,
        responseEnd: entry.responseEnd,
        responseStart: entry.responseStart,
        startTime: entry.startTime,
        transferSize: entry.transferSize,
      });
    }
  }).observe({ buffered: true, type: "resource" });
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries()) {
      state.longTasks.push({ duration: entry.duration, startTime: entry.startTime });
    }
  }).observe({ buffered: true, type: "longtask" });
  const visible = (element: Element) => {
    if (element.closest("[hidden], [aria-hidden=true], [data-markdown-pending]") !== null)
      return false;
    if (!element.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return false;
    const rect = element.getBoundingClientRect();
    if (
      rect.width <= 0 ||
      rect.height <= 0 ||
      rect.bottom <= 0 ||
      rect.right <= 0 ||
      rect.top >= window.innerHeight ||
      rect.left >= window.innerWidth
    ) {
      return false;
    }
    const scroller = element.closest("[data-inbox-pane-scroller]");
    if (scroller === null) return true;
    const clip = scroller.getBoundingClientRect();
    return rect.bottom > clip.top && rect.top < clip.bottom;
  };
  window.__visible = visible;
  window.__snapshot = (selector: string, thread = false): ResultSnapshot => {
    const results = [...document.querySelectorAll(selector)];
    const { folded, standIns, turns } = window.__resultCounts(results);
    const snapshot: ResultSnapshot = {
      at: performance.now(),
      folded,
      turns,
      visible: window.__resultShown(results, visible),
    };
    if (!thread) return snapshot;
    for (const result of results) {
      const drawn = window.__drawnThread(result, true);
      if (drawn !== null) return { ...snapshot, standIns, thread: drawn };
    }
    return { ...snapshot, standIns, thread: null };
  };
  let api: Window["DD_RUM"];
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => api,
    set: (value: NonNullable<Window["DD_RUM"]>) => {
      const addAction = value.addAction.bind(value);
      value.addAction = (name, context) => {
        if (name === "dispatch.inbox.open") {
          const at = performance.now();
          window.__insertionProbe?.decide(at);
          state.marks.push({
            at,
            atMark:
              state.target === null
                ? null
                : {
                    ...window.__snapshot(state.target, true),
                    ending: window.__markEnd(),
                    ...window.__markHolders(state.target),
                  },
            context: JSON.parse(JSON.stringify(context ?? {})),
          });
        }
        addAction(name, context);
      };
      api = value;
    },
  });
  if (!measureJson) return;
  const json = Response.prototype.json;
  Response.prototype.json = async function measuredJson(this: Response) {
    if (this.url !== "" && !this.url.includes("/api/")) return json.call(this);
    const start = performance.now();
    const text = await this.text();
    const read = performance.now();
    const value = JSON.parse(text);
    state.jsonReads.push({
      chars: text.length,
      parsed: performance.now(),
      read,
      start,
      url: this.url,
    });
    return value;
  };
}

async function armProbe(page: Page, selector: string): Promise<void> {
  const scope = { head: PANE_HEAD, target: selector, timed: PANE_HEAD_TIMED };
  await page.evaluate(({ target, head, timed }) => {
    const probe = {
      entries: [],
      found: null,
      native: null,
      painted: null,
      stop: false,
      timeline: [],
    } as NonNullable<Window["__probe"]>;
    window.__probe = probe;
    const marker = "inbox-open-press";
    const probeElements: (Element | null)[] = [];
    window.__probeElements = probeElements;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        element: Element | null;
        identifier: string;
        renderTime: number;
        loadTime: number;
      })[]) {
        const element = entry.element;
        probeElements.push(element);
        probe.entries.push({
          identifier: entry.identifier,
          renderTime: entry.renderTime || entry.loadTime,
          tag: element?.tagName ?? null,
        });
        if (entry.identifier === marker && probe.native === null) {
          probe.native = entry.renderTime || entry.loadTime;
        }
      }
    }).observe({ buffered: false, type: "element" });
    const tagger = new MutationObserver(() => {
      for (const element of document.querySelectorAll(`:is(${target}), :is(${target}) *`)) {
        if (element.closest(head) !== null && element.closest(timed) === null) continue;
        if (!element.hasAttribute("elementtiming")) element.setAttribute("elementtiming", marker);
      }
    });
    tagger.observe(document.documentElement, { childList: true, subtree: true });
    const frame = () => {
      if (probe.stop) {
        tagger.disconnect();
        return;
      }
      const snapshot = window.__snapshot(target);
      probe.timeline.push(snapshot);
      if (snapshot.visible && probe.found === null) {
        probe.found = snapshot.at;
        requestAnimationFrame(() => {
          const channel = new MessageChannel();
          channel.port1.onmessage = () => {
            probe.painted = performance.now();
          };
          channel.port2.postMessage(0);
        });
      }
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  }, scope);
}

async function quiet(page: Page): Promise<void> {
  await page.waitForFunction(
    (quietMs: number) => performance.now() - window.__press.lastRequest > quietMs,
    QUIET_MS,
    { polling: 250, timeout: 60_000 }
  );
}

async function busyWrite(kind: PressKind, seed: PressSeed, number: number): Promise<void> {
  const body = `A write on the owner before press ${number}.`;
  if (
    kind === "issue-comment" ||
    kind === "spec-comment" ||
    kind === "answered-ask" ||
    kind === "decision-reply"
  ) {
    await createComment(seed.issue, { body }, asSession());
  } else if (kind === "document-comment" || kind === "unanchored-document-comment") {
    await createArtifactComment(seed.documentId, { body }, asSession());
  } else if (kind === "issue-message") {
    await createMessage(seed.issue, { body }, asSession());
  }
}

function commentIdsOf(body: unknown): string[] {
  const ids: string[] = [];
  const take = (comment: unknown) => {
    const id = (comment as { id?: unknown } | null)?.id;
    if (typeof id === "string") ids.push(id);
  };
  const thread = (entry: { comment?: unknown; replies?: unknown[] }) => {
    take(entry.comment);
    for (const reply of entry.replies ?? []) take(reply);
  };
  if (Array.isArray(body)) {
    for (const comment of body) take(comment);
  } else if (body !== null && typeof body === "object") {
    const answer = body as {
      threads?: { comment?: unknown; replies?: unknown[] }[];
      comment?: unknown;
      replies?: unknown[];
    };
    for (const entry of answer.threads ?? []) thread(entry);
    if (answer.comment !== undefined) thread(answer);
  }
  return ids;
}

interface Session {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly userAgent: string;
  readonly layout: Layout;
  readonly responses: ResponseEntry[];
  readonly pending: (() => Promise<void>)[];
  readonly from: {
    resources: number;
    longTasks: number;
    responses: number;
    marks: number;
    inputs: number;
    visibility: number;
  };
  rum: string | null;
  readonly threads: Map<string, { readonly at: number; readonly read: AskThreadSeen }[]>;
  readonly rows: Map<string, { readonly at: number; readonly row: ThreadRowSeen }[]>;
}

const REPLY_ROW = replyRowId("");

async function openSession(
  browser: Browser,
  seed: PressSeed,
  layout: Layout,
  userAgent: string
): Promise<Session> {
  const context = await browser.newContext({ userAgent, viewport: LAYOUTS[layout] });
  await signIn(context, "alice");
  await context.addInitScript({ content: DRAWN_THREAD_SCRIPT });
  await context.addInitScript({ content: RESULT_SHOWN_SCRIPT });
  await context.addInitScript({ content: RESULT_COUNTS_SCRIPT });
  await context.addInitScript({ content: MARK_END_SCRIPT });
  await context.addInitScript({ content: MARK_HOLDERS_SCRIPT });
  await context.addInitScript({ content: MARK_PRESSED_SINCE_SCRIPT });
  await context.addInitScript({ content: LAYOUT_MOVE_SCRIPT });
  if (probeSide !== null) {
    await context.addInitScript({ content: insertionProbeScript(probeSide) });
  }
  await context.addInitScript(instrument, mode === "profile");
  const page = await context.newPage();
  const session: Session = {
    context,
    from: { inputs: 0, longTasks: 0, marks: 0, resources: 0, responses: 0, visibility: 0 },
    layout,
    page,
    pending: [],
    responses: [],
    rows: new Map(
      Object.values(seed.rows)
        .flat()
        .map((row): [string, { at: number; row: ThreadRowSeen }[]] => [
          row.row.replace(/^(?:reply|agent):/, ""),
          [],
        ])
    ),
    rum: null,
    threads: new Map(),
    userAgent,
  };
  page.on("response", (response: PlaywrightResponse) => {
    const url = response.url();
    if (!url.includes("/api/")) return;
    const request = response.request();
    const entry: ResponseEntry & { commentIds?: string[]; bodyError?: string } = {
      method: request.method(),
      status: response.status(),
      timingId: response.headers()["dispatch-timing-id"] ?? null,
      url,
    };
    session.responses.push(entry);
    if (request.method() !== "GET" || !response.ok()) return;
    const path = new URL(url).pathname;
    const commentRead = COMMENT_READ.test(path);
    if (
      commentRead ||
      /^\/api\/v1\/(?:asks\/[^/]+|issues\/[^/]+\/messages\/[^/]+|agents\/[^/]+\/messages|reference-reads)$/.test(
        path
      )
    ) {
      const source = commentRead
        ? {
            json: () => {
              const header = response.headers()[responseAttributionHeader.toLowerCase()];
              let id: unknown;
              try {
                id = header === undefined ? undefined : (JSON.parse(header) as { id?: unknown }).id;
              } catch {
                id = undefined;
              }
              return typeof id === "string"
                ? readProxyBody(baseUrl, id)
                : Promise.reject(new Error(`missing proxy attribution id for ${url}`));
            },
          }
        : response;
      session.pending.push(
        deferredResponseBody(
          source,
          (body: unknown) => {
            if (commentRead) entry.commentIds = commentIdsOf(body);
            const timing = request.timing();
            const at = timing.startTime + timing.responseEnd;
            for (const { id, read } of threadReadsOf(url, body)) {
              const reads = session.threads.get(id) ?? [];
              reads.push({ at, read });
              session.threads.set(id, reads);
            }
          },
          (error) => {
            entry.bodyError = error instanceof Error ? error.message : String(error);
          }
        )
      );
    }
    if (path === "/api/v1/me/replies") {
      const at = Date.now();
      session.pending.push(
        deferredResponseBody(
          response,
          (body: unknown) => {
            for (const [thread, reads] of session.rows) {
              const row = threadRowOf(body, thread);
              if (row !== null) reads.push({ at, row });
            }
          },
          (error) => {
            entry.bodyError = error instanceof Error ? error.message : String(error);
          }
        )
      );
    }
  });
  if (layout === "desktop") {
    await page.goto(`/?assignee=everyone&item=${encodeURIComponent(seed.decoy.row)}`);
    await page.locator(seed.decoy.drawn).waitFor({ timeout: 60_000 });
  } else {
    await page.goto("/?assignee=everyone");
  }
  await page.locator("[data-inbox-row]").first().waitFor({ timeout: 60_000 });
  await quiet(page);
  session.rum = await page
    .waitForFunction(() => window.DD_RUM?.getInternalContext()?.session_id ?? null, undefined, {
      timeout: 30_000,
    })
    .then((handle) => handle.jsonValue() as Promise<string>)
    .catch(() => null);
  return session;
}

async function closeSession(session: Session): Promise<void> {
  await drainResponseBodies(session.pending);
  const made = await session.page.evaluate(() => {
    dispatchEvent(new PageTransitionEvent("pagehide"));
    return window.__press.marks.length;
  });
  const deadline = Date.now() + 30_000;
  while (session.rum !== null && Date.now() < deadline) {
    const taken = (await (await fetch(new URL("/_proxy/rum", baseUrl))).json()) as {
      session?: { id?: string };
      action?: { target?: { name?: string } };
    }[];
    const sent = taken.filter(
      (event) => event.session?.id === session.rum && event.action?.target?.name === MARK
    ).length;
    if (sent >= made) break;
    await pause(250);
  }
  await session.context.close();
}

function selectedRow(page: Page): string | null {
  return new URL(page.url()).searchParams.get("item");
}

function reading(session: Session): boolean {
  return session.layout !== "desktop" && selectedRow(session.page) !== null;
}

async function keysTo(
  session: Session,
  order: readonly string[],
  target: string
): Promise<string[] | null> {
  const { page } = session;
  const listMode = session.layout !== "desktop" && !reading(session);
  const focused = await page.evaluate(
    () =>
      document.activeElement?.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? null
  );
  const from = listMode ? focused : selectedRow(page);
  const at = from === null ? -1 : order.indexOf(from);
  const to = order.indexOf(target);
  if (at === -1 || to === -1) return null;
  if (at === to) return listMode ? ["Enter"] : null;
  const steps: string[] = Array.from({ length: Math.abs(to - at) }, () => (to > at ? "j" : "k"));
  return listMode ? [...steps, "Enter"] : steps;
}

async function boundEvidence(page: Page, selector: string): Promise<BoundEvidence> {
  return page.evaluate((target: string) => {
    const scroller = document.querySelector("[data-inbox-pane-scroller]");
    const box = (element: Element | null) => {
      const rect = element?.getBoundingClientRect();
      return rect === undefined
        ? null
        : { bottom: rect.bottom, height: rect.height, top: rect.top };
    };
    const card = "[data-ask-card], [data-ask-record]";
    const inView = [...(scroller?.querySelectorAll("[data-ask-card]") ?? [])].find((each) =>
      window.__visible(each)
    );
    return {
      cardInView: inView?.getAttribute("data-ask-card") ?? null,
      matches: [...document.querySelectorAll(target)].map((element) => ({
        box: box(element),
        card: element.matches(card),
        hiddenBy:
          element
            .closest("[hidden], [aria-hidden=true], [data-markdown-pending]")
            ?.outerHTML.slice(0, 200) ?? null,
        visible: window.__visible(element),
      })),
      paneText: document.querySelector("#inbox-pane")?.textContent?.slice(0, 600) ?? null,
      scroller: box(scroller),
      scrollTop: scroller?.scrollTop ?? null,
    };
  }, selector);
}

async function press(
  browser: Browser,
  session: Session,
  where: { layout: Layout; kind: PressKind; sequence: Sequence; index: number },
  row: PressRow,
  input: PressRecord["input"],
  base: string
): Promise<PressRecord> {
  const { page } = session;
  await drainResponseBodies(session.pending);
  await page.evaluate((selector: string) => {
    window.__press.target = selector;
  }, row.drawn);
  await page.evaluate((target: string) => window.__layoutMoveRecord.arm(target), row.drawn);
  if (probeSetting === "insertion") {
    await page.evaluate(({ prefix, target }) => window.__insertionProbe?.arm(target, prefix), {
      prefix: insertionProbePrefix(where.layout, where.kind, where.sequence, where.index),
      target: row.drawn,
    });
  }
  const cdp = mode === "profile" ? await session.context.newCDPSession(page) : undefined;
  if (cdp !== undefined) {
    await armProbe(page, row.drawn);
    await browser.startTracing(page, {
      categories: [
        "devtools.timeline",
        "disabled-by-default-devtools.timeline",
        "blink.user_timing",
        "v8.execute",
        "toplevel",
        "loading",
      ],
    });
    await cdp.send("Profiler.enable");
    await cdp.send("Profiler.setSamplingInterval", { interval: 100 });
    await cdp.send("Profiler.start");
  }
  const clickedAt = Date.now();
  if (input.kind === "pointer") {
    await page.locator(`[data-inbox-row="${row.row}"]`).locator("time").first().click();
  } else {
    for (const key of input.keys) await page.keyboard.press(key);
  }
  const found = await page
    .waitForFunction(
      ({ inputsFrom, marksFrom }) => {
        const state = window.__press;
        const inputs = state.inputs.slice(inputsFrom).filter((entry) => entry.type !== "click");
        const last = inputs.at(-1);
        if (last === undefined) return null;
        const index = state.marks.findIndex(
          (mark, at) => at >= marksFrom && window.__markPressedSince(mark.at, mark.context, last.t)
        );
        return index === -1 ? null : { index, inputAt: last.t };
      },
      { inputsFrom: session.from.inputs, marksFrom: session.from.marks },
      { polling: 50, timeout: BOUND_MS + MARK_GRACE_MS }
    )
    .then((handle) => handle.jsonValue() as Promise<{ index: number; inputAt: number }>)
    .catch(() => null);
  const state = await page.evaluate(() => {
    const { inputs, longTasks, marks, resources, jsonReads, visibility } = window.__press;
    return {
      inputs,
      jsonReads,
      longTasks,
      marks,
      now: performance.now(),
      resources,
      timeOrigin: performance.timeOrigin,
      visibility,
    };
  });
  const mark = found === null ? undefined : state.marks[found.index];
  const overBound = mark === undefined || typeof mark.context.over_bound_ms === "number";
  const atBound = overBound ? await boundEvidence(page, row.drawn) : null;
  if (overBound) await page.screenshot({ path: `${base}.png` });
  let probe: ProbeRecord | null = null;
  if (cdp !== undefined) {
    await page.waitForTimeout(1_000);
    const { profile } = await cdp.send("Profiler.stop");
    const trace = await browser.stopTracing();
    const seen = await page.evaluate((target: string) => {
      const value = window.__probe;
      if (value === undefined) return undefined;
      value.stop = true;
      const text = (element: Element) => (element.textContent ?? "").trim().slice(0, 80);
      const layout = (element: Element | null) =>
        element === null ? null : `${element.tagName}.${getComputedStyle(element).display}`;
      const holders = (body: Element) => {
        const found: string[] = [];
        const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
        for (
          let node = walker.nextNode();
          node !== null && found.length < 5;
          node = walker.nextNode()
        ) {
          if ((node.textContent ?? "").trim() === "") continue;
          const holder = node.parentElement?.closest(
            "p, li, pre, h1, h2, h3, h4, h5, h6, td, th, div, button, label"
          );
          found.push(`${layout(holder ?? null)}: ${(node.textContent ?? "").trim().slice(0, 30)}`);
        }
        return found;
      };
      const bodies = [...document.querySelectorAll(`:is(${target}) [data-inbox-open-body]`)].map(
        (body) => ({
          attributes: body
            .getAttributeNames()
            .filter((name) => name.startsWith("data-"))
            .join(" "),
          closed: body.closest('details:not([open]), [hidden], [aria-hidden="true"]') !== null,
          holders: holders(body),
          parent: layout(body.parentElement),
          pending: body.closest("[data-markdown-pending]") !== null,
          tag: body.tagName,
          text: text(body),
          visible: window.__visible(body),
          witnesses: [...body.querySelectorAll('[elementtiming^="inbox-open:"]')].map(
            (witness) => ({
              display: getComputedStyle(witness).display,
              identifier: witness.getAttribute("elementtiming") ?? "",
              parent: layout(witness.parentElement),
              rects: witness.getClientRects().length,
              tag: witness.tagName,
              text: text(witness),
              visible: window.__visible(witness),
            })
          ),
        })
      );
      const entries = value.entries.map((entry, index) => {
        const element = window.__probeElements[index] ?? null;
        return {
          ...entry,
          connected: element?.isConnected ?? false,
          current: element !== null && element.getAttribute("elementtiming") === entry.identifier,
        };
      });
      return { ...value, bodies, entries };
    }, row.drawn);
    writeFileSync(`${base}.cpuprofile`, JSON.stringify(profile));
    writeFileSync(`${base}.trace.json`, trace);
    await cdp.detach();
    probe =
      seen === undefined
        ? null
        : {
            bodies: seen.bodies,
            entries: seen.entries,
            found: seen.found,
            jsonReads: state.jsonReads.filter((entry) => entry.start >= (found?.inputAt ?? 0)),
            native: seen.native,
            painted: seen.painted,
            timeline: seen.timeline,
          };
  }
  let insertionProbe: InsertionProbeRecord | null = null;
  if (probeSetting === "insertion") {
    if (cdp === undefined) await page.waitForTimeout(1_000);
    insertionProbe = await page.evaluate(
      (moment: number | null) => window.__insertionProbe?.stop(moment) ?? null,
      mark?.at ?? null
    );
  }
  const layoutMoves: LayoutMoveRecord | null = await page.evaluate(() =>
    window.__layoutMoveRecord.stop()
  );
  await drainResponseBodies(session.pending);
  const inputAt =
    found?.inputAt ??
    state.inputs
      .slice(session.from.inputs)
      .filter((entry) => entry.type !== "click")
      .at(-1)?.t ??
    null;
  const fresh = state.resources.slice(session.from.resources);
  const threadId = row.row.replace(/^(?:reply|agent):/, "");
  const readAt = mark === undefined ? Number.POSITIVE_INFINITY : state.timeOrigin + mark.at;
  const record: PressRecord = {
    askRead:
      session.threads
        .get(threadId)
        ?.filter((read) => read.at <= readAt)
        .at(-1)?.read ?? null,
    threadRow:
      (session.rows.get(threadId) ?? []).filter((read) => read.at < clickedAt).at(-1)?.row ?? null,
    ...where,
    atBound,
    atMark: mark?.atMark ?? null,
    clickedAt,
    endedAt: state.now,
    input,
    inputAt,
    insertionProbe,
    layoutMoves,
    landed: selectedRow(page),
    longTasks: state.longTasks.slice(session.from.longTasks),
    mark: mark === undefined ? null : { at: mark.at, context: mark.context },
    passedMarks: state.marks
      .slice(session.from.marks)
      .filter((entry) => entry !== mark)
      .map(({ at, context }) => ({ at, context })),
    visibility: state.visibility.slice(session.from.visibility),
    prePress: fresh.filter((entry) => inputAt === null || entry.startTime < inputAt),
    probe,
    resources: fresh.filter((entry) => inputAt !== null && entry.startTime >= inputAt),
    responses: session.responses.slice(session.from.responses),
    row,
    session: session.rum,
    userAgent: session.userAgent,
  };
  Object.assign(session.from, {
    inputs: state.inputs.length,
    longTasks: state.longTasks.length,
    marks: state.marks.length,
    resources: state.resources.length,
    responses: session.responses.length,
    visibility: state.visibility.length,
  });
  if (mark?.context.render_source !== RENDER_SOURCE.frameBound) {
    writeFileSync(`${base}.json`, JSON.stringify(record, null, 1));
    return record;
  }
  const explained = { ...record, afterEstimate: await readAfterEstimate(page) };
  writeFileSync(`${base}.json`, JSON.stringify(explained, null, 1));
  return explained;
}

async function readAfterEstimate(page: Page): Promise<AfterEstimate> {
  await page.evaluate(() => {
    const entries: AfterEstimate["entries"][number][] = [];
    const observer = new PerformanceObserver((list) => {
      const at = performance.now();
      for (const entry of list.getEntries() as (PerformanceEntry & {
        element: Element | null;
        identifier: string;
        paintTime?: number;
        presentationTime?: number | null;
        renderTime: number;
      })[]) {
        entries.push({
          at,
          connected: entry.element === null ? null : entry.element.isConnected,
          identifier: entry.identifier,
          paintTime: entry.paintTime ?? null,
          presentationTime: entry.presentationTime ?? null,
          renderTime: entry.renderTime,
        });
      }
    });
    observer.observe({ type: "element" });
    const frame = document.createElement("div");
    frame.style.cssText =
      "position:fixed;left:0;top:0;width:2px;height:2px;background:#000;z-index:2147483647";
    document.body.append(frame);
    window.__afterEstimate = { entries, forcedAt: performance.now(), frame, observer };
  });
  await page.waitForTimeout(3_000);
  return page.evaluate(() => {
    const { entries, forcedAt, frame, observer } = window.__afterEstimate as NonNullable<
      Window["__afterEstimate"]
    >;
    observer.disconnect();
    frame.remove();
    window.__afterEstimate = undefined;
    return { entries, forcedAt };
  });
}

async function backToList(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => new URL(location.href).searchParams.get("item") === null);
}

async function leave(session: Session, seed: PressSeed, target: string): Promise<void> {
  const { page } = session;
  if (selectedRow(page) !== target) return;
  if (reading(session)) {
    await backToList(page);
    return;
  }
  await page.locator(`[data-inbox-row="${seed.decoy.row}"]`).locator("time").first().click();
  await page.locator(seed.decoy.drawn).waitFor({ timeout: 60_000 });
}

const WITH_TREES = { headers: { "Dispatch-Trees": "1" } } as const;

async function seedTexts(
  seed: PressSeed,
  kinds: readonly PressKind[]
): Promise<Record<string, string[]>> {
  const texts: [string, string[]][] = [];
  for (const kind of kinds) {
    for (const row of new Set(seed.rows[kind].map(({ row }) => row))) {
      const ask = askOfRow(kind, row);
      const root = seed.members[row]?.[0];
      const body =
        ask !== null
          ? await getAsk(ask, WITH_TREES)
          : root === undefined
            ? undefined
            : COMMENT_KINDS[kind]
              ? await getComment(root, WITH_TREES)
              : kind === "issue-message"
                ? await getMessage(seed.issue, root, WITH_TREES)
                : undefined;
      if (body !== undefined) texts.push(...seededTextsOf(body));
    }
  }
  if (kinds.includes("agent")) {
    const agentPosts = new Set(seed.rows.agent.flatMap(({ row }) => seed.members[row] ?? []));
    const conversations = await listAgentMessages(THREAD_SESSION.session_id, WITH_TREES);
    texts.push(...seededTextsOf(conversations).filter(([id]) => agentPosts.has(id)));
  }
  return Object.fromEntries(texts);
}

test("the Inbox open press of each kind of row, recorded", async ({ browser }) => {
  test.skip(out === undefined, "only e2e/acceptance/inbox-open-press.sh runs this");
  if (out === undefined) return;
  test.setTimeout(
    1_800_000 + kinds.length * layouts.length * samples * 2 * (BOUND_MS + MARK_GRACE_MS + 10_000)
  );
  const startedAt = new Date().toISOString();
  const seedContext = await browser.newContext();
  const seed = await seedInboxOpenPress(seedContext, baseUrl, seedSize);
  await seedContext.close();
  const marks: ReaderMarks = await readerMarks();
  const askRows = new Set([
    ...seed.rows["answered-ask"].map(({ row }) => row),
    ...THREAD_FIGURE_KINDS.flatMap((kind) => {
      const { figure, row } = seed.threads[kind];
      return figure?.value === undefined || seed.members[row] !== undefined ? [] : [row];
    }),
  ]);
  const recorded: RecordedSeed = {
    ...seed,
    askThreads: Object.fromEntries(
      await Promise.all(
        [...askRows].map(async (row): Promise<[string, string[]]> => {
          const ask = row.startsWith(REPLY_ROW) ? row.slice(REPLY_ROW.length) : row;
          return [row, ((await getAsk(ask)).replies ?? []).map(({ id }) => id)];
        })
      )
    ),
    texts: await seedTexts(seed, kinds),
  };
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, "seed.json"), JSON.stringify(recorded, null, 1));
  const sizes = Object.entries(seed.lists).map(([list, { size }]) => [list, size]);
  console.log(`inbox-open-press seed (${seedSize}): ${JSON.stringify(Object.fromEntries(sizes))}`);
  const probe = await browser.newPage();
  const elementTiming = await probe.evaluate(() =>
    PerformanceObserver.supportedEntryTypes.includes("element")
  );
  await probe.close();

  await sql("checkpoint");
  const pressureAtStart = readPressure();
  const armed = await fetch(new URL("/_proxy/bodies/arm", baseUrl), {
    body: JSON.stringify({ maxBytes: 128 * 1024 * 1024, pattern: COMMENT_READ.source }),
    headers: { "Content-Type": "application/json" },
    method: "POST",
  });
  if (!armed.ok) throw new Error(`proxy body capture arm failed: ${armed.status}`);
  try {
    for (const layout of layouts) {
      for (const kind of kinds) {
        mkdirSync(join(out, layout, kind), { recursive: true });
        const [first, second] = seed.rows[kind];
        for (let index = 1; index <= samples; index += 1) {
          await busyWrite(kind, seed, index);
          await restoreReaderMarks(marks);
          const session = await openSession(
            browser,
            seed,
            layout,
            `${AGENT}/${layout}/${kind}/first/${index}`
          );
          await press(
            browser,
            session,
            { index, kind, layout, sequence: "first" },
            index % 2 === 1 ? first : second,
            { kind: "pointer" },
            join(out, pressPath(layout, kind, "first", index))
          );
          await closeSession(session);
        }

        await restoreReaderMarks(marks);
        const session = await openSession(
          browser,
          seed,
          layout,
          `${AGENT}/${layout}/${kind}/repeated`
        );
        const order = await session.page.$$eval("[data-inbox-row]", (rows) =>
          rows.map((row) => row.getAttribute("data-inbox-row") ?? "")
        );
        for (let index = 1; index <= samples; index += 1) {
          const row = index % 2 === 1 ? first : second;
          await leave(session, seed, row.row);
          const inReadingView = reading(session);
          let input: PressRecord["input"] = { kind: "pointer" };
          if (index % 2 === 0) {
            const keys = await keysTo(session, order, row.row);
            if (keys === null && inReadingView) await backToList(session.page);
            const reached = keys ?? (await keysTo(session, order, row.row));
            if (reached !== null) input = { keys: reached, kind: "keys" };
          } else if (inReadingView) {
            await backToList(session.page);
          }
          await quiet(session.page);
          await press(
            browser,
            session,
            { index, kind, layout, sequence: "repeated" },
            row,
            input,
            join(out, pressPath(layout, kind, "repeated", index))
          );
        }
        await closeSession(session);
      }
    }
  } finally {
    await fetch(new URL("/_proxy/bodies/disarm", baseUrl), { method: "POST" }).catch(
      () => undefined
    );
    const taken = await (await fetch(new URL("/_proxy/rum", baseUrl))).json();
    writeFileSync(join(out, "rum.json"), JSON.stringify(taken));
  }
  const pressureAtEnd = readPressure();
  const shape: RunShape = {
    chromium: browser.version(),
    elementTiming,
    endedAt: new Date().toISOString(),
    kinds,
    layouts,
    mode,
    pressure: { end: pressureAtEnd, start: pressureAtStart },
    probe: probeSetting,
    processes: Number(process.env.DISPATCH_E2E_PROCESSES ?? "1"),
    samples,
    seed: seedSize,
    startedAt,
    viewports: Object.fromEntries(layouts.map((layout) => [layout, LAYOUTS[layout]])),
    workers: 1,
  };
  writeFileSync(join(out, "run.json"), JSON.stringify(shape, null, 1));
});
