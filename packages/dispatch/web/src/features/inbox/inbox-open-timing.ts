import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, use, useLayoutEffect } from "react";

import { api } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import { drawNamedResult, type NamedPress } from "../../lib/browser-timings";

export interface InboxOpenTiming {
  readonly press: NamedPress;
  readonly isCurrent: () => boolean;
  result?: object;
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
        ? `#inbox-pane [data-testid="ask-${id}"]`
        : `[data-inbox-thread="${id}"]`;
    return drawNamedResult(open.press, selector, open.isCurrent);
  }, [data, open, target, threadId]);
}
