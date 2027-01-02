import {
  type ReactNode,
  type Ref,
  type RefCallback,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import {
  AGENT_LIST_REFILLING,
  canReadAgain,
  errorWorthRetry,
  isAgentListRefilling,
} from "../api/client";
import {
  attach,
  type ButtonRead,
  lastErrorOf,
  ownRead,
  readOut,
  useReadButton,
} from "../hooks/read-button";
import { useLastError } from "../hooks/useLastError";
import { dangerText, textSecondaryOnSurface } from "../theme/shell-classes";
import { errorGoes } from "./focus-place";
import { useRefusal } from "./RefusableButton";

export interface QueryErrorProps {
  alert?: boolean;
  children?: ReactNode;
  compact?: boolean;
  error?: unknown;
  errorControl?: RefCallback<HTMLElement>;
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
  errorControl,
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
  const sent = reads ?? [ownRead(retrying)];
  const own = sent.some((read) => read.error === error) ? undefined : error;
  const errors = [own, ...sent.map(lastErrorOf)].filter((each) => each != null);
  const helps = canReadAgain(errorWorthRetry(errors));
  const [helped, setHelped] = useState(helps);
  if (helped !== helps && !sent.some(readOut)) setHelped(helps);
  const offersRetry = onRetry !== undefined && helped;
  const line = useRef<HTMLDivElement>(null);
  const withheld = useRef(false);
  withheld.current = !helped;
  const retry = useReadButton({
    held: refusal !== null,
    reads: sent,
    ref: (control) => {
      if (control === null) return undefined;
      const detachRetry = attach(retryRef, control);
      const detachError = attach(errorControl, control);
      return () => {
        if (withheld.current) errorGoes(control, line.current);
        else if (reads !== undefined) errorGoes(control);
        detachRetry();
        detachError();
      };
    },
    start: () => onRetry?.(),
    words: { busy: RETRYING, idle: retryLabel, onlyPressed: reads === undefined },
  });
  useLayoutEffect(
    () => (offersRetry || line.current === null ? undefined : attach(errorControl, line.current)),
    [errorControl, offersRetry]
  );
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${compact ? "min-w-0" : ""} ${refilling ? textSecondaryOnSurface : tone}`}
      ref={line}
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
              aria-busy={retry.out || undefined}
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
