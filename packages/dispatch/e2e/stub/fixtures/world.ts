export interface Person {
  readonly login: string;
}

export interface Project {
  readonly key: string;
  readonly name: string;
}

export interface Issue {
  readonly key: string;
  readonly title: string;
  readonly pinned: boolean;
}

export interface World {
  readonly agentSessions: readonly unknown[];
  readonly asksBySession: readonly unknown[];
  readonly pods: readonly unknown[];
  readonly signedInAs: Person;
  readonly projects: readonly Project[];
  readonly issues: readonly Issue[];
  readonly asksWaiting: number;
  readonly inbox: readonly unknown[];
  readonly credentialRequests: readonly unknown[];
  readonly at: string;
}

export interface WorldInput {
  readonly agentSessions?: readonly unknown[];
  readonly asksBySession?: readonly unknown[];
  readonly pods?: readonly unknown[];
  readonly signedInAs?: Person;
  readonly projects?: readonly Project[];
  readonly issues?: readonly Issue[];
  readonly asksWaiting?: number;
  readonly inbox?: readonly unknown[];
  readonly credentialRequests?: readonly unknown[];
  readonly at?: string;
}

export function person(login = "alice"): Person {
  return { login };
}

export function project(given: Partial<Project> & { key: string }): Project {
  return { name: given.key, ...given };
}

export function issue(given: Partial<Issue> & { key: string }): Issue {
  return { pinned: false, title: given.key, ...given };
}

export function world(given: WorldInput = {}): World {
  return {
    agentSessions: [],
    asksBySession: [],
    asksWaiting: 0,
    at: "2026-01-01T00:00:00.000000Z",
    credentialRequests: [],
    inbox: [],
    issues: [],
    pods: [],
    projects: [],
    signedInAs: person(),
    ...given,
  };
}

export interface AgentSessionInput {
  readonly session_id: string;
  readonly title: string;
  readonly dir?: string;
  readonly host?: string;
  readonly machine_id?: string;
  readonly roles?: readonly string[];
  readonly capabilities?: readonly string[];
  readonly last_seen?: number;
  readonly tmux_place?: unknown;
}

/** The registry's answer for one session. A row states what it cares about; the fields the
 *  server computes, and that no row states, have their defaults here, in one file. */
export function agentSession(given: AgentSessionInput): Record<string, unknown> {
  return {
    capabilities: [],
    dir: "/workspaces/legion",
    last_activity: null,
    last_seen: Date.now(),
    open_asks: 0,
    roles: [],
    state: "live",
    ...given,
    host: given.host ?? given.machine_id ?? "",
    machine_id: given.machine_id ?? given.host ?? "",
  };
}
