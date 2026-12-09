/** Mouse drags and their unchanged-view checks. `board.e2e.ts` and
 *  `parent-status-choice.e2e.ts` drag whole cards with mouseDrag. `issues-list-move.e2e.ts`,
 *  `issues-list-hidden-order.e2e.ts` and `issues-list-events.e2e.ts` share dragRow, whose age grip
 *  leaves links alone. `board.e2e.ts` also waits on viewAtRest itself. */

import type { Locator, Page } from "@playwright/test";

import { nextFrames } from "./frames";

/**
 * Waits until no card is mid-flight. dnd-kit lands every reorder it did not animate itself - the
 * rollback and refetch after a rejected rank included - with a 200 ms transform transition, and a
 * card later in the DOM paints over the ones it crosses, so a press during that flight lifts
 * whichever card is passing the point rather than the one measured there.
 */
async function boardAtRest(page: Page): Promise<void> {
  await page.getByRole("region", { name: "Project board" }).evaluate(async (board) => {
    for (;;) {
      const running = board.getAnimations({ subtree: true });
      if (running.length === 0) {
        return;
      }
      await Promise.allSettled(running.map((animation) => animation.finished));
    }
  });
}

/**
 * Waits until a click reaches its target again. dnd-kit's pointer sensors stop every click at the
 * document (capture phase) from the lift until a 50 ms timer after the drop, and a busy main
 * thread runs that timer late, so a control clicked straight after a drop is silently ignored.
 * The probe is a node under `body` outside the React root: only that suppressor can stop it.
 */
async function clicksDelivered(page: Page): Promise<void> {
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

/**
 * Waits until `element`, every element around it and the window have held their scroll offsets
 * across two animation frames, and returns those offsets with the scroll owners' identities.
 * `sameViewAs` pins those owners to an earlier read, without pinning a replaceable row.
 * dnd-kit scrolls a scroller a step every 5 ms while the pointer or finger of a carried card is in
 * an edge zone of it, and stops once it leaves; a card in flight takes the snapping off the board's
 * scrollers (`IssueBoard.tsx`), so no fling and no snap follows that scrolling: one unchanged pair
 * of frames is the view at rest.
 */
export async function viewAtRest(element: Locator, sameViewAs?: string): Promise<string> {
  let owners = sameViewAs?.split("; ", 1)[0];
  let last: string | undefined;
  for (;;) {
    // A row can be replaced between frames. Resolve its Locator for each synchronous sample,
    // but never accept a detached row's shortened ancestry as the view.
    const sample = await element.evaluateAll((matches, expectedOwners) => {
      const ownerDocument = document as Document & {
        __dragScrollOwners?: {
          next: number;
          ids: WeakMap<Element, number>;
          nodes: Map<number, WeakRef<Element>>;
        };
      };
      let identities = ownerDocument.__dragScrollOwners;
      if (identities === undefined) {
        identities = {
          next: 0,
          ids: new WeakMap<Element, number>(),
          nodes: new Map<number, WeakRef<Element>>(),
        };
        ownerDocument.__dragScrollOwners = identities;
      }
      for (const [id, node] of identities.nodes) {
        const owner = node.deref();
        if (!owner?.isConnected || owner.ownerDocument !== document) identities.nodes.delete(id);
      }
      // Check the original boxes even while their row is absent, rather than waiting on a
      // replacement row in a replacement box and silently taking that box as the baseline.
      for (const match of expectedOwners?.matchAll(/#(\d+)/g) ?? []) {
        if (!identities.nodes.get(Number(match[1]))?.deref()?.isConnected) {
          throw new Error(`the view's scroll owner ${match[0]} disconnected`);
        }
      }
      if (matches.length > 1) throw new Error("the view's locator matched more than one element");
      const [start] = matches;
      if (!start?.isConnected || start.getRootNode() !== document) return null;
      const owners = [`document ${performance.timeOrigin}`];
      const offsets = [`window ${window.scrollX},${window.scrollY}`];
      for (let node: Element | null = start; node !== null; node = node.parentElement) {
        offsets.push(`${node.tagName.toLowerCase()} ${node.scrollLeft},${node.scrollTop}`);
        const style = getComputedStyle(node);
        if (
          node === document.scrollingElement ||
          node.scrollLeft !== 0 ||
          node.scrollTop !== 0 ||
          [style.overflowX, style.overflowY].some(
            (overflow) => overflow === "auto" || overflow === "scroll" || overflow === "hidden"
          )
        ) {
          let id = identities.ids.get(node);
          if (id === undefined) {
            id = identities.next++;
            identities.ids.set(node, id);
          }
          if (!identities.nodes.has(id)) identities.nodes.set(id, new WeakRef(node));
          owners.push(`${node.tagName.toLowerCase()}#${id}`);
        }
      }
      return { owners: owners.join(", "), offsets: offsets.join("; ") };
    }, owners);
    if (sample === null) {
      last = undefined;
    } else {
      // Row identity is transient; the connected boxes that own its view are not.
      if (owners !== undefined && sample.owners !== owners) {
        throw new Error(
          `the view's scroll owners changed or disconnected: was ${owners}, now ${sample.owners}`
        );
      }
      owners = sample.owners;
      const current = `${sample.owners}; ${sample.offsets}`;
      if (current === last) return current;
      last = current;
    }
    await nextFrames(element.page());
  }
}

/** Brings `element` to the middle of every scroller around it, and returns the view's offsets
 *  once it holds still there. */
export async function centerInView(element: Locator): Promise<string> {
  await element.evaluate((node) => node.scrollIntoView({ block: "center", inline: "center" }));
  return viewAtRest(element);
}

/**
 * Drags with the mouse from the middle of `source` to `target` (a card or a column), or to
 * `yOffset` below the target's top. While the pointer of a carried card is within a fifth of a
 * scroller's height or width of its edge, dnd-kit scrolls that scroller on for as long as the
 * pointer stays there (`defaultThreshold` and `getScrollDirectionAndSpeed`, @dnd-kit/core 6.3.1's
 * `dist/core.esm.js:827-874`; the board's `DndContext` leaves auto-scroll on). A drop aimed at a
 * target only scrolled into view sits at the window's edge, and the card lands wherever the page
 * has scrolled to by the release, which a loaded runner delivers late. So the source and then the
 * target are each brought to the middle of every scroller around them, out of every edge zone, or
 * to a scroller's end, from which it can scroll no further; and the button is released only with
 * the view where it was when the drop was aimed.
 */
export async function mouseDrag(page: Page, source: Locator, target: Locator, yOffset?: number) {
  await boardAtRest(page);
  await centerInView(source);
  // `hover` presses only once the card holds still and is the element under the pointer; a bare
  // `mouse.move` to a measured box would press on whatever is painted there.
  await source.hover();
  // The hover above waited for the card to be visible and still, so its box is there.
  const sourceBox = await source.boundingBox();
  if (sourceBox === null) {
    throw new Error("drag source is not visible");
  }
  await page.mouse.down();
  await page.mouse.move(sourceBox.x + sourceBox.width / 2 + 10, sourceBox.y + sourceBox.height / 2);
  // The offsets are read once the view has held still, and the release compares against them.
  const aimedAt = await centerInView(target);
  await boardAtRest(page);
  // The view and the cards are at rest, so the box read now is where the drop lands.
  const targetBox = await target.boundingBox();
  if (targetBox === null) {
    throw new Error("drag target is not visible");
  }
  await page.mouse.move(
    targetBox.x + targetBox.width / 2,
    yOffset === undefined ? targetBox.y + targetBox.height / 2 : targetBox.y + yOffset,
    { steps: 24 }
  );
  // Read once the view has held still again: any change from the aim is a real scroll.
  const releasedAt = await viewAtRest(target, aimedAt);
  if (releasedAt !== aimedAt) {
    throw new Error(
      `the view scrolled under the drop: aimed at ${aimedAt}, released at ${releasedAt}`
    );
  }
  await page.mouse.up();
  await clicksDelivered(page);
}

/** Each scroller around `element`, with its box and offsets, for a failed drag's diagnostic. */
function scrollersAround(element: Locator): Promise<string> {
  return element.evaluate((start) => {
    const read: string[] = [];
    for (let node: Element | null = start; node !== null; node = node.parentElement) {
      const style = getComputedStyle(node);
      const overflows = [style.overflowY, style.overflowX];
      if (!overflows.some((overflow) => overflow === "auto" || overflow === "scroll")) continue;
      const box = node.getBoundingClientRect();
      read.push(
        `${node.tagName.toLowerCase()} data-control=${node.getAttribute("data-control")} ` +
          `top ${box.top} bottom ${box.bottom} clientHeight ${node.clientHeight} ` +
          `scrollHeight ${node.scrollHeight} scrollTop ${node.scrollTop}`
      );
    }
    return read.join("; ");
  });
}

/**
 * Drags a table row by its age onto another row, as the Issues list's mouse sensor takes a
 * drag. The target is centred before the press. `whileHeld` runs once the pointer reaches the
 * target, before the release's unchanged-view check, so a row can deliver a held response there.
 * A changed view refuses the drop with the pointer and both scroller snapshots in its error.
 */
export async function dragRow(
  page: Page,
  source: Locator,
  target: Locator,
  whileHeld?: () => Promise<void>
): Promise<void> {
  const grip = source.locator("time[datetime]").last();
  await centerInView(target);
  await grip.hover();
  const aimedAt = await viewAtRest(target);
  const aimedScrollers = await scrollersAround(target);
  // Hover waited for the grip to be visible and still; the view above is at rest.
  const from = await grip.boundingBox();
  if (from === null) throw new Error("the dragged row's age is not drawn");
  // The view is at rest, so this is the target's place when the pointer aims at it.
  const to = await target.boundingBox();
  if (to === null) throw new Error("the row dragged onto is not drawn");
  const x = from.x + from.width / 2 + 10;
  const y = to.y + to.height / 2;
  await page.mouse.down();
  await page.mouse.move(x, from.y + from.height / 2);
  await page.mouse.move(x, y, { steps: 24 });
  if (whileHeld !== undefined) await whileHeld();
  const releasedAt = await viewAtRest(target, aimedAt);
  if (releasedAt !== aimedAt) {
    const releasedScrollers = await scrollersAround(target);
    throw new Error(
      `the view scrolled under the drop: the pointer moved to ${x},${y}; aimed at ${aimedAt}, ` +
        `released at ${releasedAt}; scrollers at the aim: ${aimedScrollers}; ` +
        `scrollers at the release: ${releasedScrollers}`
    );
  }
  await page.mouse.up();
}
