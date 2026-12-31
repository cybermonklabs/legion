import { appendFileSync, existsSync, fstatSync, statSync } from "node:fs";
import { basename, extname, join, normalize } from "node:path";

import { webDistOf } from "../harness-processes";
import { stubListening } from "./origin";

const dist = webDistOf("a");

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
  ".webmanifest": "application/manifest+json",
  ".woff": "font/woff",
  ".woff2": "font/woff2",
};

if (!existsSync(join(dist, "index.html"))) {
  throw new Error(
    `The stubbed layer serves ${dist}, which holds no index.html. Build the SPA first: ` +
      "`bun run build:web:test` in packages/dispatch, which `bun run e2e:stub` does for you."
  );
}

function fileFor(path: string): string | undefined {
  const within = normalize(path);
  if (within.includes("..")) return undefined;
  const file = join(dist, within);
  if (!file.startsWith(`${dist}/`)) return undefined;
  const seen = statSync(file, { throwIfNoEntry: false });
  if (seen === undefined || !seen.isFile()) return undefined;
  return file;
}

function takesTheDocument(path: string): boolean {
  if (path === "/assets" || path.startsWith("/assets/")) return false;
  if (path === "/issues" || path.startsWith("/issues/")) return true;
  return !basename(path).includes(".");
}

const recordedRoutes = /^\/(api|auth)(\/|$)/;

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  fetch(request) {
    const path = new URL(request.url).pathname;
    const probe = request.headers.get("x-stub-probe");
    const outputs = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
    if (probe !== null && outputs) {
      const kind = path === "/" || takesTheDocument(path) ? "document" : "asset";
      appendFileSync(join(outputs, "stub-asset-probe.log"), `${Date.now()} ${probe} ${kind} ${path}\n`);
    }
    if (recordedRoutes.test(path)) {
      return new Response(
        `${path} is the server's to answer and this one answers no API route. A row's own ` +
          "recording answers `/api/v1/**`, the reads of `/api/v2/**`, `/api/github/**` and " +
          "`/auth/whoami` through the row's replay (e2e/stub/replay.ts), so a request for one " +
          "of those that reaches here is one no fixture caught: the row's fixture was not " +
          "installed, or it was installed after the request was made. Every other path under " +
          "`/api` or `/auth`, a " +
          "write to `/api/v2` among them, no recording answers at all, and " +
          "a document in its place would be parsed as JSON somewhere far from this cause.\n",
        { headers: { "content-type": "text/plain; charset=utf-8" }, status: 404 }
      );
    }
    const found = path === "/" ? join(dist, "index.html") : fileFor(path);
    if (found === undefined && !takesTheDocument(path)) {
      return new Response("not found\n", {
        headers: { "content-type": "text/plain; charset=utf-8" },
        status: 404,
      });
    }
    const file = found ?? join(dist, "index.html");
    return new Response(Bun.file(file), {
      headers: {
        "cache-control":
          extname(file) === ".html" ? "no-cache" : "public, max-age=31536000, immutable",
        "content-type": contentTypes[extname(file)] ?? "application/octet-stream",
      },
    });
  },
});

const listening = `dispatch stub static server: listening ${server.url} over ${dist}`;
if (!stubListening.test(listening)) throw new Error(`stubListening does not match: ${listening}`);
console.log(listening);

const stdin = fstatSync(0);
if (stdin.isFIFO() || stdin.isSocket()) {
  process.stdin.on("data", () => {});
  process.stdin.once("end", () => process.exit(0));
}
