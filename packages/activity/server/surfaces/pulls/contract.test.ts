import { expect, test } from "bun:test";
import { pullEventSchema } from "./contract";

const witness = {
  id: "review:6482745324",
  kind: "review",
  label: "legion-reviewer[bot]",
  outcome: "approved",
  at: "2026-12-23T16:10:15.000Z",
  receivedAt: "2026-12-23T16:10:19.827Z",
  revision: null,
  url: "https://github.com/cybermonklabs/legion/pull/11101#pullrequestreview-6482745324",
  runId: null,
  attempt: null,
  finding: false,
};

test("review links accept safe evidence but refuse script URLs", () => {
  expect(pullEventSchema.safeParse(witness).success).toBe(true);
  expect(pullEventSchema.safeParse({ ...witness, url: "javascript:alert(1)" }).success).toBe(false);
});
