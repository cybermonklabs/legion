/** @stack real the row it keeps is a phone gesture read in the iphone configuration, which no stub
 *  project repeats */
import { seedReference } from "./hover-preview";
import { expect, test } from "./test";
import { asUser } from "./users";

test("on a phone, tapping a reference follows it and never shows a card @phone @phone-only", async ({
  browser,
}) => {
  const { source, target } = await seedReference();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${source}/conversation`);
    const link = page
      .getByRole("list", { name: "Conversation turns" })
      .getByRole("link", { name: "Hover target" });
    await expect(link).toBeVisible();

    await test.step("mouse hover on the touch screen keeps the preview text below its heading", async () => {
      expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
      await link.hover();
      const card = page.getByRole("tooltip");
      const inside = card.getByRole("link");
      const title = inside.getByText("Hover target", { exact: true });
      const excerpt = inside.getByText(
        "The target's spec explains what hovering should reveal about it.",
        { exact: true }
      );
      await expect(title).toBeVisible();
      await expect(excerpt).toBeVisible();
      const titleBox = await title.boundingBox();
      const excerptBox = await excerpt.boundingBox();
      const cardBox = await card.boundingBox();
      if (titleBox === null || excerptBox === null || cardBox === null) {
        throw new Error("The issue conversation did not draw its preview heading and excerpt");
      }
      expect(excerptBox.y).toBeGreaterThanOrEqual(titleBox.y + titleBox.height);
      expect(excerptBox.width).toBeGreaterThan(cardBox.width * 0.75);
      await page.keyboard.press("Escape");
      await expect(card).toHaveCount(0);
    });

    await link.tap();
    await expect(page).toHaveURL(new RegExp(`/issues/${target}(/|$)`));
    await expect(page.getByRole("tooltip")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
