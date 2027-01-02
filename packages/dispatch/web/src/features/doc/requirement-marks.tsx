import type { RequirementCoverage } from "@legion/contracts";
import { ChipText } from "@legion/design/ui";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";
import { PagePalette } from "../../components/tooltips";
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
              <PagePalette>
                {gaps.map((gap) => (
                  <ChipText
                    key={gap}
                    label={gap}
                    marks={{ "data-testid": "requirement-gap" }}
                    tone="waiting"
                    wrap
                  />
                ))}
              </PagePalette>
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
