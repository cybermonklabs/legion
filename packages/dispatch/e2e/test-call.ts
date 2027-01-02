import type { APIRequestContext } from "@playwright/test";

/**
 * The mark of a request that a test sends itself. A route that has ended answers only such a request,
 * and answers the page and each program with the 410 of production
 * (`packages/envoy/internal/dispatch/testcall`). So no request of a page may carry it: give it to no
 * `extraHTTPHeaders` of a browser context.
 *
 * @internal
 */
export const testCall = { "X-Dispatch-Test-Call": "1" } as const;

const marked = new WeakSet<APIRequestContext>();

/**
 * Marks each request that a test sends through `requests`, which is `context.request` or
 * `page.request`. The pages of the context send their own requests without it.
 *
 * @internal
 */
export function markTestCalls(requests: APIRequestContext): void {
  if (marked.has(requests)) return;
  marked.add(requests);
  const send = requests.fetch.bind(requests);
  requests.fetch = (target, options) => {
    const own = options?.headers ?? (typeof target === "string" ? {} : target.headers());
    return send(target, { ...options, headers: { ...own, ...testCall } });
  };
}
