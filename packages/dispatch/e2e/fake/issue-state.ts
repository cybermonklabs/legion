import type { IssueStatus } from "@legion/contracts/dispatch-tools-constants";

import type { Result } from "../../web/src/api/paths";
import type { Actor, IssueAskRow } from "../../web/src/api/types";
import { compareTimestamps } from "../../web/src/lib/timestamps";
import { UnmodelledRequest } from "./endpoint";
import { type AskThread, type Issue, issuesOf, type World } from "./world";

type IssueLifecycle =
  | { readonly status: "done"; readonly closedAt: string }
  | { readonly status: Exclude<IssueStatus, "done">; readonly closedAt: null };

export type IssueState = IssueLifecycle & {
  readonly updatedAt: string;
  readonly lastSeq: number;
  readonly conversationNodes: boolean;
};

export type IssueStateChange = Partial<Pick<IssueState, "status" | "conversationNodes">>;

export type IssueEvent = Result<"/api/v1/issues/{key}/events", "get">[number];

type AskResolution = NonNullable<IssueAskRow["resolution"]>;

const issueStates = new WeakMap<World, Map<string, IssueState>>();
const issueEventLogs = new WeakMap<World, Map<string, IssueEvent[]>>();

export function scenarioIssue(world: World, key: string): Issue | undefined {
  return issuesOf(world).find((held) => held.key === key);
}

export function heldIssue(world: World, key: string | undefined): Issue {
  const issue = key === undefined ? undefined : scenarioIssue(world, key);
  if (issue === undefined) throw new UnmodelledRequest("issue absent from the fixture");
  return issue;
}

export function issueCreatedAt(world: World, key: string): string {
  const times = world.threads.filter((thread) => thread.issue.key === key).map(({ at }) => at);
  return times.sort((left, right) => Date.parse(left) - Date.parse(right))[0] ?? world.at;
}

export function signedIn(world: World): Actor {
  return { id: world.signedInAs.login, kind: "user", proven: true };
}

function lifecycle(status: IssueStatus, closedAt: string): IssueLifecycle {
  return status === "done" ? { closedAt, status } : { closedAt: null, status };
}

export function stateOf(world: World, issue: Issue): IssueState {
  const held = issueStates.get(world)?.get(issue.key);
  if (held !== undefined) return held;
  return {
    ...lifecycle(issue.status ?? "triage", world.at),
    conversationNodes: issue.conversationNodes ?? false,
    lastSeq: 0,
    updatedAt: world.at,
  };
}

export function issueState(world: World, key: string): IssueState | undefined {
  const issue = scenarioIssue(world, key);
  return issue === undefined ? undefined : stateOf(world, issue);
}

export function changeIssueState(
  world: World,
  key: string,
  change: IssueStateChange,
  at = new Date().toISOString(),
  events = 1
): IssueState {
  const before = stateOf(world, heldIssue(world, key));
  const after: IssueState = {
    ...lifecycle(change.status ?? before.status, before.closedAt ?? at),
    conversationNodes: change.conversationNodes ?? before.conversationNodes,
    lastSeq: before.lastSeq + events,
    updatedAt: compareTimestamps(at, before.updatedAt) > 0 ? at : before.updatedAt,
  };
  const states = issueStates.get(world) ?? new Map<string, IssueState>();
  issueStates.set(world, states);
  states.set(key, after);
  return after;
}

export function isIssueClosed(world: World, key: string): boolean {
  return stateOf(world, heldIssue(world, key)).status === "done";
}

export function closeWithdrawal(world: World, thread: AskThread): AskResolution | null {
  const closedAt = thread.answer === null ? issueState(world, thread.issue.key)?.closedAt : null;
  if (closedAt === null || closedAt === undefined) return null;
  return {
    actor: signedIn(world),
    at: closedAt,
    kind: "withdrawn",
    reason: `Withdrawn by the close of ${thread.issue.key}.`,
  };
}

export function issueEventsOf(world: World, key: string): readonly IssueEvent[] {
  return issueEventLogs.get(world)?.get(key) ?? [];
}

export function appendIssueEvent(world: World, event: Omit<IssueEvent, "id">): IssueEvent {
  const logs = issueEventLogs.get(world) ?? new Map<string, IssueEvent[]>();
  issueEventLogs.set(world, logs);
  const key = event.issue_key ?? "";
  const log = logs.get(key) ?? [];
  logs.set(key, log);
  const appended = { ...event, id: [...logs.values()].flat().length + 1 };
  log.push(appended);
  return appended;
}
