import { expect, test } from "bun:test";
import type { Page, Route } from "@playwright/test";

import { answers } from "../stub/fixtures/endpoint";
import { serveEndpoints } from "../stub/fixtures/fixtured";
import { world } from "../stub/fixtures/world";
import { recordedOrigin } from "../stub/origin";
import type { Har, HarEntry } from "../stub/recording";
import { answerFromRecording, recordedWrite } from "../stub/replay";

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

function routedPage(origin: string, har: Har = { log: { entries: [] } }) {
  type Handler = (route: Route) => Promise<unknown>;
  const handlers: { readonly handler: Handler; readonly matches: (url: string) => boolean }[] = [];
  const matching = (url: unknown) => (href: string) =>
    url instanceof RegExp ? url.test(href) : (url as (address: URL) => boolean)(new URL(href));
  const page = {
    route: async (url: unknown, handler: Handler) => {
      handlers.unshift({ handler, matches: matching(url) });
    },
    routeFromHAR: async (_file: string, { url }: { url: RegExp }) => {
      const handler = async (route: Route) => {
        const request = route.request();
        if (request.method() !== "GET") throw new Error("a write reached the HAR handler");
        const answer = recordedWrite(
          har,
          request.method(),
          request.url(),
          request.postDataBuffer()
        );
        return answer === undefined
          ? route.fallback()
          : route.fulfill({ body: answer.body, status: answer.status });
      };
      handlers.unshift({ handler, matches: matching(url) });
    },
  };
  const send = async ({ body, method, path }: Asked): Promise<string> => {
    const url = `${origin}${path}`;
    const chain = handlers.filter(({ matches }) => matches(url));
    let outcome = "";
    const run = async (at: number): Promise<unknown> => {
      const route = {
        abort: async () => {
          outcome = "aborted";
        },
        continue: async () => {
          outcome = "reached the static server";
        },
        fallback: () => run(at + 1),
        fulfill: async (answer: { body?: Buffer | string; json?: unknown; status: number }) => {
          outcome = `${answer.status} ${answer.body ?? JSON.stringify(answer.json)}`;
        },
        request: () => ({
          method: () => method,
          postDataBuffer: () => (body === undefined ? null : Buffer.from(body)),
          url: () => url,
        }),
      };
      const next = chain[at];
      return next === undefined ? route.continue() : next.handler(route as unknown as Route);
    };
    await run(0);
    return outcome;
  };
  return { page: page as unknown as Pick<Page, "route" | "routeFromHAR">, send };
}

async function replayed(har: Har, asked: readonly Asked[]) {
  const { page, send } = routedPage(recordedOrigin, har);
  const unanswered = await answerFromRecording(page, "recording.har", har);
  const outcomes: string[] = [];
  for (const one of asked) outcomes.push(await send(one));
  return {
    outcomes,
    unanswered: unanswered.map(({ method, url }) => `${method} ${new URL(url).pathname}`),
  };
}

test("the replay answers a recorded write of either version, and counts each other one as unanswered", async () => {
  for (const version of ["v1", "v2"]) {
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

test("a typed fixture answers a write of either version, and counts one without an endpoint as unanswered", async () => {
  for (const version of ["v1", "v2"]) {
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
