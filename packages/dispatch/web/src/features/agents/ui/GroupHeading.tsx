import { Button } from "@legion/design/components/Button";
import { ChevronIcon } from "@legion/design/components/DisclosureToggle";
import { disclosureButtonText, textSecondaryOnCanvas } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import type { Agent } from "../../../api/types";
import { AGENT_GROUP_LABELS, type AgentGroup } from "../agent-groups";
import { groupCountLabel } from "../selection";

/**
 * A group's heading: an item in the one list, between the rows above it and its own, saying
 * what the group is and how many rows it holds, and collapsing them. Every group has one,
 * empty or not, so the four states are always on the page and the browser check can read each
 * one's count. A block item rather than a bare button, so the heading keeps its own width, and
 * `keyboard.ts` has a handle on it (`data-agent-fold`): the pin's focus hand-off lands on it,
 * and `j`/`k` step on from it. The count is drawn only once the reads that place a row in its
 * group have answered (`counted`); until then the heading names its group alone.
 */
export function GroupHeading({
  agents,
  counted,
  expanded,
  group,
  onToggle,
  selected,
}: {
  /** The group's rows the filters match: what the count counts, and what the heading hides. */
  agents: readonly Agent[];
  /** Whether the grouping is the answered one: the inbox, the sign-in and the reader's agent
   *  state have each answered, so Needs you holds every session it should. */
  counted: boolean;
  expanded: boolean;
  group: AgentGroup;
  onToggle: () => void;
  selected: ReadonlySet<string>;
}): ReactNode {
  return (
    <div data-agent-fold={group} data-testid={`agents-group-${group}`}>
      <Button
        aria-expanded={expanded}
        className={`gap-1 ${textSecondaryOnCanvas}`}
        data-testid={`agents-group-toggle-${group}`}
        onPress={onToggle}
        variant="ghost"
      >
        <span data-testid={`agents-group-name-${group}`}>{AGENT_GROUP_LABELS[group]}</span>
        {counted ? (
          <span className="tabular-nums" data-testid={`agents-group-count-${group}`}>
            {groupCountLabel(agents, selected)}
          </span>
        ) : null}
        <span className={disclosureButtonText}>
          <ChevronIcon expanded={expanded} />
        </span>
      </Button>
    </div>
  );
}
