import type {
  Actor,
  ArtifactV2,
  AskResolutionWithTrees,
  Decision,
  DecisionLink,
  IssueDetails,
} from "../../../api/types";
import type { WholeList } from "../../../api/whole-list";
import { DECISIONS_SLUG, decisionRef, KEY } from "../../decision-card/decision-fixture";
import type { TreeNode } from "../issue-tree";
import type { NodeType } from "../page-words";
import type { DecisionsAsk } from "./decisions-parts";

/**
 * What the Decisions filter's two unit tests are given: one issue, one tree, one decisions read
 * and the issue's asks, built by hand, so the model and the body are read without a server
 * (`decisions-parts.test.ts`, `DecisionsFilterBody.drawn.test.tsx`).
 *
 * The addresses are the ones this issue would answer with: a statement is a block of the spec,
 * a decision a block of `decisions.md`, and an ask its own id, so a tie resolves through the
 * page's own rule for addressing a node (`tree-drafts.ts`'s `treeContext`) and not through a
 * rule written here.
 *
 * The issue's key, the decisions document's slug, a decision's address and one decision of the
 * decisions read are the decision card's own fixture (`decision-card/decision-fixture.ts`), which
 * its tests read without importing this file (R22). This file builds on the first three and
 * exports none of them: a test that wants one imports it from there.
 */

export const SPEC_SLUG = "spec";

/** Who is reading, whose own words read as theirs (R34). */
export const READER = "alice";
export const READER_ACTOR: Actor = { id: READER, kind: "user" };

/** The agent that asks the questions and writes the decisions, by the title its session stamps
 *  on a write, which is the name the page draws it by. */
export const AGENT: Actor = {
  id: "session-architect",
  kind: "session",
  origin: { session_title: "Architect" },
};

/** One document of the issue. */
export function artifact(id: string, slug: string, primary = false): ArtifactV2 {
  return {
    created_at: "2026-11-05T00:00:00Z",
    created_by: READER_ACTOR,
    id,
    issue_key: KEY,
    kind: "doc",
    latest_version: null,
    latest_version_at: null,
    latest_version_size: null,
    name: slug,
    primary,
    project: "CORE",
    ref_key: `artifact:${id}`,
    session_id: null,
    slug,
    unsettled: null,
    version_count: 0,
  };
}

/** The issue's decisions document, which a Change is anchored to. */
export const DECISIONS_DOCUMENT = artifact("artifact-decisions", DECISIONS_SLUG);

/** The issue, with its spec and its decisions document, which is all the addressing rule reads
 *  of it. */
export function issueDetails(): IssueDetails {
  return {
    advances: [],
    advances_revision: 0,
    artifacts: [artifact("artifact-spec", SPEC_SLUG, true), DECISIONS_DOCUMENT],
    assignee: null,
    blocked_by: [],
    children: [],
    claim: null,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-11-05T00:00:00Z",
    created_by: READER_ACTOR,
    decisions_artifact_id: DECISIONS_DOCUMENT.id,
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
    primary_artifact_id: "artifact-spec",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    progress: { children: null, tasks: null },
    project: "CORE",
    rank: "U",
    reach: {
      holder_state: null,
      last_seen: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
      takeable_at: null,
    },
    referenced_by_count: 0,
    repo: null,
    resolved_repo: null,
    route: null,
    status: "todo",
    title: "The issue page draws one ordered body",
    updated_at: "2026-11-05T00:00:00Z",
    verification_artifact_id: "",
  };
}

/** One node of the tree, with the fields a case needs on it. */
export function node(partial: Partial<TreeNode> & { id: string; type: NodeType }): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    question: false,
    replaced: false,
    text: partial.id,
    transcluded: false,
    waiting: false,
    ...partial,
  };
}

/** The issue with `children` under it. */
export function issueTree(children: readonly TreeNode[]): TreeNode {
  return node({ children: [...children], id: KEY, type: "issue" });
}

/** The address of one block of the issue's spec. */
export const specRef = (block: string) => `dispatch://${KEY}/spec#b-${block}`;

/** One statement of the spec, by its block id. */
export function statement(block: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    id: `${SPEC_SLUG}#b-${block}`,
    reference: specRef(block),
    text: `The page draws ${block}. It draws nothing else.`,
    type: "requirement",
    ...partial,
  });
}

/** One question of the issue, asked by the agent, as the tree holds it. */
export function ask(id: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    at: "2026-11-10T08:00:00Z",
    author: AGENT,
    id,
    reference: `dispatch://${KEY}/ask/${id}`,
    text: `Question ${id}?`,
    type: "ask",
    ...partial,
  });
}

/** A question nobody has answered, whose turn is the reader's unless `waiting` says not. */
export function openAsk(id: string, waiting = true, partial: Partial<TreeNode> = {}): TreeNode {
  return ask(id, { question: true, state: "open", waiting, ...partial });
}

/** A question a person answered, with their answer on it as the tree holds one. */
export function answeredAsk(
  id: string,
  answer: { at: string; by?: Actor; selected?: string[]; text: string },
  partial: Partial<TreeNode> = {}
): TreeNode {
  return ask(id, {
    answer: {
      at: answer.at,
      by: answer.by ?? READER_ACTOR,
      selected: answer.selected ?? [],
      text: answer.text,
    },
    state: "answered",
    ...partial,
  });
}

/** How one ask was closed, as the asks read answers it beside the ask. */
export function closing(
  id: string,
  resolution: Partial<AskResolutionWithTrees> & { at: string; kind: string }
): DecisionsAsk {
  return { id, resolution: { actor: READER_ACTOR, reason: "", ...resolution } };
}

/** One decision of the decisions document as the tree draws it. */
export function decisionNode(block: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    id: `${DECISIONS_SLUG}#b-${block}`,
    reference: decisionRef(block),
    text: `The decision ${block}.`,
    type: "decision",
    ...partial,
  });
}

/** One `shaped` tie, as today's read carries it: a link from a block of the decision to the
 *  node `ref` names. */
export function shaped(ref: string, stale = false): DecisionLink {
  return {
    created_at: "2026-11-10T00:00:00Z",
    created_version: 1,
    from_block: "d",
    stale,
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

/** The decisions read over `made`, every page, as `api.getIssueDecisions` answers it: it names
 *  the decisions document they are blocks of by its `dispatch://` address, as the server's read
 *  does (`api/decisions.go`); a Change's anchor names the same document by its id, which the
 *  issue's documents tie to the address (`decisionsDocumentId`). */
export function decisionsRead(
  made: readonly Decision[]
): WholeList<"/api/v2/issues/{key}/decisions"> {
  return {
    document: `dispatch://${KEY}/artifact/${DECISIONS_SLUG}`,
    items: [...made],
    limit: 50,
    offset: 0,
    open_questions: [],
    total: made.length,
  };
}
