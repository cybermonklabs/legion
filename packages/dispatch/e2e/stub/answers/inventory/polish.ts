/** Inventory entries for `e2e/polish.stub.e2e.ts`: the project's list and board, the Inbox and the
 *  issue's margin, where one open ask offers two options.
 *
 *  The reads it shares with every page of a state with the project `CORE` and its issue `CORE-1`
 *  are the entries of the smoke and theme families (see `rows/polish.ts`); the issue's Decisions
 *  read, which lists the ask, is this family's. The row sends one write, the spec's read mark, so
 *  the value test's row check reads every entry of its list around it. */
import { agentStates } from "../builders/agents";
import {
  artifact,
  artifactBlocks,
  artifactText,
  meDocumentRead,
  putMeDocumentRead,
} from "../builders/artifacts";
import {
  asksWaitingCount,
  issueAsks,
  projectAsksWaitingCount,
  sessionAskCounts,
} from "../builders/asks";
import { issueComments } from "../builders/comments";
import { inbox } from "../builders/inbox";
import {
  askDecisionEntry,
  issueCoverage,
  issueDecisions,
  issueDetail,
  issueSummary,
  issuesList,
} from "../builders/issues";
import { defineGetEntry, deriveCommentThreadPage, deriveGetEntry, READS_ASKS } from "../get-entry";
import { polishState } from "../states/polish";
import { displayText, textWithTree } from "../trees";
import { defineHttpEntry, type IdMap, type InventoryEntry } from "../types";

const SPEC_CREATED = "2026-11-27T19:51:52.530417Z";
const ISSUE_CREATED = "2026-11-27T19:51:52.529787Z";
const ASK_CREATED = "2026-11-27T19:51:52.55843Z";
const alice = { kind: "user", id: "alice", proven: true } as const;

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

/** The ask: a question with two options, on the issue and anchored to no document. */
function askRow(ids: IdMap) {
  return {
    id: ids.askId,
    issue_key: ids.issueKey,
    artifact_id: null,
    block_id: null,
    author: { kind: "session", id: "e2e-polish" } as const,
    kind: "question" as const,
    ...textWithTree("question", "polish-ask-question"),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "open" as const,
    opened_event_id: 4,
    created_at: ASK_CREATED,
    referenced_by_count: 0,
    revision: 1,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: "human" as const,
    waiting_on_person: "alice",
    options: [
      { id: "b2", ...textWithTree("label", "polish-option-ship") },
      { id: "b3", ...textWithTree("label", "polish-option-hold") },
    ],
    answer: null,
    last_reply: null,
  };
}

const ASK_COMPARE = [
  { kind: "value", pointer: "/0/id" },
  { kind: "value", pointer: "/0/question" },
  { kind: "value", pointer: "/0/question_tree" },
  { kind: "length", pointer: "/0/options" },
  { kind: "value", pointer: "/0/options/0/label" },
  { kind: "value", pointer: "/0/options/0/label_tree" },
  { kind: "value", pointer: "/0/options/1/label" },
  { kind: "value", pointer: "/0/options/1/label_tree" },
] as const;

/** The unfiltered issue list. The measured project, label and open filters below keep its one
 *  todo issue, labelled `frontend`. The row lists the pinned issues before this wildcard. */
export const polishProjectIssues = defineGetEntry(polishState, {
  id: "polish-project-issues",
  answer: (ids) =>
    issuesList([
      issueSummary({
        key: ids.issueKey,
        title: "Polish the queue",
        status: "todo",
        labels: ["frontend"],
        created_at: ISSUE_CREATED,
        updated_at: ASK_CREATED,
        last_seq: 3,
        primary_artifact_id: ids.specId,
        open_asks: 1,
      }),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/title" },
    { kind: "value", pointer: "/0/status" },
    { kind: "value", pointer: "/0/needs" },
    { kind: "value", pointer: "/0/labels" },
    { kind: "value", pointer: "/0/open_asks" },
    { kind: "value", pointer: "/0/primary_artifact_id" },
  ],
  minted: ["/0/created_at", "/0/updated_at"],
  path: "/api/v1/issues",
});

export const polishProjectFilteredIssues = deriveGetEntry(polishProjectIssues, {
  id: "polish-project-filtered-issues",
  query: { project: "CORE" },
});

export const polishProjectFrontendIssues = deriveGetEntry(polishProjectIssues, {
  id: "polish-project-frontend-issues",
  query: { project: "CORE", label: "frontend" },
});

export const polishProjectOpenIssues = deriveGetEntry(polishProjectIssues, {
  id: "polish-project-open-issues",
  query: { project: "CORE", open: "true" },
});

/** The reader's unfiltered Inbox. */
export const polishInbox = defineGetEntry(polishState, {
  id: "polish-inbox",
  answer: (ids) =>
    inbox([
      {
        ...askRow(ids),
        issue: { key: ids.issueKey, title: "Polish the queue", assignee: "alice" },
        priority: null,
        resolved_priority: null,
        priority_from: null,
        snoozed_until: null,
        thread: {
          replies: [],
          edits: [],
          answers: [],
          followers: [{ session_id: "e2e-polish", since: ASK_CREATED }],
          claimant: null,
          route: null,
          route_status: null,
          route_holder: null,
          route_status_reason: null,
        },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...ASK_COMPARE,
    { kind: "value", pointer: "/0/issue/title" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id", "/0/thread/followers/0/since"],
  path: "/api/v1/inbox",
});

/** The one ask belongs to CORE, so the project filter keeps it. */
export const polishProjectInbox = deriveGetEntry(polishInbox, {
  id: "polish-project-inbox",
  query: { project: "CORE" },
});

export const polishIssue = defineGetEntry(polishState, {
  id: "polish-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Polish the queue",
      status: "todo",
      labels: ["frontend"],
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: ASK_CREATED,
      primary_artifact_id: ids.specId,
      last_seq: 3,
      artifacts: [spec(ids)],
      open_asks: [askRow(ids)],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/labels" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/artifacts/0/id" },
    { kind: "length", pointer: "/open_asks" },
    { kind: "value", pointer: "/open_asks/0/id" },
    { kind: "value", pointer: "/open_asks/0/question_tree" },
    { kind: "value", pointer: "/open_asks/0/options/0/label_tree" },
    { kind: "value", pointer: "/open_asks/0/options/1/label_tree" },
  ],
  minted: ["/created_at", "/updated_at", "/open_asks/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const polishIssueAsks = defineGetEntry(polishState, {
  id: "polish-issue-asks",
  answer: (ids) => issueAsks([askRow(ids)]),
  compare: [{ kind: "length", pointer: "" }, ...ASK_COMPARE],
  minted: ["/0/created_at", "/0/opened_event_id"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all" },
});

/** No comment on `CORE-1`; the issues of nav and shell, which hold none either, are served it. */
export const polishIssueComments = defineGetEntry(polishState, {
  id: "polish-issue-comments",
  answer: () => issueComments([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/comments",
});

/** The Conversation's read of the same issue's comments, a page with no thread. */
export const polishIssueCommentsPage = deriveCommentThreadPage(
  polishState,
  polishIssueComments,
  "polish-issue-comments-page"
);

export const polishIssueCoverage = defineGetEntry(polishState, {
  id: "polish-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.issueKey, spec_artifact_id: ids.specId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/coverage`,
});

/** The Decisions read of the issue: its one entry, the ask, which lies in no document. */
export const polishIssueDecisions = defineGetEntry(polishState, {
  id: "polish-issue-decisions",
  answer: (ids) =>
    issueDecisions({
      entries: [
        askDecisionEntry({
          issueKey: ids.issueKey,
          id: ids.askId,
          question: displayText("polish-ask-question"),
          options: [{ label: "Ship" }, { label: "Hold" }],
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

export const polishArtifact = defineGetEntry(polishState, {
  id: "polish-artifact",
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

export const polishArtifactBlocks = defineGetEntry(polishState, {
  id: "polish-artifact-blocks",
  answer: () => artifactBlocks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.specId}/blocks`,
});

export const polishArtifactText = defineGetEntry(polishState, {
  id: "polish-artifact-text",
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
export const polishDocumentRead = defineGetEntry(polishState, {
  id: "polish-document-read",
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
export const polishDocumentReadMark = defineHttpEntry(polishState, {
  id: "polish-document-read-mark",
  answer: (ids) =>
    putMeDocumentRead({
      artifact_id: ids.specId,
      version: 1,
      read_at: "2026-11-27T19:51:54.1Z",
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

/** The asking session's state, which the page reads: none, as it is not live. */
export const polishAgentStates = defineGetEntry(polishState, {
  id: "polish-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: "e2e-polish" },
});

/** Each session's counts of the asks it wrote: the polish session's one ask waits on the reader. */
export const polishSessionAskCounts = defineGetEntry(polishState, {
  id: "polish-session-ask-counts",
  answer: (ids) =>
    sessionAskCounts({
      sessions: [
        {
          session_id: "e2e-polish",
          waiting_on_you: 1,
          waiting_on_agent: 0,
          issue_keys: [ids.issueKey],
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

/** The asks part of the sidebar's Inbox number: the issue's one open ask waits on the reader. */
export const polishAsksWaitingCount = defineGetEntry(polishState, {
  id: "polish-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 1 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The project's Blocked on you count: the one open ask is on an issue of `CORE`. */
export const polishProjectAsksWaitingCount = defineGetEntry(polishState, {
  id: "polish-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount({ count: 1 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

export const polishInventory: readonly InventoryEntry[] = [
  polishProjectFilteredIssues,
  polishProjectFrontendIssues,
  polishProjectOpenIssues,
  polishProjectIssues,
  polishProjectInbox,
  polishInbox,
  polishIssue,
  polishIssueAsks,
  polishIssueCommentsPage,
  polishIssueComments,
  polishIssueCoverage,
  polishIssueDecisions,
  polishArtifact,
  polishArtifactBlocks,
  polishArtifactText,
  polishDocumentRead,
  polishDocumentReadMark,
  polishAgentStates,
  polishSessionAskCounts,
  polishAsksWaitingCount,
  polishProjectAsksWaitingCount,
];
