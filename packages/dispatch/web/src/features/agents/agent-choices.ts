import type { IssueCollaboratorAgent, MessageDeliveryMode } from "@legion/contracts";
import type { MentionOption } from "../refs/party-options";
import { recordedRoles } from "../refs/role-holders";

export interface AgentParty {
  readonly delivery: MessageDeliveryMode;
  readonly option: MentionOption;
}

export interface AgentChoices {
  readonly own: readonly string[];
  readonly parties: ReadonlyMap<string, AgentParty>;
  readonly rest: readonly string[];
}

export function issueAgentsFirst(
  listed: readonly AgentParty[],
  collaborators: readonly IssueCollaboratorAgent[]
): AgentChoices {
  const roles = new Set([...recordedRoles(collaborators).keys()].map((token) => `role:${token}`));
  const sessions = new Set(collaborators.map((agent) => agent.session_id));
  for (const { option } of listed) {
    if (roles.has(option.target)) sessions.add(option.sessionId);
  }
  const own: string[] = [];
  const rest: string[] = [];
  const parties = new Map<string, AgentParty>();
  for (const party of listed) {
    const { sessionId, target } = party.option;
    if (parties.has(target)) continue;
    parties.set(target, party);
    (roles.has(target) || sessions.has(sessionId) ? own : rest).push(target);
  }
  return { own, parties, rest };
}

export function keptInPlace(kept: AgentChoices | null, fresh: AgentChoices): AgentChoices {
  if (kept === null) return fresh;
  const added = (targets: readonly string[]) => targets.filter((one) => !kept.parties.has(one));
  return {
    own: [...kept.own, ...added(fresh.own)],
    parties: new Map([...kept.parties, ...fresh.parties]),
    rest: [...kept.rest, ...added(fresh.rest)],
  };
}
