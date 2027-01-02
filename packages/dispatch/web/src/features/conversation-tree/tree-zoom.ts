import { type AssembledTree, firstLineIn } from "./assemble";
import type { DrawnItem } from "./tree-lines";
import { kindWord, TREE_WORDS } from "./tree-words";

export interface Crumb {
  readonly id: string | null;
  readonly words: string;
}

export function zoomedItems(
  items: readonly DrawnItem[],
  zoom: string | null
): readonly DrawnItem[] {
  if (zoom === null) return items;
  const at = items.findIndex((item) => item.id === zoom);
  const root = items[at];
  if (root === undefined) return items;
  const drawn: DrawnItem[] = [{ ...root, depth: 0, parent: null }];
  for (let index = at + 1; index < items.length; index += 1) {
    const item = items[index];
    if (item === undefined || item.depth <= root.depth) break;
    drawn.push({ ...item, depth: item.depth - root.depth });
  }
  return drawn;
}

export function zoomAbove(tree: AssembledTree, zoom: string): string | null {
  return tree.rows.get(zoom)?.parent ?? null;
}

export function crumbWords(tree: AssembledTree, id: string): string {
  const row = tree.rows.get(id);
  if (row === undefined) return "";
  const words = firstLineIn(tree, row, 40);
  return words === "" ? kindWord(row) : words;
}

export function crumbTrail(
  tree: AssembledTree,
  zoom: string | null,
  whole: string = TREE_WORDS.wholeTree
): readonly Crumb[] {
  if (zoom === null || !tree.rows.has(zoom)) return [];
  const above: Crumb[] = [];
  for (let id = tree.rows.get(zoom)?.parent; id != null; id = tree.rows.get(id)?.parent) {
    above.unshift({ id, words: crumbWords(tree, id) });
  }
  return [{ id: null, words: whole }, ...above];
}

export interface CrumbLine {
  readonly first: readonly Crumb[];
  readonly between: readonly Crumb[];
  readonly near: readonly Crumb[];
}

export function crumbLine(trail: readonly Crumb[], opened: boolean): CrumbLine {
  if (opened || trail.length <= 4) return { between: [], first: trail, near: [] };
  return { between: trail.slice(2, -2), first: trail.slice(0, 2), near: trail.slice(-2) };
}
