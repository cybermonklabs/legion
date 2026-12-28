import { createHash } from "node:crypto";

import { answers, type Endpoint, UnmodelledQuery } from "../endpoint";
import { type Issue, type IssueDocument, issuesOf, openAsks, type World } from "../world";
import { actor, documentApproval, tree } from "./threads";

type Held = Issue & { readonly project: string };

function reader(world: World) {
  return actor({ id: world.signedInAs.login, kind: "user" });
}

function version(world: World, held: IssueDocument) {
  return {
    authors: [reader(world)],
    created_at: world.at,
    named: false,
    number: 1,
    size: Buffer.byteLength(held.text),
    summary: null,
  };
}

function document(world: World, issue: Held, held: IssueDocument) {
  return {
    approval: documentApproval(world, issue.key),
    created_at: world.at,
    created_by: reader(world),
    id: held.id,
    issue_key: issue.key,
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: issue.project,
    ref_key: `${issue.key}/spec`,
    session_id: null,
    slug: "spec",
    versions: [version(world, held)],
  };
}

/** The issue whose document the artifact path names, with that document. */
function holderOf(world: World, path: string) {
  const id = path.split("/")[4];
  for (const issue of issuesOf(world)) {
    if (issue.document !== null && issue.document.id === id) return { held: issue.document, issue };
  }
  return undefined;
}

function comments(world: World, key: string): number {
  const posts = world.posts.filter((post) => post.kind === "comment" && post.issue.key === key);
  const asks = world.threads.filter((thread) => thread.issue.key === key);
  return (
    posts.reduce((count, post) => count + 1 + post.replies.length, 0) +
    asks.reduce((count, thread) => count + thread.replies.length, 0)
  );
}

function detail(world: World, issue: Held) {
  if (openAsks(world).some((thread) => thread.issue.key === issue.key)) {
    throw new UnmodelledQuery(
      `GET /api/v1/issues/${issue.key} models an issue with no open ask, and this one has one`
    );
  }
  const held = issue.document === null ? [] : [document(world, issue, issue.document)];
  return {
    advances: [],
    advances_revision: 0,
    approval_gate: held.map(({ approval, id }) => ({ approval, artifact_id: id })),
    artifacts: held,
    assignee: issue.assignee,
    blocked_by: [],
    blocks: [],
    children: [],
    claim: null,
    closed_at: null,
    comment_count: comments(world, issue.key),
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: world.at,
    created_by: reader(world),
    decisions_artifact_id: "",
    design_gates: [],
    due_date: null,
    external_links: [],
    holder_state: null,
    key: issue.key,
    labels: [],
    last_seen: null,
    last_seq: 0,
    needs: [],
    number: Number(issue.key.split("-").at(-1)),
    open_asks: [],
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: issue.document?.id ?? "",
    priority: null,
    priority_from: null,
    progress: { children: null, tasks: null },
    project: issue.project,
    rank: "a",
    rank_revision: 0,
    referenced_by_count: 0,
    repo: null,
    resolved_priority: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "triage",
    takeable_at: null,
    title: issue.title,
    updated_at: world.at,
    verification_artifact_id: "",
  };
}

/** What a thread's reading pane reads of the issue the thread is on: the issue, its document and
 *  the document's one version. Each issue here is in triage, made by the reader at the world's
 *  time, with nothing linked to it but its threads. */
export const issueEndpoints: readonly Endpoint[] = [
  {
    answer: (world, ask) => {
      const key = ask.path.split("/").at(-1);
      const issue = issuesOf(world).find((held) => held.key === key);
      return issue === undefined
        ? answers({ error: "issue not found" }, 404)
        : answers(detail(world, issue));
    },
    method: "GET",
    path: "/api/v1/issues/{key}",
  },
  {
    answer: (world, ask) => {
      const found = holderOf(world, ask.path);
      return found === undefined
        ? answers({ error: "artifact not found" }, 404)
        : answers(document(world, found.issue, found.held));
    },
    method: "GET",
    path: "/api/v1/artifacts/{id}",
  },
  {
    answer: (world, ask) => {
      const found = holderOf(world, ask.path);
      if (found === undefined || ask.path.split("/")[6] !== "1") {
        return answers({ error: "version not found" }, 404);
      }
      const { text } = found.held;
      return answers({
        ...version(world, found.held),
        markdown: text,
        markdown_tree: tree(text),
        sha256: createHash("sha256").update(text).digest("hex"),
      });
    },
    method: "GET",
    path: "/api/v1/artifacts/{id}/versions/{number}",
  },
];
