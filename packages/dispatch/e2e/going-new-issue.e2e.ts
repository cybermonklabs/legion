/** @stack real the bar creates an issue and the row re-reads its description and criterion */
import { getSentMessages, plannerSession, resetFakeEnvoy, setLiveSessions } from "./agents";
import {
  createIssue,
  createProject,
  getIssue,
  getIssueArtifactText,
  getIssueResults,
  listIssueMessages,
  listIssues,
  setNewIssueSettings,
} from "./api";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** Words no seeded item holds, which is what makes the bar offer them as a new issue. */
const words = "the sextant rota is nowhere written down";

const label = "from-the-bar";

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

/** The row the bar offers the typed words as a new issue on. */
function offer(page: Page): Locator {
  return bar(page).getByRole("option", { name: `Make a new issue from “${words}”` });
}

/** Opens the bar over the project's issue list and types the words. */
async function typeWords(page: Page): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating/ })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("/");
  await expect(bar(page)).toBeVisible();
  await page.getByRole("combobox", { name: "Search" }).fill(words);
  await expect(bar(page).getByText(`No results for "${words}"`)).toBeVisible();
}

/** The key of the issue the page is on. */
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

// SLOW(>=2s): the browser files the issue and opens it using the search result.
test("accepting the search offer saves the words without assigning or messaging an agent @phone", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await setNewIssueSettings({ label });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await typeWords(page);

    // Offering is not making.
    await expect(offer(page)).toBeVisible();
    expect(await listIssues("CORE")).toHaveLength(1);

    await offer(page).click();
    await expect(bar(page).getByTestId("search-new-issue-said")).toContainText("is made");
    const made = (await listIssues("CORE")).filter((issue) => issue.title === words);
    expect(made).toHaveLength(1);
    const filedKey = made[0]?.key ?? "";
    await page.goto(`/issues/${filedKey}`);
    await expect(page).toHaveURL(/\/issues\/CORE-\d+$/);
    const key = keyOnPage(page);
    await expect(page.getByRole("heading", { name: words })).toBeVisible();

    const results = await getIssueResults(key);
    expect((results.checks ?? []).map((check) => check.text)).toEqual([words]);
    expect((await getIssueArtifactText(key, "spec")).markdown.trim()).toBe(words);
    const issue = await getIssue(key);
    expect((issue.artifacts ?? []).map((artifact) => artifact.name).sort()).toEqual([
      "spec.md",
      "verification.md",
    ]);
    expect(issue.labels).toEqual([label]);
    expect(issue.route).toBeNull();
    expect(await listIssueMessages(key)).toHaveLength(0);
    expect(await getSentMessages()).toHaveLength(0);
  } finally {
    await context.close();
  }
});

test("the search offer files the issue without a label when none is configured @phone", async ({
  browser,
}) => {
  await setNewIssueSettings({ label: "" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await typeWords(page);
    await offer(page).click();

    await expect(bar(page).getByTestId("search-new-issue-said")).toContainText("is made");
    const made = (await listIssues("CORE")).filter((issue) => issue.title === words);
    expect(made).toHaveLength(1);
    const key = made[0]?.key ?? "";
    expect((await getIssue(key)).labels).toEqual([]);
  } finally {
    await context.close();
  }
});
