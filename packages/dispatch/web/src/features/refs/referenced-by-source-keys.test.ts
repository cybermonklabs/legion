import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import type { GraphEdge } from "../../api/types";
import { groupBySource } from "./ReferencedBy";
import { sourceKey } from "./referenced-by-sources";
import { parseNodeReference, referenceHref } from "./routes";

// A page of an issue's Referenced by list names each source it holds rows of by the key the server
// gives it (`referencedBySourceKey`, refs/referenced_by.go), with how many citing nodes all of the
// source's rows name (`sources`), and the list finds that count by the key it draws the source
// under (`groupBySource`, through `sourceKey`). So the two keys are one string for every shape of
// link: these are the shapes production's read of the issue with the most links held, captured
// and scrubbed into the fixture the server's own case reads
// (`TestReferencedBySourceKeysAreTheDrawnGroups`).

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
  readonly shapes: readonly { readonly edge: FixtureEdge; readonly shape: string }[];
};

/** `edge` as a read of what references the issue answers it, with the fields the fixture drops. */
function readEdge(edge: FixtureEdge): GraphEdge {
  return { direction: "in", source_seq: null, ...edge } as GraphEdge;
}

/** The key the server gives each shape's source: the citing node's document, else the ask,
 *  comment or message a block of one belongs to, else the node's own reference. */
const SERVER_KEYS: Readonly<Record<string, string>> = {
  "attached_to|artifact|issue|-|issue": "dispatch://ACME-481/artifact/doc-1",
  "blocked_by|issue|issue|-|issue": "dispatch://ACME-673",
  "child_of|issue|issue|-|issue": "dispatch://ACME-6779",
  "mentions|block|artifact|doc|issue": "dispatch://ACME-6776/artifact/verification-md",
  "mentions|block|artifact|doc|project": "dispatch://ACME/artifact/doc-2",
  "mentions|block|ask|-|issue": "dispatch://ACME-1196/ask/39adf780-d65a-42ed-a550-5800ff1ea8db",
  "mentions|block|comment|-|issue":
    "dispatch://ACME-481/comment/a3f7e8c2-e13a-4bfe-b93c-0031b61ab205",
  "mentions|block|comment|-|project":
    "dispatch://ACME/artifact/doc-3/comment/b55d46a9-e485-456f-8213-e525043d8341",
  "mentions|block|message|-|issue":
    "dispatch://ACME-3369/message/e9e1f350-77aa-480d-a309-c119bfc7649e",
};

/** The document attached to the issue, which a block of it also cites: one source. */
const ATTACHED = "dispatch://ACME-481/artifact/plan-md";

test("each shape of link the issue's read holds keys its source as the server keys it", () => {
  expect(
    Object.fromEntries(fixture.shapes.map(({ edge, shape }) => [shape, sourceKey(readEdge(edge))]))
  ).toEqual(SERVER_KEYS);
});

test("the document attached to the issue and a block of it that cites the issue are one source, linked to the document", () => {
  const { attached_to: attached, block } = fixture.same_source;
  expect([sourceKey(readEdge(attached)), sourceKey(readEdge(block))]).toEqual([ATTACHED, ATTACHED]);
  const route = parseNodeReference(ATTACHED);
  if (route === undefined) throw new Error(`${ATTACHED} is no reference`);
  expect(
    groupBySource([readEdge(attached), readEdge(block)]).map((group) => ({
      href: group.path?.href,
      key: group.key,
      nodes: group.nodes,
      rows: group.edges.length,
    }))
  ).toEqual([{ href: referenceHref(route), key: ATTACHED, nodes: 2, rows: 2 }]);
});

// A page whose end cuts the source draws the block alone, and the page answer counts the source's
// two citing nodes under the server's key: the list finds that count by its own key, so it links
// the source to the document and the row to its block, as the whole list draws them.
test("a page that holds the block alone links the source to the document by the count the page answer gives under the source's key", () => {
  const { block } = fixture.same_source;
  const route = parseNodeReference(ATTACHED);
  if (route === undefined) throw new Error(`${ATTACHED} is no reference`);
  const answered = new Map([[ATTACHED, 2]]);
  const [group] = groupBySource([readEdge(block)], (key) => answered.get(key));
  expect({ href: group?.path?.href, nodes: group?.nodes }).toEqual({
    href: referenceHref(route),
    nodes: 2,
  });
  // With no count from the page, the block is a source of one node, linked to the block.
  const [alone] = groupBySource([readEdge(block)]);
  expect(alone?.nodes).toBe(1);
  expect(alone?.path?.href).toContain("#b-");
});
