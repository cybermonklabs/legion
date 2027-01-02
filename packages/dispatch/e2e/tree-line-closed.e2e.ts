/** @stack real On a phone, another person closes an issue while two lines of its conversation are
 *  not saved. Both lines keep their words on the page. The closed issue takes the post, which is
 *  saved once, and stands once on the page also while its answer is on the way. It refuses the
 *  question, which waits under a quiet note and is sent once after the issue is reopened, also with
 *  the issue open in two tabs and a server that answers late: the second tab sends nothing while the
 *  first has no answer. */

import {
  baseUrl,
  createIssue,
  createProject,
  listComments,
  listIssueAsks,
  patchIssue,
  userHeaders,
} from "./api";
import { type BrowserContext, expect, type Page, test } from "./test";

const POST = "The log keeps each write in the place it was written.";
const NOTE = "The mirror reads from the same log.";
const QUESTION = "Which photo comes first?";
const LATE_MS = 1_500;
const WAITS = "Not saved: this issue is closed. It is sent when the issue is reopened.";

test.use({
  conversation: "rule",
  hasTouch: true,
  isMobile: true,
  viewport: { height: 844, width: 390 },
});

async function holdWrites(page: Page): Promise<() => void> {
  let isHeld = true;
  await page.route(/\/api\/v2\/issues\/[^/]+\/(comments|asks)$/, (route) =>
    isHeld && route.request().method() === "POST" ? route.abort() : route.fallback()
  );
  return () => {
    isHeld = false;
  };
}

async function holdPostAnswer(context: BrowserContext): Promise<() => void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  await context.route(/\/api\/v2\/issues\/[^/]+\/comments$/, async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    const response = await route.fetch();
    await promise;
    await route.fulfill({ response });
  });
  return resolve;
}

async function noteByBob(key: string): Promise<void> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body: NOTE, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("bob")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `bob's note: ${await response.clone().text()}`).toBe(true);
}

async function answerLate(context: BrowserContext): Promise<readonly string[]> {
  const asked: string[] = [];
  await context.route(/\/api\/v2\/issues\/[^/]+\/asks$/, async (route) => {
    if (route.request().method() === "POST") {
      asked.push(route.request().headers()["idempotency-key"] ?? "");
      await new Promise((resolve) => setTimeout(resolve, LATE_MS));
    }
    await route.fallback();
  });
  return asked;
}

const isShownClosed = (page: Page) =>
  expect(page.getByRole("button", { name: "Status Done" })).toBeVisible();

// SLOW(>=2s): one issue that is closed and reopened, in two tabs, and three page loads.
test("line-closed: a post and a question that are not saved when another person closes the issue stay on the page, and each is stored once", async ({
  context,
  page,
}) => {
  const release = await holdWrites(page);
  await createProject({ key: "SHUT", name: "Issues that close" });
  const { key } = await createIssue({ project: "SHUT", title: "Close while two lines are open" });
  const stored = async () => ({
    posts: (await listComments(key)).map(({ body }) => body),
    questions: (await listIssueAsks(key)).map(({ question }) => question),
  });
  const line = page.locator("[data-tree-line]");
  const field = page.getByRole("textbox", { name: "Row words" });
  await page.goto(`/issues/${key}/conversation`);
  await page.getByRole("button", { name: "Write a new line" }).tap();
  await expect(field).toBeFocused();
  await page.keyboard.type(POST);
  await page.keyboard.press("Enter");
  await expect(line).toHaveCount(2);
  await page.keyboard.type(`#question ${QUESTION}`);
  await expect(field).toHaveValue(QUESTION);

  await patchIssue(key, { status: "done" }, { login: "bob" });
  await isShownClosed(page);
  await expect(line.filter({ hasText: POST })).toBeVisible();
  await expect(field).toHaveValue(QUESTION);
  expect(await stored()).toEqual({ posts: [], questions: [] });

  const answerPost = await holdPostAnswer(context);
  release();
  await page.reload();
  const other = await context.newPage();
  await other.goto(`/issues/${key}/conversation`);
  await expect.poll(stored, "the closed issue takes the post").toEqual({
    posts: [POST],
    questions: [],
  });
  await noteByBob(key);
  const posts = [POST, NOTE];
  for (const tab of [page, other]) {
    await isShownClosed(tab);
    const tree = tab.getByRole("tree");
    await expect(tree.getByText(NOTE), "the page has read the stored post").toBeVisible();
    await expect(tree.getByText(POST), "the post stands once before its answer").toHaveCount(1);
    await expect(tab.locator("[data-tree-line]")).toContainText([QUESTION]);
    await expect(tab.locator("[data-tree-line]")).toContainText([WAITS]);
  }
  answerPost();
  for (const tab of [page, other]) {
    await expect(tab.locator("[data-tree-row]").getByText(POST)).toBeVisible();
    await expect(tab.getByRole("tree").getByText(POST)).toHaveCount(1);
  }

  const asked = await answerLate(context);
  await patchIssue(key, { status: "todo" }, { login: "bob" });
  await expect.poll(stored, "the question is sent").toEqual({ posts, questions: [QUESTION] });
  expect(asked, "the other tab waits for the answer").toHaveLength(1);
  for (const tab of [page, other]) {
    await expect(tab.locator("[data-tree-line]")).toHaveCount(0);
    await expect(tab.locator("[data-tree-row]").getByText(QUESTION)).toBeVisible();
    await expect(tab.getByText(WAITS)).toHaveCount(0);
  }
  expect(asked, "the other tab finds it stored").toHaveLength(1);
  await page.reload();
  await expect(page.locator("[data-tree-row]")).toHaveCount(3);
  expect(await stored(), "each is stored once").toEqual({ posts, questions: [QUESTION] });
});
