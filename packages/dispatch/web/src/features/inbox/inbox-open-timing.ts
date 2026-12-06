import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, type RefObject, use, useLayoutEffect, useRef } from "react";

import { api } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import {
  armInboxOpenBound,
  beginNamedPress,
  drawInboxOpenResult,
  dropNamedPress,
  type InboxPressRoute,
  type NamedInboxPress,
} from "../../lib/browser-timings";
import { TIMING_MARK } from "../../lib/timing-contract";

export interface InboxOpenTiming {
  readonly press: NamedInboxPress;
  readonly isCurrent: () => boolean;
  readonly canTimeRead: (queryHash: string) => boolean;
  /** The query whose read the open waits on for its result, timed or not, and that read's
   *  route (`useInboxOpenRead`). */
  read?: { readonly hash: string; readonly route: InboxPressRoute };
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

export function useInboxOpenTiming(
  selectedId: string | undefined,
  paneRef: RefObject<HTMLElement | null>
) {
  const client = useQueryClient();
  const slot = useRef<InboxOpenSelection | undefined>(undefined);
  useLayoutEffect(() => {
    // A filter can remove the pane while the selection still holds the row's ID.
    if (slot.current?.id !== selectedId || paneRef.current === null) select(slot, undefined);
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
      // The page asks a failed read again (`queryRetry`, `api/query-client.ts`), and once it gives
      // the read up its query rests in `error` with no fetch out. Until then a retry can still
      // draw the open's result; after it the open has none to draw, so it gives no mark.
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
    // A second press on this row does not replace its open.
    if (id === selectedId) {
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
    };
    // The open's read is out while its query fetches: an attempt of it is out, or the page waits
    // to ask again after a failed one, whether the open times that read or found it out already.
    const readOut = () => {
      const { read } = timing;
      if (read === undefined) return;
      const query = client.getQueryCache().get(read.hash);
      return query?.state.fetchStatus === "fetching" ? read.route : undefined;
    };
    select(slot, {
      endBound: armInboxOpenBound(press, timing.isCurrent, readOut),
      id,
      priorReads,
      timing,
    });
  };
  return { slot, start };
}

export const InboxOpenContext = createContext<InboxOpenTiming | undefined>(undefined);

/** The open's hold on the read of `queryKey`, a read of `route`: the open waits on that read for
 *  its result, and `read` times its attempts for the open's press when the open makes it. */
export function useInboxOpenRead(queryKey: QueryKey, route: InboxPressRoute) {
  const open = use(InboxOpenContext);
  const client = useQueryClient();
  const before = open === undefined ? undefined : client.getQueryState(queryKey);
  const cold = before === undefined || (before.data === undefined && before.fetchStatus === "idle");
  const queryHash =
    open === undefined ? undefined : client.defaultQueryOptions({ queryKey }).queryHash;
  useLayoutEffect(() => {
    // The open waits on this read while its query has no data, whether the open times the read
    // or finds it already out, untimed: once the page gives that read up, the open ends
    // (`useInboxOpenTiming`), and while it is out at the open's bound, the open's over-bound mark
    // names its route (`armInboxOpenBound`).
    if (open === undefined || queryHash === undefined || !open.isCurrent() || open.press.marked) {
      return;
    }
    if (client.getQueryCache().get(queryHash)?.state.data === undefined) {
      open.read = { hash: queryHash, route };
    }
  }, [client, open, queryHash, route]);
  return {
    open,
    read: <T extends object>(request: (press?: NamedInboxPress) => Promise<T>): Promise<T> => {
      if (open === undefined || !open.isCurrent() || open.press.marked) return request();
      const query = client.getQueryCache().find({ exact: true, queryKey });
      if (query === undefined || query.state.data !== undefined) return request();
      // The open times the first attempt of a cold read it makes, and each retry of that read
      // while it has no answer: every attempt the read's result waits for is timed for the press.
      // A read that was out or answered before the press is not the open's to time.
      if (
        open.press.attempted
          ? open.timed !== query.queryHash
          : !cold || !open.canTimeRead(query.queryHash)
      ) {
        return request();
      }
      open.read = { hash: query.queryHash, route };
      open.timed = query.queryHash;
      return request(open.press).then((data) => {
        if (open.press.request !== undefined) {
          open.result = data;
        }
        return data;
      });
    },
  };
}

/** Both the pane's kind check and its card share the same ask query. */
export function useInboxAskRead(threadId: string) {
  const options = askThreadQuery(threadId);
  const { open, read } = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.ask);
  const thread = useQuery({
    ...options,
    queryFn: () => read((press) => api.getAsk(threadId, press)),
  });
  return { open, thread };
}

export function useInboxOpenResult(
  open: InboxOpenTiming | undefined,
  data: object | undefined,
  threadId: string,
  target: "thread" | "ask" = "thread"
): void {
  const hasResult = data !== undefined;
  const matchesResponse = hasResult && open?.result === data;
  useLayoutEffect(() => {
    if (open === undefined || !hasResult) return;
    const id = CSS.escape(threadId);
    const selector =
      target === "ask"
        ? `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-approval-question="${id}"])`
        : `#inbox-pane [data-inbox-thread="${id}"]`;
    return drawInboxOpenResult(open.press, selector, open.isCurrent, matchesResponse);
  }, [hasResult, matchesResponse, open, target, threadId]);
}
