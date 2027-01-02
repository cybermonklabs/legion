import { expect, test } from "bun:test";
import type { Page, Route } from "@playwright/test";

import { answers } from "../fake/endpoint";
import { world } from "../fake/world";
import { serveEndpoints } from "../stub/fixtures/fixtured";
import type { SentRequest } from "../stub/known-misses";
import { recordedOrigin } from "../stub/origin";
import type { Har, HarEntry } from "../stub/recording";
import { replayByFetch, replayByRoute } from "../stub/replay";

interface Asked {
  readonly body?: string;
  readonly method: string;
  readonly path: string;
}

function answered(method: string, path: string, body?: string): HarEntry {
  const text = JSON.stringify({ key: "CORE-1" });
  return {
    request: {
      headers: [],
      method,
      url: `${recordedOrigin}${path}`,
      ...(body === undefined ? {} : { postData: { mimeType: "application/json", text: body } }),
    },
    response: {
      content: { mimeType: "application/json", size: text.length, text },
      headers: [],
      status: 200,
    },
  };
}

interface PausedRequest {
  readonly networkId: string;
  readonly request: {
    readonly headers: Readonly<Record<string, string>>;
    readonly method: string;
    readonly postDataEntries?: readonly { readonly bytes: string }[];
    readonly url: string;
  };
  readonly requestId: string;
  readonly resourceType: string;
}

interface FetchCommand {
  readonly body?: string;
  readonly patterns?: readonly { readonly urlPattern: string }[];
  readonly responseCode?: number;
}

function takes(urlPattern: string, url: string): boolean {
  const literals = urlPattern
    .split("*")
    .map((part) => part.replaceAll(/[.?+^$(){}|[\]\\]/g, "\\$&"));
  return new RegExp(`^${literals.join(".*")}$`).test(url);
}

interface Browser {
  readonly page: Page;
  readonly send: (asked: Asked) => Promise<string>;
}

function fetchingPage(origin: string): Browser {
  let handler: (event: PausedRequest) => Promise<void> = async () => undefined;
  let patterns: readonly string[] = [];
  let outcome = "";
  const session = {
    on: (event: string, paused: typeof handler) => {
      if (event !== "Fetch.requestPaused") throw new Error(`no answer to the event ${event}`);
      handler = paused;
    },
    send: async (command: string, sent: FetchCommand) => {
      if (command === "Fetch.enable") {
        patterns = (sent.patterns ?? []).map(({ urlPattern }) => urlPattern);
      } else if (command === "Fetch.fulfillRequest") {
        outcome = `${sent.responseCode} ${Buffer.from(sent.body ?? "", "base64")}`;
      } else if (command === "Fetch.failRequest") {
        outcome = "aborted";
      } else if (command === "Fetch.continueRequest") {
        outcome = "reached the static server";
      } else {
        throw new Error(`no answer to the command ${command}`);
      }
    },
  };
  const send = async ({ body, method, path }: Asked): Promise<string> => {
    const url = `${origin}${path}`;
    if (!patterns.some((pattern) => takes(pattern, url))) return "reached the static server";
    outcome = "";
    await handler({
      networkId: "network-1",
      request: {
        headers: {},
        method,
        url,
        ...(body === undefined
          ? {}
          : { postDataEntries: [{ bytes: Buffer.from(body).toString("base64") }] }),
      },
      requestId: "request-1",
      resourceType: "Fetch",
    });
    return outcome;
  };
  const page = { context: () => ({ newCDPSession: async () => session }) };
  return { page: page as unknown as Page, send };
}

function routedPage(origin: string): Browser {
  type Handler = (route: Route) => Promise<unknown>;
  const handlers: { readonly handler: Handler; readonly matches: RegExp }[] = [];
  const page = {
    route: async (matches: RegExp, handler: Handler) => {
      handlers.unshift({ handler, matches });
    },
  };
  const send = async ({ body, method, path }: Asked): Promise<string> => {
    const url = `${origin}${path}`;
    const handler = handlers.find(({ matches }) => matches.test(url))?.handler;
    if (handler === undefined) return "reached the static server";
    let outcome = "";
    const route = {
      abort: async () => {
        outcome = "aborted";
      },
      continue: async () => {
        outcome = "reached the static server";
      },
      fulfill: async (answer: { body?: Buffer | string; json?: unknown; status: number }) => {
        outcome = `${answer.status} ${answer.body ?? JSON.stringify(answer.json)}`;
      },
      request: () => ({
        headers: () => ({}),
        headersArray: async () => [],
        isNavigationRequest: () => false,
        method: () => method,
        postDataBuffer: () => (body === undefined ? null : Buffer.from(body)),
        url: () => url,
      }),
    };
    await handler(route as unknown as Route);
    return outcome;
  };
  return { page: page as unknown as Page, send };
}

async function replayedBy(
  replay: typeof replayByFetch | typeof replayByRoute,
  { page, send }: Browser,
  har: Har,
  asked: readonly Asked[]
) {
  const unanswered: SentRequest[] = [];
  await replay(page, {
    har,
    origin: recordedOrigin,
    refuse: (sent) => unanswered.push(sent),
  });
  const outcomes: string[] = [];
  for (const one of asked) outcomes.push(await send(one));
  return {
    outcomes,
    unanswered: unanswered.map(({ method, url }) => `${method} ${new URL(url).pathname}`),
  };
}

async function replayed(har: Har, asked: readonly Asked[]) {
  const routed = await replayedBy(replayByRoute, routedPage(recordedOrigin), har, asked);
  const sent = asked.map(({ method, path }) => `${method} ${path}`).join(", ");
  expect(
    await replayedBy(replayByFetch, fetchingPage(recordedOrigin), har, asked),
    `Chromium's replay of ${sent} answers as the other browsers' does`
  ).toEqual(routed);
  return routed;
}

test("the replay answers a recorded write of each API, and counts each other one as unanswered", async () => {
  for (const version of ["v1", "v2", "internal"]) {
    for (const method of ["DELETE", "PATCH", "POST", "PUT"]) {
      const path = `/api/${version}/issues/CORE-1`;
      const what = `${method} ${path}`;
      const har: Har = { log: { entries: [answered(method, path, '{"title":"One"}')] } };
      const { outcomes, unanswered } = await replayed(har, [
        { body: '{"title":"One"}', method, path },
        { body: '{"title":"Two"}', method, path },
        { method, path },
        { body: '{"title":"One"}', method, path: `${path}-other` },
      ]);
      expect(outcomes, what).toEqual(['200 {"key":"CORE-1"}', "aborted", "aborted", "aborted"]);
      expect(unanswered, what).toEqual([what, what, `${what}-other`]);

      const bare = await replayed({ log: { entries: [answered(method, path)] } }, [
        { method, path },
        { body: '{"title":"One"}', method, path },
      ]);
      expect(bare.outcomes, `${what} recorded with no body`).toEqual([
        '200 {"key":"CORE-1"}',
        "aborted",
      ]);
    }
  }
});

test("a typed fixture answers a write of each API, and counts one without an endpoint as unanswered", async () => {
  for (const version of ["v1", "v2", "internal"]) {
    const path = `/api/${version}/issues/CORE-1`;
    const endpoint = { answer: () => answers({ key: "CORE-1" }), method: "PATCH", path };
    const live = "http://127.0.0.1:4319";
    const { page, send } = routedPage(live);
    const unanswered = await serveEndpoints(page, [endpoint], world(), live);
    expect(await send({ body: "{}", method: "PATCH", path })).toBe('200 {"key":"CORE-1"}');
    expect(unanswered).toEqual([]);
    expect(await send({ body: "{}", method: "DELETE", path })).toBe("aborted");
    expect(unanswered).toHaveLength(1);
    expect(unanswered[0]).toStartWith("DELETE ");
    expect(unanswered[0]).toContain(path);
  }
});
