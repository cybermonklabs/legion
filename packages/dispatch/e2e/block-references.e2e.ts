/** @stack real uploads, then asserts the server re-resolved the reference; an edit after load must
 *  arrive live; a delete after load must arrive live */
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";

import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  editComment,
  getArtifactText,
  getIssue,
  latestVersion,
} from "./api";
import { blockId } from "./editor";
import { expect, type Locator, type Page, test } from "./test";

// Every row seeds through the real API and reads the real server: a block's id comes from
// `GET /api/v1/artifacts/<id>/blocks`, never from a guess. Its helpers live in this file, in
// `editor.ts` (`blockId`) and in `api.ts` (`getArtifactBlocks`, which `blockId` reads), so a run at
// the base, where none of this exists, copies those three files.
//
// What is left here is the rows whose claim is a write read back: a pinned link across two more
// versions, an upload that re-mints nothing, and the three that wait on a live event. What the
// **Referenced by** panel draws over one fixed answer is in `block-references.stub.e2e.ts`.

// `editArtifact` writes its version inside the request, so the version read below is true within
// a round trip: Playwright's default intervals, `[100, 250, 500, 1000]`, look again at 100, 350
// and 850 ms and then every second, and this ladder at 50, 100, 200 and 400 ms and then every
// half second.
const PROBE = { intervals: [50, 50, 100, 200, 500] };

// The project every row of this file seeds into. The reset and alice's sign-in are the `test`
// this file imports (e2e/test.ts), so what is left here is the seeding alone.
test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
});

/** Opens the hover card of `link` from the keyboard, which every project can do (the phone
 *  project has no hover), and answers the card. */
async function openCard(page: Page, link: Locator): Promise<Locator> {
  await page.keyboard.press("Escape");
  await page.mouse.move(0, 0);
  await page.keyboard.press("Tab");
  await link.focus();
  const card = page.getByRole("tooltip");
  await expect(card).toBeVisible();
  return card;
}

test("a pinned link keeps the text of the version it pins, says how the block stands since, and opens that version", async ({
  page,
}) => {
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro paragraph.\n\nP ships on Friday.\n",
    title: "Pinned block",
  });
  const specId = issue.primary_artifact_id;
  const paragraph = await blockId(specId, "P ships on Friday.");
  const pinned = await latestVersion(specId);
  const slug = ((await getIssue(issue.key)).artifacts ?? []).find(
    (artifact) => artifact.id === specId
  )?.slug;
  expect(slug).toBeDefined();
  const block = `dispatch://${issue.key}/spec#b-${paragraph}`;
  await createComment(issue.key, { body: `Now ${block} and then ${block}@v${pinned}.` });

  await editArtifact(specId, {
    ops: [{ find: "Friday", op: "replace", with: "Monday" }],
    summary: "Move the day",
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(pinned + 1);

  await page.goto(`/issues/${issue.key}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  await expect(turns.getByRole("link", { name: "P ships on Monday." })).toHaveAttribute(
    "href",
    `/issues/${issue.key}/spec#b-${paragraph}`
  );
  const old = turns.getByRole("link", { name: "P ships on Friday." });
  await expect(old).toBeVisible();
  const card = await openCard(page, old);
  await expect(card).toContainText(`Version ${pinned}`);
  await expect(card).toContainText(`Changed in version ${pinned + 1}`);
  await expect(card).toContainText("P ships on Friday.");
  await page.keyboard.press("Escape");
  await expect(old).toHaveAttribute("href", `/issues/${issue.key}/artifacts/${slug}?v=${pinned}`);
  await old.click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/${slug}?v=${pinned}`);

  await editArtifact(specId, {
    ops: [{ block: paragraph, op: "delete" }],
    summary: "Drop the day",
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(pinned + 2);
  await page.goto(`/issues/${issue.key}/conversation`);
  const removed = page
    .getByRole("list", { name: "Conversation turns" })
    .getByRole("link", { name: "P ships on Friday." });
  await expect(removed).toBeVisible();
  const removedCard = await openCard(page, removed);
  await expect(removedCard).toContainText(`Removed in version ${pinned + 2}`);
  await expect(removedCard).toContainText("P ships on Friday.");
});

test("a block reference a person made keeps resolving after an upload that leaves its block alone", async ({
  page,
}) => {
  const issue = await createIssue({
    project: "CORE",
    spec:
      "The retry policy is this issue's subject.\n\n" +
      "The retry cap holds at three attempts.\n\n" +
      "The rollout waits on review.\n",
    title: "Uploaded spec",
  });
  const specId = issue.primary_artifact_id;
  const cited = "The retry cap holds at three attempts.";
  const citedId = await blockId(specId, cited);
  const spec = ((await getIssue(issue.key)).artifacts ?? []).find(
    (artifact) => artifact.id === specId
  );
  if (spec === undefined) {
    throw new Error(`${issue.key} has no primary document`);
  }
  await createComment(issue.key, {
    body: `We cap it per dispatch://${issue.key}/spec#b-${citedId}.`,
  });
  const before = await latestVersion(specId);

  // A whole document posted under the document's own name is a new version of it through
  // `docs.ReplaceText`, the path `dispatch artifact` takes. This one holds the document's own
  // text with one other paragraph changed, so the cited paragraph is left exactly as it was.
  const { markdown, token } = await getArtifactText(specId);
  const uploaded = markdown.replace(
    "The rollout waits on review.",
    "The rollout waits on the staging run."
  );
  expect(uploaded).not.toBe(markdown);
  expect(uploaded).toContain(cited);
  // The upload replaces the whole document, so it names the token of the version it replaces: the token this same
  // read answered.
  if (token === undefined) {
    throw new Error(`${spec.name} answers no document token`);
  }
  await createIssueArtifact(issue.key, {
    content: uploaded,
    name: spec.name,
    precondition: { document: token },
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(before + 1);

  // The reference still names a block of the live document, so it reads that paragraph's text and
  // opens the document at it.
  await page.goto(`/issues/${issue.key}/conversation`);
  const link = page
    .getByRole("list", { name: "Conversation turns" })
    .getByRole("link", { name: cited });
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/spec#b-${citedId}`);
  // The id the comment names is still the id `GET /api/v1/artifacts/{id}/blocks` gives that
  // paragraph, not one the upload re-minted.
  expect(await blockId(specId, cited)).toBe(citedId);

  await link.click();
  await expect(page).toHaveURL(`/issues/${issue.key}/spec#b-${citedId}`);
  await expect(page.getByRole("textbox", { name: "Document editor" })).toContainText(cited);
});

// A link to a block of a comment reads the block's graph read, which is fetched again only by an
// event that can change it (`blockQuery`, staleTime Infinity). The comment's own edit is one: the
// open card shows the reworded paragraph with no reload. The link itself reads as the block's
// citation, its issue's key, its kind and the comment's author, which the edit leaves as it is.
test("a link to a block of a comment shows the block's new text once its author edits it, with no reload", async ({
  page,
}) => {
  const issue = await createIssue({ project: "CORE", title: "Comment block text" });
  const cited = await createComment(issue.key, { body: "Alpha first.\n\nBeta as first written." });
  await createComment(issue.key, {
    body: `The detail is in dispatch://${issue.key}/comment/${cited.id}#b-b2 today.`,
  });

  // The first events subscription resumes from the sign-in check's head, so once the live socket
  // opens, every write after this reaches the page. The card's refetch for such an event is held
  // to one per second (`MIN_REFETCH_INTERVAL_MS`): a page timer the page's own clock fires.
  const stream = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  await stream;
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const citation = `${issue.key} · block of a comment by alice`;
  const link = turns.getByRole("link", { name: citation });
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/comments/${cited.id}#b-b2`);
  const card = await openCard(page, link);
  await expect(card).toContainText("Comment · alice");
  await expect(card).toContainText("Beta as first written.");

  // The author rewords the cited paragraph; b1 stays, so the reworded paragraph keeps b2.
  await editComment(cited.id, { body: "Alpha first.\n\nBeta as reworded." });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(card).toContainText("Beta as reworded.", { timeout: 5_000 });
  await expect(card).not.toContainText("as first written");
  await expect(turns.getByRole("link", { name: citation })).toHaveAttribute(
    "href",
    `/issues/${issue.key}/comments/${cited.id}#b-b2`
  );
  await expect(turns).not.toContainText("as first written");
});

// The author's edit that deletes the cited paragraph is an edit too: the open card stops showing
// the paragraph's text without a reload, and the link reads as a freshly loaded page reads the
// same link: no text of a paragraph the comment no longer holds, and no citation of a block
// Dispatch answers is gone, but the words its writer wrote, with no link (R8).
test("a link to a block of a comment stops showing the block's text once its author deletes it, with no reload", async ({
  page,
}) => {
  const issue = await createIssue({ project: "CORE", title: "Deleted comment block" });
  const cited = await createComment(issue.key, { body: "Alpha first.\n\nBeta soon deleted." });
  await createComment(issue.key, {
    body: `The detail was in dispatch://${issue.key}/comment/${cited.id}#b-b2 today.`,
  });

  // The card's refetch for a live event is held to one per second (`MIN_REFETCH_INTERVAL_MS`):
  // a page timer the page's own clock fires.
  const stream = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  await stream;
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const citation = `${issue.key} · block of a comment by alice`;
  const link = turns.getByRole("link", { name: citation });
  const card = await openCard(page, link);
  await expect(card).toContainText("Beta soon deleted.");

  await editComment(cited.id, { body: "Alpha first." });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(card).not.toContainText("Beta soon deleted.", { timeout: 5_000 });
  await expect(turns.getByRole("link", { name: citation })).toHaveCount(0);
  await expect(turns).toContainText(`dispatch://${issue.key}/comment/${cited.id}#b-b2`);
});

// A link to a block of a document reads the same block read, which a version of the document
// fetches again: a document edit that deletes the cited block makes it answer 404, and the open
// card and the link stop showing the block's text without a reload, reading as a freshly loaded
// page reads the same link (no text of a block the document no longer holds). The reference then
// reads the address its author wrote, with no link: the reference rule, which replaces the link
// an earlier rule kept, says "A reference whose target Dispatch cannot resolve … reads as a named
// state rather than an error: the words the writer wrote, with no link." The hover card the
// reader opened before the delete is not the reference's own words: it heads with the route's
// short form, as it does for every target it has not read yet.
// SLOW(>=2s): the second load is the claim - a freshly loaded page reads the same link the same
// way - so this row pays two document loads.
test("a link to a block of a spec stops showing the block's text once a document edit deletes it, with no reload", async ({
  page,
}) => {
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro paragraph.\n\nGamma soon deleted.\n",
    title: "Deleted spec block",
  });
  const specId = issue.primary_artifact_id;
  const paragraph = await blockId(specId, "Gamma soon deleted.");
  const before = await latestVersion(specId);
  await createComment(issue.key, {
    body: `The detail was in dispatch://${issue.key}/spec#b-${paragraph} today.`,
  });

  // The card's refetch for a live event is held to one per second (`MIN_REFETCH_INTERVAL_MS`):
  // a page timer the page's own clock fires.
  const stream = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  await stream;
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const link = turns.getByRole("link", { name: "Gamma soon deleted." });
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/spec#b-${paragraph}`);
  const card = await openCard(page, link);
  await expect(card).toContainText("Gamma soon deleted.");

  await editArtifact(specId, {
    ops: [{ block: paragraph, op: "delete" }],
    summary: "Drop the paragraph",
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(before + 1);
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(card).not.toContainText("Gamma soon deleted.", { timeout: 5_000 });
  await expect(card).toHaveText(`${issue.key} spec block`);
  await expect(turns.getByRole("link", { name: "Gamma soon deleted." })).toHaveCount(0);
  const written = `dispatch://${issue.key}/spec#b-${paragraph}`;
  const turn = turns.locator(":scope > li").filter({ hasText: "The detail was in" });
  await expect(turn).toContainText(`The detail was in ${written} today.`);
  await expect(turns.getByRole("link", { exact: true, name: written })).toHaveCount(0);

  // A freshly loaded page reads the same reference the same way.
  await page.reload();
  const fresh = page.getByRole("list", { name: "Conversation turns" });
  await expect(fresh.locator(":scope > li").filter({ hasText: "The detail was in" })).toContainText(
    `The detail was in ${written} today.`
  );
  await expect(fresh.getByRole("link", { exact: true, name: written })).toHaveCount(0);
  await expect(fresh.getByRole("link", { name: "Gamma soon deleted." })).toHaveCount(0);
});
