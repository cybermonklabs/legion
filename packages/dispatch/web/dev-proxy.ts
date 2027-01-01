/**
 * The Vite dev server's proxy to the Dispatch API the page talks to. `DISPATCH_API` names it:
 * the fake of `e2e/fake/server.ts` (`bun run ui` sets it), or a running Dispatch, such as the
 * one `bun run dispatch:local` prints. Unset, it is a local Dispatch on port 8766, as the
 * server's guide starts one.
 *
 * The page stays on the Vite origin, so the proxy presents each request as the service's own:
 * its `Host` (else 421 HOST_MISMATCH), its `Origin` on a write and on the live socket (else 403
 * ORIGIN_REFUSED), and a redirect to the service's origin, such as dev sign-in's, as a path on
 * the Vite origin. It adds no forwarding header, which dev sign-in refuses.
 */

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

export function dispatchProxy(origin: string): Record<string, ProxyOptions> {
  const forward: ProxyOptions = {
    changeOrigin: true,
    configure(proxy) {
      proxy.on("proxyReq", (request) => {
        if (request.hasHeader("origin")) request.setHeader("origin", origin);
      });
      proxy.on("proxyReqWs", (request) => {
        request.setHeader("origin", origin);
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
