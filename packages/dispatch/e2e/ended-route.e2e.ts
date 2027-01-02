/** @stack real the server itself decides who gets the answer of an ended route, where the stubbed
 *  layer answers each request from a recording */
import type { APIRequestContext } from "@playwright/test";

import { agentHeaders, baseUrl, dashboardOrigin, userHeaders } from "./api";
import { expect, test } from "./test";

const ended = "/api/v1/agents/not-a-uuid/interrupts";
const turn = { turn_id: "a-turn" };
const gone = { code: "API_V1_ENDED", status: 410 };

test("an ended route answers a page's fetch and form with 410, and a test's own request with its old handler", async ({
  browser,
  page,
  playwright,
}) => {
  await page.goto("/");

  const fetched = await page.evaluate(
    async ({ address, body }) => {
      const response = await fetch(address, {
        body,
        headers: { "Content-Type": "application/json" },
        method: "POST",
      });
      const { code } = await response.json();
      return { code, status: response.status };
    },
    { address: ended, body: JSON.stringify(turn) }
  );
  expect(fetched).toEqual(gone);

  const submitted = page.waitForResponse(
    (response) => response.url().endsWith(ended) && response.request().isNavigationRequest()
  );
  await page.evaluate((address) => {
    const form = document.createElement("form");
    form.action = address;
    form.method = "post";
    document.body.append(form);
    form.submit();
  }, ended);
  const answer = await submitted;
  expect({ code: (await answer.json()).code, status: answer.status() }).toEqual(gone);

  const signedIn = { baseURL: baseUrl, storageState: await page.context().storageState() };
  const ownContext = await browser.newContext(signedIn);
  const noBrowser = await playwright.request.newContext(signedIn);
  const byNode = async (headers: Record<string, string>) => {
    const response = await fetch(new URL(ended, baseUrl), {
      body: JSON.stringify(turn),
      headers: { ...headers, "Content-Type": "application/json" },
      method: "POST",
    });
    return { code: (await response.json()).code, status: response.status };
  };
  const byPlaywright = async (requests: APIRequestContext) => {
    const headers = { Origin: dashboardOrigin };
    const response = await requests.post(ended, { data: turn, headers });
    return { code: (await response.json()).code, status: response.status() };
  };
  const ofTheHandler = { code: "SESSION_ID_INPUT", status: 400 };
  try {
    expect({
      agent: await byNode(agentHeaders()),
      context: await byPlaywright(ownContext.request),
      noBrowser: await byPlaywright(noBrowser),
      page: await byPlaywright(page.request),
      person: await byNode(await userHeaders()),
    }).toEqual({
      agent: { code: "OAUTH_SCOPE_REQUIRED", status: 403 },
      context: ofTheHandler,
      noBrowser: ofTheHandler,
      page: ofTheHandler,
      person: ofTheHandler,
    });
  } finally {
    await Promise.all([ownContext.close(), noBrowser.dispose()]);
  }
});
