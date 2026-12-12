/** @stack stub
 *  An unsafe stored external link, drawn inert. The row reads only what the page makes of one
 *  stored link, which a builder answers in the issue's `external_links`, so it runs against typed
 *  answers from the builders in `e2e/stub/answers/` rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The API refuses such a link, so
 *  the row's state writes it with `e2e/seed.ts` (`states/external-links.ts`). */
import { expect } from "@playwright/test";

import { openIssueDetails } from "./issue-details";
import { type ExternalLinksScene, UNSAFE_URL } from "./stub/answers/states/external-links";
import { stubbed } from "./stub/stub-test";

const test = stubbed<ExternalLinksScene>();

test("an unsafe stored external link is rendered as inert text @pr", async ({ page, scene }) => {
  await page.goto(`/issues/${scene.issue}`);
  // The issue's links are a row of the header's Details.
  await openIssueDetails(page);

  const unsafeLink = page.getByText(UNSAFE_URL);
  // Text no click opens; its title holds the whole address and why it is no link
  // (dispatch://INFRA-5200, c-review F4).
  await expect(unsafeLink).toHaveAttribute(
    "title",
    `Unsafe external link, not opened: ${UNSAFE_URL}`
  );
  await expect(unsafeLink).not.toHaveAttribute("href");
});
