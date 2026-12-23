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
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { useInboxOpenGeneration } from "../../lib/inbox-open-paint";
import { TIMING_MARK } from "../../lib/timing-contract";

export interface InboxOpenTiming {
  readonly press: NamedInboxPress;
  readonly isCurrent: () => boolean;
  readonly canTimeRead: (queryHash: string) => boolean;
  read?: { readonly hash: string; readonly route: InboxPressRoute };
  readiness?: { readonly hash: string; readonly route: InboxPressRoute };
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
  paneRef: RefObject<HTMLElement | null>,
  drawnId: string | undefined
) {
  const client = useQueryClient();
  const slot = useRef<InboxOpenSelection | undefined>(undefined);
  useLayoutEffect(() => {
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
    if (id === selectedId || id === drawnId) {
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
    read: <T extends object>(request: (press?: NamedInboxPress) => Promise<T>) =>
      readInboxOpen(client, open, queryHash, cold, request),
  };
}

export type InboxOpenReader = <T extends object>(
  request: (press?: NamedInboxPress) => Promise<T>
) => Promise<T>;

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

export function inboxOpenResultSelector(threadId: string, target: "thread" | "ask"): string {
  const id = CSS.escape(threadId);
  if (target === "thread") {
    return `#inbox-pane :is([data-inbox-thread="${id}"], [data-inbox-thread-ended="${id}"])`;
  }
  const approval = `[data-inbox-approval-question="${id}"]`;
  return `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-ask-references="${id}"], [data-inbox-ask-thread="${id}"], ${approval}, [data-inbox-request-state="${id}"], [data-inbox-decision="${id}"]), #inbox-pane:has(${approval}) > header`;
}

export function useInboxOpenResult(
  open: InboxOpenTiming | undefined,
  data: object | undefined,
  threadId: string,
  target: "thread" | "ask" = "thread",
  response: object | undefined = data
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
  useLayoutEffect(() => {
    if (open === undefined || !hasResult) return;
    return drawInboxOpenResult(
      open.press,
      inboxOpenResultSelector(threadId, target),
      open.isCurrent,
      () => drawnFromAnswer.current,
      inboxOpenPrefix(generation, threadId)
    );
  }, [generation, hasResult, open, target, threadId]);
}
