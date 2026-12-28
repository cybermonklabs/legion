import type {
  Actor,
  Artifact,
  Decision,
  DecisionEntry,
  DecisionLink,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
} from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import {
  askRef,
  issueDetails as decisionsIssueDetails,
  entryOf,
  node,
  READER,
  READER_ACTOR,
  SPEC_DOCUMENT,
  SPEC_SLUG,
  specRef,
} from "../decisions-filter/decisions-fixtures";
import type { TreeAsk, TreeNode } from "../issue-tree";

export function issueDetails(): IssueDetails & { artifacts: Artifact[] } {
  return { ...decisionsIssueDetails(), artifacts: [SPEC_DOCUMENT] };
}

export function shaped(ref: string): DecisionLink {
  return {
    changed_since_tie: false,
    created_at: "2026-11-14T10:00:00Z",
    created_version: 1,
    from_block: "d1",
    stale: false,
    to: {
      changed_at: null,
      changed_by: null,
      id: ref,
      kind: "block",
      made_at: null,
      made_by: null,
      parent: null,
      parent_version: null,
      ref,
    },
  };
}

export function decision(
  partial: Partial<Decision> & { block_id: string; kind: "agent" | "person" }
): Decision {
  const askId = partial.kind === "person" ? partial.asks?.[0] : undefined;
  return {
    asks: [],
    changed_at: "2026-11-14T12:00:00Z",
    changed_version: 1,
    heading: partial.block_id,
    kept: null,
    links: [],
    ref: askId === undefined ? specRef(partial.block_id) : askRef(askId),
    replaced: false,
    text: partial.block_id,
    text_sha256: "",
    unsure: false,
    waiting_review: false,
    ...partial,
  };
}

export function decisionsRead(made: readonly Decision[]): IssueDecisions {
  return {
    decisions: [],
    document: null,
    entries: made.map((row): DecisionEntry => entryOf(row, SPEC_DOCUMENT)),
    open_questions: [],
  };
}

export const statementRef = (block: string) => `dispatch://${KEY}/spec#b-${block}`;

export function statement(block: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    counts: { checks: 1, planTasks: 1 },
    id: `spec#b-${block}`,
    reference: statementRef(block),
    statement: true,
    text: `**${block.toUpperCase()}.** The page draws ${block}.`,
    type: "requirement",
    ...partial,
  });
}

export function answeredAsk(
  id: string,
  answer: { at?: string; by?: Actor; selected?: string[]; text: string },
  children: readonly TreeNode[] = []
): TreeNode {
  return node({
    answer: {
      at: answer.at ?? "2026-11-14T09:00:00Z",
      by: answer.by ?? READER_ACTOR,
      selected: answer.selected ?? [],
      text: answer.text,
    },
    at: "2026-11-14T08:00:00Z",
    author: { id: "session-architect", kind: "agent" },
    children: [...children],
    id,
    reference: `dispatch://${KEY}/ask/${id}`,
    state: "answered",
    text: "Does the built page work for you?",
    type: "ask",
  });
}

export function decisionNode(block: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    at: "2026-11-13T07:00:00Z",
    author: { id: "session-planner", kind: "agent" },
    id: `${SPEC_SLUG}#b-${block}`,
    reference: specRef(block),
    text: `The decision ${block}.`,
    type: "decision",
    ...partial,
  });
}

export function askRead(id: string, text: string): TreeAsk {
  return {
    anchor: null,
    answer: { at: "2026-11-14T09:00:00Z", selected: [], text, user: READER },
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-architect", kind: "agent" },
    block_id: null,
    created_at: "2026-11-14T08:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    kind: "question",
    multiple: false,
    options: [],
    question: "Does the built page work for you?",
    state: "answered",
    urgency: "med",
  };
}

export function coverageRead(blocks: readonly string[]): IssueCoverage {
  return {
    gaps: [],
    has_plan: false,
    issue: KEY,
    requirements: blocks.map((block) => ({
      block_id: block,
      checks: 1,
      gaps: [],
      plan_tasks: 1,
      ref: statementRef(block),
      text: `**${block.toUpperCase()}.** The page draws ${block}.`,
    })),
    spec_artifact_id: "artifact-spec",
  };
}
