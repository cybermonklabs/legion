import { expect, spyOn, test } from "bun:test";
import { apiRoutes } from "../../../../shared/page-markers";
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
    expect(sent).toEqual(Array.from({ length: 3 }, () => `GET ${apiRoutes.changeEffectCases}`));
  } finally {
    fetch.mockRestore();
  }
}, 10_000);

test("a Change effect request with a body sends the same method and body on each try", async () => {
  const sent: [string | undefined, unknown][] = [];
  const replies = [answer("busy")];
  const fetch = replaceFetch(async (_input, init) => {
    sent.push([init?.method, init?.body]);
    return replies.shift() ?? Response.json({});
  });
  const request = { repository: "example/repo", merge: "abc" };
  try {
    await readEffect(request as never, new AbortController().signal).catch(() => undefined);
    const each: [string, string] = ["POST", JSON.stringify(request)];
    expect(sent).toEqual([each, each]);
  } finally {
    fetch.mockRestore();
  }
}, 10_000);
