/** Tester probe for LINUX-3897 round 2 (scratch, never on a pull request's branch).
 *  @stack real a refused comment edit whose text differs from the comment only in whitespace at
 *  its start is offered beside the comment and saved as written. */
import { baseUrl, createComment, createIssue, createProject, getComment, userHeaders } from "./api";
import { answerTo } from "./keyed-writes";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, test } from "./test";

const FIRST = "The plan as alice first wrote it.";
const OTHER = "The plan as alice changed it from another session.";
const EDIT = `    ${OTHER}`;

// SLOW(>=2s): Tester probe. Seeds a comment, opens its edit, has another session save, saves the edit.
test("R1: a refused edit that differs from the comment only by its opening spaces is offered beside it, and Use my edit saves it as written", async ({
  page,
  playwright,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment edited from two sessions" });
  const comment = await createComment(issue.key, { body: FIRST });
  const bodyPath = `/api/v2/comments/${comment.id}/body`;
  let intercepted = 0;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    intercepted += 1;
    return route.close({ code: 1011, reason: "test network drop" });
  });
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect.poll(() => intercepted, { message: "the live socket the route closed" }).toBeGreaterThan(0);
  const card = page.locator(`[data-turn="comment:${comment.id}"]`);
  await card.getByRole("button", { name: "Expand thread" }).click();
  await card.getByRole("button", { exact: true, name: "Edit" }).click();
  const field = card.getByLabel("Edit comment");
  await expect(field).toHaveValue(FIRST);
  const save = card.getByRole("button", { exact: true, name: "Save" });
  await expect(save).toBeVisible();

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
  await expect(field).toHaveValue(EDIT);
  const refused = answerTo(page, "PUT", bodyPath);
  await save.click();
  const refusal = await refused;
  expect(refusal.status(), "the first save is refused").toBe(409);
  expect((await getComment(comment.id)).comment.body, "nothing landed").toBe(OTHER);

  // The comment reads the edit only trimmed, so the edit waits beside it rather than being taken
  // as landed.
  await expect(field).toHaveValue(OTHER);
  await expect(field).not.toBeEditable();
  await expect(
    card.getByRole("status").filter({ hasText: "This comment changed since you wrote your edit." })
  ).toBeVisible();
  await card.getByRole("button", { name: "Use my edit" }).click();
  await expect(field).toHaveValue(EDIT);
  const saved = answerTo(page, "PUT", bodyPath);
  await save.click();
  expect((await saved).status(), "the save after Use my edit").toBe(200);
  expect((await getComment(comment.id)).comment.body, "the stored body").toBe(EDIT);
});
