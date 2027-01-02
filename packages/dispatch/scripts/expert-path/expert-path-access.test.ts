import { expect, test } from "bun:test";
import { projectLogLine, projectRequest } from "./expert-path-inputs";
import { readAskIssues } from "./expert-path-sources";

const time = "2026-12-18T10:00:01.25Z";
const agent = 'probe status=500 elapsed_ms=9000 caller="another@example.com"';
const request = {
  time,
  severity: "INFO",
  message: "dispatch: request",
  method: "GET",
  route: "/api/v1/inbox",
  path: "/api/v1/inbox",
  caller_kind: "user",
  caller: "reader@example.com",
  user_agent: agent,
  status: 200,
  elapsed_ms: 17,
  db_ms: 3,
  db_calls: 2,
  db_wait_ms: 0,
};
const text = `time=${time} level=INFO msg="dispatch: request" method=GET route=/api/v1/inbox path=/api/v1/inbox caller_kind=user caller=reader@example.com user_agent=${JSON.stringify(agent)} status=200 elapsed_ms=17 db_ms=3 db_calls=2 db_wait_ms=0`;

for (const [name, line] of [
  ["structured stderr", request],
  ["structured Cloud Logging", { jsonPayload: request, timestamp: "2026-12-18T10:10:00Z" }],
  ["legacy stderr", text],
  ["legacy Cloud Logging", { textPayload: text, timestamp: "2026-12-18T10:10:00Z" }],
] as const) {
  test(`expert-path reads request members, not quoted user-agent fields: ${name}`, () => {
    const row = projectRequest(line);
    expect({
      at: row?.at,
      caller: row?.caller,
      elapsed: row?.elapsed,
      db: row?.db,
      dbCalls: row?.dbCalls,
      dbWait: row?.dbWait,
      kind: row?.kind,
    }).toEqual({
      at: 1797588001250,
      caller: "reader@example.com",
      elapsed: 17,
      db: 3,
      dbCalls: 2,
      dbWait: 0,
      kind: "read",
    });
  });
}

test("expert-path reads a structured stderr line through the file scanner projection", () => {
  const row = projectLogLine(JSON.stringify(request));
  expect(row).toMatchObject({
    at: 1797588001250,
    caller: "reader@example.com",
    elapsed: 17,
    db: 3,
  });
});

test("expert-path names the issue of every question on every page of an issue's list", async () => {
  const asks = Array.from({ length: 202 }, (_, index) => ({
    id: crypto.randomUUID(),
    issue_key: index < 201 ? "CORE-1" : "CORE-2",
  }));
  const sent: string[] = [];
  const server = Bun.serve({
    fetch: (asked) => {
      const url = new URL(asked.url);
      sent.push(`${url.pathname} ${url.searchParams.get("state")}`);
      const limit = Number(url.searchParams.get("limit"));
      const offset = Number(url.searchParams.get("offset"));
      const listed = asks.filter(({ issue_key }) => url.pathname.includes(`/${issue_key}/`));
      return Response.json({
        items: listed.slice(offset, offset + limit),
        limit,
        offset,
        total: listed.length,
      });
    },
    port: 0,
  });
  try {
    const queries: string[] = [];
    const read = await readAskIssues(server.url.origin, ["CORE-1", "CORE-2"], {}, queries);
    expect([...read]).toEqual(asks.map(({ id, issue_key }) => [id, issue_key]));
    expect(sent).toEqual([
      "/api/v2/issues/CORE-1/asks all",
      "/api/v2/issues/CORE-1/asks all",
      "/api/v2/issues/CORE-2/asks all",
    ]);
    expect(queries).toHaveLength(3);
  } finally {
    await server.stop(true);
  }
});

test("expert-path rejects the previous-token warning in either encoding", () => {
  const warning = "dispatch: request authenticated with a previous shared agent token";
  expect(projectRequest({ ...request, message: warning })).toBeUndefined();
  expect(
    projectRequest(text.replace('msg="dispatch: request"', `msg=${JSON.stringify(warning)}`))
  ).toBeUndefined();
});
