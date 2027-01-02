import { useEffect, useInsertionEffect, useRef } from "react";

import type { WriteRequest } from "../../api/client";
import { useWrites } from "./useWrites";
import { plainWrite } from "./write-kind";
import type { Writes } from "./write-store";

export interface ReadMark<T> {
  readonly key: string;
  readonly value: T;
}

export interface SendMarkOnceOptions<T, R> {
  readonly mark: ReadMark<T> | undefined;
  readonly shouldSend: boolean;
  readonly wake?: unknown;
  readonly target: string;
  readonly request: (value: T) => WriteRequest<R>;
  readonly onSuccess?: (result: R, value: T) => void;
}

interface MarkInputs {
  readonly key: string | undefined;
  readonly shouldSend: boolean;
  readonly wake: unknown;
  readonly writes: Writes;
}

interface SentMark<T> {
  readonly mark: ReadMark<T>;
  readonly refusedUnder: MarkInputs | undefined;
}

function sameInputs(a: MarkInputs, b: MarkInputs): boolean {
  return (
    a.key === b.key &&
    a.shouldSend === b.shouldSend &&
    Object.is(a.wake, b.wake) &&
    a.writes === b.writes
  );
}

export function useSendMarkOnce<T, R>({
  mark,
  shouldSend,
  target,
  wake,
  request,
  onSuccess,
}: SendMarkOnceOptions<T, R>): void {
  const writes = useWrites();
  const sent = useRef<SentMark<T> | undefined>(undefined);
  const key = mark?.key;
  const latest = useRef({ key, mark, onSuccess, request, shouldSend, target, wake, writes });
  useInsertionEffect(() => {
    latest.current = { key, mark, onSuccess, request, shouldSend, target, wake, writes };
  });
  useEffect(() => {
    const current = latest.current.mark;
    if (!shouldSend || current === undefined) return;
    const last = sent.current;
    if (
      last !== undefined &&
      last.mark.key === key &&
      (last.refusedUnder === undefined ||
        sameInputs(last.refusedUnder, { key, shouldSend, wake, writes }))
    ) {
      return;
    }
    const request = latest.current.request(current.value);
    const attempt: SentMark<T> = { mark: current, refusedUnder: undefined };
    sent.current = attempt;
    writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Read mark",
        presentation: "quiet",
        request,
        target: latest.current.target,
      })
      .then(
        (result) => {
          if (result !== null) latest.current.onSuccess?.(result, current.value);
        },
        () => {
          if (sent.current !== attempt) return;
          const now = latest.current;
          sent.current = {
            mark: current,
            refusedUnder: {
              key: now.key,
              shouldSend: now.shouldSend,
              wake: now.wake,
              writes: now.writes,
            },
          };
        }
      );
  }, [key, shouldSend, wake, writes]);
}
