import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { api, REFERENCE_TARGETS_MAX, REFERENCE_TARGETS_MAX_QUERY_CHARS } from "./client";
import { referenceTargetsQuery } from "./queries";

function addresses(count: number): string[] {
  return Array.from({ length: count }, (_, index) => `dispatch://CORE-1/spec#b-r${index}`);
}

function longAddresses(count: number): string[] {
  return Array.from(
    { length: count },
    (_, index) =>
      `dispatch://CORE-1/comment/3f1c8a2e-5b77-4e21-9a4d-${String(index).padStart(12, "0")}#b-7c2d9f14-61ab-4f03-8d55-2b6e0a9c7e31`
  );
}

function answerFor(refs: readonly string[]) {
  return {
    targets: refs.map((ref) => ({ gone: false, kind: "block", name: `words of ${ref}`, ref })),
  };
}

test("a set under the cap is one request, and the answer is the route's own", async () => {
  const read = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(answerFor(refs))
  );
  try {
    const refs = addresses(REFERENCE_TARGETS_MAX);
    const answer = await new QueryClient().fetchQuery(referenceTargetsQuery(refs));
    expect(read.mock.calls.length).toBe(1);
    expect(answer.targets.map((target) => target.ref)).toEqual([...refs].sort());
  } finally {
    read.mockRestore();
  }
});

test("a set past the cap is read in batches of it, and every address is named once", async () => {
  const read = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(answerFor(refs))
  );
  try {
    const refs = addresses(REFERENCE_TARGETS_MAX * 2 + 1);
    const answer = await new QueryClient().fetchQuery(referenceTargetsQuery(refs));
    expect(read.mock.calls.map((call) => call[0].length)).toEqual([
      REFERENCE_TARGETS_MAX,
      REFERENCE_TARGETS_MAX,
      1,
    ]);
    expect(answer.targets.map((target) => target.ref)).toEqual([...refs].sort());
    expect(new Set(answer.targets.map((target) => target.name)).size).toBe(refs.length);
  } finally {
    read.mockRestore();
  }
});

test("a set inside the cap but past the request line's budget is read in batches of the budget", async () => {
  const read = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(answerFor(refs))
  );
  try {
    const refs = longAddresses(REFERENCE_TARGETS_MAX);
    const answer = await new QueryClient().fetchQuery(referenceTargetsQuery(refs));
    const batches = read.mock.calls.map((call) => call[0]);
    expect(batches.length).toBeGreaterThan(1);
    for (const batch of batches) {
      expect(batch.length).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX);
      const query = new URLSearchParams(batch.map((ref) => ["ref", ref])).toString();
      expect(
        query.length,
        `a batch of ${batch.length} addresses writes ${query.length} characters of query string`
      ).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX_QUERY_CHARS);
    }
    expect(answer.targets.map((target) => target.ref)).toEqual([...refs].sort());
    expect(batches.flat().length).toBe(refs.length);

    read.mockClear();
    const long = `dispatch://CORE-1/spec#b-r2${"x".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS + 1)}`;
    const short = ["dispatch://CORE-1/spec#b-r0", "dispatch://CORE-1/spec#b-r1"];
    const mixed = await new QueryClient().fetchQuery(referenceTargetsQuery([long, ...short]));
    expect(read.mock.calls.map((call) => call[0])).toEqual([short, [long]]);
    expect(mixed.targets.map((target) => target.ref)).toEqual([...short, long]);

    read.mockClear();
    const first = `dispatch://CORE-1/spec#b-a${"x".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS + 1)}`;
    const after = "dispatch://CORE-1/spec#b-r0";
    await new QueryClient().fetchQuery(referenceTargetsQuery([after, first]));
    expect(read.mock.calls.map((call) => call[0])).toEqual([[first], [after]]);

    const queryOf = (batch: readonly string[]) =>
      new URLSearchParams(batch.map((ref) => ["ref", ref])).toString();
    const head = "dispatch://CORE-1/spec#b-r0";
    const tail = "dispatch://CORE-1/spec#b-r1";
    const fill = REFERENCE_TARGETS_MAX_QUERY_CHARS - queryOf([head, tail]).length;
    const exact = [`${head}${"x".repeat(fill)}`, tail];
    expect(queryOf(exact).length).toBe(REFERENCE_TARGETS_MAX_QUERY_CHARS);
    read.mockClear();
    await new QueryClient().fetchQuery(referenceTargetsQuery(exact));
    expect(read.mock.calls.map((call) => call[0])).toEqual([exact]);
    const over = [`${head}${"x".repeat(fill + 1)}`, tail];
    expect(queryOf(over).length).toBe(REFERENCE_TARGETS_MAX_QUERY_CHARS + 1);
    read.mockClear();
    await new QueryClient().fetchQuery(referenceTargetsQuery(over));
    expect(read.mock.calls.map((call) => call[0])).toEqual([[over[0]], [tail]]);
  } finally {
    read.mockRestore();
  }
});

test("the key holds every address the read asked for, without repeats and sorted", () => {
  const refs = [...addresses(REFERENCE_TARGETS_MAX + 10), "dispatch://CORE-1/spec#b-r0"];
  const { queryKey } = referenceTargetsQuery(refs);
  expect(queryKey[0]).toBe("reference-targets");
  expect(queryKey[1]).toEqual([...new Set(refs)].sort());
});

test("an empty set is not read", async () => {
  const read = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(answerFor(refs))
  );
  try {
    const options = referenceTargetsQuery([]);
    expect(options.enabled).toBe(false);
    expect(options.queryKey[0]).toBe("reference-targets");
    expect(options.queryKey[1]).toEqual([]);
    const answer = await new QueryClient().fetchQuery(options);
    expect(read.mock.calls.length).toBe(0);
    expect(answer.targets).toEqual([]);
  } finally {
    read.mockRestore();
  }
});
