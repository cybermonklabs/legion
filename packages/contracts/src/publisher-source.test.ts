import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { PUBLISHER_SOURCE_TABLE_VERSION, publisherSourceAllowed } from "./publisher-source";

// fixtures/envoy-native/publisher-source.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/publisher_source_vectors_test.go), so the two tables cannot
// drift apart.
const { table_version: tableVersion, vectors } = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/publisher-source.json"), "utf8")
) as {
  table_version: number;
  vectors: { source: string; origin_subject: string; allowed: boolean }[];
};

test("the shared vectors are written for this table's version", () => {
  expect(tableVersion).toBe(PUBLISHER_SOURCE_TABLE_VERSION);
});

test("the shared vectors hold their rows", () => {
  expect(vectors.length).toBeGreaterThanOrEqual(33);
});

test("each publisher source passes on its origin subject exactly when its vector says", () => {
  for (const { source, origin_subject: originSubject, allowed } of vectors) {
    expect({
      source,
      originSubject,
      allowed: publisherSourceAllowed(source, originSubject),
    }).toEqual({ source, originSubject, allowed });
  }
});
