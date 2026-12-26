import {
  forwardedHeaders,
  isWebSocketUpgrade,
  openUpstream,
  type RelaySocket,
  refusalOf,
  relayHttp,
  relaySocketHandler,
  requestBody,
  upstreamUrl,
} from "./http-relay";

export async function startProbeProxy(origin: string): Promise<{
  readonly origin: string;
  permitVersion(path: string): void;
  stop(): Promise<void>;
}> {
  const upstream = new URL(origin);
  if (
    upstream.protocol !== "http:" ||
    upstream.hostname !== "127.0.0.1" ||
    upstream.username !== "" ||
    upstream.password !== "" ||
    upstream.pathname !== "/" ||
    upstream.search !== "" ||
    upstream.hash !== ""
  ) {
    throw new Error("the probe relay requires a loopback HTTP origin");
  }
  let permitted: string | undefined;
  const server = Bun.serve<RelaySocket>({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request, local) {
      const socketRequest = isWebSocketUpgrade(request);
      const url = upstreamUrl(request, upstream.origin, socketRequest);
      const headers = forwardedHeaders(request.headers, socketRequest);
      if (headers.get("origin") === local.url.origin) headers.set("origin", upstream.origin);
      if (socketRequest) {
        const socketHeaders = Object.fromEntries(headers);
        const attempt = openUpstream(url.href, socketHeaders);
        let socket: Awaited<typeof attempt.opened>;
        try {
          socket = await attempt.opened;
        } catch (error) {
          const refusal = await refusalOf(url.href, socketHeaders);
          return refusal ?? new Response(String(error), { status: 502 });
        }
        if (
          local.upgrade(request, {
            data: { url: url.href, headers: socketHeaders, pending: [], opened: attempt },
          })
        ) {
          return;
        }
        socket.close();
        return new Response("socket upgrade failed", { status: 500 });
      }
      const response = await relayHttp(request, url, headers, await requestBody(request));
      if (
        new URL(request.url).pathname !== permitted ||
        request.headers.get("sec-fetch-dest") !== "iframe"
      ) {
        return response;
      }
      const responseHeaders = new Headers(response.headers);
      if (
        response.status !== 200 ||
        !/^text\/html(?:;|$)/i.test(responseHeaders.get("content-type") ?? "") ||
        !/^inline(?:;|$)/i.test(responseHeaders.get("content-disposition") ?? "") ||
        responseHeaders.get("content-security-policy") !==
          "sandbox allow-scripts; frame-ancestors 'self'"
      ) {
        return new Response("the local version response did not have the expected sandbox", {
          status: 502,
        });
      }
      responseHeaders.delete("content-security-policy");
      return new Response(response.body, {
        status: response.status,
        statusText: response.statusText,
        headers: responseHeaders,
      });
    },
    websocket: relaySocketHandler(),
  });
  return {
    origin: server.url.origin,
    permitVersion: (path) => {
      if (!/^\/api\/v2\/artifacts\/[^/]+\/versions\/2\/page$/.test(path)) {
        throw new Error("the probe relay only permits one synthetic second-version path");
      }
      permitted = path;
    },
    stop: async () => {
      await server.stop(true);
    },
  };
}
