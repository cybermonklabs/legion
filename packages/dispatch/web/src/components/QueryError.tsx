import { type ReactNode, type Ref, useState } from "react";

import { AGENT_LIST_REFILLING, canReadAgain, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { useReadPress } from "./held-press";

export interface QueryErrorProps {
  alert?: boolean;
  children?: ReactNode;
  compact?: boolean;
  error?: unknown;
  message: string;
  onRetry?: () => unknown;
  retryLabel?: string;
  retryName?: string;
  retryRef?: Ref<HTMLButtonElement>;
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
  children,
  compact = false,
  error,
  message,
  onRetry,
  retryLabel = "Retry",
  retryName,
  retryRef,
  retrying = false,
  tone = dangerText,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  const helps = canReadAgain(error);
  const [helped, setHelped] = useState(helps);
  if (!retrying && helped !== helps) setHelped(helps);
  const offersRetry = onRetry !== undefined && helped;
  const retryPress = useReadPress(retrying, () => onRetry?.());
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${compact ? "min-w-0" : ""} ${refilling ? textSecondaryOnSurface : tone}`}
      role={refilling || !alert ? undefined : "alert"}
    >
      {}
      {refilling ? (
        <AgentListRefilling />
      ) : (
        <p className={`wrap-anywhere whitespace-pre-line ${compact ? "min-w-0" : ""}`}>{message}</p>
      )}
      {!offersRetry && children == null ? null : (
        <span className="flex shrink-0 items-center gap-3">
          {!offersRetry ? null : (
            // biome-ignore lint/plugin/native-control: main's Retry, moved into a row with the caller's Discard; the shared Button is a 44 px link or a bordered control, which would change every write note
            <button
              aria-busy={retrying || undefined}
              aria-label={retryName}
              className="font-medium underline refused:cursor-not-allowed refused:opacity-50"
              {...retryPress}
              ref={retryRef}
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
