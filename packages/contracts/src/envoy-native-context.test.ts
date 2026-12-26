import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { contextId } from "./envoy-native-context";
import { sha256Hex } from "./sha256";

const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/context.json"), "utf8")
) as {
  vectors: {
    name: string;
    sid: string;
    scope: string;
    read_only: boolean;
    projects: string[];
    owner: string;
    binding_generation: number;
    json: string;
    ctx: string;
  }[];
};

test("context vectors hash exactly seven elements in UTF-8 project order", () => {
  expect(fixture.vectors.length).toBeGreaterThanOrEqual(12);
  for (const row of fixture.vectors) {
    expect({
      name: row.name,
      ctx: contextId(row.sid, row.scope, row.read_only, row.projects, row.owner, row.binding_generation),
    }).toEqual({ name: row.name, ctx: row.ctx });
    expect(JSON.parse(row.json)).toHaveLength(7);
    expect(sha256Hex(new TextEncoder().encode(row.json))).toBe(row.ctx);
  }
});

test("owner and binding changes cannot reuse a session context", () => {
  const base = contextId("ses_a", "named", false, ["INFRA"], "", 0);
  expect(contextId("ses_a", "named", false, ["INFRA"], "owner-a", 0)).not.toBe(base);
  expect(contextId("ses_a", "named", false, ["INFRA"], "", 1)).not.toBe(base);
});

test("context hashing refuses malformed text and inexact binding generations", () => {
  expect(() => contextId("ses_a", "named", false, ["\ud800"], "", 0)).toThrow();
  expect(() => contextId("ses_\udc00", "named", false, [], "", 0)).toThrow();
  expect(() => contextId("ses_a", "named", false, [], "\ud800", 0)).toThrow();
  for (const generation of [-1, 0.5, Number.MAX_SAFE_INTEGER + 1, Number.NaN]) {
    expect(() => contextId("ses_a", "named", false, [], "", generation)).toThrow();
  }
});
