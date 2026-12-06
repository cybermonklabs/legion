import { act } from "@testing-library/react";

/** Hides or shows the page as a browser does: `document.visibilityState`, and the
 *  `visibilitychange` that TanStack's `focusManager` hears on `window`. A row that hides the page
 *  calls `restorePageVisibility` in its `finally`. */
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

/** Gives `document.visibilityState` back to happy-dom, which a row's `setPageHidden(true)` took. */
export function restorePageVisibility(): void {
  Reflect.deleteProperty(document, "visibilityState");
}
