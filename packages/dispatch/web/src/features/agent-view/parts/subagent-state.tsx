import type { AgentStreamSubagent, AgentStreamSubagentState } from "@legion/contracts";
import { type ReactNode, useEffect, useState } from "react";

import { inlineWarningText, successText, textMutedOnCanvas } from "../../../theme/classes";
import { dangerText, textSecondaryOnCanvas } from "../../../theme/shell-classes";
import { SUBAGENT_STATE_WORDS } from "../plan-subagents";
import { formatDuration } from "./duration";

const CLOCK_MS = 1_000;

export function useNow(ticking: boolean): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (!ticking) return;
    setNow(Date.now());
    const clock = window.setInterval(() => setNow(Date.now()), CLOCK_MS);
    return () => window.clearInterval(clock);
  }, [ticking]);
  return now;
}

export function ranFor(subagent: AgentStreamSubagent, now: number): string | undefined {
  if (subagent.startedAt === undefined) return undefined;
  return formatDuration((subagent.endedAt ?? now) - subagent.startedAt);
}

const MARKS: Readonly<Record<AgentStreamSubagentState, ReactNode>> = {
  completed: <path d="M4.5 8.5l2.5 2.5 4.5-5" />,
  failed: <path d="M5 5l6 6M11 5l-6 6" />,
  incomplete: (
    <>
      <circle cx="8" cy="8" r="5.5" />
      <path d="M5.5 8h5" />
    </>
  ),
  pending: <circle cx="8" cy="8" r="5.5" />,
  running: (
    <>
      <circle cx="8" cy="8" r="5.5" />
      <path d="M8 2.5a5.5 5.5 0 0 1 0 11z" fill="currentColor" />
    </>
  ),
};

const TONES: Readonly<Record<AgentStreamSubagentState, string>> = {
  completed: successText,
  failed: dangerText,
  incomplete: inlineWarningText,
  pending: textMutedOnCanvas,
  running: textSecondaryOnCanvas,
};

export function SubagentState({ state }: { state: AgentStreamSubagentState }): ReactNode {
  return (
    <span
      className={`inline-flex shrink-0 items-center gap-1 text-xs ${TONES[state]}`}
      data-state={state}
      data-testid="agent-subagent-state"
    >
      <svg
        aria-hidden="true"
        className="h-4 w-4 shrink-0"
        fill="none"
        stroke="currentColor"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.5"
        viewBox="0 0 16 16"
      >
        {MARKS[state]}
      </svg>
      {SUBAGENT_STATE_WORDS[state]}
    </span>
  );
}
