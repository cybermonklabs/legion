import { type ReactNode, useEffect, useRef } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { pressOfWrite, pressWriteOut, type WritePress } from "./focus-place";
import { heldPress } from "./held-press";

export interface QueryErrorProps {
  alert?: boolean;
  children?: ReactNode;
  compact?: boolean;
  error?: unknown;
  message: string;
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
  children,
  compact = false,
  error,
  message,
  onRetry,
  retryLabel = "Retry",
  retrying = false,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  const retryPress = useRef<WritePress>(null);
  useEffect(() => (retrying ? pressWriteOut(retryPress.current) : undefined), [retrying]);
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${compact ? "min-w-0" : ""} ${refilling ? textSecondaryOnSurface : dangerText}`}
      role={refilling || !alert ? undefined : "alert"}
    >
      {}
      {refilling ? (
        <AgentListRefilling />
      ) : (
        <p className={`break-words whitespace-pre-line ${compact ? "min-w-0" : ""}`}>{message}</p>
      )}
      {onRetry === undefined && children === undefined ? null : (
        <span className="flex shrink-0 items-center gap-3">
          {onRetry === undefined ? null : (
            // biome-ignore lint/plugin/native-control: main's Retry, moved into a row with the caller's Discard; the shared Button is a 44 px link or a bordered control, which would change every write note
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
          {children}
        </span>
      )}
    </div>
  );
}
