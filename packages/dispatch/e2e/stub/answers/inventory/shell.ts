/** Inventory entries for `e2e/shell.stub.e2e.ts`: what the application shell reads when its own
 *  assets fail to download, what it reserves beside a route, and the page it draws when `whoami`
 *  fails.
 *
 *  The shell's reads on every page (whoami, the credential requests, the Inbox, the pinned issues,
 *  the agents' state, the reply counts, the priorities) are the smoke family's entries, which
 *  `rows/shell.ts` serves. */
import {
  artifact,
  artifactBlocks,
  artifactText,
  meDocumentRead,
  putMeDocumentRead,
} from "../builders/artifacts";
import { issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { issueCoverage, issueDecisions, issueDetail, issueSubscribers } from "../builders/issues";
import { projects } from "../builders/projects";
import { whoamiEventHeadReadFailed } from "../builders/whoami";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { shellState, shellWhoamiFaultState } from "../states/shell";
import { defineHttpEntry, type InventoryEntry } from "../types";

const alice = { kind: "user", id: "alice", proven: true } as const;

/** An empty spec, as `GET /api/v1/artifacts/{id}` and the issue's `artifacts` read it. */
function spec(id: string, issueKey: string, created: string) {
  return artifact({
    id,
    issue_key: issueKey,
    ref_key: `${issueKey}/spec`,
    created_by: alice,
    created_at: created,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: "2026-11-27T19:52:36.158192Z",
        size: 0,
      },
    ],
  }).body;
}

const PROJECT_CREATED = "2026-11-27T19:52:15.321Z";

/** `CORE` and the seventeen projects after it, `P00` to `P16`, which the sidebar lists. */
const PROJECT_ROWS = [
  { key: "CORE", name: "Core" },
  ...Array.from({ length: 17 }, (_, index) => {
    const key = `P${String(index).padStart(2, "0")}`;
    return { key, name: `Project ${key}` };
  }),
].map(({ key, name }) => ({
  key,
  name,
  open_asks: 0,
  gated_steps: [] as [],
  proven_sessions: false,
  created_at: PROJECT_CREATED,
}));

export const shellProjects = defineGetEntry(shellState, {
  id: "shell-projects",
  answer: () => projects(PROJECT_ROWS),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/name" },
    { kind: "value", pointer: "/1/key" },
    { kind: "value", pointer: "/17/key" },
    { kind: "value", pointer: "/17/name" },
  ],
  minted: ["/0/created_at", "/17/created_at"],
  path: "/api/v1/projects",
});

/** The issue a failed page chunk leaves unreachable: the shell still reads it. */
export const shellUnreachableIssue = defineGetEntry(shellState, {
  id: "shell-unreachable-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.unreachable,
      number: 1,
      title: "Unreachable page",
      assignee: "alice",
      created_by: alice,
      created_at: "2026-11-27T19:52:15.330792Z",
      updated_at: "2026-11-27T19:52:15.330792Z",
      primary_artifact_id: ids.unreachableSpecId,
      artifacts: [spec(ids.unreachableSpecId, ids.unreachable, "2026-11-27T19:52:15.331559Z")],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/artifacts/0/id" },
  ],
  minted: ["/created_at", "/updated_at"],
  path: (ids) => `/api/v1/issues/${ids.unreachable}`,
});

/** The issue that has a margin: opened, its margin is hidden to leave only a rail. */
export const shellMarginIssue = defineGetEntry(shellState, {
  id: "shell-margin-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.withMargin,
      number: 2,
      title: "Has a margin",
      rank: "V",
      assignee: "alice",
      created_by: alice,
      created_at: "2026-11-27T19:52:36.158192Z",
      updated_at: "2026-11-27T19:52:36.158192Z",
      primary_artifact_id: ids.marginSpecId,
      artifacts: [spec(ids.marginSpecId, ids.withMargin, "2026-11-27T19:52:36.158806Z")],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/artifacts/0/id" },
  ],
  minted: ["/created_at", "/updated_at"],
  path: (ids) => `/api/v1/issues/${ids.withMargin}`,
});

export const shellMarginIssueAsks = defineGetEntry(shellState, {
  id: "shell-margin-issue-asks",
  answer: () => issueAsks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.withMargin}/asks`,
  query: { state: "all" },
});

export const shellMarginIssueComments = defineGetEntry(shellState, {
  id: "shell-margin-issue-comments",
  answer: () => issueComments([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.withMargin}/comments`,
});

export const shellMarginIssueCoverage = defineGetEntry(shellState, {
  id: "shell-margin-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.withMargin, spec_artifact_id: ids.marginSpecId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.withMargin}/coverage`,
});

export const shellMarginIssueDecisions = defineGetEntry(shellState, {
  id: "shell-margin-issue-decisions",
  answer: () => issueDecisions(),
  compare: [
    { kind: "value", pointer: "/entries" },
    { kind: "value", pointer: "/document" },
    { kind: "length", pointer: "/decisions" },
    { kind: "length", pointer: "/open_questions" },
  ],
  path: (ids) => `/api/v1/issues/${ids.withMargin}/decisions`,
});

export const shellMarginIssueSubscribers = defineGetEntry(shellState, {
  id: "shell-margin-issue-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/issues/${ids.withMargin}/subscribers`,
});

export const shellMarginArtifact = defineGetEntry(shellState, {
  id: "shell-margin-artifact",
  answer: (ids) => artifact(spec(ids.marginSpecId, ids.withMargin, "2026-11-27T19:52:36.158806Z")),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/primary" },
    { kind: "value", pointer: "/versions/0/number" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.marginSpecId}`,
});

export const shellMarginArtifactBlocks = defineGetEntry(shellState, {
  id: "shell-margin-artifact-blocks",
  answer: () => artifactBlocks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.marginSpecId}/blocks`,
});

export const shellMarginArtifactText = defineGetEntry(shellState, {
  id: "shell-margin-artifact-text",
  answer: () => artifactText({ unsettled: false, version: 1 }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.marginSpecId}/text`,
  headers: READS_ASKS,
});

/** The reader's read of the spec before the page marks it: no version read. */
export const shellMarginDocumentRead = defineGetEntry(shellState, {
  id: "shell-margin-document-read",
  answer: (ids) => meDocumentRead({ artifact_id: ids.marginSpecId, version: null, read_at: null }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/read_at" },
  ],
  path: (ids) => `/api/v1/me/documents/${ids.marginSpecId}/read`,
});

/** The spec's read mark, sent once the stored version is not the one the Spec tab shows. */
export const shellMarginDocumentReadMark = defineHttpEntry(shellState, {
  id: "shell-margin-document-read-mark",
  answer: (ids) =>
    putMeDocumentRead({
      artifact_id: ids.marginSpecId,
      version: 1,
      read_at: "2026-11-27T19:52:37.477243Z",
    }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/read_at"],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/documents/${ids.marginSpecId}/read`,
    body: { version: 1 },
    principal: { kind: "user", login: "alice" },
  }),
});

/** `whoami` of a server that cannot read the event log's head: its own 503, which the page asks
 *  again for as any read and then stops on, with Retry. */
export const shellWhoamiEventHeadReadFailed = defineGetEntry(shellWhoamiFaultState, {
  id: "shell-whoami-event-head-read-failed",
  answer: () => whoamiEventHeadReadFailed(),
  compare: [
    { kind: "value", pointer: "/code" },
    { kind: "value", pointer: "/error" },
  ],
  path: "/auth/whoami",
});

export const shellInventory: readonly InventoryEntry[] = [
  shellProjects,
  shellUnreachableIssue,
  shellMarginIssue,
  shellMarginIssueAsks,
  shellMarginIssueComments,
  shellMarginIssueCoverage,
  shellMarginIssueDecisions,
  shellMarginIssueSubscribers,
  shellMarginArtifact,
  shellMarginArtifactBlocks,
  shellMarginArtifactText,
  shellMarginDocumentRead,
  shellMarginDocumentReadMark,
  shellWhoamiEventHeadReadFailed,
];
