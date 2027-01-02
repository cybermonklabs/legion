import { expect, test } from "bun:test";

import { parseDispatchReference } from "../refs/routes";
import { KEY } from "./tree-fixtures";
import { rowReference } from "./tree-reference";

test("the reference a row copies is one that Dispatch reads, for a block, a document, a child issue and a post", () => {
  for (const [kind, id, reference, route] of [
    [
      "block",
      `${KEY}/spec#r-order`,
      `dispatch://${KEY}/spec#b-r-order`,
      { block: { id: "r-order" }, key: KEY, kind: "spec" },
    ],
    [
      "block",
      `${KEY}/notes-md#r-order`,
      `dispatch://${KEY}/artifact/notes-md#b-r-order`,
      { block: { id: "r-order" }, key: KEY, kind: "artifact", slug: "notes-md" },
    ],
    ["artifact", `${KEY}/spec`, `dispatch://${KEY}/spec`, { key: KEY, kind: "spec" }],
    [
      "artifact",
      `${KEY}/notes-md`,
      `dispatch://${KEY}/artifact/notes-md`,
      { key: KEY, kind: "artifact", slug: "notes-md" },
    ],
    ["issue", "CORE-2", "dispatch://CORE-2", { key: "CORE-2", kind: "issue" }],
  ] as const) {
    const copied = rowReference({ id, kind }, KEY);
    expect(copied).toBe(reference);
    expect(parseDispatchReference(copied ?? "")).toMatchObject(route);
  }
});
