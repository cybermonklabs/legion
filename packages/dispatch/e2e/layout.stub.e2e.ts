/** @stack stub
 *  The Conversation's geometry at three widths, and the Details control a comment deep link
 *  leaves reachable. Both rows read what the page draws at a width - which controls are shown, how
 *  wide the Conversation is, which turn is current, and whether Details' control and its Close are
 *  hit-testable - and none of it is a claim about the server, so both run on the stubbed layer
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). */
import { expect, type Locator } from "@playwright/test";

import { detailsClose, detailsControl, marginShell } from "./issue-page";
import { expectView, viewPanel } from "./issue-views";
import { layoutFixture } from "./stub/fixtures/layout-fixture";

function hitTestable(control: Locator): Promise<boolean> {
  return control.evaluate((button) => {
    const rect = button.getBoundingClientRect();
    const elementAtCenter = document.elementFromPoint(
      rect.x + rect.width / 2,
      rect.y + rect.height / 2
    );
    return (
      elementAtCenter !== null && (elementAtCenter === button || button.contains(elementAtCenter))
    );
  });
}

const { scene, test } = layoutFixture({
  comment: {
    body: "Open this review item.",
    id: "00000000-0000-4000-8000-000000000002",
  },
  issue: {
    number: 1,
    spec: { id: "00000000-0000-4000-8000-000000000001", text: "Review this tablet issue." },
    title: "Review at tablet width",
  },
  project: { key: "CORE", name: "Core" },
});

test("tablet keeps the Conversation readable and exposes Details", async ({ page }) => {
  await page.setViewportSize({ height: 1024, width: 800 });
  await page.goto(`/issues/${scene.issue}/conversation`);

  await expect(page.getByRole("button", { name: "Open navigation" })).toBeVisible();
  await expect(detailsControl(page)).toBeVisible();
  const conversationBounds = await viewPanel(page, "Conversation").boundingBox();
  expect(conversationBounds?.width ?? 0).toBeGreaterThanOrEqual(400);

  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto(`/issues/${scene.issue}/comments/${scene.comment}`);
  await expect(
    page
      .getByRole("list", { name: "Conversation turns" })
      .locator(`li[data-turn="comment:${scene.comment}"][aria-current="true"]`)
  ).toBeVisible();

  await page.setViewportSize({ height: 1024, width: 1280 });
  await expect(page.getByRole("navigation", { name: "Navigation" })).toBeVisible();
  await expect(marginShell(page)).toBeVisible();
});

// If this test fails because it is brittle, delete it.
test("a comment deep link keeps the Details control hit-testable", async ({ page }) => {
  await page.setViewportSize({ height: 1024, width: 800 });
  await page.goto(`/issues/${scene.issue}/conversation`);
  await expect(detailsControl(page)).toBeVisible();

  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto(`/issues/${scene.issue}/comments/${scene.comment}`);
  await expectView(page, "Conversation");
  await expect(
    page.locator(`li[data-turn="comment:${scene.comment}"][aria-current="true"]`)
  ).toBeVisible();
  const control = detailsControl(page);
  await expect(control).toBeVisible();
  await expect.poll(() => hitTestable(control)).toBe(true);
  await control.click();
  await expect(marginShell(page)).toBeVisible();
  await expect.poll(() => hitTestable(detailsClose(page))).toBe(true);
});
