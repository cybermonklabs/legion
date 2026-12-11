import { describe, expect, test } from "bun:test";
import { compiledBlockSchema } from "../../doc/schema";
import {
  commentTargets,
  graphMenuAdmission,
  lensEligibility,
  lifeVisibilityMarks,
  nodeRenderers,
  noRowRules,
} from "./node-kind-tables";

// Non-block kinds mirror nodeRegistry in packages/envoy/internal/dispatch/refs/visibility.go.
// Store-only types mirror the served schema's store_types, seeded by
// store/migrations/20261109051232_graph_supertags.up.sql and the lens catalogue migration.
// They include schema and resource kinds even when their explicit rule is "no row".
const NON_BLOCK_KINDS = [
  "issue",
  "artifact",
  "ask",
  "comment",
  "message",
  "component",
  "block",
  "ask_block",
  "comment_block",
  "message_block",
  "person",
  "session",
  "role",
  "page",
  "lens_kind",
  "constraint",
  "lens",
  "lens_block",
  "risk",
  "interaction",
  "supertag",
  "attribute",
  "document",
  "document version",
  "result",
  "criterion",
  "delivery_attempt",
] as const;

const BLOCK_KINDS = [
  "callout",
  "ask",
  "requirement",
  "plan_task",
  "check",
  "decision",
  "reading",
  "plan_role",
] as const;
const INVENTORY = new Set<string>([...NON_BLOCK_KINDS, ...BLOCK_KINDS]);
const schema = compiledBlockSchema as typeof compiledBlockSchema & {
  readonly store_types?: readonly { readonly name: string }[];
};
const servedKinds = [
  ...schema.types.map((kind) => kind.name),
  ...(schema.store_types ?? []).map((kind) => kind.name),
];

const tables: Record<string, Readonly<Record<string, unknown>>> = {
  renderer: nodeRenderers,
  "Lens eligibility": lensEligibility,
  "comment-on-text target": commentTargets,
  "life/visibility marks": lifeVisibilityMarks,
  "Graph-menu admission": graphMenuAdmission,
  "no-row rule": noRowRules,
};

test("UT-01 the inventory includes every kind declared by the compiled served schema", () => {
  expect(servedKinds.filter((kind) => !INVENTORY.has(kind))).toEqual([]);
});

describe("UT-01 every received kind has six explicit dispositions", () => {
  for (const kind of [...new Set([...INVENTORY, ...servedKinds])].sort()) {
    test(kind, () => {
      const missing = Object.entries(tables)
        .filter(([, table]) => !Object.hasOwn(table, kind) || table[kind] === undefined)
        .map(([name]) => name);
      expect(missing, `${kind} has no entry in: ${missing.join(", ")}`).toEqual([]);
    });
  }
});
