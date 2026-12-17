// The earlier-page precondition of a row that release-smoke.sh runs against an earlier build: the
// page of Dispatch B is that build's own, so it loads the entry chunk of the build directory
// RELEASE_SMOKE_EARLIER_WEB names, and it sends no Dispatch-Web-Capabilities header and opens no
// socket that names web_capabilities. release-smoke.sh runs it inside its two-process stack, with
// the stack's variables exported, before each row:
//   RELEASE_SMOKE_EARLIER_WEB=<build>/web bunx playwright test \
//     e2e/acceptance/release-smoke-precondition.spec.ts --workers=1
import { expect, test } from "@playwright/test";

import { baseUrl, devSignInPath } from "../api";
import { entryChunkOf, processPinCookie } from "../harness-processes";

test("the page of Dispatch B is the earlier build's, and sends no capability", async ({
  browser,
}) => {
  const earlierWeb = process.env.RELEASE_SMOKE_EARLIER_WEB ?? "";
  expect(earlierWeb, "RELEASE_SMOKE_EARLIER_WEB, the earlier build's web/").not.toBe("");
  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: "b" }]);
  const signedIn = await context.request.get(new URL(devSignInPath("alice"), baseUrl).href, {
    maxRedirects: 0,
  });
  expect(signedIn.status(), "the dev sign-in on Dispatch B").toBe(302);

  // Every request the page sends to the stack, with the headers Chromium sent it with.
  const sent: Promise<{ readonly url: string; readonly capability: string | undefined }>[] = [];
  context.on("request", (request) => {
    if (new URL(request.url()).origin !== new URL(baseUrl).origin) return;
    sent.push(
      request.allHeaders().then((headers) => ({
        capability: headers["dispatch-web-capabilities"],
        url: request.url(),
      }))
    );
  });
  const sockets: string[] = [];
  const page = await context.newPage();
  page.on("websocket", (socket) => sockets.push(socket.url()));
  const answered = page.waitForResponse((response) =>
    new URL(response.url()).pathname.startsWith("/api/")
  );
  await page.goto(new URL("/", baseUrl).href);
  await answered;
  const entry = await page
    .locator('head > script[type="module"][src^="/assets/"]')
    .getAttribute("src");
  const requests = await Promise.all(sent);
  await context.close();

  expect(entry, "the entry chunk the page of Dispatch B loads").toBe(entryChunkOf(earlierWeb));
  // An instrument that saw no API request has shown nothing about the header.
  expect(
    requests.filter(({ url }) => new URL(url).pathname.startsWith("/api/")).length,
    "the API requests the page sent"
  ).toBeGreaterThan(0);
  expect(
    requests.filter(({ capability }) => capability !== undefined).map(({ url }) => url),
    "the page's requests that carry Dispatch-Web-Capabilities"
  ).toEqual([]);
  expect(
    sockets.filter((url) => new URL(url).searchParams.has("web_capabilities")),
    "the page's sockets that name web_capabilities"
  ).toEqual([]);
});
