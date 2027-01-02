import { useEffect, useRef } from "react";

import type { WriteRequest } from "../../api/client";
import { useWrites } from "./useWrites";
import { plainWrite } from "./write-store";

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

export function useSendMarkOnce<T, R>({
  mark,
  shouldSend,
  target,
  wake,
  request,
  onSuccess,
}: SendMarkOnceOptions<T, R>): void {
  const writes = useWrites();
  const sent = useRef<ReadMark<T> | undefined>(undefined);
  const latest = useRef({ mark, onSuccess, request, target });
  latest.current = { mark, onSuccess, request, target };
  const key = mark?.key;
  // biome-ignore lint/correctness/useExhaustiveDependencies: wake is a trigger the effect does not read.
  useEffect(() => {
    const current = latest.current.mark;
    if (!shouldSend || current === undefined || sent.current?.key === current.key) return;
    const request = latest.current.request(current.value);
    sent.current = current;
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
          if (sent.current === current) sent.current = undefined;
        }
      );
  }, [key, shouldSend, wake, writes]);
}
