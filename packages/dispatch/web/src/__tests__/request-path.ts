export function requestPath(input: RequestInfo | URL, method: string | undefined): string {
  const address = input instanceof Request ? input.url : String(input);
  const url = new URL(address, method === "DELETE" ? undefined : document.baseURI);
  if (url.origin !== location.origin) throw new Error(`Unexpected request origin ${url.origin}`);
  return url.pathname + url.search;
}
