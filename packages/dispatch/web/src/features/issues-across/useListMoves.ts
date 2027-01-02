import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";
import { hashKey, useIsMutating, useQueryClient } from "@tanstack/react-query";
import { useCallback, useLayoutEffect, useRef, useState } from "react";
import {
  ApiError,
  api,
  isMissingOrForbidden,
  isReadRefusal,
  issuePatchRequest,
  isUnauthorized,
} from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { backgroundRead, readingAs } from "../../api/read-purpose";
import { doubtedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  type IssuesAcrossData,
  type IssuesAcrossListKey,
  listedIssues,
  type NeighbourRank,
  planListMove,
  type RankMove,
  withListOrder,
} from "./issues-across-model";

interface MoveBatch {
  readonly done: Promise<void>;
  readonly finish: () => void;
  pending: number;
  stopped: boolean;
}

interface ListMoveVariables {
  readonly batch: MoveBatch;
  readonly before: readonly string[];
  readonly key: string;
  readonly input: RankMove;
}

class ListChangedError extends Error {}

export function lostListAccess(cause: unknown): boolean {
  return isUnauthorized(cause) || isMissingOrForbidden(cause);
}

function moveFailure(cause: unknown, key: string): string {
  const doubted = doubtedNote(
    cause,
    `the move of ${key}`,
    "made",
    "The list is read again from Dispatch, and moving the issue again sends a new move."
  );
  if (doubted !== undefined) return doubted;
  return cause instanceof ApiError || cause instanceof ListChangedError
    ? cause.message
    : "Could not move the issue.";
}

function withUnsentMoves(reason: string, unsent: number): string {
  if (unsent === 0) return reason;
  const separation = /[.!?]$/.test(reason) ? " " : ". ";
  const count = unsent === 1 ? "1 later move was" : `${unsent} later moves were`;
  return `${reason}${separation}${count} not sent.`;
}

export function useListMoves(listKey: IssuesAcrossListKey, viewer: string) {
  const client = useQueryClient();
  const [notice, setNotice] = useState<{ text: string; keepOnDiscard: boolean }>();
  const mutationKey = ["issues-across-moves", viewer] as const;
  const pending = useIsMutating({ mutationKey }) > 0;
  const batch = useRef<MoveBatch | undefined>(undefined);
  const accessEpoch = useRef(0);
  const identityRead = useRef<Promise<boolean> | undefined>(undefined);
  const checkIdentity = useCallback(() => {
    const check = client.fetchQuery({ ...whoAmIQuery(), staleTime: 0 }).then(
      (identity) => identity.login === viewer,
      () => false
    );
    identityRead.current = check;
    void check.then((confirmed) => {
      if (confirmed && identityRead.current === check) identityRead.current = undefined;
    });
    return check;
  }, [client, viewer]);
  const waitForIdentity = useCallback(() => identityRead.current, []);
  const waitForMoves = useCallback(() => batch.current?.done, []);
  const isViewer = useCallback(() => {
    const identity = client.getQueryState(whoAmIQuery().queryKey);
    return (
      identityRead.current === undefined &&
      identity?.data?.login === viewer &&
      !isUnauthorized(identity.error)
    );
  }, [client, viewer]);
  useLayoutEffect(() => {
    const hash = hashKey(listKey);
    const forget = () => {
      if (batch.current === undefined) return;
      batch.current.stopped = true;
      batch.current.finish();
      batch.current = undefined;
    };
    const stop = client.getQueryCache().subscribe((event) => {
      if (event.query.queryHash !== hash) return;
      const dropped =
        event.type === "removed" ||
        (event.type === "updated" &&
          ((event.action.type === "setState" && event.query.state.data === undefined) ||
            lostListAccess(event.query.state.error)));
      if (!dropped) return;
      accessEpoch.current += 1;
      forget();
      setNotice((value) => (value?.keepOnDiscard ? value : undefined));
    });
    return () => {
      stop();
      forget();
    };
  }, [client, listKey]);
  const { mutateAsync } = useKeyedWrite({
    inline: true,
    label: () => "Move an issue in the Issues list",
    stored: false,
    target: ({ key }: ListMoveVariables) => `issue:${key}`,
    mutationKey,
    request: ({ input, key }: ListMoveVariables) => issuePatchRequest(key, input),
    write: ({ batch, input, key }: ListMoveVariables, bounds) => {
      if (batch.stopped || !isViewer()) {
        return Promise.reject(new ListChangedError("The list changed before the move was sent."));
      }
      return api.send(issuePatchRequest(key, input), { ...bounds, login: viewer });
    },
    scope: { id: hashKey(mutationKey) },
    onSettled: (_data, cause, { batch: moving, before, key }) => {
      if (batch.current !== moving) {
        if (cause instanceof ApiError && isReadRefusal(cause) && isViewer()) {
          setNotice({
            text: withUnsentMoves(cause.message, moving.pending - 1),
            keepOnDiscard: true,
          });
        }
        return;
      }
      moving.pending -= 1;
      if (cause !== null && !moving.stopped) {
        moving.stopped = true;
        const reason = withUnsentMoves(moveFailure(cause, key), moving.pending);
        const loginChanged = cause instanceof ApiError && cause.code === DISPATCH_LOGIN_CHANGED;
        if (isUnauthorized(cause) || loginChanged) {
          void checkIdentity();
        }
        if (
          lostListAccess(cause) ||
          loginChanged ||
          (cause instanceof ApiError &&
            cause.code === "RANK_INPUT" &&
            cause.message === "rank neighbor does not exist")
        ) {
          refreshQueries(client, [{ discardData: true, exact: true, queryKey: listKey }]);
          setNotice({ text: reason, keepOnDiscard: true });
          return;
        }
        client.setQueryData(listKey, (current) => {
          if (current === undefined) return undefined;
          const byKey = new Map(listedIssues(current.pages).map((row) => [row.key, row]));
          const restored = before.flatMap((key) => {
            const row = byKey.get(key);
            return row === undefined ? [] : [row];
          });
          return restored.length === byKey.size ? withListOrder(current, restored) : current;
        });
        setNotice({ text: reason, keepOnDiscard: false });
      }
      if (moving.pending === 0) {
        batch.current = undefined;
        moving.finish();
        void readingAs(backgroundRead(), () =>
          client.invalidateQueries({ exact: true, queryKey: listKey })
        );
      }
    },
  });
  const move = useCallback(
    (key: string, rank: NeighbourRank, shown: IssuesAcrossData, shownAt: number): boolean => {
      const current = client.getQueryData(listKey);
      if (
        current === undefined ||
        shownAt !== accessEpoch.current ||
        !isViewer() ||
        batch.current?.stopped === true
      )
        return false;
      let data = current;
      let rows = listedIssues(data.pages);
      const neighbour = rank.before ?? rank.after;
      if (!rows.some((row) => row.key === neighbour)) {
        data = shown;
        rows = listedIssues(data.pages);
      }
      const planned = planListMove(rows, key, rank);
      if (batch.current === undefined) {
        const { promise: done, resolve: finish } = Promise.withResolvers<void>();
        batch.current = { done, finish, pending: 0, stopped: false };
        void client.cancelQueries({ exact: true, queryKey: listKey });
        setNotice(undefined);
      }
      batch.current.pending += 1;
      if (planned !== undefined) client.setQueryData(listKey, withListOrder(data, planned));
      void mutateAsync({
        batch: batch.current,
        before: rows.map((row) => row.key),
        input: { rank },
        key,
      }).catch(() => undefined);
      return true;
    },
    [client, isViewer, listKey, mutateAsync]
  );
  return {
    accessEpoch,
    checkIdentity,
    error: notice?.text,
    isViewer,
    pending,
    move,
    waitForIdentity,
    waitForMoves,
  };
}
