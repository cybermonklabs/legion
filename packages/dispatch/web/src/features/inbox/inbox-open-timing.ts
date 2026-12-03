import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, use, useLayoutEffect } from "react";

import { api } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import { beginNamedPress, drawNamedResult, type NamedPress } from "../../lib/browser-timings";
import { TIMING_MARK } from "../../lib/timing-contract";
import { type BlockAsk, isDecisionAsk } from "./ask-decision";

export interface InboxOpenTiming {
  readonly press: NamedPress;
  readonly isCurrent: () => boolean;
  result?: object;
}

export interface InboxOpenSelection {
  readonly id: string;
  readonly timing: InboxOpenTiming;
}

type InboxOpenSlot = { current: InboxOpenSelection | undefined };

/** A timed open cannot follow the selection to another row. */
export function retainInboxOpenTiming(slot: InboxOpenSlot, selectedId: string | undefined): void {
  if (slot.current?.id !== selectedId) slot.current = undefined;
}

/** Pressing the already selected row does not start a read or replace its pending timing. */
export function startInboxOpenTiming(
  slot: InboxOpenSlot,
  selectedId: string | undefined,
  id: string,
  event: Event | undefined
): void {
  if (id === selectedId) return;
  const press = beginNamedPress(TIMING_MARK.inboxOpen, event);
  if (press === undefined) {
    slot.current = undefined;
    return;
  }
  const timing: InboxOpenTiming = { isCurrent: () => slot.current?.timing === timing, press };
  slot.current = { id, timing };
}

export const InboxOpenContext = createContext<InboxOpenTiming | undefined>(undefined);

export function useInboxOpenRead(queryKey: QueryKey) {
  const open = use(InboxOpenContext);
  const client = useQueryClient();
  const before = open === undefined ? undefined : client.getQueryState(queryKey);
  const cold = before === undefined || (before.data === undefined && before.fetchStatus === "idle");
  return {
    open,
    read: <T>(request: (press?: NamedPress) => Promise<T>): Promise<T> => {
      if (
        !cold ||
        open === undefined ||
        !open.isCurrent() ||
        open.press.attempted ||
        client.getQueryData(queryKey) !== undefined
      ) {
        return request();
      }
      return request(open.press).then((data) => {
        if (open.press.request !== undefined && typeof data === "object" && data !== null) {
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
    queryFn: () =>
      read((press) => (press === undefined ? api.getAsk(threadId) : api.getAsk(threadId, press))),
  });
  return { open, thread };
}

/** The document's card draws only a decision result; ordinary asks are timed by ThreadBody. */
export function inboxDecisionResult(data: { ask: BlockAsk } | undefined): object | undefined {
  return data !== undefined && isDecisionAsk(data.ask) ? data : undefined;
}

export function useInboxOpenResult(
  open: InboxOpenTiming | undefined,
  data: object | undefined,
  threadId: string,
  target: "thread" | "decision" = "thread"
): void {
  useLayoutEffect(() => {
    if (open === undefined || data === undefined || open.result !== data || !open.isCurrent())
      return;
    const id = CSS.escape(threadId);
    const selector =
      target === "decision"
        ? `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"])`
        : `[data-inbox-thread="${id}"]`;
    return drawNamedResult(open.press, selector, open.isCurrent);
  }, [data, open, target, threadId]);
}
