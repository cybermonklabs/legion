/** @stack stub
 *  The Conversation's geometry at three widths, and the compact review sheet a comment deep link
 *  leaves reachable. Both rows read what the page draws at a width - which controls are shown, how
 *  wide the Conversation is, which turn is current, and whether the sheet's toggle is hit-testable
 *  - and none of it is a claim about the server, so both run on the stubbed layer
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). */
import { expect } from "@playwright/test";

import { createComment, createIssue, createProject } from "./api";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request:
      "GET //127.0.0.1/api/v1/issues/CORE-1/asks?document=09e07721-7463-46ad-84b4-652ab5519de2&include_issue_open=1&state=all",
    row: "a comment deep link keeps the compact review-panel toggle hit-testable",
  },
  {
    project: "stub",
    request:
      "PUT //127.0.0.1/api/v1/me/issues/CORE-1/state body:e1af0a1110da8c4086e0b464cd1a92c577ebc4eb2d9ba82e02115af8469db725",
    row: "a comment deep link keeps the compact review-panel toggle hit-testable",
  },
  {
    project: "stub",
    request:
      "GET //127.0.0.1/api/v1/issues/CORE-1/asks?document=63e6bdab-c2a5-40e0-b6c9-e9f93a9edf2a&include_issue_open=1&state=all",
    row: "tablet keeps the Conversation readable and exposes the review sheet",
  }
);

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Review this tablet issue.",
    title: "Review at tablet width",
  });
  const comment = await createComment(issue.key, { body: "Open this review item." });
  return { comment: comment.id, issue: issue.key };
});

test.use({ abortsUnanswered });

test("tablet keeps the Conversation readable and exposes the review sheet", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 1024, width: 800 });
  await page.goto(`/issues/${scene.issue}/conversation`);

  await expect(page.getByRole("button", { name: "Open navigation" })).toBeVisible();
  await expect(page.getByRole("button", { name: /Open review panel/ })).toBeVisible();
  const conversationBounds = await page
    .getByRole("tabpanel", { name: "Conversation" })
    .boundingBox();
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
  await expect(page.getByRole("complementary", { name: "Review margin" })).toBeVisible();
});

// If this test fails because it is brittle, delete it.
test("a comment deep link keeps the compact review-panel toggle hit-testable", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 1024, width: 800 });
  await page.goto(`/issues/${scene.issue}/conversation`);
  await expect(page.getByRole("button", { name: /Open review panel/ })).toBeVisible();

  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto(`/issues/${scene.issue}/comments/${scene.comment}`);
  await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(
    page.locator(`li[data-turn="comment:${scene.comment}"][aria-current="true"]`)
  ).toBeVisible();
  const openToggle = page.getByRole("button", { name: /Open review panel/ });
  await expect(openToggle).toBeVisible();
  await openToggle.click();
  const toggle = page.getByRole("button", { name: /Close review panel/ });
  await expect(toggle).toBeVisible();
  await expect(page.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "true");
  const hitTest = () =>
    toggle.evaluate((button) => {
      const rect = button.getBoundingClientRect();
      const elementAtCenter = document.elementFromPoint(
        rect.x + rect.width / 2,
        rect.y + rect.height / 2
      );
      return (
        elementAtCenter !== null && (elementAtCenter === button || button.contains(elementAtCenter))
      );
    });
  await expect.poll(hitTest).toBe(true);
});
