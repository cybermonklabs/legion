/** @stack real the server itself decides who gets the answer of an ended route, where the stubbed
 *  layer answers each request from a recording */
import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, test } from "./test";

test("an ended route answers a page's fetch and picture with 410, and a test's own request with its old handler", async ({
  page,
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

  const byPlaywright = await page.request.get(address);
  const byFetch = await fetch(new URL(address, baseUrl), { headers: await userHeaders() });
  expect([byPlaywright.status(), byFetch.status]).toEqual([200, 200]);
  expect((await byPlaywright.json()).lenses).toEqual([]);
});
