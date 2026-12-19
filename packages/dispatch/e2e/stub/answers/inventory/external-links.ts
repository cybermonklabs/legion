/** Inventory entries for `e2e/external-links.stub.e2e.ts`: an issue's landing on its empty spec,
 *  whose header's Details draw the issue's one unsafe external link, in the external-links state
 *  (`states/external-links.ts`).
 *
 *  The row sends one write, the spec's read mark, so the value test's row check reads every entry
 *  of its list around it. The shell's reads, the project list and the issue's empty asks,
 *  comments, decisions and subscribers are entries that name no id of a state
 *  (`rows/external-links.ts`). */
import {
  artifact,
  artifactBlocks,
  artifactText,
  meDocumentRead,
  putMeDocumentRead,
} from "../builders/artifacts";
import { issueCoverage, issueDetail } from "../builders/issues";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { EXTERNAL_LINKS_TITLE, externalLinksState, UNSAFE_URL } from "../states/external-links";
import { defineHttpEntry, type IdMap, type InventoryEntry } from "../types";

const ISSUE_CREATED = "2026-12-04T17:56:23.28523Z";
const alice = { kind: "user", id: "alice", proven: true } as const;

/** The empty spec, as `GET /api/v1/artifacts/{id}` and the issue's `artifacts` read it. */
function spec(ids: IdMap) {
  return artifact({
    id: ids.specId,
    issue_key: ids.issueKey,
    ref_key: `${ids.issueKey}/spec`,
    created_by: alice,
    created_at: "2026-12-04T17:56:23.286311Z",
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

/** The issue, whose `external_links` hold the unsafe address the Details draw inert. */
export const externalLinksIssue = defineGetEntry(externalLinksState, {
  id: "external-links-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: EXTERNAL_LINKS_TITLE,
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: ISSUE_CREATED,
      primary_artifact_id: ids.specId,
      external_links: [{ url: UNSAFE_URL, kind: "url" }],
      artifacts: [spec(ids)],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/external_links" },
    { kind: "value", pointer: "/artifacts/0/id" },
  ],
  minted: ["/created_at", "/updated_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const externalLinksIssueCoverage = defineGetEntry(externalLinksState, {
  id: "external-links-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.issueKey, spec_artifact_id: ids.specId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/coverage`,
});

export const externalLinksArtifact = defineGetEntry(externalLinksState, {
  id: "external-links-artifact",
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

export const externalLinksArtifactBlocks = defineGetEntry(externalLinksState, {
  id: "external-links-artifact-blocks",
  answer: () => artifactBlocks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.specId}/blocks`,
});

export const externalLinksArtifactText = defineGetEntry(externalLinksState, {
  id: "external-links-artifact-text",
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
export const externalLinksDocumentRead = defineGetEntry(externalLinksState, {
  id: "external-links-document-read",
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
export const externalLinksDocumentReadMark = defineHttpEntry(externalLinksState, {
  id: "external-links-document-read-mark",
  answer: (ids) =>
    putMeDocumentRead({
      artifact_id: ids.specId,
      version: 1,
      read_at: "2026-12-04T17:56:23.772313Z",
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

export const externalLinksInventory: readonly InventoryEntry[] = [
  externalLinksIssue,
  externalLinksIssueCoverage,
  externalLinksArtifact,
  externalLinksArtifactBlocks,
  externalLinksArtifactText,
  externalLinksDocumentRead,
  externalLinksDocumentReadMark,
];
