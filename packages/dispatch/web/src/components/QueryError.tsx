import { Button } from "@legion/design/ui";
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
import { pageFailedText } from "../theme/classes";
import { dangerText, pageQuietText, textSecondaryOnSurface } from "../theme/shell-classes";
import { errorGoes } from "./focus-place";
import { PagePalette, usePageWords } from "./tooltips";

export interface QueryErrorProps {
  alert?: boolean;
  callerMovesFocus?: boolean;
  children?: ReactNode;
  compact?: boolean;
  error?: unknown;
  errorControl?: RefCallback<HTMLElement> | undefined;
  failure?: number | undefined;
  keepsRetry?: boolean;
  landing?: Parameters<typeof useReadButton>[0]["landing"];
  message: string;
  onRetry?: (() => unknown) | undefined;
  reads?: readonly ButtonRead[] | undefined;
  refused?: string | undefined;
  retryLabel?: string;
  retryName?: string | undefined;
  retryRef?: Ref<HTMLButtonElement> | undefined;
  retryWhat?: string | undefined;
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

export const RETRYING = "Retrying…";

export function QueryError({
  alert = true,
  callerMovesFocus = false,
  children,
  compact = false,
  error,
  errorControl,
  failure,
  keepsRetry = false,
  landing,
  message,
  onRetry,
  reads,
  refused,
  retryLabel = "Retry",
  retryName,
  retryRef,
  retryWhat,
  retrying = false,
  tone,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(useLastError(error));
  const sent = reads ?? [ownRead(retrying)];
  const own = sent.some((read) => read.error === error) ? undefined : error;
  const errors = [own, ...sent.map(lastErrorOf)].filter((each) => each != null);
  const helps = canReadAgain(errorWorthRetry(errors));
  const [helped, setHelped] = useState(helps);
  if (helped !== helps && !sent.some(readOut)) setHelped(helps);
  const offersRetry = onRetry !== undefined && (helped || keepsRetry);
  const line = useRef<HTMLDivElement>(null);
  const withheld = useRef(false);
  withheld.current = !helped;
  const retry = useReadButton({
    held: refused !== undefined,
    landing,
    reads: sent,
    ref: (control) => {
      if (control === null) return undefined;
      const detachRetry = attach(retryRef, control);
      const detachError = attach(errorControl, control);
      return () => {
        if (!callerMovesFocus) {
          if (withheld.current) errorGoes(control, line.current);
          else if (reads !== undefined) errorGoes(control);
        }
        detachRetry();
        detachError();
      };
    },
    start: () => void onRetry?.(),
    words: { busy: RETRYING, idle: retryLabel, onlyPressed: reads === undefined },
  });
  useLayoutEffect(
    () => (offersRetry || line.current === null ? undefined : attach(errorControl, line.current)),
    [errorControl, offersRetry]
  );
  const words = usePageWords();
  const onPage = words !== null;
  const role = refilling || !alert ? undefined : "alert";
  const quiet = onPage ? pageQuietText : textSecondaryOnSurface;
  const ink = refilling ? quiet : (tone ?? (onPage ? pageFailedText : dangerText));
  const busy = retry.label === RETRYING;
  const name = retryWhat === undefined ? retryName : `Retry loading ${retryWhat}`;
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${compact ? "min-w-0" : ""} ${onPage ? "" : ink}`}
      ref={line}
      role={onPage ? undefined : role}
    >
      {refilling ? (
        <AgentListRefilling className={onPage ? ink : undefined} />
      ) : (
        <p
          className={`wrap-anywhere whitespace-pre-line ${compact ? "min-w-0" : ""} ${onPage ? ink : ""}`}
          key={failure}
          role={onPage ? role : undefined}
        >
          {message}
        </p>
      )}
      {!offersRetry && children == null ? null : (
        <span className="flex shrink-0 items-center gap-3 any-pointer-coarse:min-h-11">
          {offersRetry ? (
            <PagePalette>
              <Button
                {...words?.pageChrome}
                {...retry.props}
                aria-label={busy ? name?.replace(/^Retry\b/u, RETRYING) : name}
                data-acts-at-once={reads === undefined ? "" : undefined}
                pending={retry.out}
                refused={refused}
                variant="link"
              >
                {retry.label}
              </Button>
            </PagePalette>
          ) : null}
          {children}
        </span>
      )}
    </div>
  );
}
