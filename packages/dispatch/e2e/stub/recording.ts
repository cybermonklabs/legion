import { setTimeout as sleep } from "node:timers/promises";

import { REFERENCE_TARGETS_MAX } from "@legion/contracts/dispatch-api-constants";
import type { Page, Request } from "@playwright/test";

import { recordedOrigin } from "./origin";

export interface HarHeader {
  name: string;
  value: string;
}

export interface HarEntry {
  request: {
    method: string;
    url: string;
    headers: HarHeader[];
    postData?: { encoding?: string; mimeType?: string; text?: string };
    [key: string]: unknown;
  };
  response: {
    status: number;
    headers: HarHeader[];
    content: { mimeType?: string; size?: number; text?: string; [key: string]: unknown };
    [key: string]: unknown;
  };
  [key: string]: unknown;
}

export interface Har {
  log: {
    entries: HarEntry[];
    pages?: unknown[];
    creator?: unknown;
    browser?: unknown;
    [key: string]: unknown;
  };
}

const erasedEntryFields = [
  "_frameref",
  "_monotonicTime",
  "_securityDetails",
  "_serverPort",
  "cache",
  "connection",
  "pageref",
  "serverIPAddress",
  "startedDateTime",
  "time",
  "timings",
] as const;

const erasedMessageFields = ["bodySize", "cookies", "headersSize"] as const;

const erasedHeaders: Record<string, true> = {
  authorization: true,
  "content-encoding": true,
  "content-length": true,
  cookie: true,
  date: true,
  "dispatch-web-browser": true,
  "dispatch-web-tab": true,
  host: true,
  origin: true,
  "idempotency-key": true,
  "if-none-match": true,
  referer: true,
  "sec-ch-ua": true,
  "sec-ch-ua-mobile": true,
  "sec-ch-ua-platform": true,
  "set-cookie": true,
  "transfer-encoding": true,
  "user-agent": true,
};

const secretHeaders: Record<string, true> = {
  authorization: true,
  cookie: true,
  "idempotency-key": true,
  "set-cookie": true,
};

const SECRET_WRITES: readonly { readonly method: string; readonly path: RegExp }[] = [
  { method: "POST", path: /^\/api\/v[12]\/me\/agent-tokens$/ },
  { method: "POST", path: /^\/api\/v[12]\/me\/push-subscriptions$/ },
  { method: "POST", path: /^\/api\/v1\/credential-requests\/machine-lookup$/ },
  { method: "POST", path: /^\/api\/v1\/credential-requests\/[^/]+\/(approve|deny)$/ },
  { method: "POST", path: /^\/api\/v2\/machine-login-lookups$/ },
  { method: "PUT", path: /^\/api\/v2\/credential-requests\/[^/]+\/state$/ },
  { method: "POST", path: /^\/api\/internal\/issues\/[^/]+\/runs\/[^/]+\/reports$/ },
  { method: "PUT", path: /^\/api\/v2\/issues\/[^/]+\/runs\/[^/]+\/reports$/ },
  { method: "POST", path: /^\/api\/v2\/session-moves$/ },
  { method: "POST", path: /^\/api\/(v2|internal)\/rum\/forward$/ },
];

export const REPLAYED_ROOTS = [
  "/api/v1/",
  "/api/v2/",
  "/api/internal/",
  "/api/github/",
  "/auth/whoami",
] as const;

export const REPLAYED_ROUTES = new RegExp(REPLAYED_ROOTS.join("|"));

export const FETCHED_ROUTES = REPLAYED_ROOTS.map((root) => `*${root}*`);

function decodedPath(url: string): string | undefined {
  try {
    return new URL(url).pathname
      .split("/")
      .map((segment) => decodeURIComponent(segment).replaceAll("/", "%2F"))
      .join("/");
  } catch {
    return undefined;
  }
}

export function capturable(method: string, url: string): boolean {
  const path = decodedPath(url);
  if (path === undefined) return false;
  return !SECRET_WRITES.some((secret) => secret.method === method && secret.path.test(path));
}

const TEXTUAL = /json|text|javascript|xml/;

function harContent(body: Buffer, mimeType: string) {
  return TEXTUAL.test(mimeType)
    ? { mimeType, size: body.length, text: body.toString("utf8") }
    : { encoding: "base64", mimeType, size: body.length, text: body.toString("base64") };
}

const QUIET_MS = 1_500;
const LONGEST_SETTLE_MS = 15_000;
const SETTLE_READ_MS = 50;

const named = (request: Request) => `${request.method()} ${request.url()}`;

export interface CapturedReads {
  readonly har: Har;
  capture(page: Pick<Page, "route">): Promise<void>;
  settled(): Promise<void>;
}

/**
 * Records a row's answers while it runs against the real harness. A request `capturable` takes is
 * sent on, its answer kept in memory, and the page answered with it; every other request goes to
 * the server and is kept nowhere, so a write that carries a secret reaches no file, raw or
 * written. Playwright's own HAR recording filters on the URL alone and writes each request it
 * takes to a raw file before `normalise` reads it. `settled` waits for the requests a row leaves
 * out as it ends, such as the reads of the page its last click opened: a replay makes them too.
 */
export function capturedReads({
  longestMs = LONGEST_SETTLE_MS,
  quietMs = QUIET_MS,
} = {}): CapturedReads {
  const har: Har = { log: { entries: [], version: "1.2" } };
  const unanswered = new Set<Request>();
  const lost: string[] = [];
  let changedAt = performance.now();
  const settled = async () => {
    const end = performance.now() + longestMs;
    for (;;) {
      const now = performance.now();
      const ended = now >= end;
      if (unanswered.size === 0 && (ended || now >= changedAt + quietMs)) break;
      if (ended) {
        const late = [...unanswered].map(named).join(", ");
        throw new Error(`no answer ${longestMs} ms after the row's end: ${late}`);
      }
      await sleep(Math.min(SETTLE_READ_MS, end - now));
    }
    if (lost.length > 0) throw new Error(`the server never answered: ${lost.join(", ")}`);
  };
  const capture = async (page: Pick<Page, "route">) => {
    await page.route(REPLAYED_ROUTES, async (route) => {
      const request = route.request();
      if (!capturable(request.method(), request.url())) {
        return route.continue().catch(() => undefined);
      }
      unanswered.add(request);
      changedAt = performance.now();
      let kept = false;
      try {
        const response = await route.fetch();
        const body = await response.body();
        const posted = request.postDataBuffer();
        const postType = (await request.headerValue("content-type")) ?? "";
        har.log.entries.push({
          request: {
            headers: await request.headersArray(),
            method: request.method(),
            url: request.url(),
            ...(posted === null ? {} : { postData: harContent(posted, postType) }),
          },
          response: {
            content: harContent(body, response.headers()["content-type"] ?? ""),
            headers: response.headersArray(),
            status: response.status(),
            statusText: response.statusText(),
          },
        });
        kept = true;
        await route.fulfill({ body, response });
      } catch {
        if (!kept) lost.push(named(request));
        await route.abort().catch(() => undefined);
      } finally {
        unanswered.delete(request);
        changedAt = performance.now();
      }
    });
  };
  return { har, capture, settled };
}

function withoutFields<T extends Record<string, unknown>>(
  value: T,
  fields: readonly string[]
): Record<string, unknown> {
  const kept: Record<string, unknown> = {};
  for (const [key, held] of Object.entries(value)) {
    if (!fields.includes(key)) kept[key] = held;
  }
  return kept;
}

export function bodyUnread({ response }: HarEntry): boolean {
  return response.status > 0 && response.content.size === -1 && response.content.text === undefined;
}
export function normalise(har: Har, from: string): Har {
  const entries = har.log.entries.map((entry, index) => ({ entry, index }));
  entries.sort((a, b) => {
    const method = a.entry.request.method.localeCompare(b.entry.request.method);
    if (method !== 0) return method;
    const url = a.entry.request.url.localeCompare(b.entry.request.url);
    if (url !== 0) return url;
    return a.index - b.index;
  });
  const normalised: Har = {
    log: {
      ...withoutFields(har.log, ["browser", "creator", "pages"]),
      entries: entries.map(({ entry }) => {
        const kept = withoutFields(entry, [...erasedEntryFields]) as unknown as HarEntry;
        return {
          ...kept,
          request: {
            ...(withoutFields(entry.request, [...erasedMessageFields]) as HarEntry["request"]),
            headers: entry.request.headers.filter(
              (header) => erasedHeaders[header.name.toLowerCase()] !== true
            ),
            url: entry.request.url.startsWith(from)
              ? `${recordedOrigin}${entry.request.url.slice(from.length)}`
              : entry.request.url,
          },
          response: {
            ...(withoutFields(entry.response, [...erasedMessageFields]) as HarEntry["response"]),
            headers: entry.response.headers.filter(
              (header) => erasedHeaders[header.name.toLowerCase()] !== true
            ),
          },
        };
      }),
    },
  };
  const keyOf = ({ request }: HarEntry) =>
    JSON.stringify([
      request.method,
      request.url,
      request.postData?.text ?? "",
      request.headers.map(({ name, value }) => `${name.toLowerCase()}: ${value}`).sort(),
    ]);
  const rank = (entry: HarEntry) => (entry.response.status <= 0 ? 0 : bodyUnread(entry) ? 1 : 2);
  const kept = new Map<string, HarEntry>();
  for (const entry of normalised.log.entries) {
    const key = keyOf(entry);
    const held = kept.get(key);
    if (held === undefined || rank(entry) > rank(held)) kept.set(key, entry);
  }
  normalised.log.entries = normalised.log.entries.filter(
    (entry) => kept.get(keyOf(entry)) === entry
  );
  refuseACredential(normalised);
  return normalised;
}

function refuseACredential(har: Har): void {
  for (const entry of har.log.entries) {
    for (const held of [entry.request, entry.response]) {
      const cookies = held.cookies;
      if (Array.isArray(cookies) && cookies.length > 0) {
        throw new Error(
          `This recording still carries a cookies array on ${entry.request.method} ` +
            `${entry.request.url}. A recording is committed to a public repository, so the ` +
            "normaliser erases every credential as it writes one; this one was not written " +
            "through e2e/stub/recording.ts's `normalise`."
        );
      }
    }
    for (const headers of [entry.request.headers, entry.response.headers]) {
      for (const header of headers) {
        if (secretHeaders[header.name.toLowerCase()] === true) {
          throw new Error(
            `This recording still carries the header ${header.name} on ` +
              `${entry.request.method} ${entry.request.url}. A recording is committed to a ` +
              "public repository, so the normaliser erases every credential as it writes one; " +
              "this one was not written through e2e/stub/recording.ts's `normalise`."
          );
        }
      }
    }
    if (!capturable(entry.request.method, entry.request.url)) {
      const { pathname } = new URL(entry.request.url);
      throw new Error(
        `This recording holds ${entry.request.method} ${pathname}, whose request or answer ` +
          "carries a secret in plaintext. A recording is committed to a public repository, so " +
          "the normaliser refuses it: keep the row that sends it on the real stack."
      );
    }
  }
}

export function retargeted(text: string, origin: string): Har {
  const har = JSON.parse(text) as Har;
  for (const { request } of har.log.entries) {
    if (!request.url.startsWith(recordedOrigin)) continue;
    const suffix = request.url.slice(recordedOrigin.length);
    if (suffix === "" || /^[/?#]/.test(suffix)) request.url = `${origin}${suffix}`;
  }
  return har;
}

export const READS_ROUTE = "/api/v2/reference-reads";

export interface ReplayedAnswer {
  readonly body: string;
  readonly headers: readonly HarHeader[];
  readonly status: number;
}

export function readsBatchedAnotherWay(
  har: Har,
  method: string,
  url: string
): ReplayedAnswer | undefined {
  const asked = new URL(url);
  if (method !== "GET" || asked.pathname !== READS_ROUTE) return undefined;
  if ([...asked.searchParams.keys()].some((name) => name !== "read")) return undefined;
  const reads = asked.searchParams.getAll("read");
  if (reads.length === 0 || new Set(reads).size !== reads.length) return undefined;
  if (reads.length > REFERENCE_TARGETS_MAX) return undefined;
  const answered = new Map<string, Set<string>>();
  let page: { readonly entry: HarEntry; readonly limit: unknown } | undefined;
  for (const { entry, held, readsOnly } of batchedReads(har, asked.origin)) {
    if (!readsOnly) continue;
    if (held.join("\n") === reads.join("\n")) return undefined;
    const answer = wholeReadsPage(entry, held);
    if (answer === undefined) continue;
    page ??= { entry, limit: answer.limit };
    for (const member of answer.items) {
      const read = String(member.read);
      answered.set(read, (answered.get(read) ?? new Set()).add(JSON.stringify(member)));
    }
  }
  if (page === undefined) return undefined;
  const items = reads.map((read) => answered.get(read));
  if (items.some((members) => members?.size !== 1)) return undefined;
  return {
    body: JSON.stringify({
      items: items.map((members) => JSON.parse([...(members ?? [])][0] ?? "null")),
      limit: page.limit,
      offset: 0,
      total: reads.length,
    }),
    headers: headersWithout(page.entry, ["content-encoding", "content-length"]),
    status: page.entry.response.status,
  };
}

export function readAloneFromItsBatch(
  har: Har,
  method: string,
  url: string
): ReplayedAnswer | undefined {
  if (method !== "GET") return undefined;
  const asked = new URL(url);
  asked.hash = "";
  const read = asked.href.slice(asked.origin.length);
  const answers = new Map<string, HarEntry>();
  for (const { entry, held, readsOnly } of batchedReads(har, asked.origin)) {
    if (!held.includes(read)) continue;
    const page = readsOnly ? wholeReadsPage(entry, held) : undefined;
    const inOrder = page?.items.every((item, index) => item.read === held[index]);
    const member = inOrder ? page?.items[held.indexOf(read)] : undefined;
    if (member?.status !== 200 || !("body" in member)) return undefined;
    answers.set(JSON.stringify(member.body), entry);
  }
  const [answer, ...others] = answers;
  if (answer === undefined || others.length > 0) return undefined;
  const [body, entry] = answer;
  return {
    body,
    headers: headersWithout(entry, ["content-encoding", "content-length", "link"]),
    status: 200,
  };
}

interface BatchedReads {
  readonly entry: HarEntry;
  readonly held: string[];
  readonly readsOnly: boolean;
}

function* batchedReads(har: Har, origin: string): Generator<BatchedReads> {
  for (const entry of har.log.entries) {
    const address = new URL(entry.request.url);
    if (entry.request.method !== "GET" || address.origin !== origin) continue;
    if (address.pathname !== READS_ROUTE) continue;
    const readsOnly = [...address.searchParams.keys()].every((name) => name === "read");
    yield { entry, held: address.searchParams.getAll("read"), readsOnly };
  }
}

function headersWithout(entry: HarEntry, names: readonly string[]): HarHeader[] {
  return entry.response.headers.filter(({ name }) => !names.includes(name.toLowerCase()));
}

function bytesOf(content: { readonly encoding?: unknown; readonly text?: string } | undefined) {
  return Buffer.from(content?.text ?? "", content?.encoding === "base64" ? "base64" : "utf8");
}

export function recordedWrite(
  har: Har,
  method: string,
  url: string,
  body: Buffer | null
): { readonly body: Buffer; readonly headers: HarHeader[]; readonly status: number } | undefined {
  const sent = body ?? Buffer.alloc(0);
  const entry = har.log.entries.find(
    ({ request }) =>
      request.method === method && request.url === url && bytesOf(request.postData).equals(sent)
  );
  if (entry === undefined) return undefined;
  return {
    body: bytesOf(entry.response.content),
    headers: entry.response.headers.filter(
      ({ name }) => !["content-encoding", "content-length"].includes(name.toLowerCase())
    ),
    status: entry.response.status,
  };
}

function wholeReadsPage(
  entry: HarEntry,
  reads: readonly string[]
): { readonly items: readonly Record<string, unknown>[]; readonly limit: unknown } | undefined {
  if (entry.response.status !== 200 || new Set(reads).size !== reads.length) return undefined;
  const { content } = entry.response;
  if (content.text === undefined || content.text === "") return undefined;
  const text =
    content.encoding === "base64"
      ? Buffer.from(content.text, "base64").toString("utf8")
      : content.text;
  let answer: unknown;
  try {
    answer = JSON.parse(text);
  } catch {
    return undefined;
  }
  if (answer === null || typeof answer !== "object" || !("items" in answer)) return undefined;
  if (!Array.isArray(answer.items) || answer.items.length !== reads.length) return undefined;
  const items = answer.items.filter(
    (member: unknown): member is Record<string, unknown> =>
      member !== null && typeof member === "object" && "read" in member
  );
  if (items.map((member) => String(member.read)).join("\n") !== reads.join("\n")) return undefined;
  return { items, limit: "limit" in answer ? answer.limit : undefined };
}

export function written(har: Har): string {
  return `${JSON.stringify(har, null, 2)}\n`;
}
