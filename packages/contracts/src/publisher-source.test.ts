import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { COPY_PUBLISHERS } from "./envoy-native-copy";
import {
  PUBLISHER_SOURCE_LANES,
  PUBLISHER_SOURCE_TABLE_VERSION,
  publisherSourceAllowed,
} from "./publisher-source";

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
  expect(vectors.length).toBeGreaterThanOrEqual(80);
});

for (const { source, origin_subject: originSubject, allowed } of vectors) {
  test(`${source || "no source"} on ${originSubject} ${allowed ? "passes" : "is refused"}`, () => {
    expect(publisherSourceAllowed(source, originSubject)).toBe(allowed);
  });
}

test("each source with a lane of its own is a copy's publisher, and the vectors hold each lane", () => {
  const lanes = Object.entries(PUBLISHER_SOURCE_LANES);
  const own = lanes.filter(([source, prefixes]) =>
    prefixes.some((lane) =>
      lanes.every(([other, theirs]) => other === source || !theirs.includes(lane))
    )
  );
  expect(COPY_PUBLISHERS as readonly string[]).toEqual(
    expect.arrayContaining(own.map(([source]) => source))
  );
  for (const [source, prefixes] of lanes)
    for (const lane of prefixes) {
      const onLane = new RegExp(`^${lane.replaceAll(".", "\\.").replaceAll("*", "[^.]+")}`);
      expect(
        vectors.some((v) => v.source === source && v.allowed && onLane.test(v.origin_subject)),
        `${source} on ${lane}`
      ).toBe(true);
    }
});
