import { onlineManager } from "@tanstack/react-query";
import { act } from "@testing-library/react";

/** Changes the browser state and fires the same event a real network transition sends. */
export function mockBrowserNetwork() {
  const original = Object.getOwnPropertyDescriptor(navigator, "onLine");
  const queryOnline = onlineManager.isOnline();
  return {
    async set(online: boolean): Promise<void> {
      await act(async () => {
        Object.defineProperty(navigator, "onLine", { configurable: true, value: online });
        window.dispatchEvent(new Event(online ? "online" : "offline"));
      });
    },
    async restore(): Promise<void> {
      await act(async () => {
        if (original === undefined) Reflect.deleteProperty(navigator, "onLine");
        else Object.defineProperty(navigator, "onLine", original);
        window.dispatchEvent(new Event(navigator.onLine ? "online" : "offline"));
        // The last QueryClient may have unmounted and removed TanStack's event listener.
        onlineManager.setOnline(queryOnline);
      });
    },
  };
}
