import { createHash } from "node:crypto";

import {
  MAX_ISSUE_PAGE_LIMIT,
  REFERENCE_TARGETS_MAX,
} from "@legion/contracts/dispatch-api-constants";
import type { Page, Request, Route } from "@playwright/test";

import { linkedIssueKeys } from "./linked-records";
import { isLiveSocket } from "./live-socket-watch";
import { type ApiRequests, watchApiRequests } from "./traffic";

export { REFERENCE_TARGETS_MAX };

export const QUERY_CHARS_MAX = 12_000;

export type ReadFamily =
  | "ask"
  | "block"
  | "comment"
  | "document"
  | "graph"
  | "message"
  | "other"
  | "prefix-graph"
  | "question-map"
  | "summary";

export interface Read {
  readonly family: ReadFamily;
  readonly key: string;
  readonly path: string;
}

export const readKeys = {
  ask: (id: string) => `ask:${id}`,
  block: (reference: string) => `block:${reference}`,
  comment: (id: string) => `comment:${id}`,
  document: (project: string, slug: string) => `document:${project}/${slug}`,
  map: (kind: string, id: string) => `map:${kind}:${id}`,
  message: (id: string) => `comment:${id}`,
  summary: (key: string) => `summary:${key}`,
} as const;

const UUID = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const SINGLE_POSTS: readonly (readonly ["ask" | "comment", RegExp])[] = [
  ["comment", new RegExp(`^/api/v\\d+/comments/(${UUID})$`)],
  ["ask", new RegExp(`^/api/v\\d+/asks/(${UUID})$`)],
];
const ISSUE_DOCUMENT = /^\/api\/v\d+\/issues\/([^/]+)\/artifacts$/;
const DOCUMENT_SUMMARY = /^\/api\/v\d+\/projects\/([^/]+)\/artifacts\/([^/]+)\/summary$/;
const QUESTIONS = /^\/api\/v\d+\/references\/questions$/;
const GRAPH = /^\/api\/v\d+\/references$/;
const MULTI_ROUTE = /^\/api\/v\d+\/reference-(?:reads|targets)$/;
const NAMED_POST = new RegExp(`^dispatch://[^/]+/(ask|comment|message)/(${UUID})$`);
const NAMED_PROJECT_DOCUMENT = /^dispatch:\/\/([A-Z][A-Z0-9]*)\/artifact\/([^/#@]+)$/;
const NAMED_ISSUE = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/;

export function singleRead(address: string, prefix: string): Read | null {
  const url = new URL(address, "http://reads.invalid");
  const path = `${url.pathname}${url.search}`;
  const pathname = decodeURIComponent(url.pathname);
  for (const [family, pattern] of SINGLE_POSTS) {
    const id = pattern.exec(pathname)?.[1];
    if (id !== undefined) return { family, key: readKeys[family](id), path };
  }
  const [issue] = linkedIssueKeys(url);
  if (issue !== undefined) return { family: "summary", key: readKeys.summary(issue), path };
  const owner = ISSUE_DOCUMENT.exec(pathname)?.[1];
  const slug = url.searchParams.get("slug");
  if (owner !== undefined && slug !== null) {
    return { family: "document", key: readKeys.document(owner, slug), path };
  }
  const document = DOCUMENT_SUMMARY.exec(pathname);
  if (document?.[1] !== undefined && document[2] !== undefined) {
    return { family: "document", key: readKeys.document(document[1], document[2]), path };
  }
  if (QUESTIONS.test(pathname)) {
    const key = readKeys.map(url.searchParams.get("kind") ?? "", url.searchParams.get("id") ?? "");
    return { family: "question-map", key, path };
  }
  if (GRAPH.test(pathname)) {
    const to = url.searchParams.get("to") ?? "";
    if (to === prefix) return { family: "prefix-graph", key: `prefix:${to}`, path };
    if (to.includes("#b-")) return { family: "block", key: readKeys.block(to), path };
    return { family: "graph", key: `graph:${to}`, path };
  }
  return null;
}

function namedRead(reference: string): Read {
  if (reference.includes("#b-")) {
    return { family: "block", key: readKeys.block(reference), path: reference };
  }
  const post = NAMED_POST.exec(reference);
  const kind = post?.[1];
  const id = post?.[2];
  if ((kind === "ask" || kind === "comment" || kind === "message") && id !== undefined) {
    return { family: kind, key: readKeys[kind](id), path: reference };
  }
  const document = NAMED_PROJECT_DOCUMENT.exec(reference);
  if (document?.[1] !== undefined && document[2] !== undefined) {
    const key = readKeys.document(document[1], document[2]);
    return { family: "document", key, path: reference };
  }
  const issue = NAMED_ISSUE.exec(reference)?.[1];
  if (issue !== undefined) {
    return { family: "summary", key: readKeys.summary(issue), path: reference };
  }
  return { family: "other", key: `other:${reference}`, path: reference };
}

interface Multi {
  readonly param: string;
  readonly items: readonly string[];
  readonly itemChars: readonly number[];
  readonly queryChars: number;
}

interface Classified {
  readonly multi: Multi | null;
  readonly reads: readonly Read[];
}

function multiParam(url: URL): string | undefined {
  const names = [...new Set(url.searchParams.keys())];
  const addresses = (name: string) =>
    url.searchParams
      .getAll(name)
      .every((value) => value.startsWith("/api/") || value.startsWith("dispatch://"));
  if (MULTI_ROUTE.test(url.pathname)) return names.find(addresses);
  return names.find((name) => url.searchParams.getAll(name).length > 1 && addresses(name));
}

function rowsRead(keys: readonly string[], url: URL): Classified {
  return {
    multi: {
      itemChars: keys.map((key) => new URLSearchParams({ key }).toString().length),
      items: keys,
      param: "key",
      queryChars: url.search.length - 1,
    },
    reads: keys.map((key) => ({
      family: "summary",
      key: readKeys.summary(key),
      path: `${url.pathname}?${new URLSearchParams({ key })}`,
    })),
  };
}

export function classify(url: URL, prefix: string): Classified {
  const keys = linkedIssueKeys(url);
  if (keys.length > 1) return rowsRead(keys, url);
  const param = multiParam(url);
  if (param === undefined) {
    const read = singleRead(`${url.pathname}${url.search}`, prefix);
    return { multi: null, reads: read === null ? [] : [read] };
  }
  const items = url.searchParams.getAll(param);
  const reads = items.map((item): Read => {
    if (!item.startsWith("/api/")) return namedRead(item);
    return singleRead(item, prefix) ?? { family: "other", key: `other:${item}`, path: item };
  });
  const itemChars = items.map((item) => new URLSearchParams([[param, item]]).toString().length);
  const queryChars = Math.max(0, url.search.length - 1);
  return { multi: { itemChars, items, param, queryChars }, reads };
}

interface BatchItem {
  readonly read: string | null;
  readonly status: number | null;
  readonly body: unknown;
}

interface BrowserTiming {
  readonly requestStartMs: number;
  readonly responseStartMs: number;
  readonly responseEndMs: number;
}

export interface Entry {
  readonly seq: number;
  readonly context: string;
  readonly sentAt: number;
  browserSentAt: number | null;
  readonly method: string;
  readonly path: string;
  readonly multi: Multi | null;
  readonly reads: readonly Read[];
  userAgent: string;
  outcome: "failed" | "ok" | "pending" | "refused";
  status: number | null;
  failure: string | null;
  endedAt: number | null;
  bodyBytes: number | null;
  bodySha256: string | null;
  wireBodyBytes: number | null;
  wireHeaderBytes: number | null;
  browserTiming: BrowserTiming | null;
  headers: Readonly<Record<string, string>> | null;
  items: readonly BatchItem[] | null;
}

interface LiveFrame {
  readonly at: number;
  readonly socket: number;
  readonly type: string;
  readonly replayComplete: boolean | null;
}

export interface Ledger {
  readonly entries: readonly Entry[];
  readonly frames: readonly LiveFrame[];
  readonly bodies: ReadonlyMap<number, string>;
  readonly payloads: readonly string[];
  readonly traffic: ApiRequests;
  tag(request: Request, userAgent: string): void;
  finished(): Promise<void>;
}

const KEPT_HEADERS = [
  "content-encoding",
  "content-length",
  "content-type",
  "dispatch-timing-id",
  "server-timing",
  "x-request-id",
];

function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

function batchItems(text: string): BatchItem[] | null {
  let answer: unknown;
  try {
    answer = JSON.parse(text);
  } catch {
    return null;
  }
  const items = field(answer, "items");
  if (!Array.isArray(items)) return null;
  return items.map((item: unknown) => {
    const read = field(item, "read");
    const status = field(item, "status");
    return {
      body: field(item, "body"),
      read: typeof read === "string" ? read : null,
      status: typeof status === "number" ? status : null,
    };
  });
}

async function readAnswer(
  entry: Entry,
  request: Request,
  bodies: Map<number, string>
): Promise<void> {
  entry.endedAt = Date.now();
  const response = await request.response();
  if (response === null) {
    entry.outcome = "failed";
    entry.failure = "no response";
    return;
  }
  entry.status = response.status();
  entry.outcome = response.ok() ? "ok" : "refused";
  const headers = await response.allHeaders();
  const kept: Record<string, string> = {};
  for (const name of KEPT_HEADERS) {
    const value = headers[name];
    if (value !== undefined) kept[name] = value;
  }
  entry.headers = kept;
  const timing = request.timing();
  entry.browserSentAt = timing.startTime > 0 ? timing.startTime : null;
  entry.browserTiming = {
    requestStartMs: timing.requestStart,
    responseEndMs: timing.responseEnd,
    responseStartMs: timing.responseStart,
  };
  const sizes = await request.sizes().catch(() => null);
  entry.wireBodyBytes = sizes?.responseBodySize ?? null;
  entry.wireHeaderBytes = sizes?.responseHeadersSize ?? null;
  const body = await response.body().catch(() => null);
  if (body === null) return;
  const text = body.toString("utf8");
  bodies.set(entry.seq, text);
  entry.bodyBytes = body.length;
  entry.bodySha256 = createHash("sha256").update(body).digest("hex");
  if (entry.multi !== null) entry.items = batchItems(text);
}

export function recordLedger(page: Page, context: string, prefix: string): Ledger {
  const entries: Entry[] = [];
  const byRequest = new Map<Request, Entry>();
  const tags = new Map<Request, string>();
  const bodies = new Map<number, string>();
  const frames: LiveFrame[] = [];
  const payloads: string[] = [];
  const reading: Promise<void>[] = [];
  const traffic = watchApiRequests(page);
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/api/")) return;
    const { multi, reads } = classify(url, prefix);
    const entry: Entry = {
      bodyBytes: null,
      bodySha256: null,
      browserSentAt: null,
      browserTiming: null,
      context,
      endedAt: null,
      failure: null,
      headers: null,
      items: null,
      method: request.method(),
      multi,
      outcome: "pending",
      path: `${url.pathname}${url.search}`,
      reads,
      sentAt: Date.now(),
      seq: entries.length,
      status: null,
      userAgent: tags.get(request) ?? request.headers()["user-agent"] ?? "",
      wireBodyBytes: null,
      wireHeaderBytes: null,
    };
    entries.push(entry);
    byRequest.set(request, entry);
  });
  page.on("requestfinished", (request) => {
    const entry = byRequest.get(request);
    if (entry !== undefined) reading.push(readAnswer(entry, request, bodies));
  });
  page.on("requestfailed", (request) => {
    const entry = byRequest.get(request);
    if (entry === undefined) return;
    entry.outcome = "failed";
    entry.failure = request.failure()?.errorText ?? "failed";
    entry.endedAt = Date.now();
  });
  let sockets = 0;
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    sockets += 1;
    const number = sockets;
    socket.on("framereceived", ({ payload }) => {
      const text = typeof payload === "string" ? payload : payload.toString("utf8");
      payloads.push(text);
      let frame: unknown;
      try {
        frame = JSON.parse(text);
      } catch {
        frame = undefined;
      }
      const type = field(frame, "type");
      frames.push({
        at: Date.now(),
        replayComplete: type === "events_start" ? field(frame, "replay_complete") === true : null,
        socket: number,
        type: typeof type === "string" ? type : "unreadable",
      });
    });
    socket.on("close", () => {
      frames.push({ at: Date.now(), replayComplete: null, socket: number, type: "closed" });
    });
  });
  return {
    bodies,
    entries,
    finished: async () => {
      await Promise.all(reading);
    },
    frames,
    payloads,
    tag: (request, userAgent) => {
      tags.set(request, userAgent);
      const entry = byRequest.get(request);
      if (entry !== undefined) entry.userAgent = userAgent;
    },
    traffic,
  };
}

export async function tagMultiReads(
  page: Page,
  ledger: Ledger,
  agent: string,
  prefix: string
): Promise<void> {
  let sent = 0;
  await page.route(
    (url) => classify(url, prefix).multi !== null,
    async (route) => {
      sent += 1;
      const request = route.request();
      const userAgent = `${agent}/multi-${sent}`;
      ledger.tag(request, userAgent);
      const headers = await request.allHeaders();
      await route.continue({ headers: { ...headers, "user-agent": userAgent } });
    }
  );
}

interface Hold {
  readonly held: readonly Route[];
  release(): Promise<void>;
}

export async function holdRequests(page: Page, holds: (url: URL) => boolean): Promise<Hold> {
  const held: Route[] = [];
  let released = false;
  const handler = async (route: Route) => {
    if (released) {
      await route.continue();
      return;
    }
    held.push(route);
  };
  await page.route(holds, handler);
  return {
    held,
    release: async () => {
      released = true;
      await page.unroute(holds, handler);
      await Promise.all(held.map((route) => route.continue().catch(() => undefined)));
    },
  };
}

export async function failRequests(
  page: Page,
  fails: (url: URL) => boolean
): Promise<() => Promise<void>> {
  let failing = true;
  const handler = async (route: Route) => {
    if (failing) {
      await route.abort("failed");
      return;
    }
    await route.continue();
  };
  await page.route(fails, handler);
  return async () => {
    failing = false;
    await page.unroute(fails, handler);
  };
}

export interface MultiFullness {
  readonly seq: number;
  readonly kind: string;
  readonly items: number;
  readonly queryChars: number;
  readonly withinBounds: boolean;
  readonly last: boolean;
  readonly shortestLaterChars: number | null;
  readonly full: boolean | null;
}

function kindOf(entry: Entry): string {
  return entry.path.split("?")[0] ?? "";
}

export function multiFullness(entries: readonly Entry[]): MultiFullness[] {
  const kinds = new Map<string, Entry[]>();
  for (const entry of entries) {
    if (entry.multi === null) continue;
    const kind = kindOf(entry);
    const group = kinds.get(kind) ?? [];
    group.push(entry);
    kinds.set(kind, group);
  }
  const verdicts: MultiFullness[] = [];
  for (const [kind, group] of kinds) {
    for (const [index, entry] of group.entries()) {
      const multi = entry.multi;
      if (multi === null) continue;
      const most = multi.param === "key" ? MAX_ISSUE_PAGE_LIMIT : REFERENCE_TARGETS_MAX;
      const later = group.slice(index + 1);
      const laterChars = later.flatMap((one) => one.multi?.itemChars ?? []);
      const shortestLaterChars = laterChars.length === 0 ? null : Math.min(...laterChars);
      const full =
        shortestLaterChars === null
          ? null
          : multi.items.length >= most ||
            multi.queryChars + 1 + shortestLaterChars > QUERY_CHARS_MAX;
      verdicts.push({
        full,
        items: multi.items.length,
        kind,
        last: later.length === 0,
        queryChars: multi.queryChars,
        seq: entry.seq,
        shortestLaterChars,
        withinBounds: multi.items.length <= most && multi.queryChars <= QUERY_CHARS_MAX,
      });
    }
  }
  return verdicts;
}

export function holdingTexts(
  ledger: Ledger,
  texts: readonly string[]
): { readonly responses: number[]; readonly frames: number } {
  const holds = (text: string) => texts.some((one) => text.includes(one));
  return {
    frames: ledger.payloads.filter(holds).length,
    responses: [...ledger.bodies].filter(([, body]) => holds(body)).map(([seq]) => seq),
  };
}
