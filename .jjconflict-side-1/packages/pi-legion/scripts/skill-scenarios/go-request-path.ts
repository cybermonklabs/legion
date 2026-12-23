/**
 * A request's path as Go's net/http reads it, for the stand-ins of the two Go servers a run meets:
 * Dispatch (dispatch-replay.ts, replay-writes.ts), whose routes net/http's server serves
 * (packages/envoy/cmd/dispatch/conn_age.go newHTTPServer), and the Legion daemon
 * (daemon-standin.ts; packages/daemon/internal/api/server.go). The server reads a request's target
 * with url.ParseRequestURI (net/http's request.go readRequest), which unescapes the path (net/url's
 * url.go unescape): each `%` starts two hex digits, the byte they name, and a path holding a `%`
 * that two hex digits do not follow is refused before any handler or mux sees the request,
 * answered 400 in plain text (net/http's server.go conn.serve). A query is not unescaped there, so
 * no query is refused so.
 */

const decoder = new TextDecoder();

/** The segments of `pathname`, a request's path, from the one after its leading slash, each
 *  unescaped as net/url unescapes a path, after the split, so an escaped slash stays inside its
 *  segment as Go's mux matches it: each `%XX` the byte it names, the bytes read as UTF-8. Undefined
 *  where a `%` is not followed by two hex digits, a path net/http refuses (`badRequestPath`). A
 *  byte that is no UTF-8 Go keeps as it is, and here it reads as U+FFFD, which no issue key, id or
 *  slug of Dispatch or the daemon holds, so it names no object either way. */
export function goPathSegments(pathname: string): string[] | undefined {
  if (/%(?![0-9A-Fa-f]{2})/.test(pathname)) return undefined;
  return pathname
    .split("/")
    .slice(1)
    .map((segment) =>
      segment.replace(/(?:%[0-9A-Fa-f]{2})+/g, (run) =>
        decoder.decode(
          Uint8Array.from(run.slice(1).split("%"), (pair) => Number.parseInt(pair, 16))
        )
      )
    );
}

/** net/http's answer to a request whose path it cannot unescape (conn.serve): 400, `400 Bad
 *  Request` in plain text, and the connection closed. */
export function badRequestPath(): Response {
  return new Response("400 Bad Request", {
    status: 400,
    headers: { "content-type": "text/plain; charset=utf-8", connection: "close" },
  });
}
