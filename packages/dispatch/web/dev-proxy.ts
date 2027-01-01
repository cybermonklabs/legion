/**
 * The Vite dev server's proxy to the Dispatch API the page talks to. `DISPATCH_API` names it:
 * the fake of `e2e/fake/server.ts` (`bun run ui` sets it), or a running Dispatch, such as the
 * one `bun run dispatch:local` prints. Unset, it is a local Dispatch on port 8766, as the
 * server's guide starts one.
 *
 * The page stays on the Vite origin, so the proxy presents each request from that page as the
 * service's own: its `Host` (else 421 HOST_MISMATCH), its `Origin` on a write and on the live
 * socket (else 403 ORIGIN_REFUSED), and a redirect to the service's origin, such as dev
 * sign-in's, as a path on the Vite origin. From a loopback peer it adds no forwarding header,
 * which dev sign-in refuses.
 *
 * Only the Vite page's own `Origin` becomes the service's, and only on a host Vite serves by
 * default: `localhost`, a `.localhost` name or an IP address, which a DNS-rebinding site cannot
 * take (Vite checks the `Host` of a request, not of a socket upgrade). A request with any other
 * `Origin`, such as a write from another site in the same browser, reaches the service with that
 * `Origin` unchanged, so the service's own check refuses it.
 *
 * Every connection to the service comes from Vite, a loopback peer, so a request from another
 * machine (Vite started with `--host`) carries `X-Forwarded-For` with its address, and dev
 * sign-in refuses it as it refuses that peer itself.
 */

import type { ClientRequest, IncomingMessage } from "node:http";
import { isIP } from "node:net";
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

/** Whether Vite serves `host` (a `Host` value) without an `allowedHosts` entry: `localhost`, a
 *  `.localhost` name, or an IP address. */
export function defaultViteHost(host: string): boolean {
  const name = URL.canParse(`http://${host}`) ? new URL(`http://${host}`).hostname : "";
  if (name === "localhost" || name.endsWith(".localhost")) return true;
  return isIP(name.replace(/^\[(.*)\]$/u, "$1")) !== 0;
}

/** Whether the request comes from a page of the Vite origin it was sent to. */
export function fromThePage(request: IncomingMessage): boolean {
  const origin = request.headers.origin;
  const host = request.headers.host;
  if (origin === undefined || host === undefined || !defaultViteHost(host)) return false;
  const scheme = (request.socket as TLSSocket).encrypted === true ? "https" : "http";
  return origin === `${scheme}://${host}`;
}

export function loopbackPeer(address: string | undefined): boolean {
  return address !== undefined && /^(127\.|::1$|::ffff:127\.)/u.test(address);
}

/** The path on the Vite origin that a redirect to the service's `location` names, or undefined
 *  where it names another origin, or a path a browser would read as another host (`//host`,
 *  `/\host`). */
export function pathOnThePage(location: string | undefined, origin: string): string | undefined {
  if (location !== origin && location?.startsWith(`${origin}/`) !== true) return undefined;
  const path = location.slice(origin.length) || "/";
  return /^\/[\\/]/u.test(path) ? undefined : path;
}

/** The headers the proxy sets on a request to the service at `origin`. */
export function presentedHeaders(
  incoming: IncomingMessage,
  origin: string
): Record<string, string> {
  const headers: Record<string, string> = {};
  if (fromThePage(incoming)) headers.origin = origin;
  const peer = incoming.socket.remoteAddress;
  if (!loopbackPeer(peer)) headers["x-forwarded-for"] = peer ?? "unknown";
  return headers;
}

function presented(outgoing: ClientRequest, incoming: IncomingMessage, origin: string): void {
  for (const [name, value] of Object.entries(presentedHeaders(incoming, origin))) {
    outgoing.setHeader(name, value);
  }
}

export function dispatchProxy(origin: string): Record<string, ProxyOptions> {
  const forward: ProxyOptions = {
    changeOrigin: true,
    configure(proxy) {
      proxy.on("proxyReq", (outgoing, incoming) => presented(outgoing, incoming, origin));
      proxy.on("proxyReqWs", (outgoing, incoming) => presented(outgoing, incoming, origin));
      proxy.on("proxyRes", (response) => {
        const path = pathOnThePage(response.headers.location, origin);
        if (path !== undefined) response.headers.location = path;
      });
    },
    cookieDomainRewrite: "",
    target: origin,
  };
  return { "/api": forward, "/auth": forward, "/ws": { ...forward, ws: true } };
}
