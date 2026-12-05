import { describe, expect, test } from "bun:test";

import {
  type BaselineFile,
  compareAgainstRef,
  compareWithBaseline,
  validateBaselineFile,
} from "../../../scripts/data-census/against";
import { type CensusResult, kindsForGroup } from "../../../scripts/data-census/kinds";
import { formatReport } from "../../../scripts/data-census/main";

function makeBaseline(
  wireOverrides: Readonly<Record<string, number>> = {},
  readsOverrides: Readonly<Record<string, number>> = {},
  header = "Baseline counts for bun run census:data. Each value only goes down; a pull request that lowers a count lowers its value in the same pull request, and bun run census:data --against <base> shows a raised value."
): BaselineFile {
  const wire: Record<string, number> = {};
  for (const kind of kindsForGroup("wire")) wire[kind.id] = wireOverrides[kind.id] ?? 0;
  const reads: Record<string, number> = {};
  for (const kind of kindsForGroup("reads")) reads[kind.id] = readsOverrides[kind.id] ?? 0;
  return { "//": header, reads, wire };
}

describe("baseline comparisons", () => {
  test("count above baseline fails --baseline and row; count below passes --baseline and fails row; equal passes both", () => {
    const baseline = makeBaseline({
      "api-path-literal": 5,
      "assertion-of-any-or-unknown": 10,
      "zod-import": 2,
    });
    const counts = {
      ...baseline.wire,
      "api-path-literal": 4, // below
      "assertion-of-any-or-unknown": 12, // above
      "zod-import": 2, // equal
    };

    const cmp = compareWithBaseline("wire", counts, baseline);
    expect(cmp.above).toEqual([{ baseline: 10, count: 12, kind: "assertion-of-any-or-unknown" }]);
    expect(cmp.below).toEqual([{ baseline: 5, count: 4, kind: "api-path-literal" }]);
    expect(cmp.passesBaselineFlag).toBe(false);
    expect(cmp.passesStrictRow).toBe(false);

    const lowerOnly = compareWithBaseline(
      "wire",
      { ...baseline.wire, "api-path-literal": 4 },
      baseline
    );
    expect(lowerOnly.passesBaselineFlag).toBe(true);
    expect(lowerOnly.passesStrictRow).toBe(false);
    expect(lowerOnly.below).toEqual([{ baseline: 5, count: 4, kind: "api-path-literal" }]);

    const equal = compareWithBaseline("wire", baseline.wire, baseline);
    expect(equal.passesBaselineFlag).toBe(true);
    expect(equal.passesStrictRow).toBe(true);
  });

  test("a kind missing from the baseline file is above it with no baseline value, and the report says it is missing", () => {
    const raw = makeBaseline();
    const baseline: BaselineFile = {
      "//": raw["//"],
      reads: raw.reads,
      wire: Object.fromEntries(Object.entries(raw.wire).filter(([k]) => k !== "zod-import")),
    };

    const counts = { ...raw.wire, "zod-import": 3 };
    const cmp = compareWithBaseline("wire", counts, baseline);
    expect(cmp.above).toEqual([{ baseline: undefined, count: 3, kind: "zod-import" }]);
    expect(cmp.passesBaselineFlag).toBe(false);

    const census: CensusResult = {
      allPackageFilesCount: 1,
      counts,
      fetchUrlNotRead: [],
      filesRead: 1,
      group: "wire",
      hits: {},
      productionFilesCount: 1,
      unknownReasons: [],
    };
    const report = formatReport(census, { baselineComparison: cmp, json: false });
    expect(report.exitCode).toBe(1);
    expect(report.lines).toContain("baseline exceeded: zod-import count=3 (missing from baseline)");
    expect(report.lines.join("\n")).not.toContain("baseline=-1");
  });

  test("--against compares each head baseline value with the ref's baseline value where the ref's baseline file has one", () => {
    const refBaseline = makeBaseline({ "assertion-of-any-or-unknown": 10, "zod-import": 2 });
    const headBaseline = makeBaseline({ "assertion-of-any-or-unknown": 11, "zod-import": 1 });
    const refCounts = { ...refBaseline.wire, "assertion-of-any-or-unknown": 50 };

    const cmp = compareAgainstRef("wire", headBaseline, refBaseline, refCounts);
    expect(cmp.source).toBe("ref-baseline");
    expect(cmp.raised).toEqual([
      { headBaseline: 11, kind: "assertion-of-any-or-unknown", refValue: 10 },
    ]);
  });

  test("--against compares each head baseline value with the ref's census count where the ref has no baseline file", () => {
    const headBaseline = makeBaseline({ "api-path-literal": 4, "e2e-api-route-literal": 20 });
    const refCounts = {
      ...headBaseline.wire,
      "api-path-literal": 3,
      "e2e-api-route-literal": 20,
    };

    const cmp = compareAgainstRef("wire", headBaseline, undefined, refCounts);
    expect(cmp.source).toBe("ref-census");
    expect(cmp.raised).toEqual([{ headBaseline: 4, kind: "api-path-literal", refValue: 3 }]);
  });

  test("validateBaselineFile enforces matching kinds and the only-goes-down header", () => {
    expect(validateBaselineFile(makeBaseline())).toEqual([]);

    const badHeader = makeBaseline({}, {}, "Some counts");
    expect(validateBaselineFile(badHeader).join("\n")).toContain("only goes down");

    const raw = makeBaseline();
    const missingKind: BaselineFile = {
      "//": raw["//"],
      reads: raw.reads,
      wire: Object.fromEntries(Object.entries(raw.wire).filter(([k]) => k !== "zod-import")),
    };
    expect(validateBaselineFile(missingKind).join("\n")).toContain("zod-import");

    const extraKind: BaselineFile = {
      "//": raw["//"],
      reads: { ...raw.reads, "not-a-kind": 0 },
      wire: raw.wire,
    };
    expect(validateBaselineFile(extraKind).join("\n")).toContain("not-a-kind");
  });
});
