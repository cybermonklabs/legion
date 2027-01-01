import { hashKey, type QueryKey } from "@tanstack/react-query";
import {
  type ReactNode,
  type Ref,
  type RefCallback,
  type RefObject,
  useEffect,
  useRef,
  useState,
} from "react";

import { AGENT_LIST_REFILLING, isAgentListRefilling, type WriteMethod } from "../../api/client";
import { type ReadState, useStateNow } from "../../api/page-error";
import { RETRYING } from "../../components/QueryError";
import { type ButtonRead, ownRead, useReadButton } from "../../hooks/read-button";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useLastError } from "../../hooks/useLastError";
import { pageFailedText } from "../../theme/classes";
import { pageQuietText, pressClearanceAround } from "../../theme/shell-classes";
import { PageButton } from "./PageButton";
import { CONTROL_LABELS } from "./page-words";

export interface DetailsErrorLineProps {
  readonly error?: unknown;
  readonly failure?: number;
  readonly landing?: Parameters<typeof useReadButton>[0]["landing"];
  readonly message: string;
  readonly onRetry?: () => void;
  readonly refused?: string | undefined;
  readonly retryRef?: Ref<HTMLButtonElement>;
  readonly retried?: RefObject<boolean>;
  readonly retrying?: boolean;
  readonly stateNow?: ButtonRead["stateNow"];
}

export function DetailsErrorLine({
  error,
  failure,
  landing,
  message,
  onRetry,
  refused,
  retryRef,
  retried,
  retrying,
  stateNow,
}: DetailsErrorLineProps): ReactNode {
  const saving = refused !== undefined;
  const [pressed, setPressed] = useState(false);
  const retry = useReadButton({
    held: saving,
    landing,
    ref: retryRef,
    reads: retrying === undefined ? [] : [ownRead(retrying, error, stateNow)],
    start: () => {
      setPressed(true);
      if (retried !== undefined) retried.current = true;
      onRetry?.();
    },
    words: { busy: RETRYING, idle: CONTROL_LABELS.retry },
  });
  const refilling = isAgentListRefilling(useLastError(error));
  // biome-ignore lint/correctness/useExhaustiveDependencies: a new failure is the answer to the press, so it ends the press's claim.
  useEffect(() => {
    if (retried !== undefined) retried.current = saving;
    if (!saving) setPressed(false);
  }, [failure, retried, saving]);
  return (
    <div className={`flex flex-wrap items-center gap-3 text-sm ${pressClearanceAround}`}>
      {refilling ? (
        <p className={pageQuietText} data-testid="agent-list-refilling" role="status">
          {AGENT_LIST_REFILLING}
        </p>
      ) : (
        <p className={pageFailedText} key={failure} role="alert">
          {message}
        </p>
      )}
      {onRetry === undefined ? null : (
        <PageButton
          {...retry.props}
          data-acts-at-once={retrying === undefined ? "" : undefined}
          pending={retry.out}
          {...(refused === undefined ? {} : { refused })}
        >
          {saving && pressed ? RETRYING : retry.label}
        </PageButton>
      )}
    </div>
  );
}

export interface RetryHandOff {
  readonly retried: RefObject<boolean>;
  readonly retryRef: RefCallback<HTMLElement>;
}

export function useRetryHandOff(to: Parameters<typeof useFocusHandOff>[0]): RetryHandOff {
  const retried = useRef(false);
  return { retried, retryRef: useFocusHandOff(to, retried) };
}

export function useTitlesRetry(
  read: Parameters<typeof retryRead<{ readonly isError: boolean }>>[0],
  queryKey: QueryKey,
  to: Parameters<typeof useFocusHandOff>[0]
): Pick<RetryHandOff, "retryRef"> & {
  readonly onRetry: () => void;
  readonly stateNow: () => ReadState;
} {
  const key = hashKey(queryKey);
  const stateNow = useStateNow(queryKey);
  const drawn = useRef(key);
  drawn.current = key;
  const pressedFor = useRef<string | null>(null);
  const { retried: pressed, retryRef } = useRetryHandOff((left) =>
    pressedFor.current === key ? to(left) : null
  );
  const onRetry = () => {
    const pressedKey = key;
    pressedFor.current = pressedKey;
    pressed.current = true;
    void retryRead(read)().then((answer) => {
      if (pressedFor.current !== pressedKey) return;
      if (drawn.current === pressedKey && !answer.isError) return;
      pressedFor.current = null;
      pressed.current = false;
    });
  };
  return { onRetry, retryRef, stateNow };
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
