/** Inventory entries for `e2e/inbox-threads.stub.e2e.ts`: the Inbox's Reply and Agent rows beside
 *  the reader's open asks (`states/inbox-threads.ts`), with what the reading column reads of the
 *  thread it opens on, and the counts the sidebar and the compact header draw.
 *
 *  The shell's reads that name no id and answer as these states leave them (whoami, the pinned
 *  issues, the priorities, and for the two states with no credential request or no row of their
 *  own the credential requests, the Inbox and the agents' state) are the smoke family's
 *  (`rows/inbox-threads.ts`). */
import { agentMessages, agentStates, agents, meAgentsState } from "../builders/agents";
import { artifact, artifactVersion } from "../builders/artifacts";
import { asksWaitingCount, askThread, sessionAskCounts } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { credentialCapabilities, credentialRequests } from "../builders/credentials";
import { inbox, meReplies } from "../builders/inbox";
import { issueDetail, issueMessages } from "../builders/issues";
import { projects } from "../builders/projects";
import { defineGetEntry } from "../get-entry";
import {
  inboxThreadsDeletedRootState,
  inboxThreadsRepliesState,
  inboxThreadsTwelveState,
  LONG_LOGIN,
} from "../states/inbox-threads";
import { displayTree, emptyTextField, type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import {
  type Author,
  agentExchange,
  agentThreadRow,
  alice,
  approvalRow,
  askRowCompare,
  askRowMinted,
  decisionRow,
  openQuestion,
  replyThreadRow,
  sessionAuthor,
  threadRowCompare,
  threadRowMinted,
} from "./inbox-shapes";

/** The session every thread of these states is answered by (`inbox-threads.ts#THREAD_SESSION`),
 *  as the agents list and a row's author name it. */
function threadSession(ids: IdMap) {
  return {
    session_id: ids.sessionId,
    title: "Release bot",
    dir: "",
    machine_id: "",
    host: "",
    roles: [],
    capabilities: ["aside", "btw", "steer"],
    state: "live" as const,
  };
}

/** The session's state, which a row that names it reads: live, so with no time last seen. */
function sessionStates(ids: IdMap) {
  return agentStates({ items: [{ ...threadSession(ids), last_seen: null }], total: 1 });
}

const SESSION_STATES_COMPARE = [
  { kind: "length", pointer: "/items" },
  { kind: "value", pointer: "/total" },
  { kind: "value", pointer: "/items/0/session_id" },
  { kind: "value", pointer: "/items/0/title" },
  { kind: "value", pointer: "/items/0/state" },
] as const;

/** The agents list's one session, whose open asks are the questions it asked. */
function sessionList(openAsks: number, lastSeen: number, lastActivity: string) {
  return (ids: IdMap) =>
    agents([
      {
        ...threadSession(ids),
        last_seen: lastSeen,
        open_asks: openAsks,
        last_activity: lastActivity,
      },
    ]);
}

const SESSION_COMPARE = [
  { kind: "length", pointer: "" },
  { kind: "value", pointer: "/0/session_id" },
  { kind: "value", pointer: "/0/title" },
  { kind: "value", pointer: "/0/state" },
  { kind: "value", pointer: "/0/open_asks" },
] as const;

/** The project the asks are counted under. */
function coreProject(openAsks: number, created: string) {
  return () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: openAsks,
        gated_steps: [],
        proven_sessions: false,
        created_at: created,
      },
    ]);
}

const PROJECT_COMPARE = [
  { kind: "length", pointer: "" },
  { kind: "value", pointer: "/0/key" },
  { kind: "value", pointer: "/0/name" },
  { kind: "value", pointer: "/0/open_asks" },
] as const;

// ---------------------------------------------------------------------------
// inbox-threads-replies: two questions, one credential request, three threads.
// ---------------------------------------------------------------------------

const REPLIES_TIMES = {
  ledgerAsk: "2026-12-04T17:57:04.03327Z",
  mirrorAsk: "2026-12-04T17:57:04.052568Z",
  requested: "2026-12-04T17:57:04.061Z",
  commentRoot: "2026-12-04T17:57:04.072675Z",
  commentReply: "2026-12-04T17:57:04.078829Z",
  messageIssue: "2026-12-04T17:57:04.085368Z",
  messageSpec: "2026-12-04T17:57:04.085807Z",
  messageRoot: "2026-12-04T17:57:04.094946Z",
  messageReply: "2026-12-04T17:57:04.100404Z",
  agentReply: "2026-12-04T17:57:04.114976Z",
  project: "2026-12-04T17:57:04.018486Z",
} as const;

/** The reader's thread rows, newest reply first: the Agent row, the issue message, the comment. */
function repliesThreadRows(ids: IdMap) {
  return [
    agentThreadRow({
      threadId: ids.agentMessage,
      sessionId: ids.sessionId,
      subject: "inbox-threads-status-root",
      replyId: ids.agentReply,
      firstLine: "Green.",
      replyAt: REPLIES_TIMES.agentReply,
    }),
    replyThreadRow({
      threadId: ids.message,
      kind: "message",
      issueKey: ids.messageIssue,
      issueTitle: "Build status",
      subject: "inbox-threads-build-root",
      replyId: ids.messageReply,
      replyAuthor: sessionAuthor(ids.sessionId),
      firstLine: "On the mirror, replaying.",
      replyAt: REPLIES_TIMES.messageReply,
      rootAuthor: alice,
      readThrough: REPLIES_TIMES.messageRoot,
    }),
    replyThreadRow({
      threadId: ids.comment,
      kind: "comment",
      issueKey: ids.commentIssue,
      issueTitle: "Audit clock",
      subject: "inbox-threads-audit-root",
      replyId: ids.commentReply,
      replyAuthor: sessionAuthor(ids.sessionId),
      firstLine: "Done: the clock test is green.",
      replyAt: REPLIES_TIMES.commentReply,
      rootAuthor: alice,
      readThrough: REPLIES_TIMES.commentRoot,
    }),
  ];
}

/** The reader's Inbox: the two questions the session asked, newest first. */
export const inboxThreadsRepliesInbox = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-inbox",
  answer: (ids) =>
    inbox([
      openQuestion({
        id: ids.mirrorAsk,
        issueKey: ids.mirrorIssue,
        title: "Mirror retries",
        question: "inbox-threads-mirror-question",
        author: sessionAuthor(ids.sessionId),
        created: REPLIES_TIMES.mirrorAsk,
        openedEvent: 5,
      }),
      openQuestion({
        id: ids.ledgerAsk,
        issueKey: ids.ledgerIssue,
        title: "Ledger rollout",
        question: "inbox-threads-ledger-question",
        author: sessionAuthor(ids.sessionId),
        created: REPLIES_TIMES.ledgerAsk,
        openedEvent: 3,
      }),
    ]),
  compare: [{ kind: "length", pointer: "" }, ...askRowCompare(0), ...askRowCompare(1)],
  minted: [...askRowMinted(0), ...askRowMinted(1)],
  path: "/api/v1/inbox",
});

/** The one credential request waiting on the reader, which the Inbox count holds. */
export const inboxThreadsRepliesCredentialRequests = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-credential-requests",
  answer: () =>
    credentialRequests({
      pending: [
        {
          approve_url: "https://secrets.internal.example/approve/record-alice",
          dispatch_scopes: null,
          identifiers: ["LEDGER_API_KEY"],
          kind: "agent_secret",
          reason: "",
          record_id: "record-alice",
          requested_at: REPLIES_TIMES.requested,
          session: { enrollment: null, request: null },
        },
      ],
    }),
  compare: [
    { kind: "length", pointer: "/pending" },
    { kind: "value", pointer: "/pending/0/record_id" },
    { kind: "value", pointer: "/pending/0/identifiers" },
  ],
  minted: ["/pending/0/requested_at"],
  path: "/api/v1/credential-requests",
  query: { approver: "me" },
});

/** What the credential requests' section may offer beside the pending request. */
export const inboxThreadsRepliesCredentialCapabilities = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-credential-capabilities",
  answer: () => credentialCapabilities(),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/credentials/capabilities",
});

/** The Agents page's one session, with the two questions it asked open. */
export const inboxThreadsRepliesAgents = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-agents",
  answer: sessionList(2, 1796407024555, REPLIES_TIMES.agentReply),
  compare: SESSION_COMPARE,
  minted: ["/0/last_seen", "/0/last_activity"],
  path: "/api/v1/agents",
});

/** The session's one unread reply to the reader's one-off message. */
export const inboxThreadsRepliesAgentsState = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-agents-state",
  answer: (ids) => meAgentsState({ [ids.sessionId]: { unread_replies: 1 } }),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/me/agents/state",
});

/** The count of the reader's thread rows, which the Inbox count adds: three. */
export const inboxThreadsRepliesCount = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-count",
  answer: (ids) =>
    meReplies({
      rows: repliesThreadRows(ids).slice(0, 1),
      total: 3,
      limit: 1,
      offset: 0,
      as_of: "2026-12-04T17:57:04.340462Z",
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

/** The reader's three thread rows, which `?type=reply` narrows to the issue message and the
 *  comment thread. */
export const inboxThreadsRepliesThreads = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-threads",
  answer: (ids) =>
    meReplies({
      rows: repliesThreadRows(ids),
      total: 3,
      limit: 0,
      offset: 0,
      as_of: "2026-12-04T17:57:04.443746Z",
    }),
  compare: [
    { kind: "length", pointer: "/rows" },
    ...threadRowCompare(0),
    ...threadRowCompare(1),
    ...threadRowCompare(2),
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of", ...threadRowMinted(0, true), ...threadRowMinted(1), ...threadRowMinted(2)],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

/** The project the two questions are counted under. */
export const inboxThreadsRepliesProjects = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-projects",
  answer: coreProject(2, REPLIES_TIMES.project),
  compare: PROJECT_COMPARE,
  minted: ["/0/created_at"],
  path: "/api/v1/projects",
});

/** The asks part of the Inbox count: the two questions wait on the reader. */
export const inboxThreadsRepliesAsksWaitingCount = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 2 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the session the rows name: live. */
export const inboxThreadsRepliesAgentStates = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-agent-states",
  answer: sessionStates,
  compare: SESSION_STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: (ids) => ({ id: ids.sessionId }),
});

/** Each session's counts of the open asks it wrote: the session's two questions, on `CORE-1` and
 *  `CORE-2`, wait on the reader. */
export const inboxThreadsRepliesSessionAskCounts = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-session-ask-counts",
  answer: (ids) =>
    sessionAskCounts({
      sessions: [
        {
          session_id: ids.sessionId,
          waiting_on_you: 2,
          waiting_on_agent: 0,
          issue_keys: [ids.ledgerIssue, ids.mirrorIssue],
        },
      ],
    }),
  compare: [
    { kind: "length", pointer: "/sessions" },
    { kind: "value", pointer: "/sessions/0/session_id" },
    { kind: "value", pointer: "/sessions/0/waiting_on_you" },
    { kind: "value", pointer: "/sessions/0/waiting_on_agent" },
    { kind: "value", pointer: "/sessions/0/issue_keys" },
  ],
  path: "/api/v1/me/asks/by-session",
});

/** An issue the reader started a thread on, as the reading column reads it when it opens that
 *  thread: alice's issue in triage, assigned to her as the server assigns an issue's creator, with
 *  its draft spec at version 1. */
function threadIssue(o: {
  readonly key: string;
  readonly number: number;
  readonly title: string;
  readonly specId: string;
  readonly created: string;
  readonly specCreated: string;
  readonly updated: string;
}) {
  return issueDetail({
    key: o.key,
    project: "CORE",
    number: o.number,
    title: o.title,
    status: "triage",
    priority: null,
    resolved_priority: null,
    priority_from: null,
    rank: "X",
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
    created_at: o.created,
    updated_at: o.updated,
    closed_at: null,
    primary_artifact_id: o.specId,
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
    artifacts: [
      {
        id: o.specId,
        issue_key: o.key,
        project: "CORE",
        session_id: null,
        ref_key: `${o.key}/spec`,
        slug: "spec",
        name: "spec.md",
        kind: "doc",
        primary: true,
        created_by: alice,
        created_at: o.specCreated,
        versions: [
          {
            number: 1,
            named: false,
            summary: null,
            authors: [alice],
            created_at: o.created,
            size: 0,
          },
        ],
        approval: { state: "draft", latest_version: 1, carries_version: null },
      },
    ],
    open_asks: [],
    children: [],
    design_gates: [],
    referenced_by_count: 1,
  });
}

/** What a thread's issue is compared by, and what the server mints of it. */
const THREAD_ISSUE_COMPARE = [
  { kind: "value", pointer: "/key" },
  { kind: "value", pointer: "/title" },
  { kind: "value", pointer: "/assignee" },
  { kind: "value", pointer: "/needs" },
] as const;
const THREAD_ISSUE_MINTED = [
  "/created_at",
  "/updated_at",
  "/last_seq",
  "/artifacts/0/created_at",
  "/artifacts/0/versions/0/created_at",
];

/** The issue the message thread stands on, which the reading column reads as it opens the
 *  thread: the column's first row under `?type=reply`, its reply the newest. */
export const inboxThreadsRepliesMessageIssue = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-message-issue",
  answer: (ids) =>
    threadIssue({
      key: ids.messageIssue,
      number: 4,
      title: "Build status",
      specId: ids.messageSpec,
      created: REPLIES_TIMES.messageIssue,
      specCreated: REPLIES_TIMES.messageSpec,
      updated: REPLIES_TIMES.messageReply,
    }),
  compare: THREAD_ISSUE_COMPARE,
  minted: THREAD_ISSUE_MINTED,
  path: (ids) => `/api/v1/issues/${ids.messageIssue}`,
});

/** The message thread the column draws: the reader's question and the session's reply. */
export const inboxThreadsRepliesMessages = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-messages",
  answer: (ids) =>
    issueMessages([
      {
        message: {
          id: ids.message,
          issue_key: ids.messageIssue,
          author: alice,
          ...textWithTree("body", "inbox-threads-build-root"),
          target: null,
          in_reply_to: null,
          broadcast_id: null,
          created_at: REPLIES_TIMES.messageRoot,
          edited_at: null,
          deleted_at: null,
          deleted_by: null,
          deliveries: [],
          reply_block: null,
        },
        replies: [
          {
            id: ids.messageReply,
            issue_key: ids.messageIssue,
            author: sessionAuthor(ids.sessionId),
            ...textWithTree("body", "inbox-threads-replaying-reply"),
            target: null,
            in_reply_to: ids.message,
            broadcast_id: null,
            created_at: REPLIES_TIMES.messageReply,
            edited_at: null,
            deleted_at: null,
            deleted_by: null,
            deliveries: [],
            reply_block: null,
          },
        ],
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/message/id" },
    { kind: "value", pointer: "/0/message/body" },
    { kind: "value", pointer: "/0/message/body_tree" },
    { kind: "length", pointer: "/0/replies" },
    { kind: "value", pointer: "/0/replies/0/id" },
    { kind: "value", pointer: "/0/replies/0/body" },
    { kind: "value", pointer: "/0/replies/0/body_tree" },
  ],
  minted: ["/0/message/created_at", "/0/replies/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.messageIssue}/messages`,
});

/** The issue's unread set, which the thread's read mark reads to know the thread is unread. */
export const inboxThreadsRepliesMessageUnread = defineGetEntry(inboxThreadsRepliesState, {
  id: "inbox-threads-replies-message-unread",
  answer: (ids) =>
    meReplies({
      rows: repliesThreadRows(ids).slice(1, 2),
      total: 1,
      limit: 200,
      offset: 0,
      as_of: "2026-12-04T17:57:04.523931Z",
    }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/rows/0/thread_id" },
    { kind: "value", pointer: "/rows/0/unread" },
    { kind: "value", pointer: "/rows/0/subject_tree" },
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: (ids) => ({ issue: ids.messageIssue, limit: "200" }),
});

// ---------------------------------------------------------------------------
// inbox-threads-twelve: `inbox-threads.ts#seedTwelve`.
// ---------------------------------------------------------------------------

const TWELVE_TIMES = {
  leaseAsk: "2026-12-04T17:57:04.976795Z",
  retryAsk: "2026-12-04T17:57:04.995364Z",
  decisionAsk: "2026-12-04T17:57:05.265277Z",
  runbookSpec: "2026-12-04T17:57:05.40655Z",
  runbookApproval: "2026-12-04T17:57:05.414056Z",
  clockSpec: "2026-12-04T17:57:05.430391Z",
  clockApproval: "2026-12-04T17:57:05.438499Z",
  auditRoot: "2026-12-04T17:57:05.458936Z",
  auditReply: "2026-12-04T17:57:05.465027Z",
  renewalRoot: "2026-12-04T17:57:05.482557Z",
  renewalReply: "2026-12-04T17:57:05.488756Z",
  buildRoot: "2026-12-04T17:57:05.504688Z",
  buildReply: "2026-12-04T17:57:05.509801Z",
  windowAsk: "2026-12-04T17:57:05.52941Z",
  windowAnswer: "2026-12-04T17:57:05.541322Z",
  windowReply: "2026-12-04T17:57:05.549674Z",
  statusRoot: "2026-12-04T17:57:05.555518Z",
  statusReply: "2026-12-04T17:57:05.563966Z",
  broadcastRoot: "2026-12-04T17:57:05.570008Z",
  broadcastReply: "2026-12-04T17:57:05.575394Z",
  steerRoot: "2026-12-04T17:57:05.58314Z",
  steerReply: "2026-12-04T17:57:05.591973Z",
  acceptedRoot: "2026-12-04T17:57:05.598489Z",
  accepted: "2026-12-04T17:57:05.605507Z",
  acceptedReply: "2026-12-04T17:57:05.60913Z",
  project: "2026-12-04T17:57:04.962365Z",
} as const;

/** The reader's twelve rows' thread half, newest reply first: three Agent rows, then the
 *  answered ask's thread, the issue message and the two comment threads. */
function twelveThreadRows(ids: IdMap) {
  const fromSession = sessionAuthor(ids.sessionId);
  return [
    agentThreadRow({
      threadId: ids.steerMessage,
      sessionId: ids.sessionId,
      subject: "inbox-threads-steer-root",
      replyId: ids.steerReply,
      firstLine: "Holding.",
      replyAt: TWELVE_TIMES.steerReply,
    }),
    agentThreadRow({
      threadId: ids.broadcastMessage,
      sessionId: ids.sessionId,
      subject: "inbox-threads-broadcast-root",
      replyId: ids.broadcastReply,
      firstLine: "Standing by.",
      replyAt: TWELVE_TIMES.broadcastReply,
    }),
    agentThreadRow({
      threadId: ids.statusMessage,
      sessionId: ids.sessionId,
      subject: "inbox-threads-status-root",
      replyId: ids.statusReply,
      firstLine: "Green.",
      replyAt: TWELVE_TIMES.statusReply,
    }),
    replyThreadRow({
      threadId: ids.askThread,
      kind: "ask",
      askType: "question",
      issueKey: ids.windowIssue,
      issueTitle: "Window size",
      subject: "threads-order-block-question",
      replyId: ids.askReply,
      replyAuthor: fromSession,
      firstLine: "Replaying the last hour now.",
      replyAt: TWELVE_TIMES.windowReply,
      rootAuthor: fromSession,
      readThrough: TWELVE_TIMES.windowAnswer,
    }),
    replyThreadRow({
      threadId: ids.buildMessage,
      kind: "message",
      issueKey: ids.buildIssue,
      issueTitle: "Build status",
      subject: "inbox-threads-build-root",
      replyId: ids.buildReply,
      replyAuthor: fromSession,
      firstLine: "On the mirror.",
      replyAt: TWELVE_TIMES.buildReply,
      rootAuthor: alice,
      readThrough: TWELVE_TIMES.buildRoot,
    }),
    replyThreadRow({
      threadId: ids.renewalComment,
      kind: "comment",
      issueKey: ids.renewalIssue,
      issueTitle: "Lease renewal",
      subject: "inbox-threads-renewal-root",
      replyId: ids.renewalReply,
      replyAuthor: fromSession,
      firstLine: "It renews once an hour now.",
      replyAt: TWELVE_TIMES.renewalReply,
      rootAuthor: alice,
      readThrough: TWELVE_TIMES.renewalRoot,
    }),
    replyThreadRow({
      threadId: ids.auditComment,
      kind: "comment",
      issueKey: ids.auditIssue,
      issueTitle: "Audit clock",
      subject: "inbox-threads-audit-root",
      replyId: ids.auditReply,
      replyAuthor: fromSession,
      firstLine: "Done: the clock test is green.",
      replyAt: TWELVE_TIMES.auditReply,
      rootAuthor: alice,
      readThrough: TWELVE_TIMES.auditRoot,
    }),
  ];
}

/** The ask half of the twelve rows, newest first: the two approval requests, the decision block
 *  of the rollout spec, and the two questions. */
export const inboxThreadsTwelveInbox = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-inbox",
  answer: (ids) =>
    inbox([
      approvalRow({
        id: ids.clockApproval,
        issueKey: ids.clockIssue,
        title: "Clock drift",
        specId: ids.clockSpec,
        question: "inbox-threads-clock-approval-question",
        created: TWELVE_TIMES.clockApproval,
        openedEvent: 11,
        sessionId: ids.sessionId,
      }),
      approvalRow({
        id: ids.runbookApproval,
        issueKey: ids.runbookIssue,
        title: "Mirror runbook",
        specId: ids.runbookSpec,
        question: "inbox-threads-runbook-approval-question",
        created: TWELVE_TIMES.runbookApproval,
        openedEvent: 9,
        sessionId: ids.sessionId,
      }),
      decisionRow({
        id: ids.decisionAsk,
        issueKey: ids.decisionIssue,
        title: "Rollout order",
        specId: ids.decisionSpec,
        blockId: "ledger-order",
        created: TWELVE_TIMES.decisionAsk,
        openedEvent: 7,
      }),
      openQuestion({
        id: ids.retryAsk,
        issueKey: ids.retryIssue,
        title: "Retry budget",
        question: "inbox-threads-retry-question",
        author: sessionAuthor(ids.sessionId),
        created: TWELVE_TIMES.retryAsk,
        openedEvent: 5,
      }),
      openQuestion({
        id: ids.leaseAsk,
        issueKey: ids.leaseIssue,
        title: "Lease handover",
        question: "inbox-threads-lease-question",
        author: sessionAuthor(ids.sessionId),
        created: TWELVE_TIMES.leaseAsk,
        openedEvent: 3,
      }),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...askRowCompare(0),
    ...askRowCompare(1),
    ...askRowCompare(2),
    { kind: "value", pointer: "/2/block_id" },
    ...askRowCompare(3),
    ...askRowCompare(4),
    ...[0, 1].flatMap((at) => [
      { kind: "value", pointer: `/${at}/options/0/label_tree` } as const,
      { kind: "value", pointer: `/${at}/options/0/description_tree` } as const,
      { kind: "value", pointer: `/${at}/options/1/label_tree` } as const,
      { kind: "value", pointer: `/${at}/options/1/description_tree` } as const,
    ]),
    { kind: "value", pointer: "/2/options/0/label_tree" },
    { kind: "value", pointer: "/2/options/1/label_tree" },
  ],
  minted: [
    ...askRowMinted(0),
    ...askRowMinted(1),
    ...askRowMinted(2, false),
    ...askRowMinted(3),
    ...askRowMinted(4),
  ],
  path: "/api/v1/inbox",
});

/** The count of the reader's thread rows, which the Inbox count adds: seven. */
export const inboxThreadsTwelveCount = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-count",
  answer: (ids) =>
    meReplies({
      rows: twelveThreadRows(ids).slice(0, 1),
      total: 7,
      limit: 1,
      offset: 0,
      as_of: "2026-12-04T17:57:05.834237Z",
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

/** The thread half of the twelve rows, every one unread. */
export const inboxThreadsTwelveThreads = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-threads",
  answer: (ids) =>
    meReplies({
      rows: twelveThreadRows(ids),
      total: 7,
      limit: 0,
      offset: 0,
      as_of: "2026-12-04T17:57:05.839137Z",
    }),
  compare: [
    { kind: "length", pointer: "/rows" },
    ...[0, 1, 2, 3, 4, 5, 6].flatMap(threadRowCompare),
    { kind: "value", pointer: "/rows/3/ask_type" },
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of", ...[0, 1, 2].flatMap((at) => threadRowMinted(at, true))].concat(
    [3, 4, 5, 6].flatMap((at) => threadRowMinted(at))
  ),
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

/** The session's four unread replies: the three Agent rows' and the one to the Send it took as a
 *  turn, which no row lists. */
export const inboxThreadsTwelveAgentsState = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-agents-state",
  answer: (ids) => meAgentsState({ [ids.sessionId]: { unread_replies: 4 } }),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/me/agents/state",
});

/** The session, with the two questions and two approval requests it asked open. */
export const inboxThreadsTwelveAgents = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-agents",
  answer: sessionList(4, 1796407026021, TWELVE_TIMES.acceptedReply),
  compare: SESSION_COMPARE,
  minted: ["/0/last_seen", "/0/last_activity"],
  path: "/api/v1/agents",
});

/** The project the five asks are counted under. */
export const inboxThreadsTwelveProjects = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-projects",
  answer: coreProject(5, TWELVE_TIMES.project),
  compare: PROJECT_COMPARE,
  minted: ["/0/created_at"],
  path: "/api/v1/projects",
});

/** The asks part of the Inbox count: the five open asks wait on the reader. */
export const inboxThreadsTwelveAsksWaitingCount = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 5 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the session the rows name: live. */
export const inboxThreadsTwelveAgentStates = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-agent-states",
  answer: sessionStates,
  compare: SESSION_STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: (ids) => ({ id: ids.sessionId }),
});

/** The session's exchanges, newest first, which the column reads for an Agent row: the Send it
 *  took as a turn, then the three one-off messages. */
export const inboxThreadsTwelveAgentMessages = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-agent-messages",
  answer: (ids) =>
    agentMessages([
      agentExchange({
        sessionId: ids.sessionId,
        messageId: ids.accepted,
        body: "inbox-threads-accepted-root",
        created: TWELVE_TIMES.acceptedRoot,
        delivery: "steer",
        envelope: "envelope-4",
        replyId: ids.acceptedReply,
        replyBody: "inbox-threads-accepted-reply",
        replyAt: TWELVE_TIMES.acceptedReply,
        acceptedAt: TWELVE_TIMES.accepted,
      }),
      agentExchange({
        sessionId: ids.sessionId,
        messageId: ids.steerMessage,
        body: "inbox-threads-steer-root",
        created: TWELVE_TIMES.steerRoot,
        delivery: "steer",
        envelope: "envelope-3",
        replyId: ids.steerReply,
        replyBody: "inbox-threads-steer-reply",
        replyAt: TWELVE_TIMES.steerReply,
      }),
      agentExchange({
        sessionId: ids.sessionId,
        messageId: ids.broadcastMessage,
        body: "inbox-threads-broadcast-root",
        created: TWELVE_TIMES.broadcastRoot,
        delivery: "btw",
        envelope: "envelope-2",
        replyId: ids.broadcastReply,
        replyBody: "inbox-threads-broadcast-reply",
        replyAt: TWELVE_TIMES.broadcastReply,
        broadcastId: ids.broadcastId,
      }),
      agentExchange({
        sessionId: ids.sessionId,
        messageId: ids.statusMessage,
        body: "inbox-threads-status-root",
        created: TWELVE_TIMES.statusRoot,
        delivery: "btw",
        envelope: "envelope-1",
        replyId: ids.statusReply,
        replyBody: "inbox-threads-status-reply",
        replyAt: TWELVE_TIMES.statusReply,
      }),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...[0, 1, 2, 3].flatMap((at) => [
      { kind: "value", pointer: `/${at}/message/id` } as const,
      { kind: "value", pointer: `/${at}/message/body` } as const,
      { kind: "value", pointer: `/${at}/message/body_tree` } as const,
      { kind: "value", pointer: `/${at}/replies/0/id` } as const,
      { kind: "value", pointer: `/${at}/replies/0/body` } as const,
      { kind: "value", pointer: `/${at}/replies/0/body_tree` } as const,
    ]),
  ],
  minted: [0, 1, 2, 3].flatMap((at) => [
    `/${at}/message/created_at`,
    `/${at}/message/deliveries/0/created_at`,
    `/${at}/replies/0/created_at`,
    ...(at === 0 ? ["/0/message/deliveries/0/accepted_at"] : []),
  ]),
  path: (ids) => `/api/v1/agents/${ids.sessionId}/messages`,
});

/** The answered question's thread, which the column reads for its Reply row: the reader's answer
 *  and the session's reply after it. */
export const inboxThreadsTwelveAskThread = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-ask-thread",
  answer: (ids) => {
    const answer = {
      user: "alice",
      selected: ["Ship"],
      text: null,
      at: TWELVE_TIMES.windowAnswer,
      selected_trees: [displayTree("polish-option-ship")],
    };
    return askThread({
      ask: {
        id: ids.askThread,
        issue_key: ids.windowIssue,
        artifact_id: null,
        block_id: null,
        author: sessionAuthor(ids.sessionId),
        kind: "question",
        ...textWithTree("question", "threads-order-block-question"),
        multiple: false,
        urgency: "med",
        anchor: null,
        state: "answered",
        opened_event_id: 23,
        created_at: TWELVE_TIMES.windowAsk,
        referenced_by_count: 0,
        revision: 2,
        edited_at: null,
        asked_of: null,
        asked_of_by: null,
        asked_of_at: null,
        waiting_on_person: "bob",
        options: [
          { id: "b2", ...textWithTree("label", "polish-option-ship") },
          { id: "b3", ...textWithTree("label", "polish-option-hold") },
        ],
        answer: { id: "b4", ...answer },
      },
      replies: [
        {
          id: ids.askReply,
          issue_key: ids.windowIssue,
          artifact_id: null,
          author: sessionAuthor(ids.sessionId),
          ...textWithTree("body", "inbox-threads-window-reply"),
          anchor: null,
          reply_to: null,
          answers: null,
          ask_id: ids.askThread,
          turn: null,
          resolved: false,
          resolved_by: null,
          resolved_at: null,
          edited_at: null,
          deleted_at: null,
          deleted_by: null,
          suggestion: null,
          created_at: TWELVE_TIMES.windowReply,
          mentions: [],
          deliveries: [],
          reply_block: null,
        },
      ],
      edits: [],
      answers: [answer],
      followers: [{ session_id: ids.sessionId, since: TWELVE_TIMES.windowAsk }],
      claimant: null,
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
    });
  },
  compare: [
    { kind: "value", pointer: "/ask/id" },
    { kind: "value", pointer: "/ask/state" },
    { kind: "value", pointer: "/ask/question" },
    { kind: "value", pointer: "/ask/question_tree" },
    { kind: "value", pointer: "/ask/options/0/label_tree" },
    { kind: "value", pointer: "/ask/options/1/label_tree" },
    { kind: "value", pointer: "/ask/answer/selected" },
    { kind: "value", pointer: "/ask/answer/selected_trees" },
    { kind: "value", pointer: "/answers/0/selected_trees" },
    { kind: "length", pointer: "/replies" },
    { kind: "value", pointer: "/replies/0/id" },
    { kind: "value", pointer: "/replies/0/body" },
    { kind: "value", pointer: "/replies/0/body_tree" },
  ],
  minted: [
    "/ask/opened_event_id",
    "/ask/created_at",
    "/ask/answer/at",
    "/replies/0/created_at",
    "/answers/0/at",
    "/followers/0/since",
  ],
  path: (ids) => `/api/v1/asks/${ids.askThread}`,
});

/** The answered question's issue's unread set, which the thread's read mark reads. */
export const inboxThreadsTwelveAskUnread = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-ask-unread",
  answer: (ids) =>
    meReplies({
      rows: twelveThreadRows(ids).slice(3, 4),
      total: 1,
      limit: 200,
      offset: 0,
      as_of: "2026-12-04T17:57:06.566026Z",
    }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/rows/0/thread_id" },
    { kind: "value", pointer: "/rows/0/unread" },
    { kind: "value", pointer: "/rows/0/subject_tree" },
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: (ids) => ({ issue: ids.windowIssue, limit: "200" }),
});

/** One issue's unread set, `GET /api/v1/me/replies?issue=…&limit=200`, which the thread the column
 *  opens reads to learn whether it is unread: the twelve rows' thread at `at`, alone on its issue. */
function twelveIssueUnread(id: string, at: number, issue: (ids: IdMap) => string, asOf: string) {
  return defineGetEntry(inboxThreadsTwelveState, {
    id,
    answer: (ids) =>
      meReplies({
        rows: twelveThreadRows(ids).slice(at, at + 1),
        total: 1,
        limit: 200,
        offset: 0,
        as_of: asOf,
      }),
    compare: [
      { kind: "length", pointer: "/rows" },
      { kind: "value", pointer: "/rows/0/thread_id" },
      { kind: "value", pointer: "/rows/0/kind" },
      { kind: "value", pointer: "/rows/0/unread" },
      { kind: "value", pointer: "/rows/0/subject_tree" },
      { kind: "value", pointer: "/total" },
    ],
    minted: ["/as_of", ...threadRowMinted(0)],
    path: "/api/v1/me/replies",
    query: (ids) => ({ issue: issue(ids), limit: "200" }),
  });
}

/** A comment of a thread the column draws: the reader's root, or the session's reply under it. */
function threadComment(o: {
  readonly id: string;
  readonly issueKey: string;
  readonly author: Author;
  readonly body: StubTreeName;
  readonly replyTo: string | null;
  readonly created: string;
}) {
  return {
    id: o.id,
    issue_key: o.issueKey,
    artifact_id: null,
    author: o.author,
    ...textWithTree("body", o.body),
    anchor: null,
    reply_to: o.replyTo,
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
    created_at: o.created,
    mentions: [],
    deliveries: [],
    reply_block: null,
  };
}

/** The renewal thread's issue, which the column reads as it opens the thread: the newest of the
 *  two rows the Type filter's Comment value leaves, so the one the column opens first. */
export const inboxThreadsTwelveRenewalIssue = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-renewal-issue",
  answer: (ids) =>
    threadIssue({
      key: ids.renewalIssue,
      number: 7,
      title: "Lease renewal",
      specId: ids.renewalSpec,
      created: TWELVE_TIMES.renewalRoot,
      specCreated: TWELVE_TIMES.renewalRoot,
      updated: TWELVE_TIMES.renewalReply,
    }),
  compare: THREAD_ISSUE_COMPARE,
  minted: THREAD_ISSUE_MINTED,
  path: (ids) => `/api/v1/issues/${ids.renewalIssue}`,
});

/** The renewal thread the column draws: the reader's root and the session's reply under it. */
export const inboxThreadsTwelveRenewalComments = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-renewal-comments",
  answer: (ids) =>
    issueComments([
      threadComment({
        id: ids.renewalComment,
        issueKey: ids.renewalIssue,
        author: alice,
        body: "inbox-threads-renewal-root",
        replyTo: null,
        created: TWELVE_TIMES.renewalRoot,
      }),
      threadComment({
        id: ids.renewalReply,
        issueKey: ids.renewalIssue,
        author: sessionAuthor(ids.sessionId),
        body: "inbox-threads-renewal-reply",
        replyTo: ids.renewalComment,
        created: TWELVE_TIMES.renewalReply,
      }),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...[0, 1].flatMap((at) => [
      { kind: "value", pointer: `/${at}/id` } as const,
      { kind: "value", pointer: `/${at}/body` } as const,
      { kind: "value", pointer: `/${at}/body_tree` } as const,
      { kind: "value", pointer: `/${at}/reply_to` } as const,
    ]),
  ],
  minted: ["/0/created_at", "/1/created_at"],
  path: (ids) => `/api/v1/issues/${ids.renewalIssue}/comments`,
});

export const inboxThreadsTwelveRenewalUnread = twelveIssueUnread(
  "inbox-threads-twelve-renewal-unread",
  5,
  (ids) => ids.renewalIssue,
  "2026-12-04T17:57:06.566026Z"
);

/** The build thread's issue, which the column reads as it opens the one row the Type filter's
 *  Message value leaves. */
export const inboxThreadsTwelveBuildIssue = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-build-issue",
  answer: (ids) =>
    threadIssue({
      key: ids.buildIssue,
      number: 8,
      title: "Build status",
      specId: ids.buildSpec,
      created: TWELVE_TIMES.buildRoot,
      specCreated: TWELVE_TIMES.buildRoot,
      updated: TWELVE_TIMES.buildReply,
    }),
  compare: THREAD_ISSUE_COMPARE,
  minted: THREAD_ISSUE_MINTED,
  path: (ids) => `/api/v1/issues/${ids.buildIssue}`,
});

/** The build thread the column draws: the reader's question and the session's reply. */
export const inboxThreadsTwelveBuildMessages = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-build-messages",
  answer: (ids) =>
    issueMessages([
      {
        message: {
          id: ids.buildMessage,
          issue_key: ids.buildIssue,
          author: alice,
          ...textWithTree("body", "inbox-threads-build-root"),
          target: null,
          in_reply_to: null,
          broadcast_id: null,
          created_at: TWELVE_TIMES.buildRoot,
          edited_at: null,
          deleted_at: null,
          deleted_by: null,
          deliveries: [],
          reply_block: null,
        },
        replies: [
          {
            id: ids.buildReply,
            issue_key: ids.buildIssue,
            author: sessionAuthor(ids.sessionId),
            ...textWithTree("body", "inbox-threads-build-reply"),
            target: null,
            in_reply_to: ids.buildMessage,
            broadcast_id: null,
            created_at: TWELVE_TIMES.buildReply,
            edited_at: null,
            deleted_at: null,
            deleted_by: null,
            deliveries: [],
            reply_block: null,
          },
        ],
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/message/id" },
    { kind: "value", pointer: "/0/message/body" },
    { kind: "value", pointer: "/0/message/body_tree" },
    { kind: "length", pointer: "/0/replies" },
    { kind: "value", pointer: "/0/replies/0/id" },
    { kind: "value", pointer: "/0/replies/0/body" },
    { kind: "value", pointer: "/0/replies/0/body_tree" },
  ],
  minted: ["/0/message/created_at", "/0/replies/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.buildIssue}/messages`,
});

export const inboxThreadsTwelveBuildUnread = twelveIssueUnread(
  "inbox-threads-twelve-build-unread",
  4,
  (ids) => ids.buildIssue,
  "2026-12-04T17:57:06.566026Z"
);

/** An issue's spec awaiting its first approval, at version 1, as the column reads it once the
 *  approval request it opens on has stood still for its settle delay
 *  (`PaneDocument.tsx#DOCUMENT_SETTLE_MS`). */
function awaitingSpec(o: {
  readonly id: string;
  readonly issueKey: string;
  readonly askId: string;
  readonly sessionId: string;
  readonly created: string;
  readonly size: number;
}) {
  return artifact({
    id: o.id,
    issue_key: o.issueKey,
    project: "CORE",
    ref_key: `${o.issueKey}/spec`,
    created_by: alice,
    created_at: o.created,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: o.created,
        size: o.size,
      },
    ],
    approval: {
      state: "awaiting",
      latest_version: 1,
      carries_version: null,
      ask_id: o.askId,
      requested_by: sessionAuthor(o.sessionId),
      waiting_on: "human",
    },
  });
}

const AWAITING_SPEC_COMPARE = [
  { kind: "value", pointer: "/id" },
  { kind: "length", pointer: "/versions" },
  { kind: "value", pointer: "/approval/state" },
  { kind: "value", pointer: "/approval/latest_version" },
] as const;

/** Version 1 of an approval request's spec, which the column draws with no approval to mark it
 *  against. */
function firstVersion(markdown: StubTreeName, created: string, size: number) {
  return () =>
    artifactVersion({
      ...textWithTree("markdown", markdown),
      number: 1,
      named: false,
      summary: null,
      authors: [alice],
      created_at: created,
      size,
    });
}

const FIRST_VERSION_COMPARE = [
  { kind: "value", pointer: "/markdown" },
  { kind: "value", pointer: "/markdown_tree" },
  { kind: "value", pointer: "/number" },
] as const;

export const inboxThreadsTwelveClockSpec = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-clock-spec",
  answer: (ids) =>
    awaitingSpec({
      id: ids.clockSpec,
      issueKey: ids.clockIssue,
      askId: ids.clockApproval,
      sessionId: ids.sessionId,
      created: TWELVE_TIMES.clockSpec,
      size: 57,
    }),
  compare: AWAITING_SPEC_COMPARE,
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.clockSpec}`,
});

export const inboxThreadsTwelveClockVersion = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-clock-version-1",
  answer: firstVersion("inbox-threads-clock-version-1", TWELVE_TIMES.clockSpec, 57),
  compare: FIRST_VERSION_COMPARE,
  minted: ["/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.clockSpec}/versions/1`,
});

export const inboxThreadsTwelveRunbookSpec = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-runbook-spec",
  answer: (ids) =>
    awaitingSpec({
      id: ids.runbookSpec,
      issueKey: ids.runbookIssue,
      askId: ids.runbookApproval,
      sessionId: ids.sessionId,
      created: TWELVE_TIMES.runbookSpec,
      size: 60,
    }),
  compare: AWAITING_SPEC_COMPARE,
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.runbookSpec}`,
});

export const inboxThreadsTwelveRunbookVersion = defineGetEntry(inboxThreadsTwelveState, {
  id: "inbox-threads-twelve-runbook-version-1",
  answer: firstVersion("inbox-threads-runbook-version-1", TWELVE_TIMES.runbookSpec, 60),
  compare: FIRST_VERSION_COMPARE,
  minted: ["/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.runbookSpec}/versions/1`,
});

// ---------------------------------------------------------------------------
// inbox-threads-deleted-root: one thread whose root its author deleted.
// ---------------------------------------------------------------------------

const DELETED_TIMES = {
  rootRead: "2026-12-04T17:57:07.438401Z",
  reply: "2026-12-04T17:57:07.443489Z",
  deleted: "2026-12-04T17:57:07.44903Z",
} as const;

/** The deleted root's thread, which keeps its row with no subject and names who deleted it. */
function deletedRootRow(ids: IdMap) {
  const author = { kind: "user", id: LONG_LOGIN, proven: true } as const;
  return {
    thread_id: ids.root,
    kind: "comment" as const,
    ref: `/issues/${ids.issue}/comments/${ids.root}`,
    issue: { key: ids.issue, title: "Mirror replay" },
    resolved_priority: null,
    priority_from: null,
    project: "CORE",
    ...emptyTextField("subject"),
    deleted_at: DELETED_TIMES.deleted,
    deleted_by: author,
    reply: {
      id: ids.reply,
      kind: "reply" as const,
      author,
      first_line: "The nightly one.",
      created_at: DELETED_TIMES.reply,
    },
    root_author: author,
    read_through: DELETED_TIMES.rootRead,
    unread: true,
    unread_count: 1,
    version: 1,
  };
}

export const inboxThreadsDeletedRootCount = defineGetEntry(inboxThreadsDeletedRootState, {
  id: "inbox-threads-deleted-root-count",
  answer: (ids) =>
    meReplies({
      rows: [deletedRootRow(ids)],
      total: 1,
      limit: 1,
      offset: 0,
      as_of: "2026-12-04T17:57:07.668195Z",
    }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/limit" },
  ],
  minted: ["/as_of"],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", limit: "1" },
});

/** The one Reply row, whose line says who deleted its root. */
export const inboxThreadsDeletedRootThreads = defineGetEntry(inboxThreadsDeletedRootState, {
  id: "inbox-threads-deleted-root-threads",
  answer: (ids) =>
    meReplies({
      rows: [deletedRootRow(ids)],
      total: 1,
      limit: 0,
      offset: 0,
      as_of: "2026-12-04T17:57:07.669212Z",
    }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/rows/0/thread_id" },
    { kind: "value", pointer: "/rows/0/kind" },
    { kind: "value", pointer: "/rows/0/subject" },
    { kind: "value", pointer: "/rows/0/deleted_by" },
    { kind: "value", pointer: "/rows/0/unread" },
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of", "/rows/0/deleted_at", ...threadRowMinted(0)],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

export const inboxThreadsInventory: readonly InventoryEntry[] = [
  inboxThreadsRepliesInbox,
  inboxThreadsRepliesCredentialRequests,
  inboxThreadsRepliesCredentialCapabilities,
  inboxThreadsRepliesAgents,
  inboxThreadsRepliesAgentsState,
  inboxThreadsRepliesCount,
  inboxThreadsRepliesThreads,
  inboxThreadsRepliesProjects,
  inboxThreadsRepliesAsksWaitingCount,
  inboxThreadsRepliesAgentStates,
  inboxThreadsRepliesSessionAskCounts,
  inboxThreadsRepliesMessageIssue,
  inboxThreadsRepliesMessages,
  inboxThreadsRepliesMessageUnread,
  inboxThreadsTwelveInbox,
  inboxThreadsTwelveCount,
  inboxThreadsTwelveThreads,
  inboxThreadsTwelveAgentsState,
  inboxThreadsTwelveAgents,
  inboxThreadsTwelveProjects,
  inboxThreadsTwelveAsksWaitingCount,
  inboxThreadsTwelveAgentStates,
  inboxThreadsTwelveAgentMessages,
  inboxThreadsTwelveAskThread,
  inboxThreadsTwelveAskUnread,
  inboxThreadsTwelveRenewalIssue,
  inboxThreadsTwelveRenewalComments,
  inboxThreadsTwelveRenewalUnread,
  inboxThreadsTwelveBuildIssue,
  inboxThreadsTwelveBuildMessages,
  inboxThreadsTwelveBuildUnread,
  inboxThreadsTwelveClockSpec,
  inboxThreadsTwelveClockVersion,
  inboxThreadsTwelveRunbookSpec,
  inboxThreadsTwelveRunbookVersion,
  inboxThreadsDeletedRootCount,
  inboxThreadsDeletedRootThreads,
];
