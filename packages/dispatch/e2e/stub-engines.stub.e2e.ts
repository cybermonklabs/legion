/** @stack stub
 *  The stubbed layer's own row in the desktop engines that are not Chromium: one issue page,
 *  answered by a recording, read in Desktop Safari (`stub-webkit`) and Desktop Firefox
 *  (`stub-firefox`) from the recording `stub` made of the same row, and in Chromium by `stub`
 *  itself. It reads only the issue's title and tab the page draws from that recording and the
 *  engine the page runs in, so a recording can answer it (packages/dispatch/e2e/stub/README.md,
 *  "The stubbed layer"). The spec's own text is not among them: the page reads it over the
 *  document socket, which no recording answers. */
import { expect, type Page } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { stubbed } from "./stub/stub-test";

const title = "One page in every engine";

const test = stubbed(async () => {
  await createProject({ key: "ENG", name: "Engines" });
  const issue = await createIssue({ project: "ENG", spec: "Read in each engine.", title });
  return { issue: issue.key };
});

/** The engine the page runs in, as only that engine says it: Gecko alone gives `navigator.oscpu`,
 *  and WebKit names Apple as its vendor where Chromium names Google. A device sets the user agent
 *  string - `stub-phone`'s Chromium sends an iPhone's Safari one - so that string cannot say it. */
function engineOf(page: Page): Promise<string> {
  return page.evaluate(() => {
    if (typeof (navigator as Navigator & { oscpu?: unknown }).oscpu === "string") return "firefox";
    if (navigator.vendor === "Apple Computer, Inc.") return "webkit";
    if (navigator.vendor === "Google Inc.") return "chromium";
    return `none of the three, vendor ${JSON.stringify(navigator.vendor)}`;
  });
}

test("the issue page a recording answers draws in WebKit and Firefox as in Chromium @webkit @firefox @pr", async ({
  browserName,
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}`);
  await expect(page).toHaveTitle(`${scene.issue} · ${title} · Dispatch`);
  await expect(page.getByRole("tab", { name: "Spec" })).toHaveAttribute("aria-selected", "true");
  expect(await engineOf(page), "the engine the page runs in").toBe(browserName);
});
