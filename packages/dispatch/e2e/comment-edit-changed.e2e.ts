/** The server refuses the editor's save with its revision check (409 `COMMENT_CHANGED`) over a body
 *  another session wrote through the API after the editor read the comment, and the row reads the
 *  server's stored body back after the refusal. */
import { baseUrl, createComment, createIssue, createProject, getComment, userHeaders } from "./api";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, test } from "./test";

// A save of a comment edit never lands over a body its editor did not read
// (dispatch://INFRA-7699, R5 (2)). The save carries the comment's revision the editor read
// (`base_revision`), and Dispatch refuses it once another save changed the comment since. The
// editor then reads the comment again and shows the newer body read only, with the edit kept
// beside it until the reader presses Use my edit or Discard my edit; nothing is saved meanwhile.

const FIRST = "The plan as alice first wrote it.";
const OTHER = "The plan as alice changed it from another session.";
const EDIT = "The plan as the open editor would have it.";

// SLOW(>=2s): seeds an issue and comment, opens the page, and waits for a refused save and its re-read.
test("a save over a comment another session changed since the editor read it shows the newer body with the edit beside it, and leaves the newer body saved", async ({
  page,
  playwright,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment edited from two sessions" });
  const comment = await createComment(issue.key, { body: FIRST });

  // Without its live socket the page does not learn of the other session's save below, so its
  // editor still holds the comment it read when Save goes out. The socket's address names the
  // page's build, so the row counts each socket the route took: a matcher that missed it would
  // leave the real socket up, and the page could take the newer body before Save.
  let intercepted = 0;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    intercepted += 1;
    return route.close({ code: 1011, reason: "test network drop" });
  });
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect
    .poll(() => intercepted, { message: "the live socket the route closed" })
    .toBeGreaterThan(0);
  const card = page.locator(`[data-turn="comment:${comment.id}"]`);
  await card.getByRole("button", { name: "Expand thread" }).click();
  // The editor reads the comment as it opens: its body with that body's revision, and the blocks
  // of the comment. Both answer before the other session's save below, so the editor holds the
  // first body's revision when Save goes out, and neither read can see the newer body first.
  const openingRead = (pathAndQuery: string) =>
    page.waitForResponse((response) => {
      const url = new URL(response.url());
      return (
        response.request().method() === "GET" && `${url.pathname}${url.search}` === pathAndQuery
      );
    });
  const openingReads = Promise.all([
    openingRead(`/api/v2/comments/${comment.id}?include=blocks`),
    openingRead(`/api/v1/comments/${comment.id}/blocks`),
  ]);
  await card.getByRole("button", { exact: true, name: "Edit" }).click();
  expect((await openingReads).map((response) => response.ok())).toEqual([true, true]);
  const field = card.getByLabel("Edit comment");
  await expect(field).toHaveValue(FIRST);

  // Alice writes through a separate API request context, not through the page.
  const otherSession = await playwright.request.newContext({
    baseURL: baseUrl,
    extraHTTPHeaders: await userHeaders("alice"),
  });
  try {
    const changed = await otherSession.patch(`/api/v1/comments/${comment.id}`, {
      data: { body: OTHER },
    });
    expect(changed.ok()).toBe(true);
  } finally {
    await otherSession.dispose();
  }

  await field.fill(EDIT);
  const saved = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      response.url().endsWith(`/api/v1/comments/${comment.id}`)
  );
  await card.getByRole("button", { name: "Save" }).click();
  const refusal = await saved;
  expect({ code: (await refusal.json()).code, status: refusal.status() }).toEqual({
    code: "COMMENT_CHANGED",
    status: 409,
  });

  await expect(field).toHaveValue(OTHER);
  await expect(field).not.toBeEditable();
  await expect(
    card.getByRole("status").filter({ hasText: "This comment changed since you wrote your edit." })
  ).toContainText(EDIT);
  await expect(card.getByRole("button", { name: "Use my edit" })).toBeVisible();
  await expect(card.getByRole("button", { name: "Discard my edit" })).toBeVisible();
  // No refusal of the save's own: a Retry would be refused the same way.
  await expect(card.getByRole("button", { name: "Retry" })).toHaveCount(0);
  expect((await getComment(comment.id)).comment.body).toBe(OTHER);
});
