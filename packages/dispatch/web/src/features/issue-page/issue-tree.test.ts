import { beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactElement, type ReactNode } from "react";
import { countEngineParses } from "../../__tests__/display-trees";
import type {
  Artifact,
  ArtifactBlock,
  Ask,
  AskResolution,
  BlockAttributeValue,
  CheckBlock,
  CheckResult,
  Comment,
  CommentWithTrees,
  Decision,
  DecisionEntry,
  DecisionLink,
  DisplayTree,
  IssueCheckResults,
  IssueChild,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  Message,
  MessageRead,
  ReferenceTarget,
  RequirementCoverage,
} from "../../api/types";
import { storedReading } from "../decision-card/stored-reading";
import { withEntries } from "../issue/decision-entries";
import { askResolutionBadge } from "../refs/actor";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { usePlainHeadline } from "../refs/plain-text";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { parseNodeReference } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { wordsOf } from "../refs/tree-fragment";
import { chipName, drawnLine, FIRST_LINE_LIMIT, firstLineOf } from "./first-line";
import { historyItem } from "./issue-address";
import {
  buildIssueTree,
  lineWordsRaw,
  type NodeChip,
  nodeWords,
  type TreeNode,
} from "./issue-tree";
import { useNodeLine } from "./node-line";
import { NODE_TYPE_NAMES, nodeStateWord, PRESET_NAMES } from "./page-words";
import { filterSignals, presetView } from "./presets";
import {
  nameOf,
  namesOf,
  nodeLineOf,
  Publisher,
  projectedNames,
  publishedNames,
  publishingNames,
} from "./projection-fixture";
import { knownIssueKeys, rowReferences, rowReferenceWords } from "./row-references";
import { SENTENCE_TABLE } from "./sentence-table";
import { blockNodeId, checkStanding, nodeIdOf } from "./statement-rules";
import { targetNaming, treeContext } from "./target-naming";
import { treeRows } from "./tree-fold";
import { decisionBehind, nodesInOrder } from "./tree-keys";
import {
  statementCounts,
  statementStandings,
  verificationReading,
} from "./verification-filter/statement-state";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function drawnChip(chip: NodeChip): Omit<NodeChip, "reading"> & { readonly name: string } {
  const { reading: _reading, ...fields } = chip;
  return { ...fields, name: nameOf(chip) };
}

const KEY = "CORE-1";
const SPEC = "spec";
const VERIFICATION = "verification-md";

function artifact(id: string, slug: string, name: string, primary = false): Artifact {
  return {
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: KEY,
    kind: "doc",
    name,
    primary,
    project: "CORE",
    ref_key: `artifact:${id}`,
    session_id: null,
    slug,
    versions: [],
  };
}

function issueDetails(artifacts: readonly Artifact[]): IssueDetails {
  return {
    advances: [],
    advances_revision: 0,
    artifacts: [...artifacts],
    assignee: null,
    blocked_by: [],
    needs: [],
    children: [],
    claim: null,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    design_gates: [],
    due_date: null,
    external_links: [],
    key: KEY,
    labels: [],
    last_seq: 1,
    number: 1,
    open_asks: [],
    parent: null,
    plan_artifact_id: "",
    decisions_artifact_id: "",
    primary_artifact_id: artifacts.find((one) => one.primary)?.id ?? "",
    verification_artifact_id: "",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    project: "CORE",
    progress: { children: null, tasks: null },
    rank: "U",
    referenced_by_count: 0,
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    holder_state: null,
    last_seen: null,
    takeable_at: null,
    status: "todo",
    title: "The issue page draws one ordered body",
    updated_at: "2026-11-05T00:00:00Z",
  };
}

function block(
  id: string,
  type: string,
  pointers: Readonly<Record<string, string>> = {}
): ArtifactBlock {
  const attributes: BlockAttributeValue[] = Object.entries(pointers).map(([name, value]) => ({
    kind: "block[]",
    name,
    value,
  }));
  return {
    attributes,
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type,
  };
}

function requirement(id: string, text: string, gaps: readonly string[] = []): RequirementCoverage {
  return {
    block_id: id,
    checks: 0,
    gaps: [...gaps],
    plan_tasks: 0,
    ref: `dispatch://${KEY}/spec#b-${id}`,
    text,
  };
}

function coverage(requirements: readonly RequirementCoverage[]): IssueCoverage {
  return {
    gaps: requirements.flatMap((one) => one.gaps ?? []),
    has_plan: false,
    issue: KEY,
    requirements: [...requirements],
    spec_artifact_id: "artifact-spec",
  };
}

const RESULT_COMMIT = "c".repeat(40);

function recorded(
  id: string,
  negativeControl: string,
  extra: Partial<CheckResult> = {}
): CheckResult {
  return {
    actor: { id: "tester", kind: "session" },
    check_artifact_id: "artifact-verification",
    check_block_id: "c1",
    check_issue_key: KEY,
    check_sha256: "sum",
    check_version: 1,
    check_words_moved: false,
    commit_sha: RESULT_COMMIT,
    commit_stands: { answer: "at_basis" },
    created_at: "2026-11-05T00:00:00Z",
    excluded: 0,
    failed: 0,
    id,
    issue_key: KEY,
    negative_control: negativeControl,
    observed: `What result ${id} saw.`,
    role: "",
    run: "",
    screenshots: [],
    session: "session-1",
    skipped: 0,
    surface: "",
    verdict: "pass",
    ...extra,
  };
}

function checkedResults(
  blocks: readonly {
    blockId: string;
    payload?: Partial<CheckBlock>;
    results: readonly CheckResult[];
  }[]
): IssueCheckResults {
  const checks: CheckBlock[] = blocks.map((one) => ({
    artifact_id: "artifact-verification",
    block_id: one.blockId,
    compared_with: [{ commit: RESULT_COMMIT, kind: "pull_request", pull_request: 7 }],
    issue_key: KEY,
    negative_control: "",
    pass_stands: { answer: "yes", roles: ["tester"] },
    ref: `dispatch://${KEY}/artifact/${VERIFICATION}#b-${one.blockId}`,
    results: [...one.results],
    run: "bun test",
    sha256: "sum",
    surface: "cli",
    text: `Check ${one.blockId} of the redesign.`,
    version: 1,
    when: "before_merge",
    ...one.payload,
  }));
  return { checks, issue: KEY, verification_artifact_id: "artifact-verification" };
}

function decisionText(blockId: string, own: string): string {
  return `:::decision{#${blockId}}\n${own}\n:::\n`;
}

function decisionReading(blockId: string, own: DisplayTree): DisplayTree {
  return { content: [{ attrs: { blockId }, content: own.content, type: "decision" }], type: "doc" };
}

function decision(
  blockId: string,
  text: string,
  shaped: readonly string[],
  reading?: DisplayTree
): Decision & { readonly links: NonNullable<Decision["links"]> } {
  return {
    asks: [],
    block_id: blockId,
    changed_at: null,
    changed_version: 1,
    heading: text,
    kept: null,
    kind: "agent",
    links: shaped.map((one) => ({
      changed_since_tie: false,
      created_at: "2026-11-05T00:00:00Z",
      created_version: 1,
      from_block: blockId,
      stale: false,
      to: {
        block_id: one,
        changed_at: null,
        changed_by: null,
        id: "artifact-spec",
        kind: "block",
        made_at: null,
        made_by: null,
        parent: null,
        parent_version: null,
        ref: `dispatch://${KEY}/spec#b-${one}`,
      },
    })),
    ref: `dispatch://${KEY}/spec#b-${blockId}`,
    replaced: false,
    text: decisionText(blockId, text),
    ...(reading === undefined ? {} : { text_tree: decisionReading(blockId, reading) }),
    text_sha256: "sum",
    unsure: false,
    waiting_review: false,
  };
}

function entryOf(
  decision: Decision,
  document: Pick<Artifact, "id" | "ref_key"> = {
    id: "artifact-spec",
    ref_key: "artifact:artifact-spec",
  }
): DecisionEntry {
  const node = `${document.ref_key}#${decision.block_id}`;
  return {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: decision.changed_at,
    changed_version: decision.changed_version,
    decided_by: { id: "planner", kind: "session" },
    declined: false,
    declined_note: null,
    document: {
      artifact_id: document.id,
      block: node,
      block_id: decision.block_id,
      ref: decision.ref.slice(0, decision.ref.indexOf("#")),
    },
    from_ask: decision.kind === "person" ? [] : (decision.asks ?? []),
    kept: decision.kept,
    kept_by: decision.kept?.kept_by ?? null,
    kept_text_sum: decision.kept === null ? null : decision.text_sha256,
    kind: "agent",
    multiple: null,
    node: { id: node, kind: "block" },
    options: null,
    question: null,
    readings: [],
    ref: decision.ref,
    replaced: decision.replaced,
    resolution: null,
    selected: null,
    shaped: decision.links,
    text: decision.text,
    text_sha256: decision.text_sha256,
    ...(decision.text_tree === undefined ? {} : { text_tree: decision.text_tree }),
    uncertainty: decision.unsure ? "high" : null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: decision.waiting_review,
  };
}

function decisions(made: readonly Decision[]): IssueDecisions {
  return {
    decisions: [],
    document: null,
    entries: made.map((one) => entryOf(one)),
    open_questions: [],
  };
}

function linkTo(ref: string, kind: DecisionLink["to"]["kind"]): DecisionLink {
  return {
    changed_since_tie: false,
    created_at: "2026-11-05T00:00:00Z",
    created_version: 1,
    from_block: "d1",
    stale: false,
    to: {
      changed_at: null,
      changed_by: null,
      id: ref,
      kind,
      made_at: null,
      made_by: null,
      parent: null,
      parent_version: null,
      ref,
    },
  };
}

function nodeOf(root: TreeNode, id: string): TreeNode | undefined {
  if (root.id === id) return root;
  for (const child of root.children) {
    const found = nodeOf(child, id);
    if (found !== undefined) return found;
  }
  return undefined;
}

function placementsOf(root: TreeNode, id: string): { parent: string; node: TreeNode }[] {
  const found: { parent: string; node: TreeNode }[] = [];
  const walk = (node: TreeNode): void => {
    for (const child of node.children) {
      if (child.id === id) found.push({ node: child, parent: node.id });
      walk(child);
    }
  };
  walk(root);
  return found;
}

function depthOf(node: TreeNode): number {
  return 1 + Math.max(0, ...node.children.map(depthOf));
}

function question(id: string, extra: Partial<Ask> = {}): Ask {
  return {
    anchor: null,
    answer: null,
    author: { id: "planner", kind: "session" },
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    block_id: null,
    created_at: "2026-11-05T00:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: `Question ${id}?`,
    state: "open",
    urgency: "med",
    ...extra,
  };
}

function comment(id: string, createdAt: string): Comment {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body: `Comment ${id}.`,
    created_at: createdAt,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id,
    issue_key: KEY,
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

function thread(id: string, createdAt: string): MessageRead {
  const message: Message = {
    author: { id: "bob", kind: "user" },
    body: `Message ${id}.`,
    broadcast_id: null,
    created_at: createdAt,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id,
    in_reply_to: null,
    issue_key: KEY,
    reply_block: null,
    target: null,
  };
  return { message, replies: [] };
}

test("a check that serves two requirements is drawn under both", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first."), requirement("r2", "The second.")]),
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement"), block("r2", "requirement")] },
      {
        artifactId: checks.id,
        blocks: [
          block("c1", "check", {
            serves: `dispatch://${KEY}/spec#b-r1 dispatch://${KEY}/spec#b-r2`,
          }),
        ],
      },
    ],
    issue: issueDetails([spec, checks]),
    targets: [
      {
        gone: false,
        kind: "block",
        name: ":::check{#c1}\nThe tree draws both requirements.\n:::",
        ref: `dispatch://${KEY}/artifact/${VERIFICATION}#b-c1`,
      },
    ],
  });

  const drawn = placementsOf(root, blockNodeId(VERIFICATION, "c1"));
  expect(drawn.map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "r1"),
    blockNodeId(SPEC, "r2"),
  ]);
  expect(drawn.map((one) => one.node.transcluded)).toEqual([false, true]);
  expect(drawn[0]?.node.alsoUnder.map((chip) => chip.ref)).toEqual([`dispatch://${KEY}/spec#b-r2`]);
  expect(drawn[1]?.node.alsoUnder.map((chip) => chip.ref)).toEqual([`dispatch://${KEY}/spec#b-r1`]);
  expect(drawn.map((one) => one.node.text)).toEqual([
    "The tree draws both requirements.",
    "The tree draws both requirements.",
  ]);
});

test("a requirement no decision shaped sits under the issue as a node nothing explains", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "Nothing explains this.", ["r1 has no check"])]),
    decisions: decisions([decision("d1", "Shapes nothing.", [])]),
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement"), block("d1", "decision")] },
    ],
    issue: issueDetails([spec]),
  });

  expect(placementsOf(root, blockNodeId(SPEC, "r1")).map((one) => one.parent)).toEqual([KEY]);
  expect(nodeOf(root, blockNodeId(SPEC, "r1"))?.gaps).toEqual(["no_check"]);
  const settled = blockNodeId(SPEC, "d1");
  expect(placementsOf(root, settled).map((one) => one.parent)).toEqual([KEY]);
});

test("a decision the model marks unsure is marked so, and one it does not is not", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const root = buildIssueTree({
    decisions: decisions([
      { ...decision("d1", "Fold to the frontier.", []), unsure: true },
      decision("d2", "Name every state.", []),
    ]),
    issue: issueDetails([spec]),
  });

  expect(nodeOf(root, blockNodeId(SPEC, "d1"))?.unsure).toBe(true);
  expect(nodeOf(root, blockNodeId(SPEC, "d2"))?.unsure).toBeUndefined();
});

test("a `from` and a `shaped` that disagree place by `from` and draw the gap", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const root = buildIssueTree({
    coverage: coverage([
      requirement("r-origin", "The requirement the other one came from."),
      requirement("r-shaped", "The requirement the decision claims."),
    ]),
    decisions: decisions([decision("d1", "Shapes the second.", ["r-shaped"])]),
    documents: [
      {
        artifactId: spec.id,
        blocks: [
          block("r-origin", "requirement"),
          block("r-shaped", "requirement", { from: `dispatch://${KEY}/spec#b-r-origin` }),
          block("d1", "decision", { shaped: `dispatch://${KEY}/spec#b-r-shaped` }),
        ],
      },
    ],
    issue: issueDetails([spec]),
  });

  expect(placementsOf(root, blockNodeId(SPEC, "r-shaped")).map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "r-origin"),
  ]);
  expect(nodeOf(root, blockNodeId(SPEC, "r-shaped"))?.gaps).toEqual(["shaped_disagreement"]);
  expect(nodeOf(root, blockNodeId(SPEC, "d1"))?.chips.map((chip) => chip.ref)).toEqual([
    `dispatch://${KEY}/spec#b-r-shaped`,
  ]);
});

test("a requirement linked by the decision its `from` names draws no gap; another decision does", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const treeOf = (shapers: readonly Decision[]): TreeNode =>
    buildIssueTree({
      coverage: coverage([requirement("r1", "The requirement the first decision made.")]),
      decisions: decisions(shapers),
      documents: [
        {
          artifactId: spec.id,
          blocks: [
            block("r1", "requirement", { from: `dispatch://${KEY}/spec#b-d1` }),
            block("d1", "decision"),
            block("d2", "decision"),
          ],
        },
      ],
      issue: issueDetails([spec]),
    });
  const origin = decision("d1", "Makes the requirement.", ["r1"]);
  const statement = blockNodeId(SPEC, "r1");

  expect(nodeOf(treeOf([origin]), statement)?.gaps).toEqual([]);
  const other = decision("d2", "Says it shaped the requirement too.", ["r1"]);
  expect(nodeOf(treeOf([origin, other]), statement)?.gaps).toEqual(["shaped_disagreement"]);
  expect(placementsOf(treeOf([origin]), statement).map((one) => one.parent)).toEqual([KEY]);
});

test("a pointer whose target is gone is drawn as a chip that says so", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const gone = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first.")]),
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement")] },
      {
        artifactId: plan.id,
        blocks: [block("t1", "plan_task", { needs: gone, serves: `dispatch://${KEY}/spec#b-r1` })],
      },
    ],
    issue: issueDetails([spec, plan]),
    targets: [
      { gone: true, kind: "block", name: "", ref: gone },
      {
        gone: false,
        kind: "block",
        name: "Task 1 of the redesign is one step of the build.",
        ref: `dispatch://${KEY}/artifact/plan-md#b-t1`,
      },
    ],
  });

  const task = nodeOf(root, blockNodeId("plan-md", "t1"));
  expect(task?.text).toBe("Task 1 of the redesign is one step of the build.");
  expect(task?.chips.map(drawnChip)).toEqual([
    { answered: true, gone: true, label: "needs", name: "", ref: gone },
  ]);
});

test("a chip of an ambiguous short reference says so, and a gone target's chip does not", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const ambiguous = `dispatch://${KEY}/artifact/plan-md#b-abcd1234`;
  const gone = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const root = buildIssueTree({
    documents: [
      {
        artifactId: plan.id,
        blocks: [block("t1", "plan_task", { needs: `${ambiguous} ${gone}` })],
      },
    ],
    issue: issueDetails([spec, plan]),
    targets: [
      { ambiguous: true, gone: true, kind: "block", name: "", ref: ambiguous },
      { gone: true, kind: "block", name: "", ref: gone },
    ],
  });

  expect(nodeOf(root, blockNodeId("plan-md", "t1"))?.chips.map(drawnChip)).toStrictEqual([
    { ambiguous: true, answered: true, gone: true, label: "needs", name: "", ref: ambiguous },
    { answered: true, gone: true, label: "needs", name: "", ref: gone },
  ]);
});

test("the page publishes an ambiguous short reference as ambiguous, and a gone target as gone", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const ambiguous = `dispatch://${KEY}/artifact/plan-md#b-abcd1234`;
  const gone = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const named = "dispatch://CORE-7";
  const title = "Read the names once";
  const reads = {
    documents: [
      {
        artifactId: plan.id,
        blocks: [block("t1", "plan_task", { needs: `${ambiguous} ${gone}` })],
      },
    ],
    issue: issueDetails([spec, plan]),
    targets: [
      { ambiguous: true, gone: true, kind: "block", name: "", ref: ambiguous },
      { gone: true, kind: "block", name: "", ref: gone },
      { gone: false, kind: "issue", name: title, ref: named, status: "in_progress" },
    ] satisfies ReferenceTarget[],
  };

  const naming = targetNaming(reads);
  expect([...naming.ambiguous]).toEqual([ambiguous]);
  expect([...naming.gone]).toEqual([gone]);
  expect([...namesOf(reads)]).toEqual([[named, title]]);
  expect([...naming.statuses]).toEqual([[named, "in_progress"]]);
});

test("a typed block's row and a chip naming it carry its words, not its directive's source", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const verification = artifact("artifact-verification", VERIFICATION, "verification.md");
  const serves = `dispatch://${KEY}/spec#b-r1`;
  const needs = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first.")]),
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement")] },
      {
        artifactId: plan.id,
        blocks: [block("t0", "plan_task", { serves }), block("t1", "plan_task", { needs, serves })],
      },
      { artifactId: verification.id, blocks: [block("c1", "check", { serves })] },
    ],
    issue: issueDetails([spec, plan, verification]),
    targets: [
      {
        gone: false,
        kind: "block",
        name: `:::plan_task{#t0 serves="${serves}"}\nAdd the routes.\n:::`,
        ref: needs,
        text_tree: readingOf("Add the routes."),
      },
      {
        gone: false,
        kind: "block",
        name: `:::plan_task{#t1 serves="${serves}" needs="${needs}"}\nDraw the panel.\n:::`,
        ref: `dispatch://${KEY}/artifact/plan-md#b-t1`,
      },
      {
        gone: false,
        kind: "block",
        name: `:::check{#c1 serves="${serves}"}\nThe page loads in one second.\n\nOn a phone too.\n:::`,
        ref: `dispatch://${KEY}/artifact/${VERIFICATION}#b-c1`,
      },
    ],
  });

  expect(nodeOf(root, blockNodeId("plan-md", "t0"))?.text).toBe("Add the routes.");
  const task = nodeOf(root, blockNodeId("plan-md", "t1"));
  expect(task?.text).toBe("Draw the panel.");
  expect(task?.chips.map(nameOf)).toEqual(["Add the routes."]);
  expect(nodeOf(root, blockNodeId(VERIFICATION, "c1"))?.text).toBe(
    "The page loads in one second.\n\nOn a phone too."
  );
});

test("a chip of a block draws the first line of its reading, and a document's chip its role word", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const first = `dispatch://${KEY}/spec#b-r1`;
  const second = `dispatch://${KEY}/spec#b-r2`;
  const whole = `dispatch://${KEY}/spec`;
  const reading: DisplayTree = {
    content: [
      {
        content: [
          { marks: [{ type: "strong" }], text: "R2.", type: "text" },
          { text: " The second statement. It goes on.", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const statement = (tree?: DisplayTree): ReferenceTarget => ({
    gone: false,
    kind: "block",
    name: ":::requirement{#r2}\n**R2.** The second statement. It goes on.\n:::",
    ref: second,
    ...(tree === undefined ? {} : { text_tree: tree }),
  });
  const tied: Decision = {
    ...decision("d1", "Keep the spec as one document.", []),
    links: [
      {
        changed_since_tie: false,
        created_at: "2026-11-05T00:00:00Z",
        created_version: 1,
        from_block: "d1",
        stale: false,
        to: {
          changed_at: null,
          changed_by: null,
          id: spec.id,
          kind: "artifact",
          made_at: null,
          made_by: null,
          parent: null,
          parent_version: null,
          ref: whole,
        },
      },
    ],
  };
  const build = (member: ReferenceTarget) =>
    buildIssueTree({
      coverage: coverage([
        requirement("r1", "The first statement."),
        requirement("r2", "The second statement."),
      ]),
      decisions: decisions([tied]),
      documents: [
        { artifactId: spec.id, blocks: [block("r1", "requirement"), block("r2", "requirement")] },
        {
          artifactId: plan.id,
          blocks: [block("t1", "plan_task", { serves: `${first} ${second}` })],
        },
      ],
      issue: issueDetails([spec, plan]),
      targets: [member, { gone: false, kind: "artifact", name: "spec.md", ref: whole }],
    });
  const otherPlacement = (root: TreeNode) => {
    const chips = placementsOf(root, blockNodeId("plan-md", "t1"))[0]?.node.alsoUnder ?? [];
    expect(chips.map((chip) => chip.ref)).toEqual([second]);
    return chips[0] === undefined ? undefined : nameOf(chips[0]);
  };

  const root = build(statement(reading));
  const line = otherPlacement(root) ?? "";
  expect(line).not.toContain("**");
  expect(line).not.toContain(":::");
  expect(line).toBe("R2. The second statement.");
  expect(otherPlacement(build(statement()))).toBe(NODE_TYPE_NAMES.requirement);
  expect(
    nodeOf(root, blockNodeId(SPEC, "d1"))?.chips.map((chip) => ({
      name: nameOf(chip),
      ref: chip.ref,
    }))
  ).toEqual([{ name: PRESET_NAMES.spec, ref: whole }]);
});

test("a needs chip of a block the read sent no words for is named by its kind's word", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const bare = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const ruled = `dispatch://${KEY}/artifact/plan-md#b-t2`;
  const unread = `dispatch://${KEY}/artifact/plan-md#b-t3`;
  const foreign = "dispatch://CORE-2/artifact/plan-md#b-t9";
  const root = buildIssueTree({
    documents: [
      {
        artifactId: plan.id,
        blocks: [
          block("t0", "plan_task"),
          block("t1", "plan_task", { needs: `${bare} ${ruled} ${foreign} ${unread}` }),
          block("t2", "plan_task"),
          block("t3", "plan_task"),
        ],
      },
    ],
    issue: issueDetails([spec, plan]),
    targets: [
      { gone: false, kind: "block", name: ":::plan_task{#t0}\nAdd the routes.\n:::", ref: bare },
      {
        gone: false,
        kind: "block",
        name: ":::plan_task{#t1}\nDraw the panel.\n:::",
        ref: `dispatch://${KEY}/artifact/plan-md#b-t1`,
        text_tree: readingOf("Draw the panel."),
      },
      {
        gone: false,
        kind: "block",
        name: ":::plan_task{#t2}\n---\n:::",
        ref: ruled,
        text_tree: { content: [{ type: "horizontal_rule" }], type: "doc" },
      },
      { gone: false, kind: "block", name: ":::plan_task{#t9}\nShip it.\n:::", ref: foreign },
    ],
  });

  expect(nodeOf(root, blockNodeId("plan-md", "t1"))?.chips.map(drawnChip)).toEqual([
    {
      answered: true,
      gone: false,
      label: "needs",
      localNeedId: "plan-md#b-t0",
      name: NODE_TYPE_NAMES.plan_task,
      ref: bare,
    },
    {
      answered: true,
      gone: false,
      label: "needs",
      localNeedId: "plan-md#b-t2",
      name: NODE_TYPE_NAMES.plan_task,
      ref: ruled,
    },
    { answered: true, gone: false, label: "needs", name: "", ref: foreign },
    {
      answered: false,
      gone: false,
      label: "needs",
      localNeedId: "plan-md#b-t3",
      name: "",
      ref: unread,
    },
  ]);
});

test("a task needed by a pinned and an unpinned pointer is one needs chip", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const task = (id: string): string => `dispatch://${KEY}/artifact/plan-md#b-${id}`;
  const root = buildIssueTree({
    documents: [
      {
        artifactId: plan.id,
        blocks: [
          block("a1", "plan_task"),
          block("a2", "plan_task"),
          block("t1", "plan_task", { needs: `${task("a1")}@v1 ${task("a1")}` }),
          block("t2", "plan_task", { needs: `${task("a1")}@v1 ${task("a1")}@v2` }),
          block("t3", "plan_task", {
            needs: `${task("a2")} ${task("a1")}@v1 ${task("a2")}@v3 ${task("a1")}`,
          }),
        ],
      },
    ],
    issue: issueDetails([spec, plan]),
    targets: [
      {
        gone: false,
        kind: "block",
        name: ":::plan_task{#a1}\nAdd the routes.\n:::",
        ref: task("a1"),
        text_tree: readingOf("Add the routes."),
      },
      {
        gone: false,
        kind: "block",
        name: ":::plan_task{#a1}\nAdd the old routes.\n:::",
        ref: `${task("a1")}@v1`,
        text_tree: readingOf("Add the old routes."),
      },
    ],
  });
  const needs = (id: string) =>
    nodeOf(root, blockNodeId("plan-md", id))?.chips.map((chip) => ({
      label: chip.label,
      name: nameOf(chip),
      ref: chip.ref,
    }));

  expect(needs("t1")).toEqual([{ label: "needs", name: "Add the routes.", ref: task("a1") }]);
  expect(needs("t2")).toEqual([
    { label: "needs", name: "Add the old routes.", ref: `${task("a1")}@v1` },
  ]);
  expect(needs("t3")).toEqual([
    { label: "needs", name: "", ref: task("a2") },
    { label: "needs", name: "Add the routes.", ref: task("a1") },
  ]);
});

test("need chips keep one resolved edge only within their own document", () => {
  const spec = artifact("artifact-spec", "primary-md", "primary.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const alias = `dispatch://${KEY}/spec#b-build`;
  const artifactRef = `dispatch://${KEY}/artifact/${spec.slug}#b-build`;
  const other = `dispatch://${KEY}/artifact/plan-md#b-build`;
  const foreign = `dispatch://CORE-2/artifact/${spec.slug}#b-build`;
  const root = buildIssueTree({
    documents: [
      {
        artifactId: spec.id,
        blocks: [
          block("build", "plan_task"),
          block("uses-alias", "plan_task", { needs: alias }),
          block("consume", "plan_task", {
            needs: `${alias}@v1 ${artifactRef} ${other} ${foreign}`,
          }),
        ],
      },
      {
        artifactId: plan.id,
        blocks: [block("build", "plan_task"), block("uses-spec", "plan_task", { needs: alias })],
      },
    ],
    issue: issueDetails([spec, plan]),
  });
  const chips = (slug: string, id: string) =>
    nodeOf(root, blockNodeId(slug, id))?.chips.map((chip) => [chip.ref, chip.localNeedId]);
  expect(chips(spec.slug, "uses-alias")).toEqual([[alias, blockNodeId(spec.slug, "build")]]);
  expect(chips(spec.slug, "consume")).toEqual([
    [artifactRef, blockNodeId(spec.slug, "build")],
    [other, undefined],
    [foreign, undefined],
  ]);
  expect(chips("plan-md", "uses-spec")).toEqual([[alias, undefined]]);
});

test("a chip naming an ask, a comment or a message draws its citation, an issue its title", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const marked = "**Hold** the `deploy` until [the plan](https://example.com/plan) lands";
  const issueRef = "dispatch://CORE-7";
  const title = "Load __init__.py first";
  const words = { ask: "question", comment: "comment", message: "message" } as const;
  for (const kind of ["ask", "comment", "message"] as const) {
    const ref = `dispatch://${KEY}/${kind}/${kind}-9`;
    const reads = {
      decisions: decisions([
        {
          ...decision("d1", "Keep it.", []),
          links: [linkTo(ref, kind), linkTo(issueRef, "issue")],
        },
      ]),
      issue: issueDetails([spec]),
      targets: [
        { author: { id: "alice", kind: "user" }, gone: false, kind, name: marked, ref },
        { gone: false, kind: "issue", name: title, ref: issueRef },
      ],
    };
    const chips = nodeOf(buildIssueTree(reads), blockNodeId(SPEC, "d1"))?.chips;
    const citation = `${KEY} · ${words[kind]} by alice`;
    expect(
      chips?.map((chip) => ({ name: nameOf(chip), ref: chip.ref })),
      kind
    ).toEqual([
      { name: citation, ref },
      { name: title, ref: issueRef },
    ]);
    expect([...namesOf(reads)], kind).toEqual([
      [ref, citation],
      [issueRef, title],
    ]);
  }
});

test("a tree of one level and a tree of six are both drawn", () => {
  const alone = buildIssueTree({ issue: issueDetails([]) });
  expect(depthOf(alone)).toBe(1);
  expect(alone.children).toEqual([]);
  expect(alone.held).toBe(0);

  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const deep = [1, 2, 3, 4, 5];
  const root = buildIssueTree({
    coverage: coverage(deep.map((at) => requirement(`r${at}`, `Requirement ${at}.`))),
    documents: [
      {
        artifactId: spec.id,
        blocks: deep.map((at) =>
          at === 1
            ? block("r1", "requirement")
            : block(`r${at}`, "requirement", { from: `dispatch://${KEY}/spec#b-r${at - 1}` })
        ),
      },
    ],
    issue: issueDetails([spec]),
  });

  expect(depthOf(root)).toBe(6);
  expect(root.held).toBe(5);
  expect(nodeOf(root, blockNodeId(SPEC, "r5"))?.children).toEqual([]);
  expect(placementsOf(root, blockNodeId(SPEC, "r5")).map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "r4"),
  ]);
});

test("a first line ends at a sentence, at a word, or at the limit where there is no word", () => {
  expect(firstLineOf("One sentence. And another.")).toEqual({
    cut: true,
    line: "One sentence.",
    sentence: true,
  });
  const long =
    "Every property of the issue that carries a value is visible at every width the page draws, " +
    "with no control opened and no sideways scroll. The right-hand panel holds the rest.";
  const first = firstLineOf(long);
  expect(first.cut).toBe(true);
  expect(first.line.length).toBeLessThanOrEqual(100);
  expect(long.startsWith(first.line)).toBe(true);
  expect(long.charAt(first.line.length)).toBe(" ");
  expect(firstLineOf("Short enough.")).toEqual({
    cut: false,
    line: "Short enough.",
    sentence: true,
  });
  expect(firstLineOf("")).toEqual({ cut: false, line: "", sentence: false });

  const unbroken = "a".repeat(FIRST_LINE_LIMIT + 20);
  expect(firstLineOf(unbroken)).toEqual({
    cut: true,
    line: "a".repeat(FIRST_LINE_LIMIT),
    sentence: false,
  });
  const atTheEdge = `${"a".repeat(FIRST_LINE_LIMIT)} tail`;
  expect(firstLineOf(atTheEdge)).toEqual({
    cut: true,
    line: "a".repeat(FIRST_LINE_LIMIT),
    sentence: false,
  });
});

test("a first line ends where every row of the sentence table ends its first sentence", () => {
  for (const row of SENTENCE_TABLE) {
    expect(row.text.length, `${row.id} is under the line's limit`).toBeLessThanOrEqual(
      FIRST_LINE_LIMIT
    );
    if (row.first === undefined) continue;
    expect(firstLineOf(row.text).line, row.id).toBe(row.first);
  }
});

test("a node that opens with a list draws its first item's words, never the whole list's", () => {
  expect(lineWordsRaw({ text: "- Keep the old page\n- Then drop it" })).toBe("Keep the old page");
  expect(lineWordsRaw({ text: "1. Keep the old page\n2. Then drop it" })).toBe("Keep the old page");
});

test("a first line cut at the limit never ends inside a surrogate pair", () => {
  const face = "\u{1F600}";
  const line = firstLineOf(`a${face.repeat(75)}`);
  expect(line).toEqual({ cut: true, line: `a${face.repeat(49)}`, sentence: false });
  const last = line.line.charCodeAt(line.line.length - 1);
  expect(last >= 0xd800 && last <= 0xdbff).toBe(false);
  expect(decodeURIComponent(encodeURIComponent(line.line))).toBe(line.line);
  expect(firstLineOf(face.repeat(75))).toEqual({
    cut: true,
    line: face.repeat(50),
    sentence: false,
  });
});

test("a leading label is no sentence end", () => {
  expect(firstLineOf("R1. Draw the tree from one read. Then the rest.")).toEqual({
    cut: true,
    line: "R1. Draw the tree from one read.",
    sentence: true,
  });
  expect(firstLineOf("12. Twelve.")).toEqual({ cut: false, line: "12. Twelve.", sentence: true });
  expect(firstLineOf("t3. Cut the patch.").line).toBe("t3. Cut the patch.");
  expect(firstLineOf("1.2. Nested.").line).toBe("1.2. Nested.");
  expect(firstLineOf("Mr. Smith went home.").line).toBe("Mr.");
  expect(firstLineOf("R1234. Six.").line).toBe("R1234.");
  expect(firstLineOf("1.2.3. Six.").line).toBe("1.2.3.");

  const long = firstLineOf(`R1. ${"word ".repeat(30)}`);
  expect(long.line.length).toBeLessThanOrEqual(100);
  expect(long.line.startsWith("R1. ")).toBe(true);
  expect(long.cut).toBe(true);
  expect(drawnLine(long).endsWith("…")).toBe(true);
  expect(firstLineOf(`R1. ${"a".repeat(200)}`)).toEqual({
    cut: true,
    line: `R1. ${"a".repeat(96)}`,
    sentence: false,
  });
});

test("a first line draws its ellipsis only where the cut ended inside a sentence", () => {
  expect(drawnLine({ cut: true, line: "Thread 1 opens here.", sentence: true })).toBe(
    "Thread 1 opens here."
  );
  expect(drawnLine(firstLineOf("Thread 1 opens here. Thread 2 follows."))).toBe(
    "Thread 1 opens here."
  );
  const inside = firstLineOf(`${"word ".repeat(30)}and the end.`);
  expect(inside.cut).toBe(true);
  expect(drawnLine(inside)).toBe(`${inside.line}…`);
  expect(drawnLine({ cut: false, line: "No mark at its end", sentence: false })).toBe(
    "No mark at its end"
  );
  expect(drawnLine(firstLineOf(`${"x".repeat(99)}.yyyy more words here`)).endsWith("…")).toBe(true);
});

test("a first line cut after the author's own ellipsis draws no second one", () => {
  const words = `${"word ".repeat(19)}wait…`;
  const trailing = firstLineOf(`${words} and then more words follow here.`);
  expect(trailing).toEqual({ cut: true, line: words, sentence: false });
  expect(drawnLine(trailing)).toBe(words);
  expect(drawnLine({ cut: true, line: "Hold on, wait…", sentence: false })).toBe("Hold on, wait…");
  const plain = firstLineOf(`${"word ".repeat(30)}and the end.`);
  expect(plain.sentence).toBe(false);
  expect(drawnLine(plain)).toBe(`${plain.line}…`);
});

test("a node's one line is cut from its first block, so a heading is never run into its body", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const text = "## Keep it\n\nKeep the model pure.";
  const reading: DisplayTree = {
    content: [
      { attrs: { level: 2 }, content: [{ text: "Keep it", type: "text" }], type: "heading" },
      { content: [{ text: "Keep the model pure.", type: "text" }], type: "paragraph" },
    ],
    type: "doc",
  };
  const needs = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const root = buildIssueTree({
    decisions: decisions([decision("d1", text, [], reading), decision("d2", text, [])]),
    documents: [{ artifactId: plan.id, blocks: [block("t1", "plan_task", { needs })] }],
    issue: issueDetails([spec, plan]),
    targets: [
      {
        gone: false,
        kind: "block",
        name: `:::plan_task{#t0}\n${text}\n:::`,
        ref: needs,
        text_tree: reading,
      },
    ],
  });

  const read = nodeOf(root, blockNodeId(SPEC, "d1"));
  expect(read?.tree).toEqual(reading);
  expect(read === undefined ? "" : nodeWords(read)).toBe("Keep it Keep the model pure.");
  const line = read === undefined ? "" : nodeLineOf(read);
  expect(line).toBe("Keep it");
  expect(firstLineOf(line)).toEqual({ cut: false, line: "Keep it", sentence: false });
  expect(drawnLine(firstLineOf(line))).toBe("Keep it");
  const stored = nodeOf(root, blockNodeId(SPEC, "d2"));
  expect(stored?.tree).toBeUndefined();
  expect(stored?.text).toBe(`${text}\n`);
  expect(stored === undefined ? "" : nodeLineOf(stored)).toBe("Keep it");
  expect(nodeOf(root, blockNodeId("plan-md", "t1"))?.chips.map(nameOf)).toEqual(["Keep it"]);
});

test("a node's line from a stored heading leaves out its marker once", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const root = buildIssueTree({
    decisions: decisions([decision("d1", "## # 1 rule\n\nbody", [])]),
    issue: issueDetails([spec]),
  });
  const stored = nodeOf(root, blockNodeId(SPEC, "d1"));
  expect(stored === undefined ? "" : nodeLineOf(stored)).toBe("# 1 rule");
});

test("an address in code stays as written in a node's line, from a reading and from stored text", async () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const stored = "Run `dispatch read dispatch://CORE-2` before dispatch://CORE-3 lands.";
  const inline: DisplayTree = {
    content: [
      {
        content: [
          { text: "Run ", type: "text" },
          {
            marks: [{ type: "inlineCode" }],
            text: "dispatch read dispatch://CORE-2",
            type: "text",
          },
          { text: " before dispatch://CORE-3 lands.", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const fenced: DisplayTree = {
    content: [
      {
        attrs: { language: "sh" },
        content: [{ text: "dispatch read dispatch://CORE-2", type: "text" }],
        type: "code_block",
      },
      readingOf("Then dispatch://CORE-3."),
    ],
    type: "doc",
  };
  const sent = structuredClone([inline, fenced]);
  const root = buildIssueTree({
    decisions: decisions([
      decision("d1", stored, [], inline),
      decision(
        "d2",
        "```sh\ndispatch read dispatch://CORE-2\n```\n\nThen dispatch://CORE-3.",
        [],
        fenced
      ),
      decision("d3", stored, []),
    ]),
    issue: issueDetails([spec]),
  });
  const node = (id: string): TreeNode | undefined => nodeOf(root, blockNodeId(SPEC, id));
  const line = (id: string): string => {
    const found = node(id);
    return found === undefined ? "" : nodeLineOf(found);
  };

  const written = "Run dispatch read dispatch://CORE-2 before dispatch://CORE-3 lands.";
  expect(line("d1")).toBe(written);
  expect(line("d2")).toBe("dispatch read dispatch://CORE-2");
  expect(line("d3")).toBe(written);
  const projected = renderHook(
    () => usePlainHeadline(inline, undefined, { taskComments: WHOLE_TEXT }),
    {
      wrapper: publishingNames(
        new Map([
          ["dispatch://CORE-2", "Warm the cache"],
          ["dispatch://CORE-3", "Drain the queue"],
        ])
      ),
    }
  );
  try {
    await waitFor(() =>
      expect(projected.result.current.text?.text).toBe(
        "Run dispatch read dispatch://CORE-2 before CORE-3 lands."
      )
    );
  } finally {
    projected.unmount();
  }
  expect([inline, fenced]).toEqual(sent);
  const read = node("d1");
  expect(read === undefined ? "" : nodeWords(read)).toBe(written);
});

test("a node's one line is cut from its first block that holds words, past a rule or an image", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const paragraph = (words: string): DisplayTree => ({
    content: [{ text: words, type: "text" }],
    type: "paragraph",
  });
  const ruled: DisplayTree = {
    content: [{ type: "horizontal_rule" }, paragraph("Keep the model pure.")],
    type: "doc",
  };
  const pictured: DisplayTree = {
    content: [
      {
        content: [{ attrs: { alt: "diagram", src: "shot.png" }, type: "image" }],
        type: "paragraph",
      },
      paragraph("Draw it once."),
    ],
    type: "doc",
  };
  const needs = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const root = buildIssueTree({
    decisions: decisions([
      decision("d1", "---\n\nKeep the model pure.", [], ruled),
      decision("d2", "![diagram](shot.png)\n\nDraw it once.", [], pictured),
      decision("d3", "---\n\nKeep the model pure.", []),
      decision("d4", "![diagram](shot.png)\n\nDraw it once.", []),
    ]),
    documents: [{ artifactId: plan.id, blocks: [block("t1", "plan_task", { needs })] }],
    issue: issueDetails([spec, plan]),
    targets: [
      {
        gone: false,
        kind: "block",
        name: ":::plan_task{#t0}\n---\n\nKeep the model pure.\n:::",
        ref: needs,
        text_tree: ruled,
      },
    ],
  });
  const line = (id: string): string => {
    const node = nodeOf(root, blockNodeId(SPEC, id));
    return node === undefined ? "" : nodeLineOf(node);
  };

  expect(line("d1")).toBe("Keep the model pure.");
  expect(line("d2")).toBe("Draw it once.");
  expect(line("d3")).toBe("Keep the model pure.");
  expect(line("d4")).toBe("Draw it once.");
  expect(nodeOf(root, blockNodeId("plan-md", "t1"))?.chips.map(nameOf)).toEqual([
    "Keep the model pure.",
  ]);
});

test("a plan task written `**1\\. …**` keeps its label in its line, from its reading and from its stored text", () => {
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const ref = `dispatch://${KEY}/artifact/plan-md#b-t1`;
  const words =
    "**1\\. Stand the harness up and record what the page is today.** Run the steps the " +
    "Verification document names: `bun install`, and a database of your own.";
  const name = `:::plan_task{#t1 serves="dispatch://${KEY}/spec#b-r1"}\n${words}\n:::`;
  const reading: DisplayTree = {
    content: [
      {
        content: [
          {
            marks: [{ type: "strong" }],
            text: "1. Stand the harness up and record what the page is today.",
            type: "text",
          },
          { text: " Run the steps the Verification document names: ", type: "text" },
          { marks: [{ type: "inlineCode" }], text: "bun install", type: "text" },
          { text: ", and a database of your own.", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  for (const [sent, member] of [
    ["a reading", { gone: false, kind: "block", name, ref, text_tree: reading }],
    ["no reading", { gone: false, kind: "block", name, ref }],
  ] as const) {
    const root = buildIssueTree({
      documents: [{ artifactId: plan.id, blocks: [block("t1", "plan_task")] }],
      issue: issueDetails([plan]),
      targets: [member],
    });
    const task = nodeOf(root, blockNodeId("plan-md", "t1"));
    expect(task?.text, sent).toBe(words);
    expect(task === undefined ? "" : nodeLineOf(task), sent).toBe(
      "1. Stand the harness up and record what the page is today."
    );
  }
});

const TITLES: readonly (readonly [title: string, line: string, name?: string])[] = [
  ["1. Migrate the table", "1. Migrate the table"],
  ["Add `x` flag", "Add `x` flag"],
  ["Fix <script> handling", "Fix <script> handling"],
  ["Follow dispatch://CORE-3 up", "Follow dispatch://CORE-3 up", "Follow CORE-3 up"],
  [
    "1. Fix `x` for dispatch://CORE-3/spec#b-r1",
    "1. Fix `x` for dispatch://CORE-3/spec#b-r1",
    "1. Fix `x` for CORE-3 spec block",
  ],
  ["Migrate the table\n- then drop it", "Migrate the table - then drop it"],
  ["  Migrate   the\n\ntable  ", "Migrate the table"],
];

function childIssue(key: string, title: string): IssueChild {
  return {
    active_at: "2026-11-05T00:00:00Z",
    blockers: [],
    external_links: [],
    key,
    status: "todo",
    subtree_done: 0,
    subtree_total: 0,
    title,
  };
}

test("the line of the issue and of a child issue is its title as written", () => {
  for (const [title, line] of TITLES) {
    const root = buildIssueTree({
      issue: { ...issueDetails([]), children: [childIssue("CORE-2", title)], title },
    });
    expect(nodeLineOf(root), title).toBe(`${KEY} ${line}`);
    const child = nodeOf(root, "CORE-2");
    expect(child?.type, title).toBe("child_issue");
    expect(child === undefined ? "" : nodeLineOf(child), title).toBe(line);
  }
});

test("the issue's own line reads a label after its key, and names nothing in its key", () => {
  const root = buildIssueTree({
    issue: { ...issueDetails([]), title: "1. Ship it now. Then the rest of it." },
  });
  expect(nodeLineOf(root)).toBe(`${KEY} 1. Ship it now.`);
  const named = renderHook(() => useNodeLine(root, { surface: "node-row-first-line" }), {
    wrapper: publishingNames(new Map([[`dispatch://${KEY}`, "Ship it now"]])),
  });
  try {
    expect(named.result.current.line).toBe(`${KEY} 1. Ship it now.`);
  } finally {
    named.unmount();
  }
});

test("a chip, a published name and a row's link name a child issue by its whole title", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const own = `dispatch://${KEY}`;
  const cited = "dispatch://CORE-2";
  const citing = { ...comment("c1", "2026-11-05T01:00:00Z"), body: `See ${cited} first.` };
  const long = `${"a".repeat(225)} dispatch://CORE-3/spec#b-r1 then dispatch://CORE-4 up`;
  const longName = `${"a".repeat(225)} CORE-3 spec block then CORE-4 up`;
  const longLine = `${"a".repeat(100)}…`;
  for (const [title, line, name = line] of [...TITLES, [long, longLine, longName] as const]) {
    const head = [...title].slice(0, 240).join("");
    const reads = {
      comments: [citing],
      decisions: decisions([
        {
          ...decision("d1", "Keep it.", []),
          links: [linkTo(own, "issue"), linkTo(cited, "issue")],
        },
      ]),
      issue: { ...issueDetails([spec]), children: [childIssue("CORE-2", title)], title },
      targets: [
        { gone: false, kind: "issue", name: head, ref: own, status: "in_progress" },
        { gone: false, kind: "issue", name: head, ref: cited, status: "in_progress" },
      ] satisfies ReferenceTarget[],
    };
    const root = buildIssueTree(reads);
    const child = nodeOf(root, "CORE-2");
    expect(child === undefined ? "" : nodeLineOf(child), title).toBe(line);
    const chips = nodeOf(root, blockNodeId(SPEC, "d1"))?.chips;
    expect(
      chips?.map((chip) => ({ name: nameOf(chip), ref: chip.ref })),
      title
    ).toEqual([
      { name: chipName(parseNodeReference(own), name), ref: own },
      { name: chipName(parseNodeReference(cited), name), ref: cited },
    ]);
    const names = namesOf(reads);
    expect([...names], title).toEqual([
      [own, name],
      [cited, name],
    ]);
    const statuses = targetNaming(reads).statuses;
    expect([...statuses], title).toEqual([
      [own, "in_progress"],
      [cited, "in_progress"],
    ]);
    const links = rowReferences(nodeOf(root, citing.id)?.text ?? "", knownIssueKeys(names));
    expect(
      links.map((link) => rowReferenceWords(link, { names, statuses }, reads.issue.key)),
      title
    ).toEqual([{ key: "CORE-2", status: "in_progress", title: name }]);
  }
});

test("no document is a node, and each typed block and child sits under the issue", () => {
  const notes = artifact("artifact-notes", "notes-md", "notes.md");
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const image: Artifact = { ...artifact("artifact-image", "shot-png", "shot.png"), kind: "image" };
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first.")]),
    documents: [
      { artifactId: notes.id, blocks: [block("n1", "callout")] },
      {
        artifactId: spec.id,
        blocks: [block("summary", "callout"), block("r1", "requirement"), block("q1", "ask")],
      },
      {
        artifactId: plan.id,
        blocks: [
          block("t1", "plan_task", { serves: `dispatch://${KEY}/spec#b-r1` }),
          block("t2", "plan_task"),
        ],
      },
    ],
    issue: {
      ...issueDetails([notes, spec, plan, image]),
      children: [
        {
          active_at: "2026-11-05T00:00:00Z",
          blockers: [],
          external_links: [],
          key: "CORE-2",
          status: "todo",
          subtree_done: 0,
          subtree_total: 0,
          title: "A child.",
        },
      ],
    },
  });

  const kinds = new Set<string>();
  const walk = (node: TreeNode): void => {
    kinds.add(node.type);
    for (const child of node.children) walk(child);
  };
  walk(root);
  for (const kind of ["document", "image", "handoff"]) {
    expect(kinds.has(kind), kind).toBe(false);
  }
  for (const id of [SPEC, "notes-md", "plan-md", "shot-png"]) {
    expect(nodeOf(root, id), id).toBeUndefined();
  }
  expect(root.children.map((child) => child.id)).toEqual([
    blockNodeId(SPEC, "summary"),
    blockNodeId(SPEC, "q1"),
    blockNodeId("notes-md", "n1"),
    blockNodeId("plan-md", "t2"),
    blockNodeId(SPEC, "r1"),
    "CORE-2",
  ]);
  expect(nodeOf(root, "CORE-2")?.type).toBe("child_issue");
  expect(nodeOf(root, "CORE-2")?.text).toBe("A child.");
  expect(nodeOf(root, "CORE-2")?.child?.status).toBe("todo");
  expect(placementsOf(root, blockNodeId("plan-md", "t1")).map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "r1"),
  ]);
});

test("the spec is the document the issue names by its id, not the one flagged primary", () => {
  const flagged = artifact("artifact-old-spec", "old-spec-md", "old-spec.md", true);
  const named = artifact("artifact-spec", SPEC, "spec.md");
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first.")]),
    documents: [
      { artifactId: flagged.id, blocks: [block("o1", "callout")] },
      { artifactId: named.id, blocks: [block("summary", "callout"), block("r1", "requirement")] },
      {
        artifactId: plan.id,
        blocks: [
          block("t1", "plan_task", { serves: `dispatch://${KEY}/spec#b-r1` }),
          block("t2", "plan_task"),
        ],
      },
    ],
    issue: { ...issueDetails([flagged, named, plan]), primary_artifact_id: named.id },
  });

  expect(placementsOf(root, blockNodeId("plan-md", "t1")).map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "r1"),
  ]);
  expect(nodeOf(root, blockNodeId(SPEC, "r1"))?.type).toBe("requirement");
  expect(nodeOf(root, blockNodeId("old-spec-md", "r1"))).toBeUndefined();
  expect(root.children.map((child) => child.id)).toEqual([
    blockNodeId(SPEC, "summary"),
    blockNodeId("old-spec-md", "o1"),
    blockNodeId("plan-md", "t2"),
    blockNodeId(SPEC, "r1"),
  ]);
});

test("a requirement whose source cites a document carries its chip, whatever words name it", () => {
  const notes = artifact("artifact-notes", "notes-md", "notes.md");
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const cites = `dispatch://${KEY}/artifact/notes-md`;
  const root = buildIssueTree({
    coverage: coverage([requirement("r-cites", "The measurements behind it are in")]),
    documents: [{ artifactId: spec.id, blocks: [block("r-cites", "requirement")] }],
    issue: issueDetails([notes, spec]),
    targets: [
      {
        gone: false,
        kind: "block",
        name: `:::requirement{#r-cites}\nThe measurements behind it are in ${cites}.\n:::`,
        ref: `dispatch://${KEY}/spec#b-r-cites`,
      },
    ],
  });

  const chips = nodeOf(root, blockNodeId(SPEC, "r-cites"))?.chips ?? [];
  expect(chips.map((chip) => ({ name: nameOf(chip), ref: chip.ref }))).toEqual([
    { name: NODE_TYPE_NAMES.document, ref: cites },
  ]);
});

test("a block whose text cites a document carries a chip that opens it", () => {
  const notes = artifact("artifact-notes", "notes-md", "notes.md");
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const root = buildIssueTree({
    coverage: coverage([
      requirement("r1", `The measurements are in dispatch://${KEY}/artifact/notes-md.`),
      requirement("r2", `Read dispatch://${KEY}/spec and dispatch://${KEY}/artifact/notes-md#b-x.`),
      requirement("r3", "Cites nothing."),
    ]),
    documents: [
      {
        artifactId: spec.id,
        blocks: [
          block("r1", "requirement"),
          block("r2", "requirement"),
          block("r3", "requirement"),
        ],
      },
    ],
    issue: issueDetails([notes, spec]),
  });

  const chipsOf = (id: string) =>
    (nodeOf(root, blockNodeId(SPEC, id))?.chips ?? []).map((chip) => ({
      name: nameOf(chip),
      ref: chip.ref,
    }));
  expect(chipsOf("r1")).toEqual([
    { name: NODE_TYPE_NAMES.document, ref: `dispatch://${KEY}/artifact/notes-md` },
  ]);
  expect(chipsOf("r2")).toEqual([
    { name: PRESET_NAMES.spec, ref: `dispatch://${KEY}/artifact/${SPEC}` },
  ]);
  expect(chipsOf("r3")).toEqual([]);
});

test("a document chip names a part only where the issue read names that document for it", () => {
  const flagged = artifact("artifact-old-spec", "old-spec-md", "old-spec.md", true);
  const made = {
    ...artifact("artifact-decisions", "decisions-md", "decisions.md"),
    role: "decisions",
  };
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const cited = ["old-spec-md", "decisions-md", "plan-md"].map(
    (slug) => `dispatch://${KEY}/artifact/${slug}`
  );
  const root = buildIssueTree({
    comments: [
      { ...comment("c1", "2026-11-04T09:00:00Z"), body: `Read ${cited.join(", ")} first.` },
    ],
    issue: {
      ...issueDetails([flagged, made, plan]),
      decisions_artifact_id: made.id,
      plan_artifact_id: plan.id,
      primary_artifact_id: "",
    },
  });

  expect(nodeOf(root, "c1")?.chips.map((chip) => ({ name: nameOf(chip), ref: chip.ref }))).toEqual([
    { name: NODE_TYPE_NAMES.document, ref: cited[0] },
    { name: NODE_TYPE_NAMES.document, ref: cited[1] },
    { name: PRESET_NAMES.plan, ref: cited[2] },
  ]);
});

test("a decision sits under the ask it answers, and one that answers none under the issue", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const own = question("ask-own", { state: "answered" });
  const inSpec = question("ask-block", {
    block_artifact: { id: spec.id, primary: true, slug: SPEC },
    block_id: "q1",
  });
  const root = buildIssueTree({
    asks: [own, inSpec],
    decisions: decisions([
      { ...decision("d1", "Answers the issue's own question.", []), asks: ["ask-own"] },
      { ...decision("d2", "Answers both.", []), asks: ["ask-block", "ask-own"] },
      { ...decision("d3", "Answers a question of another issue.", []), asks: ["ask-elsewhere"] },
      decision("d4", "Answers nothing.", []),
    ]),
    documents: [{ artifactId: spec.id, blocks: [block("q1", "ask"), block("d1", "decision")] }],
    issue: issueDetails([spec]),
  });

  const parents = (id: string) =>
    placementsOf(root, blockNodeId(SPEC, id)).map((one) => one.parent);
  expect(parents("d1")).toEqual(["ask-own"]);
  expect(parents("d2")).toEqual([blockNodeId(SPEC, "q1"), "ask-own"]);
  expect(placementsOf(root, blockNodeId(SPEC, "d2")).map((one) => one.node.transcluded)).toEqual([
    false,
    true,
  ]);
  expect(parents("d3")).toEqual([KEY]);
  expect(parents("d4")).toEqual([KEY]);
  expect(nodeOf(root, blockNodeId(SPEC, "d1"))?.chips).toEqual([]);
  expect(nodeOf(root, blockNodeId(SPEC, "d3"))?.chips.map((chip) => chip.ref)).toEqual([
    `dispatch://${KEY}/ask/ask-elsewhere`,
  ]);
});

test("a Decisions read of the release before, with no entries, still places its decisions", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const section = decision("h-store", "Answers the issue's own question.", ["r1"]);
  const read = withEntries(
    {
      decisions: [
        {
          ...section,
          asks: ["ask-own"],
          ref: `dispatch://${KEY}/artifact/decisions-md#b-h-store`,
          text: "## Answers the issue's own question.\n\nThe words of the section.",
        },
      ],
      document: `dispatch://${KEY}/artifact/decisions-md`,
      open_questions: [],
    },
    KEY
  );
  const root = buildIssueTree({
    asks: [question("ask-own", { state: "answered" })],
    decisions: read,
    issue: issueDetails([spec]),
  });

  const id = blockNodeId("decisions-md", "h-store");
  expect(nodeOf(root, id)?.type).toBe("decision");
  expect(placementsOf(root, id).map((one) => one.parent)).toEqual(["ask-own"]);
  expect(nodeOf(root, id)?.chips.map((chip) => chip.ref)).toEqual([`dispatch://${KEY}/spec#b-r1`]);
});

test("a person's section of the release before stands at the ask it cites, with what it shaped", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const answer = { at: "2026-11-06T00:00:00Z", selected: [], text: "One read.", user: "alice" };
  const section = (block: string, stale: boolean): Decision => {
    const made = decision(block, "The person chose one read.", ["r-shaped"]);
    return {
      ...made,
      asks: ["ask-own"],
      kind: "person",
      links: made.links.map((link) => ({ ...link, stale })),
      ref: `dispatch://${KEY}/artifact/decisions-md#b-${block}`,
      text: "## The person chose one read\n\nOne read keeps it simple.",
    };
  };
  const read = withEntries(
    {
      decisions: [section("h-one", false), section("h-two", true)],
      document: `dispatch://${KEY}/artifact/decisions-md`,
      open_questions: [],
    },
    KEY
  );
  const root = buildIssueTree({
    asks: [question("ask-own", { answer, state: "answered" })],
    coverage: coverage([
      requirement("r-origin", "The requirement the other one came from."),
      requirement("r-shaped", "The requirement the person's section claims."),
    ]),
    decisions: read,
    documents: [
      {
        artifactId: spec.id,
        blocks: [
          block("r-origin", "requirement"),
          block("r-shaped", "requirement", { from: `dispatch://${KEY}/spec#b-r-origin` }),
        ],
      },
    ],
    issue: issueDetails([spec]),
  });

  expect(nodeOf(root, "ask-own")?.chips.map(({ ref, stale }) => ({ ref, stale }))).toEqual([
    { ref: `dispatch://${KEY}/spec#b-r-shaped`, stale: true },
  ]);
  expect(nodesInOrder(root).filter((node) => node.type === "decision")).toEqual([]);
  expect(nodeOf(root, blockNodeId(SPEC, "r-shaped"))?.gaps).toEqual(["shaped_disagreement"]);
  expect(decisionBehind(root, blockNodeId(SPEC, "r-shaped"))?.id).toBe("ask-own");
});

test("a decision naming one question and one statement twice is drawn once, with one chip", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const twice = decision("d1", "Answers one question in two paragraphs.", ["r1", "r1"]);
  const root = buildIssueTree({
    asks: [question("ask-1")],
    decisions: decisions([
      {
        ...twice,
        asks: ["ask-1", "ask-1"],
        links: (twice.links ?? []).map((link, index) => ({ ...link, stale: index === 1 })),
      },
    ]),
    issue: issueDetails([spec]),
  });

  const id = blockNodeId(SPEC, "d1");
  expect(placementsOf(root, id).map((one) => one.parent)).toEqual(["ask-1"]);
  expect(nodeOf(root, "ask-1")?.held).toBe(1);
  expect(nodeOf(root, id)?.chips.map(({ ref, stale }) => ({ ref, stale }))).toEqual([
    { ref: `dispatch://${KEY}/spec#b-r1`, stale: true },
  ]);
});

test("a requirement whose `from` names a decision sits under the issue", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first.")]),
    decisions: decisions([decision("d1", "Shapes nothing.", [])]),
    documents: [
      {
        artifactId: spec.id,
        blocks: [
          block("r1", "requirement", { from: `dispatch://${KEY}/spec#b-d1` }),
          block("d1", "decision"),
        ],
      },
    ],
    issue: issueDetails([spec]),
  });

  expect(placementsOf(root, blockNodeId(SPEC, "r1")).map((one) => one.parent)).toEqual([KEY]);
});

test("an ask's answer is part of the ask's node and no node of its own", () => {
  const answered = question("ask-1", {
    answer: {
      at: "2026-11-06T00:00:00Z",
      selected: ["1280 px"],
      text: "The preset row keeps its labels.\n\nAbove that width.",
      user: "alice",
    },
    state: "answered",
  });
  const root = buildIssueTree({ asks: [answered], issue: issueDetails([]) });

  const node = nodeOf(root, "ask-1");
  expect(node?.answer).toEqual({
    at: "2026-11-06T00:00:00Z",
    by: { id: "alice", kind: "user" },
    selected: ["1280 px"],
    text: "The preset row keeps its labels.\n\nAbove that width.",
  });
  expect(node?.children).toEqual([]);
  expect(root.children.map((child) => child.id)).toEqual(["ask-1"]);
});

test("a person's decision is the answered ask's own node, which carries what it shaped", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const answer = { at: "2026-11-06T00:00:00Z", selected: [], text: "One read.", user: "alice" };
  const own = question("ask-own", { answer, state: "answered" });
  const inSpec = question("ask-block", {
    answer,
    block_artifact: { id: spec.id, primary: true, slug: SPEC },
    block_id: "q1",
    state: "answered",
  });
  const personal = (ask: Ask, shaped: readonly string[]): Decision => ({
    ...decision(ask.block_id ?? "", ask.question, shaped),
    asks: [ask.id],
    heading: ask.question,
    kind: "person",
    ref: `dispatch://${KEY}/ask/${ask.id}`,
    text: ask.question,
  });
  const decided = [personal(own, ["r-shaped"]), personal(inSpec, ["r1"])];
  const settling = { ...decision("d1", "Read it once.", []), asks: [inSpec.id] };
  const entries: DecisionEntry[] = [own, inSpec].map((ask, index) => ({
    ...entryOf(decided[index] as Decision),
    answer: answer.text,
    answer_state: "answered",
    answered_at: answer.at,
    answered_by: answer.user,
    decided_by: { id: answer.user, kind: "user" },
    document:
      ask.block_id === null
        ? null
        : {
            artifact_id: spec.id,
            block: `${spec.ref_key}#${ask.block_id}`,
            block_id: ask.block_id,
            ref: `dispatch://${KEY}/spec`,
          },
    kind: "person",
    multiple: false,
    node: { id: ask.id, kind: "ask" },
    options: [],
    question: ask.question,
    selected: [],
    urgency: ask.urgency,
  }));
  const root = buildIssueTree({
    asks: [own, inSpec],
    coverage: coverage([
      requirement("r-origin", "The requirement the other one came from."),
      requirement("r-shaped", "The requirement the person's decision claims."),
      requirement("r1", "The requirement the question in the spec raised."),
    ]),
    decisions: {
      decisions: [],
      document: null,
      entries: [...entries, entryOf(settling)],
      open_questions: [],
    },
    documents: [
      {
        artifactId: spec.id,
        blocks: [
          block("q1", "ask", { shaped: `dispatch://${KEY}/spec#b-r1` }),
          block("r-origin", "requirement"),
          block("r-shaped", "requirement", { from: `dispatch://${KEY}/spec#b-r-origin` }),
          block("r1", "requirement", { from: `dispatch://${KEY}/spec#b-q1` }),
          block("d1", "decision"),
        ],
      },
    ],
    issue: issueDetails([spec]),
  });

  expect(placementsOf(root, "ask-own").map((one) => one.parent)).toEqual([KEY]);
  expect(placementsOf(root, blockNodeId(SPEC, "q1")).map((one) => one.parent)).toEqual([KEY]);
  expect(nodeOf(root, "ask-block")).toBeUndefined();
  expect(nodeOf(root, "ask-own")).toMatchObject({ state: "answered", type: "ask" });
  expect(
    nodesInOrder(root)
      .filter((node) => node.type === "decision")
      .map((node) => node.id)
  ).toEqual([blockNodeId(SPEC, "d1")]);
  expect(nodeOf(root, "ask-own")?.chips.map((chip) => chip.ref)).toEqual([
    `dispatch://${KEY}/spec#b-r-shaped`,
  ]);
  expect(nodeOf(root, blockNodeId(SPEC, "q1"))?.chips.map((chip) => chip.ref)).toEqual([
    `dispatch://${KEY}/spec#b-r1`,
  ]);
  expect(nodeOf(root, blockNodeId(SPEC, "r-shaped"))?.gaps).toEqual(["shaped_disagreement"]);
  expect(nodeOf(root, blockNodeId(SPEC, "r1"))?.gaps).toEqual([]);
  expect(decisionBehind(root, blockNodeId(SPEC, "r-shaped"))?.id).toBe("ask-own");
  expect(placementsOf(root, blockNodeId(SPEC, "d1")).map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "q1"),
  ]);
  expect(filterSignals(root, "").decisions.count).toBe(3);
});

test("a reading sits under the ask or the decision it reads", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const answer = { at: "2026-11-06T00:00:00Z", selected: [], text: "One read.", user: "alice" };
  const inSpec = question("ask-block", {
    answer,
    block_artifact: { id: spec.id, primary: true, slug: SPEC },
    block_id: "q1",
    state: "answered",
  });
  const placed = (id: string, type: string, from: number, to: number): ArtifactBlock => ({
    ...block(id, type),
    from,
    to,
  });
  const documents = [
    {
      artifactId: spec.id,
      blocks: [
        placed("q1", "ask", 0, 100),
        placed("q1-reading", "reading", 60, 95),
        placed("q2", "ask", 110, 200),
        placed("q2-reading", "reading", 160, 195),
        placed("d1", "decision", 210, 300),
        placed("d1-reading", "reading", 260, 295),
        placed("loose", "reading", 310, 330),
      ],
    },
  ];
  const reading = (blockId: string): NonNullable<DecisionEntry["readings"]>[number] => ({
    artifact_id: spec.id,
    authored_by: { id: "planner", kind: "session" },
    block_id: blockId,
    node: { id: `${spec.ref_key}#${blockId}`, kind: "block" },
    text: `The planner's reading ${blockId}.`,
  });
  const personal: Decision = {
    ...decision("q1", inSpec.question, []),
    asks: [inSpec.id],
    heading: inSpec.question,
    kind: "person",
    ref: `dispatch://${KEY}/ask/${inSpec.id}`,
    text: inSpec.question,
  };
  const decided = decision("d1", "Read it once.", []);
  const read: IssueDecisions = {
    decisions: [],
    document: null,
    entries: [
      {
        ...entryOf(personal),
        answer: answer.text,
        answer_state: "answered",
        answered_at: answer.at,
        answered_by: answer.user,
        decided_by: { id: answer.user, kind: "user" },
        document: {
          artifact_id: spec.id,
          block: `${spec.ref_key}#q1`,
          block_id: "q1",
          ref: `dispatch://${KEY}/spec`,
        },
        kind: "person",
        multiple: false,
        node: { id: inSpec.id, kind: "ask" },
        options: [],
        question: inSpec.question,
        readings: [reading("q1-reading"), reading("q2-reading")],
        selected: [],
        urgency: inSpec.urgency,
      },
      { ...entryOf(decided), readings: [reading("d1-reading")] },
    ],
    open_questions: [],
  };
  const parentsOf = (root: TreeNode, id: string): string[] =>
    placementsOf(root, blockNodeId(SPEC, id)).map((one) => one.parent);

  const root = buildIssueTree({
    asks: [inSpec],
    decisions: read,
    documents,
    issue: issueDetails([spec]),
  });
  expect(parentsOf(root, "d1-reading")).toEqual([blockNodeId(SPEC, "d1")]);
  expect(parentsOf(root, "q1-reading")).toEqual([blockNodeId(SPEC, "q1")]);
  expect(nodeOf(root, blockNodeId(SPEC, "q1"))).toMatchObject({ state: "answered", type: "ask" });
  expect(parentsOf(root, "q2-reading")).toEqual([blockNodeId(SPEC, "q1")]);
  expect(parentsOf(root, "loose")).toEqual([KEY]);
  expect(nodeOf(root, blockNodeId(SPEC, "d1-reading"))?.type).toBe("reading");

  const unread = buildIssueTree({ asks: [inSpec], documents, issue: issueDetails([spec]) });
  expect(parentsOf(unread, "d1-reading")).toEqual([blockNodeId(SPEC, "d1")]);
  expect(parentsOf(unread, "q1-reading")).toEqual([blockNodeId(SPEC, "q1")]);
  expect(parentsOf(unread, "q2-reading")).toEqual([blockNodeId(SPEC, "q2")]);
  expect(parentsOf(unread, "loose")).toEqual([KEY]);
});

test("the issue's own node carries who opened it", () => {
  expect(buildIssueTree({ issue: issueDetails([]) }).author).toEqual({ id: "alice", kind: "user" });
});

test("the conversation's turns are drawn by the time each was made", () => {
  const root = buildIssueTree({
    comments: [
      comment("c0", "2026-11-04T09:00:00Z"),
      comment("c1", "2026-11-04T10:00:00Z"),
      comment("c2", "2026-11-04T11:00:00Z"),
    ],
    issue: issueDetails([]),
    messages: [thread("a-message", "2026-11-05T09:00:00Z")],
  });

  expect(root.children.map((child) => child.id)).toEqual(["c0", "c1", "c2", "a-message"]);
});

test("a question of the issue is drawn among the turns, by the time it was asked", () => {
  const root = buildIssueTree({
    asks: [
      question("z-first", { created_at: "2026-11-04T09:30:00Z" }),
      question("a-last", { created_at: "2026-11-04T12:00:00Z" }),
    ],
    comments: [comment("c0", "2026-11-04T09:00:00Z"), comment("c1", "2026-11-04T10:00:00Z")],
    issue: {
      ...issueDetails([]),
      children: [
        {
          active_at: "2026-11-05T00:00:00Z",
          blockers: [],
          external_links: [],
          key: "CORE-2",
          status: "todo",
          subtree_done: 0,
          subtree_total: 0,
          title: "A child.",
        },
      ],
    },
  });

  expect(root.children.map((child) => child.id)).toEqual([
    "CORE-2",
    "c0",
    "z-first",
    "c1",
    "a-last",
  ]);
});

const DELETION: Pick<Comment, "deleted_at" | "deleted_by"> = {
  deleted_at: "2026-11-05T12:00:00Z",
  deleted_by: { id: "alice", kind: "user" },
};

const DELETED_WORDS = "Hold the deploy until Friday.";

function turnMarks(node: TreeNode | undefined) {
  return {
    deletedAt: node?.deletedAt,
    deletedBy: node?.deletedBy,
    editedAt: node?.editedAt,
    line: node === undefined ? undefined : nodeLineOf(node),
    text: node?.text,
    tree: node?.tree,
    words: node === undefined ? undefined : nodeWords(node),
  };
}

test("a deleted comment keeps its place and holds the deleted line, and no word of its body", () => {
  const root = buildIssueTree({
    comments: [
      comment("c0", "2026-11-04T09:00:00Z"),
      {
        ...comment("c1", "2026-11-04T10:00:00Z"),
        ...DELETION,
        body: DELETED_WORDS,
        body_tree: readingOf(DELETED_WORDS),
        edited_at: "2026-11-05T11:00:00Z",
      },
      comment("c2", "2026-11-04T11:00:00Z"),
    ],
    issue: issueDetails([]),
  });

  expect(root.children.map((child) => child.id)).toEqual(["c0", "c1", "c2"]);
  const line = "Deleted by alice · 2026-11-05T12:00:00Z";
  const deleted = turnMarks(nodeOf(root, "c1"));
  expect(deleted).toEqual({
    deletedAt: "2026-11-05T12:00:00Z",
    deletedBy: { id: "alice", kind: "user" },
    editedAt: undefined,
    line,
    text: line,
    tree: undefined,
    words: line,
  });
  expect(nodeOf(root, "c0")?.text).toBe("Comment c0.");
});

test("a deleted message keeps its place and holds the deleted line, and no word of its body", () => {
  const sent = thread("m1", "2026-11-04T10:00:00Z");
  const unnamed = thread("m2", "2026-11-04T11:00:00Z");
  const root = buildIssueTree({
    issue: issueDetails([]),
    messages: [
      thread("m0", "2026-11-04T09:00:00Z"),
      {
        ...sent,
        message: {
          ...sent.message,
          body: DELETED_WORDS,
          body_tree: readingOf(DELETED_WORDS),
          deleted_at: "2026-11-05T12:00:00Z",
          deleted_by: { id: "planner", kind: "session" },
        },
      },
      {
        ...unnamed,
        message: { ...unnamed.message, deleted_at: "2026-11-05T13:00:00Z", deleted_by: null },
      },
    ],
  });

  expect(root.children.map((child) => child.id)).toEqual(["m0", "m1", "m2"]);
  const line = "Deleted by session:planner… · 2026-11-05T12:00:00Z";
  const deleted = turnMarks(nodeOf(root, "m1"));
  expect(deleted).toEqual({
    deletedAt: "2026-11-05T12:00:00Z",
    deletedBy: { id: "planner", kind: "session" },
    editedAt: undefined,
    line,
    text: line,
    tree: undefined,
    words: line,
  });
  const nobody = nodeOf(root, "m2");
  expect(nobody?.text).toBe("Deleted · 2026-11-05T13:00:00Z");
  expect(nobody !== undefined && "deletedBy" in nobody).toBe(false);
  expect(nodeOf(root, "m0")?.text).toBe("Message m0.");
});

test("an edited comment keeps its words and its reading, and carries when it was edited", () => {
  const root = buildIssueTree({
    comments: [
      {
        ...comment("c1", "2026-11-04T10:00:00Z"),
        body_tree: readingOf("Comment c1."),
        edited_at: "2026-11-05T11:00:00Z",
      },
      comment("c2", "2026-11-04T11:00:00Z"),
    ],
    issue: issueDetails([]),
  });

  expect(turnMarks(nodeOf(root, "c1"))).toEqual({
    deletedAt: undefined,
    deletedBy: undefined,
    editedAt: "2026-11-05T11:00:00Z",
    line: "Comment c1.",
    text: "Comment c1.",
    tree: readingOf("Comment c1."),
    words: "Comment c1.",
  });
  const unedited = nodeOf(root, "c2");
  expect(unedited !== undefined && "editedAt" in unedited).toBe(false);
});

test("an edited message keeps its words and its reading, and carries when it was edited", () => {
  const sent = thread("m1", "2026-11-04T10:00:00Z");
  const root = buildIssueTree({
    issue: issueDetails([]),
    messages: [
      {
        ...sent,
        message: {
          ...sent.message,
          body_tree: readingOf("Message m1."),
          edited_at: "2026-11-05T11:00:00Z",
        },
      },
      thread("m2", "2026-11-04T11:00:00Z"),
    ],
  });

  expect(turnMarks(nodeOf(root, "m1"))).toEqual({
    deletedAt: undefined,
    deletedBy: undefined,
    editedAt: "2026-11-05T11:00:00Z",
    line: "Message m1.",
    text: "Message m1.",
    tree: readingOf("Message m1."),
    words: "Message m1.",
  });
  const unedited = nodeOf(root, "m2");
  expect(unedited !== undefined && "editedAt" in unedited).toBe(false);
});

test("a chip naming a deleted comment or message draws the deleted line and carries its marks", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  for (const kind of ["comment", "message"] as const) {
    const ref = `dispatch://${KEY}/${kind}/${kind}-9`;
    const reads = {
      decisions: decisions([{ ...decision("d1", "Keep it.", []), links: [linkTo(ref, kind)] }]),
      issue: issueDetails([spec]),
      targets: [
        {
          deleted_at: "2026-11-05T12:00:00Z",
          deleted_by: { id: "alice", kind: "user" },
          edited_at: "2026-11-05T11:00:00Z",
          gone: false,
          kind,
          name: DELETED_WORDS,
          ref,
        },
      ],
    };

    const chips = nodeOf(buildIssueTree(reads), blockNodeId(SPEC, "d1"))?.chips;
    expect(chips?.map(drawnChip), kind).toEqual([
      {
        answered: true,
        deletedAt: "2026-11-05T12:00:00Z",
        deletedBy: { id: "alice", kind: "user" },
        gone: false,
        name: "Deleted by alice",
        ref,
        stale: false,
      },
    ]);
    expect([...namesOf(reads)], kind).toEqual([[ref, `${KEY} · ${kind} · Deleted by alice`]]);
  }
});

test("the page publishes a deleted comment or message by its delete, and no post that stands", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const deletion = { at: "2026-11-05T12:00:00Z", by: { id: "alice", kind: "user" } };
  for (const kind of ["comment", "message"] as const) {
    const ref = `dispatch://${KEY}/${kind}/${kind}-9`;
    const block = `${ref}#b-p1`;
    const standing = `dispatch://${KEY}/${kind}/${kind}-8`;
    const reads = {
      decisions: decisions([
        {
          ...decision("d1", "Keep it.", []),
          links: [linkTo(ref, kind), linkTo(block, "block"), linkTo(standing, kind)],
        },
      ]),
      issue: issueDetails([spec]),
      targets: [
        { deleted_at: deletion.at, deleted_by: deletion.by, gone: false, kind, name: "", ref },
        {
          deleted_at: deletion.at,
          deleted_by: deletion.by,
          gone: true,
          kind: "block",
          name: "",
          ref: block,
        },
        { gone: false, kind, name: "Ship it.", ref: standing },
      ],
    };

    const naming = targetNaming(reads);
    expect([...namesOf(reads)], kind).toEqual([
      [ref, `${KEY} · ${kind} · Deleted by alice`],
      [standing, `${KEY} · ${kind}`],
    ]);
    expect([...naming.deleted], kind).toEqual([[ref, deletion]]);
  }
});

test("a chip naming an edited comment, message or block of one carries its words and when it was edited", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const block = `dispatch://${KEY}/comment/comment-9#b-p1`;
  const unedited = `dispatch://${KEY}/comment/comment-8`;
  for (const kind of ["comment", "message"] as const) {
    const ref = `dispatch://${KEY}/${kind}/${kind}-9`;
    const reads = {
      decisions: decisions([
        {
          ...decision("d1", "Keep it.", []),
          links: [linkTo(ref, kind), linkTo(block, "block"), linkTo(unedited, "comment")],
        },
      ]),
      issue: issueDetails([spec]),
      targets: [
        {
          author: { id: "alice", kind: "user" },
          edited_at: "2026-11-05T11:00:00Z",
          gone: false,
          kind,
          name: "**Hold** it.",
          ref,
        },
        {
          edited_at: "2026-11-05T11:00:00Z",
          gone: false,
          kind: "block",
          name: "Hold the deploy.",
          ref: block,
          text_tree: readingOf("Hold the deploy."),
        },
        {
          author: { id: "bob", kind: "user" },
          gone: false,
          kind: "comment",
          name: "Ship it.",
          ref: unedited,
        },
      ],
    };

    const chips = nodeOf(buildIssueTree(reads), blockNodeId(SPEC, "d1"))?.chips;
    expect(
      chips?.map((chip) => ({ editedAt: chip.editedAt, name: nameOf(chip), ref: chip.ref })),
      kind
    ).toEqual([
      { editedAt: "2026-11-05T11:00:00Z", name: `${KEY} · ${kind} by alice`, ref },
      { editedAt: "2026-11-05T11:00:00Z", name: "Hold the deploy.", ref: block },
      { editedAt: undefined, name: `${KEY} · comment by bob`, ref: unedited },
    ]);
    expect(
      chips?.some((chip) => chip.ref === unedited && "editedAt" in chip),
      kind
    ).toBe(false);
    const naming = targetNaming(reads);
    expect([...namesOf(reads)], kind).toEqual([
      [ref, `${KEY} · ${kind} by alice`],
      [block, `${KEY} · block of a comment`],
      [unedited, `${KEY} · comment by bob`],
    ]);
    expect([...naming.edited], kind).toEqual([ref, block]);
    const [link] = rowReferences(`see ${ref}`, [], naming.ambiguous);
    if (link === undefined) throw new Error("the text holds one reference");
    expect(
      rowReferenceWords(
        link,
        { edited: naming.edited, names: namesOf(reads), statuses: naming.statuses },
        undefined
      ),
      kind
    ).toEqual({ key: undefined, words: `${KEY} · ${kind} by alice · edited` });
  }
});

test("an issue with more than a thousand children draws them in order, the conversation after", () => {
  const children = Array.from(
    { length: 1001 },
    (_, index): IssueChild => ({
      active_at: "2026-11-05T00:00:00Z",
      blockers: [],
      external_links: [],
      key: `CORE-${index + 2}`,
      status: "todo",
      subtree_done: 0,
      subtree_total: 0,
      title: `Child ${index + 1}.`,
    })
  );
  const root = buildIssueTree({
    asks: [question("a-question", { created_at: "2026-11-04T09:30:00Z" })],
    comments: [comment("c0", "2026-11-04T09:00:00Z")],
    issue: { ...issueDetails([]), children },
  });

  expect(root.children.map((child) => child.id)).toEqual([
    ...children.map((child) => child.key),
    "c0",
    "a-question",
  ]);
});

test("an open question waits on the reader only where its turn is theirs", () => {
  const asks = [
    question("mine", { waiting_on: "human", waiting_on_person: "alice" }),
    question("theirs", { waiting_on: "human", waiting_on_person: "bob" }),
    question("agents", { waiting_on: "agent", waiting_on_person: "alice" }),
  ];
  const waiting = (viewer: string | undefined): string[] => {
    const root = buildIssueTree({
      asks,
      issue: issueDetails([]),
      ...(viewer === undefined ? {} : { viewer }),
    });
    expect(root.children.map((child) => child.question)).toEqual([true, true, true]);
    return root.children.filter((child) => child.waiting).map((child) => child.id);
  };
  expect(waiting("alice")).toEqual(["mine"]);
  expect(waiting("bob")).toEqual(["theirs"]);
  expect(waiting(undefined)).toEqual([]);
});

test("a Change is drawn under its decision, which then waits on its agent", () => {
  const spec: Artifact = {
    approval: { carries_version: null, latest_version: 2, state: "draft" },
    created_at: "2026-11-16T11:11:06.995403Z",
    created_by: { id: "alice", kind: "user" },
    id: "98141a74-a34b-4cc1-b58c-57b6de4ed1f4",
    issue_key: "LAY-2",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "LAY",
    ref_key: "LAY-2/spec",
    session_id: null,
    slug: "spec",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-11-16T11:11:06.995403Z",
        named: false,
        number: 1,
        size: 1594,
        summary: null,
      },
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-11-16T11:11:07.35439Z",
        named: false,
        number: 2,
        size: 1713,
        summary: null,
      },
    ],
  };
  const reviewed: Decision = {
    asks: [],
    block_id: "4f4f7706-5e2f-4f98-ba08-ba9afa843985",
    changed_at: "2026-11-16T11:11:07.225118Z",
    changed_version: 1,
    heading: "Draw the tree from one read",
    kept: null,
    kind: "agent",
    links: [
      {
        changed_since_tie: false,
        created_at: "2026-11-16T11:11:07.225118Z",
        created_version: 1,
        from_block: "4f4f7706-5e2f-4f98-ba08-ba9afa843985",
        stale: false,
        to: {
          block_id: "r1",
          changed_at: "2026-11-16T11:11:06.995403Z",
          changed_by: [{ id: "alice", kind: "user" }],
          changed_version: 1,
          document: "dispatch://LAY-2/spec",
          id: "LAY-2/spec#r1",
          issue_key: "LAY-2",
          kind: "block",
          made_at: "2026-11-16T11:11:06.995403Z",
          made_by: [{ id: "alice", kind: "user" }],
          parent: {
            id: "98141a74-a34b-4cc1-b58c-57b6de4ed1f4",
            kind: "artifact",
            ref: "dispatch://LAY-2/spec",
          },
          parent_version: 1,
          project: "LAY",
          ref: "dispatch://LAY-2/spec#b-r1",
        },
      },
      {
        changed_since_tie: false,
        created_at: "2026-11-16T11:11:07.225118Z",
        created_version: 1,
        from_block: "4f4f7706-5e2f-4f98-ba08-ba9afa843985",
        stale: false,
        to: {
          block_id: "r2",
          changed_at: "2026-11-16T11:11:06.995403Z",
          changed_by: [{ id: "alice", kind: "user" }],
          changed_version: 1,
          document: "dispatch://LAY-2/spec",
          id: "LAY-2/spec#r2",
          issue_key: "LAY-2",
          kind: "block",
          made_at: "2026-11-16T11:11:06.995403Z",
          made_by: [{ id: "alice", kind: "user" }],
          parent: {
            id: "98141a74-a34b-4cc1-b58c-57b6de4ed1f4",
            kind: "artifact",
            ref: "dispatch://LAY-2/spec",
          },
          parent_version: 1,
          project: "LAY",
          ref: "dispatch://LAY-2/spec#b-r2",
        },
      },
    ],
    ref: "dispatch://LAY-2/spec#b-4f4f7706-5e2f-4f98-ba08-ba9afa843985",
    replaced: false,
    text: ":::decision{#4f4f7706-5e2f-4f98-ba08-ba9afa843985}\n## Draw the tree from one read\n\nChosen so the page makes no request per node. Shapes dispatch://LAY-2/spec#b-r1 and dispatch://LAY-2/spec#b-r2.\n:::\n",
    text_sha256: "86b47522df4be5cf892944e49934a341fcd5be73ebfa3c9677bca941946b6aba",
    text_tree: {
      content: [
        {
          attrs: { blockId: "4f4f7706-5e2f-4f98-ba08-ba9afa843985" },
          content: [
            {
              attrs: { level: 2 },
              content: [{ text: "Draw the tree from one read", type: "text" }],
              type: "heading",
            },
            {
              content: [
                {
                  text: "Chosen so the page makes no request per node. Shapes dispatch://LAY-2/spec#b-r1 and dispatch://LAY-2/spec#b-r2.",
                  type: "text",
                },
              ],
              type: "paragraph",
            },
          ],
          type: "decision",
        },
      ],
      type: "doc",
    },
    unsure: false,
    waiting_review: true,
  };
  const blocks: ArtifactBlock[] = [
    {
      embedding: "pending",
      from: 251,
      id: "r1",
      references: { asks: 0, comments: 0 },
      to: 449,
      token: "sha256:3f5b5138044f406f940b91f745999c621fdf44a8d4ec8b9a3f0c8108ac003797",
      type: "requirement",
    },
    {
      embedding: "pending",
      from: 570,
      id: "r2",
      references: { asks: 0, comments: 0 },
      to: 651,
      token: "sha256:498e9451a36332ad527069faa33c552c1d5c66c47390fd7de2eff3d24d5b342a",
      type: "requirement",
    },
    {
      from: 653,
      id: "4f4f7706-5e2f-4f98-ba08-ba9afa843985",
      references: { asks: 0, comments: 1 },
      to: 864,
      token: "4f4f7706-5e2f-4f98-ba08-ba9afa843985",
      type: "decision",
    },
    {
      from: 732,
      id: "679d4ee9-addc-4934-9fb6-ef4cdf5f8d72",
      references: { asks: 0, comments: 1 },
      to: 859,
      token: "679d4ee9-addc-4934-9fb6-ef4cdf5f8d72",
      type: "paragraph",
    },
  ];
  const requirements: RequirementCoverage[] = [
    {
      block_id: "r1",
      checks: 1,
      gaps: [],
      plan_tasks: 1,
      ref: "dispatch://LAY-2/spec#b-r1",
      text: "Every property of the issue that carries a value is visible at every width the page draws, with no control opened and no sideways scroll. The right-hand panel holds the rest.",
      text_tree: {
        content: [
          {
            content: [
              {
                text: "Every property of the issue that carries a value is visible at every width the page draws, with no control opened and no sideways scroll. The right-hand panel holds the rest.",
                type: "text",
              },
            ],
            type: "paragraph",
          },
        ],
        type: "doc",
      },
    },
    {
      block_id: "r2",
      checks: 1,
      gaps: [],
      plan_tasks: 1,
      ref: "dispatch://LAY-2/spec#b-r2",
      text: "Requirement 2 of the redesign stands on a row of its own.",
      text_tree: {
        content: [
          {
            content: [
              { text: "Requirement 2 of the redesign stands on a row of its own.", type: "text" },
            ],
            type: "paragraph",
          },
        ],
        type: "doc",
      },
    },
  ];
  const change: CommentWithTrees = {
    anchor: {
      artifact_id: "98141a74-a34b-4cc1-b58c-57b6de4ed1f4",
      block_id: "679d4ee9-addc-4934-9fb6-ef4cdf5f8d72",
      mark_id: "66fd1e9f-1adb-4c92-b7db-a731dcf223c1",
      orphaned: false,
      quote:
        "Chosen so the page makes no request per node. Shapes dispatch://LAY-2/spec#b-r1 and dispatch://LAY-2/spec#b-r2.",
      version: 1,
    },
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: { id: "implementer", kind: "user" },
    body: "Please read the tree from the reads the page already makes, and say which read sends the names.",
    body_tree: {
      content: [
        {
          content: [
            {
              text: "Please read the tree from the reads the page already makes, and say which read sends the names.",
              type: "text",
            },
          ],
          type: "paragraph",
        },
      ],
      type: "doc",
    },
    created_at: "2026-11-16T11:12:42.406314Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id: "66fd1e9f-1adb-4c92-b7db-a731dcf223c1",
    issue_key: "LAY-2",
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  const issue: IssueDetails = {
    ...issueDetails([spec]),
    key: "LAY-2",
    primary_artifact_id: "98141a74-a34b-4cc1-b58c-57b6de4ed1f4",
    project: "LAY",
  };
  const treeWith = (createdAt: string): TreeNode =>
    buildIssueTree({
      comments: [{ ...change, created_at: createdAt }],
      coverage: {
        gaps: [],
        has_plan: true,
        issue: "LAY-2",
        requirements,
        spec_artifact_id: "98141a74-a34b-4cc1-b58c-57b6de4ed1f4",
      },
      decisions: {
        decisions: [],
        document: null,
        entries: [entryOf(reviewed, spec)],
        open_questions: [],
      },
      documents: [{ artifactId: spec.id, blocks }],
      issue,
      viewer: "implementer",
    });
  const id = blockNodeId(spec.slug, reviewed.block_id);

  const changed = treeWith(change.created_at);
  expect(placementsOf(changed, change.id).map((one) => one.parent)).toEqual([id]);
  expect(nodeOf(changed, id)).toMatchObject({ state: "change_requested", waiting: false });

  const older = treeWith("2026-11-16T11:11:07.1Z");
  expect(placementsOf(older, change.id).map((one) => one.parent)).toEqual([issue.key]);
  expect(nodeOf(older, id)).toMatchObject({ state: "waiting_review", waiting: true });
});

test("every Change newer than a decision's words is drawn under it", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const reviewed: Decision = {
    ...decision("d1", "## Keep it\n\nKeep the model pure.", ["r1"]),
    changed_at: "2026-11-05T00:00:00Z",
    waiting_review: true,
  };
  const change = (id: string, createdAt: string): Comment => ({
    ...comment(id, createdAt),
    anchor: {
      artifact_id: spec.id,
      block_id: "d1-words",
      mark_id: id,
      orphaned: false,
      quote: "Keep the model pure.",
      version: 1,
    },
  });
  const root = buildIssueTree({
    comments: [
      change("c-older", "2026-11-04T00:00:00Z"),
      change("c-first", "2026-11-06T00:00:00Z"),
      change("c-second", "2026-11-07T00:00:00Z"),
    ],
    coverage: coverage([requirement("r1", "The first.")]),
    decisions: decisions([reviewed]),
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement"), block("d1", "decision")] },
    ],
    issue: issueDetails([spec]),
    viewer: "alice",
  });
  const id = blockNodeId(SPEC, "d1");

  expect(placementsOf(root, "c-first").map((one) => one.parent)).toEqual([id]);
  expect(placementsOf(root, "c-second").map((one) => one.parent)).toEqual([id]);
  expect(placementsOf(root, "c-older").map((one) => one.parent)).toEqual([KEY]);
  expect(nodeOf(root, id)).toMatchObject({ state: "change_requested", waiting: false });
});

test("a Change anchored in one decision is drawn under it, though another decision holds its words", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const waiting = (id: string, text: string): Decision => ({
    ...decision(id, text, ["r1"]),
    changed_at: "2026-11-05T00:00:00Z",
    waiting_review: true,
  });
  const first = waiting("d1", "## Keep the model pure\n\nKeep the model pure. Draw it once.");
  const second = waiting("d2", "## Draw it once\n\nDraw it once.");
  const change: Comment = {
    ...comment("c-change", "2026-11-06T00:00:00Z"),
    anchor: {
      artifact_id: spec.id,
      block_id: "d2-words",
      mark_id: "c-change",
      orphaned: false,
      quote: "Draw it once.",
      version: 1,
    },
  };
  const placed = (id: string, type: string, from: number, to: number): ArtifactBlock => ({
    ...block(id, type),
    from,
    to,
  });
  const root = buildIssueTree({
    comments: [change],
    coverage: coverage([requirement("r1", "The first.")]),
    decisions: decisions([first, second]),
    documents: [
      {
        artifactId: spec.id,
        blocks: [
          placed("r1", "requirement", 0, 30),
          placed("d1", "decision", 32, 116),
          placed("d1-heading", "heading", 49, 73),
          placed("d1-words", "paragraph", 75, 111),
          placed("d2", "decision", 118, 172),
          placed("d2-heading", "heading", 135, 151),
          placed("d2-words", "paragraph", 153, 167),
        ],
      },
    ],
    issue: issueDetails([spec]),
    viewer: "alice",
  });
  const changed = blockNodeId(SPEC, "d2");
  const other = blockNodeId(SPEC, "d1");

  expect(placementsOf(root, "c-change").map((one) => one.parent)).toEqual([changed]);
  expect(nodeOf(root, changed)).toMatchObject({ state: "change_requested", waiting: false });
  expect(nodeOf(root, other)).toMatchObject({ state: "waiting_review", waiting: true });
});

test("a reply is drawn under the entry it answers", () => {
  const head = comment("c0", "2026-11-04T09:00:00Z");
  const first = { ...comment("c1", "2026-11-04T10:00:00Z"), answers: "c0", reply_to: "c0" };
  const second = { ...comment("c2", "2026-11-04T11:00:00Z"), answers: "c1", reply_to: "c0" };
  const root = buildIssueTree({ comments: [head, first, second], issue: issueDetails([]) });

  expect(placementsOf(root, "c2").map((one) => one.parent)).toEqual(["c1"]);
  expect(placementsOf(root, "c1").map((one) => one.parent)).toEqual(["c0"]);
  expect(placementsOf(root, "c0").map((one) => one.parent)).toEqual([KEY]);
});

test("a reply carrying no answered entry is drawn under its thread's head", () => {
  const head = comment("c0", "2026-11-04T09:00:00Z");
  const older = { ...comment("c1", "2026-11-04T10:00:00Z"), reply_to: "c0" };
  const root = buildIssueTree({ comments: [head, older], issue: issueDetails([]) });

  expect(placementsOf(root, "c1").map((one) => one.parent)).toEqual(["c0"]);
  expect(placementsOf(root, "c0").map((one) => one.parent)).toEqual([KEY]);
});

test("a reply to an ask is drawn under the ask, whatever state it is in", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const asks = [
    question("ask-open"),
    question("ask-answered", { state: "answered" }),
    question("ask-resolved", {
      resolution: {
        actor: { id: "planner", kind: "session" },
        at: "2026-11-06T00:00:00Z",
        kind: "resolved",
        reason: "Settled.",
      },
      state: "resolved",
    }),
    question("ask-block", {
      block_artifact: { id: spec.id, primary: true, slug: SPEC },
      block_id: "q1",
    }),
  ];
  const replies = asks.map((ask, index) => ({
    ...comment(`under-${ask.id}`, `2026-11-07T0${index}:00:00Z`),
    ask_id: ask.id,
  }));
  const root = buildIssueTree({
    asks,
    comments: replies,
    documents: [{ artifactId: spec.id, blocks: [block("q1", "ask")] }],
    issue: issueDetails([spec]),
  });

  for (const id of ["ask-open", "ask-answered", "ask-resolved"]) {
    expect(
      placementsOf(root, `under-${id}`).map((one) => one.parent),
      id
    ).toEqual([id]);
  }
  expect(placementsOf(root, "under-ask-block").map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "q1"),
  ]);
});

test("a thread no person wrote in is no node, and one a person replied in is drawn whole", () => {
  const agent = { id: "planner", kind: "session" as const };
  const status = { ...comment("status", "2026-11-04T09:00:00Z"), author: agent };
  const among = { ...comment("among", "2026-11-04T10:00:00Z"), author: agent };
  const answer = {
    ...comment("answer", "2026-11-04T11:00:00Z"),
    answers: "among",
    author: { id: "reviewer", kind: "session" as const },
    reply_to: "among",
  };
  const joined = { ...comment("joined", "2026-11-04T12:00:00Z"), author: agent };
  const person = {
    ...comment("person", "2026-11-04T13:00:00Z"),
    answers: "joined",
    reply_to: "joined",
  };
  const underAsk = {
    ...comment("under-ask", "2026-11-04T14:00:00Z"),
    ask_id: "ask-1",
    author: agent,
  };
  const daemon = thread("daemon", "2026-11-04T15:00:00Z");
  const root = buildIssueTree({
    asks: [question("ask-1")],
    comments: [status, among, answer, joined, person, underAsk],
    issue: issueDetails([]),
    messages: [
      {
        ...daemon,
        message: { ...daemon.message, author: { id: "legion-daemon:CORE", kind: "session" } },
      },
    ],
  });

  for (const id of ["status", "among", "answer", "daemon"]) {
    expect(nodeOf(root, id), `${id} is drawn in the outline`).toBeUndefined();
  }
  expect(placementsOf(root, "joined").map((one) => one.parent)).toEqual([KEY]);
  expect(placementsOf(root, "person").map((one) => one.parent)).toEqual(["joined"]);
  expect(placementsOf(root, "under-ask").map((one) => one.parent)).toEqual(["ask-1"]);
});

test("an agent's note no person answered and a thread between agents are no node, and a note a person answered and a thread a person began are drawn whole", () => {
  const planner = { id: "planner", kind: "session" as const };
  const reviewer = { id: "reviewer", kind: "session" as const };
  const alice = { id: "alice", kind: "user" as const };
  const daemon = { id: "legion-daemon:CORE", kind: "session" as const };
  const entry = (
    id: string,
    at: string,
    author: Message["author"],
    extra: Partial<Message> = {}
  ): Message => ({ ...thread(id, at).message, author, ...extra });
  const messages: MessageRead[] = [
    {
      message: entry("note", "2026-11-04T09:00:00Z", planner),
      replies: [entry("note-agent", "2026-11-04T09:10:00Z", reviewer, { in_reply_to: "note" })],
    },
    {
      message: entry("answered", "2026-11-04T09:30:00Z", planner),
      replies: [
        entry("answered-agent", "2026-11-04T09:40:00Z", reviewer, { in_reply_to: "answered" }),
        entry("answered-person", "2026-11-04T09:50:00Z", alice, { in_reply_to: "answered" }),
      ],
    },
    {
      message: entry("between", "2026-11-04T10:00:00Z", planner, { target: "session:reviewer" }),
      replies: [
        entry("between-reply", "2026-11-04T10:10:00Z", reviewer, { in_reply_to: "between" }),
      ],
    },
    {
      message: entry("person", "2026-11-04T11:00:00Z", alice, { target: "session:planner" }),
      replies: [entry("person-reply", "2026-11-04T11:10:00Z", planner, { in_reply_to: "person" })],
    },
    {
      message: entry("daemon", "2026-11-04T12:00:00Z", daemon),
      replies: [entry("daemon-reply", "2026-11-04T12:10:00Z", alice, { in_reply_to: "daemon" })],
    },
  ];
  const root = buildIssueTree({ issue: issueDetails([]), messages });

  for (const id of ["note", "note-agent", "between", "between-reply", "daemon", "daemon-reply"]) {
    expect(nodeOf(root, id), `${id} is drawn in the outline`).toBeUndefined();
  }
  expect(placementsOf(root, "answered").map((one) => one.parent)).toEqual([KEY]);
  expect(placementsOf(root, "answered-agent").map((one) => one.parent)).toEqual(["answered"]);
  expect(placementsOf(root, "answered-person").map((one) => one.parent)).toEqual(["answered"]);
  expect(placementsOf(root, "person").map((one) => one.parent)).toEqual([KEY]);
  expect(placementsOf(root, "person-reply").map((one) => one.parent)).toEqual(["person"]);
});

test("an agent's reply under an approval request is no node until a person replies there", () => {
  const agent = { id: "planner", kind: "session" as const };
  const asks = [
    question("approval-quiet", { kind: "approval" }),
    question("approval-joined", { kind: "approval" }),
  ];
  const comments = [
    { ...comment("quiet", "2026-11-04T09:00:00Z"), ask_id: "approval-quiet", author: agent },
    { ...comment("asked", "2026-11-04T10:00:00Z"), ask_id: "approval-joined", author: agent },
    { ...comment("answered", "2026-11-04T11:00:00Z"), ask_id: "approval-joined" },
  ];
  const root = buildIssueTree({ asks, comments, issue: issueDetails([]) });

  expect(nodeOf(root, "approval-quiet")).toBeUndefined();
  expect(nodeOf(root, "quiet"), "the agents' reply is drawn in the outline").toBeUndefined();
  expect(placementsOf(root, "asked").map((one) => one.parent)).toEqual([KEY]);
  expect(placementsOf(root, "answered").map((one) => one.parent)).toEqual([KEY]);
  const landing = (id: string) => historyItem({ id, kind: "item" }, comments, undefined, asks);
  expect(landing("quiet")).toBe("quiet");
  expect(landing("asked")).toBeUndefined();
});

test("a ring of requirements is opened at a requirement, and what serves one keeps its place", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first."), requirement("r2", "The second.")]),
    documents: [
      {
        artifactId: spec.id,
        blocks: [
          block("r1", "requirement", { from: `dispatch://${KEY}/spec#b-r2` }),
          block("r2", "requirement", { from: `dispatch://${KEY}/spec#b-r1` }),
        ],
      },
      {
        artifactId: plan.id,
        blocks: [block("t1", "plan_task", { serves: `dispatch://${KEY}/spec#b-r1` })],
      },
    ],
    issue: issueDetails([spec, plan]),
  });

  expect(placementsOf(root, blockNodeId("plan-md", "t1")).map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "r1"),
  ]);
  expect(placementsOf(root, blockNodeId(SPEC, "r1")).map((one) => one.parent)).toEqual([KEY]);
  expect(placementsOf(root, blockNodeId(SPEC, "r2")).map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "r1"),
  ]);
});

test("a declined ask is drawn Declined, as the card beside it is", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const declining: AskResolution = {
    actor: { id: "alice", kind: "user" },
    at: "2026-11-06T00:00:00Z",
    kind: "declined",
    reason: "The release owner decides this one.",
  };
  const declined: Ask = {
    anchor: null,
    answer: null,
    author: { id: "planner", kind: "session" },
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    block_artifact: { id: spec.id, primary: true, slug: SPEC },
    block_id: "q1",
    created_at: "2026-11-05T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: KEY,
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: "Which width does the tree read at?",
    resolution: declining,
    state: "resolved",
    urgency: "med",
  };
  const root = buildIssueTree({
    asks: [declined],
    documents: [{ artifactId: spec.id, blocks: [block("q1", "ask")] }],
    issue: issueDetails([spec]),
  });

  const node = nodeOf(root, blockNodeId(SPEC, "q1"));
  expect(node?.state).toBe("declined");
  expect(nodeStateWord(node?.state ?? "open")).toBe(askResolutionBadge(declining));
});

test("an ask its document's delete withdrew is drawn as withdrawn by the delete, as its card is", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const withdrawing: AskResolution = {
    actor: { id: "alice", kind: "user" },
    at: "2026-11-30T10:00:00Z",
    kind: "document_deleted",
    reason: "Withdrawn by the delete of notes.md.",
  };
  const withdrawn: Ask = {
    anchor: null,
    answer: null,
    author: { id: "planner", kind: "session" },
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    block_artifact: { id: spec.id, primary: true, slug: SPEC },
    block_id: "q1",
    created_at: "2026-11-05T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: KEY,
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: "Which width does the tree read at?",
    resolution: withdrawing,
    state: "resolved",
    urgency: "med",
  };
  const root = buildIssueTree({
    asks: [withdrawn],
    documents: [{ artifactId: spec.id, blocks: [block("q1", "ask")] }],
    issue: issueDetails([spec]),
  });

  const node = nodeOf(root, blockNodeId(SPEC, "q1"));
  expect(node?.state).toBe("document_deleted");
  expect(nodeStateWord(node?.state ?? "open")).toBe("Withdrawn: its document was deleted");
  expect(nodeStateWord(node?.state ?? "open")).toBe(askResolutionBadge(withdrawing));
});

test("a plan task that names no requirement and no declaration draws the gap", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first.")]),
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement")] },
      {
        artifactId: plan.id,
        blocks: [
          block("t1", "plan_task", { serves: `dispatch://${KEY}/spec#b-r1` }),
          block("t2", "plan_task"),
          block("t3", "plan_task", {
            attempts: `dispatch://${KEY}/artifact/declarations-md#b-d1`,
          }),
        ],
      },
      { artifactId: checks.id, blocks: [block("c1", "check")] },
    ],
    issue: issueDetails([spec, plan, checks]),
  });

  expect(nodeOf(root, blockNodeId("plan-md", "t1"))?.gaps).toEqual([]);
  expect(nodeOf(root, blockNodeId("plan-md", "t2"))?.gaps).toEqual(["nobody_asked"]);
  expect(nodeOf(root, blockNodeId("plan-md", "t3"))?.gaps).toEqual([]);
  expect(nodeOf(root, blockNodeId(VERIFICATION, "c1"))?.gaps).toEqual([]);
});

test("a check whose citation names no requirement draws the gap, and keeps its place", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first.")]),
    documents: [
      {
        artifactId: spec.id,
        blocks: [block("r1", "requirement"), block("r-was", "callout")],
      },
      {
        artifactId: checks.id,
        blocks: [
          block("c1", "check", { serves: `dispatch://${KEY}/spec#b-r-was` }),
          block("c2", "check", { serves: `dispatch://${KEY}/spec#b-r1` }),
        ],
      },
    ],
    issue: issueDetails([spec, checks]),
  });

  expect(nodeOf(root, blockNodeId(VERIFICATION, "c1"))?.gaps).toEqual(["serves_not_requirement"]);
  expect(placementsOf(root, blockNodeId(VERIFICATION, "c1")).map((one) => one.parent)).toEqual([
    KEY,
  ]);
  expect(nodeOf(root, blockNodeId(VERIFICATION, "c2"))?.gaps).toEqual([]);
  expect(placementsOf(root, blockNodeId(VERIFICATION, "c2")).map((one) => one.parent)).toEqual([
    blockNodeId(SPEC, "r1"),
  ]);
});

test("a check whose serves is empty, or names a block of this issue's spec that the spec no longer holds, carries its gap, and one that names another issue's block carries none", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const statement = blockNodeId(SPEC, "r1");
  const empty = blockNodeId(VERIFICATION, "c-empty");
  const deleted = blockNodeId(VERIFICATION, "c-deleted");
  const elsewhere = blockNodeId(VERIFICATION, "c-elsewhere");
  const serving = blockNodeId(VERIFICATION, "c-serving");
  const specHeld = { artifactId: spec.id, blocks: [block("r1", "requirement")] };
  const verificationHeld = {
    artifactId: checks.id,
    blocks: [
      block("c-empty", "check"),
      block("c-deleted", "check", { serves: `dispatch://${KEY}/spec#b-r-deleted` }),
      block("c-elsewhere", "check", { serves: "dispatch://CORE-2/spec#b-r1" }),
      block("c-serving", "check", { serves: `dispatch://${KEY}/spec#b-r1` }),
    ],
  };
  const treeOf = (
    documents: readonly {
      readonly artifactId: string;
      readonly blocks: readonly ArtifactBlock[];
    }[],
    results?: IssueCheckResults
  ): TreeNode =>
    buildIssueTree({
      coverage: coverage([requirement("r1", "The first.")]),
      documents,
      issue: { ...issueDetails([spec, checks]), verification_artifact_id: checks.id },
      ...(results === undefined ? {} : { results }),
    });

  const held = treeOf([specHeld, verificationHeld]);
  expect(nodeOf(held, empty)?.gaps).toEqual(["serves_nothing"]);
  expect(nodeOf(held, deleted)?.gaps).toEqual(["serves_not_requirement"]);
  expect(nodeOf(held, elsewhere)?.gaps).toEqual([]);
  expect(nodeOf(held, serving)?.gaps).toEqual([]);
  for (const id of [empty, deleted, elsewhere]) {
    expect(
      placementsOf(held, id).map((one) => one.parent),
      id
    ).toEqual([KEY]);
  }
  expect(placementsOf(held, serving).map((one) => one.parent)).toEqual([statement]);

  for (const [out, documents] of [
    ["no entry for the spec", [verificationHeld]],
    ["the spec's entry with no blocks", [{ artifactId: spec.id, blocks: [] }, verificationHeld]],
  ] as const) {
    const root = treeOf(documents);
    expect(nodeOf(root, deleted)?.gaps, out).toEqual([]);
    expect(nodeOf(root, empty)?.gaps, out).toEqual(["serves_nothing"]);
    expect(nodeOf(root, elsewhere)?.gaps, out).toEqual([]);
    expect(nodeOf(root, serving)?.gaps, out).toEqual([]);
  }

  const unread = treeOf([specHeld], checkedResults([{ blockId: "c-empty", results: [] }]));
  expect(nodeOf(unread, empty)?.state).toBe("no-result");
  expect(nodeOf(unread, empty)?.gaps).toEqual([]);
});

test("a check whose latest result records no negative control draws no gap", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const root = buildIssueTree({
    coverage: coverage([requirement("r1", "The first.")]),
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement")] },
      {
        artifactId: checks.id,
        blocks: [block("c1", "check", { serves: `dispatch://${KEY}/spec#b-r1` })],
      },
    ],
    issue: issueDetails([spec, checks]),
    results: checkedResults([{ blockId: "c1", results: [recorded("result-latest", "")] }]),
  });

  expect(placementsOf(root, "result-latest").map((one) => one.parent)).toEqual([
    blockNodeId(VERIFICATION, "c1"),
  ]);
  expect(nodesInOrder(root).flatMap((node) => node.gaps)).toEqual([]);
});

test("a requirement block outside the spec is no statement, and the spec's are, before coverage and after", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const statement = blockNodeId(SPEC, "r1");
  const planned = blockNodeId("plan-md", "r9");
  const treeOf = (covered: boolean): TreeNode =>
    buildIssueTree({
      ...(covered ? { coverage: coverage([requirement("r1", "The spec's own.")]) } : {}),
      documents: [
        { artifactId: spec.id, blocks: [block("r1", "requirement")] },
        { artifactId: plan.id, blocks: [block("r9", "requirement")] },
        {
          artifactId: checks.id,
          blocks: [
            block("c1", "check", { serves: `dispatch://${KEY}/spec#b-r1` }),
            block("c9", "check", { serves: `dispatch://${KEY}/artifact/plan-md#b-r9` }),
          ],
        },
      ],
      issue: {
        ...issueDetails([spec, plan, checks]),
        plan_artifact_id: plan.id,
        verification_artifact_id: checks.id,
      },
    });

  for (const covered of [false, true]) {
    const read = covered ? "after the coverage read" : "before the coverage read";
    const root = treeOf(covered);
    expect(nodeOf(root, statement)?.statement, read).toBe(true);
    expect(nodeOf(root, planned)?.type, read).toBe("requirement");
    expect(nodeOf(root, planned)?.statement, read).toBeUndefined();
    expect(
      presetView(root, "spec", "").root.children.map((row) => row.id),
      read
    ).toEqual([statement]);
    expect(filterSignals(root, "").spec, read).toEqual({ count: 1 });
    const body = verificationReading({
      checks: [],
      view: presetView(root, "verification", "").root,
    });
    expect(
      body.statements.map((held) => held.node.id),
      read
    ).toEqual([statement]);
    expect(statementCounts(body.statements), read).toEqual({ met: 0, not_met: 0, unknown: 1 });
    expect(
      placementsOf(root, blockNodeId(VERIFICATION, "c1")).map((one) => one.parent),
      read
    ).toEqual([statement]);
    expect(
      placementsOf(root, blockNodeId(VERIFICATION, "c9")).map((one) => one.parent),
      read
    ).toEqual([KEY]);
    expect(nodeOf(root, planned)?.children, read).toEqual([]);
    expect(nodeOf(root, blockNodeId(VERIFICATION, "c9"))?.gaps, read).toEqual([
      "serves_not_requirement",
    ]);
  }
});

test("a check block outside the Verification document draws no state and is counted nowhere", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const statement = blockNodeId(SPEC, "r1");
  const verified = blockNodeId(VERIFICATION, "c1");
  const planned = blockNodeId("plan-md", "c9");
  const serves = { serves: `dispatch://${KEY}/spec#b-r1` };
  const results = checkedResults([
    { blockId: "c1", results: [recorded("result-pass", "Break it and it fails.")] },
  ]);
  const treeOf = (answered: boolean): TreeNode =>
    buildIssueTree({
      coverage: coverage([{ ...requirement("r1", "The spec's own."), checks: 1 }]),
      documents: [
        { artifactId: spec.id, blocks: [block("r1", "requirement")] },
        { artifactId: plan.id, blocks: [block("c9", "check", serves)] },
        { artifactId: checks.id, blocks: [block("c1", "check", serves)] },
      ],
      issue: {
        ...issueDetails([spec, plan, checks]),
        plan_artifact_id: plan.id,
        verification_artifact_id: checks.id,
      },
      ...(answered ? { results } : {}),
    });

  const unread = treeOf(false);
  expect(nodeOf(unread, verified)?.state).toBe("no-result");
  expect(nodeOf(unread, planned)?.type).toBe("check");
  expect(nodeOf(unread, planned)?.state).toBeUndefined();

  const root = treeOf(true);
  expect(nodeOf(root, verified)?.state).toBe("passed");
  expect(nodeOf(root, planned)?.state).toBeUndefined();
  const view = presetView(root, "verification", "");
  expect(view.root.children.map((row) => row.children.map((child) => child.id))).toEqual([
    [verified],
  ]);
  expect(filterSignals(root, "").verification).toEqual({ count: 1 });
  const answered = results.checks ?? [];
  expect(
    verificationReading({ checks: answered, view: view.root }).statements.map((held) =>
      held.checks.map((one) => one.node.id)
    )
  ).toEqual([[verified]]);
  expect(statementStandings(root, answered).get(statement)).toEqual({
    covered: true,
    state: "met",
  });
  expect(treeRows(root).some((row) => row.kind === "node" && row.node.id === planned)).toBe(false);
  expect(
    treeRows(root).find((row) => row.kind === "node" && row.node.id === statement)
  ).toMatchObject({ expanded: false });
});

function stateOfOneCheck(
  payload: Partial<CheckBlock>,
  results: readonly CheckResult[]
): string | undefined {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const root = buildIssueTree({
    documents: [{ artifactId: checks.id, blocks: [block("c1", "check")] }],
    issue: issueDetails([spec, checks]),
    results: checkedResults([{ blockId: "c1", payload, results }]),
  });
  return nodeOf(root, blockNodeId(VERIFICATION, "c1"))?.state;
}

const WITHDRAWN: NonNullable<CheckResult["retracted"]> = {
  actor: { id: "alice", kind: "user" },
  created_at: "2026-11-06T00:00:00Z",
  reason: "The run was against the wrong branch.",
};

test("a check whose only pass was retracted is drawn as retracted, not as failed", () => {
  expect(
    stateOfOneCheck({ pass_stands: { answer: "no" } }, [
      recorded("result-withdrawn", "Keep the pass and it stands.", { retracted: WITHDRAWN }),
    ])
  ).toBe("retracted");
  expect(nodeStateWord("retracted")).toBe("Retracted");
});

test("a check whose result stands and failed is still drawn as failed", () => {
  expect(
    stateOfOneCheck({ pass_stands: { answer: "no" } }, [
      recorded("result-failed", "Fix the fault and it passes.", { failed: 1, verdict: "fail" }),
    ])
  ).toBe("failed");
  expect(
    stateOfOneCheck({ pass_stands: { answer: "no" } }, [
      recorded("result-failed", "Fix the fault and it passes.", { failed: 1, verdict: "fail" }),
      recorded("result-withdrawn", "Keep the pass and it stands.", { retracted: WITHDRAWN }),
    ])
  ).toBe("failed");
});

test("a retracted pass over an older pass at another commit is out of date, not failed", () => {
  expect(
    stateOfOneCheck({ pass_stands: { answer: "no" } }, [
      recorded("result-withdrawn", "Keep the pass and it stands.", { retracted: WITHDRAWN }),
      recorded("result-elsewhere", "Keep the pass and it stands.", {
        commit_sha: "d".repeat(40),
        commit_stands: { answer: "other_commit" },
      }),
    ])
  ).toBe("older");
  expect(nodeStateWord("older")).toBe("Out of date");
});

test("a retracted pass over an older fail that stands is drawn as failed", () => {
  expect(
    stateOfOneCheck({ pass_stands: { answer: "no" } }, [
      recorded("result-withdrawn", "Keep the pass and it stands.", { retracted: WITHDRAWN }),
      recorded("result-failed", "Fix the fault and it passes.", { failed: 1, verdict: "fail" }),
    ])
  ).toBe("failed");
  expect(
    stateOfOneCheck({ pass_stands: { answer: "no" } }, [
      recorded("result-withdrawn", "Keep the pass and it stands.", {
        commit_sha: "d".repeat(40),
        commit_stands: { answer: "other_commit" },
        retracted: WITHDRAWN,
      }),
      recorded("result-failed", "Fix the fault and it passes.", { failed: 1, verdict: "fail" }),
    ])
  ).toBe("failed");
});

test("a check reads one state whatever order the read sends its results in", () => {
  const failed = recorded("result-failed", "Fix the fault and it passes.", {
    created_at: "2026-11-05T00:00:00Z",
    failed: 1,
    verdict: "fail",
  });
  const elsewhere = recorded("result-elsewhere", "Keep the pass and it stands.", {
    commit_sha: "d".repeat(40),
    commit_stands: { answer: "other_commit" },
    created_at: "2026-11-06T00:00:00Z",
  });
  for (const [order, results] of [
    ["newest first", [elsewhere, failed]],
    ["oldest first", [failed, elsewhere]],
  ] as const) {
    expect(
      checkStanding({ pass_stands: { answer: "no" }, results: [...results], when: "before_merge" }),
      order
    ).toMatchObject({ stands: { id: "result-failed" }, state: "failed" });
    expect(stateOfOneCheck({ pass_stands: { answer: "no" } }, results), order).toBe("failed");
  }
});

test("a pass and then a fail at the basis read Failed under a newer fail elsewhere", () => {
  const results = [
    recorded("result-elsewhere", "Fix the fault and it passes.", {
      commit_sha: "d".repeat(40),
      commit_stands: { answer: "other_commit" },
      created_at: "2026-11-07T00:00:00Z",
      failed: 1,
      verdict: "fail",
    }),
    recorded("result-failed", "Fix the fault and it passes.", {
      created_at: "2026-11-06T00:00:00Z",
      failed: 1,
      verdict: "fail",
    }),
    recorded("result-passed", "Break it and it fails.", { created_at: "2026-11-05T00:00:00Z" }),
  ];

  expect(
    checkStanding({ pass_stands: { answer: "yes" }, results, when: "before_merge" })
  ).toMatchObject({
    stands: { id: "result-failed" },
    state: "failed",
  });
  expect(stateOfOneCheck({ pass_stands: { answer: "yes" } }, results)).toBe("failed");
});

test("a check the server sends no pass_stands for says the page could not read its state", () => {
  expect(stateOfOneCheck({ pass_stands: undefined }, [recorded("result-only", "A control.")])).toBe(
    "unreadable"
  );
  expect(nodeStateWord("unreadable")).toBe("Could not read");
});

function readingOf(words: string): DisplayTree {
  return {
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "doc",
  };
}

test("a node holds the server's reading of its text where its read sends one", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const question: Ask = {
    anchor: null,
    answer: null,
    author: { id: "planner", kind: "session" },
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    block_id: null,
    created_at: "2026-11-05T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: KEY,
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: "Which **width**?",
    state: "open",
    urgency: "med",
  };
  const message = thread("m1", "2026-11-05T10:00:00Z");
  const root = buildIssueTree({
    asks: [{ ...question, question_tree: readingOf("ask") }],
    comments: [{ ...comment("c1", "2026-11-05T09:00:00Z"), body_tree: readingOf("comment") }],
    coverage: coverage([requirement("r1", "The **first**.")]),
    decisions: decisions([decision("d1", "## Keep it", [], readingOf("decision"))]),
    issue: issueDetails([spec, checks]),
    messages: [{ ...message, message: { ...message.message, body_tree: readingOf("message") } }],
    results: checkedResults([{ blockId: "c1", results: [recorded("res-1", "A control.")] }]),
  });

  const held = (id: string) => {
    const node = nodeOf(root, id);
    return { source: node?.source, tree: node?.tree };
  };
  expect(held(blockNodeId(SPEC, "d1"))).toEqual({
    source: { id: "artifact-spec", issue: KEY, kind: "artifact" },
    tree: readingOf("decision"),
  });
  expect(held("ask-1")).toEqual({
    source: { id: "ask-1", issue: KEY, kind: "ask" },
    tree: readingOf("ask"),
  });
  expect(held("c1")).toEqual({
    source: { id: "c1", issue: KEY, kind: "comment" },
    tree: readingOf("comment"),
  });
  expect(held("m1")).toEqual({
    source: { id: "m1", issue: KEY, kind: "message" },
    tree: readingOf("message"),
  });
  for (const id of [blockNodeId(SPEC, "r1"), blockNodeId(VERIFICATION, "c1"), "res-1"]) {
    expect({ id, ...held(id) }).toEqual({ id, source: undefined, tree: undefined });
  }
});

test("the words of a statement, a check and a block keep the references of their reading", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const cited = "dispatch://CORE-7";
  const reading = readingOf(`Read ${cited} first.`);
  const root = buildIssueTree({
    coverage: coverage([{ ...requirement("r1", "Read first."), text_tree: reading }]),
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement")] },
      { artifactId: checks.id, blocks: [block("c1", "check")] },
      { artifactId: plan.id, blocks: [block("t1", "plan_task")] },
    ],
    issue: issueDetails([spec, checks, plan]),
    results: checkedResults([
      { blockId: "c1", payload: { text: "Read first.", text_tree: reading }, results: [] },
    ]),
    targets: [
      {
        gone: false,
        kind: "block",
        name: "Read first.",
        ref: `dispatch://${KEY}/artifact/plan-md#b-t1`,
        text_tree: reading,
      },
    ],
  });

  for (const id of [
    blockNodeId(SPEC, "r1"),
    blockNodeId(VERIFICATION, "c1"),
    blockNodeId("plan-md", "t1"),
  ]) {
    const node = nodeOf(root, id);
    expect(node?.text, id).toBe("Read first.");
    expect(node === undefined ? "" : nodeWords(node), id).toBe(`Read ${cited} first.`);
  }
});

function planTasks(words: readonly string[], read: boolean): TreeNode {
  const plan = artifact("artifact-plan", "plan-md", "plan.md");
  const refOf = (id: string): string => `dispatch://${KEY}/artifact/plan-md#b-${id}`;
  return buildIssueTree({
    documents: [
      {
        artifactId: plan.id,
        blocks: [
          block("t0", "plan_task", { needs: refOf("t1") }),
          ...words.map((_, at) => block(`t${at + 1}`, "plan_task")),
        ],
      },
    ],
    issue: issueDetails([plan]),
    targets: words.map(
      (text, at): ReferenceTarget => ({
        gone: false,
        kind: "block",
        name: `:::plan_task{#t${at + 1}}\n${text}\n:::`,
        ref: refOf(`t${at + 1}`),
        ...(read ? { text_tree: readingOf(text) } : {}),
      })
    ),
  });
}

test("a bare address in a node's line reads as written until it is named, from a reading and from stored text", async () => {
  const lines = [
    ["Do it as dispatch://CORE-2 says. Then more.", "Do it as dispatch://CORE-2 says."],
    [
      "As dispatch://ACME-1196/spec#b-r1, read it first. Then more.",
      "As dispatch://ACME-1196/spec#b-r1, read it first.",
    ],
    ["It is in dispatch://CORE-2/comment/c9. Then more.", "It is in dispatch://CORE-2/comment/c9."],
  ] as const;
  for (const [sent, read] of [
    ["a reading", true],
    ["no reading", false],
  ] as const) {
    const root = planTasks(
      lines.map(([words]) => words),
      read
    );
    for (const [at, [words, line]] of lines.entries()) {
      const task = nodeOf(root, blockNodeId("plan-md", `t${at + 1}`));
      expect(task?.text, sent).toBe(words);
      expect(task === undefined ? "" : nodeLineOf(task), sent).toBe(line);
    }
    expect(nodeOf(root, blockNodeId("plan-md", "t0"))?.chips.map(nameOf), sent).toEqual([
      read ? "Do it as CORE-2 says." : NODE_TYPE_NAMES.plan_task,
    ]);
  }
  const task = nodeOf(planTasks([lines[0][0]], true), blockNodeId("plan-md", "t1"));
  const projected = renderHook(
    () => usePlainHeadline(task?.tree, undefined, { taskComments: WHOLE_TEXT }),
    {
      wrapper: publishingNames(new Map([["dispatch://CORE-2", "Warm the cache"]])),
    }
  );
  try {
    await waitFor(() =>
      expect(projected.result.current.text?.text).toBe("Do it as CORE-2 says. Then more.")
    );
  } finally {
    projected.unmount();
  }
});

test("a chip naming a comment whose body holds a bare address names it by its citation", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const ref = `dispatch://${KEY}/comment/comment-9`;
  const body =
    "**Hold** until dispatch://CORE-2 lands, as [the spec](dispatch://CORE-2/spec) says.";
  const name = `${KEY} · comment`;
  const reads = {
    decisions: decisions([{ ...decision("d1", "Keep it.", []), links: [linkTo(ref, "comment")] }]),
    issue: issueDetails([spec]),
    targets: [{ gone: false, kind: "comment", name: body, ref }],
  };

  const chips = nodeOf(buildIssueTree(reads), blockNodeId(SPEC, "d1"))?.chips;
  expect(chips?.map((chip) => ({ name: nameOf(chip), ref: chip.ref }))).toEqual([{ name, ref }]);
  expect([...namesOf(reads)]).toEqual([[ref, name]]);
});

test("a stored text read to plain words holds the words of the server's reading of it", () => {
  for (const [stored, reading] of [
    ["Hold the deploy.\n\n<!-- legion-outbox:11715 -->", "Hold the deploy."],
    [
      'Fixed in abc1234.\n\n<!-- legion: {"session":"s-1","phase":"implementing"} -->',
      "Fixed in abc1234.",
    ],
    [
      "Done. <sub>Posted by the Legion implementer.</sub>",
      "Done. Posted by the Legion implementer.",
    ],
    ["See [the doc](https://example.com/a_(b)) first.", "See the doc first."],
    ["| Reading | At 1440 px |\n|---|---|\n| one | two |", "Reading At 1440 px one two"],
    ["~~gone~~ and ~also~ gone.", "gone and also gone."],
    ["* * *\n\nAfter the rule.", "After the rule."],
  ] as const) {
    const names = projectedNames(
      new Map([["stored", { taskComments: WHOLE_TEXT, tree: storedReading(stored) }]])
    );
    expect(names.get("stored"), stored).toBe(reading);
  }
  expect(
    nodeLineOf({ id: "c1", text: "Intro line:\n- item one\n- item two", type: "comment" })
  ).toBe("Intro line:");

  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const ref = `dispatch://${KEY}/message/message-9`;
  const reads = {
    decisions: decisions([{ ...decision("d1", "Keep it.", []), links: [linkTo(ref, "message")] }]),
    issue: issueDetails([spec]),
    targets: [
      {
        gone: false,
        kind: "message",
        name: "Hold the deploy.\n\n<!-- legion-outbox:11715 -->",
        ref,
      },
    ],
  };
  const chips = nodeOf(buildIssueTree(reads), blockNodeId(SPEC, "d1"))?.chips;
  expect(chips?.map(nameOf)).toEqual([`${KEY} · message`]);
  expect([...namesOf(reads)]).toEqual([[ref, `${KEY} · message`]]);
});

test("a node's words keep the bare address its line reads", () => {
  const words = "Do it as dispatch://CORE-2 says. Then more.";
  for (const [sent, read] of [
    ["a reading", true],
    ["no reading", false],
  ] as const) {
    const task = nodeOf(planTasks([words], read), blockNodeId("plan-md", "t1"));
    expect(task === undefined ? "" : nodeWords(task), sent).toBe(words);
    expect(task === undefined ? "" : nodeLineOf(task), sent).toBe(
      "Do it as dispatch://CORE-2 says."
    );
  }
});

test("the raw words of a reading and of a stored text keep each address as written", () => {
  const reading = "Do it as dispatch://CORE-2 says.";
  const task = nodeOf(planTasks([reading], true), blockNodeId("plan-md", "t1"));
  expect(task?.tree).toBeDefined();
  expect(task === undefined ? "" : nodeLineOf(task)).toBe(reading);
  const tree = storedReading("Do it as **dispatch://CORE-2** says, see <dispatch://CORE-3>.");
  expect(wordsOf(tree)).toBe("Do it as dispatch://CORE-2 says, see dispatch://CORE-3.");
  expect(
    projectedNames(new Map([["stored", { taskComments: WHOLE_TEXT, tree }]])).get("stored")
  ).toBe("Do it as CORE-2 says, see CORE-3.");
});

test("a string that only looks like an address stays as written in a node's line", () => {
  const words =
    "Not dispatch://CORE-2/nowhere, dispatch://core-2 or dispatch:// but dispatch://CORE-2.";
  for (const [sent, read] of [
    ["a reading", true],
    ["no reading", false],
  ] as const) {
    const task = nodeOf(planTasks([words], read), blockNodeId("plan-md", "t1"));
    expect(task === undefined ? "" : nodeLineOf(task), sent).toBe(words);
  }
});

test("a node with no reading takes its line from its stored text's first line of words", () => {
  const words = "Do it as dispatch://CORE-2 says.";
  for (const [sent, read] of [
    ["a reading", true],
    ["no reading", false],
  ] as const) {
    const task = nodeOf(planTasks([words], read), blockNodeId("plan-md", "t1"));
    expect(task?.tree === undefined, sent).toBe(!read);
    expect(task === undefined ? "" : nodeLineOf(task), sent).toBe(words);
  }
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const ruled = decision("d1", "---\n\nDo it as **dispatch://CORE-2** says.", []);
  const headed = decision("d2", "## Title\n\nDo it as **dispatch://CORE-2** says.", []);
  const root = buildIssueTree({
    decisions: decisions([ruled, headed]),
    issue: issueDetails([spec]),
  });
  for (const [row, line] of [
    [ruled, "Do it as dispatch://CORE-2 says."],
    [headed, "Title"],
  ] as const) {
    const node = nodeOf(root, blockNodeId(SPEC, row.block_id));
    expect(node?.tree, row.block_id).toBeUndefined();
    expect(node === undefined ? "" : nodeLineOf(node), row.block_id).toBe(line);
  }
});

function DrawnLine({ node }: { node: Parameters<typeof useNodeLine>[0] }): ReactNode {
  const { line, reads } = useNodeLine(node, { surface: "node-row-first-line" });
  return createElement("p", { "data-line": node.id }, line, reads);
}

test("the lines of more stored texts than the memo holds are drawn again without parsing them again", () => {
  const texts = Array.from(
    { length: 900 },
    (_, at) =>
      `The run \`bun run test:web web/src/case-${at}.test.ts\` ends with **0 fail**, and names each test below as passed.\n` +
      `- the first named test of case ${at}: pass\n- the second named test of case ${at}: pass\n` +
      `${"It held at the head, read with the junit report. ".repeat(12)}`
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = (names: ReadonlyMap<string, string>): ReactElement =>
    createElement(
      QueryClientProvider,
      { client },
      createElement(
        ReferenceNamesProvider,
        null,
        createElement(Publisher, { published: publishedNames(names) }),
        ...texts.map((text, at) =>
          createElement(DrawnLine, {
            key: at,
            node: { id: `result-${at}`, text, type: "result" },
          })
        )
      )
    );
  const view = render(page(new Map()));
  try {
    expect(view.container.querySelector('[data-line="result-899"]')?.textContent).toBe(
      "The run bun run test:web web/src/case-899.test.ts ends with 0 fail, and names each test below as…"
    );
    const parses = countEngineParses();
    try {
      view.rerender(page(new Map([["dispatch://CORE-9", "Warm the cache"]])));
      expect(parses.count()).toBe(0);
    } finally {
      parses.restore();
    }
  } finally {
    view.unmount();
  }
});

test("an issue addresses a node as its tree does, from the issue alone", () => {
  const issue = issueDetails([artifact("a-spec", SPEC, "spec.md", true)]);
  const references = [
    `dispatch://${KEY}`,
    `dispatch://${KEY}/spec`,
    `dispatch://${KEY}/spec#b-r1`,
    `dispatch://${KEY}/artifact/plan-md`,
    `dispatch://${KEY}/artifact/plan-md#b-t1`,
    `dispatch://${KEY}/ask/a1`,
    `dispatch://${KEY}/comment/c1`,
    `dispatch://${KEY}/message/m1`,
    "dispatch://CORE-2/spec#b-r1",
    "not a reference",
  ];
  const alone = nodeIdOf(issue);
  expect(references.map(alone)).toEqual([
    KEY,
    SPEC,
    blockNodeId(SPEC, "r1"),
    "plan-md",
    blockNodeId("plan-md", "t1"),
    "a1",
    "c1",
    "m1",
    undefined,
    undefined,
  ]);
  const context = treeContext({ issue });
  expect(references.map(context.nodeIdOf)).toEqual(references.map(alone));
});

test("a result node holds the server's reading of its observed text where the read sends one", () => {
  const spec = artifact("artifact-spec", SPEC, "spec.md", true);
  const checks = artifact("artifact-verification", VERIFICATION, "verification.md");
  const root = buildIssueTree({
    issue: issueDetails([spec, checks]),
    results: checkedResults([
      {
        blockId: "c1",
        results: [
          recorded("res-read", "A control.", {
            observed: "stored words",
            observed_tree: readingOf("Server words."),
          }),
          recorded("res-stored", "A control.", { observed: "Stored **words** only." }),
        ],
      },
    ]),
  });
  const read = nodeOf(root, "res-read");
  expect(read?.tree).toEqual(readingOf("Server words."));
  expect(read?.source).toBeUndefined();
  expect(read === undefined ? "" : nodeLineOf(read)).toBe("Server words.");
  const stored = nodeOf(root, "res-stored");
  expect(stored?.tree).toBeUndefined();
  expect(stored === undefined ? "" : nodeLineOf(stored)).toBe("Stored words only.");
});
