/** Inventory entries for `e2e/unknown-directive.stub.e2e.ts`: the Conversation of one issue whose
 *  comment, messages and asks hold a directive the block schema does not know or a typed block
 *  whose content breaks its rule, in the unknown-directive state (`states/unknown-directive.ts`).
 *
 *  Every body and question is a text of `texts.json`, under the reading `api/text_trees.go` gives
 *  its field: an ask's question in the latest mode, a comment's or a message's body in the body
 *  mode. The shell's reads and the issue's empty handoffs and subscribers are the entries of the
 *  smoke and theme families that name no id of a state (`rows/unknown-directive.ts`). */
import { agentStates } from "../builders/agents";
import { asksWaitingCount, askThread, issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { inbox } from "../builders/inbox";
import { issueDetail, issueEvents, issueMessages } from "../builders/issues";
import { projects } from "../builders/projects";
import { defineGetEntry, deriveCommentThreadPage } from "../get-entry";
import { deriveReferenceReads } from "../reference-reads";
import { UNKNOWN_DIRECTIVE_TITLE, unknownDirectiveState } from "../states/unknown-directive";
import { displayText, type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const ISSUE_CREATED = "2026-12-04T18:11:35.483578Z";
const SPEC_CREATED = "2026-12-04T18:11:35.484031Z";
const CONTAINER_ASK_CREATED = "2026-12-04T18:11:35.494324Z";
const BROKEN_ASK_CREATED = "2026-12-04T18:11:35.518715Z";
/** The newest write of the state, the byte-order-mark message, which is the issue's head. */
const HEAD_CREATED = "2026-12-04T18:11:35.536788Z";
const alice = { kind: "user", id: "alice", proven: true } as const;
const agent = { kind: "session", id: "e2e-directive-agent" } as const;

/** The empty spec, as the issue's `artifacts` read it. */
const spec = (ids: IdMap) => ({
  id: ids.specId,
  issue_key: ids.issueKey,
  project: "CORE",
  session_id: null,
  ref_key: `${ids.issueKey}/spec`,
  slug: "spec",
  name: "spec.md",
  kind: "doc" as const,
  primary: true,
  created_by: alice,
  created_at: SPEC_CREATED,
  versions: [
    {
      number: 1,
      named: false,
      summary: null,
      authors: [alice],
      created_at: ISSUE_CREATED,
      size: 0,
    },
  ],
  approval: { state: "draft" as const, latest_version: 1, carries_version: null },
});

/** The two asks: the one holding the unknown container, then the one whose typed block breaks
 *  its rule. */
function asks(ids: IdMap) {
  const ask = (id: string, question: StubTreeName, openedEventId: number, createdAt: string) => ({
    id,
    issue_key: ids.issueKey,
    artifact_id: null,
    block_id: null,
    author: agent,
    kind: "question" as const,
    ...textWithTree("question", question),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "open" as const,
    opened_event_id: openedEventId,
    created_at: createdAt,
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
  });
  return {
    container: ask(
      ids.containerAskId,
      "unknown-directive-container-question",
      3,
      CONTAINER_ASK_CREATED
    ),
    broken: ask(ids.brokenAskId, "unknown-directive-broken-ask-question", 6, BROKEN_ASK_CREATED),
  };
}

/** An ask's thread: nothing but its asking session following it. */
function thread(createdAt: string) {
  return {
    replies: [],
    edits: [],
    answers: [],
    followers: [{ session_id: agent.id, since: createdAt }],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

/** One root message of the issue, as `GET /api/v1/issues/{key}/messages` lists it. */
function message(ids: IdMap, id: string, body: StubTreeName, createdAt: string) {
  return {
    message: {
      id,
      issue_key: ids.issueKey,
      author: agent,
      ...textWithTree("body", body),
      target: null,
      in_reply_to: null,
      broadcast_id: null,
      created_at: createdAt,
      edited_at: null,
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      reply_block: null,
    },
    replies: [],
  };
}

export const unknownDirectiveProjects = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 2,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T18:11:35.479862Z",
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

/** The reader's Inbox: both open asks, the newest first. */
export const unknownDirectiveInbox = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-inbox",
  answer: (ids) => {
    const { container, broken } = asks(ids);
    const issue = { key: ids.issueKey, title: UNKNOWN_DIRECTIVE_TITLE, assignee: "alice" };
    const row = { issue, priority: null, resolved_priority: null, priority_from: null };
    return inbox([
      {
        ...broken,
        ...row,
        last_reply: null,
        snoozed_until: null,
        thread: thread(BROKEN_ASK_CREATED),
      },
      {
        ...container,
        ...row,
        last_reply: null,
        snoozed_until: null,
        thread: thread(CONTAINER_ASK_CREATED),
      },
    ]);
  },
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question" },
    { kind: "value", pointer: "/0/question_tree" },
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

export const unknownDirectiveIssue = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-issue",
  answer: (ids) => {
    const { container, broken } = asks(ids);
    return issueDetail({
      key: ids.issueKey,
      title: UNKNOWN_DIRECTIVE_TITLE,
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: HEAD_CREATED,
      primary_artifact_id: ids.specId,
      last_seq: 7,
      comment_count: 1,
      artifacts: [spec(ids)],
      open_asks: [
        { ...container, last_reply: null },
        { ...broken, last_reply: null },
      ],
      referenced_by_count: 1,
    });
  },
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/last_seq" },
    { kind: "value", pointer: "/comment_count" },
    { kind: "length", pointer: "/open_asks" },
    { kind: "value", pointer: "/open_asks/0/id" },
    { kind: "value", pointer: "/open_asks/0/question_tree" },
    { kind: "value", pointer: "/open_asks/1/id" },
    { kind: "value", pointer: "/open_asks/1/question_tree" },
  ],
  minted: ["/created_at", "/updated_at", "/open_asks/0/created_at", "/open_asks/1/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const unknownDirectiveIssueAsks = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-issue-asks",
  answer: (ids) => {
    const { container, broken } = asks(ids);
    return issueAsks([
      { ...container, last_reply: null },
      { ...broken, last_reply: null },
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
  ],
  minted: ["/0/created_at", "/0/opened_event_id", "/1/created_at", "/1/opened_event_id"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all" },
});

/** The asks with their threads, from which the Conversation draws each ask's turn. */
export const unknownDirectiveIssueAskThreads = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-issue-ask-threads",
  answer: (ids) => {
    const { container, broken } = asks(ids);
    return issueAsks([
      { ...container, last_reply: null, thread: thread(CONTAINER_ASK_CREATED) },
      { ...broken, last_reply: null, thread: thread(BROKEN_ASK_CREATED) },
    ]);
  },
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "length", pointer: "/0/thread/followers" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/1/question" },
    { kind: "value", pointer: "/1/question_tree" },
    { kind: "length", pointer: "/1/thread/followers" },
  ],
  minted: [
    "/0/created_at",
    "/0/opened_event_id",
    "/0/thread/followers/0/since",
    "/1/created_at",
    "/1/opened_event_id",
    "/1/thread/followers/0/since",
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all", thread: "1" },
});

const ASK_COMPARE = [
  { kind: "value", pointer: "/ask/id" },
  { kind: "value", pointer: "/ask/question" },
  { kind: "value", pointer: "/ask/question_tree" },
  { kind: "value", pointer: "/ask/state" },
] as const;

export const unknownDirectiveContainerAsk = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-container-ask",
  answer: (ids) => askThread({ ask: asks(ids).container, ...thread(CONTAINER_ASK_CREATED) }),
  compare: ASK_COMPARE,
  minted: ["/ask/created_at", "/ask/opened_event_id", "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.containerAskId}`,
});

export const unknownDirectiveBrokenAsk = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-broken-ask",
  answer: (ids) => askThread({ ask: asks(ids).broken, ...thread(BROKEN_ASK_CREATED) }),
  compare: ASK_COMPARE,
  minted: ["/ask/created_at", "/ask/opened_event_id", "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.brokenAskId}`,
});

/** The Conversation's two ask cards read their threads through the page's read of several
 *  records (`useAskThreadRead`), in one batch or two. */
export const unknownDirectiveReads = deriveReferenceReads(
  unknownDirectiveState,
  "unknown-directive-reads",
  [unknownDirectiveContainerAsk, unknownDirectiveBrokenAsk]
);

export const unknownDirectiveIssueComments = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-issue-comments",
  answer: (ids) =>
    issueComments([
      {
        id: ids.containerCommentId,
        issue_key: ids.issueKey,
        artifact_id: null,
        author: agent,
        ...textWithTree("body", "unknown-directive-container-body"),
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
        created_at: "2026-12-04T18:11:35.507438Z",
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
  path: (ids) => `/api/v1/issues/${ids.issueKey}/comments`,
});

/** The Conversation's read of the same issue's comments, as a page of their threads. */
export const unknownDirectiveIssueCommentsPage = deriveCommentThreadPage(
  unknownDirectiveState,
  unknownDirectiveIssueComments,
  "unknown-directive-issue-comments-page"
);

/** The four root messages, oldest first: the unknown container, the broken typed block, and the
 *  two whose fence lines follow a lone carriage return and a byte-order mark. */
export const unknownDirectiveIssueMessages = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-issue-messages",
  answer: (ids) =>
    issueMessages([
      message(
        ids,
        ids.containerMessageId,
        "unknown-directive-container-body",
        "2026-12-04T18:11:35.51257Z"
      ),
      message(
        ids,
        ids.brokenMessageId,
        "unknown-directive-broken-message-body",
        "2026-12-04T18:11:35.529463Z"
      ),
      message(
        ids,
        ids.lineFeedsMessageId,
        "unknown-directive-line-feeds-body",
        "2026-12-04T18:11:35.531581Z"
      ),
      message(
        ids,
        ids.byteOrderMarkMessageId,
        "unknown-directive-byte-order-mark-body",
        HEAD_CREATED
      ),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/message/id" },
    { kind: "value", pointer: "/0/message/body" },
    { kind: "value", pointer: "/0/message/body_tree" },
    { kind: "value", pointer: "/1/message/id" },
    { kind: "value", pointer: "/1/message/body" },
    { kind: "value", pointer: "/1/message/body_tree" },
    { kind: "value", pointer: "/2/message/id" },
    { kind: "value", pointer: "/2/message/body" },
    { kind: "value", pointer: "/2/message/body_tree" },
    { kind: "value", pointer: "/3/message/id" },
    { kind: "value", pointer: "/3/message/body" },
    { kind: "value", pointer: "/3/message/body_tree" },
  ],
  minted: [
    "/0/message/created_at",
    "/1/message/created_at",
    "/2/message/created_at",
    "/3/message/created_at",
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/messages`,
});

export const unknownDirectiveIssueEventsFirst = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-issue-events-first",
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
          rank: "U",
          repo: null,
          claim: null,
          route: null,
          title: UNKNOWN_DIRECTIVE_TITLE,
          labels: [],
          number: 1,
          parent: null,
          status: "triage",
          changed: ["title", "status", "rank", "assignee"],
          project: "CORE",
          advances: [],
          assignee: "alice",
          due_date: null,
          last_seq: 1,
          priority: null,
          ancestors: [],
          closed_at: null,
          blocked_by: [],
          needs: [],
          components: { ids: [], mode: "inherit", reason: null, unknown: [], inherited_from: null },
          created_at: ISSUE_CREATED,
          created_by: alice,
          updated_at: ISSUE_CREATED,
          priority_from: null,
          resolved_repo: null,
          external_links: [],
          plan_artifact_id: "",
          advances_revision: 0,
          resolved_priority: null,
          primary_artifact_id: ids.specId,
          decisions_artifact_id: "",
          verification_artifact_id: "",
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

/** The issue's head: the byte-order-mark message, the last write that appends an event (the
 *  broken message, written straight into `messages`, appends none). */
export const unknownDirectiveIssueEventsHead = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-issue-events-head",
  answer: (ids) => {
    const head = displayText("unknown-directive-byte-order-mark-body");
    return issueEvents([
      {
        id: 8,
        issue_key: ids.issueKey,
        artifact_id: null,
        project: "CORE",
        seq: 7,
        type: "message.created",
        actor: agent,
        notify: false,
        created_at: HEAD_CREATED,
        payload: {
          id: ids.byteOrderMarkMessageId,
          body: head.markdown,
          author: { id: agent.id, kind: agent.kind },
          target: null,
          edited_at: null,
          issue_key: ids.issueKey,
          created_at: HEAD_CREATED,
          deleted_at: null,
          deleted_by: null,
          deliveries: [],
          in_reply_to: null,
          reply_block: null,
          broadcast_id: null,
          thread_logins: [],
        },
        trees: { "payload.body": head.tree },
      },
    ]);
  },
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/payload/id" },
    { kind: "value", pointer: "/0/trees/payload.body" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/events`,
  query: { limit: "1", order: "desc" },
});

/** The writer session's state, which the Conversation reads: none, as it is not live. */
export const unknownDirectiveAgentStates = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: "e2e-directive-agent" },
});

/** The asks part of the sidebar's Inbox number: the issue's two open asks wait on the reader. */
export const unknownDirectiveAsksWaitingCount = defineGetEntry(unknownDirectiveState, {
  id: "unknown-directive-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 2 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

export const unknownDirectiveInventory: readonly InventoryEntry[] = [
  unknownDirectiveProjects,
  unknownDirectiveInbox,
  unknownDirectiveIssue,
  unknownDirectiveIssueAsks,
  unknownDirectiveIssueAskThreads,
  unknownDirectiveContainerAsk,
  unknownDirectiveBrokenAsk,
  unknownDirectiveReads,
  unknownDirectiveIssueCommentsPage,
  unknownDirectiveIssueComments,
  unknownDirectiveIssueMessages,
  unknownDirectiveIssueEventsFirst,
  unknownDirectiveIssueEventsHead,
  unknownDirectiveAgentStates,
  unknownDirectiveAsksWaitingCount,
];
