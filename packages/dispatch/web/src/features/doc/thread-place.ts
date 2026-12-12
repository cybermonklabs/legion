import type { CurrentTextTree } from "@legion/contracts";

export type ThreadPlacement =
  | { kind: "placed"; id: string }
  | { kind: "pending" }
  | { kind: "unplaced" };

/** The path is a second live read: its indexes need not match the text we drew. */
export function placeThread(
  tree: CurrentTextTree | undefined,
  blockId: string,
  path: { readonly path: readonly { readonly id: string }[] | null } | null | undefined
): ThreadPlacement {
  const blocks = tree?.content;
  if (blocks?.some((block) => block.attrs?.blockId === blockId)) {
    return { kind: "placed", id: blockId };
  }
  if (blocks === undefined) return { kind: "unplaced" };
  if (path === undefined) return { kind: "pending" };
  const top = path?.path?.[0]?.id;
  return top !== undefined && blocks.some((block) => block.attrs?.blockId === top)
    ? { kind: "placed", id: top }
    : { kind: "unplaced" };
}
