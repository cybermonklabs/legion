import { REFERENCE_TARGETS_MAX } from "@legion/contracts/dispatch-api-constants";
import type { Page, Route } from "@playwright/test";

import type { SentRequest } from "./known-misses";
import { type Har, type HarEntry, type HarHeader, REPLAYED_ROUTES } from "./recording";

export const READS_ROUTE = "/api/v1/reference-reads";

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

function fulfil(
  route: Route,
  { body, headers, status }: Omit<ReplayedAnswer, "body"> & { readonly body: Buffer | string }
): Promise<void> {
  return route.fulfill({
    body,
    headers: Object.fromEntries(headers.map(({ name, value }) => [name, value])),
    status,
  });
}

export async function answerFromRecording(
  page: Pick<Page, "route" | "routeFromHAR">,
  file: string,
  recorded: Har
): Promise<readonly SentRequest[]> {
  const unanswered: SentRequest[] = [];
  const refuse = (route: Route) => {
    const request = route.request();
    unanswered.push({
      body: request.postDataBuffer(),
      method: request.method(),
      url: request.url(),
    });
    return route.abort();
  };
  await page.route(REPLAYED_ROUTES, (route) => {
    const request = route.request();
    const alone = readAloneFromItsBatch(recorded, request.method(), request.url());
    return alone === undefined ? refuse(route) : fulfil(route, alone);
  });
  await page.routeFromHAR(file, { notFound: "fallback", update: false, url: REPLAYED_ROUTES });
  await page.route(
    (url) => url.pathname === READS_ROUTE,
    (route) => {
      const request = route.request();
      const answer = readsBatchedAnotherWay(recorded, request.method(), request.url());
      return answer === undefined ? route.fallback() : fulfil(route, answer);
    }
  );
  await page.route(REPLAYED_ROUTES, (route) => {
    const request = route.request();
    const method = request.method();
    if (method === "GET") return route.fallback();
    const answer = recordedWrite(recorded, method, request.url(), request.postDataBuffer());
    return answer === undefined ? refuse(route) : fulfil(route, answer);
  });
  return unanswered;
}
