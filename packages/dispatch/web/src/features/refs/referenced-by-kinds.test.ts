import { describe, expect, test } from "bun:test";
import type { GraphEdge, GraphEdgeKind } from "@legion/contracts";

import { graphNode } from "../../__tests__/graph-fixture";
import { compiledBlockSchema } from "../doc/schema";
import { drawnKinds, drawsEdge } from "./referenced-by-kinds";

const OLDER_NAMES: readonly GraphEdgeKind[] = [
  "child_of",
  "blocked_by",
  "attached_to",
  "depends_on",
];

const STRUCTURAL_KINDS: readonly GraphEdgeKind[] = [
  "mentions",
  "anchored_to",
  "owned_by",
  "replies_to",
  "answers",
  "followed_by",
  "part_of",
  "needs",
  "affects",
  "changed_by_run",
  "has_kind",
  "triggered_by",
  "constrained_by",
  "prevented_by",
  "authored_by",
];

const MANIFEST_ATTRIBUTE_NAMES = compiledBlockSchema.types.flatMap((type) =>
  Object.keys(type.attributes)
);

const NAMES_NO_BUILD_DECLARES = [
  "a-kind-no-build-declares",
  "",
  "constructor",
  "hasOwnProperty",
  "toString",
  "valueOf",
  "__proto__",
];

const UNDRAWN_NODE_KINDS = ["project", "decision", "document", ...NAMES_NO_BUILD_DECLARES];

function edgeOf(kind: string, nodeKind: string): GraphEdge {
  return {
    created_at: "2026-11-30T00:00:00Z",
    direction: "in",
    kind,
    node: graphNode({ id: "node-1", kind: nodeKind as GraphEdge["node"]["kind"] }),
    source_seq: 1,
  };
}

const { edgeKinds, nodeKinds } = drawnKinds();

const EDGE_KINDS = [
  ...new Set([
    ...edgeKinds,
    ...STRUCTURAL_KINDS,
    ...OLDER_NAMES,
    ...MANIFEST_ATTRIBUTE_NAMES,
    ...nodeKinds,
    ...NAMES_NO_BUILD_DECLARES,
  ]),
];
const NODE_KINDS = [...new Set([...nodeKinds, ...UNDRAWN_NODE_KINDS, ...STRUCTURAL_KINDS])];

describe("drawnKinds", () => {
  test("names the edge kinds drawsEdge draws, of every kind the graph or the manifest names, but no older name of one", () => {
    const drawn = EDGE_KINDS.filter((kind) => drawsEdge(edgeOf(kind, "issue")));
    expect([...drawn].sort()).toEqual([...edgeKinds, ...OLDER_NAMES].sort());
  });

  test("names exactly the citing node kinds drawsEdge draws", () => {
    const drawn = NODE_KINDS.filter((nodeKind) => drawsEdge(edgeOf("mentions", nodeKind)));
    expect([...drawn].sort()).toEqual([...nodeKinds]);
  });

  test("drawsEdge draws an edge of each named edge kind from each named node kind", () => {
    const undrawn = edgeKinds.flatMap((kind) =>
      nodeKinds.filter((nodeKind) => !drawsEdge(edgeOf(kind, nodeKind))).map((n) => `${kind}/${n}`)
    );
    expect(undrawn).toEqual([]);
  });

  test("drawsEdge draws no edge of a kind with no name in it, from any node kind", () => {
    const named: readonly string[] = [...edgeKinds, ...OLDER_NAMES];
    const other = EDGE_KINDS.filter((kind) => !named.includes(kind));
    expect(other.length).toBeGreaterThan(0);
    const drawn = other.flatMap((kind) =>
      NODE_KINDS.filter((nodeKind) => drawsEdge(edgeOf(kind, nodeKind))).map((n) => `${kind}/${n}`)
    );
    expect(drawn).toEqual([]);
  });

  test("drawsEdge draws no edge from a node kind it does not name, of any edge kind", () => {
    const other = NODE_KINDS.filter((nodeKind) => !nodeKinds.includes(nodeKind));
    expect(other.length).toBeGreaterThan(0);
    const drawn = other.flatMap((nodeKind) =>
      EDGE_KINDS.filter((kind) => drawsEdge(edgeOf(kind, nodeKind))).map((k) => `${k}/${nodeKind}`)
    );
    expect(drawn).toEqual([]);
  });

  test("names every structural kind and every block[] attribute of the manifest", () => {
    const blockLists = compiledBlockSchema.types.flatMap((type) =>
      Object.entries(type.attributes)
        .filter(([, attribute]) => attribute.kind === "block[]")
        .map(([name]) => name)
    );
    expect(blockLists.length).toBeGreaterThan(0);
    expect(edgeKinds).toEqual(expect.arrayContaining([...STRUCTURAL_KINDS, ...blockLists]));
  });

  test("gives each list sorted, each kind once, and lists of the same kinds at every call", () => {
    expect(edgeKinds).toEqual([...new Set(edgeKinds)].sort());
    expect(nodeKinds).toEqual([...new Set(nodeKinds)].sort());
    expect(drawnKinds()).toEqual({ edgeKinds, nodeKinds });
  });

  test("a change a caller makes to the lists it was given reaches no later call", () => {
    const given = drawnKinds();
    given.edgeKinds.push("a-kind-no-build-declares");
    given.nodeKinds.splice(0, given.nodeKinds.length);
    expect(drawnKinds()).toEqual({ edgeKinds, nodeKinds });
  });
});
