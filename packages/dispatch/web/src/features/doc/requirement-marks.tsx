import type { ReactNode } from "react";
import { createPortal } from "react-dom";

import type { RequirementCoverage } from "../../api/types";
import { Pill } from "../../components/Pill";
import { inlineWarningText } from "../../theme/classes";
import { BlockReferences } from "../refs/ReferencedBy";
import type { RequirementBlockHost } from "./ask-block";

export interface RequirementStanding {
  readonly state: string;
  readonly tone: string;
  readonly words: string;
}

export function RequirementMarks({
  hosts,
  requirements,
  standings,
}: {
  hosts: readonly RequirementBlockHost[];
  requirements: readonly RequirementCoverage[] | undefined;
  standings?: ReadonlyMap<string, RequirementStanding> | undefined;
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
    const standing = standings?.get(row.ref);
    return [
      gaps.length === 0 && standing === undefined
        ? null
        : createPortal(
            <span className="flex flex-wrap gap-x-2 gap-y-1">
              {standing === undefined ? null : (
                <Pill tone="label">
                  <span className={standing.tone} data-requirement-standing={standing.state}>
                    {standing.words}
                  </span>
                </Pill>
              )}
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
