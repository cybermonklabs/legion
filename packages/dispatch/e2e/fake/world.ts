import type { Actor, Agent, AgentPodRow, AgentStateRow, InboxRow } from "@legion/contracts";
import type { IssueStatus } from "@legion/contracts/dispatch-tools-constants";
import type { Result } from "../../web/src/api/paths";

export interface Person {
  readonly login: string;
}

export interface Project {
  readonly key: string;
  readonly name: string;
}

export interface IssueDocument {
  readonly id: string;
  readonly text: string;
}

export interface Issue {
  readonly key: string;
  readonly title: string;
  readonly project: string;
  readonly status?: IssueStatus;
  readonly spec?: IssueDocument;
  readonly conversationNodes?: boolean;
  readonly labels?: readonly string[];
}

export interface ThreadReply {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  readonly at: string;
}

export interface AskThread {
  readonly id: string;
  readonly issue: Issue;
  readonly author: Actor;
  readonly at: string;
  readonly question: string;
  readonly options: readonly string[];
  readonly answer: { readonly by: string; readonly selected: readonly string[] } | null;
  readonly replies: readonly ThreadReply[];
  readonly readThrough: string | null;
}

export type ConversationRow = NonNullable<
  Result<"/api/v2/agents/{session_id}/comments", "get">["items"]
>[number];
export type DirectPost = Omit<ConversationRow, "replies" | "unread">;

export interface AgentConversation {
  readonly message: DirectPost;
  readonly replies: readonly DirectPost[];
  readonly readThrough: string | null;
}

export function conversationSession(conversation: Pick<AgentConversation, "message">): string {
  return conversation.message.direct_session_id ?? "";
}

type SessionAskCount = NonNullable<Result<"/api/v2/me/asks/by-session", "get">["sessions"]>[number];
type CredentialRequest = NonNullable<
  NonNullable<Result<"/api/v1/credential-requests", "get">>["pending"]
>[number];

export type AgentSession = Agent & { state: AgentStateRow["state"] };

export interface World {
  readonly agentSessions: readonly AgentSession[];
  readonly asksBySession: readonly SessionAskCount[];
  readonly conversations: readonly AgentConversation[];
  readonly pods: readonly AgentPodRow[];
  readonly signedInAs: Person;
  readonly projects: readonly Project[];
  readonly asksWaiting: number;
  readonly inbox: readonly InboxRow[];
  readonly credentialRequests: readonly CredentialRequest[];
  readonly threads: readonly AskThread[];
  readonly issues: readonly Issue[];
  readonly at: string;
}

const writtenReplies = new WeakMap<World, Map<string, ThreadReply[]>>();

export function replyStore(world: World): Map<string, ThreadReply[]> {
  let replies = writtenReplies.get(world);
  if (replies === undefined) {
    replies = new Map();
    writtenReplies.set(world, replies);
  }
  return replies;
}

export function shareReplyState(world: World, view: World): void {
  writtenReplies.set(view, replyStore(world));
}

export type WorldInput = Partial<World>;

export function person(login = "alice"): Person {
  return { login };
}

export function canonicalLogin(value: string): string {
  return value
    .replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")
    .replace(/[A-Z]/gu, (letter) => letter.toLowerCase());
}

export function project(given: { readonly key: string; readonly name?: string }): Project {
  return { key: given.key, name: given.name ?? given.key };
}

export function world(given: WorldInput = {}): World {
  return {
    agentSessions: [],
    asksBySession: [],
    asksWaiting: 0,
    at: "2026-01-01T00:00:10.000Z",
    conversations: [],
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

export function issuesOf(given: World): Issue[] {
  const held = new Map<string, Issue>();
  for (const issue of [...given.issues, ...given.threads.map((thread) => thread.issue)]) {
    if (!held.has(issue.key)) held.set(issue.key, issue);
  }
  return [...held.values()];
}

type AgentSessionInput = Pick<AgentSession, "session_id" | "title"> & Partial<AgentSession>;

export function agentSession(given: AgentSessionInput): AgentSession {
  return {
    capabilities: [],
    dir: "",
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
  readonly issue: Issue;
  readonly author: Actor;
  readonly at: string;
  readonly question: string;
  readonly options?: readonly string[];
  readonly answer?: AskThread["answer"];
  readonly replies: readonly Pick<ThreadReply, "body" | "id">[];
  readonly readThrough: number;
}

export function askThread(given: AskThreadInput): AskThread {
  const start = Date.parse(given.at);
  const replies = given.replies.map((reply, index) => ({
    ...reply,
    at: new Date(start + (index + 1) * 1000).toISOString(),
    author: given.author,
  }));
  return {
    answer: given.answer ?? null,
    at: given.at,
    author: given.author,
    id: given.id,
    issue: given.issue,
    options: given.options ?? [],
    question: given.question,
    readThrough: replies[given.readThrough - 1]?.at ?? null,
    replies,
  };
}
