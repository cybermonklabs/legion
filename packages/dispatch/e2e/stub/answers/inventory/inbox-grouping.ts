/** Inventory entries for `e2e/inbox-grouping.stub.e2e.ts`: the Inbox's five rows across the
 *  priority and turn bands (`states/inbox-grouping.ts`), the project they are counted under, and
 *  the subscribers of each row's issue or document, which the reading column's card reads as the
 *  keys walk it.
 *
 *  The shell's reads are the smoke family's, and `CORE-1`'s subscribers are theme's: both name no
 *  id of a state (`rows/inbox-grouping.ts`). */
import { agentStates } from "../builders/agents";
import { asksWaitingCount } from "../builders/asks";
import { artifactSubscribers } from "../builders/documents";
import { inbox } from "../builders/inbox";
import { issueSubscribers } from "../builders/issues";
import { projects } from "../builders/projects";
import { defineGetEntry } from "../get-entry";
import { inboxGroupingState } from "../states/inbox-grouping";
import { type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const SESSION = "e2e-inbox-grouping";
const alice = { kind: "user", id: "alice", proven: true } as const;

const URGENT_CREATED = "2026-12-04T17:56:37.41716Z";
const STEADY_FIRST_CREATED = "2026-12-04T17:56:37.430594Z";
const STEADY_SECOND_CREATED = "2026-12-04T17:56:37.440987Z";
const HANDED_CREATED = "2026-12-04T17:56:37.449244Z";
const REPLY_CREATED = "2026-12-04T17:56:37.461701Z";
const DOCUMENT_ASK_CREATED = "2026-12-04T17:56:37.478885Z";

/** A question of the file's session with no options, open and waiting on `waitingOn`. */
function question(
  id: string,
  question: StubTreeName,
  created: string,
  openedEvent: number,
  waitingOn: "human" | "agent"
) {
  return {
    id,
    block_id: null,
    author: { kind: "session", id: SESSION } as const,
    kind: "question" as const,
    ...textWithTree("question", question),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "open" as const,
    opened_event_id: openedEvent,
    created_at: created,
    referenced_by_count: 0,
    revision: 1,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: waitingOn,
    waiting_on_person: "alice",
    options: [],
    answer: null,
    snoozed_until: null,
  };
}

/** A thread with no reply in it: nothing but the asking session following it. */
function thread(created: string) {
  return {
    replies: [],
    edits: [],
    answers: [],
    followers: [{ session_id: SESSION, since: created }],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

/** The reader's question under the handed-back ask, which hands the turn to its session. */
function reply(ids: IdMap) {
  return {
    id: ids.reply,
    issue_key: ids.steadyIssue,
    artifact_id: null,
    author: alice,
    ...textWithTree("body", "inbox-grouping-reply-body"),
    anchor: null,
    reply_to: null,
    answers: null,
    ask_id: ids.handed,
    turn: "agent" as const,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    suggestion: null,
    created_at: REPLY_CREATED,
    mentions: [],
    deliveries: [],
    reply_block: null,
  };
}

/** An issue's ask, under its issue and the priority that issue holds. */
function onIssue(key: string, title: string, priority: number) {
  return {
    issue_key: key,
    artifact_id: null,
    issue: { key, title, assignee: "alice" },
    priority,
    resolved_priority: priority,
    priority_from: null,
  };
}

/** What a band reads of row `at`: which ask it is, the priority and turn that band it, and the
 *  question its card draws. */
const ROW_COMPARE = (at: number) =>
  [
    { kind: "value", pointer: `/${at}/id` },
    { kind: "value", pointer: `/${at}/priority` },
    { kind: "value", pointer: `/${at}/resolved_priority` },
    { kind: "value", pointer: `/${at}/waiting_on` },
    { kind: "value", pointer: `/${at}/question` },
    { kind: "value", pointer: `/${at}/question_tree` },
  ] as const;

/** The reader's Inbox under the cleared filter: the P0 ask, the two P2 asks waiting on the reader
 *  newest first, the P2 ask handed back to its session, and the document's ask, which no priority
 *  reaches. */
export const inboxGroupingInbox = defineGetEntry(inboxGroupingState, {
  id: "inbox-grouping-inbox",
  answer: (ids) =>
    inbox([
      {
        ...question(ids.urgentAsk, "inbox-grouping-urgent-question", URGENT_CREATED, 6, "human"),
        ...onIssue(ids.urgentIssue, "Urgent issue", 0),
        last_reply: null,
        thread: thread(URGENT_CREATED),
      },
      {
        ...question(
          ids.steadySecond,
          "inbox-grouping-steady-second-question",
          STEADY_SECOND_CREATED,
          8,
          "human"
        ),
        ...onIssue(ids.steadyIssue, "Steady issue", 2),
        last_reply: null,
        thread: thread(STEADY_SECOND_CREATED),
      },
      {
        ...question(
          ids.steadyFirst,
          "inbox-grouping-steady-first-question",
          STEADY_FIRST_CREATED,
          7,
          "human"
        ),
        ...onIssue(ids.steadyIssue, "Steady issue", 2),
        last_reply: null,
        thread: thread(STEADY_FIRST_CREATED),
      },
      {
        ...question(ids.handed, "inbox-grouping-handed-question", HANDED_CREATED, 9, "agent"),
        ...onIssue(ids.steadyIssue, "Steady issue", 2),
        last_reply: { author: alice, created_at: REPLY_CREATED },
        thread: { ...thread(HANDED_CREATED), replies: [reply(ids)] },
      },
      {
        ...question(
          ids.documentAsk,
          "inbox-grouping-document-question",
          DOCUMENT_ASK_CREATED,
          12,
          "human"
        ),
        issue_key: null,
        artifact_id: ids.documentId,
        document: { project: "CORE", slug: "banded-document", name: "Banded document" },
        priority: null,
        resolved_priority: null,
        priority_from: null,
        last_reply: null,
        thread: thread(DOCUMENT_ASK_CREATED),
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...ROW_COMPARE(0),
    ...ROW_COMPARE(1),
    ...ROW_COMPARE(2),
    ...ROW_COMPARE(3),
    { kind: "value", pointer: "/3/thread/replies/0/id" },
    { kind: "value", pointer: "/3/thread/replies/0/body_tree" },
    ...ROW_COMPARE(4),
    { kind: "value", pointer: "/4/artifact_id" },
    { kind: "value", pointer: "/4/document" },
  ],
  minted: [
    ...[0, 1, 2, 3, 4].flatMap((at) => [
      `/${at}/created_at`,
      `/${at}/opened_event_id`,
      `/${at}/thread/followers/0/since`,
    ]),
    "/3/last_reply/created_at",
    "/3/thread/replies/0/created_at",
  ],
  path: "/api/v1/inbox",
});

/** The project the five rows are counted under. */
export const inboxGroupingProjects = defineGetEntry(inboxGroupingState, {
  id: "inbox-grouping-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 5,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T17:56:37.382473Z",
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

/** No one subscribed to `CORE-2`, whose three asks' cards read it. */
export const inboxGroupingSteadySubscribers = defineGetEntry(inboxGroupingState, {
  id: "inbox-grouping-steady-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-2/subscribers",
});

/** No one subscribed to the document, whose ask's card reads it. */
export const inboxGroupingDocumentSubscribers = defineGetEntry(inboxGroupingState, {
  id: "inbox-grouping-document-subscribers",
  answer: () => artifactSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.documentId}/subscribers`,
});

/** The asks part of the sidebar's Inbox number: four of the five rows wait on the reader, and the
 *  ask handed back to its session waits on that session. */
export const inboxGroupingAsksWaitingCount = defineGetEntry(inboxGroupingState, {
  id: "inbox-grouping-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 4 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the session that asked every row, which the rows name: no session is listed. */
export const inboxGroupingAgentStates = defineGetEntry(inboxGroupingState, {
  id: "inbox-grouping-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: SESSION },
});

export const inboxGroupingInventory: readonly InventoryEntry[] = [
  inboxGroupingInbox,
  inboxGroupingProjects,
  inboxGroupingSteadySubscribers,
  inboxGroupingDocumentSubscribers,
  inboxGroupingAsksWaitingCount,
  inboxGroupingAgentStates,
];
