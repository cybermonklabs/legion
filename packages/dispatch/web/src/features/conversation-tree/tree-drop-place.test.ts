import { expect, test } from "bun:test";
import { type DropRow, dropAim } from "./tree-drop-place";

const HEIGHT = 20;

function rows(...shape: readonly (readonly [string, number, string | null])[]): DropRow[] {
  return shape.map(([id, depth, parent], at) => ({
    bottom: (at + 1) * HEIGHT,
    depth,
    id,
    parent,
    top: at * HEIGHT,
  }));
}

const flat = () => rows(["a", 0, null], ["b", 0, null], ["c", 0, null]);

test("below the middle of the last row the dragged row goes after it, at the depth it had", () => {
  expect(dropAim(flat(), "a", 55, 0)).toEqual({ above: "c", depth: 0, parent: null, y: 60 });
});

test("above the middle of the first row the dragged row goes first, under the first row's parent", () => {
  expect(dropAim(flat(), "c", 5, 0)).toEqual({ above: null, depth: 0, parent: null, y: 0 });
});

test("a drag to the right between two rows puts the row under the row above it, as its first child", () => {
  expect(dropAim(flat(), "c", 25, 1)).toEqual({ above: null, depth: 1, parent: "a", y: 20 });
});

test("the depth stays between the row below the gap and one deeper than the row above it", () => {
  const tree = rows(["a", 0, null], ["a1", 1, "a"], ["b", 0, null], ["c", 0, null]);
  expect(dropAim(tree, "c", 45, 0)).toEqual({ above: "a", depth: 0, parent: null, y: 40 });
  expect(dropAim(tree, "c", 45, 1)).toEqual({ above: "a1", depth: 1, parent: "a", y: 40 });
  expect(dropAim(tree, "c", 45, 2)).toEqual({ above: null, depth: 2, parent: "a1", y: 40 });
  expect(dropAim(tree, "c", 45, 9)).toEqual({ above: null, depth: 2, parent: "a1", y: 40 });
  expect(dropAim(tree, "c", 45, -3)).toEqual({ above: "a", depth: 0, parent: null, y: 40 });
});

test("a gap above a deeper row keeps the row at that depth, so no row below changes its parent", () => {
  const tree = rows(["a", 0, null], ["a1", 1, "a"], ["a2", 1, "a"], ["b", 0, null]);
  expect(dropAim(tree, "b", 25, 0)).toEqual({ above: null, depth: 1, parent: "a", y: 20 });
});

test("the dragged row's own children are no place for it: the gaps are read as if the branch were gone", () => {
  const tree = rows(["a", 0, null], ["a1", 1, "a"], ["a2", 1, "a"], ["b", 0, null]);
  expect(dropAim(tree, "a", 45, 1)).toEqual({ above: null, depth: 0, parent: null, y: 60 });
  expect(dropAim(tree, "a", 75, 1)).toEqual({ above: null, depth: 1, parent: "b", y: 80 });
});

test("with no row but the dragged branch there is no place to drop", () => {
  const tree = rows(["a", 0, null], ["a1", 1, "a"]);
  expect(dropAim(tree, "a", 30, 0)).toBeUndefined();
});
