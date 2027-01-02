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
  const unmatched = "that could not be attributed to a captured response";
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

interface CaptureWatch {
  changed: boolean;
  readonly observer: MutationObserver;
}

type CapturePhase = { readonly expects: readonly string[] } | "finish";

interface DocumentWatch {
  capture?: CaptureWatch;
  readonly content: Set<string>;
  readonly sockets: { socket: WebSocket; opened: boolean; failed: boolean }[];
}

function observeDocument(): void {
  if (window !== window.top) return;
  const watch: DocumentWatch = { content: new Set(), sockets: [] };
  Reflect.set(window, "__dispatchShot", watch);
  const NativeWebSocket = window.WebSocket;
  window.WebSocket = class extends NativeWebSocket {
    constructor(url: string | URL, protocols?: string | string[]) {
      super(url, protocols);
      const endpoint = new URL(this.url);
      if (endpoint.host !== location.host || !endpoint.pathname.startsWith("/ws/")) return;
      this.addEventListener("message", ({ data }) => {
        if (typeof data === "string" && /Loading\b|Connect|Reconnect|Live updates/u.test(data)) {
          watch.content.add(data);
        }
      });
      if (endpoint.pathname !== "/ws/live") return;
      const live = { failed: false, opened: false, socket: this };
      watch.sockets.push(live);
      this.addEventListener("open", () => {
        live.opened = true;
      });
      this.addEventListener("error", () => {
        live.failed = true;
      });
    }
  };
}

interface DocumentReading {
  readonly changed: boolean;
  readonly loading: readonly string[];
  readonly socket: { open: boolean; failure?: string };
  readonly started: number;
  readonly url: string;
}

export function readDocumentState(marks: {
  readonly capture: CapturePhase | undefined;
  readonly data: readonly string[];
  readonly line: string;
  readonly texts: readonly string[];
}): DocumentReading {
  const watch = Reflect.get(window, "__dispatchShot") as DocumentWatch | undefined;
  const sockets = watch?.sockets ?? [];
  const refused = sockets.some(
    ({ failed, opened, socket }) => !opened && (failed || socket.readyState === WebSocket.CLOSED)
  );
  const closed = sockets.some(
    ({ opened, socket }) => opened && socket.readyState >= WebSocket.CLOSING
  );
  const failure = refused
    ? "the live socket /ws/live did not open"
    : closed
      ? "the live socket /ws/live opened and then closed"
      : undefined;
  const open =
    failure === undefined && sockets.some(({ socket }) => socket.readyState === WebSocket.OPEN);
  const normalize = (text: string) => text.replace(/\s+/gu, " ").trim();
  const line = new RegExp(marks.line, "u");
  const shown = (element: Element) =>
    element.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
  const loadingIndicators = () => {
    const found = new Set<string>();
    if (document.readyState !== "complete") found.add("a document that is still loading");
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
    const seeded = new Set(marks.data);
    const collect = (value: unknown) => {
      if (typeof value === "string") {
        for (const line of value.split("\n")) seeded.add(normalize(line));
      } else if (value !== null && typeof value === "object") {
        for (const item of Object.values(value)) collect(item);
      }
    };
    for (const message of watch?.content ?? []) {
      try {
        collect(JSON.parse(message));
      } catch {
        collect(message);
      }
    }
    const consider = (raw: string | null, element: Element | null) => {
      const text = normalize(raw ?? "");
      if (!(marks.texts.includes(text) || line.test(text)) || element === null) return;
      if (seeded.has(text) && element.closest('[role="status"], [aria-busy="true"]') === null)
        return;
      if (shown(element)) found.add(`"${text}"`);
    };
    if (document.body === null) {
      found.add("a page with no body yet");
      return [...found];
    }
    for (const element of document.body.querySelectorAll("*")) {
      if (element.childElementCount === 0 || element.getAttribute("role") === "status") {
        consider(element.textContent, element);
      }
    }
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      consider(node.textContent, node.parentElement);
    }
    return [...found];
  };
  const loading = loadingIndicators();
  let changed = false;
  if (watch !== undefined && marks.capture !== undefined) {
    const previous = watch.capture;
    previous?.observer.disconnect();
    if (marks.capture === "finish") {
      changed = previous?.changed ?? false;
      delete watch.capture;
    } else {
      const visibleText = () => normalize(document.body?.innerText ?? "").toLowerCase();
      const before = visibleText();
      const expected = marks.capture.expects
        .map((text) => normalize(text).toLowerCase())
        .filter((text) => before.includes(text));
      const capture: CaptureWatch = {
        changed: false,
        observer: new MutationObserver(() => {
          if (capture.changed) return;
          const text = visibleText();
          capture.changed =
            loadingIndicators().length > 0 || expected.some((word) => !text.includes(word));
        }),
      };
      capture.observer.observe(document, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
      watch.capture = capture;
    }
  }
  return {
    changed,
    loading,
    socket: failure === undefined ? { open } : { failure, open },
    started: performance.timeOrigin,
    url: location.href,
  };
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

function loadingWords(text: string): boolean {
  return /Loading\b/u.test(text) || LOADING_TEXTS.some((words) => text.includes(words));
}

export function servedLines(served: unknown, into: Set<string>): void {
  if (typeof served === "string") {
    for (const line of served.split("\n")) {
      if (loadingWords(line)) into.add(line.replace(/\s+/gu, " ").trim());
    }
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
    servedLines(text, into);
  }
}

interface BrowserAnswer extends Answer {
  body: Buffer | undefined;
  cached: boolean;
  readonly document: string;
}

interface BrowserRequest {
  readonly method: string;
  cached: boolean;
  answer?: BrowserAnswer;
}

export interface Answer {
  readonly body: Buffer | undefined;
  readonly cached?: boolean;
  readonly contentType: string | undefined;
  readonly headers?: Readonly<Record<string, string>>;
  readonly method: string;
  readonly name: string;
  readonly path: string;
  readonly status: number;
}

interface Watch {
  readonly answers: BrowserAnswer[];
  readonly bodies: Promise<void>[];
  readonly data: Set<string>;
  document: string;
  elsewhere: string | undefined;
  lastActivity: number;
  readonly open: Set<Request>;
}

async function watch(page: Page, origin: string): Promise<Watch> {
  const state: Watch = {
    answers: [],
    bodies: [],
    data: new Set(),
    document: "",
    elsewhere: undefined,
    lastActivity: performance.now(),
    open: new Set(),
  };
  const seen: Request[] = [];
  page.on("request", (request) => {
    seen.push(request);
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
  const cdp = await page.context().newCDPSession(page);
  const { frameTree } = await cdp.send("Page.getFrameTree");
  let mainFrame = frameTree.frame.id;
  const requests = new Map<string, BrowserRequest>();
  cdp.on("Page.frameNavigated", ({ frame }) => {
    if (frame.parentId !== undefined) return;
    mainFrame = frame.id;
    state.document = frame.loaderId;
    state.data.clear();
    const own = seen
      .map((request) => {
        if (!request.isNavigationRequest() || request.url().split("#")[0] !== frame.url) {
          return false;
        }
        try {
          return request.frame() === page.mainFrame();
        } catch {
          return false;
        }
      })
      .lastIndexOf(true);
    for (const request of seen.splice(0, Math.max(0, own))) state.open.delete(request);
    state.lastActivity = performance.now();
  });
  cdp.on("Network.requestWillBeSent", ({ requestId, request, frameId }) => {
    if (frameId === mainFrame && new URL(request.url).origin === origin) {
      requests.set(requestId, { cached: false, method: request.method });
    } else {
      requests.delete(requestId);
    }
  });
  cdp.on("Network.requestServedFromCache", ({ requestId }) => {
    const request = requests.get(requestId);
    if (request === undefined) return;
    request.cached = true;
    if (request.answer !== undefined) request.answer.cached = true;
  });
  cdp.on("Network.responseReceived", ({ requestId, loaderId, response }) => {
    const request = requests.get(requestId);
    if (request === undefined) return;
    const url = new URL(response.url);
    if (response.status < 500 && !FORWARDED.some((prefix) => url.pathname.startsWith(prefix)))
      return;
    const headers = Object.fromEntries(
      Object.entries(response.headers).map(([name, value]) => [name.toLowerCase(), String(value)])
    );
    const answer: BrowserAnswer = {
      body: undefined,
      cached:
        request.cached ||
        !!(response.fromDiskCache || response.fromPrefetchCache || response.fromServiceWorker),
      contentType: headers["content-type"],
      document: loaderId,
      headers,
      method: request.method,
      name: `${request.method} ${url.pathname}${url.search}`,
      path: url.pathname,
      status: response.status,
    };
    request.answer = answer;
    // A server error is already evidence, even when its body never finishes.
    if (answer.status >= 500) state.answers.push(answer);
  });
  cdp.on("Network.loadingFinished", ({ requestId }) => {
    const answer = requests.get(requestId)?.answer;
    requests.delete(requestId);
    if (answer === undefined) return;
    if (answer.status < 500) state.answers.push(answer);
    if (answer.status === 204 || answer.status === 304) {
      answer.body = Buffer.alloc(0);
      return;
    }
    const deadline = performance.now() + LIMITS.bodyMs;
    state.bodies.push(
      within(cdp.send("Network.getResponseBody", { requestId }), deadline)
        .then(({ body, base64Encoded }) => {
          answer.body = Buffer.from(body, base64Encoded ? "base64" : "utf8");
          if (answer.document === state.document)
            servedText(answer.body.toString("utf8"), state.data);
        })
        .catch(() => undefined)
    );
  });
  cdp.on("Network.loadingFailed", ({ canceled, requestId }) => {
    const answer = requests.get(requestId)?.answer;
    requests.delete(requestId);
    if (!canceled && answer !== undefined && answer.status < 500) state.answers.push(answer);
  });
  await Promise.all([cdp.send("Page.enable"), cdp.send("Network.enable")]);
  return state;
}

function seconds(ms: number): string {
  return `${(ms / 1000).toFixed(1)} s`;
}

class CaptureDeadline extends Error {}

async function within<T>(operation: Promise<T>, deadline: number): Promise<T> {
  const { promise, reject } = Promise.withResolvers<never>();
  const timer = setTimeout(
    () => reject(new CaptureDeadline()),
    Math.max(0, deadline - performance.now())
  );
  try {
    return await Promise.race([operation, promise]);
  } finally {
    clearTimeout(timer);
  }
}

function documentMarks(
  state: Watch,
  capture?: CapturePhase
): Parameters<typeof readDocumentState>[0] {
  return { capture, data: [...state.data], line: LOADING_LINE.source, texts: LOADING_TEXTS };
}

async function documentState(
  page: Page,
  marks: ReturnType<typeof documentMarks>,
  deadline: number
): Promise<DocumentReading | undefined> {
  try {
    return await within(page.evaluate(readDocumentState, marks), deadline);
  } catch (error) {
    if (error instanceof CaptureDeadline) throw error;
    return undefined;
  }
}

interface Settled {
  readonly check: Check;
  readonly settledMs: number | undefined;
  readonly shownBy?: "origin" | "socket";
}

async function settle(
  page: Page,
  state: Watch,
  started: number,
  deadline: number
): Promise<Settled> {
  let lastRead: { document: string; value: DocumentReading | undefined } | undefined;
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
    const marks = documentMarks(state);
    const canRead = performance.now() < deadline;
    if (canRead) {
      const document = state.document;
      lastRead = { document, value: await documentState(page, marks, deadline) };
    } else {
      lastRead = undefined;
    }
    const snapshot = lastRead?.document === state.document ? lastRead.value : undefined;
    const loading = snapshot?.loading ?? ["a page that could not be read"];
    const socket = snapshot?.socket ?? { open: false };
    if (socket.failure !== undefined) {
      return {
        check: { ok: false, text: `did not settle: ${socket.failure}` },
        settledMs: undefined,
        shownBy: "socket",
      };
    }
    const now = performance.now();
    const idle = state.open.size === 0 ? now - state.lastActivity : 0;
    if (canRead && loading.length === 0 && socket.open && idle >= LIMITS.quietMs) {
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
      if (!socket.open && loading.length === 0 && state.open.size === 0) {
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
  if (answer.body === undefined) return undefined;
  const text = answer.body.toString("utf8");
  if (!isJsonMediaType(mediaTypeOf(answer.contentType ?? "application/json"))) return text;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

export interface Answered {
  readonly checks: readonly Check[];
  readonly offContract: ReadonlySet<string>;
  readonly unanswered: ReadonlySet<string>;
}

export function answerChecks(answers: readonly Answer[]): Answered {
  const unanswered = new Set<string>();
  const offContractEntries = new Set<string>();
  const invalid = new Set<string>();
  const checks: Check[] = [];
  const cached: string[] = [];
  let checked = 0;
  for (const answer of answers) {
    const refusal = fakeRefusal(answer);
    if (refusal !== undefined) {
      unanswered.add(refusal);
      continue;
    }
    const status = `${answer.name} ${answer.status}`;
    if (answer.status >= 500) {
      const detail = answer.body === undefined ? " with no body the tool could read" : "";
      checks.push({ ok: false, text: `the page received a server error${detail}: ${status}` });
    }
    if (!coveredByContract(answer.path)) continue;
    const lacking = missingHeader(
      answer.method,
      answer.path,
      answer.status,
      new Headers(answer.headers ?? {})
    );
    let why: string | undefined;
    if (answer.body === undefined) {
      if (answer.status < 500)
        checks.push({ ok: false, text: `the body could not be read for ${status}` });
    } else {
      why = offContract(
        answer.method,
        answer.path,
        answer.status,
        readBody(answer),
        answer.contentType
      );
      if (answer.cached) cached.push(status);
      else if (answer.status < 500) checked += 1;
    }
    for (const detail of [lacking, why]) {
      if (detail === undefined) continue;
      offContractEntries.add(detail);
      invalid.add(
        detail.replace(`${answer.method.toUpperCase()} ${answer.path} `, () => `${answer.name} `)
      );
    }
  }
  if (unanswered.size > 0) {
    checks.push({ ok: false, text: `the fake could not answer ${listed(unanswered)}` });
  }
  if (invalid.size > 0) {
    checks.push({ ok: false, text: `the fake answered off the API contract: ${listed(invalid)}` });
  }
  checks.push(
    checked > 0
      ? {
          ok: true,
          text: `${plural(checked, "fresh answer")} of this page checked against the API contract`,
        }
      : {
          ok: false,
          text:
            cached.length > 0
              ? `the page used only cached answers for the API contract: ${listed(cached)}`
              : answers.length === 0
                ? "the page sent no request to the fake, so nothing was checked against the API contract"
                : "none of this page's answers could be checked against the API contract, so nothing was checked",
        }
  );
  return { checks, offContract: offContractEntries, unanswered };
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
  readonly answers: readonly Answer[] | undefined;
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
    await page.addInitScript(observeDocument);
    const state = await watch(page, origin);
    const started = performance.now();
    const loaded = await page
      .goto(`${origin}${options.route}`, { timeout: LIMITS.navigateMs, waitUntil: "commit" })
      .then(() => undefined)
      .catch((error: unknown) => reasonOf(error));
    const deadline = performance.now() + LIMITS.settleMs;
    const settled: Settled =
      loaded === undefined
        ? await settle(page, state, started, deadline)
        : { check: { ok: false, text: `the page did not load: ${loaded}` }, settledMs: undefined };
    const captureDeadline = performance.now() + LIMITS.settleMs;
    if (settled.check.ok) {
      await within(expectChecks(page, options.expects, true), captureDeadline);
    }
    const before = await documentState(
      page,
      documentMarks(state, { expects: options.expects }),
      captureDeadline
    );
    const png = join(options.out, pngName(options.route, size.name, options.dark));
    const shot = await within(
      page
        .screenshot({ caret: "initial", path: png, timeout: LIMITS.settleMs })
        .catch(() => undefined),
      captureDeadline
    );
    const expects = await within(expectChecks(page, options.expects, false), captureDeadline);
    const after = await documentState(page, documentMarks(state, "finish"), captureDeadline);
    const answers = state.answers.filter((answer) => answer.document === state.document);
    await Promise.all(state.bodies);
    const socket = after?.socket ?? { open: false };
    const at = page.url();
    const left = at === "about:blank" || new URL(at).origin === origin ? undefined : at;
    const shown =
      (settled.shownBy === "origin" && left !== undefined) ||
      (settled.shownBy === "socket" && left === undefined && !socket.open);
    const checks: Check[] = shown ? [] : [settled.check];
    if (
      settled.check.ok &&
      (before === undefined ||
        after === undefined ||
        before.started !== after.started ||
        before.url !== after.url ||
        after.changed ||
        before.loading.length > 0 ||
        after.loading.length > 0)
    ) {
      checks.push({ ok: false, text: "the page changed during capture" });
    }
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
      answers: loaded === undefined && left === undefined ? answers : undefined,
      checks,
      png: shot === undefined ? undefined : png,
      settledMs: settled.settledMs,
      size,
    };
  } catch (error) {
    if (!(error instanceof CaptureDeadline)) throw error;
    return {
      answers: undefined,
      checks: [
        { ok: false, text: `the renderer did not settle within ${seconds(LIMITS.settleMs)}` },
      ],
      png: undefined,
      settledMs: undefined,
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
    if (answers === undefined) return { checks, png, settledMs, size };
    const answered = answerChecks(answers);
    for (const entry of answered.unanswered) unanswered.add(entry);
    for (const entry of answered.offContract) offContract.add(entry);
    return { checks: [...checks, ...answered.checks], png, settledMs, size };
  });
  return {
    report: unread === undefined ? reportChecks(fresh, { offContract, unanswered }) : [unread],
    sizes,
  };
}
