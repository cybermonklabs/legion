/** @stack stub
 *  An unsafe stored external link, drawn inert. The row reads only what the page makes of one
 *  stored body, so it runs against a recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). */
import { expect } from "@playwright/test";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { createIssue, createProject } from "./api";
import { gotoIssue, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { insertExternalLink } from "./seed";
import { stubbed } from "./stub/stub-test";

const unsafeUrl = "javascript:alert(document.domain)";

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Unsafe link" });
  await insertExternalLink(issue.key, unsafeUrl);
  return { issue: issue.key };
});

test("an unsafe stored external link is rendered as inert text", async ({ page, scene }) => {
  await gotoIssue(page, `/issues/${scene.issue}`);
  await openDetails(page);

  const links = detailsRow(page, PROPERTY_LABELS.external_links);
  const unsafeLink = links.getByText(unsafeUrl, { exact: true });
  await expect(unsafeLink).toBeVisible();
  await expect(unsafeLink).not.toHaveAttribute("href");
  await expect(
    links.getByText(`(${CONTROL_LABELS.external_link_unsafe})`, { exact: true })
  ).toBeVisible();
  await expect(links.getByRole("link"), "Details links the unsafe address").toHaveCount(0);
});
