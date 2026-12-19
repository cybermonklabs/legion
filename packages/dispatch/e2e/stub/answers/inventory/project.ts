/** Inventory entries for `e2e/project.stub.e2e.ts`: the project page's issue lists and documents
 *  in each project state (`states/project.ts`), and in the references state the issue's
 *  Artifacts tab and the project document page it links to.
 *
 *  The shell's reads, the one project, its empty Inbox and its architecture sources are the smoke,
 *  layout and theme families'; the references row's empty asks and subscribers of `CORE-1` are
 *  the strikethrough and theme families'. */
import { artifact, artifactBlocks, artifactText } from "../builders/artifacts";
import { projectAsksWaitingCount } from "../builders/asks";
import { issueComments } from "../builders/comments";
import {
  artifactAsks,
  artifactComments,
  artifactSubscribers,
  issueArtifacts,
  issueReferences,
  projectArtifact,
  projectArtifactSummary,
  projectArtifacts,
} from "../builders/documents";
import { issueDetail, issueReferenceSummary, issueSummary, issuesList } from "../builders/issues";
import { references } from "../builders/references";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import {
  LONG_TITLE,
  projectBandsState,
  projectFilterState,
  projectLongTitleState,
  projectPhoneState,
  projectReferencesState,
} from "../states/project";
import { textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const alice = { kind: "user", id: "alice", proven: true } as const;
const session = { kind: "session", id: "e2e-project" } as const;

/** What the issues table reads of each row: its key, title, status and labels. */
function rowCompare(place: number) {
  return [
    { kind: "value", pointer: `/${place}/key` },
    { kind: "value", pointer: `/${place}/title` },
    { kind: "value", pointer: `/${place}/status` },
    { kind: "value", pointer: `/${place}/labels` },
    { kind: "value", pointer: `/${place}/needs` },
  ] as const;
}

const ROW_MINTED = (place: number) => [`/${place}/created_at`, `/${place}/updated_at`];

/** The project's open issues: one labelled todo issue. */
export const projectPhoneIssues = defineGetEntry(projectPhoneState, {
  id: "project-phone-issues",
  answer: (ids) =>
    issuesList([
      issueSummary({
        key: ids.issueKey,
        title: "Needs attention",
        status: "todo",
        labels: ["frontend"],
        created_at: "2026-12-04T18:11:45.938018Z",
        updated_at: "2026-12-04T18:11:45.948907Z",
        last_seq: 2,
        primary_artifact_id: ids.specId,
      }),
    ]),
  compare: [{ kind: "length", pointer: "" }, ...rowCompare(0)],
  minted: ROW_MINTED(0),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project's documents no issue holds: Design notes. */
export const projectPhoneDocuments = defineGetEntry(projectPhoneState, {
  id: "project-phone-documents",
  answer: (ids) =>
    projectArtifacts([
      {
        ...projectArtifact({
          id: ids.documentId,
          created_at: "2026-12-04T18:11:45.952713Z",
          versions: [
            {
              number: 1,
              named: false,
              summary: null,
              authors: [alice],
              created_at: "2026-12-04T18:11:45.952167Z",
              size: 15,
            },
          ],
        }).body,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/slug" },
    { kind: "value", pointer: "/0/name" },
  ],
  minted: ["/0/created_at", "/0/versions/0/created_at"],
  path: "/api/v1/projects/CORE/artifacts",
  query: { unlinked: "true" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const projectPhoneProjectAsksWaitingCount = defineGetEntry(projectPhoneState, {
  id: "project-phone-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

/** The project's open issues: the one issue, which a 1,000-character search filters out. */
export const projectFilterIssues = defineGetEntry(projectFilterState, {
  id: "project-filter-issues",
  answer: (ids) =>
    issuesList([
      issueSummary({
        key: ids.issueKey,
        title: "Core work",
        created_at: "2026-12-04T18:09:15.238463Z",
        updated_at: "2026-12-04T18:09:15.238463Z",
        primary_artifact_id: ids.specId,
      }),
    ]),
  compare: [{ kind: "length", pointer: "" }, ...rowCompare(0)],
  minted: ROW_MINTED(0),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const projectFilterProjectAsksWaitingCount = defineGetEntry(projectFilterState, {
  id: "project-filter-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

/** The project's open issues: the one whose title runs past its row. */
export const projectLongTitleIssues = defineGetEntry(projectLongTitleState, {
  id: "project-long-title-issues",
  answer: (ids) =>
    issuesList([
      issueSummary({
        key: ids.issueKey,
        title: LONG_TITLE,
        status: "todo",
        priority: 2,
        resolved_priority: 2,
        labels: ["smoke"],
        created_at: "2026-12-04T18:09:18.358399Z",
        updated_at: "2026-12-04T18:09:18.371905Z",
        last_seq: 2,
        primary_artifact_id: ids.specId,
      }),
    ]),
  compare: [
    { kind: "length", pointer: "" },
    ...rowCompare(0),
    { kind: "value", pointer: "/0/priority" },
  ],
  minted: ROW_MINTED(0),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const projectLongTitleProjectAsksWaitingCount = defineGetEntry(projectLongTitleState, {
  id: "project-long-title-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

/** The issue in progress, as both band reads list it. */
function openRow(ids: IdMap) {
  return issueSummary({
    key: ids.open,
    title: "Still open",
    status: "in_progress",
    created_at: "2026-12-04T18:09:17.413277Z",
    updated_at: "2026-12-04T18:09:17.424742Z",
    last_seq: 2,
    primary_artifact_id: ids.openSpecId,
  });
}

/** Every issue of the project, the done one too, which the Done filter reads. */
export const projectBandsIssues = defineGetEntry(projectBandsState, {
  id: "project-bands-issues",
  answer: (ids) =>
    issuesList([
      openRow(ids),
      issueSummary({
        key: ids.shipped,
        title: "Already shipped",
        status: "done",
        rank: "V",
        created_at: "2026-12-04T18:09:17.427739Z",
        updated_at: "2026-12-04T18:09:17.443696Z",
        closed_at: "2026-12-04T18:09:17.444339Z",
        last_seq: 2,
        primary_artifact_id: ids.shippedSpecId,
      }),
    ]),
  compare: [{ kind: "length", pointer: "" }, ...rowCompare(0), ...rowCompare(1)],
  minted: [...ROW_MINTED(0), ...ROW_MINTED(1), "/1/closed_at"],
  path: "/api/v1/issues",
  query: { project: "CORE" },
});

/** The project's open issues: the one in progress. */
export const projectBandsOpenIssues = defineGetEntry(projectBandsState, {
  id: "project-bands-open-issues",
  answer: (ids) => issuesList([openRow(ids)]),
  compare: [{ kind: "length", pointer: "" }, ...rowCompare(0)],
  minted: ROW_MINTED(0),
  path: "/api/v1/issues",
  query: { project: "CORE", open: "true" },
});

/** The project page's Blocked on you count: no ask of `CORE` waits on the reader. */
export const projectBandsProjectAsksWaitingCount = defineGetEntry(projectBandsState, {
  id: "project-bands-project-asks-waiting-count",
  answer: () => projectAsksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  path: "/api/v1/projects/CORE/asks/waiting-count",
});

const SOURCE_CREATED = "2026-12-04T18:09:16.377828Z";
const SOURCE_DOC_CREATED = "2026-12-04T18:09:16.401363Z";
const SOURCE_DOC_VERSION = "2026-12-04T18:09:16.399354Z";
const NOTES_CREATED = "2026-12-04T18:09:16.423848Z";
const NOTES_VERSION = "2026-12-04T18:09:16.419991Z";
const COMMENT_CREATED = "2026-12-04T18:09:16.435735Z";

/** A document at its first version, as the lists and its own read carry it. */
function document(
  id: string,
  issueKey: string | null,
  slug: string,
  name: string,
  created: string,
  versionCreated: string,
  size: number
) {
  return {
    id,
    issue_key: issueKey,
    project: "CORE",
    session_id: null,
    ref_key: `${issueKey ?? "CORE"}/${slug}`,
    slug,
    name,
    kind: "doc" as const,
    primary: slug === "spec",
    created_by: alice,
    created_at: created,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: versionCreated,
        size,
      },
    ],
    approval: { state: "draft" as const, latest_version: 1, carries_version: null },
  };
}

/** `CORE-1`'s spec and its Source doc, which cites Design notes. */
function sourceDocuments(ids: IdMap) {
  return [
    document(
      ids.specId,
      ids.issueKey,
      "spec",
      "spec.md",
      "2026-12-04T18:09:16.378285Z",
      SOURCE_CREATED,
      0
    ),
    document(
      ids.sourceDocId,
      ids.issueKey,
      "source-doc",
      "Source doc",
      SOURCE_DOC_CREATED,
      SOURCE_DOC_VERSION,
      42
    ),
  ];
}

/** The project document Design notes, which cites `CORE-2`'s Diagram. */
function notes(ids: IdMap) {
  return document(
    ids.notesId,
    null,
    "design-notes",
    "Design notes",
    NOTES_CREATED,
    NOTES_VERSION,
    39
  );
}

const DOCUMENT_MINTED = (at: string) => [`${at}/created_at`, `${at}/versions/0/created_at`];

export const projectReferencesIssue = defineGetEntry(projectReferencesState, {
  id: "project-references-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Reference source",
      created_by: alice,
      created_at: SOURCE_CREATED,
      updated_at: "2026-12-04T18:09:16.433227Z",
      primary_artifact_id: ids.specId,
      last_seq: 3,
      comment_count: 1,
      artifacts: sourceDocuments(ids),
      referenced_by_count: 2,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "length", pointer: "/artifacts" },
    { kind: "value", pointer: "/artifacts/1/id" },
    { kind: "value", pointer: "/artifacts/1/slug" },
  ],
  minted: [
    "/created_at",
    "/updated_at",
    ...DOCUMENT_MINTED("/artifacts/0"),
    ...DOCUMENT_MINTED("/artifacts/1"),
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

/** The Artifacts tab's list: the spec and the Source doc. */
export const projectReferencesIssueArtifacts = defineGetEntry(projectReferencesState, {
  id: "project-references-issue-artifacts",
  answer: (ids) => issueArtifacts(sourceDocuments(ids)),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/1/name" },
    { kind: "value", pointer: "/1/primary" },
  ],
  minted: [...DOCUMENT_MINTED("/0"), ...DOCUMENT_MINTED("/1")],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/artifacts`,
});

/** The one document a hop out of `CORE-1`'s texts: Design notes, through the Source doc. */
export const projectReferencesIssueReferences = defineGetEntry(projectReferencesState, {
  id: "project-references-issue-references",
  answer: (ids) => {
    const { approval: _approval, ...member } = notes(ids);
    return issueReferences({
      members: [{ artifact: member, depth: 1, via: { kind: "artifact", id: ids.sourceDocId } }],
      truncated: false,
      links: [
        {
          node: {
            kind: "artifact",
            id: ids.notesId,
            project: "CORE",
            ref: "dispatch://CORE/artifact/design-notes",
            made_by: [alice],
            made_at: NOTES_CREATED,
            changed_by: [alice],
            changed_at: NOTES_VERSION,
            parent: null,
            parent_version: null,
          },
          ...textWithTree("name", "project-notes-name"),
          kinds: ["mentions"],
          via: { kind: "artifact", id: ids.sourceDocId },
        },
      ],
      linked_from: [],
    });
  },
  compare: [
    { kind: "length", pointer: "/members" },
    { kind: "value", pointer: "/members/0/artifact/id" },
    { kind: "value", pointer: "/members/0/artifact/name" },
    { kind: "value", pointer: "/members/0/depth" },
    { kind: "value", pointer: "/members/0/via" },
    { kind: "value", pointer: "/truncated" },
    { kind: "length", pointer: "/links" },
    { kind: "value", pointer: "/links/0/node/ref" },
    { kind: "value", pointer: "/links/0/name_tree" },
    { kind: "value", pointer: "/links/0/via" },
  ],
  minted: [
    ...DOCUMENT_MINTED("/members/0/artifact"),
    "/links/0/node/made_at",
    "/links/0/node/changed_at",
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/references`,
  query: { versions: "latest" },
});

/** The session's comment on `CORE-1`, citing Design notes. */
export const projectReferencesIssueComments = defineGetEntry(projectReferencesState, {
  id: "project-references-issue-comments",
  answer: (ids) =>
    issueComments([
      {
        id: ids.commentId,
        issue_key: ids.issueKey,
        artifact_id: null,
        author: session,
        ...textWithTree("body", "project-comment-body"),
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
        created_at: COMMENT_CREATED,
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

/** What a reference to `CORE-2` shows: its spec and its Diagram. */
export const projectReferencesRelatedSummary = defineGetEntry(projectReferencesState, {
  id: "project-references-related-summary",
  answer: (ids) =>
    issueReferenceSummary({
      key: ids.relatedKey,
      title: "Referenced artifact",
      documents: [
        {
          id: ids.relatedSpecId,
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          latest_version: 1,
          primary: true,
        },
        {
          id: ids.diagramId,
          slug: "diagram",
          name: "Diagram",
          kind: "doc",
          latest_version: 1,
          primary: false,
        },
      ],
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/documents" },
  ],
  path: (ids) => `/api/v1/issues/${ids.relatedKey}/summary`,
});

export const projectReferencesNotes = defineGetEntry(projectReferencesState, {
  id: "project-references-notes",
  answer: (ids) => artifact(notes(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/name" },
    { kind: "value", pointer: "/issue_key" },
  ],
  minted: DOCUMENT_MINTED(""),
  path: (ids) => `/api/v1/artifacts/${ids.notesId}`,
});

export const projectReferencesNotesBySlug = defineGetEntry(projectReferencesState, {
  id: "project-references-notes-by-slug",
  answer: (ids) => projectArtifact(notes(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/name" },
  ],
  minted: DOCUMENT_MINTED(""),
  path: "/api/v1/projects/CORE/artifacts/design-notes",
});

export const projectReferencesNotesSummary = defineGetEntry(projectReferencesState, {
  id: "project-references-notes-summary",
  answer: (ids) => projectArtifactSummary({ id: ids.notesId }),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/name" },
  ],
  path: "/api/v1/projects/CORE/artifacts/design-notes/summary",
});

export const projectReferencesNotesBlocks = defineGetEntry(projectReferencesState, {
  id: "project-references-notes-blocks",
  answer: (ids) =>
    artifactBlocks([
      {
        id: ids.notesBlockId,
        type: "paragraph",
        from: 0,
        to: 38,
        token: "sha256:3025df2f90255e2ac7526ee1aa2035f7f8dd1c211fa1285d80ef7c82cc1dbedb",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/type" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.notesId}/blocks`,
});

export const projectReferencesNotesText = defineGetEntry(projectReferencesState, {
  id: "project-references-notes-text",
  answer: (ids) =>
    artifactText({
      ...textWithTree("markdown", "project-notes-text", { relatedKey: ids.relatedKey }),
      token: "sha256:5720d2842fe3f203f42678ec899ccc8066a7802b3eabb2cb95429edb25916cf3",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.notesId}/text`,
  headers: READS_ASKS,
});

export const projectReferencesNotesAsks = defineGetEntry(projectReferencesState, {
  id: "project-references-notes-asks",
  answer: () => artifactAsks(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.notesId}/asks`,
  query: { state: "all" },
});

export const projectReferencesNotesComments = defineGetEntry(projectReferencesState, {
  id: "project-references-notes-comments",
  answer: () => artifactComments(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.notesId}/comments`,
});

export const projectReferencesNotesSubscribers = defineGetEntry(projectReferencesState, {
  id: "project-references-notes-subscribers",
  answer: () => artifactSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.notesId}/subscribers`,
});

/** Design notes' referrers: the comment's block and the Source doc's block, the comment newest. */
export const projectReferencesNotesReferrers = defineGetEntry(projectReferencesState, {
  id: "project-references-notes-referrers",
  answer: (ids) =>
    references({
      node: {
        kind: "artifact",
        id: ids.notesId,
        project: "CORE",
        ref: "dispatch://CORE/artifact/design-notes",
        made_by: [alice],
        made_at: NOTES_CREATED,
        changed_by: [alice],
        changed_at: NOTES_VERSION,
        parent: null,
        parent_version: null,
      },
      edges: [
        {
          kind: "mentions",
          direction: "in",
          node: {
            kind: "block",
            id: `comment/${ids.commentId}#b1`,
            block_id: "b1",
            issue_key: ids.issueKey,
            project: "CORE",
            ref: `dispatch://${ids.issueKey}/comment/${ids.commentId}#b-b1`,
            changed_version: 1,
            made_by: [session],
            made_at: COMMENT_CREATED,
            changed_by: [session],
            changed_at: COMMENT_CREATED,
            parent: {
              kind: "comment",
              id: ids.commentId,
              ref: `dispatch://${ids.issueKey}/comment/${ids.commentId}`,
            },
            parent_version: 1,
          },
          excerpt: { block_id: "b1", ...textWithTree("text", "project-comment-body") },
          created_at: COMMENT_CREATED,
          source_seq: 7,
        },
        {
          kind: "mentions",
          direction: "in",
          node: {
            kind: "block",
            id: `${ids.issueKey}/source-doc#${ids.sourceBlockId}`,
            block_id: ids.sourceBlockId,
            issue_key: ids.issueKey,
            project: "CORE",
            ref: `dispatch://${ids.issueKey}/artifact/source-doc#b-${ids.sourceBlockId}`,
            document: `dispatch://${ids.issueKey}/artifact/source-doc`,
            changed_version: 1,
            made_by: [alice],
            made_at: SOURCE_DOC_VERSION,
            changed_by: [alice],
            changed_at: SOURCE_DOC_VERSION,
            parent: {
              kind: "artifact",
              id: ids.sourceDocId,
              ref: `dispatch://${ids.issueKey}/artifact/source-doc`,
            },
            parent_version: 1,
          },
          excerpt: {
            block_id: ids.sourceBlockId,
            ...textWithTree("text", "project-source-excerpt"),
          },
          created_at: SOURCE_DOC_VERSION,
          source_seq: 4,
        },
      ],
    }),
  compare: [
    { kind: "value", pointer: "/node/id" },
    { kind: "length", pointer: "/edges" },
    { kind: "value", pointer: "/edges/0/node/ref" },
    { kind: "value", pointer: "/edges/0/node/parent" },
    { kind: "value", pointer: "/edges/0/excerpt/text_tree" },
    { kind: "value", pointer: "/edges/1/node/ref" },
    { kind: "value", pointer: "/edges/1/node/parent" },
    { kind: "value", pointer: "/edges/1/excerpt/text_tree" },
  ],
  minted: [
    "/node/made_at",
    "/node/changed_at",
    "/edges/0/node/made_at",
    "/edges/0/node/changed_at",
    "/edges/0/created_at",
    "/edges/0/source_seq",
    "/edges/1/node/made_at",
    "/edges/1/node/changed_at",
    "/edges/1/created_at",
    "/edges/1/source_seq",
  ],
  path: "/api/v1/references",
  query: { to: "dispatch://CORE/artifact/design-notes" },
});

export const projectInventory: readonly InventoryEntry[] = [
  projectPhoneIssues,
  projectPhoneDocuments,
  projectPhoneProjectAsksWaitingCount,
  projectFilterIssues,
  projectFilterProjectAsksWaitingCount,
  projectLongTitleIssues,
  projectLongTitleProjectAsksWaitingCount,
  projectBandsIssues,
  projectBandsOpenIssues,
  projectBandsProjectAsksWaitingCount,
  projectReferencesIssue,
  projectReferencesIssueArtifacts,
  projectReferencesIssueReferences,
  projectReferencesIssueComments,
  projectReferencesRelatedSummary,
  projectReferencesNotes,
  projectReferencesNotesBySlug,
  projectReferencesNotesSummary,
  projectReferencesNotesBlocks,
  projectReferencesNotesText,
  projectReferencesNotesAsks,
  projectReferencesNotesComments,
  projectReferencesNotesSubscribers,
  projectReferencesNotesReferrers,
];
