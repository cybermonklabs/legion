import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { effectCasesSchema, effectMergeSchema, effectResponseSchema } from "./contract";
import type { EffectEvidence } from "./method";
import { changeEffectRoutes, parseCases } from "./route";
import { beforeChangeCase as historicalCase } from "./test-case";

const url = "http://localhost/api/change-effect";
const emptyEvidence: EffectEvidence = {
  baseline: { total: null, failed: null, samples: [] },
  comparison: { total: null, failed: null, samples: [] },
  destination: {
    state: "unknown",
    revision: null,
    at: null,
    detail: "No matching receipt in the selected source.",
    href: null,
  },
  coverage: [],
  changes: [],
  containment: null,
  criteriaRecord: { verified: false, detail: "The reader set these criteria." },
};
const passingNumbers = Array.from({ length: 20 }, () => 60_000);
const observedEvidence: EffectEvidence = {
  ...emptyEvidence,
  baseline: { total: 20, failed: 0, samples: passingNumbers.map((value) => value * 2) },
  comparison: { total: 20, failed: 0, samples: passingNumbers },
  destination: {
    state: "observed",
    revision: historicalCase.revision,
    at: "2026-01-20T05:42:00Z",
    detail: "Observed in the selected workflow.",
    href: null,
  },
};
const noMerge = async () => {
  throw new Error("The merge lookup was not expected.");
};

function request(body: unknown, caller: string | null = "tester") {
  return new Request(url, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...(caller ? { "Tailscale-User-Login": caller } : {}),
    },
    body: JSON.stringify(body),
  });
}

test("unauthorized, malformed and future-cutoff requests do not reach the source", async () => {
  let queried = false;
  const handler = createHandler(
    changeEffectRoutes([], {
      evidence: async () => {
        queried = true;
        return emptyEvidence;
      },
      merge: noMerge,
    })
  );
  const tomorrow = new Date(Date.now() + 86_400_000).toISOString();
  expect((await handler(request({ case: "check-speed" }, null))).status).toBe(401);
  expect((await handler(request({ case: "check-speed", ...historicalCase }))).status).toBe(400);
  expect((await handler(request({ ...historicalCase, revision: "deadbeef" }))).status).toBe(400);
  const future = await handler(request({ ...historicalCase, cutoff: tomorrow }));
  expect(future.status).toBe(400);
  expect((await future.json()).error.message).toBe(
    "cutoff: Set the cutoff at or before the current time."
  );
  expect((await handler(request({ case: "check-speed" }))).status).toBe(404);
  expect(queried).toBe(false);
});

test.each([
  ["root", "SAMPLE-17"],
  ["project", "SAMPLE"],
  ["experiment", "wren-one"],
])("repository comparison endpoints refuse %s before reading data", async (field, value) => {
  const handler = createHandler(
    changeEffectRoutes([{ id: "check-speed", label: "Faster checks", input: historicalCase }], {
      evidence: async () => {
        throw new Error("A scoped request reached the comparison source.");
      },
      merge: noMerge,
    })
  );
  const scoped = new URLSearchParams({ [field]: value });
  const headers = { "Tailscale-User-Login": "tester" };
  const requests = [
    new Request(`${url}?${scoped}`, {
      method: "POST",
      headers: { ...headers, "Content-Type": "application/json" },
      body: JSON.stringify({ case: "check-speed" }),
    }),
    new Request(`${url}/cases?${scoped}`, { headers }),
    new Request(
      `${url}/merge?repository=${encodeURIComponent(historicalCase.repository)}&number=37&${scoped}`,
      { headers }
    ),
  ];
  const results = await Promise.all(
    requests.map(async (request) => {
      const response = await handler(request);
      return { status: response.status, field: (await response.json()).error?.field };
    })
  );
  expect(results).toEqual(requests.map(() => ({ status: 400, field })));
});

test("a configured case runs with its own windows and cutoff, whatever the request says", async () => {
  const cases = parseCases(
    JSON.stringify([
      {
        id: "check-speed",
        label: "Faster checks",
        note: "Runs after the merge include unrebased pull requests.",
        input: historicalCase,
        changeNumbers: [100, 101],
      },
    ])
  );
  const handler = createHandler(
    changeEffectRoutes(cases, {
      merge: noMerge,
      evidence: async (input, signal, changeNumbers) => {
        expect(changeNumbers).toEqual([100, 101]);
        expect(signal.aborted).toBe(false);
        expect(input).toEqual(historicalCase);
        return observedEvidence;
      },
    })
  );
  const choices = await handler(
    new Request(`${url}/cases`, { headers: { "Tailscale-User-Login": "tester" } })
  );
  expect(effectCasesSchema.parse(await choices.json())).toEqual({
    rows: [
      {
        id: "check-speed",
        label: "Faster checks",
        note: "Runs after the merge include unrebased pull requests.",
      },
    ],
  });
  const response = await handler(request({ case: "check-speed" }));
  expect(response.status).toBe(200);
  const result = effectResponseSchema.parse(await response.json());
  expect(result.input).toEqual(historicalCase);
  expect(result.verdict).toBe("not-verifiable");
  expect(result.reasons).toEqual([
    "The comparison starts before the change.",
    "The comparison starts before the destination saw the selected revision.",
  ]);
});

test("duplicate case IDs cannot silently select another change", () => {
  const entry = { id: "duplicate", label: "Example", input: historicalCase };
  expect(() => parseCases(JSON.stringify([entry, entry]))).toThrow();
});

test("only an archive observed by the cutoff can supply the matching case distribution", async () => {
  const id = "archived-waits";
  const baselineArchive = {
    repository: historicalCase.repository,
    window: historicalCase.baseline,
    observedAt: historicalCase.baseline.to,
    href: "https://example.org/archive",
    total: 3,
    samples: [23, 40],
  };
  const comparisonArchive = {
    ...baselineArchive,
    window: historicalCase.comparison,
    observedAt: historicalCase.comparison.to,
    href: "https://example.org/later-archive",
    total: 2,
    samples: [11, 12],
  };
  const entry = { id, label: "Archive", input: historicalCase, baselineArchive, comparisonArchive };
  const handler = createHandler(
    changeEffectRoutes(parseCases(JSON.stringify([entry])), {
      evidence: async () => ({
        ...emptyEvidence,
        coverage: [
          {
            source: "Merged pull requests: baseline",
            state: "unknown",
            through: null,
            detail: "Partial.",
          },
          { source: "CI wait intervals", state: "unknown", through: null, detail: "Not rebuilt." },
        ],
      }),
      merge: noMerge,
    })
  );
  const result = effectResponseSchema.parse(await (await handler(request({ case: id }))).json());
  expect(result.baseline).toEqual({
    total: 3,
    measured: 2,
    failed: null,
    min: 23,
    p25: 23,
    median: 23,
    p75: 40,
    p90: 40,
    max: 40,
  });
  expect(result.comparison).toMatchObject({ total: 2, measured: 2, median: 11 });
  expect(result.coverage.map(({ source, href }) => [source, href])).toEqual([
    ["Merged pull requests: baseline", undefined],
    ["CI wait intervals", undefined],
    ["Archived CI wait: baseline", baselineArchive.href],
    ["Archived CI wait: comparison", comparisonArchive.href],
  ]);
  expect(result.coverage[0]?.detail).toBe(
    "Partial. The archived replay supplies the baseline and comparison windows instead."
  );
  for (const bad of [
    { ...baselineArchive, observedAt: "2026-01-21T00:00:00Z" },
    { ...baselineArchive, repository: "example/other" },
    { ...baselineArchive, window: historicalCase.comparison },
    { ...baselineArchive, total: 1 },
  ]) {
    expect(() => parseCases(JSON.stringify([{ ...entry, baselineArchive: bad }]))).toThrow();
  }
});

test("the merge lookup validates its fields before it reads the store", async () => {
  const reads: unknown[] = [];
  const found = {
    number: 24,
    revision: "a".repeat(40),
    mergedAt: "2026-01-02T00:00:00.000Z",
    base: "main",
    href: "https://github.com/example/project/pull/24",
    workflows: [],
  };
  const handler = createHandler(
    changeEffectRoutes([], {
      evidence: async () => emptyEvidence,
      merge: async (repository, number, cutoffMs, signal) => {
        reads.push([repository, number]);
        expect(Number.isSafeInteger(cutoffMs)).toBe(true);
        expect(signal.aborted).toBe(false);
        return number === 24 ? found : null;
      },
    })
  );
  const lookup = (query: string) =>
    handler(
      new Request(`${url}/merge?${query}`, { headers: { "Tailscale-User-Login": "tester" } })
    );
  for (const query of [
    "repository=Example/Project&number=0",
    "repository=Example/Project&number=0x18",
    "repository=Example/Project&number=2.4e1",
    "repository=example&number=24",
    "number=24",
  ]) {
    expect((await lookup(query)).status).toBe(400);
  }
  expect(reads).toEqual([]);
  const response = await lookup("repository=Example/Project&number=24");
  expect(response.status).toBe(200);
  expect(effectMergeSchema.parse(await response.json())).toEqual(found);
  expect((await lookup("repository=example/project&number=25")).status).toBe(404);
  expect(reads).toEqual([
    ["example/project", 24],
    ["example/project", 25],
  ]);
});
