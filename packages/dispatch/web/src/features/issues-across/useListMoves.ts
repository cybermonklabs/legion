import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";
import {
  hashKey,
  partialMatchKey,
  type QueryClient,
  useIsMutating,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useLayoutEffect, useSyncExternalStore } from "react";
import {
  ApiError,
  api,
  isMissingOrForbidden,
  isReadRefusal,
  issuePatchRequest,
  isUnauthorized,
} from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { refreshQueries, watchUnmatchedRefreshes } from "../../api/query-refresh";
import { backgroundRead, readingAs } from "../../api/read-purpose";
import { doubtedNote, isKeyOfAnotherRequest } from "../writes/keyed-write";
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
  sending: boolean;
  unsent?: number;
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
  if (isKeyOfAnotherRequest(cause)) return "Dispatch did not make the move.";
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

interface MoveNotice {
  readonly text: string;
  readonly keepOnDiscard: boolean;
}

interface MoveQueue {
  readonly accessEpoch: { current: number };
  readonly batch: { current: MoveBatch | undefined };
  readonly identityRead: { current: Promise<boolean> | undefined };
  readonly hold: () => () => void;
  readonly idle: () => void;
  readonly setNotice: (notice: MoveNotice | undefined) => void;
  readonly snapshot: () => MoveNotice | undefined;
  readonly subscribe: (listener: () => void) => () => void;
}

const queues = new WeakMap<QueryClient, Map<string, MoveQueue>>();

function makeMoveQueue(client: QueryClient, listKey: IssuesAcrossListKey): MoveQueue {
  const batch: { current: MoveBatch | undefined } = { current: undefined };
  const accessEpoch = { current: 0 };
  const identityRead: { current: Promise<boolean> | undefined } = { current: undefined };
  const listeners = new Set<() => void>();
  let notice: MoveNotice | undefined;
  const setNotice = (next: MoveNotice | undefined) => {
    if (next === notice) return;
    notice = next;
    for (const listener of listeners) listener();
  };
  const hash = hashKey(listKey);
  const identityKey = whoAmIQuery().queryKey;
  const identityHash = hashKey(identityKey);
  let following: (() => void) | undefined;
  let mounted = 0;
  const idle = () => {
    if (mounted > 0 || (batch.current?.pending ?? 0) > 0) return;
    following?.();
    following = undefined;
  };
  const discard = () => {
    accessEpoch.current += 1;
    const moving = batch.current;
    if (moving !== undefined && moving.pending > 0) {
      moving.unsent = moving.pending - Number(moving.sending);
      moving.stopped = true;
      moving.pending = 0;
      moving.finish();
      if (moving.unsent > 0) {
        setNotice({
          text: withUnsentMoves("Access to the list changed.", moving.unsent),
          keepOnDiscard: true,
        });
      }
    }
    if (!notice?.keepOnDiscard) setNotice(undefined);
    idle();
  };
  const hold = () => {
    mounted += 1;
    if (following === undefined) {
      const stopCache = client.getQueryCache().subscribe((event) => {
        if (event.query.queryHash === identityHash) {
          const identity = client.getQueryState(identityKey);
          if (identity?.data?.login !== listKey[1] || isUnauthorized(identity.error)) {
            identityRead.current = undefined;
            if ((batch.current?.pending ?? 0) > 0) discard();
          }
        }
        if (
          event.query.queryHash === hash &&
          event.type === "updated" &&
          ((event.action.type === "setState" && event.query.state.data === undefined) ||
            (event.action.type === "error" && lostListAccess(event.action.error)))
        )
          discard();
      });
      const stopUnmatched = watchUnmatchedRefreshes(
        client,
        ({ queryKey, exact, discardData, matchesKey }) => {
          if (discardData !== true || matchesKey?.(listKey) === false) return;
          if (exact ? hashKey(queryKey) === hash : partialMatchKey(listKey, queryKey)) discard();
        }
      );
      following = () => {
        stopCache();
        stopUnmatched();
      };
    }
    return () => {
      mounted -= 1;
      idle();
    };
  };
  return {
    accessEpoch,
    batch,
    hold,
    identityRead,
    idle,
    setNotice,
    snapshot: () => notice,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
}

function moveQueueFor(client: QueryClient, viewer: string, listKey: IssuesAcrossListKey) {
  let byViewer = queues.get(client);
  if (byViewer === undefined) {
    byViewer = new Map();
    queues.set(client, byViewer);
  }
  let queue = byViewer.get(viewer);
  if (queue === undefined) {
    queue = makeMoveQueue(client, listKey);
    byViewer.set(viewer, queue);
  }
  return queue;
}

export function useListMoves(listKey: IssuesAcrossListKey, viewer: string) {
  const client = useQueryClient();
  const queue = moveQueueFor(client, viewer, listKey);
  const { accessEpoch, batch, identityRead, setNotice } = queue;
  const notice = useSyncExternalStore(queue.subscribe, queue.snapshot, queue.snapshot);
  useLayoutEffect(() => queue.hold(), [queue]);
  const mutationKey = ["issues-across-moves", viewer] as const;
  const pending = useIsMutating({ mutationKey }) > 0;
  const checkIdentity = useCallback(() => {
    const check = client.fetchQuery({ ...whoAmIQuery(), staleTime: 0 }).then(
      (identity) => {
        if (identityRead.current === check) identityRead.current = undefined;
        return identity.login === viewer;
      },
      () => false
    );
    identityRead.current = check;
    return check;
  }, [client, identityRead, viewer]);
  const waitForIdentity = useCallback(() => identityRead.current, [identityRead]);
  const waitForMoves = useCallback(() => {
    const latest = batch.current;
    return latest !== undefined && latest.pending > 0 ? latest.done : undefined;
  }, [batch]);
  const isViewer = useCallback(() => {
    const identity = client.getQueryState(whoAmIQuery().queryKey);
    return (
      identityRead.current === undefined &&
      identity?.data?.login === viewer &&
      !isUnauthorized(identity.error)
    );
  }, [client, identityRead, viewer]);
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
      batch.sending = true;
      return api.send(issuePatchRequest(key, input), { ...bounds, login: viewer });
    },
    scope: { id: hashKey(mutationKey) },
    onSettled: (_data, cause, { batch: moving, before, key }) => {
      if (batch.current !== moving) return;
      if (moving.pending === 0) {
        if (cause instanceof ApiError && isReadRefusal(cause) && isViewer()) {
          setNotice({
            text: withUnsentMoves(moveFailure(cause, key), moving.unsent ?? 0),
            keepOnDiscard: true,
          });
        }
        return;
      }
      moving.pending -= 1;
      moving.sending = false;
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
          moving.finish();
          queue.idle();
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
        moving.finish();
        queue.idle();
        void readingAs(backgroundRead(), () =>
          client.invalidateQueries({ exact: true, queryKey: listKey })
        );
      }
    },
  });
  const move = useCallback(
    (key: string, rank: NeighbourRank, shown: IssuesAcrossData, shownAt: number): boolean => {
      const current = client.getQueryData(listKey);
      const latest = batch.current;
      let moving = latest?.pending === 0 ? undefined : latest;
      if (
        current === undefined ||
        shownAt !== accessEpoch.current ||
        !isViewer() ||
        moving?.stopped === true
      )
        return false;
      let data = current;
      let rows = listedIssues(data.pages);
      const neighbour = rank.after ?? rank.before;
      if (!rows.some((row) => row.key === neighbour)) {
        data = shown;
        rows = listedIssues(data.pages);
      }
      const planned = planListMove(rows, key, rank);
      if (moving === undefined) {
        const { promise: done, resolve: finish } = Promise.withResolvers<void>();
        moving = { done, finish, pending: 0, sending: false, stopped: false };
        batch.current = moving;
        void client.cancelQueries({ exact: true, queryKey: listKey });
        setNotice(undefined);
      }
      moving.pending += 1;
      if (planned !== undefined) client.setQueryData(listKey, withListOrder(data, planned));
      void mutateAsync({
        batch: moving,
        before: rows.map((row) => row.key),
        input: { rank },
        key,
      }).catch(() => undefined);
      return true;
    },
    [accessEpoch, batch, client, isViewer, listKey, mutateAsync, setNotice]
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
