import type { ReactNode, Ref } from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling } from "../api/client";
import { useLastError } from "../api/page-error";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { errorGoes } from "./focus-place";
import { useRefusal } from "./RefusableButton";
import { attach, type ButtonRead, ownRead, useReadButton } from "./read-button";

export interface QueryErrorProps {
  alert?: boolean;
  error?: unknown;
  message: string;
  onRetry?: () => void;
  reads?: readonly ButtonRead[];
  retryLabel?: string;
  retrying?: boolean;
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

export const RETRYING = "Retrying…";

export function QueryError({
  alert = true,
  error,
  message,
  onRetry,
  reads,
  refusal = null,
  retryLabel = "Retry",
  retryRef,
  retrying = false,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(useLastError(error));
  const { props: reason, words } = useRefusal(refusal);
  const retry = useReadButton({
    held: refusal !== null,
    reads: reads ?? [ownRead(retrying)],
    ref: (control) => {
      if (control === null) return undefined;
      const detach = attach(retryRef, control);
      return () => {
        if (reads !== undefined) errorGoes(control);
        detach();
      };
    },
    start: () => onRetry?.(),
    words: { busy: reads === undefined ? retryLabel : RETRYING, idle: retryLabel },
  });
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${refilling ? textSecondaryOnSurface : dangerText}`}
      role={refilling || !alert ? undefined : "alert"}
    >
      {}
      {refilling ? <AgentListRefilling /> : <p className="whitespace-pre-line">{message}</p>}
      {onRetry === undefined ? null : (
        <>
          {/* biome-ignore lint/plugin/native-control: main's native control; the design Button takes no className, so it cannot draw this control unchanged */}
          <button
            className="font-medium underline refused:cursor-not-allowed refused:opacity-50"
            {...retry.props}
            {...reason}
            data-acts-at-once={reads === undefined ? "" : undefined}
            type="button"
          >
            {retry.label}
          </button>
          {words}
        </>
      )}
    </div>
  );
}
