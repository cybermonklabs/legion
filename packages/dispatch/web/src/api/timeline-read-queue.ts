import type { QueryClient } from "@tanstack/react-query";
import { backgroundRead, sameRead } from "./read-purpose";

const MAX_TIMELINE_READS = 4;

interface TimelineQueue {
  active: number;
  readonly waiting: (() => void)[];
}

const queues = new WeakMap<QueryClient, TimelineQueue>();

export async function queueTimelineRead<T>(
  client: QueryClient,
  signal: AbortSignal,
  read: () => Promise<T>,
  purpose?: "background"
): Promise<T> {
  const same = sameRead(purpose === "background" ? backgroundRead() : undefined);
  const queue = queues.get(client) ?? { active: 0, waiting: [] };
  queues.set(client, queue);
  signal.throwIfAborted();
  if (queue.active < MAX_TIMELINE_READS) {
    queue.active += 1;
  } else {
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    const start = () => {
      queue.active += 1;
      resolve();
    };
    const cancel = () => {
      const index = queue.waiting.indexOf(start);
      if (index < 0) return;
      queue.waiting.splice(index, 1);
      reject(signal.reason);
    };
    queue.waiting.push(start);
    signal.addEventListener("abort", cancel, { once: true });
    try {
      await promise;
    } finally {
      signal.removeEventListener("abort", cancel);
    }
  }
  try {
    signal.throwIfAborted();
    return await same(read);
  } finally {
    queue.active -= 1;
    queue.waiting.shift()?.();
  }
}
