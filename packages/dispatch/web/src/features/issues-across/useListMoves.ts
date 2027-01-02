import { hashKey, useIsMutating, useQueryClient } from "@tanstack/react-query";
import { useCallback, useLayoutEffect, useRef, useState } from "react";
import {
  ApiError,
  api,
  isMissingOrForbidden,
  issuePatchRequest,
  isUnauthorized,
} from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { backgroundRead, readingAs } from "../../api/read-purpose";
import { doubtedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  type IssuesAcrossListKey,
  type ListMove,
  listedIssues,
  type NeighbourRank,
  planListMove,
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
  readonly input: ListMove["input"];
}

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
  return cause instanceof ApiError ? cause.message : "Could not move the issue.";
}

export function useListMoves(listKey: IssuesAcrossListKey, viewer: string) {
  const client = useQueryClient();
  const [error, setError] = useState<string>();
  const mutationKey = ["issues-across-moves", viewer] as const;
  const pending = useIsMutating({ mutationKey }) > 0;
  const batch = useRef<MoveBatch | undefined>(undefined);
  const waitForMoves = useCallback(() => batch.current?.done, []);
  const isViewer = useCallback(() => {
    const identity = client.getQueryState(whoAmIQuery().queryKey);
    return identity?.data?.login === viewer && !isUnauthorized(identity.error);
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
      forget();
      setError(undefined);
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
        return Promise.reject(new Error("The list changed before the move was sent."));
      }
      return api.send(issuePatchRequest(key, input), { ...bounds, login: viewer });
    },
    scope: { id: hashKey(mutationKey) },
    onSettled: (_data, cause, { batch: moving, before, key }) => {
      if (batch.current !== moving) return;
      moving.pending -= 1;
      if (cause !== null && !moving.stopped) {
        moving.stopped = true;
        if (
          isUnauthorized(cause) ||
          (cause instanceof ApiError && cause.code === "LOGIN_CHANGED")
        ) {
          refreshQueries(client, [{ discardData: true, exact: true, queryKey: listKey }]);
          setError(moveFailure(cause, key));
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
        setError(moveFailure(cause, key));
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
    (key: string, rank: NeighbourRank): boolean => {
      const data = client.getQueryData(listKey);
      if (data === undefined || !isViewer() || batch.current?.stopped === true) return false;
      const rows = listedIssues(data.pages);
      const planned = planListMove(rows, key, rank);
      if (batch.current === undefined) {
        const { promise: done, resolve: finish } = Promise.withResolvers<void>();
        batch.current = { done, finish, pending: 0, stopped: false };
        void client.cancelQueries({ exact: true, queryKey: listKey });
        setError(undefined);
      }
      batch.current.pending += 1;
      if (planned !== undefined) client.setQueryData(listKey, withListOrder(data, planned.rows));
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
  return { error, isViewer, pending, move, waitForMoves };
}
