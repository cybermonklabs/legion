import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { type QueryClient, type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, type RefObject, use, useLayoutEffect, useRef } from "react";

import { api } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import type { AskRead } from "../../api/types";
import {
  armInboxOpenBound,
  beginNamedPress,
  drawInboxOpenResult,
  dropNamedPress,
  type InboxPressRoute,
  type NamedInboxPress,
} from "../../lib/browser-timings";
import { TIMING_MARK } from "../../lib/timing-contract";
import { askQuery } from "../refs/reference-target";

export interface InboxOpenTiming {
  readonly press: NamedInboxPress;
  readonly isCurrent: () => boolean;
  readonly canTimeRead: (queryHash: string) => boolean;
  read?: { readonly hash: string; readonly route: InboxPressRoute };
  ready: number;
  timed?: string;
  result?: object;
}

interface InboxOpenSelection {
  readonly id: string;
  readonly priorReads: ReadonlySet<string>;
  readonly timing: InboxOpenTiming;
  readonly endBound: () => void;
}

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
    if (id === selectedId) {
      if (slot.current?.id !== id) select(slot, undefined);
      return;
    }
    const press = beginNamedPress(TIMING_MARK.inboxOpen, event);
    if (press?.name !== TIMING_MARK.inboxOpen) {
      select(slot, undefined);
      return;
    }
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
    const readOut = () => {
      const { read } = timing;
      if (read === undefined || timing.ready > 0) return;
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

export function useInboxOpenRead(queryKey: QueryKey, route: InboxPressRoute) {
  const open = use(InboxOpenContext);
  const client = useQueryClient();
  const before = open === undefined ? undefined : client.getQueryState(queryKey);
  const cold = before === undefined || (before.data === undefined && before.fetchStatus === "idle");
  const queryHash =
    open === undefined ? undefined : client.defaultQueryOptions({ queryKey }).queryHash;
  useLayoutEffect(() => {
    if (open === undefined || queryHash === undefined || !open.isCurrent() || open.press.marked) {
      return;
    }
    open.read = { hash: queryHash, route };
  }, [open, queryHash, route]);
  return {
    open,
    read: <T extends object>(request: (press?: NamedInboxPress) => Promise<T>): Promise<T> => {
      if (open === undefined || queryHash === undefined || !open.isCurrent() || open.press.marked) {
        return request();
      }
      const query = client.getQueryCache().get(queryHash);
      if (query === undefined || query.state.data !== undefined) return request();
      if (open.press.attempted ? open.timed !== queryHash : !cold || !open.canTimeRead(queryHash)) {
        return request();
      }
      open.timed = queryHash;
      return request(open.press).then((data) => {
        if (open.press.request !== undefined) {
          open.result = data;
        }
        return data;
      });
    },
  };
}

function askReadInFlight(client: QueryClient, threadId: string): Promise<AskRead> | undefined {
  if (client.getQueryData(askThreadQuery(threadId).queryKey) !== undefined) return undefined;
  const read = client
    .getQueryCache()
    .find<AskRead>({ exact: true, queryKey: askQuery(threadId).queryKey });
  return read?.state.fetchStatus === "fetching" ? read.fetch() : undefined;
}

export function useInboxAskRead(threadId: string) {
  const options = askThreadQuery(threadId);
  const { open, read } = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.ask);
  const thread = useQuery({
    ...options,
    queryFn: ({ client }) => {
      const own = () => read((press) => api.getAsk(threadId, press));
      return askReadInFlight(client, threadId)?.catch(own) ?? own();
    },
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
    open.ready += 1;
    return () => {
      open.ready -= 1;
    };
  }, [hasResult, open]);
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
