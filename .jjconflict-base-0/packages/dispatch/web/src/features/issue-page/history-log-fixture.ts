import type { DispatchEvent } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import type { EventPages } from "../../api/event-feed";
import { historyLogKey } from "./history-log";

export function arriveInHistoryLog(
  queryClient: QueryClient,
  issueKey: string,
  event: DispatchEvent
): void {
  queryClient.setQueryData<EventPages>(historyLogKey(issueKey), (current) => {
    if (current === undefined) return current;
    return {
      ...current,
      pages: [[event, ...(current.pages[0] ?? [])], ...current.pages.slice(1)],
    };
  });
}
