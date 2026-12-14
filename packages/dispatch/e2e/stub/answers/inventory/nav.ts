/** Inventory entries for `e2e/nav.stub.e2e.ts`: the issue tabs and their addresses, the page a
 *  missing issue draws, the rail's New issue button, and the Inbox badge a phone draws twice.
 *
 *  The reads of an issue's page that name no id of a state (the comments, decisions, handoffs,
 *  messages and subscribers of `CORE-1`, the architecture sources of `CORE`) are the entries of the
 *  polish and theme families, which `rows/nav.ts` serves too. */
import { agentStates } from "../builders/agents";
import {
  artifact,
  artifactBlocks,
  artifactText,
  meDocumentRead,
  putMeDocumentRead,
} from "../builders/artifacts";
import { asksWaitingCount, issueAsks, projectAsksWaitingCount } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { inbox } from "../builders/inbox";
import {
  issueCollaborators,
  issueCoverage,
  issueDetail,
  issueEvents,
  issueMap,
  issueNotFound,
  issueSummary,
  issuesList,
} from "../builders/issues";
import { projects } from "../builders/projects";
import { defineGetEntry, deriveGetEntry, READS_ASKS } from "../get-entry";
import { navBadgeState, navState } from "../states/nav";
import { textWithTree } from "../trees";
import { defineHttpEntry, type IdMap, type InventoryEntry } from "../types";

const SPEC_CREATED = "2026-11-27T19:51:41.418915Z";
const ISSUE_CREATED = "2026-11-27T19:51:41.418317Z";
const CHILD_CREATED = "2026-11-27T19:51:41.462786Z";
const alice = { kind: "user", id: "alice", proven: true } as const;

/** The empty spec of `CORE-1`, as `GET /api/v1/artifacts/{id}` and the issue's `artifacts` read it. */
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

export const navProjects = defineGetEntry(navState, {
  id: "nav-projects",
  answer: () =>
    projects([
      {
        key: "ARC",
        name: "Archive",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-11-27T19:51:41.401108Z",
      },
      {
        key: "CORE",
        name: "Core",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-11-27T19:51:41.408217Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/name" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/1/name" },
    { kind: "value", pointer: "/1/open_asks" },
  ],
  minted: ["/0/created_at", "/1/created_at"],
  path: "/api/v1/projects",
});

/** The project's open issues, as the create dialog's project page asks for them: the parent and its
 *  child, whose `parent` the page draws. The query is named as the page sends it, so the value
 *  test reads the server's list for that query, in which the entry compares each issue by its
 *  place. */
export const navProjectIssues = defineGetEntry(navState, {
  id: "nav-project-issues",
  answer: (ids) =>
    issuesList([
      issueSummary({
        key: ids.issueKey,
        title: "Ship the release",
        created_at: ISSUE_CREATED,
        updated_at: ISSUE_CREATED,
        primary_artifact_id: ids.specId,
        progress: { tasks: null, children: { done: 0, total: 1 } },
      }),
      issueSummary({
        key: ids.childKey,
        title: "Child task",
        rank: "V",
        parent: ids.issueKey,
        created_at: CHILD_CREATED,
        updated_at: CHILD_CREATED,
        primary_artifact_id: ids.childSpecId,
      }),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/title" },
    { kind: "value", pointer: "/0/needs" },
    { kind: "value", pointer: "/0/progress/children" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/1/title" },
    { kind: "value", pointer: "/1/needs" },
    { kind: "value", pointer: "/1/parent" },
    { kind: "value", pointer: "/1/primary_artifact_id" },
  ],
  minted: ["/0/created_at", "/0/updated_at", "/1/created_at", "/1/updated_at"],
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project's Blocked on you count: no ask waits on the reader. */
export const navProjectAsksWaitingCount = defineGetEntry(navState, {
  id: "nav-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

export const navIssue = defineGetEntry(navState, {
  id: "nav-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Ship the release",
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: ISSUE_CREATED,
      primary_artifact_id: ids.specId,
      progress: { tasks: null, children: { done: 0, total: 1 } },
      artifacts: [spec(ids)],
      children: [
        {
          key: ids.childKey,
          title: "Child task",
          status: "triage",
          subtree_done: 0,
          subtree_total: 1,
          active_at: CHILD_CREATED,
          external_links: [],
        },
      ],
      referenced_by_count: 2,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/artifacts/0/id" },
    { kind: "length", pointer: "/children" },
    { kind: "value", pointer: "/children/0/key" },
    { kind: "value", pointer: "/children/0/title" },
    { kind: "value", pointer: "/progress/children" },
  ],
  minted: ["/created_at", "/updated_at", "/children/0/active_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

/** A key no issue has: the read the page draws "Issue not found" after, and refuses to ask a
 *  fourth time. */
export const navIssueMissing = defineGetEntry(navState, {
  id: "nav-issue-missing",
  answer: () => issueNotFound(),
  compare: [
    { kind: "value", pointer: "/code" },
    { kind: "value", pointer: "/error" },
  ],
  path: "/api/v1/issues/CORE-999",
});

export const navMissingIssueAsks = defineGetEntry(navState, {
  id: "nav-missing-issue-asks",
  answer: () => issueAsks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-999/asks",
  query: { state: "all" },
});

export const navMissingIssueComments = defineGetEntry(navState, {
  id: "nav-missing-issue-comments",
  answer: () => issueComments([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-999/comments",
});

export const navIssueAsks = defineGetEntry(navState, {
  id: "nav-issue-asks",
  answer: () => issueAsks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all" },
});

export const navIssueAskThreads = defineGetEntry(navState, {
  id: "nav-issue-ask-threads",
  answer: () => issueAsks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/asks`,
  query: { state: "all", thread: "1" },
});

export const navIssueCoverage = defineGetEntry(navState, {
  id: "nav-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.issueKey, spec_artifact_id: ids.specId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/coverage`,
});

/** The tree the Children tab draws above its list (`issueMapQuery`): the one child, in the
 *  first lane, which has no head. Neither issue has a priority, and the child waits on nothing,
 *  so it sits in column 0 and the map holds no arrow and no outside issue. The tab fetches the
 *  map's own chunk before this read, so whether the row sends it depends on how soon that chunk
 *  loads before the row leaves the tab. */
export const navIssueMap = defineGetEntry(navState, {
  id: "nav-issue-map",
  answer: (ids) =>
    issueMap({
      lanes: [
        {
          head: null,
          cards: [
            {
              key: ids.childKey,
              title: "Child task",
              status: "triage",
              priority: null,
              resolved_priority: null,
              priority_from: null,
              subtree_done: 0,
              subtree_total: 1,
              active_at: CHILD_CREATED,
              column: 0,
            },
          ],
        },
      ],
      arrows: [],
      outside: [],
    }),
  compare: [{ kind: "value", pointer: "" }],
  minted: ["/lanes/0/cards/0/active_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/map`,
});

/** The issue's whole event feed, which is the one `issue.created`, whichever window the page
 *  reads it with (the first event, the newest, or the Activity tab's page of 200). */
export const navIssueEvents = defineGetEntry(navState, {
  id: "nav-issue-events",
  answer: (ids) =>
    issueEvents([
      {
        id: 3,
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
          title: "Ship the release",
          labels: [],
          number: 1,
          parent: null,
          status: "triage",
          changed: ["title", "status", "rank", "assignee"],
          project: "CORE",
          advances: [],
          assignee: "alice",
          last_seq: 1,
          priority: null,
          ancestors: [],
          closed_at: null,
          blocked_by: [],
          needs: [],
          components: { ids: [], mode: "inherit", reason: null, unknown: [], inherited_from: null },
          created_at: ISSUE_CREATED,
          created_by: { id: "alice", kind: "user", proven: true },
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
    { kind: "value", pointer: "/0/payload/title" },
    { kind: "value", pointer: "/0/payload/needs" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/events`,
});

export const navIssueEventsFirst = deriveGetEntry(navIssueEvents, {
  id: "nav-issue-events-first",
  query: { after: "0", limit: "1" },
});

export const navIssueEventsHead = deriveGetEntry(navIssueEvents, {
  id: "nav-issue-events-head",
  query: { limit: "1", order: "desc" },
});

export const navIssueEventsActivity = deriveGetEntry(navIssueEvents, {
  id: "nav-issue-events-activity",
  query: { limit: "200", order: "desc" },
});

export const navIssueCollaborators = defineGetEntry(navState, {
  id: "nav-issue-collaborators",
  answer: (ids) => issueCollaborators({ issue_key: ids.issueKey }),
  compare: [
    { kind: "value", pointer: "/issue_key" },
    { kind: "length", pointer: "/people" },
    { kind: "value", pointer: "/people/0/login" },
    { kind: "value", pointer: "/people/0/reasons" },
    { kind: "length", pointer: "/agents" },
    { kind: "value", pointer: "/legion_registry" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/collaborators`,
});

export const navArtifact = defineGetEntry(navState, {
  id: "nav-artifact",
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

export const navArtifactBlocks = defineGetEntry(navState, {
  id: "nav-artifact-blocks",
  answer: () => artifactBlocks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.specId}/blocks`,
});

export const navArtifactText = defineGetEntry(navState, {
  id: "nav-artifact-text",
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
export const navDocumentRead = defineGetEntry(navState, {
  id: "nav-document-read",
  answer: (ids) => meDocumentRead({ artifact_id: ids.specId, version: null, read_at: null }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/read_at" },
  ],
  path: (ids) => `/api/v1/me/documents/${ids.specId}/read`,
});

/** The spec's read mark, sent once the stored version is not the one the Spec tab shows. */
export const navDocumentReadMark = defineHttpEntry(navState, {
  id: "nav-document-read-mark",
  answer: (ids) =>
    putMeDocumentRead({
      artifact_id: ids.specId,
      version: 1,
      read_at: "2026-11-27T19:51:42.82497Z",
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

const BADGE_ASK_CREATED = "2026-11-27T19:53:41.095795Z";

/** The Inbox of a reader with one open ask, which the badge counts. */
export const navBadgeInbox = defineGetEntry(navBadgeState, {
  id: "nav-badge-inbox",
  answer: (ids) =>
    inbox([
      {
        id: ids.askId,
        issue_key: ids.issueKey,
        artifact_id: null,
        block_id: null,
        author: { kind: "session", id: "e2e-nav" },
        kind: "question",
        ...textWithTree("question", "nav-badge-question"),
        multiple: false,
        urgency: "med",
        anchor: null,
        state: "open",
        opened_event_id: 3,
        created_at: BADGE_ASK_CREATED,
        referenced_by_count: 0,
        revision: 1,
        edited_at: null,
        asked_of: null,
        asked_of_by: null,
        asked_of_at: null,
        waiting_on: "human",
        waiting_on_person: "alice",
        options: [],
        answer: null,
        issue: { key: ids.issueKey, title: "Badge colour", assignee: "alice" },
        priority: null,
        resolved_priority: null,
        priority_from: null,
        last_reply: null,
        snoozed_until: null,
        thread: {
          replies: [],
          edits: [],
          answers: [],
          followers: [{ session_id: "e2e-nav", since: BADGE_ASK_CREATED }],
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
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "value", pointer: "/0/issue/title" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id", "/0/thread/followers/0/since"],
  path: "/api/v1/inbox",
});

/** The asks part of the Inbox badge: the one open ask waits on the reader. */
export const navBadgeAsksWaitingCount = defineGetEntry(navBadgeState, {
  id: "nav-badge-asks-waiting-count",
  answer: () => asksWaitingCount({ count: 1 }),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/me/asks/waiting-count",
});

/** The asking session's state, which the drawer reads: none, as it is not live. */
export const navBadgeAgentStates = defineGetEntry(navBadgeState, {
  id: "nav-badge-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: "e2e-nav" },
});

export const navInventory: readonly InventoryEntry[] = [
  navProjects,
  navProjectIssues,
  navProjectAsksWaitingCount,
  navIssue,
  navIssueMissing,
  navMissingIssueAsks,
  navMissingIssueComments,
  navIssueAsks,
  navIssueAskThreads,
  navIssueCoverage,
  navIssueMap,
  navIssueEventsFirst,
  navIssueEventsHead,
  navIssueEventsActivity,
  navIssueEvents,
  navIssueCollaborators,
  navArtifact,
  navArtifactBlocks,
  navArtifactText,
  navDocumentRead,
  navDocumentReadMark,
  navBadgeInbox,
  navBadgeAsksWaitingCount,
  navBadgeAgentStates,
];
