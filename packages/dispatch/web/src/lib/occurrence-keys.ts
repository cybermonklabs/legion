export function occurrenceKeys<T>(items: readonly T[], identity: (item: T) => string): string[] {
  const seen = new Map<string, number>();
  return items.map((item) => {
    const of = identity(item);
    const count = seen.get(of) ?? 0;
    seen.set(of, count + 1);
    return JSON.stringify([of, count]);
  });
}
export const plantedControl16850App: number = "x";
