import { baseUrl } from "./api";
import { harnessPorts } from "./harness-ports";
import {
  forwardedHeaders,
  isWebSocketUpgrade,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
  withPolicyAt,
} from "./http-relay";
import { plainHttpOriginAt } from "./plain-http-origin";

const target = new URL(baseUrl);

const listener = Bun.serve<RelaySocket>({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: harnessPorts().plainHttp.port,
  async fetch(request, server) {
    const host = request.headers.get("host") ?? "";
    if (host.toLowerCase() !== browserHost) {
      return Response.json(
        {
          code: "HOST_MISMATCH",
          error: `request Host ${JSON.stringify(host)} is not the plain-HTTP origin ${JSON.stringify(browserHost)}`,
        },
        { status: 421 }
      );
    }
    const websocket = isWebSocketUpgrade(request);
    const url = upstreamUrl(request, target, websocket);
    const headers = forwardedHeaders(request.headers, websocket);
    if (headers.get("origin") === browserOrigin) headers.set("origin", target.origin);
    if (websocket) {
      const upgraded = server.upgrade(request, {
        data: { headers: Object.fromEntries(headers), pending: [], url: url.href },
      });
      return upgraded ? undefined : new Response("WebSocket upgrade failed", { status: 400 });
    }
    return withPolicyAt(
      browserHost,
      target.host,
      await relayHttp(request, url, headers, await requestBody(request))
    );
  },
  websocket: relayWebSocket(),
});

const browserOrigin = plainHttpOriginAt(Number(listener.url.port));
const browserHost = new URL(browserOrigin).host;
console.log(`plain-HTTP proxy on ${browserOrigin} for ${target.origin}`);
