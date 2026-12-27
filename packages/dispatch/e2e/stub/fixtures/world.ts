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

export interface Actor {
  readonly id: string;
  readonly kind: "session" | "user";
}

export interface ThreadReply {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  readonly at: string;
}

export interface AskThread {
  readonly id: string;
  readonly issue: Issue & { readonly project: string };
  readonly author: Actor;
  readonly at: string;
  readonly question: string;
  readonly options: readonly string[];
  readonly answer: { readonly by: string; readonly selected: readonly string[] } | null;
  readonly replies: readonly ThreadReply[];
  readonly readThrough: string | null;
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
  readonly threads: readonly AskThread[];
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
  readonly threads?: readonly AskThread[];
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
    threads: [],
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

export interface AskThreadInput {
  readonly id: string;
  readonly issue: Issue & { readonly project: string };
  readonly author: Actor;
  readonly at: string;
  readonly question: string;
  readonly options?: readonly string[];
  readonly answer?: AskThread["answer"];
  readonly replies: readonly string[];
  readonly replyIds: readonly string[];
  readonly readThrough: number;
}

/** An ask and its thread of replies, one second apart and each by the ask's author, read through
 *  the `readThrough`th reply (0 for none). */
export function askThread(given: AskThreadInput): AskThread {
  const start = Date.parse(given.at);
  const replies = given.replies.map((body, at) => ({
    at: new Date(start + (at + 1) * 1000).toISOString(),
    author: given.author,
    body,
    id: given.replyIds[at] ?? "",
  }));
  return {
    answer: given.answer ?? null,
    at: given.at,
    author: given.author,
    id: given.id,
    issue: given.issue,
    options: given.options ?? [],
    question: given.question,
    readThrough: given.readThrough === 0 ? null : (replies[given.readThrough - 1]?.at ?? null),
    replies,
  };
}
