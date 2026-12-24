import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { effectCasesSchema, effectResponseSchema } from "./contract";
import { changeEffectRoutes, parseCases } from "./route";
import { beforeChangeCase as historicalCase } from "./test-case";

const url = "http://localhost/api/change-effect";
const emptyEvidence = {
  baseline: { total: null, samples: [] },
  comparison: { total: null, samples: [] },
  destination: {
    state: "unknown" as const,
    revision: null,
    at: null,
    detail: "No matching receipt in the selected source.",
    href: null,
  },
  coverage: [],
  changes: [],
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

test("unauthorized and malformed requests do not reach the source", async () => {
  let queried = false;
  const handler = createHandler(
    changeEffectRoutes([], async () => {
      queried = true;
      return emptyEvidence;
    })
  );
  expect((await handler(request({ case: "check-speed" }, null))).status).toBe(401);
  expect((await handler(request({ case: "check-speed", ...historicalCase }))).status).toBe(400);
  expect((await handler(request({ ...historicalCase, revision: "deadbeef" }))).status).toBe(400);
  expect((await handler(request({ case: "check-speed" }))).status).toBe(404);
  expect(queried).toBe(false);
});

test("historical replay binds the approved dates and exposure cutoff at the route boundary", async () => {
  const cases = parseCases(
    JSON.stringify([
      {
        id: "check-speed",
        label: "Faster checks",
        input: historicalCase,
        changeNumbers: [100, 101],
      },
    ])
  );
  const handler = createHandler(
    changeEffectRoutes(cases, async (input, signal, changeNumbers) => {
      expect(changeNumbers).toEqual([100, 101]);
      expect(signal.aborted).toBe(false);
      expect(input.cutoff).toBe("2026-01-20T06:00:00Z");
      expect(input.baseline).toEqual({ from: "2026-01-01T00:00:00Z", to: "2026-01-08T00:00:00Z" });
      expect(input.comparison).toEqual({
        from: "2026-01-13T00:00:00Z",
        to: "2026-01-20T00:00:00Z",
      });
      return emptyEvidence;
    })
  );
  const choices = await handler(
    new Request(`${url}/cases`, { headers: { "Tailscale-User-Login": "tester" } })
  );
  expect(effectCasesSchema.parse(await choices.json())).toEqual({
    rows: [{ id: "check-speed", label: "Faster checks" }],
  });
  const response = await handler(request({ case: "check-speed" }));
  expect(response.status).toBe(200);
  const result = effectResponseSchema.parse(await response.json());
  expect(result.verdict).toBe("not-verifiable");
  expect(result.baseline.total).toBeNull();
});

test("duplicate case IDs cannot silently select another change", () => {
  const entry = { id: "duplicate", label: "Example", input: historicalCase };
  expect(() => parseCases(JSON.stringify([entry, entry]))).toThrow();
});

test("only an archive observed by the cutoff can supply the matching case distribution", async () => {
  const id = "archived-waits";
  const archive = {
    repository: historicalCase.repository,
    window: historicalCase.baseline,
    observedAt: historicalCase.baseline.to,
    href: "https://example.org/archive",
    total: 3,
    samples: [23, 40],
  };
  const entry = { id, label: "Archive", input: historicalCase, baselineArchive: archive };
  const handler = createHandler(
    changeEffectRoutes(parseCases(JSON.stringify([entry])), async () => emptyEvidence)
  );
  const result = effectResponseSchema.parse(await (await handler(request({ case: id }))).json());
  expect(result.baseline).toEqual({
    total: 3,
    measured: 2,
    min: 23,
    p25: 23,
    median: 23,
    p75: 40,
    p90: 40,
    max: 40,
  });
  expect(result.comparison.total).toBeNull();
  expect(result.coverage[0]?.href).toBe(archive.href);
  for (const bad of [
    { ...archive, observedAt: "2026-01-21T00:00:00Z" },
    { ...archive, repository: "example/other" },
    { ...archive, window: historicalCase.comparison },
    { ...archive, total: 1 },
  ]) {
    expect(() => parseCases(JSON.stringify([{ ...entry, baselineArchive: bad }]))).toThrow();
  }
});
