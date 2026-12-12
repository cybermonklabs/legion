import { useCallback, useRef, useSyncExternalStore } from "react";

// A script that draws on a canvas, or hands a colour to a library that does, cannot name a
// Tailwind class or a `var()`: it reads the value of a `styles.css` colour token here. A token's
// dark value takes over from its light one with the colour scheme, so `useColorTokens` reads them
// again whenever the scheme changes.

const DARK_SCHEME_QUERY = "(prefers-color-scheme: dark)";

/** A monotonic invalidation counter, bumped by `subscribeToScheme` on each subscription and on
 *  each scheme change: a snapshot read at the same count is still the scheme's. */
let schemeVersion = 0;

/** The root element's computed style, or `undefined` where there is no document to read it from. */
function rootStyle(): CSSStyleDeclaration | undefined {
  if (typeof document === "undefined" || typeof getComputedStyle === "undefined") return undefined;
  return getComputedStyle(document.documentElement);
}

/** The value `styles.css` gives the colour token `name` now, read off the root element; empty
 *  where there is no document to read it from. */
export function readColorToken(name: `--color-${string}`): string {
  return rootStyle()?.getPropertyValue(name).trim() ?? "";
}

/** Calls `listener` each time the colour scheme changes, after counting the change in
 *  `schemeVersion`; a browser with no `matchMedia` never reports one. A subscription counts as a
 *  change too: a scheme that changed after a hook's first render and before it subscribed fired
 *  its `change` to no listener, and React's read of the snapshot after the subscription must read
 *  the tokens again to see it. */
function subscribeToScheme(listener: () => void): () => void {
  schemeVersion++;
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return () => {};
  const list = window.matchMedia(DARK_SCHEME_QUERY);
  const onChange = () => {
    schemeVersion++;
    listener();
  };
  list.addEventListener("change", onChange);
  return () => list.removeEventListener("change", onChange);
}

/** The names a snapshot was read for, the values it read, and the `schemeVersion` it read them
 *  at. */
interface Held<K extends string> {
  readonly names: readonly K[];
  readonly colors: Record<K, string>;
  readonly version: number;
}

/**
 * The value of each colour token of `names`, read when the hook first reads those names and again
 * whenever the colour scheme changes; a render in between reads no style. The record is the same
 * object for as long as every value reads the same, so an effect that depends on it runs again
 * only when a colour did change.
 */
export function useColorTokens<const T extends readonly `--color-${string}`[]>(
  names: T
): Record<T[number], string> {
  const held = useRef<Held<T[number]>>(undefined);
  const getSnapshot = useCallback((): Record<T[number], string> => {
    const before = held.current;
    const sameNames =
      before !== undefined &&
      (before.names === names ||
        (before.names.length === names.length &&
          before.names.every((name, i) => name === names[i])));
    if (sameNames && before.version === schemeVersion) return before.colors;
    const style = rootStyle();
    const colors = Object.fromEntries(
      names.map((name) => [name, style?.getPropertyValue(name).trim() ?? ""])
    ) as Record<T[number], string>;
    if (sameNames && before.names.every((name) => colors[name] === before.colors[name])) {
      held.current = { colors: before.colors, names, version: schemeVersion };
      return before.colors;
    }
    held.current = { colors, names, version: schemeVersion };
    return colors;
  }, [names]);
  return useSyncExternalStore(subscribeToScheme, getSnapshot);
}
