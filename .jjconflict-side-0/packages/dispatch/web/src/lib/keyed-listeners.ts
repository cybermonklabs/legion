/** Who to tell when the value a store holds under a key changes, for a component that reads that
 *  key through `useSyncExternalStore` (`draft-store.ts`, `form-refusals.ts`). */
export interface KeyedListeners {
  /** Tells `listener` of each change of `key`'s value until the function it answers is called;
   *  a key goes with its last listener. */
  subscribe(key: string, listener: () => void): () => void;
  /** Tells each listener of `key` that its value changed. */
  tell(key: string): void;
}

/** A new set of listeners, empty. Its two functions hold no `this`, so either can be passed
 *  alone. */
export function keyedListeners(): KeyedListeners {
  const listeners = new Map<string, Set<() => void>>();
  return {
    subscribe: (key, listener) => {
      const keyListeners = listeners.get(key) ?? new Set<() => void>();
      listeners.set(key, keyListeners);
      keyListeners.add(listener);
      return () => {
        keyListeners.delete(listener);
        if (keyListeners.size === 0) listeners.delete(key);
      };
    },
    tell: (key) => {
      for (const listener of listeners.get(key) ?? []) listener();
    },
  };
}
