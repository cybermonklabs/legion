/** @stack stub
 *  An unsafe stored external link, drawn inert. The row reads only what the page makes of one
 *  stored body, so it runs against a recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). */
import { expect } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { openIssueDetails } from "./issue-details";
import { insertExternalLink } from "./seed";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "an unsafe stored external link is rendered as inert text",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "an unsafe stored external link is rendered as inert text",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  }
);

const unsafeUrl = "javascript:alert(document.domain)";

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Unsafe link" });
  await insertExternalLink(issue.key, unsafeUrl);
  return { issue: issue.key };
});

test.use({ abortsUnanswered });

test("an unsafe stored external link is rendered as inert text", async ({ page, scene }) => {
  await page.goto(`/issues/${scene.issue}`);
  await openIssueDetails(page);

  const unsafeLink = page.getByText(unsafeUrl);
  await expect(unsafeLink).toHaveAttribute(
    "title",
    `Unsafe external link, not opened: ${unsafeUrl}`
  );
  await expect(unsafeLink).not.toHaveAttribute("href");
});
