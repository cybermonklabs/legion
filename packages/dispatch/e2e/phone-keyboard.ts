import type { Page } from "@playwright/test";

export const PHONE_KEYBOARD = 336;

export async function keyboardFollowsFocus(
  page: Page,
  height: number,
  offsetTop = 0
): Promise<void> {
  await page.evaluate(
    (keyboard) => {
      const viewport = window.visualViewport;
      if (viewport === null) throw new Error("no visualViewport");
      const held = window as unknown as { __keyboard?: { height: number; offsetTop: number } };
      const installed = held.__keyboard !== undefined;
      held.__keyboard = keyboard;
      if (installed) return;
      const follow = () => {
        const now = held.__keyboard;
        if (document.activeElement instanceof HTMLTextAreaElement && now !== undefined) {
          Object.defineProperty(viewport, "height", { configurable: true, get: () => now.height });
          Object.defineProperty(viewport, "offsetTop", {
            configurable: true,
            get: () => now.offsetTop,
          });
        } else {
          Reflect.deleteProperty(viewport, "height");
          Reflect.deleteProperty(viewport, "offsetTop");
        }
        viewport.dispatchEvent(new Event("resize"));
      };
      document.addEventListener("focusin", (event) => {
        if (event.target instanceof HTMLTextAreaElement) follow();
        else setTimeout(follow);
      });
      document.addEventListener("focusout", () => setTimeout(follow));
    },
    { height, offsetTop }
  );
}
