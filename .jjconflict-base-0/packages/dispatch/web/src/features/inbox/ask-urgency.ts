import type { AskUrgency } from "../../api/types";

export const URGENCY_LABELS: Record<AskUrgency, string> = {
  blocking: "Blocking",
  high: "High",
  low: "Low",
  med: "Medium",
};

export const ASK_URGENCIES_ASCENDING = ["low", "med", "high", "blocking"] as const;

export function askUrgency(value: string): AskUrgency {
  return ASK_URGENCIES_ASCENDING.find((known) => known === value) ?? "med";
}
