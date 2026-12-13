import { useMemo } from "react";

import type { AddressTarget, IssueAddress } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import { blockNodeId } from "./statement-rules";

/** The node an address names, read against the tree (`useAddressTarget`). Each field is one
 *  value for as long as the address and the tree say the same; the object holding them is new
 *  on every render. */
export interface AddressedNode {
  /** The id of the node the address names, or nothing: what a view keeps whatever its filter
   *  or its words match (`presets.ts`'s `presetView`). */
  readonly named: ReadonlySet<string>;
  /** The chain down to the node the address names, the issue first, which the tree unfolds and
   *  puts the focus on the last node of; undefined where the address names no node or the
   *  tree holds none it names. */
  readonly reveal: readonly TreeNode[] | undefined;
  /** The node the address names, as the address says it. */
  readonly target: AddressTarget | undefined;
}

/**
 * The node `address` names, resolved against the whole tree `root` - the page's and every
 * filter's - so a view keeps it even where its filter or its words would not have matched it.
 * Every target an address names, `/children` among them, is one a tree unfolds and focuses.
 *
 * The target is read by what it says rather than by the value `issueAddress` built, which is a
 * new one on every render: the tree is walked again only when the address or the tree changes.
 */
export function useAddressTarget(
  root: TreeNode,
  address: Pick<IssueAddress, "target">
): AddressedNode {
  const targetKind = address.target?.kind;
  const targetId = address.target?.id;
  // Which document a block target belongs to, where its address names one: a block id alone
  // names a block of any document of the issue (`pathToTarget`).
  const targetDocument = address.target?.kind === "block" ? address.target.document : undefined;
  const target = useMemo<AddressTarget | undefined>(() => {
    if (targetKind === undefined || targetId === undefined) return undefined;
    if (targetKind === "block") return { document: targetDocument, id: targetId, kind: "block" };
    return { id: targetId, kind: targetKind } as AddressTarget;
  }, [targetDocument, targetId, targetKind]);
  const reveal = useMemo(() => pathToTarget(root, target), [root, target]);
  const named = useMemo(() => namedBy(reveal), [reveal]);
  return { named, reveal, target };
}

/** The id of the last node of the chain `reveal`, the node an address lands on, or nothing where
 *  there is no chain: what a view keeps whatever its filter or its words match (`presetView`). */
export function namedBy(reveal: readonly TreeNode[] | undefined): ReadonlySet<string> {
  const node = reveal?.at(-1);
  return new Set(node === undefined ? [] : [node.id]);
}

/** The chain from `root` down to the first node `wanted` answers for, the root first, or
 *  undefined when the tree holds no such node. */
function pathToNode(
  root: TreeNode,
  wanted: (node: TreeNode) => boolean
): readonly TreeNode[] | undefined {
  if (wanted(root)) return [root];
  for (const child of root.children) {
    const below = pathToNode(child, wanted);
    if (below !== undefined) return [root, ...below];
  }
  return undefined;
}

/**
 * The chain from the issue down to the node `target` names, the issue first. An ask is the
 * block the server indexed it from where it has one, so an item is looked up by its node id
 * first and by the `dispatch://` address of that item second.
 *
 * A block is looked up inside the document its address names, since a node's id is
 * `<slug>#b-<id>` (`statement-rules.ts`'s `blockNodeId`) and a block id is the author's, unique
 * inside one document alone: `/issues/KEY/artifacts/plan-md#b-t1` would otherwise land on the
 * spec's own `#b-t1`. An address naming no document - a `#b-` fragment on the issue's own
 * address - has only the block id to go on, and the first node carrying it answers. The
 * children's address names the first child of their group.
 */
export function pathToTarget(
  root: TreeNode,
  target: AddressTarget | undefined
): readonly TreeNode[] | undefined {
  if (target === undefined) return undefined;
  if (target.kind === "children") return pathToNode(root, (node) => node.type === "child_issue");
  if (target.kind === "block") {
    if (target.document !== undefined) {
      const id = blockNodeId(target.document, target.id);
      return pathToNode(root, (node) => node.id === id);
    }
    const suffix = `#b-${target.id}`;
    return pathToNode(root, (node) => node.id.endsWith(suffix));
  }
  const byId = pathToNode(root, (node) => node.id === target.id);
  if (byId !== undefined) return byId;
  const address = `/${target.id}`;
  return pathToNode(root, (node) => node.reference?.endsWith(address) === true);
}
