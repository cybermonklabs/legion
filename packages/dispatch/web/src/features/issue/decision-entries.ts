import type { Decision, DecisionEntry, IssueDecisions } from "../../api/types";
import { buildDispatchReference } from "../refs/routes";
import { documentSourceOf, type TextSource, textSourceOf } from "../refs/text-references";

/**
 * kept for one release: compat-objects
 */
export type DecisionsRead = Omit<IssueDecisions, "entries"> & {
  readonly entries?: IssueDecisions["entries"];
};

export function isDecisionEntry(entry: Pick<DecisionEntry, "answer_state" | "kind">): boolean {
  return entry.kind === "agent" || entry.answer_state === "answered";
}

export function isPersonDecision(entry: Pick<DecisionEntry, "decided_by" | "kind">): boolean {
  return entry.kind === "person" || entry.decided_by?.kind === "person";
}

export function decisionTextSource(
  entry: Pick<DecisionEntry, "node" | "question_document">,
  documentId: string | undefined,
  issueKey: string | undefined
): TextSource | undefined {
  return entry.node.kind === "ask"
    ? textSourceOf("ask", entry.node.id, issueKey, entry.question_document)
    : documentSourceOf(documentId, issueKey);
}

export function personDecisionAsk(
  entry: Pick<DecisionEntry, "from_ask" | "kind" | "node">
): string | undefined {
  if (entry.kind !== "person") return undefined;
  if (entry.node.kind === "ask") return entry.node.id;
  // kept for one release: compat-objects
  return entry.from_ask?.[0];
}

/**
 * kept for one release: compat-objects
 */
export function withEntries(read: DecisionsRead, issueKey: string): IssueDecisions {
  if (read.entries !== undefined) return { ...read, entries: read.entries };
  return {
    ...read,
    entries: [
      ...(read.open_questions ?? []).map((ask) => openQuestionEntry(ask, issueKey)),
      ...(read.decisions ?? []).map(sectionEntry),
    ],
  };
}

/**
 * kept for one release: compat-objects
 */
function openQuestionEntry(
  ask: NonNullable<DecisionsRead["open_questions"]>[number],
  issueKey: string
): DecisionEntry {
  return {
    answer: null,
    answer_state: "open",
    answered_at: null,
    answered_by: null,
    changed_at: null,
    changed_version: 0,
    decided_by: null,
    declined: false,
    declined_note: null,
    document: null,
    from_ask: [],
    kept: null,
    kept_by: null,
    kept_text_sum: null,
    kind: "person",
    multiple: ask.multiple,
    node: { id: ask.id, kind: "ask" },
    options: ask.options,
    question: ask.question,
    readings: [],
    ref: buildDispatchReference({ id: ask.id, key: ask.issue_key ?? issueKey, kind: "ask" }),
    replaced: false,
    resolution: null,
    selected: null,
    shaped: [],
    text: ask.question,
    text_sha256: "",
    ...(ask.question_tree === undefined ? {} : { text_tree: ask.question_tree }),
    uncertainty: null,
    uncertainty_reason: null,
    urgency: ask.urgency,
    waiting_review: false,
  };
}

/**
 * kept for one release: compat-objects
 */
function sectionEntry(decision: Decision): DecisionEntry {
  return {
    answer: null,
    answer_state: decision.kind === "person" ? "answered" : null,
    answered_at: null,
    answered_by: null,
    changed_at: decision.changed_at,
    changed_version: decision.changed_version,
    decided_by: null,
    declined: false,
    declined_note: null,
    document: null,
    from_ask: decision.asks ?? [],
    kept: decision.kept,
    kept_by: decision.kept?.kept_by ?? null,
    kept_text_sum: null,
    kind: decision.kind,
    multiple: null,
    node: { id: decision.ref, kind: "block" },
    options: null,
    question: null,
    readings: [],
    ref: decision.ref,
    replaced: decision.replaced,
    resolution: null,
    selected: null,
    shaped: decision.links ?? [],
    text: decision.text,
    text_sha256: decision.text_sha256,
    ...(decision.text_tree === undefined ? {} : { text_tree: decision.text_tree }),
    uncertainty: decision.unsure ? "high" : null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: decision.waiting_review,
  };
}
