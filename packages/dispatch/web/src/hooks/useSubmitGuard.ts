import { useCallback, useMemo, useRef } from "react";

export interface RetryableMutation {
  retry: () => void;
  variables: unknown;
}

export interface SubmitGuard {
  guard: (fn: () => void) => boolean;
  held: () => boolean;
  release: () => void;
  retryLast: (mutation: RetryableMutation) => boolean;
}

export function useSubmitGuard(): SubmitGuard {
  const inFlight = useRef(false);
  const guard = useCallback((fn: () => void): boolean => {
    if (inFlight.current) {
      return false;
    }
    inFlight.current = true;
    fn();
    return true;
  }, []);
  const held = useCallback(() => inFlight.current, []);
  const release = useCallback(() => {
    inFlight.current = false;
  }, []);
  const retryLast = useCallback(
    ({ retry, variables }: RetryableMutation): boolean => {
      if (variables === undefined) {
        return false;
      }
      return guard(retry);
    },
    [guard]
  );
  return useMemo(() => ({ guard, held, release, retryLast }), [guard, held, release, retryLast]);
}
