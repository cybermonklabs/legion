import { useEffect, useState } from "react";

/** Code that loads apart from the entry's, which the page may start loading before anything draws
 *  it (`preloadable`). */
export interface Preloadable<Module> {
  /**
   * The code, as `lazy()` takes it: before it has loaded, the one load, shared with `preload`,
   * which a failure ends so that the next ask loads again; once it has, a thenable that settles
   * as it is asked, in the same call. `lazy()` reads what its loader answers in that call, so a
   * component whose code has loaded draws in the render that first asks for it, with no
   * Suspense boundary's fallback and no retry of one.
   */
  readonly load: () => Promise<Module>;
  /** Whether the code has loaded. */
  readonly loaded: () => boolean;
  /** Starts the load where none has started. It says nothing of a failure: what draws the code
   *  asks again (`load`) and says it. */
  readonly preload: () => void;
}

/**
 * The code `read` loads, which a page may start loading as it starts (`preload`), so that it has
 * loaded by the time something draws it (dispatch://INFRA-2918: a route that asks for its page's
 * code only once the shell has drawn draws the page only when something else renders the shell
 * again, or 300 ms after the route's fallback showed, which is how long React holds a Suspense
 * boundary's retry back).
 */
export function preloadable<Module>(read: () => Promise<Module>): Preloadable<Module> {
  let module: { readonly loaded: Module } | undefined;
  let loading: Promise<Module> | undefined;
  const start = (): Promise<Module> => {
    loading ??= read().then(
      (loaded) => {
        module = { loaded };
        return loaded;
      },
      (error: unknown) => {
        loading = undefined;
        throw error;
      }
    );
    return loading;
  };
  return {
    load: () => {
      if (module === undefined) return start();
      const { loaded } = module;
      // Not a promise, which settles only after the call that asks: `lazy()` calls `then` once,
      // with what it does on the code's arrival, and reads the module in that same call.
      const settled: PromiseLike<Module> = {
        // biome-ignore lint/suspicious/noThenProperty: `lazy()` reads code that has loaded in the call that asks for it only through a thenable that calls back at once.
        then: (onLoaded) => {
          onLoaded?.(loaded);
          return settled as never;
        },
      };
      return settled as Promise<Module>;
    },
    loaded: () => module !== undefined,
    preload: () => void start().catch(() => undefined),
  };
}

/**
 * Whether `code` has settled, loaded or refused: true from the first render where it has loaded
 * by then, else from the render after it settles. A component that draws the code's component
 * through `lazy()` draws its own fallback until then, so that code never suspends the boundary
 * around it: a boundary suspended there would show what it holds no sooner than 300 ms after
 * its fallback showed, how long React holds a boundary's retry back, unless something else
 * rendered it first. Code that loaded before the first render, as on an address whose code the
 * page starts loading as it starts (`preload`, main.tsx), draws in that render. A refusal settles
 * it too: the lazy component then throws it to the error boundary around, as it would anyway.
 * No `code` is settled.
 */
export function useCodeSettled(code: Preloadable<unknown> | undefined): boolean {
  const [settled, setSettled] = useState(() => code?.loaded() ?? true);
  useEffect(() => {
    if (settled || code === undefined) return;
    let mounted = true;
    const settle = (): void => {
      if (mounted) setSettled(true);
    };
    void code.load().then(settle, settle);
    return () => {
      mounted = false;
    };
  }, [code, settled]);
  return settled;
}
