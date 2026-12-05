import { describe, expect, test } from "bun:test";

import { CENSUS_KINDS, kindsForGroup } from "../../../scripts/data-census/kinds";

const EXPECTED_WIRE_KINDS = [
  "assertion-of-any-or-unknown",
  "hand-written-wire-type",
  "api-path-literal",
  "e2e-api-route-literal",
  "fetch-to-dispatch",
  "client-route-method",
  "api-types-export",
  "tab-storage-shape-import",
  "zod-import",
  "ajv-import",
  "api-types-file",
  "hand-written-shapes-file",
] as const;

const EXPECTED_READS_KINDS = [
  "query-key-literal",
  "api-singleton-import",
  "event-refresh-rule",
  "api-imports-feature",
  "event-head-read",
  "shared-worker",
  "timer-read",
] as const;

describe("data census kinds inventory", () => {
  test("the wire group holds its twelve kinds and the reads group its seven, in order, each id once", () => {
    const wire = kindsForGroup("wire").map((k) => k.id);
    const reads = kindsForGroup("reads").map((k) => k.id);

    expect(wire).toEqual([...EXPECTED_WIRE_KINDS]);
    expect(reads).toEqual([...EXPECTED_READS_KINDS]);
    expect(CENSUS_KINDS.map((k) => k.id)).toEqual([
      ...EXPECTED_WIRE_KINDS,
      ...EXPECTED_READS_KINDS,
    ]);
    expect(new Set(CENSUS_KINDS.map((k) => k.id)).size).toBe(19);
  });

  test("timer-read is the sole inventory kind, and every other kind is a breach", () => {
    const inventory = CENSUS_KINDS.filter((k) => k.role === "inventory").map((k) => k.id);
    const breaches = CENSUS_KINDS.filter((k) => k.role === "breach").map((k) => k.id);

    expect(inventory).toEqual(["timer-read"]);
    expect(breaches.length).toBe(18);
  });
});
