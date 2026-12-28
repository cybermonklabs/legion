import { QueryClient } from "@tanstack/react-query";

/**
 * The app's query client. An answer stays fresh for 30 s, so a page that needs it again in that
 * time, such as a window change to a window read ahead (`window-change.tsx`), sends no read.
 */
export function activityQueryClient() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000, refetchOnWindowFocus: false } },
  });
}
