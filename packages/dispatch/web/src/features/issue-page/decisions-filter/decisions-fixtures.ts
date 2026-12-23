import type {
  Actor,
  Artifact,
  AskResolutionWithTrees,
  Decision,
  DecisionEntry,
  DecisionLink,
  IssueDecisions,
  IssueDetails,
} from "../../../api/types";
import { decision, KEY, type MadeDecision } from "../../decision-card/decision-fixture";
import type { TreeNode } from "../issue-tree";
import type { NodeType } from "../page-words";
import type { DecisionsAsk } from "./decisions-parts";

export const SPEC_SLUG = "spec";

export const READER = "alice";
export const READER_ACTOR: Actor = { id: READER, kind: "user" };

export const AGENT: Actor = {
  id: "session-architect",
  kind: "session",
  origin: { session_title: "Architect" },
};

export function artifact(id: string, slug: string, primary = false): Artifact {
  return {
    created_at: "2026-11-05T00:00:00Z",
    created_by: READER_ACTOR,
    id,
    issue_key: KEY,
    kind: "doc",
    name: slug,
    primary,
    project: "CORE",
    ref_key: `artifact:${id}`,
    session_id: null,
    slug,
    versions: [],
  };
}

export const SPEC_DOCUMENT = artifact("artifact-spec", SPEC_SLUG, true);

export function issueDetails(): IssueDetails {
  return {
    advances: [],
    advances_revision: 0,
    artifacts: [SPEC_DOCUMENT],
    assignee: null,
    blocked_by: [],
    needs: [],
    children: [],
    claim: null,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-11-05T00:00:00Z",
    created_by: READER_ACTOR,
    decisions_artifact_id: "",
    design_gates: [],
    due_date: null,
    external_links: [],
    holder_state: null,
    key: KEY,
    labels: [],
    last_seen: null,
    last_seq: 1,
    number: 1,
    open_asks: [],
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: SPEC_DOCUMENT.id,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    progress: { children: null, tasks: null },
    project: "CORE",
    rank: "U",
    referenced_by_count: 0,
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "todo",
    takeable_at: null,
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

export const specRef = (block: string) => `dispatch://${KEY}/spec#b-${block}`;

export const askRef = (id: string) => `dispatch://${KEY}/ask/${id}`;

export function statement(block: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    id: `${SPEC_SLUG}#b-${block}`,
    reference: specRef(block),
    text: `The page draws ${block}. It draws nothing else.`,
    type: "requirement",
    ...partial,
  });
}

export function ask(id: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    at: "2026-11-10T08:00:00Z",
    author: AGENT,
    id,
    reference: askRef(id),
    text: `Question ${id}?`,
    type: "ask",
    ...partial,
  });
}

export function openAsk(id: string, waiting = true, partial: Partial<TreeNode> = {}): TreeNode {
  return ask(id, { question: true, state: "open", waiting, ...partial });
}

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

export function closing(
  id: string,
  resolution: Partial<AskResolutionWithTrees> & { at: string; kind: string }
): DecisionsAsk {
  return { id, resolution: { actor: READER_ACTOR, reason: "", ...resolution } };
}

export function decisionNode(block: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    id: `${SPEC_SLUG}#b-${block}`,
    reference: specRef(block),
    text: `The decision ${block}.`,
    type: "decision",
    ...partial,
  });
}

export function shaped(ref: string, stale = false): DecisionLink {
  return {
    changed_since_tie: !stale,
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

export function personDecision(id: string, partial: Partial<Decision> = {}): Decision {
  return decision("", {
    asks: [id],
    heading: `Question ${id}?`,
    kind: "person",
    ref: askRef(id),
    text: `Question ${id}?`,
    text_sha256: `sha256:${id}`,
    waiting_review: false,
    ...partial,
  });
}

export function entryOf(row: MadeDecision, spec: SpecDocument = SPEC_DOCUMENT): DecisionEntry {
  const person = row.kind === "person";
  const block = `${spec.ref_key}#${row.block_id}`;
  const decider: DecisionEntry["decided_by"] = person
    ? { id: READER, kind: "person" }
    : { id: AGENT.id, kind: "session" };
  return {
    answer: null,
    answer_state: person ? "answered" : null,
    answered_at: null,
    answered_by: null,
    changed_at: row.changed_at,
    changed_version: row.changed_version,
    decided_by: row.decided_by === undefined ? decider : row.decided_by,
    declined: false,
    declined_note: null,
    document: person
      ? null
      : {
          artifact_id: spec.id,
          block,
          block_id: row.block_id,
          ref: `dispatch://${KEY}/${spec.slug}`,
        },
    from_ask: person ? [] : (row.asks ?? []),
    kept: row.kept,
    kept_by: row.kept?.kept_by ?? null,
    kept_text_sum: row.kept === null ? null : row.text_sha256,
    kind: row.kind,
    multiple: null,
    node: person ? { id: row.asks?.[0] ?? "", kind: "ask" } : { id: block, kind: "block" },
    options: null,
    question: person ? row.heading : null,
    readings: [],
    ref: row.ref,
    replaced: row.replaced,
    resolution: null,
    selected: null,
    shaped: row.links,
    text: row.text,
    text_sha256: row.text_sha256,
    ...(row.text_tree === undefined ? {} : { text_tree: row.text_tree }),
    uncertainty: row.unsure ? "high" : null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: row.waiting_review,
  };
}

type SpecDocument = Pick<Artifact, "id" | "ref_key" | "slug">;

export function decisionsRead(
  made: readonly MadeDecision[],
  spec: SpecDocument = SPEC_DOCUMENT
): IssueDecisions {
  return {
    decisions: [],
    document: null,
    entries: made.map((row) => entryOf(row, spec)),
    open_questions: [],
  };
}
