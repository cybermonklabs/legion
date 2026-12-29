import { type ReactNode, useEffect, useRef } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { pressOfWrite, pressWriteOut, type WritePress } from "./focus-place";
import { heldPress } from "./held-press";

export interface QueryErrorProps {
  alert?: boolean;
  error?: unknown;
  message: string;
  oneLine?: boolean;
  onRetry?: () => void;
  retryLabel?: string;
  retrying?: boolean;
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
  oneLine = false,
  onRetry,
  retryLabel = "Retry",
  retrying = false,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  const retryPress = useRef<WritePress>(null);
  useEffect(() => (retrying ? pressWriteOut(retryPress.current) : undefined), [retrying]);
  return (
    <div
      className={`flex items-center gap-3 text-sm ${oneLine ? "min-w-0" : "flex-wrap"} ${refilling ? textSecondaryOnSurface : dangerText}`}
      role={refilling || !alert ? undefined : "alert"}
    >
      {}
      {refilling ? (
        <AgentListRefilling />
      ) : (
        <p
          className={oneLine ? "min-w-0 truncate" : "whitespace-pre-line"}
          title={oneLine ? message : undefined}
        >
          {message}
        </p>
      )}
      {onRetry === undefined ? null : (
        <button
          className="shrink-0 font-medium underline refused:cursor-not-allowed refused:opacity-50"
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
