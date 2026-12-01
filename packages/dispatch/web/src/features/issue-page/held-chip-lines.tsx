import { type ReactNode, useContext, useMemo, useRef } from "react";

import type { DisplayTree } from "../../api/types";
import { firstWordedBlock } from "../refs/tree-fragment";
import { HeldChipLines, type HeldLines } from "./held-lines";
import type { TreeNode } from "./issue-tree";
import { nodesInOrder } from "./tree-keys";

/** No block held: the one empty map, for a tree that holds none. */
const NO_LINES: ReadonlyMap<string, DisplayTree> = new Map();

/** Each reading's first block that holds words, made once for each reading: a read made again
 *  keeps an unchanged node's reading as the same object (`tree-read/tree-nodes.ts`' `readingOf`),
 *  so its line is the same object too, and the map of lines is the one before. */
const linesOf = new WeakMap<DisplayTree, DisplayTree | null>();

/** The line of `reading` a chip is named by (`HeldChipLines`), or undefined where it holds no
 *  words. */
function lineOf(reading: DisplayTree): DisplayTree | undefined {
  let line = linesOf.get(reading);
  if (line === undefined) {
    line = firstWordedBlock(reading) ?? null;
    linesOf.set(reading, line);
  }
  return line ?? undefined;
}

/** Whether two maps of lines hold the same line for every address. */
function sameLines(
  one: ReadonlyMap<string, DisplayTree>,
  other: ReadonlyMap<string, DisplayTree>
): boolean {
  if (one.size !== other.size) return false;
  for (const [reference, line] of one) if (other.get(reference) !== line) return false;
  return true;
}

/** The lines of each tree's blocks (`chipLinesOf`), by the tree's list of children, with the root
 *  they were read from. The tree a reader is handed is the built tree's root with the views
 *  spread over it (`useIssueTree.ts`' `root`), which holds that same list, so the lines the last
 *  slice of a first screen's build reads of the whole tree (`outline-derived.ts`'
 *  `prepareOutlineReads`) are the ones its publication's render finds. */
const treeLines = new WeakMap<
  readonly TreeNode[],
  { readonly lines: ReadonlyMap<string, DisplayTree>; readonly root: TreeNode }
>();

/** The line of each block `root` holds, by its address (`HeldChipLines`), read once for each
 *  tree (`treeLines`): a root with the same children, reference and words is the same tree. */
export function chipLinesOf(root: TreeNode): ReadonlyMap<string, DisplayTree> {
  const known = treeLines.get(root.children);
  if (
    known !== undefined &&
    known.root.reference === root.reference &&
    known.root.tree === root.tree
  ) {
    return known.lines;
  }
  const lines = new Map<string, DisplayTree>();
  for (const node of nodesInOrder(root)) {
    if (node.reference === undefined || node.tree === undefined || lines.has(node.reference)) {
      continue;
    }
    const line = lineOf(node.tree);
    if (line !== undefined) lines.set(node.reference, line);
  }
  const held = lines.size === 0 ? NO_LINES : lines;
  treeLines.set(root.children, { lines: held, root });
  return held;
}

/** Holds the line of each block `root` holds for every chip under it (`HeldChipLines`), and of
 *  each block `readingOf` reads the words of where `root` holds none, while the names read stands
 *  unrefused (`namesFailed`). One map for as long as the lines stay the same, so a read that
 *  changes no block's words draws no chip again. */
export function HeldChipLinesProvider({
  children,
  namesFailed,
  readingOf,
  root,
}: {
  readonly children: ReactNode;
  readonly namesFailed: boolean;
  readonly readingOf?: ((reference: string) => DisplayTree | undefined) | undefined;
  readonly root: TreeNode;
}): ReactNode {
  const built = useMemo(() => chipLinesOf(root), [root]);
  const held = useRef(built);
  if (!sameLines(held.current, built)) held.current = built;
  const lines = held.current;
  const value = useMemo(
    (): HeldLines =>
      readingOf === undefined
        ? lines
        : {
            get: (reference) => {
              if (lines.has(reference)) return lines.get(reference);
              const reading = readingOf(reference);
              return reading === undefined ? undefined : lineOf(reading);
            },
          },
    [lines, readingOf]
  );
  return (
    <HeldChipLines.Provider value={namesFailed ? undefined : value}>
      {children}
    </HeldChipLines.Provider>
  );
}

/** The line the tree holds for the block at `reference` (`HeldChipLines`), or undefined where no
 *  owner holds lines, the names read stands refused, or the tree holds no words of that block. */
export function useHeldChipLine(reference: string): DisplayTree | undefined {
  return useContext(HeldChipLines)?.get(reference);
}
