/** @stack real uploads, then asserts the server re-resolved the reference; an edit after load must
 *  arrive live; a delete after load must arrive live */
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";

import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  editArtifact,
  editComment,
  getArtifactText,
  getIssue,
  latestVersion,
} from "./api";
import { blockId } from "./editor";
import { expect, type Locator, type Page, test } from "./test";

const PROBE = { intervals: [50, 50, 100, 200, 500] };

test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
});

async function openCard(page: Page, link: Locator): Promise<Locator> {
  await page.keyboard.press("Escape");
  await page.mouse.move(0, 0);
  await page.keyboard.press("Tab");
  await link.focus();
  const card = page.getByRole("tooltip");
  await expect(card).toBeVisible();
  return card;
}

test("the Plan view names a current block and a pinned version in one read", async ({ page }) => {
  const issue = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r1}\nThe first release ships on Friday.\n:::\n",
    title: "Plan with a historical requirement",
  });
  const spec = issue.primary_artifact_id;
  const id = "r1";
  const live = `dispatch://${issue.key}/spec#b-${id}`;
  const version = await latestVersion(spec);
  const pin = `${live}@v${version}`;
  await editArtifact(spec, { ops: [{ find: "Friday", op: "replace", with: "Monday" }] });
  await expect.poll(() => latestVersion(spec), PROBE).toBe(version + 1);
  await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: `:::plan_task{#ship serves="${live} ${pin}"}\nShip the release.\n:::\n`,
  });
  const names = page.waitForResponse((response) => {
    const url = new URL(response.url());
    const refs = url.searchParams.getAll("ref");
    return (
      url.pathname === "/api/v1/reference-targets" && refs.includes(live) && refs.includes(pin)
    );
  });
  await page.goto(`/issues/${issue.key}/plan`);
  const serves = page.getByTestId("plan-task-serves");
  await expect(
    serves.getByRole("link", { name: "The first release ships on Monday.", exact: true })
  ).toHaveAttribute("href", `/issues/${issue.key}/spec#b-${id}`);
  const pinned = serves.getByRole("link", {
    name: "The first release ships on Friday.",
    exact: true,
  });
  await expect(pinned).toBeVisible();
  expect((await names).ok()).toBeTruthy();
});

test("the Spec names a block without fetching the block's backlinks", async ({ page }) => {
  const target = await createIssue({
    project: "CORE",
    spec: "The staging run is required.\n",
    title: "Target specification",
  });
  const paragraph = await blockId(target.primary_artifact_id, "The staging run is required.");
  const ref = `dispatch://${target.key}/spec#b-${paragraph}`;
  const linking = await createIssue({
    project: "CORE",
    spec: `The release follows ${ref}.\n`,
    title: "Release specification",
  });
  const requested: (string | null)[] = [];
  page.on("request", (request) => {
    const outer = new URL(request.url());
    const members =
      outer.pathname === "/api/v2/reference-reads"
        ? outer.searchParams.getAll("read").map((read) => new URL(read, outer))
        : [outer];
    for (const member of members) {
      if (member.pathname === "/api/v1/references" && member.searchParams.get("to") === ref) {
        requested.push(member.searchParams.get("view"));
      }
    }
  });
  await page.goto(`/issues/${linking.key}/spec`);
  const citation = page.getByRole("link", { name: "The staging run is required." });
  await expect(citation).toHaveAttribute("data-dispatch-href", ref);
  expect(requested.length, "the browser must actually request this block").toBeGreaterThan(0);
  expect([...new Set(requested)]).toEqual(["node"]);
});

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
  await expect(old).toHaveAttribute(
    "href",
    `/issues/${issue.key}/artifacts/${slug}?v=${pinned}#b-${paragraph}`
  );
  await old.click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/${slug}?v=${pinned}#b-${paragraph}`);

  await editArtifact(specId, {
    ops: [{ block: paragraph, op: "delete" }],
    precondition: await documentBase(specId),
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

  const { markdown, token } = await getArtifactText(specId);
  const uploaded = markdown.replace(
    "The rollout waits on review.",
    "The rollout waits on the staging run."
  );
  expect(uploaded).not.toBe(markdown);
  expect(uploaded).toContain(cited);
  if (token === undefined) {
    throw new Error(`${spec.name} answers no document token`);
  }
  await createIssueArtifact(issue.key, {
    content: uploaded,
    name: spec.name,
    precondition: { document: token },
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(before + 1);

  await page.goto(`/issues/${issue.key}/conversation`);
  const link = page
    .getByRole("list", { name: "Conversation turns" })
    .getByRole("link", { name: cited });
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/spec#b-${citedId}`);
  expect(await blockId(specId, cited)).toBe(citedId);

  await link.click();
  await expect(page).toHaveURL(`/issues/${issue.key}/spec#b-${citedId}`);
  await expect(page.getByRole("textbox", { name: "Document editor" })).toContainText(cited);
});

test("a link to a block of a comment shows the block's new text once its author edits it, with no reload", async ({
  page,
}) => {
  const issue = await createIssue({ project: "CORE", title: "Comment block text" });
  const cited = await createComment(issue.key, { body: "Alpha first.\n\nBeta as first written." });
  await createComment(issue.key, {
    body: `The detail is in dispatch://${issue.key}/comment/${cited.id}#b-b2 today.`,
  });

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

test("a link to a block of a comment stops showing the block's text once its author deletes it, with no reload", async ({
  page,
}) => {
  const issue = await createIssue({ project: "CORE", title: "Deleted comment block" });
  const cited = await createComment(issue.key, { body: "Alpha first.\n\nBeta soon deleted." });
  await createComment(issue.key, {
    body: `The detail was in dispatch://${issue.key}/comment/${cited.id}#b-b2 today.`,
  });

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

// SLOW(>=2s): the second load is the claim - a freshly loaded page reads the same link the same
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
    precondition: await documentBase(specId),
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

  await page.reload();
  const fresh = page.getByRole("list", { name: "Conversation turns" });
  await expect(fresh.locator(":scope > li").filter({ hasText: "The detail was in" })).toContainText(
    `The detail was in ${written} today.`
  );
  await expect(fresh.getByRole("link", { exact: true, name: written })).toHaveCount(0);
  await expect(fresh.getByRole("link", { name: "Gamma soon deleted." })).toHaveCount(0);
});
