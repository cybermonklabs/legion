import type { Actor, IssueAskRow } from "@legion/contracts";
import type { FolderV2 } from "@legion/contracts/dispatch-api-v2";
import type { IssueStatus } from "@legion/contracts/dispatch-tools-constants";
import type { Result } from "../../web/src/api/paths";
import { compareTimestamps } from "../../web/src/lib/timestamps";
import { UnmodelledRequest } from "./endpoint";
import { type AskThread, type Issue, issuesOf, type World } from "./world";

type IssueLifecycle =
  | { readonly status: "done"; readonly closedAt: string; readonly closedBy: Actor }
  | {
      readonly status: Exclude<IssueStatus, "done">;
      readonly closedAt: null;
      readonly closedBy: null;
    };

export type IssueState = IssueLifecycle & {
  readonly updatedAt: string;
  readonly lastSeq: number;
  readonly conversationNodes: boolean;
};

export type IssueStateChange = Partial<Pick<IssueState, "status" | "conversationNodes">>;

export type IssueEvent = Result<"/api/v1/issues/{key}/events", "get">[number];

type AskResolution = NonNullable<IssueAskRow["resolution"]>;

interface IssueStore {
  readonly states: Map<string, IssueState>;
  readonly events: Map<string, IssueEvent[]>;
  readonly folders: Map<string, FolderV2[]>;
}

const issueStores = new WeakMap<World, IssueStore>();

function issueStore(world: World): IssueStore {
  let store = issueStores.get(world);
  if (store === undefined) {
    store = { events: new Map(), folders: new Map(), states: new Map() };
    issueStores.set(world, store);
  }
  return store;
}

export function shareIssueState(world: World, view: World): void {
  issueStores.set(view, issueStore(world));
}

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

function lifecycle(status: IssueStatus, closedAt: string, closedBy: Actor): IssueLifecycle {
  return status === "done"
    ? { closedAt, closedBy, status }
    : { closedAt: null, closedBy: null, status };
}

export function stateOf(world: World, issue: Issue): IssueState {
  const held = issueStore(world).states.get(issue.key);
  if (held !== undefined) return held;
  return {
    ...lifecycle(issue.status ?? "triage", world.at, signedIn(world)),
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
    ...lifecycle(
      change.status ?? before.status,
      before.closedAt ?? at,
      before.closedBy ?? signedIn(world)
    ),
    conversationNodes: change.conversationNodes ?? before.conversationNodes,
    lastSeq: before.lastSeq + events,
    updatedAt: compareTimestamps(at, before.updatedAt) > 0 ? at : before.updatedAt,
  };
  issueStore(world).states.set(key, after);
  return after;
}

export function isIssueClosed(world: World, key: string): boolean {
  return stateOf(world, heldIssue(world, key)).status === "done";
}

export function closeWithdrawal(world: World, thread: AskThread): AskResolution | null {
  const state = thread.answer === null ? issueState(world, thread.issue.key) : undefined;
  if (state?.status !== "done") return null;
  return {
    actor: state.closedBy,
    at: state.closedAt,
    kind: "withdrawn",
    reason: `Withdrawn by the close of ${thread.issue.key}.`,
  };
}

export function issueEventsOf(world: World, key: string): readonly IssueEvent[] {
  return issueStore(world).events.get(key) ?? [];
}

export function appendIssueEvent(world: World, event: Omit<IssueEvent, "id">): IssueEvent {
  const logs = issueStore(world).events;
  const key = event.issue_key ?? "";
  const log = logs.get(key) ?? [];
  logs.set(key, log);
  const appended = { ...event, id: [...logs.values()].flat().length + 1 };
  log.push(appended);
  return appended;
}

export function foldersOf(world: World, issue: Issue): FolderV2[] {
  const store = issueStore(world).folders;
  let held = store.get(issue.key);
  if (held === undefined) {
    held = (issue.folders ?? []).map((seed) => ({
      created_at: issueCreatedAt(world, issue.key),
      created_by: signedIn(world),
      documents: [...seed.documents],
      id: seed.id,
      issue_key: issue.key,
      name: seed.name,
      parent_id: seed.parent,
      project: issue.project,
    }));
    store.set(issue.key, held);
  }
  return held;
}
