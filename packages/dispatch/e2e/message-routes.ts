import type { Page } from "./test";

const MESSAGE_ROUTE = /^\/api\/v\d+\/(?:(?:issues|agents)\/[^/]+\/)?messages(?:\/|$)/;

export function messageRouteRequests(page: Page): string[] {
  const sent: string[] = [];
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (MESSAGE_ROUTE.test(pathname)) sent.push(`${request.method()} ${pathname}`);
  });
  return sent;
}
