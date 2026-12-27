import type { ReactNode } from "react";

import type { Agent } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { AGENT_GROUP_LABELS, type AgentGroup } from "../agents/agent-groups";

// A suspended session's activity group only says it has been silent; the machine page says since
// when its mark stands, in a pane and outside tmux alike.
export function SessionActivity({
  agent,
  className,
  group,
  testId,
}: {
  agent: Agent;
  className?: string;
  group: AgentGroup;
  testId: string;
}): ReactNode {
  return (
    <span
      className={className}
      data-state={agent.suspended_since ? "suspended" : group}
      data-testid={testId}
    >
      {agent.suspended_since ? (
        <>
          Suspended since <Timestamp at={agent.suspended_since} />
        </>
      ) : (
        AGENT_GROUP_LABELS[group]
      )}
    </span>
  );
}
