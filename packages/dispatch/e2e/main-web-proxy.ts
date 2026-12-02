// The `main` side of the rows that read this part's pages against `main`'s in one run, on one
// seed (dispatch://INFRA-6758, c-fixes rows 29 and 31): one loopback origin whose pages come from
// a web build of `main` and whose every other request is the server under test's own, so one
// browser drives two web builds against one database.
//
//   bun e2e/main-web-proxy.ts <web dist of main> <upstream origin>
//
// It listens on a port the OS chooses and prints, once it serves:
//   main-web proxy listening port=<port> dist=<dir> upstream=<origin>
// the line e2e/main-web.ts reads the port from.
//
// A request whose path names a file of the dist is answered from the dist; every other request is
// forwarded to the upstream, and an answer the upstream draws as a page (`text/html`) is answered
// with the dist's own `index.html`. So the upstream decides which request is a page - its routes,
// its redirects and its sign-in fence are untouched - and which build draws that page is this
// proxy's. The websocket relay is e2e/http-relay.ts's, as the harness's two proxies use it.
//
// The page's cookies are the upstream's: a cookie set for 127.0.0.1 carries to every port of it,
// so the run's sign-in (`e2e/users.ts`) reaches this origin with nothing more.
import { existsSync, readFileSync, statSync } from "node:fs";
import { join, resolve, sep } from "node:path";

import {
  forwardedHeaders,
  isWebSocketUpgrade,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
} from "./http-relay";

const [distArgument, upstreamArgument] = process.argv.slice(2);
if (distArgument === undefined || upstreamArgument === undefined) {
  console.error("usage: bun e2e/main-web-proxy.ts <web dist of main> <upstream origin>");
  process.exit(2);
}
const dist = resolve(distArgument);
const indexPath = join(dist, "index.html");
if (!existsSync(indexPath)) {
  console.error(`main-web proxy: ${indexPath} does not exist, so the dist holds no page to serve`);
  process.exit(2);
}
/** The dist's own page, read once: no build happens while a run reads it. */
const index = readFileSync(indexPath);
const target = new URL(upstreamArgument);

/** The file of the dist `pathname` names, or undefined where it names none. The path is read
 *  inside the dist alone, so a `..` in it reaches nothing above. */
function fileOf(pathname: string): string | undefined {
  let decoded: string;
  try {
    decoded = decodeURIComponent(pathname);
  } catch {
    return undefined;
  }
  const path = join(dist, decoded);
  if (path !== dist && !path.startsWith(dist + sep)) return undefined;
  return statSync(path, { throwIfNoEntry: false })?.isFile() === true ? path : undefined;
}

const listener = Bun.serve<RelaySocket>({
  hostname: "127.0.0.1",
  // A request the server under test is slow to answer sends nothing while it waits, and Bun's
  // default 10 s idle timeout would cut it; the browser and the server keep their own deadlines.
  idleTimeout: 0,
  port: 0,
  async fetch(request, server) {
    const websocket = isWebSocketUpgrade(request);
    if (!websocket && (request.method === "GET" || request.method === "HEAD")) {
      const file = fileOf(new URL(request.url).pathname);
      if (file !== undefined) return new Response(Bun.file(file));
    }
    // The upstream sees its own Host (the fetch sets it from the URL). The page's origin is this
    // proxy's port, which the server under test reads as another origin, so a write of the page
    // is forwarded as the same-origin request it is.
    const headers = forwardedHeaders(request.headers, websocket);
    if (headers.get("origin") === browserOrigin) headers.set("origin", target.origin);
    if (websocket) {
      const upgraded = server.upgrade(request, {
        data: {
          headers: Object.fromEntries(headers),
          pending: [],
          url: upstreamUrl(request, target, true).href,
        },
      });
      return upgraded ? undefined : new Response("WebSocket upgrade failed", { status: 400 });
    }
    const answer = await relayHttp(
      request,
      upstreamUrl(request, target, false),
      headers,
      await requestBody(request)
    );
    if ((answer.headers.get("content-type") ?? "").split(";")[0]?.trim() !== "text/html") {
      return answer;
    }
    await answer.body?.cancel();
    const page = new Headers(answer.headers);
    // The bytes are this dist's, so the upstream's length, coding and validators describe none
    // of them.
    for (const header of ["content-length", "content-encoding", "etag", "last-modified"]) {
      page.delete(header);
    }
    return new Response(request.method === "HEAD" ? null : index, {
      headers: page,
      status: answer.status,
      statusText: answer.statusText,
    });
  },
  websocket: relayWebSocket(),
});

// Set before any request can arrive: a handler runs on a later turn of the event loop.
const browserOrigin = `http://127.0.0.1:${listener.port}`;
console.log(
  `main-web proxy listening port=${listener.port} dist=${dist} upstream=${target.origin}`
);
