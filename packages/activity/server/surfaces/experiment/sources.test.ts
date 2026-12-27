import { describe, expect, test } from "bun:test";
import type { SurfacePreparation } from "../../model";
import { surfaceSource } from "./sources";

const generation = "g2";
const observed = Date.parse("2026-12-26T12:00:00Z");
const preparation = (fields: Partial<SurfacePreparation>): SurfacePreparation => ({
  generation,
  observedAt: observed,
  completeFrom: null,
  failedAt: null,
  reason: null,
  ...fields,
});

describe("a surface's age beside the numbers it feeds", () => {
  test("a surface kept in this data set has its read time and no reason", () => {
    expect(surfaceSource(preparation({ reason: "an earlier refresh failed" }), generation)).toEqual(
      { observedAt: new Date(observed).toISOString(), reason: null }
    );
  });

  test("a surface left behind by the last refresh keeps its read time and its own reason", () => {
    expect(
      surfaceSource(preparation({ generation: "g1", reason: "the store was busy" }), generation)
    ).toEqual({ observedAt: new Date(observed).toISOString(), reason: "the store was busy" });
  });

  test("a surface left behind with no recorded reason still gives one", () => {
    const source = surfaceSource(preparation({ generation: "g1" }), generation);
    expect(source.observedAt).toBe(new Date(observed).toISOString());
    expect(source.reason).not.toBeNull();
  });

  test("a surface with no preparation has no read time and a reason", () => {
    const source = surfaceSource(null, generation);
    expect(source.observedAt).toBeNull();
    expect(source.reason).not.toBeNull();
  });

  test("a surface that never kept a write has no read time and its failure's reason", () => {
    expect(
      surfaceSource(
        preparation({ generation: null, observedAt: null, reason: "its refresh failed" }),
        generation
      )
    ).toEqual({ observedAt: null, reason: "its refresh failed" });
  });
});
