import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { heldPress } from "./held-press";

export interface QueryErrorProps {
  /** The failure itself. An agent list that is refilling (`isAgentListRefilling`) is not a
   *  failure to report: the shared refilling notice replaces `message`, as status, not alert. */
  error?: unknown;
  message: string;
  /** Omitted for a failure a retry cannot get past; no Retry is offered then. */
  onRetry?: () => void;
  /** Holds Retry while the retried request is in flight (`heldPress`): it keeps the focus and its
   *  Tab stop, and a press of it sends nothing then. */
  retrying?: boolean;
  /** Retry's box, added to its own look: none, as every surface draws it, unless the host draws
   *  its controls at another height, as Threads' boxes draw them by the pointer
   *  (dispatch://INFRA-6935, content U8). */
  retryClassName?: string;
}

/**
 * The line every view shows while Envoy's agent list refills, in place of any claim that an
 * agent is absent. One test id on every view, so a browser test finds it the same way on each.
 */
export function AgentListRefilling({ className }: { className?: string }): ReactNode {
  return (
    <p className={className} data-testid="agent-list-refilling" role="status">
      {AGENT_LIST_REFILLING}
    </p>
  );
}

/**
 * A retryable error state for a failed query or write, matching the Conversation
 * pin-state queue's affordance.
 */
export function QueryError({
  error,
  message,
  onRetry,
  retryClassName,
  retrying = false,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${refilling ? textSecondaryOnSurface : dangerText}`}
      role={refilling ? undefined : "alert"}
    >
      {/* A refusal that lists its findings one per line (`SPEC_FORM`) keeps those lines. */}
      {refilling ? <AgentListRefilling /> : <p className="whitespace-pre-line">{message}</p>}
      {onRetry === undefined ? null : (
        <button
          className={`font-medium underline refused:cursor-not-allowed refused:opacity-50${retryClassName === undefined ? "" : ` ${retryClassName}`}`}
          {...heldPress(retrying, onRetry)}
          type="button"
        >
          Retry
        </button>
      )}
    </div>
  );
}
