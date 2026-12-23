// What a browser row reads about the agent live view's held turns. A turn far from the reader
// stands in a light held form (`web/src/features/agent-view/held-turn.tsx`), its words as plain
// text with none of the parts, folds and test ids a row reads, and a reasoning part far from them
// in its held block (`reasoning-body.tsx`), which lays its words out only near the screen; near,
// each swaps to its full form and formats. A scroll of the page's own is no reader's, so the held
// turns it brings near swap at once, each moving `scrollTop` by what its held height missed.
import { expect, type Locator, type Page } from "./test";

declare global {
  interface Window {
    laidAhead?: number;
    laidBoxes?: WeakSet<Node>;
  }
}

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

/** Counts in `window.laidAhead`, from the page's first script on, each held box the thread lays
 *  out ahead of the reader, and keeps them in `window.laidBoxes`. */
export async function countLaidAhead(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const laid = new WeakSet<Node>();
    window.laidAhead = 0;
    window.laidBoxes = laid;
    new MutationObserver((records) => {
      for (const { target } of records) {
        if (laid.has(target)) continue;
        laid.add(target);
        window.laidAhead = (window.laidAhead ?? 0) + 1;
      }
    }).observe(document, { attributeFilter: ["data-held-layout"], subtree: true });
  });
}

/** Until every held box is laid out the thread grows, and a view at the live end follows it,
 *  which a fling read from the live end would count as its own. */
export async function expectLaidOutAhead(thread: Locator): Promise<void> {
  await expect
    .poll(
      () =>
        thread.evaluate((scroller) =>
          [...scroller.querySelectorAll("[data-turn-held]")].every(
            (box) => window.laidBoxes?.has(box) === true
          )
        ),
      { message: "every held turn is laid out ahead of the reader" }
    )
    .toBe(true);
}

/** The index of the frame the reader's scroll ended in, of frames read one a frame: WebKit
 *  animates a scroll and can draw one frame that moves it nothing before it moves on, so the
 *  scroll ends before two still frames, as the page ends it (`readers-scroll.ts`). */
export function scrollEnd(frames: readonly { scrollTop: number }[]): number {
  const still = (index: number) => frames[index]?.scrollTop === frames[index - 1]?.scrollTop;
  return frames.findIndex((_, index) => still(index + 1) && still(index + 2));
}

interface DeepRead {
  done: boolean;
  readonly frames: {
    held: boolean;
    line: boolean;
    pending: boolean;
    scrollTop: number;
    top: number;
  }[];
}

declare global {
  interface Window {
    deepRead?: DeepRead;
  }
}

/** Flings the reading line onto the first of `words` that stands `depth` px or more into the held
 *  turn `id`'s part `part`, and reads that word's top each frame from the scroll's end on. */
export async function flingOntoWords(
  page: Page,
  thread: Locator,
  { depth, id, part, words }: { depth: number; id: string; part: number; words: string[] }
): Promise<{ after: DeepRead["frames"]; delta: number; farthest: number }> {
  const delta = await thread.evaluate(
    (scroller, { depth, id, part, words }) => {
      const turnOf = () => scroller.querySelector<HTMLElement>(`[data-message-id="${id}"]`);
      const wordTop = (turn: Element | null, word: string): number => {
        if (turn === null) return Number.NaN;
        const walk = document.createTreeWalker(
          turn,
          NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT,
          (node) =>
            !(node instanceof Element)
              ? NodeFilter.FILTER_ACCEPT
              : node.hasAttribute("hidden")
                ? NodeFilter.FILTER_REJECT
                : NodeFilter.FILTER_SKIP
        );
        for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
          const found = node.textContent?.indexOf(word) ?? -1;
          if (found < 0) continue;
          const range = document.createRange();
          range.setStart(node, found);
          range.setEnd(node, found + word.length);
          return range.getBoundingClientRect().top;
        }
        return Number.NaN;
      };
      const box = scroller.getBoundingClientRect();
      const reading = box.top + box.height / 3;
      const held = turnOf();
      if (held === null || !held.hasAttribute("data-turn-held")) {
        throw new Error(`the turn ${id} is not held`);
      }
      const turnTop = held.getBoundingClientRect().top;
      const word = words.find((each) => wordTop(held, each) - turnTop >= depth);
      if (word === undefined) throw new Error(`no word stands ${depth} px into the turn ${id}`);
      const read: DeepRead = { done: false, frames: [] };
      window.deepRead = read;
      const first = scroller.scrollTop;
      let began: number | undefined;
      const sample = () => {
        const scrolled = scroller.scrollTop;
        // A view at the live end can still follow a growth there by a few pixels: the fling moves
        // the thread by more than its height.
        if (began === undefined && Math.abs(scrolled - first) > box.height) {
          began = performance.now();
        }
        if (began !== undefined) {
          const turn = turnOf();
          // Not a hit test, which lands on a held turn's own box while the browser skips its
          // contents as it comes on screen.
          const words = turn?.querySelector(`[data-turn-part="${part}"]`);
          const drawn = words?.getBoundingClientRect();
          read.frames.push({
            held: turn?.hasAttribute("data-turn-held") ?? false,
            line: drawn !== undefined && drawn.top <= reading && reading < drawn.bottom,
            pending: words?.querySelector("[data-markdown-pending]") != null,
            scrollTop: scrolled,
            top: wordTop(turn, word) - box.top,
          });
          if (performance.now() - began > 2_500) {
            read.done = true;
            return;
          }
        }
        requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
      return Math.round(wordTop(held, word) + 4 - reading);
    },
    { depth, id, part, words }
  );
  const box = await thread.boundingBox();
  if (box === null) throw new Error("the thread is not drawn");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, delta);
  await expect
    .poll(() => page.evaluate(() => window.deepRead?.done === true), { timeout: 15_000 })
    .toBe(true);
  const read = await page.evaluate(() => window.deepRead);
  if (read === undefined) throw new Error("the page records no fling");
  const after = read.frames.slice(scrollEnd(read.frames));
  const heldTop = after[0]?.top ?? Number.NaN;
  const farthest = Math.max(...after.map(({ top }) => Math.abs(top - heldTop)));
  console.log(
    `words at the line across the swap of ${id}: ${JSON.stringify({ delta, farthest, frames: after.map(({ held, pending, top }) => `${held ? "h" : pending ? "p" : "f"}${Math.round(top)}`).join(" ") })}`
  );
  return { after, delta, farthest };
}
