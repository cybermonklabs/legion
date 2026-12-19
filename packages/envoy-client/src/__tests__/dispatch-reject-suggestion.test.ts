// packages/envoy-client/src/__tests__/dispatch-reject-suggestion.test.ts
//
// `dispatch reject-suggestion` holds the reject of a suggestion tied to text to the document's
// token as it reads it just before the write, on the held reject's route, and sends the reject of
// an unanchored suggestion, which writes no document, as it always has. A build that does not
// serve the held reject's route yet answers it no route, and the client sends it again.

import { expect, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import type { ExecFn } from "../dispatch-cwd";
import { executeDispatchTool } from "../dispatch-execute";
import { DISPATCH_WRITE_RETRY, DispatchClient, type DispatchWriteRetry } from "../dispatch-http";
import { actor, commentBody, SESSION, UUID } from "./dispatch-command-surface-responses";

/** The document the suggestion tied to text stands in. */
const DOCUMENT = "cccccccc-0000-4000-8000-000000000003";

/** The document's token as the command's text read answers it. */
const READ_TOKEN = "sha256:read";

/** The unanchored suggestion's comment, which no other test rejects. */
const UNANCHORED = "dddddddd-0000-4000-8000-000000000004";

const config = { url: "http://dispatch.test", credential: bearerCredential("secret") };

const exec: ExecFn = async (file, args) => {
  if (file === "jj" && args.join(" ") === "git remote list") {
    return { stdout: "origin https://github.com/owner/repo.git\n" };
  }
  throw new Error(`unexpected command: ${file} ${args.join(" ")}`);
};

/** A write's attempts without their pauses. */
function writeRetry(): DispatchWriteRetry {
  let clock = 0;
  return {
    ...DISPATCH_WRITE_RETRY,
    pause: async (ms) => {
      clock += ms;
    },
    now: () => clock,
  };
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

/** Runs `dispatch reject-suggestion` on a suggestion: the comment `UUID`, tied to text in
 *  `DOCUMENT`, where `anchored`, or else the unanchored `UNANCHORED`, against a Dispatch that
 *  answers its reads and takes its write. Answers each request it sent: its method, its path and
 *  the precondition its body carried. */
async function rejectSuggestion(anchored: boolean) {
  const id = anchored ? UUID : UNANCHORED;
  const requests: { method: string; path: string; precondition?: unknown }[] = [];
  const fetchImpl = keyedLayer(async (url: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(url));
    const method = init?.method ?? "GET";
    const sent =
      typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : {};
    requests.push({ method, path: pathname, precondition: sent.precondition });
    if (method === "GET" && pathname === `/api/v1/comments/${id}`) {
      const anchor = anchored
        ? {
            artifact_id: DOCUMENT,
            block_id: "b-1",
            mark_id: "m-1",
            orphaned: false,
            quote: "The words it would change.",
            version: 1,
          }
        : null;
      return json({ comment: { ...commentBody(), anchor, id }, replies: [] });
    }
    if (method === "GET" && pathname === `/api/v1/artifacts/${DOCUMENT}/text`) {
      return json({ markdown: "# Spec\n", token: READ_TOKEN, version: 1 });
    }
    if (method === "POST") return json({ ...commentBody(), id });
    return json({ code: "NOT_FOUND", error: `no route for ${method} ${pathname}` }, 404);
  });
  await executeDispatchTool({
    tool: "dispatch_reject_suggestion",
    args: { comment: id },
    cwd: "/workspace",
    host: "omp",
    sessionId: SESSION,
    sessionTitle: "Reject a suggestion",
    config,
    env: {},
    exec,
    fetchImpl: fetchImpl as typeof fetch,
    writeRetry: writeRetry(),
  });
  return requests;
}

// A suggestion tied to text is rejected on the held reject's route, held to the document's token
// the command read just before the write: the read of the comment, then of the document, then
// the write. Control: rejectSuggestionCommand calling `client.rejectSuggestion(id, actor)` for
// every comment, as it did before, sends it to `/api/v1/comments/{id}/reject` with no
// precondition, and the row fails at its toEqual.
test("the reject of a suggestion tied to text is held to the document's token read before it", async () => {
  expect(await rejectSuggestion(true)).toEqual([
    { method: "GET", path: `/api/v1/comments/${UUID}`, precondition: undefined },
    { method: "GET", path: `/api/v1/artifacts/${DOCUMENT}/text`, precondition: undefined },
    {
      method: "POST",
      path: `/api/v2/comments/${UUID}/rejections`,
      precondition: { document: READ_TOKEN },
    },
  ]);
});

// An unanchored suggestion's reject writes no document, so it goes to the route it always used,
// with no precondition. Control: rejectSuggestionCommand with its anchor check dropped reads
// `anchor.artifact_id` of a null anchor and sends no write, and the row fails at its toEqual.
test("the reject of an unanchored suggestion goes as it always has", async () => {
  expect(await rejectSuggestion(false)).toEqual([
    { method: "GET", path: `/api/v1/comments/${UNANCHORED}`, precondition: undefined },
    { method: "POST", path: `/api/v1/comments/${UNANCHORED}/reject`, precondition: undefined },
  ]);
});

// A Dispatch that does not serve the held reject's route yet answers its /api/v2 path `404
// NO_ROUTE` before any handler runs, and the client sends the reject again, as it does a /api/v1
// path's `404 NOT_FOUND` "no route for …". Control: the client's no-route check taking
// `NOT_FOUND` alone (`isNoRouteCode`) ends the write at the first answer, and the row fails at its
// expectation of two sends.
test("a held reject answered 404 NO_ROUTE is sent again", async () => {
  const sent: string[] = [];
  const fetchImpl = keyedLayer(async (url: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(url));
    sent.push(`${init?.method ?? "GET"} ${pathname}`);
    if (sent.length === 1) {
      return json({ code: "NO_ROUTE", error: `${NO_ROUTE_MESSAGE_PREFIX}POST ${pathname}` }, 404);
    }
    return json(commentBody());
  });
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("secret"),
    fetchImpl as typeof fetch,
    { sleep: async () => undefined }
  );

  await client.rejectSuggestionHeld(UUID, actor, { document: READ_TOKEN });

  expect(sent).toEqual([
    `POST /api/v2/comments/${UUID}/rejections`,
    `POST /api/v2/comments/${UUID}/rejections`,
  ]);
});
