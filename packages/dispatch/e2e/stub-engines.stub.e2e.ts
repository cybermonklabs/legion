/** @stack stub
 *  The stubbed layer's own rows in the engines that are not Chromium: one issue page, answered by
 *  a recording, read in Desktop Safari (`stub-webkit`), Desktop Firefox (`stub-firefox`) and
 *  WebKit on an iPhone 13 (`stub-webkit-iphone`), each from the recording that project made.
 *  All three rows are `@engine-only`, which no Chromium project runs, so their twin records them
 *  alone. Each row reads only the issue's title the page draws from its recording and the engine
 *  the page runs in, so a recording can answer it
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The spec's own text is not among
 *  them: the page reads it over the document socket, which no recording answers. */
import { expect, type Page, type TestInfo } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { stubProjects } from "./configurations";
import { engineOf } from "./stub/engine";
import { stubRecording } from "./stub/selection";
import { stubbed } from "./stub/stub-test";

const title = "One page in every engine";

const test = stubbed(async () => {
  await createProject({ key: "ENG", name: "Engines" });
  const issue = await createIssue({ project: "ENG", spec: "Read in each engine.", title });
  return { issue: issue.key };
});

/** Opens the issue, reads the title its recording gives it, and reads the engine against the one
 *  `stubProjects` names for the row's project (e2e/configurations.ts), not against the engine
 *  Playwright launched: a project set up with the wrong engine then fails here. */
async function readIssuePage(page: Page, issue: string, testInfo: TestInfo): Promise<void> {
  const recordedResponses = stubRecording()
    ? [
        page.waitForResponse((response) => {
          const url = new URL(response.url());
          return (
            response.request().method() === "GET" &&
            url.pathname === "/api/v1/me/replies" &&
            url.searchParams.get("issue") === issue &&
            url.searchParams.get("state") === "unread"
          );
        }),
        page.waitForResponse(
          (response) =>
            response.request().method() === "PUT" &&
            /^\/api\/v1\/me\/documents\/[^/]+\/read$/.test(new URL(response.url()).pathname)
        ),
      ]
    : [];
  const [, ...recorded] = await Promise.all([page.goto(`/issues/${issue}`), ...recordedResponses]);
  for (const response of recorded) {
    expect(response.ok(), response.url()).toBe(true);
    expect(await response.finished(), response.url()).toBeNull();
  }
  await expect(page).toHaveTitle(`${issue} · ${title} · Dispatch`);
  expect(await engineOf(page), "the engine the page runs in").toBe(
    stubProjects[testInfo.project.name]?.engine
  );
}

test("the issue page draws in Desktop Safari from the recording Desktop Safari made @webkit @engine-only", async ({
  page,
  scene,
}, testInfo) => {
  await readIssuePage(page, scene.issue, testInfo);
  await expect(page.getByRole("tab", { name: "Spec" })).toHaveAttribute("aria-selected", "true");
});

test("the issue page draws in Desktop Firefox from the recording Desktop Firefox made @firefox @engine-only", async ({
  page,
  scene,
}, testInfo) => {
  await readIssuePage(page, scene.issue, testInfo);
  await expect(page.getByRole("tab", { name: "Spec" })).toHaveAttribute("aria-selected", "true");
});

test("on a phone the issue page a recording answers draws in WebKit on an iPhone @engine-only", async ({
  page,
  scene,
}, testInfo) => {
  await readIssuePage(page, scene.issue, testInfo);
});
