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

export function defaultViteHost(host: string): boolean {
  const name = URL.canParse(`http://${host}`) ? new URL(`http://${host}`).hostname : "";
  if (name === "localhost" || name.endsWith(".localhost")) return true;
  return isIP(name.replace(/^\[(.*)\]$/u, "$1")) !== 0;
}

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

const PAGES = ["http://one.invalid", "http://two.invalid"];

export function pathOnThePage(location: string | undefined, origin: string): string | undefined {
  if (location !== origin && location?.startsWith(`${origin}/`) !== true) return undefined;
  const path = location.slice(origin.length) || "/";
  if (!path.startsWith("/")) return undefined;
  const stays = PAGES.every(
    (page) => URL.canParse(path, page) && new URL(path, page).origin === page
  );
  return stays ? path : undefined;
}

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

export function dispatchProxy(origin: string): Record<string, ProxyOptions> {
  const forward: ProxyOptions = {
    bypass(incoming) {
      Object.assign(incoming.headers, presentedHeaders(incoming, origin));
    },
    changeOrigin: true,
    configure(proxy) {
      proxy.on("proxyReqWs", (outgoing: ClientRequest, incoming) => {
        for (const [name, value] of Object.entries(presentedHeaders(incoming, origin))) {
          outgoing.setHeader(name, value);
        }
      });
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
