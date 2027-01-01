import { expect, test } from "bun:test";
import { requestOf } from "./lane-cost";

const text =
  'time=2026-12-18T10:00:01.250Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues path=/api/v1/issues caller_kind=user caller=reader user_agent=node status=200 elapsed_ms=17 bytes=44 db_ms=3';
const json = JSON.stringify({
  time: "2026-12-18T10:00:01.250123456Z",
  severity: "INFO",
  message: "dispatch: request",
  method: "GET",
  route: "/api/v1/issues",
  path: "/api/v1/issues",
  caller_kind: "user",
  caller: "reader",
  user_agent: "node",
  status: 200,
  elapsed_ms: 17,
  bytes: 44,
  db_ms: 3,
});

test("lane cost reads the same request members from the JSON and text access lines", () => {
  const expected = {
    dbMs: 3,
    elapsedMs: 17,
    node: true,
    route: "/api/v1/issues",
    status: 200,
  };
  for (const line of [text, json]) {
    const request = requestOf(line);
    expect({ ...request, startMs: undefined, whenMs: undefined }).toEqual({
      ...expected,
      startMs: undefined,
      whenMs: undefined,
    });
    expect(Math.floor(request?.whenMs ?? Number.NaN)).toBe(Date.UTC(2026, 11, 18, 10, 0, 1, 250));
    // Neither line names request_started_at, so the request began elapsed_ms before its line.
    expect(Math.floor(request?.startMs ?? Number.NaN)).toBe(
      Date.UTC(2026, 11, 18, 10, 0, 1, 250) - 17
    );
  }
  const started = "2026-12-18T10:00:01.200Z";
  for (const line of [
    `${text} request_started_at=${started}`,
    JSON.stringify({ ...JSON.parse(json), request_started_at: started }),
  ]) {
    expect(requestOf(line)?.startMs).toBe(Date.UTC(2026, 11, 18, 10, 0, 1, 200));
  }
});

test("lane cost keeps a quoted user agent from forging the node marker and rejects other lines", () => {
  const quoted = JSON.stringify({
    ...JSON.parse(json),
    user_agent: "browser user_agent=node status=500",
  });
  expect(requestOf(quoted)?.node).toBe(false);
  expect(
    requestOf(text.replace("user_agent=node", 'user_agent="browser user_agent=node status=500"'))
      ?.node
  ).toBe(false);
  expect(
    requestOf(
      JSON.stringify({
        ...JSON.parse(json),
        message: "dispatch: request authenticated with a previous shared agent token",
      })
    )
  ).toBeUndefined();
  expect(requestOf(json.slice(0, -1))).toBeUndefined();
  expect(
    requestOf(
      text.replace(
        'msg="dispatch: request"',
        'msg="dispatch: request authenticated with a previous shared agent token"'
      )
    )
  ).toBeUndefined();
});
