import type { QueryClient } from "@tanstack/react-query";

import type { DispatchEvent } from "./types";

/**
 * Listeners for the events the page's one live feed hears (`useEventFeed`), by query client: a
 * reader that needs an event itself, not only the reads it refreshes, hears it here, and opens no
 * subscription of its own on the socket. The feed tells each event it reads once, in the order it
 * hears them, after it writes the event into the issue's log and before it refreshes anything.
 */

const listeners = new WeakMap<QueryClient, Set<(event: DispatchEvent) => void>>();

/** Has `listener` hear each event `client`'s feed reads (`tellFeedEvent`), until the answer is
 *  called. */
export function subscribeFeedEvents(
  client: QueryClient,
  listener: (event: DispatchEvent) => void
): () => void {
  let held = listeners.get(client);
  if (held === undefined) {
    held = new Set();
    listeners.set(client, held);
  }
  const set = held;
  set.add(listener);
  return () => {
    set.delete(listener);
  };
}

/** Tells each listener of `client` (`subscribeFeedEvents`) of `event`, once each. */
export function tellFeedEvent(client: QueryClient, event: DispatchEvent): void {
  for (const listener of [...(listeners.get(client) ?? [])]) listener(event);
}
