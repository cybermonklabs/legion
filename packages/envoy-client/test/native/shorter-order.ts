/**
 * The order without each event, and each pair of events, that its fault does not need. `shows` plays an order: it gives
 * the events that happened when the same fault shows, and nothing when it does not.
 */
export function shorterOrder<Event>(
  order: readonly Event[],
  shows: (order: readonly Event[]) => readonly Event[] | undefined
): readonly Event[] {
  const without = (from: readonly Event[], isLeftOut: (index: number) => boolean) =>
    shows(from.filter((_event, index) => !isLeftOut(index)));
  const withoutPair = (from: readonly Event[]): readonly Event[] | undefined => {
    for (let a = 0; a < from.length; a += 1)
      for (let b = a; b < from.length; b += 1) {
        const next = without(from, (index) => index === a || index === b);
        if (next !== undefined) return next;
      }
    return undefined;
  };
  let best = order;
  for (let size = Math.ceil(order.length / 2); size > 1; size = Math.floor(size / 2))
    for (let from = 0; from < best.length; ) {
      const next = without(best, (index) => index >= from && index < from + size);
      if (next === undefined) from += size;
      else best = next;
    }
  for (let next = withoutPair(best); next !== undefined; next = withoutPair(best)) best = next;
  return best;
}
