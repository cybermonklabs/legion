import type { ReactNode } from "react";

import { isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { AGENT_LIST_REFILLING, RETRY_TEXT } from "./component-words";
import { heldPress } from "./held-press";

export interface QueryErrorProps {
  /** Whether the line is a live alert (`role="alert"`). `true` by default; `false` for a kept note
   *  drawn at load, which is not a change in this page. */
  alert?: boolean;
  /** The failure itself. An agent list that is refilling (`isAgentListRefilling`) is not a
   *  failure to report: the shared refilling notice replaces `message`, as status, not alert. */
  error?: unknown;
  message: string;
  /** Omitted for a failure a retry cannot get past; no Retry is offered then. */
  onRetry?: () => void;
  /** What Retry says, where it does something other than send the failed request again (Check
   *  again, which only reads). */
  retryLabel?: string;
  /** Holds Retry while the retried request is in flight (`heldPress`): it keeps the focus and its
   *  Tab stop, and a press of it sends nothing then. */
  retrying?: boolean;
  sr?: string;
}

/**
 * The line every view shows while Envoy's agent list refills, in place of any claim that an
 * agent is absent. One test id on every view, so a browser test finds it the same way on each.
 */
export function AgentListRefilling({ className }: { className?: string }): ReactNode {
  return (
    <p
      className={className}
      data-sr="sr-ask-agent-list-refilling"
      data-testid="agent-list-refilling"
      role="status"
    >
      {AGENT_LIST_REFILLING}
    </p>
  );
}

/**
 * A retryable error state for a failed query or write, matching the Conversation
 * pin-state queue's affordance.
 */
export function QueryError({
  alert = true,
  error,
  message,
  onRetry,
  retryLabel = RETRY_TEXT,
  retrying = false,
  sr: alertRegion,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  // The contract scanner reads the bare `sr` identifier on `data-sr={sr}`.
  const sr = refilling || !alert ? undefined : alertRegion;
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${refilling ? textSecondaryOnSurface : dangerText}`}
      data-sr={sr}
      role={refilling || !alert ? undefined : "alert"}
    >
      {/* A refusal that lists its findings one per line (`SPEC_FORM`) keeps those lines. */}
      {refilling ? <AgentListRefilling /> : <p className="whitespace-pre-line">{message}</p>}
      {onRetry === undefined ? null : (
        <button
          className="font-medium underline refused:cursor-not-allowed refused:opacity-50"
          {...heldPress(retrying, onRetry)}
          type="button"
        >
          {retryLabel}
        </button>
      )}
    </div>
  );
}
