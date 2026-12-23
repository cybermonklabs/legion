/** Holds the event loop for about `micros` microseconds. */
export function spin(micros: number): void {
  const end = performance.now() + micros / 1_000;
  while (performance.now() < end);
}

/** `count` Oh My Pi events, as a long session's history stands behind its live context. A read of
 *  an event's tag calls `onRead` and holds the event loop for about `micros` µs, as a cold read of
 *  a stored message takes longer than a read of one in memory. */
export function olderEvents(count: number, micros: number, onRead?: () => void): object[] {
  return Array.from({ length: count }, (_, index) =>
    Object.defineProperties(
      { content: `older ${index}`, id: `older-${index}`, origin: "Oh My Pi" },
      {
        role: { enumerable: true, value: "event" },
        timestamp: { enumerable: true, value: 50 },
        tag: {
          get() {
            onRead?.();
            spin(micros);
            return undefined;
          },
        },
      }
    )
  );
}
