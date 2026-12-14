/** Inventory entries for `e2e/hover-preview.stub.e2e.ts`: what the source issue's Conversation,
 *  the project's board and the preview card of the target read in the hover-preview state
 *  (`states/hover-preview.ts`), and the issue read mark the Conversation's dwell sends, which two
 *  rows settle before they read the card.
 *
 *  The shell's reads, the one project and the target's empty asks and comments are the smoke,
 *  layout, theme, polish and strikethrough families'. */

import { agentStates } from "../builders/agents";
import { artifact, artifactBlocks, artifactText, meDocumentRead } from "../builders/artifacts";
import { issueAsks, projectAsksWaitingCount } from "../builders/asks";
import { issueComments } from "../builders/comments";
import {
  issueCoverage,
  issueDetail,
  issueEvents,
  issueHandoffs,
  issueMessages,
  issueReferenceSummary,
  issueSubscribers,
  issueSummary,
  issuesList,
  putMeIssueState,
} from "../builders/issues";
import { references } from "../builders/references";
import { defineGetEntry, deriveCommentThreadPage, deriveGetEntry, READS_ASKS } from "../get-entry";
import { hoverPreviewState } from "../states/hover-preview";
import { displayTree, textWithTree } from "../trees";
import { defineHttpEntry, type IdMap, type InventoryEntry } from "../types";

const alice = { kind: "user", id: "alice", proven: true } as const;
const agent = { kind: "session", id: "e2e-hover-agent" } as const;

const TARGET_CREATED = "2026-12-04T17:56:24.00181Z";
const TARGET_UPDATED = "2026-12-04T17:56:24.033929Z";
const SOURCE_CREATED = "2026-12-04T17:56:24.041918Z";
const SOURCE_UPDATED = "2026-12-04T17:56:24.075665Z";
const COMMENT_CREATED = "2026-12-04T17:56:24.077418Z";

/** An issue's spec as the issue's `artifacts` list carries it. */
function spec(issueKey: string, specId: string, created: string, size: number) {
  return {
    id: specId,
    issue_key: issueKey,
    project: "CORE",
    session_id: null,
    ref_key: `${issueKey}/spec`,
    slug: "spec",
    name: "spec.md",
    kind: "doc" as const,
    primary: true,
    created_by: alice,
    created_at: created,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: created,
        size,
      },
    ],
    approval: { state: "draft" as const, latest_version: 1, carries_version: null },
  };
}

/** The target as the board's issue list carries it: todo, priority 1, labelled `ui`. */
function targetRow(ids: IdMap) {
  return issueSummary({
    key: ids.target,
    title: "Hover target",
    status: "todo",
    priority: 1,
    resolved_priority: 1,
    rank: "U",
    labels: ["ui"],
    created_at: TARGET_CREATED,
    updated_at: TARGET_UPDATED,
    last_seq: 2,
    primary_artifact_id: ids.targetSpecId,
  });
}

/** The source as the board's issue list carries it: a triage issue with one comment. */
function sourceRow(ids: IdMap) {
  return issueSummary({
    key: ids.source,
    title: "Hover source",
    rank: "V",
    created_at: SOURCE_CREATED,
    updated_at: SOURCE_UPDATED,
    last_seq: 2,
    primary_artifact_id: ids.sourceSpecId,
  });
}

/** The times an issue's own read carries, its spec's among them. */
const ISSUE_MINTED = [
  "/created_at",
  "/updated_at",
  "/artifacts/0/created_at",
  "/artifacts/0/versions/0/created_at",
];

/** What the target's preview card and the board's card read: its key, title, status, priority
 *  and labels. */
const TARGET_COMPARE = [
  { kind: "value", pointer: "/key" },
  { kind: "value", pointer: "/title" },
  { kind: "value", pointer: "/status" },
  { kind: "value", pointer: "/needs" },
  { kind: "value", pointer: "/priority" },
  { kind: "value", pointer: "/resolved_priority" },
  { kind: "value", pointer: "/labels" },
  { kind: "value", pointer: "/primary_artifact_id" },
] as const;

export const hoverPreviewIssues = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-issues",
  answer: (ids) => issuesList([sourceRow(ids), targetRow(ids)]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/status" },
    { kind: "value", pointer: "/0/needs" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/1/title" },
    { kind: "value", pointer: "/1/status" },
    { kind: "value", pointer: "/1/needs" },
    { kind: "value", pointer: "/1/priority" },
    { kind: "value", pointer: "/1/labels" },
  ],
  minted: ["/0/created_at", "/0/updated_at", "/1/created_at", "/1/updated_at"],
  path: "/api/v1/issues",
});

export const hoverPreviewProjectIssues = deriveGetEntry(hoverPreviewIssues, {
  id: "hover-preview-project-issues",
  query: { project: "CORE" },
});

/** The source and target are both open issues of CORE. */
export const hoverPreviewProjectOpenIssues = deriveGetEntry(hoverPreviewIssues, {
  id: "hover-preview-project-open-issues",
  query: { project: "CORE", open: "true" },
});

export const hoverPreviewTarget = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-target",
  answer: (ids) =>
    issueDetail({
      key: ids.target,
      title: "Hover target",
      status: "todo",
      priority: 1,
      resolved_priority: 1,
      labels: ["ui"],
      created_by: alice,
      created_at: TARGET_CREATED,
      updated_at: TARGET_UPDATED,
      primary_artifact_id: ids.targetSpecId,
      last_seq: 2,
      artifacts: [spec(ids.target, ids.targetSpecId, TARGET_CREATED, 65)],
      referenced_by_count: 2,
    }),
  compare: [...TARGET_COMPARE, { kind: "value", pointer: "/artifacts/0/id" }],
  minted: ISSUE_MINTED,
  path: (ids) => `/api/v1/issues/${ids.target}`,
});

export const hoverPreviewTargetSummary = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-target-summary",
  answer: (ids) =>
    issueReferenceSummary({
      key: ids.target,
      title: "Hover target",
      status: "todo",
      documents: [
        {
          id: ids.targetSpecId,
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          latest_version: 1,
          primary: true,
        },
      ],
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/documents" },
  ],
  path: (ids) => `/api/v1/issues/${ids.target}/summary`,
});

export const hoverPreviewTargetSpecText = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-target-spec-text",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "hover-preview-target-spec"),
      token: "sha256:5188561ceae034b967eef4e27bc2988ce41d2cc4071d38a4de7d62745490a6e1",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.targetSpecId}/text`,
  headers: READS_ASKS,
});

/** The target's Spec tab, opened when the board row follows the preview's link. */
const hoverPreviewTargetArtifact = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-target-artifact",
  answer: (ids) => artifact(spec(ids.target, ids.targetSpecId, TARGET_CREATED, 65)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/primary" },
    { kind: "value", pointer: "/versions/0/number" },
    { kind: "value", pointer: "/versions/0/size" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.targetSpecId}`,
});

const hoverPreviewTargetArtifactBlocks = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-target-artifact-blocks",
  answer: (ids) =>
    artifactBlocks([
      {
        id: ids.targetSpecBlockId,
        type: "paragraph",
        from: 0,
        to: 64,
        token: "sha256:d0675d6fc6b89cd2496a8db1f5df511f7adbfe9c78bb1ea27e7ad8e0704748f3",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/from" },
    { kind: "value", pointer: "/0/to" },
    { kind: "value", pointer: "/0/references" },
  ],
  minted: ["/0/token"],
  path: (ids) => `/api/v1/artifacts/${ids.targetSpecId}/blocks`,
});

const hoverPreviewTargetDocumentRead = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-target-document-read",
  answer: (ids) =>
    meDocumentRead({
      artifact_id: ids.targetSpecId,
      version: 1,
      read_at: TARGET_UPDATED,
    }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/read_at"],
  path: (ids) => `/api/v1/me/documents/${ids.targetSpecId}/read`,
});

/** The parts of the target's spec, its one paragraph, which the Spec tab reads to mark what
 *  changed since the reader's last read once that read answers a version (`useSpecMarks`). The
 *  board row ends as the tab opens, so whether it sends this read depends on how soon that answer
 *  lands. */
const hoverPreviewTargetSpecParts = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-target-spec-parts",
  answer: (ids) =>
    references({
      node: {
        kind: "artifact",
        id: ids.targetSpecId,
        issue_key: ids.target,
        project: "CORE",
        ref: `dispatch://${ids.target}/spec`,
        made_by: [alice],
        made_at: TARGET_CREATED,
        changed_by: [alice],
        changed_at: TARGET_CREATED,
        parent: { kind: "issue", id: ids.target, ref: `dispatch://${ids.target}` },
        parent_version: null,
      },
      edges: [
        {
          kind: "part_of",
          direction: "in",
          node: {
            kind: "block",
            id: `${ids.target}/spec#${ids.targetSpecBlockId}`,
            block_id: ids.targetSpecBlockId,
            issue_key: ids.target,
            project: "CORE",
            ref: `dispatch://${ids.target}/spec#b-${ids.targetSpecBlockId}`,
            document: `dispatch://${ids.target}/spec`,
            changed_version: 1,
            made_by: [alice],
            made_at: TARGET_CREATED,
            changed_by: [alice],
            changed_at: TARGET_CREATED,
            parent: {
              kind: "artifact",
              id: ids.targetSpecId,
              ref: `dispatch://${ids.target}/spec`,
            },
            parent_version: 1,
          },
          excerpt: {
            block_id: ids.targetSpecBlockId,
            ...textWithTree("text", "hover-preview-target-spec-excerpt"),
          },
          created_at: TARGET_CREATED,
          source_seq: null,
        },
      ],
    }),
  compare: [
    { kind: "value", pointer: "/node/id" },
    { kind: "length", pointer: "/edges" },
    { kind: "value", pointer: "/edges/0/kind" },
    { kind: "value", pointer: "/edges/0/node/block_id" },
    { kind: "value", pointer: "/edges/0/node/changed_version" },
    { kind: "value", pointer: "/edges/0/excerpt/text" },
    { kind: "value", pointer: "/edges/0/excerpt/text_tree" },
  ],
  minted: ["/node/made_at", "/edges/0/created_at"],
  path: "/api/v1/references",
  query: (ids) => ({ kind: "part_of", to: `dispatch://${ids.target}/spec` }),
});

const hoverPreviewTargetCoverage = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-target-coverage",
  answer: (ids) => issueCoverage({ issue: ids.target, spec_artifact_id: ids.targetSpecId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/has_plan" },
    { kind: "value", pointer: "/requirements" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.target}/coverage`,
});

export const hoverPreviewSource = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source",
  answer: (ids) =>
    issueDetail({
      key: ids.source,
      number: 2,
      title: "Hover source",
      rank: "V",
      created_by: alice,
      created_at: SOURCE_CREATED,
      updated_at: SOURCE_UPDATED,
      primary_artifact_id: ids.sourceSpecId,
      last_seq: 2,
      comment_count: 1,
      artifacts: [spec(ids.source, ids.sourceSpecId, SOURCE_CREATED, 0)],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/last_seq" },
    { kind: "value", pointer: "/comment_count" },
    { kind: "value", pointer: "/primary_artifact_id" },
  ],
  minted: ISSUE_MINTED,
  path: (ids) => `/api/v1/issues/${ids.source}`,
});

export const hoverPreviewSourceAsks = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-asks",
  answer: () => issueAsks(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.source}/asks`,
  query: { state: "all" },
});

export const hoverPreviewSourceAskThreads = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-ask-threads",
  answer: () => issueAsks(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.source}/asks`,
  query: { state: "all", thread: "1" },
});

/** The session's comment on the source, whose reference the rows hover. */
export const hoverPreviewSourceComments = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-comments",
  answer: (ids) =>
    issueComments([
      {
        id: ids.commentId,
        issue_key: ids.source,
        artifact_id: null,
        author: agent,
        ...textWithTree("body", "hover-preview-comment-body", { target: ids.target }),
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
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/body" },
    { kind: "value", pointer: "/0/body_tree" },
  ],
  minted: ["/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.source}/comments`,
});

/** The Conversation's read of the same issue's comments, as a page of their threads. */
export const hoverPreviewSourceCommentsPage = deriveCommentThreadPage(
  hoverPreviewState,
  hoverPreviewSourceComments,
  "hover-preview-source-comments-page"
);

export const hoverPreviewSourceEventsFirst = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-events-first",
  answer: (ids) =>
    issueEvents([
      {
        id: 4,
        issue_key: ids.source,
        artifact_id: null,
        project: "CORE",
        seq: 1,
        type: "issue.created",
        actor: alice,
        notify: true,
        created_at: SOURCE_CREATED,
        payload: { key: ids.source, title: "Hover source", status: "triage", needs: [] },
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
  path: (ids) => `/api/v1/issues/${ids.source}/events`,
  query: { after: "0", limit: "1" },
});

export const hoverPreviewSourceEventsHead = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-events-head",
  answer: (ids) =>
    issueEvents([
      {
        id: 5,
        issue_key: ids.source,
        artifact_id: null,
        project: "CORE",
        seq: 2,
        type: "comment.created",
        actor: agent,
        notify: false,
        created_at: SOURCE_UPDATED,
        payload: {
          id: ids.commentId,
          body: `See dispatch://${ids.target} for context.`,
          issue_key: ids.source,
          author: agent,
          anchor: null,
        },
        trees: {
          "payload.body": displayTree("hover-preview-comment-body", { target: ids.target }),
        },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/payload/body" },
    { kind: "value", pointer: "/0/trees/payload.body" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.source}/events`,
  query: { limit: "1", order: "desc" },
});

/** The events after the head, which the Conversation reads once its read mark has moved there. */
export const hoverPreviewSourceEventsAfterHead = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-events-after-head",
  answer: () => issueEvents(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.source}/events`,
  query: { after: "2", limit: "1" },
});

export const hoverPreviewSourceHandoffs = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-handoffs",
  answer: () => issueHandoffs(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.source}/handoffs`,
});

export const hoverPreviewSourceMessages = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-messages",
  answer: () => issueMessages(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.source}/messages`,
});

export const hoverPreviewSourceSubscribers = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-source-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.source}/subscribers`,
});

/** The Conversation's issue read mark after its one-second dwell on the comment, at the source's
 *  head: the mark drops the comment's `New` mark, which two rows wait out. */
export const hoverPreviewSourceReadMark = defineHttpEntry(hoverPreviewState, {
  id: "hover-preview-source-read-mark",
  answer: () => putMeIssueState({ pinned: false, last_read_seq: 2, dismissed: [], seq: 0 }),
  compare: [
    { kind: "value", pointer: "/pinned" },
    { kind: "value", pointer: "/last_read_seq" },
    { kind: "value", pointer: "/seq" },
  ],
  minted: [],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/issues/${ids.source}/state`,
    body: { last_read_seq: 2 },
    principal: { kind: "user", login: "alice" },
  }),
});

/** The comment writer's state, which the Conversation reads: none, as it is not live. */
export const hoverPreviewAgentStates = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: "e2e-hover-agent" },
});

/** The board's Blocked on you count: no ask waits on the reader. */
export const hoverPreviewProjectAsksWaitingCount = defineGetEntry(hoverPreviewState, {
  id: "hover-preview-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

export const hoverPreviewInventory: readonly InventoryEntry[] = [
  hoverPreviewProjectIssues,
  hoverPreviewProjectOpenIssues,
  hoverPreviewIssues,
  hoverPreviewTarget,
  hoverPreviewTargetSummary,
  hoverPreviewTargetSpecText,
  hoverPreviewTargetArtifact,
  hoverPreviewTargetArtifactBlocks,
  hoverPreviewTargetDocumentRead,
  hoverPreviewTargetSpecParts,
  hoverPreviewTargetCoverage,
  hoverPreviewSource,
  hoverPreviewSourceAsks,
  hoverPreviewSourceAskThreads,
  hoverPreviewSourceCommentsPage,
  hoverPreviewSourceComments,
  hoverPreviewSourceEventsFirst,
  hoverPreviewSourceEventsHead,
  hoverPreviewSourceEventsAfterHead,
  hoverPreviewSourceHandoffs,
  hoverPreviewSourceMessages,
  hoverPreviewSourceSubscribers,
  hoverPreviewSourceReadMark,
  hoverPreviewAgentStates,
  hoverPreviewProjectAsksWaitingCount,
];
