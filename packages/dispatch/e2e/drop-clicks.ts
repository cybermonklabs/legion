/** The wait a press straight after a dnd-kit drop rests on. `board-drag.ts` waits on it after a
 *  card's drop, and `agent-workspace.e2e.ts` after a row's drop in the Open agents sheet, so each
 *  takes this one body. */

import type { Page } from "@playwright/test";

/**
 * Waits until a click reaches its target again. dnd-kit's pointer sensors stop every click at the
 * document (capture phase) from the lift until a 50 ms timer after the drop, and a busy main
 * thread runs that timer late, so a control clicked straight after a drop is silently ignored.
 * The probe is a node under `body` outside the React root: only that suppressor can stop it.
 */
export async function clicksDelivered(page: Page): Promise<void> {
  await page.evaluate(async () => {
    const probe = document.body.appendChild(document.createElement("div"));
    let delivered = false;
    probe.addEventListener("click", () => {
      delivered = true;
    });
    try {
      for (;;) {
        delivered = false;
        probe.dispatchEvent(new MouseEvent("click"));
        if (delivered) {
          return;
        }
        const turn = Promise.withResolvers<void>();
        setTimeout(turn.resolve, 0);
        await turn.promise;
      }
    } finally {
      probe.remove();
    }
  });
}
