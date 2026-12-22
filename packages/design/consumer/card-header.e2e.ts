import { expect, type Locator, type Page, test } from "@playwright/test";

async function open(page: Page, width: number) {
  await page.setViewportSize({ width, height: 900 });
  await page.goto("/#card-header");
  const card = page.getByRole("article", { name: "Example ask" });
  await expect(card.locator("header"), "the consumer draws the package CardHeader").toBeVisible({
    timeout: 1500,
  });
  return card;
}

async function box(locator: Locator) {
  const rect = await locator.boundingBox();
  if (!rect) throw new Error(`No visible box for ${locator}`);
  return { ...rect, right: rect.x + rect.width, bottom: rect.y + rect.height };
}

const place = (card: Locator, name: string) => card.locator(`[data-place="${name}"]`);

for (const width of [768, 1024, 1440]) {
  test(`at ${width} px the 44 px desktop head keeps its order and 28 px controls`, async ({
    page,
  }) => {
    const card = await open(page, width);
    const line = await box(card.locator("[data-card-head-line]"));
    expect(line.height).toBe(44);
    let right = line.x;
    for (const name of ["issue", "urgency", "status", "actions", "kind"]) {
      const rect = await box(place(card, name));
      expect(rect.y).toBeGreaterThanOrEqual(line.y);
      expect(rect.bottom).toBeLessThanOrEqual(line.bottom);
      expect(rect.x, `${name} follows the preceding place`).toBeGreaterThanOrEqual(right);
      right = rect.right;
    }
    const buttons = card.locator("[data-place=actions] button");
    await expect(buttons).toHaveCount(2);
    for (const control of await buttons.all()) expect((await box(control)).height).toBe(28);
    expect((await box(place(card, "issue").getByRole("link"))).height).toBe(28);
    const priority = await box(place(card, "urgency").getByText("P1", { exact: true }));
    const urgency = await box(place(card, "urgency").getByText("High", { exact: true }));
    expect(priority.right).toBeLessThanOrEqual(urgency.x);
    expect(urgency.y).toBeCloseTo(priority.y, 0);
    const kind = place(card, "kind");
    expect(line.right - right).toBeLessThanOrEqual(1);
    expect((await box(kind)).y - line.y).toBeLessThanOrEqual(1);
    await expect(kind.locator("[data-kind-mark]")).toBeVisible();
    const size = (locator: Locator) =>
      locator.evaluate((node) => Number.parseFloat(getComputedStyle(node).fontSize));
    expect(await size(kind)).toBeLessThanOrEqual(await size(place(card, "issue")));
  });
}

test("phone strip and head take at most 92 px with 12 px to the body and no byline on the head", async ({
  page,
}) => {
  const card = await open(page, 390);
  const actions = await box(place(card, "actions"));
  const line = await box(card.locator("[data-card-head-line]"));
  const body = await box(card.locator("[data-card-byline]"));
  expect(actions.height).toBe(44);
  expect(line.height).toBe(36);
  expect(line.y).toBe(actions.bottom);
  expect(body.y - line.bottom).toBe(12);
  expect(body.y - actions.y).toBeLessThanOrEqual(92);
  expect((await box(card.getByTestId("card-question"))).y).toBeGreaterThanOrEqual(body.bottom);
  for (const name of ["who", "time"]) {
    const byline = await box(place(card, name));
    expect(
      byline.y,
      `${name} belongs below the phone head, not on either line`
    ).toBeGreaterThanOrEqual(line.bottom);
  }
});

for (const width of [1440, 1024, 390]) {
  test(`a status change moves no place or first action at ${width} px`, async ({ page }) => {
    const card = await open(page, width);
    const locators = [
      ...["issue", "urgency", "kind", "who", "time", "status", "actions"].map((name) =>
        place(card, name)
      ),
      card.getByRole("button", { name: "Snooze" }),
      card.getByTestId("card-question"),
    ];
    const before = await Promise.all(locators.map(box));
    for (const state of ["Saving…", "Saved", "Could not save", "Rewriting…", "Rewritten", "Open"]) {
      await page.getByRole("button", { name: "Next state" }).click();
      await expect(place(card, "status").getByText(state, { exact: true })).toBeVisible();
      const after = await Promise.all(locators.map(box));
      for (const [index, rect] of after.entries()) {
        const original = before[index];
        if (original === undefined) throw new Error(`Missing original box at index ${index}`);
        for (const edge of ["x", "y", "width", "height"] as const) {
          expect(
            Math.abs(rect[edge] - original[edge]),
            `${state}: ${locators[index]} ${edge}`
          ).toBeLessThanOrEqual(1);
        }
      }
    }
  });
}

test("a typed menu action opens by keyboard and selects the enabled item", async ({ page }) => {
  const card = await open(page, 1440);
  const more = card.getByRole("button", { name: "More" });
  await more.focus();
  await page.keyboard.press("Enter");
  const menu = page.getByRole("menu", { name: "More" });
  await expect(menu.getByRole("menuitem", { name: "Unavailable" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await menu.getByRole("menuitem", { name: "Open page" }).press("Enter");
  await expect(page.getByRole("status")).toHaveText("Opened page");
  await expect(menu).toBeHidden();
});

test("the empty state keeps its dashed frame, message, and one working action", async ({
  page,
}) => {
  await page.goto("/#card-header");
  const empty = page.getByRole("region", { name: "Results" });
  await expect(empty, "the consumer draws the package EmptyState").toBeVisible({ timeout: 1500 });
  await expect(empty).toHaveAttribute("data-testid", "empty-results");
  await expect(empty).toHaveAttribute("tabindex", "-1");
  await expect(empty).toHaveCSS("border-top-style", "dashed");
  await expect(empty).toHaveCSS("border-top-left-radius", "12px");
  await expect(empty).toHaveCSS("padding-inline-start", "16px");
  await expect(empty).toHaveCSS("padding-block-start", "24px");
  await expect(empty).toHaveCSS("text-align", "center");
  await expect(empty.getByText("No requests yet.")).toHaveAttribute(
    "elementtiming",
    "empty-results"
  );
  await expect(empty.getByRole("button")).toHaveCount(1);
  await empty.getByRole("button", { name: "Create request" }).click();
  await expect(page.getByRole("status")).toHaveText("Created request");
});
