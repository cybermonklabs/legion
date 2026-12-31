/** @stack real scratch: an open question with no replies in each place, its picture and the boxes of its parts */
import { openSurface, seedProject, seedSurface, type Surface } from "./ask-card";
import { test } from "./test";

const PLACES: readonly Surface[] = ["reading pane", "thread record", "decision block", "margin"];

for (const surface of PLACES) {
  test(`an open question with no replies, ${surface}: picture and boxes`, async ({ page }) => {
    test.setTimeout(120_000);
    await seedProject();
    const seeded = await seedSurface(surface);
    await page.setViewportSize({ height: 900, width: 1440 });
    const hand = await openSurface(page, surface, seeded, "desktop", { width: 1440 });
    await page.waitForTimeout(2000);
    const name = surface.replace(/ /g, "-");
    const file = test.info().outputPath(`${name}.png`);
    await hand.frame.screenshot({ path: file });
    await test.info().attach(name, { contentType: "image/png", path: file });
    const read = () =>
      hand.frame.evaluate((root) => {
        const frame = root.getBoundingClientRect();
        const box = (element: Element | null) => {
          if (element === null) return null;
          const rect = element.getBoundingClientRect();
          return [
            Math.round(rect.x - frame.x),
            Math.round(rect.y - frame.y),
            Math.round(rect.width),
            Math.round(rect.height),
          ];
        };
        const buttons = [...root.querySelectorAll("button")]
          .filter((button) => button.getBoundingClientRect().height > 0)
          .map((button) => [button.textContent?.trim().slice(0, 30) ?? "", box(button)]);
        return {
          answer: box(root.querySelector("textarea")),
          buttons,
          frame: [Math.round(frame.width), Math.round(frame.height)],
          lastOption: box([...root.querySelectorAll("[data-ask-option]")].at(-1) ?? null),
          option: box(root.querySelector("[data-ask-option]")),
          thread: box(root.querySelector("[data-ask-thread]")),
          threadBlock: box(root.querySelector("[data-ask-answer-thread]")),
        };
      });
    console.log(`EMPTYREPLIES ${JSON.stringify({ at: "drawn", surface, ...(await read()) })}`);
    const reply = hand.frame.getByRole("button", { name: /^(Reply|Write a reply)$/ }).first();
    if ((await reply.count()) > 0 && (await reply.isVisible())) {
      await reply.click();
      await page.waitForTimeout(500);
      const opened = test.info().outputPath(`${name}-reply.png`);
      await hand.frame.screenshot({ path: opened });
      await test.info().attach(`${name}-reply`, { contentType: "image/png", path: opened });
      console.log(`EMPTYREPLIES ${JSON.stringify({ at: "reply", surface, ...(await read()) })}`);
    }
  });
}
