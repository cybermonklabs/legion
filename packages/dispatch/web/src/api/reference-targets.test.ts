import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { api, REFERENCE_TARGETS_MAX, REFERENCE_TARGETS_MAX_QUERY_CHARS } from "./client";
import { documentSummaryQuery, issueSummaryQuery, referenceTargetsQuery } from "./queries";

/**
 * The one batched read every name a page draws comes from (`referenceTargetsQuery`). The server
 * refuses a request naming more than `REFERENCE_TARGETS_MAX` references with `400 CAP_EXCEEDED`
 * (`packages/envoy/internal/dispatch/api/reference_targets.go`), and a page that names one
 * address per comment, message, ask and typed block of a long conversation can pass that cap.
 * The other bound is the client's budget for the request line
 * (`REFERENCE_TARGETS_MAX_QUERY_CHARS`), kept under a limit a proxy in front of Dispatch can
 * set, which a full batch of comment or message addresses passes. The reads they cost are what
 * this pins: one request for a set inside both, and a batch per bound above them, with every
 * address named in exactly one of them.
 */

/** `count` distinct block addresses, numbered so their sorted order is not their written one. */
function addresses(count: number): string[] {
  return Array.from({ length: count }, (_, index) => `dispatch://CORE-1/spec#b-r${index}`);
}

/** `count` distinct addresses of the length a conversation's own carry: a comment's id is a
 *  UUID, and the block inside it is another, so one address is 113 characters encoded, 118 with
 *  its `ref=` and the `&` before it. */
function longAddresses(count: number): string[] {
  return Array.from(
    { length: count },
    (_, index) =>
      `dispatch://CORE-1/comment/3f1c8a2e-5b77-4e21-9a4d-${String(index).padStart(12, "0")}#b-7c2d9f14-61ab-4f03-8d55-2b6e0a9c7e31`
  );
}

/** The route's own answer: one member per reference, in the request's order. */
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
    // One request per batch of the cap, none of them past it: a batch the server refuses names
    // nothing at all.
    expect(read.mock.calls.map((call) => call[0].length)).toEqual([
      REFERENCE_TARGETS_MAX,
      REFERENCE_TARGETS_MAX,
      1,
    ]);
    // Every address the page asked for is answered, once, and the batches are one answer in the
    // key's own order, so a reader of the answer reads it as it reads an unbatched one.
    expect(answer.targets.map((target) => target.ref)).toEqual([...refs].sort());
    expect(new Set(answer.targets.map((target) => target.name)).size).toBe(refs.length);
  } finally {
    read.mockRestore();
  }
});

// A batch inside the server's cap can be a request line longer than a proxy in front of Dispatch
// admits. The server measured 247 references on its heaviest issue at about 17 KB of query string
// (the comment on `referenceTargetsMax`), past 16 KB, an AWS load balancer's limit; each of
// `longAddresses` writes 118 characters into the query string, so a cap's worth of them is about
// 30 KB. Refused there, the read would name none of the batch's references, so the length is a
// bound of its own, and a batch may write exactly the budget and no more.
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
    // Nothing is lost to the second bound either: every address is asked for, once.
    expect(answer.targets.map((target) => target.ref)).toEqual([...refs].sort());
    expect(batches.flat().length).toBe(refs.length);

    // An address longer than the whole budget goes out alone, in a batch of its own, and the
    // addresses before it in sorted order still share one.
    read.mockClear();
    const long = `dispatch://CORE-1/spec#b-r2${"x".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS + 1)}`;
    const short = ["dispatch://CORE-1/spec#b-r0", "dispatch://CORE-1/spec#b-r1"];
    const mixed = await new QueryClient().fetchQuery(referenceTargetsQuery([long, ...short]));
    expect(read.mock.calls.map((call) => call[0])).toEqual([short, [long]]);
    expect(mixed.targets.map((target) => target.ref)).toEqual([...short, long]);

    // The same holds when the long address sorts first: it goes out alone, and the address
    // after it opens a batch of its own rather than an empty one before it.
    read.mockClear();
    const first = `dispatch://CORE-1/spec#b-a${"x".repeat(REFERENCE_TARGETS_MAX_QUERY_CHARS + 1)}`;
    const after = "dispatch://CORE-1/spec#b-r0";
    await new QueryClient().fetchQuery(referenceTargetsQuery([after, first]));
    expect(read.mock.calls.map((call) => call[0])).toEqual([[first], [after]]);

    // A batch whose query string is exactly the budget is one request, and one character more
    // is two: the `&` is counted only between two addresses, as URLSearchParams writes it.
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

// A page that names no reference sends no request: a read of nothing still costs one, so the
// query is off, and even a fetch of it, which does not read `enabled`, calls the route zero times.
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

// The read is the page's one name lookup: what a landing seeded for an address - that address's own
// `cites` read, or the summary of the issue or the document it names - is taken in place of asking
// for it, and only the rest are batched. A set the landing carried whole sends no request.
const TASK = "dispatch://CORE-1/artifact/plan-md#b-t1";
const CITED_BY_TASK = "dispatch://CORE-1/spec";
const COMMENT = "dispatch://CORE-1/comment/c-1";
const ISSUE = "dispatch://CORE-2";
const DOCUMENT = "dispatch://CORE/artifact/rollout-md";

/** A client holding what an issue page's landing seeds: the task's own `cites` read, whose words
 *  cite the spec of CORE-1, CORE-2's summary and rollout.md's. */
function seededClient(): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(referenceTargetsQuery([TASK], { cites: true }).queryKey, {
    targets: [
      { gone: false, kind: "block", name: "Draw it as dispatch://CORE-1/spec asks.", ref: TASK },
      { gone: false, kind: "artifact", name: "spec.md", ref: CITED_BY_TASK },
    ],
  });
  client.setQueryData(issueSummaryQuery("CORE-2").queryKey, {
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "todo",
    title: "Draw the outline",
  });
  client.setQueryData(documentSummaryQuery("CORE", "rollout-md").queryKey, {
    id: "artifact-1",
    kind: "doc",
    latest_version: 1,
    name: "rollout.md",
    project: "CORE",
    slug: "rollout-md",
  });
  return client;
}

test("an address the landing carried is not asked for, and a set it carried whole sends no request", async () => {
  const read = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(answerFor(refs))
  );
  try {
    const answer = await seededClient().fetchQuery(
      referenceTargetsQuery([TASK, ISSUE, DOCUMENT], { cites: true })
    );
    expect(read.mock.calls.length).toBe(0);
    // Each member in the set's order (sorted, as its key is), then what the task's words cite.
    expect(answer.targets).toEqual([
      { gone: false, kind: "block", name: "Draw it as dispatch://CORE-1/spec asks.", ref: TASK },
      { gone: false, kind: "issue", name: "Draw the outline", ref: ISSUE, status: "todo" },
      { gone: false, kind: "artifact", name: "rollout.md", ref: DOCUMENT },
      { gone: false, kind: "artifact", name: "spec.md", ref: CITED_BY_TASK },
    ]);
  } finally {
    read.mockRestore();
  }
});

test("a set the landing carried part of asks for the rest alone, and answers in the order asked", async () => {
  const read = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(answerFor(refs))
  );
  try {
    const answer = await seededClient().fetchQuery(
      referenceTargetsQuery([TASK, COMMENT, ISSUE], { cites: true })
    );
    expect(read.mock.calls.map((call) => call[0])).toEqual([[COMMENT]]);
    expect(answer.targets.map((target) => target.ref)).toEqual([
      TASK,
      COMMENT,
      ISSUE,
      CITED_BY_TASK,
    ]);
    expect(answer.targets[1]?.name).toBe(`words of ${COMMENT}`);
  } finally {
    read.mockRestore();
  }
});

// An event that moves a carried target marks its seed for a read again (`refreshQueries`), and a
// names read made after takes that seed as no answer: it asks for the address once more.
test("an address whose seed an event marked is asked for again", async () => {
  const read = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(answerFor(refs))
  );
  try {
    const client = seededClient();
    await client.invalidateQueries({
      queryKey: issueSummaryQuery("CORE-2").queryKey,
      refetchType: "none",
    });
    await client.invalidateQueries({
      queryKey: referenceTargetsQuery([TASK], { cites: true }).queryKey,
      refetchType: "none",
    });
    const answer = await client.fetchQuery(referenceTargetsQuery([TASK, ISSUE, DOCUMENT]));
    expect(read.mock.calls.map((call) => call[0])).toEqual([[TASK, ISSUE]]);
    expect(answer.targets.map((target) => target.ref)).toEqual([TASK, ISSUE, DOCUMENT]);
  } finally {
    read.mockRestore();
  }
});

test("initial names are withheld for a partial, invalidated or empty landing seed", async () => {
  for (const shape of ["partial", "invalidated", "empty"] as const) {
    const client = seededClient();
    if (shape === "invalidated") {
      await client.invalidateQueries({
        queryKey: referenceTargetsQuery([TASK], { cites: true }).queryKey,
        refetchType: "none",
      });
    }
    const refs = shape === "empty" ? [] : shape === "partial" ? [TASK, COMMENT] : [TASK, ISSUE];
    const names = new QueryObserver(
      client,
      referenceTargetsQuery(refs, { cites: true, initialFrom: client })
    );
    try {
      expect(names.getCurrentResult().data, shape).toBeUndefined();
      expect(names.getCurrentResult().status, shape).toBe("pending");
      expect(names.getCurrentResult().fetchStatus, shape).toBe("idle");
    } finally {
      names.destroy();
      client.clear();
    }
  }
});
