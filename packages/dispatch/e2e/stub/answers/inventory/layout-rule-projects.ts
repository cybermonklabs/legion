/** The layout sweep's project pages and the new issue page's reads beside the issue tabs': CORE's
 *  architecture, which the project's page, its Architecture tab and the new issue page draw; its
 *  documents and the workspace's runbook, with the runbook's ask and live document; and the
 *  decisions document's blocks and the reference chips the new issue page draws.
 *
 *  The architecture is what the stress layer's source holds (`stressGithub`, the fifteen
 *  components of `COMPONENTS`) and what the issues of CORE say of them: the stress issue names the
 *  first thirteen and its children inherit them, and every other issue names none. The runbook
 *  is the workspace's (`RUNBOOK`, `WORKSPACE_ASKS.document`). A time, a token and a commit are the
 *  fixed run's, `minted`. */
import {
  ARCHITECTURE_REPO,
  COMPONENTS,
  ISSUE_COMPONENTS,
  PULL_TABLE_QUESTION,
  prose,
} from "../../../layout-seed-texts";
import { sessionIds } from "../../../session-ids";
import { RUNBOOK } from "../../../workspace-texts";
import { artifact, artifactBlocks, artifactText } from "../builders/artifacts";
import { askThread } from "../builders/asks";
import { docFrames } from "../builders/doc";
import {
  artifactAsks,
  artifactComments,
  artifactSubscribers,
  projectArtifact,
  projectArtifacts,
} from "../builders/documents";
import { projectArchitecture } from "../builders/projects";
import { references, referenceTargets } from "../builders/references";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { layoutStressState } from "../states/layout-stress";
import { displayText, displayTree, textWithTree } from "../trees";
import { defineDocEntry, type IdMap, type InventoryEntry } from "../types";
import { CORE_OPEN, issueRow } from "./layout-rule-issue-lists";
import { structuralIds } from "./layout-rule-issues";
import {
  alice,
  at,
  each,
  FIXED,
  places,
  sessionAuthor,
  signIn,
  stress,
  stressIssueAnswer,
  trees,
  workspaceSession,
} from "./layout-stress";
import { architectureAnswer } from "./layout-stress-issue";

// --- CORE's architecture --------------------------------------------------------------------

/** CORE's issues as the architecture reads them: every one, in the board's order. */
const coreRows = (ids: IdMap) => [...CORE_OPEN, "CORE-6"].map((key) => issueRow(ids, key));

/** The architecture of CORE: its one source, each component with the issues that name it, and the
 *  issues that name none. */
const architecture = (ids: IdMap) => {
  const rows = coreRows(ids);
  const stressIssue = stressIssueAnswer(ids).body;
  const linksOf = (key: string) =>
    key === stressIssue.key
      ? stressIssue.external_links
      : ((stressIssue.children ?? []).find((child) => child.key === key)?.external_links ?? []);
  // The stress issue names its components and its children inherit them; no other issue of CORE
  // names any.
  const named = rows
    .filter((row) => row.components.mode === "explicit")
    .map((row) => ({
      key: row.key,
      title: row.title,
      status: row.status,
      priority: row.priority,
      resolved_priority: row.resolved_priority,
      priority_from: row.priority_from,
      parent: row.parent,
      external_links: linksOf(row.key),
      updated_at: row.updated_at,
      attached:
        row.components.inherited_from === null ? ("direct" as const) : ("inherited" as const),
    }));
  const [source] = architectureAnswer().body;
  const components = [...COMPONENTS].sort().map((id) => {
    const issues = ISSUE_COMPONENTS.includes(id) ? named : [];
    const done = issues.filter((issue) => issue.status === "done").length;
    return {
      id,
      source: ARCHITECTURE_REPO,
      title: prose(`The ${id.replaceAll("-", " ")}`, 48),
      parent: null,
      depends_on: [],
      paths: [],
      external: false,
      ...textWithTree("prose", "layout-rule-component-prose"),
      done,
      total: issues.length,
      own_done: done,
      own_total: issues.length,
      issues,
    };
  });
  const unassigned = rows
    .filter((row) => row.components.mode === "inherit")
    .map(({ key, title, status }) => ({ key, title, status }));
  return projectArchitecture({
    sources: [
      {
        repo: source?.repo ?? "",
        branch: source?.branch ?? "",
        last_commit: source?.last_commit ?? null,
        last_sync_at: source?.last_sync_at ?? null,
        last_error: source?.last_error ?? null,
      },
    ],
    totals: {
      issues_done: rows.filter((row) => row.status === "done").length,
      issues_total: rows.length,
      unassigned: unassigned.length,
      not_architectural: 0,
      components_without_work: components.filter((component) => component.total === 0).length,
      retired_links: 0,
    },
    unassigned,
    not_architectural: [],
    retired_links: [],
    components,
  });
};

const architectureEntry = defineGetEntry(layoutStressState, {
  id: "layout-rule-architecture",
  answer: architecture,
  compare: [
    { kind: "value", pointer: "/sources/0/repo" },
    { kind: "value", pointer: "/sources/0/last_error" },
    { kind: "value", pointer: "/totals" },
    { kind: "value", pointer: "/unassigned" },
    { kind: "length", pointer: "/components" },
    ...each(architecture(FIXED).body, "/components/*/id", "value"),
    ...each(architecture(FIXED).body, "/components/*/title", "value"),
    ...each(architecture(FIXED).body, "/components/*/total", "value"),
    ...each(architecture(FIXED).body, "/components/*/done", "value"),
    ...each(architecture(FIXED).body, "/components/*/issues/*/key", "value"),
    ...each(architecture(FIXED).body, "/components/*/issues/*/title", "value"),
    ...each(architecture(FIXED).body, "/components/*/issues/*/status", "value"),
    ...each(architecture(FIXED).body, "/components/*/issues/*/attached", "value"),
    ...each(architecture(FIXED).body, "/components/*/issues/*/external_links", "value"),
    ...trees(architecture(FIXED).body),
  ],
  minted: [
    "/sources/0/last_commit",
    "/sources/0/last_sync_at",
    ...places(architecture(FIXED).body, "/components/*/issues/*/updated_at"),
  ],
  path: "/api/v1/projects/CORE/architecture",
});

// --- The runbook ----------------------------------------------------------------------------

const RUNBOOK_REF = "dispatch://CORE/artifact/runbook";
const RUNBOOK_MADE = at("17:56:29.537242");
const RUNBOOK_WRITTEN = at("17:56:29.536533");
const RUNBOOK_ASKED = at("17:56:29.544889");

/** The workspace's runbook: a project document of CORE that no issue holds, written once. */
const runbook = (ids: IdMap) =>
  artifact({
    id: ids.runbookId,
    issue_key: null,
    project: "CORE",
    session_id: null,
    ref_key: "CORE/runbook",
    slug: "runbook",
    name: RUNBOOK.name,
    kind: "doc",
    primary: false,
    created_by: alice,
    created_at: RUNBOOK_MADE,
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: RUNBOOK_WRITTEN,
        size: Buffer.byteLength(RUNBOOK.content),
      },
    ],
    approval: { state: "draft", latest_version: 1 },
  }).body;

const RUNBOOK_COMPARE = [
  { kind: "value", pointer: "/id" },
  { kind: "value", pointer: "/slug" },
  { kind: "value", pointer: "/name" },
  { kind: "value", pointer: "/approval" },
  { kind: "value", pointer: "/versions/0/size" },
] as const;

/** CORE's documents that no issue holds: the runbook alone. */
const unlinkedDocuments = defineGetEntry(layoutStressState, {
  id: "layout-rule-unlinked-documents",
  answer: (ids) => projectArtifacts([runbook(ids)]),
  compare: [
    { kind: "length", pointer: "" },
    ...RUNBOOK_COMPARE.map(({ kind, pointer }) => ({ kind, pointer: `/0${pointer}` })),
  ],
  minted: ["/0/created_at", "/0/versions/0/created_at"],
  path: "/api/v1/projects/CORE/artifacts",
  query: { unlinked: "true" },
});

const runbookBySlug = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook-by-slug",
  answer: (ids) => projectArtifact(runbook(ids)),
  compare: [...RUNBOOK_COMPARE],
  minted: ["/created_at", "/versions/0/created_at"],
  path: "/api/v1/projects/CORE/artifacts/runbook",
});

const runbookById = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook",
  answer: (ids) => artifact(runbook(ids)),
  compare: [...RUNBOOK_COMPARE],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.runbookId}`,
});

/** The runbook's heading and its one paragraph, as `/blocks` lists them; `token` is the hash of
 *  each block's text the server keeps. */
const runbookBlocks = (ids: IdMap) =>
  (
    [
      [
        ids.runbookIdBlock0,
        "heading",
        0,
        9,
        "1739d2a7432b374f485d612593f584d5fc158a9039c34eb160b83ad09d336b60",
      ],
      [
        ids.runbookIdBlock1,
        "paragraph",
        11,
        53,
        "7be758c6460cf9d14828fe2e3c47c17cac6ecd1e515af6b666eba766f397b6bf",
      ],
    ] as const
  ).map(([id, type, from, to, token]) => ({
    id: id ?? "",
    type,
    from,
    to,
    token: `sha256:${token}`,
    references: { comments: 0, asks: 0 },
    embedding: "none" as const,
  }));

const runbookBlockList = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook-blocks",
  answer: (ids) => artifactBlocks(runbookBlocks(ids)),
  compare: [
    { kind: "length", pointer: "" },
    ...["id", "type", "from", "to"].flatMap((field) =>
      each(runbookBlocks(FIXED), `/*/${field}`, "value")
    ),
  ],
  path: (ids) => `/api/v1/artifacts/${ids.runbookId}/blocks`,
});

const runbookText = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook-text",
  answer: () =>
    artifactText({
      ...textWithTree("markdown", "layout-rule-runbook"),
      token: "sha256:65d2e79efa3c563d8aa1209401ce84c914ff6ac838c06f377258b875a73e94d3",
      unsettled: false,
      version: 1,
    }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/token"],
  path: (ids) => `/api/v1/artifacts/${ids.runbookId}/text`,
  headers: READS_ASKS,
});

const runbookComments = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook-comments",
  answer: () => artifactComments(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.runbookId}/comments`,
});

const runbookSubscribers = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook-subscribers",
  answer: () => artifactSubscribers(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/artifacts/${ids.runbookId}/subscribers`,
});

/** The Tester's question on the runbook, open and waiting on the reader. */
const runbookAsk = (ids: IdMap) => ({
  id: ids.askRunbook ?? "",
  issue_key: null,
  artifact_id: ids.runbookId ?? "",
  block_id: null,
  author: sessionAuthor(workspaceSession(sessionIds.tester)),
  kind: "question" as const,
  ...textWithTree("question", "layout-stress-runbook-question"),
  multiple: false,
  urgency: "med" as const,
  anchor: null,
  state: "open" as const,
  opened_event_id: 25,
  created_at: RUNBOOK_ASKED,
  referenced_by_count: 0,
  revision: 1,
  edited_at: null,
  asked_of: null,
  asked_of_by: null,
  asked_of_at: null,
  waiting_on: "human" as const,
  waiting_on_person: "alice",
  options: [],
  answer: null,
});

const runbookAsks = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook-asks",
  answer: (ids) => artifactAsks([runbookAsk(ids)]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/author" },
    { kind: "value", pointer: "/0/state" },
    { kind: "value", pointer: "/0/question_tree" },
  ],
  minted: ["/0/opened_event_id", "/0/created_at"],
  path: (ids) => `/api/v1/artifacts/${ids.runbookId}/asks`,
  query: { state: "all" },
});

const runbookAskThread = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook-ask",
  answer: (ids) =>
    askThread({
      ask: runbookAsk(ids),
      followers: [{ session_id: sessionIds.tester, since: RUNBOOK_ASKED }],
    }),
  compare: [
    { kind: "value", pointer: "/ask/id" },
    { kind: "value", pointer: "/ask/author" },
    { kind: "value", pointer: "/ask/state" },
    { kind: "value", pointer: "/ask/question_tree" },
    { kind: "length", pointer: "/replies" },
    { kind: "value", pointer: "/followers/0/session_id" },
  ],
  minted: ["/ask/opened_event_id", "/ask/created_at", "/followers/0/since"],
  path: (ids) => `/api/v1/asks/${ids.askRunbook}`,
});

/** The runbook's place in the reference graph: the reader wrote it, and its one edge is the
 *  Tester's question it owns. */
const runbookReferencesAnswer = (ids: IdMap) => {
  const tester = sessionAuthor(workspaceSession(sessionIds.tester));
  return references({
    node: {
      kind: "artifact",
      id: ids.runbookId ?? "",
      project: "CORE",
      ref: RUNBOOK_REF,
      made_by: [alice],
      made_at: RUNBOOK_MADE,
      changed_by: [alice],
      changed_at: RUNBOOK_WRITTEN,
      parent: null,
      parent_version: null,
    },
    edges: [
      {
        kind: "owned_by",
        direction: "in",
        node: {
          kind: "ask",
          id: ids.askRunbook ?? "",
          project: "CORE",
          ref: `${RUNBOOK_REF}/ask/${ids.askRunbook}`,
          made_by: [tester],
          made_at: RUNBOOK_ASKED,
          changed_by: [tester],
          changed_at: RUNBOOK_ASKED,
          parent: { kind: "artifact", id: ids.runbookId ?? "", ref: RUNBOOK_REF },
          parent_version: 1,
        },
        excerpt: textWithTree("text", "layout-stress-runbook-question"),
        created_at: RUNBOOK_ASKED,
        source_seq: null,
      },
    ],
  });
};

const runbookReferences = defineGetEntry(layoutStressState, {
  id: "layout-rule-runbook-references",
  answer: runbookReferencesAnswer,
  compare: [
    { kind: "value", pointer: "/node/ref" },
    { kind: "length", pointer: "/edges" },
    { kind: "value", pointer: "/edges/0/kind" },
    { kind: "value", pointer: "/edges/0/node/ref" },
    { kind: "value", pointer: "/edges/0/node/made_by" },
    ...trees(runbookReferencesAnswer(FIXED).body),
  ],
  minted: [
    "/node/made_at",
    "/node/changed_at",
    "/edges/0/node/made_at",
    "/edges/0/node/changed_at",
    "/edges/0/created_at",
  ],
  path: "/api/v1/references",
  query: { to: RUNBOOK_REF },
});

/** The runbook's live document, which the project document page draws. */
const runbookDoc = defineDocEntry(layoutStressState, {
  id: "layout-rule-runbook-doc",
  answer: (ids) =>
    docFrames({
      artifactId: ids.runbookId ?? "",
      markdown: RUNBOOK.content,
      blockIds: runbookBlocks(ids).map((block) => block.id),
    }),
  compare: [{ kind: "value", pointer: "/content" }],
  minted: structuralIds(displayTree("layout-rule-runbook")),
  request: (ids) => ({
    artifactId: ids.runbookId ?? "",
    principal: { kind: "user", login: "alice" },
  }),
});

// --- The new issue page ---------------------------------------------------------------------

/** The decisions document's heading and its one paragraph. */
const decisionsBlocks = (ids: IdMap) =>
  (
    [
      [
        ids.decisionsCore1Block0,
        "heading",
        0,
        41,
        "2ef8a3184101bb0e77410732eb76b39a47a11550661f882b84d1ac3abd525944",
      ],
      [
        ids.decisionsCore1Block1,
        "paragraph",
        43,
        160,
        "3978ec7e9010058e1d3a3d127b5e12575d9bbf1821a79b66a8c069d40847276a",
      ],
    ] as const
  ).map(([id, type, from, to, token]) => ({
    id: id ?? "",
    type,
    from,
    to,
    token: `sha256:${token}`,
    references: { comments: 0, asks: 0 },
    embedding: "none" as const,
  }));

const decisionsBlockList = defineGetEntry(layoutStressState, {
  id: "layout-rule-decisions-blocks",
  answer: (ids) => artifactBlocks(decisionsBlocks(ids)),
  compare: [
    { kind: "length", pointer: "" },
    ...["id", "type", "from", "to"].flatMap((field) =>
      each(decisionsBlocks(FIXED), `/*/${field}`, "value")
    ),
  ],
  path: (ids) => `/api/v1/artifacts/${ids.decisionsCore1}/blocks`,
});

/** What the new issue page's chips name: the issue, the decision, the plan's two tasks, the three
 *  checks, the two asks and the spec's opening paragraph, in the order the page asks for them. An
 *  ask's name is the head of its question the server cuts at 240 characters (`refs/heads.go`). */
const outlineTargets = (ids: IdMap) => {
  const issue = stressIssueAnswer(ids).body;
  const block = (ref: string, name: string, tree: Parameters<typeof displayTree>[0]) => ({
    ref,
    kind: "block",
    name,
    gone: false,
    text_tree: displayTree(tree),
  });
  const check = (id: string, name: string) =>
    block(
      `dispatch://CORE-1/artifact/verification-md#b-${id}`,
      displayText(`issue-header-layout-check-${name}-block` as Parameters<typeof displayText>[0])
        .markdown,
      `issue-header-layout-check-${name}` as Parameters<typeof displayTree>[0]
    );
  return referenceTargets({
    targets: [
      {
        ref: "dispatch://CORE-1",
        kind: "issue",
        name: issue.title,
        gone: false,
        status: issue.status,
      },
      block(
        `dispatch://CORE-1/artifact/decisions-md#b-${ids.decisionsCore1Block0}`,
        displayText("layout-rule-decision-heading").markdown,
        "layout-rule-decision-heading"
      ),
      block(
        "dispatch://CORE-1/artifact/plan-md#b-t0",
        displayText("issue-header-layout-plan-task-t0").markdown,
        "layout-rule-plan-task-t0-body"
      ),
      block(
        "dispatch://CORE-1/artifact/plan-md#b-t1",
        displayText("issue-header-layout-plan-task-t1").markdown,
        "layout-rule-plan-task-t1-body"
      ),
      check("c-long-path", "long-path"),
      check("c-ready", "ready"),
      check("c-routes", "routes"),
      {
        ref: `dispatch://CORE-1/ask/${ids.askCore1}`,
        kind: "ask",
        name: signIn().question,
        gone: false,
        author: alice,
      },
      {
        ref: `dispatch://CORE-1/ask/${ids.tableAskCore1}`,
        kind: "ask",
        name: [...PULL_TABLE_QUESTION].slice(0, 240).join(""),
        gone: false,
        author: sessionAuthor(stress(2)),
      },
      block(
        `dispatch://CORE-1/spec#b-${ids.specCore1Block1}`,
        displayText("issue-header-layout-spec-intro").markdown,
        "issue-header-layout-spec-intro"
      ),
    ],
  });
};

const outlineTargetsEntry = defineGetEntry(layoutStressState, {
  id: "layout-rule-outline-targets",
  answer: outlineTargets,
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/reference-targets",
  query: (ids) => ({
    ref: [
      "dispatch://CORE-1",
      `dispatch://CORE-1/artifact/decisions-md#b-${ids.decisionsCore1Block0}`,
      "dispatch://CORE-1/artifact/plan-md#b-t0",
      "dispatch://CORE-1/artifact/plan-md#b-t1",
      "dispatch://CORE-1/artifact/verification-md#b-c-long-path",
      "dispatch://CORE-1/artifact/verification-md#b-c-ready",
      "dispatch://CORE-1/artifact/verification-md#b-c-routes",
      `dispatch://CORE-1/ask/${ids.askCore1}`,
      `dispatch://CORE-1/ask/${ids.tableAskCore1}`,
      `dispatch://CORE-1/spec#b-${ids.specCore1Block1}`,
    ],
  }),
});

export const layoutRuleProjectsInventory: readonly InventoryEntry[] = [
  architectureEntry,
  unlinkedDocuments,
  runbookBySlug,
  runbookById,
  runbookBlockList,
  runbookText,
  runbookComments,
  runbookSubscribers,
  runbookAsks,
  runbookAskThread,
  runbookReferences,
  runbookDoc,
  decisionsBlockList,
  outlineTargetsEntry,
];
