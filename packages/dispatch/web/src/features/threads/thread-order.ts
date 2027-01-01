import { useUserPreference } from "../../hooks/userPreference";

export const THREAD_ORDERS = ["oldest", "newest"] as const;
export type ThreadOrder = (typeof THREAD_ORDERS)[number];

export const THREAD_ORDER_LABELS: Record<ThreadOrder, string> = {
  newest: "Newest first",
  oldest: "Oldest first",
};

export function useThreadOrder(): [ThreadOrder, (next: ThreadOrder) => void] {
  return useUserPreference<ThreadOrder>(
    "inbox.thread-order",
    (stored) => (stored === "newest" ? "newest" : "oldest"),
    (value) => value
  );
}
