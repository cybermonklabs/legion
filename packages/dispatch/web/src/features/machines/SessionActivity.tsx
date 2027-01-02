import type { Agent } from "@legion/contracts";
import type { ReactNode } from "react";

import { Timestamp } from "../../components/list/age";
import { AGENT_GROUP_LABELS, type AgentGroup } from "../agents/agent-groups";
import { AgentAvailabilityNote } from "../refs/AgentName";
import { listedAgentState } from "../refs/agent-registry";

export function SessionActivity({
  agent,
  availability = false,
  className,
  group,
  testId,
}: {
  agent: Pick<Agent, "last_seen" | "state" | "suspended_since">;
  availability?: boolean;
  className?: string;
  group: AgentGroup;
  testId: string;
}): ReactNode {
  if (agent.state === "suspended" && agent.suspended_since !== undefined) {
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
