/** The preview's tailnet door: `tailscale serve` sends https://$PREVIEW_HOST/ to this listener on
 *  127.0.0.1:$PREVIEW_PROXY_PORT, which forwards it to the dev sign-in server at its own loopback
 *  origin, $PREVIEW_TARGET. Under dev sign-in the server answers only its own Host, takes a write
 *  only from its own Origin, and refuses a sign-in that carries a forwarding header
 *  (packages/envoy/internal/dispatch/routes/devsignin.go), so this proxy sends the target's Host,
 *  drops the forwarding headers `tailscale serve` adds, rewrites the page's Origin to the target's,
 *  and turns a redirect to the target's origin into a path. Another Host is answered 421.
 *
 *  Dev sign-in lets whoever reaches it sign in as any person it names, and the node's tag is
 *  reached by more than members' own devices (README.md, "Who reaches it"). So the proxy answers
 *  only a request that carries `Tailscale-User-Login`: `tailscale serve` deletes any value a client
 *  sends and sets it only for a member's own device, never for a tagged node or a source behind a
 *  subnet router (tailscale ipn/ipnlocal/serve.go, addTailscaleIdentityHeaders). Any other request
 *  is answered 403 MEMBER_DEVICE_ONLY. */
import {
  forwardedHeaders,
  isWebSocketUpgrade,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
} from "../http-relay";

function required(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is required`);
  return value;
}

const target = new URL(required("PREVIEW_TARGET"));
const host = required("PREVIEW_HOST").toLowerCase();
const origin = `https://${host}`;
/** `devsignin.go`'s forwarding headers; `tailscale serve` also adds its identity headers,
 *  `Tailscale-User-*`, which are dropped as well. */
const forwarding: Record<string, true> = {
  forwarded: true,
  via: true,
  "x-forwarded-for": true,
  "x-forwarded-host": true,
  "x-forwarded-proto": true,
  "x-real-ip": true,
};

const listener = Bun.serve<RelaySocket>({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: Number(required("PREVIEW_PROXY_PORT")),
  async fetch(request, server) {
    const asked = (request.headers.get("host") ?? "").toLowerCase();
    if (asked !== host) {
      return Response.json(
        { code: "HOST_MISMATCH", error: `request Host ${JSON.stringify(asked)} is not ${host}` },
        { status: 421 }
      );
    }
    if (!request.headers.get("tailscale-user-login")) {
      return Response.json(
        {
          code: "MEMBER_DEVICE_ONLY",
          error: "the preview answers a tailnet member's own device alone",
        },
        { status: 403 }
      );
    }
    const websocket = isWebSocketUpgrade(request);
    const url = upstreamUrl(request, target, websocket);
    const headers = forwardedHeaders(request.headers, websocket);
    for (const name of [...headers.keys()]) {
      if (forwarding[name] || name.startsWith("tailscale-")) headers.delete(name);
    }
    if (headers.get("origin") === origin) headers.set("origin", target.origin);
    if (websocket) {
      const upgraded = server.upgrade(request, {
        data: { headers: Object.fromEntries(headers), pending: [], url: url.href },
      });
      return upgraded ? undefined : new Response("WebSocket upgrade failed", { status: 400 });
    }
    const relayed = await relayHttp(request, url, headers, await requestBody(request));
    const location = relayed.headers.get("location") ?? "";
    if (!location.startsWith(`${target.origin}/`)) return relayed;
    const rewritten = new Headers(relayed.headers);
    rewritten.set("location", location.slice(target.origin.length));
    return new Response(relayed.body, {
      headers: rewritten,
      status: relayed.status,
      statusText: relayed.statusText,
    });
  },
  websocket: relayWebSocket(),
});

console.log(
  `preview proxy on http://${listener.hostname}:${listener.port} for ${target.origin}, answering ${host}`
);
