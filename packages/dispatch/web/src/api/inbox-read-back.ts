import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { waitingForPausedReads } from "./query-client";

/** Starts the write's existing invalidations once and shares their completion up to the
 * write's deadline. Releasing the form does not cancel any of the shared queries. */
export function inboxReadsBack(
  client: QueryClient,
  pressedAt: number,
  keys: readonly QueryKey[]
): Promise<void> {
  const reads = waitingForPausedReads(client, () =>
    keys.map((queryKey) => client.invalidateQueries({ queryKey }))
  );
  const remaining = pressedAt + SEND_DEADLINE_MS - Date.now();
  if (remaining <= 0) return Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  const finish = () => {
    if (timer === undefined) return;
    window.clearTimeout(timer);
    timer = undefined;
    resolve();
  };
  let timer: number | undefined = window.setTimeout(finish, remaining);
  void Promise.allSettled(reads).then(finish);
  return promise;
}
