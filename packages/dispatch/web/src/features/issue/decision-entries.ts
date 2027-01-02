import type { DecisionEntry } from "../../api/node-list";
import { documentSourceOf, type TextSource, textSourceOf } from "../refs/text-references";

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
