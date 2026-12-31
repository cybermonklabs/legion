import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { useReadPress } from "./held-press";

export interface QueryErrorProps {
  alert?: boolean;
  error?: unknown;
  message: string;
  onRetry?: () => unknown;
  retryLabel?: string;
  retryName?: string;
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
  onRetry,
  retryLabel = "Retry",
  retryName,
  retrying = false,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  const retryPress = useReadPress(retrying, () => onRetry?.());
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${refilling ? textSecondaryOnSurface : dangerText}`}
      role={refilling || !alert ? undefined : "alert"}
    >
      {}
      {refilling ? <AgentListRefilling /> : <p className="whitespace-pre-line">{message}</p>}
      {onRetry === undefined ? null : (
        <button
          aria-label={retryName}
          className="font-medium underline refused:cursor-not-allowed refused:opacity-50"
          {...retryPress}
          type="button"
        >
          {retryLabel}
        </button>
      )}
    </div>
  );
}
