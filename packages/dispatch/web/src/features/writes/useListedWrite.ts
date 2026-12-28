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
 *  Retry pressed in either place. An agent has one such entry: a new press on an agent takes the
 *  place of its refused one, under a key of its own. The session id of the pressed agent is
 *  `variables`. */
export function useListedWrite<TVariables>(
  press: Pick<KeyedWriteResult<unknown, TVariables, unknown>, "isPending" | "mutate" | "variables">,
  { agentOf, reread, subject }: ListedWriteOptions<TVariables>
): ListedWrite<TVariables> {
  const writes = useWrites();
  const [out, newest] = useWriteSelection(
    `listed:${subject ?? ""}`,
    subject === undefined ? [] : [{ subject }],
    (rows) => [rows.find(isLive), newestRefused(rows)] as const
  );
  const [read, setRead] = useState<{ readonly agent: string | undefined; readonly of: string }>();
  const [landed, setLanded] = useState<{ readonly joined: number; readonly of: string }>();
  const settling = read !== undefined && read.of === subject;
  const pressedIn = useRef<string>(undefined);
  const pending = press.isPending && pressedIn.current === subject;
  const latest = useRef({ pending, reread });
  latest.current = { pending, reread };
  const retryRead = useRef<() => void>(undefined);
  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        if (subject === undefined || outcome.write.subject !== subject) return;
        if (outcome.kind === "landed") setLanded({ joined: outcome.write.joined, of: subject });
        if (outcome.kind === "discarded" || latest.current.pending) return;
        const request =
          outcome.kind === "landed" ? outcome.request : writes.requestOf(outcome.write.id);
        const answered = retryRead.current;
        retryRead.current = undefined;
        const now = { agent: agentIn(request), of: subject };
        setRead(now);
        void latest.current.reread().finally(() => {
          setRead((last) => (last === now ? undefined : last));
          answered?.();
        });
      }),
    [subject, writes]
  );

  const again = (refused: RefusedWrite, how: "pressAnew" | "retry") => {
    const reader = pressOfWrite();
    retryRead.current = pressWriteOut(reader);
    writes[how](refused.id, reader);
  };
  const refusedOf = (agent: string) =>
    subject === undefined
      ? undefined
      : newestRefused(
          writes.picked({ subject }).filter((row) => agentIn(writes.requestOf(row.id)) === agent)
        );

  const isPending = pending || out !== undefined || settling;
  const since = landed !== undefined && landed.of === subject ? landed.joined : 0;
  const older = newest !== undefined && newest.joined < since;
  const shown = older ? undefined : newest;
  const pressed = press.variables === undefined ? undefined : agentOf(press.variables);
  const drawn = out ?? shown;
  const error = isPending ? null : (shown?.refusal ?? null);
  return {
    error,
    isError: error !== null,
    isPending,
    method: undefined,
    mutate: (variables) => {
      const refused = refusedOf(agentOf(variables));
      if (refused !== undefined) return again(refused, "pressAnew");
      pressedIn.current = subject;
      press.mutate(variables);
    },
    retry: () => {
      if (shown !== undefined) again(shown, "retry");
    },
    submittedAt: shown?.pressedAt ?? 0,
    variables: settling ? read.agent : (agentIn(writes.requestOf(drawn?.id ?? 0)) ?? pressed),
  };
}
