import type {
  Actor,
  ArtifactWithTrees,
  CommentEventPayload,
  CommentThreadPage,
  CommentWithTrees,
  IssueDetails,
  IssueEventPayload,
} from "@legion/contracts";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import type { Body, Result } from "../../../web/src/api/paths";
import { keepTodaysConversation } from "../../conversation-option";
import {
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../../fake/endpoint";
import { shellEndpoints } from "../../fake/endpoints/shell";
import type { Project, World } from "../../fake/world";
import { fixtured } from "./fixtured";

interface LayoutInput {
  readonly project: Project;
  readonly issue: {
    readonly number: number;
    readonly title: string;
    readonly spec: { readonly id: string; readonly text: string };
  };
  readonly comment: { readonly id: string; readonly body: string };
}

const issueCreatedSeq = 1;
const commentCreatedSeq = issueCreatedSeq + 1;

function author(world: World) {
  return { id: world.signedInAs.login, kind: "user", proven: true } as const satisfies Actor;
}

function commentPostedAt(world: World): string {
  return new Date(Date.parse(world.at) + 1000).toISOString();
}

function commentRecord(given: LayoutInput, issueKey: string, world: World) {
  const { body, id } = given.comment;
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: author(world),
    body,
    broadcast_id: null,
    created_at: commentPostedAt(world),
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    direct_session_id: null,
    edited_at: null,
    id,
    issue_key: issueKey,
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  } satisfies CommentWithTrees;
}

function commentBodyTree(text: string) {
  return { content: [{ content: [{ text, type: "text" }], type: "paragraph" }], type: "doc" };
}

function readComment(given: LayoutInput, issueKey: string, world: World): CommentWithTrees {
  const comment = commentRecord(given, issueKey, world);
  return {
    ...comment,
    body_tree: commentBodyTree(comment.body),
    question_document: given.issue.spec.id,
  };
}

function specRecord(given: LayoutInput, issueKey: string, world: World) {
  const { id, text } = given.issue.spec;
  const createdBy = author(world);
  const version = {
    authors: [createdBy],
    created_at: world.at,
    named: false,
    number: 1,
    size: Buffer.byteLength(`${text}\n`),
    summary: null,
  };
  return {
    approval: { carries_version: null, latest_version: version.number, state: "draft" },
    created_at: world.at,
    created_by: createdBy,
    id,
    issue_key: issueKey,
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: given.project.key,
    ref_key: `${issueKey}/spec`,
    session_id: null,
    slug: "spec",
    version_count: 1,
    versions: [version],
  } satisfies ArtifactWithTrees;
}

function openedIssue(given: LayoutInput, issueKey: string, world: World) {
  return {
    advances: [],
    advances_revision: 0,
    assignee: world.signedInAs.login,
    blocked_by: [],
    claim: null,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: world.at,
    created_by: author(world),
    decisions_artifact_id: "",
    due_date: null,
    external_links: [],
    key: issueKey,
    labels: [],
    last_seq: issueCreatedSeq,
    needs: [],
    number: given.issue.number,
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: given.issue.spec.id,
    priority: null,
    priority_from: null,
    project: given.project.key,
    rank: "U",
    rank_revision: 0,
    repo: null,
    resolved_priority: null,
    resolved_repo: null,
    route: null,
    status: "triage",
    title: given.issue.title,
    updated_at: world.at,
    verification_artifact_id: "",
  } satisfies IssueEventPayload & Result<"/api/v2/issues/{key}", "get">;
}

function issueRecord(given: LayoutInput, issueKey: string, world: World): IssueDetails {
  const spec = specRecord(given, issueKey, world);
  return {
    ...openedIssue(given, issueKey, world),
    approval_gate: [{ approval: spec.approval, artifact_id: spec.id }],
    artifact_count: 1,
    artifacts: [spec],
    blocks: [],
    children: [],
    comment_count: 1,
    design_gates: [],
    holder_state: null,
    last_seen: null,
    last_seq: commentCreatedSeq,
    open_asks: [],
    progress: { children: null, tasks: null },
    referenced_by_count: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    takeable_at: null,
    updated_at: commentPostedAt(world),
  };
}

type IssueEvent = Result<"/api/v1/issues/{key}/events", "get">[number];

function issueCreated(given: LayoutInput, issueKey: string, world: World): IssueEvent {
  const issue = openedIssue(given, issueKey, world);
  return {
    actor: issue.created_by,
    artifact_id: null,
    created_at: issue.created_at,
    id: issueCreatedSeq + 1,
    issue_key: issueKey,
    notify: true,
    payload: {
      ...issue,
      ancestors: [],
      changed: ["title", "status", "rank", "assignee"],
    } satisfies IssueEventPayload,
    project: issue.project,
    seq: issueCreatedSeq,
    type: "issue.created",
  };
}

function commentCreated(given: LayoutInput, issueKey: string, world: World): IssueEvent {
  const comment = commentRecord(given, issueKey, world);
  return {
    actor: comment.author,
    artifact_id: comment.artifact_id,
    created_at: comment.created_at,
    id: commentCreatedSeq + 1,
    issue_key: issueKey,
    notify: true,
    payload: {
      ...comment,
      artifact_name: "",
      thread_logins: [comment.author.id],
    } satisfies CommentEventPayload,
    project: given.project.key,
    question_document: given.issue.spec.id,
    seq: commentCreatedSeq,
    trees: { "payload.body": commentBodyTree(comment.body) },
    type: "comment.created",
  };
}

function matchesQuery(ask: Ask, values: Record<string, string>): boolean {
  const fields = Object.entries(values);
  return (
    ask.query.size === fields.length && fields.every(([key, value]) => ask.query.get(key) === value)
  );
}

function fixedRead(path: string, body: unknown): Endpoint {
  return { answer: () => answers(body), method: "GET", path };
}

function layoutEndpoints(given: LayoutInput, issueKey: string): Endpoint[] {
  const issuePath = `/api/v1/issues/${encodeURIComponent(issueKey)}`;
  const document = given.issue.spec.id;
  const mark = { last_read_seq: commentCreatedSeq } satisfies Body<
    "/api/v1/me/issues/{key}/state",
    "put"
  >;
  const markBytes = Buffer.from(JSON.stringify(mark));
  const marked = new WeakSet<World>();
  const markedState = {
    dismissed: [],
    last_read_seq: mark.last_read_seq,
    pinned: false,
    seq: 0,
  } satisfies Result<"/api/v1/me/issues/{key}/state", "put">;
  return [
    {
      answer: (world, ask) => {
        const query = { artifacts: "documents", referenced_by_count: "none", versions: "latest" };
        if (!matchesQuery(ask, query)) {
          throw new UnmodelledQuery(
            "expected artifacts=documents, versions=latest and referenced_by_count=none"
          );
        }
        return answers(issueRecord(given, issueKey, world));
      },
      method: "GET",
      path: issuePath,
      queries: ["artifacts", "referenced_by_count", "versions"],
    },
    {
      answer: (world) =>
        answers({
          comment: readComment(given, issueKey, world),
          replies: [],
        } satisfies Result<"/api/v1/comments/{id}", "get">),
      method: "GET",
      path: `/api/v1/comments/${encodeURIComponent(given.comment.id)}`,
    },
    {
      answer: (world, ask) => {
        const page = { limit: String(MAX_THREAD_PAGE_LIMIT), order: "activity" };
        const onIssue = matchesQuery(ask, page);
        if (!onIssue && !matchesQuery(ask, { ...page, artifact: document })) {
          throw new UnmodelledQuery("expected the first activity page for the issue or its spec");
        }
        const comment = readComment(given, issueKey, world);
        return answers({
          before: null,
          remaining: 0,
          threads: onIssue ? [{ comment, last_activity_at: comment.created_at, replies: [] }] : [],
        } satisfies CommentThreadPage);
      },
      method: "GET",
      path: `${issuePath}/comments`,
      queries: ["artifact", "limit", "order"],
    },
    {
      answer: (world, ask) => {
        const page = { limit: "200", offset: "0" };
        if (
          !matchesQuery(ask, { ...page, artifact: document }) &&
          !matchesQuery(ask, { ...page, issue: issueKey, state: "open" })
        ) {
          throw new UnmodelledQuery("expected the spec's asks or the issue's open ones");
        }
        return answers({
          as_of: world.at,
          count: 0,
          items: [],
          limit: 200,
          offset: 0,
          total: 0,
          waiting_on_agent: 0,
          waiting_on_human: 0,
        } satisfies Result<"/api/v2/asks", "get">);
      },
      method: "GET",
      path: "/api/v2/asks",
      queries: ["artifact", "issue", "limit", "offset", "state"],
    },
    {
      answer: () =>
        answers({ items: [], limit: 200, offset: 0, total: 0 } satisfies Result<
          "/api/v2/issues/{key}/asks",
          "get"
        >),
      method: "GET",
      path: `/api/v2/issues/${encodeURIComponent(issueKey)}/asks`,
      queries: ["limit", "offset", "state"],
    },
    {
      answer: () =>
        answers({ items: [], limit: 20, offset: 0, total: 0 } satisfies Result<
          "/api/v2/issues/{key}/ask-threads",
          "get"
        >),
      method: "GET",
      path: `/api/v2/issues/${encodeURIComponent(issueKey)}/ask-threads`,
      queries: ["include", "limit"],
    },
    {
      answer: (world, ask) => {
        if (matchesQuery(ask, { after: "0", limit: "1" })) {
          return answers([issueCreated(given, issueKey, world)]);
        }
        if (matchesQuery(ask, { after: String(commentCreatedSeq), limit: "1" })) {
          return answers([] satisfies IssueEvent[]);
        }
        if (matchesQuery(ask, { limit: "1", order: "desc" })) {
          return answers([commentCreated(given, issueKey, world)]);
        }
        throw new UnmodelledQuery("expected the unread boundary or the newest issue event");
      },
      method: "GET",
      path: `${issuePath}/events`,
      queries: ["after", "limit", "order"],
    },
    fixedRead(`${issuePath}/handoffs`, [] satisfies Result<"/api/v1/issues/{key}/handoffs", "get">),
    fixedRead(`${issuePath}/messages`, [] satisfies Result<"/api/v1/issues/{key}/messages", "get">),
    {
      answer: (world, ask) => {
        if (!matchesQuery(ask, { exclude: "artifacts", include: "check_in" })) {
          throw new UnmodelledQuery("expected the issue's check-in part without artifacts");
        }
        return answers({
          ...openedIssue(given, issueKey, world),
          check_in: null,
        } satisfies Result<"/api/v2/issues/{key}", "get">);
      },
      method: "GET",
      path: `/api/v2/issues/${encodeURIComponent(issueKey)}`,
      queries: ["exclude", "include"],
    },
    {
      answer: () =>
        answers({ items: [], limit: 200, offset: 0, total: 0 } satisfies Result<
          "/api/v2/issues/{key}/subscribers",
          "get"
        >),
      method: "GET",
      path: `/api/v2/issues/${encodeURIComponent(issueKey)}/subscribers`,
      queries: ["limit", "offset", "sort"],
    },
    fixedRead(
      `/api/v1/projects/${encodeURIComponent(given.project.key)}/architecture-sources`,
      [] satisfies Result<"/api/v1/projects/{key}/architecture-sources", "get">
    ),
    getEndpoint("/api/v1/me/state", (world) =>
      marked.has(world) ? { [issueKey]: markedState } : {}
    ),
    {
      answer: (world, ask) => {
        if (ask.body?.equals(markBytes) !== true) {
          throw new UnmodelledRequest("expected only last_read_seq for the newest issue event");
        }
        marked.add(world);
        return answers(markedState);
      },
      method: "PUT",
      path: `/api/v1/me/issues/${encodeURIComponent(issueKey)}/state`,
    },
  ];
}

const layoutShellPaths: Record<string, true> = {
  "/api/v1/credential-requests": true,
  "/api/v1/issues": true,
  "/api/v1/me/agents/state": true,
  "/api/v1/me/replies": true,
  "/api/v1/projects": true,
  "/api/v2/me/inbox": true,
  "/api/v2/priorities": true,
  "/auth/whoami": true,
};

const layoutShellEndpoints = shellEndpoints
  .filter(({ method, path }) => method === "GET" && Object.hasOwn(layoutShellPaths, path))
  .map((endpoint): Endpoint => {
    if (endpoint.path !== "/api/v1/me/replies") return endpoint;
    return {
      ...endpoint,
      answer: (world, ask) => {
        if (!matchesQuery(ask, { kind: "reply,agent", limit: "1" })) {
          throw new UnmodelledQuery("expected kind=reply,agent and limit=1 for the shell count");
        }
        return endpoint.answer(world, ask);
      },
      queries: ["kind", "limit"],
    };
  });

export function layoutFixture(given: LayoutInput) {
  const issue = `${given.project.key}-${given.issue.number}`;
  const test = fixtured([...layoutShellEndpoints, ...layoutEndpoints(given, issue)], {
    projects: [given.project],
  });
  test.beforeEach(({ context, world }) => keepTodaysConversation(context, world.signedInAs.login));
  return { scene: { comment: given.comment.id, issue }, test };
}
