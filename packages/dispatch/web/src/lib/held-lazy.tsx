import { type ComponentType, lazy, type ReactNode, useState } from "react";

/** A module as `lazy` takes it: the component is its default export. */
export interface ComponentModule<P> {
  readonly default: ComponentType<P>;
}

/** A component loaded with `import()`, with the one loader its module is fetched by. */
export type HeldLazy<P> = ((props: P) => ReactNode) & {
  /** Fetches the module and holds it once it has arrived: what the entry starts beside the
   *  landing read (`app.tsx`, `preloadRouteChunk`), and what the component asks for itself
   *  where the module is not held yet. Calling it twice costs one download. */
  readonly load: () => Promise<ComponentModule<P>>;
};

/** Every component `heldLazy` has made, which `isHeldLazy` answers from. */
const madeByHeldLazy = new WeakSet<object>();

/** Whether `value` is a component `heldLazy` made. A held lazy is a function component, which
 *  no tag of React's marks as loaded on demand, so this is how a reader tells it from a page
 *  drawn eagerly, as row T5 of `route-table.test.ts` does for every route's component. */
export function isHeldLazy(value: unknown): boolean {
  return typeof value === "function" && madeByHeldLazy.has(value);
}

/**
 * A component loaded with `import()` that renders without suspending once its module has
 * arrived.
 *
 * React's `lazy` suspends on its first render even where the module is already loaded: it asks
 * its loader for a promise and reads that promise's state at once, and a promise answers no
 * sooner than the next microtask. A boundary that suspends commits its fallback, and React
 * reveals each boundary that suspended on a retry of its own, holding a later reveal back by
 * its fallback throttle, so two lazy components drawn in one commit - a route's page and the
 * margin beside it - are drawn in two, and the reads each makes as it mounts go out apart.
 *
 * So `load` holds the module once its promise answers, and a mount that finds it held renders
 * the module's component at once. A mount that finds nothing held renders `lazy` of the same
 * `load`, which suspends as `lazy` does. Each mount keeps the one it began with for as long as it
 * lasts: a component of another type in its place would mount the page again. The preload and
 * the render call the one loader, so the two cannot fetch different chunks. A load that fails
 * holds nothing. Where the preload's own call failed, the next mount asks for the module again
 * through `lazy`, whose failure reaches the error boundary above it as any lazy component's
 * does; a failure of `lazy`'s own call React keeps, and throws again on every later mount.
 */
export function heldLazy<P extends object>(load: () => Promise<ComponentModule<P>>): HeldLazy<P> {
  let held: ComponentType<P> | undefined;
  const hold = () =>
    load().then((module) => {
      held = module.default;
      return module;
    });
  const Lazy: ComponentType<P> = lazy(hold);
  const Held = (props: P): ReactNode => {
    const [Component] = useState(() => held ?? Lazy);
    return <Component {...props} />;
  };
  const component = Object.assign(Held, { load: hold });
  madeByHeldLazy.add(component);
  return component;
}
