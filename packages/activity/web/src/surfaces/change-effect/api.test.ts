import { expect, spyOn, test } from "bun:test";
import { readCases, readEffect } from "./api";

function replaceFetch(read: (...args: Parameters<typeof fetch>) => Promise<Response>) {
  const stub = Object.assign(read, { preconnect: globalThis.fetch.preconnect });
  return spyOn(globalThis, "fetch").mockImplementation(stub);
}

const answer = (code: string) =>
  Response.json(
    { error: { code, message: `Activity is ${code}.` } },
    { status: 503, headers: { "Retry-After": "1" } }
  );

test("a Change effect read waits while the service warms, and tries a busy answer again", async () => {
  const sent: string[] = [];
  const replies = [answer("warming"), answer("busy"), Response.json({ cases: [] })];
  const fetch = replaceFetch(async (input, init) => {
    sent.push(`${init?.method ?? "GET"} ${String(input)}`);
    return replies.shift() ?? Response.json({ cases: [] });
  });
  try {
    await readCases(new AbortController().signal).catch(() => undefined);
    // The first two answers are retried: three requests, the same each time.
    expect(sent).toEqual(Array.from({ length: 3 }, () => "GET /api/change-effect/cases"));
  } finally {
    fetch.mockRestore();
  }
}, 10_000);

test("a Change effect request with a body sends the same body on each try", async () => {
  const bodies: unknown[] = [];
  const replies = [answer("busy")];
  const fetch = replaceFetch(async (_input, init) => {
    bodies.push(init?.body);
    return replies.shift() ?? Response.json({});
  });
  try {
    await readEffect(
      { repository: "example/repo", merge: "abc" } as never,
      new AbortController().signal
    ).catch(() => undefined);
    expect(bodies).toHaveLength(2);
    expect(bodies[1]).toBe(bodies[0]);
  } finally {
    fetch.mockRestore();
  }
}, 10_000);
