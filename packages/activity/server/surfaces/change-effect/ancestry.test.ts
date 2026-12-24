import { expect, test } from "bun:test";
import { createAncestry } from "./ancestry";

const change = "c".repeat(40);
const head = (n: number) => n.toString(16).padStart(40, "0");
const signal = new AbortController().signal;

function github(
  statuses: Record<string, string | number>,
  options: { gate?: Promise<void>; remaining?: number } = {}
) {
  const calls: string[] = [];
  let inFlight = 0;
  let maxInFlight = 0;
  const fetch = async (url: string, init: RequestInit) => {
    calls.push(url);
    expect(new Headers(init.headers).get("Authorization")).toBe("Bearer secret");
    inFlight++;
    maxInFlight = Math.max(maxInFlight, inFlight);
    await options.gate;
    inFlight--;
    const target = url.match(/\.\.\.([0-9a-f]{40})\?per_page=1$/)?.[1] ?? "";
    const status = statuses[target] ?? 404;
    const headers = {
      "x-ratelimit-remaining": String(options.remaining ?? 9_000),
      "x-ratelimit-reset": "2000000000",
    };
    return typeof status === "number"
      ? new Response("{}", { status, headers })
      : Response.json({ status }, { headers });
  };
  return { fetch, calls, maxInFlight: () => maxInFlight };
}

test("GitHub's comparison status decides containment, and the change itself contains it", async () => {
  const api = github({
    [head(1)]: "ahead",
    [head(2)]: "identical",
    [head(3)]: "behind",
    [head(4)]: "diverged",
  });
  const ancestry = createAncestry({ token: async () => "secret", fetch: api.fetch });
  const result = await ancestry.classify(
    "owner/repo",
    change,
    [change, head(1), head(2), head(3), head(4), head(5), "short"],
    signal
  );
  expect(Object.fromEntries(result)).toEqual({
    [change]: "contains",
    [head(1)]: "contains",
    [head(2)]: "contains",
    [head(3)]: "lacks",
    [head(4)]: "lacks",
    [head(5)]: "unknown",
    short: "unknown",
  });
  expect(api.calls[0]).toBe(
    `https://api.github.com/repos/owner/repo/compare/${change}...${head(1)}?per_page=1`
  );
});

test("each answer is fetched once, and unknown answers are asked again", async () => {
  const api = github({ [head(1)]: "ahead" });
  const ancestry = createAncestry({ token: async () => "secret", fetch: api.fetch });
  await ancestry.classify("owner/repo", change, [head(1), head(2)], signal);
  await ancestry.classify("owner/repo", change, [head(1), head(2)], signal);
  expect(api.calls.filter((url) => url.endsWith(`${head(1)}?per_page=1`))).toHaveLength(1);
  expect(api.calls.filter((url) => url.endsWith(`${head(2)}?per_page=1`))).toHaveLength(2);
});

test("at most four calls run at once, and a request stops waiting at its budget or its abort", async () => {
  const heads = Array.from({ length: 12 }, (_, n) => head(n + 1));
  const gate = Promise.withResolvers<void>();
  const api = github(Object.fromEntries(heads.map((value) => [value, "ahead"])), {
    gate: gate.promise,
  });
  const ancestry = createAncestry({ token: async () => "secret", fetch: api.fetch });
  const first = await ancestry.classify("owner/repo", change, heads, AbortSignal.abort());
  expect([...first.values()].every((value) => value === "unknown")).toBe(true);
  const slow = github({ [head(1)]: "ahead" }, { gate: gate.promise });
  const hurried = createAncestry({ token: async () => "secret", fetch: slow.fetch, waitMs: 0 });
  expect((await hurried.classify("owner/repo", change, [head(1)], signal)).get(head(1))).toBe(
    "unknown"
  );
  expect(api.maxInFlight()).toBe(4);
  gate.resolve();
  const later = await ancestry.classify("owner/repo", change, heads, signal);
  expect([...later.values()].every((value) => value === "contains")).toBe(true);
  expect(api.calls).toHaveLength(12);
  expect(api.maxInFlight()).toBe(4);
});

test("fetching pauses when the shared budget runs low, and no credential means no call", async () => {
  const api = github({ [head(1)]: "ahead", [head(2)]: "ahead" }, { remaining: 4_999 });
  let clock = 1_000;
  const ancestry = createAncestry({
    token: async () => "secret",
    fetch: api.fetch,
    concurrency: 1,
    now: () => clock,
  });
  const result = await ancestry.classify("owner/repo", change, [head(1), head(2)], signal);
  expect(result.get(head(1))).toBe("contains");
  expect(result.get(head(2))).toBe("unknown");
  expect(api.calls).toHaveLength(1);
  clock = 2_000_000_000_001;
  expect((await ancestry.classify("owner/repo", change, [head(2)], signal)).get(head(2))).toBe(
    "contains"
  );

  const silent = github({ [head(1)]: "ahead" });
  const anonymous = createAncestry({ token: async () => null, fetch: silent.fetch });
  expect((await anonymous.classify("owner/repo", change, [head(1)], signal)).get(head(1))).toBe(
    "unknown"
  );
  expect(silent.calls).toHaveLength(0);
});
