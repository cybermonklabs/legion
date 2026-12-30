import { type ReactNode, useEffect, useRef } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { pressOfWrite, pressWriteOut, type WritePress } from "./focus-place";
import { heldPress } from "./held-press";

export interface QueryErrorProps {
  alert?: boolean;
  error?: unknown;
  message: string;
  onRetry?: () => void;
  retryLabel?: string;
  retrying?: boolean;
  tone?: string;
}

export function AgentListRefilling({ className }: { className?: string }): ReactNode {
  return (
    <p className={className} data-testid="agent-list-refilling" role="status">
      {AGENT_LIST_REFILLING}
    </p>
  );
}

export function QueryError({
  alert = true,
  error,
  message,
  onRetry,
  retryLabel = "Retry",
  retrying = false,
  tone = dangerText,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  const retryPress = useRef<WritePress>(null);
  useEffect(() => (retrying ? pressWriteOut(retryPress.current) : undefined), [retrying]);
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${refilling ? textSecondaryOnSurface : tone}`}
      role={refilling || !alert ? undefined : "alert"}
    >
      {}
      {refilling ? <AgentListRefilling /> : <p className="whitespace-pre-line">{message}</p>}
      {onRetry === undefined ? null : (
        <button
          className="font-medium underline refused:cursor-not-allowed refused:opacity-50"
          {...heldPress(retrying, () => {
            retryPress.current = pressOfWrite();
            onRetry();
          })}
          type="button"
        >
          {retryLabel}
        </button>
      )}
    </div>
  );
}
