import { describe, expect, test } from "bun:test";
import { compareParity, type ParitySnapshot } from "./acceptance/inbox-thread-parity-compare";

const snapshot = (...keys: string[]): ParitySnapshot => ({
  fixture: "inbox-thread-parity-1",
  records: keys.map((key) => ({ evidence: { recorded: true }, key })),
  schema: 1,
  updates: [],
});

describe("the parity comparison needs a record of each kind it compares", () => {
  test("fails a kind neither recording holds a record of, and passes the kinds both hold", () => {
    const both = snapshot("issue-comment/first", "issue-comment/repeated");
    expect(compareParity(both, both, "base", ["issue-comment"])).toEqual([]);
    expect(compareParity(both, both, "base", ["issue-comment", "spec-comment"])).toEqual([
      "spec-comment: neither recording holds a record of this kind",
    ]);
  });

  test("passes a kind only one recording holds a record of", () => {
    const base = snapshot("issue-comment/first", "spec-comment/first");
    const failures = compareParity(base, snapshot("issue-comment/first"), "base", [
      "issue-comment",
      "spec-comment",
    ]);
    expect(failures).not.toContain("spec-comment: neither recording holds a record of this kind");
  });
});
