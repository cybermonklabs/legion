/** @stack real the time until a decision's card is on the screen, from the real server */
import { execFileSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, statSync } from "node:fs";
import { Agent, request as httpRequest } from "node:http";
import { createSecureServer } from "node:http2";
import { connect } from "node:net";
import { tmpdir } from "node:os";
import { extname, join, sep } from "node:path";

import type { Page } from "@playwright/test";

import { baseUrl, createComment, createIssue, createProject, editArtifact } from "./api";
import { explainGap, type GapEvent } from "./card-gap";
import { processPinCookie } from "./harness-processes";
import { indexedBlockAsk } from "./editor";
import { inboxAt } from "./inbox-pane-scroll";
import { seedInbox } from "./inbox-reading-pane";
import { test } from "./test";
import { asUser } from "./users";

const HOP = new Set([
  "connection",
  "content-security-policy",
  "content-security-policy-report-only",
  "keep-alive",
  "proxy-connection",
  "transfer-encoding",
  "upgrade",
  "host",
]);

const DISTS: Record<string, string> = Object.fromEntries(
  (process.env.CARD_TIME_DISTS ?? "")
    .split(",")
    .filter((pair) => pair !== "")
    .map((pair) => pair.split("=") as [string, string])
);
const DIST_COOKIE = "card-time-dist";
const TYPES: Record<string, string> = {
  ".css": "text/css",
  ".html": "text/html",
  ".js": "text/javascript",
  ".json": "application/json",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".webmanifest": "application/manifest+json",
  ".woff2": "font/woff2",
};

function distOf(cookie: string | undefined): string | undefined {
  const label = (cookie ?? "")
    .split(";")
    .map((part) => part.trim().split("="))
    .find(([name]) => name === DIST_COOKIE)?.[1];
  return label === undefined ? undefined : DISTS[label];
}

function cacheOf(path: string): Record<string, string> {
  return path.startsWith("/assets/")
    ? { "cache-control": "public, max-age=31536000, immutable", vary: "Accept-Encoding" }
    : { "cache-control": "no-cache" };
}

function upstreamPath(path: string): boolean {
  return ["/api/", "/auth/", "/ws/", "/metrics", "/oauth", "/login", "/logout"].some((prefix) =>
    path.startsWith(prefix)
  );
}

async function h2Front(): Promise<{ origin: string; close: () => void }> {
  const dir = mkdtempSync(join(tmpdir(), "card-time-"));
  execFileSync("openssl", [
    "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=127.0.0.1",
    "-keyout", join(dir, "key.pem"), "-out", join(dir, "cert.pem"),
  ], { stdio: "ignore" });
  const target = new URL(baseUrl);
  const agent = new Agent({ keepAlive: true, maxSockets: 64 });
  const server = createSecureServer(
    { allowHTTP1: true, cert: readFileSync(join(dir, "cert.pem")), key: readFileSync(join(dir, "key.pem")) },
    (req, res) => {
      const path = new URL(req.url, "https://front").pathname;
      const dist = distOf(req.headers.cookie);
      if (dist !== undefined && !upstreamPath(path)) {
        let file = join(dist, decodeURIComponent(path));
        if (extname(path) === "" || !file.startsWith(dist + sep) || !existsSync(file) || !statSync(file).isFile()) {
          if (extname(path) !== "" && path !== "/") {
            res.writeHead(404);
            res.end();
            return;
          }
          file = join(dist, "index.html");
        }
        const type = TYPES[extname(file)] ?? "application/octet-stream";
        const accepts = String(req.headers["accept-encoding"] ?? "");
        for (const [encoding, suffix] of [["br", ".br"], ["gzip", ".gz"]] as const) {
          if (accepts.includes(encoding) && existsSync(file + suffix)) {
            res.writeHead(200, { "content-encoding": encoding, "content-type": type, ...cacheOf(path) });
            res.end(readFileSync(file + suffix));
            return;
          }
        }
        res.writeHead(200, { "content-type": type, ...cacheOf(path) });
        res.end(readFileSync(file));
        return;
      }
      const headers: Record<string, string | string[]> = {};
      for (const [name, value] of Object.entries(req.headers)) {
        if (name.startsWith(":") || HOP.has(name) || value === undefined) continue;
        headers[name] = value;
      }
      headers.host = target.host;
      if (typeof headers.origin === "string") headers.origin = target.origin;
      const upstream = httpRequest(
        { agent, headers, host: target.hostname, method: req.method, path: req.url, port: target.port },
        (answer) => {
          const out: Record<string, string | string[]> = {};
          for (const [name, value] of Object.entries(answer.headers)) {
            if (HOP.has(name) || value === undefined) continue;
            out[name] = value;
          }
          res.writeHead(answer.statusCode ?? 502, out);
          answer.pipe(res);
        }
      );
      upstream.on("error", () => {
        if (!res.headersSent) res.writeHead(502);
        res.end();
      });
      req.pipe(upstream);
    }
  );
  server.on("upgrade", (req, socket, head) => {
    const lines = [`${req.method} ${req.url} HTTP/1.1`];
    for (let index = 0; index < req.rawHeaders.length; index += 2) {
      const name = req.rawHeaders[index];
      const lower = name.toLowerCase();
      if (lower === "host") lines.push(`Host: ${target.host}`);
      else if (lower === "origin") lines.push(`Origin: ${target.origin}`);
      else lines.push(`${name}: ${req.rawHeaders[index + 1]}`);
    }
    const up = connect(Number(target.port), target.hostname, () => {
      up.write(`${lines.join("\r\n")}\r\n\r\n`);
      if (head.length > 0) up.write(head);
      up.pipe(socket);
      socket.pipe(up);
    });
    up.on("error", () => socket.destroy());
    socket.on("error", () => up.destroy());
  });
  const { promise, resolve } = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", () => resolve());
  await promise;
  const address = server.address();
  const port = typeof address === "object" && address !== null ? address.port : 0;
  return { close: () => server.close(), origin: `https://127.0.0.1:${port}` };
}

let FRONT: { origin: string; close: () => void } | undefined;
let missed = 0;
const worded = new Set<string>();
const PROTOCOL = process.env.CARD_TIME_H2 === "1" ? "h2" : "h1";

interface Profile {
  readonly cpu: number;
  readonly down: number;
  readonly latency: number;
  readonly name: string;
  readonly up: number;
}

const PROFILES: readonly Profile[] = [
  { cpu: 1, down: -1, latency: 0, name: "normal", up: -1 },
  { cpu: 4, down: (1.6 * 1024 * 1024) / 8, latency: 150, name: "slow", up: (750 * 1024) / 8 },
];

const PAIRED = process.env.DISPATCH_E2E_PROCESSES === "2";
const LABELS: Record<"a" | "b", string> = {
  a: process.env.CARD_TIME_LABEL_A ?? "a",
  b: process.env.CARD_TIME_LABEL_B ?? "b",
};
let LABEL = process.env.CARD_TIME_LABEL ?? "unlabelled";
const SAMPLES = Number(process.env.CARD_TIME_N ?? "5");

function optionOf(askId: string, inPane: boolean): string {
  return `${inPane ? '[data-testid="inbox-pane"] ' : ""}[data-ask-card="${askId}"] [data-ask-option]`;
}

function blockOf(card: string): string {
  const option = card.lastIndexOf(" [data-ask-option]");
  return option === -1 ? card : card.slice(0, option);
}

async function watch(page: Page, card: string, title: string | undefined): Promise<void> {
  await page.addInitScript(
    ({ block, heading, selector }: { block: string; heading: string | null; selector: string }) => {
      const shown = (element: Element) => {
        const box = element.getBoundingClientRect();
        return (
          box.height > 0 &&
          box.width > 0 &&
          box.top < window.innerHeight &&
          element.checkVisibility({ opacityProperty: true, visibilityProperty: true })
        );
      };
      const page = () => {
        const marks = document.documentElement.dataset;
        if (heading !== null && marks.titleTime === undefined) {
          for (const element of document.querySelectorAll("#main-content h1")) {
            if (element.textContent?.trim() === heading && shown(element)) {
              marks.titleTime = String(performance.now());
              break;
            }
          }
        }
        if (heading !== null && marks.textTime === undefined) {
          for (const element of document.querySelectorAll("#main-content p")) {
            if (element.textContent?.trim() === "Context" && shown(element)) {
              marks.textTime = String(performance.now());
              break;
            }
          }
        }
        if (performance.now() < 30_000 && (marks.titleTime === undefined || marks.textTime === undefined)) {
          requestAnimationFrame(page);
        }
      };
      requestAnimationFrame(page);
      const tick = () => {
        const marks = document.documentElement.dataset;
        const wrapper = document.querySelector(block);
        if (marks.blockTime === undefined && wrapper !== null && wrapper.getBoundingClientRect().height > 0) {
          marks.blockTime = String(performance.now());
        }
        for (const element of document.querySelectorAll(selector)) {
          const box = element.getBoundingClientRect();
          const inWindow =
            box.height > 0 &&
            box.width > 0 &&
            box.bottom > 0 &&
            box.right > 0 &&
            box.top < window.innerHeight &&
            box.left < window.innerWidth;
          if (inWindow && element.checkVisibility({ opacityProperty: true, visibilityProperty: true })) {
            marks.cardTime = String(performance.now());
            const started = performance.now();
            const focusable = element.closest("[data-ask-card]")?.querySelector<HTMLElement>(
              "input, button, textarea, [tabindex]"
            );
            focusable?.focus({ preventScroll: true });
            const focused = document.activeElement === focusable && focusable !== null;
            let moved = 0;
            let replaced = false;
            const follow = () => {
              if (!element.isConnected) replaced = true;
              else {
                const now = element.getBoundingClientRect();
                moved = Math.max(moved, Math.abs(now.top - box.top), Math.abs(now.left - box.left));
              }
              if (performance.now() - started < 2500) {
                requestAnimationFrame(follow);
                return;
              }
              marks.cardMoved = String(Math.round(moved));
              marks.cardReplaced = String(replaced);
              marks.cardFocusKept = String(focused ? document.activeElement === focusable : "none");
            };
            requestAnimationFrame(follow);
            return;
          }
        }
        requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
    },
    { block: blockOf(card), heading: title ?? null, selector: card }
  );
}

const PAGE_TITLES: Record<string, string> = { comment: "A comment", conversation: "A comment", issue: "Ask block" };

async function sample(
  browser: Parameters<typeof asUser>[0],
  page: string,
  path: string,
  card: string,
  profile: Profile,
  run: number,
  pin: "a" | "b" | undefined,
  dist?: string
): Promise<void> {
  const context = await asUser(browser, "alice", {
    ignoreHTTPSErrors: true,
    viewport: { height: 900, width: 1440 },
  });
  if (pin !== undefined) {
    LABEL = LABELS[pin];
    await context.addCookies([{ name: processPinCookie, url: baseUrl, value: pin }]);
  }
  if (dist !== undefined) {
    LABEL = dist;
    await context.addCookies([{ name: DIST_COOKIE, url: baseUrl, value: dist }]);
  }
  if (process.env.CARD_TIME_SIGNED_IN !== "0") {
    await context.addInitScript(() => window.localStorage.setItem("dispatch.signed-in", "1"));
  }
  try {
    const tab = await context.newPage();
    const cdp = await context.newCDPSession(tab);
    await cdp.send("Network.enable");
    if (profile.latency > 0) {
      await cdp.send("Network.emulateNetworkConditions", {
        downloadThroughput: profile.down,
        latency: profile.latency,
        offline: false,
        uploadThroughput: profile.up,
      });
    }
    if (profile.cpu > 1) await cdp.send("Emulation.setCPUThrottlingRate", { rate: profile.cpu });
    const cpuEvents: TraceEvent[] = [];
    const tracingCpu = CPU_TRACE && run < CPU_RUNS;
    if (tracingCpu) {
      cdp.on("Tracing.dataCollected", (event) => cpuEvents.push(...(event.value as unknown as TraceEvent[])));
      await cdp.send("Tracing.start", {
        categories:
          "devtools.timeline,v8.execute,disabled-by-default-devtools.timeline,disabled-by-default-v8.compile,disabled-by-default-v8.cpu_profiler",
        transferMode: "ReportEvents",
      });
    }
    const trace = new Map<string, { end?: number; bytes?: number; priority: string; start: number; type: string; url: string }>();
    let origin: number | undefined;
    if (run < 2 || tracingCpu) {
      cdp.on("Network.requestWillBeSent", (event) => {
        origin ??= event.timestamp;
        trace.set(event.requestId, {
          priority: event.request.initialPriority,
          start: event.timestamp,
          type: event.type ?? "",
          url: event.request.url,
        });
      });
      cdp.on("Network.loadingFinished", (event) => {
        const row = trace.get(event.requestId);
        if (row !== undefined) {
          row.end = event.timestamp;
          row.bytes = event.encodedDataLength;
        }
      });
    }
    const failures: string[] = [];
    cdp.on("Network.responseReceived", (event) => {
      if (event.response.status >= 400) failures.push(`${event.response.status} ${new URL(event.response.url).pathname}`);
    });
    cdp.on("Network.loadingFailed", (event) => {
      failures.push(`failed ${event.errorText} ${event.type ?? ""} ${event.requestId}`);
    });
    tab.on("pageerror", (error) => failures.push(`pageerror ${String(error).slice(0, 200)}`));
    await watch(tab, card, PAGE_TITLES[page]);
    await tab.goto(FRONT === undefined ? path : `${FRONT.origin}${path}`, { timeout: 120_000 });
    try {
      await tab.waitForFunction(() => document.documentElement.dataset.cardTime !== undefined, undefined, {
        polling: 100,
        timeout: 60_000,
      });
    } catch {
      const shown = await tab.evaluate(() => ({
        blocks: [...document.querySelectorAll("[data-dispatch-ask-block]")].map((block) =>
          block.outerHTML.slice(0, 400)
        ),
        protocol: performance.getEntriesByType("navigation")[0]?.toJSON().nextHopProtocol,
        text: document.body.innerText.slice(0, 600),
      }));
      missed += 1;
      console.log(`CARDMISS ${JSON.stringify({ dist: LABEL, failures: failures.slice(0, 30), page, profile: profile.name, protocol: PROTOCOL, ...shown })}`);
      return;
    }
    await tab
      .waitForFunction(() => document.documentElement.dataset.cardFocusKept !== undefined, undefined, {
        polling: 100,
        timeout: 15_000,
      })
      .catch(() => undefined);
    const settle = await tab.evaluate(() => ({
      focusKept: document.documentElement.dataset.cardFocusKept ?? "unknown",
      moved: Number(document.documentElement.dataset.cardMoved ?? "-1"),
      questionReads: performance
        .getEntriesByType("resource")
        .filter((entry) => /^\/api\/v1\/issues\/[^/]+\/asks$/u.test(new URL(entry.name).pathname)).length,
      replaced: document.documentElement.dataset.cardReplaced ?? "unknown",
    }));
    const read = await tab.evaluate(() => {
      const paint = performance.getEntriesByName("first-contentful-paint")[0];
      const card = Number(document.documentElement.dataset.cardTime ?? "-1");
      const before = performance
        .getEntriesByType("resource")
        .filter((entry): entry is PerformanceResourceTiming => entry instanceof PerformanceResourceTiming)
        .filter((entry) => entry.responseEnd <= card);
      const last = (pick: (name: string) => boolean) =>
        Math.max(-1, ...before.filter((entry) => pick(new URL(entry.name).pathname)).map((entry) => entry.responseEnd));
      const scripts = before.filter((entry) => new URL(entry.name).pathname.endsWith(".js"));
      return {
        block: Number(document.documentElement.dataset.blockTime ?? "-1"),
        card,
        code: last((path) => path.endsWith(".js")),
        data: last((path) => path.startsWith("/api/")),
        fcp: paint?.startTime ?? -1,
        text: Number(document.documentElement.dataset.textTime ?? "-1"),
        title: Number(document.documentElement.dataset.titleTime ?? "-1"),
        scriptBytes: scripts.reduce((sum, entry) => sum + entry.encodedBodySize, 0),
        scripts: scripts.length,
      };
    });
    const errors = await tab.getByText("Could not load your inbox.").count();
    const wordsKey = `${LABEL}/${page}`;
    if (!worded.has(wordsKey)) {
      worded.add(wordsKey);
      const words = await tab.evaluate(
        (block) => (document.querySelector(block) as HTMLElement | null)?.innerText.replace(/\s+/g, " ").slice(0, 160) ?? "",
        blockOf(card)
      );
      console.log(`CARDWORDS ${JSON.stringify({ dist: LABEL, page, words })}`);
    }
    console.log(
      `CARDTIME ${JSON.stringify({ dist: LABEL, errors, page, profile: profile.name, protocol: PROTOCOL, run, ...read, ...settle })}`
    );
    if (tracingCpu && origin !== undefined) {
      const complete = new Promise<void>((resolve) => cdp.on("Tracing.tracingComplete", () => resolve()));
      await cdp.send("Tracing.end");
      await complete;
      console.log(
        `CARDCPU ${JSON.stringify({ dist: LABEL, page, profile: profile.name, run, ...summarizeCpu(cpuEvents, origin) })}`
      );
      const zero = origin;
      const gapRows = [...trace.values()].map((row) => ({
        end: row.end === undefined ? -1 : (row.end - zero) * 1000,
        path: new URL(row.url).pathname + new URL(row.url).search,
        start: (row.start - zero) * 1000,
      }));
      try {
        console.log(
          `CARDGAP ${JSON.stringify({ dist: LABEL, page, profile: profile.name, run, ...explainGap(cpuEvents as unknown as GapEvent[], origin, gapRows, read.card, dist === undefined ? undefined : DISTS[dist]) })}`
        );
      } catch (error) {
        console.log(`CARDGAPERROR ${JSON.stringify({ dist: LABEL, error: String((error as Error).stack ?? error).slice(0, 600), page, run })}`);
      }
    }
    if (origin !== undefined) {
      const zero = origin;
      const rows = [...trace.values()].map((row) => {
        const url = new URL(row.url);
        return {
          bytes: row.bytes ?? -1,
          end: row.end === undefined ? -1 : Math.round((row.end - zero) * 1000),
          path: (url.pathname + url.search).slice(0, 90),
          priority: row.priority,
          start: Math.round((row.start - zero) * 1000),
          type: row.type,
        };
      });
      console.log(
        `CARDTRACE ${JSON.stringify({ card: read.card, dist: LABEL, fcp: read.fcp, page, profile: profile.name, protocol: PROTOCOL, rows, run })}`
      );
    }
  } finally {
    await context.close();
  }
}

interface TraceEvent {
  readonly args?: { readonly data?: Record<string, unknown>; readonly name?: string; readonly fileName?: string };
  readonly dur?: number;
  readonly name: string;
  readonly ph: string;
  readonly pid: number;
  readonly tid: number;
  readonly ts: number;
}

const CPU_TRACE = process.env.CARD_TIME_CPU === "1";
const CPU_RUNS = Number(process.env.CARD_TIME_CPU_RUNS ?? "2");
const ONLY_PAGES = (process.env.CARD_TIME_PAGES ?? "").split(",").filter((name) => name !== "");
const ONLY_PROFILES = (process.env.CARD_TIME_PROFILES ?? "").split(",").filter((name) => name !== "");

function summarizeCpu(events: readonly TraceEvent[], origin: number) {
  const mains = events.filter(
    (event) => event.ph === "M" && event.name === "thread_name" && event.args?.name === "CrRendererMain"
  );
  const counts = new Map<string, number>();
  for (const event of events) {
    if (event.name === "v8.evaluateModule" || event.name === "EvaluateScript") {
      const key = `${event.pid}:${event.tid}`;
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  const main = mains
    .map((event) => `${event.pid}:${event.tid}`)
    .sort((a, b) => (counts.get(b) ?? 0) - (counts.get(a) ?? 0))[0];
  const at = (ts: number) => Math.round(ts / 1000 - origin * 1000);
  const onMain = events.filter((event) => `${event.pid}:${event.tid}` === main && event.ph === "X");
  const tasks = onMain
    .filter((event) => event.name === "RunTask" && (event.dur ?? 0) >= 8_000)
    .map((event) => [at(event.ts), Math.round((event.dur ?? 0) / 1000)]);
  const pieces = onMain
    .filter(
      (event) =>
        (event.dur ?? 0) >= 3_000 &&
        /evaluateModule|EvaluateScript|v8\.compile|FunctionCall|ParseHTML|Layout|UpdateLayoutTree|Paint|v8\.run|TimerFire|FireAnimationFrame|EventDispatch|RunMicrotasks/.test(
          event.name
        )
    )
    .map((event) => {
      const data = event.args?.data ?? {};
      const url = String(data.url ?? data.fileName ?? event.args?.fileName ?? "");
      return [
        event.name,
        at(event.ts),
        Math.round((event.dur ?? 0) / 1000),
        url.replace(/^.*\/assets\//, "").replace(/-[\w-]{8}\.js$/, ""),
        String(data.functionName ?? ""),
      ];
    });
  return { main, pieces, tasks };
}

test("time until the decision's card is on the screen", async ({ browser }) => {
  test.setTimeout(Number(process.env.CARD_TIME_TIMEOUT_MS ?? "3600000"));
  FRONT = PROTOCOL === "h2" ? await h2Front() : undefined;
  await seedInbox();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nContext\n",
    title: "Ask block",
  });
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown:
            ':::ask{#ship-decision urgency="high" multiple="false" state="open"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n',
          op: "insert",
        },
      ],
    },
    { as: "agent" }
  );
  const asked = await indexedBlockAsk(issue.key, "ship-decision");
  const talk = await createIssue({ project: "CORE", spec: "## Specification\n\nContext\n", title: "A comment" });
  const comment = await createComment(
    talk.key,
    { body: "No quote, just a note on the plan." },
    { actor: { id: "card-time-agent", kind: "session" as const }, as: "agent" as const }
  );
  const turn = `li[data-turn="comment:${comment.id}"]`;
  const pages = [
    { card: optionOf(asked.id, true), page: "inbox", path: inboxAt(asked.id) },
    { card: optionOf(asked.id, false), page: "issue", path: `/issues/${issue.key}` },
    { card: 'section[aria-label="Agents"] h1', page: "agents", path: "/agents" },
    { card: turn, page: "conversation", path: `/issues/${talk.key}/conversation` },
    { card: `${turn}[aria-current="true"]`, page: "comment", path: `/issues/${talk.key}/comments/${comment.id}` },
  ];
  for (let run = 0; run < SAMPLES; run++) {
    for (const profile of PROFILES) {
      if (ONLY_PROFILES.length > 0 && !ONLY_PROFILES.includes(profile.name)) continue;
      for (const target of pages) {
        if (ONLY_PAGES.length > 0 && !ONLY_PAGES.includes(target.page)) continue;
        if (missed >= 2) return;
        const labels = Object.keys(DISTS);
        if (labels.length > 0) {
          const shift = run % labels.length;
          for (const dist of [...labels.slice(shift), ...labels.slice(0, shift)]) {
            await sample(browser, target.page, target.path, target.card, profile, run, undefined, dist);
          }
          continue;
        }
        if (!PAIRED) {
          await sample(browser, target.page, target.path, target.card, profile, run, undefined);
          continue;
        }
        const order: ("a" | "b")[] = run % 2 === 0 ? ["a", "b"] : ["b", "a"];
        for (const pin of order) {
          await sample(browser, target.page, target.path, target.card, profile, run, pin);
        }
      }
    }
  }
  FRONT?.close();
});
