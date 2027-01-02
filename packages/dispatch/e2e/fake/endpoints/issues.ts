import type {
  ArtifactWithTrees,
  IssueAskRow,
  IssueSummary,
  UserStateStaleError,
} from "@legion/contracts";
import { ISSUE_STATUSES, isIssueStatus } from "@legion/contracts/dispatch-tools-constants";
import { fromMarkdown } from "mdast-util-from-markdown";
import { frontmatterFromMarkdown } from "mdast-util-frontmatter";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { frontmatter } from "micromark-extension-frontmatter";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import type { Result } from "../../../web/src/api/paths";
import { compareTimestamps } from "../../../web/src/lib/timestamps";
import {
  type Answer,
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  MAX_INTEGER_COLUMN,
  named,
  refusal,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import {
  appendIssueEvent,
  changeIssueState,
  heldIssue,
  type IssueState,
  issueCreatedAt,
  scenarioIssue,
  signedIn,
  stateOf,
} from "../issue-state";
import { type AskThread, type Issue, issuesOf, type World } from "../world";
import { type FiledRow, folderEndpoints } from "./folders";
import { issueTabReads } from "./issue-tabs";
import { issueThreadReads } from "./issue-threads";
import { askActivityPage, issueAskRow, repliesOf, threadPageProblem } from "./threads";

type IssueMark = Result<"/api/v1/me/issues/{key}/state", "put">;

const issueMarks = new WeakMap<World, Map<string, IssueMark>>();

const CANONICAL_UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;

function byText(left: string, right: string): number {
  return left < right ? -1 : left > right ? 1 : 0;
}

function specOf(world: World, issue: Issue) {
  if (issue.spec === undefined) return undefined;
  const createdBy = signedIn(world);
  const created = issueCreatedAt(world, issue.key);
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

function filedOf(world: World, issue: Issue): ArtifactWithTrees[] {
  const createdBy = signedIn(world);
  return (issue.filed ?? []).map((filed) => ({
    created_at: filed.updatedAt,
    created_by: createdBy,
    id: filed.id,
    issue_key: issue.key,
    kind: filed.kind,
    name: filed.name,
    primary: false,
    project: issue.project,
    ref_key: `${issue.key}/${filed.slug}`,
    session_id: null,
    slug: filed.slug,
    version_count: 1,
    versions: [
      {
        authors: [createdBy],
        created_at: filed.updatedAt,
        named: false,
        number: 1,
        size: filed.size,
        summary: null,
      },
    ],
  }));
}

function listedSpec(world: World, issue: Issue, latest: boolean) {
  const spec = specOf(world, issue);
  const listed = [...(spec === undefined ? [] : [spec]), ...filedOf(world, issue)];
  if (latest) return listed;
  return listed.map(({ version_count: _count, ...withAllVersions }) => withAllVersions);
}

function issueDocuments(world: World, issue: Issue): readonly FiledRow[] {
  return listedSpec(world, issue, true);
}

const ONE_PIXEL_PNG = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGNgaGj4DwAEhAJ/p1Yv7QAAAABJRU5ErkJggg==",
  "base64"
);

const filedImage: Endpoint = {
  answer: (world, ask) => {
    const { id, number } = named(filedImage, ask);
    const held = issuesOf(world)
      .flatMap((issue) => issue.filed ?? [])
      .find((filed) => filed.id === id && filed.kind === "image");
    if (held === undefined || number !== "1") {
      throw new UnmodelledRequest("the fake holds version 1 of its filed images alone");
    }
    return {
      body: new Uint8Array(ONE_PIXEL_PNG),
      headers: {
        "cache-control": "private, max-age=31536000, immutable",
        "content-type": "image/png",
      },
      status: 200,
    };
  },
  method: "GET",
  path: "/api/v2/artifacts/{id}/versions/{number}",
};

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

function sharedFields(world: World, issue: Issue, state: IssueState) {
  return {
    advances: [],
    advances_revision: 0,
    assignee: world.signedInAs.login,
    blocked_by: [],
    claim: null,
    closed_at: state.closedAt,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: issueCreatedAt(world, issue.key),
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
  } satisfies SharedFields;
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

function oldestFirst(left: IssueAskRow, right: IssueAskRow): number {
  return compareTimestamps(left.created_at, right.created_at) || byText(left.id, right.id);
}

function threadsOf(world: World, key: string): AskThread[] {
  return world.threads
    .filter((thread) => thread.issue.key === key)
    .sort((left, right) => compareTimestamps(left.at, right.at) || byText(left.id, right.id));
}

function openAsksOf(world: World, key: string): IssueAskRow[] {
  return threadsOf(world, key)
    .map((thread) => issueAskRow(thread, world))
    .filter((row) => row.state === "open");
}

function statusPlace(status: string): number {
  return (ISSUE_STATUSES as readonly string[]).indexOf(status);
}

function summaryOf(world: World, issue: Issue): IssueSummary {
  return {
    ...sharedFields(world, issue, stateOf(world, issue)),
    ...unrouted,
    open_asks: openAsksOf(world, issue.key).length,
    progress: progressOf(issue),
  };
}

function byStatusThenAge(left: IssueSummary, right: IssueSummary): number {
  return (
    statusPlace(left.status) - statusPlace(right.status) ||
    compareTimestamps(left.created_at, right.created_at) ||
    byText(left.key, right.key)
  );
}

export function pinnedIssues(world: World): IssueSummary[] {
  return [...marksOf(world)]
    .filter(([, mark]) => mark.pinned)
    .map(([key]) => summaryOf(world, heldIssue(world, key)))
    .sort(byStatusThenAge);
}

export function projectIssues(world: World, project: string): IssueSummary[] {
  return issuesOf(world)
    .filter((issue) => issue.project === project)
    .map((issue) => summaryOf(world, issue))
    .sort(byStatusThenAge);
}

const issueReadOptions = [
  ["referenced_by_count", "none"],
  ["artifacts", "documents"],
  ["versions", "latest"],
] as const;

const issueRead: Endpoint = {
  answer: (world, ask) => {
    for (const [name, expected] of issueReadOptions) {
      const values = ask.query.getAll(name);
      if (values.length > 1 || (values.length === 1 && values[0] !== expected)) {
        return refusal("INVALID_QUERY", `${name} must be given once, as ${expected}`, 400);
      }
    }
    const documentsOnly = ask.query.has("artifacts");
    const latest = ask.query.has("versions");
    if (!ask.query.has("referenced_by_count") || documentsOnly !== latest) {
      throw new UnmodelledQuery(
        "expected referenced_by_count=none alone or with artifacts=documents and versions=latest"
      );
    }
    const issue = heldIssue(world, named(issueRead, ask).key);
    const state = stateOf(world, issue);
    const spec = specOf(world, issue);
    const artifacts = listedSpec(world, issue, latest);
    const comments = world.threads
      .filter((thread) => thread.issue.key === issue.key)
      .reduce((count, thread) => count + repliesOf(world, thread).length, 0);
    return answers({
      ...patchAnswer(world, issue, state),
      approval_gate:
        spec === undefined
          ? [{ approval: null, artifact_id: null }]
          : [{ approval: spec.approval, artifact_id: spec.id }],
      ...(documentsOnly ? { artifact_count: artifacts.length } : {}),
      artifacts,
      blocks: [],
      children: [],
      ...(comments > 0 ? { comment_count: comments } : {}),
      conversation_nodes: state.conversationNodes,
      design_gates: [],
      holder_state: null,
      last_seen: null,
      open_asks: openAsksOf(world, issue.key),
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

const issueCheckIn: Endpoint = getEndpoint(
  "/api/v2/issues/{key}",
  (world, ask) => {
    const include = singleQuery(ask, "include");
    if (
      (include !== "check_in" && include !== "check_in_reminders") ||
      singleQuery(ask, "exclude") !== "artifacts"
    ) {
      throw new UnmodelledQuery(
        "expected include=check_in or include=check_in_reminders, and exclude=artifacts"
      );
    }
    const issue = heldIssue(world, named(issueCheckIn, ask).key);
    const part = include === "check_in" ? { check_in: null } : { check_in_reminders: [] };
    return { ...patchAnswer(world, issue, stateOf(world, issue)), ...part };
  },
  ["include", "exclude"]
);

const issueArtifacts: Endpoint = {
  answer: (world, ask) => {
    const includeDeleted = ask.query.getAll("include_deleted");
    const [include] = includeDeleted;
    if (
      includeDeleted.length > 1 ||
      (include !== undefined && include !== "true" && include !== "false")
    ) {
      return refusal("INVALID_QUERY", "include_deleted must be true or false", 400);
    }
    const versions = ask.query.getAll("versions");
    if (versions.length > 1 || (versions.length === 1 && versions[0] !== "latest")) {
      return refusal("INVALID_QUERY", "versions must be given once, as latest", 400);
    }
    const issue = heldIssue(world, named(issueArtifacts, ask).key);
    const artifacts: Result<"/api/v1/issues/{key}/artifacts", "get"> = listedSpec(
      world,
      issue,
      versions.length === 1
    );
    return answers(artifacts);
  },
  method: "GET",
  path: "/api/v1/issues/{key}/artifacts",
  queries: ["include_deleted", "versions"],
};

const issueReferenceCounts: Endpoint = {
  answer: (world, ask) => {
    const versions = ask.query.getAll("versions");
    const [version] = versions;
    if (versions.length > 1) {
      return refusal("INVALID_QUERY", "versions must be given once, as all or latest", 400);
    }
    if (version !== undefined && version !== "" && version !== "all" && version !== "latest") {
      return refusal("INVALID_QUERY", "versions must be all or latest", 400);
    }
    const counts = ask.query.getAll("counts");
    if (counts.length === 0) throw new UnmodelledQuery("expected counts=only");
    if (
      counts.length !== 1 ||
      counts[0] !== "only" ||
      ["direction", "limit", "offset"].some((name) => ask.query.has(name))
    ) {
      return refusal(
        "INVALID_QUERY",
        "counts must be only and cannot be combined with direction, limit or offset",
        400
      );
    }
    heldIssue(world, named(issueReferenceCounts, ask).key);
    const totals: Result<"/api/v1/issues/{key}/references", "get"> = {
      referenced_by_count: 0,
      references_count: 0,
      truncated: false,
    };
    return answers(totals);
  },
  method: "GET",
  path: "/api/v1/issues/{key}/references",
  queries: ["counts", "direction", "limit", "offset", "versions"],
};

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

function writeStatus(world: World, ask: Ask): Answer {
  const input = jsonObject(ask);
  onlyFields(input, ["status"], "issue");
  if (typeof input.status !== "string") throw new UnmodelledRequest("expected status as a string");
  const next = input.status.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
  if (next === "") return refusal("INVALID_ISSUE", "status must not be blank", 400);
  if (!isIssueStatus(next)) {
    return refusal("INVALID_STATUS", "status is not in the Legion lifecycle", 400);
  }
  const issue = heldIssue(world, named(issueStatusWrite, ask).key);
  const before = stateOf(world, issue);
  const wasClosed = before.status === "done";
  if (wasClosed && next === "done") return refusal("ISSUE_CLOSED", "issue is closed", 409);
  const closing = next === "done";
  const asks =
    closing === wasClosed
      ? []
      : threadsOf(world, issue.key).filter((thread) => thread.answer === null);
  const at = new Date().toISOString();
  const after = changeIssueState(world, issue.key, { status: next }, at, asks.length + 1);
  const written = patchAnswer(world, issue, after);
  const actor = signedIn(world);
  const event = {
    actor,
    artifact_id: null,
    created_at: at,
    issue_key: issue.key,
    notify: true,
    project: issue.project,
  };
  for (const [index, thread] of asks.entries()) {
    appendIssueEvent(world, {
      ...event,
      payload: issueAskRow(thread, world),
      seq: before.lastSeq + index + 1,
      type: closing ? "ask.resolved" : "ask.opened",
    });
  }
  const changed = [
    ...(before.status === next ? [] : ["status"]),
    ...(closing === wasClosed ? [] : ["closed_at"]),
  ];
  appendIssueEvent(world, {
    ...event,
    payload: {
      ...written,
      changed,
      ...(closing
        ? { close: { actor, disposition: "ordinary", request_id: null }, closed_by_person: true }
        : {}),
    },
    seq: after.lastSeq,
    type: closing ? "issue.closed" : "issue.updated",
  });
  return answers(written);
}

const issueStatusWrite: Endpoint = {
  answer: writeStatus,
  method: "PATCH",
  path: "/api/v1/issues/{key}",
};

function marksOf(world: World): Map<string, IssueMark> {
  const marks = issueMarks.get(world) ?? new Map<string, IssueMark>();
  issueMarks.set(world, marks);
  return marks;
}

const myState: Endpoint = getEndpoint("/api/v1/me/state", (world) =>
  Object.fromEntries([...marksOf(world)].sort(([left], [right]) => byText(left, right)))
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

function refuseDecimalTokens(ask: Ask): void {
  const outsideStrings = (ask.body?.toString("utf8") ?? "").replace(/"(?:[^"\\]|\\.)*"/gsu, '""');
  if (/[0-9][.eE]/u.test(outsideStrings)) {
    throw new UnmodelledRequest("unmodelled number: Dispatch reads only integer tokens here");
  }
}

const myIssueMark: Endpoint = {
  answer: (world, ask) => {
    const input = jsonObject(ask);
    refuseDecimalTokens(ask);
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
  asksOf: (world: World, key: string, includeThread: boolean) => readonly IssueAskRow[] | undefined
): Endpoint {
  const endpoint: Endpoint = {
    answer: (world, ask) => {
      const state = ask.query.get("state") || "all";
      if (!ASK_STATES.includes(state)) {
        return refusal("INVALID_ASK_STATE", "state must be all, open, or answered", 400);
      }
      const threads = ask.query.getAll("thread");
      const includeThread = threads[0] === "1";
      if (threads.length > 1 || (threads[0] && !includeThread)) {
        return refusal("INVALID_ASK_THREAD", "thread must be 1 or absent", 400);
      }
      const pageProblem = threadPageProblem(ask.query);
      if (pageProblem !== undefined) return refusal("INVALID_QUERY", pageProblem, 400);
      const activity = ask.query.has("order");
      const documents = ask.query.getAll("document");
      const [document] = documents;
      if (
        documents.length > 1 ||
        (document !== undefined && (!CANONICAL_UUID.test(document) || activity))
      ) {
        return refusal(
          "INVALID_QUERY",
          "document must be one full document ID without thread pagination",
          400
        );
      }
      const issueOpen = ask.query.getAll("include_issue_open");
      const withOpen = issueOpen.length > 0;
      if (
        withOpen &&
        (issueOpen.length !== 1 ||
          issueOpen[0] !== "1" ||
          document === undefined ||
          state !== "all")
      ) {
        return refusal(
          "INVALID_QUERY",
          "include_issue_open=1 requires document and state=all",
          400
        );
      }
      const key = named(endpoint, ask).key ?? "";
      const rows = asksOf(world, key, includeThread || activity);
      if (rows === undefined) throw new UnmodelledRequest("issue absent from the fixture");
      if ((includeThread || activity) && rows.some((row) => row.thread == null)) {
        throw new UnmodelledRequest("the fixture does not model ask threads for this issue");
      }
      const held =
        document === undefined ||
        issuesOf(world).find((issue) => issue.key === key)?.spec?.id === document;
      const selected = rows
        .filter(
          (row) =>
            document === undefined ||
            (held && (row.artifact_id === document || (withOpen && row.state === "open")))
        )
        .filter((row) => state === "all" || row.state === state);
      if (activity) return answers(askActivityPage(selected, ask.query, includeThread));
      return answers(
        selected.sort(oldestFirst) satisfies Result<"/api/v1/issues/{key}/asks", "get">
      );
    },
    method: "GET",
    path: "/api/v1/issues/{key}/asks",
    queries: [
      "author",
      "before",
      "document",
      "include_issue_open",
      "limit",
      "order",
      "state",
      "thread",
    ],
  };
  return endpoint;
}

const threadAsks = issueAsksRead((world, key, includeThread) => {
  const issue = scenarioIssue(world, key);
  if (issue === undefined) return undefined;
  if (includeThread && stateOf(world, issue).conversationNodes) {
    throw new UnmodelledRequest("the fixture does not model ask threads for this issue");
  }
  return world.threads
    .filter((thread) => thread.issue.key === key)
    .map((thread) => issueAskRow(thread, world, includeThread));
});

const issueSubscribers: Endpoint = getEndpoint(
  "/api/v2/issues/{key}/subscribers",
  (world, ask) => {
    heldIssue(world, named(issueSubscribers, ask).key);
    return { items: [], limit: 200, offset: 0, total: 0 };
  },
  ["limit", "offset", "sort"]
);

export const issueEndpoints: readonly Endpoint[] = [
  issueRead,
  issueCheckIn,
  issueArtifacts,
  issueReferenceCounts,
  ...folderEndpoints(issueDocuments),
  filedImage,
  issueStatusWrite,
  myState,
  myIssueMark,
  threadAsks,
  issueSubscribers,
  ...issueThreadReads,
  ...issueTabReads(specOf),
];

type ListedIssue = NonNullable<Result<"/api/v2/issues", "get">["items"]>[number];

function listedIssue(summary: IssueSummary): ListedIssue {
  const { status } = summary;
  if (!isIssueStatus(status)) throw new Error(`${summary.key} holds no issue status: ${status}`);
  return {
    ...summary,
    eligible: false,
    last_event_id: summary.last_seq,
    status,
    unmet_blockers: [],
  };
}

export const projectListEndpoints: readonly Endpoint[] = [
  getEndpoint(
    "/api/v2/issues",
    (world, ask) => {
      const project = singleQuery(ask, "project");
      const status = singleQuery(ask, "status");
      if (project === undefined || status === undefined) {
        throw new UnmodelledQuery("expected project=<key> with status=<status>");
      }
      const limit = Number(singleQuery(ask, "limit") ?? 50);
      const offset = Number(singleQuery(ask, "offset") ?? 0);
      const rows = projectIssues(world, project).filter((issue) => issue.status === status);
      return {
        items: rows.slice(offset, offset + limit).map(listedIssue),
        limit,
        next: null,
        offset,
        total: rows.length,
      };
    },
    ["limit", "offset", "project", "status"]
  ),
  getEndpoint("/api/v1/projects/{key}/asks/waiting-count", () => ({ count: 0 })),
];
