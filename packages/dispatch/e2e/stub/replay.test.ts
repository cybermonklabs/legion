import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { chromium, type Page } from "@playwright/test";

import { type HarLookup, harLookup, type LookedUp } from "./har-lookup";
import { HELD_WRITE, HELD_WRITES, holdReadMarks, holdsInTheReplay } from "./held-writes";
import {
  type Har,
  type HarEntry,
  type HarHeader,
  READS_ROUTE,
  REPLAYED_ROUTES,
  type ReplayedAnswer,
  readAloneFromItsBatch,
  readsBatchedAnotherWay,
  recordable,
  recordedWrite,
} from "./recording";
import { recordingsDirectory, recordingsUnder } from "./recordings";
import {
  BUILD_POLL,
  buildPoll,
  FETCHED_ROUTES,
  type Fulfilment,
  fetchFulfilment,
  type Replay,
  type Replayed,
  replayByFetch,
  replayByRoute,
  replayedAnswer,
} from "./replay";

interface PlaywrightLookup {
  readonly action: string;
  readonly body?: Buffer;
  readonly headers?: readonly HarHeader[];
  readonly message?: string;
  readonly redirectURL?: string;
  readonly status?: number;
}

interface PlaywrightLocalUtils {
  harClose(params: { harId: string }): Promise<void>;
  harLookup(params: LookedUp & { harId: string }): Promise<PlaywrightLookup>;
  harOpen(params: { file: string }): Promise<{ error?: string; harId?: string }>;
}

function field(holder: unknown, name: string): unknown {
  return holder !== null && typeof holder === "object" ? Reflect.get(holder, name) : undefined;
}

function playwrightLocalUtils(): PlaywrightLocalUtils {
  const connection = field(field(chromium, "_playwright"), "_connection");
  const localUtils = field(connection, "localUtils");
  const held: unknown = typeof localUtils === "function" ? localUtils.call(connection) : undefined;
  for (const method of ["harOpen", "harLookup", "harClose"]) {
    if (typeof field(held, method) !== "function") {
      throw new Error(
        `@playwright/test's chromium._playwright._connection.localUtils() has no ${method}, ` +
          "so this test cannot ask Playwright's own routeFromHAR lookup: find where this " +
          "Playwright version keeps harOpen, harLookup and harClose."
      );
    }
  }
  const utils = held as PlaywrightLocalUtils;
  return utils;
}

function playwrightUrlMatches(): (url: string, match: unknown) => boolean {
  const playwright = createRequire(createRequire(import.meta.url).resolve("@playwright/test"));
  const core: unknown = createRequire(playwright.resolve("playwright/package.json"))(
    "playwright-core/lib/coreBundle"
  );
  const iso = field(core, "iso");
  const urlMatches = field(iso, "urlMatches");
  if (typeof urlMatches !== "function") {
    throw new Error("playwright-core/lib/coreBundle has no iso.urlMatches to match a route by");
  }
  return (url, match) => Boolean(urlMatches.call(iso, undefined, url, match));
}

const localUtils = playwrightLocalUtils();

const urlMatches = playwrightUrlMatches();

async function openInPlaywright(file: string): Promise<string> {
  const opened = await localUtils.harOpen({ file });
  if (opened.harId === undefined)
    throw new Error(`Playwright could not open ${file}: ${opened.error}`);
  return opened.harId;
}

const ENTRY = "/assets/index-replayed.js";

type Outcome =
  | { readonly kind: "continue" | "hang" | "network" | "refuse" }
  | { readonly kind: "fulfil"; readonly fulfilment: Fulfilment }
  | { readonly kind: "redirect"; readonly url: string };

class TodaysRoute {
  outcome: Outcome | undefined;
  abort() {
    this.outcome = { kind: "refuse" };
  }
  continue() {
    this.outcome = { kind: "continue" };
  }
  fallback() {}
  fulfill(fulfilment: Fulfilment) {
    this.outcome = { fulfilment, kind: "fulfil" };
  }
  hang() {
    this.outcome = { kind: "hang" };
  }
  redirect(url: string) {
    this.outcome = { kind: "redirect", url };
  }
}

function todaysAnswer(har: Har, request: LookedUp, recorded: PlaywrightLookup): Outcome {
  const { method, url } = request;
  const routes: { handle: (route: TodaysRoute) => void; match: unknown }[] = [];
  const route = (match: unknown, handle: (route: TodaysRoute) => void) =>
    routes.unshift({ handle, match });
  const fulfil = (routed: TodaysRoute, { body, headers, status }: ReplayedAnswer) =>
    routed.fulfill({
      body,
      headers: Object.fromEntries(headers.map(({ name, value }) => [name, value])),
      status,
    });
  route(REPLAYED_ROUTES, (routed) => {
    if (!recordable(method, url)) return routed.continue();
    const alone = readAloneFromItsBatch(har, method, url);
    if (alone !== undefined) return fulfil(routed, alone);
    return routed.abort();
  });
  route(REPLAYED_ROUTES, (routed) => {
    if (recorded.action === "redirect") return routed.redirect(recorded.redirectURL ?? "");
    if (recorded.action === "fulfill") {
      if (recorded.status === -1) return routed.hang();
      const transformedHeaders = (recorded.headers ?? []).reduce<Record<string, string>>(
        (headersMap, { name, value }) => {
          if (name.toLowerCase() !== "set-cookie") headersMap[name] = value;
          else if (!headersMap["set-cookie"]) headersMap["set-cookie"] = value;
          else headersMap["set-cookie"] += `\n${value}`;
          return headersMap;
        },
        {}
      );
      return routed.fulfill({
        body: recorded.body ?? Buffer.alloc(0),
        headers: transformedHeaders,
        status: recorded.status,
      });
    }
    return routed.fallback();
  });
  route("**/api/v1/dashboard/builds", (routed) =>
    routed.fulfill({
      body: JSON.stringify({ live: [ENTRY], serving: ENTRY }),
      contentType: "application/json",
    })
  );
  route(
    (asked: URL) => asked.pathname === READS_ROUTE,
    (routed) => {
      const answer = readsBatchedAnotherWay(har, method, url);
      return answer === undefined ? routed.fallback() : fulfil(routed, answer);
    }
  );
  route(REPLAYED_ROUTES, (routed) => {
    if (method === "GET" || method === "POST" || !recordable(method, url)) {
      return routed.fallback();
    }
    const answer = recordedWrite(har, method, url, request.postData ?? null);
    if (answer === undefined) return routed.abort();
    return routed.fulfill({
      body: answer.body,
      headers: Object.fromEntries(answer.headers.map(({ name, value }) => [name, value])),
      status: answer.status,
    });
  });
  for (const { handle, match } of routes) {
    if (!urlMatches(url, match)) continue;
    const routed = new TodaysRoute();
    handle(routed);
    if (routed.outcome !== undefined) return routed.outcome;
  }
  return { kind: "network" };
}

function outcomeOf(answer: Replayed): Outcome {
  switch (answer.kind) {
    case "build-poll":
      return { fulfilment: buildPoll(ENTRY), kind: "fulfil" };
    case "fulfil":
      return { fulfilment: answer.fulfilment, kind: "fulfil" };
    case "redirect":
      return { kind: "redirect", url: answer.url };
    default:
      return { kind: answer.kind };
  }
}

function portedAnswer(har: Har, request: LookedUp): Outcome {
  if (!REPLAYED_ROUTES.test(request.url)) return { kind: "network" };
  return outcomeOf(replayedAnswer(har, request));
}

function shapeOfOutcome(outcome: Outcome): unknown {
  if (outcome.kind !== "fulfil") return outcome;
  const { body, contentType, headers, status } = outcome.fulfilment;
  return {
    body: Buffer.from(body).toString("base64"),
    contentType,
    headers: Object.entries(headers ?? {}),
    kind: "fulfil",
    status,
  };
}

function shapeOfLookup(found: HarLookup | PlaywrightLookup): unknown {
  switch (found.action) {
    case "fulfill":
      return {
        action: found.action,
        body: Buffer.from(found.body ?? Buffer.alloc(0)).toString("base64"),
        headers: (found.headers ?? []).map(({ name, value }) => ({ name, value })),
        status: found.status,
      };
    case "redirect":
      return { action: found.action, redirectURL: found.redirectURL };
    case "error":
      return { action: found.action, message: found.message };
    default:
      return { action: found.action };
  }
}

function named(request: LookedUp): string {
  const headers = request.headers.map(({ name, value }) => `${name}: ${value}`).join("; ");
  const body = request.postData === undefined ? "no body" : `body ${request.postData.toString()}`;
  const navigation = request.isNavigationRequest ? ", a navigation" : "";
  return `${request.method} ${request.url} (${body}${navigation}; headers ${headers})`;
}

function bodyOf(entry: HarEntry): Buffer | undefined {
  const { postData } = entry.request;
  if (postData === undefined) return undefined;
  return Buffer.from(postData.text ?? "", postData.encoding === "base64" ? "base64" : "utf-8");
}

function readsAt(origin: string, reads: readonly string[]): string {
  return `${origin}${READS_ROUTE}?${new URLSearchParams(reads.map((read) => ["read", read]))}`;
}

function requestsTo(har: Har): LookedUp[] {
  const requests: LookedUp[] = [];
  for (const entry of har.log.entries) {
    const recorded: LookedUp = {
      headers: entry.request.headers,
      isNavigationRequest: false,
      method: entry.request.method,
      postData: bodyOf(entry),
      url: entry.request.url,
    };
    const address = new URL(recorded.url);
    address.searchParams.append("unrecorded", "1");
    requests.push(
      recorded,
      { ...recorded, isNavigationRequest: true },
      { ...recorded, headers: [] },
      { ...recorded, postData: undefined },
      { ...recorded, postData: Buffer.from("a body no recording holds") },
      { ...recorded, url: address.href },
      { ...recorded, method: recorded.method === "GET" ? "PUT" : "GET" },
      { ...recorded, method: "DELETE" }
    );
    const asked = new URL(recorded.url);
    if (asked.pathname !== READS_ROUTE) continue;
    const reads = asked.searchParams.getAll("read");
    for (const read of reads) requests.push({ ...recorded, url: `${asked.origin}${read}` });
    requests.push(
      { ...recorded, url: readsAt(asked.origin, [...reads].reverse()) },
      { ...recorded, url: readsAt(asked.origin, reads.slice(1)) },
      { ...recorded, url: readsAt(asked.origin, [...reads, ...reads.slice(0, 1)]) }
    );
  }
  for (const origin of new Set(har.log.entries.map(({ request }) => new URL(request.url).origin))) {
    const plain = { headers: [], isNavigationRequest: false, postData: undefined };
    requests.push(
      { ...plain, method: "GET", url: `${origin}/api/v1/dashboard/builds` },
      { ...plain, method: "POST", url: `${origin}/api/v1/dashboard/builds` },
      { ...plain, method: "GET", url: `${origin}/api/v1/dashboard/builds?since=1` },
      { ...plain, method: "POST", url: `${origin}/api/v2/unrecorded` },
      { ...plain, method: "GET", url: `${origin}/api/v3/unrecorded` },
      { ...plain, method: "GET", url: `${origin}/auth/login` },
      { ...plain, method: "GET", url: `${origin}/assets/index.js` }
    );
  }
  return requests;
}

type Tally = Map<string, number>;

function count(tally: Tally, kind: string): void {
  tally.set(kind, (tally.get(kind) ?? 0) + 1);
}

async function expectTheSameAnswers(file: string, har: Har): Promise<Tally> {
  const tally: Tally = new Map();
  const harId = await openInPlaywright(file);
  try {
    for (const request of requestsTo(har)) {
      const recorded = await localUtils.harLookup({ harId, ...request });
      expect(shapeOfLookup(harLookup(har, request)), named(request)).toEqual(
        shapeOfLookup(recorded)
      );
      const todays = todaysAnswer(har, request, recorded);
      expect(shapeOfOutcome(portedAnswer(har, request)), named(request)).toEqual(
        shapeOfOutcome(todays)
      );
      count(tally, "request");
      count(tally, `outcome ${todays.kind}`);
      count(tally, `lookup ${recorded.action}`);
      const { method, url } = request;
      const candidates = har.log.entries.filter(
        (entry) => entry.request.url === url && entry.request.method === method
      );
      if (candidates.length > 1) count(tally, "several recorded answers to choose among");
      if (method === "POST" && request.postData !== undefined && candidates.length > 0) {
        count(tally, "a POST body compared");
      }
      if (new URL(url).pathname === READS_ROUTE && readsBatchedAnotherWay(har, method, url)) {
        count(tally, "reads batched another way");
      }
      if (recorded.action === "noentry" && readAloneFromItsBatch(har, method, url)) {
        count(tally, "a read alone from its batch");
      }
      if (
        method !== "GET" &&
        method !== "POST" &&
        recordable(method, url) &&
        recordedWrite(har, method, url, request.postData ?? null)
      ) {
        count(tally, "a recorded write");
      }
      if (BUILD_POLL.test(url) && REPLAYED_ROUTES.test(url)) count(tally, "the build poll");
    }
  } finally {
    await localUtils.harClose({ harId });
  }
  return tally;
}

const header = (name: string, value: string): HarHeader => ({ name, value });

function made(
  method: string,
  path: string,
  status: number,
  options: {
    readonly body?: string;
    readonly encoding?: string;
    readonly requestHeaders?: HarHeader[];
    readonly responseHeaders?: HarHeader[];
    readonly sent?: string;
  } = {}
): HarEntry {
  const url = path.startsWith("http") ? path : `http://dispatch.stub/api/v1${path}`;
  return {
    request: {
      headers: options.requestHeaders ?? [],
      method,
      url,
      ...(options.sent === undefined ? {} : { postData: { text: options.sent } }),
    },
    response: {
      content: {
        size: -1,
        text: options.body ?? `${method} ${path}`,
        ...(options.encoding === undefined ? {} : { encoding: options.encoding }),
      },
      headers: options.responseHeaders ?? [header("Content-Type", "text/plain")],
      status,
    },
  };
}

const at = (path: string) => `http://dispatch.stub/api/v1${path}`;
const moved = (location: string) => ({ responseHeaders: [header("Location", location)] });
const multipart = (boundary: string) => [
  header("Content-Type", `multipart/form-data; boundary=${boundary}`),
];

const crafted: Har = {
  log: {
    entries: [
      made("GET", "/r/301", 301, moved("/api/v1/r/target")),
      made("GET", "/r/target", 200),
      made("POST", "/r/302", 302, { ...moved("after-post"), sent: "p" }),
      made("GET", "/r/after-post", 200),
      made("PUT", "/r/303", 303, moved("/api/v1/r/after-put")),
      made("GET", "/r/after-put", 200),
      made("POST", "/r/307", 307, { ...moved("/api/v1/r/kept-post"), sent: "p" }),
      made("POST", "/r/kept-post", 200, { sent: "p" }),
      made("GET", "/r/308", 308, moved("http://elsewhere.test/api/v1/r/far")),
      made("GET", "http://elsewhere.test/api/v1/r/far", 200),
      made("GET", "/r/cycle-a", 302, moved("/api/v1/r/cycle-b")),
      made("GET", "/r/cycle-b", 302, moved("/api/v1/r/cycle-a")),
      made("GET", "/r/no-location", 302),
      made("GET", "/h/tie", 200, { body: "x is 1", requestHeaders: [header("x", "1")] }),
      made("GET", "/h/tie", 200, { body: "x is 2", requestHeaders: [header("x", "2")] }),
      made("GET", "/h/most", 200, { body: "a", requestHeaders: [header("a", "1")] }),
      made("GET", "/h/most", 200, {
        body: "a and b",
        requestHeaders: [header("A", "1"), header("b", "2")],
      }),
      made("GET", "/h/most", 200, { body: "b", requestHeaders: [header("b", "2")] }),
      made("POST", "/p/body", 200, { body: "one", sent: "one" }),
      made("POST", "/p/body", 200, { body: "two", sent: "two" }),
      made("POST", "/p/form", 200, {
        requestHeaders: multipart("AAA"),
        sent: "--AAA\r\nfield\r\n--AAA--",
      }),
      made("POST", "/p/any", 200),
      made("GET", "/b/bytes", 200, {
        body: Buffer.from([0, 255, 16]).toString("base64"),
        encoding: "base64",
      }),
      made("GET", "/c/cookies", 200, {
        responseHeaders: [
          header("Set-Cookie", "a=1"),
          header("set-cookie", "b=2"),
          header("Content-Type", "text/plain"),
          header("content-type", "text/html"),
        ],
      }),
      made("GET", "/s/unanswered", -1),
    ],
    version: "1.2",
  },
};

const craftedRequests: LookedUp[] = [
  ...crafted.log.entries.flatMap((entry): LookedUp[] => {
    const request: LookedUp = {
      headers: entry.request.headers,
      isNavigationRequest: false,
      method: entry.request.method,
      postData: bodyOf(entry),
      url: entry.request.url,
    };
    return [request, { ...request, isNavigationRequest: true }, { ...request, headers: [] }];
  }),
  ...[
    { headers: [header("x", "2")], path: "/h/tie" },
    { headers: [header("X", "1")], path: "/h/tie" },
    { headers: [header("x", "1"), header("x", "2")], path: "/h/tie" },
    { headers: [header("a", "1"), header("b", "2")], path: "/h/most" },
    { headers: [header("B", "2")], path: "/h/most" },
    { headers: [header("b", "2"), header("a", "9")], path: "/h/most" },
  ].map(({ headers, path }) => ({
    headers,
    isNavigationRequest: false,
    method: "GET",
    postData: undefined,
    url: at(path),
  })),
  ...["one", "two", "three", ""].map((sent) => ({
    headers: [],
    isNavigationRequest: false,
    method: "POST",
    postData: Buffer.from(sent),
    url: at("/p/body"),
  })),
  ...[
    { boundary: "BBB", sent: "--BBB\r\nfield\r\n--BBB--" },
    { boundary: "BBB", sent: "--BBB\r\nother\r\n--BBB--" },
  ].flatMap(({ boundary, sent }) => [
    {
      headers: multipart(boundary),
      isNavigationRequest: false,
      method: "POST",
      postData: Buffer.from(sent),
      url: at("/p/form"),
    },
    {
      headers: [],
      isNavigationRequest: false,
      method: "POST",
      postData: Buffer.from(sent),
      url: at("/p/form"),
    },
  ]),
  {
    headers: [],
    isNavigationRequest: false,
    method: "POST",
    postData: Buffer.from("whatever"),
    url: at("/p/any"),
  },
  {
    headers: [],
    isNavigationRequest: true,
    method: "POST",
    postData: Buffer.from("p"),
    url: at("/r/302"),
  },
];

describe("the replay answers what Playwright's routeFromHAR answered, from every recording", () => {
  const recordings = recordingsDirectory();
  const files = recordingsUnder(recordings);
  const directories = temporaryDirectories("replay-lookup");

  test("there is at least one recording to compare", () => {
    expect(files.length).toBeGreaterThan(0);
  });

  test("every recording holds each body inline, which the replay reads", () => {
    for (const file of files) {
      const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
      for (const { request, response } of har.log.entries) {
        expect(field(request.postData, "_file"), file).toBeUndefined();
        expect(field(response.content, "_file"), file).toBeUndefined();
      }
    }
  });

  const comparisons = new Map<string, Promise<Tally>>();
  const compared = (file: string): Promise<Tally> => {
    let comparison = comparisons.get(file);
    if (comparison === undefined) {
      const path = join(recordings, file);
      comparison = expectTheSameAnswers(path, JSON.parse(readFileSync(path, "utf8")) as Har);
      comparisons.set(file, comparison);
    }
    return comparison;
  };

  for (const file of files) {
    test(file, async () => {
      await compared(file);
    });
  }

  test("the comparisons above met every answer the replay gives", async () => {
    const met: Tally = new Map();
    for (const file of files) {
      for (const [kind, times] of await compared(file)) {
        met.set(kind, (met.get(kind) ?? 0) + times);
      }
    }
    for (const kind of [
      "request",
      "lookup fulfill",
      "lookup noentry",
      "outcome fulfil",
      "outcome refuse",
      "outcome continue",
      "outcome network",
      "several recorded answers to choose among",
      "a POST body compared",
      "reads batched another way",
      "a read alone from its batch",
      "a recorded write",
      "the build poll",
    ]) {
      expect(met.get(kind) ?? 0, kind).toBeGreaterThan(0);
    }
  });

  test("redirects, a cycle, ties, POST bodies, bytes and cookies get Playwright's answers", async () => {
    const craftedFile = join(directories(), "crafted.har");
    writeFileSync(craftedFile, JSON.stringify(crafted));
    const tally = await expectTheSameAnswers(craftedFile, crafted);
    expect(craftedRequests.length).toBeGreaterThan(0);
    const harId = await openInPlaywright(craftedFile);
    try {
      for (const request of craftedRequests) {
        const recorded = await localUtils.harLookup({ harId, ...request });
        expect(shapeOfLookup(harLookup(crafted, request)), named(request)).toEqual(
          shapeOfLookup(recorded)
        );
        const todays = todaysAnswer(crafted, request, recorded);
        expect(shapeOfOutcome(portedAnswer(crafted, request)), named(request)).toEqual(
          shapeOfOutcome(todays)
        );
        count(tally, `lookup ${recorded.action}`);
        count(tally, `outcome ${todays.kind}`);
      }
    } finally {
      await localUtils.harClose({ harId });
    }
    for (const kind of ["lookup redirect", "lookup error", "outcome hang", "outcome redirect"]) {
      expect(tally.get(kind) ?? 0, kind).toBeGreaterThan(0);
    }
  });

  test("the fetched routes are the replayed routes", () => {
    const pattern = (glob: string) =>
      new RegExp(`^${glob.replace(/[.+?^${}()|[\]\\]/g, "\\$&").replaceAll("*", ".*")}$`);
    for (const url of [
      at("/issues"),
      "http://dispatch.stub/api/v2/projects/INFRA/issues",
      "http://dispatch.stub/api/github/rest/repos/acme/web",
      "http://dispatch.stub/auth/whoami",
      "http://dispatch.stub/auth/whoami?fresh=1",
      "http://dispatch.stub/api/v3/issues",
      "http://dispatch.stub/auth/login",
      "http://dispatch.stub/assets/api/v1/index.js",
      "http://dispatch.stub/apiv1/issues",
    ]) {
      expect(
        FETCHED_ROUTES.some((glob) => pattern(glob).test(url)),
        url
      ).toBe(REPLAYED_ROUTES.test(url));
    }
  });

  test("a fulfilment reaches Chromium as Playwright's route.fulfill sends it", () => {
    const asked = { headers: [header("Origin", "http://other.test")], url: at("/c") };
    expect(
      fetchFulfilment(
        { body: "é", headers: { "Set-Cookie": "a=1\nb=2", "X-Kept": "1" }, status: 201 },
        asked
      )
    ).toEqual({
      body: Buffer.from("é").toString("base64"),
      responseCode: 201,
      responseHeaders: [
        { name: "set-cookie", value: "a=1" },
        { name: "set-cookie", value: "b=2" },
        { name: "x-kept", value: "1" },
        { name: "content-length", value: "2" },
        { name: "access-control-allow-origin", value: "http://other.test" },
        { name: "access-control-allow-credentials", value: "true" },
        { name: "vary", value: "Origin" },
      ],
      responsePhrase: "Created",
    });
    expect(
      fetchFulfilment(buildPoll(ENTRY), {
        headers: [header("Origin", "http://dispatch.stub")],
        url: at("/dashboard/builds"),
      })
    ).toEqual({
      body: Buffer.from(JSON.stringify({ live: [ENTRY], serving: ENTRY })).toString("base64"),
      responseCode: 200,
      responseHeaders: [
        { name: "content-type", value: "application/json" },
        {
          name: "content-length",
          value: String(JSON.stringify({ live: [ENTRY], serving: ENTRY }).length),
        },
      ],
      responsePhrase: "OK",
    });
    expect(fetchFulfilment({ body: "", status: 418 }, asked).responsePhrase).toBe("I'm a teapot");
    expect(fetchFulfilment({ body: "", status: 509 }, asked).responsePhrase).toBe("Unknown");
  });
});

type Handler = (route: unknown) => unknown;

function fakePage() {
  const routes: { readonly handler: Handler; readonly pattern: unknown }[] = [];
  const paused: ((event: unknown) => Promise<void>)[] = [];
  const sent: [string, unknown][] = [];
  const context = {
    newCDPSession: async () => ({
      detach: async () => undefined,
      on: (name: string, listener: (event: unknown) => Promise<void>) => {
        if (name === "Fetch.requestPaused") paused.push(listener);
      },
      send: async (method: string, params: unknown) => {
        sent.push([method, params]);
      },
    }),
  };
  const page = {
    context: () => context,
    route: async (pattern: unknown, handler: Handler) => {
      routes.push({ handler, pattern });
    },
  } as unknown as Page;
  return { page, paused, routes, sent };
}

const ORIGIN = header("Origin", "http://dispatch.stub");

function routedRequest(method: string, url: string) {
  const calls: [string, unknown][] = [];
  const request = {
    headersArray: async () => [ORIGIN],
    isNavigationRequest: () => false,
    method: () => method,
    postDataBuffer: () => (method === "GET" ? null : Buffer.from("{}")),
    url: () => url,
  };
  const route = {
    abort: async () => void calls.push(["abort", undefined]),
    continue: async () => void calls.push(["continue", undefined]),
    fallback: async () => void calls.push(["fallback", undefined]),
    fulfill: async (answer: unknown) => void calls.push(["fulfill", answer]),
    request: () => request,
  };
  return { calls, route };
}

describe("a stub page holds its read marks in the replay, as holdReadMarks holds them with route.fulfill", () => {
  const heldUrls = [at("/me/threads/t1/read"), at("/me/agents/a1/state")];
  const writes = ["POST", "PUT", "PATCH", "DELETE"];
  const recorded: Har = {
    ...crafted,
    log: {
      ...crafted.log,
      entries: heldUrls.flatMap((url) => [
        made("GET", url, 200),
        made("POST", url, 204, { sent: "{}" }),
      ]),
    },
  };

  const routeFulfilAnswers = async () => {
    const { page, routes } = fakePage();
    await holdReadMarks(page);
    expect(routes.map(({ pattern }) => pattern)).toEqual([...HELD_WRITES]);
    const answers = new Map<string, [string, unknown][]>();
    for (const url of heldUrls) {
      for (const method of [...writes, "GET"]) {
        const matching = routes.filter(({ pattern }) => urlMatches(url, pattern));
        expect(matching.length, url).toBe(1);
        const routed = routedRequest(method, url);
        await matching[0]?.handler(routed.route);
        answers.set(`${method} ${url}`, routed.calls);
      }
    }
    return answers;
  };

  const replayedAnswers = async (held: boolean) => {
    const replay: Replay = { har: recorded, refuse: () => undefined };
    const byRoute = fakePage();
    await replayByRoute(byRoute.page, replay, undefined, () => held);
    const byFetch = fakePage();
    await replayByFetch(byFetch.page, replay, () => held);
    const answers = new Map<
      string,
      { byFetch: [string, unknown][]; byRoute: [string, unknown][] }
    >();
    for (const url of heldUrls) {
      for (const method of [...writes, "GET"]) {
        const routed = routedRequest(method, url);
        await byRoute.routes[0]?.handler(routed.route);
        byFetch.sent.length = 0;
        for (const listener of byFetch.paused) {
          await listener({
            networkId: "n",
            request: {
              headers: { Origin: ORIGIN.value },
              method,
              postDataEntries:
                method === "GET" ? undefined : [{ bytes: Buffer.from("{}").toString("base64") }],
              url,
            },
            requestId: "r",
            resourceType: "XHR",
          });
        }
        answers.set(`${method} ${url}`, { byFetch: [...byFetch.sent], byRoute: routed.calls });
      }
    }
    return answers;
  };

  test("the URLs the replay holds are the URLs holdReadMarks routes", () => {
    const urls = [
      ...heldUrls,
      at("/me/threads/t1/read?x=1"),
      at("/me/threads/a/b/read"),
      at("/me/threads//read"),
      at("/me/threads/t1/reads"),
      at("/me/threads/t1/read/"),
      at("/me/agents/a1/state/x"),
      at("/me/agents/a1"),
      "http://dispatch.stub/api/v2/me/threads/t1/read",
      "http://dispatch.stub/x/api/v1/me/agents/a1/state",
    ];
    const routed = urls.map((url) => HELD_WRITES.some((glob) => urlMatches(url, glob)));
    expect(routed).toContain(true);
    expect(routed).toContain(false);
    expect(urls.map((url) => HELD_WRITE.test(url))).toEqual(routed);
  });

  test("off a stub row, holdReadMarks answers every write to both patterns with route.fulfill's 503 and lets GET fall back", async () => {
    const answers = await routeFulfilAnswers();
    for (const url of heldUrls) {
      for (const method of writes) {
        expect(answers.get(`${method} ${url}`), `${method} ${url}`).toEqual([
          [
            "fulfill",
            {
              body: '{"code":"TEST_REFUSED","error":"test refusal"}',
              contentType: "application/json",
              status: 503,
            },
          ],
        ]);
      }
      expect(answers.get(`GET ${url}`), url).toEqual([["fallback", undefined]]);
    }
  });

  test("on a stub page, both transports give each held write route.fulfill's answer, and GET still goes to the replay", async () => {
    const stub = fakePage();
    let holding = false;
    holdsInTheReplay(stub.page, () => {
      holding = true;
    });
    await holdReadMarks(stub.page);
    expect(holding).toBe(true);
    expect(stub.routes).toEqual([]);
    const fulfilled = await routeFulfilAnswers();
    const held = await replayedAnswers(true);
    const unheld = await replayedAnswers(false);
    for (const url of heldUrls) {
      for (const method of writes) {
        const key = `${method} ${url}`;
        const [[how, answer] = ["none", undefined]] = fulfilled.get(key) ?? [];
        expect(how, key).toBe("fulfill");
        const fetched = fetchFulfilment(answer as Fulfilment, { headers: [ORIGIN], url });
        expect(fetched.responseCode, key).toBe(503);
        expect(fetched.responseHeaders, key).toContainEqual({
          name: "content-type",
          value: "application/json",
        });
        expect(Buffer.from(fetched.body, "base64").toString(), key).toBe(
          '{"code":"TEST_REFUSED","error":"test refusal"}'
        );
        expect(held.get(key), key).toEqual({
          byFetch: [["Fetch.fulfillRequest", { requestId: "r", ...fetched }]],
          byRoute: [["fulfill", answer]],
        });
        expect(unheld.get(key), key).not.toEqual(held.get(key));
      }
      const get = held.get(`GET ${url}`);
      expect(get, url).toEqual(unheld.get(`GET ${url}`));
      expect(get?.byRoute, url).toEqual([["fulfill", expect.objectContaining({ status: 200 })]]);
    }
  });

  test("a page of a stub row that no replay answers cannot hold its read marks", async () => {
    const stub = fakePage();
    holdsInTheReplay(stub.page, () => undefined);
    const other = fakePage();
    const unanswered = { ...other.page, context: () => stub.page.context() } as unknown as Page;
    await expect(holdReadMarks(unanswered)).rejects.toThrow("no replay answers it");
    expect(other.routes).toEqual([]);
  });
});
