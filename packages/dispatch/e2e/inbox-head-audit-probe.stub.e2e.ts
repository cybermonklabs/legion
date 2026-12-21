import { expect } from "@playwright/test";
import { expectDesignAudits } from "./design-audits";
import { seedLayouts } from "./inbox-layout-widths";
import { stubbed } from "./stub/stub-test";

const test = stubbed(seedLayouts);
const selectors = process.env.PROBE_BUILD === "foundation"
  ? '[data-control="control-row"], [data-testid="inbox-pane-divider"]'
  : '[data-inbox-head], [data-testid="inbox-pane-divider"], [data-inbox-phone-bar]';

for (const width of [1440, 1024]) {
  test(`Inbox icon before and after reading its only reply at ${width}`, async ({ page, scene }) => {
    await page.setViewportSize({ width, height: 900 });
    const openAt = process.env.PROBE_BUILD === "foundation" && width === 1024 ? "/" : `/?item=${scene.asks[0]}`;
    const more = page.getByRole("button", { name: "More", exact: true }).and(page.locator('[data-control="more-menu"]'));
    const reply = page.locator(`[data-inbox-row=${JSON.stringify(scene.reply)}]`);
    const moreIcon = more.locator("svg");
    await page.goto(openAt);
    await expect(reply.locator('[aria-label="Unread"]')).toBeVisible();
    await expect(moreIcon).toBeVisible();
    console.log(`PROBE ${process.env.PROBE_BUILD} ${width} unread icon`, await moreIcon.boundingBox());
    await expectDesignAudits(page, selectors, `layout probe ${width} before reading reply`);
    const marked = page.waitForResponse((response) =>
      response.request().method() === "PUT" &&
      /^\/api\/v1\/me\/threads\/[^/]+\/read$/.test(new URL(response.url()).pathname)
    );
    await page.goto(`/?item=${scene.reply}`);
    await expect(page.getByText(/the clock test is green/).filter({ visible: true }).last()).toBeVisible();
    expect((await marked).ok()).toBe(true);
    await page.goto(openAt);
    await expect(reply).toBeVisible();
    await expect(reply.locator('[aria-label="Unread"]')).toHaveCount(0);
    await expect(moreIcon).toHaveCount(0);
    console.log(`PROBE ${process.env.PROBE_BUILD} ${width} after reading reply: no More SVG`);
  });
}
