import { Pill } from "@legion/design/components/Pill";
import { inlineWarningText } from "@legion/design/theme/classes";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";
import type { RequirementCoverage } from "../../api/types";
import { BlockReferences } from "../refs/ReferencedBy";
import type { RequirementBlockHost } from "./ask-block";

/**
 * The coverage read's marks of the live spec's requirements (`GET /api/v1/issues/{key}/coverage`),
 * each drawn inside its own block through the slots of the block's node view
 * (`RequirementBlockView`), so the Spec tab draws each requirement's words once, in the document.
 * A block the read has no row for draws nothing, and so does a row whose block the document does
 * not draw; `requirements` is `undefined` while the read is out and after it failed, and then no
 * block draws anything.
 *
 * Its groups, in this order: in the slot `marks`, the last of the block's header, the gaps, one
 * mark each, in the order of the read, each whole, the marks wrapping inside their group; in the
 * slot `references`, after the block's words, the Referenced by toggle, then its list
 * (`BlockReferences`). A gap is the server's own words: the server decides which lacks count - a
 * requirement with no plan task is no gap until the issue has a plan document - so nothing is
 * judged again here. A mark is a label pill whose words are in the warning text, the pair
 * `theme/classes.ts` registers as "inline warning text on surface-muted".
 */
export function RequirementMarks({
  hosts,
  requirements,
}: {
  hosts: readonly RequirementBlockHost[];
  requirements: readonly RequirementCoverage[] | undefined;
}): ReactNode {
  if (requirements === undefined) {
    return null;
  }
  const rows = new Map(requirements.map((row) => [row.block_id, row]));
  return hosts.flatMap((host) => {
    const row = rows.get(host.blockId);
    if (row === undefined) {
      return [];
    }
    const gaps = row.gaps ?? [];
    return [
      gaps.length === 0
        ? null
        : createPortal(
            <span className="flex flex-wrap gap-x-2 gap-y-1">
              {gaps.map((gap) => (
                <Pill key={gap} tone="label">
                  <span className={inlineWarningText} data-testid="requirement-gap">
                    {gap}
                  </span>
                </Pill>
              ))}
            </span>,
            host.marks,
            `${host.key}:marks`
          ),
      createPortal(
        <BlockReferences reference={row.ref} />,
        host.references,
        `${host.key}:references`
      ),
    ];
  });
}
