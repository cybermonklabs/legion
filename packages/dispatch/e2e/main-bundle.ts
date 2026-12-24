import { statSync } from "node:fs";
import { basename, extname, join, normalize, resolve } from "node:path";

import {
  forwardedHeaders,
  isWebSocketUpgrade,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
} from "./http-relay";

function required(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "") throw new Error(`${name} must be set`);
  return value;
}

const dist = resolve(required("DISPATCH_E2E_MAIN_WEB_DIST"));
if (statSync(join(dist, "index.html"), { throwIfNoEntry: false })?.isFile() !== true) {
  throw new Error(
    `DISPATCH_E2E_MAIN_WEB_DIST names ${dist}, which holds no index.html: build the dashboard at ` +
      "the merge base (`bun install && bun run build:web` in its packages/dispatch) and name " +
      "that build's web/dist"
  );
}
const target = new URL(required("DISPATCH_E2E_MAIN_TARGET"));

const serverRoots = ["/api", "/v1", "/auth", "/ws", "/healthz"];

const contentTypes: Readonly<Record<string, string>> = {
  ".css": "text/css; charset=utf-8",
  ".html": "text/html; charset=utf-8",
  ".ico": "image/x-icon",
  ".js": "text/javascript; charset=utf-8",
  ".json": "application/json",
  ".map": "application/json",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".txt": "text/plain; charset=utf-8",
  ".woff": "font/woff",
  ".woff2": "font/woff2",
};

function under(path: string, roots: readonly string[]): boolean {
  return roots.some((root) => path === root || path.startsWith(`${root}/`));
}

function fileFor(path: string): string | undefined {
  const file = join(dist, path);
  if (!file.startsWith(`${dist}/`)) return undefined;
  return statSync(file, { throwIfNoEntry: false })?.isFile() === true ? file : undefined;
}

function takesTheDocument(path: string): boolean {
  if (under(path, ["/assets"])) return false;
  if (under(path, ["/issues"]) || path.startsWith("/people/")) return true;
  return !basename(path).includes(".");
}

function served(path: string): Response {
  const asked = path === "/" ? "/index.html" : path;
  const file = fileFor(asked) ?? (takesTheDocument(asked) ? join(dist, "index.html") : undefined);
  if (file === undefined) {
    return new Response("not found\n", {
      headers: { "content-type": "text/plain; charset=utf-8" },
      status: 404,
    });
  }
  return new Response(Bun.file(file), {
    headers: {
      "cache-control":
        extname(file) === ".html" ? "no-cache" : "public, max-age=31536000, immutable",
      "content-type": contentTypes[extname(file)] ?? "application/octet-stream",
    },
  });
}

const listener = Bun.serve<RelaySocket>({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: 0,
  async fetch(request, server) {
    const path = normalize(`/${new URL(request.url).pathname}`);
    if (!under(path, serverRoots)) return served(path);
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
    return relayHttp(request, url, headers, await requestBody(request));
  },
  websocket: relayWebSocket(),
});

const browserOrigin = listener.url.origin;
console.log(`main bundle on ${browserOrigin} for ${target.origin} over ${dist}`);
