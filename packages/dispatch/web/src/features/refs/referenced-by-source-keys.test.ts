import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import type { GraphEdge } from "../../api/types";
import { groupBySource } from "./ReferencedBy";
import { sourceKey } from "./referenced-by-sources";
import { parseNodeReference, referenceHref } from "./routes";

// A page of an issue's Referenced by list names each source it holds rows of by the key the server
// gives it, with how many citing nodes all of the source's rows name (`sources`), and the list
// finds that count by the key it draws the source under (`groupBySource`, through `sourceKey`). So
// the two keys are one string for every shape of link: these are the shapes of links into an issue
// that the fixture the server's own case reads holds (`TestReferencedBySourceKeysAreTheDrawnGroups`,
// refs/referenced_by_test.go).

const FIXTURE = join(
  import.meta.dir,
  "../../../../../envoy/internal/dispatch/refs/testdata/referenced-by-source-shapes.json"
);

/** An edge as the fixture keeps it: its kind, its time and its node, nothing else. */
interface FixtureEdge {
  readonly created_at: string;
  readonly kind: string;
  readonly node: GraphEdge["node"];
}

const fixture = JSON.parse(readFileSync(FIXTURE, "utf8")) as {
  readonly same_source: { readonly attached_to: FixtureEdge; readonly block: FixtureEdge };
  readonly shapes: readonly {
    readonly edge: FixtureEdge;
    readonly key: string;
    readonly shape: string;
  }[];
};

/** `edge` as a read of what references the issue answers it, with the fields the fixture drops. */
function readEdge(edge: FixtureEdge): GraphEdge {
  return { direction: "in", source_seq: null, ...edge } as GraphEdge;
}

/** The document attached to the issue, which a block of it also cites: one source. */
function attachedDocument(): { readonly href: string; readonly reference: string } {
  const reference = fixture.same_source.attached_to.node.ref;
  const route = reference === undefined ? undefined : parseNodeReference(reference);
  const href = route === undefined ? undefined : referenceHref(route);
  if (reference === undefined || href === undefined) {
    throw new Error("the fixture's attached document has no reference that opens a page");
  }
  return { href, reference };
}

test("each shape of link the issue's read holds keys its source as the server keys it", () => {
  expect(fixture.shapes.length).toBeGreaterThan(0);
  expect(
    Object.fromEntries(fixture.shapes.map(({ edge, shape }) => [shape, sourceKey(readEdge(edge))]))
  ).toEqual(Object.fromEntries(fixture.shapes.map(({ key, shape }) => [shape, key])));
});

test("the document attached to the issue and a block of it that cites the issue are one source, linked to the document", () => {
  const { attached_to: attached, block } = fixture.same_source;
  const document = attachedDocument();
  expect([sourceKey(readEdge(attached)), sourceKey(readEdge(block))]).toEqual([
    document.reference,
    document.reference,
  ]);
  expect(
    groupBySource([readEdge(attached), readEdge(block)]).map((group) => ({
      href: group.path?.href,
      key: group.key,
      nodes: group.nodes,
      rows: group.edges.length,
    }))
  ).toEqual([{ href: document.href, key: document.reference, nodes: 2, rows: 2 }]);
});

// A page whose end cuts the source draws the block alone, and the page answer counts the source's
// two citing nodes under the server's key: the list finds that count by its own key, so it links
// the source to the document and the row to its block, as the whole list draws them.
test("a page that holds the block alone links the source to the document by the count the page answer gives under the source's key", () => {
  const { block } = fixture.same_source;
  const document = attachedDocument();
  const answered = new Map([[document.reference, 2]]);
  const [group] = groupBySource([readEdge(block)], (key) => answered.get(key));
  expect({ href: group?.path?.href, nodes: group?.nodes }).toEqual({
    href: document.href,
    nodes: 2,
  });
  // With no count from the page, the block is a source of one node, linked to the block.
  const [alone] = groupBySource([readEdge(block)]);
  expect(alone?.nodes).toBe(1);
  expect(alone?.path?.href).toContain("#b-");
});
