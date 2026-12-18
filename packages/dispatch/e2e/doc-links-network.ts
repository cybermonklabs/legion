/** What the driver of the check c-doc-links (`e2e/doc-links.e2e.ts`) reads of a page's requests:
 *  which reference reads each one carries, what it answered, and the routes that hold or fail
 *  them. This module holds no row.
 *
 *  A request reads references in one of two ways. A single read is one of the routes a drawn
 *  reference reads at `main`: a comment (`GET /api/v1/comments/{id}`), an ask
 *  (`GET /api/v1/asks/{id}`), an issue message (`GET /api/v1/issues/{key}/messages/{id}`), a
 *  question map (`GET /api/v1/references/questions`), an issue summary
 *  (`GET /api/v1/issues/{key}/summary`), a project document's summary
 *  (`GET /api/v1/projects/{key}/artifacts/{slug}/summary`), or a block's graph read
 *  (`GET /api/v1/references?to=<reference with #b->`). A request that reads several links names
 *  each of them in one repeated query parameter: the names read (`GET /api/v1/reference-targets`,
 *  `ref=<dispatch:// address>`), the read of several single reads
 *  (`GET /api/v1/reference-reads` or `/api/v2/reference-reads`, `read=<single GET path>`), or any
 *  other GET under `/api/` whose one parameter repeats with every value a `dispatch://` address or
 *  an `/api/` path, so a build that names its route otherwise is still read as one.
 *
 *  The graph read of the one link written with a shortened id (`prefix-graph`) is read but
 *  counts as no reference read, as the check says; the whole record's read that follows it is a
 *  comment read like any other.
 */

import { createHash } from "node:crypto";

import { REFERENCE_TARGETS_MAX } from "@legion/contracts/dispatch-api-constants";
import type { Page, Request, Route } from "@playwright/test";

import { isLiveSocket } from "./live-socket-watch";
import { type ApiRequests, watchApiRequests } from "./traffic";

export { REFERENCE_TARGETS_MAX };

/** The query-string bound of one request that reads several links, as the check states it:
 *  12,000 characters. The client keeps the same budget as `REFERENCE_TARGETS_MAX_QUERY_CHARS`
 *  (`web/src/api/client.ts`); this is the check's number, so a client that moved its own is held
 *  to the check's. */
export const QUERY_CHARS_MAX = 12_000;

/** The kind of reference one read is. */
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

/** One reference read: its kind, what it reads (`readKeys`), and the path or address it names. */
export interface Read {
  readonly family: ReadFamily;
  readonly key: string;
  readonly path: string;
}

/** The key of what a read reads, the same however the read is sent. */
export const readKeys = {
  ask: (id: string) => `ask:${id}`,
  block: (reference: string) => `block:${reference}`,
  comment: (id: string) => `comment:${id}`,
  document: (project: string, slug: string) => `document:${project}/${slug}`,
  map: (kind: string, id: string) => `map:${kind}:${id}`,
  message: (id: string) => `message:${id}`,
  summary: (key: string) => `summary:${key}`,
} as const;

const UUID = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const SINGLE_POSTS: readonly (readonly ["ask" | "comment" | "message", RegExp])[] = [
  ["comment", new RegExp(`^/api/v\\d+/comments/(${UUID})$`)],
  ["ask", new RegExp(`^/api/v\\d+/asks/(${UUID})$`)],
  ["message", new RegExp(`^/api/v\\d+/issues/[^/]+/messages/(${UUID})$`)],
];
const SUMMARY = /^\/api\/v\d+\/issues\/([^/]+)\/summary$/;
const DOCUMENT_SUMMARY = /^\/api\/v\d+\/projects\/([^/]+)\/artifacts\/([^/]+)\/summary$/;
const QUESTIONS = /^\/api\/v\d+\/references\/questions$/;
const GRAPH = /^\/api\/v\d+\/references$/;
const MULTI_ROUTE = /^\/api\/v\d+\/reference-(?:reads|targets)$/;
const NAMED_POST = new RegExp(`^dispatch://[^/]+/(ask|comment|message)/(${UUID})$`);
const NAMED_PROJECT_DOCUMENT = /^dispatch:\/\/([A-Z][A-Z0-9]*)\/artifact\/([^/#@]+)$/;
const NAMED_ISSUE = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/;

/** The reference read a single GET of `address` (a path, with its query) makes, or null for a
 *  request that reads no reference. `prefix` is the address of the link written with a shortened
 *  id, whose graph read is told apart. */
export function singleRead(address: string, prefix: string): Read | null {
  const url = new URL(address, "http://reads.invalid");
  const path = `${url.pathname}${url.search}`;
  const pathname = decodeURIComponent(url.pathname);
  for (const [family, pattern] of SINGLE_POSTS) {
    const id = pattern.exec(pathname)?.[1];
    if (id !== undefined) return { family, key: readKeys[family](id), path };
  }
  const issue = SUMMARY.exec(pathname)?.[1];
  if (issue !== undefined) return { family: "summary", key: readKeys.summary(issue), path };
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

/** The read the names read makes of one `dispatch://` address. */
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

/** A request that reads several links: the parameter that names them, each value, how many
 *  characters each writes into the query string (`<param>=<encoded>`), and the length of the
 *  query string the request sent, without its `?`. */
interface Multi {
  readonly param: string;
  readonly items: readonly string[];
  readonly itemChars: readonly number[];
  readonly queryChars: number;
}

/** What one request reads: the reads it carries, and the multi read it is, or null. */
interface Classified {
  readonly multi: Multi | null;
  readonly reads: readonly Read[];
}

/** The parameter `url` names several links by; undefined for a request that reads one at most. */
function multiParam(url: URL): string | undefined {
  const names = [...new Set(url.searchParams.keys())];
  const addresses = (name: string) =>
    url.searchParams
      .getAll(name)
      .every((value) => value.startsWith("/api/") || value.startsWith("dispatch://"));
  if (MULTI_ROUTE.test(url.pathname)) return names.find(addresses);
  return names.find((name) => url.searchParams.getAll(name).length > 1 && addresses(name));
}

/** What the request to `url` reads; see this module's head comment. */
export function classify(url: URL, prefix: string): Classified {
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

/** One member of a multi read's answer, where the answer is a page of `items`, each naming the
 *  read it answers and that read's status and body. */
interface BatchItem {
  readonly read: string | null;
  readonly status: number | null;
  readonly body: unknown;
}

/** The browser's own resource timing of a request, in milliseconds from its start: the network
 *  as the browser saw it, never the server's own time. */
interface BrowserTiming {
  readonly requestStartMs: number;
  readonly responseStartMs: number;
  readonly responseEndMs: number;
}

/** One request under `/api/` a page sent, and what it answered once it ended. */
export interface Entry {
  readonly seq: number;
  readonly context: string;
  /** This process's clock when the page sent it. */
  readonly sentAt: number;
  /** The browser's wall clock when it started the request, Playwright's
   *  `request.timing().startTime`, set once the request finishes; null before that or where it is
   *  unknown (`<= 0`). */
  browserSentAt: number | null;
  readonly method: string;
  /** Its path and query, as sent. */
  readonly path: string;
  readonly multi: Multi | null;
  readonly reads: readonly Read[];
  /** The User-Agent the server logged it under: the context's, or a tag routed onto it. */
  userAgent: string;
  outcome: "failed" | "ok" | "pending" | "refused";
  status: number | null;
  failure: string | null;
  endedAt: number | null;
  /** The answer's body as the page read it, decoded. */
  bodyBytes: number | null;
  bodySha256: string | null;
  /** The answer's body and headers on the wire, as Chromium counted them. */
  wireBodyBytes: number | null;
  wireHeaderBytes: number | null;
  browserTiming: BrowserTiming | null;
  /** The answer's headers that say its size, its encoding and any timing the server gave. */
  headers: Readonly<Record<string, string>> | null;
  items: readonly BatchItem[] | null;
}

/** One frame of a live socket (`/ws/live`) a page received, or the socket's close. */
interface LiveFrame {
  readonly at: number;
  readonly socket: number;
  readonly type: string;
  /** An `events_start` frame's `replay_complete`; null for every other frame. */
  readonly replayComplete: boolean | null;
}

/** Every request under `/api/` and every live frame one page saw, with each answer's body. */
export interface Ledger {
  readonly entries: readonly Entry[];
  readonly frames: readonly LiveFrame[];
  /** Each answer's body, by its entry's `seq`, and each live frame's text, for the text scan. */
  readonly bodies: ReadonlyMap<number, string>;
  readonly payloads: readonly string[];
  /** Whether the page is quiet (`e2e/traffic.ts`). */
  readonly traffic: ApiRequests;
  /** Notes that `request` reaches the server under `userAgent`. */
  tag(request: Request, userAgent: string): void;
  /** Waits until every answer that has ended has been read. */
  finished(): Promise<void>;
}

/** The headers an entry keeps of its answer. */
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

/** The members of a multi read's answer, or null for an answer that is no page of items. */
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

/** Reads what `request` answered into `entry`, and its body into `bodies`. */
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

/** Starts recording `page`'s requests under `/api/` and its live frames, as `context`. */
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

/** Sends every request of `page` that reads several links under a User-Agent of its own,
 *  `<agent>/multi-<n>`, so the server's access log line of each (message `dispatch: request`, its
 *  `user_agent`, `elapsed_ms`, `db_ms`, `db_wait_ms` and `bytes`) is found whatever order the
 *  server answers them in. Nothing else of the request changes. */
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

/** Requests of a page held unanswered until `release`. */
interface Hold {
  /** The requests held, in the order they were sent; none is answered before `release`. */
  readonly held: readonly Route[];
  /** Lets every held request through, and every later one. */
  release(): Promise<void>;
}

/** Holds every request of `page` that `holds` names, from now until `release`. */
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
      // A held request the page gave up on meanwhile has no request left to send on.
      await Promise.all(held.map((route) => route.continue().catch(() => undefined)));
    },
  };
}

/** Fails every request of `page` that `fails` names, as a network failure, until the answer is
 *  called. */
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

/** One request of a page that reads several links, held to the check's bounds. Every one, the
 *  last and an only one included, must keep both bounds itself (`withinBounds`): at most
 *  `REFERENCE_TARGETS_MAX` references and at most `QUERY_CHARS_MAX` characters of query string.
 *  Every one but the last of its kind must also be full: no item that any later request of its
 *  kind reads would fit in it, because it already holds `REFERENCE_TARGETS_MAX` references or the
 *  shortest of all those later items, after its `&`, would pass `QUERY_CHARS_MAX` characters.
 *  Every later item counts, the whole record read after the shortened id's graph read and the
 *  asks and question maps of the ask blocks' `#id`s among them. A kind is the route the request
 *  is sent to, whatever it reads, so no partial request is a kind of its own. */
export interface MultiFullness {
  readonly seq: number;
  readonly kind: string;
  readonly items: number;
  readonly queryChars: number;
  readonly withinBounds: boolean;
  readonly last: boolean;
  /** The fewest characters any item of any later request of its kind writes; null for the last. */
  readonly shortestLaterChars: number | null;
  /** Null for the last request of its kind. */
  readonly full: boolean | null;
}

/** The kind of a request that reads several links: its route. */
function kindOf(entry: Entry): string {
  return entry.path.split("?")[0] ?? "";
}

/** The bounds and the fullness of each multi read of `entries`, grouped by kind in the order they
 *  were sent. */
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
      const later = group.slice(index + 1);
      const laterChars = later.flatMap((one) => one.multi?.itemChars ?? []);
      const shortestLaterChars = laterChars.length === 0 ? null : Math.min(...laterChars);
      const full =
        shortestLaterChars === null
          ? null
          : multi.items.length >= REFERENCE_TARGETS_MAX ||
            multi.queryChars + 1 + shortestLaterChars > QUERY_CHARS_MAX;
      verdicts.push({
        full,
        items: multi.items.length,
        kind,
        last: later.length === 0,
        queryChars: multi.queryChars,
        seq: entry.seq,
        shortestLaterChars,
        withinBounds:
          multi.items.length <= REFERENCE_TARGETS_MAX && multi.queryChars <= QUERY_CHARS_MAX,
      });
    }
  }
  return verdicts;
}

/** The `seq` of each answer of `ledger` that holds any of `texts`, and how many live frames do. */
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
