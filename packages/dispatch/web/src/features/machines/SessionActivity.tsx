import type { ReactNode } from "react";

import type { Agent } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { AGENT_GROUP_LABELS, type AgentGroup } from "../agents/agent-groups";
import { AgentAvailabilityNote } from "../refs/AgentName";
import { listedAgentState } from "../refs/agent-registry";

// A session's activity on the machine page, in a pane and outside tmux alike: since when its
// suspension mark stands, or else its activity group and, with availability, the note an
// unresponsive session carries. One renderer chooses both, so the line and the note agree.
export function SessionActivity({
  agent,
  availability = false,
  className,
  group,
  testId,
}: {
  agent: Agent;
  availability?: boolean;
  className?: string;
  group: AgentGroup;
  testId: string;
}): ReactNode {
  if (agent.suspended_since) {
    return (
      <span className={className} data-state="suspended" data-testid={testId}>
        Suspended since <Timestamp at={agent.suspended_since} />
      </span>
    );
  }
  return (
    <>
      <span className={className} data-state={group} data-testid={testId}>
        {AGENT_GROUP_LABELS[group]}
      </span>
      {availability ? (
        <AgentAvailabilityNote lastSeen={agent.last_seen} state={listedAgentState(agent.state)} />
      ) : null}
    </>
  );
}
