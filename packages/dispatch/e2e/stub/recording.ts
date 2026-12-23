import { REFERENCE_TARGETS_MAX } from "@legion/contracts/dispatch-api-constants";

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
    postData?: { mimeType?: string; text?: string };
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

export function refuseACredential(har: Har): void {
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
  }
}

const uuidPattern = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi;

export function statusesByRoute(har: Har): Map<string, string> {
  const statuses = new Map<string, Set<number>>();
  for (const entry of har.log.entries) {
    if (entry.response.status <= 0) continue;
    const route = new URL(entry.request.url).pathname.replace(uuidPattern, "<uuid>");
    const asked = `${entry.request.method} ${route}`;
    const answered = statuses.get(asked) ?? new Set<number>();
    answered.add(entry.response.status);
    statuses.set(asked, answered);
  }
  const byRoute = new Map<string, string>();
  for (const [asked, answered] of statuses) {
    byRoute.set(asked, [...answered].sort().join(", "));
  }
  return byRoute;
}

export function statusDrift(committed: Har, fresh: Har): string[] {
  const before = statusesByRoute(committed);
  const after = statusesByRoute(fresh);
  const moved: string[] = [];
  for (const [asked, answered] of before) {
    const now = after.get(asked);
    if (now !== undefined && now !== answered) {
      moved.push(`${asked}: the recording holds ${answered}, the server now answers ${now}`);
    }
  }
  return moved.sort();
}

export function retargeted(text: string, origin: string): string {
  return text.replaceAll(recordedOrigin, origin);
}

export const READS_ROUTE = "/api/v1/reference-reads";

export function readsBatchedAnotherWay(
  har: Har,
  method: string,
  url: string
): { readonly body: string; readonly headers: HarHeader[]; readonly status: number } | undefined {
  const asked = new URL(url);
  if (method !== "GET" || asked.pathname !== READS_ROUTE) return undefined;
  if ([...asked.searchParams.keys()].some((name) => name !== "read")) return undefined;
  const reads = asked.searchParams.getAll("read");
  if (reads.length === 0 || new Set(reads).size !== reads.length) return undefined;
  if (reads.length > REFERENCE_TARGETS_MAX) return undefined;
  const answered = new Map<string, Set<string>>();
  let page: { readonly entry: HarEntry; readonly limit: unknown } | undefined;
  for (const entry of har.log.entries) {
    const address = new URL(entry.request.url);
    if (entry.request.method !== "GET" || address.origin !== asked.origin) continue;
    if (address.pathname !== READS_ROUTE) continue;
    if ([...address.searchParams.keys()].some((name) => name !== "read")) continue;
    const held = address.searchParams.getAll("read");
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
    headers: page.entry.response.headers.filter(
      ({ name }) => !["content-encoding", "content-length"].includes(name.toLowerCase())
    ),
    status: page.entry.response.status,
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
