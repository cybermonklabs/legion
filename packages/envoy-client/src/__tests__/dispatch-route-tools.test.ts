import { expect, test } from "bun:test";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { boundRoute } from "../dispatch-commands/route-tools";
import type { ExecFn } from "../dispatch-cwd";
import { executeDispatchTool } from "../dispatch-execute";
import { DispatchClient } from "../dispatch-http";

// A spec that binds its routes (`DispatchToolSpec.routes`) is served by one generic command: the
// request it sends is built from the binding alone, and what it prints is the route's answer.

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

const exec: ExecFn = async (file, args) => {
  if (file === "jj" && args.join(" ") === "git remote list") {
    return { stdout: "origin https://github.com/owner/repo.git\n" };
  }
  throw new Error(`unexpected command: ${file} ${args.join(" ")}`);
};

interface Sent {
  readonly method: string;
  readonly pathname: string;
  readonly search: URLSearchParams;
  readonly body: unknown;
}

/** A fetch that records each request and answers `answer` as JSON, behind Dispatch's keyed layer:
 *  each 2xx to a bound POST or PATCH, a keyed write, names the write's key back. */
function recording(
  answer: unknown,
  headers: Readonly<Record<string, string>> = {}
): { readonly sent: Sent[]; readonly fetchImpl: typeof fetch } {
  const sent: Sent[] = [];
  const fetchImpl = keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input));
    sent.push({
      method: init?.method ?? "GET",
      pathname: url.pathname,
      search: url.searchParams,
      body: init?.body === undefined ? undefined : JSON.parse(String(init.body)),
    });
    return new Response(JSON.stringify(answer), {
      status: 200,
      headers: { "Content-Type": "application/json", ...headers },
    });
  }) as typeof fetch;
  return { sent, fetchImpl };
}

function run(tool: string, args: Record<string, unknown>, fetchImpl: typeof fetch) {
  return executeDispatchTool({
    tool,
    args,
    cwd: "/workspace",
    host: "omp",
    config,
    env: { LEGION_ISSUE: "DSP-9" },
    sessionId: "session-one",
    exec,
    fetchImpl,
  });
}

test("a bound write fills its path, sends its body arguments and its actor, and prints the answer", async () => {
  const answer = { id: "ship-it", title: "Ship it to everyone", rank: 2 };
  const { sent, fetchImpl } = recording(answer);
  const result = await run(
    "dispatch_edit_priority",
    { priority: "ship-it", title: "Ship it to everyone", rank: { after: "docs" } },
    fetchImpl
  );
  expect(sent).toHaveLength(1);
  expect(sent[0]?.method).toBe("PATCH");
  expect(sent[0]?.pathname).toBe("/api/v1/priorities/ship-it");
  expect(sent[0]?.body).toEqual({
    title: "Ship it to everyone",
    rank: { after: "docs" },
    actor: expect.objectContaining({ kind: "session", id: "session-one" }),
  });
  expect(result.text).toBe(JSON.stringify(answer));
  expect(result.details).toMatchObject({ route: "PATCH /api/v1/priorities/{id}" });
});

test("a bound read sends its query arguments, a list as one parameter per item, and no body", async () => {
  const answer = { related: [] };
  const { sent, fetchImpl } = recording(answer);
  const result = await run(
    "dispatch_find_related",
    {
      project: "DSP",
      title: "Renamed issues",
      exclude_issues: ["DSP-1", "DSP-2"],
      keywords_only: true,
    },
    fetchImpl
  );
  expect(sent).toHaveLength(1);
  expect(sent[0]?.method).toBe("GET");
  expect(sent[0]?.pathname).toBe("/api/v1/projects/DSP/related");
  expect(sent[0]?.search.get("title")).toBe("Renamed issues");
  expect(sent[0]?.search.getAll("exclude_issues")).toEqual(["DSP-1", "DSP-2"]);
  expect(sent[0]?.search.get("keywords_only")).toBe("true");
  expect(sent[0]?.search.has("project")).toBe(false);
  expect(sent[0]?.body).toBeUndefined();
  expect(result.text).toBe(JSON.stringify(answer));
});

test("a bound comment body read prints its response ETag after unchanged JSON", async () => {
  const comment = "0190c7d2-1111-7222-8333-444444444444";
  const answer = {
    id: comment,
    body: "Comment body.",
    indexed: true,
    blocks: [{ id: "b1", from: 0, to: 13, text: "Comment body." }],
  };
  const etag = '"7-body"';
  const { sent, fetchImpl } = recording(answer, { ETag: etag });
  const result = await run("dispatch_read_comment_body", { comment }, fetchImpl);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.method).toBe("GET");
  expect(sent[0]?.pathname).toBe(`/api/v2/comments/${comment}/body`);
  expect(result).toEqual({
    text: `${JSON.stringify(answer)}\nETag: ${etag}`,
    details: { route: "GET /api/v2/comments/{id}/body", answer, etag },
  });
});

test("another tagged bound GET keeps its JSON text and puts ETag in details", async () => {
  const answer = { openapi: "3.1.0", paths: {} };
  const etag = '"openapi-tag"';
  const { sent, fetchImpl } = recording(answer, { ETag: etag });
  const result = await run("dispatch_read_openapi", {}, fetchImpl);
  expect(sent[0]?.pathname).toBe("/api/v2/openapi");
  expect(result).toEqual({
    text: JSON.stringify(answer),
    details: { route: "GET /api/v2/openapi", answer, etag },
  });
});

test("a bound comment body read without an ETag keeps its JSON text", async () => {
  const comment = "0190c7d2-1111-7222-8333-444444444444";
  const answer = { id: comment, body: "", indexed: true, blocks: [] };
  const { fetchImpl } = recording(answer);
  const result = await run("dispatch_read_comment_body", { comment }, fetchImpl);
  expect(result).toEqual({
    text: JSON.stringify(answer),
    details: { route: "GET /api/v2/comments/{id}/body", answer },
  });
});

test("callRoute keeps response ETags outside JSON for reads and both write transports", async () => {
  const answer = { id: "answer" };
  const etag = '"route-tag"';
  const { fetchImpl } = recording(answer, { ETag: etag });
  const client = new DispatchClient(config.url, config.credential, fetchImpl);
  for (const route of [
    { method: "GET", path: "/api/v2/openapi" },
    { method: "PUT", path: "/api/v1/asks/ask-1/followers/session-one" },
    { method: "DELETE", path: "/api/v1/asks/ask-1/followers/session-one" },
    { method: "POST", path: "/api/v1/priorities" },
    { method: "PATCH", path: "/api/v1/priorities/priority-1" },
    { method: "POST", path: "/api/v1/issues/{key}/results/dry-run" },
  ] as const) {
    const path = route.path.replace("{key}", "DSP-1").split("/").filter(Boolean);
    expect(await client.callRoute(route, path)).toEqual({ answer, etag });
  }
});

test("a bound read preserves omitted and explicitly empty issue and field query filters", async () => {
  const from = "2026-12-01T00:00:00Z";
  const to = "2026-12-02T00:00:00Z";
  for (const filters of [
    {},
    { issue: "" },
    { field: "" },
    { issue: "", field: "" },
    { issue: "DSP-1", field: "phase" },
  ]) {
    const { sent, fetchImpl } = recording({ items: [], total: 0, limit: 1000, offset: 0 });
    await run(
      "dispatch_read_legion_observations",
      { project: "DSP", from, to, ...filters },
      fetchImpl
    );
    expect(sent).toHaveLength(1);
    expect(sent[0]?.method).toBe("GET");
    expect(sent[0]?.pathname).toBe("/api/v1/projects/DSP/legion/observations");
    expect(sent[0]?.search.get("from")).toBe(from);
    expect(sent[0]?.search.get("to")).toBe(to);
    expect(sent[0]?.search.get("issue")).toBe(filters.issue ?? null);
    expect(sent[0]?.search.get("field")).toBe(filters.field ?? null);
    expect(sent[0]?.search.has("project")).toBe(false);
    expect(sent[0]?.body).toBeUndefined();
  }
});

test("a bound route never fills a path placeholder with an explicitly empty identifier", () => {
  const routes = [
    { method: "GET", path: "/api/v1/issues/{key}/legion", params: { key: "issue" } },
  ] as const;
  expect(boundRoute(routes, {})).toBeUndefined();
  expect(boundRoute(routes, { issue: "" })).toBeUndefined();
  expect(boundRoute(routes, { issue: "DSP-1" })).toBe(routes[0]);
});

test("a bound spec with several routes takes the first its arguments fill", async () => {
  const { sent, fetchImpl } = recording({ version: 4 });
  await run(
    "dispatch_name_version",
    { project: "DSP", document: "notes", summary: "Agreed" },
    fetchImpl
  );
  await run(
    "dispatch_name_version",
    { document: "01234567-0000-4000-8000-000000000001", summary: "Agreed" },
    fetchImpl
  );
  expect(sent.map((request) => `${request.method} ${request.pathname}`)).toEqual([
    "POST /api/v1/projects/DSP/artifacts/notes/versions",
    "POST /api/v1/artifacts/01234567-0000-4000-8000-000000000001/versions",
  ]);
});
