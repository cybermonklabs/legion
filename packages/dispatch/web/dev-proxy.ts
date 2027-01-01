/**
 * The Vite dev server's proxy to the Dispatch API the page talks to. `DISPATCH_API` names it:
 * the fake of `e2e/fake/server.ts` (`bun run ui` sets it), or a running Dispatch, such as the
 * one `bun run dispatch:local` prints. Unset, it is a local Dispatch on port 8766, as the
 * server's guide starts one.
 *
 * The page stays on the Vite origin, so the proxy presents each request from that page as the
 * service's own: its `Host` (else 421 HOST_MISMATCH), its `Origin` on a write and on the live
 * socket (else 403 ORIGIN_REFUSED), and a redirect to the service's origin, such as dev
 * sign-in's, as a path on the Vite origin. It adds no forwarding header, which dev sign-in
 * refuses.
 *
 * Only the Vite page's own `Origin` becomes the service's. A request with any other `Origin`,
 * such as a write from another site in the same browser, reaches the service with that `Origin`
 * unchanged, so the service's own check refuses it.
 */

import type { IncomingMessage } from "node:http";
import type { TLSSocket } from "node:tls";
import type { ProxyOptions } from "vite";

export const LOCAL_DISPATCH = "http://127.0.0.1:8766";

export function dispatchApiOrigin(value: string | undefined): string {
  const given = value?.trim() ?? "";
  if (given === "") return LOCAL_DISPATCH;
  const url = URL.canParse(given) ? new URL(given) : undefined;
  if (url === undefined || (url.protocol !== "http:" && url.protocol !== "https:")) {
    throw new Error(`DISPATCH_API must be an http or https origin, not ${given}`);
  }
  return url.origin;
}

/** Whether the request comes from a page of the Vite origin it was sent to. */
function fromThePage(request: IncomingMessage): boolean {
  const origin = request.headers.origin;
  const host = request.headers.host;
  if (origin === undefined || host === undefined) return false;
  const scheme = (request.socket as TLSSocket).encrypted === true ? "https" : "http";
  return origin === `${scheme}://${host}`;
}

export function dispatchProxy(origin: string): Record<string, ProxyOptions> {
  const forward: ProxyOptions = {
    changeOrigin: true,
    configure(proxy) {
      proxy.on("proxyReq", (outgoing, incoming) => {
        if (fromThePage(incoming)) outgoing.setHeader("origin", origin);
      });
      proxy.on("proxyReqWs", (outgoing, incoming) => {
        if (fromThePage(incoming)) outgoing.setHeader("origin", origin);
      });
      proxy.on("proxyRes", (response) => {
        const location = response.headers.location;
        if (location === origin || location?.startsWith(`${origin}/`) === true) {
          response.headers.location = location.slice(origin.length) || "/";
        }
      });
    },
    cookieDomainRewrite: "",
    target: origin,
  };
  return { "/api": forward, "/auth": forward, "/ws": { ...forward, ws: true } };
}
