/** @stack real the bar creates an issue and the row re-reads what the server stored, its first
 *  comment and its results */
import { getSentMessages, plannerSession, resetFakeEnvoy, setLiveSessions } from "./agents";
import {
  createIssue,
  createProject,
  getIssue,
  getIssueArtifactText,
  getIssueResults,
  listComments,
  listIssues,
  replyToCommentDelivery,
  setNewIssueSettings,
} from "./api";
import { openedTurnThread } from "./editor";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const words = "the sextant rota is nowhere written down";

async function configure(settings: { label: string; session: string }): Promise<void> {
  try {
    await setNewIssueSettings(settings);
  } catch (error) {
    if (!(error instanceof Error) || !/failed: (404|410)/.test(error.message)) {
      throw error;
    }
  }
}

const label = "from-the-bar";
const session = sessionIds.planner;

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

function offer(page: Page): Locator {
  return bar(page).getByRole("option", { name: `Make a new issue from “${words}”` });
}

async function typeWords(page: Page): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating/ })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("/");
  await expect(bar(page)).toBeVisible();
  await page.getByRole("combobox", { name: "Search" }).fill(words);
  await expect(bar(page).getByText(`No results for "${words}"`)).toBeVisible();
}

function keyOnPage(page: Page): string {
  const key = new URL(page.url()).pathname.split("/")[2];
  if (key === undefined) {
    throw new Error(`the page is on ${page.url()}, which names no issue`);
  }
  return key;
}

test.beforeEach(async () => {
  await resetFakeEnvoy();
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Hull plating survey" });
});

// SLOW(>=2s): the bar makes an issue, writes its criterion, routes it and sends its first
test("the bar offers unmatched words as a new issue, and accepting makes it and starts the conversation @phone", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await configure({ label, session });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await typeWords(page);

    await expect(offer(page)).toBeVisible();
    expect(await listIssues("CORE")).toHaveLength(1);

    await offer(page).click();
    await expect(page).toHaveURL(/\/issues\/CORE-\d+$/);
    const key = keyOnPage(page);
    await expect(page.getByRole("heading", { name: words })).toBeVisible();

    const results = await getIssueResults(key);
    expect((results.checks ?? []).map((check) => check.text)).toEqual([words]);
    expect((await getIssueArtifactText(key, "spec")).markdown.trim()).toBe("");
    const issue = await getIssue(key);
    expect((issue.artifacts ?? []).map((artifact) => artifact.name).sort()).toEqual([
      "spec.md",
      "verification.md",
    ]);
    expect(issue.labels).toEqual([label]);
    expect(issue.route).toBe(`session:${session}`);

    await expect
      .poll(async () => (await getSentMessages()).map((message) => message.target_session))
      .toEqual([session]);
    const comments = await listComments(key);
    expect(comments.map((comment) => comment.body)).toEqual([words]);
    const first = comments[0];
    if (first === undefined) {
      throw new Error("the issue holds no comment to answer");
    }
    await replyToCommentDelivery(
      first.id,
      { attempt: 1, body: "Taking the rota now." },
      { id: session, kind: "session" }
    );

    await page.goto(`/issues/${key}/conversation`);
    const turn = page.locator(`[data-turn="comment:${first.id}"]`);
    await expect(
      (await openedTurnThread(page, turn)).getByText("Taking the rota now.")
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

test("with the session cleared the issue is still made and the bar says no conversation was started @phone", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await configure({ label, session: "" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await typeWords(page);
    await offer(page).click();

    await expect(bar(page).getByTestId("search-new-issue-said")).toContainText(
      "No conversation was started"
    );
    const made = (await listIssues("CORE")).filter((issue) => issue.title === words);
    expect(made).toHaveLength(1);
    const key = made[0]?.key ?? "";
    expect((await getIssue(key)).labels).toEqual([label]);
    expect(((await getIssueResults(key)).checks ?? []).map((check) => check.text)).toEqual([words]);

    expect(await listComments(key)).toHaveLength(0);
    expect(await getSentMessages()).toHaveLength(0);
    expect((await getIssue(key)).route).toBeNull();
  } finally {
    await context.close();
  }
});
