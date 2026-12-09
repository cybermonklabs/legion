import type { ReactNode } from "react";

import type { Actor, Agent } from "../../../api/types";
import { useAgents } from "../../conversation/useAgents";
import { isDaemon } from "../../dashboard/useWaitingItems";
import { authorText } from "../../issue/text-marks";
import { AgentName, useAgentText } from "../../refs/AgentName";
import { registeredAgent, useAgentRegistry } from "../../refs/agent-registry";
import { partyOfAddress } from "../../refs/party-mention";
import { roleHolders } from "../../refs/role-holders";
import { AgentNameText } from "../../refs/SessionName";
import type { ThreadRecord } from "./thread-records";
import { nameOf, targetActor } from "./thread-row";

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
          project === undefined
            ? text.author(actor)
            : nameOf(actor, { author: text.author, project })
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

/** No record's authors: a line whose recipient no record of a thread names. */
const NO_AUTHORS: readonly Actor[] = [];

/** What names a recipient beside the registry, all of it already held (content U1, MSG-1,
 *  NEW-11): `authors`, the actors of the record its address came from (`ThreadRecord.authors`),
 *  whose stamped titles name a session the registry no longer lists; or `chosen`, the name New
 *  thread's chooser shows for the agent picked, which names a stopped role or an unlisted session
 *  there. Neither makes a read, and no address or send reads either. */
export interface RecipientNames {
  readonly authors?: readonly Actor[];
  readonly chosen?: string;
}

/** The actor a target names (`targetActor`): the listed session or role holder, else an explicit
 *  session as the record's `authors` hold it. A vacant role names no actor. No read is made. */
export function recipientActor(
  agents: readonly Agent[],
  target: string,
  authors: readonly Actor[]
): Actor | undefined {
  return targetActor(target, authors, listedRecipient(agents, target)?.session_id);
}

/** The recipient named on a message record's row and heading, or none for another kind of record.
 *  This uses the root's target, not the target a reply's server thread may carry. */
export function recordRecipient(agents: readonly Agent[], record: ThreadRecord): Actor | undefined {
  return record.kind === "message" && record.root.target !== null
    ? recipientActor(agents, record.root.target, record.authors)
    : undefined;
}

/** A recipient uses the card's agent name, by the rule its row and head name it by: the listed
 *  session or role holder's registry name; else, where New thread chose it, the chooser's name;
 *  else an explicit session by the title stamped on its write in the record; else a vacant role
 *  by its role name, never a session id. */
export function MessageRecipient({
  names,
  target,
}: {
  readonly names?: RecipientNames;
  readonly target: string;
}): ReactNode {
  const { agents } = useAgents(false);
  const listed = listedRecipient(agents, target);
  const chosen = listed === undefined ? names?.chosen : undefined;
  if (chosen !== undefined) {
    return (
      <span {...authorText}>
        <AgentNameText name={chosen} />
      </span>
    );
  }
  const actor = targetActor(target, names?.authors ?? NO_AUTHORS, listed?.session_id);
  return actor === undefined ? (
    <span {...authorText}>
      {partyOfAddress(target)?.kind === "role" ? target.slice(5) : target}
    </span>
  ) : (
    <RecordAuthor actor={actor} />
  );
}
