import { expect, test } from "bun:test";
import type { Result } from "../web/src/api/paths";
import { getIssue, getMessage, listComments, listIssues } from "./api";

const at = "2026-12-31T12:00:00Z";
const author = { id: "alice", kind: "user" } as const;

async function served<T>(
  answer: (url: URL) => Response,
  run: (options: { baseUrl: string; session: { Cookie: string; Origin: string } }) => Promise<T>
): Promise<T> {
  const server = Bun.serve({ fetch: (request) => answer(new URL(request.url)), port: 0 });
  try {
    return await run({
      baseUrl: server.url.href,
      session: { Cookie: "dsession=alice", Origin: server.url.origin },
    });
  } finally {
    server.stop(true);
  }
}

const issue: Result<"/api/v2/issues/{key}", "get"> = {
  advances: [],
  advances_revision: 0,
  artifacts: [],
  assignee: null,
  blocked_by: [],
  children: [],
  claim: null,
  closed_at: null,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: at,
  created_by: author,
  decisions_artifact_id: "",
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 7,
  needs: [],
  number: 1,
  open_asks: [],
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  progress: { children: null, tasks: { done: 1, total: 2 } },
  project: "CORE",
  rank: "W",
  reach: {
    holder_state: "live",
    last_seen: at,
    route_holder: "builder",
    route_status: "working",
    route_status_reason: null,
    takeable_at: null,
  },
  repo: null,
  resolved_priority: null,
  resolved_repo: null,
  route: null,
  status: "in_progress",
  title: "Read the whole issue",
  updated_at: at,
  verification_artifact_id: "",
};

test("the issue helper preserves reach and progress from the requested v2 includes", async () => {
  const read = await served(
    (url) => {
      if (url.pathname !== "/api/v2/issues/CORE-1") return new Response(null, { status: 404 });
      const included = new Set(url.searchParams.getAll("include"));
      return Response.json({
        ...issue,
        open_asks: included.has("open_asks") ? issue.open_asks : undefined,
        progress: included.has("progress") ? issue.progress : undefined,
        reach: included.has("reach") ? issue.reach : undefined,
      });
    },
    (options) => getIssue("CORE-1", options)
  );
  expect(read).toMatchObject({
    holder_state: "live",
    key: "CORE-1",
    last_seen: at,
    open_asks: [],
    progress: { children: null, tasks: { done: 1, total: 2 } },
    route_holder: "builder",
    route_status: "working",
    route_status_reason: null,
    takeable_at: null,
  });
});

test("the issue list helper keeps rows beyond the first v2 page", async () => {
  const items = Array.from(
    { length: 201 },
    (_, index) =>
      ({
        advances: [],
        advances_revision: 0,
        assignee: null,
        blocked_by: [],
        claim: null,
        closed_at: null,
        components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
        created_at: at,
        created_by: author,
        due_date: null,
        key: `CORE-${index + 1}`,
        labels: [],
        last_seq: 7,
        needs: [],
        open_asks: 0,
        parent: null,
        primary_artifact_id: "",
        priority: null,
        priority_from: null,
        progress: { children: null, tasks: null },
        rank: "W",
        repo: null,
        resolved_priority: null,
        resolved_repo: null,
        route: null,
        route_holder: null,
        route_status: null,
        route_status_reason: null,
        status: "in_progress",
        title: `Issue ${index + 1}`,
        updated_at: at,
      }) satisfies NonNullable<Result<"/api/v2/issues", "get">["items"]>[number]
  );
  const read = await served(
    (url) => {
      if (url.pathname !== "/api/v2/issues" || url.searchParams.get("project") !== "CORE") {
        return new Response(null, { status: 404 });
      }
      const offset = Number(url.searchParams.get("offset") ?? 0);
      const limit = Number(url.searchParams.get("limit") ?? 50);
      return Response.json({
        items: items.slice(offset, offset + limit),
        limit,
        next: null,
        offset,
        total: 201,
      });
    },
    (options) => listIssues("CORE", options)
  );
  expect(read).toHaveLength(201);
  expect(read[0]).toMatchObject({ key: "CORE-1", title: "Issue 1" });
  expect(read[200]).toMatchObject({ key: "CORE-201", title: "Issue 201" });
});

test("the comment list helper keeps the rows of each page that the server names as the next", async () => {
  const comment = (id: string) =>
    ({
      anchor: null,
      answers: null,
      artifact_id: null,
      ask_id: null,
      author,
      body: `The words of ${id}`,
      created_at: at,
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: null,
      id,
      issue_key: "CORE-1",
      mentions: [],
      reply_block: null,
      reply_to: null,
      resolved_at: null,
      resolved_by: null,
      state: "open",
      suggestion: null,
      turn: null,
    }) satisfies Result<"/api/v2/comments", "get">["items"][number];
  const next = "/api/v2/comments?cursor=second";
  const read = await served(
    (url) => {
      const address = url.pathname + url.search;
      if (address === next) {
        return Response.json({ items: [comment("last")], next: null, total: 2 });
      }
      return url.pathname === "/api/v2/comments" && url.searchParams.get("issue") === "CORE-1"
        ? Response.json({ items: [comment("first")], next, total: 2 })
        : new Response(null, { status: 404 });
    },
    (options) => listComments("CORE-1", undefined, options)
  );
  expect(read.map(({ id }) => id)).toEqual(["first", "last"]);
});

test("the message helper keeps the message and replies in their existing separate places", async () => {
  const reply = {
    author,
    body: "The answer",
    broadcast_id: null,
    created_at: at,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id: "reply",
    in_reply_to: "message",
    issue_key: "CORE-1",
    reply_block: null,
    target: null,
  };
  const read = await served(
    (url) =>
      ["/api/v2/messages/message", "/api/v2/messages/reply"].includes(url.pathname)
        ? Response.json({
            ...reply,
            body: "The question",
            id: "message",
            in_reply_to: null,
            replies: [reply],
          } satisfies Result<"/api/v2/messages/{id}", "get">)
        : new Response(null, { status: 404 }),
    async (options) => ({
      root: await getMessage("CORE-1", "message", options),
      reply: await getMessage("CORE-1", "reply", options),
    })
  );
  expect(read.root.message).toMatchObject({
    body: "The question",
    id: "message",
    in_reply_to: null,
  });
  expect(read.root.replies).toEqual([reply]);
  expect(read.root.message).not.toHaveProperty("replies");
  expect(read.reply.message).toEqual(reply);
  expect(read.reply.replies).toEqual([]);
});
