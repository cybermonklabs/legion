import { expect, type Locator, type Page, test } from "@playwright/test";

async function open(page: Page, width: number, surface = "") {
  await page.setViewportSize({ width, height: 900 });
  await page.goto(`/${surface === "" ? "" : `?card=${surface}`}#card-header`);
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
const issueName =
  "CORE-1 Review the plan and validate its evidence before opening the pull request";
const actionResult = (page: Page) => page.getByTestId("card-action-result");

for (const width of [768, 1024, 1440]) {
  test(`at ${width} px the 44 px desktop head keeps its order and 28 px controls`, async ({
    page,
  }) => {
    const card = await open(page, width, "outside");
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
    expect(urgency.y + urgency.height / 2).toBeCloseTo(priority.y + priority.height / 2, 0);
    const kind = place(card, "kind");
    expect(line.right - right).toBeCloseTo(16, 0);
    const mark = await box(kind.locator("[data-kind-mark]"));
    expect(mark.y - line.y).toBeCloseTo(12, 0);
    await expect(kind.locator("[data-kind-mark]")).toBeVisible();
    const size = (locator: Locator) =>
      locator.evaluate((node) => Number.parseFloat(getComputedStyle(node).fontSize));
    expect(await size(kind)).toBeLessThanOrEqual(await size(place(card, "issue")));
  });
}

test("phone strip owns the issue and navigation; actions and attribution keep their port geometry", async ({
  page,
}) => {
  const card = await open(page, 390);
  const strip = card.getByRole("navigation", { name: "Inbox reading navigation" });
  const line = await box(card.locator("[data-card-head-line]"));
  const byline = await box(card.locator("[data-card-byline]"));
  for (const name of ["who", "time"]) {
    expect(
      (await box(place(card, name))).y,
      `${name} belongs below the phone head, not on either line`
    ).toBeGreaterThanOrEqual(line.bottom);
  }
  await expect(strip.getByRole("link", { name: issueName })).toHaveCount(1);
  await expect(card.getByRole("link", { name: issueName })).toHaveCount(1);
  await expect(strip.getByRole("button")).toHaveCount(3);
  await expect(strip.getByRole("button", { name: "More" })).toHaveCount(0);
  const stripBox = await box(strip);
  const body = await box(card.locator("[data-card-body-start]"));
  expect(stripBox.height).toBe(44);
  expect(line.height).toBe(36);
  expect(line.y - stripBox.bottom).toBe(1);
  expect(body.y - line.bottom, "reading body gap").toBe(8);
  expect(body.y - stripBox.y).toBeLessThanOrEqual(92);
  expect(byline.y - body.y).toBe(20);
  expect(byline.height).toBe(36);
  expect((await box(card.locator("[data-card-avatar]"))).width).toBe(20);
  expect((await box(card.getByTestId("card-question"))).y).toBeGreaterThanOrEqual(byline.bottom);
  for (const name of ["Snooze", "Dismiss", "More", "Pin"]) {
    const action = await box(place(card, "actions").getByRole("button", { name }));
    expect(action.y).toBe(line.y);
    expect(action.bottom).toBe(line.bottom);
    expect(action.right).toBeLessThanOrEqual(line.right);
  }
  await card.getByRole("button", { name: "Snooze" }).click();
  await expect(card.getByText("Snoozed until you clear it")).toBeVisible();
  expect((await box(card.locator("[data-card-byline]"))).y).toBe(byline.y);
});

test("the host chooses issue placement at 1024 px, not the package at 768 px", async ({ page }) => {
  const card = await open(page, 768);
  const strip = card.getByRole("navigation", { name: "Inbox reading navigation" });
  for (const width of [768, 1023]) {
    await page.setViewportSize({ width, height: 900 });
    await expect(strip.getByRole("link", { name: issueName })).toBeVisible();
    await expect(card.locator("header").getByRole("link")).toHaveCount(0);
  }
  await page.setViewportSize({ width: 1024, height: 900 });
  await expect(strip).toHaveCount(0);
  await expect(card.locator("header").getByRole("link", { name: issueName })).toBeVisible();
  const outside = await open(page, 390, "outside");
  await expect(outside.getByRole("navigation")).toHaveCount(0);
  await expect(outside.locator("header").getByRole("link", { name: issueName })).toBeVisible();
});

test("issue title only cuts at a whole word, with its full accessible and hover name", async ({
  page,
}) => {
  const card = await open(page, 390, "outside");
  const link = card.locator("header").getByRole("link", { name: issueName });
  const paintedTitle = link.locator("[data-card-issue-title]");
  await expect(link).toHaveAttribute("title", issueName);
  await expect(paintedTitle, "the painted title is a prefix of complete words").toHaveText(
    /^Review(?: [a-z]+)*…$/u
  );
  const cut = await paintedTitle.textContent();
  expect(
    issueName.startsWith(`CORE-1 ${cut?.slice(0, -1)} `),
    "the painted title is a prefix of complete words"
  ).toBe(true);
  const strip = (await open(page, 390)).getByRole("navigation");
  await expect(strip.getByRole("link", { name: issueName })).toHaveAttribute("title", issueName);
  await expect(strip.locator("[data-card-issue-title]")).toHaveText(/^Review(?: [a-z]+)*…$/u);
});

test("the issue glyph is beside the record word and the head reserves no extra status width", async ({
  page,
}) => {
  const card = await open(page, 1440);
  const status = place(card, "status");
  const glyph = status.getByRole("img", { name: "Todo" });
  const word = status.getByText("Answered", { exact: true });
  await expect(glyph).toBeVisible();
  await expect(word).toBeVisible();
  await expect(place(card, "issue").getByRole("img")).toHaveCount(0);
  const [room, mark, text] = await Promise.all([box(status), box(glyph), box(word)]);
  expect(text.x - mark.right).toBe(8);
  expect(room.width, "record status uses its content width").toBeCloseTo(
    mark.width + text.width + 8,
    0
  );
});

test("priority is pressable even on a closed card; urgency is the open card's named word", async ({
  page,
}) => {
  let card = await open(page, 1440);
  const priority = (target: Locator) =>
    target.getByRole("combobox", { name: /Priority of CORE-1/ });
  const picker = page.getByRole("listbox");
  await expect(place(card, "urgency").getByRole("img", { name: "Urgency: High" })).toBeVisible();
  await expect(priority(card).locator("[data-priority-chevron]")).toBeVisible();
  await priority(card).press("Enter");
  await picker.getByRole("option", { name: "P2", exact: true }).click();
  await expect(priority(card)).toHaveText(/P2/);
  card = await open(page, 1440, "closed");
  await expect(place(card, "urgency").getByRole("img")).toHaveCount(0);
  await expect(priority(card).locator("[data-priority-chevron]")).toHaveCount(0);
  await priority(card).press("Enter");
  await picker.getByRole("option", { name: "Unset" }).click();
  await expect(priority(card)).toHaveText(/No priority/);
});

test("the kind uses the port's glyph and word, including a card without an issue", async ({
  page,
}) => {
  const card = await open(page, 1440, "no-issue");
  const kind = place(card, "kind");
  await expect(kind.locator("[data-kind-mark]")).toHaveText("?");
  const glyph = await box(kind.locator("[data-kind-mark]"));
  const word = await box(kind.getByText("Question"));
  expect(word.x - glyph.right).toBe(8);
  expect(word.width).toBeGreaterThan(20);
  expect((await box(card.locator("[data-card-head-line]"))).right).toBeCloseTo(word.right + 16, 0);
});

test.describe("coarse pointer", () => {
  test.use({ hasTouch: true });
  test("the byline uses the 44 px touch floor", async ({ page }) => {
    const card = await open(page, 390);
    expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
    expect((await box(card.locator("[data-card-byline]"))).height, "coarse byline height").toBe(44);
    expect((await box(card.locator("[data-card-avatar]"))).height).toBe(20);
  });
});

for (const width of [1440, 1024, 390]) {
  test(`a status change moves no place or first action at ${width} px`, async ({ page }) => {
    const card = await open(page, width);
    const room = card.locator("[data-card-badge-room]");
    const issue =
      width === 390 ? card.getByRole("navigation").getByRole("link") : place(card, "issue");
    const locators = [
      issue,
      ...["urgency", "kind", "who", "time", "status", "actions"].map((name) => place(card, name)),
      room,
      card.getByRole("button", { name: "Snooze" }),
      card.getByTestId("card-question"),
    ];
    const before = await Promise.all(locators.map(box));
    expect((await box(card.locator("[data-card-byline]"))).height).toBe(width === 390 ? 36 : 28);
    for (const state of ["Saving…", "Saved", "Could not save", "Rewriting…", "Rewritten", ""]) {
      await page.getByRole("button", { name: "Next state" }).click();
      if (state !== "") await expect(room.getByText(state, { exact: true })).toBeVisible();
      await expect(place(card, "status")).toHaveText(width === 390 ? "" : "Answered");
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
  await expect(actionResult(page)).toHaveText("Opened page");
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
  await expect(actionResult(page)).toHaveText("Created request");
});
