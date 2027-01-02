import type { RequirementCoverage } from "@legion/contracts";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";
import { Pill } from "../../components/Pill";
import { inlineWarningText } from "../../theme/classes";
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
        <BlockReferences reference={row.ref as ItemReference} />,
        host.references,
        `${host.key}:references`
      ),
    ];
  });
}
