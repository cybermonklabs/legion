import { expect, type Page, test } from "@playwright/test";
import { expectedRoles, openPage, pointers, SCHEMES, seriousAxeFindings } from "./rows";

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "radio-rows", heading: "Radio rows", scheme, width });

const ship = (page: Page) =>
  page.getByRole("radio", { exact: true, name: "Ship it The checks have passed." });

const wait = (page: Page) =>
  page.getByRole("radio", { exact: true, name: "Wait a day The reader answers tomorrow." });

const status = (page: Page) => page.getByRole("status");

for (const scheme of SCHEMES) {
  test(`the radio rows page has no serious or critical axe finding in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });

  test(`a radio without a label of its own draws the circle of the others in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    const roles = await expectedRoles(page, scheme);
    const circle = (name: string) =>
      page.getByRole("radio", { name }).evaluate((node) => {
        const { height, width } = node.getBoundingClientRect();
        const { borderTopColor, borderTopLeftRadius, borderTopWidth } = getComputedStyle(node);
        return {
          border: borderTopColor,
          round: Number.parseFloat(borderTopLeftRadius) >= 8,
          size: `${width} by ${height}`,
          width: borderTopWidth,
        };
      });
    const drawn = { round: true, size: "16 by 16", width: "1px" };
    expect(await circle("Wait a day")).toEqual({ ...drawn, border: roles["primary"] });
    expect(await circle("Ship it")).toEqual({ ...drawn, border: roles["border-choice"] });
  });
}

test("a press anywhere on the caller's row chooses its radio, and one on the chosen row reaches the caller", async ({
  page,
}) => {
  await open(page, 1440);
  await expect(status(page)).toHaveText("Answer: wait. Reselected: 0. Sent: 0.");
  await page.getByText("The checks have passed.").click();
  await expect(ship(page)).toBeChecked();
  await expect(status(page)).toHaveText("Answer: ship. Reselected: 0. Sent: 0.");
  await page.getByText("The checks have passed.").click();
  await expect(status(page)).toHaveText("Answer: ship. Reselected: 1. Sent: 0.");
  await page.getByText("The reader answers tomorrow.").click();
  await expect(status(page)).toHaveText("Answer: wait. Reselected: 1. Sent: 0.");
});

test("a radio in the caller's row takes the focus with its ring, Space, the arrow keys and Enter", async ({
  page,
}) => {
  await open(page, 1440);
  await page.locator('[data-digit="1"]').focus();
  await expect(ship(page)).toBeFocused();
  await expect(ship(page)).not.toBeChecked();
  await page.keyboard.press("Space");
  await expect(ship(page)).toBeChecked();
  await expect(status(page)).toHaveText("Answer: ship. Reselected: 0. Sent: 0.");
  await page.keyboard.press("ArrowDown");
  await expect(wait(page)).toBeFocused();
  await expect(wait(page)).toBeChecked();
  await expect(status(page)).toHaveText("Answer: wait. Reselected: 0. Sent: 0.");
  await page.keyboard.press("ArrowUp");
  await expect(ship(page)).toBeFocused();
  await expect(ship(page)).toBeChecked();
  await expect(status(page)).toHaveText("Answer: ship. Reselected: 0. Sent: 0.");
  const { focus } = await expectedRoles(page, "light");
  const ring = await ship(page).evaluate((node) => {
    const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
    return [outlineWidth, outlineStyle, outlineColor, outlineOffset];
  });
  expect(ring).toEqual(["2px", "solid", focus ?? "", "2px"]);
  await page.keyboard.press("Enter");
  await expect(status(page)).toHaveText(/Answer: ship\. .* Sent: 1\./);
});

test("a held radio sends no form and calls no press, in the caller's row and beside its own label", async ({
  page,
}) => {
  await open(page, 1440);
  const untouched = "Answer: wait. Reselected: 0. Sent: 0.";
  const merge = page.getByRole("radio", { exact: true, name: "Merge it Two people agreed." });
  const again = page.getByRole("radio", { exact: true, name: "Ask again" });
  for (const words of ["Two people agreed.", "Nobody needs it now.", "Ask again"]) {
    await page.getByText(words).click({ force: true });
    await expect(status(page), `a press on "${words}"`).toHaveText(untouched);
  }
  for (const radio of [merge, again]) {
    await radio.focus();
    await expect(radio).toBeFocused();
    await expect(radio).toHaveAttribute("aria-disabled", "true");
    for (const key of ["Space", "Enter"]) {
      await page.keyboard.press(key);
      await expect(status(page), `${key} on a held radio`).toHaveText(untouched);
    }
  }
  await expect(merge).toBeChecked();
  await expect(again).not.toBeChecked();
  await ship(page).focus();
  await page.keyboard.press("Enter");
  await expect(status(page)).toHaveText("Answer: wait. Reselected: 0. Sent: 1.");
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [390, 1440]) {
    test(`a tap on the caller's row chooses its radio at ${width} px, and no floor of the app stretches the circle`, async ({
      page,
    }) => {
      await open(page, width);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      await page.addStyleTag({ content: "button { min-width: 44px; min-height: 44px; }" });
      const row = page.locator('[data-answer="ship"]');
      const box = await row.boundingBox();
      if (box === null) throw new Error("UNKNOWN: the row is not drawn");
      expect(box.height).toBeGreaterThanOrEqual(44);
      await page.touchscreen.tap(box.x + box.width - 4, box.y + box.height - 4);
      await expect(ship(page)).toBeChecked();
      for (const radio of [ship(page), page.getByRole("radio", { name: "Choose CORE-2" })]) {
        expect(await radio.boundingBox()).toMatchObject({ height: 16, width: 16 });
      }
    });
  }
});
