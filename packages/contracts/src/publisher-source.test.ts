import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  PUBLISHER_SOURCE_LANES,
  PUBLISHER_SOURCE_TABLE_VERSION,
  publisherSourceAllowed,
} from "./publisher-source";

// fixtures/envoy-native/publisher-source.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/publisher_source_vectors_test.go), so the two tables cannot
// drift apart.
const { table_version, vectors } = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/publisher-source.json"), "utf8")
) as {
  table_version: number;
  vectors: { source: string; origin_subject: string; allowed: boolean }[];
};

test("the shared vectors are written for PUBLISHER_SOURCE_TABLE_VERSION", () => {
  expect(table_version).toBe(PUBLISHER_SOURCE_TABLE_VERSION);
});

// So that a row added without vectors of its own fails.
test("the shared vectors hold their rows, each lane of each row allowing its source", () => {
  expect(vectors.length).toBeGreaterThanOrEqual(74);
  for (const [source, prefixes] of Object.entries(PUBLISHER_SOURCE_LANES)) {
    for (const prefix of prefixes) {
      const onLane = vectors.filter(
        (v) => v.source === source && v.origin_subject.startsWith(prefix)
      );
      expect(onLane.some((v) => v.allowed)).toBe(true);
    }
    expect(vectors.some((v) => v.source === source && !v.allowed)).toBe(true);
  }
});

describe("publisherSourceAllowed", () => {
  for (const vector of vectors) {
    const source = vector.source === "" ? "no source" : vector.source;
    const subject = vector.origin_subject === "" ? "no subject" : vector.origin_subject;
    test(`${source} from ${subject} is ${vector.allowed ? "allowed" : "refused"}`, () => {
      expect(publisherSourceAllowed(vector.source, vector.origin_subject)).toBe(vector.allowed);
    });
  }
});
