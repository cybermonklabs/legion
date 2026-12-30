import { notifyManager, type Query, type QueryClient } from "@tanstack/react-query";

import { pressWriteOut, type WritePress } from "../components/focus-place";

export function pressUntilReadsEnd(
  client: QueryClient,
  press: WritePress,
  out: Set<Query>,
  read: () => void
): () => void {
  const cache = client.getQueryCache();
  const stopNoting = cache.subscribe((event) => {
    if (event.type === "updated") out.add(event.query);
  });
  try {
    read();
  } finally {
    stopNoting();
  }
  const stillOut = () => {
    for (const query of out) {
      if (query.state.fetchStatus === "idle" || cache.get(query.queryHash) !== query) {
        out.delete(query);
      }
    }
    return out.size > 0;
  };
  if (!stillOut()) return () => undefined;
  const end = pressWriteOut(press);
  const stop = cache.subscribe(() => {
    if (stillOut()) return;
    stop();
    notifyManager.schedule(end);
  });
  return () => {
    stop();
    end();
  };
}
