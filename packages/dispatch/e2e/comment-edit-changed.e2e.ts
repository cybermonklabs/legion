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

// The editor reads the comment's body as it opens (GET /api/v2/comments/{id}/body), its blocks and
// their ids in the same snapshot, under an ETag of the comment's revision and a SHA-256 of the
// whole answer (its id, whether it is indexed, its body, and each block's id and span), and saves
// with PUT to the same route, holding the save to that ETag in If-Match and carrying the id of each
// block it followed through the edit. Dispatch refuses a save whose ETag the comment has left; the
// editor then reads the comment again and shows the newer body read only, with the edit kept beside
// it until the reader presses Use my edit or Discard my edit, and nothing is saved meanwhile.

const FIRST = "The plan as alice first wrote it.";
const OTHER = "The plan as alice changed it from another session.";
const EDIT = "The plan as the open editor would have it.";

// SLOW(>=2s): seeds an issue and a comment, opens the page, waits for a refused save and the read
// after it, then saves again.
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

  // Without its live socket the page does not learn of the other session's save below, so its
  // editor still holds the body it read when Save goes out. The socket's address names the page's
  // build, so the row counts each socket the route took: a matcher that missed it would leave the
  // real socket up, and the page could take the newer body before Save.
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
  // The editor's read as it opens, read back below once the stored body is: Save waits while it
  // is out (its label reads "Reading the comment…" meanwhile), so a Save named Save is the read in.
  const opening = answerTo(page, "GET", bodyPath);
  await card.getByRole("button", { exact: true, name: "Edit" }).click();
  const field = card.getByLabel("Edit comment");
  await expect(field).toHaveValue(FIRST);
  const save = card.getByRole("button", { exact: true, name: "Save" });
  await expect(save).toBeVisible();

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
  // The page's save, by whichever route of the comment it goes, and the read the editor makes
  // after a refusal.
  const saved = page.waitForResponse(
    (response) =>
      ["PATCH", "PUT"].includes(response.request().method()) &&
      new URL(response.url()).pathname.includes(`/comments/${comment.id}`)
  );
  const reread = answerTo(page, "GET", bodyPath);
  await save.click();
  const refusal = await saved;

  // The stored body is the other session's: the save did not land over it.
  expect((await getComment(comment.id)).comment.body).toBe(OTHER);
  // The save went to the body's route alone, held to the ETag of the body the editor read (the
  // comment's revision, then a SHA-256 of the whole answer), and Dispatch refused it because the
  // comment has left that body.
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

  // The editor read the comment again, and shows the newer body read only, with the edit beside it.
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
  // No refusal of the save's own: a Retry would be refused the same way.
  await expect(card.getByRole("button", { name: "Retry" })).toHaveCount(0);

  // Save is refused until the reader uses the edit or discards it, and says why. Playwright waits
  // for an `aria-disabled` button to be pressable, so the press is forced: the press is the claim.
  const reason = "Use your edit or discard it before you save.";
  await expect(save).toHaveAttribute("aria-disabled", "true");
  await expect(save).toHaveAccessibleDescription(reason);
  await save.click({ force: true });
  await field.press("Control+Enter");
  // Neither the forced press nor Ctrl+Enter may send while the edit waits, and a save that never
  // goes out marks nothing to wait on. A save would leave in the task of the gesture that made it,
  // before the save Use my edit allows below: the writes read after that save's answer (at the
  // foot of this row) hold one save between the refused one and it, if either press sent one.
  expect((await getComment(comment.id)).comment.body).toBe(OTHER);

  // Use my edit lifts the refusal: the edit is back in the field, and Save is a new save held to
  // the ETag of the read that found the newer body, which Dispatch takes.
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
  // The refused save and the one Use my edit allowed, and nothing between them: the presses Save
  // refused sent nothing.
  expect(
    writes.map(({ method, path }) => ({ method, path })),
    "a refused Save sent nothing"
  ).toEqual([
    { method: "PUT", path: bodyPath },
    { method: "PUT", path: bodyPath },
  ]);
});

// SLOW(>=2s): seeds an issue, a comment and a reply that cites a block of it, opens the page,
// types into the editor key by key, and saves.
test("block link: a block the editor rewords keeps its id through the save, and a reply that cites it still names it", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A cited block reworded" });
  const body = "Alpha first.\n\nBeta second.\n\nGamma third.";
  const comment = await createComment(issue.key, { body });
  // The link: a reply that cites the comment's second block by its id. An agent writes it, so
  // the thread's one Edit is the comment's own.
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
  // The editor's read as it opens holds the ids it follows through the edit, and the ETag the save
  // is held to.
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

  // A paragraph typed in above the cited one, then the cited one reworded. Dispatch, matching a
  // body's blocks by their text alone, gives a reworded block the id of a block that stood between
  // the same unchanged neighbours, in order, so with no carried ids the new paragraph would take
  // b2 and the reworded one a new id: only the ids the save carries keep b2 on the reworded block.
  // The caret goes to the start of the cited paragraph, the field's third line.
  await field.press("Control+Home");
  await field.press("ArrowDown");
  await field.press("ArrowDown");
  await field.pressSequentially("A new paragraph.");
  await field.press("Enter");
  await field.press("Enter");
  await expect(field).toHaveValue(
    "Alpha first.\n\nA new paragraph.\n\nBeta second.\n\nGamma third."
  );
  // The caret is at the start of the cited paragraph still, and goes to its end.
  await field.press("End");
  await field.pressSequentially(" Then more.");
  const edited = "Alpha first.\n\nA new paragraph.\n\nBeta second. Then more.\n\nGamma third.";
  await expect(field).toHaveValue(edited);

  const saved = answerTo(page, "PUT", bodyPath);
  await save.click();
  const answer = await saved;
  expect(answer.status(), "the save is taken").toBe(200);
  await expect(field).toHaveCount(0);

  // The link still names b2, and b2 is the reworded block; the paragraph typed above it is a block
  // of its own.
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
  // The save carried b2 where the reworded block starts, held to the ETag of the read it came from.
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
