import { afterAll, beforeAll } from "bun:test";

const APART_PX = 1_000;

export function pressEachControlAtItsOwnPlace(): void {
  const places = new WeakMap<EventTarget, number>();
  let given = 0;
  const place = (event: PointerEvent): void => {
    const { clientX, clientY, target } = event;
    if (target === null || clientX !== 0 || clientY !== 0) return;
    let at = places.get(target);
    if (at === undefined) {
      given += 1;
      at = given * APART_PX;
      places.set(target, at);
    }
    Object.defineProperty(event, "clientX", { value: at });
  };
  beforeAll(() => window.addEventListener("pointerdown", place, true));
  afterAll(() => window.removeEventListener("pointerdown", place, true));
}
