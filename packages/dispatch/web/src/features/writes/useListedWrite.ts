import { hashKey, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";

import type { WriteBounds, WriteRequest } from "../../api/client";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { endAfterRead, readWithinBound } from "../../api/read-bound";
import { pressOfWrite, pressWriteOut } from "../../components/focus-place";
import { EarlierTryKeptError, retryCanHelp } from "./keyed-write";
import { type KeyedWriteKind, useKeyedWrite } from "./useKeyedWrite";
import { useWriteSelection, useWrites } from "./useWrites";
import { isLive, isRefused, type RefusedWrite, type Write } from "./write-rows";

export type ListedWriteOptions<TList, D, K> = KeyedWriteKind<ListedPress<TList>, D, K> & {
  readonly label: (press: ListedPress<TList>) => string;
  readonly list: TList | undefined;
  readonly request: (press: ListedPress<TList>) => WriteRequest<void>;
  readonly holdThrough?: (read: Promise<unknown>) => Promise<unknown>;
  readonly readOf: (list: TList) => QueryKey;
  readonly subjectOf: (list: TList) => string;
  readonly write: (press: ListedPress<TList>, bounds: WriteBounds) => Promise<void>;
};

export interface ListedPress<TList> {
  readonly list: TList;
  readonly sessionId: string;
}

export interface ListedWrite {
  readonly error: Error | null;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly mutate: (sessionId: string) => void;
  readonly retry: (() => void) | undefined;
  readonly submittedAt: number;
  readonly variables: string | undefined;
}

type PressAgain = "pressAnew" | "retry";

interface KeptTry {
  readonly error: EarlierTryKeptError;
  readonly how: PressAgain;
  readonly row: RefusedWrite;
  readonly shown: number | undefined;
  readonly shownRefusal: Error | undefined;
}

function agentIn(request: WriteRequest | undefined): string | undefined {
  const agent = request?.path.split("/").at(-1);
  return agent === undefined ? undefined : decodeURIComponent(agent);
}

function newestRefused(rows: readonly Write[]): RefusedWrite | undefined {
  return rows
    .filter(isRefused)
    .reduce<RefusedWrite | undefined>(
      (newest, row) => (newest === undefined || row.joined > newest.joined ? row : newest),
      undefined
    );
}

export function useListedWrite<TList, D = null, K = D>({
  holdThrough = readWithinBound,
  list,
  readOf,
  subjectOf,
  ...made
}: ListedWriteOptions<TList, D, K>): ListedWrite {
  const client = useQueryClient();
  const writes = useWrites();
  const subject = list === undefined ? undefined : subjectOf(list);
  const press = useKeyedWrite<void, ListedPress<TList>, unknown, D, K>({
    ...made,
    rereads: (pressed) => readOf(pressed.list),
    subject: (pressed) => subjectOf(pressed.list),
    target: () => undefined,
  });
  const [out, newest] = useWriteSelection(
    `listed:${subject ?? ""}`,
    subject === undefined ? [] : [{ subject }],
    (rows) => [rows.find(isLive), newestRefused(rows)] as const
  );
  const [read, setRead] = useState<{ readonly agent: string | undefined; readonly of: string }>();
  const [landed, setLanded] = useState<{ readonly joined: number; readonly of: string }>();
  const settling = read !== undefined && read.of === subject;
  const pressedIn = useRef<string>(undefined);
  const readThrough = (readBack: Promise<void> | undefined, end: (() => void) | undefined) => {
    if (list === undefined) {
      end?.();
      return Promise.resolve();
    }
    const key = readOf(list);
    const read = readBack ?? invalidateWaitingForPaused(client, key);
    if (end !== undefined) endAfterRead(client, hashKey(key), read, end);
    return holdThrough(read);
  };
  const latestReadThrough = useRef(readThrough);
  latestReadThrough.current = readThrough;
  const pressOut = useRef<() => void>(undefined);
  const [kept, setKept] = useState<KeptTry>();
  useEffect(() => {
    const endPress = () => {
      const end = pressOut.current;
      pressOut.current = undefined;
      return end;
    };
    const stop = writes.onOutcome((outcome) => {
      if (subject === undefined || outcome.write.subject !== subject) return;
      if (outcome.kind === "landed") {
        const { joined } = outcome.write;
        setLanded((last) =>
          last?.of === subject && last.joined > joined ? last : { joined, of: subject }
        );
      }
      setKept((last) => (last?.row.id === outcome.write.id ? undefined : last));
      const end = endPress();
      if (outcome.kind === "discarded") return end?.();
      const reread = latestReadThrough.current(outcome.readBack, end);
      if (outcome.kind === "refused") return void reread;
      const now = { agent: agentIn(outcome.request), of: subject };
      setRead(now);
      void reread.finally(() => setRead((last) => (last === now ? undefined : last)));
    });
    return () => {
      stop();
      endPress()?.();
    };
  }, [subject, writes]);

  const again = (refused: RefusedWrite, how: PressAgain) => {
    const reader = pressOfWrite();
    pressOut.current = pressWriteOut(reader);
    if (writes[how](refused.id, reader)) {
      setKept(undefined);
      return;
    }
    const end = pressOut.current;
    pressOut.current = undefined;
    end?.();
    setKept({
      error: new EarlierTryKeptError(),
      how,
      row: refused,
      shown: shown?.id,
      shownRefusal: shown?.refusal,
    });
  };
  const refusedOf = (agent: string) =>
    subject === undefined
      ? undefined
      : newestRefused(
          writes.picked({ subject }).filter((row) => agentIn(writes.requestOf(row.id)) === agent)
        );

  const isPending =
    (press.isPending && pressedIn.current === subject) || out !== undefined || settling;
  const since = landed !== undefined && landed.of === subject ? landed.joined : 0;
  const older = newest !== undefined && newest.joined < since;
  const shown = older ? undefined : newest;
  const drawn = out ?? shown;
  const keptNow =
    kept !== undefined && kept.shown === shown?.id && kept.shownRefusal === shown?.refusal
      ? kept
      : undefined;
  const error = isPending ? null : (keptNow?.error ?? shown?.refusal ?? null);
  return {
    error,
    isError: error !== null,
    isPending,
    mutate: (sessionId) => {
      if (list === undefined) return;
      const refused = refusedOf(sessionId);
      if (refused !== undefined) return again(refused, "pressAnew");
      setKept(undefined);
      pressedIn.current = subject;
      pressOut.current = pressWriteOut(pressOfWrite());
      press.mutate({ list, sessionId });
    },
    retry:
      keptNow !== undefined || retryCanHelp(shown?.refusal)
        ? () => {
            if (keptNow !== undefined) again(keptNow.row, keptNow.how);
            else if (shown !== undefined) again(shown, "retry");
          }
        : undefined,
    submittedAt: shown?.pressedAt ?? 0,
    variables: settling
      ? read.agent
      : (agentIn(writes.requestOf(drawn?.id ?? 0)) ?? press.variables?.sessionId),
  };
}
