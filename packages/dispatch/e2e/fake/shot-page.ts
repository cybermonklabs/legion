import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  type Browser,
  type BrowserContext,
  type BrowserContextOptions,
  devices,
  type Page,
  type Request,
  type Response,
} from "@playwright/test";

import { dispatchProxy } from "../../web/dev-proxy";
import { coveredByContract, isJsonMediaType, mediaTypeOf, offContract } from "./contract";
import { FAKE_TOKEN_HEADER } from "./launch";
import { oneColour } from "./png";
import { missingHeader } from "./required-headers";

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
  readonly listener?: string;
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

export const LOADING_LINE = /^Loading\b.*…$/u;

export const LOADING_TEXTS: readonly string[] = [
  "Connecting to the document…",
  "Live updates are not reaching this page",
  "Reconnecting",
  "Reconnecting…",
];

const UNANSWERED_CODE = "FAKE_UNANSWERED";

const FORWARDED = Object.entries(dispatchProxy("http://127.0.0.1"))
  .filter(([, options]) => options.ws !== true)
  .map(([prefix]) => prefix);

function reasonOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export function listenerOf(
  port: number,
  tables: readonly string[] = ["/proc/net/tcp", "/proc/net/tcp6"]
): string | undefined {
  const local = `:${port.toString(16).toUpperCase().padStart(4, "0")}`;
  for (const table of tables) {
    let rows: string[];
    try {
      rows = readFileSync(table, "utf8").split("\n").slice(1);
    } catch {
      continue;
    }
    for (const row of rows) {
      const fields = row.trim().split(/\s+/u);
      if (fields[3] === "0A" && fields[1]?.endsWith(local) && fields[9] !== undefined) {
        return `${table} inode ${fields[9]}`;
      }
    }
  }
  return undefined;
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
  const listener = listenerOf(Number(new URL(target.fakeUrl).port));
  return listener === undefined
    ? { checked, offContract: off, unanswered }
    : { checked, listener, offContract: off, unanswered };
}

function plural(count: number, one: string, many = `${one}s`): string {
  return `${count} ${count === 1 ? one : many}`;
}

function listed(items: Iterable<string>): string {
  return [...items].join("; ");
}

export interface Fresh {
  readonly checked: number;
  readonly offContract: readonly string[];
  readonly restarted: boolean;
  readonly unanswered: readonly string[];
}

export const NOTHING_FRESH: Fresh = {
  checked: 0,
  offContract: [],
  restarted: false,
  unanswered: [],
};

export function freshEntries(before: Report, after: Report): Fresh {
  const kept = (earlier: readonly string[], later: readonly string[]) => {
    const now = new Set(later);
    return earlier.every((entry) => now.has(entry));
  };
  const added = (earlier: readonly string[], later: readonly string[]) => {
    const was = new Set(earlier);
    return later.filter((entry) => !was.has(entry));
  };
  return {
    checked: after.checked - before.checked,
    offContract: added(before.offContract, after.offContract),
    restarted:
      (before.listener !== undefined &&
        after.listener !== undefined &&
        before.listener !== after.listener) ||
      after.checked < before.checked ||
      !kept(before.unanswered, after.unanswered) ||
      !kept(before.offContract, after.offContract),
    unanswered: added(before.unanswered, after.unanswered),
  };
}

export interface Attributed {
  readonly offContract: ReadonlySet<string>;
  readonly unanswered: ReadonlySet<string>;
}

export function reportChecks(
  fresh: Fresh,
  attributed: Attributed = { offContract: new Set(), unanswered: new Set() }
): readonly Check[] {
  if (fresh.restarted) {
    return [
      {
        ok: false,
        text: "the fake restarted during this run (an edit to a scenario or an endpoint restarts it), so its report does not cover this run; run again",
      },
    ];
  }
  const unanswered = fresh.unanswered.filter((entry) => !attributed.unanswered.has(entry));
  const off = fresh.offContract.filter((entry) => !attributed.offContract.has(entry));
  const other = (all: readonly string[]) => (all.length === 0 ? "" : " other");
  const unmatched =
    "that neither size sent (another client of the fake, or a request the tool did not see)";
  return [
    fresh.checked > 0
      ? {
          ok: true,
          text: `the fake checked ${plural(fresh.checked, "answer")} against the API contract`,
        }
      : {
          ok: false,
          text: "the fake checked no answer against the API contract during this run, so nothing was checked",
        },
    unanswered.length === 0
      ? {
          ok: true,
          text: `the fake reported no${other(fresh.unanswered)} request it could not answer`,
        }
      : {
          ok: false,
          text: `the fake could not answer requests ${unmatched}: ${listed(unanswered)}`,
        },
    off.length === 0
      ? {
          ok: true,
          text: `the fake reported no${other(fresh.offContract)} answer off the API contract`,
        }
      : {
          ok: false,
          text: `the fake answered off the API contract for requests ${unmatched}: ${listed(off)}`,
        },
  ];
}

export function loadingScreens(marks: {
  readonly app: readonly string[];
  readonly data: readonly string[];
  readonly line: string;
  readonly texts: readonly string[];
}): string[] {
  const found = new Set<string>();
  const line = new RegExp(marks.line, "u");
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
  const consider = (raw: string | null, element: Element | null) => {
    const text = (raw ?? "").replace(/\s+/gu, " ").trim();
    const fixed = marks.texts.includes(text) || marks.app.includes(text);
    if (!(fixed || line.test(text))) return;
    if (!fixed && marks.data.some((served) => served.includes(text))) return;
    if (element !== null && shown(element)) found.add(`"${text}"`);
  };
  for (const element of document.body.querySelectorAll("*")) {
    if (element.childElementCount === 0) consider(element.textContent, element);
  }
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    consider(node.textContent, node.parentElement);
  }
  return [...found];
}

export const WEB_SRC = fileURLToPath(new URL("../../web/src", import.meta.url));

const WRITTEN_LOADING = /Loading(?:[^"`<>{}\n\\…]|\$?\{[^{}\n]*\})*…/gu;

export function writtenLoadingLines(webSrc = WEB_SRC): string[] {
  const written = new Set<string>();
  for (const name of new Bun.Glob("**/*.{ts,tsx}").scanSync({ cwd: webSrc })) {
    if (/\.(?:test|spec|stories)\.tsx?$/u.test(name)) continue;
    for (const found of readFileSync(join(webSrc, name), "utf8").match(WRITTEN_LOADING) ?? []) {
      written.add(found);
    }
  }
  return [...written].sort();
}

let appLines: readonly string[] | undefined;

function appLoadingLines(): readonly string[] {
  appLines ??= writtenLoadingLines().filter((found) => !found.includes("{"));
  return appLines;
}

function loadingWords(text: string): boolean {
  return /Loading\b/u.test(text) || LOADING_TEXTS.some((words) => text.includes(words));
}

export function servedLines(served: unknown, into: Set<string>): void {
  if (typeof served === "string") {
    if (loadingWords(served)) into.add(served);
  } else if (Array.isArray(served)) {
    for (const item of served) servedLines(item, into);
  } else if (served !== null && typeof served === "object") {
    for (const item of Object.values(served)) servedLines(item, into);
  }
}

function servedText(text: string, into: Set<string>): void {
  if (!loadingWords(text)) return;
  try {
    servedLines(JSON.parse(text), into);
  } catch {
    into.add(text);
  }
}

interface Socket {
  closed: boolean;
  error: string | undefined;
  status: number | undefined;
}

export interface Answer {
  readonly body: Buffer | undefined;
  readonly contentType: string | undefined;
  readonly headers?: Readonly<Record<string, string>>;
  readonly method: string;
  readonly name: string;
  readonly path: string;
  readonly status: number;
}

interface Watch {
  readonly answers: Promise<Answer>[];
  readonly data: Set<string>;
  elsewhere: string | undefined;
  lastActivity: number;
  readonly open: Set<Request>;
  readonly sockets: Map<string, Socket>;
}

async function readAnswer(response: Response, data: Set<string>): Promise<Answer> {
  const url = new URL(response.url());
  const method = response.request().method();
  const body = await Promise.race([
    response.body(),
    Bun.sleep(LIMITS.bodyMs).then(() => undefined),
  ]).catch(() => undefined);
  if (body !== undefined) servedText(body.toString("utf8"), data);
  return {
    body,
    contentType: response.headers()["content-type"],
    headers: response.headers(),
    method,
    name: `${method} ${url.pathname}${url.search}`,
    path: url.pathname,
    status: response.status(),
  };
}

async function watch(page: Page, origin: string): Promise<Watch> {
  const state: Watch = {
    answers: [],
    data: new Set(),
    elsewhere: undefined,
    lastActivity: performance.now(),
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
    state.elsewhere = new URL(frame.url()).origin === origin ? undefined : frame.url();
  });
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (url.origin === origin && FORWARDED.some((prefix) => url.pathname.startsWith(prefix))) {
      state.answers.push(readAnswer(response, state.data));
    }
  });
  const cdp = await page.context().newCDPSession(page);
  cdp.on("Page.frameNavigated", ({ frame }) => {
    if (frame.parentId === undefined) state.sockets.clear();
  });
  const served = new Set<string>();
  cdp.on("Network.webSocketCreated", ({ requestId, url }) => {
    const socket = new URL(url);
    if (socket.host !== host || !socket.pathname.startsWith("/ws/")) return;
    served.add(requestId);
    if (socket.pathname === "/ws/live") {
      state.sockets.set(requestId, { closed: false, error: undefined, status: undefined });
    }
  });
  cdp.on("Network.webSocketFrameReceived", ({ requestId, response }) => {
    if (served.has(requestId)) servedText(response.payloadData, state.data);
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
  await Promise.all([cdp.send("Page.enable"), cdp.send("Network.enable")]);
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
  readonly check: Check;
  readonly settledMs: number | undefined;
  readonly shownBy?: "origin" | "socket";
}

async function settle(page: Page, state: Watch, started: number): Promise<Settled> {
  const deadline = performance.now() + LIMITS.settleMs;
  const app = appLoadingLines();
  for (;;) {
    if (state.elsewhere !== undefined) {
      const now = performance.now();
      const idle = state.open.size === 0 ? now - state.lastActivity : 0;
      if (idle >= LIMITS.stuckMs || now >= deadline) {
        return {
          check: { ok: false, text: `did not settle: the page went to ${state.elsewhere}` },
          settledMs: undefined,
          shownBy: "origin",
        };
      }
      await Bun.sleep(LIMITS.pollMs);
      continue;
    }
    const marks = { app, data: [...state.data], line: LOADING_LINE.source, texts: LOADING_TEXTS };
    const loading = await page
      .evaluate(loadingScreens, marks)
      .catch((error: unknown) => [`a page that could not be read (${reasonOf(error)})`]);
    const socket = socketState(state.sockets);
    if (socket.failure !== undefined) {
      return {
        check: { ok: false, text: `did not settle: ${socket.failure}` },
        settledMs: undefined,
        shownBy: "socket",
      };
    }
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
      if (loading.length === 0 && state.open.size === 0) {
        return {
          check: {
            ok: false,
            text: `did not settle: the live socket /ws/live had not opened ${seconds(idle)} after the page's last request`,
          },
          settledMs: undefined,
          shownBy: "socket",
        };
      }
      const text =
        loading.length > 0
          ? `still shows ${loading.join(", ")} ${over ? `${seconds(LIMITS.settleMs)} after it loaded${open}` : `${seconds(idle)} after the page's last request`}`
          : `did not go quiet ${seconds(LIMITS.settleMs)} after it loaded${open}`;
      return { check: { ok: false, text }, settledMs: undefined };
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

function offContractLead(answer: Answer): string {
  return `${answer.method.toUpperCase()} ${answer.path} ${answer.status}:`;
}

export interface Answered {
  readonly checks: readonly Check[];
  readonly offContract: ReadonlySet<string>;
  readonly unanswered: ReadonlySet<string>;
}

export function answerChecks(answers: readonly Answer[], fresh: Fresh): Answered {
  const unanswered = new Set<string>();
  const off = new Set<string>();
  const unread: Answer[] = [];
  let checked = 0;
  for (const answer of answers) {
    const refusal = fakeRefusal(answer);
    if (refusal !== undefined) {
      unanswered.add(refusal);
      continue;
    }
    if (!coveredByContract(answer.path)) continue;
    const lacking = missingHeader(
      answer.method,
      answer.path,
      answer.status,
      new Headers(answer.headers ?? {})
    );
    if (lacking !== undefined) off.add(lacking);
    if (answer.body === undefined) {
      unread.push(answer);
      if (answer.status < 500) checked += 1;
      continue;
    }
    checked += 1;
    const why = offContract(
      answer.method,
      answer.path,
      answer.status,
      readBody(answer),
      answer.contentType
    );
    if (why !== undefined) off.add(why);
  }
  const unreadRefusals = answers.filter(
    (answer) => answer.status === 501 && answer.body === undefined
  );
  for (const entry of fresh.unanswered) {
    if (unreadRefusals.some((answer) => entry.startsWith(`${answer.name}:`))) {
      unanswered.add(entry);
    }
  }
  for (const entry of fresh.offContract) {
    if (unread.some((answer) => entry.startsWith(offContractLead(answer)))) off.add(entry);
  }
  const failedUnread = answers.filter(
    (answer) =>
      answer.body === undefined &&
      answer.status >= 500 &&
      !fresh.unanswered.some((entry) => entry.startsWith(`${answer.name}:`))
  );
  const checks: Check[] = [];
  if (answers.length > 0) {
    checks.push(
      unanswered.size === 0
        ? { ok: true, text: `the fake answered the page's ${plural(answers.length, "request")}` }
        : { ok: false, text: `the fake could not answer ${listed(unanswered)}` }
    );
  }
  if (failedUnread.length > 0) {
    checks.push({
      ok: false,
      text: `the fake or the page's proxy to it failed, with no body the tool could read: ${listed(failedUnread.map((answer) => `${answer.name} ${answer.status}`))}`,
    });
  }
  checks.push(
    checked > 0
      ? {
          ok: true,
          text: `${plural(checked, "answer")} of this page checked against the API contract`,
        }
      : {
          ok: false,
          text:
            answers.length === 0
              ? "the page sent no request to the fake, so nothing was checked against the API contract"
              : "none of this page's answers could be checked against the API contract, so nothing was checked",
        }
  );
  if (unread.length > 0) {
    checks.push({
      ok: true,
      text: `left to the fake's report: ${plural(unread.length, "answer")} whose body the tool could not read within ${seconds(LIMITS.bodyMs)} (${listed(unread.map((answer) => answer.name))})`,
    });
  }
  if (off.size > 0) {
    checks.push({ ok: false, text: `the fake answered off the API contract: ${listed(off)}` });
  }
  return { checks, offContract: off, unanswered };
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

function blankCheck(png: Uint8Array): Check {
  let colour: string | undefined;
  try {
    colour = oneColour(png);
  } catch (error) {
    return { ok: false, text: `the screenshot could not be read: ${reasonOf(error)}` };
  }
  return colour === undefined
    ? { ok: true, text: "the screenshot is not blank" }
    : { ok: false, text: `the screenshot is blank: every pixel is ${colour}` };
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

interface Taken {
  readonly answers: readonly Answer[];
  readonly checks: readonly Check[];
  readonly png: string | undefined;
  readonly settledMs: number | undefined;
  readonly size: Size;
}

async function shootSize(
  pages: Pages,
  target: Target,
  options: ShotOptions,
  size: Size
): Promise<Taken> {
  const origin = new URL(target.pageUrl).origin;
  const page = await pages.open(size, options.dark, origin);
  try {
    const state = await watch(page, origin);
    const started = performance.now();
    const loaded = await page
      .goto(`${origin}${options.route}`, { timeout: LIMITS.navigateMs, waitUntil: "commit" })
      .then(() => undefined)
      .catch((error: unknown) => reasonOf(error));
    if (loaded === undefined) {
      await page.waitForLoadState("load", { timeout: LIMITS.navigateMs }).catch(() => undefined);
    }
    const settled: Settled =
      loaded === undefined
        ? await settle(page, state, started)
        : { check: { ok: false, text: `the page did not load: ${loaded}` }, settledMs: undefined };
    const expects = await expectChecks(page, options.expects, settled.settledMs !== undefined);
    const png = join(options.out, pngName(options.route, size.name, options.dark));
    const shot = await page.screenshot({ path: png }).catch(() => undefined);
    const answers = await Promise.all(state.answers);
    const socket = socketState(state.sockets);
    const at = page.url();
    const left = at === "about:blank" || new URL(at).origin === origin ? undefined : at;
    const shown =
      (settled.shownBy === "origin" && left !== undefined) ||
      (settled.shownBy === "socket" && left === undefined && !socket.open);
    const checks: Check[] = shown ? [] : [settled.check];
    if (loaded === undefined && left === undefined) {
      checks.push(
        socket.failure !== undefined
          ? { ok: false, text: socket.failure }
          : socket.open
            ? { ok: true, text: "the live socket /ws/live opened and stayed open" }
            : { ok: false, text: "the live socket /ws/live did not open" },
        { ok: true, text: `the page ended on ${origin}` }
      );
    } else if (left !== undefined) {
      checks.push({ ok: false, text: `the page ended on ${left}, not on ${origin}` });
    }
    checks.push(
      ...expects,
      shot === undefined
        ? { ok: false, text: `no screenshot could be saved to ${png}` }
        : blankCheck(shot)
    );
    return {
      answers,
      checks,
      png: shot === undefined ? undefined : png,
      settledMs: settled.settledMs,
      size,
    };
  } finally {
    await pages.close(page);
  }
}

export async function shoot(pages: Pages, target: Target, options: ShotOptions): Promise<Shot> {
  const before = await readReport(target);
  const taken = await Promise.all(
    options.sizes.map((size) => shootSize(pages, target, options, size))
  );
  let fresh: Fresh;
  let unread: Check | undefined;
  try {
    fresh = freshEntries(before, await readReport(target));
  } catch (error) {
    fresh = NOTHING_FRESH;
    unread = {
      ok: false,
      text: `the fake's report could not be read after the run: ${reasonOf(error)}`,
    };
  }
  const unanswered = new Set<string>();
  const offContract = new Set<string>();
  const sizes = taken.map(({ answers, checks, png, settledMs, size }) => {
    const answered = answerChecks(answers, fresh);
    for (const entry of answered.unanswered) unanswered.add(entry);
    for (const entry of answered.offContract) offContract.add(entry);
    return { checks: [...checks, ...answered.checks], png, settledMs, size };
  });
  return {
    report: unread === undefined ? reportChecks(fresh, { offContract, unanswered }) : [unread],
    sizes,
  };
}
