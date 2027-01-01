import { type IssueStatus, isIssueStatus } from "@legion/contracts/dispatch-tools-constants";

import type { Result } from "../../../web/src/api/paths";
import type { Actor, ArtifactWithTrees, IssueAskRow } from "../../../web/src/api/types";
import {
  type Answer,
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  named,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import type { Issue, World } from "../world";
import { issueAskRow } from "./threads";

export interface IssueState {
  readonly status: IssueStatus;
  readonly closedAt: string | null;
  readonly updatedAt: string;
  readonly lastSeq: number;
  readonly conversationNodes: boolean;
}

type IssueMark = Result<"/api/v1/me/issues/{key}/state", "put">;

const issueStates = new WeakMap<World, Map<string, IssueState>>();
const issueMarks = new WeakMap<World, Map<string, IssueMark>>();

const MAX_INTEGER_COLUMN = 2_147_483_647;

export function scenarioIssue(world: World, key: string): Issue | undefined {
  return (
    world.issues.find((held) => held.key === key) ??
    world.threads.find((thread) => thread.issue.key === key)?.issue
  );
}

function createdAt(world: World, key: string): string {
  const times = world.threads.filter((thread) => thread.issue.key === key).map(({ at }) => at);
  return times.sort((left, right) => Date.parse(left) - Date.parse(right))[0] ?? world.at;
}

function heldIssue(world: World, key: string | undefined): Issue {
  const issue = key === undefined ? undefined : scenarioIssue(world, key);
  if (issue === undefined) throw new UnmodelledRequest("issue absent from the fixture");
  return issue;
}

function stateOf(world: World, issue: Issue): IssueState {
  const held = issueStates.get(world)?.get(issue.key);
  if (held !== undefined) return held;
  const status = issue.status ?? "triage";
  return {
    closedAt: status === "done" ? world.at : null,
    conversationNodes: issue.conversationNodes ?? false,
    lastSeq: 0,
    status,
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
  change: { readonly status?: IssueStatus; readonly conversationNodes?: boolean },
  at = new Date().toISOString()
): IssueState {
  const before = issueState(world, key);
  if (before === undefined) throw new UnmodelledRequest("issue absent from the fixture");
  const status = change.status ?? before.status;
  const after = {
    closedAt: status !== "done" ? null : before.status === "done" ? before.closedAt : at,
    conversationNodes: change.conversationNodes ?? before.conversationNodes,
    lastSeq: before.lastSeq + 1,
    status,
    updatedAt: at,
  };
  const states = issueStates.get(world) ?? new Map<string, IssueState>();
  issueStates.set(world, states);
  states.set(key, after);
  return after;
}

export function isIssueClosed(world: World, key: string): boolean {
  return issueState(world, key)?.status === "done";
}

function specOf(world: World, issue: Issue): ArtifactWithTrees | undefined {
  if (issue.spec === undefined) return undefined;
  const createdBy: Actor = { id: world.signedInAs.login, kind: "user", proven: true };
  const created = createdAt(world, issue.key);
  const version = {
    authors: [createdBy],
    created_at: created,
    named: false,
    number: 1,
    size: Buffer.byteLength(issue.spec.text),
    summary: null,
  };
  return {
    approval: { carries_version: null, latest_version: version.number, state: "draft" },
    created_at: created,
    created_by: createdBy,
    id: issue.spec.id,
    issue_key: issue.key,
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: issue.project,
    ref_key: `${issue.key}/spec`,
    session_id: null,
    slug: "spec",
    version_count: 1,
    versions: [version],
  };
}

function tasksOf(text: string | undefined): { done: number; total: number } | null {
  const items = [...(text ?? "").matchAll(/^[ \t]*[-*+][ \t]+\[([ xX])\]/gmu)];
  if (items.length === 0) return null;
  return { done: items.filter((item) => item[1] !== " ").length, total: items.length };
}

function patchAnswer(world: World, issue: Issue, state: IssueState) {
  return {
    advances: [],
    advances_revision: 0,
    assignee: world.signedInAs.login,
    blocked_by: [],
    claim: null,
    closed_at: state.closedAt,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: createdAt(world, issue.key),
    created_by: { id: world.signedInAs.login, kind: "user", proven: true },
    decisions_artifact_id: "",
    due_date: null,
    external_links: [],
    key: issue.key,
    labels: [],
    last_seq: state.lastSeq,
    needs: [],
    number: Number(issue.key.slice(issue.key.lastIndexOf("-") + 1)),
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: issue.spec?.id ?? "",
    priority: null,
    priority_from: null,
    project: issue.project,
    rank: "W",
    rank_revision: 0,
    repo: null,
    resolved_priority: null,
    resolved_repo: null,
    route: null,
    status: state.status,
    title: issue.title,
    updated_at: state.updatedAt,
    verification_artifact_id: "",
  } satisfies Result<"/api/v1/issues/{key}", "patch">;
}

const issueRead: Endpoint = getEndpoint(
  "/api/v1/issues/{key}",
  (world, ask) => {
    if (
      singleQuery(ask, "artifacts") !== "documents" ||
      singleQuery(ask, "versions") !== "latest" ||
      singleQuery(ask, "referenced_by_count") !== "none"
    ) {
      throw new UnmodelledQuery(
        "expected artifacts=documents, versions=latest and referenced_by_count=none"
      );
    }
    const issue = heldIssue(world, named(issueRead, ask).key);
    const state = stateOf(world, issue);
    const spec = specOf(world, issue);
    const comments = world.threads
      .filter((thread) => thread.issue.key === issue.key)
      .reduce((count, thread) => count + thread.replies.length, 0);
    return {
      ...patchAnswer(world, issue, state),
      approval_gate:
        spec?.approval === undefined ? [] : [{ approval: spec.approval, artifact_id: spec.id }],
      artifact_count: spec === undefined ? 0 : 1,
      artifacts: spec === undefined ? [] : [spec],
      blocks: [],
      children: [],
      ...(comments > 0 ? { comment_count: comments } : {}),
      conversation_nodes: state.conversationNodes,
      design_gates: [],
      holder_state: null,
      last_seen: null,
      open_asks: [],
      plan_needed_by: [],
      plan_needs: [],
      progress: { children: null, tasks: tasksOf(issue.spec?.text) },
      referenced_by_count: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
      takeable_at: null,
    };
  },
  ["artifacts", "referenced_by_count", "versions"]
);

function jsonObject(ask: Ask): Record<string, unknown> {
  let input: unknown;
  try {
    input = JSON.parse(ask.body?.toString("utf8") ?? "");
  } catch {
    throw new UnmodelledRequest("expected a JSON body");
  }
  if (typeof input !== "object" || input === null || Array.isArray(input)) {
    throw new UnmodelledRequest("expected a JSON object");
  }
  return input as Record<string, unknown>;
}

function refusal(code: string, error: string, status: number): Answer {
  return answers({ code, error }, status);
}

const issueStatusWrite: Endpoint = {
  answer: (world, ask) => {
    const issue = heldIssue(world, named(issueStatusWrite, ask).key);
    const { status, ...rest } = jsonObject(ask);
    const others = Object.keys(rest).sort();
    if (others.length > 0) {
      throw new UnmodelledRequest(`unmodelled issue field: ${others.join(", ")}`);
    }
    if (typeof status !== "string") throw new UnmodelledRequest("expected status as a string");
    const next = status.trim();
    if (next === "") return refusal("INVALID_ISSUE", "status must not be blank", 400);
    if (!isIssueStatus(next)) {
      return refusal("INVALID_STATUS", "status is not in the Legion lifecycle", 400);
    }
    const state = changeIssueState(world, issue.key, { status: next });
    return answers(patchAnswer(world, issue, state));
  },
  method: "PATCH",
  path: "/api/v1/issues/{key}",
};

function unmarked(): IssueMark {
  return { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };
}

const myState: Endpoint = getEndpoint("/api/v1/me/state", (world) =>
  Object.fromEntries(
    [...(issueMarks.get(world) ?? [])].sort(([left], [right]) => (left < right ? -1 : 1))
  )
);

function optional<T>(
  input: Record<string, unknown>,
  name: string,
  is: (value: unknown) => value is T
): T | undefined {
  const value = input[name];
  if (value === undefined || value === null) return undefined;
  if (!is(value)) throw new UnmodelledRequest(`unmodelled ${name}: ${JSON.stringify(value)}`);
  return value;
}

const isBoolean = (value: unknown): value is boolean => typeof value === "boolean";
const isInteger = (value: unknown): value is number => Number.isSafeInteger(value);
const isStrings = (value: unknown): value is string[] =>
  Array.isArray(value) && value.every((item) => typeof item === "string");

const myIssueMark: Endpoint = {
  answer: (world, ask) => {
    const input = jsonObject(ask);
    if (input.actor !== undefined && input.actor !== null) {
      throw new UnmodelledRequest("unmodelled actor: the fake writes as the signed-in person");
    }
    const pinned = optional(input, "pinned", isBoolean);
    const lastReadSeq = optional(input, "last_read_seq", isInteger);
    const dismissed = optional(input, "dismissed", isStrings);
    const seq = optional(input, "seq", isInteger);
    if (lastReadSeq !== undefined && (lastReadSeq < 0 || lastReadSeq > MAX_INTEGER_COLUMN)) {
      return refusal("INVALID_STATE", `last_read_seq must be from 0 to ${MAX_INTEGER_COLUMN}`, 400);
    }
    const issue = heldIssue(world, named(myIssueMark, ask).key);
    const marks = issueMarks.get(world) ?? new Map<string, IssueMark>();
    const held = marks.get(issue.key) ?? unmarked();
    if (seq !== undefined && seq <= held.seq) {
      return answers(
        { code: "STATE_STALE", error: "user state was updated by another write", state: held },
        409
      );
    }
    const mark: IssueMark = {
      dismissed: dismissed ?? held.dismissed,
      last_read_seq: lastReadSeq ?? held.last_read_seq,
      pinned: pinned ?? held.pinned,
      seq: seq ?? held.seq,
    };
    issueMarks.set(world, marks);
    marks.set(issue.key, mark);
    return answers(mark);
  },
  method: "PUT",
  path: "/api/v1/me/issues/{key}/state",
};

const ASK_STATES = ["all", "answered", "open"];

export function issueAsksRead(
  asksOf: (world: World, key: string) => readonly IssueAskRow[] | undefined
): Endpoint {
  const endpoint: Endpoint = getEndpoint(
    "/api/v1/issues/{key}/asks",
    (world, ask) => {
      const state = singleQuery(ask, "state") ?? "all";
      const document = singleQuery(ask, "document");
      const issueOpen = singleQuery(ask, "include_issue_open");
      if (!ASK_STATES.includes(state)) {
        throw new UnmodelledQuery("expected state=all, state=answered or state=open");
      }
      if (issueOpen !== undefined && (issueOpen !== "1" || document === undefined)) {
        throw new UnmodelledQuery("expected include_issue_open=1 beside document");
      }
      const rows = asksOf(world, named(endpoint, ask).key ?? "");
      if (rows === undefined) throw new UnmodelledRequest("issue absent from the fixture");
      return rows
        .filter(
          (row) =>
            document === undefined ||
            row.artifact_id === document ||
            (issueOpen === "1" && row.state === "open")
        )
        .filter((row) => state === "all" || row.state === state);
    },
    ["document", "include_issue_open", "state"]
  );
  return endpoint;
}

const threadAsks = issueAsksRead((world, key) =>
  scenarioIssue(world, key) === undefined
    ? undefined
    : world.threads
        .filter((thread) => thread.issue.key === key)
        .map((thread) => issueAskRow(thread, world))
);

export const issueEndpoints: readonly Endpoint[] = [
  issueRead,
  issueStatusWrite,
  myState,
  myIssueMark,
  threadAsks,
];
