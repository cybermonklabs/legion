import type { ReactNode } from "react";

import type { Actor, Agent } from "../../../api/types";
import { useAgents } from "../../conversation/useAgents";
import { isDaemon } from "../../dashboard/useWaitingItems";
import { AgentName, useAgentText } from "../../refs/AgentName";
import { registeredAgent, useAgentRegistry } from "../../refs/agent-registry";
import { partyOfAddress } from "../../refs/party-mention";
import { roleHolders } from "../../refs/role-holders";
import { AgentNameText } from "../../refs/SessionName";
import { authorText } from "../page-structure";
import { nameOf } from "./thread-row";

/** Registry state is used only once read elsewhere. Opening a record starts no registry read. */
export function RecordAuthor({
  actor,
  project,
}: {
  readonly actor: Actor;
  readonly project?: string;
}): ReactNode {
  const registry = useAgentRegistry(false);
  const text = useAgentText();
  const daemon = project !== undefined && isDaemon(actor, project);
  return registry.known && !daemon ? (
    <AgentName actor={actor} inline markAfterName />
  ) : (
    <span {...authorText}>
      <AgentNameText
        name={
          project === undefined ? text.author(actor) : nameOf(actor, { author: text.author, project })
        }
      />
    </span>
  );
}

/** The listed session that receives a session or role address. No read is made here. */
export function listedRecipient(agents: readonly Agent[], target: string): Agent | undefined {
  const party = partyOfAddress(target);
  if (party?.kind === "agent-session") return registeredAgent(agents, party.session);
  if (party?.kind === "role") return roleHolders(agents).get(party.role);
  return undefined;
}

/** The actor a target names, including a session no longer listed. A vacant role names no actor. */
export function recipientActor(agents: readonly Agent[], target: string): Actor | undefined {
  const listed = listedRecipient(agents, target);
  if (listed !== undefined) return { id: listed.session_id, kind: "session" };
  const party = partyOfAddress(target);
  return party?.kind === "agent-session" ? { id: party.session, kind: "session" } : undefined;
}

/** A recipient uses the card's agent name. A vacant role keeps its role name, not a session id. */
export function MessageRecipient({ target }: { readonly target: string }): ReactNode {
  const { agents } = useAgents(false);
  const actor = recipientActor(agents, target);
  return actor === undefined ? (
    <span {...authorText}>
      {partyOfAddress(target)?.kind === "role" ? target.slice(5) : target}
    </span>
  ) : (
    <RecordAuthor actor={actor} />
  );
}
