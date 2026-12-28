/** @stack real Read the Type picker in the served Inbox, including values with no matching rows. */
import { openField, seedEveryField } from "./inbox-view";
import { expect, test } from "./test";

test("the Inbox Type picker offers only questions, decisions, approvals and threads", async ({ page }) => {
  await seedEveryField();
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
  const types = await openField(page, "type");
  const options = types.getByRole("option");
  await expect(options.first()).toBeVisible();
  expect(await options.evaluateAll((nodes) => nodes.map((node) =>
    (node.getAttribute("aria-label") ?? node.textContent ?? "").split(",")[0]
  ))).toEqual(["Question", "Decision", "Approval", "Threads"]);
});
