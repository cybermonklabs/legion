import type { AskUrgency } from "../../api/types";
import { askBlockTint, askUrgencyAccent, badgeHigh, badgeLow, badgeMed } from "../../theme/classes";
import { badgeBlocking } from "../../theme/shell-classes";

export const URGENCY_BADGES: Record<AskUrgency, { bg: string; text: string }> = {
  blocking: badgeBlocking,
  high: badgeHigh,
  low: badgeLow,
  med: badgeMed,
};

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

const PAGE_URGENCY_ACCENT: Record<AskUrgency, string> = {
  blocking: "border-l-page-failed",
  high: "border-l-page-waiting",
  low: "border-l-page-hair",
  med: "border-l-page-question",
};

export function urgencyAccent(urgency: AskUrgency, surface: "main" | "page"): string {
  return surface === "main" ? askUrgencyAccent[urgency] : PAGE_URGENCY_ACCENT[urgency];
}

export function urgencyTint(urgency: AskUrgency): string {
  return askBlockTint[urgency];
}

export interface UrgencyMarks {
  readonly "data-list-part": "urgency";
  readonly "data-list-form": "accent";
}

export function urgencyMarks(form: "accent"): UrgencyMarks {
  return { "data-list-part": "urgency", "data-list-form": form };
}
