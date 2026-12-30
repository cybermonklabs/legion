import { expect, test } from "bun:test";
import {
  type PullCounts,
  type PullRow,
  pullsCoverageSources,
} from "../../../../server/surfaces/pulls/contract";
import type { Receipt } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";

await registerDom("http://activity.test/pulls");
const { absentSentence, absentSources, dashRows } = await import("./coverage");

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

test("a sentence appears only when a unit with a column has no record, and it names the set", () => {
  expect(absentSentence(new Set())).toBeUndefined();
  expect(absentSentence(new Set(["unresolved"] as const))).toBeUndefined();
  const jobs = absentSentence(absentSources(receipt(["jobs"])));
  const workflow = absentSentence(absentSources(receipt(["jobs", "attempts"])));
  expect(jobs).toContain("jobs");
  expect(jobs).not.toContain("workflow attempts");
  expect(workflow).toContain("workflow attempts");
  expect(workflow).toContain("jobs");
  expect(workflow).not.toContain("reviews");
});

test("a loaded row has a dash when a shown unit has no record; a row not loaded or with no GitHub record has none", () => {
  const known: PullCounts = {
    reviews: 1,
    decisions: 0,
    attempts: 0,
    requests: 0,
    jobs: 2,
    unresolved: 0,
  };
  const row = (
    number: number,
    counts: Partial<PullCounts>,
    record: PullRow["record"] = "loaded"
  ): PullRow => ({
    repo: "demo/pull-receipts",
    number,
    title: "Change",
    state: "open",
    decision: null,
    updatedAt: null,
    issues: ["DEMO-1"],
    counts: { ...known, ...counts },
    failedJobs: 0,
    changesRequested: 0,
    record,
    behind: false,
  });
  const rows = [
    row(1, {}),
    row(2, { attempts: null }),
    row(3, { jobs: null, requests: null }),
    row(4, { unresolved: null }),
  ];
  expect(dashRows(rows, ["reviews", "decisions", "attempts", "jobs"])).toBe(2);
  expect(dashRows(rows, ["reviews", "decisions", "jobs"])).toBe(1);
  const empty: Partial<PullCounts> = {
    reviews: null,
    decisions: null,
    attempts: null,
    requests: null,
    jobs: null,
    unresolved: null,
  };
  const units = ["reviews", "decisions", "attempts", "jobs"] as const;
  expect(dashRows([row(5, empty)], units)).toBe(1);
  expect(dashRows([row(6, empty, "not_loaded"), row(7, empty, "none")], units)).toBe(0);
});
