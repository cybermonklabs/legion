// What a browser row reads about the agent live view's held turns. A turn far from the reader
// stands in a light held form (`web/src/features/agent-view/held-turn.tsx`), its words as plain
// text with none of the parts, folds and test ids a row reads, and a reasoning part far from them
// in its held block (`reasoning-body.tsx`), which lays its words out only near the screen; near,
// each swaps to its full form and formats. A scroll of the page's own is no reader's, so the held
// turns it brings near swap at once, each moving `scrollTop` by what its held height missed.
import { expect, type Locator } from "./test";

/** Whether no turn within two screens of the thread `thread`'s screen, where turns come near the
 *  reader, is still held, and no body on its screen still waits for its formatting. */
export function settledNear(thread: Locator): Promise<boolean> {
  return thread.evaluate((scroller) => {
    const box = scroller.getBoundingClientRect();
    const within = (element: Element, screens: number) => {
      const { bottom, top } = element.getBoundingClientRect();
      return bottom > box.top - screens * box.height && top < box.bottom + screens * box.height;
    };
    return (
      ![...scroller.querySelectorAll("[data-turn-held]")].some((turn) => within(turn, 2)) &&
      ![...scroller.querySelectorAll("[data-markdown-pending]")].some((body) => within(body, 0))
    );
  });
}

/** Waits until the turns near the thread `thread`'s screen are drawn in full (`settledNear`): a
 *  row that acts before the swaps a scroll of its own started have ended reads their moves as its
 *  own act's. */
export async function expectSettledNear(thread: Locator): Promise<void> {
  await expect
    .poll(() => settledNear(thread), {
      message: "every turn near the thread's screen is drawn in full",
    })
    .toBe(true);
}

/** Brings the turn `row` near the reader and waits until it is drawn as a reader who reaches it
 *  sees it: in its full form, with no body still waiting for its formatting. `label` names the
 *  row, for the failure. */
export async function bringNear(row: Locator, label: string): Promise<void> {
  await row.evaluate((element) => element.scrollIntoView({ block: "start" }));
  await expect(row, `${label} is drawn in full near the reader`).not.toHaveAttribute(
    "data-turn-held"
  );
  await expect(row.locator("[data-markdown-pending]"), `${label}: its words format`).toHaveCount(0);
}
