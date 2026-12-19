import type { BrowserContext, Page } from "@playwright/test";

import { isLiveSocketUrl } from "./live-socket-watch";

/** `value` with every display tree taken out, at any depth: each member whose name ends `_tree`
 *  or `_trees` (`components_reason_tree`, `selected_trees`, a handoff body's `field_trees`), and
 *  the `trees` map of a stored event, the one object that holds it beside its `payload`. Every
 *  other member is kept as it is, a flag beside a tree (`description_tree_exact`) among them. */
function withoutTrees(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withoutTrees);
  if (value === null || typeof value !== "object") return value;
  const event = "payload" in value;
  // `fromEntries` defines each member as the object's own, a member named `__proto__` included.
  return Object.fromEntries(
    Object.entries(value)
      .filter(
        ([key]) => !key.endsWith("_tree") && !key.endsWith("_trees") && !(event && key === "trees")
      )
      .map(([key, member]) => [key, withoutTrees(member)])
  );
}

/** An answer's body with every display tree taken out (`withoutTrees`), or the body as it is when
 *  it is not JSON. */
export function stripDisplayTreesBody(raw: string): string {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return raw;
  }
  return JSON.stringify(withoutTrees(parsed));
}

/** A JSON media type: `application/json`, and a structured one such as `application/problem+json`,
 *  whatever parameters follow it. */
const jsonContentType = /^application\/(?:[\w.+-]+\+)?json\b/i;

/** Serves `target` every answer Dispatch sends with its display trees taken out, which is what a
 *  pod of a build that sends no trees answers while a deploy rolls: the page then holds each
 *  stored text's markdown alone and reads it itself (`features/refs/display-reading.ts`'s lazy
 *  readers). Every `/api/v1/` and `/api/v2/` answer whose `content-type` is JSON is rewritten
 *  (`stripDisplayTreesBody`); every other one, a picture's bytes among them, reaches the page byte
 *  for byte, never decoded as text. Each answer is fetched once whatever its type: a request sent
 *  again to learn its type would make a write twice.
 *
 *  The two transport headers go with every answer: a route that fulfils a decoded body under the
 *  `Content-Encoding` and `Content-Length` of the compressed one it fetched describes a body it
 *  is not sending, and the browser refuses it.
 *
 *  The live socket is routed too, since Dispatch sets the trees of each stored event it pushes
 *  there (`api/live_events.go`'s `encodeLiveEvent`), which the activity feed reads as it reads the
 *  REST answer: every frame passes through, and each one the server sends that parses as JSON is
 *  sent on without its trees. A frame of a session's stream carries no tree and passes as it was.
 *  A row that routes the live socket itself does so after this call, and its handler then takes
 *  the socket in place of this one.
 *
 *  `target` is a context, where every page of the run reads the stripped answers, or one page. */
export async function serveWithoutDisplayTrees(target: BrowserContext | Page): Promise<void> {
  await target.route(/\/api\/v[12]\//, async (route) => {
    const response = await route.fetch();
    const headers = { ...response.headers() };
    delete headers["content-encoding"];
    delete headers["content-length"];
    const body = jsonContentType.test(headers["content-type"] ?? "")
      ? stripDisplayTreesBody(await response.text())
      : await response.body();
    await route.fulfill({ body, headers, status: response.status() });
  });
  await target.routeWebSocket(isLiveSocketUrl, (socket) => {
    // The page's frames go to the server as they are, and either side's close reaches the other
    // with its code: the route's defaults, which only the server's frames are taken from.
    const server = socket.connectToServer();
    server.onMessage((frame) =>
      socket.send(typeof frame === "string" ? stripDisplayTreesBody(frame) : frame)
    );
  });
}
