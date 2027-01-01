import type { ErrorBody, UserStateStaleError } from "@legion/contracts";
import { type IssueStatus, isIssueStatus } from "@legion/contracts/dispatch-tools-constants";
import { fromMarkdown } from "mdast-util-from-markdown";
import { frontmatterFromMarkdown } from "mdast-util-frontmatter";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { frontmatter } from "micromark-extension-frontmatter";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import type { Result } from "../../../web/src/api/paths";
import type {
  Actor,
  ArtifactWithTrees,
  IssueAskRow,
  IssueSummary,
} from "../../../web/src/api/types";
import { compareTimestamps } from "../../../web/src/lib/timestamps";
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
import { type Issue, issuesOf, type World } from "../world";
import { issueTabReads } from "./issue-tabs";
import { issueAskRow } from "./threads";

type IssueLifecycle =
  | { readonly status: "done"; readonly closedAt: string }
  | { readonly status: Exclude<IssueStatus, "done">; readonly closedAt: null };

export type IssueState = IssueLifecycle & {
  readonly updatedAt: string;
  readonly lastSeq: number;
  readonly conversationNodes: boolean;
};

export type IssueStateChange = Partial<Pick<IssueState, "status" | "conversationNodes">>;

type IssueMark = Result<"/api/v1/me/issues/{key}/state", "put">;

const issueStates = new WeakMap<World, Map<string, IssueState>>();
const issueMarks = new WeakMap<World, Map<string, IssueMark>>();

const MAX_INTEGER_COLUMN = 2_147_483_647;

export function scenarioIssue(world: World, key: string): Issue | undefined {
  return issuesOf(world).find((held) => held.key === key);
}

function createdAt(world: World, key: string): string {
  const times = world.threads.filter((thread) => thread.issue.key === key).map(({ at }) => at);
  return times.sort((left, right) => Date.parse(left) - Date.parse(right))[0] ?? world.at;
}

function heldIssue(world: World, key: string): Issue {
  const issue = scenarioIssue(world, key);
  if (issue === undefined) throw new UnmodelledRequest("issue absent from the fixture");
  return issue;
}

function signedIn(world: World): Actor {
  return { id: world.signedInAs.login, kind: "user", proven: true };
}

function lifecycle(status: IssueStatus, closedAt: string): IssueLifecycle {
  return status === "done" ? { closedAt, status } : { closedAt: null, status };
}

function stateOf(world: World, issue: Issue): IssueState {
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
  at = new Date().toISOString()
): IssueState {
  const before = stateOf(world, heldIssue(world, key));
  const after: IssueState = {
    ...lifecycle(change.status ?? before.status, before.closedAt ?? at),
    conversationNodes: change.conversationNodes ?? before.conversationNodes,
    lastSeq: before.lastSeq + 1,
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

function specOf(world: World, issue: Issue) {
  if (issue.spec === undefined) return undefined;
  const createdBy = signedIn(world);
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
  } satisfies ArtifactWithTrees;
}

function tasksOf(text: string | undefined): { done: number; total: number } | null {
  if (text === undefined || !/\[[ xX\t]\]/u.test(text)) return null;
  type Node = { type: string; checked?: boolean | null; children?: readonly Node[] };
  const root = fromMarkdown(text, {
    extensions: [frontmatter(["yaml"]), gfmTaskListItem()],
    mdastExtensions: [frontmatterFromMarkdown(["yaml"]), gfmTaskListItemFromMarkdown()],
  });
  const nodes: Node[] = [root];
  let total = 0;
  let done = 0;
  for (let node = nodes.pop(); node !== undefined; node = nodes.pop()) {
    if (node.type === "listItem" && typeof node.checked === "boolean" && node.children?.length) {
      total += 1;
      if (node.checked) done += 1;
    }
    for (const child of node.children ?? []) nodes.push(child);
  }
  return total === 0 ? null : { done, total };
}

const unrouted = { route_holder: null, route_status: null, route_status_reason: null } as const;

type SharedFields = Omit<IssueSummary, "open_asks" | "progress" | keyof typeof unrouted>;

function sharedFields(world: World, issue: Issue, state: IssueState): SharedFields {
  return {
    advances: [],
    advances_revision: 0,
    assignee: world.signedInAs.login,
    blocked_by: [],
    claim: null,
    closed_at: state.closedAt,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: createdAt(world, issue.key),
    created_by: signedIn(world),
    due_date: null,
    key: issue.key,
    labels: [],
    last_seq: state.lastSeq,
    needs: [],
    parent: null,
    primary_artifact_id: issue.spec?.id ?? "",
    priority: null,
    priority_from: null,
    rank: "W",
    rank_revision: 0,
    repo: null,
    resolved_priority: null,
    resolved_repo: null,
    route: null,
    status: state.status,
    title: issue.title,
    updated_at: state.updatedAt,
  };
}

function patchAnswer(world: World, issue: Issue, state: IssueState) {
  return {
    ...sharedFields(world, issue, state),
    decisions_artifact_id: "",
    external_links: [],
    number: Number(issue.key.slice(issue.key.lastIndexOf("-") + 1)),
    plan_artifact_id: "",
    project: issue.project,
    verification_artifact_id: "",
  } satisfies Result<"/api/v1/issues/{key}", "patch">;
}

function progressOf(issue: Issue) {
  return { children: null, tasks: tasksOf(issue.spec?.text) };
}

export function pinnedIssues(world: World): IssueSummary[] {
  const marks = marksOf(world);
  const seeds = world.pinnedIssues.filter(({ key }) => marks.get(key)?.pinned !== false);
  const pinned = [...marks]
    .filter(([key, { pinned }]) => pinned && !seeds.some((seed) => seed.key === key))
    .sort(([left], [right]) => (left < right ? -1 : 1))
    .map(([key]): IssueSummary => {
      const issue = heldIssue(world, key);
      return {
        ...sharedFields(world, issue, stateOf(world, issue)),
        ...unrouted,
        open_asks: 0,
        progress: progressOf(issue),
      };
    });
  return [...seeds, ...pinned];
}

const issueReadOptions = [
  ["referenced_by_count", "none"],
  ["artifacts", "documents"],
  ["versions", "latest"],
] as const;

const issueRead: Endpoint = {
  answer: (world, ask) => {
    let missing = false;
    for (const [name, expected] of issueReadOptions) {
      const values = ask.query.getAll(name);
      if (values.length === 0) {
        missing = true;
      } else if (values.length !== 1 || values[0] !== expected) {
        return refusal("INVALID_QUERY", `${name} must be given once, as ${expected}`, 400);
      }
    }
    if (missing) {
      throw new UnmodelledQuery(
        "expected artifacts=documents, versions=latest and referenced_by_count=none"
      );
    }
    const issue = heldIssue(world, named(issueRead, ask).key);
    const state = stateOf(world, issue);
    const spec = specOf(world, issue);
    const artifacts = spec === undefined ? [] : [spec];
    const comments = world.threads
      .filter((thread) => thread.issue.key === issue.key)
      .reduce((count, thread) => count + thread.replies.length, 0);
    return answers({
      ...patchAnswer(world, issue, state),
      approval_gate:
        spec === undefined
          ? [{ approval: null, artifact_id: null }]
          : [{ approval: spec.approval, artifact_id: spec.id }],
      artifact_count: artifacts.length,
      artifacts,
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
      progress: progressOf(issue),
      referenced_by_count: null,
      ...unrouted,
      takeable_at: null,
    } satisfies Result<"/api/v1/issues/{key}", "get">);
  },
  method: "GET",
  path: "/api/v1/issues/{key}",
  queries: issueReadOptions.map(([name]) => name),
};

function refusal(code: string, error: string, status: number): Answer {
  return answers({ code, error } satisfies ErrorBody, status);
}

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
  return Object.fromEntries(Object.entries(input));
}

function onlyFields(input: Record<string, unknown>, known: readonly string[], what: string): void {
  const others = Object.keys(input)
    .filter((name) => !known.includes(name))
    .sort();
  if (others.length > 0)
    throw new UnmodelledRequest(`unmodelled ${what} field: ${others.join(", ")}`);
}

const issueStatusWrite: Endpoint = {
  answer: (world, ask) => {
    const input = jsonObject(ask);
    onlyFields(input, ["status"], "issue");
    if (typeof input.status !== "string")
      throw new UnmodelledRequest("expected status as a string");
    const next = input.status.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
    if (next === "") return refusal("INVALID_ISSUE", "status must not be blank", 400);
    if (!isIssueStatus(next)) {
      return refusal("INVALID_STATUS", "status is not in the Legion lifecycle", 400);
    }
    const issue = heldIssue(world, named(issueStatusWrite, ask).key);
    if (stateOf(world, issue).status === "done" && next === "done") {
      return refusal("ISSUE_CLOSED", "issue is closed", 409);
    }
    return answers(patchAnswer(world, issue, changeIssueState(world, issue.key, { status: next })));
  },
  method: "PATCH",
  path: "/api/v1/issues/{key}",
};

function marksOf(world: World): Map<string, IssueMark> {
  const marks = issueMarks.get(world) ?? new Map<string, IssueMark>();
  issueMarks.set(world, marks);
  return marks;
}

const myState: Endpoint = getEndpoint("/api/v1/me/state", (world) =>
  Object.fromEntries([...marksOf(world)].sort(([left], [right]) => (left < right ? -1 : 1)))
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
    onlyFields(input, ["actor", "dismissed", "last_read_seq", "pinned", "seq"], "mark");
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
    const marks = marksOf(world);
    const held = marks.get(issue.key) ?? { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };
    if (seq !== undefined && seq <= held.seq) {
      return answers(
        {
          code: "STATE_STALE",
          error: "user state was updated by another write",
          state: held,
        } satisfies UserStateStaleError,
        409
      );
    }
    const mark: IssueMark = {
      dismissed: dismissed ?? held.dismissed,
      last_read_seq: lastReadSeq ?? held.last_read_seq,
      pinned: pinned ?? held.pinned,
      seq: seq ?? held.seq,
    };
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

const issueSubscribers: Endpoint = getEndpoint("/api/v1/issues/{key}/subscribers", (world, ask) => {
  heldIssue(world, named(issueSubscribers, ask).key);
  return [];
});

const MAX_EVENT_PAGE = 200;
const MAX_THREAD_PAGE = 100;
const WHOLE_UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/iu;

function digitsQuery(ask: Ask, name: string): number | undefined {
  const value = singleQuery(ask, name);
  if (value === undefined) return undefined;
  if (!/^[0-9]*$/u.test(value)) throw new UnmodelledQuery(`expected ${name} as digits`);
  return value === "" ? 0 : Number(value);
}

const issueEvents: Endpoint = {
  answer: (world, ask) => {
    heldIssue(world, named(issueEvents, ask).key);
    const position = `must be an integer from 0 to ${MAX_INTEGER_COLUMN}`;
    if (ask.query.has("before") && singleQuery(ask, "before") === "") {
      return refusal("INVALID_QUERY", `before ${position}`, 400);
    }
    for (const name of ["after", "before"]) {
      if ((digitsQuery(ask, name) ?? 0) > MAX_INTEGER_COLUMN) {
        return refusal("INVALID_QUERY", `${name} ${position}`, 400);
      }
    }
    const order = singleQuery(ask, "order") ?? "";
    if (!["", "asc", "desc"].includes(order)) {
      if (order.trim() !== order) throw new UnmodelledQuery("expected order without spaces");
      return refusal("INVALID_QUERY", "order must be asc or desc", 400);
    }
    const limit = singleQuery(ask, "limit") ?? "";
    if (limit.startsWith("+")) throw new UnmodelledQuery("expected limit as digits");
    const inRange =
      /^[0-9]+$/u.test(limit) && Number(limit) >= 1 && Number(limit) <= MAX_EVENT_PAGE;
    if (limit.trim() !== "" && !inRange) {
      return refusal("INVALID_QUERY", `limit must be between 1 and ${MAX_EVENT_PAGE}`, 400);
    }
    if (ask.query.has("after") && (ask.query.has("before") || order === "desc")) {
      return refusal("INVALID_QUERY", "after cannot be combined with before or order=desc", 400);
    }
    return answers([] satisfies Result<"/api/v1/issues/{key}/events", "get">);
  },
  method: "GET",
  path: "/api/v1/issues/{key}/events",
  queries: ["after", "before", "limit", "order"],
};

const issueMessages: Endpoint = getEndpoint(
  "/api/v1/issues/{key}/messages",
  (world, ask) => {
    heldIssue(world, named(issueMessages, ask).key);
    if (ask.query.size === 0) return [];
    const limit = singleQuery(ask, "limit");
    const person = singleQuery(ask, "person");
    if (
      singleQuery(ask, "order") !== "activity" ||
      (person !== undefined && person !== "in" && person !== "none") ||
      (limit !== undefined &&
        (!/^[0-9]+$/u.test(limit) || Number(limit) < 1 || Number(limit) > MAX_THREAD_PAGE))
    ) {
      throw new UnmodelledQuery(
        `expected order=activity, with person=in or person=none and a limit from 1 to ${MAX_THREAD_PAGE}`
      );
    }
    return { before: null, remaining: 0, threads: [] };
  },
  ["limit", "order", "person"]
);

const issueMessage: Endpoint = {
  answer: (world, ask) => {
    const { id, key } = named(issueMessage, ask);
    heldIssue(world, key);
    if (!WHOLE_UUID.test(id ?? "")) throw new UnmodelledRequest("expected a whole uuid");
    return refusal("NOT_FOUND", "not found", 404);
  },
  method: "GET",
  path: "/api/v1/issues/{key}/messages/{id}",
};

const handoff: Endpoint = {
  answer: (_world, ask) => {
    const { id = "" } = named(handoff, ask);
    if (WHOLE_UUID.test(id)) return refusal("HANDOFF_NOT_FOUND", `handoff ${id} not found`, 404);
    if (/^[0-9a-z-]*$/iu.test(id) && !/^[0-9a-f]{32}$/iu.test(id)) {
      return refusal("HANDOFF_ID_INPUT", "handoff id must be a full uuid", 400);
    }
    throw new UnmodelledRequest("expected a handoff id in the canonical uuid form");
  },
  method: "GET",
  path: "/api/v1/handoffs/{id}",
};

export const issueEndpoints: readonly Endpoint[] = [
  issueRead,
  issueStatusWrite,
  myState,
  myIssueMark,
  threadAsks,
  issueSubscribers,
  issueEvents,
  issueMessages,
  issueMessage,
  handoff,
  ...issueTabReads(specOf),
];
