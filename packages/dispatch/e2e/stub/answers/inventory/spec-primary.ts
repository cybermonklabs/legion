/** Inventory entries for `e2e/spec-primary.stub.e2e.ts`: an issue's landing on its spec, whose
 *  margin's Needs you holds the issue's two open asks, at a desktop width and on a phone, in the
 *  spec-primary state (`states/spec-primary.ts`).
 *
 *  Both rows send one write, the spec's read mark, so the value test's row check reads every
 *  entry of their lists around it. The project is `SPEC`, so the reads of an issue's page that
 *  other families answer for `CORE-1` are this family's own here; the shell's reads are the smoke
 *  family's, which name no id of a state. */
import { agentStates } from "../builders/agents";
import {
  artifact,
  artifactBlocks,
  artifactText,
  meDocumentRead,
  putMeDocumentRead,
} from "../builders/artifacts";
import { asksWaitingCount, askThread, issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { inbox } from "../builders/inbox";
import {
  askDecisionEntry,
  issueCoverage,
  issueDecisions,
  issueDetail,
  issueSubscribers,
} from "../builders/issues";
import { architectureSources, projects } from "../builders/projects";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { SPEC_PRIMARY_TITLE, specPrimaryState } from "../states/spec-primary";
import { displayText, textWithTree } from "../trees";
import { defineHttpEntry, type IdMap, type InventoryEntry } from "../types";

const ISSUE_CREATED = "2026-12-04T18:09:31.519547Z";
const PLAIN_ASK_CREATED = "2026-12-04T18:09:31.532035Z";
const ANCHORED_ASK_CREATED = "2026-12-04T18:09:31.541815Z";
const alice = { kind: "user", id: "alice", proven: true } as const;
const session = { kind: "session", id: "e2e-spec-primary" } as const;

/** The spec, as `GET /api/v1/artifacts/{id}` and the issue's `artifacts` read it. */
function spec(ids: IdMap) {
  return artifact({
    id: ids.specId,
    issue_key: ids.issueKey,
    project: "SPEC",
    ref_key: `${ids.issueKey}/spec`,
    created_by: alice,
    created_at: "2026-12-04T18:09:31.520007Z",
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

/** The two open asks, as an issue's asks list them: the one on the issue, then the one anchored
 *  on the spec's opening word. */
function asks(ids: IdMap) {
  const common = {
    issue_key: ids.issueKey,
    artifact_id: null,
    block_id: null,
    author: session,
    kind: "question" as const,
    multiple: false,
    urgency: "med" as const,
    state: "open" as const,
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
  };
  return {
    plain: {
      id: ids.plainAskId,
      ...common,
      ...textWithTree("question", "spec-primary-plain-question"),
      anchor: null,
      opened_event_id: 3,
      created_at: PLAIN_ASK_CREATED,
    },
    anchored: {
      id: ids.anchoredAskId,
      ...common,
      anchor_artifact: { project: "SPEC", slug: "spec", name: "spec.md", primary: true },
      ...textWithTree("question", "spec-primary-anchored-question"),
      anchor: {
        artifact_id: ids.specId,
        block_id: ids.specBlockId,
        mark_id: ids.anchoredAskId,
        version: 1,
        quote: "Primary",
        orphaned: false,
      },
      opened_event_id: 4,
      created_at: ANCHORED_ASK_CREATED,
    },
  };
}

/** An ask's thread: nothing but its asking session following it. */
function thread(createdAt: string) {
  return {
    replies: [],
    edits: [],
    answers: [],
    followers: [{ session_id: session.id, since: createdAt }],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

export const specPrimaryProjects = defineGetEntry(specPrimaryState, {
  id: "spec-primary-projects",
  answer: () =>
    projects([
      {
        key: "SPEC",
        name: "Spec primary",
        open_asks: 2,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T18:09:31.514646Z",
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

export const specPrimaryArchitectureSources = defineGetEntry(specPrimaryState, {
  id: "spec-primary-architecture-sources",
  answer: () => architectureSources(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/projects/SPEC/architecture-sources",
});

/** The reader's Inbox: both open asks, the newest first. */
export const specPrimaryInbox = defineGetEntry(specPrimaryState, {
  id: "spec-primary-inbox",
  answer: (ids) => {
    const { plain, anchored } = asks(ids);
    const row = {
      issue: { key: ids.issueKey, title: SPEC_PRIMARY_TITLE, assignee: "alice" },
      priority: null,
      resolved_priority: null,
      priority_from: null,
      last_reply: null,
      snoozed_until: null,
    };
    return inbox([
      { ...anchored, ...row, thread: thread(ANCHORED_ASK_CREATED) },
      { ...plain, ...row, thread: thread(PLAIN_ASK_CREATED) },
    ]);
  },
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "value", pointer: "/0/anchor/block_id" },
    { kind: "value", pointer: "/0/issue/title" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/1/question" },
    { kind: "value", pointer: "/1/question_tree" },
  ],
  minted: [
    "/0/created_at",
    "/0/opened_event_id",
    "/0/thread/followers/0/since",
    "/1/created_at",
    "/1/opened_event_id",
    "/1/thread/followers/0/since",
  ],
  path: "/api/v1/inbox",
});

/** The issue, whose open asks are what Needs you holds and what the phone's toggle counts. */
export const specPrimaryIssue = defineGetEntry(specPrimaryState, {
  id: "spec-primary-issue",
  answer: (ids) => {
    const { plain, anchored } = asks(ids);
    return issueDetail({
      key: ids.issueKey,
      project: "SPEC",
      title: SPEC_PRIMARY_TITLE,
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: ANCHORED_ASK_CREATED,
      primary_artifact_id: ids.specId,
      last_seq: 3,
      artifacts: [spec(ids)],
      open_asks: [
        { ...plain, last_reply: null },
        { ...anchored, last_reply: null },
      ],
      referenced_by_count: 1,
    });
  },
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/artifacts/0/id" },
    { kind: "length", pointer: "/open_asks" },
    { kind: "value", pointer: "/open_asks/0/id" },
    { kind: "value", pointer: "/open_asks/0/question" },
    { kind: "value", pointer: "/open_asks/0/question_tree" },
    { kind: "value", pointer: "/open_asks/1/id" },
    { kind: "value", pointer: "/open_asks/1/question" },
    { kind: "value", pointer: "/open_asks/1/question_tree" },
    { kind: "value", pointer: "/open_asks/1/anchor/block_id" },
  ],
  minted: ["/created_at", "/updated_at", "/open_asks/0/created_at", "/open_asks/1/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const specPrimaryIssueAsks = defineGetEntry(specPrimaryState, {
  id: "spec-primary-issue-asks",
  answer: (ids) => {
    const { plain, anchored } = asks(ids);
    return issueAsks([
      { ...plain, last_reply: null },
      { ...anchored, last_reply: null },
    ]);
  },
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/1/question" },
    { kind: "value", pointer: "/1/question_tree" },
    { kind: "value", pointer: "/1/anchor/block_id" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id", "/1/created_at", "/1/opened_event_id"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all" },
});

export const specPrimaryPlainAsk = defineGetEntry(specPrimaryState, {
  id: "spec-primary-plain-ask",
  answer: (ids) => askThread({ ask: asks(ids).plain, ...thread(PLAIN_ASK_CREATED) }),
  compare: [
    { kind: "value", pointer: "/ask/id" },
    { kind: "value", pointer: "/ask/question" },
    { kind: "value", pointer: "/ask/question_tree" },
    { kind: "value", pointer: "/ask/state" },
  ],
  minted: ["/ask/created_at", "/ask/opened_event_id", "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.plainAskId}`,
});

/** The anchored ask read on its own, with the block its anchor stands in. */
export const specPrimaryAnchoredAsk = defineGetEntry(specPrimaryState, {
  id: "spec-primary-anchored-ask",
  answer: (ids) =>
    askThread({
      ask: {
        ...asks(ids).anchored,
        anchor_block: {
          id: ids.specBlockId,
          type: "paragraph",
          path: [{ type: "paragraph", id: ids.specBlockId, index: 0 }],
        },
      },
      ...thread(ANCHORED_ASK_CREATED),
    }),
  compare: [
    { kind: "value", pointer: "/ask/id" },
    { kind: "value", pointer: "/ask/question" },
    { kind: "value", pointer: "/ask/question_tree" },
    { kind: "value", pointer: "/ask/state" },
    { kind: "value", pointer: "/ask/anchor/block_id" },
    { kind: "value", pointer: "/ask/anchor_block/id" },
  ],
  minted: ["/ask/created_at", "/ask/opened_event_id", "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.anchoredAskId}`,
});

export const specPrimaryIssueComments = defineGetEntry(specPrimaryState, {
  id: "spec-primary-issue-comments",
  answer: () => issueComments([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/SPEC-1/comments",
});

export const specPrimaryIssueCoverage = defineGetEntry(specPrimaryState, {
  id: "spec-primary-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.issueKey, spec_artifact_id: ids.specId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/coverage`,
});

/** The Decisions read of the issue: its two open asks, oldest first, neither of which lies in a
 *  block of the spec, so the spec holds no open question. */
export const specPrimaryIssueDecisions = defineGetEntry(specPrimaryState, {
  id: "spec-primary-issue-decisions",
  answer: (ids) =>
    issueDecisions({
      entries: [
        askDecisionEntry({
          issueKey: ids.issueKey,
          id: ids.plainAskId,
          question: displayText("spec-primary-plain-question"),
        }),
        askDecisionEntry({
          issueKey: ids.issueKey,
          id: ids.anchoredAskId,
          question: displayText("spec-primary-anchored-question"),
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

export const specPrimaryIssueSubscribers = defineGetEntry(specPrimaryState, {
  id: "spec-primary-issue-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/SPEC-1/subscribers",
});

export const specPrimaryArtifact = defineGetEntry(specPrimaryState, {
  id: "spec-primary-artifact",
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

/** The spec's one paragraph, which the anchored ask stands in. */
export const specPrimaryArtifactBlocks = defineGetEntry(specPrimaryState, {
  id: "spec-primary-artifact-blocks",
  answer: (ids) =>
    artifactBlocks([
      {
        id: ids.specBlockId,
        type: "paragraph",
        from: 0,
        to: 25,
        token: "sha256:4ae31ec0cc1b4b98bdc9a4eaed5d66ba512f2f1c3106ed5696463e2357d8136a",
        references: { comments: 0, asks: 1 },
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

export const specPrimaryArtifactText = defineGetEntry(specPrimaryState, {
  id: "spec-primary-artifact-text",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "spec-primary-spec"),
      token: "sha256:874b99263b3cf796cc1f26f1b8dc060b8bac141e0b4ab8a68f1e58183d23fbda",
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

/** The reader's read of the spec before the page marks it: no version read. */
export const specPrimaryDocumentRead = defineGetEntry(specPrimaryState, {
  id: "spec-primary-document-read",
  answer: (ids) => meDocumentRead({ artifact_id: ids.specId, version: null, read_at: null }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/read_at" },
  ],
  path: (ids) => `/api/v1/me/documents/${ids.specId}/read`,
});

/** The spec's read mark, which the Spec tab sends once the reader's stored version is not the one
 *  it shows. */
export const specPrimaryDocumentReadMark = defineHttpEntry(specPrimaryState, {
  id: "spec-primary-document-read-mark",
  answer: (ids) =>
    putMeDocumentRead({
      artifact_id: ids.specId,
      version: 1,
      read_at: "2026-12-04T18:09:32.086524Z",
    }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/read_at"],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/documents/${ids.specId}/read`,
    body: { version: 1 },
    principal: { kind: "user", login: "alice" },
  }),
});

/** The asks' writer session's state, which the page reads: none, as it is not live. */
export const specPrimaryAgentStates = defineGetEntry(specPrimaryState, {
  id: "spec-primary-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: "e2e-spec-primary" },
});

/** The asks part of the sidebar's Inbox number: the issue's two open asks wait on the reader. */
export const specPrimaryAsksWaitingCount = defineGetEntry(specPrimaryState, {
  id: "spec-primary-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 2 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

export const specPrimaryInventory: readonly InventoryEntry[] = [
  specPrimaryProjects,
  specPrimaryArchitectureSources,
  specPrimaryInbox,
  specPrimaryIssue,
  specPrimaryIssueAsks,
  specPrimaryPlainAsk,
  specPrimaryAnchoredAsk,
  specPrimaryIssueComments,
  specPrimaryIssueCoverage,
  specPrimaryIssueDecisions,
  specPrimaryIssueSubscribers,
  specPrimaryArtifact,
  specPrimaryArtifactBlocks,
  specPrimaryArtifactText,
  specPrimaryDocumentRead,
  specPrimaryDocumentReadMark,
  specPrimaryAgentStates,
  specPrimaryAsksWaitingCount,
];
