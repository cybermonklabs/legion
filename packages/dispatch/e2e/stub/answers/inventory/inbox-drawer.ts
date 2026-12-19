/** Inventory entries for `e2e/inbox-drawer.stub.e2e.ts`: the Inbox the drawer lists over the
 *  issue's page and over the Agents page, the issue's page with its empty spec beneath it, and
 *  the Inbox page the shortcut row ends on (`states/inbox-drawer.ts`).
 *
 *  The project, the issue's subscribers and comments, and the shell's reads are the theme,
 *  polish and smoke families' entries, which name no id of a state (`rows/inbox-drawer.ts`).
 *  The issue's own reads name its spec or its question, so they are this family's, its Decisions
 *  read among them. */
import { agentStates } from "../builders/agents";
import { artifact, artifactBlocks, artifactText, meDocumentRead } from "../builders/artifacts";
import { asksWaitingCount, askThread, issueAsks, sessionAskCounts } from "../builders/asks";
import { inbox } from "../builders/inbox";
import { askDecisionEntry, issueCoverage, issueDecisions, issueDetail } from "../builders/issues";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { inboxDrawerShortcutState, inboxDrawerState } from "../states/inbox-drawer";
import { displayText, type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const ISSUE_CREATED = "2026-12-04T17:56:35.464513Z";
const SPEC_CREATED = "2026-12-04T17:56:35.464914Z";
const ASK_CREATED = "2026-12-04T17:56:35.473647Z";
const SHORTCUT_ASK_CREATED = "2026-12-04T17:56:36.42329Z";
const alice = { kind: "user", id: "alice", proven: true } as const;
const SESSION = "e2e-inbox-drawer";

/** The empty spec, as `GET /api/v1/artifacts/{id}` and the issue's `artifacts` read it. */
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
        size: 0,
      },
    ],
  }).body;
}

/** The question on the issue, anchored to no document, offering Yes and No. */
function askRow(ids: IdMap, question: StubTreeName, created: string) {
  return {
    id: ids.askId,
    issue_key: ids.issueKey,
    artifact_id: null,
    block_id: null,
    author: { kind: "session", id: SESSION } as const,
    kind: "question" as const,
    ...textWithTree("question", question),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "open" as const,
    opened_event_id: 3,
    created_at: created,
    referenced_by_count: 0,
    revision: 1,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: "human" as const,
    waiting_on_person: "alice",
    options: [
      { id: "b2", ...textWithTree("label", "inbox-drawer-option-yes") },
      { id: "b3", ...textWithTree("label", "inbox-drawer-option-no") },
    ],
    answer: null,
  };
}

/** The question's thread: nothing but its asking session following it. */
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

/** The reader's Inbox: the one question, which the drawer draws as its card. */
function inboxOf(ids: IdMap, question: StubTreeName, created: string) {
  return inbox([
    {
      ...askRow(ids, question, created),
      issue: { key: ids.issueKey, title: "Drawer issue", assignee: "alice" },
      priority: null,
      resolved_priority: null,
      priority_from: null,
      last_reply: null,
      snoozed_until: null,
      thread: thread(created),
    },
  ]);
}

/** What the drawer's card reads of the question: its id, its words and its two options. */
const ASK_COMPARE = (at: string) =>
  [
    { kind: "value", pointer: `${at}/id` },
    { kind: "value", pointer: `${at}/question` },
    { kind: "value", pointer: `${at}/question_tree` },
    { kind: "value", pointer: `${at}/state` },
    { kind: "length", pointer: `${at}/options` },
    { kind: "value", pointer: `${at}/options/0/label_tree` },
    { kind: "value", pointer: `${at}/options/1/label_tree` },
  ] as const;

export const inboxDrawerInbox = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-inbox",
  answer: (ids) => inboxOf(ids, "inbox-drawer-question", ASK_CREATED),
  compare: [
    { kind: "length", pointer: "" },
    ...ASK_COMPARE("/0"),
    { kind: "value", pointer: "/0/issue/title" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id", "/0/thread/followers/0/since"],
  path: "/api/v1/inbox",
});

/** The issue whose header the drawer opens over: its title is the heading the row reads. */
export const inboxDrawerIssue = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Drawer issue",
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: ASK_CREATED,
      primary_artifact_id: ids.specId,
      last_seq: 2,
      artifacts: [spec(ids)],
      open_asks: [{ ...askRow(ids, "inbox-drawer-question", ASK_CREATED), last_reply: null }],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/artifacts/0/id" },
    { kind: "length", pointer: "/open_asks" },
    ...ASK_COMPARE("/open_asks/0"),
  ],
  minted: ["/created_at", "/updated_at", "/open_asks/0/created_at", "/open_asks/0/opened_event_id"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const inboxDrawerIssueAsks = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-issue-asks",
  answer: (ids) =>
    issueAsks([{ ...askRow(ids, "inbox-drawer-question", ASK_CREATED), last_reply: null }]),
  compare: [{ kind: "length", pointer: "" }, ...ASK_COMPARE("/0")],
  minted: ["/0/created_at", "/0/opened_event_id"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all" },
});

/** The question read on its own, as the margin's card reads it. */
export const inboxDrawerAsk = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-ask",
  answer: (ids) =>
    askThread({ ask: askRow(ids, "inbox-drawer-question", ASK_CREATED), ...thread(ASK_CREATED) }),
  compare: [...ASK_COMPARE("/ask"), { kind: "length", pointer: "/followers" }],
  minted: ["/ask/created_at", "/ask/opened_event_id", "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.askId}`,
});

export const inboxDrawerIssueCoverage = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.issueKey, spec_artifact_id: ids.specId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/coverage`,
});

/** The Decisions read of the issue: its one entry, the question, which lies in no document. */
export const inboxDrawerIssueDecisions = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-issue-decisions",
  answer: (ids) =>
    issueDecisions({
      entries: [
        askDecisionEntry({
          issueKey: ids.issueKey,
          id: ids.askId,
          question: displayText("inbox-drawer-question"),
          options: [{ label: "Yes" }, { label: "No" }],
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

export const inboxDrawerArtifact = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-artifact",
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

export const inboxDrawerArtifactBlocks = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-artifact-blocks",
  answer: () => artifactBlocks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.specId}/blocks`,
});

export const inboxDrawerArtifactText = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-artifact-text",
  answer: () => artifactText({ unsettled: false, version: 1 }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.specId}/text`,
  headers: READS_ASKS,
});

/** The reader's read of the spec before the page marks it: no version read. */
export const inboxDrawerDocumentRead = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-document-read",
  answer: (ids) => meDocumentRead({ artifact_id: ids.specId, version: null, read_at: null }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/read_at" },
  ],
  path: (ids) => `/api/v1/me/documents/${ids.specId}/read`,
});

/** The asks part of the sidebar's Inbox number: the one question waits on the reader. */
export const inboxDrawerAsksWaitingCount = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 1 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the question's asking session, which the drawer's card names: no session is
 *  listed. */
export const inboxDrawerAgentStates = defineGetEntry(inboxDrawerState, {
  id: "inbox-drawer-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: SESSION },
});

/** The Inbox the shortcut opens over the Agents page, and that the Inbox page then lists. */
export const inboxDrawerShortcutInbox = defineGetEntry(inboxDrawerShortcutState, {
  id: "inbox-drawer-shortcut-inbox",
  answer: (ids) => inboxOf(ids, "inbox-drawer-shortcut-question", SHORTCUT_ASK_CREATED),
  compare: [
    { kind: "length", pointer: "" },
    ...ASK_COMPARE("/0"),
    { kind: "value", pointer: "/0/issue/title" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id", "/0/thread/followers/0/since"],
  path: "/api/v1/inbox",
});

/** The asks part of the sidebar's Inbox number: the one question waits on the reader. */
export const inboxDrawerShortcutAsksWaitingCount = defineGetEntry(inboxDrawerShortcutState, {
  id: "inbox-drawer-shortcut-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 1 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The state of the question's asking session, which the drawer's card names: no session is
 *  listed. */
export const inboxDrawerShortcutAgentStates = defineGetEntry(inboxDrawerShortcutState, {
  id: "inbox-drawer-shortcut-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: SESSION },
});

/** The Agents page's counts of the asks each session wrote: the session's one question, on
 *  `CORE-1`, waits on the reader. */
export const inboxDrawerShortcutSessionAskCounts = defineGetEntry(inboxDrawerShortcutState, {
  id: "inbox-drawer-shortcut-session-ask-counts",
  answer: (ids) =>
    sessionAskCounts({
      sessions: [
        { session_id: SESSION, waiting_on_you: 1, waiting_on_agent: 0, issue_keys: [ids.issueKey] },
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

export const inboxDrawerInventory: readonly InventoryEntry[] = [
  inboxDrawerInbox,
  inboxDrawerIssue,
  inboxDrawerIssueAsks,
  inboxDrawerAsk,
  inboxDrawerIssueCoverage,
  inboxDrawerIssueDecisions,
  inboxDrawerArtifact,
  inboxDrawerArtifactBlocks,
  inboxDrawerArtifactText,
  inboxDrawerDocumentRead,
  inboxDrawerAsksWaitingCount,
  inboxDrawerAgentStates,
  inboxDrawerShortcutInbox,
  inboxDrawerShortcutAsksWaitingCount,
  inboxDrawerShortcutAgentStates,
  inboxDrawerShortcutSessionAskCounts,
];
