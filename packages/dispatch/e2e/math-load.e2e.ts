/** @stack real A cold browser loads the real build and server without math, so the request log detects an
 *  eager renderer, stylesheet or font that recorded responses would never request. */
import { createComment, createIssue, createProject } from "./api";
import { openSpec } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

// A new browser context has no renderer or CSS cached by another test.
test("a no-math document and conversation load no math renderer, CSS or font", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Ordinary page",
    spec: "Only **ordinary** prose and `$code$`.\n",
  });
  await createComment(issue.key, { body: "It costs $110 a month and $20 more." });
  const alice = await asUser(browser, "alice");
  try {
    const requests: string[] = [];
    alice.on("request", (request) => requests.push(request.url()));
    const page = await alice.newPage();
    await openSpec(page, issue.key, "ordinary prose");
    await expect(page.locator("[data-math]")).toHaveCount(0);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByRole("list", { name: "Conversation turns" })).toContainText(
      "It costs $110 a month and $20 more."
    );
    await page.waitForLoadState("networkidle");
    expect(
      requests.filter((url) => /(?:math-katex|katex|KaTeX)[^/]*\.(?:js|css|woff2?|ttf)/i.test(url))
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});
