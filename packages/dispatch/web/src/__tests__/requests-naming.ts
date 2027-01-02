/** The requests among `calls` whose URL or text body holds `value`, plain or URL-encoded. */
export function requestsNaming(
  calls: readonly Parameters<typeof fetch>[],
  value: string
): string[] {
  return calls
    .map(([input, init]) => {
      const url = input instanceof Request ? input.url : String(input);
      const body = typeof init?.body === "string" ? init.body : "";
      return `${url} ${body}`;
    })
    .filter((sent) => sent.includes(value) || sent.includes(encodeURIComponent(value)));
}

/**
 * Waits in real time long enough for a drawn agent name to start its title lookup, so a test can
 * read that no request named a session. A request that is absent gives no fact to wait for.
 */
export function titleLookupsStarted(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 300);
  return promise;
}
