export function keyedByWords<T>(
  items: readonly T[],
  words: (item: T) => string
): [key: string, item: T][] {
  const said = new Map<string, number>();
  return items.map((item) => {
    const text = words(item);
    const earlier = said.get(text) ?? 0;
    said.set(text, earlier + 1);
    return [`${earlier}:${text}`, item];
  });
}
