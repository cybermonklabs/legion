/** @stack real its claim is the time the real server and the built web app take to answer a
 *  press of each kind of Inbox row over owners as large as production's largest, as the page's own
 *  `dispatch.inbox.open` mark reports it, which no recording can stand in for */
/*
 * The Inbox open press, recorded for each kind of row the Inbox opens (`inbox-open-press-seed.ts`
 * lists them), in each layout the run names (`LAYOUTS`, `inbox-open-press-record.ts`). It is a
 * measurement, not a row of the browser lane: it runs only when `INBOX_OPEN_PRESS_OUT` names a
 * directory, in Chromium on one worker, and only `e2e/acceptance/inbox-open-press.sh` names it.
 * Its gates are the report's (`e2e/acceptance/inbox-open-press-report.ts`).
 *
 * It runs in two-process mode alone (DISPATCH_E2E_PROCESSES=2), since only that stack serves
 * browser RUM (`e2e/run-server.sh`): the page's own marks reach the round-robin proxy's receiver
 * through Dispatch's forward, as they reach Datadog in production, and the run reads them back
 * from `GET /_proxy/rum`.
 *
 * For each layout and kind it takes two sequences:
 * - `first`: `INBOX_OPEN_PRESS_SAMPLES` fresh browser contexts, one at a time, each with alice's
 *   read marks as the seed left them, each pressing one row of the kind (the two rows in turn)
 *   with a click on its age once the list has settled. Beside the column (desktop) the page opens
 *   at the seed's decoy row, so the pressed row is never the one the page opened with; below 1280
 *   px it opens the list with no row open.
 * - `repeated`: one context, pressing the kind's rows one after another, as many times, with the
 *   cache the earlier presses left: odd presses click the row's age, even ones are keys - `j` and
 *   `k` to the row, opening it as each step does beside the column and in a reading view, or
 *   moving the focus in the list and opening the focused row with Enter.
 * Before each first press of a comment or message kind, the session writes one more comment or
 * message on the owner, as on a busy issue, so the server builds the list again rather than
 * answering one it keeps.
 *
 * Each context's user agent is `inbox-open-press/<layout>/<kind>/first/<index>` or
 * `inbox-open-press/<layout>/<kind>/repeated`, so the server's access log lines of each press are
 * found by it. The page keeps, from its first script on, each trusted input's event time, every
 * `/api/` Resource Timing entry, its long tasks, and each `dispatch.inbox.open` mark the page
 * makes, with what the selected result showed at that mark (the RUM SDK's `addAction` is wrapped
 * to note it, after the page computed the mark). Where the result holds a thread, what it
 * showed includes each reply drawn outside the fold with its ID and the start of its text, the
 * fold, and the stand-ins, pending bodies and raw Markdown in view (`drawnThread`,
 * `inbox-open-press-record.ts`). The driver keeps the ID of every comment each comment read
 * answered, each read of a thread (an ask, a comment thread, an issue message or an Agent
 * conversation), and, from each `GET /api/v1/me/replies`, the reader's row of each seeded thread;
 * `seed.json` holds each answered ask's reply IDs as the API read them once seeded. A press that
 * reaches the bound keeps the pane's state and a screenshot.
 *
 * `INBOX_OPEN_PRESS_MODE=gate` adds nothing else to the page. `profile` adds a CPU profile and a
 * Chromium trace of each press, an Element Timing probe of the result (which tags its elements
 * with `elementtiming`, so it decides no gate), a timeline of what the result showed at each frame,
 * and the time each JSON body took to read and parse.
 */

import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type {
  Browser,
  BrowserContext,
  Page,
  Response as PlaywrightResponse,
} from "@playwright/test";

import { baseUrl, createArtifactComment, createComment, createMessage, getAsk } from "./api";
import { responseAttributionHeader } from "./harness-processes";
import {
  type AskThreadSeen,
  BOUND_MS,
  type BoundEvidence,
  COMMENT_READ,
  DRAWN_THREAD_SCRIPT,
  deferredResponseBody,
  drainResponseBodies,
  LAYOUT_NAMES,
  LAYOUTS,
  type Layout,
  type Mode,
  type PressRecord,
  type ProbeRecord,
  pressPath,
  REQUIRED_PRESSES,
  type RecordedSeed,
  type ResourceEntry,
  type ResponseEntry,
  type ResultSnapshot,
  type RunShape,
  readProxyBody,
  type SeedSize,
  type Sequence,
  type ThreadRowSeen,
  type ThreadView,
  threadReadsOf,
  threadRowOf,
} from "./inbox-open-press-record";
import {
  PRESS_KINDS,
  type PressKind,
  type PressRow,
  type PressSeed,
  type ReaderMarks,
  readerMarks,
  restoreReaderMarks,
  seedInboxOpenPress,
} from "./inbox-open-press-seed";
import { asSession, replyRowId } from "./inbox-threads";
import { pause } from "./issue-layout-seed-support";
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
if (!["production", "small"].includes(seedSize)) {
  throw new Error(`INBOX_OPEN_PRESS_SEED ${seedSize} is not production or small`);
}
if (!Number.isInteger(samples) || samples < 1) {
  throw new Error(`INBOX_OPEN_PRESS_SAMPLES ${samples} is not a whole number of presses`);
}

const AGENT = "inbox-open-press";
const MARK = "dispatch.inbox.open";
/** How long the page must have sent no read before a press. */
const QUIET_MS = 1_500;
/** How long past the bound the driver waits for the page's own mark of a press. */
const MARK_GRACE_MS = 3_000;

/** What the page records from its first script on (`instrument`). */
interface PageState {
  readonly inputs: { type: string; t: number; key: string | null }[];
  readonly resources: ResourceEntry[];
  readonly longTasks: { startTime: number; duration: number }[];
  readonly marks: { at: number; context: Record<string, unknown>; atMark: ResultSnapshot | null }[];
  readonly jsonReads: ProbeRecord["jsonReads"][number][];
  /** The selected result's selector, which the mark's snapshot reads. */
  target: string | null;
  lastRequest: number;
}
declare global {
  interface Window {
    __press: PageState;
    __snapshot: (selector: string, thread?: boolean) => ResultSnapshot;
    __drawnThread: (result: Element, every: boolean) => ThreadView | null;
    __visible: (element: Element) => boolean;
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
    DD_RUM?: DatadogRum;
  }
}

/** The page's own record of a press's evidence, from its first script on. */
function instrument(measureJson: boolean): void {
  const state: PageState = {
    inputs: [],
    jsonReads: [],
    lastRequest: performance.now(),
    longTasks: [],
    marks: [],
    resources: [],
    target: null,
  };
  window.__press = state;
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
  // As the page's own mark reads visibility (`visible`, `lib/browser-timing-draws.ts`): not
  // hidden, not pending its Markdown, and in the viewport and in the pane's scroller.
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
  // Diagnostic only: each native paint entry of an open's target with its eligibility as the
  // page's own watch reads it at delivery, each target added, removed or untagged, and at each
  // mark every body of the result with its tagged targets.
  const shownBy = (element: Element, allowPending: boolean) => {
    const hidden = allowPending
      ? "[hidden], [aria-hidden=true]"
      : "[hidden], [aria-hidden=true], [data-markdown-pending]";
    if (element.closest(hidden) !== null) return false;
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
    const port = element.closest(
      "[data-live-thread], [data-inbox-pane-scroller], [data-margin-sheet]"
    );
    if (port === null) return true;
    const clip = port.getBoundingClientRect();
    return rect.bottom > clip.top && rect.top < clip.bottom;
  };
  const diag = {
    app: [] as Record<string, unknown>[],
    entries: [] as Record<string, unknown>[],
    mutations: [] as Record<string, unknown>[],
  };
  (window as unknown as { __diag: typeof diag }).__diag = diag;
  const OPEN = "inbox-open:";
  type ElementEntry = PerformanceEntry & {
    element: Element | null;
    identifier: string;
    intersectionRect: DOMRectReadOnly;
    loadTime: number;
    paintTime?: number;
    presentationTime?: number | null;
    renderTime: number;
  };
  const describeEntry = (entry: ElementEntry, at: number) => {
    const element = entry.element;
    return {
      at,
      element:
        element === null
          ? null
          : {
              attr: element.getAttribute("elementtiming"),
              connected: element.isConnected,
              inTarget: state.target !== null && element.closest(state.target) !== null,
              tag: element.tagName,
              visible: element.isConnected && shownBy(element, false),
            },
      id: entry.identifier,
      loadTime: entry.loadTime,
      rect: [Math.round(entry.intersectionRect.width), Math.round(entry.intersectionRect.height)],
      paintTime: entry.paintTime ?? null,
      presentationTime: entry.presentationTime ?? null,
      renderTime: entry.renderTime,
    };
  };
  const NativeObserver = PerformanceObserver;
  new NativeObserver((list) => {
    const at = performance.now();
    for (const entry of list.getEntries() as ElementEntry[]) {
      if (entry.identifier.startsWith(OPEN)) diag.entries.push(describeEntry(entry, at));
    }
  }).observe({ buffered: true, type: "element" });
  // The page's own reads of its entries, in its observer's callback and in its `takeRecords()`,
  // each recorded at that call, before the page's own code sees the entries.
  const appRead = (entries: PerformanceEntryList, via: string) => {
    const at = performance.now();
    for (const entry of entries as ElementEntry[]) {
      if (entry.entryType !== "element" || !entry.identifier.startsWith(OPEN)) continue;
      diag.app.push({ ...describeEntry(entry, at), via });
    }
  };
  class ReadObserver extends NativeObserver {
    constructor(callback: PerformanceObserverCallback) {
      super((list, observer) => {
        appRead(list.getEntries(), "callback");
        callback(list, observer);
      });
    }
    override takeRecords(): PerformanceEntryList {
      const records = super.takeRecords();
      appRead(records, "take");
      return records;
    }
  }
  window.PerformanceObserver = ReadObserver;
  new MutationObserver((records) => {
    const at = performance.now();
    for (const record of records) {
      if (record.type === "attributes") {
        const element = record.target as Element;
        const value = element.getAttribute("elementtiming");
        if (!(record.oldValue ?? "").startsWith(OPEN) && !(value ?? "").startsWith(OPEN)) continue;
        diag.mutations.push({ at, kind: "attr", old: record.oldValue, tag: element.tagName, value });
        continue;
      }
      for (const node of record.addedNodes) {
        if (!(node instanceof Element)) continue;
        const value = node.getAttribute("elementtiming");
        if (value?.startsWith(OPEN)) diag.mutations.push({ at, kind: "added", tag: node.tagName, value });
      }
      for (const node of record.removedNodes) {
        if (!(node instanceof Element)) continue;
        const value = node.getAttribute("elementtiming");
        if (value?.startsWith(OPEN))
          diag.mutations.push({ at, kind: "removed", tag: node.tagName, value });
      }
    }
  }).observe(document, {
    attributeFilter: ["elementtiming"],
    attributeOldValue: true,
    attributes: true,
    childList: true,
    subtree: true,
  });
  const openTargets = () => {
    if (state.target === null) return null;
    const results = [...document.querySelectorAll(state.target)];
    const tagged = (root: Element) =>
      [...root.querySelectorAll("[elementtiming]")].filter((element) =>
        (element.getAttribute("elementtiming") ?? "").startsWith(OPEN)
      );
    const describe = (element: Element) => ({
      id: element.getAttribute("elementtiming"),
      tag: element.tagName,
      visible: shownBy(element, true),
    });
    return {
      bodies: results
        .flatMap((result) => [...result.querySelectorAll("[data-inbox-open-body]")])
        .slice(0, 40)
        .map((body) => {
          const shown = shownBy(body, true);
          const targets = tagged(body);
          return {
            pending: body.querySelector("[data-markdown-pending]") !== null,
            shown,
            targets: shown ? targets.slice(0, 6).map(describe) : targets.length,
            text: (body.textContent ?? "").trim().slice(0, 40),
          };
        }),
      outside: results
        .flatMap(tagged)
        .filter((element) => element.closest("[data-inbox-open-body]") === null)
        .slice(0, 10)
        .map(describe),
    };
  };
  window.__snapshot = (selector: string, thread = false): ResultSnapshot => {
    const results = [...document.querySelectorAll(selector)];
    let folded = 0;
    for (const result of results) {
      for (const fold of result.querySelectorAll('button[aria-controls][aria-expanded="false"]')) {
        folded += Number(/\d+/.exec(fold.textContent ?? "")?.[0] ?? "0");
      }
    }
    const snapshot: ResultSnapshot = {
      at: performance.now(),
      folded,
      turns: results.flatMap((result) =>
        [...result.querySelectorAll("[data-inbox-thread-turn]")].map(
          (turn) => turn.getAttribute("data-inbox-thread-turn") ?? ""
        )
      ),
      visible: results.some(visible),
    };
    if (!thread) return snapshot;
    const standIns = results.reduce(
      (sum, result) => sum + result.querySelectorAll("[data-inbox-open-later]").length,
      0
    );
    for (const result of results) {
      const drawn = window.__drawnThread(result, true);
      if (drawn !== null) return { ...snapshot, standIns, thread: drawn };
    }
    return { ...snapshot, standIns, thread: null };
  };
  // The RUM SDK sets `window.DD_RUM` once it loads (`defineGlobal`); its `addAction` is the call
  // every mark of the page makes (`rumMark`, `lib/rum.ts`), on that same object.
  let api: Window["DD_RUM"];
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => api,
    set: (value: NonNullable<Window["DD_RUM"]>) => {
      const addAction = value.addAction.bind(value);
      value.addAction = (name, context) => {
        if (name === "dispatch.inbox.open") {
          state.marks.push({
            at: performance.now(),
            atMark: state.target === null ? null : window.__snapshot(state.target, true),
            context: JSON.parse(JSON.stringify(context ?? {})),
            targets: openTargets(),
          } as PageState["marks"][number]);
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

/** Arms profile mode's probe of `selector`: it tags every element of the result with
 *  `elementtiming` as it is added, so Element Timing reports the result's first paint, and notes
 *  the first frame in which the result is visible, the task after the next frame, and what the
 *  result shows at each frame until the driver stops it. */
async function armProbe(page: Page, selector: string): Promise<void> {
  await page.evaluate((target: string) => {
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
    // The entries' elements, read again when the probe stops: an entry for an element the page
    // has since replaced or detached cannot complete the result.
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
      for (const element of document.querySelectorAll(`${target}, ${target} *`)) {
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
  }, selector);
}

/** Waits until the page has finished every read for `QUIET_MS`. */
async function quiet(page: Page): Promise<void> {
  await page.waitForFunction(
    (quietMs: number) => performance.now() - window.__press.lastRequest > quietMs,
    QUIET_MS,
    { polling: 250, timeout: 60_000 }
  );
}

/** The write a busy owner takes before a first press: one comment or message by the session. */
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

/** The comment IDs a comment read answered: a list's rows, a page's threads, or one thread. */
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

/** One context of a sequence: its page, its RUM session, and every `/api/` response it got. */
interface Session {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly userAgent: string;
  readonly layout: Layout;
  readonly responses: ResponseEntry[];
  readonly pending: (() => Promise<void>)[];
  /** Where each kept list starts for the next press. */
  readonly from: {
    resources: number;
    longTasks: number;
    responses: number;
    marks: number;
    inputs: number;
  };
  rum: string | null;
  readonly threads: Map<string, { readonly at: number; readonly read: AskThreadSeen }[]>;
  readonly rows: Map<string, { readonly at: number; readonly row: ThreadRowSeen }[]>;
}

/** The prefix of an answered ask's Inbox row id, before the ask's own ID. */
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
  await context.addInitScript(instrument, mode === "profile");
  const page = await context.newPage();
  const session: Session = {
    context,
    from: { inputs: 0, longTasks: 0, marks: 0, resources: 0, responses: 0 },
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
      /^\/api\/v1\/(?:asks\/[^/]+|issues\/[^/]+\/messages\/[^/]+|agents\/[^/]+\/messages)$/.test(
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
  // Beside the column the page opens at the decoy; below it, at the list with no row open.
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

/** Sends the page's RUM batch as the page going would, waits until the proxy's receiver holds
 *  each mark the page made, and closes the context. */
async function closeSession(session: Session): Promise<void> {
  await drainResponseBodies(session.pending);
  // The press is over, so the page makes no later mark: one count is all of them.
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

/** The row the page shows: its address's `item`. */
function selectedRow(page: Page): string | null {
  return new URL(page.url()).searchParams.get("item");
}

/** Whether the page shows a row's reading view below 1280 px. */
function reading(session: Session): boolean {
  return session.layout !== "desktop" && selectedRow(session.page) !== null;
}

/** The keys that open `target` from where the page stands, or null where keys cannot reach it: `j`
 *  and `k` steps from the shown row (beside the column, or in a reading view), or from the focused
 *  row of the list followed by Enter. */
async function keysTo(
  session: Session,
  order: readonly string[],
  target: string
): Promise<string[] | null> {
  const { page } = session;
  const listMode = session.layout !== "desktop" && !reading(session);
  // Nothing moves the focus between the last settled press and these keys, so one read holds.
  const focused = await page.evaluate(
    () =>
      document.activeElement?.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? null
  );
  const from = listMode ? focused : selectedRow(page);
  const at = from === null ? -1 : order.indexOf(from);
  const to = order.indexOf(target);
  if (at === -1 || to === -1 || at === to) return null;
  const steps: string[] = Array.from({ length: Math.abs(to - at) }, () => (to > at ? "j" : "k"));
  return listMode ? [...steps, "Enter"] : steps;
}

/** The pane's state at the bound, for a press with no measured mark. */
async function boundEvidence(page: Page, selector: string): Promise<BoundEvidence> {
  return page.evaluate((target: string) => {
    const scroller = document.querySelector("[data-inbox-pane-scroller]");
    const box = (element: Element | null) => {
      const rect = element?.getBoundingClientRect();
      return rect === undefined
        ? null
        : { bottom: rect.bottom, height: rect.height, top: rect.top };
    };
    return {
      matches: [...document.querySelectorAll(target)].map((element) => ({
        box: box(element),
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

/** Presses `row` with `input` and returns what the press did; in profile mode it writes the press's
 *  CPU profile and trace beside its record. */
async function press(
  browser: Browser,
  session: Session,
  where: { layout: Layout; kind: PressKind; sequence: Sequence; index: number },
  row: PressRow,
  input: PressRecord["input"],
  base: string
): Promise<PressRecord> {
  const { page } = session;
  // Bodies from the page load or the move between presses are read before this press is armed.
  await drainResponseBodies(session.pending);
  await page.evaluate((selector: string) => {
    window.__press.target = selector;
  }, row.drawn);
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
  // The press's own mark: the first the page made for an open that started at or after the
  // press's last input (a step the keys passed over may have marked an open of its own).
  const found = await page
    .waitForFunction(
      ({ inputsFrom, marksFrom }) => {
        const state = window.__press;
        const inputs = state.inputs.slice(inputsFrom).filter((entry) => entry.type !== "click");
        const last = inputs.at(-1);
        if (last === undefined) return null;
        const index = state.marks.findIndex((mark, at) => {
          const pressToMark = mark.context.press_to_mark_ms;
          return (
            at >= marksFrom &&
            typeof pressToMark === "number" &&
            mark.at - pressToMark >= last.t - 2
          );
        });
        return index === -1 ? null : { index, inputAt: last.t };
      },
      { inputsFrom: session.from.inputs, marksFrom: session.from.marks },
      { polling: 50, timeout: BOUND_MS + MARK_GRACE_MS }
    )
    .then((handle) => handle.jsonValue() as Promise<{ index: number; inputAt: number }>)
    .catch(() => null);
  // Diagnostic only: after a mark that is not the result's own paint, the page draws one more
  // frame outside the result, and its entries are read for three seconds more, so an entry whose
  // frame's presentation was held shows up with its paint and presentation times.
  const estimated =
    found !== null &&
    (await page.evaluate(
      (index) => window.__press.marks[index]?.context.render_source !== "element",
      found.index
    ));
  if (estimated) {
    await page.evaluate(() => {
      const frame = document.createElement("div");
      frame.id = "inbox-open-diag-frame";
      frame.style.cssText =
        "position:fixed;left:0;top:0;width:2px;height:2px;background:#000;z-index:2147483647";
      document.body.append(frame);
      (window as unknown as { __diag: { forcedAt?: number } }).__diag.forcedAt =
        performance.now();
    });
    await page.waitForTimeout(3_000);
    await page.evaluate(() => document.getElementById("inbox-open-diag-frame")?.remove());
  }
  const state = await page.evaluate(() => {
    const { inputs, longTasks, marks, resources, jsonReads } = window.__press;
    return {
      inputs,
      jsonReads,
      longTasks,
      diag: (
        window as unknown as {
          __diag: {
            app: { at: number }[];
            entries: { at: number }[];
            forcedAt?: number;
            mutations: { at: number }[];
          };
        }
      )
        .__diag,
      marks,
      now: performance.now(),
      resources,
      timeOrigin: performance.timeOrigin,
    };
  });
  const mark = found === null ? undefined : state.marks[found.index];
  const overBound = mark === undefined || typeof mark.context.over_bound_ms === "number";
  const atBound = overBound ? await boundEvidence(page, row.drawn) : null;
  if (overBound) await page.screenshot({ path: `${base}.png` });
  let probe: ProbeRecord | null = null;
  if (cdp !== undefined) {
    // Element Timing reports a paint after the frame it happened in.
    await page.waitForTimeout(1_000);
    const { profile } = await cdp.send("Profiler.stop");
    const trace = await browser.stopTracing();
    // The probe stops in this read, so its one answer is the press's whole record.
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
      const bodies = [...document.querySelectorAll(`${target} [data-inbox-open-body]`)].map(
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
  // CDP response-body reads must run after the mark or bound and after profile capture has stopped.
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
    landed: selectedRow(page),
    longTasks: state.longTasks.slice(session.from.longTasks),
    mark: mark === undefined ? null : { at: mark.at, context: mark.context },
    passedMarks: state.marks
      .slice(session.from.marks)
      .filter((entry) => entry !== mark)
      .map(({ at, context }) => ({ at, context })),
    prePress: fresh.filter((entry) => inputAt === null || entry.startTime < inputAt),
    probe,
    resources: fresh.filter((entry) => inputAt !== null && entry.startTime >= inputAt),
    responses: session.responses.slice(session.from.responses),
    row,
    session: session.rum,
    userAgent: session.userAgent,
    ...({
      diag: {
        app: state.diag.app.filter((entry) => inputAt !== null && entry.at >= inputAt - 1),
        forcedAt: estimated ? (state.diag.forcedAt ?? null) : null,
        entries: state.diag.entries.filter((entry) => inputAt !== null && entry.at >= inputAt - 1),
        mutations: state.diag.mutations.filter(
          (entry) => inputAt !== null && entry.at >= inputAt - 1
        ),
        targets: (mark as { targets?: unknown } | undefined)?.targets ?? null,
      },
    } as object),
  };
  Object.assign(session.from, {
    inputs: state.inputs.length,
    longTasks: state.longTasks.length,
    marks: state.marks.length,
    resources: state.resources.length,
    responses: session.responses.length,
  });
  writeFileSync(`${base}.json`, JSON.stringify(record, null, 1));
  return record;
}

/** Leaves a row's reading view for the list, below 1280 px, at the row the reader left. */
async function backToList(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => new URL(location.href).searchParams.get("item") === null);
}

/** Moves the page off `target` where it shows it already, so the next press of `target` opens
 *  it: a second press on the shown row opens nothing. Beside the column it presses the decoy. */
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

test("the Inbox open press of each kind of row, recorded", async ({ browser }) => {
  test.skip(out === undefined, "only e2e/acceptance/inbox-open-press.sh runs this");
  if (out === undefined) return;
  // Each press waits at most its bound and the grace for its mark, and each context its RUM
  // flush; the rest is the seed and the page loads.
  test.setTimeout(
    1_800_000 + kinds.length * layouts.length * samples * 2 * (BOUND_MS + MARK_GRACE_MS + 10_000)
  );
  const startedAt = new Date().toISOString();
  const seedContext = await browser.newContext();
  const seed = await seedInboxOpenPress(seedContext, baseUrl, seedSize);
  await seedContext.close();
  const marks: ReaderMarks = await readerMarks();
  // Each answered ask's replies as the API reads them, which each press's own read of the ask is
  // held to: the seed hands back the ask's ID alone (`seedAskThread`).
  const recorded: RecordedSeed = {
    ...seed,
    askThreads: Object.fromEntries(
      await Promise.all(
        seed.rows["answered-ask"].map(
          async ({ row }): Promise<[string, string[]]> => [
            row,
            ((await getAsk(row.slice(REPLY_ROW.length))).replies ?? []).map(({ id }) => id),
          ]
        )
      )
    ),
  };
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, "seed.json"), JSON.stringify(recorded, null, 1));
  console.log(`inbox-open-press seed (${seedSize}): ${JSON.stringify(seed.lists)}`);
  const probe = await browser.newPage();
  const elementTiming = await probe.evaluate(() =>
    PerformanceObserver.supportedEntryTypes.includes("element")
  );
  await probe.close();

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
          let input: PressRecord["input"] = { kind: "pointer" };
          if (index % 2 === 0) {
            const keys = await keysTo(session, order, row.row);
            if (keys === null && reading(session)) await backToList(session.page);
            const reached = keys ?? (await keysTo(session, order, row.row));
            if (reached !== null) input = { keys: reached, kind: "keys" };
          } else if (reading(session)) {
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
  const shape: RunShape = {
    chromium: browser.version(),
    elementTiming,
    endedAt: new Date().toISOString(),
    kinds,
    layouts,
    mode,
    processes: Number(process.env.DISPATCH_E2E_PROCESSES ?? "1"),
    samples,
    seed: seedSize,
    startedAt,
    viewports: Object.fromEntries(layouts.map((layout) => [layout, LAYOUTS[layout]])),
    workers: 1,
  };
  writeFileSync(join(out, "run.json"), JSON.stringify(shape, null, 1));
});
