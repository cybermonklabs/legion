import { useEffect, useRef, useState } from "react";

import type { WriteRequest } from "../../api/client";
import { pressOfWrite, pressWriteOut } from "../../components/focus-place";
import type { KeyedWriteResult } from "./useKeyedWrite";
import { isLive, useWriteSelection, useWrites, type Write } from "./write-store";

export interface ListedWriteOptions<TVariables> {
  readonly agentOf: (variables: TVariables) => string;
  readonly reread: () => Promise<unknown>;
  readonly subject: string | undefined;
}

export interface ListedWrite<TVariables> {
  readonly error: Error | null;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly method: undefined;
  readonly mutate: (variables: TVariables) => void;
  readonly retry: () => void;
  readonly submittedAt: number;
  readonly variables: string | undefined;
}

type RefusedWrite = Extract<Write, { readonly status: "refused" }>;

function newestRefused(rows: readonly Write[]): RefusedWrite | undefined {
  return rows
    .filter((row): row is RefusedWrite => row.status === "refused")
    .reduce<RefusedWrite | undefined>(
      (newest, row) => (newest === undefined || row.joined > newest.joined ? row : newest),
      undefined
    );
}

function agentIn(request: WriteRequest | undefined): string | undefined {
  const agent = request?.path.split("/").at(-1);
  return agent === undefined ? undefined : decodeURIComponent(agent);
}

/** A press on one agent of a list, as the store holds it under the list's `subject`: what the list
 *  draws of it and what Pending changes says come from one entry, also after a reload and after a
 *  Retry pressed in either place. The session id of the pressed agent is `variables`. */
export function useListedWrite<TVariables>(
  press: Pick<KeyedWriteResult<unknown, TVariables, unknown>, "isPending" | "mutate" | "variables">,
  { agentOf, reread, subject }: ListedWriteOptions<TVariables>
): ListedWrite<TVariables> {
  const writes = useWrites();
  const [out, refused] = useWriteSelection(
    `listed:${subject ?? ""}`,
    subject === undefined ? [] : [{ subject }],
    (rows) => [rows.find(isLive), newestRefused(rows)] as const
  );
  const [settling, setSettling] = useState<string | undefined>(undefined);
  const latest = useRef({ pending: press.isPending, reread });
  latest.current = { pending: press.isPending, reread };
  const retryRead = useRef<() => void>(undefined);
  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        if (subject === undefined || outcome.write.subject !== subject) return;
        if (outcome.kind === "discarded" || latest.current.pending) return;
        const request =
          outcome.kind === "landed" ? outcome.request : writes.requestOf(outcome.write.id);
        const read = retryRead.current;
        retryRead.current = undefined;
        setSettling(agentIn(request));
        void latest.current.reread().finally(() => {
          setSettling(undefined);
          read?.();
        });
      }),
    [subject, writes]
  );

  const isPending = press.isPending || out !== undefined || settling !== undefined;
  const pressed = press.variables === undefined ? undefined : agentOf(press.variables);
  const agent = settling ?? (press.isPending ? pressed : undefined);
  const shown = out ?? refused;
  const error = isPending ? null : (refused?.refusal ?? null);
  return {
    error,
    isError: error !== null,
    isPending,
    method: undefined,
    mutate: press.mutate,
    retry: () => {
      if (refused === undefined) return;
      const reader = pressOfWrite();
      retryRead.current = pressWriteOut(reader);
      writes.retry(refused.id, reader);
    },
    submittedAt: refused?.pressedAt ?? 0,
    variables: agent ?? (shown === undefined ? pressed : agentIn(writes.requestOf(shown.id))),
  };
}
