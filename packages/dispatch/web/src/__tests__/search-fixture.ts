import type {
  Agent,
  ArchitectureTree,
  IssueCollaborators,
  SearchResponse,
  SearchResult,
} from "../api/types";

export function searchResponse(
  hits: readonly SearchResult[],
  fields: Partial<SearchResponse> = {}
): SearchResponse {
  return {
    filters: {},
    limit: 20,
    offset: 0,
    query: { broadened: false, operators: [] },
    reachable: hits.length,
    results: [...hits],
    took_ms: 1,
    total: hits.length,
    ...fields,
  };
}

export function architectureTree(overrides: Partial<ArchitectureTree> = {}): ArchitectureTree {
  return {
    components: [],
    not_architectural: [],
    retired_links: [],
    sources: [],
    totals: {
      components_without_work: 0,
      issues_done: 0,
      issues_total: 0,
      not_architectural: 0,
      retired_links: 0,
      unassigned: 0,
    },
    unassigned: [],
    ...overrides,
  };
}

export function issueCollaborators(
  overrides: Partial<IssueCollaborators> = {}
): IssueCollaborators {
  return {
    agents: [],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
    ...overrides,
  };
}

export function plannerAgent(overrides: Partial<Agent> = {}): Agent {
  const now = Date.now();
  return {
    capabilities: ["steer"],
    dir: "/workspaces/planner",
    held_reason: null,
    host: "build-host",
    last_activity: new Date(now).toISOString(),
    last_seen: now,
    machine_id: "build-host",
    open_asks: 0,
    roles: ["planner"],
    session_id: "planner-session",
    state: "live",
    title: "Planner",
    ...overrides,
  };
}
