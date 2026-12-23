import type { Locator, Page } from "@playwright/test";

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

export async function viewAtRest(element: Locator): Promise<string> {
  return element.evaluate(async (start) => {
    const offsets = (): string => {
      const read = [`window ${window.scrollX},${window.scrollY}`];
      for (let node: Element | null = start; node !== null; node = node.parentElement) {
        read.push(`${node.tagName.toLowerCase()} ${node.scrollLeft},${node.scrollTop}`);
      }
      return read.join("; ");
    };
    for (;;) {
      const was = offsets();
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frame.resolve()));
      await frame.promise;
      if (offsets() === was) {
        return was;
      }
    }
  });
}

export async function mouseDrag(page: Page, source: Locator, target: Locator, yOffset?: number) {
  await boardAtRest(page);
  await source.evaluate((element) => element.scrollIntoView({ block: "center", inline: "center" }));
  await viewAtRest(source);
  await source.hover();
  // The hover above waited for the card to be visible and still, so its box is there.
  const sourceBox = await source.boundingBox();
  if (sourceBox === null) {
    throw new Error("drag source is not visible");
  }
  await page.mouse.down();
  await page.mouse.move(sourceBox.x + sourceBox.width / 2 + 10, sourceBox.y + sourceBox.height / 2);
  await target.evaluate((element) => element.scrollIntoView({ block: "center", inline: "center" }));
  // The offsets are read once the view has held still, and the release compares against them.
  const aimedAt = await viewAtRest(target);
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
  const releasedAt = await viewAtRest(target);
  if (releasedAt !== aimedAt) {
    throw new Error(
      `the view scrolled under the drop: aimed at ${aimedAt}, released at ${releasedAt}`
    );
  }
  await page.mouse.up();
  await clicksDelivered(page);
}
