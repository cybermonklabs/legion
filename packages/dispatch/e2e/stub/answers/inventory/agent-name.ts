/** Inventory entries for `e2e/agent-name.stub.e2e.ts`: what the Inbox, the project's Board and
 *  List, a claimed issue's spec and Conversation read in the agent-name state, where one session
 *  runs, one has stopped and one has no title (`states/agent-name.ts`), and the Conversation of
 *  one session whose title has no space in it (`agent-name-long`).
 *
 *  The shell's reads are the smoke family's. A few entries here name no id of a state (the empty
 *  subscribers and handoffs of `AGT-1`, the project's architecture sources), so both states'
 *  rows are served them. */
import { agentStates, agents } from "../builders/agents";
import { artifact, artifactBlocks, artifactText, meDocumentRead } from "../builders/artifacts";
import { asksWaitingCount, askThread, issueAsks, projectAsksWaitingCount } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { inbox, meReplies } from "../builders/inbox";
import {
  askDecisionEntry,
  issueCoverage,
  issueDecisions,
  issueDetail,
  issueEvents,
  issueHandoffs,
  issueMessages,
  issueSubscribers,
  issueSummary,
  issuesList,
} from "../builders/issues";
import { architectureSources, projects } from "../builders/projects";
import { references } from "../builders/references";
import { defineGetEntry, deriveCommentThreadPage, deriveGetEntry, READS_ASKS } from "../get-entry";
import { deriveReferenceReads } from "../reference-reads";
import { agentNameLongState, agentNameState, LONG_TITLE } from "../states/agent-name";
import { displayText, displayTree, type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const alice = { kind: "user", id: "alice", proven: true } as const;

/** A session as a write of its own names it, as `agent-name.ts#writer` signs it. */
function session(id: string, title?: string) {
  return {
    kind: "session" as const,
    id,
    origin: title === undefined ? { tmux: "dev:1.1" } : { tmux: "dev:1.1", session_title: title },
  };
}

const RUN = session("e2e-run-agent", "Running agent (stamped)");
const STOP = session("e2e-stop-agent", "Stopped agent (stamped)");
const UNTITLED = session("e2e-untitled");
const LONG = session("e2e-run-agent", LONG_TITLE);

const PROJECT_CREATED = "2026-12-04T17:56:16.844771Z";
const RUN_CREATED = "2026-12-04T17:56:16.864069Z";
const RUN_SPEC_CREATED = "2026-12-04T17:56:16.865973Z";
const STOP_CREATED = "2026-12-04T17:56:16.937356Z";
const RUN_UPDATED = "2026-12-04T17:56:17.17561Z";
const STOP_CLAIMED = "2026-12-04T17:56:17.017517Z";
const RUN_CLAIMED = "2026-12-04T17:56:17.017787Z";

/** One of the running issue's two open asks, each from its own session. */
interface AskOf {
  readonly id: (ids: IdMap) => string;
  readonly author: typeof RUN;
  readonly question: StubTreeName;
  readonly openedEvent: number;
  readonly created: string;
}

const RUN_ASK: AskOf = {
  id: (ids) => ids.runAsk,
  author: RUN,
  question: "agent-name-run-question",
  openedEvent: 9,
  created: "2026-12-04T17:56:17.019304Z",
};

const STOP_ASK: AskOf = {
  id: (ids) => ids.stopAsk,
  author: STOP,
  question: "agent-name-stop-question",
  openedEvent: 12,
  created: "2026-12-04T17:56:17.021038Z",
};

function askRow(ids: IdMap, ask: AskOf) {
  return {
    id: ask.id(ids),
    issue_key: ids.runIssue,
    artifact_id: null,
    block_id: null,
    author: ask.author,
    kind: "question" as const,
    ...textWithTree("question", ask.question),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "open" as const,
    opened_event_id: ask.openedEvent,
    created_at: ask.created,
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
}

/** An ask's thread: its asker follows it, and the running agent holds the issue's claim. */
function threadOf(ask: AskOf) {
  return {
    replies: [],
    edits: [],
    answers: [],
    followers: [{ session_id: ask.author.id, since: ask.created }],
    claimant: "e2e-run-agent",
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

const ASK_COMPARE = (at: string) =>
  [
    { kind: "value", pointer: `${at}/id` },
    { kind: "value", pointer: `${at}/author` },
    { kind: "value", pointer: `${at}/question_tree` },
    { kind: "value", pointer: `${at}/state` },
  ] as const;

const ASK_MINTED = (at: string) => [`${at}/created_at`, `${at}/opened_event_id`];

/** The running agent's claim, written with a personal token, so it carries its owner. */
const runClaim = { actor: { ...RUN, owner: "alice" }, at: RUN_CLAIMED };
const stopClaim = { actor: STOP, at: STOP_CLAIMED };

/** The running issue's spec, as its own read and the issue's `artifacts` list carry it. */
function runSpec(ids: IdMap) {
  return artifact({
    id: ids.runSpecId,
    issue_key: ids.runIssue,
    project: "AGT",
    ref_key: `${ids.runIssue}/spec`,
    created_by: alice,
    created_at: RUN_SPEC_CREATED,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: RUN_CREATED,
        size: 67,
      },
    ],
  }).body;
}

/** The two margin comments on the running issue's spec. */
function marginComment(ids: IdMap, id: string, author: typeof RUN, quote: string) {
  return {
    id,
    issue_key: ids.runIssue,
    artifact_id: null,
    author,
    anchor: {
      artifact_id: ids.runSpecId,
      block_id: ids.runBlockId,
      mark_id: id,
      version: 1,
      quote,
      orphaned: false,
    },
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
    mentions: [],
    deliveries: [],
    reply_block: null,
  };
}

/** A session's message on an issue, with no reply under it. */
function message(
  issueKey: string,
  id: string,
  author: typeof RUN,
  body: StubTreeName,
  created: string
) {
  return {
    id,
    issue_key: issueKey,
    author,
    ...textWithTree("body", body),
    target: null,
    in_reply_to: null,
    broadcast_id: null,
    created_at: created,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    reply_block: null,
  };
}

export const agentNameAgents = defineGetEntry(agentNameState, {
  id: "agent-name-agents",
  answer: () =>
    agents([
      {
        session_id: "e2e-run-agent",
        title: "Running agent (current)",
        dir: "",
        machine_id: "",
        host: "",
        roles: [],
        capabilities: [],
        last_seen: 1796406977655,
        state: "live",
        open_asks: 1,
        last_activity: "2026-12-04T17:56:17.153901Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/session_id" },
    { kind: "value", pointer: "/0/title" },
    { kind: "value", pointer: "/0/state" },
  ],
  minted: ["/0/last_seen", "/0/last_activity"],
  path: "/api/v1/agents",
});

/** The states read's answer for the sessions a page names, of which only the running one is still
 *  listed: live under `title`, with no `last_seen`. */
function runningStates(title: string) {
  return agentStates({
    items: [
      {
        session_id: "e2e-run-agent",
        title,
        dir: "",
        machine_id: "",
        host: "",
        roles: [],
        capabilities: [],
        state: "live",
        last_seen: null,
      },
    ],
    total: 1,
  });
}

const STATES_COMPARE = [
  { kind: "length", pointer: "/items" },
  { kind: "value", pointer: "/total" },
  { kind: "value", pointer: "/items/0/session_id" },
  { kind: "value", pointer: "/items/0/title" },
  { kind: "value", pointer: "/items/0/state" },
] as const;

/** The running agent's state, the first a page of the state names: live. */
export const agentNameAgentStates = defineGetEntry(agentNameState, {
  id: "agent-name-agent-states",
  answer: () => runningStates("Running agent (current)"),
  compare: STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: { id: "e2e-run-agent" },
});

/** The running and the stopped agent's states: the stopped one has left the session list. */
export const agentNameAgentStates2 = deriveGetEntry(agentNameAgentStates, {
  id: "agent-name-agent-states-2",
  query: { id: ["e2e-run-agent", "e2e-stop-agent"] },
});

/** The three sessions' states, once the Conversation names the untitled one: the running alone. */
export const agentNameAgentStates3 = deriveGetEntry(agentNameAgentStates, {
  id: "agent-name-agent-states-3",
  query: { id: ["e2e-run-agent", "e2e-stop-agent", "e2e-untitled"] },
});

/** The asks part of the sidebar's Inbox number: both open asks wait on the reader. */
export const agentNameAsksWaitingCount = defineGetEntry(agentNameState, {
  id: "agent-name-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 2 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The project's Blocked on you count: both open asks are on an issue of `AGT`. */
export const agentNameProjectAsksWaitingCount = defineGetEntry(agentNameState, {
  id: "agent-name-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount({ count: 2 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/AGT/asks/waiting-count",
});

export const agentNameProjects = defineGetEntry(agentNameState, {
  id: "agent-name-projects",
  answer: () =>
    projects([
      {
        key: "AGT",
        name: "Agents",
        open_asks: 2,
        gated_steps: [],
        proven_sessions: false,
        created_at: PROJECT_CREATED,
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

export const agentNameArchitectureSources = defineGetEntry(agentNameState, {
  id: "agent-name-architecture-sources",
  answer: () => architectureSources(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/projects/AGT/architecture-sources",
});

/** The reader's unfiltered Inbox: the two open asks, the stopped agent's newest. */
export const agentNameInbox = defineGetEntry(agentNameState, {
  id: "agent-name-inbox",
  answer: (ids) =>
    inbox(
      [STOP_ASK, RUN_ASK].map((ask) => ({
        ...askRow(ids, ask),
        issue: { key: ids.runIssue, title: "Held by a running agent", assignee: "alice" },
        priority: null,
        resolved_priority: null,
        priority_from: null,
        last_reply: null,
        snoozed_until: null,
        thread: threadOf(ask),
      }))
    ),
  compare: [
    { kind: "length", pointer: "" },
    ...ASK_COMPARE("/0"),
    ...ASK_COMPARE("/1"),
    { kind: "value", pointer: "/1/thread/claimant" },
    { kind: "value", pointer: "/1/issue/title" },
  ],
  minted: [
    ...ASK_MINTED("/0"),
    ...ASK_MINTED("/1"),
    "/0/thread/followers/0/since",
    "/1/thread/followers/0/since",
  ],
  path: "/api/v1/inbox",
});

/** Both asks belong to AGT, so the project's Inbox has the same rows and order. */
export const agentNameProjectInbox = deriveGetEntry(agentNameInbox, {
  id: "agent-name-project-inbox",
  query: { project: "AGT" },
});

/** The project's issues, open or not: both claimed and todo, so the Board puts them under Todo. */
export const agentNameIssues = defineGetEntry(agentNameState, {
  id: "agent-name-issues",
  answer: (ids) =>
    issuesList([
      issueSummary({
        key: ids.runIssue,
        title: "Held by a running agent",
        status: "todo",
        claim: runClaim,
        created_at: RUN_CREATED,
        updated_at: RUN_UPDATED,
        last_seq: 10,
        primary_artifact_id: ids.runSpecId,
        open_asks: 2,
      }),
      issueSummary({
        key: ids.stopIssue,
        title: "Held by a stopped agent",
        status: "todo",
        rank: "V",
        claim: stopClaim,
        created_at: STOP_CREATED,
        updated_at: STOP_CLAIMED,
        last_seq: 3,
        primary_artifact_id: ids.stopSpecId,
      }),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/status" },
    { kind: "value", pointer: "/0/needs" },
    { kind: "value", pointer: "/0/claim/actor" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/1/status" },
    { kind: "value", pointer: "/1/needs" },
    { kind: "value", pointer: "/1/claim/actor" },
  ],
  minted: [
    "/0/created_at",
    "/0/updated_at",
    "/0/claim/at",
    "/1/created_at",
    "/1/updated_at",
    "/1/claim/at",
  ],
  path: "/api/v1/issues",
});

export const agentNameProjectIssues = deriveGetEntry(agentNameIssues, {
  id: "agent-name-project-issues",
  query: { project: "AGT" },
});

/** Both claimed issues are open, so the Board reads the same two rows. */
export const agentNameProjectOpenIssues = deriveGetEntry(agentNameIssues, {
  id: "agent-name-project-open-issues",
  query: { project: "AGT", open: "true" },
});

export const agentNameRunIssue = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.runIssue,
      project: "AGT",
      title: "Held by a running agent",
      status: "todo",
      claim: runClaim,
      created_by: alice,
      created_at: RUN_CREATED,
      updated_at: RUN_UPDATED,
      primary_artifact_id: ids.runSpecId,
      last_seq: 10,
      holder_state: "live",
      last_seen: "2026-12-04T17:56:17.821Z",
      comment_count: 2,
      artifacts: [runSpec(ids)],
      open_asks: [RUN_ASK, STOP_ASK].map((ask) => ({ ...askRow(ids, ask), last_reply: null })),
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/claim/actor" },
    { kind: "value", pointer: "/holder_state" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "length", pointer: "/open_asks" },
    ...ASK_COMPARE("/open_asks/0"),
    ...ASK_COMPARE("/open_asks/1"),
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/claim/at",
    "/last_seen",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
    ...ASK_MINTED("/open_asks/0"),
    ...ASK_MINTED("/open_asks/1"),
  ],
  path: (ids) => `/api/v1/issues/${ids.runIssue}`,
});

export const agentNameRunIssueAsks = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue-asks",
  answer: (ids) =>
    issueAsks([RUN_ASK, STOP_ASK].map((ask) => ({ ...askRow(ids, ask), last_reply: null }))),
  compare: [{ kind: "length", pointer: "" }, ...ASK_COMPARE("/0"), ...ASK_COMPARE("/1")],
  minted: [...ASK_MINTED("/0"), ...ASK_MINTED("/1")],
  path: (ids) => `/api/v1/issues/${ids.runIssue}/asks`,
  query: { state: "all" },
});

export const agentNameRunIssueAskThreads = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue-ask-threads",
  answer: (ids) =>
    issueAsks(
      [RUN_ASK, STOP_ASK].map((ask) => ({
        ...askRow(ids, ask),
        last_reply: null,
        thread: threadOf(ask),
      }))
    ),
  compare: [
    { kind: "length", pointer: "" },
    ...ASK_COMPARE("/0"),
    ...ASK_COMPARE("/1"),
    { kind: "value", pointer: "/0/thread/claimant" },
  ],
  minted: [
    ...ASK_MINTED("/0"),
    ...ASK_MINTED("/1"),
    "/0/thread/followers/0/since",
    "/1/thread/followers/0/since",
  ],
  path: (ids) => `/api/v1/issues/${ids.runIssue}/asks`,
  query: { state: "all", thread: "1" },
});

export const agentNameRunAsk = defineGetEntry(agentNameState, {
  id: "agent-name-run-ask",
  answer: (ids) => askThread({ ask: askRow(ids, RUN_ASK), ...threadOf(RUN_ASK) }),
  compare: [...ASK_COMPARE("/ask"), { kind: "value", pointer: "/claimant" }],
  minted: [...ASK_MINTED("/ask"), "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.runAsk}`,
});

export const agentNameStopAsk = defineGetEntry(agentNameState, {
  id: "agent-name-stop-ask",
  answer: (ids) => askThread({ ask: askRow(ids, STOP_ASK), ...threadOf(STOP_ASK) }),
  compare: [...ASK_COMPARE("/ask"), { kind: "value", pointer: "/claimant" }],
  minted: [...ASK_MINTED("/ask"), "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.stopAsk}`,
});

export const agentNameRunIssueComments = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue-comments",
  answer: (ids) =>
    issueComments([
      {
        ...marginComment(ids, ids.runComment, RUN, "comments here"),
        ...textWithTree("body", "agent-name-run-margin"),
        created_at: "2026-12-04T17:56:17.163851Z",
      },
      {
        ...marginComment(ids, ids.stopComment, STOP, "comments there"),
        ...textWithTree("body", "agent-name-stop-margin"),
        created_at: "2026-12-04T17:56:17.18205Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/author" },
    { kind: "value", pointer: "/0/body_tree" },
    { kind: "value", pointer: "/0/anchor/block_id" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/1/author" },
    { kind: "value", pointer: "/1/body_tree" },
    { kind: "value", pointer: "/1/anchor/block_id" },
  ],
  minted: ["/0/created_at", "/1/created_at"],
  path: (ids) => `/api/v1/issues/${ids.runIssue}/comments`,
});

/** The Conversation's read of the same issue's comments, as a page of their threads. */
export const agentNameRunIssueCommentsPage = deriveCommentThreadPage(
  agentNameState,
  agentNameRunIssueComments,
  "agent-name-run-issue-comments-page"
);

export const agentNameRunIssueCoverage = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.runIssue, spec_artifact_id: ids.runSpecId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.runIssue}/coverage`,
});

/** The Decisions read of the running issue: its two open asks, oldest first, each on the issue
 *  itself and so in no document. */
export const agentNameRunIssueDecisions = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue-decisions",
  answer: (ids) =>
    issueDecisions({
      entries: [RUN_ASK, STOP_ASK].map((ask) =>
        askDecisionEntry({
          issueKey: ids.runIssue,
          id: ask.id(ids),
          question: displayText(ask.question),
        })
      ),
    }),
  compare: [
    { kind: "value", pointer: "/entries" },
    { kind: "value", pointer: "/document" },
    { kind: "length", pointer: "/decisions" },
    { kind: "length", pointer: "/open_questions" },
  ],
  path: (ids) => `/api/v1/issues/${ids.runIssue}/decisions`,
});

export const agentNameIssueSubscribers = defineGetEntry(agentNameState, {
  id: "agent-name-issue-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/AGT-1/subscribers",
});

export const agentNameIssueHandoffs = defineGetEntry(agentNameState, {
  id: "agent-name-issue-handoffs",
  answer: () => issueHandoffs(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/AGT-1/handoffs",
});

/** The Conversation's first event: the issue's creation. */
export const agentNameRunIssueEventsFirst = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue-events-first",
  answer: (ids) =>
    issueEvents([
      {
        id: 2,
        issue_key: ids.runIssue,
        artifact_id: null,
        project: "AGT",
        seq: 1,
        type: "issue.created",
        actor: alice,
        notify: true,
        created_at: RUN_CREATED,
        payload: {
          key: ids.runIssue,
          title: "Held by a running agent",
          status: "triage",
          needs: [],
        },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/payload/needs" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.runIssue}/events`,
  query: { after: "0", limit: "1" },
});

/** The Conversation's head: the stopped agent's margin comment, the seed's last write. */
export const agentNameRunIssueEventsHead = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue-events-head",
  answer: (ids) =>
    issueEvents([
      {
        id: 14,
        issue_key: ids.runIssue,
        artifact_id: null,
        project: "AGT",
        seq: 10,
        type: "comment.created",
        actor: STOP,
        notify: false,
        created_at: "2026-12-04T17:56:17.17826Z",
        payload: {
          id: ids.stopComment,
          body: "Margin from the stopped agent",
          issue_key: ids.runIssue,
          author: STOP,
          anchor: marginComment(ids, ids.stopComment, STOP, "comments there").anchor,
        },
        trees: { "payload.body": displayTree("agent-name-stop-margin") },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/trees/payload.body" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.runIssue}/events`,
  query: { limit: "1", order: "desc" },
});

/** The three sessions' messages, in the order the seed writes them. */
export const agentNameRunIssueMessages = defineGetEntry(agentNameState, {
  id: "agent-name-run-issue-messages",
  answer: (ids) =>
    issueMessages([
      {
        message: message(
          ids.runIssue,
          ids.runMessage,
          RUN,
          "agent-name-run-message",
          "2026-12-04T17:56:17.018863Z"
        ),
        replies: [],
      },
      {
        message: message(
          ids.runIssue,
          ids.untitledMessage,
          UNTITLED,
          "agent-name-untitled-message",
          "2026-12-04T17:56:17.019012Z"
        ),
        replies: [],
      },
      {
        message: message(
          ids.runIssue,
          ids.stopMessage,
          STOP,
          "agent-name-stop-message",
          "2026-12-04T17:56:17.0192Z"
        ),
        replies: [],
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...[0, 1, 2].flatMap(
      (at) =>
        [
          { kind: "value", pointer: `/${at}/message/id` },
          { kind: "value", pointer: `/${at}/message/author` },
          { kind: "value", pointer: `/${at}/message/body_tree` },
        ] as const
    ),
  ],
  minted: ["/0/message/created_at", "/1/message/created_at", "/2/message/created_at"],
  path: (ids) => `/api/v1/issues/${ids.runIssue}/messages`,
});

export const agentNameRunSpec = defineGetEntry(agentNameState, {
  id: "agent-name-run-spec",
  answer: (ids) => artifact(runSpec(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/primary" },
    { kind: "value", pointer: "/versions/0/number" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.runSpecId}`,
});

export const agentNameRunSpecBlocks = defineGetEntry(agentNameState, {
  id: "agent-name-run-spec-blocks",
  answer: (ids) =>
    artifactBlocks([
      {
        id: ids.runBlockId,
        type: "paragraph",
        from: 0,
        to: 66,
        token: "sha256:33121f5708d4db0ec63a48762aaec3ef06e3fbf0dc23c762b369751018cb7716",
        references: { comments: 2, asks: 0 },
        embedding: "none",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/references" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.runSpecId}/blocks`,
});

export const agentNameRunSpecText = defineGetEntry(agentNameState, {
  id: "agent-name-run-spec-text",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "agent-name-run-spec"),
      token: "sha256:3bef141fa1e87f695e9c986d0a76d0c44b8fd276ca75f375e1eb81a4de630292",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.runSpecId}/text`,
  headers: READS_ASKS,
});

/** The reader's read of the running issue's spec: already at the version the Spec tab shows. */
export const agentNameRunDocumentRead = defineGetEntry(agentNameState, {
  id: "agent-name-run-document-read",
  answer: (ids) =>
    meDocumentRead({
      artifact_id: ids.runSpecId,
      version: 1,
      read_at: "2026-12-04T17:56:17.953616Z",
    }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/read_at"],
  path: (ids) => `/api/v1/me/documents/${ids.runSpecId}/read`,
});

/** The spec's one block, which the Spec tab reads once the reader holds a read version of it. */
export const agentNameRunSpecReferences = defineGetEntry(agentNameState, {
  id: "agent-name-run-spec-references",
  answer: (ids) =>
    references({
      node: {
        kind: "artifact",
        id: ids.runSpecId,
        issue_key: ids.runIssue,
        project: "AGT",
        ref: `dispatch://${ids.runIssue}/spec`,
        made_by: [alice],
        made_at: RUN_SPEC_CREATED,
        changed_by: [alice],
        changed_at: RUN_CREATED,
        parent: { kind: "issue", id: ids.runIssue, ref: `dispatch://${ids.runIssue}` },
        parent_version: null,
      },
      edges: [
        {
          kind: "part_of",
          direction: "in",
          node: {
            kind: "block",
            id: `${ids.runIssue}/spec#${ids.runBlockId}`,
            block_id: ids.runBlockId,
            issue_key: ids.runIssue,
            project: "AGT",
            ref: `dispatch://${ids.runIssue}/spec#b-${ids.runBlockId}`,
            document: `dispatch://${ids.runIssue}/spec`,
            changed_version: 1,
            made_by: [alice],
            made_at: RUN_CREATED,
            changed_by: [alice],
            changed_at: RUN_CREATED,
            parent: {
              kind: "artifact",
              id: ids.runSpecId,
              ref: `dispatch://${ids.runIssue}/spec`,
            },
            parent_version: 1,
          },
          excerpt: {
            block_id: ids.runBlockId,
            ...textWithTree("text", "agent-name-run-spec-excerpt"),
          },
          created_at: RUN_CREATED,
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
  minted: [
    "/node/made_at",
    "/node/changed_at",
    "/edges/0/node/made_at",
    "/edges/0/node/changed_at",
    "/edges/0/created_at",
  ],
  path: "/api/v1/references",
  query: (ids) => ({ kind: "part_of", to: `dispatch://${ids.runIssue}/spec` }),
});

const LONG_CREATED = "2026-12-04T17:56:19.084417Z";
const LONG_ROOT = "2026-12-04T17:56:19.113798Z";
const LONG_REPLY = "2026-12-04T17:56:19.12345Z";

export const agentNameLongAgents = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-agents",
  answer: () =>
    agents([
      {
        session_id: "e2e-run-agent",
        title: LONG_TITLE,
        dir: "",
        machine_id: "",
        host: "",
        roles: [],
        capabilities: [],
        last_seen: 1796406979497,
        state: "live",
        open_asks: 0,
        last_activity: LONG_REPLY,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/session_id" },
    { kind: "value", pointer: "/0/title" },
    { kind: "value", pointer: "/0/state" },
  ],
  minted: ["/0/last_seen", "/0/last_activity"],
  path: "/api/v1/agents",
});

/** The state of the one session the Conversation names: live, under its long title. */
export const agentNameLongAgentStates = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-agent-states",
  answer: () => runningStates(LONG_TITLE),
  compare: STATES_COMPARE,
  path: "/api/v1/agents/states",
  query: { id: "e2e-run-agent" },
});

export const agentNameLongProjects = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-projects",
  answer: () =>
    projects([
      {
        key: "AGT",
        name: "Agents",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T17:56:19.075742Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/open_asks" },
  ],
  minted: ["/0/created_at"],
  path: "/api/v1/projects",
});

export const agentNameLongIssue = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issue,
      project: "AGT",
      title: "Long agent name",
      created_by: alice,
      created_at: LONG_CREATED,
      updated_at: LONG_REPLY,
      primary_artifact_id: ids.specId,
      last_seq: 3,
      artifacts: [
        {
          id: ids.specId,
          issue_key: ids.issue,
          project: "AGT",
          session_id: null,
          ref_key: `${ids.issue}/spec`,
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          primary: true,
          created_by: alice,
          created_at: "2026-12-04T17:56:19.085162Z",
          versions: [
            {
              number: 1,
              named: false,
              summary: null,
              authors: [alice],
              created_at: LONG_CREATED,
              size: 0,
            },
          ],
          approval: { state: "draft", latest_version: 1, carries_version: null },
        },
      ],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/last_seq" },
    { kind: "value", pointer: "/claim" },
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
  ],
  path: (ids) => `/api/v1/issues/${ids.issue}`,
});

export const agentNameLongIssueAsks = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-issue-asks",
  answer: () => issueAsks(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/AGT-1/asks",
  query: { state: "all" },
});

export const agentNameLongIssueAskThreads = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-issue-ask-threads",
  answer: () => issueAsks(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/AGT-1/asks",
  query: { state: "all", thread: "1" },
});

export const agentNameLongIssueComments = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-issue-comments",
  answer: () => issueComments(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/AGT-1/comments",
});

/** The Conversation's read of the same issue's comments, a page with no thread. */
export const agentNameLongIssueCommentsPage = deriveCommentThreadPage(
  agentNameLongState,
  agentNameLongIssueComments,
  "agent-name-long-issue-comments-page"
);

export const agentNameLongIssueEventsFirst = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-issue-events-first",
  answer: (ids) =>
    issueEvents([
      {
        id: 2,
        issue_key: ids.issue,
        artifact_id: null,
        project: "AGT",
        seq: 1,
        type: "issue.created",
        actor: alice,
        notify: true,
        created_at: LONG_CREATED,
        payload: { key: ids.issue, title: "Long agent name", status: "triage", needs: [] },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/payload/needs" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issue}/events`,
  query: { after: "0", limit: "1" },
});

/** The Conversation's head: the session's reply under its own root turn. */
export const agentNameLongIssueEventsHead = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-issue-events-head",
  answer: (ids) =>
    issueEvents([
      {
        id: 4,
        issue_key: ids.issue,
        artifact_id: null,
        project: "AGT",
        seq: 3,
        type: "message.answered",
        actor: LONG,
        notify: false,
        created_at: LONG_REPLY,
        payload: {
          id: ids.reply,
          body: "Reply turn",
          author: LONG,
          issue_key: ids.issue,
          in_reply_to: ids.root,
        },
        trees: { "payload.body": displayTree("agent-name-long-reply") },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/trees/payload.body" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issue}/events`,
  query: { limit: "1", order: "desc" },
});

/** The session's two turns: its root and its reply under it. */
export const agentNameLongIssueMessages = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-issue-messages",
  answer: (ids) =>
    issueMessages([
      {
        message: message(ids.issue, ids.root, LONG, "agent-name-long-root", LONG_ROOT),
        replies: [
          {
            ...message(ids.issue, ids.reply, LONG, "agent-name-long-reply", LONG_REPLY),
            in_reply_to: ids.root,
          },
        ],
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/message/id" },
    { kind: "value", pointer: "/0/message/author" },
    { kind: "value", pointer: "/0/message/body_tree" },
    { kind: "length", pointer: "/0/replies" },
    { kind: "value", pointer: "/0/replies/0/id" },
    { kind: "value", pointer: "/0/replies/0/author" },
    { kind: "value", pointer: "/0/replies/0/body_tree" },
  ],
  minted: ["/0/message/created_at", "/0/replies/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issue}/messages`,
});

/** The issue's unread thread set, which the Conversation reads for its turns: none. */
export const agentNameLongReplies = defineGetEntry(agentNameLongState, {
  id: "agent-name-long-replies",
  answer: () =>
    meReplies({ rows: [], total: 0, limit: 200, offset: 0, as_of: "2026-12-04T17:56:19.53542Z" }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of"],
  path: "/api/v1/me/replies",
  query: (ids) => ({ issue: ids.issue, limit: "200" }),
});

/** The read of several records the List and Board rows send: the margin's cards of the run's and
 *  the stop's asks, batched however the page asks them (`reference-reads.ts`). */
export const agentNameAskReads = deriveReferenceReads(agentNameState, "agent-name-ask-reads", [
  agentNameRunAsk,
  agentNameStopAsk,
]);

export const agentNameInventory: readonly InventoryEntry[] = [
  agentNameAskReads,
  agentNameAgents,
  agentNameAgentStates,
  agentNameAgentStates2,
  agentNameAgentStates3,
  agentNameAsksWaitingCount,
  agentNameProjectAsksWaitingCount,
  agentNameProjects,
  agentNameArchitectureSources,
  agentNameProjectInbox,
  agentNameInbox,
  agentNameProjectIssues,
  agentNameProjectOpenIssues,
  agentNameIssues,
  agentNameRunIssue,
  agentNameRunIssueAsks,
  agentNameRunIssueAskThreads,
  agentNameRunAsk,
  agentNameStopAsk,
  agentNameRunIssueCommentsPage,
  agentNameRunIssueComments,
  agentNameRunIssueCoverage,
  agentNameRunIssueDecisions,
  agentNameIssueSubscribers,
  agentNameIssueHandoffs,
  agentNameRunIssueEventsFirst,
  agentNameRunIssueEventsHead,
  agentNameRunIssueMessages,
  agentNameRunSpec,
  agentNameRunSpecBlocks,
  agentNameRunSpecText,
  agentNameRunDocumentRead,
  agentNameRunSpecReferences,
  agentNameLongAgents,
  agentNameLongAgentStates,
  agentNameLongProjects,
  agentNameLongIssue,
  agentNameLongIssueAsks,
  agentNameLongIssueAskThreads,
  agentNameLongIssueCommentsPage,
  agentNameLongIssueComments,
  agentNameLongIssueEventsFirst,
  agentNameLongIssueEventsHead,
  agentNameLongIssueMessages,
  agentNameLongReplies,
];
