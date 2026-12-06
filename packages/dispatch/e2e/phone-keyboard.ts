/** A phone's on-screen keyboard, as the page sees it, for the rows that type on a phone: the
 *  Agents page's live view (`agent-view.e2e.ts`) and the Inbox's reading view
 *  (`inbox-phone.e2e.ts`). */
import type { Page } from "@playwright/test";

/** What a phone's keyboard, with its row of suggestions, takes of the screen, in px: the one
 *  height every row that raises it reads. */
export const PHONE_KEYBOARD = 336;

/** The page's one keyboard, as iOS Safari raises it, tied to focus as on the phone: up as a
 *  textarea takes focus, and down a task after none has one, as a real keyboard closes after the
 *  blur and never inside it. Only the visual viewport changes: it is `height` px tall, panned
 *  `offsetTop` px down the page, as Safari pans it to show a low box. A later call changes the
 *  keyboard the next focus raises. */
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
      // A focus that goes to a textarea raises the keyboard at once; any other focus change
      // closes it a task later, after the tap that made it has landed.
      document.addEventListener("focusin", (event) => {
        if (event.target instanceof HTMLTextAreaElement) follow();
        else setTimeout(follow);
      });
      document.addEventListener("focusout", () => setTimeout(follow));
    },
    { height, offsetTop }
  );
}
