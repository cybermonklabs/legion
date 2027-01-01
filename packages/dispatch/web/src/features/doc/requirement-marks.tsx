import { ChipText, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";

import type { RequirementCoverage } from "../../api/types";
import { useTooltips } from "../../components/tooltips";
import { BlockReferences } from "../refs/ReferencedBy";
import type { ItemReference } from "../refs/routes";
import type { RequirementBlockHost } from "./ask-block";

export function RequirementMarks({
  hosts,
  requirements,
}: {
  hosts: readonly RequirementBlockHost[];
  requirements: readonly RequirementCoverage[] | undefined;
}): ReactNode {
  const palette = useTooltips() ? null : "page";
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
              <PaletteScope name={palette}>
                {gaps.map((gap) => (
                  <ChipText
                    key={gap}
                    label={gap}
                    marks={{ "data-testid": "requirement-gap" }}
                    tone="waiting"
                    wrap
                  />
                ))}
              </PaletteScope>
            </span>,
            host.marks,
            `${host.key}:marks`
          ),
      createPortal(
        <BlockReferences reference={row.ref as ItemReference} />,
        host.references,
        `${host.key}:references`
      ),
    ];
  });
}
