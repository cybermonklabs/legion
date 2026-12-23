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
 * `/api/` Resource Timing entry, its long tasks, every element entry Chromium reports, and each
 * `dispatch.inbox.open` mark the page makes, with what the selected result showed at that mark
 * (the RUM SDK's `addAction` is wrapped to note it, after the page computed the mark). What it
 * showed includes the element entries kept since navigation whose elements stood in view and
 * demanded there (`MARK_END_SCRIPT`), from which the report finds the element that ended the mark.
 * Where the result holds a thread, what it showed includes each reply drawn outside the fold
 * with its ID and the start of its text, the fold, and the stand-ins, pending bodies and raw
 * Markdown in view (`drawnThread`, `inbox-open-press-record.ts`). The driver keeps the ID of
 * every comment each comment read answered, each read of a thread (an ask, a comment thread, an
 * issue message or an Agent conversation), and, from each `GET /api/v1/me/replies`, the reader's
 * row of each seeded thread; `seed.json` holds the reply IDs of each answered ask, and of each
 * thread figure's row that names no members, as the API read them once seeded. A press that
 * reaches the bound keeps the pane's state and a screenshot.
 *
 * Every run keeps, from before each press until its record is read, the read-only record of the
 * result (`LAYOUT_MOVE_SCRIPT`): its element paints, the insertions of their elements, and, for
 * each element Chromium painted out of view, the frames and the entering transitions that place
 * the page's own move of it into view, against which the report checks a mark whose end the
 * application credited from such a move. It writes nothing to the page.
 *
 * `INBOX_OPEN_PRESS_MODE=gate` adds nothing else to the page. `profile` adds a CPU profile and a
 * Chromium trace of each press, an Element Timing probe of the result (which tags its elements
 * with `elementtiming`, so it decides no gate), a timeline of what the result showed at each frame,
 * and the time each JSON body took to read and parse.
 *
 * `INBOX_OPEN_PRESS_PROBE=insertion`, in either mode, adds the insertion probe and no profiler or
 * trace (`insertionProbeScript`, `inbox-open-press-record.ts`): from before each press until a
 * second after its mark, it tags each untagged element the shared holder list names on the run's
 * build (`INBOX_OPEN_HOLDER_KINDS`, `TIMING_SIDE`) as it is put into the result, and records the
 * insertions, the element paints, and the demanded elements in view at the page's mark with that
 * mark's moment, from which the report computes the press's end with the shared end rule on either
 * build. The base's gates and the eligibility control run it; the candidate's gates do not.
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
import { RENDER_SOURCE } from "../web/src/lib/timing-contract";
import { baseUrl, createArtifactComment, createComment, createMessage, getAsk } from "./api";
import { responseAttributionHeader } from "./harness-processes";
import {
  type AfterEstimate,
  type AskThreadSeen,
  BOUND_MS,
  type BoundEvidence,
  type BuildSide,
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
import { asSession, replyRowId } from "./inbox-threads";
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
/** The build the insertion probe reads, as the launch path names the run's side (`TIMING_SIDE`,
 *  `timing-job-launch.sh`), which the run's placement records: it tags that build's elements
 *  alone. */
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
  readonly visibility: { at: number; state: string }[];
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
    __resultShown: (results: readonly Element[], visible: (element: Element) => boolean) => boolean;
    __resultCounts: (results: readonly Element[]) => {
      folded: number;
      standIns: number;
      turns: string[];
    };
    /** Installed by `MARK_END_SCRIPT`, from the page's navigation. */
    __markEnd: () => MarkEndEntry[];
    /** Installed by `LAYOUT_MOVE_SCRIPT`, in every run. */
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
    /** Installed only where `INBOX_OPEN_PRESS_PROBE` is `insertion`. */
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
    visibility: [],
  };
  window.__press = state;
  // A hidden page abandons an open (`inbox-open-timing.ts`), so each change is an attempt's
  // evidence.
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
          const at = performance.now();
          // The mark is the moment the end rule reads the view at, on either build.
          window.__insertionProbe?.decide(at);
          state.marks.push({
            at,
            atMark:
              state.target === null
                ? null
                : { ...window.__snapshot(state.target, true), ending: window.__markEnd() },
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

/** Arms profile mode's probe of `selector`: it tags every element of the result with
 *  `elementtiming` as it is added, but in the pane's head only the parts the application times
 *  there (`PANE_HEAD_TIMED`) and what they hold, so Element Timing reports the result's first
 *  paint, and notes the first frame in which the result is visible, the task after the next frame,
 *  and what the result shows at each frame until the driver stops it. */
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
    visibility: number;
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
  await context.addInitScript({ content: RESULT_SHOWN_SCRIPT });
  await context.addInitScript({ content: RESULT_COUNTS_SCRIPT });
  await context.addInitScript({ content: MARK_END_SCRIPT });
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
  // Each move before these keys was awaited to the address it set, so one read holds.
  const listMode = session.layout !== "desktop" && !reading(session);
  // Nothing moves the focus between the last settled press and these keys, so one read holds.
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

/** The pane's state at the bound, for a press with no measured mark: which piece of the result is
 *  the ask's card, and whose card stands in the scroller's view, if any. */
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

/** Diagnostic only, never merged. How long after a press's record the pane's landing is read:
 *  many times the column's settle and quiet (`DOCUMENT_SETTLE_MS`, `COLUMN_QUIET_MS`, 200 ms
 *  each), so a placement still moving at the mark has stopped by then. */
const LANDING_SETTLE_MS = 1_500;

/** Diagnostic only. alice's read mark on a thread as the database holds it, null with none. */
async function readMarkOf(thread: string): Promise<string | null> {
  const value = await sql(
    `select coalesce((select to_json(read_through) #>> '{}' from user_threads where login = 'alice' and thread_id = '${thread}'::uuid), '')`
  );
  return value === "" ? null : value;
}

/** Diagnostic only. A timestamp in microseconds, so replies written in one millisecond still
 *  order against a read mark. */
function micros(at: string): number {
  const parts = /^(.*T\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:?\d\d)$/.exec(at);
  if (parts === null) return Date.parse(at) * 1_000;
  return (
    Date.parse(`${parts[1]}${parts[3]}`) * 1_000 + Number((parts[2] ?? "").padEnd(6, "0").slice(0, 6))
  );
}

interface LandingAsk {
  readonly question: string;
  readonly replies: readonly { readonly id: string; readonly created_at: string; readonly body: string }[];
}

/** Diagnostic only. Each pressed ask's question and replies, read once: no press of a decision
 *  writes to its thread. */
const landingAsks = new Map<string, Promise<LandingAsk>>();

/** Diagnostic only. Where the reading pane stands once its placement settled, found by what both
 *  builds draw alike and never by an Inbox open tag: the scroller by its test id, the decision's
 *  question by its text, the options and answer action of its answer form, and the first reply
 *  of its thread that the reader had not read at the press, by the reply's own `Note N:` words.
 *  Its screenshot goes to `shot`. */
async function readLanding(
  page: Page,
  askId: string,
  threadRow: ThreadRowSeen | null,
  markBefore: string | null,
  shot: string
): Promise<object> {
  const read =
    landingAsks.get(askId) ??
    getAsk(askId).then((answer) => {
      const ask = answer as unknown as {
        question?: string;
        replies?: { id: string; created_at: string; body?: string }[];
      };
      return {
        question: (ask.question ?? "").trim(),
        replies: (ask.replies ?? []).map(({ body, created_at, id }) => ({
          body: body ?? "",
          created_at,
          id,
        })),
      };
    });
  landingAsks.set(askId, read);
  const [ask] = await Promise.all([read, page.waitForTimeout(LANDING_SETTLE_MS)]);
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
  // The page's own unread rule (`unreadWrites`): a row the server calls read holds nothing
  // unread, and an unread row's replies after its mark are.
  const after = (mark: string | null) =>
    ask.replies.find((reply) => mark === null || micros(reply.created_at) > micros(mark)) ?? null;
  const byRow = threadRow === null ? undefined : threadRow.unread ? after(threadRow.read_through) : null;
  const firstUnread = byRow !== undefined ? byRow : markBefore === null ? null : after(markBefore);
  const token =
    firstUnread === null
      ? null
      : (/^Note \d+:/.exec(firstUnread.body.trim())?.[0] ??
        firstUnread.body.replace(/\s+/g, " ").trim().slice(0, 40));
  const view = await page.evaluate(
    ({ askId, question, token }) => {
      const norm = (text: string | null | undefined) => (text ?? "").replace(/\s+/g, " ").trim();
      const scrollers = [
        ...document.querySelectorAll<HTMLElement>('[data-testid="inbox-pane-scroller"]'),
      ];
      const scroller = scrollers.find((each) => each.checkVisibility()) ?? null;
      if (scroller === null) return { scrollers: scrollers.length };
      const box = scroller.getBoundingClientRect();
      const viewTop = Math.max(box.top, 0);
      const viewBottom = Math.min(box.bottom, window.innerHeight);
      const shown = (element: Element) =>
        element.closest('[hidden], [aria-hidden="true"]') === null &&
        element.checkVisibility({ opacityProperty: true, visibilityProperty: true });
      // Any part of any element in the view, and every element whole in it.
      const place = (elements: readonly Element[]) => {
        const rects = elements
          .map((element) => element.getBoundingClientRect())
          .filter((rect) => rect.width > 0 && rect.height > 0);
        if (rects.length === 0) return null;
        return {
          anyInView: rects.some((rect) => rect.bottom > viewTop && rect.top < viewBottom),
          bottom: Math.round(Math.max(...rects.map((rect) => rect.bottom)) - box.top),
          fullyInView: rects.every((rect) => rect.top >= viewTop && rect.bottom <= viewBottom),
          top: Math.round(Math.min(...rects.map((rect) => rect.top)) - box.top),
        };
      };
      const ours = (element: Element) =>
        element
          .closest('[data-proof-block-type="ask"]')
          ?.querySelector(`[data-ask-answer-form="${askId}"], [data-ask-card="${askId}"]`) != null;

      let questionSelector = "text node equal to the ask's question";
      let questions: Element[] = [];
      const walker = document.createTreeWalker(scroller, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const holder = node.parentElement;
        if (holder !== null && norm(node.textContent) === question && !questions.includes(holder))
          questions.push(holder);
      }
      if (questions.length === 0) {
        questionSelector = "p whose text is the ask's question";
        questions = [...scroller.querySelectorAll("p")].filter(
          (each) => norm(each.textContent) === question
        );
      }
      const questionTarget =
        questions.find((each) => shown(each) && ours(each)) ??
        questions.find(shown) ??
        questions[0] ??
        null;

      const forms = [...scroller.querySelectorAll(`[data-ask-answer-form="${askId}"]`)];
      const form = forms.find(shown) ?? forms[0] ?? null;
      const options =
        form === null
          ? []
          : [...form.querySelectorAll('input[type="radio"], input[type="checkbox"]')].map(
              (input) => input.closest("label") ?? input
            );
      const submits = form === null ? [] : [...form.querySelectorAll('button[type="submit"]')];

      const threads = [...scroller.querySelectorAll(`[data-testid="thread-${askId}"]`)];
      const thread = threads.find(shown) ?? threads[0] ?? null;
      const replies = thread === null ? [] : [...thread.querySelectorAll("li[data-reply]")];
      const unreadIndex =
        token === null ? -1 : replies.findIndex((reply) => norm(reply.textContent).includes(token));
      const unreadMatches =
        token === null
          ? 0
          : replies.filter((reply) => norm(reply.textContent).includes(token)).length;
      const words = (element: Element | null | undefined) =>
        element == null ? null : norm(element.textContent).slice(0, 80);

      const atTop = document.elementFromPoint(box.left + box.width / 2, viewTop + 8);
      return {
        atTop: {
          block: atTop?.closest('[data-proof-block-type="ask"]') != null,
          reply: atTop?.closest("li[data-reply]") != null,
          words: words(atTop?.closest("li[data-reply], p, h1, h2, h3, h4, li, div")),
        },
        clientHeight: scroller.clientHeight,
        controls: {
          form: form === null ? null : place([form]),
          formMatches: forms.length,
          optionWords: options.map((option) => norm(option.textContent)),
          options: place(options),
          place: place([...options, ...submits]),
          selector: `[data-ask-answer-form="${askId}"] :is(input[type=radio], input[type=checkbox]) -> label, button[type=submit]`,
          submitWords: submits.map((submit) => norm(submit.textContent)),
          submits: place(submits),
        },
        firstUnread: {
          index: unreadIndex,
          matches: unreadMatches,
          place: unreadIndex === -1 ? null : place([replies[unreadIndex]]),
          selector: `[data-testid="thread-${askId}"] li[data-reply] holding "${token ?? ""}"`,
        },
        question: {
          inBlock: questionTarget === null ? null : ours(questionTarget),
          matches: questions.length,
          place: questionTarget === null ? null : place([questionTarget]),
          selector: questionSelector,
          shownMatches: questions.filter(shown).length,
        },
        scrollHeight: scroller.scrollHeight,
        scrollTop: Math.round(scroller.scrollTop),
        scrollers: scrollers.length,
        thread: {
          firstReply: words(replies[0]),
          folds: thread === null
            ? []
            : [...thread.querySelectorAll("button")]
                .map((button) => norm(button.textContent))
                .filter((label) => /earlier repl/.test(label)),
          matches: threads.length,
          place: thread === null ? null : place([thread]),
          replies: replies.length,
        },
        view: { bottom: Math.round(viewBottom - box.top), top: Math.round(viewTop - box.top) },
      };
    },
    { askId, question: ask.question, token }
  );
  await page.screenshot({ path: shot });
  return {
    ...view,
    firstUnreadReply:
      firstUnread === null
        ? null
        : {
            id: firstUnread.id,
            index: ask.replies.indexOf(firstUnread),
            source: byRow !== undefined ? "threadRow" : "read mark",
            token,
          },
    markAfter: await readMarkOf(askId),
    markBefore,
    questionText: ask.question,
    readAt: Date.now(),
    replies: ask.replies.length,
    settleMs: LANDING_SETTLE_MS,
    threadRow,
  };
}

/** Presses `row` with `input` and returns what the press did; in profile mode it writes the press's
 *  CPU profile and trace beside its record. The insertion probe, where the run has it, is armed
 *  before profile mode's, so its observer tags first. */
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
  const markBefore = where.kind === "decision" ? await readMarkOf(row.row) : null;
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
  // The press's own mark: the first the page made for an open that started at or after the
  // press's last input (`markPressedSince`; a step the keys passed over may have marked an open of
  // its own).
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
    // Element Timing reports a paint after the frame it happened in; profile mode waited already.
    if (cdp === undefined) await page.waitForTimeout(1_000);
    insertionProbe = await page.evaluate(
      (moment: number | null) => window.__insertionProbe?.stop(moment) ?? null,
      mark?.at ?? null
    );
  }
  const layoutMoves: LayoutMoveRecord | null = await page.evaluate(() =>
    window.__layoutMoveRecord.stop()
  );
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
  // Diagnostic only: where the pane landed once its placement settled.
  const landed =
    where.kind === "decision"
      ? ({
          ...record,
          landing: await readLanding(page, row.row, record.threadRow, markBefore, `${base}.landing.png`),
        } as PressRecord)
      : record;
  // Diagnostic only: the page's log of each Inbox open watch's arms, stops and ends.
  await page.waitForTimeout(400);
  const trace = await page.evaluate(() => {
    const w = window as unknown as { __inboxOpenTrace?: object[] };
    const taken = w.__inboxOpenTrace ?? [];
    w.__inboxOpenTrace = [];
    return taken;
  });
  const traced = { ...landed, trace } as PressRecord;
  if (mark?.context.render_source !== RENDER_SOURCE.frameBound) {
    writeFileSync(`${base}.json`, JSON.stringify(traced, null, 1));
    return traced;
  }
  const explained = { ...traced, afterEstimate: await readAfterEstimate(page) };
  writeFileSync(`${base}.json`, JSON.stringify(explained, null, 1));
  return explained;
}

/** After a mark that ended at a frame estimate, and never before one, watches the page's element
 *  entries live, draws one frame outside every result and keeps watching for 3 s: an entry of the
 *  result's paint that arrives then was held until that frame. An entry delivered before this
 *  starts is not seen here. The wait delays the press after it by 3 s. */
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
  // The capture reads, for three seconds after its own frame, three times the open's own
  // one-second wait for a native entry, any entry of the result that the page still receives.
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
  // The page load or press before this was awaited past its address change, so one read holds.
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
  // held to, and those of each row whose known thread figure the report counts by them, a row
  // that names no members: the seed hands back an ask's ID alone (`seedAskThread`).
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

  // The production seed writes enough WAL to request checkpoints while it loads, and the last one,
  // paced against `checkpoint_timeout`, would write the seed's dirty buffers through the presses
  // (e2e/harness-postgres.ts). One taken now, at once, hands them to the kernel before the presses;
  // with fsync off the kernel writes them to disk on its own schedule, and the io pressure the run
  // records over its timed phase shows any of that writeback.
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
          // `leave` and the press before it were each awaited to the address it set, so one read
          // holds.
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
