import { join } from "node:path";
import {
  type Browser,
  type BrowserContext,
  type BrowserContextOptions,
  devices,
  type Page,
  type Request,
  type Response,
} from "@playwright/test";

import { coveredByContract, isJsonMediaType, mediaTypeOf, offContract } from "./contract";
import { FAKE_TOKEN_HEADER } from "./launch";

export type SizeName = "desktop" | "phone";

export interface Size {
  readonly context: BrowserContextOptions;
  readonly label: string;
  readonly name: SizeName;
}

const iphone = devices["iPhone 13"];

export const SIZES: readonly Size[] = [
  {
    context: { viewport: { height: 900, width: 1440 } },
    label: "desktop 1440x900",
    name: "desktop",
  },
  {
    context: { ...iphone },
    label: `phone (iPhone 13, ${iphone.viewport.width}x${iphone.viewport.height})`,
    name: "phone",
  },
];

export interface Target {
  readonly fakeUrl: string;
  readonly pageUrl: string;
  readonly token: string;
}

export interface ShotOptions {
  readonly dark: boolean;
  readonly expects: readonly string[];
  readonly out: string;
  readonly route: string;
  readonly sizes: readonly Size[];
}

export interface Check {
  readonly ok: boolean;
  readonly text: string;
}

export interface SizeShot {
  readonly checks: readonly Check[];
  readonly png: string | undefined;
  readonly settledMs: number | undefined;
  readonly size: Size;
}

export interface Shot {
  readonly report: readonly Check[];
  readonly sizes: readonly SizeShot[];
}

export interface Report {
  readonly checked: number;
  readonly offContract: readonly string[];
  readonly unanswered: readonly string[];
}

export const LIMITS = {
  bodyMs: 2_000,
  expectMs: 1_000,
  navigateMs: 60_000,
  pollMs: 100,
  quietMs: 500,
  reportMs: 5_000,
  settleMs: 30_000,
  stuckMs: 5_000,
};

export const LOADING_TEXTS: readonly string[] = [
  "Connecting to the document…",
  "Live updates are not reaching this page",
  "Reconnecting",
  "Reconnecting…",
];

const UNANSWERED_CODE = "FAKE_UNANSWERED";

function reasonOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function strings(value: unknown): value is readonly string[] {
  return Array.isArray(value) && value.every((item) => typeof item === "string");
}

export async function readReport(target: Target): Promise<Report> {
  const url = `${target.fakeUrl}/__fake/report`;
  let response: globalThis.Response;
  let body: unknown;
  try {
    response = await fetch(url, { signal: AbortSignal.timeout(LIMITS.reportMs) });
    body = await response.json();
  } catch (error) {
    throw new Error(`the fake's report ${url} did not answer: ${reasonOf(error)}`);
  }
  if (response.status !== 200 || response.headers.get(FAKE_TOKEN_HEADER) !== target.token) {
    throw new Error(`${url} is not the report of the fake this bun run ui started`);
  }
  if (body === null || typeof body !== "object") throw new Error(`${url} answered no report`);
  const { checked, offContract: off, unanswered } = body as Record<string, unknown>;
  if (typeof checked !== "number" || !strings(off) || !strings(unanswered)) {
    throw new Error(`${url} answered a report without checked, offContract and unanswered`);
  }
  return { checked, offContract: off, unanswered };
}

function plural(count: number, one: string, many = `${one}s`): string {
  return `${count} ${count === 1 ? one : many}`;
}

function listed(items: readonly string[]): string {
  return items.join("; ");
}

export function reportChecks(before: Report, after: Report): readonly Check[] {
  if (
    after.checked < before.checked ||
    after.unanswered.length < before.unanswered.length ||
    after.offContract.length < before.offContract.length
  ) {
    return [
      {
        ok: false,
        text: "the fake restarted during this run (an edit to a scenario or an endpoint restarts it), so its report does not cover this run; run again",
      },
    ];
  }
  const checked = after.checked - before.checked;
  const unanswered = after.unanswered.slice(before.unanswered.length);
  const off = after.offContract.slice(before.offContract.length);
  return [
    checked > 0
      ? { ok: true, text: `the fake checked ${plural(checked, "answer")} against the API contract` }
      : {
          ok: false,
          text: "the fake checked no answer against the API contract during this run, so nothing was checked",
        },
    unanswered.length === 0
      ? { ok: true, text: "the fake reported no request it could not answer" }
      : { ok: false, text: `the fake could not answer ${listed(unanswered)}` },
    off.length === 0
      ? { ok: true, text: "the fake reported no answer off the API contract" }
      : { ok: false, text: `the fake answered off the API contract: ${listed(off)}` },
  ];
}

export function loadingScreens(texts: readonly string[]): string[] {
  const found = new Set<string>();
  const shown = (element: Element) =>
    element.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
  for (const element of document.querySelectorAll('[aria-busy="true"]')) {
    if (element.querySelector(".animate-pulse") === null || !shown(element)) continue;
    const label = element.getAttribute("aria-label");
    found.add(label === null ? "a loading placeholder" : `a loading placeholder ("${label}")`);
  }
  for (const element of document.querySelectorAll("[data-view-loading]")) {
    if (!shown(element)) continue;
    found.add(
      `"${element.textContent?.trim() || element.getAttribute("aria-label") || "loading"}"`
    );
  }
  if (document.body === null) return ["a page with no body yet"];
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const text = node.textContent?.trim() ?? "";
    if (!(/^Loading\b.*…$/u.test(text) || texts.includes(text))) continue;
    if (node.parentElement !== null && shown(node.parentElement)) found.add(`"${text}"`);
  }
  return [...found];
}

interface Socket {
  closed: boolean;
  error: string | undefined;
  status: number | undefined;
}

export interface Answer {
  readonly body: Buffer | undefined;
  readonly contentType: string | undefined;
  readonly method: string;
  readonly name: string;
  readonly path: string;
  readonly status: number;
}

interface Watch {
  readonly answers: Promise<Answer>[];
  readonly open: Set<Request>;
  lastActivity: number;
  left: string | undefined;
  readonly sockets: Map<string, Socket>;
}

async function readAnswer(response: Response): Promise<Answer> {
  const url = new URL(response.url());
  const method = response.request().method();
  const body = await Promise.race([
    response.body(),
    Bun.sleep(LIMITS.bodyMs).then(() => undefined),
  ]).catch(() => undefined);
  return {
    body,
    contentType: response.headers()["content-type"],
    method,
    name: `${method} ${url.pathname}${url.search}`,
    path: url.pathname,
    status: response.status(),
  };
}

async function watch(page: Page, origin: string): Promise<Watch> {
  const state: Watch = {
    answers: [],
    lastActivity: performance.now(),
    left: undefined,
    open: new Set(),
    sockets: new Map(),
  };
  const host = new URL(origin).host;
  page.on("request", (request) => {
    state.open.add(request);
    state.lastActivity = performance.now();
  });
  const ended = (request: Request) => {
    state.open.delete(request);
    state.lastActivity = performance.now();
  };
  page.on("requestfinished", ended);
  page.on("requestfailed", ended);
  page.on("framenavigated", (frame) => {
    if (frame !== page.mainFrame() || frame.url() === "about:blank") return;
    if (new URL(frame.url()).origin !== origin) state.left ??= frame.url();
  });
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (url.origin === origin && url.pathname.startsWith("/api/")) {
      state.answers.push(readAnswer(response));
    }
  });
  const cdp = await page.context().newCDPSession(page);
  cdp.on("Network.webSocketCreated", ({ requestId, url }) => {
    const socket = new URL(url);
    if (socket.host === host && socket.pathname === "/ws/live") {
      state.sockets.set(requestId, { closed: false, error: undefined, status: undefined });
    }
  });
  cdp.on("Network.webSocketHandshakeResponseReceived", ({ requestId, response }) => {
    const socket = state.sockets.get(requestId);
    if (socket !== undefined) socket.status = response.status;
  });
  cdp.on("Network.webSocketFrameError", ({ requestId, errorMessage }) => {
    const socket = state.sockets.get(requestId);
    if (socket !== undefined) socket.error ??= errorMessage;
  });
  cdp.on("Network.webSocketClosed", ({ requestId }) => {
    const socket = state.sockets.get(requestId);
    if (socket !== undefined) socket.closed = true;
  });
  await cdp.send("Network.enable");
  return state;
}

function socketState(sockets: ReadonlyMap<string, Socket>): { open: boolean; failure?: string } {
  const all = [...sockets.values()];
  const refused = all.find(
    (socket) =>
      (socket.status !== undefined && socket.status !== 101) ||
      (socket.status === undefined && (socket.closed || socket.error !== undefined))
  );
  if (refused !== undefined) {
    const why = refused.error ?? (refused.status === undefined ? "" : `answer ${refused.status}`);
    return {
      failure: `the live socket /ws/live did not open${why === "" ? "" : ` (${why})`}`,
      open: false,
    };
  }
  if (all.some((socket) => socket.status === 101 && socket.closed)) {
    return { failure: "the live socket /ws/live opened and then closed", open: false };
  }
  return { open: all.some((socket) => socket.status === 101) };
}

function seconds(ms: number): string {
  return `${(ms / 1000).toFixed(1)} s`;
}

interface Settled {
  readonly check: Check | undefined;
  readonly settledMs: number | undefined;
}

async function settle(page: Page, state: Watch, started: number): Promise<Settled> {
  const deadline = performance.now() + LIMITS.settleMs;
  for (;;) {
    if (state.left !== undefined) return { check: undefined, settledMs: undefined };
    const loading = await page
      .evaluate(loadingScreens, LOADING_TEXTS)
      .catch((error: unknown) => [`a page that could not be read (${reasonOf(error)})`]);
    const socket = socketState(state.sockets);
    if (socket.failure !== undefined) return { check: undefined, settledMs: undefined };
    const now = performance.now();
    const idle = state.open.size === 0 ? now - state.lastActivity : 0;
    if (loading.length === 0 && socket.open && idle >= LIMITS.quietMs) {
      const settledMs = now - started;
      return {
        check: { ok: true, text: `no loading or reconnecting screen after ${seconds(settledMs)}` },
        settledMs,
      };
    }
    const over = now >= deadline;
    if (idle >= LIMITS.stuckMs || over) {
      const waiting = [...state.open].map((request) => request.url()).slice(0, 5);
      const open =
        state.open.size === 0
          ? ""
          : `, with ${plural(state.open.size, "request")} still open: ${waiting.join(", ")}`;
      const text =
        loading.length > 0
          ? `still shows ${loading.join(", ")} ${over ? `${seconds(LIMITS.settleMs)} after it loaded${open}` : `${seconds(idle)} after the page's last request`}`
          : state.open.size > 0
            ? `did not go quiet ${seconds(LIMITS.settleMs)} after it loaded${open}`
            : undefined;
      return {
        check:
          text === undefined
            ? { ok: true, text: "no loading or reconnecting screen" }
            : { ok: false, text },
        settledMs: undefined,
      };
    }
    await Bun.sleep(LIMITS.pollMs);
  }
}

function fakeRefusal(answer: Answer): string | undefined {
  if (answer.status !== 501 || answer.body === undefined) return undefined;
  try {
    const body: unknown = JSON.parse(answer.body.toString("utf8"));
    if (body === null || typeof body !== "object") return undefined;
    const { code, error } = body as Record<string, unknown>;
    if (code !== UNANSWERED_CODE) return undefined;
    return typeof error === "string" ? error : answer.name;
  } catch {
    return undefined;
  }
}

function readBody(answer: Answer): unknown {
  if (answer.body === undefined || answer.body.length === 0) return undefined;
  const text = answer.body.toString("utf8");
  if (!isJsonMediaType(mediaTypeOf(answer.contentType ?? "application/json"))) return text;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

export function answerChecks(answers: readonly Answer[], known: Report): readonly Check[] {
  const unanswered = [...new Set(answers.map(fakeRefusal).filter((name) => name !== undefined))];
  const repeated = new Set<string>();
  for (const answer of answers) {
    if (!coveredByContract(answer.path) || fakeRefusal(answer) !== undefined) continue;
    const where = `${answer.method.toUpperCase()} ${answer.path} ${answer.status}:`;
    if (!known.offContract.some((entry) => entry.startsWith(where))) continue;
    const off = offContract(
      answer.method,
      answer.path,
      answer.status,
      readBody(answer),
      answer.contentType
    );
    if (off !== undefined) repeated.add(off);
  }
  const checks: Check[] = [
    unanswered.length === 0
      ? {
          ok: true,
          text:
            answers.length === 0
              ? "the page sent no API request"
              : `the fake answered the page's ${plural(answers.length, "API request")}`,
        }
      : { ok: false, text: `the fake could not answer ${listed(unanswered)}` },
  ];
  if (repeated.size > 0) {
    checks.push({
      ok: false,
      text: `answered off the API contract again: ${listed([...repeated])}`,
    });
  }
  return checks;
}

async function expectChecks(
  page: Page,
  expects: readonly string[],
  grace: boolean
): Promise<Check[]> {
  return await Promise.all(
    expects.map(async (text) => {
      const found = page.getByText(text).filter({ visible: true }).first();
      const shown = grace
        ? await found
            .waitFor({ state: "visible", timeout: LIMITS.expectMs })
            .then(() => true)
            .catch(() => false)
        : await found
            .count()
            .then((count) => count > 0)
            .catch(() => false);
      return shown
        ? { ok: true, text: `shows "${text}"` }
        : { ok: false, text: `does not show "${text}"` };
    })
  );
}

export function pngName(route: string, size: SizeName, dark: boolean): string {
  const slug =
    route
      .replace(/[^A-Za-z0-9]+/gu, "-")
      .replace(/^-+|-+$/gu, "")
      .slice(0, 60) || "root";
  return `${slug}-${size}${dark ? "-dark" : ""}.png`;
}

export interface Pages {
  close(page: Page): Promise<void>;
  open(size: Size, dark: boolean, origin: string): Promise<Page>;
}

function contextOptions(size: Size, dark: boolean): BrowserContextOptions {
  return { ...size.context, colorScheme: dark ? "dark" : "light" };
}

export function freshPages(browser: Browser): Pages {
  return {
    async close(page) {
      await page
        .context()
        .close()
        .catch(() => undefined);
    },
    async open(size, dark) {
      const context = await browser.newContext(contextOptions(size, dark));
      return await context.newPage();
    },
  };
}

export function warmPages(browser: Browser): Pages {
  const held = new Map<string, BrowserContext>();
  return {
    async close(page) {
      await page.close().catch(() => undefined);
    },
    async open(size, dark, origin) {
      const key = `${size.name} ${dark}`;
      let context = held.get(key);
      if (context === undefined) {
        context = await browser.newContext(contextOptions(size, dark));
        held.set(key, context);
      }
      await Promise.all(context.pages().map((page) => page.close()));
      await context.clearCookies();
      await context.clearPermissions();
      const page = await context.newPage();
      const cdp = await context.newCDPSession(page);
      await cdp.send("Storage.clearDataForOrigin", { origin, storageTypes: "all" });
      await cdp.detach();
      return page;
    },
  };
}

async function shootSize(
  pages: Pages,
  target: Target,
  options: ShotOptions,
  size: Size,
  known: Report
): Promise<SizeShot> {
  const origin = new URL(target.pageUrl).origin;
  const page = await pages.open(size, options.dark, origin);
  try {
    const state = await watch(page, origin);
    const started = performance.now();
    const loaded = await page
      .goto(`${origin}${options.route}`, { timeout: LIMITS.navigateMs, waitUntil: "load" })
      .then(() => undefined)
      .catch((error: unknown) => reasonOf(error));
    const settled: Settled =
      loaded === undefined
        ? await settle(page, state, started)
        : { check: { ok: false, text: `the page did not load: ${loaded}` }, settledMs: undefined };
    const expects = await expectChecks(page, options.expects, settled.settledMs !== undefined);
    const png = join(options.out, pngName(options.route, size.name, options.dark));
    const shot = await page
      .screenshot({ path: png })
      .then(() => png)
      .catch(() => undefined);
    const socket = socketState(state.sockets);
    const at = page.url();
    const left = state.left ?? (new URL(at).origin === origin ? undefined : at);
    const answers = await Promise.all(state.answers);
    const socketCheck: Check =
      socket.failure !== undefined
        ? { ok: false, text: socket.failure }
        : socket.open
          ? { ok: true, text: "the live socket /ws/live opened and stayed open" }
          : { ok: false, text: "the live socket /ws/live did not open" };
    const checks: Check[] = [
      ...(settled.check === undefined ? [] : [settled.check]),
      ...(left === undefined
        ? [socketCheck, { ok: true, text: `the page stayed on ${origin}` }]
        : [{ ok: false, text: `the page left ${origin} for ${left}` }]),
      ...expects,
      ...answerChecks(answers, known),
    ];
    if (shot === undefined)
      checks.push({ ok: false, text: `no screenshot could be saved to ${png}` });
    return { checks, png: shot, settledMs: settled.settledMs, size };
  } finally {
    await pages.close(page);
  }
}

export async function shoot(pages: Pages, target: Target, options: ShotOptions): Promise<Shot> {
  const before = await readReport(target);
  const sizes = await Promise.all(
    options.sizes.map((size) => shootSize(pages, target, options, size, before))
  );
  const after = await readReport(target);
  return { report: reportChecks(before, after), sizes };
}
