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
    await link.tap();
    await expect(page).toHaveURL(new RegExp(`/issues/${target}(/|$)`));
    await expect(page.getByRole("tooltip")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
