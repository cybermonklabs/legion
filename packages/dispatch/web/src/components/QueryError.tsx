import { type ReactNode, useEffect, useRef } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { pressOfWrite, pressWriteOut, type WritePress } from "./focus-place";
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
   *  Tab stop, and a press of it sends nothing then. The press of Retry stays the reader's while
   *  this is true, however late the request lands (`pressWriteOut`). */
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
 * A retryable error state for a failed query or write, matching the Conversation
 * pin-state queue's affordance. Retry arms its own hand-off (`heldPress`) before calling
 * `onRetry`, which can clear the error and remove the focused button in the same commit.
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
  /** The press that last pressed Retry, read right after its arm (`pressOfWrite`). */
  const retryPress = useRef<WritePress>(null);
  // Retry's own hold keeps its press live only up to the write deadline. While what Retry sent is
  // out - a read as often as a write - it keeps that press the reader's however late it lands, as
  // a write does, so the landing that takes this line away hands the focus on.
  useEffect(() => (retrying ? pressWriteOut(retryPress.current) : undefined), [retrying]);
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
