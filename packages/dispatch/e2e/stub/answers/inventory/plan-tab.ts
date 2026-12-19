/** Inventory entries for `e2e/plan-tab.stub.e2e.ts`: an issue's Plan tab, which draws each task of
 *  the issue's plan with the requirements it serves and the tasks it needs, and the plan review's
 *  approval, in the plan-tab state (`states/plan-tab.ts`).
 *
 *  The tasks come from the plan's blocks and its text; each pointer a task draws is resolved by a
 *  read of the reference graph `to` that block, whose node and excerpt texts are `texts.json`'s
 *  in the latest mode `api/display_trees.go` reads a document's block in. Those texts and the
 *  plan's markdown name the issue's key as written, `PLN-1`, which every state of this family
 *  makes: a placeholder token in a task's `serves` or `needs` pointer is no block address, so the
 *  server's reader would read that task as paragraphs and its tree would not be the server's. The
 *  project is `PLN`, so the reads of an issue's page that other families answer for `CORE-1` are
 *  this family's own here; the shell's reads are the smoke family's. */
import { artifact, artifactBlocks, artifactText } from "../builders/artifacts";
import { issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { issueDetail, issueReferenceSummary, issueSubscribers } from "../builders/issues";
import { architectureSources, projects } from "../builders/projects";
import { references } from "../builders/references";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { PLAN_TAB_TITLE, planTabState } from "../states/plan-tab";
import { type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

const ISSUE_CREATED = "2026-12-04T18:09:13.051173Z";
const PLAN_CREATED = "2026-12-04T18:09:13.064166Z";
const alice = { kind: "user", id: "alice", proven: true } as const;

/** The spec, which marks the two requirements, as the issue's `artifacts` read it. */
function spec(ids: IdMap) {
  return artifact({
    id: ids.specId,
    issue_key: ids.issueKey,
    project: "PLN",
    ref_key: `${ids.issueKey}/spec`,
    created_by: alice,
    created_at: "2026-12-04T18:09:13.0517Z",
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: ISSUE_CREATED,
        size: 131,
      },
    ],
  }).body;
}

/** The plan, approved at its first version by the plan review. */
function plan(ids: IdMap) {
  return artifact({
    id: ids.planId,
    issue_key: ids.issueKey,
    project: "PLN",
    ref_key: `${ids.issueKey}/plan-md`,
    slug: "plan-md",
    name: "plan.md",
    primary: false,
    role: "plan",
    created_by: alice,
    created_at: "2026-12-04T18:09:13.06474Z",
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: PLAN_CREATED,
        size: 217,
      },
    ],
    approval: {
      state: "approved",
      latest_version: 1,
      carries_version: null,
      version: 1,
      by: { kind: "session", id: "e2e-seed" },
      at: "2026-12-04T18:09:13.075824Z",
      seq: 3,
      content_sha256: "55ebd383f4fd7e2b2cac0b1662855f252f54aef6e3c65d3fd2b097c60c6fcc3f",
      content_sha256_source: "insert",
      kind: "plan_review",
    },
  }).body;
}

/** One block of the reference graph: a requirement of the spec or a task of the plan. */
function graphBlock(ids: IdMap, blockId: string, inPlan: boolean) {
  const document = inPlan
    ? { id: ids.planId, ref: `dispatch://${ids.issueKey}/artifact/plan-md`, slug: "plan-md" }
    : { id: ids.specId, ref: `dispatch://${ids.issueKey}/spec`, slug: "spec" };
  const madeAt = inPlan ? PLAN_CREATED : ISSUE_CREATED;
  return {
    kind: "block" as const,
    id: `${ids.issueKey}/${document.slug}#${blockId}`,
    block_id: blockId,
    issue_key: ids.issueKey,
    project: "PLN",
    ref: `${document.ref}#b-${blockId}`,
    document: document.ref,
    changed_version: 1,
    made_by: [alice],
    made_at: madeAt,
    changed_by: [alice],
    changed_at: madeAt,
    parent: { kind: "artifact" as const, id: document.id, ref: document.ref },
    parent_version: 1,
  };
}

/** The read of the reference graph `to` one block: the block with its text, and the task citing
 *  it, if one does, with that task's excerpt. */
function blockReferences(
  ids: IdMap,
  target: { readonly id: string; readonly inPlan: boolean; readonly text: StubTreeName },
  citing?: { readonly kind: "serves" | "needs"; readonly id: string; readonly text: StubTreeName }
) {
  return references({
    node: { ...graphBlock(ids, target.id, target.inPlan), ...textWithTree("text", target.text) },
    edges:
      citing === undefined
        ? []
        : [
            {
              kind: citing.kind,
              direction: "in",
              node: graphBlock(ids, citing.id, true),
              excerpt: { block_id: citing.id, ...textWithTree("text", citing.text) },
              created_at: PLAN_CREATED,
              source_seq: 3,
            },
          ],
  });
}

const REFERENCES_COMPARE = [
  { kind: "value", pointer: "/node/id" },
  { kind: "value", pointer: "/node/block_id" },
  { kind: "value", pointer: "/node/text" },
  { kind: "value", pointer: "/node/text_tree" },
] as const;

const CITED_COMPARE = [
  ...REFERENCES_COMPARE,
  { kind: "length", pointer: "/edges" },
  { kind: "value", pointer: "/edges/0/kind" },
  { kind: "value", pointer: "/edges/0/node/block_id" },
  { kind: "value", pointer: "/edges/0/excerpt/text" },
  { kind: "value", pointer: "/edges/0/excerpt/text_tree" },
] as const;

export const planTabProjects = defineGetEntry(planTabState, {
  id: "plan-tab-projects",
  answer: () =>
    projects([
      {
        key: "PLN",
        name: "Planning",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-12-04T18:09:13.048351Z",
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

export const planTabArchitectureSources = defineGetEntry(planTabState, {
  id: "plan-tab-architecture-sources",
  answer: () => architectureSources(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/projects/PLN/architecture-sources",
});

/** The issue, whose `plan_artifact_id` names the plan the tab draws. */
export const planTabIssue = defineGetEntry(planTabState, {
  id: "plan-tab-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      project: "PLN",
      title: PLAN_TAB_TITLE,
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: "2026-12-04T18:09:13.075824Z",
      primary_artifact_id: ids.specId,
      plan_artifact_id: ids.planId,
      last_seq: 3,
      artifacts: [spec(ids), plan(ids)],
      referenced_by_count: 3,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/plan_artifact_id" },
    { kind: "length", pointer: "/artifacts" },
    { kind: "value", pointer: "/artifacts/1/id" },
    { kind: "value", pointer: "/artifacts/1/slug" },
    { kind: "value", pointer: "/artifacts/1/approval/state" },
    { kind: "value", pointer: "/artifacts/1/approval/kind" },
  ],
  minted: ["/created_at", "/updated_at", "/artifacts/1/approval/at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

export const planTabIssueAsks = defineGetEntry(planTabState, {
  id: "plan-tab-issue-asks",
  answer: () => issueAsks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/PLN-1/asks",
  query: { state: "all" },
});

export const planTabIssueComments = defineGetEntry(planTabState, {
  id: "plan-tab-issue-comments",
  answer: () => issueComments([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/PLN-1/comments",
});

export const planTabIssueSubscribers = defineGetEntry(planTabState, {
  id: "plan-tab-issue-subscribers",
  answer: () => issueSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/PLN-1/subscribers",
});

/** What a reference to the issue shows: its two documents, the spec and the plan. */
export const planTabIssueSummary = defineGetEntry(planTabState, {
  id: "plan-tab-issue-summary",
  answer: (ids) =>
    issueReferenceSummary({
      key: ids.issueKey,
      project: "PLN",
      title: PLAN_TAB_TITLE,
      status: "triage",
      documents: [
        {
          id: ids.specId,
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          latest_version: 1,
          primary: true,
        },
        {
          id: ids.planId,
          slug: "plan-md",
          name: "plan.md",
          kind: "doc",
          latest_version: 1,
          primary: false,
        },
      ],
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "length", pointer: "/documents" },
    { kind: "value", pointer: "/documents/0/id" },
    { kind: "value", pointer: "/documents/1/id" },
    { kind: "value", pointer: "/documents/1/slug" },
  ],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/summary`,
});

/** The plan, whose approval the tab's chip names. */
export const planTabPlan = defineGetEntry(planTabState, {
  id: "plan-tab-plan",
  answer: (ids) => artifact(plan(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/slug" },
    { kind: "value", pointer: "/role" },
    { kind: "value", pointer: "/versions/0/number" },
    { kind: "value", pointer: "/approval/state" },
    { kind: "value", pointer: "/approval/version" },
    { kind: "value", pointer: "/approval/kind" },
  ],
  minted: ["/created_at", "/versions/0/created_at", "/approval/at"],
  path: (ids) => `/api/v1/artifacts/${ids.planId}`,
});

/** The plan's blocks: its opening paragraph, and each task with the paragraph inside it and the
 *  pointers it holds. */
export const planTabPlanBlocks = defineGetEntry(planTabState, {
  id: "plan-tab-plan-blocks",
  answer: (ids) =>
    artifactBlocks([
      {
        id: ids.introBlockId,
        type: "paragraph",
        from: 0,
        to: 19,
        token: "sha256:2d787a54b6ff5c65f339438cbd54aeee4e85ad70d3916606ac7e8ae5765116f0",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
      {
        id: "t0",
        type: "plan_task",
        from: 21,
        to: 94,
        token: "sha256:b3a0218a1d60317b879c8d875d91cb544c0f41a3718ae1966c7264aca322d76e",
        references: { comments: 0, asks: 0 },
        attributes: [
          { name: "serves", value: `dispatch://${ids.issueKey}/spec#b-r1`, kind: "block[]" },
        ],
        embedding: "none",
      },
      {
        id: ids.routesBlockId,
        type: "paragraph",
        from: 75,
        to: 90,
        token: "sha256:f9a20e9319a03c65be3a02c37a7d4c978af580481ed36f110e0bb2e991edc8d3",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
      {
        id: "t1",
        type: "plan_task",
        from: 96,
        to: 216,
        token: "sha256:1ba6e1a58f4f9b3d492d7468c3b77d397be963f64450dc5ba0fc0b49b0c41b59",
        references: { comments: 0, asks: 0 },
        attributes: [
          { name: "serves", value: `dispatch://${ids.issueKey}/spec#b-r2`, kind: "block[]" },
          {
            name: "needs",
            value: `dispatch://${ids.issueKey}/artifact/plan-md#b-t0`,
            kind: "block[]",
          },
        ],
        embedding: "none",
      },
      {
        id: ids.panelBlockId,
        type: "paragraph",
        from: 197,
        to: 212,
        token: "sha256:feb2696d607847e01fb5003c8a23decc849e677505efa9de504768df0fa52772",
        references: { comments: 0, asks: 0 },
        embedding: "none",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/1/id" },
    { kind: "value", pointer: "/1/type" },
    { kind: "value", pointer: "/1/attributes" },
    { kind: "value", pointer: "/2/id" },
    { kind: "value", pointer: "/3/id" },
    { kind: "value", pointer: "/3/type" },
    { kind: "value", pointer: "/3/attributes" },
    { kind: "value", pointer: "/4/id" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.planId}/blocks`,
});

export const planTabPlanText = defineGetEntry(planTabState, {
  id: "plan-tab-plan-text",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "plan-tab-plan"),
      token: "sha256:903d51eb8bca0607d2c2cc3b699fb09bf0dcbfd6767f5d8c90cabf1bce3b81da",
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

/** The first task, which the second needs: the title of the second task's `needs` row. */
export const planTabRoutesReferences = defineGetEntry(planTabState, {
  id: "plan-tab-routes-references",
  answer: (ids) =>
    blockReferences(
      ids,
      { id: "t0", inPlan: true, text: "plan-tab-task-routes" },
      { kind: "needs", id: "t1", text: "plan-tab-task-panel" }
    ),
  compare: CITED_COMPARE,
  minted: ["/node/made_at", "/node/changed_at", "/edges/0/created_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: `dispatch://${ids.issueKey}/artifact/plan-md#b-t0` }),
});

/** The second task, which nothing cites: its own block title. */
export const planTabPanelReferences = defineGetEntry(planTabState, {
  id: "plan-tab-panel-references",
  answer: (ids) => blockReferences(ids, { id: "t1", inPlan: true, text: "plan-tab-task-panel" }),
  compare: [...REFERENCES_COMPARE, { kind: "length", pointer: "/edges" }],
  minted: ["/node/made_at", "/node/changed_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: `dispatch://${ids.issueKey}/artifact/plan-md#b-t1` }),
});

/** The requirement the first task serves: the title of its `serves` link. */
export const planTabTabRequirementReferences = defineGetEntry(planTabState, {
  id: "plan-tab-tab-requirement-references",
  answer: (ids) =>
    blockReferences(
      ids,
      { id: "r1", inPlan: false, text: "plan-tab-requirement-tab" },
      { kind: "serves", id: "t0", text: "plan-tab-task-routes" }
    ),
  compare: CITED_COMPARE,
  minted: ["/node/made_at", "/node/changed_at", "/edges/0/created_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: `dispatch://${ids.issueKey}/spec#b-r1` }),
});

/** The requirement the second task serves: the title of its `serves` link. */
export const planTabApprovalRequirementReferences = defineGetEntry(planTabState, {
  id: "plan-tab-approval-requirement-references",
  answer: (ids) =>
    blockReferences(
      ids,
      { id: "r2", inPlan: false, text: "plan-tab-requirement-approval" },
      { kind: "serves", id: "t1", text: "plan-tab-task-panel" }
    ),
  compare: CITED_COMPARE,
  minted: ["/node/made_at", "/node/changed_at", "/edges/0/created_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: `dispatch://${ids.issueKey}/spec#b-r2` }),
});

export const planTabInventory: readonly InventoryEntry[] = [
  planTabProjects,
  planTabArchitectureSources,
  planTabIssue,
  planTabIssueAsks,
  planTabIssueComments,
  planTabIssueSubscribers,
  planTabIssueSummary,
  planTabPlan,
  planTabPlanBlocks,
  planTabPlanText,
  planTabRoutesReferences,
  planTabPanelReferences,
  planTabTabRequirementReferences,
  planTabApprovalRequirementReferences,
];
