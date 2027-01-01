import { TextButton } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { Agent } from "../../../api/types";
import { ChevronIcon } from "../../../components/DisclosureToggle";
import { disclosureButtonText, textSecondaryOnCanvas } from "../../../theme/shell-classes";
import { AGENT_GROUP_LABELS, type AgentGroup } from "../agent-groups";
import { groupCountLabel } from "../selection";

export function GroupHeading({
  agents,
  counted,
  expanded,
  group,
  onToggle,
  selected,
}: {
  agents: readonly Agent[];
  counted: boolean;
  expanded: boolean;
  group: AgentGroup;
  onToggle: () => void;
  selected: ReadonlySet<string>;
}): ReactNode {
  return (
    <div data-agent-fold={group} data-testid={`agents-group-${group}`}>
      <div className={`flex w-fit max-w-full text-sm font-medium ${textSecondaryOnCanvas}`}>
        <TextButton
          aria-expanded={expanded}
          data-testid={`agents-group-toggle-${group}`}
          onClick={onToggle}
          tone="inherit"
          wrap
        >
          <span className="flex min-h-11 items-center gap-1">
            <span data-testid={`agents-group-name-${group}`}>{AGENT_GROUP_LABELS[group]}</span>
            {counted ? (
              <span className="tabular-nums" data-testid={`agents-group-count-${group}`}>
                {groupCountLabel(agents, selected)}
              </span>
            ) : null}
            <span className={disclosureButtonText}>
              <ChevronIcon expanded={expanded} />
            </span>
          </span>
        </TextButton>
      </div>
    </div>
  );
}
