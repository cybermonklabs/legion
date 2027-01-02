import {
  createContext,
  type ReactNode,
  type RefCallback,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { useCachedReads } from "../../../api/page-error";
import { isHandedFocus } from "../../../components/focus-place";
import { useErrorControl } from "../../../components/PageError";
import { QueryError } from "../../../components/QueryError";
import { useDelayedFocus } from "../../../components/reader-acts";
import { type ButtonRead, ownRead } from "../../../hooks/read-button";
import { FAILED_READ_WORDS } from "./failed-read-words";

export const FailedLineLeaves = createContext<(() => void) | undefined>(undefined);

export function useRetryFocus(following: string) {
  const acts = useRef<AbortController | undefined>(undefined);
  const armedFor = useRef<string | undefined>(undefined);
  const watch = useDelayedFocus();
  const retry = useCallback(() => {
    acts.current?.abort();
    armedFor.current = following;
    acts.current = watch(isHandedFocus);
  }, [following, watch]);
  useLayoutEffect(
    () => () => {
      if (armedFor.current !== following) return;
      acts.current?.abort();
      acts.current = undefined;
      armedFor.current = undefined;
    },
    [following]
  );
  return [armedFor.current === following ? acts : undefined, retry] as const;
}

export interface FailedReadLineProps {
  error?: unknown;
  errorControl?: RefCallback<HTMLElement>;
  failure?: number;
  message: string;
  onRetry: () => void;
  retryLabel?: string;
  retrying: boolean;
  speaks?: boolean;
  stateNow?: ButtonRead["stateNow"];
}

export function FailedReadLine({
  error,
  errorControl,
  failure,
  message,
  onRetry,
  retryLabel = FAILED_READ_WORDS.retry,
  retrying,
  speaks = true,
  stateNow,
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
    <div data-failed-read="" ref={line}>
      <QueryError
        alert={speaks}
        callerMovesFocus
        errorControl={errorControl}
        failure={failure ?? next.failures}
        keepsRetry
        message={message}
        onRetry={onRetry}
        reads={[ownRead(retrying, error, stateNow)]}
        retryLabel={retryLabel}
      />
    </div>
  );
}

export function RefusedReadLine({
  hashes,
  ...line
}: Omit<FailedReadLineProps, "errorControl"> & {
  readonly hashes: readonly string[];
}): ReactNode {
  const control = useErrorControl(useCachedReads(hashes));
  return <FailedReadLine {...line} {...(hashes.length === 0 ? {} : { errorControl: control })} />;
}
