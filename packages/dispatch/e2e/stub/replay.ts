import type { Page, Route } from "@playwright/test";

import type { SentRequest } from "./known-misses";
import {
  type Har,
  READS_ROUTE,
  REPLAYED_ROUTES,
  type ReplayedAnswer,
  readAloneFromItsBatch,
  readsBatchedAnotherWay,
  recordedWrite,
} from "./recording";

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
    if (method === "GET" || method === "POST") return route.fallback();
    const answer = recordedWrite(recorded, method, request.url(), request.postDataBuffer());
    return answer === undefined ? refuse(route) : fulfil(route, answer);
  });
  return unanswered;
}
