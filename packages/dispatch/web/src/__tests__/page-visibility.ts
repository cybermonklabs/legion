import { act } from "@testing-library/react";

export function setPageHidden(hidden: boolean): void {
  if (hidden) {
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  } else {
    Reflect.deleteProperty(document, "visibilityState");
  }
  act(() => {
    window.dispatchEvent(new Event("visibilitychange"));
  });
}

export function restorePageVisibility(): void {
  Reflect.deleteProperty(document, "visibilityState");
}
