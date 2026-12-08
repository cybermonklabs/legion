import { useSyncExternalStore } from "react";

import { useSubscribeWhileShown } from "./pane-shown";

/**
 * One value that every reader on the page shares and one writer at a time publishes: the Filter
 * states a view offers the view row (`view-row-tools.tsx`), the groups it offers the heading line
 * (`heading-groups.ts`) and the node of the reader's place (`reader-place-node.ts`). It holds no React
 * component and imports none, so a module that hands a value over through it imports no component
 * with it.
 */

/** A value every reader shares; undefined while nothing is published. */
export interface PublishedValue<T> {
  /** The value now. */
  readonly current: () => T | undefined;
  /** Sets the value to `next` and tells every reader, unless `next` is the value now by
   *  identity. */
  readonly publish: (next: T | undefined) => void;
  /** Tells `listener` of each change, until the function it returns is called. */
  readonly subscribe: (listener: () => void) => () => void;
}

/** A new value every reader shares, undefined until something publishes one. */
export function publishedValue<T>(): PublishedValue<T> {
  let value: T | undefined;
  const listeners = new Set<() => void>();
  return {
    current: () => value,
    publish: (next) => {
      if (next === value) return;
      value = next;
      for (const listener of listeners) listener();
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

/** Nothing is published where the page is drawn on a server. */
const NOTHING_PUBLISHED = (): undefined => undefined;

/** `published`'s value now, for a component that draws again each time it changes. Inside a
 *  Contents pane hidden under a view that draws none it hears no change, and reads the value
 *  again as the pane shows (`pane-shown.ts`'s `useSubscribeWhileShown`): the heading line's
 *  group, which the pane marks its index line by. */
export function usePublishedValue<T>(published: PublishedValue<T>): T | undefined {
  return useSyncExternalStore(
    useSubscribeWhileShown(published.subscribe),
    published.current,
    NOTHING_PUBLISHED
  );
}
