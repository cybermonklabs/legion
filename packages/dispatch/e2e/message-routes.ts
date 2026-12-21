import type { Page } from "./test";

/** A message route of Dispatch's API, at either version: an issue's messages, a session's
 *  messages, and every route under `/messages`. Dispatch keeps them, comment-backed, for callers
 *  of an older build; the page writes and reads comments alone, so a request of its own to one of
 *  them is a writer or a reader left on the old routes. */
const MESSAGE_ROUTE = /^\/api\/v\d+\/(?:(?:issues|agents)\/[^/]+\/)?messages(?:\/|$)/;

/** Whether `url` names a message route (`MESSAGE_ROUTE`). */
export function isMessageRoute(url: string): boolean {
  return MESSAGE_ROUTE.test(new URL(url).pathname);
}

/** Every request `page` sends to a message route from now on, as `<method> <path>`, in order. */
export function messageRouteRequests(page: Page): string[] {
  const sent: string[] = [];
  page.on("request", (request) => {
    if (isMessageRoute(request.url())) {
      sent.push(`${request.method()} ${new URL(request.url()).pathname}`);
    }
  });
  return sent;
}
