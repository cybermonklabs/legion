export function rememberBounded(
  remembered: Set<string>,
  value: string,
  max: number,
  onDrop?: (dropped: string) => void,
): void {
  remembered.add(value)
  while (remembered.size > max) {
    const oldest = remembered.values().next().value
    if (oldest === undefined) break
    remembered.delete(oldest)
    onDrop?.(oldest)
  }
}

export function rememberBoundedEntry<Value>(
  remembered: Map<string, Value>,
  key: string,
  value: Value,
  max: number,
  dropped?: (key: string, value: Value) => void,
): void {
  remembered.set(key, value)
  while (remembered.size > max) {
    const oldest = remembered.entries().next().value
    if (oldest === undefined) break
    remembered.delete(oldest[0])
    dropped?.(oldest[0], oldest[1])
  }
}
