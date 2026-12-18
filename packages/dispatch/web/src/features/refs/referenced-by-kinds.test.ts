import { describe, expect, test } from "bun:test";
import type { GraphEdgeKind } from "@legion/contracts";

import { graphNode } from "../../__tests__/graph-fixture";
import type { GraphEdge } from "../../api/types";
import { compiledBlockSchema } from "../doc/schema";
import { drawnKinds, drawsEdge } from "./referenced-by-kinds";

/**
 * `drawnKinds()` is what a read of one page of an issue's Referenced by list names as its `kind`
 * and `node_kind`, so the server lists the rows the page draws and no other. It holds only while
 * it names the kinds `drawsEdge` draws, exactly: a kind it leaves out is a row the page would draw
 * and the server never sends, and a kind it adds is a row the server counts and pages that the
 * page then leaves out. Each row below reads `drawsEdge` itself over every kind it could meet.
 */

/** The structural edge kinds the contract names (`GraphEdgeKind`), written out as this test's own
 *  list, so a kind `drawnKinds()` drops from the page's sets is one this test still asks about. */
const STRUCTURAL_KINDS: readonly GraphEdgeKind[] = [
  "mentions",
  "child_of",
  "blocked_by",
  "attached_to",
  "anchored_to",
  "owned_by",
  "replies_to",
  "answers",
  "followed_by",
  "part_of",
  "depends_on",
  "affects",
  "changed_by_run",
  "has_kind",
  "triggered_by",
  "constrained_by",
  "prevented_by",
  "authored_by",
];

/** Every attribute name of every typed block of the manifest the page was built with, of any
 *  attribute kind: the `block[]` ones are edge kinds the page draws, and the others are names a
 *  newer build could make edge kinds of. */
const MANIFEST_ATTRIBUTE_NAMES = compiledBlockSchema.types.flatMap((type) =>
  Object.keys(type.attributes)
);

/** Names no build declares as a kind, the ones an object's prototype carries among them, which
 *  a lookup that reads inherited keys would take for a kind the page knows. */
const NAMES_NO_BUILD_DECLARES = [
  "a-kind-no-build-declares",
  "",
  "constructor",
  "hasOwnProperty",
  "toString",
  "valueOf",
  "__proto__",
];

/** Node kinds the graph has no list of what references a node draws, beside the names above. */
const UNDRAWN_NODE_KINDS = ["project", "decision", "document", ...NAMES_NO_BUILD_DECLARES];

/** An edge of `kind` from a node of `nodeKind`, with nothing else a list could read it by. A
 *  node kind no build declares is one a newer server can answer with, so it is passed as one. */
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

/** Every edge kind and every node kind a row asks `drawsEdge` about. */
const EDGE_KINDS = [
  ...new Set([
    ...edgeKinds,
    ...STRUCTURAL_KINDS,
    ...MANIFEST_ATTRIBUTE_NAMES,
    ...nodeKinds,
    ...NAMES_NO_BUILD_DECLARES,
  ]),
];
const NODE_KINDS = [...new Set([...nodeKinds, ...UNDRAWN_NODE_KINDS, ...STRUCTURAL_KINDS])];

describe("drawnKinds", () => {
  test("names exactly the edge kinds drawsEdge draws, of every kind the graph or the manifest names", () => {
    const drawn = EDGE_KINDS.filter((kind) => drawsEdge(edgeOf(kind, "issue")));
    expect([...drawn].sort()).toEqual([...edgeKinds]);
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

  test("drawsEdge draws no edge of a kind it does not name, from any node kind", () => {
    const other = EDGE_KINDS.filter((kind) => !edgeKinds.includes(kind));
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
