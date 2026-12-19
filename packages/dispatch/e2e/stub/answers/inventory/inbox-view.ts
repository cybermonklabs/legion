/** Inventory entries for `e2e/inbox-view.stub.e2e.ts`: the eleven rows of `seedEveryField`
 *  (`states/inbox-view.ts`) as the Inbox's two lists answer them, the projects and people the
 *  Filter bar offers, and what the reading column reads of the question and of the decision block
 *  it opens on.
 *
 *  The shell's reads that name no id (whoami, the credential requests, the pinned issues and the
 *  priorities) are the smoke family's, and `CORE-1`'s subscribers, which the first question's card
 *  reads, theme's (`rows/inbox-view.ts`). */
import { agentStates, agents, meAgentsState } from "../builders/agents";
import { artifact, artifactBlocks, artifactText } from "../builders/artifacts";
import { asksWaitingCount, askThread, issueAsks } from "../builders/asks";
import { inbox, meReplies } from "../builders/inbox";
import { issueDetail } from "../builders/issues";
import { projects } from "../builders/projects";
import { users } from "../builders/users";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { inboxViewState } from "../states/inbox-view";
import { textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import {
  agentThreadRow,
  alice,
  approvalRow,
  askRowCompare,
  askRowMinted,
  decisionRow,
  openQuestion,
  quietThread,
  replyThreadRow,
  sessionAuthor,
  threadRowCompare,
  threadRowMinted,
} from "./inbox-shapes";

const DECISION_BLOCK = "rollout-order";

const TIMES = {
  core: "2026-12-04T17:57:15.032958Z",
  mirror: "2026-12-04T17:57:15.037138Z",
  decisionIssue: "2026-12-04T17:57:15.177808Z",
  decisionSpec: "2026-12-04T17:57:15.178063Z",
  commentRoot: "2026-12-04T17:57:15.611379Z",
  messageRoot: "2026-12-04T17:57:15.634009Z",
  sessionActive: "2026-12-04T17:57:15.672689Z",
} as const;

/** The decision block's question as the server holds it on its own: the Inbox's row without the
 *  issue, the priority and the thread the Inbox adds. */
function decisionAsk(ids: IdMap) {
  const {
    issue: _issue,
    priority: _priority,
    resolved_priority: _resolved,
    priority_from: _from,
    last_reply: _reply,
    snoozed_until: _snoozed,
    thread: _thread,
    ...ask
  } = decisionRow({
    id: ids.decisionAsk,
    issueKey: ids.decisionIssue,
    title: "Rollout order",
    specId: ids.decisionSpec,
    blockId: DECISION_BLOCK,
    created: ids.decisionAt,
    openedEvent: 22,
    priority: 1,
  });
  return ask;
}

/** The asks of the eleven rows, as the server orders them: by priority, then the person's turn
 *  before the session's, then the newest first. */
export const inboxViewInbox = defineGetEntry(inboxViewState, {
  id: "inbox-view-inbox",
  answer: (ids) => {
    const fromSession = sessionAuthor(ids.sessionId);
    const handed = openQuestion({
      id: ids.leaseAsk,
      issueKey: ids.leaseIssue,
      title: "Lease handover",
      question: "inbox-threads-lease-question",
      author: fromSession,
      created: "2026-12-04T17:57:15.104175Z",
      openedEvent: 12,
      assignee: "bob",
      person: "bob",
      priority: 2,
      urgency: "low",
      waitingOn: "agent",
    });
    return inbox([
      openQuestion({
        id: ids.ledgerAsk,
        issueKey: ids.ledgerIssue,
        title: "Ledger rollout",
        question: "inbox-view-ledger-question",
        author: fromSession,
        created: ids.ledgerAt,
        openedEvent: 5,
        priority: 0,
        urgency: "blocking",
      }),
      decisionRow({
        id: ids.decisionAsk,
        issueKey: ids.decisionIssue,
        title: "Rollout order",
        specId: ids.decisionSpec,
        blockId: DECISION_BLOCK,
        created: ids.decisionAt,
        openedEvent: 22,
        priority: 1,
      }),
      openQuestion({
        id: ids.retriesAsk,
        issueKey: ids.retriesIssue,
        title: "Mirror retries",
        question: "inbox-view-retries-question",
        author: fromSession,
        created: ids.retriesAt,
        openedEvent: 8,
        priority: 1,
        urgency: "high",
      }),
      approvalRow({
        id: ids.approvalAsk,
        issueKey: ids.approvalIssue,
        title: "Window size",
        specId: ids.approvalSpec,
        question: "inbox-view-approval-question",
        created: ids.approvalAt,
        openedEvent: 25,
        sessionId: ids.sessionId,
        priority: 2,
      }),
      {
        ...handed,
        last_reply: { author: fromSession, created_at: ids.leaseAt },
        thread: {
          ...handed.thread,
          replies: [
            {
              id: ids.leaseReply,
              issue_key: ids.leaseIssue,
              artifact_id: null,
              author: fromSession,
              ...textWithTree("body", "inbox-view-handed-reply"),
              anchor: null,
              reply_to: null,
              answers: null,
              ask_id: ids.leaseAsk,
              turn: "agent" as const,
              resolved: false,
              resolved_by: null,
              resolved_at: null,
              edited_at: null,
              deleted_at: null,
              deleted_by: null,
              suggestion: null,
              created_at: ids.leaseAt,
              mentions: [],
              deliveries: [],
              reply_block: null,
            },
          ],
        },
      },
      openQuestion({
        id: ids.clockAsk,
        issueKey: ids.clockIssue,
        title: "Clock drift",
        question: "inbox-view-clock-question",
        author: fromSession,
        created: ids.clockAt,
        openedEvent: 16,
        priority: 3,
      }),
      openQuestion({
        id: ids.replayAsk,
        issueKey: ids.replayIssue,
        title: "Replay budget",
        question: "inbox-view-replay-question",
        author: fromSession,
        created: ids.replayAt,
        openedEvent: 19,
        assignee: "carol",
        person: "carol",
      }),
    ]);
  },
  compare: [
    { kind: "length", pointer: "" },
    ...[0, 1, 2, 3, 4, 5, 6].flatMap((at) => [
      ...askRowCompare(at),
      { kind: "value", pointer: `/${at}/priority` } as const,
      { kind: "value", pointer: `/${at}/urgency` } as const,
      { kind: "value", pointer: `/${at}/issue/assignee` } as const,
    ]),
    { kind: "value", pointer: "/1/block_id" },
    { kind: "value", pointer: "/1/options/0/label_tree" },
    { kind: "value", pointer: "/1/options/1/label_tree" },
    { kind: "value", pointer: "/3/options/0/label_tree" },
    { kind: "value", pointer: "/3/options/0/description_tree" },
    { kind: "value", pointer: "/3/options/1/label_tree" },
    { kind: "value", pointer: "/3/options/1/description_tree" },
    { kind: "value", pointer: "/4/thread/replies/0/body_tree" },
  ],
  minted: [
    ...askRowMinted(0),
    ...askRowMinted(1, false),
    ...askRowMinted(2),
    ...askRowMinted(3),
    ...askRowMinted(4),
    "/4/last_reply/created_at",
    "/4/thread/replies/0/created_at",
    ...askRowMinted(5),
    ...askRowMinted(6),
  ],
  path: "/api/v1/inbox",
});

/** The reader's four thread rows, newest reply first: the thread already read, the Agent row,
 *  the MIRROR message thread and the P3 comment thread. */
function threadRows(ids: IdMap) {
  const fromSession = sessionAuthor(ids.sessionId);
  return [
    replyThreadRow({
      threadId: ids.readComment,
      kind: "comment",
      issueKey: ids.readIssue,
      issueTitle: "Retired note",
      subject: "inbox-view-read-root",
      replyId: ids.readReply,
      replyAuthor: fromSession,
      firstLine: "It moved to 03:00 last week.",
      replyAt: ids.readAt,
      rootAuthor: alice,
      readThrough: ids.readAt,
      read: true,
    }),
    agentThreadRow({
      threadId: ids.agentMessage,
      sessionId: ids.sessionId,
      subject: "inbox-threads-status-root",
      replyId: ids.agentReply,
      firstLine: "Green.",
      replyAt: ids.agentAt,
    }),
    replyThreadRow({
      threadId: ids.message,
      kind: "message",
      issueKey: ids.messageIssue,
      issueTitle: "Mirror runbook",
      subject: "inbox-threads-build-root",
      replyId: ids.messageReply,
      replyAuthor: fromSession,
      firstLine: "On the mirror, replaying.",
      replyAt: ids.messageAt,
      rootAuthor: alice,
      readThrough: TIMES.messageRoot,
      project: "MIRROR",
    }),
    replyThreadRow({
      threadId: ids.comment,
      kind: "comment",
      issueKey: ids.commentIssue,
      issueTitle: "Audit clock",
      subject: "inbox-threads-audit-root",
      replyId: ids.commentReply,
      replyAuthor: fromSession,
      firstLine: "Done: the clock test is green.",
      replyAt: ids.commentAt,
      rootAuthor: alice,
      readThrough: TIMES.commentRoot,
      priority: 3,
    }),
  ];
}

/** The count of the reader's unread thread rows, which the Inbox count adds: three. */
export const inboxViewCount = defineGetEntry(inboxViewState, {
  id: "inbox-view-count",
  answer: (ids) =>
    meReplies({
      rows: threadRows(ids).slice(1, 2),
      total: 3,
      limit: 1,
      offset: 0,
      as_of: "2026-12-04T17:57:15.885771Z",
    }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/limit" },
    { kind: "value", pointer: "/rows/0/subject_tree" },
  ],
  minted: ["/as_of"],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", limit: "1" },
});

/** The four thread rows of the eleven, the one already read among them. */
export const inboxViewThreads = defineGetEntry(inboxViewState, {
  id: "inbox-view-threads",
  answer: (ids) =>
    meReplies({
      rows: threadRows(ids),
      total: 4,
      limit: 0,
      offset: 0,
      as_of: "2026-12-04T17:57:15.887812Z",
    }),
  compare: [
    { kind: "length", pointer: "/rows" },
    ...[0, 1, 2, 3].flatMap((at) => [
      ...threadRowCompare(at),
      { kind: "value", pointer: `/rows/${at}/resolved_priority` } as const,
    ]),
    { kind: "value", pointer: "/rows/2/project" },
    { kind: "value", pointer: "/total" },
  ],
  minted: [
    "/as_of",
    ...threadRowMinted(0),
    ...threadRowMinted(1, true),
    ...threadRowMinted(2),
    ...threadRowMinted(3),
  ],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

/** The session's one unread reply, the Agent row's. */
export const inboxViewAgentsState = defineGetEntry(inboxViewState, {
  id: "inbox-view-agents-state",
  answer: (ids) => meAgentsState({ [ids.sessionId]: { unread_replies: 1 } }),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/me/agents/state",
});

/** The session, with the five questions and the approval request it asked open. */
export const inboxViewAgents = defineGetEntry(inboxViewState, {
  id: "inbox-view-agents",
  answer: (ids) =>
    agents([
      {
        session_id: ids.sessionId,
        title: "Release bot",
        dir: "",
        machine_id: "",
        host: "",
        roles: [],
        capabilities: ["aside", "btw", "steer"],
        last_seen: 1796407036092,
        state: "live",
        open_asks: 6,
        last_activity: TIMES.sessionActive,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/session_id" },
    { kind: "value", pointer: "/0/title" },
    { kind: "value", pointer: "/0/state" },
    { kind: "value", pointer: "/0/open_asks" },
  ],
  minted: ["/0/last_seen", "/0/last_activity"],
  path: "/api/v1/agents",
});

/** The asks part of the Inbox count: five of the open asks wait on the reader. */
export const inboxViewAsksWaitingCount = defineGetEntry(inboxViewState, {
  id: "inbox-view-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 5 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the session the rows name: live, so with no time last seen. */
export const inboxViewAgentStates = defineGetEntry(inboxViewState, {
  id: "inbox-view-agent-states",
  answer: (ids) =>
    agentStates({
      items: [
        {
          session_id: ids.sessionId,
          title: "Release bot",
          dir: "",
          machine_id: "",
          host: "",
          roles: [],
          capabilities: ["aside", "btw", "steer"],
          state: "live",
          last_seen: null,
        },
      ],
      total: 1,
    }),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/items/0/session_id" },
    { kind: "value", pointer: "/items/0/title" },
    { kind: "value", pointer: "/items/0/state" },
  ],
  path: "/api/v1/agents/states",
  query: (ids) => ({ id: ids.sessionId }),
});

/** The two projects the Project field offers, CORE with its seven asks. */
export const inboxViewProjects = defineGetEntry(inboxViewState, {
  id: "inbox-view-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 7,
        gated_steps: [],
        proven_sessions: false,
        created_at: TIMES.core,
      },
      {
        key: "MIRROR",
        name: "Mirror",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: TIMES.mirror,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/open_asks" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/1/open_asks" },
  ],
  minted: ["/0/created_at", "/1/created_at"],
  path: "/api/v1/projects",
});

/** The people the Assignee field's search offers. */
export const inboxViewUsers = defineGetEntry(inboxViewState, {
  id: "inbox-view-users",
  answer: () => users({ users: [{ login: "alice" }, { login: "bob" }, { login: "carol" }] }),
  compare: [{ kind: "value", pointer: "/users" }],
  path: "/api/v1/users",
});

/** The decision block's spec as an issue's artifacts and its own read list it. */
function decisionSpecArtifact(ids: IdMap) {
  return artifact({
    id: ids.decisionSpec,
    issue_key: ids.decisionIssue,
    project: "CORE",
    ref_key: `${ids.decisionIssue}/spec`,
    created_by: alice,
    created_at: TIMES.decisionSpec,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: TIMES.decisionIssue,
        size: 192,
      },
    ],
  }).body;
}

/** The decision block's issue, which the column reads as it opens the block: once the band above
 *  it is folded, and again after the reload with that band still folded. */
export const inboxViewDecisionIssue = defineGetEntry(inboxViewState, {
  id: "inbox-view-decision-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.decisionIssue,
      project: "CORE",
      number: 6,
      title: "Rollout order",
      status: "triage",
      priority: 1,
      resolved_priority: 1,
      priority_from: null,
      rank: "Z",
      labels: [],
      parent: null,
      blocked_by: [],
      needs: [],
      advances: [],
      advances_revision: 0,
      assignee: "alice",
      claim: null,
      components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
      external_links: [],
      route: null,
      repo: null,
      resolved_repo: null,
      due_date: null,
      created_by: alice,
      created_at: TIMES.decisionIssue,
      updated_at: ids.decisionAt,
      closed_at: null,
      primary_artifact_id: ids.decisionSpec,
      verification_artifact_id: "",
      plan_artifact_id: "",
      decisions_artifact_id: "",
      last_seq: 3,
      blocks: [],
      route_status: null,
      route_holder: null,
      route_status_reason: null,
      holder_state: null,
      last_seen: null,
      takeable_at: null,
      progress: { tasks: null, children: null },
      artifacts: [decisionSpecArtifact(ids)],
      open_asks: [{ ...decisionAsk(ids), last_reply: null }],
      children: [],
      design_gates: [],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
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
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
    "/open_asks/0/created_at",
    "/open_asks/0/opened_event_id",
  ],
  path: (ids) => `/api/v1/issues/${ids.decisionIssue}`,
});

/** The decision block's spec, which the column reads once the selection has stood still on the
 *  block (`PaneDocument.tsx#DOCUMENT_SETTLE_MS`): the band row, whose reload opens on the block,
 *  is served it (`rows/inbox-view.ts`). */
export const inboxViewDecisionSpec = defineGetEntry(inboxViewState, {
  id: "inbox-view-decision-spec",
  answer: (ids) => artifact(decisionSpecArtifact(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/issue_key" },
    { kind: "length", pointer: "/versions" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.decisionSpec}`,
});

/** The spec's text, read with the decision block's ask, as the column reads it beside the
 *  artifact. */
export const inboxViewDecisionSpecText = defineGetEntry(inboxViewState, {
  id: "inbox-view-decision-spec-text",
  answer: () =>
    artifactText({
      asks: [{ block_id: DECISION_BLOCK, state: "open" }],
      ...textWithTree("markdown", "inbox-view-decision-spec"),
      token: "sha256:9d0e53b0c1f4f62bd3c7a8e2f1d6b4a5c3e2d1f0a9b8c7d6e5f4a3b2c1d0e9f8",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/asks" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.decisionSpec}/text`,
  headers: READS_ASKS,
});

/** The spec's blocks as the server reads them out of its markdown: the heading, the paragraph,
 *  the decision block and the block's own question, list and options. Each id but the block's is
 *  the server's to mint, and each token and embedding the server's own, so the entry compares how
 *  many there are and the decision block. */
const DECISION_BLOCKS: readonly (readonly [string, string, number, number, string])[] = [
  ["3c0f6a2e-8d41-4b7a-9e15-2f6d8c4b1a07", "heading", 0, 15, "pending"],
  ["7b9e1d34-5a2c-4f86-b0d7-6e3a9c2f5b18", "paragraph", 17, 74, "pending"],
  [DECISION_BLOCK, "ask", 76, 191, "pending"],
  ["a4d8c2f1-6e3b-4a95-8c07-1b5f9e2d3a64", "paragraph", 130, 156, "none"],
  ["e2b7f5a9-3c1d-4e68-9a0b-7d4c6f8e1b25", "bullet_list", 158, 187, "none"],
  ["5f1c9e7a-2b4d-4c83-a6e0-8d3b1f7c9a52", "paragraph", 160, 172, "none"],
  ["c8a3e6b2-9d5f-4b17-8e2c-4a6d0f3b7e91", "paragraph", 175, 187, "none"],
];

export const inboxViewDecisionSpecBlocks = defineGetEntry(inboxViewState, {
  id: "inbox-view-decision-spec-blocks",
  answer: () =>
    artifactBlocks(
      DECISION_BLOCKS.map(([id, type, from, to, embedding], index) => ({
        id,
        type,
        from,
        to,
        token: `sha256:${String(index).repeat(64)}`,
        references: { comments: 0, asks: 0 },
        ...(id === DECISION_BLOCK
          ? {
              attributes: [
                { name: "urgency", value: "med", kind: "enum" },
                { name: "multiple", value: "false", kind: "bool" },
              ],
            }
          : {}),
        embedding,
      }))
    ),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/2/id" },
    { kind: "value", pointer: "/2/type" },
    { kind: "value", pointer: "/2/attributes" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.decisionSpec}/blocks`,
});

/** The issue's asks, the decision block's alone, which the drawn spec reads for its block. */
export const inboxViewDecisionIssueAsks = defineGetEntry(inboxViewState, {
  id: "inbox-view-decision-issue-asks",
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
  path: (ids) => `/api/v1/issues/${ids.decisionIssue}/asks`,
  query: { state: "all" },
});

/** The decision block's ask read on its own, as the block's card reads it: nobody follows it. */
export const inboxViewDecisionAsk = defineGetEntry(inboxViewState, {
  id: "inbox-view-decision-ask",
  answer: (ids) => askThread({ ask: decisionAsk(ids), ...quietThread([]) }),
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
  path: (ids) => `/api/v1/asks/${ids.decisionAsk}`,
});

export const inboxViewInventory: readonly InventoryEntry[] = [
  inboxViewInbox,
  inboxViewCount,
  inboxViewThreads,
  inboxViewAgentsState,
  inboxViewAgents,
  inboxViewAsksWaitingCount,
  inboxViewAgentStates,
  inboxViewProjects,
  inboxViewUsers,
  inboxViewDecisionIssue,
  inboxViewDecisionSpec,
  inboxViewDecisionSpecText,
  inboxViewDecisionSpecBlocks,
  inboxViewDecisionIssueAsks,
  inboxViewDecisionAsk,
];
