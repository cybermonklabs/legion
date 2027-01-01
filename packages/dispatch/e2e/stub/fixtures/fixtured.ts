import { test as base, type Page } from "@playwright/test";

import { requestKey } from "../known-misses";
import { REPLAYED_ROUTES } from "../recording";
import { answerTheBuildPoll, answerTheLiveSocket } from "./browser";
import { type Ask, type Endpoint, modelled, taken, UnmodelledRequest } from "./endpoint";
import { world as makeWorld, type World, type WorldInput } from "./world";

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
      method,
      path: url.pathname,
      query: url.searchParams,
    };
    const endpoint =
      url.origin === origin ? endpoints.find((candidate) => taken(candidate, ask)) : undefined;
    if (endpoint === undefined) {
      unanswered.push(requestKey(method, url.href, ask.body));
      return route.abort();
    }
    try {
      modelled(endpoint, ask);
      const answer = endpoint.answer(world, ask);
      return route.fulfill({
        headers: answer.headers,
        json: answer.body,
        status: answer.status,
      });
    } catch (error) {
      if (!(error instanceof UnmodelledRequest)) throw error;
      unanswered.push(`${requestKey(method, url.href, ask.body)} (${error.message})`);
      return route.abort();
    }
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
<<<<<<< HEAD
        const unanswered = await serveEndpoints(page, endpoints, world, origin);
=======
        await page.route(REPLAYED_ROUTES, async (route) => {
          const request = route.request();
          const method = request.method();
          const url = new URL(request.url());
          const ask: Ask = {
            body: request.postDataBuffer(),
            method,
            path: url.pathname,
            query: url.searchParams,
          };
          const endpoint =
            url.origin === origin
              ? endpoints.find((candidate) => taken(candidate, ask))
              : undefined;
          if (endpoint === undefined) {
            if (!recordable(method, request.url())) return route.continue();
            unanswered.push(requestKey(method, url.href, ask.body));
            return route.abort();
          }
          try {
            modelled(endpoint, ask);
            const answer = endpoint.answer(world, ask);
            return route.fulfill({
              headers: answer.headers,
              json: answer.body,
              status: answer.status,
            });
          } catch (error) {
            if (!(error instanceof UnmodelledRequest)) throw error;
            unanswered.push(`${requestKey(method, url.href, ask.body)} (${error.message})`);
            return route.abort();
          }
        });
>>>>>>> 66ad3a1b940 (refactor(dispatch): the web app's Inbox lists and marks go through /api/v2 (INFRA-10469))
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
