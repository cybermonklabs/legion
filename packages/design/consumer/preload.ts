import { afterEach, beforeEach } from "bun:test";

let restore: (() => void) | undefined;
beforeEach(() => {
  // happy-dom has no layout; the real browser measures this scroll box itself.
  let owner: object | null = HTMLElement.prototype;
  while (owner !== null && !Object.hasOwn(owner, "clientHeight"))
    owner = Object.getPrototypeOf(owner);
  if (owner === null) throw new Error("The test DOM has no clientHeight descriptor.");
  const prototype = owner;
  const descriptor = Object.getOwnPropertyDescriptor(prototype, "clientHeight");
  if (descriptor === undefined) throw new Error("The clientHeight descriptor disappeared.");
  Object.defineProperty(prototype, "clientHeight", {
    ...descriptor,
    get(this: HTMLElement) {
      return this.getAttribute("data-testid") === "samples-scroll"
        ? 600
        : descriptor.get?.call(this);
    },
  });
  restore = () => Object.defineProperty(prototype, "clientHeight", descriptor);
});
afterEach(() => {
  restore?.();
  restore = undefined;
});
