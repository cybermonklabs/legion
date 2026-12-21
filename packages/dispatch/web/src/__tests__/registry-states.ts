import { type Mock, spyOn } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { api } from "../api/client";
import type { Agent, AgentStateRow } from "../api/types";
import { agentStatesQuery, chunkNames } from "../features/refs/agent-registry";
import { answerRequests } from "./network";

/** The row `GET /api/v1/agents/states` answers for a session the full list lists as `agent`: the
 *  same facts but `open_asks`, `last_activity` and `tmux_place`, which it does not carry, a
 *  `machine_label` only where the session has one, and a `last_seen` only for an unresponsive
 *  session, as the server writes it. */
export function stateRow(agent: Agent): AgentStateRow {
  const unresponsive = agent.state === "unresponsive";
  return {
    capabilities: agent.capabilities,
    dir: agent.dir,
    host: agent.host,
    ...(agent.held_count === undefined ? {} : { held_count: agent.held_count }),
    held_reason: agent.held_reason,
    last_seen: unresponsive ? agent.last_seen : null,
    machine_id: agent.machine_id,
    ...(agent.machine_label === undefined ? {} : { machine_label: agent.machine_label }),
    roles: agent.roles,
    session_id: agent.session_id,
    state: unresponsive ? "unresponsive" : "live",
    title: agent.title,
  };
}

function statesAnswer(
  listed: readonly Agent[],
  sessions: readonly string[],
  roles: readonly string[]
): AgentStateRow[] {
  return listed
    .filter(
      (agent) =>
        sessions.includes(agent.session_id) ||
        (agent.roles ?? []).some((role) => roles.includes(role))
    )
    .sort((left, right) => (left.session_id < right.session_id ? -1 : 1))
    .map(stateRow);
}

/**
 * `api.listAgentStates` as Dispatch answers it over a listener that lists `agents` (or the list
 * `agents()` gives at each read). A test spies the read with it, so a page's states readers read
 * the sessions the test lists as a full list would: `spyOn(api, "listAgentStates")
 * .mockImplementation(statesOf([...]))`, or both registry reads at once (`answerRegistry`).
 */
export function statesOf(
  agents: readonly Agent[] | (() => readonly Agent[])
): (sessions: readonly string[], roles: readonly string[]) => Promise<AgentStateRow[]> {
  return async (sessions, roles) =>
    statesAnswer(typeof agents === "function" ? agents() : agents, sessions, roles);
}

/** The two registry reads a test spies: the full list and the states of a page's names. */
export interface RegistrySpies {
  readonly listAgents: Mock<typeof api.listAgents>;
  readonly listAgentStates: Mock<typeof api.listAgentStates>;
}

/** What a listener lists for `answerRegistry`: its sessions, the list a function gives at each
 *  read, a read that has not answered (a promise), or the Error both reads fail with. */
export type ListenerAnswer = Agent[] | (() => Agent[]) | Promise<Agent[]> | Error;

/**
 * Both registry reads answered from one listener: the full list as `answer` gives it, and the
 * states read as Dispatch answers it over that same list (`statesOf`), so a read of either says
 * the same of every session. The states read reads the listener itself, never through the full
 * list's spy, so each call that spy records is a read of the full list. With `spies`, it answers
 * those spies anew - the listener changed - and else it spies both reads; either way it hands
 * back the spies, for the test to read and restore.
 */
export function answerRegistry(answer: ListenerAnswer, spies?: RegistrySpies): RegistrySpies {
  const listAgents = spies?.listAgents ?? spyOn(api, "listAgents");
  const listAgentStates = spies?.listAgentStates ?? spyOn(api, "listAgentStates");
  const listed = async (): Promise<Agent[]> => {
    if (answer instanceof Error) throw answer;
    return typeof answer === "function" ? answer() : answer;
  };
  listAgents.mockImplementation(listed);
  listAgentStates.mockImplementation(async (sessions, roles) =>
    statesAnswer(await listed(), sessions, roles)
  );
  return { listAgentStates, listAgents };
}

/**
 * Puts in `client` the answer of the page's states read of one chunk, `values` the parties'
 * addresses as the page's set holds them (`namesValues`), over a listener that lists `agents`:
 * what the shell's poller last read of it, before anything mounts. The sessions and roles the
 * read names are the chunk query's own parse of the values (`chunkNames`).
 */
export function seedChunk(
  client: QueryClient,
  values: readonly string[],
  agents: readonly Agent[],
  options?: { readonly updatedAt?: number }
): void {
  const { roles, sessions } = chunkNames(values);
  client.setQueryData(
    agentStatesQuery(values).queryKey,
    statesAnswer(agents, sessions, roles),
    options
  );
}

/**
 * Answers each `GET /api/v1/agents/states` the test's page sends, below the api client, as
 * Dispatch answers it over a listener that lists `agents`: for a page whose reads the test does
 * not spy, so the read a reader sends as it mounts says what the chunk the test seeded says
 * (`seedChunk`). The preload forgets the handler after the test (`forgetTestAnswers`).
 */
export function answerStatesRequests(agents: readonly Agent[]): void {
  answerRequests(
    http.get("/api/v1/agents/states", ({ request }) => {
      const query = new URL(request.url).searchParams;
      const items = statesAnswer(agents, query.getAll("id"), query.getAll("role"));
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    })
  );
}
