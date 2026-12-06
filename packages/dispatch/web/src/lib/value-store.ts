import { useSyncExternalStore } from "react";

/** One value a module holds outside React, and who to tell when it changes, for a component that
 *  reads it through `useValueStore` (`Notice.tsx`, `filing.ts`). */
export interface ValueStore<T> {
  /** The value now. */
  read(): T;
  /** Holds `next` in place of the value, and tells each listener. */
  set(next: T): void;
  /** Tells `listener` of each change of the value until the function it answers is called. */
  subscribe(listener: () => void): () => void;
}

/** A new store holding `initial`, with no listener. Its three functions hold no `this`, so each
 *  can be passed alone. */
export function createValueStore<T>(initial: T): ValueStore<T> {
  let value = initial;
  const listeners = new Set<() => void>();
  return {
    read: () => value,
    set: (next) => {
      value = next;
      for (const listener of listeners) listener();
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
}

/** `store`'s value, read by a component and drawn again on each change. */
export function useValueStore<T>(store: ValueStore<T>): T {
  return useSyncExternalStore(store.subscribe, store.read, store.read);
}
