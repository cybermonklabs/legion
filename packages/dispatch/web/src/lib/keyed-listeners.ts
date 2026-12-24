export interface KeyedListeners {
  subscribe(key: string, listener: () => void): () => void;
  tell(key: string): void;
}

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
