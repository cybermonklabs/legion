import { test as base, type Page } from "@playwright/test";

import { isLiveSocketUrl } from "../../live-socket-watch";
import { requestKey, type SentRequest } from "../known-misses";
import { answerTo, type LiveClientFrame } from "../live-frames";
import { REPLAYED_ROUTES, recordable } from "../recording";
import { type Answer, type Ask, type Endpoint, modelled, taken, UnmodelledQuery } from "./endpoint";
import type { World, WorldInput } from "./world";
import { world as aWorld } from "./world";

async function answerTheLiveSocket(page: Page): Promise<void> {
  await page.routeWebSocket(isLiveSocketUrl, (socket) => {
    socket.onMessage((sent) => {
      if (typeof sent !== "string") return;
      let frame: LiveClientFrame;
      try {
        frame = JSON.parse(sent) as LiveClientFrame;
      } catch {
        return;
      }
      const answer = answerTo(frame);
      if (answer !== undefined) socket.send(JSON.stringify(answer));
    });
  });
}

/** A stubbed row whose answers come from the world it states, not from a recording. Every request
 *  the replay takes and no endpoint answers fails the row at teardown, naming the request. */
export function fixtured(pages: readonly Endpoint[], given: WorldInput = {}) {
  return base.extend<{ world: World; served: undefined }>({
    served: [
      async ({ page, world }, use, test) => {
        const unanswered: SentRequest[] = [];
        const refused: string[] = [];
        await answerTheLiveSocket(page);
        await page.route(REPLAYED_ROUTES, async (route) => {
          const request = route.request();
          if (!recordable(request.method(), request.url())) return route.continue();
          const url = new URL(request.url());
          const ask: Ask = {
            method: request.method(),
            path: url.pathname,
            query: url.searchParams,
          };
          const endpoint = pages.find((page) => taken(page, ask));
          if (endpoint === undefined) {
            unanswered.push({
              body: request.postDataBuffer(),
              method: request.method(),
              url: request.url(),
            });
            return route.abort();
          }
          let answer: Answer;
          try {
            modelled(endpoint, ask);
            answer = endpoint.answer(world, ask);
          } catch (thrown) {
            if (!(thrown instanceof UnmodelledQuery)) throw thrown;
            refused.push(thrown.message);
            return route.abort();
          }
          return route.fulfill({
            body: JSON.stringify(answer.body),
            contentType: "application/json",
            status: answer.status,
          });
        });
        await use(undefined);
        if (test.status === "skipped") return;
        if (refused.length > 0) {
          throw new Error(`This row's endpoints refused a query:\n  ${refused.join("\n  ")}`);
        }
        if (unanswered.length === 0) return;
        throw new Error(
          `No endpoint of this row's pages answers these requests, which ${test.project.name} ` +
            "made and the fixture aborted. Answer each in the endpoint file that owns its route, " +
            "under e2e/stub/fixtures/endpoints, or state in the row what it should read:\n  " +
            unanswered.map(({ method, url, body }) => requestKey(method, url, body)).join("\n  ")
        );
      },
      { auto: true },
    ],
    // biome-ignore lint/correctness/noEmptyPattern: the world takes no other fixture.
    world: async ({}, use) => {
      await use(aWorld(given));
    },
  });
}
