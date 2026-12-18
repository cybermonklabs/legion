/** @stack stub
 *  The stubbed layer's own rows in the engines that are not Chromium: one issue page, answered by
 *  a recording, read in Desktop Safari (`stub-webkit`), Desktop Firefox (`stub-firefox`) and
 *  WebKit on an iPhone 13 (`stub-webkit-iphone`), each from the recording its Chromium twin made
 *  (`stub` or `stub-phone`, which run the same row). Each row reads only the spec the page draws
 *  from that recording and the engine the page runs in, so a recording can answer it
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). */
import { expect, type Page } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { stubbed } from "./stub/stub-test";

const test = stubbed(async () => {
  await createProject({ key: "ENG", name: "Engines" });
  const issue = await createIssue({
    project: "ENG",
    spec: "Read in each engine.",
    title: "One page in every engine",
  });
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

async function readIssuePage(page: Page, issue: string, browserName: string): Promise<void> {
  await page.goto(`/issues/${issue}`);
  await expect(page.getByText("Read in each engine.")).toBeVisible();
  expect(await engineOf(page), "the engine the page runs in").toBe(browserName);
}

test("the issue page a recording answers draws in Desktop Safari as in Chromium @webkit @pr", async ({
  browserName,
  page,
  scene,
}) => {
  await readIssuePage(page, scene.issue, browserName);
});

test("the issue page a recording answers draws in Desktop Firefox as in Chromium @firefox @pr", async ({
  browserName,
  page,
  scene,
}) => {
  await readIssuePage(page, scene.issue, browserName);
});

test("on a phone the issue page a recording answers draws in WebKit on an iPhone as in Chromium @phone @phone-only @pr", async ({
  browserName,
  page,
  scene,
}) => {
  await readIssuePage(page, scene.issue, browserName);
});
