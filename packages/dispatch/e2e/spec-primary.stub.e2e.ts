/** @stack stub
 *  The issue landing at both widths: Spec primary with the open asks in Needs you at a desktop
 *  width, and the review panel toggle the phone layout draws instead. Each reads only what the
 *  page draws, so each runs against a recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The phone row runs under
 *  `stub-phone`, which is the one project that takes the ` @phone-only` tag it carries. */
import { expect } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { needsYouCards } from "./editor";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "issue landing keeps Spec primary and puts open asks in Needs you",
    request: "GET /api/v1/issues/SPEC-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "issue landing keeps Spec primary and puts open asks in Needs you",
    request: "GET /api/v1/me/replies?issue=SPEC-1&state=unread",
  },
  {
    project: "stub-phone",
    row: "on a phone the issue's open asks come up behind the review panel toggle @phone @phone-only",
    request: "GET /api/v1/issues/SPEC-1/asks?state=all",
  },
  {
    project: "stub-phone",
    row: "on a phone the issue's open asks come up behind the review panel toggle @phone @phone-only",
    request: "GET /api/v1/issues/SPEC-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub-phone",
    row: "on a phone the issue's open asks come up behind the review panel toggle @phone @phone-only",
    request: "GET /api/v1/me/replies?issue=SPEC-1&state=unread",
  }
);

const session = {
  actor: { id: "e2e-spec-primary", kind: "session" as const },
  as: "agent" as const,
};

const test = stubbed(async () => {
  await createProject({ key: "SPEC", name: "Spec primary" });
  const issue = await createIssue({
    project: "SPEC",
    spec: "Primary document content.",
    title: "Keep the document central",
  });
  await createAsk(issue.key, { question: "Approve the document-first layout?" }, session);
  await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "Primary" },
      question: "Is this opening clear?",
    },
    session
  );
  return { issue: issue.key };
});

test.use({ abortsUnanswered });

test("issue landing keeps Spec primary and puts open asks in Needs you", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${scene.issue}`);

  await expect(page.getByRole("tab", { name: "Spec" })).toHaveAttribute("aria-selected", "true");

  await expect(
    needsYouCards(page).filter({ hasText: "Approve the document-first layout?" })
  ).toBeVisible();
  await expect(needsYouCards(page).filter({ hasText: "Is this opening clear?" })).toBeVisible();
});

test("on a phone the issue's open asks come up behind the review panel toggle @phone @phone-only", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}`);
  const toggle = page.getByRole("button", { name: "Open review panel (2 open asks)" });
  await expect(toggle).toBeVisible();
  await toggle.click();
  await expect(
    needsYouCards(page).filter({ hasText: "Approve the document-first layout?" })
  ).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(
    true
  );
});
