import { IDEMPOTENCY_KEY_HEADER, IDEMPOTENCY_KEY_IN_FLIGHT } from "@legion/contracts";

export interface KeyedLayerOptions {
  readonly judged?: (response: Response) => boolean;
  readonly namesNoKey?: true | ((request: number) => boolean);
}

export function keyedLayer<Args extends [Request | string | URL, ...unknown[]]>(
  answer: (...args: Args) => Response | Promise<Response>,
  options: KeyedLayerOptions = {}
): (...args: Args) => Promise<Response> {
  const judged = options.judged ?? ((response: Response) => response.ok);
  const namesNoKey = options.namesNoKey;
  let keyed = 0;
  return async (...args) => {
    const [input, init] = args;
    const sent =
      input instanceof Request
        ? input.headers
        : new Headers((init as RequestInit | undefined)?.headers);
    const key = sent.get(IDEMPOTENCY_KEY_HEADER) ?? "";
    const request = key === "" ? 0 : ++keyed;
    const response = await answer(...args);
    const unkeyed = typeof namesNoKey === "function" ? namesNoKey(request) : namesNoKey === true;
    if (
      key === "" ||
      unkeyed ||
      !judged(response) ||
      response.headers.has(IDEMPOTENCY_KEY_HEADER)
    ) {
      return response;
    }
    const headers = new Headers(response.headers);
    headers.set(IDEMPOTENCY_KEY_HEADER, key);
    return new Response(response.body, {
      status: response.status,
      statusText: response.statusText,
      headers,
    });
  };
}

export function keyInFlight(): Response {
  return Response.json(
    { code: IDEMPOTENCY_KEY_IN_FLIGHT, error: "an earlier request with this key is still running" },
    { status: 409, headers: { "Retry-After": "1" } }
  );
}

export function hang<T = Response>(signal: AbortSignal | null | undefined): Promise<T> {
  const { promise, reject } = Promise.withResolvers<T>();
  if (signal?.aborted) reject(signal.reason);
  else signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
  return promise;
}
