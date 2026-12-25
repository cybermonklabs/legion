import type { DecisionEntry } from "../../api/types";

export function isDecisionEntry(entry: Pick<DecisionEntry, "answer_state" | "kind">): boolean {
  return entry.kind === "agent" || entry.answer_state === "answered";
}

export function isPersonDecision(entry: Pick<DecisionEntry, "decided_by" | "kind">): boolean {
  return entry.kind === "person" || entry.decided_by?.kind === "person";
}

export function personDecisionAsk(entry: Pick<DecisionEntry, "kind" | "node">): string | undefined {
  return entry.kind === "person" && entry.node.kind === "ask" ? entry.node.id : undefined;
}
