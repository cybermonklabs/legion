/** Inventory entries for `e2e/theme.stub.e2e.ts`: what the Inbox, an issue's spec and its
 *  Conversation read, in the theme state (`states/theme.ts`), where the reader already holds the
 *  spec's read mark and the issue's read mark.
 *
 *  A few entries answer a request that names no id of the state (`theme-architecture-sources`, the
 *  empty lists of an issue's handoffs, messages and subscribers), so a row of another state whose
 *  issue is `CORE-1` of a project `CORE` is served them too. */
import { agentStates } from "../builders/agents";
import { artifact, artifactBlocks, artifactText, meDocumentRead } from "../builders/artifacts";
import { asksWaitingCount, askThread, issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { inbox } from "../builders/inbox";
import {
  askDecisionEntry,
  issueCoverage,
  issueDecisions,
  issueDetail,
  issueEvents,
  issueHandoffs,
  issueMessages,
  issueSubscribers,
  meState,
} from "../builders/issues";
import { architectureSources, projects } from "../builders/projects";
import { references } from "../builders/references";
import { defineGetEntry, deriveCommentThreadPage, READS_ASKS } from "../get-entry";
import { deriveReferenceReads } from "../reference-reads";
import { themeState } from "../states/theme";
import { displayText, displayTree, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const SPEC_CREATED = "2026-11-27T19:52:46.945826Z";
const ISSUE_CREATED = "2026-11-27T19:52:46.945258Z";
const ASK_CREATED = "2026-11-27T19:52:46.967698Z";
const alice = { kind: "user", id: "alice", proven: true } as const;
const session = { kind: "session", id: "e2e-theme" } as const;

/** The spec as `GET /api/v1/artifacts/{id}` and the issue's `artifacts` read it. */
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
        size: 25,
      },
    ],
  }).body;
}

/** The anchor the ask and the margin note hold on the spec's first paragraph. */
function anchor(ids: IdMap, markId: string) {
  return {
    artifact_id: ids.specId,
    block_id: ids.specBlockId,
    mark_id: markId,
    version: 1,
    quote: "Decide",
    orphaned: false,
  };
}

/** The ask, as the issue's ask reads and the issue's `open_asks` carry it. */
function askRow(ids: IdMap) {
  return {
    id: ids.askId,
    issue_key: ids.issueKey,
    artifact_id: null,
    block_id: null,
    anchor_artifact: { project: "CORE", slug: "spec", name: "spec.md", primary: true },
    author: session,
    kind: "question" as const,
    ...textWithTree("question", "theme-ask-question"),
    multiple: false,
    urgency: "med" as const,
    anchor: anchor(ids, ids.askId),
    state: "open" as const,
    opened_event_id: 3,
    created_at: ASK_CREATED,
    referenced_by_count: 0,
    revision: 1,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: "human" as const,
    waiting_on_person: "alice",
    options: [],
    answer: null,
    last_reply: null,
  };
}

const askThreadParts = {
  replies: [],
  edits: [],
  answers: [],
  followers: [{ session_id: "e2e-theme", since: ASK_CREATED }],
  claimant: null,
  route: null,
  route_status: null,
  route_holder: null,
  route_status_reason: null,
};

/** The two comments of the Conversation: one unanchored, with a link, and one on the spec. */
function comments(ids: IdMap) {
  return [
    {
      id: ids.commentId,
      issue_key: ids.issueKey,
      artifact_id: null,
      author: session,
      ...textWithTree("body", "theme-comment-body"),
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
      created_at: "2026-11-27T19:52:46.995063Z",
      mentions: [],
      deliveries: [],
      reply_block: null,
    },
    {
      id: ids.noteId,
      issue_key: ids.issueKey,
      artifact_id: null,
      author: session,
      ...textWithTree("body", "theme-note-body"),
      anchor: anchor(ids, ids.noteId),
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
      created_at: "2026-11-27T19:52:47.012575Z",
      mentions: [],
      deliveries: [],
      reply_block: null,
    },
  ];
}

export const themeProjects = defineGetEntry(themeState, {
  id: "theme-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 1,
        gated_steps: [],
        proven_sessions: false,
        created_at: ISSUE_CREATED,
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

export const themeInbox = defineGetEntry(themeState, {
  id: "theme-inbox",
  answer: (ids) =>
    inbox([
      {
        ...askRow(ids),
        issue: { key: ids.issueKey, title: "Roll out the new pipeline", assignee: "alice" },
        priority: null,
        resolved_priority: null,
        priority_from: null,
        snoozed_until: null,
        thread: askThreadParts,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/issue_key" },
    { kind: "value", pointer: "/0/question" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "value", pointer: "/0/anchor/block_id" },
    { kind: "value", pointer: "/0/issue/title" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id"],
  path: "/api/v1/inbox",
});

export const themeMeState = defineGetEntry(themeState, {
  id: "theme-me-state",
  answer: (ids) =>
    meState({
      [ids.issueKey]: {
        pinned: false,
        last_read_seq: Number(ids.headSeq),
        dismissed: [],
        seq: 0,
      },
    }),
  compare: [
    { kind: "value", pointer: "/CORE-1/last_read_seq" },
    { kind: "value", pointer: "/CORE-1/pinned" },
  ],
  path: "/api/v1/me/state",
});

export const themeDocumentRead = defineGetEntry(themeState, {
  id: "theme-document-read",
  answer: (ids) =>
    meDocumentRead({
      artifact_id: ids.specId,
      version: 1,
      read_at: "2026-11-27T19:52:49.719171Z",
    }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/read_at"],
  path: (ids) => `/api/v1/me/documents/${ids.specId}/read`,
});

export const themeArtifact = defineGetEntry(themeState, {
  id: "theme-artifact",
  answer: (ids) => artifact(spec(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/primary" },
    { kind: "value", pointer: "/versions/0/number" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.specId}`,
});

export const themeArtifactBlocks = defineGetEntry(themeState, {
  id: "theme-artifact-blocks",
  answer: (ids) =>
    artifactBlocks([
      {
        id: ids.specBlockId,
        type: "paragraph",
        from: 0,
        to: 24,
        token: "sha256:3f76747ceaceca2af61fb3c40db8c326d5f2a3369248b6104b05f0f0f4fe8140",
        references: { comments: 1, asks: 1 },
        embedding: "none",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/references" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.specId}/blocks`,
});

export const themeArtifactText = defineGetEntry(themeState, {
  id: "theme-artifact-text",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "theme-spec"),
      token: "sha256:1a0b5b941e2dba82371bfc015787c19a5d2e0f95bb2a6631af5395f6b58ddfc7",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.specId}/text`,
  headers: READS_ASKS,
});

export const themeAsk = defineGetEntry(themeState, {
  id: "theme-ask",
  answer: (ids) => {
    const { last_reply: _lastReply, ...ask } = askRow(ids);
    return askThread({
      ask: {
        ...ask,
        anchor_block: {
          id: ids.specBlockId,
          type: "paragraph",
          path: [{ type: "paragraph", id: ids.specBlockId, index: 0 }],
        },
      },
      ...askThreadParts,
    });
  },
  compare: [
    { kind: "value", pointer: "/ask/id" },
    { kind: "value", pointer: "/ask/question" },
    { kind: "value", pointer: "/ask/question_tree" },
    { kind: "value", pointer: "/ask/state" },
  ],
  minted: ["/ask/created_at", "/ask/opened_event_id"],
  path: (ids) => `/api/v1/asks/${ids.askId}`,
});

export const themeIssue = defineGetEntry(themeState, {
  id: "theme-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Roll out the new pipeline",
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: "2026-11-27T19:52:47.004203Z",
      primary_artifact_id: ids.specId,
      last_seq: Number(ids.headSeq),
      comment_count: 2,
      artifacts: [spec(ids)],
      open_asks: [askRow(ids)],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/last_seq" },
    { kind: "length", pointer: "/artifacts" },
    { kind: "value", pointer: "/artifacts/0/id" },
    { kind: "length", pointer: "/open_asks" },
    { kind: "value", pointer: "/open_asks/0/id" },
    { kind: "value", pointer: "/open_asks/0/question_tree" },
  ],
  minted: ["/created_at", "/updated_at", "/open_asks/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const themeIssueAsks = defineGetEntry(themeState, {
  id: "theme-issue-asks",
  answer: (ids) => issueAsks([askRow(ids)]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question" },
    { kind: "value", pointer: "/0/question_tree" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all" },
});

export const themeIssueAskThreads = defineGetEntry(themeState, {
  id: "theme-issue-ask-threads",
  answer: (ids) => issueAsks([{ ...askRow(ids), thread: askThreadParts }]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "length", pointer: "/0/thread/followers" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id", "/0/thread/followers/0/since"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all", thread: "1" },
});

export const themeIssueComments = defineGetEntry(themeState, {
  id: "theme-issue-comments",
  answer: (ids) => issueComments(comments(ids)),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/body" },
    { kind: "value", pointer: "/0/body_tree" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/1/body_tree" },
    { kind: "value", pointer: "/1/anchor/block_id" },
  ],
  minted: ["/0/created_at", "/1/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/comments`,
});

/** The Conversation's read of the same issue's comments, as a page of their threads. */
export const themeIssueCommentsPage = deriveCommentThreadPage(
  themeState,
  themeIssueComments,
  "theme-issue-comments-page"
);

export const themeIssueCoverage = defineGetEntry(themeState, {
  id: "theme-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.issueKey, spec_artifact_id: ids.specId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/coverage`,
});

/** The Decisions read of the issue: its one entry, the ask, which lies in no block of the spec, so
 *  no version of it changed the ask's text and the spec holds no open question. */
export const themeIssueDecisions = defineGetEntry(themeState, {
  id: "theme-issue-decisions",
  answer: (ids) =>
    issueDecisions({
      entries: [
        askDecisionEntry({
          issueKey: ids.issueKey,
          id: ids.askId,
          question: displayText("theme-ask-question"),
        }),
      ],
    }),
  compare: [
    { kind: "value", pointer: "/entries" },
    { kind: "value", pointer: "/document" },
    { kind: "length", pointer: "/decisions" },
    { kind: "length", pointer: "/open_questions" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/decisions`,
});

export const themeIssueEventsFirst = defineGetEntry(themeState, {
  id: "theme-issue-events-first",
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
          title: "Roll out the new pipeline",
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

export const themeIssueEventsAfterHead = defineGetEntry(themeState, {
  id: "theme-issue-events-after-head",
  answer: () => issueEvents([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/events`,
  query: (ids) => ({ after: ids.headSeq, limit: "1" }),
});

export const themeIssueEventsHead = defineGetEntry(themeState, {
  id: "theme-issue-events-head",
  answer: (ids) =>
    issueEvents([
      {
        id: 5,
        issue_key: ids.issueKey,
        artifact_id: null,
        project: "CORE",
        seq: Number(ids.headSeq),
        type: "comment.created",
        actor: session,
        notify: false,
        created_at: "2026-11-27T19:52:47.004203Z",
        payload: {
          id: ids.noteId,
          body: "left a note",
          issue_key: ids.issueKey,
          author: session,
          anchor: anchor(ids, ids.noteId),
        },
        trees: { "payload.body": displayTree("theme-note-body") },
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

export const themeIssueHandoffs = defineGetEntry(themeState, {
  id: "theme-issue-handoffs",
  answer: () => issueHandoffs(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/handoffs",
});

export const themeIssueMessages = defineGetEntry(themeState, {
  id: "theme-issue-messages",
  answer: () => issueMessages(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/messages",
});

export const themeIssueSubscribers = defineGetEntry(themeState, {
  id: "theme-issue-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/subscribers",
});

export const themeReferences = defineGetEntry(themeState, {
  id: "theme-references",
  answer: (ids) =>
    references({
      node: {
        kind: "artifact",
        id: ids.specId,
        issue_key: ids.issueKey,
        project: "CORE",
        ref: `dispatch://${ids.issueKey}/spec`,
        made_by: [alice],
        made_at: SPEC_CREATED,
        changed_by: [alice],
        changed_at: ISSUE_CREATED,
        parent: { kind: "issue", id: ids.issueKey, ref: `dispatch://${ids.issueKey}` },
        parent_version: null,
      },
      edges: [
        {
          kind: "part_of",
          direction: "in",
          node: {
            kind: "block",
            id: `${ids.issueKey}/spec#${ids.specBlockId}`,
            block_id: ids.specBlockId,
            issue_key: ids.issueKey,
            project: "CORE",
            ref: `dispatch://${ids.issueKey}/spec#b-${ids.specBlockId}`,
            document: `dispatch://${ids.issueKey}/spec`,
            changed_version: 1,
            made_by: [alice],
            made_at: ISSUE_CREATED,
            changed_by: [alice],
            changed_at: ISSUE_CREATED,
            parent: { kind: "artifact", id: ids.specId, ref: `dispatch://${ids.issueKey}/spec` },
            parent_version: 1,
          },
          excerpt: {
            block_id: ids.specBlockId,
            ...textWithTree("text", "theme-spec-excerpt"),
          },
          created_at: ISSUE_CREATED,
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
  query: (ids) => ({ kind: "part_of", to: `dispatch://${ids.issueKey}/spec` }),
});

export const themeArchitectureSources = defineGetEntry(themeState, {
  id: "theme-architecture-sources",
  answer: () => architectureSources(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/projects/CORE/architecture-sources",
});

/** The writer session's state, which the Conversation reads: none, as it is not live. */
export const themeAgentStates = defineGetEntry(themeState, {
  id: "theme-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: "e2e-theme" },
});

/** The asks part of the sidebar's Inbox number: the issue's one open ask waits on the reader. */
export const themeAsksWaitingCount = defineGetEntry(themeState, {
  id: "theme-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 1 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The read of several records the spec sends for its margin's ask card (`reference-reads.ts`). */
export const themeAskReads = deriveReferenceReads(themeState, "theme-ask-reads", [themeAsk]);

export const themeInventory: readonly InventoryEntry[] = [
  themeAskReads,
  themeProjects,
  themeInbox,
  themeMeState,
  themeDocumentRead,
  themeArtifact,
  themeArtifactBlocks,
  themeArtifactText,
  themeAsk,
  themeIssue,
  themeIssueAsks,
  themeIssueAskThreads,
  themeIssueCommentsPage,
  themeIssueComments,
  themeIssueCoverage,
  themeIssueDecisions,
  themeIssueEventsFirst,
  themeIssueEventsAfterHead,
  themeIssueEventsHead,
  themeIssueHandoffs,
  themeIssueMessages,
  themeIssueSubscribers,
  themeReferences,
  themeArchitectureSources,
  themeAgentStates,
  themeAsksWaitingCount,
];
