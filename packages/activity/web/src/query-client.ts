import { type Query, QueryCache, QueryClient } from "@tanstack/react-query";
import { isAccessRefusal } from "./api";

/**
 * The query client of the Activity pages. A saved answer is shown again for 30 seconds without a
 * new read. When a read is refused because access was withdrawn or could not be verified, no
 * earlier answer stays on screen: the refused read drops the data it held, and every other saved
 * answer is dropped too, because the browser cannot tell which projects the refusal covers. Reads
 * on screen start again and show their own answer or refusal.
 */
export function activityQueryClient(): QueryClient {
  const client: QueryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000, refetchOnWindowFocus: false } },
    queryCache: new QueryCache({
      onError(error, query) {
        if (isAccessRefusal(error)) forgetAnswers(client, query);
      },
    }),
  });
  return client;
}

function forgetAnswers(client: QueryClient, refused: Query<unknown, unknown>) {
  refused.setState({ data: undefined, dataUpdatedAt: 0 });
  const cache = client.getQueryCache();
  // Only reads that still hold data are dropped, so the refusals of restarted reads end here.
  const holding = cache
    .getAll()
    .filter((query) => query !== refused && query.state.data !== undefined);
  const shown = holding.filter((query) => query.getObserversCount() > 0);
  for (const query of holding) if (!shown.includes(query)) cache.remove(query);
  void client.resetQueries({ predicate: (query) => shown.includes(query) });
}
