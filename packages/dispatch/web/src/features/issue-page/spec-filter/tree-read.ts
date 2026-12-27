export function treeRead<T extends object>(read: T) {
  return { ...read, enabled: false } as const;
}
