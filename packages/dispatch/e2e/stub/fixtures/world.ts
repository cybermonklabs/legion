import type { Actor } from "../../../web/src/api/types";

export interface Person {
  readonly login: string;
}

export interface Project {
  readonly key: string;
  readonly name: string;
}

/** An issue's one document: its spec, at version 1, whose text is plain paragraphs. */
export interface IssueDocument {
  readonly id: string;
  readonly text: string;
}

/** An issue of the world. `document` is null where no row reads the issue's spec. */
export interface Issue {
  readonly key: string;
  readonly title: string;
  readonly pinned: boolean;
  readonly assignee: string | null;
  readonly document: IssueDocument | null;
}

export interface ThreadReply {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  readonly at: string;
}

/** An ask and its thread. An approval asks the reader to approve its issue's spec, so it needs the
 *  issue's `document`. */
export interface AskThread {
  readonly id: string;
  readonly issue: Issue & { readonly project: string };
  readonly author: Actor;
  readonly at: string;
  readonly question: string;
  readonly options: readonly string[];
  readonly approval: { readonly summary: string } | null;
  readonly answer: { readonly by: string; readonly selected: readonly string[] } | null;
  readonly replies: readonly ThreadReply[];
  readonly readThrough: string | null;
}

export interface PostThread {
  readonly kind: "comment" | "message";
  readonly id: string;
  readonly issue: Issue & { readonly project: string };
  readonly author: Actor;
  readonly at: string;
  readonly body: string;
  readonly deleted: { readonly by: Actor; readonly at: string } | null;
  readonly replies: readonly ThreadReply[];
  readonly readThrough: string;
}

export interface AgentThread {
  readonly id: string;
  readonly session: string;
  readonly at: string;
  readonly body: string;
  readonly replies: readonly ThreadReply[];
  readonly readThrough: string;
}

export interface CredentialCapabilities {
  readonly dispatch_sign_in: boolean;
  readonly machine_code_page: boolean;
}

export interface World {
  readonly agentSessions: readonly unknown[];
  readonly pods: readonly unknown[];
  readonly signedInAs: Person;
  readonly projects: readonly Project[];
  readonly issues: readonly Issue[];
  readonly credentialRequests: readonly unknown[];
  readonly credentialCapabilities: CredentialCapabilities;
  readonly threads: readonly AskThread[];
  readonly posts: readonly PostThread[];
  readonly agentThreads: readonly AgentThread[];
  readonly at: string;
}

export interface WorldInput {
  readonly agentSessions?: readonly unknown[];
  readonly pods?: readonly unknown[];
  readonly signedInAs?: Person;
  readonly projects?: readonly Project[];
  readonly issues?: readonly Issue[];
  readonly credentialRequests?: readonly unknown[];
  readonly credentialCapabilities?: CredentialCapabilities;
  readonly threads?: readonly AskThread[];
  readonly posts?: readonly PostThread[];
  readonly agentThreads?: readonly AgentThread[];
  readonly at?: string;
}

export function person(login = "alice"): Person {
  return { login };
}

export function project(given: Partial<Project> & { key: string }): Project {
  return { name: given.key, ...given };
}

export function issue(given: Partial<Issue> & { key: string }): Issue {
  return { assignee: null, document: null, pinned: false, title: given.key, ...given };
}

export function world(given: WorldInput = {}): World {
  return {
    agentSessions: [],
    agentThreads: [],
    at: "2026-01-01T00:00:00.000000Z",
    credentialCapabilities: { dispatch_sign_in: false, machine_code_page: true },
    credentialRequests: [],
    issues: [],
    pods: [],
    posts: [],
    projects: [],
    signedInAs: person(),
    threads: [],
    ...given,
  };
}

/** The asks still waiting on the reader: each ask thread of the world with no answer. */
export function openAsks(given: World): readonly AskThread[] {
  return given.threads.filter((thread) => thread.answer === null);
}

/** Each issue a thread of the world is on, once. */
export function issuesOf(given: World): readonly (Issue & { readonly project: string })[] {
  const byKey = new Map<string, Issue & { readonly project: string }>();
  for (const thread of [...given.threads, ...given.posts])
    byKey.set(thread.issue.key, thread.issue);
  return [...byKey.values()];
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
  readonly question?: string;
  readonly options?: readonly string[];
  readonly approval?: { readonly summary: string };
  readonly answer?: AskThread["answer"];
  readonly replies: readonly string[];
  readonly replyIds: readonly string[];
  readonly readThrough: number;
}

/** An ask and its thread of replies, one second apart and each by the ask's author, read through
 *  the `readThrough`th reply (0 for none). An approval states its summary, and its question is the
 *  sentence the server writes around it. */
export function askThread(given: AskThreadInput): AskThread {
  if (given.approval !== undefined && given.issue.document === null) {
    throw new Error(`ask ${given.id} is an approval, so its issue needs a document`);
  }
  const question =
    given.approval === undefined
      ? given.question
      : `Approve spec.md (version 1)? ${given.approval.summary}`;
  if (question === undefined) throw new Error(`ask ${given.id} states no question`);
  const start = Date.parse(given.at);
  const replies = given.replies.map((body, at) => ({
    at: new Date(start + (at + 1) * 1000).toISOString(),
    author: given.author,
    body,
    id: given.replyIds[at] ?? "",
  }));
  return {
    answer: given.answer ?? null,
    approval: given.approval ?? null,
    at: given.at,
    author: given.author,
    id: given.id,
    issue: given.issue,
    options: given.options ?? [],
    question,
    readThrough: given.readThrough === 0 ? null : (replies[given.readThrough - 1]?.at ?? null),
    replies,
  };
}

export interface PostThreadInput {
  readonly kind: PostThread["kind"];
  readonly id: string;
  readonly issue: Issue & { readonly project: string };
  readonly author: Actor;
  readonly at: string;
  readonly body: string;
  readonly replies: readonly Omit<ThreadReply, "at">[];
  readonly readThrough: number;
  readonly deletedBy?: Actor;
}

/** A comment or a message and its replies, one second apart, read through the `readThrough`th
 *  reply (0 for the root alone). A deleted root went a second after the last reply. */
export function postThread(given: PostThreadInput): PostThread {
  const start = Date.parse(given.at);
  const later = (seconds: number) => new Date(start + seconds * 1000).toISOString();
  const replies = given.replies.map((reply, at) => ({ ...reply, at: later(at + 1) }));
  return {
    at: given.at,
    author: given.author,
    body: given.body,
    deleted:
      given.deletedBy === undefined ? null : { at: later(replies.length + 1), by: given.deletedBy },
    id: given.id,
    issue: given.issue,
    kind: given.kind,
    readThrough: replies[given.readThrough - 1]?.at ?? given.at,
    replies,
  };
}

export interface AgentThreadInput {
  readonly id: string;
  readonly session: string;
  readonly at: string;
  readonly body: string;
  readonly replies: readonly Omit<ThreadReply, "at" | "author">[];
  readonly readThrough: number;
}

/** A message the reader sent a session, and the session's replies, one second apart, read through
 *  the `readThrough`th reply (0 for the message alone). */
export function agentThread(given: AgentThreadInput): AgentThread {
  const start = Date.parse(given.at);
  const replies = given.replies.map((reply, at) => ({
    ...reply,
    at: new Date(start + (at + 1) * 1000).toISOString(),
    author: { id: given.session, kind: "session" },
  }));
  return {
    at: given.at,
    body: given.body,
    id: given.id,
    readThrough: replies[given.readThrough - 1]?.at ?? given.at,
    replies,
    session: given.session,
  };
}
