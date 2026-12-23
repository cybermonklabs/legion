import { expect, test } from "bun:test";
import { createTree } from "./tree";

const issue = (key: string, parentKey: string | null) => ({
  key,
  parentKey,
  title: key,
  status: "todo",
});

test("keeps descendants and explicit related roots without manufacturing a parent", () => {
  const tree = createTree(
    "A-1",
    [
      issue("A-3", "A-2"),
      issue("A-2", "A-1"),
      issue("A-1", "A-9"),
      issue("A-4", null),
      issue("A-5", null),
    ],
    ["A-4"]
  );
  expect(tree?.nodes.map(({ key, parentKey, children }) => [key, parentKey, children])).toEqual([
    ["A-1", "A-9", ["A-2"]],
    ["A-2", "A-1", ["A-3"]],
    ["A-3", "A-2", []],
    ["A-4", null, []],
  ]);
  expect(tree?.relatedRoots).toEqual(["A-4"]);
});

test("does not report an absent root as an empty tree", () => {
  expect(createTree("A-1", [issue("A-2", "A-1")], [])).toBeNull();
});
