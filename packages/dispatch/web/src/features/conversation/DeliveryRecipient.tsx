import type { ReactNode } from "react";

import { AgentName, type AgentPart } from "../refs/AgentName";
import { registeredAgent, useAgentRegistry } from "../refs/agent-registry";
import { knownSessionQuery } from "../refs/known-sessions";
import { useReferenceQuery } from "../refs/reference-queries";

export function DeliveryRecipient({
  reached,
  recipient,
}: {
  reached: string | null;
  recipient: AgentPart;
}): ReactNode {
  const named =
    typeof recipient !== "string" && "sessionId" in recipient ? recipient.sessionId : undefined;
  const unconfirmed = reached === null || reached === "" ? named : undefined;
  const registry = useAgentRegistry({ sessions: [unconfirmed] }, unconfirmed !== undefined);
  const unlisted =
    unconfirmed !== undefined && registeredAgent(registry.rows, unconfirmed) === undefined;
  const listRead = registry.rows !== undefined || registry.isError;
  const recorded = useReferenceQuery(
    unlisted && listRead ? knownSessionQuery(unconfirmed) : undefined
  );
  if (typeof recipient === "string") return recipient;
  const linked = !unlisted || recorded?.data?.known === true;
  return <AgentName {...recipient} inline kind={linked ? "link" : "static"} />;
}
