import { type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { createContext, type RefObject, use, useLayoutEffect, useRef } from "react";

import {
  armInboxOpenBound,
  beginNamedPress,
  drawInboxOpenResult,
  dropNamedPress,
  type InboxPressRoute,
  type NamedInboxPress,
} from "../../lib/browser-timings";
import { diagTrace } from "../../lib/diag-trace";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { useInboxOpenGeneration } from "../../lib/inbox-open-paint";
import { TIMING_MARK } from "../../lib/timing-contract";

export interface InboxOpenTiming {
  readonly press: NamedInboxPress;
  readonly isCurrent: () => boolean;
  readonly canTimeRead: (queryHash: string) => boolean;
  /** The thread's own query the open's result reads (the ask, comment list, message list or
   *  session messages), whether or not it held data at the press, and that read's route
   *  (`useInboxOpenRead`). No other read the result waits on, such as a document read, is held. */
  read?: { readonly hash: string; readonly route: InboxPressRoute };
  /** The readiness read a decision question's result waits on, its facts coming in its row
   *  (`startDecisionDocumentReads`), and its route: named at the bound while it is out, as `read`
   *  is. Unlike `read`, it is no read the open ends with when the page gives it up: the decision
   *  then draws its fall-back, which the open waits for. */
  readiness?: { readonly hash: string; readonly route: InboxPressRoute };
  /** The number of result hooks (`useInboxOpenResult`) that currently have the result's data.
   *  At zero, the result still waits on its thread's own read for data. */
  ready: number;
  /** The hash of the query whose read the open times: its first attempt, and each retry the
   *  page makes of it (`useInboxOpenRead`). */
  timed?: string;
  result?: object;
}

interface InboxOpenSelection {
  readonly id: string;
  readonly priorReads: ReadonlySet<string>;
  readonly timing: InboxOpenTiming;
  readonly endBound: () => void;
}

/** Puts `next` in `slot`. The open it replaces is no longer the selection, so its bound ends. */
function select(
  slot: RefObject<InboxOpenSelection | undefined>,
  next: InboxOpenSelection | undefined
): void {
  const previous = slot.current;
  slot.current = next;
  if (previous !== next) previous?.endBound();
}

/** The open of the row the reader selected (`selectedId`). For a moment after a key selects a row
 *  the Inbox can draw another row's pane, or none (`drawnId`, `PaneSelection.paneId`): the open
 *  stays the selected row's until its pane draws, and a newer press or a selection that moves on
 *  ends it unmarked. */
export function useInboxOpenTiming(
  selectedId: string | undefined,
  paneRef: RefObject<HTMLElement | null>,
  drawnId: string | undefined
) {
  const client = useQueryClient();
  const slot = useRef<InboxOpenSelection | undefined>(undefined);
  useLayoutEffect(() => {
    // A filter can remove the selected row's pane while the selection still holds the row's ID; a
    // pane still behind the selection has not drawn yet.
    const paneGone = paneRef.current === null && drawnId === selectedId;
    if (slot.current?.id !== selectedId || paneGone) select(slot, undefined);
  });
  useLayoutEffect(() => {
    const onVisibilityChange = () => {
      if (document.hidden) select(slot, undefined);
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
      select(slot, undefined);
    };
  }, []);
  useLayoutEffect(
    () =>
      // A failed attempt can still be followed by a retry (`queryRetry`, `api/query-client.ts`).
      // Once the page gives the query up (`error` with no fetch out), the open sends no mark but
      // the frame estimate a watch of it already took (`dropNamedPress`), even if that query still
      // holds cached data.
      client.getQueryCache().subscribe(({ query, type }) => {
        const open = slot.current?.timing;
        const { fetchStatus, status } = query.state;
        if (
          type === "updated" &&
          open?.read?.hash === query.queryHash &&
          status === "error" &&
          fetchStatus === "idle"
        ) {
          dropNamedPress(open.press);
        }
      }),
    [client]
  );

  const start = (id: string, event: Event | undefined) => {
    // A second press on this row does not replace its open, and a press on the row whose pane is
    // drawn already, its result painted, starts none.
    if (id === selectedId || id === drawnId) {
      if (slot.current?.id !== id) select(slot, undefined);
      return;
    }
    const press = beginNamedPress(TIMING_MARK.inboxOpen, event);
    if (press?.name !== TIMING_MARK.inboxOpen) {
      select(slot, undefined);
      return;
    }
    // The thread can mount later, after a read that was in flight here has already settled.
    const priorReads = new Set<string>();
    for (const query of client.getQueryCache().getAll()) {
      if (query.state.data !== undefined || query.state.fetchStatus !== "idle") {
        priorReads.add(query.queryHash);
      }
    }
    const timing: InboxOpenTiming = {
      canTimeRead: (hash) => slot.current?.timing === timing && !slot.current.priorReads.has(hash),
      isCurrent: () => slot.current?.timing === timing,
      press,
      ready: 0,
    };
    // While the open's result has no data, its thread's own read, or a decision question's
    // readiness read, is out while that read's query fetches: an attempt of it is out, or the page
    // waits to ask again after a failed one, whether the open times that read or found it out
    // already. A fetch of that query once the result has its data is not that read, and no other
    // read the result waits on, such as a document read, is named.
    const readOut = () => {
      if (timing.ready > 0) return;
      for (const read of [timing.read, timing.readiness]) {
        const query = read === undefined ? undefined : client.getQueryCache().get(read.hash);
        if (read !== undefined && query?.state.fetchStatus === "fetching") return read.route;
      }
    };
    select(slot, {
      endBound: armInboxOpenBound(press, timing.isCurrent, readOut),
      id,
      priorReads,
      timing,
    });
    return timing;
  };
  return { slot, start };
}

export const InboxOpenContext = createContext<InboxOpenTiming | undefined>(undefined);

/** The open's hold on its thread's own read, of `queryKey` and `route`: the open's result waits on
 *  that read while it has no data, and `read` times its attempts for the open's press when the
 *  open makes it. It is the only read an open names at its bound; a document read is never one. */
export function useInboxOpenRead(queryKey: QueryKey, route: InboxPressRoute) {
  const open = use(InboxOpenContext);
  const client = useQueryClient();
  const before = open === undefined ? undefined : client.getQueryState(queryKey);
  const cold = before === undefined || (before.data === undefined && before.fetchStatus === "idle");
  const queryHash =
    open === undefined ? undefined : client.defaultQueryOptions({ queryKey }).queryHash;
  useLayoutEffect(() => {
    // The open's result reads this query whether or not it holds data: a list the cache holds
    // can lack the thread's root, and the result then waits for the list's refetch. The open
    // waits on this read, timed or found already out, untimed: once the page gives it up, the
    // open ends (`useInboxOpenTiming`), and while the result has no data and the read is out at
    // the open's bound, the open's over-bound mark names its route (`armInboxOpenBound`). No
    // other read the result waits on, such as a document read, is named there.
    if (open === undefined || queryHash === undefined || !open.isCurrent() || open.press.marked) {
      return;
    }
    open.read = { hash: queryHash, route };
  }, [open, queryHash, route]);
  return {
    open,
    read: <T extends object>(request: (press?: NamedInboxPress) => Promise<T>) =>
      readInboxOpen(client, open, queryHash, cold, request),
  };
}

export type InboxOpenReader = <T extends object>(
  request: (press?: NamedInboxPress) => Promise<T>
) => Promise<T>;

/** A read no open times. */
export const untimedRead: InboxOpenReader = (request) => request();

export function readInboxOpen<T extends object>(
  client: QueryClient,
  open: InboxOpenTiming | undefined,
  queryHash: string | undefined,
  cold: boolean,
  request: (press?: NamedInboxPress) => Promise<T>
): Promise<T> {
  if (open === undefined || queryHash === undefined || !open.isCurrent() || open.press.marked) {
    return request();
  }
  const query = client.getQueryCache().get(queryHash);
  if (query === undefined || query.state.data !== undefined) return request();
  // A read already out or answered at the press is not the open's to time. Once the open
  // starts its cold read, every retry while it still has no answer belongs to that same press.
  if (open.press.attempted ? open.timed !== queryHash : !cold || !open.canTimeRead(queryHash)) {
    return request();
  }
  open.timed = queryHash;
  return request(open.press).then((data) => {
    if (open.press.answeredRequestStart !== undefined) {
      open.result = data;
    }
    return data;
  });
}

/** Where the open's result for `threadId` stands in the reading column. A thread's result is the
 *  thread, with an Agent thread's line after it saying its session is not in the live list. An
 *  ask's result is its card, its record with a settled card's Referenced by and thread beside it,
 *  an approval's question with the replies under it and the column's head that holds Approve and
 *  the request's state, or on a phone the line under the replies that holds that state, or a
 *  decision: its early form, or its placed block. */
export function inboxOpenResultSelector(threadId: string, target: "thread" | "ask"): string {
  const id = CSS.escape(threadId);
  if (target === "thread") {
    return `#inbox-pane :is([data-inbox-thread="${id}"], [data-inbox-thread-ended="${id}"])`;
  }
  const approval = `[data-inbox-approval-question="${id}"]`;
  return `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-ask-references="${id}"], [data-inbox-ask-thread="${id}"], ${approval}, [data-inbox-request-state="${id}"], [data-inbox-decision="${id}"]), #inbox-pane:has(${approval}) > header`;
}

/** Watches for the draw of the open's result once its data is there. The reading pane also calls
 *  this with no data for a thread, so each ready call holds its own count until its cleanup.
 *  An empty call cannot clear another call's readiness. The mark names the open's timed read only
 *  where the result is drawn from that read's answer: `response`, the answer the result is drawn
 *  from where that is not `data` itself. */
export function useInboxOpenResult(
  open: InboxOpenTiming | undefined,
  data: object | undefined,
  threadId: string,
  target: "thread" | "ask" = "thread",
  response: object | undefined = data,
  site = "?"
): void {
  const hasResult = data !== undefined;
  const matchesResponse = hasResult && open?.result === response;
  const drawnFromAnswer = useRef(matchesResponse);
  useLayoutEffect(() => {
    drawnFromAnswer.current = matchesResponse;
  });
  const generation = useInboxOpenGeneration();
  useLayoutEffect(() => {
    if (open === undefined || !hasResult) return;
    open.ready += 1;
    return () => {
      open.ready -= 1;
    };
  }, [hasResult, open]);
  const previous = useRef<readonly unknown[] | undefined>(undefined);
  useLayoutEffect(() => {
    const deps = [generation, hasResult, open, target, threadId] as const;
    const names = ["generation", "hasResult", "open", "target", "threadId"];
    const before = previous.current;
    previous.current = deps;
    diagTrace("hookEffect", {
      changed: before === undefined ? "mount" : names.filter((_, i) => !Object.is(before[i], deps[i])),
      hasResult,
      matchesResponse,
      open: open !== undefined,
      p: open === undefined ? null : Math.round(open.press.started * 10) / 10,
      site,
    });
    if (open === undefined || !hasResult) return;
    const stop = drawInboxOpenResult(
      open.press,
      inboxOpenResultSelector(threadId, target),
      open.isCurrent,
      () => drawnFromAnswer.current,
      inboxOpenPrefix(generation, threadId)
    );
    return () => {
      diagTrace("hookCleanup", { p: Math.round(open.press.started * 10) / 10, site });
      stop?.();
    };
  }, [generation, hasResult, open, target, threadId]);
  useLayoutEffect(() => () => diagTrace("hookUnmount", { site }), []);
}
