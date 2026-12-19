/** Inventory entries for `e2e/layout.stub.e2e.ts`: the Conversation of one issue, which holds one
 *  comment of the reader's own, at three widths and through a deep link to that comment.
 *
 *  What an issue with no ask, no handoff and no message reads (`nav-issue-asks`,
 *  `theme-issue-handoffs`, and the other id-free entries) is served from the families that hold
 *  it, which `rows/layout.ts` names. */
import { artifact } from "../builders/artifacts";
import { commentThread, issueComments } from "../builders/comments";
import { issueDetail, issueEvents } from "../builders/issues";
import { projects } from "../builders/projects";
import { defineGetEntry, deriveCommentThreadPage } from "../get-entry";
import { layoutState } from "../states/layout";
import { displayTree, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const SPEC_CREATED = "2026-11-27T19:51:18.791392Z";
const ISSUE_CREATED = "2026-11-27T19:51:18.790485Z";
const COMMENT_CREATED = "2026-11-27T19:51:18.82158Z";
const alice = { kind: "user", id: "alice", proven: true } as const;

/** The spec, as the issue's `artifacts` read it. */
function spec(ids: IdMap) {
  return artifact({
    id: ids.specId,
    issue_key: ids.issueKey,
    ref_key: `${ids.issueKey}/spec`,
    created_by: alice,
    created_at: SPEC_CREATED,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: ISSUE_CREATED,
        size: 26,
      },
    ],
  }).body;
}

/** The reader's one comment, which names no anchor and no reply. */
function comment(ids: IdMap) {
  return {
    id: ids.commentId,
    issue_key: ids.issueKey,
    artifact_id: null,
    author: alice,
    ...textWithTree("body", "layout-comment-body"),
    anchor: null,
    reply_to: null,
    answers: null,
    ask_id: null,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    suggestion: null,
    created_at: COMMENT_CREATED,
    mentions: [],
    deliveries: [],
    reply_block: null,
  };
}

export const layoutProjects = defineGetEntry(layoutState, {
  id: "layout-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-11-27T19:51:18.78279Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/name" },
    { kind: "value", pointer: "/0/open_asks" },
  ],
  minted: ["/0/created_at"],
  path: "/api/v1/projects",
});

export const layoutIssue = defineGetEntry(layoutState, {
  id: "layout-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Review at tablet width",
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: "2026-11-27T19:51:18.820259Z",
      primary_artifact_id: ids.specId,
      last_seq: 2,
      comment_count: 1,
      artifacts: [spec(ids)],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/last_seq" },
    { kind: "value", pointer: "/comment_count" },
    { kind: "value", pointer: "/artifacts/0/id" },
    { kind: "length", pointer: "/open_asks" },
  ],
  minted: ["/created_at", "/updated_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const layoutIssueComments = defineGetEntry(layoutState, {
  id: "layout-issue-comments",
  answer: (ids) => issueComments([comment(ids)]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/body" },
    { kind: "value", pointer: "/0/body_tree" },
    { kind: "value", pointer: "/0/author/id" },
  ],
  minted: ["/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/comments`,
});

/** The Conversation's read of the same issue's comments, as a page of their threads. */
export const layoutIssueCommentsPage = deriveCommentThreadPage(
  layoutState,
  layoutIssueComments,
  "layout-issue-comments-page"
);

/** The comment a deep link names, read on its own with its replies. */
export const layoutComment = defineGetEntry(layoutState, {
  id: "layout-comment",
  answer: (ids) => commentThread({ comment: comment(ids), replies: [] }),
  compare: [
    { kind: "value", pointer: "/comment/id" },
    { kind: "value", pointer: "/comment/issue_key" },
    { kind: "value", pointer: "/comment/body" },
    { kind: "value", pointer: "/comment/body_tree" },
    { kind: "length", pointer: "/replies" },
  ],
  minted: ["/comment/created_at"],
  path: (ids) => `/api/v1/comments/${ids.commentId}`,
});

export const layoutIssueEventsFirst = defineGetEntry(layoutState, {
  id: "layout-issue-events-first",
  answer: (ids) =>
    issueEvents([
      {
        id: 2,
        issue_key: ids.issueKey,
        artifact_id: null,
        project: "CORE",
        seq: 1,
        type: "issue.created",
        actor: alice,
        notify: true,
        created_at: ISSUE_CREATED,
        payload: {
          key: ids.issueKey,
          title: "Review at tablet width",
          status: "triage",
          needs: [],
        },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/issue_key" },
    { kind: "value", pointer: "/0/payload/needs" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/events`,
  query: { after: "0", limit: "1" },
});

export const layoutIssueEventsHead = defineGetEntry(layoutState, {
  id: "layout-issue-events-head",
  answer: (ids) =>
    issueEvents([
      {
        id: 3,
        issue_key: ids.issueKey,
        artifact_id: null,
        project: "CORE",
        seq: 2,
        type: "comment.created",
        actor: alice,
        notify: true,
        created_at: "2026-11-27T19:51:18.820259Z",
        payload: {
          id: ids.commentId,
          body: "Open this review item.",
          issue_key: ids.issueKey,
          author: alice,
          anchor: null,
        },
        trees: { "payload.body": displayTree("layout-comment-body") },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/trees/payload.body" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/events`,
  query: { limit: "1", order: "desc" },
});

export const layoutInventory: readonly InventoryEntry[] = [
  layoutProjects,
  layoutIssue,
  layoutIssueCommentsPage,
  layoutIssueComments,
  layoutComment,
  layoutIssueEventsFirst,
  layoutIssueEventsHead,
];
