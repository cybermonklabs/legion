import { type ReactNode, type Ref, useState } from "react";

import {
  AGENT_LIST_REFILLING,
  canReadAgain,
  errorWorthRetry,
  isAgentListRefilling,
} from "../api/client";
import { attach, type ButtonRead, ownRead, useReadButton } from "../hooks/read-button";
import { useLastError } from "../hooks/useLastError";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { errorGoes } from "./focus-place";
import { useRefusal } from "./RefusableButton";

export interface QueryErrorProps {
  alert?: boolean;
  children?: ReactNode;
  compact?: boolean;
  error?: unknown;
  message: string;
  onRetry?: () => void;
  reads?: readonly ButtonRead[];
  retryLabel?: string;
  retryWhat?: string;
  retrying?: boolean;
  refusal?: string | null;
  retryRef?: Ref<HTMLButtonElement>;
  tone?: string;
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
  children,
  compact = false,
  error,
  message,
  onRetry,
  reads,
  refusal = null,
  retryLabel = "Retry",
  retryRef,
  retryWhat,
  retrying = false,
  tone = dangerText,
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
  const failures = (reads ?? []).map((read) => read.error).filter((failed) => failed != null);
  const helps = canReadAgain(error ?? errorWorthRetry(failures));
  const [helped, setHelped] = useState(helps);
  if (!retry.out && helped !== helps) setHelped(helps);
  const offersRetry = onRetry !== undefined && helped;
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
              aria-label={
                retryWhat === undefined ? undefined : `${retry.label} loading ${retryWhat}`
              }
              className="font-medium underline refused:cursor-not-allowed refused:opacity-50"
              {...retry.props}
              {...reason}
              data-acts-at-once={reads === undefined ? "" : undefined}
              type="button"
            >
              {retry.label}
            </button>
          )}
          {children}
          {words}
        </span>
      )}
    </div>
  );
}
