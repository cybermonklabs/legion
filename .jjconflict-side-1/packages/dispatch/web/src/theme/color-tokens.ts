import { useCallback, useRef, useSyncExternalStore } from "react";

const DARK_SCHEME_QUERY = "(prefers-color-scheme: dark)";

let schemeVersion = 0;

function rootStyle(): CSSStyleDeclaration | undefined {
  if (typeof document === "undefined" || typeof getComputedStyle === "undefined") return undefined;
  return getComputedStyle(document.documentElement);
}

export function readColorToken(name: `--color-${string}`): string {
  return rootStyle()?.getPropertyValue(name).trim() ?? "";
}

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

interface Held<K extends string> {
  readonly names: readonly K[];
  readonly colors: Record<K, string>;
  readonly version: number;
}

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
