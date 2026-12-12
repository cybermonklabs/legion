import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnCanvas, textSecondaryOnSurface } from "../theme/shell-classes";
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
 * The line a page that keeps an agent list's rows through a failed refresh draws above them: the
 * refilling notice while the listener refills its list (`AgentListRefilling`), which is no failure
 * to report; else the refresh's failure, `error`, as an alert; and nothing while the list's latest
 * answer succeeded. The Agents page, the Machines page and a machine's page each keep their rows
 * that way and say it in the same words, so each draws this one line.
 */
export function AgentListRefreshLine({
  error,
  isError,
  refilling,
}: {
  error: string | undefined;
  isError: boolean;
  refilling: boolean;
}): ReactNode {
  return refilling ? (
    <AgentListRefilling className={`mb-3 text-sm ${textSecondaryOnCanvas}`} />
  ) : isError ? (
    <p className={`mb-3 text-sm ${dangerText}`} role="alert">
      Could not refresh agents: {error}
    </p>
  ) : null;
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
  retryLabel = "Retry",
  retrying = false,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${refilling ? textSecondaryOnSurface : dangerText}`}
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
