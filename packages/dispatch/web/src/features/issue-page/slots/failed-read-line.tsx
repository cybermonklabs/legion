import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { QueryError } from "../../../components/QueryError";
import { useDelayedFocus } from "../../../components/reader-acts";
import { FAILED_READ_WORDS } from "./failed-read-words";

export const FailedLineLeaves = createContext<(() => void) | undefined>(undefined);

export function useRetryFocus(following: string) {
  const acts = useRef<AbortController | undefined>(undefined);
  const armedFor = useRef<string | undefined>(undefined);
  const watch = useDelayedFocus();
  const retry = useCallback(() => {
    acts.current?.abort();
    armedFor.current = following;
    acts.current = watch(() => false);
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
  failure?: number;
  message: string;
  onRetry: () => void;
  retrying: boolean;
  speaks?: boolean;
}

export function FailedReadLine({
  failure,
  message,
  onRetry,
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
    <div data-failed-read="" ref={line}>
      <QueryError
        alert={speaks}
        callerMovesFocus
        failure={failure ?? next.failures}
        message={message}
        onRetry={onRetry}
        retryLabel={FAILED_READ_WORDS.retry}
        retrying={retrying}
      />
    </div>
  );
}
