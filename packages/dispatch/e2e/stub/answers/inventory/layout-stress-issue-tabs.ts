/** Inventory entries of the layout families' state (`states/layout-stress.ts`) for the stress
 *  issue's tabs past the Conversation, which a row reads when it opens each one: the Spec, Plan
 *  and Verification documents with their blocks and texts, the decisions, the checks and their
 *  results, the documents list, the reference graph the documents' chips read, and the issue's
 *  live Legion view.
 *
 *  Each answer is built from what the state writes, mapped through the builders: the documents'
 *  texts are those `texts.json` holds as the server stores them, the titles those of
 *  `e2e/layout-seed-texts.ts` and `e2e/workspace-texts.ts`. A time, a size, a token or a hash the
 *  server derives is the fixed run's, and a time or a token is `minted`, not compared. */
import {
  CHECK_RESULT,
  childTitle,
  headOf,
  STRESS_TITLE,
  TABLE_OPTIONS,
} from "../../../layout-seed-texts";
import { WORKSPACE_TITLES } from "../../../workspace-texts";
import { artifact, artifactBlocks, artifactText, meDocumentRead } from "../builders/artifacts";
import { issueAsks } from "../builders/asks";
import { issueComments } from "../builders/comments";
import { issueArtifacts, issueReferences } from "../builders/documents";
import { meReplies } from "../builders/inbox";
import {
  askDecisionEntry,
  issueCollaborators,
  issueCoverage,
  issueDecisions,
  issueMap,
  issueReferenceSummary,
  issueResults,
  issueSteps,
  textSum,
} from "../builders/issues";
import { liveLegionIssue } from "../builders/live";
import { references, referenceTargets } from "../builders/references";
import type { AnswerBody } from "../contract";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { deriveReferenceReads } from "../reference-reads";
import { layoutStressState } from "../states/layout-stress";
import { displayText, displayTree, type StubTreeName, textWithTree } from "../trees";
import { defineLiveEntry, type IdMap, type InventoryEntry } from "../types";
import {
  alice,
  at,
  each,
  FIXED,
  issueDocument,
  places,
  seedSession,
  signIn,
  stress,
  stressIssueAnswer,
  textBlockComparisons,
  trees,
} from "./layout-stress";
import { layoutStressIssueAsk, TABLE_ANSWERED } from "./layout-stress-issue";

// --- The documents -------------------------------------------------------------------------

const SPEC = "dispatch://CORE-1/spec";
const docRef = (slug: string): string =>
  slug === "spec" ? SPEC : `dispatch://CORE-1/artifact/${slug}`;
const CHOICES = docRef("choices-md");

/** When each document of the issue was written: the review corpus's, then the stress layer's
 *  second Verification version. */
const WRITTEN = {
  spec: at("17:56:28.66456"),
  requirements: at("17:56:29.510309"),
  plan: at("17:56:29.519309"),
  verification: at("17:56:29.534396"),
  verification2: at("17:56:30.519225"),
  choices: at("17:56:29.554537"),
};

/** The plan, which the review corpus approves as written. */
const planApproval = {
  state: "approved" as const,
  latest_version: 1,
  carries_version: null,
  version: 1,
  by: { kind: "session" as const, id: "e2e-seed" },
  at: at("17:56:29.530481"),
  seq: 6,
  content_sha256: "167bfb3e4169627b569d296e084ee565942e6e0894ad21ead84930306a3f61d1",
  content_sha256_source: "insert" as const,
  kind: "plan_review" as const,
};

/** The issue's five documents, as the documents list orders them: the spec first, and last the
 *  agent's `choices.md`, whose `decision` block records the issue's decision. */
const documents = (ids: IdMap) => ({
  spec: issueDocument(ids.specCore1, "CORE-1", "spec", "spec.md", WRITTEN.spec, [
    [WRITTEN.spec, 283],
  ]),
  requirements: issueDocument(
    ids.requirementsCore1,
    "CORE-1",
    "requirements-md",
    "requirements.md",
    WRITTEN.requirements,
    [[WRITTEN.requirements, 208]]
  ),
  plan: issueDocument(
    ids.planCore1,
    "CORE-1",
    "plan-md",
    "plan.md",
    WRITTEN.plan,
    [[WRITTEN.plan, 311]],
    {
      role: "plan",
      approval: planApproval,
    }
  ),
  verification: issueDocument(
    ids.verificationCore1,
    "CORE-1",
    "verification-md",
    "verification.md",
    WRITTEN.verification,
    [
      [WRITTEN.verification, 610],
      [WRITTEN.verification2, 999],
    ],
    { role: "verification" }
  ),
  choices: issueDocument(
    ids.choicesCore1,
    "CORE-1",
    "choices-md",
    "choices.md",
    WRITTEN.choices,
    [[WRITTEN.choices, 271]],
    {},
    seedSession
  ),
});

const documentComparisons = [
  { kind: "value", pointer: "/name" },
  { kind: "value", pointer: "/approval/state" },
  { kind: "value", pointer: "/approval/latest_version" },
  { kind: "length", pointer: "/versions" },
] as const;

function documentEntry(slug: "spec" | "plan" | "verification", idName: string) {
  return defineGetEntry(layoutStressState, {
    id: `layout-stress-issue-${slug}`,
    answer: (ids) => artifact(documents(ids)[slug]),
    compare: [...documentComparisons],
    minted: [
      "/created_at",
      ...places(documents(FIXED)[slug], "/versions/*/created_at"),
      ...(slug === "plan" ? ["/approval/at", "/approval/seq"] : []),
    ],
    path: (ids) => `/api/v1/artifacts/${ids[idName]}`,
  });
}

/** The spec's ask block names its own id, which the server mints; the texts hold the fixed
 *  run's, put back here as the state's. */
function withAskBlock<T>(value: T, ids: IdMap): T {
  return JSON.parse(
    JSON.stringify(value).replaceAll(FIXED.specCore1Block2 ?? "", ids.specCore1Block2 ?? "")
  ) as T;
}

/** The texts of the decision `d1` name the spec block it shapes, whose id the server mints; the
 *  texts hold the fixed run's, put back here as the state's. */
export function withShapedBlock<T>(value: T, ids: IdMap): T {
  return JSON.parse(
    JSON.stringify(value).replaceAll(FIXED.specCore1Block1 ?? "", ids.specCore1Block1 ?? "")
  ) as T;
}

type Block = AnswerBody<"/api/v1/artifacts/{id}/blocks", "GET", 200>[number];
type Attributes = NonNullable<Block["attributes"]>;

const serves = (slug: string, ...more: Attributes): Attributes => [
  { name: "serves", value: `dispatch://CORE-1/artifact/${slug}`, kind: "block[]" },
  ...more,
];

/** A check's attributes after the requirement it serves, as its block lists them. */
const checkAttributes = (requirement: string, surface: string, run: string, control: string) =>
  serves(
    `requirements-md#b-${requirement}`,
    { name: "surface", value: surface, kind: "enum" },
    { name: "run", value: run, kind: "string" },
    { name: "when", value: "before_merge", kind: "enum" },
    { name: "negative_control", value: control, kind: "string" }
  );

const ASK_ATTRIBUTES: Attributes = [
  { name: "urgency", value: "high", kind: "enum" },
  { name: "multiple", value: "false", kind: "bool" },
];
const T1_ATTRIBUTES = serves("requirements-md#b-r2", {
  name: "needs",
  value: "dispatch://CORE-1/artifact/plan-md#b-t0",
  kind: "block[]",
});
const ROUTES_CHECK = checkAttributes(
  "r1",
  "cli",
  "bun test e2e/__tests__/review-routes.test.ts",
  "Drop a row and the test names the route it no longer covers."
);
const READY_CHECK = checkAttributes(
  "r2",
  "browser",
  "bunx playwright test --config e2e/playwright.config.ts",
  "Point a row at a skeleton and the run times out on it."
);
const LONG_PATH_CHECK = checkAttributes(
  "r2",
  "cli",
  "bash packages/dispatch/e2e/checkfiles/converted-verification-check-with-a-long-path.sh",
  "Point it at a skeleton and it fails."
);

/** A document's blocks in order: each one's name in the id map (or its own id, which the document
 *  writes), its type, its span in the text and its attributes. */
type BlockRow = readonly [name: string, type: string, from: number, to: number, attrs?: Attributes];

const BLOCKS: Readonly<Record<"spec" | "plan" | "verification", readonly BlockRow[]>> = {
  spec: [
    ["specCore1Block0", "heading", 0, 24],
    ["specCore1Block1", "paragraph", 26, 76],
    ["specCore1Block2", "ask", 78, 282, ASK_ATTRIBUTES],
    ["specCore1Block3", "paragraph", 156, 175],
    ["specCore1Block4", "bullet_list", 177, 278],
    ["specCore1Block5", "paragraph", 179, 238],
    ["specCore1Block6", "paragraph", 241, 278],
  ],
  plan: [
    ["planCore1Block0", "paragraph", 0, 20],
    ["t0", "plan_task", 22, 123, serves("requirements-md#b-r1")],
    ["planCore1Block2", "paragraph", 97, 119],
    ["t1", "plan_task", 125, 310, T1_ATTRIBUTES],
    ["planCore1Block4", "paragraph", 248, 306],
  ],
  verification: [
    ["verificationCore1Block0", "paragraph", 0, 21],
    ["c-routes", "check", 23, 319, ROUTES_CHECK],
    ["verificationCore1Block2", "paragraph", 265, 315],
    ["c-ready", "check", 321, 609, READY_CHECK],
    ["verificationCore1Block4", "paragraph", 570, 605],
    ["c-long-path", "check", 611, 998, LONG_PATH_CHECK],
    ["verificationCore1Block6", "paragraph", 874, 994],
  ],
};

/** Each block's token, by the block's name: the SHA-256 of the block's span of one token encoding
 *  of its document (`pmdoc.EncodeTokenJSON`, `docs.spanTokens`), which the server derives from the
 *  text alone, so the value test compares it. A text's own token is the hash of the whole
 *  encoding. */
const TOKENS: Readonly<Record<string, string>> = {
  specCore1Block0: "b99bf8ef8bf8fedbe003ca5bf9603f27de8be5ad51caf9469a17e0b1d20082e9",
  specCore1Block1: "b81098b4bcabc878bd4824eb451d4facf80977851f63271fe2573e651790c8fa",
  specCore1Block2: "782bfd0e7c4e3c7ca7b2ed5f03ac7017ba99011f30e83df4ab01eb65c63b44cf",
  specCore1Block3: "c6379ebc2b18f312043c9fdcce88c296e89c1abd1af6c40757402b22eb0ea131",
  specCore1Block4: "3b1b7ffa727f7efb7654905b714e93d11aa06337bfd928d33316a933ec5e747c",
  specCore1Block5: "cfd800baf8c5fcc5fb010cf5d7e63a0513d26bb5b89a3a5b3de8502251d2b172",
  specCore1Block6: "d11fceb4f027486bf2c4a56de7455b1900c136f810c374136f0b0d90246e123d",
  planCore1Block0: "b1dec830c76fc6545c6aa569ad71e2c0f7ffb800d829c9979871d3f888ac9ba2",
  t0: "9e57fee9082ff75067326b102c46a41544c7586eeafa53baf2fdd434ed8b875b",
  planCore1Block2: "60dbb22b38bba0a90d3b92aaec56d2625503ba41eca49f6dcd12930160d959fe",
  t1: "5a443f07abd5ecbe4c5795c6f7ce6a2cff49a6bb1e51eab36c05ce9826873022",
  planCore1Block4: "648c850945e99eb0ce6231af9e48f560eaa58115df5099e5d036736811799beb",
  verificationCore1Block0: "47952c45277fd57a01466809c978d38791eea220a9fc29dd20b1e00a9128c090",
  "c-routes": "725a4cd073ef8d208bc2891121221d8ad6b2a1e290db4a1b3b839851ef206250",
  verificationCore1Block2: "452c3408ae2962dbad5d9c8745bdffcb691036ef7cc62f9b0ce76c000130949a",
  "c-ready": "0062943a3dab236d4b71a379db57f57ebef0b131f4ba4a1e493d0132495ac574",
  verificationCore1Block4: "8098f4a578bc954e44c247d2a1e2bcc46263bf5bd6693fcb4db7ed2aa3049fc3",
  "c-long-path": "b622dcf578582b4b380a31dc90888b22269e0315af9ea198fa61aa380eab98b2",
  verificationCore1Block6: "6944cf168102e0d7f5105085948963501dc357e679ee1b79e81b5577f8d6b858",
};

export const blocksOf = (ids: IdMap, slug: keyof typeof BLOCKS): Block[] =>
  BLOCKS[slug].map(([name, type, from, to, attributes]) => ({
    id: ids[name] ?? name,
    type,
    from,
    to,
    token: `sha256:${TOKENS[name] ?? ""}`,
    references: { comments: 0, asks: 0 },
    ...(attributes === undefined ? {} : { attributes }),
    embedding: "none",
  }));

function blocksEntry(slug: "spec" | "plan" | "verification", idName: string) {
  const fixed = blocksOf(FIXED, slug);
  return defineGetEntry(layoutStressState, {
    id: `layout-stress-issue-${slug}-blocks`,
    answer: (ids) => artifactBlocks(blocksOf(ids, slug)),
    compare: [
      { kind: "length", pointer: "" },
      ...each(fixed, "/*/id", "value"),
      ...each(fixed, "/*/type", "value"),
      ...each(fixed, "/*/from", "value"),
      ...each(fixed, "/*/to", "value"),
      ...each(fixed, "/*/token", "value"),
    ],
    path: (ids) => `/api/v1/artifacts/${ids[idName]}/blocks`,
  });
}

/** The spec's text at its one version. Its open ask's normalized stored text holds no
 *  server-owned attribute, so the read with `Dispatch-Asks: 1` and the read with blocks, which
 *  sends no such header, are served the same text. */
const specText = (ids: IdMap) => ({
  ...withAskBlock(textWithTree("markdown", "issue-header-layout-spec-text"), ids),
  asks: [{ block_id: ids.specCore1Block2 ?? "", state: "open" as const }],
  token: "sha256:9a314e8d09cb8282e1c172d4b94c6a2915bdcb697cf4c433d4f12cbb3ca341bd",
  unsettled: false,
  version: 1,
});

/** Each document's text as the page reads it (`Dispatch-Asks: 1`), at its latest version. */
export const textOf = (ids: IdMap) => ({
  spec: artifactText(specText(ids)),
  plan: artifactText({
    ...textWithTree("markdown", "issue-header-layout-plan-text"),
    token: "sha256:b15c73a1bbbdb0026de91bde117cd13137ada0d630a011433797f79f69e38b0f",
    unsettled: false,
    version: 1,
  }),
  verification: artifactText({
    ...textWithTree("markdown", "issue-header-layout-verification-text"),
    token: "sha256:cef25d2a88e123f814b07bff1c5408aabdfb9d94977b9b4cae63b17181dddcac",
    unsettled: false,
    version: 2,
  }),
});

function textEntry(slug: "spec" | "plan" | "verification", idName: string) {
  return defineGetEntry(layoutStressState, {
    id: `layout-stress-issue-${slug}-text`,
    answer: (ids) => textOf(ids)[slug],
    compare: [
      { kind: "value", pointer: "/markdown" },
      { kind: "value", pointer: "/markdown_tree" },
      { kind: "value", pointer: "/version" },
      { kind: "value", pointer: "/token" },
      ...(slug === "spec" ? [{ kind: "value", pointer: "/asks" } as const] : []),
    ],
    path: (ids) => `/api/v1/artifacts/${ids[idName]}/text`,
    headers: READS_ASKS,
  });
}

const SPEC_BLOCK_COMPARISONS = textBlockComparisons(blocksOf(FIXED, "spec"), () => true);

/** A spec decision's card reads its marked-up question outside the document (`useBlockQuestion`).
 *  The combined request sends no `Dispatch-Asks` header, and is served the plain read's text with
 *  the spec's blocks. */
export const layoutStressIssueSpecTextWithBlocks = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-spec-text-with-blocks",
  answer: (ids) =>
    artifactText({ ...specText(ids), blocks: artifactBlocks(blocksOf(ids, "spec")).body }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/asks" },
    { kind: "value", pointer: "/unsettled" },
    { kind: "value", pointer: "/version" },
    ...SPEC_BLOCK_COMPARISONS.compare,
  ],
  minted: ["/token", ...SPEC_BLOCK_COMPARISONS.minted],
  path: (ids) => `/api/v1/artifacts/${ids.specCore1}/text`,
  query: { blocks: "true" },
});

const issueArtifactsAnswer = (ids: IdMap) => {
  const all = documents(ids);
  return issueArtifacts([all.spec, all.requirements, all.plan, all.verification, all.choices]);
};

export const layoutStressIssueArtifacts = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-artifacts",
  answer: issueArtifactsAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(issueArtifactsAnswer(FIXED).body, "/*/id", "value"),
    ...each(issueArtifactsAnswer(FIXED).body, "/*/name", "value"),
    ...each(issueArtifactsAnswer(FIXED).body, "/*/approval/state", "value"),
  ],
  minted: [
    ...places(issueArtifactsAnswer(FIXED).body, "/*/created_at"),
    ...places(issueArtifactsAnswer(FIXED).body, "/*/versions/*/created_at"),
    "/2/approval/at",
    "/2/approval/seq",
  ],
  path: "/api/v1/issues/CORE-1/artifacts",
});

const summaryAnswer = (ids: IdMap) => {
  const all = documents(ids);
  return issueReferenceSummary({
    key: "CORE-1",
    project: "CORE",
    title: STRESS_TITLE,
    status: "in_progress",
    documents: [all.spec, all.requirements, all.plan, all.verification, all.choices].map(
      (document) => ({
        id: document.id,
        slug: document.slug,
        name: document.name,
        kind: document.kind,
        latest_version: document.versions?.length ?? 0,
        primary: document.primary,
      })
    ),
  });
};

export const layoutStressIssueSummary = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-summary",
  answer: summaryAnswer,
  compare: [
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/documents" },
  ],
  path: "/api/v1/issues/CORE-1/summary",
});

/** The read of several records a document tab sends: the margin's card of the spec's open
 *  question reads that ask, and the document's link titles read the issue's summary, batched
 *  however the page asks them (`reference-reads.ts`). */
export const layoutStressIssueReads = deriveReferenceReads(
  layoutStressState,
  "layout-stress-issue-reads",
  [layoutStressIssueAsk, layoutStressIssueSummary]
);

/** The reader's read mark on the spec, at its one version: the review corpus writes it before any
 *  row (`markWhatTheShotPagesRead`), so the Spec tab sends none. */
export const layoutStressIssueSpecRead = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-spec-read",
  answer: (ids) =>
    meDocumentRead({ artifact_id: ids.specCore1, version: 1, read_at: at("17:56:30.355255") }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/read_at"],
  path: (ids) => `/api/v1/me/documents/${ids.specCore1}/read`,
});

// --- The decisions, the checks and the asks ------------------------------------------------

const openAsksAnswer = (ids: IdMap) =>
  issueAsks([
    {
      id: ids.askCore1,
      issue_key: "CORE-1",
      artifact_id: null,
      block_id: ids.specCore1Block2,
      block_artifact: { id: ids.specCore1, slug: "spec", primary: true },
      author: alice,
      kind: "question",
      ...signIn(),
      multiple: false,
      urgency: "high",
      anchor: null,
      state: "open",
      opened_event_id: 11,
      created_at: at("17:56:28.927361"),
      referenced_by_count: 0,
      revision: 1,
      edited_at: null,
      asked_of: null,
      asked_of_by: null,
      asked_of_at: null,
      waiting_on: "human",
      waiting_on_person: "alice",
      answer: null,
      last_reply: null,
    },
  ]);

export const layoutStressIssueOpenAsks = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-open-asks",
  answer: openAsksAnswer,
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    ...trees(openAsksAnswer(FIXED).body),
  ],
  minted: ["/0/created_at", "/0/opened_event_id"],
  path: "/api/v1/issues/CORE-1/asks",
  query: { state: "open" },
});

/** A block as the reference graph names it, in the document `slug` written at `made` by
 *  `author`. */
const blockNode = (
  ids: IdMap,
  slug: string,
  documentId: string,
  blockId: string,
  made: string,
  version = 1,
  author: typeof alice | typeof seedSession = alice
) => ({
  kind: "block" as const,
  id: `CORE-1/${slug}#${blockId}`,
  block_id: blockId,
  issue_key: "CORE-1",
  project: "CORE",
  ref: `${docRef(slug)}#b-${blockId}`,
  document: docRef(slug),
  changed_version: version,
  made_by: [author],
  made_at: made,
  changed_by: [author],
  changed_at: made,
  parent: { kind: "artifact" as const, id: ids[documentId] ?? "", ref: docRef(slug) },
  parent_version: version,
});

/** The tie of the decision `d1` to the spec block it shapes, as the Decisions read links it: the
 *  block named by its address and its words alone, tied at `choices.md`'s one version, whose
 *  words have not changed since (`model.DecisionLink`). */
const shapedLink = (ids: IdMap) => ({
  from_block: "d1",
  to: {
    kind: "block" as const,
    id: `CORE-1/spec#${ids.specCore1Block1}`,
    block_id: ids.specCore1Block1 ?? "",
    ref: `${SPEC}#b-${ids.specCore1Block1}`,
    document: SPEC,
    changed_version: 1,
    made_by: null,
    made_at: null,
    changed_by: null,
    changed_at: null,
    parent: null,
    parent_version: null,
    text: displayText("issue-header-layout-spec-intro").markdown,
  },
  created_version: 1,
  created_at: WRITTEN.choices,
  stale: false,
  changed_since_tie: false,
  event: 47,
  text_changed_event: 3,
  text_changed_at: WRITTEN.spec,
});

/** The issue's Decisions read: the spec's open question first, then by time the agent's decision
 *  `d1` of `choices.md`, which waits for the reader's review, and the table question the reader
 *  answered. The release before's `decisions` member holds the decision and the answered ask. */
const decisionsAnswer = (ids: IdMap) => {
  const { options } = signIn();
  const decision = withShapedBlock(displayText("layout-stress-decision-text"), ids);
  const table = displayText("issue-header-layout-table-question");
  const tableRef = `dispatch://CORE-1/ask/${ids.tableAskCore1}`;
  return issueDecisions({
    entries: [
      askDecisionEntry({
        issueKey: "CORE-1",
        id: ids.askCore1 ?? "",
        question: displayText("layout-stress-sign-in-question"),
        options: options.map(({ label, description }) => ({ label, description })),
        urgency: "high",
        block: {
          document: {
            artifact_id: ids.specCore1 ?? "",
            ref: SPEC,
            block_id: ids.specCore1Block2 ?? "",
            block: `CORE-1/spec#${ids.specCore1Block2}`,
          },
          version: 1,
          at: WRITTEN.spec,
        },
      }),
      {
        node: { kind: "block", id: "CORE-1/choices-md#d1" },
        ref: `${CHOICES}#b-d1`,
        document: {
          artifact_id: ids.choicesCore1 ?? "",
          ref: CHOICES,
          block_id: "d1",
          block: "CORE-1/choices-md#d1",
        },
        kind: "agent",
        state: "live" as const,
        text: decision.markdown,
        text_tree: decision.tree,
        text_sha256: textSum(decision.markdown),
        question: null,
        options: null,
        urgency: null,
        multiple: null,
        answer_state: null,
        answer: null,
        selected: null,
        answered_by: null,
        answered_at: null,
        resolution: null,
        declined: false,
        declined_note: null,
        uncertainty: null,
        uncertainty_reason: null,
        decided_by: { kind: "session", id: seedSession.id },
        kept_by: null,
        kept_text_sum: null,
        replaced: false,
        kept: null,
        waiting_review: true,
        changed_version: 1,
        changed_at: WRITTEN.choices,
        shaped: [shapedLink(ids)],
        from_ask: [],
        readings: [],
      },
      askDecisionEntry({
        issueKey: "CORE-1",
        id: ids.tableAskCore1 ?? "",
        question: table,
        options: TABLE_OPTIONS.map((label) => ({ label })),
        urgency: "low",
        answered: { by: "alice", at: TABLE_ANSWERED, selected: [TABLE_OPTIONS[0] ?? ""] },
      }),
    ],
    open_questions: [
      {
        id: ids.askCore1,
        issue_key: "CORE-1",
        artifact_id: null,
        block_id: ids.specCore1Block2,
        block_artifact: { id: ids.specCore1, slug: "spec", primary: true },
        author: alice,
        kind: "question",
        ...textWithTree("question", "layout-stress-sign-in-question"),
        multiple: false,
        urgency: "high",
        anchor: null,
        state: "open",
        opened_event_id: 11,
        created_at: at("17:56:28.927361"),
        referenced_by_count: 0,
        edited_at: null,
        asked_of: null,
        asked_of_by: null,
        asked_of_at: null,
        waiting_on: "human",
        waiting_on_person: "alice",
        options: options.map(({ id: _id, ...option }) => option),
        answer: null,
        last_reply: null,
      },
    ],
    decisions: [
      {
        block_id: "d1",
        heading: "Seed one corpus for both review layers",
        ref: `${CHOICES}#b-d1`,
        text: decision.markdown,
        text_tree: decision.tree,
        text_sha256: textSum(decision.markdown),
        kind: "agent",
        unsure: false,
        replaced: false,
        asks: [],
        links: [shapedLink(ids)],
        changed_version: 1,
        changed_at: WRITTEN.choices,
        kept: null,
        waiting_review: true,
      },
      {
        block_id: "",
        heading: table.markdown,
        ref: tableRef,
        text: table.markdown,
        text_tree: table.tree,
        text_sha256: textSum(table.markdown),
        kind: "person",
        unsure: false,
        replaced: false,
        asks: [ids.tableAskCore1 ?? ""],
        links: [],
        changed_version: 0,
        changed_at: null,
        kept: null,
        waiting_review: false,
      },
    ],
  });
};

export const layoutStressIssueDecisions = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-decisions",
  answer: decisionsAnswer,
  compare: [
    { kind: "value", pointer: "/entries" },
    { kind: "value", pointer: "/document" },
    { kind: "length", pointer: "/open_questions" },
    { kind: "length", pointer: "/decisions" },
    { kind: "value", pointer: "/decisions/0/heading" },
    { kind: "value", pointer: "/decisions/0/waiting_review" },
    { kind: "value", pointer: "/decisions/0/links/0/to/id" },
    { kind: "value", pointer: "/decisions/0/links/0/changed_since_tie" },
    { kind: "value", pointer: "/decisions/1/asks" },
    ...trees(decisionsAnswer(FIXED).body),
  ],
  minted: [
    "/entries/0/changed_at",
    "/entries/1/changed_at",
    "/entries/1/shaped/0/created_at",
    "/entries/1/shaped/0/event",
    "/entries/1/shaped/0/text_changed_event",
    "/entries/1/shaped/0/text_changed_at",
    "/entries/2/answered_at",
    "/open_questions/0/created_at",
    "/open_questions/0/opened_event_id",
    "/decisions/0/changed_at",
    "/decisions/0/links/0/created_at",
  ],
  path: "/api/v1/issues/CORE-1/decisions",
});

/** The pull request the checks were compared with: the issue's first, at its head. */
const basis = () => ({
  kind: "pull_request" as const,
  commit: headOf(1),
  pull_request: 1,
  learned_at: { at: at("17:56:30.508779"), kind: "read_at" as const },
});

const noResult = () => ({
  answer: "no" as const,
  subjects: [{ basis: basis(), answer: "no" as const, reason: "no_result" as const }],
});

const check = (
  blockId: string,
  text: StubTreeName,
  requirement: string,
  surface: string,
  run: string,
  control: string,
  version: number,
  sha256: string
) => ({
  block_id: blockId,
  ref: `dispatch://CORE-1/artifact/verification-md#b-${blockId}`,
  issue_key: "CORE-1",
  ...textWithTree("text", text),
  when: "before_merge",
  surface,
  run,
  negative_control: control,
  serves: [`dispatch://CORE-1/artifact/requirements-md#b-${requirement}`],
  version,
  sha256,
  compared_with: [basis()],
});

const ROUTES_SHA = "7c8549b2e33885aba0a701f797c2a1edb1ea1767853239c47d121879328c1f77";

const resultsAnswer = (ids: IdMap) =>
  issueResults({
    issue: "CORE-1",
    verification_artifact_id: ids.verificationCore1,
    checks: [
      {
        ...check(
          "c-routes",
          "issue-header-layout-check-routes",
          "r1",
          "cli",
          "bun test e2e/__tests__/review-routes.test.ts",
          "Drop a row and the test names the route it no longer covers.",
          1,
          ROUTES_SHA
        ),
        artifact_id: ids.verificationCore1,
        results: [
          {
            id: ids.checkResultCore1,
            issue_key: "CORE-1",
            check_issue_key: "CORE-1",
            check_artifact_id: ids.verificationCore1,
            check_block_id: CHECK_RESULT.check,
            check_version: 1,
            check_sha256: ROUTES_SHA,
            // The seed's own session holds no role, so the result carries none.
            role: "",
            surface: CHECK_RESULT.surface,
            run: CHECK_RESULT.run,
            ...textWithTree("observed", "issue-header-layout-check-observed"),
            commit_sha: CHECK_RESULT.commit,
            negative_control: CHECK_RESULT.negative_control,
            failed: 0,
            skipped: 0,
            excluded: 0,
            verdict: CHECK_RESULT.verdict,
            screenshots: [],
            session: "e2e-seed",
            actor: { kind: "session", id: "e2e-seed" },
            created_at: at("17:56:30.50261"),
            event_seq: 17,
            commit_stands: { answer: "at_basis", basis: basis() },
            check_words_moved: false,
            currency: "current",
          },
        ],
        pass_stands: {
          answer: "yes",
          no_role: true,
          subjects: [
            { basis: basis(), answer: "yes", no_role: true, results: [ids.checkResultCore1 ?? ""] },
          ],
        },
      },
      {
        ...check(
          "c-ready",
          "issue-header-layout-check-ready",
          "r2",
          "browser",
          "bunx playwright test --config e2e/playwright.config.ts",
          "Point a row at a skeleton and the run times out on it.",
          1,
          "45d88219b5c74dd9673154174442fe76c59a1a64797b40791d837d3efa2cb8e9"
        ),
        artifact_id: ids.verificationCore1,
        results: [],
        pass_stands: noResult(),
      },
      {
        ...check(
          "c-long-path",
          "issue-header-layout-check-long-path",
          "r2",
          "cli",
          "bash packages/dispatch/e2e/checkfiles/converted-verification-check-with-a-long-path.sh",
          "Point it at a skeleton and it fails.",
          2,
          "36028ce71bd24556ae5ccfe24b5f5ca4a38b9a6d853a0b4f5cceea495c4b8c6f"
        ),
        artifact_id: ids.verificationCore1,
        results: [],
        pass_stands: noResult(),
      },
    ],
  });

export const layoutStressIssueResults = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-results",
  answer: resultsAnswer,
  compare: [
    { kind: "length", pointer: "/checks" },
    ...each(resultsAnswer(FIXED).body, "/checks/*/block_id", "value"),
    ...each(resultsAnswer(FIXED).body, "/checks/*/run", "value"),
    ...each(resultsAnswer(FIXED).body, "/checks/*/results", "length"),
    ...each(resultsAnswer(FIXED).body, "/checks/*/pass_stands/answer", "value"),
    { kind: "value", pointer: "/checks/0/results/0/verdict" },
    { kind: "value", pointer: "/checks/0/results/0/run" },
    ...trees(resultsAnswer(FIXED).body),
  ],
  minted: [
    "/checks/0/results/0/created_at",
    "/checks/0/results/0/event_seq",
    ...places(resultsAnswer(FIXED).body, "/checks/*/compared_with/*/learned_at/at"),
  ],
  path: "/api/v1/issues/CORE-1/results",
});

export const layoutStressIssueSteps = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-steps",
  answer: () => issueSteps({ issue: "CORE-1", tasks: [] }),
  compare: [{ kind: "length", pointer: "/tasks" }],
  path: "/api/v1/issues/CORE-1/steps",
});

export const layoutStressIssueCoverage = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-coverage",
  answer: (ids) =>
    issueCoverage({
      issue: "CORE-1",
      spec_artifact_id: ids.specCore1,
      has_plan: true,
      requirements: [],
      gaps: ["the spec marks no requirements"],
    }),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/issues/CORE-1/coverage",
});

const issueMapAnswer = (ids: IdMap) => {
  const children = stressIssueAnswer(ids).body.children;
  if (!children?.length) throw new Error("layout-stress: the stress issue has no children");
  const cards = children.map(({ key, title, status, subtree_done, subtree_total, active_at }) => ({
    key,
    title,
    status,
    priority: null,
    resolved_priority: 1,
    priority_from: "CORE-1",
    subtree_done,
    subtree_total,
    active_at,
    column: 0,
  }));
  return issueMap({ lanes: [{ head: null, cards }], arrows: [], outside: [] });
};

/** The issue's tree as the Children tab reads it (`issueMapQuery`), its cards made from the
 *  detail answer's children in their order so the two answers cannot differ. No child has a child
 *  of its own, so all of them sit in the first lane, which has no head. Each has no priority of
 *  its own and takes the stress issue's priority 1. None waits on another, so each sits in
 *  column 0 and the map holds no arrow and no outside issue. */
export const layoutStressIssueMap = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-map",
  answer: issueMapAnswer,
  compare: [{ kind: "value", pointer: "" }],
  minted: places(issueMapAnswer(FIXED).body, "/lanes/*/cards/*/active_at"),
  path: "/api/v1/issues/CORE-1/map",
});

/** Who worked on the issue: the reader, the lane that asked the table question and the claimant. */
const collaboratorsAnswer = () =>
  issueCollaborators({
    issue_key: "CORE-1",
    people: [
      {
        kind: "user",
        login: "alice",
        reasons: ["assignee", "posted", "answered"],
        last_at: at("17:56:30.550467"),
      },
    ],
    agents: [
      {
        kind: "session",
        session_id: stress(2).session_id,
        title: stress(2).title,
        reasons: ["posted"],
        last_at: at("17:56:30.53144"),
        legion: null,
      },
      {
        kind: "session",
        session_id: stress(0).session_id,
        title: stress(0).title,
        reasons: ["claimed"],
        last_at: at("17:56:30.408204"),
        legion: null,
      },
    ],
    legion_registry: "ok",
  });

export const layoutStressIssueCollaborators = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-collaborators",
  answer: collaboratorsAnswer,
  compare: [
    { kind: "value", pointer: "/people/0/reasons" },
    { kind: "length", pointer: "/agents" },
    ...each(collaboratorsAnswer().body, "/agents/*/session_id", "value"),
    ...each(collaboratorsAnswer().body, "/agents/*/title", "value"),
    ...each(collaboratorsAnswer().body, "/agents/*/reasons", "value"),
  ],
  minted: ["/people/0/last_at", ...places(collaboratorsAnswer().body, "/agents/*/last_at")],
  path: "/api/v1/issues/CORE-1/collaborators",
});

export const layoutStressIssueDecisionComments = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-decision-comments",
  answer: () => issueComments(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/comments",
  query: (ids) => ({ artifact: ids.choicesCore1 ?? "" }),
});

export const layoutStressIssueUnreadReplies = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-unread-replies",
  answer: () =>
    meReplies({ rows: [], total: 0, limit: 0, offset: 0, as_of: at("17:56:32.230125") }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of"],
  path: "/api/v1/me/replies",
  query: { issue: "CORE-1", state: "unread" },
});

export const layoutStressIssueReferences = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-references",
  answer: () => issueReferences(),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/issues/CORE-1/references",
  query: { versions: "latest" },
});

// --- The reference graph -------------------------------------------------------------------

/** One edge of a reference graph into its node. */
const edge = (
  kind: string,
  node: ReturnType<typeof blockNode>,
  excerpt: StubTreeName,
  createdAt: string,
  sourceSeq: number | null,
  tokens?: Readonly<Record<string, string>>
) => ({
  kind,
  direction: "in" as const,
  node,
  excerpt: { block_id: node.block_id, ...textWithTree("text", excerpt, tokens) },
  created_at: createdAt,
  source_seq: sourceSeq,
});

const specNode = (ids: IdMap, name: string) =>
  blockNode(ids, "spec", "specCore1", ids[name] ?? "", WRITTEN.spec);
const planNode = (ids: IdMap, task: string) =>
  blockNode(ids, "plan-md", "planCore1", task, WRITTEN.plan);
const checkNode = (ids: IdMap, id: string, version = 1) =>
  blockNode(
    ids,
    "verification-md",
    "verificationCore1",
    id,
    version === 1 ? WRITTEN.verification : WRITTEN.verification2,
    version
  );
const requirementNode = (ids: IdMap, id: string) =>
  blockNode(ids, "requirements-md", "requirementsCore1", id, WRITTEN.requirements);

/** The spec's blocks, each with the text of its excerpt. */
const SPEC_PARTS: readonly (readonly [name: string, excerpt: StubTreeName])[] = [
  ["specCore1Block0", "issue-header-layout-spec-heading"],
  ["specCore1Block1", "issue-header-layout-spec-intro"],
  ["specCore1Block2", "issue-header-layout-spec-ask-block"],
  ["specCore1Block3", "layout-stress-sign-in-question"],
  ["specCore1Block4", "issue-header-layout-spec-options-list"],
  ["specCore1Block5", "issue-header-layout-spec-cookie-item"],
  ["specCore1Block6", "issue-header-layout-spec-header-item"],
];

/** The spec and its blocks, which the server lists by block id: a random UUID each, so the edges
 *  are sorted by the state's ids as the server sorts them. */
const specPartsAnswer = (ids: IdMap) =>
  references({
    node: {
      kind: "artifact",
      id: ids.specCore1 ?? "",
      issue_key: "CORE-1",
      project: "CORE",
      ref: SPEC,
      made_by: [alice],
      made_at: WRITTEN.spec,
      changed_by: [alice],
      changed_at: WRITTEN.spec,
      parent: { kind: "issue", id: "CORE-1", ref: "dispatch://CORE-1" },
      parent_version: null,
    },
    edges: [...SPEC_PARTS]
      .sort(([a], [b]) => ((ids[a] ?? "") < (ids[b] ?? "") ? -1 : 1))
      .map(([name, excerpt]) =>
        withAskBlock(edge("part_of", specNode(ids, name), excerpt, WRITTEN.spec, null), ids)
      ),
  });

export const layoutStressIssueSpecParts = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-spec-parts",
  answer: specPartsAnswer,
  compare: [
    { kind: "length", pointer: "/edges" },
    ...each(specPartsAnswer(FIXED).body, "/edges/*/node/id", "value"),
    ...trees(specPartsAnswer(FIXED).body),
  ],
  minted: [
    "/node/made_at",
    "/node/changed_at",
    ...places(specPartsAnswer(FIXED).body, "/edges/*/created_at"),
    ...places(specPartsAnswer(FIXED).body, "/edges/*/node/made_at"),
    ...places(specPartsAnswer(FIXED).body, "/edges/*/node/changed_at"),
  ],
  path: "/api/v1/references",
  query: { kind: "part_of", to: SPEC },
});

/** A block's reference graph: the block with its own text, and the blocks that point at it, the
 *  newest first. */
function graphEntry(
  id: string,
  to: string,
  node: (ids: IdMap) => ReturnType<typeof blockNode>,
  text: StubTreeName,
  edges: (ids: IdMap) => ReturnType<typeof edge>[]
) {
  const answer = (ids: IdMap) =>
    references({ node: { ...node(ids), ...textWithTree("text", text) }, edges: edges(ids) });
  return defineGetEntry(layoutStressState, {
    id,
    answer,
    compare: [
      { kind: "value", pointer: "/node/id" },
      { kind: "length", pointer: "/edges" },
      ...each(answer(FIXED).body, "/edges/*/kind", "value"),
      ...each(answer(FIXED).body, "/edges/*/node/id", "value"),
      ...trees(answer(FIXED).body),
    ],
    minted: [
      "/node/made_at",
      "/node/changed_at",
      ...places(answer(FIXED).body, "/edges/*/created_at"),
      ...places(answer(FIXED).body, "/edges/*/source_seq"),
      ...places(answer(FIXED).body, "/edges/*/node/made_at"),
      ...places(answer(FIXED).body, "/edges/*/node/changed_at"),
    ],
    path: "/api/v1/references",
    query: (ids) => ({ to: to.replace("{block}", ids.specCore1Block1 ?? "") }),
  });
}

export const layoutStressIssueTaskT0 = graphEntry(
  "layout-stress-issue-task-t0",
  "dispatch://CORE-1/artifact/plan-md#b-t0",
  (ids) => planNode(ids, "t0"),
  "issue-header-layout-plan-task-t0",
  (ids) => [
    edge("needs", planNode(ids, "t1"), "issue-header-layout-plan-task-t1", WRITTEN.plan, 44),
  ]
);

export const layoutStressIssueTaskT1 = graphEntry(
  "layout-stress-issue-task-t1",
  "dispatch://CORE-1/artifact/plan-md#b-t1",
  (ids) => planNode(ids, "t1"),
  "issue-header-layout-plan-task-t1",
  () => []
);

export const layoutStressIssueRequirementR1 = graphEntry(
  "layout-stress-issue-requirement-r1",
  "dispatch://CORE-1/artifact/requirements-md#b-r1",
  (ids) => requirementNode(ids, "r1"),
  "issue-header-layout-requirement-r1",
  (ids) => [
    edge(
      "serves",
      checkNode(ids, "c-routes"),
      "issue-header-layout-check-routes-block",
      WRITTEN.verification,
      46
    ),
    edge("serves", planNode(ids, "t0"), "issue-header-layout-plan-task-t0", WRITTEN.plan, 44),
  ]
);

export const layoutStressIssueRequirementR2 = graphEntry(
  "layout-stress-issue-requirement-r2",
  "dispatch://CORE-1/artifact/requirements-md#b-r2",
  (ids) => requirementNode(ids, "r2"),
  "issue-header-layout-requirement-r2",
  (ids) => [
    edge(
      "serves",
      checkNode(ids, "c-long-path", 2),
      "issue-header-layout-check-long-path-block",
      WRITTEN.verification2,
      162
    ),
    edge(
      "serves",
      checkNode(ids, "c-ready"),
      "issue-header-layout-check-ready-block",
      WRITTEN.verification,
      46
    ),
    edge("serves", planNode(ids, "t1"), "issue-header-layout-plan-task-t1", WRITTEN.plan, 44),
  ]
);

/** The spec's opening paragraph, which the decision `d1` shapes: the decision's paragraph names
 *  its address, and the decision's `shaped` attribute ties the decision to it. */
export const layoutStressIssueSpecIntro = graphEntry(
  "layout-stress-issue-spec-intro",
  `${SPEC}#b-{block}`,
  (ids) => specNode(ids, "specCore1Block1"),
  "issue-header-layout-spec-intro",
  (ids) => {
    const choicesBlock = (blockId: string) =>
      blockNode(ids, "choices-md", "choicesCore1", blockId, WRITTEN.choices, 1, seedSession);
    return [
      edge(
        "mentions",
        choicesBlock(ids.choicesCore1Paragraph ?? ""),
        "issue-header-layout-decision-paragraph",
        WRITTEN.choices,
        47,
        { specCore1Block1: ids.specCore1Block1 ?? "" }
      ),
      withShapedBlock(
        edge("shaped", choicesBlock("d1"), "layout-stress-decision-block", WRITTEN.choices, 47),
        ids
      ),
    ];
  }
);

/** What the refs of the documents' chips name: the checks, the spec decision, CORE-2 and the four
 *  children, in the order the page asks for them. */
const targetsAnswer = (ids: IdMap) => {
  const checkTarget = (id: string, name: string) => ({
    ref: `dispatch://CORE-1/artifact/verification-md#b-${id}`,
    kind: "block",
    name: displayText(`issue-header-layout-check-${name}-block` as StubTreeName).markdown,
    gone: false,
    text_tree: displayTree(`issue-header-layout-check-${name}` as StubTreeName),
  });
  const issueTarget = (key: string, name: string, status: string) => ({
    ref: `dispatch://${key}`,
    kind: "issue",
    name,
    gone: false,
    status,
  });
  return referenceTargets({
    targets: [
      checkTarget("c-long-path", "long-path"),
      checkTarget("c-ready", "ready"),
      checkTarget("c-routes", "routes"),
      {
        ref: `dispatch://CORE-1/ask/${ids.askCore1}`,
        kind: "ask",
        name: signIn().question,
        gone: false,
        author: alice,
      },
      issueTarget("CORE-2", WORKSPACE_TITLES.child, "triage"),
      // The seed moves the even children to work and the odd ones to the next queue.
      ...[1, 2, 3, 4].map((child) =>
        issueTarget(
          `CORE-${6216 + child}`,
          childTitle(child),
          child % 2 === 0 ? "in_progress" : "todo"
        )
      ),
    ],
  });
};

export const layoutStressIssueTargets = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-targets",
  answer: targetsAnswer,
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/reference-targets",
  query: (ids) => ({
    ref: [
      "dispatch://CORE-1/artifact/verification-md#b-c-long-path",
      "dispatch://CORE-1/artifact/verification-md#b-c-ready",
      "dispatch://CORE-1/artifact/verification-md#b-c-routes",
      `dispatch://CORE-1/ask/${ids.askCore1}`,
      "dispatch://CORE-2",
      "dispatch://CORE-6217",
      "dispatch://CORE-6218",
      "dispatch://CORE-6219",
      "dispatch://CORE-6220",
    ],
  }),
});

export const layoutStressIssueSpecIntroTarget = defineGetEntry(layoutStressState, {
  id: "layout-stress-issue-spec-intro-target",
  answer: (ids) =>
    referenceTargets({
      targets: [
        {
          ref: `${SPEC}#b-${ids.specCore1Block1}`,
          kind: "block",
          name: displayText("issue-header-layout-spec-intro").markdown,
          gone: false,
          text_tree: displayTree("issue-header-layout-spec-intro"),
        },
      ],
    }),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/reference-targets",
  query: (ids) => ({ ref: `${SPEC}#b-${ids.specCore1Block1}` }),
});

// --- The live view -------------------------------------------------------------------------

/** The issue's Legion view: no Legion is configured for CORE, so the page draws no Legion block. */
export const layoutStressIssueLegion = defineLiveEntry(layoutStressState, {
  id: "layout-stress-issue-legion",
  answer: () => liveLegionIssue(),
  compare: [
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/body/issue" },
    { kind: "value", pointer: "/0/body/configured" },
    { kind: "value", pointer: "/0/body/state" },
  ],
  minted: ["/0/sub", "/0/seq", "/0/changed_at", "/0/revs"],
  request: () => ({
    subscribe: {
      type: "subscribe",
      sub: "legion-issue-1",
      view: { kind: "legion_issue", issue: "CORE-1" },
    },
    principal: { kind: "user", login: "alice" },
  }),
});

export const layoutStressIssueTabsInventory: readonly InventoryEntry[] = [
  documentEntry("spec", "specCore1"),
  documentEntry("plan", "planCore1"),
  documentEntry("verification", "verificationCore1"),
  blocksEntry("spec", "specCore1"),
  blocksEntry("plan", "planCore1"),
  blocksEntry("verification", "verificationCore1"),
  layoutStressIssueSpecTextWithBlocks,
  textEntry("spec", "specCore1"),
  textEntry("plan", "planCore1"),
  textEntry("verification", "verificationCore1"),
  layoutStressIssueArtifacts,
  layoutStressIssueSummary,
  layoutStressIssueReads,
  layoutStressIssueSpecRead,
  layoutStressIssueOpenAsks,
  layoutStressIssueDecisions,
  layoutStressIssueResults,
  layoutStressIssueSteps,
  layoutStressIssueCoverage,
  layoutStressIssueMap,
  layoutStressIssueCollaborators,
  layoutStressIssueDecisionComments,
  layoutStressIssueUnreadReplies,
  layoutStressIssueReferences,
  layoutStressIssueSpecParts,
  layoutStressIssueTaskT0,
  layoutStressIssueTaskT1,
  layoutStressIssueRequirementR1,
  layoutStressIssueRequirementR2,
  layoutStressIssueSpecIntro,
  layoutStressIssueTargets,
  layoutStressIssueSpecIntroTarget,
  layoutStressIssueLegion,
];
