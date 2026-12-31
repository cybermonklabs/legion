import { STATUS_CODES } from "node:http";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import type { Page } from "@playwright/test";

import { type HarLookup, harLookup, type LookedUp } from "./har-lookup";
import { HELD_ANSWER, HELD_WRITE } from "./held-writes";
import type { SentRequest } from "./known-misses";
import {
  type Har,
  type HarHeader,
  READS_ROUTE,
  REPLAYED_ROUTES,
  type ReplayedAnswer,
  readAloneFromItsBatch,
  readsBatchedAnotherWay,
  recordable,
  recordedWrite,
} from "./recording";

const FETCHED_ROUTES = ["*/api/v1/*", "*/api/v2/*", "*/api/github/*", "*/auth/whoami*"];

interface Fulfilment {
  readonly body: Buffer | string;
  readonly contentType?: string;
  readonly headers?: Readonly<Record<string, string>>;
  readonly status?: number;
}

type Replayed =
  | { readonly kind: "build-poll" }
  | { readonly kind: "continue" }
  | { readonly kind: "fulfil"; readonly fulfilment: Fulfilment }
  | { readonly kind: "hang" }
  | { readonly kind: "redirect"; readonly url: string }
  | { readonly kind: "refuse" };

export interface Replay {
  readonly har: Har;
  readonly origin: string;
  readonly refuse: (sent: SentRequest) => void;
}

function headersObject(headers: readonly HarHeader[]): Record<string, string> {
  return Object.fromEntries(headers.map(({ name, value }) => [name, value]));
}

function answered({ body, headers, status }: ReplayedAnswer): Replayed {
  return { fulfilment: { body, headers: headersObject(headers), status }, kind: "fulfil" };
}

function recordedAnswer(found: Extract<HarLookup, { action: "fulfill" }>): Replayed {
  if (found.status === -1) return { kind: "hang" };
  const headers: Record<string, string> = {};
  for (const { name, value } of found.headers) {
    if (name.toLowerCase() !== "set-cookie") headers[name] = value;
    else if (!headers["set-cookie"]) headers["set-cookie"] = value;
    else headers["set-cookie"] += `\n${value}`;
  }
  return { fulfilment: { body: found.body, headers, status: found.status }, kind: "fulfil" };
}

function replayedAnswer(replay: Replay, request: LookedUp, held = false): Replayed {
  const { har } = replay;
  const { method, url } = request;
  if (held && method !== "GET" && HELD_WRITE.test(url)) {
    return { fulfilment: HELD_ANSWER, kind: "fulfil" };
  }
  if (!recordable(method, url)) return { kind: "continue" };
  if (method !== "GET" && method !== "POST") {
    const write = recordedWrite(har, method, url, request.postData ?? null);
    if (write === undefined) return { kind: "refuse" };
    return {
      fulfilment: { body: write.body, headers: headersObject(write.headers), status: write.status },
      kind: "fulfil",
    };
  }
  if (new URL(url).pathname === READS_ROUTE) {
    const batched = readsBatchedAnotherWay(har, method, url);
    if (batched !== undefined) return answered(batched);
  }
  if (method === "GET" && url === `${replay.origin}/api/v2/dashboard-builds`) {
    return { kind: "build-poll" };
  }
  const found = harLookup(har, request);
  if (found.action === "fulfill") return recordedAnswer(found);
  if (found.action === "redirect") return { kind: "redirect", url: found.redirectURL };
  const alone = readAloneFromItsBatch(har, method, url);
  return alone === undefined ? { kind: "refuse" } : answered(alone);
}

function buildPoll(entry: string): Fulfilment {
  return {
    body: JSON.stringify({
      items: [{ entry, serving: true }],
      limit: 50,
      offset: 0,
      total: 1,
    } satisfies PageOfDashboardBuildV2),
    contentType: "application/json",
  };
}

function redirectTo(url: string): Fulfilment {
  return { body: "", headers: { location: url }, status: 302 };
}

function entryScript(page: Page): Promise<string> {
  return page.evaluate(() => {
    const script = document.querySelector<HTMLScriptElement>('script[src^="/assets/"]');
    return script === null ? "" : new URL(script.src).pathname;
  });
}

const playwrightPhrases: Readonly<Record<number, string | undefined>> = {
  306: "Switch Proxy",
  418: "I'm a teapot",
  509: undefined,
};

function phraseOf(status: number): string {
  const phrase = status in playwrightPhrases ? playwrightPhrases[status] : STATUS_CODES[status];
  return phrase ?? "Unknown";
}

interface FetchFulfilment {
  readonly body: string;
  readonly responseCode: number;
  readonly responseHeaders: HarHeader[];
  readonly responsePhrase: string;
}

function fetchFulfilment(
  fulfilment: Fulfilment,
  request: Pick<LookedUp, "headers" | "url">
): FetchFulfilment {
  const { body } = fulfilment;
  const length = typeof body === "string" ? Buffer.byteLength(body) : body.length;
  const headers: Record<string, string> = {};
  for (const [name, value] of Object.entries(fulfilment.headers ?? {})) {
    headers[name.toLowerCase()] = String(value);
  }
  if (fulfilment.contentType) headers["content-type"] = fulfilment.contentType;
  if (length && !("content-length" in headers)) headers["content-length"] = String(length);
  const responseHeaders = Object.entries(headers).map(([name, value]) => ({ name, value }));
  const origin = new Map(request.headers.map(({ name, value }) => [name.toLowerCase(), value])).get(
    "origin"
  );
  const asked = new URL(request.url);
  if (
    origin &&
    asked.protocol.startsWith("http") &&
    asked.origin !== origin.trim() &&
    !responseHeaders.some(({ name }) => name === "access-control-allow-origin")
  ) {
    responseHeaders.push(
      { name: "access-control-allow-origin", value: origin },
      { name: "access-control-allow-credentials", value: "true" },
      { name: "vary", value: "Origin" }
    );
  }
  const status = fulfilment.status || 200;
  return {
    body: Buffer.from(body).toString("base64"),
    responseCode: status,
    responseHeaders: responseHeaders.flatMap((header) =>
      header.name.toLowerCase() === "set-cookie"
        ? header.value.split("\n").map((value) => ({ name: header.name, value }))
        : [header]
    ),
    responsePhrase: phraseOf(status),
  };
}

export async function replayByRoute(
  page: Page,
  replay: Replay,
  route: Page["route"] = page.route.bind(page),
  held: () => boolean = () => false
): Promise<void> {
  await route(REPLAYED_ROUTES, async (routed) => {
    const request = routed.request();
    const asked: LookedUp = {
      headers: await request.headersArray(),
      isNavigationRequest: request.isNavigationRequest(),
      method: request.method(),
      postData: request.postDataBuffer() ?? undefined,
      url: request.url(),
    };
    const answer = replayedAnswer(replay, asked, held());
    switch (answer.kind) {
      case "build-poll":
        return routed.fulfill(buildPoll(await entryScript(page)));
      case "continue":
        return routed.continue();
      case "fulfil":
        return routed.fulfill(answer.fulfilment);
      case "hang":
        return;
      case "redirect":
        return routed.fulfill(redirectTo(answer.url));
      case "refuse":
        replay.refuse({ body: request.postDataBuffer(), method: asked.method, url: asked.url });
        return routed.abort();
    }
  });
}

function headersArray(headers: Readonly<Record<string, string>>): HarHeader[] {
  return Object.entries(headers).flatMap(([name, values]) =>
    values.split("\n").map((value) => ({ name, value: value.trim() }))
  );
}

export async function replayByFetch(
  page: Page,
  replay: Replay,
  held: () => boolean = () => false
): Promise<() => Promise<void>> {
  const session = await page.context().newCDPSession(page);
  let stopped = false;
  const ignoreAClosedTarget = () => undefined;
  session.on("Fetch.requestPaused", async (event) => {
    if (stopped) return;
    const { requestId } = event;
    const { method, url } = event.request;
    if (!event.networkId || !REPLAYED_ROUTES.test(url)) {
      await session.send("Fetch.continueRequest", { requestId }).catch(ignoreAClosedTarget);
      return;
    }
    const sent = event.request.headers;
    if (method === "OPTIONS" && sent["Access-Control-Request-Method"] !== undefined) {
      const responseHeaders = [
        { name: "Access-Control-Allow-Origin", value: sent.Origin || "*" },
        {
          name: "Access-Control-Allow-Methods",
          value: sent["Access-Control-Request-Method"] || "GET, POST, OPTIONS, DELETE",
        },
        { name: "Access-Control-Allow-Credentials", value: "true" },
      ];
      if (sent["Access-Control-Request-Headers"]) {
        responseHeaders.push({
          name: "Access-Control-Allow-Headers",
          value: sent["Access-Control-Request-Headers"],
        });
      }
      await session
        .send("Fetch.fulfillRequest", {
          body: "",
          requestId,
          responseCode: 204,
          responseHeaders,
          responsePhrase: phraseOf(204),
        })
        .catch(ignoreAClosedTarget);
      return;
    }
    const entries = (event.request.postDataEntries ?? []).flatMap(({ bytes }) =>
      bytes ? [Buffer.from(bytes, "base64")] : []
    );
    const asked: LookedUp = {
      headers: headersArray(sent),
      isNavigationRequest: event.resourceType === "Document",
      method,
      postData: entries.length > 0 ? Buffer.concat(entries) : undefined,
      url,
    };
    const fulfil = (fulfilment: Fulfilment) =>
      session
        .send("Fetch.fulfillRequest", { requestId, ...fetchFulfilment(fulfilment, asked) })
        .catch(ignoreAClosedTarget);
    const answer = replayedAnswer(replay, asked, held());
    switch (answer.kind) {
      case "build-poll": {
        const entry = await entryScript(page);
        if (!stopped) await fulfil(buildPoll(entry));
        return;
      }
      case "continue":
        await session.send("Fetch.continueRequest", { requestId }).catch(ignoreAClosedTarget);
        return;
      case "fulfil":
        await fulfil(answer.fulfilment);
        return;
      case "hang":
        return;
      case "redirect":
        await fulfil(redirectTo(answer.url));
        return;
      case "refuse":
        replay.refuse({ body: asked.postData ?? null, method, url });
        await session
          .send("Fetch.failRequest", { errorReason: "Failed", requestId })
          .catch(ignoreAClosedTarget);
        return;
    }
  });
  await session.send("Fetch.enable", {
    patterns: FETCHED_ROUTES.map((urlPattern) => ({
      requestStage: "Request" as const,
      urlPattern,
    })),
  });
  return async () => {
    stopped = true;
    await session.send("Fetch.disable").catch(ignoreAClosedTarget);
    await session.detach().catch(ignoreAClosedTarget);
  };
}
