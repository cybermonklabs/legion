import { expect, test } from "@playwright/test";

import { baseUrl, devSignInPath } from "../api";
import { entryChunkOf, processPinCookie } from "../harness-processes";
import { sql } from "../psql";
import { schemaPairVerdict } from "../schema-admission";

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

test("the processes and page of Dispatch B have a readable schema pair", async () => {
  const result = await schemaPairVerdict(sql, {
    tagCommit: process.env.RELEASE_SMOKE_TAG_COMMIT ?? "",
    tagManifestPath: process.env.RELEASE_SMOKE_TAG_MANIFEST ?? "",
    earlierDir: process.env.RELEASE_SMOKE_EARLIER_DIR ?? "",
    tagInstance: process.env.RELEASE_SMOKE_TAG_INSTANCE ?? "",
    earlierInstance: process.env.RELEASE_SMOKE_EARLIER_INSTANCE ?? "",
    earlierManifestSha256: process.env.RELEASE_SMOKE_EARLIER_MANIFEST_SHA256 ?? "",
    pageManifestPath: process.env.RELEASE_SMOKE_EARLIER_PAGE_MANIFEST || undefined,
    pageManifestSha256: process.env.RELEASE_SMOKE_EARLIER_PAGE_MANIFEST_SHA256 || undefined,
  });
  test.info().annotations.push({ type: "schema-pair", description: JSON.stringify(result) });
  expect(result.verdict, result.reason).not.toBe("UNKNOWN");
});
