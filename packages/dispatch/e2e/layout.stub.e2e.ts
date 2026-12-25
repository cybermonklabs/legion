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
    row: "a comment deep link keeps the compact review-panel toggle hit-testable",
    request: "GET /api/v1/issues/CORE-1/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "a comment deep link keeps the compact review-panel toggle hit-testable",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "a comment deep link keeps the compact review-panel toggle hit-testable",
    request: "PUT /api/v1/me/issues/CORE-1/state",
  },
  {
    project: "stub",
    row: "tablet keeps the Conversation readable and exposes the review sheet",
    request: "GET /api/v1/issues/CORE-1/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "tablet keeps the Conversation readable and exposes the review sheet",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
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
