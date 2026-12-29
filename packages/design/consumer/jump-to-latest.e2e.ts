import { expect, test } from "@playwright/test";
import { expectedRoles, openPage, SCHEMES, seriousAxeFindings } from "./rows";

for (const scheme of SCHEMES) {
  for (const width of [1440, 390]) {
    test(`Jump to latest floats over the end of its box and has no serious or critical axe finding at ${width} px in ${scheme}`, async ({
      page,
    }) => {
      await openPage(page, { hash: "jump-to-latest", heading: "Jump to latest", scheme, width });
      const jump = page.getByRole("button", { name: "Jump to latest · 3 new" });
      const at = await jump.evaluate((button) => {
        const box = button.getBoundingClientRect();
        const log = button.previousElementSibling?.getBoundingClientRect();
        if (log === undefined) throw new Error("no box stands under the button");
        return {
          centred: Math.abs(box.left + box.right - log.left - log.right) <= 2,
          height: Math.round(box.height),
          overTheEnd: box.bottom < log.bottom && box.top > log.top,
          pressable: button.contains(
            document.elementFromPoint(box.left + box.width / 2, box.top + 2)
          ),
        };
      });
      expect(at).toEqual({ centred: true, height: 44, overTheEnd: true, pressable: true });
      expect(await seriousAxeFindings(page)).toEqual([]);
    });
  }
}

for (const scheme of SCHEMES) {
  test(`Jump to latest is darker under the pointer in ${scheme}`, async ({ page }) => {
    await openPage(page, {
      hash: "jump-to-latest",
      heading: "Jump to latest",
      scheme,
      width: 1440,
    });
    const roles = await expectedRoles(page, scheme);
    const jump = page.getByRole("button", { name: "Jump to latest · 3 new" });
    await expect(jump).toHaveCSS("background-color", roles["primary"] ?? "no such role");
    await jump.hover();
    await expect(jump).toHaveCSS("background-color", roles["primary-hover"] ?? "no such role");
  });
}

test("Jump to latest pressed by keyboard goes to the end and leaves", async ({ page }) => {
  await openPage(page, {
    hash: "jump-to-latest",
    heading: "Jump to latest",
    scheme: "light",
    width: 1440,
  });
  const jump = page.getByRole("button", { name: "Jump to latest · 3 new" });
  await jump.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByText("Line 60 of the shared build log")).toBeInViewport();
  await expect(jump).toHaveCount(0);
});
