import { expect, test } from "bun:test";

import fixture from "../fixtures/references-sections.json";
import { type IssueReferencesAnswer, issueReferenceSections } from "./dispatch-api-graph";

test("the two disclosure counts count a bidirectional member only in References", () => {
  const sections = issueReferenceSections(
    fixture as unknown as Pick<IssueReferencesAnswer, "links" | "linked_from">
  );
  expect(sections.references).toHaveLength(fixture.references_count);
  expect(sections.referencedBy).toHaveLength(fixture.referenced_by_count);
  expect(
    sections.references.map(({ row, alsoReferences }) => [row.node.id, alsoReferences])
  ).toEqual([
    ["both", true],
    ["out", false],
  ]);
  expect(sections.referencedBy.map(({ node }) => node.id)).toEqual(["in"]);
});
