export function rangeOf(
  order: readonly string[],
  anchor: string,
  clicked: string
): readonly string[] {
  const from = order.indexOf(anchor);
  const to = order.indexOf(clicked);
  if (from === -1 || to === -1) return [clicked];
  return order.slice(Math.min(from, to), Math.max(from, to) + 1);
}
