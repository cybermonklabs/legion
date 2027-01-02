import { test as base, type Page } from "@playwright/test";

import { isJsonMediaType, mediaTypeOf } from "../../fake/contract";
import { type Ask, type Endpoint, NO_ENDPOINT, respond } from "../../fake/endpoint";
import { world as makeWorld, type World, type WorldInput } from "../../fake/world";
import { requestKey } from "../known-misses";
import { REPLAYED_ROUTES } from "../recording";
import { answerTheBuildPoll, answerTheLiveSocket } from "./browser";

export async function serveEndpoints(
  page: Pick<Page, "route">,
  endpoints: readonly Endpoint[],
  world: World,
  origin: string
): Promise<readonly string[]> {
  const unanswered: string[] = [];
  await page.route(REPLAYED_ROUTES, async (route) => {
    const request = route.request();
    const method = request.method();
    const url = new URL(request.url());
    const ask: Ask = {
      body: request.postDataBuffer(),
      headers: new Headers(request.headers()),
      method,
      path: url.pathname,
      query: url.searchParams,
    };
    const answer =
      url.origin === origin ? respond(endpoints, world, ask) : { unanswered: NO_ENDPOINT };
    if ("unanswered" in answer) {
      const key = requestKey(method, url.href, ask.body);
      unanswered.push(answer.unanswered === NO_ENDPOINT ? key : `${key} (${answer.unanswered})`);
      return route.abort();
    }
    const type = new Headers(answer.headers).get("content-type");
    const body = answer.body;
    return route.fulfill(
      typeof body === "string" && type !== null && !isJsonMediaType(mediaTypeOf(type))
        ? { body, headers: answer.headers, status: answer.status }
        : { headers: answer.headers, json: body, status: answer.status }
    );
  });
  return unanswered;
}

export function fixtured(
  endpoints: readonly Endpoint[],
  given: WorldInput | (() => WorldInput) = {}
) {
  return base.extend<{ world: World; served: undefined }>({
    served: [
      async ({ page, world, baseURL }, use, test) => {
        const origin = new URL(baseURL ?? "").origin;
        await answerTheLiveSocket(page);
        const unanswered = await serveEndpoints(page, endpoints, world, origin);
        await answerTheBuildPoll(page, origin);
        await use(undefined);
        if (test.status !== "skipped" && unanswered.length > 0) {
          throw new Error(
            `No endpoint of this row answers these requests, which ${test.project.name} ` +
              `made and the fixture aborted:\n  ${unanswered.join("\n  ")}`
          );
        }
      },
      { auto: true },
    ],
    // biome-ignore lint/correctness/noEmptyPattern: this fixture takes no other fixture.
    world: async ({}, use) => {
      await use(makeWorld(typeof given === "function" ? given() : given));
    },
  });
}
