import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";

import type { ArtifactBlock } from "../../api/types";
import { compiledBlockSchema } from "./schema";

const BLOCK_TYPES = new Map(compiledBlockSchema.types.map((type) => [type.name, type]));

/**
 * One entry that the contract refuses empties the whole list, and a role's plan task alone may
 * need a whole issue or its default task, so the value is read with the block it stands on.
 */
export function blockPointers(
  block: Pick<ArtifactBlock, "attributes" | "type">,
  name: string
): readonly string[] {
  const attrs = Object.fromEntries(
    (block.attributes ?? []).map((attribute) => [attribute.name, attribute.value])
  );
  const value = attrs[name];
  if (typeof value !== "string") return [];
  return (
    parseBlockPointerValue(value, {
      type: block.type,
      attribute: name,
      attrs,
      issueTreeCreatableSince: BLOCK_TYPES.get(block.type)?.attributes[name]
        ?.issue_tree_creatable_since,
    }) ?? []
  );
}
