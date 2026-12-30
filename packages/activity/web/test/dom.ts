import { afterAll, afterEach } from "bun:test";
import { createRequire } from "node:module";
import { GlobalRegistrator } from "@happy-dom/global-registrator";
import { settled, until } from "@legion/test-fixtures/wait";

/**
 * Each browser file owns its globals so server tests can use Bun's fetch, Request and Response.
 * Query within the current document because Testing Library binds `screen` to the first one.
 * React's queued passive effects still need the window after Testing Library unmounts the roots.
 *
 * `nativeFetch` is Bun's own fetch, taken before the registration replaces it with the window's.
 * A file that stubs `fetch` restores this one: the window's fetch fails every call once its window
 * closes, so restoring it would break every later file of the process that reads over HTTP.
 */
export async function registerDom(url: string) {
  const nativeFetch = globalThis.fetch;
  const bunTimers = { setTimeout, clearTimeout, setInterval, clearInterval, queueMicrotask };
  GlobalRegistrator.register({ url });
  const domTimers = { setTimeout, clearTimeout, setInterval, clearInterval, queueMicrotask };
  // Under happy-dom, a closing Base UI popup waits about 25 s for its exit animations.
  Object.assign(globalThis, { BASE_UI_ANIMATIONS_DISABLED: true });
  afterAll(async () => {
    try {
      const scheduler: {
        unstable_IdlePriority: number;
        unstable_scheduleCallback(priority: number, callback: () => void): void;
      } = createRequire(import.meta.resolve("react-dom"))("scheduler");
      const drained = Promise.withResolvers<void>();
      scheduler.unstable_scheduleCallback(scheduler.unstable_IdlePriority, () => {
        drained.resolve();
      });
      await settled("React scheduler to reach idle", drained.promise);
    } finally {
      Reflect.deleteProperty(globalThis, "BASE_UI_ANIMATIONS_DISABLED");
      await GlobalRegistrator.unregister();
    }
  });
  // React DOM keeps the timer functions it finds when it first loads, and a closed happy-dom
  // window ignores calls to its own, so React DOM must load with Bun's timers or later test
  // files would never see a state update. Other code keeps the window's timers, which stop
  // when the window closes instead of firing after the DOM is gone.
  // React DOM also checks for a document when it loads, so it must load after the registration.
  Object.assign(globalThis, bunTimers);
  const library = await import("@testing-library/react");
  Object.assign(globalThis, domTimers);
  afterEach(async () => {
    await library.act(async () => {
      library.cleanup();
    });
  });
  return {
    ...library,
    nativeFetch,
    until<T>(what: string, probe: () => T | PromiseLike<T>) {
      return library.getConfig().asyncWrapper(() => until(what, probe));
    },
  };
}
