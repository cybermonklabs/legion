/** Inventory entries for `e2e/inbox-reading-pane.stub.e2e.ts`: the Inbox's six questions
 *  (`states/inbox-reading-pane.ts`), what the reading column, the reading view and the drawer read
 *  for each of them, and the page of the decision block's issue the drawer opens over.
 *
 *  Each card a row draws reads the subscribers of its question's issue or document. The column,
 *  once the selection has stood still for its settle delay (`PaneDocument.tsx#DOCUMENT_SETTLE_MS`),
 *  reads the decision block's spec and issue for the decision, and the document, its approved and
 *  latest versions for an approval request; the drawer's approval card reads the two versions it
 *  marks, and its cards of the two decision blocks read each block's document as its text with its
 *  blocks. A row that walks the list with the keys may stand on any question that long, so each of
 *  these reads has an entry, whichever question the row stops on.
 *
 *  The shell's reads are the smoke family's, which name no id of a state (`rows/inbox-reading-pane.ts`). */

import { DECISION_BLOCK, DOCUMENT_BLOCK, session } from "../../../inbox-reading-pane-texts";
import { agentStates } from "../builders/agents";
import {
  artifact,
  artifactBlocks,
  artifactText,
  artifactVersion,
  meDocumentRead,
} from "../builders/artifacts";
import { asksWaitingCount, askThread, issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { artifactSubscribers } from "../builders/documents";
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
import { inboxReadingPaneState } from "../states/inbox-reading-pane";
import { displayText, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import { textBlockComparisons } from "./layout-stress";

const alice = { kind: "user", id: "alice", proven: true } as const;
const SESSION = { kind: "session", id: session.actor.id } as const;

const DECISION_CREATED = "2026-12-04T17:56:42.242769Z";
const DECISION_SPEC_CREATED = "2026-12-04T17:56:42.244273Z";
const DECISION_ASK_CREATED = "2026-12-04T17:56:42.517854Z";
const APPROVAL_ASK_CREATED = "2026-12-04T17:56:42.460045Z";
const APPROVED_AT = "2026-12-04T17:56:42.406335Z";
const LEASE_ASK_CREATED = "2026-12-04T17:56:42.318743Z";
const PLAIN_ASK_CREATED = "2026-12-04T17:56:42.419379Z";
const ANCHORED_ASK_CREATED = "2026-12-04T17:56:42.352088Z";
const DOCUMENT_ASK_CREATED = "2026-12-04T17:56:42.504683Z";

/** What every open question of the state carries beside its own fields. */
const OPEN = {
  multiple: false,
  state: "open",
  referenced_by_count: 0,
  revision: 1,
  edited_at: null,
  asked_of: null,
  asked_of_by: null,
  asked_of_at: null,
  waiting_on: "human",
  waiting_on_person: "alice",
  answer: null,
} as const;

/** An issue's spec, as the approval and anchored rows name it. */
const PRIMARY_SPEC = { project: "PANE", slug: "spec", name: "spec.md", primary: true } as const;

/** The decision block of `PANE-1`'s spec, as the server indexed it into an ask the reader wrote. */
function decisionAsk(ids: IdMap) {
  return {
    id: ids.decisionAskId,
    issue_key: ids.decisionIssueKey,
    artifact_id: null,
    block_id: DECISION_BLOCK,
    block_artifact: { id: ids.decisionSpecId, slug: "spec", primary: true },
    author: alice,
    kind: "question" as const,
    ...textWithTree("question", "inbox-reading-pane-decision-question"),
    urgency: "med" as const,
    anchor: null,
    opened_event_id: 24,
    created_at: DECISION_ASK_CREATED,
    ...OPEN,
    options: [
      { id: "b2", ...textWithTree("label", "inbox-reading-pane-option-ledger-first") },
      { id: "b3", ...textWithTree("label", "inbox-reading-pane-option-mirror-first") },
    ],
  };
}

/** The two answers every approval request offers. */
const APPROVAL_OPTIONS = [
  {
    id: "b2",
    ...textWithTree("label", "inbox-reading-pane-option-approve"),
    ...textWithTree("description", "inbox-reading-pane-option-approve-description"),
  },
  {
    id: "b3",
    ...textWithTree("label", "inbox-reading-pane-option-request-changes"),
    ...textWithTree("description", "inbox-reading-pane-option-request-changes-description"),
  },
];

/** A thread with no reply in it, followed by the session that asked, or by no one for a block
 *  the reader wrote. */
function thread(followers: readonly { session_id: string; since: string }[]) {
  return {
    replies: [],
    edits: [],
    answers: [],
    followers: [...followers],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

/** An Inbox row's issue, and the priority it holds. */
function onIssue(key: string, title: string, priority: number) {
  return {
    issue: { key, title, assignee: "alice" },
    priority,
    resolved_priority: priority,
    priority_from: null,
    last_reply: null,
    snoozed_until: null,
  };
}

/** What a card reads of row `at`: which question it is, its kind and its words. */
const ROW_COMPARE = (at: number) =>
  [
    { kind: "value", pointer: `/${at}/id` },
    { kind: "value", pointer: `/${at}/kind` },
    { kind: "value", pointer: `/${at}/priority` },
    { kind: "value", pointer: `/${at}/question` },
    { kind: "value", pointer: `/${at}/question_tree` },
  ] as const;

/** The trees of a row's two options, and the descriptions an approval's options carry. */
const OPTIONS_COMPARE = (at: number, described: boolean) =>
  [0, 1].flatMap((option) => [
    { kind: "value", pointer: `/${at}/options/${option}/label_tree` } as const,
    ...(described
      ? [{ kind: "value", pointer: `/${at}/options/${option}/description_tree` } as const]
      : []),
  ]);

/** The reader's Inbox under the cleared filter, in the order it lists the six questions. */
export const inboxReadingPaneInbox = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-inbox",
  answer: (ids) =>
    inbox([
      {
        ...decisionAsk(ids),
        ...onIssue(ids.decisionIssueKey, "Rollout order", 0),
        thread: thread([]),
      },
      {
        id: ids.approvalAskId,
        issue_key: ids.approvalIssueKey,
        artifact_id: null,
        block_id: null,
        author: SESSION,
        kind: "approval",
        ...textWithTree("question", "inbox-reading-pane-approval-question"),
        urgency: "high",
        anchor: null,
        opened_event_id: 22,
        created_at: APPROVAL_ASK_CREATED,
        ...OPEN,
        approval: {
          artifact_id: ids.approvalArtifactId,
          name: "spec.md",
          version: 4,
          requested_version: 4,
          approved: { version: 3, carries_version: null, at: APPROVED_AT, by: alice },
          documents: [
            {
              artifact_id: ids.approvalArtifactId,
              name: "spec.md",
              version: 4,
              requested_version: 4,
            },
          ],
        },
        approval_artifact: PRIMARY_SPEC,
        options: APPROVAL_OPTIONS,
        ...onIssue(ids.approvalIssueKey, "Ledger rollout", 1),
        thread: thread([{ session_id: SESSION.id, since: APPROVAL_ASK_CREATED }]),
      },
      {
        id: ids.firstApprovalAskId,
        issue_key: ids.leaseIssueKey,
        artifact_id: null,
        block_id: null,
        author: SESSION,
        kind: "approval",
        ...textWithTree("question", "inbox-reading-pane-lease-question"),
        urgency: "high",
        anchor: null,
        opened_event_id: 10,
        created_at: LEASE_ASK_CREATED,
        ...OPEN,
        approval: {
          artifact_id: ids.firstApprovalArtifactId,
          name: "spec.md",
          version: 1,
          requested_version: 1,
          documents: [
            {
              artifact_id: ids.firstApprovalArtifactId,
              name: "spec.md",
              version: 1,
              requested_version: 1,
            },
          ],
        },
        approval_artifact: PRIMARY_SPEC,
        options: APPROVAL_OPTIONS,
        ...onIssue(ids.leaseIssueKey, "Lease handover", 2),
        thread: thread([{ session_id: SESSION.id, since: LEASE_ASK_CREATED }]),
      },
      {
        id: ids.plainAskId,
        issue_key: ids.plainIssueKey,
        artifact_id: null,
        block_id: null,
        author: SESSION,
        kind: "question",
        ...textWithTree("question", "inbox-reading-pane-plain-question"),
        urgency: "med",
        anchor: null,
        opened_event_id: 20,
        created_at: PLAIN_ASK_CREATED,
        ...OPEN,
        options: [
          { id: "b2", ...textWithTree("label", "inbox-drawer-option-yes") },
          { id: "b3", ...textWithTree("label", "inbox-drawer-option-no") },
        ],
        ...onIssue(ids.plainIssueKey, "Retry budget", 3),
        thread: thread([{ session_id: SESSION.id, since: PLAIN_ASK_CREATED }]),
      },
      {
        id: ids.anchoredAskId,
        issue_key: ids.anchoredIssueKey,
        artifact_id: null,
        block_id: null,
        anchor_artifact: PRIMARY_SPEC,
        author: SESSION,
        kind: "question",
        ...textWithTree("question", "inbox-reading-pane-anchored-question"),
        urgency: "med",
        anchor: {
          artifact_id: ids.anchoredSpecId,
          block_id: ids.anchoredBlockId,
          mark_id: ids.anchoredAskId,
          version: 1,
          quote: "replays the ledger",
          orphaned: false,
        },
        opened_event_id: 13,
        created_at: ANCHORED_ASK_CREATED,
        ...OPEN,
        options: [],
        ...onIssue(ids.anchoredIssueKey, "Cold start", 3),
        thread: thread([{ session_id: SESSION.id, since: ANCHORED_ASK_CREATED }]),
      },
      {
        id: ids.documentAskId,
        issue_key: null,
        artifact_id: ids.documentId,
        block_id: DOCUMENT_BLOCK,
        block_artifact: { id: ids.documentId, slug: "mirror-runbook-md", primary: false },
        author: alice,
        kind: "question",
        ...textWithTree("question", "threads-order-block-question"),
        urgency: "med",
        anchor: null,
        opened_event_id: 23,
        created_at: DOCUMENT_ASK_CREATED,
        ...OPEN,
        options: [
          { id: "b2", ...textWithTree("label", "threads-order-option-hour") },
          { id: "b3", ...textWithTree("label", "threads-order-option-day") },
        ],
        document: { project: "PANE", slug: "mirror-runbook-md", name: "mirror-runbook.md" },
        priority: null,
        resolved_priority: null,
        priority_from: null,
        last_reply: null,
        snoozed_until: null,
        thread: thread([]),
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...ROW_COMPARE(0),
    { kind: "value", pointer: "/0/block_id" },
    { kind: "value", pointer: "/0/block_artifact/id" },
    ...OPTIONS_COMPARE(0, false),
    ...ROW_COMPARE(1),
    { kind: "value", pointer: "/1/approval/artifact_id" },
    { kind: "value", pointer: "/1/approval/version" },
    { kind: "value", pointer: "/1/approval/approved/version" },
    ...OPTIONS_COMPARE(1, true),
    ...ROW_COMPARE(2),
    { kind: "value", pointer: "/2/approval/artifact_id" },
    { kind: "value", pointer: "/2/approval/version" },
    ...OPTIONS_COMPARE(2, true),
    ...ROW_COMPARE(3),
    ...OPTIONS_COMPARE(3, false),
    ...ROW_COMPARE(4),
    { kind: "value", pointer: "/4/anchor/artifact_id" },
    { kind: "value", pointer: "/4/anchor/block_id" },
    { kind: "value", pointer: "/4/anchor/quote" },
    ...ROW_COMPARE(5),
    { kind: "value", pointer: "/5/block_id" },
    { kind: "value", pointer: "/5/artifact_id" },
    { kind: "value", pointer: "/5/document" },
    ...OPTIONS_COMPARE(5, false),
  ],
  minted: [
    ...[0, 1, 2, 3, 4, 5].flatMap((at) => [`/${at}/created_at`, `/${at}/opened_event_id`]),
    ...[1, 2, 3, 4].map((at) => `/${at}/thread/followers/0/since`),
    "/1/approval/approved/at",
  ],
  path: "/api/v1/inbox",
});

export const inboxReadingPaneProjects = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-projects",
  answer: () =>
    projects([
      {
        key: "PANE",
        name: "Pane rollout",
        open_asks: 6,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T17:56:42.236734Z",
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

/** The asks part of the sidebar's Inbox number: the six questions wait on the reader. */
export const inboxReadingPaneAsksWaitingCount = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 6 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the session that asked the six questions, which their rows and cards name: no
 *  session is listed. */
export const inboxReadingPaneAgentStates = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: session.actor.id },
});

export const inboxReadingPaneArchitectureSources = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-architecture-sources",
  answer: () => architectureSources(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/projects/PANE/architecture-sources",
});

/** No one subscribed to the issue `key` names in the id map, whose question's card reads it. */
function subscribersOf(id: string, key: keyof typeof inboxReadingPaneState.fixed) {
  return defineGetEntry(inboxReadingPaneState, {
    id,
    answer: () => issueSubscribers(),
    compare: [{ kind: "length", pointer: "" }],
    path: (ids) => `/api/v1/issues/${ids[key]}/subscribers`,
  });
}

export const inboxReadingPaneDecisionSubscribers = subscribersOf(
  "inbox-reading-pane-decision-subscribers",
  "decisionIssueKey"
);
export const inboxReadingPaneApprovalSubscribers = subscribersOf(
  "inbox-reading-pane-approval-subscribers",
  "approvalIssueKey"
);
export const inboxReadingPaneLeaseSubscribers = subscribersOf(
  "inbox-reading-pane-lease-subscribers",
  "leaseIssueKey"
);
export const inboxReadingPaneAnchoredSubscribers = subscribersOf(
  "inbox-reading-pane-anchored-subscribers",
  "anchoredIssueKey"
);
export const inboxReadingPanePlainSubscribers = subscribersOf(
  "inbox-reading-pane-plain-subscribers",
  "plainIssueKey"
);

/** No one subscribed to the runbook, whose decision block's card reads it. */
export const inboxReadingPaneDocumentSubscribers = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-document-subscribers",
  answer: () => artifactSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.documentId}/subscribers`,
});

/** `PANE-1`'s spec, as its own read and the issue's `artifacts` carry it, at its first version. */
function decisionSpec(ids: IdMap) {
  return artifact({
    id: ids.decisionSpecId,
    issue_key: ids.decisionIssueKey,
    project: "PANE",
    ref_key: `${ids.decisionIssueKey}/spec`,
    created_by: alice,
    created_at: DECISION_SPEC_CREATED,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: DECISION_CREATED,
        size: 2860,
      },
    ],
  }).body;
}

/** The decision block's issue, whose header the drawer opens over and whose open question is
 *  the block's. */
export const inboxReadingPaneDecisionIssue = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.decisionIssueKey,
      project: "PANE",
      title: "Rollout order",
      priority: 0,
      resolved_priority: 0,
      assignee: "alice",
      created_by: alice,
      created_at: DECISION_CREATED,
      updated_at: DECISION_ASK_CREATED,
      primary_artifact_id: ids.decisionSpecId,
      last_seq: 3,
      artifacts: [decisionSpec(ids)],
      open_asks: [{ ...decisionAsk(ids), last_reply: null }],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/artifacts/0/id" },
    { kind: "length", pointer: "/open_asks" },
    { kind: "value", pointer: "/open_asks/0/id" },
    { kind: "value", pointer: "/open_asks/0/block_id" },
    { kind: "value", pointer: "/open_asks/0/question_tree" },
    { kind: "value", pointer: "/open_asks/0/options/0/label_tree" },
    { kind: "value", pointer: "/open_asks/0/options/1/label_tree" },
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/last_seq",
    "/open_asks/0/created_at",
    "/open_asks/0/opened_event_id",
  ],
  path: (ids) => `/api/v1/issues/${ids.decisionIssueKey}`,
});

export const inboxReadingPaneDecisionIssueAsks = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-issue-asks",
  answer: (ids) => issueAsks([{ ...decisionAsk(ids), last_reply: null }]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/block_id" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "value", pointer: "/0/options/0/label_tree" },
    { kind: "value", pointer: "/0/options/1/label_tree" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id"],
  path: (ids) => `/api/v1/issues/${ids.decisionIssueKey}/asks`,
  query: { state: "all" },
});

export const inboxReadingPaneDecisionIssueComments = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-issue-comments",
  answer: () => issueComments([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.decisionIssueKey}/comments`,
});

export const inboxReadingPaneDecisionIssueCoverage = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-issue-coverage",
  answer: (ids) =>
    issueCoverage({ issue: ids.decisionIssueKey, spec_artifact_id: ids.decisionSpecId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.decisionIssueKey}/coverage`,
});

/** The issue's open question, the decision block's, as its Decisions read lists it: as the entry
 *  of the ask the block holds, at the spec's first version, and as the spec's open question, with
 *  no revision and options with no ids. */
export const inboxReadingPaneDecisionIssueDecisions = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-issue-decisions",
  answer: (ids) => {
    const { revision: _revision, options: _options, ...open } = decisionAsk(ids);
    return issueDecisions({
      entries: [
        askDecisionEntry({
          issueKey: ids.decisionIssueKey,
          id: ids.decisionAskId,
          question: displayText("inbox-reading-pane-decision-question"),
          options: [{ label: "Ledger first" }, { label: "Mirror first" }],
          block: {
            document: {
              artifact_id: ids.decisionSpecId,
              ref: `dispatch://${ids.decisionIssueKey}/spec`,
              block_id: DECISION_BLOCK,
              block: `${ids.decisionIssueKey}/spec#${DECISION_BLOCK}`,
            },
            version: 1,
            at: DECISION_CREATED,
          },
        }),
      ],
      open_questions: [
        {
          ...open,
          options: [
            textWithTree("label", "inbox-reading-pane-option-ledger-first"),
            textWithTree("label", "inbox-reading-pane-option-mirror-first"),
          ],
          last_reply: null,
        },
      ],
    });
  },
  compare: [
    { kind: "value", pointer: "/entries" },
    { kind: "value", pointer: "/document" },
    { kind: "length", pointer: "/decisions" },
    { kind: "length", pointer: "/open_questions" },
    { kind: "value", pointer: "/open_questions/0/id" },
    { kind: "value", pointer: "/open_questions/0/question_tree" },
    { kind: "value", pointer: "/open_questions/0/options/0/label_tree" },
    { kind: "value", pointer: "/open_questions/0/options/1/label_tree" },
  ],
  minted: [
    "/entries/0/changed_at",
    "/open_questions/0/created_at",
    "/open_questions/0/opened_event_id",
  ],
  path: (ids) => `/api/v1/issues/${ids.decisionIssueKey}/decisions`,
});

export const inboxReadingPaneDecisionSpec = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-spec",
  answer: (ids) => artifact(decisionSpec(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/primary" },
    { kind: "value", pointer: "/versions/0/number" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.decisionSpecId}`,
});

/** The attributes the server indexes on each of the state's two decision blocks. */
const ASK_ATTRIBUTES = [
  { name: "urgency", value: "med", kind: "enum" as const },
  { name: "multiple", value: "false", kind: "bool" as const },
];

/** The spec's blocks as the server read them out of its markdown: its heading, the 36 notes, the
 *  decision block and the block's own question and options. Each id but the block's is the
 *  server's to mint and each embedding its embedder's to settle, so the block read compares how
 *  many there are and the decision block, and the text read with blocks compares each block's
 *  span, token and references besides. */
const DECISION_BLOCKS: readonly (readonly [string, string, number, number, string, string])[] = [
  [
    "009c38cd-bd8e-4960-a8de-2de6d583be7d",
    "heading",
    0,
    15,
    "ab308866d5cf97b76ba3e9f1ebc56313d8f128c8a024bbfad6b898041522caaa",
    "pending",
  ],
  [
    "6edba686-c54b-49f1-895d-43390d0bbf73",
    "paragraph",
    17,
    90,
    "e8e65f80b5f5c0a2e9bdcbd6e3af1a4995eb520af922bd659cce4787c78d7bec",
    "pending",
  ],
  [
    "00863b7b-e44f-41cf-9668-c1061e53350c",
    "paragraph",
    92,
    165,
    "7d16ca686def6302f9326a8714fc5577d95cc5d3fa6a0ae84d725881d7b21b91",
    "pending",
  ],
  [
    "44da0b1c-6ca5-4d42-8087-d4c050bdad36",
    "paragraph",
    167,
    240,
    "82518b89078644bfb44493091020596c77e8c81d5165cd7a92f2403148477f88",
    "pending",
  ],
  [
    "affe1b0f-ff6b-4db7-9eb2-5359b245aa78",
    "paragraph",
    242,
    315,
    "70d383ba07c22853e0d51d020d2cc2a4d2cb7268b9e9226ba93bccef816aae26",
    "pending",
  ],
  [
    "a3042188-e081-4576-a19d-abf6800df358",
    "paragraph",
    317,
    390,
    "952df63b58319fd12be256e65796a7519283cf9e1f7cf4ad864c8b2010eaf63c",
    "pending",
  ],
  [
    "741c272a-90f1-4709-9f50-05dab658f5e0",
    "paragraph",
    392,
    465,
    "e268fd4b30549f77c5fdde1c9bd37d37aa7bcdf715cfa80c1262e391df5af23d",
    "pending",
  ],
  [
    "181e0a0d-b555-4e18-82f0-58526c7bd4d5",
    "paragraph",
    467,
    540,
    "81e50d6b9b6dfdde7b07f32e6ccb86b6b2e51ed3032e43d515475d8785827e0c",
    "pending",
  ],
  [
    "823652c7-3301-4276-9f06-3df8da4f73a2",
    "paragraph",
    542,
    615,
    "1bc44b5611d23e24c42245d0f99aa41c9ed987c43ca490670532f03a0e14c240",
    "pending",
  ],
  [
    "7bb85666-1158-4f23-b52d-74b5ea7281c2",
    "paragraph",
    617,
    690,
    "4e8a5d2d4cee88502ad03ec8c8e773f0504002948a29a2df547b22fd8b3e8c8b",
    "pending",
  ],
  [
    "9dfeaa75-5878-4664-9424-59152dfaa209",
    "paragraph",
    692,
    766,
    "9f2760c6ede8b8432206c4736184de85f0e1e3f77194572577de992b35efc747",
    "pending",
  ],
  [
    "e5952ba4-b5a9-457e-a997-9f5a1a007cc5",
    "paragraph",
    768,
    842,
    "0b8b4226a739c52d14cc90ae4f30da9c286470754f157ea15371e4d3a14d0044",
    "pending",
  ],
  [
    "912eb08b-5d4a-4cc8-87df-2cae7a0dbd91",
    "paragraph",
    844,
    918,
    "c4f03def524264cff726d2caec4bc39edda1a24ebe310f5dc8c3bfe680393c11",
    "pending",
  ],
  [
    "ef1ba3d8-3232-43d4-a25f-9eb3717ec5b3",
    "paragraph",
    920,
    994,
    "53aad1a9c2a8431d1b1b8ef6e7853524d9ba6e2f94ffbecf155088181f665e29",
    "pending",
  ],
  [
    "ebaf36ca-004e-4255-952c-3335ca4a23ac",
    "paragraph",
    996,
    1070,
    "50628c25a9b563974de1e6d472f66a7701ec608d01b078231c873a5226ff74f5",
    "pending",
  ],
  [
    "9bdf878b-2cd2-4b34-b3b2-83755497c6d0",
    "paragraph",
    1072,
    1146,
    "ef22126f2151a6086ce8262b633f68cd77e55e91bd8eaeb3553048f5c06744e0",
    "pending",
  ],
  [
    "d7e5a669-1619-43bc-bd1e-d80ea0354ccd",
    "paragraph",
    1148,
    1222,
    "6343e7af7ed236ddcfce177b73326f8e0dd8d3917a64c7e17395e8787a238b68",
    "pending",
  ],
  [
    "7abb280e-a5ef-4fe4-88fa-4d0a07e4b0ae",
    "paragraph",
    1224,
    1298,
    "0fe6c910ca67f84f4b0fd6f9326d556e0cb40ac70c3b065150944de6c7f2aa4d",
    "pending",
  ],
  [
    "463c5370-3a4f-490d-aebc-c3f7435d3e1b",
    "paragraph",
    1300,
    1374,
    "6be1ff8b580c2db4d863cdfd672c6040f73eabde53a92a85bc85b0e018644bac",
    "pending",
  ],
  [
    "6b64b0dd-2d4d-474b-ad00-718fb8c73903",
    "paragraph",
    1376,
    1450,
    "7a87c0c2acb3406b3336ded178834df76b442528f54dc017b1ee51f6691a1945",
    "pending",
  ],
  [
    "6608b634-e20d-4742-ab88-86ee35ab41f9",
    "paragraph",
    1452,
    1526,
    "82d4309ff9aa0a60c7e49feaa9e2eb045d3d9ef1cf72c0d3c4c3d011b5748941",
    "pending",
  ],
  [
    "cc41fcf2-19bd-4e30-bdc3-15a3551319a4",
    "paragraph",
    1528,
    1602,
    "03a6ebe783784a775f0a0c289a29d12a77b44e06e902ffea5ecf7f8e827886f8",
    "pending",
  ],
  [
    "b895bb4c-135d-425c-a15b-a5520ca8a308",
    "paragraph",
    1604,
    1678,
    "f2828e989fe8bd9cabdfef008b8bea6b4c49295c773228ed77b798310e95433f",
    "pending",
  ],
  [
    "c7bb247d-2b0c-4cf3-9bc2-eb08646ae30c",
    "paragraph",
    1680,
    1754,
    "5dac8d1c59b8604ef37ff1b5d69dde6f145793ae634a8dc05ef1258fab804024",
    "pending",
  ],
  [
    "a7349406-e0fe-4010-b67b-ffcd53e0ee80",
    "paragraph",
    1756,
    1830,
    "b783129f34808ad1da069852864cd20cbeabe4265304850f99fe806f8a6903bd",
    "pending",
  ],
  [
    "d954046f-3e62-4454-9805-2ee1aaa3cf08",
    "paragraph",
    1832,
    1906,
    "5b6f971421c672cb569954d6e7f27b680eef110d15e607ab7d0cf24c6b3e8e43",
    "pending",
  ],
  [
    "dec0a9c0-5382-4711-9a4e-542956f5ab6f",
    "paragraph",
    1908,
    1982,
    "e6c306777a8e086a2e6b72c2c90907369b33bc86c8404826912ff5c1899a3cb3",
    "pending",
  ],
  [
    "7f18563d-7078-4815-a43b-9e3ece5eeb63",
    "paragraph",
    1984,
    2058,
    "6e881a2eb22c7917b603b5f15afaa782ab75aaad553da90f5539c50d07e83c26",
    "pending",
  ],
  [
    "906ae0e8-f934-4f34-8a1b-3128d03e8eb1",
    "paragraph",
    2060,
    2134,
    "b98e48588ac01c0f949f77f9deaabe3bc2fa65bb703741e2aea180e80e7d37ca",
    "pending",
  ],
  [
    "6a830a55-66f6-43e4-b41e-86c295d96bb9",
    "paragraph",
    2136,
    2210,
    "9c9f735c354183f8a1d08e20f789bc219059c0c53340898ca7aa7ffc85e726d3",
    "pending",
  ],
  [
    "a60eca66-659c-4643-bea0-c0eed958b3a7",
    "paragraph",
    2212,
    2286,
    "689a7aa17925608f4da2605b176f7c465d8d0b366a3aee43c9ee0672445c2043",
    "pending",
  ],
  [
    "8fe6b792-31d8-4893-abb5-c02bc348e34e",
    "paragraph",
    2288,
    2362,
    "bc5d6f771294002621b863f76fb3fcdc00e94da67537b9b3b0327b26525b7e3c",
    "pending",
  ],
  [
    "a6aaab2f-f2b2-46ad-b227-6dd79bb3825f",
    "paragraph",
    2364,
    2438,
    "02b24ea3ca6edcaf977f24bafbbf50c1890a763ba63898124ed8972b6ea11b81",
    "pending",
  ],
  [
    "604ff4a1-60ad-41ca-9d05-d6fcef09b056",
    "paragraph",
    2440,
    2514,
    "ead152033a4f00c87f89249b5abca4f04e084dcc0bcae8719c29e64fdc204e45",
    "pending",
  ],
  [
    "72aed07e-f81a-42ea-8d85-733ffb97f0a8",
    "paragraph",
    2516,
    2590,
    "8d034a28b890a30830f6b24a05ccb8f033fee12930ef7118d5901b289eaf196f",
    "pending",
  ],
  [
    "068e1ad9-0bb9-4c82-b005-b5f0036a23be",
    "paragraph",
    2592,
    2666,
    "1a77d4738c0032d4e6a0f5edd01ac7b94ff4306d980aec47cee94aad460b9217",
    "pending",
  ],
  [
    "9f9317dc-08af-476d-9c7e-d0c12a065bac",
    "paragraph",
    2668,
    2742,
    "6f46f56025ffaee1974290837317bb97b35ff4ae59f23e9c5dd4bfc58eb848c2",
    "pending",
  ],
  [
    "rollout-order",
    "ask",
    2744,
    2859,
    "95f901407b5c731a6533a841d5b2879b41ebdef4eadebdf3341ccd26f6c3c87d",
    "pending",
  ],
  [
    "bb4199eb-3e72-4553-89d3-d42a859f52eb",
    "paragraph",
    2798,
    2824,
    "6b2c87a18829f371e5fff1d97dbc123aa046284b89bd41b3bdb2e554f7d8ef8b",
    "none",
  ],
  [
    "e7314f3b-8bc6-46d9-b2cb-3e993ec76051",
    "bullet_list",
    2826,
    2855,
    "a07ea8c52ca061eeb3f66f0ea2dd6e2f7c6b95c79071e1db858358b0c96972db",
    "none",
  ],
  [
    "99ddf1c9-4de0-4f60-b6f3-8ac55d23c6d1",
    "paragraph",
    2828,
    2840,
    "4fe8d15af2ceddd204481d23eacc419118f8658f82a24e5b4923c7f186cb3da7",
    "none",
  ],
  [
    "1994ed40-6c56-41b2-bf6f-b58a288857bc",
    "paragraph",
    2843,
    2855,
    "a6bb833315866abf83f82a37c899047f64b9062381422d996266b625132ddc26",
    "none",
  ],
];

/** Where the decision block stands in `DECISION_BLOCKS`. */
const DECISION_BLOCK_AT = DECISION_BLOCKS.findIndex(([id]) => id === DECISION_BLOCK);

/** The spec's blocks as the server answers them, on their own and beside the spec's text. */
function decisionSpecBlocks() {
  return artifactBlocks(
    DECISION_BLOCKS.map(([id, type, from, to, token, embedding]) => ({
      id,
      type,
      from,
      to,
      token: `sha256:${token}`,
      references: { comments: 0, asks: 0 },
      ...(id === DECISION_BLOCK ? { attributes: ASK_ATTRIBUTES } : {}),
      embedding,
    }))
  );
}

export const inboxReadingPaneDecisionSpecBlocks = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-spec-blocks",
  answer: decisionSpecBlocks,
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: `/${DECISION_BLOCK_AT}/id` },
    { kind: "value", pointer: `/${DECISION_BLOCK_AT}/type` },
    { kind: "value", pointer: `/${DECISION_BLOCK_AT}/attributes` },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.decisionSpecId}/blocks`,
});

/** The spec's text at its first version. The decision block's stored text holds no server-owned
 *  attribute, so the read with `Dispatch-Asks: 1` and the read with blocks, which sends no such
 *  header, are served the same text. */
const DECISION_SPEC_TEXT = {
  asks: [{ block_id: DECISION_BLOCK, state: "open" as const }],
  ...textWithTree("markdown", "inbox-reading-pane-decision-spec"),
  token: "sha256:5f6b1d00bb8870eeb5dbf97cdfa2d6376d938288ab94324fa8e0af343ae4d945",
  unsettled: false,
  version: 1,
};

export const inboxReadingPaneDecisionSpecText = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-spec-text",
  answer: () => artifactText(DECISION_SPEC_TEXT),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/asks" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.decisionSpecId}/text`,
  headers: READS_ASKS,
});

const DECISION_BLOCK_COMPARISONS = textBlockComparisons(
  decisionSpecBlocks().body,
  (block) => block.id === DECISION_BLOCK
);

/** The drawer's card of the decision block reads its question with its writer's marks
 *  (`useBlockQuestion`). Unlike the plain text read, this request sends `blocks=true` and no
 *  `Dispatch-Asks` header. */
export const inboxReadingPaneDecisionSpecTextWithBlocks = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-spec-text-with-blocks",
  answer: () => artifactText({ ...DECISION_SPEC_TEXT, blocks: decisionSpecBlocks().body }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/asks" },
    { kind: "value", pointer: "/unsettled" },
    { kind: "value", pointer: "/version" },
    ...DECISION_BLOCK_COMPARISONS.compare,
  ],
  minted: ["/token", ...DECISION_BLOCK_COMPARISONS.minted],
  path: (ids) => `/api/v1/artifacts/${ids.decisionSpecId}/text`,
  query: { blocks: "true" },
});

/** The runbook's blocks, indexing its normalized text: the open ask stores no state attribute.
 *  The ask keeps the `mirror-window` id its source writes, and the other blocks' ids are fixed
 *  stand-ins for the ids the server mints. Its question and option tokens are the same as the
 *  replay-window block's in `inventory/threads-order.ts`, since tokens exclude block identity and
 *  server-owned state. */
const DOCUMENT_BLOCKS = [
  [
    "814e54e7-e5fc-49cb-8f64-addcd7d272de",
    "heading",
    0,
    16,
    "8e252177cc27cc89b55a240d0e3d171ac1463c86ad1c7c5aeb9bb1cf1ebdfd9b",
  ],
  [
    "6d874ffe-5191-4bb9-a194-0eb5cc1285ec",
    "paragraph",
    18,
    77,
    "1f8efc0a9c654a3c6be9f9051e217a6249e334125024ee864af082fef087d9d9",
  ],
  [
    DOCUMENT_BLOCK,
    "ask",
    79,
    205,
    "beb517d980a508e9b30e480859d34fb557b1a417134323ee3e8b3da99ace022a",
  ],
  [
    "24cc380f-9723-4f9f-928d-0692d732f295",
    "paragraph",
    133,
    169,
    "70528565e0a42591cedb84fd3ecdfc215f18bc5558956a8cbff545d23afc19c1",
  ],
  [
    "97aadd38-22c0-488a-96a9-30bb674ce3d4",
    "bullet_list",
    171,
    201,
    "0d1b86ac5a0d972926b4341d08bf1864eb7394b004b2b95542d1140c4b909058",
  ],
  [
    "afd085b1-0df8-4d54-9a71-055d37f318cf",
    "paragraph",
    173,
    186,
    "f73e308f5bbd719df5a7d7959b6bfbe60515de9a7d8a04ca3725fcc721db5b8d",
  ],
  [
    "ee1d2402-6a62-4054-9ef2-5bb3681b2cbc",
    "paragraph",
    189,
    201,
    "cea8250b5ab685c71016ad1be9180a6af3e6166ee2a79ed77fc6b61892df9fa7",
  ],
] as const;

/** Where the runbook's ask block stands in `DOCUMENT_BLOCKS`. */
const DOCUMENT_BLOCK_AT = DOCUMENT_BLOCKS.findIndex(([id]) => id === DOCUMENT_BLOCK);

function documentBlocks() {
  return artifactBlocks(
    DOCUMENT_BLOCKS.map(([id, type, from, to, token], at) => ({
      id,
      type,
      from,
      to,
      token: `sha256:${token}`,
      references: { comments: 0, asks: 0 },
      ...(id === DOCUMENT_BLOCK ? { attributes: ASK_ATTRIBUTES } : {}),
      embedding: at <= DOCUMENT_BLOCK_AT ? "pending" : "none",
    }))
  );
}

const DOCUMENT_BLOCK_COMPARISONS = textBlockComparisons(
  documentBlocks().body,
  (block) => block.id === DOCUMENT_BLOCK
);

/** The drawer's runbook card reads its question with its writer's marks (`useBlockQuestion`).
 *  Unlike the plain text read, this request sends `blocks=true` and no `Dispatch-Asks` header. */
export const inboxReadingPaneDocumentTextWithBlocks = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-document-text-with-blocks",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "inbox-reading-pane-document-text"),
      asks: [{ block_id: DOCUMENT_BLOCK, state: "open" }],
      blocks: documentBlocks().body,
      token: "sha256:9dcc1a6230938d35e3e842a69cbcdca1158880437095d140c9e24054016e7ed9",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/asks" },
    { kind: "value", pointer: "/unsettled" },
    { kind: "value", pointer: "/version" },
    ...DOCUMENT_BLOCK_COMPARISONS.compare,
  ],
  minted: ["/token", ...DOCUMENT_BLOCK_COMPARISONS.minted],
  path: (ids) => `/api/v1/artifacts/${ids.documentId}/text`,
  query: { blocks: "true" },
});

/** The reader's read of the spec before the page marks it: no version read. */
export const inboxReadingPaneDecisionDocumentRead = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-document-read",
  answer: (ids) =>
    meDocumentRead({ artifact_id: ids.decisionSpecId, version: null, read_at: null }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/read_at" },
  ],
  path: (ids) => `/api/v1/me/documents/${ids.decisionSpecId}/read`,
});

/** The decision block's ask read on its own, as the block's card on the spec reads it. */
export const inboxReadingPaneDecisionAsk = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-decision-ask",
  answer: (ids) => askThread({ ask: decisionAsk(ids), ...thread([]) }),
  compare: [
    { kind: "value", pointer: "/ask/id" },
    { kind: "value", pointer: "/ask/block_id" },
    { kind: "value", pointer: "/ask/state" },
    { kind: "value", pointer: "/ask/question_tree" },
    { kind: "value", pointer: "/ask/options/0/label_tree" },
    { kind: "value", pointer: "/ask/options/1/label_tree" },
    { kind: "length", pointer: "/followers" },
  ],
  minted: ["/ask/created_at", "/ask/opened_event_id"],
  path: (ids) => `/api/v1/asks/${ids.decisionAskId}`,
});

/** A version of `PANE-2`'s spec the session wrote, which an approval card marks. */
function approvalVersion(
  number: number,
  text: "inbox-reading-pane-approval-version-3" | "inbox-reading-pane-approval-version-4",
  summary: string,
  created: string,
  size: number,
  sha256: string
) {
  return artifactVersion({
    ...textWithTree("markdown", text),
    number,
    named: true,
    summary,
    authors: [SESSION],
    created_at: created,
    size,
    sha256,
  });
}

/** What the approval request's marks are drawn against: the version approved last. */
export const inboxReadingPaneApprovalVersion3 = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-approval-version-3",
  answer: () =>
    approvalVersion(
      3,
      "inbox-reading-pane-approval-version-3",
      "Drop the placeholder",
      "2026-12-04T17:56:42.369169Z",
      1641,
      "c4e29cd5583229931ef16ed031bd6689a3e630d67f94bde3f4053f7b862cefdc"
    ),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/number" },
  ],
  minted: ["/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.approvalArtifactId}/versions/3`,
});

/** The version the approval request names, whose changes the card and the column mark. */
export const inboxReadingPaneApprovalVersion4 = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-approval-version-4",
  answer: () =>
    approvalVersion(
      4,
      "inbox-reading-pane-approval-version-4",
      "The mirror-first rollout",
      "2026-12-04T17:56:42.426806Z",
      1578,
      "3dbc256416759b3f5ba2a0e04529ca636d2936b083d79115d22450bb306c04df"
    ),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/number" },
  ],
  minted: ["/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.approvalArtifactId}/versions/4`,
});

/** `PANE-2`'s spec as the column reads it once it settles on the approval request: four versions,
 *  the last approval at version 3 and the request open at 4 (`api/reviews.go#applyApprovals`). The
 *  entry compares what the column needs to open the request. */
export const inboxReadingPaneApprovalSpec = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-approval-spec",
  answer: (ids) =>
    artifact({
      id: ids.approvalArtifactId,
      issue_key: ids.approvalIssueKey,
      project: "PANE",
      ref_key: `${ids.approvalIssueKey}/spec`,
      created_by: alice,
      created_at: "2026-12-04T17:56:42.302421Z",
      versions: [
        {
          number: 1,
          named: false,
          summary: null,
          authors: [alice],
          created_at: "2026-12-04T17:56:42.301936Z",
          size: 52,
        },
        {
          number: 2,
          named: true,
          summary: "The rollout body",
          authors: [SESSION],
          created_at: "2026-12-04T17:56:42.33901Z",
          size: 1676,
        },
        {
          number: 3,
          named: true,
          summary: "Drop the placeholder",
          authors: [SESSION],
          created_at: "2026-12-04T17:56:42.369169Z",
          size: 1641,
        },
        {
          number: 4,
          named: true,
          summary: "The mirror-first rollout",
          authors: [SESSION],
          created_at: "2026-12-04T17:56:42.426806Z",
          size: 1578,
        },
      ],
      approval: {
        state: "awaiting",
        latest_version: 4,
        carries_version: null,
        version: 3,
        by: alice,
        at: APPROVED_AT,
        ask_id: ids.approvalAskId,
        requested_by: SESSION,
        waiting_on: "human",
      },
    }),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "length", pointer: "/versions" },
    { kind: "value", pointer: "/approval/state" },
    { kind: "value", pointer: "/approval/latest_version" },
    { kind: "value", pointer: "/approval/version" },
  ],
  minted: [
    "/created_at",
    "/approval/at",
    ...[0, 1, 2, 3].map((at) => `/versions/${at}/created_at`),
  ],
  path: (ids) => `/api/v1/artifacts/${ids.approvalArtifactId}`,
});

/** `PANE-3`'s spec as the column reads it once it settles on the first request: one version,
 *  awaiting its first approval. */
export const inboxReadingPaneLeaseSpec = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-lease-spec",
  answer: (ids) =>
    artifact({
      id: ids.firstApprovalArtifactId,
      issue_key: ids.leaseIssueKey,
      project: "PANE",
      ref_key: `${ids.leaseIssueKey}/spec`,
      created_by: alice,
      created_at: "2026-12-04T17:56:42.305215Z",
      versions: [
        {
          number: 1,
          named: false,
          summary: null,
          authors: [alice],
          created_at: "2026-12-04T17:56:42.304811Z",
          size: 74,
        },
      ],
      approval: {
        state: "awaiting",
        latest_version: 1,
        carries_version: null,
        ask_id: ids.firstApprovalAskId,
        requested_by: SESSION,
        waiting_on: "human",
      },
    }),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "length", pointer: "/versions" },
    { kind: "value", pointer: "/approval/state" },
    { kind: "value", pointer: "/approval/latest_version" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.firstApprovalArtifactId}`,
});

/** The version the first request names, which the column draws with no approval to mark it
 *  against. */
export const inboxReadingPaneLeaseVersion1 = defineGetEntry(inboxReadingPaneState, {
  id: "inbox-reading-pane-lease-version-1",
  answer: () =>
    artifactVersion({
      ...textWithTree("markdown", "inbox-reading-pane-lease-version-1"),
      number: 1,
      named: false,
      summary: null,
      authors: [alice],
      created_at: "2026-12-04T17:56:42.304811Z",
      size: 74,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/number" },
  ],
  minted: ["/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.firstApprovalArtifactId}/versions/1`,
});

export const inboxReadingPaneInventory: readonly InventoryEntry[] = [
  inboxReadingPaneInbox,
  inboxReadingPaneProjects,
  inboxReadingPaneAsksWaitingCount,
  inboxReadingPaneAgentStates,
  inboxReadingPaneArchitectureSources,
  inboxReadingPaneDecisionSubscribers,
  inboxReadingPaneApprovalSubscribers,
  inboxReadingPaneLeaseSubscribers,
  inboxReadingPaneAnchoredSubscribers,
  inboxReadingPanePlainSubscribers,
  inboxReadingPaneDocumentSubscribers,
  inboxReadingPaneDecisionIssue,
  inboxReadingPaneDecisionIssueAsks,
  inboxReadingPaneDecisionIssueComments,
  inboxReadingPaneDecisionIssueCoverage,
  inboxReadingPaneDecisionIssueDecisions,
  inboxReadingPaneDecisionSpec,
  inboxReadingPaneDecisionSpecBlocks,
  inboxReadingPaneDecisionSpecText,
  inboxReadingPaneDecisionSpecTextWithBlocks,
  inboxReadingPaneDocumentTextWithBlocks,
  inboxReadingPaneDecisionDocumentRead,
  inboxReadingPaneDecisionAsk,
  inboxReadingPaneApprovalVersion3,
  inboxReadingPaneApprovalVersion4,
  inboxReadingPaneApprovalSpec,
  inboxReadingPaneLeaseSpec,
  inboxReadingPaneLeaseVersion1,
];
