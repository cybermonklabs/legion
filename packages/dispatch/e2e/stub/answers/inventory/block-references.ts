/** Inventory entries for `e2e/block-references.stub.e2e.ts`: what the Referenced by panel draws
 *  from the reference graph, for each of its three rows and states
 *  (`states/block-references.ts`).
 *
 *  A text that holds a block's or an issue's address names it with a placeholder token in
 *  `texts.json` (`block-address-excerpt`, `block-references-first`, `block-references-second`,
 *  `block-references-comment-body`), and each builder fills it from the id map, so the browser
 *  reads the fixed ids and the value test the ids its state made. The shell's reads, the project
 *  list and the empty lists of `CORE-1` are the entries of other families that name no id of a
 *  state (`rows/block-references.ts`). */
import {
  artifact,
  artifactBlocks,
  artifactText,
  meDocumentRead,
  putMeDocumentRead,
} from "../builders/artifacts";
import { issueComments } from "../builders/comments";
import { issueCoverage, issueDetail, issueReferenceSummary } from "../builders/issues";
import { references } from "../builders/references";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import {
  blockReferencesCommentState,
  blockReferencesState,
  blockReferencesTwiceState,
} from "../states/block-references";
import { textWithTree } from "../trees";
import { defineHttpEntry, type InventoryEntry } from "../types";

const alice = { kind: "user", id: "alice", proven: true } as const;

/** A document of an issue as `GET /api/v1/artifacts/{id}` and the issue's `artifacts` read it, at
 *  its first version. */
function document(def: {
  readonly id: string;
  readonly issueKey: string;
  readonly slug: "spec" | "plan-md" | "decisions-md";
  readonly createdAt: string;
  readonly versionCreatedAt: string;
  readonly size: number;
}) {
  const named = {
    spec: { name: "spec.md", primary: true },
    "plan-md": { name: "plan.md", primary: false, role: "plan" as const },
    "decisions-md": { name: "decisions.md", primary: false, role: "decisions" as const },
  }[def.slug];
  return artifact({
    id: def.id,
    issue_key: def.issueKey,
    ref_key: `${def.issueKey}/${def.slug}`,
    slug: def.slug,
    ...named,
    created_by: alice,
    created_at: def.createdAt,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: def.versionCreatedAt,
        size: def.size,
      },
    ],
  }).body;
}

/** A document's address in the reference graph: an issue's spec is `<key>/spec`, every other
 *  document `<key>/artifact/<slug>`. */
function documentRef(issueKey: string, slug: string): string {
  return slug === "spec"
    ? `dispatch://${issueKey}/spec`
    : `dispatch://${issueKey}/artifact/${slug}`;
}

/** The graph's node of a whole document. */
function documentNode(def: {
  readonly id: string;
  readonly issueKey: string;
  readonly slug: string;
  readonly madeAt: string;
  readonly changedAt: string;
}) {
  return {
    kind: "artifact" as const,
    id: def.id,
    issue_key: def.issueKey,
    project: "CORE",
    ref: documentRef(def.issueKey, def.slug),
    made_by: [alice],
    made_at: def.madeAt,
    changed_by: [alice],
    changed_at: def.changedAt,
    parent: { kind: "issue" as const, id: def.issueKey, ref: `dispatch://${def.issueKey}` },
    parent_version: null,
  };
}

/** The graph's node of one block of a document, at the document's first version. `fragment` is
 *  the block id as an address writes it (`encodeBlockId`: `_` as %5F). */
function blockNode(def: {
  readonly issueKey: string;
  readonly documentId: string;
  readonly slug: string;
  readonly blockId: string;
  readonly fragment?: string;
  readonly at: string;
}) {
  const ref = documentRef(def.issueKey, def.slug);
  return {
    kind: "block" as const,
    id: `${def.issueKey}/${def.slug}#${def.blockId}`,
    block_id: def.blockId,
    issue_key: def.issueKey,
    project: "CORE",
    ref: `${ref}#b-${def.fragment ?? def.blockId}`,
    document: ref,
    changed_version: 1,
    made_by: [alice],
    made_at: def.at,
    changed_by: [alice],
    changed_at: def.at,
    parent: { kind: "artifact" as const, id: def.documentId, ref },
    parent_version: 1,
  };
}

// --- A block of another document citing a block (`block-references`) ---

const CITED_ISSUE_CREATED = "2026-12-04T17:56:20.095593Z";
const CITED_PLAN_VERSION = "2026-12-04T17:56:20.12527Z";
const CITED_DECISIONS_VERSION = "2026-12-04T17:56:20.150887Z";

type CitedIds = Parameters<typeof blockReferencesState.scene>[0];

/** The decisions paragraph citing the plan's block, as an edge into the plan or its block. */
function citingEdge(ids: CitedIds) {
  return {
    kind: "mentions" as const,
    direction: "in" as const,
    node: blockNode({
      issueKey: ids.issueKey,
      documentId: ids.decisionsId,
      slug: "decisions-md",
      blockId: ids.citingBlockId,
      at: CITED_DECISIONS_VERSION,
    }),
    excerpt: {
      block_id: ids.citingBlockId,
      ...textWithTree("text", "block-address-excerpt", {
        issueKey: ids.issueKey,
        blockId: ids.citedBlockId,
      }),
    },
    created_at: CITED_DECISIONS_VERSION,
    source_seq: 4,
  };
}

const citedPlan = (ids: CitedIds) =>
  document({
    id: ids.planId,
    issueKey: ids.issueKey,
    slug: "plan-md",
    createdAt: "2026-12-04T17:56:20.126509Z",
    versionCreatedAt: CITED_PLAN_VERSION,
    size: 36,
  });

export const blockReferencesIssue = defineGetEntry(blockReferencesState, {
  id: "block-references-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Block references",
      assignee: "alice",
      created_by: alice,
      created_at: CITED_ISSUE_CREATED,
      updated_at: CITED_DECISIONS_VERSION,
      primary_artifact_id: ids.specId,
      plan_artifact_id: ids.planId,
      decisions_artifact_id: ids.decisionsId,
      last_seq: 3,
      artifacts: [
        document({
          id: ids.specId,
          issueKey: ids.issueKey,
          slug: "spec",
          createdAt: "2026-12-04T17:56:20.096339Z",
          versionCreatedAt: CITED_ISSUE_CREATED,
          size: 0,
        }),
        citedPlan(ids),
        document({
          id: ids.decisionsId,
          issueKey: ids.issueKey,
          slug: "decisions-md",
          createdAt: "2026-12-04T17:56:20.151692Z",
          versionCreatedAt: CITED_DECISIONS_VERSION,
          size: 100,
        }),
      ],
      referenced_by_count: 3,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/plan_artifact_id" },
    { kind: "value", pointer: "/decisions_artifact_id" },
    { kind: "length", pointer: "/artifacts" },
    { kind: "value", pointer: "/artifacts/1/id" },
    { kind: "value", pointer: "/artifacts/1/slug" },
    { kind: "value", pointer: "/artifacts/2/id" },
    { kind: "value", pointer: "/artifacts/2/slug" },
  ],
  minted: ["/created_at", "/updated_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const blockReferencesPlan = defineGetEntry(blockReferencesState, {
  id: "block-references-plan",
  answer: (ids) => artifact(citedPlan(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/versions/0/number" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.planId}`,
});

export const blockReferencesPlanBlocks = defineGetEntry(blockReferencesState, {
  id: "block-references-plan-blocks",
  answer: (ids) =>
    artifactBlocks([
      {
        id: ids.introBlockId,
        type: "paragraph",
        from: 0,
        to: 6,
        token: "sha256:3391adb44316a7c29f42e2bf0f7ed8cae27dd5536dbb54f33f8b4e523c5f8d5d",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
      {
        id: ids.citedBlockId,
        type: "paragraph",
        from: 8,
        to: 35,
        token: "sha256:8b30f0c2cd62b4ea55249966e947fcadb52c5b79afa1e777a2422e17106b94e9",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/1/type" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.planId}/blocks`,
});

export const blockReferencesPlanText = defineGetEntry(blockReferencesState, {
  id: "block-references-plan-text",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "block-references-plan"),
      token: "sha256:a3419fb4702d38fba1f05d22265dee742fbb6a09e73c495e729643850c771bbb",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.planId}/text`,
  headers: READS_ASKS,
});

/** What references the plan: the decisions paragraph citing its block, the row the panel draws. */
export const blockReferencesPlanReferences = defineGetEntry(blockReferencesState, {
  id: "block-references-plan-references",
  answer: (ids) =>
    references({
      node: documentNode({
        id: ids.planId,
        issueKey: ids.issueKey,
        slug: "plan-md",
        madeAt: "2026-12-04T17:56:20.126509Z",
        changedAt: CITED_PLAN_VERSION,
      }),
      edges: [
        {
          ...citingEdge(ids),
          block: blockNode({
            issueKey: ids.issueKey,
            documentId: ids.planId,
            slug: "plan-md",
            blockId: ids.citedBlockId,
            at: CITED_PLAN_VERSION,
          }),
        },
      ],
    }),
  compare: [
    { kind: "value", pointer: "/node/ref" },
    { kind: "length", pointer: "/edges" },
    { kind: "value", pointer: "/edges/0/kind" },
    { kind: "value", pointer: "/edges/0/node/ref" },
    { kind: "value", pointer: "/edges/0/node/document" },
    { kind: "value", pointer: "/edges/0/block/block_id" },
    { kind: "value", pointer: "/edges/0/excerpt/text" },
    { kind: "value", pointer: "/edges/0/excerpt/text_tree" },
  ],
  minted: ["/node/made_at", "/edges/0/created_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: `dispatch://${ids.issueKey}/artifact/plan-md` }),
});

/** What references the cited block: the same paragraph, under the block's own text. */
export const blockReferencesCitedReferences = defineGetEntry(blockReferencesState, {
  id: "block-references-cited-references",
  answer: (ids) =>
    references({
      node: {
        ...blockNode({
          issueKey: ids.issueKey,
          documentId: ids.planId,
          slug: "plan-md",
          blockId: ids.citedBlockId,
          at: CITED_PLAN_VERSION,
        }),
        ...textWithTree("text", "block-address-node"),
      },
      edges: [citingEdge(ids)],
    }),
  compare: [
    { kind: "value", pointer: "/node/ref" },
    { kind: "value", pointer: "/node/text" },
    { kind: "value", pointer: "/node/text_tree" },
    { kind: "length", pointer: "/edges" },
    { kind: "value", pointer: "/edges/0/kind" },
    { kind: "value", pointer: "/edges/0/node/ref" },
    { kind: "value", pointer: "/edges/0/excerpt/text" },
    { kind: "value", pointer: "/edges/0/excerpt/text_tree" },
  ],
  minted: ["/node/made_at", "/edges/0/created_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: `dispatch://${ids.issueKey}/artifact/plan-md#b-${ids.citedBlockId}` }),
});

// --- Two paragraphs of one spec citing an issue (`block-references-cited-twice`) ---

const TARGET_CREATED = "2026-12-04T17:56:20.847583Z";
const TARGET_SPEC_CREATED = "2026-12-04T17:56:20.848038Z";
const SOURCE_SPEC_VERSION = "2026-12-04T17:56:20.867569Z";

const targetSpec = (ids: Parameters<typeof blockReferencesTwiceState.scene>[0]) =>
  document({
    id: ids.targetSpecId,
    issueKey: ids.targetKey,
    slug: "spec",
    createdAt: TARGET_SPEC_CREATED,
    versionCreatedAt: TARGET_CREATED,
    size: 0,
  });

export const blockReferencesTwiceIssue = defineGetEntry(blockReferencesTwiceState, {
  id: "block-references-twice-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.targetKey,
      title: "Cited twice",
      assignee: "alice",
      created_by: alice,
      created_at: TARGET_CREATED,
      updated_at: TARGET_CREATED,
      primary_artifact_id: ids.targetSpecId,
      artifacts: [targetSpec(ids)],
      referenced_by_count: 3,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/referenced_by_count" },
  ],
  minted: ["/created_at", "/updated_at"],
  path: (ids) => `/api/v1/issues/${ids.targetKey}`,
});

export const blockReferencesTwiceIssueCoverage = defineGetEntry(blockReferencesTwiceState, {
  id: "block-references-twice-issue-coverage",
  answer: (ids) => issueCoverage({ issue: ids.targetKey, spec_artifact_id: ids.targetSpecId }),
  compare: [
    { kind: "value", pointer: "/issue" },
    { kind: "value", pointer: "/spec_artifact_id" },
    { kind: "value", pointer: "/gaps" },
  ],
  path: (ids) => `/api/v1/issues/${ids.targetKey}/coverage`,
});

/** What a reference to the target shows, which each citing paragraph's reference draws. */
export const blockReferencesTwiceIssueSummary = defineGetEntry(blockReferencesTwiceState, {
  id: "block-references-twice-issue-summary",
  answer: (ids) =>
    issueReferenceSummary({
      key: ids.targetKey,
      title: "Cited twice",
      documents: [
        {
          id: ids.targetSpecId,
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          latest_version: 1,
          primary: true,
        },
      ],
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "length", pointer: "/documents" },
    { kind: "value", pointer: "/documents/0/id" },
  ],
  path: (ids) => `/api/v1/issues/${ids.targetKey}/summary`,
});

export const blockReferencesTwiceSpec = defineGetEntry(blockReferencesTwiceState, {
  id: "block-references-twice-spec",
  answer: (ids) => artifact(targetSpec(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/primary" },
    { kind: "value", pointer: "/versions/0/number" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.targetSpecId}`,
});

export const blockReferencesTwiceSpecBlocks = defineGetEntry(blockReferencesTwiceState, {
  id: "block-references-twice-spec-blocks",
  answer: () => artifactBlocks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.targetSpecId}/blocks`,
});

export const blockReferencesTwiceSpecText = defineGetEntry(blockReferencesTwiceState, {
  id: "block-references-twice-spec-text",
  answer: () => artifactText({ unsettled: false, version: 1 }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.targetSpecId}/text`,
  headers: READS_ASKS,
});

/** The reader's read of the target's spec before the page marks it: no version read. */
export const blockReferencesTwiceDocumentRead = defineGetEntry(blockReferencesTwiceState, {
  id: "block-references-twice-document-read",
  answer: (ids) => meDocumentRead({ artifact_id: ids.targetSpecId, version: null, read_at: null }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/read_at" },
  ],
  path: (ids) => `/api/v1/me/documents/${ids.targetSpecId}/read`,
});

/** The target's spec read mark, which the Spec tab sends once the reader's stored version is not
 *  the one it shows. */
export const blockReferencesTwiceDocumentReadMark = defineHttpEntry(blockReferencesTwiceState, {
  id: "block-references-twice-document-read-mark",
  answer: (ids) =>
    putMeDocumentRead({
      artifact_id: ids.targetSpecId,
      version: 1,
      read_at: "2026-12-04T17:56:21.381408Z",
    }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/read_at"],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/documents/${ids.targetSpecId}/read`,
    body: { version: 1 },
    principal: { kind: "user", login: "alice" },
  }),
});

/** What references the target: each paragraph of the source's spec citing it, then its own spec
 *  attached to it. The server orders edges of one time by the citing node, so the two paragraphs
 *  stand in the order of their block ids, which the builder takes from the id map. */
export const blockReferencesTwiceIssueReferences = defineGetEntry(blockReferencesTwiceState, {
  id: "block-references-twice-issue-references",
  answer: (ids) => {
    const tokens = { targetKey: ids.targetKey };
    const mention = (
      blockId: string,
      text: "block-references-first" | "block-references-second"
    ) => ({
      kind: "mentions" as const,
      direction: "in" as const,
      node: blockNode({
        issueKey: ids.sourceKey,
        documentId: ids.sourceSpecId,
        slug: "spec",
        blockId,
        at: SOURCE_SPEC_VERSION,
      }),
      excerpt: { block_id: blockId, ...textWithTree("text", text, tokens) },
      created_at: SOURCE_SPEC_VERSION,
      source_seq: 3,
    });
    const first = mention(ids.firstBlockId, "block-references-first");
    const second = mention(ids.secondBlockId, "block-references-second");
    const [early, late] = first.node.id < second.node.id ? [first, second] : [second, first];
    return references({
      node: {
        kind: "issue",
        id: ids.targetKey,
        issue_key: ids.targetKey,
        project: "CORE",
        ref: `dispatch://${ids.targetKey}`,
        made_by: [alice],
        made_at: TARGET_CREATED,
        changed_by: [alice],
        changed_at: TARGET_CREATED,
        parent: null,
        parent_version: null,
      },
      edges: [
        early,
        late,
        {
          kind: "attached_to",
          direction: "in",
          node: documentNode({
            id: ids.targetSpecId,
            issueKey: ids.targetKey,
            slug: "spec",
            madeAt: TARGET_SPEC_CREATED,
            changedAt: TARGET_CREATED,
          }),
          excerpt: textWithTree("text", "block-references-spec-name"),
          created_at: TARGET_SPEC_CREATED,
          source_seq: null,
        },
      ],
    });
  },
  compare: [
    { kind: "value", pointer: "/node/ref" },
    { kind: "length", pointer: "/edges" },
    { kind: "value", pointer: "/edges/0/kind" },
    { kind: "value", pointer: "/edges/0/node/ref" },
    { kind: "value", pointer: "/edges/0/excerpt/text" },
    { kind: "value", pointer: "/edges/0/excerpt/text_tree" },
    { kind: "value", pointer: "/edges/1/kind" },
    { kind: "value", pointer: "/edges/1/node/ref" },
    { kind: "value", pointer: "/edges/1/excerpt/text" },
    { kind: "value", pointer: "/edges/1/excerpt/text_tree" },
    { kind: "value", pointer: "/edges/2/kind" },
    { kind: "value", pointer: "/edges/2/node/ref" },
    { kind: "value", pointer: "/edges/2/excerpt/text_tree" },
  ],
  minted: ["/node/made_at", "/edges/0/created_at", "/edges/1/created_at", "/edges/2/created_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: `dispatch://${ids.targetKey}` }),
});

// --- A comment citing two blocks of the document on screen (`block-references-comment`) ---

const COMMENT_ISSUE_CREATED = "2026-12-04T17:56:21.755973Z";
const COMMENT_PLAN_VERSION = "2026-12-04T17:56:21.775166Z";
const COMMENT_CREATED = "2026-12-04T17:56:21.789095Z";

type CommentIds = Parameters<typeof blockReferencesCommentState.scene>[0];

const commentPlan = (ids: CommentIds) =>
  document({
    id: ids.planId,
    issueKey: ids.issueKey,
    slug: "plan-md",
    createdAt: "2026-12-04T17:56:21.776293Z",
    versionCreatedAt: COMMENT_PLAN_VERSION,
    size: 132,
  });

/** The comment's one block, citing both callouts, as an edge into the plan or one callout. */
function commentEdge(ids: CommentIds) {
  const comment = `dispatch://${ids.issueKey}/comment/${ids.commentId}`;
  return {
    kind: "mentions" as const,
    direction: "in" as const,
    node: {
      kind: "block" as const,
      id: `comment/${ids.commentId}#b1`,
      block_id: "b1",
      issue_key: ids.issueKey,
      project: "CORE",
      ref: `${comment}#b-b1`,
      changed_version: 1,
      made_by: [alice],
      made_at: COMMENT_CREATED,
      changed_by: [alice],
      changed_at: COMMENT_CREATED,
      parent: { kind: "comment" as const, id: ids.commentId, ref: comment },
      parent_version: 1,
    },
    excerpt: {
      block_id: "b1",
      ...textWithTree("text", "block-references-comment-body", { issueKey: ids.issueKey }),
    },
    created_at: COMMENT_CREATED,
    source_seq: 4,
  };
}

/** One callout of the plan, by its id and its address. */
function callout(ids: CommentIds, blockId: "ship_it" | "hold_line") {
  return blockNode({
    issueKey: ids.issueKey,
    documentId: ids.planId,
    slug: "plan-md",
    blockId,
    fragment: blockId.replaceAll("_", "%5F"),
    at: COMMENT_PLAN_VERSION,
  });
}

const CALLOUT_ATTRIBUTES = [
  { name: "kind", value: "note", kind: "enum" },
  { name: "title", value: "", kind: "string" },
];

export const blockReferencesCommentIssue = defineGetEntry(blockReferencesCommentState, {
  id: "block-references-comment-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: "Two blocks cited",
      assignee: "alice",
      created_by: alice,
      created_at: COMMENT_ISSUE_CREATED,
      updated_at: "2026-12-04T17:56:21.788078Z",
      primary_artifact_id: ids.specId,
      plan_artifact_id: ids.planId,
      last_seq: 3,
      comment_count: 1,
      artifacts: [
        document({
          id: ids.specId,
          issueKey: ids.issueKey,
          slug: "spec",
          createdAt: "2026-12-04T17:56:21.756677Z",
          versionCreatedAt: COMMENT_ISSUE_CREATED,
          size: 0,
        }),
        commentPlan(ids),
      ],
      referenced_by_count: 2,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/plan_artifact_id" },
    { kind: "value", pointer: "/comment_count" },
    { kind: "length", pointer: "/artifacts" },
    { kind: "value", pointer: "/artifacts/1/id" },
    { kind: "value", pointer: "/artifacts/1/slug" },
  ],
  minted: ["/created_at", "/updated_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const blockReferencesCommentPlan = defineGetEntry(blockReferencesCommentState, {
  id: "block-references-comment-plan",
  answer: (ids) => artifact(commentPlan(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/versions/0/number" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.planId}`,
});

/** The plan's blocks: each callout under the id its markdown names, with its paragraph. */
export const blockReferencesCommentPlanBlocks = defineGetEntry(blockReferencesCommentState, {
  id: "block-references-comment-plan-blocks",
  answer: (ids) =>
    artifactBlocks([
      {
        id: "ship_it",
        type: "callout",
        from: 0,
        to: 67,
        token: "sha256:c8af994367054a382bbe364d2e523e501d5efc9fcb29c151ceadceb7db3710cd",
        references: { comments: 0, asks: 0 },
        attributes: CALLOUT_ATTRIBUTES,
        embedding: "none",
      },
      {
        id: ids.shipParagraphId,
        type: "paragraph",
        from: 42,
        to: 63,
        token: "sha256:3296ea7b517108e74483cb126c4bdd60baabb86eb06a76eac6997e1d8850fb33",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
      {
        id: "hold_line",
        type: "callout",
        from: 69,
        to: 131,
        token: "sha256:544887df8b71d4f9e14079a25e5647555151a10fbc8c758ebeb7509655f7cbaa",
        references: { comments: 0, asks: 0 },
        attributes: CALLOUT_ATTRIBUTES,
        embedding: "none",
      },
      {
        id: ids.holdParagraphId,
        type: "paragraph",
        from: 113,
        to: 127,
        token: "sha256:731f86dd70227baf1e17c589ac8dfd68105fa5c2c1ba8d41737258d712a0ad25",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/2/id" },
    { kind: "value", pointer: "/2/type" },
    { kind: "value", pointer: "/3/id" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.planId}/blocks`,
});

export const blockReferencesCommentPlanText = defineGetEntry(blockReferencesCommentState, {
  id: "block-references-comment-plan-text",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "block-references-callouts"),
      token: "sha256:c24bfc7121991559c19b83bb0313e421f770b976792c3532ace603381e086814",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.planId}/text`,
  headers: READS_ASKS,
});

export const blockReferencesCommentIssueComments = defineGetEntry(blockReferencesCommentState, {
  id: "block-references-comment-issue-comments",
  answer: (ids) =>
    issueComments([
      {
        id: ids.commentId,
        issue_key: ids.issueKey,
        artifact_id: null,
        author: alice,
        ...textWithTree("body", "block-references-comment-body", { issueKey: ids.issueKey }),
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

/** What references the plan: the comment's block once for each callout it cites, the hold
 *  callout first, as the server orders edges of one time and one citing node by the cited id. */
export const blockReferencesCommentPlanReferences = defineGetEntry(blockReferencesCommentState, {
  id: "block-references-comment-plan-references",
  answer: (ids) =>
    references({
      node: documentNode({
        id: ids.planId,
        issueKey: ids.issueKey,
        slug: "plan-md",
        madeAt: "2026-12-04T17:56:21.776293Z",
        changedAt: COMMENT_PLAN_VERSION,
      }),
      edges: [
        { ...commentEdge(ids), block: callout(ids, "hold_line") },
        { ...commentEdge(ids), block: callout(ids, "ship_it") },
      ],
    }),
  compare: [
    { kind: "value", pointer: "/node/ref" },
    { kind: "length", pointer: "/edges" },
    { kind: "value", pointer: "/edges/0/node/ref" },
    { kind: "value", pointer: "/edges/0/block/ref" },
    { kind: "value", pointer: "/edges/0/excerpt/text" },
    { kind: "value", pointer: "/edges/0/excerpt/text_tree" },
    { kind: "value", pointer: "/edges/1/node/ref" },
    { kind: "value", pointer: "/edges/1/block/ref" },
    { kind: "value", pointer: "/edges/1/excerpt/text_tree" },
  ],
  minted: ["/node/made_at", "/edges/0/created_at", "/edges/1/created_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: `dispatch://${ids.issueKey}/artifact/plan-md` }),
});

/** What references one callout: the comment's block citing it, under the callout's own text. */
function calloutReferences(
  id: string,
  blockId: "ship_it" | "hold_line",
  text: "block-references-ship-callout" | "block-references-hold-callout"
) {
  return defineGetEntry(blockReferencesCommentState, {
    id,
    answer: (ids) =>
      references({
        node: { ...callout(ids, blockId), ...textWithTree("text", text) },
        edges: [commentEdge(ids)],
      }),
    compare: [
      { kind: "value", pointer: "/node/ref" },
      { kind: "value", pointer: "/node/text" },
      { kind: "value", pointer: "/node/text_tree" },
      { kind: "length", pointer: "/edges" },
      { kind: "value", pointer: "/edges/0/node/ref" },
      { kind: "value", pointer: "/edges/0/excerpt/text" },
      { kind: "value", pointer: "/edges/0/excerpt/text_tree" },
    ],
    minted: ["/node/made_at", "/edges/0/created_at"],
    path: "/api/v1/references",
    query: (ids) => ({
      to: `dispatch://${ids.issueKey}/artifact/plan-md#b-${blockId.replaceAll("_", "%5F")}`,
    }),
  });
}

export const blockReferencesCommentShipReferences = calloutReferences(
  "block-references-comment-ship-references",
  "ship_it",
  "block-references-ship-callout"
);

export const blockReferencesCommentHoldReferences = calloutReferences(
  "block-references-comment-hold-references",
  "hold_line",
  "block-references-hold-callout"
);

export const blockReferencesInventory: readonly InventoryEntry[] = [
  blockReferencesIssue,
  blockReferencesPlan,
  blockReferencesPlanBlocks,
  blockReferencesPlanText,
  blockReferencesPlanReferences,
  blockReferencesCitedReferences,
  blockReferencesTwiceIssue,
  blockReferencesTwiceIssueCoverage,
  blockReferencesTwiceIssueSummary,
  blockReferencesTwiceSpec,
  blockReferencesTwiceSpecBlocks,
  blockReferencesTwiceSpecText,
  blockReferencesTwiceDocumentRead,
  blockReferencesTwiceDocumentReadMark,
  blockReferencesTwiceIssueReferences,
  blockReferencesCommentIssue,
  blockReferencesCommentPlan,
  blockReferencesCommentPlanBlocks,
  blockReferencesCommentPlanText,
  blockReferencesCommentIssueComments,
  blockReferencesCommentPlanReferences,
  blockReferencesCommentShipReferences,
  blockReferencesCommentHoldReferences,
];
