import { expect, test } from "bun:test";
import { projectLogLine, projectRequest } from "./expert-path-inputs";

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

test("expert-path reads an answer as a write of its question, and no other write of a question's state", () => {
  const ask = "0b8f7f6e-6f5d-4c3b-9a29-1807f6e5d4c3";
  const state = {
    ...request,
    method: "PUT",
    path: `/api/v2/asks/${ask}/state`,
    route: "/api/v2/asks/{id}/state",
  };
  const requestId = "5d0c1f7e-3a52-4d0e-8f43-2b1a09c8d7e6";
  expect(projectRequest({ ...state, request_id: requestId })).toMatchObject({
    askId: ask,
    kind: "write",
    requestId,
  });
  expect(projectRequest(state)).toBeUndefined();
});

test("expert-path rejects the previous-token warning in either encoding", () => {
  const warning = "dispatch: request authenticated with a previous shared agent token";
  expect(projectRequest({ ...request, message: warning })).toBeUndefined();
  expect(
    projectRequest(text.replace('msg="dispatch: request"', `msg=${JSON.stringify(warning)}`))
  ).toBeUndefined();
});
