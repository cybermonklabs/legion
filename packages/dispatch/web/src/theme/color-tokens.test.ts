import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { themeTokenDeclarations } from "@legion/design/checks/built-css-tokens";
import { act, renderHook } from "@testing-library/react";
import { useLayoutEffect } from "react";

import { readColorToken, useColorTokens } from "./color-tokens";

// happy-dom loads no style sheet: the preload (`__tests__/setup.ts`) sets each token of
// `styles.css`'s `@theme static` block on the root element's own style, with its light value. A
// row here stands in for the browser's switch of scheme by setting a token's dark value there, as
// the dark scheme's `:root` would, and firing the scheme query's `change`.

const DARK_SCHEME_QUERY = "(prefers-color-scheme: dark)";
const AXIS = "--color-chart-axis";
const PRESENCE = "--color-presence-1";
const NAMES = [AXIS, PRESENCE] as const;

/** The value the dark scheme's `:root` of `styles.css` gives each token it changes. */
const DARK_VALUES: ReadonlyMap<string, string> = new Map(
  themeTokenDeclarations(readFileSync(join(import.meta.dir, "..", "styles.css"), "utf8"))
    .filter(({ block }) => block === "dark :root")
    .map(({ property, value }) => [property, value])
);
const DARK_AXIS = DARK_VALUES.get(AXIS) ?? "";

const root = document.documentElement.style;
/** What each property a row set on the root element held before it, put back after the row. */
const heldBefore = new Map<string, string>();

/** Sets `name` on the root element's own style, as a style sheet's rule for the root would. */
function setRootToken(name: string, value: string): void {
  if (!heldBefore.has(name)) heldBefore.set(name, root.getPropertyValue(name));
  root.setProperty(name, value);
}

const originalMatchMedia = window.matchMedia;

/** Puts in `window.matchMedia` a query list whose `change` listeners the row holds and fires, and
 *  answers them and each query asked. */
function stubSchemeQuery(): {
  readonly fire: () => void;
  readonly listeners: ReadonlySet<EventListener>;
  readonly queries: readonly string[];
} {
  const listeners = new Set<EventListener>();
  const queries: string[] = [];
  window.matchMedia = ((query: string) => {
    queries.push(query);
    return {
      addEventListener: (type: string, listener: EventListener) => {
        if (type === "change") listeners.add(listener);
      },
      matches: false,
      media: query,
      removeEventListener: (type: string, listener: EventListener) => {
        if (type === "change") listeners.delete(listener);
      },
    } as unknown as MediaQueryList;
  }) as typeof window.matchMedia;
  const fire = () => {
    for (const listener of [...listeners]) listener(new Event("change"));
  };
  return { fire, listeners, queries };
}

afterEach(() => {
  window.matchMedia = originalMatchMedia;
  for (const [name, value] of heldBefore) {
    if (value === "") root.removeProperty(name);
    else root.setProperty(name, value);
  }
  heldBefore.clear();
});

test("readColorToken reads a token set on the root element, trimmed", () => {
  setRootToken("--color-test-token", "  rebeccapurple ");
  expect(readColorToken("--color-test-token")).toBe("rebeccapurple");
});

test("readColorToken reads an empty string for a token nothing sets", () => {
  expect(root.getPropertyValue("--color-no-such-token")).toBe("");
  expect(readColorToken("--color-no-such-token")).toBe("");
});

test("readColorToken reads a token of @theme static that the preload set", () => {
  expect(readColorToken(PRESENCE)).toBe("#0284c7");
});

test("useColorTokens reads each token again when the colour scheme changes", () => {
  const scheme = stubSchemeQuery();
  const light = { [AXIS]: readColorToken(AXIS), [PRESENCE]: readColorToken(PRESENCE) };
  // The axis changes with the scheme; a presence colour is the same in both.
  expect(light[AXIS]).not.toBe("");
  expect(DARK_AXIS).not.toBe("");
  expect(DARK_AXIS).not.toBe(light[AXIS]);
  expect(DARK_VALUES.has(PRESENCE)).toBe(false);

  const hook = renderHook(() => useColorTokens(NAMES));
  expect(hook.result.current).toEqual(light);
  expect(scheme.queries).toContain(DARK_SCHEME_QUERY);

  // A value that changes with no change of scheme is not read, though the hook renders again,
  // until the scheme changes.
  setRootToken(AXIS, DARK_AXIS);
  hook.rerender();
  expect(hook.result.current).toEqual(light);
  act(() => scheme.fire());
  expect(hook.result.current).toEqual({ [AXIS]: DARK_AXIS, [PRESENCE]: light[PRESENCE] });

  act(() => {
    setRootToken(AXIS, light[AXIS]);
    scheme.fire();
  });
  expect(hook.result.current).toEqual(light);
  hook.unmount();
});

// A scheme that changes after the hook's first render and before it subscribes fires its `change`
// to no listener. React reads the snapshot once more after it subscribes, and that read must see
// the new value, or the chart keeps the old scheme's colours until the scheme changes again.
test("useColorTokens reads a scheme change that lands between its first render and its subscription", () => {
  stubSchemeQuery();
  const hook = renderHook(() => {
    const colors = useColorTokens(NAMES);
    // A layout effect runs after the render and before the passive effect that subscribes.
    useLayoutEffect(() => setRootToken(AXIS, DARK_AXIS), []);
    return colors;
  });
  expect(hook.result.current[AXIS]).toBe(DARK_AXIS);
  hook.unmount();
});

test("useColorTokens answers the same record while every value reads the same", () => {
  const scheme = stubSchemeQuery();
  // A new list of the same names at each render, as a caller writing it inline passes.
  const hook = renderHook(
    ({ round }: { round: number }) => ({
      colors: useColorTokens([AXIS, PRESENCE]),
      round,
    }),
    { initialProps: { round: 0 } }
  );
  const first = hook.result.current.colors;

  hook.rerender({ round: 1 });
  expect(hook.result.current.round).toBe(1);
  expect(hook.result.current.colors).toBe(first);
  act(() => scheme.fire());
  expect(hook.result.current.colors).toBe(first);

  act(() => {
    setRootToken(AXIS, DARK_AXIS);
    scheme.fire();
  });
  expect(hook.result.current.colors).not.toBe(first);
  expect(hook.result.current.colors[AXIS]).toBe(DARK_AXIS);
  hook.unmount();
});

test("useColorTokens stops listening to the colour scheme when it unmounts", () => {
  const scheme = stubSchemeQuery();
  const hook = renderHook(() => useColorTokens(NAMES));
  expect(scheme.listeners.size).toBe(1);
  hook.unmount();
  expect(scheme.listeners.size).toBe(0);
});
