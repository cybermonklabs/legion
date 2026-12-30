import {
  forwardedHeaders,
  isWebSocketUpgrade,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
} from "./http-relay";
import { throwawayCertificate } from "./throwaway-certificate";

const [upstreamPort, ...hosts] = process.argv.slice(2);
if (upstreamPort === undefined || !/^[1-9][0-9]{0,4}$/.test(upstreamPort) || hosts.length === 0) {
  console.error("usage: bun e2e/served-hosts-proxy.ts <upstream port> <host>...");
  process.exit(2);
}
const upstream = `http://127.0.0.1:${upstreamPort}`;

const listener = Bun.serve<RelaySocket>({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: 0,
  tls: throwawayCertificate(hosts),
  async fetch(request, server) {
    const websocket = isWebSocketUpgrade(request);
    const url = upstreamUrl(request, upstream, websocket);
    const headers = forwardedHeaders(request.headers, websocket);
    const host = request.headers.get("host");
    if (host !== null) headers.set("host", host);
    if (websocket) {
      const upgraded = server.upgrade(request, {
        data: { headers: Object.fromEntries(headers), pending: [], url: url.href },
      });
      return upgraded ? undefined : new Response("WebSocket upgrade failed", { status: 400 });
    }
    return relayHttp(request, url, headers, await requestBody(request));
  },
  websocket: relayWebSocket(),
});

console.log(`served-hosts proxy listening port=${listener.port} upstream=${upstream}`);
