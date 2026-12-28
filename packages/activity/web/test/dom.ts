import { afterAll, afterEach } from "bun:test";
import { GlobalRegistrator } from "@happy-dom/global-registrator";
import { until } from "@legion/test-fixtures/wait";

// Server tests run in the same `bun test` process and need Bun's own fetch, Request and Response,
// so each browser test file registers the DOM for its own tests and removes it afterwards.
// `bun test` shares modules between files: query `within(document.body)`, because
// Testing Library's `screen` stays bound to the body of the first registered DOM.
export async function registerDom(url: string) {
  const bunTimers = { setTimeout, clearTimeout, setInterval, clearInterval, queueMicrotask };
  GlobalRegistrator.register({ url });
  const domTimers = { setTimeout, clearTimeout, setInterval, clearInterval, queueMicrotask };
  // Under happy-dom, a closing Base UI popup waits about 25 s for its exit animations.
  Object.assign(globalThis, { BASE_UI_ANIMATIONS_DISABLED: true });
  afterAll(() => {
    Reflect.deleteProperty(globalThis, "BASE_UI_ANIMATIONS_DISABLED");
    return GlobalRegistrator.unregister();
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
    until<T>(what: string, probe: () => T | PromiseLike<T>) {
      return library.getConfig().asyncWrapper(() => until(what, probe));
    },
  };
}
