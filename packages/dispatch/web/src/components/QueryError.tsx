import type { FetchStatus } from "@tanstack/react-query";
import { type ReactNode, type Ref, useEffect, useRef } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { pressOfWrite, pressWriteOut, type WritePress } from "./focus-place";
import { heldPress } from "./held-press";
import { useRefusal } from "./RefusableButton";

export interface QueryErrorProps {
  alert?: boolean;
  error?: unknown;
  message: string;
  onRetry?: () => void;
  retryLabel?: string;
  retrying?: boolean;
  /** Why Retry is refused for now. */
  refusal?: string | null;
  retryRef?: Ref<HTMLButtonElement>;
}

export function AgentListRefilling({ className }: { className?: string }): ReactNode {
  return (
    <p className={className} data-testid="agent-list-refilling" role="status">
      {AGENT_LIST_REFILLING}
    </p>
  );
}

/** The words and the hold of a Retry over `reads`: it is busy while one reads or waits for the network. */
export function retryOver(
  reads: readonly { readonly fetchStatus: FetchStatus }[]
): Required<Pick<QueryErrorProps, "retryLabel" | "retrying">> {
  const retrying = reads.some((read) => read.fetchStatus !== "idle");
  return { retryLabel: retrying ? "Retrying…" : "Retry", retrying };
}

export function QueryError({
  alert = true,
  error,
  message,
  onRetry,
  refusal = null,
  retryLabel = "Retry",
  retryRef,
  retrying = false,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  const retryPress = useRef<WritePress>(null);
  const { props: reason, words } = useRefusal(refusal);
  useEffect(() => (retrying ? pressWriteOut(retryPress.current) : undefined), [retrying]);
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${refilling ? textSecondaryOnSurface : dangerText}`}
      role={refilling || !alert ? undefined : "alert"}
    >
      {}
      {refilling ? <AgentListRefilling /> : <p className="whitespace-pre-line">{message}</p>}
      {onRetry === undefined ? null : (
        <>
          <button
            className="font-medium underline refused:cursor-not-allowed refused:opacity-50"
            {...heldPress(retrying || refusal !== null, () => {
              retryPress.current = pressOfWrite();
              onRetry();
            })}
            {...reason}
            ref={retryRef}
            type="button"
          >
            {retryLabel}
          </button>
          {words}
        </>
      )}
    </div>
  );
}
