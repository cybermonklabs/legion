/** @stack real Check adjacent people against the real picker and server hand-on. */
import { askNow, openSurface, seedProject, seedSurface } from "./ask-card";
import { expect, test } from "./test";

test.use({
  launchOptions: {
    args: ["--blink-settings=primaryPointerType=4,availablePointerTypes=6,primaryHoverType=2,availableHoverTypes=3"],
  },
});

for (const phone of [false, true]) {
  test(`the person picker keeps the native caret and each adjacent person's touch area${phone ? " @phone @phone-only" : ""}`, async ({ page, browserName }) => {
    test.skip(browserName !== "chromium", "Chromium drives the two physical-pointer profiles");
    await seedProject();
    const seeded = await seedSurface("reading pane");
    await page.setViewportSize({ height: 900, width: phone ? 390 : 1024 });
    const hand = await openSurface(page, "reading pane", seeded, phone ? "phone" : "desktop");
    await hand.card.getByRole("button", { name: "More actions" }).click();
    await page.getByRole("menuitem", { name: /^Hand this question to/ }).click();
    const panel = page.getByRole("dialog", { name: "Hand this question to" });
    const search = panel.getByRole("combobox");
    const alice = panel.locator('[data-ask-hand-on-person="alice"]');
    const bob = panel.locator('[data-ask-hand-on-person="bob"]');
    await expect(alice).toBeVisible();
    await expect(bob).toBeVisible();
    expect(await page.evaluate(() => [
      matchMedia("(any-pointer: coarse)").matches,
      matchMedia("(pointer: fine)").matches,
    ])).toEqual([true, !phone]);
    const cdp = await page.context().newCDPSession(page);
    const tap = async (x: number, y: number) => {
      await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] });
      await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    };
    for (const control of [search, alice, bob]) {
      const area = await control.evaluate((element) => {
        const box = element.getBoundingClientRect();
        const missed: number[][] = [];
        for (const x of [-21, 0, 21]) {
          for (const y of [-21, 0, 21]) {
            const hit = document.elementFromPoint(box.x + box.width / 2 + x, box.y + box.height / 2 + y);
            if (element.contains(hit) || hit?.closest("label")?.control === element) continue;
            missed.push([x, y]);
          }
        }
        return { missed, height: box.height };
      });
      expect(area.missed, `the 44px square for ${control}`).toEqual([]);
      expect(area.height).toBe(phone ? 36 : 28);
    }
    await search.fill("alice");
    const field = await search.boundingBox();
    if (!field) throw new Error("missing person search input");
    await tap(field.x + 12, field.y + field.height / 2);
    await expect(search).toBeFocused();
    await expect.poll(() => search.evaluate(el => (el as HTMLInputElement).selectionStart)).toBeLessThan(3);
    await search.clear();
    await expect(bob).toBeVisible();
    const choice = await bob.boundingBox();
    if (!choice) throw new Error("missing Bob's option");
    await tap(choice.x + choice.width / 2, choice.y + choice.height / 2 - 21);
    await expect(panel).toBeHidden();
    await expect.poll(async () => (await askNow(seeded.askId)).asked_of).toBe("bob");
    await cdp.detach();
  });
}
