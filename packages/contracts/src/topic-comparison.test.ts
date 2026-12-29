import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/topic-comparison.json";
import { topicRefusal } from "./topic-comparison";

test("stored topic comparison follows the shared genuine and forged cases", () => {
  for (const row of vectors) {
    expect(topicRefusal(row.subject, row.topic), row.name).toBe(row.refusal);
  }
});
