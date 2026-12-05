import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, type RefObject, use, useLayoutEffect, useRef } from "react";

import { api } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import {
  beginNamedPress,
  drawInboxOpenResult,
  type NamedInboxPress,
} from "../../lib/browser-timings";
import { TIMING_MARK } from "../../lib/timing-contract";

export interface InboxOpenTiming {
  readonly press: NamedInboxPress;
  readonly isCurrent: () => boolean;
  readonly canTimeRead: (queryHash: string) => boolean;
  result?: object;
}

interface InboxOpenSelection {
  readonly id: string;
  readonly priorReads: ReadonlySet<string>;
  readonly timing: InboxOpenTiming;
}

export function useInboxOpenTiming(
  selectedId: string | undefined,
  paneRef: RefObject<HTMLElement | null>
) {
  const client = useQueryClient();
  const slot = useRef<InboxOpenSelection | undefined>(undefined);
  useLayoutEffect(() => {
    // A filter can remove the pane while the selection still holds the row's ID.
    if (slot.current?.id !== selectedId || paneRef.current === null) slot.current = undefined;
  });
  useLayoutEffect(() => {
    const onVisibilityChange = () => {
      if (document.hidden) slot.current = undefined;
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
      slot.current = undefined;
    };
  }, []);

  const start = (id: string, event: Event | undefined) => {
    // A second press on this row does not replace its open.
    if (id === selectedId) {
      if (slot.current?.id !== id) slot.current = undefined;
      return;
    }
    const press = beginNamedPress(TIMING_MARK.inboxOpen, event);
    if (press?.name !== TIMING_MARK.inboxOpen) {
      slot.current = undefined;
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
    slot.current = { id, priorReads, timing };
  };
  return { slot, start };
}

export const InboxOpenContext = createContext<InboxOpenTiming | undefined>(undefined);

export function useInboxOpenRead(queryKey: QueryKey) {
  const open = use(InboxOpenContext);
  const client = useQueryClient();
  const before = open === undefined ? undefined : client.getQueryState(queryKey);
  const cold = before === undefined || (before.data === undefined && before.fetchStatus === "idle");
  return {
    open,
    read: <T extends object>(request: (press?: NamedInboxPress) => Promise<T>): Promise<T> => {
      if (
        !cold ||
        open === undefined ||
        !open.isCurrent() ||
        open.press.attempted ||
        open.press.drawn
      ) {
        return request();
      }
      const query = client.getQueryCache().find({ exact: true, queryKey });
      if (
        query === undefined ||
        query.state.data !== undefined ||
        !open.canTimeRead(query.queryHash)
      ) {
        return request();
      }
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
  const { open, read } = useInboxOpenRead(options.queryKey);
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
