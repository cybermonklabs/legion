import { hashKey, type QueryKey } from "@tanstack/react-query";
import { type ReactNode, type Ref, type RefObject, useEffect, useRef, useState } from "react";

import type { WriteMethod } from "../../api/client";
import { QueryError } from "../../components/QueryError";
import {
  type RetryHandOff,
  type useFocusHandOff,
  useRetryHandOff,
} from "../../hooks/useFocusHandOff";
import { CONTROL_LABELS } from "./page-words";

export interface DetailsErrorLineProps {
  readonly error?: unknown;
  readonly failure?: number;
  readonly message: string;
  readonly onRetry?: () => void;
  readonly refused?: string | undefined;
  readonly retryRef?: Ref<HTMLButtonElement>;
  readonly retried?: RefObject<boolean>;
  readonly retrying?: boolean;
}

export function DetailsErrorLine({
  failure,
  onRetry,
  retried: retriedRef,
  ...line
}: DetailsErrorLineProps): ReactNode {
  useEffect(() => {
    if (retriedRef !== undefined) retriedRef.current = false;
  }, [failure, retriedRef]);
  return (
    <QueryError
      {...line}
      callerMovesFocus
      failure={failure}
      onRetry={
        onRetry &&
        (() => {
          if (retriedRef !== undefined) retriedRef.current = true;
          onRetry();
        })
      }
      retryLabel={CONTROL_LABELS.retry}
    />
  );
}

export function useTitlesRetry(
  read: Parameters<typeof retryRead<{ readonly isError: boolean }>>[0],
  queryKey: QueryKey,
  to: Parameters<typeof useFocusHandOff>[0]
): Pick<RetryHandOff, "retryRef"> & { readonly onRetry: () => void } {
  const key = hashKey(queryKey);
  const drawn = useRef(key);
  drawn.current = key;
  const pressedFor = useRef<string | null>(null);
  const { retried: pressedRef, retryRef } = useRetryHandOff((left) =>
    pressedFor.current === key ? to(left) : null
  );
  const onRetry = () => {
    const pressedKey = key;
    pressedFor.current = pressedKey;
    pressedRef.current = true;
    void retryRead(read)().then((answer) => {
      if (pressedFor.current !== pressedKey) return;
      if (drawn.current === pressedKey && !answer.isError) return;
      pressedFor.current = null;
      pressedRef.current = false;
    });
  };
  return { onRetry, retryRef };
}

export function retryRead<Answer>(read: {
  readonly refetch: (options: { cancelRefetch: boolean }) => Promise<Answer>;
}): () => Promise<Answer> {
  return () => read.refetch({ cancelRefetch: false });
}

export interface RowWrite<Variables> {
  readonly error: unknown;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly method?: WriteMethod | undefined;
  readonly repeatActsAgain?: boolean | undefined;
  readonly submittedAt: number;
  readonly variables: Variables | undefined;
}

export interface SaidFailure<Variables> {
  readonly count: number;
  readonly error: unknown;
  readonly method: WriteMethod | undefined;
  readonly repeatActsAgain: boolean | undefined;
  readonly submittedAt: number;
  readonly variables: Variables | undefined;
}

export function useSaidFailure<Variables>(
  write: RowWrite<Variables>
): SaidFailure<Variables> | null {
  const [said, setSaid] = useState<SaidFailure<Variables> | null>(null);
  let next = said;
  if (write.isError) {
    if (said === null || said.error !== write.error || said.submittedAt !== write.submittedAt) {
      next = {
        count: (said?.count ?? 0) + 1,
        error: write.error,
        method: write.method,
        repeatActsAgain: write.repeatActsAgain,
        submittedAt: write.submittedAt,
        variables: write.variables,
      };
    }
  } else if (
    !write.isPending ||
    said === null ||
    JSON.stringify(said.variables) !== JSON.stringify(write.variables)
  ) {
    next = null;
  }
  if (next !== said) setSaid(next);
  return next;
}
