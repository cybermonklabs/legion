/** @stack real the server itself decides who gets the answer of an ended route, where the stubbed
 *  layer answers each request from a recording */
import { agentHeaders, baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, test } from "./test";

test("an ended route answers a page's fetch and picture with 410, and a test's own request with its old handler", async ({
  browser,
  page,
  playwright,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An issue with no lens" });
  const address = `/api/v1/lenses?on=dispatch://${issue.key}`;
  await page.goto("/");

  const fetched = await page.evaluate(async (ended) => {
    const response = await fetch(ended);
    const { code } = await response.json();
    return { code, status: response.status };
  }, address);
  expect(fetched).toEqual({ code: "API_V1_ENDED", status: 410 });

  const picture = page.waitForResponse((response) => response.url().endsWith(address));
  await page.evaluate((ended) => {
    new Image().src = ended;
  }, address);
  expect((await picture).status()).toBe(410);

  const signedIn = { baseURL: baseUrl, storageState: await page.context().storageState() };
  const ownContext = await browser.newContext(signedIn);
  const noBrowser = await playwright.request.newContext(signedIn);
  try {
    const byPage = await page.request.get(address);
    const url = new URL(address, baseUrl);
    expect({
      agent: (await fetch(url, { headers: agentHeaders() })).status,
      context: (await ownContext.request.get(address)).status(),
      noBrowser: (await noBrowser.get(address)).status(),
      page: byPage.status(),
      person: (await fetch(url, { headers: await userHeaders() })).status,
    }).toEqual({ agent: 200, context: 200, noBrowser: 200, page: 200, person: 200 });
    expect((await byPage.json()).lenses).toEqual([]);
  } finally {
    await Promise.all([ownContext.close(), noBrowser.dispose()]);
  }
});
