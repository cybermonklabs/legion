import { setTimeout as sleep } from "node:timers/promises";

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
  { method: "PUT", path: /^\/api\/v2\/issues\/[^/]+\/runs\/[^/]+\/reports$/ },
  { method: "POST", path: /^\/api\/v2\/session-moves$/ },
  { method: "POST", path: /^\/api\/v2\/rum\/forward$/ },
];

export const REPLAYED_ROUTES = /\/(api\/v1\/|api\/v2\/|api\/github\/|auth\/whoami)/;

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
export async function captureReads(
  page: Pick<Page, "route">,
  { longestMs = LONGEST_SETTLE_MS, quietMs = QUIET_MS } = {}
): Promise<CapturedReads> {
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
  return { har, settled };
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

export function written(har: Har): string {
  return `${JSON.stringify(har, null, 2)}\n`;
}
