// The speed check c-speed on a running preview: each page for one experiment over 1 day and
// 7 days, at 1280x800 and 390x844, cold and warm, with its three controls.
//
//   bun perf/c-speed.ts <origin> [--experiment ID] [--pages experiment,timeline,overview]
//     [--hours 24,168] [--sizes 1280x800,390x844] [--samples N] [--revision COMMIT]
//     [--chrome PATH | --cdp URL] [--network none|laptop|phone] [--restart COMMAND]
//     [--delay-ms N] [--no-control] [--out DIR]
//
// The origin is the preview's HTTPS address on the private network, or http://127.0.0.1:<port>
// on the preview host, where the script sends the probe caller header that the edge would set.
//
// Cold: each sample opens a new browser context, so it has no cache, no cookies and no open
// connection, and with --restart the script runs that command first and waits for /healthz to
// say ready (for the preview: `systemctl --user restart legion-activity-preview.service`).
// Warm: two reloads in the same context after each cold load.
// First useful content: navigation start to the first frame with the page's data in the viewport
// and no loading or warming message (the Timeline also needs its rows and the bars of its chart).
// Each load also lists its reads, and as `unusedPreloads` any read the HTML answer started that
// the page did not take by first content, and any read the load sent again after an answer other
// than 503. A page reads the window control's other windows ahead once its first content is on
// the page: each load records `firstContentMs` and `readAheadStartMs`, the first read the page sent
// for another window than the address's (waiting for it at most 10 s after first content).
// Interaction: a press on the first collapsed row of the page (on the Overview a check-in row's
// disclosure, or for an experiment, which has no check-in rows, the list of hosts whose records
// end early; on the Experiment page a role; on the Timeline a group) to the first frame that shows
// the row open with its content (on the Timeline, the rows under the group, which the page reads
// from the server; `stateMs` is the frame that first shows the row as open); and a change of the
// window: `ms` to the first frame with the new window's data (the address names the window, no
// pending status is on the page, and the page shows content), and `pendingMs` to the first frame
// where the control shows the new window and the page shows either its pending status
// (`pendingShown`) or the new data. A change between windows read ahead sends no read. The change
// comes once the page's reads have all answered, as a reader's would after reading the page;
// `quietAfterMs` says how long after first content that was.
// The bounds: 2,000 ms for first content, 300 ms for an interaction (a press or a change of window).
//
// Three controls run with the samples:
//   - The delay control: the same pages with every /api/ read held back 3,000 ms (--delay-ms)
//     must fail the load bound. If they pass, the instrument cannot see a slow page.
//   - The window control: the same pages, with each /api/ read for another window than the one
//     the page loaded held until the address names that window and 500 ms more; so the read ahead
//     cannot fill the cache, and the new window's data come at least 500 ms after the change. Each
//     change of window must show its pending status first and its data after the interaction
//     bound; otherwise the instrument cannot tell a change that waits for its data from one that
//     does not.
//   - The setup control separates the measuring setup from the page: a new context opens a data:
//     page (no network: the browser's own cost of a new context) and /healthz (the connection's
//     cost: name lookup, TCP, TLS, and a 1 ms answer); with curl on PATH, curl times the same
//     connection without a browser. A cold load's time before its request leaves the browser is
//     the setup's; the rest is the page's.
// --no-control skips the delay and window controls.
//
// --network emulates a laptop (40 ms, 50 Mbit/s) or a phone (150 ms, 12 Mbit/s, CPU slowed 4x)
// for a run on the preview host or a local build; a run from a real client uses none.
// --cdp attaches to a running browser, which must allow a new context for each sample: the
// script never clears the cookies or cache of a browser someone uses.
// Verdict (perf/speed-verdict.ts): FAIL when a sample is over its bound, a load read the same data
// twice, or a load started its read ahead before its first content; UNKNOWN when the experiment
// has no sessions, a press reached no row, a load on an offered window sent no read ahead, the
// delay or window control did not fail as it must, or no --restart ran; PASS otherwise. Exit
// status 0 only on PASS.
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { type Browser, type Cdp, openBrowser } from "./cdp";
import {
  interactionBoundMs,
  loadBoundMs,
  type PageName,
  type Sample,
  speedVerdict,
  timeoutAsText,
} from "./speed-verdict";

const { values, positionals } = parseArgs({
  args: Bun.argv.slice(2),
  allowPositionals: true,
  options: {
    experiment: { type: "string", default: "linux-exp-vlx-x86-02" },
    pages: { type: "string", default: "experiment,timeline,overview" },
    hours: { type: "string", default: "24,168" },
    sizes: { type: "string", default: "1280x800,390x844" },
    samples: { type: "string", default: "3" },
    revision: { type: "string" },
    chrome: { type: "string" },
    cdp: { type: "string" },
    network: { type: "string", default: "none" },
    restart: { type: "string" },
    "delay-ms": { type: "string", default: "3000" },
    "no-control": { type: "boolean", default: false },
    out: { type: "string" },
  },
});

const [origin] = positionals;
if (!origin) {
  console.error("Usage: bun perf/c-speed.ts <origin> [options]; see the comment at the top.");
  process.exit(2);
}
const base = new URL(origin);
const loopback = base.protocol === "http:" && ["127.0.0.1", "localhost"].includes(base.hostname);
if (base.protocol !== "https:" && !loopback) throw new Error("Use HTTPS, or HTTP on 127.0.0.1.");
const identity: Record<string, string> = loopback
  ? { "Tailscale-User-Login": "activity-preview-probe@localhost" }
  : {};

const pageWaitMs = 30_000;
// A page sends its read ahead a frame after its first content, once its own reads are done.
const readAheadWaitMs = 10_000;
// The window control answers a held read this long after the address names its window.
const windowHoldMs = 500;
const pages = values.pages.split(",") as PageName[];
const hoursList = values.hours.split(",").map(Number);
const sizes = values.sizes.split(",").map((size) => {
  const [width, height] = size.split("x").map(Number);
  if (!width || !height) throw new Error(`Bad size ${size}`);
  return { width, height, mobile: width < 600 };
});
const samples = Number(values.samples);
const delayMs = Number(values["delay-ms"]);
const networks = {
  none: null,
  laptop: { latency: 40, throughput: 50e6 / 8, cpu: 1 },
  phone: { latency: 150, throughput: 12e6 / 8, cpu: 4 },
} as const;
const network = networks[values.network as keyof typeof networks];
if (network === undefined) throw new Error(`Unknown --network ${values.network}`);

const pagePaths: Record<PageName, string> = {
  experiment: "/experiment",
  timeline: "/timeline",
  overview: "/",
};
for (const page of pages) if (!(page in pagePaths)) throw new Error(`Unknown page ${page}`);

function pageUrl(page: PageName, hours: number) {
  const params = new URLSearchParams({ experiment: values.experiment, hours: String(hours) });
  return new URL(`${pagePaths[page]}?${params}`, base).href;
}

// --- In the page -------------------------------------------------------------------------------

// Runs before the page's own scripts in every document of a context. It notes the first read the
// page sends for another window than the address's: its read ahead. The delay control holds every
// /api/ read --delay-ms; the window control holds each /api/ read for another window than the one
// the page loaded until the address names that window, and then `windowHoldMs` more.
function pageScript(page: PageName, control?: "delay" | "window") {
  return `(() => {
  const apiDelayMs = ${control === "delay" ? delayMs : 0};
  const holdWindows = ${control === "window"};
  const sleep = (ms) => new Promise((done) => setTimeout(done, ms));
  const hoursOf = (href) => new URL(href, location.href).searchParams.get("hours");
  const loadedHours = hoursOf(location.href);
  let readAhead;
  window.__speedReadAhead = new Promise((done) => { readAhead = done; });
  // The page's /api/ reads still on their way, and when the last of them answered: a window change
  // waits until the page is quiet, so that it comes after the read ahead, as a reader's would.
  window.__speedApiOpen = 0;
  window.__speedApiAnswered = 0;
  const fetch = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(String(input instanceof Request ? input.url : input), location.href);
    if (!url.pathname.startsWith("/api/")) return fetch(input, init);
    const hours = url.searchParams.get("hours");
    if (hours !== null && hours !== hoursOf(location.href) && window.__speedReadAheadAt === undefined) {
      window.__speedReadAheadAt = performance.now();
      readAhead(window.__speedReadAheadAt);
    }
    window.__speedApiOpen += 1;
    const settled = () => {
      window.__speedApiOpen -= 1;
      window.__speedApiAnswered = performance.now();
    };
    try {
      if (apiDelayMs > 0) await sleep(apiDelayMs);
      if (holdWindows && hours !== null && hours !== loadedHours) {
        while (hoursOf(location.href) !== hours) await sleep(5);
        await sleep(${windowHoldMs});
      }
      const answer = await fetch(input, init);
      // The read has answered once its body is in; the page reads its own copy meanwhile.
      answer.clone().arrayBuffer().catch(() => {}).finally(settled);
      return answer;
    } catch (error) {
      settled();
      throw error;
    }
  };
  const visible = (element) => {
    const box = element.getBoundingClientRect();
    return box.width > 0 && box.height > 0 && box.bottom > 0 && box.right > 0 &&
      box.top < innerHeight && box.left < innerWidth;
  };
  const inked = (canvas) => {
    if (!canvas || !canvas.width || !canvas.height) return false;
    const pixels = canvas.getContext("2d")?.getImageData(0, 0, canvas.width, canvas.height).data;
    if (!pixels) return false;
    for (let alpha = 3; alpha < pixels.length; alpha += 4) if (pixels[alpha]) return true;
    return false;
  };
  // What the page shows now: "content", "error", or null while it loads.
  window.__speedState = () => {
    if (document.querySelector(".load-error[role=alert]")) return "error";
    if (document.querySelector(".loading, .warming-notice")) return null;
    if (!document.querySelector("header h1")) return null;
    if (${JSON.stringify(page)} === "timeline") {
      if (document.querySelector('[data-testid="timeline-empty"]')) return "content";
      const result = document.querySelector('[data-testid="timeline-result"]');
      if (!result || !result.querySelector("button")) return null;
      return inked(result.querySelector(".minimap-plot canvas")) ? "content" : null;
    }
    const parts = document.querySelectorAll("main section, main table, main dl");
    for (const part of parts) if (visible(part)) return "content";
    return null;
  };
  // Calls back on the first animation frame at which test() holds, with that frame's time.
  window.__speedFrame = (test, timeoutMs) => new Promise((done) => {
    const started = performance.now();
    // The frame's own timestamp can precede the input that caused it, so read the clock.
    const check = () => {
      const value = test();
      if (value) return done({ ms: performance.now(), value });
      if (performance.now() - started > timeoutMs) return done({ ms: null, value: "timeout" });
      requestAnimationFrame(check);
    };
    requestAnimationFrame(check);
  });
  const first = () => window.__speedFrame(window.__speedState, ${pageWaitMs}).then(({ ms, value }) => {
    window.__speedPaint = { ms, state: value };
  });
  if (document.readyState === "loading") addEventListener("DOMContentLoaded", first);
  else first();
})();`;
}

// The navigation's phases and the page's assets and reads, from the browser's own clock.
const timingsScript = `(() => {
  const [n] = performance.getEntriesByType("navigation");
  const at = (value) => (value > 0 ? Math.round(value) : null);
  const resources = performance.getEntriesByType("resource")
    .filter((entry) => { const path = new URL(entry.name).pathname;
      return path.startsWith("/assets/") || path.startsWith("/api/"); })
    .map((entry) => { const url = new URL(entry.name);
      return { path: url.pathname, ...(url.pathname.startsWith("/api/") ? { query: url.search } : {}),
        initiator: entry.initiatorType, status: entry.responseStatus, start: at(entry.startTime),
        end: at(entry.responseEnd), transfer: entry.transferSize, body: entry.encodedBodySize,
        decoded: entry.decodedBodySize }; });
  return JSON.stringify({
    fetchStart: at(n.fetchStart), dnsStart: at(n.domainLookupStart), dnsEnd: at(n.domainLookupEnd),
    connectStart: at(n.connectStart), tlsStart: at(n.secureConnectionStart),
    connectEnd: at(n.connectEnd), requestStart: at(n.requestStart),
    responseStart: at(n.responseStart), responseEnd: at(n.responseEnd),
    domContentLoaded: at(n.domContentLoadedEventEnd), protocol: n.nextHopProtocol, resources,
  });
})()`;

// --- In the browser ----------------------------------------------------------------------------

interface Tab {
  sessionId: string;
  close(): Promise<void>;
}

async function newTab(
  browser: Browser,
  size: (typeof sizes)[number],
  script: string | null
): Promise<Tab> {
  const { cdp } = browser;
  // Each sample needs its own context: a cold load must not reuse a cache or a sign-in. An
  // attached browser that refuses a new context stops the run; the script never clears the
  // cookies or cache of a browser someone uses.
  let context: string;
  try {
    context = (await cdp.send<{ browserContextId: string }>("Target.createBrowserContext", {}))
      .browserContextId;
  } catch (error) {
    throw new Error(
      `The browser refused a new context, which each sample needs (${error instanceof Error ? error.message : error}). Let c-speed start its own browser (--chrome), or attach one that allows new contexts.`
    );
  }
  const { targetId } = await cdp.send<{ targetId: string }>("Target.createTarget", {
    url: "about:blank",
    browserContextId: context,
  });
  const { sessionId } = await cdp.send<{ sessionId: string }>("Target.attachToTarget", {
    targetId,
    flatten: true,
  });
  const send = (method: string, params: Record<string, unknown> = {}) =>
    cdp.send(method, params, sessionId);
  await send("Page.enable");
  await send("Network.enable");
  await send("Emulation.setDeviceMetricsOverride", {
    width: size.width,
    height: size.height,
    deviceScaleFactor: size.mobile ? 3 : 1,
    mobile: size.mobile,
  });
  await send("Emulation.setTouchEmulationEnabled", { enabled: size.mobile });
  if (Object.keys(identity).length)
    await send("Network.setExtraHTTPHeaders", { headers: identity });
  if (network) {
    await send("Network.emulateNetworkConditions", {
      offline: false,
      latency: network.latency,
      downloadThroughput: network.throughput,
      uploadThroughput: network.throughput,
    });
    await send("Emulation.setCPUThrottlingRate", { rate: network.cpu });
  }
  if (script) await send("Page.addScriptToEvaluateOnNewDocument", { source: script });
  return {
    sessionId,
    close: async () => {
      await cdp.send("Target.closeTarget", { targetId }).catch(() => {});
      await cdp.send("Target.disposeBrowserContext", { browserContextId: context });
    },
  };
}

async function evaluate<T>(cdp: Cdp, tab: Tab, expression: string): Promise<T> {
  const answer = await cdp.send<{
    result: { value?: unknown };
    exceptionDetails?: { text: string; exception?: { description?: string } };
  }>("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true }, tab.sessionId);
  if (answer.exceptionDetails) {
    throw new Error(answer.exceptionDetails.exception?.description ?? answer.exceptionDetails.text);
  }
  return answer.result.value as T;
}

async function navigate(cdp: Cdp, tab: Tab, url: string | null) {
  const loaded = cdp.once("Page.loadEventFired", tab.sessionId, pageWaitMs);
  const started = performance.now();
  if (url === null) await cdp.send("Page.reload", { ignoreCache: false }, tab.sessionId);
  else await cdp.send("Page.navigate", { url }, tab.sessionId);
  await loaded;
  return performance.now() - started;
}

async function firstContent(cdp: Cdp, tab: Tab) {
  const paint = await evaluate<{ ms: number | null; state: string } | null>(
    cdp,
    tab,
    `new Promise((done) => { const wait = () => window.__speedPaint ? done(window.__speedPaint) : setTimeout(wait, 20); wait(); })`
  );
  const timings: {
    resources: { path: string; query?: string; initiator: string; status: number }[];
  } = JSON.parse(await evaluate<string>(cdp, tab, timingsScript));
  const reads = timings.resources.filter(({ path }) => path.startsWith("/api/"));
  // The HTML answer starts the page's first read and the page takes that answer once
  // (server/preload.ts, web/src/api.ts), so a read it started that the page has not taken by first
  // content named the wrong read.
  const untaken = await evaluate<string[]>(cdp, tab, "Object.keys(window.__activityPreload ?? {})");
  // A read this load sent again after an answer other than 503 (which the page retries by design)
  // cost the server a second read of the same data.
  const answered = new Set<string>();
  const repeated: string[] = [];
  for (const { path, query, status } of reads) {
    const read = `${path}${query ?? ""}`;
    if (answered.has(read)) repeated.push(read);
    if (status !== 503) answered.add(read);
  }
  // The page reads the other windows ahead a frame after its first content, once its own reads
  // are done, so a load that drew its content waits for that read, at most readAheadWaitMs.
  const readAhead = await evaluate<number | null>(
    cdp,
    tab,
    paint?.state === "content"
      ? `Promise.race([window.__speedReadAhead, new Promise((done) => setTimeout(() => done(null), ${readAheadWaitMs}))])`
      : "window.__speedReadAheadAt ?? null"
  );
  // Both on the page's clock, to a tenth of a millisecond, so their order is kept.
  const tenth = (value: number | null | undefined) =>
    value == null ? null : Math.round(value * 10) / 10;
  return {
    ms: paint?.ms === null || paint === null ? null : Math.round(paint.ms),
    state: paint?.state,
    firstContentMs: tenth(paint?.ms),
    readAheadStartMs: tenth(readAhead),
    timings,
    reads: reads.map(({ path, query }) => `${path}${query ?? ""}`),
    unusedPreloads: [...untaken, ...repeated],
  };
}

// The collapsed rows a press opens on each page, in order of preference: the press opens the first
// visible match of the first selector that has one. On the Overview a check-in row's own
// disclosure (`li.overview-item` in web/src/surfaces/overview/checkin.tsx: an earlier summary,
// then a done issue's "Show N more"); an experiment has no issue records, so its Overview has no
// check-in rows, and there the press opens the list of hosts whose agent records end early
// (`LaggingHosts`, a row for each host). On the Experiment page the roles, and on the Timeline the
// groups. The selectors leave out every other disclosure, such as the coverage notice or the
// Experiment page's merged pull requests.
const pressRows: Record<PageName, readonly string[]> = {
  overview: [
    'main section[aria-label="Earlier summaries"] li.overview-item > details:not([open]) > summary',
    "main li.overview-item > details:not([open]) > summary",
    "main .overview-lagging > details:not([open]) > summary",
  ],
  experiment: [
    'main section[aria-labelledby="experiment-roles"] li > details:not([open]) > summary',
  ],
  timeline: ['[data-testid="timeline-result"] button[aria-label^="Expand"]'],
};

// A press on the first collapsed row of the page, to the first frame that shows the open row's
// content: the details' body, or on the Timeline the rows under the group (which the page reads
// from the server). `stateMs` is the first frame that shows the row as open. The Timeline draws
// the row again when it opens, so its rows are found again by their labels, never kept.
async function press(cdp: Cdp, tab: Tab, page: PageName, size: (typeof sizes)[number]) {
  const target =
    page === "timeline"
      ? `document.querySelector(${JSON.stringify(pressRows.timeline[0])})`
      : `${JSON.stringify(pressRows[page])}.map((selector) => [...document.querySelectorAll(selector)]
          .find((s) => { const b = s.getBoundingClientRect(); return b.width > 0 && b.height > 0; }))
          .find(Boolean)`;
  const box = await evaluate<{ x: number; y: number } | null>(
    cdp,
    tab,
    `(() => { const t = ${target}; if (!t) return null; t.scrollIntoView({ block: "center" });
      const b = t.getBoundingClientRect(); window.__speedTarget = t;
      window.__speedLabel = (t.getAttribute("aria-label") || "").replace(/^Expand /, "");
      window.__speedRows = document.querySelectorAll('[data-testid="timeline-result"] .row-label[data-level="role"]').length;
      return { x: b.left + b.width / 2, y: b.top + b.height / 2 }; })()`
  );
  if (!box) return null;
  const [state, content] =
    page === "timeline"
      ? [
          `() => !!document.querySelector('[data-testid="timeline-result"] button[aria-label="Collapse ' +
             CSS.escape(window.__speedLabel) + '"]')`,
          `() => document.querySelectorAll('[data-testid="timeline-result"] .row-label[data-level="role"]').length > window.__speedRows`,
        ]
      : [
          `() => window.__speedTarget.parentElement.open`,
          `() => { const d = window.__speedTarget.parentElement; if (!d.open) return false;
             return [...d.children].some((c) => c.tagName !== "SUMMARY" && c.getBoundingClientRect().height > 0); }`,
        ];
  // The listener is in place before the input is sent: on a busy page an input sent at once could
  // reach the page first, and the press would read as a timeout with no click seen.
  await evaluate(
    cdp,
    tab,
    `(() => { window.__speedPress = new Promise((resolve) => {
       setTimeout(() => resolve({ ms: null, stateMs: null, clicked: null }), 12000);
       addEventListener("click", (event) => {
         const at = event.timeStamp;
         const control = event.target.closest?.("button, summary, a");
         const clicked = control ? (control.getAttribute("aria-label") || control.textContent.trim()).slice(0, 60) : event.target.tagName;
         const since = ({ ms }) => (ms === null ? null : ms - at);
         Promise.all([window.__speedFrame(${state}, 10000), window.__speedFrame(${content}, 10000)])
           .then(([s, c]) => resolve({ ms: since(c), stateMs: since(s), clicked }));
       }, { once: true, capture: true });
     }); return true; })()`
  );
  if (size.mobile) {
    for (const type of ["touchStart", "touchEnd"]) {
      await cdp.send(
        "Input.dispatchTouchEvent",
        { type, touchPoints: type === "touchEnd" ? [] : [{ x: box.x, y: box.y }] },
        tab.sessionId
      );
    }
  } else {
    for (const type of ["mousePressed", "mouseReleased"]) {
      await cdp.send(
        "Input.dispatchMouseEvent",
        { type, x: box.x, y: box.y, button: "left", clickCount: 1 },
        tab.sessionId
      );
    }
  }
  const result = await evaluate<{
    ms: number | null;
    stateMs: number | null;
    clicked: string | null;
  }>(cdp, tab, "window.__speedPress");
  // No click reached the page: the instrument, not the page, failed, so the press has no time.
  if (result.clicked === null) return { ms: Number.NaN, stateMs: null, clicked: null };
  return {
    ms: result.ms === null ? Number.POSITIVE_INFINITY : Math.round(result.ms),
    stateMs: result.stateMs === null ? null : Math.round(result.stateMs),
    clicked: result.clicked,
  };
}

// Waits until the page has no /api/ read on its way and none answered in the last `quietMs`, at
// most `pageWaitMs`: a reader picks a window after the page has shown its data, by which time the
// page's read ahead has answered unless it is slow. `quietAfterMs` is how long that took from the
// first content; null when the page was still reading at the end of the wait.
async function settle(cdp: Cdp, tab: Tab, firstContentMs: number | null | undefined) {
  const quietMs = 250;
  const at = await evaluate<number | null>(
    cdp,
    tab,
    `window.__speedFrame(() => window.__speedApiOpen === 0 &&
      performance.now() - window.__speedApiAnswered > ${quietMs}, ${pageWaitMs}).then(({ ms }) => ms)`
  );
  return {
    quietAfterMs: at === null || firstContentMs == null ? null : Math.round(at - firstContentMs),
  };
}

// A change of the window. `ms`: to the first frame with the new window's data: the address names
// it, no pending status is on the page, and the page shows content (or an error, which is not
// done). `pendingMs`: to the first frame where the control shows the new window and the page shows
// its pending status or the new data; `pendingShown` says which. A change to a window the page
// read ahead sends no read, so the check waits for no read.
async function changeWindow(cdp: Cdp, tab: Tab, hours: number) {
  const next = hours === 24 ? 168 : 24;
  const result = await evaluate<{
    pendingMs: number | null;
    pendingShown: boolean;
    ms: number | null;
    state: string;
  } | null>(
    cdp,
    tab,
    `(async () => {
      const select = document.querySelector('select[aria-label="Window"]');
      if (!select) return null;
      const pending = () => document.querySelector("[data-window-pending]") !== null;
      const named = () => new URLSearchParams(location.search).get("hours") === "${next}";
      const at = performance.now();
      select.value = "${next}";
      select.dispatchEvent(new Event("change", { bubbles: true }));
      const [feedback, data] = await Promise.all([
        window.__speedFrame(() => select.value === "${next}" &&
          (pending() ? "pending" : named() && window.__speedState() === "content" && "data"),
          ${pageWaitMs}),
        window.__speedFrame(() => named() && !pending() && window.__speedState(), ${pageWaitMs}),
      ]);
      const since = ({ ms }) => (ms === null ? null : ms - at);
      return { pendingMs: since(feedback), pendingShown: feedback.value === "pending",
        ms: since(data), state: data.value };
    })()`
  );
  const time = (ms: number | null | undefined) =>
    ms == null ? Number.POSITIVE_INFINITY : Math.round(ms);
  return {
    pendingMs: time(result?.pendingMs),
    pendingShown: result?.pendingShown ?? false,
    ms: time(result?.ms),
    state: result?.state ?? "no window control",
  };
}

// --- The run -----------------------------------------------------------------------------------

const results: Sample[] = [];
function record(sample: Sample) {
  results.push(sample);
  console.log(JSON.stringify(sample, timeoutAsText));
}

async function readyAfterRestart() {
  if (!values.restart) return;
  const restart = Bun.spawnSync(["bash", "-c", values.restart], {
    stdout: "inherit",
    stderr: "inherit",
  });
  if (restart.exitCode !== 0) throw new Error(`--restart exited ${restart.exitCode}`);
  const deadline = Date.now() + 180_000;
  while (Date.now() < deadline) {
    const answer = await fetch(new URL("/healthz", base), { headers: identity }).catch(() => null);
    if (answer?.status === 200) return;
    await Bun.sleep(250);
  }
  throw new Error("The preview did not answer /healthz 200 within 180 s of the restart");
}

async function curlControl() {
  if (!Bun.which("curl")) return;
  for (let i = 0; i < 5; i++) {
    const curl = Bun.spawnSync([
      "curl",
      "-sS",
      "-o",
      "/dev/null",
      "-w",
      "%{json}",
      ...Object.entries(identity).flatMap(([name, value]) => ["-H", `${name}: ${value}`]),
      new URL("/healthz", base).href,
    ]);
    const w = JSON.parse(curl.stdout.toString() || "{}");
    const ms = (seconds: number) => Math.round(seconds * 1000);
    record({
      kind: "curl",
      ms: ms(w.time_total),
      timings: {
        dns: ms(w.time_namelookup),
        connect: ms(w.time_connect),
        tls: ms(w.time_appconnect),
        firstByte: ms(w.time_starttransfer),
        status: w.http_code,
      },
    });
  }
}

async function setupControl(browser: Browser, size: (typeof sizes)[number]) {
  const blank = await newTab(browser, size, null);
  try {
    const ms = await navigate(browser.cdp, blank, "data:text/html,<p>setup</p>");
    record({ kind: "setup-data", size: `${size.width}x${size.height}`, ms: Math.round(ms) });
  } finally {
    await blank.close();
  }
  const health = await newTab(browser, size, null);
  try {
    await navigate(browser.cdp, health, new URL("/healthz", base).href);
    const timings = JSON.parse(await evaluate<string>(browser.cdp, health, timingsScript));
    record({
      kind: "setup-healthz",
      size: `${size.width}x${size.height}`,
      ms: timings.responseEnd,
      timings,
    });
  } finally {
    await health.close();
  }
}

async function measureCell(
  browser: Browser,
  page: PageName,
  hours: number,
  size: (typeof sizes)[number],
  control?: "delay" | "window"
) {
  const { cdp } = browser;
  const where = {
    page,
    hours,
    size: `${size.width}x${size.height}`,
    ...(control ? { control } : {}),
  };
  if (!control) await readyAfterRestart();
  const tab = await newTab(browser, size, pageScript(page, control));
  try {
    // The window control needs one load before it changes the window.
    const phases = control === "window" ? (["cold"] as const) : (["cold", "warm", "warm"] as const);
    let lastContentMs: number | null | undefined;
    for (const phase of phases) {
      await navigate(cdp, tab, phase === "cold" ? pageUrl(page, hours) : null);
      const paint = await firstContent(cdp, tab);
      lastContentMs = paint.firstContentMs;
      record({
        kind: "load",
        ...where,
        phase,
        ms: paint.ms ?? Number.POSITIVE_INFINITY,
        bound: loadBoundMs,
        state: paint.state,
        timings: paint.timings,
        reads: paint.reads,
        unusedPreloads: paint.unusedPreloads,
        firstContentMs: paint.firstContentMs,
        readAheadStartMs: paint.readAheadStartMs,
      });
      if (control || paint.state !== "content") continue;
      const pressed = await press(cdp, tab, page, size);
      record(
        pressed === null
          ? {
              kind: "press",
              ...where,
              phase,
              ms: Number.NaN,
              bound: interactionBoundMs,
              state: "no target",
            }
          : { kind: "press", ...where, phase, bound: interactionBoundMs, ...pressed }
      );
    }
    if (control !== "delay") {
      // The window control holds the read ahead until the change, so its page is never quiet.
      const quiet = control ? {} : await settle(cdp, tab, lastContentMs);
      record({
        kind: "window",
        ...where,
        phase: control ? "cold" : "warm",
        ...quiet,
        ...(await changeWindow(cdp, tab, hours)),
        bound: interactionBoundMs,
      });
    }
  } finally {
    await tab.close();
  }
}

const preview = await fetch(new URL("/api/preview", base), {
  headers: identity,
  signal: AbortSignal.timeout(10_000),
});
const served = (await preview.json()) as { revision?: string };
console.log(
  JSON.stringify({ origin: base.origin, revision: served.revision, network: values.network })
);
if (values.revision && served.revision !== values.revision) {
  throw new Error(`The preview serves ${served.revision}, not ${values.revision}`);
}

/** The experiment's sessions over 7 days, from the server's list; null when it is not listed. */
async function experimentSessions(): Promise<number | null> {
  const url = new URL(
    `/api/experiment/list?${new URLSearchParams({ hours: "168", scope: "all" })}`,
    base
  );
  const deadline = Date.now() + 180_000;
  while (true) {
    const answer = await fetch(url, { headers: identity, signal: AbortSignal.timeout(60_000) });
    if (answer.status === 503 && Date.now() < deadline) {
      await Bun.sleep(2_000);
      continue;
    }
    if (!answer.ok) throw new Error(`${url.pathname} answered HTTP ${answer.status}`);
    const list: { experiments: { id: string; sessions: number }[] } = await answer.json();
    return list.experiments.find(({ id }) => id === values.experiment)?.sessions ?? null;
  }
}
// A page for an experiment with no sessions draws an empty page quickly, which proves nothing.
const sessions = await experimentSessions();
console.log(JSON.stringify({ experiment: values.experiment, sessions }));

const browser = await openBrowser({ chrome: values.chrome, cdpUrl: values.cdp });
console.log(JSON.stringify({ browser: browser.version, kind: browser.kind }));
try {
  await curlControl();
  for (let sample = 0; sample < samples; sample++) {
    for (const size of sizes) {
      await setupControl(browser, size);
      for (const page of pages) {
        for (const hours of hoursList) await measureCell(browser, page, hours, size);
      }
    }
  }
  if (!values["no-control"]) {
    for (const size of sizes) {
      for (const page of pages) {
        await measureCell(browser, page, hoursList[0] ?? 24, size, "delay");
        await measureCell(browser, page, hoursList[0] ?? 24, size, "window");
      }
    }
  }
} finally {
  await browser.stop();
}

// --- The verdict -------------------------------------------------------------------------------

const { summary, verdict } = speedVerdict(results, {
  experiment: values.experiment,
  sessions,
  restart: Boolean(values.restart),
  controls: !values["no-control"],
});
console.log(JSON.stringify({ summary }, timeoutAsText));
if (values.out) {
  await mkdir(values.out, { recursive: true });
  await writeFile(join(values.out, "samples.json"), JSON.stringify(results, timeoutAsText, 1));
  await writeFile(join(values.out, "summary.json"), JSON.stringify(summary, timeoutAsText, 1));
}
console.log(verdict);
process.exit(verdict === "PASS" ? 0 : 1);
