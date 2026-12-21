import type { Page } from "./test";

// Older callers still use these endpoints, so a successful send alone cannot detect a browser
// writer left on a message route.
const MESSAGE_ROUTE = /^\/api\/v\d+\/(?:(?:issues|agents)\/[^/]+\/)?messages(?:\/|$)/;

export function isMessageRoute(url: string): boolean {
  return MESSAGE_ROUTE.test(new URL(url).pathname);
}

export function messageRouteRequests(page: Page): string[] {
  const sent: string[] = [];
  page.on("request", (request) => {
    if (isMessageRoute(request.url())) {
      sent.push(`${request.method()} ${new URL(request.url()).pathname}`);
    }
  });
  return sent;
}
