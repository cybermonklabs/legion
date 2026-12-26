import { expect, type Locator, type Page } from "./test";

declare global {
  interface Window {
    laidAhead?: number;
    laidBoxes?: WeakSet<Node>;
  }
}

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

export async function expectSettledNear(thread: Locator): Promise<void> {
  await expect
    .poll(() => settledNear(thread), {
      message: "every turn near the thread's screen is drawn in full",
    })
    .toBe(true);
}

export async function bringNear(row: Locator, label: string): Promise<void> {
  await row.evaluate((element) => element.scrollIntoView({ block: "start" }));
  await expect(row, `${label} is drawn in full near the reader`).not.toHaveAttribute(
    "data-turn-held"
  );
  await expect(row.locator("[data-markdown-pending]"), `${label}: its words format`).toHaveCount(0);
}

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
        if (began === undefined && Math.abs(scrolled - first) > box.height) {
          began = performance.now();
        }
        if (began !== undefined) {
          const turn = turnOf();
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
