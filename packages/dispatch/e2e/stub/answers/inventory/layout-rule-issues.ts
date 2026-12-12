/** Answers specific to layout-rule's issue tabs. The issue-header family already supplies the
 *  shared issue, asks, checks and reference reads. These entries add the requirements document
 *  and the live documents whose rendered contents the layout readings measure. */
import { childTitle } from "../../../layout-seed-texts";
import { REQUIREMENTS } from "../../../review-seed-texts";
import { artifact, artifactBlocks, artifactText } from "../builders/artifacts";
import { docFrames, UNLISTED_BLOCK_NODE_TYPES } from "../builders/doc";
import { issueDetail } from "../builders/issues";
import { references } from "../builders/references";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { layoutStressState } from "../states/layout-stress";
import { type DisplayTreeNode, displayTree, textWithTree } from "../trees";
import { defineDocEntry, type IdMap, type InventoryEntry } from "../types";
import {
  alice,
  at,
  each,
  FIXED,
  issueDocument,
  layoutStressIssue,
  places,
  trees,
} from "./layout-stress";
import {
  blocksOf,
  layoutStressIssueRequirementR1,
  layoutStressIssueRequirementR2,
  textOf,
} from "./layout-stress-issue-tabs";

const REQUIREMENTS_REF = "dispatch://CORE-1/artifact/requirements-md";
const WRITTEN = at("17:56:29.510309");

const requirementsBlocks = (ids: IdMap) =>
  (
    [
      [
        ids.requirementsCore1Block0,
        "heading",
        0,
        29,
        "2b263d6da8c2dab0c187731aea29434ee8df8cc3522e9175ad5e00d05bcdf9ff",
      ],
      [
        "r1",
        "requirement",
        31,
        120,
        "3b694fb07c44adfe632975aa8dd2d6e217bef830a2e00fb7cedc315fd987086e",
      ],
      [
        ids.requirementsCore1Block2,
        "paragraph",
        51,
        116,
        "d87c069b44bd71f588f44e13afbad5647c1f90d361c1180a5b8895df6ed951fa",
      ],
      [
        "r2",
        "requirement",
        122,
        207,
        "cece33a1249f8e1283c1d9fb2a9513f995b52f86e7eac46fc542801c840862ef",
      ],
      [
        ids.requirementsCore1Block4,
        "paragraph",
        142,
        203,
        "12c0a44ab35375c5678138238cf7c7a9042af3e15df44967b2bf572832c6bd50",
      ],
    ] as const
  ).map(([id, type, from, to, token]) => ({
    id,
    type,
    from,
    to,
    token: `sha256:${token}`,
    references: { comments: 0, asks: 0 },
    embedding: "none" as const,
  }));

const requirementsText = () =>
  artifactText({
    ...textWithTree("markdown", "layout-rule-requirements"),
    token: "sha256:449fb5bd87662daf7fd4d86bd5f000ddfd6146aa7c1e42cbf0f44b754c330110",
    unsettled: false,
    version: 1,
  });

const requirements = defineGetEntry(layoutStressState, {
  id: "layout-rule-requirements",
  answer: (ids) =>
    artifact(
      issueDocument(
        ids.requirementsCore1,
        ids.issue,
        "requirements-md",
        "requirements.md",
        WRITTEN,
        [[WRITTEN, Buffer.byteLength(REQUIREMENTS)]]
      )
    ),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/name" },
    { kind: "value", pointer: "/approval/state" },
    { kind: "length", pointer: "/versions" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.requirementsCore1}`,
});

const requirementsBlockList = defineGetEntry(layoutStressState, {
  id: "layout-rule-requirements-blocks",
  answer: (ids) => artifactBlocks(requirementsBlocks(ids)),
  compare: [
    { kind: "length", pointer: "" },
    ...["id", "type", "from", "to"].flatMap((field) =>
      each(requirementsBlocks(FIXED), `/*/${field}`, "value")
    ),
  ],
  path: (ids) => `/api/v1/artifacts/${ids.requirementsCore1}/blocks`,
});

const requirementsTextEntry = defineGetEntry(layoutStressState, {
  id: "layout-rule-requirements-text",
  answer: requirementsText,
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.requirementsCore1}/text`,
  headers: READS_ASKS,
});

/** The document's incoming edges are the incoming edges of both requirements, newest first.
 *  The requirement a source serves is also present on each document-level edge as `block`. */
const requirementsReferencesAnswer = (ids: IdMap) => {
  const edges = [layoutStressIssueRequirementR1, layoutStressIssueRequirementR2].flatMap(
    (entry) => {
      const body = entry.answer(ids).body;
      const { text: _text, text_tree: _tree, ...block } = body.node;
      return (body.edges ?? []).map((edge) => ({ ...edge, block }));
    }
  );
  edges.sort((a, b) =>
    a.created_at === b.created_at
      ? a.node.id.localeCompare(b.node.id)
      : b.created_at.localeCompare(a.created_at)
  );
  return references({
    node: {
      kind: "artifact",
      id: ids.requirementsCore1,
      issue_key: ids.issue,
      project: ids.project,
      ref: REQUIREMENTS_REF,
      made_by: [alice],
      made_at: WRITTEN,
      changed_by: [alice],
      changed_at: WRITTEN,
      parent: { kind: "issue", id: ids.issue, ref: `dispatch://${ids.issue}` },
      parent_version: null,
    },
    edges,
  });
};

const requirementsReferences = defineGetEntry(layoutStressState, {
  id: "layout-rule-requirements-references",
  answer: requirementsReferencesAnswer,
  compare: [
    { kind: "value", pointer: "/node/id" },
    { kind: "length", pointer: "/edges" },
    ...each(requirementsReferencesAnswer(FIXED).body, "/edges/*/node/id", "value"),
    ...each(requirementsReferencesAnswer(FIXED).body, "/edges/*/block/id", "value"),
    ...trees(requirementsReferencesAnswer(FIXED).body),
  ],
  minted: [
    "/node/made_at",
    "/node/changed_at",
    ...[
      "created_at",
      "source_seq",
      "node/made_at",
      "node/changed_at",
      "block/made_at",
      "block/changed_at",
    ].flatMap((field) => places(requirementsReferencesAnswer(FIXED).body, `/edges/*/${field}`)),
  ],
  path: "/api/v1/references",
  query: { to: REQUIREMENTS_REF },
});

/** The child link can prefetch this detail while the expanded links are measured. Its HAR kept
 *  no body because the next load interrupted the read; the server still holds the seeded child. */
const firstChild = defineGetEntry(layoutStressState, {
  id: "layout-rule-first-child",
  answer: (ids) => {
    const parent = layoutStressIssue.answer(ids).body;
    const child = parent.children?.find((candidate) => candidate.key === ids.childCore6217);
    if (child === undefined) throw new Error("layout-rule: the stress issue has no first child");
    return issueDetail({
      key: child.key,
      title: childTitle(1),
      number: 6217,
      project: ids.project,
      status: "todo",
      parent: ids.issue,
      priority: null,
      resolved_priority: 1,
      priority_from: ids.issue,
      primary_artifact_id: ids.specCore6217,
      external_links: child.external_links,
    });
  },
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/parent" },
    { kind: "value", pointer: "/external_links" },
  ],
  path: (ids) => `/api/v1/issues/${ids.childCore6217}`,
});

/** Only structural sub-block ids differ between the synthesized and server Yjs documents.
 *  Listed block ids, text, marks and every other attribute are compared by value. */
export function structuralIds(node: DisplayTreeNode, path = ""): string[] {
  return [
    ...(UNLISTED_BLOCK_NODE_TYPES[node.type] ? [`${path}/attrs/blockId`] : []),
    ...(node.content ?? []).flatMap((child, index) =>
      structuralIds(child, `${path}/content/${index}`)
    ),
  ];
}

const documents = ["spec", "plan", "verification", "requirements"] as const;
const docEntries = documents.map((name) => {
  const treeName =
    name === "requirements"
      ? "layout-rule-requirements"
      : (`issue-header-layout-${name}-text` as const);
  return defineDocEntry(layoutStressState, {
    id: `layout-rule-${name}-doc`,
    answer: (ids) => {
      const blocks = name === "requirements" ? requirementsBlocks(ids) : blocksOf(ids, name);
      const markdown = name === "requirements" ? REQUIREMENTS : textOf(ids)[name].body.markdown;
      return docFrames({
        artifactId: ids[`${name}Core1`],
        markdown,
        blockIds: blocks.map((block) => block.id),
      });
    },
    compare: [{ kind: "value", pointer: "/content" }],
    minted: structuralIds(displayTree(treeName)),
    request: (ids) => ({
      artifactId: ids[`${name}Core1`],
      principal: { kind: "user", login: "alice" },
    }),
  });
});

export const layoutRuleIssuesInventory: readonly InventoryEntry[] = [
  requirements,
  requirementsBlockList,
  requirementsTextEntry,
  requirementsReferences,
  firstChild,
  ...docEntries,
];
