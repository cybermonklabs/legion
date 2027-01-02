/** @stack real the Conversation outline's small controls: the Retry of a first read of the tree that
 *  failed keeps the focus while its read is out, says it is busy and unavailable, and asks once */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { nextFrames } from "./frames";
import { expect, type Route, test } from "./test";

const PROJECT = "SMALL";

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "The outline's small controls" });
});

async function comment(key: string, body: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a post: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

// SLOW(>=2s): one page load whose first read of the tree fails after its retries, and a held read.
test("tree-retry-busy: the Retry of a first read of the tree that failed keeps the focus while its read is out, says it is busy and unavailable, and asks once", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = (await createIssue({ project: PROJECT, title: "A tree read again" })).key;
  const post = await comment(key, "A store whose readers agree.");
  const tree = (url: URL) => url.pathname === `/api/v2/issues/${key}/tree`;
  const refuse = (route: Route) =>
    route.fulfill({ json: { code: "INTERNAL", error: "read unavailable" }, status: 500 });
  await page.route(tree, refuse);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const line = page.getByRole("alert").filter({ hasText: "The tree could not be read." });
  const retry = line.getByRole("button", { exact: true, name: "Retry" });
  await expect(retry, "the refused read draws no Retry").toBeVisible();
  await expect(retry, "the Retry says it is busy before it is pressed").not.toHaveAttribute(
    "aria-busy"
  );
  await expect(retry, "the Retry is unavailable before it is pressed").not.toHaveAttribute(
    "aria-disabled"
  );

  let asked = 0;
  const answer = Promise.withResolvers<void>();
  await page.unroute(tree, refuse);
  await page.route(tree, async (route) => {
    asked += 1;
    await answer.promise;
    await route.continue();
  });
  await retry.focus();
  await page.keyboard.press("Enter");
  await expect.poll(() => asked, { message: "Retry does not ask the read again" }).toBe(1);
  await expect(
    retry,
    "the Retry left the page or lost the focus while its read is out"
  ).toBeFocused();
  await expect(retry, "a Retry whose read is out does not say it is busy").toHaveAttribute(
    "aria-busy",
    "true"
  );
  await expect(retry, "a Retry whose read is out does not say it is unavailable").toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await page.keyboard.press("Enter");
  await nextFrames(page);
  expect(asked, "a second press of a held Retry asked the read again").toBe(1);
  await expect(retry, "a second press moved the focus off the held Retry").toBeFocused();

  answer.resolve();
  await expect(line, "the failed read's line stays once the read answered").toHaveCount(0);
  await expect(page.locator(`[data-tree-row="comment/${post}"]`)).toBeVisible();
});
