/** @stack real the Plan chart and reply target use the issue's saved plan, step and comment records. */
import { createComment } from "./api";
import { nextFrames } from "./frames";
import { presetChooser, presetMenuItem } from "./issue-page";
import { seedTimedPlan } from "./issue-page-plan-chart";
import { expect, test } from "./test";

// SLOW(>=2s): seed a plan, start a live reply, and scroll a chart label under its composer.
test("a Plan chart label never covers the issue reply composer", async ({ page }, info) => {
  const seeded = await seedTimedPlan();
  const parent = "A reply that stays open while its Plan is read.";
  await createComment(seeded.key, { body: parent });
  await page.setViewportSize({ width: 1180, height: 340 });
  await page.goto(`/issues/${seeded.key}/conversation?issue_page=new`);
  const row = page.locator("[data-node-row]").filter({ hasText: parent });
  await expect(row).toHaveCount(1);
  await row.focus();
  await expect(row).toBeFocused();
  await page.keyboard.press("r");
  const composer = page.getByTestId("issue-composer");
  const field = composer.getByRole("textbox", { name: "Comment", exact: true });
  const draft = "The plan should remain readable.\nThe writing box still takes my input.";
  await expect(field).toBeFocused();
  await field.fill(draft);
  await presetChooser(page).click();
  await presetMenuItem(page, "plan").click();
  await expect(field).toHaveValue(draft);
  const label = page.locator("[data-plan-chart] [data-plan-track-reason] > span").last();
  await expect(label).toBeVisible();
  await page.evaluate(() => window.scrollTo({ behavior: "instant", top: 0 }));
  await nextFrames(page);
  const initialLabel = await label.boundingBox();
  const initialField = await field.boundingBox();
  if (initialLabel === null || initialField === null) throw new Error("Plan label or reply box is missing");
  const distance = initialLabel.y + initialLabel.height / 2 - initialField.y - initialField.height / 2;
  console.log("PLAN_START", {
    field: initialField,
    label: initialLabel,
    scroll: await page.evaluate(() => ({ at: window.scrollY, max: document.documentElement.scrollHeight - innerHeight })),
  });
  expect(distance, "the label starts below the reply field's center").toBeGreaterThan(0);
  const before = await page.evaluate((distance) => {
    const start = window.scrollY;
    window.scrollBy({ behavior: "instant", top: distance });
    return start;
  }, distance);
  await nextFrames(page);
  expect(await page.evaluate(() => window.scrollY), "the Plan was scrolled under the sticky field").toBeGreaterThan(before);
  const paint = await label.evaluate((mark) => {
    const input = document.querySelector('[data-testid="issue-composer"] textarea');
    if (input === null) throw new Error("The reply box vanished after scrolling");
    const a = mark.getBoundingClientRect();
    const b = input.getBoundingClientRect();
    const left = Math.max(a.left, b.left);
    const right = Math.min(a.right, b.right);
    const top = Math.max(a.top, b.top);
    const bottom = Math.min(a.bottom, b.bottom);
    const x = (left + right) / 2;
    const y = (top + bottom) / 2;
    const stack = document.elementsFromPoint(x, y);
    return { width: right - left, height: bottom - top, x, y, label: stack.indexOf(mark), field: stack.indexOf(input) };
  });
  console.log("PLAN_OVERLAP", paint);
  await page.screenshot({ path: info.outputPath("plan-composer-overlap.png") });
  expect(paint.width, "the Plan label crosses the reply box horizontally").toBeGreaterThan(0);
  expect(paint.height, "the Plan label crosses the reply box vertically").toBeGreaterThan(0);
  expect(paint.label, "the actual chart label participates in hit testing").toBeGreaterThanOrEqual(0);
  expect(paint.field, "the actual reply field participates in hit testing").toBeGreaterThanOrEqual(0);
  expect(paint.field, "the reply box paints above the overlapping Plan label").toBeLessThan(paint.label);
  await page.mouse.click(paint.x, paint.y);
  await expect(field).toBeFocused();
  await expect(field).toHaveValue(draft);
});
