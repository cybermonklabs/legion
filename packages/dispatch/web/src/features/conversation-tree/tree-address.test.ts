import { expect, test } from "bun:test";

import { parseIssuePath, treeRowOf, treeRowPath } from "../refs/page-routes";

test("a row's place is the Conversation with the tree switch on and the row named", () => {
  const path = treeRowPath("CORE-1", "row/1 a");
  const [pathname, query] = path.split("?");
  expect(parseIssuePath(pathname ?? "", `?${query}`)).toEqual({
    key: "CORE-1",
    kind: "conversation",
  });
  expect(treeRowOf(`?${query}`)).toBe("row/1 a");
});

test("the row is read only while the tree switch is on", () => {
  expect(treeRowOf("?conversation=tree&row=r1")).toBe("r1");
  expect(treeRowOf("?row=r1")).toBeNull();
  expect(treeRowOf("?conversation=list&row=r1")).toBeNull();
  expect(treeRowOf("?conversation=tree")).toBeNull();
});
