import { expect, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import type { ExecFn } from "../dispatch-cwd";
import { executeDispatchTool } from "../dispatch-execute";
import { DISPATCH_WRITE_RETRY, DispatchClient, type DispatchWriteRetry } from "../dispatch-http";
import { actor, commentBody, SESSION, UUID } from "./dispatch-command-surface-responses";

const DOCUMENT = "cccccccc-0000-4000-8000-000000000003";

const READ_TOKEN = "sha256:read";

const UNANCHORED = "dddddddd-0000-4000-8000-000000000004";

const config = { url: "http://dispatch.test", credential: bearerCredential("secret") };

const exec: ExecFn = async (file, args) => {
  if (file === "jj" && args.join(" ") === "git remote list") {
    return { stdout: "origin https://github.com/owner/repo.git\n" };
  }
  throw new Error(`unexpected command: ${file} ${args.join(" ")}`);
};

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

test("the reject of an unanchored suggestion goes as it always has", async () => {
  expect(await rejectSuggestion(false)).toEqual([
    { method: "GET", path: `/api/v1/comments/${UNANCHORED}`, precondition: undefined },
    { method: "POST", path: `/api/v1/comments/${UNANCHORED}/reject`, precondition: undefined },
  ]);
});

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
