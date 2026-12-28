// The speed check c-speed on a running preview: each page for one experiment over 1 day and
// 7 days, at 1280x800 and 390x844, cold and warm, three samples of each, with its three controls.
//
//   bun perf/c-speed.ts <origin> --experiment ID [--pages experiment,timeline,overview]
//     [--hours 24,168] [--sizes 1280x800,390x844] [--samples N] [--revision COMMIT]
//     [--chrome PATH | --cdp URL] [--network none|laptop|phone] [--restart COMMAND]
//     [--delay-ms N] [--no-control] [--out DIR]
//
// The experiment comes from --experiment, or else from the environment variable
// ACTIVITY_EXPERIMENT; with neither, the script stops before it sends a request.
// The defaults are what the check asks (`checkMatrix` in perf/speed-verdict.ts). A run with fewer
// pages, windows, sizes or samples is a reduced run: its verdict says so and is never PASS. An
// argument with a value the script does not know stops it before it sends a request.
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
// Each load and each window change lists its document's /api/ reads as `apiReads`: path and
// query, HTTP status, when the page sent each and had its answer (on the page's clock), and whether
// it was the read ahead; so a change that waited shows the read it waited for. Each load also
// lists as `unusedPreloads` any read the HTML answer started that the page did not take by first
// content, and any read the load sent again after an answer other than 503. A page reads the window control's other windows ahead once its first content is on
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
// (`pendingShown`) or the new data. A change between windows read ahead sends no read. After each
// load and its press, the script waits up to 2,000 ms after first content for the page's reads,
// the read ahead among them, to answer: `quietAfterMs` says how long after first content they had
// all answered (null when they had not by then). The change comes once the page's reads have all
// answered, as a reader's would after reading the page (it waits up to 30 s), and records the
// same `quietAfterMs`.
// The bounds: 2,000 ms for first content and for the reads after it, 300 ms for an interaction (a
// press or a change of window) and for the pending status of a change whose data come later.
//
// Three controls run with the samples:
//   - The delay control: the same pages with every /api/ read held back 3,000 ms (--delay-ms)
//     must fail the load bound. If they pass, the instrument cannot see a slow page.
//   - The window control: the same pages, with each /api/ read for another window than the one
//     the page loaded held until the address names that window and 500 ms more; so the read ahead
//     cannot fill the cache, and the new window's data come at least 500 ms after the change. Each
//     change of window must show its pending status within the interaction bound and its data
//     after it; otherwise the instrument cannot tell a change that waits for its data from one that
//     does not.
//   - The setup control separates the measuring setup from the page. In a context made for it, a
//     tab navigates to a data: page: the timer runs from the navigate command to the load event,
//     so it holds the DevTools round trip, the first navigation of a new context (with the start
//     of a renderer process for the page, when the browser starts one) and a document parsed with
//     no network; the context and tab are made before the timer starts. Then /healthz (the
//     connection's cost: name lookup, TCP, TLS, and a 1 ms answer); with curl on PATH, curl times
//     the same connection without a browser. A cold load's time before its request leaves the
//     browser is the setup's; the rest is the page's.
// --no-control skips the delay and window controls.
//
// --network emulates a laptop (40 ms, 50 Mbit/s) or a phone (150 ms, 12 Mbit/s, CPU slowed 4x)
// for a run on the preview host or a local build; a run from a real client uses none.
// --cdp attaches to a running browser, which must allow a new context for each sample: the
// script never clears the cookies or cache of a browser someone uses.
// Verdict (perf/speed-verdict.ts): FAIL when a sample is over its bound (a load's first content,
// its reads after first content, a press, a change of window, a slow change's pending status), a
// load read the same data twice, or a load started its read ahead before its first content;
// UNKNOWN when the run is reduced, a cell sample lacks its cold load, warm load, press or window
// change, the experiment has no sessions in a window measured, a press reached no row, a load on
// an offered window sent no read ahead, the delay or window control did not fail as it must in
// each page and size, or no --restart ran; PASS otherwise. Exit status 0 only on PASS.
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { offeredWindows } from "../web/src/offered-windows";
import { type Browser, type Cdp, ContextRefused, openBrowser, openTab, type Tab } from "./cdp";
import { pageScript, pageWaitMs } from "./speed-page";
import {
  type ApiRead,
  checkMatrix,
  interactionBoundMs,
  loadBoundMs,
  type PageName,
  pageNames,
  type Sample,
  speedVerdict,
  timeoutAsText,
} from "./speed-verdict";

const { values, positionals } = parseArgs({
  args: Bun.argv.slice(2),
  allowPositionals: true,
  options: {
    experiment: { type: "string" },
    pages: { type: "string", default: checkMatrix.pages.join(",") },
    hours: { type: "string", default: checkMatrix.hours.join(",") },
    sizes: { type: "string", default: checkMatrix.sizes.join(",") },
    samples: { type: "string", default: String(checkMatrix.samples) },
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

/** Stops the script on an argument it cannot use, before it sends a request. */
function usage(problem: string): never {
  console.error(
    `c-speed: ${problem}\nUsage: bun perf/c-speed.ts <origin> [options]; see the comment at the top.`
  );
  process.exit(2);
}

const [origin] = positionals;
if (!origin) usage("no origin");
if (!URL.canParse(origin)) usage(`the origin ${origin} is no URL`);
const base = new URL(origin);
const loopback = base.protocol === "http:" && ["127.0.0.1", "localhost"].includes(base.hostname);
if (base.protocol !== "https:" && !loopback) usage("use HTTPS, or HTTP on 127.0.0.1");
// The script names no experiment of its own: the reader gives the one to measure.
const experiment =
  values.experiment ||
  process.env.ACTIVITY_EXPERIMENT ||
  usage("no experiment: give --experiment <id> or set ACTIVITY_EXPERIMENT");
const identity: Record<string, string> = loopback
  ? { "Tailscale-User-Login": "activity-preview-probe@localhost" }
  : {};

// A page sends its read ahead a frame after its first content, once its own reads are done.
const readAheadWaitMs = 10_000;
// Each list argument is checked against the names the script knows, never looked up in an
// object, where `constructor` or `__proto__` would find the object's prototype.
const pages = values.pages
  .split(",")
  .map(
    (name) =>
      pageNames.find((page) => page === name) ??
      usage(`unknown page ${name}: the pages are ${pageNames.join(", ")}`)
  );
const hoursList = values.hours
  .split(",")
  .map(
    (text) =>
      offeredWindows.find(({ hours }) => String(hours) === text)?.hours ??
      usage(
        `unknown --hours ${text}: the window control offers ${offeredWindows.map(({ hours }) => hours).join(", ")}`
      )
  );
const sizes = values.sizes.split(",").map((size) => {
  const [, width, height] = /^([1-9]\d*)x([1-9]\d*)$/.exec(size) ?? usage(`bad size ${size}`);
  return { width: Number(width), height: Number(height), mobile: Number(width) < 600 };
});
if (!/^[1-9]\d*$/.test(values.samples)) usage(`bad --samples ${values.samples}`);
const samples = Number(values.samples);
if (!/^\d+$/.test(values["delay-ms"])) usage(`bad --delay-ms ${values["delay-ms"]}`);
const delayMs = Number(values["delay-ms"]);
const networks = {
  none: null,
  laptop: { latency: 40, throughput: 50e6 / 8, cpu: 1 },
  phone: { latency: 150, throughput: 12e6 / 8, cpu: 4 },
} as const;
const networkNames = ["none", "laptop", "phone"] as const;
const networkName =
  networkNames.find((name) => name === values.network) ??
  usage(`unknown --network ${values.network}: the networks are ${networkNames.join(", ")}`);
const network = networks[networkName];

const pagePaths: Record<PageName, string> = {
  experiment: "/experiment",
  timeline: "/timeline",
  overview: "/",
};

function pageUrl(page: PageName, hours: number) {
  const params = new URLSearchParams({ experiment, hours: String(hours) });
  return new URL(`${pagePaths[page]}?${params}`, base).href;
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

async function newTab(
  browser: Browser,
  size: (typeof sizes)[number],
  script: string | null
): Promise<Tab> {
  // Each sample needs its own context: a cold load must not reuse a cache or a sign-in. An
  // attached browser that refuses a new context stops the run; the script never clears the
  // cookies or cache of a browser someone uses. openTab runs the set-up below in the tab and
  // closes the tab and its context when a step fails, so no failed tab is left open.
  try {
    return await openTab(browser.cdp, true, async (send) => {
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
    });
  } catch (error) {
    if (!(error instanceof ContextRefused)) throw error;
    throw new Error(
      `${error.message}. Each sample needs a new context: let c-speed start its own browser (--chrome), or attach one that allows new contexts.`,
      { cause: error }
    );
  }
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

// The page's /api/ reads so far, as the script in the page noted them (perf/speed-page.ts).
const apiReadsScript = "window.__speedApiReads ?? []";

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

// Waits until the page has no /api/ read on its way and none answered in the last `quietMs`, or
// until `waitMs` after its first content. `quietAfterMs`: how long after first content the last of
// its reads answered (0 when all had answered before it); null when it was still reading at the
// end of the wait. After a load the wait is the load bound, so null is over it. Before a change of
// window it is `pageWaitMs`: a reader picks a window after the page has shown its data, by which
// time the page's read ahead has answered unless it is slow.
async function settle(
  cdp: Cdp,
  tab: Tab,
  firstContentMs: number | null | undefined,
  waitMs: number
) {
  if (firstContentMs == null) return { quietAfterMs: null };
  const quietMs = 250;
  // The end of the wait leaves `quietMs` after the bound, so a read that answered at the bound
  // still shows as quiet.
  const answered = await evaluate<number | null>(
    cdp,
    tab,
    `(() => {
      const quiet = () => window.__speedApiOpen === 0 &&
        performance.now() - window.__speedApiAnswered > ${quietMs};
      return window.__speedFrame(() => quiet() || performance.now() > ${firstContentMs + waitMs + quietMs},
        ${pageWaitMs + waitMs}).then(() => (quiet() ? window.__speedApiAnswered : null));
    })()`
  );
  return {
    quietAfterMs: answered === null ? null : Math.max(0, Math.round(answered - firstContentMs)),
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

// One sample of a cell (`sample`, from 0), or a control's cell (`control`).
async function measureCell(
  browser: Browser,
  page: PageName,
  hours: number,
  size: (typeof sizes)[number],
  of: { sample: number } | { control: "delay" | "window" }
) {
  const { cdp } = browser;
  const control = "control" in of ? of.control : undefined;
  const where = { page, hours, size: `${size.width}x${size.height}`, ...of };
  if (!control) await readyAfterRestart();
  const tab = await newTab(browser, size, pageScript(page, control, delayMs));
  try {
    // The window control needs one load before it changes the window.
    const phases = control === "window" ? (["cold"] as const) : (["cold", "warm", "warm"] as const);
    let lastState: string | null | undefined;
    let lastContentMs: number | null | undefined;
    for (const phase of phases) {
      await navigate(cdp, tab, phase === "cold" ? pageUrl(page, hours) : null);
      const paint = await firstContent(cdp, tab);
      lastState = paint.state;
      lastContentMs = paint.firstContentMs;
      const load: Sample = {
        kind: "load",
        ...where,
        phase,
        ms: paint.ms ?? Number.POSITIVE_INFINITY,
        bound: loadBoundMs,
        state: paint.state,
        timings: paint.timings,
        unusedPreloads: paint.unusedPreloads,
        firstContentMs: paint.firstContentMs,
        readAheadStartMs: paint.readAheadStartMs,
      };
      if (control || paint.state !== "content") {
        record({ ...load, apiReads: await evaluate<ApiRead[]>(cdp, tab, apiReadsScript) });
        continue;
      }
      // The press comes while the read ahead may still be on its way, as a reader's can. Then the
      // load waits for its reads, the read ahead among them, up to the load bound after its first
      // content: a read ahead that answers later leaves a reader who picks its window waiting.
      const pressed = await press(cdp, tab, page, size);
      const quiet = await settle(cdp, tab, paint.firstContentMs, loadBoundMs);
      record({ ...load, ...quiet, apiReads: await evaluate<ApiRead[]>(cdp, tab, apiReadsScript) });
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
      if (lastState !== "content") {
        // A page that never drew its content has no window to change from: the change is not
        // measured (its load already counts over its bound).
        record({
          kind: "window",
          ...where,
          phase: control ? "cold" : "warm",
          ms: Number.NaN,
          bound: interactionBoundMs,
          state: "no content to change from",
          apiReads: await evaluate<ApiRead[]>(cdp, tab, apiReadsScript),
        });
        return;
      }
      // The window control holds the read ahead until the change, so its page is never quiet.
      const quiet = control ? {} : await settle(cdp, tab, lastContentMs, pageWaitMs);
      record({
        kind: "window",
        ...where,
        phase: control ? "cold" : "warm",
        ...quiet,
        ...(await changeWindow(cdp, tab, hours)),
        apiReads: await evaluate<ApiRead[]>(cdp, tab, apiReadsScript),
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

/** The experiment's sessions in a window, from the server's list; null when it is not listed. */
async function experimentSessions(hours: number): Promise<number | null> {
  const url = new URL(
    `/api/experiment/list?${new URLSearchParams({ hours: String(hours), scope: "all" })}`,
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
    return list.experiments.find(({ id }) => id === experiment)?.sessions ?? null;
  }
}
// A page for an experiment with no sessions in its window draws an empty page quickly, which
// proves nothing: so each window measured needs sessions.
const sessions: { hours: number; sessions: number | null }[] = [];
for (const hours of hoursList) sessions.push({ hours, sessions: await experimentSessions(hours) });
console.log(JSON.stringify({ experiment, sessions }));

const browser = await openBrowser({ chrome: values.chrome, cdpUrl: values.cdp });
console.log(JSON.stringify({ browser: browser.version, kind: browser.kind }));
try {
  await curlControl();
  for (let sample = 0; sample < samples; sample++) {
    for (const size of sizes) {
      await setupControl(browser, size);
      for (const page of pages) {
        for (const hours of hoursList) await measureCell(browser, page, hours, size, { sample });
      }
    }
  }
  if (!values["no-control"]) {
    for (const size of sizes) {
      for (const page of pages) {
        await measureCell(browser, page, hoursList[0] ?? 24, size, { control: "delay" });
        await measureCell(browser, page, hoursList[0] ?? 24, size, { control: "window" });
      }
    }
  }
} finally {
  await browser.stop();
}

// --- The verdict -------------------------------------------------------------------------------

const { status, reasons, summary, verdict } = speedVerdict(results, {
  experiment,
  sessions,
  restart: Boolean(values.restart),
  controls: !values["no-control"],
  matrix: {
    pages,
    hours: hoursList,
    sizes: sizes.map(({ width, height }) => `${width}x${height}`),
    samples,
  },
});
console.log(JSON.stringify({ summary }, timeoutAsText));
if (values.out) {
  await mkdir(values.out, { recursive: true });
  await writeFile(join(values.out, "samples.json"), JSON.stringify(results, timeoutAsText, 1));
  await writeFile(join(values.out, "summary.json"), JSON.stringify(summary, timeoutAsText, 1));
  await writeFile(
    join(values.out, "verdict.json"),
    JSON.stringify({ status, reasons, verdict }, timeoutAsText, 1)
  );
}
console.log(verdict);
process.exit(status === "PASS" ? 0 : 1);
