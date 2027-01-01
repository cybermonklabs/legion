import type { Agent, InboxRow } from "@legion/contracts";
import { useMemo } from "react";
import {
  type AddressSpec,
  type AddressValues,
  cappedTextParam,
  choiceParam,
  commaListParam,
  fieldsAddress,
  useAddressFields,
} from "../../lib/page-address";
import { sessionMachine } from "../refs/session-machine";
import { AGENT_GROUPS, type AgentGroup } from "./agent-groups";

export const AGENT_GROUPINGS = ["state", "machine"] as const;

type AgentGrouping = (typeof AGENT_GROUPINGS)[number];

export const AGENT_GROUPING_LABELS: Record<AgentGrouping, string> = {
  machine: "Machine",
  state: "State",
};

export interface AgentFilters {
  readonly grouping: AgentGrouping;
  readonly groups: readonly AgentGroup[];
  readonly machines: readonly string[];
  readonly roles: readonly string[];
  readonly search: string;
}

const AGENT_FILTER_SPEC = {
  by: choiceParam(AGENT_GROUPINGS, "state"),
  group: commaListParam(),
  machine: commaListParam(),
  q: cappedTextParam(),
  role: commaListParam(),
} satisfies AddressSpec;

function addressFields(
  changed: Partial<AgentFilters>
): Partial<AddressValues<typeof AGENT_FILTER_SPEC>> {
  const written: Partial<AddressValues<typeof AGENT_FILTER_SPEC>> = {};
  if (changed.grouping !== undefined) written.by = changed.grouping;
  if (changed.groups !== undefined) written.group = changed.groups;
  if (changed.machines !== undefined) written.machine = changed.machines;
  if (changed.roles !== undefined) written.role = changed.roles;
  if (changed.search !== undefined) written.q = changed.search;
  return written;
}

export function agentsAddress(narrowing: Partial<AgentFilters>): string | null {
  return fieldsAddress("/agents", AGENT_FILTER_SPEC, addressFields(narrowing));
}

const NONE: readonly string[] = [];

export function useAgentFilters(): readonly [
  AgentFilters,
  (changed: Partial<AgentFilters>) => void,
] {
  const [values, set] = useAddressFields(AGENT_FILTER_SPEC);
  const filters = useMemo<AgentFilters>(
    () => ({
      grouping: values.by,
      groups: AGENT_GROUPS.filter((group) => values.group.includes(group)),
      machines: values.machine.length === 0 ? NONE : values.machine,
      roles: values.role.length === 0 ? NONE : values.role,
      search: values.q,
    }),
    [values]
  );
  const setFilters = (changed: Partial<AgentFilters>) => set(addressFields(changed));
  return [filters, setFilters] as const;
}

export function searchWords(search: string): readonly string[] {
  return search.trim().toLowerCase().split(/\s+/).filter(Boolean);
}

function searchHaystack(agent: Agent, issueKeys: readonly string[]): string {
  return [agent.title, agent.dir, agent.host, agent.machine_label, agent.session_id, ...issueKeys]
    .join(" ")
    .toLowerCase();
}

export function isNarrowed(filters: AgentFilters): boolean {
  return (
    searchWords(filters.search).length > 0 ||
    filters.groups.length > 0 ||
    filters.machines.length > 0 ||
    filters.roles.length > 0
  );
}

export function matchesFilters(
  agent: Agent,
  group: AgentGroup,
  filters: Pick<AgentFilters, "groups" | "machines" | "roles">,
  words: readonly string[],
  issueKeys: readonly string[]
): boolean {
  if (filters.groups.length > 0 && !filters.groups.includes(group)) return false;
  if (filters.machines.length > 0 && !filters.machines.includes(sessionMachine(agent))) {
    return false;
  }
  if (
    filters.roles.length > 0 &&
    !filters.roles.some((role) => (agent.roles ?? []).includes(role))
  ) {
    return false;
  }
  if (words.length === 0) return true;
  const haystack = searchHaystack(agent, issueKeys);
  return words.every((word) => haystack.includes(word));
}

export function filterOptions(
  agents: readonly Agent[],
  machines: readonly string[],
  roles: readonly string[]
): {
  machines: string[];
  roles: string[];
} {
  const named = new Set<string>(machines.filter((machine) => machine !== ""));
  const held = new Set<string>(roles.filter((role) => role !== ""));
  for (const agent of agents) {
    const machine = sessionMachine(agent);
    if (machine !== "") named.add(machine);
    for (const role of agent.roles ?? []) held.add(role);
  }
  return { machines: [...named].sort(), roles: [...held].sort() };
}

export function sessionIssueKeys(
  rows: readonly InboxRow[]
): ReadonlyMap<string, readonly string[]> {
  const keys = new Map<string, Set<string>>();
  for (const ask of rows) {
    if (ask.author.kind !== "session" || ask.issue_key === null) continue;
    const forSession = keys.get(ask.author.id) ?? new Set<string>();
    forSession.add(ask.issue_key);
    keys.set(ask.author.id, forSession);
  }
  return new Map([...keys].map(([session, forSession]) => [session, [...forSession]]));
}
