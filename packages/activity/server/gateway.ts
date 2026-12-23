import { apiProblem } from "./api-problem";

const hopByHop = [
  "connection",
  "keep-alive",
  "proxy-authenticate",
  "proxy-authorization",
  "te",
  "trailer",
  "transfer-encoding",
  "upgrade",
];

function forwardHeaders(original: Headers) {
  const headers = new Headers(original);
  for (const name of headers.get("Connection")?.split(",") ?? []) headers.delete(name.trim());
  for (const name of hopByHop) headers.delete(name);
  return headers;
}

export function createGateway(
  origin: string,
  upstreamFetch: (url: URL, init: RequestInit) => Promise<Response> = fetch
) {
  const target = new URL(origin);
  if (
    target.protocol !== "http:" ||
    target.hostname !== "127.0.0.1" ||
    target.username ||
    target.password
  ) {
    throw new Error("The Activity gateway requires an HTTP upstream on 127.0.0.1.");
  }
  return async (request: Request) => {
    const incoming = new URL(request.url);
    const upstream = new URL(target);
    upstream.pathname = incoming.pathname;
    upstream.search = incoming.search;
    const headers = forwardHeaders(request.headers);
    headers.delete("Host");
    headers.set("Accept-Encoding", "identity");
    const deadline = AbortSignal.timeout(incoming.pathname === "/api/ask" ? 190_000 : 100_000);
    try {
      const response = await upstreamFetch(upstream, {
        method: request.method,
        headers,
        body: request.body,
        signal: AbortSignal.any([request.signal, deadline]),
        redirect: "manual",
      });
      if (
        incoming.pathname.startsWith("/api/") &&
        !response.ok &&
        !response.headers.get("Content-Type")?.includes("application/json")
      ) {
        await response.body?.cancel().catch(() => undefined);
        return apiProblem(502, "upstream", "Activity returned no API error details. Try again.");
      }
      // Keep API headers behind the body so an upstream restart during a read is still a JSON error.
      if (
        incoming.pathname.startsWith("/api/") &&
        response.headers.get("Content-Type")?.includes("application/json")
      ) {
        return new Response(await response.arrayBuffer(), {
          status: response.status,
          headers: forwardHeaders(response.headers),
        });
      }
      return new Response(response.body, {
        status: response.status,
        headers: forwardHeaders(response.headers),
      });
    } catch (error) {
      if (!request.signal.aborted)
        console.error(
          `Activity gateway ${request.method} ${incoming.pathname}: ${error instanceof Error ? error.name : "request failed"}`
        );
      if (deadline.aborted)
        return apiProblem(
          504,
          "deadline",
          "Activity did not respond before the request timed out."
        );
      return apiProblem(502, "upstream", "The Activity app is not reachable. Try again.");
    }
  };
}

if (import.meta.main) {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: Number(process.env.ACTIVITY_GATEWAY_PORT ?? 8789),
    idleTimeout: 0,
    fetch: createGateway(process.env.ACTIVITY_UPSTREAM_URL ?? "http://127.0.0.1:8788"),
  });
  console.log(`Activity gateway listening on ${server.url}`);
}
