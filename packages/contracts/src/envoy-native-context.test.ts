import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { contextId } from "./envoy-native-context";
import { sha256Hex } from "./sha256";

// The context-id vectors, fixtures/envoy-native/context.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/context_vectors_test.go).
const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/context.json"), "utf8")
) as {
  vectors: {
    name: string;
    sid: string;
    scope: string;
    read_only: boolean;
    projects: string[];
    json: string;
    ctx: string;
  }[];
};

test("each context id is its vector's, sorted bytewise and changed by read_only and the session", () => {
  expect(fixture.vectors.length).toBeGreaterThanOrEqual(9);
  for (const row of fixture.vectors) {
    expect({
      name: row.name,
      ctx: contextId(row.sid, row.scope, row.read_only, row.projects),
    }).toEqual({ name: row.name, ctx: row.ctx });
    expect(sha256Hex(new TextEncoder().encode(row.json))).toBe(row.ctx);
  }
});

test("a context id refuses text with no UTF-8 encoding", () => {
  expect(() => contextId("ses_a", "projects", false, ["\ud800"])).toThrow();
  expect(() => contextId("ses_\udc00", "projects", false, [])).toThrow();
});
