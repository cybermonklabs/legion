/** A save of a comment edit never lands over a body its editor did not read, and keeps the id of
 *  each block it carries (dispatch://INFRA-7699, R5 (2)).
 *  @stack real both rows read back what the server decides: its refusal of a save whose If-Match
 *  names a revision the comment has left (409 PRECONDITION_FAILED) with the stored body kept, and
 *  the id each block of a saved body takes from the ids the save carries, which a reply that cites
 *  a block reads */
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  getComment,
  getCommentBlocks,
  replyToCommentBlock,
  userHeaders,
} from "./api";
import { answerTo, watchWritesUnder } from "./keyed-writes";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, test } from "./test";

const FIRST = "The plan as alice first wrote it.";
const OTHER = "The plan as alice changed it from another session.";
const EDIT = "The plan as the open editor would have it.";

// SLOW(>=2s): seeds an issue and a comment, opens the page, waits for a refused save and the read
test("newer body: a save over a comment another session changed since the editor read it is refused and leaves that body stored, which the editor shows read only with the edit beside it, refusing Save until Use my edit", async ({
  page,
  playwright,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment edited from two sessions" });
  const comment = await createComment(issue.key, { body: FIRST });
  const bodyPath = `/api/v2/comments/${comment.id}/body`;
  const writes = watchWritesUnder(page, [
    `/api/v1/comments/${comment.id}`,
    `/api/v2/comments/${comment.id}`,
  ]);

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
  const opening = answerTo(page, "GET", bodyPath);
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
  const saved = page.waitForResponse(
    (response) =>
      ["PATCH", "PUT"].includes(response.request().method()) &&
      new URL(response.url()).pathname.includes(`/comments/${comment.id}`)
  );
  const reread = answerTo(page, "GET", bodyPath);
  await save.click();
  const refusal = await saved;

  expect((await getComment(comment.id)).comment.body).toBe(OTHER);
  const read = await opening;
  const etag = read.headers().etag;
  expect(read.status()).toBe(200);
  expect({
    body: refusal.request().postDataJSON(),
    code: (await refusal.json()).code,
    ifMatch: refusal.request().headers()["if-match"],
    status: refusal.status(),
  }).toEqual({
    body: expect.objectContaining({ body: EDIT }),
    code: "PRECONDITION_FAILED",
    ifMatch: etag,
    status: 409,
  });
  expect(
    writes.map(({ method, path }) => ({ method, path })),
    "the page's save went to PUT of the comment's body alone"
  ).toEqual([{ method: "PUT", path: bodyPath }]);

  const newer = await reread;
  expect({ body: (await newer.json()).body, status: newer.status() }).toEqual({
    body: OTHER,
    status: 200,
  });
  await expect(field).toHaveValue(OTHER);
  await expect(field).not.toBeEditable();
  await expect(
    card.getByRole("status").filter({ hasText: "This comment changed since you wrote your edit." })
  ).toContainText(EDIT);
  const useEdit = card.getByRole("button", { name: "Use my edit" });
  await expect(useEdit).toBeVisible();
  await expect(card.getByRole("button", { name: "Discard my edit" })).toBeVisible();
  await expect(card.getByRole("button", { name: "Retry" })).toHaveCount(0);

  const reason = "Use your edit or discard it before you save.";
  await expect(save).toHaveAttribute("aria-disabled", "true");
  await expect(save).toHaveAccessibleDescription(reason);
  await save.click({ force: true });
  await field.press("Control+Enter");
  expect((await getComment(comment.id)).comment.body).toBe(OTHER);

  await useEdit.click();
  await expect(field).toHaveValue(EDIT);
  await expect(field).toBeEditable();
  const taken = answerTo(page, "PUT", bodyPath);
  await save.click();
  const landed = await taken;
  expect({
    ifMatch: landed.request().headers()["if-match"],
    status: landed.status(),
  }).toEqual({ ifMatch: newer.headers().etag, status: 200 });
  expect(newer.headers().etag).not.toBe(etag);
  await expect(field).toHaveCount(0);
  expect((await getComment(comment.id)).comment.body).toBe(EDIT);
  expect(
    writes.map(({ method, path }) => ({ method, path })),
    "a refused Save sent nothing"
  ).toEqual([
    { method: "PUT", path: bodyPath },
    { method: "PUT", path: bodyPath },
  ]);
});

// SLOW(>=2s): seeds an issue, a comment and a reply that cites a block of it, opens the page,
test("block link: a block the editor rewords keeps its id through the save, and a reply that cites it still names it", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A cited block reworded" });
  const body = "Alpha first.\n\nBeta second.\n\nGamma third.";
  const comment = await createComment(issue.key, { body });
  const reply = await replyToCommentBlock(
    issue.key,
    comment.id,
    "b2",
    { body: "Citing the second paragraph." },
    { actor: { id: "e2e-block-link", kind: "session" }, as: "agent" }
  );
  expect(reply.reply_block).toMatchObject({ block_id: "b2", text: "Beta second." });
  const bodyPath = `/api/v2/comments/${comment.id}/body`;

  await page.goto(`/issues/${issue.key}/conversation`);
  const card = page.locator(`[data-turn="comment:${comment.id}"]`);
  await card.getByRole("button", { name: "Expand thread" }).click();
  const opening = answerTo(page, "GET", bodyPath);
  await card.getByRole("button", { exact: true, name: "Edit" }).click();
  const read = await opening;
  expect(read.status()).toBe(200);
  const etag = read.headers().etag;
  const { blocks: readBlocks } = (await read.json()) as {
    blocks: { id: string; text: string }[];
  };
  expect(readBlocks.map(({ id, text }) => ({ id, text }))).toEqual([
    { id: "b1", text: "Alpha first." },
    { id: "b2", text: "Beta second." },
    { id: "b3", text: "Gamma third." },
  ]);
  const field = card.getByLabel("Edit comment");
  await expect(field).toHaveValue(body);
  const save = card.getByRole("button", { exact: true, name: "Save" });
  await expect(save).toBeVisible();

  await field.press("Control+Home");
  await field.press("ArrowDown");
  await field.press("ArrowDown");
  await field.pressSequentially("A new paragraph.");
  await field.press("Enter");
  await field.press("Enter");
  await expect(field).toHaveValue(
    "Alpha first.\n\nA new paragraph.\n\nBeta second.\n\nGamma third."
  );
  await field.press("End");
  await field.pressSequentially(" Then more.");
  const edited = "Alpha first.\n\nA new paragraph.\n\nBeta second. Then more.\n\nGamma third.";
  await expect(field).toHaveValue(edited);

  const saved = answerTo(page, "PUT", bodyPath);
  await save.click();
  const answer = await saved;
  expect(answer.status(), "the save is taken").toBe(200);
  await expect(field).toHaveCount(0);

  const thread = await getComment(comment.id);
  expect(thread.comment.body).toBe(edited);
  const cited = (thread.replies ?? []).find((posted) => posted.id === reply.id)?.reply_block;
  expect(cited).toMatchObject({
    block_id: "b2",
    node: `comment/${comment.id}#b2`,
    removed: false,
    text: "Beta second. Then more.",
  });
  const stored = await getCommentBlocks(comment.id);
  expect((stored.blocks ?? []).map(({ id, text }) => ({ id, text }))).toEqual([
    { id: "b1", text: "Alpha first." },
    { id: "b4", text: "A new paragraph." },
    { id: "b2", text: "Beta second. Then more." },
    { id: "b3", text: "Gamma third." },
  ]);
  const sent = answer.request();
  const sentBody = sent.postDataJSON() as {
    blocks?: { from: number; id: string }[];
    body: string;
  };
  expect({ body: sentBody.body, ifMatch: sent.headers()["if-match"] }).toEqual({
    body: edited,
    ifMatch: etag,
  });
  expect(sentBody.blocks).toContainEqual({ from: edited.indexOf("Beta second."), id: "b2" });
});
