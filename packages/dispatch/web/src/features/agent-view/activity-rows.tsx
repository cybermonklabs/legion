import type {
  AgentStreamPlanChange,
  AgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";
import type { ReactNode } from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { PLAN_LOOKS } from "./ActivityLists";

function changeWords({ content, from, to }: AgentStreamPlanChange): string {
  if (to === undefined) return `"${content}" removed`;
  const word = PLAN_LOOKS[to].word.toLowerCase();
  if (from !== undefined) return `"${content}" ${word}`;
  return to === "pending" ? `"${content}" added` : `"${content}" added, ${word}`;
}

function changesWords(count: number): string {
  return `${count} ${count === 1 ? "change" : "changes"}`;
}

export function planChangeWords(changes: readonly AgentStreamPlanChange[], omitted = 0): string {
  if (changes.length === 0) return omitted === 0 ? "no change" : changesWords(omitted);
  const more = omitted === 0 ? "" : ` · ${omitted} more ${omitted === 1 ? "change" : "changes"}`;
  if (
    changes.length > 1 &&
    changes.every(({ from, to }) => from === undefined && to === "pending")
  ) {
    return `${changes.length} to-dos added${more}`;
  }
  return `${changes.map(changeWords).join(" · ")}${more}`;
}

export const TO_DO = "To-do";

export function PlanLine({
  changes,
  omitted,
  status,
  toolCallId,
}: {
  changes: readonly AgentStreamPlanChange[];
  omitted: number | undefined;
  status: AgentStreamToolStatus;
  toolCallId: string;
}): ReactNode {
  const words = planChangeWords(changes, omitted);
  return (
    <div
      className={`my-1 flex min-h-8 min-w-0 items-center text-xs ${textSecondaryOnCanvas}`}
      data-kind="plan"
      data-status={status}
      data-testid="agent-tool-call"
      data-tool-call-id={toolCallId}
    >
      <TruncatedText className="min-w-0" title={`${TO_DO} · ${words}`}>
        <span className={`font-semibold ${textPrimaryOnCanvas}`} data-testid="agent-plan-line">
          {TO_DO}
        </span>{" "}
        · {words}
      </TruncatedText>
    </div>
  );
}
