import { QueryClient } from "@tanstack/react-query";
import { watchAccessRefusals } from "./api";

/**
 * The query client of the Activity pages. A saved answer is shown again for 30 seconds without a
 * new read. When any Activity read is refused because access was withdrawn or could not be
 * verified, a page read or an Ask request alike, no earlier answer stays on screen: every saved
 * answer is dropped, because the browser cannot tell which projects the refusal covers. Reads on
 * screen start again and show their own answer or refusal.
 */
export function activityQueryClient(): QueryClient {
  return new ActivityQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000, refetchOnWindowFocus: false } },
  });
}

/** Watches for refusals while a `QueryClientProvider` shows the client. */
class ActivityQueryClient extends QueryClient {
  #mounts = 0;
  #stop: (() => void) | undefined;

  override mount() {
    super.mount();
    if (++this.#mounts === 1) this.#stop = watchAccessRefusals(() => forgetAnswers(this));
  }

  override unmount() {
    super.unmount();
    if (--this.#mounts === 0) this.#stop?.();
  }
}

function forgetAnswers(client: QueryClient) {
  const cache = client.getQueryCache();
  // Only reads that hold data are dropped: a read refused again ends without data, so the
  // refusals of the reads started again end here.
  const holding = cache.getAll().filter((query) => query.state.data !== undefined);
  const shown = holding.filter((query) => query.getObserversCount() > 0);
  for (const query of holding) if (!shown.includes(query)) cache.remove(query);
  void client.resetQueries({ predicate: (query) => shown.includes(query) });
}
