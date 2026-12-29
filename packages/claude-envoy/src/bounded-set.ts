export function trimBounded(remembered: Set<string>, max: number): void {
  while (remembered.size > max) {
    const oldest = remembered.values().next().value
    if (oldest === undefined) break
    remembered.delete(oldest)
  }
}

export function rememberBounded(remembered: Set<string>, value: string, max: number): void {
  remembered.add(value)
  trimBounded(remembered, max)
}

export function rememberBoundedEntry<T>(
  remembered: Map<string, T>,
  key: string,
  value: T,
  max: number,
  dropped?: (key: string, value: T) => void,
): void {
  remembered.set(key, value)
  while (remembered.size > max) {
    const oldest = remembered.entries().next().value
    if (oldest === undefined) break
    remembered.delete(oldest[0])
    dropped?.(oldest[0], oldest[1])
  }
}
