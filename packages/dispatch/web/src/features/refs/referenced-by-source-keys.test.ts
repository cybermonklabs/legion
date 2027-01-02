import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import type { GraphEdge } from "@legion/contracts";
import { groupBySource } from "./ReferencedBy";
import { sourceKey } from "./referenced-by-keys";
import { parseNodeReference, referenceHref } from "./routes";

const FIXTURE = join(
  import.meta.dir,
  "../../../../../envoy/internal/dispatch/refs/testdata/referenced-by-source-shapes.json"
);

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

function readEdge(edge: FixtureEdge): GraphEdge {
  return { direction: "in", source_seq: null, ...edge } as GraphEdge;
}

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

test("a page that holds the block alone links the source to the document by the count the page answer gives under the source's key", () => {
  const { block } = fixture.same_source;
  const document = attachedDocument();
  const answered = new Map([[document.reference, { nodes: 2, rows: 2 }]]);
  const [group] = groupBySource([readEdge(block)], (key) => answered.get(key));
  expect({ href: group?.path?.href, nodes: group?.nodes }).toEqual({
    href: document.href,
    nodes: 2,
  });
  const [alone] = groupBySource([readEdge(block)]);
  expect(alone?.nodes).toBe(1);
  expect(alone?.path?.href).toContain("#b-");
});
