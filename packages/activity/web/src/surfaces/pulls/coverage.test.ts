import { expect, test } from "bun:test";
import { pullsCoverageSources } from "../../../../server/surfaces/pulls/contract";
import type { Receipt } from "../../../../shared/contract";
import { absentSentence, absentSources } from "./coverage";

type Source = keyof typeof pullsCoverageSources;

function receipt(unknown: readonly Source[]): Receipt {
  return {
    scope: { kind: "all" },
    window: { from: "2026-12-24T00:00:00.000Z", to: "2026-12-25T00:00:00.000Z" },
    label: "All projects",
    generation: "g",
    publishedAt: "2026-12-25T00:00:00.000Z",
    refreshError: null,
    coverage: (Object.keys(pullsCoverageSources) as Source[]).map((source) => ({
      source: pullsCoverageSources[source],
      host: null,
      through: unknown.includes(source) ? null : "2026-12-25T00:00:00.000Z",
      state: unknown.includes(source) ? "unknown" : "partial",
      detail: null,
    })),
  };
}

test("only a source unknown for the whole selection is absent", () => {
  expect([...absentSources(receipt([]))]).toEqual([]);
  expect([...absentSources(receipt(["attempts", "jobs"]))]).toEqual(["attempts", "jobs"]);
  expect([...absentSources(receipt(["credit", "states"]))]).toEqual([]);
  expect([...absentSources(undefined)]).toEqual([]);
});

test("one sentence names the absent units that have a column", () => {
  expect(absentSentence(new Set())).toBeUndefined();
  expect(absentSentence(new Set(["unresolved"] as const))).toBeUndefined();
  expect(absentSentence(new Set(["jobs"] as const))).toBe("No jobs are recorded.");
  expect(absentSentence(absentSources(receipt(["jobs", "attempts"])))).toBe(
    "No workflow attempts or jobs are recorded."
  );
  expect(
    absentSentence(absentSources(receipt(["reviews", "attempts", "jobs", "unresolved"])))
  ).toBe("No reviews, workflow attempts or jobs are recorded.");
});
