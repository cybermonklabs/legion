/** Each of `items`, which carry no id, with a key of its own: its words (`words`) and how many
 *  earlier items say the same, so an item keeps its key when another comes before it. */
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
