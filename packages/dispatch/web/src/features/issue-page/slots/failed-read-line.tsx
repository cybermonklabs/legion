import { createContext, type ReactNode, useCallback, useContext, useState } from "react";

import { pageFailedText, pageHeaderControl } from "../../../theme/classes";
import { pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";

export const FailedLineLeaves = createContext<(() => void) | undefined>(undefined);

export interface FailedReadLineProps {
  failure?: number;
  message: string;
  onRetry: () => void;
  retryLabel?: string;
  retrying: boolean;
  speaks?: boolean;
}

export function FailedReadLine({
  failure,
  message,
  onRetry,
  retryLabel = CONTROL_LABELS.retry,
  retrying,
  speaks = true,
}: FailedReadLineProps): ReactNode {
  const leaves = useContext(FailedLineLeaves);
  const [seen, setSeen] = useState({ failures: 0, retrying });
  let next = seen;
  if (seen.retrying !== retrying) {
    next = { failures: seen.retrying ? seen.failures + 1 : seen.failures, retrying };
    setSeen(next);
  }
  const line = useCallback(
    (element: HTMLDivElement | null) =>
      element === null
        ? undefined
        : () => {
            if (element.contains(document.activeElement)) leaves?.();
          },
    [leaves]
  );
  return (
    <div className="flex flex-wrap items-center gap-3 text-sm" data-failed-read="" ref={line}>
      <p
        className={pageFailedText}
        key={failure ?? next.failures}
        role={speaks ? "alert" : undefined}
      >
        {message}
      </p>
      <button
        aria-busy={retrying || undefined}
        aria-disabled={retrying || undefined}
        className={`${pageHeaderControl} aria-busy:opacity-50`}
        onClick={() => {
          if (!retrying) onRetry();
        }}
        type="button"
        {...pageChrome}
      >
        {retryLabel}
      </button>
    </div>
  );
}
